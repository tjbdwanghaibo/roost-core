# 实时派对房间实战指南

“我和朋友都看到星星，也都按了，为什么是他得分？”现有可运行示例是一个 **2～8 人抢星小游戏**：每回合一颗星，房间按服务端时间和处理顺序裁决，所有人看同一份公开比分。它既不只是大厅，也不是通用小游戏合集。本篇先讲透抢星，再用“把对手挤出平台”的碰撞淘汰作对照：成局、席位和领奖可以复用，但谁先出界不能靠记分板判。

快速生成并保留一套可编译的实时派对房间示例工程：

```bash
ROOST_PARTY_ROOM_KEEP=1 bash scripts/test-party-room-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)。示例命令生成的是抢星，不包含碰撞淘汰。

## 1. 架构与领域建模

### 抢星：先按、先看到、先被房间处理是三件事

1. **先确定谁在玩。** 匹配房按成局名单直接开打；房间码房先进入大厅，由房主在人够时开始。`service/session` 用来找回原房，不裁决能否入座。掉线玩家在宽限内重连接管原席，并非重新匹配；[补位规则](../../scripts/testdata/party-room/backfill.go.txt)只为**仍在进行的匹配房第一回合**中主动离开者腾出的座位找新人。暂时断线、宽限到期出局、房间码房少人，都不会因此开放补位。
2. **再裁决这一颗星。** [输入入口](../../scripts/testdata/party-room/handlers.go.txt)先在房间锁内把状态推进到服务端当前时刻，再由 [`State.Apply`](../../scripts/testdata/party-room/state.go.txt)核对席位、连接代、序号和回合。若两人都在出星后合法点按，房间先处理的那条得一分并标记星已取走，后处理的得到 `late`。提前点是犯规，累计到上限出局；迟到的上回合输入不能抢下一颗星。得分回包丢失时，原样重发该席**最近一条**指令可取回回执，不会再加一分。
3. **让玩家看懂结果。** 每人拿自己的输入回执；全房订阅[公开记分板](../../scripts/testdata/party-room/board_packer.go.txt)，知道当前星是否可抢、回合、比分和出局状态，但不提前拿到出星时刻或随机种子。常规回合结束时唯一领先者胜，平分则加时；到整局硬期限仍未分胜负，超时收局。领奖依赖服务器终态，不依赖客户端有没有播完胜利动画。

**公平的边界：** 房间保证“一颗星至多计一分”，不保证“现实里最早点屏幕的人赢”。同一更新到两台手机的时间不同，两次点击回到服务器的耗时也不同。[并发抢星用例](../../scripts/testdata/party-room/gameplay_test.go.txt)验证四人争同一颗星时一人得分、三人迟到，以及重发不重复计分；它没有测公网反应公平性。若要用反应速度排名，要先决定接受多大延迟差，再在不同延迟下记录各端看到出星、发出输入和拿到裁决的时间；不能把心跳间隔当作玩家计时精度，也不能直接采信客户端自报的按键时刻。

### 对照：把对手挤出平台（接入方案，不是现成小游戏）

两名玩家在平台边缘相撞。甲的屏幕上乙先掉下去，乙的屏幕上却是甲先掉下去。与抢星不同，**最先送达的“他掉了”不是胜负依据**。要先由权威模拟推进两人的移动、接触与边界检测，再把确认的淘汰结果交给业务房。可以这样划分职责：

| 环节 | 沿用抢星房间的部分 | 碰撞淘汰必须另做的部分 |
| --- | --- | --- |
| 成局与入场 | 匹配或房间码、成员名单、重连身份、结算领奖流程。 | 把本小局的席位绑定到可控制的角色；断线是否保留场上角色、淘汰后是否只观战，按玩法决定，不能直接套用抢星的补位窗口。 |
| 局内裁决 | 业务房保存本小局标识、谁还在场和已确认名次。 | 可接 [Core 物理房间服务](../services/physics-room.md)：客户端提交移动意图，模拟端推进位置和碰撞，业务定义何时算出界、同一模拟步两人出界算平局还是按其他规则排名。结果带小局身份和模拟步回传；业务房只接受当前局，每名玩家只记一次淘汰。 |
| 同步与恢复 | `SyncGroup` 继续发公开名次、存活名单和终局比分。 | 移动与碰撞需要独立的状态同步，不能从比分推算位置。重连要恢复当前场上位置、速度和存活状态；旧连接的输入不得再控制角色。物理服务重启丢失内存世界时，须另定重开或作废规则，不能把业务房冷加载当作物理续局。 |

**分开验收：** 抢星看同星并发、回执重放、过轮输入和宽限期重连；碰撞淘汰要另测两端画面不同但最终名次一致、同一步双人出界、淘汰回报迟到或重复、出界时恰好重连。现有物理房间提供模拟与同步能力，不代表已接好这个淘汰玩法。

### 现有抢星示例的实现

派对房间采用**服务器权威房间 + 实体心跳（100ms 档）+ 组同步广播**架构：独立 `PartyRoom` 实体（`EntityCategoryWorld`）独占座位、阶段、回合与计分，所有玩家输入、心跳帧与硬期限都在该实体的 Nest 锁内调用同一个 `Advance(now)` 推进；公开记分板通过 `nopersist,sync` 字段经 `SyncGroup` 与玩家自身视图复用同一条连接下发；永久金币与完赛次数留在 `Player` 实体上，在结算领奖时经多实体事务原服入账。

```mermaid
flowchart LR
    M[service/match\n弹性成局 & 补位队列] --> O[Nest 锁 PartyRoom\n开房 / 补位裁决]
    O --> S[service/session\nEnter Run + Attach 房间]
    C[客户端连接\nTCP / WebSocket / Dual] --> K[Sync_PartyConnect\n升连接代 + SyncGroup.Join]
    I[玩家输入] --> N[Nest 锁 PartyRoom\nAdvance(now) → Apply]
    H[实体心跳 100ms] --> N
    T[硬期限定时器] --> N
    N --> W[SaveRoom\n写 State / 算 Board / 同步心跳与期限]
    W --> F[提交后 Flush → SyncGroup 广播 Board\n与 self_sync 共用连接]
    W --> R[结算 → MultiSync_PartyClaim\n→ session.Finish → Disband & Destroy]
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 排队、弹性成局与补位队列 | `service/match` Store | 弹性队列 `GroupSize: 8, MinSize: 2, FillAfterSeconds: 20`；补位队列单独配置、由房间票 + 玩家票成局 |
| 玩家所在房间索引 | `service/session` Run | `Enter` + `Attach` 挂房间资源；重连靠 `Current` 找回；`Finish`/`Leave` 经 `Releaser` 归还座位 |
| 房间权威状态与私有数据 | `PartyRoomDao.State`（`dao:"nosync"`） | 存名单、规则快照、房主、座位、连接代、输入回执、随机种子与事件时刻；严格 JSON 解码 |
| 公开记分板 | `PartyRoomDao.Board`（`dao:"nopersist,sync"`） | 每次 `SaveRoom` 重算，业务 packer 仅放出 `Board`；不落盘，冷加载后下一拍重算 |
| 在线回合推进与宽限计时 | `PartyRoom` 实体心跳（`roost add heartbeat`） | 100ms 档可变步长，按时间戳判定；不持久，冷加载后在 `onHeartbeatInit` 按阶段重启 |
| 开局硬期限兜底 | `PartyRoom` 持久定时器（`roost add timer`） | `WakeTimer` 记节点 ID；心跳未运行或停摆时兜底强制结算 |
| 房间内广播同步 | `roomentity.SyncGroup`（`wiring/selfsync.Groups`） | 底层复用 `policy.Group`；开启 `self_sync: true` 与 `sync_groups: [party_room]`，与自身视图共用连接 |
| 建档、永久金币与完赛次数 | `enter` + `wallet` 模块 + `PlayerDao.Matches` | `MultiSync_PartyClaim` 同事务发放金币（0 奖励不调 `Add`）并置位座位 `Claimed` |

