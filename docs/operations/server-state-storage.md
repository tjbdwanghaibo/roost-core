# 区服状态：新部署接入、选服与验收

**先登记区服，再发布入口，最后看人数。** 在新版标准装配中，etcd 的**持久区服卡**回答“有哪些服、能否建角、由谁承载”；etcd 的**租约端点**回答“现在去哪里连”；在线人数、注册数、角色数只辅助选服，不能开关一个服。只挂了端点但未登记的服不会被列出；已登记的服即使暂时没有地址或人数，卡片仍在。

本文前半是 **01–11 的实现与新部署步骤**，后半保留替换前的历史盘点供对照，并记录后续的 17 项 Relay 负载分存和 18 项逻辑服首次开服日。只适用于相同新版框架、生成器、login/Portal 模板的新工程与独立存储命名空间（fresh）。不导入旧 Redis `:srv:*` 或 `:presence`，无双写、自动迁移或读取旧目录的后备路径。不要让新旧写者共用前缀。沿用旧工程的自定义接线/生成文件不会自动获得这些语义。

## 从空工程到可选服

1. 用与本版 core 对应的 `roost` CLI 创建空 Game 工程（安装步骤见[快速入门](../getting-started/quickstart.md)）。下例 `demo` 同时是工程名；后面的命令都在**生成工程**里执行，不在框架仓库里执行。

   ```sh
   roost project new demo -module example.com/demo -template game
   cd demo
   roost module add login portal
   roost config enable player-tcp
   ```

   安装器补托管 account，并让 game `uses` 含 `account`。本地走开发登录时，在 account 配置写 `login.dev_token: dev-local`（细节见 [login 安装](../../modules/login/README.md)）。生产换为渠道验签，不放开发 token。
2. 准备 account 能访问的 **etcd、Redis、NATS** 以及工程其余服务依赖。本地可用工程的 `make dev-up` 启动 compose 依赖。在 `configs/service/config.account.yaml` **合并**下面的配置，而非覆盖生成文件。`account.key_prefix` 必填且每套环境唯一，Redis Cluster 还须含非空 hash tag（花括号中的同槽标记）。`etcd.endpoints`、Redis 连接参数及 `_env` 凭据必须在工具与服务上指向同一部署；不要用 etcd 的通用进程发现前缀代替区服目录。

   ```yaml
   etcd:
     endpoints: ["127.0.0.1:2379"]
   redis:
     addr: "127.0.0.1:6379"       # 单机开发示例
   nats:
     url: "nats://127.0.0.1:4222" # 生产保留本环境连接/鉴权；CLI live 读取同一配置
   account:
     key_prefix: "roost:{demo}:account"
     population_refresh_interval: 30s
   portal:
     population_mode: periodic      # 或 live；服务端决定，客户端不能切换
     recommendation: least_online   # 或 fewest_registered_roles、newest（默认）
     crowded_online_threshold: 200  # 达到阈值加 crowded；0/不写则不派生
   ```

3. 在游戏进程的 `configs/service/config.<game 服务名>.yaml` 设 `login.presence.addr` 为客户端可达的 `host:port`；需 WebSocket 时设 `login.presence.ws_addr` 为实际的 `ws://` 或 `wss://` URL。例：`addr: gate.example.org:7000`、`ws_addr: wss://play.example.org/ws`。默认每 10 秒发布，租约和周期在线样本默认 30 秒。不要填 `0.0.0.0`；独立 Gate/TLS 代理的公网地址不能从 Game 监听推断。只用静态入口可保留 `portal.servers` / `portal.websocket_servers`，但没有对应的动态实例时在线人数未知。
4. **登记区服。** 本地 `make dev-run` 整套启动时，有 accountctl 和 account 配置才自动登记本机 sid。手工登记与核对示例（示例 sid `1000` 应替换为实际 game sid，多个 game 服务注明 `-service`）：

   ```sh
   go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server -sid 1000 -name 一服 -status open -tags 新服
   go run ./cmd/accountctl -config configs/service/config.account.yaml show-server -sid 1000
   go run ./cmd/accountctl -config configs/service/config.account.yaml list-servers
   ```

