package main

import (
	"bytes"
	"encoding/binary"
	"encoding/csv"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
	r "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

func TestOwnerPushGaugeHalfOpenWindow(t *testing.T) {
	var g ownerGauge
	for _, op := range [][2]int64{{1, 1}, {2, 1}, {3, 1}, {4, -1}, {5, -1}, {101, -1}, {102, 1}, {103, 1}, {104, 1}, {105, 1}} {
		g.advance(op[0], 10, 100, int(op[1]))
	}
	if g.Current != 4 || g.PeakThroughReport != 4 || g.PeakInWindow != 1 {
		t.Fatal(g)
	}
	g = ownerGauge{}
	g.advance(10, 10, 100, 1)
	g.advance(11, 10, 100, 1)
	g.advance(99, 10, 100, -1)
	g.advance(100, 10, 100, 1)
	g.advance(100, 10, 100, 1)
	if g.PeakInWindow != 2 || g.PeakThroughReport != 3 {
		t.Fatal(g)
	}
}
func TestOwnerSourceTimestampsAreNotCompletionTimes(t *testing.T) {
	for _, shots := range []bool{false, true} {
		off := 0
		if shots {
			off = 2 + 45
		}
		p := make([]byte, off+14)
		if shots {
			binary.BigEndian.PutUint16(p, 1)
		}
		binary.BigEndian.PutUint64(p[off:], 1005)
		f := managed.Frame{Grant: managed.Grant{Shots: shots}, Body: p}
		if v := ownerPushSource(f); v != 1005 {
			t.Fatal(v)
		}
		f.Body = p[:3]
		if ownerPushSource(f) != 0 {
			t.Fatal("short body")
		}
	}
}
func TestOwnerTimingNearestRankAndBudget(t *testing.T) {
	v := []int64{100000, 400000, 25000000, 16666666, 16666667}
	d := ownerDist(v)
	if d.P50MS != 16.666666 || d.P99MS != 25 || d.MaxMS != 25 || d.Over60HzBudget != 2 {
		t.Fatal(d)
	}
}

// One real NPC, no TCP/NATS clients, no external helper and no process load
// trial. Exercise the actor-vs-intent accounting against actual simulated moves
// and executed shots. The idle human must not be credited with the NPC's hits.
func TestOwnerNPCMeterUsesRealWorldResults(t *testing.T) {
	c := benchConfig{Players: 1, NPCs: 1, Seconds: 3, s: &benchState{}}
	now := time.Now().UnixNano()
	c.s.win.Store(&interval{now - int64(time.Minute), now + int64(time.Minute)})
	s := newOwnerSim(c)
	fixture := func(name string) *bytes.Reader {
		b, err := os.ReadFile(filepath.Join("../../service/fpsroom/testdata/authority-lane", name))
		if err != nil {
			t.Fatal(err)
		}
		return bytes.NewReader(b)
	}
	m, err := r.LoadAuthorityMap(t.Context(), r.AuthorityMapConfig{Collision: fixture("lane.navsource.json"), StaticMesh: fixture("lane.navmesh.json"), GateID: "lane-shutter", Players: []a.Vec3{{X: 8}}, NPCs: []a.Vec3{{X: 3, Z: 4}}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	w, err := a.NewWorld(a.Scenario{Epoch: 42, Imported: m.Level, TraceMode: "mesh"})
	if err != nil {
		t.Fatal(err)
	}
	pin := m.Navigation.Pin()
	if err = w.SetImportedWalkMesh(pin.Mesh()); err != nil {
		t.Fatal(err)
	}
	s.life, s.m, s.gateNext = t.Context(), m, 2
	s.units[0].goals = []navasset.Vec3{{X: 11, Z: 4}, {X: 3, Z: 4}}
	s.start(a.Snapshot{}, time.Now())
	var executed int
	for i := uint64(1); i <= 96; i++ {
		s.before(i, w, pin)
		source := time.Now()
		snap, shots := w.StepWithShots()
		executed += len(shots)
		s.observe(snap, shots)
		s.endStep(r.TickTiming{Tick: i, Source: source, End: time.Now()}, 0, 0)
		if i%6 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	rep, rows := s.export()
	npc := rep["npcs"].(ownerGroup)
	human := rep["players"].(ownerGroup)
	if npc.Seats != 1 || npc.MovedOver1mAndFired != 1 || int(npc.Fire+npc.Bolt) != executed || npc.PathApplied == 0 || npc.PathMeters <= 1 || npc.NPCInputAccepted == 0 || human.Moved != 0 || human.Fired != 0 || rep["activityPass"].(bool) || rep["snapshotError"] != "" || len(rows) != 96 {
		t.Fatalf("npc=%+v human=%+v executed=%d ticks=%d err=%q", npc, human, executed, len(rows), rep["snapshotError"])
	}
}

func TestOwnerHistogramPrecisionAndExactBudget(t *testing.T) {
	var h ownerHistogram
	for _, ns := range []int64{0, 10_000, 10_001, 16_666_666, 16_666_667, 250_000_000, 250_000_001} {
		h.add(ns)
	}
	if h.bins[0] != 1 || h.bins[1] != 1 || h.bins[2] != 1 || h.bins[ownerLastBin] != 1 || h.bins[ownerLastBin+1] != 1 || h.dist() != (ownerTimeDist{16.67, 250.000001, 250.000001, 3}) {
		t.Fatal(h.dist())
	}
}

// Include samples at start and immediately before end, but not at end. The
// pre-Observe scratch deliberately predicts the opposite side of each edge.
func TestOwnerSourceWindowCommitsObservedStep(t *testing.T) {
	origin := time.Now()
	c := benchConfig{Players: 1, NPCs: 1, Seconds: 3, s: &benchState{}}
	c.s.win.Store(&interval{origin.UnixNano() + 2, origin.UnixNano() + 4})
	s := newOwnerSim(c)
	s.start(a.Snapshot{Tick: 7}, origin)
	s.view[0] = a.Entity{ID: 1, Kind: a.Player, HP: 100}
	s.view[1] = a.Entity{ID: 2, Kind: a.Player, HP: 100}
	entities := append(slices.Clone(s.view), a.Entity{ID: a.ImportedGateID, Kind: a.Door})
	entities[0].Pos.X = 2
	for off := 1; off <= 4; off++ {
		source := origin.Add(time.Duration(off))
		tick := uint64(7 + off)
		clear(s.delta)
		s.fresh = ownerTick{Tick: tick, SampleNS: origin.UnixNano() + 1}
		if off == 4 {
			s.fresh.SampleNS = origin.UnixNano() + 3
		}
		s.observe(a.Snapshot{Tick: tick, Entities: entities}, nil)
		timing := r.TickTiming{Tick: tick, Source: source, End: source.Add(time.Millisecond)}
		s.worldInputs(timing, r.WorldInputCounts{})
		s.endStep(timing, 0, 0)
	}
	rep, got := s.export()
	if len(got) != 2 || got[0].SourceMonoNS != 2 || got[0].SampleNS != origin.UnixNano()+2 || got[1].EndMonoNS != 1_000_003 || got[1].Alive != 2 || rep["players"].(ownerGroup).Meters != 4 || !rep["completeWindow"].(bool) || rep["worldClockStartTick"] != uint64(7) || rep["preWindowSampleNS"] != origin.UnixNano()+1 || rep["postWindowSampleNS"] != origin.UnixNano()+4 {
		t.Fatalf("wrong source-window membership or meters: rows=%+v report=%+v", got, rep)
	}
}

func ownerSpoolFixture(t *testing.T, sec int, diagnostic bool, n int) (*ownerSim, func(int), time.Time) {
	t.Helper()
	origin := time.Now()
	c := benchConfig{Dir: t.TempDir(), Players: 1, NPCs: 1, Seconds: sec, ObserveOwnerRuntime: diagnostic, s: &benchState{}}
	c.s.win.Store(&interval{origin.UnixNano() + 1, origin.UnixNano() + int64(n) + 1})
	s := newOwnerSim(c)
	if s.spool == nil {
		t.Fatal("expected bounded spool")
	}
	if err := s.spool.open(c.Dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.sealSpool() })
	step := func(i int) {
		if i == 0 {
			s.start(a.Snapshot{Tick: 700}, origin)
		}
		tick, source := uint64(i+701), origin.Add(time.Duration(i))
		s.fresh = ownerTick{Tick: tick, Revision: 2, Alive: 2, CenterAlive: 1, GateClosed: true}
		timing := r.TickTiming{Tick: tick, Source: source, End: source.Add(200 * time.Microsecond), Work: 3_001, WorldStep: 999, StartLate: 520}
		s.worldInputs(timing, r.WorldInputCounts{})
		s.endStep(timing, 0, 0)
	}
	return s, step, origin
}

func TestOwnerSpoolDrainsInOrderWithoutRawExport(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sec        int
		diagnostic bool
	}{{"long", 1800, false}, {"diagnostic-short", 3, true}} {
		t.Run(tc.name, func(t *testing.T) {
			const count = 2*ownerTickPageRows + 7
			s, step, origin := ownerSpoolFixture(t, tc.sec, tc.diagnostic, count)
			for i := 0; i <= count+1; i++ {
				step(i)
			}
			// A complete page must reach the private file before End/stop, not
			// accumulate in RAM until a single final write.
			deadline := time.Now().Add(2 * time.Second)
			for {
				fi, err := os.Stat(s.spool.csv.f.Name())
				if err != nil {
					t.Fatal(err)
				}
				if fi.Mode().Perm()&0077 != 0 {
					t.Fatal("non-private spool", fi.Mode())
				}
				if fi.Size() > int64(ownerTickPageRows*20) {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("worker did not flush a complete page")
				}
				time.Sleep(time.Millisecond)
			}
			path := filepath.Join(s.cfg.Dir, "owner-ticks.csv")
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatal("CSV published before seal", err)
			}
			if r, rows := s.export(); rows != nil || r["completeWindow"].(bool) || cap(s.ticks) != 0 {
				t.Fatal("unsealed spool passed or retained raw rows")
			}
			rep, err := s.reportTicks(s.cfg.Dir)
			if err != nil {
				t.Fatal(err)
			}
			stats := rep["tickSpool"].(map[string]any)
			if !rep["completeWindow"].(bool) || rep["tickCount"] != count || rep["tickOverflow"] != uint64(0) || stats["writtenRows"] != count || stats["peakCheckedOutPages"].(int32) > ownerTickPages || s.spool.inUse.Load() != 0 || len(s.spool.free) != ownerTickPages || rep["ownerWork"].(ownerTimeDist).MaxMS != 0.003001 {
				t.Fatal(rep)
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			rd := csv.NewReader(f)
			hdr, err := rd.Read()
			if err != nil || !slices.Equal(hdr, ownerTickHeader) {
				t.Fatal(hdr, err)
			}
			for i := 1; i <= count; i++ {
				row, err := rd.Read()
				if err != nil {
					t.Fatal(err)
				}
				if row[0] != strconv.Itoa(701+i) || row[1] != strconv.FormatInt(origin.UnixNano()+int64(i), 10) || row[19] != row[1] || row[20] != strconv.Itoa(i) || row[21] != strconv.Itoa(i+200_000) {
					t.Fatal(i, row)
				}
			}
			if _, err := rd.Read(); err != io.EOF {
				t.Fatal("unexpected extra row", err)
			}
			first, _ := f.Stat()
			if _, err := s.reportTicks(s.cfg.Dir); err != nil {
				t.Fatal(err)
			}
			again, err := os.Stat(path)
			if err != nil || !os.SameFile(first, again) || first.Size() != again.Size() {
				t.Fatal("stop rewrote end-of-window CSV", err)
			}
		})
	}
}

func TestOwnerSpoolOverflowAndWriterErrorFailClosed(t *testing.T) {
	for _, cause := range []string{"no-free-page", "write-error"} {
		t.Run(cause, func(t *testing.T) {
			const capacity = ownerTickPages * ownerTickPageRows
			count := ownerTickPageRows
			if cause == "no-free-page" {
				count = capacity + 3
			}
			s, step, _ := ownerSpoolFixture(t, 61, false, count)
			resume := make(chan struct{})
			if cause == "no-free-page" {
				// Stall the single real core worker at its first write. EndStep
				// must still return for all capacity+3 ticks, without new pages.
				p := s.spool
				p.worker.Close()
				p.wg.Wait()
				p.worker = worker.NewWorker("test.owner-spool", 0, ownerTickPages, func(page *ownerTickPage) { <-resume; p.writePage(page) })
				p.wg.Add(1)
				p.worker.Run(&p.wg)
			} else if err := s.spool.csv.f.Close(); err != nil {
				t.Fatal(err)
			}
			for i := 0; i <= count+1; i++ {
				step(i)
			}
			close(resume)
			rep, err := s.reportTicks(s.cfg.Dir)
			if err == nil || rep["tickFileError"] == nil || rep["completeWindow"].(bool) || rep["activityPass"].(bool) {
				t.Fatal("incomplete evidence passed", err, rep)
			}
			if cause == "no-free-page" && (rep["tickOverflow"] != uint64(3) || s.spool.written != capacity || s.spool.peak != ownerTickPages) {
				t.Fatal("overflow count", rep)
			}
			if cause == "write-error" {
				if _, err := os.Stat(filepath.Join(s.cfg.Dir, "owner-ticks.csv")); !os.IsNotExist(err) {
					t.Fatal("published failed CSV", err)
				}
			}
		})
	}
}

func TestOwnerSpoolEarlyStopAndUnopenedWorld(t *testing.T) {
	for _, n := range []int{0, 7} {
		s, step, _ := ownerSpoolFixture(t, 61, false, 100)
		if n > 0 {
			for i := 0; i <= n; i++ {
				step(i)
			}
		}
		rep, err := s.reportTicks(s.cfg.Dir)
		if err != nil || rep["tickCount"] != n || rep["completeWindow"].(bool) || rep["activityPass"].(bool) || s.spool.written != n {
			t.Fatal(n, err, rep)
		}
		f, err := os.Open(filepath.Join(s.cfg.Dir, "owner-ticks.csv"))
		if err != nil {
			t.Fatal(err)
		}
		rows, err := csv.NewReader(f).ReadAll()
		f.Close()
		if err != nil || len(rows) != 1+n {
			t.Fatal(rows, err)
		}
	}
}
