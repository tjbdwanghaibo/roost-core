# 静态 Player 迁移、合服与换服操作手册

静态绑定模式下，每个玩家角色在建角时绑定到一个 `game` sid（`Role.ServerID`，见 [service/account/types.go](../../service/account/types.go)），同一 sid 同一时刻仅允许一个进程运行（由 App 单实例锁保证），玩家只由其所属 sid 承载（见 demo [playerowner.go](../../demo/internal/service/game/playerowner.go.tmpl)）。

本手册覆盖四种会改变玩家数据或承载位置的操作，配套只读/迁移工具均位于 `game-demo` 模板：[cmd/sidmove](../../demo/cmd/sidmove/main.go.tmpl)、[cmd/sidmerge](../../demo/cmd/sidmerge/main.go.tmpl) 与 `cmd/accountctl`。

## 1. 场景选型与共同前提

| 运维目标 | 适用流程 | 角色绑定与承载变化 |
| --- | --- | --- |
| 把整个 sid 搬到新机器 | [§2 跨机搬迁一个 sid](#2-跨机搬迁一个-sid) | 玩家仍绑定原 sid，仅承载进程迁移到新宿主机 |
| 修改 DAO 逻辑库到物理库的映射 | [§5 改 DAO 库名映射](#5-改-dao-库名映射) | 物理库改变，需停写排空后离线搬库 |
| 把服 A 整体并入服 B（别名合服） | [§6 合服：把服 A 并入服 B](#6-合服把服-a-并入服-b) | 角色身份不变，account 置 `MergedInto = B`，由 game(B) 承载 |
| 把单个玩家改绑到另一个 sid | [§7 单个玩家换服](#7-单个玩家换服) | `Role.ServerID` 变更、`BindEpoch` 递增，需经 `rehome` 搬档 |

**玩家 DAO 搬档的前提**：以落入 MongoDB 的玩家文档为准；本机 WAL 只保证单机落库，**不支持跨机热搬 WAL**（见[DataEngine 手册](../core/dataengine.md)）。切换前须确认旧进程已正常停机、WAL 已全部投影（`wal-drained` 通过）。这不表示 account 区服卡也在 MongoDB：新部署的区服卡/合服别名在持久 etcd，角色绑定及换服在途索引在 Redis。以下 `accountctl` 简写均应在子命令前加 `-config configs/service/config.account.yaml` 指向正确环境；修改状态时带回要保留的名称、区域及服务名。详见[区服状态与验收](server-state-storage.md)。

## 2. 跨机搬迁一个 sid

```mermaid
flowchart LR
    A["0. 新机部署<br/>同版本 + 空 WAL 目录"] --> B["1. 切 maintenance<br/>入口停导新流量"]
    B --> C["2. 旧机 SIGTERM 停机<br/>等 PID 彻底退出"]
    C --> D["3. 检查 WAL 排空<br/>sidmove wal-drained"]
    D --> E["4. 确认锁已释放<br/>sidmove singleton"]
    E --> F["5. 切接入路由<br/>启动新机 /readyz=200"]
    F --> G["6. 快照比对与抽样写<br/>sidmove players -compare"]
    F -. "启动或校验异常" .-> R["回退<br/>停新机排空 → 原机重启"]
```

### 2.1 上线前准备

1. 新机器部署相同版本二进制与同一份配置（相同 `sid`），仅调整本机地址：`ops.addr`、`player_access.tcp.addr`、`etcd.advertise_addr`。
2. 确认新机器 WAL 目录为空：`dataengine.wal.dir` 默认为 `data/wal/<服务>/<sid>`（同机演练时必须显式配置新的空目录）。
3. 确认新机器可连通同一套 MongoDB / NATS / Redis / etcd，且 `--check-config` 通过。
4. 核对跨服 Saga 步骤重试预算能覆盖停机空窗期（demo 赠礼 Saga 按 `singleton.startup_wait + ttl + 45s` 配置，见 `gift_saga_budget_test.go`；超预算的步骤会转入补偿或人工处理）。
   - 按 sid 路由的 Saga 步骤（见[Saga 契约参考](../core/saga-reference.md)）在空窗期保留在 `<group>-<step>-<sid>` durable 上，新进程上线后自动续接。
   - `service/directory` 与 `service/global` 的 `RouteBinding`（仅在搬迁 global 实例时通过 `BeginMigration` / `CompleteMigration` / `AbortMigration` 变更）在搬迁 game sid 时无需改动。

### 2.2 执行步骤与检查点

框架不提供一键自动搬机命令，须按以下顺序逐项确认检查点：

| 步骤 | 操作 | 依赖能力 | 必须通过的检查点 |
| --- | --- | --- | --- |
| 1 停新准入 | ① `accountctl upsert-server -sid <sid> -status maintenance`（仅阻止 `CreateRole`，**不拒绝老角色登录**）；② 负载均衡/DNS 停止向旧机导流 | `Service.UpsertServer`（[service/account/service.go](../../service/account/service.go)） | 输出 `"status": "maintenance"` |
| 2 停旧写者 | 向旧进程发 SIGTERM。`Service.Shutdown` 断开本服玩家会话（`PlayerOwners.CloseServedSessions`），后续请求由 Nest 以 `nest: stopped` 拒绝，各 Mod 逆序停止 | App 停机顺序；demo [service.go](../../demo/internal/service/game/service.go.tmpl) | 旧进程 PID 彻底退出（不可仅凭脚本返回判断） |
| 3 确认投影排空 | DataEngine 停机自动执行 `Projector.Flush`（WAL fsync 并回放至无待处理记录）后关闭 | `Runtime.Shutdown` → `Projector.Flush`（[runtime.go](../../framework/dataengine/engine/runtime.go)、[projector.go](../../framework/dataengine/engine/projector.go)） | `sidmove wal-drained -dir <旧 WAL 目录>` 返回 `drained: true` 且退出码 0；核对报告中的 `databases` 映射与新机一致 |
| 4 确认锁释放 | 全部 Mod 停止后 App 删除锁键 `<singleton.key_prefix>:<服务名>:<sid>`。新进程若提前启动会等待锁（超 `singleton.startup_wait` 则以 `ErrSingletonHeld` 退出） | App 单实例锁（[singleton.go](../../framework/app/singleton.go)） | `sidmove singleton` 返回 `held: false`（或已由新进程 PID 持有） |
| 5 切流并起新机 | 启动新进程；玩家侧通过 LB / DNS / 独立 Gate 切换接入地址，客户端重连认证（`server_id` 不变）。服务侧 NATS 总线、etcd 注册（`<etcd.service_prefix><服务>/<sid>`）、JetStream durable 与 Mongo outbox 自动接续 | etcd `Discovery`（[discovery.go](../../infra/network/etcd/driver/discovery.go)）；durable 消费者 | 新进程 `/readyz` 返回 200；服务发现指向新实例，并从 Portal 核对玩家实际使用的 TCP/WS 端点（不是 `etcd.advertise_addr`） |
| 6 验收加载 | 旧机停后记快照：`sidmove players -ids ... -out before.json`；新机就绪且业务写入前比对：`-compare before.json`（如需同时落盘本次快照，`-out` 须与 `-compare` 指向不同文件，工具用 `os.SameFile` 拒绝同文件含符号/硬链接覆盖基线） | `EntityRepository` 冷加载；`Runtime.WaitEntityProjection`（只等本机投影） | `-compare` 按归一化 `_id` 核对前后完整玩家集合无差异（任一侧多出、缺失、字段变更或同侧存在自相矛盾重复行均报 `ErrChanged`）；抽样写入成功且 `_version` 连续递增 |

### 2.3 异常退出恢复与回滚预案

- **旧进程异常退出（`kill -9` / 掉电）**：WAL 中可能存在已确认但未投影至 Mongo 的写入。**严禁直接在新机用空 WAL 启动**，否则会丢失已确认数据。正确做法是在原机（或把原 WAL 持久卷挂载到新机，确保单写者）用**原 WAL 目录**重启同一 sid（需等待旧锁 `singleton.ttl` 过期），待恢复投影完成并正常停机、通过 `wal-drained` 后，再从第 4 步继续。
- **新进程启动或验收失败回滚**：正常停掉新进程（确保其 WAL 排空并通过 `wal-drained`）→ 确认锁释放 → 在旧机器原已排空的 WAL 目录重启旧进程 → 复核第 3、4、6 步检查点。

## 3. 检查工具

`cmd/sidmove` 为纯只读检查工具，不改数据、不切路由也不启停进程（生成工程内可运行 `go test ./cmd/sidmove`）：

```sh
# 1. 确认 WAL 已全部投影（进程未退、存在未确认记录或 WAL 损坏均返回非零）
#    基于 nestwal.Inspect（与 cmd/walinspect 同源），报告附带 databases.json 逻辑→物理库映射
go run ./cmd/sidmove wal-drained -dir data/wal/game/1000

# 2. 检查单实例锁持有者（不输出敏感令牌）
go run ./cmd/sidmove singleton -etcd 127.0.0.1:2379 -key /<project>/singleton:game:1000

# 3. 停旧机后抓取玩家基线，新机写入前比对（Player 为 dbscope=sid，可用 -sid 或 -db 指定库）
go run ./cmd/sidmove players -mongo "$URI" -config configs/service/config.game.yaml -ids 2001,2002 -out before.json
go run ./cmd/sidmove players -mongo "$URI" -config configs/service/config.game.yaml -ids 2001,2002 -compare before.json
```

`sidmove players` 核对规则：
- `-compare` 按归一化后的文档 `_id` 核对前后完整玩家集合（不比较行顺序，完全相同的重复行归并为同一样本）：任一侧多出或缺失玩家、内容不一致，或同一侧出现同一 `_id` 的自相矛盾重复行，均返回 `ErrChanged` 并以非零退出。
- 同时指定 `-out` 与 `-compare` 时，工具先打开但不截断目标文件，再对两份已打开句柄执行 `os.SameFile` 校验，拒绝指向同一文件（含符号链接与硬链接），防止覆盖基线快照。

## 4. 同机演练与故障模拟

正式跨机搬迁前，先在单机完整演练 §2 流程：

- **演练拓扑**：同一台机器起两个相同 `sid` 的 `game` 进程（A 与 B），分配不同的 `ops`/`TCP`/`advertise` 端口与显式 WAL 目录（B 为空）；持续用 GM 命令 `gm.player.add_item` 递增玩家物品并记录每次确认值；通过切换请求目标端口模拟路由切换。
- **正常迁移验收**：A 就绪后起 B → B 等待单实例锁且 `/readyz` 不通 → A 置 `maintenance` 并 SIGTERM 退出 → `wal-drained` 通过并打快照 → B 在约 `singleton.renew_interval`（默认 3s）内获锁就绪 → `players -compare` 无变化 → 切写入到 B 后每个（玩家, 物品）确认值严格加 1，Mongo 终值与 `_version` 增量完全匹配。
- **未排空故障模拟**：写入中对 `mongod` 发 SIGSTOP 冻结投影，随即 `kill -9` B，再发 SIGCONT；此时 `wal-drained` 必报 `drained: false` 且返回非零。在原 WAL 目录重启 B 并正常停机后，`wal-drained` 通过且 Mongo 追平全部确认值。

> 同机演练无法覆盖真实跨机网络、卷迁移、DNS/LB 切换与客户端重连，上线前须在目标多机环境补充演练。

## 5. 改 DAO 库名映射

DAO 标记 `db=` 是逻辑库名，WAL 只记逻辑名，投影时才按 `dataengine.databases`（或 `kitdataengine.WithDatabaseResolver`）换算为物理库名。因此**修改库名映射等同于离线搬库**：

| 步骤 | 操作 | 检查点 |
| --- | --- | --- |
| 1 停写 | 使用**原映射**正常停机所有写入相关逻辑库的进程（含跨进程写 Remote 实体的进程） | 进程退出且 `sidmove singleton` 显示锁已释放 |
| 2 排空 WAL | 异常退出的进程先用原映射在原 WAL 目录重启恢复，再正常停机 | 每个 sid 的 `sidmove wal-drained` 返回 `drained: true` 且 `databases` 为原映射 |
| 3 搬迁数据 | 用 `mongodump`/`mongorestore --nsFrom/--nsTo` 或 `$out` 将旧物理库集合复制到新物理库 | 文档数、抽样 `_version`/`_last_tx` 及 `sidmove players -db <新库>` 快照与旧库完全一致 |
| 4 切换启动 | 统一更新全部相关进程的 `dataengine.databases` 后启动 | 启动日志出现 `dataengine mod: database mapping logical=… physical=<新库>`，`databases.json` 已更新 |
| 5 回滚 | 新进程写入前：改回原映射重启即可（旧库未动）；新进程写入后：只能向前修复或再次停写搬库 | — |

**防呆与注意事项**：
- 若 WAL 中仍有未投影记录而映射已变更，框架会拒绝启动并报 `dataengine: database mapping changed while the WAL still holds unprojected records`，用原映射重启即可恢复。
- 框架不负责数据复制、多进程映射一致性核对，也无法拦截“WAL 已排空但忘了搬库”的情况（冷加载会误判为新玩家，经 `GetOrCreate` 建空档）。

## 6. 合服：把服 A 并入服 B

合服采用**别名合服**机制：A 的角色身份（PlayerID、`Role.ServerID`、slot、名字）全部保持不变，account 在 A 的记录写入 `MergedInto = B` 并置 `closed`；会话的承载服（`Role.ServingServerID`、`ServerIDClaim`）指向 B，原服记于 `OriginServerIDClaim`。game(B) 的进程与配置不变。

合服为停服窗口内的**离线操作**（A、B 均需停机），配套工具为 `cmd/accountctl`、`cmd/sidmerge`（核心实现见 [wiring/sidmerge](../../wiring/sidmerge/sidmerge.go)）以及只读预检 `roost project doctor` 的 `merge-readiness` 项。

```mermaid
flowchart LR
    C["0. 清单核对<br/>sidmerge checklist"] --> M["1-2. 停准入并停服 A/B<br/>处理发往 A 的持久总线"]
    M --> P["3. 双侧 Dry-Run 前置检查<br/>sidmerge + accountctl"]
    P --> S["4-5. 抽样快照 & 搬迁 sid 独占库<br/>sidmerge migrate -manifest"]
    S --> BIZ["6. 执行业务语义合并脚本<br/>World / 榜单 / 活动等"]
    BIZ --> AC["7-8. 写 account 别名 & 改入口<br/>accountctl merge-server"]
    AC --> UP["9-10. 起 B 校验快照<br/>开放 B 登录（退役 A）"]
    UP -. "合服回退" .-> RV["停 B 排空 → sidmerge revert<br/>→ unmerge-server → 重启 A/B"]
```

### 6.1 执行步骤

| 步骤 | 操作 | 检查点 |
| --- | --- | --- |
| 0 准备 | 运行 `go run ./cmd/sidmerge checklist` 确认按 sid 分库的逻辑库、共享库、持久总线项与业务合并脚本（§6.3） | 清单逐项明确负责人 |
| 1 停准入 | 将 A、B 置为 `maintenance`（`accountctl upsert-server -status maintenance`），接入层停止接收新连接 | — |
| 2 停服 | 按清单处理发往 A 的持久总线消息（死信与 JetStream RPC durable），随后向 A、B 发 SIGTERM 正常停机 | A、B 进程均退出，`sidmove singleton` 确认两锁已释放 |
| 3 前置检查 | 运行 `sidmerge migrate -from A -into B -dry-run` 与 `accountctl merge-server -from A -into B -note … -dry-run`（详见下方说明） | `migrate -dry-run` 返回 `ready: true` 且 `confirm` 项已人工核实；`merge-server -dry-run` 无拒绝 |
| 4 抽样快照 | `sidmove players -sid A -ids <抽样玩家> -out before.json` | 快照文件生成 |
| 5 搬迁独占库 | `go run ./cmd/sidmerge migrate -from A -into B -manifest merge-A.json` | 报告返回 `copied`/`already_present`；妥善保存 `merge-A.json`（回退必需）；源库先保留为只读归档 |
| 6 业务合并 | 执行 §6.3 中的业务语义合并脚本（World 单例、榜单、活动组等） | 业务核对通过 |
| 7 写别名 | 先加 `-dry-run` 预演，再执行 `accountctl merge-server -from A -into B -note "<窗口/工单>"`（自动拍平曾并入 A 的旧服） | `show-server -sid A` 显示 `merged_into: B`；`show-server -sid B` 的 `merged_from` 含 A |
| 8 切部署 | 区服列表标示“A（已并入 B）”；保留 A 的角色绑定数，地址和在线按 B 查 | 核对 B 的动态租约或静态保底地址；别名行的在线不能相加，缺人数不等于零 |
| 9 启 B 校验 | 启动 game(B)，开放登录前跑 `sidmove players -sid B -ids <同批玩家> -compare before.json` | `/readyz` 返回 200；玩家文档比对无变化 |
| 10 放开登录 | `accountctl upsert-server -sid B -status open`；彻底下线 game(A) | A 老角色成功登录 B；在 A 上 `CreateRole` 返回 `server … is merged into B` |

**前置检查与搬迁细节**：
- **`migrate -dry-run` 检查内容**：两侧 WAL 均排空且库名映射一致（WAL 不在本机时在对应机器跑 `wal-drained` 后加 `-from-wal-checked` / `-into-wal-checked`）；非 `dbscope=sid` 逻辑库在两侧指向同一 Mongo URI 与物理库（判定“同一 Mongo”直接比较 URI 主机列表与副本集名，两侧 URI 写法须完全一致）；A 的 outbox 为空或共用控制库；整个 Saga 存储内全部 Saga 均处于终态（Saga 不带 sid，他服运行中的 Saga 也会触发拦截）；按 sid 分库的数据无 `_id` 冲突；持久总线项由人工逐条确认（`sidmerge` 不直连 NATS）。
- **按 sid 独占数据拷贝**：逐集合保留 `_version`、`_schema`、`_last_tx` 与墓碑字段，重跑幂等，遇到 `_id` 冲突整体中止。注意 `game-demo` 的普通场景地形块与建筑随地图归属落在 `<库>_<A>`，若 A/B 使用同一张普通场景图导致块/建筑 `_id` 冲突，须先由业务决策丢弃或换图号再重跑。
- **在途换服拦截**：`accountctl merge-server` 通过 Redis `ZRANGEBYSCORE` 一次性拉取在途换服索引全集（无索引时一律拒绝）。只要 A 是任一在途换服的源服或目标服即报 `ErrTransferInProgress` 并列出 `transfers_in_flight`；需等待了结或用 `accountctl transfer-role abort` 中止（若有换服落入 A，重跑幂等的 `sidmerge migrate` 后再合服）。
- **防误启 A 守卫**：装配了 account 的 game 进程启动时由 `ServingGuardMod`（[wiring/account](../../wiring/account/serving_guard.go)）在 DataEngine 之前校验：发现 `MergedInto != 0` 或 30s 内连不上 account 即拒绝启动，避免误开 WAL 和 outbox。

### 6.2 合服回滚预案

1. 停服窗口内正常停掉 game(B)，并用 `sidmove wal-drained` 确认 B 的 WAL 已排空。
2. 执行回退迁移（无按 sid 独占数据的工程可跳过此步）：
   ```sh
   go run ./cmd/sidmerge revert -from A -into B -manifest merge-A.json
   ```
   工具校验 B 已排空、库名映射一致且清单文档均存在于 B 后，按 B 中**当前版本**写回 A 再按版本从 B 删除。
   - 清单外文档（含 B 原有文档与合服期间新产生文档）计入报告的 `new_in_target` 且不做迁移，合服期间新建文档归属由业务自行处理。
   - 若 `revert` 中途失败，已搬回文档会令原样重跑报 `missing` 而拒绝；需对照报告从 `merge-A.json` 移除已完成项后再重跑。
3. 执行 `accountctl unmerge-server -from A -note "…"` 清空 A 的别名（A 保持 `closed`；拍平时改指 B 的其他服不受影响）。
4. 使用**新的空 WAL 目录**启动 game(A)（旧目录可归档清理），改 A 状态为 `open` 并切回入口，再启动 B。

仓库提供完整合服与回退演练脚本 `scripts/test-demo-merge.sh`（需私有 Mongo 副本集、NATS JetStream、Redis 及 `etcd`/`jq`/`curl`/`mongosh`/`redis-cli`/`nats`）：

```sh
export ROOST_DATAENGINE_IT_MONGO_URI=...
export ROOST_DATAENGINE_IT_NATS_URL=...
export ROOST_DATAENGINE_IT_REDIS_ADDR=...
DEMO_MERGE_OUT=/abs/dir scripts/test-demo-merge.sh
```

### 6.3 持久总线消息与业务合并清单

仅“按 sid 寻址”的持久消息会因 A 退役无人消费，须在停服前确认并事后清理 durable：

| 总线/队列用法 | 是否按 sid 寻址 | A 退役后的处理 |
| --- | --- | --- |
| DataEngine 效果流（`dataengine.effects.stream`） | 否（共享 durable） | 确认 A 的 outbox 已清空 |
| Saga 流（`saga.stream`） | 路由步骤是（`<group>-<step>-<sid>`） | 合服前确保全部 Saga 到终态；合服后删除 A 的路由 durable（`nats consumer ls <流> \| grep -- '-A$'`） |
| SyncBus（`syncbus.transport: jetstream`） | 是（`sync_<topic>_<sid>_<hash>`） | 合服后删除 A 的 durable（`nats consumer ls <流> \| grep _A_`） |
| 服务 RPC（`nats.rpc.transport: jetstream`） | 是（`rpc_<服务>_<sid>_<方法>`） | 停服前确认无积压，合服后删除（默认 `core` 传输不落盘） |
| 可靠总线（`nats.reliable.enabled`） | 是（`<服务>:<sid>`） | 停 A 前通过 `bus.dlq.*` 导出、重放到 B 或丢弃（默认关闭） |
| Remote 快照兴趣 | 是（消费者 sid） | 按 `remote_entity.snapshot_interest_ttl` 自动过期，无需手工处理 |

需业务自行编写脚本合并的语义项：World 单例（`UniqueID = sid`，合服后只加载 World(B)）、按服排行榜、活动组 `activity.groups_file`、跨服 global `Routing`、按服唯一名冲突、按服邮件/聊天频道，以及业务数据内嵌的 sid 字段。

## 7. 单个玩家换服

单个玩家换服将角色从当前绑定服改绑至目标服，由 **account 绑定状态机**（[service/account/transfer.go](../../service/account/transfer.go)）与游戏侧 **[rehome 模块](../../modules/rehome/README.md)** 协同完成。**严禁仅调 account 改绑而不走游戏侧搬档**，否则目标服数据库缺少该玩家的 `dbscope=sid` 文档。

```mermaid
flowchart LR
    S1["1-3. 源服标离开中<br/>记意图 → account Begin"] --> S2["4-6. 断会话、等在途请求<br/>复核 → DataEngine 交出实体"]
    S2 --> S3["7. 搬档<br/>复制 dbscope=sid 文档到目标库"]
    S3 --> S4["8. account Commit<br/>ServerID 变更, BindEpoch+1"]
    S4 --> S5["9-10. 删源库旧档<br/>玩家首次进目标服到达"]
    S2 -. "失败 / 超时" .-> AB["account Abort<br/>删目标副本 → 撤离开屏障"]
    S3 -. "失败 / 超时" .-> AB
```

### 7.1 Account 绑定模型与不变量

角色记录关键字段：

| 字段 | 含义与变化规则 |
| --- | --- |
| `Role.ServerID` | 当前绑定服；建角时确定，仅换服 `Commit` 时修改（别名合服不改它） |
| `Role.BindEpoch` | 绑定代数；建角为 `0`，仅 `Commit` 时加 1（供会话 `BindEpochClaim`、slot 匹配与“换回来”判定使用） |
| `Role.TransferSeq` | 换服尝试序号；每次受理 `Begin` 或记下 `Abort`（含中止未发起 ID）均加 1，只增不减；发起时必须传当前 `ExpectSeq`，防止历史 `Begin` 重放复活 |
| `Role.Transfer` | 非空表示存在在途换服（唯一持久事实）；`Commit` / `Abort` 时清空 |
| `Role.LastTransfer` | 最近一次了结记录（供重发回放）；`Settled` 标记 slot 清理是否完成 |

核心不变量与机制：
1. **角色记录定终局**：`Commit` 与 `Abort` 在角色记录上按版本 CAS 竞争，先落盘者生效，不可逆转；判定结果一律以 account 返回的当前绑定为准，不能仅凭单个错误码猜测。
2. **Slot 先建后删**：`Begin` 时先在目标服建带 `TransferID` 和新 `BindEpoch` 的占位 slot，确保角色任何时刻都有可用 slot；`Commit` 或 `Abort` 落盘后再清理旧服 slot 或撤销目标占位。名字目录全局唯一且换服不改名；会话令牌不含服，换服后 `ValidateSession` 自动读到新服。
3. **步骤幂等与收尾补齐**：任一步中断可按相同换服 ID 原样重发；若 `LastTransfer.Settled == false`，后续重发 Commit/Abort、`SelectRole` 或下次 `Begin` 会自动补完 slot 清理。因崩溃残留的无主占位会在 `SelectRole`、下次 `Begin`、Commit 补占位或目标服 `CreateRole` 时自动撤除并累加 `role_transfer.stray_hold_released`（无后台清扫，不挡业务）。
4. **期限与清扫**：默认期限 `DefaultTransferTTL = 10m`（上限 `MaxTransferTTL = 24h`）。到期后 `Commit` 返回 `ErrTransferStale` 并记为 `expired:` 中止；account 进程每 `TransferSweepInterval = 30s` 扫描在途索引（每次最多 `TransferSweepBatch = 100` 条）自动中止过期换服。Redis Cluster 上 account 的 `key_prefix` 必须带 hash tag（如 `{acct}`），否则 Mod 初始化报错。
5. **源服崩溃恢复**：源服重启后由 `rehome_recover.go` 在后台自动核对本服旧档（若 account 已绑他服且目标库版本一致则补搬确认后删源档；若目标服已产生新写入则保留旧源档并打 Error 交由运维对账），并通过 `ListRoleTransfers` 续做未完成的在途换服。

### 7.2 接口契约速查

| 接口 | 作用 | 常见拒绝错误 |
| --- | --- | --- |
| `RoleBinding(playerID)` | 只读查询当前绑定、代数、序号与在途/最近换服 | `ErrRoleMissing`、`ErrConflict`（建角未发布） |
| `BeginRoleTransfer(playerID, req)` | 校验 `ExpectEpoch`/`ExpectSeq`/`FromSID`，写 `Transfer` 并建目标占位 | `ErrTransferInProgress`、`ErrTransferStale`、`ErrServerInvalid`/`ErrServerClosed`、`ErrRoleLimit`、`ErrRangeInvalid` |
| `CommitRoleTransfer(playerID, id)` | 确认占位 → 改 `ServerID`/`BindEpoch+1` → 清新 slot 标记 → 删旧 slot → 置 `Settled` | `ErrTransferStale`（已中止/过期/非在途）、`ErrServerInvalid`/`ErrServerClosed`、`ErrRoleLimit` |
| `AbortRoleTransfer(playerID, id, reason)` | 清 `Transfer`、`TransferSeq+1` → 删占位 → 置 `Settled`（无在途换服时中止未知 ID 同样受理，用于终结结果未知的 `Begin`） | `ErrTransferStale`（已提交，附带最新绑定）、`ErrTransferInProgress`（另一 ID 在途） |
| `ListRoleTransfers(fromSID)` / `RoleBindingsAway(sid, ids)` | 批量只读接口（上限分别 1000 / 500），供源服恢复循环使用 | `ErrNoTransferIndex`（角色存储未启用在途索引） |

换服期间其他接口行为：`ValidateSession`/`SelectRole` 仍返回源服并附带 `Transfer`；认证器在 `BindEpochClaim`（必写）外于在途期间写入 `TransferClaim`（`<目标sid>:<换服ID>`，仅认证瞬间快照，准入必须以 account 当前绑定为准）；目标服占位上 `CreateRole` 返回 `ErrRoleLimit`；`Admin.ResolvePendingCreation` 对占位返回 `ErrNotResolvable`；`UpdateProfile`/`MarkLogout` 不受影响。

### 7.3 运维工具与人工干预

命令由 `login` 模块注册在 [cmd/accountctl](../../demo/cmd/accountctl/operator.go.tmpl) 上，直连 account 存储；所有写操作均要求 `-note`：

```bash
# 查看角色绑定、在途换服与最近了结记录
go run ./cmd/accountctl show-role -player 1000001

# 列出在途换服（-from 0 或省略时查全服）
go run ./cmd/accountctl transfer-role list -from 1000

# 人工发起（自动读取当前代数与序号，-id 省略时自动生成）
go run ./cmd/accountctl transfer-role begin -player 1000001 -to 1001 -note "工单 4711"

# 人工提交（走 Admin.CommitRoleTransferWithNote）或中止
go run ./cmd/accountctl transfer-role commit -player 1000001 -id <ID> -note "1000 已退出，wal-drained 通过"
go run ./cmd/accountctl transfer-role abort  -player 1000001 -id <ID> -note "源服排空超时"
```

> **人工 `commit` 红线**：执行前必须满足以下条件之一——① 源服进程存活且已将玩家交出并立起拒写屏障；② 源服进程已退出且 `sidmove wal-drained` 通过。**两条均不确定时一律执行 `abort`**，角色安全留在源服不丢数据。

### 7.4 演练与验证脚本

```sh
# 离线模块场景测试
roost module verify rehome

# 真实进程演练（单机 macOS + 嵌入式 TCP，六个崩溃点 SIGKILL 恢复）
DEMO_REHOME_OUT=/abs/out bash scripts/test-demo-rehome.sh

# 起服预加载拦截旧档 + Redis Cluster account 与过期清扫演练（另需 ROOST_MIRROR_LOCAL_REDIS_CLUSTER）
REHOME_PRELOAD_OUT=/abs/out bash scripts/test-rehome-preload-cluster.sh
```

> 真实进程演练目前覆盖单机与嵌入式 TCP；独立 Gate、Linux 与跨机物理卷迁移场景需在目标环境自行演练。`game-demo` 中因 `alliance` 同时加载 Player 且带原生步骤 `alliance_credit`，Player 不可改配 `preload=startup`；换服 ID 须由调用方保证全局不复用。

## 8. 常见问题与排查

| 现象 | 原因 | 处理方式 |
| --- | --- | --- |
| `transfer-role list` 出现已超 `DeadlineUnix` 的条目 | account 进程未运行或清扫失败 | 检查 account 进程状态与清扫日志；过期换服无法提交，需重新发起 |
| 源服已不可恢复，且存在未过期在途换服 | 源服无法重启续做 | 确认源服 WAL 已排空（`wal-drained`）后再人工 `commit`；否则直接 `abort` 或等待过期清扫 |
| `commit` 返回 `ErrServerClosed` / `ErrServerInvalid` | 目标服在换服期间被合服或删除 | 执行 `abort` 后另选开放的目标服重新发起 |
| `commit` / `abort` 执行中途报错 | 网络抖动或进程中断 | 用同一个 `-id` 原样重跑，已完成步骤自动幂等跳过 |
| `abort` 返回 `ErrTransferStale` | 该换服实际上已提交，角色已在目标服 | 查看随错误打印的绑定信息；如需退回原服，发起一次新的反向换服 |
| 账号在某服 `CreateRole` 报 `ErrRoleLimit`，但 `show-role` 显示 `LastTransfer.Settled=false` | 上次换服的 slot 收尾尚未完成 | 重跑上次的 `commit`/`abort`，或让玩家执行一次 `SelectRole` 登录触发自动补完 |
| `begin` 报 `ErrTransferStale`（transfer seq 过期） | 读绑定后有其他发起或中止落地 | 重跑 `begin` 重新读取最新绑定即可（重放旧 Begin 报此错属于预期保护） |
| 源服重启日志出现 Error 提示目标服已有新版本旧档保留 | 换服提交后、删源档前源服崩溃，期间目标服已写入新数据 | 人工核对目标服与源服旧档差异，确认目标服数据最新后清理源服冗余文档 |
