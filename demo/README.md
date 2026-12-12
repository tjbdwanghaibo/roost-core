# `-template game-demo` 的源码

`roost project new <name> -module <mod> -template game-demo` 在 `game` 模板之上再生成**一条可运行的完整游戏链路**。链路包括登录、背包与经验、升级发奖励邮件、匹配、聊天、副本、送礼 saga、地图与服务端权威同步、lockstep 战斗、GM 运维面和机器人压测。

这个目录存放的就是它写进项目的文件。想看一个完整的 Roost 游戏工程长什么样，或者想照着改出自己的玩法，从这里开始。

延伸阅读与推荐动线：

1. **先跑起来**：按本文的[生成](#生成) → [本地实跑](#本地实跑)跑通一套完整进程和机器人冒烟。
2. **理解数据流与设计取舍**：先读[数据流：六条路径](../codegen/docs/DATA_FLOW.zh-CN.md)把握写入、同步、事件、Saga 与帧同步的整体路径，再按模块查阅[功能逐项说明](WALKTHROUGH.md)。
3. **深入框架契约与可选场景**：框架各层契约见[框架文档总览](../docs/README.md)；按需开启分区大世界、可编辑地形、建筑与顺序回合演练见本文后半部分。

## 生成

    roost project new planet -module example.com/planet -out ./planet -template game-demo
    cd planet

生成的工程依赖已发布的 roost-core。模板用到了尚未发版的 API 时，按下文[改动 demo 之后的检查](#改动-demo-之后的检查)用本仓库的工作树验证。

## 模板文件怎么存放

codegen 的其他模板是用 `fmt.Sprintf` 拼出来的字符串字面量。demo 体量大，又要被人照着改，所以存成真文件。这样能直接读、能 diff、能整段 review，不用在字符串里数 `%q`。

每个文件按生成后的路径存放，多一个 `.tmpl` 后缀。唯一的例外是 `internal/service/game/` 下的文件：它们写到工程里 game 服务自己的目录 `internal/service/<game 服务名>/`。

`.tmpl` 后缀让这些文件不参与本模块的编译。文件里带占位符，生成工程之前不是合法的 Go。[embed.go](embed.go) 把它们嵌进生成器，`TestDemoEmbedCoversEveryFile` 保证磁盘上每个 `.tmpl` 都被嵌入。

| 占位符 | 替换成 |
| --- | --- |
| `{{MODULE}}` | 项目的 Go module 路径 |
| `{{PROJECT}}` | 工程名 |
| `{{GAME_SERVICE}}` | game 服务名，用在路径和 `app.ServiceName` 里 |
| `{{GAME_SERVICE_PKG}}` | game 服务的 Go 包名 |
| `{{ID:<kind>:<name>}}` | 覆盖模块业务文件时，换成该模块安装时分配到的号（记在 `roost.yaml` 的 `modules` 里）。`kind` 是 `entity`、`component`、`errcode`、`protocol`、`timer` 之一 |

## 目录

| 路径（生成后） | 内容 |
| --- | --- |
| `protocol/def/` | 玩家协议定义（`//roost:protocol` / `//roost:msg`） |
| `game/controllers/player.go`、`game/controllers/player_*.go` | 端点：协议 → Controller → 生成的 Sender，错误在这里换成 `(code, reason)`。`game/controllers` 是一个包，`Controller` 由生成器写在 `controller.go`。demo 玩家端点共用的依赖在 `player.go`（`moduleState` 懒建）。每条协议一个 `player_<协议>.go`，模块的端点在 `<模块>.go` |
| `game/handler/` | Nest handler（背包、经验、领奖、送礼开始等） |
| `game/entities/`、`db/def/` | Player / World / Scene / Monster 等实体与 DAO 定义。实体包只留接线：框架接口的实现（`movement.MapOwner` / `MoveOwner`、`cellworld.Actor` / `BasePlayer`）、事件监听、同步 packer，以及 World 的定时器组件（实体定时器宿主，`game/entities/world/timer_component.go`） |
| `game/components/<包>/`、`game/view/component_<包>.go` | demo 自己的组件：`mapview`（Player 的位置与行走）、`dungeonledger`（副本领奖账本）、`stats` 与 `activityphase`（World 的计数与关窗）、`monsterbody` 与 `monsteractor`（怪物）、`terrainsurface`、`terrainledger`、`terraincellledger`、`buildingsite`（可编辑地形与建筑）。写法和模块的组件包相同：类型号、`//roost:component` 与工厂登记在组件包里，实体字段写 `comp:"<包>.CompType<X>"`，访问器 `<X>()` 与 `game/view` 的实体接口由生成器写。别的包经 `view.<X>` / `<X>Holder` 用组件，handler 收 `view.I<X>Entity` 或 `view.<E>Entity`，要组件包自己的类型时经 `terrainsurface.Of` / `buildingsite.Of` 取回。这些组件上可以写 `//roost:listen` |
| `game/`（其余子目录） | 玩法与策略：`matchmaking`、`dungeon`、`rewards`、`battle`、`scene`、`skills`、`gift` 等。`actor` 是玩家与怪物共用的心跳驱动、动作词表、状态目录与移动接线 |
| `game/modules/purchase/`、`game/components/purchase/`、`game/controllers/purchase.go` | 付费发货来自 [purchase 模块](../modules/purchase/README.md)，Player 只存连续游标。本目录只留商品数据、模拟渠道与演示购买端点。模拟支付不扣钱，不能用于生产 |
| `game/modules/skillbook/`、`game/modules/skills/catalog.go`、`game/controllers/skillbook.go`、`protocol/def/skillbook_catalog.go` | 技能目录来自 [skillbook 模块](../modules/skillbook/README.md)，服务启动时编译，和客户端查询共用一份目录。本目录只提供 `game/modules/skills/fireball.json` 规则数据 |
| `game/modules/chat/`、`game/controllers/chat.go`、`protocol/def/chat_*.go`、`services/chat/collaborators.go` | 聊天。不在本目录里：生成时由 [chat 业务模块](../modules/chat/README.md)装进工程（`roost module add chat`），demo 与别的工程共用同一份实现 |
| `protocol/def/enter_game.go`、`game/controllers/enter.go`、`game/modules/login/enter*.go`、`game/components/enter/`、`game/event/enter.go`、`db/def/enter.go`、`game/entities/player/enter.go`、`game/handler/enter_init.go` | 进入游戏。协议、controller 域与“首次初始化做过没有”的标记来自 [enter 业务模块](../modules/enter/README.md)（`roost module add enter`）。本目录覆盖模块的三个文件：`protocol/def/enter_game.go`（demo 的请求与响应字段更多）；`game/controllers/enter.go`（两个登录端点保留 demo 的旧回包和宿主适配，`player_enter_game.go` 交给模块的 `EnterSessionWithPlacement` 编排，`player_enter_create.go` 交给模块的 `Create`，会话激活后的告知照模块原样）；`game/modules/login/enter_first.go`（demo 的新玩家初始化：落库位置写成世界场景的出生点） |
| `game/modules/leaderboard/`、`game/controllers/leaderboard.go`、`protocol/def/leaderboard_*.go` | 排行榜。读榜的两条协议（`LeaderboardTop` 带自己的名次、`LeaderboardMe`）与提交入口 `SubmitSeason` 来自 [leaderboard 业务模块](../modules/leaderboard/README.md)（`roost module add leaderboard`）。demo 的榜（副本通关次数、全服、按赛季、一屏十行）写在 game 服务配置的 `leaderboard:` 段，这是模块声明的配置。本目录只带两个覆盖模块业务文件的文件：`game/modules/leaderboard/leaderboard_board.go`（说明一分是什么），以及按开发配置钉住这些数的 `leaderboard_board_test.go`。通关计数（`PlayerDao.DungeonClears`）与领奖账本属于副本玩法，仍在 `game/dungeon`、`game/handler/claim_dungeon.go` |
| `game/components/bag/`、`game/view/component_bag.go`、`db/def/bag.go`、`internal/errors/bag.go`、`game/handler/bag_*.go`、`game/controllers/bag.go`、`protocol/def/bag_discard.go`、`configs/schema/item.go`、`configs/table/item.csv` | 背包。组件（`Add` / `Remove` / `Count` / `Has`）、状态 `PlayerDao.Bag`、道具表、错误码、丢弃协议 `BagDiscard` 与服务端发放 handler `BagGrant` 来自 [bag 业务模块](../modules/bag/README.md)（`roost module add bag`）。本目录只覆盖模块的两个文件：`configs/schema/item.go` 与 `configs/table/item.csv`（demo 的道具表多 `attack` / `hp` 两列，行是 demo 的五种道具）。背包规则文件 `game/components/bag/items.go` 用模块的缺省实现，读这张表。demo 自己写的是建在背包组件上的事务：`game/handler/add_item.go`、赠礼、公会。邮件附件进背包是 mailbox 与 bag 两个模块的联动，见邮件那一行 |
| `db/def/profile.go`、`game/components/profile/`、`game/event/profile.go`、`game/handler/profile_*.go`、`game/controllers/profile.go`、`protocol/def/profile_rename.go`、`internal/errors/profile.go` | 档案（名字、等级、经验）。组件、状态（`PlayerDao.Profile` 别人可见，`PlayerDao.ProfilePrivate` 只给本人）、改名协议 `ProfileRename`、`CheckAddExp`、名片 handler `ProfileCard` 来自 [profile 业务模块](../modules/profile/README.md)（`roost module add profile`）。本目录只覆盖模块的一个业务文件：`game/components/mailbox/mailbox_profile_rules.go`，升级时冻结奖励。effect 与消费者由 mailbox/profile 联动负责，属性成长由 attribute 监听实体事件 `event.ProfileLevelUp` 完成。联盟副本由 alliance 模块的独立组件负责。副本领奖账本（demo 自己的 Player 组件 `game/components/dungeonledger`）与两个实体的 `AddExp` 是 demo 自己的 |
| `game/modules/mailbox/`、`game/components/mailbox/`、`game/controllers/mailbox.go`、`db/def/mailbox.go`、`game/handler/mailbox_claim_reward.go`、`protocol/def/mailbox_*.go`、`internal/errors/mailbox.go`（以及 wallet 的 `game/components/wallet/`、`db/def/wallet.go`、`game/controllers/wallet.go`、`protocol/def/wallet_spend.go` 等） | 邮件。不在本目录里：列表与领取两条协议（`MailboxList` / `MailboxClaim`）、领取账本 `PlayerDao.MailboxLedger`、附件的编码与种类、发件入口 `gamemailbox.SendTo` 来自 [mailbox 业务模块](../modules/mailbox/README.md)（`roost module add mailbox`），连同它依赖的 [wallet 模块](../modules/wallet/README.md)（金币与 `WalletSpend`）。道具附件进背包、进入游戏时拉全服邮件，是它与 bag、enter 的联动文件。升级发件也由 mailbox/profile 联动负责，demo 只覆盖“发什么”（`mailbox_profile_rules.go` 调 `game/rewards`）。活动和送礼仍是 demo 玩法 |
| `saga/gift_item/` | 送礼 saga 定义 |
| `internal/service/<服务>/` | 业务服务进程：game 的消费者、matchmaker、scene、battle、GM |
| `services/<托管服务>/` | 托管框架服务的手写代码：account / chat / session / platform 的 collaborators、登录与充值渠道 |
| `game/managers/managers.go` | game 服务的 manager 登记点（demo 没有 manager，空列表） |
| `game/entities/<实体>/lifecycle_gen.go`、`game/entities/world/singleton.go`、`game/entities/scene/singleton.go` | 实体的建 / 读 / 删入口（生成，core 的 `wiring/entitylifecycle`）；World 与场景单例 |
| `internal/rpc/alliance/`、`internal/service/alliance/`、`game/modules/alliancerule/`、`game/entities/alliance*/` | 由 [alliance 模块](../modules/alliance/README.md) 提供的联盟服务。独立的 alliance 进程独占 Alliance / AllianceMember（Remote 托管，`service=alliance`）。对已有实体的写走路由 RPC，发往实体的 owner；Alliance 起服时预加载并登记路由。建盟走随机路由，请求回执与改动同事务。守卫是名单的缓存，跨实例收尾丢了由下一个请求自愈。联盟不产生任何 effect：成员通知由服务层写成功后直接发；预约期限是持有守卫的进程里的到期回调；跨实例宣战是宣战方事务里的持久“等确认”标记，再直接调用对方的 `AcknowledgeWar`。守卫 `snapshots=none`，不发 Remote 快照。运维命令：`alliance.info` / `alliance.guard` / `alliance.transfer` / `alliance.stop_founding` |
| `game/modules/alliance/`、`game/controllers/alliance.go`、`saga/alliance_*/`、`internal/service/<game>/alliance.go` | alliance 模块的 game 侧。demo 只覆盖货币规则并适配 PlayerOwners。game 只读联盟的 Mirror（`game/entities/alliance/mirror.go`），玩家所在公会是自己的副本 `PlayerDao.Alliance.ID`。入会 / 退会各一次 RPC；建盟扣费 / 捐献 / 领奖各一个 saga（Player 原生步骤 + 调 RPC 的 Mongo 步骤）。game 收到成员变化通知后推给在线玩家。详见[功能逐项说明](WALKTHROUGH.md)的“跨服务：公会”一节 |
| `game/terrainmap/`、`game/entities/terrain_chunk/`、`game/entities/building/`、`configs/schema/building*.go`、`internal/service/<game>/terrain.go`、`terrain_sync.go`、`building_sync.go`、`building_config.go`、`game/controllers/player_terrain_edit.go`、`cmd/terrainpack` | 可编辑地形，缺省关闭。包括地形包、被改过的块的实体、启动装入、玩家笔刷编辑与地形同步、高度场上的行走与寻路、水位区域与建筑。见[可编辑地形](#可编辑地形)、[玩家编辑地形](#玩家编辑地形)、[地形同步](#地形同步)、[移动与寻路](#移动与寻路)、[水位](#水位)、[建筑](#建筑) |
| `internal/access/player/tcp/`、`game/modules/login/`、`services/account/`、`cmd/accountctl/main.go` | 登录鉴权。不在本目录里：握手的认证器、account 的协作者（开发登录、玩家号计数器）与 `accountctl` 来自 [login 业务模块](../modules/login/README.md)。本目录只带三样：覆盖用的渠道入口 `services/account/login_channels.go`（demo 渠道，凭据 `demo:<open_id>`）、多登记四个命令的 `cmd/accountctl/operator.go`，以及两份对照测试 |
| `services/account/portal/`、`game/modules/servertime/`、`game/controllers/servertime.go`、`protocol/def/servertime_*.go` | 登录入口（HTTP 的登录 / 清单 / 进服票据，挂在 account 进程上）与服务器时间，来自 [portal](../modules/portal/README.md) 与 [servertime](../modules/servertime/README.md) 业务模块。本目录只带一条在工程自带开发配置上走三步登录的场景 `services/account/portal/dev_walkthrough_test.go` |
| `configs/` | 配置表 schema、CSV、生成数据与各服务配置 |
| `cmd/loadtest`、`loadtest/` | 机器人压测与场景脚本（缺省 `-login bus`，`-login portal` 经登录入口）；`cmd/accountctl` 是操作员工具 |
| `db/migrations/`、`cmd/schemamigrate` | Player schema 1 → 2 的离线迁移示例（plan / apply / verify / rollback），见 [schema 变更操作手册](../docs/operations/schema-migration.md) |
| `cmd/sidmove` | 把一个 game sid 搬到另一台机器时的检查工具（WAL 已排空、单实例锁、玩家文档未变），见[玩家迁移参考流程](../docs/operations/player-migration.md) |
| `cmd/sidmerge` | 把一个服并入另一个服（别名合服）的离线数据工具：合服清单、前置检查、按 sid 分库的迁移与回退。account 记录用 `cmd/accountctl merge-server`。见[玩家迁移参考流程](../docs/operations/player-migration.md)的第 6 节“合服” |
| `deploy/dev/` | 本机 compose、`run.sh` 与可选的 Prometheus + Grafana |

## 和业务模块的分工

属性与装备由 [attribute](../modules/attribute/README.md)、[equipment](../modules/equipment/README.md) 模块安装。demo 保留规则表、升级奖励事件和跨模块验收。穿卸统一使用模块协议，Robot 也走模块协议。

通用运维命令由 [gm 业务模块](../modules/gm/README.md)和各功能的联动文件提供。`internal/service/game/gm.go` 只保留 demo 专属的命令，以及“加经验同时计入 World”的双实体执行回调。

普通巡逻的选点与起步规则，demo 和 `monster` 模块用的是同一份模板：模块的 `game/modules/monster/patrol/route.go`。两边都在启动成功后才推进巡逻游标，被拒绝时重试原来的点。其余部分各走各的：

- demo 仍用 500ms 策略拍、地形过滤和动作组冻结。
- 独立的 monster 模块按生命代次检查，在实体事务里追击或巡逻，DAO 游标随事务回滚。

共用这份规则不会给 demo 再装一套怪物管理器。

## 本地实跑

### 用 Docker 跑

```bash
make dev-up      # deploy/dev/docker-compose.yaml：Mongo 副本集 rs0、NATS JetStream、Redis
make dev-run     # deploy/dev/run.sh start：编译 bin/app，先起九个托管服务（account → activity → chat → global → mail → match → platform → rank → session），
                 # 再起 alliance（联盟服务，game 的公会走它），最后起 game，共十一个进程，等每个 /readyz，
                 # 再用 cmd/accountctl 把 sid 1000 注册进 account（否则 CreateRole 拒绝）；日志与 pid 在 .dev/
make dev-smoke   # 两个机器人走完整条链（登录 → 聊天 → 加道具 → 升级 → 匹配 → 世界计数 → 建盟 / 捐献 / 领奖 saga），
                 # 再跑 alliance_offline_join（离线时被运维入会、再登录看到公会；要能连 game 的 ops 9100），以及 turn 双人四回合与重连重试
sh deploy/dev/second-alliance.sh start   # 可选：第二个 alliance 实例（sid 1001），建盟分到两个实例；缩容步骤见脚本头
make loadtest LOADTEST_COUNT=20   # 更多机器人；偶数，duel 两人一组
make dev-stop
```

`make dev-status` 看哪些进程在跑。

每个服务的 `configs/service/config.<服务>.yaml` 有自己的 ops 端口，十一个进程可以同机共存：

| 服务 | ops 端口 |
| --- | --- |
| game | 9100 |
| account | 9101 |
| activity | 9102 |
| chat | 9103 |
| global | 9104 |
| mail | 9105 |
| match | 9106 |
| platform | 9107 |
| rank | 9108 |
| session | 9109 |
| alliance | 9110 |

托管服务按名字顺序从 9101 起排。第二个 game 进程（sid 1001）用生成的 `deploy/dev/second-game.sh`，见 [MMORPG 手册](../docs/genres/mmorpg.md)的“跑双 sid 跨服赠礼”一节。

### 没有 Docker 时用隔离环境

以下情况不能用 `make dev-up`：

- 本机没有 Docker。
- 本机 27017 / 4222 / 6379 已被别的东西占着。一个不带 `--replSet` 的 mongod、一个没开 JetStream 的 nats-server 都不行。

这时用仓库的隔离环境：`wiring/scripts/integration/dataengine-env.sh up`。它默认起 Mongo 副本集 `roost-it`（27117–27119）、NATS JetStream（14222–14224）和 Redis（16379）。端口偏移与根目录见[该目录的 README](../wiring/scripts/integration/README.md)。

然后把十一份配置改指向它，再启动：

```bash
for f in configs/service/config.*.yaml; do sed -i '' \
  -e 's#mongodb://127.0.0.1:27017/?replicaSet=rs0#mongodb://127.0.0.1:27117,127.0.0.1:27118,127.0.0.1:27119/?replicaSet=roost-it#' \
  -e 's#nats://127.0.0.1:4222#nats://127.0.0.1:14222#' -e 's#^  addr: 127.0.0.1:6379#  addr: 127.0.0.1:16379#' \
  -e 's#max_bytes: 8589934592#max_bytes: 67108864#' "$f"; done
make dev-run
go run ./cmd/loadtest -count 6 -account-nats nats://127.0.0.1:14222
```

`sed -i ''` 是 macOS 的写法，Linux 上写 `sed -i`。

`dataengine.effects.max_bytes` 要调小，是因为隔离集群只预留了 1GB 存储，默认的 8GB 会报 `insufficient storage`。

总线前缀、effects / saga 的主题与流、Mongo 库名前缀，在生成配置里都按工程名派生。以工程 planet 为例：

| 配置 | 值 |
| --- | --- |
| `nats.prefix` | `planet` |
| `dataengine.effects.stream` | `PLANET_EFFECTS` |
| `mongo.database_prefix` | `planet` |

库名本身写 `game` / `saga` / `remote_entity`，加上前缀后在 Mongo 里是 `planet_game`、`planet_saga`、`planet_remote_entity`。`cmd/loadtest` 的 `-nats-prefix` 缺省也是工程名。所以名字不同的工程可以共用这套环境，不会撞库撞流，不用再改前缀。

上面的 sed 不改 etcd。`configs/service/config.game.yaml` 的 `etcd.endpoints` 缺省指向本机 `127.0.0.1:2379`。game 用它做服务注册（`etcd.service_prefix`，键带工程名前缀 `/<工程名>/services/...`，租约 10 秒），和别的工程不冲突。本机没有 etcd，或者要用隔离环境之外的 etcd 时，改这一项。

### 客户端走登录入口

`make dev-run` 之后，account 进程在 `127.0.0.1:8081` 上提供 `POST /portal/login`、`/portal/servers`、`/portal/enter`。三步拿到 `enter:<进服票据>` 与 game 的地址。

开发配置已经带好需要的项：`config.account.yaml` 末尾的 `login.dev_token` 与 `portal.servers`。生产示例不带。curl 的写法，以及握手之后的 `EnterStatus` / `EnterCreate` / `EnterGame`，见[功能逐项说明](WALKTHROUGH.md)的“登录”一节。

机器人缺省不走入口，用的是总线登录和会话令牌握手。加 `-login portal` 才走入口。

### 确认跑通

- `player` 集合在 DAO 逻辑库 `db=main` 映射到的库里，不在名为 `main` 的库里。映射由 `dataengine.databases` 决定：生成配置把 main 映射到 `game`，再加库名前缀。工程 planet 即 `planet_game.player`，DAO 按 sid 分库时是 `planet_game_<sid>.player`。
- 文档 `_id` 是完整 EntityID。按玩家 ID 查时，用 `roost id entity --unique <玩家ID> --entity Player` 换算。
- 重启 game 再跑一轮，items 与 level 在原值上累加。
- mail 的 Redis 里，每个升级的玩家有一封 `box:<id>`，`send:<EffectID>` 是幂等键。
- `db.world` 的 `players_entered` / `matches_formed` 随每轮增长。
- 怪物不落库。工程库里没有怪的集合（`MonsterDao` 是 `//roost:dao nocoll`），要看怪用 GM 命令 `gm.scene.population`。
- chat 的 Redis 里，world 频道的流每次登录多一条系统公告，每个机器人多一句 hello。
- 机器人进程以非零码退出时打印 JSON 报告，最后一行点名违反的阈值。压测参数与阈值见[功能逐项说明](WALKTHROUGH.md)的“机器人压测 = 回归测试”一节。

### 可选：Prometheus 和 Grafana

`deploy/dev/observability/` 是一套 Prometheus + Grafana。它抓 game 与托管服务的 ops 端口，以及压测的 `-metrics-addr`。仪表盘 "Roost game-demo" 按链路分组，指标与链路步骤的对应写在同目录的 `README.md`。

这套观测和 `deploy/dev/docker-compose.yaml` 分开放，因为后者会被重生成。

### 常见问题

#### 共享 NATS 上 RPC 大面积报 `bus: unsupported rpc response version 0`

给每次实跑一个独立的 `nats.prefix`，所有进程用同一个值。换前缀即可，不用删流。

原因：共享的 JetStream 集群里可能残留着别的测试建的流。如果它的 subject 过滤覆盖 `roost.rpc.>`，JetStream 会用 PubAck 回应每一个 RPC 请求，抢在真正的服务端前面。结果是读调用大面积失败，写调用偶尔成功。Wiring 集成测试留下的 `ROOST_IT_RPC_REQ_*` 流就是一例。

#### 重新生成同名工程后，game 就绪几秒就 fail-stop：`dataengine outbox: hard backlog limit exceeded`

库名与流名按工程名派生，同名的新工程会接着用上一次的库（planet 工程是 `planet_game` 等 `planet_` 开头的库）。上一次留下的 effect outbox 行没有消费者来 ack，超过 30 分钟就触发 Data Engine 的硬积压熔断。这是熔断该有的行为。

处理：删掉 `planet_` 开头的库，或者换一个工程名。

```bash
mongosh --eval 'db.adminCommand({listDatabases:1,nameOnly:true}).databases.filter(d=>d.name.startsWith("planet_")).forEach(d=>db.getSiblingDB(d.name).dropDatabase())'
```

#### 同名工程重跑后日志里有 `saga: consumer processing failed … kind=completion … err="saga: not found"`

同名工程共用 `saga.stream` 与 effects 流。上一次的完成消息对应的 saga 记录已随库删除，协调器答 not found，重投几次后丢弃，不影响这一次运行。

想要干净，在删库之外再删这两条流：`nats stream rm PLANET_SAGA`、`nats stream rm PLANET_EFFECTS`。

较早生成的工程，配置里可能还是所有工程共用的 `roost` / `game` / `ROOST_*`。照 [CHANGELOG](../CHANGELOG.md) 里的升级说明改成按工程名的值。

#### 两次压测间隔不到 60s 时，某个机器人报 `poll_match: ticket still waiting`

上一轮失败的机器人的 duel 票还在队列里（TicketTTL 60s），被这一轮配走，剩下奇数个机器人。等 sweep 清掉过期票再跑，或者在偶数个之外再加一个。

#### `connect: auth send: robot session: closed`

`-count` 超过了 `player_access.tcp.max_connections_per_ip`（默认 128）。机器人全从一个 IP 来，超出的连接在握手前被关掉，计入 `player_tcp_connection_rejected_total{reason}`（`reason="per_ip"`）。要压更多机器人就调高这个配置，例如：

```bash
sed -i '' 's#max_connections_per_ip: 128#max_connections_per_ip: 512#' configs/service/config.game.yaml
```

#### `scene_alive: … the server stopped replicating to it`，或机器人中途报连接被关

这个机器人的复制会话被服务端关了。game 日志里的 `scene: replication session was closed by the manager` 带有原因（`reason`）。

编码失败（`reason=too_large` / `encode_failed`）时，服务端还会断开这个玩家，机器人看到的是连接被关。这时有限频 Warn `selfsync: a player's sync session was lost …`，并计入 `player.sync.session_lost_disconnect.total{reason}`。

持有的对象超过 Manager 的 `MaxObjects` 不会关会话，而是超额降级：多出来的对象暂缓，视野从最远处收紧。game 日志是限频 Warn `entitysync: a session is over its object limit …`，计入 `entitysync_over_limit_deferred_total{namespace,reason}`。主视野名额是场景配置 `gamescene.View.MaxVisible`：不开地形 64，开地形的普通场景 128。会话上限随之是 100 / 164，见 `internal/service/game/scene.go` 的 `sceneSessionObjects`。

#### `CreateRole` 拒绝

account 还不知道这台服。准备环境时跑一次：

```bash
go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server -sid 1000
```

区服记录写在 etcd 里，`-config` 让它读 account 进程同一份配置里的 etcd、Redis（含 Cluster）和 `account.key_prefix`。`make dev-run` 已经代为执行这一步。

## 普通地图

### 主视野索引与在图人数

| 配置键 | 默认 | 含义 |
| --- | --- | --- |
| `scene.aoi_index` | `block` | 本地图**角色主视野**的空间索引：`block`、`crosslist`（十字链表）、`kdtree`（KD 树） |
| `scene.player_capacity` | `0`（不限） | 普通图的**在图玩家**容量 |

`scene.aoi_index` 在开图时固定，不会依据在线人数自动迁移。分区模式下这个键选的是 Base 的镜像主视野，不改变 Cell 的归属或授权。地形块的独立 Interest 仍用 Block。用完整模块的多地图工程可以按每张图设置 `scene.Config.AOIIndex`。

`scene.player_capacity` 的名额和位置由 Player + Scene 在同一笔事务里登记。满员时答 `scene_full`，不 Join，不发进入通知，已有角色不用重建。最后一条连接断开只清理会话与视野，名额保留；重连复用原名额，主动离场或卸载才释放。怪、建筑、CellWorld 都不占这张账本。`MaxPlayersPerView` 是视野预算，和人数容量无关。

### 停机

正常停机时，普通图不再接受新落位和迟到的 Join。在线和断线驻留的玩家都经离场事务保存最后位置。只有账本清空才能确认关图，失败或超时都不算成功。遇到 fail-stop 时，不会越过 Nest 围栏写档。同步桥和地形资源仍由服务按原顺序收尾。

重启时从配置建图。普通图不提供在线关图或重开，也不删除地形或建筑存档。

真实进程回归脚本是 [`test-demo-ordinary-drain.sh`](../scripts/test-demo-ordinary-drain.sh)：先确认移动后 Mongo 里仍是旧点，再停服核对新点，然后重启并登录。

### 换服后首次进入

换服后首次进入目标**普通图**时，用该地图实例的出生点，不用来源服保存的坐标。出生点不可站立时，由 `PathFind.Place` 选附近的可走点。目标位置和 `PlacedID` 同笔提交，到账前重连也不会重置位置。满员时不消费换服意图。CellWorld 仍按原有路由和快照恢复。

### 普通图用的模块

普通地图安装的是 `scenespace`，不是完整的 `scene`。模块的 `game/modules/scene.Space` 用 demo 唯一的同步管理器登记玩家、怪与建筑，接收提交后的移动，维护同一份主视野。

同步桥仍负责会话和连接代际。Join 后会话先暂缓，客户端 Ready 之后才放出首帧。

场景实体和 `scene` 模块复用同一份 `game/entities/scene/life.go`：验证时间域，启动宿主资源，失败时回收，销毁只释放一次。

仍归 demo 自己管的有：世界实例、原时间字段与快照 / 增量编码、开关图、地形、刷怪和 Cell 的 Region。CellWorld 不创建普通地图的 Space。

## 同步视图：谁看见哪些字段

同步数据给谁看，是业务层的事，在业务层声明一次：

- 每个同步实体的 packer（`game/entities/<kind>/sync_packer.go`）按 DAO 字段名列出视图（`dataengine.NewSyncViewSet`）。
- 场景（`internal/service/game/scene.go`）只决定谁拿哪个视图：本人经 self 拿缺省视图（全部字段），主视野里的别人拿 `near`，队伍关系视野拿 `team`，场景主体拿缺省视图，分区场景的本人绑定拿 `self`。
- 场景把三类实体的视图集交给 Interest 的 `ViewSets`。构造时会核对每类实体都声明了每个用到的视图，缺了拒绝启动。
- 优先级交给 Manager（`entity.MergeSyncViewPriorities`）。

框架不认识这些字段，也没有为 demo 加特例。

### Player

✓ 表示视图里有这个字段。

| 字段 | default（本人） | near（主视野里的别人） | team（队友，不论距离） | self（分区场景的本人） | 说明 |
| --- | :-: | :-: | :-: | :-: | --- |
| `profile`（名字、等级）、`equipment`、`alliance` | ✓ | ✓ | ✓ | ✓ | 头顶名字、等级、外观、公会名牌。`profile` 是 profile 模块的 `PlayerDao.Profile` |
| `pos_x`、`pos_y`、`facing` | ✓ | ✓ | ✓ | | 分区场景的位置随 CellPlayer 的 mirror 走 |
| `scene_id` | ✓ | ✓ | ✓ | | 只在全量里（2～5 字节）；多场景共用一个 Manager 的玩法（MMORPG 场景示例）靠它 |
| `cell_hp`、`cell_max_hp` | ✓ | ✓ | ✓ | | 血条 |
| `profile_private`（经验）、`bag`、`wallet` | ✓ | | | ✓ | 私有。`profile_private` 是 profile 模块的 `PlayerDao.ProfilePrivate`；`bag` 是 bag 模块的嵌套状态（道具号 → 数量），整个结构体是一个同步字段；`wallet` 是 wallet 模块的金币余额（随 mailbox 模块装进来）。两本账本 `MailboxLedger`、`WalletLedger` 只落库，任何视图里都没有 |
| `attribute_base`、`attribute_final`、`cell_attack`、`cell_power` | ✓ | | | | 私有（属性、战斗面板） |

`team` 与 `near` 的字段相同，身份不同。队友面板要多给字段（例如 `attribute_final`）时，只改 `team` 一行。`team` 的 Priority 是 -1，`near` 是 0，数值越小越优先。队友站在身边时，订阅的仍是 `team`，不是两者的并集，因此队友走近走远不换视图，也不重发全量。

`far`（LOD 1：名字、等级、位置、场景）是距离分档的示例。场景没配分档，不用它。

白名单的粒度是 DAO 的顶层字段。档案是 profile 模块的嵌套结构体，所以模块把它分成两个顶层字段：`Profile`（名字、等级）列进别人的视图，`ProfilePrivate`（等级内经验）只在本人的视图里，别人看不到经验。代价是名字和等级一起走：改名的增量里带着等级，升级的增量里带着名字。客户端按子结构读，Go 机器人用 `game/clientsync` 的 `PlayerName` / `PlayerLevel` / `PlayerExp`。只涨经验、没升级的发放不动 `Profile`，别的玩家不会为它收到增量。

### Monster、Building 和其他实体

| 实体 | 视图 |
| --- | --- |
| **Monster** | default 全部字段；`near` / `team` = `template`、`pos_x`、`pos_y`、`facing`、`hp`、`rooted`（没有 `scene_id`）；`far` = `template`、`pos_x`、`pos_y` |
| **Building** | 同步字段（`state`、`owner`、`config_id`、`params`、`facing`、`gx`、`gy`、`foundation`）对谁都公开，default / `near` / `team` 相同 |
| **Scene**（时间域） | 只有一个视图 |
| **TerrainChunk** | 只有一个视图 |

怪与建筑不会是队员。它们也声明 `team`，是因为 Interest 要求每类实体都声明每个用到的视图。

### 客户端注册解码器

客户端按（命名空间, 视图键, 编码, schema）注册解码器，C# 用 `EntityViews.RegisterDao`，C++ 用 `register_dao`。`player`、`monster`、`building` 要各注册 `near` 与 `team`，用同一个 DAO 同步 PB 解码器。本人仍是 `default`。

### 流量与回归测试

帧 payload 的大小可以用 `TestMainViewMeasureSyncBytes`、`TestMainViewMeasureMovingCrowdBytes` 自己测：

| 场景 | 大小 |
| --- | --- |
| 一名玩家进入别人视野 | 86 字节 |
| 三只怪进入视野 | 235 字节 |
| 64 / 128 个玩家进入视野，合计 | 约 5.0 / 9.8 KB |
| 走一步的增量 | 30 字节 |

`TestEachObserverGetsOnlyItsViewOfAPlayer` 检查本人、附近的人、远处的队友、身边的队友各自收到的字段与视图键，以及改等级经验之后只有本人收到 exp。

## 分区场景（CellWorld）

默认不分区。配置里没有 `cellworld` 段时，game 跑普通场景，前面讲的一切照旧。

写上 `cellworld.enabled: true`，本进程的场景就成为**分区场景**（`gameplay/cellworld`，Cell + Ghost）的一员：

- sid 列在 `owners` 里的进程托管对应的格，这个格叫 **Cell**。
- 每个进程都是自己玩家的 **Base**。Player 不迁移。玩家站在哪个格，那个格的进程上就有他的 CellPlayer。

嵌入 TCP 和独立 Gate 都把场景帧投给**当前已进场的那条连接**。同一玩家另一条健康连接进场后，旧连接仍可办其他业务，不再获得新准入的场景帧；切换前已入队的帧可能稍后从旧连接读到。新连接 `scene_ready` 后从新 epoch 的首个全量帧开始。重用账号 `SessionID` 不继承场景视图，也不改变接入层本身的登录替换规则。普通场景、无物理连接的内部宿主和账号级自身同步保持原策略。

分工如下：

- 通用装配、CellPlayer 实体、分区状态的映射，以及 Player 上的恢复快照和死亡回执，来自 [cellworld 模块](../modules/cellworld/README.md)。demo 先单独装这个模块，装法见模块 README。
- demo 自己写的是 Player 的 Base 字段与面板、走格的怪物、mirror 编码、攻击结论推送、奖励规则和分区地形。

权威、迁移与恢复的规则见 [CellWorld 契约](../gameplay/cellworld/README.md)，测过的规模见 [容量与验收](../docs/performance/cellworld.md)。

### 打开分区

每个 game 进程读同一份配置，加到 `configs/service/config.game*.yaml`。分区场景的键都在顶层的 `cellworld` 段，`scene` 段只放普通场景和地形的键。`scene.partition` 是封闭的保留段：下面写了任何键，进程启动和 `--check-config` 都会失败，报错是 `scene.partition.<键> is not a known key; scene.partition takes no keys (moved: write the partitioned scene's keys under the top-level cellworld section)`，把这些键挪到 `cellworld` 下。键的声明和校验在 `game/settings/partition.go`，校验在进程启动时做。

```yaml
cellworld:
  enabled: true
  world: planet          # Cell / Base 消息的 NATS 主题命名空间（core pub/sub）
  cell_size: 3000        # 2 × 1 个 3000 的格：世界 6000 × 3000
  cols: 2
  rows: 1
  owners: ["1001", "1002"]   # 行优先：格 (0,0) 归 sid 1001，(1,0) 归 sid 1002
  ghost_band: 500        # G：边界带
  hysteresis: 50         # H：越出本格多远才交接
  view_radius: 400       # R：witness 半径；R + H ≤ G，R ≥ Base 的最大离开半径 300
  idle_period: 1s        # 附近没有玩家的怪的心跳档位（默认 1s；0 不降档）
  writeback_every: 5s    # HP / 位置 / Buff 与冷却回写 Player 的发送周期，不是硬 RPO
  reconnect_grace: 30s   # 嵌入式玩家 TCP 断开后保留格内化身的宽限；0s 表示立即离场
  attack_damage: 10      # 缺少业务面板时的后备值；Player 用 attribute 的最终攻击力
  spawn_x: 2900          # 没有快照的玩家从这里进入
  spawn_y: 1500
  spawns:                # 持久出生目录：稳定 Key / ID / 代次；跨格不补刷
    near_border: {x: 2960, y: 1500, count: 3, spread: 15}
    walker: {x: 1500, y: 1700, count: 1, vx: 150}
  team:                  # 队伍面板的节奏（示例值，都可省略）
    snapshot_every: 1s   # 每名队员的 Base 多久把他的位置 / HP 发给其他队员的 Base；3 个周期没更新的队友从面板移除
    resync_every: 10s    # Base 多久从 Team 重读一次成员表，兜住丢失的变化通知；要长于 snapshot_every
```

所有 Cell 都需要 App singleton 和持久的 Redis 权威。

### 在分区场景里移动和攻击

| 场景 | 可用的请求 | 会被拒绝的请求 |
| --- | --- | --- |
| 分区场景 | `MoveIntent(vx, vy)` 按速度移动，`(0,0)` 停下；`AttackTarget(target)` 攻击 | `Move`、`MoveTarget` 和 `gm.scene.root` 返回 `scene_partitioned` |
| 普通场景 | `Move`、`MoveTarget` | `MoveIntent`、`AttackTarget` 和 `gm.cellworld.stats` 返回 `scene_not_partitioned` |

分区相关的错误码定义在 `internal/errors/scene_partition.go`：

| 错误码 | 什么时候返回 |
| --- | --- |
| `scene_partitioned` | 分区场景不支持这个请求：`Move`、`MoveTarget`，以及要用怪物 AI、走路或 Buff 的 GM 命令 |
| `scene_not_partitioned` | 普通场景收到 `MoveIntent`、`AttackTarget` 或 `gm.cellworld.stats` |
| `partition_not_entered` | 玩家还没进入分区场景，或者还不知道他在哪个格 |
| `partition_stale_session` | 发请求的连接已经被新连接接替 |
| `attack_request_invalid` | `AttackTarget` 的 `RequestID` 是负数 |
| `attack_request_expired` | `RequestID` 已经过期，原来那次攻击的结果未知。只有最近 64 个编号能重放 |
| `attack_request_conflict` | 同一个 `RequestID` 已经用在参数不同的攻击上 |

客户端看到的其他玩家和自己在 `player` 命名空间里，带位置和 `cell_hp`。怪在 `monster` 命名空间里。

运维用 `gm.cellworld.stats` 查看本进程的格、计数和区域表。

### 断线与重连

嵌入式 TCP 的分区会话按下面的规则归属：

- `EnterGame` 成功后，这条连接才获得这名玩家的分区输入权。客户端不用自报连接号。
- 只有当前连接能发移动、攻击、`SceneReady` 和主视野请求。已被接替的连接收到 `partition_stale_session`。
- 当前连接断开时，Base 提交一个零速度意图。实际在哪里停下以 Cell 为准。
- 在 `cellworld.reconnect_grace` 内重连，沿用同一个化身和 Entry。发 `SceneReady` 后会重新收到当前视野的全量。
- 宽限到期仍然离线，玩家才彻底离场。显式离场不等宽限。

`reconnect_grace` 只作用于嵌入式玩家 TCP。独立 Gate 部署仍走原来的转发会话路径。普通场景的驻留名额规则不受它影响。

### 组队与队伍面板

组队协议来自 [team 模块](../modules/team/README.md)，普通场景同样可用。客户端先发 `TeamCreate` 建队，再用 `TeamInvite` / `TeamAccept` 邀请和入队，另有 `TeamLeave`、`TeamDisband`、`TeamInfo`、`TeamInvites`。成员信息在 `TeamResponse.Info` 里。队长离队时，队长交给玩家号最小的成员；`TeamDisband` 只有队长能发。人数上限和邀请期限是 team 模块里的常量，不在 `cellworld.team` 下配置。

成员表放在 Remote 托管的 `Team` 实体上。它是 `service=game` 的共享实体，因为队员可能连在不同的 game 进程上。所以 game 装着 `remote_entity`。每个组队端点都是一笔 [Team, Player] 事务。

邀请经 team 依赖的 facebook 模块投递。被邀请人连在哪个 game 上都会收到 `TeamInvited`，离线的登录后用 `TeamInvites` 查。

分区场景额外有**队伍面板**，队友的位置和 HP 从这里来：

- 每名队员的 Base 每隔 `snapshot_every` 把他的 CellPlayer 状态发给其他队员的 Base。
- 客户端在同一条同步流里收到队友的 CellPlayer（`player` 命名空间，位置与 `cell_hp`），不论距离多远。
- 在视野里的队友就是同一个对象，不会重复推送。
- 队伍变化时，team 组件在同一笔 Player 事务里发布 `event.TeamChanged`。demo 的 Player 在 `game/entities/player/cell_team.go` 的 `OnTeamChanged` 里更新投影，由 cellworld 的提交后通知发出去。Base 每隔 `resync_every` 从 Team 重读一次成员表兜底。
- Player 的持久队伍引用是 `PlayerDao.Team.TeamID`。

普通场景里原有的 duel / ranked 匹配不变。

### 养成、击杀与奖励

- 养成变化后，Player 监听实体事件 `event.AttributeChanged`（`game/entities/player/cell_base.go` 的 `OnAttributeChanged`），在同一笔 Player 事务里更新 Cell 面板。
- NPC 致死结算和一次性 1 金币奖励共用 strict 回执。死亡确认后，NPC 按出生槽重生。
- Player 的入场计数和 Recovery 持久保存。

### 跑分区演练

双客户端断线重连演练，在框架根目录执行：

```sh
python3 scripts/test-seamless-reconnect.py --out <新目录> --grace-seconds 30
```

`--grace-seconds 30` 时脚本不写宽限配置，用生成的完整 demo 和私有依赖检验默认值。观察端从真实的 TCP 帧记录同一个化身的创建和移除，脚本还会核对 Cell 速度和授权记录。想跑得快一点，用 `--grace-seconds 8`。

多进程端到端演练覆盖两个 Cell、独立 Base、`kill -9` 后重建、跨 Base 队伍和普通场景。依赖用你自己的私有实例，输出目录必须是绝对路径：

```sh
ROOST_DATAENGINE_IT_MONGO_URI=… ROOST_DATAENGINE_IT_NATS_URL=… ROOST_DATAENGINE_IT_REDIS_ADDR=… \
ROOST_SEAMLESS_ETCD_PORT=58379 ROOST_SEAMLESS_OUT=/abs/dir scripts/test-seamless-demo.sh
```

Robot 用 `-scenario cellworld`。再加上 `ROOST_SEAMLESS_CAPACITY=1 ROOST_SEAMLESS_ROBOT_ONLY=1 ROOST_SEAMLESS_ROBOTS=1000`，就会跑 9000 NPC / 1000 玩家的容量配置。详细口径和依赖见 [容量与验收](../docs/performance/cellworld.md)。

## 可编辑地形

缺省没有地形。不配 `scene.terrain.pack` 时，game 的其余功能照旧。配上之后，game 进程启动时装入一张**可编辑地形**，框架部分见 [gameplay/terrain](../gameplay/terrain/README.md)。

原始地形来自一个只读的**地形包**。被改过的 64m 块各是一个持久的 `TerrainChunk` 实体（`db/def/terrain_chunk.go`），装入时覆盖原始块。从没改过的块不建实体，也不读库。

### 生成地形包

```bash
go run ./cmd/terrainpack -out configs/terrain/demo.pack                              # 16 × 16 块（1024m × 1024m）的平地，BaseRevision 2
go run ./cmd/terrainpack -out configs/terrain/hills.pack -shape generated -seed 1    # 起伏的程序化地形，BaseRevision 1
```

缺省是 1024m 见方的平地，16 × 16 块。包本身约 18KB，启动装入 256 块约 20～60ms，视图约 3MiB。

缺省包整张图高 401m，比水位 400m 高 1m，全是草。在 45° 行走规则下每一步都走得通。挖下去超过 1m 就是水，超过 1.5m 要游泳，填回去又是陆地。所以“挖坑成湖、填平成陆”在缺省包上直接能演示。

`-shape generated` 是起伏的程序化地形 `terrain.Generated`，测试、压测和客户端金样用它。在 45° 规则下，它向东一步只有约 45.5% 的边走得通，拿来当缺省地图基本走不动，所以要显式选择。

普通场景能放下的最大地图是 2048m 见方，见下面“场景大小与主视野”。

| 参数 | 缺省 | 作用 |
| --- | --- | --- |
| `-out` | `configs/terrain/demo.pack` | 输出路径。先写临时文件，落盘后再改名 |
| `-chunks-x` / `-chunks-y` | 16 | X / Y 方向的块数，每块 64m |
| `-shape` | `flat` | `flat` 是平地，`generated` 是由 `-seed` 生成的起伏地形 |
| `-ground` | 水位 + 1m（没有水时 0） | 平地的世界高度，单位厘米，10 厘米一档。只用于 `flat` |
| `-seed` | 1 | 起伏地形的种子。只用于 `generated` |
| `-height-base` | -10000 | 原始高度 0 对应的世界高度，单位厘米（−100m） |
| `-water-level` | 40000 | 全局水位，世界厘米。它独立于 `-height-base`，不随高度基准平移 |
| `-water-region` | 无 | 区域水位 `minX,minY,maxX,maxY,level`，可重复，见下面“水位” |
| `-base-revision` | 0，表示按形状取：平地 2，起伏地形 1 | 原始地形的版本号，写进包头和每个改过的块 |

按缺省的高度基准，世界高度 0 的普通地面对应原始高度 1000。通用 terrain 库仍支持其他基准。

一个 `BaseRevision` 只对应一份原始地形。原始地形变了，包括改高度基准，就要换 `-base-revision`，已有编辑按下面“换原始地形”处理。不能只改旧包的包头。缺省包从起伏地形换成平地时，版本号也从 1 换成了 2。

### 打开地形

```yaml
scene:
  terrain:
    pack: configs/terrain/demo.pack   # 相对进程工作目录；空 = 没有地形
```

每个进程装哪些块、写哪些块：

- 不分区时，整张图都归本进程。
- 分区场景（`cellworld.enabled`）里，本 sid 托管的格里的块归本进程写。本格外扩 `ghost_band` 范围内的块也装入，但只读：启动时按库里的记录装入，之后由写它的格推送，见下面“分区场景的 Ghost 副本”。
- 只做 Base 的 sid 不装块。

开地形的分区场景对配置有额外要求，都在加载配置时检查：

| 键 | 要求 | 原因 |
| --- | --- | --- |
| `cell_size` | 6400（一块）的整数倍 | 一块不能跨两个格。demo 缺省的 3000 不满足 |
| `view_radius` | ≥ 6720 | 主视野是游戏尺度，离开上限 6720，客户端看到的只来自 witness |
| `ghost_band` | ≥ `view_radius` + `hysteresis` | 分区场景的通用规则 R + H ≤ G，`view_radius` 放大后要跟着放大 |

开地形的分区场景的主视野和开地形的普通场景是同一份 `TerrainView`：32m、最近 128 个。下面是一组可用的数：四个 512m 的格，世界 102400 × 102400，正好是缺省地形包的 16 × 16 块。`spawn_x` / `spawns` 要落在新的世界里。

```yaml
cellworld:
  enabled: true
  cell_size: 51200
  cols: 2
  rows: 2
  owners: ["1001", "1002", "1003", "1004"]
  view_radius: 6800
  hysteresis: 200
  ghost_band: 7000
```

### 查询和改块

查询用能力 `<game>.terrain`（`*terrainmap.Map`）的 `Height` / `Material` / `IsWater` / `Probe`，世界坐标单位是厘米。它们不取锁，可以在 Nest handler 里调。块没装时答 `terrain.ErrNotLoaded`。块不在本进程范围，或它的记录装不进来，都算没装。

内部写入口是 `Map.Edit`：传一组采样点的高度与材质，一块一笔 strict 事务，handler 是 `TerrainEdit`。提交后改动才进视图。玩家的笔刷编辑见下面“玩家编辑地形”。

`Map.Edit` 和笔刷都会等数据库与 WAL，不能在 Nest 的业务 worker 上调用。

### 换原始地形

地形包的 `BaseRevision` 和本进程写的某块记录不同时，这块上的旧编辑会被丢弃：

1. 启动时经一笔 `strict` 事务，把这块重置为“建了、还没改过”：Version 0，数据清空。玩家编辑的判重记在玩家的编辑账本里，不受影响。
2. 这块改用新的原始块。启动日志 Warn `its edits were discarded`，点名块坐标与新旧版本，并计入 `discarded`。
3. 重置失败时这块不装入，查询答 not loaded，也不能改。记录不动，日志 Error。

邻格 Ghost 带里的旧记录只由它自己的格丢弃，本进程不装入、也不动它。

### 玩家编辑地形

不分区时，玩家连在自己所在的 game 进程上编辑。分区场景的跨格编辑见下面“跨格编辑”。

#### 协议

`TerrainEdit`（msgid 10038，`protocol/def/terrain_edit.go`）是一次笔刷。坐标是世界坐标（厘米），高度是原始值（1 = 10cm）。

| 请求字段 | 含义 |
| --- | --- |
| `Seq` | 编辑序号，见下面“幂等”。`Seq = 0` 是续号查询：只答 `last_seq`，不编辑 |
| `Op` | 1 抬高、2 降低、3 整平、4 改材质 |
| `X`、`Y` | 中心，厘米 |
| `Radius` | 半径，厘米 |
| `Falloff` | 衰减：0 常数、1 线性、2 平滑 |
| `Strength` | 强度，高度原始值 |
| `Target` | 整平的目标高度 |
| `Material` | 改材质的编号 |

答复带各块的新版本、`duplicate` 和 `last_seq`。`duplicate` 表示这个序号已经生效过，这次没有再改。`last_seq` 是服务端已应用的最大序号。

改动本身不从答复里来，而是经同步流到达。笔刷的整数算法见 [gameplay/terrain](../gameplay/terrain/README.md) 的“用笔刷改地形”一节，客户端可以按同一算法做预测。

#### 校验

校验规则是 `terrainmap.DefaultPolicy`，可以用 `Map.SetPolicy` 换掉。它不是配置键，要和客户端的笔刷 UI 一起定。

| 规则 | 缺省 |
| --- | --- |
| 半径 | ≤ 16m |
| 覆盖块数 | 至多 4 块 |
| 强度 | ≤ 50（5m） |
| 高度 | 夹在 `[0, 16383]` |

领地、权限和建筑占位走钩子 `terrainmap.Rules`，用 `Map.SetRules` 装，缺省都放行。拒绝时什么都不写，业务码见下面“错误码”。

#### 编辑配额

每人每秒 270 个改动点（`Policy.EditPointsPerSecond`）。

一次编辑的点数是它会改变的高度点数加材质点数。点数在事务之前按视图算，共享边上的点只算一次，一个点高度和材质都改算 2。每次至少 20 点（`MinEditPoints`）。

令牌桶容量 270，桶满时可以透支一次。所以 r=16m 的笔刷（约 650～800 点）、整平和打地基照样能做，做完等桶补满。r=16m 约 2～3 秒一笔。

点数不够时整笔拒绝（`terrain_rate`），不会部分执行。重复请求、续号查询、被领地 / 建筑占位 / 序号窗口拒绝的请求只计 20 点。

#### 幂等

一次编辑的身份是（玩家 ID, 编辑序号），按原样比较，不混合也不截断。

客户端的做法：

- 按玩家单调递增地取序号。新编辑用上一次 + 1，可以跳号。
- 结果未知时，用同一个序号重发。
- 不知道上一次用到哪里时（会话开始、重装、换设备），先发 `Seq = 0` 查 `last_seq`，从 `last_seq + 1` 开始。

服务端在玩家的**编辑账本** `TerrainEditor` 里判重。它是 kind 12，集合 `terrain_editors`，记已应用的最大序号和它下面 64 个序号的位图。账本和改块在同一笔事务里锁住，一起提交或回滚，重启后从库里读回。

| 收到的序号 | 结果 |
| --- | --- |
| 在窗口内，应用过 | 答 `duplicate` |
| 在窗口内，没应用过 | 照常执行，允许乱序到达 |
| 低于窗口 | 答 `terrain_seq`（100059），带 `last_seq`。已无法确认当时是否生效，这次不执行 |
| 比 `last_seq` 大出 2^20 以上 | 答 `terrain_seq`，客户端从 `last_seq + 1` 续号 |

同一个序号至多执行一次，这一点不依赖窗口外的记录。

#### 事务

一次笔刷覆盖的块（至多 4 块）是一笔 Nest 事务，handler `TerrainBrush`，`rollback=undo durability=strict`。

- 第一次改的块和玩家第一次用的编辑账本先 `GetOrCreate`。账本和块在同一笔事务里锁住。
- 提交被接受后，逐块装进视图并登记同步。回滚时视图和同步都不动。
- 高度和材质都按下标写。DAO 里 `Materials` 是 `[]uint16`，取值 0～255。原始地形包和 `gameplay/terrain` 里仍是每点 1 字节。记录里出现大于 255 的材质按损坏处理，这块不装入。
- 一块改动超过 1000 个高度（或 500 个材质）时，该字段整字段写。两个字段各自计数。

### 地形同步

改过的块是 `terrain` 命名空间的同步对象。编辑账本不下发。

场景另有一个地形 Interest：视野 200m，至多 64 块。玩家主视野是它的观察者。

#### 同步节奏

Service 的 `NestSyncObserver()` 在 Nest 构造前绑定，Init 创建 Scene 后接入同一个观察者。

- Player、Monster 等类型按 on_change 发。
- TerrainChunk 按周期发脏增量，从首次变脏起算 1 秒。
- 首次全量、恢复和 remove 不等这个周期，但仍受提交确认、持久水位和预算约束。
- 周期内有新观察者取得即时快照时，下一次周期更新退回 Full，保证已有观察者不丢变化。

服务自建的观察者和 `self_sync` / `EntitySyncSetup` 或显式的第二个观察者冲突时，在 Provide 阶段拒绝启动。不要手工伪造绑定。

生成的工程要和带这套接线的同一个 main 或 tag 的 core 配套使用。早期的功能和基准测试里保留了 periodic 构造器，它不是生产缺省。

#### 上限与超额

地形按命名空间单独计上限（`ManagerConfig.Namespaces`）：

| 类别 | 上限 |
| --- | --- |
| 地形 | 一个会话至多持有 64 块。地形全量每会话每次 Flush 至多 4 个 |
| 玩家 / 怪 / 场景 / 建筑 | 场景自己的上限：开地形的普通场景 164（名额 128 + 3 + 33），分区场景 100。不限快照，和不开地形时逐字节相同 |
| 会话的引用表合计 | 228（普通场景）/ 164（分区场景）。每帧对象数按前一类的上限切 |

任一类超出上限都不断开会话，而是超额降级：放不下的对象暂缓，对应的 Interest 从最远处收紧视野，有空位时再逐步放宽。

#### 客户端

客户端用生成的 `ApplySyncTerrainChunkDao` 应用，按 `Version` 重建 mesh。C# 实现在 `client/dotnet/Roost.Client/Terrain/`。分区场景的地形同步见下面“分区场景的 Ghost 副本”。

### 分区场景的 Ghost 副本

实现在 `internal/service/<game>/terrain_partition.go`，协议是 `gameplay/terrain` 的 `Replicator`，见 [gameplay/terrain](../gameplay/terrain/README.md) 的“在进程之间复制块”一节。

开地形的分区场景（`cellworld.enabled` + `scene.terrain.pack`，`cell_size` 是 6400 的整数倍）会自动接上，没有新的配置键。

#### Ghost 带跟随邻格

一块只归包含它的格的进程写。邻格改了本格 Ghost 带里的块时：

1. 写它的进程在改块事务提交之后，经 cellworld 扩展消息（命名空间 `terrain`）推送整块。
2. 本进程用 `Map.ApplyReplica` 装进地形视图，`Height` / `Probe` 读到邻格最新的已提交数据。
3. 订阅每秒续期一次，同时补齐。推送丢了、或任一边重启，至多 1 秒后对齐。旧的、重复的、倒序的消息按版本丢弃。

#### 换原始地形

邻格换了原始地形包、把旧编辑重置之后，本进程同样换包重启，撤回到新的原始块。换版前的推送带旧的 `BaseRevision`，一律丢弃，不会把旧编辑装回来。

包版本不同的两个进程之间不复制，所以换版要整组进程一起换包重启。

#### 邻格玩家看到别的格改过的块

玩家连在自己的 Base 进程上。Base 进程按本进程玩家的地形视点订阅周围 292m 内别的进程写的块。视点开始是进场位置，之后是 cellworld witness 里玩家自己的位置。

改过的块作为只读副本（`terrain_chunk.Replica`）进入场景的同一个同步 Manager 和地形 Interest。对象 ID、命名空间、编码、按下标的增量、1 秒周期和 64 块上限都和本格的块相同，客户端不用区分。

#### 订阅上限

本进程对同一个格至多订 32768 块（`terrain.MaxSubscriptionChunks`），Ghost 带和玩家附近的块合在一路里算。缺省的格（48 × 48 = 2304 块）到不了这个数。

- Ghost 带本身就超了的配置，启动时报错。
- 运行中玩家视野的订阅被拒（`terrain.ErrSubscriptionTooLarge`）时，保留上一份订阅，记一条 Error，恢复时记一条 Info。计数是 `gm.cellworld.stats` 里的 `terrain.replicator.WantsRejected`。被拒期间新进视野的别的格的块拿不到拥有者的状态，视点再变时重试。

#### 编辑

玩家的编辑由他连着的 Base 拆给写这些块的格，见下面“跨格编辑”。内部写入口 `Map.Edit` 和单格的 `Map.Brush` 仍只改本进程写的块，别的块答 `terrain_not_owned`（100054，`terrainmap.ErrNotOwned`）。

#### 观测

`gm.cellworld.stats` 多一栏 `terrain`：副本计数（订阅、推送、应用、旧版本、包版本不同丢弃、错拥有者等），Ghost 带块数，客户端想要的块与副本数。

只读 GM 命令 `gm.terrain.probe` 报本进程地形视图里的状态，不开分区的进程也能用：

```json
{"chunks": [[x, y], ...], "points": [[x, y], ...]}
```

至多 64 块、256 点。每块报：是否本进程写、是否装着、版本、副本订阅报的版本、数据摘要。每点报世界高度。

数据摘要是 FNV-1a 64，先按小端 2 字节喂高度，再按 1 字节喂材质。拥有者、Ghost 带所在进程和客户端按同一规则算摘要，一比就知道是不是同一份数据。

### 移动与寻路

开了地形的普通场景（不分区）上，玩家和怪的服务端行走、寻路和落点都按高度场判定。分区场景的格内积分按同一套规则判定，见本节末尾“分区场景”。不开地形时一切照旧。

#### 接线

服务 Init 在地形同步就绪后调 `installSurface`。它把 `terrainmap.Map.Walker()` 装到场景的 `Terrain().SetSurface`，范围夹到场景的世界，也就是地形图。`Walker()` 用 `terrain.DefaultWalkRules`，建筑占位取进程内的建筑占位表或 `Rules.Occupied`，见下面“建筑”。

`actor.Surface` 是每个 `Move` 的 `MoveConfig.Surface`，每拍读一次。地形改动后的下一步就按新地形判定。

#### 规则

- 1m 地面节点之间坡度 ≤ 45°、陡降 ≤ 3 米可以走。
- 水深 > 50 厘米是游泳：速度 60%，站立高度是水面。
- 地图外的节点、块没装的节点不可进入。

服务端位置只有 X / Y，高度按 `Walker.StandZ` 推出，客户端同样算。没有 Z 字段，cellworld 线上格式不变。

#### 寻路

`PathFind.Path` 走 `Walker.FindPath`：八方向，代价是距离加爬升，加权 1.5，上限 4096 节点。路线经过节点中心，每段只跨一个节点边界。

寻路不缓存，每次 `MoveTarget` 算一次。地形在路上被改时，行走在被挡的那一步停下（`Blocked`），下一个请求重新寻路。预算用尽时退回直线走，逐节点挡住。

#### 落点

`Terrain().Standable` 等于 `Walkable` 且是能站的节点。瞬移、`MoveTarget` 的终点、出生和刷怪都按它判。有地形时，`Place` 按 1m 节点向外找落点。

#### 同步窗口与纠偏

TerrainChunk 每秒同步一次，玩家位置一变就发，所以客户端最多晚约 1 秒看到地形改动。服务端行走总按最新地形。客户端预测和服务端不同时，以收到的位置为准。新块到达后，两边按同一规则算出的结果一致。

#### 分区场景

托管格的进程把 `partitionSurface` 装成 cellworld 的地面钩子 `NodeConfig.Surface`。它是同一个 `Map.Walker()`，范围夹到分区世界。

- 角色每拍沿位移逐点走，进入新的 1m 节点时问 `Step`。
- 被挡时，玩家停下（速度清零，等下一个移动输入），怪原路折回。
- 交接之前走出本格的那一段，读本进程视图里邻格块的 Ghost 副本。块没装入时停下，不按平地猜。
- 交接之后由新格按自己的视图判定。

只做 Base 的进程、不开地形的进程不装这个钩子。

分区场景的刷怪点和进场位置不按 `Standable` 检查。

### 场景大小与主视野

#### 场景大小

开了地形的普通场景，世界就是地形图（`gamescene.TerrainConfig(meta.Bounds())`）。场景实体的地面、场景同步的 AOI 和行走边界都是整张图。地图外的目标、瞬移和落点一律拒绝。出生点 (500, 500) 不变。

服务 Init 先装地形，再按 `sceneWorld` 建场景。建场景用 `scene.EnsureWorldScene`（`game/entities/scene/singleton.go`），带上地图。

普通场景的地形图面积至多 2048m 见方，例如 32 × 32 块或 64 × 16 块。更大的图（如 33 × 32 块、1w 方图）在打开地形包后、装入任何块前就被拒绝，进程启动失败。大地图用分区场景。整张 2048m 平地装入约 10ms，视图约 12MiB。每块都改过时，另有约 18MiB 的块实体。

demo 缺省包仍是 16 × 16 块。不开地形的场景和分区场景，场景实体仍是 `gamescene.DefaultConfig`（1000 × 1000）。

#### 主视野

主视野的尺度是场景配置 `gamescene.Config.View`。

| | 开了地形的普通场景（`TerrainView`） | 不开地形的场景、分区场景（`DefaultView`） |
| --- | --- | --- |
| 进入 / 离开半径 | 32m / 35.2m | 1.2m / 1.5m |
| 客户端（`scene_view`）可要的范围 | 16～64m，步长 3.2m | 0.6～2.7m |
| 最近几个 | 128 | 64 |
| 会话上限 | 164（名额 + 自身 / 场景 / 队友 3 + 留给关系视野的 33） | 100 |
| AOI 块边长 | 32m（`TerrainBlockSize`） | 1m |

开了地形的普通场景不能用 1m 块：在 32m 视野下，1m 块超过观察者的块预算 1024，构造会被拒。

玩家、怪和建筑用同一个视野。建筑按占地中心进出，站在建筑旁边看得见它。

128 个对象同时走时，一个观察者约 18.6KB/s，压缩前的增量字节是 73.5KB/s，在每观察者 50KB/s 的预算内。

### 水位

地形包（格式版本 2）除了全局水位线 `WaterLevel`，还可以按块对齐的矩形区域配水位（`terrain.Meta.WaterRegions`）。生成时用 `terrainpack -water-region minX,minY,maxX,maxY,level`，可重复。坐标是块坐标，半开区间，区域不能重叠。level 是世界厘米，取 -2147483648 表示这片区域没有水。

```bash
go run ./cmd/terrainpack -out configs/terrain/lake.pack -chunks-x 4 -chunks-y 2 -water-region 2,0,4,1,45000
```

上面这条把 x 为 2～3、y 为 0 的块放在 450m 的湖面下，其余块仍用 `-water-level`。不给 `-out` 时会覆盖缺省的 `configs/terrain/demo.pack`。

一个块只有一个水位：在区域里取区域的，否则取全局的。`IsWater`、`Probe`、行走和放置都按地面高度和所在块的水位比较，客户端 C# 也按同一个来源算。所以挖到水位以下就是水，填回水位以上就是陆地，结果确定、可以复现。

区域水位属于原始地形。换水位就是换包，按“换原始地形”处理。

### 建筑

建筑是一种预制的整体加修改参数。

#### 数据

`BuildingDao`（schema 2）记：

- 配置 ID（`ConfigID`，配置表 `building`）
- 修改参数值（`Params []int32`，下标是配置表 `building_param` 的槽）
- 属主、锚点（`GX` / `GY`）、朝向、地基高度
- 只持久的占地宽高与 `BaseRevision`

配置表是 `configs/schema/building.go` 和 `building_param.go`，CSV 在 `configs/table/`。每种建筑配：模型标识（`Model`，客户端预制体）、占地宽高、放置规则（`MaxRise` / `MaxCut` / `MustLevel`）和参数槽（名字、最小、最大、缺省）。

demo 的配置：

| ID | 名字 | 占地 | 参数槽 |
| --- | --- | --- | --- |
| 1 | hut | 4×4 | 1 |
| 2 | hall | 8×6 | 2 |
| 3 | tower | 3×3 | 3 |
| 4 | keep | 12×12 | 无，必须整平 |

朝向为 1、3 时宽高互换。**占地只由配置的宽高和朝向决定，参数不改变占地。**

跨行规则在启动和每次热更新时检查（`internal/service/<game>/building_config.go`）：

- 槽从 0 连续，名字不重复。
- `Min ≤ Default ≤ Max`。
- 至多 8 槽，宽高 ≤ 64。
- 热更新不许删已有的配置 ID，不许改已有配置的宽高。

#### 协议

`Building`（msgid 10039，`protocol/def/building.go`）。坐标单位是 1m 节点。

| 请求字段 | 含义 |
| --- | --- |
| `Seq` | 编辑序号，和 `TerrainEdit` 同一个（玩家, 序号）空间、同一份账本。重发答 `duplicate`，续号用 `TerrainEdit` 的 `Seq = 0` |
| `Op` | 1 放置、2 拆除、3 改参数。拆除和改参数只看锚点，只有属主能做 |
| `ConfigID` | 配置 ID，放置时用 |
| `GX`、`GY` | 锚点节点（占地左下角） |
| `Facing` | 朝向 0～3 |
| `Level` | 放置时是否整平 |
| `Params` | 参数值 |

参数个数不能多于槽数。没给的从末尾起取缺省值。每个值要在槽的范围里。放置和改参数用同一规则。

#### 放置校验

拒绝时零写入，业务码 100060～100067，见下面“错误码”。放置要满足：

- 配置 ID 在配置表里（`building_config`），参数个数和范围合规（`building_params`）。
- 必须整平的建筑请求了整平。
- 占地在地图里，覆盖的块归本进程且装着。
- 锚点和占地上没有别的建筑。
- 玩家的建筑数未到上限（`Policy.MaxBuildings`，缺省 16）。
- 占地内地面高差不超过配置的上限：不整平看 `MaxRise`，整平看 `MaxCut`。
- 每个节点不低于所在块的水位。整平时按整平之后的高度算。

整平把占地压到占地各节点高度的平均值（四舍五入）。它是同一笔事务里的一次地形编辑，计改动点数配额：每次至少 20 点，整平再加改动的节点数。

#### 事务与串行化

一次放置或拆除是一笔 strict 事务，锁住占地覆盖的块（至多 4 块）、建筑实体和玩家的编辑账本。建筑实体的 ID 由锚点节点决定。改参数不改变占地，只锁建筑和账本。

块上的 `TerrainChunkDao.Lots`（schema 4，只持久、不同步）是服务端的串行化索引。重叠检查在块的锁里读它。两份占地只要有一个公共节点，就有一块共同的块，而 Nest 按块串行，所以并发放置不会重叠。

笔刷也在块的锁里读 `Lots`，改到建筑脚下时答 `terrain_occupied`。客户端不收 `Lots`，它的占位由建筑实体加配置推出。

#### 占位

行走和寻路（`Map.Walker()`）读进程内的占位表。每块一个原子槽位，启动时按块的记录建好，放置或拆除提交之后换新。`Rules.Occupied` 仍是业务另外的占位钩子。

#### 拆除

只有属主能拆。拆除清空建筑记录，地形不复原。确定性 ID 不删档，同一锚点以后还能再放。

锚点上没有建筑时答 `building_missing`。重发一个已生效的拆除也答这个，而不是 `duplicate`。

#### 同步

建筑是普通实体，和玩家、怪走同一条 entitysync 链路（`sync=true`，生成的同步字段与 packer）。命名空间 `building` 只是客户端的分流键。

订阅和怪完全相同：经场景的 `ShowSubject` / `HideSubject` 进出**场景主视野**，位置是占地中心，用同一套半径、“最近 128 个”和超额降级。建筑没有自己的 Interest，没有 `Namespaces` 一类，也没有 `TypeSchedules` 条目。会话引用表是 164 加地形 64，按 Manager 的模式发（on_change）。

- 放置提交后进主视野。
- 拆除提交后撤出并退役，客户端收到 remove。remove 还没发出去就在同一锚点再放的，登记排在退役之后。
- 改参数是普通的 DAO 写，发只带 `Params` 的增量。
- 整平改的地形照常走地形块的同步。可编辑地形里只有地形块有自己的订阅和节奏。

客户端用生成的 `ApplySyncBuildingDao`：按 `ConfigID` 查配置表实例化预制体，按 `Params` 设参数，按 `GX` / `GY` / `Facing` / `Foundation` 摆放。

开地形的普通场景主视野是游戏尺度：进入 32m、离开 35.2m、客户端最大 64m、最近 128 个，见上面“主视野”。站在建筑旁边看得见它，keep 从外面也看得见。名额不按类型分。

#### 重启与换版

建筑（集合 `buildings`）、块的占地和账本里的建筑数（`terrain_editors` schema 2）都随 DataEngine 落库，重启后原样读回。

启动时 `ReconcileBuildings` 对账：

- 核对建筑和块的占地。
- 核对配置。配置 ID 没了或宽高变了的建筑计 `misconfigured`，保留不改。
- 核对通过的建筑在场景启动后进场景主视野。

原始地形换版时，块的地形改动照旧丢弃，建筑和占地保留。整平过地基的建筑按原来的地基世界高度在新地形上重新整平，再按放置规则检查。不合规的保留，计 `unfit`，记 Warn。

#### 库的范围与换服

地形块（`terrain_chunks`）、建筑（`buildings`）和玩家编辑账本（`terrain_editors`）是 `dbscope=boot`，由 `terrainmap.Open` 按 `Region.Shared` 选库：

- 不分区的普通场景是本服的图，按服分库（`<库>_<sid>`），和 terrain 模块的 `terrain_chunk` / `terrain_building` 相同。
- 分区场景的图跨服共享，各服共用。

玩家换服（rehome）时只交出、搬走 Player：

- 他在原服的建筑仍是他的，留在原地图上。
- 账本（序号窗口和建筑数）是“他在这张图上的”，也留在原服。
- 到了新服第一次编辑时建出新服的账本，建筑上限按那张图算。
- 换回来时，原服的账本和建筑都还在。

客户端换服之后按会话开始的规则先查 `last_seq` 再续号。不要把旧服上没确认的编辑拿到新服重发，新服的账本不知道它。

#### 范围

普通场景和分区场景都支持建筑。分区场景里，放置、拆除、改参数由玩家的 Base 转发给写占地的格。占地跨两个格答 `building_cross_cell`，笔刷跨格同样拒绝（`terrain_cross_cell`）。邻格 Ghost 带里的建筑经地形副本对行走判定可见。

### 跨格编辑

分区场景里玩家连在自己的 Base 上，块只归包含它的格写。

#### 跨格拒绝

笔刷覆盖的块归两个及以上的格时答 `terrain_cross_cell`（100070），占地跨格答 `building_cross_cell`（100069）。这两个检查都在预扣配额和发号之前：什么都没写，不扣配额，不占序号。玩法层靠地形设计避开。

#### 转发

1. Base 校验参数，按笔刷覆盖的点数（`Brush.Footprint`）预扣配额，调权限钩子。
2. Base 在玩家面向客户端的账本（`TerrainEditor`）里发号，handler 是 `TerrainEditIssue`。过期或超前答 `terrain_seq`。
3. Base 把整份请求交给写这些块的那个格（`terrainmap.Map.RelayBrush` 等）。本进程托管的格直接执行，别的格经 cellworld 扩展消息（`terrain-edit`，`internal/service/<game>/terrain_relay.go`）送过去。
4. 格用一笔 strict 事务执行（`Map.Exec`）。判重用玩家在本格的账本 `TerrainCellEditor`：kind 14，集合 `terrain_cell_editors`，按 sid 分库。

#### 结论

答复逐块带那个格的 `Outcome`：

| `Outcome` | 含义 |
| --- | --- |
| 1 | 这次执行了 |
| 2 | 以前执行过，这次没写 |
| 3 | 拒绝，原因是答复的 Code |
| 4 | 结果未知，可能已生效 |

一次编辑只由一个格执行，没有部分成功。普通场景里 `Outcome` 为 0。

2 秒内没有结论时答 `terrain_pending`（100068）。客户端用同一个 `Seq` 重发：已经执行过的答 Duplicate，不会改第二次。

#### 配额

Base 预扣，按结论退回多扣的部分：

- 执行了的，计实际改动点数。
- 结果未知的，计覆盖的点数。
- 拒绝和重复的，不计。
- 以上都至少计 `MinEditPoints`。
- 跨格的拒绝不扣。

#### 建筑

占地在一个格里的放置、拆除、改参数转发给那个格。占地跨格答 `building_cross_cell`（100069）。建筑数上限按格计。

块上的占地随地形副本推给邻格，所以 Ghost 带里的建筑对行走判定可见。启动时也按库里的记录装入。

#### 观测

`gm.cellworld.stats` 多一栏 `terrain_relay`：发出、重发、答复、超时、迟到答复；收到、在途重复、缓存答复、忙时丢弃、执行次数、坏消息。

### 错误码

定义在 `internal/errors/terrain.go`。

| 业务码 | 名字 | 含义 |
| --- | --- | --- |
| 100052 | `terrain_disabled` | 本服没有可编辑地形 |
| 100053 | `terrain_brush` | 笔刷参数不合法或超出上限 |
| 100054 | `terrain_not_owned` | 这块地由别的格写 |
| 100055 | `terrain_unavailable` | 这块地暂时不能改 |
| 100056 | `terrain_rate` | 改动点数配额用完 |
| 100057 | `terrain_denied` | 领地 / 权限不允许，或拆别人的建筑 |
| 100058 | `terrain_occupied` | 有建筑占着 |
| 100059 | `terrain_seq` | 序号不在服务端的窗口里 |
| 100060 | `building_disabled` | 这个场景不能放建筑 |
| 100061 | `building_bad` | 建筑请求不合法 |
| 100062 | `building_slope` | 地面高差超过建筑的上限 |
| 100063 | `building_underwater` | 建筑会在水里 |
| 100064 | `building_limit` | 建筑数已到上限 |
| 100065 | `building_missing` | 锚点上没有建筑 |
| 100066 | `building_config` | 未知的建筑配置 ID |
| 100067 | `building_params` | 参数个数或范围不对 |
| 100068 | `terrain_pending` | 分区场景：格在期限内没有结论，用同一个序号重发 |
| 100069 | `building_cross_cell` | 分区场景：占地跨两个格 |
| 100070 | `terrain_cross_cell` | 分区场景：笔刷覆盖两个格的块 |

### 跑地形测试

测试文件在生成工程的 `internal/service/<game>/` 下。

| 文件 | 覆盖 |
| --- | --- |
| `terrain_test.go` | 改块、回滚、重启一致、换版丢弃与笔刷。`TestTerrainBrush*` 覆盖重复 / 乱序只生效一次、窗口外与重启后的旧请求重放答过期且不写、拒绝零写入、改动点数配额、多块回滚连同账本不变、整字段守卫。`TestTerrainLastSeqTellsAClientWhereToContinue` 覆盖续号 |
| `terrain_sync_test.go` | 走真实 TCP：客户端收到全量与增量、断线重连后逐点一致、视野满 64 块不断开会话、视野上限配大于 64 时收紧到最近的 64 块 |
| `terrain_move_test.go` | 挖在前方、挖在脚下、抬地、陡坑困住后填平。不开地形的行为由 `TestWithoutASurfaceTheMapIsTheFlatGrid` 和原有移动用例覆盖 |
| `terrain_partition_test.go` | 三个进程（两个格加一个只做 Base 的），真实 TCP 客户端：边界编辑到邻格 Ghost 与别的进程的客户端、小编辑是增量、玩家走远订阅跟着走、推送全丢由续期补齐、旧消息倒序重放不回退、重启补齐、换版撤回、单格入口改别的格的块仍拒绝。`TestTerrainPartitionWalkAcrossCellsFollowsTheEdits` 用真实 Map、改块事务和副本，以及真实 cellworld Node 驱动模拟 NPC，覆盖跨格行走 |
| `terrain_building_test.go` | 校验、整平、判重、拆除、笔刷、绕行、并发、重启、换版、对账 |
| `building_sync_test.go` | 真实 TCP 上另一个客户端在主视野里看到出现 / 改参数 / 拆除；走出主视野消失、回来再出现；拆除欠着 remove 时再放；与玩家 / 怪共享主视野名额与超额降级；demo 尺度测量；重启后同步与库一致；迟到的提交后通知不倒序；改参数的属主与判重；配置的跨行规则与热更新；配置漂移的对账 |
| `terrain_relay_test.go` | 两个格加一个只做 Base 的进程，进程内网：跨格拒绝、转发、格拒绝与重发、答复 / 请求丢失、重复与迟到、格与 Base 重启、配额、建筑、Ghost 带占位、线上格式 |

需要外部环境的测试：

- `ROOST_TERRAIN_IT_MONGO_URI` 指向 Mongo 副本集时，`TestTerrainRestartRealMongo` 用真实 DataEngine 再跑一遍重启与换版丢弃，`TestTerrainEditLedgerRealMongo` 验证账本落库与重启后的重放，`TestBuildingRestartRealMongo` 跑重启（含改过的参数）与换版。`scripts/test-demo-generated.sh` 会跑这几条。
- `ROOST_TERRAIN_MEASURE=1` 时，`terrain_sync_test.go` 跑字节与耗时测量。
- 真实多进程用仓库的 `ROOST_SEAMLESS_TERRAIN=1 scripts/test-seamless-demo.sh`：真实 NATS / Mongo / Redis，会 kill -9 格进程。它的 (a) 步有一笔被拒绝的跨格笔刷和一笔从 B 转发给 A 的笔刷。

### 升级

地形相关的存储和线上格式都不做迁移和兼容。

- `TerrainChunkDao` 当前是 schema 4：`Materials` 从 `[]byte` 改成了 `[]uint16`（store 键 4 不变），又加了建筑占地 `Lots`。旧 schema 的记录按 `ErrSchemaMismatch` 拒绝，启动装入时这块按损坏不装入。升级前清空 `terrain_chunks` 和 `buildings`。
- `terrain_editors` 当前是 schema 2，旧记录同样拒绝，升级前清空。
- 新增集合 `terrain_cell_editors`。
- 副本线上格式是 v2，跨格编辑线上格式是 v1，CellWorld 内网格式是 v13。版本不同的消息一律拒收，旧进程和新进程不互通。
- PlayerDao 的 schema 也变过。升级时先停旧进程，按当前 schema 重建或离线迁移，再起新进程。不能新旧节点混跑。

## 顺序回合模块与 Robot

game-demo 追加安装 `room / turn / matchroom / matchmaking`，旧模块的协议分配顺序保持不变。`module-duel` 匹配池按本服和队伍人数分区，和 demo 原有的 `duel / ranked` lockstep 业务分开。

客户端没有任意开房的入口。`turn` 场景通过 MatchEnqueue → MatchStatus → RoomJoin 取得可信的房间。

`make dev-smoke` 依次跑 `demo`、`alliance_offline_join`、`turn` 三个场景，各 2 个机器人。turn 场景这样走：

1. 读取服务端的 ActorID，完成四个回合，每条行动都会重试。
2. 断线重新登录后，旧 Epoch 被拒。
3. CAS 重连取得新 Epoch，再重放最后一条行动并核对终态。

单独运行：

```bash
go run ./cmd/loadtest -scenario turn -count 2
```

它使用新身份，pool 机器人数要是偶数。

仓库入口 `scripts/test-demo-turn.sh` 会实跑完整的 `make dev-smoke`，再用独立 Gate 运行 turn。它需要私有的 mirror-local 环境。`turn-pvp` 配方的进程崩溃恢复由另一条 `scripts/test-turn-pvp-real.sh` 覆盖。

## 改动 demo 之后的检查

1. 跑 `GOWORK=off go test ./codegen/internal/roost/ -run TestDemo`。它检查嵌入清单、步骤与文件一致，以及生成后可解析。
2. 真正的验收是 CI 的 `demo` scenario（`framework-compat.yml`）：生成，然后 `go build`、`go vet`、`go test`。本地的等价做法，在仓库根运行：

   ```bash
   go build -o /tmp/roost ./codegen/cmd/roost
   /tmp/roost project new planet -module example.com/planet -out /tmp/planet \
     -mods configdata,mongo,nats,dataengine,nest -template game-demo
   cd /tmp/planet && go build ./... && go vet ./... && go test ./...
   ```

   模板用到还没发版的 roost-core API 时，生成工程要用 `go.work` 或临时 `replace` 指向本仓库的工作树才能编译，只用已发布的 tag 不行。发版后再对着 tag 重新生成验证一次。

   生成后再跑 `roost id check` 和 `roost generate --check`，确认 demo 留下的是一份干净的生成态。
3. 根包的 `TestExamplesRun` 另外编译并实际运行独立 examples 模块里的示例。

## 限制

### 登录与支付

- demo 登录渠道不做认证，凭据 `demo:<open_id>` 谁都写得出来，只为让机器人和演练跑通；上线前在 `services/account/login_channels.go` 换成对平台的真实调用。握手没有 `player:<id>` 这类旁路。
- demo 的模拟支付不扣钱，不能用于生产；接真实渠道时替换模拟渠道。

### 普通地图与同步视图

- `scene.aoi_index` 在开图时固定，不随在线人数自动切换；要换索引，改配置后重启。
- 普通图不提供在线关图或重开；地图只在进程启动时从配置建出，要重建地图就重启进程。
- 普通图的玩家名额在断线时不释放，只有主动离场或卸载才释放；容量要按驻留玩家而不是在线连接估算。
- 同步视图的可见性只能按 DAO 顶层字段划分；嵌套结构体要部分可见时，像 profile 模块那样拆成多个顶层字段。

### 分区场景

- `writeback_every` 只是回写的发送周期，不是硬 RPO：当前 Cell 故障后，恢复出来的是最近一次被接受的回写，之后的变化会丢。
- 分区场景的 HP 上限因养成增大时不会自动回血，需要的话由业务自己补。
- 队友 3 个 `snapshot_every` 周期没有新快照就会从队伍面板移除，Base 恢复后才重新出现。
- `reconnect_grace` 不迁移独立 Gate 的连接：用 Gate 部署时，断线重连仍按 Gate 原来的转发会话处理。
- 断线重连演练里的断线由真实的跨格授权变化触发，不会刻意卡在交接中的某一条消息上；交接中途断线的时序要靠你自己的测试覆盖。
- 分区场景的刷怪点和进场位置不按 `Standable` 检查，站在不可走节点上的角色一步也动不了，配置时要避开。

### 可编辑地形

- 普通场景的地形图超过 2048m 见方时，进程在装入任何块前启动失败；更大的地图要用分区场景。
- 开地形的分区场景要求 `cell_size` 是 6400 的整数倍、`view_radius` ≥ 6720、`ghost_band` ≥ `view_radius` + `hysteresis`，demo 的缺省分区配置不满足，要按“打开地形”里的示例改。
- 地形块每秒同步一次，客户端最多晚约 1 秒看到地形改动；预测和服务端不一致时以服务端位置为准。
- 陡壁深坑会困住玩家，服务端不替玩家找出路，要靠填平或玩法设计脱困。
- 寻路的路线开头可能先折回起点节点中心，最多约 0.7m。
- 改 `cellworld.owners`（把格换给别的进程）要先停机，格上的编辑账本不会跟着搬。
- 运行中玩家视野的地形订阅超过 32768 块被拒时，保留上一份订阅，新进视野的别的格的块暂时拿不到更新，直到视点再变时重试。
- 编辑配额每秒 270 点没有做过最终的容量验收，地形块的 1 秒周期同步也没做过容量压测，上线前要自己压测。
- 换服后，旧服上没确认的地形编辑不能拿到新服重发，新服的账本不知道它；客户端要先用 `Seq = 0` 查 `last_seq`。
- 地形相关的存储与线上格式不做兼容：升级前清空对应集合、先停旧进程，不能新旧节点混跑。

### 建筑与跨格编辑

- 笔刷覆盖两个格的块、或建筑占地跨两个格时，请求一律被拒（`terrain_cross_cell` / `building_cross_cell`），玩法层要靠地形设计避开格边界。
- 分区场景里，连在别的 Base 上的客户端还看不见建筑，跨格寻路也没有实现。
- 主视野名额不按类型分，建筑密集处客户端开大视野时，远处的玩家和怪会被近处的建筑挤掉。
- 换版后不合规的建筑会保留并计 `unfit`，需要业务自己处理。

### 顺序回合演练

- `scripts/test-demo-turn.sh` 不验证跨机房间接管、自动广播和伤害 / 胜负规则。
