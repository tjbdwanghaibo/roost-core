# 对等实体组

**对等实体组（Peer Group）**允许同进程的多个本地实体互相修改：同组任意一名成员的 Nest handler 都可以直接取出组内其他成员并写入，无需额外投递消息。它适合成员数量有界、频繁需要跨实体原子协作、且彼此不存在主从从属关系的场景（若有明确主从关系，请改用[Entity 伴生](entity-companions.md)）。

对等实体组在当前 `EntityManager` 内仅表现为非零的 `GroupID`——既没有“组长”概念，也不额外创建组实体或组 DAO。每名成员依然保留原本的 EntityID、持久化文档与同步身份。

## 1. 基本用法

以下三段代码分别运行在已注册、由 Nest 调度的单目标业务 handler 中：

```go
// 1. 向成员 A 投递单目标消息，将其加入 groupID。
return nil, nest.JoinEntityGroup(groupID)

// 2. A、B 均加入后，只给 A 发消息即可按完整 EntityID 直接取出并修改 B（反向亦然）。
b, err := nest.GetGroupMember[*actors.Worker](bID) // 同组允许存在多名同类型成员
if err != nil {
    return nil, err
}
b.AddEnergy(delta) // 调用常规业务方法或 DAO setter，无需手动加锁
return nil, nil

// 3. 向成员 B 投递单目标消息，事务提交成功后 B 离开该组。
return nil, nest.LeaveEntityGroup()
```

## 2. 事务内加入与离开组

### 推荐方式：`JoinEntityGroup` 与 `LeaveEntityGroup`

成员在投递给自身的**单一显式本地目标**业务 handler 中，通过 `nest.JoinEntityGroup(groupID)` 加入组，或通过 `nest.LeaveEntityGroup()` 离组：
- `JoinEntityGroup` 只能从未入组状态加入（不能直接把实体从一个组挪到另一个组）；传入 `groupID == 0` 或实体已在组内时返回 `nest.ErrInvalidEntityLockGroup`。
- 实体不在组内时调用 `LeaveEntityGroup` 同样返回 `nest.ErrInvalidEntityLockGroup`。
- 执行前提：handler 必须是单一显式本地目标的业务事务，且不能使用 `durability=pipelined`，也不能携带 Remote 写批次，否则返回 `nest.ErrPeerGroupChangeUnavailable`。

调用 `JoinEntityGroup` / `LeaveEntityGroup` 只是向当前事务暂存一次变更，**新组关系在事务确定提交并通过发布前复核之后才会真正生效**。在当前 handler 返回前，已持有的组视图与锁不会提前变化；直到下一条消息访问已离组的成员时，才会收到 `nest.ErrGroupMemberUnavailable`。

不同事务结局对应的组关系行为如下：

| 事务结果 | 业务数据改动 | 组关系 | 返回给调用方 |
| --- | --- | --- | --- |
| 提交成功且发布前复核通过 | 已提交 | 发布新组关系 | 正常返回 |
| 业务失败或提交被拒 | 按回滚策略撤销 | 不发布 | 事务失败错误 |
| 提交结果不确定 | 沿用 Nest 安全熔断（fence，禁止新写入以防脑裂） | 不发布 | `ErrCommitIndeterminate` 等不确定错误 |
| 提交已确定，但发布前复核失败（例如引擎恰巧被其他 worker 安全熔断） | 照常保留已提交状态、放行同步，不重排 | 不发布 | `nest.ErrAfterCommitFailed` |

注：“提交已确定”同样包含 `RollbackNone` + `memory` 策略下已准入的内存修改。

## 3. 事务外独立迁移请求与旧兼容路径

除事务内变更外，`NestMgr` 还提供了三个事务外独立异步请求入口（定义在 [group_transition.go](../../framework/nest/group_transition.go)）：
- `RequestJoinEntityLockGroup(entityID, groupID, opts...)`
- `RequestLeaveEntityLockGroup(entityID, opts...)`
- `RequestMoveEntityLockGroup(entityID, groupID, opts...)`

### 独立异步语义

