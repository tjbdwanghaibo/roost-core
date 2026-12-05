package relay

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// Exercise the production room/ledger/queue/store boundary without socket
// timing or 100 writer goroutines. All seats in a fixture share one fixed clock.
func budgetServer() *Server {
	return &Server{config: Config{MaxPayloadBytes: 1024, DeliveryStore: delivery.NewMemoryStore(), DeliveryBootID: "budget-test",
		DeliveryPolicies: map[string]map[uint32]uint32{"p": {17: 0x3e}}}.WithDefaults(),
		now: func() time.Time { return time.Unix(1234, 0) }, stopped: context.Background()}
}

func budgetRoom(t *testing.T, s *Server, mode, id string, n int) *room {
	t.Helper()
	d := &roomDelivery{ledger: delivery.NewLedger(), mode: mode, incarnation: id, policy: "p", generation: 1,
		policyDigest: delivery.PolicyDigest(s.config.DeliveryPolicies["p"])}
	r := &room{server: s, id: id, delivery: d, maxMembers: n, seq: 1, nextSlot: uint32(n + 1), members: map[uint32]*conn{}, seats: map[string]uint32{}, muted: map[string]bool{}, kicked: map[string]bool{}}
	for i := 1; i <= n; i++ {
		slot := uint32(i)
		account := fmt.Sprint(i)
		claims := token.Claims{Room: id, Account: account, MaxMembers: n, Delivery: mode, Incarnation: id, Policy: "p", Generation: 1}
		r.members[slot] = &conn{server: s, slot: slot, account: account, claims: claims, deliveryQ: new(deliveryQueue)}
		r.seats[account] = slot
	}
	r.host, r.hostSlot, r.hostAccount = r.members[1], 1, "1"
	if mode == "recoverable" {
		if _, err := s.config.DeliveryStore.Acquire(context.Background(), id, 1, s.config.DeliveryBootID, true); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func budgetRS(t *testing.T, r *room, m wire.DeliveryMessage) [][]byte {
	t.Helper()
	m.Meta.Generation, m.Meta.Epoch = r.delivery.generation, r.epoch
	p, err := wire.EncodeDelivery(m)
	if err != nil {
		t.Fatal(err)
	}
	frames, err := encodeDeliveryFrames(m.Kind, p, r.server.config)
	if err != nil {
		t.Fatal(err)
	}
	return frames
}

func budgetSend(t *testing.T, r *room, c *conn, m wire.DeliveryMessage) {
	t.Helper()
	m.Meta.Epoch, m.Meta.Generation = r.epoch, r.delivery.generation
	if reason := r.handleDelivery(c, m); reason != wire.RelayReasonNone {
		t.Fatalf("kind %d: %v", m.Kind, reason)
	}
}

func budgetDrain(t *testing.T, c *conn) []wire.DeliveryMessage {
	t.Helper()
	var result []wire.DeliveryMessage
	for e := c.deliveryQ.pending.Front(); e != nil; e = c.deliveryQ.pending.Front() {
		f := c.detachDeliveryLocked(e)
		n, b := f.cost()
		c.chargeDeliveryLocked(f.class, -n, -b)
		p, err := wire.ReadRelay(bytes.NewReader(f.data), 1024)
		if err != nil {
			t.Fatal(err)
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, m)
	}
	return result
}

func budgetReceipt(t *testing.T, c *conn, code, request string) {
	t.Helper()
	out := budgetDrain(t, c)
	if len(out) != 1 || out[0].Kind != wire.DeliveryReceipt || out[0].Meta.Code != code || out[0].Meta.Request != request {
		t.Fatalf("want %s(%s), got %+v", code, request, out)
	}
}

func TestDL1OriginBudgetConfig(t *testing.T) {
	for _, tc := range []struct {
		value, want int
		invalid     bool
	}{{0, 8388608, false}, {1, 1, false}, {654321, 654321, false}, {-1, -1, true}} {
		cfg := Config{Instance: "budget", TokenKey: make([]byte, token.MinKeyBytes), DeliveryRoomBytesPerSecond: tc.value}.WithDefaults()
		if err := cfg.Validate(); (err != nil) != tc.invalid || cfg.DeliveryRoomBytesPerSecond != tc.want {
			t.Fatalf("setting %d: got %d, err=%v", tc.value, cfg.DeliveryRoomBytesPerSecond, err)
		}
	}
}

func TestDL1OriginBudget100SeatEncodedCosts(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "audience", 100)
	a := r.actorLocked(r.host)
	if _, err := r.delivery.ledger.Handle(a, wire.DeliveryMessage{Kind: wire.DeliveryGroup, Meta: wire.DeliveryMeta{Group: "blue", Slots: []uint32{2, 3, 100}}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		kind   uint8
		target uint32
		group  string
		n      int
	}{
		{"broadcast", wire.DeliveryEvent, 0, "", 99}, {"direct", wire.DeliveryEvent, 9, "", 1}, {"private", wire.DeliveryEvent, 0, "blue", 3}, {"chunked-private", wire.DeliveryLatest, 0, "blue", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := wire.DeliveryMessage{Kind: tc.kind, Meta: wire.DeliveryMeta{Msg: 17, Target: tc.target, Group: tc.group, Stream: tc.name, Generation: 1}, Body: bytes.Repeat([]byte{'x'}, 37)}
			if tc.kind == wire.DeliveryEvent {
				m.Meta.Request = tc.name
			} else {
				m.Meta.Key = "ball"
				m.Meta.Version = 1
				m.Body = bytes.Repeat([]byte{'b'}, 2200)
			}
			_, quote, err := r.quoteDelivery(a, m)
			if err != nil {
				t.Fatal(err)
			}
			r.delivery.budget = newBucket(int(quote))
			r.delivery.budget.tokens-- // 额度够大、此刻差一个字节：稍后可重试
			if _, err = r.handleBudgetedDelivery(a, m); err != errDeliveryBusy {
				t.Fatalf("one byte short: %v", err)
			}
			r.delivery.budget = newBucket(int(quote))
			out, err := r.handleBudgetedDelivery(a, m)
			if err != nil {
				t.Fatal(err)
			}
			n, actual, frameCount := 0, 0, 0
			for _, o := range out {
				if o.Message.Kind == m.Kind {
					n++
					fs := budgetRS(t, r, o.Message)
					frameCount += len(fs)
					for _, f := range fs {
						actual += len(f)
					}
				}
			}
			if n != tc.n || int64(actual) != quote || r.delivery.budget.tokens != 0 || tc.kind == wire.DeliveryLatest && frameCount <= n {
				t.Fatalf("outputs=%d actual=%d quote=%d left=%g frames=%d", n, actual, quote, r.delivery.budget.tokens, frameCount)
			}
			t.Logf("100 seats, %d recipients, %d RS frames, %d bytes; one byte less refused", n, frameCount, actual)
		})
	}
}

func TestDL1OriginBudgetRefillAndMixedCursorWidths(t *testing.T) {
	s := budgetServer()
	now := s.now()
	s.now = func() time.Time { return now }
	r := budgetRoom(t, s, "session", "refill", 100)
	h := r.actorLocked(r.host)
	member := r.actorLocked(r.members[100])
	m := wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: wire.DeliveryMeta{Msg: 17, Request: "i1", Generation: 1}, Body: []byte("button")}
	_, cost, err := r.quoteDelivery(member, m)
	if err != nil {
		t.Fatal(err)
	}
	r.delivery.budget = newBucket(int(cost))
	out, err := r.handleBudgetedDelivery(member, m)
	if err != nil || len(out) != 2 || out[1].Slot != 0 || int64(len(budgetRS(t, r, out[1].Message)[0])) != cost || r.delivery.budget.tokens != 0 {
		t.Fatalf("intent to authority: %v %+v", err, out)
	}
	m.Meta.Request = "i2"
	now = now.Add(750 * time.Millisecond)
	if _, err = r.handleBudgetedDelivery(member, m); err != errDeliveryBusy {
		t.Fatalf("partial refill: %v", err)
	}
	now = now.Add(250 * time.Millisecond)
	out, err = r.handleBudgetedDelivery(member, m)
	if err != nil || len(out) != 2 || out[0].Message.Meta.Code != "admitted" {
		t.Fatalf("same busy ID after refill: %v %+v", err, out)
	}
	// One reader is about to receive cursor 10, the other 98 readers cursor 1.
	// Adjudicating the intent also preserves From=100, not the host slot 1.
	m = wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Stream: "mixed", Msg: 17, Target: 9, Generation: 1}, Body: []byte("turn")}
	for i := 1; i < 10; i++ {
		m.Meta.Request = fmt.Sprint(i)
		if _, err = r.delivery.ledger.Handle(h, m); err != nil {
			t.Fatal(err)
		}
	}
	m.Meta.Request, m.Meta.Target, m.Meta.From, m.Meta.Ref = "decision", 0, 100, "i1"
	_, total, err := r.quoteDelivery(h, m)
	if err != nil {
		t.Fatal(err)
	}
	r.delivery.budget = newBucket(int(total))
	out, err = r.handleBudgetedDelivery(h, m)
	if err != nil {
		t.Fatal(err)
	}
	var actual int64
	var n int
	for _, o := range out {
		if o.Message.Kind == wire.DeliveryEvent {
			c := uint64(1)
			if o.Slot == 9 {
				c = 10
			}
			if o.Message.Meta.From != 100 || o.Message.Meta.Cursor != c {
				t.Fatal(o.Message.Meta)
			}
			n++
			actual += int64(len(budgetRS(t, r, o.Message)[0]))
		}
	}
	if n != 99 || actual != total || r.delivery.budget.tokens != 0 {
		t.Fatalf("mixed cursors: n=%d actual=%d quote=%d remaining=%g", n, actual, total, r.delivery.budget.tokens)
	}
}

