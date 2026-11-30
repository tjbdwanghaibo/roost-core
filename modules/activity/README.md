# activity

活动的生命周期引擎。它只管一个活动什么时候开、什么时候关、现在处于哪个阶段，并在阶段切换时调用你登记的回调。玩法和奖励由你写在回调里。

活动有预热、开启、结算这些阶段，需要循环排期、条件解锁，或者要等后台结算完成时，用它。只需要“某个时间段开放一个入口”、没有结算的简单开关用不着它，直接读配置表判断时间就够了。

```sh
roost module add activity
```

不依赖别的模块。工程要有 `nest`、`configdata` 两个 Mod 和 `config` 特性，缺 `configdata` 时安装器会代为加上。个人持久定时器也由安装器接入。实体必须叫 `Player`。

本模块装的是挂在 `Player` 上的**个人活动**，以及三种宿主共用的引擎。全服或服务器组活动另装 [activity_world](../activity_world/README.md)，联盟活动另装 [activity_alliance](../activity_alliance/README.md)。这两个模块依赖它，装它们时会把它一起装上。三种宿主挂的是同一个 `activity.Component`，用同一个类型号 `activity.CompTypeActivity`。

配置表默认只有表头，装完不会自动开启任何活动。

## 做一个活动

下面做一个“升到 20 级后解锁、开放 7 天”的个人活动。

1. 在 `configs/table/activity.csv` 加一行定义，`logic` 填一个名字，然后运行 `roost generate`。

   ```csv
   id,version,scope,trigger,event,start_milli,delay_millis,warmup_millis,open_millis,repeat,period,max_cycles,until_milli,catchup,logic,disabled
   1,1,player,event,profile.level_up,0,0,0,604800000,none,0,1,0,queue,growth20,false
   ```

2. 在工程自己的文件里登记这个名字对应的逻辑，例如 `game/components/activity/activity_growth.go`。要用别的组件时，通过 `game/view` 的小接口拿，不要 import 实体包。

   ```go
   func init() {
       activity.Register("growth20", activity.Hooks{
           Eligible: func(owner entity.IThreadSafeEntity, event string) bool {
               p, ok := owner.(view.ProfileHolder)
               return ok && event == "profile.level_up" && p.Profile().Level() >= 20
           },
           Enter: func(c activity.Context) (bool, error) {
               // 只改本次 Nest 已锁住实体的 DAO，或登记可靠 effect。
               // 返回 true 只用于 Initializing / Settling，表示等待后台业务完成。
               return false, nil
           },
       })
   }
   ```

3. 在玩法 handler 里，改自己的玩法数据之前先确认这一期还开着。handler 的目标参数写 `view.IActivityEntity`，`//roost:nest` 标记上写 `target=Player`。

   ```go
   c, err := activity.Of(target)
   if err != nil {
       return err
   }
   views, err := c.Host().Views()
   if err != nil {
       return err
   }
   for _, v := range views {
       if v.Token.Definition != 1 {
           continue
       }
       if err := c.Host().CheckOpen(v.Token, fctx.NowMilli()); err != nil {
           return err
       }
       // 通过之后再改自己的玩法数据
   }
   ```

这个例子要同时装 `profile`：升级会自动上报 `profile.level_up`，升级、`Eligible` 判断和活动激活在同一笔 `Player` 事务里，提交被拒绝时一起回滚。由别的事件解锁的活动，定义里写 `trigger=event`，在产生事件的那笔 `Player` 事务里自己调 `target.Activity().Reconcile("<事件名>", 0)`。

## 阶段与流程

一期活动按固定顺序走五个**阶段**。每进入一个阶段，引擎调用一次 `Hooks.Enter`。

| 阶段 | `Phase` 值 | 进入后的含义 |
| --- | --- | --- |
| `Initializing` | 1 | 冻结定义、时间锚点和期次，准备业务状态。可以等后台工作完成 |
| `Warmup` | 2 | 等待开启时间。预热为 0 时在同一笔事务里继续推进 |
| `Open` | 3 | 允许业务按规则操作。实际操作前必须先调 `CheckOpen` |
| `Settling` | 4 | 关闭新行为，完成本期业务。可以等异步结算 |
| `Ended` | 5 | 本期完成，保存终态水位。循环活动按固定排期创建下一期 |

