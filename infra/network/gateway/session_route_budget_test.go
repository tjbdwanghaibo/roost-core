package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	sr "github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
)

// 一个慢组占满自己的在途额度时，另一组仍能排入 delta；释放写权后不写任何超载组的旧帧。
func TestSessionRouteSlowStreamAndOwnerFailureLeaveOtherGroupAndLobbyAlive(t *testing.T) {
	f := newRouteFixture(t, func(o *RouteOptions) {
		normal := o.Forward
		o.Forward = func(ctx context.Context, g RouteGrant, id uint32, b []byte) error {
			if g.GrantID == "down" {
				return ErrTransportUnavailable
			}
			return normal(ctx, g, id, b)
		}
	})
	a := f.grant("slow", 1, false, 0)
	side := f.grant("healthy", 1, true, 1)
	f.install(a, "", 1)
	f.install(side, "", 2)
	f.active(a, 1)
	f.active(side, 2)
	f.gate.mu.Lock()
	s := f.gate.connections[f.binding.ConnectionNonce].session.(*tcpSession)
	f.gate.mu.Unlock()
	s.writeMu.Lock()
	var pressure error
	for seq := uint64(2); seq <= uint64(f.gate.config.Outbound.QueueEntries)+2; seq++ {
		if pressure = f.deliver(a, seq, false, "queued"); pressure != nil {
			break
		}
	}
	otherErr := f.deliver(side, 2, false, "healthy-delta")
	s.writeMu.Unlock()
	if !errors.Is(pressure, ErrAdmissionFull) || otherErr != nil {
		t.Fatal(pressure, otherErr)
	}
	f.closed(a, 1)
	tag, b, e := sr.Decode(f.read(side.FrameMessageID))
	if tag != 2 || string(b) != "healthy-delta" || e != nil {
		t.Fatal(tag, b, e)
	}
	f.none()
	down := f.grant("down", 3, false, 1)
	f.install(down, a.GrantID, 3)
	f.send(sr.FPSStreamReady, 3, nil)
	f.closed(down, 3)
	f.send(sr.FPSInput+100, 2, make([]byte, 53))
	f.event(side, sr.FPSInput+100)
	f.none()
}

func TestSessionRouteRejectsIncompatibleBudgetAndNonOrderedConnections(t *testing.T) {
	cat, err := sr.Freeze(sr.DefaultIDs(), sr.MaxFrameBody)
	if err != nil {
		t.Fatal(err)
	}
	if _, e := freezeRoutes(&RouteOptions{Catalog: cat, Authorize: func(context.Context, ProcessIdentity, RouteGrant) error { return nil }, Forward: func(context.Context, RouteGrant, uint32, []byte) error { return nil }}, DefaultConfig()); e == nil {
		t.Fatal("1 MiB profile accepted by 512 KiB Gate")
	}
	if (&tcpSession{}).orderedRoutes() {
		t.Fatal("unknown transport advertised route support")
	}
}

// 已认证 Game 的单发和广播权限都不能拿来冒充 Gate 控制或 owner 帧；普通 OutSeq 也不受拒绝影响。
func TestSessionRouteReservedIDsRejectedAtGameEgress(t *testing.T) {
	f := newRouteFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	budget, e := BudgetFromContext(ctx)
	if e != nil {
		t.Fatal(e)
	}
	ask := func(channel string, p any, out any) {
		t.Helper()
		s, e := ChannelSubject(standaloneTestNamespace, "gate", f.binding.Gate, "game", f.binding.Game, channel)
		if e != nil {
			t.Fatal(e)
		}
		data, e := f.gate.codec.Marshal(p)
		if e != nil {
			t.Fatal(e)
		}
		data, e = f.gameRaw.RequestContext(ctx, s, data)
		if e != nil {
			t.Fatal(e)
		}
		if e = f.gate.codec.Unmarshal(data, out); e != nil {
			t.Fatal(e)
		}
	}
	var single ExecutionResult
	ask("outbound", OutboundPacket{Version: InternalVersion, Binding: f.binding, Budget: budget, OutSeq: 2, MessageID: sr.FPSFrame, Push: true, Kind: wire.PayloadProtobuf, Payload: []byte{8, 1}}, &single)
	if single.Outcome != NotAdmitted {
		t.Fatal(single)
	}
	var all BroadcastResponse
	ask("broadcast", BroadcastRequest{Version: InternalVersion, Source: f.binding.Game, Target: f.binding.Gate, BroadcastID: newBindingToken(), Budget: budget, Audience: Audience{Kind: AllOnline}, MessageID: sr.RouteReuseFence, Payload: []byte("fake")}, &all)
	if all.Outcome != NotAdmitted {
		t.Fatal(all)
	}
	f.none()
}

