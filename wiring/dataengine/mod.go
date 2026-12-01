package dataengine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	coredata "github.com/tjbdwanghaibo/roost-core/framework/dataengine"
	engine "github.com/tjbdwanghaibo/roost-core/framework/dataengine/engine"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	corenest "github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/framework/nestwal"
	coresaga "github.com/tjbdwanghaibo/roost-core/framework/saga"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/admin"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/health"
	fmongo "github.com/tjbdwanghaibo/roost-core/infra/storage/mongo"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// Mod parses configuration, looks up the Mongo / JetStream / Remote Entity
// capabilities, hands them to core's engine.Assemble and forwards lifecycle
// calls. Construction order and failure rollback live in core.
type Mod struct {
	remoteEnabled bool
	access        *entity.ManagerAccess
	// resolver 是 WithDatabaseResolver 注册的映射回调，Init 时对每个声明的逻辑库各调用一次。
	resolver coredata.DatabaseResolver
	cfg      modConfig
	registry *app.Registry
	asm      *engine.Assembly
	// bestEffort 发送 best_effort effect（corenest.BestEffortEffectPublisher）；Provide 建、Start 起、Stop 排空。
	bestEffort *bestEffortPublisher

	fatalMu  sync.RWMutex
	fatalErr error

	// localExecutor 由 Nest 构造时绑定（mod 是 Nest 的 committer），转交给启动后才创建的 Projector。
	localExecutor atomic.Pointer[func(func()) error]
}

type ModOption func(*Mod)

func WithEntityAccess(access *entity.ManagerAccess) ModOption {
	return func(mod *Mod) { mod.access = access }
}

func WithRemoteProjection(enabled bool) ModOption {
	return func(mod *Mod) { mod.remoteEnabled = enabled }
}

// WithDatabaseResolver 注册逻辑库 → 物理库的回调（与配置 dataengine.databases 合并）：Init 时对代码声明的
// 每个逻辑库调用一次。同一逻辑库只能有一个来源：配置没写的逻辑库取回调返回的非空物理名；配置写了的，回调
// 返回空串或相同的值沿用配置，返回不同的值拒绝启动（报错点名逻辑库与两个值）。返回空串且配置也没写时用逻辑名
// 本身并告警；返回错误则拒绝启动。冲突只能在 Init 判断，--check-config 不调用回调、发现不了。运行中只查 Init
// 时冻结的表，不再调用它。
func WithDatabaseResolver(resolver func(logical string) (string, error)) ModOption {
	return func(mod *Mod) { mod.resolver = resolver }
}

type modConfig struct {
	mongo           engine.MongoStoreConfig // mongo.Databases 是 Init 时冻结的映射表
	wal             nestwal.Options
	projector       engine.ProjectorOptions
	outbox          engine.OutboxWorkerOptions
	effectPrefix    string
	effectStream    fnats.JetStreamConfig
	bestEffortQueue int
	startupTimeout  time.Duration
	shutdownTimeout time.Duration
	pipelined       engine.PipelinedRuntimeConfig
}

func NewMod(options ...ModOption) *Mod {
	mod := &Mod{}
	for _, option := range options {
		if option != nil {
			option(mod)
		}
	}
	return mod
}

func (mod *Mod) Name() app.ModName { return mods.ModDataEngine }

// DependsOn names Mods only. The health registry this Mod publishes into is a
// built-in of every app.Registry, not a Mod, and app resolves dependencies by
// Mod NAME — so declaring mods.ModHealth here made every process that
// assembled the data engine fail at startup with
// `unknown mod dependency "health"` (found by the first generated project
// that was actually started).
func (mod *Mod) DependsOn() []app.ModName { return nil }

// OptionalDependsOn orders this Mod after the Mods whose capabilities it
// loads: Mongo, NATS (JetStream is the NATS Mod's capability, not a Mod of
// its own), Remote Entity and Mirror. The latter can publish local DAO views without managed ownership.
func (mod *Mod) OptionalDependsOn() []app.ModName {
	// ModAccountServingGuard：合服后误启动的 game 在打开 WAL 与 outbox 之前被拒绝（wiring/account.ServingGuardMod）。
	deps := []app.ModName{mods.ModMongo, mods.ModNats, mods.ModAccountServingGuard, mods.ModRemoteEntity, mods.ModRemoteMirror}
	return deps
}

// EffectsConfig 是 dataengine.effects.* 的声明：效果流（ROOST_EFFECTS）的主题前缀、名字与保留期。
// saga Mod 与 SubscribeEffects 经 LoadEffectsConfig / EffectSettings 读同一份，两边对流的理解不会分叉。
type EffectsConfig struct {
	SubjectPrefix   string        `config:"subject_prefix" shared:"dataengine.effects.subject_prefix" default:"roost.effect" example:"{project}.effect"`
	Stream          string        `config:"stream" shared:"dataengine.effects.stream" default:"ROOST_EFFECTS" example:"{PROJECT}_EFFECTS"`
	MaxAge          time.Duration `config:"max_age" default:"168h" min:"1ns" example:"168h"`
	MaxBytes        int64         `config:"max_bytes" default:"8589934592" min:"1" example:"8589934592"`
	DuplicateWindow time.Duration `config:"duplicate_window" default:"10m" min:"1ns" example:"10m"`
	Replicas        int           `config:"replicas" default:"1" min:"1" example:"1"`
	// BestEffortQueue 是 best_effort effect（nest.EffectBestEffort）的进程内发送队列：事务持久之后入队，一个后台 goroutine
	// 经 NATS 发出；满了丢弃并计 dataengine.effects.best_effort_total{result="dropped"}。
	BestEffortQueue int `config:"best_effort_queue" default:"8192" min:"1" example:"8192" help:"best_effort effect 的进程内发送队列容量：事务持久之后入队、经 NATS（不经 JetStream / outbox）发出一次，\n队列满时丢弃并计 dataengine.effects.best_effort_total{result=\"dropped\"}（至多一次，见 docs/framework/impl/03-dataengine.md“effect 持久性与顺序”）"`
}

