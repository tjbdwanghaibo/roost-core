# activity_alliance

给联盟开活动。它把 [activity](../activity/README.md) 的活动引擎挂到 [alliance](../alliance/README.md) 模块已有的 `Alliance` 实体上，让每个联盟有一条自己的活动时间线。活动的阶段、循环和异步完成规则都沿用 activity，这里只讲联盟宿主多出来的部分。

```sh
roost module add activity_alliance
```

依赖 activity 和 alliance，安装时会一起装上，alliance 又会带上 bag。没有别的模块依赖它，也没有和其他模块的联动。

模块运行在已有的 `alliance` 服务进程里。安装器给这个服务追加 `configdata`、`manager` 两个 Mod 和 `activity_alliance` RPC，并把恢复扫描的 manager 登记进 `internal/service/alliance/managers.go`。它只补缺少的配置段，不覆盖联盟服务已有的文件和配置。联盟服务还没有 `managers.go` 时，按生成器的样子建一份。

## 开一个联盟活动

在 `configs/table/activity.csv` 里加一行 `scope` 为 `alliance` 的定义，然后运行 `roost generate`。下面这一行表示：联盟建成 1 分钟后开启，开一天，不循环。

```csv
id,version,scope,trigger,event,start_milli,delay_millis,warmup_millis,open_millis,repeat,period,max_cycles,until_milli,catchup,logic,disabled
1,1,alliance,created,,0,60000,0,86400000,none,0,0,0,queue,,false
```

这一行没有填 `logic`，是一个只有阶段的活动，不用写代码。联盟服务里的**恢复扫描**会在建盟之后激活它，并按期限推进到结束。各列的含义见 [activity](../activity/README.md) 的配置表说明。

## 用法

### 给活动加玩法

`logic` 列填一个名字，用 `activity.Register` 登记这个名字对应的 `Hooks`。登记代码要放在联盟服务进程会加载的包里。

回调拿到的 `Owner` 是 `*Alliance`。`Eligible` 读的是权威联盟实体的真实状态。

活动要用排行、邮件这类外部能力时，要把它们配在 `alliance` 服务上，因为回调跑在联盟服务进程里。

### 建盟后自动开活动

定义的 `trigger` 列填 `created`，`delay_millis` 列是建盟后多久开期。时间线锚在“建盟时间 + `delay_millis`”上，和哪一轮扫描扫到它无关。

建盟事务不会在同一笔里激活活动，激活要等下一轮恢复扫描，或者任何一次 `Pulse` / `Reconcile`。要求建盟瞬间就开启的活动，在联盟侧自己的建盟后续里调一次 `Pulse(ctx, target, "", 0)`。

### 用事件触发活动

联盟升级这类事实发生时，在产生这个事实的联盟 Nest 事务里上报事件。handler 的目标参数写 `view.AllianceEntity`：

```go
err := target.Activity().Reconcile("<事件名>", 0)
```

`createdAt` 传 0 时，组件自己读联盟的建盟时间。传非 0 值时用你传的值，不再读建盟时间，而且首次激活后锚点就冻结了。所以显式传值必须是毫秒，并且是真实的持久事实。

要用 `Host()` 上的方法时，先用 `activity.Of(target)` 取回组件。用 `Host()` 改过状态后调一次 `Rearm()`。

### 从别的服务查询和推进

调用方服务要在 `roost.yaml` 里声明 `uses_rpcs: [activity_alliance]`。安装器会给安装模块时的目标业务服务加上，别的服务要自己加。然后取生成的 RPC 客户端：

```go
activities, ok := app.Lookup[activity_alliance.AllianceActivities](registry, activity_alliance.CapabilityName)
target, err := rpcalliance.AllianceTarget(allianceID) // 联盟的完整实体号
views, err := activities.Pulse(ctx, target, "", 0)
```

`activity_alliance` 是 `internal/rpc/activity_alliance` 包，`rpcalliance` 是 alliance 模块的 `internal/rpc/alliance` 包。

`event` 为空表示查询并对账。`event` 非空时，它必须来自已经验证过的业务事实。

**这组 RPC 只面向可信服务器，不校验成员资格和操作权限。** 给玩家用时，game 侧要写自己的端点：先验证这名玩家是这个联盟的成员、有资格操作，再调 `Pulse`。不要把客户端声称的事件直接转发。

### 记录玩家的参与资格

玩家参加联盟活动时，在 `Player` 事务里把 `Pulse` 返回的快照记下来。活动组件同时挂在 Player 和 Alliance 上，所以这个 handler 的目标参数写 `view.IActivityEntity`，并在 `//roost:nest` 上写明 `target=Player`：

