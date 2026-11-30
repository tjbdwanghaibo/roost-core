# 实时派对房间框架学习与验收

这篇手册讲怎样用 core 的正式接口做“2～8 人短局实时小游戏”：成局、进房、房间逻辑帧、房间内同步、断线重连、结算与销毁。第一部分按这个顺序讲框架怎么用、为什么这样设计；第二部分讲验收脚本能证明什么。

文中的业务夹具叫“抢星”。每回合服务端在随机时刻放出一颗星，星星出现后第一个抢到的人得分。抢跑记犯规，犯规两次淘汰。三回合后唯一领先者胜，平分进入加时，开局 30 秒的硬期限到了强制结算。

这套规则只是学习和验收用的样例。框架与生成器不带任何派对玩法规则，生成器也不生成这些业务文件。完整的参考应用是 [game-demo](../../demo/README.md)，其他游戏类型的手册见[模块目录](README.md)的“学习文档”一节。

想先看跑通的样例，在仓库根目录运行下面的命令。生成工程会保留在脚本打印的临时目录里（第 3.1 节）：

```bash
ROOST_PARTY_ROOM_KEEP=1 bash scripts/test-party-room-generated.sh
```

## 第一部分：学习

### 1. 适用玩法与前置阅读

这篇写给准备用 core 做派对、聚会、抢答、躲避类短局房间玩法的后端工程师。

先读[入门](../GETTING-STARTED.md)、[Nest / Entity](guide/02-nest-entity.md)、[Sync](guide/04-sync.md) 和[时间与定时器](guide/10-time.md)。第一次学的话，建议先读[合作塔防手册](TOWER-DEFENSE-INTEGRATION.md)的第一部分，那里把房间实体、命令序号、多实体领奖讲得最细，再回来读这篇。

这类玩法用**服务器权威房间 + 实体心跳**：

- 一个房间实体拥有座位、阶段、回合与计分。玩家输入都在这个实体的 Nest 锁内裁决。
- 回合推进由房间自己的心跳（100ms 档）按业务时间完成。
- 结果经房间同步组（`access.player.sync_groups`）推给房间全体成员。它和玩家自身视图共用同一条连接。

和塔防的区别：塔防每一步都由持久定时器触发；这里在线推进靠心跳，持久定时器只做硬期限兜底。

需要逐帧确定性、客户端预测或高于 20Hz 权威模拟的玩法不适合这条路，看 [MOBA](MOBA-INTEGRATION.md) 的 Lockstep 或第 8 节。

### 2. 各状态的拥有者

| 业务状态 | 拥有者 | 框架接法 | 业务边界 |
| --- | --- | --- | --- |
| 排队与成局 | `service/match` 的 Store | `Enqueue` → `Candidates` → `Grouping` → `Commit`。同一 requestID 重放返回同一张票，一人只有一张有效票；同一票集合并发提交只成一局。本例用弹性人数队列 `Queue{GroupSize: 8, MinSize: 2, FillAfterSeconds: 20}`：凑满 8 人立即开；不满时，最早一张票等满 20 秒（业务时钟）后 2～7 人也开。存储按同一规则拒绝过早的不满员局（`ErrGroupNotReady`） | 已开局房间的中途补位由业务层写（第 6A 节），框架没有补位 API |
| 玩家在哪个房间 | `service/session` 的 Run | 每名成员一个 Run（`Enter`，请求 ID 必填且全局唯一），再 `Attach` 房间资源。重连用 `Current` 找回房间。`Finish` / `Leave` 触发业务 `Releaser` 归还座位 | 一名玩家同时只有一个有效 Run。Run 的期限按秒计，`TTL` 要长于一局 |
| 房间：名单、规则快照、阶段、房主、座位、回合时刻、种子 | PartyRoom 实体 DAO 的 `State`（`nosync`，只落库） | `roost add entity PartyRoom` + `add dao`。锁档 World，领奖时与 Player 同一事务 | 座位上存分数、犯规、出局、连接代、最后一条输入回执、领奖与归还标记。整段是业务 JSON，严格解码。种子与星星出现时刻只存在这里 |
| 公开记分板 | PartyRoom DAO 的 `Board`（`nopersist,sync`） | 每次写 `State` 时由 `SaveRoom` 一起算出。业务 packer 只开放 `Board` 一个视图 | 不落库，冷加载后由下一拍重算 |
| 回合推进、星星出现、断线宽限 | PartyRoom 的实体心跳 | `roost add heartbeat --entity PartyRoom`，100ms 档。回调在实体锁与事务内按 `Beat.Now` 推进 | 心跳不持久。判定只看时间戳，不按“第几拍” |
| 开局硬期限 | PartyRoom 的持久实体定时器 | `roost add timer --entity PartyRoom`。开局时登记，结算时删除 | 心跳没在跑（冷加载、驱动停摆）时由它兜底结算 |
| 建档 | enter 模块（`PlayerDao.Enter`） | `roost module add enter`。首次初始化走 `EnterInit`，生产环境由 `EnterGame` 触发。领奖 handler 查 `Enter().Built()` | 派对没有初始资产，不写 `EnterFirst` 监听 |
| 永久金币 | wallet 模块（`PlayerDao.Wallet`，`persist,sync`，经自身视图推给本人） | `roost module add wallet`。领奖 handler 在同一笔事务里调 `Wallet().Add(reward)`，奖励为 0 时不调（`Add(0)` 会报 `wallet_invalid`） | “领过没有”记在座位的 `Claimed` 上，不用 wallet 的 `Apply` 回执。wallet 不设持有上限，派对的 100 万上限读 `Balance()` 手写 |
| 完赛次数 | Player DAO 的 `Matches`（玩法自己的字段，`nosync`） | 多实体 `MultiSync_PartyClaim(player, room)`，持久级别缺省 async | 局内分数和永久金币只在领奖事务里发生关联 |
| 补位 | 房间状态的 `Backfill`（轮次、本轮房间票是否挂出、已处理的补位成局），以及补位队列里的房间票 | handler `PartyBackfillOffer` / `PartyBackfill` 在实体锁内裁决。宿主与匹配循环 `game/modules/partymatch` 在事务外排队、撤票、成局 | 座位是权威。超员由进房 handler 拒绝，存储不做这个保证（第 6A 节） |
| 房间内同步 | `roomentity.SyncGroup`（`wiring/selfsync.Groups`，装在 self_sync 的 Manager 上） | `access.player.self_sync: true` + `sync_groups: [party_room]`。handler 在连接、离开、归还时调 `Join` / `Leave` / `Disband`，事务内的调用在提交后才生效 | 成员规则由业务定。生成器只出声明文件 `sync_group.go` 与 bootstrap 接线（第 5 节） |

