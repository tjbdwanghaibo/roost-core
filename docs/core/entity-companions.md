# Entity 伴生

**伴生（Companion）**让两个实体共享同一个本地锁域：发给主实体的 Nest handler 可以直接取出伴生实体并修改它，发给伴生实体的 handler 也可以反向取出主实体，无需每次请求都显式声明多目标。典型场景是将 `Player` 的活动模块拆成独立的 `ActivityPlayer` 实体，既保持数据结构隔离，又避免日常 handler 全部改写成多目标签名。

主实体和伴生实体在逻辑上并未合并：它们各自拥有完整的 EntityID、独立的业务类型与 DAO，并在同一笔事务中分别参与持久化提交与回滚。
- **绑定（Attach）**：表示在当前进程内，主实体与伴生实体共享锁域，允许从任意一端直取另一端并写入。
- **解绑（Detach）**：仅撤销这条直取共享路径，既不删除实体，也不改变实体 ID。

普通的本地实体即可直接使用伴生机制，不依赖 Remote 服务。如果业务数据在 DAO 层就已经表达了固定的从属关系，建议优先采用[DAO 声明的伴生](dao-entity-relations.md)（在父 DAO 字段上标注 `entity:"companion"` 或 `entity:"companion,remote=managed"`，由生成器托管固定生命周期）。本文介绍的 `companionOf` 面向手写实体组合，保留显式创建以及运行期动态绑定与解绑的契约。

## 1. 声明伴生关系

### 使用代码生成器（推荐）

在子实体的 `//roost:entity` 注解上添加 `companionOf=Player`，运行 `roost generate`。生成器会在总 registry 的 `post` 阶段自动登记两端类型，并为子实体生成 `CreateActivityPlayerForPrincipal(access, principal.ID())` 工厂辅助函数，子包无需为注册而反向导入主包。完整标签语法见[代码生成标签手册](../../codegen/docs/TAGS.zh-CN.md)。

### 手动登记

不使用生成器时，可在应用装配阶段手动登记（时机为两种 Kind 及其工厂均已注册之后、任何实例创建之前）。泛型参数 `[P, C]` 为具体的实体指针类型，主从顺序不可互换：

```go
if err := entity.RegisterCompanionKind[*player.Player, *activity.ActivityPlayer](playerKind, activityKind); err != nil {
    return err
}
```

一个主 Kind 可以同时关联多个不同 Kind 的伴生，但每个伴生 Kind 只能归属唯一一个主 Kind。

## 2. 创建伴生实例与身份推导

生成工程直接调用 `CreateActivityPlayerForPrincipal`。手动创建时，在 `EntityCreateParam` 中传入主实体的**完整 ID**（而非裸唯一号）：

```go
// principal 是已装入同一 EntityManager 的普通本地主实体。
v, err := manager.Create(&entity.EntityCreateParam{
    IsCreate:    true,
    Kind:        activityKind,
    CompanionOf: principal.ID(),
})
```

创建时的身份校验规则如下：
- 框架从 `CompanionOf` 提取 `UniqueID`，结合伴生 Kind 调用 `BuildEntityID` 推导伴生完整 ID，不会分配新唯一号，也不会直接复制主实体的类型位或 Remote 标记位。
- 若调用方同时显式传入了 `Id` 或 `UniqueID` 且与推导结果冲突，创建直接被拒。
- 同一个 `UniqueID` 在同一伴生 Kind 下至多存在一份实例；未通过 `CompanionOf` 创建的同号独立实体不会自动成为伴生。

工具函数 `entity.CompanionID(principal.ID(), activityKind)` 和 `entity.PrincipalID(v.ID())` 只做纯数值 ID 换算，能算出 ID 并不代表对应伴生实例已经创建、处于绑定状态或当前进程持有写权。

## 3. 在 handler 中获取对端实体

只向主实体 `Player` 投递的常规 Nest handler，可直接通过 `entity.GetCompanion` 获取已绑定的伴生实体：

```go
a, err := entity.GetCompanion[*activity.ActivityPlayer]()
if errors.Is(err, entity.ErrCompanionDetached) {
    // 当前已解绑，无法直取写入；如需单独操作，请改用显式消息投递给 ActivityPlayer。
    return nil, err
}
if err != nil {
    return nil, err
}
// a 与主实体处于同一笔 handler 事务中，照常调用业务方法或 DAO setter。
```