```go
c, err := activity.Of(target)
if err != nil {
	return err
}
err = c.Host().JoinShared(snapshot, now)
```

快照必须来自服务端授权的查询，而且那一期正处于 `Open`，否则返回 `activity.ErrClosed`。它只在玩家身上记参与资格，不创建个人活动，也不改联盟的时间线。实际贡献和领奖时，仍要向联盟服务核对期次和成员资格。

### 确认异步初始化或结算

`Hooks.Enter` 在 `Initializing` 或 `Settling` 阶段返回 `pending=true` 后，这一期会停在原阶段，直到有人确认。后台工作做完后，用当时的 `Token` 调：

```go
err := activities.Complete(ctx, target, token)
```

登记了 `Hooks.Resume` 时不用自己调。恢复扫描每次扫到这个联盟都会调 `Resume`，它返回 `done=true` 后扫描用原 `Token` 确认。`Resume` 可能被重复调用，外部副作用要做成幂等的。

### 换一个创建事实

`created` 触发默认以建盟时间为锚点。想换成别的事实（例如“首次满 10 人”的时间），改 `game/entities/alliance/activity.go` 里的 `ActivityCreatedAt()`。它要返回毫秒，没有事实时返回 0。

### 给别的 Remote 实体挂活动

想给另一个已有的 Remote 实体（例如城市、赛区）挂活动时，可以照这个模块写。它是“给已有的 Remote 实体追加活动宿主”所需的最少文件：

| 文件 | 内容 |
| --- | --- |
| `game/entities/alliance/activity.go` | 宿主方法 `ActivityScope()`、`ActivityCreatedAt()` |
| `game/handler/alliance_activity_pulse.go`、`alliance_activity_complete.go` | 两个 Nest handler |
| `internal/rpc/activity_alliance/` | RPC 接口、服务实现，以及在就绪点把扫描交给 `activity.ScanHost` 的 Mod |
| `game/managers/alliance_activity_scan.go` | 发布 `ScanHost` 的 manager，登记进宿主服务 |

实体本身不存在、需要新建时，参考 [activity_world](../activity_world/README.md)。

## 接口

模块没有客户端协议。

### 服务间 RPC

接口 `AllianceActivities` 在 `internal/rpc/activity_alliance/activity_alliance.go`，能力名 `rpc.activity_alliance`。请求按目标联盟路由到拥有它的联盟服务实例。

| 方法 | 作用 |
| --- | --- |
| `Pulse(ctx, target int64, event string, createdAt int64) (views []Snapshot, err error)` | 对账并推进，返回这个联盟的全部活动快照 |
| `Complete(ctx, target int64, token Token) (err error)` | 确认某一期的异步初始化或结算已经完成 |

`target` 是联盟的完整实体号。`Snapshot`、`Token` 是 `activity` 包同名类型的别名。

服务实现是 `internal/rpc/activity_alliance/service.go` 的 `Service`，有 `CheckRoute`、`Pulse`、`Complete` 三个方法。`Pulse` 和 `Complete` 都先核对目标种类和 Remote 所有权，通过后才进 Nest。

### 组件

安装器把 activity 的共用组件挂到 `Alliance` 上，字段是 `activity *activity.Component`，标记 `comp:"activity.CompTypeActivity"`。它和 Player 用同一个类型号，本模块不另外分配。

在联盟实体的 Nest 事务里调用：

| 方法 | 作用 |
| --- | --- |
| `Activity().Reconcile(event string, createdAt int64) error` | 按当前配置激活符合条件的定义、推进阶段，再更新期限 |
| `Activity().Rearm() error` | 用 `Host()` 改过状态后调用，重新计算期限 |
| `activity.Of(target)` | 取回组件，再用 `.Host()` 拿状态机入口 |

宿主方法：

| 方法 | 来源 | 作用 |
| --- | --- | --- |
| `ActivityBook()` | 生成器 | 交出 `AllianceDao.ActivityAlliance` |
| `ActivityScope()` | `game/entities/alliance/activity.go` | 返回 `"alliance"` |
| `ActivityCreatedAt()` | 同上 | 返回建盟时间，单位毫秒。没建成或已解散的联盟（没有盟主）返回 0 |

建盟时间在 `AllianceDao.CreatedAtUnix` 里以秒落库，`ActivityCreatedAt()` 乘 1000 换成毫秒。

### Nest handler

两个 handler 都在 `game/handler/`，持久化方式用缺省的 async。

| handler | 作用 |
| --- | --- |
| `handlerAllianceActivityPulse` | 调 `Reconcile(event, createdAt)`，返回全部快照 |
| `handlerAllianceActivityComplete` | 调 `Host().Complete(token, now)`，再 `Rearm()` |

### 恢复扫描的 manager

