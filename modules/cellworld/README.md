# cellworld

把固定分区大世界（[CellWorld](../../gameplay/cellworld/README.md)）装进你的进程。CellWorld 把一张大地图切成固定网格，每个格（**Cell**）交给一个进程执行。这个模块负责进程一侧的装配：从 App 取 Nest、NATS、Redis 和单实例身份，建立共享授权和出生目录，启动 **Node**，停机时排空已接纳的工作。它还自带玩家在格上的实体 CellPlayer，以及 DAO 和 CellWorld 状态之间的映射。

已有工程要自定义网格拓扑、Scene、怪物或视野方案时直接装 `cellworld`（本模块）：

```sh
roost module add cellworld
```

如果想从零跑通一个最小的两格分区移动工程（带默认 `CellRegion` 实体、`CellMove` 协议和断线重连），直接用 [cellspace](../cellspace/README.md) 或 `cellworld` 配方，不用手写底层装配：

```sh
roost project new explorer -module example.com/explorer -template game -recipe cellworld
```

两者的职责分工：`cellworld` 负责进程级分区装配（`cellworldhost`、`NewCellWorldHost` manager、`CellPlayer` 实体和 DAO 状态映射），不限定网格大小，也不带客户端移动协议；[cellspace](../cellspace/README.md) 在它之上补齐固定 2×1 两格区域、玩家 Base 心跳、`CellMove` 协议和连接接替。单进程多图玩法则应使用 [scene](../scene/README.md)。

依赖 `nest`、`redis`、`nats`、`manager` 四个 Mod，以及 `entity`、`dao` 特性。cellspace 依赖它，装 cellspace 时会把它一起装上。game-demo 的分区场景用的也是这个模块。

下文用到三个 CellWorld 术语。**Base** 是 Player 实体所在的进程，Player 不迁移。**Real** 是实体在所属格里唯一能写的那一份。**Ghost** 是 Real 留在邻格的只读副本。

## 装进工程的内容

| 位置 | 内容 |
| --- | --- |
| `game/modules/cellworldhost` | Runtime 装配、Node 安装点、格心跳登记、状态映射、死亡回执、出生号 |
| `game/managers/cellworld_host.go` | manager `NewCellWorldHost`。安装器把它登记进 `game/managers/managers.go` 的 `Managers()` |
| `game/entities/cell_player`、`db/def/cell_player.go` | CellPlayer 实体和 `CellPlayerDao` |
| `db/def/cellworld.go` | 分区状态的嵌套类型：`CellHit`、`CellHandoff`、`CellOwnership`、`CellRecovery`、`CellEffect`、`CellCooldown`、`CellDeath`，以及 `CellworldBaseState`、`CellAttackReceipt` |
| `PlayerDao.CellworldBase` | 模块追加在 Player 上的状态，存储键 `cellworld_base`，持久、不同步 |

CellPlayer 是玩家在格上的那一份。实体号由安装器分配。它声明为 `noPersist=true lifetime=ephemeral`，只由 Node 以 `CellMode` 建出。整份状态是 `CellPlayerDao` 的字段，全部 `nopersist,nosync`，跨格交接时整份带走，实体 ID 不变。

`PlayerDao.CellworldBase` 存四样东西：

| 字段 | 内容 |
| --- | --- |
| `Recovery` | Buff 和冷却的恢复快照 |
| `DeathReceipts` | 死亡回执，被击杀实体到那一条命的 Life |
| `AttackHigh` | 带号攻击的准入高水位 |
| `AttackSlots` | 带号攻击的回执，按槽存放 |

玩法状态仍在 Entity 的 DAO 里。Player 留在 Base，CellPlayer 和走格的怪物由所在的 Cell 执行。进程之间的内部状态用 MessagePack 增量传输。客户端照常走 Base 的 Sync mirror 和 EntitySync。

模块没有 Scene 和怪物类型，也不替你创建它们。战斗、掉落和玩家复活规则由工程自己写。

## 接入

