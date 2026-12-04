package skill

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
)

var ErrStateMutationInvalid = errors.New("skill: state mutation is invalid")

type StateMutationKind string

const (
	StateMutationClock            StateMutationKind = "clock"
	StateMutationCastUpsert       StateMutationKind = "cast_upsert"
	StateMutationCastRemove       StateMutationKind = "cast_remove"
	StateMutationCooldownUpsert   StateMutationKind = "cooldown_upsert"
	StateMutationCooldownRemove   StateMutationKind = "cooldown_remove"
	StateMutationResourceUpsert   StateMutationKind = "resource_upsert"
	StateMutationResourceRemove   StateMutationKind = "resource_remove"
	StateMutationAbilityUpsert    StateMutationKind = "ability_upsert"
	StateMutationAbilityRemove    StateMutationKind = "ability_remove"
	StateMutationSpawnUpsert      StateMutationKind = "spawn_upsert"
	StateMutationSpawnRemove      StateMutationKind = "spawn_remove"
	StateMutationPolicyUpsert     StateMutationKind = "policy_upsert"
	StateMutationPolicyRemove     StateMutationKind = "policy_remove"
	StateMutationPersistentUpsert StateMutationKind = "persistent_upsert"
	StateMutationPersistentRemove StateMutationKind = "persistent_remove"
)

// StateMutation 是封闭的规范化补丁联合。把这些变更依次折叠到一个 RuntimeStateSnapshot 上，必须逐字节得到之后的快照。
type StateMutation struct {
	Sequence                   uint64                   `json:"sequence"`
	Tick                       Tick                     `json:"tick"`
	WorldRevision              WorldRevision            `json:"world_revision"`
	LatestStateEventSequence   uint64                   `json:"latest_state_event_sequence"`
	LatestPresentationSequence uint64                   `json:"latest_presentation_sequence"`
	Kind                       StateMutationKind        `json:"kind"`
	CastID                     CastID                   `json:"cast_id,omitempty"`
	Caster                     EntityID                 `json:"caster,omitempty"`
	Owner                      EntityID                 `json:"owner,omitempty"`
	ProgramID                  string                   `json:"program_id,omitempty"`
	AbilityHandle              AbilityHandle            `json:"ability_handle,omitempty"`
	SpawnID                    SpawnID                  `json:"spawn_id,omitempty"`
	StateHandle                StateHandle              `json:"state_handle,omitempty"`
	Binding                    StateScopeBinding        `json:"binding,omitempty"`
	Cast                       *CastStateSnapshot       `json:"cast,omitempty"`
	Cooldown                   *CooldownStateSnapshot   `json:"cooldown,omitempty"`
	Resource                   *SkillResourceSnapshot   `json:"resource,omitempty"`
	Ability                    *AbilityStateSnapshot    `json:"ability,omitempty"`
	Spawn                      *SpawnStateSnapshot      `json:"spawn,omitempty"`
	Policy                     *ActivePolicySnapshot    `json:"policy,omitempty"`
	Persistent                 *PersistentStateSnapshot `json:"persistent,omitempty"`
}

// StateMutationBatch 是 StateDeltas 返回的一批状态变更。CursorExpired 表示调用方的游标早于保留的最早一条，
// 需要先取全量快照；More 表示还有后续批次。
type StateMutationBatch struct {
	Mutations      []StateMutation `json:"mutations,omitempty"`
	OldestSequence uint64          `json:"oldest_sequence"`
	LatestSequence uint64          `json:"latest_sequence"`
	CursorExpired  bool            `json:"cursor_expired"`
	More           bool            `json:"more"`
	Dropped        uint64          `json:"dropped"`
}

// StateDeltas 返回序号大于 after 的状态变更，最多 limit 条（limit <= 0 表示不限）。
func (runtime *Runtime) StateDeltas(after uint64, limit int) StateMutationBatch {
	runtime.mutex.Lock()
	defer runtime.mutex.Unlock()
	batch := StateMutationBatch{LatestSequence: runtime.stateMutationSequence, Dropped: runtime.stateMutationDropped}
	if len(runtime.stateMutations) == 0 {
		batch.OldestSequence = runtime.stateMutationSequence + 1
		batch.CursorExpired = after < runtime.stateMutationSequence
		return batch
	}
	batch.OldestSequence = runtime.stateMutations[0].Sequence
	if after+1 < batch.OldestSequence {
		batch.CursorExpired = true
		return batch
	}
	index := sort.Search(len(runtime.stateMutations), func(index int) bool { return runtime.stateMutations[index].Sequence > after })
	end := len(runtime.stateMutations)
	if limit > 0 && index+limit < end {
		end = index + limit
		batch.More = true
	}
	batch.Mutations = cloneStateMutations(runtime.stateMutations[index:end])
	return batch
}

// stateMutationVerifyIncremental 仅供测试开启：每次增量提交都与全量快照差分的参考结果对照，不一致就 panic，
// 是写入点快路径与全量路径等价的守门。
var stateMutationVerifyIncremental bool