```mermaid
flowchart LR
    M[match: Enqueue → Commit] --> O[Nest 锁 PartyRoom: 开房]
    O --> S[session: Enter + Attach 房间]
    C[已鉴权连接] --> K[Nest: Connect 记连接代 + SyncGroup.Join 提交后生效]
    I[玩家输入] --> N[Nest 锁 PartyRoom: Advance(now) → Apply]
    H[心跳 100ms] --> B[Nest 锁 PartyRoom: Advance(now)]
    T[硬期限定时器] --> B
    N --> W[SaveRoom: State / Board / 心跳启停 / 期限]
    B --> W
    W --> F[提交后下一次 Flush → 全体成员同一份 Board（与自身视图同一条连接）]
    W --> R[结算 → 多实体领奖 → session.Finish → Releaser 归还 → 关房 → 销毁]
    W --> Q[有人离开：宿主挂房间票 → 补位队列 Commit 房间票 + 玩家票]
    Q --> P[Nest 锁 PartyRoom: PartyBackfill 按座位接受 / 拒绝 → 接受的人 session + Connect]
```

### 3. 跑通业务纵切

#### 3.1 生成工程

在仓库根目录，用 go.mod 声明的工具链运行：

```bash
ROOST_PARTY_ROOM_KEEP=1 bash scripts/test-party-room-generated.sh   # 保留生成工程以便阅读；不加 KEEP 时成功即删除
```

脚本会打印一个临时目录，生成工程在其中的 `project/`。脚本做的就是一个新工程的接入步骤：

1. 建工程：`roost project new party-room-practice -module example.com/party-room-practice -template game`。
2. 装模块：`roost module add wallet enter`。脚本经公用的 [`genre-common/modules.sh`](../../scripts/testdata/genre-common/modules.sh) `add` 调用它。Player 主 DAO、玩家 TCP 接入与 `access.player.self_sync: true` 由 enter 的安装计划代办。
3. 加房间实体：`roost add entity PartyRoom`、`roost add dao PartyRoom --entity PartyRoom`、`roost add heartbeat --entity PartyRoom`、`roost add timer --entity PartyRoom`。
4. 改业务文件，放入业务代码（见下表）。
5. 打开房间内同步：在 roost.yaml 的 `access.player` 下追加 `sync_groups: [party_room]`，再跑 `roost project sync`。它只创建一次的 `game/entities/party_room/sync_group.go` 是业务文件，换成本例的版本（[sync_group.go.txt](../../scripts/testdata/party-room/sync_group.go.txt)），视图改为 `RoomSyncProfile`，并设上座位上限。
6. 接入公共 Robot：在最终 `roost generate` 之前运行 `python3 scripts/testdata/robot-common/install.py <仓库根> <工程根> party-room`。它安装业务 PB、已鉴权 TCP → Sender 接线、`loadtest.Commands`、`cmd/robot` 与网络用例 `game/handler/robot_network_test.go`。自定义 module 名由安装器从 go.mod 读出。
7. `roost generate` 生成组件、访问器和 Sender。不要手改生成文件。
8. 最后跑 `roost module verify`（脚本经 `modules.sh verify` 调用），wallet 和 enter 自带的场景都要通过、不能有跳过。

PartyRoom 没有并入 room 模块的 `Room`。这个玩法要心跳、组同步记分板和补位，而 room 不广播。它只借鉴了 room 的代际围栏，也就是座位上的连接代。

第 4 步要动的文件：

| 文件 | 改动 |
| --- | --- |
| `db/def/player.go` | `PlayerDao` 末尾加 ``Matches int64 `store:"matches" dao:"nosync"` ``。金币与建档是 wallet / enter 的状态，安装器已经追加 |
| `db/def/party_room.go` | 加 ``State string `store:"state" dao:"nosync"` ``、``WakeTimer int64 `store:"wake_timer" dao:"nosync"` `` 与 ``Board string `store:"board" dao:"nopersist,sync"` `` |
| `game/entities/party_room/entity.go` | 注解里的 `category=entity.EntityCategoryOther` 换成 `category=entity.EntityCategoryWorld sync=true syncNamespace=party_room subjectPacker=NewPartyRoomBoardPacker` |
| `game/modules/partyroom/` | 业务包，含补位规则 `backfill.go` |
| `game/modules/partymatch/backfill.go` | 补位宿主与匹配循环 |
| `game/entities/party_room/` 下的 `room.go`、`heartbeat_beats.go`、`timer_handlers.go`、`board_packer.go` | 实体包里的业务代码。心跳、定时器这两个文件是 `roost add` 只在缺失时创建的业务文件，用夹具覆盖 |
| `game/handler/party_room.go` | handler |
| `game/modules/partyroom/rules_test.go` | 规则场景测试（[rules_test.go.txt](../../scripts/testdata/party-room/rules_test.go.txt)） |
| `game/handler/party_room_test.go` | Nest、心跳、同步、补位场景测试（[gameplay_test.go.txt](../../scripts/testdata/party-room/gameplay_test.go.txt)） |

生成的 `internal/bootstrap/generated.go` 已经用 `wiring/heartbeat` 与 `wiring/entitytimer` 装配两个驱动：Nest 可用后启动，停机时先停。业务时间都是 `fctx.Now`。

夹具的测试不起整个 App，所以在用例里手动 `Bind` / `Start` 驱动，业务时间用 `clock.SetSource` 拨。handler 的 `nowUnixMilli`、心跳的 `Beat.Now`、定时器的 `Fire.Now` 都读它，见[时间与定时器](guide/10-time.md)里讲业务时间取自 ctx 的一节。

#### 3.2 阅读顺序

| 顺序 | 文件 | 先回答的问题 |
| --- | --- | --- |
| 1 | `game/modules/partyroom/rules.go`（[rules.go.txt](../../scripts/testdata/party-room/rules.go.txt)） | 规则怎样校验、怎样按值冻结进房间？房间码是什么？ |
| 2 | `game/modules/partyroom/state.go`（[state.go.txt](../../scripts/testdata/party-room/state.go.txt)） | 房间存了什么、记分板裁掉什么？`Advance` 怎样按事件时间顺序结算宽限到期、回合结束与硬期限？输入去重、连接代、房主转移、提前结算、领奖与归还的规则？ |
| 3 | `game/entities/party_room/room.go`（[room.go.txt](../../scripts/testdata/party-room/room.go.txt)） | 为什么房间只有一个写入口 `SaveRoom`？心跳与期限定时器怎样跟阶段保持一致？ |
| 4 | `heartbeat_beats.go` / `timer_handlers.go`（[heartbeat](../../scripts/testdata/party-room/heartbeat_beats.go.txt)、[timer](../../scripts/testdata/party-room/timer_handlers.go.txt)） | 冷加载后心跳怎样重新启动？期限回调怎样核对节点身份？ |
| 5 | `board_packer.go`（[board_packer.go.txt](../../scripts/testdata/party-room/board_packer.go.txt)） | 同步视图怎样只放出 `Board` 一个字段？ |
| 6 | `game/handler/party_room.go`（[handlers.go.txt](../../scripts/testdata/party-room/handlers.go.txt)） | 每个 handler 怎样先 `Advance(now)` 再裁决？领奖怎样与 Player 原子提交？ |
| 7 | `game/entities/party_room/sync_group.go`（[sync_group.go.txt](../../scripts/testdata/party-room/sync_group.go.txt)） | 房间同步组声明了什么？成员关系在哪几个 handler 里变？ |
| 8 | `game/modules/partyroom/backfill.go`（[backfill.go.txt](../../scripts/testdata/party-room/backfill.go.txt)）、`game/modules/partymatch/backfill.go`（[backfill_match.go.txt](../../scripts/testdata/party-room/backfill_match.go.txt)） | 补位什么时候挂票、撤票？房间票的幂等身份是什么？超员的人在哪里被拒、怎样回到排队？（第 6A 节） |
| 9 | [gameplay_test.go.txt](../../scripts/testdata/party-room/gameplay_test.go.txt)、[rules_test.go.txt](../../scripts/testdata/party-room/rules_test.go.txt) | 各个场景怎样实际验证 |
| 10 | [persistence/recovery_test.go](../../scripts/testdata/party-room/persistence/recovery_test.go) | 局内 SIGKILL 后怎样冷加载、重启心跳、结算并删档 |

