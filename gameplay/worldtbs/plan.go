package worldtbs

import (
	"cmp"
	"fmt"
	"math"
	"slices"
)

// MaxPlanID is a byte limit, not a rune count. IDs are portable single names:
// ASCII letters, digits, '-' and '_', optionally separated by single dots.
const MaxPlanID = 128

func validPlanID(id string) bool {
	if len(id) == 0 || len(id) > MaxPlanID {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_':
		case c == '.' && i != 0 && i != len(id)-1 && id[i-1] != '.':
		default:
			return false
		}
	}
	return true
}

func validPhase(p Phase) bool { return p >= Intercept && p <= Siege }

func validatePlan(p Plan) error {
	// Never use unbounded caller-supplied lengths as allocation hints.
	if len(p.Members) < 1 || len(p.Members) > MaxMembers || len(p.Orders) > MaxOrders {
		return fmt.Errorf("worldtbs: invalid manifest size: %d members, %d orders", len(p.Members), len(p.Orders))
	}
	if !validPlanID(p.ID) || p.Round == 0 {
		return fmt.Errorf("worldtbs: invalid plan ID or round")
	}
	if p.RuleID != "" && !validPlanID(p.RuleID) {
		return fmt.Errorf("worldtbs: invalid rule ID")
	}
	if err := ValidateCombatProfile(p.CombatProfile, p.CombatSeed); err != nil {
		return err
	}
	if err := validateCombatRuleID(p.CombatProfile, p.RuleID); err != nil {
		return err
	}
	members := make(map[UnitID]struct{}, len(p.Members))
	for _, m := range p.Members {
		if m.ID <= 0 || m.Zone <= 0 || m.Epoch == 0 || m.MoveTo < 0 {
			return fmt.Errorf("worldtbs: invalid member %d", m.ID)
		}
		if _, exists := members[m.ID]; exists {
			return fmt.Errorf("worldtbs: duplicate member %d", m.ID)
		}
		members[m.ID] = struct{}{}
	}
	type sourceSlot struct {
		id   UnitID
		slot uint16
	}
	spent := make(map[sourceSlot]struct{}, len(p.Orders))
	lines := make(map[uint64]struct{}, len(p.Orders))
	for _, o := range p.Orders {
		if !validPhase(o.Phase) || o.Line == 0 || o.Slot == 0 || o.Source == o.Target {
			return fmt.Errorf("worldtbs: invalid order on line %d", o.Line)
		}
		if _, ok := members[o.Source]; !ok {
			return fmt.Errorf("worldtbs: undeclared source %d", o.Source)
		}
		if _, ok := members[o.Target]; !ok {
			return fmt.Errorf("worldtbs: undeclared target %d", o.Target)
		}
		if _, exists := lines[o.Line]; exists {
			return fmt.Errorf("worldtbs: duplicate line %d", o.Line)
		}
		key := sourceSlot{o.Source, o.Slot}
		if _, exists := spent[key]; exists {
			return fmt.Errorf("worldtbs: source %d reused slot %d", o.Source, o.Slot)
		}
		lines[o.Line] = struct{}{}
		spent[key] = struct{}{}
	}
	return validateEffectsPlan(p)
}