func (runtime *Runtime) commitStateMutationsLocked() {
	if !runtime.stateMutationDirty {
		return
	}
	runtime.pruneCompletedCastsLocked()
	runtime.stateMutationDirty = false
	if !runtime.stateMutationReady || runtime.stateMutationAllDirty {
		current := runtime.stateSnapshotLocked()
		runtime.clearStateMutationWritePointsLocked()
		if !runtime.stateMutationReady {
			runtime.stateMutationBaseline = current
			runtime.stateMutationReady = true
			return
		}
		mutations := diffRuntimeState(runtime.stateMutationBaseline, current)
		runtime.appendStateMutationsLocked(mutations, current.Tick, current.WorldRevision, current.LatestStateEventSequence, current.LatestPresentationSequence)
		current.LatestStateMutationSequence = runtime.stateMutationSequence
		runtime.stateMutationBaseline = current
		return
	}
	var referenceBaseline RuntimeStateSnapshot
	if stateMutationVerifyIncremental {
		referenceBaseline = cloneSnapshotDomains(runtime.stateMutationBaseline)
	}
	revision := WorldRevision(0)
	if runtime.host != nil {
		revision = runtime.host.CurrentRevision()
	}
	mutations := runtime.diffWritePointsLocked(revision)
	runtime.appendStateMutationsLocked(mutations, runtime.currentTick, revision, runtime.stateEventSequence, runtime.presentationSequence)
	baseline := &runtime.stateMutationBaseline
	baseline.Tick, baseline.WorldRevision = runtime.currentTick, revision
	baseline.LatestStateEventSequence = runtime.stateEventSequence
	baseline.LatestPresentationSequence = runtime.presentationSequence
	baseline.LatestStateMutationSequence = runtime.stateMutationSequence
	if stateMutationVerifyIncremental {
		runtime.verifyIncrementalCommitLocked(referenceBaseline, mutations)
	}
}

func (runtime *Runtime) appendStateMutationsLocked(mutations []StateMutation, tick Tick, revision WorldRevision, eventSequence, presentationSequence uint64) {
	for index := range mutations {
		runtime.stateMutationSequence++
		mutations[index].Sequence = runtime.stateMutationSequence
		mutations[index].Tick = tick
		mutations[index].WorldRevision = revision
		mutations[index].LatestStateEventSequence = eventSequence
		mutations[index].LatestPresentationSequence = presentationSequence
		runtime.stateMutations = append(runtime.stateMutations, cloneStateMutation(mutations[index]))
	}
	if overflow := len(runtime.stateMutations) - runtime.options.StateMutationLimit; overflow > 0 {
		copy(runtime.stateMutations, runtime.stateMutations[overflow:])
		runtime.stateMutations = runtime.stateMutations[:runtime.options.StateMutationLimit]
		runtime.stateMutationDropped += uint64(overflow)
	}
}

// diffWritePointsLocked 按记录的写入点算出本窗口的变更，并原地推进基线，使它与全量 stateSnapshotLocked 逐字节一致
// （checkpoint 依赖这一不变量）。冷却、技能资源、技能实例与生效中的策略在写入处按键记录；施法、衍生物与持久状态的
// 写入点太多太深，无法可靠记录，这几个域整体重建，再与全量路径一样做差分。
func (runtime *Runtime) diffWritePointsLocked(revision WorldRevision) []StateMutation {
	baseline := &runtime.stateMutationBaseline
	clockChanged := baseline.Tick != runtime.currentTick || baseline.WorldRevision != revision ||
		baseline.LatestStateEventSequence != runtime.stateEventSequence ||
		baseline.LatestPresentationSequence != runtime.presentationSequence
	if deltaTick := runtime.currentTick - baseline.Tick; deltaTick != 0 {
		// 由时钟派生的字段按算术推进。tick 单调，max(0, due-tick) 恰好等于 max(0, remaining-delta)。
		for index := range baseline.Cooldowns {
			if remaining := baseline.Cooldowns[index].Remaining - deltaTick; remaining > 0 {
				baseline.Cooldowns[index].Remaining = remaining
			} else {
				baseline.Cooldowns[index].Remaining = 0
			}
		}
		for index := range baseline.Abilities {
			if remaining := baseline.Abilities[index].CooldownRemaining - deltaTick; remaining > 0 {
				baseline.Abilities[index].CooldownRemaining = remaining
			} else {
				baseline.Abilities[index].CooldownRemaining = 0
			}
		}
	}
	var result []StateMutation
	casts := runtime.castsSnapshotLocked()
	result = diffCastStates(result, baseline.Casts, casts)
	baseline.Casts = casts
	spawns := runtime.spawnsSnapshotLocked()
	result = diffSpawnStates(result, baseline.Spawns, spawns)
	baseline.Spawns = spawns
	persistent := runtime.persistentStatesSnapshotLocked()
	result = diffPersistentStates(result, baseline.PersistentStates, persistent)
	baseline.PersistentStates = persistent
	result = runtime.applyCooldownWritePointsLocked(result)
	result = runtime.applySkillResourceWritePointsLocked(result)
	result = runtime.applyAbilityWritePointsLocked(result)
	result = runtime.applyActivePolicyWritePointsLocked(result)
	if clockChanged {
		result = append(result, StateMutation{Kind: StateMutationClock})
	}
	sort.SliceStable(result, func(i, j int) bool { return mutationSortKey(result[i]) < mutationSortKey(result[j]) })
	return result
}

func (runtime *Runtime) applyCooldownWritePointsLocked(result []StateMutation) []StateMutation {
	if len(runtime.dirtyCooldowns) == 0 {
		return result
	}
	baseline := &runtime.stateMutationBaseline
	for key := range runtime.dirtyCooldowns {
		index := sort.Search(len(baseline.Cooldowns), func(i int) bool {
			if baseline.Cooldowns[i].Caster != key.Caster {
				return baseline.Cooldowns[i].Caster >= key.Caster
			}
			return baseline.Cooldowns[i].ProgramID >= key.Skill
		})
		found := index < len(baseline.Cooldowns) && baseline.Cooldowns[index].Caster == key.Caster && baseline.Cooldowns[index].ProgramID == key.Skill
		due, live := runtime.cooldowns[key]
		if !live {
			if found {
				baseline.Cooldowns = append(baseline.Cooldowns[:index], baseline.Cooldowns[index+1:]...)
				result = append(result, StateMutation{Kind: StateMutationCooldownRemove, Caster: key.Caster, ProgramID: key.Skill})
				runtime.refreshBaselineAbilityCooldownLocked(key, 0)
			}
			continue
		}
		value := runtime.cooldownSnapshotLocked(key, due)
		if !found || !cooldownStateEqualIgnoringClock(baseline.Cooldowns[index], value) {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationCooldownUpsert, Caster: key.Caster, ProgramID: key.Skill, Cooldown: &copyValue})
		}
		if found {
			baseline.Cooldowns[index] = value
		} else {
			baseline.Cooldowns = append(baseline.Cooldowns, CooldownStateSnapshot{})
			copy(baseline.Cooldowns[index+1:], baseline.Cooldowns[index:])
			baseline.Cooldowns[index] = value
		}
		runtime.refreshBaselineAbilityCooldownLocked(key, value.Remaining)
	}
	clear(runtime.dirtyCooldowns)
	return result
}

