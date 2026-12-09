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
)

const handshakeTimeout = 3 * time.Second
const inputDepth = 8

type Config struct {
	Scenario fpsarena.Scenario
	Mode     fpsrep.Mode       // 缺省 TieredDelta。
	Tokens   map[string]uint64 // 预配置的一对一 token -> Player.ID；New 复制此表。
	Start    <-chan struct{}   // 非 nil 时等待关闭/信号才启钟；不阻塞欢迎帧。
	// 两个可信、同步 owner hook 都不得执行阻塞 I/O。世界指针不可留存或跨 goroutine 使用。
	BeforeStep func(next uint64, w *fpsarena.World)
	// 每个已完成步均调用，先于构建共享索引与任何本步分发；快照只读。
	OnSnapshot   func(s fpsarena.Snapshot)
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

type publication struct {
	index  *fpsrep.Index
	source int64
	events []fpsarena.Event
}
type peer struct {
	seat   uint64
	ctx    context.Context
	cancel context.CancelFunc
	in     chan fpsarena.Input
	out    chan publication
	odd    []fpsarena.Event // owner 专有；仅参与事件，下一偶数步转交给 writer。
}
type Server struct {
	cfg      Config
	world    *fpsarena.World
	epoch    uint64
	joins    chan join
	started  atomic.Bool
	mu       sync.Mutex // 座席身份/所有权边界；锁内不做网络 I/O、编码或 hook。
	active   map[uint64]*peer
	ids      []uint64
	dropped  atomic.Uint64
	rejected atomic.Uint64
}

// New 建立单区世界；一个 Server 实例只允许 Serve 一次。
func New(cfg Config) (*Server, error) {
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
	if len(cfg.Tokens) == 0 {
		return nil, errors.New("fpsroom: token table is required")
	}
	w, e := fpsarena.NewWorld(cfg.Scenario)
	if e != nil {
		return nil, e
	}
	live := map[uint64]bool{}
	initial := w.Snapshot()
	for _, v := range initial.Entities {
		if v.Kind == fpsarena.Player {
			live[v.ID] = true
		}
	}
	tokens := make(map[string]uint64, len(cfg.Tokens))
	ids := make([]uint64, 0, len(cfg.Tokens))
	for t, id := range cfg.Tokens {
		if !validToken(t) || !live[id] || id == 0 {
			return nil, errors.New("fpsroom: invalid token, missing or duplicate seat")
		}
		delete(live, id)
		tokens[t] = id
		ids = append(ids, id)
	}
	cfg.Tokens = tokens
	slices.Sort(ids)
	return &Server{cfg: cfg, world: w, epoch: initial.Epoch, joins: make(chan join, len(ids)+8), ids: ids, active: make(map[uint64]*peer)}, nil
}

// Serve 接管监听器。取消 ctx 会关闭监听器和所有连接、解除阻塞并等待它们退出；正常取消返回 nil。
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	if ln == nil {
		return errors.New("fpsroom: listener required")
	}
	if !s.started.CompareAndSwap(false, true) {
		return errors.New("fpsroom: server already served")
	}
	run, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(run, func() { ln.Close() })
	var wg sync.WaitGroup
	accepted := make(chan error, 1)
	go func() { err := s.accept(run, ln, &wg); accepted <- err; cancel() }()
	err := s.simulate(run)
	cancel()
	ln.Close()
	accErr := <-accepted
	wg.Wait()
	stop()
	if err != nil {
		return err
	}
	return accErr
}
func (s *Server) accept(ctx context.Context, ln net.Listener, wg *sync.WaitGroup) error {
	slots := make(chan struct{}, len(s.ids)+8)
	for {
		c, e := ln.Accept()
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			return e
		}
		select {
		case slots <- struct{}{}:
			wg.Add(1)
			go func() { defer wg.Done(); defer func() { <-slots }(); s.session(ctx, c) }()
		default:
			c.Close()
		}
	}
}
func (s *Server) session(parent context.Context, c net.Conn) {
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer func() { cancel(); c.Close(); stop() }()
	if e := c.SetDeadline(time.Now().Add(handshakeTimeout)); e != nil {
		return
	}
	tok, e := readFrame(c, hello, maxToken)
	if e != nil {
		return
	}
	seat, ok := s.cfg.Tokens[string(tok)]
	if !ok {
		return
	}
	p := &peer{seat: seat, ctx: ctx, cancel: cancel, in: make(chan fpsarena.Input, inputDepth), out: make(chan publication, s.cfg.QueueDepth)}
	defer func() {
		s.mu.Lock()
		if s.active[seat] == p {
			delete(s.active, seat)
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
		return
	}
	b := frame(welcome, 20)
	be.PutUint64(b[5:], seat)
	be.PutUint64(b[13:], s.epoch)
	be.PutUint32(b[21:], a.watermark)
	if writeAll(c, b) != nil || c.SetDeadline(time.Time{}) != nil {
		return
	}
	done := make(chan struct{})
	go func() { defer close(done); defer cancel(); s.writePeer(c, p) }()
	s.readPeer(c, p)
	cancel()
	<-done
}
func (s *Server) readPeer(c net.Conn, p *peer) {
	// 空闲玩家不必心跳。收到首字节后限时读完固定长度，不允许客户端声明任意长度分配。
	var b [5 + inputSize]byte
	for {
		if _, e := io.ReadFull(c, b[:1]); e != nil {
			return
		}
		if c.SetReadDeadline(time.Now().Add(handshakeTimeout)) != nil {
			return
		}
		if _, e := io.ReadFull(c, b[1:5]); e != nil || be.Uint32(b[:4]) != inputSize+1 || b[4] != inputMsg {
			return
		}
		if _, e := io.ReadFull(c, b[5:]); e != nil {
			return
		}
		if c.SetReadDeadline(time.Time{}) != nil {
			return
		}
		in, e := parseInput(b[5:])
		if e != nil {
			return
		}
		select {
		case <-p.ctx.Done():
			return
		case p.in <- in:
		default:
			return
		}
	}
}
func (s *Server) writePeer(c net.Conn, p *peer) {
	var enc fpsrep.Encoder
	for {
		select {
		case <-p.ctx.Done():
			return
		case job := <-p.out:
			if p.ctx.Err() != nil {
				return
			}
			rep, e := enc.Encode(job.index, p.seat, s.cfg.Mode)
			if e != nil {
				return
			}
			b, e := updateFrame(job.source, rep, job.events)
			if e != nil {
				return
			}
			if c.SetWriteDeadline(time.Now().Add(s.cfg.WriteTimeout)) != nil {
				return
			}
			if writeAll(c, b) != nil {
				return
			}
		}
	}
}

// deadline 用单调时钟从同一原点计算，60 步恰好一秒。落后时逐步追赶，不伪造 tick、不丢物理步。
func deadline(start time.Time, n uint64) time.Time {
	return start.Add(time.Duration(n/fpsarena.SimHz)*time.Second + time.Duration(n%fpsarena.SimHz)*time.Second/fpsarena.SimHz)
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
	if old := s.active[p.seat]; old != nil && old.ctx.Err() == nil {
		r.reply <- admission{}
		return
	}
	s.active[p.seat] = p
	r.reply <- admission{accepted: true, watermark: s.world.LastAcceptedSeq(p.seat)}
}
func (s *Server) simulate(ctx context.Context) error {
gate:
	for s.cfg.Start != nil {
		select {
		case <-ctx.Done():
			return nil
		case r := <-s.joins:
			s.admit(r)
		case <-s.cfg.Start:
			break gate
		}
	}
	start := time.Now()
	timer := time.NewTimer(time.Hour)
	defer timer.Stop()
	first := s.world.Snapshot().Tick
	for n := uint64(1); ; n++ {
		if ctx.Err() != nil {
			return nil
		}
		until := deadline(start, n)
		for wait := time.Until(until); wait > 0; wait = time.Until(until) {
			timer.Reset(wait)
			select {
			case <-ctx.Done():
				return nil
			case r := <-s.joins:
				s.admit(r)
			case <-timer.C:
			}
		}
		// 超期追赶时也给一次握手机会；不能靠入场请求饿死物理步。
		select {
		case r := <-s.joins:
			s.admit(r)
		default:
		}
		s.drain()
		if h := s.cfg.BeforeStep; h != nil {
			h(first+n, s.world)
		}
		stamp := time.Now().UnixNano()
		snap := s.world.Step()
		if snap.Tick != first+n {
			return fmt.Errorf("fpsroom: expected tick %d, got %d", first+n, snap.Tick)
		}
		if h := s.cfg.OnSnapshot; h != nil {
			h(snap)
		}
		var idx *fpsrep.Index
		if snap.Tick%2 == 0 {
			var e error
			idx, e = fpsrep.Build(snap)
			if e != nil {
				return e
			}
		}
		s.publish(snap.Events, stamp, idx)
	}
}
func (s *Server) drain() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range s.ids {
		p := s.active[id]
		if p == nil || p.ctx.Err() != nil {
			continue
		}
		select {
		case in := <-p.in:
			if e := s.world.Submit(id, in); e != nil {
				s.rejected.Add(1)
			}
		default:
		}
	}
}
func (s *Server) publish(events []fpsarena.Event, stamp int64, idx *fpsrep.Index) {
	s.mu.Lock()
	defer s.mu.Unlock()
	route := func(id uint64, v fpsarena.Event) {
		if p := s.active[id]; p != nil && p.ctx.Err() == nil {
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
	if idx == nil {
		return
	}
	for _, p := range s.active {
		if p.ctx.Err() != nil {
			continue
		}
		job := publication{index: idx, source: stamp, events: p.odd}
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
func (s *Server) RejectedInputs() uint64 { return s.rejected.Load() }
