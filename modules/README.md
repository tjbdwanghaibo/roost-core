# 业务模块

这里是 `roost module add` 安装的业务模块源码。模块是一个现成的业务单元：状态结构体、组件、Nest handler、协议、错误码和场景测试。安装时把源码写进工程，之后归工程所有，`project sync` / `upgrade` 不改写。

它不是生成器输出。生成器（`roost generate`、`roost add`）只产出框架骨架；模块是业务代码，只是提前写好、验收过。设计与取舍见[业务模块与配方方案](../docs/maintenance/FEATURE-2026-11-10-business-modules.md)。

普通商店购买、任务领奖在一笔 Player Nest 事务里完成，不使用 Saga；充值到账用 purchase 的订单与补发游标。只有多个独立提交方必须协调与补偿的复杂交易才用 Saga，本地多实体事务能覆盖的也不引入 Saga。

## 现有模块

每个模块的说明在它自己的 `modules/<name>/README.md` 里，五节固定：**能力**（协议、服务端入口、登记点、状态、配置、错误码）、**能力边界**（不做什么、上限、一致性范围、前提、已知限制）、**复用方式**（怎么装、怎么扩展、别的代码调哪个入口、什么时候只适合借鉴）、**联动**、**验证范围**。下面两张表只是索引；判断一个模块合不合用，以它的 README 为准。清单（依赖、协议、状态、场景数）在同目录的 `module.yaml`。

