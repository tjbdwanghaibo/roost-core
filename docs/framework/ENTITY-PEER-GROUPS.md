# 对等实体组

**对等实体组**让几个本地实体互相改写：同组任一成员的 Nest handler 都能直接修改其他成员，不用再投一条消息。它适合人数有界、经常需要一起写的本地实体。要让两个实体在同一个事务里改数据，又不想给它们分主从，读这一篇。

组只是当前 `EntityManager` 里的一个非零 `GroupID`。没有组长，也没有组实体或组 DAO。每个成员保留原来的 EntityID、持久化文档和同步身份。

## 最短用法

下面三个片段分别运行在已注册、由 Nest 调度的 handler 里：

```go
// 1. 单目标消息投给 A：把本次显式目标 A 加入 groupID。
return nil, nest.JoinEntityGroup(groupID)

// 2. A、B 都加入后，只给 A 发消息就能修改 B；反过来也一样。
b, err := nest.GetGroupMember[*actors.Worker](bID) // 完整 EntityID，同组允许多名同类型成员
if err != nil { return nil, err }
b.AddEnergy(delta) // 用业务原有的数据修改/标脏方法；不需要锁，不再投一条消息
return nil, nil

// 3. 单目标消息投给 B：提交成功后 B 才离开。
return nil, nest.LeaveEntityGroup()
```

## 加入和离开组

每个成员都在投给自己的单目标 handler 里调用 `nest.JoinEntityGroup(groupID)` 加入。第一个加入的成员不会成为组长。

`JoinEntityGroup` 只能从未入组的状态加入，不能把实体从另一个组直接挪过来。`groupID` 为 0 或实体已在组内时，返回 `nest.ErrInvalidEntityLockGroup`。离开用 `nest.LeaveEntityGroup()`，同样在投给离开者自己的单目标 handler 里调用。实体不在组内时 Leave 也返回这个错误。

调用 Join 或 Leave 只是登记一次变更。新的组关系要等这个事务明确提交成功后才发布。`LeaveEntityGroup` 返回时，原组还没有解锁。当前 handler 看到的组视图会一直保持到它结束。下一次从 A 访问已经离组的 B，才会收到 `nil, nest.ErrGroupMemberUnavailable`。

事务结果不同，组关系的处理也不同：

| 事务结果 | 业务修改 | 组关系 | 返回 |
| --- | --- | --- | --- |
| 提交成功，发布前复核通过 | 已提交 | 发布 | 正常 |
| 事务失败 | 按原有回滚协议处理 | 不发布 | 事务的失败错误 |
| 提交结果不确定 | 沿用 Nest 的 fence | 不发布，也不把“不确定”当成功 | 提交不确定的错误 |
| 提交已确定，但发布前复核失败（例如引擎恰好被另一个 worker fence） | 照常作为已提交保留，同步照常放行，消息不重排 | 不发布 | `nest.ErrAfterCommitFailed` |

“提交已确定”也包括 `RollbackNone` 加 memory 持久化策略下已经准入的修改。

### 变更关系的前提

- handler 必须是只有一个显式目标的业务事务。
- 显式目标必须是本地实体。
- handler 的持久化策略不能是 `pipelined`，也不能带 Remote 写批次。

不满足时返回可判别的错误，见下面的错误表。遇到冲突不要在持锁的 handler 里循环等待。

### 事务外的独立请求

`NestMgr` 上还有 `RequestJoinEntityLockGroup`、`RequestLeaveEntityLockGroup`、`RequestMoveEntityLockGroup`。它们是引擎外的独立异步操作：调用返回只说明请求已被准入，修改还没有发生。在事务内请用上面的 `JoinEntityGroup` 和 `LeaveEntityGroup`。在业务事务里直接调用这几个独立请求，会返回 `nest.ErrIndependentGroupRequestInHandler`。

## 在 handler 里访问同组成员

`nest.GetGroupMember[T](id)` 按完整 EntityID 取同组成员。它只在当前 handler 的一个无歧义组视图里有效。以下情况都不返回成员，而是返回 `nest.ErrGroupMemberUnavailable`：

- 类型 `T` 与实例不匹配。
- `id` 不是本组成员。
- 实例已过期，例如已经离组、被删除或卸载。
- 在 handler 派生的子 goroutine 里调用。
- 在独立的嵌套事务里调用。

返回的实体指针只在本次 handler 里用。不要把它缓存到下一条消息、回调或别的 goroutine。Go 的业务字段不是能自动撤销的引用，缓存后框架无法再保护它。

`nest.CurrentEntityLockGroup()` 返回的作用域上的 `Get`、`Range`，以及 `nest.GroupEntityAs`，走的是同一套视图检查。

### 显式目标和多组消息

- 显式目标数组保持调用方给出的顺序和重复项。组内的隐式成员不会追加到业务参数里。
- 显式目标分属多个组的 multi 消息可以执行。但 `GetGroupMember` 没有组参数，不会替你选一个默认组，此时会拒绝。这种情况下请直接使用已经显式声明的目标。

