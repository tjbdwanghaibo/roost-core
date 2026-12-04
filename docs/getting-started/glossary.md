# 术语表

本表用工程直觉解释 Roost 文档与源码中最高频的核心概念。想看某个机制的详细契约或用法，点击每条末尾的延伸链接即可。

---

## 实体与数据建模

### Entity（实体）
具有唯一身份（`EntityID` = `Kind` + `UniqueID`）和生命周期的游戏对象，例如玩家（`Player`）、怪物（`Monster`）、房间（`Room`）、公会（`Alliance`）。Entity 是 Nest 加锁、事务提交与状态同步的基本单元。并非所有业务数据都要拆成独立 Entity——只把需要独立并发边界或独立生命周期的对象建模为 Entity。见 [Nest 调度与实体](../core/nest-entity.md)。

### Component（组件）
挂载在 Entity 上的行为单元，用于按业务域拆分代码（如背包组件、装备组件、签到组件）。**切记**：凡需要随事务回滚或落盘的数据必须放在 DAO 中，不要在 Component 的普通结构体字段里私存可变业务状态。

### DAO（Data Access Object）
由 `//roost:dao` 标记并经代码生成器产出的持久化数据对象。业务代码通过生成的 setter 修改字段时，DAO 会自动记录脏路径（用于 MongoDB 递归 `$set/$unset` 增量写库）以及同步脏标记（用于生成 Protobuf 同步补丁），并在事务失败时支持内存回滚。见 [DataEngine 递归增量持久化](../core/dataengine-incremental.md)。

### Companion（伴生实体，绑定 / 解绑）
让一个主实体（如 `Player`）和它的附属子实体（如 `ActivityPlayer`）共享同一个本地锁域的机制，业务在主实体的 handler 中可直接读写伴生实体，无需每次显式声明多目标锁，同时两者仍保持各自独立的 EntityID、DAO 文档与回滚边界。支持两种形态：
- **DAO 声明伴生**（`entity:"companion"` / `entity:"companion,remote=managed"`）：在父 DAO 字段上直接声明，由生成器自动接管 Kind 分配、创建、加载与随主体删档。
- **手工伴生**（`companionOf`）：运行期可主动**绑定**（开启同锁域直取路径）或**解绑**（撤销直取路径，不删除实体也不改 ID）。
详见 [DAO 声明的伴生、managed 与 Mirror](../core/dao-entity-relations.md) 与 [Entity 伴生](../core/entity-companions.md)。

### Peer Group（对等实体组）
无主从关系的一组本地实体，在当前 `EntityManager` 内共享一个非零 `GroupID`。发往任一成员的 Nest handler 派发时会自动锁住整组成员并纳入同一事务与 Sync，适合人数有界且频繁互相改写的本地实体（如小规模固定房间成员）。没有组长，也没有独立的组 DAO。见 [对等实体组](../core/entity-peer-groups.md)。

---

## 并发调度与事务

### Nest（short / long / io 三池与 Await）
Roost 的核心消息调度器与实体锁管理器。它为每个声明的目标 EntityID 维护保序链，按固定顺序加锁，避免死锁与竞态。内部划分三个执行池：
- **short 池（短业务池）**：默认业务池，持实体锁执行常规快速逻辑。
- **long 池（长业务池）**：同样持实体锁，用于隔离耗时较长的业务计算，防止拖慢短业务 worker。
- **io 池（I/O 池）**：禁止持有实体锁，专门执行冷加载、Remote 准备与外部查询。
- **`nest.Await`**：当 handler 需要查询外部接口或慢存储时，调用 `Await` 会先释放实体锁、将慢操作派发到 `io` 池，完成后再重新取锁恢复后续业务逻辑。详见 [Nest 三池与 Await](../core/nest-await.md)。

### Guard（实体锁作用域）
Nest 在执行业务 handler 期间授予的实体访问凭据，覆盖本次声明的所有目标实体（以及其绑定的伴生实体或对等组）。业务代码只在 handler 生命周期内操作 Entity，严禁自行手动取原生锁或将实体指针逃逸到后台 goroutine。

