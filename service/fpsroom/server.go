// Package fpsroom 将一个 fpsarena.World 托管在单 owner 上，通过有界的独立 TCP 流向各席位发布复制更新。
package fpsroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fixedstep"
)

const handshakeTimeout = 3 * time.Second
const inputDepth = 8

// NavigationHooks 是可选的房间内对象，不是框架 service。Manager 的创建/关闭由房间宿主负责。
// Before/After 在同一 owner 上共享该 tick 唯一 Pin；不得等待 worker，也不得把 World 指针交给后台。
// 导航结果不取代权威碰撞；原 Switchyard 路网不会因为装上此 hook 自动变成导入关卡。
type NavigationHooks struct {
	Manager *navmanager.Manager
	// RequireWalkSurface 要求导入关卡在物理步与业务 hook 前绑定本 tick 的行走面。
	// 初始面不适配则 New 失败；运行中换版不适配则停止房间，不发布该步。
	RequireWalkSurface bool
	Before             func(next uint64, w *fpsarena.World, mapAtTick *navmanager.Snapshot)
	After              func(s fpsarena.Snapshot, mapAtTick *navmanager.Snapshot)
}

type Config struct {
	Navigation  *NavigationHooks // nil 保持旧导航路径，不启用导航 worker 或走面守护。
	Scenario    fpsarena.Scenario
	Mode        fpsrep.Mode       // 缺省 TieredDelta。
	Tokens      map[string]uint64 // 可信的一对一 token -> 连接 ID；默认 ID 即 Player.ID。
	nativeSeats []uint64          // 仅 NewAuthority 的原生模式，不启动 TCP listener。
	// ReadOnlyViews 显式授权 103..200 中非玩家的连接 ID 订阅世界中已有的 1 或 2 席。
	// New 复制两张表；客户端不能选视角、提交观察席输入或取得当事人事件。
	ReadOnlyViews map[uint64]uint64
	Start         <-chan struct{} // 非 nil 时等待关闭/信号才启钟；不阻塞欢迎帧。
	// 两个可信、同步 owner hook 都不得执行阻塞 I/O。世界指针不可留存或跨 goroutine 使用。
	BeforeStep func(next uint64, w *fpsarena.World)
	// 每个已完成步均调用，先于构建共享索引与任何本步分发；快照只读。
	OnSnapshot   func(s fpsarena.Snapshot)
	Telemetry    *Telemetry    // nil: normal room; no per-tick or writer instrumentation
	QueueDepth   int           // 每连接待发送发布数；0 = 8，允许 1..32（另有正在编码/写出的 1 帧）。
	WriteTimeout time.Duration // 每帧，0 = 1s，最大 10s。
}

type join struct {
	peer  *peer
	reply chan admission // 容量 1；owner 从不等待握手写出。
}
type admission struct {
	accepted  bool
	watermark uint32
}

type shotBatch struct {
	items  []fpsarena.ExecutedShot // immutable shared slice; no per-connection world copy
	viewer fpsarena.Vec3
}
type publication struct {
	index  *fpsrep.Index
	source int64
	events []fpsarena.Event
	shots  *[2]shotBatch // odd, even; never allocated on legacy streams
}
type peer struct {
	id, view uint64 // 身份用于接纳/回连；视角只用于复制及表现。
	graphics bool
	parked   bool // s.mu; 原生席已读取权威水位，但 Ready 前不采集输入、事件或复制。
	link     *linkCounters
	oddShots shotBatch // owner only; never inherited on reconnect
	ctx      context.Context
	cancel   context.CancelFunc
	in       chan fpsarena.Input
	out      chan publication
	odd      []fpsarena.Event // owner 专有；仅参与事件，下一偶数步转交给 writer。
}

func (p *peer) readOnly() bool { return p.id != p.view }

