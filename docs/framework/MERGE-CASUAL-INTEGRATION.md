# 合成休闲框架学习与验收

这本手册讲怎样用 core 做单人合成玩法的后端：合成棋盘、生产器、订单、限时挑战和激励广告到账。建档、金币和体力装现成的 `enter`、`wallet`、`stamina` 模块，棋盘、生产器、订单、挑战和广告回调没有现成模块，要自己写。第一部分讲框架怎么用、为什么这样设计，第二部分讲怎样跑验收、覆盖了什么。

最短的上手路径是生成一个练习工程并保留下来阅读，步骤见第 3.1 节：

```bash
ROOST_MERGE_CASUAL_KEEP=1 bash scripts/test-merge-casual-generated.sh
```

## 第一部分：学习

### 1. 读者与前置阅读

这篇写给要用 core 做合成、消除、经营一类单人小游戏后端的工程师。

文中的业务夹具只是学习和验收用的样例：4×4 棋盘前 12 格开放，两条最高四级的物品链，四格仓库，一个生产器，一种订单配方，一个限时合出四级物品的挑战，一个模拟的签名广告回调。棋盘尺寸、物品链、数值和广告策略都由游戏自己定义。框架和生成器不带任何合成玩法规则，也不生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)。

跑酷、物理闯关这类要服务器判分的超休闲玩法不在本例范围内。其他游戏类型见 [SLG](SLG-INTEGRATION.md)、[MMORPG](MMORPG-INTEGRATION.md)、[MOBA](MOBA-INTEGRATION.md)、[卡牌 RPG](CARD-RPG-INTEGRATION.md) 手册。

先读[入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md) 和 [DataEngine](guide/03-dataengine.md)。第一次学的话，建议先读完 [SLG 手册](SLG-INTEGRATION.md)的第一部分，那里把 Entity、DAO、Nest 和实体定时器的基本接法讲得最细。

本例采用**服务器权威存档**。客户端可以离线先玩，再按顺序上传命令，每条命令都由服务器按自己的棋盘和时间重新执行。客户端不能上传整张棋盘覆盖服务器，也不能上报“挑战成功”或奖励额度。

### 2. 状态归属

所有持久事实都属于按静态 sid 归属的 Player。棋盘、仓库、金币、体力、生产器次数、操作回执、广告回执和挑战都在同一把 Player 锁下一起变化。

单人玩法用不到 Remote、Saga 或 Lockstep。跨服活动和多人竞争要另外设计状态的拥有者。

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 建档做过没有、初始金币 | enter 模块（Player DAO 的 `Enter`） | `roost module add enter`。建档经 `EnterInit`，初始金币 30 在 `event.EnterFirst` 的 Player 监听（`game/entities/player/merge_casual.go`）里发，和建档标记在同一笔。建棋盘要求 `Enter().Built()` | 只装 enter，不装 login / portal。设备代际接管用合成自己的登录票（手写） |
| 金币 | wallet 模块（Player DAO 的 `Wallet`） | 新命令的金币变化经 `Wallet().Add`，和合成存档同一笔提交 | “只做一次”由合成的 `Seq` 回执保证，不用 wallet 的去重窗口。合成自己的 100 万业务上限按读到的余额判断 |
| 体力 | stamina 模块（Player DAO 的 `Stamina`，会连带装上 rules） | 生产和开挑战用 `Stamina().Spend`，广告用 `Stamina().Grant`（要求实际发足），读数用 `Stamina().Current(now)` | 规则由 `game/components/stamina/rules.go` 从 `stamina.*` 配置读取，缺省上限 100、硬顶 999、每 5 分钟 1 点。每次读写取当前值，改了立刻对所有玩家生效，不随棋盘冻结 |
| 棋盘、仓库、生产器次数、订单计数 | Player DAO 末尾的 `MergeState`（手写） | 生成的 Player DAO 字段，只在 Nest 事务里经 mutator 修改 | 整个 `MergeState` 是一段业务 JSON。正式服按实际大小拆分 |
| 操作回执、设备代际（Epoch）、存档版本（Revision） | Player DAO 的 `MergeState` | 和资产同一事务提交 | 账本至多 128 条，满了拒绝新写。回执不记金币和体力快照 |
| 限时挑战期限 | Player 的实体定时器 + `MergeWakeTimer` | `roost add timer --entity Player`。节点存在 DAO 里，驱动在到期时投递 Tick | 加载后，已到期的节点只触发一次，框架不追帧 |
| 生产器次数恢复 | 业务时间计算 | 下一条命令到达时按服务器时间惰性恢复 | 不为每一次充能排定时器，不自动产出物品 |
| 棋盘配置（充能周期、价格、挑战时长、广告体力） | configdata Store / Snapshot | 注册对象定义，Load 时校验，首登时捕获并整份写进存档 | 已有存档沿用首登那一代，不随热更换表。体力规则不在其中 |
| 广告奖励证明 | 业务验签 + Player 账本 | 服务器内部入口 `Sync_MergeAd`。验签、到账回执和 stamina 发体力在同一事务里。每日次数参照 checkin 的业务日，订单号格式参照 wallet 的业务键 | 本例的 HMAC 回调模拟平台，没有接真实广告 SDK |
| 客户端看到的存档 | 业务视图 `View` / `Receipt` | 锁内读取，只返回允许的字段。`Gold` / `Energy` 是锁内读到的 wallet 余额和 stamina 当前体力 | 原始 `MergeState` 含私有随机密钥和广告账本，不加 Sync 标记 |
| 登录、登录票与账号 | account / Player 静态 sid | 复用正式生命周期和登录鉴权 | 夹具直接用合成的已鉴权身份和登录票。账号链见[玩家接入](PLAYER-ACCESS.md)和 game-demo |

