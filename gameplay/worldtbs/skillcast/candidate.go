package skillcast

import (
	"fmt"
	"maps"
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Candidate is an immutable, process-local control boundary, not a serialized
// Snapshot or a restart credential. Its zero value is invalid. Multiple owners
// may restore independent branches from it, but CaptureCandidate and source
// Controller commands must still be serialized by the source owner.
type Candidate struct {
	program *skill.Program
	view    skill.ProgramView // private, read-only admission proof for immutable Program
	round   uint64
	host    HostSnapshot
	pending []Binding
	runtime *skill.RuntimeControlCandidate
}

// Boundary returns an independent balance table and the frozen logical clock.
func (candidate *Candidate) Boundary() (uint64, map[w.UnitID]int64) {
	if candidate == nil || candidate.runtime == nil {
		return 0, nil
	}
	return candidate.round, maps.Clone(candidate.host.Charges)
}

// CaptureCandidate seals and validates before a candidate can be published.
// Explicit Checkpoint retains its original wire format and 64MiB restriction;
// a byte-export failure must not be attempted on a live accepted controller.
func (c *Controller) CaptureCandidate() (*Candidate, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	if err := c.validateCandidateIndexes(); err != nil {
		return nil, c.failed(err)
	}
	if err := c.validateBoundary(); err != nil {
		return nil, c.failed(err)
	}
	runtime, err := c.runtime.CaptureControlCandidate()
	if err != nil {
		return nil, c.failed(err)
	}
	return &Candidate{program: c.program, view: c.view, round: uint64(c.runtime.CurrentTick()), host: c.host.snapshot(), pending: c.Pending(), runtime: runtime}, nil
}

func (c *Controller) validateCandidateIndexes() error {
	if len(c.lines) != len(c.pending) || len(c.slots) != len(c.pending) {
		return fmt.Errorf("%w: candidate index cardinality", ErrSnapshot)
	}
	for id, b := range c.pending {
		if id == 0 || b.CastID != id || b.Line == 0 || b.Slot == 0 || b.Source <= 0 || b.Target <= 0 || b.Source == b.Target || c.lines[b.Line] != id || c.slots[actionSlot{b.Source, b.Slot}] != id {
			return fmt.Errorf("%w: candidate binding indexes", ErrSnapshot)
		}
	}
	return nil
}

// RestoreCandidate never calls Start, Advance or PayCosts. For the same immutable
// Program it reuses its private template-admission proof, not repeated template
// JSON generation/compilation. A different Program undergoes full admission.
func RestoreCandidate(program *skill.Program, candidate *Candidate) (*Controller, error) {
	if candidate == nil || candidate.runtime == nil || candidate.program == nil {
		return nil, fmt.Errorf("%w: invalid memory candidate", ErrSnapshot)
	}
	view := candidate.view
	if program != candidate.program {
		var err error
		view, err = validateProgram(program)
		if err != nil {
			return nil, err
		}
	}
	if view.Identity != candidate.view.Identity || view.ID != candidate.view.ID || view.Authority != candidate.host.Authority || candidate.round > math.MaxInt64 || candidate.host.Tick != skill.Tick(candidate.round) || candidate.host.Revision == 0 || len(candidate.pending) > w.MaxOrders {
		return nil, fmt.Errorf("%w: memory candidate identity or clock", ErrSnapshot)
	}
	if err := validateCharges(candidate.host.Charges); err != nil {
		return nil, err
	}
	host := &controlHost{state: candidate.host}
	host.state = host.snapshot()
	c := controller(program, view, host)
	for _, binding := range candidate.pending {
		if binding.CastID == 0 {
			return nil, fmt.Errorf("%w: zero cast", ErrSnapshot)
		}
		if err := c.validateBinding(binding); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrSnapshot, err)
		}
		if _, ok := c.pending[binding.CastID]; ok {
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
	var err error
	c.runtime, err = skill.RestoreControlCandidate(host, runtimeOptions(), candidate.runtime, resolver)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSnapshot, err)
	}
	if err = c.validateBoundary(); err != nil {
		return nil, err
	}
	return c, nil
}
