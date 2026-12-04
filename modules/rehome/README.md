# rehome

把一名玩家从他现在所在的 game 服改绑到另一个服，并把他的档一起搬过去。服按 `sid` 区分，一次只动一名玩家。玩家自己申请换服，或者 GM、运维要把某个玩家挪到别的服时，用这个模块。合服和整服迁移是另外的流程。

```sh
roost module add rehome
roost module add enter
```

rehome 不依赖别的模块，但业务服务要满足三个条件：在 `roost.yaml` 里 `uses: [account]`，装了 `nest` 和 `manager` 两个 Mod，有玩家 TCP 接入。几乎总要同时装 enter，两个都装着时会自动接上进入前检查和到达处理。要 GM 命令就再装 gm。

gift 依赖 rehome，装 gift 时会把它一起装上。team、matchmaking、alliance、mailbox 和它有联动，见“和其他模块配合”。

装好之后，客户端发 `RehomeApply` 消息（请求体 `RehomeApplyRequest{To: 目标服 sid}`）就能申请换服。

## 几个概念

一次换服涉及源服、目标服两个 game 进程和 account 服务。后文用下面这几个词：

| 词 | 在哪 | 管什么 |
| --- | --- | --- |
| **绑定** | account 服务的角色记录 | 这名玩家现在绑在哪个服、是不是正在换服、绑定换过几代（绑定代数）。这是唯一的权威，模块经 `Directory` 接口读写它 |
| **迁出表** | 本进程内存（`Residency`） | 正在离开和已经从本进程换走的玩家。玩家一开始换服，本进程对他的新请求、进入、后台步骤立刻答“换服中”，不用等 account |
| **屏障** | DataEngine | 实体被“交出”之后，DataEngine 拒绝本进程再写这个实体，直到屏障撤销或进程退出 |
| **意图** | 玩家档里的 `PlayerDao.Rehome` | 跟着档走。只管两件事：冷却从哪一刻算起，到达只做一次。它不当栅栏用 |
| **搬档** | 两个服的 Mongo 库 | 把玩家实体的 `dbscope=sid` 文档从源服的库复制到目标服的库，改绑之后删掉源服库里的那几份 |

本地实体的 DAO 缺省是 `dbscope=sid`，物理库名是 `<库>_<sid>`，每个服一个，所以换服要搬档。`dbscope=global` 的 DAO 各服共用一份，不用搬。

## 让玩家自己申请换服

协议定义在 `protocol/def/rehome_apply.go`：

消息名是 `RehomeApply`：

| 类型 | 字段 |
| --- | --- |
| `RehomeApplyRequest` | `To`：目标服的 sid |
| `RehomeApplyResponse` | `Code`、`Reason`、`TransferID`、`To` |

玩家是谁取自认证连接，请求里不用带玩家号。`Code` 为 0 表示**已受理**，也就是换服已经在 account 登记，还没有完成。

没有推送协议。受理之后，不论最后换成没换成，服务端都会断开这名玩家的连接。客户端断线后重新选角：角色所在的服变了，就是换成了；没变，就是没换成。应答丢了也按同样的办法处理。

## 设置可去的服和冷却

模块没有配置表，也没有配置键。规则写在归工程所有的 `game/modules/rehome/rehome_rules.go` 里：

| 函数 | 作用 | 缺省 |
| --- | --- | --- |
| `TargetAllowed(from, to int32) bool` | 玩家自己申请时，能从 `from` 换到哪些 `to` | 任何别的服都可以 |
| `Cooldown() time.Duration` | 两次换服之间至少隔多久，从上一次到达算起，按业务时间 | 7 天。返回 0 或负数表示不设冷却 |

这两条只约束玩家自己的申请。规则之外还有几道关一定会生效：目标服必须是另一个服；别的功能登记的换服前检查；account 的条件，即目标服存在、开放、没有并入别的服，账号在目标服还没有角色。

`TargetAllowed` 至少要保证 `to` 和 `from` 把玩家的逻辑库映射到同一个 Mongo 上的同一个前缀。原因见“限制”。

## 从服务端发起换服

GM 或运维发起换服，用 controller 上的 `RehomeMove`：

```go
ticket, err := controller.RehomeMove(ctx, playerID, to, note)
```