下面几步按顺序做。完整能运行的适配在 [game-demo](../../demo/README.md) 里，对应三个文件：`game/entities/player/cell_base.go`、`game/entities/monster/cell.go`、`internal/service/game/partition.go`。demo 先单独装本模块，再写用到模块类型的 MonsterDao。

### 注册 Node 的 handler

在服务的 Nest 注册阶段调用 `cellworld.NewHandlers().Register(engine)`。生成工程里这个阶段是服务的 `InstallNestHandlers`。之后建 Node 时，把同一个 Handlers 放进 `NodeConfig.Handlers`。

### 让 Node 能创建 CellPlayer

`NodeConfig.CreateActor` 收到 `cellworld.KindPlayer` 时，用 `EntityCreateParam{Param: cellworldhost.CellMode{}}` 建 CellPlayer。`cellworldhost.CreatePlayer(access, id, kind)` 已经把这一步写好，直接调它就行。

Player 和 CellPlayer 的 ID 互换用 `cellworldhost.PlayerIDs{BaseKind: player.EntityKindPlayer}`。它的 `FromActor` 可以直接当 `NodeConfig.PlayerEntity`。

### 让自己的怪物走格

模块只带 CellPlayer。你的怪物要走格时：

1. 在怪物的 DAO 里声明和 `CellPlayerDao` 同名同类型的字段，也就是那些 `Cell*` 字段加上 `PosX`、`PosY`、`HP`。这样它就满足 `cellworldhost.CellDao`。
2. `CellState` 调 `cellworldhost.ReadActor`，`SetCellState` 调 `cellworldhost.WriteActor`。
3. 格内心跳用 `cellworldhost.RegisterActorBeat` 登记。
4. 场景实现 `cellworld.RegionHost`。

### 让 Player 实现 BasePlayer

Player 要实现 `cellworld.BasePlayer`。各方法这样接：

| `BasePlayer` 方法 | 实现 |
| --- | --- |
| `BaseState()` | `cellworldhost.ReadBase(dao, cellworldhost.SceneID())` |
| `SetBaseState(st)` | `cellworldhost.WriteBase(dao, st, cellworldhost.SceneID())` |
| `CellDeathReceipt(target)` | `cellworldhost.DeathReceipt(dao.GetCellworldBase(), target)` |
| `RecordCellDeathReceipt(target, life, limit)` | `cellworldhost.RecordDeathReceipt(dao.GetCellworldBase(), target, life, limit)` |
| `StartBase()` | 启动 `cellworldhost.RegisterBaseBeat` 登记的心跳 |
| `CellPanel()` | 工程自己给出战斗面板数值 |

`RegisterBaseBeat` 在不跑分区场景的进程上返回 `(nil, nil)`，Player 照常装载，没有这个心跳。

`ReadBase` / `WriteBase` 要求 PlayerDao 满足 `cellworldhost.BaseDao`。在 PlayerDao 里按下表声明字段：

| 字段 | 类型 | 选项 |
| --- | --- | --- |
| `PosX` `PosY` | int64 | 实时位置，`nopersist` |
| `SavedSceneID` `SavedPosX` `SavedPosY` | int64 | 快照位置，持久。只在回写时写 |
| `CellHP` `CellMaxHP` `CellAttack` `CellPower` | int64 | 持久。要给客户端看 CellPlayer 的 mirror 时加 `sync` |
| `CellSnapEpoch` `CellSnapSeq` `CellPanelVer` `CellPanelAcked` `CellEntry` | uint64 | 持久、`nosync` |
| `CellActor` `CellVX` `CellVY` `CellViewAt` `CellEnterAt` `CellLeaseAt` `CellLostAt` `CellPanelSentAt` `CellPanelSince` `CellGroupSentAt` `CellGroupSyncAt` `CellGroupViewID` | int64 | `nopersist,nosync` |
| `CellEpoch` `CellIntentSeq` `CellAttackSeq` `CellLostEpoch` `CellGroupViewVer` | uint64 | `nopersist,nosync` |
| `CellOwner` `CellHint` | int32 | `nopersist,nosync` |
| `CellInWorld` `CellShown` `CellPanelUnknown` | bool | `nopersist,nosync` |

