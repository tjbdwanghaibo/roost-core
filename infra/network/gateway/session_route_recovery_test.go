package gateway

import (
	"errors"
	"io"
	"net"
	"syscall"
	"testing"
	"time"

	sr "github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
)

// 用第二个清单组作为连续组，第一个（原 FPS）组默认不启用，防止实现按固有 FPS 名称开关。
const continuousTestGroup = "arena.alt/v1"

func stateTestFrame(g RouteGrant, seq uint64) RouteFrame {
	return RouteFrame{Grant: g, MessageID: g.FrameMessageID, Seq: seq, Baseline: seq == 1, Body: []byte("state")}
}

func enableStateTest(t *testing.T, f *routeFixture, silence time.Duration) {
	t.Helper()
	if err := f.gate.EnableStateStreamRecovery(continuousTestGroup, silence); err != nil {
		t.Fatal(err)
	}
}

// 单看 Gate 中的标志不足以证明恢复：TCP 必须已断开，读超时或只收到 RouteClosed 都算失败。
func wantStateEOF(t *testing.T, conn net.Conn) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var b [1]byte
	n, err := conn.Read(b[:])
	if n != 0 || !(errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET)) {
		t.Fatalf("expected physical disconnect without another frame: n=%d err=%v", n, err)
	}
}

func TestStateStreamGapClosesTCPAndRejoinStartsFromBaseline(t *testing.T) {
	f := newRouteFixture(t)
	enableStateTest(t, f, time.Minute)
	g := f.grant("state", 1, true, 0)
	f.install(g, "", 1)
	f.active(g, 1)
	if err := f.deliver(g, 3, false, "lost frame 2"); !errors.Is(err, ErrInvalidRequest) {
		t.Fatal("gap admitted", err)
	}
	wantStateEOF(t, f.conn)
	f.login()
	replacement := f.grant("rejoined", 1, true, 0)
	if f.binding == g.Binding {
		t.Fatal("binding reused")
	}
	f.install(replacement, "", 1)
	f.active(replacement, 1)
	late := stateTestFrame(g, 3)
	if f.gate.DisconnectStateRoute(g.Owner, late) || f.deliver(g, 3, false, "obsolete") == nil {
		t.Fatal("late old binding accepted")
	}
	if err := f.deliver(replacement, 2, false, "new delta"); err != nil {
		t.Fatal(err)
	}
	_, body, err := sr.Decode(f.read(replacement.FrameMessageID))
	if err != nil || string(body) != "new delta" {
		t.Fatal(string(body), err)
	}
	f.lobby()
}

func TestStateStreamUndeliveredRequiresCurrentReadyOwnerGrantAndSequence(t *testing.T) {
	f := newRouteFixture(t)
	enableStateTest(t, f, time.Minute)
	g := f.grant("state", 1, true, 0)
	f.install(g, "", 1)
	if f.gate.DisconnectStateRoute(g.Owner, stateTestFrame(g, 1)) {
		t.Fatal("no cadence before Ready")
	}
	f.active(g, 1)
	x := stateTestFrame(g, 2)
	for _, change := range []func(*RouteFrame){
		func(f *RouteFrame) { f.Grant.Binding.BindID += "x" },
		func(f *RouteFrame) { f.Grant.Owner.Process.Incarnation += "x" },
		func(f *RouteFrame) { f.Grant.Seat++ }, func(f *RouteFrame) { f.Grant.WorldEpoch++ },
		func(f *RouteFrame) { f.Grant.RunID += "x" }, func(f *RouteFrame) { f.Grant.GrantID += "x" },
		func(f *RouteFrame) { f.Grant.AdmissionID += "x" }, func(f *RouteFrame) { f.Grant.InstallVersion++ },
		func(f *RouteFrame) { f.Grant.Profile += "x" }, func(f *RouteFrame) { f.MessageID++ },
		func(f *RouteFrame) { f.Seq = 0 }, func(f *RouteFrame) { f.Seq = 1 },
	} {
		bad := x
		change(&bad)
		if f.gate.DisconnectStateRoute(bad.Grant.Owner, bad) {
			t.Fatalf("fenced by stale/invalid frame: %+v", bad)
		}
	}
	if f.gate.DisconnectStateRoute(f.owners[1], x) {
		t.Fatal("forged owner disconnected a socket")
	}
	next := f.grant("replacement", 2, true, 1)
	f.install(next, g.GrantID, 2)
	f.closed(g, 1)
	// 新授权上整批第一帧过期；同一 socket 上已经被替换的旧流不能代替它触发恢复。
	f.send(next.FrameMessageID-2, 2, nil)
	f.event(next, next.FrameMessageID-2)
	if f.gate.DisconnectStateRoute(g.Owner, x) || !f.gate.DisconnectStateRoute(next.Owner, stateTestFrame(next, 1)) || f.gate.DisconnectStateRoute(next.Owner, stateTestFrame(next, 1)) {
		t.Fatal("wrong old, current or duplicate disconnect verdict")
	}
	wantStateEOF(t, f.conn)
}

