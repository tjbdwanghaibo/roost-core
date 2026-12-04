//go:build worldtbsownerperf && worldtbsmemorycandidate

package handler_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"example.com/worldtbs-owner-check/game/modules/skillbook"
	registrygen "example.com/worldtbs-owner-check/internal/registry"
	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	c "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

// This opt-in component diagnostic starts from the real generated-Program
// 29952-cast boundary. It does not claim Campaign/Nest/DAO/SLO coverage.
func TestWorldtbsOwnerMemoryCandidateCapacity(t *testing.T) {
	sourcePath, out := os.Getenv("ROOST_WORLDTBS_MEMORY_SOURCE"), os.Getenv("ROOST_WORLDTBS_MEMORY_CAPACITY")
	if sourcePath == "" || out == "" {
		t.Skip("explicit capacity inputs required")
	}
	if err := registrygen.RegisterAll(); err != nil {
		t.Fatal(err)
	}
	registry := app.NewRegistry(viper.New())
	stop, err := skillbook.Start(registry)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := stop(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	program, err := skillbook.LookupProgram(registry, "skill.worldtbs_owner_check.worldtbs.volley")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(sourcePath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	reader, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var wire c.Snapshot
	if err = json.NewDecoder(reader).Decode(&wire); err != nil {
		t.Fatal(err)
	}
	control, err := c.Restore(program, wire)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := control.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	if initial.Checksum != wire.Checksum || !bytes.Equal(initial.Runtime.Payload, wire.Runtime.Payload) {
		t.Fatal("initial old-wire roundtrip differs")
	}
	frozen, err := control.CaptureCandidate()
	if err != nil {
		t.Fatal(err)
	}
	// Read-only private reflection is a diagnostic observation, not an exported
	// mutable API or a source of fabricated history records.
	state := func(candidate *c.Candidate) reflect.Value {
		return reflect.ValueOf(candidate).Elem().FieldByName("runtime").Elem().FieldByName("payload")
	}
	readHistory := func(candidate *c.Candidate, total int) {
		p := state(candidate)
		retained := min(total, w.MaxOrders)
		casts := p.FieldByName("Casts")
		done := p.FieldByName("CompletedCastOrder")
		baseline := p.FieldByName("StateMutationBaseline").FieldByName("Casts")
		if casts.Len() != retained || done.Len() != retained || baseline.Len() != retained || p.FieldByName("NextCastID").Uint() != uint64(total) {
			t.Fatal("history/counter cardinality", total, casts.Len(), done.Len(), baseline.Len())
		}
		first := uint64(total - retained + 1)
		for i := 0; i < retained; i++ {
			if casts.Index(i).FieldByName("ID").Uint() != first+uint64(i) || done.Index(i).Uint() != first+uint64(i) || baseline.Index(i).FieldByName("ID").Uint() != first+uint64(i) {
				t.Fatal("history order/identity", total, i)
			}
		}
	}
	total := 29952
	readHistory(frozen, total)
	ids := make([]w.UnitID, 0, len(wire.Host.Charges))
	for id := range wire.Host.Charges {
		ids = append(ids, id)
	}
	// Input order is deterministic and covers the same 64 original owners.
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
	if len(ids) != 64 {
		t.Fatal("owner shape changed")
	}
	round := wire.Round
	crossed := false
	boundaries := []map[string]any{}
	for total < 32896 {
		control, err = c.RestoreCandidate(program, frozen)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = control.Advance(round + 1); err != nil {
			t.Fatal(err)
		}
		expected := make([]c.Binding, 0, 64)
		for i, id := range ids {
			binding, e := control.Start(c.Binding{Line: uint64(i + 1), Slot: 1, Source: id, Target: ids[i^1]})
			if e != nil {
				t.Fatal(e)
			}
			if uint64(binding.CastID) != uint64(total+i+1) {
				t.Fatal("cast ID changed")
			}
			expected = append(expected, binding)
		}
		active, e := control.CaptureCandidate()
		if e != nil {
			t.Fatal(e)
		}
		control, e = c.RestoreCandidate(program, active)
		if e != nil {
			t.Fatal(e)
		}
		released, e := control.Advance(round + 2)
		if e != nil || !reflect.DeepEqual(released, expected) {
			t.Fatal("release identity/order", e)
		}
		total += 64
		round += 2
		frozen, e = control.CaptureCandidate()
		if e != nil {
			t.Fatal(e)
		}
		readHistory(frozen, total)
		for _, id := range ids {
			want := wire.Host.Charges[id] - int64((total-29952)/64)
			got, ok := control.Charge(id)
			if !ok || got != want {
				t.Fatal("fee mismatch")
			}
		}
		if total == 30016 {
			disposable, e := c.RestoreCandidate(program, frozen)
			if e != nil {
				t.Fatal(e)
			}
			if _, e = disposable.Checkpoint(); !errors.Is(e, skill.ErrCheckpointCorrupt) {
				t.Fatal("old explicit byte limit not preserved", e)
			}
			if _, e = disposable.CaptureCandidate(); !errors.Is(e, c.ErrDiscard) {
				t.Fatal("failed export unexpectedly reusable", e)
			}
			// The independent immutable memory boundary remains valid and usable.
			if _, e = c.RestoreCandidate(program, frozen); e != nil {
				t.Fatal("failed export poisoned memory boundary", e)
			}
			crossed = true
		}
		if total == 30016 || total == 32768 || total == 32896 {
			boundaries = append(boundaries, map[string]any{"completed_total": total, "retained": min(total, w.MaxOrders), "round": round, "complete_order_ids_and_fees_verified": true})
			t.Log("capacity boundary", total, "retained", min(total, w.MaxOrders))
		}
	}
	if !crossed {
		t.Fatal("did not cross byte boundary")
	}
	writeOwnerJSON(t, filepath.Join(out, "memory-capacity.json"), map[string]any{"performance_accepted": false, "purpose": "actual generated Program control candidate capacity and retention diagnostic; no SLO claim", "initial_completed": 29952, "explicit_byte_limit_preserved": true, "memory_boundary_survives_failed_independent_export": true, "history_limit": w.MaxOrders, "boundaries": boundaries})
}
