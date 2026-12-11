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
- 新出现的伴生自动分号，分号时避开工程中所有已有 Kind：当前声明的、清单里登记过而声明已经删掉的、换号让出的。手写实体的 Kind 怎样读、怎样登记，见[标签手册第 4 节](../../codegen/docs/TAGS.zh-CN.md#4-entity装配与执行策略)。
- 已经写进 `db/companion_manifest.json` 的 Kind，`roost generate` 只沿用和核对，不改。伴生与别的声明撞号时生成停下说明，换号用 `roost id reassign`，见第 3 节。
- 伴生的 EntityID 里还有分类位和 Remote 位：`entity:"companion"` 生成在 `EntityCategoryOther`、不带 Remote 位，`entity:"companion,remote=managed"` 生成在 `EntityCategoryRemote`、带 Remote 位。这两样和 Kind 一起登记在清单里（`category_bits`、`remote`）。登记之后把字段的 tag 在两种写法之间切换，`roost generate` 与 `roost id check` 停下，清单和生成定义都不动：切换之后建出的 EntityID 与已经存下的对不上。确实要切换时运行 `roost id reassign <伴生 DAO 名>`，伴生换一个号，下一次 `roost generate` 按新的 tag 登记；旧号下的数据不迁移。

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
- `internal/registry` 中的统一注册代码。每个实体的 Kind 常量 `EntityKind<类型>` 生成在它的 `<实体>_gen_wire.go` 里，取值就是标记上的 `id=`；伴生的标记在生成定义里，号来自清单。
- `db/companion_manifest.json`：工程里全部实体身份的登记，每个实体记 Kind、分类位（`category_bits`）和 Remote 位（`remote`）。`kinds` 是伴生，`entities` 是手写实体，`retired` 是用 `roost id reassign` 换号时让出的旧号和让出它的类型。文件开头的 `notice` 是写给人看的一句话：不要手改。一个号在这三处里只出现一次，出现两次的清单是手改出来的，哪条命令都先报它。只记了 Kind 的旧清单，下一次 `roost generate` 按当前声明补上另外两样。**该文件必须纳入版本控制，切勿手工删除重算**——声明撤销后它占过的号、换号让出的旧号都永久保留，不再给别的类型，避免历史数据串号。

如果撤销某个伴生声明，重新生成会自动清理框架托管的生成文件和多余装配，同时保留 manifest 中的历史编号、手写业务代码、连接配置以及数据库中的存量数据。生成校验支持 `--dry-run`（临时副本试跑）与 `--check`（含 `configs/service/*.yaml` 自动补段一致性检查）。

清单里的号是存储身份：用它建出的 EntityID 已经写进数据库和日志。手写实体的号登记之后改不了，主实体改到伴生的号上会在核对登记时被拦下。伴生仍可能与别的声明同号的情形只剩旧版本留下的清单：只记了伴生，或伴生当初就被分到主实体的号上。这时 `roost generate` 停下指出另一处声明，清单和生成定义都不改；当前两处同号，说明不了这个号以前是谁在用。号登记在伴生名下，处理办法是改另一个声明的号（`roost id next entity` 给出空闲的号），伴生和它已有的 EntityID 不受影响。

确认要给伴生换号时，运行 `roost id reassign <伴生 DAO 名> [--kind <n>]`，再运行 `roost generate`：

- 命令把清单和生成定义里的号一起改掉，默认取 `ids.entity` 里第一个空闲的号。用旧号建出的 EntityID 不再指向这个伴生，旧号下的数据不迁移。
- 让出的旧号连同伴生的名字记进清单的 `retired`，以后不给任何类型，也不能再用这条命令挪回去。源码里别的实体写着这个号也一样：号的归属只看清单，别处写着它不等于它有了新主。
- 清单是提交点。命令先确认生成定义写得了，再整份替换清单，最后改定义；定义写不了（只读、没有权限）时什么都不改。清单写完而定义没写完时，定义上留着的是这个伴生自己让出的号，`roost id check` 会指出来，再跑同一条命令或 `roost generate` 就补完。定义上是别的号，那是手改，照旧拒绝。
- 要撤销换号，从版本控制恢复清单和生成定义。

伴生 DAO 改名（`PlayerInventory` 改成 `PlayerBag`）时，先在 `db/def` 里改名，再运行 `roost id rename PlayerInventory PlayerBag`，然后 `roost generate`。清单按 DAO 名登记，不执行这条命令的话，新名字会被当成一个新伴生另分一个号：生成、编译、启动都正常，旧号下的数据却读不到了，这一点生成器检测不了。命令保持号不变，删掉旧的生成定义；旧实体包里手写的文件要自己挪到新包。主实体改名同样用这条命令，它名下伴生记着的主实体名一起改。

让出的号、撤销声明后留下的号都不会自动交给别的类型。确认这个号下没有数据时，用 `roost id release <kind>` 放出来；还有类型声明着的号放不了。旧版本留下的清单里，伴生当初被分到了主实体一直在用的号上：给伴生换号之后，对那个号执行 `roost id release`，主实体才登记得上。

这些操作都不要靠手改清单完成，完整的规则见[标签手册第 4 节的硬性规则](../../codegen/docs/TAGS.zh-CN.md#实体身份的硬性规则)。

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
