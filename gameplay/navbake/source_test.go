package navbake

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const sourceTestData = `{"format":"roost.navsource","version":1,"agentTypeId":0,"boundsMin":{"x":-16,"y":-2,"z":-16},"boundsMax":{"x":16,"y":8,"z":16},"cellSize":0.25,"cellHeight":0.1,"tileSize":16,"agentRadius":0.5,"agentHeight":1.8,"agentClimb":0.4,"agentSlope":45,"objects":[{"id":"piece","area":0,"vertices":[{"x":-8,"y":0,"z":-8},{"x":-8,"y":0,"z":-6},{"x":-6,"y":0,"z":-8}],"indices":[0,1,2]}]}`

func TestGeometryDeltaRebaseAndDirtyBounds(t *testing.T) {
	s, e := Read(strings.NewReader(sourceTestData))
	if e != nil {
		t.Fatal(e)
	}
	v, _ := s.Object("piece")
	remove, e := s.Change(v.ID, nil)
	if e != nil {
		t.Fatal(e)
	}
	for i := range v.Vertices {
		v.Vertices[i].X += 16
		v.Vertices[i].Z += 16
	}
	move, e := s.Change(v.ID, &v)
	if e != nil {
		t.Fatal(e)
	}
	v.Vertices[0].X = 4000
	v.Indices[0] = 100
	next, d, e := s.apply([]Change{move})
	if e != nil {
		t.Fatal(e)
	}
	if _, _, e = next.apply([]Change{remove}); !errors.Is(e, ErrSourceConflict) {
		t.Fatal("stale removal not rejected", e)
	}
	old, _ := s.Object("piece")
	newOne, _ := next.Object("piece")
	if old.Vertices[0].X != -8 || newOne.Vertices[0].X != 8 || newOne.Indices[0] != 0 {
		t.Fatal("geometry aliased")
	}
	if !d[2*8+2] || !d[6*8+6] || d[4*8+4] {
		t.Fatal("must cover old/new extent, not whole scene")
	}
	other := newOne
	other.ID = "other"
	add, e := s.Change(other.ID, &other)
	if e != nil {
		t.Fatal(e)
	}
	merged, _, e := next.apply([]Change{add})
	if e != nil || len(merged.IDs()) != 2 {
		t.Fatal(e)
	}
	if _, _, e = merged.apply([]Change{add}); !errors.Is(e, ErrSourceConflict) {
		t.Fatal(e)
	}
	if _, _, e = s.apply([]Change{move, remove}); e == nil {
		t.Fatal("duplicate edit accepted")
	}
}
func TestGeometrySourceFailures(t *testing.T) {
	for _, raw := range []string{"{}", sourceTestData + "[]", strings.Replace(sourceTestData, "[0,1,2]", "[0,1,22]", 1), strings.Replace(sourceTestData, "\"x\":-8", "\"x\":-100", 1), strings.Replace(sourceTestData, "\"version\":1", "\"version\":2", 1)} {
		if _, e := Read(strings.NewReader(raw)); e == nil {
			t.Fatal("invalid source accepted")
		}
	}
	s, _ := Read(strings.NewReader(sourceTestData))
	if _, e := (Backend{Executable: "not-an-absolute-path"}).Full(context.Background(), s); e == nil {
		t.Fatal("refused to require an explicit executable")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := (Backend{Executable: "/absent"}).Full(ctx, s); !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
}