func TestSessionRouteReadyTimeoutCannotBeRenewed(t *testing.T) {
	f := newRouteFixture(t, func(o *RouteOptions) { o.ReadyTimeout = time.Nanosecond })
	g := f.grant("late-ready", 1, false, 0)
	f.install(g, "", 1)
	f.send(sr.FPSStreamReady, 1, nil)
	f.closed(g, 1)
	f.none()
	g.ExpiresUnixMilli++
	if _, e := f.gate.InstallRoute(t.Context(), f.binding.Game, g, "", 2); e == nil {
		t.Fatal("expired pending grant renewed")
	}
}

type countingRouteWriter struct {
	io.Writer
	n int
}

func (c *countingRouteWriter) Write(p []byte) (int, error) {
	n, e := c.Writer.Write(p)
	c.n += n
	return n, e
}

type countingRouteReader struct {
	io.Reader
	n int
}

func (c *countingRouteReader) Read(p []byte) (int, error) {
	n, e := c.Reader.Read(p)
	c.n += n
	return n, e
}

// 直接在真实 TCP 的成功 Write/Read 处计数。只预置未用计数器以取边界号，不把它当作回绕屏障验证。
func TestSessionRouteTCPByteBoundaries(t *testing.T) {
	f := newRouteFixture(t, func(o *RouteOptions) { o.MaxTag = sr.MaxTag })
	ctx := t.Context()
	input := bytes.Repeat([]byte{7}, sr.InputSize)
	for i, tag := range []uint16{127, 128, 16383} {
		g := f.grant(string('a'+rune(i)), uint64(2*i+1), false, 0)
		f.gate.mu.Lock()
		c := f.gate.connections[f.binding.ConnectionNonce]
		c.routeGroup(g.Group)
		c.routes.next = tag - 1
		f.gate.mu.Unlock()
		f.install(g, "", tag)
		f.active(g, tag)
		p, err := sr.Encode(tag, input)
		if err != nil {
			t.Fatal(err)
		}
		f.seq++
		w := &countingRouteWriter{Writer: f.conn}
		err = wire.Write(w, []*wire.Packet{{MsgID: sr.FPSInput, Seq: f.seq, Payload: p}}, 8192)
		if err != nil {
			t.Fatal(err)
		}
		if got := f.event(g, sr.FPSInput); !bytes.Equal(input, got) {
			t.Fatal("changed body")
		}
		expected := 57
		if tag >= 128 {
			expected++
		}
		if len(p) != expected || w.n != wire.HeaderSize+expected {
			t.Fatalf("tag %d: envelope %d wire %d", tag, len(p), w.n)
		}
		if e := f.deliver(g, 2, false, string(input)); e != nil {
			t.Fatal(e)
		}
		r := &countingRouteReader{Reader: f.conn}
		_ = f.conn.SetReadDeadline(time.Now().Add(time.Second))
		packet, err := wire.Read(r, 8192)
		if err != nil || packet.MsgID != g.FrameMessageID || r.n != w.n || !bytes.Equal(packet.Payload, p) {
			t.Fatalf("downlink tag=%d bytes=%d err=%v", tag, r.n, err)
		}
		t.Logf("TCP tag=%d: body=%d payload=%d RS sent=%d received=%d", tag, len(input), len(p), w.n, r.n)
		if err = f.gate.RevokeRoute(ctx, g.Binding.Game, g.Binding, g.Group, g.GrantID, g.InstallVersion+1); err != nil {
			t.Fatal(err)
		}
		f.closed(g, tag)
	}
	f.none()
}