它定义在 `game/controllers/rehome.go`，`*Controller` 用 `controllers.FromRegistry(registry)` 取。它和 `RehomeApply` 走同一个驱动器，区别是不受规则文件约束，可去的服和冷却都不检查。登记的检查和 account 的条件照常生效。

必须在玩家当前绑定的那个服的进程里调用。返回 `rehome.Ticket{ID, From, To}` 表示已受理。

装了 gm 时，运维命令 `gm.player.rehome` 就是调它，payload 是 `{player_id, to, note}`。返回里的 `accepted` 只表示已受理，最终结果看 account 的角色记录。

## 在换服前拦住

某些状态下不许换服，比如在队伍里、在排队、等级不够。检查分两种写法：

- 只看玩家自己的档：在自己的组件或 Player 的方法上监听实体事件 `event.RehomeApplying`。它和记意图在同一笔 Player 事务里，只做检查、不改状态。返回错误就拒绝。
- 要问别的服务或进程内状态：用 `rehome.OnApplying` 登记一个事务外的检查，并在 `rehome.OnLeaving` 里再问一次。

```go
//roost:listen priority=10
func (c *Component) OnRehomeApplying(ev event.RehomeApplying) error {
	// 只读检查。返回错误就拒绝这次换服
	return nil
}
```

事务内的检查会执行两次：申请时一次，交出实体之前复核一次。检查返回带业务码的错误时，客户端拿到那个码，否则拿到 `rehome_refused`。

## 离开前清理

用 `rehome.OnLeaving` 登记离开钩子，在里面把玩家从进程内的东西里拿出来，比如离开场景、取消排队、退订。也可以在这里向别的服务问关于他的权威事实，问到不该换的，或者问不到，都返回错误。

钩子执行时，换服已经受理，玩家已经安静下来：会话已断，先前的请求都执行完了，新请求进不来，实体还没交出。返回错误就中止这一次换服。

钩子做的事在换服被中止时不会撤回，而且源服重启后接着做时会再调一次。所以钩子要么做“留在本服也无妨”的事，要么自己能重做。

## 到达后处理

玩家第一次进入目标服时，模块做一次**到达**：清意图、记冷却起点、换服次数加一。

- 必须做到的事，比如位置回出生点、清掉只在原服有意义的状态，监听实体事件 `event.RehomeArrived`。它和到达标记在同一笔事务里，恰好一次。监听返回错误时这次到达整笔回滚，下一次进入重做。
- 可以丢的事，用 `rehome.OnArrived` 登记事务外的钩子。它在到达的事务提交之后执行，失败只记日志、不重试，可能一次都不执行。它占用登录请求的时间，要快。

## 收换服费

模块不收费，也不依赖货币。要收费就写两个实体事件监听：

1. 在 `event.RehomeApplying` 里只读地核对付得起，付不起就返回错误。
2. 在 `event.RehomeArrived` 里扣钱。换成了才扣，和到达在同一笔事务里。

不要在换服前检查里扣。申请之后换服仍可能被拒绝或中止，那笔扣款没有地方退。

## 在后台路径判断玩家归属

saga 步骤的准入、后台发放这类不经登录的路径，执行前先问这名玩家现在归哪个服：

```go
sid, moving, err := rehome.Binding(ctx, registry, playerID)
```

`moving` 为 true 时不要在任何服上替他执行，稍后再试。否则 `sid` 不是本服，就把这一步改投到那个服。它先查迁出表，必要时问 account，会等待，所以不能在 Nest 业务 worker 上调。

其他常用入口：

- 在同一个 Player 上读换服历史：`owner.Rehome().LastAt()`、`owner.Rehome().Count()`。
- 判断有没有换服意图：`owner.Dao().GetRehome().GetPendingID() != ""`。
- 让自己的某条消息在换服期间仍能得到带码的回答：在 `init` 里调 `rehome.ExemptFromGate(msgid)`。

## 自己写进入流程

没装 enter，或者自己改写了进入端点时，要自己接两处：

1. 加载 Player 之前，调 `Driver.Admit(ctx, playerID, claims)`，回答这名玩家现在能不能进本服。
2. 进入成功之后，调 `Driver.Arrive(ctx, playerID)`。

漏了这两处，换走的玩家仍能进旧服，目标服也不做到达。

