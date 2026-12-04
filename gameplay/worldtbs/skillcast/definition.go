// Package skillcast is an owner-driven, control-only bridge between skill's
// Runtime and worldtbs. It never computes or applies damage. A completed cast
// only releases its frozen binding for inclusion in an ordinary batch Plan.
//
// Controller is not goroutine-safe. Its owner serializes commands and logical
// rounds. Use a private candidate: after a mutating operation fails, discard it.
// Keep a detached control snapshot, releases and Plan together only as an
// in-process candidate. WorldTBS abandons interrupted encounters; these values
// are not restart credentials. Commit business results through the host, then
// publish the candidate only on success. This package performs no persistence.
package skillcast

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

const (
	// ResourceKey and ResourceHandle are stable catalog identities, not a slot in
	// a caller's slice. A conflicting registration is a configuration error.
	ResourceKey                          = "worldtbs_charge"
	ResourceHandle  skill.ResourceHandle = 60000
	SnapshotVersion uint32               = 1
)

var (
	ErrProgram     = errors.New("skillcast: unsupported control program")
	ErrBinding     = errors.New("skillcast: invalid or conflicting binding")
	ErrSnapshot    = errors.New("skillcast: inconsistent snapshot")
	ErrRound       = errors.New("skillcast: invalid logical round")
	ErrUnsupported = errors.New("skillcast: unsupported host operation")
	ErrDiscard     = errors.New("skillcast: discard failed candidate")
)

// ConfigureEnvironment composes with skillbook's named environment hooks. It
// adds one resource without replacing other catalogs/capabilities, and refreshes
// the authority digest for standalone callers too. It is idempotent. Because
// the hook signature has no error return, nil/conflicting environments panic at
// configuration time; they are never silently overwritten.
func ConfigureEnvironment(environment *skill.CompileEnvironment) {
	if environment == nil {
		panic("skillcast: nil compile environment")
	}
	want := skill.ResourceCatalogEntry{Handle: ResourceHandle, Key: ResourceKey, Minimum: 0, Maximum: w.MaxStat}
	for _, entry := range environment.Gameplay.Resources.Entries {
		if entry.Key == ResourceKey || entry.Handle == ResourceHandle {
			if entry != want {
				panic("skillcast: conflicting worldtbs_charge resource")
			}
			environment.Digest = skill.AuthorityDigest(*environment)
			return
		}
	}
	environment.Gameplay.Resources.Entries = append(slices.Clone(environment.Gameplay.Resources.Entries), want)
	environment.Gameplay.Resources.Revision += "/worldtbs-skillcast-1"
	environment.Digest = skill.AuthorityDigest(*environment)
}

// Definition returns the canonical one-charge, one-logical-tick control skill.
// The caller still parses/compiles it (normally at skillbook startup). An invalid
// id is intentionally left for skill.Parse/Compile to diagnose. The template
// permits concurrent slots; Controller forbids a duplicate pending source/slot.
// Name, description and nonnegative cooldown_ticks may be edited. All other
// fields, including the literal cost of one, belong to this strict template.
func Definition(id string) []byte {
	return definition(id, "Charged volley control", "Pay one charge, wind up one logical round, then release a TBS binding.", 0)
}

func definition(id, name, description string, cooldown skill.Tick) []byte {
	wire := map[string]any{
		"schema": "roost.skill/v2", "id": id, "name": name, "description": description,
		"activation": map[string]any{
			"type": "active", "policy": map[string]any{"mode": "tap"}, "concurrent": true,
			"cast_window": map[string]any{
				"windup_ticks": 1, "commit_tick": 0, "recovery_ticks": 0,
				"movement": "allowed", "turning": "allowed", "interrupt_tags": []string{},
				"refund_before_commit": false,
			},
		},
		"input_schema": map[string]any{"type": "entity"}, "cooldown_ticks": cooldown,
		"costs":  []any{map[string]any{"resource": ResourceKey, "amount": 1}},
		"memory": map[string]any{}, "initial_phase": "cast",
		"phases": []any{map[string]any{"id": "cast", "timeout_ticks": 0,
			"on": map[string]any{"enter": map[string]any{"flow": "finish"}}}},
	}
	// All values have JSON-native types; Marshal cannot fail for this tree.
	raw, err := json.Marshal(wire)
	if err != nil {
		panic(err)
	}
	return raw
}

// validateProgram compares the canonical SOURCE digest as well as the public
// compiled layout. CostView only exposes a result type, not its expression:
// checking Kind==int alone would admit attribute reads, randoms and expressions.
// Compile a reference only during New/Restore, never on Start. Its environment
// may differ from the application's; the source digest is environment-independent.
func validateProgram(program *skill.Program) (skill.ProgramView, error) {
	view := skill.Inspect(program)
	bad := func(why string) (skill.ProgramView, error) {
		return skill.ProgramView{}, fmt.Errorf("%w: %s", ErrProgram, why)
	}
	if program == nil || view.ID == "" || view.Identity.GameplayDigest == "" || view.Authority.Revision == "" || view.Authority.Digest == "" {
		return bad("missing identity")
	}
	cast := view.Cast
	if cast.Mode != "tap" || !cast.Concurrent || cast.WindupTicks != 1 || cast.CommitTick != 0 || cast.RecoveryTicks != 0 || cast.RefundBeforeCommit || cast.HasWindupExpression || cast.HasRecoveryExpression || len(cast.InterruptTags) != 0 || cast.SustainCostCount != 0 {
		return bad("requires concurrent tap with a fixed 1/0/0 nonrefundable window")
	}
	if view.CooldownTicks < 0 || view.GlobalCooldownTicks != 0 || view.Input.Kind != "entity" || view.Input.HasMaximumRange || len(view.Input.UpdatePorts) != 0 || len(view.Memory) != 0 || len(view.PersistentState) != 0 || len(view.Locals) != 0 || len(view.Selectors) != 0 || len(view.RandomSites) != 0 {
		return bad("unsupported input, state, selection or cooldown layout")
	}
	if len(view.Costs) != 1 || view.Costs[0].Resource != ResourceHandle || len(view.Phases) != 1 || len(view.Roots) != 1 || len(view.Operations) != 1 || view.Roots[0].Event != "enter" || !view.Roots[0].HasOperation || view.Operations[0].Kind != "finish" {
		return bad("requires exactly one charge cost and enter -> finish")
	}
	environment := skill.DefaultCompileEnvironment()
	ConfigureEnvironment(&environment)
	d, err := skill.Parse(definition(view.ID, view.Name, view.Description, view.CooldownTicks))
	if err != nil {
		return bad("invalid template identity")
	}
	reference, diagnostics := skill.Compile(d, environment)
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == skill.DiagnosticError {
			return bad("invalid template: " + diagnostic.Message)
		}
	}
	if reference == nil || view.CompilerSemanticsRevision != reference.CompilerSemanticsRevision() || view.Identity.SourceDocumentDigest != skill.InspectIdentity(reference).SourceDocumentDigest {
		return bad("source differs from the supported control template")
	}
	return view, nil
}
