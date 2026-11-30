# Nest 事务、WAL 与 Outbox

Nest handler 改了实体之后，框架负责三件事：失败时撤销内存修改，成功时把修改写进本地 WAL，再在实体锁外把它投影到 Mongo。外部消息走 transactional outbox，和状态修改一起提交。

给 handler 选回滚策略和持久级别、接入 Data Engine、排查 WAL 启动失败或 fsync 故障时，读这篇。

## 最短用法

在 handler 上写 `//roost:nest` 标记，声明回滚策略和持久级别：

```go
//roost:nest target=player rollback=undo durability=strict
func handlerRename(owner PlayerOwner, name string) error {
	owner.PlayerDAO().SetName(name)
	return nil
}
```

业务代码只调用生成的 component / entity API。加锁、WAL 和回滚都由框架处理。标记的完整写法见 [Nest 业务执行模型](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。

## 1. 提供的能力

进入 handler 之前，Nest 已经持有所有目标实体的 mutex。在不把锁暴露给业务层的前提下，框架提供：

- handler 失败或 panic 时回滚内存状态。
- 多个实体的修改组成一条原子的提交记录。
- 返回成功前可以等 WAL 严格刷盘。
- 进程崩溃后按顺序恢复。
- 外部消息的 transactional outbox。
- 主动排空：`Flush(ctx)`。
- 数据库和消息系统的 I/O 都不在实体锁内执行。
- 生成代码走低开销的 undo 路径，并拒绝不完整的旧事务标记。

## 2. 职责划分

| 层 | 位置 | 负责 |
| --- | --- | --- |
| 核心运行时 | `framework/nest/` | 事务状态机、rollback / durability 策略、commit record、participant、committer、实体解锁通知。不依赖文件系统、Mongo、Redis 或消息中间件。 |
| 物理日志 | `framework/nestwal/` | 分段 WAL、CRC、group commit、fsync、ack checkpoint、replay。 |
| 持久化 | `framework/dataengine` | Mongo 投影、aggregate 加载与 schema 校验、Saga / Remote mutation、effect outbox、健康状态、主动 flush。 |
| 装配 | Data Engine Mod | 持久化这一块，应用只装配这一个 Mod，见第 8 节。 |
| 生成代码 | DAO 与 Nest handler 包装 | DAO 能力见下面的列表。 |

生成的 DAO 提供：

- 无副作用的 `CaptureRollbackState` / `RestoreRollbackState`。
- setter 级的逆操作（inverse undo）。
- map 按 key 去重的 undo。
- 事务内的 `PersistChange` 和字段级 patch。
- `MutationParticipant.PrepareMutation` / `AcceptMutation`。

## 3. 选择回滚策略和持久级别

回滚策略：

| 值 | 行为 | 适用 |
| --- | --- | --- |
| `none` | 没有事务开销 | 只适合不修改状态的 handler |
| `state` | handler 执行前取一份完整、无副作用的快照 | 通用 |
| `undo` | 生成的 setter 第一次修改某个字段时登记逆操作 | 推荐用于热路径 |

持久级别：

| 值 | 行为 |
| --- | --- |
| `memory` | 不写 commit WAL，所以不能修改持久字段 |
| `async` | 等 WAL 写入完成就返回，不等这一批 fsync。后台按间隔刷盘 |
| `strict` | 等所在的 group commit 完成 fsync 才返回成功 |
| `pipelined` | 见 [Nest Pipelined Commit](NEST_PIPELINED_COMMIT.md) |

`memory` 的限制在运行期强制执行：

- `rollback=none` 时，持久字段的 setter 直接 panic。
- `rollback=state` 或 `undo`，或者事务带 Remote 批次时，提交点一旦发现本地持久改动、`AddMutation` 或 receipt，就拒绝整笔事务。错误是 `ErrMemoryTransactionPersistentWrite`，同时匹配 `ErrCommitRejected`。内存修改按回滚策略撤销。

规则：

- 持久级别不是 `memory` 时，必须配置回滚策略。
- 在 `//roost:nest` 标记里，`rollback` 只接受 `state` 或 `undo`。不写 `durability` 时取 `async`。不写 `rollback` 时取 `state`，但 `durability=memory` 时取 `none`。
- handler 调用 `nest.Emit` 登记可靠 effect（缺省的 delivery）时，`memory` 事务会自动升为 `strict`。这样不会出现名义上是 outbox、实际可能丢失的消息。

## 4. 提交顺序

1. Nest 按既定顺序持有涉及的实体 mutex。
2. 建立 `RollbackTx`，抓取 tracker 快照或注册 undo。
3. 执行 handler。setter 修改状态，并向当前事务登记 `PersistChange`。
4. handler 失败：逆序执行 undo 或快照恢复，恢复 tracker 和 version。
5. handler 成功：DAO participant 生成 Put / Patch / Delete mutation。
6. committer 把整条多实体记录追加到 WAL。
7. `strict` 在 group fsync 成功后形成提交点。
8. Nest 提交内存事务。实体的 release hook 只处理 sync 和生命周期，然后释放锁。
9. 解锁后通知 Data Engine 投影器，这时才允许落库。effect 先暂存到 Mongo outbox。
10. mutation 和 effect 全部成功后，持久化 ack checkpoint。

同一进程内，投影要等实体解锁后才开始。这样投影器不会在事务还持有实体锁时抢占存储工作。如果进程在第 7 步之后、第 9 步之前崩溃，新进程直接从 WAL 恢复，符合提交点的语义。

### 动态 Cast 的实体

handler 里通过 `CastOne` / `CastMulti` 新取得的本地实体，也参与当前事务的回滚和持久化准备，不需要启用客户端 Sync。

事务内调用 `ReleaseCast` 不会立即解锁。框架要持锁完成回滚或成功准入，然后统一释放。

没有事务、也没有正式 Sync 作用域时，`ReleaseCast` 可以提前释放。释放按实例进行，只放传入实例自己的锁。handler 里 Destroy 了一个实体又新建了同 ID 的实体时，`ReleaseCast(旧实例)` 不会放掉新实例的锁。

`pipelined` 在准入后为动态实体写入 CommitLSN，并在等待 WAL 之前释放它们的锁。业务如果必须先放锁再做另一件事，就拆成两次独立的业务调用。

### 回滚后重建内存派生状态

`RollbackTx.AfterRollback(owner, fn)` 按 owner 去重登记回调。回调只在全部逆操作成功之后、实体锁还持有时执行。

这时事务已经关闭，`fn` 只能重建内存派生状态。它不能写 DAO、做 I/O、发消息或发奖励。回调 panic 会转成回滚错误，其他已登记的回调仍会尝试执行。

事务提交或 abandon 时清掉登记。重复调用 Rollback 不会重复执行回调。

State 用它按差异补发 `Change.Rollback=true`，包括 Buff 派生状态和门控冻结。已经取消的动作不会被重新创建。

## 5. WAL 格式与恢复

### 写入与刷盘

- 单个 writer goroutine 写入，调用方可以并发 append。
- 段的 fsync 由独立的刷盘 goroutine 做。fsync 只持 `syncMu`，不持写入用的 `stateMu`，所以 fsync 进行中 writer 照常写下一批。当前段的轮转和关闭持 `syncMu`。
- 一次 fsync 只确认它开始之前已经写完的记录，按写入序号快照判断。fsync 进行中写入的记录等下一次。设计细节见 [Nest Pipelined Commit](NEST_PIPELINED_COMMIT.md) 的“nestwal 的实现”一节。
- `strict` 请求写完后登记等待，由覆盖它的那次 fsync 回复。同一批以及 fsync 期间写入的 `strict` 记录合并到下一次 fsync。
- 经阻塞式 `Append` 提交的 `pipelined` 记录同样等 fsync。broadcast 和带 Remote 批次时会回退到这条 strict 路径。
- `async` 写完即回复，不排在任何 fsync 之后。刷盘 goroutine 缺省每 10 ms 刷一次。macOS 上 `F_FULLFSYNC` 进行时，同一文件的 `write` 会在内核里等它，平台说明见 [Nest Pipelined Commit](NEST_PIPELINED_COMMIT.md) 的“限制”一节。

### 文件格式

| 项 | 内容 |
| --- | --- |
| 段大小 | 缺省 256 MiB |
| 单条记录上限 | 缺省 16 MiB |
| frame | magic、格式版本、payload 长度、header CRC、payload CRC。帧头 20 字节 |
| payload | 确定性二进制编码，header map 按 key 排序。只支持 codec 7 |
| ack | 双槽 checkpoint。更新一个槽时，另一个槽保持可恢复 |
| 目录元数据 | 段的创建、轮转、删除和 checkpoint 原子替换都会持久化目录元数据。Windows 上 checkpoint 用 write-through replace |
| 写入方 | writer 目录加 OS 文件锁，两个进程不能同时写 |

replay 严格按 append 顺序进行。ack 之后清理过老且已确认的段。

`dataengine.wal.max_disk_bytes` 和 `dataengine.wal.max_unacked_age` 进入健康检查。超过时实例立即被摘除并告警。

### 启动检查

- 只截断最后一段的不完整尾帧或零填充尾部，判据见下一小节。
- 完整 frame 的 CRC 错误、段缺口、ack 越界，都拒绝启动，不会静默跳过。

### 尾部截断判据

断电、内核崩溃或 VM 快照之后，最后一段的尾部可能是零填充：文件长度已经持久，数据块还没写回。ext4 `data=writeback`、部分网络盘和云盘会出现这种情况。

**坏点**指扫描遇到的第一个无法解析的帧起点，它之前的各帧都完整且 CRC 正确。下面几条同时满足时，才截断坏点之后的全部内容。否则返回 `ErrCorrupt` 拒绝启动，并且拒绝前不改动文件。

1. 只限最后一段。更早的段在轮转时已经 fsync，其中任何损坏（包括零尾）在回放时都报 `ErrCorrupt`。
2. 坏点不早于 checkpoint fence。fence 是最后一个已确认帧的结束偏移。坏点 ≥ fence 说明被截掉的内容从未被确认。坏点落在已确认前缀内就拒绝。
3. 坏点形态是下面两种之一：
   - 不完整尾帧：剩余不足 20 字节帧头，或者帧头声明的帧体越过了文件末尾。
   - 零填充：从坏点到文件末尾全是 0，也就是坏帧头所在 4 KiB 对齐块的剩余部分及其后所有块全为零。

   帧头有效但 CRC 不符、非零垃圾、零区之后又出现非零字节（包括中间零页之后仍有完整帧），都不算这两种。
4. 截断后记一条 `slog.Warn`，内容有段、坏点偏移、截断字节数、所在块偏移和 checkpoint。同时累加 `nestwal.recovery.tail_truncated.total` 和 `nestwal.recovery.tail_truncated.bytes`，标签只有 `reason=torn_frame|zero_fill`。

### 跨页半写回

最后一帧跨 4 KiB 页边界时，可能前一页（含帧头）已经写回，后一页没写回、读出来是 0，文件长度不变。

这时坏点是这一帧的起点。帧头有效，帧体长度在文件之内，只有 payload CRC 不符。坏点之后并非全 0，所以不属于零填充尾。即使这一帧在 checkpoint fence 之后、从未被确认，也按“帧头有效但 CRC 不符”拒绝启动，并且不改动文件。

WAL 无法区分“后一页丢了写回”和真实的 payload 损坏。放宽判据会吞掉真实的 CRC 错误，所以这里不放宽。这种情况需要人工处置，见“限制”一节。

## 6. 一致性和幂等

WAL 按 at-least-once 重放。下面几种情况会重复执行：

- mutation 已落库，但 ack 还没刷盘。
- effect 已发布，但 ack 还没刷盘。
- ack 文件更新失败。

所以各环节都要能吸收重复：

- 投影存储必须按 `(entity, version)` 做 CAS。只有已存在的版本恰好等于 Next、并且 `_last_tx` 等于本事务时，才算成功。版本更高不能证明幂等，按冲突失败。
- 投影存储一次接收一整条多实体的 `CommitRecord`（`engine.ProjectionStore.Project`）。需要对外可见的跨实体原子性时，实现必须用数据库原生事务。
- 发布 effect 时用 `Effect.ID` 作为 JetStream MsgID，这只是去重优化。Data Engine 先在业务 mutation 所在的 Mongo 事务里暂存 outbox。消费端仍然要有持久 receipt，receipt 的 TTL 必须大于 broker 的最大保留和重投窗口。
- 不可幂等的外部调用不要放进 `AfterCommit`，改用 `nest.Emit`。
- Mongo Store 用 transaction receipt 和 expected / next version CAS 吸收重复重放。版本冲突只有在已经投影过完全相同的事务时，才算幂等成功。

同一条 `CommitRecord` 里的普通 mutation、Remote commit、Saga receipt 和 effect 暂存，按需放进同一个 Mongo 事务，读侧看不到跨文档的中间态。

生成 DAO 写进 WAL 的 version 是 `dataengine.Tracker.Version()+1`，投影确认后由 `AcceptMutation` 推进。

### 并行投影

投影可以按实体分片并行，通道数由 `dataengine.projection.workers` 决定，缺省 32，1 表示串行。

- replay 仍按 append 顺序读出。
- 冲突键相交的记录保持 append 顺序投影，不相交的记录同时投影。冲突键包括文档 `_id`、回执和协调文档的身份、effect ID、事务 ID。`dataengine.projection.effect_order: wal` 时，再把所有带 effect 的记录算作同一个冲突键。
- 缺省的 `effect_order: entity` 下，不相干实体的 effect 进 outbox 的先后可能和 append 顺序不同。effect 本来只承诺至少一次和按 `Effect.ID` 去重，不承诺全局顺序。详见 [DataEngine 实现](impl/03-dataengine.md) 的“effect 顺序范围”。
- checkpoint 只推进到连续成功的前缀。崩溃后，前缀之后已经投影过的记录按事务标记（批量、多 mutation 和特殊记录）或“窗口内同文档最后一条”的 `_last_tx` 判定为已应用，不会因为文档已是更高版本而误报冲突。
- 投影冲突仍然 fail-stop。`Flush`、关闭、原生步骤和运维卸载的屏障不变。

实现走读见 [DataEngine 实现](impl/03-dataengine.md) 的“聚合恢复与投影实现走读”。

## 7. fsync 结果不确定

write 或 fsync 报错时，设备可能无法证明数据到底有没有持久化。这时 WAL 返回 `nest.ErrCommitIndeterminate`，进入 terminal 状态：

- core 不执行内存回滚。WAL 实际可能已经提交，回滚会产生第二条相反的历史。
- 不运行 outbox 释放通知。
- WAL 拒绝后续 append。
- fsync 失败是粘滞的。Linux 上同一个 fd 的写回错误只报告一次，之后 fsync 返回 0 也不能证明失败的那批页已经落盘。所以进入 terminal 之后：
  - `Ack` 直接返回 terminal 错误，不写 checkpoint。
  - group commit 的定时器和 `Sync` 不再 fsync，`DurableLSN` 不再前进。
  - 排空关闭时最后一次 sync 失败，在途的 `Ack` 同样返回错误。
  - 这些错误，以及交给在途 `pipelined` 票据的错误，都满足 `errors.Is(err, nest.ErrCommitIndeterminate)`。
- `OnFatal` 必须让实例停止接流并退出，由新进程重放来判定最终历史。

这不是能在线重试的普通错误。Data Engine Mod 已经把 `OnFatal` 接到 Nest 的 fence 和进程运行期失败上。自己直接使用 `nestwal` 时，生产环境必须把 `OnFatal` 接到进程 fencing / shutdown。

## 8. 接入 Data Engine

装配 Mod：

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
	kitnest.NewMod(entityAccess), // 从 ModDataEngine 取得 lazy committer
)
```

主动排空：

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
if err := dataMod.Flush(ctx); err != nil {
	return err
}
```

