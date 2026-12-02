package dualconn

import (
	"bytes"
	"net"
	"testing"
	"testing/synctest"
	"time"
)

// 备用 TCP 的一次未完成探活不能在故障期间不断追加旧控制记录，
// 否则接管重放必须先等这些不再有用的记录按 TCP 顺序补齐。
func TestStandbyTCPProbeWaitsForPong(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local, peer := net.Pipe()
		master := bytes.Repeat([]byte{8}, 32)
		c, err := newConn(Config{MaxBufferedBytes: 4 << 20, FailoverTimeout: 2 * time.Second, SessionTimeout: 10 * time.Second}, Hybrid, master, false, local, discardPackets{}, &net.UDPAddr{Port: 1}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close(); _ = peer.Close(); <-c.stopped }()
		messages := make(chan message, 32)
		remote := newProtector(master, true)
		go func() {
			for {
				packet, err := readRecord(peer)
				if err != nil {
					return
				}
				payload, ok := remote.open(linkTCP, packet)
				if !ok {
					t.Error("invalid standby record")
					return
				}
				m, err := decodeMessage(payload)
				if err != nil {
					t.Error(err)
					return
				}
				messages <- m
			}
		}()
		c.start()
		time.Sleep(550 * time.Millisecond)
		if got := len(messages); got != 1 {
			t.Fatalf("unanswered standby probe accumulated %d records, want 1", got)
		}
		if m := <-messages; m.kind != msgPing || m.epoch != 1 {
			t.Fatalf("unexpected probe: %+v", m)
		}
		if err := writeRecord(peer, remote.seal(linkTCP, encodeMessage(message{kind: msgPong, epoch: 1}))); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		if got := len(messages); got != 1 {
			t.Fatalf("successful probe did not allow exactly one successor: %d", got)
		}
	})
}