驱动器用 `RehomeDriverFromRegistry(registry)` 取，它在 `game/controllers/rehome.go` 里。用 enter 模块的登记点时，直接调 enter 的 `RunEntering` / `RunEntered`，不要再手动调一次 `Admit` 和 `Arrive`。

`Admit` 的回答：

| 返回 | 含义 |
| --- | --- |
| `nil` | 放行 |
| `rehome_moving` | 正在换服，现在不能进 |
| `rehome_elsewhere` | 绑定在别的服。用 `rehome.OwnerSID(err)` 取出他现在的服 |
| `retryable` 或不带码的错误 | 现在判断不了，不放行 |

`Arrive` 在意图指向本服时做到达。意图指向别的服时，它向 account 确认那次没换成，再把意图清掉。

## 替换绑定权威、驻留表或搬档

下面三个接口可以换成自己的实现：

| 接口 | 发布方式 | 缺省实现 | 什么时候换 |
| --- | --- | --- | --- |
| `rehome.Directory` | 能力名 `game.rehome.directory` | account 服务的客户端 | 绑定不归 roost 的 account 管，或者写测试 |
| `rehome.Residency` | 能力名 `game.rehome.residency` | `LocalResidency` | 工程有自己的驻留表，按玩家记着谁在本进程 |
| `rehome.Documents` | `DriverConfig.Documents` | 经 DataEngine Mod 的 `CopyForTransfer` / `DropEntityCopy` | 各服用不同的 Mongo |

`Directory` 有六个方法：`Binding`、`Begin`、`Commit`、`Abort`，以及起服恢复用的只读批量查询 `Transfers`、`BindingsAway`。自己实现时，幂等和拒绝语义要和 account 一致，详见 `rehome_directory.go` 的注释。

`Residency` 的方法是 `Reserve`、`Quiesce`、`Depart`、`Settle`、`Where`。让自己的驻留表实现它，迁出表和驻留表才在同一把锁下，不会一边说“在本服”一边说“已迁走”。

`Documents` 的方法是 `Copy`、`Drop`。跨 Mongo 集群复制没有事务，幂等和中止要自己处理。`Copy` 收到完整的 `Move`，也要实现和缺省实现相同的代数保护，见“搬档”。

下面这些文件不要改：`rehome_driver.go`（步骤顺序和结论判定）、`rehome_directory.go` 的 `judge` / `classify`、`rehome_residency.go`、`rehome_admit.go`、`rehome_binding.go`，以及 rehome 组件 `game/components/rehome/rehome.go` 的 `Prepare` / `Arrive` / `Cancel`。

## 参考

### 服务端入口

| 入口 | 位置 | 作用 |
| --- | --- | --- |
| `Controller.RehomeMove(ctx, playerID, to, note) (rehome.Ticket, error)` | `game/controllers/rehome.go` | 服务端发起换服，不受规则文件约束 |
| `RehomeDriverFromRegistry(registry) (*rehome.Driver, error)` | `game/controllers/rehome.go` | 取本进程唯一的驱动器 |
| `Driver.Admit(ctx, playerID, claims) error` | `game/modules/rehome/rehome_admit.go` | 加载 Player 之前判断能不能进本服 |
| `Driver.Arrive(ctx, playerID) error` | `game/modules/rehome/rehome_admit.go` | 进入成功之后做到达，或对账意图 |
| `Driver.Apply(ctx, rehome.Request{PlayerID, To, Operator, Note})` | `game/modules/rehome/rehome_driver.go` | 申请。一般经 `RehomeMove` 或协议间接用到 |
| `Driver.Resume(move)` | `game/modules/rehome/rehome_driver.go` | 接着做完一次停在半路的换服。一般经 `Admit` 和恢复循环间接用到 |
| `rehome.Binding(ctx, registry, playerID) (sid int32, moving bool, err error)` | `game/modules/rehome/rehome_binding.go` | 问这名玩家现在归哪个服 |
| `rehome.AdmitMessage(registry, playerID, messageID) error` | `game/modules/rehome/rehome_residency.go` | 给工程自己的写闸门调，迁出表里的玩家一律拒绝 |
| `rehome.ExemptFromGate(messageID)` | `game/modules/rehome/rehome_residency.go` | 登记一条不受写闸门约束的消息。只在 `init` 里调 |
| `rehome.OwnerSID(err) (sid int32, ok bool)` | `game/modules/rehome/rehome.go` | 从 `rehome_elsewhere` 的拒绝里取出玩家现在的服 |
| `rehome.SelfSID(registry)` | `game/modules/rehome/rehome_binding.go` | 本进程的 sid |

