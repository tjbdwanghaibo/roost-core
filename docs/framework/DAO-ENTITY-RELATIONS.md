# DAO 声明的伴生、managed 与 Mirror

在父 DAO 上加一个 `entity` 字段，就能声明一个附属的 Entity（伴生）。生成器负责类型、Kind、注册和生命周期的接线，业务经 Entity 和 Component 使用数据，不用手工注册、创建伴生或发布快照。数据定义同时说明了归属和访问能力。

适合的场景：玩家的背包、活动这类数据要拆成独立的 Entity，又明确属于某个主体，跟着主体一起创建、加载和删除。需要自己控制创建时机、或要在运行中合上和脱开的手写实体组合，用 [Entity 伴生](ENTITY-COMPANIONS.md)里的 `companionOf`。

最短的用法分三步。先在 `db/def` 里声明：

```go
//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name      string          `store:"1" remoteview:"public"`
    Inventory *PlayerInventory `entity:"companion"`
    Activity  *PlayerActivity  `entity:"companion,remote=managed"`
}

//roost:dao coll=player_inventory db=main dbscope=sid
type PlayerInventory struct {
    Items      []ItemData      `store:"1"`
    Equipments []EquipmentData `store:"2" remoteview:"public"`
}

//roost:dao coll=player_activity db=main dbscope=global
type PlayerActivity struct {
    Activities []ActivityData `store:"1" remoteview:"public"`
    RewardLog  []RewardRecord `store:"2" dao:"nosync"`
}
```

然后运行 `roost generate`。最后在 handler 里取出本次作用域里的伴生，调用它的业务方法：

```go
inv, err := entity.GetCompanion[*playerinventory.PlayerInventory]()
if err != nil { return err }
```

## 声明的含义

`ItemData` 这类类型由业务自己定义，照样遵守普通 DAO 嵌套字段的规则。

`Inventory` 和 `Activity` 是关系声明，不是父 DAO 的存储字段：

- 它们不占父 DAO 的 `store`、同步字段号或脏标记。
- 父文档里不重复保存子数据。
- 不生成返回子 DAO 的父字段 getter。

子结构体的多个普通字段一起属于一个 Entity，不是每个切片元素一个 Entity。

普通数据字段照样遵守 `persist` / `sync` 默认开启和稳定 `store` 键的规则。`remoteview` 只挑选只读投影的字段，和客户端 EntitySync 无关，没选的字段不会进入跨服视图。tag 的具体写法见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)。

## 身份规则

| 对象 | UniqueID | 完整 EntityID | 读写权限 |
| --- | --- | --- | --- |
| 主 Entity | 主体的唯一号 | 主体 Kind + UniqueID | 原有的本地或 Remote 契约 |
| 普通伴生 | 与主体相同 | 伴生 Kind + 主体 UniqueID | 同进程的附属锁域 |
| managed 伴生 | 与主体相同 | managed 伴生 Kind + 主体 UniqueID | 先取 Remote 权威许可，再进入本地业务锁域 |
| Mirror | 沿用被观察的实体 | 原权威 EntityID，不同视图用 scope 区分 | 只读，没有独立的写权限 |

身份换算用已有的 `entity.CompanionID` 和 `entity.PrincipalID`。生成器不会给伴生另分配 UniqueID，也不会把主体的完整 ID 原样当成伴生 ID。Mirror 不创建新的 Entity Kind，也不另立一份权威身份。观察主体、普通伴生或 managed 伴生时，都引用各自原来的完整 ID。

独立的 Remote Entity 仍然有自己的 UniqueID，只有声明了从属关系的 Remote Entity 才从主体推导。能算出 ID，不代表实体已经存在、属于本进程，或者有写权限。

Kind 在重新生成、增加或删除声明之后都保持稳定，用过的号不会悄悄分给别的类型。

举个例子：Player 的 UniqueID 是 73，PlayerInventory 和 PlayerActivity 的 UniqueID 也都是 73，但三个完整 ID 各不相同。读 Activity 的 Mirror 时用 Activity 的完整 ID，不用 Player 的 ID，也不分配第四个 ID：

```go
activityID, err := entity.CompanionID(playerID, playeractivity.EntityKindPlayerActivity)
if err != nil { return err }
ref := entity.RemoteViewRef{
    EntityID: activityID,
    Kind:     playeractivity.EntityKindPlayerActivity,
    // 首读 Version 为 0；之后只能填写该视图已观察到的最低版本。
}
```

