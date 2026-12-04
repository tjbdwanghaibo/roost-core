package skill

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestControlCandidateTypedEqualityWireOracle(t *testing.T) {
	a := RuntimeStateSnapshot{Tick: 8, WorldRevision: 9, Casts: []CastStateSnapshot{{ID: 1, ProgramID: "skill.test.control", GameplayDigest: "digest", ElapsedTicks: 7}}, Cooldowns: []CooldownStateSnapshot{{Caster: 1, ProgramID: "skill.test.control", DueTick: 10, Remaining: 2}}, Abilities: []AbilityStateSnapshot{{Owner: 1, Handle: 1, ProgramID: "skill.test.control", Enabled: true}}}
	b := a
	b.Abilities = append([]AbilityStateSnapshot(nil), a.Abilities...)
	b.Abilities[0].Tags = []GameplayTagHandle{}
	b.Abilities[0].Overlays = []AbilityOverlaySnapshot{}
	if !runtimeSnapshotsEqual(a, b) || !controlSnapshotsEqual(a, b) {
		t.Fatal("omitempty equality changed")
	}
	// Every scalar field of each supported record and the top-level clocks must
	// affect complete equality, including fields ignored by mutation diffs.
	for _, name := range []string{"Tick", "WorldRevision", "LatestStateEventSequence", "LatestStateMutationSequence", "LatestPresentationSequence"} {
		changed := a
		v := reflect.ValueOf(&changed).Elem().FieldByName(name)
		if v.Kind() == reflect.Int64 {
			v.SetInt(v.Int() + 1)
		} else {
			v.SetUint(v.Uint() + 1)
		}
		if controlSnapshotsEqual(a, changed) != runtimeSnapshotsEqual(a, changed) || controlSnapshotsEqual(a, changed) {
			t.Fatal("clock ignored", name)
		}
	}
	for _, domain := range []string{"Casts", "Cooldowns", "Abilities"} {
		typ := reflect.ValueOf(a).FieldByName(domain).Index(0).Type()
		for i := 0; i < typ.NumField(); i++ {
			changed := detachedCheckpointPayload(runtimeCheckpointPayload{StateMutationBaseline: a}).StateMutationBaseline
			v := reflect.ValueOf(&changed).Elem().FieldByName(domain).Index(0).Field(i)
			switch v.Kind() {
			case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
				v.SetInt(v.Int() + 1)
			case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
				v.SetUint(v.Uint() + 1)
			case reflect.Bool:
				v.SetBool(!v.Bool())
			case reflect.String:
				v.SetString(v.String() + "x")
			default:
				continue
			}
			if controlSnapshotsEqual(a, changed) != runtimeSnapshotsEqual(a, changed) || controlSnapshotsEqual(a, changed) {
				t.Fatal("field equality mismatch", domain, typ.Field(i).Name)
			}
		}
	}
}

func TestControlCandidateSchemaCoverage(t *testing.T) {
	checks := []struct {
		typ    reflect.Type
		fields string
	}{
		{reflect.TypeFor[RuntimeStateSnapshot](), "Tick WorldRevision Casts Cooldowns SkillResources Abilities Spawns ActivePolicies PersistentStates LatestStateEventSequence LatestStateMutationSequence LatestPresentationSequence"},
		{reflect.TypeFor[RuntimeValue](), "present typ integer boolean text entity position direction hit path ability status entities strings snapshot spawn effectResult"},
		{reflect.TypeFor[EventContext](), "EventID RootEventID ParentEventID Tick WorldRevision EmissionSequence Source Owner Target SkillID CastID EffectIndex SpawnID DamageType Element ProcDepth ProcCoefficientBP Result MembershipTicks EnterCount gameplayTags"},
		{reflect.TypeFor[castInstance](), "id program caster primaryTarget inputs memory locals snapshots status currentPhase visibleRevision failure events eventsDropped randomKey randomInvocations eventContext phaseToken pendingTasks logicalFinished areaCallbackFinish windowStage startTick committed costsPaid cooldownStarted pulseIndex releaseReason stock maxStock windowStartTick pendingRootEvent policyActive cooldownOwner ability abilityFinished detachedSpawn detachedEvent evalContext"},
		{reflect.TypeFor[checkpointTask](), "DueTick Sequence Kind CastID PhaseToken Frame Operations Body IndexLocal Iteration Times Interval Tail Operation Hop PulseIndex Reason Caster Skill Generation PassiveID Program Event Owner Ability OverlayID"},
		{reflect.TypeFor[scheduledTask](), "DueTick Sequence Payload"},
		{reflect.TypeFor[castExecuteTask](), "CastID PhaseToken Frame"},
		{reflect.TypeFor[AbilityStateSnapshot](), "Owner Handle Slot Tags ProgramID GameplayDigest CooldownTotal CooldownRemaining AmmoStock AmmoMax CastActive LastCommitTick LastFinishTick Enabled Overlays"},
	}
	for _, check := range checks {
		want := strings.Fields(check.fields)
		if check.typ.NumField() != len(want) {
			t.Fatalf("%s schema changed; review candidate ownership/eligibility/equality", check.typ)
		}
		for i, name := range want {
			if check.typ.Field(i).Name != name {
				t.Fatal("unreviewed schema", check.typ, name)
			}
		}
	}
}

func TestControlCandidateByteLimitAndUnsupportedDomains(t *testing.T) {
	_, env := compileRuntimeFixture(t, "simple_damage.json")
	host := runtimeTestHost(env)
	runtime := NewRuntime(host, RuntimeOptions{CheckpointMaxBytes: 1})
	if _, err := runtime.Checkpoint(); !errors.Is(err, ErrCheckpointCorrupt) {
		t.Fatal("wire limit changed", err)
	}
	candidate, err := runtime.CaptureControlCandidate()
	if err != nil {
		t.Fatal(err)
	}
	resolver := ProgramResolverFunc(func(string, string) (*Program, error) { return nil, ErrCheckpointProgram })
	branch, err := RestoreControlCandidate(runtimeTestHost(env), RuntimeOptions{CheckpointMaxBytes: 1}, candidate, resolver)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = branch.Checkpoint(); !errors.Is(err, ErrCheckpointCorrupt) {
		t.Fatal("explicit byte limit lost", err)
	}
	if _, err = RestoreControlCandidate(host, RuntimeOptions{}, &RuntimeControlCandidate{}, resolver); err == nil {
		t.Fatal("zero candidate accepted")
	}
	broken := *candidate
	broken.payload.StateMutationBaseline.PersistentStates = []PersistentStateSnapshot{{Value: StringListRuntimeValue([]string{"private"})}}
	if _, err = RestoreControlCandidate(host, RuntimeOptions{}, &broken, resolver); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("unsupported domain silently dropped", err)
	}
	broken = *candidate
	broken.payload.SemanticsRevision = "bad\xff"
	if _, err = RestoreControlCandidate(host, RuntimeOptions{}, &broken, resolver); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("invalid UTF8 accepted", err)
	}
}
