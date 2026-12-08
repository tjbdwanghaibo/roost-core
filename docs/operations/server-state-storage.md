# 区服状态存储盘点：开服、入口与人数

**结论：不要按 Redis 键整条搬。** 现在 account 用 Redis 的两份不同数据回答“有哪些区服”和“这个服最近报了什么地址、负载”。前者是持久目录，后者却把临时地址、人数样本和标签放在同一条心跳里。盘点时样本是连接数；新版本从 05 起改为去重 PlayerID，键和 TTL 未变。etcd 已有**进程发现与单实例锁**，并不是 Portal 现在的区服目录。建议分别选择：开服配置用**无租约的 etcd**，实例公布的客户端地址用 **etcd 租约**，人数用 **Redis 业务统计**。没有实现的统计不是待搬的键。

依据：`main` 的 `0d37d67c`，包括框架、服务装配、生成器、模块及 demo 模板；模板表示安装相应模块后的默认行为，不代表某套部署已经启用。原始盘点未创建键或迁移数据；随后已确定的选项及 05 的新版本实现单列如下。下文 `A` 指部署自己的 `account.key_prefix`（必填，无通用默认值）；`sid` 指逻辑区服号，除非明确写“实例”。

## 已决定的方向（01–11）

下表各项的“现状”均指盘点基线，并非已经切换数据源。01–11 的建议方向已认可；12–18 是供参考的独立议题，没有随本次确认一起批准。

- **01–04**：区服卡片、开放状态、索引语义和合服别名属于持久运营目录，目标是**不带租约的 etcd**；动态公网 TCP/WS 地址才随实例租约过期。迁移设计须联审 01–03，不能只改 Portal 读侧。停服不删目录，过期不改运营状态，静态保底与读错语义不变。
- **05、09**：`Load` 的目标口径确定为**一个承载服内同时在线的不同 PlayerID 数**，在 Redis 保存有时效的样本。一个有效 PlayerID 即使有多个连接只计一次；断掉一个连接、仍有该玩家的其他活连接时不减；尚未完成认证和没有有效 PlayerID 的连接不计。它不是 SessionID 数、游戏账号数，也不是把别名服各行相加。连接数仍可独立用于监控。新 `login` 的动态上报和 `Portal` 区服清单用 `load_known` 区分：`true, load=0` 才是确实无人；无标记或 `false` 是未知，TCP/WS 地址和标签仍可用。不换算旧连接数。已有工程若要新口径，需要同时更新 game 的统计/上报与 account/Portal 的读取和展示；也可以停留旧版。
- **06–08**：标签按语义区分持久运营、实例临时及负载派生三类；不默认把现存标签改为永久。静态保底、游戏/服务目录及非区服入口先保留配置，没有确认把它们也搬进 etcd。
- **10–11**：注册和建角是两种不同的 Redis 业务统计。注册以有效身份绑定的游戏账号为依据，不数发号器或登录请求；当前本服建角数以已发布、当前绑定本服的角色为依据，不数占位。是否另做跨游戏身份数、跨服汇总或历史累计，要有单独需求，不能拿一个数字替代另一个。

本次确认**不等于批准执行生产数据迁移**。迁移时序、回填/核对、读写权威切换和回退窗口需另行安排。

## 一、逐项选择：传统 game 区服与客户端入口

