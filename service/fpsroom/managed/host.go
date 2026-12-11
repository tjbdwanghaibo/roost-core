package managed

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
)

type job func()

func (job) OnRelease() {}
func execute(j job)    { j() }

type run struct {
	spec          Spec
	ref           Ref
	ctx           context.Context
	cancel        context.CancelFunc
	opening, done chan struct{}
	world         *fpsroom.NativeWorld
	// frozen is irreversible. Live capacity includes an opening/closing world until cleanup joins.
	frozen, live bool
	fail         error
	leases       map[string]*lease
	wg           sync.WaitGroup
}
type watermark struct {
	version uint64
	until   int64
	grant   Grant
}
type Host struct {
	mu                                          sync.Mutex
	cfg                                         Config
	pool                                        *worker.Pool[job]
	runs                                        map[string]*run
	high                                        map[gateway.Binding]watermark // Host serves only fps.play/v1
	epoch                                       uint64
	live, leases                                int
	closed                                      bool
	finishedInputs                              fpsroom.WorldInputCounts // mu; folded before a finished world is released
	framesPushed, streamFailures, worldFailures atomic.Uint64
}

var _ Owner = (*Host)(nil)

// New 创建无网络监听的本地多局 owner；game/gate 的认证与 RPC 注册由适配器完成。
func New(c Config) (*Host, error) {
	var seed [16]byte
	_, _ = rand.Read(seed[:])
	if c.Instance == "" {
		c.Instance = hex.EncodeToString(seed[:])
	}
	if c.MaxRuns == 0 {
		c.MaxRuns = 16
	}
	if c.MaxRecords == 0 {
		c.MaxRecords = max(128, c.MaxRuns)
	}
	if c.MaxGrants == 0 {
		c.MaxGrants = 4096
	}
	if c.PushTimeout == 0 {
		c.PushTimeout = time.Second
	}
	digest, ok := strings.CutPrefix(c.Profile, sessroute.Group+"@")
	if !ok || len(digest) != 64 || strings.Trim(digest, "0123456789abcdef") != "" || (gateway.ProcessIdentity{ServerID: 1, Incarnation: c.Instance}).Validate() != nil || c.LoadMap == nil || c.Push == nil || c.MaxRuns < 1 || c.MaxRecords < c.MaxRuns || c.MaxGrants < 1 || c.PushTimeout <= 0 || c.PushTimeout > 10*time.Second {
		return nil, ErrInvalid
	}
	h := &Host{cfg: c, runs: make(map[string]*run), high: make(map[gateway.Binding]watermark), epoch: binary.BigEndian.Uint64(seed[:8])}
	h.pool = worker.NewPool(worker.PoolConfig{Name: "fpsroom.managed", WorkerNum: 1, QueueCap: 1}, execute)
	h.pool.Start()
	return h, nil
}
func text(s string) bool { return len(s) > 0 && len(s) <= 256 }
func req(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	return ctx.Err()
}
func (h *Host) Describe(ctx context.Context) (string, error) {
	if err := req(ctx); err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return "", ErrClosed
	}
	return h.cfg.Instance, nil
}
func (h *Host) validate(s Spec) error {
	if s.Instance != h.cfg.Instance {
		return ErrOwner
	}
	if !text(s.ID) || s.Profile != h.cfg.Profile || s.CreateBeforeUnixMilli <= 0 || s.UntilUnixMilli < s.CreateBeforeUnixMilli || len(s.Seats) == 0 || len(s.Seats) > 128 {
		return ErrInvalid
	}
	var used [129]bool
	for id, seat := range s.Seats {
		if id <= 0 || seat < 1 || seat > 128 || used[seat] {
			return ErrInvalid
		}
		used[seat] = true
	}
	return nil
}
func equal(a, b Spec) bool {
	return a.Instance == b.Instance && a.ID == b.ID && a.Profile == b.Profile && a.CreateBeforeUnixMilli == b.CreateBeforeUnixMilli && a.UntilUnixMilli == b.UntilUnixMilli && maps.Equal(a.Seats, b.Seats)
}
func clone(s Spec) Spec { s.Seats = maps.Clone(s.Seats); return s }
func wait(ctx context.Context, done <-chan struct{}) error {
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// 启动时就为所有活局预留终态容量，满时不驱逐尚可重试的取消事实。
func (h *Host) collect(now int64) {
	for k, r := range h.runs {
		if !r.live && r.spec.UntilUnixMilli <= now {
			delete(h.runs, k)
			h.leases -= len(r.leases)
			r.leases = nil
		}
	}
	for k, v := range h.high {
		if v.until <= now {
			delete(h.high, k)
		}
	}
}
func (h *Host) Open(ctx context.Context, s Spec) (Ref, error) {
	if err := req(ctx); err != nil {
		return Ref{}, err
	}
	if err := h.validate(s); err != nil {
		return Ref{}, err
	}
	h.mu.Lock()
	now := time.Now().UnixMilli()
	h.collect(now)
	r := h.runs[s.ID]
	switch {
	case h.closed:
		h.mu.Unlock()
		return Ref{}, ErrClosed
	case r != nil:
		if !equal(s, r.spec) {
			h.mu.Unlock()
			return Ref{}, ErrInvalid
		}
		if r.frozen {
			e := r.fail
			if e == nil {
				e = ErrEnded
			}
			h.mu.Unlock()
			return Ref{}, e
		}
	case s.CreateBeforeUnixMilli <= now:
		h.mu.Unlock()
		return Ref{}, ErrExpired
	case len(h.runs) >= h.cfg.MaxRecords || h.live >= h.cfg.MaxRuns:
		h.mu.Unlock()
		return Ref{}, ErrBusy
	default:
		h.epoch++
		if h.epoch == 0 {
			h.epoch++
		}
		life, cancel := context.WithDeadline(context.Background(), time.UnixMilli(s.UntilUnixMilli))
		r = &run{spec: clone(s), ref: Ref{ID: s.ID, Epoch: h.epoch}, ctx: life, cancel: cancel, opening: make(chan struct{}), done: make(chan struct{}), leases: make(map[string]*lease), live: true}
		h.runs[s.ID] = r
		h.live++
		if err := h.pool.TryGo(job(func() { h.serve(r) }), execute); err != nil {
			cancel()
			delete(h.runs, s.ID)
			h.live--
			h.mu.Unlock()
			return Ref{}, err
		}
	}
	h.mu.Unlock()
	if err := wait(ctx, r.opening); err != nil {
		return Ref{}, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.fail != nil {
		return Ref{}, r.fail
	}
	if r.frozen || r.ctx.Err() != nil {
		return Ref{}, ErrEnded
	}
	if time.Now().UnixMilli() >= s.UntilUnixMilli {
		return Ref{}, ErrExpired
	}
	return r.ref, ctx.Err()
}
func (h *Host) serve(r *run) {
	var m *fpsroom.AuthorityMap
	var err error
	var published bool
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("managed FPS: authority panic: %v", v)
		}
		h.mu.Lock()
		if err != nil && !r.frozen && r.ctx.Err() == nil {
			h.worldFailures.Add(1)
		}
		r.frozen = true
		r.fail = err
		r.cancel()
		if !published {
			close(r.opening)
		}
		h.mu.Unlock()
		r.wg.Wait()
		if m != nil {
			m.Close()
		}
		h.mu.Lock()
		if r.world != nil {
			addWorldInputs(&h.finishedInputs, r.world.WorldInputCounts())
		}
		r.world = nil
		r.live = false
		h.live--
		close(r.done)
		h.mu.Unlock()
	}()
	create, stop := context.WithDeadline(r.ctx, time.UnixMilli(r.spec.CreateBeforeUnixMilli))
	defer stop()
	m, err = h.cfg.LoadMap(create, clone(r.spec))
	if err != nil {
		return
	}
	if m == nil {
		err = ErrInvalid
		return
	}
	// 只授权 native seat；NewAuthority 验证每个可玩席，Server 拒绝 TCP Serve。
	seats := slices.Collect(maps.Values(r.spec.Seats))
	var server *fpsroom.Server
	authority := fpsroom.AuthorityConfig{Level: m.Level, Navigation: m.Navigation, Epoch: r.ref.Epoch, NativeSeats: seats, AllowSprint: h.cfg.AllowSprint}
	if h.cfg.Simulation != nil {
		hooks := h.cfg.Simulation(r.ctx, clone(r.spec), m)
		authority.Before = hooks.Before
		if hooks.Start != nil || hooks.Observe != nil || hooks.EndStep != nil || hooks.WorldInputs != nil {
			meter := &fpsroom.Telemetry{OnStart: hooks.Start, Observe: hooks.Observe}
			if hooks.WorldInputs != nil || hooks.EndStep != nil {
				meter.EndStep = func(t fpsroom.TickTiming) {
					inputs := server.WorldInputCounts()
					if hooks.WorldInputs != nil {
						hooks.WorldInputs(t, inputs)
					}
					if hooks.EndStep != nil {
						hooks.EndStep(t, inputs.Rejected(), server.QueueDisconnects())
					}
				}
			}
			authority.Telemetry = meter
		}
	}
	server, err = fpsroom.NewAuthority(authority)
	if err != nil {
		return
	}
	var w *fpsroom.NativeWorld
	w, err = server.Native()
	if err != nil {
		return
	}
	h.mu.Lock()
	if r.frozen || create.Err() != nil || time.Now().UnixMilli() >= r.spec.CreateBeforeUnixMilli {
		h.mu.Unlock()
		err = ErrExpired
		return
	}
	stop()
	r.world = w
	published = true
	close(r.opening)
	h.mu.Unlock()
	err = w.Run(r.ctx)
}
func (h *Host) freeze(ctx context.Context, s Spec, ref Ref) (*run, []Grant, error) {
	if err := req(ctx); err != nil {
		return nil, nil, err
	}
	if err := h.validate(s); err != nil {
		return nil, nil, err
	}
	if ref != (Ref{}) && (ref.ID != s.ID || ref.Epoch == 0) {
		return nil, nil, ErrInvalid
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now().UnixMilli()
	h.collect(now)
	if h.closed {
		return nil, nil, ErrClosed
	}
	r := h.runs[s.ID]
	if r == nil {
		if s.CreateBeforeUnixMilli <= now {
			return nil, nil, nil
		}
		if ref != (Ref{}) {
			return nil, nil, ErrInvalid
		}
		if len(h.runs) >= h.cfg.MaxRecords {
			return nil, nil, ErrBusy
		}
		r = &run{spec: clone(s), frozen: true, done: make(chan struct{})}
		close(r.done)
		h.runs[s.ID] = r
		return r, nil, nil
	}
	if !equal(r.spec, s) || ref != (Ref{}) && r.ref != ref {
		return nil, nil, ErrInvalid
	}
	r.frozen = true
	if r.cancel != nil {
		r.cancel()
	}
	var grants []Grant
	for _, v := range r.leases {
		if !v.revoked {
			if v.seat != nil {
				v.seat.Close()
			}
			grants = append(grants, v.g)
		}
	}
	slices.SortFunc(grants, func(a, b Grant) int {
		if a.GrantID < b.GrantID {
			return -1
		}
		if a.GrantID > b.GrantID {
			return 1
		}
		return 0
	})
	return r, grants, nil
}
func (h *Host) Freeze(ctx context.Context, s Spec, ref Ref) ([]Grant, error) {
	_, gs, err := h.freeze(ctx, s, ref)
	return gs, err
}
func (h *Host) End(ctx context.Context, s Spec, ref Ref) error {
	r, gs, err := h.freeze(ctx, s, ref)
	if err != nil || r == nil {
		return err
	}
	if len(gs) != 0 {
		return ErrBusy
	}
	if err = wait(ctx, r.done); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.leases -= len(r.leases)
	r.leases = nil
	return nil
}

// Stats 是进程内观测，不返回连接身份。LiveRuns 包括加载中与正在排空的局；
// GrantRecords 包括撤销墓碑。StreamFailures 不含正常 Freeze、Revoke 与授权到期。
type Stats struct {
	LiveRuns, RunRecords, GrantRecords, BindingWatermarks int
	FramesPushed, StreamFailures, WorldFailures           uint64
}

// WorldInputCounts 是跨局的进程内累计值，包含已结束/已回收的局；不返回逐局标识。
// 合并与局回收共用 h.mu，同一局不会在 live 和 finished 中重复或漏计。
func (h *Host) WorldInputCounts() fpsroom.WorldInputCounts {
	h.mu.Lock()
	defer h.mu.Unlock()
	totals := h.finishedInputs
	for _, r := range h.runs {
		if r.world != nil {
			addWorldInputs(&totals, r.world.WorldInputCounts())
		}
	}
	return totals
}

func addWorldInputs(dst *fpsroom.WorldInputCounts, src fpsroom.WorldInputCounts) {
	for i, v := range src {
		dst[i] += v
	}
}

func (h *Host) Stats() Stats {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.collect(time.Now().UnixMilli())
	return Stats{LiveRuns: h.live, RunRecords: len(h.runs), GrantRecords: h.leases, BindingWatermarks: len(h.high), FramesPushed: h.framesPushed.Load(), StreamFailures: h.streamFailures.Load(), WorldFailures: h.worldFailures.Load()}
}

// Close 停止准入，取消所有世界和推送，在给定期限内等待回收；可按原 Host 重试。
func (h *Host) Close(ctx context.Context) error {
	if ctx == nil {
		return ErrInvalid
	}
	h.mu.Lock()
	h.closed = true
	for _, r := range h.runs {
		if r.cancel != nil {
			r.cancel()
		}
	}
	h.mu.Unlock()
	return h.pool.StopWithContext(ctx)
}

func (h *Host) check(g Grant) error {
	if g.Instance != h.cfg.Instance {
		return ErrOwner
	}
	if g.Group != sessroute.Group || g.Profile != h.cfg.Profile || !text(g.Ref.ID) || !text(g.GrantID) || !text(g.AdmissionID) || g.AdmissionID == g.GrantID || g.Ref.Epoch == 0 || g.Version == 0 || g.Version == ^uint64(0) || g.Seat == 0 || g.UntilUnixMilli <= 0 || g.Binding.Validate() != nil {
		return ErrInvalid
	}
	return nil
}
func (h *Host) lookup(g Grant) (*run, error) {
	if h.closed {
		return nil, ErrClosed
	}
	r := h.runs[g.Ref.ID]
	if r == nil || r.ref != g.Ref {
		return nil, ErrEnded
	}
	if r.spec.Seats[g.Binding.PlayerID] != g.Seat {
		return nil, ErrMember
	}
	if r.spec.UntilUnixMilli < g.UntilUnixMilli {
		return nil, ErrInvalid
	}
	return r, nil
}

// 已发过 Ref 的旧局上尚可能到达更老的控制意图。绑定的版本高水位须覆盖
// 这些局的绝对寿命，而不能仅保留到最新 Grant 的截止时间。
func (h *Host) mark(g Grant) {
	until := max(g.UntilUnixMilli, h.high[g.Binding].until)
	for _, r := range h.runs {
		if !r.frozen {
			until = max(until, r.spec.UntilUnixMilli)
		}
	}
	h.high[g.Binding] = watermark{g.Version, until, g}
}

// SeatGrant 是不改变运行状态的精确查询，包括故障或未知安装；不能用此查询
// 本身替代 Game 对新绑定、业务轮次、本席归属的重连检查。
func (h *Host) SeatGrant(ctx context.Context, s Spec, ref Ref, playerID int64) (Grant, bool, error) {
	if err := req(ctx); err != nil {
		return Grant{}, false, err
	}
	if err := h.validate(s); err != nil {
		return Grant{}, false, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return Grant{}, false, ErrClosed
	}
	r := h.runs[s.ID]
	if r == nil || ref.Epoch == 0 || r.ref != ref || r.frozen || time.Now().UnixMilli() >= r.spec.UntilUnixMilli {
		return Grant{}, false, ErrEnded
	}
	if !equal(s, r.spec) {
		return Grant{}, false, ErrInvalid
	}
	seat := r.spec.Seats[playerID]
	if seat == 0 {
		return Grant{}, false, ErrMember
	}
	for _, l := range r.leases {
		if l.g.Seat == seat && !l.revoked {
			return l.g, true, nil
		}
	}
	return Grant{}, false, nil
}