HP 和面板字段常要借 Player 的同步编码，让客户端看到 CellPlayer 的 mirror。同步成什么形状由工程决定。

Base 重启后重新装载的 Player 不在世界里，实时位置是零。这时 `ReadBase` 取保存的 `SavedPosX` / `SavedPosY`，条件是 `SavedSceneID` 等于本进程的分区场景 ID。否则位置留零，入场时取出生点。

要绑定连接会话时，改用 `ReadSessionBase` / `WriteSessionBase`。它们要求 `cellworldhost.SessionBaseDao`，在 `BaseDao` 之外多出 `SocketIDs` / `SetSocketIDs`，以及 `CellAdmission`、`CellOfflineAt` 的读写器。这几项记的是当前连接，不持久、不同步。

带号攻击的账本读写用 `cellworldhost.ReadAttackSlot` / `WriteAttackSlot`，接法见 [攻击请求号](../../gameplay/cellworld/ATTACK-REQUESTS.md)的“给玩家加上持久账本”一节。

### 启动和停止 Node

```go
rt, err := cellworldhost.New(registry, cfg) // 只装配，不启动
cellworldhost.Install(rt.Node, sceneID, driver)
// 在这里装好 Scene 和实体的心跳
err = rt.Start(ctx)

// 停机：先停业务准入，再
err = rt.Stop(ctx)
cellworldhost.Uninstall(rt.Node)
```

启动的顺序是固定的：

1. `cellworldhost.New(registry, cfg)` 只装配。托管格的进程（`cfg.Cell` 非空）还需要 App 单实例的启动令牌、租约守卫、身份检查和 Redis。缺一项，或者进程配置的 sid 和 `cfg.SID` 对不上，`New` 返回错误。
2. `cellworldhost.Install(node, 场景 ID, 心跳驱动)`。CellPlayer 从这个驱动取心跳宿主。
3. 装好 Entity 心跳。Actor 心跳和 Scene 心跳按 50ms 驱动，普通业务仍走 Nest。
4. `Runtime.Start(ctx)`。

manager 不启动 Node。manager 的 Start 在 `Service.Init` 之前，那时场景和心跳还没装，所以它只发布 `cellworldhost.Host`。`Runtime.Start` 把 Runtime 交给 Host，再启动 Node 并等它就绪。下面几种情况 `Start` 会拒绝，不启动 Node：

- Registry 里没有 Host。原因通常是 `Managers()` 里的 `NewCellWorldHost()` 被删掉了。
- Host 已经停了，也就是进程正在停机。错误是 `cellworldhost.ErrHostClosed`。
- 这个进程已经交过一个 Node。一个进程只能有一个。
- 这个 Runtime 已经调过 `Start`。`Start` 只能调一次，失败后再调仍然拒绝。

`Start` 失败时 Node 已经退出，Runtime 回到未启动状态：`StartSpawns` 拒绝，`Stop` 什么都不做。

停机的顺序：

1. 停掉自己的业务准入。
2. 在拆掉 Node 用到的场景（Mirror、Interest）之前调用 `Runtime.Stop(ctx)`。
3. `Stop` 成功后 `Uninstall(node)`，再卸载实体和底层 Mod。

**`Runtime.Stop` 返回错误说明 Node 还没排空。这时直接从 `Service.Shutdown` 返回这个错误，不要先关 Nest、NATS、Redis，也不要释放单实例锁。**

App 不会重试 `Service.Shutdown`，剩下的事由 manager 接手。App 停 Mod 时，manager Mod 排在 Nest、NATS、Redis 和心跳之前停。`Host.Close` 用 manager 的停机期限再排空一次。`Init` 在 `Start` 之后失败留下的 Node 也在这里收回。还是超期时，ManagerMod 返回期限错误，App 不再停那些依赖，不释放锁，进程随后退出。没排空的入场和交接等授权租约到期后由接管方处理。

`Runtime.Stop` 可以重复调用。超时后换一个新的 ctx 再调，会接着排空。

### 给 NPC 固定出生号

