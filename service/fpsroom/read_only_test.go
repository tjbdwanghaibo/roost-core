package fpsroom

import (
	"context"
	"io"
	"maps"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

func fanConfig() Config {
	cfg := config()
	cfg.Scenario.Players = 2
	cfg.Tokens = map[string]uint64{"a": 1, "b": 2, "a1": 103, "a2": 104, "b1": 122}
	cfg.ReadOnlyViews = map[uint64]uint64{103: 1, 104: 1, 122: 2}
	cfg.Telemetry = &Telemetry{PerLink: true, FirstGroupLastSeat: 2}
	cfg.Start = make(chan struct{})
	return cfg
}

func TestReadOnlyAuthorization(t *testing.T) {
	for name, alter := range map[string]func(*Config){
		"live player":        func(c *Config) { c.Scenario.Players = 103 },
		"unconfigured ID":    func(c *Config) { delete(c.ReadOnlyViews, 103) },
		"missing token":      func(c *Config) { delete(c.Tokens, "a1") },
		"duplicate token ID": func(c *Config) { c.Tokens["alias"] = 103 },
		"missing view":       func(c *Config) { c.Scenario.Players = 1; delete(c.Tokens, "b") },
		"non-observer view":  func(c *Config) { c.Scenario.Players = 3; c.ReadOnlyViews[103] = 3 },
		"zero view":          func(c *Config) { c.ReadOnlyViews[103] = 0 },
		"low ID":             func(c *Config) { c.Tokens["low"] = 102; c.ReadOnlyViews[102] = 1 },
		"high ID":            func(c *Config) { c.Tokens["high"] = 201; c.ReadOnlyViews[201] = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := fanConfig()
			alter(&cfg)
			if _, err := New(cfg); err == nil {
				t.Fatal("unexpectedly accepted invalid authorization")
			}
		})
	}
	cfg := fanConfig()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	clear(cfg.ReadOnlyViews)
	clear(cfg.Tokens)
	if s.cfg.ReadOnlyViews[103] != 1 || s.cfg.Tokens["a1"] != 103 {
		t.Fatal("caller can mutate the live authorization tables")
	}
}

// Gate the ordinary owner clock so that actual per-socket writes and inputs can
// be reconciled exactly, without racing an arbitrary number of extra ticks.
// All clients have completed admission before this function steps the world.
func fanStep(t *testing.T, f fixture) {
	t.Helper()
	f.drain()
	snap, shots := f.world.StepWithShots()
	var idx *fpsrep.Index
	if snap.Tick%2 == 0 {
		var err error
		idx, err = fpsrep.Build(snap)
		if err != nil {
			t.Fatal(err)
		}
	}
	f.publishStep(snap.Events, time.Now().UnixNano(), idx, shots, snap.Entities)
}

