package entity

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/tjbdwanghaibo/roost-core/framework/internal/entitypermit"
	"github.com/tjbdwanghaibo/roost-core/infra/base/container"
	"github.com/tjbdwanghaibo/roost-core/infra/base/lock"
	flog "github.com/tjbdwanghaibo/roost-core/infra/observe/log"
)

// defaultBucketCnt 是实体索引的默认分桶数。
const defaultBucketCnt = 64

// EntityManager 是实体的中心登记表：按分桶索引支撑数十万实体的高并发访问，并维护锁组成员索引、实体锁分配、
// 解锁回调与持久删除准入。
type EntityManager struct {
	entities       *container.BucketHolder[int64, IThreadSafeEntity]
	idGen          func() (uint64, error)
	locks          *lock.LockManager
	configMu       sync.RWMutex
	addMu          sync.Mutex
	removing       map[int64]struct{}
	groupMu        sync.RWMutex
	groups         map[int64]map[int64]IThreadSafeEntity
	hookMu         sync.RWMutex
	nextHookID     uint64
	releaseHooks   []entityReleaseHook
	deleteAdmitter entityDeleteAdmitter
	createAdmitter entityCreateAdmitter
	declaredDelete declaredDeleteBinding
}

var (
	ErrEntityNil            = errors.New("entity manager: nil entity")
	ErrEntityRemoved        = errors.New("entity manager: entity removed")
	ErrEntityExists         = errors.New("entity manager: entity already exists")
	ErrEntityNotManaged     = errors.New("entity manager: entity not managed")
	ErrIDGeneratorRequired  = errors.New("entity manager: id generator is required for new entities")
	ErrDeleteAdmitterExists = errors.New("entity manager: delete admitter already registered")
	ErrDeleteAdmitterNeeded = errors.New("entity manager: delete admitter is required")
	ErrDeleteIndeterminate  = errors.New("entity manager: delete admission outcome is indeterminate")
	ErrCreateAdmitterExists = errors.New("entity manager: create admitter already registered")
	// ErrPersistentCreateOutsideTransaction：装了持久新建准入门（DataEngine 已启动）时，在没有绑定事务捕获者的
	// Guard 作用域上直接 CreateInScope 一个持久实体。这个作用域没有提交点，新实体会只活在内存里；改用 Create
	// （它自己起一笔持久事务），或在 Nest handler / 事务里新建。
	ErrPersistentCreateOutsideTransaction = errors.New("entity manager: a persistent entity can only be created inside a transaction")
	// ErrEntityNotPointer：实体实现不是指针。Guard 按实例比较接口值，值类型实现若不可比较会在运行期 panic；
	// 实体进入框架的入口（BuildEntity、TryAdd / Add）拒绝这种实现并点名类型。
	ErrEntityNotPointer = errors.New("entity: entity implementation must be a pointer")
)

// EntityManagerOption 配置 NewEntityManager。
type EntityManagerOption func(*EntityManager)

// WithEntityIDGenerator 设置新建实体的 ID 生成器。
func WithEntityIDGenerator(generator func() (uint64, error)) EntityManagerOption {
	return func(manager *EntityManager) {
		manager.idGen = generator
	}
}

// ConfigureIDGenerator 在发布任何实体之前安装 ID 生成器。可与并发的 Create 安全共存；Manager 已有实体后拒绝替换。
func (m *EntityManager) ConfigureIDGenerator(generator func() (uint64, error)) error {
	if m == nil || generator == nil {
		return fmt.Errorf("entity manager: id generator is required")
	}
	m.configMu.Lock()
	defer m.configMu.Unlock()
	if m.Len() != 0 {
		return fmt.Errorf("entity manager: id generator cannot change after entity publication")
	}
	m.idGen = generator
	return nil
}

// NewEntityManager 以默认分桶数创建 EntityManager。
func NewEntityManager(options ...EntityManagerOption) *EntityManager {
	return NewEntityManagerWithBuckets(defaultBucketCnt, options...)
}

