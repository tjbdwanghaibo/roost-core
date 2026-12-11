package fpsroute

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

func TestStateProtocolACL(t *testing.T) {
	for _, local := range []Peer{capTestGame, capTestOwner, capTestGate} {
		c := capacityConfig(t, local, nil)
		pub, sub, err := Permissions(c)
		if err != nil {
			t.Fatal(err)
		}
		c.LegacyPushACK = true
		oldPub, oldSub, err := Permissions(c)
		if err != nil {
			t.Fatal(err)
		}
		for i, dir := range [][]string{pub, sub} {
			old := [][]string{oldPub, oldSub}[i]
			for _, s := range dir {
				if !strings.Contains(s, ".fpsr2.") || slices.Contains(old, s) || !slices.Contains(old, strings.Replace(s, ".fpsr2.", ".fpsr1.", 1)) {
					t.Fatal(s)
				}
			}
			for _, s := range old {
				want := !(strings.Contains(s, ".from.gate.") && strings.HasSuffix(s, ".acki"))
				if slices.Contains(dir, strings.Replace(s, ".fpsr1.", ".fpsr2.", 1)) != want {
					t.Fatal("wrong ACK direction", s)
				}
			}
		}
	}
	var manifest []Config
	for _, who := range []Peer{capTestGame, capTestOwner, capTestGate, capTestGate2} {
		manifest = append(manifest, capacityConfig(t, who, nil))
	}
	if err := ValidateCapacityDeployment(manifest...); err != nil {
		t.Fatal(err)
	}
	manifest[1].LegacyPushACK = true
	if !errors.Is(ValidateCapacityDeployment(manifest...), ErrConfig) {
		t.Fatal("mixed protocol versions admitted")
	}
}

type heldPublish struct {
	nodeConnection
	entered chan struct{}
	resume  chan struct{}
	err     error
}

func (c *heldPublish) Publish(string, []byte) error { close(c.entered); <-c.resume; return c.err }

func TestStatePublishOwnsOnlyLocalWork(t *testing.T) {
	for _, failure := range []bool{false, true} {
		n, nc := capacityNode(t, capacityConfig(t, capTestOwner, &CapacityProfile{Rooms: 1, SeatsPerRoom: 2, BudgetBytes: 1 << 30}))
		s := capacitySpec(n, "first")
		g := capacityGrant(s, capTestGate, 21)
		f := managed.Frame{Grant: g, Seq: 1, Baseline: true, Body: []byte{1, 2}}
		ctx := t.Context()
		if err := n.Push(ctx, f); !errors.Is(err, ErrCapacity) {
			t.Fatal("missing reservation", err)
		}
		if err := n.capReserve(capTestGame, capTestOwner, s); err != nil {
			t.Fatal(err)
		}
		if err := n.Push(ctx, f); !errors.Is(err, gateway.ErrBindingStale) {
			t.Fatal("missing Prepare", err)
		}
		n.capacityWatermark(g, capTestOwner, g.Version)
		for _, change := range []func(*managed.Grant){func(g *managed.Grant) { g.AdmissionID += "x" }, func(g *managed.Grant) { g.GrantID += "x" }, func(g *managed.Grant) { g.Ref.Epoch++ }, func(g *managed.Grant) { g.Version++ }, func(g *managed.Grant) { g.Shots = !g.Shots }, func(g *managed.Grant) { g.Binding.Gate = capTestGate2.Process }} {
			bad := f
			change(&bad.Grant)
			if err := n.Push(ctx, bad); !errors.Is(err, gateway.ErrBindingStale) {
				t.Fatal("not exact prepared grant", err)
			}
		}
		c := &heldPublish{nodeConnection: nc, entered: make(chan struct{}), resume: make(chan struct{})}
		if failure {
			c.err = errors.New("write failed")
		}
		n.nc = c
		done := make(chan error, 1)
		go func() { done <- n.Push(ctx, f) }()
		select {
		case <-c.entered:
		case <-time.After(time.Second):
			t.Fatal("no publish")
		}
		if err := n.Push(ctx, f); !errors.Is(err, ErrCapacity) {
			t.Fatal("second local caller on seat", err)
		}
		if err := n.capRelease(capTestGame, capTestOwner, s); err != nil {
			t.Fatal(err)
		}
		next := capacitySpec(n, "next")
		if err := n.capReserve(capTestGame, capTestOwner, next); !errors.Is(err, ErrCapacity) {
			t.Fatal("released during Publish", err)
		}
		st := n.CapacityStats()
		if st.ReservedRooms != 1 || st.LiveCalls != 1 || st.Outstanding != 0 || st.Debt != 0 || len(n.calls) != 0 {
			t.Fatal(st)
		}
		close(c.resume)
		if err := <-done; !errors.Is(err, c.err) {
			t.Fatal(err)
		}
		st = n.CapacityStats()
		if st.ReservedRooms != 0 || st.LiveCalls != 0 || st.Outstanding != 0 || st.Debt != 0 {
			t.Fatal(st)
		}
		if err := n.capReserve(capTestGame, capTestOwner, next); err != nil {
			t.Fatal(err)
		}
		if err := n.Push(ctx, f); !errors.Is(err, ErrCapacity) {
			t.Fatal("old End resurrected", err)
		}
	}
}