1. 启动时用 `Runtime.Births.Reserve` 给每个出生点固定名字和序号。
2. 用 `cellworldhost.SpawnID(home, sequence, kind)` 把序号换成稳定的实体 ID。
3. 调用 `Node.ReconcileSpawn`，再用 `Runtime.StartSpawns(specs, onError)` 启动后台巡检。

`SpawnID` 的编码是：

```text
Static | home<<34 | 1<<33 | seq
```

`home` 取 1 到 65535，`seq` 取 1 到 50000。第 33 位是出生号标记。同一个 sid 下，业务自己按 `sid<<34` 编码的运行期号只能用第 0 到 32 位。game-demo 的 `runtimeid` 和 monster 模块已经按这个范围封顶。

`Runtime.Births` 只在托管格的进程上有值。

### 击杀后发奖

配置 `NodeConfig.SettleDeath`。它在获奖 Player 的 `cellworld_death` 事务里被调用，在这里调钱包、背包这类组件。回调里不能做外部 I/O，不能另开事务。不要在观察 Hook 里发奖。`SettleDeath` 为 nil 时只记回执，不发任何东西。

死亡回执和奖励在同一笔 `rollback=undo`、`durability=strict` 的事务里提交。本地 WAL 持久之后才发 ACK，发送方收到 ACK 才停止重投。重复投递不会重复发奖。ACK 发出时 Mongo 投影可能还没完成。

CellWorld 的 handler 全部是 `rollback=undo`，持久化等级分两档：

| handler | 持久化等级 |
| --- | --- |
| `cellworld_death`（死亡回执和奖励） | `strict` |
| `cellworld_base_enter`（Base 新入场，先保住入场代次再发消息） | `strict` |
| `cellworld_base_attack_request`（带号攻击的准入，回执持久后才下发攻击） | `strict` |
| 其余，包括移动和不带号的攻击 | `async` |

不带号的攻击不写请求账本。不要把这几个 `strict` 的例外推广到普通移动，也不要把普通输入的 `async` 套到死亡结算上。

## cellworldhost 的接口

### 装配和生命周期

| 接口 | 作用 |
| --- | --- |
| `New(registry *app.Registry, cfg cellworld.NodeConfig) (*Runtime, error)` | 取依赖、建授权和出生目录、建 Node。不启动 |
| `(*Runtime).Start(ctx) error` | 把 Runtime 交给 Host，启动 Node，就绪后返回。只能调一次 |
| `(*Runtime).StartSpawns(specs []cellworld.SpawnSpec, onError func(cellworld.SpawnSpec, error)) error` | 启动出生槽巡检。要在 `Start` 成功之后调，只能调一次 |
| `(*Runtime).Stop(ctx) error` | 停巡检、排空 Node、等 Node 退出。可以重复调用 |
| `Runtime.Node`、`Runtime.Births` | Node 和出生目录（`*cellworld.SpawnBook`） |
| `NewHost() *Host`、`(*Host).Close(ctx) error`、`(*Host).Closed() bool` | Node 的宿主，由 manager 创建和关闭 |
| `HostCapability` | Host 在 Registry 里的能力名 `"cellworld.host"` |

### Node 安装点和格心跳

| 接口 | 作用 |
| --- | --- |
| `Install(n *cellworld.Node, sceneID int64, driver *heartbeat.Driver)` | 装上本进程的 Node、分区场景 ID 和心跳驱动。一个进程一个，要在 `Runtime.Start` 之前装 |
| `Uninstall(n *cellworld.Node)` | 卸下 `n`。只卸自己装的那一个 |
| `Node() *cellworld.Node` | 本进程的 Node。不是分区进程时为 nil |
| `SceneID() int64` | `Install` 时给的分区场景 ID |
| `Heartbeat() *heartbeat.Driver` | `Install` 时给的心跳驱动。没装 Node 时为 nil |
| `CellMode`、`IsCellMode(param any) bool` | Node 新建 CellPlayer 或走格怪物时的 `EntityCreateParam.Param` |
| `RegisterActorBeat(host *heartbeat.Host, owner cellworld.Actor) (*heartbeat.Reg, error)` | 登记格内心跳 `cell.actor`，周期取 Node 配置的 `Period`。只登记不启动。没装 Node 时返回 `ErrNoNode` |
| `RegisterBaseBeat(host *heartbeat.Host, owner cellworld.BasePlayer) (*heartbeat.Reg, error)` | 登记 Base 心跳 `cell.base`，周期取 Node 配置的 `WatchPeriod`。没装 Node 时返回 `(nil, nil)` |