func TestReadOnlyFanoutAndLinkTotals(t *testing.T) {
	cfg := fanConfig()
	f := runRoom(t, cfg, false)
	var clients []*Client
	for _, tok := range []string{"a", "b", "a1", "a2", "b1"} {
		c, err := DialWithShots(f.ctx, f.addr, tok)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		clients = append(clients, c)
	}
	ids := []uint64{1, 2, 103, 104, 122}
	views := []uint64{1, 2, 1, 1, 2}
	sample := f.LinkTotals(make([]LinkTotals, 0, len(ids)))
	if len(sample) != len(ids) {
		t.Fatal(sample)
	}
	for i, row := range sample {
		if row != (LinkTotals{ID: ids[i], View: views[i]}) || clients[i].Welcome().Seat != views[i] {
			t.Fatalf("initial row or welcome mismatch: row=%+v welcome=%+v", row, clients[i].Welcome())
		}
	}
	if err := clients[0].Send(fpsarena.Input{Seq: 1, Action: "fire", Aim: fpsarena.Vec3{X: 1}}); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return len(f.active[1].in) == 1
	})
	// A non-player entity ID can be an event target. Even matching the link ID
	// itself, rather than the anchor, must never grant a private receipt.
	f.publishStep([]fpsarena.Event{{Kind: "hit", Tick: 1, Actor: 400, Target: 103, Seq: 1}}, 1, nil, nil, nil)
	bytes := make([]uint64, len(ids))
	for tick := uint64(2); tick <= 4; tick += 2 {
		fanStep(t, f)
		fanStep(t, f)
		var anchors [2]Update
		for i, c := range clients {
			u := read(t, c)
			bytes[i] += uint64(u.WireBytes)
			if u.Tick != tick {
				t.Fatal(u.Tick)
			}
			if i < 2 {
				anchors[i] = u
				if tick == 2 && (len(u.Events) != 1 || u.Events[0].Kind != "hit" || len(u.Shots) != 1) {
					t.Fatalf("player lost ordinary data: events=%+v shots=%+v", u.Events, u.Shots)
				}
			} else {
				a := anchors[views[i]-1]
				if u.Epoch != a.Epoch || u.SourceUnixNano != a.SourceUnixNano || !maps.Equal(u.Objects, a.Objects) || !slices.Equal(u.Shots, a.Shots) || len(u.Events) != 0 {
					t.Fatalf("tick %d observer %d diverged from view %d or received private events", tick, ids[i], views[i])
				}
			}
		}
	}
	// TCP Read on the client can finish before the server's Write returns.
	await(t, func() bool {
		sample = f.LinkTotals(sample)
		for i, v := range sample {
			if v.WriteBytes != bytes[i] {
				return false
			}
		}
		return true
	})
	var enc uint64
	for i, v := range sample {
		var up uint64
		if i == 0 {
			up = 5 + inputSize
		}
		if v.ReadBytes != up || v.EncodeNS == 0 || v.FramesEncoded != 2 || v.Queue != 0 {
			t.Fatalf("wrong per-link counters: %+v", v)
		}
		enc += v.EncodeNS
	}
	g := f.TransportTotals()
	if g.FirstBytes != bytes[0]+bytes[1] || g.OtherBytes != bytes[2]+bytes[3]+bytes[4] || g.EncodeNS != enc || g.FramesEncoded != 10 {
		t.Fatalf("group totals not reconciled: %+v", g)
	}
}

func TestReadOnlyControlAndReconnectPreserveAnchorRoute(t *testing.T) {
	cfg := fanConfig()
	cfg.Scenario.TraversalCourse = true
	f := runRoom(t, cfg, false)
	a := f.dial(t, "a")
	copy := f.dial(t, "a1")
	if c, err := Dial(f.ctx, f.addr, "a1"); err == nil {
		c.Close()
		t.Fatal("duplicate observer credential admitted")
	}
	if err := a.Send(fpsarena.Input{Seq: 4, Navigate: true, GoalX: 7, GoalZ: -5}); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.active[1].in) == 1 })
	for tick := 2; ; tick += 2 {
		fanStep(t, f)
		fanStep(t, f)
		u := read(t, a)
		v := read(t, copy)
		if !maps.Equal(u.Objects, v.Objects) {
			t.Fatal("initial legacy observer baseline differs")
		}
		if u.Objects[1].Flags&fpsarena.PlayerNavFollowing != 0 {
			break
		}
		if tick >= 60 {
			t.Fatal("anchor did not start traversal")
		}
	}
	// Control from an observer closes only that observer; no input enters the world.
	if err := copy.Send(fpsarena.Input{Seq: 5, MoveZ: 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := copy.Read(); err == nil {
		t.Fatal("observer control stream remained open")
	}
	gone := func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.active[103] == nil }
	await(t, gone)
	prior := f.LinkTotals(nil)[2]
	if prior.ReadBytes != inputSize+5 || prior.WriteBytes == 0 || prior.Queue != 0 {
		t.Fatal(prior)
	}
	fragment := f.dial(t, "a1")
	if fragment.Welcome().LastAcceptedSeq != 0 {
		t.Fatal("observer saw anchor's private input watermark")
	}
	b, err := inputFrame(fpsarena.Input{Seq: 6})
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAll(fragment.conn, b[:9]); err != nil {
		t.Fatal(err)
	}
	// Must count even before the partial input completes or the socket closes.
	await(t, func() bool { return f.LinkTotals(nil)[2].ReadBytes == prior.ReadBytes+9 })
	fragment.Close()
	await(t, gone)
	replacement := f.dial(t, "a1")
	fanStep(t, f)
	fanStep(t, f)
	u, v := read(t, a), read(t, replacement)
	if !maps.Equal(u.Objects, v.Objects) || u.Tick != v.Tick || u.Objects[1].Flags&fpsarena.PlayerNavFollowing == 0 || len(v.Events) != 0 || f.world.LastAcceptedSeq(1) != 4 || f.RejectedInputs() != 0 {
		t.Fatalf("observer reconnect impacted authoritative traversal, input, or baseline: tick=%d player=%+v", u.Tick, u.Objects[1])
	}
	await(t, func() bool {
		now := f.LinkTotals(nil)[2]
		return now.ReadBytes == prior.ReadBytes+9 && now.WriteBytes == prior.WriteBytes+uint64(v.WireBytes) && now.FramesEncoded == prior.FramesEncoded+1 && now.EncodeNS >= prior.EncodeNS
	})
}