```mermaid
flowchart LR
    A[已鉴权请求] --> B[生成 Sender]
    B --> C[Nest 锁 Player]
    C --> D[核对 Epoch / Seq / Base]
    D --> E[按服务器时间恢复充能并执行命令；金币 / 体力交给 wallet / stamina]
    E --> F[留回执、替换挑战定时器]
    F --> G[WAL 提交（async）]
    G --> H[回复回执 / 视图]
    G --> I[提交后报告新期限给驱动]
    I --> J[到期投递 Tick：挑战判负]
```

业务写 handler 不写 durability，用缺省的 `async`。记录写进 WAL 文件就回复，fsync 由组提交稍后完成。进程崩溃（SIGKILL、panic、OOM）不会丢已回复的修改。整机掉电或内核崩溃可能丢最后一个组提交间隔，缺省 10ms。回复时 Mongo 也不一定已经投影，详见 [DataEngine](guide/03-dataengine.md)。

### 3. 生成工程并调用

#### 3.1 生成练习工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_MERGE_CASUAL_KEEP=1 bash scripts/test-merge-casual-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印临时目录，生成工程在其中的 `project/`。脚本做的事就是一个新工程的接入步骤：

1. `roost project new merge-casual-practice -module example.com/merge-casual-practice -template game`。
2. 装模块：`roost module add enter wallet stamina`，然后 `roost add timer --entity Player`。脚本通过公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) `add` 安装模块。stamina 会连带装上 rules。Player 主 DAO 和玩家 TCP 接入由安装计划一起完成，不用另外加 Player DAO。
3. 业务只改这几处：
   - 在 `db/def/player.go` 的 `PlayerDao` 末尾（模块字段之后）加 ``MergeState string `store:"merge_state" dao:"nosync"` `` 和 ``MergeWakeTimer int64 `store:"merge_wake_timer" dao:"nosync"` ``。
   - 放入业务包 `game/modules/mergecasual/`、定时回调 `game/entities/player/timer_handlers.go`、建档监听 `game/entities/player/merge_casual.go` 和 handler `game/handler/merge_casual.go`。
   - 体力规则用 stamina 自带的 `game/components/stamina/rules.go`，不要改。stamina 自带的场景按它写死的数断言，改了会失败。
4. 接入公共 Robot：在最后一次 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> merge-casual`。它会安装业务 PB、已鉴权 TCP 到 Sender 的接线、`loadtest.Commands`、`cmd/robot` 和网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读取。
5. `roost generate` 生成组件、访问器和 Sender。生成文件不要手改。加字段时 generate 会打印 `WARN: … new stored key "merge_state" …`，这是 DAO 持久键变化的提示。加字段不需要迁移，老文档读成零值，见第 7 节。

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/entitytimer` 的 Mod 装好了 Player 的定时器驱动：绑定 Nest，启动和停止投递循环，业务时间用驱动缺省的 `fctx.Now`。`internal/registry/nest_gen.go` 已经登记了 handler。这两处接线业务不用手写。

测试里的 `TimerDriver.SetClock` / `Bind` / `Start` / `Stop` 是用例自己搭 Nest、控制投递时机用的替身接线。生产装配不需要这几步。

#### 3.2 阅读顺序

