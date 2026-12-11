package managed

import (
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
)

// SimulationHooks run synchronously on the existing single world owner. Before
// may submit trusted NPC intents or edit the map; never retain World. Snapshots
// and shots are borrowed read-only values. Never wait for IO or a ticket here.
// WorldInputs receives the cumulative drain outcome bins for this run, not
// host-wide counts. Called after publication and before EndStep, both outside
// TickTiming.Work. EndStep retains its rejection and publication-overflow totals. This interface
// cannot change seats, replication mode, timeouts, tick rate or queue sizes.
type SimulationHooks struct {
	Before      func(uint64, *fpsarena.World, *navmanager.Snapshot)
	Start       func(fpsarena.Snapshot, time.Time)
	Observe     func(fpsarena.Snapshot, []fpsarena.ExecutedShot)
	EndStep     func(t fpsroom.TickTiming, rejectedInputs, queueDisconnects uint64)
	WorldInputs func(fpsroom.TickTiming, fpsroom.WorldInputCounts)
}