// config 是 wiring/dataengine 读的键（维护者决定）。数字与时长写 0 的取 core 缺省（声明里 min:"0" 的键）；
// 其余键的缺省值就是声明的 default，写 0 或负数拒绝。
type config struct {
	app.ServiceIdentity
	mods.PersistenceConfig
	mods.MongoDatabasePrefix                 // mongo.database_prefix：与 Mongo Mod 同一份声明，这里只用来核对加前缀后的库名长度
	Database                 string          `config:"dataengine.database" default:"game" example:"game" help:"Data Engine 自己的集合（receipts / transactions / outbox）所在的库。写不带前缀的名字：Mongo 里是 <mongo.database_prefix>_<库名>，\n生成配置的前缀是工程名，所以共用一个 Mongo 的不同工程不撞库"`
	Databases                DatabasesConfig `config:"dataengine.databases" example:"{main: game}" help:"DAO 逻辑库（标记里的 db=）→ 库名（不带前缀，Mongo 里再加 mongo.database_prefix）。没写的逻辑库库名就是逻辑名本身；生成配置把骨架的 main 映射到 game。\n只认代码声明过的逻辑库；物理名不能是系统库，按 sid 分库时加上 _<sid> 不超过 63 字节；两个逻辑库不能映射到同一个物理库。\nWAL 里有未投影记录时改映射会拒绝启动：先停写排空 WAL、迁移数据再改（docs/framework/PLAYER-MIGRATION.md）"`
	StartupTimeout           time.Duration   `config:"dataengine.startup_timeout" default:"60s" min:"1ns" example:"60s" help:"启动排空（把 WAL 里未投影的记录写进 Mongo）的期限，期限内遇到写冲突等错误会退避重试。\n被 kill -9 的进程留下的 Mongo 事务最晚在 1.5 × transactionLifetimeLimitSeconds 才被服务端回收\n（部署要求 20s，即最晚 30s），缺省 60s 在此之上留 30s 余量。生成的部署启动等待按它计算：调大时同步调大"`
	ShutdownTimeout          time.Duration   `config:"dataengine.shutdown_timeout" default:"30s" min:"1ns" example:"30s" help:"Stop budget declared to the App for draining WAL and projection; granted from\nshutdown.total_timeout after a 3s floor for each other Mod (scaled down with a warning\nonly when the rest cannot cover it). The generated shutdown.total_timeout counts it:\nraise that too when raising this."`
	TransactionReceiptTTL    time.Duration   `config:"dataengine.transaction_receipt_ttl" default:"720h" min:"1ns" example:"720h"`
	ReceiptTTL               time.Duration   `config:"dataengine.receipt_ttl" default:"720h" min:"1ns" example:"720h"`
	WAL                      struct {
		Dir                 string        `config:"dir" help:"不写取 data/wal/<服务>/<sid>；显式写时只给一个进程用（见 dataengine.wal）"`
		SegmentBytes        int64         `config:"segment_bytes" min:"0" example:"268435456"`
		MaxDiskBytes        int64         `config:"max_disk_bytes" min:"0" example:"8589934592"`
		MaxUnackedAge       time.Duration `config:"max_unacked_age" min:"0" example:"24h"`
		QueueCapacity       int           `config:"queue_capacity" min:"0" example:"8192"`
		GroupCommitInterval time.Duration `config:"group_commit_interval" min:"0" example:"2ms"`
	} `config:"dataengine.wal" help:"dir 不写取 data/wal/<服务>/<sid>（服务即 server_type，相对进程工作目录），每个服务的每个 sid 一个目录；生成的开发配置因此不写 dir。\n显式写的 dir 只能给一个进程用（WAL 对目录加独占锁，第二个进程启动即失败），同一份配置用 --sid 起多个进程时不要写"`
	Projection struct {
		Workers              int           `config:"workers" min:"1" max:"64" help:"投影器按实体分片并行的通道数（同时在途的投影调用数）。不写取缺省 32；1 = 串行投影（含 Remote 记录）。\n冲突键（同一实体、回执、effect；effect_order: wal 时再加全部带 effect 的记录）相交的记录保持 WAL 顺序，checkpoint 只确认连续成功前缀"`
		EffectOrder          string        `config:"effect_order" default:"entity" enum:"entity|wal" help:"带 effect 的记录之间按什么范围保持 WAL 顺序（只在 workers > 1 时起作用）。entity（缺省）：写同一实体、同一回执、同一 effect 的记录之间按 WAL 顺序，\n不相干实体的带 effect 记录并行投影，effect 进 outbox 的先后可能与 WAL 不同（outbox 发布与 JetStream 消费本来不保证全局顺序）；\nwal：全部带 effect 的记录按 WAL 顺序逐条投影、按 WAL 顺序暂存（2026-11-05 前的行为），只给依赖“不同实体的 effect 按 WAL 顺序”的进程打开"`
		BatchRecords         int           `config:"batch_records" min:"0" example:"256"`
		BatchBytes           int           `config:"batch_bytes" min:"0"`
		ReadBytes            int           `config:"read_bytes" min:"0"`
		RetryMin             time.Duration `config:"retry_min" min:"0" example:"100ms"`
		RetryMax             time.Duration `config:"retry_max" min:"0" example:"5s"`
		CheckpointRecords    int           `config:"checkpoint_records" min:"0"`
		CheckpointInterval   time.Duration `config:"checkpoint_interval" min:"0"`
		BackgroundCheckpoint bool          `config:"background_checkpoint" default:"true" help:"一轮回放内由单个后台写者确认已投影的可重放前缀（WAL.Ack 同步契约不变，未确认额度在 checkpoint 持久成功后才释放，\n快路记录、含快路的并行窗口与每轮退出仍等确认，回放返回前写者已排空）。缺省 true（维护者 2026-11-14 决定；M-19 开 / 关对照无退步也未见收益）；false 回到逐单元同步确认"`
		MaxUnackedRecords    int64         `config:"max_unacked_records" min:"0" example:"20000" help:"未投影 WAL 记录数的硬上限（0 不限）：到上限时新的 Nest 提交在 WAL 准入前被拒。同进程有 saga Mod 且准入开启时必须 > 0 且 ≥ 4 × saga.admission.high_records"`
		WarnUnackedRecords   int64         `config:"warn_unacked_records" min:"0"`
	} `config:"dataengine.projection"`
	Outbox struct {
		Owner           string        `config:"owner" help:"不写取 dataengine-<sid>"`
		Workers         int           `config:"workers" default:"8" min:"1" example:"8" help:"effect outbox 发布 worker 数（每个 worker 一批认领、发布、确认）。缺省 8（2026-11-05 由 2 调大，压测后再定：2 个 worker 在本机约 330 次/秒开始积压）"`
		BatchSize       int           `config:"batch_size" default:"64" min:"1" example:"64"`
		LeaseDuration   time.Duration `config:"lease_duration" default:"30s" min:"1ns" example:"30s"`
		PollInterval    time.Duration `config:"poll_interval" default:"100ms" min:"1ns" example:"100ms"`
		RetryMin        time.Duration `config:"retry_min" default:"1s" min:"1ns" example:"1s"`
		RetryMax        time.Duration `config:"retry_max" default:"1m" min:"1ns" example:"1m"`
		MaxPending      int64         `config:"max_pending" min:"0" example:"1000000"`
		MaxOldestAge    time.Duration `config:"max_oldest_age" min:"0" example:"30m"`
		BacklogInterval time.Duration `config:"backlog_interval" default:"1s" min:"1ns"`
	} `config:"dataengine.outbox"`
	Effects        EffectsConfig `config:"dataengine.effects"`
	EffectConsumer struct {
		Workers int `config:"workers" default:"16" min:"1" max:"1024" help:"wiring/dataengine.SubscribeEffects 的每个 effect 消费者在本进程同时在跑的 handler 数（EffectConsumer.Workers 不写时取它）。\n同一实体（信封 Key）的 effect 仍按到达顺序逐条处理，不同实体并发；1 = 逐条处理（2026-11-05 之前的行为）。\n已接纳未结算的 effect 不超过消费者的 MaxAckPending（缺省 256）"`
	} `config:"dataengine.effect_consumer"`
	Pipelined struct {
		Allowlist          []string `config:"allowlist" example:"[]" help:"允许 durability=pipelined 的 handler；空表示全部允许。声明 pipelined 的 saga 原生步骤 handler 由框架自动加入，不用写"`
		AsyncWorkers       int      `config:"async_workers" min:"0" example:"8" help:"异步完成池的 worker 数（0 取缺省 4）。异步完成给本进程声明 durability=pipelined 的 saga 原生步骤 handler 与声明\ncompletion=async 的 pipelined handler 用，没有这两类 handler 时不建完成池、本项不起作用"`
		AsyncQueueCapacity int      `config:"async_queue_capacity" min:"0" example:"4096" help:"完成队列容量（0 取缺省 8192）；队列满时该事务降级为在派发 worker 上等 WAL，计 nest.pipelined.async_total{result=\"degraded\"}"`
	} `config:"nest.pipelined"`
}

