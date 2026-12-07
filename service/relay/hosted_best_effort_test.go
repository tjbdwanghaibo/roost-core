package relay_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/relay/besteffort"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 两个用例都用普通令牌、TCP 回环和游戏帧。成员视图的可见性、结果的编号与恢复策略是
// 测试里玩法自己的约定；Relay 只负责定向转发、缓存不透明的检查点和通知角色变化。
func TestHostedBestEffortMemberReconnect(t *testing.T) {
	const room = "hosted-member-reconnect"
	const view, tick = 101, 102
	h := newHarness(t, false, nil)
	host, member, bystander := h.room3(room)
	if err := member.conn.Close(); err != nil {
		t.Fatal(err)
	}
	host.expectMember(wire.RelayOpMemberLeft, member.slot, wire.RelayReasonDisconnected, "acc-a")

	back, welcome := h.connect(room, "acc-a", token.RoleMember, 8)
	if back.slot != member.slot || welcome != (wire.RelayWelcome{HostSlot: host.slot}) {
		t.Fatalf("returning member slot %d welcome %+v", back.slot, welcome)
	}
	joined := host.read()
	m, err := wire.DecodeRelayMember(joined.Payload)
	if err != nil || joined.RelayChannel() != wire.RelayControl || joined.MsgID != wire.RelayOpMemberJoined ||
		joined.Seq != member.slot || m != (wire.RelayMember{Account: "acc-a"}) {
		t.Fatalf("expected returning member's join, got frame %+v member %+v (%v)", joined, m, err)
	}
	// 用房主收到的账号选视图、槽位选收件人，不用房主迁移用的 RelayOpSnapshot。
	views := map[string]string{"acc-a": "round=4;hand=ace", "acc-b": "round=4;hand=king"}
	host.send(wire.FlagRelayGame, view, joined.Seq, []byte(views[m.Account]))
	host.send(wire.FlagRelayGame, tick, wire.RelayAll, []byte("next tick"))
	back.expect(wire.RelayGame, view, host.slot, "round=4;hand=ace")
	back.expect(wire.RelayGame, tick, host.slot, "next tick")
	// 同一发送连接、同一游戏通道的后续帧是有序屏障：若视图泄露，旁观者先读到的不会是 tick。
	bystander.expect(wire.RelayGame, tick, host.slot, "next tick")
}

func TestHostedBestEffortHostLoss(t *testing.T) {
	const room = "hosted-host-loss"
	const result, endTurn, action, view = 101, 102, 103, 104
	// 只缩短此夹具的断线宽限期；迁移是否完成由线上的角色通知判定，不用计时推断。
	h := newHarness(t, false, func(c *relay.Config) { c.HostGrace = 20 * time.Millisecond })
	host, next, witness := h.room3(room)
	scope := besteffort.Scope{Timeline: room + "/round-1", Epoch: 0}
	tail, err := besteffort.NewTail(scope, 8, 1024)
	if err != nil {
		t.Fatal(err)
	}
	type checkpoint struct {
		besteffort.Scope
		Revision uint64
		State    string
	}
	base := checkpoint{scope, 1, "seed"}
	data, err := json.Marshal(base)
	if err != nil {
		t.Fatal(err)
	}
	host.snapshot(7, data) // Relay 快照序号 7 与玩法结果号 1 不同。
	// 本夹具的游戏载荷：第一字节是任期内的结果号，余下是奖励名；Relay 不解析。
	host.send(wire.FlagRelayGame, result, wire.RelayAll, []byte("\x02coin"))
	// 模拟旧房主只把第 3 项送到另一席；不指望在 loopback 上随机丢包。
	host.send(wire.FlagRelayGame, result, witness.slot, []byte("\x03gem"))
	host.send(wire.FlagRelayGame, result, wire.RelayAll, []byte("\x04key"))
	host.send(wire.FlagRelayGame, endTurn, next.slot, nil)
	for _, want := range []string{"\x02coin", "\x03gem", "\x04key"} {
		witness.expect(wire.RelayGame, result, host.slot, want)
	}
	// 候选只留自己实际读到的结果，不把「看见 4」解释为「收到截至 4 的每一项」。
	var observed []uint64
	for {
		p := next.read()
		if p.RelayChannel() != wire.RelayGame || p.Seq != host.slot {
			t.Fatalf("candidate expected old host game frame, got %+v", p)
		}
		if p.MsgID == endTurn {
			break
		}
		if p.MsgID != result || len(p.Payload) < 2 {
			t.Fatalf("candidate got unexpected game frame %+v", p)
		}
		rev := uint64(p.Payload[0])
		if !tail.Observe(scope, rev, p.Payload[1:]) {
			t.Fatalf("candidate did not retain revision %d", rev)
		}
		observed = append(observed, rev)
	}
	if !slices.Equal(observed, []uint64{2, 4}) {
		t.Fatalf("candidate observed %v; want 2 and 4 only", observed)
	}
	if err := host.conn.Close(); err != nil { // 没有 Leave、Transfer 或交接数据。
		t.Fatal(err)
	}
	offer := next.expectYouAreHost(1)
	if offer.Source != wire.RelayStateSnapshot || offer.SnapshotSeq != 7 {
		t.Fatalf("expected cached checkpoint 7, got %+v", offer)
	}
	var restored checkpoint
	if err := json.Unmarshal(offer.State, &restored); err != nil || restored != base {
		t.Fatalf("restored checkpoint %+v (%v); want %+v", restored, err, base)
	}
	recovered := []string{restored.State}
	// 只用旧生产者的 scope 和检查点的玩法游标；看到的 4 也不能越过缺失的 3 生效。
	for _, r := range tail.After(restored.Scope, restored.Revision) {
		recovered = append(recovered, string(r.Body))
	}
	next.ready(offer.Epoch) // 第 3 项仍然缺失，不要求 witness 补报才开新任期。
	for _, c := range []*client{next, witness} {
		c.expectHostChanged(1, next.slot, "acc-a")
	}

	back, welcome := h.connect(room, "host", token.RoleHost, 8)
	if back.slot != host.slot || welcome != (wire.RelayWelcome{HostSlot: next.slot, Epoch: 1}) {
		t.Fatalf("old host returned as slot %d welcome %+v", back.slot, welcome)
	}
	next.expectMember(wire.RelayOpMemberJoined, back.slot, wire.RelayReasonNone, "host")
	// 即使旧房主写别的成员作目标，请求也只上行到新房主；新房主用恢复的状态处理新一手。
	back.send(wire.FlagRelayGame, action, witness.slot, []byte("plant"))
	next.expect(wire.RelayGame, action, back.slot, "plant")
	recovered = append(recovered, "tree")
	next.send(wire.FlagRelayGame, view, wire.RelayAll, []byte(strings.Join(recovered, ";")))
	for _, c := range []*client{back, witness} {
		c.expect(wire.RelayGame, view, next.slot, "seed;coin;tree")
	}
}
