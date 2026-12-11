//go:build navintegration

package navbake_test

import (
	"context"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

// Integration (no fake baker): exactly one CAS wins after two independent workers actually built new tile sets.
func TestRealRecastConflictAndMerge(t *testing.T) {
	backend := navbake.Backend{Executable: os.Getenv("ROOST_NAVBAKE")}
	f, e := os.Open("../../tools/unitynav/verification~/samples/rebake-geometry.navsource.json")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	s, e := navbake.Read(f)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	initial, e := backend.Full(ctx, s)
	if e != nil {
		t.Fatal(e)
	}
	m, e := navmanager.New(nil, navmanager.Options{InitialBake: initial, BuildWorkers: 2, QueryWorkers: 4, QueryQueue: 128})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	defer cancel()
	base := m.Pin()
	v := func(x, y float64) navasset.Vec3 { return navasset.Vec3{X: x, Y: y, Z: 0} }
	lowerA, lowerB, upperA, upperB := v(-8, 0), v(8, 0), v(-8, 4), v(8, 4)
	check := func(s *navmanager.Snapshot, a, b navasset.Vec3, reachable bool) navasset.RouteResult {
		t.Helper()
		r, e := s.Route(a, b, .5)
		if reachable && e != nil || !reachable && !errors.Is(e, navasset.ErrNoPath) {
			t.Fatalf("rev %d %v->%v expected %v: %v", s.Revision(), a, b, reachable, e)
		}
		return r
	}
	check(base, lowerA, lowerB, false)
	check(base, upperA, upperB, true)
	check(base, lowerA, upperA, false)
	obj, ok := s.Object("fixture-wall")
	if !ok {
		t.Fatal("missing wall")
	}
	del, e := s.Change(obj.ID, nil)
	if e != nil {
		t.Fatal(e)
	}
	obj.ID = "added-upstairs-wall"
	for i := range obj.Vertices {
		obj.Vertices[i].Y += 4
	}
	add, e := s.Change(obj.ID, &obj)
	if e != nil {
		t.Fatal(e)
	}
	ready := make(chan struct{}, 2)
	gen := func(edit navbake.Change, gate chan struct{}) navmanager.BuildFunc {
		return func(c context.Context, b *navmanager.Snapshot) (navmanager.Candidate, error) {
			n, e := backend.Update(c, b.Bake(), edit)
			if e != nil {
				return navmanager.Candidate{}, e
			}
			if n.Stats().Dirty == 0 || n.Stats().Reused == 0 {
				return navmanager.Candidate{}, errors.New("incremental test expected an actual dirty subset")
			}
			select {
			case ready <- struct{}{}:
			case <-c.Done():
				return navmanager.Candidate{}, c.Err()
			}
			select {
			case <-gate:
			case <-c.Done():
				return navmanager.Candidate{}, c.Err()
			}
			return navmanager.Candidate{Bake: n}, nil
		}
	}
	gates := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	ta, e := m.TryRebuild(ctx, base, gen(del, gates[0]))
	if e != nil {
		t.Fatal(e)
	}
	tb, e := m.TryRebuild(ctx, base, gen(add, gates[1]))
	if e != nil {
		t.Fatal(e)
	}
	for range 2 {
		select {
		case <-ready:
		case r := <-ta.Done:
			t.Fatal("first did not reach commit barrier", r.Err)
		case r := <-tb.Done:
			t.Fatal("second did not reach commit barrier", r.Err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	queries := make([]navmanager.Ticket[navmanager.RouteResult], 100)
	for i := range queries {
		queries[i], e = m.TryRoute(ctx, base, upperA, upperB, .5)
		if e != nil {
			t.Fatal(e)
		}
	}
	var old navmanager.RouteResult
	for _, q := range queries {
		old = <-q.Done
		if old.Err != nil || !old.Matches(base, q.RequestID) {
			t.Fatal("query blocked or wrong snapshot", old.Err)
		}
	}
	if m.Pin() != base {
		t.Fatal("published before commit")
	}
	close(gates[0])
	one := <-ta.Done
	if one.Err != nil {
		t.Fatal(one.Err)
	}
	close(gates[1])
	lost := <-tb.Done
	if !errors.Is(lost.Err, navmanager.ErrConflict) || lost.Published != nil {
		t.Fatal("expected CAS conflict", lost.Err)
	}
	mid := m.Pin()
	check(mid, lowerA, lowerB, true)
	check(mid, upperA, upperB, true)
	check(base, lowerA, lowerB, false)
	if old.Matches(mid, old.RequestID) {
		t.Fatal("accepted stale route")
	}
	replay, e := m.TryRebuild(ctx, mid, lost.Operation)
	if e != nil {
		t.Fatal(e)
	}
	r := <-replay.Done
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	last := m.Pin()
	check(last, lowerA, lowerB, true)
	check(last, upperA, upperB, false)
	check(last, lowerA, upperA, false)
	if last.Revision() != 3 || len(last.Bake().Source().IDs()) != 3 {
		t.Fatal("lost an edit")
	}
	if _, wall := last.Bake().Source().Object("fixture-wall"); wall {
		t.Fatal("old wall resurrected")
	}
	q, e := m.TryRebuild(ctx, last, func(c context.Context, bb *navmanager.Snapshot) (navmanager.Candidate, error) {
		candidate, e := backend.Update(c, bb.Bake(), del)
		return navmanager.Candidate{Bake: candidate}, e
	})
	if e != nil {
		t.Fatal(e)
	}
	if again := <-q.Done; !errors.Is(again.Err, navbake.ErrSourceConflict) || m.Pin() != last {
		t.Fatal("same-object stale edit should not publish", again.Err)
	}
	wrong, e := m.TryRebuild(ctx, last, func(context.Context, *navmanager.Snapshot) (navmanager.Candidate, error) {
		return navmanager.Candidate{Bake: mid.Bake()}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	if bad := <-wrong.Done; !errors.Is(bad.Err, navmanager.ErrInvalidBake) || m.Pin() != last {
		t.Fatal("old complete candidate must not be relabelled as a child of a newer base", bad.Err)
	}
	full, e := backend.Full(ctx, last.Bake().Source())
	if e != nil {
		t.Fatal(e)
	}
	if full.Mesh().Info() != last.Mesh().Info() {
		t.Fatal("full/partial loading differs")
	}
	for _, a := range []navasset.Vec3{lowerA, lowerB, upperA, upperB} {
		for _, b := range []navasset.Vec3{lowerA, lowerB, upperA, upperB} {
			p, e := full.Mesh().Route(a, b, .5)
			q, z := last.Route(a, b, .5)
			if !errors.Is(e, z) && !errors.Is(z, e) || !reflect.DeepEqual(p, q) {
				t.Fatalf("full vs incremental mismatch %v->%v: %v / %v", a, b, e, z)
			}
		}
	}
	t.Logf("100/100 pinned queries; revisions %d -> %d -> %d; one losing CAS, rebased both geometry changes, 16 full/partial route comparisons; dirty/reused %d/%d", base.Revision(), mid.Revision(), last.Revision(), last.Bake().Stats().Dirty, last.Bake().Stats().Reused)
}
