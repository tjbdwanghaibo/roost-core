package dualconn

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func TestKCPNewUDPWaitsForPeerBeforeSendingFirstPush(t *testing.T) {
	server, wire, _ := captureUDPConn(t)
	server.roam = newKCPRoam([]byte("original session key"), true)
	move := roamRequest{ctx: t.Context(), roamLink: roamLink{generation: 1, peer: server.udpPeer}}
	now := time.Now()
	reply := []byte("reply")
	if _, err := server.Write(reply); err != nil {
		t.Fatal(err)
	}
	if err := server.pump(now); err != nil {
		t.Fatal(err)
	}
	wire.packets = nil // 旧路径带走了 PUSH，Gate 尚未收到累计确认。
	if err := server.activateRoam(move, now); err != nil {
		t.Fatal(err)
	}
	if err := server.pump(now); err != nil {
		t.Fatal(err)
	}
	for _, p := range wire.packets {
		if p[5] != udpControl {
			t.Fatal("Gate sent KCP data before the client accepted Ready")
		}
	}
	wire.packets = nil
	var generation [8]byte
	binary.BigEndian.PutUint64(generation[:], 1)
	client := newProtector(digest(32, server.roam.key, []byte("traffic"), generation[:]), false)
	client.id, client.compact = server.roam.id, true
	record := client.sealRecord(linkUDP, udpControl, client.encodeMessage(message{kind: msgAck, epoch: 1}))
	if err := server.handle(incoming{link: linkUDP, peer: server.udpPeer, packet: record}, now); err != nil {
		t.Fatal(err)
	}
	if err := server.pump(now); err != nil {
		t.Fatal(err)
	}
	if _, n := capturePayloads(t, wire, client); n != 1 {
		t.Fatalf("first authenticated ACK should release the queued PUSH, got %d", n)
	}
	if n := server.Stats().Migration.ReplayedBytes; n != uint64(len(reply)) {
		t.Fatalf("replayed payload bytes = %d, want %d", n, len(reply))
	}
}