5. 启动服务，用 [Portal](../../modules/portal/README.md) 的 `POST /portal/login` 换取 `account_ticket`，再 `POST /portal/servers`，请求体示例 `{"account_ticket":"<上一步拿到的票据>","transport":"tcp"}`。核对返回的 `recommended_server_id`、每行地址与 `load_known`、`registered_roles_known`，以及票据所属游戏的 `registered_known`；`POST /portal/enter` 取进服票据，按返回的**承载服**地址握手。按人数推荐时，若指定传输有可达的已有角色则优先回角色所在服；否则从可达、开放、未并服的候选中选。已知优先，数量相同或都未知时取较大服号；未知不能被排成“最空”。

## 首次开服日（18）：按运营开启日的零点入库

`first_opened_at_unix` 是逻辑 SID 的**首次正式运营开启日当天 00:00:00**，以 Unix 秒保存在 etcd 的持久区服卡，不挂租约。它不是实际开门的时分秒，不是 `updated_at_unix`，也不控制准入。日期以部署的 `time.business_timezone` 为准，默认 UTC；与机器时区、`time.logic_offset` 和每日几点重置（`time.business_day_start`）无关。

例如业务时区为 `Asia/Shanghai`，1000 服在 2026-06-03 15:30 正式开放。运营传入**真实开启时刻**，不需要手算零点：

```sh
go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server \
  -sid 1000 -name 一服 -status open -first-opened-at '2026-06-03T15:30:00+08:00'
go run ./cmd/accountctl -config configs/service/config.account.yaml show-server -sid 1000
```

此时 `show-server` / `list-servers` 返回的秒值对应北京时间 **2026-06-03 00:00:00**（UTC 2026-06-02 16:00:00），即使玩法在早上 05:00 重置也是如此。输入须带时区、精确到秒且不能在未来；不能用归零把尚未发生的时间当成已开服。不带 `-config` 的手工连接按 UTC 划日；非 UTC 部署请始终传 account 的实际配置，不能仅靠输入里的 `+08:00` 选择运营时区。历史时区若跳过了该日零点，写入会被拒绝；若出现两次零点，取较早那个。

不传 `-first-opened-at` 时保留原值。只登记为 `open`、进程就绪或首个玩家登录都不自动设置它；没有可靠历史记录的卡不返回该字段。可以给旧卡显式补一次：同一当地日期可重放，不同日期被拒绝，不能清空。`upsert-server` 仍会写名称、状态及区域，**补录时须带上原有值**，不要误把维护服改成 `open`。维护后重开、合服及解并都保持每个逻辑 SID 自己的日期。已有活动范围的 `created_at`、成员列表和活动窗口不从这里回填。

已有部署应先升级所有能写区服卡的 account 进程和运维工具，再开始登记开服日。旧版写者按旧结构重写整张卡，可能丢掉不认识的新字段；这里只兼容读取缺字段的旧卡，不支持新旧版本混写。

## 统计模式与运维命令

| 模式 | 在线（按承载 sid） | 注册（按游戏） / 已建角（按绑定 sid） |
| --- | --- | --- |
| `live` | account 读租约上的 `sid + owner`，经内部 NATS 当次询问该 Game 的 `OnlinePlayerCount`，复核代次；超时、换代或无能力均未知。**不取 Redis 心跳样本冒充实时** | 当次读 Redis 中有效关系的计数，不扫描账号或角色全表。注册仅数身份映射和账号归属匹配者；角色仅数当前角色与正式 slot 的玩家、账号、绑定代次及创建身份匹配者 |
| `periodic`（默认） | 取 Game 最近一次报告、仍在 TTL 内且与当前租约 **owner 和版本**匹配的 Redis 样本 | account 按 `account.population_refresh_interval`（默认 30s，可设 1s–1h）刷新每个配置游戏的快照；过期（超过 3 倍间隔）、缺字段或未就绪即未知。返回的毫秒时间戳是采样时间，不是请求时刻 |

