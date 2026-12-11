//go:build integration

package fpsroute_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
	r "github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

// Hold a real NATS lane callback before its Gate admission. Cold control and
// the native owner stay real; this probe does not claim to be a player writer.
type stateCallbackWindow struct {
	*capRPCGate
	entered chan gateway.RouteFrame
	resume  chan struct{}
	ctx     context.Context
}

func (p *stateCallbackWindow) DeliverRoute(ctx context.Context, src gateway.RoutePeer, f gateway.RouteFrame) error {
	p.entered <- f
	if f.Grant.GrantID == "route-a" && f.Seq == 1 {
		select {
		case <-p.resume:
		case <-p.ctx.Done():
			return p.ctx.Err()
		}
	}
	return p.probe.DeliverRoute(ctx, src, f)
}

func TestOneWayBrokerEndFencesQueuedFrames(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	p := &stateCallbackWindow{entered: make(chan gateway.RouteFrame, 8), resume: make(chan struct{}), ctx: ctx}
	release := sync.OnceFunc(func() { close(p.resume) })
	defer release()
	a := startCapClusterWithGate(t, nil, func(g *capRPCGate) r.GateEndpoint {
		p.capRPCGate = g
		g.frames = make(chan gateway.RouteFrame, 8)
		return p
	}, capMember{game, 1}, capMember{gate, 1}, capMember{owner, 1})
	client := a.client(t, owner)
	s := a.spec(owner, "first", 1)
	open := func(s managed.Spec, grantID string, version uint64) (managed.Ref, managed.Grant) {
		t.Helper()
		ref, err := client.Open(ctx, s)
		ck(t, err)
		g := managed.Grant{GrantID: grantID, AdmissionID: "private-" + grantID, Instance: s.Instance, Group: sessroute.Group, Profile: s.Profile, Ref: ref, Seat: 1, Version: version, UntilUnixMilli: s.UntilUnixMilli, Binding: gateway.Binding{PlayerID: 101, Game: game.Process, Gate: gate.Process, SessionID: "sid-" + grantID, BindID: strings.Repeat("b", 32), ConnectionNonce: strings.Repeat("c", 32)}}
		_, err = client.Prepare(ctx, g)
		ck(t, err)
		_, err = a.nodes[game].Gates().InstallGrant(ctx, owner.Process, g, g.AdmissionID)
		ck(t, err)
		return ref, g
	}
	end := func(s managed.Spec, ref managed.Ref, g managed.Grant) {
		t.Helper()
		_, err := client.Freeze(ctx, s, ref)
		ck(t, err)
		ck(t, a.nodes[game].Gates().RevokeGrant(ctx, owner.Process, g, g.AdmissionID))
		ck(t, client.Revoke(ctx, g))
		ck(t, client.End(ctx, s, ref))
	}
	publish := func(g managed.Grant, seq uint64) error {
		return a.nodes[owner].Push(ctx, managed.Frame{Grant: g, Seq: seq, Baseline: seq == 1, Body: []byte{byte(seq)}})
	}
	ref, g := open(s, "route-a", 1)
	ck(t, publish(g, 1)) // no Ready involved: synchronously drive the actual Node with a prepared grant
	if f := capAwait(t, p.entered, "first Gate callback"); f.Seq != 1 || f.Grant.GrantID != g.GrantID {
		t.Fatal(f)
	}
	ck(t, publish(g, 2)) // same grant, same lane still held at the first packet
	st := a.nodes[owner].CapacityStats()
	if st.LiveCalls != 0 || st.Outstanding != 0 || st.Debt != 0 {
		t.Fatal("remote wait leaked back to owner", st)
	}
	end(s, ref, g)
	a.reserved(t, 0, 0, owner)
	a.reserved(t, 1, 1, gate)
	fresh := a.spec(owner, "fresh", 1)
	capWantError(t, client, fresh, r.ErrCapacity)
	release()
	catchupWait(t, ctx, "settled Gate callback", func() bool { return a.nodes[gate].CapacityStats().ReservedRooms == 0 })
	freshRef, next := open(fresh, "route-e", 3) // same hash lane, different immutable grant
	if err := publish(g, 3); !errors.Is(err, r.ErrCapacity) {
		t.Fatal("ended owner still published", err)
	}
	for seq := uint64(1); seq <= 2; seq++ {
		ck(t, publish(next, seq))
		f := capAwait(t, p.entered, "fresh Gate callback")
		accepted := capAwait(t, p.frames, "fresh accepted frame")
		if f.Grant.GrantID != next.GrantID || f.Seq != seq || accepted.Grant != f.Grant || accepted.Seq != seq || accepted.Baseline != (seq == 1) || len(accepted.Body) != 1 || accepted.Body[0] != byte(seq) {
			t.Fatal("queued old frame reached successor or prefix changed", f, accepted)
		}
	}
	end(fresh, freshRef, next)
	a.reserved(t, 0, 0, gate, owner)
}