// DatabasesConfig 是 dataengine.databases：DAO 逻辑库名 → Mongo 物理库名。
type DatabasesConfig map[string]string

// ValidateConfig：告警水位不能高于硬上限；嵌入的持久化选择也要检查（自己定义了 ValidateConfig，提升的那个被遮住）；
// dataengine.databases 按本进程声明的逻辑库与 sid 校验（--check-config 与 doctor 走同一份规则，回调只在 Init 时调用）。
func (c *config) ValidateConfig(production bool) error {
	if err := c.PersistenceConfig.ValidateConfig(production); err != nil {
		return err
	}
	if err := coredata.ValidateDatabaseConfig(coredata.DeclaredDatabases(), c.Databases, c.Sid); err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	if err := c.CheckDatabasePrefix(); err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	// 回调在配置检查时不调用：没有配置映射的逻辑库按逻辑名核对（回调给的名字在 Init 合成映射表后再核对一次）。
	configured := make([]coredata.DatabaseMapping, 0, len(c.Databases))
	for _, database := range coredata.DeclaredDatabases() {
		physical, ok := c.Databases[database.Name]
		if !ok {
			physical = database.Name
		}
		configured = append(configured, coredata.DatabaseMapping{Logical: database.Name, Physical: physical})
	}
	if err := checkPrefixedDatabases(c.DatabasePrefix, configured, c.Database, c.Sid); err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	if c.Projection.MaxUnackedRecords > 0 && c.Projection.WarnUnackedRecords > c.Projection.MaxUnackedRecords {
		return errors.New("dataengine mod: invalid projection checkpoint or backlog limits: warn_unacked_records exceeds max_unacked_records")
	}
	return (engine.AssemblyConfig{
		Mongo: engine.MongoStoreConfig{TransactionReceiptTTL: c.TransactionReceiptTTL},
		WAL:   nestwal.Options{MaxUnackedAge: c.WAL.MaxUnackedAge},
	}).ValidateReceiptRetention()
}

// ConfigSchema 声明 dataengine.*、nest.pipelined.* 与持久化引擎的选择。
func (mod *Mod) ConfigSchema() app.ConfigSchema { return app.SchemaOf(config{}) }

