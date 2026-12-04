# combat

两名玩家各自同意后互相施放技能的双人 PVP 战斗。技能由框架的技能运行时（`gameplay/skill` 的 Runtime）执行，技能内容是工程里的 JSON 文件。模块负责同意、会话绑定、冷却、延迟伤害、控制状态和整场的事务回滚，适合决斗、切磋这类“两个人、一场会话”的玩法。

```sh
roost module add combat
```

依赖 [actor](../actor/README.md)、[attribute](../attribute/README.md)、[skillbook](../skillbook/README.md)，安装时会一起装上，attribute 又会带上 profile。没有别的模块依赖它。服务要有 `nest`、`heartbeat` 两个 Mod。

开打之前，双方要已经站进同一个空间（actor 的 `Body.Enter`）。这一步通常由 [scene](../scene/README.md) 完成，所以一般还要装 scene。

## 打一场

客户端按下面的顺序发协议：

1. 双方各发一次 `CombatReady{Sequence, Ready: true}`，表示同意。
2. 任意一方发 `CombatCast{Sequence, PeerID, SkillID}`。双方第一次施法成功时绑定成一场会话。
3. 延迟伤害和 Buff 到期由服务端后台推进。想马上拿到最新结果，就发 `CombatStep{Sequence, PeerID}`。
4. 发 `CombatLeave{Sequence, PeerID}` 投降并结束会话。

`SkillID` 用自带的四个技能之一，比如 `skill.<工程名>.combat.strike`。每名玩家的 `Sequence` 从 1 开始，每次请求加 1。

## 客户端协议

协议定义在 `protocol/def/`，端点在 `game/controllers/combat.go`。操作者取自登录会话，时刻由服务端提供，请求里都不用带。

| 协议 | 请求字段 | 作用 | 端点 |
| --- | --- | --- | --- |
| `CombatReady` | `Sequence`、`Ready` | 同意或取消同意参加双人战斗 | `HandleCombatReady` |
| `CombatCast` | `Sequence`、`PeerID`、`SkillID` | 对对手施放一个技能 | `HandleCombatCast` |
| `CombatStep` | `Sequence`、`PeerID` | 把这场战斗推进到服务端当前时刻，结算延迟伤害，让 Buff 到期 | `HandleCombatStep` |
| `CombatLeave` | `Sequence`、`PeerID` | 投降并结束会话 | `HandleCombatLeave` |

`PeerID` 是对手的原始玩家号。

四个应答的字段相同：

| 字段 | 含义 |
| --- | --- |
| `Code`、`Reason` | 业务错误码和原因，成功时 `Code` 为 0 |
| `Sequence` | 这次请求的序号 |
| `CastID` | 这次施法的编号，不是施法时为 0 |
| `Health`、`Alive` | 自己的生命和是否存活 |
| `PeerHealth`、`PeerAlive` | 对手的生命和是否存活 |
| `Pending` | 还有没结算的施法或没到期的 Buff |
| `Ended` | 这次操作之后会话已经结束 |

`CombatReady` 的应答里没有对手，`PeerHealth`、`PeerAlive`、`Ended` 保持零值。

## 会话规则

### 请求序号

四个协议共用每名玩家的一个 `Sequence`，从 1 开始，跨会话单调递增。服务端只缓存最近一次的结果：

- 序号是上一个加 1：正常执行。
- 序号和最近一次相同，参数也相同：返回原来的回执，不会重复造成伤害。
- 序号和最近一次相同，参数不同：答 `combat_conflict`。
- 其他情况，包括更旧的序号：答 `combat_sequence`。

### 同意和绑定

第一次同意时，模块按玩家当前的最大生命初始化战斗生命。双方都同意、在同一个空间、距离不超过 `CombatRange`、都存活，施法才会通过。第一次施法成功就把两人绑定成一场会话，绑定期间第三人对其中任何一方施法都答 `combat_busy`。

已经在会话里时再发 `CombatReady` 也答 `combat_busy`，所以不能靠重复同意在战斗中回血。

### 结束

会话在两种情况下结束：有人发 `CombatLeave`，或者推进时发现双方不在同一个有效空间。

结束时双方恢复到各自已确认的最大生命，护盾清零，控制状态、冷却、进行中的施法和延迟任务都清掉，同意也清掉。要再打，双方得重新发 `CombatReady`。

一方死亡不会自动结束会话。死亡状态一直保留到会话结束，这期间施法答 `combat_dead`。

### 位置和属性什么时候生效