停服顺序：

1. 停止网关接流。
2. 等 Nest 请求和实体 guard 排空。
3. `dataMod.StopWithContext(ctx)`。
4. 关闭 Mongo 和 NATS client。

### 配置

| 键 | 缺省 | 说明 |
| --- | --- | --- |
| `dataengine.wal.dir` | `data/wal/<服务>/<sid>` | 显式写时只能给一个进程用，WAL 对目录加独占锁 |
| `dataengine.wal.segment_bytes` | 256 MiB | 段大小 |
| `dataengine.wal.max_disk_bytes` | 8 GiB | WAL 磁盘占用上限，超过时追加被拒，健康检查失败 |
| `dataengine.wal.max_unacked_age` | 24h | 最老未确认记录的年龄上限，超过时健康检查失败 |
| `dataengine.wal.queue_capacity` | 8192 | 写入队列容量 |
| `dataengine.wal.group_commit_interval` | 10 ms | 后台刷盘间隔 |
| `dataengine.projection.workers` | 32 | 并行投影通道数，1 为串行，上限 64 |
| `dataengine.projection.effect_order` | `entity` | 带 effect 的记录之间保持 WAL 顺序的范围：`entity` 或 `wal` |

## 9. 监控与告警

至少采集这些指标：WAL 队列、segment / offset、append 字节数、fsync 次数和耗时、未确认记录的年龄、replay 失败、mutation / effect 重试次数、最后一次错误、segment 磁盘占用。

