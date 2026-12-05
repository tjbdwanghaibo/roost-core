package relay

import (
	"bytes"
	"encoding/binary"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

func dlQueueChunkFixture(t *testing.T, m wire.DeliveryMessage, span int) (full []byte, parts, frames [][]byte, total int) {
	t.Helper()
	full, err := wire.EncodeDelivery(m)
	if err != nil {
		t.Fatal(err)
	}
	parts, err = wire.SplitDelivery(full, span, wire.DeliveryMaxAssembly)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range parts {
		f := dlTestRS(t, wire.FlagRelayControl, wire.RelayOpDeliveryChunkDown, 0, p)
		frames = append(frames, f)
		total += len(f)
	}
	return
}

func TestDL1ChunkSetReplacementAndAtomicAdmission(t *testing.T) {
	c, _ := newDeliveryQueueTestConn(t, 128, 1<<20)
	m := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Key: "ball#2", Group: "red", Version: 1}, Body: bytes.Repeat([]byte{1}, 12000)}
	_, _, first, n1 := dlQueueChunkFixture(t, m, 1024)
	if !c.enqueueDeliveryChunks(m, first) || c.deliveryQ.pending.Len() != 1 || c.queuedFrames != len(first) || c.queuedBytes != n1 {
		t.Fatal("split first item accounting")
	}
	m.Meta.Version++
	m.Body = bytes.Repeat([]byte{2}, 19000)
	_, _, second, n2 := dlQueueChunkFixture(t, m, 1024)
	if !c.enqueueDeliveryChunks(m, second) || c.deliveryQ.pending.Len() != 1 || c.queuedFrames != len(second) || c.queuedBytes != n2 {
		t.Fatalf("replaced frames %d/%d, bytes %d/%d", c.queuedFrames, len(second), c.queuedBytes, n2)
	}
	c.revokeDelivery("red")
	if c.deliveryQ.pending.Len() != 0 || c.queuedBytes != 0 || c.queuedFrames != 0 {
		t.Fatal("partial old group remained")
	}
	// 大小、帧数任一超额均不得留下已入队前缀；同一逻辑项不能只计为一个 RS 帧。
	for _, limit := range [][2]int{{len(second) - 1, 1 << 20}, {1024, n2 - 1}} {
		x, _ := newDeliveryQueueTestConn(t, limit[0], limit[1])
		if x.enqueueDeliveryChunks(m, second) || x.deliveryQ.pending.Len() != 0 || x.queuedBytes != 0 || x.closeReason() != wire.RelayReasonSlowConsumer {
			t.Fatalf("partial admission at limit %v", limit)
		}
	}
}

// 把 net.Conn.Write 当成 WS 消息边界观察。若 writer 把多个 RS 帧拼成一次写，或只写了其中一段，立即报错。
type chunkBoundaryConn struct {
	net.Conn
	lengths chan int
}

func (c *chunkBoundaryConn) Write(p []byte) (int, error) {
	n := len(p)
	if n < wire.HeaderSize || n != wire.HeaderSize+int(binary.BigEndian.Uint32(p[12:16])) {
		n = -1
	}
	c.lengths <- n
	return c.Conn.Write(p)
}

func TestDL1ChunkWriterKeepsRSFramesAndInFlightBudget(t *testing.T) {
	c, peer := newDeliveryQueueTestConn(t, 256, 2<<20)
	m := wire.DeliveryMessage{Kind: wire.DeliveryCheckpoint, Meta: wire.DeliveryMeta{Generation: 1, Epoch: 3}, Body: bytes.Repeat([]byte("b"), 96<<10)}
	full, _, frames, total := dlQueueChunkFixture(t, m, 8<<10)
	originalLengths := make([]int, len(frames))
	for i, f := range frames {
		originalLengths[i] = len(f)
	}
	bounds := &chunkBoundaryConn{Conn: c.netConn, lengths: make(chan int, len(frames)+2)}
	c.netConn = bounds
	if !c.enqueueDeliveryChunks(m, frames) {
		t.Fatal("enqueue chunks")
	}
	after := dlTestEnqueue(t, c, wire.DeliveryMessage{Kind: wire.DeliveryEvent, Body: []byte("after")}, 0)
	entered := dlTestStartWriter(t, c)
	dlTestWaitForWrite(t, entered)
	c.mu.Lock()
	items, n, b := c.deliveryQ.pending.Len(), c.queuedFrames, c.queuedBytes
	c.mu.Unlock()
	if items != 1 || n != len(frames)+1 || b != total+len(after) {
		t.Fatalf("in flight: items=%d frames=%d bytes=%d", items, n, b)
	}
	var a wire.DeliveryAssembler
	var written []int
	for i := range frames {
		p := dlTestReadPacket(t, peer)
		if p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpDeliveryChunkDown || p.Seq != 0 {
			t.Fatalf("non-chunk at %d: %+v", i, p)
		}
		part, err := a.Push(p.Payload, wire.DeliveryMaxAssembly, time.Now())
		if err != nil || (i < len(frames)-1 && part != nil) || (i == len(frames)-1 && !bytes.Equal(full, part)) {
			t.Fatalf("assembly step %d err=%v", i, err)
		}
		written = append(written, <-bounds.lengths)
	}
	if !slices.Equal(written, originalLengths) {
		t.Fatalf("writes %v want %v", written, originalLengths)
	}
	if got := dlTestMessage(t, dlTestReadPacket(t, peer)); got.Kind != wire.DeliveryEvent || string(got.Body) != "after" {
		t.Fatalf("event interleaved: %+v", got.Meta)
	}
	for i, f := range frames {
		if len(f) != originalLengths[i] {
			t.Fatal("writer mutated shared broadcast buffers")
		}
	}
	t.Logf("96 KiB checkpoint: %d ordered RS writes, %d encoded bytes resident until the logical item completes", len(frames), total)
}