读代码时要分清几种身份：

| 身份 | 归谁 | 说明 |
| --- | --- | --- |
| Player / PartyRoom 的 EntityID | 框架 | 完整的实体 ID |
| 票 ID、Match ID | 匹配服务 | 排队与成局的身份 |
| Run ID | session | 一次“在房间里”的身份 |
| Entity Sync 会话 ID | 同步 | 就是玩家 ID。自身视图按它开会话，同步组的成员也是它。玩家实体 ID 用 `entity.GetUniqueIDFromEntityID` 换成玩家 ID |
| 输入序号、连接代（Epoch） | 房间 | 每个座位自己的序号域 |
| 接入层票号（ticket） | 接入层 | 单调递增，用来区分新旧连接 |

#### 3.3 用 Sender 调用

下面的文件放进保留的生成工程（例如 `internal/partyflow/flow.go`）可以直接编译。`client` 是当前服务的 Nest 客户端。

房间实体要先用 `EntityAccess.Create` 以 `PartyRoomIDForMatch(match.ID)` 建好。夹具在测试里直接建房间，没有演示 id-gen 与目录接线。

```go
package partyflow

import (
	"context"
	"strconv"

	"example.com/party-room-practice/game/handler"
	syncsender "example.com/party-room-practice/game/handler/syncsender"
	party "example.com/party-room-practice/game/modules/partyroom"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	svcmatch "github.com/tjbdwanghaibo/roost-core/service/match"
	"github.com/tjbdwanghaibo/roost-core/service/session"
)

// openMatchRoom 由成局方在 Commit 拿到 Match 后调用：名单、规则与时间都来自服务端。
// 同一 Match 重试返回原房间；每名成员一个 Run 并挂上房间，重连靠它找回房间。
func openMatchRoom(ctx context.Context, client nest.Client, sessions *session.Service, match svcmatch.Match, rules party.Rules) (int64, error) {
	roomID, err := handler.PartyRoomIDForMatch(match.ID)
	if err != nil {
		return 0, err
	}
	roster := make([]int64, len(match.Members))
	for i, member := range match.Members {
		roster[i] = member.ID
	}
	if _, err := syncsender.NewPartyRoomSender(client).Sync_PartyOpenMatch(ctx, roomID, match.ID, roster, rules); err != nil {
		return 0, err
	}
	resource := session.Resource{Kind: "party_room", ID: strconv.FormatInt(roomID, 10)}
	for _, id := range roster {
		// 请求 ID 在 session 里是全局身份：不同玩家不能共用同一个，所以带上玩家号。
		run, err := sessions.Enter(ctx, id, session.EnterRequest{Kind: "party-room", RequestID: match.ID + ":" + strconv.FormatInt(id, 10)})
		if err != nil {
			return 0, err
		}
		if _, err := sessions.Attach(ctx, id, run.ID, resource); err != nil {
			return 0, err
		}
	}
	return roomID, nil
}

// reconnect 是鉴权后的新连接：经 session 找回房间，Nest 记新连接代；连接 handler 在提交后 Join 同步组（宽限内重连是无变化的成功），
// 自身视图在会话打开的那个同步周期把玩家自己与房间一起全量推给新连接。
func reconnect(ctx context.Context, client nest.Client, sessions *session.Service, playerID int64, ticket uint64) (int64, uint64, error) {
	run, ok, err := sessions.Current(ctx, playerID)
	if err != nil || !ok {
		return 0, 0, err
	}
	attached, ok := run.Attached("party_room")
	if !ok {
		return 0, 0, party.ErrRule
	}
	roomID, err := strconv.ParseInt(attached.ID, 10, 64)
	if err != nil {
		return 0, 0, err
	}
	epoch, err := syncsender.NewPartyRoomSender(client).Sync_PartyConnect(ctx, roomID, playerID, ticket, true)
	return roomID, epoch, err
}

// grab 是一条玩家输入：超时重试时原样重发同一条（同一 Seq），不要分配新序号。
func grab(ctx context.Context, client nest.Client, roomID, playerID int64, epoch, seq uint64, round int) (party.Receipt, error) {
	return syncsender.NewPartyRoomSender(client).Sync_PartyInput(ctx, roomID, playerID, party.Input{Epoch: epoch, Seq: seq, Round: round, Kind: "grab"})
}
```

handler 的最后一个参数 `nowUnixMilli` 是约定名的业务时间参数。生成的分发包装在执行时从 `fctx` 填入这条消息冻结的业务时间，Sender 签名里没有它，调用方不传时间。详见[时间与定时器](guide/10-time.md)里讲业务时间取自 ctx 的一节。

#### 3.4 场景与框架契约

测试名都以 `TestPartyGame` 开头。表里的数值是样例，不是框架规则。这些场景实际证明到哪一步，见第 12 节。