报名、分组、比赛这类子步骤用**流程**（`Flow`）表达，例如 `Open` 阶段里的 `registration`。不要扩充阶段枚举。

- 用 `MoveFlow(token, Flow{Name, Due}, now)` 切换流程，只能在 `Warmup` 和 `Open` 阶段调用。
- `Due` 为 0 表示等可信事件来推进。非零表示一个持久期限，必须晚于当前时刻、早于本阶段结束。到期时引擎调用 `Hooks.Flow`，回调返回下一个流程和期限。
- 流程名最长 64 字节。
- 设了期限却没有登记 `Flow` 回调时，到期推进会返回 `ErrRule`。
- 阶段改变会清掉旧流程，流程版本归零。

一期活动的身份由“定义、范围、宿主、代际、期次”组成。`Token` 在此之上还带阶段和流程版本。宿主号是逻辑实体号，和当前进程的 SID 无关。迟到的旧期、旧流程、旧代际请求因为 `Token` 对不上，会被 `ErrStale` 拒绝。

阶段只会向前走。业务时钟回拨不会重开已经关闭的阶段，也不会延长期限。

## 配置活动定义

列定义在 `configs/schema/activity.go`（表 `activity`，结构 `Activity`），数据在 `configs/table/activity.csv`。CSV 列名是字段名的蛇形写法，见上面的表头。

| 字段 | 约束 |
| --- | --- |
| `ID` | 1 到 128，不回收 |
| `Version` | 至少为 1。规则变化时提升 |
| `Scope` | `player`、`world`、`alliance` |
| `Trigger` | `fixed` 用 `StartMilli`。`created` 用宿主持久的创建时间。`event` 只响应实时事件。`event_history` 还允许用本宿主已持久的首次事件时间补激活 |
| `Event` | 事件名。`event` 和 `event_history` 必填 |
| `StartMilli` | `fixed` 的开始时间，Unix 毫秒，必须大于 0 |
| `DelayMillis` | 非 `fixed` 触发时，从事实时间起延后多久开期，不超过 366 天。`fixed` 必须为 0 |
| `WarmupMillis` | 预热时长，可以为 0，不超过 366 天 |
| `OpenMillis` | 开启时长，必须大于 0，不超过 366 天 |
| `Repeat` | `none`、`interval`、`daily`、`weekly` |
| `Period` | `none` 填 0。`interval` 是毫秒，不小于预热加开启，不超过 366 天。`daily` 是日数，`weekly` 是周数，取 1 到 366 |
| `MaxCycles` | 最多几期，0 表示不限。`none` 时只能是 0 或 1 |
| `UntilMilli` | 整体结束时间，0 表示不限 |
| `Catchup` | `queue` 保留每一期的责任。`skip_empty` 跳过已经完整过期的期次，只允许 `Logic` 为空的纯展示活动 |
| `Logic` | `activity.Register` 登记的名字。两种事件触发都必填，登记的逻辑要有 `Eligible`，`event_history` 还要有 `LookupFact`。留空是纯阶段活动 |
| `Disabled` | 不再创建新实例。已激活的实例继续按冻结的规则走 |

`Logic` 填了却没有登记时，引擎拒绝激活和推进，返回 `ErrRule`。

### 排期规则

