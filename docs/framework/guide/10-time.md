# 时间与定时器

框架把时间分成两种：业务时间管玩法规则里的期限，系统时间管网络、租约和停机。这样测试时可以让活动时间快进，而数据库连接不会跟着立刻超时。本篇还讲建立在业务时间上的定时手段：按实体的持久定时器、实体心跳、移动与行为控制、场景变速，以及技能和 Buff 的推进。写到期、周期逻辑或任何“过多久”的规则前读它。

选时钟时先问一句：这是游戏规则里的期限，还是网络、租约、停机要等的时间？前者用业务时间，后者用系统时间。在 Nest 消息里，业务时间一律读 `fctx.Now()`。

名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/10-time.md)，其他模块见[模块总目录](../README.md)。

## 1. 双时钟

业务时间用于玩法活动、冷却和需要在测试里控制的游戏期限。系统时间用于 lease、网络期限、重试、WAL、日志和停机。

业务 `Now` 和系统 `SystemNow` 分别注入：

- Nest 消息里的业务时间读 `fctx.Now()`，见 §1A。
- 服务里的业务时间缺省取 `app.BusinessClock`。
- 系统时间缺省是 `time.Now`。

加速了玩法时间，Redis 租约和写超时不能跟着加速。所以这两类等待不要混用同一个时钟。

## 1A. 在 Nest 消息里取业务时间

Nest 消息里的业务时间只从 `fctx.Now()` 取，毫秒值用 `fctx.NowMilli()`。

每条消息、每一拍心跳在开始执行时把业务时间冻结一次。进程业务时钟等于真实时间加 `time.logic_offset`。同一条消息里读多少次，拿到的都是同一个值。

因此 handler、心跳的 `Beat.Now`、entitytimer 的 `Fire.Now`、actionflow / AI 的缺省时间、生成的分发包装填的 `nowUnix` 参数都是同一时刻。同一个事务里，不会出现前一行按一个时刻判定“没过期”、后一行按另一个时刻记账的情况。

| 在哪里 | 业务时间从哪里来 |
| --- | --- |
| Nest handler、心跳回调、entitytimer 回调、actionflow / AI / 技能的回调 | `fctx.Now()`。不要直接读 `app.BusinessClock` 或 `clock.Now()`。glsvet 会对 Nest handler 里这两种读法打 `hint:`；确实要读实时时钟的，写 `//glsvet:live-business-clock <理由>` |
| handler 参数 `nowUnix` / `nowUnixMilli`（`int64`） | 生成的 Nest 分发包装在 handler 执行时从 `fctx` 填入（`fctx.Now().Unix()` / `fctx.NowMilli()`）。这个值不在消息里传，生成的 Sender 签名里没有它，endpoint 也不填。排队、冷加载、重试耽搁的时间不算在内。单测里 handler 仍可以直接传值 |
| 心跳 `Beat.Now` / `Elapsed` | 这一拍消息冻结的 `fctx.Now()`。驱动的缺省时钟就是 `fctx.Now` |
| entitytimer 的 Tick | Tick 消息不带时间。`Host.Tick()` 不带参数，按这条消息冻结的业务时间触发，`Fire.Now` 和回调里读到的 `fctx.Now()` 相同。handler 里增删改定时器，起点也是这个时刻。要指定时刻用 `Host.TickAt` |
| `actionflow` / `ai` / `timer.Scheduler` 没给时间时 | `fctx.Now()` |
| 不在 Nest 消息里：服务 goroutine（活动协调器、匹配、spawner 的决策循环）、admin / GM 命令、启动阶段、驱动自己的循环 | 读 `app.BusinessClock(registry)`，服务经 `Config.Now` 注入。在这些地方调用 `fctx.Now()` 会实时读进程业务时钟 |

`roost add timer` 生成的 Tick handler 不带时间参数，组件的 `Tick()` 也不带参数。

### 冻结发生在什么时候

冻结点是请求上下文建立的时刻（`fctx.NewContext`）。对 Nest 消息来说，就是逻辑阶段开始执行的时刻。

I/O 准备完成、换池继续执行时，会重新冻结一次。交接快照 `ContextSnapshot` 不带冻结的时间。

等实体锁的时间算在冻结之后。冻结的是“这条消息开始执行”的时刻，而不是拿到锁的时刻。

### 进程业务时钟和 Registry 业务时钟

两者读同一份 `time.logic_offset`。App 启动时用 `clock.SetOffset` 设置进程级偏移。

所以心跳和 entitytimer 的进程装配不调用 `SetClock`，驱动缺省读 `fctx.Now`。`SetClock` 只给测试用。

只建 Registry、不启动 App 的测试里，两者可能不同。这时用 `clock.SetOffset` 或 `clock.SetSource` 设置进程业务时钟。`clock.SetSource` 用来替换真实时间来源，可以让时间停住或单步前进。

### 一条消息里的派生值

`fctx.Frozen(key, compute)` 把一次执行里第一次算出的值冻结下来。它和 `Now` 生命期相同，不进快照。时间域（§4D）用它保证一条消息读到同一个域时间。

## 2. 业务高水位

App 管理业务时间和它的持久高水位。运行中业务时间不允许倒退。

初始 offset 可以为负，测试里可以这样设。生产环境必须为 0。重启后仍受持久高水位约束。

offset 保存完整的 Duration，不会截断成整数秒。

## 2A. 业务时区与业务日

存储和协议里的时间一律是绝对时刻（Unix 时间戳）。“哪一天”只在**业务时区**里算。

业务时区和每日重置时刻是部署配置，App 启动时读一次。框架不读机器的 `TZ` 或 `time.Local`：容器里 `time.Local` 是 UTC，开发机上是本地时区，同一份代码的跨天时刻会不一样。

### 配置业务时区

| 键 | 缺省 | 含义 |
| --- | --- | --- |
| `time.business_timezone` | `UTC` | IANA 时区名，例如 `Asia/Shanghai`、`America/New_York`。`Local`、空名、加载不了的名字在加载时拒绝 |
| `time.business_day_start` | `00:00` | 每日重置时刻，业务时区的墙上时间，两位 `HH:MM`。业务日从这一刻开始，之前的时间算前一天 |

这两个键在 App 的配置声明里。`--check-config`、doctor 的 `config-check`、`roost config check` 用同一处检查。

两个键都标了 `shared`，同一工程的各个服务必须相同。`roost config check --all` 和 doctor 的 `config-across-services` 会检查这一点。

生成器把它们写进每个服务的开发配置和生产示例。启动日志的 `starting server` 一行会打印实际的 `business_timezone` 和 `business_day_start`。

### 读取业务日

接口在 `infra/base/clock` 的 `Calendar` 和 `Day`。

- 取日历用 `app.BusinessCalendar(registry)`。它挂在 `app.BusinessClock(registry)` 上，和 `clock.CalendarOf(clock)` 是同一份。没有 Registry 的代码用进程级的 `clock.BusinessDay(t)`、`clock.DayStart(t)`、`clock.NextDayStart(t)`。
- `BusinessDay(t)` 返回 `clock.Day`，即业务日的日期，写成十进制 `YYYYMMDD`，例如 `20261020`。它可以直接存进 DAO、按大小比较。零值表示“还没有过”。
- `DayStart(t)` 返回 `t` 所在业务日的起点，不晚于 `t`。`NextDayStart(t)` 返回下一个起点，晚于 `t`。两者都是业务时区里的时刻。
- 重置时刻按墙上时间算。夏令时切换那天是 23 或 25 小时，不按固定 24 小时推。重置时刻落在被跳过或重复的那一小时时，那一天仍只有一个起点。

传进去的时刻本身仍是业务时间，带 `time.logic_offset`：

- Nest handler 里用本条消息冻结的时间：`cal.BusinessDay(fctx.Now())`（§1A）。这样同一事务里判断“今天领过没有”和记下的业务日是同一天。
- Nest 之外的服务用 `cal.BusinessDay(app.BusinessClock(r).Now())`。

### 写每日重置

推荐写法是惰性重置：

1. DAO 里存上次重置的业务日。
2. 登录或当天第一次操作时，算 `BusinessDay(now)`。
3. 和存的值不同，就在同一个事务里重置。

这样不需要在零点扫描全服。

需要准点动作时，比如零点推送、活动开门，用按实体的持久定时器（§4）。期限取 `NextDayStart(now)`，在回调里再登记下一天。

周重置由业务按 `Day` 自己推，例如取业务日起点的 `Weekday()`。

glsvet 会对业务包（`game` 目录）里的 `time.Local`、`time.LoadLocation` 打印提示。

### 时区数据库

加载时区需要 zoneinfo。生成工程的 `main.go` 导入了 `time/tzdata`（约 450 KB），所以 distroless 运行镜像没有 zoneinfo 也能加载。

手写的或旧工程的 `main.go` 要自己加这个导入。否则启动检查会报 `is not a time zone this process can load` 并拒绝启动，不会悄悄退回 UTC。

时区名照 IANA 原样写，大小写也要一致。macOS 文件系统不区分大小写，`asia/shanghai` 在开发机上能从系统 zoneinfo 加载，到 Linux 镜像里就加载不了。

## 3. Scheduler

通用 Scheduler 保留纳秒期限，同一期限的节点按确定顺序触发。谁来驱动 Tick、怎么持久化，由宿主决定。

宿主只持久化到毫秒时，入队前要把期限对齐到同一精度，否则恢复后排序可能变化。纳秒精度的持久化要看宿主自己能不能做到。

### 创建定时器

`NewTimer` / `NewClosureTimer` 用调用时注入时钟的 `now + delay` 固定期限。typed timer 会同时复制 payload，调用返回后输入缓冲可以复用。

在 Tick 回调里创建定时器时：

- 入堆和持久化通知推迟到最外层 Tick 结束。
- 期限不会因为后面的回调耗时而重算。
- 新节点不会在这次 Tick 里触发。入堆时期限已到的，由下一次 Tick 处理。
- 同一个回调里新建又取消的，钩子仍先收到一次 upsert，再收到删除。宿主可以靠 upsert 推进持久的 ID 种子。

加载时，非法或过时的记录会被识别并告警。`NeedsCleanup` 为真时，由正常的事务 Tick 执行清理，水合阶段不写 DAO。

回调取消、重新安排、同期限顺序和再次触发，都应该有业务测试。

### 回调返回值与改期

回调返回正的间隔，表示按本次 `Tick(now)` 的时间自动重排。返回 0 或负值，任务默认结束。

回调里显式调用 `ChangeTimer(ctx.Node.ID, base, delay)` 会覆盖返回值，包括返回 0 的情况。`base` 为零值时读注入的业务时钟；传 `ctx.Now` 时从本次触发时刻算起。只想从触发时刻往后推自己的，直接返回间隔就行。

被显式改期的回调节点会一直移出堆，到最外层 Tick 收尾时才按最后一次改期放回。重入 Tick 也不会让它提前触发。

### 取消

`RemoveTimer` 取消正在执行或等待放回的回调节点后，回调的返回值和之后的改期都不会让它复活。需要新任务就重新 `NewTimer`。

对已经不存在的 ID 调用 `ChangeTimer` / `RemoveTimer`，返回 false，不产生效果。已不存在包括本轮已触发结束、已取消、从未登记。Tick 内外行为一致。

这些规则对 typed 节点和闭包节点相同。区别是只有 typed 节点通过 `ChangeFunc` 持久化。

### 持久化钩子

钩子在 Tick 期间就会收到变化：

- 到期出堆时的删除、按返回值重排的 upsert、取消堆中节点的删除，都立即回调。
- 等待放回的节点在最外层 Tick 收尾时各回调一次 upsert。多次改期只发最后一次。

钩子 panic 时，调度器的内存状态已经一致，下次 Tick 不会重放，但剩下的变化不再回调。宿主要把这次 Tick 当作失败：回滚事务并重建 Scheduler。