### Fence（熔断保护）
当某笔事务的持久化提交进入**结果未知（Indeterminate）**状态（例如 WAL fsync 异常或关键提交链路超时），框架无法确认该笔修改是否已生效时，会立刻对该 Nest 引擎触发 Fence，拒绝后续所有不安全写入，直到进程停机并从 WAL 完成恢复。这与普通的业务参数校验错误有本质区别。见 [Nest 调度与实体](../core/nest-entity.md#6-判断回复错误是否已提交能否重试)。

---

## 持久化与一致性

### DataEngine / WAL / 异步落库（Projector）
Roost 的持久化引擎由两段接力组成：
1. **本地 WAL（Write-Ahead Log）**：事务提交时先顺序追加到本地预写日志，保障进程崩溃（甚至被 `SIGKILL` 强杀）后已确认数据不丢失。
2. **异步落库（Projector）**：后台 Projector 持续消费已提交的 WAL 记录，合并脏路径并生成 BSON `$set/$unset` 增量写回 MongoDB。
因此，“WAL 确认”与“MongoDB 里可查到最新值”存在短暂异步窗口。见 [DataEngine 持久化](../core/dataengine.md)。

### 持久级别（Durability）
每个 Nest handler 均可按业务重要性声明持久化级别：
- **`memory`**：纯内存计算或只读查询，不写 WAL，禁止修改持久字段。
- **`async`**：写入 WAL 内存/缓冲队列即释放锁并回复，兼顾高吞吐与进程级防丢（普通写业务常用默认级别）。
- **`pipelined`**：入队分配 LSN 后立即释放实体锁，在锁外通过组提交完成 WAL fsync 后再回复调用方——兼顾热点实体的锁并发度与掉电级持久化。
- **`strict`**：持有实体锁期间同步等待 WAL fsync 完成后再释放锁并回复，语义最严但锁持有时间包含磁盘 I/O。
详见 [Nest 事务、WAL 与 Outbox](../core/nest-transaction-wal.md) 与 [Nest Pipelined 提交](../core/nest-pipelined-commit.md)。

### Transactional Outbox（事务性发件箱）
将需要对外投递的异步副作用（如升级发邮件、跨服事件通知）与实体状态改动写入同一条 WAL 记录，保证“业务提交了，消息一定不会丢”。消费者按幂等键消费，需自行应对至少一次（at-least-once）投递。

### 结果未知（Indeterminate）
当调用方超时，或收到 `nest.ErrCommitIndeterminate`、`entity.ErrRemotePersistenceIndeterminate` 等哨兵错误时，表示请求**可能已经提交，也可能未提交**。此时绝对不能直接重发同业务操作（尤其扣款、发奖类请求），必须结合稳定业务幂等键向权威状态核对。

---

## 状态同步与空间视野

### Sync / EntitySync / Profile / `self_sync`
- **EntitySync**：将服务端实体的 DAO 变化自动编译为强类型 Protobuf 补丁，通过全量基线（Full）+ 增量帧（Delta）下发客户端；支持周期同步与 `ModeOnChange`（变更驱动 + 50ms 兜底）。
- **Profile**：面向不同观察者角色的数据裁剪视图（例如“本人可见的私有字段”与“其他玩家可见的公开字段”），避免服务端敏感字段泄露给客户端。
- **`self_sync`**：自动将玩家自己的 `Player` 实体私有/公开视图推送给该玩家当前连接的便捷装配能力。
详见 [Sync、Lockstep 与客户端](../core/sync.md) 与 [Entity Sync 生产契约](../core/entity-sync.md)。

### Interest / Block AOI / 区域摘要（Region Summary）
- **Interest**：管理“每个玩家会话此刻能看到哪些实体”的订阅与退订控制器，超观察者上限时支持按实体排队等待空位。
- **Block AOI**：将地图按空间网格分块，快速维护进入/离开视野的实体集合，支持跨区滞后半径防抖动。
- **区域摘要（`regionsummary`）**：大地图缩放或战略视图下，无需下发远处全部个体细节，按区域返回公开地标或聚合计数。
见 [Interest 空间索引](../core/interest-block-aoi.md) 与 [普通地图的区域层](../gameplay/region-summary.md)。

### Lockstep 与后台快照下载
面向 MOBA、格斗或实时小对局的帧同步方案：服务端不跑完整战斗模拟，而是收集各客户端操作输入，按逻辑帧排序广播，并提供缺帧追帧（Catchup）与全量快照恢复。**后台快照下载**允许在线玩家在不暂停当前模拟的前提下后台拉取检查点，与强制恢复通过独立的指标标签区分。见 [Sync、Lockstep 与客户端](../core/sync.md)。

### Epoch / 基线（Baseline）
一轮状态同步或连接会话的代际编号与初始完整快照。发生重连、换线或丢包缺口时，客户端不能把新增量叠加在旧基线上，必须基于新 Epoch 的全量基线重建视图。

---

## 跨进程、分服与分布式协作

### SID（逻辑服号，Server ID）
标识一个逻辑游戏服的编号。静态绑定模式下，每个玩家建角时绑定到一个固定 `SID`（记录于 `account` 服务），由对应 Game 进程独占承载；单实例锁确保同一 `SID` 在集群内不会出现双写。玩家更换逻辑服通过 `rehome` 换服流程完成。见 [静态 Player 迁移](../operations/player-migration.md)。

### Remote Entity / Managed / Mirror
- **Remote Entity**：跨多个游戏进程共享、具有唯一权威写者与版本校验的实体（如全服公会、队伍、跨服活动）。支持独占（由独立服务单点托管，即 `remote=managed`）与共享写者模式。
- **Mirror**：其他进程通过 SyncBus / Outbox 订阅得到的只读快照镜像，供本地 handler 无锁/低延迟读取共享状态，不拥有写权。普通本地 Entity 也可以通过 `remoteview` 发布只读快照。
见 [Remote Entity 与 Mirror](../core/remote-mirror.md) 与 [Remote Entity 生产协议](../core/remote-entity.md)。

### Saga（跨服务长事务）
面向跨越多个独立事务域的多步业务编排器（例如玩家送礼扣道具 → 邮件投递 → 失败退款，或跨服联盟扣费建盟）。每个步骤各自本地提交并持久化到状态机，任一步骤失败时按逆序执行业务定义的补偿动作。凡能在单进程多实体 Nest 事务内完成的逻辑，不需要引入 Saga。见 [Saga 长事务](../core/saga.md)。

---

## 接入、传输与工程化

### Gate 与 Dual 传输
- **Gate**：面向玩家的接入网关。既可嵌入在 Game 进程内，也可拆分为独立进程经 Core NATS 转发到目标 Game，两种模式共享同一套 `TCPServer` 与业务协议。
- **Dual 传输（Wire v4）**：Gate 的双链路混合传输方案，单一逻辑会话同时管理 TCP 与 KCP/UDP 两条物理链路。小包走 UDP 降低弱网抖动，大块数据（≥16KiB）分流 TCP 提升吞吐，并将“实时消息 lane”与“快照恢复 lane”顺序隔离；当 UDP 抖动或中断时，由原 TCP 无感接管续传未确认数据，不触发业务层断线。
见 [Gate 与 Game 接入](../networking/gateway.md) 与 [Gate Dual 传输设计与接入](../networking/gateway-dual-transport.md)。

### Lobby / Relay（无玩法服务器联机）
适用于房主客户端充当权威 Host 的开房间联机模式：`lobby` 负责房间列表、匹配与发令牌，`relay` 负责在房主与成员间高速转发数据包并在房主掉线时自动迁移房主身份。见 [大厅服 lobby](../networking/lobby.md) 与 [转发服 relay](../networking/relay.md)。

### App / Mod / Registry
- **App**：一个 Roost 服务进程的顶层容器，负责读取配置、按依赖拓扑初始化并启停全部模块、以及优雅停机排空。
- **Mod**：将某项底层能力或领域服务（如 Mongo、Nest、Account）装配进 App 的插件单元。
- **Registry**：隶属于单个 `App` 实例的依赖登记表（非进程全局变量），供业务服务在 `Init` 时按接口获取所需能力。
见 [App 与生命周期](../core/app-lifecycle.md) 与 [Wiring 装配](../services/wiring.md)。

### 业务模块（Module）与配方（Recipe）
- **业务模块**：仓库 `modules/` 下预置的 55 套完整业务源码（如 `wallet`、`bag`、`shop`、`mailbox`、`alliance`、`room` 等），通过 `roost module add` 注入业务工程，并自动生成模块间的联动代码；注入后源码归项目所有，可直接修改。
- **配方（Recipe）**：面向典型起步形态的模块与配置预设组合，创建项目时通过 `-recipe` 一键装配。目前内置 3 套配方：`casual`（休闲养成）、`cellworld`（最小两格大世界）、`turn-pvp`（回合房间对战）。
见 [业务模块目录](../../modules/README.md)。

### 业务时钟与系统时钟
Roost 严格分离两种时间源：**业务时钟（`clock` / `fctx.Now()`）** 负责签到日界、体力恢复、活动期次、定时到期等玩法时间，支持测试环境快进；**系统时钟** 负责网络超时、etcd 租约、心跳与停机期限，不受业务时间调速影响。见 [时间与定时器](../core/time-and-timers.md)。
