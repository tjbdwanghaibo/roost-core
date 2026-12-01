package entity

import (
	"context"
	"errors"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
	flog "github.com/tjbdwanghaibo/roost-core/infra/observe/log"
)

// Create 构建并发布实体，在短作用域 Guard 释放之前持有它的锁。之后的修改必须经 Nest 进入。
//
// 新建（param.IsCreate）的去向按“谁来提交”决定，新建的持久实体总由一笔持久事务捕获、在它提交时写齐每个 DAO
// （维护者 2026-10-30：新建实体本身就要落库，与有没有改持久字段无关）：
//   - 当前 Guard 作用域绑定了 CreatedEntityCapturer（Nest handler 内，含 handler 里的 RunDetachedTransaction /
//     RunIsolatedTransaction）：就是 handler 内创建，沿用当前作用域走 CreateInScope，锁随 handler 的 Guard 释放。
//     事务 handler 与 Cast 一样进入同一提交边界，回滚 / 拒绝时撤销发布（生成 Lifecycle 的 Create / GetOrCreate
//     都经过这里）；memory 快路径 handler 拒绝新建持久实体（没有提交点）。取锁按 Cast 的锁序，冲突时返回可重试错误，
//     见 CreateInScope。
//   - 没有捕获者、kind 落库且已注册 CreateAdmitter（DataEngine 已启动）：交给准入门，它起一笔 strict 事务新建并提交，
//     提交被接受后才返回。会等待 WAL，业务 worker 上调用返回 fctx.ErrBlockingInBusinessWorker。
//   - 其余（非持久 kind、Remote 托管 kind、没有 DataEngine）：短作用域立即发布，不落库。
//
// 加载已持久的实体（IsCreate=false，Repository 聚合加载）保持短作用域立即发布的原语义。
func (m *EntityManager) Create(param *EntityCreateParam) (IThreadSafeEntity, error) {
	if m == nil {
		return nil, ErrEntityNotManaged
	}
	if param != nil && param.IsCreate {
		if scope := CurrentGuardScope(); scope != nil && scope.guard != nil && scope.guard.createdCapturer != nil {
			return m.CreateInScope(scope, param)
		}
		if admitter := m.persistentCreateAdmitter(param.Kind); admitter != nil {
			return admitter(context.Background(), func(scope *GuardScope) (IThreadSafeEntity, error) {
				return m.CreateInScope(scope, param)
			})
		}
	}
	var result IThreadSafeEntity
	err := WithGuardScope(entitypermit.System(), "entity_create", func(scope *GuardScope) error {
		value, err := m.CreateInScope(scope, param)
		if err != nil {
			return err
		}
		result = value
		return nil
	})
	return result, err
}

// CreatedEntityCapturer 接收 Nest handler 内由 CreateInScope 新建的实体。
// 持锁执行器（Nest）在业务调用期间把它绑定到 Guard 上：事务 handler 让新实体与动态 Cast 一样进入
// 回滚与持久化边界，memory 快路径 handler 只借它表明“新实体随本 handler 的 Guard 持锁”。
//
// CaptureCreatedEntity：revoke 撤销这次发布，事务在回滚 / 明确拒绝时调用；重复调用无副作用。
// 返回错误时 CreateInScope 立即撤销发布并把错误交给业务；Nest 事务同时记下这次失败，handler 结束时即使业务吞掉
// 错误也整条回滚（与 CreatedEntityLockBusy 同类）。
//
// CreatedEntityLockBusy：按锁序不能等待的新实体锁被其他持有者占用，或同 ID 的上一个实例仍在撤销 / 销毁收尾、
// TryAdd 撞上 removing 标记（同样是持有者尚未交还的暂时状态；本 Guard 自己撤销、收尾挂在本 Guard 上的同 ID 除外，
// 那是确定失败，CreateInScope 直接返回 ErrEntityRemoved）。返回交给业务的错误：可回滚的 Nest 事务给可重试的锁超时类
// 错误，并据此在 handler 结束时整条回滚并重新准入；不能回滚的 handler（memory 快路径）给不可自动重排的冲突错误，
// 消息不重排。
//
// BeginCreatedEntityBuild：CreateInScope 在构建之前调用，取得这次新建的撤销入口 abandon（没有可撤销的事务时为 nil）。
// 新建在交给 CaptureCreatedEntity 之前失败（builder / 组件 Init / OnInitFinish 返回错误、取锁冲突、TryAdd 发布失败）时，
// CreateInScope 以这次构建的 DAO（EntityCreateParam.Dao）和失败原因调用它。构建已经开始，组件 Init、OnInitFinish
// 可能已用这些 DAO 登记了持久修改；实体没有发布，这些登记不能随外层事务提交——失败的新建不能留下持久写，即使业务
// 吞掉错误继续执行。abandon 从事务撤销它们；构建期间还留下了这些 DAO 以外、不能逐项撤销的持久登记时返回错误（须仍
// 满足 errors.Is(cause)），CreateInScope 把它交给业务，事务同时记下失败并在结束时整条回滚。
type CreatedEntityCapturer interface {
	CaptureCreatedEntity(created IThreadSafeEntity, revoke func()) error
	CreatedEntityLockBusy(id int64) error
	BeginCreatedEntityBuild() (abandon func(daos map[string]DaoInterface, cause error) error)
}

