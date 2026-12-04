package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/robot/transport"
)

func dialBenchClient(ctx context.Context, o options, player int) (transport.Conn, *transport.Traffic, error) {
	if err := currentWorkload(o); err != nil {
		return nil, nil, err
	}
	if o.SDK == "native" {
		conn, err := dialNativeClient(ctx, o, player)
		return conn, nil, err
	}
	cfg := transport.Config{Type: transport.PlayerTCPType, Endpoint: net.JoinHostPort(o.Host, strconv.Itoa(o.Port)), DialTimeout: 5 * time.Second, MaxPayloadSize: 1 << 20}
	if o.Diagnostic && o.Mode == "tcp" {
		cfg.Traffic = &transport.Traffic{}
	}
	if o.Mode == "hybrid" {
		cfg.Type = transport.PlayerDualType
		cfg.Dual = transport.PlayerDualConfig{Mode: dualconn.Hybrid, ServerPublicKey: o.Key, Diagnostics: o.Diagnostic}
	}
	conn, err := transport.Dial(ctx, cfg)
	if err != nil {
		return nil, nil, err
	}
	if o.Mode == "hybrid" {
		source, ok := conn.(interface{ DualStats() (dualconn.Stats, bool) })
		if !ok {
			_ = conn.Close()
			return nil, nil, errors.New("missing negotiated KCP observation")
		}
		stats, ok := source.DualStats()
		if !ok || !negotiatedRD05(&stats) {
			_ = conn.Close()
			return nil, nil, errors.New("KCP Hybrid RD05 was not negotiated")
		}
	}
	stopOnCancel := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopOnCancel()
	timer := time.AfterFunc(5*time.Second, func() { _ = conn.Close() })
	err = conn.WritePackets([]*wire.Packet{transport.AuthPacket(fmt.Sprintf("%s:%d", o.Ticket, player))})
	if err == nil {
		var p *wire.Packet
		p, err = conn.ReadPacket()
		if err == nil && (p.MsgID != 0 || len(p.Payload) != 0) {
			err = errors.New("invalid auth response")
		}
	}
	timer.Stop()
	if err != nil {
		_ = conn.Close()
		return nil, nil, err
	}
	return conn, cfg.Traffic, nil
}

type nativeFailure struct {
	NativeSequence, OriginalSequence, Status uint32
}

type nativeClientReport struct {
	KCPArtifactSHA256                                          string `json:"kcp_artifact_sha256,omitempty"`
	Library, WriteSemantics, ReadSemantics                     string
	ABI, MaxRequests, MaxEvents, RequestTimeoutMS, HeartbeatMS uint32
	PollIntervalNS                                             int64
	Admitted, AdmissionRejected, Responses, Pushes, PollEvents uint64
	ReadyCount                                                 uint64
	Failures                                                   []nativeFailure
	PendingAtClose, CancelRequestedAtClose                     []uint32
}