## 2. 模块复用与核心实现

抢星房间需要公开记分板组播、实体心跳与首回合补位，而标准 `room` 模块不提供广播，因此直接新建 `PartyRoom` 实体并借鉴连接代际围栏，同时复用 `wallet` 与 `enter` 模块：

```bash
roost project new party-room-practice -module example.com/party-room-practice -template game
roost module add wallet enter
roost add entity PartyRoom -category world && roost add dao PartyRoom --entity PartyRoom
roost add heartbeat --entity PartyRoom
roost add timer --entity PartyRoom
```

关键工程配置：
- `db/def/player.go` 末尾加 ``Matches int64 `store:"matches" dao:"nosync"` ``；`db/def/party_room.go` 加 ``State string `store:"state" dao:"nosync"` ``、``WakeTimer int64 `store:"wake_timer" dao:"nosync"` `` 与 ``Board string `store:"board" dao:"nopersist,sync"` ``。
- `game/entities/party_room/entity.go` 的注解在 `category=entity.EntityCategoryWorld`（建实体时 `-category world` 写下的）后面加上 `sync=true syncNamespace=party_room subjectPacker=NewPartyRoomBoardPacker`。
- 在 `roost.yaml` 的 `access.player` 下开启 `self_sync: true` 与 `sync_groups: [party_room]`，执行 `roost project sync` 生成 `game/entities/party_room/sync_group.go`，将其视图改为 `RoomSyncProfile` 并设置座位上限。不要额外自建第二个 `EntitySync` Manager，否则启动会报 `ErrEntitySyncObserverConflict`。
- 业务 handler 锁接口 `IPartyRoomEntity` / `IPartyPlayerEntity` 含 `Entity` 后缀供 Nest 自动识别；`roost add timer --entity PartyRoom` 生成的绑定校验测试为 `TestEntityTimerBindingForPartyRoomTimer`。