- 活动激活时，配置行、业务时区和日界一起冻结进记录。之后热更配置不会改已经生效的时间线。要改规则就提升 `Version`，已激活的序列继续用旧规则。业务时区和日界的配置见[时间与定时器](../../docs/framework/guide/10-time.md)。
- 首次解锁持久生效，重复事件不会重置时间。
- `daily` 和 `weekly` 按业务日历排期。`fixed` 触发时，`StartMilli` 必须落在业务日界上。其他触发方式从“事实时间加 `DelayMillis`”之后的第一个业务日界开期，恰好落在日界时就用那一刻。
- 每周活动从首期锚点起每 N 周重复。想固定在周一，就配置一个落在周一的固定锚点。
- 日历按日期计算，跨夏令时的一天不等于 24 小时。
- `UntilMilli` 会把最后一期截短。截短之后只和实际存在的下一期检查重叠，真的重叠时报 `ErrRule`。
- 非 `fixed` 触发的宿主，如果按事实时间、延迟、日历对齐和预热算出的首期开启时刻已经到了 `UntilMilli`，引擎只跳过这个定义，不影响首次登录和其他活动。事实时间在有效窗口内的宿主即使对账来得晚，也照常补期。
- `queue` 会保留旧期没做完的结算。后续期次仍按固定排期，不会因为结算晚而整体后移。

## 写活动逻辑

用 `activity.Register(name string, hooks activity.Hooks)` 把一段逻辑登记到 `Logic` 列引用的名字上。只在进程启动时的 `init` 里登记，重名或空名会 panic。登记代码要在实际拥有该实体的服务进程里加载。

| 回调 | 调用时机 | 要求 |
| --- | --- | --- |
| `Eligible func(owner entity.IThreadSafeEntity, event string) bool` | 激活前判断解锁条件 | 在宿主实体的事务里调用，读实体的真实状态 |
| `LookupFact func(owner entity.IThreadSafeEntity, event string) (at int64, found bool, err error)` | 只在 `event_history` 的首次激活时 | 在同一把锁内只读当前宿主持久的首次事件时间，单位 Unix 毫秒。不做 I/O |
| `Enter func(Context) (pending bool, err error)` | 每进入一个阶段调用一次 | 在宿主实体的事务里。只能改本次已锁住实体的 DAO，或登记可靠 effect。`pending=true` 只允许在 `Initializing` 和 `Settling`。返回错误时整笔事务回滚 |
| `Flow func(Context) (Flow, error)` | 自定义流程的期限到了 | 在事务里，返回下一个流程 |
| `Resume func(context.Context, *app.Registry, Snapshot) (bool, error)` | 在事务之外继续 `pending` 的工作 | 可以做 I/O。可能被重复调用，外部副作用必须幂等 |

`Enter` 和 `Flow` 拿到的 `Context` 带着 `Owner`、`Snapshot` 和 `Now`。`Owner` 是当前权威实体，可以断言成你自己的 `Player`、`Alliance` 或 `ActivityWorld`。外部副作用用 `Context.Key("<动作名>")` 作幂等键，它由范围、宿主、定义、代际、期次、阶段、流程版本和动作名拼成。

状态机和时间计算在 `game/components/activity/engine.go`、`rules.go`，三种宿主共用。玩法都放在登记的 `Hooks` 里，这两个文件不建议改。

### 等后台工作完成

初始化或结算需要等后台完成时，让 `Enter` 返回 `pending=true`，同时把要做的事写下来：冻结的任务、名单，或者可靠意图。

`pending` 不会因为时间到了而自动确认，必须有人调 `Complete`。有两种做法：

- 你自己的可靠完成入口在工作做完后调 `Sync_ActivityComplete`，带上原来的 `Token`。
- 登记 `Resume`。`activity.ResumePending` 在事务之外调用它，返回 `done=true` 之后引擎用原 `Token` 调 `Complete`。

没有登记 `Resume` 时，`pending` 会一直保留，等第一种做法来确认。

`Resume` 会因为超时、进程退出、属主迁移或者 `Complete` 失败而重入。所有外部写入都要用稳定的键，已经冻结的奖励不要从实时数据重算。

### 追溯首次事件

普通的 `event` 触发只认实时事件。如果宿主早就满足条件，只是当时还没有这个活动，可以用 `event_history`：定义里写 `Trigger=event_history`，逻辑里同时登记 `Eligible` 和 `LookupFact`。两处都选用才会追溯，用同一个 `Logic` 的普通 `event` 定义不受影响。