进入 `project/` 后按下表顺序读。括号里是仓库内的源文件。

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/mergecasual/rules.go`（[rules.go.txt](../../scripts/testdata/merge-casual/rules.go.txt)） | 配置怎样经校验发布？存档为什么在首登时整份冻结一代？ |
| 2 | `game/modules/mergecasual/state.go`（[state.go.txt](../../scripts/testdata/merge-casual/state.go.txt)） | 存档里有什么？哪些字段是私有的（随机密钥、广告账本）？生产器充能怎样按服务器时间惰性恢复、保留余数？`Purse` / `Effect` 怎样把金币与体力留给模块？ |
| 3 | `game/modules/mergecasual/operations.go`（[operations.go.txt](../../scripts/testdata/merge-casual/operations.go.txt)） | 一条命令的处理顺序：查旧回执 → 核对代际 / 序号 / 版本 → 恢复时间 → 按读到的余额执行 → 留回执、交出 `Effect` |
| 4 | `game/modules/mergecasual/reward.go`（[reward.go.txt](../../scripts/testdata/merge-casual/reward.go.txt)） | 外部平台的证明怎样验签、绑定玩家、去重和按业务日限次？ |
| 5 | `game/handler/merge_casual.go`（[handlers.go.txt](../../scripts/testdata/merge-casual/handlers.go.txt)） | 登录接管、离线批次、广告、查回执分别在哪个锁与提交边界里生效？`Effect` 怎样在同一笔里交给 wallet / stamina？挑战定时器在哪里替换？ |
| 5A | `game/entities/player/merge_casual.go`（[first_enter.go.txt](../../scripts/testdata/merge-casual/first_enter.go.txt)）与 enter / wallet / stamina 模块的 README（[enter](../../modules/enter/README.md)、[wallet](../../modules/wallet/README.md)、[stamina](../../modules/stamina/README.md)） | 初始金币为什么写在 `event.EnterFirst` 监听里、为什么不用发初始体力？模块管到哪、`roost module verify` 跑的是哪些场景 |
| 6 | `game/entities/player/timer_handlers.go`（[timer_handlers.go.txt](../../scripts/testdata/merge-casual/timer_handlers.go.txt)） | 到期回调怎样核对定时器身份？为什么到期只判负、不追补？ |
| 7 | `game/handler/syncsender/` | 生成的 Sender 怎样把 Player ID 与业务参数交给 Nest；业务调用它，不手改 |
| 8 | [gameplay_test.go.txt](../../scripts/testdata/merge-casual/gameplay_test.go.txt)、[rules_test.go.txt](../../scripts/testdata/merge-casual/rules_test.go.txt) | 并发、拒绝、回滚、旧请求与隐私怎样实际验证 |
| 9 | [persistence/recovery_test.go](../../scripts/testdata/merge-casual/persistence/recovery_test.go) | 已确认但未投影的记录在 SIGKILL 后怎样恢复？领奖后再重启会不会再发奖？ |

读代码时要分清几种身份：

| 身份 | 含义 |
| --- | --- |
| Player ID | 框架的完整 EntityID |
| `Seq` | Player 内永久递增的操作序号 |
| `Epoch` | 设备代际，对应登录票 |
| `Base` | 客户端预期的存档版本 `Revision` |
| 广告证明 ID | 平台给的证明 ID |
| 挑战身份 | 开局那条命令的 `Seq` |
| 定时器节点 ID | Player 内另一套独立的身份 |

配置内容 hash、业务 `State` 里的 `Schema`、DAO 的 `_schema` 和 core 版本是四个不同的概念。

#### 3.3 用 Sender 调用

下面的文件放进保留的生成工程（例如 `internal/mergeflow/flow.go`）可以直接编译。

- `client` 是当前服务的 Nest 客户端。
- `catalog` 是进程启动时 `mergecasual.OpenCatalog` 打开的配置。
- 玩家要先经 enter 建过档，否则 `Sync_MergeLogin` 会被拒。生产里建档走 `EnterGame`，夹具里走 `Sync_EnterInit`。
- 调用方不传业务时间。handler 的 `nowUnixMilli` 参数由生成的分发包装从本条消息冻结的业务时间（`fctx.NowMilli()`）填入，Sender 签名里没有这个参数。原因见[时间](guide/10-time.md)里业务时间取自 ctx 的一节。
- Player ID 是完整的 EntityID。

```go
package mergeflow

import (
	"context"

	syncsender "example.com/merge-casual-practice/game/handler/syncsender"
	"example.com/merge-casual-practice/game/modules/mergecasual"
	"github.com/tjbdwanghaibo/roost-core/framework/configdata"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
)

// loginAndMerge 是已鉴权入口的调用顺序：登录（首登建档或新设备接管）、按返回的视图提交一条合成。
// key 是首登时服务器用 crypto/rand 生成的 32 字节十六进制密钥；ticket 是入口持久分配的登录票。
// Rules 由服务器捕获，不来自请求；已有存档会忽略它，沿用首登那一代。
func loginAndMerge(ctx context.Context, client nest.Client, catalog *configdata.Store,
	playerEntityID int64, key string, ticket uint64) ([]mergecasual.Receipt, error) {
	rules, err := mergecasual.CaptureRules(catalog.Current())
	if err != nil {
		return nil, err
	}
	s := syncsender.NewMergeCasualSender(client)
	view, err := s.Sync_MergeLogin(ctx, playerEntityID, key, ticket, rules)
	if err != nil {
		return nil, err
	}
	command := mergecasual.Command{Epoch: view.Epoch, Seq: view.NextSeq, Base: view.Revision, Kind: "merge", A: 0, B: 1}
	return s.Sync_MergeBatch(ctx, playerEntityID, []mergecasual.Command{command})
}