// NewEntityManagerWithBuckets 以指定分桶数创建 EntityManager。
func NewEntityManagerWithBuckets(bucketCnt int, options ...EntityManagerOption) *EntityManager {
	manager := &EntityManager{
		entities: container.NewBucketHolder[int64, IThreadSafeEntity](bucketCnt, nil, false),
		groups:   make(map[int64]map[int64]IThreadSafeEntity),
		locks:    lock.NewLockManager(nil),
		removing: make(map[int64]struct{}),
	}
	for _, option := range options {
		if option != nil {
			option(manager)
		}
	}
	if manager.locks == nil {
		manager.locks = lock.NewLockManager(nil)
	}
	return manager
}

// Add 登记实体，失败（含 ID 重复）时 panic。
func (m *EntityManager) Add(e IThreadSafeEntity) {
	if err := m.TryAdd(e); err != nil {
		panic(fmt.Sprintf("entity manager: add failed: %v", err))
	}
}

// TryAdd 登记实体：ID 重复返回 ErrEntityExists，同 ID 实例仍在移除收尾返回 ErrEntityRemoved。
func (m *EntityManager) TryAdd(e IThreadSafeEntity) error { return m.tryAdd(e, nil) }

func (m *EntityManager) tryAdd(e IThreadSafeEntity, param *EntityCreateParam) error {
	// 手工构造、不经注册 builder 的实体在这里进入框架：同样要求是非 nil 指针。
	if err := requirePointerEntity(e); err != nil {
		return err
	}
	if err := requireNativeMutexView(e); err != nil {
		return err
	}
	id := e.ID()
	m.addMu.Lock()
	defer m.addMu.Unlock()
	if _, removing := m.removing[id]; removing {
		return fmt.Errorf("%w: %d is being removed", ErrEntityRemoved, id)
	}
	existing := m.entities.Get(id)
	if existing != nil {
		return fmt.Errorf("%w: %d", ErrEntityExists, id)
	}
	if err := m.checkCompanionInstance(e); err != nil {
		return err
	}
	// Registration is per instance, not per numeric ID. In particular, two
	// independent manager/group coordinators cannot protect the same object.
	if e.IsRemoved() || e.IsClear() {
		return ErrEntityRemoved
	}
	if !e.Base().owner.CompareAndSwap(nil, m) {
		return ErrEntityNotManaged
	}
	if gateOf(e) != nil {
		if err := m.initializeCompanionLocked(e, param); err != nil {
			e.Base().setOwner(nil)
			return err
		}
	}
	m.entities.Add(id, e)
	m.addGroupIndexLockedByManager(e)
	return nil
}

// entityDeleteAdmitter 是已注册的唯一持久删除准入门。
type entityDeleteAdmitter struct {
	id uint64
	fn DeleteAdmitter
}

// DeleteAdmission 告诉 EntityManager 持久删除是在本次调用中完成准入，还是挂到了当前事务上。延迟准入只在该事务越过
// 提交点后由准入方收尾；回滚时实体必须保持存活。
type DeleteAdmission uint8

const (
	DeleteAdmissionImmediate DeleteAdmission = iota
	DeleteAdmissionDeferred
	// DeleteAdmissionIndeterminate 表示持久层可能已接受删除：实体必须从内存移除并返回错误，调用方不能继续提供可能
	// 已被删除的状态。
	DeleteAdmissionIndeterminate
)

// DeleteAdmitter 负责持久层的删除事务。传入 reason，让延迟准入能在持久提交点之后执行同样的内存生命周期转换。
type DeleteAdmitter func(context.Context, IThreadSafeEntity, EntityDestroyReason) (DeleteAdmission, error)

