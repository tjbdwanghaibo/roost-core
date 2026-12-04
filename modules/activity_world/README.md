# activity_world

给全服或一个服务器组开活动。活动状态放在 `ActivityWorld` 实体上，由独立的 `activity_world` 服务进程写入。多个 game 进程查询同一个逻辑号，看到的是同一条活动时间线。阶段、循环和异步完成的规则全部沿用 [activity](../activity/README.md)，本模块只提供宿主实体、服务间接口和后台推进。

```sh
roost module add activity_world
```

依赖 activity，安装时会一起装上。安装还会新建一个业务服务 `activity_world`，它需要 Mongo、Redis、NATS 和 etcd。没有别的模块依赖它，它和其他模块也没有联动。

模块不带客户端协议，也不带任何具体活动。给玩家看的入口和活动内容由你来写。

## 做一个全服活动

1. 在 `configs/table/activity_scope.csv` 里登记逻辑区服。`bootstrap_sid` 填首次承载它的 `activity_world` 实例的 SID，`created_at` 填真实开服时间，单位是 Unix 毫秒。

   ```csv
   id,bootstrap_sid,created_at
   1,4100,1767225600000
   ```

2. 在 `configs/table/activity.csv` 里加一行 `scope` 为 `world` 的定义，然后运行 `roost generate`。下面这行表示从开服时间起开放 7 天，逻辑名是 `launch_week`。各列的含义见 [activity](../activity/README.md)。

   ```csv
   id,version,scope,trigger,event,start_milli,delay_millis,warmup_millis,open_millis,repeat,period,max_cycles,until_milli,catchup,logic,disabled
   1,1,world,created,,0,0,0,604800000,none,0,0,0,queue,launch_week,false
   ```

3. 用 `activity.Register` 登记活动逻辑。这段代码要放在 `activity_world` 进程会加载的包里。只被 game 进程加载的话，`activity_world` 进程找不到这段逻辑，活动推进不了。回调拿到的 `Owner` 是 `*ActivityWorld`。

   ```go
   func init() {
   	activity.Register("launch_week", activity.Hooks{
   		Enter: func(c activity.Context) (bool, error) {
   			// 每进入一个阶段调用一次，在 ActivityWorld 的事务里
   			return false, nil
   		},
   	})
   }
   ```

4. 在 game 侧写自己的端点，把活动状态给到玩家。做法见下一节。

## 从 game 查询和推进活动

调用方通过生成的 RPC 客户端访问 `activity_world` 服务。接口是 `WorldActivities`，能力名 `rpc.activity_world`。

```go
import (
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"

	host "<工程模块路径>/game/entities/activity_world"
	worldrpc "<工程模块路径>/internal/rpc/activity_world"
)

worlds, ok := app.Lookup[worldrpc.WorldActivities](registry, worldrpc.CapabilityName)
target, err := entity.BuildEntityID(scopeID, host.EntityKindActivityWorld)
views, err := worlds.Pulse(ctx, target, "", 0)
```

`target` 是 `ActivityWorld` 的完整实体号，由逻辑号和实体种类 `EntityKindActivityWorld` 拼成。调用会按它路由到当前拥有这个实体的实例。

安装器已经给装模块的那个业务服务写好了 `uses_rpcs: [activity_world]`。别的服务要调用时，在 `roost.yaml` 里给它也声明 `uses_rpcs: [activity_world]`，再运行 `roost project sync`。调用方还要有 `remote_entity` 或 `remote_mirror` 这两个 Mod 之一，否则 `roost generate` 会拒绝，并给出要运行的命令。

### 给玩家看全服活动

写一个自己的端点。先校验玩家所在的区服和资格，再调 `Pulse(ctx, target, "", 0)` 取快照，转成你自己的协议发给客户端。`event` 为空表示只查询和对账，重复调用是安全的。

### 用业务事件触发活动

活动定义用 `Trigger=event` 时，在事件发生后调 `Pulse(ctx, target, "<事件名>", 0)`。事件必须来自服务端已经验证过的业务事实，不要把客户端自报的事件直接转发过来。

### 记录玩家的参与资格

玩家参加全服活动时，在 `Player` 事务里把快照记到玩家身上：

```go
c, err := activity.Of(target) // target 是已锁住的 Player
if err != nil {
	return err
}
return c.Host().JoinShared(snapshot, fctx.NowMilli())
```

`snapshot` 用刚从 `Pulse` 取回的那一份。`JoinShared` 只记参与资格，贡献和领奖时仍要向 `ActivityWorld` 核对期次。

### 确认异步初始化或结算

`Hooks.Enter` 在 `Initializing` 或 `Settling` 阶段返回 `pending=true` 时，这一期会停在原地等确认。两种确认方式：

- 登记 `Hooks.Resume`。后台扫描会在事务之外调它，返回 `done=true` 后自动用原 `Token` 调 `Complete`。`Resume` 可能被重复调用，外部副作用要做成幂等。
- 自己的后台流程做完后，调 `Complete(ctx, target, token)`。