| 编号 / 事实 | 盘点基线：存储、期限 | 基线谁写 → 谁读 | 数据归属建议（迁移未实施） |
|---|---|---|---|
| 01 区服卡片与开放状态 | Redis `A:srv:<sid>`，版本化、无 TTL。`ID/Name/Region/Service/Status/UpdatedAtUnix`；`open/maintenance/full/closed` 是运营设置，`full` 不是由人数算的。`UpdatedAtUnix` 是更新时刻，不是首次开服时间。 | 运维 `accountctl upsert-server` → `GetServer/ListServers`、Portal、建角和进服。工具直连 account 的库，不是管理 RPC；生成的开发启动脚本也会有条件调用它。 | **etcd 持久**。重启、停机或租约丢失都不应抹掉服号和状态。`open` 且未合服才接受新角色；不要把 `maintenance/closed` 改解释成踢走老角色。 |
| 02 区服清单索引 | Redis `A:srv:0` 的 `GameServer.Listed`，保留键、无 TTL。多个 game 服务共用全局正服号，最多 1024 个；索引只增不减，关服不删除。 | `UpsertServer`、`MergeServer` 补登记 → `ListServers` 先读索引，再逐个读记录并排序。 | **随 01 放一起**。若用 etcd 前缀列举，可选择不再单存索引，但要保留公开列表、容量及一致性契约。现状先 CAS 写索引后写记录，非原子；缺记录会跳过，旧有无索引的记录不会凭空出现在清单。 |
| 03 别名合服、承载与操作备注 | 与 01 **同一条** `A:srv:<sid>`：`MergedInto` 是正向权威；`MergedFrom` 是辅助反向索引；`MergedAtUnix/MergeNote` 是最近一次操作记录。没有独立审计日志。 | 离线 `MergeServer/UnmergeServer`（demo `accountctl` 扩展）；`UpsertServer` 保留这些字段 → account 的 `servingServer`、Portal、Gate/嵌入接入、game 启动 `ServingGuard`。 | **etcd 持久，但需与 01/02 联审**。合服保持一跳、源服关闭；解合服不自动开服。别名不改玩家 ID、绑定服或名额。不要把它改成一个会过期的实例重定向。 |
| 04 动态公网入口 | Redis 哈希 `A:presence`，field 是 `ServerID`，`Addr` 为 TCP `host:port`，`WSAddr` 可空。地址不是监听 `0.0.0.0`，可能指向 Gate 或外部负载均衡。 | game 的 `NewLoginPresence` → `Accounts.ReportServerPresence/WithdrawServerPresence` → account → `ListServerPresence` → Portal。 | **etcd 带租约**。只在发布者续约时有效；标清哪个实例有权撤销。不能直接把已有发现里的 `ServiceInfo.Addr` 当客户端 TCP/WS 地址。 |
| 05 `Load`（基线为连接数，新版见上方） | 与 04 **同一个 Redis 哈希字段、同一到期时刻**，是单服最新样本，不是独立在线计数键。没有接入能力时上报 0。 | 同一 manager 每次报告前调 `access.player.tcp.SessionCount()` → account 不解释，Portal 原样返回并交给工程的推荐规则。 | **Redis，短期样本**。05 与 09 已确定按承载服去重 PlayerID。保留采样新鲜度，不能因旧样本为 0 判定服已停，也不能因负载大改写 `Status`。 |
| 06 `Tags` | 同一 `A:presence` 的 `Tags`，来自 `login.presence.tags` 配置，和地址、负载一起覆盖和过期；当前默认写侧并不按人数计算标签。 | game 配置 → 心跳 → Portal/自定义推荐。 | **按语义待定**：常驻运营标签可随 01 持久；仅在本次上报有效的标签可随 04；若日后按负载计算拥挤标签则是 05 的派生值。不要把原有带期限的标签默认为永久。 |
| 07 静态保底地址 | **配置文件，无独立存储**：`portal.servers`、`portal.websocket_servers` 分别保存 `sid → TCP/WS`；没有 TTL。 | 部署提供配置 → Portal 启动构造静态目录 → 区服列表与进服。 | **保留配置**，或单独选择 **etcd 持久** 做可运维的固定入口。它是“没有动态条目”时的保底，不是租约，更不是发现服务故障时静默成功。 |
| 08 游戏、服务及非区服入口 | **配置，无独立存储**。`account.games/default_game` 定登录游戏及 token 策略；`account.services` 列 `name/kind`（game/lobby/relay）；`portal.services` 是**服务名**到客户端地址，如大厅 HTTP。服务目录不等于区服卡片，lobby/relay 没有传统区服。 | 部署 → account 登录、签验 token / `ListServices`；Portal 按服务过滤 `GameServer.Service`，并把配置的服务地址放入 `services` 响应。 | **先保留配置**；若需要在线维护，固定服务入口/目录可单选持久 etcd。不要把游戏账号身份域、服务名和区服号合成一个键。 |