// resolveUnknown 在一次提交结果未知（超时、断线）后按原身份判断它是否已执行：
// 已执行就拿原回执；没执行就用同一条命令原样重发，不换 Seq。
func resolveUnknown(ctx context.Context, client nest.Client, playerEntityID int64,
	sent mergecasual.Command) (mergecasual.Receipt, error) {
	s := syncsender.NewMergeCasualSender(client)
	view, err := s.Sync_MergeView(ctx, playerEntityID)
	if err != nil {
		return mergecasual.Receipt{}, err
	}
	if sent.Seq < view.NextSeq {
		// 回执按当前 Epoch 查询；新设备也能查到旧设备已提交的操作。
		// 回执里的命令与 sent 不同，说明这个序号已被别的设备用掉，要先取新视图再决定。
		return s.Sync_MergeReceipt(ctx, playerEntityID, view.Epoch, sent.Seq)
	}
	receipts, err := s.Sync_MergeBatch(ctx, playerEntityID, []mergecasual.Command{sent})
	if err != nil {
		return mergecasual.Receipt{}, err
	}
	return receipts[0], nil
}
```

`playerEntityID` 来自已鉴权的会话，不来自请求体。公网入口只接收 `Kind`、格子坐标和 `Epoch` / `Seq` / `Base`。Player ID、服务器时间、Rules、私有密钥和广告验签密钥都由服务器填。

`Sync_MergeAd(ctx, player, proof, verificationKey, epoch)` 是给广告平台回调适配器用的内部入口。验签密钥来自服务端的依赖装配，不暴露给客户端。

示例只演示调用方式，实际每次调用的错误都要按业务处理：

- 接网络协议时，把 `mergecasual.ErrRule` 映射成业务错误码。
- 存储故障和内部故障按 [Nest / Entity](guide/02-nest-entity.md) 里回复错误判别的一节处理，判断是否可能已提交、能否重试。
- 不要把内部错误文本直接返回给客户端。

#### 3.4 场景与对应的框架契约

场景测试名都以 `TestMergeCasual` 开头。脚本要求表里每个场景都实际执行并通过，有跳过就算失败。

| 场景（测试名前缀 `TestMergeCasual`） | 业务选择 | 学到的框架契约 |
| --- | --- | --- |
| `CatalogReloadIsAtomicAndExistingBoardFrozen` | 非法热更被拒，合法热更发布新一代 | configdata 校验失败不替换当前快照；已捕获的值和旧快照不被新发布改写；存档创建时冻结规则 |
| `MalformedStateFailsClosedAndPublicViewExcludesSecrets` | 加载时严格 JSON、范围与哈希校验 | 存档被改（未知字段、负充能、非法等级、错配置 hash）时拒绝解码；视图不含密钥、账本与配置，且不与存档共享内存 |
| `BoundedLedgerRetainsOldReceiptsAndRejectsOverflow` | 命令账本填满 128 条 | 满了拒绝新命令而不淘汰旧回执，旧命令一小时后重放仍得原回执、`Effect` 为零；出售会让金币超过业务上限时拒绝 |
| `BoardAuthorityAndMergeRules` | 自合并、跨链、锁格、空格、越界 | 业务拒绝不写任何状态（存档与定时器字节不变）；移动交换不丢物品身份，合成精确消耗两格 |
| `WarehouseAndUnlockHaveAtomicCosts` | 仓库存取、解锁扣 wallet 金币 | 资产与棋盘同事务：重复解锁、存进已占用的仓库格、取到未解锁的格子都被拒，不重复扣费 |
| `ProducerReplayDoesNotRerollOrChargeTwice` | 同一生产命令八个并发 | 单实体 Nest 串行 + 业务序号：一次 stamina 扣体力与一次充能、一份掉落；同序号改目标被拒；次数用尽被拒且不扣体力 |
| `SellUndoCannotDuplicateItemsOrGold` | 出售后紧接着的一条命令内、十秒内可撤销 | 撤销与出售各留回执，重放撤销不再加物品；已撤销的出售再撤销、超过十秒再撤销都被拒 |
| `OrdersConsumeRecipeAndRewardOnce` | 订单精确消耗一级链的二级、三级物品 | 订单奖励只随命令回执发一次，重放四次不再加金币；配方不符被拒 |
| `OfflineBatchIsAtomicAndRejectsCloudConflicts` | 离线批次中途一步非法、过期 `Base`、跳号、上传整张存档 | 一个批次是一个 Nest 事务：任一步失败整批不落 DAO；整批重放得到原回执；版本冲突与未知命令被拒 |
| `DeviceTakeoverFencesOldWritesAndFreezesRules` | 新设备用下一张登录票接管 | 接管提高 Epoch，旧设备的命令被拒、新设备能查旧回执；同票重试不再推进、旧票被拒；接管时传入的新配置不改已有存档 |
| `ChallengeServerWinAndConcurrentClaim` | 挑战期内合出四级物品、八个并发领奖 | 胜负由服务器在合成那一刻判定并删除定时器；并发领奖只发一份 |
| `PersistentDeadlineExpiresOnceAndCancelsOldChallenge` | 迟到一小时的 Tick、重复 Tick、新挑战上的旧期限、期限时刻到达的合成 | 定时器 ID + 挑战身份 + 原期限三重核对，迟到的一次 Tick 只判负一次；重试开局不重排期限；命令先按服务器时间判负，不能靠调度延迟赢。这个用例里实体一直在内存，由用例手动投递 Tick；离线重载见第二部分 |
| `UndoRestoresStateRandomResultAndTimer` | 生产 / 开局后 handler 失败 | 存档、随机结果、定时器节点与 stamina 的体力一起回滚；重试得到与回滚前相同的掉落 |
| `OfflineRecoveryKeepsRemainderCapsAndRejectsBackwardClock` | 生产器次数与体力离线恢复 | 充能保留未满一周期的余数；体力由 stamina 惰性结算，`recover` 不写体力，未满一周期的零头不丢、满了停表；不自动产出物品；服务器时钟回退被拒 |
| `AdProofAuthorityBindingReplayAndDailyQuota` | 伪造签名、错绑玩家、过期、八个并发同一回调、同一业务日第四次 | 验签、到账回执与 stamina 发体力同事务；同一证明并发只到账一次、过期后重试仍认原回执、同 ID 改内容被拒；每业务日三次上限 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令：业务闭环、结算重试、TCP 重连与拒绝路径 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路；鉴权与提交器是替身（[Robot](ROBOT.md)） |

所有 Nest 场景的夹具都按同样的顺序开局：

1. 建档之前先登录一次。这次登录必须被拒，也不建棋盘。
2. 经 enter 的 `Sync_EnterInit` 建档。`EnterFirst` 监听经 wallet 发 30 金币。stamina 的零值状态就是满体力（100），不用另外发。
3. 用第一张票调 `Sync_MergeLogin` 建棋盘。

被拒的命令除了存档和定时器不变，还要求 wallet 余额和 stamina 状态都不变。表中的数值都是样例，不是公共框架规则。这些场景能证明到哪一步，见第二部分。

### 4. 在首登时冻结配置

`OpenCatalog` 用 `configdata.MustRegisterObject` 登记 `merge_rules`（文件 `merge.json`）。`Validate` 失败时整次加载或重载被拒，旧快照继续服务，见[配置与数据表](guide/07-config.md)里“发布是整体的”一节。

入口先取 `catalog.Current()`，再用 `CaptureRules` 得到 `Rules` 值，传给 `Sync_MergeLogin`。首登时整份 `Rules` 和它的 hash 写进存档。之后的充能周期、价格、挑战时长和广告体力都用这一代。接管登录时传入的新配置会被忽略。公网请求不携带 Rules。

这是本例的业务选择。合成棋盘的价格和充能周期一旦改了，玩家的离线预测会全部失效，所以已有存档不静默换表。

体力是例外。体力归 stamina 模块，规则每次读写时取当前值，改了立刻对所有玩家生效。stamina 不支持按存档冻结体力规则。

要让老玩家用新数值，业务要写一次显式的存档迁移：按 hash 识别旧代，重算后写回。登录覆盖做不到这件事。回执里记了配置 hash，以后可以核对某次扣款用的是哪一代价格。

### 5. 处理离线批次、设备接管和结果未知

`Sync_MergeBatch(ctx, player, commands)` 一次最多 16 条命令，在同一个 Player 事务里依次执行。每一步都按上一步交给 wallet / stamina 之后的余额判断。

任一步非法（包括模块拒绝），整批回滚，不落 DAO。handler 只在全部成功后才 `SetMergeState`，模块的写入由 Nest undo 一起撤销。

批次里的命令都用这次请求的服务器时间。客户端的离线时间戳不作为收益依据，所以伪造离线时长刷不了生产器。

各种情况的处理：

| 情况 | 结果 | 注意 |
| --- | --- | --- |
| 原序号、原命令重发 | 返回原回执。物品、金币、体力和定时器都不变（`Effect` 为零，不再调模块） | 回执不记金币和体力，它们在 wallet / stamina 里。当前状态另读 `View` |
| 同序号换内容、跳号、过期 `Base` | 拒绝 | 先取服务器 `View`，按自己的冲突策略重新预测。不能上传整张客户端棋盘覆盖 |
| 新设备接管 | 已鉴权入口持久分配下一张登录票，调 `Sync_MergeLogin` 提高 Epoch 和 Revision。同票重试只返回视图，旧票和跳票被拒 | 登录票的分配和认证在业务接入层完成，客户端传一个数字不算登录 |
| 结果未知 | 保持原 Epoch / Seq，用 `Sync_MergeReceipt(ctx, player, currentEpoch, originalSeq)` 查询，见 3.3 的 `resolveUnknown`。新设备也能查到旧设备已提交的回执 | 不要换一个 Seq 再发。框架层面的提交未知按 [Nest / Entity](guide/02-nest-entity.md) 里回复错误判别的一节处理 |
| 服务器侧事实改变了 Revision | 挑战到期、广告到账、接管都会提高 Revision。旧批次不会静默覆盖这些已提交的事实 | 重新取视图，再做离线预测 |

本例让 `Sync_MergeLogin` 同时负责首登和接管。接管时仍要传首登那把密钥，handler 会核对两者相等。这样在首登结果未知时，不会给已有存档换一把新密钥。

账本是 Player 上的持久业务事实，和资产同事务，所以长期有效，不是服务的短期去重环。也因此金币用 wallet 的 `Add`（不留回执），不用 `Apply(业务键)`，因为 wallet 的去重窗口只有 128 次。

命令账本和广告账本各至多 128 条，满了拒绝新写，不淘汰旧回执。淘汰会让旧请求被当成新请求，重复发放。

### 6. 恢复次数与限时挑战

#### 惰性恢复

生产器次数每 5 秒恢复 1 次，上限 3。它不排定时器，而是在下一条命令（或显式的 `recover` 命令）到达时，按服务器时间一次算完。未满一周期的余数保留，满了丢弃溢出的时间。

体力由 stamina 模块同样惰性结算：缺省每 5 分钟 1 点，上限 100，零头保留，满了停表，时钟回拨不恢复。每次 `Current` / `Spend` / `Grant` 时按本条消息的业务时间现算。合成的 `recover` 不写体力。

读视图不推进充能和挑战。客户端要先发 `recover`，再按新版本继续离线预测。视图里的体力是那一刻的当前值，之后的恢复由客户端按 stamina 的公式（`db/def/stamina.go`）自己推算。

#### 限时挑战

限时挑战用持久定时器。`start` 经 stamina 扣两点体力，记下期限。handler 的 `saveMerge` 每次写存档时都替换挑战定时器：`RemoveTimer` 删掉旧节点，`NewTimerAt` 按新期限建节点，ID 记进 `MergeWakeTimer`。挑战结束后就不再挂定时器。

胜负只由服务器判定：

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant P as Player DAO
    participant T as 实体定时器
    C->>N: start（Epoch / Seq / Base）
    N->>P: stamina 扣体力，记挑战身份与期限
    N->>T: 登记期限
    N-->>C: 回执
    C->>N: merge（期限前合出四级）
    N->>P: 先按服务器时间判是否已过期，再判胜
    N->>T: 挑战结束，删除节点
    T->>N: 期限到且仍在进行：投递 Tick
    N->>P: 核对节点 ID / 挑战身份 / 原期限，判负
```