钩子里可以调用调度器：取消、改期、新建、重入 Tick 都行。收尾时先把等待的节点全部入堆，再依次发 upsert。所以钩子重入 Tick 时，可能触发还没收到 upsert 的节点。调度器按钩子看到的状态发变化：

- 从未通知过的 ID，先补发一次 upsert 再发删除。按 upsert 推进 ID 种子的宿主，重建后不会复用这个 ID。
- 钩子不持有的节点，不再发删除。

在到期出堆的通知（删除或补发的 upsert）里取消或改期该节点，本次回调不执行。效果和在回调执行前取消或改期一样。

### 在宿主里使用

SLG 的行军或建造可以用 typed 节点保存任务身份和期限。宿主要把到期删除、改期写回和业务状态放在同一把锁、同一个事务里。

Scheduler 不提供独立事务。回调 panic 后撤销 DAO，仍由宿主负责。

按实体接入时不用自己写宿主，见 §4。

## 4. 按实体的持久定时器

到点要做的事属于某个实体时，比如 Buff 到期、建造完成、行军到达，用 `roost add timer --entity <Entity>`。它把 §3 的 Scheduler 接到实体上，分三部分：

- **期限存在实体自己的 DAO 里。** DAO 有两个持久字段：节点 map 和 ID 种子。生成的组件每次调用时从 DAO 新建一个 Scheduler，钩子写回 DAO，用完丢弃。增删改都在调用所在的 Nest 事务里，回滚就是 DAO 的回滚。持久化走 DataEngine 的正式链路，没有第二份存储。种子随 upsert 推进，重启后不复用 ID。
- **触发在实体的 Nest 锁内。** 生成的 Tick handler（`rollback=undo`，缺省 async）调用组件的 `Tick()`，按这条消息冻结的业务时间（`fctx.Now`，§1A）触发。回调改的数据和节点的删除、续期写在同一条 WAL 记录里。回调只改 DAO、记 effect，不做 I/O，不阻塞。
- **驱动在 core 里。** 代码在 `framework/nest/entitytimer`，由 `wiring/entitytimer` 装配。驱动在进程内按“已加载实例的最早期限”维护一个小堆。实例加载时报告存量的最早期限；事务提交后（`nest.AfterCommit`）报告新的最早期限，回滚的事务不改。卸载、删档、撤销新建时，实例离开索引。

驱动只在最早期限到了时，经 Nest 正式准入给那一个实体投递一次 Tick，不按在线人数轮询。投递前会核对实例，已卸载、已删档、被同 ID 新实例取代的直接丢弃。时间取 `fctx.Now`，按毫秒算：在 Nest 消息里是这条消息冻结的业务时间，在驱动自己的循环里是实时读的进程业务时钟。Tick 消息不带时间。

命令的生成物、文件归属和参数细则见 [CODEGEN_REFERENCE](../../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) 的“roost add timer”一节。实现契约见[实现篇](../impl/10-time.md)的“按实体的持久定时器驱动”一节。

### 和 heartbeat 怎么分工

两者走同一条执行链：Nest 正式准入、同 ID 排队、实体 Guard 和事务执行。没有另设一套业务 worker。

- 持久定时器用 `nest.Client.Dispatch` 投递生成的 Tick handler。
- heartbeat 的单目标投递也走这个入口，普通本地实体还可以用 Nest 的 `DispatchTryBatch`。

实体检查、事务和回滚由 Nest 执行链负责。两类驱动各自保留必要的投递前实例检查。框架不提供只转发一次 Dispatch 的公共包装。

`entitytimer` 保存绝对业务期限和回调参数，随 DAO 提交和回滚，适合建造完成、行军到达这类事。`heartbeat` 只登记在线时的周期工作，适合移动、AI，停顿后顺延，不补格。

两者不能互相替代。heartbeat 的在途结算代替不了 timer 提交后的期限报告；持久任务也不要改成逐拍扫描。

### 投递预算

`entitytimer.Config` 给每个 Driver 设投递预算。生成的组件没指定时用默认值。

| 字段 | 默认值 | 作用 |
| --- | --- | --- |
| `BatchLimit` | 128 | 单轮最多检查的到期实例数，失效条目也占预算 |
| `BatchInterval` | 10ms | 用完预算后的最短系统时间间隔；不补追错过的轮次 |
| `Redeliver` | 10s | 投递后迟迟没有收到提交报告时的重投间隔 |

准入失败时立即结束本轮。准入失败包括队列满（`ErrQueueFull`）、引擎停止中等，都是引擎层面的问题，换下一个实体也不会成功。

准入失败后：

- 整个 Driver 至少退让 1s，一轮最多打一条 Warn。
- 没尝试的任务留在到期堆里，不标记在途，不计失败。
- 失败的那个任务也保留，之后重试。

冷却按系统单调时间算，和可以偏移的业务期限分开。直接调用 `DeliverDue`、或者由更早的期限发起唤醒，都绕不过冷却。

多个 `DeliverDue` 并发调用时只有一个推进，其余直接返回 0。

任务始终按期限排序，同一期限按实体 ID 排序。预算只会推迟执行，不会删除 DAO 里的任务。

这些预算是按 Driver 算的，不是全进程限速。它们也不限制单个实体一次 Tick 里到期的节点数，或业务 handler 的运行时间。大量任务同时到期时会分批延迟；需要更低的延迟就调整 Driver 配置，并配合 Nest 容量一起验证。默认的 128 / 10ms 只是保护性的初始值，不是测出来的服务器容量。

单个 Driver 的吞吐上限是 `BatchLimit / BatchInterval`，缺省 128 / 10ms，即每秒 12,800 条。持续到期速率高于它时，积压会一直增长，驱动不会补跑追回。按峰值到期速率配预算，或者把实体分到多个 Driver。

积压用 `entitytimer.overdue_ms{driver}` 观察。它是每轮投递之后堆顶条目超过期限多久，单位毫秒，未到期为 0。持续上升说明预算或 Nest 准入跟不上，应该告警。

### 处理离线期间的到期

框架不追帧。实体不在内存期间（离线、停服）到期的节点，在实体加载后只触发一次，不管错过了多少个周期。

回调参数 `entitytimer.Fire` 带足了业务自己补算需要的信息：

| 字段 | 含义 |
| --- | --- |
| `Deadline` | 原定期限：最近一次登记 / 改期 / 续期算出的到期时刻 |
| `Now` | 实际触发时刻（这次 Tick 的业务时间） |
| `Overdue` | 原定期限不晚于本实例加载时刻：加载后的补触发 |
| `LoadedAt` | 本实例加载时刻（本进程新建的为零值） |
| `Interval` | 最近一次登记 / 续期用的间隔（周期定时器的周期） |

回调返回值和 Scheduler 一样：正值是下次间隔，从 `Now` 算起；0 或负值表示结束。

错过了几个周期由业务自己算，例如 `(Now - Deadline) / Interval`。框架不算，也不循环补触发。

驱动不会唤醒不在内存的实体。离线实体的到期只在下次加载时处理。

### 在回调里改定时器

回调里可以通过同一个组件做这些事：登记下一阶段、取消或改期其他节点、显式改期自己。

这些操作共享当前 Tick 的调度视图。当前回调结束后按 Scheduler 的组合规则落定，最外层 Tick 结束时才报告新的最早期限。框架不会从中间的 DAO 状态重建另一份堆。

这个视图只属于当前调用栈，退出或 panic 时清掉。事务回滚仍然只撤销 DAO。

回调里的 `Timer` / `Timers` 读的也是这份视图：

- 刚登记的、刚改期的立即可见，显示新期限。
- 刚取消的立即不可见。
- 正在触发的节点自己可见，显示原定期限；显式改期后显示新期限。

这和 `ChangeTimer` / `RemoveTimer` 能否成功是一致的。所以“没有就建一个”的写法不会在一次 Tick 里重复登记。回调之外读 DAO。

### 支持哪些实体

`roost add timer` 拒绝 Remote 托管实体（`remote=managed`）和 `noPersist` 实体，并说明原因：

- Remote 托管实体的所有权会在进程间迁移，而驱动只索引本进程加载的实例。
- `noPersist` 实体没有可以用来补触发的存储。

### 不用生成器接入

game-demo 的 World 没有用这个生成器。demo 是手写的参考实现，不依赖生成器的产物。

它手写了组件、Store 适配、Tick handler 和驱动接线，直接调用 `framework/nest/entitytimer`。相关代码在 `timer_component.go`、`tick_world_timers.go`，以及 game 服务 `activity.go` 里的 `startWorldTimers`。不用生成器时，可以照这个写法接入同一套驱动。

## 4A. 实体心跳

所有跑在 Nest 业务池上的实体周期逻辑都以 `gameplay/heartbeat` 为底层。这包括移动、actionflow / AI 的 tick、周期性伤害与回复、冷却推进、房间或场景实体自己的逻辑帧。

不要再写“服务 goroutine 每 N 秒给实体发一条消息”的循环。

### 心跳怎么执行

驱动把到期的登记交给 Nest，有两种方式，由配置 `heartbeat.delivery` 决定：

| 取值 | 方式 |
| --- | --- |
| `batch`（缺省） | 按 64 个一批交给 Nest 批量作业。同一实体有已准入、还没执行完的消息时，这一拍排在它后面。Remote 托管实体仍然每拍一条单目标消息 |
| `dispatch` | 每个到期的登记投一条单目标 Nest 消息 |

`batch` 方式的进程 CPU 低得多，但同一快池上普通业务消息的 p99 会高一些。这个值在启动时确定，运行中不切换。

框架注册的心跳 handler 在**实体自己的 Nest worker 上、实体锁和事务内**调用回调，和该实体的其他消息串行。快池实体在快池执行，慢池实体在慢池执行，由 Nest 按实体种类分流。

所以回调里能做的事和普通 handler 一样：改 DAO、记 effect、`QueueMove`。Sync 的冻结和提交门照常成立。

回调只做内存计算和入队，不阻塞、不做 I/O、不调用 `Dispatch` / `Request`，这是快池的规则。回调返回错误时，本拍事务回滚。

### 手写接入

一个 Nest 引擎对应一个驱动，写成包级变量。组件取宿主、登记，按自己的状态启停。进程装配用 `wiring/heartbeat`。

```go
// 业务包：一个驱动（与 Nest 引擎一一对应）。
var Heartbeat = heartbeat.NewDriver(heartbeat.Config{Name: "game"})

func (c *RegenComponent) OnInitFinish(_ *entity.EntityCreateParam, _ bool) error {
	c.hb = Heartbeat.NewHost(c.owner)
	reg, err := c.hb.Register("regen", time.Second, c.onBeat)
	if err != nil {
		return err
	}
	c.regenReg = reg
	if c.dao.Regenerating() { // 心跳不持久：加载后按自己的持久状态决定是否启动
		if err := reg.Start(); err != nil { // 只在 Remote 共享模式下返回 ErrHeartbeatRemoteShared
			return err
		}
	}
	return nil
}

func (c *RegenComponent) OnDestroy(entity.EntityDestroyReason) { c.hb.OnDestroy() }

func (c *RegenComponent) onBeat(b heartbeat.Beat) error {
	full := c.regen(b.Elapsed) // 按经过时间推进，不按“第几拍”
	if full {
		c.regenReg.Stop()
	}
	return nil
}

// 进程装配（依赖 Nest Mod，先于 Nest 停止）：wiringheartbeat.NewMod(entityAccess, Heartbeat)
```

控制实体行为的逻辑（移动、技能、AI 决策）不要这样直接挂组件心跳。把它写成动作，由 `actionflow.BeatRunner` 挂心跳，见 §4B。

### 在生成工程里接入

`roost add heartbeat --entity <Entity>` 生成上面这套接线：

- 工程唯一的驱动 `game/modules/heartbeat/driver_gen.go`（`Driver`）。
- 实体的 `HeartbeatComponent`：构造时调用 `Driver.NewHost`，`OnDestroy` 时调用 `Host.OnDestroy`，提供 `Register(name, period, fn)` / `Beat(name)`。
- 把 `heartbeat` Mod 加进实体所在的服务，bootstrap 装配 `wiring/heartbeat`。它在 Nest 之后启动、之前停止，服务的 Init / Shutdown 不用改。