下面的例子绑定 `Scope=player, Event=created, Logic=first_enter_history`。同时装了 `enter` 时，首次初始化会在 `Player` 事务里发布这个实时事件，`PlayerDao.Enter` 保存它的原始毫秒。只想按建档时间排期的话，用更简单的 `created` 触发就行。这个例子演示的是其他带有持久首次时间的业务事件怎样接入。

```go
activity.Register("first_enter_history", activity.Hooks{
    Eligible: func(owner entity.IThreadSafeEntity, event string) bool {
        _, ok := owner.(view.PlayerEntity)
        return ok && event == "created" // 业务有额外资格条件时在这里检查
    },
    LookupFact: func(owner entity.IThreadSafeEntity, event string) (int64, bool, error) {
        p, ok := owner.(view.PlayerEntity)
        if !ok || event != "created" {
            return 0, false, fmt.Errorf("unexpected first-enter owner/event: %T/%q", owner, event)
        }
        first := p.Dao().GetEnter()
        return first.GetFirstAt(), first.GetInitialized(), nil
    },
})
```

引擎按下面的规则使用 `LookupFact`：

- 已有记录时不再查。重放、配置热更、事实后来变化，都不会重查或挪动锚点。
- `LookupFact` 收到的是定义绑定的事件名，和触发这次对账的事件无关。
- 匹配的实时事件和历史时间同时存在时，取较早的那个。只有实时事件时用实时触发的时刻。`Reconcile` 的 `createdAt` 参数不参与。
- 普通查看不带实时事件。这时没有历史就不写实例，也不记“查过没有”，下一次还会再查。
- `LookupFact` 只读已经加载的宿主 DAO，返回的必须是这个事件首次发生的时间。当前状态、最近更新时间和客户端时间都不能用。
- `found=true` 时时间必须是正数，并且不晚于服务端当前时刻。时间非法、缺少 `LookupFact` 或读取出错时，错误交给 Nest 回滚，这次对账里其他定义的写入也不提交。引擎不会退回去用实时时间或当前时间。
- 选定的时间照样要经过延迟、业务日界、预热和总截止。来得晚的记录即使已经到了结算期，也只按冻结的规则和推进预算处理，不会默认补发奖励。
- `Reopen` 开启的是新代际，需要匹配的可信事件和那一代的事实时间，不会重用第一代的历史时间。

三种宿主都走这条路径。`ActivityWorld` 有持久的 `ActivityWorldDao.CreatedAt`，联盟有持久的建盟时间，它们的 `ActivityCreatedAt()` 只能证明创建。玩家等级、联盟人数这类没有持久首达时间的条件，只能用实时的 `event`，不要拿建档时间或另一个宿主的时间代替。

## 在业务代码里调用

### 已经持有 Player 锁

handler 的目标参数写 `view.IActivityEntity`，并在 `//roost:nest` 上写 `target=Player`。活动组件也挂在 `ActivityWorld` 和 `Alliance` 上，不写 `target=` 就对应不到唯一的实体。

```go
err := target.Activity().Reconcile("<事件名>", 0)
```

要用 `Host` 的方法时，通过 `activity.Of(target)` 取回组件：

```go
c, err := activity.Of(target)
if err != nil {
    return err
}
views, err := c.Host().Views()
```

直接用 `Host` 改过状态之后，调一次 `c.Rearm()` 重新计算唤醒期限。

### 没有持有 Player 锁

用生成的 Sender。目标是完整实体号，用 `entity.BuildEntityID(玩家号, player.EntityKindPlayer)` 从玩家号换算。

```go
views, err := syncsender.NewActivityEventSender(client).Sync_ActivityEvent(ctx, target, event, createdAt)
err = syncsender.NewActivityCompleteSender(client).Sync_ActivityComplete(ctx, target, token)
```

这两个入口只给可信的服务端代码用，客户端调不到。

### 重开一个已经结束的活动

运营要手动重开时调 `Host().Reopen`，`nextGeneration` 传旧代际加 1，之后调 `Rearm()`。只有彻底结束的序列才能重开，否则返回 `ErrStale`。用同一个代际重复请求，返回的是现有实例。配置变更不会自动重开活动。

