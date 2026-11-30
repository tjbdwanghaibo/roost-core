# monster

在场景里放**怪物**。服务端按一份出生规则把怪放进某个场景，怪在出生点周围的四个角点之间巡逻，感知到玩家就追。被打死后它从视野里消失，过一段时间在出生点以同一个 ID 重生。模块只管怪的生命周期和移动，战斗、掉落、仇恨由你自己的玩法代码来做。

```sh
roost module add monster
```

依赖 [actor](../actor/README.md) 和 [scene](../scene/README.md)，安装时会把它们一起装上，并接好心跳、AOI 与模块启动入口。业务服务里要有 `nest` 和 `heartbeat` 两个 Mod。没有别的模块依赖它。

装好后启动服务，模块会用 `DefaultSpec()` 在场景 1 放一只怪，场景 1 里的玩家走进视距就能看到它。要再放一只并打它一下：

```go
// service 是 <工程模块路径>/game/modules/monster/service
// rules   是 <工程模块路径>/game/modules/monster
manager, err := service.FromRegistry(registry)
if err != nil {
	return err
}
spec := rules.DefaultSpec()
spec.HP = 500
id, err := manager.Spawn(ctx, 1, spec) // 1 是场景号
if err != nil {
	return err
}
snapshot, err := manager.Damage(ctx, id, 1, 30) // 第一条命的 LifeSeq 是 1
if err != nil {
	return err
}
fmt.Println(snapshot.HP) // 470
```

`Manager` 的方法都会等待 Nest，必须在 Nest 业务 worker 之外调用，不能写在 handler 里。

## 用法

工程里有两个都叫 `monster` 的包。`game/modules/monster` 放出生规则（`Spec`、`DefaultSpec`、`Nearest`），同时引用两者时给它起个别名，比如 `rules`。`game/entities/monster` 放实体（`Monster`、`EntityKindMonster`、`Target`）。

### 放怪、打怪、收怪

用 `service.FromRegistry(registry)` 取 `*Manager`，能力名是 `gameplay.monster`。包在 `game/modules/monster/service`。

| 方法 | 作用 |
| --- | --- |
| `Spawn(ctx context.Context, sceneID int64, spec rules.Spec) (int64, error)` | 在已经开着的场景里按 `spec` 放一只怪，返回怪的完整 Entity ID |
| `Damage(ctx context.Context, id int64, life uint64, amount int64) (view.MonsterSnapshot, error)` | 扣血，返回扣完之后的快照。血量扣到 0 就死亡 |
| `Destroy(ctx context.Context, id int64) error` | 让怪退出场景并从 EntityManager 移除，之后不再重生。可以重试 |
| `IDs() []int64` | 本进程全部出生槽位的怪物 ID，包括死亡等待重生的 |
| `DrainScene(ctx context.Context, area *scene.Scene) error` | 清掉一个场景实例里的全部怪，包括死亡等待重生的。scene 关图时会调它，模块启动时已经用 scene 的 `RegisterDrainer` 登记好 |
| `CloseIngress(ctx context.Context) error`、`Stop(ctx context.Context) error` | 停机用，模块的启动接线已经替你调用 |

`Spawn` 失败时会自己清理。清理也失败时，它同时返回怪的 ID 和错误，你可以拿这个 ID 重试 `Destroy`。

`Damage` 的 `life` 必须等于怪当前的 `LifeSeq`，否则拒绝。这样上一条命的迟到伤害打不到重生之后的新命。`LifeSeq` 取自先前读到的快照：`MonsterInspect` 的应答，或者同步下来的 `Vitals.LifeSeq`。`amount` 必须是正数，由调用方按自己的战斗规则算好。

多种怪、多个刷怪点，就在自己的启动代码或玩法逻辑里多次调 `Spawn`，每次给不同的 `Spec`。

这三个入口的拒绝是普通错误，不面向客户端，模块没有给它们定义业务码。

`view.MonsterSnapshot` 的字段：

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `ID` | `int64` | 怪的 Entity ID |
| `LifeSeq` | `uint64` | 第几条命。第一次出生是 1，每次重生加一 |
| `HP` | `int64` | 当前血量，死亡时为 0 |
| `Template` | `int32` | 模板号 |
| `SceneID` | `int64` | 所在 Scene 的实体号。怪不在任何场景里时为 0 |
| `X`、`Y` | `int64` | 当前坐标 |

### 在自己的事务里读怪

把 handler 的目标参数声明成 `view.IMonsterActorEntity`：

```go
snapshot := target.MonsterActor().Snapshot()
```

### 写出生规则

出生规则是 `game/modules/monster/rules.go` 里的 `Spec`。这个文件装进工程后归你所有，可以直接改。模块没有配置表，也没有配置键。