// refreshBaselineAbilityCooldownLocked 与快照规则一致：技能实例的 CooldownRemaining 由其拥有者的冷却条目派生。
func (runtime *Runtime) refreshBaselineAbilityCooldownLocked(key cooldownKey, remaining Tick) {
	abilities := runtime.stateMutationBaseline.Abilities
	for index := range abilities {
		if abilities[index].Owner == key.Caster && abilities[index].ProgramID == key.Skill {
			abilities[index].CooldownRemaining = remaining
		}
	}
}

func (runtime *Runtime) applySkillResourceWritePointsLocked(result []StateMutation) []StateMutation {
	if len(runtime.dirtyResources) == 0 {
		return result
	}
	baseline := &runtime.stateMutationBaseline
	for key := range runtime.dirtyResources {
		index := sort.Search(len(baseline.SkillResources), func(i int) bool {
			if baseline.SkillResources[i].Caster != key.Caster {
				return baseline.SkillResources[i].Caster >= key.Caster
			}
			return baseline.SkillResources[i].ProgramID >= key.Skill
		})
		found := index < len(baseline.SkillResources) && baseline.SkillResources[index].Caster == key.Caster && baseline.SkillResources[index].ProgramID == key.Skill
		state, live := runtime.skillStates[key]
		if !live {
			if found {
				baseline.SkillResources = append(baseline.SkillResources[:index], baseline.SkillResources[index+1:]...)
				result = append(result, StateMutation{Kind: StateMutationResourceRemove, Caster: key.Caster, ProgramID: key.Skill})
			}
			continue
		}
		value := skillResourceSnapshot(key, state)
		if !found || baseline.SkillResources[index] != value {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationResourceUpsert, Caster: key.Caster, ProgramID: key.Skill, Resource: &copyValue})
		}
		if found {
			baseline.SkillResources[index] = value
		} else {
			baseline.SkillResources = append(baseline.SkillResources, SkillResourceSnapshot{})
			copy(baseline.SkillResources[index+1:], baseline.SkillResources[index:])
			baseline.SkillResources[index] = value
		}
	}
	clear(runtime.dirtyResources)
	return result
}

func (runtime *Runtime) applyAbilityWritePointsLocked(result []StateMutation) []StateMutation {
	if len(runtime.dirtyAbilities) == 0 {
		return result
	}
	baseline := &runtime.stateMutationBaseline
	for key := range runtime.dirtyAbilities {
		index := sort.Search(len(baseline.Abilities), func(i int) bool {
			if baseline.Abilities[i].Owner != key.owner {
				return baseline.Abilities[i].Owner >= key.owner
			}
			return baseline.Abilities[i].Handle >= key.handle
		})
		found := index < len(baseline.Abilities) && baseline.Abilities[index].Owner == key.owner && baseline.Abilities[index].Handle == key.handle
		state, live := runtime.abilities[key]
		if !live || state == nil {
			if found {
				baseline.Abilities = append(baseline.Abilities[:index], baseline.Abilities[index+1:]...)
				result = append(result, StateMutation{Kind: StateMutationAbilityRemove, Owner: key.owner, AbilityHandle: key.handle})
			}
			continue
		}
		value := runtime.abilitySnapshotLocked(state)
		if !found || !abilityStateEqualIgnoringClock(baseline.Abilities[index], value) {
			copyValue := cloneAbilityState(value)
			result = append(result, StateMutation{Kind: StateMutationAbilityUpsert, Owner: key.owner, AbilityHandle: key.handle, Ability: &copyValue})
		}
		if found {
			baseline.Abilities[index] = value
		} else {
			baseline.Abilities = append(baseline.Abilities, AbilityStateSnapshot{})
			copy(baseline.Abilities[index+1:], baseline.Abilities[index:])
			baseline.Abilities[index] = value
		}
	}
	clear(runtime.dirtyAbilities)
	return result
}

func (runtime *Runtime) applyActivePolicyWritePointsLocked(result []StateMutation) []StateMutation {
	if len(runtime.dirtyPolicies) == 0 {
		return result
	}
	baseline := &runtime.stateMutationBaseline
	for key := range runtime.dirtyPolicies {
		index := sort.Search(len(baseline.ActivePolicies), func(i int) bool {
			if baseline.ActivePolicies[i].Caster != key.Caster {
				return baseline.ActivePolicies[i].Caster >= key.Caster
			}
			return baseline.ActivePolicies[i].ProgramID >= key.Skill
		})
		found := index < len(baseline.ActivePolicies) && baseline.ActivePolicies[index].Caster == key.Caster && baseline.ActivePolicies[index].ProgramID == key.Skill
		castID, live := runtime.activePolicies[key]
		if !live {
			if found {
				baseline.ActivePolicies = append(baseline.ActivePolicies[:index], baseline.ActivePolicies[index+1:]...)
				result = append(result, StateMutation{Kind: StateMutationPolicyRemove, Caster: key.Caster, ProgramID: key.Skill})
			}
			continue
		}
		value := ActivePolicySnapshot{Caster: key.Caster, ProgramID: key.Skill, CastID: castID}
		if !found || baseline.ActivePolicies[index] != value {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationPolicyUpsert, Caster: key.Caster, ProgramID: key.Skill, Policy: &copyValue})
		}
		if found {
			baseline.ActivePolicies[index] = value
		} else {
			baseline.ActivePolicies = append(baseline.ActivePolicies, ActivePolicySnapshot{})
			copy(baseline.ActivePolicies[index+1:], baseline.ActivePolicies[index:])
			baseline.ActivePolicies[index] = value
		}
	}
	clear(runtime.dirtyPolicies)
	return result
}

