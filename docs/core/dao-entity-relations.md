# DAO 声明的伴生、managed 与 Mirror

在父 DAO 结构体上添加一个带 `entity` 标签的指针字段，就可以声明一个附属的伴生（Companion）实体。代码生成器会自动产成子实体骨架、稳定 Kind 分配、全局注册以及生命周期接线；业务层直接通过 Entity 和 Component 访问数据，无需手工注册伴生、逐个调用 `Create` 或手动发布跨服只读快照。

适用场景：玩家背包、活动记录等业务数据既需要拆分成独立集合与独立实体，又天然从属于某个主体，希望随主体一起创建、加载和删档。如果需要由业务自主控制创建时机，或在运行期动态执行绑定（Attach）与解绑（Detach），请改用[Entity 伴生](entity-companions.md)中的手写 `companionOf` 方式。

## 1. 快速上手

首先在 `db/def` 中定义父子 DAO 与关系标签：

```go
//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name      string           `store:"1" remoteview:"public"`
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

运行 `roost generate` 后，在主实体的 Nest handler 中直接获取已绑定的伴生实体：

```go
inv, err := entity.GetCompanion[*playerinventory.PlayerInventory]()
if err != nil {
    return err
}
```

### 字段语义与声明约束

父 DAO 上的 `Inventory` 和 `Activity` 字段仅用于表达实体从属关系，**不是父 DAO 的持久化存储字段**：它们不占用父 DAO 的 `store` 编号、同步字段号或脏标记，父文档中不会冗余保存子数据，生成器也不会在父 DAO 上生成返回子 DAO 的 getter。子结构体的所有普通字段合起来构成一个子实体（而不是切片里每个元素一个实体），继续遵守常规 `store` / `persist` / `sync` 规则；`remoteview` 仅决定哪些字段进入跨服只读视图，与客户端 EntitySync 无关。标签细节见[代码生成标签手册](../../codegen/docs/TAGS.zh-CN.md)。

当前 DAO 声明式伴生遵循一对一固定绑定组合，且必须满足以下约束（不满足时生成期直接拒绝）：
- 引用的子 DAO 必须位于同一 `db/def` 包下且拥有独立集合；不能自引用、成链或成环，也不能把同一个目标 DAO 同时挂给两个主体。
- `managed` 主体声明的子实体也必须为 `managed`（随主体跨服漂移的数据不能落在本服私有的 `dbscope=sid` 集合里）。
- 生来共享的 Remote Kind（`ownership=shared`）不支持可直写的伴生绑定。
- 声明式伴生属于固定组合，不能在运行期调用业务的 `AttachCompanion` / `DetachCompanion` 修改关系。
- 伴生 Kind 分配会自动避开工程中所有已有 Kind。主实体写 `entityKind=<常量>` 时，生成器按构建目标分别读这个同包常量的值：文件名后缀和 `//go:build` 约束里出现的系统、架构、自定义标签各算一种构建配置，每种配置只看它会编译的文件，表达式按 Go 的常量规则求值（字面量、类型转换、`iota`、算术与移位、对同包其他常量的引用，声明在前在后、在哪个文件都可以）。各目标取值不同时，每个取值都算已占用。引用别的包的常量或函数、用到 `unsafe` 的常量读不出值，这时在标记上写 `id=`，这个号会被计入。读不出又没写 `id=` 的 Kind 不会被计入，伴生可能分到同一个号，由第 3 节的编译期检查拦下。

## 2. 身份推导与 Mirror 引用

| 角色 | `UniqueID` | 完整 EntityID | 访问权限 |
| --- | --- | --- | --- |
| 主实体 | 主体唯一号 | 主体 Kind + `UniqueID` | 既有本地或 Remote 契约 |
| 普通伴生 | 与主体相同 | 伴生 Kind + 主体 `UniqueID` | 同进程固定附属锁域 |
| `managed` 伴生 | 与主体相同 | `managed` 伴生 Kind + 主体 `UniqueID` | 先获取 Remote 权威写许可，再进入本地业务锁域 |
| Mirror | 沿用被观察实体 | 被观察实体的原始完整 ID（用 scope 区分视图） | 严格只读，无独立写权限 |

身份换算统一复用 `entity.CompanionID` 和 `entity.PrincipalID`。生成器不会给伴生另起新 `UniqueID`，也不会把主体的完整 ID 直接当作伴生 ID；Mirror 同样不新建 Entity Kind。需牢记：能换算出 ID 并不等价于实体已存在、归属本服或拥有写权。