在业务事务之外调用它们时，请求会先在目标实体上登记待定迁移标记（此后发往该实体的普通消息以 `ErrEntityGroupTransitionPending` 自动延时重排），再派发一条内部迁移消息：
- 调用返回 `nil` 仅表示迁移消息已入队，尚未真正生效。
- 迁移执行时按固定顺序 `TryLock` 涉及的组锁（Join 兼容旧逻辑会同时锁住原组和目标组，Leave 锁当前组，Move 锁源组与目标组）及实体锁，并校验实体仍为发起时的那份实例（同 ID 重建的实体不会接管旧异步迁移请求）。
- 取锁忙或组代际变化时，框架会延时重发（间隔 `5ms`，上限 `400` 次或总锁等待截止 `2s`）；耗尽后撤销待定标记并返回 `nest.ErrLockTimeout`。

### 事务内的兼容路径（`GroupTransitionWithContinuation`）

在业务事务内**原则上禁止**调用上述三个 `Request*` 入口，常规误用会直接返回 `nest.ErrIndependentGroupRequestInHandler`。

为了兼容历史代码中“先切组再续行执行另一个 handler”的写法，框架保留了一条受控兼容路径：如果在业务事务内调用 `RequestJoin/Leave/MoveEntityLockGroup` 且同时满足以下全部条件：
1. 传入了 `nest.GroupTransitionWithContinuation(name, params)` 且续行 handler 名非空；
2. 当前派发消息属于同一个 `NestMgr` 引擎且带有回复通道（`RetChan != nil`）；
3. 当前消息的单一显式主体与 `entityID` 一致，且未登记 `nest.Await`；

框架不会将其作为独立异步请求提前改写迁移状态，而是通过 `stagePeerGroupTransition` 将该次 Join / Leave / Move 暂存到当前事务上。只有当当前事务确定提交并成功发布新组关系后，框架才将原消息的回复通道转交给续行 handler 派发；若当前事务失败或被拒绝，回复通道绝不转交，调用方直接收到事务错误。

## 4. 在 handler 中访问同组成员

在 handler 内通过 `nest.GetGroupMember[T](id)` 按完整 EntityID 获取同组成员（`nest.CurrentEntityLockGroup()` 的 `Get`/`Range` 及 `nest.GroupEntityAs` 共用同一套视图校验）。以下任一情况均返回 `nest.ErrGroupMemberUnavailable`：
- 泛型类型 `T` 与目标实体实际类型不符；
- `id` 不属于当前组；
- 目标实例已失效（已离组、卸载或删除）；
- 在 handler 派生的子 goroutine 或嵌套独立事务中调用；
- 多目标消息的显式目标跨越了多个不同的组（此时不存在唯一默认组，请直接使用 handler 的显式目标参数）。

返回的实体指针仅限本次 handler 使用，切勿跨消息、回调或协程缓存。此外，多目标消息的显式目标数组仍保留调用方传入的顺序与重复项，组内隐式成员不会自动追加到业务参数列表中。

## 5. 框架加锁策略与原生锁隔离

### 组锁与实体锁获取顺序

框架在派发阶段负责全部组锁与实体锁的协同获取：
1. 对去重后的目标组 ID 按升序依次 `TryLock` 组锁；
2. 持组锁期间枚举全部组成员并增加生命周期引用计数；
3. 按全局实体锁序尝试为所有成员加锁并复核组代际与伴生代际；
4. 任一步骤竞争失败即立刻逆序释放全部已持锁（绝不持有一个组锁阻塞等待另一个组锁），普通消息按 `5ms + [0, 5ms)` 随机抖动延时重排（最多 `400` 次）。

进入事务的每个成员仍是独立的逻辑参与者，各自走标准 DAO 回滚、持久化与同步协议——对等组不是单文档合并存储。默认 `ManagerAccess` 的组锁表随 `EntityManager` 共享（不因多 Nest 实例分裂）；公共广播按目标独立准入，且 `try-batch` 遇到组成员时会自动退化回完整的单目标事务。

### 原生 `GetMutex()` 的业务隔离

从实体构造起，原生实体锁完全由框架持有，业务代码无权直接操作 `GetMutex()`：

| 调用方式 | 行为 |
| --- | --- |
| `GetMutex().Lock()` / `Unlock()` | 立即 panic `entity.ErrEntityLockScope` |
| `GetMutex().TryLock()` / `LockWithTimeout(...)` | 立即返回 `false` |
| `GetMutex().LockContext(ctx)` / `lock.LockContext(ctx, e.GetMutex())` | 返回 `entity.ErrEntityLockScope` |
| `GetMutex().LockId()` | 允许只读查询锁身份 |