| 模块 | 做什么 | 依赖 | 状态字段 | 场景数 |
| --- | --- | --- | --- | --- |
| [itemuse](itemuse/README.md) | 服务端使用道具：按用法表扣物、应用本地效果、保留最近成功序号的实际结果 | bag | Player 的成功序号（本人同步）、最近成交回执（私有） | 8 |
| [quota](quota/README.md) | 玩家日／周／终身限次；同一规则供不同业务在宿主事务内共同消费 | 无业务模块 | PlayerDao.Quota（不下发） | 6 |
| [quota_alliance](quota_alliance/README.md) | 将同一限次组件挂在权威联盟上；全体成员共享，不在 Player 上复制联盟账本 | quota、alliance | AllianceDao.QuotaAlliance（不下发） | 2 |
| [reward](reward/README.md) | 从奖励组抽取确定的物品清单；可供宝箱、订单或副本调用，不负责发货 | 无业务模块；configdata | 无 | 9 |
| [unlock](unlock/README.md) | 玩家功能解锁：留存首次认证记录，服务端按当前开关检查准入 | 无 | PlayerDao.Unlock（不下发） | 6 |
| [rules](rules/README.md) | 进入/重连推送完整规则快照，RulesGet 补取；同一 Player Nest 中读取各功能 PB | enter | 无 | 10 |
| [gift](gift/README.md) | 玩家送礼：按归属扣物与退款、幂等邮件投递、查结果 | bag、mailbox、rehome | 共享 `PlayerDao.SagaReceipts` | 7 |
| [purchase](purchase/README.md) | 充值发货：platform 验签与订单去重、Redis 顺序待发、Player 常量大小游标；金币内置，道具与入场补发联动；渠道缺省拒绝 | wallet、托管 platform；bag / enter 联动 | `PlayerDao.Purchase`（只落库） | 23；bag 4、enter 2 条联动 |
| [gm](gm/README.md) | 运维命令登记、必填操作者与备注、带码拒绝；复用 ops `/admin`；功能模块按 `with/gm` 接入 | 无；game 底座的 ops | 无 | 9；wallet / bag / profile / mailbox / rehome 各 4 条联动 |
| [wallet](wallet/README.md) | 玩家货币：余额；`Add`（调用方自己判重的发放与扣除）；`Apply`（带业务键、在最近 128 次的去重窗口内只生效一次）；消费协议 `WalletSpend`；服务端发放 handler `WalletGrant` | 无 | `PlayerDao.Wallet`（同步）、`PlayerDao.WalletLedger`（只落库） | 17 |
| [checkin](checkin/README.md) | 每日签到：按业务日（`clock.BusinessDay`）切分，连续天数加成，奖励经货币模块在同一笔事务里发放；签到成功后在 Player 上发布实体事件 `event.CheckinClaimed`（同一笔事务；别的功能在自己的组件上用 `//roost:listen` 监听） | wallet | `PlayerDao.Checkin`（同步） | 8 |
| [chat](chat/README.md) | 聊天：世界频道与一对一私聊的发送（`ChatSend`）、向在线玩家的推送（`ChatMessage`）、按序号翻历史（`ChatHistory`）、给服务端用的系统公告（`AnnounceWorld`）；经托管的 chat 服务存储，替换它默认拒绝一切的 collaborators。game-demo 用的就是它 | 无（要求业务服务 `uses: [chat]` 与玩家 TCP 接入，后者安装时代办） | 无 | 10 |
| [enter](enter/README.md) | 进入游戏：`EnterGame` 端点加载或创建 Player，每次进入都跑一遍“首次初始化”（做过没有记在档里），新玩家的初始发放可写在 `game/modules/login/enter_first.go`，模块联动在自己的组件上监听实体事件 `event.EnterFirst`（同一事务内的发放）；之后执行别的功能登记的进入钩子（`game/modules/login` 的 `OnEntered`；钩子拿到 `Entered{PlayerID, First, FirstAtUnixMilli, Claims}`，`Claims` 是会话的 claims，可为 nil）；安装时打开玩家 TCP 接入与自身视图；别的功能登记的进入前检查（`OnEntering`，能否决登录）在加载 Player 之前执行；进入的骨架是 `gameenter.Enter`（检查 → 加载与首次初始化 → 钩子）；另一条路“先新建、再进入”只对被登记为“先新建”的会话生效（`gameenter.RequireCreateFirst`，login 的联动登记的是用进服票据握手的会话）：`EnterGame` 不代建、没建成答 `enter_need_create`，新建请求 `EnterCreate{name}` 一笔事务里起名、初始发放、建成，名字规则的登记点 `OnCreating` / `OnCreatePrepare` 与新建事务里的实体事件 `event.EnterCreate`，会话激活后的告知 `EnterStatus{code, need_create}`（`game/controllers/enter.go` 的 `Announce`）；没有人登记时 `EnterGame` 与原来相同 | 无 | `PlayerDao.Enter`（只落库） | 29 |
| [profile](profile/README.md) | 玩家档案（首次建档 1 级）：名字、等级、经验；改名协议 `ProfileRename`（非空、合法 UTF-8、至多 16 个字符，不查重）；服务端发经验的 handler `ProfileAddExp`（每级 100 经验，可连升多级）与只检查不执行的 `CheckAddExp`；给服务端按玩家号读的名片 handler `ProfileCard`（名字、等级）；工程升级钩子写在 `game/components/profile/levelup.go`，模块扩展监听实体事件 `event.ProfileLevelUp`（`//roost:listen`）。game-demo 用的就是它 | enter | `PlayerDao.Profile`（同步，名字与等级，别的玩家也可以看）、`PlayerDao.ProfilePrivate`（同步，经验，只给本人） | 21 |
| [bag](bag/README.md) | 玩家背包：道具号到数量的堆叠背包（至多 200 种、单种硬上限 999999）；自带道具表 `configs/schema/item.go` 与 `configs/table/item.csv`（哪些道具存在、每种的单种上限；加道具只改 CSV 再 `roost generate`）；组件入口 `Add` / `Remove` / `Count` / `Has`；丢弃协议 `BagDiscard`；服务端发放 handler `BagGrant`；规则入口 `game/components/bag/items.go`（缺省读道具表）。game-demo 用的就是它 | 无（要求 `config` 特性，`-template game` 缺省已开） | `PlayerDao.Bag`（同步） | 20 |
| [leaderboard](leaderboard/README.md) | 排行榜：缺省一张全服总分榜；前 N 名连同自己的名次（`LeaderboardTop`，缺省 10、至多 50）、只查自己的名次（`LeaderboardMe`）；提交分数是给服务端别的功能调的函数 `leaderboard.Submit` / `SubmitSeason`（当前总分的快照，只升不降，不带幂等键），不对客户端开放；榜名、范围、周期、分数范围、一屏多长写在 `game/modules/leaderboard/leaderboard_board.go`。game-demo 用的就是它 | 无（要求业务服务 `uses: [rank]`） | 无 | 21 |
| [mailbox](mailbox/README.md) | 邮件：分页列出自己的邮件（`MailboxList`）、领取附件（`MailboxClaim`）；经托管的 mail 服务按“预留 → 发放 → 确认”三步领取，Player 上的领取账本保证每封至多到账一次；附件是（种类、号、数量），种类是登记点：金币内置，别的种类由登记了校验（`game/modules/mailbox` 的 `RegisterType`）与发放方式（`RegisterMailboxGrant`）的功能提供；给服务端发件用的 `mailbox.SendTo`（一名玩家一封、附件先校验、幂等键必填）。与 profile 联动在升级时冻结奖励、通过 effect 发邮件（缺省不发奖），10 条场景；game-demo 用的就是它 | wallet（要求业务服务 `uses: [mail]`） | `PlayerDao.MailboxLedger`（只落库） | 35 |
| [task](task/README.md) | 事件任务：每日/每周/永久与前置链，配置表，金币/道具奖励；事务内事件联动 | wallet；bag 等联动 | `PlayerDao.Task`（同步） | 29；八组联动 25 条 |
| [stamina](stamina/README.md) | 体力：随业务时间惰性恢复到上限（不用定时器，客户端按同步下来的字段自己推算）；组件入口 `Spend` / `Grant`（可超上限到硬顶，超出截断）/ `Current`；花金币补满的协议 `StaminaRefill`（每业务日限次、逐次涨价）；服务端发放 handler `StaminaGrant`；规则写在 `game/components/stamina/rules.go`，统一 rules 下发上限/周期 | wallet、rules | `PlayerDao.Stamina`（同步） | 26 |
| [shop](shop/README.md) | 商店：协议 `ShopBuy` 用金币买道具，扣钱、发货、记限购在一笔事务里；每业务日 / 终身限购；请求键在最近 64 次成功购买的窗口内防重发；商品目录为配置表 `shop_goods.csv`，统一 rules 下发 | wallet、bag、rules | `PlayerDao.Shop`（同步）、`PlayerDao.ShopLedger`（只落库） | 20 |
| [worldtbs](worldtbs/README.md) | 服务端大世界回合战斗：活跃战线、区域权威结算、并行计算；连续野战与跨区增援示例，不接管地图和时钟 | 无业务模块 | 使用宿主提供的 worldtbs 账本，不修改 Player 或地图的 DAO | 4 |
| [ai](ai/README.md) | 实体决策树选策、独立行为树跨拍执行；显式接入，不接管 Monster 的既有 AI、心跳或动作 | 无业务模块；Nest + 有 DAO 的 Player 示例宿主 | 私有决策游标、输入版本和期望执行策略 | 7 |
| [skillbook](skillbook/README.md) | 技能目录：服务启动时编译 `game/modules/skills/*.json`，失败拒绝起服；`SkillCatalog` 查询同一份目录，返回排序后的技能 ID 与 warning 数；默认带一个可编译技能，工程修改 JSON 与 `CompileEnvironment` | 无 | 无（服务级只读目录） | 11 |
| [activity](activity/README.md) | 共用 activity.Component 五阶段活动状态机：一次性/日历循环、可信条件解锁、自定义流程、有界恢复；个人宿主 | 无；configdata / 个人持久定时器由安装器接入 | PlayerDao.Activity（只落库） | 21 |
| [activity_world](activity_world/README.md) | 全服/服务器组权威 Entity，独立服务、ownership 恢复扫描 | activity | ActivityWorldDao.ActivityWorld（只落库） | 6 |
| [activity_alliance](activity_alliance/README.md) | 既有联盟 Entity 的活动适配，扩展 alliance 配置/RPC | activity、alliance | AllianceDao.ActivityAlliance（只落库） | 7 |
| [alliance](alliance/README.md) | 独立联盟服务单写者、路由 RPC / 三个跨域 Saga、Mirror 展示与换服惰性校正 | bag；代办 saga / Mirror 与 alliance 服务 | AllianceDao、AllianceMemberDao、PlayerDao.Alliance / SagaReceipts | 55 |
| [facebook](facebook/README.md) | 每名玩家一个伴生的共享 Remote 实体（号由玩家号推出）：任何 game 都能投递的邀请收件箱，投递后广播告知玩家连着的 game 进程；换服不用搬 | remote_entity Mod（安装时代办） | FacebookDao（只落库） | 9 |
| [team](team/README.md) | Remote 共享权威队伍，七个 PB 请求和邀请推送；成员与 Player 引用同事务，邀请有界，经 facebook 投给任何 game 上的被邀请人 | facebook；remote_entity Mod（安装时代办） | TeamDao、PlayerDao.Team（只落库） | 31 |
| [matchmaking](matchmaking/README.md) | 单人/整队按服分池；持久意图、取消竞态、结果补查、组队冻结 | team、matchroom；托管 match | PlayerDao.Matchmaking | 17 |
| [matchroom](matchroom/README.md) | MatchID 幂等移交到 Room，固定准入名单、掉线保座 | room、Mongo | RoomDao.Matchroom、持久房号映射 | 12 |
| [room](room/README.md) | 自带 Room Entity、DAO 与 lifecycle：1～64 席、加入/退出、房主交接、重连代际、关闭；服务端开房，客户端只能操作自己的当前连接；断线订阅（连接关了房间自己把席位标成断线，manager `NewRoomPresence`）；在线状态不落库，重启后全部断线、成员重连恢复；玩法命令的身份围栏 `Room().Authorize`（代际 + 连接 + 在线） | 无（安装时代办玩家 TCP 接入与 manager Mod；鉴权与启用配置仍归工程） | `RoomDao`（只落库；在线标记 `Online` 不落库；成员读 PB 快照） | 34 |
| [turn](turn/README.md) | 固定名单的顺序回合：命令序号与重放、持久超时、离线不追帧；PB 查询；无默认伤害/胜负规则 | room | `RoomDao.Turn` 与实体定时器节点（只落库） | 25 |
| [account_auth](account_auth/README.md) | account 的登录协作者：替换托管 account 生成的拒绝桩 `services/account/collaborators.go`——开发令牌登录 `login.dev_token`、渠道入口 `login_channels.go`（缺省全拒）、Redis 玩家号计数器、名字规则与指标；只写托管 account 的包、不要业务服务，**不带 game 的工程（`-template lobby`）也能装**（2026-11-17 从 login 拆出） | 无（工程要托管 account：有业务服务时安装器声明，没有时 `-template lobby` 自带） | 无 || 7 |
| [login](login/README.md) | 登录鉴权：玩家 TCP 握手把票据交给 account 校验——进服票据（`enter:<票据>`，account 的 `EnterServer` 按账号与服解析玩家号、没有映射就新建，不带名字）或角色会话令牌（`session:<player_id>:<token>`）；把承载服 / 原服 / 映射创建时间 / 绑定代数 / 换服 / 握手方式 / 新建标记写进会话；会话激活后的告知登记点 `login.OnSessionActive`（有界的后台执行，只是告知；后台执行由 manager `NewLoginNotices` 启停）；区服入口上报（manager `NewLoginPresence`：写了 `login.presence.addr` 就定期把本服地址与在线连接数报给 account 的带过期登记表，portal 的清单从那里取地址）；接管鉴权桩（account 的 collaborators 在依赖的 account_auth 里）；带运维命令 `cmd/accountctl`（`upsert-server` / `show-server` / `list-servers`，`make dev-run` 自动登记本机的服） | account_auth（要求业务服务 `uses: [account]`；玩家 TCP 接入安装时代办，监听要自己 `roost config enable player-tcp`） | 无 | 32 |
| [portal](portal/README.md) | 登录入口（manifest）：四个 HTTP 端点代客户端调只在内部总线上的 account——`POST /portal/login` 渠道登录拿账号票据（带 `game` 时一并给游戏账号 token），`/portal/servers` 凭票拿服务清单与区服清单（地址、负载、本账号在各服有没有角色，可按 `service` 筛选）与推荐的服，`/portal/enter` 换握手票据 `enter:<进服票据>` 与承载服的地址，`/portal/game-token` 凭票换某个游戏的游戏账号 token（开房间类游戏的大厅凭它认人）。**入口挂在托管 account 服务的进程上**（清单的 `runtime.framework: account`），game 不因此多出 HTTP 监听；入口不持有任何密钥（票据全部由 account 签发与校验）、不建角不选角，只守“账号只取自 account 校验过的账号票据”；区服目录 `Directory`（缺省是静态配置 `portal.servers` 叠上 account 的带过期区服入口登记表——game 经 login 的 manager 定期上报、停报到期自动消失）与推荐规则在归工程所有的 `portal_rules.go`；不 import 任何 game 包，**不带 game 的工程（`-template lobby`）也能装**：那里区服清单为空、`/portal/enter` 答 account 的 `560104`，登录带 `game` 与 `/portal/game-token` 照常给 gt2 | account_auth（web Mod 安装时代办，加在托管 account 的服务上；握手要 login） | 无 | 15 |
| [servertime](servertime/README.md) | 服务器时间：客户端拿到服务器的业务时间、当前业务日、前后两个业务日、本业务日起点与下一次每日重置的时刻（拉取 `ServertimeSync`，原样带回 `ClientTick`；推送 `ServertimeNow`）；给别的功能调的纯函数 `servertime.At(nowUnixMilli)` / `Now()`，与 `clock.BusinessDay` 同一份日历；`ServertimePushNow` 按能力名取玩家 TCP 传输；对外展示的时区名写在 `game/modules/servertime/servertime_zone.go` | 无（玩家 TCP 接入安装时代办） | 无 | 12 |
| [rehome](rehome/README.md) | 单个玩家换服（改绑 game sid）：申请协议 `RehomeApply` 与服务端入口 `Move`；account 的发起 / 提交 / 中止，结论按它带回的当前绑定判定；源服从“离开中”的标记起在写闸门拒绝这名玩家新的请求，受理之后断开会话、等在途的请求执行完、复核检查、跑离开钩子，再交出实体（之后拒写），目标服首次进入时到达；可去的服与冷却写在 `game/modules/rehome/rehome_rules.go`；三个登记点（换服前检查、离开时、到达后）；给 saga 准入用的 `rehome.Binding`（这名玩家现在绑定在哪个服、是否正在换服）；受理之后的后台步骤在 manager `NewRehomeBackground` 里执行，停机时取消、按崩溃处理。game-demo 用的就是它 | 无（要求业务服务 `uses: [account]`） | `PlayerDao.Rehome`（只落库） | 50 |
| [actor](actor/README.md) | 共用 Body：移动、定身/沉默、心跳、存档位置与提交后位置通知；可独立安装 | 无（代办 heartbeat） | Player 的 Actor / ActorSaved | 14 |
| [scenespace](scenespace/README.md) | 普通地图的空间与视野，借用宿主的同步管理器，不自建会话或默认图 | 无 | 无 | 4 |
| [scene](scene/README.md) | 多地图/分线、进出与排空、Block AOI、时间域、区域回调与幂等交互；自身和公开视图分离 | actor、scenespace | SceneDao；Player 场景交互回执 | 29 |
| [monster](monster/README.md) | 正式实体生命周期、实体事务内直接决策的巡逻与追击、死亡隐藏、同 ID 分代重生 | actor、scene | MonsterDao（运行时重建） | 27 |
| [cellspace](cellspace/README.md) | 可选的两格玩家装配、区域和速度意图。新工程 `-template game -recipe cellworld` 组合登录、存档和进场，不必复制 demo | cellworld、heartbeat | `CellPlayer` 由 cellworld 提供；区域不持久、不开分区不建化身 | 1 |
| [cellworld](cellworld/README.md) | 固定 Cell 分区、共享授权、持久出生目录与停机排空；自带玩家在格上的 CellPlayer 实体、分区状态映射与 Node 安装点；玩家最小接入见 cellspace 配方；含怪物与完整邻近视野的接线见 game-demo | nest、redis、nats | `PlayerDao.CellworldBase`（恢复快照、死亡回执）；Player 的路由 / 快照 / 面板字段由业务按模块 README 声明 | 17 |
| [attribute](attribute/README.md) | 生成的属性 profile 与 Container：基础/装备/最终三层、升级成长 | profile | AttributeBase / AttributeGear / AttributeFinal | 20 |
| [equipment](equipment/README.md) | 配置表槽位、穿卸、背包原子扣回；不包含物品实例和随机词条 | bag | Equipment | 18 |
| [combat](combat/README.md) | 双人同意战斗、正式技能 Runtime / CombatDAO、Buff 与冷却恢复 | actor、attribute、skillbook | CombatDAO；Player 的公开投影与私有 checkpoint | 38 |
| [dungeon](dungeon/README.md) | 正式 level 阶段推进、可信通关事件、领奖与赛季计数；客户端不能提交胜利 | profile | DungeonDao + LevelDAO；玩家领取账本 | 21 |
| [terrain](terrain/README.md) | 地形块、笔刷与建筑，玩家序号去重，持久事实重建 View/占位；单进程有界地图 | scene | TerrainChunk / TerrainBuilding；玩家编辑回执 | 28 |
| [naming](naming/README.md) | Directory 两阶段占名、未知结果恢复；接管 ProfileRename 的唯一名字流程 | profile（代办 directory Mod） | Naming | 15 |
| [cdkey](cdkey/README.md) | 一码一次或一人一次；配置表、持久兑换意图、以稳定键发邮件 | mailbox（代办 directory Mod） | Cdkey 的有限意图/回执 | 12 |
| [notice](notice/README.md) | 可信公告与跑马灯入口，经 chat 的 AnnounceWorld；不默认定时播放 | chat | 无 | 8 |
| [gacha](gacha/README.md) | 配置概率/保底、十连；扣钱、发卡和请求去重同事务；不扣费的单抽入口（免费次数规则归工程） | wallet、bag | Gacha / GachaLedger | 29 |
| [friends](friends/README.md) | 好友、申请与黑名单；双边动作在本进程事务中，拒绝申请/取消拉黑可离线 | 无 | Friends | 18 |
| [idle](idle/README.md) | 惰性离线收益、时长上限、回拨处理与序号重放 | wallet | Idle | 19 |