业务只需要写 `heartbeat_beats.go` 里的 `onHeartbeatInit`，在加载或新建时登记。生成的示例登记是停止状态。

这个 Mod 按需装配，不在新工程的缺省 Mod 集里。实体侧没有开销，但驱动空转时也每 10ms 走一格，而且多一个 Mod 会让停机预算多 3s。

命令细则见 [CODEGEN_REFERENCE](../../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) 的“roost add heartbeat / behavior / timedomain”一节。

### API

| API | 说明 |
| --- | --- |
| `Driver.NewHost(entity)` | 每个实体实例一个宿主（Remote 托管、慢池实体都可以） |
| `Host.Register(name, period, fn, opts...)` | 登记，返回停止状态的 `*Reg`；name 在实例内唯一。一个实体可以有多个登记，**各自投递、不合并**。Remote 托管实体处于共享模式时返回 `ErrHeartbeatRemoteShared` |
| `Reg.Start` / `Stop` / `SetPeriod` | 启停、换档。在事务里调用时**提交后生效、回滚作废**；不在事务里（加载发布前）立即生效。回调里调用的随本拍事务。`Start` 返回 `error`：Remote 托管实体处于共享模式时返回 `ErrHeartbeatRemoteShared`、不启动，其余情况为 nil |
| `Reg.Close()` | 撤销一个登记：立即离开驱动、释放名字（同一实例上马上可以同名再 `Register`），之后 `Start` / `SetPeriod` 返回 `ErrRegClosed`。已经投出、还在队列里的拍到达时不执行回调（按过期丢弃）。与 `Register` 一样不随事务回滚。行为组件换场景重建时经 `Behavior.Close` / `Controller.Close` 调用（§4D） |
| `Host.OnDestroy()` | 卸载、删档、撤销新建时由组件调用：实例永久离开驱动，之后的启停被忽略。组件漏调时，驱动在登记到期、发现实例已移除时替它撤销（计 `dropped{reason="removed"}`），但要等到期，最多一个最长档位的周期 |
| `WithDurability(policy)` | 本登记心跳 handler 的持久级别，缺省 `async`；只支持 `memory` / `async` / `strict`，选 `pipelined` 等其他级别时 `Register` 返回 `ErrUnsupportedDurability`。心跳本身什么都不持久；回调改了持久字段时按这里提交（`memory` 下改持久字段在提交点被拒）。**`strict` 每一拍都在实体 worker 上、持实体锁等提交落盘**（改了持久字段的拍要等一次 WAL 持久化才释放 worker），快池实体的高频心跳不要用；只有要求“这一拍的结果一定落盘才算”的少数登记才用，并选低档位 |
| `WithTimeDomain(d)` | 本登记按场景的时间域计时（§4D）：调度仍按真实时间，`Beat.Now` / `Elapsed` 是域时间 |

### 选档位

只有 10 个固定档位，不支持任意周期：50ms、100ms、200ms、500ms、1s、2s、5s、10s、30s、60s。

建议：

- 移动用 200ms。MMO / SLG 常见 2～5Hz，对应 `movement.DefaultMovePeriod`。动作游戏要更细时，在动作参数里给 100ms。
- AI 用 200ms～500ms。
- Buff、回复、冷却用 1s。
- 空闲时 `Stop`。停止的登记不占调度。

驱动 10ms 走一格，**相位 = hash(实体 ID)**。同一档位的实体均匀落在周期内的各格，不会出现整点尖峰。同一实体同一档位的登记落在同一格，但仍然各发一条消息。

首拍在启动生效后的 (0, 周期] 内到来。

### Beat 字段与跳拍

| 字段 | 含义 |
| --- | --- |
| `Now` | 本拍业务时间：这一拍消息冻结的 `fctx.Now`（§1A），回调里再读 `fctx.Now` 是同一个值；挂了时间域（§4D）时是域时间 |
| `Elapsed` | 距本登记上次执行（首拍：距启动生效）的业务时间，夹到 `[0, max(1s, 档位)]`：掉拍、停顿、业务时钟被调整时不让一拍走出几公里。挂了时间域时是域时间的经过，上限再乘倍率，时停时为 0 |
| `Period` | 本登记当前档位 |
| `Skipped` | 上次执行以来跳过的拍数，只供观测 |
| `First` | 本次启动后的第一拍（重载后重新启动、Stop 后再 Start 都算新的一次） |

框架不追帧。每个登记最多有一拍在途。上一拍还没执行完（还在排队或正在执行）时，到期的拍会被**跳过**，不累积，不补发。快池准入满（`ErrQueueFull`）同样按跳拍处理。

在途的拍按投递代际识别：

- 卡住 10s 后有兜底重投，阈值逐次翻倍，上限 80s。重投沿用原拍的代际。
- 原拍执行之后才到的旧重投或旧交回，按 `heartbeat.dropped_total{reason="duplicate"}` 丢弃，不执行回调，也不会让下一拍被当成重复。

跳拍计入 `heartbeat.skipped_total{reason}`，并打限频 Warn。缺省 10 秒一条，汇总这段时间的计数。

回调按 `Elapsed` 算一次，例如移动距离 = 速度 × Elapsed。

需要逐 tick 确定性的逻辑（技能 Runtime）在回调里把自己推进到 `Now` 对应的 tick。这是组件自己的推进，不是框架追帧，见 `combatcomponent.RuntimeBeat`（§4E）。

### 实体卸载时

驱动投递前会核对实例。已卸载的、已被同 ID 新实例取代的、还没发布的都不投，也不唤醒不在内存的实体。

执行时会再核对一次实例和令牌。实体卸载后又以同一 ID 重载，新实例收到旧实例的拍时按过期丢弃，不会在新实例上跑旧登记的回调。

投递之后、执行之前被卸载的实体，可能因为这条消息被 Nest 冷加载一次。这和发给它的任何其他消息一样。

### Remote 托管实体

心跳只在当前拥有方跳：

- 本进程实例处于独占拥有（`LocalOwned`）时，投递并执行。
- 首次接触（`Unknown`）时，交给 Nest 的 Remote 写准入判定。
- 转移中、已隔离的不投。

所有权迁移时，旧拥有方离开 `LocalOwned` 之后不再执行任何一拍。新拥有方加载实例（组件重新登记）或实例回到 `LocalOwned` 后开始跳。两边不会同时跳。

每一拍都要经过一次 Remote 写准入（I/O 阶段），比普通实体贵，档位要选低一些。

### Remote 共享模式

共享模式下不允许挂载心跳。进入共享模式（`EnterRemoteSharedMode` 之后），各写者进程的实例都是 `Shared`，都经分布式锁写，本地分不出该由谁来跳。

共享与否是运行期的所有权状态，不是实体种类的声明。同一种类的实体可以独占，也可以共享，`LeaveRemoteSharedMode` 后回到独占。所以框架分两处拦：

- 实例已经在共享模式（`Sharing` / `Shared`）时，`Register` 和 `Start` 返回 `ErrHeartbeatRemoteShared`，不登记、不启动。
- 登记时合法、之后才进入共享的，下一拍在实体锁内**停掉这个登记**，`Active()` 变为 false，回调不执行。这种情况包括拥有方调用了 `EnterRemoteSharedMode`，以及第二个写者加载共享实体时实例是 `Unknown`、第一拍的写准入把它转成 `Shared`。停掉时计 `heartbeat.stopped_total{reason="remote_shared"}`，并打限频 Warn，间隔同跳拍的 `WarnInterval`，缺省 10 秒一条，汇总个数。

实体上每个已启动的登记都在自己下一次到期时被停掉，所以全部停掉最多要一个最长档位的周期。这期间不会有任何一拍执行回调。

回到独占后不会自动恢复。`LeaveRemoteSharedMode` 之后，被停掉的登记保持停止，业务调用 `Start` 后才恢复。共享期间业务状态可能已经被其他写者改过，是否还要跳由业务判断。

共享实体的周期逻辑由业务层自己驱动，例如由负责它的服务按周期给它发 Nest 消息。

### 和持久定时器怎么分工

- 持久、准点、离线也要算的事，用 entitytimer（§4）：Buff 到期写档、建造完成、行军到达、活动阶段、离线产出。
- 在线周期推进，用心跳：移动、AI、周期效果、冷却、逻辑帧。

同一件事可以两者都用。比如行军到达是 entitytimer 的期限，行军途中给 AOI 的位置用 1～2Hz 的心跳。

心跳不持久，实体加载后由组件重新启动。

房间、场景本身就是实体，它们的逻辑帧就是自己的心跳登记。框架不提供“非实体心跳”。

实现契约见[实现篇](../impl/10-time.md)的“实体心跳”一节，指标见 [OBSERVABILITY](../OBSERVABILITY.md) 的“实体心跳”一节。

## 4B. 移动与动作

移动和 actionflow 动作都跑在实体自己的心跳上。这一节讲怎么把移动组件接到实体上、怎么在 handler 里发起移动，以及什么玩法不该用逐拍移动。

两条基本规则：

- 移动由动作驱动。`Move` 是被动组件，只提供设定和推进的接口。`MoveTo` / `Follow` 动作由实体的 `ActionRunner` 驱动：runner 给动作所在的组挂心跳，每拍动作调一次 `Move.Advance`。
- 控制实体行为的逻辑都经过动作。移动、技能、AI 决策统一经 `ActionRunner` 下发和收尾，不要绕过动作直接驱动组件。

### 组件

| 类型 | 包 | 做什么 |
| --- | --- | --- |
| `BeatRunner` | `gameplay/actionflow` | 让实体的 `ActionRunner` 由心跳 tick：每个组的当前动作挂这个组的心跳（`"actionflow/<组号>"`，周期取动作的 `TickInterval`），组空闲时停 |
| `MapBasic` | `gameplay/movement` | 所在场景、位置、朝向，以及与 AOI 的接线：进场景 `Enter`、位置变化 `QueueMove`、离开 `Leave`；落库由业务选 |
| `Move` | `gameplay/movement` | 被动：速度、路径或跟随目标、状态；`MoveTo` / `Follow` 设定、`Advance(token, elapsed)` 推进一次、`Stop`。自己不挂心跳 |
| `MoveTo` / `Follow` 动作 | `gameplay/movement` | `RegisterActions` 以业务选定的种类注册；Start 设定移动，每拍 Tick 调 `Advance(ctx.Elapsed)`，移动结束即动作结束 |

寻路这类重计算在发起 `MoveTo` 之前做，路径作为参数传进去。框架没有巡逻组件，巡逻是 AI 策略按自己的状态发起 `MoveTo`。

完整的接法见 [`gameplay/movement` 的 Example](../../../gameplay/movement/example_test.go)。

### 接到实体上

一个实体一个心跳宿主，各组件共用。实体要实现两个接口：

- `movement.MapOwner`：被跟随时读位置。
- `movement.MoveOwner`：动作通过它找到组件。

`OnDestroy` 里先调 `MapBasic.OnDestroy`，再调 `Host.OnDestroy`。

```go
m.host = driver.NewHost(m)
m.mb, _ = movement.NewMapBasic(m, m.host, movement.MapConfig{Fields: daoFields, SaveOnLeave: true, Save: saveToDAO})
m.move, _ = movement.NewMove(m.mb, movement.MoveConfig{Locate: movement.LocateIn(entityManager.Get)})
m.flow, _ = actionflow.NewBeatRunner(actionflow.ActionRunnerConfig{Registry: registry, GroupForKind: groups}, actionflow.BeatConfig{Host: m.host})

// handler 里（实体锁与事务内）：先做完会失败的校验与修改，最后一步才调用动作接口。
if err := m.mb.Enter(sceneID, movement.InterestSpace{Interest: interest}, at); err != nil {
	return err
}
_, err := m.flow.Runner().Start(ActMoveTo, movement.MoveToParam{Path: path, Speed: 6}, 0, time.Time{})
return err
```

