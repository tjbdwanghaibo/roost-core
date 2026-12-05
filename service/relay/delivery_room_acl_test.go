package relay_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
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