### 登记点和实体事件

| 时机 | 事务之外（`game/modules/rehome/rehome_hooks.go`） | 事务之内（实体事件，`game/event/rehome.go`） |
| --- | --- | --- |
| 换服前检查 | `rehome.OnApplying(name, func(ctx, registry, move) error)`：记意图、向 account 发起之前执行。返回错误即拒绝，什么都没写 | `event.RehomeApplying{PlayerID, EntityID, ID, From, To, Epoch, Operator, NowUnixMilli}`：和记意图同一笔 Player 事务，只读。现有监听：matchmaking 优先级 20，team 优先级 10 |
| 离开时 | `rehome.OnLeaving(name, func(ctx, registry, move) error)`：玩家已安静、实体还没交出时执行。返回错误即中止。可能被重复调用 | 无 |
| 到达后 | `rehome.OnArrived(name, func(ctx, registry, arrival) error)`：到达的事务提交之后、在进入游戏的请求里执行。失败只记日志，至多一次 | `event.RehomeArrived{PlayerID, ID, From, To, Count, NowUnixMilli}`：和到达标记同一笔事务，恰好一次。返回错误则整笔回滚，下一次进入重做 |

事务外的三个登记点在实体锁之外执行。它们只能在 `init` 里登记，空名、nil、重名会直接 panic，同一个登记点里按名字顺序执行。

事务内的实体事件由 rehome 组件在 Player 上发布。别的模块在自己的组件或 Player 的方法上标 `//roost:listen [priority=N]` 监听，`roost generate` 按优先级排好顺序。

### Nest handler 和组件

三个 Nest handler 在 `game/handler/rehome_*.go`，都是 `rollback=undo`，持久级别取缺省的 async。它们由驱动器调用，不对客户端开放，参数是生成的 `view.IRehomeEntity`。

| handler | 作用 |
| --- | --- |
| `RehomePrepare` | 核对规则和事务内检查，记意图 |
| `RehomeCancel` | 按换服 ID 清意图 |
| `RehomeArrive` | 到达 |

组件通过 `Rehome()` 取，对外接口是 `view.Rehome`。逻辑、类型号 `rehome.CompTypeRehome` 和工厂登记都在 `game/components/rehome/rehome.go`。组件另有两个只读方法 `LastAt()` 和 `Count()`。

### 数据

`PlayerDao.Rehome` 的类型是 `db/def/rehome.go` 的 `RehomeState`，只落库、不下发给客户端。

| 字段 | 内容 |
| --- | --- |
| `PendingID` | 换服意图的 ID，非空表示有一份意图。至多一份 |
| `PendingFrom` / `PendingTo` | 这次意图的源服和目标服 |
| `PendingAt` | 记下意图时的业务时间（Unix 毫秒），只用于排查 |
| `ArrivedID` | 最近一次到达的换服 ID |
| `LastAt` | 最近一次到达的业务时间（Unix 毫秒），冷却从它算起。没换过服是 0 |
| `Count` | 换过几次服 |
| `PlacedID` | 宿主自己的落位进度，和意图一起清掉 |

记录大小不随换服次数增长。迁出表只在内存里，进程重启清空。

### 错误码

错误码定义在 `internal/errors/rehome.go`：

| 码 | 含义 |
| --- | --- |
| `rehome_refused` | 申请没有被接受，什么都没改。目标服不存在、没开、就是本服、不在可去的列表里，账号在目标服已有角色，或者登记的检查否决 |
| `rehome_cooldown` | 距上一次换服还不够久 |
| `rehome_moving` | 正在换服，结论未定。申请时表示已有一次在途；进入游戏时表示现在不能进，稍后重新选角 |
| `rehome_elsewhere` | 这名玩家绑定在别的服，本服不为他服务 |

另外会答框架的 `retryable`：请求没有执行，可以原样再发，比如 account 一时问不到。

### 时间预算

定义在 `rehome_driver.go` 的常量里：

