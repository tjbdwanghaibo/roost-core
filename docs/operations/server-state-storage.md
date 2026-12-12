# 区服状态：新部署接入、选服与运维

**先登记区服，再发布入口，最后看人数。** 在标准装配中，各数据的职责与存储分工如下：

- **etcd 持久区服卡（无租约）**：回答“有哪些服、状态如何、能否建角、是否合服并入其他服、首次开服日是哪天”。
- **etcd 租约端点（带 TTL）**：回答“客户端现在应连哪个 TCP / WebSocket 地址”。
- **Redis 在线/注册/角色统计 + Game 实时查询**：辅助选服与运营观测，**不能开关一个服，也不能阻断老角色进服**。

只挂了端点但未登记区服卡的服不会被列出；已登记的服即使暂时没有地址或人数样本，区服卡仍然存在。

> **适用边界**：本套 etcd + Redis 分层存储仅适用于同版本框架、生成器与 `login` / `portal` 模块的**新部署与独立存储命名空间**。标准装配不导入旧版 Redis `:srv:*` 或 `:presence` 数据，无双写、自动迁移或读旧目录后备路径，切勿让新旧版本写者共用同一个 `account.key_prefix`。

## 一、从空工程到可选服

1. 使用与当前 core 匹配的 `roost` CLI 创建工程（安装方式见[快速入门](../getting-started/quickstart.md)）。以下示例均在**生成工程根目录**执行：

   ```sh
   roost project new demo -module example.com/demo -template game
   cd demo
   roost module add login portal
   roost config enable player-tcp
   ```

   模块安装器会自动补齐托管 `account` 服务，并在 `game` 的 `uses` 中加入 `account`。本地开发登录可在 `account` 配置中添加 `login.dev_token: dev-local`（详见 [login 模块说明](../../modules/login/README.md)）；生产环境必须替换为渠道验签，严禁保留开发 token。

2. 准备 `account` 可访问的 **etcd、Redis、NATS** 及工程依赖（本地可执行 `make dev-up`）。在 `configs/service/config.account.yaml` 中**合并**以下关键配置（不要覆盖生成文件其余段落）：

   ```yaml
   etcd:
     endpoints: ["127.0.0.1:2379"]
   redis:
     addr: "127.0.0.1:6379"       # 单机开发示例
   nats:
     url: "nats://127.0.0.1:4222" # 生产保留实际连接与鉴权；accountctl live 模式复用同一配置
   account:
     key_prefix: "roost:{demo}:account"
     population_refresh_interval: 30s
   portal:
     population_mode: periodic      # 或 live；由服务端决定，客户端不可切换
     recommendation: least_online   # 或 fewest_registered_roles、newest（默认）
     crowded_online_threshold: 200  # 已知在线达到阈值时派生 crowded 标签；0 或不配则不派生
   ```

   - `account.key_prefix` 必填且每套环境唯一；使用 Redis Cluster 时必须包含非空 hash tag（花括号 `{...}`）。
   - 运维工具与服务端必须指向同一套 etcd、Redis、NATS 配置及 `_env` 凭据；不要拿通用的 `etcd.service_prefix` 替代区服目录。

3. 在游戏进程 `configs/service/config.<game 服务名>.yaml` 中配置客户端可达的公网入口 `login.presence.addr`（`host:port`）；开启 WebSocket 时显式配置完整 URL `login.presence.ws_addr`（如 `wss://play.example.org/ws`）。不要填写 `0.0.0.0`，独立 Gate 或前置 TLS 代理的地址也不能从 Game 本地监听推断。默认每 10 秒上报一次，租约与周期在线样本 TTL 默认为 30 秒。若只需静态地址，可保留 `portal.servers` / `portal.websocket_servers`（无动态实例时在线人数显示为未知）。

4. **登记区服**：本地 `make dev-run` 在存在 `cmd/accountctl` 与 `account` 配置时会自动登记本机 sid。手工登记与查看示例（将 `1000` 替换为实际 game sid，多 game 服务时加 `-service`）：

   ```sh
   go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server -sid 1000 -name 一服 -status open -tags 新服
   go run ./cmd/accountctl -config configs/service/config.account.yaml show-server -sid 1000
   go run ./cmd/accountctl -config configs/service/config.account.yaml list-servers
   ```

