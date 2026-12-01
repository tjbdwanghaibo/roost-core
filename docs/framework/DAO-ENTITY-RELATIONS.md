# DAO 声明的伴生 Entity 与 Mirror

数据定义同时说明归属与访问能力。关系定义放在 DAO 上，生成器负责类型、Kind、注册和生命周期接入；业务通过 Entity / Component 使用数据，不再手工接注册、创建伴生或快照发布。本能力属于当前 main 的未发布改动，core 与 codegen 必须来自同一版本；使用当前检出开发时，生成工程的 core 依赖也应指向该检出，不能把新生成物交给旧 tag 运行。

## 声明与数据归属

```go
//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name string `store:"1" remoteview:"public"`
    Inventory *PlayerInventory `entity:"companion"`
    Activity *PlayerActivity `entity:"companion,remote=managed"`
}

//roost:dao coll=player_inventory db=main dbscope=sid
type PlayerInventory struct {
    Items []ItemData `store:"1"`
    Equipments []EquipmentData `store:"2" remoteview:"public"`
}

//roost:dao coll=player_activity db=main dbscope=global
type PlayerActivity struct {
    Activities []ActivityData `store:"1" remoteview:"public"`
    RewardLog []RewardRecord `store:"2" dao:"nosync"`
}
```

示例的 `ItemData` 等类型由业务定义，仍遵守普通 DAO 嵌套字段规则。`Inventory` 与 `Activity` 是关系声明，不是父 DAO 的存储字段；它们不占父 DAO 的 `store`、同步字段号或脏标记，不在父文档里重复保存子数据，也不生成返回子 DAO 的父字段 getter。子结构体的多个普通字段共同属于一个 Entity，不是每个切片元素一个 Entity。

普通数据字段仍遵守 `persist` / `sync` 默认开启和稳定 `store` 键要求。`remoteview` 只选只读投影，与客户端 EntitySync 独立；没有选择的字段不进入跨服视图。实际 tag 写法以 [tag 手册](../../codegen/docs/TAGS.zh-CN.md) 为准。

## 身份规则

| 对象 | UniqueID | 完整 EntityID | 读写权限 |
| --- | --- | --- | --- |
| 主 Entity | 主体的唯一号 | 主体 Kind + UniqueID | 原有本地或 Remote 契约 |
| 普通伴生 | 与主体相同 | 伴生 Kind + 主体 UniqueID | 同进程附属锁域 |
| managed 伴生 | 与主体相同 | managed 伴生 Kind + 主体 UniqueID | Remote 权威许可，再进入本地业务锁域 |
| Mirror | 沿用被观察实体 | 原权威 EntityID，视图用 scope 区分 | 只读，没有独立写权 |

已有 `entity.CompanionID` / `entity.PrincipalID` 承担身份换算。生成器不能为伴生另分配 UniqueID，也不能把主体完整 ID 原样拿来当伴生 ID。Mirror 不创建新的 Entity Kind 或另一份权威身份；观察主体、普通伴生或 managed 伴生时，都引用各自原来的完整 ID。

独立的 Remote Entity 仍有自己的 UniqueID；只有声明了从属关系的 Remote Entity 才从主体推导。可以计算 ID 不代表实体已存在、属于本进程或获得写权限。Kind 分配必须在再次生成、增加或删除声明后保持稳定，已使用的号不能悄悄分给别的类型。

例如 Player 的 UniqueID 是 73，PlayerInventory 与 PlayerActivity 的 UniqueID 也都是 73；三个完整 ID 各不相同。读 Activity 的 Mirror 时仍用 Activity 的完整 ID，不用 Player ID，也不分配第四个 ID：

```go
activityID, err := entity.CompanionID(playerID, playeractivity.EntityKindPlayerActivity)
if err != nil { return err }
ref := entity.RemoteViewRef{
    EntityID: activityID,
    Kind: playeractivity.EntityKindPlayerActivity,
    // 首读 Version 为 0；之后只能填写该视图已观察到的最低版本。
}
```

请求字段用现有 `remote:"db.PlayerActivityPublicSnapshot,required"` 声明视图，Nest 在 I/O 阶段准备 DTO，handler 经生成访问器读取。scope 和 schema 由所选 Snapshot 类型确定；它们不创造新的实体身份，也不替代业务授权。

## 生成后的代码组织