| 步骤 | 上限 |
| --- | --- |
| 一次 account 调用或一笔 Nest 事务 | 5 秒 |
| 全部离开钩子合计 | 10 秒 |
| 安静下来 | 30 秒，等不到就中止 |
| 交出实体 | 30 秒，等不到就中止 |
| 受理之后、断开会话之前留给应答的时间 | 500 毫秒 |
| 搬档出错时最多做几次 | 3 次 |
| 结果未知时的重发间隔 | 从 1 秒翻倍，封顶 30 秒 |

### 日志

规则、冷却或 account 拒绝申请时记一条 Info，带玩家、目标服和码，在 `game/controllers/rehome.go` 里。受理和完成另有日志。成功日志只在提交返回之后写，幂等确认时可能重复，不能当资产流水用。

## 一次换服的流程

### 源服

驱动器是 `game/modules/rehome/rehome_driver.go` 的 `Driver`。

1. 申请的请求里：读 account 的绑定，在迁出表打上“离开中”（`Reserve`），跑事务外的换服前检查，执行 `RehomePrepare`（规则、事务内检查、记意图，一笔事务），最后向 account 发起（`Begin`：登记换服，占住目标服的名额）。到这里答“已受理”。任何一步不成，就撤标记、清意图、答拒绝原因。
2. 后台，受理之后先等 500 毫秒让应答到达客户端：
   1. 安静下来（`Quiesce`）：断开他的会话，等标记之前已准入的请求执行完。
   2. 复核：事务内检查再跑一遍。
   3. 跑离开钩子。
   4. 交出实体（`Depart`）：已准入的写入落库，从内存卸载，立起屏障。
   5. 搬档（`Documents.Copy`）：把他的文档复制到目标服的库，覆盖那里的旧副本。
   6. 向 account 提交（`Commit`），改绑到目标服。
   7. 落定：迁出表记“已迁走”，屏障保持。
   8. 删本服库里的那几份（`Documents.Drop`），只删版本仍是复制时版本的文档。
3. 后台任何一步不成，比如安静不下来、复核不过、离开钩子失败、交出失败、搬档失败、account 明确拒绝提交，就向 account 中止。已经搬过档的，先删掉写到目标服库里的副本，再撤屏障和标记，断开仍连着的会话，清意图。玩家留在本服，可以再申请。

从交出成立到提交之间，没有任何进程能写这名玩家。提交之后只有目标服能写。

### 后台步骤由 manager 执行

第 2、3 步，以及各处“重发到 account 给出结论为止”的循环，都在 `rehome.Background` 里执行（`game/modules/rehome/rehome_background.go`）。它归 `game/managers/rehome_background.go` 的 `NewRehomeBackground()`，安装时登记进 `game/managers/managers.go`，由 manager Mod 启停：

- Start 时建好，以能力名 `game.rehome.background` 发布。
- Stop 时不再接新步骤，取消在途步骤的 ctx，在停机期限内等它们返回。期限先到时返回期限错误，manager Mod 用新期限再停。

每一步、每一次重发之间的等待都看这个 ctx，包括安静下来时每 10 毫秒查看一次会话的轮询。被取消的步骤不按失败处理：不中止、不撤屏障、不清意图，和进程在那一刻崩溃一样。重启之后由恢复循环或玩家再来进入时的 `Admit` 接着做。

`Background` 不在时，申请答 `retryable`，什么都不做，`Resume` 也不做。`Managers()` 里没有这一行，或者进程正在停机，都属于这种情况。

### 源服重启之后的恢复

rehome manager 在 `Service.Init` 之后（生命周期 `service.started`）启动恢复循环 `RunRecovery`，不等玩家登录。代码在 `game/modules/rehome/rehome_recover.go`。它做两件事。

第一件是起服核对本服库里的玩家。提交之后、删源库之前崩溃，会留下 account 已经绑到别处、本服库里却还有的旧档。

- Player 起服预加载时，驱动器以 `wiringde.PreloadAdmitCapability(Player 的 kind)` 发布了预加载准入检查。它在加载之前问 account（`RoleBindingsAway`，一次至多 500 个），这样的旧档不加载。account 问不到时预加载失败，起服失败。
- Player 不预加载时，恢复循环起来后经 DataEngine 的 `ListLocalEntityIDs` 把本服库里的 Player 列一遍，只读 `_id`，不加载，同样问 account。account 问不到时每 1 秒重试。