func (runtime *Runtime) clearStateMutationWritePointsLocked() {
	runtime.stateMutationAllDirty = false
	clear(runtime.dirtyCooldowns)
	clear(runtime.dirtyResources)
	clear(runtime.dirtyAbilities)
	clear(runtime.dirtyPolicies)
}

// 写入点记录器。按键记录的域每次修改都必须在窗口提交前调用对应的记录器；漏调会表现为 ErrCheckpointHostMismatch
// （基线偏离），测试里由 stateMutationVerifyIncremental 捕获。
func (runtime *Runtime) touchCooldownLocked(key cooldownKey) {
	runtime.dirtyCooldowns[key] = struct{}{}
}

func (runtime *Runtime) touchSkillResourceLocked(key skillStateKey) {
	runtime.dirtyResources[key] = struct{}{}
}

func (runtime *Runtime) touchAbilityLocked(key abilityKey) {
	runtime.dirtyAbilities[key] = struct{}{}
}

func (runtime *Runtime) touchActivePolicyLocked(key skillStateKey) {
	runtime.dirtyPolicies[key] = struct{}{}
}

func cloneSnapshotDomains(snapshot RuntimeStateSnapshot) RuntimeStateSnapshot {
	snapshot.Casts = append([]CastStateSnapshot(nil), snapshot.Casts...)
	snapshot.Cooldowns = append([]CooldownStateSnapshot(nil), snapshot.Cooldowns...)
	snapshot.SkillResources = append([]SkillResourceSnapshot(nil), snapshot.SkillResources...)
	snapshot.Abilities = append([]AbilityStateSnapshot(nil), snapshot.Abilities...)
	snapshot.Spawns = append([]SpawnStateSnapshot(nil), snapshot.Spawns...)
	snapshot.ActivePolicies = append([]ActivePolicySnapshot(nil), snapshot.ActivePolicies...)
	snapshot.PersistentStates = append([]PersistentStateSnapshot(nil), snapshot.PersistentStates...)
	return snapshot
}

func (runtime *Runtime) verifyIncrementalCommitLocked(before RuntimeStateSnapshot, got []StateMutation) {
	current := runtime.stateSnapshotLocked()
	if !runtimeSnapshotsEqual(runtime.stateMutationBaseline, current) {
		panic("skill: incremental mutation baseline diverged from full snapshot")
	}
	expected := diffRuntimeState(before, current)
	if len(expected) != len(got) {
		panic(fmt.Sprintf("skill: incremental mutations diverged: %d mutations, reference has %d", len(got), len(expected)))
	}
	for index := range expected {
		expected[index].Sequence = got[index].Sequence
		expected[index].Tick = got[index].Tick
		expected[index].WorldRevision = got[index].WorldRevision
		expected[index].LatestStateEventSequence = got[index].LatestStateEventSequence
		expected[index].LatestPresentationSequence = got[index].LatestPresentationSequence
		if !reflect.DeepEqual(expected[index], got[index]) {
			panic(fmt.Sprintf("skill: incremental mutation %d diverged: got %+v, reference %+v", index, got[index], expected[index]))
		}
	}
}

func (runtime *Runtime) beginStateMutationLocked() {
	runtime.stateMutationDirty = true
}

// CaptureExternalState 记录权威扩展提供方在 Runtime API 调用之外做的修改。Runtime 自身的修改在各公开方法返回前
// 自动记录，不需要调用它。
func (runtime *Runtime) CaptureExternalState() {
	runtime.mutex.Lock()
	defer runtime.mutex.Unlock()
	runtime.beginStateMutationLocked()
	runtime.stateMutationAllDirty = true
	runtime.commitStateMutationsLocked()
}

func diffRuntimeState(before, after RuntimeStateSnapshot) []StateMutation {
	var result []StateMutation
	result = diffCastStates(result, before.Casts, after.Casts)
	result = diffCooldownStates(result, before.Cooldowns, after.Cooldowns)
	result = diffSkillResourceStates(result, before.SkillResources, after.SkillResources)
	result = diffAbilityStates(result, before.Abilities, after.Abilities)
	result = diffSpawnStates(result, before.Spawns, after.Spawns)
	result = diffActivePolicyStates(result, before.ActivePolicies, after.ActivePolicies)
	result = diffPersistentStates(result, before.PersistentStates, after.PersistentStates)
	if before.Tick != after.Tick || before.WorldRevision != after.WorldRevision || before.LatestStateEventSequence != after.LatestStateEventSequence || before.LatestPresentationSequence != after.LatestPresentationSequence {
		result = append(result, StateMutation{Kind: StateMutationClock})
	}
	sort.SliceStable(result, func(i, j int) bool { return mutationSortKey(result[i]) < mutationSortKey(result[j]) })
	return result
}