| 场景 | 业务选择 | 学到的框架契约 |
| --- | --- | --- |
| `RulesValidateAndRoomCode` | 9 座、1 座、星星时刻超出回合、期限短于常规回合、输家奖励高于胜者都被拒；房间码能往返 | 规则只在开房时校验一次，按值冻结 |
| `RulesVariableStepEquivalence` | 同一组输入按一步、100ms、50ms、不规则、7 秒步长推进到同一时刻，状态逐字节相同。第一次推进就越过硬期限时，仍先结束第三回合再判胜。平分进入加时，直到期限按 timeout 结算，结算时刻就是期限本身 | 心跳是可变步长，掉拍、卡顿后一拍算一次。业务按事件时间顺序结算，结果就与步长无关 |
| `MatchmakingOpensOneRoomPerMatch` | 同一请求重放不重复排队，第二张有效票被拒。2～8 人弹性队列里四人等待不满 20 秒时，策略不出组，提交报 `ErrGroupNotReady`；业务时间推进 20 秒后四人成局，同一票集合并发两次 Commit 是同一局。同一 Match 并发开房三次是同一房间；换名单或换 Match 被拒，房间不变。每人一个 Run，重放 Enter 得到同一个 Run，第二个 Run 被拒；`Current` 带回房间 | service/match 与 service/session 的正式领域语义（内存存储）。开房 handler 用房间里记下的 Match 识别重放 |
| `CodeRoomFullAndLateJoinRejected` | 房主开房间码房间，7 人加入到 8 人满，第 9 人被拒且状态不变；重复加入无变化；开局后加入被拒 | 被拒的命令回滚：State、Board、心跳与期限都不变 |
| `HostLeaveTransfersHost` | lobby 里房主离开，房主转给下一个座位，座位让出；非房主开局被拒；局内房主离开同样转移，座位记为离开 | 房主是业务事实，存在房间状态里 |
| `HeartbeatDrivesRoundsAndGroupSync` | 没有输入时，心跳按业务时间放出星星、结束回合。每次 Flush 后，四个客户端（用正式的 `entitysync.Decoder` 解码）与服务端 Board 逐字节相同，客户端文档里只有 `board`。业务时钟一次跳过两回合，一拍就结算；结算后心跳与期限都停 | 心跳回调在实体锁与事务内。Board 的变化经 Nest 提交门进入下一次 Flush。同步组让全体成员订阅同一视图 |
| `FirstGrabWinsAndDuplicateInputDedup` | 四人并发抢同一颗星，只有一人得分，三人 late；重投三次回执不变、分数不变；旧序号、跳号、错类型、旧连接代都被拒，且不改状态 | 单实体 Nest 串行 + 业务序号去重 |
| `FoulEliminationAndUndoRollback` | 抢跑两次淘汰，之后的输入被拒；输入写入后 handler 失败，State、Board、心跳、期限全部回滚，重试成功 | undo 覆盖 DAO、心跳启停与定时器增删 |
| `ReconnectWithinGraceReturnsToSameRoom` | 断线后其他成员看到离线；宽限内经 `session.Current` 找回同一房间，连接代加一；旧连接的断开晚到也不踢新连接，旧连接代的输入被拒；新连接从全量开始 | 连接代与票号由业务存在房间里。断线后成员关系保留，会话重开的那个同步周期由框架让同步组重新订阅，业务不用再调用 |
| `GraceExpiryAndMidGameLeaveEndEarly` | 断线超过宽限，由心跳判掉线，之后不能再连；房主与另一人先后离开，房主转移，局内只剩一人时提前结算 | 宽限到期也是按时间顺序处理的事件。离开的玩家在提交后退出同步组，收到房间的 remove |
| `SettlementRewardsOnceAndRoomDestroyed` | 中途离开者 `session.Leave` 后立即归还座位；结算前、领奖前的归还被拒；领奖写入后失败会回滚。四人各四次并发领奖，每人只得一份：胜者 50、完赛 10、离开 0，金币记在 wallet 的 `Wallet.Coins`，完赛次数记在 Player 的 `Matches`。`session.Finish`（重放幂等）经 Releaser 归还，最后一个归还关闭房间，并在提交后解散同步组；下一个同步周期四名成员收到房间的 remove，自身视图还在。之后卸载实体，房间不再应答，心跳环为空 | 多实体领奖：Player 的金币（wallet）与房间的 Claimed 一起提交。Releaser 至少调用一次，handler 要幂等 |
| `SelfViewAndRoomShareOneConnection` | 两人连上房间：同一条连接的第一个全量里有自己的 Player（含 wallet 金币）与房间。用 `Wallet().Add` 改一人金币，只推给本人；房间变化推给两人，不扰动自身视图；断线重连后一个全量带回两路；离开房间只撤掉房间，自身视图照常 | self_sync 与房间组用同一个 Manager、同一个推送编号。客户端按命名空间（`player` / `party_room`）分流 |
| `MatchDeadlineTimerForcesSettlement` | 平分进入加时，心跳照常推进，然后心跳驱动停摆；持久期限到期按 timeout 结算，没有胜者，完赛者拿参与奖，心跳登记与期限都清掉 | 持久定时器不依赖心跳。两条路径调用同一个 `Advance`，结果相同 |
| `RulesBackfillSeats` | 房间码房间、满员房间不挂票。有人离开后挂第 1 轮（1 个空位，截止 = 第 1 回合结束），再问还是同一轮；别的轮次的成局全部拒绝。进房时已在房间的人与超员的人被拒。同一成局换顺序重投结果不变，换轮次或换名单报 ErrRule。补满后不挂票，再有人离开开第 2 轮；回合结束后撤回第 2 轮，迟到的成局全部拒绝。补位事实经严格 JSON 往返不变 | 补位的纯规则：轮次、空位、截止只看房间状态与时间戳 |
| `BackfillAfterMidGameLeave` | 四人房一人离开，宿主挂出房间票，重复 SyncRoom 是同一张票，队列里只有 1 张。一张玩家票与它成局、投递进房，重投不改房间。补满后队列为空，再跑匹配不成局。开房重放仍认原名单。补位的人有 session Run，连上后能抢星得分 | 用弹性 `Commit` 成补位局。房间票的排队身份 = 房间 + 轮次。房间按 Match ID 识别重投 |
| `BackfillConcurrentMatchesAdmitOne` | 一个空位，两个匹配器实例各取两名玩家，用同一张房间票并发 `Commit`：一个成功，另一个报 `ErrConflict`，它的两张玩家票仍在等待。赢的一局三次并发投到房间、再加两次完整重投，结果都是“一人进、一人拒”，房间只多一人。被拒的人按 `requeue:<Match>:<玩家>` 回到补位队列，连房间被拒 | 同一张房间票只成一局。不超员靠进房 handler 按座位拒绝，存储不校验人数 |
| `BackfillDeadlineWithdrawsTicket` | 第 1 回合结束后，匹配循环不给过了截止的房间票配人，宿主撤回仍在等待的房间票，之后不再补。另一个房间的房间票已被补位成局消耗时提前结算，撤票得到“已匹配”，这不算错误；这个迟到的成局进房全部被拒，房间不变，玩家重新排队 | 截止由房间状态判定，撤票与进房拒绝两道兜底 |
| `BackfillPlayerJoinsGroupWithFullSync` | 补位被接受后、连上之前，其他成员看到他的离线座位，他还不是同步组成员。连上后 `PartyConnect` 在提交后 Join，新连接收到一个全量（房间 + 自己的 Player），与服务端逐字节相同。他抢星得分后全体成员同步看到，之后都是增量。离开的人不再收到房间 | 补位进房的人走与开房名单相同的连接与同步路径 |
| `RobotBusiness` | 公共 Robot 经 loopback TCP / PB 发本玩法的业务命令：业务闭环、结算重试、TCP 重连与拒绝路径 | 网络接入、正式 Sender / Nest 与 DAO 是同一条链路。鉴权与提交器是替身（[Robot](ROBOT.md)） |

读自身视图里的金币时要注意：金币是 wallet 的嵌套状态，一次增量可能只带嵌套补丁。这时直接调 `patch.Values()` 会报 `apply nested patch before Values`。客户端要先用生成的 `db.ApplySyncPlayerDao` 把补丁合到基线上，再读 `Wallet.Coins`。