例如 `Player` 的 `UniqueID` 为 `73` 时，`PlayerInventory` 和 `PlayerActivity` 的 `UniqueID` 均为 `73`，但三者完整 ID 互异。读取 `PlayerActivity` 的跨服只读视图时，需填入 `PlayerActivity` 自己的完整 ID：

```go
activityID, err := entity.CompanionID(playerID, playeractivity.EntityKindPlayerActivity)
if err != nil {
    return err
}
ref := entity.RemoteViewRef{
    EntityID: activityID,
    Kind:     playeractivity.EntityKindPlayerActivity,
    // 首次读取填 0；后续只能填写该视图已观测到的最低版本号。
}
```

请求结构体照常使用 `remote:"db.PlayerActivityPublicSnapshot,required"` 声明待读取视图，Nest 会在 I/O 阶段准备好只读 DTO 供 handler 读取。

## 3. 代码生成产物与 Kind 稳定性

执行 `roost generate` 后，框架会维护以下产物：
- `game/entities/<子实体包>/entity_declared.go` 及对应的工厂、生命周期与视图接线（普通伴生基于 `EntityBase`，`managed` 伴生基于 `RemoteEntityBase`）；手写业务逻辑仍放在同包 `business.go`，接口放 `game/view`。
- `internal/registry` 中的统一注册代码，以及一段 Kind 唯一性检查：`generated.go` 把 `game/entities` 下每个实体的 Kind 常量列进一个 `switch`，两个常量取值相同时工程编译失败，报 `duplicate case <包>.<常量> (constant N of uint8 type entity.EntityKind)` 并指出另一个常量所在的行。取值由编译器按当前构建目标计算，常量怎么声明都能查到。
- `db/companion_manifest.json`：记录已分配的伴生 Kind 编号。**该文件必须纳入版本控制，切勿手工删除重算**——即使后续撤销了某个伴生声明，其曾占用的 Kind 编号也会永久保留，避免历史数据串号。

如果撤销某个伴生声明，重新生成会自动清理框架托管的生成文件和多余装配，同时保留 manifest 中的历史编号、手写业务代码、连接配置以及数据库中的存量数据。生成校验支持 `--dry-run`（临时副本试跑）与 `--check`（含 `configs/service/*.yaml` 自动补段一致性检查）。

编译报 Kind 重复、撞的又是 DAO 声明的伴生时，再运行一次 `roost generate`。主实体的号在每个构建目标上都读得出、并且都等于伴生的号时，伴生会改分一个空闲的号：这份分配在哪个目标上都启动不了，号下不可能有存档。其余情况 `roost generate` 停下说明，不改清单里的号。主实体的常量只在部分构建目标上等于这个号时，提示会列出这些目标；别的目标上这份分配能正常启动，号下可能已有存档。常量在某个构建目标上读不出时（只有标记上的 `id=`，或只在别的目标上读出这个值），生成器确认不了每个目标上都撞，同样不改，提示里会写明依据来自哪里。按提示改掉那个目标上的常量，或把 `db/companion_manifest.json` 里这条伴生记录和提示里列出的生成定义文件一起删掉，让它重新分号（旧号下的数据不迁移；只删其中一样会被“生成定义与清单不一致”拦下）。未导出的常量名、带包名的 `entityKind=` 在 `generated.go` 里引用不到，不在检查范围内，它们的重复仍在启动注册时报 `duplicate entity builder`。

> 兼容性提示：若历史旧版生成器曾误把伴生分配到主实体相同的 Kind，并且主实体的号在每个构建目标上都读得出、都是这个值（该工程启动注册必然 panic、不可能存在有效伴生存档），新版 `roost generate` 会自动为其重分配空闲编号并打印 `NOTE` 写回 manifest；主实体的号只在部分目标上相同、或读不出时不自动改。若伴生号与其他实体冲突，生成器会直接中止并提示两端位置，由开发者修改实体号，或把 manifest 对应条目和生成定义文件一起删掉（旧号下存量数据不做自动迁移）。

## 4. 生命周期与删档语义

框架生成的元数据会把创建、冷加载与恢复统一接管到标准准备链路中，确保任何创建失败、明确拒绝或事务回滚都不会遗留半成品关系或孤立记录：

