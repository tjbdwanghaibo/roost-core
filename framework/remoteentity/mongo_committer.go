package remoteentity

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const (
	remoteMetaCollection     = "_remote_entity_meta"
	remoteTxCollection       = "_remote_entity_transactions"
	remoteSnapshotCollection = "_remote_entity_snapshots"
)

// MongoCommitter 是权威的 Remote Entity 提交实现：实体 CAS 元数据、DAO 文档、不可变快照与幂等状态在同一个 MongoDB
// 事务中提交。
type MongoCommitter struct {
	mongo          fmongo.IMongo
	database       string
	serverID       int32
	transactionTTL time.Duration

	// databases 是 DataEngine 冻结的逻辑库 → 物理库表（D9 修订版 A），由 BindDatabaseMap 绑定一次。
	// RemoteDataMutation.Database 是 DAO 的逻辑库名，写 DAO 文档前经它换成物理库名；控制库 database
	// 是配置给出的物理名，不经映射。无论 wiring 装配还是直接构造（测试、自建装配），没绑定映射表就写带库名的
	// DAO 文档一律返回 coredata.ErrDatabaseMapNotBound，不按逻辑名写进错误的库（维护者 2026-10-21）。已绑定、但表里
	// 没有某个逻辑库时物理名仍是逻辑名本身（DatabaseMap.Physical 的 identity 规则），不在这里拦。
	databases atomic.Pointer[coredata.DatabaseMap]
}

// errDatabaseMapNotBound 是 Remote 侧的 coredata.ErrDatabaseMapNotBound（与 DataEngine 投影同一个哨兵），附上怎么提供映射表。
var errDatabaseMapNotBound = fmt.Errorf("remote_entity: %w: the Mongo storage commits DAO documents but no DataEngine database map is bound; "+
	"give the DataEngine MongoStoreConfig.Databases its frozen map (wiring does this; self-assembly builds one with dataengine.NewDatabaseMap) "+
	"and engine.Assemble / MongoStore.SetRemoteProjection binds the same map here, or call BindDatabaseMap (Backend or MongoCommitter) before the first commit",
	coredata.ErrDatabaseMapNotBound)

// MongoCommitter 实现 DataEngine 的绑定接口：接上 Remote 投影时 DataEngine 把自己的表绑过来。
var _ coredata.DatabaseMapBinder = (*MongoCommitter)(nil)

// BindDatabaseMap 绑定映射表；只能绑定一次，再次绑定同一张表无操作，换一张表返回错误。
func (s *MongoCommitter) BindDatabaseMap(databases *coredata.DatabaseMap) error {
	if s == nil || databases == nil {
		return errors.New("remote_entity: nil database map")
	}
	if s.databases.CompareAndSwap(nil, databases) || s.databases.Load() == databases {
		return nil
	}
	return errors.New("remote_entity: a different database map is already bound")
}

// boundDatabaseMap 返回绑定的映射表；提交里有带库名的 DAO 写入或删除而表还没绑定时返回 coredata.ErrDatabaseMapNotBound。
// 只写控制库的提交（没有 DAO 写入，或 DAO 没写库名、落在控制库）不需要映射表。
func (s *MongoCommitter) boundDatabaseMap(commits []entity.RemoteCommit) (*coredata.DatabaseMap, error) {
	if databases := s.databases.Load(); databases != nil {
		return databases, nil
	}
	for i := range commits {
		for _, mutation := range commits[i].Mutations {
			if mutation.Database != "" {
				return nil, errDatabaseMapNotBound
			}
		}
		for _, item := range commits[i].Deletes {
			if item.Database != "" {
				return nil, errDatabaseMapNotBound
			}
		}
	}
	return nil, nil
}

// AtomicCommitStore 在另一个基础设施组件拥有的 MongoDB 事务内应用 Remote Entity 提交。实现不得开启或提交嵌套会话，
// 并必须按 RemoteTransactionID 幂等。
type AtomicCommitStore interface {
	ApplyRemoteCommitsInTransaction(context.Context, []entity.RemoteCommit) ([]entity.RemoteCommitReceipt, error)
}

func NewMongoCommitter(mongo fmongo.IMongo, database string, serverID int32, transactionTTL time.Duration) *MongoCommitter {
	return &MongoCommitter{mongo: mongo, database: database, serverID: serverID, transactionTTL: transactionTTL}
}

