//go:build mobagate

package mobads

import (
	"context"
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

type gateRoomTestSession struct {
	gateway.Session // 这些拒绝路径不应回复、更不应关闭其他席位。
	p               gateway.Principal
}

func (s gateRoomTestSession) Principal() gateway.Principal { return s.p }
func (s gateRoomTestSession) ConnectionID() string         { return "fixture-nonce" }

func TestGateRoomRequestBoundary(t *testing.T) {
	d, err := newGateDS(false)
	if err != nil {
		t.Fatal(err)
	}
	p := gateway.Principal{PlayerID: 1, SessionID: "fixture-session"}
	cmd := intent{seq: 0x10203040, op: step, dx: -1}
	pb := append([]byte{0x0a, 7}, cmd.bytes()...)
	if got, err := gateIntent(pb); err != nil || got != cmd {
		t.Fatalf("canonical input: got %+v, %v", got, err)
	}
	for _, tc := range []struct {
		name string
		pid  int64
		id   uint32
		kind wire.PayloadKind
		data []byte
		want error
	}{
		{"unassigned", 0, gateJoinID, wire.PayloadProtobuf, nil, gateway.ErrUnauthenticated},
		{"not-a-seat", seats + 1, gateJoinID, wire.PayloadProtobuf, nil, gateway.ErrUnauthenticated},
		{"self-assigned-seat", 1, gateJoinID, wire.PayloadProtobuf, []byte{0x08, 5}, gateway.ErrInvalidRequest},
		{"input-as-sync", 1, gateInputID, wire.PayloadSync, pb, gateway.ErrInvalidRequest},
		{"raw-input", 1, gateInputID, wire.PayloadProtobuf, cmd.bytes(), gateway.ErrInvalidRequest},
		{"extra-input-field", 1, gateInputID, wire.PayloadProtobuf, append(append([]byte(nil), pb...), 0x10, 5), gateway.ErrInvalidRequest},
		{"downlink-as-input", 1, gateFrameID, wire.PayloadProtobuf, nil, gateway.ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			principal := p
			principal.PlayerID = tc.pid
			reply, err := d.dispatch(context.Background(), gateRoomTestSession{p: principal}, tc.id, 1, tc.kind, tc.data)
			if !errors.Is(err, tc.want) || reply != nil {
				t.Fatalf("got reply %v, err %v; want no reply, %v", reply, err, tc.want)
			}
		})
	}
	if err := d.close(); err != nil {
		t.Fatal(err) // 验证在进入房间之前就拒绝了请求，不影响房间健康。
	}
	if got := d.stats().(gateRoomStats); got != (gateRoomStats{}) {
		t.Fatalf("rejected packets affected room: %+v", got)
	}
}

func TestGateRoomLateCloseMatchesEntireBinding(t *testing.T) {
	old := gateway.Binding{PlayerID: 1, SessionID: "sid", ConnectionNonce: "old", BindID: "old"}
	fresh := old
	fresh.ConnectionNonce, fresh.BindID = "fresh", "fresh"
	o := gateRoomOwner{}
	p := &gateRoomPeer{binding: fresh, stream: stream{epoch: 2}, pending: []intent{{seq: 3}}}
	o.peers[1] = p
	o.leave(old) // SID 和玩家号均未变。
	sameNonceDifferentLifetime := fresh
	sameNonceDifferentLifetime.BindID = "other"
	o.leave(sameNonceDifferentLifetime)
	if o.peers[1] != p || o.counts.Abandoned != 0 {
		t.Fatal("late close removed a different lifetime")
	}
	o.leave(fresh)
	o.leave(fresh)
	if o.peers[1] != nil || o.counts.Abandoned != 1 {
		t.Fatal("close must abandon the matching binding's queue exactly once")
	}
}
