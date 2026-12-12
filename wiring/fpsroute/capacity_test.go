package fpsroute

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

var capTestGame = Peer{Game, gateway.ProcessIdentity{ServerID: 1, Incarnation: "game000000000001"}}
var capTestOwner = Peer{FPS, gateway.ProcessIdentity{ServerID: 2, Incarnation: "owner00000000001"}}
var capTestGate = Peer{Gate, gateway.ProcessIdentity{ServerID: 3, Incarnation: "gate000000000001"}}
var capTestGate2 = Peer{Gate, gateway.ProcessIdentity{ServerID: 4, Incarnation: "gate000000000002"}}

func capacityConfig(t *testing.T, local Peer, profile *CapacityProfile) Config {
	t.Helper()
	cat, err := sessroute.Freeze(sessroute.DefaultIDs(), 256<<10)
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Namespace: "unit.capacity", Local: local, Catalog: cat, Capacity: profile, Timeout: time.Second, DataTimeout: time.Second}
	for _, p := range []Peer{capTestGame, capTestOwner, capTestGate, capTestGate2} {
		if p.Role != local.Role {
			c.Peers = append(c.Peers, p)
		}
	}
	return c
}

type captureCapacityConnection struct {
	nodeConnection
	sent chan []byte
}

func (c *captureCapacityConnection) IsConnected() bool                { return true }
func (c *captureCapacityConnection) Publish(_ string, b []byte) error { c.sent <- b; return nil }

func capacityNode(t *testing.T, cfg Config) (*Node, *captureCapacityConnection) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	conn := &captureCapacityConnection{sent: make(chan []byte, 4)}
	n := &Node{nc: conn, cfg: cfg, known: map[Peer]bool{cfg.Local: true}, calls: make(map[uint64]pending), running: true, ctx: ctx, cancel: cancel, limit: maxCold}
	for _, p := range cfg.Peers {
		n.known[p] = true
	}
	if err := n.configureCapacity(2<<20, 32<<10); err != nil {
		t.Fatal(err)
	}
	return n, conn
}

func capacitySpec(n *Node, id string) managed.Spec {
	now := time.Now()
	return managed.Spec{Instance: capTestOwner.Process.Incarnation, Profile: n.cfg.Catalog.Profile(), ID: id, Seats: map[int64]uint64{21: 1, 42: 2}, CreateBeforeUnixMilli: now.Add(time.Minute).UnixMilli(), UntilUnixMilli: now.Add(2 * time.Minute).UnixMilli()}
}
func capacityGrant(s managed.Spec, gate Peer, player int64) managed.Grant {
	return managed.Grant{Instance: s.Instance, GrantID: "grant", AdmissionID: "admit", Group: sessroute.Group, Profile: s.Profile, Ref: managed.Ref{ID: s.ID, Epoch: 1}, Seat: s.Seats[player], Version: 1, UntilUnixMilli: s.UntilUnixMilli, Binding: gateway.Binding{Game: capTestGame.Process, Gate: gate.Process, PlayerID: player, SessionID: "session", BindID: strings.Repeat("a", 32), ConnectionNonce: strings.Repeat("b", 32)}}
}

