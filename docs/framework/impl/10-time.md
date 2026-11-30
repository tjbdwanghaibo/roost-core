# 时间与定时器：实现与维护

测试时你可能想让活动时间快进，但不希望数据库连接也立刻超时。所以框架把业务时间和系统时间分开：业务时钟管玩法里的“现在”，系统时钟管超时和期限。

这一篇写给要改时间、定时器和心跳代码的人。第一次接入先读[设计与使用](../guide/10-time.md)。准备改代码时，先看契约和流程，再展开源码目录。测试清单用来找已有用例，不用从头读完。各部分的使用限制汇总在最后的“限制”一节。

## 1. 实现边界

| 包 | 职责 | 装配 |
| --- | --- | --- |
| `infra/base/clock` | 业务时钟与业务日历 | |
| `infra/base/fctx` | 执行上下文里冻结的业务时间（§2E） | |
| `infra/base/timer` | 定时调度器 `Scheduler` | |
| `framework/nest/entitytimer` | 按实体的持久定时器驱动（§2A） | `wiring/entitytimer`；生成器见 [Codegen 实现](12-codegen.md)的“roost add timer”一节 |
| `gameplay/heartbeat` | 按实体的心跳（§2B） | `wiring/heartbeat` |
| `gameplay/timedomain` | 场景时间域（§2F） | |

## 1A. 业务日历

1. 配置只读一次。`framework/app/config_schema.go` 的 `timeConfig` 声明两个键：

   | 键 | 缺省 | 说明 |
   | --- | --- | --- |
   | `time.business_timezone` | `UTC` | 业务时区，IANA 名 |
   | `time.business_day_start` | `00:00` | 每日重置时刻，业务时区的墙上时间 `HH:MM` |

   两个键都带 `example`，生成器把它们写进每个服务的配置（`renderBusinessTimeConfig`）。两个键都带 `shared`，要求跨服务一致。

   `timeConfig.ValidateConfig` 经 `clock.LoadTimezone` / `clock.ParseDayStart` 解析并填 `calendar`。非法名、`Local`、空名、不是两位 `HH:MM` 的值，各自点名出错的键报错。`App.run` 读出日历后用 `clock.SetCalendar` 设成进程级日历，并写进 `starting server` 日志。`NewRegistry` 用同一份配置构造 `clock.NewBusinessIn(offset, calendar)`。强制点只有这一处，没有运行期修改入口。
2. 日历挂在业务时钟上。`clock.CalendarOf(b)` 读时钟自带的日历（`NewBusinessIn`、`Process()`）。时钟没有自带日历时（`NewBusiness`、测试替换的 `BusinessFunc`、nil），取进程级日历。`app.BusinessCalendar(r)` 等于 `CalendarOf(BusinessClock(r))`，所以注入了别的时钟的测试和 Registry 的日历不会分叉成两个来源。
3. 业务日的算法在 `calendar.go` 的 `bounds`。先取 `t` 在业务时区的当地日期 `d`，起点由 `StartOfDate` 算出，即 `time.Date(d, 重置时刻, loc)`。`t` 早于起点就退一天，`t` 不早于下一天的起点就进一天。

   起点对日期单调：夏令时最多挪一两个小时，一天不短于 22 小时。所以两个循环各最多走一步就收敛。不变量是：`DayStart(t) ≤ t < NextDayStart(t)`，起点属于同一业务日，下一个起点属于日历上的下一天。重置时刻落在夏令时跳过的那一小时里时，`time.Date` 取哪一侧不保证，但不变量照样成立。

   **不要**改成“减去重置时刻再取日期”或“起点 + 24h”，夏令时那天会错一小时。`TestDaylightSavingDaysAreShortAndLong` 和整年不变量的用例会抓住这种改动。
4. 时区数据库。`time.LoadLocation` 先找 `ZONEINFO`，再找系统目录，最后才用内嵌的 `time/tzdata`。只把 `ZONEINFO` 设成空目录，模拟不了“没有 zoneinfo”。生成的 `main.go`（`renderMain`）导入 `time/tzdata`。

   对应的回归测试在 macOS 上用 `sandbox-exec` 拒绝读取系统 zoneinfo 和 `GOROOT/lib/time`。它先用一个不内嵌 tzdata 的对照程序确认环境确实看不到 zoneinfo；看得到就 Skip，例如自带 zoneinfo 的 Linux 主机。

### 测试

| 测试 | 覆盖 |
| --- | --- |
| `infra/base/clock/calendar_test.go` | 缺省 UTC；东八区 05:00 重置的跨日、跨月、跨年；负偏移；纽约 23h / 25h 的日子；重置落在跳过或重复的一小时；八种日历一整年每 17 分钟的不变量；解析拒绝；时钟带日历 |
| `framework/app/business_clock_contract_test.go` | `TestBusinessTimezoneIsDeclaredCheckedAndCarriedByTheBusinessClock`、`TestRunSetsTheProcessCalendarAndLogsIt` |
| `codegen/internal/roost/business_time_test.go` | 生成的配置写明两个键；生成的 main 在看不到 zoneinfo 时能加载 Asia/Shanghai |
| `codegen/internal/roost/config_contract_test.go` | `TestDoctorChecksCrossModConfigRulesThroughTheProcess`：编译出的 game-demo 进程拒绝拼错的时区，在看不到 zoneinfo 的环境里接受 Asia/Shanghai |
| `cmd/glsvet/clockhints_test.go` | `TestClockHintsFlagMachineTimeZoneReads` |

## 2. 必须保持的契约

1. 业务时间与系统期限分开注入、分开使用。
2. 运行中的业务时间不倒退。恢复时受高水位约束。
3. 宿主的持久精度决定入队时怎么对齐，不隐式改变 `Scheduler` 的纳秒契约。

下面几条是 `infra/base/timer` 里 `Scheduler` 的内部契约。

### 节点状态

4. `byID` 持有全部活节点，每个节点带显式状态：

   | 状态 | 含义 | 在 `byID` 里 |
   | --- | --- | --- |
   | `stateHeap` | 在堆中等待到期，位于堆的 `index` 位置 | 是 |
   | `stateFiring` | 已出堆，出堆通知或回调正在执行（含外层重入帧） | 是 |
   | `stateQueued` | 等最外层 Tick 收尾入堆。来源：Tick 内新建、Tick 内对堆中节点改期、触发中节点显式改期 | 是 |
   | `stateDetached` | 已取消、已结束、回调 panic 后丢弃，或克隆出来的值 | 否 |

   不变量：`byID[id]==n` 当且仅当状态是前三种；`stateHeap` 当且仅当节点在堆的 `index` 位置。Tick 外只有 `stateHeap`，`queued` 为空。

   `NewTimer*`、`ChangeTimer`、`RemoveTimer` 和回调返回值都在调用当下改节点：当时取 now，复制 payload，不按 ID 推迟闭包。回调返回后，只有仍是 `stateFiring` 的节点才按返回值处理。所以显式改期优先于返回值。取消（detach）之后再改期找不到节点，节点不会复活。

### 收尾与钩子通知

5. 只有最外层 Tick 收尾（`settle`）。顺序是：先清 `running`，取走 `queued`，把仍是 `stateQueued` 的节点全部入堆，再按入队顺序对仍在堆里的 typed 节点各发一次 upsert。
   - 钩子 panic 时状态已经落定，没有残留可重放（`TestOnChangePanicDuringSettlementDoesNotReplay`）。
   - 回调 panic 时，`fire` 的 defer 丢弃仍在 `stateFiring` 的节点，保留已经发生的显式改期。
   - Tick 内取消一个从未通知过钩子的新节点时，先补一次 upsert 再删除。宿主（World）据此推进持久 seed，ID 不复用。
   - 对不在 `byID` 的 ID 操作返回 false，Tick 内外一致。
6. 节点离开堆时按钩子视图标志发变化（`emitLeave`，取消和到期出堆共用）：`announced` 为假时先补一次 upsert，宿主据此推进持久 seed，ID 不复用；`persisted` 为真时再发删除。出堆通知里被取消或改期的节点，回调不执行。

   这样做的原因是“先落定再回调”。收尾已经把等待节点全部入堆、但还没轮到它们的 upsert 时，钩子可以重入 Tick 或取消。这时堆里会有从未通知的节点（Tick 内新建），也会有钩子不持有的节点（触发中显式改期、出堆时已删除）。不要把“在堆里”当成“钩子持有”。

### 读视图

7. 读视图和操作用同一个活节点集合。`Lookup(id)` 和 `LiveNodes()` 读 `byID`，包括堆中、触发中、等收尾入堆的节点，返回副本。`LiveNodes` 按触发顺序 `(End, Priority, ID)` 排序：`firesBefore` 复用 `timerHeap.Less`，顺序只定义一次，堆的比较路径不变。

   读视图只读，不改状态、标志和 `queued`，所以不影响第 4 条的不变量和第 8 条组合表里的行为。由此：
   - Tick 内新建的节点立即可读，改期的立即是新期限，取消或已结束的立即读不到。
   - `Lookup` 为 true，当且仅当此刻 `ChangeTimer` / `RemoveTimer` 会成功。
   - 正在触发的节点在出堆通知、回调和其中重入的 Tick 期间可读。期限是原定期限（不晚于本次 Tick 时刻），显式改期后是新期限，回调按返回值续期之前不变。

   `Nodes()` 是另一回事：它是只含堆中 typed 节点、不排序的持久化视图。Tick 内它看不到等待收尾的节点，不能用来回答“回调刚写的在不在”。

### 修改这套状态时怎么核对

8. 用两张组合表核对行为：

   | 测试 | 覆盖的调用位置 |
   | --- | --- |
   | `TestOperationsOnEveryNodeStateDuringTick` | 操作 × 节点状态 × 返回值 × 两种调用位置：回调里直接调用、回调里重入 Tick |
   | `TestHookOperationsOnEveryNodeStateItCanSee` | 持久化钩子：出堆通知中、收尾已入堆未通知的新建 / 改期 / 自改期节点、补发首次 upsert 时，分别做改期、取消、重入 Tick、不操作 |

   两张表都断言钩子不会收到它不持有的节点的删除，每个分配过的 ID 都经过 upsert。两张表还在每次操作前后用 `checkLiveView` 核对读视图和返回值一致：回调位置操作前读得到，当且仅当改期 / 取消返回 true；钩子位置的目标都在 `byID`，都读得到；操作后立即读到新期限，或者读不到。

## 2A. 按实体的持久定时器驱动

`framework/nest/entitytimer` 有两个类型：

| 类型 | 数量 | 持有者 |
| --- | --- | --- |
| `Driver` | 一种实体定时器一个 | 生成组件的包级变量 |
| `Host` | 每个实体实例一个 | 组件 |

除 `OnDestroy` 外，`Host` 的方法都只在实体锁内调用。

### 1. 期限只存在 DAO 里

`Host` 每次最外层调用都经 `Store` 现建一个 `timer.Scheduler`。`Store` 是生成组件对 DAO 节点 map 和种子的适配。钩子 `persist` 把变化写回 DAO，并按 upsert 推进种子。`Host` 不持有任何事务会改的状态。

Tick 回调里通过同一组件的 `NewTimer` / `ChangeTimer` / `RemoveTimer` 操作时，复用这次 Tick 的调度器（`Host.active`）。`active` 只在 `Tick` 调用栈内非空，返回或 panic 都会清掉。这些操作按 `timer.Scheduler` 的 Tick 内规则生效：取消的同轮到期节点不再触发，改期的不按旧期限触发，新建的等收尾入堆。

不能从中间的 DAO 状态另建一个调度器。那份堆和外层不同步：外层会照旧触发已取消的节点，外层最后的报告还会覆盖内层登记的新期限。回归用例是 `TestHostCallbackOperationsShareTheCurrentTick`。

`Timer` / `Timers` 在 Tick 调用栈内（`active` 非空）读这份调度视图（`Lookup` / `LiveNodes`，见 §2 第 7 条），其余时候读 DAO。原因是回调里新建、改期的节点要到最外层收尾才 upsert 回 DAO。如果回调里读 DAO，会看不到自己刚写的，“没有就建一个”会在一次 Tick 内重复登记。回归是同一用例的子测试 `callback reads its own writes`。

正在触发的节点在出堆时已经从 DAO 删除，但在自己的回调里可读：期限是原定期限，显式改期后是新期限。规则是“可读当且仅当可改期 / 取消”，这样周期回调不会因为查不到自己又登记一个。

`Host` 的 `loadedAt` 和 `seq` 都不是事务状态。`loadedAt` 在发布前写一次。`seq` 在实体锁内递增，不随回滚退回，只用来给报告排序。

### 2. 索引只在提交后变

每次最外层调用末尾，`settle` 把调度器剩下的最早期限报告给驱动。存量里有非法节点时报告“现在”，让事务内的 Tick 清理它们。`active` 非空的内层调用不报告，也不推进 `seq`。

在事务里，报告经 `nest.AfterCommit` 发出。不在事务里（加载）时立即报告。回滚、提交被拒、结果未知（abandon）都不执行提交后回调，所以索引保持事务前的值，和回滚后的 DAO 一致。强制点：`host.go` 的 `settle`。

### 3. 同一实例的报告按序号排定

`AfterCommit` 在锁释放后执行，两个相继事务的回调可能乱序到达。驱动只接受序号更大的报告（`driver.go` 的 `report`）。

实例关闭（`OnDestroy`：卸载、删档、撤销新建）后，驱动永久丢弃它的报告，晚到的提交回调不会把它放回索引（`close`）。

### 4. 有界到期投递

`DeliverDue` 一轮的规则：

| 项 | 规则 |
| --- | --- |
| 检查预算 | 一轮最多检查 `BatchLimit` 个条目，缺省 128。失效条目也占预算 |
| 预占 | 每次只预占即将尝试投递的那一个。未尝试的条目保持原期限和代际，不标记在途 |
| 投递后 | 条目转为“待报告”，唤醒时刻换成 `Redeliver`（缺省 10s）之后。Tick handler 提交时的报告把它换回新的最早期限 |
| 没收到报告 | 到时重投。重投是幂等的：Tick 只触发此刻已到期的节点 |
| 准入失败 | 队列满、引擎停止中这类失败是引擎层面的，换下一个实体也不会成功。当前条目 1s 后重试，立即结束本轮，整个驱动按系统单调时间退让 1s |
| 轮间间隔 | 用完一轮预算后至少等 `BatchInterval`（缺省 10ms），不因停顿补批 |
| 等待时长 | `nextWait` 同时考虑业务期限和系统冷却，更早报告带来的唤醒也不绕过冷却 |
| 并发调用 | 用 `delivering` 状态只让一个调用推进，其余返回 0，不在业务 worker 上等锁外的投递完成 |

投递在锁外进行，回来后按 `gen` 判断期间有没有新报告。投递走 `nest.Client.Dispatch`：正式准入、单目标、没有参数。Tick 按 handler 执行时冻结的业务时间触发（§2E）。驱动更新时只持一把短锁，不做 I/O，可以在 Nest 业务池上调用。

### 5. 到期时核对实例

到期条目的实例已 `IsRemoved`，或查到同 ID 的另一个实例时，丢弃条目，不投递。驱动不唤醒不在内存的实体。`IsRemoved` 由 Destroy 在锁内先置位，`OnDestroy` 在解锁后调用。

查不到任何实例时照常投递。这种情况是实例刚构建、还没发布（加载中），Nest 冷加载会等这次加载完成。

### 6. 离线语义

加载（`OnInitFinish(isCreate=false)`）时记下 `loadedAt`。触发时 `Fire.Overdue` 等于“原定期限不晚于 `loadedAt`”。

`Scheduler` 对期限早已过去的节点只触发一次，并按返回值从 now 续期。所以“错过多少个周期都只触发一次”不需要额外代码。框架不计算错过的次数，也不循环补触发。

期限按毫秒：`Driver.Now`、`Host.Tick` 和 `Host.TickAt` 都截到毫秒，和节点的持久精度一致。

### 7. 时钟

驱动的缺省时钟是 `fctx.Now`（§2E）：
- 在 Nest 消息里（Tick、handler 里增删改定时器、加载时的 `OnInitFinish`），它是这次执行冻结的业务时间，同一条消息里的期限都从同一时刻算。
- 驱动循环不在消息里，直接读进程业务时钟。

`wiring/entitytimer` 不调用 `SetClock`。进程业务时钟由 App 启动时按 `time.logic_offset` 设定。

测试用 `SetClock` 换成可控时钟，之后驱动和 `Host` 一律读它；也可以不启动循环，直接调 `DeliverDue`。`Host.Tick()` 用驱动时钟，`TickAt(now)` 给测试和手写的 handler 用。

### 测试