**复核入口：** [区服类型与别名字段](../../service/account/types.go)、[Redis 键与 TTL](../../service/account/redis_store.go)、[生产装配](../../wiring/account/account_mod.go)、[Upsert/角色准入](../../service/account/service.go)、[索引与读失败语义](../../service/account/servers.go)、[合服写入顺序](../../service/account/merge.go)、[启动自检](../../wiring/account/serving_guard.go)、[accountctl](../../modules/login/files/cmd/accountctl/main.go.tmpl)、[开发启动生成器](../../codegen/internal/roost/render_dev_run.go)、[demo 运维扩展](../../demo/cmd/accountctl/operator.go.tmpl)。游戏与服务分别见 [GameSpec](../../service/account/game_token.go)、[ServiceSpec](../../service/account/services.go)。

### 04–07 为何必须拆开看

- **实际写侧：** [login 模块清单](../../modules/login/module.yaml) 装入 [心跳 manager](../../modules/login/files/game/managers/login_presence.go.tmpl)。没配 `login.presence.addr` 就不报告；配置后启动立即报，以后默认每 10 秒报，间隔可配 1–200 秒，期限为间隔三倍（向上取整到秒，默认 30 秒）。显式 `ws_addr` 优先；未配时仅在本进程启用嵌入式 WS 监听时从公网主机及 WS 端口、路径推导，独立 Gate 或 TLS 终结地址不能靠猜。报告失败下轮重试，正常停止先停循环再按 sid 尝试撤销，失败靠到期。
- **实际存储：** [RPC 契约](../../service/account/account_rpc.go)、[服务校验](../../service/account/presence.go) 和 [Redis 脚本](../../service/account/redis_presence.go)。account 接受 1–600 秒，不要求先有区服记录。`A:presence` **键本身不设 TTL**：值是“到期毫秒 + 分隔符 + JSON”。Lua 用 Redis `TIME` 判期限；列表只过滤过期值，不删除；写入未出现过的 field 时才清理过期 field 并检查名额，撤销用 `HDEL`。所以 `HLEN` 既不是活服数，更不是人数。上报以 sid 为键覆盖，没有按实例求和，也没有撤销时的实例代次比对；未注入共享存储的服务还有进程内实现。
- **实际读侧：** [Portal `servers/enter/addressOf`](../../modules/portal/files/services/account/portal/portal.go.tmpl) 先以 account 清单决定有哪些服。只有心跳没有区服卡片，不列；只有卡片没有地址，仍列。清单角色按**绑定服**调用 `RoleOnServer`；地址、负载、标签按**承载服**找；进服用 `IssueEnterTicket` 回的 `ServingServerID` 找地址。两个别名指到同一承载服时，不能把两行 `Load` 相加。
- **回退不是容灾吞错：** 默认 [组合目录](../../modules/portal/files/services/account/portal/portal_directory.go.tmpl) 把动态层叠在[静态配置](../../modules/portal/files/services/account/portal/portal_config.go.tmpl)上。TCP/WS 各自取后层非空地址；负载和标签取后层整项。动态记录已过期/不存在，可用静态；有动态 TCP 无 WS，仍可用静态 WS。任一目录**读出错**则请求失败，不把故障当成空表。无地址时，默认 TCP 进服响应可带票据但地址为空；请求 WS 无地址则 `portal_transport_unavailable`。[默认推荐](../../modules/portal/files/services/account/portal/portal_rules.go.tmpl)优先老角色、新玩家选合格新服，并非自动按最小负载分流。

## 二、逐项选择：人数统计。先定分母，再决定是否建键

