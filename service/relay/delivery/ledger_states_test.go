package delivery

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func stateActorDL1(slot uint32, seats []Seat) Actor {
	return Actor{Slot: slot, Epoch: 7, Host: slot == 1, Seats: seats}
}
func stateHandleDL1(t *testing.T, l *Ledger, a Actor, kind uint8, x wire.DeliveryMeta, b []byte) []Output {
	t.Helper()
	x.Epoch, x.Generation = a.Epoch, 3
	out, err := l.Handle(a, wire.DeliveryMessage{Kind: kind, Meta: x, Body: b})
	if err != nil {
		t.Fatalf("kind %d: %v", kind, err)
	}
	return out
}
func stateWantDL1(t *testing.T, out []Output, to uint32, kind uint8, version uint64, from uint32, body string) {
	t.Helper()
	if len(out) != 1 || out[0].Slot != to || out[0].Message.Kind != kind || out[0].Message.Meta.Version != version || out[0].Message.Meta.From != from || string(out[0].Message.Body) != body {
		t.Fatalf("got %+v; want only slot=%d kind=%d version=%d from=%d body=%q", out, to, kind, version, from, body)
	}
}
func stateDenyDL1(t *testing.T, l *Ledger, a Actor, kind uint8, x wire.DeliveryMeta) {
	t.Helper()
	x.Epoch, x.Generation = a.Epoch, 3
	if out, err := l.Handle(a, wire.DeliveryMessage{Kind: kind, Meta: x}); err == nil || len(out) != 0 {
		t.Fatalf("accepted %+v kind %d from %d: %+v, %v", x, kind, a.Slot, out, err)
	}
}

func TestStateDL1IdleProducerLastFullAndFrozenAudience(t *testing.T) {
	seats := []Seat{{1, "writer", true}, {2, "away", false}, {3, "fast", true}}
	l := NewLedger()
	h := stateActorDL1(1, seats)
	x := wire.DeliveryMeta{Stream: "arena", Key: "ball#1/xy", Msg: 4102, Version: 11}
	stateHandleDL1(t, l, h, wire.DeliveryLatest, x, []byte("penultimate"))
	x.Version = 12
	body := []byte("the final position")
	out := stateHandleDL1(t, l, h, wire.DeliveryLatest, x, body)
	body[0] = 'X'
	stateWantDL1(t, out, 3, wire.DeliveryLatest, 12, 1, "the final position")
	image, err := l.MarshalBinary()
	if err != nil || bytes.Count(image, []byte(base64.StdEncoding.EncodeToString([]byte("the final position")))) != 1 || len(l.States) != 1 {
		t.Fatalf("full state not frozen/shared in one row: %v", err)
	}
	var restored Ledger
	if err := restored.UnmarshalBinary(image); err != nil {
		t.Fatal(err)
	}
	seats[1].Online = true
	seats = append(seats, Seat{4, "late", true})
	for _, slot := range []uint32{1, 4} {
		if o := stateHandleDL1(t, &restored, stateActorDL1(slot, seats), wire.DeliveryResume, wire.DeliveryMeta{}, nil); len(o) != 0 {
			t.Fatalf("historical broadcast leaked to %d: %+v", slot, o)
		}
	}
	out = stateHandleDL1(t, &restored, stateActorDL1(2, seats), wire.DeliveryResume, wire.DeliveryMeta{}, nil)
	stateWantDL1(t, out, 2, wire.DeliveryLatest, 12, 1, "the final position")
	seats[1].Account = "another account"
	if o := stateHandleDL1(t, &restored, stateActorDL1(2, seats), wire.DeliveryResume, wire.DeliveryMeta{}, nil); len(o) != 0 {
		t.Fatalf("slot reused without account match: %+v", o)
	}
}