func diffCastStates(result []StateMutation, before, after []CastStateSnapshot) []StateMutation {
	// Runtime snapshots and verified nonempty baselines are normally ordered.
	// Keep the old map semantics for arbitrary/duplicate IDs, including snapshots
	// whose int-based construction order differs at extreme CastID values.
	if !castStatesStrictlyOrdered(before) || !castStatesStrictlyOrdered(after) {
		return diffCastStatesUnordered(result, before, after)
	}
	// Two monotone passes preserve the original order exactly: all upserts in
	// after order, then all removals in before order. No full-history maps.
	left := 0
	for _, value := range after {
		for left < len(before) && before[left].ID < value.ID {
			left++
		}
		if left == len(before) || before[left].ID != value.ID || !castStateEqualIgnoringClock(before[left], value) {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationCastUpsert, CastID: value.ID, Cast: &copyValue})
		}
	}
	right := 0
	for _, value := range before {
		for right < len(after) && after[right].ID < value.ID {
			right++
		}
		if right == len(after) || after[right].ID != value.ID {
			result = append(result, StateMutation{Kind: StateMutationCastRemove, CastID: value.ID, Caster: value.Caster})
		}
	}
	return result
}

func castStatesStrictlyOrdered(values []CastStateSnapshot) bool {
	for i := 1; i < len(values); i++ {
		if values[i-1].ID >= values[i].ID {
			return false
		}
	}
	return true
}

func diffCastStatesUnordered(result []StateMutation, before, after []CastStateSnapshot) []StateMutation {
	beforeCasts := make(map[CastID]CastStateSnapshot, len(before))
	for _, value := range before {
		beforeCasts[value.ID] = value
	}
	afterCasts := make(map[CastID]CastStateSnapshot, len(after))
	for _, value := range after {
		afterCasts[value.ID] = value
		if previous, ok := beforeCasts[value.ID]; !ok || !castStateEqualIgnoringClock(previous, value) {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationCastUpsert, CastID: value.ID, Cast: &copyValue})
		}
	}
	for _, value := range before {
		if _, ok := afterCasts[value.ID]; !ok {
			// remove 带上 upsert 用过的归属实体，skillsync 的可见性过滤才能按同一实体判断。
			result = append(result, StateMutation{Kind: StateMutationCastRemove, CastID: value.ID, Caster: value.Caster})
		}
	}
	return result
}

func diffCooldownStates(result []StateMutation, before, after []CooldownStateSnapshot) []StateMutation {
	for left, right := 0, 0; left < len(before) || right < len(after); {
		if left == len(before) {
			value := after[right]
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationCooldownUpsert, Caster: value.Caster, ProgramID: value.ProgramID, Cooldown: &copyValue})
			right++
			continue
		}
		if right == len(after) {
			value := before[left]
			result = append(result, StateMutation{Kind: StateMutationCooldownRemove, Caster: value.Caster, ProgramID: value.ProgramID})
			left++
			continue
		}
		previous, value := before[left], after[right]
		order := compareSkillState(previous.Caster, previous.ProgramID, value.Caster, value.ProgramID)
		if order < 0 {
			result = append(result, StateMutation{Kind: StateMutationCooldownRemove, Caster: previous.Caster, ProgramID: previous.ProgramID})
			left++
			continue
		}
		if order > 0 {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationCooldownUpsert, Caster: value.Caster, ProgramID: value.ProgramID, Cooldown: &copyValue})
			right++
			continue
		}
		if !cooldownStateEqualIgnoringClock(previous, value) {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationCooldownUpsert, Caster: value.Caster, ProgramID: value.ProgramID, Cooldown: &copyValue})
		}
		left++
		right++
	}
	return result
}

type skillDiffKey struct {
	entity  EntityID
	program string
}

func diffSkillResourceStates(result []StateMutation, before, after []SkillResourceSnapshot) []StateMutation {
	beforeResources := make(map[skillDiffKey]SkillResourceSnapshot, len(before))
	for _, value := range before {
		beforeResources[skillDiffKey{value.Caster, value.ProgramID}] = value
	}
	afterResources := make(map[skillDiffKey]SkillResourceSnapshot, len(after))
	for _, value := range after {
		key := skillDiffKey{value.Caster, value.ProgramID}
		afterResources[key] = value
		if previous, ok := beforeResources[key]; !ok || previous != value {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationResourceUpsert, Caster: value.Caster, ProgramID: value.ProgramID, Resource: &copyValue})
		}
	}
	for key := range beforeResources {
		if _, ok := afterResources[key]; !ok {
			result = append(result, StateMutation{Kind: StateMutationResourceRemove, Caster: key.entity, ProgramID: key.program})
		}
	}
	return result
}

func diffAbilityStates(result []StateMutation, before, after []AbilityStateSnapshot) []StateMutation {
	type abilityKeyView struct {
		owner  EntityID
		handle AbilityHandle
	}
	beforeAbilities := make(map[abilityKeyView]AbilityStateSnapshot, len(before))
	for _, value := range before {
		beforeAbilities[abilityKeyView{value.Owner, value.Handle}] = value
	}
	afterAbilities := make(map[abilityKeyView]AbilityStateSnapshot, len(after))
	for _, value := range after {
		key := abilityKeyView{value.Owner, value.Handle}
		afterAbilities[key] = value
		if previous, ok := beforeAbilities[key]; !ok || !abilityStateEqualIgnoringClock(previous, value) {
			copyValue := cloneAbilityState(value)
			result = append(result, StateMutation{Kind: StateMutationAbilityUpsert, Owner: value.Owner, AbilityHandle: value.Handle, Ability: &copyValue})
		}
	}
	for key := range beforeAbilities {
		if _, ok := afterAbilities[key]; !ok {
			result = append(result, StateMutation{Kind: StateMutationAbilityRemove, Owner: key.owner, AbilityHandle: key.handle})
		}
	}
	return result
}