### 4. 房间的两个驱动：心跳与持久期限

房间有两样东西在推动局面：在线时的**实体心跳**，和开局登记的**持久期限**。两者最后都调用同一个 `Advance`，所以结果只取决于时间，不取决于是谁触发的。

#### 心跳负责在线推进

心跳的机制见[时间与定时器](guide/10-time.md)的“实体心跳”一节，这里只列本例用到的部分：

- 驱动按 10ms 一格推进，档位固定为 50ms～60s 共十档。本例用 100ms 档。
- 到期的登记交给 Nest，回调在实体自己的 worker 上执行，处在实体锁和事务之内。
- 每个登记同时至多有一拍在途。上一拍没跑完就跳过这一拍，不补发。
- `Beat.Elapsed` 给出距上次执行的业务时间。

本例的心跳回调只做一件事：`Advance(beat.Now)`，然后 `SaveRoom`。

判定只看时间戳。“星星出没出现”“回合结没结束”和心跳跑了几拍无关。玩家输入的 handler 也先 `Advance(nowUnixMilli)`，所以输入和心跳谁先拿到锁，结果都一样。

#### 心跳不持久

进程重启或实体卸载后，心跳不会自己恢复。要在 `onHeartbeatInit` 里按持久下来的阶段重新启动它。本例只在 `playing` 阶段启动。

心跳回调的持久级别缺省是 `async`。常规推进丢掉最后几拍没关系，下一次推进会按时间重算。奖励不走心跳，走领奖 handler 的事务，和 Player 的金币在同一笔里提交。

#### 持久定时器负责硬期限

硬期限用持久实体定时器实现，见[时间与定时器](guide/10-time.md)的“按实体的持久定时器”一节：

- 开局时登记，期限写在 `State.Deadline`，定时器节点 ID 写进 `WakeTimer`。
- 结算时删除。
- 它不依赖心跳。实体不在内存时，驱动会在实体加载后补触发一次。
- 回调先核对节点 ID 和期限，再同样调用 `Advance(fire.Now)`。

#### 只经 SaveRoom 写房间

`SaveRoom` 是房间唯一的写入口。它写回 `State` 和 `Board`，并让心跳与期限跟阶段保持一致：`playing` 时心跳在跳、期限已登记，其他阶段两者都停。

handler、心跳、定时器这三个调用方都不各自管理驱动。事务回滚时，DAO 的修改、心跳的启停、定时器的增删一起作废。

本例只用心跳的 `Start` / `Stop`。`Reg.Close` 立即生效、不随事务回滚，不要在可能回滚的业务路径上用它。

### 5. 房间内同步：SyncGroup

房间同步组让房间实体把记分板推给房间里的每个玩家。机制见 [ENTITY_SYNC](ENTITY_SYNC.md) 的“按组同步与 self_sync 共用连接”一节。本例里：

- 组 ID 是房间实体 ID，成员是房间里的玩家。
- 全体成员订阅同一个视图 `RoomSyncProfile`，所以同一次 Flush 里每个人收到的记分板是同一份。
- 同步组和玩家自身视图（self_sync）装在同一个 Manager 上，走同一条连接、同一个推送编号。
- 客户端按每个更新的命名空间分流：`party_room` 是房间，`player` 是自己。

#### 接线

1. 在 roost.yaml 的 `access.player` 下写 `self_sync: true` 和 `sync_groups: [party_room]`。
2. 运行 `roost project sync`。它在实体包里创建一次 `sync_group.go`，里面是 `SyncGroup` 变量。把其中的视图改成 `RoomSyncProfile`。
3. bootstrap 会把 `SyncGroup` 交给 `PlayerSelfSync`。

不要再自建一个 Manager 交给 Nest。Nest 只接受一个 `EntitySync` 观察者，Nest Mod 启动时会报 `ErrEntitySyncObserverConflict`。

组同步要求打开 self_sync，因为会话归自身视图管理。没开 self_sync、自己开关会话的进程，仍然可以用 `policy.Group`。

#### 只推送已提交的内容

Manager 是 Nest 的 `EntitySync` 观察者。Board 的修改要等事务确认后才进入下一次 Flush。被回滚的修改不会推出去。

#### 成员关系跟着座位变

成员的加入和退出都在 handler 里做：

| 时机 | handler | 调用 |
| --- | --- | --- |
| 玩家连上房间 | `PartyConnect`（connected） | `SyncGroup.Join` |
| 玩家离开 | `PartyLeave` | `SyncGroup.Leave` |
| 玩家归还座位 | `PartyRelease` | `SyncGroup.Leave` |
| 最后一个座位归还、房间关闭 | `PartyRelease` | `SyncGroup.Disband` |

这三个调用在 Nest 事务里发生时，会推迟到提交之后执行。事务回滚，它们就不发生。

会话由自身视图按连接开关：

- 断线只关闭连接，成员关系保留。
- 在宽限期内重连，那个同步周期里新连接会收到自己和房间的全量。业务不需要再调用任何东西。
- `Disband` 之后的下一个同步周期，成员收到 remove，房间注销，然后再销毁实体。

成员关系不持久。进程重启后，玩家重连时 `PartyConnect` 会再次 `Join`。

#### 视图只放出 Board

packer 只放出 `Board`。`State` 里有种子、星星出现时刻、票号和回执，它不标 sync，任何视图都拿不到。客户端收到的房间文档只有 `_id` 和 `board` 两个键。

#### 慢消费者与对象上限

这两点沿用 Manager 和接入层的契约，见 [Sync 指南](guide/04-sync.md)：

- 一帧被仍然活着的连接拒收时，会话被关闭。
- 一个会话持有的对象数受 `Limits.MaxObjects` 约束，缺省 100。派对房间每个会话只有一个房间对象，碰不到这个上限。

#### 推送频率

`Board` 里带着“本回合剩余毫秒”，心跳每一拍都会改它。所以 `playing` 阶段每个房间每 100ms 会产生一个增量。

想省带宽，就把剩余时间从 Board 里去掉，让客户端按回合结束时刻自己倒计时。这样 Board 只在有事件时才变。

### 6. 匹配、会话与重连

#### 成局

`service/match` 的票、成局和幂等语义见 [MOBA 手册](MOBA-INTEGRATION.md)的模块分工一节，以及 [Service 指南](guide/09-services.md)的“关键业务边界”。

本例用 `PartyRoomIDForMatch` 把 Match ID 散列成房间 ID。开房 handler 用房间里记下的 Match 识别重放，并拒绝散列碰撞。正式工程应该用目录实体或 directory 登记 Match → 房间。MOBA 的 BattleDirectory 可以参考。

#### 房间码

本例的房间码就是房间唯一号的 36 进制编码，可以被枚举。正式工程用 directory 一类的短码登记，带过期、可回收。不要把实体 ID 直接给玩家，见 [Service 指南](guide/09-services.md)“关键业务边界”里的名字与 directory。

#### 会话

