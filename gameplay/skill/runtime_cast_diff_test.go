package skill

import (
	"fmt"
	"math/rand"
	"reflect"
	"slices"
	"testing"
)

// Frozen pre-C2 oracle: deliberately does not call the candidate's equality or
// ordering helpers. It preserves duplicate IDs and noncanonical input order.
func legacyCastDiffOracle(result []StateMutation, before, after []CastStateSnapshot) []StateMutation {
	old := make(map[CastID]CastStateSnapshot, len(before))
	for _, v := range before {
		old[v.ID] = v
	}
	current := make(map[CastID]CastStateSnapshot, len(after))
	for _, v := range after {
		current[v.ID] = v
		previous, exists := old[v.ID]
		left, right := previous, v
		left.ElapsedTicks, right.ElapsedTicks = 0, 0
		if !exists || !reflect.DeepEqual(left, right) {
			copied := v
			result = append(result, StateMutation{Kind: StateMutationCastUpsert, CastID: v.ID, Cast: &copied})
		}
	}
	for _, v := range before {
		if _, exists := current[v.ID]; !exists {
			result = append(result, StateMutation{Kind: StateMutationCastRemove, CastID: v.ID, Caster: v.Caster})
		}
	}
	return result
}

func castDiffFixture(n int) []CastStateSnapshot {
	result := make([]CastStateSnapshot, n)
	for i := range result {
		result[i] = CastStateSnapshot{ID: CastID(i + 1), ProgramID: "control", GameplayDigest: "frozen-program", Caster: EntityID(i%16 + 1), PrimaryTarget: EntityID((i^1)%16 + 1), Status: CastFinished, WindowStage: CastWindowComplete, Committed: true, StartTick: Tick(i / 16), ElapsedTicks: Tick(n - i/16), PulseIndex: int64(i % 3), Stock: 1, MaxStock: 2}
	}
	return result
}

func requireCastDiffEqual(t *testing.T, before, after []CastStateSnapshot) {
	t.Helper()
	savedBefore, savedAfter := slices.Clone(before), slices.Clone(after)
	for _, prefix := range [][]StateMutation{nil, {}, {{Kind: StateMutationClock}}} {
		actual := diffCastStates(slices.Clone(prefix), before, after)
		expected := legacyCastDiffOracle(slices.Clone(prefix), before, after)
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("diff order/content differs: actual=%+v expected=%+v", actual, expected)
		}
	}
	if !reflect.DeepEqual(before, savedBefore) || !reflect.DeepEqual(after, savedAfter) {
		t.Fatal("diff mutated its inputs")
	}
}

func TestCastDiffOrderedAndFallbackOracle(t *testing.T) {
	for _, n := range []int{0, 1, 16, 1024, 32767, 32768, 32769} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			before := castDiffFixture(n)
			after := slices.Clone(before)
			for i := range after {
				after[i].ElapsedTicks++
			}
			requireCastDiffEqual(t, before, after)
			if n > 0 {
				after[n/2].Failure = "diagnostic change"
				requireCastDiffEqual(t, before, after)
				requireCastDiffEqual(t, before, after[1:])
				requireCastDiffEqual(t, before[1:], after)
			}
			requireCastDiffEqual(t, before, nil)
			requireCastDiffEqual(t, nil, after)
		})
	}
	before := castDiffFixture(5)
	// Sorted merge must not alter the legacy upsert-then-remove order.
	after := []CastStateSnapshot{before[1], before[3], {ID: 9, Caster: 4}}
	after[0].Failure = "changed"
	requireCastDiffEqual(t, before, after)
	slices.Reverse(before)
	slices.Reverse(after)
	requireCastDiffEqual(t, before, after)
	before = append(before, before[1])
	after = append(after, after[0])
	before[len(before)-1].Failure = "last duplicate wins"
	requireCastDiffEqual(t, before, after)
	requireCastDiffEqual(t, []CastStateSnapshot{{ID: ^CastID(0), Caster: 7}, {ID: 1, Caster: 8}}, []CastStateSnapshot{{ID: 1, Caster: 8}})
}

func TestCastDiffRandomizedOracle(t *testing.T) {
	random := rand.New(rand.NewSource(4421))
	for iteration := 0; iteration < 1200; iteration++ {
		before := castDiffFixture(random.Intn(96))
		var after []CastStateSnapshot
		for _, value := range before {
			if random.Intn(5) == 0 {
				continue
			}
			value.ElapsedTicks += Tick(random.Intn(17))
			if random.Intn(7) == 0 {
				value.Failure = "failed"
			}
			if random.Intn(11) == 0 {
				value.PrimaryTarget++
			}
			after = append(after, value)
		}
		for j := 0; j < random.Intn(6); j++ {
			after = append(after, CastStateSnapshot{ID: CastID(100 + j), Caster: EntityID(j + 1)})
		}
		if iteration%3 == 0 {
			random.Shuffle(len(before), func(i, j int) { before[i], before[j] = before[j], before[i] })
			random.Shuffle(len(after), func(i, j int) { after[i], after[j] = after[j], after[i] })
		}
		if iteration%7 == 0 && len(before) > 0 {
			before = append(before, before[0])
		}
		requireCastDiffEqual(t, before, after)
	}
}

