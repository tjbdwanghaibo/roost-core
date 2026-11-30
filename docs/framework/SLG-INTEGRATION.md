# SLG 框架学习与验收

这本手册把 SLG 的主要业务路径对到 core 的正式接口上，帮你用 core 写一个 SLG 后端。第一部分“学习”按建造、行军、抢地、跨服联盟活动这些场景，讲框架怎么用、为什么这样设计，并给出可编译的调用示例。第二部分“验收”说明每个脚本证明到哪一步。准备用 core 做 SLG，或者要确认某条 SLG 链路框架保证到哪一步时，读这本手册。

最快的上手方式是生成并保留练习工程，再按 §3.2 的顺序读代码：

```bash
ROOST_SLG_KEEP=1 bash scripts/test-slg-generated.sh
```

建筑数值、兵种、战斗规则、赛季政策和部署容量都由游戏自己定义。框架和生成器不带任何 SLG 规则，也不生成下面这些业务文件。文中的业务夹具只是学习和验收用的样例，完整的参考应用是 [game-demo](../../demo/README.md)。另一类游戏的手册见 [MMORPG](MMORPG-INTEGRATION.md)。

## 第一部分：学习

### 1. 读者与阅读顺序

这本手册写给准备用 core 做 SLG 的后端工程师。先读[入门](../GETTING-STARTED.md)，然后按下面的顺序实践：

1. 一个玩家建造、行军。
2. 两名玩家抢地。
3. 联盟、跨服。
4. 战斗与结算。
5. 恢复。

前两步有可运行的生成工程，是事务入门（§3～§6）。联盟、跨服和活动结算有可运行的联合链路，使用真实依赖，把联盟权威、视野和活动奖励串成一条链路（§7）。战斗和其余路线，从 game-demo 的现成接法学（§8）。

### 2. 状态归谁

先确定每份状态属于谁，再选框架模块：

| 概念 | 在 SLG 中表示什么 | 正确用法 |
| --- | --- | --- |
| Entity | 玩家、地块、联盟等有身份和生命周期的业务对象 | 存权威状态，是 Nest 取锁与事务的参与者 |
| DAO | 资源、队列、等级、归属、领奖事实和期限的持久字段 | 只在事务内用生成的 mutator 修改，不暴露可写的底层 map 绕过脏跟踪 |
| Component | 对 DAO 的业务操作，如背包、城建、地图、计时 | 封装规则，不另存一份会与 DAO 分叉的权威状态 |
| Nest + Sender | 按实体调度，取锁、undo、提交与回复 | 端点鉴权后调用生成的 Sender；多实体一次传入全部已知参与者 |
| DataEngine + WAL | 持久提交、异步投影、恢复与屏障 | 分清内存完成、WAL durable 与 Mongo 可见，不用删 WAL 解决失败 |
| EntitySync + Interest | 把已可见状态发给有权观察的客户端 | AOI 是派生索引；客户端应用全量 / 增量，不能反向决定服务器权威 |
| 实体定时器（Entity timer） | DAO 里保存的期限，加一个只索引已加载实体的 Driver | 资源与期限在同一事务提交；离线补算由业务按 `Fire` 信息计算 |
| Service / Remote / Mirror / Saga | 邮件排行等独立服务、跨服实体读写、镜像与多步补偿 | 先选状态拥有者；Mirror 不授予写权，持实体锁期间不做远端 I/O |

一次请求从进来到同步给客户端，经过这些环节：

```mermaid
flowchart LR
    A[已鉴权请求] --> B[生成 Sender]
    B --> C[Nest 按实体取锁]
    C --> D[组件规则与 DAO mutator]
    D --> E[WAL 提交与恢复边界]
    E --> F[Mongo 投影 / effect]
    E --> G[提交门后的同步]
    G --> H[Interest / AOI 筛选客户端]
```

图里的**提交门**跟着 durability、watermark 和持久化装配工作，回复的时机由 handler 的 durability 决定：

| durability | 用在哪 | 什么时候回复 |
| --- | --- | --- |
| `async`（缺省） | 普通业务 handler | 记录写进 WAL 文件就回复。进程崩溃不丢，整机掉电可能丢最后一个组提交间隔 |
| `pipelined` | 原服到账 `AllianceCredit`，回复之后对方马上标完成（§7.3） | fsync 之后才回复 |

两种都不保证回复时 Mongo 已经投影完。细节见 [DataEngine](guide/03-dataengine.md)。

### 3. 跑通建造、行军与抢地

工程的组织方式是“装模块，只手写模块没覆盖的部分”。玩家金币归 `wallet` 模块：建造、研究、抢地的扣费，取消时的退款，离线收益和原服奖励的到账，都走 `Wallet().Add`。队列、抢地、离线收益、联盟活动的教学消费者，以及原服奖励在 Player 上的永久到账回执，仍然是手写的（见 §3.5）。

#### 3.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_SLG_KEEP=1 bash scripts/test-slg-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成工程在其中的 `project/`。脚本做的事，就是一个新工程的接入步骤：

1. 建工程：`roost project new slg-practice -module example.com/slg-practice -template game`。
2. 装模块和实体：
   - `roost module add wallet`。脚本经公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) `add` 来装。Player 实体和主 DAO 来自 game 模板，wallet 把 `Wallet` / `WalletLedger` 装在 `PlayerDao` 上。
   - `roost add timer --entity Player`、`roost add entity Tile`、`roost add dao Tile --entity Tile`。
   - 联盟活动（§7）再加 `roost add mod remote_entity -service game`、`roost add entity AllianceAuthority`、`roost add dao AllianceAuthority --entity AllianceAuthority`。
3. 填 DAO 字段：
   - `db/def/player.go`：字段加在 `PlayerDao` 末尾、wallet 字段之后。不再加金币字段。原服奖励的永久到账回执加玩法前缀，写成 `SLGReceipts`（见 §7.3）。
   - `db/def/tile.go`。
   - `db/def/alliance_authority.go`：把骨架的 `dbscope=sid` 换成 `dbscope=global`。
   - 骨架的逻辑库 `db=main` 不改。
4. 改实体注解：
   - `game/entities/tile/entity.go` 的 `category=entity.EntityCategoryOther` 改成 `category=entity.EntityCategoryWorld`。地块是被许多玩家争用的世界对象，锁序要低于 Player。
   - `game/entities/alliance_authority/entity.go` 改成 Remote 托管（§7.4）。
5. 写业务代码：
   - 定时器回调 `game/entities/player/timer_handlers.go`。
   - handler `game/handler/slg_tasks.go`、`alliance_rewards.go`、`alliance_authority.go`。
   - 联盟业务包 `game/modules/alliance/`（`alliance.go`、`rpc_budget.go`）。
6. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> slg`。它安装业务 PB、已鉴权 TCP → Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读出。
7. 运行 `roost generate`，生成组件、访问器和 Sender。生成文件不要手改。

#### 3.2 阅读顺序

进入 `project/` 后按这个顺序读：

1. `db/def/player.go`、`db/def/tile.go`：玩家的等级、队列、期限和地块拥有者分开存放。金币是 wallet 装的 `Wallet`。地块权威不放进 AOI。
2. `game/handler/slg_tasks.go`：
   - 业务 handler 的参数接口。生成的 `view.PlayerEntity` 带 `Dao()` 和 `Wallet()`，再加上 `TimerComp()`。
   - 扣费函数 `slgPay`，就是 `Wallet().Add(-cost)`，不留回执。
   - `rollback=undo` 标记（durability 用缺省的 async）和多实体参数。
3. `game/entities/player/timer_handlers.go`：建造完成怎样登记下一段行军，研究怎样独立到期，离线收益怎样封顶。
4. `game/handler/syncsender/`：生成的 Sender 怎样把目标 ID 和业务参数交给 Nest。业务只调用它，不手改。
5. `game/handler/slg_tasks_test.go`：并发抢同一地块、取消重放、失败回滚、DAO 水合后的补触发。

学习主线是这两份源码：[业务 handler](../../scripts/testdata/slg/tasks.go.txt) 和[定时器回调](../../scripts/testdata/slg/timer_handlers.go.txt)。

#### 3.3 用 Sender 调用

把下面的文件放进保留下来的生成工程（例如 `internal/slgflow/flow.go`）就能编译。`client` 是当前服务的 Nest 客户端，参数里的 EntityID 都是完整 ID：

```go
package slgflow

import (
	"context"

	syncsender "example.com/slg-practice/game/handler/syncsender"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
)