实体在心跳回调里找本进程的 Node。Node 卸下之后，已登记的心跳什么都不做。

### 状态映射

| 接口 | 作用 |
| --- | --- |
| `ReadActor(d CellDao, id int64, kind cellworld.EntityKind) cellworld.ActorState` | 从 DAO 读出一份 `ActorState`。读出的是副本，改它不影响 DAO |
| `WriteActor(d CellDao, st cellworld.ActorState)` | 把状态写回 DAO。经生成的 setter 写，事务回滚时一起还原 |
| `ReadBase(d BaseDao, sceneID int64) cellworld.BaseState` | 从 PlayerDao 读出 Base 的分区路由状态 |
| `WriteBase(d BaseDao, st cellworld.BaseState, sceneID int64)` | 写回 PlayerDao。快照位置只在 Base 接受了一次回写时写 |
| `ReadSessionBase(d SessionBaseDao, sceneID int64) cellworld.BaseState`、`WriteSessionBase(d SessionBaseDao, s cellworld.BaseState, sceneID int64)` | 同上，另外带上当前连接的会话绑定 |
| `DeathReceipt(s *db.CellworldBaseState, target int64) uint64` | Player 对 `target` 记下的最后一条命 |
| `RecordDeathReceipt(s *db.CellworldBaseState, target int64, life uint64, limit int) error` | 记下 `target` 的这一条命。表里没有 `target` 且已有 `limit` 条时返回错误，Node 不确认这条死亡 |
| `ReadAttackSlot(s *db.CellworldBaseState, slot int64) (int64, cellworld.AttackReceipt)`、`WriteAttackSlot(s *db.CellworldBaseState, slot, high int64, receipt cellworld.AttackReceipt)` | 读写带号攻击的高水位和回执槽 |

这是 DAO 和 `cellworld.ActorState` / `BaseState` 之间唯一的一份映射。这些函数只在实体自己的 Nest 锁内调用。

### 身份和出生号

| 接口 | 作用 |
| --- | --- |
| `SpawnID(home int32, sequence uint64, kind entity.EntityKind) (int64, error)` | 把出生目录的序号换成稳定的实体 ID |
| `PlayerIDs{BaseKind}` 的 `Base(unique int64) (int64, error)`、`Actor(base int64) (int64, error)`、`FromActor(actor int64) int64` | Player 和 CellPlayer 的实体 ID 互换。`FromActor` 遇到 NPC 或不合规的 ID 返回 0 |
| `CreatePlayer(access *entity.ManagerAccess, id int64, kind cellworld.EntityKind) (cellworld.Actor, error)` | 在 Node 的事务里以 `CellMode` 新建 CellPlayer |
| `ConnectionSession(unique int64, s gateway.Session) (cellworld.BaseSession, error)` | 从已认证的连接上取会话身份。连接不属于这个玩家时返回 `cellworld.ErrStaleSession` |

### 错误

| 错误 | 含义 |
| --- | --- |
| `ErrHostClosed` | Host 已经停了，不能再启动 Node |
| `ErrNoNode` | 本进程没有装 Node：不是分区进程，或者已经卸下 |

## 各阶段的状态归属

