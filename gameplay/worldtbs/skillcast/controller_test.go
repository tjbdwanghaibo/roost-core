package skillcast

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func compileControl(t *testing.T, raw []byte) *skill.Program {
	t.Helper()
	env := skill.DefaultCompileEnvironment()
	ConfigureEnvironment(&env)
	return compileIn(t, raw, env)
}
func compileIn(t *testing.T, raw []byte, env skill.CompileEnvironment) *skill.Program {
	t.Helper()
	d, err := skill.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	p, diagnostics := skill.Compile(d, env)
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == skill.DiagnosticError {
			t.Fatalf("compile %s at %s: %s", diagnostic.Code, diagnostic.Path, diagnostic.Message)
		}
	}
	if p == nil {
		t.Fatal("nil program")
	}
	return p
}
func newControl(t *testing.T) (*Controller, *skill.Program) {
	t.Helper()
	p := compileControl(t, Definition("skill.test.volley-control"))
	c, err := New(p, map[w.UnitID]int64{1: 4, 2: 3, 3: 0})
	if err != nil {
		t.Fatal(err)
	}
	return c, p
}
func startControl(t *testing.T, c *Controller, b Binding) Binding {
	t.Helper()
	out, err := c.Start(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.CastID == 0 {
		t.Fatal("Runtime did not allocate cast ID")
	}
	return out
}
func snapshotControl(t *testing.T, c *Controller) Snapshot {
	t.Helper()
	s, err := c.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func requireCharge(t *testing.T, c *Controller, id w.UnitID, want int64) {
	t.Helper()
	if amount, ok := c.Charge(id); !ok || amount != want {
		t.Fatalf("charge(%d)=%d,%v want %d", id, amount, ok, want)
	}
}
func jsonSnapshot(t *testing.T, s Snapshot) Snapshot {
	t.Helper()
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var result Snapshot
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}
func reseal(t *testing.T, s *Snapshot) {
	t.Helper()
	var err error
	s.Checksum, err = snapshotChecksum(*s)
	if err != nil {
		t.Fatal(err)
	}
}

func TestStartPaysImmediatelyAndReleasesExactlyOnce(t *testing.T) {
	c, _ := newControl(t)
	if _, err := c.Advance(10); err != nil {
		t.Fatal(err)
	}
	b := startControl(t, c, Binding{Line: 17, Slot: 2, Source: 1, Target: 99})
	requireCharge(t, c, 1, 3)
	s := snapshotControl(t, c)
	if s.Round != 10 || s.Host.Tick != 10 || !reflect.DeepEqual(s.Pending, []Binding{b}) {
		t.Fatalf("boundary=%+v", s)
	}
	cast, ok := c.runtime.InspectCast(b.CastID)
	if !ok || !cast.Committed || cast.WindowStage != skill.CastWindowCommitted || cast.Status != skill.CastSuspended {
		t.Fatalf("cast=%+v", cast)
	}
	if ready, err := c.Advance(10); err != nil || len(ready) != 0 {
		t.Fatalf("early=%v,%v", ready, err)
	}
	ready, err := c.Advance(11)
	if err != nil || !reflect.DeepEqual(ready, []Binding{b}) || len(c.Pending()) != 0 {
		t.Fatalf("ready=%v pending=%v err=%v", ready, c.Pending(), err)
	}
	requireCharge(t, c, 1, 3)
	if ready, err := c.Advance(11); err != nil || len(ready) != 0 {
		t.Fatalf("duplicate=%v,%v", ready, err)
	}
	if ready, err := c.Advance(100); err != nil || len(ready) != 0 {
		t.Fatalf("late=%v,%v", ready, err)
	}
	requireCharge(t, c, 1, 3)
	if _, err := c.Cancel(b.CastID); !errors.Is(err, ErrBinding) {
		t.Fatalf("late cancel=%v", err)
	}
}

func TestCancelDoesNotRefundOrRelease(t *testing.T) {
	c, p := newControl(t)
	b := startControl(t, c, Binding{Line: 10, Slot: 1, Source: 1, Target: 2})
	cancelled, err := c.Cancel(b.CastID)
	if err != nil || cancelled != b || len(c.Pending()) != 0 {
		t.Fatalf("cancel=%+v,%v", cancelled, err)
	}
	requireCharge(t, c, 1, 3)
	if _, err := c.Cancel(b.CastID); !errors.Is(err, ErrBinding) {
		t.Fatalf("duplicate cancel=%v", err)
	}
	r, err := Restore(p, jsonSnapshot(t, snapshotControl(t, c)))
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := r.Advance(1); err != nil || len(ready) != 0 {
		t.Fatalf("cancelled cast released: %v,%v", ready, err)
	}
	requireCharge(t, r, 1, 3)
	// A new command can use the released slot; the old timer must not fire.
	newBinding := startControl(t, r, Binding{Line: 10, Slot: 1, Source: 1, Target: 2})
	if newBinding.CastID == b.CastID {
		t.Fatal("committed cast ID reused")
	}
	requireCharge(t, r, 1, 2)
}

func TestCheckpointJSONRestoresFrozenTargetWithoutRepayment(t *testing.T) {
	c, p := newControl(t)
	if _, err := c.Advance(7); err != nil {
		t.Fatal(err)
	}
	b := startControl(t, c, Binding{Line: 1<<63 | 7, Slot: 2, Source: 1, Target: 80})
	s := jsonSnapshot(t, snapshotControl(t, c))
	r, err := Restore(p, s)
	if err != nil {
		t.Fatal(err)
	}
	requireCharge(t, r, 1, 3)
	if !reflect.DeepEqual(r.Pending(), []Binding{b}) {
		t.Fatalf("restored pending=%v", r.Pending())
	}
	// Modifying the caller's snapshot must not mutate a restored host/binding.
	s.Host.Charges[1] = 0
	s.Pending[0].Target = 123
	requireCharge(t, r, 1, 3)
	left, err := c.Advance(8)
	if err != nil {
		t.Fatal(err)
	}
	right, err := r.Advance(8)
	if err != nil || !reflect.DeepEqual(left, right) || !reflect.DeepEqual(right, []Binding{b}) {
		t.Fatalf("baseline=%v restored=%v err=%v", left, right, err)
	}
	requireCharge(t, r, 1, 3)
	// A post-release snapshot contains no queued handoff: the outer journal
	// must retain right with the Plan. Restore does not recreate that release.
	r2, err := Restore(p, jsonSnapshot(t, snapshotControl(t, r)))
	if err != nil {
		t.Fatal(err)
	}
	if ready, err := r2.Advance(8); err != nil || len(ready) != 0 {
		t.Fatalf("redelivery=%v,%v", ready, err)
	}
}

func TestBindingsAndChargesAreIndependentCopies(t *testing.T) {
	p := compileControl(t, Definition("skill.test.copy-control"))
	charges := map[w.UnitID]int64{1: 3}
	c, err := New(p, charges)
	if err != nil {
		t.Fatal(err)
	}
	charges[1] = 0
	input := Binding{Line: 99, Slot: 1, Source: 1, Target: 2}
	b := startControl(t, c, input)
	input.Target = 3
	copyPending := c.Pending()
	copyPending[0].Target = 4
	s := snapshotControl(t, c)
	s.Host.Charges[1] = 0
	s.Pending[0].Target = 5
	requireCharge(t, c, 1, 2)
	ready, err := c.Advance(1)
	if err != nil || !reflect.DeepEqual(ready, []Binding{b}) || ready[0].Target != 2 {
		t.Fatalf("frozen=%v,%v", ready, err)
	}
}

func TestConcurrentSlotsAndStableReleaseOrder(t *testing.T) {
	c, _ := newControl(t)
	second := startControl(t, c, Binding{Line: 90, Slot: 2, Source: 1, Target: 2})
	first := startControl(t, c, Binding{Line: 3, Slot: 1, Source: 1, Target: 2})
	requireCharge(t, c, 1, 2)
	for _, b := range []Binding{
		{Line: 90, Slot: 3, Source: 2, Target: 1},
		{Line: 100, Slot: 1, Source: 1, Target: 3},
	} {
		if _, err := c.Start(b); !errors.Is(err, ErrBinding) {
			t.Fatalf("duplicate %+v: %v", b, err)
		}
	}
	requireCharge(t, c, 1, 2)
	requireCharge(t, c, 2, 3)
	ready, err := c.Advance(1)
	if err != nil || !reflect.DeepEqual(ready, []Binding{first, second}) {
		t.Fatalf("order=%v,%v", ready, err)
	}
}

func TestRestoreRejectsProgramAndBoundaryMismatch(t *testing.T) {
	c, p := newControl(t)
	startControl(t, c, Binding{Line: 1, Slot: 1, Source: 1, Target: 2})
	original := snapshotControl(t, c)
	other := compileControl(t, Definition("skill.test.other-control"))
	if _, err := Restore(other, original); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("different program=%v", err)
	}
	changed := compileControl(t, definition(skill.Inspect(p).ID, skill.Inspect(p).Name, skill.Inspect(p).Description, 2))
	if _, err := Restore(changed, original); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("different gameplay=%v", err)
	}
	cases := map[string]func(*Snapshot){
		"target":          func(s *Snapshot) { s.Pending[0].Target = 3 },
		"source":          func(s *Snapshot) { s.Pending[0].Source = 2 },
		"missing pending": func(s *Snapshot) { s.Pending = nil },
		"unknown cast":    func(s *Snapshot) { s.Pending[0].CastID++ },
		"duplicate":       func(s *Snapshot) { s.Pending = append(s.Pending, s.Pending[0]) },
		"zero line":       func(s *Snapshot) { s.Pending[0].Line = 0 },
		"zero slot":       func(s *Snapshot) { s.Pending[0].Slot = 0 },
		"newer host":      func(s *Snapshot) { s.Host.Revision++ },
		"wrong tick":      func(s *Snapshot) { s.Host.Tick++; s.Round++ },
		"bad balance":     func(s *Snapshot) { s.Host.Charges[1] = -1 },
		"missing owner":   func(s *Snapshot) { delete(s.Host.Charges, 1) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			s := jsonSnapshot(t, original)
			change(&s)
			// Even a fresh envelope checksum cannot bypass semantic checks.
			reseal(t, &s)
			if _, err := Restore(p, s); !errors.Is(err, ErrSnapshot) {
				t.Fatalf("restore=%v", err)
			}
		})
	}
	corrupt := jsonSnapshot(t, original)
	corrupt.Pending[0].Line++
	if _, err := Restore(p, corrupt); !errors.Is(err, ErrSnapshot) {
		t.Fatalf("line checksum=%v", err)
	}
}