func buildResearchAndClaim(ctx context.Context, client nest.Client, playerEntityID, tileEntityID int64) (bool, error) {
	s := syncsender.NewSlgTasksSender(client)
	// 建造到 1 级，完工后向示例目的地 501 行军；返回实体内的定时器节点 ID。
	timerID, err := s.Sync_SLGStart(ctx, playerEntityID, 1, 501)
	if err != nil {
		return false, err
	}
	// 独立的研究队列，可与建造同时推进。
	if _, err := s.Sync_SLGResearch(ctx, playerEntityID, 1); err != nil {
		return false, err
	}
	// 取消建造；重复取消不重复退款。
	if _, err := s.Sync_SLGCancel(ctx, playerEntityID, timerID); err != nil {
		return false, err
	}
	// 玩家与 Tile 同一事务：只有拿到归属的一方支付，重放不再支付。
	return s.MultiSync_SLGClaimTile(ctx, playerEntityID, tileEntityID)
}
```

`timerID` 是实体内的定时器节点 ID，和玩家 ID 无关。路由要用 `entity.BuildEntityID` 构造的完整 EntityID。账号 ID、裸 PlayerID 和完整 EntityID 不要混用。

示例只演示调用方式。实际代码里每次调用的错误都要按业务分别处理。

#### 3.4 场景与对应的框架契约

`slg_tasks_test.go` 等用例覆盖下面这些场景。表里的数值都是样例，不是框架规则。各场景能证明到哪一步，见 §11。

| 场景 | 业务选择 | 学到的框架契约 |
| --- | --- | --- |
| 建造 → 行军 → 抵达 | 一个建造队列，建造扣 10 金，2 秒完成后登记 5 秒行军；目标坐标限定在示例范围内 | 生成 Sender → Nest → DAO 与期限同事务；回调创建的下一阶段仍进入驱动索引 |
| 重放、取消与退款 | 目标建筑等级单调递增；已完成等级的重放不扣款；取消未完成节点只退款一次 | 重复调用不重复改变业务事实，取消的节点不再触发 |
| 独立研究队列 | 研究扣 5 金、3 秒完成，可与建造同时推进；目标等级重放不扣款 | 同一实体多个期限独立到期，不相互覆盖或提前触发 |
| 建造事务失败 | 业务返回错误，整次建造不成立 | 资源、待建节点、节点种子和提交后的驱动索引都回滚，不存在独立的内存期限 |
| 离线资源产出 | 一次回调按 Deadline / Now / Interval 补算，最多补 10 期，库存上限 1000 | DAO 序列化重建后只补触发一次，之后从当前业务时间恢复周期；补算公式和上限由业务提供 |
| 两名玩家抢占同一地块 | Tile 在 World 锁档，Player 在更高锁档；地块只能有一个拥有者，获胜者支付 1 金 | 多实体 Sender 和锁顺序；并发竞争只有一人获胜，归属与扣款一起提交，拥有者重放不再支付 |
| 原服奖励越过 wallet 窗口仍只发一次（`TestSLGAllianceRewardOnceBeyondWalletWindow`） | 原服奖励到账 10 金后、原服记 Delivered 之前重投；重投之前这名玩家又有 129 笔带业务键的入账（wallet 自带的 `WalletGrant`） | 跨服奖励“这一笔做过没有”看 Player 上的永久到账回执，不看 wallet 的 128 条回执窗口：重投不加钱，同身份改金额被拒（§7.3） |
| 到账回复在记录持久之后（`TestSLGAllianceCreditRepliesOnlyAfterItsRecordIsDurable`） | 提交器替身按 WAL 语义建模：async 只写进页缓存、pipelined 等用例 fsync 才完成票据；到账回复后才轮到原服标完成 | `AllianceCredit` 声明 `durability=pipelined`：持久之前不回复，标完成时到账记录已持久；退回 async 时报 `credit replied while its WAL record (durability=async) was not durable`（§7.3） |
| 公共 Robot 网络闭环（`TestSLGRobotBusiness`） | 经 loopback TCP / PB 发本玩法的业务命令：业务闭环、结算重试、TCP 重连与拒绝路径 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路；鉴权与提交器是替身（[Robot](ROBOT.md)） |

#### 3.5 金币与原服奖励的判重

金币在 wallet 的 `Wallet.Coins` 里。建造、研究、抢地的扣费，取消的退款，离线收益的入账，用的都是不留回执的 `Wallet().Add`。“这一次做过没有”由业务事实保证：目标等级、待完成队列号、地块归属。事务失败时，wallet 余额随整笔一起回滚。

测试夹具用 `Wallet().Add(50)` 给玩家起步。读用例时，各场景的余额断言如下：

| 用例 | 余额断言 |
| --- | --- |
| `ConstructionMarchAndReplay`、`CancelRefundAndRefusal`、`FailureRollsBackResourcesAndDeadline`、`ResearchAndConstructionUseIndependentQueues`、`RobotBusiness` | `Wallet.Coins` 为 40 / 50 / 35 |
| `OfflineIncomeIsBusinessBounded` | 冷加载补发后 60，再过一期 61。收益在定时器回调里 `Wallet().Add`，封顶 1000、最多补 10 期 |
| `TwoPlayersCompeteForOneTile` | 两人 `Wallet.Coins` 之和 99。获胜者在同一笔 `[Player, Tile]` 事务里 `Wallet().Add(-1)` |
| `TestSLGAlliancePlayerDelivery`（真实依赖） | 冷加载后读到 `{HomeSID, Coins 10, Receipts{窗口: 10}}`。永久回执在 Player 的 `SLGReceipts` 上，恰好一条、金额 10。同窗口改金额、错服都被拒。回执满 128 条后拒绝新身份 |
| `TestSLGAllianceRewardOnceBeyondWalletWindow` | 到账 10 金（余额 60）→ 129 笔带键 `WalletGrant`（余额 189）→ 同身份重投后余额仍是 189 → 同身份改金额被拒，余额仍是 189 |

原服奖励到账没有用 `Wallet().Apply(业务键)`。`Apply` 只记住最近 128 次带键的加减（`wallet.ReceiptWindow`）。如果原服还没记 Delivered 就重投，而这期间这名玩家又有超过 128 笔带键入账，旧的键已被淘汰，金币会再发一次。

所以 `AllianceCredit` 在 Player 上记永久到账回执 `SLGReceipts`（活动身份 → 金额），入账用 `Wallet().Add`。这和 §9 的原则一致：长期幂等靠实体上的持久事实。[wallet 模块](../../modules/wallet/README.md)的说明也是这样建议的：要长期只发一次，由调用方记事实，然后用 `Add`。

永久回执的规则：

- 同一个身份重试时，金额必须和第一次一致，否则拒绝。
- 回执满 128 条后拒绝新身份，不淘汰旧身份。

内部核对用的 handler `AllianceWallet` 不带参数，返回 `{Home, Coins, Receipts}` 的 JSON，其中 `Receipts` 是永久回执本身的 JSON。它只给内部恢复核对用，不能把永久回执同步给客户端。

### 4. 建造完成后接行军

`handlerSLGStart` 在一个事务里做完这些事：检查等级和金币，扣款，用 `NewTimer` 创建建造期限，把节点 ID 记为 pending。扣款、pending 和期限节点都在 Player DAO 上（wallet 的 `Wallet` 也是 Player DAO 的字段），所以要么一起提交，要么一起回滚。不会出现“钱扣了、期限没登记”的中间态。

到期后，驱动给这个 Player 投递生成的 Tick 消息。Tick handler 在同一实体的 Nest 锁和 undo 边界里执行 Host 回调。建造回调升级、清掉 pending，再用 `NewTimer` 登记行军。

回调里的这些操作共享当前 Tick 的调度视图：

- 内层操作不各自报告。最外层 Tick 收尾后才报告一次新的最早期限，驱动据此继续投递。所以新登记的行军不会被外层的旧报告覆盖。
- 回调里 `Timer` / `Timers` 读的也是这份视图，刚登记的节点立即可见。“没有就建一个”在一次 Tick 内不会重复登记。
- 回调之外，`Timer` / `Timers` 读的是 DAO。

用法见[业务时间与实体定时器](guide/10-time.md)的“按实体的持久定时器”一节，实现契约见[实现篇](impl/10-time.md)的“按实体的持久定时器驱动”一节。

多队列不是多个后台 goroutine。建造、研究和行军是同一个 Player DAO 里的不同节点，各自有独立的期限。

离线实体不会被准点唤醒。重新加载后，到期的节点只触发一次。`Fire.Now`、`Deadline`、`Interval`、`Overdue` 留给业务做补算，本例最多补 10 期。重复触发、加速和取消的退款政策，要由业务状态机约束。本例用目标等级和 pending 节点 ID 作为幂等事实。

### 5. 抢地：多实体事务与锁顺序

`handlerSLGClaimTile(player, tile)` 先检查地块是否空闲、玩家资源够不够，再在同一个事务里改归属并扣款。竞争者看到地块已被占领时不扣款。已经是拥有者的重放直接返回成功。

归属和扣款必须在同一个事务里。拆成两次请求的话，任何一次失败或重放都会留下“地占了钱没扣”或“钱扣了地没占”。

锁顺序由 Nest 按参与者的分类决定。分类的取值就是锁序等级，取锁从低到高，见[分类常量](../../framework/entity/category_order.go)。本例把 Tile 改为 World，Player 保持模板的 Other，所以 Player 在更高的锁档。两个玩家同时抢同一块地时，都先取地块锁，不会交叉死锁。

已知的参与者一次传给多实体 Sender。涉及其他服务的流程拆成 Saga。

不要在持有玩家锁的 handler 里再发同步 Nest 请求去倒序取地块锁。框架会拒绝 handler 内的同步 Nest 请求，返回 `ErrSyncInHandler`；异步投递返回 `ErrAsyncInHandler`。这项检查在 `framework/nest/client.go` 的 `validateClientDispatch` 里。

### 6. 在定时器回调里改状态

定时器回调只做三件事：改自己已锁实体的 DAO、操作本实体的定时器、记录 effect。

- 交易、战斗结算这类要其他实体一起变化的，交给多实体 Nest handler。
- 要调用其他服务的，用事务性 effect 或 Saga。回调持锁期间不做同步 I/O。

### 7. 跨服联盟活动

SLG 的跨服部分以“跨服联盟活动 / 国战”为主线，串起三件事：

- 跨服：谁能写联盟。
- 视野：谁能看到什么。
- 活动：活动贡献怎样变成原服玩家的奖励。

本节先分清框架已有、业务要做和框架没有的部分，再用一条可运行的联合链路讲接法。这条链路用 `ROOST_SLG_REAL=1` 运行，见 §12。

#### 7.1 框架与业务的分工

| 方向 | 框架已有（正式接口） | 业务要做 | 框架没有 |
| --- | --- | --- | --- |
| 跨服联盟 / 国战权威 | Remote 托管实体的 owner / lease / fence：`ClaimRemoteOwnership`、`EnterRemoteSharedMode`、`TransferRemoteOwnership`，旧 owner 的写入被拒（[Remote 指南](guide/05-remote-mirror.md)）；Mirror 只读快照；跨服务多步协作用 [Saga](guide/06-saga.md) / effect | 联盟成员、权限、贡献意图这些业务事实和它们的条件更新；名称唯一、成员上限等唯一性规则 | 自动选主后的业务续跑策略；玩家（Player）随联盟跨 sid 迁移。本例只演练显式交接，不覆盖 lease 中途过期和跨机分区 |
| 战争迷雾 / 侦察 / 联盟视野 | Interest 的关系视野（`DefineRelationView` / `AttachView` / `DetachView` / `SetViewMembers`），多个来源按对象归并，最后一个来源撤销才退订；Block AOI 与 `SpatialComponent.MoveWithObservedBlocks`；Profile 字段白名单；Manager 的 `HoldSession` / `ReadySession`；`entitysync.Decoder`（内含 `frame.Receiver`）拒绝旧 epoch 帧（[Block AOI](INTEREST-BLOCK-AOI.md)、[Sync](guide/04-sync.md)） | 由侦察 / 迷雾规则产生“谁对什么有权”的授权；权限读取失败时先停发布；不可见对象的敏感字段不下发 | 跨服撤权传播协议：每服的 Interest 只管本服会话，权限变化怎样通知各服、允许多大延迟由业务定义。已经下发给客户端的信息无法收回，held 只停止后续发布 |
| 赛季 / 联盟活动 / 跨服积分 | [activity 协调器](../../service/activity/)：`OpenActivity`、`NotifyPhase`、`ApplyProgress`（按请求身份去重，去重只在 `ReservationTTL` 内有效）、`OwedDispatches` / `AttemptDispatch` / `AckDispatch`；demo 的 [ActivityRunner](../../demo/internal/service/game/activity.go.tmpl) 是接线参考 | 窗口身份；参与服集合（从活动组与存活事实取得）；持久贡献意图与补报；结算前冻结；原服奖励义务账本与 Player 永久到账回执；补发与人工对账政策 | 贡献意图 / 补报的通用组件，要业务自己持久化；Redis 义务账本与 Player DAO 之间的分布式原子事务，只能“先持久接收义务、再可重试到账”；常驻的原服补发调度 |

每个方向都要想清楚下面这些问题：

- 跨服联盟 / 国战：哪个进程能写，旧 owner 怎样被 fence 拒绝；失败怎样补偿，结果未知时怎样按身份查询；Mirror 陈旧时不能凭快照越权写；重复消息不能重复扣兵或发奖。
- 视野：空间候选和侦察权限是两回事；退盟只撤关系来源，别的来源仍命中时对象保留，最后一个来源撤销才退订；不可见单位的敏感字段不能先下发再让客户端隐藏。
- 活动：窗口身份、参与服集合、阶段推进、贡献身份、累计榜乱序、结算确认、邮件与最终领奖各在什么时候完成；服离线、重启和人工补发怎样收口。

跨服按这个顺序学：

1. 先标出每个状态的 owner sid。
2. 读 Remote 的正式写和 Mirror 读取。
3. 从 [gift 模块](../../modules/gift/README.md)的 Saga `gift_item` 学原服事务与跨服 Saga。

`scripts/test-remote-generated.sh` 验证 Remote 路径。MMORPG 手册的“双 sid 跨服赠礼”一节验证另一条多进程协作路径（[MMORPG](MMORPG-INTEGRATION.md)）。两者覆盖的东西不同，不能互相代替。

视野按这个顺序学：权威位置与权限 → 空间候选 → 各来源归并 → Profile 字段白名单 → 提交后发布 → 客户端 Full / 增量。

`SpatialComponent.MoveWithObservedBlocks` 表达的是“位置唯一，另有多块被观察”，它本身不实现战争迷雾。先读 [interest_test](../../framework/sync/entitysync/policy/interest_test.go) 里的来源交接、回滚与发布屏障，再跑下面的命令，学正式生成 DAO 的接法：

```sh
ROOST_NEST_GAME_RACE=1 bash scripts/perf/nest-game.sh --check-spatial
```

活动按 demo 的 `ActivityRunner` 学：

1. `openWindow` 调 `OpenActivity`。expected 集合按活动组与存活查询取得。路由分组里的服此刻不一定在线。
2. 本服 World 的持久期限到点后，`NotifyPhaseDue` 通知协调器。协调器不靠自己的时钟启动阶段，第一个服通知后才开始宽限窗口（[types.go](../../service/activity/types.go)）。
3. 业务的成功事实形成稳定的贡献身份，经 `Contribute` 上报。上报时核对活动窗口，榜单保留较大的累计值。demo 的贡献是尽力而为，失败后不补报。赛季要求不漏计时，按 §7.3 的联合链路做持久意图与补报。不要用重新执行领奖来补贡献。
4. `AttemptDispatch` 取得结算投递，`settle` 发奖后调 `AckDispatch`。投递确认只说明原服收到了，玩家是否到账要看邮件或 Player 上的幂等事实。服务的去重窗口有期限，代替不了永久账本。
5. 故障练习至少包括：重复与跨窗贡献、晚到的累计值、一个服未通知、结算投递中断、发邮件成功但确认丢失、玩家重复领取。重开投递、排除失联目标或补发，要有明确的业务授权与审计。不要默认删账本重跑。

#### 7.2 生成工程并按顺序阅读

下面的命令生成并保留工程。工程里已有这条链路的全部业务文件，包括 §3.1 第 2 步的 `add mod remote_entity` 与 `AllianceAuthority`：

```sh
ROOST_SLG_KEEP=1 bash scripts/test-slg-generated.sh
```

加上 `ROOST_SLG_REAL=1` 时，脚本还会把真实依赖测试复制进 `game/modules/alliance/`。

按顺序读：

1. `game/modules/alliance/alliance.go`（源 [alliance.go](../../scripts/testdata/slg/alliance/alliance.go)）：联盟成员与贡献意图（`contribute` / `revoke` / `freeze`）、补报（`drain`）、阶段屏障（`phase`）、原服奖励义务（`home.receive`）与有界补发（`home.deliverPending`）。
2. `game/handler/alliance_rewards.go`（源 [alliance_rewards.go.txt](../../scripts/testdata/slg/alliance_rewards.go.txt)）：Player 建档 `AllianceHomeInit` 与到账 `AllianceCredit`。到账先查 Player 上的永久到账回执 `SLGReceipts`（活动身份 → 金额），没有才 `Wallet().Add(金额)` 并写回执。余额与回执在同一笔事务里，`durability=pipelined`，fsync 之后才回复（见 §7.3）。查询 `AllianceWallet` 与 Remote 权威读 `AllianceRemoteRead` 是 `durability=memory`。
3. `game/handler/alliance_authority.go`（源 [alliance_authority.go.txt](../../scripts/testdata/slg/alliance_authority.go.txt)）：Remote 托管的联盟权威，读与条件写 `AllianceRemoteRead` / `AllianceRemoteCAS`。
4. `game/modules/alliance/rpc_budget.go`（源 [rpc_budget.go](../../scripts/testdata/slg/alliance/rpc_budget.go)）：业务自己注册普通 Bus RPC 时用的接收端预算 `receiverBudget`（§7.7）。
5. 测试（源 [alliance/](../../scripts/testdata/slg/alliance/)）：
   - `runtime_test.go`：协调器子进程、NATS 总线与视野接线。
   - `alliance_test.go`：连续流程与断言。
   - `fog_test.go`：用 Receiver 解码视野帧。
   - `player_*_test.go`：Player 的 WAL / Mongo 接线与 SIGKILL 恢复。
   - `remote_*_test.go`：Remote 装配、业务 CAS 适配器与 owner 交接。
   - `rpc_budget_test.go`：接收端预算，纯内存一条、真实 NATS 一条。

本例的教学规则如下，数值都是样例：

- Alice 静态归属 sid 1000，Bob 静态归属 sid 1001。一个联盟、一个固定赛季窗口、一个公开据点。
- 可信战斗权威每确认一个唯一战果，贡献 10 分。本例不实现战斗判胜负。
- 退盟后拒绝新贡献，已获准的贡献保留。
- 每个窗口最多 128 个战果，原服最多 128 个窗口回执，Player 最多 128 条永久到账回执。满后拒绝，不删除旧身份，也不靠 wallet 的回执窗口去重。
- 客户端不能提供 sid、得分、战果成功或奖励金额。

#### 7.3 状态归属与调用方式

```mermaid
sequenceDiagram
    participant H as 两个原服
    participant A as 联盟权威（业务 CAS / Remote 实体）
    participant V as 本服 Interest 视野
    participant C as 活动协调器（独立进程）
    participant R as 原服奖励义务账本
    participant P as 原服 Player（文件 WAL；到账 pipelined）
    H->>A: 已鉴权角色 + 静态 sid + 唯一战果
    A->>A: 一次条件更新里校验成员并记录贡献意图
    A->>V: 按已提交的成员权限重建 alliance 来源
    A->>C: ApplyProgress（窗口、玩家、战果身份）
    A->>A: 成功后标记已报；freeze 停止准入
    H->>C: 两个服分别 NotifyPhase
    H->>C: OwedDispatches / AttemptDispatch
    H->>R: 按窗口写不可变奖励义务，成功后 AckDispatch
    R->>P: deliverPending → AllianceCredit（永久回执 + wallet Add 同事务）