// CreateInScope 构建实体，在已有的 Guard 作用域内取得它的锁，然后才发布。这个顺序保证新实体可见之前创建者已持有锁。
//
// scope 属于正在执行的 Nest handler 时（Guard 上绑定了 CreatedEntityCapturer），新实体随事务
// 提交：先交给事务捕获回滚与持久化参与者，再加入当前 SyncMutation，Sync 在提交确认前不外发；
// 事务回滚或被拒绝时撤销发布（见 revokeCreated）。取锁遵循与 Cast 相同的锁序（见 lockCreated）：
// 不能有序等待时只 try-lock，被占用返回 capturer 给出的可重试错误，不发布、不持锁。
// 其余作用域（Create 自建的短作用域、Nest 之外的 WithGuardScope）保持等待取锁、立即发布的原语义；但注册了
// CreateAdmitter（DataEngine 已启动）时，这类没有事务捕获的作用域不能新建持久 kind（没有提交点，新实体只会活在
// 内存里），返回 ErrPersistentCreateOutsideTransaction，改用 Create。
//
// 交给事务捕获之前的每个失败出口（构建、取锁、发布）都经 abandonCreated：撤销构建期间以新实体 DAO 登记的持久修改，
// 见 CreatedEntityCapturer.BeginCreatedEntityBuild。
//
// 发布失败（TryAdd 报 ErrEntityExists / ErrEntityRemoved）时归还本次取得的锁：同一作用域随后按同 ID
// 重试（生成 GetOrCreate）会新建实例，若锁仍以旧实例记在 Guard 上，新实例会在未加锁的情况下发布。
// Nest handler 内的 ErrEntityRemoved（同 ID 的上一个实例撤销 / 销毁收尾未完）改由 capturer 给冲突错误；
// 撤销是本 Guard 自己做的（收尾要等本 handler 释放）时保留 ErrEntityRemoved，确定失败、不重排。
func (m *EntityManager) CreateInScope(scope *GuardScope, param *EntityCreateParam) (IThreadSafeEntity, error) {
	if m == nil {
		return nil, ErrEntityNotManaged
	}
	if scope == nil || scope.guard == nil {
		return nil, fmt.Errorf("entity guard scope is required")
	}
	if param != nil && param.IsCreate && scope.guard.createdCapturer == nil && m.persistentCreateAdmitter(param.Kind) != nil {
		// 没有事务捕获就没有提交点：新实体只会活在内存里。Create 会改走 CreateAdmitter。
		return nil, fmt.Errorf("%w: kind %d in guard scope %q", ErrPersistentCreateOutsideTransaction, param.Kind, scope.Name())
	}
	guard := scope.guard
	capturer := guard.createdCapturer
	var abandon func(map[string]DaoInterface, error) error
	if capturer != nil {
		abandon = capturer.BeginCreatedEntityBuild()
	}
	value, err := m.build(param)
	if err != nil {
		return nil, abandonCreated(abandon, param, err)
	}
	lockedNow := !guard.GuardedEntity(value)
	if err := guard.lockCreated(value, capturer); err != nil {
		return nil, abandonCreated(abandon, param, err)
	}
	if err := m.tryAdd(value, param); err != nil {
		if lockedNow {
			guard.ReleaseEntityInstance(entitypermit.System(), value)
		}
		if capturer != nil && errors.Is(err, ErrEntityRemoved) && guard.revokedInThisGuard(m, value.ID()) {
			// removing 是本 handler 自己留下的——同一 Guard 上较早在同一个 Manager 上撤销了同 ID 的新建（例如嵌套
			// RunIsolatedTransaction 新建后回滚），收尾挂在本 Guard 的 post-release 上，要等整个 handler 释放才执行。
			// 在这个 handler 里它不会结束，是确定失败：原样保留 ErrEntityRemoved，不给冲突 / 锁超时哨兵，否则可回滚事务
			// 每次重排都重现同一冲突，空转到重排上限。
			return nil, abandonCreated(abandon, param, fmt.Errorf("%w; entity %d was created and then revoked earlier in this handler, and its revoke finishes only when the handler releases its locks, so the same id cannot be created again in this handler", err, value.ID()))
		}
		if capturer != nil && errors.Is(err, ErrEntityRemoved) {
			// 同 ID 的上一个实例正在撤销（revokeCreated）或销毁收尾——锁已释放、removing 标记要等持有者的 post-release
			// 跑完才清除。这是另一个持有者尚未交还的暂时状态，与按锁序不能等待的锁冲突同类：交给 capturer 给出冲突错误
			// （可回滚事务整条回滚后重新准入；不能回滚的 handler 不重排）。ErrEntityRemoved 不属于可重排类别，原样返回会让
			// 交叉创建的冲突方把它当最终错误回复。不在业务 worker 上等待收尾；Nest 之外（capturer 为 nil）仍返回
			// ErrEntityRemoved，生成 GetOrCreate 自行有界重试。
			return nil, abandonCreated(abandon, param, fmt.Errorf("%w; previous instance of entity %d is still being removed", capturer.CreatedEntityLockBusy(value.ID()), value.ID()))
		}
		return nil, abandonCreated(abandon, param, err)
	}
	if capturer != nil {
		revoke := m.createdRevoker(guard, value)
		if err := capturer.CaptureCreatedEntity(value, revoke); err != nil {
			revoke()
			return nil, fmt.Errorf("entity: capture created entity %d in transaction: %w", value.ID(), err)
		}
	}
	if mutation := guard.syncMutation; mutation != nil {
		mutation.Include([]IThreadSafeEntity{value})
	}
	if param.IsCreate && !IsCompanionKind(value.GetEntityKind()) {
		if err := m.createDeclaredLocalCompanions(scope, value); err != nil {
			m.revokeCreated(guard, value)
			// 主体已被捕获，构建失败必须使外层事务回滚，不能由业务吞错后提交半个聚合。
			return nil, abandonCreated(abandon, param, err)
		}
	}
	lifetime := EntityLifetimeDefault
	if base := value.Base(); base != nil {
		lifetime = base.Lifetime()
	}
	flog.Debug("entity: created", "id", value.ID(), "category", value.GetEntityCategory(), "kind", value.GetEntityKind(), "lifetime", lifetime)
	return value, nil
}