### 让玩家参加共享活动

个人活动存在 `Player` 上，两个玩家在不同时间解锁就有各自的锚点。联盟活动存在联盟的权威实体上，入盟退盟不会重置它。全服活动存在 `ActivityWorld` 上。

玩家参加全服或联盟活动时，在 `Player` 事务里调 `Host().JoinShared(shared, now)`。它只在 `Participation` 里记一条资格，不创建个人定时器，也不改共享活动的时间线。`shared` 必须来自服务端授权的查询，并且那一期正处于 `Open`。实际贡献和领奖时，仍然要向权威宿主核对期次和成员资格。

## 接口

### 客户端协议

| 协议 | 请求 | 应答 | 说明 |
| --- | --- | --- | --- |
| `ActivityView` | `ActivityViewRequest{}`，没有字段 | `ActivityViewResponse{Code, Reason, Activities}` | 查询自己的个人活动。查询时按当前配置对账并推进一次 |

`Activities` 是 `ActivityState` 列表，每项的字段是 `Definition`、`Generation`、`Cycle`、`Phase`、`Flow`、`FlowVersion`、`Start`、`OpenAt`、`CloseAt`、`Pending`、`Version`。协议定义在 `protocol/def/activity_view.go`，端点是 `game/controllers/activity.go` 的 `HandleActivityView`。目标玩家取自登录会话。

### 组件方法

`target.Activity()` 返回 `view.Activity`：

| 方法 | 作用 |
| --- | --- |
| `Reconcile(event string, createdAt int64) error` | 按当前配置激活符合条件的定义，推进阶段，再更新唤醒期限。`createdAt` 传 0 时用宿主的 `ActivityCreatedAt()` |
| `Rearm() error` | 重新计算唤醒期限 |
| `OnDeadline(fire entitytimer.Fire) time.Duration` | 定时器到期回调，由宿主的定时器组件调用 |

`activity.Of(holder)` 返回 `*activity.Component`，它多一个 `Host() activity.Host`。`Host` 和 `Views` 带着本包的类型，进不了 `game/view`，所以要经 `activity.Of` 使用。

### Host 方法

`activity.Host` 是一次调用用的状态机入口，都在宿主实体的 Nest 事务里调用。

| 方法 | 作用 |
| --- | --- |
| `Activate(d Definition, event string, factTime, now int64) (Snapshot, error)` | 激活一个定义。已经有记录时直接返回现有快照 |
| `Reopen(d Definition, event string, factTime, now, nextGeneration int64) (Snapshot, error)` | 以新代际重开一个已经彻底结束的序列 |
| `Reconcile(definitions []Definition, event string, createdAt, now int64) error` | 对一组定义逐个尝试激活，然后推进 |
| `Advance(now int64) error` | 推进阶段和流程，每次最多 32 个动作 |
| `Complete(token Token, now int64) error` | 确认 `pending` 的初始化或结算已经完成 |
| `CheckOpen(token Token, now int64) error` | 业务修改前的准入检查，不在开启期内返回 `ErrClosed` |
| `MoveFlow(token Token, next Flow, now int64) error` | 切换自定义流程 |
| `JoinShared(shared Snapshot, now int64) error` | 记一条共享活动的参与资格 |
| `Views() ([]Snapshot, error)` | 全部活动的只读快照，按定义号排序 |
| `NextDeadline(now int64) (int64, error)` | 宿主下一次应该被唤醒的时刻，没有则为 0 |

### Nest handler 和 Sender

三个 handler 在 `game/handler/` 下，标记都是 `//roost:nest rollback=undo target=Player`，持久级别用默认的 async。

| handler | Sender 调用 | 作用 |
| --- | --- | --- |
| `handlerActivityEvent` | `Sync_ActivityEvent(ctx, 完整实体号, event, createdAt)`，返回 `[]activity.Snapshot` | 可信业务入口。上报一个事件，返回全部活动快照 |
| `handlerActivityComplete` | `Sync_ActivityComplete(ctx, 完整实体号, token)` | 确认某一期的异步初始化或结算已经完成 |
| `handlerActivityView` | 无，由协议端点调用 | `ActivityView` 协议背后的事务 |

