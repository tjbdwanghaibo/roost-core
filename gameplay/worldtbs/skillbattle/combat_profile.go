package skillbattle

import (
	"fmt"
	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

func combatRuleID(program *skill.Program, profile string) string {
	if profile == w.SkillCombatV2 {
		return "worldtbs.skillvolley.combat2." + skill.Inspect(program).Identity.GameplayDigest
	}
	if profile == w.SkillCombatV1 {
		return "worldtbs.skillvolley.combat1." + skill.Inspect(program).Identity.GameplayDigest
	}
	return ruleID(program)
}

// validateCombatRoster uses the core's pure admission rules rather than copying
// its attribute/profile/seed policy. The probe never reaches a store and has no
// orders. Reset only detached round values: this checks the entire campaign's
// static roster, including withdrawn/dead units and initial/host-only states,
// independently of the candidate's current round (checked during prepare).
func validateCombatRoster(units []w.Unit, profile, seed string) error {
	probe := w.Plan{ID: "skillbattle_combat_probe", Round: 1, CombatProfile: profile, CombatSeed: seed}
	starts := make(map[w.UnitID]w.Unit, len(units))
	for _, unit := range units {
		probe.Members = append(probe.Members, w.Member{ID: unit.ID, Zone: unit.Zone, Epoch: unit.Epoch})
		if profile == w.SkillCombatV2 {
			// Preserve the state payload's real time domain; v2 members advance
			// every round, including withdrawn/dead units.
			if unit.Round == ^uint64(0) {
				return fmt.Errorf("skillbattle: effects round overflow")
			}
			probe.Round = unit.Round + 1
		} else {
			unit.Round = 0
		}
		starts[unit.ID] = unit
	}
	return w.ValidateRoster(probe, starts)
}