type mongoRemoteReceipt struct {
	TransactionID []byte `bson:"transaction_id"`
	EntityID      int64  `bson:"entity_id"`
	StateVersion  uint64 `bson:"state_version"`
	MarkerEpoch   uint64 `bson:"marker_epoch"`
	LockFence     uint64 `bson:"lock_fence"`
	RouteEpoch    uint64 `bson:"route_epoch"`
	CommittedAt   int64  `bson:"committed_at"`
}

type mongoRemoteTransaction struct {
	ID       string               `bson:"_id"`
	State    uint8                `bson:"state"`
	Receipts []mongoRemoteReceipt `bson:"receipts"`
	// Commits 里每条 RemoteDataMutation 的 Mask 存为 0，真实掩码按位存在 MutationMasks（见 storeRemoteCommits）。
	Commits       []entity.RemoteCommit `bson:"commits"`
	MutationMasks [][]int64             `bson:"mutation_masks,omitempty"`
	Digest        []byte                `bson:"digest"`
	Cause         string                `bson:"cause,omitempty"`
	// WriterSID 是写进这笔提交的进程 sid（MongoCommitter.serverID），决定 outbox 的发布归属：写者立即发布，
	// 别的进程过了宽限期才代发（Manager.selectOutboxPage）。没有这个字段的记录读出 0，按写者未知立即发布。
	WriterSID int32      `bson:"writer_sid,omitempty"`
	CreatedAt time.Time  `bson:"created_at"`
	ExpiresAt *time.Time `bson:"expires_at,omitempty"`
}

// storeRemoteCommits 给出写进事务记录的提交副本：变更掩码是 uint64 位集，BSON 只有有符号 64 位整数，最高位为 1 的掩码
// （整文档登记的 dataengine.AllFields、第 64 个字段）照原样存会 “overflows int64”——而此时 WAL 记录已持久，投影会永远
// 失败。所以掩码按位转成 int64 另存，提交副本里置 0；loadRemoteCommits 还原。摘要按调用方的原始提交计算，不受影响。
func storeRemoteCommits(commits []entity.RemoteCommit) ([]entity.RemoteCommit, [][]int64) {
	stored := make([]entity.RemoteCommit, len(commits))
	masks := make([][]int64, len(commits))
	for i := range commits {
		stored[i] = commits[i].Clone()
		masks[i] = make([]int64, len(stored[i].Mutations))
		for j := range stored[i].Mutations {
			masks[i][j] = int64(stored[i].Mutations[j].Mask)
			stored[i].Mutations[j].Mask = 0
		}
	}
	return stored, masks
}

// loadRemoteCommits 从事务记录还原提交：MutationMasks 按位还原每条变更的掩码；没有 MutationMasks 的记录原样返回。
func loadRemoteCommits(doc mongoRemoteTransaction) []entity.RemoteCommit {
	commits := make([]entity.RemoteCommit, 0, len(doc.Commits))
	for i := range doc.Commits {
		commit := doc.Commits[i].Clone()
		if i < len(doc.MutationMasks) {
			for j := range commit.Mutations {
				if j < len(doc.MutationMasks[i]) {
					commit.Mutations[j].Mask = uint64(doc.MutationMasks[i][j])
				}
			}
		}
		commits = append(commits, commit)
	}
	return commits
}

func (s *MongoCommitter) CommitRemote(ctx context.Context, commit entity.RemoteCommit) (entity.RemoteCommitReceipt, error) {
	receipts, err := s.CommitRemoteBatch(ctx, []entity.RemoteCommit{commit})
	if err != nil {
		return entity.RemoteCommitReceipt{}, err
	}
	if len(receipts) != 1 {
		return entity.RemoteCommitReceipt{}, entity.ErrRemotePersistenceIndeterminate
	}
	return receipts[0], nil
}