- 期限之前合出新的四级物品才算赢。已有的四级物品、客户端上报赢、延迟的 Tick 都不能判胜。
- 命令到达时先按服务器时间判是否已过期。即使到期的 Tick 还没投递，过期后的合成也赢不了。
- 到期回调核对节点 ID、挑战身份和原期限，旧事件不会结束新挑战。
- 实体不在内存期间到期的节点，加载后只触发一次，框架不追帧，见[时间](guide/10-time.md)里按实体的持久定时器一节。本例据此只把当前挑战判负，不补开局，也不补产出。
- 领奖用 `claim` 命令，参数是挑战身份。胜利发挑战金币，失败只收口。
- 重试开局不延长原期限。用新序号重试已领奖的挑战，不会再付奖。

### 7. 广告奖励、视图与存储格式

#### 广告奖励

广告样例模拟受信任平台的“已完成观看”回调。HMAC-SHA256 签名绑定证明 ID、Player ID、过期时间和奖励类别，验签密钥由服务端注入。

验签通过后的处理：

- 先查原回执，再判断新证明是否过期。已到账的证明过期后重试，仍认原回执，不重新发放。
- 同 ID 换内容，拒绝。
- 体力经 stamina 的 `Grant` 发，可以超过上限，到硬顶为止。发不足（被硬顶截断）时整笔拒绝，不吞掉证明。
- 新证明同一业务日至多三次。业务日的算法参照 checkin，用 `clock.BusinessDay`，按 `time.business_timezone` / `time.business_day_start` 切日，缺省 UTC 零点，见[时间](guide/10-time.md)里业务时区与业务日一节。
- 证明 ID 的格式参照 wallet 的业务键：1～64 个 ASCII 字母、数字和 `-` `_` `:`。

