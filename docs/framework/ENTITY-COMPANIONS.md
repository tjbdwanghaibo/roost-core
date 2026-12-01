# Entity 伴生

**伴生**让两个实体共用一个本地锁域：发给主实体的 handler 可以直接拿到伴生实体并写它，反过来也一样，不用每次都显式传两个目标。典型例子是一个 `Player` 带一个 `ActivityPlayer`。当你想把一块业务数据拆成独立实体，又不想让日常 handler 都改成多目标时，读这篇。

两个实体并没有合并。它们各有完整 ID、业务类型和 DAO，各自参与提交与回滚。**合上**表示同一进程里当前可以从主实体直取伴生，或反向直取主实体。**脱开**只撤销这条直取路径，不删除实体，也不改变 ID。普通本地实体就能用，不需要安装 Remote 服务。

如果 DAO 已经表达了从属关系，优先用 [DAO 声明的伴生](DAO-ENTITY-RELATIONS.md)：在父 DAO 的 `Inventory *PlayerInventory` 字段上写 `entity:"companion"` 或 `entity:"companion,remote=managed"`。生成器会生成子实体、稳定的 Kind 和注册，生命周期由正式的创建链路和 Nest 准备链路负责，业务不用逐个 Create / Attach。这种声明是固定组合，不能用业务的 Attach / Detach 改写。本页讲的 `companionOf` 是手写实体的组合方式，保留显式创建和可以合上、脱开的契约。

最短用法：在子实体的 `//roost:entity` 标记上加 `companionOf=Player`，运行 `roost generate`，然后在 handler 里取：

```go
a, err := entity.GetCompanion[*activity.ActivityPlayer]()
if err != nil { return nil, err }
```

## 声明伴生关系

### 用生成器

在子实体原有的 `//roost:entity` 标记上加 `companionOf=Player`，运行 `roost generate`。生成器会在总 registry 的 `post` 阶段登记两端类型，并为子实体生成 `CreateActivityPlayerForPrincipal(access, principal.ID())`。子包不需要为了注册反向导入主包。标记的完整规则见 [entity 标记与创建示例](../../codegen/docs/TAGS.zh-CN.md)。

### 手动登记

不用生成器时，在应用装配处登记关系。时机是两种 kind 和它们的工厂都已登记之后、创建任何实例之前。`P` 和 `C` 是具体的实体指针类型，两个 kind 的顺序不能互换：

```go
if err := entity.RegisterCompanionKind[*player.Player, *activity.ActivityPlayer](playerKind, activityKind); err != nil {
    return err
}
```

一个主 kind 可以有多个不同 kind 的伴生。一个伴生 kind 只能对应一个主 kind。

## 创建伴生实例

生成工程直接调 `CreateActivityPlayerForPrincipal`。手动创建时，在 `EntityCreateParam` 里填 `CompanionOf`：

```go
// principal 是已装入同一个 EntityManager 的普通本地主实体。
v, err := manager.Create(&entity.EntityCreateParam{
    IsCreate: true, Kind: activityKind, CompanionOf: principal.ID(),
})
```

`CompanionOf` 要填主实体的**完整 ID**，不是玩家裸号。创建时的规则：

- 从 `CompanionOf` 取出 `UniqueID`，按目标 kind 调 `BuildEntityID` 得到伴生 ID。
- 不分配新的唯一号，也不从主实体复制类型位或 Remote 位。
- 显式填写的 `Id` 或 `UniqueID` 和推导结果冲突时，创建被拒绝。
- 一个唯一号在同一个伴生 kind 下只有一份实例。
- 同号但不是这样创建的独立实体，不会自动变成伴生。

`entity.CompanionID(principal.ID(), activityKind)` 和 `entity.PrincipalID(v.ID())` 只做 ID 换算。能算出 ID，不说明这个伴生被创建过、已经合上，或者你有写权。

## 在 handler 里取对方

只向 `Player` 投递的普通 Nest handler，用 `GetCompanion` 取伴生，不需要额外传 `ActivityPlayer`：

```go
a, err := entity.GetCompanion[*activity.ActivityPlayer]()
if errors.Is(err, entity.ErrCompanionDetached) {
    // 已脱开，这里没有可写的 a。需要单独写它时，用原来的显式消息。
    return nil, err
}
if err != nil { return nil, err }
// a 在本次 handler 的事务边界里，照常调用业务或生成的 DAO setter。
```

