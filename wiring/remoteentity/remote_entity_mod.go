package remoteentity

import (
	"context"
	"fmt"
	"log/slog"

	coreremote "github.com/tjbdwanghaibo/roost-core/framework/remoteentity"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	fsyncbus "github.com/tjbdwanghaibo/roost-core/framework/sync/syncbus"
	fctx "github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/admin"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/health"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"

	"github.com/spf13/viper"
)

// RemoteEntityMod implements app.Mod for remote entity lifecycle management.
// Depends on: redis mod (for versioned locks and marker storage). Core
// assembles the manager, backend and ownership store and owns the start /
// stop sequence; the Mod parses configuration, publishes the capabilities and
// forwards lifecycle calls.
type RemoteEntityMod struct {
	asm         *coreremote.Assembly
	cfg         *coreremote.Config
	localSid    int32
	registry    *app.Registry
	backend     entity.IRemoteEntityBackend
	mongoLoader entity.IRemoteEntityLoader
	mongoConfig coreremote.MongoBackendConfig
	// foreignKinds 见 WithForeignKinds；Init 校验后写进 coreremote.Config.ForeignKinds。
	foreignKinds []entity.EntityKind
	// routeKinds / preloadKinds 见 WithRouteKinds / WithPreloadKinds；Init 校验后写进 coreremote.Config。
	routeKinds   []entity.EntityKind
	preloadKinds []entity.EntityKind
}

type ModOption func(*RemoteEntityMod)

func WithBackend(backend entity.IRemoteEntityBackend) ModOption {
	return func(mod *RemoteEntityMod) { mod.backend = backend }
}

// WithMongoStorage supplies the only application-specific boundary (entity
// loading) and lets the mod build the fenced transactional storage backend
// from the registered Mongo capability.
func WithMongoStorage(loader entity.IRemoteEntityLoader) ModOption {
	return func(mod *RemoteEntityMod) { mod.mongoLoader = loader }
}

// WithForeignKinds 声明归属于别的服务的 Remote 托管 kind（联盟服务方案 §2.10 第 1 条）：本进程对它们不认领所有权、
// 不发写许可，写准入与 ClaimRemoteOwnership 返回 entity.ErrRemoteKindNotOwned。生成工程由实体注解 service=<name>
// 推出列表（每个服务传“归属于别的服务的 kind”）；手写装配直接传。不传 = 不限制，未声明归属的 kind 行为不变。
// Init 时校验一次：每个 kind 都必须是已注册的 Remote 托管 kind。
func WithForeignKinds(kinds ...entity.EntityKind) ModOption {
	return func(mod *RemoteEntityMod) { mod.foreignKinds = append(mod.foreignKinds, kinds...) }
}

// WithRouteKinds 声明本服务在 Redis 登记路由的 Remote 托管 kind（联盟服务方案 §2.7：声明了 service=<本服务> 的 kind，
// 生成器由同一次扫描推出，与 WithForeignKinds 同一种传法，不加 YAML 键）。本进程加载这些 kind 的独占实体后登记
// “实体 ID → sid + 所有权代际”（TTL 30s，每 10s 批量续期），转移出去、失去所有权与正常停机时按值删除；调用方经
// RouteSource 找 owner。不传 = 不登记，行为不变。Init 时校验一次：必须是已注册的 Remote 托管 kind，且不在
// WithForeignKinds 里。
func WithRouteKinds(kinds ...entity.EntityKind) ModOption {
	return func(mod *RemoteEntityMod) { mod.routeKinds = append(mod.routeKinds, kinds...) }
}

// WithPreloadKinds 声明起服预加载的 Remote 托管 kind（实体注解 preload=startup）：RemotePreloadMod 在启动时加载所有权
// 记录里 owner 是本 sid 的这些 kind 的实体并登记路由，完成前路由 RPC 的 owner Mod 不注册 handler。不传 = 只按需
// 冷加载。Init 时校验一次：必须是已注册的 Remote 托管 kind，且不在 WithForeignKinds 里；配置检查时要求同一服务装了
// NewRemotePreloadMod。
func WithPreloadKinds(kinds ...entity.EntityKind) ModOption {
	return func(mod *RemoteEntityMod) { mod.preloadKinds = append(mod.preloadKinds, kinds...) }
}

func NewRemoteEntityMod(localSid int32, opts ...ModOption) *RemoteEntityMod {
	mod := &RemoteEntityMod{localSid: localSid}
	for _, opt := range opts {
		if opt != nil {
			opt(mod)
		}
	}
	return mod
}

func (m *RemoteEntityMod) Name() app.ModName { return mods.ModRemoteEntity }