func TestCastDiffChecksEveryScalarField(t *testing.T) {
	original := castDiffFixture(1)[0]
	typ := reflect.TypeOf(original)
	for i := 0; i < typ.NumField(); i++ {
		changed := original
		field := reflect.ValueOf(&changed).Elem().Field(i)
		switch field.Kind() {
		case reflect.String:
			field.SetString(field.String() + ".changed")
		case reflect.Bool:
			field.SetBool(!field.Bool())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			field.SetInt(field.Int() + 1)
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			field.SetUint(field.Uint() + 1)
		default:
			t.Fatalf("new field %s needs an equality review", typ.Field(i).Name)
		}
		wantEqual := typ.Field(i).Name == "ElapsedTicks"
		if castStateEqualIgnoringClock(original, changed) != wantEqual {
			t.Fatalf("wrong comparison of %s", typ.Field(i).Name)
		}
		requireCastDiffEqual(t, []CastStateSnapshot{original}, []CastStateSnapshot{changed})
	}
}

func TestCastDiffResultIsolation(t *testing.T) {
	input := castDiffFixture(4)
	output := diffCastStates(nil, nil, input)
	for i := range output {
		output[i].Cast.Failure = "caller mutation"
	}
	for _, v := range input {
		if v.Failure != "" {
			t.Fatal("upsert aliases input")
		}
	}
	for i := range output {
		for j := 0; j < i; j++ {
			if output[i].Cast == output[j].Cast {
				t.Fatal("upserts share a mutable record")
			}
		}
	}
}

func TestCastDiffDuplicateAndOneSidedFallback(t *testing.T) {
	before := []CastStateSnapshot{{ID: 1, Failure: "A"}}
	after := []CastStateSnapshot{{ID: 1, Failure: "B"}, {ID: 1, Failure: "A"}, {ID: 1, Failure: "B"}}
	requireCastDiffEqual(t, before, after)
	got := diffCastStates(nil, before, after)
	if len(got) != 2 || got[0].Cast.Failure != "B" || got[1].Cast.Failure != "B" {
		t.Fatal("after duplicates were folded or compared to each other")
	}
	before = []CastStateSnapshot{{ID: 1, Caster: 7}, {ID: 1, Caster: 8}}
	got = diffCastStates(nil, before, nil)
	if len(got) != 2 || got[0].Caster != 7 || got[1].Caster != 8 {
		t.Fatal("duplicate removals lost order/ownership")
	}
	requireCastDiffEqual(t, before, nil)
	ordered := castDiffFixture(4)
	unordered := slices.Clone(ordered)
	slices.Reverse(unordered)
	requireCastDiffEqual(t, ordered, unordered)
	requireCastDiffEqual(t, unordered, ordered)
	requireCastDiffEqual(t, append(slices.Clone(ordered), ordered[0]), ordered)
	requireCastDiffEqual(t, ordered, append(slices.Clone(ordered), ordered[0]))
}

func TestCastDiffExtremeIDsAndPrefix(t *testing.T) {
	before := []CastStateSnapshot{{ID: 0}, {ID: 1}, {ID: CastID(1) << 63}, {ID: ^CastID(0)}}
	after := slices.Clone(before)
	after[2].Failure = "changed"
	requireCastDiffEqual(t, before, after)
	requireCastDiffEqual(t, before, after[1:])
	requireCastDiffEqual(t, before[1:], after)
	mixed := []CastStateSnapshot{before[2], before[0], before[3], before[1]}
	requireCastDiffEqual(t, mixed, after)
	requireCastDiffEqual(t, before, mixed)
	requireCastDiffEqual(t, nil, nil)
	for _, candidate := range []func([]StateMutation, []CastStateSnapshot, []CastStateSnapshot) []StateMutation{diffCastStates, legacyCastDiffOracle} {
		prefix := make([]StateMutation, 1, 16)
		prefix[0] = StateMutation{Kind: StateMutationClock}
		original := prefix[0]
		got := candidate(prefix, before, after)
		if !reflect.DeepEqual(prefix[0], original) || !reflect.DeepEqual(got[0], original) {
			t.Fatal("existing prefix overwritten")
		}
		empty := make([]StateMutation, 0, 3)
		if candidate(empty, nil, nil) == nil {
			t.Fatal("nonnil empty prefix lost")
		}
	}
}

func TestCastDiffChangedAndDuplicateIsolation(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		before := []CastStateSnapshot{{ID: 1, Failure: "before"}}
		after := []CastStateSnapshot{{ID: 1, Failure: "after"}}
		if duplicate {
			after = append(after, after[0])
		}
		output := diffCastStates(nil, before, after)
		after[0].Failure = "input mutation"
		for _, mutation := range output {
			if mutation.Cast.Failure != "after" {
				t.Fatal("output aliases changed input")
			}
		}
		output[0].Cast.Failure = "output mutation"
		if after[0].Failure != "input mutation" {
			t.Fatal("input aliases output")
		}
		if duplicate && output[1].Cast.Failure != "after" {
			t.Fatal("duplicate upserts share mutable storage")
		}
	}
}

var castDiffBenchmarkSink []StateMutation

func BenchmarkCastDiffHistory(b *testing.B) {
	for _, n := range []int{1024, 8192, 32768} {
		before := castDiffFixture(n)
		after := slices.Clone(before)
		for i := range after {
			after[i].ElapsedTicks++
		}
		after = append(after, CastStateSnapshot{ID: CastID(n + 1), Caster: 1})
		for _, implementation := range []struct {
			name string
			fn   func([]StateMutation, []CastStateSnapshot, []CastStateSnapshot) []StateMutation
		}{
			{"legacy_map_reflect", legacyCastDiffOracle}, {"ordered_scalar", diffCastStates},
		} {
			b.Run(fmt.Sprintf("%d/%s", n, implementation.name), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					castDiffBenchmarkSink = implementation.fn(nil, before, after)
				}
			})
		}
	}
}
