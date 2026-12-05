package relay_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

const dlrMsg = 17

func dlrHarness(t *testing.T, s delivery.Store, pipe ...bool) *harness {
	return newHarness(t, len(pipe) != 0 && pipe[0], func(c *relay.Config) {
		c.HostIdleTimeout = 30 * time.Second
		c.DeliveryStore = s
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1<<wire.DeliveryIntent | 1<<wire.DeliveryEvent | 1<<wire.DeliveryLatest}}
	})
}
func dlrToken(h *harness, room, account, mode string, gen uint64) string {
	h.t.Helper()
	role := token.RoleMember
	if account == "host" {
		role = token.RoleHost
	}
	raw, err := token.Sign(testKey, token.Claims{Room: room, Account: account, Relay: testInstance, MaxMembers: 8, Role: role, ExpiresAt: time.Now().Add(time.Minute),
		Delivery: mode, Incarnation: "id-" + room, Generation: gen, Policy: "game-v1"})
	if err != nil {
		h.t.Fatal(err)
	}
	return "DL1\n" + raw
}
func dlrConnect(h *harness, room, account, mode string, gen uint64) (*client, wire.RelayWelcome) {
	h.t.Helper()
	c := h.raw()
	c.sendToken(dlrToken(h, room, account, mode, gen))
	p := c.read()
	if p.MsgID != wire.RelayOpWelcome || p.Seq == 0 {
		h.t.Fatalf("%s: expected Welcome, got op=%d payload=%x", account, p.MsgID, p.Payload)
	}
	c.slot = p.Seq
	w, err := wire.DecodeRelayWelcome(p.Payload)
	if err != nil {
		h.t.Fatal(err)
	}
	return c, w
}
func dlrSend(c *client, kind uint8, gen, epoch uint64, meta wire.DeliveryMeta, body string) {
	c.t.Helper()
	meta.Generation, meta.Epoch = gen, epoch
	b, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind, Meta: meta, Body: []byte(body)})
	if err != nil {
		c.t.Fatal(err)
	}
	c.send(wire.FlagRelayControl, wire.RelayOpDeliveryUp, 0, b)
}
func dlrDown(c *client, kind uint8) wire.DeliveryMessage {
	c.t.Helper()
	for range 20 {
		p := c.read()
		if p.MsgID != wire.RelayOpDeliveryDown || p.Seq != 0 {
			c.t.Fatalf("expected DL1 kind %d, got op=%d slot=%d payload=%x", kind, p.MsgID, p.Seq, p.Payload)
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err != nil {
			c.t.Fatal(err)
		}
		if m.Kind == kind {
			return m
		}
		if m.Kind != wire.DeliveryReceipt {
			c.t.Fatalf("unexpected kind %d waiting for %d", m.Kind, kind)
		}
	}
	c.t.Fatal("too many unrelated receipts")
	return wire.DeliveryMessage{}
}
func dlrReceipt(c *client, code string) wire.DeliveryMessage {
	c.t.Helper()
	for range 20 {
		m := dlrDown(c, wire.DeliveryReceipt)
		if m.Meta.Code == code {
			return m
		}
		if m.Meta.Code != "resume_required" {
			c.t.Fatalf("receipt %q, want %q (request %q)", m.Meta.Code, code, m.Meta.Request)
		}
	}
	c.t.Fatal("missing receipt")
	return wire.DeliveryMessage{}
}

func TestDeliveryRoomAuthenticatedPolicyAndNoLegacyReadiness(t *testing.T) {
	h := dlrHarness(t, nil)
	host, _ := dlrConnect(h, "rules", "host", "session", 1)
	guest, _ := dlrConnect(h, "rules", "guest", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	calls := h.lobby.seen()
	if len(calls) != 2 || !calls[0].Create || calls[1].Create || calls[0].BootID == "" || calls[0].Generation != 1 || calls[0].Incarnation != "id-rules" {
		t.Fatalf("DL1 admission context %+v", calls)
	}
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: 99, Request: "wrong-msg", Stream: "play"}, "no")
	dlrReceipt(host, "rejected")
	dlrSend(guest, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Request: "guest-event", Stream: "play"}, "no")
	dlrReceipt(guest, "rejected")
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Request: "ok", Stream: "play"}, "one")
	dlrReceipt(host, "committed")
	if m := dlrDown(guest, wire.DeliveryEvent); m.Meta.Cursor != 1 || string(m.Body) != "one" {
		t.Fatalf("event %+v", m)
	}
	// 房主不留检查点就离开：候选得到 need_checkpoint；原协议的 HostReady 和没有边界的 Ready 都换不来写权。
	host.send(wire.FlagRelayControl, wire.RelayOpLeave, 0, nil)
	host.expectClosed(wire.RelayReasonLeft)
	if p := guest.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatal(p)
	}
	dlrReceipt(guest, "need_checkpoint")
	guest.send(wire.FlagRelayControl, wire.RelayOpHostReady, 0, wire.EncodeRelayEpoch(1))
	dlrSend(guest, wire.DeliveryReady, 1, 1, wire.DeliveryMeta{Cursor: 1}, "")
	dlrReceipt(guest, "not_ready")
	dlrSend(guest, wire.DeliveryEvent, 1, 1, wire.DeliveryMeta{Msg: dlrMsg, Request: "not-yet", Stream: "play"}, "no")
	dlrReceipt(guest, "rejected")
}