| 文件 | 覆盖 |
| --- | --- |
| `framework/nest/entitytimer/driver_test.go` | 只投到期的；待报告不重投；静默后重投；旧报告丢弃；关闭后不投；核对实例；准入失败重试；同一时刻按 ID 排序；循环被更早的期限叫醒；`-race` 下加载、卸载、期限变化和投递并发 |
| `framework/nest/entitytimer/host_test.go` | 在线触发一次；周期续期；离线错过十个周期后加载只触发一次且参数正确；重建不复用 ID；多个定时器取最早期限；登记错误在初始化时报出；回调内登记下一阶段；取消或改期同轮到期的另一阶段；显式改期自己；回调读到自己的写入；panic 清理；回滚后重试 |
| `framework/nest/entitytimer/nest_test.go` | 真实 Nest 引擎：回滚不改索引；提交后才改；投递的 Tick 在锁内执行并清掉待报告 |
| `codegen/internal/roost/add_timer_test.go` | `TestEntityTimerGeneratedProjectEndToEnd`：生成工程端到端 |

到期预算的微基准和生成工程验证见 [EntityTimer 验证](../../performance/benchmarks/entitytimer-budget/README.md)。

## 2B. 实体心跳

`gameplay/heartbeat` 有三个类型：

| 类型 | 数量 | 说明 |
| --- | --- | --- |
| `Driver` | 一个 Nest 引擎一个 | 业务包级变量，`wiring/heartbeat` 装配 |
| `Host` | 每个实体实例一个 | |
| `Reg` | 一个登记一个 | |

源码按职责分文件：

| 文件 | 内容 |
| --- | --- |
| `host.go` | 登记与执行（`runBeat`） |
| `driver.go` | 调度与生命周期 |
| `tier.go` | 环 |
| `delivery.go` | 投递层与投递身份 |
| `observe.go` | 计数、指标与限频 Warn |

依赖边界：只 import `framework/nest`、`framework/entity` 和 infra。根包门禁（`dependency_boundary_test.go`）把它归入 nest 块。

### 1. 调度结构

调度结构在 `tier.go`。按档分环，`Resolution` 是 10ms。周期只能是 10 个固定档位 `Periods` 之一，`tierOf` 拒绝其他周期（`ErrUnsupportedPeriod`）。

每档一个环，环长等于该档的格数。登记只进一格：`cellOf = hash % 6000 % 本档格数`，其中 `hash = misc.Hash64(实体 ID)`，各档按同一相位对齐。格是切片，登记记下自己的下标，所以撤销和换档都是 O(1)。环只在 `Driver.mu` 下读写。结构选型的原型与压测见 [HB-STRUCTURES-20261021](../../performance/HB-STRUCTURES-20261021.md)。

### 2. 一个驱动 goroutine

驱动循环是 `driver.go` 的 `loop`。10ms 一次 ticker，每收到一次通知只 `step` 一格。停顿后顺延，不追格，不补拍，避免把错过的时间格集中投给 Nest。每 100 次通知 `flush` 一次，正常约 1s，停顿时顺延。ticker 里待消费的通知仍可立即处理，但不会根据停顿时长构造补帧循环。

所以业务的累计效果按 `Beat.Elapsed`（仍受上限约束）或自己算的实际时间差计算，不要用回调次数推算经过的时间。

`step` 在 `mu` 下取出本格到期的登记，出锁后逐个核对，再交给投递层。核对不阻塞，不持锁：

| 核对结果 | 处理 |
| --- | --- |
| 实例已 `IsRemoved`（终态） | 丢弃，并用 `Host.OnDestroy` 撤销整个宿主。组件漏调时由这里补上。环与驱动不再持有实例，计 `dropped{removed}`，之后不再到期 |
| 实例已 `OnDestroy`、登记已 `Close`、查到同 ID 的另一个实例、查不到实例（未发布） | 只丢这一拍。后两种可能是暂时的：重载时新实例可能在旧实例离开前就构造并启动登记，撤销会让新实例的心跳永远丢失 |
| Remote 托管实例的所有权状态不在 `mayOwn` 允许的范围内 | 丢弃。`mayOwn` 允许 `LocalOwned`、`Unknown`、`Recovering`，以及共享模式的 `Sharing` / `Shared`（见第 9 条） |
| 上一拍在途 | 跳拍 |

### 3. 投递层

投递层只换一处。`deliverer.deliverBatch(ctx, []*beatTicket, rejected)` 一次交出一格的一批。投递方式由 `Config.Delivery` 或 `SetDelivery` 决定，对应 `wiring/heartbeat` 的配置项 `heartbeat.delivery`。它在 Init 时交给驱动，第一次 `Start` 之后不能再改。

| `heartbeat.delivery` | 常量 | 投递层 | 行为 |
| --- | --- | --- | --- |
| `batch`（缺省） | `DeliveryBatch`，即 `DefaultDelivery` | `batchDeliverer` | 每 `beatBatchSize`（64）拍一个 Nest 批量作业。要求客户端实现 `nest.TryBatchDispatcher`，否则 `Bind` / `SetDelivery` 报错，不静默退回，缺省下也一样 |
| `dispatch` | `DeliveryDispatch` | `dispatchDeliverer` | 每拍一条 `nest.Client.Dispatch` |

空值就是 `DefaultDelivery`：`ParseDelivery("")` 和 `wiring/heartbeat` 的声明缺省都取它，`TestDeliveryIsChosenOnceBeforeStart` 和 `TestModReadsTheDeliveryOnce` 钉住这一点。

批量方式下的细节：
- 每拍仍在实体自己的 Guard 作用域和事务里执行。
- 同 ID 有已准入、未完成的消息时，Nest 当场把这一拍转成单目标作业，排在那条消息后面。它在同一格内执行，不跳拍。
- Remote 托管实体的拍逐个用单目标 `Dispatch`，因为它的写批次要在 I/O 池准备。
- 每个目标开始前调用 `fctx.Context.Refreeze`，`Beat.Now`（§2E）和时间域的域时间（§2F）按拍各冻结一次，和单目标方式相同。
- 批量作业准入之后才发现不能执行的拍，经 `Driver.handBack` 进交回队列（只存凭据）。驱动在下一格开头用 `drainReturned` 逐个 `refused`：只结算凭据自己那一代（第 4A 条）。结算成功时，实例不在内存计 `dropped{not_loaded}`，其余按跳拍计（`skip`）。这一代已结算或正在执行时计 `dropped{duplicate}`，什么都不改。

消息参数是这次投递的凭据 `beatTicket`（`delivery.go`）：登记加代际，构造后不变。`nestParams()` 切凭据自己的数组，每拍一次 32 字节分配。

### 4. 至多一拍在途

投递槽 `Reg.delivery` 不空闲就算在途（第 4A 条）。驱动在槽空闲时分配新一代并置为已投出；心跳 handler 认领后，返回时把槽放回空闲（`defer`，panic 也一样）。到期时仍在途就跳拍，`skipped` 计数交给下一拍的 `Beat.Skipped`。

准入失败（`ErrQueueFull` 或其他错误，包括批量作业里冲突转单目标被拒）时结算这一代、计跳拍，不在本格重试。冲突转成的单目标作业仍算在途，执行完才结算。驱动停止时，批里还没投的拍不再投并结算（`deliverBatch` 看 `ctx`）；`Stop` 返回后不再 `Dispatch`。没有水位让路，也没有每格上限。

### 4A. 投递身份

投递身份在 `delivery.go` 里。下面四件事分开表达：
- 登记状态（`active` / `ring` / `closed`）：该不该跳。
- 投递代际：哪一次投递在途。
- 重试次数（`stalls`）：只决定下一次重投的阈值。
- 正在执行：在途的这一代是否已被执行侧认领。

投递槽是一个原子字：

| 槽的值 | 含义 |
| --- | --- |
| `0` | 空闲 |
| `gen<<1` | 第 gen 代已投出 |
| `gen<<1\|1` | 第 gen 代正在执行 |

只有这几种转换：

| 转换 | 谁做 | 说明 |
| --- | --- | --- |
| `issue`：空闲 → 已投出(g) | 驱动 | 代际每个登记从 1 递增。只有驱动能离开空闲，所以直接写 |
| `claim`：已投出(g) → 执行中(g) | 执行侧 | CAS |
| `finish`：执行中(g) → 空闲 | 执行侧 | CAS |
| `settle`：已投出(g) → 空闲 | 准入被拒、交回 | CAS。交回原因不论，包括组内 Fence 交回的 `ErrNestFenced`，都按 `rejected` 计跳拍 |

归属规则：投出之后，第 g 代归先到的结算者，每代最多结算一次。认领或结算失败的消息是同一代的另一份：槽里已经不是已投出(g)，说明这一代已执行、被拒或交回，下一代可能已投出；或者这一代正在执行。这种消息计 `dropped{duplicate}`，不执行回调，不改槽。

凭据 `beatTicket` 随消息参数交给 Nest，不复用。晚到的旧消息仍持有旧凭据，读到的是旧代际。重投用同一代际的新凭据。

为什么要有代际：如果只用一个在途布尔值，超时重投的旧消息晚到时会被当成下一拍执行，多跑一次回调，还会清掉下一拍的在途标记。批量方式下，晚到的旧交回同样会清掉下一拍的在途，让驱动在下一拍还在队列里时再投一拍。

### 5. 卡住兜底

在途的拍按系统单调时间超过 `StallAfter`（缺省 10s）时，在该登记下一次到期检查时视为丢失，按同一代际重投，计 `stalled`。超时不依赖时间格数量，也不受业务时钟偏移影响。

同一登记连续卡住时阈值翻倍，最多翻 3 次（80s）；分配新一代时复位。翻倍的原因是：拍没丢、只是排得久时，重投会多压一份消息，重投和积压会互相放大。

丢失只来自 Nest 在执行 handler 之前放弃了消息：Remote 写准入被拒，或准入后实体被卸载且重载失败。重投后同一代的几份消息最多一份执行回调（第 4A 条：先认领的执行，其余按 `duplicate` 丢弃）。

### 6. 事务内启停

启停走 `host.go` 的 `change`。`Reg` 的 `active` / `tier` 是业务视角，只在实体锁内读写。变化时序号加一：
- 在事务里，登记 `DeferRollback`（恢复业务视角）和 `AfterCommit`（让驱动生效）。
- 不在事务里，立即生效。

`Driver.apply` 只接受更大的序号，因为 `AfterCommit` 在锁释放后执行，pipelined 下可能晚于后一个事务。实例 `OnDestroy` 或登记 `Close` 之后，`apply` 忽略变化。启动生效时先写 `startedAt` 再加 `startGen`，回调据此判断 `First`。

### 6A. 撤销一个登记

`Reg.Close` 在实体锁内调用，立即生效，不随事务回滚。它和 `Register` 一样是生命周期操作。

`Close` 做这些事：置 `closed`（原子量，驱动、提交后回调和执行侧都读它）；在 `Driver.mu` 下把登记移出环，并从 `Host.regs` 删掉，名字随即可以再 `Register`；业务视角的 `active` 清零。

之后 `Start` / `SetPeriod` 返回 `ErrRegClosed`，`Stop` 什么都不做。同一事务里更早的启停在 `apply` 里因 `closed` 被忽略，所以 `Close` 之后，提交后才到达的 `Start` 不会把登记放回环上。已经取到 `due` 里、或已投出排在队列里的拍，驱动核对和 `runBeat` 都会看 `closed`，按 `stale` 丢弃，回调不执行。

“每个登记最多一拍在途”是按 `*Reg` 算的。同名重建后，旧登记的在途拍和新登记的第一拍可以同时在队列里；旧的到达即丢弃，同一实体的回调仍由实体锁串行。

上层的撤销入口：`BeatRunner.Close`、`Behavior.Close`、`ai.Controller.Close`（§2D 第 16 条）。

### 7. 心跳 handler

心跳 handler 是 `runBeat`。包级注册三个 handler：`heartbeat.beat.memory`、`heartbeat.beat.async`、`heartbeat.beat.strict`，回滚策略都是 undo，持久级别由登记选。`WithDurability` 选其他级别（包括 pipelined）时，`Register` 返回 `ErrUnsupportedDurability`。pipelined 只给 saga 原生步骤用。

handler 依次做这些核对：
1. 认领这一代（第 4A 条），失败计 `duplicate`。
2. 核对实例：`es[0]` 必须是登记所属的实例且未 `OnDestroy`，登记未 `Close`。卸载重载窗口里旧实例的拍、换场景重建后旧登记的拍，都按 `stale` 丢弃。
3. 核对业务视角的启停，例如锁序上更早提交的 Stop。
4. Remote 实例必须是 `LocalOwned`。

通过后计算 `Beat`：
- `Now` 读一次驱动时钟。缺省是 `fctx.Now`，即这一拍消息冻结的业务时间（§2E）。挂了时间域时改读 `Domain.Read()`，域时间和倍率同一次冻结（§2F）。
- `Elapsed` 从上次执行起算。首拍从 `startedAt` 起算；挂域时 `startedAt` 也是域时间（`Reg.startClock`）。结果夹到 `[0, max(DefaultMaxElapsed, 档位)]`；挂域时上限再乘这一拍的倍率，时停时为 0。

回调侧的 `lastRun` / `lastStartGen` 随本拍事务回滚恢复（`DeferRollback`），回滚的一拍不算执行过。

### 8. Remote 托管实体

发给 Remote 托管 ID 的消息，由 Nest 自动走 I/O 阶段的 Remote 写准入（`prepareRemoteWriteBatch`）：非拥有方被拒，`Unknown` 转 `LocalOwned`。旧拥有方转移时，先排空已准入的写，实例转 `Draining`，再改权威，所以旧拥有方的最后一拍先于新拥有方的第一拍。驱动侧的 `mayOwn` 和 handler 侧的 `LocalOwned` 核对让非拥有方不投，也避免非拥有期间被拒的拍卡住新拥有方。

### 9. Remote 共享模式

Remote 共享模式下不允许挂载心跳。共享是运行期的所有权状态：`remoteentity.Manager.EnterRemoteSharedMode` / `LeaveRemoteSharedMode` 按实体 ID 切换。实例加载时是 `Unknown`，共享权威下第一次写准入经 `newWriteLease` 的 marked 分支转成 `Shared`。`entity.RemotePolicy` 只有 None / Managed / Mirror，没有种类级的“共享”声明，所以登记时只能看到当时的状态。

强制点有三处：
1. `Host.Register` 和 `Reg.Start` 在实例处于 `Sharing` / `Shared` 时，返回包裹 `ErrHeartbeatRemoteShared` 的错误（`host.go` 的 `sharedErr`）。
2. 驱动的 `mayOwn` 对 `Sharing` / `Shared` 照常投一拍。这只是为了进到实体锁内：业务视角的 `Active` 只在锁内改，不由驱动 goroutine 改。
3. `runBeat` 在 `Active` 核对之后、`LocalOwned` 核对之前遇到共享模式，就 `change(false)` 停掉登记，计 `stoppedShared`，不执行回调。停止随本拍事务的 AfterCommit 生效；提交失败则下一拍再停。驱动 `flush` 时汇总增量，按 `WarnInterval` 限频打 Warn（`emitSharedWarn`），带上间隔内停掉的个数、样本实体和登记名。

每个登记在共享模式下最多多投这一拍（共享模式的写准入，取一次分布式锁），停掉后移出环，不再投。

检测放在心跳自己读实例所有权状态的两处：驱动到期时（原子读），handler 执行时（实体锁内）。读的是 `IThreadSafeRemoteEntity.RemoteOwnershipState`，只依赖 `framework/entity` 的接口。原因是 Remote 没有所有权状态切换的回调（`entity.RemoteEntityBase.TransitionRemoteOwnership` 只做 CAS），心跳也不应依赖 `framework/remoteentity` 的内部实现。

保证：共享模式下任何一拍都不执行回调，因为 handler 在锁内核对。每个在共享期间到期、已启动的登记都会被停掉。

### 10. 计数与日志

计数与日志在 `observe.go`。驱动内部用按实体 ID 分片的原子计数，回调侧由全部 worker 并发写。`flush` 每秒把增量写进 metrics 注册表。跳拍和卡住汇总进 `warnState`，按 `WarnInterval`（缺省 10s）打一条 Warn，带一个样本实体和原因。

### 11. 不改 Nest

心跳不改 Nest，只用 `Client.Dispatch`、`HandlerMeta`、`CurrentRollbackTx` / `AfterCommit` / `DeferRollback`，也不改 entitytimer。

### 测试

```sh
GOWORK=off go test -race -count=1 ./gameplay/heartbeat ./wiring/heartbeat
```