type Server struct {
	cfg         Config
	world       *fpsarena.World
	walkPin     *navmanager.Snapshot // New 后仅 owner 写；Mesh() 每次返回新 header，按快照身份判换版。
	epoch       uint64
	joins       chan join
	started     atomic.Bool
	mu          sync.Mutex // 座席身份/所有权边界；锁内不做网络 I/O、编码或 hook。
	active      map[uint64]*peer
	stopped     map[uint64]bool // socket ended: owner cancels persistent traversal at the next step
	ids         []uint64
	dropped     atomic.Uint64
	worldInputs WorldInputCounts   // s.mu; written only at actual player dequeue
	transport   *transportCounters // nil unless instrumentation was explicitly requested
	links       []linkCounters     // nil unless PerLink; fixed in sorted s.ids order across reconnects
}

// New 建立单区世界；一个 Server 实例只允许 Serve 一次。
func New(cfg Config) (*Server, error) {
	var walkPin *navmanager.Snapshot
	if h := cfg.Navigation; h != nil {
		pin := h.Manager.Pin()
		if pin == nil || (!h.RequireWalkSurface && h.Before == nil && h.After == nil) {
			return nil, errors.New("fpsroom: navigation requires an initialized manager and a tick hook or walk surface guard")
		}
		if h.RequireWalkSurface {
			walkPin = pin
		}
		frozen := *h
		cfg.Navigation = &frozen
	}
	if cfg.Mode == "" {
		cfg.Mode = fpsrep.TieredDelta
	}
	switch cfg.Mode {
	case fpsrep.GlobalFull, fpsrep.AOIFull, fpsrep.AOIDelta, fpsrep.TieredDelta:
	default:
		return nil, errors.New("fpsroom: invalid mode")
	}
	if cfg.QueueDepth == 0 {
		cfg.QueueDepth = 8
	}
	if cfg.WriteTimeout == 0 {
		cfg.WriteTimeout = time.Second
	}
	if cfg.QueueDepth < 1 || cfg.QueueDepth > 32 || cfg.WriteTimeout <= 0 || cfg.WriteTimeout > 10*time.Second {
		return nil, errors.New("fpsroom: invalid queue or timeout")
	}
	if (len(cfg.Tokens) == 0) == (len(cfg.nativeSeats) == 0) || (len(cfg.nativeSeats) != 0 && len(cfg.ReadOnlyViews) != 0) {
		return nil, errors.New("fpsroom: exactly one TCP token table or native seat roster is required")
	}
	w, e := fpsarena.NewWorld(cfg.Scenario)
	if e != nil {
		return nil, e
	}
	if walkPin != nil {
		if err := w.SetImportedWalkMesh(walkPin.Mesh()); err != nil {
			return nil, fmt.Errorf("fpsroom: initial walk surface revision %d: %w", walkPin.Revision(), err)
		}
	}
	live := map[uint64]bool{}
	initial := w.Snapshot()
	for _, v := range initial.Entities {
		if v.Kind == fpsarena.Player {
			live[v.ID] = true
		}
	}
	var views map[uint64]uint64
	if len(cfg.ReadOnlyViews) != 0 {
		views = make(map[uint64]uint64)
		for id, view := range cfg.ReadOnlyViews {
			if id < 103 || id > 200 || live[id] || (view != 1 && view != 2) || !live[view] {
				return nil, errors.New("fpsroom: invalid read-only connection ID or view")
			}
			views[id] = view
		}
	}
	tokens := make(map[string]uint64, len(cfg.Tokens))
	ids := make([]uint64, 0, len(cfg.Tokens)+len(cfg.nativeSeats))
	for _, id := range cfg.nativeSeats {
		if !live[id] {
			return nil, errors.New("fpsroom: unknown native seat")
		}
		ids = append(ids, id)
	}
	cfg.nativeSeats = slices.Clone(cfg.nativeSeats)
	for t, id := range cfg.Tokens {
		if !validToken(t) || (!live[id] && views[id] == 0) {
			return nil, errors.New("fpsroom: invalid token or unknown connection ID")
		}
		tokens[t] = id
		ids = append(ids, id)
	}
	cfg.Tokens, cfg.ReadOnlyViews = tokens, views
	slices.Sort(ids)
	for i := 1; i < len(ids); i++ {
		if ids[i-1] == ids[i] {
			return nil, errors.New("fpsroom: duplicate connection ID")
		}
	}
	for id := range views {
		if _, ok := slices.BinarySearch(ids, id); !ok {
			return nil, errors.New("fpsroom: read-only connection ID requires a token")
		}
	}
	s := &Server{cfg: cfg, world: w, walkPin: walkPin, epoch: initial.Epoch, joins: make(chan join, len(ids)+8), ids: ids, active: make(map[uint64]*peer), stopped: make(map[uint64]bool)}
	if cfg.Telemetry != nil {
		s.transport = new(transportCounters)
		if cfg.Telemetry.PerLink {
			s.links = make([]linkCounters, len(ids))
		}
	}
	return s, nil
}