// abandonCreated 在新建交给事务捕获之前失败时撤销它在事务里的登记（见 CreatedEntityCapturer.BeginCreatedEntityBuild），
// 返回交给业务的错误：撤销不完全时是 abandon 给出的错误（仍满足 errors.Is(cause)），否则是 cause。
func abandonCreated(abandon func(map[string]DaoInterface, error) error, param *EntityCreateParam, cause error) error {
	if abandon == nil || param == nil {
		return cause
	}
	if err := abandon(param.Dao, cause); err != nil {
		return err
	}
	return cause
}

// createdRevoker 返回幂等的撤销函数。它只在持有该 Guard 的业务 goroutine 上调用
// （事务回滚 / 拒绝或捕获失败），所以用普通布尔值去重。
func (m *EntityManager) createdRevoker(guard *EntityGuard, e IThreadSafeEntity) func() {
	revoked := false
	return func() {
		if revoked {
			return
		}
		revoked = true
		m.revokeCreated(guard, e)
	}
}

// revokeCreated 撤销一次事务内发布，调用时 guard 仍持有新实体的锁：
//  1. 在锁内摘除索引、标记 removed、解除 owner——已经拿到指针的并发访问者在取锁后重新校验，
//     看到 removed 即退出（与 Destroy 相同的 GetLock 契约），Guard 释放时也不再运行 release hook；
//  2. 撤回同步：Nest 的同步调度器实现 SyncSubjectRetractor 时注销该 subject（已持有对象的会话收到
//     ObjectRemove，未持有的直接移除），然后关闭实体自己的同步状态，不再有内容可捕获；
//  3. Guard 释放全部锁之后，与 Destroy 同序执行销毁回调（原因 DestroyReasonCreateRevoked）、清理实体资源、
//     回收 LockManager 条目和 removing 标记，之后同一 ID 可以重新创建。
//
// 实体从未进入已提交的持久化记录：事务回滚时它的变更随 RollbackTx 一起丢弃，这里不做删除准入。
func (m *EntityManager) revokeCreated(guard *EntityGuard, e IThreadSafeEntity) {
	releaseDomains, _ := m.acquireRetireDomains(e, true)
	defer releaseDomains()
	id := e.ID()
	m.addMu.Lock()
	if m.entities.Get(id) != e {
		// 已被其他路径摘除（例如业务在同一事务里 Destroy 了它），不重复收尾。
		m.addMu.Unlock()
		return
	}
	m.retireCompanionLocked(e, true)
	m.removing[id] = struct{}{}
	e.SetRemoved()
	m.entities.Del(id)
	m.removeGroupIndex(e)
	e.Base().setOwner(nil)
	m.addMu.Unlock()
	guard.revokedCreated = append(guard.revokedCreated, revokedEntity{manager: m, id: id})
	flog.Debug("entity: creation revoked", "id", id, "category", e.GetEntityCategory(), "kind", e.GetEntityKind())

	if state := e.Base().Sync(); state != nil {
		if mutation := guard.syncMutation; mutation != nil {
			if retractor, ok := mutation.observer.(SyncSubjectRetractor); ok {
				retractor.RetractSyncSubject(state)
			}
		}
		state.Close()
	}
	guard.AppendPostRelease(func() {
		defer func() {
			if m.locks != nil {
				m.locks.ReleaseLock(id)
			}
			m.addMu.Lock()
			delete(m.removing, id)
			m.addMu.Unlock()
		}()
		defer e.ClearBase()
		e.Base().DestroyAll(DestroyReasonCreateRevoked)
		e.OnDestroy(DestroyReasonCreateRevoked)
	})
}