这里的“没有”指在本版本 account 服务、标准接入、login 模块及其 Redis 装配中**未见对应独立汇总或查询接口**，不是说没有原始记录、运行时数值或外部监控。

| 编号 / 业务口径 | 盘点基线可复核的来源、读写者 | 基线与建议；新版 05/09 以上方决定为准 |
|---|---|---|
| 09 当前在线连接 / 去重玩家 | 嵌入 TCP 的 `SessionCount()` 在锁下取 `len(server.sessions)`；按 `SessionID` 登记、同 ID 新连接替换旧连接，**不是**按 PlayerID/账号去重。独立 Gate 的生成装配在 game 发布同名能力，实际 `GameIngress.SessionCount()` 数未关闭且已激活或正在激活的绑定。两种路径是同一统计的不同部署方式，不应相加。 | **已有进程内计数，Redis 只有 05 的样本**；没有独立的全服去重在线玩家数。若要 CCU，选择按同时在线的连接、PlayerID 还是游戏账号及按哪个承载范围。在 Redis 按所选标识与有效连接维护退出/过期，最后一条连接离开才移除该玩家，不用每次登录/断线直接加减人数。 |
| 10 已注册游戏账号 / 渠道身份 | `Login` 先按验证后的（渠道、OpenID）建 `A:ident:<身份键>`；同一身份在每个游戏最多绑定一个有效游戏账号。`A:acct:<账号号>` 是持久账号行；`A:account_id` 是共享持久发号器。并发首次登录会先分别建候选账号，CAS 胜者才进入 `IdentityRecord.Accounts[game]`，输家行可能保留；重试可跳号。 | **Redis 有原始记录/序号，无独立注册总数**。按游戏计，认身份上绑定的账号并核对账号归属；跨游戏数渠道身份时按身份键去重，不声称跨渠道去重真人。封禁是否算累计注册另定。若需快速统计，建可重算的 Redis 汇总；不读 `account_id`、数 `acct:*` 或累计登录请求。 |
| 11 本服角色数 / 本服已建角账号数 | `CreateRole` 与首次 `EnterServer` 都可建角。Redis `A:role:<PlayerID>` 与 `A:slot:<账号号>@<绑定sid>` 无 TTL。`RoleOnServer` 逐账号逐服读**已发布**名额，再核验角色 ID、账号、当前绑定与代次。待定计划、换服目标占位、提交后未清旧名额不能各算一个。每游戏账号每绑定服目前至多一角。 | **无独立每服计数/全服角色枚举 API**。若要“当前本服已建角”，在 Redis 按可见角色及当前 `Role.ServerID` 统计，重试不重复、换服提交才换桶；“承载服角色数”需经 03 解析汇总，合服不等于新增注册；“历史创建于此服”不同，换服后没有单独的角色建服号字段。`A:player_id`（默认分配器）全服发号，不分服、不是人数。 |
| 12 运维观测（不作业务事实） | `player_tcp_connections` 是 TCP 接入进程服务已接纳的连接时加减的 gauge，**握手前已加**；可与 09 不同。默认 account reporter 的 `service.accepted.total` 按服务/操作计事件，含 `login/create_role/enter_server.create` 等。`/metrics` 导出进程注册表。 | **有指标，无独立共享人数存储**。保留观测；请求次数可重复、进程可重启，不能据此还原当前注册/角色/去重在线总数，也不能把有效票据、已加载实体数量当在线。 |

**复核入口：** [接入能力发布](../../codegen/internal/roost/render_player_tcp.go)、[TCP 连接、会话替换与 gauge](../../infra/network/gateway/tcp.go)、[TCPRuntime 计数](../../infra/network/gateway/tcp_runtime.go)、[GameIngress 计数](../../infra/network/gateway/player_runtime.go)、[接入认证的 SessionID](../../wiring/gate/auth.go)；[身份映射、首次分配与并发输家](../../service/account/identity_accounts.go)、[玩家发号器](../../modules/account_auth/files/services/account/login_player_id.go.tmpl)、[有名角色发布](../../service/account/create_role.go)、[无名建角与票据](../../service/account/enter.go)、[单角色换服及占位](../../service/account/transfer.go)、[服务操作指标](../../infra/observe/servicemetrics/metrics_reporter.go)。