在线、注册及角色是三个不同的分母。**只有 `known=true` 且数值为 0 才是实测零。** 统计源故障只影响相应统计；不据此删除已查到的端点或阻止老角色进服。但如果 Redis 使票据或角色本身无法验证，相关业务请求仍可失败。etcd 的区服清单或动态目录**读失败**是故障：默认 Portal 不给空清单，也不把仅有静态地址当作查询成功。合法空目录与无当前租约是不同的成功结果。

在生成工程根目录运行；把 `demo` 换成 `account.games` 配置的**游戏名**，不是服务名：

```sh
go run ./cmd/accountctl -config configs/service/config.account.yaml population -game demo -mode live -sids 1000
go run ./cmd/accountctl -config configs/service/config.account.yaml refresh-population -game demo
go run ./cmd/accountctl -config configs/service/config.account.yaml population -game demo -mode periodic -sids 1000
```

`population` 输出游戏注册数、选中绑定服的 `bound_roles` 和解析别名后的承载服 `online`；`-sids` 省略则取登记清单，共用一个承载服只查一次。`live` 在线要用 `-config` 的 `nats.url` / `nats.url_env` 和相应查询权限请求当前 Game；缺少连接、超时或没有应答时在线未知，不拿周期样本顶替。`refresh-population` 刷新注册/角色快照，不造在线心跳。

account owner 在服务就绪前执行 `EnsurePopulationReady`：全新空业务命名空间才可初始化成可信的零；已有权威账号/角色数据但没有可信统计基线、或重建被中断，会阻止 owner 就绪，不会自动认证为零。需要校准时，先在维护窗口停 **所有** 账号、身份、角色与 slot 的写者（含离线工具），Cluster 不做迁槽，再执行：

```sh
go run ./cmd/accountctl -config configs/service/config.account.yaml rebuild-population -writers-stopped
```

该确认旗标不负责停服。成功后按游戏刷新快照并核对 `known`、时间戳和受控账号的预期数量，再恢复流量；失败保持未知，排除原因后重新执行。重建只从**当前 Redis 业务事实**计算派生统计，既不是导入旧数据，也不创建区服或恢复端点。

## 键、租期与写者隔离（只读诊断，不手改）

设 `A = roost:{demo}:account`。`D = /roost/account/v1/cm9vc3Q6e2RlbW99OmFjY291bnQ`，末段是完整 `A` 的 URL 安全 Base64（无 `=`），不是 `etcd.service_prefix` 或单例锁前缀。[标准装配](../../wiring/account/storage.go)对 etcd 与 Redis 使用同一部署标识。

| 示例键（代入 A、D） | 权威、生命周期与防止迟到写入的办法 |
| --- | --- |
| etcd `D/servers/1000`、`D/servers/0` | 前者是区服卡（含状态、运营标签与合服别名），后者是正 sid 清单；**都无租约**。运维经单记录版本比较修改，不直接改 etcd 值。索引和记录不是同一事务；先写索引、后写记录，中断时重试登记同一服号 |
| etcd `D/endpoints/1000` | 唯一动态 TCP/WS、实例临时标签、owner；不存人数。每次报告给新租约；owner 是每次 Game 启动新生成的标记，不是身份认证。同 sid 的不同 owner 不能覆盖活租约；旧进程正常停机后由 owner + etcd 修改版本比较撤销，异常中断等租约到期。不会删掉已接管的新端点 |
| Redis `A:presence:{presence-load}:1000` | 周期在线样本；随心跳写短 TTL。读时须匹配当前 etcd 端点和其修改版本，迟到的旧写不能盖掉新样本。先提交端点、后写样本；写 Redis 失败仍保留地址，不能声称跨库原子 |
| Redis `A:population:v1:set:g:demo:m`、`A:population:v1:set:s:1000:m` | 有效游戏账号与已发布角色的匹配集合，无业务 TTL；随权威记录的版本化写入更新。`A:population:v1:snapshot:demo` 存注册/角色快照与采样时刻；按时间判断可用性，不把“键还在”当作新鲜。`ready` 与有期限的 `repair`（同前缀）控制统计就绪与重建，不替代业务记录 |

