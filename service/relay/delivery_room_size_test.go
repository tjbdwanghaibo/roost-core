package relay

import (
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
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