`service/session` 的 Run 是“玩家正在这个房间里”的持久事实，见 [Service 指南](guide/09-services.md)的“Session 运行会话”一节。

Gate 连接、账号 token、Entity Sync 会话和 Run 是四个不同的身份。断线不会结束 Run，Run 结束也不会关闭玩家连接。

`Releaser` 至少调用一次，所以房间侧的 `Release` 必须幂等。它还要在奖励写进 Player 之前拒绝归还，这样房间不会在发奖之前关闭。

#### 重连

鉴权后的新连接用更大的票号调用 `Connect`，房间里这个座位的连接代加一。

客户端输入必须带当前的连接代。旧连接发来的东西，包括旧代、旧票号的断开事件，一律拒绝。

重投最后一条输入（同一序号、同一内容）总能拿回原来的回执，重连之后、结算之后都一样。

### 6A. 补位（业务层写法）

匹配房间开局后有人主动离开，而房间还在可补位阶段时，后来的玩家优先补进这个房间，不另开一局。

core 没有补位 API。本例在业务层实现补位，只用到 `service/match` 的弹性成局，以及它的两条契约：同一 requestID 排队幂等，同一票集合只成一局。

代码在这几个文件里：

| 内容 | 文件 | 工程里的位置 |
| --- | --- | --- |
| 补位规则 | [backfill.go.txt](../../scripts/testdata/party-room/backfill.go.txt) | `game/modules/partyroom` |
| handler `PartyBackfillOffer` / `PartyBackfill` | [handlers.go.txt](../../scripts/testdata/party-room/handlers.go.txt) | `game/handler` |
| 宿主与匹配循环 | [backfill_match.go.txt](../../scripts/testdata/party-room/backfill_match.go.txt) | `game/modules/partymatch` |

#### 流程

1. 挂房间票。有人 `PartyLeave` 之后，宿主调用 `Backfill.SyncRoom(room)`。handler `PartyBackfillOffer` 在实体锁内决定动作。同时满足下面三个条件时，它开下一轮（`Backfill.Round` 加一）并返回 List：
   - 仍可补位：是匹配房间，且在局内第 1 回合。
   - 有空位：开房名单人数 `Roster` 减去仍占座的人。只有主动离开会让出座位。
   - 没有挂着的房间票。

   宿主在事务外把房间票排进补位队列，requestID 是 `backfill:<房间 ID>:<轮次>`。房间票的主体 Kind 是 `party_room`，ID 是房间实体 ID，Score 是空位数，Payload 是轮次和截止时刻。补位队列是 `Queue{Mode: "party-backfill", GroupSize: 8, MinSize: 2}`，和普通成局队列分开。它不等人：一张房间票加一张玩家票就能成局。
2. 玩家排队。选“快速加入”的玩家排进同一个补位队列，Kind 是 `player`。
3. 成局。匹配循环 `Pass` 按票序取候选，给每张没过截止的房间票配最多 Score 张玩家票，然后弹性 `Commit`。
4. 进房。`Deliver` 通过 Nest handler `PartyBackfill(room, matchID, round, players)` 把人交给房间：
   - 房间按此刻的空位逐个接受，多出来的人被拒绝，本轮随之关闭。
   - 被接受的人各进一个 session Run，请求 ID 是 Match ID + 玩家号，和开房名单同一写法，并挂上房间。
   - 被拒绝的人按 `requeue:<Match ID>:<玩家>` 重新排进补位队列。
   - 最后再调一次 `SyncRoom`。还有空位就挂下一轮。
5. 连上房间。被接受的人和开房名单里的人一样，此刻还“未进房”，有一个宽限窗口。连上时 `PartyConnect` 在提交后 `SyncGroup.Join`，那个同步周期里新连接会收到房间（含他的新座位）和他自己 Player 的全量。

#### 怎样避免超员

房间票一次只会被一个 `Commit` 消耗。同一票集合只成一局；不同票集合争同一张房间票时，只有一个成功，其余得到 `ErrConflict`，它们的玩家票原样留在队列里。

下一轮只在本轮的房间票被消耗或撤回之后才开。再加上“一个主体在一个队列里只有一张有效票”，同一时刻一个房间至多一张房间票在等待，至多一批补位在途。

存储不认识房间票，也不校验人数。策略按 Score 取人，取多了（策略有缺陷，或按过时的空位数取）就由进房 handler 按座位拒绝。座位是权威，房间状态在实体锁内裁决。同一 Match 重投时，按 `Backfill.Applied` 返回原来的结果。

#### 幂等身份

| 动作 | 身份 | 重放 |
| --- | --- | --- |
| 挂房间票 | `backfill:<房间 ID>:<轮次>`（排队 requestID） | 同一轮重放得到同一张票；宿主在排队前崩溃，周期性 `SyncRoom` 补做 |
| 补位进房 | Match ID（房间 `Backfill.Applied`） | 返回原结果、不重复占座；同一 Match 换轮次或名单是 `ErrRule` |
| 进 session | Match ID + 玩家号 | 同一个 Run |
| 被拒重排 | `requeue:<Match ID>:<玩家>` | 不重复排队 |

#### 截止与撤票

本例的可补位阶段是第 1 回合，截止时刻就是第 1 回合结束，它也写在房间票的 Payload 里。阶段推进之后（回合结束或提前结算）：

- 匹配循环不再给过了截止的房间票配人。截止通常由心跳推进，而心跳回调不做 I/O，所以这一点不依赖宿主及时撤票。
- 宿主 `SyncRoom` 得到 Withdraw，就按同一排队请求取回那张票，再 `Cancel`。如果票已经被补位成局消耗（`ErrTicketMatched`），这不算错误：那个成局还在途，进房时房间会按“本轮已截止”全部拒绝，玩家重新排队。
- 宿主在有人离开、补位进房之后调用 `SyncRoom`，并且周期性对账。心跳推进的截止不会回调通知宿主，所以对账之前，过期的房间票会留在队列里（不会被配人），直到撤回或票期限到。

#### 补位范围

- 本例只补主动离开的座位。掉线出局的人仍是房间同步组成员，宽限期满也不会自动退组，他的座位不补。
- 房间码房间不补位。
- 离开的人保留座位记录，结算和归还要用。座位记录数上限是 `MaxSeatRecords`（16）。
- 补位和普通成局的优先级由业务匹配循环决定。本例玩家选“快速加入”才进补位队列。

### 7. 结算、归还与销毁

#### 结算

结算由服务端发起。局面变成 `settled` 后，对每个座位调用 `MultiSync_PartyClaim(player, room)`。它同时锁住 Player 和房间，按终局推导奖励：

| 座位结局 | 金币 |
| --- | --- |
| 胜者 | 50 |
| 其他完赛者（含犯规淘汰） | 10 |
| 中途离开、掉线出局 | 0 |

金币通过 wallet 的 `Wallet().Add` 加上，和座位的 `Claimed` 标记一起提交。重复调用返回同一数额。“只发一次”由 `Claimed` 保证，不用 wallet 的 `Apply` 回执，见 [wallet README](../../modules/wallet/README.md)。

