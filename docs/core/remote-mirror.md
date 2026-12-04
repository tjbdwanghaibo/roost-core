# Remote Entity 与 Mirror

公会、联盟、公共收件箱这类共享实体往往会被多个游戏进程同时读写。如果让各个进程直接改库，并发覆盖和脏读无法控制；如果把所有读请求都转发给单一进程，热门公会又会把该进程压垮。

Roost 用两层机制把**权威写**和**高频读**拆开：

- **Managed Remote Entity**：为共享实体建立明确的所有权（独占 Owner 租约或显式共享模式）、版本与代际栅栏（Fence），让写入严格串行且可防脑裂，落库仍然复用 Nest 事务与 DataEngine 持久化链路。
- **只读 Mirror（L1 + Redis L2）**：让其他进程在不获取写锁、不打扰 Owner 的前提下，通过不可变快照副本读取所需字段视图，靠版本水位与按需回源保证一致性语义。

```mermaid
flowchart TB
    subgraph 写入路径 Owner / Shared Writer
        WReq[写请求 / 路由 RPC] --> Route[路由定位 Owner<br/>Redis 提示 → Mongo 元数据]
        Route --> Gate[写门 + 所有权校验<br/>独占稳定持有零 Mongo 读<br/>共享模式取分布式锁 + GrantWrite]
        Gate --> Nest[Nest Handler 修改 DAO<br/>冻结 Remote 批次 + 视图快照]
        Nest --> WAL[本机 WAL → Projector 事务<br/>CAS _ver/_owner_epoch/_owner_route]
        WAL --> Mongo[(MongoDB 权威文档<br/>+ _remote_entity_meta + Outbox)]
    end

    subgraph 发布与镜像只读路径 Mirror
        Mongo --> Outbox[Outbox 协调者<br/>单实体系保序发布]
        Outbox --> L2[(Redis L2 共享缓存<br/>快照水位权威)]
        Outbox --> Bus[SyncBus 广播通知]
        Bus --> L1[只读进程 L1 内存缓存]
        RReq[玩家 Handler 携带 RemoteViewRef] --> IO[Nest I/O 池预取<br/>L1 → L2 → Mongo 回源]
        L1 --> IO
        L2 --> IO
        Mongo -. 回源 .-> IO
        IO --> BPool[业务池持 Player 锁执行<br/>零 I/O 访问不可变快照]
    end
```

完整底层协议（一致性向量、Outbox 代发与时钟偏差、空认领、路由续期）见 [Remote Entity 生产协议](remote-entity.md)；DAO 伴生实体定义见 [DAO 实体关系](dao-entity-relations.md)；底层实现见[实现篇](../internals/05-remote-mirror.md)。

## 1. 最短用法：声明 Managed Remote Entity

把一个共享实体改为 Remote 托管需要同步完成三处声明：

1. 在实体注解中加上 `category=entity.EntityCategoryRemote remote=managed`；
2. 嵌入字段改为 `*entity.RemoteEntityBase`（漏改时 `roost generate` 直接报错点名）；
3. 在负责写入它的服务中装配 `remote_entity` Mod。

```go
//roost:entity id=<id> entityKind=EntityKindAlliance category=entity.EntityCategoryRemote remote=managed
type Alliance struct {
    *entity.RemoteEntityBase
    entity.ComponentManager
    entity.DaoManager
}
```

```sh
roost add mod remote_entity -service <service>
```

未装配 Remote 运行时的进程不会把此类实体降级为本地写，Nest 派发和删档一律返回 `entity.ErrNoRemoteRuntime`（包裹 `ErrRemoteWriteCapabilityDisabled`）。在生成工程中，若所有带 Nest 的服务均未装 `remote_entity`，`roost generate` 与 `roost doctor`（`remote-runtime` 项）会直接拒绝；仅部分服务未装时给出提示。

### 常用托管选项

| 需求 | 做法 | 说明 |
| --- | --- | --- |
| **只归单一服务写** | 其余服务通过 `wiring/remoteentity.WithForeignKinds(kinds...)` 声明 | 在读写任何所有权记录前拦截误写，返回 `entity.ErrRemoteKindNotOwned`（不影向快照读）。 |
| **多实例路由与预加载** | 归属服务传 `WithRouteKinds(kinds...)`；起服预加载加 `WithPreloadKinds` + `NewRemotePreloadMod()` | Owner 在 Redis 登记带 TTL 的 `实体ID → sid + 代际` 路由提示（正常停机/转移按值删除，崩溃靠 TTL 过期）；`RPCRouteCheck` 拦截不存在的实体进入写准入。 |
| **天生多进程共写（无固定 Owner）** | 注解加 `ownership=shared` | 首次写入即插入共享所有权记录，并发首写双方都成功，不可退回独占（如全服玩家收件箱）。 |
| **无需对外镜像读取** | 注解加 `snapshots=none` | 提交只写 DAO 文档，不写 `_remote_entity_snapshots`、不写 L2、不广播；`//roost:mirror` 指向它会在生成期报错，运行期读返回 `entity.ErrRemoteSnapshotsDisabled`。 |

