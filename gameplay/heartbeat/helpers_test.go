package heartbeat

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/nest"
	"github.com/tjbdwanghaibo/roost-core/infra/base/lock"
)

// 测试用实体种类（本测试二进制内唯一）。
const (
	kindShort        entity.EntityKind = 231
	kindLong         entity.EntityKind = 232
	kindRemote       entity.EntityKind = 233
	kindRemoteShared entity.EntityKind = 234
)

func init() {
	entity.MustRegisterEntityKindDefs(
		entity.EntityKindDef{Kind: kindShort, Category: entity.EntityCategoryOther, BusinessPool: entity.BusinessPoolShort},
		entity.EntityKindDef{Kind: kindLong, Category: entity.EntityCategoryOther, BusinessPool: entity.BusinessPoolLong},
	)
	for _, kind := range []entity.EntityKind{kindRemote, kindRemoteShared} {
		entity.RegisterEntityBuilder(&entity.EntityBuilderParam{
			Category:     entity.EntityCategoryRemote,
			Kind:         kind,
			RemotePolicy: entity.RemotePolicyManaged,
			NoPersist:    true,
			Builder:      func(*entity.EntityCreateParam) (entity.IThreadSafeEntity, error) { return nil, nil },
			Lifetime:     entity.EntityLifetimeRemoteManaged,
		})
	}
	entity.DeclareRemoteSharedKind(kindRemoteShared) // 与 ownership=shared 的生成登记相同；普通 kindRemote 仍可独占。
}

func mustID(t testing.TB, unique int64, kind entity.EntityKind) int64 {
	t.Helper()
	id, err := entity.BuildEntityID(unique, kind)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// hbEntity 是装了一个心跳宿主的实体；OnDestroy 像组件那样撤销宿主。
type hbEntity struct {
	*entity.EntityBase
	host *Host
}

func (e *hbEntity) Base() *entity.EntityBase { return e.EntityBase }
func (e *hbEntity) OnDestroy(entity.EntityDestroyReason) {
	if e.host != nil {
		e.host.OnDestroy()
	}
}

func newHBEntity(t testing.TB, d *Driver, unique int64, kind entity.EntityKind) *hbEntity {
	t.Helper()
	return newHBEntityWithMutex(d, mustID(t, unique, kind), kind, nil)
}

func newHBEntityWithMutex(d *Driver, id int64, kind entity.EntityKind, mu lock.Mutex) *hbEntity {
	e := &hbEntity{EntityBase: entity.NewEntityBaseWithMutex(id, entity.EntityCategoryOther, true, mu, kind)}
	e.host = d.NewHost(e)
	return e
}

// remoteHBEntity 是 Remote 托管实体（嵌 RemoteEntityBase）。
type remoteHBEntity struct {
	*entity.RemoteEntityBase
	host      *Host
	fixtureMu lock.Mutex // 注入底层测试锁，供模拟所有权管理器与只读断言同步。
}

func newRemoteHBEntity(id int64) *remoteHBEntity {
	mu := lock.NewReentrantMutex(id)
	return &remoteHBEntity{RemoteEntityBase: entity.NewRemoteEntityBaseWithMutex(id, entity.EntityCategoryRemote, true, mu, entity.GetEntityKindFromID(id)), fixtureMu: mu}
}

func (e *remoteHBEntity) Base() *entity.EntityBase { return &e.RemoteEntityBase.EntityBase }
func (e *remoteHBEntity) OnDestroy(entity.EntityDestroyReason) {
	if e.host != nil {
		e.host.OnDestroy()
	}
}

// fakeClock 是可控的业务时钟。
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: time.Unix(1_800_000_000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// fakeClient 记录 Dispatch；其余方法不该被调用（嵌入的 nil 接口会 panic）。
type fakeClient struct {
	nest.Client
	mu      sync.Mutex
	sent    []sentBeat
	err     error
	block   chan struct{} // 非 nil 时第一次 Dispatch 先发 entered 再等它
	entered chan struct{}
	once    sync.Once
}

type sentBeat struct {
	frame   int64
	reg     *Reg
	params  nest.Params // 消息参数原样保留：执行、交回都用它，像 Nest 一样只认消息里带的投递身份
	handler string
}

func (c *fakeClient) Dispatch(ctx context.Context, name nest.HandlerName, id int64, params nest.Params, _ ...nest.SendOpt) error {
	if c.entered != nil {
		// 第一次 Dispatch 停在这里直到驱动停止（ctx 取消），模拟停止时正有一条投递在进行。
		c.once.Do(func() {
			close(c.entered)
			<-ctx.Done()
		})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	r := params[0].(*beatTicket).reg
	if r.host.id != id {
		panic("dispatch id does not match the registration's entity")
	}
	c.sent = append(c.sent, sentBeat{frame: r.host.driver.frame(), reg: r, params: params, handler: name.String()})
	return c.err
}

func (c *fakeClient) take() []sentBeat {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.sent
	c.sent = nil
	return out
}

func (d *Driver) frame() int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.ring.frame
}

// newTestDriver 返回接上 fakeClient 与按 map 查找的驱动（不启动循环；测试直接 step）。
func newTestDriver(t testing.TB, logger *slog.Logger) (*Driver, *fakeClient, *fakeClock, *sync.Map) {
	t.Helper()
	d := NewDriver(Config{Name: "test", Logger: logger, Delivery: testDelivery})
	clk := newFakeClock()
	d.SetClock(clk.Now)
	client := &fakeClient{}
	var live sync.Map
	lookup := func(id int64) entity.IThreadSafeEntity {
		if v, ok := live.Load(id); ok {
			return v.(entity.IThreadSafeEntity)
		}
		return nil
	}
	if err := d.Bind(client, lookup); err != nil {
		t.Fatal(err)
	}
	return d, client, clk, &live
}

// execute 像 Nest 一样在“实体锁”内执行一拍（不经 Nest：无事务，回调侧记录不随回滚）。
func execute(t testing.TB, b sentBeat) {
	t.Helper()
	if err := b.reg.host.driver.runBeat(b.reg.host.owner, b.params[0].(*beatTicket)); err != nil {
		t.Fatalf("beat: %v", err)
	}
}

// handBackBeat 像 Nest 批量作业那样把一拍交回（没有执行）：只进交回队列，驱动在下一格开头处理。
func handBackBeat(b sentBeat, err error) {
	b.reg.host.driver.handBack(nest.TryBatchTarget{ID: b.reg.host.id, Params: b.params}, err)
}

// inFlight 报告登记是否有一拍在途（已投出、还没执行完或交回）。
func inFlight(r *Reg) bool {
	_, ok := r.inFlight()
	return ok
}

// countingHandler 数 Warn 记录。
type countingHandler struct {
	mu    sync.Mutex
	warns []slog.Record
}

func (h *countingHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *countingHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelWarn {
		h.mu.Lock()
		h.warns = append(h.warns, r)
		h.mu.Unlock()
	}
	return nil
}
func (h *countingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *countingHandler) WithGroup(string) slog.Handler      { return h }
func (h *countingHandler) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.warns)
}