// 上行已被业务读走、回执却丢失；另一方向的大块和实时数据仍滞留在旧 KCP。
// 接管保留两条 lane 的已读前沿，并将未确认数据从新的物理承载重新发送。
func TestKCPMovePreservesUnreadAndUnacknowledgedLanes(t *testing.T) {
	l, key := testListenerConfig(t, Config{FailoverTimeout: 500 * time.Millisecond, SessionTimeout: 4 * time.Second})
	proxy := newBlackholeProxy(t, l.Addr().String())
	client, err := Dial(t.Context(), DialOptions{Address: proxy.tcp.Addr().String(), ServerPublicKey: key, Mode: Hybrid})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.closeWith(net.ErrClosed) })
	conn, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	server := conn.(*Conn)
	_ = client.SetDeadline(time.Now().Add(5 * time.Second))
	_ = server.SetDeadline(time.Now().Add(5 * time.Second))
	exchange := func(from, to *Conn, s string) {
		t.Helper()
		if _, err := from.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(s))
		if _, err := io.ReadFull(to, got); err != nil || string(got) != s {
			t.Fatalf("read %q, want %q: %v", got, s, err)
		}
	}
	flush := func(frontier func(context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		if err := frontier(ctx); err != nil {
			t.Fatalf("wait for delivery ACK: %v", err)
		}
	}
	waitFor := func(name string, condition func() bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for !condition() {
			select {
			case <-tick.C:
			case <-ctx.Done():
				t.Fatalf("%s: client=%+v server=%+v", name, client.Stats(), server.Stats())
			}
		}
	}
	exchange(client, server, "warm")
	flush(client.FlushRealtimeWrites)
	_ = client.tcp.Close()
	waitFor("standby retired", func() bool { return client.Stats().BulkTCPDisabled && server.Stats().BulkTCPDisabled })

	// 下行每条 lane 先交付一个已确认、但客户端尚未读取的块。
	// 两次写入之间等真实累计确认，保证读取前缀的顺序，不假定确认耗时。
	const rtSeed, bulkSeed = "unread-rt", "unread-bulk"
	if _, err := server.Write([]byte(rtSeed)); err != nil {
		t.Fatal(err)
	}
	flush(server.FlushRealtimeWrites)
	if _, err := server.WriteBulkMessage([]byte(bulkSeed)); err != nil {
		t.Fatal(err)
	}
	flush(server.FlushBulkWrites)
	const unreadBudget = len(rtSeed) + len(bulkSeed) + 2*messageHeader
	// 应用读完 warm 不表示原生 KCP 窗口已释放。过早丢弃下行会让 warm
	// 占住初始 cwnd；applied-once 只能在自动恢复后的 TCP 上交付并确认。
	waitFor("native send windows drained", func() bool {
		return client.Stats().KCPPendingSegments == 0 && server.Stats().KCPPendingSegments == 0
	})
	if a, b := client.Stats(), server.Stats(); a.Active != UDP || b.Active != UDP || a.PathGeneration != 0 || b.PathGeneration != 0 ||
		a.UnacknowledgedBytes != 0 || b.UnacknowledgedBytes != 0 || a.BufferedReceiveBytes != unreadBudget || b.PeerUnreadBytes != unreadBudget {
		t.Fatalf("old UDP frontiers not established: client=%+v server=%+v", a, b)
	}
	proxy.dropDown.Store(true)
	const lost = "applied-once"
	exchange(client, server, lost)
	body := bytes.Repeat([]byte("B"), chunkSize*3+1)
	if _, err := server.WriteBulkMessage(body); err != nil {
		t.Fatal(err)
	}
	// 确认两次写入分别提交到了各自的旧 KCP，而不只是进入 Conn.Write 队列。
	waitFor("bulk submitted to old KCP", func() bool { return server.Stats().KCPPendingSegments > 0 })
	bulkPending := server.Stats().KCPPendingSegments
	if _, err := server.Write([]byte("!")); err != nil {
		t.Fatal(err)
	}
	waitFor("realtime submitted to old KCP", func() bool { return server.Stats().KCPPendingSegments > bulkPending })
	downChunks := (len(body)+chunkSize-1)/chunkSize + 1 // bulk 的分块及 realtime 的 '!'
	if a, b := client.Stats(), server.Stats(); a.Active != UDP || b.Active != UDP || a.PathGeneration != 0 || b.PathGeneration != 0 ||
		a.UnacknowledgedBytes != len(lost)+messageHeader || a.BufferedReceiveBytes != unreadBudget || b.UnacknowledgedBytes != len(body)+1+downChunks*messageHeader {
		t.Fatalf("fixture failed to hold the lost ACK and both pending lanes: client=%+v server=%+v", a, b)
	}
	if err := client.NotifyNetworkChanged(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if a, b := client.Stats(), server.Stats(); a.Active != TCP || b.Active != TCP || a.PathGeneration == 0 || a.PathGeneration != b.PathGeneration {
		t.Fatalf("TCP takeover: %+v %+v", a, b)
	}
	prefix := make([]byte, len(rtSeed)+len(bulkSeed))
	if _, err := io.ReadFull(client, prefix); err != nil || string(prefix) != rtSeed+bulkSeed {
		t.Fatalf("ACKed unread lane prefixes lost or duplicated: %q, %v", prefix, err)
	}
	got := make([]byte, len(body)+1)
	if _, err := io.ReadFull(client, got); err != nil {
		t.Fatal(err)
	}
	if got[0] == '!' {
		got = got[1:]
	} else if got[len(got)-1] == '!' {
		got = got[:len(body)]
	} else {
		t.Fatal("message boundaries lost")
	}
	if !bytes.Equal(got, body) {
		t.Fatal("bulk data lost or duplicated")
	}
	exchange(client, server, "next-input") // 不得再次读到 applied-once。
	flush(client.FlushRealtimeWrites)
	flush(server.FlushRealtimeWrites)
	flush(server.FlushBulkWrites)
	checkReplay := func() {
		t.Helper()
		if a, b := client.Stats(), server.Stats(); a.Migration.ReplayedBytes != uint64(len(lost)) || b.Migration.ReplayedBytes != uint64(len(body)+1) {
			t.Fatalf("replay must exclude all ACKed prefixes: client=%d server=%d", a.Migration.ReplayedBytes, b.Migration.ReplayedBytes)
		}
	}
	checkReplay()
	proxy.dropDown.Store(false)
	last := client.Stats().PathGeneration
	if err := client.NotifyNetworkChanged(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if a, b := client.Stats(), server.Stats(); a.Active != UDP || b.Active != UDP || a.PathGeneration <= last || a.PathGeneration != b.PathGeneration || a.BulkTCPDisabled || b.BulkTCPDisabled {
		t.Fatalf("restored Hybrid: %+v %+v", a, b)
	}
	exchange(server, client, "restored")
	checkReplay() // 第二次换路前两条 lane 均已确认，不再重放。
	if len(l.accepts) != 0 {
		t.Fatal("second business session")
	}
}

func TestKCPAutomaticResumeWhenBothOldSocketsDisappear(t *testing.T) {
	client, server, proxy := faultPair(t, Hybrid)
	proxy.drop.Store(true)
	_ = client.tcp.Close()
	msg := []byte("pending input")
	if _, err := client.Write(msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(server, got); err != nil || !bytes.Equal(msg, got) {
		t.Fatalf("automatic receive: %q, %v", got, err)
	}
	if a, b := client.Stats(), server.Stats(); a.Active != TCP || b.Active != TCP || a.PathGeneration == 0 || a.PathGeneration != b.PathGeneration {
		t.Fatalf("automatic resume: %+v %+v", a, b)
	}
}

func TestCanceledKCPNetworkNotificationLeavesSessionAlive(t *testing.T) {
	client, server, _ := faultPair(t, Hybrid)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := client.NotifyNetworkChanged(ctx, nil); err == nil {
		t.Fatal("canceled move succeeded")
	}
	if client.Stats().PathGeneration != 0 || server.Stats().PathGeneration != 0 {
		t.Fatal("cancellation moved session")
	}
	s := client.Stats().Migration
	if s.Attempts != 1 || s.Failures != 1 || s.LastTrigger != "network_change" || s.LastResult != "canceled" {
		t.Fatalf("canceled migration stats: %+v", s)
	}
	if _, err := client.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	var msg [1]byte
	if _, err := io.ReadFull(server, msg[:]); err != nil || msg[0] != 'a' {
		t.Fatalf("healthy path: %v", err)
	}
}
