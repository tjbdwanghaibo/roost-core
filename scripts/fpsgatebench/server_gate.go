package main

import (
	"context"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
	gatewiring "github.com/tjbdwanghaibo/roost-core/wiring/gate"
)

type serverGateProbe struct {
	*gateway.Gate
	forward, ready, input, other, deliver, windowForward serverCalls
	failures                                             serverFailures
}

func (p *serverGateProbe) wrap(cfg benchConfig, o *gateway.RouteOptions) {
	ids := o.Catalog.IDs()
	next := o.Forward
	o.Forward = func(ctx context.Context, g gateway.RouteGrant, id uint32, b []byte) error {
		counter, label := &p.other, "other"
		switch id {
		case ids.FPSInput:
			counter, label = &p.input, "input"
		case ids.FPSStreamReady:
			counter, label = &p.ready, "ready"
		}
		start, end := cfg.Window()
		inWindow := false
		if end != 0 {
			stamp := time.Now().UnixNano()
			inWindow = start <= stamp && stamp < end
		}
		p.forward.enter()
		counter.enter()
		if inWindow {
			p.windowForward.enter()
		}
		err := next(ctx, g, id, b)
		if inWindow {
			p.windowForward.leave(err)
		}
		counter.leave(err)
		p.forward.leave(err)
		p.failures.add(label, err)
		return err
	}
}
func (p *serverGateProbe) DeliverRoute(ctx context.Context, src gateway.RoutePeer, frame gateway.RouteFrame) error {
	p.deliver.enter()
	err := p.Gate.DeliverRoute(ctx, src, frame)
	p.deliver.leave(err)
	p.failures.add("deliver_frame", err)
	return err
}

func runGate(ctx context.Context, cfg benchConfig) (ret error) {
	p := new(serverGateProbe)
	result := map[string]any{}
	defer func() {
		result["forward"] = p.forward.snapshot()
		result["ready"] = p.ready.snapshot()
		result["input"] = p.input.snapshot()
		result["other"] = p.other.snapshot()
		result["forwardStartedInWindow"] = p.windowForward.snapshot()
		result["deliverFrame"] = p.deliver.snapshot()
		result["failures"] = p.failures.snapshot()
		result["channelCounters"] = serverChannelCounters("gate")
		serverResult(cfg, "gate-result.json", result, &ret)
	}()
	ch := gateway.DefaultConfig()
	tcpcfg := gateway.DefaultTCPConfig()
	tcpcfg.Addr = "127.0.0.1:0"
	tcpcfg.MaxConnectionsPerIP = max(tcpcfg.MaxConnectionsPerIP, cfg.Players*cfg.roomCount())
	if cfg.GateCapacityRooms > 0 {
		seats := cfg.GateCapacityRooms * cfg.Players
		ch.ForwardWorkers = max(ch.ForwardWorkers, 2*seats)
		bytes := int64(4 * seats * ((256 << 10) + 23))
		ch.Outbound.ResidentBytes = max(ch.Outbound.ResidentBytes, bytes)
		tcpcfg.OutboundResidentBytes = max(tcpcfg.OutboundResidentBytes, bytes)
		tcpcfg.MaxPayloadBytes = max(tcpcfg.MaxPayloadBytes, (1<<20)+128)
	}
	result["actualLimits"] = map[string]any{"forwardWorkers": ch.ForwardWorkers, "routeForwardHalf": ch.ForwardWorkers / 2, "gateResidentBytes": ch.Outbound.ResidentBytes, "gatePerSessionBytes": ch.Outbound.PerSessionBytes, "tcpResidentBytes": tcpcfg.OutboundResidentBytes, "tcpMaxPayloadBytes": tcpcfg.MaxPayloadBytes, "tcpMaxConnectionsPerIP": tcpcfg.MaxConnectionsPerIP}
	auth, err := serverAuth(cfg)
	if err != nil {
		return err
	}
	if err = cfg.Catalog().CheckPayloadBudget(ch.MaxPayloadBytes); err != nil {
		return fmt.Errorf("default Gate payload budget %d: %w", ch.MaxPayloadBytes, err)
	}
	raw, closeRaw, err := serverRaw(cfg, fpsroute.Gate, ch)
	if err != nil {
		return err
	}
	defer closeRaw()
	node, closeNATS, err := cfg.Node(fpsroute.Gate)
	if err != nil {
		return fmt.Errorf("Gate fabric: %w", err)
	}
	defer closeNATS()
	opts := node.RouteOptions()
	p.wrap(cfg, opts)
	gameID := cfg.Peer(fpsroute.Game)
	p.Gate, err = gateway.NewGate(ch, cfg.Peer(fpsroute.Gate), gateway.GateDependencies{Client: raw, QueueFactory: gatewiring.AsyncQueueFactory, Ready: func() bool { return true }, Matches: serverPeers(cfg), Routes: opts, ResolveGame: func(_ context.Context, sid int32) (gateway.ProcessIdentity, error) {
		if sid != gameID.ServerID {
			return gateway.ProcessIdentity{}, gateway.ErrBindingStale
		}
		return gameID, nil
	}})
	if err != nil {
		return fmt.Errorf("Gate: %w", err)
	}
	defer serverStop("Gate stop", p.Gate.Stop, &ret)
	if err = p.Gate.Start(); err != nil {
		return err
	}
	defer serverStop("Gate node close", node.Close, &ret)
	tcp, err := gateway.NewTCPServer(tcpcfg, p.Gate.Forward, auth)
	if err != nil {
		return err
	}
	if err = tcp.ConnectHandshake(p.Gate); err != nil {
		return err
	}
	if err = node.Start(ctx, fpsroute.Handlers{Gate: p, PlayerTCP: tcp}); err != nil {
		return fmt.Errorf("Gate node start: %w", err)
	}
	if err = serverFlush(ctx, raw, ch.RequestTimeout); err != nil {
		return err
	}
	if err = tcp.Start(); err != nil {
		return err
	}
	defer serverStop("TCP stop", tcp.Stop, &ret)
	if err = cfg.Publish("gate.json", map[string]any{"addr": tcp.Addr().String()}); err != nil {
		return err
	}
	<-ctx.Done()
	result["atStop"] = p.Gate.Stats()
	return nil
}