func TestStrictTemplateRejectsUnsupportedProgramsBeforeCharges(t *testing.T) {
	base := Definition("skill.test.restricted-control")
	mutate := func(t *testing.T, change func(map[string]any)) []byte {
		t.Helper()
		var doc map[string]any
		if err := json.Unmarshal(base, &doc); err != nil {
			t.Fatal(err)
		}
		change(doc)
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	cases := map[string]func(map[string]any){
		"damage": func(d map[string]any) {
			phase := d["phases"].([]any)[0].(map[string]any)
			phase["on"].(map[string]any)["enter"] = map[string]any{"flow": "sequence", "steps": []any{
				map[string]any{"flow": "effect", "effect": map[string]any{"type": "damage", "target": "$input.target", "amount": 10, "damage_type": "physical"}},
				map[string]any{"flow": "finish"},
			}}
		},
		"zero cost": func(d map[string]any) { d["costs"].([]any)[0].(map[string]any)["amount"] = 0 },
		"expression cost": func(d map[string]any) {
			d["costs"].([]any)[0].(map[string]any)["amount"] = map[string]any{"op": "add", "args": []any{1, 0}}
		},
		"wrong resource": func(d map[string]any) { d["costs"].([]any)[0].(map[string]any)["resource"] = "mana" },
		"range":          func(d map[string]any) { d["input_schema"].(map[string]any)["maximum_range"] = 100 },
		"long window": func(d map[string]any) {
			d["activation"].(map[string]any)["cast_window"].(map[string]any)["windup_ticks"] = 2
		},
		"late commit": func(d map[string]any) {
			d["activation"].(map[string]any)["cast_window"].(map[string]any)["commit_tick"] = 1
		},
		"refund": func(d map[string]any) {
			d["activation"].(map[string]any)["cast_window"].(map[string]any)["refund_before_commit"] = true
		},
		"recovery": func(d map[string]any) {
			d["activation"].(map[string]any)["cast_window"].(map[string]any)["recovery_ticks"] = 1
		},
		"memory": func(d map[string]any) {
			d["memory"] = map[string]any{"flag": map[string]any{"type": "bool", "default": false}}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			p := compileControl(t, mutate(t, change))
			charges := map[w.UnitID]int64{1: 4}
			if c, err := New(p, charges); c != nil || !errors.Is(err, ErrProgram) {
				t.Fatalf("admission=%v,%v", c, err)
			}
			if charges[1] != 4 {
				t.Fatal("unsupported program paid a cost")
			}
		})
	}
	if c, err := New(nil, nil); c != nil || !errors.Is(err, ErrProgram) {
		t.Fatalf("nil program=%v,%v", c, err)
	}
}