| 阶段 | 谁能写 | 业务要依赖什么 |
| --- | --- | --- |
| 进图 | Base 的 Player 保留角色身份、养成和入场计数。所属 Cell 得到授权后，才有可写的分区化身（Real） | 化身不是第二个 Player。发奖在 Player 上做，不在 Ghost 或客户端镜像上做 |
| 移动、战斗 | Base 转发意图，当前 Real 推进位置和战斗 HP。面板输入由 Base 编号后送给 Real | 请求发送成功时人还没动。以确认的权威状态或新视野为准 |
| 跨格 | 源 Cell 冻结，目标 Cell 按新代际接权。中间可以暂时没有写者，不会有两个写者。Actor ID 不变 | 旧格的 Ghost 只能读。Base 的路由和客户端镜像会滞后，它们不授予写权 |
| 当前 Cell 故障 | Base 看门狗用最近接受的恢复状态重进。新的写者要先取得有效授权，旧进程和旧版本不能再覆盖它 | 恢复出来的是最近一次被接受的回写，不是最后一个画面 |
| 同一玩家重连 | 新 TCP 会话重建解码器和订阅。换连接不会取得写权。彻底离场后再 Enter 和还在世界内重连是两条不同的路径 | 客户端要从新连接收到自己的状态，之后的移动由当前 Real 执行。缓存的画面或另一个角色登录都说明不了恢复成功 |

## 客户端请求的应答

下表用的是 game-demo 的协议。应答成功只说明 Base 做了什么，结果要等 Cell 的状态。

| 客户端操作 | 应答成功说明 | 结果看哪里 |
| --- | --- | --- |
| 分区 `MoveIntent(vx, vy)` | Base 接纳了速度意图 | 位置以 Cell 推给客户端的状态为准 |
| `AttackTarget(target, RequestID > 0)` | Base 登记了这次操作，给出 `AttackID` 和展示序号 `Seq` | 等 `AttackResult` 的 `applied`、`rejected` 或 `unknown`，以及权威 HP |
| 用同一个请求号和目标补发 | 在保留窗口内返回原攻击号，不会重新出手 | 补发不会再推一次结果，也不会让之前的 `unknown` 变成成功 |
| `AttackTarget(target)`，不带号或号为 0 | 每次请求都是一次新的攻击 | 超时后自动补发会多打一下 |

请求号的规则：

- 请求号是每个玩家自己的单调正整数，和 TCP 报文序号无关。
- 客户端先保存待发请求和它的号，再发送。换连接不重置编号。玩家主动再按一次才用新号。
- 服务端以这个玩家已接纳的最大号为基准，保留最近 64 个号。
- 超出窗口的旧号返回过期。服务端不返回旧回执，也不把它当成新攻击。这个应答说明不了原操作成功还是失败。
- 在窗口内用同一个号换目标会被拒绝。
- 两台设备轮流控制同一个玩家时要协调编号，不能各自从 1 开始。

完整规则和错误码见[攻击请求号](../../gameplay/cellworld/ATTACK-REQUESTS.md)。

## 从旧名 SceneActor 升级

新生成的工程使用 `game/entities/cell_player`、`CellPlayer` 和 `db.CellPlayerDao`。它还是那个随格交接的非持久玩家实体，只是换了名字。通用的 `cellworld.Actor` 仍然包括怪物。

已经装了旧版模块的工程，再次运行 `roost module add cellworld` 不会被重写。原来的 `scene_actor` 包、编号和业务定制保持原样。在旧版 cellworld 上加装新版 cellspace 会在计划阶段被拒绝，不会给旧玩家分配第二个实体号。

要改用新名字，在离线副本里手工做：

1. 一起迁移实体、DAO 定义、引用和对应的清单记录。
2. 沿用 `roost.yaml` 里原 `SceneActor` 的实体号。不要用另一次 `add entity` 申请新号，也不要同时注册两个种类。
3. 重新生成。
4. 核对 `roost id check`、客户端的 subject ID 和存档恢复。

`Player` 的存储键、已有的背包和位置快照不会因为改名而迁移。

公开 subject ID 的数值取决于工程创建时的实体编号。game-demo 里是 5，你的工程不一定是，客户端不要写死。

## 和其他模块配合

模块没有 `with/` 联动文件。

基础的 scene 和 monster 模块是单进程运行时，和 CellWorld 是两套调度。同一个 Actor 只能装其中一套。你可以复用它们组件的数据和规则，但迁移、心跳和同步只能有一个归属。

## 测试

```sh
roost module verify cellworld
```

自带用例使用内存版 Redis、Nest 和 Transport，在进程内运行，不连接外部依赖。

要在真实依赖下验证，在框架仓库里跑：