// Serve 接管监听器。取消 ctx 会关闭监听器和所有连接、解除阻塞并等待它们退出；正常取消返回 nil。
func (s *Server) Serve(ctx context.Context, ln net.Listener) (err error) {
	if len(s.cfg.nativeSeats) != 0 {
		return errors.New("fpsroom: native world cannot serve TCP")
	}
	if ln == nil {
		return errors.New("fpsroom: listener required")
	}
	if !s.started.CompareAndSwap(false, true) {
		return errors.New("fpsroom: server already served")
	}
	run, cancel := context.WithCancel(ctx)
	closed := closeOnCancel(run, ln)
	lanes := newRoomIO(len(s.ids) + 8)
	// Stop 等回 accept 与全部 I/O 后才读取 accErr。无论哪边先结束，都唤醒另一边。
	var accErr error
	defer func() {
		cancel()
		<-closed
		lanes.pool.Stop()
		s.joins = nil // 单次 Serve 已结束，释放 owner 中止时还未处理的入场请求。
		if err == nil {
			err = accErr
		}
	}()
	if err := lanes.pool.TryDispatch(0, func() {
		defer cancel()
		accErr = s.accept(run, ln, lanes)
	}); err != nil {
		return err
	}
	return s.simulate(run) // Serve 的调用者是唯一 world owner；绝不重试半个 tick。
}

// core 会隔离任务 panic，但 authority / listener 退出必须向 Serve 返回原因。
func catchRoomPanic(where string, err *error) {
	if v := recover(); v != nil {
		*err = fmt.Errorf("fpsroom: %s panic: %v", where, v)
	}
}

