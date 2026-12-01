# Remote Entity 与 Mirror

一个公会、一个联盟，常常会被多个游戏进程同时用到。**Remote Entity** 让这类共享实体的写入有一个明确的负责人，**Mirror** 让其他进程读到它的快照。

当你要让多个进程读写同一个实体，或者玩家 handler 要读公会、联盟上的数据时，读这一篇。实现细节在[实现篇](../impl/05-remote-mirror.md)，完整契约在 [Remote Entity 契约](../REMOTE_ENTITY.md)，全部模块见[模块总目录](../README.md)。名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。

最短用法：把实体标记成 Remote 托管，嵌入 `*entity.RemoteEntityBase`，再给写它的服务装上 `remote_entity` Mod。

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

## 1. 权威、快照与拥有者

Remote Entity 是有权威写入和版本号的共享实体。三个角色要分清：

- 权威数据在 Mongo 里，写入照常走 Nest 事务和 DataEngine 的持久链路。
- 快照是只读方经 SnapshotClient 或 Mirror 拿到的副本。手里有缓存，并不等于有写权限。
- 拥有者由所有权记录决定。ownerroute 负责定位路由和拥有者，它给出的发现信息只是提示，持久 fence 仍以所有权记录为准。

## 2. 把实体声明成 Remote 托管

要同时改三处：

| 改哪里 | 改成什么 |
| --- | --- |
| 实体标记 | `category=entity.EntityCategoryRemote remote=managed` |
| 嵌入字段 | `*entity.RemoteEntityBase`。生成器发现漏换时会报错，并点名要换的字段 |
| 写它的 Nest 服务 | 装 `remote_entity` Mod（`wiring/remoteentity`） |

没有 Remote 运行时的进程不会把这类写当成本地写。Nest 派发和 DataEngine 删除一律返回 `entity.ErrNoRemoteRuntime`。它包裹 `ErrRemoteWriteCapabilityDisabled`，错误文本里给出加 Mod 的命令。

生成工程里，`roost generate` 和 `roost doctor` 的 `remote-runtime` 检查项会这样处理：

| 情况 | 结果 |
| --- | --- |
| 带 Nest 的服务全都没有 `remote_entity` | 拒绝，并给出 `roost add mod remote_entity -service <service>` |
| 只有部分服务缺 | 只提示。实体由哪个服务写，静态上看不出来 |

### 让实体只归一个服务写

有的实体只归某个服务写，例如联盟服务独占全部 Alliance。这时别的服务的进程用 `wiring/remoteentity.WithForeignKinds(kinds...)` 声明这些 kind。

声明后，写准入和 `ClaimRemoteOwnership` 等所有权操作会在读写任何所有权记录之前返回 `entity.ErrRemoteKindNotOwned`，新实体不会被别的服务认领走。读快照不受影响。没有声明的 kind 行为不变。契约见 Remote Entity 契约的“实体归属守卫”一节。

### 多实例时登记路由与预加载

实体服务有多个实例时，归属服务的 `RemoteEntityMod` 用 `WithRouteKinds(kinds...)` 声明要登记路由的 kind：

1. owner 加载这些 kind 的独占实体后，在 Redis 登记带 TTL 的“实体 ID → sid + 所有权代际”，并批量续期。
2. 实体转移出去、失去所有权、正常停机时，按值删除登记。kill -9 的进程靠 TTL 过期清掉。
3. 调用方的路由 RPC 经 `RouteSource` 查 owner，先查 Redis，再查持久所有权记录。
4. 服务端的前置检查 `RPCRouteCheck` 不让不存在的实体进入写准入。

登记只是路由提示。写准入仍然只看所有权记录和 fence。

要在起服时预加载，用 `WithPreloadKinds` 加上 `NewRemotePreloadMod()`。它只加载所有权记录里 owner 是本 sid 的实体，加载完成前路由 RPC 不接请求。

契约见 Remote Entity 契约的“路由登记”一节，调用方的写法见[服务篇](09-services.md)的“路由 RPC 与改投”一节。

## 3. 写入生命周期

一次写入按这个顺序走：

1. 准备参与的实体和写许可。
2. 业务池里的 handler 修改 DAO。
3. 事务的局部变更形成 Remote 批次。
4. 持久确认。
5. finalizer 收尾和释放。

参与者要判断的是本事务的变化，不能用对象全局的 dirty 状态推断。取消等待不会撤销已经准入的持久写。结果未知时，fence 和恢复责任保留。

### 独占实体的写准入

所有权记录只有一个 owner sid 的实体是独占实体，它不取写许可。App 的单实例和 fail-stop 保证同一时刻只有一个 owner。

