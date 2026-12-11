//go:build navintegration

package navmanager

import (
	"errors"
	"os"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

// The state must come from a real supported backend: there is intentionally no
// way to manufacture a trusted tile cache from caller-supplied bytes.
func TestRealBakePublicationOwnsAllHeaders(t *testing.T) {
	f, err := os.Open("../../tools/unitynav/verification~/samples/rebake-geometry.navsource.json")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	source, err := navbake.Read(f)
	if err != nil {
		t.Fatal(err)
	}
	backend := navbake.Backend{Executable: os.Getenv("ROOST_NAVBAKE")}
	state, err := backend.Full(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	m, err := New(nil, Options{InitialBake: state})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	old := m.Pin()
	before := old.Mesh().Info()
	objCount := len(old.Bake().Source().IDs())
	if objCount == 0 || old.Source() != nil || before.Polygons == 0 {
		t.Fatal("fixture has no trusted state")
	}
	// These are caller-owned headers, not the ones retained by the publication.
	*source = navbake.Source{}
	*state = navbake.State{}
	*old.Bake().Source() = navbake.Source{}
	*old.Bake().Mesh() = navasset.Mesh{}
	*old.Bake() = navbake.State{}
	*old.Mesh() = navasset.Mesh{}
	if old.Mesh().Info() != before || old.Bake().Mesh().Info() != before || len(old.Bake().Source().IDs()) != objCount {
		t.Fatal("input or read accessor aliases a published header")
	}
	for _, c := range []Candidate{{Mesh: old.Mesh()}, {Bake: old.Bake()}, {Bake: old.Bake(), Mesh: old.Mesh()}, {Bake: old.Bake(), Source: []byte("untrusted")}} {
		r := result(t, submitBuild(t, t.Context(), m, old, fixed(c)))
		if !errors.Is(r.Err, ErrInvalidBake) || r.Published != nil || m.Pin() != old {
			t.Fatal(r)
		}
	}
	op, err := old.Bake().Source().Change("fixture-wall", nil)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := backend.Update(t.Context(), old.Bake(), op)
	if err != nil {
		t.Fatal(err)
	}
	// This second, valid candidate is a sibling (same parent, different edit).
	// Publishing it later against updated would resurrect the deleted wall.
	removeUpper, err := old.Bake().Source().Change("fixture-upper", nil)
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := backend.Update(t.Context(), old.Bake(), removeUpper)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := sibling.Source().Object("fixture-wall"); !ok {
		t.Fatal("sibling fixture does not distinguish update loss")
	}
	want := updated.Mesh().Info()
	r := result(t, submitBuild(t, t.Context(), m, old, fixed(Candidate{Bake: updated})))
	if r.Err != nil {
		t.Fatal(r.Err)
	}
	*updated = navbake.State{}
	current := m.Pin()
	if r.Published != current || current == old || current.Mesh().Info() != want || current.Bake().Mesh().Info() != want {
		t.Fatal("new mesh and bake diverged")
	}
	if _, ok := old.Bake().Source().Object("fixture-wall"); !ok {
		t.Fatal("old source changed")
	}
	if _, ok := current.Bake().Source().Object("fixture-wall"); ok {
		t.Fatal("new source does not match candidate")
	}
	// Reusing a losing callback with a fresh expected snapshot is not enough:
	// if it ignores that base, neither its old candidate nor a prior root can win.
	for _, cached := range []*navbake.State{sibling, old.Bake(), current.Bake()} {
		r := result(t, submitBuild(t, t.Context(), m, current, fixed(Candidate{Bake: cached})))
		if !errors.Is(r.Err, ErrInvalidBake) || r.Published != nil || m.Pin() != current {
			t.Fatal("published non-child bake", r)
		}
	}
	// The first typed state can also be adopted by a compatible ordinary map;
	// it then becomes subject to precisely the same lineage check.
	plain, err := New(old.Mesh(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer plain.Close()
	first := result(t, submitBuild(t, t.Context(), plain, plain.Pin(), fixed(Candidate{Bake: old.Bake()})))
	if first.Err != nil || first.Published.Bake() == nil {
		t.Fatal(first)
	}
}