// NormalizePlan 校验封口清单后返回独占切片；空订单统一为 nil，使重放身份与输入排列无关。
func NormalizePlan(p Plan) (Plan, error) {
	if err := validatePlan(p); err != nil {
		return Plan{}, err
	}
	// 空规则名与显式默认规则是同一份清单；自定义版本则是重放身份的一部分。
	if p.RuleID == "" {
		p.RuleID = defaultRuleForProfile(p.CombatProfile)
	}
	p.Members = append([]Member(nil), p.Members...)
	p.Orders = append([]Order(nil), p.Orders...)
	slices.SortFunc(p.Members, func(a, b Member) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(p.Orders, func(a, b Order) int {
		return cmp.Or(cmp.Compare(a.Phase, b.Phase), cmp.Compare(a.Source, b.Source), cmp.Compare(a.Slot, b.Slot), cmp.Compare(a.Line, b.Line))
	})
	p = normalizeEffectsPlan(p)
	return p, nil
}

func inStatRange(v int64) bool { return v >= 0 && v <= MaxStat }

// ValidateUnit 校验快照数值；HP=0、Actions=0 和初始 Round=0 均合法。
func ValidateUnit(u Unit) error {
	return validateUnitUsing(u, nil)
}

// validateUnitUsing always checks the CURRENT scalar snapshot. A decoder can
// only reuse immutable parsed state; it never certifies an entire Unit.
func validateUnitUsing(u Unit, decoder *effectsDecoder) error {
	if u.ID <= 0 || u.Zone <= 0 || u.Epoch == 0 || u.Faction <= 0 {
		return fmt.Errorf("worldtbs: invalid unit identity/route/faction for %d", u.ID)
	}
	if !inStatRange(u.HP) || !inStatRange(u.Shield) || !inStatRange(u.Power) || !inStatRange(u.Counter) {
		return fmt.Errorf("worldtbs: invalid combat stat for %d", u.ID)
	}
	if err := validateCombatAttributes(u); err != nil {
		return err
	}
	// Keep the old zero-extension path allocation-free. Any new seed attributes
	// select v2 semantics for that unit and require a real health ceiling.
	if !hasEffectsAttributes(u) {
		return nil
	}
	if u.MaxHP < u.HP {
		return fmt.Errorf("worldtbs: missing effects max health for %d", u.ID)
	}
	return validateEffectsUnitUsing(u, decoder)
}

// ValidateRoster 在受理时校验整组冻结快照，不消费名额、不改动输入。legacy/v1 允许轮次
// 跳跃；v2 所有成员（含死者和 withdrawn）必须恰好前进一轮。根订单要求原始端点存活，
// DOT 开轮杀死由结算记零提议；延迟状态和链额外端点可已死，保留抑制/中断证据。
// 实际跨区交接才递增 Epoch；原区目的地为空操作。
func ValidateRoster(p Plan, starts map[UnitID]Unit) error {
	if len(p.Members) != len(starts) {
		return fmt.Errorf("worldtbs: manifest/roster size mismatch")
	}
	if err := validatePlan(p); err != nil {
		return err
	}
	return validateRoster(p, starts)
}

// validateRoster 只核对快照，供已经持有 NormalizePlan 结果的调用方使用：清单自身的
// 校验（成员、线号、行动槽去重）已在归一化时做过，不必为同一份清单再建一遍去重表。
func validateRoster(p Plan, starts map[UnitID]Unit) error {
	var decoder *effectsDecoder
	if p.CombatProfile == SkillCombatV2 {
		decoder = &effectsDecoder{}
	}
	return validateRosterUsing(p, starts, decoder)
}

func validateRosterUsing(p Plan, starts map[UnitID]Unit, decoder *effectsDecoder) error {
	if len(p.Members) != len(starts) {
		return fmt.Errorf("worldtbs: manifest/roster size mismatch")
	}
	for _, m := range p.Members {
		u, ok := starts[m.ID]
		if !ok || u.ID != m.ID {
			return fmt.Errorf("worldtbs: missing or mismatched snapshot for %d", m.ID)
		}
		if err := validateUnitUsing(u, decoder); err != nil {
			return err
		}
		if p.CombatProfile != SkillCombatV2 && hasEffectsAttributes(u) {
			return fmt.Errorf("worldtbs: unit %d effects require v2", u.ID)
		}
		if p.CombatProfile == "" && hasCombatAttributes(u) {
			return fmt.Errorf("worldtbs: unit %d combat attributes require an explicit profile", u.ID)
		}
		if u.CriticalChanceBP > 0 && p.CombatSeed == "" {
			return fmt.Errorf("worldtbs: unit %d critical chance requires a sealed combat seed", u.ID)
		}
		if m.Zone != u.Zone || m.Epoch != u.Epoch || p.Round <= u.Round {
			return fmt.Errorf("worldtbs: stale route or round for %d", u.ID)
		}
		if m.MoveTo != 0 && m.MoveTo != m.Zone && (u.City || u.Epoch == math.MaxUint64) {
			return fmt.Errorf("worldtbs: cannot hand off city or exhausted epoch for %d", u.ID)
		}
	}
	if p.CombatProfile == SkillCombatV2 {
		if err := validateEffectsRosterUsing(p, starts, decoder); err != nil {
			return err
		}
	}
	for _, o := range p.Orders {
		s, t := starts[o.Source], starts[o.Target]
		if s.City || s.HP == 0 || t.HP == 0 || s.Faction == t.Faction || o.Slot > s.Actions || (o.Phase == Siege) != t.City {
			return fmt.Errorf("worldtbs: ineligible source, target or action slot on line %d", o.Line)
		}
	}
	return nil
}
