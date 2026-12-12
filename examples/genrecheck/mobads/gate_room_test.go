//go:build mobagate

package mobads

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

// 一个 owner 串行处理 Join、入队、关闭和 tick；各 Gate dispatch worker 不碰 room。
// 无客户端请求回执：Full 是 Join 成功的证据，生效序号及状态变化才是输入反馈。
type gateDS struct {
	calls  chan func(*gateRoomOwner)
	leaves chan gateway.Binding
	ctx    context.Context
	cancel context.CancelCauseFunc
	done   chan struct{}
	// owner 退出后才读，由 done 发布。
	final gateRoomStats
	err   error
}

type gateRoomPeer struct {
	binding  gateway.Binding
	receiver uint64
	stream   stream
	pending  []intent
}

type gateRoomStats struct {
	Joins            uint64    `json:"joins"` // 已准入 Full，含重连，不含重复 Join。
	RepeatedJoins    uint64    `json:"repeated_joins"`
	Reconnects       uint64    `json:"reconnects"`
	Scheduled        uint64    `json:"scheduled"` // 已匹配到入场席位，等待房间队列准入（不是客户端发送数）。
	Accepted         uint64    `json:"accepted"`  // 已入队，含重放；重放同样占一个 tick 的输入槽。
	Consumed         uint64    `json:"consumed"`  // 严格递增的 seen 序号，包括未生效的无效动作。
	Applied          uint64    `json:"applied"`   // room.apply 实际改变世界。
	Dedup            uint64    `json:"dedup"`
	SequenceRejected uint64    `json:"sequence_rejected"`
	Abandoned        uint64    `json:"abandoned_on_disconnect"`
	QueueOverruns    uint64    `json:"input_queue_overruns"`
	Ticks            uint64    `json:"ticks"`
	Full             uint64    `json:"full_enqueued"`
	Delta            uint64    `json:"delta_enqueued"`
	OwnerTick        quantiles `json:"owner_tick_including_push_admission"`
}

type gateRoomOwner struct {
	r           *room
	game        *gateway.GameIngress
	unsubscribe func()
	peers       [seats + 1]*gateRoomPeer
	epochs      [seats + 1]uint32
	clock       *time.Ticker
	ticks       <-chan time.Time
	elapsed     []time.Duration
	counts      gateRoomStats
	fatal       error
}

func newGateDS(fight bool) (*gateDS, error) {
	r, err := newRoom(fight)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	d := &gateDS{ctx: ctx, cancel: cancel, calls: make(chan func(*gateRoomOwner)), leaves: make(chan gateway.Binding, 128), done: make(chan struct{})}
	go d.run(&gateRoomOwner{r: r})
	return d, nil
}

func (d *gateDS) run(o *gateRoomOwner) {
	defer func() {
		if o.clock != nil {
			o.clock.Stop()
		}
		if o.unsubscribe != nil {
			o.unsubscribe()
		}
		d.final, d.err = o.snapshot(), o.fatal
		d.cancel(nil)
		close(d.done)
	}()
	for o.fatal == nil {
		select {
		case <-d.ctx.Done():
			if cause := context.Cause(d.ctx); cause != context.Canceled {
				o.fatal = cause
			}
			return
		case fn := <-d.calls:
			fn(o)
		case b := <-d.leaves:
			o.leave(b)
		case <-o.ticks:
			at := time.Now()
			o.fatal = o.tick()
			if o.fatal == nil {
				o.elapsed = append(o.elapsed, time.Since(at))
				o.counts.Ticks++
			}
		}
	}
}

// calls 无缓冲；GameIngress 自己的有界 worker 才是等待方，没有第二级无界请求队列。
func (d *gateDS) call(ctx context.Context, fn func(*gateRoomOwner) error) error {
	var result error
	finished := make(chan struct{})
	select {
	case d.calls <- func(o *gateRoomOwner) {
		if result = ctx.Err(); result == nil {
			result = fn(o)
		}
		close(finished)
	}:
		<-finished
		return result
	case <-ctx.Done():
		return ctx.Err()
	case <-d.done:
		if d.err != nil {
			return d.err
		}
		return gateway.ErrDraining
	}
}