owner 只在三个时刻之后读一次权威版本来对齐：加载、取得归属、从共享退回独占。稳定持有期间，读写请求都不向 Mongo 确认归属。handler 没改持久字段的请求不产生任何 Mongo 命令。

如果前提被打破，后到的写会在投影时因为版本或代际不符被拒。只有共享模式的实体，每次写都要取分布式锁和写许可。契约见 Remote Entity 契约的“独占写准入”一节。

### 生来共享的 kind

有些实体多个进程都要写，没有天然的 owner，例如 facebook 里每个玩家的收件箱。在标记上写 `ownership=shared`：

- 第一次写它时，认领时插入的就是一条共享记录，业务不用先认领再切共享。
- 两个进程同时第一次写，都会成功。
- 认领后进程崩溃，也不会卡住别人。
- 这类实体不能退出共享。

契约见 Remote Entity 契约的“共享 kind（ownership=shared）”一节。

### 持久拒绝

持久拒绝（Rejected）只会出现在 memory 档（Durability 0），有两个来源：

- 直写权威时被明确拒绝。
- 结果未知后，finalizer 用同一个事务 `_id` 写下持久拒绝。

被拒绝后，实例会回滚、隔离、释放写许可，并且只从内存卸载。下一次访问从权威重新加载。提交后工作拿到的结果是 false。

async、strict、pipelined 三档有 WAL。投影器写权威时发生冲突会 fatal（fail-stop），不会产生拒绝。所以这三档的失败只可能是“结果未知”，调用方不能把它当成 Remote 没写入。契约见 Remote Entity 契约的“持久拒绝（Rejected）的来源与收尾”一节。

### 多个进程写同一实体

共享模式下，或者所有权转走又转回时，会有多个进程写同一个实体。每个进程内存里的实例只随本进程的写推进。

写准入取得写许可（共享）或在对齐时读到权威版本（独占）后，如果发现本地实例落后于权威，或者停在 `Fenced`，会这样处理：

1. 先把它只从内存卸载。
2. 再从权威重新加载。
3. 在最新版本上执行 handler。

卸载还没完成时，返回可重试的 `entity.ErrRemoteEntityReloading`。outbox 代发别的进程的提交时，不推进本进程的实例。

这要求 loader 支持卸载，正式的 `ManagerAccess` 支持。细节和边界见 Remote Entity 契约的“多写者：本地副本与权威”一节。

### 删档

`Destroy(deletePersisted=true)` 会物理删除 Remote 数据文档，并在 Remote 元数据里留下墓碑 `_remote_entity_meta._deleted`。

之后这个 ID 不能再经 GetOrCreate 重建。DataEngine 冷加载时看到元数据墓碑，返回删过档 `entity.ErrAuthorityEntityDeleted`。直接 `Create` 不读存储，所以必须用 id-gen 分配新 ID。见 [DataEngine 篇](03-dataengine.md)的“冷加载与 schema”一节。

### 拥有者切换

Mongo 上的持久条件和 incarnation 用来区分拥有者。旧进程、旧回调或重试，在新拥有者下都不会再生效。

批次成功、数据投影、快照发布是三个不同的状态。不能因为一次发送成功，就提前释放写额度或宣告提交。

## 4. 快照发布

快照只有一个 outbox 发布协调者。投影和 finalizer 负责持久结论和收尾，不再各自去发布同一份快照。

协调者按事务涉及的全部 Entity 建立依赖。独立的事务有界并行发布，同一实体的事务仍然保序。失败的页不会永久挡住后续的扫描进度。

发布确认失败时，重试保持同一个身份。进程崩溃后从持久 outbox 恢复。

## 5. 缓存与数据权威

| 层 | 角色 |
| --- | --- |
| Mongo | 数据权威 |
| L1 | 进程内缓存 |
| Redis L2 | 共享快照缓存，也是快照水位的权威 |

L2 的水位不会被本地的旧 L1 反向覆盖。同一版本却值不同，不会被当成等价的重复。

缓存读到的数据有多新，取决于你选的读策略和陈旧上限。推送丢失、L1 或 L2 缺失、重启、撤销兴趣之后，都靠版本、代际和回源权威来恢复。缓存 TTL 只表示寿命，不说明内容已经追上最新提交。

正常读、强一致读、只读副本这三种场景，分开配置。

### 不发布快照的 kind

没有读方的 kind 可以不发布快照：

```go
//roost:entity remote=managed snapshots=none
```

这样的提交只写 DAO 文档。不写 `_remote_entity_snapshots`，不进 L2，不广播。