`driver_test.go`、`nest_test.go`、`remote_test.go` 的用例用 `forEachDelivery` 在 `dispatch` 和 `batch` 两种投递方式下各跑一遍。下面这些只在 `batch` 下跑：`TestConflictingBeatRunsRightAfterTheAdmittedMessage`、`TestConflictingBeatIsSkippedOnlyWhenAdmissionRefuses`、`TestBeatOfAnUnloadedInstanceIsDroppedWithoutColdLoad`、`TestAStaleHandBackDoesNotSettleAnotherBeat`。

| 文件 | 覆盖 |
| --- | --- |
| `gameplay/heartbeat/driver_test.go` | 档位规则与相位打散；在途跳拍、准入满、限频 Warn；卡住重投翻倍且只执行一次；投递身份（`TestAStaleRedeliveryDoesNotConsumeTheNextBeat`、`TestAStaleRedeliveryAfterARestartDoesNotTakeTheFirstBeat`、`TestAStaleHandBackDoesNotSettleAnotherBeat`、`TestQueuedBeatsOfAClosedRegistrationDoNotTouchItsSuccessor`）；换档；多个登记不合并、按登记选 handler；投递前与执行时的实例核对；Stop 顺序；并发启停、推进、执行；投递方式开关 `TestDeliveryIsChosenOnceBeforeStart` |
| `gameplay/heartbeat/nest_test.go` | 真实 Nest：回调在实体锁和事务内，与同实体的业务消息串行；慢池实体在慢池执行；事务回滚作废启停；回调报错时回滚回调侧记录；卸载重载令牌；5 万实体冒烟，`-race` 下 2000 实体；两种方式下每拍各冻结一次业务时间与域时间（`TestEveryBeatFreezesItsOwnBusinessTime`） |
| `gameplay/heartbeat/remote_test.go` | 两个引擎加模拟的 Remote 写准入：所有权迁移时旧拥有方离开 `LocalOwned` 后零执行，新拥有方成为拥有方前零执行；共享模式下登记被拒；运行期进入共享（拥有方切换、第二个写者首拍准入）后心跳被停掉且回调零执行；多个登记全部停掉且 Warn 限频；共享期间 `Start` 被拒；回到独占后不自动恢复，重新 `Start` 后照常跳 |
| `wiring/heartbeat/heartbeat_test.go` | 依赖 Nest、业务时钟、登记驱动、启停；`TestModReadsTheDeliveryOnce` |

## 2C. 移动与动作的心跳驱动

`gameplay/actionflow` 的 `BeatRunner` 和 `gameplay/movement`（`MapBasic`、`Move`、`MoveTo` / `Follow` 动作）都建在 §2B 的心跳上。它们只用心跳的公共 API：`Host.Register`、`Reg.Start` / `Stop` / `SetPeriod` / `Active` / `Period`，不改投递层。

两条设计规则贯穿这一节：

- 移动由动作驱动，`Move` 自己是被动的。
- 所有控制实体行为的逻辑都经过 `ActionRunner`。

依赖边界由根包的 `dependency_boundary_test.go` 检查。`actionflow` 只多 import 了 `gameplay/heartbeat`，两者同属 nest 块。`movement` 建在三块之上，import nest、entity、`sync/entitysync/policy`、actionflow 和 heartbeat，不归入任何一块。

### 契约

1. 只在实体锁内调用，只做内存计算与入队。

   方法都在 Nest handler、心跳回调或加载 / 新建的初始化阶段调用，`Published` 除外。心跳回调里只做内存计算与入队：写 DAO 字段、`QueueMove`、记提交后工作。回调里不阻塞、不做 I/O，也不 `Dispatch` / `Request`。

2. 每个动作组一个心跳登记（`actionflow/heartbeat.go`）。

   `BeatRunner` 包住业务的 `OnTransition`。组第一次有动作时登记 `"<Name>/<组号>"`，初始是停止状态，之后一直保留。当前动作进入时，按 `intervalOf` 求周期，然后 `SetPeriod` + `Start`；离开时 `Stop`。`intervalOf` 的规则：动作没实现 `TickIntervaler` 时取 `BeatConfig.Period`；返回 0 不挂心跳；返回正数时取不大于它的最长档。

   启停走心跳的事务语义：提交后生效，回滚作废。

   一拍的回调只做 `runner.Tick(本组)`。回调先核对本组是否仍有需要周期 tick 的当前动作，因为锁序上更早提交的切换可能已经让这一组空闲。

   `BeatRunner` 还包住 `PopulateContext`（旧的 `Context` 钩子也经过它），补上 `Owner`（宿主实体）和 `Elapsed`。`Elapsed` 只在本组的一拍 tick 期间非零。

   关键代码：`transition`、`beat`、`populate`。

3. 挂不上心跳的动作以失败结束。

   `Start` 返回错误时（Remote 共享模式下是 `ErrHeartbeatRemoteShared`），经 `OnError` 报告，并调用 `runner.End(组, force, 原因)`。这一步发生在切换回调里，按 ActionRunner 的规则延后到回调返回后执行。动作的 `Cancel` 照常调用，移动动作会停掉自己的移动。

   运行中被框架停掉（下一拍在实体锁内 `Stop`）之后，组件不会感知：动作留在 runner 里，不再推进。`Sync` 会重新 `Start` 那些需要周期 tick 却没在跳的组；仍挂不上时返回错误。

   关键代码：`transition`、`Sync`。

4. runner 不随事务回滚。

   runner 的变更立即生效，没有回滚登记。这是交给业务的约束，框架不处理：handler 先做完可能失败的校验与修改，最后一步才调用动作接口。

   拍的回调永远返回 nil，runner 的错误经 `OnError` 报告。所以一拍的事务只会在提交失败时回滚，那时 runner 已经按 Tick 的结论推进了。动作在 Tick 里对组件做的修改会随这一拍回滚，靠的是 DAO 的逆操作和 `Move` 的 `guard`。

   `Action.Tick` 没有错误返回，拍回调也不返回错误，能触发回滚的只有提交失败，而它发生在 runner 推进之后。要让两者一致，只能把 runner 的推进挪到提交之后，框架没有这样做。actionflow 的包说明和 [设计与使用](../guide/10-time.md) 里移动与动作的心跳驱动一节也写了这条约束。

5. `Move` 是被动的（`move.go`）。

   `MoveTo` / `Follow` 只设定 `moveState` 并发一个新编号。`nextToken` 只增，不随回滚恢复。

   `Advance(token, elapsed)` 是唯一的推进入口：

   - 编号不是进行中的移动：返回 `Replaced`，什么都不改。
   - 否则先 `guard`，核对场景，再按 `速度 × elapsed` 沿路径或朝跟随目标推进。结论非 0 时清掉移动状态。

   `Move` 不持有心跳，也没有回调。关键代码：`Advance`。

6. 位置的权威是 DAO（`map_basic.go` 的 `Fields`）。

   组件不另存位置。`SetPos` 先 `Space.QueueMove`，成功后才写字段、登记回滚。`QueueMove` 由 `policy.Interest` 绑定到当前 `SyncMutation` 的提交条件上：提交确认后应用，回滚则丢弃。所以“回滚的移动不生效”由 Interest 的提交门保证，组件只负责“被拒时什么都不写”。

   关键代码：`SetPos`。

7. 进出场景发生在提交之后（`addOp` / `stagedCommit` / `afterCommit`）。

   一个事务里的进出场景和要发布的快照，攒进一条按**事务 ID** 识别的记录。第一次改动时登记 `nest.AfterCommit`。提交后，在实体锁外按顺序调用 `Space.Enter` / `Leave`，再发布快照。

   之后的事务各有自己的记录，提交后回调只读自己那一条。在锁外读组件的其他状态会和下一个事务竞争。

   其他规则：

   - 同一事务里先进后出，两者抵消。
   - 进场景后又 `SetPos` 时不入队，因为 AOI 还不认识这个实体。这时直接改记录里 Enter 的位置。
   - 回滚时记录作废，`mapState` 由 `guard` 登记的 `DeferRollback` 恢复。
   - 不在事务里时立即执行。
   - 带 `SaveEvery` 的 `Enter` 先 `Start` `"map.save"`，挂不上就原样返回错误。

   关键代码：`addOp`、`SetPos` 的 `entering` 分支、`guard`、`Enter`。

8. 快照按序号发布（`publish`）。

   快照带序号，CAS 只接受更大的序号。`OnDestroy` 用最大序号封住，之后不再发布。回滚的改动从不发布。

   发布发生在提交后、实体锁释放之后，所以晚于同一拍事务里的事件。测试要等发布完成时，可以给同一实体再发一条消息：同实体的消息要等前一个作业整个结束，包括提交后回调。

9. 一次 `Advance` 只按 elapsed 走一次。

   位置变化只在结束时写一次（`commitStep`）。一拍走了三格，也只入队一次。

   亚格位置 `x, y` 累积零头，`cell` 记上一次写进 `MapBasic` 的格。`MapBasic` 的位置被别处改过（比如瞬移）时，从新位置接着走。

   AOI 排队满时，整拍作废、回到 `beatStart`，返回“还在移动”。其他 `SetPos` 错误以 `Refused` 结束。

10. 跟随读的是提交后的快照（`follow` + `LocateIn`）。

    `Locator` 在跟随者的锁内调用。它只经实体管理器的只读查找拿到目标的 `MapBasic`，读原子快照，不取目标的锁。

    - 查不到目标，或快照的 `Present` 为假：`TargetLost`。
    - 目标在另一个场景：`TargetLeft`。

11. 移动动作（`action.go`）。

    | 方法 | 行为 |
    | --- | --- |
    | `TickInterval` | 取参数 `Period`，缺省 `DefaultMovePeriod`（200ms） |
    | `Start` | 要求 `ctx.Owner` 实现 `MoveOwner`；设定移动，记下编号 |
    | `Tick` | 调 `Advance(编号, ctx.Elapsed)`：结论 0 继续，`Arrived` 成功，`Replaced` 取消，其余失败 |
    | `Cancel` | `Stop(编号)` |

12. 朝向和位置一样，是 `MapBasic` 的数据。

    `SetFacing` 与 `SetPos` 用同一套机制：

    1. 值没变，直接返回。
    2. `guard`：本事务第一次改 `mapState` 时登记 `DeferRollback`。
    3. 标 `dirty`。
    4. 写 `Fields.SetFacing`。DAO 生成的 setter 和 `MemFields` 都会登记逆操作，回滚时恢复朝向值。
    5. `stage`，提交后发布。

    所以只改了朝向时，`Save` 也会调用 `MapConfig.Save`，包括 `SaveOnLeave` 和 `"map.save"` 的周期落库。回滚的转向既不留下新值，也不留下“变过”的标记。

    朝向不进 AOI 队列。同步与持久的规则和位置相同：DAO 字段是 nopersist、sync，持久副本由保存回调写，例如 game-demo 的 `saved_facing`。

    关键代码：`SetFacing`、`guard`、`MemFields.SetFacing`。

13. 带高度的地面（`move.go` 的 `Surface` / `advanceOn`）。

    `MoveConfig.Surface` 是一个函数，每拍开始时调用一次，返回这一拍用的 `Surface`：

    - `Cell` 把位置归到地面节点。
    - `Step(上一节点, 新节点)` 判定能否进入，并给出速度千分比。

    函数返回 nil 时走原来的 `advance`，行为逐位不变。

    有地面时：

    - 按 0.5 格的步长采样。`Terrain` 照旧每进一格问一次。
    - 每进一个新节点问一次 `Step`。不放行就以 `Blocked` 停在上一个采样点。
    - 站立的节点本身没有定义（地图外、块没装入）时，一步不走，以 `Blocked` 结束，不做猜测。
    - 速度千分比折算成路程预算。游泳时，同样的预算走得更近。

    `Surface` 只读内存、不阻塞，和 `Terrain` 一样在实体锁内调用。每拍按视图当前的块判定，地形改动后的下一步就按新地形走。`gameplay/terrain` 的 `Walker` 实现了它，坡度、台阶、下落、游泳的规则和寻路用的是同一套。

### 测试

```sh
GOWORK=off go test -race -count=1 ./gameplay/movement ./gameplay/actionflow

# 只跑 Remote 共享模式切换
GOWORK=off go test -race -count=1 -run '^TestRemote' ./gameplay/movement

# 真实依赖：先 source 隔离环境的 env.sh，运行期间持有 remote-acceptance.lock
GOWORK=off go test -race -tags=integration -run '^TestRealRemote' -count=1 ./gameplay/movement
```

真实依赖的用例也随 `dataengine-env.sh test` 整套运行。隔离环境的用法见 [wiring/scripts/integration/README.md](../../../wiring/scripts/integration/README.md)。

| 文件 | 覆盖 |
| --- | --- |
| `movement/move_test.go` | 直接调 `Advance`：按速度与 Elapsed 推进到达；跳拍时一次覆盖、亚格累积；取代；被阻挡；跟随、目标销毁、目标离开；进出场景与落库；背压与拒绝 |
| `movement/nest_test.go` | 真实 Nest + 同步 Manager + Interest + 启动的心跳驱动：位置经 `QueueMove` 进 AOI，回滚的移动不生效；进出场景随事务；只改朝向也落库，回滚的朝向修改不落库、不发布（`TestFacingIsSavedAndRolledBackLikeThePosition`）；回滚的 `Move.MoveTo` 不生效；runner 由组的心跳 tick，空闲时停；`MoveTo` 动作由 runner 心跳驱动，移动中只有一个登记，被新的移动取代；目标卸载后 Follow 收尾 |
| `movement/shared_test.go` | Remote 共享模式：进场景被拒；已启动的移动以失败结束并停掉移动；被停掉后 `Sync` 在共享期报错；回到独占后重新挂上 |
| `movement/shared_test.go`（真实 `remoteentity.Manager`） | 端到端三个场景：独占 → 共享 → 独占两轮、共享模式下的所有权迁移、卸载重载。实体带移动组、工作组、任务、AI、周期落库 5 个登记。断言每个登记的停掉计数 +1（`Stats.StoppedShared` 与 `heartbeat.stopped_total`）、共享期间零推进、通知顺序、不自动恢复；业务调 `Beat().Sync()`、重新设置策略或 `Leave` + `Enter` 后接着跳；迁移时没有双推进；卸载窗口里排队的拍不执行 |
| `movement/shared_integration_test.go` | 用正式装配 `remoteentity.Assemble`，在真实 Redis + Mongo + NATS 下跑同一组场景。每个场景在 `dispatch` 和 `batch` 两种心跳投递方式下各跑一遍，核对 Remote 实体的拍全部是单目标 `Dispatch`，不进批量作业 |
| `movement/exclusive_outage_integration_test.go` 的 `TestRealRemoteExclusiveTransferDuringAMongoFault` | `-tags integration`，需要隔离环境的 toxiproxy。独占模式直接转移时注入真实 Mongo 故障，见下文 |
| `movement/smoke_test.go` | 3000 个实体随机 `MoveTo`，观察者经同步帧收到每个实体的终点位置；`-race` 下 300 个 |
| `actionflow/heartbeat_test.go` | 每组按当前动作的周期挂心跳；一拍只 tick 本组，并带 Elapsed |

`TestRealRemoteExclusiveTransferDuringAMongoFault` 让旧 owner 经用例自建的 toxiproxy 代理连 Mongo 主节点，在三个时刻断开：

| 断开时刻 | 结果 | 旧 owner 的实例 |
| --- | --- | --- |
| 转移前 | 读权威对齐就失败，确定未改 | 照常推进 |
| CAS 发出那一刻 | 未生效，结果未知 | 冻结在 Recovering、不推进；恢复后读到权威仍是自己，解冻 |
| CAS 生效、回程超时 | 权威已是新 owner，新 owner 立刻能写 | 冻结；恢复后被 fence |

三种情况都断言：新 owner 拥有之后，旧 owner 的实例零推进。如果把“结果未知”当成“未改”处理，这个用例会失败。独占模式不用 Redis，所以只注入 Mongo 故障。

## 2D. 行为控制：Behavior、取代、冲突、冻结与状态

这一节全部建在 §2C 的 `ActionRunner` / `BeatRunner` 上。方法只在实体锁内调用，只做内存计算与入队。runner 和 Behavior 都不随事务回滚，§2C 第 4 条的约束同样适用。

### 动作的启动、取代与结束

1. Start 可以当场完成（`runtime.go` 的 `Action.Start`，`action_runner.go` 的 `start`）。

   `Action.Start` 返回 `(done, result, err)`：

   - `err` 非空：走原来的失败路径，依次是 Cancel、离开切换、失败的 OnEnded。
   - `done` 为真：不调 Cancel，直接 `finish(unit, false, 结果, startNext=true)`。这和 Tick 报告结束走的是同一条收尾，结果状态为空时记为成功。

   动作当场完成时，`BeatRunner` 在进入切换时照常 Start 心跳，离开时 Stop。事务里的两次变化按序号生效，净效果是没挂上。

   `movement` 的动作在 `Start` 末尾调用 `Move.Advance(token, 0)`。为此，`walkPath` 对与当前位置重合的途经点不消耗距离，0 时长也能越过。

   关键代码：`start` 的 `done` 分支、`moveAction.Start`、`walkPath` 的循环条件。

