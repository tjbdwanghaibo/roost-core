package worldtbs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

func coreEffectsFixture(t *testing.T) (Plan, []Unit) {
	t.Helper()
	units := []Unit{
		{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 100, MaxHP: 100, Power: 20, Actions: 2},
		{ID: 2, Zone: 2, Epoch: 1, Faction: 2, HP: 100, MaxHP: 100, Power: 10, Actions: 2},
		{ID: 3, Zone: 3, Epoch: 1, Faction: 2, HP: 100, MaxHP: 100},
		{ID: 4, Zone: 4, Epoch: 1, Faction: 1, HP: 100, MaxHP: 100},
	}
	p := Plan{ID: "core-effects", Round: 1, CombatProfile: SkillCombatV2, Orders: []Order{{Line: 1, Slot: 1, Phase: Clash, Source: 1, Target: 2}}, Chains: []Chain{{Line: 1, Targets: []UnitID{3}, RateBP: 5000}}, Statuses: []StatusIntent{{ID: 1, Source: 1, Target: 4, Kind: EffectShield, Amount: 10, Rounds: 2}}}
	for _, u := range units {
		p.Members = append(p.Members, Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
	}
	var err error
	p, err = NormalizePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	return p, units
}

func coreEffectsStarts(units []Unit) map[UnitID]Unit {
	out := make(map[UnitID]Unit, len(units))
	for _, u := range units {
		out[u.ID] = u
	}
	return out
}

func TestCoreEffectsNormalizeIdentityAndDetachedCopies(t *testing.T) {
	p, _ := coreEffectsFixture(t)
	p.Statuses = append(p.Statuses, StatusIntent{ID: 2, Source: 1, Target: 2, Kind: EffectSilence, Rounds: 1})
	slices.Reverse(p.Statuses)
	slices.Reverse(p.Members)
	q, err := NormalizePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	if q.Statuses[0].ID != 1 || q.Members[0].ID != 1 || q.RuleID != DefaultEffectsRuleID {
		t.Fatal("noncanonical effects plan")
	}
	before := agendaCopy(q)
	p.Chains[0].Targets[0] = 4
	p.Statuses[0].Rounds = 3
	p.Members[0].MoveTo = 9
	if !sameEnginePlan(before, q) {
		t.Fatal("normalization retained caller slices")
	}
	for _, mutate := range []func(*Plan){
		func(p *Plan) { p.Chains[0].Targets[0] = 4 },
		func(p *Plan) { p.Chains[0].RateBP++ },
		func(p *Plan) { p.Statuses[0].Amount++ },
		func(p *Plan) { p.Statuses[0].DamageType = combat.DamageTypePhysical },
		func(p *Plan) { p.Withdrawn = []UnitID{4} },
	} {
		copy := agendaCopy(q)
		mutate(&copy)
		if sameEnginePlan(q, copy) {
			t.Fatal("effects field missing from identity")
		}
		if !sameEnginePlan(q, before) {
			t.Fatal("agendaCopy aliases nested data")
		}
	}
	a, err := NewAgenda(2)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Schedule(1, q); err != nil {
		t.Fatal(err)
	}
	copy, _, _, _ := a.Inspect(q.ID)
	copy.Chains[0].Targets[0] = 4
	copy.Statuses[0].Rounds++
	again, _, _, _ := a.Inspect(q.ID)
	if !sameEnginePlan(q, again) {
		t.Fatal("Inspect aliases effects")
	}
}

func TestCoreEffectsFrontsAndPendingCopies(t *testing.T) {
	p, units := coreEffectsFixture(t)
	p.Statuses = nil
	p.Withdrawn = []UnitID{4}
	fronts := effectsFronts(p)
	if len(fronts) != 2 || len(fronts[0].Members) != 3 || fronts[0].Members[0].ID != 1 || fronts[1].Members[0].ID != 4 || !slices.Equal(fronts[1].Withdrawn, []UnitID{4}) {
		t.Fatalf("wrong partition: %+v", fronts)
	}
	fronts[0].Chains[0].Targets[0] = 4
	if p.Chains[0].Targets[0] != 3 {
		t.Fatal("front aliases chain targets")
	}
	s, err := NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin(p); err != nil {
		t.Fatal(err)
	}
	pending := s.PendingPlansForTest()
	pending[0].Chains[0].Targets[0] = 4
	pending[0].Withdrawn[0] = 3
	if !sameEnginePlan(p, s.PendingPlansForTest()[0]) {
		t.Fatal("PendingPlans aliases nested effects")
	}
}

func TestCoreEffectsAdmissionTable(t *testing.T) {
	base, units := coreEffectsFixture(t)
	cases := []struct {
		name    string
		change  func(*Plan, map[UnitID]Unit)
		wantErr bool
	}{
		{"v2", func(*Plan, map[UnitID]Unit) {}, false},
		{"legacy manifest", func(p *Plan, _ map[UnitID]Unit) { p.CombatProfile = ""; p.RuleID = "" }, true},
		{"v1 units", func(p *Plan, _ map[UnitID]Unit) {
			p.CombatProfile = SkillCombatV1
			p.RuleID = ""
			p.Statuses = nil
			p.Chains = nil
		}, true},
		{"round jump", func(p *Plan, _ map[UnitID]Unit) { p.Round = 2 }, true},
		{"missing maxhp", func(_ *Plan, s map[UnitID]Unit) { u := s[1]; u.MaxHP = 0; s[1] = u }, true},
		{"withdraw source", func(p *Plan, _ map[UnitID]Unit) { p.Withdrawn = []UnitID{1} }, true},
		{"withdraw status target", func(p *Plan, _ map[UnitID]Unit) { p.Withdrawn = []UnitID{4} }, true},
		{"withdraw chain target", func(p *Plan, _ map[UnitID]Unit) { p.Withdrawn = []UnitID{3} }, true},
		{"dead chain target retained", func(_ *Plan, s map[UnitID]Unit) { u := s[3]; u.HP = 0; s[3] = u }, false},
		{"dead status target retained", func(_ *Plan, s map[UnitID]Unit) { u := s[4]; u.HP = 0; s[4] = u }, false},
		{"dead status source retained", func(p *Plan, s map[UnitID]Unit) { p.Orders = nil; p.Chains = nil; u := s[1]; u.HP = 0; s[1] = u }, false},
		{"dead order source", func(_ *Plan, s map[UnitID]Unit) { u := s[1]; u.HP = 0; s[1] = u }, true},
		{"dead order target", func(_ *Plan, s map[UnitID]Unit) { u := s[2]; u.HP = 0; s[2] = u }, true},
		{"hostile shield", func(p *Plan, _ map[UnitID]Unit) { p.Statuses[0].Target = 2 }, true},
		{"friendly dot", func(p *Plan, _ map[UnitID]Unit) { p.Statuses[0].Kind = EffectDOT }, true},
		{"city dot", func(p *Plan, s map[UnitID]Unit) {
			p.Statuses[0].Kind = EffectDOT
			p.Statuses[0].Target = 3
			p.Chains = nil
			u := s[3]
			u.City = true
			s[3] = u
		}, true},
		{"root repeated", func(p *Plan, _ map[UnitID]Unit) { p.Chains[0].Targets = []UnitID{2} }, true},
		{"source repeated", func(p *Plan, _ map[UnitID]Unit) { p.Chains[0].Targets = []UnitID{1} }, true},
		{"too many hops", func(p *Plan, _ map[UnitID]Unit) { p.Chains[0].Targets = []UnitID{3, 3, 3, 3, 3} }, true},
		{"duplicate status", func(p *Plan, _ map[UnitID]Unit) { p.Statuses = append(p.Statuses, p.Statuses[0]) }, true},
		{"duplicate withdrawn", func(p *Plan, _ map[UnitID]Unit) { p.Statuses = nil; p.Withdrawn = []UnitID{4, 4} }, true},
		{"silence amount", func(p *Plan, _ map[UnitID]Unit) { p.Statuses[0].Kind = EffectSilence; p.Statuses[0].Target = 2 }, true},
		{"unbounded duration", func(p *Plan, _ map[UnitID]Unit) { p.Statuses[0].Rounds = 1025 }, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := agendaCopy(base)
			s := coreEffectsStarts(units)
			tc.change(&p, s)
			err := ValidateRoster(p, s)
			if (err != nil) != tc.wantErr {
				t.Fatalf("ValidateRoster error=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestCoreEffectsOldProfilesRejectManifestAndFactExtensions(t *testing.T) {
	for _, profile := range []string{"", SkillCombatV1} {
		for _, change := range []func(*Plan){
			func(p *Plan) {
				p.Statuses = []StatusIntent{{ID: 1, Source: 1, Target: 1, Kind: EffectShield, Amount: 1, Rounds: 1}}
			},
			func(p *Plan) { p.Chains = []Chain{{Line: 1, Targets: []UnitID{2}, RateBP: 1}} },
			func(p *Plan) { p.Withdrawn = []UnitID{1} },
		} {
			p := Plan{ID: "old-manifest", Round: 1, CombatProfile: profile, Members: []Member{{ID: 1, Zone: 1, Epoch: 1}}}
			change(&p)
			if _, err := NormalizePlan(p); err == nil {
				t.Fatalf("old profile %q accepted manifest extension", profile)
			}
		}
		for _, change := range []func(*Fact){
			func(f *Fact) { f.Stage = "primary" }, func(f *Fact) { f.Effect = 1 }, func(f *Fact) { f.Hop = 1 }, func(f *Fact) { f.Cause = "primary" },
		} {
			units := []Unit{{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 10, Power: 1, Actions: 1}, {ID: 2, Zone: 2, Epoch: 1, Faction: 2, HP: 10}}
			p := Plan{ID: "old-fact", Round: 1, CombatProfile: profile, Members: []Member{{ID: 1, Zone: 1, Epoch: 1}, {ID: 2, Zone: 2, Epoch: 1}}, Orders: []Order{{Line: 1, Slot: 1, Phase: Clash, Source: 1, Target: 2}}}
			p, err := NormalizePlan(p)
			if err != nil {
				t.Fatal(err)
			}
			s, err := NewMemoryStore(units)
			if err != nil {
				t.Fatal(err)
			}
			starts, err := s.Begin(p)
			if err != nil {
				t.Fatal(err)
			}
			u := starts[2]
			u.Round = 1
			rules, err := newCombatRules(p, starts)
			if err != nil {
				t.Fatal(err)
			}
			frame, facts, _, err := foldPrimaryCombat(phaseFrame{Unit: u}, Clash, []Hit{{Key: TaskKey{Plan: p.ID, Round: 1, Phase: Clash, Line: 1}, Source: 1, Target: 2, Damage: 1}}, map[UnitID]int32{1: 1, 2: 2}, rules)
			if err != nil || len(facts) == 0 {
				t.Fatalf("legacy fixture %v", err)
			}
			change(&facts[0])
			bad := Outcome{Unit: frame.Unit, Facts: facts}
			if err := s.Commit(p.ID, bad); err == nil {
				t.Fatalf("old profile %q accepted fact extension", profile)
			}
		}
	}
}

func TestCoreEffectsProofProjectionIdempotencyAndBudget(t *testing.T) {
	p, units := coreEffectsFixture(t)
	s, err := NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := s.Begin(p)
	if err != nil {
		t.Fatal(err)
	}
	out, tape, err := resolveEffects(context.Background(), p, starts, DefaultCompute)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Commit(p.ID, out[0]); err == nil {
		t.Fatal("unproved outcome committed")
	}
	proof := EffectsSettlement{Front: 1, Proposals: tape}
	if err := s.SealEffects(p.ID, proof); err != nil {
		t.Fatal(err)
	}
	if err := s.SealEffects(p.ID, proof); err != nil {
		t.Fatalf("active proof not idempotent: %v", err)
	}
	bad := proof
	bad.Proposals = cloneEffectsTape(tape)
	bad.Proposals[0].Damage++
	if err := s.SealEffects(p.ID, bad); err == nil {
		t.Fatal("divergent proof accepted")
	}
	fake := cloneEffectsOutcome(out[0])
	fake.Unit.HP--
	if err := s.Commit(p.ID, fake); err == nil {
		t.Fatal("unproved projection accepted")
	}
	for _, o := range out {
		if err := s.Commit(p.ID, o); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := s.Results(p.ID); !ok {
		t.Fatal("incomplete proof settlement")
	}
	tooSmall, err := NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	tooSmall.limit = tooSmall.charged + effectsPlanCost(p) - 1
	if _, err := tooSmall.Begin(p); !errors.Is(err, ErrStoreFull) {
		t.Fatalf("proof reservation not charged: %v", err)
	}
	if len(tooSmall.held) != 0 || len(tooSmall.plans) != 0 {
		t.Fatal("budget rejection reserved units")
	}
}

func TestCoreEffectsLegacyBytesAndDomain(t *testing.T) {
	legacy := Unit{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 10}
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"MaxHP", "VampBP", "ReflectBP", "EffectsState"} {
		if strings.Contains(string(data), field) {
			t.Fatalf("legacy encoded %s", field)
		}
	}
	p := Plan{ID: "domain", RuleID: "custom-domain", Round: 1, CombatProfile: SkillCombatV1, CombatSeed: strings.Repeat("01", 32)}
	v1, err := newCombatRules(p, map[UnitID]Unit{1: legacy})
	if err != nil {
		t.Fatal(err)
	}
	p.CombatProfile = SkillCombatV2
	v2, err := newCombatRules(p, map[UnitID]Unit{1: legacy})
	if err != nil {
		t.Fatal(err)
	}
	if v1.key == v2.key {
		t.Fatal("v2 reused v1 random domain")
	}
	for _, profile := range []string{"", SkillCombatV1} {
		p := Plan{ID: "reject-fields", Round: 1, CombatProfile: profile, Members: []Member{{ID: 1, Zone: 1, Epoch: 1}}}
		withEffects := legacy
		withEffects.MaxHP = 10
		if err := ValidateRoster(p, map[UnitID]Unit{1: withEffects}); err == nil {
			t.Fatal("old profile accepted new attrs")
		}
	}
}

type coreEffectsSnapshotOnly struct{ SnapshotStore }

func TestCoreEffectsEngineRejectsUnsupportedBeforeBegin(t *testing.T) {
	_, units := coreEffectsFixture(t)
	s, err := NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{CombatProfile: SkillCombatV2, ZoneWorkers: 1, ComputeWorkers: 1, MaxActive: 1, MaxAttempts: 1}
	if _, err := NewEngine(cfg, coreEffectsSnapshotOnly{s}); err == nil {
		t.Fatal("v2 accepted SnapshotStore only")
	}
	cfg.DirectSiegeCommit = true
	if _, err := NewEngine(cfg, s); err == nil {
		t.Fatal("v2 accepted fast siege")
	}
	if len(s.plans) != 0 || len(s.held) != 0 {
		t.Fatal("upfront rejection touched store")
	}
}

func TestCoreEffectsGraphCPUAndOwnerBarrier(t *testing.T) {
	p, units := coreEffectsFixture(t)
	s, err := NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	starts, err := s.Begin(p)
	if err != nil {
		t.Fatal(err)
	}
	x := &execution{plan: p}
	e := &Engine{store: s, cfg: Config{MaxAttempts: 1, Compute: DefaultCompute}}
	roots := e.buildEffectsGraph(x, starts)
	if len(roots) != 1 || !roots[0].cpu || roots[0].task != nil {
		t.Fatalf("front is not explicit CPU root: %+v", roots)
	}
	for _, owner := range roots[0].next {
		if owner.cpu || !owner.fast || owner.wait != 1 || len(owner.next) != 1 || !owner.next[0].collect {
			t.Fatal("owner commit lacks front barrier")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := roots[0].work(ctx); err != nil {
		t.Fatal(err)
	}
	for _, owner := range roots[0].next {
		if err := owner.work(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, done := s.Results(p.ID); !done {
		t.Fatal("owner graph incomplete")
	}
}