## 框架怎样给组上锁

组锁和实体锁都由框架获取：

1. 对去重后的组锁按固定顺序 `Try`。
2. 在锁内收集成员实例，并固定它们的生命周期。
3. 按实体锁序尝试给成员加锁，并校验成员代际。
4. 任何一步拿不到，就释放已经拿到的资源。框架不会持着一个组去阻塞等待另一个组。

真正可访问的成员分别进入事务和同步。A 和 B 是两个逻辑参与者，仍各自使用已有的持久化和回滚协议。组锁不是单文档提交，也不会替数据模型补出缺失的持久化适配器。成员各自的持久化要本来就能用。

### 组锁表和广播

- 默认 `ManagerAccess` 的组锁表随 `EntityManager` 身份共享，不随 Nest 实例分裂。
- 一个实体实例只允许发布给一个 Manager。不同 Manager 里同号的实例互相独立。
- 公共广播按目标独立准入和重试。
- try-batch 里的组成员会回到完整的单目标事务。
- 组竞争不会重放一批里已经成功的广播目标。

## 实体锁由框架持有

业务代码不取实体锁。从实体构造开始，`GetMutex()` 就不是业务取锁入口，在 Nest handler 里也一样：

| 调用 | 结果 |
| --- | --- |
| `GetMutex().Lock()` | 立即 panic `entity.ErrEntityLockScope` |
| `GetMutex().Unlock()` | 立即 panic `entity.ErrEntityLockScope` |
| `GetMutex().TryLock()` | 立即返回 false |
| `GetMutex().LockWithTimeout(...)` | 立即返回 false |
| `GetMutex().LockContext(ctx)` | 返回 `entity.ErrEntityLockScope` |
| `lock.LockContext(ctx, e.GetMutex())` | context 有效时也返回 `entity.ErrEntityLockScope` |
| `GetMutex().LockId()` | 只读锁身份 |

框架没有给 handler 或实体开放一段时间的公共布尔标记。缓存 `GetMutex()` 的返回值、在同一 goroutine 里重入、加入对等组，都拿不到业务锁票。

业务层用 Nest handler、组成员 getter 和 Join/Leave，取锁放锁在底层封装里完成。同步抓快照、卸载、Remote ownership 等有各自的系统入口。它们内部拿锁，但不会把这份能力转交给 packer、hook 或业务回调。

### Guard 相关入口

`entity.GetEntityGuard()` 只查当前作用域，没有时返回 `nil`。下面这些是框架维护入口，业务不要调用：

- 创建 Guard。
- 手动 Require、Release、ReleaseAll。
- 安装伴生作用域。
- 替换事务捕获器。
- 接收任意回调的 `WithLocked`。

业务可以调用由框架完整取放锁的具体操作，但不能借 Guard 提前释放 Nest 的锁。

## 错误

| 错误 | 含义 |
| --- | --- |
| `nest.ErrGroupMemberUnavailable` | 当前没有唯一、有效的同组成员授权，或实例类型不符 |
| `nest.ErrAfterCommitFailed` | 事务已提交，但提交后的工作失败。用在这里表示修改已保留、组关系没有发布 |
| `nest.ErrInvalidEntityLockGroup` | 组号或组变更不合法，例如 Join 传 0、已在组内又 Join、不在组内却 Leave |
| `nest.ErrPeerGroupChangeUnavailable` | 当前 handler 不是单一显式目标的业务事务，或目标、提交协议不支持变更（含 `pipelined`、Remote 写批次） |
| `nest.ErrPeerGroupChangeBusy` | 组变更预留冲突。框架不会自动重放业务 handler |
| `nest.ErrPeerGroupUnsupported` | 这个对等组不能安全组成事务，例如含 Remote 或已绑定的伴生域 |
| `nest.ErrIndependentGroupRequestInHandler` | 在业务事务里调用了 `RequestJoinEntityLockGroup` 等事务外请求，应改用 `JoinEntityGroup` / `LeaveEntityGroup` |
| `entity.ErrEntityLockScope` | 业务代码试图通过 `GetMutex()` 操作实体锁 |

## 限制

- 成员关系只在内存里有效。实体被删除、卸载或服务重启后，由业务根据自己的可信信息重新加入，框架不会根据可推导的 ID 恢复写权。
- 只支持本地成员。Remote 实体和已合上锁域的伴生实体不会成为隐式组成员，不能借组访问绕过 Remote 的所有权或写批次。
- 组越大，每条消息的准备和快照成本越高。不要把整张地图塞进一个组。
- 第三方自己创建、自己保留的原始 `lock.Mutex` 无法靠 Go 包装器撤销。不要把自定义锁提供者或框架内部代码当作隔离不受信业务插件的边界。
- [伴生实体](ENTITY-COMPANIONS.md)是有主从方向的另一套协议。不要为对等组派生主从 ID。
