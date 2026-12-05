package relay

import (
	"fmt"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// A member can send a full state to the host without knowing its slot. The
// queued encoded payload must be retractable when that host becomes a member.
func TestDeliveryQueuedUplinkExpiresWithHostRole(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "role", 3)
	old := r.host
	budgetSend(t, r, old, wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint, Meta: wire.DeliveryMeta{Generation: 1}, Body: []byte("game-at-zero")}) // 没有检查点不能转交
	budgetSend(t, r, r.members[2], wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Msg: 17, Key: "private", Version: 1}, Body: []byte("host only")})
	q := old.deliveryQ
	if q.pending.Len() != 1 || q.pending.Front().Value.(*deliveryFrame).scope.group != dlRoleQueue {
		t.Fatal("host-only output not bound to role")
	}
	r.transfer(old, 3, wire.RelayTransfer{})
	r.mu.Lock()
	r.stopTimerLocked()
	r.mu.Unlock()
	if r.host != nil || r.candidate != r.members[3] || q.pending.Len() != 1 || q.pending.Front().Value.(*deliveryFrame).class != deliveryControl {
		t.Fatal("former authority kept pending member state")
	}
}

func TestDeliveryEventMustFitRecoveryBeforeCommit(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "size", 2)
	m := wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Stream: "play", Request: "size", Generation: 1}}
	probe := m
	probe.Meta.From = math.MaxUint32
	probe.Meta.Generation = math.MaxUint64
	probe.Meta.Epoch = math.MaxUint64
	probe.Meta.Cursor = math.MaxUint64
	live, err := wire.EncodeDelivery(probe)
	if err != nil {
		t.Fatal(err)
	}
	probe.Meta.Code, probe.Meta.Stream = m.Meta.Stream, "authority"
	tail, err := wire.EncodeDelivery(probe)
	if err != nil || len(tail) <= len(live) {
		t.Fatal(len(live), len(tail), err)
	}
	cap := r.server.config.MaxPayloadBytes
	m.Body = make([]byte, cap-len(live))
	budgetSend(t, r, r.host, m)
	budgetReceipt(t, r.host, "too_big", m.Meta.Request)
	if r.delivery.ledger.Tail != 0 || r.members[2].deliveryQ.pending.Len() != 0 {
		t.Fatal("unrecoverable event committed or published")
	}
	// Exact fit in the authority representation: same ID is still free to submit.
	m.Body = m.Body[:cap-len(tail)]
	budgetSend(t, r, r.host, m)
	budgetReceipt(t, r.host, "committed", m.Meta.Request)
	if r.delivery.ledger.Tail != 1 {
		t.Fatal("valid borderline event not accepted")
	}
}

// 被踢的账号在房间存续期间不能再进，它的重试身份不再有用：踢人后它占的去重表份额释放。仍被未裁剪事件
// 引用的裁决保留（恢复校验要靠它对上事件）；别的成员待决意图的次序不变，镜像仍能通过恢复校验。
func TestDeliveryKickReleasesMemberRequestShare(t *testing.T) {
	s := budgetServer()
	s.report = ReporterFunc(func(Report) {}) // 踢人会发 member_left 报告
	r := budgetRoom(t, s, "session", "kick", 3)
	l := r.delivery.ledger
	intent := func(c *conn, id string) {
		budgetSend(t, r, c, wire.DeliveryMessage{Kind: wire.DeliveryIntent, Meta: wire.DeliveryMeta{Msg: 17, Request: id}, Body: []byte("press")})
	}
	for i := range 20 {
		id := fmt.Sprint("i", i)
		intent(r.members[2], id)
		if i%2 == 0 {
			budgetSend(t, r, r.host, wire.DeliveryMessage{Kind: wire.DeliveryRejectIntent, Meta: wire.DeliveryMeta{From: 2, Ref: id}})
		} else {
			budgetSend(t, r, r.host, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Stream: "play", Request: "e" + id, From: 2, Ref: id}, Body: []byte("turn")})
		}
	}
	for i := range 30 {
		intent(r.members[2], fmt.Sprint("p", i)) // 没裁决：踢人时转成 rejected
	}
	intent(r.members[3], "kept") // 排在被踢成员的待决意图之后
	for _, c := range r.members {
		budgetDrain(t, c)
	}
	if got := len(l.Requests); got != 20+10+30+1 {
		t.Fatalf("fixture: %d results", got)
	}
	r.kick(r.host, 2)
	// 留下：10 条事件自己的结果、被这 10 条事件引用的 10 个裁决、另一个成员的 1 个待决意图。
	if got := len(l.Requests); got != 10+10+1 {
		t.Fatalf("the kicked member still occupies the request table: %d results, want %d", got, 10+10+1)
	}
	image, err := l.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if err := delivery.NewLedger().UnmarshalBinaryForRoom(image, r.seats, r.nextSlot, r.epoch); err != nil {
		t.Fatalf("image after the release does not restore: %v", err)
	}
	r.host.discardDeliveryLocked() // 队列里有 member_left 控制帧，不是 DL1
	budgetSend(t, r, r.host, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Stream: "play", Request: "decide-kept", From: 3, Ref: "kept"}, Body: []byte("turn")})
	budgetSend(t, r, r.members[3], wire.DeliveryMessage{Kind: wire.DeliveryQuery, Meta: wire.DeliveryMeta{Request: "kept"}})
	found := false
	for _, m := range budgetDrain(t, r.members[3]) {
		found = found || m.Kind == wire.DeliveryReceipt && m.Meta.Request == "kept" && m.Meta.Code == "committed"
	}
	if !found {
		t.Fatal("another member's pending intent was lost by the release")
	}
}

// 一个席位一直不确认，房主发往它所在流的严格事件最终被拒。capacity 回执带上卡住的席位（target）和流，
// 房主才知道该等谁、或者踢谁；别的席位照常确认不受影响。
func TestDeliveryCapacityReceiptNamesBlockingSeat(t *testing.T) {
	r := budgetRoom(t, budgetServer(), "session", "blocked", 3)
	event := func(i int) {
		budgetSend(t, r, r.host, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 17, Stream: "play", Request: fmt.Sprint("e", i)}, Body: []byte("turn")})
	}
	for i := 1; i <= 1024; i++ {
		event(i)
		budgetSend(t, r, r.members[2], wire.DeliveryMessage{Kind: wire.DeliveryApplied, Meta: wire.DeliveryMeta{Stream: "play", Cursor: uint64(i)}})
		for _, c := range r.members {
			budgetDrain(t, c) // 夹具没有写线程：清掉队列，测的是账本欠账，不是发送队列
		}
	}
	event(1025)
	out := budgetDrain(t, r.host)
	if len(out) != 1 || out[0].Kind != wire.DeliveryReceipt || out[0].Meta.Code != "capacity" || out[0].Meta.Request != "e1025" {
		t.Fatalf("the 1025th unacknowledged event: %+v", out)
	}
	if out[0].Meta.Target != 3 || out[0].Meta.Stream != "play" {
		t.Fatalf("capacity receipt does not name the blocking seat: target=%d stream=%q, want seat 3 on play", out[0].Meta.Target, out[0].Meta.Stream)
	}
}