这是同一原服内的多实体原子提交。Player 在别的 sid 时，要走 Saga / effect 原服协作，见 [Saga 指南](guide/06-saga.md)。本地 MultiSync 不会升级成分布式事务。

#### 归还

- 中途离开的人，`session.Leave` 之后立即归还座位。
- 完赛的人，领奖后 `session.Finish` 归还座位。

最后一个座位归还时，房间变成 `closed`。心跳和期限在结算时就已经停了。

#### 销毁

归还 handler 在提交后解散房间同步组（`SyncGroup.Disband`）。下一个同步周期成员收到 remove，然后再销毁实体。

真实进程用 `EntityAccess.Destroy(ctx, room, reason, true)` 删档。删档要经过 DataEngine 的删除准入，删档后同一个 ID 不能再用，见 [DataEngine 指南](guide/03-dataengine.md)的“冷加载与 schema”一节。默认测试夹具没有 DataEngine，只做内存卸载；真实依赖用例会走删档。

### 8. 框架没有什么

下面这些是派对房间常见、而 core 没有提供的能力。业务要自己补，或者判断这类玩法不适合走这条路。

| 没有什么 | 现状 | 业务怎么办 |
| --- | --- | --- |
| 高于 20Hz 的服务端权威模拟 | 心跳档位固定为 50ms～60s 十档，最短 50ms（`gameplay/heartbeat/tier.go` 的 `Periods`，见[时间与定时器](guide/10-time.md)的“实体心跳”一节） | 抢答、回合制、计时类派对游戏够用；动作、物理对抗类用 Lockstep（[MOBA](MOBA-INTEGRATION.md)）或物理房间（[PHYSICS-ROOM-SERVICE](PHYSICS-ROOM-SERVICE.md)） |
| 固定步长、追帧 | 心跳是可变步长：上一拍没跑完就跳拍，不补发、不追帧；`Elapsed` 夹在 `[0, max(1s, 档位)]` | 规则按时间戳和事件顺序写（本例的 `Advance`），不要按“第几拍”累加 |
| UDP / KCP 玩家接入 | 玩家接入层（嵌入 TCP、独立 Gate）只提供 TCP；`-features nettransport-kcp` 等只生成装配函数，监听、握手鉴权和 Session 绑定要宿主自己写（见 [MOBA](MOBA-INTEGRATION.md)、[GATEWAY](GATEWAY.md)） | 派对房间输入频率低，TCP 足够；要 UDP 就自己写接入 |
| 房间跨机接管、HA | 房间是普通本地实体，属于开房的进程；进程崩溃后只能用同一份 WAL / Mongo 冷加载恢复（第 13 节），不会自动迁到别的机器继续跑。本例的 Player 绑定固定 sid；rehome 可以断线改绑，但不迁移派对房间（见 [Service 指南](guide/09-services.md)“关键业务边界”） | 短局可以接受“崩溃 → 冷加载 → 硬期限结算”；需要跨机接管就另做 Remote 托管或宿主交接，MOBA 的宿主交接可以参考 |
| 跨服务广播的可靠送达 | SyncBus 是可丢广播：普通 NATS 至多一次，JetStream 有限重投（见 [Sync 指南](guide/04-sync.md)“SyncBus 的定位与丢失兜底”） | 房间内同步不走 SyncBus；跨服务的房间事件（大厅列表、好友在玩）要业务自己对账 |
| 存储原生补位 | 弹性人数成局已经提供：`Queue.MinSize` / `FillAfterSeconds`，“够 M 人、最早一张票等满 T 就开”（见 [Service 指南](guide/09-services.md)“关键业务边界”）。由存储扣空位、保证不超员的原生补位没有提供 | 按第 6A 节的业务层写法：房间票加玩家票在补位队列里弹性成局，进房 handler 按座位拒绝超员 |
| 房间码、大厅列表 | 没有房间码服务和房间列表 | 用 directory 做短码；大厅列表自己维护，可以丢、可以重建 |
| 掉线托管、AI 补位、观战 | 没有 | 写成业务规则；观战者可以只加入 Group 的成员、不占座位 |

### 9. 接入时容易踩的问题

| 现象 | 原因 | 做法 |
| --- | --- | --- |
| 场景测试的通过数对不上 | `roost add timer --entity PartyRoom` 会生成 `TestPartyRoomTimerTickHandlerMatchesTheDriver`；场景用例也以 `TestPartyRoom` 开头时，`-run '^TestPartyRoom'` 会多跑这一条 | 场景用例换一个前缀，本例用 `TestPartyGame` |
| `roost generate` 报 `found no entity parameter` | 锁接口名里没有 `Entity`，锁目标没被识别 | 接口名要含 `Entity`，本例是 `IPartyRoomEntity` / `IPartyPlayerEntity` |
| `-race` 报数据竞争 | 测试 goroutine 直接读 DAO，而心跳正在并发写房间 DAO | 经一个只读 Nest handler 读，夹具里是 `partySnapshot` |
| session 请求冲突 | session 的请求 ID 是全局身份，两个玩家用了同一个 `RequestID` | 本例用 Match ID + 玩家号 |
| 业务时间不可控 | 让调用方传 `now` | handler 用约定名参数 `nowUnixMilli`；测试用 `clock.SetSource` 拨时钟，并在 `t.Cleanup` 里恢复 |
| 心跳回调里需要做 I/O 或发同步 Nest 请求 | 回调和 handler 一样在实体锁内执行，不能做 I/O、不能发同步 Nest 请求 | 同步、session、匹配都在事务外调用 |
| 带宽比预期高 | Board 带着剩余毫秒，每拍都产生增量 | 见第 5 节的推送频率 |

### 10. 练习

加一个“抢答题”玩法：每回合下发一道题，题目放在 Board，答案只放在 State，第一个答对的人得分。

动手前先写清四件事：拥有者、幂等身份、事务参与者、恢复语义。答题判定仍然按时间戳写进 `Advance` / `Apply`，不要另起一个计时 goroutine。

## 第二部分：验收

### 11. 跑默认场景

```bash
bash scripts/test-party-room-generated.sh
```

脚本做这些事：

1. 按 3.1 的步骤生成工程。在 `generate` 之前用 `replace` 把 core 指回当前检出。
2. 以 `-race` 跑全部 `TestPartyGame` 场景：3 条规则、15 条 Nest / 心跳 / 同步 / 补位、1 条业务 Robot。必须恰好 19 条通过且没有 skip，否则脚本失败。
3. 对生成工程执行 build / vet、`roost id check`、`roost generate --check`。
4. 跑已装模块自带的场景，每行输出形如 `module verify: <名> n/n skipped=0`。
5. 把真实依赖用例复制进工程，只用 `go vet` 编译，不运行。

成功后删除临时工程。失败时，或者设置了 `ROOST_PARTY_ROOM_KEEP=1`，工程会保留下来。