// ConfigSchema 声明 remote_entity.*（含与 Mirror 共用的快照段）与 Cluster 判断用的 redis.cluster_addrs。
func (m *RemoteEntityMod) ConfigSchema() app.ConfigSchema { return app.SchemaOf(entityConfig{}) }

func (m *RemoteEntityMod) Init(cfg *viper.Viper) error {
	var settings entityConfig
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return fmt.Errorf("remote_entity mod: %w", err)
	}
	if m.localSid == 0 {
		m.localSid = settings.Sid
	}
	if m.localSid == 0 {
		return fmt.Errorf("remote_entity mod: non-zero sid is required for ownership fencing")
	}
	re := settings.RemoteEntity
	m.cfg = coreremote.DefaultConfig()
	setPositive(&m.cfg.LockTTL, re.LockTTL)
	if re.LockKey != "" {
		m.cfg.LockKey = re.LockKey
	}
	setPositive(&m.cfg.RetryCount, re.RetryCount)
	setPositive(&m.cfg.RetryDelay, re.RetryDelay)
	setPositive(&m.cfg.OpTimeout, re.OpTimeout)
	setPositive(&m.cfg.VersionTTL, re.VersionTTL)
	setPositive(&m.cfg.UnlockRetryCount, re.UnlockRetryCount)
	setPositive(&m.cfg.UnlockRetryInterval, re.UnlockRetryInterval)
	setPositive(&m.cfg.FinalizeRetryInterval, re.FinalizeRetryInterval)
	setPositive(&m.cfg.FinalizeProjectionTimeout, re.FinalizeProjectionTimeout)
	setPositive(&m.cfg.OutboxTakeoverGrace, re.OutboxTakeoverGrace)
	setPositive(&m.cfg.MaxWriteBatch, re.MaxWriteBatch)
	re.snapshotConfig.apply(m.cfg)
	setPositive(&m.cfg.AsyncFinalizeCapacity, re.AsyncFinalizeCapacity)
	m.cfg.MaxConcurrentWrites = re.MaxConcurrentWrites
	setPositive(&m.cfg.AsyncFinalizeWorkers, re.AsyncFinalizeWorkers)
	setPositive(&m.cfg.OutboxPublishWorkers, re.OutboxPublishWorkers)
	setPositive(&m.cfg.TransactionTrackLimit, re.TransactionTrackLimit)
	setPositive(&m.cfg.TransactionTrackTTL, re.TransactionTrackTTL)
	setPositive(&m.cfg.WrapperCapacity, re.WrapperCapacity)
	setPositive(&m.cfg.WrapperIdleTTL, re.WrapperIdleTTL)
	// DAO 文档的库名映射由 DataEngine Mod 冻结，engine.Assemble 接 Remote 投影（remote_entity.atomic_store）时
	// 经 MongoStore.SetRemoteProjection 绑过来；存储未绑定就写 DAO 文档一律拒绝（dataengine.ErrDatabaseMapNotBound），
	// 不按逻辑库名写错库。
	for _, kind := range m.foreignKinds {
		if !entity.IsEntityKindRemoteManaged(kind) {
			return fmt.Errorf("remote_entity mod: foreign kind %d is not a registered Remote-managed (remote=managed) kind", kind)
		}
	}
	m.cfg.ForeignKinds = append([]entity.EntityKind(nil), m.foreignKinds...)
	routeKinds, err := m.ownedKinds("route", m.routeKinds)
	if err != nil {
		return err
	}
	preloadKinds, err := m.ownedKinds("preload", m.preloadKinds)
	if err != nil {
		return err
	}
	m.cfg.RouteKinds, m.cfg.PreloadKinds = routeKinds, preloadKinds
	m.mongoConfig = coreremote.MongoBackendConfig{Database: re.Mongo.Database, TransactionTTL: re.Mongo.TransactionTTL}
	return nil
}

// ownedKinds 校验 WithRouteKinds / WithPreloadKinds 的列表：已注册的 Remote 托管 kind、不归别的服务、不重复。
func (m *RemoteEntityMod) ownedKinds(option string, kinds []entity.EntityKind) ([]entity.EntityKind, error) {
	seen := make(map[entity.EntityKind]struct{}, len(kinds))
	out := make([]entity.EntityKind, 0, len(kinds))
	for _, kind := range kinds {
		if !entity.IsEntityKindRemoteManaged(kind) {
			return nil, fmt.Errorf("remote_entity mod: %s kind %d is not a registered Remote-managed (remote=managed) kind", option, kind)
		}
		for _, foreign := range m.foreignKinds {
			if foreign == kind {
				return nil, fmt.Errorf("remote_entity mod: %s kind %d is also declared foreign (owned by another service)", option, kind)
			}
		}
		if _, dup := seen[kind]; dup {
			continue
		}
		seen[kind] = struct{}{}
		out = append(out, kind)
	}
	return out, nil
}