// This probe records transport decisions, not socket recovery. Deliberately
// implement the Gate's complete route identity check for the delayed-frame case.
type stateProbe struct {
	GateEndpoint
	active           gateway.RouteGrant
	got              []gateway.RouteFrame
	closed, attempts int
	err              error
}

func (*stateProbe) EnableStateStreamRecovery(string, time.Duration) error { return nil }
func (g *stateProbe) DeliverRoute(_ context.Context, src gateway.RoutePeer, f gateway.RouteFrame) error {
	if f.Grant != g.active || src != g.active.Owner {
		return gateway.ErrBindingStale
	}
	g.got = append(g.got, f)
	return g.err
}
func (g *stateProbe) DisconnectStateRoute(src gateway.RoutePeer, f gateway.RouteFrame) bool {
	g.attempts++
	if src != g.active.Owner || f.Grant != g.active {
		return false
	}
	g.closed++
	return true
}

func TestStateReceiveWireAndRejections(t *testing.T) {
	cfg := capacityConfig(t, capTestOwner, nil)
	n, nc := capacityNode(t, cfg)
	g := capacityGrant(capacitySpec(n, "wire"), capTestGate, 21)
	body := []byte{0, 255, 4}
	for _, seq := range []uint64{1, 1<<53 + 9, math.MaxUint64} {
		if err := n.Push(t.Context(), managed.Frame{Grant: g, Seq: seq, Baseline: seq == 1, Body: body}); err != nil {
			t.Fatal(err)
		}
		raw := <-nc.sent
		p, ok := unpack(raw, maxCold)
		if !ok || p.op != statePush || p.id != seq || !bytes.Equal(p.body, body) {
			t.Fatal("bad wire", p.id, p.op)
		}
		var a frameRequest
		if json.Unmarshal(p.meta, &a) != nil || a != (frameRequest{g, seq, seq == 1}) {
			t.Fatal("lost authorization or numeric precision")
		}
	}
	for _, f := range []managed.Frame{{Grant: g, Seq: 0, Body: body}, {Grant: g, Seq: 2, Baseline: true, Body: body}, {Grant: g, Seq: 1, Body: body}, {Grant: g, Seq: 2}, {Grant: g, Seq: 2, Body: make([]byte, cfg.Catalog.FrameLimit()+1)}} {
		if err := n.Push(t.Context(), f); !errors.Is(err, ErrWire) {
			t.Fatal("bad frame accepted", err)
		}
	}
	recv, gnc := capacityNode(t, capacityConfig(t, capTestGate, nil))
	probe := &stateProbe{active: recv.routeGrant(g, capTestOwner.Process)}
	recv.handlers.Gate = probe
	l := permission{capTestOwner, capTestGate, lane(g.GrantID), false}
	p := packet{op: statePush, id: 1, until: time.Now().Add(time.Second).UnixNano(), body: body}
	p.meta, _ = json.Marshal(frameRequest{g, 1, true})
	inject := func(link permission, p packet) { recv.receive(link, &nats.Msg{Data: p.encode()}) }
	inject(l, p)
	if len(probe.got) != 1 || probe.got[0].Grant != probe.active || !bytes.Equal(probe.got[0].Body, body) {
		t.Fatal("frame not delivered")
	}
	legacy := p
	legacy.op = push
	inject(l, legacy)
	wrong := l
	wrong.ch = "io99"
	inject(wrong, p)
	wrong = l
	wrong.src.Process.ServerID++
	inject(wrong, p)
	wrong = l
	wrong.dst = capTestGate2
	inject(wrong, p)
	recv.receive(l, &nats.Msg{Reply: "bad", Data: p.encode()})
	recv.receive(l, &nats.Msg{Header: nats.Header{"X": {"Y"}}, Data: p.encode()})
	for _, change := range []func(*packet){func(p *packet) { p.id++ }, func(p *packet) { p.code = 1 }, func(p *packet) { p.meta = []byte(`{"Seq":18446744073709551616}`) }, func(p *packet) { p.meta = make([]byte, metaAllowance) }} {
		bad := p
		change(&bad)
		inject(l, bad)
	}
	if len(probe.got) != 1 || probe.attempts != 0 {
		t.Fatal("unvalidated wire reached Gate")
	}
	expired := p
	expired.until = time.Now().Add(-time.Second).UnixNano()
	inject(l, expired)
	if len(probe.got) != 1 || probe.closed != 1 {
		t.Fatal("expired frame not failed locally")
	}
	probe.err = gateway.ErrAdmissionFull
	inject(l, p)
	if probe.closed != 2 {
		t.Fatal("failed admission not fenced")
	}
	probe.active.InstallVersion++
	probe.active.GrantID = "fresh"
	probe.active.Binding.BindID = strings.Repeat("c", 32)
	inject(l, p)
	inject(l, expired)
	if len(probe.got) != 2 || probe.closed != 2 || len(gnc.sent) != 0 {
		t.Fatal("replaced grant touched or state ACK published")
	}
}

type legacyGate struct{ GateEndpoint }

func TestStateRecoveryRequired(t *testing.T) {
	n := Node{cfg: capacityConfig(t, capTestGate, nil)}
	h := Handlers{Gate: legacyGate{}}
	if err := n.enableStreamRecovery(h); !errors.Is(err, ErrConfig) {
		t.Fatal("default Gate silently lacks watchdog", err)
	}
	n.cfg.LegacyPushACK = true
	if err := n.enableStreamRecovery(h); err != nil {
		t.Fatal(err)
	}
}