```

| 业务状态 | 拥有者与框架接法 | 调用与失败处理 |
| --- | --- | --- |
| 成员、静态原服、贡献意图 | 联盟权威。基础入口用 `versionstore.NewRedisStore`，Remote 入口用生成的 Remote 托管实体 | `contribute` 在同一次条件更新里校验成员并记录意图。`revoke` 和它经同一个版本串行裁决。回调只算状态，不做 RPC。同身份重试查回旧事实，换玩家复用身份被拒 |
| 贡献补报 | 联盟意图 + `activity.Coordinator.ApplyProgress` | `drain` 在条件更新之外调用 RPC，成功才标记已报。回复丢失时用原来的 `Key + 玩家 + 战果身份` 重试，协调器按请求身份去重。意图存在超过协调器的 `ReservationTTL` 就停止自动补报、转人工对账，不换身份重加 |
| 活动阶段 | 本服业务时间线 + 协调器 expected 集合 | `freeze` 之后，`phase` 要求全部意图已报才 `NotifyPhase`，否则结算会截断未报的战果。一个服通知时活动仍是 collecting，两个服都通知后完成。本例 expected 固定为 1000 / 1001 |
| 原服奖励义务 | 按 sid 分开的业务 `versionstore` 记录 | `receive` 核对投递的目标 sid、窗口、完成原因与冻结状态，从冻结的意图算出本服玩家积分，按窗口写不可变清单。写成功才 ACK。重投返回原记录，不提升版本；同窗口清单变化被拒 |
| Player 金币到账 | 原服 Player DAO：手写的永久到账回执 `SLGReceipts` 加 wallet 余额。生成 Sender `Sync_AllianceCredit` → Nest（pipelined）→ 查回执，没有才 `Wallet().Add(金额)` | 余额与永久回执在同一事务里。同窗口同金额返回当前余额，不再加钱；改金额与错服被拒。满 128 条拒新身份，不淘汰旧身份 |

**补报截止必须等于协调器配置的 `ReservationTTL`。** 协调器的去重只在这段时间内有效，晚于它补报会把同一战果计两次。夹具里 `newAlliance` 的 `reservationTTL` 参数传协调器配置用的 `coordinatorReservationTTL`，本例是 1 小时。传零值时和 `activity.New` 一样取 `activity.DefaultReservationTTL`（30 分钟），所以照抄默认配置时截止就是 30 分钟。

义务账本和 Player 是两个存储，之间没有跨存储的原子事务。`deliverPending` 先到账、再标记完成。中间崩溃时，恢复会重投同一身份，由 Player 上的永久回执去重。重投隔多久、这名玩家期间又有多少笔 wallet 带键入账，都不影响去重。不要改用 wallet 的 `Apply` 去重：它的回执窗口只保留最近 128 次带键加减（§3.5）。

`AllianceCredit` 用 `durability=pipelined`，确认在落盘之后：到账记录入队后先放 Player 锁，fsync 之后才回复。所以 `deliverPending` 标完成时，这笔到账已经持久。整机掉电也不会出现“义务已标完成、到账却丢了”。

pipelined 对工程有两个要求：

- 提交器要支持 pipelined（`Enqueue` / `DurableLSN`）。正式 DataEngine 的 Projector 支持。
- 工程写了非空的 `nest.pipelined.allowlist` 时，要把这个 handler 列进去。生成工程缺省 `allowlist: []`，表示全部允许。

协调器的 ACK 只表示原服已经持久接收了“谁应得多少”的义务，玩家还没到账。ACK 之后 `OwedDispatches` 为空，恢复要从原服义务账本找工作。`deliverPending` 按窗口和玩家排序，每次最多处理 `limit` 个窗口，`limit` 取 1～128。不要靠协调器的索引或内存里的待发列表恢复。

本例是受信任的内部调用，不是公网领奖接口。常驻补发调度、义务归档、邮件附件与 Saga 资产协作还要业务自己接入。

#### 7.4 联盟权威放进 Remote 托管实体

| 步骤 | 接法 | 要核对的事实 |
| --- | --- | --- |
| 生成 | `roost add mod remote_entity -service game`、`roost add entity AllianceAuthority`、`roost add dao AllianceAuthority --entity AllianceAuthority`。实体注解改为 `category=entity.EntityCategoryRemote remote=managed`，嵌入 `*entity.RemoteEntityBase`；DAO 写 `db=main dbscope=global` | 三处一起改，再 `roost generate`。`dbscope=sid` 会被生成器拒绝。Remote 托管实体不能挂本地实体定时器 |
| 装配 | `NewMongoCommitter` → `NewBackend` → `BindDatabaseMap`（Remote 先于投影启动，所以提前绑）→ `Assemble`；`MongoStore.SetRemoteProjection`（再绑同一张表是无操作）；Runtime 与 Nest 注入同一个 Remote Manager | 自建装配时，Remote 存储与 DataEngine 投影必须用同一张库名映射，规则和 wiring 装配一样。任一边没有这张表，读写带库名的 DAO 文档会直接返回 `dataengine.ErrDatabaseMapNotBound`，不会按逻辑名 `main` 写进共享环境里名为 `main` 的库 |
| 读写 | 生成 Sender `Sync_AllianceRemoteRead` / `Sync_AllianceRemoteCAS`；联盟全部事实存为一个 DAO 字段 | 业务版本只管条件更新，代替不了 Remote 的 marker / route / lock fence。只有明确的版本冲突才重读重算，其他错误直接返回。结果未知时不要盲目重执行 |
| 首次拥有 | `ClaimRemoteOwnership`；返回的 lease 未共享时再 `EnterRemoteSharedMode` | 先看 Claim 返回的 `Shared`。接管可能继承共享状态，这时再进一次会被拒，属于正常行为，按 `Shared` 判断即可 |
| 交接 | owner 2000 调 `TransferRemoteOwnership(..., 2001)` | marker 与 route epoch 都上升。旧 Runtime 仍在运行时尝试写（撤销成员）会被拒 |
| 冷加载继续 | 新 Runtime（sid 2001）用自己的 WAL 从 Mongo 加载 | 先比较完整的联盟事实与交接前一致，再继续补报、阶段推进与 Player 到账 |

#### 7.5 按权限刷新联盟视野

联盟视野是一份共享的关系视野，成员是联盟共有的据点。`fog.reconcileFrom` 按下面的顺序刷新：

1. 两个会话先 `HoldSession`。
2. 读联盟权限。
3. 按成员是否有效，把联盟视野 `AttachView` 或 `DetachView` 给该玩家。
4. `Interest.Apply`。
5. `ReadySession`。
6. `Flush`。

权限读取失败时，会话保持 held，`Flush` 不发新帧。不要拿旧缓存继续 Ready。

`scout` 是独立的来源。退出联盟只撤 `alliance` 来源，仍有侦察时据点保留，最后一个来源撤销才产生删除。

重连时依次 `CloseSession` → `OpenHeldSession` → `Resubscribe` → 重新 reconcile，客户端收到新的 Full。旧 epoch 的帧交给 Receiver 后不会进入应用回调。

每个对象的载荷只有公开据点 `{"objective":99}`，不含成员名单、贡献意图或奖励账本。本例的传输是内存捕获，不是 TCP 客户端。

每次 Hold → Ready 都会开新 epoch，把仍在的对象全量重发。最后一个据点被撤权后，Ready 时一个订阅都不剩，客户端会收到一个不含对象的 Full 并清空，见 [Entity Sync 契约](ENTITY_SYNC.md)的“会话”一节。所以不需要为“最后一个对象撤销”另挂常驻的控制对象。

周期刷新只在权限读取失败时才必须停发布。每次成功刷新都 Hold，会让每个对象每个周期全量重发一次。刷新频繁时，把 Hold 留给读失败和重连。

#### 7.6 示例代码：原服到账与联盟条件写

下面的文件放进保留的生成工程（例如 `internal/slgalliance/flow.go`）可以直接编译：

```go
package slgalliance