真实平台的签名协议、订单查询、撤销与补偿、激励广告 SDK 都没有接入。不要相信客户端上报的“观看成功”。

#### 客户端视图

重连时调用锁内的 `Sync_MergeView` 取当前视图。`View` 去掉了私有随机密钥、命令账本、广告账本和整份配置。

不要给 `MergeState` 加 Sync 标记，也不要直接下发整个实体。wallet 和 stamina 的状态各自标了 sync，经它们自己的视图下发。需要推送时，按[玩家接入](PLAYER-ACCESS.md)里 self_sync 一节写业务视图。

#### 存储格式

存储格式分两层：

- DAO 持久键：`MergeState` / `MergeWakeTimer` 的 `store` 键（`merge_state` / `merge_wake_timer`）就是 Mongo 里的键。`roost add timer` 加的节点和种子字段也一样。以后改 Go 字段名时要保留原 `store` 键。改了 `store` 键或删了字段，库里的旧键不再加载，下一次整文档写回时就丢了，`roost generate` 和加载时只打 WARN。要改就先离线迁移，见 [schema 变更手册](SCHEMA-MIGRATION.md)里的现行规则一节。
- 业务 JSON：`MergeState` 里的 `Schema=1` 是业务格式版本。加载时拒绝未知字段、未知版本、越界数值和不符的配置 hash。改业务格式同样要离线迁移，并配套改代码。只改 DAO 字段的 `_schema` 不会迁移 JSON 内容。

### 8. 扩展路线

| 方向 | 从哪个源码 / 文档学 | 框架接法 | 业务仍需定义 |
| --- | --- | --- | --- |
| 内购与钻石到账 | [purchase 模块](../../modules/purchase/README.md)、[platform](../../service/platform/) | 待发序号与 Player 奖励同事务，终态后清理 | 产品、支付签名、退款与审计 |
| 邮件与补偿 | [MailboxClaim](../../modules/mailbox/files/game/controllers/mailbox.go.tmpl)、[MailboxClaimReward](../../modules/mailbox/files/game/handler/mailbox_claim_reward.go.tmpl)（mailbox 业务模块） | 服务预留、玩家侧幂等奖励、服务提交多阶段 | 邮件有效期与补发规则 |
| 活动与排行 | [活动接线](../../demo/internal/service/game/activity.go.tmpl)、[服务篇](guide/09-services.md) | 活动贡献只在首次真实付款时提交；排行写累计快照、只增不减 | 活动窗口、奖励档位 |
| 推送与客户端 | [Sync](guide/04-sync.md)、[玩家接入](PLAYER-ACCESS.md) | 业务视图经 self_sync 推送 | 客户端预测、冲突提示与表现 |

本例的夹具没有实现这些路线。

### 9. 常见错误