func (d *gateDS) attach(game *gateway.GameIngress) {
	_ = d.call(context.Background(), func(o *gateRoomOwner) error {
		if game == nil || o.game != nil {
			return o.fail(errors.New("mobads: expected one GameIngress attachment"))
		}
		o.game = game
		o.unsubscribe = game.OnSessionClosed(func(e gateway.TCPSessionClosed) {
			select {
			case d.leaves <- e.Binding:
			case <-d.ctx.Done():
			default:
				d.cancel(errors.New("mobads: session close queue overrun"))
			}
		})
		return nil
	})
}

func (d *gateDS) close() error {
	d.cancel(nil)
	<-d.done
	return d.err
}

func (o *gateRoomOwner) snapshot() gateRoomStats {
	s := o.counts
	if len(o.elapsed) != 0 {
		s.OwnerTick = quant(o.elapsed)
	}
	return s
}

func (d *gateDS) stats() any {
	var s gateRoomStats
	if err := d.call(context.Background(), func(o *gateRoomOwner) error { s = o.snapshot(); return nil }); err != nil {
		return d.final
	}
	return s
}

func (o *gateRoomOwner) fail(err error) error { o.fatal = err; return err }

// 该夹具只接受唯一定长 PB：field 1 (bytes)，长度 7。其余字段（含自报身份）一律拒绝。
func gateIntent(payload []byte) (intent, error) {
	if len(payload) != 9 || payload[0] != 0x0a || payload[1] != 7 {
		return intent{}, gateway.ErrInvalidRequest
	}
	return parseIntent(payload[2:])
}

func (d *gateDS) dispatch(ctx context.Context, s gateway.Session, id, _ uint32, kind wire.PayloadKind, payload []byte) (any, error) {
	if s == nil || ctx == nil {
		return nil, gateway.ErrUnauthenticated
	}
	principal := s.Principal()
	physical, ok := s.(interface{ ConnectionID() string })
	if !ok || !principal.Authenticated() || principal.PlayerID < 1 || principal.PlayerID > seats {
		return nil, gateway.ErrUnauthenticated
	}
	nonce := physical.ConnectionID()
	if nonce == "" || kind != wire.PayloadProtobuf {
		return nil, gateway.ErrInvalidRequest
	}
	var cmd intent
	switch id {
	case gateJoinID:
		if len(payload) != 0 {
			return nil, gateway.ErrInvalidRequest
		}
	case gateInputID:
		var err error
		if cmd, err = gateIntent(payload); err != nil {
			return nil, err
		}
	default:
		return nil, gateway.ErrInvalidRequest
	}
	return nil, d.call(ctx, func(o *gateRoomOwner) error {
		if o.game == nil {
			return o.fail(errors.New("mobads: GameIngress not attached"))
		}
		b, recv, ok := o.game.SessionReceiver(principal.SessionID)
		if !ok || b.ConnectionNonce != nonce || b.PlayerID != principal.PlayerID || b.SessionID != principal.SessionID || b.Game.ServerID != principal.ServerID || !o.current(b, recv) {
			return gateway.ErrBindingStale
		}
		if id == gateJoinID {
			return o.join(b, recv)
		}
		p := o.peers[b.PlayerID]
		if p == nil || p.binding != b || p.receiver != recv {
			return gateway.ErrInvalidRequest // 认证并不等于已入场。
		}
		o.counts.Scheduled++
		if len(p.pending) >= 8 { // 容量与直连参考相同，但丢样本要报错而不是静默跳过。
			o.counts.QueueOverruns++
			return o.fail(fmt.Errorf("mobads: seat %d input queue overrun", b.PlayerID))
		}
		p.pending = append(p.pending, cmd)
		o.counts.Accepted++
		return nil
	})
}

var _ gateway.TCPDispatch = (*gateDS)(nil).dispatch