移动和换装带来的位置、属性变化，在下一拍才进入战斗。同一拍内输入变了，新的施法答 `combat_skill`，等下一拍再发。技能里按“施法开始”取过快照的属性，不会被之后的换装改写。

距离只在施法准入时检查。施法后在同一个空间里走远，延迟伤害仍然会命中。

### 自动推进

会话里有没结算的施法或 Buff 时，心跳每 200 毫秒在提交之后把“推进这一场”投进一个有界队列。一个后台 worker 从队列里取出来，发起双实体事务调用 `handlerCombatTick`。队列容量 128，每场会话同时最多排 1 项。失败或队满时等下一拍重试。

### 事务

一次操作只在当次 Nest 事务里解析并锁住两名参与者。运行时检查点、宿主状态、双方的 `CombatDAO` 和公开投影一起提交，或者一起撤销。提交被拒时，冷却不会被消耗，延迟伤害不会漏掉，控制状态也不会留下。

## 自带技能和常量

四个技能文件在 `game/modules/skills/` 下，冷却都是 20 拍。

| 技能号 | 文件 | 效果 |
| --- | --- | --- |
| `skill.<工程名>.combat.strike` | `combat_strike.json` | 立即造成伤害 |
| `skill.<工程名>.combat.bolt` | `combat_bolt.json` | 延迟 4 拍后造成伤害 |
| `skill.<工程名>.combat.stun` | `combat_stun.json` | 给对手加持续 20 拍的眩晕。眩晕期间不能移动，也不能施法 |
| `skill.<工程名>.combat.silence` | `combat_silence.json` | 给对手加持续 20 拍的沉默。沉默期间不能施法 |

伤害量读施法者的 `ability_power`，模块把它设成玩家的攻击值。

| 常量 | 值 | 位置 | 含义 |
| --- | --- | --- | --- |
| `CombatRange` | 5000 | `game/components/combat/combat.go` | 施法准入距离 |
| `CombatClock` | 1 拍 = 50 毫秒 | `game/components/combat/combat.go` | 战斗时钟 |
| `CombatRuntimeMaxBytes` | 512 KiB | `game/components/combat/combat.go` | 运行时检查点上限 |
| `MaxHostBytes` | 256 KiB | `game/modules/combat/host.go` | 宿主检查点上限 |

## 服务端接口

工程里有两个都叫 `combat` 的包。组件在 `game/components/combat`，运行期入口和技能宿主在 `game/modules/combat`。

### 组件方法

组件在 `game/components/combat/combat.go`，类型号 `combat.CompTypeCombat` 和工厂登记也在这个文件里。调用这些方法时，要已经持有双方的锁。

| 方法 | 作用 |
| --- | --- |
| `Ready(seq int64, ready bool) (CombatResult, error)` | 同意或取消同意 |
| `Cast(peer *Component, seq int64, skillID string, now time.Time) (CombatResult, error)` | 对 `peer` 施放技能 |
| `Step(peer *Component, seq int64, now time.Time) (CombatResult, error)` | 把会话推进到 `now` |
| `Leave(peer *Component, seq int64) (CombatResult, error)` | 投降并结束会话 |
| `Tick(peer *Component, epoch uint64, now time.Time) error` | 后台推进。`epoch` 和当前会话的代际不一致时什么都不做 |
| `Core() *combatcomponent.CombatComponent` | 框架的战斗组件，给持锁的可信业务只读 |
| `Input() Input` | 下一拍的外部输入：场景号、坐标、最大生命、攻击 |

handler 的参数写 `view.ICombatEntity`。`view.Combat` 接口里只有 `ID`、`Input`、`Ready`。`Cast`、`Step`、`Leave`、`Tick`、`Core` 要用到对手的具体组件，先用 `combat.Of(target)` 取回组件再调：

```go
c, err := combat.Of(source)
if err != nil {
	return nil, err
}
other, err := combat.Of(peer)
if err != nil {
	return nil, err
}
r, err := c.Cast(other, request.Sequence, request.SkillID, fctx.Now())
```

### Nest handler 和 Sender

handler 在 `game/handler/`。标记只写了 `rollback=undo`，durability 用缺省的 async。

| handler | 实体 | 生成的 Sender 方法 |
| --- | --- | --- |
| `handlerCombatReady` | 单实体 | `Sync_CombatReady` |
| `handlerCombatCast` | 双实体 | `MultiSync_CombatCast` |
| `handlerCombatStep` | 双实体 | `MultiSync_CombatStep` |
| `handlerCombatLeave` | 双实体 | `MultiSync_CombatLeave` |
| `handlerCombatTick` | 双实体 | 没有协议，只给本服的后台驱动调用 |

