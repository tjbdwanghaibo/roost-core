package skillcast

import (
	"cmp"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Binding is an immutable identity, not a damage command or a hit receipt.
// Source must own a charge balance; Target is frozen but validated by the TBS
// owner. Slot is a positive action slot whose actual budget TBS validates.
type Binding struct {
	CastID skill.CastID `json:"cast_id"`
	Line   uint64       `json:"line"`
	Slot   uint16       `json:"slot"`
	Source w.UnitID     `json:"source"`
	Target w.UnitID     `json:"target"`
}

type actionSlot struct {
	source w.UnitID
	slot   uint16
}

// Controller owns a real Runtime and a small synchronous charge Host. There is
// no duplicate timer, refund policy or cancellation state machine here. Round
// zero is the initial boundary; one Runtime tick is one logical TBS round.
type Controller struct {
	program *skill.Program
	view    skill.ProgramView
	runtime *skill.Runtime
	host    *controlHost
	pending map[skill.CastID]Binding
	lines   map[uint64]skill.CastID
	slots   map[actionSlot]skill.CastID
	fault   error
}

func runtimeOptions() skill.RuntimeOptions {
	// An entire TBS manifest may finish in one Advance. Keep at least that many
	// terminal casts until Controller has extracted every release. MaxAbilities
	// bounds distinct source owners, not number of casts. No spawns/passives are
	// admitted, but Runtime requires positive limits and sufficient root capacity.
	return skill.RuntimeOptions{
		MaxActiveCasts: w.MaxOrders, CompletedCastLimit: w.MaxOrders,
		MaxAbilities: w.MaxMembers, MaxOwnedSpawns: 1, MaxStopPendingSpawns: 1,
		MaxQueuedTasks: 1, RootEventLimit: w.MaxOrders + 4,
		CheckpointMaxBytes:   skill.RuntimeCheckpointMaxBytes,
		CheckpointMaxRecords: skill.RuntimeCheckpointMaxRecords,
	}
}

func controller(program *skill.Program, view skill.ProgramView, host *controlHost) *Controller {
	return &Controller{program: program, view: view, host: host,
		pending: map[skill.CastID]Binding{}, lines: map[uint64]skill.CastID{}, slots: map[actionSlot]skill.CastID{}}
}

// New validates the complete program BEFORE constructing a Runtime or paying
// anything. charges is copied, including zero balances. IDs may be sparse.
func New(program *skill.Program, charges map[w.UnitID]int64) (*Controller, error) {
	view, err := validateProgram(program)
	if err != nil {
		return nil, err
	}
	host, err := newHost(view.Authority, charges)
	if err != nil {
		return nil, err
	}
	c := controller(program, view, host)
	c.runtime = skill.NewRuntime(host, runtimeOptions())
	return c, nil
}

// Restore never calls Start, Advance or PayCosts. The supplied program must be
// the approved template and match both identity and authority. Core validates
// its checkpoint; Controller then checks the public Runtime.StateSnapshot,
// including PrimaryTarget, against EVERY frozen pending binding in both directions.
func Restore(program *skill.Program, snapshot Snapshot) (*Controller, error) {
	view, err := validateProgram(program)
	if err != nil {
		return nil, err
	}
	if snapshot.Version != SnapshotVersion || snapshot.ProgramID != view.ID || snapshot.GameplayDigest != view.Identity.GameplayDigest || snapshot.Round > math.MaxInt64 || snapshot.Host.Tick != skill.Tick(snapshot.Round) || snapshot.Host.Revision == 0 || snapshot.Host.Authority != view.Authority || len(snapshot.Pending) > w.MaxOrders {
		return nil, fmt.Errorf("%w: version, program or host boundary", ErrSnapshot)
	}
	checksum, err := snapshotChecksum(snapshot)
	if err != nil || subtle.ConstantTimeCompare([]byte(checksum), []byte(snapshot.Checksum)) != 1 {
		return nil, fmt.Errorf("%w: envelope checksum", ErrSnapshot)
	}
	if err := validateCharges(snapshot.Host.Charges); err != nil {
		return nil, err
	}
	host := &controlHost{state: snapshot.Host}
	host.state = host.snapshot() // detach caller-owned map
	c := controller(program, view, host)
	for _, binding := range snapshot.Pending {
		if binding.CastID == 0 {
			return nil, fmt.Errorf("%w: zero cast", ErrSnapshot)
		}
		if err := c.validateBinding(binding); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSnapshot, err)
		}
		if _, exists := c.pending[binding.CastID]; exists {
			return nil, fmt.Errorf("%w: duplicate cast", ErrSnapshot)
		}
		c.add(binding)
	}
	resolver := skill.ProgramResolverFunc(func(id, digest string) (*skill.Program, error) {
		if id != view.ID || digest != view.Identity.GameplayDigest {
			return nil, skill.ErrCheckpointProgram
		}
		return program, nil
	})
	c.runtime, err = restoreControlRuntime(c, snapshot, resolver)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSnapshot, err)
	}
	if err := c.validateBoundary(); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Controller) usable() error {
	if c == nil || c.runtime == nil || c.host == nil {
		return ErrDiscard
	}
	if c.fault != nil {
		return fmt.Errorf("%w: %v", ErrDiscard, c.fault)
	}
	return nil
}
func (c *Controller) failed(err error) error {
	c.fault = err
	return err
}