2. 取代、否决与跨组冲突（`applyStart`）。

   判定顺序是固定的：

   1. 冻结。
   2. `crossGroup`：按组号升序问其他组的 `Conflict`。任何一组返回 `BlockIncoming` 就立即拒绝，什么都不改。
   3. 本组当前动作的 `Replacer`。Keep：新动作以取消结束，返回 nil。Reject：拒绝。
   4. `preempt`：取消被抢占组的当前动作（`startNext=false`）。被抢占组记下 `preemptedBy = 抢占方 ID`，抢占方记下 `preempted`。
   5. 取代本组的当前动作。
   6. `start`。

   抢占方离开当前位时，`resumePreempted` 清掉仍记着它的组的记号。离开指 `finish` 的任何调用方，或 `start` 的失败路径。如果那个组空闲、未冻结、队列非空，就 `scheduleAdvance`。这次推进排在延后队列末尾，在本次结束引出的命令之后，照常要过冻结和 `crossGroup`。冻结中的组由 `Recover` 推进；业务已经启动了别的动作的组不动。

   被拒绝的新动作：

   - 最外层调用：返回错误，不发 OnEnded。调用方没拿到 ID，这和冻结时一致。
   - 延后执行的调用（ID 已经交出）：发一次失败状态的 OnEnded。

   排队项成为当前动作时（`applyAdvance`）同样要过 `crossGroup`。被挡时以失败结束，经 OnError 报告，然后接着试下一个。这时同组是空闲的，不问 `Replacer`。

   `ReplaceBy` 和 `Conflict` 发生 panic 时，分别按 Allow 和 NoConflict 处理，并报告 panic。

   关键代码：`applyStart`、`crossGroup`、`preempt`、`resumePreempted`、`replaceDecision`。

3. 按 ID 结束（`applyEndAction`）。

   先在各组的当前动作里找，找到就 `finish` 并推进队列。再找排队项，找到就用 `discardQueued` 只丢这一个，状态为取消。

   找不到时：最外层调用返回 `ErrActionNotFound`；延后命令返回 nil，因为动作可能在这之前已经结束。

### 冻结

4. 冻结是计数的（`actionGroupState.freezes`）。

   | 操作 | 行为 |
   | --- | --- |
   | `Freeze` | 计数立即加一。0→1 时调 `OnFreeze(group, true)` |
   | `Freeze(group, FreezeCancel)` | 计数同样立即加一，再提交一条 `opInterrupt`。在回调里调用时按 submit 规则延后。执行时组仍冻结且有当前动作，才 `finish(cancel, startNext=false)`，原因是 `action group frozen` / `ErrActionGroupFrozen` |
   | `Recover` | 是命令（`opRecover`）。计数为 0 时返回 `ErrActionGroupNotFrozen`，计数不会变负。减到 0 时调 `OnFreeze(group, false)`，组空闲就推进队列 |

   所有判断冻结的地方都读 `freezes > 0`：Start 预检、Enqueue、Tick、`finish` 的推进、advance。

   `BeatRunner.freeze` 包住 `OnFreeze`。冻结时 `Stop` 组的心跳。解冻时，当前动作需要周期 tick 就 `startGroup`；挂不上的处理和 `transition` 相同，以失败结束。`transition` 的进入分支和 `Sync` 都跳过冻结的组。

   关键代码：`Freeze`、`opRecover`、`opInterrupt`、`BeatRunner.freeze`。

### Behavior

5. Behavior 的接线（`behavior.go`）。

   `ActionRunnerHooks` 只用三个：

   | 钩子 | 接到哪里 |
   | --- | --- |
   | `PopulateContext` | 填 Owner、ActionList（Behavior 自己）、CurrentMission |
   | `OnEnded` | 先 `MissionRunner.OnActionEnd`，再 `Observer.OnActionEnd` |
   | `OnError` | 报告错误 |

   `MissionRunnerHooks` 的接线：

   | 钩子 | 接到哪里 |
   | --- | --- |
   | `ClearActions` | `ActionRunner.ClearMission(id, cancel=true)` |
   | `OnEnded` | `Observer.OnMissionEnd` |
   | `Context` | 给任务同一个 ActionList |

   动作归属哪个任务由 `missionTag` 决定。`MissionRunner.Deferring()` 为真时取当前任务 ID，否则取 0。`Deferring()` 为真表示任务 runner 正在执行，也就是在任务回调或它同步引出的回调里。

   `Clear` 先 `EndCurMission`，再 `EndAll(force)`。

   `Beat` 非空时用 `NewBeatRunner`。宿主必须属于同一实体，`NewBehavior` 会检查。

   `ai.Controller` 有编译期断言，保证它实现 `actionflow.Observer`。

   关键代码：`actionEnded`、`missionTag`、`Clear`。

### 状态位

6. 状态位的存储与回滚（`gameplay/state`）。

   `StateDao.sources` 是 `map[ID][]Source`。切片按 (Kind, ID) 升序，不重复，从不原地修改：`change` 总是换一个新切片。所以逆操作只需要浅拷贝 map。

   `change` 是唯一的写入口：

   - 没有变化，直接返回。
   - 在事务外改 `Persist` 状态，返回 `ErrNotInTransaction`。
   - `rollback=undo` 下，每个事务第一次改动前调用 `RecordUndo(dao, FieldStates)`，回滚时恢复整个来源集合。
   - `rollback=state` 下，靠准入时的 DAO 快照回滚。`StateDao` 实现 `nest.RollbackParticipant`：`CaptureRollback` 拍下来源集合与 tracker，用 `DeferRollback` 恢复，并把事务 ID 记进一个容量为 4 的环，以容纳嵌套的隔离事务。`change` 在环里查不到当前事务 ID 时，返回 `ErrRollbackNotCaptured`，不做修改。查不到说明 DAO 没登记进 `RangeDao`，快照里没有它。
   - 改完后，`Persist` 状态调用 `MarkPersist(FieldStates)`，`Sync` 状态调用 `MarkSync(FieldStates)`。

   持久文档只含 `Persist` 状态，键是状态名。`RestorePersisted` 跳过不认识的名字和不再持久的状态，它们会在下次整文档写回时消失。版本不等于 1 的文档被拒绝。派生状态不进 DAO。

   关键代码：`change`、`CaptureRollback`、`snapshot`、`apply`。

7. 按差通知（`Set.notify` / `diff`）。

   `seen` 记录每个被观察状态上次交出的值。它标了 `//roost:cache`，不随回滚恢复。

   每次改动之后，按编号升序比较全部被观察状态的当前值和 `seen`。不同的记下新值，并按注册顺序调用观察者。分发前会先快照观察者列表。

   `notifying` 防止嵌套。观察者里的改动立即生效，只由外层循环在下一轮补发通知。超过 64 轮时报告 `ErrNotifyRunaway`。

   回滚不触发通知，因为回滚期间不能再改别的组件。之后任何一次改动都会比较全部被观察状态，所以回滚造成的差会在下一次通知时补上。`Refresh` 就是一次不带改动的通知。

   关键代码：`diff` 的比较、`notifying`、`Refresh`。

8. 门控（`Gate` / `Gated.align`）。

   每条规则有一个 `applied`，标了 `//roost:cache`。想要的值等于 `Has(State)`：

   - 想要冻结且还没持有：`Freeze(Group, Mode)`。
   - 不想要且正持有：`Recover(Group)`。

   所以每条规则至多持有一次冻结。回滚造成的不一致会在下一次 `align` 时纠正，不会累积。

   装上时 `align` 一次。`Close` 撤销观察，并撤销持有的冻结。

   `Freezer` 接口是 `Freeze(group, mode) error` / `Recover(group) error`，由 `actionflow.Behavior` 实现。`state` import `actionflow`，反向不 import。

   关键代码：`align`、`Gate` 末尾的对齐、`Close`。

9. Buff 驱动状态（`combatcomponent/state_bridge.go`）。

   `BindStates` 对每个绑定调用 `Set.Provide(State, 读标签)`。提供函数每次都经 `component.dao.buffs` 读当前的容器，不能缓存：回滚会换掉容器实例，`CombatDao.beginChange` 的逆操作会重建容器。

   组件里的接线是函数字段 `buffStatesChanged`。它在构造时安装，不属于需要回滚的状态。下面这些地方会调用 `Set.Changed(全部绑定状态)`：

   - `ApplyBuff`，真的施加了时。
   - `RemoveBuff`、`SetBuffStacks`、`AdoptBuff`、`DispelBuffs`。
   - `TickBuffs`，有变化时。
   - `OnInitFinish` 末尾。

   `SetBuffDueTick` 不改集合，不通知。

   依赖方向：`combatcomponent` import `state`，`state` 不认识 combat。

   关键代码：各 mutator 的通知、`OnInitFinish`、提供函数读当前容器。

### 任务心跳与计划步骤

10. 任务心跳（`behavior.go` 的 `syncMissionBeat` / `missionBeat`）。

    `MissionRunnerHooks` 的 `OnState` 和 `OnChanged` 都接到 `syncMissionBeat`。任务开始前后、每次推进（`update`）、结束时，各对齐一次：

    - 当前任务在运行，且 `missionPeriod` 大于 0：按它 `SetPeriod` + `Start`。
    - 否则 `Stop`。

    `missionPeriod` 的算法：任务实现了 `TickIntervaler` 时，经 `heartbeat.PeriodAtMost` 取档；没实现时为 0。登记名是 `"<Name>/mission"`，第一次需要时才创建。

    `OnState(true)` 在任务 `Start` 之前触发，那时计划还没装上。所以真正的对齐靠 `Start` 之后的 `OnChanged`。

    挂不上时，经 `OnError` 报告并 `EndCurMission`。这发生在任务 runner 的回调里，会延后执行。

    回调只做 `MissionRunner.Tick(beat.Now)`。

    被框架停掉后的恢复（Remote 共享模式）：`NewBehavior` 给 `BeatRunner` 装上 `syncExtra`，`BeatRunner.Sync` 最后调用 `resyncMissionBeat`。当前任务在运行、`missionPeriod` 大于 0、登记却没在跳时，它按 `missionPeriod` `SetPeriod` + `Start`。挂不上时只返回错误，不结束任务，这和组的 `Sync` 一致。只有推进时的 `syncMissionBeat` 挂不上，才会让任务以失败结束。

    关键代码：`syncMissionBeat` 的启停、`syncExtra` 的装配、`resyncMissionBeat`。

11. 计划步骤的时限与重试（`plan.go`）。

    `launch` 是一次尝试：创建动作；`Timeout > 0` 时记下 `timeout`、`started = ctx.Now` 和 `frozenAtStart = FrozenFor(动作种类, ctx.Now)`。每次尝试都重新计时。`startStep` 进入新步时先把 `attempts` 清零，再 `launch`。

    `Tick(now)` 检查超时。条件是：任务在运行、有当前动作、有时限，且已用时长达到 `timeout`。已用时长按下式计算：

    ```text
    now − started − (FrozenFor(动作种类, now) − frozenAtStart)
    ```

    超时时清掉时限，调用 `ActionList.EndAction(动作, force, 过期原因)`。结束发生在任务自己的回调里，结论经延后送达的 `OnActionEnd` 回来。

    `OnActionEnd` 的处理：

    - 结果为 `Failed` 或 `Expired`，且 `attempts < Retry`：`attempts++`，原地 `launch`。
    - 否则按原规则 `apply`，走 OnSuccess 或 OnFail。
    - `Canceled` 不重试。

    `TickInterval` 只在当前步有时限时返回 `Period`，缺省 `DefaultMissionPeriod`（100ms）。`NormalizePlan` 拒绝负的 `Timeout`、`Retry`、`Period`。

    冻结期间不计时。`Behavior` 把自己的 `freezeChanged` 装成 runner 的 `OnFreeze`，`BeatRunner` 在外面再包一层，先启停组心跳。冻结计数 0→1 时，按 `Behavior.now` 记下起点；归零时把这段时长累加进该组的 `frozenClock.total`。`Behavior.FrozenFor(kind, now)` 经 `GroupForKind` 找到组，返回累计值加上进行中的那一段。

    时钟的细节：

    - `Freeze` 的计数和钩子立即生效。
    - `Recover` 在回调里延后时，钩子在延后命令执行时调用。同一次执行里时钟不变。
    - 冻结起止只看计数，不区分 `FreezePause` 和 `FreezeCancel`。打断模式下，动作已经以取消结束，这一步走 `OnFail`；后续步骤在冻结组里 `CreateAction` 会被拒。
    - `ActionList` 没实现 `FrozenTimer` 时（例如测试替身 `planActionList`），`frozenFor` 为 0，时限照常计时。

    关键代码：`Tick` 的已用时长、`retryable`、`startStep` 的清零、`launch` 的计时和 `frozenAtStart`、`freezeChanged`。

### AI

12. AI 心跳与定时冻结（`ai/beat.go`、`controller.go`）。

    `NewBeatController` 只比普通 Controller 多一个 `controllerBeat`。`syncBeat` 在这些时机调用：`SetStrategy`（真正切换之后，包括回调里延后的切换）、`Shutdown`、`Freeze`、`FreezeFor`、`Recover`，以及每一拍之后。

    `beatInterval` 的算法：没有策略，或者处于没有定时的冻结时为 0；否则取策略的 `TickInterval`，经 `PeriodAtMost` 取档；策略没实现 `TickIntervaler` 时直接取 `BeatConfig.Period`。结果为 0 时停；为正数时 `SetPeriod` + `Start`。登记名缺省是 `"ai"`，第一次需要时才创建。挂不上经 `OnError` 报告。

    `Tick(now)` 先处理定时冻结：`frozen` 为真、`frozenUntil` 非零且已到，就先 `Recover`，再照常决策。`FreezeFor(d, interrupt)` 设置 `frozenUntil = Now 钩子 + d`；`interrupt` 为真时调用 `EndActions`。

    `SetStrategy` 先判断 `sameStrategy`。设成当前策略不算替换：不问 `CanStopByNext`，不 Init / Stop，只 `syncBeat`。Remote 托管实体回到独占后，业务就靠这一点恢复被框架停掉的 `"ai"` 登记。

    关键代码：`beatInterval` 的冻结判断、`Tick` 的到期恢复、`onBeat` 末尾的对齐、`FreezeFor` 的打断。

13. AI 事件（`controller.go` 的 `OnEvent`、`behavior_strategy.go`）。

    `OnEvent` 用 `ready()` 判断能否送达：有策略、不在切换、未冻结。送达是一次策略回调（`enterCallback` / `leaveCallback`），回调里的切换照常延后。panic 会被恢复成错误。

    `BehaviorStrategy.OnEvent` 把事件追加到 `events`，满 `MaxEvents` 时先删最早的一条。`Tick` 把 `events` 交给本拍的 `BehaviorContext` 并清空。本拍没被取走的事件随上下文一起丢弃。

    `EventReceived` 经接口 `eventSource` 读上下文，上下文不是 `BehaviorContext` 时失败。不取走事件的版本没有状态，可以用在守卫谓词里：`validatePredicate` 只放行 `take` 为假的 `event`。

    关键代码：`OnEvent` 的 `ready`、`MaxEvents` 截断、谓词校验。

14. 分阶段（`BehaviorStrategy` 的 `stages` / `current` / `requested`）。

    `BehaviorContext` 带一个 `behaviorHost`，就是策略自己。树里的 `SetStage` 只经 `requestStage` 记下请求。`Tick` 期间 `ticking` 为真，根节点求值完（包括完成后的 Reset 和 `OnResult`）才 `applyStage`。策略外调用 `SetStage` 时，如果不在 `ticking`，立即 `applyStage`。

    `applyStage`：目标就是当前阶段时什么都不做；否则 Reset 旧阶段的根（`TaskflowAction.Reset` 会调 `OnInterrupt`），换 `current`，调 `OnStage`。

    `Init` Reset 全部阶段，并回到起始阶段。`Stop` Reset 当前阶段。

    解析规则：

    - `ParseStages` 按阶段名排序解析，诊断信息因此是确定的。
    - 解析器记下每个 `set_stage` 的路径和目标，全部解析完再核对目标是否存在。
    - `ParseTree` 遇到 `set_stage` 时拒绝。
    - `set_stage` 和 `event` 在解析时检查上下文类型 `*C` 是否分别实现了 `stageSwitcher` 和 `eventSource`。

    关键代码：`requestStage` 与 `Tick` 末尾的 `applyStage`、`applyStage` 的 Reset、`ParseStages` 的目标核对。

### 轨迹、指标与撤销

