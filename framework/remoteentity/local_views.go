package remoteentity

import (
	"context"
	"errors"
	"fmt"

	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// localViewPublisher 只交给 DataEngine；SnapshotClient 的公开读接口仍没有写能力。
// 复用 Remote 的权威快照集合、共享 L2 与复制通道，不建立第二种 Mirror 协议。
type localViewPublisher struct {
	client   *SnapshotClient
	mongo    fmongo.IMongo
	database string
}

func NewLocalViewPublisher(mongo fmongo.IMongo, database string, client *SnapshotClient) (coredata.LocalViewPublisher, error) {
	if mongo == nil || database == "" || client == nil {
		return nil, coredata.ErrLocalViewPublisherRequired
	}
	return &localViewPublisher{client: client, mongo: mongo, database: database}, nil
}

// StageLocalViews 必须使用 DataEngine 的 Mongo 事务上下文：DAO、视图与 outbox 同时落地。
// 墓碑保留在权威库，回源不会把已删除的快照重新填入 L2；版本水位由对应 DAO 保持。
func (p *localViewPublisher) StageLocalViews(ctx context.Context, change coredata.LocalViewChange) error {
	if err := change.Validate(); err != nil {
		return err
	}
	models := make([]fmongo.WriteModel, 0, len(change.Snapshots)+len(change.Invalidations))
	for _, snapshot := range change.Snapshots {
		key := remoteSnapshotStorageKey(snapshot.Key)
		doc := bson.M{"_id": key, "key": snapshot.Key, "state_version": snapshot.StateVersion,
			"base_version": snapshot.BaseVersion, "marker_epoch": snapshot.MarkerEpoch, "route_epoch": snapshot.RouteEpoch,
			"schema": snapshot.Schema, "codec": snapshot.Codec, "checksum": snapshot.Checksum, "full": true, "data": snapshot.Data}
		models = append(models, fmongo.NewReplaceOneModel(bson.M{"_id": key}, doc, true))
	}
	for _, snapshotKey := range change.Invalidations {
		key := remoteSnapshotStorageKey(snapshotKey)
		doc := bson.M{"_id": key, "key": snapshotKey, "state_version": change.Version, "_deleted": true}
		models = append(models, fmongo.NewReplaceOneModel(bson.M{"_id": key}, doc, true))
	}
	_, err := p.mongo.Database(p.database).Collection(remoteSnapshotCollection).BulkWrite(ctx, models)
	return err
}

// PublishLocalViews 由可靠 outbox 调用：失败留待重投；更旧的重投由既有 L2 版本/墓碑 CAS 拒绝。
func (p *localViewPublisher) PublishLocalViews(ctx context.Context, change coredata.LocalViewChange) error {
	if err := change.Validate(); err != nil {
		return err
	}
	if p == nil || p.client == nil || !p.client.work.Begin() {
		return ErrSnapshotClientStopped
	}
	defer p.client.work.End()
	// 没有启动复制端时不能把 outbox 当作已发送，避免冷启动次序错误静默丢推送。
	p.client.mu.Lock()
	ready := p.client.started
	p.client.mu.Unlock()
	if !ready {
		return errors.New("remote_entity: local view publisher has not started")
	}
	commit, err := p.pendingPublication(ctx, change)
	if err != nil {
		return err
	}
	if err := p.client.publishCommitted(ctx, commit); err != nil {
		return fmt.Errorf("remote_entity: publish local DAO views: %w", err)
	}
	return nil
}

// pendingPublication 过滤已被权威新版本取代的 outbox。outbox 可无限期重试，L2 墓碑
// 却有 TTL；不能依靠它永远挡住迟到的旧快照。这里只读一次批量水位，不持 Entity 锁。
func (p *localViewPublisher) pendingPublication(ctx context.Context, change coredata.LocalViewChange) (entity.RemoteCommit, error) {
	commit := entity.RemoteCommit{EntityID: change.Document.ID, NextVersion: change.Version}
	keys := make([]string, 0, len(change.Snapshots)+len(change.Invalidations))
	for _, snapshot := range change.Snapshots {
		keys = append(keys, remoteSnapshotStorageKey(snapshot.Key))
	}
	for _, key := range change.Invalidations {
		keys = append(keys, remoteSnapshotStorageKey(key))
	}
	var docs []struct {
		ID      string `bson:"_id"`
		Version uint64 `bson:"state_version"`
		Deleted bool   `bson:"_deleted"`
	}
	if err := p.mongo.Database(p.database).Collection(remoteSnapshotCollection).Find(ctx, bson.M{"_id": bson.M{"$in": keys}}, &docs,
		fmongo.FindOption{Projection: bson.M{"_id": 1, "state_version": 1, "_deleted": 1}}); err != nil {
		return commit, err
	}
	type watermark struct {
		version uint64
		deleted bool
	}
	current := make(map[string]watermark, len(docs))
	for _, doc := range docs {
		current[doc.ID] = watermark{doc.Version, doc.Deleted}
	}
	eligible := func(key entity.RemoteSnapshotKey, deleted bool) (bool, error) {
		stored, ok := current[remoteSnapshotStorageKey(key)]
		if !ok || stored.version < change.Version {
			return false, errors.New("remote_entity: local view outbox is ahead of its authority")
		}
		if stored.version > change.Version {
			return false, nil
		}
		if stored.deleted != deleted {
			return false, entity.ErrRemoteVersionConflict
		}
		return true, nil
	}
	for _, snapshot := range change.Snapshots {
		ok, err := eligible(snapshot.Key, false)
		if err != nil {
			return commit, err
		}
		if ok {
			commit.Snapshots = append(commit.Snapshots, snapshot)
		}
	}
	for _, key := range change.Invalidations {
		ok, err := eligible(key, true)
		if err != nil {
			return commit, err
		}
		if ok {
			commit.Invalidations = append(commit.Invalidations, key)
		}
	}
	return commit, nil
}
