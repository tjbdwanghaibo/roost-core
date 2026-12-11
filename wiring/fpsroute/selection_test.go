package fpsroute

import (
	"errors"
	"strings"
	"testing"
)

func TestCapacitySelectionIsExplicitAndBounded(t *testing.T) {
	off, err := ReadCapacitySelection(strings.NewReader(`{"mode":"off"}`))
	if off != nil || err != nil {
		t.Fatal(off, err)
	}
	on, err := ReadCapacitySelection(strings.NewReader(`{"mode":"reserved","rooms":2,"seats_per_room":100,"overlap":8,"budget_bytes":1073741824}`))
	if err != nil || on == nil || on.Rooms != 2 || on.SeatsPerRoom != 100 || on.Overlap != 8 {
		t.Fatal(on, err)
	}
	for _, bad := range []string{`{}`, `null`, `{"mode":"off","rooms":0}`, `{"mode":"off","mode":"reserved"}`, `{"Mode":"off"}`, `{"mode":"off"} {}`, `{"mode":"reserved","rooms":2,"seats_per_room":100,"budget_bytes":null}`, strings.Repeat(" ", 8200) + `{"mode":"off"}`} {
		if _, e := ReadCapacitySelection(strings.NewReader(bad)); !errors.Is(e, ErrConfig) {
			t.Fatal("invalid selection not rejected", e)
		}
	}
}