import (
	"context"

	syncsender "example.com/slg-practice/game/handler/syncsender"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/service/activity"
)

// reportContribution 补报一条已持久记录的贡献意图：重试时窗口、玩家和战果身份都不变，协调器按身份去重。
func reportContribution(ctx context.Context, c activity.Coordinator, key activity.Key, player, battleID string) error {
	_, err := c.ApplyProgress(ctx, key, player, battleID, activity.ProgressDelta{Score: 10, Progress: 1})
	return err
}

// creditObligation 由原服的受信任补发循环调用：key 与 amount 读自原服持久义务，homeSID 来自本进程配置，
// 都不来自客户端。重复调用返回当前余额，不重复加金币（Player 上的永久到账回执去重）。
func creditObligation(ctx context.Context, client nest.Client, playerEntityID int64, homeSID int32, key activity.Key, amount int64) (int64, error) {
	return syncsender.NewAllianceRewardsSender(client).Sync_AllianceCredit(ctx, playerEntityID, homeSID, key, amount)
}

// casAlliance 在 Remote 写准入之后做业务条件写；expected 是业务版本，不代替 Remote 的 fence。
func casAlliance(ctx context.Context, client nest.Client, allianceEntityID int64, expected uint64, next string) (string, error) {
	return syncsender.NewAllianceAuthoritySender(client).Sync_AllianceRemoteCAS(ctx, allianceEntityID, expected, next)
}
```

锁目标的能力接口按 `I...Entity` 命名，或者显式写 `target=`。本例是 `IAllianceAuthorityEntity`，到账 handler 用生成的 `view.PlayerEntity`。两者都没有时 `roost generate` 会报错，这时改业务声明，不要手改生成的 Sender。

#### 7.7 往生产推进的接法要点

前面几节是可运行的基础链路。下表是把同一条活动流程往生产推进时的接法：真实视野、权限刷新、业务期限、行军与到达、常驻 worker、跨服投递和 Remote 地图交接。其中跨服投递的接收端期限有夹具代码（[alliance/](../../scripts/testdata/slg/alliance/) 里的 `rpc_budget.go`），其余各行是业务接法，夹具里没有对应实现。

| 主题 | 接法 | 边界与容易错的地方 |
| --- | --- | --- |
| 授权交集 | 先算 `在范围内 && (成员有效 \|\| 侦察授权)`，再把筛过的目标经关系视野发布：`DefineRelationView` → `AttachView` 给获准玩家 → `SetViewMembers` 改集合（[Block AOI](INTEREST-BLOCK-AOI.md)） | 空间来源会直接订阅命中者，再加一个侦察关系只得到**并集**，得不到“在空间内且已授权”的交集。隐藏目标不要 `Show` 进公共空间 Interest 再指望客户端隐藏 |
| 权限刷新循环 | 一个视野分区只由一个循环串行刷新：Hold → 用带期限的 context 读权威 → 校验代际 → Apply → Ready → Flush。读成功后再查一次 `ctx.Err()`，迟到的成功不发布。失败时保持 held，下一轮 ticker 重试 | 失效通知只表示“至少要重读到这个代际”：最高代际用原子值保存，唤醒队列容量为 1，重复或旧的通知不能降低下限，也不会堆积。普通 NATS 会丢通知，所以必须定期重读。held 不收回已发信息。每次 Hold → Ready 都全量重发；最后一个对象撤销时框架会补空 Full（§7.5），不需要常驻控制对象 |
| 期限与业务时间 | 侦察等期限在首次建档的事务里按 `fctx.Now()` 派生并持久化。同服重试直接返回，不按重试时刻重算。刷新时按注入的业务钟惰性判定到期 | 发布时的惰性到期只管可见性，攻击等业务命令要自己再校验期限。测试用 `clock.SetSource` / `clock.BusinessFunc` 推进业务时间，不用等真实时长，也不改全局偏移 |
| 行军路线 | 路线存起点、终点和绝对的 Start / End，与命令回执、地图 Revision 在同一笔事务里。`At(now)` 在两端钳制，中间做有界的整数插值。handler 的 `nowUnixMilli` 由生成的包装从 fctx 填入，Sender 不收时间参数 | 不按离线秒数补 tick，不逐帧写库。读到终点不等于发生了一次到达事件，到达要有自己的持久事件。本例的行军用实体定时器触发到达（[时间与定时器](guide/10-time.md)） |
| 到达事件 | 发起行军的事务同时写到达待办。`DueArrivals(limit 1～128)` 从持久事件按 End / key 发现到期项，`CompleteArrival` 再确认原事件与服务器期限，效果（报告）与“已处理”在同一事务里 | 枚举和处理之间没有事务。重复或晚到的处理返回“已存在”，不改原到达时间。不要依赖进程内的计时列表。推荐做法是本例那样用实体定时器触发到达，轮询持久待办是另一种接法 |
| 常驻 worker | 实现 `app.Service`：Init 装配，Serve 独占循环，Shutdown 取消并等待在途调用。每轮一个期限，覆盖发现与消费；失败即结束本轮，下一轮从持久状态重新发现 | 不存游标，不换身份。停机期限不够时如实返回 context 错误，不要把未结束的调用当成已排空。返回的错误可能意味着结果未知，靠原身份的幂等接口收口 |
| 跨实体 / 跨服投递 | 分两步。接收方在自己的事务里（缺省 async）存完整正文作为永久回执：同身份同内容返回已有记录，改了内容则拒绝。发送方收到明确的“已接收”后，再用独立事务记 ACK | 两笔写之间没有分布式事务，锁内不做外部 RPC。查询失败、取消后的迟到成功都不 ACK。`FromSid` 是受信任总线上的路由声明，不做认证；生产环境要加服务凭据与 subject ACL。**普通 Bus RPC 不把调用方的 deadline 传到接收端**：[dispatchRpc](../../infra/network/bus/bus.go) 用接收端 Bus 的基础 context，只在 Bus 停止时取消；JetStream RPC 才按调用方截止建立处理期限。接收业务用 `receiverBudget` 给整次处理一个自己的预算。预算到期，或成功返回时已经过期，都不回复成功，调用方按结果未知重试原身份。示例见 `rpc_budget.go` 与 `rpc_budget_test.go` |
| Remote 地图交接 | 地图换成 Remote 托管实体后，旧 owner 的 ACK 返回 `entity.ErrRemoteFenced`。接收方每次用 `GetRemoteOwnership` 重读所有权，核对来源 | 路由代际不进永久身份。交接前已通过校验的请求可能在交接后完成：协议允许这份报告收件，靠永久回执防重，不提供“交接瞬间撤销所有已准入请求” |

可靠贡献意图、退盟政策、冻结屏障和永久奖励回执都是业务设计。MMORPG 的跨服世界 Boss 可以复用“窗口 / 意图 / 回执”的思路，但队伍、副本权限和退队分奖规则要自己定义，见 [MMORPG 手册](MMORPG-INTEGRATION.md)的“保持 Player 归属的跨服协作”一节。

### 8. 其他 SLG 玩法的接法

下表列出建造、行军、抢地以外的常见 SLG 方向：从哪里学，框架怎么接，哪些规则要业务自己定。

| SLG 方向 | 从哪个源码 / 文档学 | 框架接法 | 业务要自己定义 |
| --- | --- | --- | --- |
| 登录、角色、断线与归属 | [玩家接入](PLAYER-ACCESS.md)，game-demo 的 account / EnterGame | game-demo 的机器人用真实凭据登录，并跑重连 | 渠道认证、区服开放与角色政策 |
| 城建、研究、行军与离线收益 | 上面的纵切；[业务时间与实体定时器](guide/10-time.md)的“按实体的持久定时器”一节 | `roost add timer --entity Player`；期限与资源在同一事务提交 | 队列、速度、消耗、加速、离线补算与库存上限 |
| 地图、寻路与行军可见性 | [Map 组件](../../demo/game/components/mapview/mapview.go.tmpl)、[地图 runtime](../../demo/game/scene/runtime/)、[Block AOI](INTEREST-BLOCK-AOI.md)、[Sync](guide/04-sync.md) | 位置和行军事实存在 DAO 里；地形验证与兴趣索引分开；抢地块的竞争见 §5 | 地块所有权、寻路限制、战争迷雾、侦察与联盟视野。空间索引不当持久权威用 |
| 联盟、公会与跨服观察 | game-demo 的 alliance 服务（[Alliance RPC](../../modules/alliance/files/internal/rpc/alliance/alliance.go.tmpl)、[game 侧入口](../../modules/alliance/files/game/modules/alliance/alliance.go.tmpl)）、[Remote 指南](guide/05-remote-mirror.md) | 联盟只由 alliance 服务写，靠 owner / lease / fence 加路由 RPC。game 只装只读 Mirror：展示读镜像，写一律走 RPC 或 saga。联合链路见 §7.4 | 联盟权限、名称唯一、成员上限 |
| 多人协作、交易与跨服赠礼 | [gift_item saga](../../modules/gift/README.md)、[Saga 指南](guide/06-saga.md) | 同进程内已知的几个实体用多实体 Nest；跨服务用原生步骤或 effect，失败时补偿，结果未知时按身份查询 | 收件人路由与人工补偿政策 |
| 联盟活动与世界事件 | [World 定时组件](../../demo/game/entities/world/timer_component.go.tmpl)、[活动接线](../../demo/internal/service/game/activity.go.tmpl) | World 是手写接入 `entitytimer.Host` / `Driver` 的参考实现。基础 `game` 工程用 `roost add timer`。生成器不会把 demo 的业务搬进来 | 活动窗口与阶段规则。跨服联盟活动的贡献意图、阶段屏障与原服奖励见 §7 |
| 副本、赛季奖励与排行 | [ClaimDungeon](../../demo/game/handler/claim_dungeon.go.tmpl)、[FinishDungeon](../../demo/game/controllers/player_finish_dungeon.go.tmpl) | 通关账本、奖励与本赛季累计次数在同一事务。排行提交累计快照（`UpdateMax`），不靠短期去重环做增量 | 奖励额度、赛季切换、补发政策 |
| 活动贡献与结算榜 | [活动接线](../../demo/internal/service/game/activity.go.tmpl) | 只在第一次真实付款时贡献；结算榜保留较大的累计值 | 贡献是尽力而为，失败不自动补报。不要借重放把旧奖励贡献到新窗口 |
| 邮件与补偿资产 | mailbox 业务模块的 [MailboxClaim](../../modules/mailbox/files/game/controllers/mailbox.go.tmpl)、[MailboxClaimReward](../../modules/mailbox/files/game/handler/mailbox_claim_reward.go.tmpl) | 分三个阶段：服务预留、玩家侧幂等发奖、服务提交。玩家身上的长期领取事实覆盖重放窗口 | 邮件有效期与补发规则 |
| 商城、充值与支付重试 | [purchase 模块](../../modules/purchase/README.md)、[platform](../../service/platform/) | Redis 待发序号与 Player 奖励在同一事务 | 产品、支付签名、退款、审计与重复订单语义 |
| 装备、成长与配置 | [EquipItem](../../modules/equipment/files/game/handler/equipment_equip.go.tmpl)、[配置热更](guide/07-config.md) | 装备从背包移进槽位、旧件归还、属性刷新在同一事务 | 长周期任务怎样钉住配置版本，数值平衡 |
| 战斗、技能与回放 | [技能 / 战斗](guide/08-skill.md)、[Lockstep 与客户端](guide/04-sync.md) | demo 的 Lockstep 机器人和技能目录编译。按需求选状态同步、独立战斗计算或帧同步 | 兵种、战斗算法与技能 Host，框架不预设 |
| 聊天、匹配与 session | [服务指南](guide/09-services.md)、[demo 机器人场景](../../demo/loadtest/scenarios/demo.yaml.tmpl) | 服务声明和正式客户端 | 世界 / 联盟频道与战斗匹配。不必为了“用全所有模块”去拼装互斥的模式 |
| 持久化、恢复、搬服和运维 | [DataEngine](guide/03-dataengine.md)、[schema](SCHEMA-MIGRATION.md)、[按 sid 搬服](PLAYER-MIGRATION.md) | 先排空并核对 WAL 和投影，再切机器或改 schema；§12 的真实依赖脚本；readiness / metrics / admin | 恢复目标、部署容量、监控接收、跨机与生产操作流程 |

技能模块可以单独入门。进入独立模块 `gameplay/skill/examples`，运行 `go run ./fireball`，沿 Parse → Compile → Host → Runtime → Activate / Advance 的顺序读代码。这个例子用的是 MemoryHost，演示的只是技能计算流程。持久化的 SLG 战斗 Host 要接进 Nest 回滚，得业务自己做。

### 9. 接入原则

| 原则 | 为什么 | 参考与测试 |
| --- | --- | --- |
| 定时器回调里只用组件 API（`NewTimer` / `RemoveTimer` / `ChangeTimer` / `Timer` / `Timers`）操作本实体的期限。不另建调度器，不直接改 DAO 的节点 map。测试时 DAO 和驱动索引两头都要看 | Host 在一次 Tick 里共享调度视图，最外层收尾后才报告期限。绕开组件会出现 DAO 里有节点、驱动里没期限，只看一头发现不了 | [定时器实现](impl/10-time.md)的“按实体的持久定时器驱动”一节；`TestHostCallbackOperationsShareTheCurrentTick`（`framework/nest/entitytimer/host_test.go`） |
| handler 参数按业务含义命名。用正式生成、再编译消费者的方式暴露生成契约的缺口，不手改生成的 Sender | 参数名冲突时，生成器只在 Sender 里给冲突名加后缀，handler 签名和线协议不变。本例 `Sync_SLGCancel` 的第二个参数生成为 `idArg`。手改的内容下次生成会被覆盖 | [Nest 生成器](../../codegen/docs/NEST_RUNTIME.zh-CN.md)；`TestSenderNamesDoNotCollideWithBusinessArguments`（`codegen/internal/nest/generated_signatures_test.go`） |
| 长期幂等靠实体上的持久业务事实，比如目标等级、通关账本、领奖账本。服务的请求去重环只防短期重投 | 去重环的槽位是固定的，超出窗口的重放会被当成新请求。“是否已领”写在实体上，才能和奖励在同一事务 | `TestTheClearCountMovesOnlyWhenARunIsPaid`（[claim_dungeon_test](../../demo/game/handler/claim_dungeon_test.go.tmpl)）、`TestDungeonClearsBoardCountsEachRunOnceRealRedis`（[finish_dungeon_test](../../demo/game/controllers/player_finish_dungeon_test.go.tmpl)） |
| 排行和结算榜写累计快照，只增不减。核对业务窗口和榜单窗口是否一致。测试要覆盖回复乱序到达 | 晚到的旧回复会用较低的累计值盖掉新值。结果未知的重放也可能在窗口切换之后才到。只测顺序调用发现不了 | `TestActivityBoardKeepsTheLatestCumulativeScore`（[activity_test](../../demo/internal/service/game/activity_test.go.tmpl)） |
| 测试夹具按实际消费和队列压力来造，不要假设固定字节数能填满内核缓冲。测试不稳和运行时缺陷要分开查 | 各系统的 TCP 缓冲自动调优不一样，固定字节数在一台机器上能填满，换一台就不行 | `TestALiveBroadcastOverEmbeddedTCPNeverWaitsForAStalledConnection`（`framework/sync/lockstep/tcp_test.go`）、`TestAConnectionThatCannotTakeAPushIsClosedAndTheOthersKeepIt`（`infra/network/gateway/tcp_test.go`） |

### 10. 练习

在现有 handler 里加一个功能，二选一：

- 加速建造，但同一个加速道具不能重复扣。
- 一个地块同一时间只能被一个联盟驻守。

动手前先写清楚：状态归谁，幂等身份是什么，事务里有哪些参与者，取消和恢复时怎么办。然后再选 Nest、定时器还是 Saga。不要另外设计一套和框架平行的持久状态机或并发状态机。

## 第二部分：验收

### 11. 跑业务纵切

```bash
bash scripts/test-slg-generated.sh
```

脚本按 §3.1 的步骤生成工程，包括联盟活动的 Remote 实体和业务文件，`replace` 指回当前仓库。然后依次做这些事，任何一步失败脚本就失败：

1. 用 `-race` 跑 §3.4 的 `TestSLG*` 场景。必须正好 9 个顶层场景实际通过，不能有 skip。这 9 个里有一个业务 Robot、一个“原服奖励越过 wallet 窗口仍只发一次”、一个“到账回复在记录持久之后”。
2. 对整个工程跑 build 和 vet。
3. 跑 `roost id check` 和 `roost generate --check`。
4. 跑 `roost module verify`（经 `modules.sh verify`）。每个已装模块的通过数要等于它 `module.yaml` 里的 `verify.pass`，而且 0 skip。wallet 是 17 条，结尾打印 `module verify: wallet 17/17 skipped=0`。
5. 把联盟的测试复制进工程并 vet，再跑两条纯内存的联盟用例。

成功后脚本删除临时工程。失败时，或者设了 `ROOST_SLG_KEEP=1`，工程会保留下来。

改动 DAO、组件、Sender、Nest、实体定时器或 Remote 实体的生成逻辑时，除了这个缺省模式，还要手动跑一遍 §12.1 的真实依赖模式。

业务 Robot 用例 `TestSLGRobotBusiness` 由 `scripts/testdata/robot-common/install.py` 安装（§3.1 里的 Robot 那一步），同时生成 `cmd/robot` 和 `loadtest/README.md`。它走的是一条完整的业务闭环：真实 TCP / PB → 正式 Sender / Nest → DAO。它还断言结算重试、TCP 重连和拒绝路径。用例里的鉴权和持久化是替身。Robot 本身的用法和网络接入边界见 [Robot](ROBOT.md)。

缺省模式检查的内容：

- 公共 CLI 生成的 DAO、组件、Sender、Nest 和实体定时器 Host，在 6 个业务组合下的事务、回滚、锁顺序和期限行为。
- 回调登记的下一阶段确实进了驱动索引。用例用驱动的 `DueOf` 核对。
- 联盟活动的业务包、Player 到账 handler 和 Remote 托管实体的生成物能编译，能过 vet。
- 原服奖励越过 wallet 的回执窗口后仍只到账一次（`TestSLGAllianceRewardOnceBeyondWalletWindow`）。Player 到账 handler 在替身提交器上被直接调用一次，之后经 wallet 发 129 笔带键入账，再重投同一个活动，金币不再增加。去重靠的是 Player 上的永久回执。
- 到账回复在它的 WAL 记录持久之后才发出（`TestSLGAllianceCreditRepliesOnlyAfterItsRecordIsDurable`）。这里用 pipelined 提交，替身按 WAL 语义建模。如果退回 async，这条会失败。
- 联盟的补报截止时间跟随协调器的 `ReservationTTL`（纯内存用例 `TestAllianceReportWindowFollowsTheCoordinatorReservationTTL`）。
- 普通 Bus RPC 的接收端按自己的预算拒绝迟到的成功（纯内存用例 `TestAllianceReceiverBudgetRejectsLateSuccess`，用不带期限的基础 context 模拟 dispatchRpc）。

其余联盟用例在缺省模式下只编译和 vet，要在 §12.1 的真实依赖模式下才会运行。[业务文件与测试](../../scripts/testdata/slg/)里的数值都是样例。

### 12. 带真实依赖跑

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备独立的资源，再设置脚本要求的三个地址变量：`ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_REDIS_ADDR`、`ROOST_DATAENGINE_IT_NATS_URL`。

#### 12.1 跑联盟活动联合链路

```bash
ROOST_SLG_REAL=1 bash scripts/test-slg-generated.sh
```

在共享的隔离环境上跑时，先持有 `$ROOST_DATAENGINE_IT_ROOT/remote-acceptance.lock`。

缺省模式里，[alliance/](../../scripts/testdata/slg/alliance/) 的测试已经复制进 `game/modules/alliance/` 并 vet 过。缺省模式全部通过后，脚本依次运行下表的四条用例。每条都必须实际 PASS，不能 skip。

每次运行用的资源都是唯一的：

- 写 Mongo 的两条用例各用一个本次唯一的物理库：`roost_slg_it_<ppid>_<pid>_player` 和 `roost_slg_it_<ppid>_<pid>_remote`。DAO 的逻辑库 `main` 经 `NewDatabaseMap` 映射到这个物理库，和进程里 `dataengine.databases` 用的是同一条规则。
- 这两条用例各有一份自己的 WAL 根。
- Redis 键前缀和 NATS subject 也按本次运行唯一。

成功后删除这些库和 Redis 键。失败时保留工程、WAL 和子进程日志，并打印库名，查完手动删除。

| 用例 | 流程 | 关键断言 |
| --- | --- | --- |
| `TestSLGAllianceActivity` | 联盟状态用业务 Redis CAS。正式 Activity RPC 经真实 NATS 调用协调器子进程。两个静态 sid 客户端在同一个父进程里，各有一条 NATS 连接。协调器正常排空重启两次 | 八路并发提交同一个战果，只留下一个意图。错服、换玩家复用身份、退盟后的新贡献、冻结后的新贡献都被拒。退盟会撤掉 `alliance` 来源的视野，`scout` 来源保留，最后一个来源撤掉视野才消失。Receiver 解码出的视野帧与权限一致；读权限失败时不发布；重连后收到新的 Full，旧 epoch 的帧被拒。注入“协调器已应用、本地未确认”后，在冻结但还有未报意图时推进阶段会被拒。重启协调器后，超过协调器保留期（`coordinatorReservationTTL`，1 小时）的意图拒绝自动补报；正常补报后每人 Score 10、Applies 1。只有一个服通知时阶段仍是 collecting。原服写下义务后不 ACK，再重启协调器：`OwedDispatches` 能找回原窗口，投递 token 不变，Attempts 为 2，重投不改义务记录的版本，错 token 被拒，重复 ACK 是幂等的 |
| `TestSLGAlliancePlayerDelivery` | 接着上一行的流程，在 ACK 之后继续。每个原服依次起 write、recover、verify 三个子进程，各用自己的文件 WAL 和真实 Mongo | write：注入 Player 不可用时，义务不标完成，版本不变。三条 WAL 记录都已回复：创建实体（strict，独立事务）、原服初始化（async）、奖励（pipelined），各阶段严格核对 1→2→3。只读查询钱包后，已提交记录仍是 3 条；此时投影数 0、未投影 3、原服未标完成，进程被父进程 SIGKILL。recover：冷加载后钱包与崩溃前一致（HomeSID、wallet 10 金币、Player 上这个窗口的一条永久到账回执，金额 10）；再从义务账本发现 1 条待发并重投，余额不变；八路并发重放、错服、改归属、同窗口改金额都不改钱包。verify：第三个进程发现 0 条待发，钱包不变 |
| `TestSLGAllianceRemoteDelivery` | 联盟权威换成生成的 Remote 托管实体：sid 2000 首次拥有并进入共享模式。冻结之后、补报之前，在同一个父进程里先 `LeaveRemoteSharedMode` 回到独占，再 `TransferRemoteOwnership` 到 sid 2001，2001 接手后再进入共享。要先退出共享，是因为共享模式下每个进程都能写，转移挡不住旧写者，见 [REMOTE_ENTITY](REMOTE_ENTITY.md) 的“多写者：本地副本与权威”一节。之后继续补报、推进阶段、写原服义务，并让两个原服的 Player 到账（同上一行） | 初始 lease 属于 sid 2000 且是共享模式。退出共享后变为独占。交接后 marker 和 route epoch 都上升，仍是独占。旧 Runtime 还在运行时写入会被拒。sid 2001 冷加载出的联盟事实（成员、冻结状态、待报意图）与交接前序列化的结果一致。八路并发提交同一个战果，经业务版本冲突重试后全部成功，只计一次 |
| `TestSLGAllianceRPCReceiverBudget` | 只用 NATS。两个真实 Bus，sid 2000 用普通 RPC 调用 sid 1000 | 调用方 300ms 超时返回时，接收端的回调还在运行，它的 context 也没有调用方的期限。这是框架现在的契约；如果哪天普通 RPC 开始传播期限，这条会失败，到时要改 `receiverBudget` 和 §7.7。接收端 `receiverBudget` 设 200ms，到期后迟到的成功不会以成功回复，调用方在 3 秒内拿到错误。在期限内完成的照常回复 |

#### 12.2 其他真实依赖脚本

```bash
bash scripts/test-demo-generated.sh
bash scripts/test-dataengine-generated.sh
bash scripts/test-remote-generated.sh
```

| 脚本 | 覆盖内容 |
| --- | --- |
| `test-demo-generated.sh` | 在新生成的 game-demo 里跑正式 demo 的 Mongo 发号恢复、schema 迁移、Redis 交付、排行和活动榜。还跑 `codegen/internal/roost` 的独立 Gate 消费者（`TestGateGeneratedBusinessConsumer`）和 `TestGeneratedSagaNativeStepsAndEffectConsumer`：新工程用 `roost add saga -native` 和 `roost add effect` 填上最小业务，在真实 Mongo / NATS / DataEngine / Nest 上跑一笔正向、一笔补偿，一条 effect 恰好执行一次 |
| `test-dataengine-generated.sh` | 经正式 DAO / Entity / Nest 和文件 WAL / Mongo 跑三个进程阶段 |
| `test-remote-generated.sh` | Remote 的正式提交和 Mirror 接法 |

Saga 的原生步骤加 Mongo 步骤经正式 Mod（`wiring/saga` 的 `Steps`）装配，这部分由上面第一个脚本里的 `TestGeneratedSagaNativeStepsAndEffectConsumer` 覆盖。

框架层另有几条带 `integration` 构建标签的测试，需要真实 Mongo 和三节点 NATS JetStream：

| 包 | 测试 | 覆盖内容 |
| --- | --- | --- |
| `framework/saga` | `TestRealJetStreamNativeStepsEndToEnd` | 真实 Nest + WAL 参与方的正向、补偿与重投回放 |
| `framework/saga` | `TestRealJetStreamParticipantKill9` | 参与方被 kill -9 后，Mongo 余额恰好变动一次 |
| `wiring/dataengine` | `TestRealSubscribeEffectsDeliversEachEffectOnce` | 每条 effect 只投递一次 |

跑这些测试要加 `-tags integration`。没设环境变量时，这些用例会 skip，`go test` 照样显示 ok。跑完每个脚本和测试都要看退出状态，并在日志里确认用例真的执行了、没有 skip。只编译通过不算功能通过。

### 13. 跑完整 demo 场景

在新生成的 game-demo 里运行：

```bash
go run ./cmd/loadtest -count 4
```

按实际地址传 `-endpoint` 和 `-account-nats`。它覆盖多条服务链，但不覆盖上面的建造 / 行军纵切和联盟活动链路。

### 14. 判断问题归属

业务命名、经济、战斗、赛季政策这类规则，框架没有默认实现，这本身不算框架缺陷。合法调用接口却出现丢期限、错误取消、重复提交、状态越权或生成物编译失败，就要在公共实现或 demo 接法里修。

给结论时，本机功能、Cluster、跨机故障和长稳测试要分开说。数据中心断电、跨机网络分区、目标规模和客户端引擎，没有实际跑过的就继续算作未验收。

## 限制

### 持久化与回复时机

- `async` 和 `pipelined` 回复时，Mongo 都可能还没投影完。读 Mongo 的代码不要假设刚回复的写入已经可见。
- `async` handler 在整机掉电时，可能丢掉最后一个组提交间隔里已回复的写入。回复之后对方会立刻做不可撤销动作（例如原服标完成）的 handler，声明 `durability=pipelined`。
- Redis 义务账本与 Player DAO 之间没有分布式原子事务。到账要靠 Player 上的永久回执去重，并用 `durability=pipelined` 保证标完成之前已经落盘。

### 幂等与奖励

- wallet 的 `Apply` 只记最近 128 次带键加减，不能用来做永久到账去重。跨服奖励这类要长期只发一次的入账，在实体上记永久回执，再用 `Add`。
- 本例的教学账本（窗口战果、原服窗口回执、Player 永久回执）各最多 128 条，满后拒绝新身份，不淘汰旧身份。128 条和 128 KiB 状态上限都是样例数值，不代表容量。照搬前按自己的活动数量设计上限和归档。
- 协调器 `ApplyProgress` 的去重只在 `ReservationTTL` 内有效，补报截止晚于它会把同一战果计两次。补报截止要等于协调器的 `ReservationTTL`，超时的意图转人工对账。
- 协调器的 ACK 只表示原服已接收奖励义务，ACK 之后 `OwedDispatches` 为空。到账恢复要从原服义务账本找工作。
- demo 的 `ActivityRunner` 贡献是尽力而为，失败不会自动补报。赛季要求不漏计时，按 §7.3 做持久意图与补报，不要借重放把旧奖励算进新窗口。
- 框架不提供贡献意图 / 补报的通用组件，也不提供常驻的原服补发调度，要业务自己持久化和调度。

### 调度与定时器

- handler 里发同步 Nest 请求会返回 `ErrSyncInHandler`，异步投递返回 `ErrAsyncInHandler`。已知参与者一次传给多实体 Sender，跨服务的流程拆成 Saga。
- 离线实体不会被定时器准点唤醒，重新加载后到期节点只补触发一次。补算周期和上限由业务按 `Fire` 信息自己算。
- Remote 托管实体不能挂本地实体定时器，DAO 必须是 `dbscope=global`。

### 视野与同步

- 已经下发给客户端的信息无法收回，held 只停止后续发布。敏感字段要在发布前就过滤。
- 框架不提供跨服撤权传播协议。每服 Interest 只管本服会话，权限变化怎样通知各服、允许多大延迟由业务定义。
- 空间来源加关系来源只得到并集。要“在范围内且已授权”，先算交集，再经关系视野发布。
- 每次 Hold → Ready 都会全量重发所有对象。刷新频繁时，只在权限读取失败和重连时 Hold。

### 跨服与 Remote

- 普通 Bus RPC 不把调用方的 deadline 传到接收端。接收业务要自己设预算（如 `receiverBudget`），过期后不回复成功。
- `FromSid` 只是受信任总线上的路由声明，不做认证。生产要加服务凭据与 subject ACL。
- 自建 Remote 装配时，Remote 存储与 DataEngine 投影要绑同一张库名映射，否则读写带库名的 DAO 文档返回 `dataengine.ErrDatabaseMapNotBound`。
- Remote 交接前已通过校验的请求可能在交接后完成。接收方用永久回执防重。
- 框架不提供自动选主后的业务续跑策略，也不提供 Player 随联盟跨 sid 迁移。本例只演练显式交接，不覆盖 lease 中途过期和跨机分区。

### 夹具与示例

- 夹具的联盟教学包放在 `game/modules/alliance/`，和 alliance 模块装进来的文件同路径。工程以后要装 alliance 模块，先把教学包改名（例如 `game/modules/slgalliance/`）。
- `gameplay/skill/examples/fireball` 用的是 MemoryHost，没有接进 Nest 回滚。持久化的战斗 Host 要业务自己实现。

### 测试没覆盖的部分

- `test-slg-generated.sh` 缺省模式的提交器是替身，不含文件 WAL 的 fsync 和 Mongo，也是单进程、没有 Redis / NATS。要测真实持久化，跑 `ROOST_SLG_REAL=1` 模式。
- 缺省模式的离线恢复是用真实 DAO 的序列化 / 水合接口重建实体，再由用例手动投递 Tick。真实重载和驱动在加载后自动投递，看 §12.2 的通用脚本。
- 业务 Robot 用例里的鉴权和持久化是替身，不能代替上线前的验收。
- 联合链路里两个联盟 owner 和两个 sid 客户端都在同一个父进程，协调器和原服 Player 是本机子进程。跨机部署要另外测。
- 联合链路的服务发现是固定列表，不含 etcd、singleton 或自动 HA。
- 联合链路里协调器只做正常排空重启，没有注入网络分区、SIGKILL 或 Redis 故障。Redis 跨进程能读到数据，也不说明节点断电后数据还在。
- 联合链路的 Remote 用普通 NATS SyncBus（默认可丢），不经 Mirror 读。JetStream、Mirror 订阅、lease 中途过期和有在途提交时的交接都没有覆盖。
- 联合链路的视野传输是内存捕获，不经 TCP 客户端，也没有空间迷雾和跨服撤权。
- 联合链路的原服子进程按 sid 依次运行，没有覆盖两服并发、进程自动拉起、整机掉电和提交结果未知。
- 联合链路不含实体定时器。离线定时器的真实重载和驱动投递，看 §12.2 的通用脚本。
- 商城充值只在真实 Redis 上测过 Lua 脚本，从支付到发货的完整联合链路没有测试。上线前要自己做端到端验收。
- `go run ./cmd/loadtest` 的 demo 场景没有覆盖所有 SLG 规则和部署规模。上线前按自己的规则和规模另做压测。
