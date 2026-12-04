package worldtbs

import (
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"
)

// ValidateCombatProfile checks the versioned rule selector and seed encoding.
// The seed may be absent for armor-only plans, but ValidateRoster additionally
// requires it whenever any participant has a positive critical chance. Empty
// profile means legacy rules and does not accept a seed. No seed is synthesized.
func ValidateCombatProfile(profile, seed string) error {
	switch profile {
	case "":
		if seed != "" {
			return fmt.Errorf("worldtbs: combat seed requires an explicit profile")
		}
		return nil
	case SkillCombatV1, SkillCombatV2:
	default:
		return fmt.Errorf("worldtbs: unsupported combat profile %q", profile)
	}
	if seed == "" {
		return nil
	}
	if len(seed) != 64 {
		return fmt.Errorf("worldtbs: combat seed must be 64 lowercase hexadecimal digits")
	}
	for _, c := range seed {
		if !(c >= '0' && c <= '9') && !(c >= 'a' && c <= 'f') {
			return fmt.Errorf("worldtbs: combat seed must be 64 lowercase hexadecimal digits")
		}
	}
	return nil
}

func defaultRuleForProfile(profile string) string {
	if profile == SkillCombatV2 {
		return DefaultEffectsRuleID
	}
	if profile == SkillCombatV1 {
		return DefaultCombatRuleID
	}
	return DefaultRuleID
}

func validateCombatRuleID(profile, rule string) error {
	if rule == DefaultCombatRuleID && profile != SkillCombatV1 || rule == DefaultEffectsRuleID && profile != SkillCombatV2 || profile != "" && rule == DefaultRuleID {
		return fmt.Errorf("worldtbs: reserved rule ID does not match combat profile")
	}
	return nil
}

func hasCombatAttributes(u Unit) bool {
	return u.DamageType != combat.DamageTypeTrue || u.Armor != 0 || u.MagicResistance != 0 || u.Penetration != 0 || u.CriticalChanceBP != 0 || u.CriticalMultiplierBP != 0
}

func validateCombatAttributes(u Unit) error {
	if u.DamageType > combat.DamageTypeMagical || !inStatRange(u.Armor) || !inStatRange(u.MagicResistance) || !inStatRange(u.Penetration) || !inStatRange(u.CriticalMultiplierBP) || u.CriticalChanceBP < 0 || u.CriticalChanceBP > combat.BasisPointScale {
		return fmt.Errorf("worldtbs: invalid combat attributes for %d", u.ID)
	}
	return nil
}
