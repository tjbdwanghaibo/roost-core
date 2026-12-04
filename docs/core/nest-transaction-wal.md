# Nest 事务、WAL 与 Outbox

Nest handler 修改实体后，框架负责三件事：业务失败时撤销内存改动，成功时将多实体变更原子写入本地 WAL，并在释放实体锁之后异步投影到 MongoDB。需要可靠送达外部系统的事件则走 Transactional Outbox，与状态变更在同一笔事务内提交。

为 handler 选择回滚策略与持久级别、接入 Data Engine Mod，或排查 WAL 启动失败与 fsync 异常时，参考本文。

## 快速上手

在 handler 上使用 `//roost:nest` 注解声明回滚策略与持久级别：

```go
//roost:nest target=player rollback=undo durability=strict
func handlerRename(owner PlayerOwner, name string) error {
	owner.PlayerDAO().SetName(name)
	return nil
}
```

业务代码只需调用生成的 Component / DAO 方法，加锁、WAL 落盘与回滚全部由框架接管。标记的完整语法见[Nest 运行时代码生成指南](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。

## 1. 核心能力与分层职责

进入 handler 之前，Nest 已按全局锁序持有全部目标实体的锁，并在不向业务层暴露锁的前提下提供：失败/panic 时的内存回滚、多实体原子提交记录、可选的 WAL `fsync` 严格持久等待、崩溃按序重放恢复、外部消息的 Transactional Outbox 以及主动排空 `Flush(ctx)`。所有数据库与消息队列 I/O 均在实体锁外执行。

各层分工清晰：

| 层级 | 模块位置 | 职责 |
| --- | --- | --- |
| 核心运行时 | `framework/nest/` | 事务状态机、回滚/持久策略、CommitRecord、Participant、Committer 接口及实体解锁通知（不依赖文件系统、数据库或 MQ） |
| 物理日志 | `framework/nestwal/` | 分段 WAL、CRC 校验、组提交、异步 fsync、双槽 ack checkpoint 与启动重放 |
| 持久化引擎 | `framework/dataengine/` | MongoDB 投影、聚合加载与 schema 校验、Saga / Remote mutation、effect outbox、健康检查与主动 flush |
| 装配接线 | `wiring/dataengine` | Data Engine Mod，应用层只需装配这一个持久化 Mod |
| 代码生成 | DAO 与 handler 包装 | 无副作用 `CaptureRollbackState` / `RestoreRollbackState`、setter 级逆操作（inverse undo）、map 按 key 去重 undo、事务内 `PersistChange` 与字段级 patch，以及 `MutationParticipant` |

## 2. 选择回滚策略与持久级别

### 回滚策略（`rollback`）

| 策略 | 机制 | 适用场景 |
| --- | --- | --- |
| `none` | 无事务与快照开销 | 仅适用于只读或无回滚需求的内存 handler |
| `state` | handler 执行前抓取无副作用的完整快照 | 通用场景 |
| `undo` | 生成的 setter 首次修改字段时登记逆操作 | 推荐用于高频写热路径 |

### 持久级别（`durability`）

| 级别 | 语义 |
| --- | --- |
| `memory` | 不写 commit WAL，因此严禁修改本地持久化字段 |
| `async` | 等待 WAL 写入完成即返回，不等本次 fsync（后台定时刷盘） |
| `strict` | 在锁内等待所在 group commit 完成 fsync 后才返回成功 |
| `pipelined` | 锁内 WAL 入队拿 LSN 后提前放锁，锁外等待 fsync 后回复，详见[Nest Pipelined 提交](nest-pipelined-commit.md) |

约束规则：
- 凡是非 `memory` 持久级别的 handler 都必须配置回滚策略（`state` 或 `undo`）。在 `//roost:nest` 标记中，省略 `durability` 默认取 `async`；省略 `rollback` 默认取 `state`（唯独 `durability=memory` 时默认取 `none`）。
- `memory` 级别的本地持久写约束在运行期严格强制：`rollback=none` 时调用持久 setter 会直接 panic；`rollback=state`/`undo` 或带 Remote 批次的 `memory` 事务一旦在提交点发现本地持久改动、`AddMutation` 或 receipt，会整笔拒绝并返回 `ErrMemoryTransactionPersistentWrite`（匹配 `ErrCommitRejected`），可回滚事务的内存修改随之撤销。
- 若 handler 调用 `nest.Emit` 登记了可靠 effect（默认投递模式），`memory` 事务会自动升级为 `strict`，避免名义上的 outbox 出现丢失。

## 3. 提交顺序与事务细节

一笔典型持久事务的完整推进顺序如下：

1. Nest 按既定锁序获取全部目标实体锁，建立 `RollbackTx` 并按策略抓取快照或开启 undo 登记。
2. 执行 handler，DAO setter 修改内存状态并向当前事务登记 `PersistChange`。
3. 若 handler 返回错误或发生 panic：逆序执行 undo 或恢复快照，同时还原 tracker 与版本号。
4. 若 handler 成功：各 DAO participant 物化 `Put` / `Patch` / `Delete` mutation，生成多实体 `CommitRecord`。
5. Committer 将整条记录追加到 WAL；`strict` 模式在锁内等待 group fsync 完成形成提交点。
6. Nest 提交内存事务，实体的 release hook 仅处理同步捕获与生命周期收尾，随后释放全部实体锁。
7. 解锁后通知 Data Engine 投影器开始落库，effect 随同业务 mutation 一并暂存到 MongoDB outbox。
8. Mutation 与 effect 全部投影成功后，推进持久化 ack checkpoint。

同一进程内，投影严格在实体解锁后触发，避免存储写入在持锁期间抢占资源。若进程在“WAL 已 fsync”与“解锁通知投影”之间崩溃，重启后会直接从 WAL 重放恢复，完全符合提交点语义。

### 动态 `Cast` 与 `ReleaseCast`

handler 中通过 `CastOne` / `CastMulti` 取得的本地实体同样纳入当前事务的回滚与持久化准备（不依赖客户端 Sync）。在事务进行中调用 `ReleaseCast` 不会中途解锁，框架必须持锁直到回滚完成或提交准入结束再统一释放；只有在既无事务又无 Sync 作用域时，`ReleaseCast` 才会按确切实例提前释放（同一 handler 内 Destroy 后又重建同 ID 时，释放旧实例不会误放新实例的锁）。`pipelined` 会在入队后为动态实体写入 `CommitLSN` 并在等待 fsync 前统一放锁。若业务确需先放锁再执行下一步，应拆分为两次独立的业务调用。

### 回滚后重建内存派生状态

可通过 `RollbackTx.AfterRollback(owner, fn)` 按 `owner` 去重登记回滚后钩子。回调仅在所有逆操作成功结束、实体锁仍持有时运行。此时事务已经关闭，`fn` 仅允许重建内存派生状态（例如 State 用来按差异补发 `Change.Rollback=true` 以修正 Buff 派生值和门控状态），**严禁写 DAO、做 I/O、发消息或发奖励**。回调中的 panic 会转为回滚错误，不影响其余已登记回调执行；事务提交或 abandon 时自动清除登记。

## 4. WAL 格式、刷盘与启动恢复

### 写入与刷盘模型

- **单写者与独立刷盘协程**：调用方可并发 append，由唯一的 writer goroutine 顺序写入段文件；独立的刷盘协程负责 fsync，只持有 `syncMu` 而不持有写入用的 `stateMu`，因此 fsync 期间 writer 仍可继续写入下一批（当前段轮转与关闭需持有 `syncMu`）。
- **快照覆盖语义**：单次 fsync 只确认它启动前已经写完的写入序号，fsync 进行期间新写入的记录等待下一次刷盘。
- **不同策略的等待路径**：`strict` 以及回退到阻塞式 `Append` 路径的 `pipelined` 记录（如 broadcast、带 Remote 批次）都会等待覆盖自身的那次 fsync；`async` 写完即回复，由刷盘协程按缺省 `10ms` 间隔周期刷盘。

### 文件布局与启动校验

| 属性 | 说明 |
| --- | --- |
| 段大小与单记录上限 | 缺省段大小 `256 MiB`，单条记录上限 `16 MiB` |
| 帧格式 | 20 字节帧头（magic、格式版本、payload 长度、header CRC、payload CRC） |
| 编码格式 | 确定性二进制编码，header map 按 key 排序；仅支持 codec 7 |
| Checkpoint | 双槽原子 checkpoint，更新一槽时另一槽始终保持可恢复 |
| 目录持久化与互斥 | 段创建/轮转/删除及 checkpoint 替换均持久化目录元数据（Windows 采用 write-through replace）；目录加 OS 文件锁防双进程同时写 |

启动时按 append 顺序严格重放，已确认且过老的段会在 ack 后清理。`dataengine.wal.max_disk_bytes` 和 `dataengine.wal.max_unacked_age` 接入健康检查，超限时立即摘除流量并告警。

### 尾部截断判据与跨页半写回

断电、内核崩溃或虚拟机快照后，最后一段末尾可能出现不完整帧或零填充尾部（文件长度已落盘而数据块未写回，常见于 ext4 `data=writeback` 或部分云盘）。扫描遇到首个无法解析的帧起点称为**坏点**，仅当以下条件**全部满足**时，框架才会截断坏点之后的内容，否则不改动文件并返回 `ErrCorrupt` 拒绝启动：

1. **仅限最后一段**：之前的段在轮转时已完成 fsync，任何损坏（含零尾）一律报 `ErrCorrupt`。
2. **坏点不早于 checkpoint fence**：坏点偏移必须 $\ge$ 最后一条已确认帧的结束偏移，确保截断范围从未被确认。
3. **坏点形态仅限两种**：
   - **不完整尾帧**：剩余不足 20 字节帧头，或帧头声明的长度超出文件末尾；
   - **纯零填充**：从坏点到文件末尾全部为 `0`（含坏帧头所在 4 KiB 块剩余部分及后续全部块）。
   若帧头有效但 CRC 校验不符、出现非零垃圾或零区之后又出现非零字节，均不属于可自动截断形态。
4. 截断后会打印 `slog.Warn`（记录段号、坏点偏移、截断字节数、块偏移与 checkpoint），并递增指标 `nestwal.recovery.tail_truncated.total` 和 `nestwal.recovery.tail_truncated.bytes`（标签 `reason=torn_frame|zero_fill`）。

**跨页半写回情形**：若最后一帧跨越 4 KiB 页边界，且仅前半页（含帧头）落盘、后半页未写回而读出 0，此时帧头合法且未越界、仅 payload CRC 校验失败，且坏点后并非全零。WAL 无法将其与真实的数据损坏区分，为防静默吞掉损坏，框架拒绝启动且不改动文件（错误文本为 `invalid frame payload checksum`，坏帧位于最后一段内最后一个完整帧的结束偏移处），需要运维人工介入核查处置。

## 5. 一致性、幂等与并行投影

WAL 重放遵循 **at-least-once** 语义：当 mutation 已落库或 effect 已发布但 ack checkpoint 尚未刷盘时，重启会重复重放同一记录。因此下游各环节必须保证幂等：

- **版本 CAS 校验**：投影存储必须按 `(entity, version)` 执行条件写（生成 DAO 写入的版本为 `dataengine.Tracker.Version()+1`，投影确认后由 `AcceptMutation` 推进）。仅当目标文档版本恰好等于 `Next` 且 `_last_tx` 等于本事务 ID 时才视为幂等成功；文档版本更高直接报冲突失败。
- **跨实体原子投影**：`engine.ProjectionStore.Project` 一次接收整条多实体 `CommitRecord`。Mongo Store 会将同一记录内的普通 mutation、Remote commit、Saga receipt 与 effect 暂存放入同一个 MongoDB 原生事务，避免读侧看到跨文档中间态。
- **Effect 消费幂等**：发布 effect 时虽将 `Effect.ID` 设为 JetStream MsgID 作为去重优化，但消费端仍必须维护持久化 receipt，且 receipt TTL 须大于 broker 的最大保留与重投窗口。不可幂等的外部调用不要放进 `AfterCommit`，应改用 `nest.Emit`。

### 并行投影

投影器支持按实体分片并行落库，并发通道数由 `dataengine.projection.workers` 控制（缺省 `32`，上限 `64`，设为 `1` 时退化为严格串行）：
- 重放读取仍严格按 WAL append 顺序；冲突键（文档 `_id`、回执与协调文档身份、effect ID、事务 ID）相交的记录保持 WAL 顺序，不相交的记录并发投影。
- 在缺省 `dataengine.projection.effect_order: entity` 下，互不相干实体的 effect 写入 outbox 的先后可能与 WAL 顺序不同（effect 本身只保证至少一次与按 ID 去重）。若业务强依赖跨实体 effect 的全局 WAL 顺序，可将该配置设为 `wal`（所有带 effect 的记录归入同一冲突键）。
- Checkpoint 只推进到连续成功的前缀；崩溃后对前缀之后已落库的记录，框架通过事务标记及窗口内同文档最后一条的 `_last_tx` 识别已应用状态，不会误报版本冲突。投影冲突依然触发 fail-stop。实现走读见[DataEngine 实现](../internals/03-dataengine.md)。

## 6. fsync 结果不确定与安全熔断

当底层 `write` 或 `fsync` 返回错误时，存储介质无法证明数据是否已经落盘。此时 WAL 返回 `nest.ErrCommitIndeterminate` 并永久进入 **terminal 状态**：
- 运行时**绝不执行内存回滚**（因为记录可能已落盘，回滚会制造相互矛盾的第二条历史），也不触发 outbox 通知，并拒绝一切后续 append。
- **错误粘滞**：Linux 对同一文件描述符的写回错误仅上报一次，后续再次 fsync 返回 0 也无法证明此前失败的脏页已经落盘。因此进入 terminal 后，`Ack` 直接返回错误且不写 checkpoint，刷盘定时器和 `Sync` 不再执行 fsync，`DurableLSN` 停止前进，在途 `pipelined` 票据与关闭排空期间的 `Ack` 均返回满足 `errors.Is(err, nest.ErrCommitIndeterminate)` 的错误。
- `OnFatal` 必须触发 Nest 安全熔断（fence，即禁止新写入以防脑裂）并退出进程，由重启后的新进程通过重放 WAL 裁定最终历史。Data Engine Mod 已自动接好这条熔断链路；若在工具中直接使用 `nestwal`，生产环境务必自行接入 `OnFatal`。

## 7. 接入 Data Engine、配置与监控

### 装配与停服顺序

```go
import (
	kitdataengine "github.com/tjbdwanghaibo/roost-core/wiring/dataengine"
	kitmongo "github.com/tjbdwanghaibo/roost-core/wiring/mongo"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	kitnest "github.com/tjbdwanghaibo/roost-core/wiring/nest"
)

dataMod := kitdataengine.NewMod(kitdataengine.WithEntityAccess(entityAccess))
application.Mods(
	kitmongo.NewMongoMod(),
	kitnats.NewNatsMod(codec),
	dataMod,
	kitnest.NewMod(entityAccess), // 从 ModDataEngine 获取 lazy committer
)
```

需要主动等待在途数据落盘投影时，调用 `dataMod.Flush(ctx)`。优雅停服严格遵循：先停网关接入 → 排空 Nest 请求与实体 Guard → `dataMod.StopWithContext(ctx)` → 关闭 MongoDB 与 NATS 客户端。

### 配置项

| 配置键 | 缺省值 | 说明 |
| --- | --- | --- |
| `dataengine.wal.dir` | `data/wal/<服务>/<sid>` | WAL 目录（加独占文件锁，显式配置时严禁多进程共享） |
| `dataengine.wal.segment_bytes` | `256 MiB` | 单段大小 |
| `dataengine.wal.max_disk_bytes` | `8 GiB` | 磁盘占用上限，超限时拒绝写入并使健康检查失败 |
| `dataengine.wal.max_unacked_age` | `24h` | 最老未确认记录年龄上限，超限时健康检查失败 |
| `dataengine.wal.queue_capacity` | `8192` | 写入队列容量 |
| `dataengine.wal.group_commit_interval` | `10ms` | 后台组提交刷盘间隔 |
| `dataengine.projection.workers` | `32` | 并行投影通道数（`1` 为串行，上限 `64`） |
| `dataengine.projection.effect_order` | `entity` | 带 effect 记录保持 WAL 顺序的范围：`entity` 或 `wal` |

### 关键告警项

至少需采集 WAL 队列深度、段号/偏移、append 字节数、fsync 次数与耗时、最老未确认记录年龄、重放失败数、mutation/effect 重试数与段磁盘占用，并为以下异常配置告警：
- 出现 terminal / `ErrCommitIndeterminate` 错误：立即触发最高级别告警并确认进程已熔断重启；
- 最老未确认记录年龄持续超标、队列长期高水位、WAL 磁盘剩余空间不足以容纳最大恢复窗口；
- Replay 连续失败或 outbox 重试数持续攀升；
- `nestwal.recovery.tail_truncated.total{reason=zero_fill}` 增长：立即告警并核对 MongoDB 投影结果。

## 8. 版本升级约束

升级 `roost-core` 后必须用同版本生成器重新生成 DAO 与 Nest handler：
- 不再兼容旧版 `rollback=dirty` 标记，须统一改为 `state` 或 `undo`；所有生产持久 handler 必须具备无副作用快照或显式实现 `RollbackSnapshotter`。
- WAL 仅支持 codec 7（旧 codec 5/6 会被拒绝，无 `writer_version` 开关）；提交与投影统一走 `engine.Projector` / `engine.Assembly`。
- `CommitRecord` 的 digest 基于 JSON 编码计算，版本升级调整结构字段可能导致 digest 变化。因此**版本升级前务必停掉旧进程、排空 WAL 与 outbox**，切勿用新二进制直接重放旧版本遗留的未确认 WAL 记录。

## 上线注意事项与已知边界

- **`async` 模式的落库时序**：`async` 接纳写入后，锁外投影可能先于 WAL fsync 完成。该模式本身不保证断电前 WAL 必然落盘，MongoDB 已提交的结果会保留而不会反推回滚；`WAL.Ack` 在写 checkpoint 前仍会强制刷盘覆盖对应段，`strict` 与 `pipelined` 的持久承诺不受影响。
- **介质整块清零未确认记录的风险**：若某条已 fsync、已向 `strict` 调用方确认但尚未 ack 投影的记录，因底层存储介质异常导致其所在块及之后全部字节被清零，其磁盘形态与未写回的零填充尾完全一致，启动时会被当作撕裂尾静默截断且不报 `ErrCorrupt`（已 ack 过 checkpoint 的记录不受影响）。生产环境必须监控 `nestwal.recovery.tail_truncated.total{reason=zero_fill}` 告警并核对数据。