15. 轨迹与指标。

    打开 `Registry.TraceNodes` 后，解析器的 `node` 用 `Traced{Path, Child}` 包住每个节点。`Traced.Tick` 在子节点之后经 `tracer` 接口调用策略的 `Trace`。没有钩子时，只多一次接口判断。

    `BehaviorConfig.Metrics` 为真时，Behavior 记录这些指标：

    | 时机 | 指标 |
    | --- | --- |
    | `OnTransition` | `actionflow.actions.started_total{kind}`，`actionflow.actions.running` ±1 |
    | `OnEnded` | `actionflow.actions.ended_total{kind,status}`，状态取 `ToActionResult(Success)`；记完再走原来的接线 |

    `BeatRunner` 包住的 `OnTransition` 照常会调用它。指标名登记在 [OBSERVABILITY](../OBSERVABILITY.md)，根包的文档门禁会检查。

    关键代码：`Traced.Tick`、`countTransition`。

16. 撤销与卸载（`BeatRunner.Close`、`Behavior.Close` / `OnDestroy`、`ai.Controller.Close`）。

    `Behavior.Close(reason)` 按顺序做三件事：

    1. 置 `closed`。之后 `CreateAction`、`EnqueueAction`、`SetMission` 返回 `ErrBehaviorClosed`，所以观察者和任务在收尾通知里再发起的请求会被拒。
    2. `Clear(reason)`。任务、动作、排队项各发一次结束，`countTransition` 把 `running` 减回去。
    3. 撤销任务心跳和各组的登记（`Reg.Close`，见 §2B）。

    在回调里调用时，结束按 runner 规则延后，撤销立即生效。之后的离开切换走 `BeatRunner.transition` 的 `closed` 分支，不再登记；进入的动作以 `ErrBeatRunnerClosed` 失败结束。`syncMissionBeat` 在 `closed` 时让需要心跳的任务以失败结束。

    `Behavior.OnDestroy` 等于 `Close(ErrOwnerDestroyed，取消状态)`，由实体的 `OnDestroy` 调用。这时实体已经 `SetRemoved`，不会再有消息执行，所以虽然在锁外，也不会和 handler 并发。它不在事务里。

    `Controller.Close(reason)` 等于 `Shutdown(reason)`（不结束动作）加上置 `closed`，再对 `"ai"` 登记 `Close`。置 `closed` 后，`SetStrategy` 返回 `ErrControllerClosed`，`syncBeat` 不再登记。

    换场景时，用 Close 后重建，不要用 `SetTimeDomain`。`lastRun` / `startedAt`、计划步骤的 `started`、`frozenUntil` 记的都是旧时间域的时刻。

    关键代码：`Behavior.Close` 的顺序、`BeatRunner.transition` 的 `closed` 分支、`Controller.Close`。

### 测试

```sh
GOWORK=off go test -race -count=1 ./gameplay/actionflow ./gameplay/movement
GOWORK=off go test -race -count=1 ./gameplay/state ./gameplay/ai ./gameplay/skill/combatcomponent
```

| 文件 | 覆盖 |
| --- | --- |
| `actionflow/action_runner_test.go` | Start 当场完成并推进队列、延后的瞬时动作；Keep / Reject 与延后的 Reject，强制结束不问；Block / Preempt 与被挡的排队项，无规则时互不影响；`TestThePreemptedGroupsQueueMovesWhenThePreemptorEnds`；按 ID 结束当前动作与排队项、找不到；计数冻结、多撤销一次、暂停时不 tick、打断保留队列、`OnFreeze` 只在 0↔1 时调用；回调里的打断延后 |
| `actionflow/heartbeat_test.go` | 冻结的组停心跳、迟到的拍不 tick、`Sync` 不重挂冻结的组、解冻后重挂、打断后不再挂；`TestABeatRunnerCanBeRebuiltOnTheSameHost` |
| `actionflow/behavior_test.go` | 先通知任务再通知观察者；任务标签，动作随任务结束；Clear 后什么都不运行；经 ActionList 的计数冻结；拒绝别的实体的心跳宿主。计划步骤：时限到期以过期结束、重试重新计时、用完重试走 OnFail 且心跳停、心跳只跟有时限的步、取消不重试、重试按步计数；`TestAFrozenGroupPausesItsStepTimeout`。指标：不开时不写，开时 started / ended / running 的计数。撤销：`TestABehaviorCanBeRebuiltOnTheSameHostAfterClose`、`TestBehaviorOnDestroyEndsWhatIsRunning` |
| `actionflow/nest_test.go` | 真实 Nest + 心跳：计划步骤的时限与重试经任务心跳生效，结束后没有登记 |
| `movement/nest_test.go` | 真实 Nest + 心跳：已经结束的移动在 handler 里结束，不挂心跳；暂停移动组时驱动上没有登记、位置不变，解冻后走到终点；打断模式取消在途移动 |
| `state/set_test.go` | 声明校验；按来源不叠加与 `RemoveSource`；派生状态现算，只在变化时通知；观察者里的改动排到下一轮与截停；查询与观察者包；事务外改持久状态被拒；持久文档只含 Persist 状态，跳过不认识或不再持久的 |
| `state/nest_test.go` | 真实 Nest + 心跳：两种回滚策略下状态随回滚撤销；只有 Persist 状态进提交记录，memory 持久级别下改 Persist 状态被拒；Sync 标同步脏；`TestAnUnlistedStateDaoRefusesChangesUnderRollbackState`。门控：经 Behavior 打断移动组并停心跳；两个来源全撤才解冻；两个状态计数冻结施法组；回滚后的门控在下一次改动或 Refresh 时纠正，计数不累积；装上时对齐，Close 撤销 |
| `skill/combatcomponent/state_bridge_test.go` | 真实 Nest：buff 标签驱动派生状态，不复制进 StateDao；回滚的 buff 当场不再生效，观察者在下一次通知时跟上；到期与驱散的通知；同步位；绑定的校验；`OnInitFinish` 通知加载出的 buff |
| `ai/beat_test.go` | 周期按策略取档；冻结、无策略、策略要 0 时停；每拍后重新对齐；Shutdown 停；定时冻结期间照跳不决策，到期那拍恢复并决策，可选打断，Freeze 清掉定时。真实 Nest：决策在实体锁与事务内按策略周期执行；冻结时驱动上没有登记；定时冻结到期后自己恢复。`TestABeatControllerCanBeRebuiltOnTheSameHost` |
| `ai/stage_test.go` | 事件下一拍可读、冻结时丢弃、不接收事件的策略返回 false、缓冲上限丢最早；树里切阶段在本拍结束后生效，策略外切换立即生效并打断旧树，未知阶段，`Init` 回到起始阶段；`ParseStages` 的 stages / set_stage / event 与三种校验，`ParseTree` 拒绝 set_stage；`TraceNodes` 的每节点轨迹，不开时没有 |

## 2E. 业务时间取自 ctx

一条 Nest 消息里只有一个业务时间：消息开始时冻结，之后这条消息里的读取都拿到同一个值。业务代码怎么用，见[设计与使用篇](../guide/10-time.md)里“业务时间取自 ctx”一节。

### 冻结点

冻结点只有一个：`fctx.NewContext` 调 `init`，固定 `Now = clock.Now()` 和 `NowMilli`（`infra/base/fctx/context.go`）。

- Nest 消息在逻辑阶段的 `ensureNestContext` 里建上下文。
- `ContextSnapshot` 不带 `Now`。换池续行时会重新冻结。
- `fctx.Now()` / `NowMilli()` 在请求上下文里返回冻结值。不在请求上下文里时，现读进程业务时钟。

### 一次执行里的派生值

`fctx.Frozen(key, compute)` 把派生值存在 `Context.frozen` 里。`Context.frozen` 是一个切片，`init` / `Clear` 时清空并保留容量。没有请求上下文时不缓存。

派生值不进 `Snapshot`，也不进 `keyValue`。`keyValue` 会随快照交接到新的执行，而新的执行会重新冻结 `Now`，带过去的派生值就和新的 `Now` 对不上了。

### 框架里读业务时间的地方

下面这些缺省时钟都在 Nest 消息里执行，都取 `fctx.Now`：

| 位置 | 用这个时间的地方 |
| --- | --- |
| 心跳驱动 `gameplay/heartbeat/driver.go` `NewDriver` | `Beat.Now` 与登记的启动时刻 |
| entitytimer 驱动 `framework/nest/entitytimer/driver.go` `NewDriver` | `Host` 的增删改、`OnInitFinish`、`Tick()` |
| actionflow `ActionRunner.acquireContext`、`MissionRunner.now`、`Behavior.now` | 动作上下文的时间、计划步骤 `Timeout` 的起点 |
| `ai.Controller.now` 的缺省 | `FreezeFor` 的期限 |
| `timer.Scheduler.now` 的缺省 | 定时器的期限与触发 |

任务心跳与 AI 心跳的到期判断用 `Beat.Now`。`Beat.Now` 和上面 `Timeout` 的起点、`FreezeFor` 的期限都取自 `fctx.Now`，两边同源。

`wiring/heartbeat`、`wiring/entitytimer` 不调 `SetClock(app.BusinessClock(r).Now)`。进程业务时钟（`App.run` 启动时用 `clock.SetOffset` 设定）和 Registry 业务时钟读的是同一份 `time.logic_offset`，再接一份就成了两个来源。`SetClock` 只给测试用。

### entitytimer 的 Tick 不带时间

驱动的 `DeliverDue` 投递 Tick 时参数是 `nil`。`Host.Tick()` 等于 `TickAt(driver.Now())`。生成的 Tick handler（`codegen/internal/roost/add_timer.go` 的 `renderTimerTick`）、组件的 `Tick()` 和 game-demo 的 `handlerTickWorldTimers(target)` 都按这个约定写。

这里用 `Driver.Now` 而不是直接调 `fctx.Now`。测试用 `SetClock` 换掉驱动时钟后，判定到期和触发仍然用同一个时钟。

### 生成的分发包装填业务时间参数

这部分在 `codegen/internal/nest`：

- `parse.go` 把名为 `nowUnix` / `nowUnixMilli` 的参数识别为业务时间参数。类型必须是 `int64`，否则生成期报错。
- 这类参数的 `NonEntityParam.BusinessTime` 是填入的表达式，`WireIndex` 为 -1。
- `gen.go` 生成的分发包装按 `WireIndex` 从 `params` 取其余参数，参数个数只数 `wireParams`。业务时间参数写成 `pN := fctx.Now().Unix()` 或 `fctx.NowMilli()`。
- Sender 的签名和 `nest.NewParams` 只用 `wireParams`。
- endpoint 骨架（`add_workflow.go` 的 `endpointArguments`）跳过这两个参数。它不取业务钟，也不要求 controller 有 `Registry()`。

### glsvet 的提示

`cmd/glsvet` 的 `reportHandlerClockHints` 检查业务目录（`-businessdirs`，缺省 `game`）里的 Nest handler。handler 指文档带 `//roost:nest`，或者名字以 `handler` 开头的函数。函数体里读 `app.BusinessClock`，或读进程业务时钟 `clock.Now` / `clock.UnixMilli`，会打印一条 `hint:`。

确实要现读时，写 `//glsvet:live-business-clock <理由>` 豁免。写在同一行、上一行或函数文档里都可以。

这是提示，不会让检查失败。Nest 之外的代码读 `app.BusinessClock` 是对的；handler 里为了量耗时而现读也是合法的。提示只覆盖最直接的写法：不跟进 helper，也不认改名的变量或包装函数。约束本身写在设计与使用篇和生成代码的文档里。

### 测试里控制时钟

`clock.SetSource(now)` 换掉进程业务时钟的真实时间来源（`logicClock.source`，原子指针）。传 `nil` 恢复 `time.Now`。`Set` 也按这个来源算偏移。

用它可以让 `fctx` 冻结的时间可控，或者让每读一次就前进一步，用来证明“第二次现读会得到不同的值”。它只给测试用，而且是进程全局的，用到它的包不能 `t.Parallel`。

### 改动时要跑的用例

| 契约 | 用例 |
| --- | --- |
| 心跳的 `Beat.Now` 是消息冻结的业务时间 | `TestBeatNowIsTheMessagesFrozenBusinessTime` |
| entitytimer 按 Tick 消息冻结的时间触发 | `TestTickFiresAtTheMessagesFrozenBusinessTime` |
| 分发包装在执行时填业务时间 | `TestBusinessTimeParametersAreFilledAtExecution`；生成链路实跑 awaitflow 的 `TestGeneratedDispatchFillsTheBusinessTimeAtExecution` |
| actionflow / AI 的缺省时钟取冻结时间 | `TestDefaultNowIsTheExecutionsFrozenBusinessTime`、`TestBehaviorDefaultNowIsTheExecutionsFrozenBusinessTime`、`TestControllerDefaultNowIsTheExecutionsFrozenBusinessTime` |
| glsvet 接上 `reportHandlerClockHints` | `TestClockHintsFlagBusinessClockReadsInNestHandlers` |

## 2F. 场景时间域

场景可以有自己的时间域，按倍率变速或时停。全局时间不变速。业务代码怎么用，见[设计与使用篇](../guide/10-time.md)里“场景时间域”一节。

### 映射

`gameplay/timedomain/timedomain.go` 的 `State.At` 把业务时间 `B` 映射成域时间 `D`：

```text
D = AnchorDomainNano + floor((B − AnchorBusinessNano) × Rate)
```

- 按墙上时间的 UnixNano 计算。域时间不带单调时钟读数。
- `B` 早于锚点时停在锚点，不往回外推。
- 倍率 1 和 0 是精确的。其余倍率用 `float64` 乘法，对非负倍率单调，所以 `At` 单调不减。
- 零值 `State`（`AnchorBusinessNano == 0`）是恒等映射。

### 改倍率

`SetRate` 在所属实体的锁内调用：

1. 先校验倍率：必须是有限数，并落在域的 `[min, max]` 内。域范围由 `Config.MinRate` / `MaxRate` 给出，都为 0 时取 `[0, 100]`；`New` 要求域范围本身在 `[0, 100]` 内。校验失败返回 `ErrRateOutOfRange`，什么都不改。
2. 生效时刻 `T = fctx.Now()`。
3. 新锚点取 `max(当前参数.At(T), 已交出的最大域时间)`。当前参数读的是 `Fields`，包括本事务里之前的修改，不读已发布的，所以域时间连续。新锚点不低于已经交给读者的值，所以成员读到的时间不会回退。
4. 写 `Fields`。它是 DAO 字段，随事务回滚，也随同步下发。
5. `seq++`，然后用 `nest.AfterCommit` 在提交后发布。不在事务里时立即发布。

### 发布

`publish` 用 `atomic.Pointer[publication]` 做 CAS，只接受更大的 `seq`。`AfterCommit` 可能乱序到达，晚到的旧发布会被丢弃。

`seq` 只在所属实体的锁内递增，回滚时不退回，它只用来排序。回滚掉的修改不会发布：`Fields` 由 DAO 回滚，`AfterCommit` 也不执行。

### 读取

`Read` 经 `fctx.Frozen(d, …)` 计算：一条消息第一次读取时，用冻结的 `B` 和当时已发布的参数算出结果并冻结。`Now` 和 `Rate` 在同一次冻结里取得。

`read` 把结果和 `high`（已交出的最大域时间，原子变量）比，取较大者，并用 CAS 推进 `high`。

由此得到两条保证：

- 同一条消息内，读到的域时间一致。
- 所有读者看到的域时间单调不减，改倍率发布前后都一样。

### 心跳接线

相关代码在 `gameplay/heartbeat/host.go` 的 `WithTimeDomain`、`runBeat`，以及 `driver.go` 的 `Reg.startClock`。挂了时间域只改三样东西：`Beat.Now` 的来源、`Elapsed` 的上限、启动时刻。调度和投递层不动。

`Elapsed` 的上限是 `max(DefaultMaxElapsed, 档位) × 倍率`，时停时为 0。

### actionflow 与 ai 的接线

相关代码：`actionflow/heartbeat.go` 的 `BeatConfig.TimeDomain`、`registrationOptions`、`populate`；`actionflow/behavior.go` 的 `NewBehavior`；`ai/beat.go` 的 `NewBeatController`。

`TimeDomain` 不为 nil 时：

- 登记选项追加 `heartbeat.WithTimeDomain`。这包括动作组心跳、`Behavior` 的任务心跳和 AI 心跳。
- 拍里的 `ActionContext.Now` / `Elapsed`、`MissionRunner.Tick(beat.Now)`、AI 的 `Tick(beat.Now)` 都是域时间。
- `BeatRunner.populate` 在心跳之外（`ticking` 为假）把 `ActionContext.Now` 换成 `Domain.Now()`。
- `Behavior.now` 和 `ai.Controller` 的 `Now` 钩子缺省取 `Domain.Now`。