// busy 的意思是“稍后有额度再试”。一笔发布的报价超过房间一秒的额度（也是桶的容量）时，等多久都凑不够：
// 回确定的 too_big，不回 busy；报价刚好等于一秒额度的照常提交。
func TestDL1OriginBudgetOversizeIsNotBusy(t *testing.T) {
	s := budgetServer()
	now := s.now()
	s.now = func() time.Time { return now }
	r := budgetRoom(t, s, "session", "oversize", 4)
	m := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Stream: "play", Msg: 17, Request: "wide", Generation: 1}, Body: []byte("turn")}
	_, total, err := r.quoteDelivery(r.actorLocked(r.host), m)
	if err != nil {
		t.Fatal(err)
	}
	r.delivery.budget = newBucket(int(total) - 1)
	for range 2 {
		budgetSend(t, r, r.host, m)
		budgetReceipt(t, r.host, "too_big", "wide")
		now = now.Add(time.Hour) // 再等也不会有这么多额度
	}
	if r.delivery.ledger.Tail != 0 {
		t.Fatal("refused publication committed")
	}
	r.delivery.budget = newBucket(int(total))
	budgetSend(t, r, r.host, m)
	budgetReceipt(t, r.host, "committed", "wide")
}

// A new group member must not inherit an older Delta's repair. Credit the
// difference from the roster upper bound, without creating a second ACL cache.
func TestDL1OriginBudgetCorrectsPrivateRepair(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "private-repair", 100)
	h := r.actorLocked(r.host)
	l := r.delivery.ledger
	setGroup := func(slots ...uint32) {
		t.Helper()
		_, err := l.Handle(h, wire.DeliveryMessage{Kind: wire.DeliveryGroup, Meta: wire.DeliveryMeta{Group: "blue", Slots: slots}})
		if err != nil {
			t.Fatal(err)
		}
	}
	setGroup(9)
	m := wire.DeliveryMessage{Kind: wire.DeliveryDelta, Meta: wire.DeliveryMeta{Msg: 17, Group: "blue", Key: "ball", Version: 2, Base: 1, Generation: 1}, Body: []byte("delta")}
	if _, err := l.Handle(h, m); err != nil {
		t.Fatal(err)
	}
	setGroup(9, 30)
	m.Kind, m.Meta.Base, m.Body = wire.DeliveryLatest, 0, []byte("full")
	one, upper, err := r.quoteDelivery(h, m)
	if err != nil || upper != 2*one {
		t.Fatalf("private upper: %d %d %v", one, upper, err)
	}
	r.delivery.budget = newBucket(int(upper))
	out, err := r.handleBudgetedDelivery(h, m)
	if err != nil || len(out) != 1 || out[0].Slot != 9 || int64(len(budgetRS(t, r, out[0].Message)[0])) != one || r.delivery.budget.tokens != float64(upper-one) {
		t.Fatalf("repair grant/charge: %v %+v remaining=%g", err, out, r.delivery.budget.tokens)
	}
}