func TestStateStreamSilenceClosesTCPWithoutFollowingPacket(t *testing.T) {
	for _, baseline := range []bool{false, true} {
		name := "all-frames-lost"
		if baseline {
			name = "last-frame-lost"
		}
		t.Run(name, func(t *testing.T) {
			f := newRouteFixture(t)
			const silence = 100 * time.Millisecond
			g := f.grant(name, 1, true, 0)
			f.install(g, "", 1)
			var since time.Time
			if baseline {
				f.active(g, 1)
				since = time.Now()
				// 运行中开启，不能把已经 Ready 的流漏掉。
				enableStateTest(t, f, silence)
				deadline := func() time.Time {
					f.gate.mu.Lock()
					defer f.gate.mu.Unlock()
					return f.gate.connections[f.binding.ConnectionNonce].routes.tags[1].stateBy
				}
				by := deadline()
				enableStateTest(t, f, silence)
				if f.deliver(g, 1, true, "duplicate baseline") == nil || !deadline().Equal(by) {
					t.Fatal("duplicate/registration advanced tail deadline")
				}
			} else {
				enableStateTest(t, f, silence)
				since = time.Now()
				f.send(g.FrameMessageID-2, 1, nil)
				f.event(g, g.FrameMessageID-2)
			}
			wantStateEOF(t, f.conn)
			if time.Since(since) < silence {
				t.Fatal("closed before the configured silence elapsed")
			}
		})
	}
}

func TestStateStreamSilenceDoesNotApplyBeforeReadyAfterRevokeOrToOtherGroup(t *testing.T) {
	f := newRouteFixture(t)
	const silence = 100 * time.Millisecond
	for _, v := range []struct {
		group string
		d     time.Duration
	}{{"unregistered", silence}, {continuousTestGroup, 0}, {continuousTestGroup, -1}} {
		if err := f.gate.EnableStateStreamRecovery(v.group, v.d); err == nil {
			t.Fatalf("invalid registration accepted: %+v", v)
		}
	}
	enableStateTest(t, f, silence)
	if err := f.gate.EnableStateStreamRecovery(continuousTestGroup, 2*silence); err == nil {
		t.Fatal("conflicting silence accepted")
	}
	ordinary := f.grant("no-cadence", 1, false, 1)
	f.install(ordinary, "", 1)
	f.active(ordinary, 1)
	g := f.grant("clean-exit", 1, true, 0)
	f.install(g, "", 2)
	time.Sleep(2 * silence)
	f.active(g, 2) // no baseline expected until Ready
	if err := f.gate.RevokeRoute(t.Context(), f.binding.Game, f.binding, g.Group, g.GrantID, 2); err != nil {
		t.Fatal(err)
	}
	f.closed(g, 2)
	if f.gate.DisconnectStateRoute(g.Owner, stateTestFrame(g, 2)) || f.gate.DisconnectStateRoute(ordinary.Owner, stateTestFrame(ordinary, 2)) {
		t.Fatal("disconnected for revoked/ordinary stream")
	}
	time.Sleep(time.Second + silence) // cross a real sweep
	if err := f.deliver(ordinary, 2, false, "still healthy"); err != nil {
		t.Fatal(err)
	}
	f.read(ordinary.FrameMessageID)
	f.lobby()
}

func TestStateStreamProgressRefreshesSilenceButNotGrantExpiry(t *testing.T) {
	f := newRouteFixture(t)
	enableStateTest(t, f, time.Minute)
	g := f.grant("expires", 1, true, 0)
	g.ExpiresUnixMilli = time.Now().Add(time.Second).UnixMilli()
	f.install(g, "", 1)
	f.active(g, 1)
	f.gate.mu.Lock()
	r := f.gate.connections[f.binding.ConnectionNonce].routes.tags[1]
	by := r.stateBy
	f.gate.mu.Unlock()
	if err := f.deliver(g, 2, false, "progress"); err != nil {
		t.Fatal(err)
	}
	f.read(g.FrameMessageID)
	f.gate.mu.Lock()
	advanced := r.stateBy.After(by)
	f.gate.mu.Unlock()
	if !advanced {
		t.Fatal("admitted delta did not refresh silence")
	}
	wantStateEOF(t, f.conn) // silence 很长，也不能绕过绝对授权期限。
}

func TestStateStreamWriterFailuresCloseTCP(t *testing.T) {
	for _, name := range []string{"bounded-admission", "expired-before-write"} {
		t.Run(name, func(t *testing.T) {
			f := newRouteFixture(t)
			enableStateTest(t, f, time.Minute)
			g := f.grant(name, 1, true, 0)
			f.install(g, "", 1)
			f.active(g, 1)
			f.gate.mu.Lock()
			s := f.gate.connections[f.binding.ConnectionNonce].session.(*tcpSession)
			f.gate.mu.Unlock()
			// 暂停真实 writer 的物理写权，不影响准入；不能让持写权的校验回调自锁。
			func() {
				s.writeMu.Lock()
				defer s.writeMu.Unlock()
				if name == "expired-before-write" {
					if err := f.deliver(g, 2, false, "expired"); err != nil {
						t.Fatal(err)
					}
					time.Sleep(f.gate.config.Outbound.MaxAge + 10*time.Millisecond)
					return
				}
				var err error
				for seq := uint64(2); seq <= uint64(f.gate.config.Outbound.QueueEntries)+2; seq++ {
					if err = f.deliver(g, seq, false, "queued"); err != nil {
						break
					}
				}
				if !errors.Is(err, ErrAdmissionFull) {
					t.Fatal("expected bounded admission failure", err)
				}
			}()
			wantStateEOF(t, f.conn)
		})
	}
}
