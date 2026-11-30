package fieldbattle

import (
	"cmp"
	"fmt"
	"slices"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// Input is the complete versioned replay tape. The owner declares local lines,
// not an AOI search or an untrusted client's list. ReceivedAt and Cutoff are
// authoritative logical times: arrivals at the cutoff make the current round.
// Rounds are consecutive (1-based). Unavailable is a one-round withdrawal.
// Units not yet arrived/dead/withdrawn cannot act or be chosen. A Command
// chooses the least committed HP among its eligible lines, tie by target ID,
// then line. Source/slot and all candidate lines are checked against Fronts.
// The owner must supply rounds through every scheduled release or cancellation.
// Workers never consult this input after the plan is sealed.
type Input struct {
	Version, Rule string
	Units         []Seed
	Fronts        []Front
	Rounds        []RoundInput
}
type Seed struct {
	Unit       w.Unit
	ReceivedAt int64
	Charges    uint16
}
type Front struct {
	Line           uint64
	Source, Target w.UnitID
	Slot           uint16
	Phase          w.Phase
}
type Command struct {
	Source w.UnitID
	Slot   uint16
	Lines  []uint64
}
type RoundInput struct {
	Cutoff      int64
	Unavailable []w.UnitID
	Commands    []Command
}

// DefaultInput is data, not precomputed outcomes. Two troops can cooperate on
// different slots/fronts. Both the early support and the late rival have front
// entries from the start; only their receive times gate their participation.
func DefaultInput() Input {
	unit := func(id w.UnitID, zone w.ZoneID, side int32, hp, power int64, actions uint16) w.Unit {
		return w.Unit{ID: id, Zone: zone, Epoch: 1, Faction: side, HP: hp, Power: power, Actions: actions}
	}
	city := unit(100, 3, 2, 25, 0, 0)
	city.City = true
	const lock = DelayedLine | 7
	const alt = DelayedLine | 8
	return Input{Version: InputVersion, Rule: RuleID,
		Units: []Seed{
			{Unit: unit(11, 1, 1, 24, 20, 1)}, {Unit: unit(20, 2, 2, 16, 8, 1)},
			{Unit: unit(22, 2, 2, 24, 5, 1)}, {Unit: unit(31, 1, 1, 16, 6, 2), Charges: 1},
			{Unit: unit(42, 1, 1, 14, 3, 1), ReceivedAt: 9}, {Unit: unit(53, 2, 2, 5, 2, 1), ReceivedAt: 21}, {Unit: city},
		},
		Fronts: []Front{
			{1, 20, 11, 1, w.Intercept}, {2, 11, 100, 1, w.Siege}, {3, 42, 22, 1, w.Clash},
			{4, 31, 20, 1, w.Clash}, {5, 31, 22, 1, w.Clash}, {6, 31, 53, 1, w.Clash},
			{lock, 31, 20, 2, w.Intercept}, {alt, 31, 22, 2, w.Intercept}, {9, 53, 42, 1, w.Clash},
		},
		Rounds: []RoundInput{
			{Cutoff: 10, Commands: []Command{{20, 1, []uint64{1}}, {11, 1, []uint64{2}}, {42, 1, []uint64{3}}}},
			{Cutoff: 20, Commands: []Command{{11, 1, []uint64{2}}, {31, 2, []uint64{alt, lock}}, {31, 1, []uint64{5, 4, 6}}, {53, 1, []uint64{9}}}},
			{Cutoff: 30, Commands: []Command{{11, 1, []uint64{2}}, {31, 1, []uint64{4, 5, 6}}, {53, 1, []uint64{9}}}},
		},
	}
}

func cloneRound(r RoundInput) RoundInput {
	r.Unavailable = slices.Clone(r.Unavailable)
	r.Commands = slices.Clone(r.Commands)
	for i := range r.Commands {
		r.Commands[i].Lines = slices.Clone(r.Commands[i].Lines)
	}
	return r
}
func cloneInput(in Input) Input {
	in.Units = slices.Clone(in.Units)
	in.Fronts = slices.Clone(in.Fronts)
	in.Rounds = slices.Clone(in.Rounds)
	for i := range in.Rounds {
		in.Rounds[i] = cloneRound(in.Rounds[i])
	}
	return in
}

type catalog struct {
	seeds  map[w.UnitID]Seed
	fronts map[uint64]Front
	ids    []w.UnitID
}

func inspect(in Input) (catalog, error) {
	c := catalog{seeds: map[w.UnitID]Seed{}, fronts: map[uint64]Front{}}
	if in.Version != InputVersion || in.Rule != RuleID {
		return c, fmt.Errorf("fieldbattle: unsupported tape %q or rules %q", in.Version, in.Rule)
	}
	if len(in.Rounds) == 0 || len(in.Units) == 0 || len(in.Units) > w.MaxMembers {
		return c, fmt.Errorf("fieldbattle: invalid round/roster size")
	}
	for _, s := range in.Units {
		u := s.Unit
		if err := w.ValidateUnit(u); err != nil {
			return c, err
		}
		if _, ok := c.seeds[u.ID]; ok || u.Round != 0 || s.ReceivedAt < 0 {
			return c, fmt.Errorf("fieldbattle: duplicate/non-initial seed %d or negative arrival", u.ID)
		}
		c.seeds[u.ID] = s
		c.ids = append(c.ids, u.ID)
	}
	slices.Sort(c.ids)
	for _, f := range in.Fronts {
		s, ok := c.seeds[f.Source]
		t, ok2 := c.seeds[f.Target]
		_, dup := c.fronts[f.Line]
		if !ok || !ok2 || dup || f.Line == 0 || f.Slot == 0 || f.Slot > s.Unit.Actions || s.Unit.City || s.Unit.Faction == t.Unit.Faction || f.Phase < w.Intercept || f.Phase > w.Siege || (f.Phase == w.Siege) != t.Unit.City || (f.Line&DelayedLine != 0 && f.Phase != w.Intercept) {
			return c, fmt.Errorf("fieldbattle: invalid/duplicate front %d", f.Line)
		}
		c.fronts[f.Line] = f
	}
	for i, r := range in.Rounds {
		if r.Cutoff < 0 || (i > 0 && r.Cutoff <= in.Rounds[i-1].Cutoff) {
			return c, fmt.Errorf("fieldbattle: cutoff must advance in round %d", i+1)
		}
		withdrawn := map[w.UnitID]bool{}
		for _, id := range r.Unavailable {
			if _, ok := c.seeds[id]; !ok || withdrawn[id] {
				return c, fmt.Errorf("fieldbattle: invalid withdrawal %d", id)
			}
			withdrawn[id] = true
		}
		seen := map[slot]bool{}
		for _, cmd := range r.Commands {
			k := slot{cmd.Source, cmd.Slot}
			if seen[k] || len(cmd.Lines) == 0 {
				return c, fmt.Errorf("fieldbattle: duplicate/empty command in round %d for %+v", i+1, k)
			}
			seen[k] = true
			lines := map[uint64]bool{}
			first := c.fronts[cmd.Lines[0]]
			for _, line := range cmd.Lines {
				f, ok := c.fronts[line]
				if !ok || lines[line] || f.Source != k.source || f.Slot != k.slot || skill(line, f.Phase) != skill(first.Line, first.Phase) {
					return c, fmt.Errorf("fieldbattle: undeclared, duplicate, or mismatched candidate %d", line)
				}
				lines[line] = true
			}
		}
	}
	return c, nil
}

type slot struct {
	source w.UnitID
	slot   uint16
}

func orderCommand(a, b Command) int {
	return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(a.Slot, b.Slot))
}