这样计划步骤 `Timeout` 的起点（`MissionContext.Now`）和任务心跳的到期判断用同一把尺子，`FreezeFor` 的期限和 AI 心跳的到期判断也用同一把尺子。没挂时间域时，这些缺省都是 `fctx.Now`。

### 没有接时间域的部分

- entitytimer 不接时间域。
- `Domain` 不随场景卸载、重载迁移。新实例是新对象。

技能 `Runtime` 和 buff 经各自的心跳适配层接入时间域，见 §2G 的换算与推进规则。

### 改动时要跑的用例

用例在 `gameplay/timedomain/timedomain_test.go`、`scene_test.go` 和 `gameplay/heartbeat/nest_test.go`。

| 契约 | 用例 |
| --- | --- |
| 读数被 `high` 托住，成员看不到域时间回退 | `TestMembersNeverSeeTheDomainGoBackwards` |
| 一条消息只读一次域时间（`fctx.Frozen`） | `TestOneMessageReadsOneDomainTime` |
| 提交后才发布 | `TestRateChangesFollowTheScenesTransaction` |
| 按序号发布，晚到的旧发布不覆盖新的 | `TestMembersNeverSeeTheDomainGoBackwards` |
| 新锚点不低于已交出的域时间 | `TestMembersNeverSeeTheDomainGoBackwards` |
| 新锚点取当前映射，不取业务时间 | `TestDomainTimeIsContinuousAcrossRateChanges` |
| 倍率范围检查 | `TestRateRange` |
| `BeatRunner` 心跳之外换成域时间、`Behavior` / `ai` 缺省取域时间、登记追加 `WithTimeDomain` | `TestBehaviorOnATimeDomainUsesDomainTime`、`TestABeatControllerOnATimeDomainUsesDomainTime`、`TestSceneMembersActOnTheSceneTimeDomain` |
| 心跳读域时间、`Elapsed` 上限乘倍率 | `TestBeatsOnATimeDomainFollowItsRate` |

## 2G. 技能与 Buff 的推进与驱动

技能和 buff 的推进规则只依赖一个驱动接口。心跳只是驱动方式之一。业务代码怎么用，见[设计与使用篇](../guide/10-time.md)里“技能与 Buff”一节。

### 分层与依赖方向

只有心跳适配文件 import `heartbeat`、`timedomain`、`fctx`。

| 层 | 代码 | 依赖 |
| --- | --- | --- |
| 换算与推进规则（技能） | `gameplay/skill/tick_clock.go`（`TickClock`）、`stepper.go`（`Driver`、`Stepper`）、`scheduler.go`（`CurrentTick`、`Pending`） | 标准库、`combat`、metrics；不依赖 Nest、心跳、时间域、fctx |
| Buff 的数据 | `gameplay/skill/combat`（`BuffContainer.NextDue` / `Tick`） | 纯数据，不知道驱动 |
| Buff 的推进规则 | `combatcomponent/buff_stepper.go`（`DriveBuffs`、`StepBuffs`、`BuffsPending`……） | `skill.Driver` / `TickClock`、`combat`、组件自己的事务修改；不 import 心跳 |
| 心跳驱动（适配） | `combatcomponent/runtime_beat.go`（`NewRuntimeBeat`、`heartbeatDriver`）、`beat.go`（`AttachBeat`） | `heartbeat`、`timedomain`、`fctx` |

根包的 `dependency_boundary_test.go` 守住这个分层：

- `TestCombatAndSkillDependencyBoundary` 拒绝 `gameplay/skill` 的非测试文件直接 import `framework/nest`、`gameplay/heartbeat`、`gameplay/timedomain`、`infra/base/fctx`。
- `TestCombatComponentHeartbeatStaysInTheAdapters` 拒绝 `combatcomponent` 里 `beat.go`、`runtime_beat.go` 以外的文件 import `heartbeat` / `timedomain`。

这两个检查只看直接 import，不查传递依赖。`skill` 的传递依赖目前只有 `combat` 和 metrics，可以用 `go list` 查看。

Buff 的推进放在 `combatcomponent`，不放在 `combat`。`skill` import 了 `combat`，所以 `combat` 不能反过来依赖 `skill`。而且 buff 推进要调用组件的事务修改：`TickBuffs` 的 `beginChange` / `markChanged`、属性投影、派生状态通知，这些本来就在 `combatcomponent`。Buff 复用 `skill.Driver`，和技能用同一个接口。

可用的驱动方式：

- 心跳：快池上的实体，用 `NewRuntimeBeat` / `AttachBeat`。
- 定步长循环：Lockstep 房间直接用 `skill.NewStepper` / `DriveBuffs`，每帧调 `StepToTick` / `StepBuffsToTick`。
- 测试里手动调用。

### 换算

`TickClock.TickAt` 的公式：

```text
tick = floor((t.UnixNano − Origin) / Length)
```

- 负数也向下取整。Go 的整除向零截断，余数为负时要再减一。
- `Origin` 的零值是 Unix 纪元，所以 tick 是绝对值，可以持久化，例如 buff 的 `DueTick`、Runtime checkpoint 的 `CurrentTick`。
- `Length` 限制在 [1ms, 1s]。
- `StartOf(k)` 是 tick k 的起点，`TickAt(StartOf(k)) == k`。
- `Ticks(d)` 向上取整。

驱动的一步用驱动给的时刻，或者直接给 tick。心跳给的是 `Beat.Now`，挂了时间域时是域时间。输入侧的时刻来自 `StepperConfig.Now` / `BuffDriveConfig.Now`，心跳适配层给的是本条消息冻结的 `fctx.Now` 或 `Domain.Now`。两边用同一把尺子。

### Driver 接口

```go
type Driver interface {
	Wake() error
	Sleep()
}
```

Stepper 和 buff 推进在每次推进、每次输入之后，按“还有没有工作”调 `Wake` 或 `Sleep`。

通知是**电平式**的：同一状态可能连续通知多次，由驱动自己去重，推进器不记驱动的状态。这样设计是因为驱动的状态会被外部改掉，例如心跳的启动随 handler 回滚作废，或者 Remote 共享模式下框架停掉了心跳。电平式通知让下一次输入或 `Sync` 自动补上。如果改成边沿式（推进器记住“已经叫醒过”），这两种情况下就再也不会叫醒。

`Wake` 返回错误表示挂不上，例如 `ErrHeartbeatRemoteShared`。工作仍然保留，之后 `Sync` 会重试。

心跳的实现是 `heartbeatDriver`：`Wake` 调 `Reg.Start`，`Sleep` 调 `Reg.Stop`。它只在 `Reg.Active` 与目标状态不同时才启停。`Reg.Active` 是业务视角的状态，随回滚撤销。这样不会每拍多登记一次事务。

### Buff 的推进

代码在 `buff_stepper.go`。容器里有 `DueTick != 0` 的实例（`NextBuffDue`），或者 `Periodic()` 为真（`BuffsPending`），就算有工作。

通知驱动的时机：

- `buffsChanged`：`ApplyBuff` 真的施加了、`RemoveBuff`、`SetBuffStacks`、`AdoptBuff`、`DispelBuffs`、`TickBuffs` 有过期、`OnInitFinish`。
- `SetBuffDueTick`：实例集合不变，但是否限时可能变了。
- 每一步末尾：`Periodic` 的答案可能变了。

一步由 `stepBuffs` 完成，`StepBuffs`、`StepBuffsToTick` 和心跳的 `runBeat` 共用它：

1. `TickBuffs(tick)`。没有到期实例时直接返回，不登记逆操作。
2. 调业务回调 `OnStep`。心跳下是包了 `heartbeat.Beat` 的 `OnBeat`。
3. 通知驱动。

回调出错时原样返回错误，不通知驱动。心跳下这会让本拍事务回滚。`Wake` 的错误交给 `OnError`，不会让 mutator 失败。

加载出来的过期记录：`OnInitFinish` 不在事务里，只通知驱动，由第一步清掉。

非事务驱动（定步长循环）下，施加限时 buff 的事务回滚后，buff 已经撤销，但驱动已被叫醒。下一步没有工作，驱动自己睡下，只多醒一步，不会一直醒着（`TestARolledBackBuffCostsANonTransactionalDriverOneStep`）。心跳驱动的启停随事务，没有这多出的一步。

### Runtime 的推进规则

`skill/stepper.go` 的 `advanceTo` 是推进规则唯一的实现，结果是确定的。`StepTo` / `StepToTick` 是驱动的一步；`CatchUp`、`Start`、`Input`、`Do` 是输入。

| 情况 | 驱动的一步 | 输入 |
| --- | --- | --- |
| 目标不大于当前 tick | 不动 | 不动 |
| Runtime 空闲（`Pending` 为假） | 不推进 | 一次 `Advance(target)`，计 `Idle` |
| Runtime 忙 | 从下一个 tick 起逐 tick `Advance(t)`；中途一旦空闲，停在这个 tick（空闲点） | 逐 tick 推进；中途一旦空闲，一次跳到目标 |

目标不大于当前 tick 时不动，是因为时间不倒退，而且同一 tick 的工作在上次推进时已经执行过。

逐 tick 推进有步数上限：

- 上限是 `MaxCatchUp × max(倍率, 1) / Length`，向下取整，至少 1。
- `MaxCatchUp` 缺省是 `skill.DefaultMaxCatchUp`，即 1s。心跳适配层的缺省是 `max(1s, 周期)`。
- 到上限后，剩下的部分一次 `Advance(target)`，计入 `Jumps` / `JumpedTicks`，并打限频 Warn（10 秒一条）。
- 倍率：驱动的一步用 `StepTo` 的参数；输入用 `StepperConfig.Rate`，nil 表示 1。

挂了时间域时（心跳适配层），拍的 `Beat.Now` 和倍率来自同一条消息的 `Domain.Read`。时停时目标不变，Runtime 不动。2 倍速时一拍的目标走两倍，上限也乘 2。输入侧的 `Now` / `Rate` 是 `Domain.Now` / `Domain.Rate`。

### 为什么逐 tick 推进

`Runtime.Advance(N)` 本身会按到期顺序执行全部任务，但 Host 只在到期点和 N 被推进（`advanceHost`）。`MemoryHost.Advance` 每次推进都会发 `tick_advanced`、`revision++`，并按 tick 让状态过期。所以“一次推到 N”和“依次推到 1、2、…、N”结果不同。逐 tick 推进让 Host 被推进的序列只取决于 tick，与驱动的节奏无关。

空闲点由 Runtime 决定，也是同一个原因。如果驱动在空闲时也推进，空闲期间推进到哪个 tick 取决于驱动的时刻，下一次输入之前 Host 被推进的次数就会随抖动变化。

由此得到的保证：在没有发生 `Jumps` 的区间里，同一输入序列（每个输入落在同一 tick）在任何驱动节奏下，包括重复的一步和晚到的一步，Host 每次被推进时的状态逐 tick 相同。换一种驱动方式也相同：只推进醒着的 Runtime 的定步长循环，和抖动的手动驱动，逐 tick 记录与输入结果全部一致。

抖动用例覆盖四种节奏：每 tick 一步、每两 tick 一步、10～400ms 随机间隔（含重复与晚到）、600～990ms 长间隔，每种 5 个种子。推进器层是 `TestStepperResultsDoNotDependOnDriverJitter`，心跳适配层经拍回调跑同样的组合（`TestRuntimeBeatResultsDoNotDependOnHeartbeatJitter`），驱动方式之间的对照是 `TestStepperOnAFixedStepLoopMatchesTheJitteredDriver`。

### Runtime 的通知

`Stepper.Sync` 负责通知。下面任一项成立时 `Pending` 为真：

- 有活动施法。
- 有排程任务，包括排队的被动 / 外部事件、弹药回充、能力覆盖到期。
- 有逐 tick 推进的衍生物。
- 有未用尽重试的待停止衍生物。

冷却不算工作。每一步末尾和每次输入（`Start` / `Input` / `Do`）末尾都会通知。

心跳适配层里，拍内推进的错误经 `OnError` 报告，拍本身返回 nil。Runtime 不在回滚域里，回滚只会撤掉 Host 已经对战斗 DAO 做的修改，结果更不一致。

### 周期与心跳

心跳适配层的周期：

- Runtime 心跳缺省 `PeriodAtMost(Length)`。tick 短于 50ms 时，一拍推进 2～3 个 tick。
- buff 心跳按 `Granularity` 取周期。

两者都是普通的心跳登记：每个实体至多一拍在途，跳拍会计数，不持久。Remote 共享模式下不允许挂载，`Start` 返回 `ErrHeartbeatRemoteShared`。`dispatch` 和 `batch` 两种投递方式行为相同。

### 撤销与重建

做法和 `heartbeat.Reg.Close`、actionflow / ai 的 `Close` 一致。

`CombatComponent.CloseBuffDriver`：

1. 先把 `drive` 清空。之后 mutator 不再通知驱动，`CurrentTick` / `StepBuffs` 要求重新装驱动，可以再调 `DriveBuffs` / `AttachBeat`。
2. 再按驱动类型收尾。心跳驱动调 `Reg.Close`：立即离开驱动、释放名字，已投出的拍按过期丢弃。其他驱动收到一次 `Sleep`。

`CombatComponent.OnDestroy` 会调用它。

`RuntimeBeat.Close` 就是 `Reg.Close`。之后旧推进器收到输入、而 Runtime 有工作时，返回 `ErrRegClosed`，Runtime 不动。这个 Runtime 可以交给按同名重建的新 `RuntimeBeat`。

这两个关闭都立即生效，不随事务回滚。登记属于组件的生命周期，回滚只恢复启停。装驱动不会自动通知，重建后如果有工作，要调一次 `SyncBuffDriver` / `Sync`。

### 改动时要跑的用例

用例在 `skill/stepper_test.go`、`skill/scheduler_test.go`、`combatcomponent/runtime_beat_test.go`、`beat_test.go`、`buff_stepper_test.go`。

| 契约（位置） | 用例 |
| --- | --- |
| 驱动的一步逐 tick 推进，不直接推到目标（`stepper.go` `advanceTo`） | `TestStepperResultsDoNotDependOnDriverJitter`、`TestStepperOnAFixedStepLoopMatchesTheJitteredDriver`、`TestRuntimeBeatResultsDoNotDependOnHeartbeatJitter` |
| 驱动的一步不推进空闲的 Runtime（同上） | 上面三个抖动用例；`TestStepperWakesWhileBusyAndSleepsAtTheIdlePoint`、`TestRuntimeBeatRegistersWhileBusyAndStopsAtTheIdlePoint` |
| 推进停在空闲点（同上） | 上面三个抖动用例；`TestStepperWakesWhileBusyAndSleepsAtTheIdlePoint`、`TestRuntimeBeatRegistersWhileBusyAndStopsAtTheIdlePoint` |
| 输入前先推进到输入的 tick（`Stepper.Do`） | `TestStepperResultsDoNotDependOnDriverJitter`、`TestStepperOnAFixedStepLoopMatchesTheJitteredDriver` |
| 追帧上限（`advanceTo`） | `TestStepperJumpsPastTheCatchUpLimit`、`TestRuntimeBeatJumpsPastTheCatchUpLimit` |
| 上限乘倍率（`catchUpTicks`） | `TestStepperCatchUpLimitScalesWithTheRate`、`TestRuntimeBeatPassesTheDomainRate` |
| 心跳的拍传域倍率（`runtime_beat.go` `beat`） | `TestRuntimeBeatPassesTheDomainRate` |
| 输入侧传域倍率（`StepperConfig.Rate`） | `TestRuntimeBeatPassesTheDomainRate` |
| 空闲时通知 `Sleep`（`Stepper.Sync`） | `TestStepperWakesWhileBusyAndSleepsAtTheIdlePoint`、`TestStepperOnAFixedStepLoopMatchesTheJitteredDriver`、`TestRuntimeBeatDrivesTheRuntimeOnTheRealHeartbeat` |
| handler 的 tick 取域时间（`RuntimeBeat.messageNow`） | `TestHandlerTicksFollowTheTimeDomain` |
| 电平式通知（`Stepper.Sync`） | `TestStepperNotifiesTheDriverByLevel` |
| 心跳驱动的 `Wake` 启动登记（`heartbeatDriver`） | `TestTimedBuffsBeatUntilTheyExpire`、`TestRuntimeBeatDrivesTheRuntimeOnTheRealHeartbeat` |
| 心跳驱动的 `Sleep` 停登记 | `TestTimedBuffsBeatUntilTheyExpire`、`TestRuntimeBeatDrivesTheRuntimeOnTheRealHeartbeat` |
| 改 buff 时通知驱动（`buffsChanged`） | `TestTimedBuffsBeatUntilTheyExpire`、`TestLoadedExpiredBuffsAreClearedOnTheFirstBeat`、`TestBuffsOnAFixedStepLoop` |
| 一步推进 buff（`stepBuffs`） | `TestTimedBuffsBeatUntilTheyExpire`、`TestBuffsOnAFixedStepLoop`、`TestBuffsSteppedByHand` |
| 拍的 tick 不早一个（`runBeat`） | `TestBuffBeatExpiresExactlyAtTheDueTick` |
| 手动一步的 tick 不早一个（`StepBuffs`） | `TestBuffsSteppedByHand` |
| 一步末尾重新通知（`stepBuffs`） | `TestPeriodicWorkKeepsTheBuffBeat`、`TestBuffsOnAFixedStepLoop` |
| buff 的 tick 取域时间（`beat.go` `messageNow`） | `TestHandlerTicksFollowTheTimeDomain` |
| buff 心跳挂时间域（`AttachBeat`） | `TestBuffsStopExpiringWhileTheSceneIsPaused` |
| `SetBuffDueTick` 通知驱动 | `TestSetBuffDueTickAlignsTheBeat` |
| `CloseBuffDriver` 撤销心跳登记（`heartbeatDriver.close`） | `TestABuffBeatCanBeRebuiltOnTheSameHost`、`TestAClosedBuffBeatStopsAndTheRebuiltOneTakesOver` |
| `OnDestroy` 卸下驱动 | `TestABuffBeatCanBeRebuiltOnTheSameHost`、`TestAClosedBuffBeatStopsAndTheRebuiltOneTakesOver` |
| `RuntimeBeat.Close` 撤销登记 | `TestARuntimeBeatCanBeRebuiltOnTheSameHost` |
| `CloseBuffDriver` 清空驱动接线 | `TestABuffBeatCanBeRebuiltOnTheSameHost`、`TestCloseBuffDriverPutsANonHeartbeatDriverToSleep` |
| 卸下非心跳驱动时 `Sleep` | `TestCloseBuffDriverPutsANonHeartbeatDriverToSleep` |
| 换算向下取整，不向零截断（`TickClock.TickAt`） | `TestTickClockFloorsAndRoundTrips` |
| 换算不四舍五入（`TickClock.TickAt`） | `TestTickClockFloorsAndRoundTrips` |