请求字段照常用 `remote:"db.PlayerActivityPublicSnapshot,required"` 声明要读的视图。Nest 在 I/O 阶段准备好 DTO，handler 经生成的访问器读取。scope 和 schema 由所选的 Snapshot 类型决定，它们不创造新的实体身份，也不代替业务授权。

## 生成的代码

`roost generate` 会生成：

- `game/entities/playerinventory/entity_declared.go`，以及对应的工厂、生命周期和视图接线。
- `internal/registry` 里的注册。
- `db/companion_manifest.json`，保存 Kind 的分配。删掉的声明，它的号也继续保留。这个文件要提交，不能删掉重新分号。

手写的业务方法放在同包的 `business.go` 里，组件接口照旧放在 `game/view`。

生成时先按当前的 DAO 声明更新或撤销实体骨架，再校验 Remote 权限和服务归属。撤销关系会清理框架拥有的生成物和不再需要的自动装配，但保留已分配的 Kind、手写的业务文件和已有的连接配置，也不删数据库里的历史数据。

- `--dry-run` 在临时副本里检查这些变化。
- `--check` 检查这一轮是否已经收敛。服务配置文件（`configs/service/*.yaml`）也在比较范围里：漏了生成会自动补的配置段时，`--check` 会报这个文件过期。

没有挂到 Entity 上的 DAO，即使带着 `remoteview`，也不会单独触发运行时装配。

生成器不会凭 DAO 字段猜业务操作，也不会在父 DAO 上生成返回附属 DAO 的 getter。普通子实体用 EntityBase，managed 子实体用 RemoteEntityBase，两者都沿用现有的实体生成器和事务逻辑。

### 声明的约束

当前的声明是一对一的固定组合：

- 必须引用同一个 `db/def` 定义包里、有独立集合的 DAO。
- 不能引用自己，不能形成链或环，同一个目标 DAO 不能属于两个主体。
- managed 主体的子实体也必须是 managed。随主体跨进程转移的数据，不能放在某个服的本地集合里。
- 生来共享的 Remote kind（`ownership=shared`）不能用这种可直写的伴生组合。
- 伴生的 Kind 要避开工程里所有已用的 Kind。主实体标记写了 `id=` 时按它算；只写 `entityKind=<常量>` 时，生成器从同包的整数常量（字面量、类型转换、`iota`）求出值。常量写法更复杂、求不出值时，请在 `//roost:entity` 上显式写 `id=`，否则这个 Kind 不会被计入。
- 旧版生成器可能已经把伴生分到主实体自己的 Kind。这种工程启动注册就会 panic，号下不可能有伴生的存档，`roost generate` 会给伴生重新分一个空闲的号，写回 `db/companion_manifest.json` 并打印 `NOTE`。伴生的号若和别的实体撞了，generate 停下并写明两边：改那个实体的号，或删掉 manifest 里这个伴生的条目让它重新分号。旧号下已存的数据不迁移。

## 生命周期

生成的代码登记从属关系和自动生命周期需要的元数据。创建、冷加载和恢复都经框架入口先准备好完整的声明关系，再交给业务，业务不用逐个创建子实体或调用 Attach。创建失败、提交被明确拒绝、回滚，都不会留下半个关系或孤立的新数据。

### 普通伴生

普通伴生沿用本地锁域，但仍有自己独立的 DAO 和事务记录。

普通的持久伴生和主体在同一个创建事务里写入。冷恢复时发现它缺失会报错，不会用空对象掩盖不完整的存档。

### managed 伴生

managed 伴生的远程准备放在业务执行之前的 I/O 阶段，不会在快业务 worker 上或持着 Entity 锁时等网络。现有的独占所有权、租约和实例校验不会因为自动接入而省掉。共享的 Remote 不参与可直写的伴生锁域。

managed 伴生按需准备。创建主体之后，下一次正常投递到主体或伴生的 Nest 请求会先加载或创建它，准备好写批次，再恢复关系，然后执行 handler。

已经持锁的创建 handler 拿不到还没准备好的 managed 子实体。要继续后面的业务，就发下一条正常消息。框架不会把半个 handler 搬去 I/O 池。

### 卸载和删档

卸载和删档是两件事：

- 卸载不删持久数据。重新加载时会重新建立正确的本地关系。
- 删档结束这个身份，同时清理声明的关系和它可见的视图。

父子之间不能只靠 UniqueID 相同就绕过持久关系和权威校验。

