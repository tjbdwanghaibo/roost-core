package skillbattle

import (
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

func TestMemoryCandidateInstanceModeAndCloseOwnership(t *testing.T) {
	definition, err := skill.Parse(skillcast.Definition("skill.test.memory-boundary"))
	if err != nil {
		t.Fatal(err)
	}
	env := skill.DefaultCompileEnvironment()
	skillcast.ConfigureEnvironment(&env)
	program, diagnostics := skill.Compile(definition, env)
	if program == nil {
		t.Fatal(diagnostics)
	}
	cfg := Config{Program: program, Workers: 1}
	units := []w.Unit{{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 100, Power: 1, Actions: 1}, {ID: 2, Zone: 2, Epoch: 1, Faction: 2, HP: 100, Power: 1, Actions: 1}}
	charges := map[w.UnitID]int64{1: 5, 2: 5}
	old, err := New(cfg, units, charges)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	memory, err := NewWithMemoryCandidates(cfg, units, charges)
	if err != nil {
		t.Fatal(err)
	}
	defer memory.Close()
	check := func(c *Campaign, wantMemory bool) {
		t.Helper()
		if c.memoryCandidates != wantMemory || (c.state.Control.memory != nil) != wantMemory || (c.state.Control.wire != nil) == wantMemory {
			t.Fatal("constructor/mode representation mismatch")
		}
	}
	check(old, false)
	check(memory, true)
	for _, c := range []*Campaign{old, memory} {
		if _, err = c.Step(t.Context(), Round{ID: "start", Number: 1, Casts: []w.Order{{Line: VolleyLine | 1, Slot: 1, Phase: w.Intercept, Source: 1, Target: 2}}}); err != nil {
			t.Fatal(err)
		}
	}
	check(old, false)
	check(memory, true)
	old.Close()
	old.Close()
	if old.state.Control.wire != nil || old.state.Control.memory != nil || old.state.Control.Charges != nil || old.state.Units != nil || old.state.ActiveEffects != nil || old.state.candidate != nil || old.business != nil {
		t.Fatal("close retained candidate state")
	}
	result, err := memory.Step(t.Context(), Round{ID: "release", Number: 2})
	if err != nil || len(result.Released) != 1 {
		t.Fatal("closing sibling disturbed memory encounter", err)
	}
	sentinel := errors.New("test fence")
	if !errors.Is(memory.fence(sentinel), sentinel) {
		t.Fatal("fence error")
	}
	if memory.state.Control.wire != nil || memory.state.Control.memory != nil || memory.state.Control.Charges != nil || memory.state.Units != nil || memory.business != nil {
		t.Fatal("fence retained candidate state")
	}
}