运行 `roost generate` 会生成 `game/entities/playerinventory/entity_declared.go`、对应工厂/生命周期/视图接线，以及 `internal/registry` 中的注册。`db/companion_manifest.json` 保存 Kind 分配，已移除声明的号仍保留；提交该文件，不能删除后重新分配。手写业务方法放同包的 `business.go`，组件接口仍放 `game/view`。

生成时先按当前 DAO 声明更新或撤销实体骨架，再校验 Remote 权限与服务归属。撤销关系会清理框架拥有的生成物及不再需要的自动装配，保留已分配的 Kind、手写业务文件和已有连接配置；它不删除数据库中的历史数据。`--dry-run` 在临时副本中检查上述变化，`--check` 检查本轮是否已经收敛。未挂载的 DAO 即使仍带 `remoteview`，也不会单独触发运行时装配。

业务 handler 内通过 `entity.GetCompanion[*playerinventory.PlayerInventory]()` 取得本次作用域中的实体，再调用业务方法。生成器不凭 DAO 字段猜测业务操作，也不在父 DAO 上生成一个返回附属 DAO 的 getter。普通子实体使用 EntityBase；managed 子实体使用 RemoteEntityBase；两者沿用现有实体生成器和事务逻辑。

当前声明是一对一的固定组合：必须引用同一 `db/def` 定义包内有独立集合的 DAO，不能引用自身、形成链或循环，也不能让同一个目标 DAO 属于两个主体。managed 主体的子实体也必须 managed，不能把随主体跨进程转移的数据放在某服的本地集合。生来共享的 Remote kind 不能使用这个可直写的伴生组合。

## 自动生命周期

生成代码登记从属关系和自动生命周期元数据。创建、冷加载与恢复通过框架入口准备完整的声明关系，再交给业务；业务不逐个调用子实体创建或 Attach。创建失败、明确提交拒绝与回滚不能留下半个关系或孤立的新数据。

普通伴生沿用本地锁域，仍有独立 DAO 和事务记录。managed 伴生的远程准备放在业务执行之前的 I/O 阶段，不能在快业务 worker 或持 Entity 锁时等待网络。现有独占所有权、租约和实例验证不能因为自动接入而省掉；共享 Remote 不参与可直写的伴生锁域。

managed 伴生按需准备：创建主体后，下一次正常投递到主体或伴生的 Nest 请求会先加载或创建它、准备写批次，再恢复关系并执行 handler。已经持锁的创建 handler 不能临时取得尚未准备的 managed 子实体；继续业务应使用下一条正常消息，框架不会把半个 handler 搬去 I/O 池。普通持久伴生与主体在同一创建事务中写入；冷恢复发现它缺失会报错，不用空对象掩盖不完整存档。

卸载与删档必须分开：卸载不删持久数据；重新加载重新建立正确的本地关系。删档结束身份，同时清理声明关系及其可见视图。父子不能仅靠 ID 相同的 UniqueID 绕过持久关系和权威校验。

固定伴生不能单独删档，应删除主体。事务外删除主体会由框架投递到该 Manager 的写 Nest；事务内沿用当前事务，先准备所有本地与 managed 参与者，再接受整个删除。准备失败即使被业务捕获也不能提交部分删除；明确拒绝时父子及 Mirror 均保留，成功后对子实体和主体分别写入删除事实。只读 Nest 可以共享 Manager，但不争用删除调度者的注册。

## 自动 Mirror 链路

带 `remoteview` 的 DAO 自动生成视图类型、不可变快照构建和解码注册。普通本地 Entity、普通伴生和 managed 伴生使用相同的 Mirror 身份与读取方式。

持锁阶段只冻结本次最终数据；回滚或提交拒绝不发布。普通本地实体沿用 DataEngine 持久链路，managed 实体沿用 Remote 提交链路，在各自提交边界之后发布；发布失败有可恢复的待发记录，删除产生失效事实。进程重启后版本不能倒退，迟到的旧快照不能复活已删除的数据。

声明能力不等于免除部署依赖：应用仍需要配置持久化、跨服传输和快照存储地址。框架负责自动装配，缺依赖应明确失败，不能默默退化成只在本进程可见。Mirror 不会因为读取而取得写许可，也不把普通本地 Entity 改成 Remote managed。