func (mod *Mod) Init(cfg *viper.Viper) error {
	var settings config
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	pipelined := pipelinedSettings(settings, coresaga.PipelinedNativeStepHandlers())
	sid := settings.Sid
	dir, err := walDir(settings.WAL.Dir, settings.ServerType, sid)
	if err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	wal := nestwal.DefaultOptions(dir)
	if value := settings.WAL.SegmentBytes; value > 0 {
		wal.SegmentBytes = value
	}
	if value := settings.WAL.QueueCapacity; value > 0 {
		wal.QueueCapacity = value
	}
	if value := settings.WAL.GroupCommitInterval; value > 0 {
		wal.GroupCommitInterval = value
	}
	if value := settings.WAL.MaxDiskBytes; value > 0 {
		wal.MaxDiskBytes = value
	}
	if value := settings.WAL.MaxUnackedAge; value > 0 {
		wal.MaxUnackedAge = value
	}
	wal.OnFatal = mod.onFatal
	projection := settings.Projection
	projector := engine.DefaultProjectorOptions()
	if projection.Workers > 0 {
		projector.ProjectionWorkers = projection.Workers
	}
	projector.EffectOrder = engine.EffectOrder(projection.EffectOrder)
	if projection.RetryMin > 0 {
		projector.RetryMin = projection.RetryMin
	}
	if projection.RetryMax > 0 {
		projector.RetryMax = projection.RetryMax
	}
	if projection.BatchRecords > 0 {
		projector.ReplayBatchRecords = projection.BatchRecords
	}
	if projection.BatchBytes > 0 {
		projector.ReplayBatchBytes = projection.BatchBytes
	}
	if projection.ReadBytes > 0 {
		projector.ReplayReadBytes = projection.ReadBytes
	}
	if projection.CheckpointRecords > 0 {
		projector.CheckpointRecords = projection.CheckpointRecords
	}
	if projection.CheckpointInterval > 0 {
		projector.CheckpointInterval = projection.CheckpointInterval
	}
	projector.MaxUnackedRecords = uint64(projection.MaxUnackedRecords)
	projector.BackgroundCheckpoint = projection.BackgroundCheckpoint
	projector.WarnUnackedRecords = uint64(projection.WarnUnackedRecords)
	projector.OnFatal = mod.onFatal
	owner := settings.Outbox.Owner
	if owner == "" {
		owner = fmt.Sprintf("dataengine-%d", sid)
	}
	outbox := engine.OutboxWorkerOptions{
		Owner: owner, Workers: settings.Outbox.Workers, BatchSize: settings.Outbox.BatchSize,
		LeaseDuration: settings.Outbox.LeaseDuration, PollInterval: settings.Outbox.PollInterval,
		RetryMin: settings.Outbox.RetryMin, RetryMax: settings.Outbox.RetryMax,
		MaxPending: settings.Outbox.MaxPending, MaxOldestAge: settings.Outbox.MaxOldestAge,
		BacklogInterval: settings.Outbox.BacklogInterval,
		OnHardLimit:     mod.onFatal,
	}
	databases, err := NewDatabaseMap(settings.Databases, settings.DatabasePrefix, sid, mod.resolver)
	if err != nil {
		return err
	}
	if err := checkPrefixedDatabases(settings.DatabasePrefix, databases.Entries(), settings.Database, sid); err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	effects := settings.Effects
	prefix := effects.subjectPrefix()
	mod.cfg = modConfig{
		mongo: engine.MongoStoreConfig{DefaultDatabase: settings.Database, Databases: databases, ServerID: sid,
			TransactionReceiptTTL: settings.TransactionReceiptTTL, ReceiptTTL: settings.ReceiptTTL},
		wal: wal, projector: projector, outbox: outbox, effectPrefix: prefix, bestEffortQueue: effects.BestEffortQueue,
		effectStream: fnats.JetStreamConfig{
			Name: effects.Stream, Subjects: []string{prefix + ".>"}, Storage: fnats.JetStreamStorageFile,
			MaxAge: effects.MaxAge, Duplicates: effects.DuplicateWindow, Replicas: effects.Replicas, MaxBytes: effects.MaxBytes,
		},
		startupTimeout:  settings.StartupTimeout,
		shutdownTimeout: settings.ShutdownTimeout,
		pipelined:       pipelined,
	}
	return nil
}

// pipelinedSettings 由 nest.pipelined.* 与本进程登记的 pipelined 原生步骤 handler（saga.PipelinedNativeStepHandlers）
// 得出 Nest 的 pipelined 设置（维护者 2026-10-29 决定：Nest 异步完成按 handler 生效；saga 原生步骤由这里放进名单，其他
// handler 照旧，包括自己声明 pipelined 的——它们仍在派发 worker 上等票据，不会悄悄得到异步完成。业务 handler 要异步完成
// 得在自己的 HandlerMeta 显式声明 AsyncCompletion（//roost:nest completion=async，2026-11-15 批次），不经这里）。
//
//   - 白名单：配置写了名单时把这些原生步骤补进去；没写（空 = 全部允许）时不动——补名字会把“全部允许”收窄成只剩原生步骤，
//     改变别的 handler 的行为。
//   - 异步完成名单就是这些原生步骤，没有配置项：没有这类原生步骤、也没有 handler 声明 AsyncCompletion 时 Nest 不建完成池。
//
// 声明 strict 的原生步骤不在名单里，不受这里影响。规则只在这里（Init）执行一次，engine.Runtime 与 NestOptions 用结果。
func pipelinedSettings(settings config, nativeSteps []string) engine.PipelinedRuntimeConfig {
	result := engine.PipelinedRuntimeConfig{
		Allowlist:    settings.Pipelined.Allowlist,
		AsyncWorkers: settings.Pipelined.AsyncWorkers, AsyncQueueCap: settings.Pipelined.AsyncQueueCapacity,
	}
	if len(nativeSteps) == 0 {
		return result
	}
	result.AsyncHandlers = slices.Clone(nativeSteps)
	if len(result.Allowlist) > 0 {
		allowlist := slices.Clone(result.Allowlist)
		for _, name := range nativeSteps {
			if !slices.Contains(allowlist, name) {
				allowlist = append(allowlist, name)
			}
		}
		result.Allowlist = allowlist
	}
	slog.Info("dataengine mod: saga native steps use pipelined durability with Nest async completion",
		"handlers", nativeSteps, "allowlist_configured", len(settings.Pipelined.Allowlist) > 0)
	return result
}

// subjectPrefix 是去掉首尾点的主题前缀；只写了点时取缺省。
func (c EffectsConfig) subjectPrefix() string {
	if prefix := strings.Trim(c.SubjectPrefix, "."); prefix != "" {
		return prefix
	}
	return "roost.effect"
}

