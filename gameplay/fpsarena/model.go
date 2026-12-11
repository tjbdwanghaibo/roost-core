// Package fpsarena is a fixed-step, single-owner game world. No native physics runtime is required.
package fpsarena

const SimHz = 60

type Vec3 struct{ X, Y, Z float64 }
type Kind uint8

const (
	Player Kind = iota + 1
	Crate
	Door
	Glass
	Bolt
)

// Player-only simulation flags. Zero remains the original grounded/manual state.
const (
	PlayerAirborne     uint16 = 1 << 8
	PlayerNavPending   uint16 = 1 << 9
	PlayerNavFollowing uint16 = 1 << 10
	PlayerNavFailed    uint16 = 1 << 11
)

type Entity struct {
	ID       uint64
	Kind     Kind
	Pos, Vel Vec3
	HP       int16
	Flags    uint16
}
type Pair struct{ A, B uint64 } // current combat relevance; viewer A must receive B at the hot rate.
type Event struct {
	Tick, Actor, Target uint64
	Seq                 uint32
	Kind                string
}
type Snapshot struct {
	Epoch, Tick uint64
	Entities    []Entity
	Hot         []Pair
	Events      []Event
}

// Input is an intent for the authenticated seat; it cannot choose an origin, target ID or damage.
// Action is empty, "fire", "bolt", or "use". SeenTick is server-validated for historical queries.
type Input struct {
	Seq            uint32
	MoveX, MoveZ   float64
	Aim            Vec3
	Action         string
	SeenTick       uint64
	Sprint         bool    // held modifier of manual axes, not an action or a requested speed
	Jump, Navigate bool    // jump is an edge, Navigate requests a server-planned ground route
	GoalX, GoalZ   float64 // requested destination, never a client-supplied actor position
}