### 在 handler 里发起动作

**警告**：`ActionRunner` 和 `MissionRunner` 是纯内存状态，不随 Nest 事务回滚。框架不处理这件事，要由业务保证。

handler 先做完全部可能失败的校验和修改，最后一步才调用 `Start` / `Enqueue` / `End` 等。

如果之后还可能失败，回滚后 runner 里会残留这次的变更，例如一个已启动的 MoveTo。心跳登记和 `Move` 的状态会随回滚恢复，所以这个残留的 MoveTo 不会被 tick，一直留到它被取代或被结束。业务也可以调用 `BeatRunner.Sync()` 让心跳和 runner 重新一致：重新挂上心跳后，下一拍 `Advance` 得到 `Replaced`，动作以取消结束。

心跳那一拍里，动作 Tick 对组件（DAO、`Move`）的修改随这一拍的事务提交或回滚。拍的回调不返回错误，所以这一拍只在提交失败时回滚。那时 runner 已经按 Tick 的结论推进了，框架也不处理。

### BeatRunner 的 tick 周期

动作可以实现 `actionflow.TickIntervaler` 来决定自己所在的组多久 tick 一次：

| `TickInterval` 返回 | 效果 |
| --- | --- |
| 不实现 | 按 `BeatConfig.Period`，缺省 100ms |
| 0 | 不需要周期 tick，由别的动作或 handler 结束它；这个组不挂心跳 |
| 正数 | 取不大于它的最长档 |

组的当前动作切换时，按新动作的周期启停这个组的心跳。同一实体的多个组各自一个登记、各自投递，不合并。移动中的实体只有移动组一个登记，每拍一条消息。

一拍只 tick 这一个组。`ActionContext.Elapsed` 是本拍的 `Beat.Elapsed`，不追帧。按时间推进的动作用它。

技能以后也用同一个 runner：行为都是动作，由动作所在组的心跳 tick。AI 的决策有自己独立的心跳（`ai.NewBeatController`，见 §4C），它下发的动作仍由动作组的心跳推进。

### Remote 共享模式下的心跳

Remote 托管实体处于共享模式时（§4A），组的心跳挂不上。这时成为当前动作、又需要周期 tick 的动作以失败结束，原因带 `ErrHeartbeatRemoteShared`。

实体运行中进入共享模式时，框架会停掉心跳。动作留在 runner 里，不推进。回到独占后调用 `BeatRunner.Sync()` 重新挂上；共享期间调用它会返回错误。`Behavior` 的 `Beat().Sync()` 会同时重新挂上任务心跳。

### MapBasic：场景、位置与落库

状态的权威是业务 DAO 的字段（`movement.Fields`：场景 ID、位置、朝向）。位置和朝向声明为 nopersist、参与同步，组件不另存一份。

位置和朝向不每拍落库。落库有两个时机，都调 `Save` 写业务的持久字段，回调参数是场景、位置、朝向：

- `SaveOnLeave`：离开场景时。
- `SaveEvery`：周期性地写，用心跳 `"map.save"`。

场景、位置、朝向都没变过时不写。朝向和位置是同一份数据：只调 `SetFacing` 原地转向也算变过，`Save` 会写。朝向的修改和“变过”标记都随事务回滚。

共享模式下，带 `SaveEvery` 的 `Enter` 返回 `ErrHeartbeatRemoteShared`，什么都不改。

改位置用 `SetPos`。它先调 `Space.QueueMove`，再写字段。`QueueMove` 在事务内只记事实、走提交门，提交确认后进 AOI，回滚就丢弃。`QueueMove` 被拒时什么都不写，返回错误。

进出场景用 `Enter` / `Leave`。它们在事务提交、实体锁释放之后才调 `Space.Enter` / `Space.Leave`：

- 回滚的进出不会发生。
- 同一事务里进场景后又移动，提交后的 Enter 直接用最新位置。
- 同一事务里先进后出，互相抵消。
- 不在事务里（加载、新建的初始化阶段）时立即调用。

`Space` 是接口，业务场景可以自己实现。`InterestSpace` 把 `policy.Interest` 适配过来：

- `Player` 认出的实体按玩家进出（`Interest.Enter` / `Leave`），既看又被看。
- 其余实体只被看（`Show` / `Hide`）。
- Interest 的这些入口只登记命令，由政策阶段或 Interest 的应用线程按调用顺序应用。
- 同步 subject 的登记和玩家会话由业务在进场景之前做。

`Published()` 返回最近一次提交的快照，任意 goroutine 都能无锁读取。跟随者读目标位置用它，不取目标的锁。

心跳不持久，组件也不持久“在场景里”这个状态。实体重新加载后由业务重新 `Enter`。只从内存卸载不等于离开场景，`OnDestroy` 不调 `Leave`。

### Move：沿路径走和跟随

`MoveTo(path, speed)` 沿路径走，`Follow(target, speed, keep, stopWhenReached)` 跟随目标，两者都返回一个编号。新的移动取代进行中的，旧编号的 `Advance` 得到 `Replaced`。`Stop(token)` 停下。

`Advance(token, elapsed)` 走 `速度 × elapsed`：

- 不追帧。掉拍后，下一拍一次走完整段。
- 不足一格的位移累积在亚格位置里，按格写 `MapBasic`。
- 朝向取本拍的位移方向。
- `Terrain` 非 nil 时，每进一个新格问一次。被挡就停在最后一个可走的格（`Blocked`）。
- 返回 `Result`。`Reason` 为 0 表示还在移动。

`Follow` 每拍读目标的 `Published`。走到 `keep` 格以内就停住；`stopWhenReached` 为真时以 `Arrived` 结束，否则继续跟随。

AOI 排队满（`policy.ErrInterestQueueFull`，背压）时整拍作废，下一拍接着走，不算结束。

推进状态（亚格位置、路径进度）随事务回滚恢复：回滚的一拍不算走过，回滚的 `MoveTo` 不生效。

移动结束的原因和对应的动作结论：

| `StopReason` | 什么时候 | 动作结论 |
| --- | --- | --- |
| `Arrived` | 走完路径；`Follow` 设了 `stopWhenReached` 时到达保持距离 | 成功 |
| `Replaced` | 手里的编号已不是进行中的移动（被另一次 `MoveTo` / `Follow` 取代，或已 `Stop`） | 取消 |
| `Blocked` | 下一格被地形挡住 | 失败 |
| `LeftScene` | 自己离开了场景 | 失败 |
| `TargetLost` | 跟随目标不在内存（卸载、删档） | 失败 |
| `TargetLeft` | 跟随目标不在本场景 | 失败 |
| `Refused` | 其他写位置错误 | 失败 |

失败时动作的原因就是这个 `StopReason`。动作被取消时（包括被同组新动作取代）会停掉自己那次移动。

### 选择移动频率

`MoveToParam.Period` / `FollowParam.Period` 不给时取 `movement.DefaultMovePeriod`，即 200ms（5Hz）。MMO 和 SLG 的移动一般在 2～5Hz。

每拍走 `速度 × Elapsed`。频率只决定位置更新的粒度和每秒消息数，不改变走完一段路的时间。客户端按复制下来的位置插值。

需要更细的粒度（动作游戏、近战贴身）时，显式给 `Period: 100 * time.Millisecond`。

### 不适合逐拍移动的玩法

SLG 行军不要用逐拍移动。行军是直线或折线运动，知道起点、速度、出发时刻（加上路径）就能算出任意时刻的位置：