| 字段 | 类型 | 含义 | 取值范围 | `DefaultSpec()` |
| --- | --- | --- | --- | --- |
| `Template` | `int32` | 模板号 | 大于 0 | 1 |
| `HP` | `int64` | 满血血量 | 1 到 10 亿 | 100 |
| `Speed` | `float64` | 移动速度 | 大于 0，不超过 100 | 6 |
| `PatrolHalf` | `int64` | 巡逻正方形的半边长 | 1 到 1000 | 12 |
| `SenseRadius` | `int64` | 感知半径 | 0 到 10000，并且不能大于场景的 `Sight` | 30 |
| `RespawnDelay` | `time.Duration` | 死亡后多久重生 | 1 秒到 24 小时 | 5 秒 |
| `At` | `spatial.Point` | 出生点 | 加减 `PatrolHalf` 后不能溢出 `int64` | `(80,80)` |

`Spec.Validate()` 检查上表的范围，`Spawn` 会先调它。和场景 `Sight` 的比较在 `Spawn` 里做。`Spec` 在出生时固定下来，重生沿用同一份。

要改缺省的那只怪，改 `DefaultSpec`。不想要它，就改 `game/modules/monster/service/runtime.go` 的 `Start` 里那一次 `Spawn`。

### 改追击目标和巡逻路线

- 选目标的规则是 `rules.go` 的 `Nearest(at, radius, candidates)`。它选最近的玩家，距离相同时取 ID 小的。
- 每一拍做什么决定，在 `game/components/monsteractor/monsteractor.go` 的 `Decide` 里。普通怪只改这一个函数就够了。
- 巡逻角点由 `game/modules/monster/patrol/route.go` 给出。模块用 `AroundCenter(home, half)`，以出生点为中心绕四个角。同一个文件里的 `FromCorner(home, side)` 是 game-demo 的走法，从出生点沿一条边起步。两者角点的顺序不同，不能只换起点来互换。

`Decide` 在怪自己的 Nest 事务里执行。要跨拍保留的事实只能放进 DAO 和支持回滚的 `Body`，这样后续失败时能一起撤回。`game/modules/monster/brain.go` 里另有一个 `Decide(owner, now, decide)`，它每拍新建一套 AI 控制器和动作表来执行这次决定，普通怪用不到。需要动作打断或行为树时再引入 AI 编排，[ai](../ai/README.md) 模块有一个两层 AI 的样例。

## 怪的行为

### 巡逻和追击

怪的移动、位置、朝向、跟随和定身门控都用 actor 的 `Body`。actor 的心跳每拍调一次组件的 `Decide`：

1. 用场景已提交的玩家位置快照，在 `SenseRadius` 内选一个目标。怪只在自己的锁里读这份快照，不读别人的 DAO，也不拿别人的锁。
2. 有目标就跟随它，走到相距 2 以内。目标没变而且跟随还在进行时不重新发起，所以低速移动的小数进度不会每拍归零。
3. 目标离开或看不见了，就停下，回到四角巡逻。角点游标存在 DAO 里，按 4 回绕。

怪被定身时这一拍什么都不做。actor 的移动心跳按场景的时间域走。

### 死亡和重生

出生、伤害、退出都是 Monster 和 Scene 两个实体的一笔事务。失败时位置、生命、AI 状态和场景成员一起撤回。

血量扣到 0 时，同一笔事务里把 HP 置 0，让 `Body` 离场，怪从 AOI 里消失，并启动一个 1 秒一次的重生心跳 `monster.respawn`。尸体仍然占着场景的成员槽位。

到了重生时间，心跳在提交之后往队列里投一个 ID，不等待。后台 worker 再发一笔 Monster 和 Scene 的重生事务：回到出生位置、回满 HP、`LifeSeq` 加一、清掉目标和游标、重新开始移动。重生失败会在下一拍重试。重生之后怪经场景视野重新同步给客户端，带着新的 `LifeSeq`。

### 销毁

`Destroy` 分两步。第一步是 `MonsterRemove` 事务，让怪离场并标记为不再重生。结果未知时保留记录，下次重做这一步，它是幂等的。第二步是从 EntityManager 移除实体。第一步明确成功之后，重试只做第二步。

移除前会核对 EntityManager 里的对象还是当初记录的那个实例。同 ID 的新实例不会被误删。

### 实例身份

出生、重生、伤害和退出都带着一个 `monster.Target`，定义在 `game/entities/monster/target.go`。它是出生槽位建立时固定下来的不可变值，只含本进程内 Monster 和 Scene 的指针。handler 拿到两个实体的锁之后先核对它。