`game/managers/alliance_activity_scan.go` 的 `NewAllianceActivityScan()` 返回扫描的 manager，登记在 `alliance` 服务的 `internal/service/alliance/managers.go` 里，写法是 `gamemanagers.NewAllianceActivityScan()`。这一行由安装器代加。

manager 启动时发布 `activity.ScanHost`，能力名是 `activity.ScanCapability("alliance")`。RPC Mod 依赖 manager Mod，它注册完 RPC 之后把扫描交给 `ScanHost`。取不到 `ScanHost` 时服务启动失败，所以不要删掉 `managers.go` 里那一行。

停机时 manager 取消在途调用，并在停机期限内等它们返回。活动的期限存在联盟的 DAO 里，重启后扫描从头再扫一遍。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `AllianceDao.ActivityAlliance`（类型 `ActivityBook`） | 联盟活动的权威状态，追加在联盟主 DAO 上 | 是 | 否 |

这个字段也不进入 game 侧的联盟只读镜像。

## 配置

模块没有自己的配置表。活动定义写在 activity 的 `configs/table/activity.csv` 里，`scope` 列填 `alliance`。表里没有联盟活动时，模块什么都不做。

## 错误码

| 码 | 含义 |
| --- | --- |
| `activity_alliance_request_invalid` | RPC 请求无法解码或不合法。对应 `ErrRequestInvalid`，由生成的 RPC 代码使用 |

其他拒绝沿用 `activity` 包的错误值。例如目标不是联盟实体时，`Service.CheckRoute` 返回 `activity.ErrRule`。

## 日志

日志都在 `internal/rpc/activity_alliance/service.go` 里，级别是 Debug，提交返回之后才写。

| 时机 | 消息 | 字段 |
| --- | --- | --- |
| 带事件的 `Pulse` 成功 | `activity: trigger confirmed` | `owner_entity_id`、`scope`、`event`、`activities` |
| `Complete` 成功 | `activity: completion confirmed` | `owner_entity_id`、`scope`、`definition`、`generation`、`cycle`、`phase`、`flow_version` |

空事件的 `Pulse`（恢复扫描用的就是它）不记日志。

## 推进和一致性

Remote 实体不能挂本地持久定时器，所以联盟活动的期限存在 `ActivityBook` 里，由联盟服务进程里的恢复扫描推进。扫描每秒至多处理一页 128 个联盟，8 个调用并行，每次调用预算 5 秒。

所有推进都在联盟实体自己的 Nest 事务里，和联盟的其他写入共用同一个单写者。所有权迁移后，旧实例的调用会被拒绝。

入盟、退盟、成员所在的 game 变动，都不会重开或重置联盟的活动时间线。game 侧的联盟镜像不参与推进。

## 测试

```sh
roost module verify activity_alliance
```

模块自带的用例在离线环境下运行：Nest、生成的 DAO 与组件、handler 和 Remote 准入检查使用真实代码，Remote 所有权和存储提交使用内存实现。

要在真实的 Mongo、NATS、etcd、Redis 上验证联盟迁移和崩溃恢复，可运行 [scripts/test-activity-real.sh](../../scripts/test-activity-real.sh)。需要设置 `ROOST_DATAENGINE_IT_MONGO_URI`（MongoDB 副本集）、`ROOST_DATAENGINE_IT_NATS_URL` 和 `ACTIVITY_REAL_OUT`（输出目录的绝对路径），并确保 `etcd` 和 `redis-server` 在 `PATH` 中。

## 限制

- 没有客户端协议，阶段变化也不会主动推送给 game 或成员；需要在 game 侧自建端点查询并转发。
- RPC 不校验成员资格和操作权限，game 侧端点必须在转发前完成校验。
- 成员贡献归属、退盟后能否领奖等业务规则由工程自行实现。
- `created` 活动默认靠恢复扫描激活；若 `delay_millis` 和 `warmup_millis` 都为 0 且希望建盟即开，请在建盟后续主动调一次 `Pulse(ctx, target, "", 0)`。
- 建盟时间按秒落库，`created` 锚点存在 1 秒内向下取整误差。
- 已解散联盟不再新激活 `created` 定义，但已激活的时间线仍会被扫描推进到结束，业务需自行决定是否清理。
- 恢复扫描不保证准点，联盟数量大时单轮耗时会拉长；玩法写入前必须调 `CheckOpen` 按冻结期限拦截过期请求。
- 每个联盟至多 128 个定义号、每次推进至多 32 个动作（沿用 activity 上限）；幂等确认日志可能重复，不能当资产流水使用。
- 大规模联盟并发写入、长时间运行与带真实发奖副作用的恢复扫描延迟，上线前请按实际规模压测。