服务端要替玩家发起操作时，用生成的 Sender。两个实体号是施法者和对手的完整实体号：

```go
out, err := syncsender.NewCombatCastSender(client).MultiSync_CombatCast(ctx, casterEntityID, peerEntityID, &pb.CombatCastRequest{Sequence: seq, SkillID: skillID})
```

代发的操作和客户端请求共用同一个序号。

### 读战斗状态

别的模块或业务代码持锁时读 `owner.Dao().GetCombat()`。`GetOpponent() != 0` 表示正在战斗，生命和是否存活也在这里。

### 运行期函数

这些函数在 `game/modules/combat` 包里。

| 函数 | 作用 |
| --- | --- |
| `combat.Start(registry *app.Registry) (func(context.Context) error, error)` | 运行期入口，启动后台 worker，返回停机函数。由生成的 bootstrap 自动接线 |
| `combat.Queue(owner, peer int64, epoch uint64) bool` | 把一场会话的推进投进后台队列。只传实体号和会话代际 |
| `combat.Program(id string) (*skill.Program, error)` | 按技能号取编译好的技能 |
| `combat.Resolver() (skill.ProgramResolver, error)` | 恢复运行时检查点用的技能解析器 |
| `combat.Environment() skill.CompileEnvironment` | 技能编译环境 |
| `combat.FailedDeliveries() uint64` | 后台推进失败的累计次数 |
| `combat.NewHost(raw []byte, ps []Participant, environment skill.CompileEnvironment) (*Host, error)` | 构造技能宿主，把技能运行时限制在当次事务已锁住的两名参与者之内 |