固定的伴生不能单独删档，要删主体：

- 在事务外删除主体，框架会把删除投递到该 Manager 的写 Nest。
- 在事务内删除主体，沿用当前事务。先准备好所有本地和 managed 参与者，再接受整个删除。
- 准备失败时，即使业务捕获了错误，也不能提交部分删除。
- 删除被明确拒绝时，父子和 Mirror 都保留。删除成功后，子实体和主体分别写入删除事实。

只读的 Nest 可以共享 Manager，但不和删除调度者争注册。

## Mirror 链路

带 `remoteview` 的 DAO 会自动生成视图类型、不可变的快照构建和解码注册。普通本地 Entity、普通伴生和 managed 伴生用的是同一套 Mirror 身份和读取方式。

### 发布

持锁阶段只冻结本次的最终数据，回滚或提交被拒绝时不发布。发布按实体类型走各自的链路，都在各自的提交边界之后：

- 普通本地实体走 DataEngine 的持久链路。视图随原 DAO mutation 作为框架内部的 effect 进入同一份 WAL。Mongo 投影事务里同时保存 DAO、权威视图和 outbox，outbox 再发到现有的 L2 和复制链路。
- managed 实体走 Remote 的提交链路。

发布失败有可恢复的待发记录，删除会产生失效事实。

视图的版本沿用所属 DAO 的持久版本，进程重启后不会倒退。无关字段的变化不推进这个视图的 scope。迟到的旧快照不会让已删除的数据复活。

业务的持久级别不会因为发布视图而被悄悄改变：`async`、`strict`、`pipelined` 保持原样，`memory` 档的 handler 也不能借此绕过持久 DAO 的写约束。

### 需要装的模块

声明了能力，部署依赖还是要有：应用仍要配置持久化、跨服传输和快照存储的地址。框架负责自动装配，缺依赖会明确报错，不会悄悄退化成只在本进程可见。Mirror 不会因为读取而取得写许可，也不会把普通本地 Entity 改成 Remote managed。

生成工程从声明推导实际要装的模块，同一能力不用再写进 `roost.yaml`：

| 情况 | 装配 |
| --- | --- |
| 普通视图 | 给 Nest 业务服务装 `remote_mirror`（Redis、SyncBus、Mongo） |
| managed 伴生 | 宿主服务装 `remote_entity`，复用它的 SnapshotClient，同一进程不再装第二个 Mirror 客户端 |

配置只补缺失的段，已有的地址和凭据保留。显式选了只读 `remote_mirror` 的服务，如果又声明了 managed 写能力，会报冲突，不会悄悄扩大成写服务。

推导时 `shared_mods` 和该服务自己的 `mods` 一起算：

- 共享的 Nest 是合法的宿主。
- 已经共享了 Remote 写模块，不会再叠加只读模块。
- 共享的只读模块不会被声明隐式升级成写权限。

跨服务读取仍走同一条 SnapshotClient / resolver 链路。

## 复跑测试

在仓库根目录执行。真实依赖的环境只加载配置，不打印凭据。

```sh
GOWORK=off go test ./framework/entity ./framework/nest ./framework/dataengine/... ./framework/remoteentity ./wiring/dataengine ./wiring/remoteentity ./internal/companioncontract -count=1
GOWORK=off go test -race ./framework/dataengine/engine ./framework/remoteentity -run 'TestDeclared' -count=2
(cd codegen && GOWORK=off go test ./internal/dao ./internal/entity ./internal/registry -short -count=1)
(cd codegen && GOWORK=off go test ./internal/roost -run '^TestDeclared|^TestGeneratedDeclared|^TestGenerateDAODeclared' -count=1 -timeout=3m)
GOWORK=off go test -tags integration ./framework/remoteentity -run '^TestRealLocalDAOViewsMongoRedisJetStream$' -count=1 -v -timeout=90s
```

最后一条要真实的 MongoDB、Redis 和 JetStream。

## 限制

- 生成器和 core 要用同一个版本。用本地检出开发时，生成工程的 core 依赖也要指向同一个检出，不能把新的生成物交给旧 tag 运行。
- `noPersist` 或瞬态实体没有这条可靠发布的能力，生成期会明确拒绝对应的组合。
- 没有在 Linux、跨机部署或长时间运行下验证过。
- 删除主体时连带 managed 伴生的路径，外部服务只用替身测过，没有在真实集群上验收。