func (s *MongoCommitter) CommitRemoteBatch(ctx context.Context, commits []entity.RemoteCommit) ([]entity.RemoteCommitReceipt, error) {
	if s == nil || s.mongo == nil || s.database == "" || len(commits) == 0 {
		return nil, entity.ErrRemoteWriteCapabilityDisabled
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// DataEngine 已原子落库后会经发布路径再次调用这里。持久回执已存在时，
	// majority 读取并校验 digest 即可重放，不再为只读回执开一次 Mongo 事务。
	txID, digest, err := validateRemoteCommitBatch(commits)
	if err != nil {
		return nil, err
	}
	if existing, found, err := s.loadTransaction(ctx, txID); err != nil {
		return nil, err
	} else if found {
		return committedRemoteReceipts(txID, digest, existing)
	}
	session, err := s.mongo.StartSession(ctx)
	if err != nil {
		return nil, err
	}
	defer session.EndSession(ctx)
	var receipts []entity.RemoteCommitReceipt
	err = session.WithTransaction(ctx, func(txCtx context.Context) error {
		var applyErr error
		receipts, applyErr = s.ApplyRemoteCommitsInTransaction(txCtx, commits)
		return applyErr
	})
	if err != nil {
		if errors.Is(err, fmongo.ErrVersionConflict) || errors.Is(err, fmongo.ErrDuplicateKey) {
			if existing, ok, loadErr := s.loadTransaction(ctx, txID); loadErr == nil && ok {
				return committedRemoteReceipts(txID, digest, existing)
			}
			return nil, entity.ErrRemoteVersionConflict
		}
		return nil, err
	}
	return receipts, nil
}

// ApplyRemoteCommitsInTransaction 用调用方的 MongoDB 会话 ctx 执行权威 CAS、数据写入、快照与 outbox 回执。
func (s *MongoCommitter) ApplyRemoteCommitsInTransaction(ctx context.Context, commits []entity.RemoteCommit) ([]entity.RemoteCommitReceipt, error) {
	if s == nil || s.mongo == nil || s.database == "" || len(commits) == 0 {
		return nil, entity.ErrRemoteWriteCapabilityDisabled
	}
	txID, digest, err := validateRemoteCommitBatch(commits)
	if err != nil {
		return nil, err
	}
	var existing mongoRemoteTransaction
	findErr := s.controlDB().Collection(remoteTxCollection).FindOne(ctx, bson.M{"_id": txID.String()}, &existing)
	if findErr == nil {
		return committedRemoteReceipts(txID, digest, existing)
	}
	if !errors.Is(findErr, fmongo.ErrNotFound) {
		return nil, findErr
	}
	receipts, err := s.applyCommitMetadata(ctx, commits)
	if err != nil {
		return nil, err
	}
	if err := s.writeCommitPayloads(ctx, commits); err != nil {
		return nil, err
	}
	doc := mongoRemoteTransaction{ID: txID.String(), State: uint8(entity.RemoteCommitApplied), Digest: append([]byte(nil), digest...), WriterSID: s.serverID, CreatedAt: time.Now().UTC()}
	doc.Commits, doc.MutationMasks = storeRemoteCommits(commits)
	for _, receipt := range receipts {
		doc.Receipts = append(doc.Receipts, encodeMongoReceipt(receipt))
	}
	if _, err := s.controlDB().Collection(remoteTxCollection).InsertOne(ctx, doc); err != nil {
		return nil, err
	}
	return receipts, nil
}

// 已提交与新许可并不冲突：返回原回执是幂等重放，不是一次新的写入。
func committedRemoteReceipts(txID entity.RemoteTransactionID, digest []byte, doc mongoRemoteTransaction) ([]entity.RemoteCommitReceipt, error) {
	if !bytes.Equal(doc.Digest, digest) {
		return nil, fmt.Errorf("%w: transaction id reused with different commits", entity.ErrRemoteRejected)
	}
	status := remoteStatusFromMongoTransaction(txID, doc)
	switch status.State {
	case entity.RemoteCommitApplied, entity.RemoteCommitPublished, entity.RemoteCommitCommitted:
		return append([]entity.RemoteCommitReceipt(nil), status.Receipts...), nil
	default:
		return nil, fmt.Errorf("%w: %s", entity.ErrRemoteRejected, status.Cause)
	}
}

func validateRemoteCommitBatch(commits []entity.RemoteCommit) (entity.RemoteTransactionID, []byte, error) {
	if len(commits) == 0 {
		return entity.RemoteTransactionID{}, nil, entity.ErrRemoteWriteCapabilityDisabled
	}
	txID := commits[0].TransactionID
	seenEntities := make(map[int64]struct{}, len(commits))
	for i := range commits {
		if commits[i].TransactionID != txID {
			return entity.RemoteTransactionID{}, nil, fmt.Errorf("%w: transaction mismatch", entity.ErrRemoteRejected)
		}
		if err := commits[i].Validate(); err != nil {
			return entity.RemoteTransactionID{}, nil, err
		}
		// 可编码性在这里也是合法性的一部分：计数放不进 BSON 数值的提交会在投影时确定性地失败，而那时记录已经持久，
		// 启动恢复会永远重放它。
		if err := validateRemoteCommitEncodable(commits[i]); err != nil {
			return entity.RemoteTransactionID{}, nil, err
		}
		if _, exists := seenEntities[commits[i].EntityID]; exists {
			return entity.RemoteTransactionID{}, nil, fmt.Errorf("%w: duplicate entity %d in transaction", entity.ErrRemoteRejected, commits[i].EntityID)
		}
		seenEntities[commits[i].EntityID] = struct{}{}
	}
	digest, err := remoteCommitBatchDigest(commits)
	return txID, digest, err
}

func (s *MongoCommitter) CommitStatus(ctx context.Context, id entity.RemoteTransactionID) (entity.RemoteCommitStatus, error) {
	if s == nil || s.mongo == nil || id.IsZero() {
		return entity.RemoteCommitStatus{}, entity.ErrRemoteRejected
	}
	status, ok, err := s.loadStatus(ctx, id)
	if err != nil {
		return entity.RemoteCommitStatus{}, err
	}
	if !ok {
		return entity.RemoteCommitStatus{TransactionID: id, State: entity.RemoteCommitUnknown}, nil
	}
	return status, nil
}

func (s *MongoCommitter) EnsureRemoteStorage(ctx context.Context) error {
	if s == nil || s.mongo == nil || s.database == "" {
		return entity.ErrRemoteWriteCapabilityDisabled
	}
	count, err := s.controlDB().Collection(remoteMetaCollection).CountDocuments(ctx, bson.M{"_authority": bson.M{"$ne": true}})
	if err != nil {
		return err
	}
	if count != 0 {
		return ErrRemoteAuthorityInvalid
	}

	ttl := s.transactionTTL
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	// 起服预加载与运维迁移按 owner 枚举实体（ListOwnedRemoteEntities）：_id 带 kind，按 kind 范围查不了，靠这个索引。
	if err := s.controlDB().Collection(remoteMetaCollection).EnsureIndexes(ctx, []fmongo.IndexModel{
		{Keys: bson.D{{Key: "_owner_sid", Value: 1}}, Name: "owner_sid"},
	}); err != nil {
		return fmt.Errorf("remote_entity: ensure ownership indexes: %w", err)
	}
	if err := s.controlDB().Collection(remoteTxCollection).EnsureIndexes(ctx, []fmongo.IndexModel{
		{Keys: bson.D{{Key: "state", Value: 1}, {Key: "created_at", Value: 1}}, Name: "state_created_at"},
		// 只有已确认的记录带 expires_at；未发布的提交永远不能过期（稀疏索引）。
		{Keys: bson.D{{Key: "expires_at", Value: 1}}, Name: "expires_at_ttl", Sparse: true, TTL: remoteTransactionTTLSeconds(ttl)},
	}); err != nil {
		return fmt.Errorf("remote_entity: ensure transaction indexes: %w", err)
	}
	return nil
}

func (s *MongoCommitter) loadStatus(ctx context.Context, id entity.RemoteTransactionID) (entity.RemoteCommitStatus, bool, error) {
	doc, ok, err := s.loadTransaction(ctx, id)
	if err != nil || !ok {
		return entity.RemoteCommitStatus{}, ok, err
	}
	return remoteStatusFromMongoTransaction(id, doc), true, nil
}

func (s *MongoCommitter) loadTransaction(ctx context.Context, id entity.RemoteTransactionID) (mongoRemoteTransaction, bool, error) {
	var doc mongoRemoteTransaction
	err := s.controlDB().Collection(remoteTxCollection).FindOne(ctx, bson.M{"_id": id.String()}, &doc)
	if errors.Is(err, fmongo.ErrNotFound) {
		return mongoRemoteTransaction{}, false, nil
	}
	if err != nil {
		return mongoRemoteTransaction{}, false, err
	}
	return doc, true, nil
}

func remoteStatusFromMongoTransaction(id entity.RemoteTransactionID, doc mongoRemoteTransaction) entity.RemoteCommitStatus {
	status := entity.RemoteCommitStatus{TransactionID: id, State: entity.RemoteCommitState(doc.State), Cause: doc.Cause, WriterSID: doc.WriterSID, CreatedAt: doc.CreatedAt}
	for _, receipt := range doc.Receipts {
		status.Receipts = append(status.Receipts, decodeMongoReceipt(receipt))
	}
	if len(doc.Commits) > 0 {
		status.Commits = loadRemoteCommits(doc)
	}
	return status
}

func remoteCommitBatchDigest(commits []entity.RemoteCommit) ([]byte, error) {
	raw, err := json.Marshal(commits)
	if err != nil {
		return nil, fmt.Errorf("remote_entity: encode transaction digest: %w", err)
	}
	digest := sha256.Sum256(raw)
	return digest[:], nil
}

// PendingRemoteCommits 保留旧接口；正式恢复通过带游标的分页读取。
func (s *MongoCommitter) PendingRemoteCommits(ctx context.Context, limit int) ([]entity.RemoteCommitStatus, error) {
	statuses, _, err := s.PendingRemoteCommitPage(ctx, entity.RemoteOutboxCursor{}, limit)
	return statuses, err
}

func (s *MongoCommitter) PendingRemoteCommitPage(ctx context.Context, after entity.RemoteOutboxCursor, limit int) ([]entity.RemoteCommitStatus, entity.RemoteOutboxCursor, error) {
	if s == nil || s.mongo == nil {
		return nil, after, entity.ErrRemoteWriteCapabilityDisabled
	}
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	filter := bson.M{"state": uint8(entity.RemoteCommitApplied)}
	if after.TransactionID != "" {
		filter["$or"] = bson.A{
			bson.M{"created_at": bson.M{"$gt": after.CreatedAt}},
			bson.M{"created_at": after.CreatedAt, "_id": bson.M{"$gt": after.TransactionID}},
		}
	}
	var docs []mongoRemoteTransaction
	err := s.controlDB().Collection(remoteTxCollection).Find(ctx, filter, &docs, fmongo.FindOption{Sort: bson.D{{Key: "created_at", Value: 1}, {Key: "_id", Value: 1}}, Limit: int64(limit)})
	if err != nil {
		return nil, after, err
	}
	statuses := make([]entity.RemoteCommitStatus, 0, len(docs))
	next := after
	for _, doc := range docs {
		// 坏记录由发布器逐条报告；游标仍前进，不能让一条历史坏记录挡住整页。
		var id entity.RemoteTransactionID
		raw, err := hex.DecodeString(doc.ID)
		if err == nil && len(raw) == len(id) {
			copy(id[:], raw)
		}
		statuses = append(statuses, remoteStatusFromMongoTransaction(id, doc))
		next = entity.RemoteOutboxCursor{CreatedAt: doc.CreatedAt, TransactionID: doc.ID}
	}
	return statuses, next, nil
}

func (s *MongoCommitter) MarkRemoteCommitPublished(ctx context.Context, id entity.RemoteTransactionID) error {
	_, err := s.markRemoteCommitPublished(ctx, id)
	return err
}

// markRemoteCommitPublished 以条件更新把事务由 Applied 改为 Committed：同一事务只有一次调用能匹配到 Applied，
// transitioned 为 true 的就是那一次；已是 Committed（别的进程先标记了）返回 transitioned=false、err=nil。
// 演练要按这个结果判断“谁是第一个发布者”——先读状态再标记的判断在两个进程几乎同时标记时会把两边都算成第一个。
func (s *MongoCommitter) markRemoteCommitPublished(ctx context.Context, id entity.RemoteTransactionID) (transitioned bool, err error) {
	now := time.Now().UTC()
	result, err := s.controlDB().Collection(remoteTxCollection).UpdateOne(ctx, bson.M{"_id": id.String(), "state": uint8(entity.RemoteCommitApplied)}, bson.M{"$set": bson.M{"state": uint8(entity.RemoteCommitCommitted), "published_at": now.UnixNano(), "expires_at": now}})
	if err != nil {
		return false, err
	}
	if result != nil && result.MatchedCount > 0 {
		return true, nil
	}
	status, ok, err := s.loadStatus(ctx, id)
	if err != nil {
		return false, err
	}
	if !ok || status.State != entity.RemoteCommitCommitted {
		return false, entity.ErrRemotePersistenceIndeterminate
	}
	return false, nil
}

func remoteTransactionTTLSeconds(ttl time.Duration) int32 {
	seconds := ttl / time.Second
	if seconds < 1 {
		return 1
	}
	const maxInt32 = int64(^uint32(0) >> 1)
	if seconds > time.Duration(maxInt32) {
		return int32(maxInt32)
	}
	return int32(seconds)
}

func (s *MongoCommitter) LoadRemoteSnapshot(ctx context.Context, key entity.RemoteSnapshotKey, _ entity.RemoteReadConsistency, minVersion uint64) (entity.RemoteSnapshotEnvelope, bool, error) {
	return loadMongoRemoteSnapshot(ctx, s.controlDB(), key, minVersion)
}

// NewMongoSnapshotLoader 返回只读的权威快照 loader：只读 owner 提交时写进 database 的
// _remote_entity_snapshots（与 MongoCommitter.LoadRemoteSnapshot 同一个查询），不建索引、不写、不碰所有权与
// 事务集合，所以只读服务不需要写 backend。它不声明线性化：装配时 LinearizableLoader 应为 false。
func NewMongoSnapshotLoader(mongo fmongo.IMongo, database string) entity.RemoteSnapshotLoader {
	return func(ctx context.Context, key entity.RemoteSnapshotKey, _ entity.RemoteReadConsistency, minVersion uint64) (entity.RemoteSnapshotEnvelope, bool, error) {
		if mongo == nil {
			return entity.RemoteSnapshotEnvelope{}, false, errors.New("remote_entity: snapshot loader has no mongo client")
		}
		return loadMongoRemoteSnapshot(ctx, mongo.Database(database), key, minVersion)
	}
}

// loadMongoRemoteSnapshot 按完整 key 读一份不低于 minVersion 的快照；没有返回 found=false。
func loadMongoRemoteSnapshot(ctx context.Context, db fmongo.IDatabase, key entity.RemoteSnapshotKey, minVersion uint64) (entity.RemoteSnapshotEnvelope, bool, error) {
	var doc struct {
		StateVersion uint64                `bson:"state_version"`
		BaseVersion  uint64                `bson:"base_version"`
		MarkerEpoch  uint64                `bson:"marker_epoch"`
		RouteEpoch   uint64                `bson:"route_epoch"`
		Schema       uint32                `bson:"schema"`
		Codec        uint16                `bson:"codec"`
		Checksum     entity.RemoteChecksum `bson:"checksum"`
		Full         bool                  `bson:"full"`
		Data         []byte                `bson:"data"`
	}
	err := db.Collection(remoteSnapshotCollection).FindOne(ctx, bson.M{"_id": remoteSnapshotStorageKey(key), "state_version": bson.M{"$gte": minVersion}, "_deleted": bson.M{"$ne": true}}, &doc)
	if errors.Is(err, fmongo.ErrNotFound) {
		return entity.RemoteSnapshotEnvelope{}, false, nil
	}
	if err != nil {
		return entity.RemoteSnapshotEnvelope{}, false, err
	}
	return entity.RemoteSnapshotEnvelope{Key: key, StateVersion: doc.StateVersion, BaseVersion: doc.BaseVersion, MarkerEpoch: doc.MarkerEpoch, RouteEpoch: doc.RouteEpoch, Schema: doc.Schema, Codec: doc.Codec, Checksum: doc.Checksum, Full: doc.Full, Payload: entity.TakeFrozenRemoteSnapshotPayload(doc.Data)}, true, nil
}

func (s *MongoCommitter) controlDB() fmongo.IDatabase { return s.mongo.Database(s.database) }

// dataDB 是 DAO 文档所在的物理库：逻辑库名经映射表换算，按 sid 分库时再加 _<sid>；空库名取控制库。
func (s *MongoCommitter) dataDB(databases *coredata.DatabaseMap, name string, scope uint8) fmongo.IDatabase {
	if name == "" {
		name = s.database
	} else {
		name = databases.Physical(name)
	}
	if scope == 1 {
		return s.mongo.DatabaseForSid(name, s.serverID)
	}
	return s.mongo.Database(name)
}

func remoteSnapshotStorageKey(key entity.RemoteSnapshotKey) string {
	return fmt.Sprintf("%d:%d:%d:%d:%d", key.Tenant, key.Kind, key.EntityID, key.Scope, key.Policy)
}

func encodeMongoReceipt(r entity.RemoteCommitReceipt) mongoRemoteReceipt {
	return mongoRemoteReceipt{TransactionID: append([]byte(nil), r.TransactionID[:]...), EntityID: r.EntityID, StateVersion: r.StateVersion, MarkerEpoch: r.MarkerEpoch, LockFence: r.LockFence, RouteEpoch: r.RouteEpoch, CommittedAt: r.CommittedAt}
}

func decodeMongoReceipt(r mongoRemoteReceipt) entity.RemoteCommitReceipt {
	var id entity.RemoteTransactionID
	copy(id[:], r.TransactionID)
	return entity.RemoteCommitReceipt{TransactionID: id, EntityID: r.EntityID, StateVersion: r.StateVersion, MarkerEpoch: r.MarkerEpoch, LockFence: r.LockFence, RouteEpoch: r.RouteEpoch, CommittedAt: r.CommittedAt}
}

var _ entity.IRemoteAtomicBatchCommitter = (*MongoCommitter)(nil)
var _ entity.IRemoteSnapshotLoader = (*MongoCommitter)(nil)
var _ entity.IRemoteCommitOutbox = (*MongoCommitter)(nil)
var _ entity.IRemoteStorageInitializer = (*MongoCommitter)(nil)
var _ AtomicCommitStore = (*MongoCommitter)(nil)

// 准入必须先创建所有权（共享模式还要取得许可）；在同一 Mongo 事务内一次校验多个实体。
// MatchedCount 必须等于实体数；任一版本 / 代际 / 许可失效都会使整个事务回滚。
func (s *MongoCommitter) applyCommitMetadata(ctx context.Context, commits []entity.RemoteCommit) ([]entity.RemoteCommitReceipt, error) {
	receipts := make([]entity.RemoteCommitReceipt, 0, len(commits))

	models := make([]fmongo.WriteModel, 0, len(commits))
	for _, commit := range commits {
		filter := authorityCommitFilter(commit)
		filter["_id"], filter["_ver"] = commit.EntityID, commit.BaseVersion
		models = append(models, fmongo.NewUpdateOneModel(filter, remoteMetadataUpdate(commit), false))
		receipts = append(receipts, remoteCommitReceipt(commit))
	}
	result, err := s.controlDB().Collection(remoteMetaCollection).BulkWrite(ctx, models)
	if err != nil {
		return nil, err
	}
	if result == nil || result.MatchedCount != int64(len(commits)) {
		s.reportCommitConflict(ctx, commits)
		return nil, fmongo.ErrVersionConflict
	}
	return receipts, nil
}

// authorityCommitFilter 是提交的元数据 CAS 条件（另加 _id 与 _ver == BaseVersion）。两种条件按提交所在所有权代际的
// 模式区分：每次所有权变更（认领之后的转移、进入 / 退出共享）都推进 _owner_epoch，所以同一个 epoch 只对应一种模式。
//
//   - 独占：只要求代际（_owner_epoch、_owner_route）未变。独占写不取写许可（WriteAuthority），LockFence 只是实例
//     版本向量里沿用的值，不参与校验。前提是一个实体同一时刻只有一个 owner；被打破时（例如同 sid 两个进程重叠），
//     后到的那笔因 _ver 或代际不符在这里被拒，权威不被覆盖。
//   - 共享：另外要求 _grant_fence 等于这次写许可的 fence、_grant_token 非空（所有权变更会清空它），与修改前相同。
func authorityCommitFilter(commit entity.RemoteCommit) bson.M {
	return bson.M{"_authority": true, "_owner_epoch": commit.MarkerEpoch, "_owner_route": commit.RouteEpoch,
		"$or": bson.A{
			bson.M{"_owner_shared": false},
			bson.M{"_owner_shared": true, "_grant_fence": commit.LockFence, "_grant_token": bson.M{"$ne": ""}},
		}}
}

// reportCommitConflict 在元数据 CAS 没有全部命中时记 ERROR 与 remote_entity.commit_conflict_total：逐个读回不满足条件的
// 实体当前的权威记录，写明提交的基础版本与代际和权威的差别。独占实体出现它说明单实例前提被打破（两个进程都以为
// 自己是 owner）；随后由调用方按现有路径收尾——Durability 0 明确拒绝、隔离并卸载实例（下一次访问重新对齐），
// WAL 投影是 ErrProjectionConflict（投影器 fatal，进程 fail-stop）。只在失败路径上多读，不影响正常提交。
func (s *MongoCommitter) reportCommitConflict(ctx context.Context, commits []entity.RemoteCommit) {
	for _, commit := range commits {
		var current mongoAuthority
		err := s.controlDB().Collection(remoteMetaCollection).FindOne(ctx, bson.M{"_id": commit.EntityID}, &current)
		if err == nil && current.Version == int64(commit.BaseVersion) && current.Marker == commit.MarkerEpoch && current.Route == commit.RouteEpoch &&
			(!current.Shared || (current.Fence == commit.LockFence && current.Token != "")) {
			continue
		}
		metrics.IncCounter("remote_entity.commit_conflict_total", nil, 1)
		slog.Error("remote_entity: authority refused a commit (stored version or ownership epoch moved); "+
			"for an exclusively owned entity this means another process also acted as its owner",
			"entity", commit.EntityID, "transaction", commit.TransactionID.String(),
			"base_version", commit.BaseVersion, "marker_epoch", commit.MarkerEpoch, "route_epoch", commit.RouteEpoch, "lock_fence", commit.LockFence,
			"authority_version", current.Version, "authority_owner", current.Owner, "authority_shared", current.Shared,
			"authority_marker_epoch", current.Marker, "authority_route_epoch", current.Route, "authority_grant_fence", current.Fence, "read_err", err)
	}
}
func remoteMetadataUpdate(commit entity.RemoteCommit) bson.M {
	return bson.M{"$set": bson.M{"_ver": commit.NextVersion, "_marker_epoch": commit.MarkerEpoch, "_route_epoch": commit.RouteEpoch, "_lock_fence": commit.LockFence, "_deleted": commit.Delete}}
}
func remoteCommitReceipt(commit entity.RemoteCommit) entity.RemoteCommitReceipt {
	return entity.RemoteCommitReceipt{TransactionID: commit.TransactionID, EntityID: commit.EntityID, StateVersion: commit.NextVersion, MarkerEpoch: commit.MarkerEpoch, LockFence: commit.LockFence, RouteEpoch: commit.RouteEpoch, CommittedAt: time.Now().UnixNano()}
}

// SupportsConcurrentRemoteCommits 允许不同 Entity 的独立 Mongo 事务并行；
// 相同 Entity 仍必须按版本顺序提交，事务身份与最新许可校验保持不变。
func (*MongoCommitter) SupportsConcurrentRemoteCommits() bool { return true }

// RejectUnresolvedRemoteCommits 为结果未知、且没有 WAL 会重放的事务（Durability 0）
// 写下持久结论。拒绝记录占用同一事务 _id：插入成功后，任何迟到的提交都会在自己的 Mongo 事务里撞上这条记录而失败，
// CommitRemoteBatch 读到它也只会返回 ErrRemoteRejected。这是正式链路上唯一写 Remote Rejected 记录的入口；
// WAL 级（Durability 1/2/3）投影不写拒绝记录（维护者 2026-10-14 精简）。
//
// 插入撞键说明事务已经存在（提交先落库，或更早的拒绝），按读回的真实状态返回，
// 由调用方发布或回滚；绝不覆盖已有记录。其他错误表示仍无结论，调用方必须保持隔离并重试。
func (s *MongoCommitter) RejectUnresolvedRemoteCommits(ctx context.Context, commits []entity.RemoteCommit, cause string) (entity.RemoteCommitStatus, error) {
	if s == nil || s.mongo == nil || s.database == "" {
		return entity.RemoteCommitStatus{}, entity.ErrRemoteWriteCapabilityDisabled
	}
	id, digest, err := validateRemoteCommitBatch(commits)
	if err != nil {
		return entity.RemoteCommitStatus{}, err
	}
	rejected := mongoRemoteTransaction{ID: id.String(), State: uint8(entity.RemoteCommitRejected), Digest: digest, Cause: cause, CreatedAt: time.Now().UTC()}
	_, err = s.controlDB().Collection(remoteTxCollection).InsertOne(ctx, rejected)
	if err == nil {
		return remoteStatusFromMongoTransaction(id, rejected), nil
	}
	if !errors.Is(err, fmongo.ErrDuplicateKey) {
		return entity.RemoteCommitStatus{}, err
	}
	existing, found, err := s.loadTransaction(ctx, id)
	if err != nil {
		return entity.RemoteCommitStatus{}, err
	}
	if !found {
		return entity.RemoteCommitStatus{}, fmt.Errorf("%w: rejection hit an existing transaction that cannot be read back", entity.ErrRemotePersistenceIndeterminate)
	}
	if !bytes.Equal(existing.Digest, digest) {
		return entity.RemoteCommitStatus{}, fmt.Errorf("%w: transaction id reused with different commits", entity.ErrRemoteRejected)
	}
	return remoteStatusFromMongoTransaction(id, existing), nil
}
