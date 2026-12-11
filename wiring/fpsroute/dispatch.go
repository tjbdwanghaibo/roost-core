package fpsroute

import (
	"context"
	"encoding/json"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

func textOK(s string) bool { return len(s) > 0 && len(s) <= 256 && utf8.ValidString(s) }
func (n *Node) check(g managed.Grant, owner gateway.ProcessIdentity) error {
	if g.Instance != owner.Incarnation {
		return managed.ErrOwner
	}
	if !n.known[Peer{FPS, owner}] || !n.known[Peer{Gate, g.Binding.Gate}] || !n.known[Peer{Game, g.Binding.Game}] {
		return ErrDenied
	}
	if g.Group != sessroute.Group || g.Profile != n.cfg.Catalog.Profile() || g.Binding.Validate() != nil || !textOK(g.GrantID) || !textOK(g.Ref.ID) || !textOK(g.AdmissionID) || g.Ref.Epoch == 0 || g.Version == 0 || g.Version == ^uint64(0) || g.Seat == 0 || g.UntilUnixMilli <= 0 {
		return managed.ErrInvalid
	}
	return nil
}

// Reversible conversion from this message only. The reservation ledger is for
// admission, never a source of routing metadata. An in-flight callback must
// not resolve a newer grant by seat, tag or player after a binding is replaced.
func (n *Node) routeGrant(g managed.Grant, owner gateway.ProcessIdentity) gateway.RouteGrant {
	ids := n.cfg.Catalog.IDs()
	frameID := ids.FPSFrame
	if g.Shots {
		frameID = ids.FPSFrameShots
	}
	return gateway.RouteGrant{Binding: g.Binding, Group: g.Group, Profile: g.Profile, GrantID: g.GrantID, AdmissionID: g.AdmissionID, RunID: g.Ref.ID, InstallVersion: g.Version, Owner: gateway.RoutePeer{Role: string(FPS), Process: owner}, WorldEpoch: g.Ref.Epoch, Seat: g.Seat, FrameMessageID: frameID, ExpiresUnixMilli: g.UntilUnixMilli}
}
func (n *Node) managedGrant(r gateway.RouteGrant) (managed.Grant, error) {
	ids := n.cfg.Catalog.IDs()
	if r.FrameMessageID != ids.FPSFrame && r.FrameMessageID != ids.FPSFrameShots {
		return managed.Grant{}, ErrWire
	}
	g := managed.Grant{Instance: r.Owner.Process.Incarnation, GrantID: r.GrantID, Group: r.Group, Profile: r.Profile, AdmissionID: r.AdmissionID, Ref: managed.Ref{ID: r.RunID, Epoch: r.WorldEpoch}, Binding: r.Binding, Seat: r.Seat, Version: r.InstallVersion, UntilUnixMilli: r.ExpiresUnixMilli, Shots: r.FrameMessageID == ids.FPSFrameShots}
	return g, n.check(g, r.Owner.Process)
}
func (n *Node) dispatch(ctx context.Context, src Peer, ch string, p packet) (any, error) {
	local := n.cfg.Local.Process
	switch p.op {
	case describe:
		if string(p.meta) != "null" {
			return nil, ErrWire
		}
		return n.handlers.Owner.Describe(ctx)
	case seatGrant:
		var a seatQuery
		if json.Unmarshal(p.meta, &a) != nil {
			return nil, ErrWire
		}
		if a.Spec.Instance != local.Incarnation {
			return nil, managed.ErrOwner
		}
		if a.Spec.Profile != n.cfg.Catalog.Profile() {
			return nil, ErrDenied
		}
		g, ok, err := n.handlers.Owner.SeatGrant(ctx, a.Spec, a.Ref, a.Player)
		return seatReply{g, ok}, err
	case capHoldGate, capDropGate:
		return nil, n.dispatchGateCapacity(src, p)
	case openRun, capOpenOwner, freeze, end:
		var a runRequest
		if json.Unmarshal(p.meta, &a) != nil {
			return nil, ErrWire
		}
		if a.Spec.Instance != local.Incarnation {
			return nil, managed.ErrOwner
		}
		if a.Spec.Profile != n.cfg.Catalog.Profile() {
			return nil, ErrDenied
		}
		switch p.op {
		case openRun, capOpenOwner:
			if (p.op == capOpenOwner) != (n.cfg.Capacity != nil) {
				return nil, ErrCapacityMode
			}
			if p.op == capOpenOwner {
				var shape struct{ Overlap *int }
				if json.Unmarshal(p.meta, &shape) != nil || shape.Overlap == nil || *shape.Overlap != n.cfg.Capacity.Overlap {
					return nil, ErrCapacityMode
				}
				if err := n.capReserve(src, n.cfg.Local, a.Spec); err != nil {
					return nil, err
				}
			}
			return n.handlers.Owner.Open(ctx, a.Spec)
		case freeze:
			return n.handlers.Owner.Freeze(ctx, a.Spec, a.Ref)
		default:
			if err := n.handlers.Owner.End(ctx, a.Spec, a.Ref); err != nil {
				return nil, err
			}
			if n.cfg.Capacity != nil {
				return nil, n.capRelease(src, n.cfg.Local, a.Spec)
			}
			return nil, nil
		}
	case prepare, revoke, ready, input:
		var g managed.Grant
		if json.Unmarshal(p.meta, &g) != nil {
			return nil, ErrWire
		}
		if err := n.check(g, local); err != nil {
			return nil, err
		}
		if src.Role == Game && src.Process != g.Binding.Game || src.Role == Gate && src.Process != g.Binding.Gate {
			return nil, ErrDenied
		}
		if p.op.data() && ch != lane(g.GrantID) {
			return nil, ErrDenied
		}
		if p.op != revoke && !n.capacityAdmits(g, local) {
			return nil, ErrCapacity
		}
		switch p.op {
		case prepare:
			w, err := n.handlers.Owner.Prepare(ctx, g)
			if err == nil {
				n.capacityWatermark(g, n.cfg.Local, g.Version)
			}
			return w, err
		case revoke:
			err := n.handlers.Owner.Revoke(ctx, g)
			if err == nil {
				n.capacityWatermark(g, n.cfg.Local, g.Version+1)
			}
			return nil, err
		case ready:
			if len(p.body) != 0 {
				return nil, ErrWire
			}
			return nil, n.handlers.Owner.Ready(ctx, g)
		default:
			if len(p.body) != sessroute.InputSize {
				return nil, ErrWire
			}
			return nil, n.handlers.Owner.Input(ctx, g, p.body)
		}
	case install, uninstall:
		var a gateRequest
		if json.Unmarshal(p.meta, &a) != nil {
			return nil, ErrWire
		}
		g := a.Grant
		if src.Process != g.Binding.Game || local != g.Binding.Gate {
			return nil, ErrDenied
		}
		if err := n.check(g, a.Owner); err != nil {
			return nil, err
		}
		if g.AdmissionID != a.AdmissionID {
			return nil, managed.ErrInvalid
		}
		if p.op == install {
			if !n.capacityAdmits(g, a.Owner) {
				return nil, ErrCapacity
			}
			tag, err := n.handlers.Gate.InstallRoute(ctx, src.Process, n.routeGrant(g, a.Owner), "", g.Version)
			if err == nil {
				n.capacityWatermark(g, Peer{FPS, a.Owner}, g.Version)
			}
			return tag, err
		}
		err := n.handlers.Gate.RevokeRoute(ctx, src.Process, g.Binding, g.Group, g.GrantID, g.Version+1)
		if err == nil {
			n.capacityWatermark(g, Peer{FPS, a.Owner}, g.Version+1)
		}
		return nil, err
	case push:
		var a frameRequest
		if json.Unmarshal(p.meta, &a) != nil {
			return nil, ErrWire
		}
		if local != a.Grant.Binding.Gate || ch != lane(a.Grant.GrantID) {
			return nil, ErrDenied
		}
		if err := n.check(a.Grant, src.Process); err != nil {
			return nil, err
		}
		if a.Seq == 0 || len(p.body) == 0 || len(p.body) > n.cfg.Catalog.FrameLimit() {
			return nil, ErrWire
		}
		if n.capacity != nil {
			leave, ok := n.capEnterData(Peer{Game, a.Grant.Binding.Game}, src, a.Grant)
			if !ok {
				return nil, ErrCapacity
			}
			defer leave()
		}
		r := n.routeGrant(a.Grant, src.Process)
		return nil, n.handlers.Gate.DeliverRoute(ctx, gateway.RoutePeer{Role: string(src.Role), Process: src.Process}, gateway.RouteFrame{Grant: r, MessageID: r.FrameMessageID, Seq: a.Seq, Baseline: a.Baseline, Body: p.body})
	}
	return nil, ErrDenied
}