func (o *gateRoomOwner) current(b gateway.Binding, recv uint64) bool {
	current, ok := o.game.ReceiverBinding(recv)
	return ok && current == b
}

func (o *gateRoomOwner) leave(b gateway.Binding) {
	if b.PlayerID < 1 || b.PlayerID > seats {
		return
	}
	if p := o.peers[b.PlayerID]; p != nil && p.binding == b {
		o.counts.Abandoned += uint64(len(p.pending))
		o.peers[b.PlayerID] = nil // 迟到的旧连接关闭通知不能移除新连接。
	}
}

func (o *gateRoomOwner) join(b gateway.Binding, recv uint64) error {
	seat := int(b.PlayerID)
	if o.game.ActiveSessions(b.PlayerID) > 1 {
		return o.fail(fmt.Errorf("mobads: multiple live sessions for seat %d", seat))
	}
	if old := o.peers[seat]; old != nil {
		if old.binding == b && old.receiver == recv {
			o.counts.RepeatedJoins++
			return nil
		}
		if o.current(old.binding, old.receiver) {
			return o.fail(fmt.Errorf("mobads: multiple live bindings for seat %d", seat))
		}
		o.leave(old.binding)
	}
	p := &gateRoomPeer{binding: b, receiver: recv, stream: stream{epoch: o.epochs[seat] + 1}}
	o.peers[seat] = p
	if err := o.push(p, o.r.sight((seat-1)/5)); err != nil {
		return err
	}
	o.epochs[seat] = p.stream.epoch
	o.counts.Joins++
	if p.stream.epoch > 1 {
		o.counts.Reconnects++
	}
	if o.clock == nil {
		for _, peer := range o.peers[1:] {
			if peer == nil || !o.current(peer.binding, peer.receiver) {
				return nil
			}
		}
		o.clock = time.NewTicker(period)
		o.ticks = o.clock.C
	}
	return nil
}

// 只把确已退役的 lifetime 当断线处理，背压等错误使整轮失败。
func (o *gateRoomOwner) push(p *gateRoomPeer, v [units + 1]bool) error {
	seat := int(p.binding.PlayerID)
	full := p.stream.tick == 0
	raw, err := p.stream.encode(o.r, seat, v)
	if err == nil {
		err = o.game.PushBound(context.Background(), p.binding, gateFrameID, wire.PayloadSync, raw)
	}
	if err != nil {
		if errors.Is(err, gateway.ErrBindingStale) || (errors.Is(err, nettransport.ErrSessionNotRegistered) && !o.current(p.binding, p.receiver)) {
			o.leave(p.binding)
			return gateway.ErrBindingStale
		}
		return o.fail(fmt.Errorf("mobads: seat %d push: %w", seat, err))
	}
	if full {
		o.counts.Full++
	} else {
		o.counts.Delta++
	}
	return nil
}

func (o *gateRoomOwner) tick() error {
	r := o.r
	r.tick++
	clear(r.hits[:])
	for seat := 1; seat <= seats; seat++ {
		p := o.peers[seat]
		if p == nil || len(p.pending) == 0 {
			continue
		}
		if !o.current(p.binding, p.receiver) { // 不依赖异步关闭回调先到。
			o.leave(p.binding)
			continue
		}
		cmd := p.pending[0]
		p.pending = p.pending[1:]
		seen, applied := r.seen[seat], r.applied[seat]
		if err := r.apply(seat, cmd); err != nil {
			return err
		}
		switch {
		case r.seen[seat] != seen:
			o.counts.Consumed++
		case cmd.seq != 0 && cmd.seq <= seen:
			o.counts.Dedup++
		default:
			o.counts.SequenceRejected++
		}
		if r.applied[seat] != applied {
			o.counts.Applied++
		}
	}
	vision := [2][units + 1]bool{r.sight(0), r.sight(1)}
	for seat := 1; seat <= seats; seat++ {
		if p := o.peers[seat]; p != nil {
			if err := o.push(p, vision[(seat-1)/5]); err != nil && !errors.Is(err, gateway.ErrBindingStale) {
				return err
			}
		}
	}
	return nil
}
