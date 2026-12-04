//go:build worldtbsperf

// Package effectsbench owns deterministic, public-API-only v2 benchmark fixtures.
// It is not an independent combat-formula oracle.
package effectsbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"sort"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Seed is a public, fixed test seed, never a production combat secret.
const Seed = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func validShape(shape string) bool { return shape == "ring" || shape == "pairs" || shape == "star" }

// BaseUnits returns independent round-zero snapshots, without active effects.
func BaseUnits(shape string, n int) ([]worldtbs.Unit, error) {
	if !validShape(shape) || n < 2 || n > 4096 || n%2 != 0 {
		return nil, fmt.Errorf("effectsbench: shape must be ring|pairs|star; units must be even in 2..4096")
	}
	units := make([]worldtbs.Unit, n)
	for i := range units {
		faction := int32(i%2 + 1)
		if shape == "star" {
			faction = 1
			if i == n-1 {
				faction = 2
			}
		}
		units[i] = worldtbs.Unit{
			ID: worldtbs.UnitID(i + 1), Zone: worldtbs.ZoneID(i%16 + 1), Epoch: 1,
			HP: worldtbs.MaxStat - 1_000_000, MaxHP: worldtbs.MaxStat,
			Power: 1000, Counter: 100, Faction: faction, Actions: 1,
			DamageType: combat.DamageTypePhysical, Armor: 100, Penetration: 40,
			CriticalChanceBP: 5000, CriticalMultiplierBP: 15000, VampBP: 2500, ReflectBP: 1000,
		}
	}
	return units, nil
}

// Plan uses ID order, not caller slice order. Every returned slice is owned.
// It accepts noncontiguous IDs so an independent far pair can share the helper.
func Plan(shape string, units []worldtbs.Unit, id string, round uint64) (worldtbs.Plan, error) {
	if !validShape(shape) || len(units) < 2 || len(units) > 4096 || len(units)%2 != 0 {
		return worldtbs.Plan{}, fmt.Errorf("effectsbench: invalid shape or roster length")
	}
	u := append([]worldtbs.Unit(nil), units...)
	sort.Slice(u, func(i, j int) bool { return u[i].ID < u[j].ID })
	p := worldtbs.Plan{ID: id, Round: round, CombatProfile: worldtbs.SkillCombatV2, CombatSeed: Seed}
	starts := make(map[worldtbs.UnitID]worldtbs.Unit, len(u))
	for i, unit := range u {
		starts[unit.ID] = unit
		p.Members = append(p.Members, worldtbs.Member{ID: unit.ID, Zone: unit.Zone, Epoch: unit.Epoch})
		target := (i + 1) % len(u)
		if shape == "pairs" {
			target = i ^ 1
		}
		if shape == "star" {
			if i == len(u)-1 {
				continue
			}
			target = len(u) - 1
		}
		p.Orders = append(p.Orders, worldtbs.Order{Line: uint64(unit.ID), Slot: 1, Phase: worldtbs.Clash, Source: unit.ID, Target: u[target].ID})
	}
	p, err := worldtbs.NormalizePlan(p)
	if err != nil {
		return worldtbs.Plan{}, err
	}
	if err := worldtbs.ValidateRoster(p, starts); err != nil {
		return worldtbs.Plan{}, err
	}
	return p, nil
}

// StatusIntents emits independent shield(8), true DOT(7), silence(0) instances.
// The caller must supply and include hostile sources in the admission roster.
func StatusIntents(units []worldtbs.Unit, states int, hostileSource func(worldtbs.Unit) worldtbs.UnitID) ([]worldtbs.StatusIntent, error) {
	if states < 0 || states > 16 || len(units) > 4096 {
		return nil, fmt.Errorf("effectsbench: states must be 0..16, recipients <=4096")
	}
	if states > 1 && hostileSource == nil {
		return nil, fmt.Errorf("effectsbench: missing hostile source")
	}
	var out []worldtbs.StatusIntent
	for _, u := range units {
		if err := worldtbs.ValidateUnit(u); err != nil {
			return nil, err
		}
		for j := 0; j < states; j++ {
			s := worldtbs.StatusIntent{ID: uint64(len(out) + 1), Source: u.ID, Target: u.ID, Kind: worldtbs.EffectShield, Amount: 8, Rounds: 1024, DamageType: combat.DamageTypeTrue}
			if j%3 != 0 {
				s.Source = hostileSource(u)
				if s.Source <= 0 || s.Source == u.ID {
					return nil, fmt.Errorf("effectsbench: invalid hostile source for %d", u.ID)
				}
				if j%3 == 1 {
					s.Kind, s.Amount = worldtbs.EffectDOT, 7
				} else {
					s.Kind, s.Amount = worldtbs.EffectSilence, 0
				}
			}
			out = append(out, s)
		}
	}
	return out, nil
}

