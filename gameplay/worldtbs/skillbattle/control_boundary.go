package skillbattle

import (
	"fmt"
	"maps"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

// Exactly one representation is owned by a live boundary. The small clock and
// charge projection is separately owned and never masquerades as a Snapshot
// with a missing Runtime payload or checksum.
type controlBoundary struct {
	Round   uint64
	Charges map[w.UnitID]int64
	wire    *skillcast.Snapshot
	memory  *skillcast.Candidate
}

func sealControl(control *skillcast.Controller, memory bool) (controlBoundary, error) {
	if memory {
		candidate, err := control.CaptureCandidate()
		if err != nil {
			return controlBoundary{}, err
		}
		round, charges := candidate.Boundary()
		return controlBoundary{Round: round, Charges: charges, memory: candidate}, nil
	}
	snapshot, err := control.Checkpoint()
	if err != nil {
		return controlBoundary{}, err
	}
	return controlBoundary{Round: snapshot.Round, Charges: maps.Clone(snapshot.Host.Charges), wire: &snapshot}, nil
}
func (c *Campaign) restoreControl(boundary controlBoundary) (*skillcast.Controller, error) {
	if c.memoryCandidates {
		if boundary.memory == nil || boundary.wire != nil {
			return nil, fmt.Errorf("skillbattle: invalid memory boundary")
		}
		return skillcast.RestoreCandidate(c.cfg.Program, boundary.memory)
	}
	if boundary.wire == nil || boundary.memory != nil {
		return nil, fmt.Errorf("skillbattle: invalid wire boundary")
	}
	return skillcast.Restore(c.cfg.Program, *boundary.wire)
}

// NewWithMemoryCandidates explicitly selects process-local typed candidate
// boundaries for this encounter's lifetime. New remains the original byte-
// checkpoint path; Config's layout is unchanged. To revert, use New for future
// encounters. There is no automatic or supposedly lossless live switch: a large
// memory boundary may legitimately exceed explicit Checkpoint's 64MiB limit.
func NewWithMemoryCandidates(cfg Config, current []w.Unit, charges map[w.UnitID]int64) (*Campaign, error) {
	return newCampaign(cfg, current, charges, true)
}