### 成局开房、重连与输入调用链

`nowUnixMilli` 由生成代码从 `fctx.NowMilli()` 自动注入；session 的 `RequestID` 全局唯一，因此跨玩家请求必须拼接玩家 ID。

```go
// 成局后开房并登记每名成员的 session Run，重连时靠 session.Current 找回房间
func openMatchRoom(ctx context.Context, client nest.Client, sessions *session.Service,
	match svcmatch.Match, rules party.Rules) (int64, error) {
	roomID, err := handler.PartyRoomIDForMatch(match.ID)
	if err != nil {
		return 0, err
	}
	roster := make([]int64, len(match.Members))
	for i, m := range match.Members {
		roster[i] = m.ID
	}
	if _, err := syncsender.NewPartyRoomSender(client).Sync_PartyOpenMatch(ctx, roomID, match.ID, roster, rules); err != nil {
		return 0, err
	}
	res := session.Resource{Kind: "party_room", ID: strconv.FormatInt(roomID, 10)}
	for _, id := range roster {
		run, err := sessions.Enter(ctx, id, session.EnterRequest{
			Kind:      "party-room",
			RequestID: match.ID + ":" + strconv.FormatInt(id, 10),
		})
		if err != nil {
			return 0, err
		}
		if _, err := sessions.Attach(ctx, id, run.ID, res); err != nil {
			return 0, err
		}
	}
	return roomID, nil
}

// 鉴权后重连：查回房间，提交更高接入层票号 ticket 升连接代；提交后自动 Join SyncGroup
func reconnect(ctx context.Context, client nest.Client, sessions *session.Service,
	playerID int64, ticket uint64) (int64, uint64, error) {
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

// 玩家输入：超时重试原样重发同一 Seq，不分配新序号
func grab(ctx context.Context, client nest.Client, roomID, playerID int64, epoch, seq uint64, round int) (party.Receipt, error) {
	return syncsender.NewPartyRoomSender(client).Sync_PartyInput(ctx, roomID, playerID,
		party.Input{Epoch: epoch, Seq: seq, Round: round, Kind: "grab"})
}
```

### 核心源码导航

| 顺序 | 示例源码 | 关注重点 |
| --- | --- | --- |
| 1 | `game/modules/partyroom/rules.go` & `state.go`（[rules](../../scripts/testdata/party-room/rules.go.txt) / [state](../../scripts/testdata/party-room/state.go.txt)） | 规则冻结、事件时间顺序 `Advance`、输入去重、连接代与房主转移 |
| 2 | `game/entities/party_room/room.go`（[源](../../scripts/testdata/party-room/room.go.txt)） | 唯一写入口 `SaveRoom`，统一维护 `State`、`Board`、心跳启停与硬期限 |
| 3 | `heartbeat_beats.go` & `timer_handlers.go`（[heartbeat](../../scripts/testdata/party-room/heartbeat_beats.go.txt) / [timer](../../scripts/testdata/party-room/timer_handlers.go.txt)） | 冷加载 `onHeartbeatInit` 重启心跳与硬期限节点核对 |
| 4 | `board_packer.go` & `sync_group.go`（[packer](../../scripts/testdata/party-room/board_packer.go.txt) / [group](../../scripts/testdata/party-room/sync_group.go.txt)） | 仅同步 `Board` 的白名单视图与房间同步组声明 |
| 5 | `game/handler/party_room.go`（[源](../../scripts/testdata/party-room/handlers.go.txt)） | `SyncGroup` 成员变更、多实体领奖、归还与关房销毁 |
| 6 | `backfill.go` & `backfill_match.go`（[规则](../../scripts/testdata/party-room/backfill.go.txt) / [匹配循环](../../scripts/testdata/party-room/backfill_match.go.txt)） | 基于房间票的业务层中途补位与防超员裁决 |