同理，只向伴生投递的 handler 可调用 `entity.GetPrincipal[*player.Player]()` 获取主实体。

使用 getter 时需遵守以下边界：
- getter 既不会自动绑定锁域、不会触发冷加载，也不会发起跨服 RPC；出错时返回类型零值（指针为 `nil`）。
- 若不在合法的 handler 作用域内、主从方向不匹配、对端实例不存在或缺少受信声明，均返回对应错误。
- 在 `multi` 多目标 handler 中若存在多个不同业务主体，不存在唯一的“当前主体”，此时应直接使用 handler 收到的显式参数，不可调用无参 getter。
- **严禁跨作用域缓存返回的指针**：指针仅在本次 handler 执行期内有效；切勿跨 handler、goroutine、`Await` 或独立事务保存指针充当写许可，解绑不会把业务缓存的旧指针置为 `nil`。另外，绑定关系不改变持久化语义，裸 Go 字段不会自动落盘。

## 4. 动态绑定与解绑

### 在 handler 事务内切换

在主实体或伴生的单目标 handler 中调用：

```go
// 解绑
if err := entity.DetachCompanion(childID); err != nil {
    return nil, err
}
// 重新绑定（置于另一条独立的 handler 调用中）
if err := entity.AttachCompanion(childID); err != nil {
    return nil, err
}
```

返回 `nil` 仅表示当前事务已受理此次状态切换请求，**并不会立刻释放或更换锁**。在当前 handler 返回前，本段看到的锁域视图保持不变，因此无法在同一个 handler 内实现“前半段解绑、后半段绑定”的切换，也不应在持锁期间等待其他协程拿走当前锁。

切换的发布规则：
- 在可回滚事务中，如果业务报错或提交被明确拒绝，原有关系维持不变；只有事务成功提交后，变更才在新旧锁域均受保护的提交边界发布。
- 正在排队等锁的请求会复核绑定代际与确切实例，持有旧视图的请求无法混入新代际。
- `durability=pipelined` 的 handler（会在结果完全确定前提前放锁）以及已经加入对等实体组的实体，**不允许执行绑定与解绑**，会返回 `nest.ErrCompanionChangeUnsupported`。

在多目标 handler 中（例如 `multi(P, A, C)` 与 `multi(C, A, P)`），框架会按物理锁域的确定顺序加锁与校验；锁去重不会吞掉逻辑参与者，所有显式目标照常可见且分别参与持久化记录。不涉及伴生关系的普通 Kind 不会进入伴生分支。

### 在 Guard 之外立即切换

运维工具或本地装配代码若需在**任何 Guard 之外**直接切换本地伴生状态，可调用 manager 入口：

```go
if err := manager.DetachCompanion(childID); err != nil { return err }
if err := manager.AttachCompanion(childID); err != nil { return err }
```

在 Guard 内调用上述方法，或对任一端为 Remote 托管 Kind 的关系调用它们，都会返回 `entity.ErrCompanionScope`。manager 入口仍受在途 handler 提交边界约束，遇锁冲突时应按返回的错误处理，不要本地持锁自旋。

### 冷恢复与主实体离开内存

伴生的绑定与解绑关系不会单独写入业务 WAL，也不能充当跨服迁移凭证。进程冷恢复时，不能仅凭可推导的 ID 恢复写权；若上层持久化了权威的伴生关系记录，可在装配期调用 `manager.DeclareDetachedCompanion(principalID, childID)` 显式声明一对已解绑的关系，确认归属本服且实例有效后再单独执行绑定。

当主实体离开内存时，仍在内存中的已解绑伴生声明是否保留，完全取决于持久数据是否被真正删除（与 destroy reason 无关）：

