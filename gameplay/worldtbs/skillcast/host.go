package skillcast

import (
	"fmt"
	"maps"
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// HostSnapshot is the complete control host, not a TBS combat snapshot. This
// host never emits world events, so there is no external event queue/cursor to
// restore. Runtime's own lifecycle events remain Runtime-owned. Charges contains
// known resource owners only; target eligibility remains the TBS owner's job.
type HostSnapshot struct {
	Authority skill.AuthorityIdentity `json:"authority"`
	Revision  skill.WorldRevision     `json:"revision"`
	Tick      skill.Tick              `json:"tick"`
	Charges   map[w.UnitID]int64      `json:"charges"`
}

type controlHost struct{ state HostSnapshot }

var _ skill.Host = (*controlHost)(nil)

func newHost(authority skill.AuthorityIdentity, charges map[w.UnitID]int64) (*controlHost, error) {
	if err := validateCharges(charges); err != nil {
		return nil, err
	}
	return &controlHost{state: HostSnapshot{Authority: authority, Revision: 1, Charges: maps.Clone(charges)}}, nil
}

func validateCharges(charges map[w.UnitID]int64) error {
	if len(charges) > w.MaxMembers {
		return fmt.Errorf("%w: too many resource owners", ErrSnapshot)
	}
	for id, amount := range charges {
		if id <= 0 || amount < 0 || amount > w.MaxStat {
			return fmt.Errorf("%w: invalid charge balance for %d", ErrSnapshot, id)
		}
	}
	return nil
}

func (h *controlHost) snapshot() HostSnapshot {
	s := h.state
	s.Charges = maps.Clone(s.Charges)
	return s
}

func (h *controlHost) AuthorityIdentity() skill.AuthorityIdentity { return h.state.Authority }
func (h *controlHost) CurrentRevision() skill.WorldRevision       { return h.state.Revision }
func (h *controlHost) HostCapabilities() skill.HostCapabilityTable {
	return skill.HostCapabilityTable{Resources: []string{ResourceKey}, HostCapabilityCatalog: skill.HostCapabilityCatalog{Revision: "worldtbs-skillcast-1"}}
}

func (h *controlHost) requireRevision(revision skill.WorldRevision) error {
	if revision > h.state.Revision {
		return skill.ErrRevisionUnavailable
	}
	return nil
}

func (h *controlHost) Advance(tick skill.Tick) (skill.WorldRevision, error) {
	if tick < h.state.Tick || tick < 0 {
		return h.state.Revision, skill.ErrReverseAdvance
	}
	if tick == h.state.Tick {
		return h.state.Revision, nil
	}
	if uint64(h.state.Revision) == math.MaxUint64 {
		return h.state.Revision, fmt.Errorf("%w: revision exhausted", ErrSnapshot)
	}
	h.state.Tick = tick
	h.state.Revision++
	return h.state.Revision, nil
}

func (h *controlHost) Read(request skill.ReadRequest) (skill.ReadResult, error) {
	if err := h.requireRevision(request.Meta.RequiredRevision); err != nil {
		return skill.ReadResult{}, err
	}
	r, ok := request.Payload.(skill.ResourceRead)
	if !ok || r.Resource != ResourceKey {
		return skill.ReadResult{}, fmt.Errorf("%w: read %T", ErrUnsupported, request.Payload)
	}
	amount, found := h.state.Charges[w.UnitID(r.Entity)]
	if !found {
		return skill.ReadResult{}, skill.ErrEntityNotFound
	}
	return skill.ReadResult{Meta: skill.QueryResultMeta{Revision: h.state.Revision}, Value: skill.ResourceRuntimeValue(amount)}, nil
}

func (h *controlHost) PayCosts(payment skill.CostPayment) (skill.CommitReceipt, error) {
	if err := h.requireRevision(payment.Meta.RequiredRevision); err != nil {
		return skill.CommitReceipt{}, err
	}
	amount, found := h.state.Charges[w.UnitID(payment.Entity)]
	if !found {
		return skill.CommitReceipt{}, skill.ErrEntityNotFound
	}
	// Validate and total everything before touching the balance or revision.
	var total int64
	for _, entry := range payment.Entries {
		if entry.Handle != ResourceHandle || (entry.Resource != "" && entry.Resource != ResourceKey) || entry.Amount < 0 || entry.Amount > w.MaxStat-total {
			return skill.CommitReceipt{}, fmt.Errorf("%w: invalid charge payment", ErrUnsupported)
		}
		total += entry.Amount
	}
	if total > amount {
		return skill.CommitReceipt{}, skill.ErrInsufficientResource
	}
	if total == 0 {
		return skill.CommitReceipt{Revision: h.state.Revision}, nil
	}
	if uint64(h.state.Revision) == math.MaxUint64 {
		return skill.CommitReceipt{}, fmt.Errorf("%w: revision exhausted", ErrSnapshot)
	}
	h.state.Charges[w.UnitID(payment.Entity)] = amount - total
	h.state.Revision++
	return skill.CommitReceipt{Revision: h.state.Revision, Changed: true}, nil
}

func (*controlHost) Events(skill.EventCursor) []skill.RuntimeEvent { return nil }
func (*controlHost) Select(skill.SelectRequest) (skill.SelectResult, error) {
	return skill.SelectResult{}, ErrUnsupported
}
func (*controlHost) Apply(skill.EffectCommand) (skill.EffectResult, error) {
	return skill.EffectResult{}, ErrUnsupported
}
func (*controlHost) ReadState(skill.StateReadRequest) (skill.StateReadResult, error) {
	return skill.StateReadResult{}, ErrUnsupported
}
func (*controlHost) ModifyState(skill.StateMutationCommand) (skill.StateMutationResult, error) {
	return skill.StateMutationResult{}, ErrUnsupported
}
func (*controlHost) StepSpawn(skill.SpawnStepCommand, skill.SpawnHostState) (skill.SpawnStepResult, error) {
	return skill.SpawnStepResult{}, ErrUnsupported
}
func (*controlHost) StopSpawn(skill.SpawnStopCommand, skill.SpawnHostState) (skill.CommitReceipt, error) {
	return skill.CommitReceipt{}, ErrUnsupported
}
