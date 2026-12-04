package skillcast

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func captureCandidate(t *testing.T, c *Controller) *Candidate {
	t.Helper()
	s, err := c.CaptureCandidate()
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func restoreCandidate(t *testing.T, p *skill.Program, s *Candidate) *Controller {
	t.Helper()
	c, err := RestoreCandidate(p, s)
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func candidateWire(t *testing.T, c *Controller) []byte {
	t.Helper()
	wire, err := json.Marshal(snapshotControl(t, c))
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestMemoryCandidateBranchesWireAndCooldown(t *testing.T) {
	p := compileControl(t, definition("skill.test.memory-control", "memory", "memory", 3))
	source, err := New(p, map[w.UnitID]int64{1: 20, 2: 20, 3: 0})
	if err != nil {
		t.Fatal(err)
	}
	source.Advance(1)
	startControl(t, source, Binding{Line: 20, Slot: 1, Source: 2, Target: 1})
	if _, err = source.Advance(2); err != nil {
		t.Fatal(err)
	}
	if _, err = source.Advance(7); err != nil {
		t.Fatal(err)
	}
	binding := startControl(t, source, Binding{Line: 1, Slot: 1, Source: 1, Target: 2})
	snapshot := snapshotControl(t, source)
	before := candidateWire(t, source)
	frozen := captureCandidate(t, source)
	a, b := restoreCandidate(t, p, frozen), restoreCandidate(t, p, frozen)
	oracle, err := Restore(p, jsonSnapshot(t, snapshot))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.Cancel(binding.CastID); err != nil {
		t.Fatal(err)
	}
	released, err := b.Advance(8)
	if err != nil {
		t.Fatal(err)
	}
	want, err := oracle.Advance(8)
	if err != nil || !reflect.DeepEqual(released, want) || len(released) != 1 || !bytes.Equal(candidateWire(t, b), candidateWire(t, oracle)) {
		t.Fatal("release/wire differs", err)
	}
	if !bytes.Equal(before, candidateWire(t, source)) || !bytes.Equal(before, candidateWire(t, restoreCandidate(t, p, frozen))) {
		t.Fatal("branch changed source or snapshot")
	}
	afterRelease := captureCandidate(t, b)
	bad := restoreCandidate(t, p, afterRelease)
	if _, err = bad.Start(Binding{Line: 2, Slot: 1, Source: 1, Target: 2}); !errors.Is(err, skill.ErrCooldownActive) {
		t.Fatal("cooldown missing", err)
	}
	if _, err = bad.CaptureCandidate(); !errors.Is(err, ErrDiscard) {
		t.Fatal("failed branch revived", err)
	}
	good := restoreCandidate(t, p, afterRelease)
	if _, err = good.Advance(10); err != nil {
		t.Fatal(err)
	}
	startControl(t, good, Binding{Line: 3, Slot: 1, Source: 1, Target: 2})
	if !bytes.Equal(candidateWire(t, b), candidateWire(t, oracle)) {
		t.Fatal("cooldown baseline shared")
	}
	if _, err = source.Cancel(binding.CastID); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, candidateWire(t, restoreCandidate(t, p, frozen))) {
		t.Fatal("source changed frozen boundary")
	}
	round, balances := frozen.Boundary()
	balances[1] = 999
	if round != 7 {
		t.Fatal("clock changed")
	}
	_, again := frozen.Boundary()
	if again[1] != 19 {
		t.Fatal("balance accessor alias")
	}
	requireCharge(t, a, 1, 19)
	requireCharge(t, b, 1, 19)
}

func TestMemoryCandidateSecondPaymentFailureIsolation(t *testing.T) {
	p := compileControl(t, Definition("skill.test.memory-payment"))
	source, err := New(p, map[w.UnitID]int64{1: 1, 2: 0})
	if err != nil {
		t.Fatal(err)
	}
	frozen := captureCandidate(t, source)
	before := candidateWire(t, source)
	a, b := restoreCandidate(t, p, frozen), restoreCandidate(t, p, frozen)
	first := startControl(t, a, Binding{Line: 1, Slot: 1, Source: 1, Target: 2})
	if _, err = a.Start(Binding{Line: 2, Slot: 1, Source: 2, Target: 1}); !errors.Is(err, skill.ErrInsufficientResource) {
		t.Fatal(err)
	}
	if _, err = a.CaptureCandidate(); !errors.Is(err, ErrDiscard) {
		t.Fatal(err)
	}
	if !bytes.Equal(before, candidateWire(t, source)) || !bytes.Equal(before, candidateWire(t, b)) {
		t.Fatal("failed branch changed source")
	}
	second := startControl(t, b, Binding{Line: 1, Slot: 1, Source: 1, Target: 2})
	if second != first {
		t.Fatal("failed branch consumed shared ID")
	}
}

func TestMemoryCandidateHistoryRoundtripOracle(t *testing.T) {
	p := compileControl(t, Definition("skill.test.memory-history"))
	memory, err := New(p, map[w.UnitID]int64{1: 1000, 2: 1000})
	if err != nil {
		t.Fatal(err)
	}
	wire, err := New(p, map[w.UnitID]int64{1: 1000, 2: 1000})
	if err != nil {
		t.Fatal(err)
	}
	for round := uint64(1); round <= 96; round++ {
		a, ae := memory.Advance(round)
		b, be := wire.Advance(round)
		if ae != nil || be != nil || !reflect.DeepEqual(a, b) {
			t.Fatal("advance", round, ae, be)
		}
		if round%2 == 1 {
			for i := 1; i <= 2; i++ {
				input := Binding{Line: uint64(i), Slot: 1, Source: w.UnitID(i), Target: w.UnitID(3 - i)}
				x := startControl(t, memory, input)
				y := startControl(t, wire, input)
				if x != y {
					t.Fatal("binding mismatch")
				}
				if round%7 == 0 {
					if _, err = memory.Cancel(x.CastID); err != nil {
						t.Fatal(err)
					}
					if _, err = wire.Cancel(y.CastID); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		if !bytes.Equal(candidateWire(t, memory), candidateWire(t, wire)) {
			t.Fatal("wire changed", round)
		}
		memory = restoreCandidate(t, p, captureCandidate(t, memory))
		wire, err = Restore(p, jsonSnapshot(t, snapshotControl(t, wire)))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestMemoryCandidateConcurrentRestoreAndInvalidBoundary(t *testing.T) {
	source, p := newControl(t)
	startControl(t, source, Binding{Line: 1, Slot: 1, Source: 1, Target: 2})
	frozen := captureCandidate(t, source)
	before := candidateWire(t, source)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				c, err := RestoreCandidate(p, frozen)
				if err != nil {
					errs <- err
					return
				}
				releases, err := c.Advance(1)
				if err != nil || len(releases) != 1 {
					errs <- fmt.Errorf("release %v: %v", releases, err)
					return
				}
				if _, err = c.CaptureCandidate(); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if !bytes.Equal(before, candidateWire(t, source)) {
		t.Fatal("concurrent branch shared state")
	}
	for _, s := range []*Candidate{nil, {}} {
		if _, err := RestoreCandidate(p, s); !errors.Is(err, ErrSnapshot) {
			t.Fatal(err)
		}
	}
	source.lines[999] = 999
	if _, err := source.CaptureCandidate(); !errors.Is(err, ErrSnapshot) {
		t.Fatal("corrupt index accepted", err)
	}
	other := compileControl(t, Definition("skill.test.memory-other"))
	if _, err := RestoreCandidate(other, frozen); err == nil {
		t.Fatal("wrong program accepted")
	}
}