| 主实体类型 | 离场操作 | 已解绑伴生声明的处理 |
| --- | --- | --- |
| 持久化 Kind | 仅卸载内存（`Destroy(..., deleteFromDB=false)`，无论 reason 为 `DestroyReasonCommon`、领域别名或 `MemoryUnload`） | **保留**。主实体从库重载后可直接调用 `AttachCompanion` |
| 持久化 Kind | 删档（`deleteFromDB=true`，含 DataEngine 删档准入后的内存收尾） | **清除**。主实体身份终结，同号新建主实体须重新声明 |
| 非持久化 Kind | 业务 `Destroy` | **清除**。无持久化数据可重载，身份随之终结 |
| 非持久化 Kind | 框架 `MemoryUnload` | **保留** |

## 5. 与 Remote 托管实体协同

只要主从两端中有任意一端是 Remote 托管 Kind，**本地锁域不能替代 Remote 写批次**。创建时必须同时指定 `CompanionOf` 与 `CompanionDetached: true`（仅声明配对身份而不授予初始联写权，生成的 `Create...ForPrincipal` 已自动按此处理）。

以“本地 `Player` + Remote 托管 `ActivityPlayer`”为例，典型流转如下：

1. **绑定**：在本服取得 `ActivityPlayer` 独占所有权后，向已解绑的 `ActivityPlayer` 投递一个单目标、可回滚、非 pipelined 的关系变更 handler，其中仅调用 `entity.AttachCompanion(childID)`。该消息必须携带覆盖此确切实例的独占写批次，提交成功后绑定生效。
2. **直写与租约保护**：绑定后，仅投递给 `Player` 的业务 handler 也能通过 `GetCompanion` 直接写 `ActivityPlayer`。框架会在取业务锁前补齐 Remote 写批次并在域锁内复核实例与租约。处于绑定状态时，试图直接切换为共享所有权或转移所有权会被拒绝。
3. **解绑与切共享**：需要切换为共享访问时，先用独立的关系变更 handler 调用 `DetachCompanion(childID)` 并等待成功；共享期间通过显式 `multi` 消息写入；切回独占后伴生默认仍处于解绑状态，需重新显式绑定。

涉及 Remote 的绑定与解绑额外约束：
- **禁止混合数据写与关系切换**：绑定与解绑消息必须确保没有任何 Remote 数据改动，将 Remote 数据修改与关系切换放进同一 handler 会返回 `nest.ErrCompanionChangeUnsupported`。
- **不隐式改变 durability**：普通 Remote 数据写照常沿用原 handler 声明的持久语义。
- **排除生来共享 Kind**：声明了 `ownership=shared` 的 Kind 无法满足独占写要求，生成期与 `RegisterCompanionKind` 均会拒绝其参与伴生。

## 6. 错误码对照与契约测试

| 错误哨兵 | 触发原因 |
| --- | --- |
| `entity.ErrCompanionDetached` | 已声明的伴生当前处于解绑状态 |
| `entity.ErrCompanionKind` | 伴生 Kind 登记非法或有歧义、ID 换算失败 |
| `entity.ErrCompanionRelation` | 关系未经授权，如创建时显式 `Id` / `UniqueID` 与主实体不匹配 |
| `entity.ErrCompanionScope` | 当前 handler 无唯一有权访问的伴生；或在 Guard 内调用 manager 入口（含 `DeclareDetachedCompanion`），或对 Remote 托管 Kind 直接调用 `manager.AttachCompanion` / `DetachCompanion` |
| `entity.ErrCompanionBusy` | 伴生锁域正忙 |
| `nest.ErrCompanionChangeUnsupported` | 当前事务无法在持锁期取得明确的本地提交结论（如 `pipelined` handler、实体处于对等实体组，或 Remote 绑定与解绑中混入了数据写） |
| `entity.ErrRemoteFenced` | 涉及 Remote 的实例已被安全熔断（fence，禁止新写入以防脑裂），不具备独占写许可 |

仓库在 [internal/companioncontract](../../internal/companioncontract/) 提供了基于真实 `EntityManager` 与 `Request`/`RequestMulti` 的契约测试，覆盖失败回滚恢复、绑定与解绑不改 ID、反向 multi 参与者保留等核心不变量，可执行以下命令复跑：

```sh
go test -race ./internal/companioncontract ./framework/entity ./framework/nest ./framework/remoteentity
```

## 已知边界

- 业务代码严禁调用 `GetMutex().TryLock()` 来探测自己是否持有实体锁——实体原生锁由框架统一接管，`TryLock()` 对业务调用始终返回 `false`。