func TestDL1OriginBudgetDeferredFull(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "dependency", 3)
	h := r.actorLocked(r.host)
	l := r.delivery.ledger
	event := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Stream: "ops", Request: "prev", Generation: 1}, Body: []byte("turn")}
	if _, err := l.Handle(h, event); err != nil {
		t.Fatal(err)
	}
	// 依赖水位只能配单席目标：给两个席位各发一份带 After 的完整值，发布时都还不能下发。
	var cost int64
	var pending []wire.DeliveryMessage
	for _, slot := range []uint32{2, 3} {
		m := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Msg: 17, Target: slot, Stream: "ops", After: 1, Key: "ball", Version: 1, Generation: 1}, Body: []byte("pose")}
		_, c, err := r.quoteDelivery(h, m)
		if err != nil {
			t.Fatal(err)
		}
		cost += c
		pending = append(pending, m)
	}
	r.delivery.budget = newBucket(int(cost))
	for _, m := range pending {
		if out, err := r.handleBudgetedDelivery(h, m); err != nil || len(out) != 0 {
			t.Fatalf("deferred full not prepaid: %v %+v left=%g", err, out, r.delivery.budget.tokens)
		}
	}
	if r.delivery.budget.tokens != 0 {
		t.Fatalf("deferred full not prepaid: left=%g", r.delivery.budget.tokens)
	}
	// With zero tokens both readers can retrieve the now-applicable full.
	var actual int64
	for _, slot := range []uint32{2, 3} {
		a := r.actorLocked(r.members[slot])
		if _, err := r.handleBudgetedDelivery(a, wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "ops", Cursor: 1, Generation: 1}}); err != nil {
			t.Fatal(err)
		}
		o, err := r.handleBudgetedDelivery(a, wire.DeliveryMessage{Kind: wire.DeliveryNeedFull, Meta: wire.DeliveryMeta{Stream: "ops", Msg: 17, Key: "ball", Generation: 1}})
		if err != nil || len(o) != 1 || o[0].Slot != slot || o[0].Message.Kind != wire.DeliveryLatest || string(o[0].Message.Body) != "pose" {
			t.Fatalf("repair seat %d: %v %+v", slot, err, o)
		}
		actual += int64(len(budgetRS(t, r, o[0].Message)[0]))
	}
	if actual != cost || r.delivery.budget.tokens != 0 {
		t.Fatalf("refunded or double-charged: %d vs %d tokens=%g", actual, cost, r.delivery.budget.tokens)
	}
}