| 情况 | 处理 |
| --- | --- |
| terminal / indeterminate 错误 | 立即最高级别告警，并 fencing |
| 最老未确认记录的年龄持续超过业务目标 | 告警 |
| WAL 目录剩余空间装不下最大恢复窗口 | 告警 |
| 队列长时间处于高水位 | 告警 |
| replay 连续失败，或 outbox 重试持续增长 | 告警 |
| `nestwal.recovery.tail_truncated.total{reason=zero_fill}` 增长 | 告警，并核对投影结果 |

## 10. 升级

roost-core 是单仓单模块，一个 tag 同时包含运行时、wiring 和 codegen。升级时应用换到同一版本，重新生成 DAO 和 Nest handler，再验证生成的工程。

- 没有双写或旧 `rollback=dirty` 的兼容路径。旧标记要改成 `state` 或 `undo` 后重新生成。
- 生产环境的持久 handler 必须用生成的无副作用快照，或者显式实现 `RollbackSnapshotter`。
- 提交和投影只有一条路径：`engine.Projector` / `engine.Assembly`。`nestwal` 只提供物理日志原语，没有 `Committer` 或 `OpenRuntime`。
- WAL 只支持 codec 7，旧的 codec 5 和 6 会被明确拒绝。没有 `writer_version` 配置。
- 升级前先停旧进程，把要保留的数据落库，再使用新的 WAL 目录。框架不会自动删除旧文件，也不会推进 checkpoint。
- `CommitRecord` 的 digest 由 JSON 编码计算。改结构字段可能改变同一条记录的 digest，所以版本升级前要停掉旧进程并排空 WAL 和 outbox。不要用新二进制直接重放旧格式的未确认记录，框架不提供历史 digest 兼容。

