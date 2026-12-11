# 时间、定时器、心跳与行为控制

写游戏服的“过多久触发”和“每拍怎么推进”逻辑，第一步是选对时间尺子和驱动方式。Roost 将**业务时间**（玩法规则与测试快进）和**系统时间**（网络、租约、WAL、停机）彻底隔离，并在此之上分层构建了通用调度器、持久实体定时器、实体心跳、行为控制、场景变速域以及技能/Buff 推进器。

### 时间体系总览对照

| 机制 | 底层时钟 | 持久化与离线语义 | 适用场景 | 核心入口 |
| --- | --- | --- | --- | --- |
| **系统 / 单调时钟** | 真实系统时间（`time.Now` / `SystemNow`） | 不持久，不受 `time.logic_offset` 影响 | 租约续期、网络超时、重试、WAL、日志、驱动冷却与停机预算 | `time.Now`、`SystemNow` |
| **业务时钟与业务日** | 真实时间 + `time.logic_offset`（运行中受高水位约束不倒退） | 高水位持久化；跨天按 `time.business_timezone` 计算 | 活动窗口、冷却判定、每日/每周重置、道具过期、测试快进 | Nest 内读 `fctx.Now()`；服务 goroutine 读 `app.BusinessClock(r)`、`app.BusinessCalendar(r)` |
| **固定步世界时钟** | 本机单调时钟，从创建时的原点排拍 | 不持久；迟醒时逐步追赶，不跳过逻辑步 | 有独立 owner、每步必须有序执行的权威模拟 | [`infra/base/fixedstep`](../../infra/base/fixedstep/clock.go) |
| **持久实体定时器** | 业务时钟（毫秒对齐），不跟时间域变速 | 期限与参数随实体 DAO 落盘；离线/停服到期在下次加载后补触发一次 | 建造完成、行军到达、长时 Buff 到期写档、准点零点活动 | `roost add timer`、`framework/nest/entitytimer`、`infra/base/timer` |
| **实体心跳** | 调度按真实时间（10 个固定档位）；`Beat.Now` / `Elapsed` 按业务时钟或时间域 | 纯内存不持久，掉拍跳过不追帧，加载后由组件按状态重启 | 在线移动、AI 决策、周期回复/伤害、场景逻辑帧、动作与 Buff 推进 | `roost add heartbeat`、`gameplay/heartbeat` |
| **场景时间域** | 业务时间的分段线性映射（倍率 `[0, 100]`） | 锚点与倍率按业务需求选 `nopersist,sync` 或持久化 | 副本 2 倍速、瞄准慢放、技能时停 | `roost add timedomain`、`gameplay/timedomain` |

名词不熟可先读[入门与术语](../getting-started/quickstart.md)，底层实现契约见[时间体系实现](../internals/10-time.md)，其他模块见[文档总目录](../README.md)。

## 1. 双时钟与业务时间冻结

业务时间（`Now`）与系统时间（`SystemNow`）始终分别注入：测试中加速玩法时间时，Redis 租约、数据库连接与写超时绝不能跟着提前过期。

### 1.1 在 Nest 消息内统一读 `fctx.Now()`

在 Nest handler、心跳回调、entitytimer 回调以及 actionflow / AI / 技能回调中，业务时间一律通过 `fctx.Now()`（毫秒值 `fctx.NowMilli()`）获取。

每条消息或每一拍心跳在逻辑阶段建立请求上下文（`fctx.NewContext`）时冻结一次当前业务时间（真实时间 + `time.logic_offset`）。整条消息执行期间无论读取多少次，拿到的都是同一时刻——因此 handler、心跳的 `Beat.Now`、entitytimer 的 `Fire.Now`、actionflow / AI 缺省时钟以及代码生成的 `nowUnix` / `nowUnixMilli` 参数完全对齐，避免同一事务内前半段判“未过期”、后半段按另一时刻记账的裂口。

| 运行位置 | 业务时间获取方式 |
| --- | --- |
| Nest handler、心跳 / entitytimer / actionflow / AI / 技能回调 | `fctx.Now()`（禁止直接读 `app.BusinessClock` 或 `clock.Now()`，`glsvet` 会打 `hint:`；确需实时时钟可加 `//glsvet:live-business-clock <理由>`） |
| handler 形参 `nowUnix` / `nowUnixMilli`（`int64`） | Nest 分发包装在执行时由 `fctx` 自动填充，不经网络传输，排队/冷加载/重试耗时不计入；单测可直接传值 |
| 心跳 `Beat.Now` / `Elapsed`、entitytimer 的 `Host.Tick()` | 均直接复用本条消息冻结的 `fctx.Now()`（Tick 消息不带时间戳；指定时刻才用 `Host.TickAt`） |
| `actionflow` / `ai` / `timer.Scheduler` 未显式传时刻时 | 缺省取 `fctx.Now()` |
| Nest 之外（服务后台 goroutine、admin/GM 命令、启动阶段） | 经 `Config.Now` 注入 `app.BusinessClock(registry)`；在非 Nest 路径调 `fctx.Now()` 会退回实时读取进程业务时钟 |

