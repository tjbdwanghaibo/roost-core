package skill

import (
	"errors"
	"reflect"
	"slices"
	"unicode/utf8"
)

// ErrControlCandidateUnsupported means the runtime contains state outside the
// deliberately narrow control-only candidate contract. No state is omitted or
// silently converted to a byte checkpoint on this error.
var ErrControlCandidateUnsupported = errors.New("skill: unsupported control-memory candidate state")

// RuntimeControlCandidate is an immutable, process-local control boundary.
// It is not a full Runtime clone or a persistence format: like Checkpoint,
// delivery buffers are rebuilt, not replayed. Zero values are invalid. Only
// entity-input, control-only states are supported; the caller must separately
// admit its Program and provide an independent Host for each restored branch.
// Unlike explicit Checkpoint, this boundary has no serialized-byte size limit.
// Runtime capacities, complete retained history and record-entry limits still
// apply. JSON parser token/container budgets are wire-only, like its checksum:
// there are no untrusted encoded bytes to parse at this boundary.
type RuntimeControlCandidate struct {
	version uint32
	payload runtimeCheckpointPayload
}

// CaptureControlCandidate captures a detached, immutable boundary under the
// Runtime lock. Host ownership/serialization remains the caller's responsibility.
func (runtime *Runtime) CaptureControlCandidate() (*RuntimeControlCandidate, error) {
	if runtime == nil {
		return nil, ErrCheckpointCorrupt
	}
	runtime.mutex.Lock()
	defer runtime.mutex.Unlock()
	if runtime.host == nil {
		return nil, ErrCheckpointHostMismatch
	}
	if runtime.options.PassiveRouter != nil || runtime.options.TraceSink != nil {
		return nil, ErrControlCandidateUnsupported
	}
	// Inspect the source values before checkpoint conversion: JSON used to erase
	// private/non-kind data, and an in-memory boundary must not silently preserve it.
	for _, cast := range runtime.casts {
		if cast == nil || cast.detachedSpawn != nil || cast.evalContext != evalCastFlow || !zeroControlEvent(cast.detachedEvent) || len(cast.inputs) != 1 || !controlEntityValue(cast.inputs[0], cast.primaryTarget) || len(cast.memory) != 0 || len(cast.locals) != 0 || len(cast.snapshots) != 0 || len(cast.randomInvocations) != 0 || len(cast.eventContext.gameplayTags) != 0 {
			return nil, ErrControlCandidateUnsupported
		}
	}
	for _, frame := range runtime.frames {
		if len(frame) != 0 {
			return nil, ErrControlCandidateUnsupported
		}
	}
	unsupported := false
	p, err := runtime.checkpointPayloadLockedEqual(func(a, b RuntimeStateSnapshot) bool {
		if !controlSnapshotSupported(a) || !controlSnapshotSupported(b) {
			unsupported = true
			return false
		}
		return controlSnapshotsEqualAdmitted(a, b)
	})
	if unsupported {
		return nil, ErrControlCandidateUnsupported
	}
	if err != nil {
		return nil, err
	}
	if !controlPayloadSupported(p) {
		return nil, ErrControlCandidateUnsupported
	}
	if checkpointRecordCount(p) > runtime.options.CheckpointMaxRecords || !validCheckpointRuntimeLimits(p) {
		return nil, ErrCheckpointCorrupt
	}
	if runtime.host.CurrentRevision() != p.WorldRevision || !authorityMatches(p.Authority, runtime.host.AuthorityIdentity()) {
		return nil, ErrCheckpointHostMismatch
	}
	// The builder already detaches all admitted value/task/ability records. Only
	// baseline was previously borrowed until JSON encoding; detach it now, and
	// again on every restore. No source Runtime, Host or callback is retained.
	p = detachedCheckpointPayload(p)
	for i := range p.Casts {
		p.Casts[i].EventContext.EventContext.gameplayTags = nil
	}
	return &RuntimeControlCandidate{version: RuntimeCheckpointVersion, payload: p}, nil
}

