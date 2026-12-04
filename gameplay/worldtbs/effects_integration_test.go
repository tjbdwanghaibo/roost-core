package worldtbs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func effectsIntegrationUnits() []w.Unit {
	return []w.Unit{
		{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 5, MaxHP: 100, Power: 20, Actions: 1, VampBP: 10000},
		{ID: 2, Zone: 2, Epoch: 1, Faction: 2, HP: 100, MaxHP: 100, ReflectBP: 10000},
		{ID: 3, Zone: 3, Epoch: 1, Faction: 2, HP: 100, MaxHP: 100, ReflectBP: 10000},
	}
}

func effectsIntegrationPlan(units []w.Unit, id string, round uint64) w.Plan {
	p := w.Plan{ID: id, Round: round, CombatProfile: w.SkillCombatV2}
	for _, u := range units {
		p.Members = append(p.Members, w.Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
	}
	return p
}

func effectsIntegrationRun(t *testing.T, store w.SnapshotStore, p w.Plan, workers int, compute w.Compute) ([]w.Outcome, error) {
	t.Helper()
	cfg := w.Config{CombatProfile: w.SkillCombatV2, ZoneWorkers: workers, ComputeWorkers: workers, MaxActive: 2, MaxAttempts: 2, Compute: compute}
	if compute != nil {
		cfg.RuleID = w.DefaultEffectsRuleID
	}
	e, err := w.NewEngine(cfg, store)
	if err != nil {
		return nil, err
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	run, err := e.Submit(ctx, p)
	if err != nil {
		return nil, err
	}
	return run.Wait(ctx)
}

func effectsIntegrationJSON(t *testing.T, value any) []byte {
	t.Helper()
	b, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func effectsIntegrationLedgerBytes(t *testing.T, dir string) [][]byte {
	t.Helper()
	var result [][]byte
	for _, file := range []string{"ledger.wal", "ledger.head"} {
		b, err := os.ReadFile(filepath.Join(dir, file))
		if err != nil {
			t.Fatal(err)
		}
		result = append(result, b)
	}
	return result
}

type effectsIntegrationPartial struct {
	w.EffectsStore
	mu        sync.Mutex
	committed int
}

func (s *effectsIntegrationPartial) Commit(id string, row w.Outcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.committed == 1 {
		return errors.New("effects integration: stop after one durable owner")
	}
	if err := s.EffectsStore.Commit(id, row); err != nil {
		return err
	}
	s.committed++
	return nil
}

func TestEffectsIntegrationReflectionDeathChainAcrossWorkers(t *testing.T) {
	units := effectsIntegrationUnits()
	p := effectsIntegrationPlan(units, "effects-partial", 1)
	p.Orders = []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}}
	p.Chains = []w.Chain{{Line: 1, Targets: []w.UnitID{3}, RateBP: 5000}}
	baseline, err := w.NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	want, err := effectsIntegrationRun(t, baseline, p, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	// DefaultCompute caps primary at source HP=5. Reflection kills source
	// before its 5-point vamp can heal. Chain raw=2 does not itself reflect.
	if len(want) != 3 || want[0].Unit.HP != 0 || want[1].Unit.HP != 95 || want[2].Unit.HP != 98 {
		t.Fatalf("wrong explicit combat order: %+v", want)
	}
	store, err := w.NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	got, err := effectsIntegrationRun(t, store, p, 4, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(effectsIntegrationJSON(t, got), effectsIntegrationJSON(t, want)) {
		t.Fatal("parallel result differs from single-worker receipt bytes")
	}
	var computes atomic.Int64
	_, err = effectsIntegrationRun(t, store, p, 2, func(ctx context.Context, task w.Task) (w.Hit, error) {
		computes.Add(1)
		return w.DefaultCompute(ctx, task)
	})
	if err == nil || computes.Load() != 0 || store.ActivePlans() != 0 {
		t.Fatalf("finished round admitted again: %v computes=%d", err, computes.Load())
	}
}

func TestEffectsIntegrationWithdrawnStatusClockAndExpiry(t *testing.T) {
	units := effectsIntegrationUnits()[:2]
	units[0].HP, units[0].VampBP, units[1].ReflectBP = 100, 0, 0
	store, err := w.NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	for round := uint64(1); round <= 4; round++ {
		p := effectsIntegrationPlan(units, fmt.Sprintf("status-clock-%d", round), round)
		if round == 1 {
			p.Statuses = []w.StatusIntent{
				{ID: 1, Source: 1, Target: 1, Kind: w.EffectShield, Amount: 12, Rounds: 2},
				{ID: 2, Source: 1, Target: 2, Kind: w.EffectSilence, Rounds: 2},
				{ID: 3, Source: 1, Target: 2, Kind: w.EffectDOT, Amount: 7, Rounds: 2},
			}
		} else {
			p.Withdrawn = []w.UnitID{1, 2}
		}
		rows, err := effectsIntegrationRun(t, store, p, 3, nil)
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if len(rows) != 2 {
			t.Fatal("withdrawn status owners were dropped")
		}
		units = []w.Unit{rows[0].Unit, rows[1].Unit}
		wantHP := []int64{100, 93, 86, 86}[round-1]
		wantShield := int64(12)
		if round == 4 {
			wantShield = 0
		}
		if units[1].HP != wantHP || units[0].Shield != wantShield || units[0].Round != round || units[1].Round != round {
			t.Fatalf("round %d wrong status timing/pools: %+v", round, units)
		}
		silenced, err := w.EffectsSilenced(units[1])
		if err != nil || silenced != (round == 2 || round == 3) {
			t.Fatalf("round %d silence=%v err=%v", round, silenced, err)
		}
		for _, u := range units {
			if got, ok := store.Lookup(u.ID); !ok || got != u {
				t.Fatal("status snapshot differs from accepted result")
			}
		}
	}
}

type effectsIntegrationNotify struct {
	w.EffectsStore
	committed chan struct{}
	once      sync.Once
}

func (s *effectsIntegrationNotify) Commit(id string, row w.Outcome) error {
	if err := s.EffectsStore.Commit(id, row); err != nil {
		return err
	}
	if row.Unit.ID == 4 {
		s.once.Do(func() { close(s.committed) })
	}
	return nil
}

func TestEffectsIntegrationIndependentFrontsDoNotShareRuntimeLock(t *testing.T) {
	units := []w.Unit{
		{ID: 1, Zone: 1, Epoch: 1, Faction: 1, HP: 100, MaxHP: 100, Power: 5, Actions: 1},
		{ID: 2, Zone: 2, Epoch: 1, Faction: 2, HP: 100, MaxHP: 100},
		{ID: 3, Zone: 3, Epoch: 1, Faction: 1, HP: 100, MaxHP: 100, Power: 5, Actions: 1},
		{ID: 4, Zone: 4, Epoch: 1, Faction: 2, HP: 100, MaxHP: 100},
	}
	p := effectsIntegrationPlan(units, "parallel-effects-fronts", 1)
	p.Orders = []w.Order{{Line: 1, Slot: 1, Phase: w.Clash, Source: 1, Target: 2}, {Line: 2, Slot: 1, Phase: w.Clash, Source: 3, Target: 4}}
	store, err := w.NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	observed := &effectsIntegrationNotify{EffectsStore: store, committed: make(chan struct{})}
	blocked, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	compute := func(ctx context.Context, task w.Task) (w.Hit, error) {
		if task.Key.Line == 1 {
			close(blocked)
			select {
			case <-release:
			case <-ctx.Done():
				return w.Hit{}, ctx.Err()
			}
		}
		return w.DefaultCompute(ctx, task)
	}
	e, err := w.NewEngine(w.Config{CombatProfile: w.SkillCombatV2, RuleID: w.DefaultEffectsRuleID, ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 1, MaxAttempts: 1, Compute: compute}, observed)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run, err := e.Submit(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("first front did not start")
	}
	select {
	case <-observed.committed:
	case <-ctx.Done():
		t.Fatal("independent front could not commit while another compute was blocked")
	}
	if u, _ := store.Lookup(4); u.HP != 95 || u.Round != 1 {
		t.Fatal("second front did not publish its own state", u)
	}
	unblock()
	rows, err := run.Wait(ctx)
	if err != nil || len(rows) != 4 {
		t.Fatalf("final collection: %v %+v", err, rows)
	}
}

func TestEffectsIntegrationLegacyRejectsAndOwnerNeedsSealedProof(t *testing.T) {
	units := effectsIntegrationUnits()
	store, err := w.NewMemoryStore(units)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"", w.SkillCombatV1} {
		p := effectsIntegrationPlan(units, "wrong-profile", 1)
		p.CombatProfile = profile
		if _, err := store.Begin(p); err == nil {
			t.Fatalf("old profile %q silently admitted effects attributes", profile)
		}
	}
	p := effectsIntegrationPlan(units, "needs-proof", 1)
	if _, err := store.Begin(p); err != nil {
		t.Fatal(err)
	}
	u := units[0]
	u.Round = 1
	if err := store.Commit(p.ID, w.Outcome{Unit: u}); err == nil {
		t.Fatal("v2 owner published without causal proof")
	}
	if e, err := w.NewEngine(w.Config{CombatProfile: w.SkillCombatV2, ZoneWorkers: 1, ComputeWorkers: 1, MaxActive: 1, MaxAttempts: 1, DirectSiegeCommit: true}, store); err == nil {
		e.Close()
		t.Fatal("unsafe legacy siege shortcut silently enabled in v2")
	}
}