// RegisterDeleteAdmitter 安装持久删除使用的唯一准入门，返回注销函数。多个独立的门无法形成一个原子的删除决定，
// 所以重复注册返回 ErrDeleteAdmitterExists。
func (m *EntityManager) RegisterDeleteAdmitter(admitter DeleteAdmitter) (func(), error) {
	if m == nil || admitter == nil {
		return nil, ErrDeleteAdmitterNeeded
	}
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	if m.deleteAdmitter.fn != nil {
		return nil, ErrDeleteAdmitterExists
	}
	m.nextHookID++
	id := m.nextHookID
	m.deleteAdmitter = entityDeleteAdmitter{id: id, fn: admitter}
	return func() {
		m.hookMu.Lock()
		if m.deleteAdmitter.id == id {
			m.deleteAdmitter = entityDeleteAdmitter{}
		}
		m.hookMu.Unlock()
	}, nil
}

// admitDelete 调用已注册的删除准入门；没有时返回 ErrDeleteAdmitterNeeded。
func (m *EntityManager) admitDelete(ctx context.Context, e IThreadSafeEntity, reason EntityDestroyReason) (DeleteAdmission, error) {
	m.hookMu.RLock()
	admitter := m.deleteAdmitter.fn
	m.hookMu.RUnlock()
	if admitter == nil {
		return DeleteAdmissionImmediate, ErrDeleteAdmitterNeeded
	}
	return admitter(ctx, e, reason)
}

// entityCreateAdmitter 是已注册的唯一持久新建准入门。
type entityCreateAdmitter struct {
	id uint64
	fn CreateAdmitter
}

// CreateAdmitter 在没有事务捕获新实体时（Create 时当前 Guard 作用域没有绑定 CreatedEntityCapturer：Nest 之外、
// handler 之外的 RunDetachedTransaction 等）为新建的持久实体建立一笔持久事务：开一个 Guard 作用域并在其上绑定
// 事务捕获者，调用 create(scope)（即 CreateInScope），提交被接受后才返回、才释放新实体的锁。create 返回错误或提交
// 被拒绝时事务回滚，新实体撤销发布。由 DataEngine Runtime 在启动后注册（维护者 2026-10-30：新建实体本身就要落库）。
type CreateAdmitter func(ctx context.Context, create func(*GuardScope) (IThreadSafeEntity, error)) (IThreadSafeEntity, error)

// RegisterCreateAdmitter 安装持久新建使用的唯一准入门，返回注销函数；重复注册返回 ErrCreateAdmitterExists。
// 没有注册（没有 DataEngine 的纯内存进程、单元测试）时没有库可落，事务外新建只发布到内存。
func (m *EntityManager) RegisterCreateAdmitter(admitter CreateAdmitter) (func(), error) {
	if m == nil || admitter == nil {
		return nil, fmt.Errorf("entity manager: create admitter is required")
	}
	m.hookMu.Lock()
	defer m.hookMu.Unlock()
	if m.createAdmitter.fn != nil {
		return nil, ErrCreateAdmitterExists
	}
	m.nextHookID++
	id := m.nextHookID
	m.createAdmitter = entityCreateAdmitter{id: id, fn: admitter}
	return func() {
		m.hookMu.Lock()
		if m.createAdmitter.id == id {
			m.createAdmitter = entityCreateAdmitter{}
		}
		m.hookMu.Unlock()
	}, nil
}

// persistentCreateAdmitter 返回新建 kind 这类实体时要经过的准入门：kind 落库、不是 Remote 托管（Remote 托管实体的
// 持久写只能经消息声明的 Remote 批次，见 RemoteEntity 契约）、且已注册准入门时非 nil。
func (m *EntityManager) persistentCreateAdmitter(kind EntityKind) CreateAdmitter {
	if m == nil || !isEntityKindPersistent(kind) || IsEntityKindRemoteManaged(kind) {
		return nil
	}
	m.hookMu.RLock()
	defer m.hookMu.RUnlock()
	return m.createAdmitter.fn
}

// persistedDeletedKey 是 WithPersistedDeleted 的 ctx 键。
type persistedDeletedKey struct{}

// WithPersistedDeleted 返回一个 ctx，告诉 Destroy(deleteFromDB=false) 这个实例的持久数据已经被删除、本次只是删除的
// 内存收尾（DataEngine 事务内删档准入后的 AfterAdmission）。只给框架持 permit 的删除路径用：Destroy 据此结束主实体
// 身份（清掉已分离伴生实体上的声明），而不是从 reason 推断——业务用 DestroyReasonCommon 或领域别名做的离线卸载
// 同样传 false，那不是删除。
func WithPersistedDeleted(permit entitypermit.Token, ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if !permit.Valid() {
		return ctx
	}
	return context.WithValue(ctx, persistedDeletedKey{}, true)
}