// Stop the writer mid-frame after the reader has accepted exactly seven bytes.
// The encoder finished once for this link, not for the sibling with the same view.
func TestPerLinkPartialWrite(t *testing.T) {
	cfg := fanConfig()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := fpsrep.Build(s.world.Step())
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &peer{id: 103, view: 1, link: &s.links[2], ctx: ctx, out: make(chan publication, 1)}
	p.out <- publication{index: idx, source: 1}
	done := make(chan struct{})
	go func() { defer close(done); s.writePeer(a, p) }()
	if err := b.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(b, make([]byte, 7)); err != nil {
		t.Fatal(err)
	}
	b.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("writer did not stop on partial update")
	}
	rows := s.LinkTotals(nil)
	if rows[2].WriteBytes != 7 || rows[2].FramesEncoded != 1 || rows[2].EncodeNS == 0 || rows[3] != (LinkTotals{ID: 104, View: 1}) || s.TransportTotals().OtherBytes != 7 {
		t.Fatalf("partial result not attributed only to the writer: %+v", rows)
	}
}

func TestPerLinkQueueAndSamplerReuse(t *testing.T) {
	cfg := fanConfig()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := &peer{id: 104, view: 1, ctx: context.Background(), out: make(chan publication, s.cfg.QueueDepth)}
	s.active[p.id] = p
	for range cap(p.out) {
		p.out <- publication{}
	}
	dst := make([]LinkTotals, 0, len(s.ids))
	if alloc := testing.AllocsPerRun(20, func() { dst = s.LinkTotals(dst) }); alloc != 0 {
		t.Fatalf("sampling into reserved buffer allocated %.0f times", alloc)
	}
	if dst[3].ID != 104 || dst[3].Queue != s.cfg.QueueDepth || dst[2].Queue != 0 {
		t.Fatal(dst)
	}
	<-p.out
	if s.LinkTotals(dst)[3].Queue != s.cfg.QueueDepth-1 {
		t.Fatal("queue gauge included an in-progress frame")
	}
	for _, telemetry := range []*Telemetry{nil, {}} {
		cfg.Telemetry = telemetry
		off, err := New(cfg)
		if err != nil || off.links != nil || len(off.LinkTotals(dst)) != 0 {
			t.Fatalf("per-link counters allocated or returned while disabled: %v", err)
		}
	}
}
