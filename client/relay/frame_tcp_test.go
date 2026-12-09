package relay_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	relaysvc "github.com/tjbdwanghaibo/roost-core/service/relay"
)

// Real HTTP discovery/admission and loopback TCP; the testPeer substitutes the external directory,
// account service and broker, not the relay or its session ledger. No simulated receipts.
func TestFC1GoSDKRealTCP(t *testing.T) {
	for _, profile := range []relay.DeliveryPolicy{relay.DeliveryLegacy, relay.DeliverySession} {
		name := "ordinary"
		if profile != "" {
			name = string(profile)
		}
		t.Run(name, func(t *testing.T) {
			const input = 210
			const strict, pose = 305, 306
			const stream = "score"
			const policy = "clock-30"
			framePolicy := wire.FrameClockPolicy{Hz: 30, Inputs: []uint32{input}}
			cfg := peerConfig{Rule: &lobby.GameRule{MaxMembers: 4, FramePolicies: map[string]string{"duel": policy}}, Relay: relaysvc.Config{FramePolicies: map[string]wire.FrameClockPolicy{policy: framePolicy}, HostIdleTimeout: 15 * time.Second}}
			if profile != "" {
				cfg.FrameSessionPairs = map[string][]string{policy: {"play"}}
				cfg.Rule.Modes = map[string]lobby.ModeRule{"duel": {Delivery: "session", Policy: "play"}}
				cfg.Relay.DeliveryPolicies = map[string]map[uint32]uint32{"play": {strict: 1 << wire.DeliveryEvent, pose: 1<<wire.DeliveryLatest | 1<<wire.DeliveryDelta}}
			}
			peer, e := startTestPeer(cfg)
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if e := peer.Close(ctx); e != nil {
					t.Error(e)
				}
			})
			type seat struct {
				c     *relay.Client
				lobby *relay.Lobby
				begun chan relay.FrameBegin
				cuts  chan relay.FrameCut
				keys  chan relay.FrameCheckpoint
				w     relay.Welcome
			}
			newSeat := func(account string) *seat {
				l := relay.NewLobby(peer.LobbyURL, relay.StaticGameToken(peer.IssueGameToken(account, game)), nil)
				s := &seat{lobby: l, c: relay.NewClient(l, relay.Options{Game: game, FramePolicy: policy, FrameHz: 30, FrameDigest: framePolicy.Digest(), Delivery: profile, MaxPayloadBytes: 64 << 10}), begun: make(chan relay.FrameBegin, 4), cuts: make(chan relay.FrameCut, 4), keys: make(chan relay.FrameCheckpoint, 4)}
				s.c.OnFrameBegin(func(b relay.FrameBegin) { s.begun <- b })
				s.c.OnFrameCut(func(v relay.FrameCut) {
					if len(v.Inputs) > 0 {
						s.cuts <- v
					}
				})
				s.c.OnFrameCheckpoint(func(k relay.FrameCheckpoint) { s.keys <- k })
				t.Cleanup(func() { _ = s.c.Close(); <-s.c.Done() })
				return s
			}
			ctx := t.Context()
			host, guest := newSeat("host"), newSeat("guest")
			committed, ack := make(chan wire.DeliveryMeta, 8), make(chan wire.DeliveryMeta, 8)
			attempt := make(chan wire.DeliveryMessage, 16)
			states := make(chan wire.DeliveryMessage, 8)
			var accept atomic.Bool
			host.c.OnDelivery(func(_ *relay.Delivery, m wire.DeliveryMessage) bool {
				if m.Kind == wire.DeliveryReceipt && m.Meta.Code == "committed" {
					committed <- m.Meta
				}
				return false
			})
			guest.c.OnDelivery(func(_ *relay.Delivery, m wire.DeliveryMessage) bool {
				if m.Kind == wire.DeliveryLatest || m.Kind == wire.DeliveryDelta {
					states <- m
					return true
				}
				if m.Kind == wire.DeliveryEvent {
					applied := accept.Load()
					attempt <- m
					return applied
				}
				if m.Kind == wire.DeliveryReceipt && m.Meta.Code == "applied" {
					ack <- m.Meta
				}
				return false
			})
			ticket, e := host.lobby.CreateRoom(ctx, relay.CreateRoomRequest{Game: game, Mode: "duel", MaxMembers: 4, Transport: relay.TransportTCP, Delivery: profile, FramePolicy: policy})
			if e != nil {
				t.Fatal(e)
			}
			if !strings.HasPrefix(ticket.Token, "rt3.") || ticket.FrameDigest != framePolicy.Digest() {
				t.Fatal("incorrect FC1 discovery")
			}
			host.w, e = host.c.Connect(ctx, ticket)
			if e != nil {
				t.Fatal(e)
			}
			hb := recv(t, host.begun, "host Begin")
			j, e := guest.lobby.JoinRoom(ctx, ticket.Room.ID, relay.JoinRoomRequest{Game: game, Transport: relay.TransportTCP, Delivery: profile, FramePolicy: policy})
			if e != nil {
				t.Fatal(e)
			}
			guest.w, e = guest.c.Connect(ctx, j)
			if e != nil {
				t.Fatal(e)
			}
			gb := recv(t, guest.begun, "guest Begin")
			if hb.Timeline != gb.Timeline || gb.Hz != 30 || hb.NextOwnSeq != 1 || gb.NextOwnSeq != 1 {
				t.Fatal(hb, gb)
			}
			seq, e := guest.c.SubmitFrameInput(input, []byte("turn"))
			if e != nil {
				t.Fatal(e)
			}
			hc, gc := recv(t, host.cuts, "host Cut"), recv(t, guest.cuts, "guest Cut")
			if hc.Frame != gc.Frame || hc.Timeline != hb.Timeline || len(gc.Inputs) != 1 || gc.Inputs[0].Seq != seq || gc.Inputs[0].Slot != guest.w.Slot || gc.Inputs[0].MsgID != input || string(gc.Inputs[0].Body) != "turn" {
				t.Fatal(hc, gc)
			}
			if e := host.c.SendFrameCheckpoint(hb.Timeline, hc.Frame, []byte("world")); e != nil {
				t.Fatal(e)
			}
			k := recv(t, guest.keys, "guest calibration")
			if k.ReceivedThrough < k.Frame || k.Frame != hc.Frame || string(k.Body) != "world" {
				t.Fatal(k)
			}
			if profile == "" {
				if _, e := guest.c.Delivery(); !errors.Is(e, relay.ErrDeliveryMode) {
					t.Fatal(e)
				}
				return
			}
			d, e := host.c.Delivery()
			if e != nil {
				t.Fatal(e)
			}
			g, e := guest.c.Delivery()
			if e != nil {
				t.Fatal(e)
			}
			if g.Generation() != 1 || g.Incarnation() != j.Incarnation || j.Incarnation == "" {
				t.Fatal("unbound session")
			}
			if e := guest.c.SendGame(0, strict, nil); !errors.Is(e, relay.ErrDeliveryMode) {
				t.Fatal(e)
			}
			if e := guest.c.SendRoom(0, strict, nil); !errors.Is(e, relay.ErrDeliveryMode) {
				t.Fatal(e)
			}
			if e := guest.c.SendControl(wire.RelayOpDeliveryUp, 0, nil); !errors.Is(e, relay.ErrDeliveryMode) {
				t.Fatal(e)
			}
			if e := g.Ready(k.Frame); !errors.Is(e, relay.ErrDeliveryNotReady) {
				t.Fatalf("FC checkpoint cannot satisfy DL1 readiness: %v", e)
			}
			if e := g.Applied(stream); e == nil {
				t.Fatal("FC checkpoint permitted ACK without applying any DL1 event")
			}
			if e := d.CommitEvent(wire.DeliveryMeta{Msg: strict, Request: "point-1", Stream: stream, Target: guest.w.Slot}, []byte("+1")); e != nil {
				t.Fatal(e)
			}
			m := recv(t, committed, "actual commit receipt")
			if m.Cursor != 1 || m.Request != "point-1" {
				t.Fatal(m)
			}
			ev := recv(t, attempt, "declined strict event")
			if ev.Meta.Cursor != 1 || string(ev.Body) != "+1" {
				t.Fatal(ev)
			}
			if n := guest.c.DeliveryProgress().Applied[stream]; n != 0 {
				t.Fatalf("declined event advanced cursor to %d", n)
			}
			if e := g.Applied(stream); e == nil {
				t.Fatal("declined event permitted ACK")
			}
			// An FC Cut after the application declined DL1 also cannot apply it or acknowledge it.
			if _, e := guest.c.SubmitFrameInput(input, []byte("again")); e != nil {
				t.Fatal(e)
			}
			_ = recv(t, guest.cuts, "subsequent frame cut")
			if n := guest.c.DeliveryProgress().Applied[stream]; n != 0 {
				t.Fatal(n)
			}
			none(t, ack, "unearned ACK receipt")
			accept.Store(true)
			if e := g.Resume(stream); e != nil {
				t.Fatal(e)
			}
			a := recv(t, ack, "actual ACK receipt after accepting DL1 replay")
			if a.Stream != stream || a.Cursor != 1 || guest.c.DeliveryProgress().Applied[stream] != 1 {
				t.Fatal(a, guest.c.DeliveryProgress())
			}
			// State still goes through DL1 and depends on the applied strict cursor and matching base.
			x := wire.DeliveryMeta{Msg: pose, Stream: stream, After: 1, Target: guest.w.Slot, Key: "ball", Version: 7}
			if e := d.PublishLatest(x, []byte("position")); e != nil {
				t.Fatal(e)
			}
			if m := recv(t, states, "DL1 full state"); m.Kind != wire.DeliveryLatest || m.Meta.Version != 7 || string(m.Body) != "position" {
				t.Fatal(m)
			}
			x.Base, x.Version = 7, 8
			if e := d.PublishDelta(x, []byte("move")); e != nil {
				t.Fatal(e)
			}
			if m := recv(t, states, "DL1 delta"); m.Kind != wire.DeliveryDelta || m.Meta.Base != 7 || m.Meta.Version != 8 || string(m.Body) != "move" {
				t.Fatal(m)
			}
		})
	}
}
