# Nest 调度与实体

同一个玩家可能同时发来购买、聊天、领取奖励等请求。Nest 负责安排这些请求的执行顺序，并保护需要一起修改的数据。

你主要写 handler 和 DAO 操作。不要在这些业务函数里另建线程、锁或保存流程。写 handler、声明实体或判断回复错误能否重试时读这篇。

名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/02-nest-entity.md)，全部模块见[模块总目录](../README.md)。

## 1. 执行模型

Nest 接收带目标实体声明的消息，依次负责队列准入、同 ID 保序、实体准备、Guard、执行 handler 和事务收尾。

它有三个池：

| 池 | 做什么 |
| --- | --- |
| 短业务池 | 持本地实体锁，执行业务，冻结同步，回滚 |
| 长业务池 | 同短业务池，给耗时长的业务用 |
| I/O 池 | 冷加载、Remote 准备、Await 查询 |

Entity Kind 初始化时注册自己的 BusinessPool。一条消息只要有一个目标属于长业务，整条消息就进长池。三个池共享 ID tail，等待前驱的任务不占业务 worker。详细配置和代码例子见[三池与 Await](../NEST-AWAIT.md)。

在长、短业务 worker 里：

- 不要同步等待网络、磁盘、数据库或另一个 Nest Request。
- 不要自开 goroutine 并发访问 Entity、Component 或 DAO。
- LoadedEntitiesOnly 只能取已加载的实体。遇到冷目标要走调度器的冷加载流程，不能在 getter 里悄悄做 I/O。

短业务池的默认等待容量是 65536，整个池共享。用配置 `nest.short.queue_capacity` 或显式构造参数覆盖，写 0 表示取默认值。调度器按声明的 ID 维护前驱关系，worker 只领取前驱已完成的任务，没有固定的 ID→worker 队列。调大容量本身不提高吞吐，调整时要同时观察最老等待时间和拒绝数。延时任务另有自己的缺省预算 10000。

## 2. 锁与实体

### 主实体与伴生实体

一个主实体和按同一唯一号派生的伴生实体，可以由框架提供本地双向可写访问，业务不用操作组锁。身份推导、类型化 getter、提交边界上的合分和 multi 示例见 [Entity 伴生](../ENTITY-COMPANIONS.md)。

没有主从关系的本地实体用[对等实体组](../ENTITY-PEER-GROUPS.md)。Nest handler 可以按成员 ID 互相访问，也可以 Join / Leave。业务始终不直接操作实体的原生锁。

### 声明目标与锁序

声明的目标参与同 ID 保序和冷热判断。handler 里的 Cast 只能访问本段已声明的目标，并且要遵守 category 与 ID 的锁序。

查询之后才知道的新目标，通过 Await 的 WithResumeTargets 重新准入，不能持锁补目标。

GuardScope 独占锁账本，作用域退出时统一释放。共享锁组的加入、退出和迁移由正式的组消息协调。可重入锁不能消除跨实体的锁序要求。

### 加载、卸载与删除

实体加载完成后，修改它仍然要经过 Nest。

卸载或重载会换掉对象实例。依附在旧对象上的协作者（比如 Sync）要重新绑定，并恢复全量基线。

删除一旦被准入，就要负责收尾。取消等待不会撤销已经接受的删除。

### 在 handler 里新建实体

handler 里用 `Create` 新建会持久化的实体时，框架不读存储。所以 ID 必须是新的：由 id-gen 发放，或由 `EntityManager` 的 ID 生成器分配。

不要复用删过档的 ID，也不要用存过但没加载的 ID。否则首个提交在投影时会版本冲突，进程 fail-stop。

ID 可能已有记录的场景（登录、创角）用生成的 lifecycle 提供的 `GetOrCreate`。删过档时它返回 `entity.ErrAuthorityEntityDeleted`（客户端码 `entity_deleted`），不会重建。

新建的持久实体本身就会落库。创建它的持久事务提交时，框架为它的每个持久 DAO 写整文档。本事务没改的 DAO 写零值或初值。新建后一个字段都不改也一样。业务不需要为此手工调 `MarkPersist(dao, AllFields)`。

谁来提交这次新建：

| 在哪里调 `Create` / `GetOrCreate` | 结果 |
| --- | --- |
| handler 内 | 由 handler 的事务捕获。回滚时不落库，并撤销发布 |
| Nest 之外 | DataEngine 补一笔 strict 事务，提交后才返回。它会等 WAL，所以不能在业务 worker 上调 |
| memory 快路径的 handler | 不能新建持久实体，返回 `nest.ErrMemoryTransactionPersistentWrite` |

新建失败时不会留下持久写。builder、组件 Init 或 `OnInitFinish` 已经用新实体的 DAO 登记了修改、随后返回错误时，这些登记会从当前事务撤销。构建成功、但发布时撞上同 ID 返回 `entity.ErrEntityExists` 时也一样。业务可以处理掉 `Create` 的错误继续执行，事务照常提交其余修改。

