package fpsroute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// ErrCapacityMode 表示调用者与参与方没有同时选择开房预算模式。不可退回无预算 Open。
var ErrCapacityMode = errors.New("fpsroute: capacity admission not enabled on all required endpoints")

type capacityOpenRequest struct {
	Spec    managed.Spec
	Overlap *int
}

type capacityGateRequest struct {
	Overlap *int
	Owner   gateway.ProcessIdentity
	Spec    managed.Spec
}

type capacityGateChecker interface {
	EnableFPSCapacity(*gateway.TCPServer, int, string, int) error
	FPSWriterPending(game, owner gateway.ProcessIdentity, run string) bool
}

func (n *Node) checkCapacityHandlers(h Handlers) error {
	p := n.cfg.Capacity
	if p == nil {
		return nil
	}
	if n.cfg.Local.Role != Gate {
		return nil
	}
	g, ok := h.Gate.(capacityGateChecker)
	if !ok || h.PlayerTCP == nil {
		return fmt.Errorf("%w: capacity-enabled Gate needs its player TCP listener and a capacity-aware Gate endpoint", ErrConfig)
	}
	if err := g.EnableFPSCapacity(h.PlayerTCP, p.Rooms*p.SeatsPerRoom, n.cfg.Catalog.Profile(), n.cfg.Catalog.FrameLimit()); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.running || n.closed {
		return ErrClosed
	}
	n.capacity.writerPending = func(k capRunKey) bool { return g.FPSWriterPending(k.game.Process, k.owner.Process, k.id) }
	return nil
}

// 当前档是静态完整拓扑：所有获准承接此 Game 的 Gate 均按整房预留，即使玩家以后换 Gate。
// 重试沿同一不可变 Spec，不在未知超时后自动回放 Open 或单边宣布席位可再分配。
func (c ownerClient) gateCapacity(ctx context.Context, m method, s managed.Spec) error {
	if c.n.cfg.Local.Role != Game || ctx == nil {
		return ErrDenied
	}
	var errs []error
	n := 0
	for _, peer := range c.n.cfg.Peers {
		if peer.Role != Gate {
			continue
		}
		n++
		err := c.n.call(ctx, peer, m, "", capacityGateRequest{Owner: c.dst.Process, Spec: s, Overlap: &c.n.cfg.Capacity.Overlap}, nil, nil)
		if err != nil {
			err = fmt.Errorf("fpsroute: Gate %d room capacity: %w", peer.Process.ServerID, err)
			if m == capHoldGate {
				return err
			}
			errs = append(errs, err)
		}
	}
	if n == 0 {
		return ErrCapacityMode
	}
	return errors.Join(errs...)
}

func (n *Node) dispatchGateCapacity(src Peer, p packet) error {
	if src.Role != Game || n.cfg.Local.Role != Gate || !n.known[src] {
		return ErrDenied
	}
	if n.cfg.Capacity == nil {
		return ErrCapacityMode
	}
	var a capacityGateRequest
	if json.Unmarshal(p.meta, &a) != nil {
		return ErrWire
	}
	owner := Peer{FPS, a.Owner}
	if !n.known[owner] || a.Spec.Instance != owner.Process.Incarnation || a.Spec.Profile != n.cfg.Catalog.Profile() {
		return ErrDenied
	}
	switch p.op {
	case capHoldGate:
		if a.Overlap == nil || *a.Overlap != n.cfg.Capacity.Overlap {
			return ErrCapacityMode
		}
		return n.capReserve(src, owner, a.Spec)
	case capDropGate:
		return n.capRelease(src, owner, a.Spec)
	default:
		return ErrDenied
	}
}

func (n *Node) capacityAdmits(g managed.Grant, owner gateway.ProcessIdentity) bool {
	return n.cfg.Capacity == nil || n.capAllows(Peer{Game, g.Binding.Game}, Peer{FPS, owner}, g)
}