内部 NATS 查询也要隔离：仅可信 account 可发 `roost.internal.online.v1.query.<sid>.<owner>`，Game 只收本 sid 查询，回信使用受限一次性回复；隔离部署的 NATS 命名空间/账号，勿向玩家开放总线。部署的访问控制不会因为换了 owner 自动配好。写入和结果跨区服卡、索引、别名、Redis 业务记录、租约、Game 采样多个时刻，**没有全库线性一致快照**。

## 01–11 验收清单（预发应观察什么，不是测试成绩）

| 编号 | 检查步骤与期望 |
| --- | --- |
| 01 卡片/状态 | 登记后重启或停止 Game，`show-server` 的名称和状态仍在；`maintenance/full/closed` 不接受新建角，停止心跳不改状态。更新时间不代表首次开服时间 |
| 02 清单 | 在同一部署登记两个不同正 sid，`list-servers` 按升序；0 号索引不作为区服出现。索引单调保留、容量 1024；etcd 读失败不得给空表或半张表 |
| 03 别名 | 按[离线合服手册](player-migration.md)合并 A→B；A 的角色仍绑定 A，地址/在线按 B，别名不产生新角色。解合服不自动开 A，各步骤按维护窗口办理 |
| 04 入口 | 启动有 TCP/WS 配置的 Game；停止后正常撤销或租约到期才退回静态地址。未撤销旧实例时新 owner 不能抢写；接班后旧 owner 的迟到撤销不得摘掉新入口 |
| 05 周期样本 | 让人数样本缺失/过期或与当前端点版本不匹配，`load_known=false`，地址和标签仍在；有效空样本才返回已知的 0 |
| 06 标签 | 写 `upsert-server -tags` 的运营标签在卡片，`login.presence.tags` 随承载服当前租约。阈值 > 0 且已知在线达到阈值才额外派生 `crowded`，不写回状态；三种来源按序去重 |
| 07 静态入口 | 保留 `portal.servers` / `portal.websocket_servers`；分别测试仅有动态 TCP 时 WS 仍用静态、动态端点确实缺席时回退。etcd 不可用不是缺席 |
| 08 游戏/服务 | `account.games/default_game` 决定游戏身份域；`account.services` 声明服务名/kind，`portal.services` 配置大厅等入口。服务名、游戏名、sid 不能互换；lobby/relay 没有区服卡也可列服务 |
| 09 实时在线 | 同一正 PlayerID 在同一承载 Game 建两条已激活连接，应计一人；断一条仍为一，最后一条退出才减少。未激活连接不计；独立 Gate 不重复加总；问不到当代 Game 是未知，别名行不可相加 |
| 10 注册 | 同游戏、同渠道身份重复或并发首登只算最终有效游戏账号一次；另一个游戏独立计。封禁不等于取消注册。校对 live 和一次刷新后的 periodic；不数发号器、并发输家行、请求次数或跨渠道真人 |
| 11 已建角 | 首次真正发布角色后绑定服加一，重复进服不加；挂起的目标名额不计，改绑按已发布角色与当前匹配名额计入目标；别名合服不移绑定桶。不是按游戏过滤的角色总数，也不是历史建角数 |

实际容量、延迟、跨主机/集群故障恢复、时钟和 ACL 要在目标拓扑验证；本表不证明生产吞吐、旧版本互通或自动迁移。实现复核：[etcd 区服存储](../../service/account/etcd_servers.go)、[租约与样本](../../service/account/presence_split.go)、[人数查询与刷新](../../service/account/population.go)、[Redis 统计](../../service/account/redis_population.go)、[Game 实时问答](../../wiring/account/live_online.go)、[Portal 选服](../../modules/portal/README.md)。

---

## 历史盘点：替换前的传统 game 区服与客户端入口

**以下两张旧表和“当时”说明取自 `0d37d67c` 的盘点。** 其中“现状”“实际”“建议”“未实施”“没有”等措辞都描述当时的行为/提议；不用于部署新版。12–18 没有随 01–11 改造；下文第 17、18 行已按后续实现更新。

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