func (mod *Mod) Provide(registry *app.Registry) error {
	if registry == nil {
		return errors.New("dataengine mod: nil registry")
	}
	if mod.access == nil || mod.access.Manager() == nil {
		return errors.New("dataengine mod: service-scoped entity access is required")
	}
	mongoClient, ok := app.Lookup[fmongo.IMongo](registry, mods.ModMongo)
	if !ok || mongoClient == nil {
		return fmt.Errorf("dataengine mod: capability %q not found", mods.ModMongo)
	}
	jetStream, ok := app.Lookup[fnats.IJetStream](registry, mods.ModNatsJetStream)
	if !ok || jetStream == nil {
		return fmt.Errorf("dataengine mod: capability %q not found", mods.ModNatsJetStream)
	}
	deps := engine.AssemblyDeps{Mongo: mongoClient, JetStream: jetStream, Access: mod.access, OnFatal: mod.onFatal, LocalExecutor: mod.runLocal}
	deps.LocalViews, _ = app.Lookup[coredata.LocalViewPublisher](registry, mods.ModLocalViewPublisher)
	if mod.remoteEnabled {
		manager, ok := app.Lookup[entity.IRemoteEntityManager](registry, mods.ModRemoteEntity)
		if !ok || manager == nil {
			return fmt.Errorf("dataengine mod: capability %q not found", mods.ModRemoteEntity)
		}
		remoteStore, ok := app.Lookup[engine.RemoteProjectionStore](registry, mods.ModRemoteEntityAtomicStore)
		if !ok || remoteStore == nil {
			return fmt.Errorf("dataengine mod: capability %q not found", mods.ModRemoteEntityAtomicStore)
		}
		deps.RemoteManager, deps.RemoteStore = manager, remoteStore
	}
	// Remote 写 DAO 文档与投影用同一张冻结的表：engine.Assemble 经 MongoStore.SetRemoteProjection 绑给 Remote 存储
	// （Remote 存储先于本 Mod Provide，写入只在 Start 之后发生）；Remote 存储已绑另一张表时这里报错。
	asm, err := engine.Assemble(deps, engine.AssemblyConfig{
		Mongo: mod.cfg.mongo, WAL: mod.cfg.wal, Projector: mod.cfg.projector, Outbox: mod.cfg.outbox,
		EffectPrefix: mod.cfg.effectPrefix, EffectStream: mod.cfg.effectStream, Pipelined: mod.cfg.pipelined,
	})
	if err != nil {
		return err
	}
	mod.registry, mod.asm = registry, asm
	// best_effort effect 经 NATS 核心发布。NATS Mod 总是同时登记 JetStream 与核心客户端；只给了 JetStream 的装配（测试）
	// 没有发送端：入队时计 result="unavailable" 并告警，不让事务失败。
	if natsClient, ok := app.Lookup[fnats.IClient](registry, mods.ModNats); ok && natsClient != nil {
		mod.bestEffort = newBestEffortPublisher(natsClient, mod.cfg.effectPrefix, mod.cfg.bestEffortQueue)
	}
	if err := mods.RegisterAll(registry,
		mods.Capability{Name: mods.ModDataEngine, Value: mod},
		mods.Capability{Name: mods.ModDataEngineDatabases, Value: mod.cfg.mongo.Databases},
	); err != nil {
		return err
	}
	healthRegistry, ok := app.Lookup[*health.Registry](registry, mods.ModHealth)
	if !ok || healthRegistry == nil {
		return fmt.Errorf("dataengine mod: capability %q not found", mods.ModHealth)
	}
	healthRegistry.Register("dataengine", health.CheckerFunc(mod.checkHealth))
	// entity.unload（D16）是运维动作，由框架挂到 App 的 admin 注册表（与 configdata.* 相同），经 ops 的 /admin/execute
	// 调用；Runtime 在 Start 之后才存在，命令执行时再取。
	commands, ok := app.Lookup[*admin.Registry](registry, mods.ModAdmin)
	if !ok || commands == nil {
		return fmt.Errorf("dataengine mod: capability %q not found", mods.ModAdmin)
	}
	if err := engine.RegisterAdminCommands(commands, mod.Runtime); err != nil {
		return fmt.Errorf("dataengine mod: %w", err)
	}
	return nil
}

func (mod *Mod) Start() error {
	if mod == nil || mod.asm == nil {
		return errors.New("dataengine mod: not provided")
	}
	ctx, cancel := context.WithTimeout(context.Background(), mod.cfg.startupTimeout)
	defer cancel()
	if err := mod.asm.Start(ctx); err != nil {
		return err
	}
	mod.bestEffort.start()
	return nil
}

func (mod *Mod) Stop() {
	if mod == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), mod.cfg.shutdownTimeout)
	defer cancel()
	_ = mod.StopWithContext(ctx)
}

// StopBudget 声明 dataengine.shutdown_timeout 为 App 停机预算（app.ModStopBudgetProvider）：
// App 在 shutdown.total_timeout 扣除其他未声明 Mod 的固定保底后优先把这段时间给 StopWithContext
// 排空 WAL 与投影，不够时按比例缩放并告警。未 Init 时为 0，即不声明。
func (mod *Mod) StopBudget() time.Duration {
	if mod == nil {
		return 0
	}
	return mod.cfg.shutdownTimeout
}

func (mod *Mod) StopWithContext(ctx context.Context) error {
	if mod == nil {
		return nil
	}
	if err := mod.asm.Shutdown(ctx); err != nil {
		return err
	}
	// Nest 已先停（App 停机顺序），不会再有 best_effort effect 入队：把队列里剩下的在 ctx 内发完。
	return mod.bestEffort.stop(ctx)
}

// PublishBestEffort 实现 corenest.BestEffortEffectPublisher：只入队（可能在快池上调用），见 bestEffortPublisher。
func (mod *Mod) PublishBestEffort(transactionID corenest.TransactionID, effects []corenest.Effect) {
	if mod == nil {
		return
	}
	mod.bestEffort.enqueue(transactionID, effects)
}