func (s *Server) accept(ctx context.Context, ln net.Listener, lanes *roomIO) (err error) {
	defer catchRoomPanic("accept", &err)
	for {
		c, e := ln.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		if err := lanes.sessions.Dispatch("", lanes.start, func() { s.session(ctx, c, lanes) }); err != nil {
			if m := s.transport; m != nil {
				m.refused.Add(1)
			}
			closeRoomIO(c)
		}
	}
}
func (s *Server) session(parent context.Context, c net.Conn, lanes *roomIO) {
	ctx, cancel := context.WithCancel(parent)
	closed := closeOnCancel(ctx, c)
	defer func() { cancel(); <-closed }()
	if e := c.SetDeadline(time.Now().Add(handshakeTimeout)); e != nil {
		return
	}
	tok, kind, e := readFrameEither(c, hello, shotHello, maxToken)
	if e != nil {
		if m := s.transport; m != nil {
			m.refused.Add(1)
		}
		return
	}
	id, ok := s.cfg.Tokens[string(tok)]
	if !ok {
		if m := s.transport; m != nil {
			m.refused.Add(1)
		}
		return
	}
	p := &peer{id: id, view: id, graphics: kind == shotHello, ctx: ctx, cancel: cancel, out: make(chan publication, s.cfg.QueueDepth)}
	if view, ok := s.cfg.ReadOnlyViews[id]; ok {
		p.view = view
	} else {
		p.in = make(chan fpsarena.Input, inputDepth)
	}
	if s.links != nil {
		i, _ := slices.BinarySearch(s.ids, id) // New checks one token per ID.
		p.link = &s.links[i]
	}
	defer func() {
		s.mu.Lock()
		if s.active[id] == p {
			delete(s.active, id)
			if !p.readOnly() {
				s.stopped[id] = true
			}
		}
		s.mu.Unlock()
	}()
	r := join{peer: p, reply: make(chan admission, 1)}
	select {
	case s.joins <- r:
	case <-ctx.Done():
		return
	}
	var a admission
	select {
	case a = <-r.reply:
	case <-ctx.Done():
		return
	}
	if !a.accepted {
		if m := s.transport; m != nil {
			m.refused.Add(1)
		}
		return
	}
	if m := s.transport; m != nil {
		defer m.ended.Add(1)
	}
	welcomeKind := welcome
	if p.graphics {
		welcomeKind = shotWelcome
	}
	b := frame(welcomeKind, 20)
	be.PutUint64(b[5:], p.view)
	be.PutUint64(b[13:], s.epoch)
	be.PutUint32(b[21:], a.watermark)
	if writeAll(c, b) != nil || c.SetDeadline(time.Time{}) != nil {
		return
	}
	done := make(chan struct{})
	if err := lanes.start(func() {
		defer close(done)
		defer cancel() // writer 出错或 panic 也唤醒阻塞的 reader。
		s.writePeer(c, p)
	}); err != nil {
		return
	}
	defer func() { cancel(); <-done }() // reader panic 同样先等回 writer，才可释放 session 名额。
	s.readPeer(c, p)
}
func (s *Server) readPeer(c net.Conn, p *peer) {
	// 空闲玩家不必心跳。收到首字节后限时读完固定长度，不允许客户端声明任意长度分配。
	var r io.Reader = c
	if p.link != nil {
		r = measuredReader{r: c, bytes: &p.link.readBytes}
	}
	var b [5 + inputSize]byte
	for {
		if p.ctx.Err() != nil {
			return
		}
		if _, e := io.ReadFull(r, b[:1]); e != nil {
			return
		}
		if c.SetReadDeadline(time.Now().Add(handshakeTimeout)) != nil {
			return
		}
		if _, e := io.ReadFull(r, b[1:5]); e != nil || be.Uint32(b[:4]) != inputSize+1 || b[4] != inputMsg {
			return
		}
		if _, e := io.ReadFull(r, b[5:]); e != nil {
			return
		}
		// 观察连接没有控制通道；收到输入即关闭，绝不借用视角席的权限。
		if p.readOnly() || c.SetReadDeadline(time.Time{}) != nil {
			return
		}
		in, e := parseInput(b[5:], s.cfg.Scenario.AllowSprint)
		if e != nil {
			return
		}
		select {
		case <-p.ctx.Done():
			return
		case p.in <- in:
		default:
			if m := s.transport; m != nil {
				m.overflow.Add(1)
			}
			return
		}
	}
}
func (s *Server) writePeer(c net.Conn, p *peer) {
	var enc fpsrep.Encoder
	var dst io.Writer = c
	var encodeNS, frames *atomic.Uint64
	if m := s.transport; m != nil {
		var counter *atomic.Uint64
		if p.link != nil {
			counter, encodeNS, frames = &p.link.writeBytes, &p.link.encodeNS, &p.link.framesEncoded
		} else {
			counter, encodeNS, frames = &m.otherBytes, &m.encodeNS, &m.framesEncoded
			if p.id <= s.cfg.Telemetry.FirstGroupLastSeat {
				counter = &m.firstBytes
			}
		}
		dst = measuredWriter{w: c, bytes: counter}
	}
	for {
		select {
		case <-p.ctx.Done():
			return
		case job := <-p.out:
			if p.ctx.Err() != nil {
				return
			}
			var encodeStart time.Time
			if encodeNS != nil {
				encodeStart = time.Now()
			}
			b, e := s.encodePeer(&enc, p, job)
			if e != nil {
				return
			}
			if encodeNS != nil {
				encodeNS.Add(uint64(time.Since(encodeStart)))
				frames.Add(1)
			}
			if c.SetWriteDeadline(time.Now().Add(s.cfg.WriteTimeout)) != nil {
				return
			}
			if writeAll(dst, b) != nil {
				return
			}
		}
	}
}