func TestCapacityBudgetWorstLanePerPeerAndNode(t *testing.T) {
	p := &CapacityProfile{Rooms: 2, SeatsPerRoom: 100, Overlap: 8, OtherResidentBytes: 1 << 20, PerRoomResidentBytes: 2 << 20}
	for _, who := range []Peer{capTestOwner, capTestGate, capTestGame} {
		c := capacityConfig(t, who, p)
		e, err := EstimateCapacity(c, 2<<20)
		if err != nil || !e.Enabled {
			t.Fatal(e, err)
		}
		dataPeers := map[Role]int{FPS: 2, Gate: 1, Game: 0}[who.Role]
		if e.DataPeers != dataPeers || dataPeers != 0 && (e.LiveSlots != 200 || e.PeerCredits != 208 || e.NodeCredits != 200+dataPeers*8) {
			t.Fatalf("unexpected role=%s estimate %+v", who.Role, e)
		}
		var pending, writer int64
		for _, l := range linksFor(c) {
			if l.dst != who {
				continue
			}
			lim, err := incomingLimit(l, c, maxCold, e)
			if err != nil {
				t.Fatal(err)
			}
			k, packet := maxCtl+1, maxCold
			switch l.ch {
			case "control", "ackc":
			case "acki":
				k, packet = 209, header
			default:
				k, packet = 209, metaAllowance+sessroute.InputSize
				if who.Role == Gate {
					packet = metaAllowance + 256<<10
				}
			}
			if lim.messages != k || lim.bytes != k*packet {
				t.Fatal(l, lim)
			}
			pending += int64(lim.bytes)
		}
		if who.Role == Gate {
			writer = 2 * 200 * int64(16+sessroute.EnvelopeSize(sessroute.MaxTag, 256<<10))
		}
		sub := e.TransportBytes + writer + (1+2*2)<<20
		if e.PendingBytes != pending || e.TransportBytes < pending || e.GateWriterBytes != writer || e.RoomResidentBytes != 4<<20 || e.RequiredBytes != sub+(sub+3)/4 {
			t.Fatal(e, sub)
		}
		p.BudgetBytes = e.RequiredBytes - 1
		n := &Node{cfg: c}
		if err := n.configureCapacity(2<<20, 32<<10); !errors.Is(err, ErrCapacity) {
			t.Fatal("underfunded", err)
		}
		p.BudgetBytes++
		n = &Node{cfg: c}
		if err := n.configureCapacity(2<<20, 32<<10); err != nil {
			t.Fatal(err)
		}
		if n.cfg.Capacity == p {
			t.Fatal("profile was not frozen")
		}
	}
	c := capacityConfig(t, capTestOwner, nil)
	n, _ := capacityNode(t, c)
	if n.CapacityStats().Enabled || n.capacity != nil || !errors.Is(n.capReserve(capTestGame, capTestOwner, managed.Spec{}), ErrCapacity) {
		t.Fatal("nil must not create or promise a capacity contract")
	}
	if got, _ := incomingLimit(permission{}, c, maxCold, CapacityEstimate{}); got != (subLimit{32, 2 * maxCold}) {
		t.Fatal(got)
	}
	for _, bad := range []CapacityProfile{{}, {Rooms: math.MaxInt, SeatsPerRoom: 1}, {Rooms: 1, SeatsPerRoom: 129}, {Rooms: 1, SeatsPerRoom: 1, Overlap: -1}, {Rooms: 2, SeatsPerRoom: 1, Records: 1}, {Rooms: 1, SeatsPerRoom: 1, OtherResidentBytes: math.MaxInt64}, {Rooms: 2, SeatsPerRoom: 1, PerRoomResidentBytes: math.MaxInt64}, {Rooms: 1, SeatsPerRoom: 1, OtherResidentBytes: math.MaxInt64 / 2, SafetyPercent: 1000}} {
		c.Capacity = &bad
		if _, err := EstimateCapacity(c, 2<<20); !errors.Is(err, ErrCapacity) {
			t.Fatal("invalid profile accepted", bad, err)
		}
	}
}