业务 Robot 用例 `TestPartyGameRobotBusiness` 由 `scripts/testdata/robot-common/install.py` 安装，也就是 3.1 里 Robot 那一步。它走真实 TCP / PB → 正式 Sender / Nest → DAO 的业务闭环，覆盖结算重试、TCP 重连和拒绝路径，同时生成 `cmd/robot` 和 `loadtest/README.md`。其中鉴权和持久化是替身。各类玩法的网络验收范围见 [Robot](ROBOT.md)。

### 12. 默认模式用了哪些替身

默认场景跑的是正式生成的 DAO、实体心跳（真实驱动循环）、持久实体定时器、多实体 Sender 与 Nest、正式的 `wiring/nest` Mod 和 `wiring/selfsync`，以及 `service/match`、`service/session` 的正式领域实现。下面这些部分是替身：

| 部分 | 默认模式里的做法 | 真实路径在哪里覆盖 |
| --- | --- | --- |
| 提交器 | 替身，没有文件 WAL fsync 和 Mongo | 第 13 节的 `ROOST_PARTY_ROOM_REAL=1` |
| 房间销毁 | 只做内存卸载 | 第 13 节 |
| match / session 存储 | 内存存储，没有 Redis 和 RPC | match 的 Redis 补位见 `wiring/integration` 的 `TestMatchBackfillWithTwoMatchersOnRedis`：单机 Redis 与 Redis Cluster 上两个匹配器实例各用自己的连接与 `Store`，用与 `Pass` 同一规则的副本，不经房间的进房 handler。session 的 Redis 与 RPC 本例不覆盖 |
| 玩家接入层 | 连接激活、关闭直接调 `OnActive` / `OnClosed`，推送进内存客户端；不经嵌入 TCP / 独立 Gate，没有慢消费者断开 | 同一入口的真实 TCP 用例是 `wiring/selfsync` 的 `TestGroupsShareTheSelfSyncConnection` |
| 进程 | 单进程；补位的“两个匹配器实例”是同一进程里的两个 goroutine | 同上 Redis 用例 |

### 13. 真实 WAL / Mongo 崩溃恢复

先按[隔离环境说明](../../wiring/scripts/integration/README.md)准备一个独立的 Mongo 副本集，并设置地址变量 `ROOST_DATAENGINE_IT_MONGO_URI`。不要指向生产库或共享的业务库。然后运行：

```bash
ROOST_PARTY_ROOM_REAL=1 bash scripts/test-party-room-generated.sh
```

它在第 11 节的内容之后追加 `TestPartyGameRealCrashRecovery`，使用本次运行独有的 DAO 库和 WAL 目录：

1. 子进程经文件 WAL 提交（业务命令缺省 async）：三名玩家建档、成局开房、三人连接，把业务时间拨到星星出现，seat 0 抢到。后台投影关闭。用例断言 WAL 里有已确认但未投影的记录，房间处于 `playing`，心跳在业务视角已启动，期限已登记。然后父进程 SIGKILL 自己启动的这个子进程。
2. 父进程用同一份 WAL 和 Mongo 冷加载。房间 `State` 和期限节点 ID 与崩溃前逐字节一致。`onHeartbeatInit` 按持久阶段重新启动心跳，驱动环里恰好 1 个登记。重投崩溃前的输入，回执不变。
3. 启动心跳驱动循环，业务时钟越过三个回合。重新启动的心跳在一拍内按时间顺序结束回合，seat 0 唯一领先获胜，心跳和期限停下。三人各领奖两次（50 / 10 / 10），归还座位，房间关闭。`EntityAccess.Destroy(..., true)` 经 DataEngine 删档，心跳环变空。
4. 正常关闭后，起第三个进程冷加载：三人金币不变，房间不再被加载，对它领奖失败，金币仍然不变。

成功后删除本次的库。失败时保留生成工程、WAL 和库名，方便诊断。

这个用例说明了几件事：

- 已回复的输入和房间状态，在进程被 SIGKILL 后可以从未投影的 WAL 恢复。业务命令是 async，写进 WAL 文件就回复。
- 心跳不持久。冷加载后由业务的 `onHeartbeatInit` 按持久阶段重新启动，离线期间错过的回合在第一拍里一次结算。去掉 `onHeartbeatInit` 里按阶段启动心跳的那一行，用例会在冷加载核对处失败（`cold load lost the room: beat=false`）。
- 跨进程重试领奖不会重复发奖。
- 删档后房间不会再被加载。

### 14. 什么算框架问题

派对玩法、计分、房间码和大厅没有默认实现，这是业务要补的部分，第 8 节列出了这些能力。

如果在合法的接口调用下出现下面的情况，就是框架或生成器的问题，应该在公共实现里修：

- 丢输入。
- 重复发奖。
- 记分板泄露 `State` 里的字段。
- 已回滚的修改仍被推出去。
- 结算后心跳或定时器还残留着。
- 生成物编译失败。

## 限制

- `Reg.Close` 立即生效、不随事务回滚；在可能回滚的路径上只用 `Start` / `Stop` 启停心跳。
- `Board` 里带剩余毫秒时，`playing` 阶段每个房间每 100ms 推一个增量；要省带宽就去掉剩余时间，让客户端按回合结束时刻自己倒计时。
- 补位不超员靠进房 handler 按座位拒绝，存储不保证：匹配服务里超员的补位局照样成功，被拒的人要多排一次队。
- 一名玩家同时在补位队列和普通队列各有一张有效票时，可能被两边各成一局，因为存储不跨队列检查；业务要保证一名玩家同时只排一个队列。
- 补位不支持跨分区：房间票和玩家票必须在同一分区，不能用 `CommitAcross`。
- 心跳推进的补位截止不会通知宿主，过期的房间票会留在队列里直到宿主对账撤回或票期限到；宿主要周期性调用 `SyncRoom`。
- 补位吞吐没有测过，Redis 上的双匹配器补位用例也不经过房间的进房 handler。
- 房间数、成员数、心跳负载和推送带宽都没有容量数据；100ms 心跳档和 30 秒期限只是样例数值，不是延迟或吞吐承诺。
- 房间不能跨机接管：进程崩溃后只能在原 WAL / Mongo 上冷加载恢复。
- 崩溃恢复用例没有覆盖提交在途、结果未知时的崩溃，也没有覆盖磁盘断电和 WAL 损坏。
- 崩溃恢复用例不检查期限定时器的冷加载补触发，也不检查恢复后的同步推送：用例里的同步组只用来承接 `PartyConnect` 的 `Join`。
- 崩溃恢复用例里的三个玩家是逻辑玩家，不是三台客户端；它没有覆盖多进程部署、跨机、Redis / NATS，也没有容量和长稳数据。
- 样例的测试没有覆盖“未建档的玩家领奖”和“领奖后越过 100 万金币上限”这两条拒绝路径；照抄 `handlerPartyClaim` 的这两处检查时，自己补测试。
- 正式客户端与公网鉴权、接入层到 `Connect` 的票号签发、房间码短码服务、大厅列表、掉线托管与 AI 补位、观战、跨 sid 发奖都没有实现，需要业务自己补。