路由调用方写法与改投机制见[领域服务](../services/domain-services.md)。

## 2. 写入生命周期与所有权模式

一笔 Remote 写入按固定步骤推进：**准备目标实体与所有权校验 → 业务池 handler 修改 DAO → 冻结本事务变更生成 Remote 批次 → 持久确认（WAL/Mongo 事务）→ finalizer 收尾并释放写门**。判断本事务是否产生修改严格看本事务的局部变更，绝不依赖对象全局脏位；取消等待不会撤销已准入的持久写。

### 独占模式 vs 共享模式

- **独占模式（默认）**：所有权记录只有单个 `owner sid`。依赖 App 单实例锁与 fail-stop，Owner 在稳定持有期间的每次读写**都不再向 MongoDB 确认归属或申请写许可**（handler 未改持久字段则零 Mongo 命令），仅在冷加载、取得归属、从共享退回独占三个时刻对齐一次权威版本。若单实例前提被破坏，后到的写会在投影 CAS 上被版本/代际拦截。
- **共享模式（`ownership=shared` 或运行期切入共享）**：每次写都必须获取分布式锁与写许可（`GrantWrite`），无稳定持有快路径，适合确实没有固定 Owner 的多写热点之外的共享实体。

### 多写者重载、持久拒绝与删档

- **多进程交替写同一实体**：共享模式取到写许可或独占模式版本对齐时，若发现本进程内存副本落后于权威或处于 `Fenced`，框架会先仅从内存卸载旧副本，再从权威重载最新版本后执行 handler（重载窗口返回可重试的 `entity.ErrRemoteEntityReloading`）。Outbox 代发别的进程的提交时不会推进本进程的本地副本。
- **持久拒绝（Rejected）**：仅在 `Durability 0`（`memory`）档出现（直写权威被拒或结果未知由 finalizer 写入持久拒绝），此时本地实例回滚、隔离并仅从内存卸载。`async` / `strict` / `pipelined` 三档走 WAL，投影冲突直接 fatal（fail-stop），失败只代表“结果未知”，不可当成未写入。
- **删档**：`Destroy(deletePersisted=true)` 物理删除数据文档并在 `_remote_entity_meta` 留下 `_deleted` 墓碑。之后冷加载返回 `entity.ErrAuthorityEntityDeleted`，`GetOrCreate` 不会重建；新建实体须由 id-gen 分配新 ID。

## 3. 快照发布与三级数据视图

快照由每个进程唯一的 Outbox 协调者按事务涉及的全部实体建立依赖后有界并行发布（同实体保序，失败页不堵后续扫描），投影器与 finalizer 不重复发布。

| 存储层级 | 角色与规则 |
| --- | --- |
| **MongoDB** | 唯一数据权威（含文档、元数据与权威快照） |
| **Redis L2** | 跨进程共享快照缓存，同时是快照水位的权威（不会被本地旧 L1 倒灌覆盖） |
| **进程内 L1** | 进程内读加速缓存 |

读取提供三种一致性策略，业务按场景分别选择：**Cached**（读当前缓存，不能当作强一致用）、**Monotonic**（不低于调用方 `MinVersion`，缓存不足时合并回源一次）、**Linearizable**（直读权威存储）。推送丢失、缓存失效或重启后均依赖版本号、代际与回源自动收敛；缓存 TTL 仅代表寿命，不代表内容追平最新提交。

兴趣协议的发布端与接收端要求非零 `Generation`、完整 Key 与 `ConsumerSID`，拒绝无 payload 的 Delete，并用撤销水位防止乱序旧消息复活订阅；发布端与接收端须同步升级。

## 4. 写本地 Entity，读 Remote View（推荐业务形态）

玩家 handler 需要读取公会等级、联盟研究加成或展示资料时，Player 仍是唯一写目标，联盟快照只是只读请求参数——**不锁两个实体，也不申请 Remote 写许可**。

不仅 Remote 托管实体，普通本地实体与伴生实体同样可以在 Mongo DAO 顶层持久字段上声明 `remoteview`（普通本地实体的视图随本机 WAL 与投影事务发布，不会变成 Remote 写实体）：

```go
// db/def/alliance.go
//roost:dao coll=alliances db=game dbscope=global
type AllianceDao struct {
    Name          string `remoteview:"public,member" store:"name"`
    Level         int32  `remoteview:"public,member" store:"level"`
    ResearchBonus int64  `remoteview:"member" store:"research_bonus"`
    Treasury      int64  `store:"treasury"` // 不暴露给任何视图
}
```

### 字段投影规则与生成物