func TestCapacityReservationLifecycle(t *testing.T) {
	p := &CapacityProfile{Rooms: 1, SeatsPerRoom: 2, Records: 4, BudgetBytes: 1 << 30}
	n, _ := capacityNode(t, capacityConfig(t, capTestGate, p))
	s := capacitySpec(n, "A")
	next := capacitySpec(n, "B")
	reserve := func(s managed.Spec) error { return n.capReserve(capTestGame, capTestOwner, s) }
	release := func(s managed.Spec) error { return n.capRelease(capTestGame, capTestOwner, s) }
	if err := reserve(s); err != nil {
		t.Fatal(err)
	}
	if err := reserve(s); err != nil {
		t.Fatal(err)
	}
	if err := reserve(next); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	g := capacityGrant(s, capTestGate, 21)
	if !n.capAllows(capTestGame, capTestOwner, g) || !n.capHas(capTestGame, capTestOwner, s) {
		t.Fatal("original reservation absent")
	}
	for _, modify := range []func(*managed.Grant){func(g *managed.Grant) { g.Binding.Gate = capTestGate2.Process }, func(g *managed.Grant) { g.Binding.PlayerID = 42 }, func(g *managed.Grant) { g.Ref.ID = "B" }, func(g *managed.Grant) { g.Ref.Epoch = 0 }, func(g *managed.Grant) { g.UntilUnixMilli++ }, func(g *managed.Grant) { g.UntilUnixMilli = 1 }, func(g *managed.Grant) { g.Profile += "x" }, func(g *managed.Grant) { g.Instance = "other" }} {
		bad := g
		modify(&bad)
		if n.capAllows(capTestGame, capTestOwner, bad) {
			t.Fatal("grant escaped frozen contract")
		}
	}
	if n.capAllows(capTestGate, capTestOwner, g) || n.capAllows(capTestGame, capTestGate, g) {
		t.Fatal("role confusion")
	}
	s.Seats[21] = 3
	if err := release(s); !errors.Is(err, managed.ErrInvalid) {
		t.Fatal(err)
	}
	if !n.capAllows(capTestGame, capTestOwner, g) {
		t.Fatal("roster aliased caller map")
	}
	s.Seats[21] = 1
	leave, ok := n.capEnterData(capTestGame, capTestOwner, g)
	if !ok {
		t.Fatal("incoming callback not pinned")
	}
	writer := false
	n.capacity.writerPending = func(k capRunKey) bool { return writer && k == (capRunKey{capTestGame, capTestOwner, s.ID}) }
	if err := release(s); err != nil {
		t.Fatal(err)
	}
	if n.capHas(capTestGame, capTestOwner, s) || n.capAllows(capTestGame, capTestOwner, g) {
		t.Fatal("released run still admits")
	}
	if err := reserve(next); !errors.Is(err, ErrCapacity) {
		t.Fatal("early return during callback", err)
	}
	writer = true
	leave()
	if err := reserve(next); !errors.Is(err, ErrCapacity) {
		t.Fatal("early return during writer batch", err)
	}
	writer = false
	if err := release(s); err != nil {
		t.Fatal(err)
	}
	if err := reserve(s); !errors.Is(err, managed.ErrEnded) {
		t.Fatal("delayed reopening", err)
	}
	if err := reserve(next); err != nil {
		t.Fatal(err)
	}
	if st := n.CapacityStats(); st.ReservedRooms != 1 || st.ReservedSeats != 2 || st.Records != 2 {
		t.Fatal(st)
	}
	for i := range 2 {
		unknown := capacitySpec(n, fmt.Sprint(i))
		if err := release(unknown); err != nil {
			t.Fatal(err)
		}
		if err := reserve(unknown); !errors.Is(err, managed.ErrEnded) {
			t.Fatal(err)
		}
	}
	if err := release(capacitySpec(n, "overflow")); !errors.Is(err, ErrCapacity) {
		t.Fatal("unbounded tombstones", err)
	}
	expired := capacitySpec(n, "late")
	expired.CreateBeforeUnixMilli = nowMillis() - 1
	if err := reserve(expired); !errors.Is(err, managed.ErrExpired) {
		t.Fatal(err)
	}
	n.capacity.collect(time.Now().Add(time.Hour).UnixMilli())
	if st := n.CapacityStats(); st.ReservedRooms != 0 || st.Records != 0 {
		t.Fatal(st)
	}
}