两个模块都装着时还会多出**联动文件**（不论先装哪个，在第二个装上的那一次写）：

| 联动 | 做什么 | 场景数 |
| --- | --- | --- |
| itemuse + reward | 每个箱子独立抽一次，合并清单入包；重试使用最近成交回执 | 4 |
| itemuse + profile | 经验道具在原 Player 事务调用 AddExp；升级失败一起回滚 | 3 |
| unlock + profile | 在同一玩家事务内显式读取权威等级认证，不推断历史首次达标时间 | 2 |
| activity + enter | 持久创建锚点与进入对账，锁外恢复 pending | 1 |
| activity + profile | 升级与条件解锁在同一 Player 事务 | 1 |
| activity + leaderboard | 活动实例分榜身份 | 1 |
| activity + mailbox | 结算发件使用稳定期次/收件人键 | 1 |
| alliance + enter / rehome | 进入/重连对账与 HomeSID 条件修正 / 原生步骤按当前绑定准入 | 各 2 |
| matchmaking + rehome | 排队与换服双向互斥，未知结果继续保持屏障 | 2 |
| team + rehome | 在队伍中拒绝换服，换服意图未清除前拒绝建队/入队 | 2 |
| chat + enter | 玩家进入游戏时加进世界频道的在线名单（`game/modules/chat/chat_enter.go`） | 2 |
| mailbox + enter | 玩家进入游戏时把属于他的全服邮件合并进邮箱（`game/controllers/mailbox_enter.go`）；画像缺省取首次进入的时间，会话带着 account 的角色创建时间与区服时改用它们（读 `gameenter.Entered.Claims`） | 5 |
| mailbox + bag | 道具附件：登记 `item` 这个附件种类，领取时道具进背包，与领取账本同一笔事务；背包拒绝时邮件保持未领（`game/modules/mailbox/mailbox_item.go`、`game/components/mailbox/mailbox_item.go`） | 9 |
| task + checkin | 签到成功时把每日任务“签到一次”推进一次，与签到同一笔事务（`game/components/task/task_checkin.go`） | 3 |
| task + wallet / shop / stamina / profile / dungeon | 首次消费、购买份数、消耗点数、提升等级数、副本领奖在原事务中推进 | 6 / 3 / 3 / 2 / 2 |
| task + bag | 道具奖励与任务领奖在同一笔事务 | 3 |
| task + leaderboard | rank 成功答复后独立推进，尽力通知且重复提交计数 | 3 |
| shop + rules / stamina + rules | 统一导出商品目录 / 体力规则，保持快照独立 | 各 2 |
| profile + enter | 初次建档 1 级；不触发升级奖励，重进/冷加载不重置 | 4 |
| attribute + enter | 按初始等级建立基础/最终属性，同事务回滚 | 2 |
| portal + login | 入口给的握手票据（`EnterTicketPrefix` + 进服票据）交给 login 真实的认证器核对：入口为了不带 game 也能装而没有 import login，守住两边各写一份的 `enter:` 前缀（只有测试 `services/account/portal/portal_login_test.go`） | 1 |
| portal + enter（还要 login 在场，`with.enter.requires`） | 整条链路的场景：HTTP 登录 → 清单与推荐 → 进服票据 → 握手 → 游戏服告知要不要先新建 → 新建（角色名在游戏服）→ 进入，以及入口给的地址与进入时认的是同一个承载服（只有测试 `services/account/portal/portal_enter_test.go`，不加运行时代码） | 2 |
| login + enter | 进入前检查：会话记的承载服不是本服（或没有记）答 `login_elsewhere`，不加载也不创建 Player；用进服票据握手的会话先新建再进入（`EnterGame` 不代建，没建成答 `enter_need_create`）；会话激活之后推 `EnterStatus`，本服不该服务的会话推完断开（`game/modules/login/login_enter.go`） | 6 |
| enter + profile | 角色名的规则在游戏服：新建请求（`EnterCreate`）的名字按档案模块的名字规则校验，不合规在建档之前被拒；没装 naming 时在新建的那笔事务里写进档案，装了 naming 时经它的唯一命名入口占名（`game/modules/login/enter_profile.go`） | 3 |
| servertime + enter | 玩家每次进入游戏时把服务器此刻的业务时间推给他（`game/controllers/servertime_enter.go`）；推送不成只记日志，不让登录失败 | 3 |
| rehome + enter | 进入前检查（正在换服答 `rehome_moving`，绑定在别的服答 `rehome_elsewhere` 并给出目标服；源服重启后在这里把停在半路的换服接着做完）；进入之后做到达与意图对账（`game/controllers/rehome_enter.go`） | 5 |
| attribute + equipment | 穿卸同事务重算装备层与最终属性，加载时重建 | 8 |
| dungeon + leaderboard | 提交持久通关计数快照；失败保留待补报标记 | 3 |
| scene + chat | 同地图范围内瞬时聊天，锁内取得收件人快照、锁外推送；不提供历史 | 5 |
| scene + profile / attribute / equipment | 各自显式登记公开字段，快照与增量均检查权限 | 各 2 |
| combat + scene / equipment | 公开战斗投影 / 真实换装对冻结输入的影响 | 各 2 |
| combat + skillbook | 编译目录 / digest resolver 共用、正式 Nest 施放定身与到期 | 1 |
| notice + gm | 运维命令统一登记、操作者 / 备注校验与执行前后审计 | 4 |
| terrain + monster | 关图清本图怪物；失败保留资源与事实供重试 | 2 |