生成工程从声明推导实际模块，不把同一能力重复写进 `roost.yaml`。普通视图给 Nest 业务服务装 `remote_mirror`（Redis、SyncBus、Mongo）；managed 伴生的宿主装 `remote_entity`，复用它的 SnapshotClient，避免同进程再装第二个 Mirror 客户端。配置只补缺失段，已有地址和凭据保留。显式选择只读 `remote_mirror` 的服务若又声明 managed 写能力会报出冲突，不能悄悄扩大成写服务。

能力推导同时计入 `shared_mods` 与该服务的 `mods`：共享 Nest 是合法宿主，共享 Remote 写模块不会再叠加只读模块，共享只读模块也不能被声明隐式升级成写权限。跨服务读取仍使用同一 SnapshotClient / resolver 链路。

本地视图随原 DAO mutation 作为框架内部 effect 进入同一 WAL；Mongo 投影事务同时保存 DAO、权威视图和 outbox，outbox 再发到现有 L2 / 复制链路。视图版本沿用该 DAO 的持久版本，无关字段变化不推进该 scope。`async`、`strict`、`pipelined` 的业务持久级别不因发布视图而隐式改变；`memory` handler 不能据此绕过持久 DAO 的写约束。`noPersist` / 瞬态实体没有这条可靠发布能力，生成期明确拒绝对应组合。

## 验收范围

验收使用正式生成工程，并覆盖以下独立边界：

- 多字段归入同一个伴生，父 DAO 没有重复存储；无效引用、循环和冲突声明在生成期失败。
- 主体、普通伴生、managed 伴生的 ID 可重复推导；重生成不改 Kind；Mirror 保留被观察对象完整 ID。
- 创建、冷加载、业务提交、回滚、明确拒绝、卸载与删除均通过正式生命周期，业务无额外接线。
- Mirror 的读取、提交后可见、回滚不可见、删除失效与持久恢复；普通 Entity 发布不取得 Remote 写锁。
- 现有手工 `companionOf`、Remote view 和普通无关系 Entity 的行为回归。

2026-12-01 在 macOS 对当前工作树完成以下验证：

| 验证 | 实际范围与结果 |
| --- | --- |
| 生成器 | DAO、Entity、Registry 三包完整 `-short` 通过；普通 / managed 声明、稳定 Kind、无效引用、撤销关系和共享模块装配通过 |
| 生成链路组合回归 | 最终 `internal/roost` 定向组合未使用 `-short`，184.86 秒通过，包含上述声明、生成消费工程、Activity、Dungeon 和 game-demo 的既有 Entity Kind 回归 |
| 正式生成消费工程 | 本地伴生走 Nest → 生成 DAO → 文件 WAL → MongoStore → 新 Manager 冷恢复；业务回滚、准入拒绝、直接投递伴生 ID 通过；消费工程启用 race |
| 核心回归 | Entity、Nest、Remote、DataEngine 及相关 wiring 的受影响包通过；创建、删除、Mirror 定向 race 与静态检查通过 |
| mixed 删除 | 真实 Runtime、文件 WAL、MongoStore 和 Remote Manager；外部服务用既有替身。事务外删除、先写后删、首次请求删除 version0 managed 子实体、拒绝保留及旧提交不复活均通过，`-race -count=2` |
| 真实 Mirror 联合验收 | 隔离 MongoDB、Redis、JetStream，加文件 WAL；DAO / 快照 / outbox 事务、冷读、缓存更新、删除失效和旧消息防复活通过 |

可复跑入口（从仓库根目录执行；真实依赖环境只加载配置，不打印凭据）：

```sh
go test ./framework/entity ./framework/nest ./framework/dataengine/... ./framework/remoteentity ./wiring/dataengine ./wiring/remoteentity ./internal/companioncontract -count=1
go test -race ./framework/dataengine/engine ./framework/remoteentity -run 'TestDeclared' -count=2
(cd codegen && go test ./internal/dao ./internal/entity ./internal/registry -short -count=1)
(cd codegen && go test ./internal/roost -run '^TestDeclared|^TestGeneratedDeclared|^TestGenerateDAODeclared' -count=1 -timeout=3m)
go test -tags integration ./framework/remoteentity -run '^TestRealLocalDAOViewsMongoRedisJetStream$' -count=1 -v -timeout=90s
```

本轮没有执行 Linux、跨机部署或长稳性能验证。mixed 删除的外部服务替身不等同于真实集群验收。曾尝试的完整 `internal/roost -short` 套件超时；已修复发现的工作流生成前置校验问题并定向回归，不能将这些结果写成该整包全量通过。