```sh
go test -race ./gameplay/cellworld
bash scripts/test-seamless-demo.sh
```

第一条覆盖授权、交接、死亡结算、出生和排空，其中的进程故障用例用本机的 NATS 和 Redis。第二条用你给的私有依赖实例起多个进程，覆盖账号、玩家 TCP、跨 Cell、Cell 崩溃和同一玩家重连。参数说明在脚本开头。

Player 和怪物的 DAO 映射在生成的 game-demo 工程里测：`./game/entities/player` 和 `./game/entities/monster`。

容量相关的配置和测量方法见 [CellWorld README](../../gameplay/cellworld/README.md) 的“配置”和“测试”两节。

## 限制

- 网格固定，一个进程最多托管一个 Cell；不支持动态拆格，也没有跨多个 Cell 的原子战斗结算。
- 跨进程转发不是分布式原子操作，攻击从 Base 准入到 Cell 执行之间若发生故障，结果可能返回 `unknown`，客户端需按未知结果处理。
- 不内置玩家复活规则，死亡玩家重新进场时 HP 仍为 0，复活由业务自行实现。
- 被击杀玩家要等击杀者所在 Base 确认死亡回执后才能重新进场；回执表满会阻塞确认，需要给 `NodeConfig.MaxDeathReceipts` 留足余量并设计归档清理策略。
- 托管格的进程必须开启 `singleton.enabled`，否则 `New` 拒绝启动。租约检查与 Redis 写入并非原子操作，失租进程在本地租约彻底过期前最多可能多写成功一次，随后自行停止。
- 授权记录和出生目录保存在 Redis 而非 DataEngine 中：Redis 必须开启持久化且禁止淘汰权威键，记录丢失后无法靠 Mongo 快照在线重建，只能停写后从备份恢复；多套环境共用同一 Redis 时 `world` 名必须唯一。
- 所有节点必须使用一致的 `world`、网格和协议版本，新旧协议与 schema 不兼容，升级前需先停旧节点并做离线迁移。
- Cell 的 NATS 主题不带主题级鉴权，结算方也不复核攻击距离。NATS 必须部署在隔离内网并启用连接认证（`nats.username` / `nats.password`）。
- 回写周期不是数据丢失上限，位置、HP、Buff 和冷却按最近一次被接受的回写恢复；资产发奖依赖 `strict` 级别的死亡回执单独保障。
- Node 进入停机后，会刷新战斗面板的业务事务（如升级、穿装）将返回 `cellworld.ErrNodeStopping` 并回滚，停机前应先关闭业务准入；启动前必须先调用 `Install`，否则创建 `CellPlayer` 时会报错。
- 出生目录已占用的槽位不可改名、删除或修改规则（需离线处理旧槽），单个 `home` 最多支持 50000 个出生序号。
- 会话绑定与在场状态不落库，Base 重启后宽限计时丢失，按冷恢复重新进场；新连接接替后旧连接仍可能收到同步帧，但其 `Node.MoveSession` / `Node.AttackSession` 会返回 `cellworld.ErrStaleSession`。只要 Player 仍保留会话准入水位，包括已在场且化身相同的情况，`Node.Enter` / `Node.EnsureEntered` 都返回 `cellworld.ErrSessionRequired`。进场或重试用 `Node.AdmitSession` 携带连接身份；只读状态用 `Node.BaseStateOf`。从未绑定会话的玩家仍可无连接进场和重入，同一化身已在场时 `EnsureEntered` 仍幂等成功。
- 展示序号 `CellAttackSeq` 不落库，Base 重启后新攻击的 `Seq` 可能与已恢复回执重叠，客户端关联攻击结果必须以 `AttackID` 为准。
- 旧版 `SceneActor` 不会自动迁移为 `CellPlayer`，需按[从旧名 SceneActor 升级](#从旧名-sceneactor-升级)手工处理。
- 自带和框架测试未覆盖 Linux、跨机部署与生产 Redis HA，上线前需在目标环境自行验证。更多协议级上限（视野截断、伤害去重表、死亡索引容量）见 [CellWorld README](../../gameplay/cellworld/README.md)。
