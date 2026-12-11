package fpsroom_test

import (
	"bytes"
	"context"
	"errors"
	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	"github.com/tjbdwanghaibo/roost-core/infra/base/goroutine"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"math"
	"net"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

const lanePath = "testdata/authority-lane/"

func laneConfig(t *testing.T, helper string) r.AuthorityMapConfig {
	t.Helper()
	read := func(name string) *bytes.Reader {
		b, e := os.ReadFile(lanePath + name)
		if e != nil {
			t.Fatal(e)
		}
		return bytes.NewReader(b)
	}
	c := r.AuthorityMapConfig{Collision: read("lane.navsource.json"), GateID: "lane-shutter", Players: []a.Vec3{{X: -17.4}, {X: 8}}, NPCs: []a.Vec3{{X: 3, Z: 4}}, Workers: navmanager.Options{QueryWorkers: 2, QueryQueue: 4, BuildWorkers: 2, BuildQueue: 2}}
	if helper == "" {
		c.StaticMesh = read("lane.navmesh.json")
	} else {
		c.RecastHelper = helper
	}
	return c
}
func loadLane(t *testing.T, helper string) *r.AuthorityMap {
	t.Helper()
	m, e := r.LoadAuthorityMap(t.Context(), laneConfig(t, helper))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(m.Close)
	return m
}
func baseConfig(m *r.AuthorityMap) r.AuthorityConfig {
	return r.AuthorityConfig{Level: m.Level, Navigation: m.Navigation, Epoch: 9007, Tokens: map[string]uint64{"lane-one": 1, "lane-two": 2}, AllowSprint: true}
}

func TestAuthorityImportAndSeatOwnership(t *testing.T) {
	m := loadLane(t, "")
	p, n := m.Level.Roster()
	if p != 2 || n != 1 || m.Navigation.Pin().Mesh().Info().Polygons != 2 {
		t.Fatal("loaded wrong level or roster", p, n)
	}
	if _, e := m.TryGateMesh(t.Context(), m.Navigation.Pin(), false); e == nil {
		t.Fatal("a static export is not a tile cache")
	}
	cfg := baseConfig(m)
	if _, e := r.NewAuthority(cfg); e != nil {
		t.Fatal(e)
	}
	cfg.Tokens = map[string]uint64{"npc": 3}
	if _, e := r.NewAuthority(cfg); e == nil {
		t.Fatal("issued player control of a server NPC")
	}
	for _, change := range []func(*r.AuthorityMapConfig){func(c *r.AuthorityMapConfig) { c.RecastHelper = "unused" }, func(c *r.AuthorityMapConfig) { c.StaticMesh = nil }, func(c *r.AuthorityMapConfig) { c.StaticMesh = bytes.NewBufferString("{}") }, func(c *r.AuthorityMapConfig) { c.GateID = "wrong-door" }} {
		c := laneConfig(t, "")
		change(&c)
		if v, e := r.LoadAuthorityMap(t.Context(), c); e == nil {
			v.Close()
			t.Fatal("accepted incomplete or invalid assets")
		}
	}
	c := laneConfig(t, "")
	c.Players[0].X = -19.2
	bad, e := r.LoadAuthorityMap(t.Context(), c)
	if e != nil {
		t.Fatal(e)
	}
	defer bad.Close()
	if _, e = r.NewAuthority(baseConfig(bad)); e == nil {
		t.Fatal("accepted an off-mesh spawn on perfectly good physical floor")
	}
}

// Use the public profile only. The custom two-player map's static navigation
// is deliberately narrower than collision: moving over -18 is invalid even
// though there is still solid floor. Shot occlusion uses the physical shutter.
func TestAuthoritySecondMapTCP(t *testing.T) {
	m := loadLane(t, "")
	cfg := baseConfig(m)
	start := make(chan struct{})
	cfg.Start = start
	var open atomic.Bool
	cfg.Before = func(_ uint64, w *a.World, _ *navmanager.Snapshot) {
		if open.Load() {
			w.SetImportedGate(false)
		}
	}
	host, e := r.NewAuthority(cfg)
	if e != nil {
		t.Fatal(e)
	}
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	pool := goroutine.NewTaskPool(&goroutine.TaskPoolConfig{WorkerCount: 1, MaxTaskCount: 1})
	pool.Start()
	done := make(chan error, 1)
	if e = pool.SubmitFunc(0, "authority-lane-serve", func() error { done <- host.Serve(ctx, l); return nil }); e != nil {
		t.Fatal(e)
	}
	defer func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(3 * time.Second):
			t.Error("room did not drain")
		}
		if e := pool.ShutdownWithTimeout(3 * time.Second); e != nil {
			t.Error(e)
		}
	}()
	dial := func(key string) *r.Client {
		t.Helper()
		p, e := r.DialWithShots(ctx, l.Addr().String(), key)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	s := dial("lane-one")
	defer s.Close()
	other := dial("lane-two")
	defer other.Close()
	close(start)
	frame := func(c *r.Client) r.Update {
		t.Helper()
		u, e := c.Read()
		if e != nil {
			t.Fatal(e)
		}
		if u.Epoch != cfg.Epoch || u.Tick%2 != 0 || u.Objects[c.Welcome().Seat].SourceTick != u.Tick {
			t.Fatal("bad seat baseline/frame", u.Tick)
		}
		return u
	}
	until := func(c *r.Client, limit int, test func(r.Update) bool) r.Update {
		t.Helper()
		for range limit {
			u := frame(c)
			if test(u) {
				return u
			}
		}
		t.Fatal("expected outcome not observed on the real socket")
		return r.Update{}
	}
	send := func(in a.Input) {
		t.Helper()
		if e := s.Send(in); e != nil {
			t.Fatal(e)
		}
	}
	first := frame(s)
	if len(first.Objects) != 4 || math.Abs(first.Objects[1].Pos.X+17.4) > .001 {
		t.Fatal("wrong initial map or roster", first.Objects)
	}
	send(a.Input{Seq: 1, MoveX: -1, Sprint: true})
	var stopped bool
	for i := 0; i < 14; i++ {
		me := frame(s).Objects[1]
		if me.Pos.Y != 0 || me.Pos.X < -18.001 || me.HP != 100 {
			t.Fatal("invalid on-wire foot", me)
		}
		stopped = stopped || (me.Pos.X < -17.75 && me.Vel.X == 0)
	}
	if !stopped {
		t.Fatal("never reached a legal edge stop")
	}
	send(a.Input{Seq: 2, Action: "fire", Aim: a.Vec3{X: 1}})
	blocked := until(s, 10, func(u r.Update) bool {
		for _, v := range u.Shots {
			if v.Seq == 2 && v.Actor == 1 && v.Kind == a.ShotFire {
				return v.End.X < 0 && math.Abs(v.End.X+.5) < .002 && u.Objects[2].HP == 100
			}
		}
		return false
	})
	for i := 0; i < 4; i++ {
		frame(s)
	}
	open.Store(true)
	until(s, 12, func(u r.Update) bool { return u.Objects[a.ImportedGateID].Flags&1 != 0 })
	send(a.Input{Seq: 3, Action: "fire", Aim: a.Vec3{X: 1}})
	hit := func(seq uint32, hp int16) func(r.Update) bool {
		return func(u r.Update) bool {
			for _, v := range u.Events {
				if v.Kind == "hit" && v.Actor == 1 && v.Target == 2 && v.Seq == seq && u.Objects[2].HP == hp {
					return true
				}
			}
			return false
		}
	}
	shot := until(s, 12, hit(3, 80))
	_ = until(other, 100, hit(3, 80))
	for i := 0; i < 4; i++ {
		frame(s)
	}
	send(a.Input{Seq: 4, Action: "bolt", Aim: a.Vec3{X: 1}})
	launch := until(s, 12, func(u r.Update) bool {
		for _, sh := range u.Shots {
			if sh.Actor == 1 && sh.Seq == 4 && sh.Kind == a.ShotBolt && u.Objects[2].HP == 80 {
				return true
			}
		}
		return false
	})
	impact := until(s, 18, hit(4, 60))
	if impact.Tick <= launch.Tick {
		t.Fatal("flight resolved as a hitscan")
	}
	s.Close()
	deadline := time.Now().Add(time.Second)
	for host.Connected() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	again := dial("lane-one")
	defer again.Close()
	if again.Welcome().LastAcceptedSeq != 4 {
		t.Fatal("reconnect lost accepted watermark", again.Welcome())
	}
	u := frame(again)
	if u.Objects[2].HP != 60 || u.Objects[1].Vel != (a.Vec3{}) {
		t.Fatal("wrong respawn/replayed command after reconnect", u.Objects)
	}
	t.Logf("epoch %d: 2 player slots + 1 NPC; edge stop; closed gate at tick %d, hit at %d, bolt launch/impact %d/%d, reconnect seq=4", cfg.Epoch, blocked.Tick, shot.Tick, launch.Tick, impact.Tick)
}

func TestAuthorityCancelledMapLoad(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.LoadAuthorityMap(ctx, laneConfig(t, "")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel not honored: %v", err)
	}
}
