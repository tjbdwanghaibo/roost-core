package fieldbattle

import w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"

// Trace is a JSON-encodable confirmed prefix; on error its Input can be replayed
// from seeds, including the failed round. No duration, map or callback delivery
// order is serialized. Use an exact integer JSON reader for uint64 line IDs.
type Trace struct {
	Input  Input
	Rounds []RoundTrace
}

// Cast identifies ONE paid windup. Due settlement never looks at the caster's
// current selected target. The original slot is reserved on both manifests;
// Cost charges are spent ONCE, not again on release or on cancellation.
type Cast struct {
	CastRound, DueRound uint64
	Source, Target      w.UnitID
	Line                uint64
	Slot, Cost          uint16
}
type CastEvent struct {
	Cast   Cast
	Status string // queued, released or cancelled
	Reason string // empty unless cancelled
}
type Choice struct {
	Source w.UnitID
	Slot   uint16
	Line   uint64 // zero if no target was selected
	Target w.UnitID
	Reason string
}

// Attack pairs the planned dispatch with the actual live Compute observation
// (including zero-damage windup). Not-fired has no computed Hit. ShieldLoss and
// HPLoss come from the target receipt and exclude counter-strikes and overkill.
// Even a line absorbed/overkilling in the same phase can have been fired.
type Attack struct {
	Order              w.Order
	Skill, Status      string
	SourceHP, TargetHP int64 // actual phase snapshots for fired orders
	Hit                *w.Hit
	ShieldLoss, HPLoss int64
}
type Balance struct {
	Source  w.UnitID
	Charges uint16
}
type RoundTrace struct {
	Round            uint64
	Input            RoundInput
	Arrived, Waiting []w.UnitID // new at this seal; received after this seal
	Choices          []Choice
	PendingBefore    []Cast
	Plan             w.Plan // actual normalized Engine input, not an approximation
	Attacks          []Attack
	Outcomes         []w.Outcome // sorted target receipts: all HP/shield losses, deaths, captures, counters
	CastEvents       []CastEvent
	PendingAfter     []Cast
	Balances         []Balance
}
