package main

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
	"google.golang.org/protobuf/encoding/protowire"
)

func TestServerFrozenTickets(t *testing.T) {
	cfg := benchConfig{Players: 100, Identities: map[string]gateway.ProcessIdentity{"game": {ServerID: 21}}}
	for i := range cfg.Players {
		cfg.Tickets = append(cfg.Tickets, fmt.Sprintf("test-seat-%d", i+1))
	}
	a, err := serverAuth(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for i, ticket := range cfg.Tickets {
		p, e := a.Authenticate(t.Context(), ticket, nil)
		if e != nil || p.PlayerID != int64(i+1) || !p.Authenticated() || p.ServerID != 21 {
			t.Fatalf("seat %d: %+v %v", i+1, p, e)
		}
	}
	if _, err := a.Authenticate(t.Context(), "unknown", nil); !errors.Is(err, gateway.ErrUnauthenticated) {
		t.Fatal(err)
	}
	cfg.Tickets[99] = cfg.Tickets[0]
	if _, err := serverAuth(cfg); err == nil {
		t.Fatal("duplicate ticket accepted")
	}
}

func TestServerAccessPinsRoomEpochRoundProfile(t *testing.T) {
	makeRequest := func(room, epoch, round uint64, profile string) []byte {
		var b []byte
		for i, v := range []uint64{room, epoch, round} {
			b = protowire.AppendVarint(protowire.AppendTag(b, protowire.Number(i+1), protowire.VarintType), v)
		}
		return protowire.AppendString(protowire.AppendTag(b, 4, protowire.BytesType), profile)
	}
	valid := makeRequest(serverRoomID, serverSeatEpoch, serverRound, "profile")
	withReplace := protowire.AppendString(protowire.AppendTag(append([]byte(nil), valid...), 5, protowire.BytesType), "admission")
	if r, e := serverAccessBody(withReplace, "profile"); e != nil || r != "admission" {
		t.Fatal(r, e)
	}
	for _, bad := range [][]byte{nil, makeRequest(1, 1, 1, "profile"), makeRequest(serverRoomID, 2, 1, "profile"), makeRequest(serverRoomID, 1, 2, "profile"), makeRequest(serverRoomID, 1, 1, "other"), append(valid, 0x8, 1), valid[:len(valid)-1]} {
		if _, e := serverAccessBody(bad, "profile"); !errors.Is(e, gateway.ErrInvalidRequest) {
			t.Fatal("invalid room access accepted")
		}
	}
}

func TestServerProbesReturnOriginalFailureAndDetectFallback(t *testing.T) {
	cat, e := sessroute.Freeze(sessroute.DefaultIDs(), 256<<10, serverAccessID)
	if e != nil {
		t.Fatal(e)
	}
	cfg := benchConfig{s: &benchState{catalog: cat}}
	probe := new(serverGateProbe)
	count := 0
	opts := &gateway.RouteOptions{Catalog: cat, Forward: func(context.Context, gateway.RouteGrant, uint32, []byte) error { count++; return fpsroute.ErrBusy }}
	probe.wrap(cfg, opts)
	err := opts.Forward(t.Context(), gateway.RouteGrant{}, cat.IDs().FPSInput, nil)
	if err != fpsroute.ErrBusy || count != 1 || probe.input.calls.Load() != 1 || probe.forward.peak.Load() != 1 || probe.forward.active.Load() != 0 || probe.failures.snapshot()["input: "+fpsroute.ErrBusy.Error()] != 1 {
		t.Fatalf("incorrect wrapper behavior: %v %+v", err, probe.input.snapshot())
	}
	r := serverRoom{cat: cat}
	for _, id := range []uint32{cat.IDs().FPSInput, cat.IDs().FPSStreamReady, cat.IDs().RouteReuseFenceAck, 123} {
		if _, err := r.dispatch(t.Context(), nil, id, 1, wire.PayloadProtobuf, nil); !errors.Is(err, gateway.ErrInvalidRequest) {
			t.Fatal(err)
		}
	}
	if r.routed.Load() != 2 || r.control.Load() != 1 || r.other.Load() != 1 || r.access.Load() != 0 {
		t.Fatal("incorrect fixed-dispatch counts")
	}
}
