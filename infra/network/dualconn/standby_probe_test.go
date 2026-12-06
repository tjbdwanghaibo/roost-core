package dualconn

import (
	"bytes"
	"encoding/binary"
	"net"
	"testing"
	"testing/synctest"
	"time"

	upstream "github.com/xtaci/kcp-go/v5"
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

func TestSilentUDPRequiresFreshStandbyEvidence(t *testing.T) {
	c := idleConn(t, Hybrid)
	c.config.FailoverTimeout = 750 * time.Millisecond
	c.roam = newKCPRoam([]byte("test session"), false)
	start := c.lastUDP
	guard := c.kcpRecoveryDelay()
	check := func(at time.Time, wantSwitch bool) {
		t.Helper()
		got, stranded := c.checkKCPStandby(at)
		if got != wantSwitch || stranded {
			t.Fatalf("age=%v switch=%t stranded=%t", at.Sub(c.lastUDP), got, stranded)
		}
	}
	check(start.Add(guard), false)
	if !c.recovery.standby.pending.IsZero() {
		t.Fatal("idle connection initiated an early standby probe")
	}
	if _, err := c.Write([]byte("input")); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	check(start.Add(guard/2), false)
	if c.recovery.standby.pending.IsZero() {
		t.Fatal("missing TCP probe for unacknowledged input")
	}
	if err := c.receive(message{kind: msgPong, epoch: 1, lane: laneRealtime}, linkTCP, start.Add(guard)); err != nil {
		t.Fatal(err)
	}
	check(start.Add(guard), false) // 普通探活回包不能当作本轮快速探测的证据。
	c.lastUDP = start.Add(guard)   // 原 UDP 恢复，刚才的探测作废。
	pong := message{kind: msgPong, epoch: 1, lane: laneBulk}
	if err := c.receive(pong, linkTCP, c.lastUDP); err != nil {
		t.Fatal(err)
	}
	check(c.lastUDP.Add(guard), false) // 迟到 Pong 不能用来证明后来这一轮静默。
	if err := c.receive(pong, linkTCP, c.lastUDP.Add(guard)); err != nil {
		t.Fatal(err)
	}
	check(c.lastUDP.Add(guard), true)
}

func TestKCPAutomaticRecoveryUsesMeasuredGuardOnlyForOutstandingData(t *testing.T) {
	c := idleConn(t, Hybrid)
	c.config.FailoverTimeout = 750 * time.Millisecond
	c.roam = newKCPRoam([]byte("test session"), false)
	start := c.lastUDP
	c.tcpAlive = false
	guard := c.kcpRecoveryDelay()
	if guard != 250*time.Millisecond {
		t.Fatalf("initial guard = %s", guard)
	}
	if _, lost := c.checkKCPStandby(start.Add(guard)); lost {
		t.Fatal("an idle UDP connection dialed a new path early")
	}
	if _, err := c.Write([]byte("pending")); err != nil {
		t.Fatal(err)
	}
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	if _, lost := c.checkKCPStandby(start.Add(guard)); !lost {
		t.Fatal("did not start recovery when standby was closed and UDP was silent")
	}
}

func TestKCPRecoveryGuardTracksRoundTripAndHonorsConfiguredLimit(t *testing.T) {
	for _, tc := range []struct {
		rtt, want time.Duration
	}{
		{10 * time.Millisecond, 200 * time.Millisecond},
		{80 * time.Millisecond, 420 * time.Millisecond},
		{200 * time.Millisecond, 750 * time.Millisecond},
	} {
		t.Run(tc.rtt.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, wire, peer := captureUDPConn(t)
				c.config.FailoverTimeout = 750 * time.Millisecond
				if _, err := c.Write([]byte("input")); err != nil {
					t.Fatal(err)
				}
				if err := c.pump(time.Now()); err != nil {
					t.Fatal(err)
				}
				segments, pushes := capturePayloads(t, wire, peer)
				if len(segments) != 1 || pushes != 1 {
					t.Fatalf("expected one KCP PUSH, got %d", pushes)
				}
				remote := upstream.NewKCP(binary.LittleEndian.Uint32(c.protect.id[:4]), func(ack []byte, n int) {
					packet := peer.seal(linkUDP, ack[:n])
					if err := c.handle(incoming{link: linkUDP, peer: c.udpPeer, packet: packet}, time.Now()); err != nil {
						t.Fatal(err)
					}
				})
				time.Sleep(tc.rtt)
				if remote.Input(segments[0], upstream.IKCP_PACKET_REGULAR, true) != 0 {
					t.Fatal("peer rejected the KCP PUSH")
				}
				if got := c.kcpRecoveryDelay(); got != tc.want {
					t.Fatalf("RTT %s: guard = %s, want %s", tc.rtt, got, tc.want)
				}
			})
		})
	}
}

func TestKCPApplicationStallCannotSwitchToSilentStandby(t *testing.T) {
	c := idleConn(t, Hybrid)
	c.config.FailoverTimeout = 750 * time.Millisecond
	c.roam = newKCPRoam([]byte("test session"), false)
	c.recovery = newLinkRecovery()
	if _, err := c.Write([]byte("input")); err != nil {
		t.Fatal(err)
	}
	start := c.lastAck
	if err := c.pump(start); err != nil {
		t.Fatal(err)
	}
	// 最后一次合法 UDP 进展略晚于上笔应用确认。现在只有应用计时器到期，两条路径都静默。
	c.lastTCP = start
	c.lastUDP = start.Add(20 * time.Millisecond)
	now := start.Add(c.config.FailoverTimeout)
	if err := c.pump(now); err != nil {
		t.Fatal(err)
	}
	if c.Stats().Active != UDP {
		t.Fatal("application deadline switched to an unproven TCP before UDP silence deadline")
	}
	// 此后新收到的 TCP 进展提供接管证据，不应让应用确认一直等下去。
	c.lastTCP = now.Add(10 * time.Millisecond)
	if err := c.pump(c.lastTCP); err != nil {
		t.Fatal(err)
	}
	if c.Stats().Active != TCP {
		t.Fatal("did not take over after receiving fresh standby traffic")
	}
}