- 把客户端存档当真相。离线玩法最容易写成“客户端上传整张棋盘，服务器存下来”，这样客户端能任意改资产。本例只接受命令，由服务器重新执行。
- 在定时器回调里改别的东西。回调里只经组件 API 操作本 Player 的期限，不另建调度器，也不直接改节点 map，见 [SLG 手册](SLG-INTEGRATION.md)里定时器回调能做什么一节。
- 在 handler 里发同步 Nest 请求。框架会拒绝，返回 `ErrSyncInHandler`。需要别的实体一起变化时，用多实体 Sender。
- 锁目标无法识别。不写 `target` / `targets` 时，Nest 生成器把类型名含 `Entity` 的参数推断为锁目标，本例是 `IMergePlayerEntity`。找不到时 `roost generate` 报错并点名 handler，见 [Nest 生成器](../../codegen/docs/NEST_RUNTIME.zh-CN.md)。

### 10. 练习

加“多个生产器各自冷却”或“限时活动棋盘”。先写清楚拥有者、幂等身份（用哪个序号域）、事务参与者、配置代际和恢复语义，再选 Nest、定时器或 Saga。不要另造一套和框架平行的持久状态机或并发状态机。

## 第二部分：验收

### 11. 跑业务纵切

```bash
bash scripts/test-merge-casual-generated.sh
```

脚本按 3.1 的步骤生成一个工程，用 replace 指回当前仓库，然后依次做这些检查：

1. 跑 3.4 的 16 条顶层场景，带 `-race`。其中 1 条是业务 Robot。16 条必须全部实际通过，有一条 skip 也算失败。
2. 对生成工程执行 `go build`、`go vet`、`roost id check` 和 `roost generate --check`。
3. 跑已装模块自带的场景：`roost module verify`，由 `genre-common/modules.sh verify` 调用。每个模块的通过数必须等于本检出 `modules/<名>/module.yaml` 里的 `verify.pass`，而且 0 skip。本类核对 enter、wallet、stamina、rules，以及 stamina 和 rules 的联动场景 `stamina+rules`。联动场景按 stamina 的 `module.yaml` 里 `with.rules.verify.pass` 核对。每个模块结束时打印 `module verify: <名> n/n skipped=0`。
4. 把真实依赖用例复制进工程，只做 `go vet`，不运行。

成功后临时工程会被删除。失败时，或者设置了 `ROOST_MERGE_CASUAL_KEEP=1`，工程会保留下来。

`scripts/pretag.sh` 每次发版都会跑这个脚本的缺省模式。根包的 `TestGeneratedScriptsAreInPretag` 会检查它没有从 pretag 里漏掉。第 4 步只编译真实依赖用例，所以生成器的签名一变，发版前就会编译失败。真实依赖模式（第 12 节）不在 `dataengine-env.sh test` 里。改了 `game` 模板、`add dao`、`add timer` 或 Nest 的生成逻辑时，手动跑一次。

#### 业务 Robot

业务 Robot 用例是 `TestMergeCasualRobotBusiness`，由 `scripts/testdata/robot-common/install.py` 安装，也就是 3.1 里的 Robot 那一步。它走真实的 TCP 和 PB，经正式 Sender 和 Nest 写到 DAO，断言业务闭环、结算重试、TCP 重连和各条拒绝路径。安装时还会生成 `cmd/robot` 和 `loadtest/README.md`。

Robot 用例里的鉴权和持久化都是替身，不能代替上线验收。各类玩法的网络验收边界见 [Robot](ROBOT.md)。

#### 纵切覆盖范围

这个脚本用公共 CLI 生成的 Player DAO、实体定时器、Sender 和 Nest，加上 enter、wallet、stamina 三个模块，在 15 个业务组合下检查：

- 事务：合成存档和模块状态在同一笔里提交或回滚。
- undo 回滚。
- 业务幂等和期限核对。
- 配置原子发布，以及首登时冻结进存档。
- 视图的字段裁剪。