func TestStateDL1DeltaRepairIsCurrentAuthorizedAndDoesNotResurrectACL(t *testing.T) {
	seats := []Seat{{1, "writer", true}, {2, "p", true}, {3, "q", true}, {4, "x", true}}
	l := NewLedger()
	h := stateActorDL1(1, seats)
	group := func(slots ...uint32) {
		stateHandleDL1(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "private", Slots: slots}, nil)
	}
	group(2, 3)
	x := wire.DeliveryMeta{Stream: "pose", Group: "private", Key: "orc#1", Msg: 9, Version: 6}
	stateHandleDL1(t, l, h, wire.DeliveryLatest, x, []byte("secret-six"))
	x.Version, x.Base = 7, 6
	if o := stateHandleDL1(t, l, h, wire.DeliveryDelta, x, []byte("+1")); len(o) != 2 || o[0].Message.Kind != wire.DeliveryDelta || o[1].Message.Kind != wire.DeliveryDelta {
		t.Fatalf("matching live links not forwarded: %+v", o)
	}
	r := x
	r.Base = 0
	o := stateHandleDL1(t, l, stateActorDL1(2, seats), wire.DeliveryNeedFull, r, nil)
	stateWantDL1(t, o, 1, wire.DeliveryNeedFull, 7, 2, "")
	if o[0].Message.Meta.Stream != "pose" || o[0].Message.Meta.Group != "private" || o[0].Message.Meta.Key != "orc#1" || o[0].Message.Meta.Target != 0 {
		t.Fatal("repair changed state domain", o)
	}
	stateDenyDL1(t, l, stateActorDL1(4, seats), wire.DeliveryNeedFull, r)
	group(2)
	group(2, 3)
	stateDenyDL1(t, l, stateActorDL1(3, seats), wire.DeliveryNeedFull, r)
	if o := stateHandleDL1(t, l, stateActorDL1(3, seats), wire.DeliveryResume, wire.DeliveryMeta{}, nil); len(o) != 0 {
		t.Fatalf("group rejoin restored stale visibility: %+v", o)
	}
	// A Full at the Delta's exact version is a repair, not a fresh grant.
	o = stateHandleDL1(t, l, h, wire.DeliveryLatest, r, []byte("correct-seven"))
	stateWantDL1(t, o, 2, wire.DeliveryLatest, 7, 1, "correct-seven")
	stateDenyDL1(t, l, h, wire.DeliveryLatest, r)
	stateDenyDL1(t, l, h, wire.DeliveryDelta, x)
	r.Group = "" // C# omits group and target; unambiguous authorized domain only
	o = stateHandleDL1(t, l, stateActorDL1(2, seats), wire.DeliveryNeedFull, r, nil)
	stateWantDL1(t, o, 2, wire.DeliveryLatest, 7, 1, "correct-seven")
	r.Version++
	stateDenyDL1(t, l, stateActorDL1(2, seats), wire.DeliveryNeedFull, r)
	l.Revoke(2)
	r.Version--
	stateDenyDL1(t, l, stateActorDL1(2, seats), wire.DeliveryNeedFull, r)
}

