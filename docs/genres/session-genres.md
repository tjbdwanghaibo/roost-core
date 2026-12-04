# 短局与轻交互玩法实战指南（回合 PvP / 合作 Roguelike / 异步社交经营）

本指南汇总三类典型的短局与轻交互玩法——**双人回合 PvP**、**双人合作 Roguelike** 与**好友互访异步社交经营**，展示如何在 `game` 模板上先组合现成模块（`room`、`turn`、`friends`、`wallet`），再只手写极少量核心玩法差量。阅读本篇可快速对比“顺序回合房间”“同时投票房间”与“无房间双 Player 互访”三种高频后端模式的共用契约与差异。

一键生成并保留三类示例工程：

```bash
ROOST_GENRE_KEEP=1 ROOST_GENRE_MODULE=example.com/myduel bash scripts/test-turn-pvp-generated.sh
ROOST_GENRE_KEEP=1 ROOST_GENRE_MODULE=example.com/mycoop bash scripts/test-coop-roguelike-generated.sh
ROOST_GENRE_KEEP=1 ROOST_GENRE_MODULE=example.com/myfarm bash scripts/test-social-sim-generated.sh
```

完整参考应用见 [game-demo](../../demo/README.md)；多人实时派对或 8 人自走棋见 [实时派对房间](party-room.md) 与 [自走棋](auto-chess.md)。

## 1. 三类玩法架构对比与实体建模

三类玩法虽然题材不同，但都遵循**“复用模块管席位/回合/好友/钱包，业务字段以严格 JSON 追加在主 DAO 末尾，全部状态变更经 Nest 锁与事务原子提交”**的建模思路；核心差异在于是否需要独立 `Room` 实体、权限由席位还是好友关系判定，以及是否需要后台定时器驱动推进。

```mermaid
flowchart LR
    subgraph RoomMode["房间模式：回合 PvP / 合作 Roguelike"]
        C1[已鉴权请求 + Session 连接标识] --> S1[MultiSync_ScenarioCommand]
        S1 --> N1[Nest 排序加锁\nRoom World 锁档 + Player]
        N1 --> R1[room 席位与代际\nturn 顺序回合与期限 / CoopState 投票]
        N1 --> P1[Player wallet 领奖]
    end
    subgraph FarmMode["无房间模式：异步社交经营"]
        C2[已鉴权请求] --> S2[单实体种植收获 / 双 Player 帮助]
        S2 --> N2[Nest 锁 主人 Player\n或 主人 + 访客 Player]
        N2 --> P2[friends 好友校验\nSocialFarm + wallet 收获入账]
    end
```

### 核心差异一览

| 维度 | 回合 PvP（`turn-pvp`） | 合作 Roguelike（`coop-roguelike`） | 异步社交经营（`social-sim`） |
| --- | --- | --- | --- |
| 复用模块 | `turn`（连带 `room`）、`wallet` | `room`、`wallet` | `friends`、`wallet` |
| 锁目标实体 | `[Room, Player]` | `[Room, Player]` | 种植/收获 `[主人]`；帮助 `[主人, 访客]` |
| 追加 DAO 字段 | `RoomDao.PvpState`（`nosync`） | `RoomDao.CoopState`（`nosync`） | `PlayerDao.SocialFarm`（`nosync`） |
| 成员准入 | 监听 `event.RoomJoining` 校验名单 | 监听 `event.RoomJoining` 校验名单 | 锁内校验 `friends` 好友关系 |
| 推进机制 | `turn` 顺序回合 + `TurnDeadline` 实体定时器 | 双人同时投票屏障，分歧按固定种子裁决 | 无定时器，收获时比对 `ReadyAt` 与业务时钟 |
| 扩展模块方式 | 在 `game/components/turn/pvp.go` 扩展超时扣血与终局 | 独立实现同时投票与终局 `Claimed` | 直接复用 `friends` 与 `wallet`，零侵入 |
| 重放是否要求在线 | 是（沿用 `turn` 语义，重启后需先 `RoomReconnect`） | 否（只验 `Member` 代际与连接，重启后可直接查回执） | 无席位概念，仅校验好友/本人身份 |
| 核心规则摘要 | 轮流攻击命中得 1 金币，30 秒超时扣行动方 1 血，归零终局 | 三阶段投票选路，通关后各自领 10 金币 | 种植后好友可帮缩 10 秒一次，成熟由主人收 5 金币 |