func diffSpawnStates(result []StateMutation, before, after []SpawnStateSnapshot) []StateMutation {
	beforeSpawns := make(map[SpawnID]SpawnStateSnapshot, len(before))
	for _, value := range before {
		beforeSpawns[value.ID] = value
	}
	afterSpawns := make(map[SpawnID]SpawnStateSnapshot, len(after))
	for _, value := range after {
		afterSpawns[value.ID] = value
		if previous, ok := beforeSpawns[value.ID]; !ok || !reflect.DeepEqual(previous, value) {
			copyValue := cloneSpawnState(value)
			result = append(result, StateMutation{Kind: StateMutationSpawnUpsert, SpawnID: value.ID, Spawn: &copyValue})
		}
	}
	for id, value := range beforeSpawns {
		if _, ok := afterSpawns[id]; !ok {
			// 同 cast remove：带上 owner 供可见性过滤。
			result = append(result, StateMutation{Kind: StateMutationSpawnRemove, SpawnID: id, Owner: value.Owner})
		}
	}
	return result
}

func diffActivePolicyStates(result []StateMutation, before, after []ActivePolicySnapshot) []StateMutation {
	beforePolicies := make(map[skillDiffKey]ActivePolicySnapshot, len(before))
	for _, value := range before {
		beforePolicies[skillDiffKey{value.Caster, value.ProgramID}] = value
	}
	afterPolicies := make(map[skillDiffKey]ActivePolicySnapshot, len(after))
	for _, value := range after {
		key := skillDiffKey{value.Caster, value.ProgramID}
		afterPolicies[key] = value
		if previous, ok := beforePolicies[key]; !ok || previous != value {
			copyValue := value
			result = append(result, StateMutation{Kind: StateMutationPolicyUpsert, Caster: value.Caster, ProgramID: value.ProgramID, Policy: &copyValue})
		}
	}
	for key := range beforePolicies {
		if _, ok := afterPolicies[key]; !ok {
			result = append(result, StateMutation{Kind: StateMutationPolicyRemove, Caster: key.entity, ProgramID: key.program})
		}
	}
	return result
}

func diffPersistentStates(result []StateMutation, before, after []PersistentStateSnapshot) []StateMutation {
	type persistentKey struct {
		handle  StateHandle
		binding StateScopeBinding
	}
	beforePersistent := make(map[persistentKey]PersistentStateSnapshot, len(before))
	for _, value := range before {
		beforePersistent[persistentKey{value.Handle, value.Binding}] = value
	}
	afterPersistent := make(map[persistentKey]PersistentStateSnapshot, len(after))
	for _, value := range after {
		key := persistentKey{value.Handle, value.Binding}
		afterPersistent[key] = value
		if previous, ok := beforePersistent[key]; !ok || !reflect.DeepEqual(previous, value) {
			copyValue := clonePersistentState(value)
			result = append(result, StateMutation{Kind: StateMutationPersistentUpsert, StateHandle: value.Handle, Binding: value.Binding, Persistent: &copyValue})
		}
	}
	for _, value := range before {
		if _, ok := afterPersistent[persistentKey{value.Handle, value.Binding}]; !ok {
			result = append(result, StateMutation{Kind: StateMutationPersistentRemove, StateHandle: value.Handle, Binding: value.Binding})
		}
	}
	return result
}

func castStateEqualIgnoringClock(left, right CastStateSnapshot) bool {
	left.ElapsedTicks, right.ElapsedTicks = 0, 0
	// Every field is a scalar/string. A future non-comparable field must make
	// this fail compilation, rather than silently weakening the comparison.
	return left == right
}

func cooldownStateEqualIgnoringClock(left, right CooldownStateSnapshot) bool {
	left.Remaining, right.Remaining = 0, 0
	return left == right
}

func compareSkillState(leftEntity EntityID, leftProgram string, rightEntity EntityID, rightProgram string) int {
	if leftEntity < rightEntity {
		return -1
	}
	if leftEntity > rightEntity {
		return 1
	}
	if leftProgram < rightProgram {
		return -1
	}
	if leftProgram > rightProgram {
		return 1
	}
	return 0
}

func abilityStateEqualIgnoringClock(left, right AbilityStateSnapshot) bool {
	left.CooldownRemaining, right.CooldownRemaining = 0, 0
	return reflect.DeepEqual(left, right)
}

func mutationSortKey(value StateMutation) string {
	// 变更种类可能携带的每个身份字段都必须进这个键：两条不同的变更键相同时，相对顺序就取决于 map 迭代，
	// 跨运行的序列不再确定。
	return string(value.Kind) + ":" + value.ProgramID + ":" + value.StateHandle.GameplayDigest + ":" + formatMutationID(uint64(value.CastID), uint64(value.Caster), uint64(value.Owner), uint64(value.AbilityHandle), uint64(value.SpawnID), uint64(value.StateHandle.Slot), uint64(value.StateHandle.Shared), uint64(value.Binding.Owner), uint64(value.Binding.Subject), value.Binding.Team)
}

func formatMutationID(values ...uint64) string {
	const digits = "0123456789abcdef"
	buffer := make([]byte, 0, len(values)*17)
	for _, value := range values {
		for shift := 60; shift >= 0; shift -= 4 {
			buffer = append(buffer, digits[value>>uint(shift)&15])
		}
		buffer = append(buffer, ':')
	}
	return string(buffer)
}

func cloneStateMutations(values []StateMutation) []StateMutation {
	result := make([]StateMutation, len(values))
	for index := range values {
		result[index] = cloneStateMutation(values[index])
	}
	return result
}