### 心跳、同步组广播与中途补位

- **唯一写入口 `SaveRoom`**：玩家输入、100ms 心跳回调与硬期限定时器均先调 `Advance(now)` 再经 `SaveRoom` 写回——只要处于 `playing` 阶段就保持心跳开启与硬期限登记，结算后统一关闭。在可回滚的业务路径上只调用心跳的 `Start` / `Stop`（随事务 undo 回滚），**不要调用 `Reg.Close`**（立即生效且不回滚）。
- **`SyncGroup` 与 `self_sync` 共用连接**：`SyncGroup` 成员关系随座位生命周期在 handler 中变更，且事务内调用会自动延迟至提交后生效，回滚不会误推。客户端按命名空间 `party_room` 与 `player` 分流（读 `PlayerDao.Wallet.Coins` 前需先用 `db.ApplySyncPlayerDao` 合入嵌套补丁）。若 `Board` 含每拍变化的剩余毫秒会带来 10Hz 增量带宽，生产环境建议改发回合结束时间戳由客户端倒计时。

| 业务时机 | Handler | `SyncGroup` 操作与效果 |
| --- | --- | --- |
| 玩家连上房间 | `PartyConnect` | 提交后 `Join`；会话重开的同步周期下发 `player` + `party_room` 全量 |
| 玩家主动离开 | `PartyLeave` | 提交后 `Leave`；下个同步周期收到房间 remove，自身视图不受影响 |
| 归还座位 | `PartyRelease` | 提交后 `Leave`；最后一个座位归还并关房时调用 `Disband` 广播移除 |

- **业务层中途补位**：匹配房首回合有人主动离开且房间仍在进行时，宿主在锁内经 `PartyBackfillOffer` 递增补位轮次，随后在事务外以 `backfill:<房间ID>:<轮次>` 向独立补位队列提交一张 `party_room` 房间票；匹配循环将一张房间票与若干快速加入玩家票弹性 `Commit`（同一张房间票并发提交只成一局），再投递 `PartyBackfill` 由房间锁内按实时空位逐个接受或拒绝，被拒者以 `requeue:<MatchID>:<玩家>` 重新入队，彻底杜绝超员。

### 接入避坑要点

| 常见问题 | 原因 | 解决方式 |
| --- | --- | --- |
| `roost generate` 报 `found no entity parameter` | 锁接口名未包含 `Entity` 后缀 | 锁接口命名为 `IPartyRoomEntity` / `IPartyPlayerEntity` |
| 竞态检测 `-race` 报错 | 测试协程在心跳并发写入时直接读房间 DAO | 统一经只读 Nest handler（`durability=memory`）读取快照 |
| `service/session` 请求冲突 | `RequestID` 全局唯一，多玩家共用了同一个 ID | 拼接成局 ID 与玩家号（`<matchID>:<playerID>`） |
| 回调中需要调匹配或 session | 心跳/定时器回调处于实体锁内，禁止阻塞 I/O 或同步 Nest | 将匹配排队、撤票与 session 变更放到事务外宿主逻辑 |
| 启动报 `ErrEntitySyncObserverConflict` | 在开启 `self_sync` 后又自建了第二个 `EntitySync` Manager | 直接复用生成的 `roomentity.SyncGroup` 挂载到 `PlayerSelfSync` |

## 3. 并发、断线重连与防重机制