全服活动要调排行或邮件时，给 `activity_world` 服务配置对应的 `uses`，在 `Hooks.Resume` 里做外部调用。只配在 game 服务上不够，执行回调的是 `activity_world` 进程。

## 服务间接口

接口定义在 `internal/rpc/activity_world/activity_world.go`，实现是同目录 `service.go` 里的 `Service`。

| 方法 | 作用 |
| --- | --- |
| `Pulse(ctx, target int64, event string, createdAt int64) (views []Snapshot, err error)` | 对账并推进，返回全部活动快照。`event` 为空是查询与对账，非空是上报一个业务事件。`createdAt` 传 0 时用实体上已存的开服时间 |
| `Complete(ctx, target int64, token Token) (err error)` | 确认某一期的异步初始化或结算已经完成 |

`Snapshot` 和 `Token` 是 `activity` 包同名类型的别名。

`Service` 另有一个 `CheckRoute(ctx, target)`。`Pulse` 和 `Complete` 每次都先调它，核对目标是不是 `ActivityWorld`、当前实例是不是它的所有者，通过后才进 Nest。所有权换到别的实例后，旧实例上的调用会在这里和 Remote 提交准入处被拒绝。

所有推进都在 `ActivityWorld` 实体自己的 Nest 事务里完成。同一时刻只有拥有它的那个实例能写。

## Nest handler

三个 handler 在 `game/handler/` 下，都用默认的 async 持久化级别。参数类型是 `view.ActivityWorldEntity`，需要 `Host()` 时经 `activity.Of(target)` 取回组件。

| handler | 生成的 Sender | 作用 |
| --- | --- | --- |
| `handlerWorldActivityInit` | `Sync_WorldActivityInit(ctx, target, createdAt)` | 记下创建时间并做首次对账。服务启动建档时调用 |
| `handlerWorldActivityPulse` | `Sync_WorldActivityPulse(ctx, target, event, createdAt)` | `Pulse` 背后的事务 |
| `handlerWorldActivityComplete` | `Sync_WorldActivityComplete(ctx, target, token)` | `Complete` 背后的事务 |

这些 Sender 只在 `activity_world` 进程里用。别的服务走 `WorldActivities` 接口，它会先做所有权检查。

## 实体和数据

`ActivityWorld` 定义在 `game/entities/activity_world/entity.go`。它是 Remote 托管实体，归 `activity_world` 服务，启动时预加载。它的唯一号是逻辑区服号或服务器组号，和进程 SID 无关。

实体上挂的是 activity 的共用组件，字段写法是 `activity *activity.Component`，标记 `comp:"activity.CompTypeActivity"`，和 Player 用同一个类型号。`Activity()` 返回 `view.Activity`。

宿主方法有三个：

| 方法 | 来源 | 返回 |
| --- | --- | --- |
| `ActivityBook()` | 生成器生成 | `ActivityWorldDao.ActivityWorld` |
| `ActivityScope()` | `game/entities/activity_world/activity.go` 手写 | `"world"` |
| `ActivityCreatedAt()` | 同上 | `ActivityWorldDao.CreatedAt`，还没初始化时是 0 |

DAO 是 `ActivityWorldDao`，集合 `activity_world`，定义在 `db/def/activity_world.go`：

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `CreatedAt` | 开服时间，Unix 毫秒 | 是 | 否 |
| `ActivityWorld`（类型 `ActivityBook`） | 活动的权威状态 | 是 | 否 |

## 配置表

逻辑区服表 `activity_scope`，列定义在 `configs/schema/activity_scope.go`，数据在 `configs/table/activity_scope.csv`，默认只有表头。

| 列 | CSV 列名 | 含义 | 约束 |
| --- | --- | --- | --- |
| `ID` | `id` | 逻辑区服号或服务器组号。定下来就不要再换 | 必填，唯一，不小于 1 |
| `BootstrapSID` | `bootstrap_sid` | 由哪个 `activity_world` 实例首次建档 | 不小于 1 |
| `CreatedAt` | `created_at` | 真实开服时间，Unix 毫秒 | 不小于 1 |

活动定义仍然写在 activity 的 `configs/table/activity.csv` 里，`Scope` 列填 `world`。

## activity_world 服务

服务定义在 `internal/service/activity_world/service.go`，带这些 Mod：`configdata`、`dataengine`、`etcd`、`manager`、`mongo`、`nats`、`nest`、`redis`、`remote_entity`。

服务启动时，`internal/rpc/activity_world/mod.go` 里的 RPC Mod 按固定顺序做三件事：

1. 建档。读 `activity_scope` 表，只处理 `BootstrapSID` 等于本实例 SID 的行：没有实体就创建，然后调 `handlerWorldActivityInit` 写入创建时间。任何一行失败，服务启动失败。
2. 在总线上注册 RPC handler。
3. 开始恢复扫描。