### 当时 04–07 为何必须拆开看

- **实际写侧：** [login 模块清单](../../modules/login/module.yaml) 装入 [心跳 manager](../../modules/login/files/game/managers/login_presence.go.tmpl)。没配 `login.presence.addr` 就不报告；配置后启动立即报，以后默认每 10 秒报，间隔可配 1–200 秒，期限为间隔三倍（向上取整到秒，默认 30 秒）。显式 `ws_addr` 优先；未配时仅在本进程启用嵌入式 WS 监听时从公网主机及 WS 端口、路径推导，独立 Gate 或 TLS 终结地址不能靠猜。报告失败下轮重试，正常停止先停循环再按 sid 尝试撤销，失败靠到期。
- **实际存储：** [RPC 契约](../../service/account/account_rpc.go)、[服务校验](../../service/account/presence.go) 和 [Redis 脚本](../../service/account/redis_presence.go)。account 接受 1–600 秒，不要求先有区服记录。`A:presence` **键本身不设 TTL**：值是“到期毫秒 + 分隔符 + JSON”。Lua 用 Redis `TIME` 判期限；列表只过滤过期值，不删除；写入未出现过的 field 时才清理过期 field 并检查名额，撤销用 `HDEL`。所以 `HLEN` 既不是活服数，更不是人数。上报以 sid 为键覆盖，没有按实例求和，也没有撤销时的实例代次比对；未注入共享存储的服务还有进程内实现。
- **实际读侧：** [Portal `servers/enter/addressOf`](../../modules/portal/files/services/account/portal/portal.go.tmpl) 先以 account 清单决定有哪些服。只有心跳没有区服卡片，不列；只有卡片没有地址，仍列。清单角色按**绑定服**调用 `RoleOnServer`；地址、负载、标签按**承载服**找；进服用 `IssueEnterTicket` 回的 `ServingServerID` 找地址。两个别名指到同一承载服时，不能把两行 `Load` 相加。
- **回退不是容灾吞错：** 默认 [组合目录](../../modules/portal/files/services/account/portal/portal_directory.go.tmpl) 把动态层叠在[静态配置](../../modules/portal/files/services/account/portal/portal_config.go.tmpl)上。TCP/WS 各自取后层非空地址；负载和标签取后层整项。动态记录已过期/不存在，可用静态；有动态 TCP 无 WS，仍可用静态 WS。任一目录**读出错**则请求失败，不把故障当成空表。无地址时，默认 TCP 进服响应可带票据但地址为空；请求 WS 无地址则 `portal_transport_unavailable`。[默认推荐](../../modules/portal/files/services/account/portal/portal_rules.go.tmpl)优先老角色、新玩家选合格新服，并非自动按最小负载分流。

## 历史盘点：人数统计（旧口径）

这里的“没有”指在盘点基线的 account 服务、标准接入、login 模块及其 Redis 装配中**未见对应独立汇总或查询接口**，不是说没有原始记录、运行时数值或外部监控。

