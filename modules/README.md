# 业务模块

业务模块是提前写好的业务代码：钱包、背包、签到、邮件、登录、房间、匹配等。一个模块带着状态结构体、组件、Nest handler、协议、错误码和场景测试。`roost module add` 把它的源码写进你的工程，之后这些文件归工程所有，可以直接改，`project sync` 和 `upgrade` 不会改写它们。

想加一个功能时，先在这里找现成的模块。生成器（`roost generate`、`roost add`）只产出框架骨架，模块提供的是骨架上的业务。

## 快速开始

```sh
roost project new shop -module example.com/shop -template game
cd shop
roost module list                  # 看有什么
roost module plan checkin          # 只预览：依赖、追加的字段、分配的号、写入的文件
roost module add checkin           # 安装（连同依赖 wallet）并运行生成器
roost module verify                # 模块自带场景 + build / vet / id check / generate --check
```

装完直接改工程里的文件，例如在 `game/components/checkin/checkin.go` 里改奖励规则。改完再跑一遍 `roost module verify`。

接下来看哪里：

| 想做的事 | 看哪里 |
| --- | --- |
| 挑一个模块 | [模块目录](#模块目录) |
| 知道两个模块一起装会多出什么 | [联动](#联动) |
| 搭登录链路，或看 game-demo 用了哪些模块 | [常见组合](#常见组合) |
| 一条命令建好一整套组合 | [从配方创建工程](#从配方创建工程) |
| 了解命令、选项和安装改了工程的哪些地方 | [安装模块](#安装模块)、[安装过程](#安装过程) |
| 自己写一个模块 | [写一个模块](#写一个模块) |
| 改了模块库之后跑测试 | [测试模块库](#测试模块库) |
| 动手前先知道坑在哪 | [限制](#限制) |

## 模块目录

每个模块的说明在 `modules/<name>/README.md`，清单在同目录的 `module.yaml`。下面的表是索引，一个模块合不合用，看它自己的 README。`roost module list` 列出你手上这个版本带的全部模块。

“依赖”一列里的模块会随安装一起装上。“追加的状态”是安装后多出来的 DAO 字段。

### 登录与进入

| 模块 | 做什么 | 依赖 | 追加的状态 |
| --- | --- | --- | --- |
| [enter](enter/README.md) | 进入游戏。`EnterGame` 加载或创建 Player，每次进入都检查一遍“首次初始化”，做过没有记在档里。新玩家的初始发放写在 `game/modules/login/enter_first.go`，模块联动在自己的组件上监听实体事件 `event.EnterFirst`，与初始化同一笔事务。别的功能可以登记进入前检查 `OnEntering`，它在加载 Player 之前执行，能否决登录。进入之后执行进入钩子 `OnEntered`，钩子拿到 `Entered`，里面有玩家号、首次初始化的结果和会话的 `Claims`，`Claims` 可以是 nil。进入的骨架是 `gameenter.Enter`：检查 → 加载与首次初始化 → 钩子。对用 `gameenter.RequireCreateFirst` 登记为“先新建”的会话，`EnterGame` 不代建，没建成答 `enter_need_create`。客户端先发 `EnterCreate{name}`，在一笔事务里起名、初始发放、建档。名字规则的登记点是 `OnCreating` / `OnCreatePrepare`，新建事务里发布实体事件 `event.EnterCreate`。会话激活后用 `EnterStatus{code, need_create}` 告知客户端。没有人登记时 `EnterGame` 照旧加载或创建。安装时打开玩家 TCP 接入与自身视图 | 无 | `PlayerDao.Enter`（只落库） |
| [account_auth](account_auth/README.md) | account 的登录协作者。替换托管 account 生成的拒绝桩 `services/account/collaborators.go`：开发令牌登录 `login.dev_token`、渠道入口 `login_channels.go`（缺省全拒）、Redis 玩家号计数器、名字规则与指标。只写托管 account 的包，不带 game 的工程（`-template lobby`）也能装 | 无。工程要托管 account：有业务服务时安装器声明，`-template lobby` 自带 | 无 |
| [login](login/README.md) | 登录鉴权。玩家 TCP 握手时把票据交给 account 校验：进服票据 `enter:<票据>`，或角色会话令牌 `session:<player_id>:<token>`。把承载服、原服、映射创建时间、绑定代数、换服、握手方式、新建标记写进会话。提供会话激活后的告知登记点 `login.OnSessionActive`，有界的后台执行，只是告知。写了 `login.presence.addr` 时，定期把本服地址与在线连接数报给 account 的带过期登记表，portal 的清单从那里取地址。接管玩家 TCP 的鉴权桩。带运维命令 `cmd/accountctl`（`upsert-server` / `show-server` / `list-servers`），`make dev-run` 自动登记本机的服 | account_auth。业务服务要 `uses: [account]`。玩家 TCP 接入安装时代办，监听要自己 `roost config enable player-tcp` | 无 |
| [portal](portal/README.md) | 登录入口。四个 HTTP 端点挂在托管 account 服务的进程上，代客户端调 account：`POST /portal/login` 渠道登录拿账号票据（带 `game` 时一并给游戏账号 token），`/portal/servers` 凭票拿服务清单、区服清单和推荐的服，`/portal/enter` 换握手票据 `enter:<进服票据>` 与承载服的地址，`/portal/game-token` 换某个游戏的游戏账号 token。票据全部由 account 签发与校验，入口不持有密钥，不建角不选角。game 不因此多出 HTTP 监听。区服目录 `Directory` 与推荐规则在归工程所有的 `portal_rules.go`，目录缺省是静态配置 `portal.servers` 叠上 account 的带过期区服入口登记表，停报的服到期自动消失。不 import 任何 game 包，不带 game 的工程（`-template lobby`）也能装 | account_auth。web Mod 安装时代办，加在托管 account 的服务上。握手要 login | 无 |
| [servertime](servertime/README.md) | 服务器时间。客户端拉取 `ServertimeSync`（原样带回 `ClientTick`）或收推送 `ServertimeNow`，拿到业务时间、当前业务日、前后两个业务日、本业务日起点和下一次每日重置的时刻。别的功能可以调纯函数 `servertime.At(nowUnixMilli)` / `Now()`，与 `clock.BusinessDay` 是同一份日历。对外展示的时区名写在 `game/modules/servertime/servertime_zone.go` | 无。玩家 TCP 接入安装时代办 | 无 |
| [rehome](rehome/README.md) | 单个玩家换服，也就是改绑 game sid。申请协议 `RehomeApply`，服务端入口 `Move`。发起、提交、中止都经 account，结论按它带回的当前绑定判定。源服从“离开中”的标记起在写闸门拒绝这名玩家新的请求，受理后断开会话、等在途请求执行完、复核检查、跑离开钩子，再交出实体，之后拒写。目标服在玩家首次进入时接收。受理之后的后台步骤在 manager `NewRehomeBackground` 里执行，停机时取消，按崩溃处理。可去的服与冷却写在 `game/modules/rehome/rehome_rules.go`。三个登记点：换服前检查、离开时、到达后。`rehome.Binding` 给 saga 准入查这名玩家现在绑定在哪个服、是否正在换服 | 无。业务服务要 `uses: [account]` | `PlayerDao.Rehome`（只落库） |
| [rules](rules/README.md) | 进入或重连时推送完整规则快照，`RulesGet` 补取。在同一个 Player Nest 里读取各功能的 PB | enter | 无 |
| [unlock](unlock/README.md) | 玩家功能解锁。留存首次认证记录，服务端按当前开关检查准入 | 无 | `PlayerDao.Unlock`（不下发） |

### 玩家资产与成长

| 模块 | 做什么 | 依赖 | 追加的状态 |
| --- | --- | --- | --- |
| [wallet](wallet/README.md) | 玩家货币。`Add` 是调用方自己判重的发放与扣除。`Apply` 带业务键，在最近 128 次的去重窗口内只生效一次。消费协议 `WalletSpend`，服务端发放 handler `WalletGrant` | 无 | `PlayerDao.Wallet`（同步）、`PlayerDao.WalletLedger`（只落库） |
| [bag](bag/README.md) | 玩家背包。道具号到数量的堆叠背包，至多 200 种，单种硬上限 999999。自带道具表 `configs/schema/item.go` 与 `configs/table/item.csv`，加道具只改 CSV 再 `roost generate`。组件入口 `Add` / `Remove` / `Count` / `Has`，丢弃协议 `BagDiscard`，服务端发放 handler `BagGrant`。规则入口 `game/components/bag/items.go`，缺省读道具表 | 无。要求 `config` 特性，`-template game` 缺省已开 | `PlayerDao.Bag`（同步） |
| [itemuse](itemuse/README.md) | 服务端使用道具。按用法表扣物、应用本地效果，保留最近成功序号的实际结果 | bag | Player 的成功序号（本人同步）、最近成交回执（私有） |
| [profile](profile/README.md) | 玩家档案：名字、等级、经验，首次建档 1 级。改名协议 `ProfileRename`：非空、合法 UTF-8、至多 16 个字符，不查重。服务端发经验的 handler `ProfileAddExp`（每级 100 经验，可连升多级）和只检查不执行的 `CheckAddExp`。名片 handler `ProfileCard` 给服务端按玩家号读名字和等级。工程的升级钩子写在 `game/components/profile/levelup.go`，模块扩展监听实体事件 `event.ProfileLevelUp` | enter | `PlayerDao.Profile`（同步，名字与等级，别的玩家也可以看）、`PlayerDao.ProfilePrivate`（同步，经验，只给本人） |
| [attribute](attribute/README.md) | 生成的属性 profile 与 Container。基础、装备、最终三层，随升级成长 | profile | AttributeBase / AttributeGear / AttributeFinal |
| [equipment](equipment/README.md) | 装备。配置表槽位、穿卸，与背包原子扣回。不包含物品实例和随机词条 | bag | Equipment |
| [stamina](stamina/README.md) | 体力。随业务时间惰性恢复到上限，不用定时器，客户端按同步下来的字段自己推算。组件入口 `Spend` / `Grant` / `Current`，`Grant` 可超上限到硬顶，超出截断。`StaminaRefill` 花金币补满，每业务日限次、逐次涨价。服务端发放 handler `StaminaGrant`。规则写在 `game/components/stamina/rules.go`，上限和周期经 rules 下发 | wallet、rules | `PlayerDao.Stamina`（同步） |
| [quota](quota/README.md) | 玩家日、周、终身限次。同一条规则可以被不同业务在宿主事务内共同消费 | 无 | `PlayerDao.Quota`（不下发） |
| [reward](reward/README.md) | 从奖励组抽出确定的物品清单，供宝箱、订单或副本调用。不负责发货 | 无。需要 configdata | 无 |

### 经济与运营

| 模块 | 做什么 | 依赖 | 追加的状态 |
| --- | --- | --- | --- |
| [shop](shop/README.md) | 商店。`ShopBuy` 用金币买道具，扣钱、发货、记限购在一笔事务里。支持每业务日限购和终身限购。请求键在最近 64 次成功购买的窗口内防重发。商品目录是配置表 `shop_goods.csv`，经 rules 下发 | wallet、bag、rules | `PlayerDao.Shop`（同步）、`PlayerDao.ShopLedger`（只落库） |
| [checkin](checkin/README.md) | 每日签到。按业务日（`clock.BusinessDay`）切分，连续天数有加成，奖励经 wallet 在同一笔事务里发放。签到成功后在 Player 上发布实体事件 `event.CheckinClaimed`，别的功能在自己的组件上用 `//roost:listen` 监听 | wallet | `PlayerDao.Checkin`（同步） |
| [task](task/README.md) | 事件任务。每日、每周、永久任务和前置链，配置表，金币和道具奖励。别的模块的事件在同一事务内推进任务 | wallet。bag 等是联动 | `PlayerDao.Task`（同步） |
| [gacha](gacha/README.md) | 抽卡。配置概率与保底，支持十连。扣钱、发卡和请求去重在同一事务。另有不扣费的单抽入口，免费次数规则归工程 | wallet、bag | Gacha / GachaLedger |
| [idle](idle/README.md) | 离线收益。惰性结算，有时长上限、回拨处理与序号重放 | wallet | Idle |
| [purchase](purchase/README.md) | 充值发货。platform 验签与订单去重，Redis 顺序待发，Player 上是常量大小的游标。金币内置，道具与入场补发靠联动。渠道缺省拒绝 | wallet、托管的 platform。bag、enter 是联动 | `PlayerDao.Purchase`（只落库） |
| [cdkey](cdkey/README.md) | 兑换码。一码一次或一人一次，配置表，持久兑换意图，以稳定键发邮件 | mailbox。directory Mod 安装时代办 | Cdkey 的有限意图与回执 |
| [activity](activity/README.md) | 活动。共用 `activity.Component` 的五阶段状态机：一次性或日历循环、可信条件解锁、自定义流程、有界恢复。这个模块是个人宿主 | 无。configdata 和个人持久定时器由安装器接入 | `PlayerDao.Activity`（只落库） |
| [activity_world](activity_world/README.md) | 全服或服务器组的活动。权威 Entity 在独立服务里，带 ownership 恢复扫描 | activity | `ActivityWorldDao.ActivityWorld`（只落库） |
| [activity_alliance](activity_alliance/README.md) | 把活动挂到既有的联盟 Entity 上，扩展 alliance 的配置与 RPC | activity、alliance | `AllianceDao.ActivityAlliance`（只落库） |
| [gm](gm/README.md) | 运维命令。命令登记、必填操作者与备注、带码拒绝，复用 ops 的 `/admin`。功能模块经 `with/gm` 接入 | 无。需要 game 底座的 ops | 无 |
| [notice](notice/README.md) | 公告与跑马灯的可信入口，经 chat 的 `AnnounceWorld` 发布。不默认定时播放 | chat | 无 |

### 社交

| 模块 | 做什么 | 依赖 | 追加的状态 |
| --- | --- | --- | --- |
| [chat](chat/README.md) | 聊天。世界频道与一对一私聊的发送（`ChatSend`）、向在线玩家的推送（`ChatMessage`）、按序号翻历史（`ChatHistory`）、给服务端用的系统公告（`AnnounceWorld`）。消息经托管的 chat 服务存储，模块替换它默认拒绝一切的 collaborators | 无。业务服务要 `uses: [chat]`。玩家 TCP 接入安装时代办 | 无 |
| [mailbox](mailbox/README.md) | 邮件。分页列出自己的邮件（`MailboxList`）、领取附件（`MailboxClaim`）。经托管的 mail 服务按“预留 → 发放 → 确认”三步领取，Player 上的领取账本保证每封至多到账一次。附件是（种类、号、数量）：金币内置，别的种类由登记了校验（`game/modules/mailbox` 的 `RegisterType`）与发放方式（`RegisterMailboxGrant`）的功能提供。服务端发件用 `mailbox.SendTo`：一名玩家一封，附件先校验，幂等键必填 | wallet。业务服务要 `uses: [mail]` | `PlayerDao.MailboxLedger`（只落库） |
| [friends](friends/README.md) | 好友、申请与黑名单。双边动作在本进程的一笔事务里，申请与同意要求对方在线。拒绝申请和取消拉黑只改本人，对方离线时也能做 | 无 | Friends |
| [gift](gift/README.md) | 玩家送礼。按归属扣物与退款，幂等邮件投递，可查结果 | bag、mailbox、rehome | 共享 `PlayerDao.SagaReceipts` |
| [naming](naming/README.md) | 全服唯一名字。Directory 两阶段占名，结果未知时可恢复。接管 `ProfileRename` | profile。directory Mod 安装时代办 | Naming |
| [facebook](facebook/README.md) | 每名玩家一个伴生的共享 Remote 实体，号由玩家号推出。它是任何 game 都能投递的邀请收件箱，投递后广播告知玩家连着的 game 进程。换服不用搬 | remote_entity Mod，安装时代办 | FacebookDao（只落库） |
| [team](team/README.md) | 队伍。Remote 共享权威，七个 PB 请求和邀请推送。成员与 Player 引用在同一事务。邀请有界，经 facebook 投给任何 game 上的被邀请人 | facebook。remote_entity Mod 安装时代办 | TeamDao、`PlayerDao.Team`（只落库） |
| [alliance](alliance/README.md) | 联盟。独立的联盟服务是单写者，写走路由 RPC 和三个跨域 Saga，展示走 Mirror，换服后惰性校正 | bag。saga、Mirror 与 alliance 服务安装时代办 | AllianceDao、AllianceMemberDao、`PlayerDao.Alliance` / SagaReceipts |
| [quota_alliance](quota_alliance/README.md) | 把 quota 的限次组件挂在权威联盟上，全体成员共享。不在 Player 上复制联盟账本 | quota、alliance | `AllianceDao.QuotaAlliance`（不下发） |
| [leaderboard](leaderboard/README.md) | 排行榜。缺省一张全服总分榜。`LeaderboardTop` 查前 N 名连同自己的名次，缺省 10，至多 50。`LeaderboardMe` 只查自己的名次。提交分数用服务端函数 `leaderboard.Submit` / `SubmitSeason`：交的是当前总分的快照，只升不降，不带幂等键，不对客户端开放。榜名、周期、分数范围、一屏多长在业务服务配置的 `leaderboard` 段，榜的范围与周期的算法在 `game/modules/leaderboard/leaderboard_board.go` | 无。业务服务要 `uses: [rank]` | 无 |

### 房间与匹配

| 模块 | 做什么 | 依赖 | 追加的状态 |
| --- | --- | --- | --- |
| [room](room/README.md) | 房间。自带 Room Entity、DAO 与 lifecycle。1～64 席，加入、退出、房主交接、重连代际、关闭。服务端开房，客户端只能操作自己的当前连接。连接关了，房间自己把席位标成断线。在线状态不落库：重启后全部断线，成员重连恢复。玩法命令用 `Room().Authorize` 做身份围栏，检查代际、连接和在线 | 无。玩家 TCP 接入与 manager Mod 安装时代办，鉴权与启用配置仍归工程 | `RoomDao`（只落库，在线标记 `Online` 不落库，成员读 PB 快照） |
| [turn](turn/README.md) | 固定名单的顺序回合。命令序号与重放、持久超时，离线不追帧。PB 查询。没有默认的伤害和胜负规则 | room | `RoomDao.Turn` 与实体定时器节点（只落库） |
| [matchroom](matchroom/README.md) | 把 MatchID 幂等移交到 Room。固定准入名单，掉线保座 | room、Mongo | `RoomDao.Matchroom`、持久房号映射 |
| [matchmaking](matchmaking/README.md) | 匹配。单人或整队，按服分池。持久意图、取消竞态、结果补查、组队冻结 | team、matchroom、托管的 match | `PlayerDao.Matchmaking` |

### 场景与战斗

| 模块 | 做什么 | 依赖 | 追加的状态 |
| --- | --- | --- | --- |
| [actor](actor/README.md) | 共用的 Body：移动、定身与沉默、心跳、存档位置、提交后的位置通知。可以独立安装 | 无。heartbeat 安装时代办 | Player 的 Actor / ActorSaved |
| [scenespace](scenespace/README.md) | 普通地图的空间与视野。借用宿主的同步管理器，不自建会话或默认图 | 无 | 无 |
| [scene](scene/README.md) | 场景。多地图和分线、进出与排空、Block AOI、时间域、区域回调与幂等交互。自身视图和公开视图分离 | actor、scenespace | SceneDao、Player 的场景交互回执 |
| [monster](monster/README.md) | 怪物。正式的实体生命周期，在实体事务内直接决策巡逻与追击，死亡隐藏，同 ID 分代重生 | actor、scene | MonsterDao（运行时重建） |
| [terrain](terrain/README.md) | 可编辑地形。地形块、笔刷与建筑，玩家序号去重，从持久事实重建 View 与占位。单进程有界地图 | scene | TerrainChunk / TerrainBuilding、玩家编辑回执 |
| [combat](combat/README.md) | 双人同意的战斗。正式技能 Runtime 与 CombatDAO，Buff 与冷却恢复 | actor、attribute、skillbook | CombatDAO、Player 的公开投影与私有 checkpoint |
| [dungeon](dungeon/README.md) | 副本。正式 level 阶段推进、可信通关事件、领奖与赛季计数。客户端不能提交胜利 | profile | DungeonDao + LevelDAO、玩家领取账本 |
| [skillbook](skillbook/README.md) | 技能目录。服务启动时编译 `game/modules/skills/*.json`，编译失败拒绝起服。`SkillCatalog` 查询同一份目录，返回排序后的技能 ID 与 warning 数。默认带一个可编译的技能，工程修改 JSON 与 `CompileEnvironment` | 无 | 无（服务级只读目录） |
| [ai](ai/README.md) | 实体决策树选策，独立行为树跨拍执行。要显式接入，不接管 Monster 既有的 AI、心跳或动作 | 无。需要 Nest 和有 DAO 的 Player 示例宿主 | 私有决策游标、输入版本和期望执行策略 |
| [worldtbs](worldtbs/README.md) | 服务端大世界回合战斗。活跃战线、区域权威结算、并行计算。带连续野战与跨区增援的示例，不接管地图和时钟 | 无 | 使用宿主提供的 worldtbs 账本，不修改 Player 或地图的 DAO |
| [cellworld](cellworld/README.md) | 固定 Cell 分区、共享授权、持久出生目录与停机排空。自带玩家在格上的 CellPlayer 实体、分区状态映射与 Node 安装点。玩家的最小接入用 cellworld 配方，含怪物与完整邻近视野的接线看 game-demo | 无。需要 nest、redis、nats | `PlayerDao.CellworldBase`（恢复快照、死亡回执）。Player 的路由、快照、面板字段由业务按模块 README 声明 |
| [cellspace](cellspace/README.md) | 可选的两格玩家装配、区域和速度意图。新工程用 `-template game -recipe cellworld` 把它和登录、存档、进场组合起来 | cellworld、heartbeat | `CellPlayer` 由 cellworld 提供。区域不持久，不开分区不建化身 |

### 什么时候用 Saga

普通的商店购买、任务领奖在一笔 Player Nest 事务里完成，不用 Saga。充值到账用 purchase 的订单与补发游标。只有多个独立提交方必须协调和补偿的交易才用 Saga，例如 alliance 和 gift。本地多实体事务能覆盖的也不引入 Saga。

## 联动

两个模块都装着时，安装器会多写一组**联动文件**，把一方接到另一方留的接口上。不论先装哪个，都是在第二个装上的那一次写。`plan` 和 `add` 的输出里是 `glue <模块> with <另一个模块>`。

### 进入与登录

| 联动 | 做什么 |
| --- | --- |
| login + enter | 进入前检查：会话记的承载服不是本服，或者没有记，答 `login_elsewhere`，不加载也不创建 Player。用进服票据握手的会话先新建再进入：`EnterGame` 不代建，没建成答 `enter_need_create`。会话激活之后推 `EnterStatus`，本服不该服务的会话推完断开（`game/modules/login/login_enter.go`） |
| enter + profile | 角色名的规则在游戏服。新建请求 `EnterCreate` 的名字按档案模块的名字规则校验，不合规在建档之前被拒。没装 naming 时在新建的那笔事务里写进档案，装了 naming 时经它的唯一命名入口占名（`game/modules/login/enter_profile.go`） |
| profile + enter | 初次建档 1 级。不触发升级奖励，重进和冷加载不重置 |
| attribute + enter | 按初始等级建立基础属性和最终属性，同事务回滚 |
| portal + login | 入口给的握手票据（`EnterTicketPrefix` + 进服票据）交给 login 真实的认证器核对。入口为了不带 game 也能装而没有 import login，这组联动守住两边各写一份的 `enter:` 前缀。只有测试 `services/account/portal/portal_login_test.go` |
| portal + enter | 整条链路的场景：HTTP 登录 → 清单与推荐 → 进服票据 → 握手 → 游戏服告知要不要先新建 → 新建（角色名在游戏服）→ 进入，并核对入口给的地址与进入时认的是同一个承载服。还要 login 在场（`with.enter.requires`）。只有测试 `services/account/portal/portal_enter_test.go`，不加运行时代码 |
| servertime + enter | 玩家每次进入游戏时把服务器此刻的业务时间推给他（`game/controllers/servertime_enter.go`）。推送不成只记日志，不让登录失败 |
| rehome + enter | 进入前检查：正在换服答 `rehome_moving`，绑定在别的服答 `rehome_elsewhere` 并给出目标服。源服重启后在这里把停在半路的换服接着做完。进入之后做到达与意图对账（`game/controllers/rehome_enter.go`） |
| chat + enter | 玩家进入游戏时加进世界频道的在线名单（`game/modules/chat/chat_enter.go`） |
| mailbox + enter | 玩家进入游戏时把属于他的全服邮件合并进邮箱（`game/controllers/mailbox_enter.go`）。画像缺省取首次进入的时间。会话带着 account 的角色创建时间与区服时改用它们（读 `gameenter.Entered.Claims`） |
| purchase + enter | 进入游戏后有界拉取待发订单，离线到账不丢弃 |
| activity + enter | 持久创建锚点与进入对账，锁外恢复 pending |
| alliance + enter | 进入和重连后对账成员展示与 HomeSID，失败留到下次进入 |

### 换服

| 联动 | 做什么 |
| --- | --- |
| alliance + rehome | Saga 原生步骤按当前绑定准入：换服中等待，已换服改投 |
| matchmaking + rehome | 排队与换服双向互斥，结果未知时继续保持屏障 |
| team + rehome | 在队伍中拒绝换服。换服意图未清除前拒绝建队和入队 |
| mailbox + rehome | 换服离开前按旧范围追平并停用旧画像，失败或满箱未追平就中止。新服进入时按当前绑定拉取，失败后可在列表重试 |

### 资产、任务与活动

| 联动 | 做什么 |
| --- | --- |
| itemuse + reward | 每个箱子独立抽一次，合并清单入包。重试使用最近成交回执 |
| itemuse + profile | 经验道具在原 Player 事务里调用 AddExp。升级失败一起回滚 |
| unlock + profile | 在同一玩家事务内显式读取权威等级认证，不推断历史上首次达标的时间 |
| mailbox + bag | 道具附件：登记 `item` 这个附件种类，领取时道具进背包，与领取账本同一笔事务。背包拒绝时邮件保持未领（`game/modules/mailbox/mailbox_item.go`、`game/components/mailbox/mailbox_item.go`） |
| mailbox + profile | 升级与奖励快照写进同一条 WAL，消费者以 EffectID 发一封邮件。缺省不发奖 |
| purchase + bag | 付费道具在发货游标的同一笔事务里进入背包 |
| attribute + equipment | 穿卸同事务重算装备层与最终属性，加载时重建 |
| task + checkin | 签到成功时把每日任务“签到一次”推进一次，与签到同一笔事务（`game/components/task/task_checkin.go`） |
| task + wallet / shop / stamina / profile / dungeon | 首次消费、购买份数、消耗点数、提升等级数、副本领奖在原事务中推进任务 |
| task + bag | 道具奖励与任务领奖在同一笔事务 |
| task + leaderboard | rank 成功答复后独立推进。这是尽力通知，重放也会计数，不能用来发恰好一次的结算奖励 |
| shop + rules、stamina + rules | 统一导出商品目录、体力规则，两份快照互相独立 |
| activity + profile | 升级与条件解锁在同一 Player 事务 |
| activity + leaderboard | 活动实例分榜身份 |
| activity + mailbox | 结算发件使用稳定的期次与收件人键 |
| dungeon + leaderboard | 提交持久通关计数的快照。失败保留待补报标记 |

### 场景、战斗与运维

| 联动 | 做什么 |
| --- | --- |
| scene + chat | 同地图范围内的瞬时聊天：锁内取得收件人快照，锁外推送。不提供历史 |
| scene + profile / attribute / equipment | 各自显式登记公开字段，快照与增量都检查权限 |
| combat + scene / equipment | 公开战斗投影；真实换装对冻结输入的影响 |
| combat + skillbook | 编译目录与 digest resolver 共用，正式 Nest 施放定身与到期 |
| terrain + monster | 关图时清掉本图怪物。失败保留资源与事实供重试 |
| notice + gm | 运维命令统一登记，校验操作者与备注，执行前后审计 |
| wallet / bag / profile / mailbox / rehome + gm | 经 GM 审计入口调用模块正式的事务或服务入口 |

## 常见组合

| 目标 | 装什么 | 得到什么 |
| --- | --- | --- |
| 最小可玩 | `enter` 加需要的业务模块 | 登录后的第一条请求、客户端可见的状态和业务本身 |
| 完整登录链路 | 再装 `login portal`，连带 `account_auth` | 客户端从渠道身份经 HTTP 登录，拿区服清单与推荐，换进服票据。握手后由游戏服告知要不要先新建，新建（带角色名）之后进入游戏。入口在托管 account 的进程上监听 |
| 不带 game 的开房间工程（`-template lobby`） | 只装 `portal`，连带 `account_auth` | 客户端经 `/portal/login` 带 `game` 拿游戏账号 token 去大厅，`/portal/game-token` 同样可用。这种工程区服清单为空，`/portal/enter` 答 account 的 `560104` |

`-template game-demo` 装的是 enter、chat、leaderboard、bag、profile、mailbox、skillbook、rehome、attribute、equipment、gm、purchase、team、alliance、login、portal、servertime、room、turn、matchroom、matchmaking、gift、scenespace，以及它们的依赖。登录这一块，demo 没有带自己的认证器和 account collaborators，只动了模块留给工程的地方：

- 渠道入口 `login_channels.go` 换成 demo 渠道。
- 经 `registerCommand` 给 `cmd/accountctl` 多登记了四个命令。
- 覆盖 enter 域的两个端点，让“加载 Player 之前先核对归属、接入驻留表”在 `EnterGame` 与 `EnterCreate` 上都成立。

细节见 [demo 的说明](../demo/WALKTHROUGH.md) 里“登录：入口 → 握手 → 先新建 → 进入”一节。

## 安装模块

### 命令

| 命令 | 作用 |
| --- | --- |
| `roost module list` | 列出全部模块。在工程目录里执行时用 `*` 标出已装的，不在工程里也能用 |
| `roost module plan <模块…>` | 只预览：依赖、前置命令、追加的字段、分配的号、写入的文件、联动 |
| `roost module add <模块…>` | 安装，连同依赖，并运行生成器。已装的模块跳过 |
| `roost module verify [模块…]` | 跑模块自带的场景，再跑 `go build ./...`、`go vet ./...`、`roost id check`、`roost generate --check`。不写模块名时验全部已装模块 |

| 选项 | 作用 |
| --- | --- |
| `--json` | 机器可读的输出，四个子命令都支持。`plan` 与 `add` 输出同一个结构，`applied` 区分是否已执行 |
| `--service <name>` | 工程里有多个运行 Nest 的业务服务时，指定装进哪一个 |
| `--no-self-sync` | 不替模块打开 `access.player.self_sync`。工程自己跑 entitysync Manager 时用 |
| `--root <dir>` | 工程目录，缺省是当前目录 |

### 托管的框架服务

`-template game` 缺省不托管任何框架服务，只在用到时才加。模块的 `needs.uses` 与 `runtime.framework` 用到、工程还没有的托管服务，由安装器在同一个安装事务里声明：

- 写下 `services.<name>.framework: <name>`，并加进业务服务的 `uses`。
- 它的配置、部署、协作者文件随安装最后的 project sync 生成。
- 业务服务的配置补上 ClientMod 要的段。match、activity 还要 etcd。
- 入口在托管服务上的模块要的可代办 Mod，例如 portal 的 `web`，直接写进这次新声明的服务。

`plan` 的输出里是 `framework service <name>: will declare`，JSON 里是 `framework_services`。安装失败时这些声明一起撤销。

### 让客户端收到状态

标了同步的状态，要打开玩家自身视图，客户端才收得到。清单里写了 `access.self_sync: true` 的模块安装时会代办，enter 就是其中一个。工程里没有这样的模块时自己做三步：

```sh
roost add transport tcp
# 在 roost.yaml 的 access.player 下加一行 self_sync: true
roost project sync
```

完整步骤在 skill 的[按需求组合](../docs/agent-skills/roost-genre/references/compose.md)附录 A6“让客户端看到状态”。

### 模块库里没有的功能

用 `roost add entity / component / dao / handler / protocol / endpoint` 手写。可以照着已装模块的文件写。

## 安装过程

`roost module add` 按下面的顺序做。第 2～6 步任何一步失败，模块写过的业务文件与 `roost.yaml` 恢复原样。

1. 补前置骨架。缺少的 configdata、heartbeat、directory、remote_entity、remote_mirror、saga、web、manager Mod 用正式的 `add mod` 代办。attribute feature 由模块启用并 `project sync`。实体还没有主 DAO 时执行 `roost add dao <Entity> --entity <Entity>`。模块有协议而工程还没有玩家接入时执行 `roost add access player --service <service>`。
2. 写模块文件与自带实体。先写模板。`entities` 声明的实体分配实体号，由模块提供 Entity 与 DAO，安装器补 lifecycle。已有实体、DAO 或 lifecycle 的标准落点被占用时拒绝安装，不接管业务文件。
3. 追加状态。把模块的状态字段追加到实体主 DAO 的末尾，类型是模块自带的嵌套结构体（`db/def/<module>.go`）。
4. 接组件与附加 DAO。把模块组件接到实体上。`daos: [{field: combatState, type: CombatDAO, tag: combat_state}]` 追加独立 DAO 的聚合声明，复用同一份实例的加载、事务与恢复。字段或集合被占用时拒绝。`sync_packer` 只接明确的模块视图工厂，已有业务 packer 时拒绝覆盖。之后写联动文件。
5. 记录。在 `roost.yaml` 的 `modules.<name>` 记下这个模块拥有的文件、字段、分配到的号、目标 `service`、`requires`，以及可选的 `runtime`、`config` 和登记的 `managers`。
6. 生成。运行全部生成器。自带实体时同时刷新 owner、handler、shutdown 接线。有 `runtime` 时生成服务适配层。自身同步在 packer、附加 DAO 与模块文件全部就位后开启，并在同一暂存树补齐推送协议。全部生成物与需要刷新的配置一起暂存、提交，失败不会留下半套接线。

联动文件在第 4 步之后写。这次装的模块与工程里已有的模块，或者同一次装的模块，凑成一对且这一对有联动时，把联动文件写进工程。归属记在拥有它的模块的 `with` 下。两个早已装好的模块之间默认不补写；在命令里同时点名这一对（`roost module add task bag`）时，缺登记或缺文件的这组联动会补写回来，已在的联动文件内容不同照样拒绝。

模块可以用 `services` 声明独占的新业务服务。新服务的模板、开发与生产示例配置、Kubernetes Secret 示例的修改都纳入安装失败的回滚。

已安装的模块不再处理，重复执行没有变化。

## 从配方创建工程

配方是一组模块加上一点规则文件，在新建工程时一次装好。

```sh
roost project new mygame -module example.com/studio/mygame -recipe casual
roost project new arena -module example.com/studio/arena -recipe turn-pvp
```

| 配方 | 装的模块（另加它们的依赖） | 托管的框架服务 | 附带的规则 |
| --- | --- | --- | --- |
| `casual` | enter、wallet、checkin、task、stamina、shop、bag、mailbox、login、portal、servertime | account（login、portal 用）、mail（mailbox 用） | 新玩家 100 金币，写在 `game/entities/player/recipe_first_enter.go` |
| `turn-pvp` | enter、profile、room、turn、leaderboard、matchmaking、login、portal、servertime。依赖里有 team、matchroom | account、match（matchmaking 用）、rank（leaderboard 用） | 客户端流程 MatchEnqueue → MatchStatus → RoomJoin → TurnStart → TurnEnd |
| `cellworld` | enter、login、portal、cellspace。依赖里有 cellworld | account | 固定两格大世界的最小玩家接入：Base、Cell、入场、跨格、重连。不带战斗、怪物和场景玩法 |

配方以 `game` 模板为底，复用同一个模块安装器、自动联动、ID 分配和自身同步。可以用 `-services arena` 指定业务服务名。托管的框架服务只带模块用到的，要别的加 `-framework`。所有文件在新工程的暂存树里完成，失败不留下半个目标工程。

建好之后：

- 工程根目录的 `RECIPE.md` 写着操作顺序和边界。
- 规则文件归业务所有，后续 sync 不覆盖。
- 已装的模块照常用 `roost module list / verify` 管理。
- 登录用 login 模块的认证器，支持进服票据与 session 令牌。承载服不对或正在迁移时，在进入前带码拒绝。账号票据与角色号由 account 和 Redis 提供，角色名与建档归 game。
- 开发 TCP 已开启。account 的开发配置带 `login.dev_token: dev-recipe-local` 和本机的区服地址。

### 改新玩家的初始发放

`casual` 的新手金币是这样发的：Player 上带 `//roost:listen priority=30` 的 `OnEnterFirst` 监听首次初始化事件 `event.EnterFirst`，在建档那笔事务里发放。重复进入不再发。提交失败时余额与初始化标记一起回滚。

`event.EnterFirst` 由 `game/modules/login/enter_first.go` 的 `GrantFirstEnter` 在工程自己的 `firstEnter` 之后发布，监听执行完才写初始化标记。监听在同一把 Player 锁内执行，所以只改该玩家的 DAO，不做 I/O，不发消息。失败就返回错误，交给 Nest 整笔回滚。

事务外的进入钩子是另一个东西：`game/modules/login.OnEntered` 失败只记日志。要和建档一起成功或回滚的发放，用 `event.EnterFirst`。

### 跑配方的测试

```sh
GOWORK=off go test -count=1 -run '^TestRecipe' -timeout 15m ./codegen/internal/roost
```

它用自定义的 module 和 service 名生成工程，跑配方场景，再做模块 verify、build、vet 与漂移检查。场景走真实 TCP、Robot 传输、PB 与 Nest。

## 写一个模块

### 目录结构

```
modules/<name>/
  module.yaml               清单
  files/<工程内路径>.tmpl     模板，按安装后的真实路径存放
  with/<另一个模块>/<工程内路径>.tmpl   联动文件，两个模块都装着时才写
```

### 从真实工程搬成模板

最省事的做法是先在一个真实工程里把功能手写出来、跑通，再搬成模板。

1. `roost project new demo -module example.com/demo -template game --skip-deps`，再用 `go mod edit -replace` 指向本仓库。
2. 用 `roost add component / protocol / errcode` 和手写把功能做完，`roost generate`，写场景测试并跑通。
3. 把业务文件拷到 `modules/<name>/files/`，加 `.tmpl` 后缀。把 module 路径换成 `{{MODULE}}`，把号换成 `{{ID:...}}`。
4. 写 `module.yaml`。
5. 在全新工程上 `roost module add <name>` 与 `roost module verify`。再和别的模块一起装一遍。

### 清单 module.yaml

wallet 的清单是一个完整的小例子：

```yaml
name: wallet
summary: 玩家货币：余额、按业务键幂等的加减、消费协议
requires: []
conflicts: []
needs:
  mods: [nest]
  features: [protocol, entity, dao, errcode]
entity: Player
state:
  - field: Wallet
    type: WalletState
    store: wallet
    dao: persist,sync
    comment: Wallet 是货币模块给玩家本人看的状态（余额），随同步下发。
  - field: WalletLedger
    type: WalletLedger
    store: wallet_ledger
    dao: nosync
    comment: WalletLedger 是货币模块的去重窗口（最近若干次带业务键的加减的结果），只落库、不下发。
component: Wallet
component_package: game/components/wallet
protocols: [WalletSpend]
errcodes: [wallet_short, wallet_invalid, wallet_conflict, wallet_overflow]
verify:
  packages: [./game/handler]
  run: ^TestWallet
  pass: 17
with:
  gm:
    summary: 经 GM 审计入口调用本模块正式事务或服务入口
    verify:
      packages: [./game/modules/gm]
      run: ^TestWithWalletGM
      pass: 4
```

全部的键如下。未知的键在加载清单时被拒绝。

| 键 | 含义 |
| --- | --- |
| `name` | 模块名，与目录名相同 |
| `summary` | 一句话说明 |
| `requires` | 要先装的模块 |
| `conflicts` | 不能同装的模块 |
| `needs.mods` | 业务服务必须有的 Mod。写了 `runtime.framework` 时，指托管那个框架服务的服务必须有的 Mod |
| `needs.features` | 工程要开的特性，例如 `protocol`、`entity`、`dao`、`errcode`、`config` |
| `needs.uses` | 业务服务必须 `uses` 的托管框架服务，例如 rank、mail。工程没有时安装器声明并接上 |
| `needs.uses_rpcs` | 模块新增的业务 RPC，安装器接到目标业务服务 |
| `entity` | 状态与组件挂在哪个实体上，例如 `Player` |
| `entities` | 模块自带的实体名。与 `entity` 含义不同，见[自带实体](#自带实体) |
| `state` | 追加到主 DAO 末尾的顶层字段。每项有 `field`（以模块名开头）、`type`（模块在 `db/def` 里定义的嵌套结构体）、`store`（存储键，以模块名开头，发布后不要改）、`dao`、`comment`（写进 DAO 定义的注释） |
| `daos` | 接到实体上的独立 DAO。每项有 `field`、`type`、`tag` |
| `component` | 挂在实体上的组件名 |
| `component_package` | 组件所在的包，例如 `game/components/wallet` |
| `components` | 自带实体的其他组件名，安装时分配类型号 |
| `sync_packer` | 模块自带的视图打包器工厂 |
| `services` | 模块独占的新业务服务。每项有 `mods`、`rpcs`、`entities`、`managers`。已有同名服务时拒绝接管。写 `existing: true` 时只给已存在的服务追加 Mod、RPC 和缺少的配置段，不能接管实体所有权，也不覆盖 `service.go` |
| `sagas` | Saga 定义。每项有 `name`、`steps`、`routed`、`receipts`。定义与实体回执原子安装，业务由 runtime 提供 |
| `runtime` | 服务级启动入口：`package`、`start`，可选 `framework`。见[服务级启动与停机](#服务级启动与停机) |
| `config` | 模块的配置结构体：`package`、`type`，可选 `use`。见[模块的配置：config](#模块的配置config) |
| `managers` | 后台 manager 的构造函数名。跑在模块声明的别的服务里的，写在 `services.<服务>.managers`。见[后台循环：manager](#后台循环manager) |
| `timer_types` | 实体内的持久定时器类型名，例如 turn 的 `[TurnDeadline]`。见[持久定时器](#持久定时器) |
| `protocols` | 模板里 `{{ID:protocol:<name>}}` 用到的名字 |
| `errcodes` | 模板里 `{{ID:errcode:<name>}}` 用到的名字 |
| `access.transport` | 写 `tcp` 时，工程没有玩家 TCP 接入就先执行 `roost add transport tcp` |
| `access.self_sync` | 写 `true` 时打开 `access.player.self_sync`，标了 sync 的字段推给玩家本人 |
| `replaces` | 要接管的生成桩，必须也在 `files/` 里。见[接管生成桩：replaces](#接管生成桩replaces) |
| `next` | 安装后提示，安装器不执行。见[安装后提示：next](#安装后提示next) |
| `with.<另一个模块>` | 一组联动：`summary`，可选 `requires` 和 `verify`。见[联动文件：with](#联动文件with) |
| `verify` | 验收口径：在 `packages` 里跑名字匹配 `run` 的用例，恰好 `pass` 条通过、零跳过 |

`files` 不写在清单里，由 `files/` 目录读出。清单与模板必须对得上：模板用到的每个 `{{ID:...}}` 都要声明，声明的每个名字都要用到。

### 模板占位

| 占位 | 替换成 |
| --- | --- |
| `{{MODULE}}` | 工程的 Go module 路径 |
| `{{PROJECT}}` | 工程名 |
| `{{GAME_SERVICE}}`、`{{GAME_SERVICE_PKG}}` | 模块装进的业务服务名与它的 Go 包名 |
| `{{ID:entity:<name>}}`、`{{ID:protocol:<name>}}`、`{{ID:errcode:<name>}}`、`{{ID:component:<name>}}` | 安装时从 `roost.yaml` 的 `ids` 段分配的号 |
| `{{ID:timer:<name>}}` | 实体内持久定时器类型号，写入 `timers.<entity>.types` |
| `{{TIMER_COMPONENT}}` | 实际定时器组件的 PascalCase 名 |

### 自带实体

`entities: [Room]` 声明模块拥有的实体。`entity: Room` 表示组件和追加状态的挂靠目标。两者含义不同，可以同时写。

每个自带实体必须有两个模板：`files/game/entities/<snake>/entity.go.tmpl` 与 `files/db/def/<snake>.go.tmpl`。实体号用 `{{ID:entity:Room}}`，所属服务用 `{{GAME_SERVICE}}`。

实体包的 `lifecycle_gen.go`（`<包>.LifecycleFromRegistry`）由 `roost generate` 产出。模板不要带 lifecycle 文件，`files` 也不能列 `lifecycle_gen.go`。

实体、DAO、lifecycle 都记入归属清单，在模块安装的回滚边界内。实体号和别的号一样按最小空号分配：扫描已有代码与安装记录，已分配的号不回收。

依赖模块可以通过 `requires` 使用先安装的实体。它要追加状态时，仍然声明自己的 `entity`、`state`、`component`。

安装器在生成暂存区先同步服务归属，再生成全部接口。失败时 bootstrap、相关 shutdown 配置、模块源码和清单一并回退。普通 `roost generate` 的行为不变，手工修改实体归属仍然要 `project sync`。

第一个这样写的是 [room](room/README.md)。scene、monster、dungeon、terrain、team、alliance 等模块也自带实体。

### 服务级启动与停机

需要服务级资源的模块在 `module.yaml` 里声明入口：

```yaml
runtime:
  package: game/modules/skillbook
  start: Start
```

工程内的入口是 `func Start(*app.Registry) (func(context.Context) error, error)`。返回的停止函数可以是 nil。启动失败但已经有部分资源时，也要返回对应的停止函数。

启动顺序：

- 入口在全部框架 Mod 启动之后、业务 `Service.Init` 之前运行，可以发布 Registry 能力。
- 模块按名称稳定遍历，`requires` 列出的依赖先启动。
- 停机时业务先停，再按反向顺序停模块。
- 模块启动时不能依赖业务 `Service.Init` 才发布的能力。
- 协议控制器由 `access.player Provide` 提前构造，构造时不能要求模块 Start 才发布的 runtime。做法是保存 Registry，在请求时查能力，就绪前明确拒绝。
- 模块测试按同样的构造和启动顺序写。

安装器根据 `roost.yaml` 生成 `internal/service/<service>/modules_gen.go`，bootstrap 用 `NewWithModules()` 构造适配层。适配层嵌入实际的 `*Service`，保留配置声明、Nest 接线等可选接口，不改业务的 `service.go`。`project sync` 与 `generate` 会重写适配层，模块业务文件仍归工程。

停机行为：

- App 在 Init 失败后调用 Shutdown。适配层只清理已经启动（包括部分启动失败）且提供了停止函数的模块。业务 Init 被调用后即纳入清理。
- 停止函数必须等到真实退出，并遵守 ctx。
- 停止函数返回错误时，不再继续关闭它的依赖，保留回调。再次 Shutdown 从未完成处继续，不重复关闭已经成功退出的模块。
- 模块停止与业务服务共用停机时间预算，不自动增加超时时间。

入口要跑在托管的框架服务的进程里时，加一行 `framework`。登录入口 portal 就跑在 account 的进程里：

```yaml
runtime:
  package: services/account/portal
  start: Start
  framework: account         # roost.yaml 里 services.<名字>.framework 的取值
```

这时安装器不动业务服务的 `modules_gen.go`。bootstrap 在托管那个框架服务的 Mod 列表末尾加一个 `wiring/modulehost` 的 Mod：

```go
kitmodulehost.NewMod("account", …, kitmodulehost.Module{Name: "portal", Start: portalModule.Start})
```

它在全部 Mod 启动之后、`Service.Init` 之前调入口，停机按反序。另外几点：

- 清单的 `needs.mods` 这时是对那个托管服务的要求。portal 的 `web` 加在 account 上，开发端口取 8080 加它的端口块号。
- 模块的文件仍按落点写进工程，安装记录的 `service` 仍是业务服务。
- 工程里没有托管那个框架服务的服务时，安装器在同一次安装里声明它，名字与种类相同，带上 `needs.mods` 里可代办的 Mod。

### 模块的配置：config

模块的规则数写成配置，不写成代码常量。每级经验、体力上限、榜名与周期、账本宽限、区服地址都属于这一类。

清单用 `config:` 指出模块包里一个带 `config` tag 的结构体。写法与 Mod 的配置声明相同，用的是 `framework/app` 的 `SchemaOf` / `LoadConfig`。

```yaml
config:
  package: game/components/profile
  type: Config
  use: UseConfig
```

| 键 | 含义 |
| --- | --- |
| `package` | 结构体所在的包。必须是本模块 `files/` 里的 `game/components/<包>` 或 `game/modules/<包>`。入口在托管服务上的模块用 `services/<框架服务>/<包>` |
| `type` | 带 config tag 的导出结构体。跨键规则写在它的 `ValidateConfig` |
| `use` | 同包的 `func(Config)`，进程启动时接收装载好的值。不写时只声明，模块在入口里自己读 |

```go
type Config struct {
	ExpPerLevel int64 `config:"profile.exp_per_level" default:"100" min:"1" example:"100" help:"每升一级需要的经验"`
}

var currentConfig modulehost.Value[Config] // wiring/modulehost：零值可用，没装载过时读到声明的缺省值

func UseConfig(value Config) { currentConfig.Use(value) }
func CurrentConfig() Config  { return currentConfig.Get() }
```

规则只在这个结构体里声明一次，之后有三件事自动发生。

安装器写配置。它从模板读出结构体的 tag，不编译。所以结构体和它用到的同包类型要写在能按 Go 解析的模板里，占位只放在字符串里。标了 `example` 的键会写进模块所在进程的开发配置、生产示例与 k8s Secret 示例。已有同名顶层段的文件不动。`roost module plan` 列出声明的键，JSON 里是 `config_keys`。

bootstrap 把它接进 App 的配置声明，交给 `wiring/modulehost` 的 Mod：

- 入口在托管服务上的模块，用装入口的那个 Mod：`kitmodulehost.Module{…, Config: kitmodulehost.ConfigOf[portalModule.Config](nil)}`。
- 装在业务服务上的模块，bootstrap 给这个服务加一个只带配置的 Mod，按模块名排序：`kitmodulehost.NewMod("game", "", kitmodulehost.Module{Name: "profile", Config: kitmodulehost.ConfigOf[profileConfig.Config](profileConfig.UseConfig)}, …)`。

于是 `--print-config`、`--print-config-schema`、`go run ./cmd/<服务> --check-config`、`roost config check` 与 doctor 都按它检查。键的类型、范围、枚举在键检查里。`ValidateConfig` 在 App 的跨 Mod 检查里（`app.ModConfigCrossChecker`），错误会点名键。`roost config check` 对模块的键和业务服务自己声明的键一样，经编译出的进程判断，退出码 3。

进程启动时装载一次。这个 Mod 的 Init 在本服务任何 Mod Start 之前，按声明解码一次，经 `use` 交给模块。模块代码只从 `CurrentConfig()` 读。没有装载过的进程读到声明的缺省值，模块场景测试和工具都是这种情况，所以模块场景按缺省值写。测试要换配置时用 `UseConfig`，结束时换回旧值。

配置装在模块入口所在的进程：

- 写了 `runtime.framework` 的模块，结构体必须在 `services/<那个服务>/` 下。
- 其余的在 `game/` 下，装进模块的业务服务。业务服务因此多一个 Mod，停机预算（`shutdown.total_timeout`、部署的宽限期）多算一份 Mod 的保底，安装时一并刷新。

现在用它的模块：profile（`profile.*`）、stamina（`stamina.*`）、leaderboard（`leaderboard.*`）、mailbox（`mailbox.*`）、portal（`portal.servers` / `portal.services`，只声明，入口在 Start 里读）。

### 后台循环：manager

不在 `runtime:` 里的后台循环做成 **manager**，例如会话激活后的后台告知、换服受理之后的后台步骤。代码写在 `files/game/managers/` 下，`package managers`，再在清单里列出构造函数名：

```yaml
needs:
  mods: [manager]            # 必须写：服务没有 manager Mod 时安装器代办 roost add mod manager
managers: [NewLoginNotices]  # func() app.IManager，定义在 files/game/managers/ 下的模板里
```

安装器把 `NewLoginNotices(),` 加到 `game/managers/managers.go` 的 `Managers()` 列表末尾，已经有了就不再加。`roost.yaml` 的 `modules.<name>.managers` 记下它。之后由 manager Mod 统一启停：依赖先启（`app.ManagerDependencyProvider`），停机反序，停机时带着期限调 `StopWithContext`。

manager 要做到两点：

- Start 里建好要用的东西，并以能力名发布到 Registry。调用方用到时按能力名取，取不到就明确拒绝或丢弃，不自己另起协程。
- Stop 不再接新的工作，取消在途工作的 ctx，在期限内等它们返回。期限先到时返回期限的错误，ManagerMod 会用新期限再停。不能无限等。

启停先后：

- manager Mod 排在 Nest、Remote（含预加载）、DataEngine（含预加载）、Redis、NATS、Saga、心跳这些基础 Mod 之后启动、之前停止。这是 `wiring/manager` 的 `OptionalDependsOn` 定的，服务没装的不算。所以 manager 排空在途工作时，它用的依赖都还在。
- 排空超期时 ManagerMod 返回期限错误，App 不再停这些依赖，也不释放单实例锁。
- 玩家接入的 Mod 在 manager Mod 之后启动、之前停止。
- Start 时 World 还不存在，见 `managers.go` 的注释。

后台工作什么时候能开始，manager 往往不知道。它可能要等 Service.Init 建好场景、装好心跳，或者等某个 RPC Mod 建完档。这时 manager 只在 Start 里发布一个“宿主”，工作的发起方在自己的就绪点把工作交给它。取不到宿主就拒绝，不自己起协程。协程从此归 manager，停机由 manager 收。现有三处用法：

| 模块 | 交接方式 |
| --- | --- |
| rehome | 换服的 Driver 把后台步骤交给 `Background` |
| activity_world、activity_alliance | RPC Mod 建完档、注册完 handler 后，把恢复扫描交给 `activity.ScanHost` |
| cellworld | 服务在心跳装好之后 `Runtime.Start`，把 Node 交给 `cellworldhost.Host`。服务仍在 Shutdown 里先停 Node，manager 兜底排空服务没停下的 |

后台循环必须跑在模块声明的另一个业务服务里时，写在那个服务的声明下。恢复扫描就是这样，它扫的是那个服务进程拥有的 Remote 实体：

```yaml
services:
  activity_world:
    mods: [configdata, dataengine, etcd, manager, mongo, nats, nest, redis, remote_entity]   # 必须带 manager
    managers: [NewWorldActivityScan]   # 代码同样在 files/game/managers/ 下
```

安装器把 `gamemanagers.NewWorldActivityScan(),` 加到 `internal/service/activity_world/managers.go` 的 `Managers()` 列表末尾，并补上 `import gamemanagers "<module>/game/managers"`。文件还没有时按生成器的样子先建出来，之后的生成不再覆盖。`roost.yaml` 记在 `modules.<name>.service_managers`。

新增后台消费者还要按 App 的输入关闭契约登记 ingress，不能用取消 context 代替排空。

现在用它的模块：

| 模块 | manager | 跑在哪 |
| --- | --- | --- |
| login | `NewLoginNotices`、`NewLoginPresence` | 模块装进的业务服务 |
| rehome | `NewRehomeBackground` | 模块装进的业务服务 |
| room | `NewRoomPresence` | 模块装进的业务服务 |
| cellworld | `NewCellWorldHost` | 模块装进的业务服务 |
| activity_world | `NewWorldActivityScan` | activity_world 服务 |
| activity_alliance | `NewAllianceActivityScan` | alliance 服务 |

### 模块装在哪个服务

模块的玩家侧只安装到一个业务服务，依赖属于同一个服务。模块也可以声明自己独占的新业务服务，alliance 就是。跨进程调用走框架 RPC，它不是模块的启动依赖。

工程没有运行 Nest 的业务服务时（`-template lobby`），只有不需要业务服务的模块能装。条件是：不带实体、状态、协议、manager、saga、新服务、玩家接入，没有 `game/` 下的文件，入口若有必须在托管服务上。现在满足的是 account_auth 和 portal。这时安装记录的 `service` 为空，`needs.uses` 的意思变成“工程必须已经托管这个框架服务”。工程后来有了业务服务，又装了依赖它的模块，这条记录照样成立。

### 持久定时器

清单写 `timer_types: [TurnDeadline]`，同时声明 `entity` 与 `component`。模板用 `{{ID:timer:TurnDeadline}}` 定义显式的 int32 常量。

安装器复用已有的实体定时器，缺失时补同一套组件、DAO 节点与 bootstrap 驱动。模板里的 `{{TIMER_COMPONENT}}` 是实际定时器组件的 PascalCase 名，所以支持工程自定义的组件名。

模块在实际定时器组件上实现 `register<模块组件>Timers(*entitytimer.Handlers)`。安装器按语法树把调用追加到业务登记函数里。它只认直接的顺序登记，不在未知控制流之后插代码。写登记函数时注意：

- 构造阶段只绑定定时器组件的方法，真正触发时再找其他组件。不能依赖组件构造顺序。
- 不要把登记表交给外部函数，也不要缓存起来之后再登记。本包里显式接收 `*entitytimer.Handlers` 的登记方法可以互相调用。

类型号按实体分配，从 1 起，避开已有的 int32 常量、静态 Register 实参、`timers.<entity>.types` 和已安装记录。新组件的示例占 1。无法静态确定时拒绝安装。已分配的号不回收，作用域写入 `modules.<module>.timer_entity`。归属与 types 不一致时清单校验失败。普通的 `roost id next` 不分配 timer 类型。

这一步属于模块安装事务：类型号、DAO 与 Entity 的改写、业务回调登记、生成接线一起回滚。`plan --json` 的 `timer` 列出作用域、复用还是新建、最终的定时器定义。turn 和 activity 在用它，用法与边界见 [turn](turn/README.md)。

### 接管生成桩：replaces

有些文件由生成器建一次，默认拒绝一切，留给工程实现。`replaces` 让模块接管这种文件。安装器认识两种：

| 生成桩 | 路径 |
| --- | --- |
| 托管服务的协作者 | `services/<name>/collaborators.go` |
| 玩家 TCP 的鉴权桩 | `internal/access/player/tcp/auth.go` |

只有它仍是没改过的生成桩时才替换。工程还没有 TCP 接入时，鉴权桩由前置命令先生成，随即被替换，`plan` 照样列出。chat 模块用它接管 chat 服务的协作者。

替换后的文件里不要再出现 `is not configured` 这句话。`project doctor` 靠它判断文件“还是拒绝桩”。

### 安装后提示：next

`next` 写装完马上要做、而安装器不代办的那几步，例如 `roost config enable player-tcp`。

- 每条一行，至多 8 条，每条至多 240 个字符。
- 只替换工程名字占位，不能带 `{{ID:...}}`。
- `roost module plan / add` 把它们打印成 `todo:` 行，JSON 里是 `modules[].next`。
- 安装器从不执行它们。已装的模块不再提示。

完整的说明仍写在模块的 README 里。

模块可以带 `cmd/<名字>/` 下的命令，例如 login 的 `cmd/accountctl`。它和别的模板一样按落点安装。

### 联动文件：with

联动文件放在 `modules/<name>/with/<另一个模块>/<工程内路径>.tmpl`，两个模块都装着时才写进工程。清单里这样声明：

```yaml
with:
  enter:
    summary: 玩家进入游戏时加进世界频道的在线名单
    requires: []                   # 这组联动另外还要装着的模块，可以不写
    verify:                        # 可以不写
      packages: [./game/modules/chat]
      run: ^TestWithChatEnter      # 必须以 ^TestWith<本模块> 开头
      pass: 2
```

`requires` 用于三方联动。例如 portal 的 `with.enter` 还要 login，这组文件在最后一个模块装上时写。

联动接到对方留的两种接口上。

第一种是**实体事件**，在事务之内。对方在同一个实体上 `Publish(event.X{...})`，联动文件在本模块自己的组件包里写一个带 `//roost:listen [priority=N]` 的方法 `On<X>(ev event.X) error`。例如 task 的 `with/checkin/game/components/task/task_checkin.go` 监听 `event.CheckinClaimed`。`roost generate` 把它登记到挂这个组件的实体上。监听与对方的写入在同一笔事务里，返回错误会让对方那一次操作整笔回滚。拦截类事件（`event.TeamJoining`、`event.RoomJoining` 等）的监听只读，返回带码错误表示拒绝。写新联动时先找对方 `game/event/<模块>.go` 里现成的事件，不要再写登记表。契约见 [Nest 与实体](../docs/framework/guide/02-nest-entity.md)的“实体事件”一节。

第二种是**登记函数**，用于事务之外，或者对方要的是一个扩展提供方。对方提供登记函数，联动文件在本模块自己的包里用 `init` 登记。

| 登记点 | 所属模块 | 行为 |
| --- | --- | --- |
| `game/modules/login.OnEntered` | enter | 事务外。失败只记日志 |
| `OnEntering` | enter | 事务外。返回错误就否决这次进入，所以要返回带码错误 |
| `OnApplying` / `OnLeaving` / `OnArrived` | rehome | 事务外 |
| `OnSubmitted` | leaderboard | 事务外 |
| `RegisterMailboxGrant` | mailbox | 扩展提供方：一种附件怎么发 |
| `OnAttributeGear` | attribute | 扩展提供方 |
| `OnActor` | actor | 扩展提供方 |

事务外的登记点放在不依赖任何 controller 与实体的小包里。一个登记点分成“纯函数的一半”与“实体上的一半”时，两处都要登记。mailbox 的附件种类就是这样：校验在 `game/modules/mailbox`，发放在组件包。

联动文件的规则：

- 联动文件归写它的模块所有，放在这个模块自己的包里，只 import 对方的登记点包或 `game/event`。对方不认识它。
- 登记点只在 `init` 里登记，之后只读。这是“不用进程级全局变量”的唯一例外，和组件工厂的登记同理。登记点的包不 import controller 与实体包，所以谁都能 import 它而不成环。
- 联动文件只能用模块已声明的号，不能申请新号，不能加状态字段。它可能在模块装好很久之后才写进工程。
- 联动自带的场景以 `TestWith<本模块>` 开头，单独计数，`roost module verify` 里显示为 `<模块>+<另一个模块>`。两个模块各自的场景数不随对方装没装而变。
- 整个模块库里不能有两处写同一个落点，目录校验会拒绝。

### 必须遵守的约定

#### 缺省行为

模块可以做全、做复杂，但简单用法必须照样能用。game-demo 里有的能力，例如查配置表、分赛季、一次请求带回多样数据，可以做进模块，不为了“简单”砍功能。全新的 `-template game` 工程不做任何配置直接 `roost module add <模块>`，缺省就要能工作、验收全绿。复杂能力在此之上填数据或打开。

判断一个功能放不放进模块，看放进去之后，不用它的简单工程会不会被迫多做事。不会，就放进模块。

工程要改的规则与数据放进归工程所有的业务文件，或者模块自带的配置表。逻辑文件不带规则。

#### 文件放在哪

| 内容 | 落点 |
| --- | --- |
| 状态结构体 | `db/def/<module>.go` |
| 错误码 | `internal/errors/<module>.go` |
| Nest handler | `game/handler/<module>_<handler>.go`，一个 handler 一个文件 |
| 协议 | `protocol/def/<module>_<protocol>.go`，一个协议一个文件 |
| 组件 | `game/components/<module>/`，主文件与包同名，例如 `bag/bag.go` |
| controller | `game/controllers/<module>.go`，测试在 `<module>_test.go` |
| 联动的 controller | `with/<对方>/game/controllers/<module>_<对方>.go`，测试在 `<module>_<对方>_test.go` |
| 事件定义 | `game/event/<module>.go` |
| 模块自己的包：入口、规则、钩子登记表、服务级 runtime | `game/modules/<包>/`，子包往下嵌，例如 `game/modules/alliance/runtime` |
| manager | `game/managers/` |
| 托管框架服务的手写文件：collaborators、渠道等 | `services/<服务>/`，例如 `services/account/`、`services/chat/`。HTTP 入口放 `services/account/portal/` |
| 配置表 | `configs/schema/<表>.go` 与 `configs/table/<表>.csv` |

工程的 `game/` 只放固定的框架层（`components`、`controllers`、`entities`、`event`、`handler`、`managers`、`view`）与 `game/modules/`。`game/modules/` 只是目录，本身不放文件。import 写 `{{MODULE}}/game/modules/<包>`。落点不合规则的清单在加载时就被拒绝。

`runtime.package` 写 `game/modules/<包>`，或者托管服务的 `services/<服务>/...`。写后者时必须同时写 `runtime.framework: <服务>`。

协议与 Nest handler 一个一个文件，因为 `roost generate` 按文件名找它们。

controller 里要真实依赖的用例放 `<module>_integration_test.go`，带 `integration` 构建标签。

#### 号

协议号、错误码、组件号一律用 `{{ID:...}}`，不写死。

#### 状态与同步

- 只动自己的状态结构体，不往别的模块的结构体里加字段。挂在已有实体上的状态一律是嵌套结构体，不新建 DAO。
- 同步按顶层字段决定。默认持久并同步，`dao: nosync` 只落库，`dao: nopersist` 只同步。`dao: persist` 和 `dao: sync` 不会关闭另一项。
- 既有客户端可见状态、又有服务端账本的模块写两个字段，wallet 就是。有“别的玩家也能看”与“只给本人”两种状态的模块同样写两个字段，profile 就是：名字等级一个，经验一个。工程的同步视图按顶层字段挑。
- 嵌套类型内部的字段只写 `store` 键。
- 回滚统一走 DAO。组件不保存事务会改的状态，不登记 undo。
- 长期的“只做一次”记在自己的状态里。每日、每局、每个订单这类周期性发放，先判自己的状态再调 `Wallet().Add`。不要拿递增的键去占货币的去重窗口，它只留最近 128 次。

#### 组件包

组件逻辑放 `game/components/<module>/`。`//roost:component type={{ID:component:<X>}}`、`CompType<X>` 与 `entity.RegisterComponentFactory` 也在组件包里。清单写 `component_package: game/components/<module>`，安装器在实体上挂：

```go
<x> *<module>.Component `comp:"<module>.CompType<X>"`
```

实体包里没有 `<module>_component.go`、类型别名与 `I<X>Entity`。

组件经宿主接口 `Owner` 拿状态与宿主能力。`Owner` 是 `entity.IThreadSafeEntity` 加上 view 里的 `<X>Holder`。Holder 里除访问器外列出的宿主方法由实体实现：只交出 DAO 字段的由 `roost generate` 写在 `<实体>_gen_wire.go`，其余手写在 `files/game/entities/<实体>/<module>.go`。

handler 收生成的窄接口 `view.I<X>Entity`，调 `target.<X>()`。挂在几种实体上、归属不同服务的组件写 `target=<实体>`。

同一个组件挂在几种实体上只用一个类型号。`activity_alliance` 经 `component_package` 挂 activity 的组件，不再分配号。场景里用测试内的第二个实体证明能挂上去，测试名是 `Test<Module>SecondHost*`。

#### controller

`game/controllers` 是一个包。`Controller`、`FromRegistry` 与推送辅助（`PushToPlayer`、`LookupPlayerTransport`、`PlayerTCPCapability`）在生成的 `game/controllers/controller.go` 里，模块不带自己的 controller.go。

- 模块的全部 `Handle*` 方法写在 `files/game/controllers/<module>.go` 一个文件里。子目录与别的文件名在清单加载时被拒绝。
- 包级名字带模块前缀，例如 `chatToPush`、`ServertimePushNow`。同包不能重名。
- 模块自己的依赖不加 Controller 字段。无状态的每次从 `Registry()` 取。有状态的，例如在线名单、缓存的推送面，用 `moduleState(c, "<module>", func() *state {...})` 懒建，一个 Controller 上只建一次。
- 用自己的 controller 域：`//roost:protocol ... handler=<module>`。不往别的模块的 controller 里加方法。

#### 事件

`game/event` 只放事件定义。模块只能放 `files/game/event/<module>.go`，联动文件不能放。这个文件只能 import 标准库与 `{{MODULE}}/db`，事件里只放值。

#### 跨模块协作

- 依赖的模块（`requires`）的组件在同一个实体上时，在自己的组件里直接调用它。同一把实体锁，同一笔事务，checkin 调 wallet 就是这样。
- 不在同一个实体上时，用多实体 Nest handler。
- 不依赖对方、只是“对方也装着时顺带做一件事”，用联动文件接到对方的登记点上。
- 不用进程级全局变量保存业务状态。

#### 配置表

模块可以带配置表。把 `configs/schema/<表>.go` 与 `configs/table/<表>.csv` 当普通模板放进 `files/`，清单的 `needs.features` 加 `config`。表的登记、CSV 转换与 `generated.<表>ByID` 访问器由 `roost generate` 产出，安装器不用另做什么。

表名全库唯一。工程已有同名的表时落点被占用，装不了。

读配置表的模块，场景测试带自己的表：只登记自己那张，写到临时目录，装载后把缺省 Store 与 `fctx.RuntimeConfig()` 一起换回。照 `modules/bag` 的测试写。依赖它的模块的测试同样要先装表。

#### 时间

- handler 的最后一个参数写 `nowUnixMilli int64`，由 Nest 填这条消息冻结的业务时间。测试用 `clock.SetSource` 拨。
- 日界用业务日：`clock.BusinessDay(time.UnixMilli(nowUnixMilli))`。不要自己除以一天的毫秒数。

#### 持久级别

模块里不用 `durability=strict`。它仍是框架能力，工程自己的 handler 可以显式选择。

| handler | 写法 |
| --- | --- |
| 写 handler | 缺省 async。标记只写 `//roost:nest rollback=undo` 或裸的 `//roost:nest`，不写 durability |
| 只读 handler | `durability=memory` |
| 回复后马上对外部系统做确认的写 | `durability=pipelined`。等 fsync 才回复，实体锁在入队后先放。purchase 的 `PurchaseGrant`、mailbox 的 `handlerMailboxClaimReward` 是这样 |
| saga 步骤，以及 saga 步骤直接调到、结论要先持久再交给协调器的写 | `durability=pipelined`。alliance 的原生步骤 `AllianceDebit` / `AllianceCredit`，联盟服务一侧的建盟、捐赠、守卫预约、领奖与撤销领奖是这样 |

工程写了非空的 `nest.pipelined.allowlist` 时，要把这些 pipelined handler 列进去。生成的配置是 `[]`，表示全部允许。框架只自动补 saga 原生步骤。

async 的含义：回复时这笔事务已经整条写进本进程的 WAL 文件，在操作系统页缓存里，还没 fsync。组提交在 `dataengine.wal.group_commit_interval` 内刷盘，不写取 10ms。详见 [Nest 与实体](../docs/framework/guide/02-nest-entity.md)的“提交与回复”一节。它的代价和兜底：

- 进程崩溃（kill -9、panic、OOM）不丢已回复的修改，重启后从 WAL 恢复。整机掉电、内核崩溃、虚机被强停时，最后一个组提交间隔内已经回复的修改可能丢失。
- WAL 只丢尾部：丢了一笔，就不会留下它之后的提交。一笔事务里的几个实体一起丢或一起在。
- 兜底是 WAL 恢复加模块已有的业务幂等键：请求键、回执、账本、序号与游标。调用方用同一个键重试，丢掉的那笔重新执行一次，不会执行两次。
- 回复之后紧接着对外部系统做的确认，例如让别的服务标记已领、删掉队列里的快照、登记占用，在掉电时可能比 async 的本地修改“活得久”。这类写用 pipelined。purchase 删待发快照、mailbox 的 `CommitClaim` 已经这样做。naming、rehome，以及 gacha 的已展示结果也有这种依赖，它们的 README 里有说明。
- Remote 托管实体（alliance、facebook、team 的 Team）上的 async 写不等 Remote 投影结论就回复，别的进程要等投影之后才读得到。saga 相关的 pipelined 写在 Remote 实体上走 strict 路径，回复仍在 Remote 持久结论之后。

#### 测试

- 测试只断言自己的事实，因为同一个 DAO 上还有别的模块的字段。例如断言“我的字段同步、我的账本不同步”，不要断言“同步字段恰好是这几个”。
- 测试替身（getter、提交器）自己带一份，不借用别的模块的测试文件。那些文件归工程所有，可能被改。
- `verify.pass` 数的是顶层场景。`roost module verify` 只数第一列的 `--- PASS` 行，一个顶层测试算一个场景。`t.Run` 的子测试是同一场景的几种情形，不另算。任何一层的 `--- SKIP` 都算跳过，要求为 0。

verify 只运行、只统计模块装进工程的那些测试文件里的用例。用例名从 `roost.yaml` 记下的模块文件里读出：模块自己的是 `modules.<name>.files`，联动的是 `with.<另一个模块>` 下记的文件。条件是 `_test.go`、按当前 GOOS / GOARCH 与构建约束会编译、名字匹配清单 `run` 的顶层 `TestXxx(t *testing.T)`。再拼成精确的 `-run '^(A|B|…)$'` 在 `packages` 里跑。所以：

- 工程自己的测试即使与模块场景同前缀，也不会被运行或计数，不用为此加构建标签。例如回合 PvP 的 `TestTurnPVPRealTimerRecovery` 之于 `^TestTurn`。
- 模块的测试文件被工程删掉时，条数对不上，verify 失败。
- 口径按模块装的那一版：安装时把清单的 `verify` 记进 `roost.yaml` 的 `modules.<name>.verify`，联动的记在 `with_verify.<另一个模块>`。工程可以不升级已装模块，模块目录后来改了场景数，verify 仍按记下的口径核对。更早装、没有这份记录的模块，版本又与当前目录不同时，跑它装进工程的全部顶层测试，要求通过、零跳过，不核对条数，并在 stderr 说明。
- 应有哪些联动按模块目录推导，不只看 `roost.yaml` 已登记的：两个模块和这组联动 `requires` 的模块都装着，这一对就该在。缺 `with.<另一个模块>` 登记，或登记的文件不在磁盘上，verify 把 `<模块>+<另一个模块>` 记为失败并写明缺什么，比如合并分支时漏带了一组联动。用 `roost module add <模块> <另一个模块>` 点名这一对补回。前置模块还没装齐的联动照常跳过。
- 这条要求只针对用当前模块目录这一版装的模块（`roost.yaml` 里记的 `digest` 与目录一致）。工程可以不升级已装模块：用别的版本装的模块当初可能还没有这组联动，缺了只在 stderr 提示、不算失败；点名补写也会拒绝，因为联动按当前版本的接口写，套在旧版本的模块上可能编译不过。

模块场景会先装工程的配置表。安装器在每个放了模块测试文件（含联动的测试文件）的包里写一份公共夹具 `roost_config_data_test.go`，已经有就不动，之后归工程所有。它的 `init` 按 game 进程正式启动的方式装载工程的 `configs/data`：生成的 `RegisterGeneratedConfigData` 登记全部表，从 `configs/data` 装载一次，发布成进程当前配置。所以工程挂在模块流程上的业务，在模块场景里读到的是工程的表。例如 enter 的 `EnterFirst` 监听里发道具表里的道具。因此：

- 模块测试不要再各自装工程的表。
- 测试要特定的表时照旧自己装，结束时换回。换回的就是工程的表。
- 要“没有装载配置”的情形，显式 `SetDefaultStore(nil)`。bag 的 `TestBagWithoutALoadedItemTableRefusesEveryGrant` 是例子。

## 测试模块库

改了 `modules/` 下的东西之后跑这两条：

```sh
GOWORK=off go test -count=1 -run 'TestModule|TestAppendDaoFields' ./codegen/internal/roost
bash scripts/test-modules-generated.sh
```

第一条包含在生成工程上真实安装并验收的用例，约一分钟。第二条在全新工程上用自定义 module 名逐个模块安装、组合安装，并检查重复安装无变化。

## 限制

安装与卸载：

- 没有卸载命令，分配过的号与存储键也不回收。要去掉一个模块，先确认没有别的模块依赖它，再按 `roost.yaml` 里 `modules.<name>` 的归属清单手工删。
- 手工删掉服务上最后一个带 runtime 的模块后，bootstrap 还在用适配层。删除该服务的 `modules_gen.go` 再执行 `project sync`，让 bootstrap 恢复业务的 `New()`。
- 已装的模块安装器不再处理，模块库后来的改动不会进你的工程。需要时对照模块库手工合并。
- 两个模块都早已装好时，联动文件不会补写。需要时对照 `modules/<name>/with/` 下的模板手工加。
- 模块需要的托管服务名已经被一个业务服务占用时，安装被拒绝。要先把这个名字让出来。
- `replaces` 要接管的生成桩被业务改过时，安装被拒绝。模块不会覆盖你改过的文件。
- 落点已有工程自己的文件时安装被拒绝。实体、DAO、lifecycle 的标准落点，`cmd/<名字>/` 下的命令，同名的配置表都是这样。
- 不带业务服务的工程（`-template lobby`）只能装不需要业务服务的模块，目前是 account_auth 和 portal。
- 标了同步的状态，在玩家自身视图没打开时客户端收不到。按[让客户端收到状态](#让客户端收到状态)做。

接线：

- 手动绕过 bootstrap、直接用 `New()` 的工程不会启动模块。嵌入工程要用 `NewWithModules()`。
- 自己手写 bootstrap 的工程，入口在托管服务上的模块不会自动接上。照[服务级启动与停机](#服务级启动与停机)加那一个 `wiring/modulehost` 的 Mod。
- manager 的自动登记只对登记点在 `game/managers/managers.go` 的工程生效，v1.47.0 之前生成的工程没有它。业务把 `Managers()` 改成不是 `return []app.IManager{...}` 的写法时，安装器拒绝，并说明要自己加哪一行。
- 模块配置只管新装的模块。旧工程里手写的常量不会迁移成配置，要自己改。
- 模块的启动入口失败后不会自动重启。一个服务实例只允许一轮 Init → Shutdown，调用方不能并发调用生命周期。

数据：

- 模块的写 handler 缺省是 async。整机掉电、内核崩溃、虚机被强停时，最后一个组提交间隔内已经回复的修改可能丢。调用方用同一个幂等键重试。
- wallet 的去重窗口只留最近 128 次，shop 的请求键只在最近 64 次成功购买内防重发。更长期的“只做一次”要记在自己的状态里。

配方：

- 配方只能配 `game` 模板，不能与 `-template game-demo` 混用。它也不是可以重复安装的模块，只在新建工程时生效。
- 配方的开发值不进入生产配置和 Secret 示例。生产渠道验签与生产监听要自己配。
- `turn-pvp` 没有替业务假设胜负规则、排行榜结算或客户端开房授权。这些由业务补。

测试覆盖：

- `roost module verify` 不跑带 `integration` 一类构建标签的真实依赖用例。要验真实依赖，单独带上标签跑这些用例。
- 配方测试里 account 用真实服务加内存存储，邮件与排行的客户端、持久提交是替身。自身 Sync 解码和跨机故障没有覆盖，上线前用真实依赖自己验。