func TestStateDL1UplinkRepairCannotRouteToPeers(t *testing.T) {
	seats := []Seat{{1, "h", true}, {2, "p", true}, {3, "q", true}}
	l := NewLedger()
	a, h := stateActorDL1(2, seats), stateActorDL1(1, seats)
	x := wire.DeliveryMeta{Stream: "stick", Msg: 3, Key: "p#1", Version: 12, Base: 11}
	o := stateHandleDL1(t, l, a, wire.DeliveryDelta, x, []byte("relative"))
	stateWantDL1(t, o, 2, wire.DeliveryNeedFull, 12, 0, "")
	x.Base = 0
	o = stateHandleDL1(t, l, h, wire.DeliveryNeedFull, x, nil)
	stateWantDL1(t, o, 2, wire.DeliveryNeedFull, 12, 1, "")
	stateDenyDL1(t, l, stateActorDL1(3, seats), wire.DeliveryNeedFull, x)
	o = stateHandleDL1(t, l, a, wire.DeliveryLatest, x, []byte("full"))
	stateWantDL1(t, o, 0, wire.DeliveryLatest, 12, 2, "full")
	o = stateHandleDL1(t, l, h, wire.DeliveryNeedFull, x, nil)
	stateWantDL1(t, o, 0, wire.DeliveryLatest, 12, 2, "full")
	x.From = 2
	stateDenyDL1(t, l, h, wire.DeliveryNeedFull, x)
	x.From, x.Target = 0, 3
	stateDenyDL1(t, l, a, wire.DeliveryLatest, x)
	x.Target, x.Group = 0, "peers"
	stateDenyDL1(t, l, a, wire.DeliveryLatest, x)
	x.Group, x.From = "", 2
	stateDenyDL1(t, l, a, wire.DeliveryLatest, x)
	candidate := h
	candidate.Host, candidate.Candidate = false, true
	if o := stateHandleDL1(t, l, candidate, wire.DeliveryResume, wire.DeliveryMeta{}, nil); len(o) != 0 {
		t.Fatal("candidate inherits upstream", o)
	}
	h.Epoch++
	if o := stateHandleDL1(t, l, h, wire.DeliveryResume, wire.DeliveryMeta{}, nil); len(o) != 0 {
		t.Fatal("new authority inherits upstream", o)
	}
	l.Revoke(2)
	if len(l.States) != 0 {
		t.Fatal("producer departure did not revoke its route")
	}
}

func TestStateDL1PrerequisiteRequiresGameplayACK(t *testing.T) {
	seats := []Seat{{1, "h", true}, {2, "p", false}}
	l := NewLedger()
	h := stateActorDL1(1, seats)
	stateHandleDL1(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Request: "create", Stream: "ops", Msg: 2}, []byte("create"))
	x := wire.DeliveryMeta{Target: 2, Stream: "ops", After: 1, Key: "orb#1/pos", Msg: 41, Version: 3}
	for v := uint64(3); v <= 4; v++ {
		x.Version = v
		if out := stateHandleDL1(t, l, h, wire.DeliveryLatest, x, []byte(fmt.Sprint(v))); len(out) != 0 {
			t.Fatal("delivered too early", out)
		}
	}
	seats[1].Online = true
	p := stateActorDL1(2, seats)
	for _, ask := range []wire.DeliveryMeta{{}, {Stream: "ops"}} {
		for _, o := range stateHandleDL1(t, l, p, wire.DeliveryResume, ask, nil) {
			if o.Message.Kind == wire.DeliveryLatest {
				t.Fatal("mere replay/read offered dependent value", o)
			}
		}
	}
	r := x
	r.After = 0
	if out := stateHandleDL1(t, l, p, wire.DeliveryNeedFull, r, nil); len(out) != 0 {
		t.Fatal("NeedFull bypassed dependency", out)
	}
	ack := wire.DeliveryMeta{Stream: "ops", Cursor: 1}
	out := stateHandleDL1(t, l, p, wire.DeliveryApplied, ack, nil)
	if len(out) != 2 || out[0].Message.Meta.Code != "applied" {
		t.Fatalf("advancing ACK must wake the pending last value without any new publication: %+v", out)
	}
	stateWantDL1(t, out[1:], 2, wire.DeliveryLatest, 4, 1, "4")
	if out := stateHandleDL1(t, l, p, wire.DeliveryApplied, ack, nil); len(out) != 1 || out[0].Message.Kind != wire.DeliveryReceipt {
		t.Fatalf("duplicate ACK amplified replay: %+v", out)
	}
}