// Seeded obtains Round1 exclusively through actual v2 engine execution. A fresh
// store for each <=256-recipient block bounds setup's retained history. The two
// external casters leave before the measured plan; persisted DOT source metadata
// legitimately outlives their participation. EffectsState is never synthesized.
func Seeded(ctx context.Context, shape string, n, states int) ([]worldtbs.Unit, worldtbs.Plan, error) {
	if ctx == nil {
		return nil, worldtbs.Plan{}, fmt.Errorf("effectsbench: nil context")
	}
	if states < 0 || states > 16 {
		return nil, worldtbs.Plan{}, fmt.Errorf("effectsbench: states must be 0..16")
	}
	units, err := BaseUnits(shape, n)
	if err != nil {
		return nil, worldtbs.Plan{}, err
	}
	for lo := 0; lo < n; lo += 256 {
		if err := ctx.Err(); err != nil {
			return nil, worldtbs.Plan{}, err
		}
		hi := lo + 256
		if hi > n {
			hi = n
		}
		block := append([]worldtbs.Unit(nil), units[lo:hi]...)
		for faction := int32(1); faction <= 2; faction++ {
			caster := units[lo]
			caster.ID, caster.Faction = worldtbs.UnitID(n)+worldtbs.UnitID(faction), faction
			block = append(block, caster)
		}
		p := worldtbs.Plan{ID: fmt.Sprintf("effects-bootstrap-%d", lo/256), Round: 1, CombatProfile: worldtbs.SkillCombatV2, CombatSeed: Seed}
		for _, u := range block {
			p.Members = append(p.Members, worldtbs.Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
		}
		p.Statuses, err = StatusIntents(block[:hi-lo], states, func(u worldtbs.Unit) worldtbs.UnitID {
			return worldtbs.UnitID(n) + worldtbs.UnitID(3-u.Faction)
		})
		if err != nil {
			return nil, worldtbs.Plan{}, err
		}
		p, err = worldtbs.NormalizePlan(p)
		if err != nil {
			return nil, worldtbs.Plan{}, err
		}
		store, err := worldtbs.NewMemoryStore(block)
		if err != nil {
			return nil, worldtbs.Plan{}, err
		}
		engine, err := worldtbs.NewEngine(worldtbs.Config{ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 1, MaxAttempts: 1, CombatProfile: worldtbs.SkillCombatV2}, store)
		if err != nil {
			return nil, worldtbs.Plan{}, err
		}
		run, err := engine.Submit(ctx, p)
		var out []worldtbs.Outcome
		if err == nil {
			out, err = run.Wait(ctx)
		}
		engine.Close()
		if err != nil {
			return nil, worldtbs.Plan{}, err
		}
		if err := Check(store, p, out); err != nil {
			return nil, worldtbs.Plan{}, err
		}
		for i := lo; i < hi; i++ {
			u, ok := store.Lookup(units[i].ID)
			if !ok || u.Round != 1 {
				return nil, worldtbs.Plan{}, fmt.Errorf("effectsbench: bootstrap missing round1 owner")
			}
			units[i] = u
		}
	}
	p, err := Plan(shape, units, "effects-bench", 2)
	if err != nil {
		return nil, worldtbs.Plan{}, err
	}
	return units, p, nil
}

// Digest hashes exact stable JSON. Engine Results are canonically owner-ordered.
func Digest(out []worldtbs.Outcome) (string, error) {
	data, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

// Check checks publication, lookups, members, round and final handoff. It does
// not claim an independent combat formula oracle. Call after all active plans
// finish: built-in stores must have no pending manifests.
func Check(store worldtbs.SnapshotStore, p worldtbs.Plan, out []worldtbs.Outcome) error {
	rows, complete := store.Results(p.ID)
	if complete || len(rows) != 0 || len(out) != len(p.Members) {
		return fmt.Errorf("effectsbench: completed execution retained or incomplete owned result %s", p.ID)
	}
	members := make(map[worldtbs.UnitID]worldtbs.Member, len(p.Members))
	for _, m := range p.Members {
		members[m.ID] = m
	}
	seen := make(map[worldtbs.UnitID]bool, len(out))
	for _, o := range out {
		m, ok := members[o.Unit.ID]
		if !ok || seen[o.Unit.ID] || o.Unit.Round != p.Round {
			return fmt.Errorf("effectsbench: member/round mismatch for %d", o.Unit.ID)
		}
		seen[o.Unit.ID] = true
		zone, epoch := m.Zone, m.Epoch
		if m.MoveTo != 0 && m.MoveTo != m.Zone {
			zone, epoch = m.MoveTo, m.Epoch+1
		}
		if o.Unit.Zone != zone || o.Unit.Epoch != epoch {
			return fmt.Errorf("effectsbench: handoff mismatch for %d", o.Unit.ID)
		}
		u, ok := store.Lookup(o.Unit.ID)
		if !ok || u != o.Unit {
			return fmt.Errorf("effectsbench: Lookup mismatch for %d", o.Unit.ID)
		}
		if err := worldtbs.ValidateUnit(u); err != nil {
			return err
		}
	}
	if active, ok := store.(interface{ ActivePlans() int }); ok && active.ActivePlans() != 0 {
		return fmt.Errorf("effectsbench: active plans remain after waits")
	}
	return nil
}
