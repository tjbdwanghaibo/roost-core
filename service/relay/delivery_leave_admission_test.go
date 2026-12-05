package relay

import (
	"context"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 验权服务已读到 OK，但回包还在路上就收到了针对该账号的 leave；当时没有 socket、没有已建席位。
// 这个 OK 不准在已确认的撤权后创造第一张旧席位。新的验权可以正常重进，不依赖账号墓碑。
func TestDeliveryLeaveWhileAdmissionReplyInFlight(t *testing.T) {
	c, _ := newDeliveryQueueTestConn(t, 32, 1<<20)
	var s *Server
	var err error
	first := true
	s, err = NewServer(Config{Instance: "writer", TokenKey: []byte("local-leave-test-key-0000"), DeliveryBootID: "boot", DeliveryPolicies: map[string]map[uint32]uint32{"game": {1: 1 << wire.DeliveryEvent}}}, nil, AdmissionFunc(func(context.Context, AdmitRequest) error {
		if first {
			first = false
			s.LeaveBoundSeq("r", "guest", "inc", 1, "boot", 1)
		}
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer s.stop()
	d := &roomDelivery{mode: "session", policy: "game", incarnation: "inc", generation: 1, ledger: delivery.NewLedger()}
	r := &room{server: s, id: "r", maxMembers: 2, delivery: d, seats: map[string]uint32{"host": 1}, members: map[uint32]*conn{}, hostAccount: "host", hostSlot: 1, nextSlot: 2}
	s.rooms[r.id] = r
	claims := token.Claims{Relay: "writer", Room: r.id, Account: "guest", Role: token.RoleMember, MaxMembers: 2, Delivery: "session", Policy: "game", Incarnation: "inc", Generation: 1, ExpiresAt: time.Now().Add(time.Minute)}
	c.server, c.account, c.claims = s, "guest", claims
	attempt := func() wire.RelayReason {
		var f admissionFence
		if reason := s.checkWithLobby(claims, &f); reason != wire.RelayReasonNone {
			t.Fatalf("unexpected authority rejection: %v", reason)
		}
		_, reason := s.admit(claims, c, f)
		return reason
	}
	if reason := attempt(); reason != wire.RelayReasonLobbyRejected || r.seats["guest"] != 0 || r.nextSlot != 2 {
		t.Fatalf("pre-release verification created seat: reason=%v seats=%v", reason, r.seats)
	}
	if reason := attempt(); reason != wire.RelayReasonNone || r.seats["guest"] != 2 {
		t.Fatalf("freshly verified join blocked: reason=%v seats=%v", reason, r.seats)
	}
}