- **普通伴生**：与主体在同一个创建事务内共同落盘。冷加载恢复时若发现声明的普通伴生文档缺失会直接报错，不会用空对象掩盖不完整的存档。
- **`managed` 伴生**：采用按需远程准备。远程准备严格放在业务执行前的 I/O 阶段，绝不在业务池或持实体锁期间阻塞等网络，原有独占所有权、租约与实例校验全部保留。创建主体后的**下一次**正常 Nest 请求会先在 I/O 阶段加载或创建该 `managed` 伴生、准备写批次并恢复绑定关系，再进入 handler。注意：已经持锁的创建主体 handler 内无法当场拿到尚未准备好的 `managed` 子实体，后续操作需另发一条正常消息（框架不会把执行了一半的 handler 挪去 I/O 池）。
- **卸载与删档**：卸载仅释放内存，重载后自动恢复本地绑定关系；删档则永久终结实体身份并清理声明关系与跨服视图。固定伴生**不允许单独删档**，必须删除主体：
  - 在事务外删除主体时，框架自动将删除路由到该 `EntityManager` 对应的写 Nest（只读 Nest 可共享 Manager 但不抢注删除调度权）。
  - 在事务内删除主体时，沿用当前事务，先备齐全部本地及 `managed` 参与者再受理整笔删除；若准备阶段失败，即使业务吞掉错误也绝不会提交部分删除。
  - 删除被明确拒绝时，父子实体与 Mirror 全部保留；删除成功后，子实体与主体分别写入删除事实。

## 5. Mirror 发布链路与自动模块装配

携带 `remoteview` 标签的 DAO 会自动生成不可变快照构造器与编解码注册（未挂载到任何 Entity 的裸 DAO 不会触发运行时装配）。

### 发布保证

持锁阶段仅冻结最终快照数据，回滚或明确拒绝时不发布。在各自的提交边界之后按实体类型走对应链路：
- **普通本地实体与普通伴生**：随原 DAO mutation 一起以框架内部 effect 写入同一份 WAL，在同一个 MongoDB 投影事务内原子落盘 DAO、权威视图与 outbox，再由 outbox 推送至 L2 缓存与复制链路。
- **`managed` 伴生**：走 Remote 标准提交链路。

视图版本号直接沿用所属 DAO 的持久化版本，重启不倒退；修改无关字段不推进该视图的 scope 版本；迟到的旧快照不会令已删除数据复活；发布视图也不会悄然改变 handler 原有的 `durability` 级别（`memory` handler 同样不能借此绕过持久化写约束）。

### 自动推导装配模块

生成工程会根据 DAO 声明自动推导各服务所需装配的模块（综合计算 `shared_mods` 与服务私有 `mods`），无需在 `roost.yaml` 中重复声明：

| 声明能力 | 自动装配行为 |
| --- | --- |
| 仅声明只读 `remoteview` | 为 Nest 业务服务装配只读 `remote_mirror`（依赖 Redis、SyncBus、MongoDB） |
| 声明 `managed` 伴生 | 为宿主服务装配 `remote_entity` 并复用其 `SnapshotClient`，同进程不再重复装第二个 Mirror 客户端 |

自动生成配置只会补全缺失的配置段，完整保留已填写的集群地址与凭据；缺少必要外部依赖时会明确报错，不会静默退化为单进程可见。若某个服务显式指定了只读 `remote_mirror` 又声明了 `managed` 写能力，生成期直接报冲突，不会隐式提权为写服务。

## 6. 回归测试命令

在仓库根目录执行以下套件可覆盖声明式伴生、代码生成及 Mirror 发布链路：

```sh
GOWORK=off go test ./framework/entity ./framework/nest ./framework/dataengine/... ./framework/remoteentity ./wiring/dataengine ./wiring/remoteentity ./internal/companioncontract -count=1
GOWORK=off go test -race ./framework/dataengine/engine ./framework/remoteentity -run 'TestDeclared' -count=2
(cd codegen && GOWORK=off go test ./internal/dao ./internal/entity ./internal/registry -short -count=1)
(cd codegen && GOWORK=off go test ./internal/roost -run '^TestDeclared|^TestGeneratedDeclared|^TestGenerateDAODeclared' -count=1 -timeout=3m)
# 以下集成用例需真实 MongoDB、Redis 与 JetStream 环境
GOWORK=off go test -tags integration ./framework/remoteentity -run '^TestRealLocalDAOViewsMongoRedisJetStream$' -count=1 -v -timeout=90s
```

## 已知边界

- **生成器与核心版本须严格对齐**：本地开发联调时，生成工程依赖的 `roost-core` 必须指向与生成器相同的代码版本，切勿用旧版运行时运行新版生成代码。
- **不支持非持久化实体**：`noPersist` 或瞬态实体不具备可靠的伴生与 Mirror 发布能力，生成期会直接拒绝相应组合。
- **当前验证覆盖范围**：跨机部署、Linux 长期压测以及“删除主体连带清理 `managed` 伴生”在真实多节点集群上的表现尚未完成全链路验收（当前删除连带路径主要在单元测试模拟环境下验证）。