快照只给 Mirror 读和 RemoteViewRef 解析用。owner 冷加载、接管（同 sid 拉起、所有权过期）、`TransferRemoteOwnership` 迁移和缩容枚举，读的都是 DAO 集合和 `_remote_entity_meta`，不受影响。

指向这种 kind 的 `//roost:mirror` 在生成期就会被拒。运行期读它会得到 `entity.ErrRemoteSnapshotsDisabled`。

game-demo 的联盟守卫 `AllianceMember` 就是这样声明的：game 进程只镜像联盟，玩家所在的公会记在 Player 自己身上。

## 6. 兴趣协议

发布和接收都要求：

- 非零的 Generation。
- 完整的 Key。
- ConsumerSID。

不带 payload 的 Delete 会被拒绝。兴趣撤销水位防止乱序或旧代的消息把订阅复活。

Mirror 只复制声明过的数据视图。隐私由业务投影和 profile 控制。

## 7. 写普通 Entity，读 Remote View

这一节适用于玩家 handler 读公会、联盟加成，展示资料这类可以接受快照语义的业务。

普通的 Player 仍然是唯一的写目标。Remote 引用只是请求参数，不会成为第二个锁目标。读取它不取得 Remote 写许可。

能声明 `remoteview` 的不只是 Remote Entity。普通本地 Entity、普通伴生和 managed 伴生都可以在 DAO 字段上声明：

- 普通 Entity 的视图走本地 DataEngine 的 WAL、投影和 outbox 发布，它不会因此变成 Remote 写实体。
- managed Entity 的视图仍然随 Remote 提交发布。

在 DAO 上写 `entity:"companion"` 或 `entity:"companion,remote=managed"`，还会生成附属实体和它的生命周期。完整的定义、ID 规则和自动装配见 [DAO 声明的伴生、managed 与 Mirror](../DAO-ENTITY-RELATIONS.md)。

### 从 DAO 字段生成 Snapshot

在 Mongo DAO 定义的顶层字段上写 `remoteview`。不用另外定义 Snapshot，也不用额外的视图标记：

```go
// db/def/alliance.go
//roost:dao coll=alliances db=game dbscope=global
type AllianceDao struct {
    Name          string `remoteview:"public,member" store:"name"`
    Level         int32  `remoteview:"public,member" store:"level"`
    ResearchBonus int64  `remoteview:"member" store:"research_bonus"`
    Treasury      int64  `store:"treasury"`
}
```

`roost generate` 在 DAO 的输出包（通常是 `db`）里生成 `gen_remote_views.go`，不另建视图包。上面的例子会生成：

| 生成内容 | 说明 |
| --- | --- |
| `db.AlliancePublicSnapshot` | 字段 Name、Level |
| `db.AllianceMemberSnapshot` | 字段 Name、Level、ResearchBonus |
| 两种 Snapshot 的 `RemoteScope()`、`RemoteSchema(kind)` | 视图的 scope 和 schema |
| `DecodeAlliancePublicSnapshot`、`DecodeAllianceMemberSnapshot` | 解码函数 |
| DAO 的 `PublicSnapshot()`、`MemberSnapshot()` | 只在拥有者的 Entity 锁内调用。会复制容器和嵌套数据，不带 DirtyHook、setter 或权威 DAO 的引用 |
| DAO 实现 `RemoteDAOViewProvider` | 按本次事务的字段 mask 冻结投影。注册、提交和删除代码会自动接入 |

生成的类型名会去掉 DAO 类型名末尾的 `Dao` 或 `DAO`。没标记的 Treasury 不会进入任何投影。

`RegisterEntity()` 会登记解码器。只读进程如果不注册权威 Entity，在启动时对每个 kind 调用一次：

```go
entity.RegisterRemoteDAOViews(db.NewAllianceDao(), allianceKind)
```

这一步只登记解码器，不注册写能力。

### 哪些字段能声明视图

一个 DAO 可以声明多个视图。不支持跨 DAO 聚合，也不支持计算字段。视图名用小写 snake_case。

只有持久字段能声明 `remoteview`。下面这些字段不行：

- `nocoll` 字段
- Redis DAO 的字段
- `nopersist` 字段
- `dao:"-"` 字段
- 未导出字段、匿名字段、同一行声明多个名字的字段

选中一个嵌套字段时，会整体包含其中的持久字段。嵌套结构内部不能再标 `remoteview`。不想暴露整个嵌套结构，就把它拆成几个顶层字段。

支持的类型沿用 DAO 本身支持的形状：

- 基本类型、切片、以整数或字符串为键的 map。
- 已声明的嵌套结构体、指向它的指针，以及这些类型的容器。