1. **可变步长心跳与时间顺序结算**：心跳驱动为可变步长（上一拍未完则跳拍不追帧），判定严禁依赖“第几拍”。`Advance(now)` 处理已到期的掉线宽限、回合结束与整局硬期限；星是否可抢则由 `Apply` 和 `BoardAt` 比较当前时刻、出星时刻及已抢标记。[可变步长用例](../../scripts/testdata/party-room/rules_test.go.txt)对同一输入时刻与顺序，用不同心跳步长推进到相同终点并比较状态；不意味着网络抖动导致输入顺序改变时，赢家仍然不变。
2. **冷加载重启心跳与硬期限兜底**：实体心跳不持久，进程重启冷加载房间时须在 `onHeartbeatInit` 中按持久阶段（`playing`）重新启动心跳；房间已加载而心跳停摆时，持久硬期限定时器可调用同一个 `Advance` 收口；若实体已卸载，过期节点在冷加载后补处理，不会主动唤醒房间。
3. **四类身份隔离与重连全量同步**：Gate 连接、账号令牌、Entity Sync 会话和 `service/session` Run 彼此独立。断线只关闭连接、保留 `SyncGroup` 成员关系；宽限内携更大 `ticket` 调 `PartyConnect` 提升连接代，拒绝旧连接代输入与迟到断线事件，并在会话重开的同步周期自动下发 `player` 与 `party_room` 全量。重启后 `SyncGroup` 成员不持久，重连调用 `PartyConnect` 重新 `Join`。
4. **并发抢夺、领奖防重与安全删档**：同回合并发抢星由单实体锁串行裁决，每席按单调 `Seq` 保留最后一条回执（重放不重复计分）。局末 `MultiSync_PartyClaim` 同时锁定 `Player` 与 `PartyRoom`，检查 `Enter().Built()` 与业务金币上限，将 `Wallet().Add` 与座位 `Claimed` 同事务提交；`session.Finish` 的 `Releaser` 至少调用一次，因此归还接口必须幂等，且在未领奖前拒绝归还；所有座位归还后 `Disband` 同步组，待下个同步周期推送 remove 后调用 `EntityAccess.Destroy(..., true)` 经 DataEngine 删档（删档后该 ID 永不复用）。

## 4. 框架边界（业务需自补项）

- **高频模拟与帧同步**：实体心跳档位固定为 50ms～60s（最高 20Hz）且不追帧；动作格斗、物理强对抗需改走帧同步（[MOBA](moba.md)）或 [物理房间服务](../services/physics-room.md)。
- **传输协议选型**：玩家接入层（嵌入 TCP 与独立 Gate）已同时支持 **TCP**、**WebSocket**（`infra/network/wsconn`）并可按需启用 **Dual**（TCP + KCP/UDP Hybrid，见 [Gate 与 Game 接入](../networking/gateway.md) 与 [双链路传输](../networking/gateway-dual-transport.md)），足以覆盖派对短局与浏览器/移动端接入；若需裸 UDP 或非 Dual 自定义传输协议则需自行实现接入层。
- **跨机 HA 与跨服发奖**：房间是归属开房进程的本地实体，崩溃后依托同一份 WAL / Mongo 冷加载续跑，不会自动跨机接管（如需跨机交接可参考 MOBA 宿主交接）；`MultiSync_PartyClaim` 仅限同原服原子提交，跨 SID 发奖需接入 [Saga](../core/saga.md)。
- **匹配与外围服务**：原生补位、防跨队列双排、房间短码服务（生产环境切勿像示例那样用房号 36 进制编码，须改用 directory 短码）、大厅房间列表、跨服务房间事件对账（`SyncBus` 为可丢广播）、掉线 AI 托管、观战、公网接入票号签发及容量压测需业务自行补齐。

## 5. 运行端到端示例（抢星）

默认离线模式（无外部依赖，验证可变步长等价性、弹性成局与房间码、100ms 心跳驱动与 `SyncGroup` / `self_sync` 同连接推送、并发抢星与回滚、宽限内重连与掉线提前结算、业务层补位防超员、多实体领奖销毁、Robot TCP 闭环以及 `wallet` / `enter` 模块自检）：

```bash
bash scripts/test-party-room-generated.sh
# 成功后保留生成工程以便阅读
ROOST_PARTY_ROOM_KEEP=1 bash scripts/test-party-room-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证局中抢星后 SIGKILL 从未投影 `async` WAL 逐字节恢复房间状态、`onHeartbeatInit` 按持久阶段重启心跳在一拍内完成结算发奖，以及 `EntityAccess.Destroy` 删档后第三进程不再加载该房间）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_PARTY_ROOM_REAL=1 bash scripts/test-party-room-generated.sh
```
