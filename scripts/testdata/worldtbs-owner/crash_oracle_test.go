package handler_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"

	state "example.com/worldtbs-owner-check/game/modules/worldtbsstate"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Independently derive the business projection from the original authority and
// commands actually submitted. Never use state.Apply or read-back as the oracle.
func deriveOwnerExpected(t *testing.T, before ownerRows, committed []state.CommitRequest) ownerRows {
	t.Helper()
	expected := ownerRows{}
	for id, row := range before {
		expected[id] = row
	}
	for _, req := range committed {
		found := false
		for unique, row := range expected {
			if row.State.Unit.ID != req.Commit.Before.ID {
				continue
			}
			found = true
			if row.Revision != req.ExpectedRevision || row.State.Unit != req.Commit.Before || row.State.Charge != req.Commit.ChargeBefore || row.State.Generation != req.Generation || row.State.Executor != req.Executor {
				t.Fatal("commit input differs from prior authority")
			}
			if req.Commit.Outcome.Unit.ID != row.State.Unit.ID || req.Commit.Outcome.Unit.Round != 2 {
				t.Fatal("wrong candidate identity/round")
			}
			data, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(data)
			row.State.Unit = req.Commit.Outcome.Unit
			row.State.Charge = req.Commit.ChargeAfter
			row.Revision++
			row.State.Last = state.Receipt{Key: state.Key{BattleID: req.Commit.BattleID, Round: 2, UnitID: row.State.Unit.ID}, Digest: hex.EncodeToString(digest[:]), ExpectedRevision: req.ExpectedRevision, Revision: row.Revision}
			expected[unique] = row
		}
		if !found {
			t.Fatal("committed unknown owner")
		}
	}
	return expected
}

// Explicit fixture schema; the exported BuffContainerState is data only. These
// checks call no FreshBattleUnits, resolver, BuffContainer.Tick or transition.
type oracleExtra struct {
	Instance    combat.BuffInstanceID `json:"i"`
	Kind        string                `json:"k"`
	Intent      uint64                `json:"c"`
	Amount      int64                 `json:"a,omitempty"`
	Balance     int64                 `json:"b,omitempty"`
	DamageType  combat.DamageType     `json:"d,omitempty"`
	Penetration int64                 `json:"p,omitempty"`
}
type oracleEffects struct {
	Version uint8                     `json:"v"`
	Buffs   combat.BuffContainerState `json:"buffs"`
	Extras  []oracleExtra             `json:"extras,omitempty"`
}

func decodeOracleEffects(t *testing.T, u w.Unit) oracleEffects {
	t.Helper()
	var e oracleEffects
	if err := json.Unmarshal([]byte(u.EffectsState), &e); err != nil {
		t.Fatal(err)
	}
	if e.Version != 1 || len(e.Extras) != len(e.Buffs.Active) {
		t.Fatal("unexpected fixture effects schema")
	}
	for i, x := range e.Extras {
		if x.Instance != e.Buffs.Active[i].Instance {
			t.Fatal("unaligned fixture effects")
		}
	}
	return e
}
func encodeOracleEffects(t *testing.T, e oracleEffects) string {
	t.Helper()
	data, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func oracleRebase(t *testing.T, original w.Unit, baseline uint64) w.Unit {
	t.Helper()
	result := original
	e := decodeOracleEffects(t, original)
	shift := int64(baseline) - int64(original.Round)
	for i := range e.Buffs.Active {
		e.Buffs.Active[i].AppliedTick += shift
		e.Buffs.Active[i].DueTick += shift
	}
	result.Round = baseline
	result.EffectsState = encodeOracleEffects(t, e)
	return result
}

// Fixed scenario: one TRUE DOT with raw amount 9/7/5 and at most one shield;
// no armor, crit, deaths, healing, new statuses or attacks. Integer subtraction
// is an independent oracle for every unit field and every resulting event.
func oracleEmptyRound(t *testing.T, u w.Unit, round uint64, dotAmount int64) w.Outcome {
	t.Helper()
	if u.Round+1 != round || u.HP < 100 || u.Armor != 0 || u.MagicResistance != 0 || u.VampBP != 0 || u.ReflectBP != 0 {
		t.Fatal("oracle used outside its fixed fixture")
	}
	e := decodeOracleEffects(t, u)
	out := w.Outcome{Unit: u}
	out.Unit.Round = round
	emit := func(kind string, source int64, id combat.BuffInstanceID, amount int64) {
		out.Facts = append(out.Facts, w.Fact{Round: round, Unit: u.ID, Source: w.UnitID(source), Effect: uint64(id), Kind: kind, Amount: amount, Stage: "open"})
	}
	kept := e
	kept.Buffs.Active = nil
	kept.Extras = nil
	for i, buff := range e.Buffs.Active {
		extra := e.Extras[i]
		if buff.DueTick <= int64(round) {
			amount := int64(1)
			if extra.Kind == w.EffectShield {
				amount = extra.Balance
				out.Unit.Shield -= amount
			}
			emit(w.FactEffectExpired, buff.Source, buff.Instance, amount)
			continue
		}
		kept.Buffs.Active = append(kept.Buffs.Active, buff)
		kept.Extras = append(kept.Extras, extra)
	}
	dots := 0
	for i, buff := range kept.Buffs.Active {
		extra := kept.Extras[i]
		if extra.Kind == w.EffectShield {
			continue
		}
		if extra.Kind != w.EffectDOT || extra.Amount != dotAmount || extra.DamageType != combat.DamageTypeTrue || extra.Penetration != 0 || buff.AppliedTick > int64(round) {
			t.Fatal("wrong fixed DOT state")
		}
		dots++
		emit(w.FactEffectDOTAttempt, buff.Source, buff.Instance, dotAmount)
		absorbed := min(out.Unit.Shield, dotAmount)
		damage := dotAmount - absorbed
		out.Unit.Shield -= absorbed
		out.Unit.HP -= damage
		remaining := absorbed
		for j := range kept.Extras {
			if kept.Extras[j].Kind == w.EffectShield {
				used := min(remaining, kept.Extras[j].Balance)
				kept.Extras[j].Balance -= used
				remaining -= used
			}
		}
		if remaining != 0 {
			t.Fatal("unexpected intrinsic shield")
		}
		if absorbed > 0 {
			emit(w.FactEffectDOTShield, buff.Source, buff.Instance, absorbed)
		}
		if damage > 0 {
			emit(w.FactEffectDOTDamage, buff.Source, buff.Instance, damage)
		}
	}
	if dots != 1 {
		t.Fatal("expected exactly one persistent DOT")
	}
	out.Unit.EffectsState = encodeOracleEffects(t, kept)
	return out
}
func assertOracleOutcome(t *testing.T, got, want w.Outcome) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fresh outcome differs from independent HP/shield/TTL/events oracle\ngot=%+v\nwant=%+v", got, want)
	}
}
