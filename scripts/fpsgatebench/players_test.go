package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute/gateclient"
	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

type playerByteStream struct {
	net.Conn
	buf bytes.Buffer
}

func (s *playerByteStream) Read(p []byte) (int, error)  { return s.buf.Read(p[:min(len(p), 5)]) }
func (s *playerByteStream) Write(p []byte) (int, error) { return s.buf.Write(p) }
func TestPlayerMeterCountsActualReadsAndInputLayers(t *testing.T) {
	cfg := benchConfig{s: &benchState{}}
	cfg.s.win.Store(&interval{1, time.Now().Add(time.Hour).UnixNano()})
	r := new(playerRow)
	m := playerConn{Conn: new(playerByteStream), cfg: cfg, row: r, inputID: sessroute.FPSInput}
	p, err := sessroute.Encode(192, make([]byte, sessroute.InputSize))
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range []*wire.Packet{{Seq: 1}, {Seq: 2, MsgID: sessroute.FPSInput, Payload: p}} {
		if err := wire.Write(&m, []*wire.Packet{packet}, 1024); err != nil {
			t.Fatal(err)
		}
	}
	want := uint64(2*wire.HeaderSize + len(p))
	for range 2 {
		if _, e := wire.Read(&m, 1024); e != nil {
			t.Fatal(e)
		}
	}
	if r.RxAll != want || r.RxWindow != want || r.TxAll != want || r.TxWindow != want || m.lastReadNS < m.lastInputWriteNS || r.Up != (playerBytes{sessroute.InputSize, uint64(len(p)), uint64(wire.HeaderSize + len(p))}) || m.inputWrites != 1 {
		t.Fatal(r, m.inputWrites)
	}
}
func TestObservedWallRollbackNeverFabricatesLatencyOrRepairsTicks(t *testing.T) {
	stamp := int64(515702756000)
	prev := stamp + 17598000
	me := fpsrep.Sample{SourceTick: 31564, Entity: arena.Entity{Kind: arena.Player, HP: 100}}
	r := playerRow{Seat: 1, LastReadTick: 31562, WorldEpoch: 2, RouteTag: 1, hist: new(delayHistogram)}
	f := gateclient.Frame{Tick: 31564, SourceUnixNano: stamp, WorldEpoch: 2, BodyBytes: 128}
	f.PayloadBytes = sessroute.EnvelopeSize(r.RouteTag, f.BodyBytes)
	f.WireBytes = f.PayloadBytes + wire.HeaderSize
	if r.checkFrame(&f, me, true, prev) == nil {
		t.Fatal("legacy client silently ignored a clock regression")
	}
	r.observeWall = true
	if e := r.checkFrame(&f, me, true, prev); e != nil || r.WallRegressions != 1 || r.LargestRollbackNS != prev-stamp {
		t.Fatal(e, r.WallRegressions)
	}
	if e := r.observe(&f, me, me, stamp-1, uint64(f.WireBytes)); e != nil || r.Frames != 1 || r.NegativeDelays != 1 || r.hist.n != 0 || r.MostNegativeDelayNS != -1 {
		t.Fatal("negative delay counted as valid latency or frame lost", e)
	}
	r.LastReadTick = f.Tick
	f.Tick += 2
	me.SourceTick = f.Tick
	f.SourceUnixNano += 33333333
	if e := r.checkFrame(&f, me, true, stamp); e != nil {
		t.Fatal(e)
	}
	if e := r.observe(&f, me, me, f.SourceUnixNano+500, uint64(f.WireBytes)); e != nil || r.Frames != 2 || r.hist.n != 1 {
		t.Fatal("did not keep next valid frame", e)
	}
	f.Tick += 2
	me.SourceTick = f.Tick
	if r.checkFrame(&f, me, true, stamp) == nil {
		t.Fatal("clock diagnostics bypassed skipped tick")
	}
}