同样，`entity.GetEntityGuard()` 仅用于查询当前作用域（无作用域时返回 `nil`），业务代码不得尝试手动构造 Guard、调用 `Require`/`Release` 或借 Guard 提前释放 Nest 持有的锁。

## 6. 错误码完整对照表

对照 [group_transition.go](../../framework/nest/group_transition.go)、[peer_group_change.go](../../framework/nest/peer_group_change.go) 与 [group_lock.go](../../framework/nest/group_lock.go) 核对后的全部错误哨兵：

| 错误哨兵 | 含义与常见触发场景 |
| --- | --- |
| `nest.ErrGroupMemberUnavailable` | 当前作用域无唯一有效的同组成员授权、成员不在此组、实例失效或类型 `T` 不匹配 |
| `nest.ErrInvalidEntityLockGroup` | 组号或状态迁移非法：Join/Move 传入 `groupID == 0`、事务内已在组内又 Join、不在组内却 Leave、Move 源/目标组相同或为空、或在无回复通道的上下文绑定续行 |
| `nest.ErrPeerGroupChangeUnavailable` | 当前 handler 不是单一显式本地目标的业务事务，或使用了 `pipelined`、带 Remote 写批次、Guard/上下文不匹配 |
| `nest.ErrPeerGroupChangeBusy` | 组变更预留冲突：同一事务重复暂存变更、目标组锁 `TryLock` 忙、实体已有并发预留或待定迁移（框架不自动重放业务 handler） |
| `nest.ErrPeerGroupUnsupported` | 目标不满足对等组成员资格（常包裹 `entity.ErrEntityGroupDomain`），例如 Remote 实体、已绑定（Attached）或正在变更中的伴生域、或 getter 缺少组索引 |
| `nest.ErrIndependentGroupRequestInHandler` | 在业务事务内调用了不满足兼容续行条件的 `RequestJoin/Leave/MoveEntityLockGroup`，或与 `nest.Await` 混用；应改用 `JoinEntityGroup` / `LeaveEntityGroup` |
| `nest.ErrAfterCommitFailed` | 事务数据已提交，但发布组关系前的复核失败（如恰好触发 `ErrNestFenced`）；业务改动保留，组关系未发布 |
| `nest.ErrEntityGroupTransitionPending` | 实体已有待定迁移（拒绝新的独立迁移请求，或触发普通消息延时重排），或执行迁移时发现迁移状态已过期 |
| `nest.ErrEntityGroupTransitionScheduled` | 迁移执行期间锁忙或组变化，已延时重发迁移消息的内部调度哨兵（不向续行报失败，在兼容续行路径中会被吸收） |
| `nest.ErrEntityLockGroupChanged` | 普通消息取锁前后实体所属组或代际发生变化，由框架自动延时重排 |
| `nest.ErrLockTimeout` | 独立迁移重试达到 `400` 次或超过 `2s` 截止时间（撤销待定标记后返回），或普通消息重排耗尽上限 |
| `nest.ErrEntityNotFound` | 迁移目标实体不存在、引用失效（`Touch()` 失败）或同 ID 实例已被替换 |
| `nest.ErrNestStopped` | Nest 引擎、派发器或 getter 未就绪或已停机 |
| `entity.ErrEntityLockScope` | 业务代码试图通过 `GetMutex()` 直接操作实体原生锁 |

## 已知边界

- **仅内存态有效**：成员分组关系不落盘；实体删除、卸载或服务重启后，必须由业务根据自身的权威持久化状态重新加入组，框架不会凭 ID 推导恢复分组。
- **仅限纯本地非绑定实体**：Remote 托管实体以及处于绑定（Attached）状态的伴生实体不能作为隐式对等组成员，以防绕过 Remote 所有权校验或伴生锁域规则。
- **控制组规模**：每条发往组内成员的消息都需要锁定并准备全部组成员，组越大准备与快照开销越高，切勿把整张地图或全服实体塞进同一个对等组。
- **信任边界**：原生锁包装器无法回收第三方代码自行构造并私藏的裸 `lock.Mutex`，不要把自定义锁提供者当作隔离不受信插件的安全边界。