## 2. 共用工程结构与核心契约

三类工程均由公用起盘流程生成：`roost project new -template game` → `roost module add`（`Player` 主 DAO、玩家 TCP 接入与 `Room` 实体/定时器均由模块安装计划代办，无需手动执行 `add entity` / `add dao` / `add timer`）→ 主 DAO 末尾追加玩法字段 → 放入业务代码 → `roost generate`。

### 核心文件布局

| 路径 | 职责 |
| --- | --- |
| `game/modules/scenariorules/rules.go` | 纯玩法状态机（包名避开 `rules` 模块） |
| `game/handler/scenario.go` | Nest handler；房间玩法用嵌有 `view.RoomHolder`（回合 PvP 再嵌 `view.TurnHolder`）的窄接口 |
| `game/entities/room/scenario.go` | `event.RoomJoining` 名单准入监听；对玩法字段为空的普通房放行，避免影响 `room`/`turn` 自检 |
| `game/components/turn/pvp.go` | 仅回合 PvP：扩展 `turn` 组件的 `OnDeadline`（超时扣血）与 `advance`（分出胜负立即结束回合） |
| `game/modules/scenarionet/` & `protocol/def/scenario.go` | 业务 PB 定义及已鉴权 TCP 请求到生成 Sender 的分发边界 |
| `loadtest/scenario.go` & `cmd/robot/main.go` | 端到端 TCP Robot 步骤、幂等重试与换连接接管入口 |

### 关键设计契约

1. **服务端身份与时间权威**：
   - 公网请求只传目标唯一号 `RoomID`（房间玩法为房间号，经营为农场主人玩家号），由接入层经 `room.EntityID` 等换算为完整 EntityID，杜绝客户端跨实体类型伪造目标。
   - 玩家身份和连接标识全部取自服务端会话（`room.ConnectionKey(session)`），绝不从客户端 PB 读取；`nowUnixMilli` 由生成代码从 `fctx.NowMilli()` 自动注入。
   - 房间玩法开房 `ScenarioOpen` 由服务端宿主在同一事务内开房并写入名单，随后成员经 `RoomJoin` 入座（回合 PvP 再由房主调 `TurnStart` 开局）。
2. **身份围栏与断线接管**：
   - 新命令走 `Room().Authorize(playerID, epoch, connection)`（回合 PvP 经 `turn.CheckEnd` 走同一检查），一次校验代际、连接与在线状态。
   - `room` 在线状态不落盘，重启后全员断线，换连接发新命令须先经 `RoomReconnect` CAS 拿新代际；合作 Roguelike 重放最后一条回执只核对 `Room().Member` 与席位连接，重启后无需重新上线即可拿回原回执。
3. **有界单条回执去重 vs 长期防重事实**：
   - 每名成员仅保留**最后一条**命令回执（含命令内容与结果，不含代际）：同 `Seq` 同内容返回原结果不重复发奖；同 `Seq` 换内容、跳号、过旧 `Seq` 或旧 `Revision` 一律拒绝且整笔回滚。
   - 这是有界去重，非永久账本。提交结果未知时须先查询权威状态，切勿换新 `Seq` 盲重试。合作通关领奖的长期“只发一次”由 `CoopState.Claimed` 保证，金币直接调不留回执的 `Wallet().Add`。
4. **回合超时与离线不追帧**：
   - `roost module add turn` 自动为 `Room` 安装实体定时器并注册 `TurnDeadline`。`TurnStart` 登记首回合期限，到期由 `room.TimerDriver` 投递 Tick 在 Nest 锁内调用 `turn.OnDeadline` 与扩展的 `pvpTimeout`，推进一回合、扣行动方 1 血并续期；行动方按时出手则替换掉旧期限节点，分出胜负则清零期限。
   - 离线期间到期的回合节点，冷加载后只补触发一次、只消费一个回合（不追帧）。编写测试时通过 `clock.SetSource` 拨动业务时钟，**切勿调用包级的 `room.TimerDriver.SetClock`**（无法撤销，会污染同进程其他 Room 定时器测试）。

## 3. 框架边界（业务需自补项）