## 三、逐项选择：已有发现、路由与容易混淆的运维项

| 编号 / 对象 | 现状与读写路径 | 建议与边界 |
|---|---|---|
| 13 通用进程发现 | 已是 **etcd 租约**。启用自动登记时，[EtcdMod](../../wiring/etcd/etcd_mod.go) 启动写 `<etcd.service_prefix><server_type>/<sid>`，值含 `ServiceType/Sid/Addr/Metadata`，地址来自可选 `etcd.advertise_addr`。库默认前缀 `/service/`、租约 10 秒；[驱动](../../infra/network/etcd/driver/discovery.go)续租、丢租后重登、停止撤租；调用方 `Discover/WatchService`。 | **保留**。这是服务间发现线索，可无地址；进程活着、已对外就绪、已允许建角是三件事。不是 01，也没有给 Portal 同时提供公网 TCP 与 WS 的契约。 |
| 14 Gate/Game 就绪实例与路由 | 使用接入专用发现登记时，关闭 13 的自动写者；[Gate/Game 装配](../../wiring/gate/mod.go)监听/订阅就绪、总线 flush 后，[注册与解析](../../wiring/gate/discovery.go)在同族键写实际服务名、地址、`access.incarnation/access.ingress_ready`，解析指定 game sid 或广播 Gate 候选。 | **保留 etcd 租约**，不再启动第二个同键所有者。候选要过当前进程代次与就绪检查；不要因有发现键就认定该 sid 可向玩家开放。 |
| 15 单实例持有者及启动保护 | 配置启用时，[App 单实例锁](../../framework/app/singleton.go) 用 [etcd 后端](../../wiring/etcd/singleton.go) 写 `<singleton.key_prefix>:<server_type>:<sid>`；持有值含本次启动 token、主机、pid、启动毫秒。独立于发现：默认 TTL 15 秒、3 秒续租，比对持有者才更新/释放。`SingletonLiveness.Live` 与 [IdentityChecker](../../framework/app/singleton_identity.go) 查持锁/代次。 | **保留 etcd 租约**。`Live` 是进程持权的答案，不等于业务开服。另有非生产的[部署业务时间高水位](../../framework/app/business_time.go) `:business_time`，持久、防时钟回退，不是按服开服时间；[运维 `/readyz`](../../infra/observe/ops/server.go) 是进程就绪位和依赖检查，也不是持久开服开关。 |
| 16 game → global 跨服绑定 | [global Redis 存储](../../service/global/redis_store.go) `<global.key_prefix>:route:<gameSID>`，无 TTL；记录组、当前/目标 global SID、迁移状态和 epoch。[Routing](../../service/global/global_rpc.go) 由 `Bind/BeginMigration/CompleteMigration/AbortMigration` 写、`Resolve` 读；原 `:lease:` 路径已退役。 | **待单选**：若统一管理持久路由，可纳入无租约 etcd，但必须保留首次插入、期望 epoch 比较与迁移重试语义。不是客户端入口，不能拿 13 或过期锁代替。 |
| 17 Relay 实例广告 | **已经混存于 etcd 租约**，不是 game 的 `A:presence`。[Relay](../../wiring/relay/relay_mod.go) 把 TCP/WS、instance、适用的 boot/交付能力与 `rooms` 写入 `<relay.registry_prefix><instance>`；[advertiser](../../wiring/relay/server.go) 从 `Stats().Rooms` 取数，每秒检查变化才重写，租约默认 10 秒。 [Lobby](../../service/lobby/relays.go) 用同前缀选指定传输与交付能力、房间最少的实例。 | 地址/实例能力**保留 etcd 租约**；是否把 `rooms` 这个选址样本独立转 Redis **另议**。它是实例房间数，不是人数；拆时要决定样本缺失如何选实例，不能只搬走字段。 |
| 18 活动的真实开服时间和成员服 | 可选 `activity_world` 的[逻辑范围表](../../modules/activity_world/files/configs/schema/activity_scope.go.tmpl)有稳定 ID、`bootstrap_sid`、`created_at`（Unix 毫秒）。[指定宿主建档](../../modules/activity_world/files/internal/rpc/activity_world/bootstrap.go.tmpl)，[初始化](../../modules/activity_world/files/game/handler/world_activity_init.go.tmpl)写持久 `ActivityWorldDao.CreatedAt`，已存值不一致或未来时间拒绝。这是活动逻辑范围，并非每条 account 区服卡片。另一路[活动组](../../service/activity/groups.go)是 `activity.groups_file` 配置的 game SID 集合，demo [按单例 Live 取活动窗口成员](../../demo/internal/service/game/activity.go.tmpl)。 | **先保留配置/活动 DAO**。如确需统一“逻辑区服首次开放时间”，先定义 scope 与 sid 映射、谁权威、是否可更正；新增区服级时间才考虑持久 etcd。不要从更新时间、进程启动、高水位或人数回推，活动窗口/进度也不随之迁移。 |