5. 启动服务并经 [Portal](../../modules/portal/README.md) 联调：`POST /portal/login` 换取 `account_ticket` → `POST /portal/servers`（请求体 `{"account_ticket":"<票据>","transport":"tcp"}`），核对返回的 `recommended_server_id`、地址、`load_known`、`registered_roles_known` 及游戏维度的 `registered_known` → `POST /portal/enter` 获取进服票据并按返回的**承载服**地址握手。按人数推荐时，若目标传输上有可达的已有角色则优先回角色所在服；否则从可达、开放、未合服的候选中选出人数已知优先、数量相同或均未知时取较大服号的服，**未知人数不会被当作“最空”**。

## 二、逻辑服首次开服日

`first_opened_at_unix` 记录逻辑 SID 的**首次正式运营开启日当天 00:00:00**（Unix 秒），持久化保存在 etcd 区服卡中、不挂租约。它不是具体开门的时分秒，不是 `updated_at_unix`，也不控制进服准入。归零口径以部署配置的 `time.business_timezone` 为准（默认 UTC），与机器本地时区、`time.logic_offset` 以及玩法每日重置点 `time.business_day_start` 无关。

例如业务时区为 `Asia/Shanghai`，1000 服于北京时间 `2026-06-03 15:30:00` 开服，运营直接传入真实开启时刻即可：

```sh
go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server \
  -sid 1000 -name 一服 -status open -first-opened-at '2026-06-03T15:30:00+08:00'
go run ./cmd/accountctl -config configs/service/config.account.yaml show-server -sid 1000
```

入库后的秒值对应北京时间 `2026-06-03 00:00:00`（UTC `2026-06-02 16:00:00`）。关键约束：

- 输入必须带时区、精确到秒且不能在未来；非 UTC 部署执行命令时务必传 `-config` 指向实际 account 配置（不传 `-config` 的手工连接按 UTC 划日）。
- 仅登记 `open`、进程就绪或首个玩家登录都不会自动写入该字段；不传 `-first-opened-at` 时保留原值。
- 可为尚未记录的旧卡显式补录一次（同一当地日期可幂等重放，不同日期会被拒绝且不可清空）；补录时须一并带上原有的名称、状态与区域，避免误改服务状态。维护后重开、合服及解合服均保留各自逻辑 SID 的开服日。
- 已有部署应先升级所有会写区服卡的 `account` 进程与运维工具，再开始写入该字段；旧写者整条覆写旧结构可能丢失新字段，只兼容读取缺字段的旧卡，不支持新旧混写。
- **读取出口有限**：目前只有两处读得到开服日——`accountctl show-server` / `list-servers` 的输出，以及 account 总线接口 `Accounts` 的 `GetServer` / `ListServers`（返回的区服记录带 `first_opened_at_unix`，未知时不含该键）。[Portal](../../modules/portal/README.md) 的区服清单响应不带它，生成的 game 模板里也没有读它的代码。客户端或玩法要按开服日计算（如开服天数、开服活动）时，由工程自己经 `Accounts` 读取后下发。

## 三、人数统计模式与运维命令

| 模式 | 在线人数（按承载 sid 去重 PlayerID） | 游戏注册数 / 绑定服已建角数 |
| --- | --- | --- |
| `live` | account 读租约上的 `sid + owner`，经内部 NATS 实时向该 Game 询问 `OnlinePlayerCount` 并核对代次；超时、换代或无能力均返回未知，**不取 Redis 心跳样本顶替** | 实时读取 Redis 中有效关系的计数，不扫描账号或角色全表；仅统计身份映射/账号归属匹配或正式 slot 绑定的有效记录 |
| `periodic`（默认） | 读取 Game 最近一次上报、仍在 TTL 内且与当前租约 **owner 和版本**匹配的 Redis 样本 | account 按 `account.population_refresh_interval`（默认 30s，可设 1s–1h）刷新各游戏快照；超过 3 倍间隔、缺字段或未就绪均返回未知（时间戳为采样时刻） |

在线、注册与已建角是三个独立分母。**只有 `known=true` 且数值为 0 才是实测零。** 统计源故障仅导致对应维度返回未知，不删除已查到的端点，也不阻断老角色进服；而 etcd 的区服清单或动态端点**读取失败**属于明确故障，Portal 不会返回空表或静默降级为纯静态地址。

在生成工程根目录执行以下运维命令（将 `demo` 替换为 `account.games` 中的**游戏名**，而非服务名）：

```sh
go run ./cmd/accountctl -config configs/service/config.account.yaml population -game demo -mode live -sids 1000
go run ./cmd/accountctl -config configs/service/config.account.yaml refresh-population -game demo
go run ./cmd/accountctl -config configs/service/config.account.yaml population -game demo -mode periodic -sids 1000
```