心跳类用例经 `forEachBeatDelivery` 在 `dispatch` 和 `batch` 两种投递方式下各跑一遍：`TestTimedBuffsBeatUntilTheyExpire`、`TestARolledBackBuffDoesNotStartTheBeat`、`TestLoadedExpiredBuffsAreClearedOnTheFirstBeat`、`TestPeriodicWorkKeepsTheBuffBeat`、`TestBuffsStopExpiringWhileTheSceneIsPaused`、`TestRuntimeBeatDrivesTheRuntimeOnTheRealHeartbeat`、`TestSetBuffDueTickAlignsTheBeat`、`TestAClosedBuffBeatStopsAndTheRebuiltOneTakesOver`。

`Pending` 里“有活动施法”这一项没有用例守住。测试用的程序在施法活动期间总有排程任务，两项等价。保留这一项是保守的做法，因为活动施法可能在等输入或 Host 事件。改它时要自己补用例。

## 3. 修改并发、失败与恢复路径

持久化钩子是定时器操作的第三个调用位置，前两个是回调里直接调用和回调里重入 Tick。钩子里可以取消、改期、新建和重入 Tick，而且能看到回调里看不到的过渡状态（见 §2 第 6 条）。改动发变化的路径时，在 `TestHookOperationsOnEveryNodeStateItCanSee` 里补对应的状态行，不要只加单点用例。这个维度出过错：收尾钩子重入 Tick，触发了尚未通知的新节点，它的 ID 没有经过 upsert。

修改前，沿正式调用入口确认拥有者、锁 / 事务作用域、准入点和释放点。明确拒绝、已经接纳、结果未知、持久确认、投影完成这几种情况，要分别给出错误与收尾责任。改了公开类型、配置或线格式，要同时更新生成器、调用方和设计与使用篇，避免同一个 tag 的实现和文档成了两套契约。

修并发问题时，用可控的 barrier 或时钟构造出修前的失败，不要靠 sleep 碰运气。停机测试要检查在途回调和依赖的释放。持久化测试要检查恢复后的数据和重复输入。

## 4. 源码文件与类型

<details>
<summary>需要定位代码时，展开源码文件与类型目录</summary>

### clock

| 源码 | 导出类型（定位用） |
| --- | --- |
| [clock.go](../../../infra/base/clock/clock.go) | `Business`、`BusinessFunc`、`Clock` |
| [calendar.go](../../../infra/base/clock/calendar.go) | `Day`、`Calendar` |

### timer

基准在 `bench_test.go`。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [scheduler.go](../../../infra/base/timer/scheduler.go) | `ChangeType`、`Node`、`Context`、`Handler`、`ChangeFunc`、`Scheduler` |

### entitytimer

| 源码 | 导出类型（定位用） |
| --- | --- |
| [driver.go](../../../framework/nest/entitytimer/driver.go) | `Config`、`Lookup`、`Driver` |
| [host.go](../../../framework/nest/entitytimer/host.go) | `Store`、`Fire`、`Handler`、`Handlers`、`Host` |
| [wiring/entitytimer/entitytimer.go](../../../wiring/entitytimer/entitytimer.go) | `Mod` |

### timedomain

`scene_test.go` 经真实 Nest、心跳驱动和 `BeatRunner` 跑。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [timedomain.go](../../../gameplay/timedomain/timedomain.go) | `State`、`Fields`、`Config`、`Domain`、`Reading`（`New`、`ErrRateOutOfRange`、`MinRate`、`MaxRate`） |

### heartbeat

`internal/bench` 下有压测原型。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [tier.go](../../../gameplay/heartbeat/tier.go) | `Resolution`、`Periods`（`PeriodAtMost`：组件把想要的间隔换成档位，actionflow 与 ai 共用） |
| [driver.go](../../../gameplay/heartbeat/driver.go) | `Config`、`Lookup`、`Driver` |
| [host.go](../../../gameplay/heartbeat/host.go) | `Beat`、`Func`、`RegOption`（`WithDurability`、`WithTimeDomain`）、`Host`、`Reg` |
| [delivery.go](../../../gameplay/heartbeat/delivery.go) | `Delivery`（`ParseDelivery`、`DefaultDelivery`） |
| [observe.go](../../../gameplay/heartbeat/observe.go) | `Stats`、指标名常量 |
| [wiring/heartbeat/heartbeat.go](../../../wiring/heartbeat/heartbeat.go) | `Mod` |

### movement

心跳驱动的 runner 在 [actionflow/heartbeat.go](../../../gameplay/actionflow/heartbeat.go)（`BeatConfig`、`BeatRunner`）。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [map_basic.go](../../../gameplay/movement/map_basic.go) | `Facing`、`Fields`、`Space`、`InterestSpace`、`Snapshot`、`MapConfig`、`MapBasic`、`MapOwner`、`MemFields` |
| [move.go](../../../gameplay/movement/move.go) | `StopReason`、`Result`、`Locator`、`MoveConfig`、`Surface`、`MoveOwner`、`Move` |
| [action.go](../../../gameplay/movement/action.go) | `MoveToParam`、`FollowParam`（`RegisterActions`） |
| [dao_fields.go](../../../gameplay/movement/dao_fields.go) | `PosXYStore`、`XYStore`（`BindPosXY`、`BindXY`） |

### 技能与 Buff 的推进与驱动

契约见 §2G。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [skill/tick_clock.go](../../../gameplay/skill/tick_clock.go) | `TickClock`（`ErrTickClockInvalid`）；`Runtime.CurrentTick` / `Pending` 在 [scheduler.go](../../../gameplay/skill/scheduler.go) |
| [skill/stepper.go](../../../gameplay/skill/stepper.go) | `Driver`、`Stepper`、`StepperConfig`、`StepperStats`（`NewStepper`、`DefaultMaxCatchUp`）：与驱动无关的 Runtime 推进 |
| [combatcomponent/buff_stepper.go](../../../gameplay/skill/combatcomponent/buff_stepper.go) | `BuffDriveConfig`、`BuffStep`（`CombatComponent.DriveBuffs` / `StepBuffs` / `StepBuffsToTick` / `BuffsPending` / `NextBuffDue` / `SyncBuffDriver` / `CloseBuffDriver` / `CurrentTick`）：与驱动无关的 buff 推进 |
| [combatcomponent/beat.go](../../../gameplay/skill/combatcomponent/beat.go) | `BeatConfig`、`BuffBeat`（`CombatComponent.AttachBeat` / `BeatReg`）：buff 的心跳驱动 |
| [combatcomponent/runtime_beat.go](../../../gameplay/skill/combatcomponent/runtime_beat.go) | `RuntimeBeatConfig`、`RuntimeBeat`（`NewRuntimeBeat`，嵌入 `*skill.Stepper`；`Close` / `Closed`）、`heartbeatDriver`（未导出，两者共用）：技能 Runtime 的心跳驱动 |

### state

契约见 §2D 第 6～8 条。

| 源码 | 导出类型（定位用） |
| --- | --- |
| [catalog.go](../../../gameplay/state/catalog.go) | `ID`、`Def`、`Source`、`Catalog`（包说明） |
| [dao.go](../../../gameplay/state/dao.go) | `StateDao`（`FieldStates`、`CollectionName`） |
| [set.go](../../../gameplay/state/set.go) | `Set`、`SetConfig`、`Change`、`Handle`、`Requirement`、`Watcher` |
| [gate.go](../../../gameplay/state/gate.go) | `Freezer`、`Rule`、`Gated`（`Gate`） |

</details>

## 5. 测试

### 运行已有用例

改了哪个包，就在那个包上跑 `go test`。按名字筛选时，常用的方向是 `Test.*Clock`、`Test.*Time`、`Test.*Scheduler`。

结果以 `go test` 实际输出的 PASS、FAIL、SKIP 为准。依赖真实资源、当前环境没有启用而 SKIP 的用例不算通过。

生成链路的消费工程 `codegen/internal/entity/testdata/awaitflow` 在 testdata 下，`go test ./...` 不会跑到它。用脚本跑：

```sh
sh codegen/scripts/awaitflow-runtime.sh
```

脚本先用当前生成器原地重新生成，再和原有文件逐个比对，有漂移就失败。失败时新生成的文件留在目录里，检查后提交即可。比对通过后，脚本再跑 race 测试和 glsvet。

### 按模块找用例

下面按模块列出已有的用例名，方便改代码前找到对应的回归。

<details>
<summary>展开测试目录</summary>

#### clock

- [clock_test.go](../../../infra/base/clock/clock_test.go)：`TestLogicClockOffsetRoundTripsAtDurationResolution`、`TestLogicClockSetLandsWithinOneMillisecond`、`TestInjectedClocksAreIndependentOfTheGlobalOne`、`TestLogicClockIsSafeForConcurrentUse`、`TestProcessClockKeepsConfiguredSubmillisecondOffset`
- [calendar_test.go](../../../infra/base/clock/calendar_test.go)：`TestZeroCalendarIsUTCMidnight`、`TestPositiveOffsetWithAMorningReset`、`TestNegativeOffset`、`TestDaylightSavingDaysAreShortAndLong`、`TestResetInsideTheDaylightSavingGapOrOverlap`、`TestInvariantsHoldThroughAWholeYear`、`TestDayFormatsAndSplitsItsDate`、`TestParseCalendarRejectsBadValues`、`TestBusinessClocksCarryTheirCalendar`

#### timer

- [order_test.go](../../../infra/base/timer/order_test.go)：`TestTimersWithTheSameDeadlineFireInRegistrationOrder`、`TestPriorityOrdersTimersWithTheSameDeadline`、`TestPriorityIsKeptThroughStorageAndRescheduling`、`TestADueTimerWithoutAHandlerIsDroppedWithAWarningAndACount`、`TestStoredTypesWithoutAHandlerAreReportedOncePerType`
- [scheduler_test.go](../../../infra/base/timer/scheduler_test.go)：其余入口见文件，常用的有：

  | 用例 | 覆盖 |
  | --- | --- |
  | `TestSchedulerFiresAndPersistsChanges` | 触发并持久化变化 |
  | `TestSchedulerReschedulesFromHandler` | 回调里改期 |
  | `TestSchedulerSetClockStampsNewTimers` | 注入时钟后新建定时器的期限 |
  | `TestRemoveFromAHandlerStopsATimerDueInTheSameTick` | 回调里取消同一次 Tick 到期的节点 |
  | `TestChangeFromAHandlerPostponesATimerDueInTheSameTick` | 回调里推迟同一次 Tick 到期的节点 |
  | `TestFiringTimerExplicitRescheduleOverridesReturn` | 显式改期优先于返回值，含 typed 持久节点恢复 |
  | `TestFiringTimerOperationsComposeAcrossReentrantTicks` | 改期、取消、重入和 panic 收尾的组合 |
  | `TestOperationsOnEveryNodeStateDuringTick` | 操作 × 状态组合表 |
  | `TestHookOperationsOnEveryNodeStateItCanSee` | 钩子调用位置的组合表 |
  | `TestOnChangePanicDuringSettlementDoesNotReplay` | 收尾时钩子 panic 不重放 |

- [registration_test.go](../../../infra/base/timer/registration_test.go)：回调里创建的 typed 和 closure 定时器保留调用时的期限。payload 在调用返回前复制，调用方之后复用缓冲不影响持久化。`TestHandlerThatArmsAChildAndReschedulesItselfUsesCallTime` 核对回调里同时新建子定时器和显式改期自己时，两者都按调用时刻定期限。
- [bench_test.go](../../../infra/base/timer/bench_test.go)：基准。堆里常驻 1 万个定时器，每次 Tick 触发 100 个；另有 World 式重建加 Tick 的基准。

#### entitytimer

- [driver_test.go](../../../framework/nest/entitytimer/driver_test.go)：`TestDriverDeliversOnlyDueEntitiesOnce`、`TestDriverReportClearsInflightAndRedeliversWhenSilent`、`TestDriverDropsStaleReports`、`TestDriverNeverDeliversToAClosedOwner`、`TestDriverValidatesTheOwnerBeforeDelivering`、`TestDriverRetriesRefusedAdmission`、`TestDriverDeliversSimultaneousDeadlinesInIDOrder`、`TestDriverLoopWakesForAnEarlierDeadline`、`TestDriverConcurrentReportsClosesAndDeliveries`
- [host_test.go](../../../framework/nest/entitytimer/host_test.go)：`TestHostFiresAnOnlineDeadlineOnce`、`TestHostRearmsAPeriodicTimerByItsReturnValue`、`TestHostFiresAnOverdueTimerOnceAfterLoad`、`TestHostDoesNotReuseIDsAcrossReload`、`TestHostIndexesTheEarliestOfSeveralTimers`、`TestHostReportsBadHandlerRegistrationAtInit`
- [nest_test.go](../../../framework/nest/entitytimer/nest_test.go)：`TestHostReportsThroughNestTransactions`、`TestTickFiresAtTheMessagesFrozenBusinessTime`
- [wiring/entitytimer_test.go](../../../wiring/entitytimer/entitytimer_test.go)：`TestModBindsNestAndReadsTheFrozenBusinessTime`、`TestModRefusesADriverInstalledTwice`

#### heartbeat

- [driver_test.go](../../../gameplay/heartbeat/driver_test.go)：`TestTiersFireOnTheirPhaseOncePerPeriod`、`TestInflightBeatSkipsCountsAndWarnsAtALimitedRate`、`TestStalledBeatIsRedeliveredAndRunsOnce`、`TestSetPeriodMovesToTheNewTier`、`TestRegistrationsOfOneEntityAreDeliveredSeparately`、`TestInstanceChecksDropStaleBeats`、`TestStopWaitsForTheBatchAndDispatchesNothingAfter`、`TestConcurrentChangesStepsAndBeats`、`TestARemovedInstanceLeavesTheDriver`
- [nest_test.go](../../../gameplay/heartbeat/nest_test.go)：`TestBeatRunsUnderTheEntityLockInsideATransaction`、`TestBeatRunsInTheEntitysPool`、`TestStartStopFollowTheTransaction`、`TestBeatOfAnUnloadedInstanceDoesNotRunOnItsReplacement`、`TestFiftyThousandEntitiesSmoke`、`TestBeatNowIsTheMessagesFrozenBusinessTime`、`TestBeatsOnATimeDomainFollowItsRate`、`TestAClosedRegistrationFreesItsNameAndItsQueuedBeatDoesNotRun`、`TestCloseInsideATransactionIsImmediateAndIgnoresEarlierStarts`
- [remote_test.go](../../../gameplay/heartbeat/remote_test.go)：`TestRemoteHeartbeatFollowsOwnershipWithoutDoubleBeats`
- [wiring/heartbeat_test.go](../../../wiring/heartbeat/heartbeat_test.go)：`TestModBindsNestAndReadsTheFrozenBusinessTime`