这样，外层检查和 handler 之间如果发生了同 ID 重建，迟到的操作会被拒绝，旧的 `LifeSeq` 也不能用在新实例上。`Target` 不能持久化、编码或跨进程传送。

### 停机

模块启动时向 App 登记了 ingress。停机时先拒绝新操作，取消并等完已经接受的操作和重生队列的 worker，再逐只让怪退出场景并销毁。超时或销毁失败会返回错误，并保留记录供重试。scene 在 monster 停止成功之后才停。玩家的排空仍按 scene 的做法由业务负责。

## 客户端协议

客户端只有一条查看协议，定义在 `protocol/def/monster_inspect.go`。客户端没有出生、伤害、杀怪的入口。

`MonsterInspectRequest`：

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `MonsterID` | `int64` | 怪的完整 Entity ID，就是 AOI 同步里的 subject id |

`MonsterInspectResponse`：

| 字段 | 类型 | 内容 |
| --- | --- | --- |
| `Code` | `int32` | 成功时为 0，被拒时是错误码 |
| `Reason` | `string` | 被拒的原因 |
| `MonsterID` | `int64` | 怪的 Entity ID |
| `LifeSeq` | `uint64` | 第几条命 |
| `HP` | `int64` | 当前血量 |
| `Template` | `int32` | 模板号 |
| `X`、`Y` | `int64` | 当前坐标 |

只有查看者和怪在同一个场景时才会答出内容。被拒时应答只有 `Code` 和 `Reason`，连接保留。

怪的位置和生命不靠这条协议推送，而是经场景视野同步下发。公开视图只有 `Actor` 和 `Vitals` 两个字段，定义在 `game/entities/monster/sync.go`。

## 组件和 handler

组件 `MonsterActor` 在 `game/components/monsteractor`，类型号 `monsteractor.CompTypeMonsterActor` 和工厂登记也在这个包里。通过 `target.MonsterActor()` 拿到它，只能在怪被 Nest 锁住期间调用。

| 方法 | 作用 |
| --- | --- |
| `Body() *actor.Body` | 取怪的身体 |
| `Snapshot() view.MonsterSnapshot` | 读当前快照 |
| `Damage(expectedLife uint64, amount, now int64) (bool, error)` | 扣血，返回 `true` 表示这一下打死了。要和 Scene 同时持锁 |
| `Decide(expectedLife uint64) error` | 做一拍的巡逻或追击决定。`expectedLife` 不是当前这条命时拒绝 |
| `Spawn(env actor.Environment, at spatial.Point, now int64) error` | 出生或重生。已经活着时什么都不做 |
| `Retire() error` | 离场并标记为不再重生 |
| `SpawnPoint() spatial.Point` | 出生规则里的出生点 |

Nest handler 在 `game/handler/monster_*.go`：

| handler | 锁住的实体 | 说明 |
| --- | --- | --- |
| `MonsterSpawn` | Monster、Scene | 出生和重生。`rollback=undo durability=async` |
| `MonsterDamage` | Monster、Scene | 扣血和死亡。`rollback=undo durability=async` |
| `MonsterRemove` | Monster、Scene | 退出场景。`rollback=undo durability=async` |
| `MonsterInspect` | 查看的 Player、Monster | 只读 |

前三个由 `Manager` 调用，一般不用直接发。模块没有留给别的功能的登记点。

## 数据

`MonsterDao` 定义在 `db/def/monster.go`。实体声明为 `noPersist=true lifetime=runtime_rebuild`，三个字段都不落库。

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `Actor`（`ActorState`） | 场景、坐标、朝向 | 否 | 是，同场景视野内可见 |
| `Vitals`（`MonsterVitals{Template, HP, LifeSeq}`） | 模板号、血量、第几条命 | 否 | 是，同场景视野内可见 |
| `Brain`（`MonsterBrain{HomeX, HomeY, Target, Corner, RespawnAt, Retired}`） | 出生点、当前目标、巡逻角点游标、重生截止时间、是否已退休 | 否 | 否 |

## 错误码

定义在 `internal/errors/monster.go`。三个码都是 `MonsterInspect` 的正常拒绝，端点把码填进应答，不记 Error 日志。

| 码 | 含义 |
| --- | --- |
| `monster_invalid` | 请求里的 `MonsterID` 不是怪物的实体号 |
| `monster_gone` | 这只怪现在不在任何场景里：已经死亡等待重生，已经被销毁，或者这个号从来没有怪 |
| `monster_not_here` | 怪活着，但查看者不在它所在的场景里，或者查看者还没进任何场景 |

查看者自己还没进入游戏时，答的是框架码 `entity_not_found`。不带码的失败答框架的内部码，并记一条 Error。

## 日志