有一种例外。失败之前 builder 还写了别的实体，或做了 `Emit`、`AddReceipt` 这类不能逐项撤销的持久操作时，`Create` 的错误会同时带上 `nest.ErrFailedCreateLeftEffects`。这时事务在 handler 结束时整条回滚，业务吞掉错误也一样。处理方式见 [§6](#6-判断回复错误是否已提交能否重试) 表中第 15 行。

冷加载时某个 DAO 缺文档（上线后新增的 DAO），框架按初值补上，由下一笔持久提交写出。原因和边界见 [DataEngine](03-dataengine.md) 的“冷加载与 schema”一节。

### 起服预加载

本地实体默认在第一次访问时冷加载。要在起服时就把本服的某类实体全部载入，在实体注解上写 `preload=startup`，可选再写 `preload_order=<N>`。典型场景是每个玩家都在线挂机的放置类游戏，或开服就要能被遍历的房间。

```go
//roost:entity id=12 name=Hero preload=startup preload_order=2
```

#### 执行时机

生成器给持有这个实体的服务装上 `kitdataengine.NewLocalPreloadMod(registry.LocalPreloadKinds("<服务>")...)`。它的 Mod 名是 `dataengine.preload`，依赖 DataEngine 和 Nest。

- 它在 DataEngine 回放完 WAL、Nest 启动之后、`Service.Init` 之前执行。所以 `Service.Init` 和第一条请求看到的都是已载入的实体。
- ManagerMod 以可选依赖排在 Nest、Remote、DataEngine 和两种预加载 Mod 之后。所以 manager 的 Start 执行时预加载已经完成。此时 World 还不存在，它在 `Service.Init` 里建出或载入。
- 它在 Provide 阶段以 `dataengine.preload` 这个名字把自己发布到 Registry。别的部件按它的 `Kinds()` 判断某个 kind 起服时是否经过了预加载和准入检查。例如 rehome 的起服核对据此不再重复列一遍本服库。

#### 枚举范围

只枚举本服的库：

- 枚举的是 kind 主 DAO（`DaoBuilders[0]`）所在的集合，物理库是 `<库>_<sid>`。
- 按 `_id` 升序，每页 1000 条，只取 `_deleted` 不为 true 的文档。
- 载入走和按需加载相同的冷加载路径：`EntityManager` 的共享冷加载，再由 Nest 业务池发布。每批最多 16 个并发。

#### 载入顺序

`preload_order` 小的先载入。值相同的 kind 一起并发载入。上一批全部结束（成功或记为失败）后才开始下一批。不写时为 0。它对应 `EntityBuilderParam.LoadPriority`，取值 0～1000。

#### 预算

配置在 `dataengine.preload.*` 下，Init 时读一次：

| 配置键 | 缺省 | 作用 |
| --- | --- | --- |
| `dataengine.preload.timeout` | `10m` | 整次预加载的期限。到期取消在途的查询和加载，起服失败。Mongo 卡住时不会一直等到进程被停 |
| `dataengine.preload.max_entities` | `1000000` | 全部 kind 合计载入的实体数上限。再多一个就起服失败，报错提示你调大它，或不再预加载那个 kind |

两者超出时都返回 `engine.ErrLocalPreloadBudget`。起服失败后由进程管理拉起重试。

#### 失败处理

- 枚举失败（库不可达，或 kind 不满足下面的条件）会让起服失败。
- 单个实体加载失败只记日志和计数，留给按需加载，不阻止起服。
- 枚举之后被删掉、文档已经不在的实体不算失败。

结果写在 `LocalPreloadMod.Report` 里，每个 kind 有 Listed / Loaded / Deleted / Missing / Failed / Skipped 六个计数。指标是 `dataengine.local_preload_total{kind,result=ok|deleted|missing|error|skipped}`。

#### 准入检查

某个部件要在加载之前否决本服库里的一部分实体时，在 Provide 阶段以 `wiringde.PreloadAdmitCapability(kind)` 发布一个 `wiringde.PreloadAdmitter`：

```go
AdmitPreload(ctx context.Context, kind entity.EntityKind, ids []int64) ([]int64, error)
```

它按页调用，返回其中可以加载的 ID。

- 被否决的实体只计入 Listed 和 Skipped（`result=skipped`），不加载，也不占 `max_entities`。
- 准入检查返回错误时，预加载失败，起服失败。判断不了就不加载。
- 一个 kind 最多一个准入检查。

rehome 模块用它跳过旧档：换服提交之后、删源库之前进程崩溃，会在本服库留下一份旧档，而 account 已经把这名玩家绑到了别的服。这类旧档不会载进内存。

#### 只列 ID 不加载

`wiring/dataengine` Mod 的 `ListLocalEntityIDs(ctx, kind, after, limit)` 按 `_id` 升序列出本服库里这个 kind 的未删除实体，只读主 DAO 的 `_id`。它给那些不预加载某个 kind、又要在起服时核对本服库的部件用，例如 rehome 的起服核对。kind 不满足下面的条件时返回 `ErrLocalEntityKind`。这个调用会等待，只能在 io 池或独立 goroutine 里调。`LocalPreloadMod.Kinds()` 给出这个服务起服预加载的 kind。

#### 预加载条件

生成期会拒绝不满足的写法，运行期 `ValidateLocalPreloadKinds` 再查一次：

- 实体会持久化：不是 `nopersist`，lifetime 不是 ephemeral 或 runtime_rebuild。
- 实体的每个 DAO 都是 `dbscope=sid`。`dbscope=global` 的库各服共用，界定不了“本服的实体”，预加载会把别的服的实体也载进来。
- 不是 `remote=managed`。Remote 托管实体用 `NewRemotePreloadMod` 预加载，它按所有权记录枚举而不是按库枚举，见 [Remote Entity 与 Mirror](05-remote-mirror.md) 的“边界与角色”一节。
- 没写 `service=` 时，工程里同时有 Nest 和 DataEngine 的业务服务必须恰好一个。否则要用 `service=` 指明。

#### 卸载后不会重新预加载

只写 `preload=startup` 的实体在起服时载入，之后和按需加载的实体一样会被卸载：运维 `entity.unload`、换服交出（HandOffEntity）、业务自己的空闲卸载都会卸掉它，之后再按需重新加载。框架不按冷热自动换出，卸载后也不会重新预加载。要一直留在内存里，用下面的 `lifetime=resident`。

### 常驻实体

**常驻实体**（`lifetime=resident`）在起服时载入，之后框架不把它移出内存。

```go
//roost:entity id=12 name=Hero lifetime=resident preload_order=2
```

`lifetime=resident` 等于 `preload=startup` 加上“不卸载”。两个同时写也可以，`preload_order` 照常排批次。上一节的时机、范围、顺序、失败语义和条件全部适用。

#### 适用范围

只用于本地持久实体：

- 和 `remote=managed` 或 `noPersist=true` 同写，生成期拒绝；运行期注册时 `ValidateEntityPolicy` 也拒绝，起服失败。
- 每个 DAO 都必须是 `dbscope=sid`。生成期拒绝 `dbscope=global` 的 DAO，运行期 `ValidateEntityRegistry` 返回 `entity.ErrResidentDaoScope`。

#### 不卸载

把实例移出内存的唯一入口是 `EntityManager.Destroy`，规则在那里统一执行。只从内存卸载（`deleteFromDB=false`）的调用，遇到常驻实例返回 `entity.ErrEntityResident`，实体不受影响。以下几种都是这样：

- 业务的空闲卸载（lifecycle `Destroy(..., false)`）
- `ManagerAccess.Unload`
- 不带 force 的运维 `entity.unload`

拒绝时记 WARN 和 `entity.resident_unload_refused_total{kind}`。

#### 强制刷新

库里的文档被人工修过、要让内存跟上时，用运维命令 `entity.unload {..., force: true}`（对应 `Runtime.RefreshEntity`）：

- 它走同一套屏障、排空、卸载，然后立刻从库重新载入，回答 `reloaded: true`，实体不离开内存。
- 重新载入失败时，实体不在内存里，下一次访问时冷加载。命令返回错误，记 ERROR 和 `dataengine.resident_reload_total{reason=refresh,result=error}`。
- 常驻实体此刻不在内存里时（起服预加载时它恰好失败，或交出被解除时载回失败），`force: true` 直接把它载回来。这是运维恢复常驻的入口。本进程已经交出它时拒绝，返回 `ErrEntityHandedOff`。

框架不提供“让常驻实体真正离开内存”的入口。要它不常驻，改 lifetime。

#### 换服交出

允许换服交出。`HandOffEntity` 把写权连同实体交给目标服，本服卸载它，屏障保持期间被读回的只读实例也一起卸载。到了目标服，它在第一次访问（进入）时载入，之后常驻；目标服重启后由目标服的预加载载入。交出被解除（`Release`：换服中止，或玩家又换回本服）时，框架立刻把它载回本服内存，不等第一次访问，记 `dataengine.resident_reload_total{reason=handoff_release}`。

#### 删档

`Destroy(..., deleteFromDB=true)` 不受常驻约束。删档准入之后，框架把它移出内存。墓碑不会被预加载。

#### 卸载后重载（unload_resync）

常驻实体只会通过强制刷新、换服交出、删档这三处有意离开内存。强制刷新时如果有 Sync 订阅者，订阅者的重载和刷新的重新载入走同一次共享冷加载，拿到同一个新实例。新实例同样是常驻的，再卸载照样被拒绝。

#### 意外离开内存

框架不另做自动重载。除了事务内新建被撤销（从未提交过）的情况，所有移出内存的路径都经过 `EntityManager.Destroy`，没带框架许可的一律拒绝。所以只有带许可的那三处能让它离开，它们各自处理：交出和删档本来就该离开，刷新会立刻载回。框架的许可 `entity.WithResidentRelease` 只给这三处用。

### 给 DAO 选 dbscope

本地实体的 DAO 默认是 `dbscope=sid`。`add dao --entity` 生成的骨架、demo 的 Player / World、模块里的本地实体都是这样。这类实体归一个服，换服（rehome 模块搬档）和合服（sidmerge）按 sid 库搬它。

| dbscope | 什么时候用 |
| --- | --- |
| `sid` | 实体归某一个服。默认值 |
| `global` | 数据由各服共享，不归某一个服：Remote 托管实体（alliance、team 等，按 owner 路由而不是按 sid）、跨服共享的地形数据 |
| `boot` | 同一个 DAO 在不同部署里归属不同。缺省按服分库；起服装配在本进程第一次读写它之前调用生成的 `db.Set<Dao>DbScope(dataengine.DatabaseGlobal)` 改成共用 |

`dbscope=boot` 的范围在运行中不改。已提交的写在 WAL 里记着当时的范围。

`boot` 的例子是 game-demo 的地形块、建筑和玩家编辑账本，它们按地图归属。`terrainmap.Open` 按 `Region.Shared` 选范围：普通场景的图归本服（sid），分区场景里跨服共享的图各服共用（global）。

按服分库的物理库名加上 `_<sid>` 后不能超过 63 字节，超过时起服拒绝。

### 组件 DAO 跟随宿主的 dbscope

一个本地实体的全部 DAO 和主 DAO 用同一个 dbscope，文档要么都在本服库，要么都在共用库。

手写的组件 DAO 要用带范围的构造函数，传入宿主主 DAO 的 `DbScope()`，这样提交的写入键带同一个范围。例如战斗状态 `combatcomponent.CombatDao` 用 `NewCombatDaoIn`，关卡状态 `level.LevelDAO` 用 `NewLevelDAOIn`。

生成工程的 `registry.RegisterAll`（`entity.ValidateEntityRegistry`）在起服时拒绝范围不一致的组合，返回 `entity.ErrMixedDaoScope`。范围不一致的实体不能预加载，换服时也只会搬走一部分。

## 3. 事务与回滚

事务会修改、失败时要恢复的状态放在 DAO 里。生成的 setter 登记事务本地的 PersistChange，回滚由 DAO 的快照或 undo 统一完成。组件不维护自己的 undo 体系。

`rollback=none` 不承诺失败恢复。在事务外调用持久 setter 会被拒绝。只读和临时状态要明确声明 `nopersist` 或 `nocoll`。

### 提交后执行

提交后才做的动作用 `nest.AfterCommit`：

- 返回 true：回调随当前事务提交后执行，回滚则不执行。
- 返回 false：不在事务内，或当前事务已经结束，由调用方立即执行。

惯用写法：

```go
if !nest.AfterCommit(fn) { fn() }
```

事务只属于执行 handler 的那个请求上下文。同步 `Request` 的被调 handler、共享加载等别的 goroutine 看不到调用方的事务。

### memory 事务

memory 且没有 effect 的事务不写 WAL。这种事务里如果带了本地持久修改，会在提交点被拒绝（`nest.ErrMemoryTransactionPersistentWrite`），不会被静默丢掉。

Emit 和实体删除会把所需的持久级别提高。Remote 批次有自己的参与者归属，远端 mutation 不算本地漏写。

## 3A. 实体事件

**实体事件**是同一个实体上、同一笔事务里的同步通知或拦截。一个组件做完一件事（升级、扣款、签到）后，在宿主实体上发布事件。同一实体上别的组件或实体自己的监听当场执行，修改落在同一笔事务里，一起提交，一起回滚。实现在 [entity_event.go](../../../framework/entity/entity_event.go)。

### 发布事件

`entity.IThreadSafeEntity` 带 `Publish(ev any) error`，由 `EntityBase` 实现。拿到宿主（view 接口或实体）就能发布：

```go
if err := c.owner.Publish(event.ProfileLevelUp{From: from, To: to}); err != nil {
	return err // 必须原样外传，见下文“错误处理”
}
```

- 事件类型是生成工程 `game/event/<模块>.go` 里的导出结构体，结构体名就是事件名。字段只放值（内建类型、`db` 类型），不放实体引用或指针。
- `game/event` 是 `game/` 下的第七个固定层，只 import 标准库和 `db`，安装器会检查。
- 当前 goroutine 的 Guard 必须持有这个实体，否则返回 `entity.ErrEventNotGuarded`。
- 实体工厂没有装配分发时返回 `entity.ErrEventDispatchMissing`。生成的工厂会调用 `SetEventDispatch` 完成装配。
- 发布不要求可回滚事务，见下文“在 memory 快路径和 `rollback=none` 里发布”。
- 没有监听的事件直接返回 nil，但仍计入发布次数上限。

### 监听事件

在实体方法或组件方法上标 `//roost:listen [priority=N]`。签名固定为一个 `game/event` 结构体值参数、返回 `error`。监听哪个事件由参数类型决定，方法名约定为 `On<事件名>`。规则和生成期报错见 [tag 手册](../../../codegen/docs/TAGS.zh-CN.md)的“实体事件”一节。

`roost generate` 为每个有监听的实体写一个 `<实体>_event_gen.go`，在 `init` 里按固定顺序调 `entity.RegisterEventListener`：

1. `priority` 大的先。缺省 0，范围 -1000～1000。
2. 同优先级时，实体自己的监听先，然后按组件初始化顺序（组件类型号升序）。
3. 同一接收者按方法名排序。

core 不知道优先级，只按登记先后执行。组件挂在几种实体上，就在每种实体上各登记一次。

### 执行顺序

监听里再 `Publish` 时，新事件的全部监听当场执行完，才回到外层。外层后面的监听看到的是内层整条链执行完之后的状态。也就是立即执行、深度优先。

### 错误处理

监听按登记顺序执行，遇到第一个错误就停。`Publish` 返回 `*entity.EventError`：

| 字段 / 方法 | 内容 |
| --- | --- |
| `Chain` | 出错那一刻的事件链，形如 `A → B → C` |
| `Listener` | 出错的监听 |
| `Unwrap` | 监听自己返回的错误，`errors.Is` 照常可用 |

嵌套发布的错误只包一次。

监听收到内层 `Publish` 的错误，必须原样返回，或用 `%w` 包装后返回。事务只能整笔回滚，没有保存点，吞掉内层错误会留下内层出错前的修改。发布方同样要把错误交还给 Nest。

### 拦截类事件

拦截类事件有 `TeamJoining`、`RoomJoining`、`RehomeApplying`、`MatchmakingStarting`、`ProfileRenaming`。它们的监听只做检查，返回错误表示拒绝，不要改状态。

原因是发布方可能把拒绝转成业务回包，返回响应而不是 error。这时事务不回滚，监听改过的状态就留下了。

### 发布上限

为了挡住循环，有三道上限。超出时返回 `entity.ErrEventLimit`，错误里带完整事件链，整笔回滚。

| 上限 | 缺省值 | 常量 |
| --- | --- | --- |
| 嵌套深度 | 8 | `entity.DefaultEventMaxDepth` |
| 同一事件同时在栈上的次数 | 3 | `entity.DefaultEventMaxSameEvent` |
| 一次最外层发布内的总发布次数 | 256 | `entity.DefaultEventMaxPerRoot` |

同一事件允许在栈上出现 3 次，是为了支持“升级发奖又升级”这类由数据决定、一定会停下的重入。上限只能在 `init` 里用 `entity.SetEventLimits` 调整。

生成器还会把 `Publish(event.X{...})` 画成“事件 → 监听 → 再发布”的图，有环时在 `roost generate` 的输出里打印 `hint: event cycle …`。它只看直接写在监听方法里、以及同一接收者上被直接调用的方法里的发布。最终的保证是运行时上限。

### 在 memory 快路径和 `rollback=none` 里发布

这两种 handler 里可以发布事件。监听返回的错误照常外传给发布方和 Nest，但已经做的修改不会撤销，发布方自己的和前面监听的都一样。这和这类 handler 本身不承诺失败恢复一致，见 [§3](#3-事务与回滚) 和 [§6](#6-判断回复错误是否已提交能否重试) 第 6 行。要“监听失败则整笔撤销”，就把 handler 声明为可回滚。

### panic

事件层不 recover。panic 沿 Nest 现有的路径处理：先回滚事务，再继续抛出。事件栈由 defer 弹出，不会带进下一笔事务。

### 登记表冻结

监听只能在 `init` 期登记。第一次 `Publish` 时登记表冻结，之后再登记或调整上限会直接 panic。冻结点选在首次发布而不是 App 启动，是为了不让 entity 包依赖 app 的生命周期。

### 让登记代码被链接进来

监听登记写在实体包的生成文件里，实体包被链接进二进制就生效。

手写的 `RegisterEventListener`（测试探针、测试宿主），以及发布事件所依赖的其他 `init` 登记，所在的包也必须被链接进二进制。只有 `init`、没有被任何代码引用的包不会执行。

例如 scene 模块的 `game/components/scene` 没有组件，由场景运行期入口 `game/modules/scene/service` 空白引用它，保证区域登记在装了 scene 的服务里都会执行。

测试里的监听同样在测试文件的 `init` 里登记，不能等某个用例已经发布过事件之后再登记。

### 和其他通信方式的分工

| 要做的事 | 用什么 | 语义 |
| --- | --- | --- |
| 同一实体、同一笔事务里让别的组件跟着改，或询问能否继续 | 实体事件 `Publish` | 同步、立即、错误回滚整笔；不异步、不跨实体、不能运行时订阅或退订 |
| 改另一个实体（同进程或别的进程上的同服实体） | Nest 发送：生成的 Sender（`Send_` / `Sync_` / `MultiSync_`），多个实体要原子就写多实体 handler | 对方实体在自己的锁与事务里执行 |
| 跨进程、要可靠投递的后续动作 | `nest.Emit`（effect，outbox 或 best-effort） | 随本事务提交后投递，消费方另起事务 |

## 4. 提交与回复

| 策略 | 正式语义 |
| --- | --- |
| memory | 内存完成，不提供磁盘保证；本地持久写不合法 |
| async | WAL 写入完成，可先回复；不等每次 fsync，不等 Mongo 投影 |
| strict | 等 WAL fsync；仍不等 Mongo 投影 |
| pipelined | Enqueue 接纳后不再回滚/重排；回复、AfterCommit、Sync 等票据持久确认与解锁 |

明确拒绝可以按策略回滚。`ErrCommitIndeterminate` 表示结果未知，会进入 fence，不能自动当作未执行去重试。怎样从回复错误判断“是否可能已提交、能否重试”，见 [§6](#6-判断回复错误是否已提交能否重试)。

生成的 `//roost:nest` 支持 pipelined，但仍要满足运行配置的准入条件。

### 热点实体的异步完成

同一时刻有很多请求打到同一个实体（全服唯一的 World、热点联盟）时，`durability=pipelined` 仍要等上一条持久并回复后，同实体的下一条才开始，大约每次 fsync 处理一条。

这类 handler 可以显式声明异步完成：

```go
//roost:nest durability=pipelined completion=async
```

声明后，同实体的下一条在上一条入队后就开始。回复仍在持久之后，按序返回。在一台机器上测得同一实体从约 120 次/秒提高到约 2900 次/秒。

声明前确认 AfterCommit 钩子能接受以下条件：它在完成池上执行，没有请求上下文，不持实体锁，不能同步等待同一实体的 Nest 请求。

不声明的 handler 行为不变，框架也不把它设成缺省。原因见 [NEST_PIPELINED_COMMIT](../NEST_PIPELINED_COMMIT.md) 的“没做的与备选”一节。

只计数、不看结果的热点写（比如 demo 的 World 登录计数），更简单的做法是只投递（`Send_`），不在请求的关键路径上同步等待。

### 接入服务自建的同步 Manager

服务要自建同步 Manager，但 Manager 要到 `Service.Init` 才能创建时，让服务实现 `wiring/nest.NestSyncObserverProvider`：

```go
NestSyncObserver() entity.SyncCommitObserver
```

Nest Mod 在 Provide 期间取出并绑定这个观察者，服务稍后再把它接到实际的 Manager 上。观察者必须转发 `CaptureSync`、`WakeSync`，以及支持时的 `RetractSyncSubject`。只把 Manager 标成 bound、不接提交链路是不够的。

这个入口和 EntitySyncSetup / self_sync、显式的 `NestOptionWithEntitySync` 互斥。冲突时返回 `ErrEntitySyncObserverConflict`，不会静默覆盖。参考实现是 game-demo 的 `scene_sync_observer.go`。

## 5. 调用方与运行排查

业务使用生成的 Sender / Client 和声明的 handler。RunLocal、隔离事务这类低层入口只给基础设施用。

异步消息在准入时捕获当前的配置快照，排队后固定为这一代。同步链保持当前请求的代际。

排查慢请求时，分别观察短业务队列、长业务队列、I/O 队列、冷加载、handler 时间和持久等待。Remote 确认慢也会让请求变慢，要和普通 handler 的吞吐分开看。

actionflow 的 runner 回调期间产生的修改先进入延后队列，在最外层返回之前处理，避免在迭代中修改容器。runner 由实体自己的心跳 tick 驱动（`actionflow.BeatRunner`），见[时间](10-time.md)的“移动与动作：心跳驱动”一节。

## 6. 判断回复错误：是否已提交、能否重试

`Nest.Request*` 和生成 Sender 返回的错误会保留原因链，一个错误可能同时满足好几个哨兵。所以只看有没有 `ErrAfterCommitFailed` 是不够的。例如嵌套独立事务已经提交时，回复是 `ErrNestedTransactionCommitted` 包着外层原因，而外层原因可能正是 `ErrLockTimeout`。

判断方法：全部用 `errors.Is`，按下表从上到下，取第一个命中的行。不要匹配错误文本。

- 命中前 5 行任一哨兵，就不要重试，即使链上同时有 `ErrLockTimeout`。
- 第 6、7 行表示框架没有重排、修改也没有回滚，同样不要盲目重试。

`nest.` 开头的哨兵定义在 [nest.go](../../../framework/nest/nest.go)，每个哨兵的注释写着和下表相同的结论。`entity.` 开头的哨兵在 [remote_protocol.go](../../../framework/entity/remote_protocol.go)、[remote_manager.go](../../../framework/entity/remote_manager.go) 和 [entity_manager.go](../../../framework/entity/entity_manager.go)。

| # | 回复满足 `errors.Is(err, …)` | 含义 | 是否可能已提交 | 能否重试 |
| --- | --- | --- | --- | --- |
| 1 | `nest.ErrCommitIndeterminate` | 消息自己的事务，或 handler 内的嵌套独立事务，提交结果未知。引擎已 fence | **可能** | 不要重试。等实例从 WAL 恢复后，按业务幂等键核对 |
| 2 | `entity.ErrRemotePersistenceIndeterminate`（或 `entity.ErrRemoteCommitTimeout`） | 本地已持久提交，Remote 结果未知。几种来源：Durability 0 的远端回复丢失或没到达；strict 等待期间投影器报告未知；strict 等 Remote 确认等到截止（这时另带 `ErrRemoteCommitTimeout` 和 `context.DeadlineExceeded`）；等待中的结论被容量淘汰后重新登记，报 `entity.ErrRemoteOverloaded`。判断只看前者。列出后者，是为了照顾只返回它的自定义 Remote 实现 | **可能** | 不要重试。结论由 Remote 后台收尾给出 |
| 3 | `nest.ErrAfterCommitFailed` | 消息自己的事务已提交，收尾失败。收尾包括 release hook、AfterCommit、Close、引用释放 | **已提交** | 不要重试 |
| 4 | `nest.ErrRemotePartRejected` | 带 Remote 批次的消息，本地事务已提交，Remote 部分被明确拒绝。只丢弃被拒绝的 Remote 实体的修改（回滚、隔离、从权威重载），本地部分照常生效，`AfterCommit` 不执行。原因（`entity.ErrRemoteRejected`、`entity.ErrRemoteVersionConflict` 等）仍可 `errors.Is`。框架自带的 remoteentity 只在 memory 下出现本行：async 返回推测回执，不等 Remote 结论；strict 和 pipelined 的失败一律是结果未知（第 2 行） | **部分已提交**（本地部分） | 不要整笔重试。按业务只补做 Remote 部分，或读回状态后再决定 |
| 5 | `nest.ErrNestedTransactionCommitted` | 消息自己的事务没提交，但有独立事务已提交或结果未知。这个独立事务可能在 handler 内，也可能在收尾阶段（Guard post-release、解锁后回调）。消息没有重排 | **部分已提交** | 不要整笔重试 |
| 6 | `nest.ErrNonRollbackNotRequeued` | 不能回滚的 handler（memory / RollbackNone）开始执行后，遇到锁超时或组迁移类错误。没有准入，但失败前的内存修改已生效、不撤销，消息没有重排 | 没有持久提交，修改没回滚 | 框架不重试。确认 handler 幂等（或读回状态）后，由业务自己重试 |
| 7 | `nest.ErrCreatedEntityLockConflict`，且不带 `ErrLockTimeout` | 不能回滚的 handler 里新建实体时锁冲突。消息没有重排，冲突前的修改没回滚 | 同第 6 行 | 同第 6 行 |
| 8 | `nest.ErrCreatedEntityLockConflict` 与 `ErrLockTimeout` 并存 | 可回滚事务里新建实体冲突：已整条回滚，自动重排后仍冲突，到了上限。只在不命中第 1～5 行时成立 | 否 | 可以重试 |
| 9 | `nest.ErrLockTimeout` / `ErrEntityLockGroupChanged` / `ErrEntityGroupTransitionPending` | 没有提交：准入阶段失败，或可回滚事务已回滚。框架已自动重排到上限 | 否 | 可以重试 |
| 10 | `nest.ErrNestedTransactionRollbackConflict` | `RunIsolatedTransaction` 要写的实体已被外层可回滚事务做了快照。嵌套事务在写任何持久记录之前被拒，自身已回滚 | 否（嵌套事务） | 原样重试仍会被拒。把写入并入外层事务 |
| 11 | `nest.ErrNestedTransactionInRemoteMessage` | 在带 Remote 批次的消息里调用了 `RunIsolatedTransaction`，时机在批次挂上之后：I/O 准备、handler 内或收尾阶段。函数体没有执行 | 否（嵌套事务） | 原样重试仍会被拒。把写入并入消息自己的事务 |
| 12 | `nest.ErrCommitRejected` | 提交在写任何持久记录之前被明确拒绝。来源：committer 或 Enqueue 拒绝；Remote 批次定稿拒绝；准备提交记录失败；fence 之后不再交给 committer（同带 `ErrNestFenced`）；memory 事务改了持久字段（同带 `ErrMemoryTransactionPersistentWrite`）。可回滚事务已回滚；不能回滚的 handler 的内存修改不撤销 | 否 | 看原因：带 `ErrNestFenced` 的，等实例恢复后可以重试；其余按业务错误处理。不能回滚的 handler 按第 6 行处理 |
| 13 | `entity.ErrEntityRemoved`（handler 内新建） | 同一个 handler 里，重新创建本 handler 较早撤销的同一个 ID。确定失败，没有重排；可回滚事务已回滚 | 否 | 原样重试还会失败。不要在同一个 handler 里重建刚撤销的 ID |
| 14 | `nest.ErrNestCanceled` / `nest.ErrNestTimeout` | 调用方自己的等待先结束了：ctx 取消或到截止，或同步等待超时。这只说明没等到回复，不说明结果。请求可能没执行，也可能已准入，并在回复之后提交 | **结果未知** | 持久 handler 按“可能已提交”处理，不要因此重试。等有结论后按业务幂等键核对 |
| 15 | 不命中以上任何一行 | 没有提交：准入、停机、I/O 准备失败，handler 返回的业务错误（可回滚事务已回滚）等。不能回滚的 handler 返回业务错误时，失败前的内存修改不撤销，按第 6 行处理 | 否 | 按业务错误处理 |

第 2、4、12、14 行各种形态的实际回复，可以在 [reply_sentinel_table_test.go](../../../framework/remoteentity/reply_sentinel_table_test.go) 里看到。这些测试用的是真实 Nest 和正式的 Remote Manager。

### 区分 Remote 明确拒绝和结果未知

本地事务提交后，Remote `Commit` 返回的错误分两种：

- 带 `entity.ErrRemotePersistenceIndeterminate`：结果未知，按第 2 行处理。
- 不带：按 entity 契约，Remote 没有写入，按第 4 行处理。

框架自带的 remoteentity 在各持久级别下的表现：

| 持久级别 | 谁写权威 | `Commit` 失败时 |
| --- | --- | --- |
| Durability 0（memory） | `Commit` 直接写权威 | 写之前校验失败，以及权威返回 fenced、版本冲突、拒绝，都不带 `ErrRemotePersistenceIndeterminate`。写出之后回复丢失、发布失败，带它 |
| strict，以及随 strict 路径提交的 pipelined | WAL 投影器写权威 | WAL 级没有明确拒绝，写权威冲突是投影器 fatal。`Commit` 失败一律带 `ErrRemotePersistenceIndeterminate` |

所以自带 remoteentity 只有 memory 会落在第 4 行。

自己实现 Remote 时，结果未知或没等到结论，一定要带 `entity.ErrRemotePersistenceIndeterminate`。不带的话，Nest 会把它当成明确拒绝。

### ErrNestFenced

`ErrNestFenced` 出现在两种情况：

- 实例已 fence，请求没有执行。
- handler 已执行，但消息自己的事务在交给 committer 之前被拒绝。这时回复同带 `ErrCommitRejected`，按第 12 行处理。

等实例恢复后可以重试。链上同时有前 5 行的哨兵时，按那一行处理。

fence 之后，带 Remote 批次、没有 effect 的 memory handler 走 Durability 0 直写，也会被拒，Remote 批次 Abort。

fence 检查是交给 committer 之前的一次性检查，不是临界区。检查之后才由别的 goroutine fence 的那段窗口，由 WAL terminal 兜底。

### 把嵌套独立事务的错误带进回复

`RunIsolatedTransaction` 和 `RunDetachedTransaction` 返回的错误，要原样带进 handler 的回复，回复才能命中第 1 行或第 5 行。

如果 handler 内嵌套独立事务结果未知，业务却吞掉了这个错误：

- 外层有要持久的记录：外层在交给 committer 之前被拒。回复带 `ErrNestedTransactionCommitted`、`ErrNestFenced` 和 `ErrCommitRejected`，按第 5 行处理。
- 外层没有要持久的记录（包括 memory handler）：回复是成功。

### 收尾阶段的独立事务

`RunIsolatedTransaction` 在消息里从不认领这条消息。消息自己的事务结束之后，在收尾阶段调用它，按嵌套独立事务处理：

- 带 Remote 批次的消息：返回第 11 行的错误。
- 纯本地消息：照常执行。已提交时回复按第 5 行；结果未知时按第 1 行 fence。

`PrepareRemoteWriteBatch` 执行期间，批次还没挂到消息上。这时开的独立事务照常提交，不返回第 11 行的错误。如果随后消息自己的本地事务提交了，而 Remote 结果未知或被拒，回复会同时带第 2 行或第 4 行的哨兵和 `ErrNestedTransactionCommitted`。外层错误文本是 `nest: a nested isolated transaction also committed`。按先命中的第 2 行或第 4 行处理。

### memory 事务改了持久字段

| handler 声明 | 改了本地持久字段时 |
| --- | --- |
| `rollback=none`，不带 Remote 批次 | 持久 setter 直接 panic |
| `rollback=state` 或 `rollback=undo` | 提交点整笔拒绝 |
| 带 Remote 批次的 memory handler | 提交点整笔拒绝 |

“改了本地持久字段”也包括用 `AddMutation` 加的本地 mutation 和绑定的 receipt。

整笔拒绝时，回复带 `ErrMemoryTransactionPersistentWrite` 和 `ErrCommitRejected`，错误里点名 `collection/id` 和字段。原样重试还会被拒。修法有两种：把 durability 改成 `async` 或 `strict`，或者把字段声明为 nopersist。

### 手写 HandlerMeta 时写明 durability

手写 `HandlerMeta` 时，`Rollback` 不为 none 却没写 `Durability`，注册会失败，返回 `ErrDurabilityUnset`。错误里点名 handler，并列出可选的值。

`HandlerMeta{}` 仍然是 rollback=none 的 memory 快路径。`//roost:nest` 生成的 meta 总是写明 durability。

## 限制

### 调度与新建实体

- 在长、短业务 worker 里同步等待网络、磁盘、数据库或另一个 Nest Request 会占住 worker；要查询的内容用 Await，交给 I/O 池执行。
- Guard 的锁账本按实体 ID 记当前持有的实例，不区分 EntityManager；一个 handler 不要跨 EntityManager 持有同一个 ID 的实体，框架不支持这种用法。
- handler 里 `Create` 复用删过档或存过但没加载的 ID，首个提交会在投影时版本冲突、进程 fail-stop；ID 可能已有记录时用 `GetOrCreate`。
- Nest 之外的 `Create` / `GetOrCreate` 会等 WAL，在业务 worker 上调用会阻塞 worker，只在业务池之外调用。
- memory 快路径的 handler 不能新建持久实体，会返回 `nest.ErrMemoryTransactionPersistentWrite`；新建持久实体要放在 durability 不是 memory 的 handler 里。

### 预加载、常驻与存储范围

- 只写 `preload=startup` 的实体卸载后不会重新预加载，只会按需加载；要一直留在内存里用 `lifetime=resident`。
- `ListLocalEntityIDs` 会等待，只能在 io 池或独立 goroutine 里调用。
- `entity.WithResidentRelease` 只给框架的强制刷新、换服交出和删档用，业务代码用它会绕过常驻约束。
- 按服分库的物理库名加上 `_<sid>` 超过 63 字节时起服失败，要缩短逻辑库对应的物理库名。
- 本地实体的组件 DAO 与主 DAO 的 dbscope 不一致时起服失败（`entity.ErrMixedDaoScope`），手写组件 DAO 要用带范围的构造函数传入宿主的 `DbScope()`。

### 实体事件

- 在 memory 快路径或 `rollback=none` 的 handler 里发布事件，监听失败时已做的修改不会撤销；需要整笔撤销就把 handler 声明为可回滚。
- 拦截类事件的监听改了状态，发布方把拒绝转成业务回包时这些修改会被提交；拦截监听只做检查。
- 监听吞掉内层 `Publish` 的错误会留下内层出错前的修改，监听要把错误原样或用 `%w` 返回。
- 第一次 `Publish` 之后再登记监听或调整上限会 panic，登记和 `entity.SetEventLimits` 只放在 `init` 里。
- 只有 `init`、没被任何代码引用的包不会被链接，里面的事件登记不会执行；要有代码空白引用它。
- `roost generate` 的事件环检测只看监听方法里直接写的发布，间接的循环要靠运行时上限 `entity.ErrEventLimit` 挡住。

### 提交与回复错误

- 声明 `completion=async` 后，AfterCommit 钩子在完成池上执行、没有请求上下文、不持实体锁；钩子里不能同步等待同一实体的 Nest 请求。
- 收到 `ErrCommitIndeterminate` 时结果未知，自动重试可能重复执行，要按 [§6](#6-判断回复错误是否已提交能否重试) 判断能否重试。
- 事务因 fence 没交给 committer 时，fence 的原因只以文本写进错误，不能用 `errors.As` 取出来，这样原因链上的 `ErrCommitIndeterminate` 不会让调用方误走结果未知分支；需要原因时看错误文本。
- handler 内嵌套独立事务结果未知、业务又吞掉了错误，而外层没有要持久的记录时，回复是成功；这次结果未知只能从之后请求收到的 `ErrNestFenced` 得知，所以不要吞掉 `RunIsolatedTransaction` / `RunDetachedTransaction` 的错误。
- 收尾阶段调用的独立事务结果未知时，业务已经没法把它带进回复，只能从之后请求收到的 `ErrNestFenced` 得知。
- 带 Remote 批次的消息里不能用 `RunIsolatedTransaction`（批次挂上之后调用会返回 `ErrNestedTransactionInRemoteMessage`，函数体不执行）；把写入并入消息自己的事务。