冻结细节与派生值：
- **I/O 换池与等锁**：I/O 准备完成切回业务池继续执行时会重新冻结，交接快照 `ContextSnapshot` 不携带冻结时间；等待实体锁的耗时落在冻结之后，冻结的是“消息开始执行”的时刻。
- **进程时钟与测试**：App 启动时通过 `clock.SetOffset` 设置进程级偏移，与 `app.BusinessClock(registry)` 共享同一份 `time.logic_offset`。心跳和 entitytimer 装配时无需调用 `SetClock`（仅单测使用）；只建 Registry 不启 App 的单测可通过 `clock.SetOffset` 或 `clock.SetSource` 停住或单步推进时钟。
- **消息内派生值冻结**：`fctx.Frozen(key, compute)` 将本条消息首次计算结果缓存至请求结束（不进快照），场景时间域（[§7](#7-场景时间域gameplaytimedomain)）即靠它保证单条消息只看到同一个域时刻。

### 1.2 业务高水位

App 负责管理业务时间及其持久化高水位，运行中业务时间严格禁止倒退。`time.logic_offset` 保存完整 `time.Duration`（不截断为整秒）；测试环境允许初始负偏移，**生产环境必须为 0**，重启后同样受持久高水位约束。

### 1.3 固定步世界时钟：在已有 owner 上执行

`fixedstep.New(hz)` 建立一局的本地时钟（整数步/秒）；`clock.Run(ctx, lastTick, onTick)` **阻塞当前 owner**，从 `lastTick+1` 起串行调用 `onTick(tick, due)`。`due` 是计划时刻，不是实际执行时刻；第 `hz` 步恰好排在 `clock.Origin()` 后一秒。回调或启动工作慢时依次追赶已到期的步，不合并或跳拍。取消会唤醒等待，在两拍之间退出，不打断正在执行的回调；回调返回错误即终止。若每步持续超预算，本机时钟不能替业务消除积压。

时钟不新建 goroutine，不管理连接、房间或队列。调用方复用已有 owner 的生命周期，且回调不得等待网络 I/O。它是可选能力，不替换按通知推进的 Nest Ticker 或会跳过过期轮次的实体心跳。首个使用者 [FPS 房间](../../service/fpsroom/server.go) 以 60 Hz 驱动[原有的 join、推进和发布回调](../../service/fpsroom/world_tick.go)；30 Hz 状态发布、重连和关房策略都不属于时钟。

## 2. 业务时区与业务日

数据库与网络协议一律存绝对时刻（Unix 时间戳），“属于哪一天”统一在部署配置的**业务时区**内计算。框架明确忽略宿主机 `TZ` 与 `time.Local`，消除开发机本地时区与容器 UTC 不一致导致的跨天偏差（`glsvet` 会对业务目录内使用 `time.Local` / `time.LoadLocation` 打提示）。

### 配置与时区库

| 配置键 | 缺省值 | 约束 |
| --- | --- | --- |
| `time.business_timezone` | `UTC` | 合法 IANA 时区名（如 `Asia/Shanghai`、`America/New_York`）；拒绝 `Local`、空值或无法加载的名称 |
| `time.business_day_start` | `00:00` | 业务时区墙上时间（`HH:MM`），该时刻前归属前一个业务日 |

两个键均声明了 `shared` tag，工程内全部服务必须一致（由 `--check-config`、`roost config check --all` 和 `roost doctor` 校验），启动日志 `starting server` 会打印实际生效值。

**部署注意**：
- 生成工程的 `main.go` 默认导入 `time/tzdata`（约 450 KB），确保 distroless 等无 zoneinfo 镜像可正常加载；手写或旧工程须自行补上，否则启动直接报错，不会静默回退 UTC。
- IANA 时区名须严格按标准大小写书写：`asia/shanghai` 在大小写不敏感的 macOS 上能加载，到 Linux 镜像会直接失败。

### 读取业务日与每日重置

接口位于 `infra/base/clock`：经 `app.BusinessCalendar(registry)`（与 `clock.CalendarOf(clock)` 同源）或无 Registry 场景下的 `clock.BusinessDay(t)` / `DayStart(t)` / `NextDayStart(t)` 读取：

- `BusinessDay(t)` 返回 `clock.Day`（十进制 `YYYYMMDD`，如 20261020，零值表示尚未记录），可直接落入 DAO 并按大小比较。
- `DayStart(t)` / `NextDayStart(t)` 按业务时区墙上时间计算（夏令时切换日为 23 或 25 小时，重置点落入跳过或重复小时时当日仍只有一个起点）。
- 传入时刻应使用业务时间：Nest handler 中写 `cal.BusinessDay(fctx.Now())`，服务 goroutine 中写 `cal.BusinessDay(app.BusinessClock(r).Now())`。

**推荐每日重置模式（惰性重置）**：DAO 持久化“上次重置业务日”，登录或当日首次操作时计算 `BusinessDay(now)`，若与存档不同则在同一事务中执行重置，避免零点扫全服。确实需要准点触发（如零点推送、活动开门）时，用持久实体定时器（[§3](#3-通用定时器与持久实体定时器)）把期限设为 `NextDayStart(now)` 并在回调里续约下一天；周重置由业务基于 `DayStart(t).Weekday()` 自行推算。

## 3. 通用定时器与持久实体定时器

### 3.1 `timer.Scheduler` 核心契约

`infra/base/timer` 的通用 `Scheduler` 保留纳秒级期限，同期限节点按确定顺序触发，驱动方式与持久化由宿主掌控（若宿主仅持久化到毫秒，入队前必须先对齐到毫秒精度，避免重启恢复后同期限顺序漂移）。

- **创建与快照**：`NewTimer`（typed，自动复制 payload，支持 `ChangeFunc` 持久化）与 `NewClosureTimer`（纯内存闭包）按注入时钟的 `now + delay` 固定期限。在 Tick 回调内新建的节点会延迟到最外层 Tick 收尾时才入堆并触发持久化通知，不会在当轮重复触发；期限不受后续回调耗时影响。
- **返回值与改期**：回调返回正 `Duration` 表示从本次 `Tick(now)` 自动续期；返回 `<= 0` 默认结束。显式调用 `ChangeTimer(ctx.Node.ID, base, delay)` 会覆盖返回值（`base` 为零值取注入时钟，传 `ctx.Now` 从本次触发时刻算起），被改期的节点移出堆并在最外层 Tick 结束时按最后一次改期放回。
- **取消不可复活**：`RemoveTimer` 取消正在执行或待放回的节点后，回调返回值与后续改期均不使其复活；对不存在的 ID 调 `ChangeTimer` / `RemoveTimer` 返回 `false`。
- **持久化钩子与故障恢复**：出堆删除、按返回值续期和取消堆中节点会立即触发 `ChangeFunc`；延迟入堆/改期的节点在最外层 Tick 收尾时汇总通知（同回调内建后又删的节点仍先 upsert 再 delete，便于宿主推进 ID 种子）。`Scheduler` 不提供独立事务：若持久化钩子 panic，剩余变化不再回调，宿主必须回滚事务并重建 `Scheduler`。加载时发现非法/过期记录且 `NeedsCleanup` 为真时，留到正常事务 Tick 清理，不在水合阶段写 DAO。

### 3.2 按实体的持久定时器（`entitytimer`）

属于单个实体的准点业务（Buff 到期写档、建造完成、行军到达、离线产出）使用 `roost add timer --entity <Entity>` 接入，三部分协同工作（命令细则见 [CODEGEN_REFERENCE](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)）：

1. **状态存实体 DAO**：DAO 持有节点 map 与 ID 种子两个持久字段。组件按需从 DAO 构建临时 `Scheduler`，钩子写回 DAO，增删改全部归属当前 Nest 事务并随 WAL 落盘或回滚，无第二份存储。
2. **触发在实体锁内**：生成的 Tick handler（`rollback=undo`，默认 `async`）无参调用 `Tick()`，按 `fctx.Now()` 执行。回调只改 DAO、记 effect，禁止 I/O 与阻塞。
3. **进程内最小堆驱动**：`framework/nest/entitytimer`（由 `wiring/entitytimer` 装配）仅索引已加载实例的最早期限（加载时和事务 `nest.AfterCommit` 后上报；回滚不上报，卸载/删档即移出）。到点时经 `nest.Client.Dispatch` 投递单条 Tick，不按在线人数轮询；投递前核对实例代际，已卸载或被新实例取代的直接丢弃。

**适用边界**：`roost add timer` 明确拒绝 Remote 托管实体（`remote=managed`，所有权会跨进程迁移而驱动仅索引本进程实例）和 `noPersist` 实体（无存储支撑补触发）。不通过生成器手写接入可参考 game-demo 的 `timer_component.go` 与 `tick_world_timers.go`。

### 3.3 投递预算、背压与离线补触发

`entitytimer.Config` 按 Driver 维度控制投递节奏（非全进程限速，也不限制单实体单次 Tick 内到期节点数）：

| 字段 | 默认值 | 说明 |
| --- | --- | --- |
| `BatchLimit` | `128` | 单轮最多检查的到期实例数（含失效条目） |
| `BatchInterval` | `10ms` | 预算耗尽后的最短系统时间间隔，不补跑错过轮次（默认理论上限 `12,800` 条/秒） |
| `Redeliver` | `10s` | 投递后长期未收到提交报告时的重投间隔 |

若准入失败（如 `ErrQueueFull` 或引擎停止中），本轮立即中止，整个 Driver 按**系统单调时钟**至少退让 `1s`（一轮最多打一条 Warn），未尝试与失败条目留在堆中等待重试。默认 `128 / 10ms` 只是保护初值而非容量承诺：若峰值到期速率持续高于预算，需调大预算或拆多 Driver，并对 `entitytimer.overdue_ms{driver}` 指标配置告警。

**离线与回调视图**：
- **不追帧，只补触发一次**：驱动不唤醒离线实体；实体不在内存期间到期的节点在下次加载后只触发一次，由业务利用 `entitytimer.Fire`（`Deadline`、`Now`、`Overdue`、`LoadedAt`、`Interval`）自行按 `(Now - Deadline) / Interval` 补算错过周期。确实需要离线也准点触发的全局任务应另建全局调度或扫描。
- **回调内读写同一视图**：在回调内新增、改期、取消其他或自身节点，均共享当次 Tick 的内存调度视图，`Timer` / `Timers` 立即可见最新状态，避免“无则建之”在单次 Tick 内重复登记；最外层 Tick 结束时统一上报新最早期限。

### 3.4 与 `heartbeat` 的分工

两者共享同一条 Nest 准入、同 ID 排队与实体事务执行链，但职责互补不可互换：
- **`entitytimer`**：持久、准点、带参数、离线仍须结算（建造、行军到达、活动切换、保护期结束）。
- **`heartbeat`**：纯内存、在线周期推进、停顿后顺延不补格（移动、AI、周期 Buff/回复、场景逻辑帧）。

同一玩法常组合使用：例如行军到达由 `entitytimer` 保证准点持久，行军途中的大地图 AOI 位置刷新用 1～2Hz 心跳按公式计算写 `QueueMove`。

## 4. 实体心跳（`gameplay/heartbeat`）

跑在 Nest 业务池上的实体周期逻辑统一以 `gameplay/heartbeat` 为底层，不要手写“服务 goroutine 每 N 秒发消息给实体”的循环。房间、场景本身就是实体，其逻辑帧同样作为自身心跳登记，框架不提供“非实体心跳”。

### 4.1 投递方式与接入

由配置 `heartbeat.delivery` 在启动时选定投递方式（运行期不可切换）：
- **`batch`（缺省）**：每 64 个到期登记打包为一个 Nest 批量作业；CPU 开销显著更低，但同快池普通业务消息 p99 会略高。Remote 托管实体始终走单目标投递。
- **`dispatch`**：每个到期登记投递一条单目标 Nest 消息。

回调运行在实体专属 Nest worker 的实体锁与事务内（快池实体走快池、慢池走慢池），可以改 DAO、记 effect、调 `QueueMove`，但严禁阻塞、I/O 或调用 `Dispatch` / `Request`；返回错误则本拍事务回滚。

生成工程通过 `roost add heartbeat --entity <Entity>` 自动生成驱动、组件和 `wiring/heartbeat` 装配（注意该 Mod 按需装配：开启后空转也每 10ms 推进一格，且停机预算多占 3s）。手写接入模式如下：

```go
var Heartbeat = heartbeat.NewDriver(heartbeat.Config{Name: "game"})

func (c *RegenComponent) OnInitFinish(_ *entity.EntityCreateParam, _ bool) error {
	c.hb = Heartbeat.NewHost(c.owner)
	reg, err := c.hb.Register("regen", time.Second, c.onBeat)
	if err != nil {
		return err
	}
	c.regenReg = reg
	if c.dao.Regenerating() { // 心跳不持久，加载后按业务状态重启
		return reg.Start()
	}
	return nil
}

func (c *RegenComponent) OnDestroy(entity.EntityDestroyReason) { c.hb.OnDestroy() }

func (c *RegenComponent) onBeat(b heartbeat.Beat) error {
	if c.regen(b.Elapsed) { // 按经过时间推进，而非按“拍数”
		c.regenReg.Stop()
	}
	return nil
}
```

> 控制实体行为的移动、技能与 AI 决策不要直接手挂组件心跳，应走 `actionflow.BeatRunner` / `Behavior` 与 `ai.NewBeatController`（见 [§5](#5-移动与动作movement-与-actionflow)、[§6](#6-行为控制状态位与-ai-决策)）。

### 4.2 核心 API、固定档位与跳拍保护

心跳仅支持 **10 个固定档位**：`50ms`、`100ms`、`200ms`、`500ms`、`1s`、`2s`、`5s`、`10s`、`30s`、`60s`（其他间隔用 `heartbeat.PeriodAtMost` 向下取档）。驱动每 10ms 走一格，按 `hash(实体 ID)` 错开相位消除整点尖峰；空闲时应 `Stop`，停止状态的登记不占调度。同一实体的多个登记**各自投递、不合并**。

| API / 选项 | 行为与要点 |
| --- | --- |
| `Host.Register(name, period, fn, opts...)` | 返回停止状态的 `*Reg`；`name` 在实例内唯一。不随事务回滚 |
| `Reg.Start` / `Stop` / `SetPeriod` | 事务内调用**提交后生效、回滚作废**；加载发布前立即生效。Remote 共享模式时 `Start` 返回 `ErrHeartbeatRemoteShared` |
| `Reg.Close()` | 立即离开驱动并释放名字，允许同实例马上同名重建；已在队列里的旧拍到达后按过期丢弃。之后 `Start`/`SetPeriod` 返回 `ErrRegClosed` |
| `Host.OnDestroy()` | 实例永久离开驱动；若组件漏调，驱动要等到下次到期才替其清理（最晚延迟一个最长档周期，计 `dropped{reason="removed"}`） |
| `WithDurability(policy)` | 支持 `memory` / `async`（缺省）/ `strict`，其他策略返回 `ErrUnsupportedDurability`。**`strict` 每拍在实体 worker 上持锁等 WAL 落盘**，快池高频心跳禁用 |
| `WithTimeDomain(d)` | 调度仍按真实时间，但 `Beat.Now` 与 `Elapsed` 改为域时间（见 [§7](#7-场景时间域gameplaytimedomain)） |

**Beat 字段与防雪崩规则**：
- `Beat.Now` 为本拍冻结业务时间（或域时间）；`Beat.Elapsed` 为距上次执行（首拍距启动生效）的经过时间，并自动夹在 `[0, max(1s, 档位)]`（挂时间域时上限再乘倍率，时停为 `0`），防止掉拍或时钟跳变导致实体一拍瞬移。`Period`、`Skipped`（仅观测）和 `First` 随拍给出。
- **不追帧、单拍在途**：上一拍未完成或准入队列满（`ErrQueueFull`）时新拍直接跳过，计 `heartbeat.skipped_total{reason}` 并限频打 Warn（缺省 10s 一条）。在途拍卡住 10s 触发兜底重投（退避翻倍上限 80s），旧重投晚到按代际识别并记 `heartbeat.dropped_total{reason="duplicate"}` 丢弃。
- **实体卸载核对**：投递前与执行前均校验实例与令牌；同 ID 重载的新实例不会执行旧实例残留拍。投递后、执行前刚好被卸载的实体，可能像普通消息一样触发一次冷加载。

### 4.3 Remote 托管实体与共享模式

**kind 声明决定如何认领所有权，不决定心跳何时返回错误。** 普通 Remote 托管 kind 缺省独占，实例可临时进出共享模式。声明 [`ownership=shared`](remote-entity.md#声明天生共享的-kind) 的 kind 首次认领就写共享记录，不经过独占，也不能 `LeaveRemoteSharedMode`。生成的 `entity.DeclareRemoteSharedKind` 登记只在本进程生效，各认领方应使用一致的声明。没有权威记录但已有本地实例时，即使普通 Nest 请求只读，也可能触发首次认领；缺省 kind 认领为本进程独占，声明共享的 kind 则认领为共享。

`Register` / `Start` 只检查**实例当前状态**，不主动认领。驱动对 `Draining` / `Fenced` / `Quarantined` 不投递；每个投出的 Remote 心跳仍须过写准入，成本高于本地实体，宜选较低频率。下表以一个登记为例，首拍计数取成功准入、处理完毕后的值。`Stats.Registered` 只数在调度中的登记，`Delivered` 是投递数，不是回调数。

| 调用或准入时点 | 结果 | 计数 |
| --- | --- | --- |
| 实例已经是 `Sharing` / `Shared` | `Register` 返回 `nil` 和可用 `errors.Is` 匹配的 `ErrHeartbeatRemoteShared`；对已有登记 `Start` 也返回该错误 | 拒绝本身不投递、不计自动停拍；不会把已在跑的登记立即停掉 |
| 新实例仍为 `Unknown`（包括 `ownership=shared`） | `Register` 返回停止的登记和 `nil`；若 `Start` 时仍为 `Unknown`，也返回 `nil` | `Registered` 从 0 到 1（启动生效时）；此时尚无投递或回调 |
| 首拍的写准入确认 `Shared` | 实体锁内停掉登记；该拍不调用业务，提交后不再调度 | `Delivered=1`、`Executed=0`、`StoppedShared=1`、`Registered=0` |
| 首拍确认本进程 `LocalOwned` | 有效独占者正常执行一次回调并继续调度；不一律禁挂 Remote | `Delivered=1`、`Executed=1`、`StoppedShared=0`、`Registered=1` |

**运行中切入共享**：下一个到期拍通过准入、在实体锁内看到 `Sharing` / `Shared` 时才停掉该登记，计 `heartbeat.stopped_total{reason="remote_shared"}` 并限频 Warn；共享窗口内没有到期拍，就不会因切换本身而停。此时不通知业务回调。与此不同，AI 若在已知共享态请求挂拍，错误经 `OnError` 报告，而不作为 `SetStrategy` 的返回错误；两者都不改变动作与任务结束通知的送达路径。

**普通实例回到独占后不自动恢复**：直接登记用 `Reg.Start`，动作组与任务用 `Behavior.Beat().Sync()`，AI 用 `controller.SetStrategy(controller.Strategy())`（需解除冻结时 `Recover()` 也会对齐），Buff / 技能用 `SyncBuffDriver()` / `Stepper.Sync()`，带 `SaveEvery` 的场景落库需 `Leave` 后再 `Enter`。永久共享 kind 没有这条恢复路径；需要周期逻辑时，由负责该实体的服务定时发 Nest 消息。

心跳相关指标见[指标清单](../operations/observability.md#实体心跳gameplayheartbeat)。

## 5. 移动与动作（`movement` 与 `actionflow`）

移动由动作驱动：`Move` 是被动状态组件，`MoveTo` / `Follow` 动作由 `ActionRunner` 经 `BeatRunner` 挂心跳每拍推进 `Move.Advance`。寻路在发起 `MoveTo` 前完成并将路径传入；巡逻不是内置组件，而由 AI 策略按状态发起 `MoveTo`。完整示例见 [`gameplay/movement` 示例](../../gameplay/movement/example_test.go) 与 game-demo 的 [WALKTHROUGH](../../demo/WALKTHROUGH.md)。

### 5.1 组件装配与事务回滚边界

实体共享同一个 `*heartbeat.Host`，并实现 `movement.MapOwner` 与 `movement.MoveOwner`；销毁时按 `MapBasic.OnDestroy` → `Host.OnDestroy` 顺序收尾：

```go
m.host = driver.NewHost(m)
m.mb, _ = movement.NewMapBasic(m, m.host, movement.MapConfig{Fields: daoFields, SaveOnLeave: true, Save: saveToDAO})
m.move, _ = movement.NewMove(m.mb, movement.MoveConfig{Locate: movement.LocateIn(entityManager.Get)})
m.flow, _ = actionflow.NewBeatRunner(actionflow.ActionRunnerConfig{Registry: registry, GroupForKind: groups}, actionflow.BeatConfig{Host: m.host})

// handler 内：先完成全部可能失败的校验与状态修改，最后一步才调用动作接口
if err := m.mb.Enter(sceneID, movement.InterestSpace{Interest: interest}, at); err != nil {
	return err
}
_, err := m.flow.Runner().Start(ActMoveTo, movement.MoveToParam{Path: path, Speed: 6}, 0, time.Time{})
return err
```

**关键事务边界**：`ActionRunner` 与 `MissionRunner` 属于纯内存状态，**不随 Nest 事务回滚**。因此业务必须把 `Start` / `Enqueue` / `End` 放在 handler 最后一步。若之后仍发生回滚，`Move` 和心跳登记会随事务撤销，残留动作不会被 tick；业务可调 `BeatRunner.Sync()` 重新对齐心跳（下一拍 `Advance` 返回 `Replaced` 并取消残留动作）。

`BeatRunner` 按动作组挂心跳（`"actionflow/<组号>"`），周期取动作实现的 `actionflow.TickIntervaler` 返回值向下取档（不实现取 `BeatConfig.Period` 缺省 `100ms`；返回 `0` 不挂心跳）。组空闲时停跳，多组各自投递不合并。若启动动作时实例已是 `Sharing` / `Shared`，需要周期 tick 的动作会因挂不上心跳以 `ErrHeartbeatRemoteShared` 失败结束；已挂的心跳后来在共享态停拍则只是停止推进，不会因此结束动作。

### 5.2 `MapBasic` 与 `Move` 运行规则

- **`MapBasic`（场景、坐标与落库）**：坐标与朝向权威保存在业务 DAO 的 `nopersist,sync` 字段中（`movement.MemFields` 仅适用于测试或不持久 NPC，不支持 `rollback=state` 与同步脏标）。落库只在 `SaveOnLeave` 或周期心跳 `"map.save"`（`SaveEvery`）触发且数据有变更（含仅 `SetFacing`）时回调 `Save`。
  - `SetPos` 先调 `Space.QueueMove`（走提交门）再写字段，失败则全不改；`Enter` / `Leave` 在事务提交并释放实体锁后才通知 `Space`（同事务先进后出互相抵消；注意 `pipelined` handler 下极短窗口内后续消息可能早于登记导致 `QueueMove` 报 `ErrInterestUnknown`，登记异常经 `MapConfig.OnSpaceError` 报告）。
  - `Published()` 提供无锁的最近已提交快照供跟随者读取（在提交且释放锁后更新，同拍回调内读到的仍是上一拍值）。“在场景内”与“移动中”不持久化，重载实体后由业务重新 `Enter`；卸载不等于离开场景，`OnDestroy` 不调 `Leave`。
- **`Move`（路径与跟随）**：`MoveTo` / `Follow` 返回令牌，新调用取代旧令牌。`Advance(token, elapsed)` 按 `速度 × elapsed` 推进，亚格位移自动累积，不追帧；遇 `Terrain` 检查相邻采样点之间真正进入的格，斜线在中间格只走很短一段也不能跳过阻挡；仅碰到格角不额外检查旁格，阻挡仍停在上一个采样点，遇 `policy.ErrInterestQueueFull` 背压则本拍作废下拍续走。移动进度与亚格位置随事务回滚恢复。跟随目标查找（`LocateIn`）仅限本进程内存。

| `StopReason` | 触发条件 | 对应动作结论 |
| --- | --- | --- |
| `Arrived` | 路径走完；或 `Follow` 设 `stopWhenReached` 且进入 `keep` 距离 | 成功 |
| `Replaced` | 被新 `MoveTo`/`Follow` 取代或已 `Stop` | 取消 |
| `Blocked` / `LeftScene` / `TargetLost` / `TargetLeft` / `Refused` | 地形阻挡 / 自身离场 / 目标离线或不在本进程 / 目标离场 / 其他写位置失败 | 失败（原因为该 `StopReason`） |

### 5.3 选频与不适合逐拍移动的玩法

- **频率选择**：`MoveToParam.Period` / `FollowParam.Period` 默认 `movement.DefaultMovePeriod`（`200ms`，5Hz），适合 MMO / SLG；频率只影响位置复制粒度，不改变行进总耗时。动作游戏或近战贴身可显式传 `100ms`。
- **SLG 行军不要逐拍移动**：行军沿公式即可按需算任意时刻位置，到达用 `entitytimer`（[§3](#3-通用定时器与持久实体定时器)）；只有大地图 AOI 需要服务端视野时才挂 1～2Hz 心跳直接算位置写 `QueueMove`。
- **帧同步 / 强确定性不要用心跳移动**：心跳 `Elapsed` 随调度抖动变化，不具备跨运行逐帧一致；格斗、MOBA、RTS 帧同步应走 Lockstep（见 [Sync 手册](sync.md) 第 6 节）。技能逐 tick 确定性见 [§8](#8-技能与-buff-推进驱动)。

## 6. 行为控制、状态位与 AI 决策

### 6.1 `actionflow.Behavior` 组装与生命周期

`actionflow.Behavior` 是框架默认的 `ActionList` 实现，把 `ActionRunner`（配 `Beat` 时自动用 `BeatRunner`）、`MissionRunner` 和上层 `Observer`（通常是 `*ai.Controller`）按固定顺序串联：

```go
m.behavior, _ = actionflow.NewBehavior(m, actionflow.BehaviorConfig{
	Registry: registry, GroupForKind: groups,
	Beat:     &actionflow.BeatConfig{Host: m.host},
	Observer: m.ai,
	OnError:  logError,
})
```

核心编排语义：
- **通知与归属顺序**：动作结束先交当前任务再交观察者（但任务在自身回调期间同步触发的动作失败或超时，观察者会先收到）；任务结束先取消归属它的全部动作再通知观察者。凡在任务回调期间（含其同步引出的其他回调）发起的动作均归属当前任务，AI 或 handler 发起的动作不归属任务。
- **关闭与销毁顺序**：实体 `OnDestroy` 必须依次执行 `controller.Close(reason)` → `behavior.OnDestroy()`（以 `ErrOwnerDestroyed` 取消在途动作与任务并归零指标 `running`，不在事务内执行）→ `host.OnDestroy()`。换场景重建调 `Behavior.Close(reason)`，之后经 Behavior 发起动作/任务返回 `ErrBehaviorClosed`（绕过它直接调 `Runner()` 虽不受拒绝但会因心跳已关报 `ErrBeatRunnerClosed`）。
- **任务心跳与计划时限**：实现 `TickIntervaler` 且返回正数的当前任务自动挂 `"<Beat.Name>/mission"` 心跳。`MissionPlan` 中单步配置 `Timeout` 与 `Retry` 时，检查粒度由 `MissionPlan.Period`（缺省 `100ms`）决定；**动作所在组被冻结（如定身）期间 `Timeout` 暂停计时**，解冻后按剩余时长继续（自定义 `ActionList` 须实现 `actionflow.FrozenTimer`）。`Retry` 仅对 `Failed`/`Expired` 生效，被取消（含 `FreezeCancel`）直接走 `OnFail`。
- **启动即完成**：`Action.Start(ctx) (done bool, result ActionResult, err error)` 返回 `done=true` 时立刻结算且不挂心跳（例如已在终点的 `MoveTo`）。
- **动作指标**：开启 `BehaviorConfig.Metrics: true` 会记录 `actionflow.actions.started_total`、`ended_total` 与 `running`（见[指标清单](../operations/observability.md#动作gameplayactionflow可选)），建议按实体采样，勿全服常开。

### 6.2 同组取代、跨组冲突与冻结动作组

- **同组取代（`Replacer`）**：当前动作可实现 `ReplaceBy(ctx, next) ReplaceDecision`：返回 `ReplaceAllow`（缺省）取消当前动作并启动新动作；`ReplaceKeep` 保留当前动作并以取消态结束新动作（`Start` 返回 `nil`）；`ReplaceReject` 保留当前动作并返回 `ErrReplaceRejected`。强制结束（`End`/`EndAll`/`EndAction`）、冻结打断与跨组抢占不询问 `Replacer`。
- **跨组冲突（`Conflict`）**：配置 `BehaviorConfig.Conflict(running, incoming)` 后，新动作启动前按组号升序检查其他运行中的组：任一组返回 `BlockIncoming` 则拒启动（`ErrBlockedByGroup`）；否则取消所有返回 `PreemptRunning` 的当前动作后再启动。被抢占组的排队项保留，待抢占方结束后推进（若仍被新抢占方阻挡会逐个失败；需要整类清空应显式调 `ClearQueue` 或 `EndAction`）。
- **计数冻结与 `Recover` 签名区分**：冻结支持多来源叠加计数（每次 `Freeze` 须配对一次 `Recover`，多 `Recover` 返回 `ErrActionGroupNotFrozen`），冻结期间 `Start` 报 `ErrActionGroupFrozen`、心跳暂停且解冻后 `Elapsed` 重新起算。`FreezePause` 暂停当前动作，`FreezeCancel` 取消当前动作（保留排队项）。
  - **经 `Behavior` 调用**：`Behavior.Freeze(group, mode)` / **`Behavior.Recover(group ActionGroup) error`** —— 仅需 1 个参数，`Behavior` 自动使用自身时钟（`fctx.Now()` 或域时间）记录冻结时长并解冻。
  - **直接经底层 `ActionRunner` 调用**：`ActionRunner.Freeze(group, mode)` / **`ActionRunner.Recover(group ActionGroup, now time.Time) error`** —— 需显式传入当前时刻 `now`。

### 6.3 状态位与门控（`gameplay/state`）

`gameplay/state` 管理彼此独立的布尔事实（如定身、缴械、保护期），而非状态机：

```go
catalog, _ := state.NewCatalog(
	state.Def{ID: Rooted, Name: "rooted", Sync: true},
	state.Def{ID: Protected, Name: "protected", Persist: true},
	state.Def{ID: Manual, Name: "manual"},
)
m.stateDao = state.NewStateDao(id, "game", catalog) // 含 Persist 或用 rollback=state 时须注册进实体 DaoManager
m.states = state.NewSet(m.stateDao, state.SetConfig{OnError: logError})
m.gate, _ = state.Gate(m.states, m.behavior, logError,
	state.Rule{State: Rooted, Group: GroupMove, Mode: actionflow.FreezeCancel},
	state.Rule{State: Disarmed, Group: GroupFight, Mode: actionflow.FreezePause},
)
```

使用要点：
- **按来源写入与派生**：`Add`/`Remove`/`RemoveSource` 存在 `StateDao` 内随事务回滚（未将 `StateDao` 登记进 `DaoManager` 时，在 `rollback=state` handler 中修改会报 `state.ErrRollbackNotCaptured`；持久状态在事务外改报 `ErrNotInTransaction`，改名等于丢弃旧数据）。派生状态用 `Provide(id, fn)` 现算，数据拥有者变更后必须调 `Changed(id)` 才会刷新观察者与同步脏位。
- **门控与回滚观察者**：能用 `state.Gate` 表达的动作冻结不要手写 `Watch`；回滚后 `Watch` 会收到 `Change.Rollback=true` 通知，仅用于重建内存派生状态（门控冻结会自动对齐，但已被 `FreezeCancel` 打断的动作不会复活），**严禁在回滚通知内写 DAO 或发网络消息**。
- **从 Buff 派生**：控制效果唯一真源是 Buff，通过 `combatComponent.BindStates(set, combatcomponent.StateBinding{State: Stunned, Tags: []combat.Tag{"stun", "freeze"}})` 派生状态（霸体免疫、韧性缩时、控制递减 DR 在施加 Buff 前由业务判定）。状态位不内建时长：长时离线标记走 `entitytimer`，短时控制走 Buff。

### 6.4 AI 决策心跳与配置驱动选策（`gameplay/ai/decision`）

`ai.NewBeatController(hooks, ai.BeatConfig{Host: m.host})` 为实体挂载独立心跳 `"ai"`（缺省 `500ms`，策略可实现 `TickInterval()` 动态切档，如战斗 `200ms` / 空闲 `1s`；无策略或无定时 `Freeze()` 时停跳；`FreezeFor(d, interrupt)` 期间心跳照跳但不决策，到期首拍自动恢复）。

在 Roost 中，实体的 AI 决策分为两类互补模式，可按需搭配：

| 需求 | 推荐机制 | 说明 |
| --- | --- | --- |
| **持续执行与多拍行为树** | `ai.BehaviorStrategy` / `ai.NewStagedStrategy`（`ai.ParseStages`） + `actionflow.Behavior` | 维护运行中树游标、分阶段（`SetStage`）与 `TaskflowAction` 中断收尾；通过 `controller.OnEvent` 缓冲事件（上限 `MaxEvents` 缺省 64，下一拍读取后清空，冻结/无策略时丢弃，不作可靠消息通道）；按实体开启 `Registry.TraceNodes()` 采样轨迹 |
| **配置驱动的即时选策** | **`gameplay/ai/decision`** + `ai.NewDecisionStrategy` | 收到刺激事件或经过一拍时，按纯配置（`roost.ai.decision/v1`）同步一步算出新的持久决策状态与有序意图，不直接操作实体，再交由独立的执行策略经 `actionflow` 落实。详见**[配置驱动的实体 AI 决策](../gameplay/ai-decisions.md)** |

生成工程执行 `roost add behavior --entity <Entity> [--ai] [--state]` 可一键脚手架接入（注意 `--state` 仅生成 Catalog 声明，`Set`/`Gate` 接线由业务补全；AI 不调用 `SetStrategy` 不会启动心跳）。

## 7. 场景时间域（`gameplay/timedomain`）

全局业务时钟不支持变速；副本加速、慢放或技能时停通过挂在场景实体上的 `timedomain.Domain` 实现（生成工程用 `roost add timedomain --entity <Scene>`）。

域时间是业务时间 $B$（本条消息冻结的 `fctx.Now()`）的分段线性映射：

$$D(B) = \text{AnchorDomain} + (B - \text{AnchorBusiness}) \times \text{Rate}$$

倍率范围 `[0, 100]`（可在 `Config` 中收窄，默认生成 `[0, 4]`；`0` 表示时停），`SetRate` 以生效时刻为新锚点保证域时间连续单调不减。

### 场景与成员接线

```go
// 1. 场景实体初始化（DAO 含 TimeAnchorBusiness / TimeAnchorDomain / TimeRate 三个 sync 字段，副本推荐 nopersist,sync）
scene.time, err = timedomain.New(sceneTime{dao}, timedomain.Config{MinRate: 0, MaxRate: 4})

// 2. 场景 handler 内调速（仅允许在场景实体锁内调用，越界报 ErrRateOutOfRange；提交后发布给成员）
if err := scene.time.SetRate(2); err != nil {
	return err
}

// 3. 成员构造行为组件与 AI 时传入场景域
behavior, _ := actionflow.NewBehavior(member, actionflow.BehaviorConfig{
	Registry: registry, GroupForKind: groups,
	Beat: &actionflow.BeatConfig{Host: host, TimeDomain: scene.time},
})
brain, _ := ai.NewBeatController(hooks, ai.BeatConfig{Host: host, TimeDomain: scene.time})
```

关键特性与边界：
- **无锁快照与单调读**：成员通过 `Domain.Now()` / `Rate()` / `Read()` 无锁读取已提交快照（经 `fctx.Frozen` 冻结在当前消息内）。域内部维护已分发的最大域时间以保证单调性，调速瞬间成员与客户端可能存在微秒～毫秒级的“发布延迟 × 倍率”误差，随后自动收敛。
- **调度不涨 CPU**：挂上时间域后，心跳仍按真实时间档位调度，仅把 `Beat.Now` 与 `Elapsed` 换算为域时间（`Elapsed` 上限放大为 `max(1s, 档位) × 倍率`）。高倍率下单拍步长增大，会降低移动与碰撞采样精度，应按玩法在 `Config` 收窄倍率上限。
- **换场景重建（不支持 `SetTimeDomain`）**：时间域在构造时绑定，旧域记下的时限与基线在新域中无意义。成员换场景或场景重载后，须在 handler 最后一步先 `Close` 旧组件（释放同名心跳登记）再按新域重建：
  - 行为与 AI：`brain.Close(...)`、`behavior.Close(...)` → 重新 `NewBeatController` / `NewBehavior`。
  - 技能与 Buff：`combat.CloseBuffDriver()`、`runtimeBeat.Close()` → 按新域重新 `AttachBeat` / `NewRuntimeBeat` → 调 `SyncBuffDriver()` 与 `skill.Stepper.Sync()`（即 `runtimeBeat.Sync()`）。
- **与持久定时器的边界**：`entitytimer` 及写入 DAO 的业务到期时刻（如邮件过期、活动截止）始终走全局业务时间，不随场景时间域变速。

## 8. 技能与 Buff 推进驱动

技能推进（`skill.Stepper`）与 Buff 过期（`CombatComponent.DriveBuffs`）的**规则**与**驱动方式**解耦，通过电平式接口 `skill.Driver{Wake() error; Sleep()}`（必须幂等且不阻塞）接入不同宿主：

- **快池实体**：使用 `gameplay/skill/combatcomponent` 的心跳适配 `NewRuntimeBeat` / `AttachBeat`（自动在有工作时启跳、空闲时停跳）。
- **定步长房间（Lockstep / 塔防 / 自走棋）**：直接用 `skill.NewStepper` 与 `DriveBuffs`，每帧由房间循环推进醒着的实体 `StepToTick(frame, 1)` / `StepBuffsToTick(frame)`（示例见 `skill.ExampleStepper_fixedStepLoop`）。
- **单元测试**：`Driver` 置 `nil`，手动调用 `StepTo` / `StepBuffs`。

### 统一 `skill.TickClock` 与常用接入

技能与 Buff 必须共用同一把 `skill.TickClock`（`Length` 范围 `[1ms, 1s]`，`Origin` 默认 Unix 纪元；**一旦有 tick 持久化进 DAO 或 checkpoint，严禁再改 `Length` 和 `Origin`**）：

```go
var SkillClock = skill.TickClock{Length: 50 * time.Millisecond}

// 心跳驱动的战斗单位 Buff（默认 1Hz，清空自动停跳）
err := combat.AttachBeat(combatcomponent.BeatConfig{
	Host: host, Clock: SkillClock, TimeDomain: scene.time,
	Periodic: regen.Active, OnBeat: regen.Beat, // 可选：挂接业务自定义周期工作
})
id, outcome := combat.ApplyBuff(spec, combat.CurrentTick(), source)

// 心跳驱动的技能 Runtime（默认取不大于 tick 长度的最长档，如 50ms；挂于场景或角色实体）
beat, err := combatcomponent.NewRuntimeBeat(runtime, combatcomponent.RuntimeBeatConfig{
	Host: host, Clock: SkillClock, TimeDomain: scene.time,
})
castID, err := beat.Start(program, skill.CastInput{Caster: caster, Target: target}) // 放 handler 最后一步
err = beat.Do(func(rt *skill.Runtime) error { return rt.Release(castID) })
```

| 核心 API | 说明 |
| --- | --- |
| `skill.NewStepper` / `Stepper.StepTo` / `StepToTick` | 驱动无关的 Runtime 推进器；忙时逐 tick 推进，空闲时不推进并通知 `Sleep` |
| `Stepper.Start` / `Input` / `Do` / `CatchUp` / `Sync` / `Stats` | 所有改 Runtime 的输入一律走 `Start`/`Input`/`Do`（先追到输入 tick 再执行并通知驱动）；读冷却或弹药前先调 `CatchUp`；驱动状态被外部打断后调 **`skill.Stepper.Sync()`** 重新对齐 |
| `combatcomponent.NewRuntimeBeat` | 构造心跳驱动的 `*RuntimeBeat`（内部**嵌入 `*skill.Stepper`**，因此在实例上直接调用 `beat.Sync()` / `beat.Start(...)` 即调用 `skill.Stepper` 的方法），登记 `"skill"` 心跳；销毁或换域时调 `Close()` |
| `CombatComponent.DriveBuffs` / `AttachBeat` / `SyncBuffDriver` / `CloseBuffDriver` | Buff 推进与 `"combat"` 心跳适配（周期取 `Granularity` 缺省 `1s` 向下取档）；`Periodic` 变化或 Remote 回到独占后调 `SyncBuffDriver()` |

### 事务、加载与逐 Tick 确定性

- **事务边界**：Buff 心跳的启停、过期、属性投影与派生状态通知随实体事务提交或回滚；但技能 Runtime 不在 Nest 回滚域内（详见[技能与战斗边界](../gameplay/combat-and-space.md)），因此 `Start`/`Input`/`Do` 必须放在 handler 最后一步。若之后仍发生事务回滚导致施法留在 Runtime 而心跳启动被撤销，调用 **`skill.Stepper.Sync()`**（经 `beat.Sync()`）即可立即补挂心跳，或等下一次电平式输入自动补齐。
- **加载恢复**：`OnInitFinish` 不在事务内，停服期间已到期的 Buff 会在驱动第一步才清理并写 DAO（第一步前 `ActiveBuffs` 仍含过期项）。从 checkpoint 恢复出仍有工作的 Runtime 后，须在构造推进器后主动调一次 `skill.Stepper.Sync()`。
- **精度与确定性**：心跳驱动下 Buff 最多晚一个心跳周期加 tick 取整过期（短控密集场景可调小 `Granularity`）。只要输入序列落在相同 tick 上且单步落后不超过 `MaxCatchUp`（心跳缺省 `max(1s, 周期) × max(倍率, 1)`），Runtime 无论在何种驱动节奏下都保持逐 tick 确定性；超过 `MaxCatchUp` 时剩余 tick 会一次性跳过（计入 `Stats().Jumps` 并限频 Warn），该区间不再满足逐 tick 确定性。切勿绕过推进器直接调 `TickBuffs` 或 `Runtime.Advance`。

## 9. 运维与排查要点

- **区分两类时间异常**：排查超时与到期问题时，先区分是业务时钟推进（`time.logic_offset` / 高水位）还是机器系统时钟漂移；日志与故障记录统一采用系统时间。
- **开发期双钟测试**：单测与集成测试应同时注入业务时钟与系统时钟，显式验证快进业务时钟不会触发数据库、租约或网络超时。
- **静态检查兜底**：`cmd/glsvet` 的 `-clockhints` 可捕获大部分业务包误用 `time.Now`、`time.Local` 及 Nest handler 绕过 `fctx.Now()` 的写法，但无法穿透任意自定义包装，代码评审仍需守住时钟边界。
