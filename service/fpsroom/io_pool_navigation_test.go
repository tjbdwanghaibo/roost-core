package fpsroom

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

// 发布是异步的，Before/After 不等待。无论调度让旧版本多活几步，
// 不适配的新版本都必须在调用任一 Before、步进或发布该版本前终止 Serve。
func TestRoomIORejectsWalkRevisionBeforeStep(t *testing.T) {
	open := func(name string) *os.File {
		t.Helper()
		f, err := os.Open("testdata/authority-lane/" + name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	m, err := LoadAuthorityMap(t.Context(), AuthorityMapConfig{Collision: open("lane.navsource.json"), StaticMesh: open("lane.navmesh.json"), Players: []fpsarena.Vec3{{X: 8}}, GateID: "lane-shutter"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	// 规格与初始网格一致，manager 可以发布；但新面不含位于 X=8 的出生点。
	bad, err := navasset.Load(strings.NewReader(`{"format":"roost.navmesh","version":1,"units":"m","up":"Y","agentTypeId":0,"unityVersion":"fixture","agentRadius":0.32,"agentHeight":1.8,"areas":[{"id":0,"cost":1}],"portals":[],"polygons":[{"id":0,"area":0,"vertices":[{"x":0,"y":0,"z":0},{"x":1,"y":0,"z":0},{"x":1,"y":0,"z":1}]}]}`))
	if err != nil {
		t.Fatal(err)
	}
	initial := m.Navigation.Pin()
	publish := func(base *navmanager.Snapshot, mesh *navasset.Mesh) (navmanager.Ticket[navmanager.BuildResult], error) {
		return m.Navigation.TryRebuild(t.Context(), base, func(context.Context, *navmanager.Snapshot) (navmanager.Candidate, error) {
			return navmanager.Candidate{Mesh: mesh}, nil
		})
	}
	var before, after uint64
	var s *Server
	var good *navmanager.Snapshot
	cfg := Config{Scenario: fpsarena.Scenario{Imported: m.Level}, Tokens: map[string]uint64{"one": 1}, Navigation: &NavigationHooks{Manager: m.Navigation, RequireWalkSurface: true,
		Before: func(n uint64, _ *fpsarena.World, p *navmanager.Snapshot) {
			if p != good || s.walkPin != p {
				panic("business hook ran with an unbound or invalid walk surface")
			}
			before = n
		},
		After: func(snap fpsarena.Snapshot, p *navmanager.Snapshot) {
			after = snap.Tick
			if snap.Tick == 1 {
				if _, err := publish(p, bad); err != nil {
					panic(err)
				}
			}
		},
	}}
	s, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// New 和第一个物理步之间也可能换版。
	ticket, err := publish(initial, initial.Mesh())
	if err != nil {
		t.Fatal(err)
	}
	result := <-ticket.Done
	if result.Err != nil {
		t.Fatal(result.Err)
	}
	good = result.Published
	r := startIORoom(t, s)
	if err := r.wait(t); err == nil || !strings.Contains(err.Error(), "walk surface revision 3") {
		t.Fatalf("expected fail-stop on revision 3, got %v", err)
	}
	if tick := s.world.Snapshot().Tick; tick != after || tick != before || tick < 1 || s.walkPin != good {
		t.Fatalf("invalid step: world=%d before=%d after=%d last accepted revision=%d", tick, before, after, s.walkPin.Revision())
	}
}