- `population` 输出游戏注册数、选中绑定服的 `bound_roles` 与解析别名后的承载服 `online`；省略 `-sids` 则查询登记清单，共享承载服只询问一次。`live` 在线需依赖配置中的 NATS 连接与权限（`-config` 里写 `nats.url` 或 `nats.url_env`）。NATS 连不上时，在线数按未知（`known: false`）输出，注册数与角色数照常，命令在 `-timeout`（缺省 10s）内结束、不因此失败；NATS 驱动自己的首连重试（约 30s）在后台进行，不会拖住命令。
- `refresh-population` 立即刷新注册/角色快照，不伪造在线心跳。
- **统计基线就绪与重建**：`account` owner 就绪前会执行 `EnsurePopulationReady`。全新空命名空间会初始化为可信零；若已有业务数据但缺少可信基线或上次重建中断，owner 会拒绝就绪而不会默认认证为零。需要维护窗校准时，先停止**全部**账号、身份、角色与 slot 写者（含离线工具，Cluster 期间不迁槽），再执行：

  ```sh
  go run ./cmd/accountctl -config configs/service/config.account.yaml rebuild-population -writers-stopped
  ```

  该命令仅根据当前 Redis 业务事实重算派生统计，不导入旧目录，也不创建区服或恢复端点；成功后应刷新快照并核对 `known`、采样时间与预期数量后再恢复流量。

## 四、存储键、租期与写者隔离（只读诊断，勿手改）

设 `A = roost:{demo}:account`，`D = /roost/account/v1/<A 的无填充 URL-Safe Base64>`（例如 `cm9vc3Q6e2RlbW99OmFjY291bnQ`）。[标准装配](../../wiring/account/storage.go)让 etcd 与 Redis 共享同一部署标识，并与 `etcd.service_prefix`、单实例锁前缀完全隔离。

| 示例键 | 权威归属、生命周期与防迟到写机制 |
| --- | --- |
| etcd `D/servers/1000`、`D/servers/0` | 分别为区服卡（含状态、运营标签、合服别名与首次开服日）与正 sid 清单索引，**均无租约**。运维经单记录版本比较修改；先写索引、后写记录，中断时重试同一服号即可补齐 |
| etcd `D/endpoints/1000` | 唯一动态 TCP/WS 入口、实例临时标签与 `owner`，不存人数。每次上报续租；`owner` 为每次 Game 启动随机生成，不同 owner 不能覆盖活租约；正常停机按 `owner + ModRevision` 撤销，异常退出等租约自然到期 |
| Redis `A:presence:{presence-load}:1000` | 周期在线人数样本，随心跳写短 TTL。读取时必须与当前 etcd 端点的 `owner` 及 `ModRevision` 匹配，迟到旧写无法覆盖新样本；先写端点后写样本，写样本失败仍保留地址（无跨库原子提交） |
| Redis `A:population:v1:set:g:demo:m`、`A:population:v1:set:s:1000:m` | 有效游戏账号与已发布角色的派生计数集合（无业务 TTL），随权威记录版本化更新；`A:population:v1:snapshot:demo` 存周期快照与采样时刻；`ready` / `repair` 键控制基线就绪与重建 |

**内部总线隔离**：仅可信 `account` 进程应被允许发送 `roost.internal.online.v1.query.<sid>.<owner>`，Game 只响应本 sid 查询并返回一次性受限回复；生产部署须在 NATS 层面隔离命名空间与 ACL，勿向玩家暴露内部总线。区服卡、索引、别名、业务记录、租约与在线采样分布在不同存储与时刻，**不提供跨库线性一致快照**。

## 五、上线前核对清单