// After 是某一个席位在该流上已应用的序号，只对单席 Target 有意义：各席的流序号从自己获得读权时起算，
// 广播或组发布只带一个 After，晚进房的席位够不到这个水位，事件不再产生时永远拿不到末值。
// 所以带 After 的广播/组状态在准入处拒绝、不留任何记录；指向单席的照常按该席的确认放行。
func TestStateDL1PrerequisiteOnlyForSingleSeatTarget(t *testing.T) {
	seats := []Seat{{1, "h", true}, {2, "early", true}, {3, "late", true}}
	l := NewLedger()
	h := stateActorDL1(1, seats)
	stateHandleDL1(t, l, h, wire.DeliveryGroup, wire.DeliveryMeta{Group: "blue", Slots: []uint32{2, 3}}, nil)
	stateHandleDL1(t, l, h, wire.DeliveryEvent, wire.DeliveryMeta{Request: "kick-off", Stream: "ops", Msg: 2}, []byte("go"))
	for _, group := range []string{"", "blue"} {
		stateDenyDL1(t, l, h, wire.DeliveryLatest, wire.DeliveryMeta{Group: group, Stream: "ops", After: 1, Key: "ball", Msg: 41, Version: 1})
		stateDenyDL1(t, l, h, wire.DeliveryDelta, wire.DeliveryMeta{Group: group, Stream: "ops", After: 1, Key: "ball", Msg: 41, Version: 2, Base: 1})
		stateDenyDL1(t, l, h, wire.DeliveryTransient, wire.DeliveryMeta{Group: group, Stream: "ops", After: 1, Msg: 41, TTL: 50})
	}
	if len(l.States) != 0 {
		t.Fatalf("a refused publication left a route: %+v", l.States)
	}
	x := wire.DeliveryMeta{Target: 3, Stream: "ops", After: 1, Key: "ball", Msg: 41, Version: 1}
	if out := stateHandleDL1(t, l, h, wire.DeliveryLatest, x, []byte("pose")); len(out) != 0 {
		t.Fatal("delivered before the seat applied its prerequisite", out)
	}
	out := stateHandleDL1(t, l, stateActorDL1(3, seats), wire.DeliveryApplied, wire.DeliveryMeta{Stream: "ops", Cursor: 1}, nil)
	if len(out) != 2 {
		t.Fatalf("the seat's own ACK must release its dependent value: %+v", out)
	}
	stateWantDL1(t, out[1:], 3, wire.DeliveryLatest, 1, 1, "pose")
}

func TestStateDL1NeedFullDoesNotEchoRejectedFullForever(t *testing.T) {
	seats := []Seat{{1, "h", true}, {2, "p", true}}
	l := NewLedger()
	x := wire.DeliveryMeta{Target: 2, Key: "piece#4", Msg: 13, Version: 5}
	h, p := stateActorDL1(1, seats), stateActorDL1(2, seats)
	stateHandleDL1(t, l, h, wire.DeliveryLatest, x, []byte("at-rest"))
	before, err := l.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	stateWantDL1(t, stateHandleDL1(t, l, p, wire.DeliveryNeedFull, x, nil), 2, wire.DeliveryLatest, 5, 1, "at-rest")
	stateWantDL1(t, stateHandleDL1(t, l, p, wire.DeliveryNeedFull, x, nil), 1, wire.DeliveryNeedFull, 5, 2, "")
	if o := stateHandleDL1(t, l, p, wire.DeliveryNeedFull, x, nil); len(o) != 0 {
		t.Fatal("automatic repair loop", o)
	}
	after, err := l.MarshalBinary()
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("repair hint was persisted as progress", err)
	}
	stateWantDL1(t, stateHandleDL1(t, l, p, wire.DeliveryResume, wire.DeliveryMeta{}, nil), 2, wire.DeliveryLatest, 5, 1, "at-rest")
	stateWantDL1(t, stateHandleDL1(t, l, p, wire.DeliveryNeedFull, x, nil), 2, wire.DeliveryLatest, 5, 1, "at-rest")
}

