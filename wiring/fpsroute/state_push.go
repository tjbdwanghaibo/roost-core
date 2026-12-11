package fpsroute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// Only a ready FPS stream promises a fixed cadence. This is loss of the first
// frame or tail of that stream, not business inactivity and not a per-frame ACK.
const stateSilence = 2 * time.Second

type stateGate interface {
	EnableStateStreamRecovery(group string, silence time.Duration) error
	DisconnectStateRoute(source gateway.RoutePeer, f gateway.RouteFrame) bool
}

var _ stateGate = (*gateway.Gate)(nil)

func (n *Node) enableStreamRecovery(h Handlers) error {
	if n.cfg.LegacyPushACK || n.cfg.Local.Role != Gate {
		return nil
	}
	g, ok := h.Gate.(stateGate)
	if !ok {
		return fmt.Errorf("%w: fpsr2 Gate requires continuous state stream recovery", ErrConfig)
	}
	return g.EnableStateStreamRecovery(sessroute.Group, stateSilence)
}

// One existing NativeSeat.Stream worker, one connection, one literal lane for
// the lifetime of this grant. No waiter, ACK credit, new queue or retry. Keep
// admission through the actual synchronous Publish (including a failing write).
func (n *Node) publishState(ctx context.Context, f managed.Frame) error {
	g := f.Grant
	dst := Peer{Gate, g.Binding.Gate}
	if ctx == nil || n.cfg.Local.Role != FPS || !n.known[dst] {
		return ErrDenied
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := n.check(g, n.cfg.Local.Process); err != nil {
		return err
	}
	if g.GrantID == g.AdmissionID || f.Seq == 0 || f.Baseline != (f.Seq == 1) {
		return ErrWire
	}
	now := time.Now()
	if g.UntilUnixMilli <= now.UnixMilli() {
		return managed.ErrExpired
	}
	until := now.Add(n.cfg.DataTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(until) {
		until = d
	}
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return ErrClosed
	}
	var r *capRun
	var seat *capSeat
	if n.capacity != nil {
		r = n.capGrantLocked(Peer{Game, g.Binding.Game}, n.cfg.Local, g)
		if r == nil {
			n.mu.Unlock()
			return ErrCapacity
		}
		seat = r.seats[g.Seat]
		if seat == nil || seat.prepared == nil || *seat.prepared != g {
			n.mu.Unlock()
			return gateway.ErrBindingStale
		}
		if seat.busy || n.io >= n.capacity.estimate.LiveSlots {
			n.mu.Unlock()
			return ErrCapacity
		}
		seat.busy = true
		r.waiters++
	} else if n.io >= maxIO {
		n.mu.Unlock()
		return ErrBusy
	}
	n.io++
	n.active++
	n.mu.Unlock()
	defer func() {
		n.mu.Lock()
		n.io--
		if r != nil {
			seat.busy = false
			r.waiters--
			n.capacity.reap(r, nowMillis())
		}
		n.mu.Unlock()
		n.leave()
	}()
	meta, err := json.Marshal(frameRequest{g, f.Seq, f.Baseline})
	if err != nil {
		return err
	}
	if header+len(meta) > metaAllowance || header+len(meta)+len(f.Body) > n.limit {
		return ErrWire
	}
	subj := n.cfg.subject(n.cfg.Local, dst, lane(g.GrantID))
	data := (packet{op: statePush, id: f.Seq, until: until.UnixNano(), meta: meta, body: f.Body}).encode()
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.ctx.Err() != nil || !n.nc.IsConnected() {
		return ErrClosed
	}
	if !time.Now().Before(until) {
		return context.DeadlineExceeded
	}
	return n.nc.Publish(subj, data)
}

// Called on the lane's serial subscription callback. The real Gate owns the
// ordered prefix and recovery; no adapter-side cursor or short-tag lookup.
func (n *Node) receiveState(l permission, p packet) {
	if p.code != 0 || header+len(p.meta) > metaAllowance || l.dst != n.cfg.Local || !n.known[l.src] {
		return
	}
	var a frameRequest
	if json.Unmarshal(p.meta, &a) != nil || a.Seq != p.id || a.Grant.Binding.Gate != l.dst.Process || l.ch != lane(a.Grant.GrantID) || n.check(a.Grant, l.src.Process) != nil || a.Grant.GrantID == a.Grant.AdmissionID {
		return
	}
	leave, ok := n.capEnterData(Peer{Game, a.Grant.Binding.Game}, l.src, a.Grant)
	if !ok {
		return // closed/unknown reservation; do not touch a successor
	}
	defer leave()
	g := n.routeGrant(a.Grant, l.src.Process)
	f := gateway.RouteFrame{Grant: g, MessageID: g.FrameMessageID, Seq: a.Seq, Baseline: a.Baseline, Body: p.body}
	source := gateway.RoutePeer{Role: string(l.src.Role), Process: l.src.Process}
	until := time.Unix(0, p.until)
	if maxUntil := time.Now().Add(n.cfg.DataTimeout); until.After(maxUntil) {
		until = maxUntil
	}
	ctx, cancel := context.WithDeadline(n.ctx, until)
	defer cancel()
	endpoint := n.handlers.Gate
	if ctx.Err() != nil || a.Baseline != (a.Seq == 1) || len(p.body) == 0 || len(p.body) > n.cfg.Catalog.FrameLimit() {
		endpoint.(stateGate).DisconnectStateRoute(source, f)
		return
	}
	// A stale binding/duplicate is a no-op. Gate fences new work before
	// disconnecting on gaps or writer failure. The fallback is identity-checked
	// and idempotent, including when a revoke/reinstall races the callback.
	if err := endpoint.DeliverRoute(ctx, source, f); err != nil && !errors.Is(err, gateway.ErrBindingStale) {
		endpoint.(stateGate).DisconnectStateRoute(source, f)
	}
}