只向伴生投递时，用 `entity.GetPrincipal[*player.Player]()` 取主实体。

getter 的行为：

- 不会自动入组，不会装载冷数据，也不会变成跨服 RPC。
- 出错时返回类型的零值，上面的指针就是 `nil`。
- 没有合法的 handler 作用域、关系或方向不对、实例不存在、没有受信声明，都会返回错误。
- `multi` 可以显式传双方。但如果有多个不同的业务目标，就没有唯一的“当前主体”。这时用 handler 收到的显式参数，不要用无参 getter。

拿到的对象只在本次 handler 里有效。合上关系也不改变事务语义：仍按 handler 的 rollback 和 durability 策略使用正常 DAO，裸 Go 字段不会自动变成持久记录。

## 脱开与重新合上

在主实体或伴生的 handler 里调用：

```go
// 脱开
if err := entity.DetachCompanion(childID); err != nil { return nil, err }
// 重新合上（放在另一个 handler 里）
if err := entity.AttachCompanion(childID); err != nil { return nil, err }
```

返回 `nil` 表示本次执行受理了这次变更，并不是立刻交出一把锁。当前 handler 看到的视图保持不变，所以不能拿它在同一个 handler 里做“前半段独立、后半段合上”的切换。

变更什么时候生效：

- 可回滚的事务里，业务报错或提交被明确拒绝时，关系不变。提交成功后，变化才在新旧锁域都受保护的边界发布。
- 正在排队取锁的一方会核对绑定代际和确切实例。读的是旧视图，就不能直接进入新代际。
- pipelined handler 里不能做合分，会返回 `nest.ErrCompanionChangeUnsupported`。这种提交模型会在结果确定前交出锁。
- 已经加入传统组锁的实体，同样不能做合分。

### 多目标 handler 里的锁

`multi(P,A,C)` 和 `multi(C,A,P)` 都按实际的物理锁域顺序取锁并验证。锁去重不会让逻辑参与者消失：三个目标都可见，两个实体的修改仍是两份记录。原来显式传统组锁的限制，不会因为用了伴生而放开。没有伴生关系的普通 kind 不会进入伴生的处理分支。

### 在 handler 之外切换

本地运维或装配代码需要在**任何 Guard 之外**立即切换时，用 manager 上的入口：

```go
// 立即脱开
if err := manager.DetachCompanion(childID); err != nil { return err }
// 或者立即合上
if err := manager.AttachCompanion(childID); err != nil { return err }
```

在 Guard 里调用会返回 `entity.ErrCompanionScope`。任一端是 Remote 托管的 kind 时，这两个入口也会拒绝。manager 入口绕不过在途 handler 的提交边界。生命周期变更期间遇到锁冲突，按返回的错误处理，不要本地持锁自旋。

### 冷恢复

关系变更不会写成独立的业务 WAL，也不能当跨服迁移凭据。冷恢复时，光凭能推导出的 ID 不能恢复写权。上层如果有权威的关系记录，可以在装配时用 `manager.DeclareDetachedCompanion(principalID, childID)` 显式声明一对已脱开的关系。确认它属于本服、当前实例有效之后，再单独合上。进程之间、实体重建和故障续做，仍由原来的持久生命周期策略负责。

## 主实体离开内存

主实体离开内存时，仍在内存里的已脱开伴生要不要保留声明，只看持久数据有没有真的删除，和 destroy reason 无关：

| 主实体 | 操作 | 已脱开伴生的声明 |
| --- | --- | --- |
| 持久 kind | `Destroy(..., deleteFromDB=false)`，不论 reason 是 `DestroyReasonCommon`、领域别名还是框架的 `MemoryUnload` | 保留。主实体从库重新载入后可以直接 `AttachCompanion` |
| 持久 kind | 删档：`deleteFromDB=true`，包括 DataEngine 事务里删档准入后的内存收尾 | 清除。主实体身份结束，同号新建的主实体要重新显式声明 |
| 不落库的 kind | 业务 `Destroy` | 清除。没有可重新载入的数据，身份就此结束 |
| 不落库的 kind | 框架 `MemoryUnload` | 保留 |

## 和 Remote 一起用

上面的基础用法不需要 Remote。但只要涉及 Remote，**本地锁不能代替 Remote 的写批次**。