func (mod *Mod) Runtime() *engine.Runtime {
	if mod == nil {
		return nil
	}
	return mod.asm.Runtime()
}

// WaitEntityProjection 等待本进程 WAL 中该实体（完整 Entity ID）的在途投影落库，
// 是跨进程交出实体所有权前的屏障：另一进程接手时只从 Mongo
// 读取，本进程已确认但未投影的事务不会被它看到。只跟踪本进程的在途记录；
// 投影失败、Runtime 未就绪或 WAL 不健康都返回错误，调用方应保留所有权并重试。
// 会阻塞，只能在 io 池或独立 goroutine 调用，业务 worker 上调用会 fail-fast。
func (mod *Mod) WaitEntityProjection(ctx context.Context, entityID int64) error {
	runtime := mod.Runtime()
	if runtime == nil {
		return errors.New("dataengine mod: not provided")
	}
	return runtime.WaitEntityProjection(ctx, entityID)
}

// EntityHandOff 是一次成立的交出（engine.EntityHandOff）：屏障保持到它的 Release。
type EntityHandOff = engine.EntityHandOff

// ErrEntityHandedOff 是写到已交出实体的事务拿到的错误（engine.ErrEntityHandedOff，同时满足 nest.ErrCommitRejected）：
// 不是“稍后重试”，这个实体在 Release 之前不归本进程写。交出还在进行时拿到的是可重试的 dataengine.ErrEntityUnloading。
var ErrEntityHandedOff = engine.ErrEntityHandedOff

// HandOffEntity 把实体（完整 Entity ID）的写权从本进程交出去（engine.Runtime.HandOffEntity，单个玩家换服的源服一侧）：
// 等它在本进程已准入的写入全部落库、WAL checkpoint 盖过它们，把它从内存卸载，并从此拒绝写到它的事务
// （ErrEntityHandedOff），直到返回值的 Release 或进程退出。实体不在内存里时同样立屏障。屏障不持久：进程重启后
// 是否还能写这个实体，由调用方的权威（换服是 account 的绑定）在准入时回答。
//
// 用法：先断开该实体的会话、离开场景、退订（仍有 Sync 订阅者时框架会把它重新加载回来，只读、可能落后于库），再
// 交出，成功后才让下一个写者接手；交出被放弃或实体后来回到本进程时调用 Release（它先卸载期间加载回来的实例）。
// 两者都会等待，只能在 io 池或独立 goroutine 调用，业务 worker 上直接返回 fctx.ErrBlockingInBusinessWorker；
// 失败（engine.ErrEntityUnloadBusy / ErrEntityUnloadTimeout 等）是确定的“没有交出”，返回 nil 与错误、屏障已撤销，
// 调用方保留写权并重试或放弃。对已交出的实体再次调用是幂等的。
func (mod *Mod) HandOffEntity(ctx context.Context, entityID int64) (*EntityHandOff, error) {
	runtime := mod.Runtime()
	if runtime == nil {
		return nil, errors.New("dataengine mod: not provided")
	}
	return runtime.HandOffEntity(ctx, entityID)
}

// EntityCopy 是一次搬档的结果（engine.EntityCopy）。
type EntityCopy = engine.EntityCopy

// EntityCopyDocument 是一次搬档里的一份文档（engine.EntityCopyDocument）。
type EntityCopyDocument = engine.EntityCopyDocument

// EntityCopyUnknown 是复制出错、结果未知时文档的去向：它可能已经写进目标库（engine.EntityCopyUnknown）。
// 只有 Mongo 提交结果未知时才连同错误返回这些文档，调用方重做复制，或按凭据清理。
const EntityCopyUnknown = engine.EntityCopyUnknown

// ErrEntityCopyConflict：目标服的库里已有这个实体的另一个版本，不覆盖时拒绝（engine.ErrEntityCopyConflict）。
var ErrEntityCopyConflict = engine.ErrEntityCopyConflict

// ErrLocalEntityKind：kind 不是本服库里的本地持久实体（没有登记 builder、不落库、主 DAO 不是 dbscope=sid），
// 不能按本服列出或预加载（engine.ErrLocalPreloadKind）。这是配置问题，重试不会变。
var ErrLocalEntityKind = engine.ErrLocalPreloadKind

// CopyHandedOffEntity 把本进程已交出（HandOffEntity 成立、未 Release）的实体的 dbscope=sid 文档复制到 sid=to 的库
// （engine.Runtime.CopyHandedOffEntity，换服的搬档）。overwrite 只在“account 仍绑在本服、换服在途”时用。
// 仅在提交结果未知时返回的结果列出可能已经写进目标库的文档（EntityCopyUnknown）。
// 会等待，只能在 io 池或独立 goroutine 调用。
func (mod *Mod) CopyHandedOffEntity(ctx context.Context, entityID int64, to int32, overwrite bool) (EntityCopy, error) {
	runtime := mod.Runtime()
	if runtime == nil {
		return EntityCopy{}, errors.New("dataengine mod: not provided")
	}
	return runtime.CopyHandedOffEntity(ctx, entityID, to, overwrite)
}

// CopyFence identifies the destination binding generation and transfer ID.
type CopyFence = engine.CopyFence

// CopyForTransfer couples the copy and subsequent cleanup with the account generation.
func (mod *Mod) CopyForTransfer(ctx context.Context, entityID int64, to int32, overwrite bool, fence CopyFence) (EntityCopy, error) {
	runtime := mod.Runtime()
	if runtime == nil {
		return EntityCopy{}, errors.New("dataengine mod: not provided")
	}
	return runtime.CopyForTransfer(ctx, entityID, to, overwrite, fence)
}

// DropEntityCopy 按复制结果删掉 sid 库里的那些文档（版本仍是复制时的才删；engine.Runtime.DropEntityCopy）。
// 要求实体仍处于交出状态。会等待，只能在 io 池或独立 goroutine 调用。
func (mod *Mod) DropEntityCopy(ctx context.Context, copied EntityCopy, sid int32) (int, error) {
	runtime := mod.Runtime()
	if runtime == nil {
		return 0, errors.New("dataengine mod: not provided")
	}
	return runtime.DropEntityCopy(ctx, copied, sid)
}

