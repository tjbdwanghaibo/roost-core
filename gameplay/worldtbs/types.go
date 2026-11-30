// Package worldtbs drives open-world combat on explicit logical rounds. Geography
// chooses a single writer for each unit; it does not choose which worker computes a line.
package worldtbs

import "context"

type UnitID int64
type ZoneID int32
type Phase uint8

const (
	Intercept Phase = iota + 1
	Clash
	Siege
)

// Unit is a committed snapshot. HP==0 is terminal until a host creates another identity.
// Faction is the troop's side; for a fallen City it records who captured the objective.
type Unit struct {
	ID                UnitID
	Zone              ZoneID
	Epoch             uint64
	Round             uint64
	HP, Shield, Power int64
	Faction           int32
	City              bool
	Actions           uint16 // per-round outgoing action budget
	Counter           int64  // one retaliatory strike per round (not one per attacker)
}

type Member struct {
	ID     UnitID
	Zone   ZoneID
	Epoch  uint64
	MoveTo ZoneID
} // MoveTo=0: no handoff
// Orders are one-round directed lines. Line is stable within a plan. Slot is a 1-based
// action slot for this source across ALL phases. Slots cannot be double spent.
type Order struct {
	Line           uint64
	Slot           uint16
	Phase          Phase
	Source, Target UnitID
}

const DefaultRuleID = "worldtbs.v1"

// Plan is an explicit closed manifest for ONE active set, not the world's membership list.
// Submit only after the owner has accepted the inputs for Round. Later arrivals use a later round.
// RuleID pins the rules for recovery; the default is DefaultRuleID. Custom rule
// implementations must assign a new ID whenever deterministic outputs can change.
type Plan struct {
	RuleID  string
	ID      string
	Round   uint64
	Members []Member
	Orders  []Order
}
type TaskKey struct {
	Plan  string
	Round uint64
	Phase Phase
	Line  uint64
}
type Task struct {
	Key            TaskKey
	Source, Target Unit
}

// Hit is a proposal; neither a health mutation nor a receipt. Compute is trusted, pure and
// deterministic; a retry uses identical value snapshots. It must return promptly on cancellation.
type Hit struct {
	Key            TaskKey
	Source, Target UnitID
	Damage         int64
}
type Compute func(context.Context, Task) (Hit, error)
type Fact struct {
	Round  uint64
	Unit   UnitID
	Phase  Phase
	Kind   string
	Source UnitID
	Line   uint64
	Amount int64
}
type Outcome struct {
	Unit  Unit
	Facts []Fact
}

// SnapshotStore reserves participants against conflicting rounds BEFORE any computation;
// a target commits final state, stable facts and handoff in a single idempotent operation.
// A replay gets the ORIGINAL starting snapshots, including after partial publication.
type SnapshotStore interface {
	Begin(Plan) (map[UnitID]Unit, error)
	Commit(planID string, outcome Outcome) error
	Lookup(UnitID) (Unit, bool)
	// true when all participants are committed; stable order. The returned slices
	// (including each Facts) belong to the caller: the engine retains them without copying.
	Results(planID string) ([]Outcome, bool)
}

type Config struct {
	// Required for custom Compute; instrumentation preserving the built-in rules may name DefaultRuleID.
	RuleID                                              string
	ZoneWorkers, ComputeWorkers, MaxActive, MaxAttempts int
	Compute                                             Compute
	// DirectSiegeCommit 是可选的构图方式，默认关闭。打开后，Siege 相出击方的提交直接等待
	// 前相端点和它每条出线的目标城主击，不再经过本相的两次恒等归并。战果、回执顺序和
	// 恢复语义与默认相同，可以在重启之间切换；每个出击方少调度两个节点。
	DirectSiegeCommit bool
}

const (
	MaxMembers       = 8192
	MaxOrders        = 32768
	MaxStat    int64 = 1_000_000_000
)