func TestCapacityUnsettledDataAndLateACK(t *testing.T) {
	cfg := capacityConfig(t, capTestOwner, &CapacityProfile{Rooms: 1, SeatsPerRoom: 2, Overlap: 1, BudgetBytes: 1 << 30})
	cfg.LegacyPushACK = true // debt is an fpsr1 per-frame RPC property
	n, conn := capacityNode(t, cfg)
	s := capacitySpec(n, "A")
	if err := n.capReserve(capTestGame, capTestOwner, s); err != nil {
		t.Fatal(err)
	}
	g := capacityGrant(s, capTestGate, 21)
	start := func(g managed.Grant) (packet, context.CancelFunc, chan error) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- n.Push(ctx, managed.Frame{Grant: g, Seq: 1, Body: []byte{1}}) }()
		select {
		case raw := <-conn.sent:
			p, ok := unpack(raw, maxCold)
			if !ok {
				t.Fatal("bad packet")
			}
			return packet{op: p.op, id: p.id, until: p.until}, cancel, done
		case err := <-done:
			t.Fatal("send not admitted", err)
		case <-time.After(time.Second):
			t.Fatal("send stuck")
		}
		return packet{}, nil, nil
	}
	ack := func(src Peer, p packet) {
		n.receive(permission{src: src, dst: capTestOwner, ch: "acki", reply: true}, &nats.Msg{Data: p.encode()})
	}
	n.cfg.DataTimeout = 50 * time.Millisecond
	first, cancel, done := start(g)
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	cancel()
	n.cfg.DataTimeout = time.Second
	if st := n.CapacityStats(); st.LiveCalls != 0 || st.Debt != 1 || st.Outstanding != 1 {
		t.Fatal(st)
	}
	// Forged/mismatched/oversized terminal responses must neither clear debt nor
	// wake a different waiter. No clocks, expiry collection or Close clear it.
	bad := first
	bad.code = 255
	ack(capTestGate, bad)
	bad = first
	bad.meta = []byte("null")
	ack(capTestGate, bad)
	bad = first
	bad.op = input
	ack(capTestGate, bad)
	bad = first
	bad.until++
	ack(capTestGate, bad)
	ack(capTestGate2, first)
	if st := n.CapacityStats(); st.Debt != 1 || st.InvalidACKs != 5 {
		t.Fatal(st)
	}
	second, cancel, done := start(g)
	cancel()
	<-done
	if err := n.Push(t.Context(), managed.Frame{Grant: g, Seq: 2, Body: []byte{2}}); !errors.Is(err, ErrCapacity) {
		t.Fatal("exhausted edge overlap", err)
	}
	// Another reserved seat's base is never borrowed by the slow seat.
	other := capacityGrant(s, capTestGate, 42)
	third, cancel, done := start(other)
	ack(capTestGate, third)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := n.capRelease(capTestGame, capTestOwner, s); err != nil {
		t.Fatal(err)
	}
	n.capacity.collect(time.Now().Add(time.Hour).UnixMilli())
	if err := n.capReserve(capTestGame, capTestOwner, capacitySpec(n, "next")); !errors.Is(err, ErrCapacity) {
		t.Fatal("release/expiry erased unresolved work", err)
	}
	ack(capTestGate, first)
	ack(capTestGate, first)
	if st := n.CapacityStats(); st.ReservedRooms != 1 || st.Outstanding != 1 || st.Debt != 1 || st.LateACKs != 1 {
		t.Fatal(st)
	}
	ack(capTestGate, second)
	if st := n.CapacityStats(); st.ReservedRooms != 0 || st.Outstanding != 0 || st.Debt != 0 || st.LateACKs != 2 {
		t.Fatal(st)
	}
}