// build 补齐新实体的 ID（新建且未指定时用 ID 生成器）与实体锁（向 LockManager 申请），再交给注册的 builder 构建。
func (m *EntityManager) build(param *EntityCreateParam) (IThreadSafeEntity, error) {
	if m == nil {
		return nil, ErrEntityNotManaged
	}
	if param == nil {
		return nil, fmt.Errorf("entity create param is nil")
	}
	m.configMu.RLock()
	defer m.configMu.RUnlock()
	if err := normalizeCompanionCreate(param); err != nil {
		return nil, err
	}
	if param.IsCreate && param.Id == 0 && param.UniqueID == 0 {
		if m.idGen == nil {
			return nil, ErrIDGeneratorRequired
		}
		rawID, err := m.idGen()
		if err != nil {
			return nil, fmt.Errorf("generate entity id: %w", err)
		}
		if err := param.setRawID(int64(rawID), param.Kind); err != nil {
			return nil, err
		}
	}
	// 先把 Id / UniqueID 规范成完整 ID 再取锁：只给唯一号时 param.Id 还是 0，按它取锁会让所有这样新建的实体
	// 共用 ID 0 的一把锁（下面的 LockId 校验也因两边都是 0 而放过），不同实体互相串行、同 ID 的加载与新建不再互斥。
	// BuildEntity 随后再规范一次是幂等的。
	if err := param.NormalizeID(param.Kind); err != nil {
		return nil, err
	}
	if IsDeclaredCompanion(param.Kind) {
		principalID, err := PrincipalID(param.Id)
		if err != nil {
			return nil, err
		}
		if param.CompanionOf != 0 && param.CompanionOf != principalID {
			return nil, ErrCompanionRelation
		}
		param.CompanionOf = principalID
		if IsEntityKindRemoteManaged(param.Kind) || IsEntityKindRemoteManaged(GetEntityKindFromID(principalID)) {
			param.CompanionDetached = true
		}
	}
	native := param.Mutex
	if native == nil {
		native = m.locks.GetLock(param.Id)
	}
	if native.LockId() != param.Id {
		return nil, fmt.Errorf("entity manager: mutex id=%d does not match entity id=%d", native.LockId(), param.Id)
	}
	return buildEntity(param, native)
}