- 位置按需现算，谁问谁算。客户端也按同一公式插值。
- 到达用按实体的持久定时器（[§4](#4-按实体的持久定时器)），离线也准点，可以持久，不挂移动心跳。
- 只有大地图 AOI 需要服务端位置时（谁的视野看得见这支部队），才给行军加一个 1～2Hz 的心跳。每拍按公式算出位置写 `QueueMove`，不用 `MoveTo` 每拍推进。

成千上万支行军都逐拍移动的话，消息数和 AOI 计算会白白翻几倍。

需要确定性的玩法也不要用心跳移动。心跳的 `Elapsed` 是可变步长：它是本拍与上一拍之间实际经过的业务时间，会随驱动迟到、掉拍、快池排队而变。同一输入在两次运行里的中间位置不同。

MMO 和 SLG 的状态同步只要结果大致一致，这没有问题。帧同步、回放逐帧一致、客户端预测与服务端逐帧对账这类玩法（MOBA、格斗、RTS 帧同步）要走 Lockstep，见 [Sync 手册](04-sync.md)的“6. Lockstep”一节：按固定帧号推进，模拟只取决于输入序列。技能推进的确定性见 §4E，它按 tick 推进，与驱动节奏无关。

### 参考：game-demo

game-demo 的接法见 [WALKTHROUGH](../../../demo/WALKTHROUGH.md) 的“移动”“怪物”“场景时间”几节：

- 玩家的客户端只发目标（`move_target`）。handler 找一次路，最后一步 `CreateAction(MoveTo)`。之后每拍由玩家自己的心跳推进并 `QueueMove`，观察者经 Entity Sync 看到每一步。按点移动保留为瞬移。
- 怪物挂 `Behavior` 和 AI 心跳巡逻。定身 buff 经 `BindStates` 派生 `Rooted`，`state.Gate` 冻结移动组。
- 场景实体的 1Hz 心跳决定刷怪缺额，提交后交给进程侧建实体。
- 场景挂时间域，成员的行为和 AI 跟随域时间。

demo 是手写接线，没有装 `wiring/heartbeat` Mod。端到端用例用手动推进的业务时钟逐格核对。

实现契约见[实现篇](../impl/10-time.md)的“移动与动作的心跳驱动”一节。

## 4C. 行为控制

这一节讲怎么用 `actionflow.Behavior` 把动作、任务和 AI 组装在一起，以及动作之间的取代、跨组冲突、冻结和状态位。

### 用 Behavior 组装

**`actionflow.Behavior`** 是框架的 ActionList 实现，一个实体一个。它把 `ActionRunner`、`MissionRunner` 和上层观察者（通常是 `ai.Controller`）按固定顺序接好。配置了 `Beat` 时，`ActionRunner` 由 `BeatRunner` 驱动。

```go
m.behavior, _ = actionflow.NewBehavior(m, actionflow.BehaviorConfig{
	Registry: registry, GroupForKind: groups,
	Beat:     &actionflow.BeatConfig{Host: m.host}, // 不配则不挂心跳（测试 / 手动 tick）
	Observer: m.ai,                                 // *ai.Controller 实现 actionflow.Observer
	OnError:  logError,
})
// handler 里最后一步：m.behavior.CreateAction(ActMoveTo, param) / m.behavior.SetMission(MissionPatrol, plan)
```

回调的顺序：

- 动作结束先交给当前任务，再交给观察者。
- 任务结束先取消属于它的动作，再交给观察者。
- 所以一个任务在处理动作结束时自己结束了，观察者先收到任务结束，再收到这次动作结束。

动作的归属：

- 任务回调运行期间（`Start` / `Tick` / `OnActionEnd`，包括它们同步引出的回调）经 `CreateAction` / `EnqueueAction` 发起的动作，归属当前任务。任务结束时一并取消。
- AI 或 handler 发起的动作不属于任何任务。

`Clear(reason)` 清场：先结束任务，再强制结束全部动作。之后什么都不在运行。

Behavior 和 runner 一样，只在实体锁内调用，不随事务回滚。§4B 里“最后一步才调用动作接口”的约束照旧适用。

### 卸载与关闭

实体的 `OnDestroy` 里按这个顺序调用：

1. `controller.Close(reason)`：AI 卸下策略，撤销 `"ai"` 心跳。
2. `behavior.OnDestroy()`：在途动作和任务以 `actionflow.ErrOwnerDestroyed`（取消状态）各结束一次。按 ID 等结果的一方会拿到结论，动作指标的 `running` 减回。
3. 心跳宿主 `Host.OnDestroy()`。

这时不在事务里，动作的 `Cancel` 只做内存收尾。生成的 `BehaviorComponent.OnDestroy` 已经按这个顺序调用。

`Behavior.Close(reason)` 做同一件事，原因由调用方给，用于换场景重建（§4D）。之后经 Behavior 发起的动作和任务返回 `ErrBehaviorClosed`。

### 任务心跳

配置了 `Beat` 时，如果当前任务实现 `actionflow.TickIntervaler` 并返回正数，Behavior 给它登记 `"<Beat.Name>/mission"`，周期取不大于它的最长档，每拍调 `MissionRunner.Tick`。任务结束或不再需要时停。

不实现的任务不被周期 tick，由动作结束推进。

挂不上（Remote 共享模式）时，任务以失败结束。运行中被框架停掉的（进入共享模式），回到独占后由 `Beat().Sync()` 重新挂上，任务不会被结束。

### 计划步骤的时限与重试

`MissionStep.Timeout` / `Retry` 和 `MissionPlan.Period` 控制每一步的时限和重试：

```go
plan := actionflow.MissionPlan{Steps: []actionflow.MissionStep{
	{Action: ActChase, Param: chase, Timeout: 5 * time.Second, Retry: 2, OnFail: actionflow.NextMissionStep(2)},
	{Action: ActAttack, Param: attack},
	{Action: ActReturn, Param: home},
}}
```

`Timeout` 是这一步每次尝试的时限。到时任务把这一步的动作以过期（`ActionStatusExpired`）结束，按失败处理。

- 时限需要任务心跳，也就是 Behavior 配了 `Beat`。
- 检查粒度是 `MissionPlan.Period`，缺省 100ms，取档。
- `PlanMission` 只在当前步有时限时才要心跳。

定身期间不计时。这一步的动作所在的组被冻结时（`Freeze`，包括门控 `Gate` 施加的），时限暂停，解冻后按剩余时长继续，多次冻结累加。时间按 Behavior 的时钟（`fctx.Now`，挂了时间域时是域时间）。所以定身比时限长时，护送、巡逻不会直接失败。

`FreezeCancel`（打断）照旧：动作以取消结束，这一步不重试，走 `OnFail`。

自己实现 `ActionList` 的，要实现 `actionflow.FrozenTimer` 才有“定身不计时”，否则时限照常计时。

`Retry` 是失败（`Failed` / `Expired`）后原地重试的次数。每次重试重新计时，用完才走 `OnFail`。被取消的不重试（被别的动作取代、被业务结束），直接走 `OnFail`。次数按步计，进入下一步时清零。

更复杂的分支（按条件、按结果原因）用行为树，计划里不加表达式。

### AI 决策心跳与定时冻结

`ai.NewBeatController(hooks, ai.BeatConfig{Host: m.host})` 让 `Controller` 用一个独立的心跳登记 `"ai"` 来决策。它不并进动作组的心跳，因为决策周期和动作推进周期不同。

决策周期由当前策略决定：

- 策略可以实现 `TickInterval() time.Duration`，和 `actionflow.TickIntervaler` 是同一个方法。
- 不实现时按 `BeatConfig.Period`，缺省 500ms。
- 返回 0 表示不需要周期决策。
- 每拍之后按策略重新取档，所以策略可以随自身状态改周期，例如战斗中 200ms、空闲 1s。

冻结：

- 没有策略，或者调了 `Freeze()`（无定时）时，停心跳。
- `FreezeFor(d, interrupt)` 冻结 `d`。期间心跳照常跳但不决策，到期后的第一拍自动恢复并决策。`interrupt` 为真时同时经 `EndActions` 钩子结束在途动作。
- `Freeze` / `Recover` 会清掉定时。
- 冻结期间，动作和任务的结束照常送达策略。

Remote 共享模式下被框架停掉的 `"ai"`，回到独占后由业务重新设置当前策略来恢复：`c.SetStrategy(c.Strategy())`。同一个策略不算替换，只重新对齐心跳。

### AI 事件

`controller.OnEvent(ai.Event{Kind: EvAttacked, Data: attacker})` 把一个游戏事件交给当前策略（实现了 `ai.EventStrategy` 的），返回是否送达。冻结、切换中、没有策略时丢弃。动作和任务的结束不受影响。

事件词表由业务定义（`Kind uint16`），框架不定义具体事件。

`BehaviorStrategy` 把事件缓冲到下一拍。`MaxEvents` 缺省 64，超出时丢最早的。树里有两种读法：

- `EventReceived{Kind, Take}` 叶子，JSON 写作 `{"node": "event", "kind": 1}`，加 `"take": true` 表示取走。
- `BehaviorContext.HasEvent` / `TakeEvent` / `Events`。

本拍没被取走的事件在拍结束时丢弃。

要让 AI 知道状态变化，就在 `state` 的观察者里调 `OnEvent`。

### AI 分阶段

boss 多阶段用 `ai.NewStagedStrategy(map[string]Node{...}, "calm", options)`：若干命名的树，同一时刻只跑当前阶段。

切换阶段有三种方式：

- 树里的 `SetStage` 叶子，JSON 写作 `{"node": "set_stage", "stage": "enraged"}`，在本拍求值结束后切换。
- `BehaviorContext.SetStage`，同样在本拍求值结束后切换。
- 策略外调用 `strategy.SetStage(name)`，立即切换。

切换时 Reset 旧树，运行中的 `TaskflowAction` 经 `OnInterrupt` 收尾，然后由 `OnStage(from, to)` 报告。

JSON 用 `ai.ParseStages` 解析：

```json
{"schema": "roost.ai/v1", "start": "calm", "stages": {"calm": …, "enraged": …}}
```

起始阶段和每个 `set_stage` 的目标都必须存在。`ParseTree` 不接受 `set_stage`。`NewBehaviorStrategy(root, …)` 是只有一个阶段的特例。

### AI 决策轨迹

`BehaviorStrategyOptions.Trace func(path string, status Status)` 是轨迹钩子。

- 调 `Registry.TraceNodes()` 之后解析的树，每个节点都带轨迹。路径是 JSON 路径，例如 `$.stages["calm"].children[1]`。
- Go 写的树用 `ai.Traced{Path, Child}` 包。

框架不在内存里留轨迹，因为日志无上限地追加不可取。由业务按实体采样、写日志或做调试命令。

### 动作指标

`BehaviorConfig.Metrics: true` 时写三个指标，缺省关闭：

| 指标 | 标签 |
| --- | --- |
| `actionflow.actions.started_total` | `kind` |
| `actionflow.actions.ended_total` | `kind`、`status` |
| `actionflow.actions.running` | 无 |

见[可观测性](../OBSERVABILITY.md)里的动作一节。

### 启动即完成的动作

瞬时动作（传送、改朝向、已经在终点的移动）可以在 Start 里直接完成。签名是 `Action.Start(ctx) (done bool, result ActionResult, err error)`：

- `err` 非空表示没能启动，动作以失败结束。
- `done` 为真时 runner 不再 tick 它，立即以 `result` 结束，状态为空算成功。照常发 `OnEnded`、通知任务、推进本组队列，不挂心跳。

`movement` 的 `MoveTo` / `Follow` 在 Start 时按 0 时长核对一次。下面几种情况都在发起它的 handler 里直接结束：已经在终点；目标已在 `Keep` 以内且设了 `StopWhenReached`；目标已消失或不在本场景。

### 同组取代

当前动作可以实现 `Replacer`，即 `ReplaceBy(ctx, next ActionSnapshot) ReplaceDecision`，决定同组的新动作能不能取代自己：

| 答复 | 结果 |
| --- | --- |
| `ReplaceAllow`（不实现即此） | 新动作取代当前动作（当前动作以取消结束） |
| `ReplaceKeep` | 保留当前动作；新动作拿到 ID、不启动，以取消结束一次（原因 `kept current action`），`Start` 返回 nil。用于“同一个请求不必重来”，例如同目的地的移动 |
| `ReplaceReject` | 保留当前动作；`Start` 返回 `ErrReplaceRejected`（回调里延后的以失败结束）。用于“手动操作不被 AI 打断” |

强制结束不问 `Replacer`：`End` / `EndAll` / `EndAction`、冻结打断、跨组抢占。

### 跨组冲突

跨组冲突由业务给的函数 `ActionRunnerConfig.Conflict` 决定，在 Behavior 上是 `BehaviorConfig.Conflict`。缺省 nil，组之间互不影响。

动作要启动时（`Start`，或排队项成为当前动作），runner 按组号升序，对其他每个有当前动作的组调用 `Conflict(running, incoming)`：

| 返回 | 结果 |
| --- | --- |
| `NoConflict` | 两组互不影响 |
| 任一组 `BlockIncoming` | 拒绝新动作，返回 `ErrBlockedByGroup`，什么都不改 |
| 没有组 `BlockIncoming`，有组 `PreemptRunning` | 先取消这些组的当前动作（取消状态），再按同组规则启动新动作 |

被抢占组的排队项保留：

- 抢占的那一刻不推进。否则排队项会先启动，再被正在启动的抢占方挡住。
- 抢占方结束时（完成、被结束、被取代、启动失败）推进一次。排队项照常过冻结和跨组规则成为当前动作，按 ID 等它的 `TaskflowAction` / `PlanMission` 不会挂住。
- 这期间组被冻结的，由 `Recover` 推进。业务已经在这组启动了别的动作的，不动。

这和 `FreezeCancel` 是同一个口径：打断只停下正在做的事，排队的计划去留由业务决定（`ClearQueue` / `EndAction`）。

### 按 ID 结束动作

`EndAction(id, force, reason)` 结束某组的当前动作并推进该组队列，或者把排队中的动作移出队列（取消状态）。

找不到时返回 `ErrActionNotFound`。在回调里延后执行时找不到不报告，因为动作可能已经在这之前结束了。

### 冻结动作组

冻结是计数的。`Freeze(group, mode)` / `Recover(group, now)`：

- 多个来源（定身、缴械、剧情）可以同时冻结同一组。
- 每次 `Freeze` 对应一次 `Recover`，计数归零才解冻。
- 多 `Recover` 一次返回 `ErrActionGroupNotFrozen`。

冻结期间：

- `Start` 被拒，返回 `ErrActionGroupFrozen`。
- 当前动作不被 tick，队列不推进。
- `BeatRunner` 停掉这个组的心跳，解冻后重新挂上。解冻后第一拍的 `Elapsed` 从重新启动算起，暂停的时间不计入。

冻结有两种模式：

| 模式 | 当前动作 |
| --- | --- |
| `FreezePause` | 留在组里、暂停，解冻后接着跑 |
| `FreezeCancel` | 取消（取消状态、原因 `action group frozen`，`Err` 是 `ErrActionGroupFrozen`）；排队项保留，解冻后推进 |

计数立即生效，在回调里也是。`FreezeCancel` 的打断会触发回调，所以在回调里调用时打断会延后。

### 状态位：gameplay/state

**状态位**是一组各自独立的“是否生效”事实，例如定身、缴械、无敌、手动操作中、保护期。它不是状态机。启动时声明一次：

```go
catalog, _ := state.NewCatalog(
	state.Def{ID: Rooted, Name: "rooted", Sync: true},       // 客户端可见
	state.Def{ID: Protected, Name: "protected", Persist: true}, // 落库的长期标记
	state.Def{ID: Manual, Name: "manual"},                   // 缺省：不同步、不持久
)
// 实体工厂里：
m.stateDao = state.NewStateDao(id, "game", catalog) // 有 Persist 状态时登记进实体的 DaoManager
m.states = state.NewSet(m.stateDao, state.SetConfig{OnError: logError})
m.gate, _ = state.Gate(m.states, m.behavior, logError,
	state.Rule{State: Rooted, Group: GroupMove, Mode: actionflow.FreezeCancel}, // 定身打断移动
	state.Rule{State: Disarmed, Group: GroupFight, Mode: actionflow.FreezePause},
)
```

#### 写入和查询

状态有两种写入方式：

- 按来源：`Add(id, Source{Kind, ID})` / `Remove` / `RemoveSource`。有任一来源即生效。同一来源重复加不叠加，撤掉不存在的来源无效。`Source.Kind` 由业务定义，例如 Buff、动作、GM。
- 派生：`Provide(id, func() bool)`。查询时现算，不存储。拥有数据的组件在数据变化后调 `Changed(id)`。

状态位没有一次性事件，生命周期事件走实体回调或 AI 事件。也没有通用参数槽。

查询方法：`Has`、`Any`、`Satisfies(Requirement{All, None})`（“能否做某个操作”）、`Sources`、`Active`、`Synced`（同步打包读它）。

#### 回滚、同步与持久

按来源的状态存在 `StateDao` 里，handler 回滚时一起撤销。两种回滚策略都支持：

- `rollback=state` 靠 Nest 对实体 DaoManager 里的 DAO 拍快照，所以要求 `StateDao` 登记在那里。没登记时，在 `rollback=state` 的 handler 里改状态返回 `state.ErrRollbackNotCaptured`，什么都不改。
- `rollback=undo` 不依赖登记。

声明了 `Sync` 的状态，变化时标同步脏（`FieldStates`）。业务的同步打包读 `Set.Synced()`。

声明了 `Persist` 的状态进持久文档，键是状态名，所以改名等于丢弃旧数据。缺省既不同步也不持久。

持久状态只能在 Nest 事务里改，事务外返回 `ErrNotInTransaction`。不持久的状态可以在加载、新建的初始化阶段直接改。

#### 观察者

`Watch(id, fn)` / `Unwatch` 注册和撤销观察者，`NewWatcher()` 可以把多个观察者打包，一次撤销。

- 按“观察者上次看到的值”算差通知，所以总是交替的 true / false。
- 通知顺序就是注册顺序。
- 观察者里改状态立即生效，引出的通知排到本轮之后。

成功回滚后也按差通知，`Change.Rollback=true`。这时全部 DAO 已经恢复，通知在锁内发出，用来重建内存派生状态。**不能在这个通知里写 DAO、发网络消息或发奖励。**

能用门控表达的，就不要写观察者。

#### 门控 Gate

门控规则是 `{State, Group, Mode}`：

- 状态生效时，对动作组计数冻结。`FreezeCancel` 在生效那一刻取消在途动作。
- 状态失效时，撤销这次冻结。
- 装上时按当前状态对齐，`Close` 撤销它持有的全部冻结。

经门控的冻结，在成功回滚后的重建通知中立即对齐。已取消的动作不会复活。直接调用 Freeze 的业务仍要自己成对撤销。

#### 有时长的状态

状态位不内建时长：

- 有时长的控制效果走 Buff。Buff 到期移除，状态跟着变。
- 离线也要准点的长期标记（保护期）走 entitytimer（[§4](#4-按实体的持久定时器)），到期时 `Remove`。
- 短时标记由设置它的动作或 Buff 负责撤销。

#### 从 Buff 派生状态

控制效果的唯一持有者是 Buff。时长、叠层、驱散、免疫都在 `combat.BuffContainer` 里。状态不复制它，而是派生：

```go
combatComponent.BindStates(set, combatcomponent.StateBinding{State: Stunned, Tags: []combat.Tag{"stun", "freeze"}})
```

任一生效中的 buff 带其中一个标签，状态即生效。

组件在每个改 buff 集合的方法末尾和 `OnInitFinish` 里调 `Changed`，门控和 AI 跟着变。这些方法是 `ApplyBuff`、`RemoveBuff`、`SetBuffStacks`、`AdoptBuff`、`DispelBuffs`、`TickBuffs`。buff 随事务回滚、随实体加载，所以 `Has` 当场就是对的。

Buff 到期由 buff 心跳推进（`CombatComponent.AttachBeat`，见 §4E），派生状态随之失效。

技能的免疫标签判断 `StatusBridge.HasGameplayTag` 可以接到 `Set.Has` 或 `CombatComponent.HasBuffTag`。

#### 状态和动作

动作可以在 Start 里调 `Add(id, Source{Kind: 动作种类, ID: 动作 ID})`，在结束时（Tick 报告结束或 Cancel）调 `Remove`。

#### 控制等级、韧性和递减

这些由业务在 Buff 层做，框架不提供。

状态位只回答“此刻是否被定身”，门控只按它冻结动作组。“霸体免疫低等级控制”“韧性缩短控制时长”“同类控制连续施加时长递减（DR）”都是施加控制之前的规则。

业务在施加 Buff 的地方（技能效果、`ApplyBuff` 之前）按目标的等级、韧性、最近被控记录决定加不加、加多长。记录本身放在业务的 Buff 或 DAO 字段里。状态和门控照常只看最终的 Buff。

### 在生成工程里接入

```sh
roost add behavior --entity <Entity> [--ai] [--state]
```

它生成 `BehaviorComponent`，在 `OnInitFinish` 里用实体的心跳宿主构造 `Behavior`。加 `--ai` 时先构造 `ai.NewBeatController` 作为 `Observer`，`Context` 钩子给出 `ActionList`。实体还没有心跳宿主时会一并加上（同 §4A）。

下面这些业务文件只在缺失时创建。前三个在 `game/entities/<entity>/` 下：

| 文件 | 内容 |
| --- | --- |
| `behavior_actions.go` | 动作种类、组、注册表、跨组冲突、`timeDomain()`、`onBehaviorReady`、示例动作 `ExampleAction` |
| `behavior_strategy.go`（`--ai`） | 示例策略 |
| `states.go`（`--state`） | `state.NewCatalog` 声明；Set / Gate 的接线由业务写 |
| `game/handler/<entity>_behavior.go` | 发起示例动作、设定示例策略的 Nest handler |

AI 不设策略就不跳。示例策略要在 `onBehaviorReady` 或 handler 里调 `SetStrategy`。

实现契约见[实现篇](../impl/10-time.md)的“行为控制”一节。

## 4D. 场景时间域（变速）

副本 2 倍速、出牌或瞄准时慢放、技能时停，这些都是“一个场景里的时间流速”，用 `gameplay/timedomain` 实现。

全局业务时间不变速，变速只在场景级。部署级的业务时钟仍然只有偏移（`time.logic_offset`），没有倍率。

### 用生成器加时间域

生成工程里一条命令就能给场景加上时间域：

```sh
roost add timedomain --entity <Scene>
```

它做这几件事：

- 在场景的主 DAO 定义里加 `TimeAnchorBusiness`、`TimeAnchorDomain`、`TimeRate` 三个 `nopersist,sync` 字段。
- 生成 `TimeDomainComponent`。它在加载时调用 `timedomain.New` 并发布，提供 `Domain()`，里面包含下文那段 `Fields` 适配。
- 倍率范围写在 `timedomain_config.go`。这是业务文件，缺省 `[0, 4]`。

成员的行为组件在 `behavior_actions.go` 的 `timeDomain()` 里返回场景的域。生成的版本返回 `nil`，因为成员怎样找到所在场景的域由业务决定。

### 域时间怎么算

**域时间**是业务时间的分段线性映射：

```
D(B) = AnchorDomain + (B − AnchorBusiness) × Rate
```

`B` 是本条消息冻结的业务时间（见 §1A）。

- `SetRate` 以生效时刻为新锚点。新 `AnchorDomain` 是旧映射在生效时刻的值，所以域时间连续，不会跳变。
- 倍率在 `[0, 100]` 之间。0 是时停，所以域时间单调不减。
- 每个域可以在 `Config` 里收窄倍率范围。
- 从没改过倍率时是恒等映射，域时间就等于业务时间。

### 给场景挂上时间域

场景本身是实体，域挂在场景实体上。下面是手写时的完整接法：

```go
// 场景实体：三个 DAO 字段（标 sync 下发给客户端；随进程结束的副本用 nopersist,sync），适配成 timedomain.Fields。
type sceneTime struct{ dao *db.SceneDao }

func (f sceneTime) TimeDomain() timedomain.State {
	return timedomain.State{AnchorBusinessNano: f.dao.GetTimeAnchorBusiness(), AnchorDomainNano: f.dao.GetTimeAnchorDomain(), Rate: f.dao.GetTimeRate()}
}
func (f sceneTime) SetTimeDomain(s timedomain.State) {
	f.dao.SetTimeAnchorBusiness(s.AnchorBusinessNano)
	f.dao.SetTimeAnchorDomain(s.AnchorDomainNano)
	f.dao.SetTimeRate(s.Rate)
}

// 场景组件 OnInitFinish（加载 / 新建）：构造域（读出存下的参数并发布）。
scene.time, err = timedomain.New(sceneTime{dao}, timedomain.Config{MinRate: 0, MaxRate: 4})

// 场景自己的 Nest handler 里：玩家请求战斗加速。
if err := scene.time.SetRate(2); err != nil { // 越界返回 ErrRateOutOfRange，什么都不改
	return err
}

// 场景里的成员（玩家、怪物）：行为组件与 AI 都挂上场景的域。
behavior, err := actionflow.NewBehavior(member, actionflow.BehaviorConfig{
	Registry: registry, GroupForKind: groups,
	Beat: &actionflow.BeatConfig{Host: host, TimeDomain: scene.time},
})
brain, err := ai.NewBeatController(hooks, ai.BeatConfig{Host: host, TimeDomain: scene.time})
```

| API | 说明 |
| --- | --- |
| `timedomain.New(fields, config)` | 在所属实体的初始化阶段构造。读出 `Fields` 里的参数并发布。存下的倍率越界时返回 `ErrRateOutOfRange` |
| `Domain.SetRate(rate)` | **只能在所属实体（场景）的锁内调用。** 从本条消息冻结的业务时间起生效。它写 `Fields`，随事务回滚，也随同步下发。事务提交后（`nest.AfterCommit`）才发布给成员，回滚的不发布。不在事务里时立即发布 |
| `Domain.Now()` / `Rate()` / `Read()` | 任意实体、任意 goroutine 都能调。返回本条消息的域时间与倍率，第一次读取时冻结（`fctx.Frozen`）。同一条消息里读到同一个值，即使期间场景发布了新倍率 |
| `Domain.State()` | 最近一次发布（已提交）的参数 |
| `heartbeat.WithTimeDomain(d)` | 让心跳登记按域计时。调度仍按真实时间，档位不缩放，CPU 不随倍率上涨。`Beat.Now` 是域时间，`Elapsed` 是域时间的经过量，时停时为 0。`Elapsed` 的上限乘倍率（`max(1s, 档位) × 倍率`），否则 10 倍速时 100ms 档每拍都会被夹住。代价是高倍率下每拍步长变大，移动和碰撞精度下降 |

### 成员怎么读域时间

成员读的是发布出来的快照，不读场景的 DAO。成员在自己的锁里运行，不跨实体加锁。

快照在场景事务提交后才发布。所以生效时刻之后、发布之前开始的成员消息，仍按旧倍率计算。

为了让成员读到的域时间单调，域会记下已经交出去的最大域时间。读数取它和公式值中较大的一个，改倍率时新锚点也不低于它。代价是改倍率前后，成员和客户端可能相差“发布延迟 × 倍率”，通常是微秒到毫秒级，随后一致。

### 让动作和 AI 按域时间走

把域填进 `actionflow.BeatConfig.TimeDomain` 和 `ai.BeatConfig.TimeDomain`。前者覆盖 `BeatRunner`、`Behavior` 的动作组心跳和任务心跳，后者覆盖 AI 心跳。

挂上之后：

- 动作每拍的 `ActionContext.Now` / `Elapsed` 是域时间。移动（`Move.Advance(ctx.Elapsed)`）随之加速、慢放或时停。
- 在心跳之外调用 runner 时（handler 里的 `Start` / `End`），`ActionContext.Now` 也是本条消息的域时间，不管调用方有没有传时间。
- `Behavior` 没配 `Now` 时取域时间。任务上下文、计划步骤 `Timeout` 的起点和任务心跳的到期判断用的是同一把尺子。
- `ai.Controller` 没配 `Now` 钩子时取域时间。`FreezeFor` 的期限和 AI 心跳的到期判断用的是同一把尺子。

只想让某一个心跳登记按域计时，可以直接把 `heartbeat.WithTimeDomain` 放进它的 `Options`。

### 成员换场景

域在构造时给定，运行中不能换。成员进出副本时，在换场景的 handler 最后一步撤掉旧组件，再在同一个心跳宿主上按新域重建：

```go
m.brain.Close("scene change")                              // AI 卸下策略、撤销 "ai" 心跳，名字释放
m.behavior.Close(actionflow.NewActionReason("scene change")) // 任务与动作以这个原因结束，组心跳与任务心跳撤销
m.brain, _ = ai.NewBeatController(hooks, ai.BeatConfig{Host: m.host, TimeDomain: next.time})
m.behavior, _ = actionflow.NewBehavior(m, actionflow.BehaviorConfig{ /* 同上 */ Observer: m.brain,
	Beat: &actionflow.BeatConfig{Host: m.host, TimeDomain: next.time}})
```

`Close` 会立即撤销心跳登记（`heartbeat.Reg.Close`：离开驱动、释放名字），所以同名登记马上就能重建。旧登记已经排进队列的拍到达时不再执行回调。

只用 `BeatRunner` 的组件调用 `BeatRunner.Close(reason)`。

框架不提供 `SetTimeDomain`。旧域里记下的时刻，比如上一拍的 `Elapsed` 基线、计划步骤时限的起点、`FreezeFor` 的期限，拿到新域里比较没有意义。换场景本来也要结束旧场景里的动作，MoveTo 的目标点就属于旧场景。

`Close` 和构造一样不随事务回滚（见 §4B 的业务约束）。

### 技能和 Buff 接时间域

心跳驱动的 `combatcomponent.RuntimeBeatConfig.TimeDomain` 和 `BeatConfig.TimeDomain`（见 §4E）可以挂上域。挂上后技能 tick 和 buff 的到期按域时间换算：时停时 tick 不前进，2 倍速时走两倍。handler 里的 `RuntimeBeat.Start` / `CurrentTick` 同样取域时间。

不走心跳的驱动没有 `TimeDomain` 字段。域时间和倍率由驱动自己传进来，经 `StepperConfig.Now` / `Rate`、`BuffDriveConfig.Now` 和 `StepTo` 的参数。

换场景时同样靠重建：

1. `combat.CloseBuffDriver()`，然后按新域 `AttachBeat`。
2. `runtimeBeat.Close()`，然后用同一个 Runtime 按新域 `NewRuntimeBeat`。
3. 再调 `SyncBuffDriver` / `Sync`。

### 持久化和定时器

持久化的期限和 entitytimer 不接时间域。持久定时器的离线补触发只对业务时间成立。域内的定时走心跳，按域时间判定到期。存进 DAO 的业务期限，比如邮件过期、活动截止，仍然是业务时间。

`Fields` 是否持久由业务决定：

- 随进程结束的副本用 `nopersist,sync`，这是推荐做法。
- 要持久的场景用持久字段。重载后域时间按存下的锚点和倍率接着走。停服期间同样按倍率前进，时停的保持时停。

`Domain` 实例跟着场景实例走。场景卸载再重载后是一个新的 `Domain`，成员要换成新的。

### 下发给客户端

`Fields` 的三个字段标了 `sync`，随 Entity Sync 下发。客户端按同一个公式，用自己估计的服务器业务时间外推域时间。

实现细节见[实现篇](../impl/10-time.md)的“场景时间域”一节。

## 4E. 技能与 Buff：推进与驱动

技能推进和 buff 到期的**规则**与**驱动方式**是分开的。心跳只是驱动方式之一，skill 包只依赖驱动接口。

规则在与驱动无关的推进器里：技能 Runtime 用 `skill.Stepper`，buff 用 `CombatComponent.DriveBuffs`。驱动方式通过 `skill.Driver{Wake() error; Sleep()}` 接进来。推进器有工作时调 `Wake`，空闲时调 `Sleep`。驱动决定什么时候推进一步、按什么时刻推进。

### 选驱动方式

| 场合 | 做法 |
| --- | --- |
| 快池上的实体 | 用心跳驱动（`gameplay/skill/combatcomponent`）。`NewRuntimeBeat` / `AttachBeat` 把 `Wake` / `Sleep` 换成实体心跳登记的启停，每拍推进一步。业务不用写周期消息去调 `Runtime.Advance` / `TickBuffs` |
| 房间自己的定步长循环，比如 Lockstep 房间、塔防或自走棋那种 `Advance(now)` 循环 | 直接用 `skill.NewStepper` / `DriveBuffs`，每帧调 `StepToTick` / `StepBuffsToTick`。驱动可以只记“谁醒着”，循环只推进醒着的。示例见 `skill.ExampleStepper_fixedStepLoop` |
| 测试 | Driver 设为 nil，或者自己写一个记录通知的驱动，手动调 `StepTo` / `StepBuffs` |

### 用同一把 tick 尺子

技能和 buff 共用 `skill.TickClock`：

```go
var SkillClock = skill.TickClock{Length: 50 * time.Millisecond} // Origin 缺省 = Unix 纪元：tick 是绝对的，可以存进 DAO

// 心跳驱动的战斗单位：限时 buff / 业务周期工作在时挂 1Hz 心跳，清空后停。
err := combat.AttachBeat(combatcomponent.BeatConfig{Host: host, Clock: SkillClock, TimeDomain: scene.time,
	Periodic: regen.Active, OnBeat: regen.Beat}) // Periodic / OnBeat 可选：回复、周期伤害、冷却这类业务自己的周期工作
id, outcome := combat.ApplyBuff(spec, combat.CurrentTick(), source)         // handler 里：tick 取本条消息的 tick
bridge := &combatcomponent.StatusBridge{CurrentTick: func() skill.Tick { return skill.Tick(combat.CurrentTick()) }, ...}

// 心跳驱动的技能 Runtime（场景 / 房间实体上）：有在途施法或衍生物时挂心跳，空闲时停。
beat, err := combatcomponent.NewRuntimeBeat(runtime, combatcomponent.RuntimeBeatConfig{Host: host, Clock: SkillClock, TimeDomain: scene.time})
castID, err := beat.Start(program, skill.CastInput{Caster: caster, Target: target}) // handler 的最后一步
err = beat.Do(func(rt *skill.Runtime) error { return rt.Release(castID) })      // 其他改 Runtime 的输入

// 不走心跳：房间的定步长循环。member 实现 skill.Driver（Wake / Sleep 记进房间的“醒着”集合）。
stepper, err := skill.NewStepper(runtime, skill.StepperConfig{Clock: SkillClock, Now: room.FrameTime, Driver: member})
err = combat.DriveBuffs(combatcomponent.BuffDriveConfig{Clock: SkillClock, Now: room.FrameTime, Driver: buffMember})
// 每帧（buff 的一步要在事务里）：醒着的 stepper.StepToTick(frame, 1)、combat.StepBuffsToTick(frame)
```

| API | 说明 |
| --- | --- |
| `skill.TickClock{Length, Origin}` | `tick = floor((t − Origin) / Length)`，向下取整。`Length` 在 [1ms, 1s] 之间。`Origin` 零值是 Unix 纪元。存进 DAO 的 tick（buff 的 `DueTick`、Runtime checkpoint）不能再换 `Length` / `Origin`。`Ticks(d)` 把时长换成 tick 数，向上取整 |
| `skill.Driver{Wake() error; Sleep()}` | 驱动方式。通知是**电平式**的：每次推进和输入之后，按有没有工作调一次，同一状态可能连续调多次。实现必须幂等，而且不能阻塞。`Wake` 返回错误表示挂不上，工作会留着，之后 `Sync` 重试 |
| `skill.NewStepper(runtime, StepperConfig{Clock, Now, Rate, Driver, MaxCatchUp, Name})` | 与驱动无关的 Runtime 推进器。`Now` / `Rate` 是输入侧的“现在”和倍率，心跳适配层给的是本条消息冻结的 `fctx.Now` 或域时间。`MaxCatchUp` 缺省 1s |
| `Stepper.StepTo(now, rate)` / `StepToTick(tick, rate)` | 驱动的一步。忙时逐 tick 推进到目标，空闲时不推进，然后通知驱动 |
| `Stepper.Start` / `Input` / `Do` / `CatchUp` / `Sync` / `Tick` / `Stats` | 输入：先推进到输入的 tick，再执行，最后通知驱动。读冷却、弹药前先调 `CatchUp`。驱动状态被外部改掉后调 `Sync` |
| `CombatComponent.DriveBuffs(BuffDriveConfig{Clock, Now, Driver, Periodic, OnStep, OnError, Name})` | 与驱动无关的 buff 推进，构造时装一次。`BuffsPending`（有限时 buff，或 `Periodic()` 为真）和 `NextBuffDue` 回答有没有工作、下一个到期 tick 是多少。`StepBuffs(now)` / `StepBuffsToTick(tick)` 是一步：`TickBuffs`、`OnStep`、通知驱动，要在事务里调。`SyncBuffDriver` 重新通知 |
| `CombatComponent.AttachBeat(BeatConfig)` | 心跳驱动的 `DriveBuffs`。登记一个停止状态的心跳 `"combat"`，有工作时启动，周期取不大于 `Granularity`（缺省 1s）的最长档。每拍推进一步，再调 `OnBeat`（`BuffBeat` = 心跳的拍 + `BuffStep{Tick, Expired}`）。全部清空后停 |
| `CombatComponent.CurrentTick()` / `SyncBuffDriver()` | `CurrentTick` 是输入侧的 tick，心跳驱动下是 `fctx.Now` 或域时间经 Clock 换算的结果。`Periodic` 的答案变了，或者 Remote 回到独占之后，调 `SyncBuffDriver` |
| `CombatComponent.CloseBuffDriver()` / `RuntimeBeat.Close()` | 撤销驱动。心跳驱动撤销登记（`heartbeat.Reg.Close`：立即离开驱动、释放名字），其他驱动收到一次 `Sleep`。`CombatComponent.OnDestroy` 会调 `CloseBuffDriver`；组件由别的组件持有时，由持有者转调。持有 `RuntimeBeat` 的组件在自己的 `OnDestroy` 里调 `Close`。换场景（换时间域）时撤掉旧的，在同一宿主上按同名重建，再调 `SyncBuffDriver` / `Sync` |
| `NewRuntimeBeat(runtime, RuntimeBeatConfig)` | 心跳驱动的 `Stepper`。`RuntimeBeat` 嵌入了 `*skill.Stepper`，上面的方法都能直接调。它登记一个停止状态的心跳 `"skill"`，周期缺省取不大于 tick 长度的最长档（50ms tick → 50ms）。`Runtime.Pending()` 为真时启动，空闲时停。有在途施法、排程任务、衍生物或待重试的停止时，`Pending()` 为真 |

### 事务

心跳驱动下，buff 心跳的启停随事务。施加限时 buff 的 handler 回滚了，心跳就不会启动。

每一拍都在实体锁和事务内运行。过期、属性投影、派生状态通知随这一拍一起提交或回滚。拍里推进出的错误交给 `OnError`，不会让本拍回滚。

不随事务的驱动（定步长循环）在回滚后会多醒一步。下一步发现没有工作，它会自己睡下。

技能 Runtime 不在回滚范围内，见[技能篇](08-skill.md)的“事务与战斗边界”一节。所以要把 `Start` / `Input` 放在 handler 的最后一步。如果之后还是回滚了，Runtime 里的施法还在，心跳却没挂上。这时调 `RuntimeBeat.Sync` 补上，或者等下一次输入，因为通知是电平式的。

### 加载

`OnInitFinish` 按加载出的 buff 通知驱动，心跳驱动下会启动心跳。

停服期间已经到期的 buff，在驱动的第一步才清掉。原因是 `OnInitFinish` 不在事务里，不能在那里改 DAO。第一步之前读到的 `ActiveBuffs` 仍然包含这些记录。

恢复出的 Runtime 如果还有工作，构造推进器（`NewStepper` / `NewRuntimeBeat`）之后调一次 `Sync`。

### 精度

心跳驱动下，buff 最多晚一个心跳周期（缺省 1 秒）再加上 tick 取整才过期。短控制多的游戏可以调小 `Granularity`。

定步长循环每帧推进一步时，精度是一帧。

需要离线也准点、结果要落档的长时 buff，用 entitytimer（见 §4）。

### 确定性

Runtime 忙时逐 tick 推进，Host 每个 tick 恰好推进一次，所以一步覆盖几个 tick 都不改变结果。空闲点由 Runtime 决定，之后的输入一次跳到输入的 tick。因此，同一输入序列只要落在同样的 tick 上，在任何驱动节奏下、换任何驱动方式，结果都逐 tick 相同。

例外是落后超过追帧上限 `MaxCatchUp`。心跳驱动下它缺省是 `max(1s, 周期)`，再乘 max(倍率, 1)。超出的部分会一次跳过，`Stats().Jumps` 计数，并打一条限频 Warn。这一段不满足逐 tick 确定性。

规则和回放的关系见[实现篇](../impl/10-time.md)的“技能与 Buff 的推进与驱动”一节。

### Remote 共享模式

和所有心跳一样，Remote 共享模式下不允许挂心跳。错误 `ErrHeartbeatRemoteShared` 经 `OnError` 或输入的返回值报告。回到独占后调 `SyncBuffDriver` / `Sync`。

### 推进原语

`TickBuffs(now)` 和 `Runtime.Advance(tick)` 仍然是推进一步的原语。驱动一律经推进器（`StepBuffs*` / `Stepper`），不要直接调原语。否则空闲点、追帧上限和驱动通知都会失效。

## 5. 运维

排查时要把业务时间推进失败和机器系统时钟漂移分开看。日志和故障记录用系统时间。

glsvet 的时钟检查只给静态提示，识别不了经过任意封装的错误时钟。

开发测试时同时注入两个时钟，验证推进业务时钟不会让基础设施超时。

## 限制

### 时钟与时区

- glsvet 的时钟检查识别不了经过任意封装的错误时钟；Nest 消息里的业务时间统一从 `fctx.Now()` 取。
- 手写或旧工程的 `main.go` 没导入 `time/tzdata` 时，运行镜像缺 zoneinfo 会让启动检查拒绝启动；加上这个导入。
- 时区名大小写写错（如 `asia/shanghai`）在 macOS 开发机上能加载、在 Linux 镜像里加载不了；照 IANA 原样写。

### Scheduler 与持久定时器

- 宿主只持久化到毫秒时，Scheduler 的纳秒期限恢复后可能改变同期限顺序；入队前把期限对齐到宿主的精度。
- Scheduler 不提供独立事务；持久化钩子 panic 后剩下的变化不再回调，宿主要回滚事务并重建 Scheduler。
- 实体离线或停服期间到期的 entitytimer 节点只在下次加载后触发一次，离线期间不会准点执行；需要离线也准点的动作要另做全局扫描。
- `roost add timer` 不支持 Remote 托管实体（`remote=managed`）和 `noPersist` 实体，命令会拒绝并说明原因。
- 单个 entitytimer Driver 每秒最多投递 `BatchLimit / BatchInterval` 条（缺省 12,800 条），持续超过时积压只增不减；按峰值调预算或拆成多个 Driver，并对 `entitytimer.overdue_ms` 告警。
- entitytimer 的投递预算按 Driver 计、缺省值不是测出的容量；大量同时到期会分批延迟，要更低延迟需调配置并结合 Nest 容量验证。

### 心跳

- 心跳只有 50ms～60s 的 10 个固定档位，不支持任意周期；要别的间隔用 `heartbeat.PeriodAtMost` 取不大于它的最长档位。
- 心跳缺省的 `batch` 投递让同一快池上普通业务消息的 p99 高一些；更在意这个时把 `heartbeat.delivery` 设为 `dispatch`。
- 心跳登记用 `strict` 持久级别时每一拍都持实体锁等落盘；快池高频心跳不要用。
- 组件漏调 `Host.OnDestroy` 时，驱动要等登记到期才清理，最多晚一个最长档位的周期。
- Remote 托管实体的每一拍都要经过一次 Remote 写准入，比普通实体贵；选低档位。
- heartbeat Mod 装上后即使空转也每 10ms 走一格，并让停机预算多 3s；只在需要的服务里装。
- 同一实体的多个动作组各自一个心跳登记、不合并投递：移动之外再有一个需要周期 tick 的组（例如技能），每拍就是两条消息。

### Remote 共享模式

- Remote 共享模式下心跳不能挂载，已挂的会在下一拍被停掉，回到独占后要业务自己重新 `Start`；共享期间的周期逻辑由业务服务按周期发 Nest 消息驱动。
- 实体运行中进入 Remote 共享模式后，动作组、任务、AI 心跳和 `"map.save"` 都被停掉，回到独占也不自动恢复：动作和任务用 `Behavior.Beat().Sync()`，AI 用 `c.SetStrategy(c.Strategy())`，周期落库只能 `Leave` 再 `Enter`（已在场景里时 `Enter` 返回 `ErrAlreadyInScene`）。
- `"ai"` 心跳挂不上时只经 `OnError` 报告，`SetStrategy` 不返回这个错误，AI 就此不再周期决策：回到独占后重新 `SetStrategy(c.Strategy())`。
- 共享模式期间启动需要周期 tick 的动作会以失败结束，带 `SaveEvery` 的 `Enter` 返回 `ErrHeartbeatRemoteShared`。
- 技能和 buff 的心跳驱动在共享模式下会报 `ErrHeartbeatRemoteShared`；回到独占后调 `SyncBuffDriver` / `Sync`。

### 移动

- `Published()` 在提交后、实体锁释放之后才更新，同一拍事务里观察到的事件（例如动作结束）早于它；要读这一拍提交后的位置，等该实体的下一条消息。
- `Enter` / `Leave` 在提交后才登记到 Interest：pipelined handler 里同实体的下一条消息可能先到，这期间 `QueueMove` 返回 `ErrInterestUnknown`，移动以 `Refused` 结束；登记失败经 `MapConfig.OnSpaceError` 报告（缺省 Warn），场景字段已提交。
- “在场景里”和“正在移动”都不持久：实体重新加载后，业务要按自己的 DAO 状态重新 `Enter`、重新发起移动。
- 跟随只看本进程：`LocateIn` 找不到目标（另一进程的 Remote 实体、已卸载）就是 `TargetLost`；读到的是目标最近一次提交的快照，最多落后一拍。
- 缺省 5Hz 下观察者每 200ms 才看到一次新位置，跟随读到的目标位置最多落后 200ms；近战贴身、动作游戏在动作参数里给 `Period: 100 * time.Millisecond`。
- 地形按 0.5 格的步长采样、每进一个新格问一次 `Terrain`，斜穿两个被挡格的夹缝可能漏判。
- 一拍的位移不设上限，只受 `Elapsed` 的上限 `max(1s, 档位)` 约束：速度极大时，一拍的采样数随距离增长。
- `movement.MemFields` 只适合测试、示例和不持久的 NPC：它只在 `rollback=undo` 下恢复，也不标同步脏；需要同步的实体用 DAO 字段实现 `Fields`。

### 动作、任务与 AI

- `ActionRunner`、`MissionRunner`、`Behavior` 和直接调用的冻结计数都不随 Nest 事务回滚：把动作调用放在 handler 最后一步，直接调用的 `Freeze` 回滚后要业务自己撤销。
- 任务正在执行自己的回调时结束的动作（例如任务 `Start` 里发起的动作启动即失败），观察者会先于任务收到；步骤超时结束的动作也是这样，因为超时发生在任务自己的 Tick 里。
- 任务回调同步引出的其他回调里发起的动作（例如观察者收到 `OnEnded` 后又发起的动作）也记在当前任务名下，任务结束时一并被取消。
- 步骤时限最多晚一个 `MissionPlan.Period` 才生效；没配 `Beat` 的 Behavior 不检查时限。
- AI 事件只送到下一拍，冻结、切换中、没有策略时直接丢弃，超过 `MaxEvents` 丢最早的且不报告：要可靠送达的事实放进 DAO 或 state，事件只用来唤起决策。
- 打开 `TraceNodes` 后每个节点每拍多一次接口调用，打开 `Metrics` 后每个动作开始、结束各写一次注册表：按实体采样，不要全服常开。
- `FreezeCancel` 只打断当前动作，排队项保留，解冻后接着推进；要连排队一起丢弃，另调 `ClearQueue` / `EndAction`。
- 被抢占组的排队项在抢占方结束时推进，照常过跨组冲突；如果新的抢占方同样挡住它，排队项会逐个以失败结束。要“等这一类动作全部结束再走”，在抢占时自己 `ClearQueue`，或在结束回调里重新排队。
- `Behavior.OnDestroy` 不在事务里，动作的 `Cancel` 和观察者这时改的持久字段不落库；漏调时在途动作没有结论，`actionflow.actions.running` 不减。
- 直接经 `Runner()` 发起的动作不受 Close 后的拒绝约束，只是挂不上心跳，以 `ErrBeatRunnerClosed` 失败结束。

### 状态位

- 状态的成功回滚通知只用来重建内存状态：门控冻结会立即对齐，但已打断的动作不复活，其他外部副作用不会自动补偿。
- 派生状态的观察者和同步脏位只在 `Changed`（或其他改动、`Refresh`）时更新：数据拥有者漏调时，门控和客户端看到的是旧值。
- 持久状态改名等于丢弃旧数据：加载时不认识的名字被跳过、不报警，下一次整文档写回时消失。
- `BindStates` 的状态要等 buff 驱动移除到期 buff 才失效：用 `AttachBeat` 心跳驱动时最多晚一个周期（`combatcomponent.BeatConfig.Granularity` 取档，缺省 1 秒），没装驱动时只在业务自己调 `TickBuffs` 时失效。
- 生成器的 `--state` 只生成 Catalog 声明，`Set` / `Gate` 与 `StateDao` 的接线由业务写。

### 场景时间域

- 场景改倍率前后，成员和客户端的域时间会相差“发布延迟 × 倍率”（微秒到毫秒级），随后自动一致。
- 高倍率下心跳每拍的域时间步长变大，移动和碰撞精度会下降；需要精度的场景用 `Config` 收窄倍率范围。
- 持久化的期限和 entitytimer 不跟时间域变速；场景内要随倍率变化的定时改用心跳。
- 时间域在构造时给定、运行中不能换，场景重载后也是新的 `Domain`；成员换场景或场景重载后，要撤掉行为、AI、技能和 buff 驱动再按新域重建。
- 各组件的 `Close` 和构造都不随事务回滚；换场景的重建放在 handler 的最后一步。

### 技能与 Buff

- 技能 Runtime 不随事务回滚，handler 在 `Start` / `Input` 之后回滚时施法还在、心跳没挂上；调 `RuntimeBeat.Sync` 补上。
- 心跳驱动下 buff 最多晚一个心跳周期（缺省 1 秒）加 tick 取整才过期；短控制多就调小 `Granularity`，离线也要准点的长时 buff 用 entitytimer。
- 停服期间到期的 buff 要到驱动第一步才清掉，之前读到的 `ActiveBuffs` 仍含这些记录；需要准确列表时等第一步之后再读。
- 存进 DAO 的 tick 依赖 `TickClock` 的 `Length` 和 `Origin`，改了以后存下的 tick 全部错位；持久化 tick 之后不要再改这两个值。
- 推进落后超过 `MaxCatchUp` 时剩余部分一次跳过，这一段不满足逐 tick 确定性；关注 `Stats().Jumps` 和对应的 Warn 日志。