| 编号 / 业务口径 | 盘点基线可复核的来源、读写者 | 历史建议；新版以文首 01–11 验收表为准 |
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
| 17 Relay 实例广告与负载 | [Relay](../../wiring/relay/server.go) 用 etcd 租约发布实例及 TCP/WS 地址、适用的 boot/交付能力。`Stats().Rooms` 定期覆盖到 [Redis 样本](../../service/relayload/store.go)，按发现前缀、instance 和当前租约隔离，有 TTL；房间数变化不改 etcd 广告。 | [Lobby](../../service/lobby/relays.go) 只在传输与能力合格的活实例中比较：已知优先、房间少优先、同数或全未知按实例名。旧实例残留样本不是新实例的负载；etcd 读错不能改从 Redis 枚举。它是运行时房间数，不是玩家数，也不替代 Lobby 的房间记录。 |
| 18 活动的真实开服时间和成员服 | 可选 `activity_world` 的[逻辑范围表](../../modules/activity_world/files/configs/schema/activity_scope.go.tmpl)有稳定 ID、`bootstrap_sid`、`created_at`（Unix 毫秒）。[指定宿主建档](../../modules/activity_world/files/internal/rpc/activity_world/bootstrap.go.tmpl)，[初始化](../../modules/activity_world/files/game/handler/world_activity_init.go.tmpl)写持久 `ActivityWorldDao.CreatedAt`，已存值不一致或未来时间拒绝。这是活动逻辑范围，并非每条 account 区服卡片。另一路[活动组](../../service/activity/groups.go)是 `activity.groups_file` 配置的 game SID 集合，demo [按单例 Live 取活动窗口成员](../../demo/internal/service/game/activity.go.tmpl)。 | **区服和活动分开记录。** 逻辑 SID 的 `first_opened_at_unix` 持久保存在 etcd 的 server 基础信息中；运营显式提供实际开启时刻，按业务时区取当天零点。活动范围仍用原配置与 DAO，不迁移活动窗口、成员或进度。 |

**17 复验：** [双 Relay 与 Lobby 的真实回环演练](../../wiring/integration/relayloadinterop/README.md)覆盖负载变化但广告不变、同名换租约、已知零与未知，以及两个存储分别失效。Redis 房间负载不用于决定已有玩家的准入。

**排除项。** [玩家绑定/换服](../../service/account/transfer.go) 的账号资格、玩家角色、slot 和在途索引 `A:transfers` 是业务状态，不是区服注册；Redis Cluster 下角色与在途索引由同槽脚本维护。[名字目录](../../service/directory/redis_store.go) 的 `A:names:name:<规范名>` 是占名/确权；[Lobby 房间目录](../../service/lobby/redis_store.go) 的 `:room:<房号>`、`:rooms:<game>:<mode>` 是房间记录与可加入索引；[排行榜](../../service/rank/redis_store.go)的 `:z:`/`:o:` 是榜与成员凭据；[session 的 run/claim](../../service/session/redis_store.go)是玩法运行与名额。都不是“有哪些区服/有多少注册玩家”。合服牵涉的按 sid 数据、WAL/outbox、活动/排行等另见[运维手册](player-migration.md)和[合服核对清单](../../wiring/sidmerge/checklist.go)，改别名不执行这些数据操作。

## 历史盘点附注：拍板前的边界检查

1. **指定一处权威写者。** 选择 01–03 时，应一起点名运维工具、开发启动、account 查询/准入、合服与启动守卫。不只改 Portal：否则可能列表已经开放而握手建角仍拒绝。合服不只是改一行；今天就有多行 CAS、拍平顺序、在途换服检查和停服窗口。etcd 与 Redis 没有跨库原子提交，切勿承诺同时变化。
2. **列清“未报 / 到期 / 查询失败 / 值为零”。** 选 04 与 05 分存时，两份数据可能分别新旧、只有一边或来自前一代进程；需先定读失败是否阻断、陈旧度、与哪个 sid/实例代次匹配、撤销如何不误删新实例。租约过期只摘动态入口，不关服、不删角色；缺少人数不能解释为无人。静态回退与 WS 选址是客户端可见契约。
3. **给每个统计标出唯一性。** 10 选游戏账号还是渠道身份；11 选绑定服还是承载服、当前存量还是历史累计；09 选 SessionID、PlayerID 还是游戏账号。若以后建 Redis 汇总，须能从有效身份映射、已发布角色或活会话重算/校正，能防重试、首登竞争、重连和换服双计；不能把统计失效变成拒绝老玩家的依据。

以上是替换前的边界检查，不是仍需选择 01–11 的待办。原盘点的复核可从 [区服索引用例](../../service/account/servers_test.go)、[presence 用例](../../service/account/presence_test.go)、[身份并发用例](../../service/account/identity_accounts_test.go)、[角色可见性用例](../../service/account/role_on_server_test.go)、[Portal 用例](../../modules/portal/files/services/account/portal/portal_test.go.tmpl) 阅读；本盘点未启动服务、运行测试或读取部署数据。