缺省模式没有覆盖的部分见[限制](#限制)一节的“测试覆盖范围”。

### 12. 跑真实 WAL / Mongo 崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备一个独立的 Mongo 副本集，把地址设到 `ROOST_DATAENGINE_IT_MONGO_URI`。不要指向生产库或共享的业务库。如果用的是共享的隔离环境，遵守那份说明里的持锁和命名规则。然后运行：

```bash
ROOST_MERGE_CASUAL_REAL=1 bash scripts/test-merge-casual-generated.sh
```

脚本跑完第 11 节的全部检查后，再跑 `TestMergeCasualRealCrashRecovery`。这次运行用一个唯一的 DAO 库和一个独立的 WAL 目录。用例分六步：

1. 子进程经文件 WAL 提交 enter 建档、首登、两次生产、一次广告到账和开挑战。业务命令用缺省的 async。后台投影是关着的，用例断言 WAL 里有 7 条已确认、未投影的记录：新建 Player 1 条，enter 建档 1 条，5 条业务命令。新建 Player 那一条是 strict 的，因为在 Nest 之外用 `Create` 新建持久实体时，会单独补一条 strict 隔离事务。然后父进程 SIGKILL 自己启动的这个子进程。屏障里的视图记下了取视图的时刻。体力随业务时间恢复，所以冷加载后按同一时刻重算再比对。
2. 父进程用同一个 WAL 和 Mongo 冷加载，业务时间推进一小时。核对完整的存档摘要、公开视图和定时器 ID，并核对冷加载已经把存量挑战的期限报告给驱动索引（`DueOf`）。再重放第一次生产，掉落不变。再重放已过期的原广告证明，不会再到账。
3. 启动驱动自己的投递循环 `Driver.Start`，这和进程装配用的是同一个入口。用例不手发 Tick，也不调用 `DeliverDue`。循环投递一次加载后的补触发：过期一小时的挑战只判负一次，充能恢复到上限，stamina 的当前体力回满 100，挑战结束后不再挂期限。`entitytimer.delivered_total` 正好增加 1。
4. 领取判负的挑战，重新开局，新期限进入索引，循环这时没有再投递。业务时间直接推进到这个期限。循环最多等 `MaxWait` 就会重读业务时钟，按时投递一次。挑战在期限时刻判负：`LastAt` 等于期限，修订号只加 1。投递计数变成 2。业务时钟在两次推进之间是冻结的，所以期限之前条目不会到期。
5. 再领取、再开局，合出四级物品获胜。领奖后重放三次，只得一份奖励：wallet 金币等于屏障时的金币加 30。这期间循环没有再投递，总计数是 2，`redelivered_total` 增量是 0。最后先停循环再关 Nest。`close` 和 `t.Cleanup` 里还会再停一次。
6. 正常关闭后，第三个进程再冷加载一次，核对存档摘要和视图。再重试第一次生产、领奖和原广告证明，存档不变。

成功后删除本次的库。失败时保留生成工程、WAL 和库名，方便诊断。

如果驱动循环没有完成第 3 步的补触发，用例会在等满 10 秒后失败，报 `driver loop did not deliver the overdue challenge expiry …`。

#### 崩溃恢复覆盖范围

- 已回复的提交在进程被 SIGKILL 后，可以从未投影的 WAL 恢复。业务命令是 async，写进 WAL 文件就回复。恢复的内容包括棋盘、回执、广告账本、挑战定时器，以及同一个 Player 上 wallet 和 stamina 的模块状态。
- 冷加载会把存量期限报告进驱动索引。
- 冷加载后，驱动投递循环会自动补触发一次。迟到一小时的挑战只判负一次。之后循环按时投递下一个期限。
- 跨进程重试不会重复生产、重复到账或重复发奖。

### 13. 判断问题归属

物品链、数值和广告策略本来就没有默认实现，缺了它们不算框架缺陷。反过来，只要是合法的接口调用，出现了丢期限、重复扣费或重复发奖、状态越权，或者生成物编译失败，都应该在公共实现里修。

本机功能、跨机故障和长稳要分开判断。缺少实际证据的项，按尚未验收处理。

## 限制

### 存档、配置与时间

- 命令账本和广告账本各至多 128 条，满了会拒绝新写。正式服要设计归档或分片，不能靠删历史或只保留最近一个序号绕过。
- 整个 `MergeState` 是一段业务 JSON，解码时超过 256 KiB 会被拒绝。正式服要按实际大小拆分。
- 存储只是教学规模：单批命令最多 16 条，整份存档每次整体编码提交，没有吞吐或延迟承诺，不能从功能测试推算容量。
- 已有存档沿用首登时的棋盘配置，热更不会改变它。要让老玩家用新数值，需要写一次显式的存档迁移。
- 体力规则跟 stamina 走，改了立刻对所有玩家生效，无法按存档冻结。需要冻结体力规则时要自己实现。
- `Sync_MergeLogin` 同时负责首登和接管，接管时必须传首登那把密钥。正式服宜拆成“首登生成密钥”和“接管只提 Epoch”两个入口。
- 改 DAO 的 `store` 键或删字段后，旧键不再加载，下次整文档写回就会丢失，系统只打 WARN。改之前先离线迁移。
- 实体不在内存期间到期的定时器节点，加载后只触发一次，框架不追帧。本例据此只把当前挑战判负，不补开局，也不补产出。
- 读视图不推进充能和挑战，客户端要先发 `recover` 再继续离线预测。

### 业务与接入

- 广告回调是模拟的 HMAC 签名，真实平台的签名协议、订单查询、撤销与补偿和激励广告 SDK 都要自己接。
- 视图只做了字段裁剪，公网 TCP 协议和客户端引擎要自己联调。
- 鉴权和登录票是合成的，上线前要接正式的登录链。
- 夹具里的数值都是样例，正式游戏要换成自己的。
- 本例没有实现这些，需要业务自己补，缺了也不算框架缺陷：登录票的持久分配、内购、邮件补偿、活动排行和推送（按第 8 节的源码自己接）、客户端预测与冲突提示、公网鉴权与限流、跑酷和物理关卡的判分。

### 测试覆盖范围

- 业务纵切脚本的缺省模式用替身提交器，不经过文件 WAL 的 fsync，也不写 Mongo。要验证持久化，跑 `ROOST_MERGE_CASUAL_REAL=1` 模式。
- 缺省模式下，定时器由用例手动投递生成的 Tick Sender，实体一直在内存里。驱动投递循环和加载后的补触发只在真实依赖模式里覆盖。
- 两种模式都不连 Redis 和 NATS。
- 单批超过 16 条的情况没有测，广告账本也只测到每日三次，没有填到 128 条。
- 崩溃恢复用例不覆盖提交在途或结果未知时的崩溃，也不覆盖磁盘断电、WAL 损坏或丢盘。
- 崩溃恢复用例用冻结的业务时钟，循环按 `MaxWait` 重读。系统时钟下的长时间计时、准入失败重试和 Redeliver 由 entitytimer 包的测试和 `TestEntityTimerGeneratedProjectEndToEnd` 覆盖，这里不覆盖。
- 多进程、跨机、容量和长稳都没有验证，上线前要自己测。
