package relay_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
)

// 实际经 token、房间策略、Ledger 和 writer 往返；net.Pipe 不把内核缓冲大小当作可重复的时间线。
func TestDL1LargeBaselineRoomRoundTrip(t *testing.T) {
	h := newHarness(t, true, func(c *relay.Config) {
		c.MaxPayloadBytes = 8 << 10
		c.HostIdleTimeout = 30 * time.Second
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1 << wire.DeliveryLatest}}
	})
	host, _ := dlrConnect(h, "queue-chunks", "host", "session", 1)
	guest, _ := dlrConnect(h, "queue-chunks", "guest", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	m := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Generation: 1, Msg: dlrMsg, Key: "avatar#3.pose", Version: 7, Target: guest.slot}, Body: bytes.Repeat([]byte("pose"), 24<<10)}
	full, err := wire.EncodeDelivery(m)
	if err != nil {
		t.Fatal(err)
	}
	parts, err := wire.SplitDelivery(full, 8<<10, wire.DeliveryMaxAssembly)
	if err != nil {
		t.Fatal(err)
	}
	host.send(wire.FlagRelayControl, wire.RelayOpDeliveryChunkUp, 0, parts[0])
	host.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("still alive"))
	host.expect(wire.RelayControl, wire.RelayOpPong, 0, "still alive")
	guest.expectSilence(10 * time.Millisecond)
	for _, p := range parts[1:] {
		host.send(wire.FlagRelayControl, wire.RelayOpDeliveryChunkUp, 0, p)
	}
	var a wire.DeliveryAssembler
	for n := 1; ; n++ {
		p := guest.read()
		if p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpDeliveryChunkDown || p.Seq != 0 || len(p.Payload) > 8<<10 {
			t.Fatalf("chunk %d: flags %d op %d seq %d size %d", n, p.Flags, p.MsgID, p.Seq, len(p.Payload))
		}
		body, err := a.Push(p.Payload, wire.DeliveryMaxAssembly, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if body == nil {
			continue
		}
		got, err := wire.DecodeDelivery(body)
		if err != nil || got.Kind != m.Kind || got.Meta.Key != m.Meta.Key || got.Meta.Version != m.Meta.Version || got.Meta.Generation != 1 || !bytes.Equal(got.Body, m.Body) {
			t.Fatalf("assembled kind=%d meta=%+v bodylen=%d err=%v", got.Kind, got.Meta, len(got.Body), err)
		}
		t.Logf("%d byte body: %d upstream + %d downstream RS chunks; ping between fragments; no guest delivery before completion", len(m.Body), len(parts), n)
		break
	}
}