### 包级函数

都在 `game/components/activity/` 下。

| 函数 | 作用 |
| --- | --- |
| `Register(name string, hooks Hooks)` | 登记活动逻辑 |
| `Of(holder view.ActivityHolder) (*Component, error)` | 取回实体上的活动组件 |
| `Definitions(scope string) ([]Definition, error)` | 读配置表里这个范围的定义并校验 |
| `Validate(d Definition) error` | 校验一条定义 |
| `ResumePending(ctx, registry, views, complete) error` | 在事务之外继续未完成的异步工作。一个活动失败不影响其他活动，错误汇总返回 |
| `StartDriver(owned, kind, advance) *Driver` | 给 Remote 宿主用的恢复扫描 |
| `NewScanHost() *ScanHost`、`ScanCapability(scope string) app.ModName` | 恢复扫描的宿主和它在 Registry 里的能力名 |
| `CoordinatorKey(token Token) (coordinator.Key, error)` | 把一期活动的一个阶段映射到框架跨服汇聚服务的窗口键 |
| `NewComponent` | 三种宿主共用的组件工厂 |

`PlayerCreatedAt` 是一个包级变量，类型 `func(view.PlayerEntity) int64`，用来告诉组件 `Player` 的创建时间。装了 `enter` 时由联动文件设置。没有设置时 `Player` 的 `ActivityCreatedAt()` 返回 0。

### 类型和常量

| 名字 | 内容 |
| --- | --- |
| `Token` | 一期活动在某个阶段、某个流程版本的完整身份：`Definition`、`Scope`、`Owner`、`Generation`、`Cycle`、`Phase`、`FlowVersion`。必须完整带回 |
| `Snapshot` | 一期活动的只读快照：`Token`、`Version`、`Logic`、`Start`、`OpenAt`、`CloseAt`、`Pending`、`Flow`、`FlowDue`、`CompletedThrough` |
| `Context` | 回调参数：`Owner`、`Snapshot`、`Now`，方法 `Key(action string) string` |
| `Flow` | `Name`、`Due` |
| `Phase` | 常量 `Initializing`、`Warmup`、`Open`、`Settling`、`Ended` |
| `Definition` | 配置表行 `schema.Activity` 的别名 |
| `MaxDefinitions` | 128 |
| `AdvanceBudget` | 32 |

### 让别的实体当宿主

在实体结构体里挂上组件字段，标签写 `comp:"activity.CompTypeActivity"`。宿主要满足 `activity.Owner`，也就是 `entity.IThreadSafeEntity` 加 `view.ActivityHolder`：

| 方法 | 谁来写 |
| --- | --- |
| `Activity() view.Activity` | 生成器 |
| `ActivityBook() *db.ActivityBook` | DAO 里只有一个 `ActivityBook` 字段时由生成器写 |
| `ActivityScope() string` | 每种实体手写，返回 `"player"`、`"world"` 或 `"alliance"` |
| `ActivityCreatedAt() int64` | 每种实体手写，返回持久的创建时间。没有创建事实时返回 0 |

`Player` 的后两个方法在 `game/entities/player/activity.go`。有本地持久定时器的宿主再实现 `ArmActivityDeadline(at time.Time) int64` 和 `CancelActivityDeadline(id int64)`，把组件算出的期限接到实体定时器上。目前只有 `Player` 实现了这一对，在 `game/entities/player/activity_timers.go`。

### 错误

模块不定义错误码。引擎返回的是包级错误值，经协议端点返回给客户端时是框架的内部错误码。

