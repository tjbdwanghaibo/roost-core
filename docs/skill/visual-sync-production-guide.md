# Skill Visual 与数据同步生产指南

这篇讲怎么把 Skill 的视觉表现和技能状态，从服务端 Runtime 可靠地送到客户端。它覆盖 `gameplay/skill`、`skillsync` 和 `framework/sync/syncstream` 三部分：各自管什么、按什么顺序接入、断线和重启后怎么恢复、要盯哪些指标、上线前要跑哪些检查。

接入 Skill 同步或者排查同步问题时读这篇。Skill 本身是什么、能做什么，先看 [Skill 设计与使用](../gameplay/combat-and-space.md)。DAO、事务、Host 这些名词不熟的话，从 [入门手册](../getting-started/quickstart.md) 开始。

## 接入一览

服务端和客户端各做这几件事：

1. 编译技能，客户端用可信目录加载视觉资源。见 [定义和加载 Visual](#定义和加载-visual)。
2. 服务端建好 History（绑定 journal）、Outbox、Publisher 和 Coordinator。见 [生产构造示例](#生产构造示例)。
3. 每个逻辑 tick 提交 Runtime 后调用 `Flush`。见 [接入服务端 Coordinator](#接入服务端-coordinator)。
4. 客户端用 `skillsync.Applier` 应用包、回 ACK、遇到断档发 ResyncRequest。见 [接入客户端 Applier](#接入客户端-applier)。
5. 接上健康检查和告警，跑一遍故障注入。见 [监控与告警](#监控与告警) 和 [测试与上线检查](#测试与上线检查)。

## 整体结构

```text
Skill JSON
   │ Parse / Compile / Lower
   ▼
immutable Program ── InspectPresentationPlan ── VisualAssetResolver ── renderer assets
   │
   ▼
Runtime ── StateSnapshot / StateDeltas / PresentationSnapshot / PollPresentation
   │
   ▼
skillsync.Coordinator ── syncstream.History ── syncstream
   │                                             │
   └──────── observer visibility policy          └── NATS / JetStream
                                                 │
client skillsync.Applier ◀────────────────────────┘
```

三层各管一件事。它们都在 roost-core 这一个模块里，随同一个 tag 发布。

| 层（包） | 负责 | 不负责 |
| --- | --- | --- |
| 通用同步流（`framework/sync/...`） | 通用有序流、ACK、有限历史、全量恢复、持久化表示、指标 | Skill payload、NATS、可见性规则 |
| Skill（`gameplay/skill`、`skillsync`、`skillcompose`） | DSL/Runtime、视觉契约、状态快照、强类型记录、服务端协调器、客户端应用器 | 引擎资源路径、具体消息中间件 |
| 传输适配（`framework/sync/syncstream`，总线由 `wiring/syncbus` 装配） | Packet 与 SyncMsg 的严格适配、observer 防串流、负载上限、有界发布队列 | 解释 Skill 状态或视觉语义 |

具体游戏要自己实现这些：

- 生产用的 `Host`。`MemoryHost` 只是确定性的参考实现。
- observer 可见性策略。
- 视觉资产目录解析器。
- History 持久化后端。
- 客户端 consumer。

## 定义和加载 Visual

### 在技能里挂 Visual

Visual 可以挂在三个位置：

| 位置 | 用途 |
| --- | --- |
| `presentation.cast` | 施法表现 |
| `effect.visual` | Host 成功提交后的效果表现 |
| `spawn.visual` | spawn 的 start/update/signal/stop 生命周期表现 |

定义里只能写 `category`、`theme`、`elements`。prefab、bundle、URL 和本地路径都不允许写。

编译器用 `CompileEnvironment.Visual` 检查：

1. category 和 theme 必须存在。
2. 挂载种类必须在 `AllowedEffects` 里。
3. element 的数量、内容、重复项和字节数必须符合目录。
4. 引用总数和去重后的 manifest 数量都要在预算内。
5. 相同的视觉三元组会被 intern，但每个 mount 仍各自计入引用预算。

`InspectPresentationPlan` 返回不可变 Program 的一份脱离副本。Manifest 带 `CatalogRevision`、`CatalogDigest` 和它自己的 Digest。mount 分成 Cast、Effects、Spawns 三组。

### 在客户端解析资源

客户端实现 `skill.VisualAssetResolver`：

```go
type VisualAssetResolver interface {
    CatalogIdentity() (revision string, digest string)
    Resolve(skill.VisualView) (skill.VisualAsset, error)
}
```

`ResolvePresentationPlan` 按这个顺序检查：

1. 目录的 revision 和 digest。
2. 每个 manifest entry 都解析到非空的 asset key。
3. 所有 mount 的 visual index。

任何一步失败，整个调用就失败，不会返回半套资源。所以部署时，目录文件和客户端资源包要作为同一个发布单元。

### 生产环境的加载方式

生产加载用 `TrustedVisualCatalogs` 加 `VisualPlanCache`：

- `TrustedVisualCatalogs` 是“revision → 期望 digest”的可信表。目录的 revision 或 digest 不在表里时，在加载任何资源之前就拒绝。
- `VisualPlanCache` 负责并行 preload、fallback、引用计数、unload、空闲淘汰和 catalog 失效。
- `VisualPlanCache` 在 plan 缓存下面维护一个全局 asset registry。相同的 asset key 跨 plan 共享 preload 和引用计数。同一个 key 的 descriptor 冲突会直接失败。
- catalog 失效是整批先 preflight，全部通过再提交。

重连时用 `PresentationSnapshot` 恢复还在持续的 cast 和 spawn 表现。瞬时的 effect 不会被伪造重放。

### Visual 事件什么时候产生

| 事件 | 产生时机 |
| --- | --- |
| Cast visual | cast commit 之后 |
| Effect visual | Host command 成功并返回 receipt 之后。预期内的失败不产生 |
| Spawn start | 权威 spawn 创建完成之后 |
| Spawn update/signal | 每次 Host step 返回后，按规范化的 signal 顺序产生 |
| Spawn stop | Host stop receipt 成功之后 |

每个事件带有：Runtime 内部的 Sequence、Tick、WorldRevision、Program digest、Cast 或 Spawn 标识，以及真实的 Source/Target/Position/Direction/Path anchor。

`PollPresentation` 会明确返回 `CursorExpired` 和 `More`。游标过期后，要用 presentation reset 或 state snapshot 恢复。漏掉的动画不能指望重放。

## 同步权威状态

`Runtime.StateSnapshot()` 是 Skill 自己拥有的全量状态，包括：

- casts 和 cast-window 状态
- cooldown、ammo/recharge
- abilities、disable overlays
- spawns、motion、numeric tracks
- 生效中的 cast policies
- Host 可选提供的 persistent/shared state
- 最新的 state-event 和 presentation sequence

增量复制用 `Runtime.StateDeltas(after, limit)`。它返回封闭的 `StateMutation` union：cast、cooldown、resource、ability、spawn、policy、persistent state 都有明确的 upsert 和 remove 变体。用 `ApplyStateMutation` 把增量折叠到旧快照上，得到的规范 JSON 必须和新快照完全一致。

`CursorExpired=true` 时必须发 full snapshot。原始的 `StateEvents` 只用来诊断。

Runtime 的写 API 返回之前，就已经提交了规范的 mutation，flush 路径只负责消费，不做全量 diff。外部 Host 扩展状态变了以后，要调用 `CaptureExternalState`。

这份快照不代替通用的世界同步。角色坐标、血量这类完整的世界模型，仍由游戏自己的实体同步 topic 负责。Skill topic 只同步技能执行和技能拥有的状态。

## 接入服务端 Coordinator

### 构造

构造时必须显式传入 Runtime、History、Publisher、Projector 和 VisibilityPolicy。Visibility 传 nil 会被拒绝。确实要全部可见，也要写明 `AllowAllVisibility{}`。

```go
projector, _ := skillsync.NewProjector(1)
coordinator, err := skillsync.NewCoordinator(skillsync.CoordinatorOptions{
    Runtime: runtime,
    History: history,
    Publisher: publisher,
    Projector: projector,
    Visibility: matchVisibility,
    MaxPacketsPerFlush: 256,
})
```

带 Outbox 的完整写法见 [生产构造示例](#生产构造示例)。Coordinator 构造时会对 History 和 outbox 做一次崩溃后对账。

| 选项 | 默认值 | 说明 |
| --- | --- | --- |
| `MaxPacketsPerFlush` | 256 | 一次 Flush 最多处理的包数 |
| `MaxObservers` | 4096 | 计入开放中和尚未完成关闭的会话。成功关闭才释放名额 |
| `MaxPrograms` | 1024 | 一个 key 停止生产后，调用 `UnregisterProgram` 释放 |

持久 outbox store 必须实现 `RecordOutboxStore`，并保存真实的 CreatedAt。只存 Packet 的旧式 store 在启动时会被拒绝。

### 调用顺序

1. 编译技能，调用 `RegisterProgram(key, program)` 并检查错误。不同的计划不能覆盖同一个 key 的 manifest。
2. 新 observer 加入时，先调 `OpenObserver`，再发布 manifest full 和 state snapshot。重启后的重连也一样，先开放会话。
3. 每个逻辑 tick 提交 Runtime 后，调用 `Flush(observer, key)`。
4. 客户端处理成功后，提交 `Epoch + Packet.Sequence` 的 ACK。
5. 客户端重连时会提交 ResyncRequest，服务端调用 `Recover`。
6. History 没绑定 journal 时，由宿主持久化 Export。绑定了 journal 时，从 WAL 和 checkpoint 恢复。Import 每次都会建立新的 checkpoint generation，不要拿它当周期刷新用。

### 游标和发布失败

Coordinator 为每个 observer/key 单独保存一个 Runtime source cursor。

- 被可见性拒绝的事件只推进这个 observer 的 source cursor，不会进入它的 History。
- Packet 一旦 Append 成功，即使 Publisher 之后失败，也能通过 Resync 重放。
- Append 失败时，source cursor 不前进。

### key 的含义

一个 Coordinator 绑定一个 Runtime。key 是整个 Runtime 的同步命名空间，Flush 不会按 key 去筛选 Program。一个 key 的 manifest 只描述一个 Program。

需要内容隔离时，用独立的 Runtime 和 Coordinator。不要把 key 当成 AOI 或 Program 过滤器。

### 可见性过滤

state full、state delta、presentation 增量和 presentation reset，都经过同一个 observer 的 VisibilityPolicy：

- reset 里的每条持续表现，按它对应的增量事件交给 `FilterPresentation`。
- ability 在快照和增量里都按具体 handle 调用 `FieldVisible`。
- cast、spawn、persistent 的 remove 按归属实体过滤，分别是 `caster`、`owner`、`binding`。

过滤是按下发那一刻的可见性逐条判断的。observer 的可见性变了（进出视野、换阵营），业务要调用 `PublishSnapshot` 重发 state full。不重发的话，客户端会留着已经不可见的旧条目，或者缺少新变得可见的条目。

内置的 `EntityVisibilityPolicy` 支持：

- 封闭的字段枚举和 handle evaluator
- 默认拒绝
- 对 `RuntimeValue` 的递归脱敏
- 独立的 spatial 和 opaque 控制

顶层新增的字段和未知的 mutation 默认不投影。但已经放行的字段组里，嵌套结构新增字段时要重新审查。新字段的隐私由业务 projector 明确实现。

### 关闭 observer

observer 离开时调用 `Coordinator.CloseObserver`。它先删 outbox 里的待发包，再删 History 里的流。不要只清 History 而留下 outbox。

- `CloseObserver` 成功返回，才是 observer 生命周期的栅栏。
- 有在途发布时，它返回 `ErrApplyInProgress`，调用方要重试。
- 已经在飞的 Publish 不会被撤回。
- 关闭后，这个 observer 的所有 key 都拒绝发布。
- 要等新 session 初始化完成后，才能再调用 `OpenObserver`。
- 短命的 key 不会永久占用 view lock registry。

空闲清理用 `History.SweepIdle`。它只回收已经全部确认、并且超过 `IdleTTL` 的流，还没确认的流不会因为空闲被删。要放弃一个 observer，就显式调用 `CloseObserver`，让 outbox 一起清掉。

## 让 History 可靠

### History 的规则

`syncstream.History` 为每个 `Observer + Stream` 单独排序，并保证：

- 新建流的第一个 delta，`BaseSequence=0`。之后每个 delta 指向前一个网络包。
- full 的 `BaseSequence` 必须是 0。
- schema 变化只能由 full 开一条新链。
- ACK 单调递增，不能超过 Latest。
- payload 大小、stream 数量、每个流保留的包数都可以配置上限。

### 恢复

`Recover(request, provider)` 先尝试连续 replay。遇到 missing、gap、schema mismatch 或 client ahead 时，它会自动调用 provider 生成 full，Append 成新的恢复锚点再返回。provider 不在 History 的锁内执行。

### 用 journal 持久化

生产环境给 History 绑定 journal。绑定后不靠定期 Export/Import，也不靠发布之后等 Resync。

- `History.Append` 在修改内存之前，先把 mutation 写进 `HistoryJournal`。ACK、删除、空闲清理和 Epoch 轮换也都先写日志。
- Packet 会自动带上一个随机的非零 Epoch。新 Epoch 的第一个包必须是 full。
- `FileHistoryJournal` 使用不可变的分代 checkpoint 和 WAL。它先 fsync 下一代的空 WAL，再原子发布一个名字唯一的 checkpoint。恢复时只组合同一 generation 的文件。
- 最新一代损坏时，启动会失败。上一代只供运维显式恢复，协议不会悄悄回退而丢掉已确认的进度。
- 建议打开 `PruneAcknowledged`，ACK 持久化后就释放历史 Packet。`Pruned` 和容量不足导致的 `Dropped` 分开统计。

### 不绑定 journal 时

用 `HistorySnapshot` 或 `HistoryStore` 持久化：

- `Export` 返回一份 payload 已脱离、stream 稳定排序的快照。
- `Import` 先检查全部 stream 和 packet 的身份、序列链、schema 切换、ACK 和上限。
- 只有整份快照都合法，才原子替换内存状态。
- 导入的窗口超过当前上限时，保留最新的尾部，并累计到 Dropped。

存储必须按“写临时对象 → fsync 或提交 → 原子切换版本”来做，不能直接覆盖唯一的一份。建议在 match 或 shard 生命周期的边界保存，进程退出前再保存一次。

## 配置 Outbox

`Outbox` 在 broker 接受之后仍然保留 Packet，直到客户端 ACK。

- `FileOutboxStore` 提供进程重启后的恢复。文件用带版本的 checksum envelope 保存，损坏时启动失败。
- Coordinator 构造时做一次崩溃后对账。运维要显式修复时，调用 `ReconcilePending`。
- 平时的 `RetryPending` 只扫描有界的 pending，不会重新全量 Export History。

生产环境必须显式设置这四个上限：

| 选项 | 示例值 |
| --- | --- |
| `MaxPendingPackets` | `100_000` |
| `MaxPendingBytes` | `256 << 20` |
| `MaxPendingPerStream` | `4_096` |
| `MaxPendingAge` | `24 * time.Hour` |

```go
outbox, err := skillsync.NewOutbox(skillsync.OutboxOptions{
    Store:               store,
    RequireDurable:      true,
    MaxPendingPackets:   100_000,
    MaxPendingBytes:     256 << 20,
    MaxPendingPerStream: 4_096,
    MaxPendingAge:       24 * time.Hour,
    MaxPublishBatch:     512,
})
```

示例值只是默认的安全阀。实际容量按“最大断连时长 × 峰值每秒包数 × 平均或高分位 payload”推算，再留出恢复重放的余量。

## 配置传输

### 发布端

用 `syncstream.NewPublisherWithOptions` 创建 Publisher。`PublisherOptions` 的零值表示不限制、不压缩、不分片、不要求确认。

| 选项 | 作用 |
| --- | --- |
| `ExpectedObserver` | 防止服务端路由代码把另一个 observer 的包发进当前通道 |
| `MaxPayloadBytes` | 在套 JSON envelope 之前拒绝超大的业务 payload |
| `FromSID` | 发送方 SID |
| `OnError` | 错误回调 |
| `RequireConfirmation` | 要求总线确认。总线不支持确认时，构造返回 `ErrConfirmationRequired` |
| `CompressionThreshold` | 编码后不小于这个大小的包用 gzip 压缩 |
| `MaxFrameBytes` | 单帧上限，超过就分片 |

生产环境的 Publisher 要设置 `RequireConfirmation=true`、`CompressionThreshold` 和 `MaxFrameBytes`。

### 订阅端

用 `SubscribeWithOptions` 或 `SubscribeForObserver` 订阅。订阅端会：

1. 严格解码 JSON，拒绝未知字段和尾随内容。
2. 比较内层 Packet 和外层 SyncMsg 的 topic、key、sequence。
3. 检查 expected observer。
4. 检查 envelope 和 payload 的大小。
5. 把脱离副本交给 handler。

`SubscribeOptions` 的上限：

| 选项 | 默认值 |
| --- | --- |
| `ExpectedObserver` | 不检查 |
| `MaxEnvelopeBytes` | 不限制 |
| `MaxPayloadBytes` | 不限制 |
| `MaxAssemblyBytes` | `8 << 20` |
| `MaxDecodedBytes` | 等于 `MaxAssemblyBytes` |
| `MaxChunks` | 256 |
| `AssemblyTTL` | 30 秒 |
| `RequireChecksum` | false |

生产环境要限制 envelope、chunk、assembly 和解码后的大小，设置 TTL，并强制 checksum。

返回值是总线的 `*syncbus.Subscription`。停机时，`Unsubscribe(ctx)` 返回 nil 之后 handler 不会再被调用，这时才能释放 handler 用到的依赖。

### 高吞吐

高吞吐场景可以在 Publisher 外面包一层 `BufferedPublisher`：

- 队列满时返回 `ErrBackpressure`，不会悄悄丢包。
- 关闭时停止接收新包，排空已接收的包。
- 异步下游最终失败时，会进入 OnError 和指标。客户端通过 History 和 Resync 修复。

需要 broker 级确认和持久投递时，选 JetStream。

## 生产构造示例

```go
journal, _ := syncstream.NewFileHistoryJournal(historyDir, 0)
history, _ := syncstream.NewHistoryWithJournal(syncstream.HistoryOptions{
    SchemaVersion: 1,
    MaxPacketsPerStream: 1024,
    MaxPayloadBytes: 1 << 20,
    MaxStreams: 100000,
    IdleTTL: 30 * time.Minute,
    PruneAcknowledged: true,
}, journal)

store, _ := skillsync.NewFileOutboxStoreWithOptions(outboxDir, skillsync.FileOutboxOptions{
    MaxRecords: 100000, MaxRecordBytes: 2 << 20,
})
outbox, _ := skillsync.NewOutbox(skillsync.OutboxOptions{
    Store:               store,
    RequireDurable:      true,
    MaxPendingPackets:   100_000,
    MaxPendingBytes:     256 << 20,
    MaxPendingPerStream: 4_096,
    MaxPendingAge:       24 * time.Hour,
    MaxPublishBatch:     512,
})

publisher, _ := syncstream.NewPublisherWithOptions(bus, syncstream.PublisherOptions{
    RequireConfirmation: true,
    CompressionThreshold: 4 << 10,
    MaxFrameBytes: 256 << 10,
})

projector, _ := skillsync.NewProjector(1)
coordinator, err := skillsync.NewCoordinator(skillsync.CoordinatorOptions{
    Runtime:              runtime,
    History:              history,
    Publisher:            publisher,
    Projector:            projector,
    Visibility:           matchVisibility,
    Outbox:               outbox,
    RequireDurableOutbox: true,
})
```

## 接入客户端 Applier

### Applier 检查什么

`skillsync.Applier` 在调用任何 consumer 之前检查：

- Observer 必须完全一致：Kind、ID、Session、Scope。
- SchemaVersion 必须一致。
- delta 的 sequence 和 base 必须连续，full 的 base 必须是 0。
- topic 必须和 record kind、是否 full 对得上。
- state delta 必须带强类型的 sequence 和 event kind。
- presentation event 用到的 PresentationDigest 必须已经有 manifest。

网络重复包返回 `Duplicate=true`，不会再次调用 consumer。StateEvent.Sequence 和 PresentationEvent.Sequence 也各自去重，所以恢复链里重复的投影不会把业务变化应用两次。

### 实现 consumer

consumer 要在一次调用里原子地应用。返回错误表示没有提交，之后可以重试同一个 Packet。

优先实现事务版本：`TransactionalManifestConsumer`、`TransactionalStateConsumer`、`TransactionalPresentationConsumer`。

- Prepare 只做准备。
- Commit 原子生效。
- Rollback 幂等。
- Commit 失败时，Applier 不推进 Epoch、网络 sequence 和 source sequence。

### 上线和断档

客户端上线的顺序必须是 Manifest → State Full → Presentation。

收到 gap 时不要试图跳过，发 ResyncRequest。收到 PresentationReset 后，先清掉无法证明仍然有效的临时动画，再用权威 state 重建持续表现。

### Session 和序号

网络 Sequence 只在一个 History 生命周期内有意义。服务端在没能恢复 History 的情况下启动时，必须给 observer 分配新的 `Session`，客户端也同时新建一个 Applier。不能沿用旧 Session 而把序号从 1 重新开始，否则旧客户端会把新的 Full 当成重复包。

### Schema 协商

Applier 用 `SupportedSchema` 协商 schema。跨版本必须配置 `SchemaMigrator`。不能把未知的 schema 当成当前结构直接解码。

## 重启后恢复 Runtime

世界和 Runtime 分开持久化，但必须成对恢复：

1. 把世界恢复到 checkpoint 记录的 `WorldRevision/AuthorityIdentity`。
2. 用 `ProgramResolver` 调用 `RestoreRuntime`。version、checksum、program、host 任何一项不匹配，都要中止 shard 开放。
3. 先发布 state full 和 presentation reset/snapshot，之后才允许发 delta。

Runtime checkpoint 只接受当前版本 `RuntimeCheckpointVersion`，现在是 10。旧版本会被拒绝。

## 升级 Schema 和视觉目录

### 升级服务

roost-core 是单模块发布，`gameplay/skill`、`wiring`、`framework/sync/syncstream` 随同一个 tag 一起升级。升级步骤：

1. 停掉旧服务。
2. 按格式版本清理旧数据，或离线重建。
3. 升级业务服务和客户端的依赖。
4. 开放流量。

Skill 的包路径是 `github.com/tjbdwanghaibo/roost-core/gameplay/skill`。生产模块只依赖语义版本。相对路径的 `replace` 只出现在 `gameplay/skill/integration/sync-e2e` 和 `gameplay/skill/examples` 这两个独立测试模块里。

### 双版本窗口

Schema 或视觉目录升级用双版本窗口：

1. 先部署能读新旧两个版本的客户端。
2. 再让服务端用 full 切换 schema 或 catalog。

回滚时，停止产生新 schema，恢复旧的 producer。客户端收到 mismatch 会请求 full。

不要在同一个 revision 标签下替换 visual catalog 的内容。digest 会把这种情况识别成不匹配。

### 注册迁移

Schema 迁移统一注册在 `SchemaRegistry`，启动结束时调用 `Seal`。

- CI 要为每条正式迁移链保存 golden payload。
- 运行中不能覆盖同一条 `(from,to)` 边。
- 缺少迁移路径时，不会猜测结构。

## 监控与告警

### 指标

至少导出这些指标：

| 指标 | 来源 | 建议告警 |
| --- | --- | --- |
| retained/dropped/pending/streams | `History.Metrics` | dropped 持续增长；pending 长时间不回落 |
| oldest/latest/acked | `History.Status` | latest-acked 接近保留窗口 |
| published/publish_failures/filtered/recoveries | `Coordinator.Metrics` | failures 或 recoveries 突增 |
| published/failures | syncstream `Publisher.Metrics` | broker 错误连续出现 |
| queued/published/failures/backpressure | `BufferedPublisher.Metrics` | backpressure > 0；queued-published 持续扩大 |
| Runtime CursorExpired/Dropped | poll batch | 任一稳定出现 |

### 健康检查

要给 `History.Health`、`Coordinator.Health` 和 syncstream Publisher/Subscriber 的指标接上告警。`Coordinator.Health` 包含 Outbox，同时比较 pending 的数量、字节数和最老包的年龄。

框架的 exporter 能看到 history 的 dropped，以及 outbox 的 pending age 和失败数。订阅端没有独立的 assembly 和 checksum 指标，宿主要根据返回的错误自己记录这些情况的突增：

- assembly 超限
- checksum 失败
- visibility failure
- schema 或 epoch mismatch
- snapshot recovery

### 上限和日志

所有上限都要来自部署配置，并且有合理的硬上限。不要按客户端输入动态扩大 history、payload、Runtime event buffer 或 manifest budget。

日志要带上 observer scope、topic、key、网络 sequence、source sequence 和 resync reason。不要记录完整的敏感 payload。

## 测试与上线检查

### 单包测试

在仓库根目录执行，设置 `GOWORK=off`：

```sh
# 通用同步流与传输适配
go test ./framework/sync/syncstream -count=1
go vet ./framework/sync/syncstream
go test -race ./framework/sync/syncstream -count=1

# Skill
go test ./gameplay/skill ./gameplay/skill/skillcompose ./gameplay/skill/skillsync -count=1
go vet ./gameplay/skill ./gameplay/skill/skillcompose ./gameplay/skill/skillsync
go test -race ./gameplay/skill ./gameplay/skill/skillcompose ./gameplay/skill/skillsync -count=1
go test ./gameplay/skill -run TestAllFixturesParseCompileInspectAndRun -count=1
go test -run=^$ -fuzz=FuzzParseGeneratedNeverPanics -fuzztime=10s ./gameplay/skill
```

### 全仓测试、基准和 soak

全仓测试要加 `-timeout 30m`。`codegen/internal/roost` 这类单包负载高时，会接近默认的 10 分钟上限。

```sh
# 仓库根，GOWORK=off
go test ./... -count=1 -timeout 30m
go vet ./...
go test -race ./... -count=1 -timeout 30m

# 基准
go test ./framework/sync/syncstream -run '^$' -bench . -benchmem
go test ./gameplay/skill -run '^$' -bench . -benchmem

# 独立测试模块：确认失败 -> 重启 -> WAL/outbox 恢复 -> gzip/分片/checksum -> ACK/裁剪
cd gameplay/skill/integration/sync-e2e
go test ./... -count=1

# 发布前 30 分钟 soak（可以先把时长设成 5s 验证任务配置）
ROOST_SYNC_SOAK=1 ROOST_SYNC_SOAK_DURATION=30m go test ./... -run TestProtocolSoak -count=1 -timeout 35m
```

不设 `ROOST_SYNC_SOAK_DURATION` 时，soak 默认跑 30 分钟。

### 故障注入

发布环境还要做端到端的故障注入，逐条确认：

1. 正常走完 Manifest → Full → Delta → Presentation → ACK。
2. 丢一个 delta，客户端拒绝 gap 并 replay。
3. 写满 history 窗口，自动发 full。
4. 服务重启后 Import History，ACK 和 Latest 保持连续。
5. 注入 publisher failure 和 backpressure，数据留在 History 里。
6. 交换两个 observer 的 packet，服务端和客户端都拒绝。
7. 修改 schema 或 catalog digest，触发 full 或整体资源解析失败。
8. 超大 payload、非法 JSON、内外 envelope 不一致，都被拒绝。
9. spawn visual 完整出现 start/update/signal/stop。
10. race 测试和 30 分钟压力测试里没有竞态、goroutine 泄漏，pending 也没有单调增长。

### 上线前确认

- 普通测试、fixture、vet、race 全部通过。
- 故障注入全部通过。
- 指标和告警已接入。
- History 持久化恢复演练成功。
- 客户端能处理 full 和 reset。
- 没有 nil visibility，也没有无上限的队列配置。

## 限制

- 已经在飞的 Publish 不能撤回。`CloseObserver` 有在途发布时返回 `ErrApplyInProgress`，要重试到成功为止。
- 订阅端的 `AssemblyTTL` 只在新的分片到达时触发清扫。没有新分片到达时，过期的半成品分片会一直留在内存里，直到下一个分片来。
- 可见性按下发那一刻判断。observer 视野或阵营变化后不调 `PublishSnapshot`，客户端会留着旧条目或缺少新条目。
- `EntityVisibilityPolicy` 只对顶层新增字段默认拒绝。已放行字段组里的嵌套结构新增字段时，要自己审查隐私。
- key 不是 AOI，也不是 Program 过滤器。需要内容隔离，就用独立的 Runtime 和 Coordinator。
- 漏掉的瞬时表现不会重放。`CursorExpired` 后只能靠 state snapshot 和 presentation reset 恢复，瞬时 effect 会丢失。
- Skill 快照不包含世界模型。坐标、血量等要走游戏自己的实体同步 topic。
- 订阅端没有内置的 assembly 和 checksum 指标，要由宿主根据返回错误记录。
- `FileHistoryJournal` 最新一代损坏时，进程无法启动，需要运维显式用上一代恢复。
- 本地持久化格式没有跨版本兼容。Runtime checkpoint 只接受当前的 `RuntimeCheckpointVersion`，只存 Packet 的旧式 outbox store 会被拒绝。网络 schema 的双版本窗口不适用于本地持久化格式。
- 服务端没能恢复 History 就启动时，必须换新 `Session`。沿用旧 Session 从 1 重新编号，旧客户端会把新的 Full 当成重复包。