map 里的切片、嵌套指针和 nil 都会递归复制。未知的外部类型、递归嵌套、非法的视图名、生成类型名冲突都会明确报错，不会悄悄漏掉字段。

Snapshot 在 Go 里是普通值类型。请当作只读来用，修改它不会写回权威数据。

### 视图怎么发布

字段投影和现有的默认 DAO 快照用不同的 scope：

- scope 按 `remoteview:<collection>:<view>` 派生。
- schema 绑定 kind 和递归的字段形状。
- 载荷是完整的 BSON（Remote codec 1），不改变客户端 EntitySync 的 PB。

只有相关字段命中本事务的 mask，才生成这个视图。无关字段变化不会发布它。载荷按实体类型走不同的路径：

- managed Entity：载荷冻结进同一个 Remote commit，由已有的持久确认和 outbox 发布。
- 普通本地 Entity：载荷作为框架内部的 effect，随 DAO mutation 进入同一份 WAL。Mongo 投影事务里先保存权威视图和 outbox，再发布。

两种路径都不在 setter 里发送，事务失败回滚时也不会发布。删除实体时，会让全部当前投影的键失效。

Mirror 沿用被观察 Entity 的完整 ID，它不是另分配 ID 的一种 Entity。伴生和主体的 UniqueID 相同、Kind 不同，所以读伴生的视图必须用 `entity.CompanionID` 算出的伴生完整 ID。持久墓碑会挡住迟到的 outbox 更新，已删除的视图不会被复活。

### 填 RemoteViewRef.Version

`RemoteViewRef.Version` 填这个视图已知的最低版本。第一次读可以填 0。本地视图的版本来自所属 DAO 的持久版本，重启后不归零。

不要随手填实体最新的全局版本，因为无关字段的提交不会推进这个视图的水位。

### 声明请求类型

把请求类型放在 `game/requests` 这类业务共用的包里，不要放在会调用 Sender 的 handler 包里。

`roost generate` 扫描 `game` 时，即使请求文件没有 handler 标记，也会在类型所在的包里生成 `<source>_remote_nest_gen.go`，提供 `RemoteAccess()`、`Alliance()` 和 `MustAlliance()`。多个 handler 共用同一个请求时只生成一份方法。Sender 和 SyncSender 直接引用同一个 DTO，不复制数据结构，也不反向导入 handler。

```go
// game/requests/alliance.go
package requests

import (
    "github.com/tjbdwanghaibo/roost-core/framework/entity"
    "example.com/mygame/db"
)

// Go 不会把 tag 中的类型当成 import 使用；保留这行类型引用。
var _ db.AllianceMemberSnapshot

type AllianceRequest struct {
    AllianceViewRef entity.RemoteViewRef `remote:"db.AllianceMemberSnapshot,required"`
}
```

`db.AllianceMemberSnapshot` 和它的解码器由上面的 DAO 定义生成，Remote Entity 注册时会自动登记。

写请求类型时注意：

- 请求源文件要导入 tag 里引用的类型所在的包。
- 默认的访问器名由字段名去掉 `ViewRef` 或 `Ref` 得到。也可以用 `accessor=` 显式指定。
- 租户、策略、一致性、最低版本和 TTL 的声明沿用 Remote tag。表达式里引用请求字段时，接收者统一写 `req`。
- 请求可以是值，也可以是非 nil 指针。投递后不要再改请求的内容。
- 手写的 DTO 要自己接入解码或 resolver。只声明一个同名 struct，默认 DAO 解码的结果不会自动转换过去。

### 编写 handler 并投递

```go
// game/handler/alliance.go；player、requests 为业务工程包。
//roost:nest rollback=undo
func handlerApplyAllianceBonus(p player.IPlayerEntity, req requests.AllianceRequest) error {
    // 只访问已准备好的 DTO；此处不做缓存回源、RPC 或数据库读取。
    alliance := req.MustAlliance()
    // 先核对 p 的当前联盟关系，再按业务规则修改 Player DAO。
    return p.ApplyAllianceBonus(alliance)
}
```

这段 handler 只示意接入的形状。`IPlayerEntity` 和 `ApplyAllianceBonus` 由业务自己定义。

入口构造可信的 `RemoteViewRef`，然后用生成的异步 `Send_ApplyAllianceBonus` 或同步 `Sync_ApplyAllianceBonus` 投递。业务 handler 里不能同步调用 SyncSender，会得到 `ErrSyncInHandler`。要另发命令，用异步 Sender。

客户端传来的联盟 ID、Tenant、Policy 不能直接当作授权。

### 调度与失败处理