**排除项。** [玩家绑定/换服](../../service/account/transfer.go) 的账号资格、玩家角色、slot 和在途索引 `A:transfers` 是业务状态，不是区服注册；Redis Cluster 下角色与在途索引由同槽脚本维护。[名字目录](../../service/directory/redis_store.go) 的 `A:names:name:<规范名>` 是占名/确权；[Lobby 房间目录](../../service/lobby/redis_store.go) 的 `:room:<房号>`、`:rooms:<game>:<mode>` 是房间记录与可加入索引；[排行榜](../../service/rank/redis_store.go)的 `:z:`/`:o:` 是榜与成员凭据；[session 的 run/claim](../../service/session/redis_store.go)是玩法运行与名额。都不是“有哪些区服/有多少注册玩家”。合服牵涉的按 sid 数据、WAL/outbox、活动/排行等另见[运维手册](player-migration.md)和[合服核对清单](../../wiring/sidmerge/checklist.go)，改别名不执行这些数据操作。

## 四、拍板前的边界检查

1. **指定一处权威写者。** 选择 01–03 时，应一起点名运维工具、开发启动、account 查询/准入、合服与启动守卫。不只改 Portal：否则可能列表已经开放而握手建角仍拒绝。合服不只是改一行；今天就有多行 CAS、拍平顺序、在途换服检查和停服窗口。etcd 与 Redis 没有跨库原子提交，切勿承诺同时变化。
2. **列清“未报 / 到期 / 查询失败 / 值为零”。** 选 04 与 05 分存时，两份数据可能分别新旧、只有一边或来自前一代进程；需先定读失败是否阻断、陈旧度、与哪个 sid/实例代次匹配、撤销如何不误删新实例。租约过期只摘动态入口，不关服、不删角色；缺少人数不能解释为无人。静态回退与 WS 选址是客户端可见契约。
3. **给每个统计标出唯一性。** 10 选游戏账号还是渠道身份；11 选绑定服还是承载服、当前存量还是历史累计；09 选 SessionID、PlayerID 还是游戏账号。若以后建 Redis 汇总，须能从有效身份映射、已发布角色或活会话重算/校正，能防重试、首登竞争、重连和换服双计；不能把统计失效变成拒绝老玩家的依据。

01–11 的已选方向见本文开头。其余可分别记录编号与决定；不要把数据归属决策误作迁移验收。 复核可从现有 [区服索引用例](../../service/account/servers_test.go)、[presence 用例](../../service/account/presence_test.go)、[身份并发用例](../../service/account/identity_accounts_test.go)、[角色可见性用例](../../service/account/role_on_server_test.go)、[Portal 用例](../../modules/portal/files/services/account/portal/portal_test.go.tmpl) 阅读；本盘点未启动服务、运行测试或读取部署数据。