42 个模块、47 条带验证的联动（2026-11-12 那一轮的数；之后另加了模块，2026-11-17 加了 account_auth 与 portal + login 联动，以 `roost module list` 为准）；场景数与验收见[本轮修复记录](../docs/maintenance/evidence/module-fixes-20261112/README.md)。Scene / Terrain 控制器的启动时序已修复，并通过单机真实依赖与 TCP 接入验收。

以 `roost module list` 的输出为准。一个新工程装 `enter` 加需要的业务模块，就有了登录后的第一条请求、客户端可见的状态和业务本身。再装 `login portal`（连带 `account_auth`），客户端就能从渠道身份经 HTTP 登录、拿区服清单与推荐、换进服票据，握手后由游戏服告知要不要先新建，新建（带角色名）之后进入游戏；入口在托管 account 的进程上监听。不带 game 的开房间工程（`-template lobby`）只装 `portal`（连带 `account_auth`）：客户端经 `/portal/login` 带 `game` 拿游戏账号 token 去大厅。

谁在用这三个登录模块（2026-11-12）：**game-demo 模板**装的是 `login`、`portal`、`servertime`（`codegen/internal/roost/demo.go` 的 `demoModuleSteps`，排在 `enter`、`chat`、`leaderboard`、`bag`、`profile`、`mailbox`、`skillbook`、`rehome`、`attribute`、`equipment`、`gm`、`purchase`、`team`、`alliance` 之后）。它不带自己的认证器与 account collaborators，只动模块留给工程的地方——渠道入口 `login_channels.go` 换成 demo 渠道、经 `registerCommand` 给 `cmd/accountctl` 多登记四个命令——并覆盖 enter 域的两个端点，让“加载 Player 之前先核对归属、接入驻留表”的规矩在 `EnterGame` 与 `EnterCreate` 上都成立（[demo 的说明](../demo/WALKTHROUGH.md#登录入口--握手--先新建--进入)）。**两个配方（casual、turn-pvp）也已接入** login / portal / servertime；采用模块认证器与先新建再进入的链路，开发配置包含本机登录令牌和区服地址。

## 使用

```sh
roost project new shop -module example.com/shop -template game
cd shop
roost module list                  # 看有什么
roost module plan checkin          # 只预览：依赖、追加的字段、分配的号、写入的文件
roost module add checkin           # 安装（连同依赖 wallet）并运行生成器
roost module verify                # 模块自带场景 + build / vet / id check / generate --check
```

agent 用 `--json`：`list`、`plan`、`add`、`verify` 都支持；`plan` 与 `add` 输出同一个结构，`applied` 区分是否已执行。

`-template game` 缺省不托管任何框架服务（维护者 2026-11-13：只生成用到的服务）。模块的 `needs.uses` 与 `runtime.framework` 用到、工程还没有的托管服务，安装器在同一个安装事务里声明 `services.<name>.framework: <name>`、加进业务服务的 `uses`，它的配置、部署、协作者文件随安装最后的 project sync 生成，业务服务的配置补上 ClientMod 要的段（match、activity 要 etcd）；安装失败整体撤销。`plan` 输出 `framework service <name>: will declare`（JSON 的 `framework_services`）。入口在托管服务上的模块要的可代办 Mod（portal 的 `web`）直接写进这次新声明的服务。同名的已经是业务服务时拒绝安装。

标了同步的状态要打开玩家自身视图客户端才收得到。装 `enter` 模块时安装器会代办（`roost add transport tcp`、`access.player.self_sync: true`、`roost project sync`）；不装它就自己做，步骤见 skill 的[按需求组合附录 A6](../docs/agent-skills/roost-genre/references/compose.md#a6-让客户端看到状态)。

安装之后直接改工程里的文件（例如在 `game/components/checkin/checkin.go` 里改奖励规则），改完再跑 `roost module verify`。模块库里没有的需求用 `roost add entity / component / dao / handler / protocol / endpoint` 手写，可以照着已装模块的文件写。

## 安装做了什么

1. **前置骨架**：缺少的 configdata / heartbeat / directory / remote_entity / remote_mirror / saga / web / manager Mod 使用正式 `add mod` 代办；attribute feature 由模块启用并 `project sync`。实体还没有主 DAO 时执行 `roost add dao <Entity> --entity <Entity>`；模块有协议而工程还没有玩家接入时执行 `roost add access player --service <service>`。
2. **模块文件与自带实体**：先写模板；`entities` 声明的实体分配实体号并由模块提供 Entity / DAO，安装器补 lifecycle。已有实体、DAO 或 lifecycle 的标准落点被占用时拒绝，不接管业务文件。
3. **状态**：把模块的状态字段追加到实体主 DAO 的**末尾**。类型是模块自带的嵌套结构体（`db/def/<module>.go`）。
4. **组件与附加 DAO**：把模块组件接到实体上；`daos: [{field: combatState, type: CombatDAO, tag: combat_state}]` 追加独立 DAO 的聚合声明，复用同一份实例的加载、事务与恢复。字段/集合被占用时拒绝。`sync_packer` 只接明确的模块视图工厂，已有业务 packer 时拒绝覆盖。
5. **记录**：在 `roost.yaml` 的 `modules.<name>` 记下这个模块拥有的文件、字段、分配到的号、目标 `service`、`requires`、可选 `runtime` 与 `config` 与登记的 `managers`（清单的 `managers` 在第 2 步之后加进 `game/managers/managers.go` 的 `Managers()` 列表，见“后台循环：manager”）。
6. **生成**：运行全部生成器。自带实体时同时刷新 owner / handler / shutdown 接线；有 `runtime` 时生成服务适配层。自身同步在 packer、附加 DAO 与模块文件全部就位后开启，并在同一暂存树补齐推送协议。全部生成物与需刷新配置一起暂存、提交，失败不会留下半套接线。

模块可用 `services` 声明独占的新业务服务；`existing: true` 只给已存在服务追加 Mod/RPC 及缺少的配置段，不能接管实体所有权或覆盖 `service.go`。新服务模板、开发/生产示例配置及 Kubernetes Secret 示例的修改都纳入安装失败回滚。

两个模块之间的**联动文件**在第 4 步之后写：这次装的模块与工程里已有的（或同一次装的）模块凑成一对、而这一对有联动时，把联动文件写进工程，归属记在拥有它的模块的 `with` 下。`plan` 与 `add` 的输出里是 `glue <模块> with <另一个模块>`。两个都早已装好的不补。

第 2～6 步任何一步失败，模块写过的业务文件与 `roost.yaml` 恢复原样。已安装的模块不再处理，重复执行没有变化。没有卸载命令：分配过的号与存储键不回收，要去掉一个模块时按 `roost.yaml` 里的归属清单手工删；先检查是否仍被其他模块依赖。服务不再包含任何 runtime 模块时，还需删除该服务的 `modules_gen.go` 并执行 `project sync`，让 bootstrap 恢复业务 `New()`；仍有 runtime 模块时由生成器重写适配层。

## 写一个模块

目录结构：

```
modules/<name>/
  module.yaml          清单
  files/<工程内路径>.tmpl   模板，按安装后的真实路径存放
```

### 自带实体

`entities: [Room]` 声明模块拥有的实体，`entity: Room` 仍表示组件/追加状态的挂靠目标，两者含义不同。每个自带实体必须有 `files/game/entities/<snake>/entity.go.tmpl` 与 `files/db/def/<snake>.go.tmpl`；实体号用 `{{ID:entity:Room}}`，所属服务用 `{{GAME_SERVICE}}`。实体包的 `lifecycle_gen.go`（`<包>.LifecycleFromRegistry`）由 `roost generate` 产出（v1.47.0 起），模板不要带 lifecycle 文件，`files` 也不能列 `lifecycle_gen.go`。

实体、DAO、lifecycle 都记入归属清单，并在模块安装的回滚边界内。它们不作为先执行、失败后保留的前置命令。实体号与其他号一样按最小空号分配，扫描已有代码与安装记录，已分配号不回收。依赖模块可以通过 `requires` 使用先安装的实体；需要追加状态时仍声明自己的 `entity` / `state` / `component`。

安装器在生成暂存区先同步服务归属，再生成全部接口；bootstrap、相关 shutdown 配置、模块源码和清单失败时一并回退。普通 `roost generate` 的行为不变，手工修改实体归属仍需 `project sync`。第一个使用者是 [room](room/README.md)；scene、monster、dungeon、terrain 同样复用，team 同样支持；alliance 尚未迁移。

### 服务级启动与停机

需要服务级资源的模块在 `module.yaml` 声明：

```yaml
runtime:
  package: game/modules/skillbook
  start: Start
```

工程内入口为 `func Start(*app.Registry) (func(context.Context) error, error)`。返回的停止函数可为 nil；启动失败但已有部分资源时，也要返回对应停止函数。启动入口在全部框架 Mod 启动后、业务 `Service.Init` 前运行，可以发布 Registry 能力。按名称稳定遍历模块，并先启动 `requires` 列出的依赖；业务先停，再按反向顺序停模块。模块不能在启动时依赖业务 `Service.Init` 才发布的能力。协议控制器由 `access.player Provide` 提前构造，不能在构造时要求模块 Start 才发布的 runtime；保存 Registry，在请求时查能力，就绪前明确拒绝。模块测试应遵循相同的构造 / 启动顺序。

安装器根据 `roost.yaml` 生成 `internal/service/<service>/modules_gen.go`，bootstrap 用 `NewWithModules()` 构造适配层。它嵌入实际 `*Service`，保留配置声明、Nest 接线等可选接口，**不改业务 `service.go`**。手动绕过 bootstrap 使用 `New()` 不会启动模块；嵌入工程应使用 `NewWithModules()`。`project sync` 与 `generate` 重写适配层，模块业务文件仍归工程。

App 在 Init 失败后调用 Shutdown，适配层只清理已经启动（包括部分启动失败）且提供停止函数的模块；业务 Init 被调用后即纳入清理。停机函数必须等待真实退出并遵守 ctx，返回错误时停止继续关闭依赖，保留回调；再次 Shutdown 从未完成处继续，不重复关闭已成功退出的模块。模块停止共享业务服务的停机时间预算，不自动增加超时时间。失败不会自动重启；当前一个服务实例只允许一轮 Init → Shutdown，调用方不能并发调用生命周期。

入口要跑在**托管的框架服务**的进程里时（登录入口 portal 跑在 account 的进程里），加一行 `framework`：

```yaml
runtime:
  package: services/account/portal
  start: Start
  framework: account         # roost.yaml 里 services.<名字>.framework 的取值
```

这时安装器不动业务服务的 `modules_gen.go`：bootstrap 在托管那个框架服务的 Mod 列表末尾加一个 `wiring/modulehost` 的 Mod（`kitmodulehost.NewMod("account", …, kitmodulehost.Module{Name: "portal", Start: portalModule.Start})`），在全部 Mod 启动之后、`Service.Init` 之前调入口，停机按反序。清单的 `needs.mods` 这时是对那个托管服务的要求（portal 的 `web` 加在 account 上，开发端口取 8080 + 它的端口块号），不是对业务服务的；模块的文件仍按落点写进工程，安装记录的 `service` 仍是业务服务。工程里没有托管那个框架服务的服务时，安装器在同一次安装里声明它（名字与种类相同，带上 `needs.mods` 里可代办的 Mod）；名字被业务服务占着时拒绝安装。自己手写 bootstrap 的工程要照着加这一个 Mod。

### 模块的配置：config

模块的规则数（每级经验、体力上限、榜名与周期、账本宽限、区服地址……）写成配置，不写成代码常量（维护者 D19 B，2026-11-14；R5 起）。清单用 `config:` 指出模块包里一个带 `config` tag 的结构体，写法与 Mod 的配置声明相同（`framework/app` 的 `SchemaOf` / `LoadConfig`，tag 见 `internal/configschema`）：

```yaml
config:
  package: game/components/profile   # 结构体所在的包：本模块 files/ 里的 game/components/<包>、game/modules/<包>，
                                     # 或入口在托管服务上的模块的 services/<框架服务>/<包>
  type: Config                       # 带 config tag 的结构体（导出）；跨键规则写在它的 ValidateConfig
  use: UseConfig                     # 同包的 func(Config)：进程启动时接收装载好的值；不写时只声明，模块在入口里自己读
```

```go
type Config struct {
	ExpPerLevel int64 `config:"profile.exp_per_level" default:"100" min:"1" example:"100" help:"每升一级需要的经验"`
}

var currentConfig modulehost.Value[Config] // wiring/modulehost：零值可用，没装载过时读到声明的缺省值

func UseConfig(value Config) { currentConfig.Use(value) }
func CurrentConfig() Config  { return currentConfig.Get() }
```

规则只在这个结构体里声明一次，之后：

- **安装器写配置**：从模板读出结构体的 tag（不编译；结构体与它用到的同包类型要写在能按 Go 解析的模板里，占位只放在字符串里），把标了 `example` 的键写进模块所在进程的开发配置、生产示例与 k8s Secret 示例（已有同名顶层段的文件不动）。`roost module plan` 列出声明的键（JSON 的 `config_keys`）。
- **接进 App 的配置声明**：bootstrap 把它交给 `wiring/modulehost` 的 Mod——入口在托管服务上的模块，就是装入口的那个 Mod（`kitmodulehost.Module{…, Config: kitmodulehost.ConfigOf[portalModule.Config](nil)}`）；装在业务服务上的模块，bootstrap 给这个服务加一个只带配置的 Mod（`kitmodulehost.NewMod("game", "", kitmodulehost.Module{Name: "profile", Config: kitmodulehost.ConfigOf[profileConfig.Config](profileConfig.UseConfig)}, …)`，按模块名排序）。于是 `--print-config`、`--print-config-schema`、`go run ./cmd/<服务> --check-config`、`roost config check` 与 doctor 都按它检查：键的类型、范围、枚举在键检查里，`ValidateConfig` 在 App 的跨 Mod 检查里（`app.ModConfigCrossChecker`），错误点名键；`roost config check` 对模块的键与业务服务自己声明的键一样经编译出的进程判断（退出码 3）。
- **装载一次**：进程启动时，这个 Mod 的 Init（本服务任何 Mod Start 之前）按声明解码一次，经 `use` 交给模块；模块代码只从 `CurrentConfig()` 读。没有装载过的进程（模块场景测试、工具）读到声明的缺省值，所以模块场景按缺省值写；测试换配置用 `UseConfig`，结束时换回旧值。

配置装在模块入口所在的进程：`runtime.framework` 的托管服务上的模块，结构体必须在 `services/<那个服务>/` 下；其余在 `game/` 下，装进模块的业务服务。业务服务因此多一个 Mod，停机预算（`shutdown.total_timeout`、部署的宽限期）多算一份 Mod 的保底，安装时一并刷新。只对新生成 / 新装模块的工程负责：旧工程的手写常量不迁移。现有使用者：profile（`profile.*`）、stamina（`stamina.*`）、leaderboard（`leaderboard.*`）、mailbox（`mailbox.*`）、portal（`portal.servers` / `portal.services`，只声明，入口在 Start 里读）。

### 后台循环：manager

不在 `runtime:` 里的后台循环（会话激活后的后台告知、换服受理之后的后台步骤这类）做成 **manager**（维护者 D22，2026-11-14）：代码写在 `files/game/managers/` 下（`package managers`），在清单里列出构造函数名：

```yaml
needs:
  mods: [manager]            # 必须写：服务没有 manager Mod 时安装器代办 roost add mod manager
managers: [NewLoginNotices]  # func() app.IManager，定义在 files/game/managers/ 下的模板里
```

安装器把 `NewLoginNotices(),` 加到 `game/managers/managers.go` 的 `Managers()` 列表末尾（已经有了不再加；`roost.yaml` 的 `modules.<name>.managers` 记下它），由 manager Mod 统一启停：依赖先启（`app.ManagerDependencyProvider`）、停机反序，停机时带着期限调 `StopWithContext`。manager 要做到：Start 里建好要用的东西并以能力名发布到 Registry（调用方用到时按能力名取，取不到就明确拒绝或丢弃，不自己另起协程）；Stop 不再接新的工作、取消在途工作的 ctx、在期限内等它们返回，期限先到时返回期限的错误（ManagerMod 会用新期限再停），不能无限等。

**启停先后**：manager Mod 排在 Nest、Remote（含预加载）、DataEngine（含预加载）、Redis、NATS、Saga、心跳这些基础 Mod 之后启动、之前停止（`wiring/manager` 的 `OptionalDependsOn`，服务没装的不算），所以 manager 排空在途工作时它用的依赖都还在；排空超期时 ManagerMod 返回期限错误，App 不再停这些依赖、不释放单实例锁。玩家接入的 Mod 在 manager Mod 之后启动、之前停止。Start 时 World 还不存在（见 `managers.go` 的注释）。

**就绪点交接**：后台工作什么时候能开始，manager 往往不知道（要等 Service.Init 建好场景、装好心跳，或等某个 RPC Mod 建完档）。这时 manager 只在 Start 里发布一个“宿主”，工作的发起方在自己的就绪点把工作交给它（取不到宿主就拒绝、不自己起协程），协程从此归 manager，停机由 manager 收。三处用法：换服的 Driver 把后台步骤交给 `Background`（rehome），RPC Mod 建完档、注册完 handler 后把恢复扫描交给 `activity.ScanHost`（activity_world / activity_alliance），服务在心跳装好之后 `Runtime.Start` 把 Node 交给 `cellworldhost.Host`（cellworld；服务仍在 Shutdown 里先停 Node，manager 兜底排空服务没停下的）。

**跑在别的服务里**：后台循环必须跑在模块声明的另一个业务服务里时（恢复扫描扫的是那个服务进程拥有的 Remote 实体），写在那个服务的声明下：

```yaml
services:
  activity_world:
    mods: [configdata, dataengine, etcd, manager, mongo, nats, nest, redis, remote_entity]   # 必须带 manager
    managers: [NewWorldActivityScan]   # 代码同样在 files/game/managers/ 下
```

安装器把 `gamemanagers.NewWorldActivityScan(),` 加到 `internal/service/activity_world/managers.go` 的 `Managers()` 列表末尾并补上 `import gamemanagers "<module>/game/managers"`（文件还没有时按生成器的样子先建出来，之后的生成不再覆盖；`roost.yaml` 记在 `modules.<name>.service_managers`）。

只对 manager 登记点在 `game/managers/managers.go` 的工程生效（v1.47.0 起新生成的工程）；业务把 `Managers()` 改成不是 `return []app.IManager{...}` 的写法时安装器拒绝，并说明要自己加哪一行。现有使用者：login（`NewLoginNotices`、`NewLoginPresence`）、rehome（`NewRehomeBackground`）、room（`NewRoomPresence`）、cellworld（`NewCellWorldHost`），以及跑在属主服务里的 activity_world（`NewWorldActivityScan`，activity_world 服务）、activity_alliance（`NewAllianceActivityScan`，alliance 服务）。

模块的玩家侧只安装到一个业务服务，依赖属于同一服务；工程没有运行 Nest 的业务服务（`-template lobby`）时，只有不要业务服务的模块能装（`ModuleSpec.needsBusinessService` 为假：不带实体、状态、协议、manager、saga、新服务、玩家接入，没有 `game/` 下的文件，入口若有必须在托管服务上——account_auth、portal），记录的 `service` 为空，`needs.uses` 的意思变成“工程必须已经托管这个框架服务”；这样的记录不属于任何业务服务，工程后来有了业务服务、装了依赖它的模块也照样成立。模块也可声明自己独占的新业务服务（如 alliance）。跨进程调用仍走框架 RPC，不是模块启动依赖。新增后台消费者还须按 App 的输入关闭契约登记 ingress，不能以取消 context 代替排空。`skillbook` 是首个使用者：只读目录不需要后台任务，客户端不再临时编译第二份目录。

### 清单

```yaml
name: wallet                 # 与目录名相同
summary: 一句话说明
requires: []                 # 先装的模块
conflicts: []                # 不能同装的模块
needs:
  mods: [nest]               # 业务服务必须有的 Mod（写了 runtime.framework 时：托管那个框架服务的服务必须有的）
  features: [protocol, entity, dao, errcode]
  uses: []                   # 业务服务必须 uses 的托管框架服务（rank、mail……）；工程没有时安装器声明并接上
  uses_rpcs: []               # 模块新增的业务 RPC，安装器接到目标业务服务
entity: Player               # 状态与组件挂在哪个实体上
entities: []                 # 自带实体名字；与挂靠既有实体分开，见上文
state:                       # 追加到主 DAO 末尾的顶层字段
  - field: Wallet            # 以模块名开头
    type: WalletState        # 模块在 db/def 里定义的嵌套结构体
    store: wallet            # 存储键，以模块名开头，发布后不要改
    dao: persist,sync
    comment: 写进 DAO 定义的注释
component: Wallet            # 挂在实体上的组件
components: []               # 自带实体的其他组件名，安装时分配类型号
services: {}                 # 模块独占的新服务；mods/rpcs/entities/managers，已有同名服务拒绝接管
sagas: []                    # name/steps/routed/receipts；定义与实体回执原子安装，业务由 runtime 提供
config:                      # 模块的配置结构体（见“模块的配置：config”），可以不写
  package: game/components/wallet
  type: Config
  use: UseConfig
managers: []                 # 后台 manager 的构造函数（见“后台循环：manager”），安装时登记进 game/managers/managers.go；
                             # 跑在模块声明的别的服务里的写在 services.<服务>.managers
timer_types: []              # 实体内的持久定时器类型名，例如 turn 的 [TurnDeadline]
protocols: [WalletSpend]     # 模板里 {{ID:protocol:<name>}} 用到的名字
errcodes: [wallet_short]     # 模板里 {{ID:errcode:<name>}} 用到的名字
access:                      # 要求的玩家接入形态，由安装器代办（见下）
  transport: tcp             # 没有玩家 TCP 接入就先 roost add transport tcp
  self_sync: true            # 打开 access.player.self_sync：标了 sync 的字段推给玩家本人
replaces: []                 # 要接管的生成桩（见下），必须也在 files/ 里
next:                        # 安装后提示：安装器不代办、要工程自己做的事；plan / add 在这次要装的模块下列出
  - "roost config enable player-tcp"
with:                        # 与别的模块的联动（见下），文件在 with/<另一个模块>/ 下
  enter:
    summary: 一句话说明这组联动做什么
    requires: []             # 这组联动另外还要装着的模块（三方联动，例如 portal 的 with.enter 要 login）；最后装上的那个装上时写
    verify:                  # 可以不写
      packages: [./game/modules/chat]
      run: ^TestWithChatEnter      # 必须以 ^TestWith<本模块> 开头
      pass: 2
verify:
  packages: [./game/handler]
  run: ^TestWallet           # 只在模块自己的测试文件里挑（见下“verify 跑哪些用例”）
  pass: 8                    # 恰好这么多条通过、零跳过
```

`replaces` 用于生成器建一次、默认拒绝一切、留给项目实现的文件——认识两种：托管服务的 `internal/service/<name>/collaborators.go` 与玩家 TCP 的鉴权桩 `internal/access/player/tcp/auth.go`（安装器的 `generatedStubKinds`；工程还没有 TCP 接入时，桩由前置命令先生成、随即被替换，plan 照样列出）。安装时只有它仍是没改过的生成桩才替换；业务改过就拒绝安装。chat 模块用它接管 chat 服务的协作者。替换后的文件里不要再出现 `is not configured` 这句话：`project doctor` 靠它判断“还是拒绝桩”。

`next` 是装完马上要做的那几步（每条一行，至多 8 条、每条至多 240 个字符，只替换工程名字占位，不能带 `{{ID:...}}`）。`roost module plan / add` 把它们打印成 `todo:` 行，JSON 里是 `modules[].next`；安装器从不执行它们，已装的模块不再提示。完整说明仍写在模块的 README 里。模块可以带 `cmd/<名字>/` 下的命令（login 的 `cmd/accountctl`），与别的模板一样按落点安装；落点已有工程自己的文件时拒绝安装。

`with` 是模块之间的联动：`modules/<name>/with/<另一个模块>/<工程内路径>.tmpl`，两个模块都装着时才写进工程。联动接到对方留的两种接口上（2026-11-16 起）：

- **实体事件**（事务之内）：对方在同一个实体上 `Publish(event.X{...})`，联动文件在本模块自己的组件包里写一个带 `//roost:listen [priority=N]` 的方法 `On<X>(ev event.X) error`（例如 task 的 `with/checkin/game/components/task/task_checkin.go` 监听 `event.CheckinClaimed`），由 `roost generate` 登记到挂这个组件的实体上；与对方的写入同一笔事务，返回错误让对方那一次操作整笔回滚。拦截类事件（`event.TeamJoining`、`event.RoomJoining`……）的监听只读、返回带码错误表示拒绝。新联动先找对方 `game/event/<模块>.go` 里现成的事件，不要再写登记表。契约见 [Nest 与实体 §3A](../docs/framework/guide/02-nest-entity.md#3a-实体事件)。
- **登记函数**（事务之外，或不是“发生了什么”的扩展提供方）：对方提供登记函数，联动文件在本模块自己的包里用 `init` 登记。事务外的放在不依赖任何 controller 与实体的小包里（enter 的 `game/modules/login.OnEntered`：失败只记日志；`OnEntering`：返回错误就否决这次进入，所以要返回带码错误；rehome 的 `OnApplying` / `OnLeaving` / `OnArrived`；leaderboard 的 `OnSubmitted`）；扩展提供方如 mailbox 的 `RegisterMailboxGrant`（一种附件怎么发）、attribute 的 `OnAttributeGear`、actor 的 `OnActor`。一个登记点分成“纯函数的一半”与“实体上的一半”时两处都要登记（mailbox 的附件种类：校验在 `game/modules/mailbox`，发放在组件包）。

规则：
- 联动文件归写它的模块所有，放在这个模块自己的包里，只 import 对方的登记点包或 `game/event`；对方不认识它。
- 登记点只在 `init` 里登记、之后只读；这是“不用进程级全局变量”的唯一例外，与组件工厂的登记同理。登记点的包不 import controller 与实体包，谁都能 import 它而不成环。
- 联动文件只能用模块已声明的号（它可能在模块装好很久之后才写进工程），不能申请新号、不能加状态字段。
- 联动自带的场景以 `TestWith<本模块>` 开头，单独计数（`roost module verify` 里是 `<模块>+<另一个模块>`），两个模块各自的场景数不随对方装没装而变。
- 整个模块库里没有两处写同一个落点（目录校验会拒绝）。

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

### 必须遵守的约定

- **模块可以做全、做复杂，但简单用法必须照样能用**（维护者 2026-11-11）：game-demo 里有的能力（查配置表、分赛季、一次请求带回多样数据……）做进模块，不为了“简单”砍功能；全新的 `-template game` 工程不做任何配置直接 `roost module add <模块>`，缺省就要能工作、验收全绿，复杂能力在此之上填数据或打开。判断一个功能放不放进模块：放进去之后，不用它的简单工程会不会被迫多做事——不会，就放进模块。工程要改的规则与数据放进归工程所有的业务文件（或模块自带的配置表），逻辑文件不带规则。

- **状态自带**：只动自己的状态结构体，不往别的模块的结构体里加字段。挂在已有实体上的状态一律是嵌套结构体，不新建 DAO。
- **同步按顶层字段决定**：默认持久并同步，`dao: nosync` 只落库，`dao: nopersist` 只同步；`dao: persist` / `dao: sync` 不关闭另一项。既有客户端可见状态又有服务端账本的模块写两个字段（wallet 就是）；有“别的玩家也能看”与“只给本人”两种状态的模块同样写两个字段（profile 就是：名字等级一个、经验一个），工程的同步视图按顶层字段挑。嵌套类型内部的字段只写 `store` 键。
- **号不写死**：协议号、错误码、组件号一律用 `{{ID:...}}`。
- **模块可以带配置表**：把 `configs/schema/<表>.go` 与 `configs/table/<表>.csv` 当普通模板放进 `files/`，清单 `needs.features` 加 `config`；表的登记、CSV 转换与 `generated.<表>ByID` 访问器由 `roost generate` 产出，不需要安装器另做什么。表名全库唯一；工程已有同名的表时落点被占用，装不了。读配置表的模块，场景测试带自己的表（只登记自己那张，写到临时目录），装载后把缺省 Store 与 `fctx.RuntimeConfig()` 一起换回（照 `modules/bag` 的测试）；依赖它的模块的测试同样要先装表。
- **功能包在 `game/modules/<包>/`**（维护者 2026-11-15）：工程的 `game/` 只放固定的框架层（`components`、`controllers`、`entities`、`event`、`handler`、`managers`、`view`）与 `game/modules/`。模块自己的包（入口、规则、钩子登记表、服务级 runtime）一律放 `files/game/modules/<包>/`（子包照样往下嵌，如 `game/modules/alliance/runtime`），import 写 `{{MODULE}}/game/modules/<包>`；`game/modules/` 只是目录，不放文件。`runtime.package` 写 `game/modules/<包>`（或托管服务的 `services/<服务>/...`）。落点不合规则的清单在加载时就被拒绝（`validateModuleGamePath`）。
- **文件名带模块名**：`db/def/<module>.go`、`internal/errors/<module>.go`、`game/handler/<module>_<handler>.go`、`protocol/def/<module>_<protocol>.go`。协议与 Nest handler 一个一个文件（`roost generate` 按文件名找它们）。
- **game/controllers 是一个包**（维护者 2026-11-16）：`Controller`、`FromRegistry` 与推送辅助（`PushToPlayer`、`LookupPlayerTransport`、`PlayerTCPCapability`）在生成的 `game/controllers/controller.go`，模块不再带自己的 controller.go。模块的全部 `Handle*` 方法写在 `files/game/controllers/<module>.go` 一个文件里，测试在 `<module>_test.go`；联动文件是 `with/<对方>/game/controllers/<module>_<对方>.go`（测试 `<module>_<对方>_test.go`）；子目录与别的文件名在清单加载时被拒绝。包级名字带模块前缀（`chatToPush`、`ServertimePushNow`），同包不能重名。模块自己的依赖不加 Controller 字段：无状态的每次从 `Registry()` 取，有状态的（在线名单、缓存的推送面）用 `moduleState(c, "<module>", func() *state {...})` 懒建，一个 Controller 上只建一次。
- **game/event 只放事件定义**（2026-11-16 起的第七个固定层）：模块只能放 `files/game/event/<module>.go`，联动文件不能放；这个文件只能 import 标准库与 `{{MODULE}}/db`，事件里只放值。
- **组件包写法**（2026-11-16 起全部模块）：组件逻辑放 `game/components/<module>/`，主文件与包同名（`bag/bag.go`）；`//roost:component type={{ID:component:<X>}}`、`CompType<X>` 与 `entity.RegisterComponentFactory` 也在组件包里，清单写 `component_package: game/components/<module>`，安装器在实体上挂 `<x> *<module>.Component \`comp:"<module>.CompType<X>"\``，实体包里不再有 `<module>_component.go`、类型别名与 `I<X>Entity`。组件经宿主接口 `Owner`（`entity.IThreadSafeEntity` + view 里的 `<X>Holder`）拿状态与宿主能力；Holder 里除访问器外列出的宿主方法由实体实现——只交出 DAO 字段的由 `roost generate` 写在 `<实体>_gen_wire.go`，其余手写在 `files/game/entities/<实体>/<module>.go`。handler 收生成的窄接口 `view.I<X>Entity` 并调 `target.<X>()`；挂在几种实体、归属不同服务的组件写 `target=<实体>`。同一个组件挂在几种实体上只用一个类型号（`activity_alliance` 经 `component_package` 挂 activity 的组件，不再分配号）。场景里用测试内的第二个实体证明能挂上去（`Test<Module>SecondHost*`）。
- **托管框架服务的手写文件**（v1.47.0 起）：collaborators、渠道等放 `services/<服务>/`（如 `services/account/`、`services/chat/`），HTTP 入口放 `services/account/portal/`；`runtime.package` 在 `services/<服务>/` 下时必须写 `runtime.framework: <服务>`。
- **自己的 controller 域**：`//roost:protocol ... handler=<module>`，不往别的模块的 controller 里加方法。
- **跨模块协作**：依赖的模块（`requires`）的组件在同一个实体上时，在自己的组件里直接调用它（同一把实体锁、同一笔事务，见 checkin 调 wallet）；不在同一个实体上时用多实体 Nest handler。不依赖对方、只是“对方也装着时顺带做一件事”，用联动文件接到对方的登记点上（见上）。不用进程级全局变量保存业务状态。
- **测试只断言自己的事实**：同一个 DAO 上还有别的模块的字段。例如断言“我的字段同步、我的账本不同步”，不要断言“同步字段恰好是这几个”。测试替身（getter、提交器）自己带一份，不借用别的模块的测试文件——那些文件归工程所有，可能被改。
- **长期“只做一次”记在自己的状态里**：每日、每局、每个订单这类周期性发放，先判自己的状态再调 `Wallet().Add`；不要拿递增的键去占货币的去重窗口（它只留最近 128 次）。
- **日界用业务日**：`clock.BusinessDay(time.UnixMilli(nowUnixMilli))`，不自己除以一天的毫秒数。
- **`verify.pass` 数的是顶层场景**：`roost module verify` 只数第一列的 `--- PASS` 行（一个顶层测试一个场景），`t.Run` 的子测试是同一场景的几种情形、不另算；任何一层的 `--- SKIP` 都算跳过，要求为 0。
- **verify 跑哪些用例**（维护者 2026-11-17）：只运行、只统计模块装进工程的那些测试文件里的用例。用例名从 `roost.yaml` 记下的模块文件（`modules.<name>.files`；联动是 `with.<另一个模块>` 下记的文件）里读出——`_test.go`、按当前 GOOS / GOARCH 与构建约束会编译的（带 `integration` 一类标签的真实依赖用例不在其中）、名字匹配清单 `run` 的顶层 `TestXxx(t *testing.T)`——再拼成精确的 `-run '^(A|B|…)$'` 在 `packages` 里跑。工程自己的测试即使与模块场景同前缀（回合 PvP 的 `TestTurnPVPRealTimerRecovery` 之于 `^TestTurn`）也不会被运行或计数，不用为此加构建标签；模块的测试文件被工程删掉时条数对不上、verify 失败。
- **模块场景先装工程的配置表**（维护者 2026-11-17）：安装器在每个放了模块测试文件（含联动的测试文件）的包里写一份公共夹具 `roost_config_data_test.go`（已经有就不动，之后归工程所有），它的 `init` 按 game 进程正式启动的方式装载工程的 `configs/data`（生成的 `RegisterGeneratedConfigData` 登记全部表，从 `configs/data` 装载一次，发布成进程当前配置）。所以工程挂在模块流程上的业务——例如 enter 的 `EnterFirst` 监听里发道具表里的道具——在模块场景里读到的是工程的表；模块的测试要特定的表时照旧自己装、结束时换回（换回的就是工程的表），要“没有装载配置”的情形显式 `SetDefaultStore(nil)`（bag 的 `TestBagWithoutALoadedItemTableRefusesEveryGrant`）。模块测试不要再各自装工程的表。
- **持久级别**（维护者 2026-11-18）：模块里不用 `durability=strict`。写 handler 用缺省 async——标记只写 `//roost:nest rollback=undo`（或裸 `//roost:nest`），不写 durability；只读 handler 写 `durability=memory`；回复后马上对外部系统做确认的写用 `durability=pipelined`（等 fsync 才回复、实体锁在入队后先放；purchase 的 `PurchaseGrant`、mailbox 的 `handlerMailboxClaimReward`），saga 步骤以及 saga 步骤直接调到、结论要先持久再交给协调器的写也用 pipelined（alliance：原生步骤 `AllianceDebit` / `AllianceCredit`，联盟服务一侧的建盟、捐赠、守卫预约、领奖与撤销领奖）。工程写了非空的 `nest.pipelined.allowlist` 时要把这些 handler 列进去（生成配置是 `[]` = 全部允许；框架只自动补 saga 原生步骤）。`strict` 仍是框架能力，工程自己的 handler 可以显式选择。async 的含义（[Nest §4](../docs/framework/guide/02-nest-entity.md#4-提交与回复)）：回复时这笔事务已整条写进本进程的 WAL 文件（在操作系统页缓存里），还没 fsync，组提交在 `dataengine.wal.group_commit_interval`（不写取 10ms）内刷盘。代价与兜底：
  - 进程崩溃（kill -9、panic、OOM）不丢已回复的修改，重启后从 WAL 恢复；整机掉电、内核崩溃、虚机被强停时，最后一个组提交间隔内已经回复的修改可能丢失。WAL 只丢尾部：丢了一笔就不会留下它之后的提交，一笔事务里的几个实体一起丢或一起在。
  - 兜底是 WAL 恢复加模块已有的业务幂等键（请求键、回执、账本、序号与游标）：调用方用同一个键重试，丢掉的那笔重新执行一次，而不是执行两次。
  - 回复之后紧接着对外部系统做的确认（让别的服务标记已领、删掉队列里的快照、登记占用）在掉电时可能比 async 的本地修改“活得久”：这类写用 pipelined。purchase（删待发快照）与 mailbox（`CommitClaim`）已这样做（维护者 2026-11-18，[证据](../docs/maintenance/evidence/purchase-mailbox-durable-ack-20261118/README.md)）。其余还有这种依赖的模块在自己 README 的“一致性”里写明（naming、rehome；gacha 的已展示结果），风险汇总与 2026-11-18 的核对见[证据](../docs/maintenance/evidence/modules-async-20261118/README.md)。
  - Remote 托管实体（alliance、facebook、team 的 Team）上的 async 写不等 Remote 投影结论就回复，别的进程读到它要等投影；saga 相关的 pipelined 写在 Remote 实体上走 strict 路径，回复仍在 Remote 持久结论之后。
- **回滚统一走 DAO**：组件不保存事务会改的状态，不登记 undo。
- **业务时间**：handler 的最后一个参数写 `nowUnixMilli int64`，由 Nest 填这条消息冻结的业务时间；测试用 `clock.SetSource` 拨。

### 写的顺序

最省事的做法是先在一个真实工程里把功能手写出来、跑通，再搬成模板：

1. `roost project new demo -module example.com/demo -template game --skip-deps`，`go mod edit -replace` 指向本仓库。
2. 用 `roost add component / protocol / errcode` 和手写把功能做完，`roost generate`，写场景测试并跑通。
3. 把业务文件拷到 `modules/<name>/files/`，加 `.tmpl` 后缀，把 module 路径换成 `{{MODULE}}`、把号换成 `{{ID:...}}`。
4. 写 `module.yaml`。
5. 在全新工程上 `roost module add <name>` 与 `roost module verify`；再和别的模块一起装一遍。

## 改这里的东西之后

```sh
GOWORK=off go test -count=1 -run 'TestModule|TestAppendDaoFields' ./codegen/internal/roost
bash scripts/test-modules-generated.sh
```

第一条包含在生成工程上真实安装并验收的用例（约一分钟）。第二条是发版门禁里的那一条：全新工程、自定义 module 名、逐个模块安装、组合安装、重复安装无变化。

## 从配方创建工程

```sh
roost project new mygame -module example.com/studio/mygame -recipe casual
roost project new arena -module example.com/studio/arena -recipe turn-pvp
```

配方以 `game` 为底，复用同一个模块安装器、自动联动、ID 分配和自身同步；可用 `-services arena` 指定业务服务名。不能与 `-template game-demo` 混用。托管框架服务只带模块用到的：casual 是 account（login、portal）与 mail（mailbox），turn-pvp 是 account、match（matchmaking）与 rank（leaderboard）；要别的加 `-framework`。所有文件在新工程的暂存树里完成，失败不留下半个目标工程。已装模块仍由 `module list / verify` 管理，配方不是第二种可重复安装的模块。

- `casual`：enter、wallet、checkin、task、stamina、shop、bag、mailbox、login、portal、servertime；新玩家 100 金币写在 `game/entities/player/recipe_first_enter.go`：Player 上 `//roost:listen priority=30` 的 `OnEnterFirst` 监听首次初始化事件 `event.EnterFirst`，在建档那笔事务里发放。重复进入不再发；提交失败时余额与初始化标记一起回滚。
- `turn-pvp`：enter、profile、room、turn、leaderboard、team、matchroom、matchmaking、login、portal、servertime；客户端 MatchEnqueue → MatchStatus → RoomJoin → TurnStart → TurnEnd。没有替业务假设胜负规则、排行榜结算或客户端开房授权。

两者使用 login 模块认证器，支持进服票据与 session 令牌；错误承载服、在途迁移在进入前带码拒绝。账号票据与角色号由 account/Redis 提供，角色名与建档归 game。开发 TCP 已开启，account 开发配置带 dev-recipe-local 与本机目录；生产渠道验签与生产监听仍由工程配置，开发值不进入生产/Secret 示例。操作顺序和边界写入新工程的 `RECIPE.md`，规则文件归业务所有，后续 sync 不覆盖。

`event.EnterFirst` 由 `game/modules/login/enter_first.go` 的 `GrantFirstEnter` 在原来的 `firstEnter` 之后发布，监听执行完才写初始化标记。监听在同一把 Player 锁内，只改该玩家 DAO，禁止 I/O / 发消息，失败返回错误交给 Nest 整笔回滚。不要把它与事务外、失败只记录日志的 `game/modules/login.OnEntered` 混用。

配方验收入口：`GOWORK=off go test -count=1 -run '^TestRecipe' -timeout 15m ./codegen/internal/roost`。生成两个自定义 module/service 的工程，配方场景分别 7 / 6 条（真实 TCP + Robot 传输 + PB + Nest，以及休闲配方首次发放/回滚），再做模块 verify、build、vet 与漂移检查；Account 使用真实服务与内存存储，邮件/排行客户端及持久提交是替身。两份配方另有单机真实进程登录演练；边界与复跑见[记录](../docs/maintenance/evidence/recipes-login-20261112/README.md)。没有把这次登录演练算作全玩法、自身 Sync 解码或跨机故障验收。

## 模块的持久定时器

清单写 `timer_types: [TurnDeadline]`，同时声明 `entity` / `component`；模板以 `{{ID:timer:TurnDeadline}}` 定义显式 int32 常量。安装器复用已有的实体定时器，缺失时补同一套组件、DAO 节点与 bootstrap 驱动。模板中的 `{{TIMER_COMPONENT}}` 是实际定时器组件的 PascalCase 名，支持项目自定义组件名。

模块在实际定时器组件上实现 `register<模块组件>Timers(*entitytimer.Handlers)`；安装器按语法树把调用追加到业务登记函数（只允许直接顺序登记，不在未知控制流后插代码）。构造阶段只绑定定时器组件的方法，真正触发时再找其他组件；不能依赖组件构造顺序。

类型号按实体分配，从 1 起避开已有 int32 常量、静态 Register 实参、`timers.<entity>.types` 和已安装记录；新组件的示例占 1。无法静态确定时拒绝。不要把登记表交给外部函数或缓存起来后再登记；本包显式接收 `*entitytimer.Handlers` 的登记方法可互相调用。已分配的号不回收，作用域写入 `modules.<module>.timer_entity`；归属与 types 不一致时清单校验失败。普通工程级 `roost id next` 不分配 timer 类型。

该步骤属于模块安装事务：类型号、DAO / Entity 改写、业务回调登记与生成接线一起回滚。`plan --json` 的 `timer` 列出作用域、复用/新建和最终定时器定义。首个真实使用者与完整边界见 [turn](turn/README.md)。
