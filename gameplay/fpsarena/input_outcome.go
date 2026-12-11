package fpsarena

// InputOutcome is the first applicable branch of SubmitClassified, not an error
// string, a prediction at enqueue time, or a verdict on the eventual shot.
// This vocabulary is process-local (never sent on the wire). Append new bins.
type InputOutcome uint8

const (
	InputAccepted           InputOutcome = iota // new sequence and intent committed
	InputDuplicate                              // last sequence; nil error, no mutation
	InputInvalidSeatSeqAxes                     // invalid seat, zero sequence, or bad axes
	InputInvalidSprint
	InputInvalidNavigation
	InputUnexpectedGoal
	InputUnknownAction
	InputEmptyAim
	InputObserverAction
	InputDeadAtApply // only an HP guard that actually rejected this input
	InputStaleSequence
	InputSequenceAhead
	InputSeenTickFuture
	InputSeenTickExpired
	InputTickBudget
	InputActionPending
	InputActionCooldown
	InputBoltLimit
	InputNavigationRate
	InputOutcomeCount // exclusive upper bound; not an outcome
)

var inputOutcomeNames = [InputOutcomeCount]string{
	InputAccepted:           "accepted",
	InputDuplicate:          "duplicate",
	InputInvalidSeatSeqAxes: "seat_seq0_or_axes",
	InputInvalidSprint:      "sprint_validation",
	InputInvalidNavigation:  "navigate_validation",
	InputUnexpectedGoal:     "unexpected_goal",
	InputUnknownAction:      "unknown_action",
	InputEmptyAim:           "empty_aim",
	InputObserverAction:     "observer_action",
	InputDeadAtApply:        "ignored_dead_at_apply",
	InputStaleSequence:      "stale_seq",
	InputSequenceAhead:      "seq_ahead_of_window",
	InputSeenTickFuture:     "seen_tick_future",
	InputSeenTickExpired:    "seen_tick_expired",
	InputTickBudget:         "tick_input_budget",
	InputActionPending:      "action_pending",
	InputActionCooldown:     "action_cooldown",
	InputBoltLimit:          "bolt_limit",
	InputNavigationRate:     "nav_rate",
}

// String returns a bounded label, independent of player, tick, or input values.
func (o InputOutcome) String() string {
	if o >= InputOutcomeCount {
		return "unknown"
	}
	return inputOutcomeNames[o]
}