// endsIdentity 判断这次 Destroy 是否结束实体身份：真正删除持久数据（本次删档，或 WithPersistedDeleted 标明的删档收尾），
// 或没有持久数据可重新载入的 kind 被业务移出（不是框架的 MemoryUnload）。持久 kind 只从内存卸载不结束身份，
// 不论 reason 是什么：重新载入的是同一个实体。
func endsIdentity(ctx context.Context, e IThreadSafeEntity, reason EntityDestroyReason, deleteFromDB bool) bool {
	if deleteFromDB {
		return true
	}
	if deleted, _ := ctx.Value(persistedDeletedKey{}).(bool); deleted {
		return true
	}
	return !isEntityKindPersistent(e.GetEntityKind()) && reason != DestroyReasonMemoryUnload
}

// Destroy 在Entity锁内准入持久删除，再移出内存。等锁和准入前可取消；
// 已准入或结果未知后仍完成隔离与生命周期收尾，不能用取消撤销可能已持久的删除。
// 确定拒绝保留活实体；用户OnDestroy回调不支持强制中断。
// deleteFromDB=false 只从内存卸载，不论 reason：持久实体的伴生声明等身份事实保留，重新载入后沿用。
func (m *EntityManager) Destroy(ctx context.Context, e IThreadSafeEntity, reason EntityDestroyReason, deleteFromDB bool) error {
	if m == nil || e == nil || e.Base() == nil {
		return ErrEntityNil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// 聚合删除的 Remote 准备必须先于实体锁；当前事务里的调用由 dispatcher 原样交回。
	if handled, err := m.dispatchDeclaredDelete(ctx, e, reason, deleteFromDB); handled || err != nil {
		return err
	}
	// lifetime=resident 的实例不只从内存卸载（resident.go）；删档与框架带许可的路径照常。
	if err := refuseResidentUnload(ctx, e, reason, deleteFromDB); err != nil {
		flog.Warn("entity manager: refused to unload a resident entity", "id", e.ID(), "kind", e.GetEntityKind(), "reason", reason)
		return err
	}
	mu, err := m.lockManaged(ctx, e)
	if err != nil {
		return err
	}
	releaseDomains, err := m.acquireRetireDomains(e, false)
	if err != nil {
		mu.Unlock()
		e.UnTouch()
		return err
	}
	defer releaseDomains()
	var admissionErr error
	if deleteFromDB {
		admission, err := m.admitDelete(ctx, e, reason)
		if admission == DeleteAdmissionIndeterminate && err == nil {
			err = ErrDeleteIndeterminate
		}
		if err != nil && admission != DeleteAdmissionIndeterminate {
			mu.Unlock()
			e.UnTouch()
			flog.Warn("entity manager: durable delete admission failed", "id", e.ID(), "category", e.GetEntityCategory(), "kind", e.GetEntityKind(), "reason", reason, "err", err)
			return err
		}
		admissionErr = err
		if admission == DeleteAdmissionDeferred {
			// 准入方已把生命周期转换登记到当前事务上，持久准入后的收尾归它。
			mu.Unlock()
			e.UnTouch()
			return nil
		}
		if admission != DeleteAdmissionImmediate && admission != DeleteAdmissionIndeterminate {
			mu.Unlock()
			e.UnTouch()
			return fmt.Errorf("entity manager: invalid delete admission %d", admission)
		}
	}
	id := e.ID()
	category := e.GetEntityCategory()
	kind := e.GetEntityKind()

	// 持实体锁时阻止新读者并把实体移出全局索引。生命周期回调在解锁后执行，以便经 EntityGuard 的锁序安全地与其他实体协作。
	m.addMu.Lock()
	if m.entities.Get(id) != e {
		m.addMu.Unlock()
		mu.Unlock()
		e.UnTouch()
		return ErrEntityNotManaged
	}
	m.retireCompanionLocked(e, endsIdentity(ctx, e, reason, deleteFromDB))
	m.removing[id] = struct{}{}
	e.SetRemoved()
	m.entities.Del(e.ID())
	m.removeGroupIndex(e)
	m.addMu.Unlock()
	defer func() {
		if m.locks != nil {
			m.locks.ReleaseLock(id)
		}
		m.addMu.Lock()
		delete(m.removing, id)
		m.addMu.Unlock()
	}()
	mu.Unlock()
	defer func() {
		e.UnTouch()
		e.ClearBase()
		flog.Debug("entity manager: removed", "id", id, "category", category, "kind", kind, "reason", reason, "delete_db", deleteFromDB)
	}()

	e.Base().DestroyAll(reason)

	e.OnDestroy(reason)
	return admissionErr
}

// WithLocked 取得 e 的引用与实体锁（等待受 ctx 约束），确认它仍是本 Manager 托管的当前实例后执行 fn，fn 返回后解锁、
// 归还引用。e 已移除或已不是当前托管实例时返回 ErrEntityRemoved / ErrEntityNotManaged，ctx 先结束时返回 ctx 的错误，
// 这些情况下 fn 都不执行。fn 在持锁时运行，不能做 I/O 或等待；回调不获原生锁，不能用 GetMutex 再取锁或提前解锁。
// 要取实体锁：在本地执行入口（业务池，或 Nest 未装配时就地）调用。框架用它在实体锁内登记 DataEngine 的卸载屏障
// （entity.unload，D16）。
func (m *EntityManager) WithLocked(permit entitypermit.Token, ctx context.Context, e IThreadSafeEntity, fn func()) error {
	if !permit.Valid() {
		return ErrEntityLockScope
	}
	if m == nil || e == nil || e.Base() == nil {
		return ErrEntityNil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	mu, err := m.lockManaged(ctx, e)
	if err != nil {
		return err
	}
	defer func() {
		mu.Unlock()
		e.UnTouch()
	}()
	fn()
	return nil
}

// lockManaged 为销毁（Destroy）或持锁执行（WithLocked）取得 e 的引用与实体锁，并确认它仍是本 Manager 托管的当前实例、
// ctx 未取消。成功时调用方持有锁与引用；失败时两者都已归还。
func (m *EntityManager) lockManaged(ctx context.Context, e IThreadSafeEntity) (lock.Mutex, error) {
	if !e.Touch() {
		return nil, ErrEntityRemoved
	}
	mu := systemMutex(e)
	if mu == nil {
		e.UnTouch()
		return nil, ErrEntityNil
	}
	if err := lock.LockContext(ctx, mu); err != nil {
		e.UnTouch()
		return nil, err
	}
	release := func(err error) (lock.Mutex, error) {
		mu.Unlock()
		e.UnTouch()
		return nil, err
	}
	if e.IsRemoved() || e.IsClear() {
		return release(ErrEntityRemoved)
	}
	m.addMu.Lock()
	managed := m.entities.Get(e.ID()) == e
	m.addMu.Unlock()
	if !managed {
		return release(ErrEntityNotManaged)
	}
	if err := ctx.Err(); err != nil {
		return release(err)
	}
	return mu, nil
}

// Get 返回 ID 对应的已加载实体，没有时为 nil。
func (m *EntityManager) Get(id int64) IThreadSafeEntity {
	return m.entities.Get(id)
}

// GetWithCategory 返回 ID 对应且分类相符的实体；未找到或分类不符时为 nil（category 为 None 时不检查）。
func (m *EntityManager) GetWithCategory(id int64, category EntityCategory) IThreadSafeEntity {
	e := m.entities.Get(id)
	if e != nil && category != EntityCategoryNone && e.GetEntityCategory() != category {
		return nil
	}
	return e
}

// GetMany 返回已加载的那些实体，缺失的跳过（结果与 ids 不按位置对应）。
func (m *EntityManager) GetMany(ids []int64) []IThreadSafeEntity {
	result := make([]IThreadSafeEntity, 0, len(ids))
	for _, id := range ids {
		if e := m.entities.Get(id); e != nil {
			result = append(result, e)
		}
	}
	return result
}

// Exists 报告 ID 对应的实体是否已加载。
func (m *EntityManager) Exists(id int64) bool {
	return m.entities.Get(id) != nil
}

// Len 返回托管实体总数。
func (m *EntityManager) Len() int {
	return m.entities.Count()
}

// Range 遍历全部实体，fn 返回 false 时停止。
//
// 遍历按桶快照进行、回调在桶锁外，fn 里可以 Add / Destroy。
// 交给 fn 的实体在 fn 返回前持有引用（Touch），并发或 fn 自己的 Destroy 把清理
// 推迟到引用归还，fn 读到的 ID / 分类 / 种类始终有效；遍历到达前已被摘除的实体
// 不交出。实体仍可能在 fn 期间被摘除：要改它，照常在实体锁内复核 IsRemoved。
func (m *EntityManager) Range(fn func(IThreadSafeEntity) bool) {
	m.rangeHeld(fn)
}

// RangeByCategory 遍历指定分类的实体，快照与引用规则同 Range。
func (m *EntityManager) RangeByCategory(category EntityCategory, fn func(IThreadSafeEntity) bool) {
	m.rangeHeld(func(e IThreadSafeEntity) bool {
		if e.GetEntityCategory() == category {
			return fn(e)
		}
		return true
	})
}

// CountByCategory 返回指定分类的实体数。
func (m *EntityManager) CountByCategory(category EntityCategory) int {
	count := 0
	m.rangeHeld(func(e IThreadSafeEntity) bool {
		if e.GetEntityCategory() == category {
			count++
		}
		return true
	})
	return count
}

// rangeHeld 遍历桶快照，对每个实体先 Touch 再调用 fn、返回后 UnTouch。
//
// 桶快照在锁外回调，快照里的实体可能已被 Destroy 摘除、甚至已被 doClear 清零；
// Touch 失败（已摘除）就跳过。持有引用期间 Destroy 的 ClearBase 不会清理，
// 最后一个 UnTouch 才清理——与 nest 分发持有实体引用是同一协议。
func (m *EntityManager) rangeHeld(fn func(IThreadSafeEntity) bool) {
	m.entities.RangeAll(func(_ int64, e IThreadSafeEntity) bool { return visitHeld(e, fn) })
}

// addGroupIndexLockedByManager 在 addMu 内把新登记的实体加入它所属锁组的成员索引。
func (m *EntityManager) addGroupIndexLockedByManager(e IThreadSafeEntity) {
	if m == nil || e == nil || e.Base() == nil {
		return
	}
	groupID := e.Base().GroupLockID()
	if groupID == 0 {
		return
	}
	m.groupMu.Lock()
	defer m.groupMu.Unlock()
	m.addGroupIndexLocked(groupID, e)
}

// addGroupIndexLocked 把 e 加入 groupID 的成员索引。调用方持 groupMu。
func (m *EntityManager) addGroupIndexLocked(groupID int64, e IThreadSafeEntity) {
	if groupID == 0 || e == nil {
		return
	}
	bucket := m.groups[groupID]
	if bucket == nil {
		bucket = make(map[int64]IThreadSafeEntity)
		m.groups[groupID] = bucket
	}
	bucket[e.ID()] = e
}

// removeGroupIndex 把 e 移出它所属锁组的成员索引。
func (m *EntityManager) removeGroupIndex(e IThreadSafeEntity) {
	if m == nil || e == nil || e.Base() == nil {
		return
	}
	groupID := e.Base().GroupLockID()
	if groupID == 0 {
		return
	}
	m.groupMu.Lock()
	defer m.groupMu.Unlock()
	m.removeGroupIndexLocked(groupID, e.ID())
}

// removeGroupIndexLocked 把 entityID 移出 groupID 的成员索引，组空时删除。调用方持 groupMu。
func (m *EntityManager) removeGroupIndexLocked(groupID int64, entityID int64) {
	if groupID == 0 {
		return
	}
	bucket := m.groups[groupID]
	if bucket == nil {
		return
	}
	delete(bucket, entityID)
	if len(bucket) == 0 {
		delete(m.groups, groupID)
	}
}

// UpdateEntityGroup 更新实体的锁组与 Manager 的成员索引。调用方负责持有相应的实体锁 / 组锁。
func (m *EntityManager) UpdateEntityGroup(permit entitypermit.Token, e IThreadSafeEntity, groupID int64) error {
	if !permit.Valid() {
		panic(ErrEntityLockScope)
	}
	if m == nil || e == nil || e.Base() == nil {
		return ErrEntityNil
	}
	// 生命周期增删也是 addMu → groupMu。身份校验不能放在索引更新的临界区外，
	// 否则旧实例可能覆盖重建实例，或把已销毁实体重新插入组索引。
	m.addMu.Lock()
	defer m.addMu.Unlock()
	if m.entities.Get(e.ID()) != e || e.Base().owningManager() != m || e.IsRemoved() || e.IsClear() {
		return ErrEntityNotManaged
	}
	if groupID != 0 {
		if err := checkGroupMemberKindLocked(e); err != nil {
			return err
		}
	}
	oldGroupID := e.Base().GroupLockID()
	if oldGroupID == groupID {
		return nil
	}
	m.groupMu.Lock()
	defer m.groupMu.Unlock()
	m.removeGroupIndexLocked(oldGroupID, e.ID())
	if groupID != 0 {
		m.addGroupIndexLocked(groupID, e)
	}
	e.Base().setGroupLockID(groupID)
	return nil
}

// GetGroupEntity 返回锁组 groupID 中的实体，不在组内时为 nil。
func (m *EntityManager) GetGroupEntity(groupID int64, entityID int64) IThreadSafeEntity {
	if m == nil || groupID == 0 || entityID == 0 {
		return nil
	}
	m.groupMu.RLock()
	defer m.groupMu.RUnlock()
	bucket := m.groups[groupID]
	if bucket == nil {
		return nil
	}
	return bucket[entityID]
}

// GetGroupEntities 返回锁组 groupID 成员的快照（无序）。
func (m *EntityManager) GetGroupEntities(groupID int64) []IThreadSafeEntity {
	if m == nil || groupID == 0 {
		return nil
	}
	m.groupMu.RLock()
	defer m.groupMu.RUnlock()
	bucket := m.groups[groupID]
	if len(bucket) == 0 {
		return nil
	}
	ret := make([]IThreadSafeEntity, 0, len(bucket))
	for _, e := range bucket {
		ret = append(ret, e)
	}
	return ret
}

// RangeGroupEntities 遍历组索引的快照，规则与 Range 相同：回调在锁外、可以 Add / Destroy，
// 返回 false 立即停止；每个实体先持引用（Touch）再交给 fn，到达前已被摘除的实体不交出，
// fn 期间被销毁的实体推迟到引用归还才清理。
// 不持引用直接遍历快照不行：回调里 Destroy 同组还没走到的实体，doClear 会立刻把它清零，随后以 ID 0 交给 fn。
// nest 的 EntityLockGroupScope.Range 走 GetGroupEntities 并按 GroupLockID 过滤，不经这里。
func (m *EntityManager) RangeGroupEntities(groupID int64, fn func(IThreadSafeEntity) bool) {
	if m == nil || groupID == 0 || fn == nil {
		return
	}
	for _, e := range m.GetGroupEntities(groupID) {
		if !visitHeld(e, fn) {
			return
		}
	}
}

// visitHeld 持引用调用 fn：Touch 失败（已摘除 / 已清理）时跳过并继续遍历。
func visitHeld(e IThreadSafeEntity, fn func(IThreadSafeEntity) bool) bool {
	if e == nil || !e.Touch() {
		return true
	}
	defer e.UnTouch()
	return fn(e)
}