func TestStateDL1BoundedAndRefusalIsAtomic(t *testing.T) {
	seats := []Seat{{1, "h", true}, {2, "p", true}, {3, "away", false}}
	l := NewLedger()
	h := stateActorDL1(1, seats)
	x := wire.DeliveryMeta{Key: "blob", Msg: 4, Version: 1}
	stateHandleDL1(t, l, h, wire.DeliveryLatest, x, bytes.Repeat([]byte{'z'}, 320<<10))
	before, err := l.MarshalBinary()
	if err != nil || len(before) > MaxStoreDataBytes || len(before) > l.weight() {
		t.Fatal("image exceeds its own estimate", len(before), l.weight(), err)
	}
	x.Key, x.Epoch, x.Generation = "another", h.Epoch, 3
	if o, err := l.Handle(h, wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: x, Body: bytes.Repeat([]byte{'y'}, 320<<10)}); !errors.Is(err, ErrCapacity) || len(o) != 0 {
		t.Fatal("over-budget state accepted", err)
	}
	after, err := l.MarshalBinary()
	if !bytes.Equal(before, after) || err != nil {
		t.Fatal("capacity refusal changed durable state", err)
	}
	transient := wire.DeliveryMeta{Msg: 5, TTL: maxTTL}
	stateWantDL1(t, stateHandleDL1(t, l, h, wire.DeliveryTransient, transient, []byte("spark")), 2, wire.DeliveryTransient, 0, 1, "spark")
	transient.TTL++
	stateDenyDL1(t, l, h, wire.DeliveryTransient, transient)
	after, err = l.MarshalBinary()
	if !bytes.Equal(before, after) || err != nil {
		t.Fatal("TTL effect entered the durable ledger", err)
	}
}

// 成员上行完整值占路由表和镜像预算。一个成员只能占满自己的份额：之后别的成员的上行状态和房主的发布
// 照常接受；已有的键仍可更新。
func TestStateDL1MemberExhaustsOnlyItsOwnUplinkShare(t *testing.T) {
	seats := []Seat{{1, "h", true}, {2, "noisy", true}, {3, "quiet", true}}
	l := NewLedger()
	h, noisy, quiet := stateActorDL1(1, seats), stateActorDL1(2, seats), stateActorDL1(3, seats)
	put := func(a Actor, key string, version uint64, size int) error {
		_, err := l.Handle(a, wire.DeliveryMessage{Kind: wire.DeliveryLatest,
			Meta: wire.DeliveryMeta{Key: key, Msg: 7, Version: version, Epoch: a.Epoch, Generation: 3}, Body: bytes.Repeat([]byte{'s'}, size)})
		return err
	}
	n := 0
	for ; n <= maxRoutes; n++ {
		if err := put(noisy, fmt.Sprint("k", n), 1, 16); err != nil {
			if !errors.Is(err, ErrCapacity) || n == 0 {
				t.Fatalf("uplink state %d: %v", n, err)
			}
			break
		}
	}
	if n > maxRoutes {
		t.Fatal("one member was never refused")
	}
	if err := put(quiet, "aim", 1, 16); err != nil {
		t.Fatalf("after one member filled its share (%d routes), another member's uplink state: %v", n, err)
	}
	if err := put(h, "ball", 1, 16); err != nil {
		t.Fatalf("after one member filled its share (%d routes), the host's state: %v", n, err)
	}
	if err := put(noisy, "k0", 2, 16); err != nil {
		t.Fatalf("update of an existing key refused: %v", err)
	}
	// 字节份额同理：一个成员的大状态不能占掉别人的预算。
	for i := 0; ; i++ {
		if err := put(noisy, "k0", uint64(3+i), (64<<10)*(i+1)); err != nil {
			if !errors.Is(err, ErrCapacity) {
				t.Fatal(err)
			}
			break
		}
		if i > 16 {
			t.Fatal("one member's state bytes were never refused")
		}
	}
	if err := put(quiet, "aim", 2, 64<<10); err != nil {
		t.Fatalf("after one member filled its byte share, another member's uplink state: %v", err)
	}
	if err := put(h, "ball", 2, 64<<10); err != nil {
		t.Fatalf("after one member filled its byte share, the host's state: %v", err)
	}
}