| 事件 | 级别 | 位置 |
| --- | --- | --- |
| 出生确认、死亡确认、销毁、关图清怪 | Debug | `game/modules/monster/service/runtime.go` |
| 重生事务失败，等下一拍重试 | Warn | 同上 |
| `MonsterInspect` 不带码的失败 | Error | `game/controllers/monster.go` |
| 普通命中、AI 决定、重生扫描 | 不记录 | |

确认类的日志在提交返回之后才写，重试时可能重复，不要拿它当流水。

## 和其他模块配合

- 装了 terrain：多一组场景测试 `terrain/with/monster`，核对关图时先清本图的怪，失败时保留资源供重试。不加运行时代码。
- scene 关图时按实体种类调本模块的 `DrainScene`。terrain 先于 monster 停止时走的也是这条链。

本模块自己没有联动文件。

## 限制

- 没有战斗、仇恨、技能、掉落、击杀奖励和击杀记录，怪也不会攻击玩家。伤害数值由调用方算好传给 `Damage`，其余由你自己的玩法代码实现。
- 不做寻路。巡逻角点遇到地形碰撞时由 actor 的移动处理，绕不过去就停在原地。
- 没有刷怪点配置表和种群计划。需要多只怪时自己多次调 `Spawn`。
- 怪不写 WAL 和 MongoDB。进程重启后只按启动规则重建，缺省就是场景 1 的那一只。运行中 `Spawn` 的怪不会跨重启恢复，要长期保留就自己保存规则，启动时重放。
- 每个进程最多 256 个出生槽位（`MaxMonsters`），满了 `Spawn` 返回错误。
- 进程的 `sid` 必须在 1 到 65535 之间，否则模块启动失败。
- 怪物号是 `Static | sid<<34 | 序号`，序号只用第 0 到 32 位，最多 2^33−1。用完之后拒绝出生，不回绕。第 33 位留给 CellWorld 的出生号 `cellworldhost.SpawnID`，同一个 `sid` 下两种号不会重叠。
- 重生队列容量 64。满了的那只怪由它下一秒的心跳重试，重生会晚一点。
- `Damage` 不判重。同一条命里同一次攻击发两遍会扣两次。攻击的幂等要由调用方用自己的账本保证，不要把 `LifeSeq` 当请求键。
- 怪感知到的是场景已提交的玩家位置快照，目标此刻可能已经不在那里。战斗要在自己的多实体事务里重新检查场景、距离和 `LifeSeq`。
- 死亡等待重生的怪仍占场景的成员槽位，算进容量。这期间 scene 的 `Close` 会因为还有成员而拒绝关图，要关就用 scene 的 `Drain`，它会先清怪。
- 重生等待按业务时间计算，不随场景倍速或时停改变。时钟回拨会推迟重生。
- `monster_gone` 不核对查看者在哪个场景，因为死亡的怪没有场景可核对。任何已进入游戏的玩家都能知道某个怪物号现在不在场。
- 模块启动时场景 1 必须已经开着，否则缺省那只怪放不出来，启动失败。scene 模块缺省会开场景 1。
- 只在单个进程内有效。怪不跨进程迁移，没有跨进程切图和分布式容量，同一个 `sid` 不能同时跑两个写者。跨进程的大世界怪要用 [cellworld](../cellworld/README.md) 那一套调度，同一只怪只能归其中一套管。
- `Start` 由生成的 bootstrap 自动接线，在框架 Mod 启动之后、业务 `Service.Init` 之前运行，所以用不到业务 `Init` 里才发布的能力。手动构造服务时要用 `NewWithModules()`，否则 `service.FromRegistry` 取不到 `Manager`。
- 模块的运行期入口只支持启动一次、按顺序停机，不支持在同一进程里重启服务。
- 持久的世界 Boss、跨进程的大世界怪、数量远超 256 的群怪不适合直接用这个模块。可以借鉴它的做法：用 `LifeSeq` 挡住上一条命的迟到命令，重生复用同一个 Entity ID，死亡和重生放在实体加场景的一笔事务里，用 `monster.Target` 挡住同 ID 重建之后的迟到操作。

## 测试

```sh
roost module verify monster
```

用例都在 `game/modules/monster/service` 包里。它们使用真实的 Nest、实体 Manager 与 lifecycle、heartbeat、movement、Sync 和 AOI，持久提交和网络传输是替身。真实数据库、TCP 联网、跨进程故障、长期稳定性和大规模性能不在覆盖范围内。

想看一次巡逻决定的开销，在生成的工程里运行：

```sh
go test -run '^$' -bench BenchmarkOrdinaryPatrolDecision -benchmem ./game/modules/monster/service
```

它测的是同一只怪的同一个巡逻决定，包含 Nest 派发和回滚，不是整服吞吐。