func TestDL1OriginBudgetBusySlowReplay(t *testing.T) {
	for _, mode := range []string{"session", "recoverable"} {
		t.Run(mode, func(t *testing.T) {
			s := budgetServer()
			s.config.SendQueueFrames = 4
			r := budgetRoom(t, s, mode, "hot", 4)
			other := budgetRoom(t, s, mode, "independent", 2)
			host, fast, slow, offline := r.host, r.members[2], r.members[3], r.members[4]
			delete(r.members, 4)
			budgetSend(t, r, host, wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint, Body: []byte("before")})
			event := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Stream: "ops", Msg: 17, Request: "one", Generation: 1}, Body: []byte("turn")}
			_, cost, err := r.quoteDelivery(r.actorLocked(host), event)
			if err != nil {
				t.Fatal(err)
			}
			s.config.DeliveryRoomBytesPerSecond = int(cost) // production lazy initialization, separately in both rooms
			// 4 frame slots: 2 strict events + the intact control and state reserves.
			f := budgetRS(t, r, event)[0]
			for range 2 {
				if !slow.enqueueDelivery(event, f) {
					t.Fatal("failed to prefill slow queue")
				}
			}
			budgetSend(t, r, host, event)
			budgetReceipt(t, host, "committed", "one")
			if out := budgetDrain(t, fast); len(out) != 1 || out[0].Meta.Cursor != 1 || string(out[0].Body) != "turn" {
				t.Fatalf("fast seat: %+v", out)
			}
			if !slow.closing || slow.reason != wire.RelayReasonSlowConsumer || r.delivery.budget.tokens != 0 {
				t.Fatalf("slow=%v reason=%v left=%g", slow.closing, slow.reason, r.delivery.budget.tokens)
			}
			before, err := r.delivery.ledger.MarshalBinary()
			if err != nil {
				t.Fatal(err)
			}
			rev := r.delivery.revision
			two := event
			two.Meta.Request = "two"
			budgetSend(t, r, host, two)
			budgetReceipt(t, host, "busy", "two")
			after, err := r.delivery.ledger.MarshalBinary()
			if err != nil || !bytes.Equal(before, after) || r.delivery.revision != rev {
				t.Fatalf("busy changed ledger or revision: %v %d -> %d", err, rev, r.delivery.revision)
			}
			budgetSend(t, r, host, wire.DeliveryMessage{Kind: wire.DeliveryQuery, Meta: wire.DeliveryMeta{Request: "two"}})
			budgetReceipt(t, host, "unknown", "two")
			budgetSend(t, r, host, event)
			budgetReceipt(t, host, "committed", "one")
			bad := event
			bad.Body = []byte("conflicting retry")
			budgetSend(t, r, host, bad)
			budgetReceipt(t, host, "rejected", "one")
			if r.delivery.ledger.Tail != 1 || len(budgetDrain(t, fast)) != 0 {
				t.Fatal("retry reissued fanout")
			}
			budgetSend(t, other, other.host, two)
			budgetReceipt(t, other.host, "committed", "two")
			// These are reauthenticated sockets for the same reserved seats. No
			// new host publication or refill is required to obtain the unpaid tail.
			r.members[4] = offline
			r.members[3] = &conn{server: s, slot: 3, account: slow.account, claims: slow.claims, deliveryQ: new(deliveryQueue)}
			for _, c := range []*conn{r.members[3], offline} {
				budgetSend(t, r, c, wire.DeliveryMessage{Kind: wire.DeliveryResume, Meta: wire.DeliveryMeta{Stream: "ops"}})
				out := budgetDrain(t, c)
				if len(out) != 2 || out[0].Kind != wire.DeliveryEvent || out[0].Meta.Request != "one" || out[0].Meta.Cursor != 1 || string(out[0].Body) != "turn" || out[1].Meta.Code != "caught_up" || out[1].Meta.Cursor != 1 {
					t.Fatalf("seat %d replay: %+v", c.slot, out)
				}
			}
			if r.delivery.budget.tokens != 0 {
				t.Fatal("replay changed original charge")
			}
			if mode == "session" {
				if s.DeliveryStats().StoreSaves != 0 {
					t.Fatal("session wrote storage")
				}
				return
			}
			rec, err := s.config.DeliveryStore.Acquire(context.Background(), "hot", 2, "successor", false)
			if err != nil {
				t.Fatal(err)
			}
			next := &room{id: r.id, maxMembers: 4, delivery: &roomDelivery{ledger: delivery.NewLedger(), incarnation: "hot", policy: "p", policyDigest: r.delivery.policyDigest, generation: 2}}
			if err = next.decodeDurable(rec.Data); err != nil {
				t.Fatal(err)
			}
			a := r.actorLocked(fast)
			a.Epoch = next.epoch
			a.Candidate = true
			out, err := next.delivery.ledger.Restore(a, 0, 0)
			if err != nil || len(out) != 3 || string(out[0].Message.Body) != "before" || out[1].Message.Meta.Request != "one" || string(out[1].Message.Body) != "turn" || out[2].Message.Meta.Code != "caught_up" || out[2].Message.Meta.Cursor != 1 {
				t.Fatalf("takeover: %+v %v", out, err)
			}
		})
	}
}