认出来的旧档按“已迁走”落定：立屏障，补搬到他现在的服（那里已有同一版本就只是确认），按版本删本服的。那里已有别的版本时不覆盖、不删，记一条 Error 留给运维。正在换回本服的玩家，不加载也不落定。

第二件是接着做在途的换服。起来时先做一次，之后每 30 秒一次，按 account 的在途索引（`ListRoleTransfers`）把从本服发起、此刻在途、迁出表里没有的换服交给 `Resume`。account 给每次换服记一个期限 `DeadlineUnix`，缺省 10 分钟。期限之内做完的照常提交。过了期限的提交会被 account 拒绝并记为中止，驱动器按“没换成”收尾：删目标库副本、撤屏障、清意图。源服一直没起来的，由 account 的清扫到期中止。

### 目标服

玩家重新选角连到目标服。第一次进入时，`Arrive` 在一笔事务里清意图、记冷却起点、次数加一、跑事务内的到达事件；提交之后跑事务外的到达钩子。

### 搬档

缺省实现经 DataEngine Mod 的 `CopyForTransfer` 和 `DropEntityCopy`。接口是 `rehome_residency.go` 的 `Documents`，可以用 `DriverConfig.Documents` 替换。

- 只有源服写，而且只在本进程保持着这名玩家的交出屏障时写。DataEngine 拒绝在没交出的实体上复制或删除。交出保证本进程写过的都已落库，之后不再写，所以源库里的就是最终版本。
- 文档原样复制，`_version`、`_schema`、`_last_tx` 和墓碑字段都不改，目标服冷加载时从这些元数据接着用。
- 一次复制或删除涉及的全部文档在一个 Mongo 事务里。复制时目标库已有同一版本算“已在”。提交之前（他仍绑在本服）目标库已有别的版本，就覆盖它，那只能是以前留下的旧副本。
- 删除带 `_version` 条件，之后被写过的不删。删除失败会一直重发。
- 没经本进程搬档就归了别的服时，先补搬到他现在的服：那里没有才写；那里已有别的版本，就不覆盖、也不删本服的，记 Error 留给运维；补搬成功后删本服的。这包括应答丢失后 account 已提交、运维用 `accountctl` 提交、源服重启后由恢复循环或登录续做、起服核对认出旧档这几种情形。
- 他换走又换回本服时，本服库里已是目标服搬回来的新版本，不动。
- 中止时，已经搬过档的，在撤屏障之前删掉这一次写到目标服库里的副本，版本条件同上。

恢复和清理有代数保护。起服队列只作线索，出队时先向 account 复核，已经换回本服的不关会话、不搬档。复制和删除使用集合 `_dataengine_transfer_fences`，它在同一个 Mongo 部署里、第一个按服映射的 DAO 对应的不带 sid 后缀的库中，每个迁移过的实体保留一行，不设 TTL。事务按绑定代数和换服 ID 仲裁，新一轮迁入即使业务内容相同，也会让旧的删除失效。提交结果未知时才返回可能已写入的清单。删除还要匹配 `_last_tx` 和墓碑状态。

## 和其他模块配合

rehome 自带的联动：

| 一起装 | 效果 |
| --- | --- |
| enter | 登记 enter 的进入前检查（`Admit`）：正在换服答 `rehome_moving`，绑定在别的服答 `rehome_elsewhere`，判断不了不放行；源服重启后在这里把停在半路的换服接着做完。登记进入之后的钩子（`Arrive`）：做到达、对账意图，失败只记日志，不让登录失败。`EnterGame` 和 `EnterCreate` 两条消息都登记为写闸门豁免，迁出表里的玩家发它们拿到的是带码的回答，连接不会先被闸门关掉。代码在 `with/enter/game/controllers/rehome_enter.go` |
| gm | 运维命令 `gm.player.rehome`，payload `{player_id, to, note}`，调 `RehomeMove`。返回 `accepted` 只表示已受理。代码在 `with/gm/game/modules/gm/rehome.go` |

别的模块和 rehome 的联动：