| 错误值 | 含义 |
| --- | --- |
| `ErrRule` | 规则非法，或者 `Logic` 没有登记 |
| `ErrStale` | 期次、流程或代际已经过时 |
| `ErrClosed` | 不在开启阶段 |
| `ErrDenied` | 解锁条件不满足 |
| `ErrCapacity` | 参与资格已满 |
| `ErrScanHostClosed` | 扫描宿主已经停止，不再接受新的扫描 |

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Activity`（`ActivityBook`） | 个人活动实例和参加共享活动的资格 | 是 | 否。客户端只能通过 `ActivityView` 看到 |

`ActivityBook` 定义在 `db/def/activity.go`：

| 字段 | 内容 |
| --- | --- |
| `Records` | 定义号到 `ActivityRecord`。每条含冻结的规则、代际、期次、阶段、流程和各个时间点 |
| `Participation` | 参加共享活动的资格，最多 128 条 |
| `TimerID` | 宿主唯一的活动定时器节点号 |
| `NextDue` | 下一次唤醒时刻。Remote 宿主的恢复扫描读它 |
| `Cursor` | 让推进预算在各定义之间轮转的游标 |

一个 `Player` 的所有活动共用一个持久定时器，类型是 `ActivityDeadline`。

## 推进与恢复

阶段游标、流程、定时器节点，以及你在回调里对本实体的修改，在同一笔 Nest 事务里一起提交或回滚。`Enter` 返回的错误不会被吞掉。

个人活动靠三件事推进：`Player` 的持久定时器、进入游戏时的对账、`ActivityView` 查询。它只在持有这名 `Player` 的进程里推进，换服后沿用同一份已持久化的数据。

每个宿主每次推进最多做 32 个阶段或流程动作，在各定义之间轮转。没做完的至少延后 1 秒继续。

定时器回调没有 error 返回值。适配层把错误以 panic 交给 Nest，由 Nest 回滚阶段、业务修改和定时器删除。不要把它改成吞掉错误后返回，否则失败的初始化或结算会永久丢失唤醒。

全服和联盟宿主是 Remote 实体，生成器不允许给 Remote 实体挂本地持久定时器。它们把期限存在 `NextDue` 里，由权威服务扫描自己拥有的实体来推进。扫描由宿主模块的 manager 启停：manager 发布 `ScanHost`，RPC Mod 在就绪后把扫描交给它，做法见 [modules/README](../README.md) 里讲 manager 的一节。关闭时先取消再等在途调用返回，超时之后可以再调一次 `Close` 接着等。

## 和其他模块配合

- 装了 enter：
  - 首次建档时，组件上的 `OnEnterFirst`（`//roost:listen priority=40`）监听 `event.EnterFirst`，在建档事务里以建档时间激活 `created` 触发的活动。
  - `Player` 的创建时间接到 `PlayerDao.Enter` 的首次进入时间上。
  - 每次进入游戏，`gamelogin.OnEntered("activity", …)` 登记的钩子在事务外对账一次，再调 `ResumePending`。钩子拿到的是会话里的玩家号，会先换成完整实体号再发 `Sync_ActivityEvent` 和 `Sync_ActivityComplete`。钩子失败只记日志，下一次进入再来。
- 装了 profile：组件上的 `OnProfileLevelUp`（`//roost:listen priority=40`）监听 `event.ProfileLevelUp`，在升级的同一笔事务里上报事件 `profile.level_up`。
- 装了 leaderboard：多一个 `activity.Board(token)`，按“范围、宿主、定义、代际”给出一张独立的榜，期次作为赛季。分数应该来自已经成功提交的业务事实。结算前先冻结榜单和奖单，不要每次重试都重新读可变的排名再发奖。
- 装了 mailbox：多一个 `activity.SendReward(ctx, mailer, token, action, letter)`。它用“实例身份、动作、收件人”生成稳定的发件键，所以重试不会重复发件。只能用 `Settling` 阶段的 `Token`，只能在事务之外调用，`action` 长度 1 到 64 字节。所有持久奖单都确认送达之后才能 `Complete`。
- 跨服汇聚：`activity.CoordinatorKey(token)` 把一期活动的一个阶段对应到框架 `service/activity` 的汇聚窗口。汇聚服务要你自己部署，窗口也要你自己开。用不到跨服汇聚的活动可以忽略它。