// CheckConfigAcrossMods（app.ModConfigCrossChecker）：声明了预加载 kind 的服务必须装 RemotePreloadMod，否则这些 kind
// 不会被预加载、路由 RPC 也不会等它。
func (m *RemoteEntityMod) CheckConfigAcrossMods(_ *viper.Viper, registered func(app.ModName) bool) error {
	if m != nil && len(m.preloadKinds) > 0 && !registered(mods.ModRemoteEntityPreload) {
		return fmt.Errorf("remote_entity mod: preload kinds %v are declared (WithPreloadKinds) but %q is not installed; add wiring/remoteentity.NewRemotePreloadMod()", m.preloadKinds, mods.ModRemoteEntityPreload)
	}
	return nil
}

func (m *RemoteEntityMod) Provide(r *app.Registry) error {
	redis, ok := app.Lookup[fredis.IRedis](r, mods.ModRedis)
	if !ok {
		return fmt.Errorf("remote_entity mod: required capability %q not found", mods.ModRedis)
	}
	deps := coreremote.AssemblyDeps{Redis: redis, Backend: m.backend, Loader: m.mongoLoader}
	if m.backend == nil && m.mongoLoader != nil {
		mongoClient, ok := app.Lookup[fmongo.IMongo](r, mods.ModMongo)
		if !ok || mongoClient == nil {
			return fmt.Errorf("remote_entity mod: required capability %q not found", mods.ModMongo)
		}
		deps.Mongo = mongoClient
	}
	if failure, ok := app.Lookup[*app.RuntimeFailure](r, app.ModRuntimeFailure); ok && failure != nil {
		deps.OnFatal = func(err error) { failure.Fail(fmt.Errorf("remote_entity fatal release failure: %w", err)) }
	}
	// 持有 App 单实例锁时，把它的身份交给 Remote，同 sid 重启后第一次取锁即接管上一代进程留下的
	// 共享锁。只在 Remote 的 sid 就是单实例锁的 sid 时传（NewRemoteEntityMod 显式给了别的 sid 时没有这个保证）；
	// singleton.enabled=false 时没有这个能力，不接管，照旧按 lock_ttl 等待。
	if incarnation, ok := app.Lookup[app.SingletonIncarnation](r, mods.ModSingletonIncarnation); ok && incarnation.Sid == m.localSid {
		deps.Incarnation = &coreremote.ProcessIncarnation{Holder: incarnation.Key, Token: incarnation.Token}
	}
	asm, err := coreremote.Assemble(deps, m.cfg, m.localSid, m.mongoConfig)
	if err != nil {
		return err
	}
	m.asm = asm
	// 路由查找：Redis 登记 → 写 Manager 读持久所有权记录（本进程调别的实例上的路由 RPC 时用）。
	routes, err := newRouteResolver(redis, m.cfg.SnapshotL2KeyPrefix, asm.Manager)
	if err != nil {
		return fmt.Errorf("remote_entity mod: %w", err)
	}

	// Register into app registry
	if err := mods.RegisterAll(r,
		mods.Capability{Name: mods.ModRemoteEntity, Value: entity.IRemoteEntityManager(asm.Manager)},
		mods.Capability{Name: mods.ModRemoteEntityAtomicStore, Value: asm.AtomicStore},
		mods.Capability{Name: mods.ModRedisVLock, Value: asm.LockFactory},
		// 同进程的只读读取与只读服务用同一个能力名（Mirror 第 5 步）：业务读 DTO 的代码在两处一样。
		// 只读的 RemoteMirrorMod 再装进同一进程会撞这个名字、启动即失败——同一 sid 不开第二个客户端。
		mods.Capability{Name: mods.ModRemoteMirror, Value: entity.RemoteSnapshotReadOnly(asm.Manager.SnapshotClient())},
		mods.Capability{Name: mods.ModRemoteRoute, Value: routes},
	); err != nil {
		return err
	}
	if mongoClient, ok := app.Lookup[fmongo.IMongo](r, mods.ModMongo); ok && mongoClient != nil {
		publisher, err := coreremote.NewLocalViewPublisher(mongoClient, m.mongoConfig.Database, asm.Manager.SnapshotClient())
		if err != nil {
			return err
		}
		if err := r.Register(mods.ModLocalViewPublisher, publisher); err != nil {
			return err
		}
	}
	healthRegistry, ok := app.Lookup[*health.Registry](r, mods.ModHealth)
	if !ok || healthRegistry == nil {
		return fmt.Errorf("remote_entity mod: required capability %q not found", mods.ModHealth)
	}
	healthRegistry.Register("remote_entity", health.CheckerFunc(m.checkHealth))
	// remote_entity.empty_claims（D17 删空认领）是运维动作，与 entity.unload 一样挂到 App 的 admin 注册表，经 ops 的
	// /admin/execute 调用。
	commands, ok := app.Lookup[*admin.Registry](r, mods.ModAdmin)
	if !ok || commands == nil {
		return fmt.Errorf("remote_entity mod: required capability %q not found", mods.ModAdmin)
	}
	if err := coreremote.RegisterAdminCommands(commands, func() *coreremote.Manager { return asm.Manager }); err != nil {
		return fmt.Errorf("remote_entity mod: %w", err)
	}
	m.registry = r
	return nil
}

