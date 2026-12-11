package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

func TestDualRoomRosterAndNegativeGateEstimate(t *testing.T) {
	cat, err := sessroute.Freeze(sessroute.DefaultIDs(), 256<<10, serverAccessID)
	if err != nil {
		t.Fatal(err)
	}
	c := benchConfig{Rooms: 2, CapacityRooms: 2, GateCapacityRooms: 1, CapacityBudgetBytes: 512 << 20, Players: 100, s: &benchState{catalog: cat}, Identities: map[string]gateway.ProcessIdentity{"gate": {ServerID: 11, Incarnation: "0123456789abcdef0123456789abcdef"}, "game": {ServerID: 21, Incarnation: "1123456789abcdef0123456789abcdef"}, "fps": {ServerID: 71, Incarnation: "2123456789abcdef0123456789abcdef"}}}
	for _, v := range []struct {
		id   int64
		room int
		ok   bool
	}{{0, 0, false}, {1, 0, true}, {100, 0, true}, {101, 1, true}, {200, 1, true}, {201, 0, false}} {
		r, ok := c.rosterRoom(v.id)
		if r != v.room || ok != v.ok {
			t.Fatalf("bad mapping for %d", v.id)
		}
	}
	if c.expectRejection(0) || !c.expectRejection(1) || c.scoped(0).roomID() == c.scoped(1).roomID() {
		t.Fatal("room alias or wrong negative profile")
	}
	g := c.nodeConf(fpsroute.Gate)
	one, err := fpsroute.EstimateCapacity(g, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	two := c
	two.GateCapacityRooms = 2
	full := two.nodeConf(fpsroute.Gate)
	both, err := fpsroute.EstimateCapacity(full, 2<<20)
	if err != nil {
		t.Fatal(err)
	}
	if one.RequiredBytes > g.Capacity.BudgetBytes || g.Capacity.BudgetBytes >= both.RequiredBytes || both.RequiredBytes > full.Capacity.BudgetBytes {
		t.Fatalf("one-room Gate byte test not discriminating: %d/%d two=%d/%d", one.RequiredBytes, g.Capacity.BudgetBytes, both.RequiredBytes, full.Capacity.BudgetBytes)
	}
}
func TestDualRoomOverlapCrossesWindow(t *testing.T) {
	var g roomPushOverlap
	for _, v := range [][3]int64{{5, 0, 1}, {7, 1, 1}, {20, 0, 1}, {21, 0, -1}, {25, 1, -1}, {40, 0, -1}} {
		g.update(v[0], 10, 30, int(v[1]), int(v[2]))
	}
	if g.overlapNS != 15 || g.peak != 3 || g.mixedPeak != 3 {
		t.Fatalf("wrong shared measured peak or integral: %+v", &g)
	}
}
func TestBoundedLatencyEveryFrameMeasured(t *testing.T) {
	var a, b delayHistogram
	for _, v := range []int64{0, 250_000, 250_001} {
		a.add(v)
	}
	b.add(1_200_000_000)
	a.merge(&b)
	if a.bins[delayBins] != 1 || a.dist() != (playerLatency{4, .25, 1200, 1200, 1200}) {
		t.Fatal(a.dist(), a.bins[delayBins])
	}
}
func TestExpectedCapacityRefusalNeverPassesASeat(t *testing.T) {
	c := benchConfig{Dir: t.TempDir(), CapacityRooms: 2, GateCapacityRooms: 1, roomIndex: 1, s: &benchState{}}
	c.s.win.Store(&interval{1, 10})
	rows := []playerRow{{Attempted: true, LoggedIn: true, ControlACK: true, AccessSeq: 2, Stage: "capacity-rejected", CapacityRejected: true}}
	if err := savePlayerResults(c, rows, nil); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(c.Dir, "players-result.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out playerResults
	if err = json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if !out.ExpectedRefusalVerified || out.Complete || out.Passed != 0 || out.Active != 0 || out.Frames != 0 {
		t.Fatal(out)
	}
	rows[0].CapacityRejected = false
	if err := savePlayerResults(c, rows, nil); err == nil {
		t.Fatal("login alone was treated as refusal evidence")
	}
}