func cloneStateMutation(value StateMutation) StateMutation {
	if value.Cast != nil {
		copyValue := *value.Cast
		value.Cast = &copyValue
	}
	if value.Cooldown != nil {
		copyValue := *value.Cooldown
		value.Cooldown = &copyValue
	}
	if value.Resource != nil {
		copyValue := *value.Resource
		value.Resource = &copyValue
	}
	if value.Ability != nil {
		copyValue := cloneAbilityState(*value.Ability)
		value.Ability = &copyValue
	}
	if value.Spawn != nil {
		copyValue := cloneSpawnState(*value.Spawn)
		value.Spawn = &copyValue
	}
	if value.Policy != nil {
		copyValue := *value.Policy
		value.Policy = &copyValue
	}
	if value.Persistent != nil {
		copyValue := clonePersistentState(*value.Persistent)
		value.Persistent = &copyValue
	}
	return value
}

func cloneAbilityState(value AbilityStateSnapshot) AbilityStateSnapshot {
	value.Tags = append([]GameplayTagHandle(nil), value.Tags...)
	value.Overlays = append([]AbilityOverlaySnapshot(nil), value.Overlays...)
	return value
}

func cloneSpawnState(value SpawnStateSnapshot) SpawnStateSnapshot {
	value.Numeric = append([]NumericPropertySnapshot(nil), value.Numeric...)
	return value
}

func clonePersistentState(value PersistentStateSnapshot) PersistentStateSnapshot {
	value.Value = cloneStateRuntimeValue(value.Value)
	value.ClearOn = append([]string(nil), value.ClearOn...)
	return value
}

// ApplyStateMutation 是规范的客户端归约函数，测试与生产消费方共用。
func ApplyStateMutation(snapshot *RuntimeStateSnapshot, mutation StateMutation) error {
	if snapshot == nil || mutation.Sequence == 0 || mutation.Kind == "" {
		return ErrStateMutationInvalid
	}
	snapshot.Tick, snapshot.WorldRevision = mutation.Tick, mutation.WorldRevision
	snapshot.LatestStateEventSequence = mutation.LatestStateEventSequence
	snapshot.LatestPresentationSequence = mutation.LatestPresentationSequence
	snapshot.LatestStateMutationSequence = mutation.Sequence
	switch mutation.Kind {
	case StateMutationClock:
		recomputeClockDerivedState(snapshot)
	case StateMutationCastUpsert:
		if mutation.Cast == nil {
			return ErrStateMutationInvalid
		}
		snapshot.Casts = upsertBy(snapshot.Casts, *mutation.Cast, func(v CastStateSnapshot) CastID { return v.ID })
	case StateMutationCastRemove:
		snapshot.Casts = removeBy(snapshot.Casts, mutation.CastID, func(v CastStateSnapshot) CastID { return v.ID })
	case StateMutationCooldownUpsert:
		if mutation.Cooldown == nil {
			return ErrStateMutationInvalid
		}
		snapshot.Cooldowns = upsertSkillState(snapshot.Cooldowns, *mutation.Cooldown, func(v CooldownStateSnapshot) (EntityID, string) { return v.Caster, v.ProgramID })
		setAbilityCooldownRemaining(snapshot, mutation.Cooldown.Caster, mutation.Cooldown.ProgramID, mutation.Cooldown.Remaining)
	case StateMutationCooldownRemove:
		snapshot.Cooldowns = removeSkillState(snapshot.Cooldowns, mutation.Caster, mutation.ProgramID, func(v CooldownStateSnapshot) (EntityID, string) { return v.Caster, v.ProgramID })
		setAbilityCooldownRemaining(snapshot, mutation.Caster, mutation.ProgramID, 0)
	case StateMutationResourceUpsert:
		if mutation.Resource == nil {
			return ErrStateMutationInvalid
		}
		snapshot.SkillResources = upsertSkillState(snapshot.SkillResources, *mutation.Resource, func(v SkillResourceSnapshot) (EntityID, string) { return v.Caster, v.ProgramID })
	case StateMutationResourceRemove:
		snapshot.SkillResources = removeSkillState(snapshot.SkillResources, mutation.Caster, mutation.ProgramID, func(v SkillResourceSnapshot) (EntityID, string) { return v.Caster, v.ProgramID })
	case StateMutationAbilityUpsert:
		if mutation.Ability == nil {
			return ErrStateMutationInvalid
		}
		value := cloneAbilityState(*mutation.Ability)
		snapshot.Abilities = upsertAbility(snapshot.Abilities, value)
	case StateMutationAbilityRemove:
		snapshot.Abilities = removeAbility(snapshot.Abilities, mutation.Owner, mutation.AbilityHandle)
	case StateMutationSpawnUpsert:
		if mutation.Spawn == nil {
			return ErrStateMutationInvalid
		}
		value := cloneSpawnState(*mutation.Spawn)
		snapshot.Spawns = upsertBy(snapshot.Spawns, value, func(v SpawnStateSnapshot) SpawnID { return v.ID })
	case StateMutationSpawnRemove:
		snapshot.Spawns = removeBy(snapshot.Spawns, mutation.SpawnID, func(v SpawnStateSnapshot) SpawnID { return v.ID })
	case StateMutationPolicyUpsert:
		if mutation.Policy == nil {
			return ErrStateMutationInvalid
		}
		snapshot.ActivePolicies = upsertSkillState(snapshot.ActivePolicies, *mutation.Policy, func(v ActivePolicySnapshot) (EntityID, string) { return v.Caster, v.ProgramID })
	case StateMutationPolicyRemove:
		snapshot.ActivePolicies = removeSkillState(snapshot.ActivePolicies, mutation.Caster, mutation.ProgramID, func(v ActivePolicySnapshot) (EntityID, string) { return v.Caster, v.ProgramID })
	case StateMutationPersistentUpsert:
		if mutation.Persistent == nil {
			return ErrStateMutationInvalid
		}
		value := clonePersistentState(*mutation.Persistent)
		snapshot.PersistentStates = upsertPersistent(snapshot.PersistentStates, value)
	case StateMutationPersistentRemove:
		snapshot.PersistentStates = removePersistent(snapshot.PersistentStates, mutation.StateHandle, mutation.Binding)
	default:
		return ErrStateMutationInvalid
	}
	sortRuntimeStateSnapshot(snapshot)
	return nil
}