- **状态同步与客户端推送**：三类示例均未接入 `EntitySync`（`room` 模块不广播状态，合作 Roguelike 采用 `CoopView` PB 主动查询）；如需服务端实时推送，按 [Gate 与 Game 接入](../networking/gateway.md) 启用 `self_sync` 或房间同步组。
- **实时性与随机种子**：合作 Roguelike 为离散阶段投票，不含实时动作、技能或物理模拟；示例固定路线种子仅用于可复现演示，生产环境须由服务端建房时安全随机生成并持久化。
- **跨服协作与离线好友**：社交经营仅演示同进程双 `Player` 事务，`friends` 的双边加好友动作要求双方同进程在线；跨服访问者授权与跨 SID 交互需接入 Remote 或 [Saga](../core/saga.md)。
- **外围设施与容量**：除回合 PvP 真实档使用完整 `-recipe turn-pvp` 串联登录、匹配与独立 Gate 外，三类示例本身未包含公网账号、客户端引擎联调、跨机高可用与并发容量压测。

## 4. 运行端到端示例与真实存储恢复

### 4.1 离线端到端模式（默认）

无外部依赖，依次完成生成工程、装模块、代码生成、玩法场景测试（带 `-race`、含 loopback TCP Robot 重试与重连）、`go build`/`vet`/`roost id check`/`roost generate --check` 及已装模块的 `roost module verify`：

```bash
bash scripts/test-turn-pvp-generated.sh
bash scripts/test-coop-roguelike-generated.sh
bash scripts/test-social-sim-generated.sh
```

| 环境变量 | 作用 |
| --- | --- |
| `ROOST_GENRE_KEEP=1` | 成功后保留生成的临时工程（失败时自动保留） |
| `ROOST_GENRE_MODULE` | 自定义生成工程的 Go module 路径 |
| `ROOST_GENRE_OUTPUT` | 指定输出目录，保留工程源码与完整运行日志 |

生成工程内置的 `cmd/robot` 也可直接对接真实服务端口（票据由登录流程经环境变量注入）：

```bash
# 回合 PvP / 社交经营：按 steps.json 执行，房间玩法首步先发 {"Request":{"RoomID":<房号>,"Kind":"reconnect","Epoch":<代际>}}
ROOST_ROBOT_TICKET="<token>" go run ./cmd/robot -endpoint 127.0.0.1:7000 -steps steps.json

# 合作 Roguelike：双客户端完整三关 + 领奖 + 重连重放（须已 RoomJoin 入座）
ROOST_ROBOT_TICKET="<t1>" ROOST_ROBOT_PEER_TICKET="<t2>" \
  go run ./cmd/robot -endpoint 127.0.0.1:7000 -room <房号> -epoch <本人代际> -peer-epoch <队友代际>
```

### 4.2 真实依赖与崩溃恢复模式

**回合 PvP 真实档**（需隔离 Mongo 副本集、Redis、NATS 及本机 `etcd`/`jq`/`curl`/`mongosh`/`redis-cli`/`nats`）：先在两独立进程验证 `TurnDeadline` 的真实 WAL/Mongo 恢复与离线只消费一回合，再调用 `scripts/test-turn-pvp-real.sh` 拉起 `-recipe turn-pvp` 完整链路（真实 portal/account、匹配成局、独立 Gate → NATS → Game Ingress，回合中 SIGKILL 后重启续完对局）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
export ROOST_DATAENGINE_IT_REDIS_ADDR="127.0.0.1:6379"
export ROOST_DATAENGINE_IT_NATS_URL="nats://127.0.0.1:4222"
ROOST_TURN_PVP_REAL=1 GOWORK=off GOFLAGS=-p=2 bash scripts/test-turn-pvp-generated.sh
```

可选端口与日志变量：`ROOST_TURN_PVP_PORT_SHIFT`（默认 `35000`）、`ROOST_TURN_PVP_ETCD_PORT`（默认 `57779`）、`ROOST_TURN_PVP_OUT`。另可运行 `bash scripts/test-demo-turn.sh` 在 `game-demo` 上经独立 Gate 执行 `turn` 场景联调。

**合作 Roguelike 与社交经营真实档**（仅需隔离 Mongo 副本集，验证关闭后台投影时 `async` WAL 在半票/已领奖或生长中/收获确认节点遭遇 SIGKILL 后的冷加载逐字节恢复、重放幂等与第三进程终态一致）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
GOWORK=off GOFLAGS=-p=2 ROOST_COOP_ROGUELIKE_REAL=1 bash scripts/test-coop-roguelike-generated.sh
GOWORK=off GOFLAGS=-p=2 ROOST_SOCIAL_SIM_REAL=1 bash scripts/test-social-sim-generated.sh
```