// admit 只在物理步之间运行；座席确认与读取该席已接纳序号是同一个 owner 操作。
func (s *Server) admit(r join) {
	p := r.peer
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.ctx.Err() != nil {
		r.reply <- admission{}
		return
	}
	if old := s.active[p.id]; old != nil && old.ctx.Err() == nil {
		r.reply <- admission{}
		return
	}
	var watermark uint32
	if !p.readOnly() {
		if s.stopped[p.id] || s.active[p.id] != nil {
			s.world.CancelSeatTraversal(p.id)
			delete(s.stopped, p.id)
		}
		watermark = s.world.LastAcceptedSeq(p.id)
	}
	s.active[p.id] = p
	if m := s.transport; m != nil {
		m.admitted.Add(1)
	}
	r.reply <- admission{accepted: true, watermark: watermark}
}
func (s *Server) simulate(ctx context.Context) (err error) {
	defer catchRoomPanic("owner", &err)
	if !s.awaitWorldStart(ctx) {
		return nil
	}
	clock, err := fixedstep.New(fpsarena.SimHz)
	if err != nil {
		return err
	}
	initial := s.world.Snapshot()
	if m := s.cfg.Telemetry; m != nil && m.OnStart != nil {
		m.OnStart(initial, clock.Origin())
	}
	return clock.Run(ctx, initial.Tick, s.onWorldTick)
}
func (s *Server) drain() (graphics bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.ids {
		if s.stopped[id] {
			s.world.CancelSeatTraversal(id)
			delete(s.stopped, id)
		}
		p := s.active[id]
		if p == nil || p.parked || p.ctx.Err() != nil || p.expired() {
			continue
		}
		graphics = graphics || p.graphics
		select {
		case in := <-p.in:
			outcome, _ := s.world.SubmitClassified(id, in)
			s.worldInputs[outcome]++
		default:
		}
	}
	return graphics
}
func (s *Server) publishStep(events []fpsarena.Event, stamp int64, idx *fpsrep.Index, shots []fpsarena.ExecutedShot, entities []fpsarena.Entity) {
	s.mu.Lock()
	defer s.mu.Unlock()
	route := func(id uint64, v fpsarena.Event) {
		if p := s.active[id]; p != nil && !p.parked && !p.readOnly() && p.ctx.Err() == nil {
			if len(p.odd) >= maxEvents {
				s.dropped.Add(1)
				p.cancel()
				return
			}
			p.odd = append(p.odd, v)
		}
	}
	for _, v := range events {
		route(v.Actor, v)
		if v.Target != v.Actor {
			route(v.Target, v)
		}
	}
	if idx == nil && len(shots) == 0 {
		return
	}
	for _, p := range s.active {
		if p.parked || p.ctx.Err() != nil {
			continue
		}
		var batch shotBatch
		if p.graphics && len(shots) > 0 {
			// fpsarena's immutable snapshot starts with all seats in ID order.
			batch = shotBatch{items: shots, viewer: entities[p.view-1].Pos}
		}
		if idx == nil {
			if p.graphics {
				p.oddShots = batch
			}
			continue
		}
		job := publication{index: idx, source: stamp, events: p.odd}
		if len(p.oddShots.items) != 0 || len(batch.items) != 0 {
			job.shots = &[2]shotBatch{p.oddShots, batch}
			p.oddShots = shotBatch{}
		}
		p.odd = nil
		select {
		case p.out <- job:
		default:
			s.dropped.Add(1)
			p.cancel()
		}
	}
}

// QueueDisconnects 统计待发队列或单窗口事件上限触发的断连（不含 TCP 错误/写超时）。
func (s *Server) QueueDisconnects() uint64 { return s.dropped.Load() }

// RejectedInputs 是权威世界拒绝的输入数；协议错误或连接级超量在入队前断开。
func (s *Server) RejectedInputs() uint64 { return s.WorldInputCounts().Rejected() }