func TestRuntimeOwnsCooldown(t *testing.T) {
	p := compileControl(t, definition("skill.test.cooldown-control", "Cooldown", "Controlled cooldown.", 3))
	c, err := New(p, map[w.UnitID]int64{1: 5})
	if err != nil {
		t.Fatal(err)
	}
	startControl(t, c, Binding{Line: 1, Slot: 1, Source: 1, Target: 2})
	if _, err := c.Advance(1); err != nil {
		t.Fatal(err)
	}
	s := snapshotControl(t, c)
	candidate, err := Restore(p, s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := candidate.Start(Binding{Line: 2, Slot: 1, Source: 1, Target: 2}); !errors.Is(err, skill.ErrCooldownActive) {
		t.Fatalf("cooldown=%v", err)
	}
	requireCharge(t, candidate, 1, 4)
	if _, err := candidate.Checkpoint(); !errors.Is(err, ErrDiscard) {
		t.Fatalf("failed candidate reusable=%v", err)
	}
	if _, err := c.Advance(3); err != nil {
		t.Fatal(err)
	}
	startControl(t, c, Binding{Line: 2, Slot: 1, Source: 1, Target: 2})
	requireCharge(t, c, 1, 3)
}

func TestInvalidBindingAndTimeFailBeforePayment(t *testing.T) {
	c, _ := newControl(t)
	invalid := []Binding{
		{CastID: 1, Line: 1, Slot: 1, Source: 1, Target: 2},
		{Line: 0, Slot: 1, Source: 1, Target: 2},
		{Line: 1, Slot: 0, Source: 1, Target: 2},
		{Line: 1, Slot: 1, Source: 1, Target: 1},
		{Line: 1, Slot: 1, Source: 1, Target: 0},
		{Line: 1, Slot: 1, Source: 99, Target: 2},
	}
	for _, b := range invalid {
		if _, err := c.Start(b); !errors.Is(err, ErrBinding) {
			t.Fatalf("binding=%+v err=%v", b, err)
		}
	}
	requireCharge(t, c, 1, 4)
	if _, err := c.Advance(2); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Advance(1); !errors.Is(err, ErrRound) {
		t.Fatalf("backwards=%v", err)
	}
	if _, err := c.Advance(math.MaxUint64); !errors.Is(err, ErrRound) {
		t.Fatalf("overflow=%v", err)
	}
	if _, err := c.Advance(math.MaxInt64); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Start(Binding{Line: 1, Slot: 1, Source: 1, Target: 2}); !errors.Is(err, ErrRound) {
		t.Fatalf("windup overflow=%v", err)
	}
	requireCharge(t, c, 1, 4)
}

func TestInsufficientChargePoisonsCandidateWithoutDeduction(t *testing.T) {
	c, _ := newControl(t)
	if _, err := c.Start(Binding{Line: 1, Slot: 1, Source: 3, Target: 1}); !errors.Is(err, skill.ErrInsufficientResource) {
		t.Fatalf("payment=%v", err)
	}
	requireCharge(t, c, 3, 0)
	if len(c.Pending()) != 0 {
		t.Fatal("failed cast retained as binding")
	}
	if _, err := c.Advance(1); !errors.Is(err, ErrDiscard) {
		t.Fatalf("reused candidate=%v", err)
	}
}

func TestConfigureEnvironmentComposesAndIsIdempotent(t *testing.T) {
	env := skill.DefaultCompileEnvironment()
	originalResource := env.Gameplay.Resources.Entries[0]
	ConfigureEnvironment(&env)
	if env.Gameplay.Resources.Entries[0] != originalResource {
		t.Fatal("existing resource overwritten")
	}
	before, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	ConfigureEnvironment(&env)
	after, err := json.Marshal(env)
	if err != nil || !bytes.Equal(before, after) || env.Digest != skill.AuthorityDigest(env) {
		t.Fatal("non-idempotent environment registration")
	}
	p := compileIn(t, Definition("skill.test.environment-control"), env)
	if _, err := New(p, map[w.UnitID]int64{1: w.MaxStat}); err != nil {
		t.Fatal(err)
	}
	for _, charges := range []map[w.UnitID]int64{{0: 1}, {1: -1}, {1: w.MaxStat + 1}} {
		if _, err := New(p, charges); err == nil {
			t.Fatalf("accepted balances=%v", charges)
		}
	}
	t.Run("conflict", func(t *testing.T) {
		bad := skill.DefaultCompileEnvironment()
		bad.Gameplay.Resources.Entries = append(bad.Gameplay.Resources.Entries, skill.ResourceCatalogEntry{Handle: ResourceHandle, Key: "collision"})
		defer func() {
			if recover() == nil {
				t.Fatal("resource conflict silently accepted")
			}
		}()
		ConfigureEnvironment(&bad)
	})
}

func TestHostPaymentIsAtomicAndEffectsFailClosed(t *testing.T) {
	h, err := newHost(skill.AuthorityIdentity{Revision: "r", Digest: "d"}, map[w.UnitID]int64{1: 3})
	if err != nil {
		t.Fatal(err)
	}
	before := h.snapshot()
	_, err = h.PayCosts(skill.CostPayment{Entity: 1, Entries: []skill.CostEntry{{Handle: ResourceHandle, Amount: 2}, {Handle: ResourceHandle, Amount: 2}}})
	if !errors.Is(err, skill.ErrInsufficientResource) || !reflect.DeepEqual(before, h.snapshot()) {
		t.Fatalf("partial payment=%+v,%v", h.snapshot(), err)
	}
	if _, err := h.Apply(skill.EffectCommand{Payload: skill.DamageCommand{Source: 1, Target: 2, Amount: 10}}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("damage=%v", err)
	}
	if _, err := h.Select(skill.SelectRequest{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("select=%v", err)
	}
	if _, err := h.ReadState(skill.StateReadRequest{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("read state=%v", err)
	}
	if _, err := h.ModifyState(skill.StateMutationCommand{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("modify state=%v", err)
	}
	if _, err := h.StepSpawn(skill.SpawnStepCommand{}, skill.SpawnHostState{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("step spawn=%v", err)
	}
	if _, err := h.StopSpawn(skill.SpawnStopCommand{}, skill.SpawnHostState{}); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("stop spawn=%v", err)
	}
	if !reflect.DeepEqual(before, h.snapshot()) {
		t.Fatal("unsupported operation mutated host")
	}
}