## 限制

- `async` 接受写入后，锁外投影可能先于 WAL fsync 完成。`async` 本来就不保证断电前这一批 WAL 已经持久，也不保证失败的事务没有生效。Mongo 已经提交的结果会保留，框架不会猜测着回滚。`WAL.Ack` 写 checkpoint 前会强制刷覆盖的段，刷盘失败就进入 terminal 并停止推进水位。`strict` 和 `pipelined` 的持久承诺不受影响。
- WAL 按 at-least-once 重放。自定义投影存储和 effect 消费端都必须幂等，按第 6 节的要求实现。
- 缺省 `effect_order: entity` 下，不同实体的 effect 进 outbox 的顺序可能和 WAL 不同。依赖跨实体 effect 顺序的进程，把 `dataengine.projection.effect_order` 设为 `wal`。
- fsync 结果不确定时，进程只能停下来，由新进程重放决定最终历史。不要在线重试。
- 已 fsync、`strict` 已向调用方确认、但还没 ack 投影的记录，如果介质把它所在的块连同之后的全部内容整块清零，形态和没写回的零尾无法区分。它会被当作撕裂尾截断，记录丢失且不报 `ErrCorrupt`。checkpoint 之前的已确认记录不受影响。截断告警和 `nestwal.recovery.tail_truncated.*` 指标是发现这种情况的唯一线索，生产环境要对 `reason=zero_fill` 告警并核对投影结果。
- 最后一帧跨页半写回时会拒绝启动，需要人工处置，零页之后仍有非零字节时也一样。错误文本只有 `invalid frame payload checksum`，不带段号和偏移。坏帧在最后一段，起点是这一段里最后一个完整帧的结束偏移。
- 事务内 `ReleaseCast` 不会中途放锁。需要先放锁再做另一件事时，拆成两次业务调用。