权威服务要调用排行、邮件或汇聚服务时，要给实际发起调用的那个服务配置对应的 `uses`，并在那个服务里登记业务钩子。只在 game 服务装了客户端，联盟或全服进程并不会跟着有这项能力。

## 日志

个人活动的 `pending` 经 `ResumePending` 确认完成时，记一条 Info 日志 `activity: completion confirmed`，带 `player_id`、`definition`、`generation`、`cycle`、`phase`、`flow_version`。日志在 `Complete` 提交返回之后才写。确认是幂等的，这条日志可能重复，不能当资产流水用。定时推进不记日志。

## 限制

- **阶段名不是写权限**。改玩法数据之前必须先调 `CheckOpen(token, now)`。它按冻结的期限判断，到期消息还在排队时也会拒绝过期动作。
- 个人活动是惰性恢复的。玩家离线期间不保证准点推进或结算，要到定时器触发、进入游戏或查询时才补上。需要离线准点时，自己提供可靠的后台驱动。
- 全服和联盟的扫描不是准点保证。权威服务每秒最多扫一页 128 个宿主，8 个并行调用，每次调用预算 5 秒。实体多或者依赖慢时推进会延后，业务要靠 `CheckOpen` 按冻结期限拒绝过期请求。
- 定义号只能是 1 到 128，不回收。每个宿主最多 128 条共享参与资格，满了返回 `ErrCapacity`，不会挤掉旧资格。
- 预热和开启时长各不超过 366 天。
- `pending` 不会自动确认。没人调 `Complete`，这一期就停在初始化或结算阶段。
- 已激活的活动不跟随配置热更。`Disabled` 只阻止创建新实例。无限循环的规则不会因为热更而结束。要让循环有终点，在定义首次激活之前写好 `MaxCycles` 或 `UntilMilli`。
- 不保留历史。每个定义只留当前一期和已完成期次的水位。历史成绩和领奖凭据要自己存。
- 模块不含任何具体活动。奖励、任务、排行、兑换逻辑都由你写。活动列表的名称、图标、文案这类展示配置也不在这里。
- 没有推送。阶段变化要客户端自己查 `ActivityView`，或者由业务另行通知。
- 客户端不能上报“我已满足条件”。解锁条件只能由服务端在事务里读实体的真实状态。
- 没装 `enter` 时，`Player` 没有持久的创建时间，`created` 触发的活动不会激活。要用就由业务提供真实的创建时间，不要拿每次登录的时间代替。
- 排行、邮件、跨服汇聚只是可以组合的接口。奖单要业务自己冻结，发奖要业务自己做到幂等。退盟之后的贡献和奖励归谁，也由业务决定。
- 安装器只把模块接到名为 `Player` 的实体上。协议、自带 handler 和联动不会跟着组件到别的实体，别的宿主要自己接线。
- 一个 DAO 最多 64 个顶层字段，本模块会给 `PlayerDao` 追加一个 `Activity` 字段。`PlayerDao` 已经有 64 个字段时生成会被拒绝，需要先把已有字段收进嵌套结构体。
- 长时间运行、容量、真实的奖励回调都没有测试覆盖。宿主很多时扫描会延后多少，要按你自己的规模压测。

## 测试

```sh
roost module verify activity
```

模块自带的用例是离线的：使用真实的 Nest 引擎、生成的 DAO 和实体定时器，提交器是替身。

要在真实依赖上跑一遍，用 [scripts/test-activity-real.sh](../../scripts/test-activity-real.sh)。它需要本机有 `etcd` 和 `redis-server`，并且设置好 `ROOST_DATAENGINE_IT_MONGO_URI`（MongoDB 副本集）、`ROOST_DATAENGINE_IT_NATS_URL` 和 `ACTIVITY_REAL_OUT`（存放日志的绝对路径）：

```sh
ACTIVITY_REAL_OUT=/abs/path/out bash scripts/test-activity-real.sh
```

这个脚本只跑一个事件触发的周期，检查个人活动在换服和进程被强杀重启之后继续推进，以及全服、联盟宿主的属主迁移和恢复扫描。