| 检查项 | 核对方法与预期行为 |
| --- | --- |
| 区服卡与状态 | 登记后重启或停止 Game，`show-server` 名称、状态与首次开服日保持不变；`maintenance`/`full`/`closed` 拒绝新建角，停止心跳不改写区服状态 |
| 区服清单 | 登记多个正 sid 后 `list-servers` 按升序输出，0 号索引不作为区服出现（最多 1024 个）；etcd 读失败返回错误，不给空表或半表 |
| 合服别名 | 按[静态 Player 迁移手册](player-migration.md)将 A 并入 B 后，A 的角色仍绑定 A，入口与在线按承载服 B 解析，不产生重复角色；解合服不自动重开 A |
| 动态入口与接管 | Game 启动后动态 TCP/WS 生效，正常停止立即撤销、异常退出待租约到期后回退静态地址；未撤销前新 owner 无法抢写，接班后旧 owner 迟到撤销不会摘掉新入口 |
| 周期在线样本 | 使样本缺失、过期或与当前端点版本不匹配时，`load_known=false`，地址与标签仍正常返回；仅有效空样本返回已知 `0` |
| 标签与拥挤派生 | `upsert-server -tags` 运营标签持久化于区服卡，`login.presence.tags` 随当前租约生效；`crowded` 仅在阈值 > 0 且已知在线达标时临时派生，三种来源按序去重 |
| 静态保底入口 | 保留 `portal.servers` / `portal.websocket_servers`；仅动态 TCP 存在时 WS 仍回退静态，动态端点真正缺席时回退静态；etcd 故障不视为缺席 |
| 游戏、服务与区服区分 | `account.games` / `default_game` 决定身份域，`account.services` 与 `portal.services` 描述服务入口；游戏名、服务名、sid 不可混用，lobby/relay 无需区服卡即可列服务 |
| 实时去重在线 | 同一正 PlayerID 在同一承载服建立两条已激活连接仅计 1 人，断一条仍为 1，全部断开后降为 0；未激活连接不计；独立 Gate 不重复加总；别名行不相加 |
| 注册数口径 | 同游戏同渠道身份重复或并发首登只计 1 个有效账号，跨游戏独立计，封禁不取消注册；核对 `live` 与刷新后的 `periodic` 一致 |
| 绑定服已建角 | 首次正式发布角色后绑定服加 1，重复进服不增加，挂起名额不计入，跨服换服在提交后切换归属桶，别名合服不搬动绑定桶 |

代码实现入口：[etcd 区服存储](../../service/account/etcd_servers.go) · [租约与样本](../../service/account/presence_split.go) · [人数查询与刷新](../../service/account/population.go) · [Redis 统计](../../service/account/redis_population.go) · [Game 实时问答](../../wiring/account/live_online.go) · [生成工程回环验收](../../internal/serverstateinterop/README.md)。

## 六、与其他发现、路由及运维状态的边界

以下机制各自独立，切勿与区服目录或在线人数混用：

| 机制 / 存储 | 当前实现与职责 | 与区服状态的区别 |
| --- | --- | --- |
| 通用进程发现 | [EtcdMod](../../wiring/etcd/etcd_mod.go) 用 etcd 租约写 `<etcd.service_prefix><server_type>/<sid>`（默认 `/service/`、租约 10s），供服务间 `Discover/WatchService` | 仅表示进程存活与内网发现线索，不代表对外开放或可建角，也不能替代客户端 TCP/WS 公网入口 |
| Gate / Game 就绪路由 | [Gate 装配](../../wiring/gate/mod.go)关闭通用发现自动写者，在监听与总线 flush 就绪后于同族键写 `access.incarnation` / `access.ingress_ready` | 用于 Gate 到 Game 的内部转发选路，不代表该 sid 已向玩家开放 |
| 单实例锁与运维探针 | [App 单实例锁](../../framework/app/singleton.go)写 `<singleton.key_prefix>:<server_type>:<sid>`（默认 TTL 15s、3s 续租）；`/readyz` 反映进程依赖就绪 | 表达进程持权与健康就绪，不是持久开服开关；非生产 `:business_time` 高水位也不是按服开服日 |
| `game → global` 路由 | [global Redis 存储](../../service/global/redis_store.go)写 `<global.key_prefix>:route:<gameSID>`（无 TTL），记录组、目标 global SID 与迁移 epoch | 仅用于服务端跨服路由绑定，不是客户端入口，不能用进程发现或租约锁替代 |
| Relay 实例广告与房间负载 | [Relay](../../wiring/relay/server.go)用 etcd 租约发布 TCP/WS 与交付能力，`Stats().Rooms` 定期写入带租约隔离和 TTL 的 [Redis 样本](../../service/relayload/store.go) | [Lobby](../../service/lobby/relays.go) 按已知房间数升序挑活实例（未知排在已知之后），房间数变化不改 etcd 广告，也不替代房间目录或玩家在线数；回归见 [relayloadinterop](../../wiring/integration/relayloadinterop/README.md) |
| 活动开服时间与成员服 | `activity_world` 的 `ActivityWorldDao.CreatedAt` 与 `service/activity` 的 `activity.groups_file` 各自维护活动逻辑范围与成员服集合 | 与区服卡的 `first_opened_at_unix` 相互独立，互不回填 |
| 业务状态键（排除项） | `account` 的账号/角色/slot/`A:transfers`、`directory` 占名、`lobby` 房间目录、`rank` 榜单、`session` 副本运行记录 | 均属各自领域业务数据，不属于区服目录或全服人数统计；合服涉及的按 sid 业务数据搬迁见[静态 Player 迁移手册](player-migration.md) |
