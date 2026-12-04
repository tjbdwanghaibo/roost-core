package skill

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
)

func TestControlCandidateRejectsFrameZeroAcceptedByOldWire(t *testing.T) {
	_, env := compileRuntimeFixture(t, "simple_damage.json")
	host := runtimeTestHost(env)
	original := NewRuntime(host, RuntimeOptions{})
	wire, err := original.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	var p runtimeCheckpointPayload
	if err = json.Unmarshal(wire.Payload, &p); err != nil {
		t.Fatal(err)
	}
	p.NextTaskSequence = 1
	p.Tasks = []checkpointTask{{Kind: "cast_execute", CastID: 99, Sequence: 1, DueTick: p.CurrentTick}}
	wire.Payload, err = json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(wire.Payload)
	wire.Checksum = hex.EncodeToString(digest[:])
	resolver := ProgramResolverFunc(func(string, string) (*Program, error) { return nil, ErrCheckpointProgram })
	legacy, err := RestoreRuntime(host, RuntimeOptions{}, wire, resolver)
	if err != nil {
		t.Fatal("old-wire acceptance premise changed; review this test", err)
	}
	if _, err = legacy.CaptureControlCandidate(); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("invalid task admitted", err)
	}
}

type controlCandidateExtensionHost struct{ *MemoryHost }

func (*controlCandidateExtensionHost) SkillPersistentStateSnapshot() []PersistentStateSnapshot {
	return []PersistentStateSnapshot{{Value: StringListRuntimeValue([]string{"state"})}}
}
func TestControlCandidateUnsupportedSourceErrorAndTransientState(t *testing.T) {
	_, env := compileRuntimeFixture(t, "simple_damage.json")
	extended := NewRuntime(&controlCandidateExtensionHost{runtimeTestHost(env)}, RuntimeOptions{})
	if _, err := extended.CaptureControlCandidate(); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("unsupported host state misreported", err)
	}
	r := NewRuntime(runtimeTestHost(env), RuntimeOptions{})
	cast := &castInstance{primaryTarget: 1, inputs: []RuntimeValue{EntityRuntimeValue(1)}}
	r.casts[1] = cast
	cast.detachedEvent = EventContext{EventID: 1}
	if _, err := r.CaptureControlCandidate(); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("detached event silently discarded", err)
	}
	cast.detachedEvent = EventContext{}.WithGameplayTags([]GameplayTagHandle{1})
	if _, err := r.CaptureControlCandidate(); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("private event tags discarded", err)
	}
	cast.detachedEvent = EventContext{}
	cast.evalContext++
	if _, err := r.CaptureControlCandidate(); !errors.Is(err, ErrControlCandidateUnsupported) {
		t.Fatal("evaluation context discarded", err)
	}
}

func TestControlCandidateTaskFieldWhitelist(t *testing.T) {
	// Internal malformed-payload probes; these are not fabricated performance data.
	base := runtimeCheckpointPayload{Casts: []checkpointCast{{ID: 1, PrimaryTarget: 2, Inputs: checkpointValues([]RuntimeValue{EntityRuntimeValue(2)}), PhaseToken: 3}}, Frames: []checkpointFrame{{ID: 4, Values: []checkpointRuntimeValue{}}}, Tasks: []checkpointTask{{Kind: "cast_execute", CastID: 1, Frame: 4, PhaseToken: 3, Sequence: 1}}}
	if !controlPayloadSupported(base) {
		t.Fatal("supported task fixture rejected")
	}
	admitted := map[string]bool{"DueTick": true, "Sequence": true, "Kind": true, "CastID": true, "Frame": true, "PhaseToken": true}
	typ := reflect.TypeFor[checkpointTask]()
	for i := 0; i < typ.NumField(); i++ {
		if admitted[typ.Field(i).Name] {
			continue
		}
		p := base
		p.Tasks = append([]checkpointTask(nil), base.Tasks...)
		field := reflect.ValueOf(&p.Tasks[0]).Elem().Field(i)
		switch field.Kind() {
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			field.SetInt(1)
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			field.SetUint(1)
		case reflect.String:
			field.SetString("extra")
		case reflect.Slice:
			field.Set(reflect.MakeSlice(field.Type(), 1, 1))
		case reflect.Struct:
			if typ.Field(i).Name == "Program" {
				p.Tasks[0].Program.ID = "extra"
			} else if typ.Field(i).Name == "Event" {
				p.Tasks[0].Event.EventID = 1
			} else {
				t.Fatal("unreviewed task struct")
			}
		default:
			t.Fatal("unreviewed task kind")
		}
		if controlPayloadSupported(p) {
			t.Fatal("ignored task field", typ.Field(i).Name)
		}
	}
	for _, change := range []func(*checkpointTask){func(task *checkpointTask) { task.Frame = 0 }, func(task *checkpointTask) { task.Frame = 8 }, func(task *checkpointTask) { task.CastID = 0 }, func(task *checkpointTask) { task.CastID = 8 }, func(task *checkpointTask) { task.PhaseToken = 8 }} {
		p := base
		p.Tasks = append([]checkpointTask(nil), base.Tasks...)
		change(&p.Tasks[0])
		if controlPayloadSupported(p) {
			t.Fatal("invalid reference accepted")
		}
	}
}

func TestControlCandidateRecordEntriesAndWireParserBudgets(t *testing.T) {
	_, env := compileRuntimeFixture(t, "simple_damage.json")
	host := runtimeTestHost(env)
	r := NewRuntime(host, RuntimeOptions{CheckpointMaxRecords: 1})
	wire, err := r.Checkpoint()
	if err != nil {
		t.Fatal(err)
	}
	resolver := ProgramResolverFunc(func(string, string) (*Program, error) { return nil, ErrCheckpointProgram })
	if _, err = RestoreRuntime(host, RuntimeOptions{CheckpointMaxRecords: 1}, wire, resolver); !errors.Is(err, ErrCheckpointCorrupt) {
		t.Fatal("old parser budget changed", err)
	}
	candidate, err := r.CaptureControlCandidate()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = RestoreControlCandidate(host, RuntimeOptions{CheckpointMaxRecords: 1}, candidate, resolver); err != nil {
		t.Fatal("wire-only parser budget applied to typed graph", err)
	}
	// Entry count, unlike JSON parser field/token budgets, still bounds restore.
	p := candidate.payload
	p.Cooldowns = []checkpointCooldown{{Caster: 1, Skill: "a"}, {Caster: 2, Skill: "a"}}
	tooMany := &RuntimeControlCandidate{version: RuntimeCheckpointVersion, payload: p}
	if _, err = RestoreControlCandidate(host, RuntimeOptions{CheckpointMaxRecords: 1}, tooMany, resolver); !errors.Is(err, ErrCheckpointCorrupt) {
		t.Fatal("record-entry budget bypassed", err)
	}
}