// 一笔分片基线只在同一任期、同一份读权下收齐才提交。分片序列不合法、连接已被顶替、接管代次不符、基线写的是
// 未来任期：协议错误，断开。组装期间房间那边变了（换主 epoch、房主进宽限期 grace、本连接被退权 revoked）：
// 这笔基线作废、回执说明，连接保留。
func TestDL1ChunkReadBindingAndInterleavedControl(t *testing.T) {
	for _, transition := range []string{"epoch", "grace", "generation", "replaced", "revoked", "future", "wrong-seq", "wrong-direction", "legacy", "local-limit", "bad-digest"} {
		t.Run(transition, func(t *testing.T) {
			c, _ := newDeliveryQueueTestConn(t, 64, 1<<20)
			c.slot = 1
			c.account = "a"
			c.claims = token.Claims{Delivery: "session", Generation: 1, Incarnation: "room@1", MaxMembers: 4, Policy: "rules"}
			r := &room{server: c.server, epoch: 5, maxMembers: 4, host: c, members: map[uint32]*conn{1: c}, delivery: &roomDelivery{mode: "session", generation: 1, incarnation: "room@1", policy: "rules"}}
			m := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Epoch: 5, Generation: 1, Key: "b", Version: 2}, Body: bytes.Repeat([]byte("x"), 10000)}
			if transition == "future" {
				m.Meta.Epoch++
			}
			_, parts, _, _ := dlQueueChunkFixture(t, m, 8192)
			if len(parts) != 2 {
				t.Fatalf("%d parts", len(parts))
			}
			p := &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpDeliveryChunkUp, Payload: parts[0]}
			switch transition {
			case "wrong-seq":
				p.Seq = 2
			case "wrong-direction":
				p.MsgID = wire.RelayOpDeliveryChunkDown
			case "legacy":
				c.claims.Delivery = ""
			case "local-limit":
				c.server.config.SnapshotMaxBytes = 32
			}
			got := c.control(r, p)
			switch transition {
			case "wrong-seq", "wrong-direction", "legacy", "local-limit":
				if got != wire.RelayReasonProtocol {
					t.Fatalf("invalid first chunk: %v", got)
				}
				return
			}
			if got != wire.RelayReasonNone || !c.assembling || c.queuedFrames != 0 {
				t.Fatalf("partial baseline escaped %v", got)
			}
			if x := c.control(r, &wire.Packet{MsgID: wire.RelayOpPing, Payload: []byte("ping")}); x != wire.RelayReasonNone || c.queuedFrames != 1 || !c.assembling {
				t.Fatalf("interleaved control %v", x)
			}
			voided := ""
			switch transition {
			case "epoch":
				r.epoch++
				voided = "stale"
			case "grace":
				r.host, r.phase = nil, phaseGrace
				voided = "not_ready"
			case "generation":
				r.delivery.generation++
			case "replaced":
				r.members[c.slot] = nil
			case "revoked":
				c.revokeDelivery("red")
				voided = "stale"
			case "bad-digest":
				parts[1][len(parts[1])-1] ^= 1
			}
			p.Payload = parts[1]
			got = c.control(r, p)
			if voided == "" {
				if got != wire.RelayReasonProtocol {
					t.Fatalf("stale/invalid assembly submitted: %v", got)
				}
				return
			}
			if got != wire.RelayReasonNone || c.assembling {
				t.Fatalf("a room-side change closed the uploading connection: %v", got)
			}
			var out []wire.DeliveryMessage
			for e := c.deliveryQ.pending.Front(); e != nil; e = e.Next() {
				f, err := wire.ReadRelay(bytes.NewReader(e.Value.(*deliveryFrame).data), 1<<20)
				if err != nil {
					t.Fatal(err)
				}
				if f.MsgID == wire.RelayOpPong {
					continue
				}
				m, err := wire.DecodeDelivery(f.Payload)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, m)
			}
			if len(out) != 1 || out[0].Kind != wire.DeliveryReceipt || out[0].Meta.Code != voided {
				t.Fatalf("voided baseline: want only receipt %q, got %+v", voided, out)
			}
		})
	}
}