恢复扫描是一个后台 **manager**，由 `game/managers/world_activity_scan.go` 的 `NewWorldActivityScan` 提供。安装器已经把 `gamemanagers.NewWorldActivityScan()` 登记进 `internal/service/activity_world/managers.go`。manager 在 Start 里发布 `activity.ScanHost`，能力名是 `activity.ScanCapability("world")`。RPC Mod 在第 3 步按这个能力名取到它，把扫描交给它运行。manager 的通用约定见[业务模块](../README.md)里的“后台循环：manager”一节。

扫描的节奏是每秒至多一页 128 个实体，8 个并行调用，每次调用预算 5 秒。每次调用先做一次空事件的 `Pulse`，再对 `pending` 的活动调 `Hooks.Resume`。停机时 manager 会取消在途调用，并在停机期限内等它们返回。

## 错误码

| 码或错误值 | 含义 |
| --- | --- |
| `activity_world_request_invalid`（`ErrRequestInvalid`） | RPC 请求无法解码或不合法，由生成的 RPC 代码返回 |
| `activity.ErrRule` | 目标不是 `ActivityWorld` 实体。建档时创建时间不是正数或晚于当前时间 |
| `activity.ErrStale` | 建档时传入的创建时间和已经存下的不一致 |

引擎自身的其他拒绝仍然是 `activity` 包的错误值，见 [activity](../activity/README.md)。

## 日志

日志在 `internal/rpc/activity_world/service.go` 里，都是 Debug 级别，事务提交返回之后才写。

| 时机 | 消息 | 字段 |
| --- | --- | --- |
| 带事件的 `Pulse` 成功 | `activity: trigger confirmed` | `owner_entity_id`、`scope`、`event`、`activities` |
| `Complete` 成功 | `activity: completion confirmed` | `owner_entity_id`、`scope`、`definition`、`generation`、`cycle`、`phase`、`flow_version` |

空事件的 `Pulse` 不记日志，恢复扫描每秒都在调它。

## 给别的共享实体挂活动

城市、赛区这类共享实体想要自己的活动时，照本模块写一个新宿主，需要五样东西：

1. 一个实现 `activity.Owner` 的实体，手写 `ActivityScope()` 和 `ActivityCreatedAt()`。
2. 实体上的活动组件字段，标记 `comp:"activity.CompTypeActivity"`。
3. 三个 Nest handler：初始化、推进、确认。
4. 一个 RPC Mod，在建完档、注册完 handler 之后把扫描交给 `activity.ScanHost`。
5. 一个发布 `ScanHost` 的 manager，在模块清单的 `services.<服务>.managers` 里登记到那个服务。

## 测试

```sh
roost module verify activity_world
```

模块自带的用例在离线环境下运行：Nest、生成的 DAO 与组件、handler 和 Remote 准入检查使用真实代码，Remote 所有权和存储提交使用内存实现。用例装载自带的空 `activity`、`activity_scope` 表，不读工程的 `configs/data`，添加自定义活动和逻辑号后仍可照常运行。

要在真实的 Mongo、Redis、NATS 和 etcd 上验证迁移与崩溃恢复，可在框架仓库运行 [scripts/test-activity-real.sh](../../scripts/test-activity-real.sh)。需要设置 `ROOST_DATAENGINE_IT_MONGO_URI`（MongoDB 副本集）、`ROOST_DATAENGINE_IT_NATS_URL` 和 `ACTIVITY_REAL_OUT`（输出目录的绝对路径），并确保本机已安装 `etcd` 和 `redis-server`。

## 限制

- 没有客户端协议，也不向 game 推送阶段变化；game 需自建端点校验区服和玩家资格后调 `Pulse` 转发，不能把可信 RPC 直接暴露给客户端。
- 阶段推进依赖权威服务扫描（只扫本实例拥有的实体），不保证准点；玩法写入前必须调 `CheckOpen` 按冻结期限拦截过期请求。
- 带事件的 `Pulse` 重发是否去重取决于 `Eligible` 和 `Enter`，需按实体真实状态做幂等判断。
- 开服时间写入后不可修改，`activity_scope` 里的 `CreatedAt` 若与已存值不符或晚于当前时间会导致启动失败；逻辑区服迁移时应更新 `BootstrapSID`，不要换新逻辑号。
- 排行、邮件等外部依赖要配在 `activity_world` 服务上；不要打乱 `internal/rpc/activity_world/mod.go` 中“建档 → 注册 RPC → 开启扫描”的启动顺序，也不要删掉 `managers.go` 的扫描登记行。
- 每个宿主至多 128 个定义号、每次推进至多 32 个动作（沿用 activity 上限）；幂等确认日志可能重复，不能当资产流水使用。
- 依赖的 activity 模块会给 `PlayerDao` 增加一个顶层字段，若已达 DAO 64 个顶层字段上限，需先合并已有字段。
- 长时间运行、跨机部署以及带真实奖励外部副作用时的扫描延迟，上线前请按实际实体规模和依赖耗时压测。
