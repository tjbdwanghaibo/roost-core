# 静态 Player 迁移

静态绑定下，每个玩家都绑定在一个 game sid 上。这篇讲四种会改变“玩家数据在哪里”的运维操作：把一个 sid 整体搬到另一台机器（第 1～4 节），改 DAO 的库名映射（第 5 节），把一个服并入另一个服（第 6 节），以及把单个玩家换到另一个服（第 7 节）。

计划停服搬机、改库名、合服或给玩家换服之前，先读对应的小节。每一步都写明用到的现有能力和检查点。检查和数据工具都在 game-demo 模板里：[cmd/sidmove](../../demo/cmd/sidmove/main.go.tmpl)、[cmd/sidmerge](../../demo/cmd/sidmerge/main.go.tmpl) 和 `cmd/accountctl`。

## 1. 迁移的对象

玩家建角时，account 把他绑定到一个 game sid，记在 `Role.ServerID`（[service/account/types.go](../../service/account/types.go)）。之后只有单个玩家换服（[§7](#7-单个玩家换服account-一侧)）会改它。

同一个 sid 同一时刻只有一个进程，这由 App 的单实例锁保证。game 进程只为绑定在自己 sid 上的玩家服务，见 demo 的 [playerowner.go](../../demo/internal/service/game/playerowner.go.tmpl)。所以在当前绑定下，一个玩家的请求只有一个承载进程。

换服提交之后、删源档之前，源服如果崩溃，会留下一份旧源档。源服重启时的起服核对会认出并删掉它。目标服已经先写过这个玩家时，旧源档保留给运维处理。见[源服重启后的恢复](#源服重启后的恢复)。

所以跨机迁移搬的是 **sid**：旧机器上的 sid 进程停下，新机器上同一 sid 的进程接管，玩家仍绑定在原 sid。另外两种操作要分开看：

| 想做的事 | 做法 |
| --- | --- |
| 把一个 sid 搬到另一台机器 | 本篇第 2～4 节 |
| 把单个玩家改绑到另一个 sid | [§7 单个玩家换服（account 一侧）](#7-单个玩家换服account-一侧)。account 提供改绑接口和换服状态；游戏侧由 rehome 模块负责源服停写、交出实体、sid 库搬档和到达。必须走完整流程，不能只调 account 的接口改绑 |
| 把整个服并入另一个服 | 别名合服，见 [§6](#6-合服把服-a-并入服-b)。角色仍绑定原服，由承载服的进程服务 |

数据只以已落库（Mongo）的为准。WAL 只保证本机落库。新机器用空的 WAL 目录启动，不搬运旧机器 WAL 里的热状态，见[数据引擎指南](guide/03-dataengine.md)的“维护与升级”一节。

整个流程正确与否取决于一点：**旧进程的 WAL 在新进程启动前已全部投影并确认**。

## 2. 把一个 sid 搬到另一台机器

| 步骤 | 做什么 | 用到的现有能力（源码） | 检查点 |
| --- | --- | --- | --- |
| 0 准备 | 新机器部署同版本的程序和同一份配置（同 sid），只改本机地址：`ops.addr`、`player_access.tcp.addr`、`etcd.advertise_addr`。WAL 目录用本机一个**空**目录：`dataengine.wal.dir` 不写时是工作目录下的 `data/wal/<服务>/<sid>`，game 服务即 `data/wal/game/<sid>`，新机器上本来就是空的。在同一台机器上演练时，显式写一个空目录。网络要能到同一套 Mongo / NATS / Redis / etcd | 配置 | `--check-config` 通过 |
| 1 拒绝新准入 | ① account 把该 sid 标为 maintenance，阻止在这个 sid 上新建角色。② 负载均衡 / DNS 不再把新连接导向旧机器 | `Service.UpsertServer`（[service/account/service.go](../../service/account/service.go)；demo 用 `cmd/accountctl upsert-server -status maintenance`）。maintenance 只拒绝 `CreateRole`，**不拒绝已有角色登录**；已有玩家的准入要靠第 2 步的停机关闭 | accountctl 输出 `"status": "maintenance"` |
| 2 停写 | 向旧进程发 SIGTERM，走正常停机。Service.Shutdown 先断开本进程服务中的全部玩家（`PlayerOwners.CloseServedSessions`），之后新请求被 Nest 以 `nest: stopped` 拒绝。各 Mod 逆序停止 | App 停机顺序；demo [service.go](../../demo/internal/service/game/service.go.tmpl) 的 `Shutdown` | 进程已退出。以 PID 为准，不以停机命令返回为准。停机没完成，不要进入下一步 |
| 3 等投影落库 | DataEngine 停机时先 `Projector.Flush`：WAL fsync，再回放到一轮没有可处理的记录。然后关闭 Projector、WAL、Outbox | `Runtime.Shutdown` → `Projector.Flush`（[runtime.go](../../framework/dataengine/engine/runtime.go)、[projector.go](../../framework/dataengine/engine/projector.go)） | `sidmove wal-drained -dir <旧 WAL 目录>` 输出 `drained: true`：checkpoint 等于最后一条记录，或者没有记录。进程仍持有 `writer.lock` 时它拒绝检查 |
| 4 释放单实例锁 | 全部 Mod 停完后，App 删除锁键 `<singleton.key_prefix>:<服务名>:<sid>`。新进程启动时先等这把锁，日志是 `singleton: waiting for the current holder to release or expire`。等到 `singleton.startup_wait` 还拿不到，就以 `ErrSingletonHeld` 退出，不 Init 任何 Mod | App 单实例锁（[singleton.go](../../framework/app/singleton.go)） | `sidmove singleton -key ...` 输出 `held: false`，或者锁已由新进程持有（`pid` 是新进程的） |
| 5 路由切换 | 玩家侧：负载均衡 / DNS / 独立 Gate 把这个 sid 的接入地址改到新机器，客户端重连并重新认证。account 会话里的 `server_id` 不变。服务侧不用手工切：NATS 总线按 sid 寻址，新进程订阅后就能收到；etcd 注册由旧进程停机时 `Deregister`、新进程启动时 `Register`，键是 `<etcd.service_prefix><服务>/<sid>`，值是新的 `advertise_addr`；JetStream durable 消费者与 Mongo outbox 由新进程从持久游标接着处理 | etcd `Discovery.Register` / `Deregister`（[discovery.go](../../infra/network/etcd/driver/discovery.go)）；SyncBus / Saga / effects 的 durable 消费者 | 新进程 `/readyz` 返回 200；etcd 注册键指向新地址 |
| 6 新节点加载与校验 | 新进程冷加载玩家时读 Mongo，schema 校验在水合之前。`WaitEntityProjection` 只等本进程自己的投影，不知道旧机器的 WAL，所以第 3 步必须通过 | `EntityRepository` 冷加载；`Runtime.WaitEntityProjection` | 停旧进程后跑 `sidmove players -ids ... -out before.json`；新进程就绪、业务写入之前跑 `-compare before.json`，结果应为未变，说明空窗期没有第三个写者。再抽样写入，应成功，且 `_version` 从旧值接着增长 |
| 7 失败回退 | 新进程起不来或校验失败时：正常停掉新进程，它的 WAL 同样会排空；确认 `wal-drained` 通过；再在旧机器启动。旧 WAL 目录已全部确认，可以复用。单实例锁保证两边任何时候都不并存 | 同上 | 回退后同样做第 3、4、6 步的检查 |

### 进程异常退出之后

kill -9 或掉电之后，WAL 里可能有已经确认给业务、但还没投影进 Mongo 的记录。这时不能在新机器用空 WAL 目录接管，否则这些写入会丢失。

正确做法：在**原 WAL 目录**上重启同一个 sid，让它恢复并投影。可以在原机器上重启，也可以把那个持久卷原样挂到新机器上，只要仍是单写者。然后正常停机，`wal-drained` 通过后，再从第 4 步继续。

崩溃进程的单实例锁要等 `singleton.ttl` 过期，所以重启时会先等这段时间。

### 空窗期

从旧进程停机到新进程就绪，这个 sid 不处理请求。跨服 saga 的步骤重试预算要覆盖这段时间。

demo 的赠礼 saga 把 debit 的重试次数设成能覆盖一次崩溃重启：`singleton.startup_wait + ttl + 45s`，见生成的 `config.game.yaml` 和 `gift_saga_budget_test.go`。空窗超过预算的步骤会进入补偿或人工处理。

按 sid 路由的 saga 步骤（见 [SAGA](SAGA.md) 的“按 sid 路由步骤”一节）在空窗期留在这个 sid 的 durable `<group>-<step>-<sid>` 上，别的进程收不到。新进程绑定同一个 durable 后接着处理。路由地址不变，不需要改投。

### Directory 与 global 路由

`service/directory` 管全局名字的预留、提交和释放，与玩家所在的机器无关，迁移时不用动它。

`service/global` 的 `RouteBinding` 记的是“哪个 global 实例服务这个 game sid”，由 `BeginMigration` / `CompleteMigration` / `AbortMigration` 按 epoch CAS 修改。game sid 换机器时这个绑定不变。只有搬 global 实例本身时，才走那套迁移。

## 3. 检查工具

game-demo 的 `cmd/sidmove` 只读：不搬数据，不切路由，也不起停进程。

```sh
# 第 3 步：旧进程停完之后，WAL 是否全部确认。
# 进程还在跑、尾部有未确认记录、WAL 损坏，都以非零码退出。
go run ./cmd/sidmove wal-drained -dir data/wal/game/1000

# 第 4 步：单实例锁现在被谁持有。不打印锁值里的令牌。
go run ./cmd/sidmove singleton -etcd 127.0.0.1:2379 -key /<project>/singleton:game:1000

# 第 6 步：停旧进程后记一份快照，新进程写入前比较。
go run ./cmd/sidmove players -mongo "$URI" -config configs/service/config.game.yaml -ids 2001,2002 -out before.json
go run ./cmd/sidmove players -mongo "$URI" -config configs/service/config.game.yaml -ids 2001,2002 -compare before.json
```

`players` 按 `-config` 里的 `dataengine.databases` 换算 Player 所在的物理库。Player 是 `dbscope=sid`，所以库名后面还要加 `_<sid>`；`-sid` 不写时取配置里的 sid。也可以用 `-db` 直接指定完整的库名。

`wal-drained` 的报告带 `databases` 字段，内容是旧进程记在 WAL 目录 `databases.json` 里的逻辑库 → 物理库映射。新机器的 `dataengine.databases` 要和它一致，否则新进程会去别的库里冷加载同一批玩家。

`wal-drained` 基于 `nestwal.Inspect`（[inspect.go](../../framework/nestwal/inspect.go)）。它和 [cmd/walinspect](../../cmd/walinspect/main.go) 做同样的只读检查，先取 `writer.lock`，再比较最新有效 checkpoint 与最后一条记录的位置。

这个工具的判断有单元测试，在生成工程里用 `go test ./cmd/sidmove` 跑。

## 4. 在一台机器上演练

上线前，先在一台机器上把第 2 节完整走一遍。

搭法：

- 在同一台机器上起两个 game 进程，当作机器 A 和 B。两者用同一个 sid，不同的 ops、TCP 和 advertise 端口，各自显式写一个 WAL 目录，B 的为空。account 等支撑服务照常起真实进程。
- 写入负载用一个循环：经 ops 的 GM 命令 `gm.player.add_item` 给几个玩家的几个物品轮流加 1。每次请求返回加完后的数量，把每次确认都记下来。
- “路由切换”就是把这个循环的目标端口从 A 改到 B。

正常迁移时应当看到：

1. A 就绪后启动 B。B 记 `singleton: waiting for the current holder to release or expire`，持有者是 A 的 PID；B 的 `/readyz` 不通，也不创建 WAL 目录。
2. 把 sid 标为 maintenance，然后向 A 发 SIGTERM，写入循环不停。A 记 `singleton: released`，之后的请求得到 `nest: stopped` 或连接被拒。
3. 对 A 跑 `wal-drained`，结果 `drained: true`，checkpoint 与最后一条记录位置相同。记一份玩家快照。
4. B 在 A 释放锁之后、大约一个重试间隔（`singleton.renew_interval`，缺省 3s）内记 `singleton: acquired`，随后就绪。`players -compare` 结果为未变。
5. 写入切到 B，跑一阵后停 B，对 B 跑 `wal-drained`，应通过。

核对结果：每个（玩家, 物品）的确认数量都严格逐次加 1，B 上第一次确认正好比 A 上最后一次多 1。最终 Mongo 里的数量等于最后一次确认，`_version` 的增量等于确认次数。A 和 B 从不同时持有锁。

异常退出时应当看到：

- 写入中直接 `kill -9` B，再在原 WAL 目录重启 B。它要先等旧锁过期才就绪。正常停机后迁回 A，确认数量接着加 1，最终 Mongo 等于最后一次确认。投影跟得上时，kill -9 之后 `wal-drained` 也可能直接通过。
- 想得到“未排空”的状态：写入中对 mongod 发 SIGSTOP，让投影停住，期间 `kill -9` B，再发 SIGCONT。这时 `wal-drained` 报 `drained: false`，以非零码退出，Mongo 里的数量落后于已确认的数量。如果此刻在新机器上用空 WAL 接管，这些已确认的写入就丢了。在原 WAL 目录重启 B 并正常停机后，`wal-drained` 通过，Mongo 追上最后一次确认。

同机演练测不到真实的跨机网络、磁盘卷迁移、DNS / 负载均衡切换和客户端重连。这些要在你自己的多机环境里再走一遍。

## 5. 改 DAO 库名映射

DAO 标记里的 `db=` 是逻辑库名。物理库名由 `dataengine.databases` 或 `kitdataengine.WithDatabaseResolver` 决定，见[数据引擎指南](guide/03-dataengine.md)的“投影与幂等”一节。

WAL 只记逻辑名，投影时才换算成物理名。所以**改映射等于把数据搬到另一个库**，要遵守和搬机同样的停写纪律：

| 步骤 | 做什么 | 检查点 |
| --- | --- | --- |
| 1 停写 | 用**原映射**正常停机所有写这些逻辑库的进程，包括跨进程写 Remote 实体的进程 | 进程已退出，单实例锁已释放（`sidmove singleton`） |
| 2 排空 WAL | 停机时 DataEngine 会把 WAL 全部投影确认。异常退出的进程，先用原映射在原 WAL 目录重启恢复，再正常停机 | 每个 sid 跑 `sidmove wal-drained`，结果 `drained: true`，报告里的 `databases` 是原映射 |
| 3 迁移数据 | 离线把旧物理库的集合复制到新物理库，用 `mongodump` / `mongorestore --nsFrom/--nsTo`，或 `$out`。核对文档数与 `_version` | 新库的文档数、抽样的 `_version` / `_last_tx` 与旧库一致；`sidmove players -db <新库>` 与 `-db <旧库>` 的快照相同 |
| 4 改映射启动 | 改所有进程的 `dataengine.databases`，再启动 | 启动日志有 `dataengine mod: database mapping logical=… physical=<新库>`；WAL 目录里的 `databases.json` 更新为新映射 |
| 5 回退 | 新进程写入之前：改回原映射启动即可，旧库没动过。写入之后：只能向前修复，或者停写后再搬一次 | — |

框架会拦下一种情况：WAL 里还有未投影的记录，映射却变了。这时进程拒绝启动，报 `dataengine: database mapping changed while the WAL still holds unprojected records`，并点名哪个逻辑库从哪个物理库变到了哪个。记下的映射不会被覆盖，用原映射重启即可恢复。没有 `databases.json` 的 WAL 是引入映射之前写下的，按“物理名就是逻辑名”比较。

下面这些框架不管，要靠运维流程保证：

- 第 3 步的数据复制与核对。
- 多个进程的映射是否一致。
- WAL 排空后改了映射，却忘了迁移数据。这时新库是空的，冷加载得到“从未创建”，`GetOrCreate` 会新建玩家。

## 6. 合服：把服 A 并入服 B

合服用别名的方式完成。A 的角色身份一律不变，包括 PlayerID、`Role.ServerID`、slot 和名字。account 在 A 的服务器记录上写 `MergedInto = B`。此后会话里的承载服（`Role.ServingServerID`、`ServerIDClaim`）是 B，Gate 和嵌入 TCP 都把 A 的角色连到 B 的 game。

B 的 game 进程、配置和代码都不变，进程仍只认自己的 sid。原服放在 `OriginServerIDClaim` 里，怎么显示由业务决定。

合服是停服窗口内的**离线**操作，A 和 B 都要停机。工具：

- game-demo 的 `cmd/accountctl`：改 account 记录。
- game-demo 的 `cmd/sidmerge`：处理跟着 sid 走的数据，逻辑在 [wiring/sidmerge](../../wiring/sidmerge/sidmerge.go)。
- `roost project doctor` 的 `merge-readiness` 一项：只读，打印和 `sidmerge checklist` 同一份清单。

### 6.1 步骤

| 步骤 | 做什么 | 检查点 |
| --- | --- | --- |
| 0 准备 | 读清单：`go run ./cmd/sidmerge checklist`。清单列出要搬的按 sid 分库的逻辑库、两侧必须在同一位置的共享逻辑库、持久总线消息、需要业务语义的合并。业务按 §6.3 准备自己的合并脚本 | 清单里每一项都有负责人 |
| 1 公告、停准入 | A、B 的 account 状态改为 maintenance（`accountctl upsert-server -status maintenance`），接入层停止接受新连接 | — |
| 2 停服 | 先按清单的 `bus` 项处理发往 A 的持久消息，包括可靠总线的死信和 JetStream RPC 的实例 durable。然后正常停机 A、B 的 game 进程（SIGTERM，等进程退出） | 进程已退出；`sidmove singleton` 显示两把锁都已释放 |
| 3 前置检查 | 跑 `sidmerge migrate -dry-run` 和 `accountctl merge-server -dry-run`，检查项见表后的“前置检查” | `migrate -dry-run` 报告 `ready: true`，`confirm` 项已逐条确认；`merge-server -dry-run` 不再拒绝 |
| 4 抽样快照 | `sidmove players -sid A -ids <A 的抽样玩家> -out before.json`。game-demo 的 Player DAO 是 `dbscope=sid`，所以要用 `-sid A` 读 A 的库 | — |
| 5 迁移按 sid 独占的数据 | `go run ./cmd/sidmerge migrate -from A -into B -manifest merge-A.json`，细节见表后的“迁移按 sid 独占的数据” | 报告里有 `copied` / `already_present`；清单文件保存好，回退要用。源库保留为只读归档，确认无误后由运维手动删除 |
| 6 业务语义合并 | 跑业务自己的合并脚本（§6.3） | 业务自己的核对 |
| 7 account 记录 | 先跑 `accountctl merge-server -from A -into B -note "<窗口、工单>" -dry-run` 看会改哪些记录，再去掉 `-dry-run` 执行。A 写上 `MergedInto = B` 并置为 `closed`；原来并入 A 的服一并改指 B（拍平）。写之前会再查一次在途换服，见表后的“在途换服” | `accountctl show-server -sid A` 显示 `merged_into: B`；`show-server -sid B` 的 `merged_from` 含 A |
| 8 部署层 | 服务器列表显示“A（已并入 B）”，并给出 B 的接入地址。嵌入 TCP 部署把 A 的接入域名 / 端口指到 B。独立 Gate 不需要配置 | — |
| 9 启动 B | 启动 game(B)。开放登录前跑 `sidmove players -sid B -ids <同一批玩家> -compare before.json`：Player 已在第 5 步原样拷进 B 的库，文档应未变。再按清单核对迁入的文档 | `/readyz` 返回 200；比较通过 |
| 10 开放登录 | 把 B 的状态改回 open。之后不再部署 game(A) | A 的角色登录到 B；在 A 上 `CreateRole` 被拒（`server … is merged into B`） |

#### 前置检查

第 3 步的命令：

```sh
go run ./cmd/sidmerge migrate -from A -into B [-from-config …] [-into-config …] -dry-run
go run ./cmd/accountctl merge-server -from A -into B -note … -dry-run
```

`migrate -dry-run` 检查这些项：

- 两侧 WAL 都已排空，并且配置里的库名映射与该进程最后一次运行时记下的相同。
- 每个不按 sid 分库的逻辑库，在两侧都位于同一个 Mongo 的同一个物理库。
- A 的 outbox 为空，或者两侧共用控制库。
- saga 全部处于终态。
- 按 sid 分库的数据做 `_id` 冲突扫描。
- 持久总线清单要人工确认（`confirm`）。

WAL 不在本机时，到那台机器上跑 `sidmove wal-drained`，通过后在 `migrate` 上加 `-from-wal-checked` / `-into-wal-checked`。

`merge-server -dry-run` 在 A 是某个在途换服的来源或目标时拒绝，报 `ErrTransferInProgress`，并在 `transfers_in_flight` 里列出这些换服。处理办法：等它们了结（源服还在跑的会自己提交或中止），或者用 `accountctl transfer-role abort -player P -id ID -note …` 中止它们，然后再跑一次。

#### 迁移按 sid 独占的数据

第 5 步把 A 的 `<物理名A>_<A>` 逐集合原样拷进 B 的 `<物理名B>_<B>`，两侧各按自己的 `dataengine.databases` 换算。拷贝带上 `_version`、`_schema`、`_last_tx` 和墓碑字段。

- 遇到冲突整体停止，不覆盖也不跳过。
- 重跑是幂等的。
- 没有 `dbscope=sid` DAO 的工程，这一步什么也不写。

game-demo 里按服分库的有 Player、World，以及分区场景的地形格账本 `TerrainCellEditor`。普通场景里的地形块、建筑和玩家编辑账本是 `dbscope=boot`，按地图归属选库：

- 普通场景的图属于本服，这些数据也在 `<库>_<A>` 里，会被拷进 B 的库。
- 分区场景的图跨服共享，这些数据在共用库里，这一步不搬。
- 因此逻辑库 main 是混合库。

两个服的普通场景如果是同一张图（同样的块坐标与锚点），块和建筑的 `_id` 相同、内容不同，这一步会按冲突整体停止，并逐条报告冲突。先由业务决定 A 的图怎么处理（丢弃、换图号或另开一张图），再重跑。terrain 模块按服分库的块与建筑也是这样。

#### 在途换服

account 的 `MergeServer` 负责检查在途换服，`sidmerge` 不连 account。以 A 为来源或目标的在途换服一个都不能有。角色存储没有在途索引时也拒绝，因为证明不了没有。

检查一次读出在途索引的全集。这是同一时刻的快照，不按偏移翻页；在 Redis 上是一条 `ZRANGEBYSCORE`。读的那一刻已在途的一个都不会漏，读完之前已了结的按角色记录剔除。

检查在写之前做一次，不与写原子。检查之后才落下的发起，由提交时的拒绝（目标服已被并走）和期限中止兜底。

第 7 步执行时如果还查到在途换服，就拒绝，什么也不写。这样的换服是第 3 步之后才发起的；那时 A 已是 maintenance，只可能是人工发起。等它们了结后，如果有换服提交到了 A，先重跑第 5 步的 `migrate`（幂等）把它的档搬过去，再合服。

#### 误启动 A

装配了 account 的 game 进程启动时，`ServingGuardMod`（[wiring/account](../../wiring/account/serving_guard.go)）会向 account 查本服的记录：

- `MergedInto != 0`：拒绝启动，并点名承载服。
- 一直查不到 account：在 30 秒内重试，仍查不到也拒绝启动。无法证明本服没被并入，就不写数据。
- 本服还没在 account 登记：放行。

它排在 DataEngine Mod 之前，DataEngine 把它列为可选依赖。所以拒绝启动时，WAL 和 outbox 都还没打开。

### 6.2 回退

1. 在停服窗口内停掉 game(B)，用 `sidmove wal-drained` 确认已排空。
2. 跑 `go run ./cmd/sidmerge revert -from A -into B -manifest merge-A.json`。它先核对三件事：B 已排空；清单里记的库名与按配置重新换算的相同；清单上的每份文档都在 B 里。然后把每份文档按 B 里的**当前版本**写回 A 的源库，再按版本从 B 删掉。
3. 跑 `accountctl unmerge-server -from A -note …` 清空别名。A 保持 closed。拍平时一并改指 B 的其他服不受影响。
4. 用**新的** WAL 目录部署 game(A)。旧目录已排空，可以清掉。执行 `accountctl upsert-server -sid A -status open`，接入层改回 A；再启动 B。

没有按 sid 独占数据的工程，只需要第 1、3、4 步。

`revert` 不动清单之外的按 sid 独占文档，只在报告的 `new_in_target` 里按“逻辑库/集合”计数。清单只记迁入的文档，所以 B 合服前自己的文档和合服期间新产生的文档都算在里面，不区分。想知道合服期间新产生了多少，用合服前另外记下的 B 的文档数相减。合服期间新产生的文档，框架无法判断归属，由业务按自己的键规则处理，否则它们留在 B。

`revert` 中途失败时，已搬回的文档在 A、不在 B。原样重跑会把它们报成 `missing` 并整体拒绝。对照报告，从清单里去掉已搬回的项再跑。

#### 合服演练脚本

仓库的 `scripts/test-demo-merge.sh` 用 game-demo 把 6.1 和 6.2 完整走一遍：建数据、`wal-drained`、`migrate` 与重跑、`merge-server`、误启动 A 被拒、B 冷加载迁入的 Player 文档并写入、A 的老角色经登录入口拿到 A 的进服票据后在 B 上握手（嵌入 TCP 与独立 Gate 各一次）、经独立 Gate 登录 A 的角色、`revert` 与 `unmerge-server` 之后角色回到 A。

它需要私有的 Mongo 副本集、NATS JetStream 和 Redis，etcd 由脚本自己起；PATH 上要有 `etcd`、`jq`、`curl`、`mongosh`、`redis-cli` 和 `nats`：

```sh
export ROOST_DATAENGINE_IT_MONGO_URI=...   # 私有 Mongo 副本集
export ROOST_DATAENGINE_IT_NATS_URL=...    # 私有 NATS（JetStream）
export ROOST_DATAENGINE_IT_REDIS_ADDR=...  # 私有 Redis
DEMO_MERGE_OUT=/abs/dir scripts/test-demo-merge.sh   # 输出目录，必须是绝对路径
```

这个演练没有开地形，前面说的普通场景同图冲突不在它的覆盖范围内。

### 6.3 持久总线消息与业务合并清单

`sidmerge` 按 A 的配置列出下面这些总线用法，对应 `checklist` 和 `migrate -dry-run` 报告里的 `bus` 段。发往 A 的消息里，只有“按 sid 寻址”的会因为 A 退役而没人消费：

| 用法 | 持久？ | 按 sid 寻址？ | A 退役后 | 处理 |
| --- | --- | --- | --- | --- |
| DataEngine 效果流 `dataengine.effects.stream` | 是 | 否：共享 durable（game-demo 的 `game-level-up-mail`、`game-activity-phase`，saga 的 `roost-saga-start` / `-result`） | 已发布的由 B 消费；A 暂存、未发布的留在 outbox | outbox 检查 |
| saga 流 `saga.stream` | 是 | 部分：Mongo 步骤是共享 durable（`game-gift-deliver` 等）；路由步骤（赠礼扣款 / 退款、公会玩家步骤）每个 sid 一个 durable `<group>-<step>-<sid>`，命令只投给 saga 的路由 sid | 路由到 A 的非终态 saga 推进不了，只会走到超时与补偿 | saga 全部终态（检查）；合服后删 A 的路由 durable（`nats consumer ls <流> \| grep -- '-A$'`） |
| SyncBus（`syncbus.transport: jetstream`） | 是 | 是：每个主题每个 sid 一个 durable `sync_<topic>_<sid>_<hash>`（以及 `.live`） | 广播副本没人消费，到流的 max age 时丢弃；B 有自己的 durable，不会丢只发给 A 的东西 | 合服后删 A 的 durable（`nats consumer ls <流> \| grep _A_`） |
| 服务 RPC（`nats.rpc.transport: jetstream`） | 是 | 是：请求流里的实例 durable `rpc_<服务>_<sid>_<方法>` | 发往 A 的请求一直等到 request TTL，调用方超时；不会重投给 B | 停服前确认 A 的实例 durable 没有积压，合服后删除。缺省的 `core` 传输不落盘 |
| 可靠总线（`nats.reliable.enabled`） | 是（Redis） | 是：去重收件箱与死信按消费者 `<服务>:<sid>` 存放 | A 的死信没人重放 | 停 A 前用 admin `bus.dlq.*` 列出，重放到 B 或丢弃，由业务决定。缺省关闭 |
| Remote 快照兴趣 | 是（Redis） | 是：消费者 sid | 按 `remote_entity.snapshot_interest_ttl` 过期 | 无 |

下面这些合并需要业务语义，框架只列出，不实现：

- World 单例：UniqueID = sid，合服后只加载 World(B)。World(A) 的计数、进度和未到期的定时要并入 World(B) 或丢弃。World 的 DAO 是 `dbscope=sid` 时（game-demo 就是），`migrate` 会把 World(A) 的文档拷进 B 的库，但那里没有人加载它，它的定时也不会触发。
- 按服排行榜：并存或重算。
- 活动组 `activity.groups_file`：移除 A。
- 跨服 global `Routing`：解除 A 的绑定。
- 按服唯一的名字：定改名规则。
- 按服的邮件 / 聊天频道。
- 业务数据里记着的 sid。

## 7. 单个玩家换服（account 一侧）

换服是把一个角色从它绑定的服改绑到另一个服。本节讲 account 一侧的契约：绑定怎么记、换服状态怎么走、四个接口、运维工具。实现在 [service/account/transfer.go](../../service/account/transfer.go)。

游戏侧由业务模块 [rehome](../../modules/rehome/README.md) 接上。game-demo 已经装了它：`PlayerOwners` 实现驻留与迁出表，saga 步骤按当前绑定准入，登录先过进入前检查，GM 命令是 `gm.player.rehome`。

一次换服在游戏侧按这个顺序走：

1. 源服给这名玩家打“离开中”标记。从此写闸门拒绝他新的请求。
2. 记意图。
3. 向 account 发起。
4. 断开会话，等在途的请求执行完。
5. 复核检查，跑离开钩子。
6. DataEngine 交出实体，之后拒写。
7. 搬档。Player 的 DAO 是 `dbscope=sid`，要把他的文档从源服的库复制到目标服的库。
8. 向 account 提交。
9. 删源服库里的那几份。
10. 玩家第一次进入目标服时到达。

每一步失败时怎么收尾，见 rehome 模块说明的“一次换服的流程”一节。

提交还是中止，按 account 带回的**当前绑定**判定：承载服、绑定代数、在途的换服。不要按单个错误码判定。应答丢失之后重发，得到的 stale 或“中止成功”说明不了那个 ID 当年有没有提交。

### 源服重启后的恢复

源服重启后不等玩家登录。rehome 的恢复循环在 `game/modules/rehome/rehome_recover.go`，由 rehome manager 在 Background 里启动。它做两件事。

第一件是起服核对本服库里的玩家。提交之后、删源档之前崩溃，会留下 account 已经绑到别的服的旧档。这些旧档不加载，按“已迁走”落定：立屏障，补搬确认，按版本删本服的。目标服已有别的版本时，本服这份保留并记一条 Error。Player 起服预加载（`preload=startup`）的工程由预加载的准入检查否决这些旧档：不加载，也不再列库，旧档补搬到目标库后删除。

第二件是接着做没做完的换服。它定期按 account 的在途索引（`ListRoleTransfers`），把本服发起、还没做完的换服接着做。过了期限的提交会被拒绝，按没换成收尾。

### 7.1 模型

角色记录上和换服有关的字段：

| 字段 | 含义 | 什么时候变 |
| --- | --- | --- |
| `Role.ServerID` | **当前绑定服**。account 不另存建角服 | 建角时写定，之后只有换服的提交会改它 |
| `Role.BindEpoch` | 绑定的代数 | 建角时 0，每次提交加 1。发起与中止不改 |
| `Role.TransferSeq` | **换服尝试的序号** | 建角时 0。每受理一次发起加 1，每记下一次中止加 1，中止一个没发起过的 ID 也算。只增不减。提交、被拒绝的请求、在途 ID 的重发、已中止 ID 的重发都不改它 |
| `Role.Transfer` | 非空表示换服在途。这是“这个角色正在换服”的唯一持久事实 | 发起时写，提交或中止时清 |
| `Role.LastTransfer` | 最近一次了结（提交或中止）的换服。重发时据此回放 | 提交或中止时写 |
| `LastTransfer.Settled` | slot 上的收尾做过没有。对已中止的换服，它只说明“当时撤过一次”，见 7.2 的“收尾谁来补” | 收尾完成时写 |

`ServerID` 和别名合服无关。合服不改 `ServerID`，承载服仍由 `ServingServerID` 给出。

`BindEpoch` 让调用方说明“我看到的是哪一版绑定”。会话的 `BindEpochClaim`、slot 的代数、游戏侧判断“换回来了”都按它。

`TransferSeq` 挡住重放。发起时必须带上读到的值（`TransferRequest.ExpectSeq`）。一个 Begin 发出之后，只要有任何一次发起或中止落了地，它就过期了。所以中止过的换服不会被重放复活。`LastTransfer` 只留最近一次了结的换服，更早中止的 ID 在记录上已经看不到，靠记住 ID 拒绝不了。

`TransferSeq` 和 `BindEpoch` 分开，是因为中止不改绑定。如果让中止推进 `BindEpoch`，旧会话的 claim 会出错，游戏侧“换回来了”（代数至少加 2）的判断也会出错。

slot 仍按 `账号@服` 存：

- 目标服的 slot 在发起时就建好。它带 `TransferID`（占位标记）、角色的 PlayerID 与建角计划，以及它所属的那一代绑定（`Slot.BindEpoch`，是提交之后的代数）。
- 提交之后清掉标记，它就是角色在新服的正式 slot。
- 一个 slot 只有在 PlayerID、建角计划、绑定代数都与角色相符时才算可用。所以同一时刻一个角色至多有一个可用的 slot。

名字目录不分服，换服不改名。换过服的角色，名字在目录里的 owner 仍是建角时的“旧 slot 键 / 计划 ID”，和新服 slot 键算出来的不一致。这没有影响：建角判定表对已发布的 slot 和换服占位都不读名字。名字仍全局唯一，别的账号、本账号在旧服重新建同名角色都得到 `ErrNameTaken`。account 没有改名接口。

会话令牌不含服。换服之后旧令牌仍然有效，`ValidateSession` 读到的是新的绑定服。

不变量：

1. 角色记录定结果。提交还是中止，由角色记录上的一次版本比较决定，先落的生效。已提交的不能被中止，已中止的不能被提交，也不能用同一个 ID 重新发起。中止之前发出的任何 Begin 带的是旧的 `TransferSeq`，从此都发起不了，不论之后又有多少次发起与中止。
2. slot 先加后删。目标服的占位在改绑之前就在。旧服的 slot、被中止的占位，只在角色记录定了结果之后才删。角色任何时刻都能登录，不会出现“绑定在某个服、那里却没有它的 slot”。
3. 任何一步之后停下都可以重跑。跨记录的写不是原子的。每一步按内容认记录（换服 ID、PlayerID、绑定代数），重发同一个请求就补完剩下的步骤。同一个 ID 幂等。
4. 占位以角色记录为准。占位只在角色写下 `Transfer` 之后才建，但建的那一刻角色可能已经变了：这次换服已被中止、已提交，或换成了另一次。一个带 `TransferID` 的 slot 只有两种情况作数：它在角色的绑定服上（换服已提交、标记还没清），或者角色在途的换服就是它（同一个 ID、目标服、绑定代数）。其余的是没有人认的占位，谁碰到谁撤：先读 slot，再读角色，按版本与身份条件删除。作数的那两种永远不在这条路上删。

### 7.2 接口

四个接口都在 `Accounts` 上，经总线可调。发起与提交的是源服的 game 进程，冷准入时任何 game 进程都要读绑定。

| 接口 | 做什么 |
| --- | --- |
| `RoleBinding(playerID)` | 只读。返回当前绑定服、承载服、绑定代数、换服尝试序号、在途与最近了结的换服。不写 |
| `BeginRoleTransfer(playerID, TransferRequest{ID, FromSID, To, ExpectEpoch, ExpectSeq, TTLSeconds, Note})` | 登记换服，占住目标服的名额。角色仍绑定源服，照常可登录 |
| `CommitRoleTransfer(playerID, transferID)` | 改绑到目标服，`BindEpoch` 加 1 |
| `AbortRoleTransfer(playerID, transferID, reason)` | 角色留在源服，撤掉占位，这个 ID 记为已中止，`TransferSeq` 加 1。重发不再加 |

另有两个只读的批量接口，给源服重启后的恢复用：

| 接口 | 做什么 |
| --- | --- |
| `ListRoleTransfers(fromServerID)` | 列出在途的换服，按期限从早到晚。`fromServerID` 为 0 时不按发起服过滤。至多 `MaxListedTransfers`（1000）条。角色存储没有在途索引时答 `ErrNoTransferIndex` |
| `RoleBindingsAway(serverID, playerIDs)` | 返回这些玩家里此刻不由 `serverID` 承载的。一次至多 `MaxBindingBatch`（500）个。不存在的、建角没发布的不返回 |

返回值都是 `RoleBinding{PlayerID, ServerID, ServingServerID, BindEpoch, TransferSeq, Transfer, LastTransfer}`。`ErrTransferStale`（560118）和 `ErrTransferInProgress`（560119）两种拒绝会同时带回当前的绑定。

`BeginRoleTransfer` 的 `ExpectEpoch` / `ExpectSeq` 是读到的 `BindEpoch` / `TransferSeq`，都必须是当前值。0 不是“不检查”。同一个在途 ID 的重发不看这两个字段。

#### 拒绝

| 接口 | 错误 | 什么时候 |
| --- | --- | --- |
| `RoleBinding` | `ErrRoleMissing` | 角色不存在 |
| `RoleBinding` | `ErrConflict` | 建角没发布 |
| `BeginRoleTransfer` | `ErrTransferInProgress` | 另一次换服在途 |
| `BeginRoleTransfer` | `ErrTransferStale` | ID 已了结；`ExpectEpoch` 不是当前代数；`ExpectSeq` 不是当前序号（读到绑定之后有别的发起或中止落了地，重读绑定再发起）；`FromSID` 不是当前承载服 |
| `BeginRoleTransfer` | `ErrServerInvalid` | 目标服不存在，或就是当前服 |
| `BeginRoleTransfer` | `ErrServerClosed` | 目标服已并入别服或不是 open；角色的绑定服已并入别服 |
| `BeginRoleTransfer` | `ErrRoleLimit` | 账号在目标服已有角色、待定的建角计划或别的占位 |
| `BeginRoleTransfer` | `ErrRangeInvalid` | ID 为空或超长；TTL 为负或超过 24 小时；备注超长 |
| `CommitRoleTransfer` | `ErrTransferStale` | ID 已中止、不是在途的那一次、没有发起过；期限已到（见下面的“期限”） |
| `CommitRoleTransfer` | `ErrServerInvalid` / `ErrServerClosed` | 目标服在换服期间被删除 / 并入别服。带回绑定，由调用方中止 |
| `CommitRoleTransfer` | `ErrRoleLimit` | 目标名额已不是这次换服的占位。带回绑定，由调用方中止 |
| `AbortRoleTransfer` | `ErrTransferStale` | ID 已提交。带回已提交的绑定，按已提交处理 |
| `AbortRoleTransfer` | `ErrTransferInProgress` | 在途的是另一个 ID |

#### 写入顺序与中途停下

`BeginRoleTransfer` 分三步：

1. 角色写 `Transfer`，`TransferSeq` 加 1。
2. 建占位。
3. 再读一次角色，确认它仍然认这次换服。

- 停在第 1 步之后：重发同一个 Begin 补上第 2 步，或者直接 Commit（它会先补占位）。
- 第 2 步发现名额被抢先占了（与目标服上的建角竞争）：撤掉第 1 步，答 `ErrRoleLimit`。序号不退回，原样重放这个请求不会再被受理。
- 第 3 步发现这次换服在第 1、2 步之间已被了结：比如 Abort 看到“还没有占位”就收了尾，之后占位才落地。这时撤掉刚留下的占位，答 `ErrTransferStale`（已中止、已提交）或 `ErrTransferInProgress`（在途的已是另一次），并带回当前绑定。已提交的那个 slot 不动。
- 停在第 2、3 步之间（占位刚写完进程就退出）：留下的占位由之后的入口撤，见下面的“没有人认的占位”。

`CommitRoleTransfer` 的顺序：确认占位在（缺了补上）→ 角色改 `ServerID` 和代数、清 `Transfer`、写 `LastTransfer` → 清新服 slot 的标记 → 删旧服 slot → 记 `Settled`。在角色写之前停下，什么也没变。之后停下，角色已在新服可用，重发补完收尾。

`AbortRoleTransfer` 的顺序：角色清 `Transfer`、`LastTransfer` 记未提交、`TransferSeq` 加 1 → 删占位 → 记 `Settled`。先写角色再删占位，是因为反过来的话，并发的 Commit 可能在占位被删之后把角色改绑过去。之后停下，重发补完。每次重发都会再看一眼目标服，中止当时还没写下的占位在这里撤掉。

#### 期限与清扫

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `DefaultTransferTTL` | 10 分钟 | `TTLSeconds` 为 0 时的期限 |
| `MaxTransferTTL` | 24 小时 | `TTLSeconds` 的上限 |
| `TransferSweepInterval` | 30 秒 | account 进程清扫过期换服的间隔 |
| `TransferSweepBatch` | 100 | 一次清扫至多中止的换服数 |

期限写进 `Transfer.DeadlineUnix`，用系统时间。`now >= DeadlineUnix` 算过期。

期限之内中途停下的，由源服向前恢复：rehome 的恢复循环按 `ListRoleTransfers` 续做，或者玩家登录源服时续做。

到了期限就不能再提交。迟到的 `CommitRoleTransfer` 答 `ErrTransferStale`，并当场把这一次记为已中止，`LastTransfer.Note` 以 `expired:` 开头。没有人来提交的，由 account 进程的清扫（`SweepExpiredTransfers`）中止。

中止对源服是安全的。角色一直绑在源服，源服还在做的那一次会拿到 stale 和“仍在本服”的绑定，按中止收尾：删目标库副本，撤屏障。

清扫和迟到提交的中止，都只在“仍在途且已过期”时落地，在同一次 CAS 里再看一遍。和并发的提交之间，先落的生效。

#### 在途索引

在途索引是角色记录上 `Transfer` 非空的玩家，按期限排序，和角色记录在同一次原子写里维护。Redis 上它是角色存储自带的有序集合 `<key_prefix>:transfers`，和值在一个脚本里写。进程内的实现是 `MemoryRoles`。

Redis Cluster 上脚本要求同一个 slot，所以 account 的 `key_prefix` 必须带 hash tag，比如 `{acct}`。没有时 Mod 初始化报错。

#### 中止一个没发起成功的 ID

当前没有换服在途时，中止一个没发起成功的 ID 也会被接受，记为已中止，`TransferSeq` 加 1。于是一个迟到的 Begin 不能再把它做起来。

Begin 结果未知时，调用方用这个办法得到确定的结论。这个结论不会过期。之后再有多少次发起与中止，哪怕它们把 `LastTransfer` 换成了别的 ID，那个 Begin 带的都是旧序号。

#### `ErrTransferStale` 的含义

`ErrTransferStale` 的意思是：你手里的绑定或换服 ID 不是当前的。发起方读绑定和发 Begin 之间，有别的发起或中止落了地，序号就变了，也会得到它。重读绑定再发起就行。

两个发起方同时发起，一个被受理，另一个得到 `ErrTransferInProgress`。

#### 收尾谁来补

结果已定而 slot 没收尾（`LastTransfer.Settled` 为 false）时，下面这些入口读到就会补完：

- 重发的 Commit / Abort
- 这个角色的下一次 `SelectRole`
- 这个角色的下一次 `BeginRoleTransfer`

补完之前，另一头的名额仍按已占用回答。提交后是旧服，中止后是目标服，在那里 `CreateRole` 得到 `ErrRoleLimit`。迟到的收尾只删绑定代数更旧的 slot，不会删掉角色后来换回来的那一个。

#### 没有人认的占位

这是不变量 4 说的情况。Begin 或 Commit 停在写占位这一步时，如果期间换服被中止了，占位可能在中止的收尾之后才落地。Begin 自己的第 3 步、Commit 被中止抢先后的补偿会撤掉它。进程在这之前退出，它就留了下来。

之后会撤它的入口：

- 这个 ID 重发的 Abort。
- 这个角色的 `SelectRole`。最近一次了结是中止时，每次登录多读一次目标服的 slot。撤不掉只记 Warn，不挡登录。
- 这个角色下一次受理的 Begin。先看上一次中止的目标服，再看这一次的目标服。
- Commit 补占位时。
- 账号在那个服的 `CreateRole`。

后三个入口不依赖 `LastTransfer` 还指着那个服。

没有后台清扫。没有人再碰那个名额，占位就一直在，但它也不挡任何人。每释放一个，计数 `role_transfer.stray_hold_released` 加一。

#### 人工提交

人工提交走 `Admin.CommitRoleTransferWithNote`。它不上总线，由 `accountctl` 调用。它和 `CommitRoleTransfer` 是同一个提交，另外要求备注，备注写进 `LastTransfer.Note`。

### 7.3 换服期间其他接口

| 接口 | 换服在途时 |
| --- | --- |
| `ValidateSession` / `SelectRole` | 照常返回源服，并带上 `Transfer`（`Role.Transfer` / `Session.Transfer`）。握手被拒时客户端拿不到原因，所以 account 和认证器都不拒绝，放不放行由登录端点决定 |
| 认证器 | Gate 的 `AccountAuthenticator` 和 game-demo 嵌入 TCP 的 `auth.go` 在原有 claim 之外写两项。`BindEpochClaim` 总是写，值是绑定代数的十进制，没换过服是 `0`。`TransferClaim` 只在换服在途时写，值由 `account.TransferClaimValue` 给出（`<目标 sid>:<换服 ID>`），用 `account.ParseTransferClaim` 读回。claim 是认证那一刻的快照 |
| `CreateRole` | 目标服的占位一律答 `ErrRoleLimit`，同名也是，因为那个角色此刻未必绑定在目标服。没有人认的占位先撤掉，再按空名额处理。提交之后在新服同名返回这个角色，别的名字答 `ErrRoleLimit`，和普通角色相同。旧服的名额在收尾之后让出，可以再建一个新角色 |
| `Admin.ResolvePendingCreation` | 拒绝占位，答 `ErrNotResolvable`。占位不是悬挂的建角计划，只由提交或中止了结 |
| `UpdateProfile`、`MarkLogout` | 不受影响 |

### 7.4 运维：查看与人工了结

工具是 game-demo 的 [cmd/accountctl](../../demo/cmd/accountctl/operator.go.tmpl)，命令登记在 login 模块的 accountctl 上。它直接连 account 的存储。三个 `transfer-role` 步骤都要求 `-note`，备注写进角色记录。

```bash
# 这个角色绑定在哪、有没有在途的换服（Transfer）、最近一次是怎么了结的（LastTransfer）
go run ./cmd/accountctl show-role -player 1000001
# 人工发起：按读到的承载服、绑定代数和换服尝试序号发起。不给 -id 时自动生成，结果里给出。-ttl 可指定期限秒数
go run ./cmd/accountctl transfer-role begin -player 1000001 -to 1001 -note "工单 4711"
# 在途的换服与期限（-from 只看某个服发起的），JSON 列表，没有时是 []
go run ./cmd/accountctl transfer-role list -from 1000
# 人工提交 / 中止一次在途的换服
go run ./cmd/accountctl transfer-role commit -player 1000001 -id <ID> -note "1000 已退出，wal-drained 通过"
go run ./cmd/accountctl transfer-role abort  -player 1000001 -id <ID> -note "源服排空超时"
```

人工提交之前，必须满足下面两条之一：

1. 源服进程还在，它已经把这个玩家排空并卸载，并且保持着不再加载的屏障。也就是 rehome 流程里“交出实体”已经做完。
2. 源服进程已经退出，并且 `go run ./cmd/sidmove wal-drained -dir <源服的 WAL 目录>` 通过（见 [§3](#3-检查工具)）。这说明 WAL 里没有未投影的记录，这个玩家最后的写入都已落库。

**警告：** 两条都不满足就提交，目标服加载到的可能是旧数据，源服随后的投影会撞上版本比较而 fail-stop。拿不准时中止：角色留在源服，什么也不丢。

常见情形：

| 现象 | 处理 |
| --- | --- |
| `transfer-role list` 里有早已过了 `DeadlineUnix` 的条目 | account 的清扫（每 30 秒一次）应该已经中止了它。看 account 进程是不是在跑，日志里有没有清扫失败。期限之后的 `commit` 一律被拒绝并记为中止，要换服就重新发起 |
| `transfer-role list` 里期限未到，源服已经没了 | 源服重启后，它的恢复循环会接着做。源服不再起来时，确认上面的第 2 条之后 `commit`，否则 `abort`，或者等期限到了由清扫中止 |
| `commit` 答 `ErrServerClosed` / `ErrServerInvalid` | 目标服在换服期间被并入别服或删除。`abort`，换一个目标重新发起 |
| `commit` / `abort` 中途报错 | 原样重跑同一条命令（同一个 `-id`）。已经做过的步骤不会重做 |
| `abort` 答已提交（`ErrTransferStale`，同时打印绑定） | 这次换服已经提交，角色在目标服。要回去就再换一次 |
| 账号在某个服建角得到 `ErrRoleLimit`，而 `show-role` 显示 `LastTransfer.Settled` 为 false | 上一次换服的收尾没做完。重跑那一次的 `commit` / `abort`，或者让玩家重新登录一次 |
| `begin` 答 `ErrTransferStale`，说序号（transfer seq）不是当前的 | 读到绑定之后有别的发起或中止落了地。重跑 `begin`，它每次都重读绑定。拿一个抓下来的旧 Begin 请求重放得到它是预期的，那次换服已经被中止 |

### 7.5 跑换服的测试

模块自带离线用例：

```sh
roost module verify rehome
```

真实进程的演练有两个脚本。它们需要 Mongo 副本集、NATS、Redis，以及 etcd、jq、curl、mongosh、redis-cli、nats、python3。连接地址由环境变量 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL`、`ROOST_DATAENGINE_IT_REDIS_ADDR` 给出，输出目录要写绝对路径。

```sh
# account、两个 game（1000 / 1001）、alliance 等协作者，玩家走嵌入式 TCP
DEMO_REHOME_OUT=/abs/out bash scripts/test-demo-rehome.sh
# Player 起服预加载与 Redis Cluster 上的 account，另需 ROOST_MIRROR_LOCAL_REDIS_CLUSTER
REHOME_PRELOAD_OUT=/abs/out bash scripts/test-rehome-preload-cluster.sh
```

`test-demo-rehome.sh` 在六个点 SIGKILL 源服，保留原 WAL 重启，不登录任何一方，等 account 绑定与 Mongo 给出结果后再核对：account 和玩家入口唯一归属、计数和资产、WAL 恢复。

`test-rehome-preload-cluster.sh` 覆盖两条路径。一是 Player 起服预加载时，准入检查否决 account 绑在别处的旧档。二是 account 走 Redis Cluster 时，`key_prefix` 不带 hash tag 会在 Mod 初始化被拒；源服从不启动的在途换服，由 account 进程的清扫到期中止。

## 限制

### sid 搬机与库名映射

- 框架没有一条命令自动完成 sid 搬机（停写、排空、切换并处理部分完成）：要由运维按第 2 节的步骤执行，`sidmove` 只做检查，中途失败按第 2 节的回退步骤人工处理。
- 把 sid 标为 maintenance 只拒绝 `CreateRole`，不拒绝已有角色登录；要挡住已有玩家，得停掉旧进程。
- 进程异常退出后，如果在新机器用空 WAL 目录接管，已确认但未投影的写入会丢失；先在原 WAL 目录重启同一个 sid，排空后再搬。
- 空窗期超过 saga 步骤重试预算时，这些步骤会进入补偿或人工处理；预算至少要覆盖 `singleton.startup_wait + ttl` 再加上进程被拉起、Init 和订阅的时间，demo 的赠礼 saga 按 `singleton.startup_wait + ttl + 45s` 设。
- 改库名映射时，框架不负责复制和核对数据，也不检查多个进程的映射是否一致；排空后改了映射却忘了迁数据，`GetOrCreate` 会在空的新库里新建玩家。

### 合服

- 两个服的普通场景是同一张图时，`sidmerge migrate` 会因块与建筑的 `_id` 冲突整体停止；先由业务决定 A 的图怎么处理，再重跑。
- `sidmerge` 不连 NATS：持久总线一项只能列出、由运维确认，它不会自动检查积压。
- `sidmerge` 判断“同一 Mongo”时比较 URI 的主机列表和副本集名，同一集群换个主机名写也会被判为不同而拒绝；两侧要写成相同的 URI。
- saga 记录不带所属 sid，前置检查看的是整个 saga 存储；同一存储里其他服还在运行的 saga 也会让检查不通过，要等它们到终态。
- 被并走的服是在途换服的来源或目标时，`MergeServer` 答 `ErrTransferInProgress` 并在 `transfers_in_flight` 列出它们（见 [§6.1](#61-步骤) 第 3、7 步）；角色存储没有在途换服索引时，`merge-server` 一律拒绝合服。检查之后才落下的发起，由提交时的拒绝和期限中止兜底。
- `revert` 分不清 B 合服前自己的文档和合服期间新产生的文档；合服期间新产生的归属由业务按自己的键规则处理，否则留在 B。
- `revert` 中途失败后原样重跑会把已搬回的文档报成 `missing` 并整体拒绝；从清单里去掉已搬回的项再跑。

### 单个玩家换服

- 真实进程演练只在单机上跑过，不含独立 Gate。跨机部署和物理卷迁移下的换服没有测过，上线前要自己演练。
- game-demo 的 Player 不能改成起服预加载：alliance 也加载 Player，预加载要写 `service=game`，而 Player 上有 saga 原生步骤 `alliance_credit`，生成器不允许原生步骤落在指定了 service 的 kind 上。
- 提交之后、删源档之前源服崩溃，旧源档由起服核对清理；如果目标服在源服重启之前已经写过他（版本不同），源档会保留并记 Error，要运维对账。
- 角色的绑定服或目标服已并入别服时，发起会被拒绝；提交时目标服已并入别服也会被拒绝。承载着别的服的服（别人并入它）是普通的源与目标。
- 换服 ID 要由调用方保证不复用。account 按 ID 只认在途的那一次和最近了结的那一次：拿一个早已了结的 ID、带着当前的代数与序号重新发起，会被当作一次新的换服受理。
- 当前没有换服在途时，重发一个早已被别的了结覆盖掉的 ID 的 Abort，会被当作“中止一个没发起过的 ID”再记一次，即使它当年是提交的。
- account 只负责绑定，不搬玩家 DAO。只调 account 改绑而不走游戏侧的搬档，目标服的库里可能没有玩家数据。要走 rehome 的完整流程，由它负责 `dbscope=sid` 文档的复制和条件删除；可去的服仍由业务规则限定。
- 独立 Gate 的会话 claims 由激活通知（`GameDependencies.OnActivated`）交给 Game，但它只是认证时的快照；恢复和准入要核对 account 的当前绑定，不要拿快照当持续的写授权。
- 没有人认的占位没有后台清扫，没人再碰那个名额时它会一直留着，但不挡任何人。
- rehome 模块自己的限制见 [rehome 模块说明](../../modules/rehome/README.md) 的“限制”一节。