// ListLocalEntityIDs 按 _id 升序列出本服库里 kind 的未删除实体（主 DAO，dbscope=sid），不加载它们
// （engine.Runtime.ListLocalEntityIDs）：起服时要核对本服库里的实体、又不预加载那个 kind 的部件用（rehome 模块，D7）。
// 会等待，只能在 io 池或独立 goroutine 调用。kind 的主 DAO 不是 dbscope=sid（本服没有自己的库可列）时返回
// ErrLocalEntityKind。
func (mod *Mod) ListLocalEntityIDs(ctx context.Context, kind entity.EntityKind, after int64, limit int) ([]int64, int64, error) {
	runtime := mod.Runtime()
	if runtime == nil {
		return nil, 0, errors.New("dataengine mod: not provided")
	}
	return runtime.ListLocalEntityIDs(ctx, kind, after, limit)
}

func (mod *Mod) Repository() *engine.EntityRepository {
	runtime := mod.Runtime()
	if runtime == nil {
		return nil
	}
	return runtime.Repository
}
func (mod *Mod) NestOptions() []corenest.NestOption {
	if mod == nil {
		return nil
	}
	options := []corenest.NestOption{corenest.NestOptionWithTransactionCommitter(mod)}
	if len(mod.cfg.pipelined.Allowlist) > 0 {
		options = append(options, corenest.NestOptionWithPipelinedAllowlist(mod.cfg.pipelined.Allowlist...))
	}
	// 总是传：名单为空时只给完成池定规模——handler 自己声明 AsyncCompletion（completion=async）时 Nest 按它建池；
	// 名单为空且没有 handler 声明时 Nest 不建完成池。
	options = append(options, corenest.NestOptionWithPipelinedAsyncCompletion(mod.cfg.pipelined.AsyncWorkers, mod.cfg.pipelined.AsyncQueueCap, mod.cfg.pipelined.AsyncHandlers...))
	return options
}
func (mod *Mod) Flush(ctx context.Context) error {
	runtime := mod.Runtime()
	if runtime == nil {
		return nil
	}
	return runtime.Flush(ctx)
}

func (mod *Mod) Commit(ctx context.Context, record corenest.CommitRecord) error {
	runtime := mod.Runtime()
	if runtime == nil || !runtime.Ready() || runtime.Projector == nil {
		return corenest.ErrCommitterRequired
	}
	return runtime.Projector.Commit(ctx, record)
}

func (mod *Mod) Enqueue(ctx context.Context, record corenest.CommitRecord) (corenest.CommitTicket, error) {
	runtime := mod.Runtime()
	if runtime == nil || !runtime.Ready() || runtime.Projector == nil {
		return nil, corenest.ErrCommitterRequired
	}
	return runtime.Projector.Enqueue(ctx, record)
}

func (mod *Mod) DurableLSN() uint64 {
	runtime := mod.Runtime()
	if runtime == nil || runtime.Projector == nil {
		return 0
	}
	return runtime.Projector.DurableLSN()
}

func (mod *Mod) TransactionReleased(id corenest.TransactionID) {
	runtime := mod.Runtime()
	if runtime != nil && runtime.Projector != nil {
		runtime.Projector.TransactionReleased(id)
	}
}

// BindLocalExecutor 实现 corenest.LocalExecutorBinder：Nest 在构造时交来业务池执行入口，
// DataEngine 用它在业务池持锁执行运维卸载（entity.unload）。
func (mod *Mod) BindLocalExecutor(run func(func()) error) {
	if mod != nil && run != nil {
		mod.localExecutor.Store(&run)
	}
}

// runLocal 是交给 Assembly 的转发：Nest 尚未绑定时（启动恢复阶段，还没有常驻实体）就地执行。
func (mod *Mod) runLocal(fn func()) error {
	if run := mod.localExecutor.Load(); run != nil {
		return (*run)(fn)
	}
	fn()
	return nil
}

// OnEntityLoaded 转发 engine.EntityRepository.OnEntityLoaded；Runtime 在 Start 之后才存在。
func (mod *Mod) OnEntityLoaded(hook func(entity.IThreadSafeEntity)) (func(), error) {
	repository := mod.Repository()
	if repository == nil {
		return nil, errors.New("dataengine mod: runtime is not started")
	}
	return repository.OnEntityLoaded(hook), nil
}

func (mod *Mod) onFatal(err error) {
	if err == nil {
		return
	}
	mod.fatalMu.Lock()
	if mod.fatalErr == nil {
		mod.fatalErr = err
	}
	mod.fatalMu.Unlock()
	slog.Error("dataengine: fatal storage outcome; process is fenced", "err", err)
	if mod.registry == nil {
		return
	}
	if manager, ok := app.Lookup[*corenest.NestMgr](mod.registry, mods.ModNest); ok && manager != nil {
		manager.Fence(err)
	}
	if failure, ok := app.Lookup[*app.RuntimeFailure](mod.registry, app.ModRuntimeFailure); ok && failure != nil {
		failure.Fail(fmt.Errorf("dataengine fatal storage outcome: %w", err))
	}
}

func (mod *Mod) checkHealth(ctx context.Context) health.Result {
	if mod == nil {
		return health.Result{Status: health.StatusFail, Message: "not initialized"}
	}
	runtime := mod.Runtime()
	if runtime == nil || !runtime.Ready() {
		return health.Result{Status: health.StatusFail, Message: "not ready"}
	}
	mod.fatalMu.RLock()
	fatal := mod.fatalErr
	mod.fatalMu.RUnlock()
	if fatal != nil {
		return health.Result{Status: health.StatusFail, Message: "fenced", Err: fatal}
	}
	if err := errors.Join(runtime.Projector.Healthy(), runtime.Outbox.Healthy()); err != nil {
		return health.Result{Status: health.StatusFail, Message: "unhealthy", Err: err}
	}
	// The backlog gauge is sampled on an interval by the claim loop, so a
	// health probe takes its own reading rather than reporting one that may be
	// a whole interval stale. A probe failure is not a health failure on its
	// own — the last known values still get reported.
	if err := runtime.Outbox.RefreshBacklog(ctx); err != nil {
		slog.Warn("dataengine: outbox backlog probe failed during health check", "err", err)
	}
	stats := runtime.Projector.Stats()
	status := health.StatusOK
	if stats.BacklogWarning {
		status = health.StatusDegraded
	}
	return health.Result{Status: status, Message: engine.HealthMessage(runtime.WAL.Stats(), stats, runtime.Outbox.Stats())}
}