func (m *RemoteEntityMod) DependsOn() []app.ModName {
	// Mods only: health is a registry built-in, not a Mod.
	dependencies := []app.ModName{mods.ModRedis, mods.ModSyncBus}
	if m != nil && m.mongoLoader != nil && m.backend == nil {
		dependencies = append(dependencies, mods.ModMongo)
	}
	return dependencies
}

func (m *RemoteEntityMod) checkHealth(context.Context) health.Result {
	if m == nil || m.asm == nil || m.asm.Manager == nil {
		return health.Result{Status: health.StatusFail, Message: "not initialized"}
	}
	mgr := m.asm.Manager
	if err := mgr.FatalError(); err != nil {
		return health.Result{Status: health.StatusFail, Message: "fatal release failure", Err: err}
	}
	stats := mgr.Stats()
	localInterests, transactions, activeTransactions := stats.LocalInterests, stats.Transactions, stats.ActiveTransactions
	if (m.cfg.SnapshotInterestKeys > 0 && localInterests >= m.cfg.SnapshotInterestKeys) || (m.cfg.TransactionTrackLimit > 0 && activeTransactions >= m.cfg.TransactionTrackLimit) {
		return health.Result{Status: health.StatusFail, Message: fmt.Sprintf("capacity exhausted wrappers=%d local_interests=%d transactions=%d active_transactions=%d", stats.Wrappers, localInterests, transactions, activeTransactions)}
	}
	if stats.WriteLimit > 0 && stats.WritesInFlight >= stats.WriteLimit {
		return health.Result{Status: health.StatusDegraded, Message: fmt.Sprintf("write capacity exhausted writes_in_flight=%d write_limit=%d write_rejected=%d", stats.WritesInFlight, stats.WriteLimit, stats.WriteRejected)}
	}
	// snapshot_push=false 是显式退化（总线不能确认订阅，读取按需回源），interest_refused 是 O4 配额 / 表满
	// 拒绝的累计数（这些 key 按需读取）；两者都不影响健康状态。
	return health.Result{Status: health.StatusOK, Message: fmt.Sprintf("wrappers=%d capacity=%d local_interests=%d transactions=%d active_transactions=%d writes_in_flight=%d write_limit=%d write_rejected=%d snapshot_push=%v interest_refused=%d", stats.Wrappers, m.cfg.WrapperCapacity, localInterests, transactions, activeTransactions, stats.WritesInFlight, stats.WriteLimit, stats.WriteRejected, stats.SnapshotPush, stats.InterestRefused)}
}

func (m *RemoteEntityMod) Start() error {
	if m == nil || m.asm == nil {
		return fmt.Errorf("remote_entity mod: not provided")
	}
	if m.registry == nil {
		return fmt.Errorf("remote_entity mod: registry is not configured")
	}
	bus, ok := app.Lookup[fsyncbus.ISyncBus](m.registry, mods.ModSyncBus)
	if !ok {
		return fmt.Errorf("remote_entity mod: required capability %q not found", mods.ModSyncBus)
	}
	if err := m.asm.Start(fctx.BaseContext(), bus); err != nil {
		return fmt.Errorf("remote_entity mod: %w", err)
	}
	slog.Info("remote_entity mod: started",
		"sid", m.localSid,
		"lock_key", m.cfg.LockKey,
		"lock_ttl", m.cfg.LockTTL,
		"op_timeout", m.cfg.OpTimeout,
	)
	return nil
}

func (m *RemoteEntityMod) Stop() {
	if err := m.StopWithContext(fctx.BaseContext()); err != nil {
		slog.Warn("remote_entity mod: stop failed", "err", err)
	}
}

func (m *RemoteEntityMod) StopWithContext(ctx context.Context) error {
	if m == nil || m.asm == nil {
		return nil
	}
	if ctx == nil {
		ctx = fctx.BaseContext()
	}
	// 停止失败（ctx 到期时 finalizer / 复制 handler 还没排空）保留 Assembly，之后的 Stop 再等；只有真的
	// 停完才记 “stopped”。
	if err := m.asm.Stop(ctx); err != nil {
		slog.Warn("remote_entity mod: stop incomplete", "err", err)
		return err
	}
	slog.Info("remote_entity mod: stopped")
	return nil
}