// testDelivery 是本包测试构造驱动时用的投递方式（newTestDriver、newNestFixture 读它）。用例不并行，由 forEachDelivery /
// useDelivery 设置；不经它们的用例跟缺省（DefaultDelivery）走。
var testDelivery = DefaultDelivery

// forEachDelivery 把用例在两种投递方式下各跑一遍（子测试 dispatch / batch）：批量方式下 Nest 的语义（同 ID 顺序、
// 跳拍计数、Remote 共享模式）必须与单目标方式一致（缺省是批量，单目标是可选项，两种都要覆盖）。
func forEachDelivery(t *testing.T, fn func(t *testing.T)) {
	t.Helper()
	for _, delivery := range []Delivery{DeliveryDispatch, DeliveryBatch} {
		t.Run(string(delivery), func(t *testing.T) {
			useDelivery(t, delivery)
			fn(t)
		})
	}
}

// useDelivery 让本用例（及其子测试）构造的驱动用 delivery，用例结束恢复。
func useDelivery(t *testing.T, delivery Delivery) {
	t.Helper()
	previous := testDelivery
	testDelivery = delivery
	t.Cleanup(func() { testDelivery = previous })
}

// DispatchTryBatch 让替身客户端也能接批量投递：逐个目标照 Dispatch 记录（同一个 sentBeat 形状），整批与 Dispatch
// 用同一个错误；第一次调用同样可以停在 entered 上直到驱动停止，之后 ctx 已取消，整批不准入（与 Nest 相同）。
func (c *fakeClient) DispatchTryBatch(ctx context.Context, targets []nest.TryBatchTarget, _ func(nest.TryBatchTarget, error)) error {
	if c.entered != nil {
		c.once.Do(func() {
			close(c.entered)
			<-ctx.Done()
		})
	}
	if err := ctx.Err(); err != nil {
		return err // 与 nest.NestMgr 相同：ctx 已取消时整批不准入
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, target := range targets {
		r := target.Params[0].(*beatTicket).reg
		if r.host.id != target.ID {
			panic("try-batch target id does not match the registration's entity")
		}
		c.sent = append(c.sent, sentBeat{frame: r.host.driver.frame(), reg: r, params: target.Params, handler: target.Handler.String()})
	}
	return c.err
}