func recomputeClockDerivedState(snapshot *RuntimeStateSnapshot) {
	for index := range snapshot.Casts {
		elapsed := snapshot.Tick - snapshot.Casts[index].StartTick
		if elapsed < 0 {
			elapsed = 0
		}
		snapshot.Casts[index].ElapsedTicks = elapsed
	}
	remaining := make(map[skillKeyForApply]Tick, len(snapshot.Cooldowns))
	for index := range snapshot.Cooldowns {
		value := snapshot.Cooldowns[index].DueTick - snapshot.Tick
		if value < 0 {
			value = 0
		}
		snapshot.Cooldowns[index].Remaining = value
		remaining[skillKeyForApply{snapshot.Cooldowns[index].Caster, snapshot.Cooldowns[index].ProgramID}] = value
	}
	for index := range snapshot.Abilities {
		snapshot.Abilities[index].CooldownRemaining = remaining[skillKeyForApply{snapshot.Abilities[index].Owner, snapshot.Abilities[index].ProgramID}]
	}
}

type skillKeyForApply struct {
	entity  EntityID
	program string
}

func setAbilityCooldownRemaining(snapshot *RuntimeStateSnapshot, owner EntityID, program string, remaining Tick) {
	for index := range snapshot.Abilities {
		if snapshot.Abilities[index].Owner == owner && snapshot.Abilities[index].ProgramID == program {
			snapshot.Abilities[index].CooldownRemaining = remaining
		}
	}
}

type orderedID interface{ ~uint64 }

func upsertBy[T any, K orderedID](values []T, value T, key func(T) K) []T {
	for i := range values {
		if key(values[i]) == key(value) {
			values[i] = value
			return values
		}
	}
	return append(values, value)
}
func removeBy[T any, K orderedID](values []T, target K, key func(T) K) []T {
	result := values[:0]
	for _, value := range values {
		if key(value) != target {
			result = append(result, value)
		}
	}
	return result
}
func upsertSkillState[T any](values []T, value T, key func(T) (EntityID, string)) []T {
	entity, program := key(value)
	for i := range values {
		e, p := key(values[i])
		if e == entity && p == program {
			values[i] = value
			return values
		}
	}
	return append(values, value)
}
func removeSkillState[T any](values []T, entity EntityID, program string, key func(T) (EntityID, string)) []T {
	result := values[:0]
	for _, value := range values {
		e, p := key(value)
		if e != entity || p != program {
			result = append(result, value)
		}
	}
	return result
}
func upsertAbility(values []AbilityStateSnapshot, value AbilityStateSnapshot) []AbilityStateSnapshot {
	for i := range values {
		if values[i].Owner == value.Owner && values[i].Handle == value.Handle {
			values[i] = value
			return values
		}
	}
	return append(values, value)
}
func removeAbility(values []AbilityStateSnapshot, owner EntityID, handle AbilityHandle) []AbilityStateSnapshot {
	result := values[:0]
	for _, value := range values {
		if value.Owner != owner || value.Handle != handle {
			result = append(result, value)
		}
	}
	return result
}
func upsertPersistent(values []PersistentStateSnapshot, value PersistentStateSnapshot) []PersistentStateSnapshot {
	for i := range values {
		if values[i].Handle == value.Handle && values[i].Binding == value.Binding {
			values[i] = value
			return values
		}
	}
	return append(values, value)
}
func removePersistent(values []PersistentStateSnapshot, handle StateHandle, binding StateScopeBinding) []PersistentStateSnapshot {
	result := values[:0]
	for _, value := range values {
		if value.Handle != handle || value.Binding != binding {
			result = append(result, value)
		}
	}
	return result
}

func sortRuntimeStateSnapshot(snapshot *RuntimeStateSnapshot) {
	sort.Slice(snapshot.Casts, func(i, j int) bool { return snapshot.Casts[i].ID < snapshot.Casts[j].ID })
	sort.Slice(snapshot.Cooldowns, func(i, j int) bool {
		if snapshot.Cooldowns[i].Caster != snapshot.Cooldowns[j].Caster {
			return snapshot.Cooldowns[i].Caster < snapshot.Cooldowns[j].Caster
		}
		return snapshot.Cooldowns[i].ProgramID < snapshot.Cooldowns[j].ProgramID
	})
	sort.Slice(snapshot.SkillResources, func(i, j int) bool {
		if snapshot.SkillResources[i].Caster != snapshot.SkillResources[j].Caster {
			return snapshot.SkillResources[i].Caster < snapshot.SkillResources[j].Caster
		}
		return snapshot.SkillResources[i].ProgramID < snapshot.SkillResources[j].ProgramID
	})
	sort.Slice(snapshot.Abilities, func(i, j int) bool {
		if snapshot.Abilities[i].Owner != snapshot.Abilities[j].Owner {
			return snapshot.Abilities[i].Owner < snapshot.Abilities[j].Owner
		}
		return snapshot.Abilities[i].Handle < snapshot.Abilities[j].Handle
	})
	sort.Slice(snapshot.Spawns, func(i, j int) bool { return snapshot.Spawns[i].ID < snapshot.Spawns[j].ID })
	sort.Slice(snapshot.ActivePolicies, func(i, j int) bool {
		if snapshot.ActivePolicies[i].Caster != snapshot.ActivePolicies[j].Caster {
			return snapshot.ActivePolicies[i].Caster < snapshot.ActivePolicies[j].Caster
		}
		return snapshot.ActivePolicies[i].ProgramID < snapshot.ActivePolicies[j].ProgramID
	})
}