func TestCapacityControlDebtPreservesCleanup(t *testing.T) {
	n, conn := capacityNode(t, capacityConfig(t, capTestGame, &CapacityProfile{Rooms: 1, SeatsPerRoom: 2, BudgetBytes: 1 << 30}))
	var oldest packet
	for i := range maxCtl - capCleanupSlots {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { var result string; done <- n.call(ctx, capTestOwner, describe, "", nil, nil, &result) }()
		var raw []byte
		select {
		case raw = <-conn.sent:
		case <-time.After(time.Second):
			t.Fatal("missing control publish")
		}
		if i == 0 {
			p, ok := unpack(raw, maxCold)
			if !ok {
				t.Fatal("malformed")
			}
			oldest = packet{op: p.op, id: p.id, until: p.until, meta: []byte(`"owner"`)}
		}
		cancel()
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("cold caller did not stop")
		}
	}
	if st := n.CapacityStats(); st.ControlLive != 0 || st.ControlDebt != 24 || st.ControlOutstanding != 24 {
		t.Fatal(st)
	}
	if err := n.call(t.Context(), capTestOwner, describe, "", nil, nil, nil); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	ack := func(p packet) {
		n.receive(permission{src: capTestOwner, dst: capTestGame, ch: "ackc", reply: true}, &nats.Msg{Data: p.encode()})
	}
	done := make(chan error, 1)
	go func() { done <- n.call(t.Context(), capTestOwner, end, "", nil, nil, nil) }()
	select {
	case raw := <-conn.sent:
		p, _ := unpack(raw, maxCold)
		ack(packet{op: p.op, id: p.id, until: p.until})
	case <-time.After(time.Second):
		t.Fatal("cleanup starved")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	bad := oldest
	bad.meta = []byte("not JSON")
	ack(bad)
	if st := n.CapacityStats(); st.ControlDebt != 24 {
		t.Fatal(st)
	}
	ack(oldest)
	ack(oldest)
	if st := n.CapacityStats(); st.ControlDebt != 23 || st.LateACKs != 1 {
		t.Fatal(st)
	}
}

// refusingCapacityConnection 让 Publish 先返回 errs 里的错误，之后照常发出。
type refusingCapacityConnection struct {
	captureCapacityConnection
	errs []error
}

func (c *refusingCapacityConnection) Publish(subject string, b []byte) error {
	if len(c.errs) > 0 {
		err := c.errs[0]
		c.errs = c.errs[1:]
		return err
	}
	return c.captureCapacityConnection.Publish(subject, b)
}

// nats.go 在把包写进缓冲之前就拒绝的 Publish 错误，证明包没有出去：信用要当场归还，
// 不能记成等 ACK 的欠账；否则这一席这一局再也发不了，房间预算到进程重启都收不回。
func TestCapacityPublishRefusedBeforeSendReturnsCredit(t *testing.T) {
	for _, refused := range []error{nats.ErrReconnectBufExceeded, nats.ErrConnectionClosed, nats.ErrConnectionDraining, nats.ErrMaxPayload, nats.ErrBadSubject} {
		t.Run(refused.Error(), func(t *testing.T) {
			cfg := capacityConfig(t, capTestOwner, &CapacityProfile{Rooms: 1, SeatsPerRoom: 2, BudgetBytes: 1 << 30})
			cfg.LegacyPushACK = true
			n, capture := capacityNode(t, cfg)
			conn := &refusingCapacityConnection{captureCapacityConnection: *capture, errs: []error{refused}}
			n.nc = conn
			s := capacitySpec(n, "A")
			if err := n.capReserve(capTestGame, capTestOwner, s); err != nil {
				t.Fatal(err)
			}
			g := capacityGrant(s, capTestGate, 21)
			if err := n.Push(t.Context(), managed.Frame{Grant: g, Seq: 1, Body: []byte{1}}); !errors.Is(err, refused) {
				t.Fatalf("Push = %v, want %v", err, refused)
			}
			if st := n.CapacityStats(); st.Debt != 0 || st.Outstanding != 0 {
				t.Fatalf("a packet nats.go never buffered left debt behind: %+v", st)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- n.Push(ctx, managed.Frame{Grant: g, Seq: 2, Body: []byte{2}}) }()
			select {
			case <-conn.sent:
			case err := <-done:
				t.Fatalf("the seat lost its credit after a refused Publish: %v", err)
			case <-time.After(time.Second):
				t.Fatal("second push not sent")
			}
		})
	}
}
