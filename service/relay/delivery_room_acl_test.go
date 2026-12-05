package relay_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
)

func TestDeliveryRoomGroupChangeRevokesQueuedPrivateEvent(t *testing.T) {
	h := dlrHarness(t, nil, true)
	host, _ := dlrConnect(h, "acl", "host", "session", 1)
	slow, _ := dlrConnect(h, "acl", "slow", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, slow.slot, wire.RelayReasonNone, "slow")
	dlrSend(host, wire.DeliveryGroup, 1, 0, wire.DeliveryMeta{Group: "blue", Slots: []uint32{slow.slot}}, "")
	dlrBarrier(host)
	// The reader handles both pings, but the net.Pipe writer cannot drain its first Pong
	// until this client reads again. Thus the private Event below is definitely still pending.
	slow.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("block"))
	slow.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("order"))
	dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Request: "hidden", Stream: "chat", Group: "blue", Msg: dlrMsg}, "private-before-revoke")
	dlrReceipt(host, "committed")
	dlrSend(host, wire.DeliveryGroup, 1, 0, wire.DeliveryMeta{Group: "blue"}, "")
	dlrBarrier(host)
	// Re-adding the slow seat must not resurrect the queued event OR its former replay rights.
	dlrSend(host, wire.DeliveryGroup, 1, 0, wire.DeliveryMeta{Group: "blue", Slots: []uint32{slow.slot}}, "")
	dlrBarrier(host)
	dlrSend(slow, wire.DeliveryResume, 1, 0, wire.DeliveryMeta{Stream: "chat"}, "")
	slow.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("done"))
	for range 30 {
		p := slow.read()
		if bytes.Contains(p.Payload, []byte("private-before-revoke")) {
			t.Fatal("private body crossed group removal/rejoin")
		}
		if p.MsgID == wire.RelayOpPong && string(p.Payload) == "done" {
			return
		}
	}
	t.Fatal("never reached post-replay barrier")
}

func TestDeliveryRoomLargeBaselineOnRealConnections(t *testing.T) {
	h := dlrHarness(t, nil)
	host, _ := dlrConnect(h, "chunks", "host", "session", 1)
	peer, _ := dlrConnect(h, "chunks", "peer", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, peer.slot, wire.RelayReasonNone, "peer")
	body := bytes.Repeat([]byte{0xe0, 0x00, 0xff}, (h.server.Config().MaxPayloadBytes/3)+345)
	data, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Msg: dlrMsg, Key: "ball", Version: 1, Generation: 1}, Body: body})
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := wire.SplitDelivery(data, h.server.Config().MaxPayloadBytes, wire.DeliveryMaxAssembly)
	if err != nil || len(chunks) < 2 {
		t.Fatalf("split: %d, %v", len(chunks), err)
	}
	for _, p := range chunks {
		host.send(wire.FlagRelayControl, wire.RelayOpDeliveryChunkUp, 0, p)
	}
	var a wire.DeliveryAssembler
	for range 10 {
		p := peer.read()
		if p.MsgID != wire.RelayOpDeliveryChunkDown || p.Seq != 0 {
			t.Fatalf("not chunked: op %d, seq %d", p.MsgID, p.Seq)
		}
		full, err := a.Push(p.Payload, wire.DeliveryMaxAssembly, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if full == nil {
			continue
		}
		got, err := wire.DecodeDelivery(full)
		if err != nil || got.Kind != wire.DeliveryLatest || got.Meta.Generation != 1 || !bytes.Equal(got.Body, body) {
			t.Fatalf("reassembled data differ: %v", err)
		}
		return
	}
	t.Fatal("incomplete baseline")
}

// 成员分片上传完整状态期间，房间里不由它引起的变化不能把它当协议错误断开：房主改一个不含它的组，这笔基线
// 照常送达房主；房主掉线进入宽限期，这笔基线作废，成员得到 not_ready，连接保留、之后照常收发。
func TestDeliveryRoomChunkedUplinkSurvivesRoomChanges(t *testing.T) {
	h := dlrHarness(t, nil)
	host, _ := dlrConnect(h, "upload", "host", "session", 1)
	member, _ := dlrConnect(h, "upload", "member", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
	other, _ := dlrConnect(h, "upload", "other", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, other.slot, wire.RelayReasonNone, "other")
	body := bytes.Repeat([]byte{0xe0, 0x00, 0xff}, (h.server.Config().MaxPayloadBytes/3)+345)
	upload := func(version uint64) [][]byte {
		data, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Msg: dlrMsg, Key: "aim", Version: version, Generation: 1}, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		chunks, err := wire.SplitDelivery(data, h.server.Config().MaxPayloadBytes, wire.DeliveryMaxAssembly)
		if err != nil || len(chunks) < 2 {
			t.Fatalf("split: %d, %v", len(chunks), err)
		}
		return chunks
	}
	finish := func(chunks [][]byte, tag string) *wire.Packet {
		t.Helper()
		for _, p := range chunks[1:] {
			member.send(wire.FlagRelayControl, wire.RelayOpDeliveryChunkUp, 0, p)
		}
		member.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte(tag))
		p := member.read()
		if p.MsgID == wire.RelayOpClosed {
			t.Fatalf("%s: the uploading member was disconnected: reason=%v", tag, wire.RelayReason(p.Payload[0]))
		}
		return p
	}

	first := upload(1)
	member.send(wire.FlagRelayControl, wire.RelayOpDeliveryChunkUp, 0, first[0])
	member.ping("first-part")
	dlrSend(host, wire.DeliveryGroup, 1, 0, wire.DeliveryMeta{Group: "red", Slots: []uint32{other.slot}}, "")
	dlrBarrier(host)
	if p := finish(first, "group-changed"); p.MsgID != wire.RelayOpPong {
		t.Fatalf("after an unrelated group change: op=%d payload=%x", p.MsgID, p.Payload)
	}
	var a wire.DeliveryAssembler
	for got := false; !got; {
		p := host.read()
		if p.MsgID != wire.RelayOpDeliveryChunkDown {
			t.Fatalf("host expected the uploaded state, got op=%d payload=%x", p.MsgID, p.Payload)
		}
		full, err := a.Push(p.Payload, wire.DeliveryMaxAssembly, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if full != nil {
			m, err := wire.DecodeDelivery(full)
			if err != nil || m.Kind != wire.DeliveryLatest || m.Meta.From != member.slot || m.Meta.Version != 1 || !bytes.Equal(m.Body, body) {
				t.Fatalf("uploaded state arrived as %+v %v", m.Meta, err)
			}
			got = true
		}
	}

	second := upload(2)
	member.send(wire.FlagRelayControl, wire.RelayOpDeliveryChunkUp, 0, second[0])
	member.ping("second-part")
	_ = host.conn.Close()
	h.reports.wait(t, func(e relay.Report) bool { return e.Type == relay.EventMemberLeft && e.Account == "host" })
	p := finish(second, "host-in-grace")
	if p.MsgID != wire.RelayOpDeliveryDown {
		t.Fatalf("during host grace: op=%d payload=%x", p.MsgID, p.Payload)
	}
	if m, err := wire.DecodeDelivery(p.Payload); err != nil || m.Kind != wire.DeliveryReceipt || m.Meta.Code != "not_ready" {
		t.Fatalf("voided baseline answered %+v %v", m.Meta, err)
	}
	member.expect(wire.RelayControl, wire.RelayOpPong, 0, "host-in-grace")
}