func (c *Controller) validateBinding(binding Binding) error {
	if binding.Line == 0 || binding.Slot == 0 || binding.Source <= 0 || binding.Target <= 0 || binding.Source == binding.Target {
		return fmt.Errorf("%w: nonpositive identity or self target", ErrBinding)
	}
	if _, known := c.host.state.Charges[binding.Source]; !known {
		return fmt.Errorf("%w: unknown resource owner %d", ErrBinding, binding.Source)
	}
	if _, exists := c.lines[binding.Line]; exists {
		return fmt.Errorf("%w: pending line %d", ErrBinding, binding.Line)
	}
	if _, exists := c.slots[actionSlot{binding.Source, binding.Slot}]; exists {
		return fmt.Errorf("%w: pending source/slot", ErrBinding)
	}
	return nil
}
func (c *Controller) add(binding Binding) {
	c.pending[binding.CastID] = binding
	c.lines[binding.Line] = binding.CastID
	c.slots[actionSlot{binding.Source, binding.Slot}] = binding.CastID
}
func (c *Controller) remove(binding Binding) {
	delete(c.pending, binding.CastID)
	delete(c.lines, binding.Line)
	delete(c.slots, actionSlot{binding.Source, binding.Slot})
}

// Start freezes a fresh binding at the Runtime's current tick. CastID MUST be
// zero on input; Runtime allocates it. A successful return has already paid one
// charge. Cooldowns are checked and owned by Runtime, never mirrored here.
// The caller deduplicates commands; retries are not new Start calls.
func (c *Controller) Start(binding Binding) (Binding, error) {
	if err := c.usable(); err != nil {
		return Binding{}, err
	}
	if binding.CastID != 0 {
		return Binding{}, fmt.Errorf("%w: Start requires zero CastID", ErrBinding)
	}
	if err := c.validateBinding(binding); err != nil {
		return Binding{}, err
	}
	if len(c.pending) >= w.MaxOrders {
		return Binding{}, fmt.Errorf("%w: pending capacity", ErrBinding)
	}
	// Reserve tick arithmetic for the fixed one-tick windup and cooldown.
	now := c.runtime.CurrentTick()
	if now >= math.MaxInt64 || c.view.CooldownTicks > skill.Tick(math.MaxInt64)-now {
		return Binding{}, ErrRound
	}
	id, err := c.runtime.Start(c.program, skill.CastInput{Caster: skill.EntityID(binding.Source), Target: skill.EntityID(binding.Target)})
	if err != nil {
		return Binding{}, c.failed(err)
	}
	binding.CastID = id
	c.add(binding)
	return binding, nil
}

// Advance advances logical time monotonically (equal rounds are idempotent),
// and returns each newly released binding once, sorted by Line. It does NOT
// mark it as fired, modify HP or publish a plan. The owner must not skip TBS
// boundaries that matter just because Runtime can catch up over multiple ticks.
// Cancel before this call if the cutoff policy cancels a cast before its due
// work: after Advance executes that work, a cancellation is too late.
func (c *Controller) Advance(round uint64) ([]Binding, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	if round > math.MaxInt64 || skill.Tick(round) < c.runtime.CurrentTick() {
		return nil, ErrRound
	}
	if err := c.runtime.Advance(skill.Tick(round)); err != nil {
		return nil, c.failed(err)
	}
	bindings := c.Pending()
	var released []Binding
	for _, binding := range bindings {
		cast, ok := c.runtime.InspectCast(binding.CastID)
		if !ok {
			return nil, c.failed(fmt.Errorf("%w: pending cast disappeared", ErrSnapshot))
		}
		switch {
		case cast.Status == skill.CastFinished && cast.WindowStage == skill.CastWindowComplete && cast.Committed:
			released = append(released, binding)
		case cast.Status == skill.CastSuspended && cast.WindowStage == skill.CastWindowCommitted && cast.Committed:
			// Equal-round Advance: the next tick's Runtime task is still pending.
		default:
			return nil, c.failed(fmt.Errorf("%w: unexpected cast state %s/%s", ErrSnapshot, cast.Status, cast.WindowStage))
		}
	}
	for _, binding := range released {
		c.remove(binding)
	}
	if err := c.validateBoundary(); err != nil {
		return nil, c.failed(err)
	}
	return released, nil
}

