package gateway

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

// 正常握手、续租、出站队列和两条独立的 NATS 回调路径都跑起来，只在 RawClient 边界注入失序/拒绝。
type gamePushTap struct {
	fnats.RawClient
	legacy, loseACK                bool
	published, requested, gateACKs atomic.Int32
	publishHook                    func() error
	dataHook                       func(*fnats.Msg, fnats.MsgHandler)
	outError                       func(error)
}

func (r *gamePushTap) PublishOnce(subject string, data []byte) error {
	if strings.HasSuffix(subject, ".outbound") {
		r.published.Add(1)
		if r.publishHook != nil {
			if err := r.publishHook(); err != nil {
				return err
			}
		}
	}
	if subject == "" || strings.Contains(subject, ".reply.game.") {
		r.gateACKs.Add(1)
	}
	return r.RawClient.PublishOnce(subject, data)
}
func (r *gamePushTap) RequestContext(ctx context.Context, subject string, data []byte) ([]byte, error) {
	if r.legacy && strings.HasSuffix(subject, ".control") {
		// 经 v3 原结构解码再编码（没有新字段）。旧端忽略 Bind 的提议、也不会在 Activate 确认单向模式。
		var old struct {
			Version               uint16
			Operation             ControlOperation
			Binding               Binding
			Budget                Budget
			Ticket                string
			Admission, Generation uint64
		}
		codec := bus.MessagePackCodec{}
		if err := codec.Unmarshal(data, &old); err != nil {
			return nil, err
		}
		var err error
		if data, err = codec.Marshal(old); err != nil {
			return nil, err
		}
	}
	if strings.HasSuffix(subject, ".outbound") {
		r.requested.Add(1)
		res, err := r.RawClient.RequestContext(ctx, subject, data)
		if err == nil && r.loseACK {
			return nil, context.DeadlineExceeded
		}
		return res, err
	}
	return r.RawClient.RequestContext(ctx, subject, data)
}
func (r *gamePushTap) SubscribeBounded(subject string, limits fnats.PendingLimits, h fnats.MsgHandler) (fnats.DrainSubscription, error) {
	if strings.HasSuffix(subject, ".outbound") {
		r.outError = limits.OnError
		if r.dataHook != nil {
			handle := h
			h = func(msg *fnats.Msg) { r.dataHook(msg, handle) }
		}
	}
	return r.RawClient.SubscribeBounded(subject, limits, h)
}

type gamePushSession struct {
	benchConnectionSession
	writes chan uint32
	closes atomic.Int32
}

func (s *gamePushSession) WritePacket(_ context.Context, id, _ uint32, _ wire.PayloadKind, _ bool, _ []byte) error {
	s.writes <- id
	return nil
}
func (s *gamePushSession) Close(error) error { s.closes.Add(1); return nil }

type gamePushRig struct {
	t                *testing.T
	gate             *Gate
	game             *GameIngress
	gateRaw, gameRaw *gamePushTap
}