// 没有检查点的扩展房不能主动转交：目标无从恢复玩法，只会等到超时把房间拖进关闭。Relay 在入口拒绝，
// 房主收到 need_checkpoint，仍是房主，房间照常；提交检查点之后同一个转交才生效。
func TestDeliveryRoomTransferNeedsCheckpoint(t *testing.T) {
	h := dlrHarness(t, nil)
	host, _ := dlrConnect(h, "handover", "host", "session", 1)
	guest, _ := dlrConnect(h, "handover", "guest", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	transfer := func() {
		host.send(wire.FlagRelayControl, wire.RelayOpTransfer, guest.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
	}
	transfer()
	if p := host.read(); p.MsgID != wire.RelayOpDeliveryDown {
		t.Fatalf("transfer without a checkpoint was not refused at entry: op=%d payload=%x", p.MsgID, p.Payload)
	} else if m, err := wire.DecodeDelivery(p.Payload); err != nil || m.Kind != wire.DeliveryReceipt || m.Meta.Code != "need_checkpoint" {
		t.Fatalf("refusal %+v %v", m, err)
	}
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Request: "still-host", Stream: "play"}, "one")
	if m := dlrReceipt(host, "committed"); m.Meta.Cursor != 1 {
		t.Fatalf("the refused transfer changed the room: %+v", m.Meta)
	}
	if m := dlrDown(guest, wire.DeliveryEvent); m.Meta.Cursor != 1 || m.Meta.Epoch != 0 {
		t.Fatalf("guest saw %+v", m.Meta)
	}
	dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{Cursor: 1}, "game-at-one")
	dlrBarrier(host)
	transfer()
	if p := host.read(); p.MsgID != wire.RelayOpYouAreMember {
		t.Fatalf("transfer with a checkpoint: %+v", p)
	}
	if p := guest.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	if cp := dlrDown(guest, wire.DeliveryCheckpoint); string(cp.Body) != "game-at-one" {
		t.Fatalf("checkpoint %+v", cp.Meta)
	}
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Request: "old-host", Stream: "play"}, "no")
	dlrReceipt(host, "stale")
}

func TestDeliveryRoomRefusesMissingRecoveryImageAndCheckpoint(t *testing.T) {
	s := delivery.NewMemoryStore()
	old := dlrHarness(t, s)
	dlrConnect(old, "nocp", "host", "recoverable", 1)
	next := dlrHarness(t, s)
	next.rejected(dlrToken(next, "absent", "host", "recoverable", 2), wire.RelayReasonRoomNotFound)
	next.rejected(dlrToken(next, "nocp", "host", "recoverable", 2), wire.RelayReasonLobbyRejected)
	if next.server.Stats().Rooms != 0 {
		t.Fatal("missing checkpoint created a new live room")
	}
}

// Place the failure BEFORE the backend write or AFTER it has actually committed but before its
// reply. A later takeover sees the base or committed tail respectively, not a compensating write.
type dlrStoreGate struct {
	delivery.Store
	mu      sync.Mutex
	next    chan struct{}
	entered chan struct{}
	apply   bool
	fail    bool
}

func (g *dlrStoreGate) arm(fail, apply bool) (chan struct{}, chan struct{}) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.next, g.entered = make(chan struct{}), make(chan struct{})
	g.fail, g.apply = fail, apply
	return g.entered, g.next
}
func (g *dlrStoreGate) Save(ctx context.Context, k string, gen, rev uint64, o string, b []byte) (uint64, error) {
	g.mu.Lock()
	wait, entered, fail, apply := g.next, g.entered, g.fail, g.apply
	g.next = nil
	g.mu.Unlock()
	if wait != nil {
		close(entered)
		select {
		case <-wait:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
		if fail && !apply {
			return 0, errors.New("durability unavailable")
		}
	}
	n, err := g.Store.Save(ctx, k, gen, rev, o, b)
	if err == nil && wait != nil && fail {
		return 0, delivery.ErrStoreOutcomeUnknown
	}
	return n, err
}
func TestDeliveryRoomNoAckOrPublishUntilFencedSave(t *testing.T) {
	s := &dlrStoreGate{Store: delivery.NewMemoryStore()}
	h := dlrHarness(t, s)
	host, _ := dlrConnect(h, "io", "host", "recoverable", 1)
	guest, _ := dlrConnect(h, "io", "guest", "recoverable", 1)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	entered, release := s.arm(false, true)
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Request: "blocked", Stream: "play"}, "one")
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("store not reached")
	}
	guest.expectSilence(30 * time.Millisecond)
	host.expectSilence(30 * time.Millisecond)
	// Fencing this room must not hold Server.mu across I/O or block another room.
	dlrConnect(h, "independent", "host", "session", 1)
	close(release)
	dlrReceipt(host, "committed")
	if got := dlrDown(guest, wire.DeliveryEvent); string(got.Body) != "one" {
		t.Fatal(got)
	}
}