// RestoreControlCandidate reconstructs an independent branch without reading
// external event frontiers or paying/replaying anything. Explicit RestoreRuntime
// keeps all of its wire parsing, checksum and byte-limit checks unchanged.
func RestoreControlCandidate(host Host, options RuntimeOptions, candidate *RuntimeControlCandidate, resolver ProgramResolver) (*Runtime, error) {
	if candidate == nil || candidate.version != RuntimeCheckpointVersion || host == nil || resolver == nil {
		return nil, ErrCheckpointCorrupt
	}
	if options.PassiveRouter != nil || options.TraceSink != nil {
		return nil, ErrControlCandidateUnsupported
	}
	if options.CheckpointMaxBytes <= 0 {
		options.CheckpointMaxBytes = 16 << 20
	} else if options.CheckpointMaxBytes > RuntimeCheckpointMaxBytes {
		options.CheckpointMaxBytes = RuntimeCheckpointMaxBytes
	}
	if options.CheckpointMaxRecords <= 0 {
		options.CheckpointMaxRecords = 200000
	} else if options.CheckpointMaxRecords > RuntimeCheckpointMaxRecords {
		options.CheckpointMaxRecords = RuntimeCheckpointMaxRecords
	}
	if !controlPayloadSupported(candidate.payload) {
		return nil, ErrControlCandidateUnsupported
	}
	if checkpointRecordCount(candidate.payload) > options.CheckpointMaxRecords {
		return nil, ErrCheckpointCorrupt
	}
	p := detachedCheckpointPayload(candidate.payload)
	return restoreRuntimePayloadBoundary(host, options, p, resolver, controlSnapshotsEqual)
}

// All fields other than the canonical entity value must be empty. This prevents
// private opaque IDs or unused-kind data from changing the old wire semantics.
func controlEntityValue(v RuntimeValue, target EntityID) bool {
	if !v.present || v.typ != (valueType{Base: valueKindEntity}) || v.entity != target || target <= 0 {
		return false
	}
	return v.integer == 0 && !v.boolean && v.text == "" && v.position == (Position{}) && v.direction == (Direction{}) && v.hit == (Hit{}) && len(v.path) == 0 && v.ability == (AbilityRef{}) && v.status == (StatusInstanceRef{}) && len(v.entities) == 0 && len(v.strings) == 0 && v.snapshot == (SnapshotToken{}) && v.spawn == 0 && v.effectResult.typ == "" && v.effectResult.outcome == (ResultOutcome{}) && len(v.effectResult.fields) == 0
}

func zeroControlEvent(e EventContext) bool {
	return e.EventID == 0 && e.RootEventID == 0 && e.ParentEventID == 0 && e.Tick == 0 && e.WorldRevision == 0 && e.EmissionSequence == 0 && e.Source == 0 && e.Owner == 0 && e.Target == 0 && e.SkillID == "" && e.CastID == 0 && e.EffectIndex == 0 && e.SpawnID == 0 && e.DamageType == 0 && e.Element == 0 && e.ProcDepth == 0 && e.ProcCoefficientBP == 0 && e.Result == "" && e.MembershipTicks == 0 && e.EnterCount == 0 && len(e.gameplayTags) == 0
}