// dataEngineHealthMessage is the one line an operator reads first. Both sides
// of the outbox are on it: publish failures (the bus) and store failures (the
// claim / ack / nack round-trips to Mongo) — a store that is down looks like a
// healthy worker with a growing backlog otherwise.

var _ corenest.PipelinedTransactionCommitter = (*Mod)(nil)
var _ corenest.TransactionReleaseNotifier = (*Mod)(nil)
var _ corenest.LocalExecutorBinder = (*Mod)(nil)
var _ corenest.BestEffortEffectPublisher = (*Mod)(nil)

// 效果流（ROOST_EFFECTS）的缺省名字与保留期，与 EffectsConfig 的声明相同（TestEffectStreamDefaultsMatchTheDeclaration）。
// saga Mod 的配置检查用 LoadEffectsConfig 读同一份，校验完成回执比流里的结果活得久（维护者决定）。
const (
	DefaultEffectStream = "ROOST_EFFECTS"
	DefaultEffectMaxAge = 7 * 24 * time.Hour
)

// LoadEffectsConfig 按 DataEngine Mod 的声明读 dataengine.effects.*（未配置取缺省）。saga Mod 用它取
// 效果流的名字与主题前缀：Nest 发起的 saga start 与原生步骤的结果都发布在这条流上，效果流只在这里写一次。
func LoadEffectsConfig(cfg *viper.Viper) (EffectsConfig, error) {
	var settings struct {
		Effects EffectsConfig `config:"dataengine.effects"`
	}
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return EffectsConfig{}, err
	}
	return settings.Effects, nil
}

// Prefix 是效果主题前缀去掉首尾点之后的值，与 Mod 发布效果时用的相同。
func (c EffectsConfig) Prefix() string { return c.subjectPrefix() }

// walDir 是 WAL 目录的规则：dataengine.wal.dir 写了就用它；不写时缺省按服务与 sid 分目录
// data/wal/<服务>/<sid>（服务即 server_type，相对进程工作目录）：同一工作目录、同一份配置用 --sid 起的多个进程，
// 以及 deploy/dev/run.sh 用同一个 SID 起的不同服务，各用各的 WAL（nestwal 对目录加独占锁，共用一个目录的第二个
// 进程启动即失败）。生成的开发配置不写 dataengine.wal.dir，靠的就是这条缺省；生产示例显式写每实例独占的持久卷。
// 不知道服务又没写 dir 时报错，不退回一个各服务共用的目录。
func walDir(configured, serverType string, sid int32) (string, error) {
	if configured != "" {
		return configured, nil
	}
	if serverType == "" {
		return "", errors.New("dataengine.wal.dir is unset and server_type is unknown: the default WAL directory is data/wal/<server_type>/<sid>")
	}
	return filepath.Join("data", "wal", serverType, fmt.Sprintf("%d", sid)), nil
}

// WALDir 按 DataEngine Mod 的声明与同一条规则（walDir）返回 cfg 对应进程的 WAL 目录；sid 不为 0 时覆盖
// 配置里的 sid（与进程 --sid 一致）。服务取配置的 server_type：App 按子命令写入，运维工具读服务配置文件时
// 要自己写上（配置文件里通常没有这个键）。运维工具（cmd/sidmove、cmd/sidmerge）检查一个已停进程的 WAL 时
// 用它，不另抄缺省。相对路径相对那个进程的工作目录。
func WALDir(cfg *viper.Viper, sid int32) (string, error) {
	var settings config
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return "", fmt.Errorf("dataengine: %w", err)
	}
	if sid == 0 {
		sid = settings.Sid
	}
	dir, err := walDir(settings.WAL.Dir, settings.ServerType, sid)
	if err != nil {
		return "", fmt.Errorf("dataengine: %w", err)
	}
	return dir, nil
}

// EffectSettings 按 DataEngine Mod 的声明（整份 dataengine.*，与 Mod Init 读的同一个结构体）返回业务订阅效果流
// 要用的三样：效果收件箱所在的库（dataengine.database）、主题前缀（去掉首尾点，与 Mod 发布时相同）与流名。
// SubscribeEffects 与 wiring/saga 的 Steps（原生收件箱的库）用它；业务自己组装消费者时（game-demo 的活动阶段消费者）
// 同样经它，不直接读 viper、不另抄一份缺省值（生成工程同样守住“读配置只经声明”）。
func EffectSettings(cfg *viper.Viper) (database, subjectPrefix, stream string, err error) {
	var settings config
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return "", "", "", fmt.Errorf("dataengine: %w", err)
	}
	return settings.Database, settings.Effects.subjectPrefix(), settings.Effects.Stream, nil
}

// ProjectionMaxUnackedRecords 按 DataEngine Mod 的声明返回 dataengine.projection.max_unacked_records（0 = 不设上限）：
// saga Mod 的跨 Mod 规则据它检查准入高水位与投影硬上限的关系。
func ProjectionMaxUnackedRecords(cfg *viper.Viper) (int64, error) {
	var settings config
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return 0, fmt.Errorf("dataengine: %w", err)
	}
	return settings.Projection.MaxUnackedRecords, nil
}

var _ app.Mod = (*Mod)(nil)
var _ app.ModStopperWithContext = (*Mod)(nil)
var _ app.ModStopBudgetProvider = (*Mod)(nil)
var _ app.ModOptionalDependencyProvider = (*Mod)(nil)
