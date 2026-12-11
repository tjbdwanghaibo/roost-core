package fpsroute

import (
	"context"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// GateEndpoint is implemented by the real *gateway.Gate. RoutePeer/ProcessIdentity arguments
// come from the subscriber's configured NATS peer, never from a "source" member on the wire.
type GateEndpoint interface {
	InstallRoute(context.Context, gateway.ProcessIdentity, gateway.RouteGrant, string, uint64) (uint16, error)
	RevokeRoute(context.Context, gateway.ProcessIdentity, gateway.Binding, string, string, uint64) error
	DeliverRoute(context.Context, gateway.RoutePeer, gateway.RouteFrame) error
}
type Handlers struct {
	Gate  GateEndpoint
	Owner managed.Owner
	// PlayerTCP is the actual player listener paired with Gate. Required on a capacity-enabled Gate only.
	PlayerTCP *gateway.TCPServer
}

func (h Handlers) valid(r Role) bool {
	switch r {
	case Gate:
		return h.Gate != nil && h.Owner == nil
	case FPS:
		return h.Owner != nil && h.Gate == nil
	case Game:
		return h.Gate == nil && h.Owner == nil
	}
	return false
}

type ownerClient struct {
	n   *Node
	dst Peer
}

// Owner binds a client to the configured immutable destination, not a SID-only service alias.
// The Game client cannot send Ready/Input, even though managed.Owner includes those methods.
func (n *Node) Owner(id gateway.ProcessIdentity) (managed.Owner, error) {
	p := Peer{FPS, id}
	if !n.known[p] || n.cfg.Local.Role == FPS {
		return nil, ErrDenied
	}
	return ownerClient{n, p}, nil
}

type runRequest struct {
	Spec managed.Spec
	Ref  managed.Ref
}

type seatQuery struct {
	runRequest
	Player int64
}
type seatReply struct {
	Grant managed.Grant
	Found bool
}

func (c ownerClient) SeatGrant(ctx context.Context, s managed.Spec, r managed.Ref, player int64) (managed.Grant, bool, error) {
	var v seatReply
	err := c.n.call(ctx, c.dst, seatGrant, "", seatQuery{runRequest{s, r}, player}, nil, &v)
	return v.Grant, v.Found, err
}

func (c ownerClient) Describe(ctx context.Context) (s string, err error) {
	err = c.n.call(ctx, c.dst, describe, "", nil, nil, &s)
	if err == nil && s != c.dst.Process.Incarnation {
		return "", managed.ErrOwner
	}
	return
}
func (c ownerClient) Open(ctx context.Context, s managed.Spec) (r managed.Ref, err error) {
	m := openRun
	if c.n.cfg.Capacity != nil {
		// 所有允许使用的 Gate 在 owner 加载地图前承诺整份冻结名单。一次 RPC 未获确认不视为已撤销。
		if err = c.gateCapacity(ctx, capHoldGate, s); err != nil {
			return r, err
		}
		m = capOpenOwner
	}
	var request any = runRequest{Spec: s}
	if m == capOpenOwner {
		request = capacityOpenRequest{Spec: s, Overlap: &c.n.cfg.Capacity.Overlap}
	}
	err = c.n.call(ctx, c.dst, m, "", request, nil, &r)
	return
}
func (c ownerClient) End(ctx context.Context, s managed.Spec, r managed.Ref) error {
	if err := c.n.call(ctx, c.dst, end, "", runRequest{s, r}, nil, nil); err != nil {
		return err
	}
	if c.n.cfg.Capacity != nil {
		return c.gateCapacity(ctx, capDropGate, s)
	}
	return nil
}
func (c ownerClient) Freeze(ctx context.Context, s managed.Spec, r managed.Ref) (out []managed.Grant, err error) {
	err = c.n.call(ctx, c.dst, freeze, "", runRequest{s, r}, nil, &out)
	return
}
func (c ownerClient) Prepare(ctx context.Context, g managed.Grant) (w fpsroom.Welcome, err error) {
	err = c.n.call(ctx, c.dst, prepare, "", g, nil, &w)
	return
}
func (c ownerClient) Revoke(ctx context.Context, g managed.Grant) error {
	return c.n.call(ctx, c.dst, revoke, "", g, nil, nil)
}
func (c ownerClient) Ready(ctx context.Context, g managed.Grant) error {
	return c.n.call(ctx, c.dst, ready, g.GrantID, g, nil, nil)
}
func (c ownerClient) Input(ctx context.Context, g managed.Grant, b []byte) error {
	if len(b) != sessroute.InputSize {
		return ErrWire
	}
	return c.n.call(ctx, c.dst, input, g.GrantID, g, b, nil)
}

type GateClient struct{ n *Node }

func (n *Node) Gates() GateClient { return GateClient{n} }

type gateRequest struct {
	Owner       gateway.ProcessIdentity
	Grant       managed.Grant
	AdmissionID string
}

func (c GateClient) InstallGrant(ctx context.Context, owner gateway.ProcessIdentity, g managed.Grant, admission string) (tag uint16, err error) {
	r := gateRequest{owner, g, admission}
	if !c.n.known[Peer{FPS, owner}] || g.Binding.Game != c.n.cfg.Local.Process {
		return 0, ErrDenied
	}
	err = c.n.call(ctx, Peer{Gate, g.Binding.Gate}, install, "", r, nil, &tag)
	if err == nil && (tag == 0 || tag > sessroute.MaxTag) {
		return 0, ErrWire
	}
	return
}
func (c GateClient) RevokeGrant(ctx context.Context, owner gateway.ProcessIdentity, g managed.Grant, admission string) error {
	if !c.n.known[Peer{FPS, owner}] || g.Binding.Game != c.n.cfg.Local.Process {
		return ErrDenied
	}
	return c.n.call(ctx, Peer{Gate, g.Binding.Gate}, uninstall, "", gateRequest{owner, g, admission}, nil, nil)
}

type frameRequest struct {
	Grant    managed.Grant
	Seq      uint64
	Baseline bool
}

// Push is called serially by the grant's NativeSeat.Stream worker. In fpsr2
// success means local NATS Publish only, not Gate admission or a socket write.
func (n *Node) Push(ctx context.Context, f managed.Frame) error {
	if f.Grant.Instance != n.cfg.Local.Process.Incarnation || len(f.Body) == 0 || len(f.Body) > n.cfg.Catalog.FrameLimit() {
		return ErrWire
	}
	if !n.cfg.LegacyPushACK {
		return n.publishState(ctx, f)
	}
	return n.call(ctx, Peer{Gate, f.Grant.Binding.Gate}, push, f.Grant.GrantID, frameRequest{f.Grant, f.Seq, f.Baseline}, f.Body, nil)
}

// RouteOptions returns callbacks for this frozen FPS contract. Gate still owns the connection,
// tag allocation, writer, sequence and readiness decisions. No player packet can select a peer.
func (n *Node) RouteOptions() *gateway.RouteOptions {
	return &gateway.RouteOptions{Catalog: n.cfg.Catalog, Authorize: n.authorize, Forward: n.forward}
}
func (n *Node) authorize(ctx context.Context, source gateway.ProcessIdentity, r gateway.RouteGrant) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.cfg.Local.Role != Gate || r.Binding.Gate != n.cfg.Local.Process || r.Binding.Game != source || !n.known[Peer{Game, source}] || r.Owner.Role != string(FPS) || !n.known[Peer{FPS, r.Owner.Process}] || r.Group != sessroute.Group || r.Profile != n.cfg.Catalog.Profile() {
		return ErrDenied
	}
	return nil
}
func (n *Node) forward(ctx context.Context, r gateway.RouteGrant, id uint32, b []byte) error {
	if err := n.authorize(ctx, r.Binding.Game, r); err != nil {
		return err
	}
	c := ownerClient{n, Peer{FPS, r.Owner.Process}}
	g, err := n.managedGrant(r)
	if err != nil {
		return err
	}
	switch id {
	case n.cfg.Catalog.IDs().FPSStreamReady:
		if len(b) == 0 {
			return c.Ready(ctx, g)
		}
	case n.cfg.Catalog.IDs().FPSInput:
		return c.Input(ctx, g, b)
	}
	return ErrWire
}