func TestPlayerFramesOnlyCountOwnExecutedActions(t *testing.T) {
	r := playerRow{Seat: 1, ReadFrames: 10}
	f := gateclient.Frame{Tick: 22, SourceUnixNano: 1e6, Shots: []arena.Shot{{Actor: 2, Seq: 53, Kind: arena.ShotFire}, {Actor: 1, Seq: 7, Kind: arena.ShotBolt}}}
	prev := fpsrep.Sample{Entity: arena.Entity{HP: 50, Pos: arena.Vec3{X: 120}}}
	me := fpsrep.Sample{Entity: arena.Entity{HP: 100}}
	if err := r.observe(&f, me, prev, 2e6, 128); err != nil {
		t.Fatal(err)
	}
	f.Tick += 2
	f.SourceUnixNano += 1e6
	f.Shots = []arena.Shot{{Actor: 1, Seq: 10, Kind: arena.ShotFire}}
	r.ReadFrames++
	prev = me
	me.Pos.Z = 2
	if err := r.observe(&f, me, prev, 20e6, 128); err != nil {
		t.Fatal(err)
	}
	if r.Frames != 2 || r.FirstTick != 22 || r.LastTick != 24 || r.FirstOrdinal != 10 || r.LastOrdinal != 11 || r.DistanceM != 2 || r.OwnFire != 1 || r.OwnBolt != 1 || r.FirstShotSeq != 7 || r.LastShotSeq != 10 || playerPercentiles(r.delays) != (playerLatency{2, 1, 18, 18, 18}) {
		t.Fatal(r)
	}
	if err := r.observe(&f, me, prev, 21e6, 128); err == nil {
		t.Fatal("duplicate own shot not rejected")
	}
}

// Deliberately invalid SDK tickets test the failure path only (no synthetic
// success frames). Even universal login failure preserves all rows after end.
func TestPlayersAllFailuresRetainSeatsAndWindow(t *testing.T) {
	l, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	cat, e := sessroute.Freeze(sessroute.DefaultIDs(), 256<<10, 10400)
	if e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	cfg := benchConfig{Dir: dir, Level: filepath.Join("..", "..", "testdata", "fps", "crosscourt"), Players: 3, Seconds: 1, Tickets: []string{"", "", ""}, s: &benchState{catalog: cat}}
	end := time.Now().Add(180 * time.Millisecond)
	cfg.s.win.Store(&interval{end.Add(-100 * time.Millisecond).UnixNano(), end.UnixNano()})
	if e = cfg.Publish("gate.json", map[string]string{"addr": l.Addr().String()}); e != nil {
		t.Fatal(e)
	}
	if e = runPlayers(t.Context(), cfg); e == nil {
		t.Fatal("fake pass")
	}
	if time.Now().Before(end) {
		t.Fatal("exited before formal end")
	}
	get := func(name string, v any) {
		t.Helper()
		b, e := os.ReadFile(filepath.Join(dir, name))
		if e != nil {
			t.Fatal(e)
		}
		if e = json.Unmarshal(b, v); e != nil {
			t.Fatal(e)
		}
	}
	var ready struct{ Requested, Baselines int }
	get("clients-ready.json", &ready)
	var result playerResults
	get("players-result.json", &result)
	if ready.Requested != 3 || ready.Baselines != 0 || result.Complete || result.Attempted != 3 || result.Passed != 0 || result.Frames != 0 || len(result.Seats) != 3 {
		t.Fatal(ready, result)
	}
	seen := map[string]bool{}
	for i, r := range result.Seats {
		if r.Seat != i+1 || !r.Attempted || r.LocalTCP == "" || seen[r.LocalTCP] || r.LoggedIn || r.Error == "" || r.Stage != "authenticate" || r.Latency.N != 0 {
			t.Fatal(r)
		}
		seen[r.LocalTCP] = true
	}
	f, e := os.Open(filepath.Join(dir, "players.csv"))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	csvRows, e := csv.NewReader(f).ReadAll()
	if e != nil || len(csvRows) != 4 {
		t.Fatal(e, len(csvRows))
	}
}
