package skill

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
)

func TestCheckpointBaselineCopiesAreIndependent(t *testing.T) {
	payload := runtimeCheckpointPayload{StateMutationBaseline: RuntimeStateSnapshot{
		Casts: []CastStateSnapshot{{ID: 1}}, Cooldowns: []CooldownStateSnapshot{{DueTick: 7}},
		Abilities:        []AbilityStateSnapshot{{Tags: []GameplayTagHandle{1}, Overlays: []AbilityOverlaySnapshot{{}}}},
		Spawns:           []SpawnStateSnapshot{{Numeric: []NumericPropertySnapshot{{}}}},
		PersistentStates: []PersistentStateSnapshot{{Value: StringListRuntimeValue([]string{"old"}), ClearOn: []string{"old"}}},
	}}
	first, second := detachedCheckpointPayload(payload), detachedCheckpointPayload(payload)
	encode := func(value runtimeCheckpointPayload) []byte {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	sourceBefore, secondBefore := encode(payload), encode(second)
	first.StateMutationBaseline.Casts[0].ID = 2
	first.StateMutationBaseline.Cooldowns[0].DueTick = 9
	first.StateMutationBaseline.Abilities[0].Tags[0] = 2
	first.StateMutationBaseline.Abilities[0].Overlays[0].ID = 3
	first.StateMutationBaseline.Spawns[0].Numeric[0].Current = 4
	first.StateMutationBaseline.PersistentStates[0].ClearOn[0] = "changed"
	first.StateMutationBaseline.PersistentStates[0].Value.strings[0] = "changed"
	if !bytes.Equal(sourceBefore, encode(payload)) || !bytes.Equal(secondBefore, encode(second)) {
		t.Fatal("source or sibling candidate was mutated")
	}
}

// A plain-schema JSON cache gate is not an ownership proof. These tests guard
// the records copied by value by cloneSnapshotDomains/cloneAbilityState/
// cloneSpawnState. A new reference field must get an explicit copy policy.
func TestCheckpointShallowRecordOwnership(t *testing.T) {
	for _, typ := range []reflect.Type{
		reflect.TypeFor[CastStateSnapshot](),
		reflect.TypeFor[CooldownStateSnapshot](),
		reflect.TypeFor[SkillResourceSnapshot](),
		reflect.TypeFor[ActivePolicySnapshot](),
		reflect.TypeFor[AbilityOverlaySnapshot](),
		reflect.TypeFor[NumericPropertySnapshot](),
	} {
		t.Run(typ.Name(), func(t *testing.T) {
			if err := shallowCopyRisk(typ, typ.Name()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCheckpointNestedRecordOwnership(t *testing.T) {
	checks := []struct {
		typ   reflect.Type
		owned map[string]reflect.Type
	}{
		{reflect.TypeFor[AbilityStateSnapshot](), map[string]reflect.Type{
			"Tags":     reflect.TypeFor[[]GameplayTagHandle](),
			"Overlays": reflect.TypeFor[[]AbilityOverlaySnapshot](),
		}},
		{reflect.TypeFor[SpawnStateSnapshot](), map[string]reflect.Type{
			"Numeric": reflect.TypeFor[[]NumericPropertySnapshot](),
		}},
		// RuntimeValue has a dedicated recursive cloner and its own field/schema
		// tests. This guard verifies the containing record does not acquire an
		// additional reference that bypasses clonePersistentState.
		{reflect.TypeFor[PersistentStateSnapshot](), map[string]reflect.Type{
			"Value":   reflect.TypeFor[RuntimeValue](),
			"ClearOn": reflect.TypeFor[[]string](),
		}},
	}
	for _, check := range checks {
		t.Run(check.typ.Name(), func(t *testing.T) {
			if err := reviewedRecordOwnership(check.typ, check.owned); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCheckpointOwnershipGuardRejectsNewReferences(t *testing.T) {
	// Include nested/array references and same-name field-type changes, not
	// only top-level field additions. This is test-only; no hot-path reflection.
	for _, value := range []any{
		struct{ Future []int }{},
		struct{ Future map[string]int }{},
		struct{ Future *int }{},
		struct{ Future any }{},
		struct{ Future func() }{},
		struct{ Future chan int }{},
		struct{ Nested struct{ Future []int } }{},
		struct{ Nested [2]struct{ Future *int } }{},
	} {
		if err := shallowCopyRisk(reflect.TypeOf(value), "future"); err == nil {
			t.Fatalf("new reference accepted: %T", value)
		}
	}
	if err := shallowCopyRisk(reflect.TypeFor[struct {
		Name   string
		Values [2]struct{ Count int }
	}](), "value"); err != nil {
		t.Fatal("immutable value fields rejected:", err)
	}
	if err := reviewedRecordOwnership(reflect.TypeFor[struct{ Tags map[int]int }](),
		map[string]reflect.Type{"Tags": reflect.TypeFor[[]int]()}); err == nil {
		t.Fatal("reviewed field type changed without a new ownership review")
	}
	if err := reviewedRecordOwnership(reflect.TypeFor[struct {
		Tags  []int
		Added []int
	}](),
		map[string]reflect.Type{"Tags": reflect.TypeFor[[]int]()}); err == nil {
		t.Fatal("additional reference bypassed the existing owned-field list")
	}
	if err := reviewedRecordOwnership(reflect.TypeFor[struct{}](),
		map[string]reflect.Type{"Tags": reflect.TypeFor[[]int]()}); err == nil {
		t.Fatal("stale ownership rule did not require review")
	}
}

func reviewedRecordOwnership(typ reflect.Type, owned map[string]reflect.Type) error {
	seen := make(map[string]bool)
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		if want, ok := owned[field.Name]; ok {
			if field.Type != want {
				return fmt.Errorf("%s.%s type changed: review its explicit clone", typ, field.Name)
			}
			seen[field.Name] = true
			continue
		}
		if err := shallowCopyRisk(field.Type, typ.Name()+"."+field.Name); err != nil {
			return err
		}
	}
	if len(seen) != len(owned) {
		return fmt.Errorf("%s ownership list contains removed or renamed fields", typ)
	}
	return nil
}

func shallowCopyRisk(typ reflect.Type, path string) error {
	switch typ.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return nil
	case reflect.Array:
		return shallowCopyRisk(typ.Elem(), path+"[]")
	case reflect.Struct:
		for i := 0; i < typ.NumField(); i++ {
			field := typ.Field(i)
			if err := shallowCopyRisk(field.Type, path+"."+field.Name); err != nil {
				return err
			}
		}
		return nil
	default:
		return fmt.Errorf("%s contains %s: review copy ownership before extending this record", path, typ.Kind())
	}
}
