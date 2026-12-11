package fpsroom

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

// NativeWorld 将同一权威模拟与 TCP 入口互斥地交给可信宿主。没有监听器或
// 可交换的外部凭据；只有预先配置的可玩席可登记。Run 必须由宿主管理生命周期。
type NativeWorld struct {
	server  *Server
	running atomic.Bool
	done    chan struct{}
}

func (s *Server) Native() (*NativeWorld, error) {
	if !s.started.CompareAndSwap(false, true) {
		return nil, errors.New("fpsroom: world already served")
	}
	return &NativeWorld{server: s, done: make(chan struct{})}, nil
}
func (n *NativeWorld) Run(ctx context.Context) error {
	if !n.running.CompareAndSwap(false, true) {
		return errors.New("fpsroom: native world already started")
	}
	defer close(n.done)
	defer func() {
		s := n.server
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, p := range s.active {
			p.cancel()
		}
	}()
	return n.server.simulate(ctx)
}

// NativeSeat 是一次预留的对象身份，而不是可指向新连接的席号。
type NativeSeat struct {
	world     *NativeWorld
	p         *peer
	streaming atomic.Bool
}

// Reserve 的 life 是预留生命周期（不是 RPC 请求上下文）。在唯一 world owner
// 上、两个物理步之间取得的 Welcome 才是真正的断线恢复水位。此时不产生复制。
func (n *NativeWorld) Reserve(life context.Context, seat uint64, shots bool) (*NativeSeat, Welcome, error) {
	s := n.server
	if _, ok := slices.BinarySearch(s.ids, seat); !ok || s.cfg.ReadOnlyViews[seat] != 0 {
		return nil, Welcome{}, errWire
	}
	ctx, cancel := context.WithCancel(life)
	p := &peer{id: seat, view: seat, graphics: shots, parked: true, ctx: ctx, cancel: cancel, in: make(chan fpsarena.Input, inputDepth), out: make(chan publication, s.cfg.QueueDepth)}
	ns := &NativeSeat{world: n, p: p}
	success := false
	defer func() {
		if !success {
			ns.Close()
		}
	}()
	j := join{peer: p, reply: make(chan admission, 1)}
	select {
	case <-n.done:
		return nil, Welcome{}, errors.New("fpsroom: native world stopped")
	case <-ctx.Done():
		return nil, Welcome{}, ctx.Err()
	case s.joins <- j:
	}
	select {
	case <-n.done:
		return nil, Welcome{}, errors.New("fpsroom: native world stopped")
	case <-ctx.Done():
		return nil, Welcome{}, ctx.Err()
	case a := <-j.reply:
		if !a.accepted {
			return nil, Welcome{}, errors.New("fpsroom: seat unavailable")
		}
		success = true
		return ns, Welcome{Seat: seat, Epoch: s.epoch, LastAcceptedSeq: a.watermark}, nil
	}
}

// Close 的屏障与 drain 的 World.Submit 共用同一把锁，返回后不能再提交旧输入。
func (v *NativeSeat) Close() {
	s, p := v.world.server, v.p
	s.mu.Lock()
	defer s.mu.Unlock()
	p.cancel()
	if s.active[p.id] == p {
		delete(s.active, p.id)
		s.stopped[p.id] = true
	}
}
func (v *NativeSeat) Input(body []byte) error {
	s, p := v.world.server, v.p
	in, err := parseInput(body, s.cfg.Scenario.AllowSprint)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p.parked || p.ctx.Err() != nil || s.active[p.id] != p {
		return context.Canceled
	}
	select {
	case p.in <- in:
		return nil
	default:
		p.cancel()
		return errors.New("fpsroom: native input queue full")
	}
}

// Stream 仅能启动一次，专用编码器从完整基线开始。push 所得 body 与对应 TCP
// 帧除去五字节 framing 后逐字节相同，可由适配器持有。失败终止，不跳增量。
func (v *NativeSeat) Stream(push func(context.Context, []byte) error) error {
	if !v.streaming.CompareAndSwap(false, true) || push == nil {
		return errors.New("fpsroom: invalid native stream")
	}
	defer v.Close()
	s, p := v.world.server, v.p
	s.mu.Lock()
	if p.ctx.Err() != nil || s.active[p.id] != p {
		s.mu.Unlock()
		return context.Canceled
	}
	p.parked = false
	s.mu.Unlock()
	var enc fpsrep.Encoder
	for {
		select {
		case <-v.world.done:
			return context.Canceled
		case <-p.ctx.Done():
			return p.ctx.Err()
		case job := <-p.out:
			if err := p.ctx.Err(); err != nil {
				return err
			}
			b, err := s.encodePeer(&enc, p, job)
			if err != nil {
				return err
			}
			if err = push(p.ctx, b[5:]); err != nil {
				return err
			}
		}
	}
}

func (s *Server) encodePeer(enc *fpsrep.Encoder, p *peer, job publication) ([]byte, error) {
	rep, err := enc.Encode(job.index, p.view, s.cfg.Mode)
	if err != nil {
		return nil, err
	}
	if !p.graphics {
		return updateFrame(job.source, rep, job.events)
	}
	var shots []fpsarena.Shot
	if job.shots != nil {
		for _, batch := range job.shots {
			for _, action := range batch.items {
				if v, ok := enc.ProjectShot(job.index, action, batch.viewer); ok {
					shots = append(shots, v)
				}
			}
		}
	}
	return encodeUpdate(job.source, rep, job.events, true, shots)
}

// 示例 TCP 席通常没有绝对寿命；原生授权到了截止点，即使计时器的取消通知尚未
// 被调度，队列里未提交的意图也不能再进入模拟。
func (p *peer) expired() bool { d, ok := p.ctx.Deadline(); return ok && !time.Now().Before(d) }
