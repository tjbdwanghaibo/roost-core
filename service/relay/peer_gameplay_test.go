package relay_test

import (
	"fmt"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 同一普通房并用两条路径。标点不进入共享状态；同一件道具的两个请求由玩法房主
// 裁决一个赢家。重连者取当前视图，不能靠重放未送到的 Room 消息恢复。
func TestPeerHintAndHostedPickup(t *testing.T) {
	const room = "peer-hint-hosted-pickup"
	const hint, pickup, result, snapshot = 301, 302, 303, 304
	h := newHarness(t, false, nil)
	host, a, b := h.room3(room)
	a.send(wire.FlagRelayRoom, hint, b.slot, []byte("mark:bridge"))
	b.expect(wire.RelayRoom, hint, a.slot, "mark:bridge")

	// 两个请求都发出再让房主处理；不假定两个独立连接之间的到达先后。
	a.send(wire.FlagRelayGame, pickup, wire.RelayAll, []byte("key:7"))
	b.send(wire.FlagRelayGame, pickup, wire.RelayAll, []byte("key:7"))
	var owner uint32
	var revision int
	seen := map[uint32]bool{}
	for range 2 {
		p := host.read()
		if p.RelayChannel() != wire.RelayGame || p.MsgID != pickup || string(p.Payload) != "key:7" ||
			(p.Seq != a.slot && p.Seq != b.slot) || seen[p.Seq] {
			t.Fatalf("unexpected pickup at host: %+v", p)
		}
		seen[p.Seq] = true
		if owner == 0 { // 游戏规则：第一个经房主受理的请求获得道具。
			owner, revision = p.Seq, revision+1
		}
	}
	if revision != 1 || len(seen) != 2 {
		t.Fatalf("picked %d times for %d requesters", revision, len(seen))
	}
	view := fmt.Sprintf("rev:%d;key:7;owner:%d", revision, owner)
	host.send(wire.FlagRelayGame, result, wire.RelayAll, []byte(view))
	for _, c := range []*client{a, b} {
		c.expect(wire.RelayGame, result, host.slot, view)
	}
	if err := b.conn.Close(); err != nil {
		t.Fatal(err)
	}
	host.expectMember(wire.RelayOpMemberLeft, b.slot, wire.RelayReasonDisconnected, "acc-b")
	a.send(wire.FlagRelayRoom, hint, b.slot, []byte("mark:expired"))
	a.ping("processed") // 上一条已由 Relay 处理，再让相同席位上线。
	back, _ := h.connect(room, "acc-b", token.RoleMember, 8)
	if back.slot != b.slot {
		t.Fatal("returning member did not retain seat")
	}
	host.expectMember(wire.RelayOpMemberJoined, back.slot, wire.RelayReasonNone, "acc-b")
	host.send(wire.FlagRelayGame, snapshot, back.slot, []byte(view))
	back.expect(wire.RelayGame, snapshot, host.slot, view)
}