func controlText(values ...string) bool {
	for _, value := range values {
		if !utf8.ValidString(value) || len(value) > 1<<20 {
			return false
		}
	}
	return true
}
func controlProgramRef(p checkpointProgramRef) bool {
	return controlText(p.ID, p.GameplayDigest, p.PresentationDigest, p.SemanticsRevision, p.Authority.Revision, p.Authority.Digest)
}
func controlPayloadSupported(p runtimeCheckpointPayload) bool {
	if !controlText(p.Authority.Revision, p.Authority.Digest, p.SemanticsRevision) || len(p.Spawns) != 0 || len(p.SkillStates) != 0 || len(p.ActivePolicies) != 0 || len(p.ProcLedger) != 0 || !controlSnapshotSupported(p.StateMutationBaseline) {
		return false
	}
	var previous CastID
	for _, c := range p.Casts {
		if c.ID <= previous {
			return false
		}
		previous = c.ID
		if !controlProgramRef(c.Program) || !controlText(string(c.Status), string(c.WindowStage), c.Failure, c.ReleaseReason, c.PendingRootEvent, c.EventContext.SkillID, c.EventContext.Result) || len(c.Inputs) != 1 || len(c.Memory) != 0 || len(c.Locals) != 0 || len(c.Snapshots) != 0 || len(c.RandomInvocations) != 0 || len(c.EventContext.GameplayTags) != 0 || len(c.EventContext.EventContext.gameplayTags) != 0 {
			return false
		}
		v, err := restoreCheckpointValue(c.Inputs[0])
		if err != nil || !controlEntityValue(v, c.PrimaryTarget) {
			return false
		}
	}
	var previousFrame FrameID
	for _, f := range p.Frames {
		if f.ID <= previousFrame || len(f.Values) != 0 {
			return false
		}
		previousFrame = f.ID
	}
	for _, task := range p.Tasks {
		if task.Kind != "cast_execute" || task.Frame == 0 || task.CastID == 0 {
			return false
		}
		// Only these fields can be emitted by castExecuteTask. Reject stale or
		// future task payloads rather than silently dropping unsupported fields.
		want := checkpointTask{DueTick: task.DueTick, Sequence: task.Sequence, Kind: task.Kind, CastID: task.CastID, PhaseToken: task.PhaseToken, Frame: task.Frame}
		if !reflect.DeepEqual(task, want) {
			return false
		}
		index, found := slices.BinarySearchFunc(p.Casts, task.CastID, func(c checkpointCast, id CastID) int {
			if c.ID < id {
				return -1
			}
			if c.ID > id {
				return 1
			}
			return 0
		})
		if !found || p.Casts[index].PhaseToken != task.PhaseToken {
			return false
		}
		_, found = slices.BinarySearchFunc(p.Frames, task.Frame, func(f checkpointFrame, id FrameID) int {
			if f.ID < id {
				return -1
			}
			if f.ID > id {
				return 1
			}
			return 0
		})
		if !found {
			return false
		}
	}
	for _, c := range p.Cooldowns {
		if !controlText(c.Skill) {
			return false
		}
	}
	for _, a := range p.Abilities {
		if !controlProgramRef(a.Program) || len(a.Tags) != 0 || len(a.Overlays) != 0 {
			return false
		}
	}
	for _, a := range p.AbilityByProgram {
		if !controlText(a.Skill) {
			return false
		}
	}
	return true
}

func controlSnapshotSupported(s RuntimeStateSnapshot) bool {
	if len(s.SkillResources) != 0 || len(s.Spawns) != 0 || len(s.ActivePolicies) != 0 || len(s.PersistentStates) != 0 {
		return false
	}
	for _, c := range s.Casts {
		if !controlText(c.ProgramID, c.GameplayDigest, string(c.Status), c.Failure, string(c.WindowStage), c.ReleaseReason) {
			return false
		}
	}
	for _, c := range s.Cooldowns {
		if !controlText(c.ProgramID) {
			return false
		}
	}
	for _, a := range s.Abilities {
		if !controlText(a.ProgramID, a.GameplayDigest) || len(a.Tags) != 0 || len(a.Overlays) != 0 {
			return false
		}
	}
	return true
}

// Complete equality in the admitted domain, including ALL clocks. Empty domains
// and empty tags/overlays use their existing JSON omitempty equality. Unsupported
// domains are rejected, never ignored. Schema-coverage tests guard new fields.
func controlSnapshotsEqual(a, b RuntimeStateSnapshot) bool {
	if !controlSnapshotSupported(a) || !controlSnapshotSupported(b) {
		return false
	}
	return controlSnapshotsEqualAdmitted(a, b)
}

func controlSnapshotsEqualAdmitted(a, b RuntimeStateSnapshot) bool {
	if a.Tick != b.Tick || a.WorldRevision != b.WorldRevision || a.LatestStateEventSequence != b.LatestStateEventSequence || a.LatestStateMutationSequence != b.LatestStateMutationSequence || a.LatestPresentationSequence != b.LatestPresentationSequence || !slices.Equal(a.Casts, b.Casts) || !slices.Equal(a.Cooldowns, b.Cooldowns) || len(a.Abilities) != len(b.Abilities) {
		return false
	}
	for i := range a.Abilities {
		left, right := a.Abilities[i], b.Abilities[i]
		left.Tags, right.Tags = nil, nil
		left.Overlays, right.Overlays = nil, nil
		if !reflect.DeepEqual(left, right) {
			return false
		}
	}
	return true
}