`Host`、`Participant`、`Input` 三个类型在 `game/modules/combat/host.go`。`combat.Start` 要求 Nest 客户端支持 `RequestMultiSettled`，不支持时启动失败。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Combat`（`CombatState`） | 公开投影和同意绑定：`Initialized`、`Ready`、`Opponent`、`Health`、`MaxHealth`、`Shield`、`Alive`、`Rooted`、`Silenced` | 是 | 是，下发给本人 |
| `PlayerDao.CombatPrivate`（`CombatPrivateState`） | 最近一次请求的回执（`Sequence`、`Kind`、`Skill`、`Target`、`Reply`）和会话代际 `Epoch`。两人中实体号较小的一方另存整场的 `Runtime` 和 `Host` 检查点 | 是 | 否 |
| 附加 DAO `CombatDAO`（字段 `combatState`） | 生命、护盾、Buff 的唯一权威 | 是，和 `PlayerDao` 一起加载和提交 | 客户端读 `Combat` 里的投影 |

两个状态结构体定义在 `db/def/combat.go`，`CombatDAO` 在 `db/combat.go`。`Combat` 里的生命和控制状态是每次提交前从 `CombatDAO` 投影出来的。

## 错误码

定义在 `internal/errors/combat.go`。

| 码 | 含义 |
| --- | --- |
| `combat_invalid` | 请求非法，比如对手是自己，或者玩家没有属性 |
| `combat_sequence` | 序号既不是上一个加 1，也不是最近一次的原样重试 |
| `combat_conflict` | 序号和最近一次相同，但参数不同 |
| `combat_boundary` | 检查点和实际战斗数据对不上（例如有代码绕过会话改了生命或 Buff）、检查点恢复失败、会话代际耗尽，或保存运行时检查点时超过 `CombatRuntimeMaxBytes`（512 KiB） |
| `combat_busy` | 参与者属于另一场会话，或者这两人并没有绑定 |
| `combat_scene` | 双方不在同一个有效空间 |
| `combat_range` | 超出施法距离 |
| `combat_consent` | 有一方没有同意 |
| `combat_dead` | 有参与者已经死亡 |
| `combat_silenced` | 施法者处于沉默状态，不能施法。眩晕也会带上沉默 |
| `combat_skill` | 技能被拒绝：技能号不存在、冷却中、时钟回拨、同一拍内输入变化等 |

注意：保存宿主检查点（`Host.Save()`）超过 256 条未压缩事件或超过 `MaxHostBytes`（256 KiB）时，返回的是未映射业务码的普通错误 `combat.ErrBoundary`。它经 controller 的 `errcode.ClientError` 后直接落入通用内部错误（`errcode.CodeInternal`），**不会**返回 `combat_boundary`，客户端和调用方不要指望靠捕获 `combat_boundary` 来处理宿主检查点超限。

## 日志

| 事件 | 级别 | 位置 |
| --- | --- | --- |
| 同意、离开确认 | Info | `game/controllers/combat.go` |
| `combat_boundary` 和未知的内部失败 | Error | `game/controllers/combat.go` |
| 后台推进遇到上面两类失败 | Error | `game/modules/combat/runtime.go` |

施法、伤害和每拍成功推进不记日志。确认日志在提交返回之后才写，同一个序号重试时会再记一次，所以不要拿它当流水。

## 定制

### 改技能或加技能

改或新增 `game/modules/skills/` 下的 JSON。技能由 skillbook 在服务启动时编译。新技能用到新的状态时，要在技能编译环境里登记，照着 `game/modules/skillbook/combat_environment.go` 写。

### 改施法距离和拍长

改 `game/components/combat/combat.go` 里的 `CombatRange` 和 `CombatClock`。

### 加胜负判定和奖励

在 `game/components/combat/combat.go` 里，`Cast`、`Step`、`Tick` 调完 `run` 拿到结果的地方检查 `Alive`，调用 `end`，并在同一笔事务里写你自己的结算状态。

## 和其他模块配合

- [actor](../actor/README.md)：组件在 `Body.Host` 上登记心跳 `combat.duel`，并把 Buff 标签绑定到 `actor.Rooted` 和 `actor.Silenced`。眩晕因此会让 actor 的移动和施法门控同时生效。
- [skillbook](../skillbook/README.md)：`game/modules/skillbook/combat_environment.go` 用 `OnCompileEnvironment("combat", …)` 往技能编译环境里登记 `stun`、`silence` 两个状态。
- 装了 [scene](../scene/README.md)：`game/components/combat/combat_scene.go` 用 `OnSceneFields("combat", "Combat")` 把公开投影 `Combat` 开放给附近玩家。`CombatPrivate` 不公开。
- 装了 [equipment](../equipment/README.md)：不新增业务文件，仅附带联动测试。换装带来的属性变化同样在下一拍才进入战斗。

## 测试

```sh
roost module verify combat
```

用例在 `./game/handler` 下运行（`^TestCombat`），并与 skillbook 及已安装的 scene、equipment 联动用例一起执行。自带用例使用进程内内存提交器，覆盖生成的 PB、controller、Nest 和技能运行时，不经过真实数据库和 TCP 网络，也未覆盖跨服和长稳运行。

## 限制

- 会话固定两人，不支持怪物参战。多人团战或 PVE 需要自建战斗模块，可复用这里的思路：附加 DAO 持有战斗权威，运行时从完整检查点恢复并与权威数据哈希绑定，后台推进只传实体号和代际。
- 不判定胜负，不发奖励，不记战绩，需要时按“加胜负判定和奖励”一节自行扩展。
- 技能宿主只支持对两名参与者读属性、读位置、造成战斗效果和加状态。范围选择、召唤物、投射物、持久技能变量会返回 `ErrUnsupported`，写技能时不要用。
- 战斗使用服务端墙钟（1 拍 50 毫秒），不跟随 scene 的时间倍速。
- 单场会话同时最多 4 个进行中的施法、32 个排队任务。保存运行时检查点超过 512 KiB 返回 `combat_boundary`；保存宿主检查点超过 256 条未压缩事件或 256 KiB 返回 `combat.ErrBoundary`，经 controller 映射为内部错误（`errcode.CodeInternal`），不会返回 `combat_boundary`。
- 自动推进是尽力而为的，队满或事务失败时等下一拍重试；需要即时结果时由客户端发 `CombatStep` 显式推进。
- 会话期间不要绕过本模块直接修改 `CombatDAO` 的生命或 Buff，否则下次推进校验哈希不通过会答 `combat_boundary`；也不要改动 `game/modules/combat/host.go` 的检查点格式与哈希校验。
- 两名玩家必须在同一个 game 进程内，不支持跨服战斗。
- `combat.Start` 仅在生成的 bootstrap 里自动接线。手动构造服务时请使用 `NewWithModules()`，否则施法答 `combat_skill` 且后台不会推进。
- 运行期入口在业务 Service 的 Init 之前启动、业务停止之后停机，且仅支持启动一次。不要在 `combat.Start` 中依赖业务 Init 才发布的能力，启动与停机顺序见 [modules](../README.md#服务级启动与停机)。