运行 `roost generate` 在 DAO 输出包（如 `db`）生成 `gen_remote_views.go`，产出值类型快照（如 `db.AlliancePublicSnapshot`、`db.AllianceMemberSnapshot`，去掉末尾 `Dao`/`DAO`）、`RemoteScope()`/`RemoteSchema(kind)`、解码函数、锁内深拷贝方法及 `RemoteDAOViewProvider` 接口。

- 仅支持 Mongo 持久顶层字段（排除 `nocoll`、Redis DAO、`nopersist`、`dao:"-"`、未导出/匿名字段），视图名用小写 `snake_case`，不支持跨 DAO 聚合或计算字段；选中嵌套结构体会整体包含其持久字段（不可在嵌套结构内部再标 `remoteview`）。
- 只有本事务修改命中某视图包含的字段时才生成并发布该视图（BSON 载荷，scope 为 `remoteview:<collection>:<view>`，不影响客户端 PB）；删档会使全部视图键失效，且持久墓碑拦截迟到更新。
- 视图字段形状变更会导致旧 schema 快照被新解码器拒绝（框架不做自动迁移，需按不兼容升级重建快照与缓存；仅清 L1 无法转换 Mongo 中的旧快照）。删除视图声明不会自动清理库里历史快照；视图名本身不自带权限控制。
- 不注册权威 Entity 的只读进程，启动时对每个 kind 调用一次 `entity.RegisterRemoteDAOViews(db.NewAllianceDao(), allianceKind)` 注册解码器即可。
- 读伴生实体视图必须使用 `entity.CompanionID` 计算的伴生完整 ID；填写 `RemoteViewRef.Version` 应填该视图已知最低版本（首次填 0），勿随手填实体全局最新版本（无关字段提交不推进该视图版本）。

### 在共享请求包声明 `RemoteViewRef` 并在 Handler 使用

把请求结构体放在公共请求包（如 `game/requests`），`roost generate` 会生成 `<source>_remote_nest_gen.go` 提供 `RemoteAccess()` 与访问器（默认字段名去 `ViewRef`/`Ref`，也可用 `accessor=` 自定义）：

```go
// game/requests/alliance.go
package requests

import (
    "example.com/mygame/db"
    "github.com/tjbdwanghaibo/roost-core/framework/entity"
)

var _ db.AllianceMemberSnapshot // 保持 import 有效

type AllianceRequest struct {
    AllianceViewRef entity.RemoteViewRef `remote:"db.AllianceMemberSnapshot,required"`
}
```

```go
// game/handler/alliance.go
//roost:nest rollback=undo
func handlerApplyAllianceBonus(p player.IPlayerEntity, req requests.AllianceRequest) error {
    alliance := req.MustAlliance() // 读取预取好的不可变 DTO，此处零 I/O
    // 必须先在 Player 锁内核对当前联盟归属关系，再修改 Player DAO
    return p.ApplyAllianceBonus(alliance)
}
```

### I/O 池预取与一致性边界

1. **自动接线**：Nest 识别 `RemoteAccessProvider` 后，在 I/O 池完成快照读取与解码再切回业务池持 Player 锁执行 handler。未装 `remote_entity` 写能力但装了 `wiring/remoteentity.NewRemoteMirrorMod` 的只读进程，Nest Mod 会自动改用 `nest.MirrorSnapshotResolver` 读取快照（业务显式提供的 resolver 仍优先）。
2. **必需 vs 可选**：`required` 读取失败、身份不匹配或版本不足时直接拒绝请求，不执行 handler；可选模式失败时访问器返回 `false` 供业务降级（无效引用与重复别名始终报错）。
3. **非原子事务**：预取策略只约束 I/O 预取瞬间，排队进业务池期间公会可能已变化，因此**必须在 Player 锁内二次核对归属关系**；也不要试图在持锁 handler 里反查 Mirror。若要扣减联盟资源、审批成员或做跨权威强一致性编排，请直接发 Remote 写命令或使用 [Saga 长事务](saga.md)。
4. **入口授权**：客户端上报的联盟 ID、Tenant、Policy 不可信，必须由可信入口构造 `RemoteViewRef`；业务 handler 内禁止调同步 `SyncSender`（返回 `ErrSyncInHandler`），如需另派消息请用异步 Sender。

## 5. 运维观测与测试

运维排查应分别观测六个独立维度，勿混为一谈：持久记录状态、Outbox 积压、发布错误、写并发额度、过期回调拒绝数、缓存命中与回源比（详见[可观测性](../operations/observability.md)）。

运行代码生成与 Mirror 预取回归测试（使用内存替身，不依赖外部存储；真实资源参考基线为单机两实体 × 两 DAO、1000 会话 / 10000 实体持续 1 小时 80 TPS，跨机生产容量需自行压测）：

```sh
GOWORK=off go test ./codegen/internal/nest -run TestRemoteRequestGeneratedConsumer -count=1
GOWORK=off go test ./codegen/internal/dao -run TestRemoteView -count=1
GOWORK=off go test ./wiring/nest -run TestReadOnlyProcessPrefetchesRemoteViewThroughMirror -count=1
```