#### 业务时间取自 ctx 与时间域

- [fctx/ctx_test.go](../../../infra/base/fctx/ctx_test.go)：`TestFrozenHoldsOneValuePerExecution`、`TestNowIsFrozenPerExecution`
- [actionflow/action_runner_test.go](../../../gameplay/actionflow/action_runner_test.go)：`TestDefaultNowIsTheExecutionsFrozenBusinessTime`
- [actionflow/behavior_test.go](../../../gameplay/actionflow/behavior_test.go)：`TestBehaviorDefaultNowIsTheExecutionsFrozenBusinessTime`、`TestBehaviorOnATimeDomainUsesDomainTime`
- [ai/controller_test.go](../../../gameplay/ai/controller_test.go)：`TestControllerDefaultNowIsTheExecutionsFrozenBusinessTime`
- [ai/beat_test.go](../../../gameplay/ai/beat_test.go)：`TestABeatControllerOnATimeDomainUsesDomainTime`
- [codegen/internal/nest/handler_contract_test.go](../../../codegen/internal/nest/handler_contract_test.go)：`TestBusinessTimeParametersAreFilledAtExecution`
- [awaitflow/await_test.go](../../../codegen/internal/entity/testdata/awaitflow/await_test.go)：`TestGeneratedDispatchFillsTheBusinessTimeAtExecution`，在生成出的代码上实跑。用 [awaitflow-runtime.sh](../../../codegen/scripts/awaitflow-runtime.sh) 运行。
- [roost_test.go](../../../codegen/internal/roost/roost_test.go)：`TestEndpointLeavesBusinessTimeToTheDispatch`，核对 endpoint 骨架把业务时间留给分发层填。
- [cmd/glsvet/clockhints_test.go](../../../cmd/glsvet/clockhints_test.go)：`TestClockHintsFlagBusinessClockReadsInNestHandlers`
- [timedomain_test.go](../../../gameplay/timedomain/timedomain_test.go)：`TestDomainTimeIsContinuousAcrossRateChanges`、`TestOneMessageReadsOneDomainTime`、`TestRateChangesFollowTheScenesTransaction`、`TestRateRange`、`TestMembersNeverSeeTheDomainGoBackwards`、`TestConcurrentRateChangesAndReads`
- [scene_test.go](../../../gameplay/timedomain/scene_test.go)：`TestSceneMembersActOnTheSceneTimeDomain`

#### movement

- [move_test.go](../../../gameplay/movement/move_test.go)：`TestAdvanceMovesBySpeedAndElapsedThenArrives`、`TestSkippedBeatsAreCoveredByOneElapsedAndFractionsAccumulate`、`TestANewMoveReplacesTheOldOne`、`TestMoveToStopsWhereTheTerrainBlocks`、`TestFollowTracksTheTargetUntilItIsGone`、`TestEnterAndLeaveTheScene`、`TestRefusedPositionHoldsOnBackpressureAndEndsOtherwise`、`TestMoveToStopsWhereTheSurfaceRefusesAStep`、`TestSurfaceSpeedScalesTheWalkAndAnUndefinedCellBlocks`、`TestANilSurfaceWalksExactlyLikeNoSurface`、`TestMoveOnATerrainWalkerFollowsTheLatestChunk`、`BenchmarkMoveAdvance`
- [nest_test.go](../../../gameplay/movement/nest_test.go)：`TestPositionChangesReachTheAOIOnlyWhenCommitted`、`TestEnterAndLeaveFollowTheTransaction`、`TestFacingIsSavedAndRolledBackLikeThePosition`、`TestRolledBackMoveToLeavesNothingRunning`、`TestRunnerIsTickedByTheHeartbeatAndStopsWhenIdle`、`TestMoveToActionIsDrivenByTheRunnerHeartbeatAndReplacedByTheNextOne`、`TestFollowActionEndsWhenTheTargetIsUnloaded`、`TestAMoveThatIsAlreadySettledEndsInStartWithoutAHeartbeat`、`TestFreezingTheMoveGroupPausesOrInterruptsTheMove`
- [shared_test.go](../../../gameplay/movement/shared_test.go)：`TestSharedRemoteEntityRefusesHeartbeatsAndResumesAfterLeavingSharedMode`
- [smoke_test.go](../../../gameplay/movement/smoke_test.go)：`TestSmokeThousandsOfEntitiesMoveOnTheirOwnHeartbeats`
- [example_test.go](../../../gameplay/movement/example_test.go)：`Example`
- [actionflow/heartbeat_test.go](../../../gameplay/actionflow/heartbeat_test.go)：`TestEachGroupBeatsAtItsCurrentActionsInterval`、`TestAGroupsBeatTicksOnlyThatGroupWithItsElapsed`、`TestAFrozenGroupStopsBeatingAndResumesOnRecover`、`TestABeatRunnerCanBeRebuiltOnTheSameHost`
- 动作抢占、行为销毁和重建：[actionflow/action_runner_test.go](../../../gameplay/actionflow/action_runner_test.go)、[behavior_test.go](../../../gameplay/actionflow/behavior_test.go)、[ai/beat_test.go](../../../gameplay/ai/beat_test.go) 里的 `TestThePreemptedGroupsQueueMovesWhenThePreemptorEnds`、`TestBehaviorOnDestroyEndsWhatIsRunning`、`TestABehaviorCanBeRebuiltOnTheSameHostAfterClose`、`TestABeatControllerCanBeRebuiltOnTheSameHost`

#### 技能与 Buff 的推进与驱动

- [skill/scheduler_test.go](../../../gameplay/skill/scheduler_test.go)：`TestTickClockFloorsAndRoundTrips`、`TestRuntimePendingFollowsCastsAndTasks`
- [skill/stepper_test.go](../../../gameplay/skill/stepper_test.go)：推进器层，覆盖手动驱动和定步长循环驱动。`TestStepperResultsDoNotDependOnDriverJitter`、`TestStepperOnAFixedStepLoopMatchesTheJitteredDriver`、`TestStepperJumpsPastTheCatchUpLimit`、`TestStepperCatchUpLimitScalesWithTheRate`、`TestStepperWakesWhileBusyAndSleepsAtTheIdlePoint`、`TestStepperNotifiesTheDriverByLevel`、`TestStepperConfig`
- [stepper_example_test.go](../../../gameplay/skill/stepper_example_test.go)：`ExampleStepper_fixedStepLoop`
- [combatcomponent/buff_stepper_test.go](../../../gameplay/skill/combatcomponent/buff_stepper_test.go)：不走心跳的 buff 驱动。`TestBuffsOnAFixedStepLoop`、`TestARolledBackBuffCostsANonTransactionalDriverOneStep`、`TestBuffsSteppedByHand`、`TestDriveBuffsConfig`、`TestCloseBuffDriverPutsANonHeartbeatDriverToSleep`
- [combatcomponent/runtime_beat_test.go](../../../gameplay/skill/combatcomponent/runtime_beat_test.go)：心跳适配层，直接调用拍回调。`TestRuntimeBeatResultsDoNotDependOnHeartbeatJitter`、`TestRuntimeBeatJumpsPastTheCatchUpLimit`、`TestRuntimeBeatRegistersWhileBusyAndStopsAtTheIdlePoint`
- [combatcomponent/beat_test.go](../../../gameplay/skill/combatcomponent/beat_test.go)：真实 Nest 加心跳驱动。走运行中驱动的用例经 `forEachBeatDelivery` 在 `dispatch` 和 `batch` 两种投递方式下各跑一遍。`TestTimedBuffsBeatUntilTheyExpire`、`TestBuffBeatExpiresExactlyAtTheDueTick`、`TestARolledBackBuffDoesNotStartTheBeat`、`TestLoadedExpiredBuffsAreClearedOnTheFirstBeat`、`TestPeriodicWorkKeepsTheBuffBeat`、`TestBuffsStopExpiringWhileTheSceneIsPaused`、`TestHandlerTicksFollowTheTimeDomain`、`TestRuntimeBeatPassesTheDomainRate`、`TestRuntimeBeatDrivesTheRuntimeOnTheRealHeartbeat`、`TestSetBuffDueTickAlignsTheBeat`、`TestABuffBeatCanBeRebuiltOnTheSameHost`、`TestARuntimeBeatCanBeRebuiltOnTheSameHost`、`TestAClosedBuffBeatStopsAndTheRebuiltOneTakesOver`

#### state

- [set_test.go](../../../gameplay/state/set_test.go)：`TestCatalogRefusesBadDeclarations`、`TestASourcedStateHoldsWhileAnySourceRemains`、`TestADerivedStateIsComputedAndNotifiedOnlyWhenItChanges`、`TestWatcherChangesAreNotifiedInTheNextRoundAndRunawayIsBounded`、`TestQueriesAndWatcherBundles`、`TestAPersistentStateCannotChangeOutsideATransaction`、`TestTheDaoPersistsOnlyPersistentStatesByName`
- [nest_test.go](../../../gameplay/state/nest_test.go)：`TestStatesFollowTheTransaction`、`TestGateFreezesActionGroupsWhileStatesHold`、`TestGateRealignsAfterARolledBackStateChange`、`TestGateAlignsWhenInstalledAndReleasesOnClose`、`TestAnUnlistedStateDaoRefusesChangesUnderRollbackState`
- [combatcomponent/state_bridge_test.go](../../../gameplay/skill/combatcomponent/state_bridge_test.go)：`TestEveryBuffMutatorNotifiesBoundStates`，分别核对 `RemoveBuff`、`SetBuffStacks`、`AdoptBuff` 都调用 `buffsChanged()` 通知绑定的状态。

</details>

## 6. 改动后的检查

| 改动范围 | 要跑的检查 |
| --- | --- |
| 单个包内 | 受影响包的测试 |
| 跨包行为变更 | 全仓测试 |
| 并发相关 | 再加 `-race` |
| 生成器相关 | 重新生成确认没有漂移，再跑正式消费工程（`sh codegen/scripts/awaitflow-runtime.sh`） |

容量承诺要有新的测量才能改。性能数字见[性能报告](../../performance/README.md)。

## 限制

### 业务日历与业务时间

- 业务重置时刻落在夏令时跳过的那一小时里时，当天的起点取跳变前还是跳变后不保证；需要确定的起点就别把重置时刻配在夏令时跳变的时段。
- glsvet 的业务时钟提示只看 Nest handler 函数体里的直接读取，不跟进 helper，也不认改名的变量或包装函数；经这些途径的现读不会被提示。
- `clock.SetSource` 改的是进程全局时钟，用到它的测试包不能 `t.Parallel`。

### 实体定时器

- 实体定时器离线期间错过多个周期，加载后只触发一次，框架不计算错过的次数；需要补算的业务用 `Fire.Overdue`、`Fire.Deadline` 和 `Fire.Now` 自己算。
- 实体定时器投递准入之后、消息执行之前实例被卸载时，Nest 会按普通消息冷加载这个实体，加载后补触发一次；删档的实体加载失败，不触发。
- 单个实体定时器 `Driver` 每轮最多检查 `BatchLimit` 个条目，轮间至少等 `BatchInterval`，缺省约每秒 12,800 条；到期更密或 Nest 准入跟不上时积压不会自己追回，`entitytimer.overdue_ms` 持续增长时调大这两个预算或分到更多 `Driver`。
- entitytimer 不接场景时间域，按实体定时器始终走业务时间。

### 心跳

- 心跳周期只能取 `Periods` 里的 10 个固定档位，其他周期返回 `ErrUnsupportedPeriod`；用 `PeriodAtMost` 把想要的间隔换成档位。
- 心跳驱动停顿后不补拍，回调次数会少于经过的格数；累计效果按 `Beat.Elapsed` 或实际时间差计算。
- 每个登记最多一拍在途，上一拍没执行完时下一拍会被跳过，跳过的次数在下一拍的 `Beat.Skipped` 里。
- Nest 在执行前丢掉的拍要等 `StallAfter`（缺省 10s，连续卡住时翻倍到最多 80s）才会重投，这段时间该登记不跳。
- 心跳只支持 memory、async、strict 三种持久级别，选 pipelined 等其他级别时 `Register` 返回 `ErrUnsupportedDurability`。
- 心跳的投递方式在第一次 `Start` 之后不能再改；`batch` 方式要求 Nest 客户端实现 `nest.TryBatchDispatcher`，只实现 `nest.Client` 的包装要显式设成 `dispatch`。
- Remote 托管实体处于共享模式时不能挂载心跳；共享窗口短于登记周期、期间没有到期的拍时，这个登记不会被停掉，回到独占后照常跳。心跳因共享模式被停掉后，实体回到独占也不会自动恢复，业务需要重新 `Start`。

### 动作、移动与状态

- ActionRunner 和 Behavior 的变更立即生效，不随事务回滚：handler 要先做完可能失败的校验与修改，最后一步再调用动作接口。
- 一拍的事务提交失败时，组件里的修改会回滚，但 runner 已经按 Tick 的结论推进，两者可能不一致。
- Remote 托管实体进入共享模式后，框架会停掉组、任务、AI 的心跳，组件不感知，动作留在 runner 里不推进；回到独占后不会自动恢复，业务要调 `Beat().Sync()`、用当前策略再调一次 `SetStrategy`，或 `Leave` + `Enter`。
- 共享模式下 `Sync` 仍挂不上心跳，会返回错误；新启动的移动等动作以失败结束，带 `SaveEvery` 的 `Enter` 挂不上 `"map.save"`，也返回错误。
- `MapBasic` 的快照在提交后、实体锁释放后才发布，比同一拍事务里的事件晚到；要等发布完成，给同一实体再发一条消息。
- 地面 `Surface` 在站立节点没有定义（地图外、块没装入）时一步不走，直接以 `Blocked` 结束。
- `rollback=state` 下，`StateDao` 没登记进实体的 `RangeDao` 时，改状态返回 `ErrRollbackNotCaptured`；要把它登记进 DaoManager。
- 在事务外改 `Persist` 状态会返回 `ErrNotInTransaction`。
- 回滚不触发状态通知，观察者要等下一次改动或 `Refresh` 才看到差值。
- AI 的事件缓冲满 `MaxEvents`（缺省 64）时丢最早的，本拍没被取走的事件随上下文丢弃。
- `ActionList` 没实现 `FrozenTimer` 时，计划步骤的时限在冻结期间照常计时。
- 换场景时要 Close 后重建 Behavior 和 AI Controller，不要用 `SetTimeDomain`，否则内部记录的时刻仍属于旧时间域。

### 场景时间域

- 场景改倍率后，发布之前就开始的成员消息仍按旧倍率算；之后的读数被已交出的最大域时间托住，与场景和客户端按公式算的值相差“发布延迟 × 倍率”，直到公式值追上为止，时停时会一直差这一点。
- `timedomain.Domain` 不随场景卸载、重载迁移，重载后的场景实例拿到的是新对象；成员换场景或换时间域时，按新域重建挂在上面的心跳驱动（见 §2G 的撤销与重建）。

### 技能与 Buff

- 定步长循环这类非事务驱动下，施加限时 buff 的事务回滚后，驱动会多醒一步才自己睡下。
- handler 里对技能 Runtime 的输入不随事务回滚，而心跳的启动会随回滚作废；把输入放在 handler 的最后一步，或者之后调一次 `Sync`。
- 发生过 `Jumps` 的区间里 Host 的 tick 被合并，回放要按同样的 tick 跳；`StepperStats` 和 Warn 日志会指出发生过跳跃。
- 输入落在哪个 tick 由输入的时刻决定（心跳下是 handler 开始执行时冻结的时刻），会随网络和排队变化；回放要记录输入的 tick（`RecordingHost` 记录带 tick 的 Host 调用），不要记录驱动的节奏。
- Remote 共享模式下不能挂技能或 buff 的心跳，`Start` 返回 `ErrHeartbeatRemoteShared`；工作会保留，之后 `Sync` 重试。
- `CloseBuffDriver` 和 `RuntimeBeat.Close` 立即生效、不随事务回滚；装新驱动不会自动通知，重建后有工作时要调一次 `SyncBuffDriver` / `Sync`。

### 生成代码的测试

- `codegen/internal/entity/testdata/awaitflow` 不在 `go test ./...` 里，只跑全仓测试覆盖不到生成代码的业务时间填充；改了生成器或业务时间的分发要单独跑 `sh codegen/scripts/awaitflow-runtime.sh`。
- `awaitflow-runtime.sh` 只比对生成器会写的文件，生成器已不再产出、目录里却还留着的旧文件不会被发现；生成器停产某个文件时，要自己把它从目录里删掉。