func newGamePushRig(t *testing.T, gateRaw, gameRaw *gamePushTap, gateQueue ReliableQueueFactory) *gamePushRig {
	t.Helper()
	b := packetTestBinding()
	cfg := DefaultConfig()
	cfg.RenewInterval = 25 * time.Millisecond
	cfg.Outbound.MaxAge = 500 * time.Millisecond
	cfg.Outbound.SendTimeout = cfg.Outbound.MaxAge
	broker := newLoopbackBroker()
	gi, _ := InboxPrefix(cfg.Namespace, "gate", b.Gate)
	mi, _ := InboxPrefix(cfg.Namespace, "game", b.Game)
	gateRaw.RawClient = broker.client(gi)
	gameRaw.RawClient = broker.client(mi)
	ready := func() bool { return true }
	match := func(context.Context, string, ProcessIdentity) (bool, error) { return true, nil }
	r := &gamePushRig{t: t, gateRaw: gateRaw, gameRaw: gameRaw}
	var err error
	r.game, err = NewGameIngress(cfg, b.Game, GameDependencies{Client: gameRaw, Authenticator: AuthenticatorFunc(func(_ context.Context, s string, _ net.Addr) (Principal, error) {
		return Principal{PlayerID: 7, SessionID: s, ServerID: b.Game.ServerID}, nil
	}), QueueFactory: serialTestQueueFactory, Ready: ready, Matches: match, Dispatch: func(_ context.Context, _ Session, id, seq uint32, _ wire.PayloadKind, p []byte) (any, error) {
		return &TCPResponse{MessageID: id, Sequence: seq, Payload: p}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.game.Start(); err != nil {
		t.Fatal(err)
	}
	if gateQueue == nil {
		gateQueue = serialTestQueueFactory
	}
	r.gate, err = NewGate(cfg, b.Gate, GateDependencies{Client: gateRaw, QueueFactory: gateQueue, Ready: ready, Matches: match, ResolveGame: func(context.Context, int32) (ProcessIdentity, error) { return b.Game, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err = r.gate.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := r.gate.Stop(ctx); err != nil {
			t.Error(err)
		}
		if err := r.game.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return r
}
func (r *gamePushRig) connect(id string) (*gamePushSession, *gateConnection, *ingressBinding) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), time.Second)
	defer cancel()
	s := &gamePushSession{benchConnectionSession: benchConnectionSession{id: newBindingToken(), testSession: testSession{Principal{PlayerID: 7, SessionID: id, ServerID: r.game.identity.ServerID}}}, writes: make(chan uint32, 32)}
	if err := r.gate.BeforeACK(ctx, s, id); err != nil {
		r.t.Fatal(err)
	}
	if err := r.gate.AfterACK(ctx, s); err != nil {
		r.t.Fatal(err)
	}
	r.gate.mu.Lock()
	c := r.gate.connections[s.id]
	r.gate.mu.Unlock()
	resource, err := r.game.resourceForSession(id)
	if err != nil {
		r.t.Fatal(err)
	}
	if c.publishOutbound == r.gateRaw.legacy || resource.record.publishOutbound != c.publishOutbound {
		r.t.Fatal("Bind/Activate did not settle expected mode")
	}
	return s, c, resource
}
func (r *gamePushRig) push(c *gateConnection, id uint32) {
	r.t.Helper()
	if err := r.game.PushBound(r.t.Context(), c.binding, id, wire.PayloadSync, nil); err != nil {
		r.t.Fatal(err)
	}
}
func gamePushRead(t *testing.T, s *gamePushSession, id uint32) {
	t.Helper()
	select {
	case got := <-s.writes:
		if got != id {
			t.Fatalf("write %d want %d", got, id)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("missing write %d", id)
	}
}
func gamePushWait(t *testing.T, why string, check func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !check() {
		if time.Now().After(deadline) {
			t.Fatal(why)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestGamePushControlOvertakesDataAndDuplicateDoesNotReplay(t *testing.T) {
	hold := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(hold)
		}
	}()
	r := newGamePushRig(t, &gamePushTap{dataHook: func(m *fnats.Msg, next fnats.MsgHandler) { <-hold; next(m); next(m) }}, &gamePushTap{}, nil)
	s, c, _ := r.connect("traffic")
	r.push(c, 51)
	// 等真实 Renew 结果先抵达 Gate，并确认尚未应用第一条；数据途径仍阻塞。
	gamePushWait(t, "control did not overtake the data callback", func() bool {
		r.gate.mu.Lock()
		defer r.gate.mu.Unlock()
		return c.publishedOut == 1 && c.lastOut == 0 && c.active
	})
	close(hold)
	released = true
	gamePushRead(t, s, 51)
	r.push(c, 52)
	gamePushRead(t, s, 52)
	// 通过真正的 Forward RPC 发一个回复；不会在业务请求返回之前偷跑其 OutSeq 准入屏障。
	if _, err := r.gate.Forward(t.Context(), s, 53, 1, wire.PayloadProtobuf, nil); err != nil {
		t.Fatal(err)
	}
	gamePushRead(t, s, 53)
	if r.gameRaw.published.Load() != 3 || r.gameRaw.requested.Load() != 0 || r.gateRaw.gateACKs.Load() != 0 || s.closes.Load() != 0 {
		t.Fatalf("publish/request/ACK/close = %d/%d/%d/%d", r.gameRaw.published.Load(), r.gameRaw.requested.Load(), r.gateRaw.gateACKs.Load(), s.closes.Load())
	}
}

func TestGamePushMissingTailDoesNotEvictIdleOrReplacement(t *testing.T) {
	var lost atomic.Pointer[fnats.Msg]
	r := newGamePushRig(t, &gamePushTap{dataHook: func(m *fnats.Msg, next fnats.MsgHandler) {
		var p OutboundPacket
		if err := (bus.MessagePackCodec{}).Unmarshal(m.Data, &p); err != nil {
			t.Error(err)
			return
		}
		if p.MessageID == 99 {
			lost.Store(m)
			return
		}
		next(m)
	}}, &gamePushTap{}, nil)
	quiet, neverSent, _ := r.connect("never-sent")
	idle, side, _ := r.connect("idle")
	r.push(side, 11)
	gamePushRead(t, idle, 11)
	old, c, _ := r.connect("loss")
	r.push(c, 12)
	gamePushRead(t, old, 12)
	r.push(c, 99)
	// 溢出通知没有丢失的 binding 身份。不能 fence Gate；由具体前缀和续租收口。
	r.gateRaw.outError(errors.Join(fnats.ErrSubscriptionDropped, errors.New("injected overflow")))
	gamePushWait(t, "quiet missing tail did not retire the binding", func() bool { return old.closes.Load() == 1 && !r.game.ConnectionActive(7, c.binding.ConnectionNonce) })
	if !r.gate.ready() || idle.closes.Load() != 0 || quiet.closes.Load() != 0 {
		t.Fatal("an unrelated idle connection was closed")
	}
	fresh, replacement, _ := r.connect("loss")
	late := lost.Load()
	if late == nil {
		t.Fatal("drop hook was not exercised")
	}
	r.gate.receiveOutbound(late)
	// 即使旧消息猜中了当前 nonce，也不等于这份 binding。
	var p OutboundPacket
	if err := r.gate.codec.Unmarshal(late.Data, &p); err != nil {
		t.Fatal(err)
	}
	p.Binding.ConnectionNonce = replacement.binding.ConnectionNonce
	data, err := r.gate.codec.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	r.gate.receiveOutbound(&fnats.Msg{Subject: late.Subject, Data: data})
	r.push(replacement, 13)
	gamePushRead(t, fresh, 13)
	r.push(side, 14)
	gamePushRead(t, idle, 14)
	r.push(neverSent, 15)
	gamePushRead(t, quiet, 15)
	r.gateRaw.outError(fnats.ErrClosed)
	if r.gate.ready() {
		t.Fatal("suppressed a hard subscription failure")
	}
}

func TestGamePushWatermarkIsSuccessfulLocalPublishNotAdmission(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	r := newGamePushRig(t, &gamePushTap{}, &gamePushTap{publishHook: func() error { close(entered); <-release; return errors.New("local publish failed") }}, nil)
	s, c, res := r.connect("publish")
	r.push(c, 61)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("publish not entered")
	}
	// 模拟 Publish 阻塞：已进入 Game 队列，但多个 Renew 都不得提前对 Gate 宣告 1。
	for range 3 {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		reply, err := r.gate.control(ctx, ControlRequest{Binding: c.binding, Operation: Renew})
		cancel()
		if err != nil || !reply.PublishOutbound || reply.PublishedOutSeq != 0 {
			t.Fatalf("renew while publishing: %+v, %v", reply, err)
		}
	}
	close(release)
	released = true
	gamePushWait(t, "failed publish did not retire old lifetime", func() bool { return s.closes.Load() == 1 && !r.game.ConnectionActive(7, c.binding.ConnectionNonce) })
	if res.outSeq != 1 || res.record.publishedOutSeq.Load() != 0 || r.gameRaw.published.Load() != 1 || len(s.writes) != 0 {
		t.Fatal("failure advanced or replayed the admitted sequence")
	}
}

// 后继一到，首/中间缺口就已确定，不能跳过去继续写 socket。
func TestGamePushDroppedFirstAndMiddle(t *testing.T) {
	for _, prefix := range []bool{false, true} {
		name := "first"
		if prefix {
			name = "middle"
		}
		t.Run(name, func(t *testing.T) {
			r := newGamePushRig(t, &gamePushTap{dataHook: func(m *fnats.Msg, next fnats.MsgHandler) {
				var p OutboundPacket
				if err := (bus.MessagePackCodec{}).Unmarshal(m.Data, &p); err != nil {
					t.Error(err)
					return
				}
				if p.MessageID != 90 {
					next(m)
				}
			}}, &gamePushTap{}, nil)
			s, c, _ := r.connect("loss")
			wantPrefix := uint64(0)
			if prefix {
				r.push(c, 89)
				gamePushRead(t, s, 89)
				wantPrefix++
			}
			r.push(c, 90)
			r.push(c, 91)
			gamePushWait(t, "continued past a known gap", func() bool { return s.closes.Load() == 1 })
			r.gate.mu.Lock()
			last := c.lastOut
			r.gate.mu.Unlock()
			if last != wantPrefix || len(s.writes) != 0 || r.gameRaw.published.Load() != int32(wantPrefix+2) || r.gameRaw.requested.Load() != 0 {
				t.Fatalf("last=%d writes=%d", last, len(s.writes))
			}
		})
	}
}

type gamePushRejectQueue struct{ ReliableQueue }

func (gamePushRejectQueue) Enqueue(context.Context, uint64, []byte) error { return ErrAdmissionFull }

func TestGamePushRefusedOrExpiredFrameNeverAdvances(t *testing.T) {
	for _, name := range []string{"gate queue full", "expired", "invalid sequence", "invalid message"} {
		t.Run(name, func(t *testing.T) {
			gateRaw := &gamePushTap{}
			var q ReliableQueueFactory
			if name == "gate queue full" {
				q = func(l OutboundLimits, s func(context.Context, uint64, []byte) error, f func(uint64, error)) (ReliableQueue, error) {
					base, e := serialTestQueueFactory(l, s, f)
					return gamePushRejectQueue{base}, e
				}
			} else {
				gateRaw.dataHook = func(m *fnats.Msg, next fnats.MsgHandler) {
					var p OutboundPacket
					codec := bus.MessagePackCodec{}
					if err := codec.Unmarshal(m.Data, &p); err != nil {
						t.Error(err)
						return
					}
					switch name {
					case "expired":
						p.Budget.DeadlineUnixNano = time.Now().Add(-time.Second).UnixNano()
					case "invalid sequence":
						p.OutSeq = 0
					case "invalid message":
						p.MessageID = 0
					}
					d, err := codec.Marshal(p)
					if err != nil {
						t.Error(err)
						return
					}
					m.Data = d
					next(m)
				}
			}
			r := newGamePushRig(t, gateRaw, &gamePushTap{}, q)
			s, c, _ := r.connect("refused")
			r.push(c, 66)
			gamePushWait(t, "refused frame kept binding active", func() bool { return s.closes.Load() == 1 && !r.game.ConnectionActive(7, c.binding.ConnectionNonce) })
			r.gate.mu.Lock()
			last := c.lastOut
			r.gate.mu.Unlock()
			if last != 0 || len(s.writes) != 0 || r.gateRaw.gateACKs.Load() != 0 {
				t.Fatal("refused packet was acknowledged or admitted")
			}
		})
	}
}

func TestGamePushNegotiatedModeCannotBeSwitchedByReplay(t *testing.T) {
	r := newGamePushRig(t, &gamePushTap{}, &gamePushTap{}, nil)
	s, c, _ := r.connect("frozen")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	// 对同一连接重试 Bind/Activate 不得改成旧模式（不能让一端发单向，另一端仍等逐包回执）。
	initial := c.binding
	initial.BindID = ""
	if _, err := r.gate.control(ctx, ControlRequest{Binding: initial, Operation: Bind, Admission: s.Admission(), Ticket: "frozen"}); err == nil {
		t.Fatal("changed proposal accepted on duplicate Bind")
	}
	if _, err := r.gate.control(ctx, ControlRequest{Binding: c.binding, Operation: Activate}); err == nil {
		t.Fatal("changed confirmation accepted on Activate")
	}
	// 即使来自正确 incarnation 的有效 inbox，旧模式的 Request 也不能在单向 binding 中推进水位。
	budget, err := BudgetFromContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	data, err := r.game.codec.Marshal(OutboundPacket{Version: InternalVersion, Binding: c.binding, OutSeq: 1, Budget: budget, MessageID: 61, Push: true})
	if err != nil {
		t.Fatal(err)
	}
	subject, _ := ChannelSubject(r.gate.config.Namespace, "gate", c.binding.Gate, "game", c.binding.Game, "outbound")
	resp, err := r.gameRaw.RawClient.RequestContext(ctx, subject, data)
	if err != nil {
		t.Fatal(err)
	}
	var result ExecutionResult
	if err = r.gate.codec.Unmarshal(resp, &result); err != nil || result.Outcome != NotAdmitted {
		t.Fatalf("cross-mode request: %+v / %v", result, err)
	}
	r.push(c, 62)
	gamePushRead(t, s, 62)
}

func TestGamePushLegacyNegotiationAndLostACK(t *testing.T) {
	r := newGamePushRig(t, &gamePushTap{legacy: true}, &gamePushTap{loseACK: true}, nil)
	s, c, res := r.connect("legacy")
	r.push(c, 71)
	gamePushWait(t, "legacy loss did not close", func() bool { return s.closes.Load() == 1 && !r.game.ConnectionActive(7, c.binding.ConnectionNonce) })
	if r.gameRaw.published.Load() != 0 || r.gameRaw.requested.Load() != 1 || r.gateRaw.gateACKs.Load() != 1 || res.record.publishedOutSeq.Load() != 0 || len(s.writes) > 1 {
		t.Fatal("legacy mode did not make exactly one acknowledged attempt")
	}
}