| 模块 | 效果 |
| --- | --- |
| team | 在队伍里不能换服；档里有换服意图时不能建队或入队 |
| matchmaking | 有匹配状态时不能换服；有换服意图时不能排队 |
| alliance | 联盟的 saga 原生步骤执行前用 `rehome.Binding` 核对玩家归哪个服，换服中就等待，已换服就改投 |
| mailbox | 离开钩子按旧范围合并一次全服邮件。合并不成或没追平（比如邮箱满）就中止换服。到新服后由 mailbox 和 enter 的进入钩子按新范围拉取 |
| gift | 发送者正在换服或绑定在别的服时，送礼被拒，码是 `rehome_moving` 或 `rehome_elsewhere` |

## 测试

```sh
roost module verify rehome
```

模块自带的用例是离线的：account 是真实的 `service/account` 服务（进程内存储），Nest 是真实引擎配内存提交器，玩家传输和 DataEngine 是只记事件的内存桩，不经过真实的 NATS、Redis、Mongo 和实体交出实现。

## 限制

- 搬档只搬玩家实体自身的 `dbscope=sid` DAO，不搬独立实体或跨服务关系（宠物、公会、队伍、好友、场景、排行、全服邮件范围等），需要时用换服前检查拦住或在离开钩子里自行处理。
- 缺省搬档要求源服和目标服把同一个逻辑库映射到同一个 Mongo 上的同一个物理前缀，由 `TargetAllowed` 把关；各服用不同 Mongo 时要自己实现 `Documents`。运维不要清除 `_dataengine_transfer_fences` 集合。
- 源服提交后、删源库前崩溃，若目标服在此之前已写过该玩家，源库会保留旧档并立屏障、记一条 Error，需要运维对账。搬档后中止删目标副本前崩溃或迟到复制落地，会在目标库留一份旧副本，下次换到该服时会被覆盖。
- 起服核对的开销随本服玩家数增长（每 500 人一次 account 调用）；开启 Player 预加载时 account 不可达会让起服失败；未开预加载时，起服到核对完成之间加载的旧档可能被定时逻辑写入源库（不影响目标服，落定时卸载）。
- 提交、中止、撤屏障在 account 或实体无结论时会无限重发，期间该玩家在任何服都进不去；停机时取消并留给重启恢复。恢复循环和登录 `Admit` 会续做在途换服，`rehome.Binding` 不会触发恢复，且在本进程无记录时会查 account。
- 意图和到达事务采用缺省的 async 持久级别。整机掉电可能丢掉已向 account 发起的意图，导致目标服到达时不起冷却、不跑到达钩子。
- 迁出表在内存中随迁出人数增长，重启清空，“已迁走”记录 30 秒内直接回答，超时后向 account 核对。缺省迁出表按 `access.player.write_gate` 发布写闸门，工程已有写闸门时要自己调 `rehome.AdmitMessage`。
- 缺省 `LocalResidency` 的“安静下来”有两个边界：推送失败被传输提前摘掉的连接其 handler 可能未返回；独立 Gate 下经 Game Ingress 转发的请求未验证。被断开取消的请求如果已发出外部调用，离开钩子需向外部服务查含在途操作的事实；跨服务关系需要完全冻结时要另做业务协议。
- 受理后不论最终成败都会在 500 毫秒宽限后断开会话，没有换服进度推送；客户端以断线后重新选角看到的绑定服为准。换服被离开钩子（如 mailbox 满箱）中止时客户端没有专门提示码，原因只在服务端日志和中止 reason 里。
- 离开钩子的副作用在中止时不会撤回，且重启续做时会重调；事务外的到达钩子至多执行一次，可能一次都不执行。
- 不要绕开模块直接调 account 换服接口或 `accountctl transfer-role commit` 改绑在线玩家，否则可能双写；人工了结的前提见 [玩家换服迁移](../../docs/operations/player-migration.md) 的“运维：查看与人工了结”一节。经 `accountctl` 换服不会记意图，目标服不做到达、不起冷却。
- account 部署在 Redis Cluster 上时，`key_prefix` 必须带 hash tag（如 `{acct}`）。合服时若被并走的服存在在途换服会被拒绝，需先 `accountctl transfer-role abort` 或等其超时中止。
- 升级时要先暂停新换服并排空在途换服，再同时更新框架与各服的 rehome 模块。
- 模块不收费，不做批量换服或合服，不记录“最初的服”（换服后原服 claim 变为当前绑定服），同一玩家同一时刻至多一次换服在途。