// Cancel removes only an active binding. Runtime cancels its scheduled window;
// it never refunds a committed charge. A duplicate/late cancel returns an error.
func (c *Controller) Cancel(castID skill.CastID) (Binding, error) {
	if err := c.usable(); err != nil {
		return Binding{}, err
	}
	binding, exists := c.pending[castID]
	if !exists {
		return Binding{}, fmt.Errorf("%w: cast is not pending", ErrBinding)
	}
	if err := c.runtime.Cancel(castID); err != nil {
		return Binding{}, c.failed(err)
	}
	cast, exists := c.runtime.InspectCast(castID)
	if !exists || cast.Status != skill.CastFinished || cast.WindowStage != skill.CastWindowCancelled || !cast.Committed {
		return Binding{}, c.failed(fmt.Errorf("%w: cancellation did not terminate the window", ErrSnapshot))
	}
	c.remove(binding)
	return binding, nil
}

// Pending returns an independent, stable-order copy. It is not a mutable roster.
func (c *Controller) Pending() []Binding {
	if c == nil {
		return nil
	}
	bindings := make([]Binding, 0, len(c.pending))
	for _, binding := range c.pending {
		bindings = append(bindings, binding)
	}
	slices.SortFunc(bindings, func(a, b Binding) int { return cmp.Compare(a.Line, b.Line) })
	return bindings
}

func (c *Controller) Charge(id w.UnitID) (int64, bool) {
	if c == nil || c.host == nil {
		return 0, false
	}
	amount, ok := c.host.state.Charges[id]
	return amount, ok
}

// Checkpoint returns detached data for candidate isolation. Keep Advance
// releases with that candidate and Plan: this value alone omits handed-off work.
// It must not be used to resume an interrupted WorldTBS encounter.
func (c *Controller) Checkpoint() (Snapshot, error) {
	if err := c.usable(); err != nil {
		return Snapshot{}, err
	}
	if err := c.validateBoundary(); err != nil {
		return Snapshot{}, c.failed(err)
	}
	snapshot := Snapshot{Version: SnapshotVersion, ProgramID: c.view.ID, GameplayDigest: c.view.Identity.GameplayDigest,
		Round: uint64(c.runtime.CurrentTick()), Host: c.host.snapshot(), Pending: c.Pending()}
	if err := checkpointControlRuntime(c, &snapshot); err != nil {
		return Snapshot{}, c.failed(err)
	}
	var err error
	snapshot.Checksum, err = snapshotChecksum(snapshot)
	if err != nil {
		return Snapshot{}, c.failed(err)
	}
	return snapshot, nil
}

func snapshotChecksum(snapshot Snapshot) (string, error) {
	snapshot.Checksum = ""
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:]), nil
}

func (c *Controller) validateBoundary() error {
	state := c.runtime.StateSnapshot()
	bad := func(why string) error { return fmt.Errorf("%w: %s", ErrSnapshot, why) }
	if state.Tick < 0 || state.Tick != c.host.state.Tick || state.WorldRevision != c.host.state.Revision || len(c.pending) > w.MaxOrders {
		return bad("runtime/host clock or revision mismatch")
	}
	if len(state.Spawns) != 0 || len(state.ActivePolicies) != 0 || len(state.PersistentStates) != 0 || len(state.SkillResources) != 0 {
		return bad("unsupported runtime state")
	}
	seen := make(map[skill.CastID]bool, len(c.pending))
	for _, cast := range state.Casts {
		if cast.ProgramID != c.view.ID || cast.GameplayDigest != c.view.Identity.GameplayDigest || !cast.Committed || cast.Failure != "" || cast.PrimaryTarget <= 0 || cast.StartTick < 0 || cast.StartTick > state.Tick || cast.VisibleRevision > state.WorldRevision {
			return bad("invalid cast identity or timeline")
		}
		if _, known := c.host.state.Charges[w.UnitID(cast.Caster)]; !known {
			return bad("unknown cast owner")
		}
		binding, pending := c.pending[cast.ID]
		if pending {
			if skill.EntityID(binding.Source) != cast.Caster || skill.EntityID(binding.Target) != cast.PrimaryTarget || cast.StartTick != state.Tick || cast.Status != skill.CastSuspended || cast.WindowStage != skill.CastWindowCommitted {
				return bad("pending binding does not match the frozen active cast")
			}
			seen[cast.ID] = true
		} else if cast.Status != skill.CastFinished || (cast.WindowStage != skill.CastWindowComplete && cast.WindowStage != skill.CastWindowCancelled) {
			return bad("runtime has an unbound active cast")
		}
	}
	if len(seen) != len(c.pending) {
		return bad("pending binding has no runtime cast")
	}
	for _, ability := range state.Abilities {
		if ability.ProgramID != c.view.ID || ability.GameplayDigest != c.view.Identity.GameplayDigest || !ability.Enabled || len(ability.Overlays) != 0 {
			return bad("unsupported ability state")
		}
		if _, known := c.host.state.Charges[w.UnitID(ability.Owner)]; !known {
			return bad("unknown ability owner")
		}
	}
	for _, cooldown := range state.Cooldowns {
		if cooldown.ProgramID != c.view.ID {
			return bad("unexpected cooldown program")
		}
		if _, known := c.host.state.Charges[w.UnitID(cooldown.Caster)]; !known {
			return bad("unknown cooldown owner")
		}
	}
	return nil
}