1. Nest 识别出参数实现了 `RemoteAccessProvider`，就在 I/O 池里读取并校验快照。默认经 Remote Manager 读。也可以用 `NestOptionWithRemoteSnapshotResolver` 接入别的只读快照来源。快照读取和对应类型的解码能力要提前装配好。
2. 只读进程装了 `wiring/remoteentity.NewRemoteMirrorMod`、没装 `remote_entity` 写能力时，wiring 的 Nest Mod 会自动接上：没有写 Manager、但注册表里有 `mods.ModRemoteMirror`，就用 `nest.MirrorSnapshotResolver(MirrorSource)` 作快照来源。读取规则和经 Manager 时一样：`MinVersion` 就是 After 的状态版本；Monotonic 在缓存不满足时回源一次；Cached 冷读在 L2 没有值时是未命中；Linearizable 只在只读 loader 声明了线性化读时可用。业务另给的 resolver 选项仍然优先。
3. I/O 完成后回到业务池，取得普通 Entity 的 Guard，执行 handler。访问器读的是当前请求的上下文，不再做 I/O。它只在当前 handler 的生命周期内有效，不要存进异步任务。
4. `required` 的读取失败、身份不匹配或版本太旧，请求直接失败，handler 不执行。可选的读取失败时，访问器返回 `false`，由业务明确降级。无效引用和重复别名是声明错误，可选模式不会替你忽略它们。同一请求里多个参数的别名不能重复。
5. View 不会自动写回 Remote，玩家和公会也不会构成原子事务。读取策略只约束预取那一刻，请求排队到执行时公会可能已经变了。玩家中途退会或换会，要在锁内核对引用。扣联盟资源、审批成员、撤权这类权威判断，走 Remote 写入或拥有者命令。跨权威的事务按 [Saga](06-saga.md) 的契约处理。
6. 框架不会在锁住 Player 之后，自动从 `Player.AllianceID` 推导引用再去回源。引用要由可信的入口或前置的业务阶段提供。不要为了自动推导，在持锁的 handler 里读 Mirror。

### 运行测试

```sh
# 请求生成：异步/同步 Sender、跨 handler 共用 DTO、指针参数、必需失败与可选降级
GOWORK=off go test ./codegen/internal/nest -run TestRemoteRequestGeneratedConsumer -count=1

# 字段投影：多视图字段白名单、容器与嵌套隔离、冻结后修改、事务回滚、按字段更新、删除失效、Nest I/O 预取
GOWORK=off go test ./codegen/internal/dao -run TestRemoteView -count=1

# 只读进程经 Mirror 预取 RemoteViewRef
GOWORK=off go test ./wiring/nest -run TestReadOnlyProcessPrefetchesRemoteViewThroughMirror -count=1
```

前两条会生成一个临时的消费工程，跑正式的生成链路。第一条还检查了阻塞一个 I/O worker 时，单个业务 worker 仍能处理无关的本地 ID。

## 8. 运维观察

下面几项要分别看，不要混在一起判断：

- 持久记录
- outbox pending
- 发布错误
- 写额度
- 旧回调被拒
- 缓存命中与回源

## 限制

- 只读进程拿到的是快照。要写，必须经 Remote 写入或拥有者命令。
- Cached 读不能当作 Linearizable 用。缓存读到的数据有多新，取决于所选策略和陈旧上限。
- broker 接受了消息，不说明所有只读节点都已应用。消费者要按版本和身份去重，必要时回源。
- 兴趣协议的发布端和接收端要一起升级，不支持旧发布端回退。
- `roost` 工具要和 core 保持同一版本。旧版工具生成的请求代码，升级后要重新生成。
- 视图字段形状一改，当前解码器就不接受旧 schema 的载荷。框架不迁移旧投影，发布时要按不兼容升级的规则处理权威快照、缓存和重建。只清 L1 不会让 Mongo 里的旧投影变成新 schema。
- 删掉视图声明会清理生成文件，但不会删除存储里的历史快照。视图名不带任何自动权限，也不会撤销历史上已发出的数据。
- 删档后的 ID 不能再用，GetOrCreate 也不会重建它。DataEngine 冷加载这个 ID 时返回 `entity.ErrAuthorityEntityDeleted`，新实体要用 id-gen 分配新 ID。
- 上面的生成测试用替身代替事务提交器和快照来源，没有覆盖真实的 Mongo、Redis、NATS 和跨机场景。
- 已有的性能数据只有一组：稳定版在单机真实资源上，两实体 × 两 DAO、1000 会话 / 10000 实体，连续一小时 80 TPS。它不是普通 Nest 消息的吞吐上限，也没测过物理跨机的容量。
