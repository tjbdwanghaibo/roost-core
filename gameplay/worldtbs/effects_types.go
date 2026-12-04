package worldtbs

import "github.com/tjbdwanghaibo/roost-core/gameplay/skill/combat"

const (
	SkillCombatV2        = "skill.combat.v2"
	DefaultEffectsRuleID = "worldtbs.combat.v2"
	EffectShield         = "shield"
	EffectSilence        = "silence"
	EffectDOT            = "dot"
	MaxStatuses          = MaxOrders
	MaxChainTargets      = 4
)

// StatusIntent is a host-owned, sealed end-of-round effect, not a cast command.
type StatusIntent struct {
	ID             uint64
	Source, Target UnitID
	Kind           string
	Amount         int64
	Rounds         uint32
	DamageType     combat.DamageType
}

// Chain preserves its frozen target order; Line identifies the root order.
type Chain struct {
	Line    uint64
	Targets []UnitID
	RateBP  int64
}

// EffectsSettlement is the minimal replay proof for one independent front.
type EffectsSettlement struct {
	Front     UnitID
	Proposals []Hit
}

// EffectsStore seals a recomputed proof before any owner may publish outcomes.
type EffectsStore interface {
	SnapshotStore
	SealEffects(planID string, settlement EffectsSettlement) error
}