任一端是托管 Remote 时，创建时填 `CompanionOf` 并加 `CompanionDetached: true`。这样只声明成对的身份，不直接授权联写。生成工程的 `Create…ForPrincipal` 会自动这么做。

以本地 `Player` 加 Remote `ActivityPlayer` 为例：

1. 在本服取得 `ActivityPlayer` 的独占所有权。向已脱开的 `ActivityPlayer` 投递一个单目标、可回滚、非 pipelined 的关系变更 handler，里面只调用 `entity.AttachCompanion(childID)`。这条消息必须带覆盖这个确切实例的独占写批次，本机对象字段不能当权威证明。关系从提交成功的边界起生效。
2. 之后只投递给 `Player` 的活动 handler 也能用 getter 写 `ActivityPlayer`。框架会在取业务锁之前补齐必要的 Remote 写批次，并在域锁内重新验证实例和租约。已合上时直接切共享或转移所有权，会被拒绝。
3. 要切成共享，先用单独的关系变更 handler 调 `DetachCompanion(childID)`，等它成功。共享期间，B 用原来的 `Castle + ActivityPlayer` 显式 multi 写，A 不能凭伴生身份直接写。回到 A 并退出共享后，关系仍是脱开的。要重新取得独占写许可，再显式 Attach。

涉及 Remote 的合分有额外要求：

- 这一批必须能明确确认**没有 Remote 数据变更**。修改 Remote 数据和切换关系不能放进同一个 handler，否则返回 `nest.ErrCompanionChangeUnsupported`。
- 合分不会暗中改变 durability。普通业务的 Remote 数据写仍按原来的事务语义提交。
- 生来 `ownership=shared` 的 kind 不满足独占要求，不能参与伴生。生成期和 `RegisterCompanionKind` 都会拒绝。

这些要求只针对 Remote。普通本地实体不需要写许可，也不需要 Remote 注册。

## 错误

| 错误 | 什么时候出现 |
| --- | --- |
| `entity.ErrCompanionDetached` | 声明过的伴生当前是脱开的 |
| `entity.ErrCompanionKind` | 伴生 kind 无效或有歧义，例如登记不合法、ID 换算失败 |
| `entity.ErrCompanionRelation` | 关系没有授权，例如创建时 `Id` / `UniqueID` 和主实体不匹配 |
| `entity.ErrCompanionScope` | 当前 handler 里没有唯一、有权访问的伴生。在 Guard 里调 manager 上的入口（含 `DeclareDetachedCompanion`），或对任一端是 Remote 托管 kind 的关系调 `manager.AttachCompanion` / `manager.DetachCompanion`，也返回它 |
| `entity.ErrCompanionBusy` | 伴生锁域正忙 |
| `nest.ErrCompanionChangeUnsupported` | 本次事务不能在持锁时得到明确的本地提交结论，例如 pipelined handler、实体在传统组锁里、Remote 合分没有满足条件 |
| `entity.ErrRemoteFenced` | 涉及 Remote 的实例没有独占写许可 |

## 跑契约测试

[契约用例](../../internal/companioncontract/)用普通本地主从、真实的 `EntityManager`、`Request` / `RequestMulti`，以及可以明确接受或拒绝的测试提交器。它覆盖：失败时恢复双方数据和原关系，成功才脱开；合上与否都不改变成员 ID；反向 multi 保留全部参与者并能完成。

```sh
go test -race ./internal/companioncontract ./framework/entity ./framework/nest ./framework/remoteentity
```

## 限制

- getter 返回的指针只在本次 handler 里有效。跨 handler、goroutine、Await 或独立事务保存它当写许可是错的：解绑时 Go 不会把你保存的指针变成 `nil`。出了作用域就重新入场、重新取。
- `AttachCompanion` / `DetachCompanion` 返回 `nil` 后，当前 handler 的视图不变。不要在持锁的 handler 里等待另一个操作把自己的锁拿走。
- 关系变更不是业务 WAL，冷恢复不能只凭推导出的 ID 恢复写权，要靠上层的权威记录和 `DeclareDetachedCompanion`。
- pipelined handler 和已加入传统组锁的实体不能做合分。
- 涉及 Remote 时，修改 Remote 数据和切换关系不能放进同一个 handler。`ownership=shared` 的 kind 不能参与伴生。
- 业务代码里直接调 `GetMutex().TryLock()` 总是失败，不能拿它判断自己是否持有锁。
