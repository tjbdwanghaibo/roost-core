// Package battlereport pages the public facts produced by a battle. It never
// runs combat, authorizes a spectator, mutates a game entity, or grants rewards.
package battlereport

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"sort"
)

type Unit struct {
	ID                              int
	HP, MaxHP, Mana, Shield, Poison int64
	Pos                             int
}

// Updates are absolute post-action values of the units touched by the action.
// Step is the producer's logical step, not wall time. Slice order breaks ties.
type Event struct {
	Step          int
	Kind          string
	Actor, Target int
	Updates       []Unit
}
type Report struct {
	ID      string
	Initial []Unit
	Events  []Event
	Result  string
}

var ErrReport = errors.New("invalid public battle report")
var ErrCursor = errors.New("invalid battle report cursor or limit")

const maxEvents = 65536
const maxUnits = 256
const MaxPage = 128

func valid(u Unit) bool {
	return u.HP >= 0 && u.MaxHP >= 0 && (u.MaxHP == 0 || u.HP <= u.MaxHP) && u.Mana >= 0 && u.Shield >= 0 && u.Poison >= 0
}
func (r Report) Validate() error {
	if len(r.ID) == 0 || len(r.ID) > 256 || len(r.Result) == 0 || len(r.Result) > 256 || len(r.Initial) == 0 || len(r.Initial) > maxUnits || len(r.Events) > maxEvents {
		return ErrReport
	}
	ids := make(map[int]bool, len(r.Initial))
	for _, u := range r.Initial {
		if ids[u.ID] || !valid(u) {
			return ErrReport
		}
		ids[u.ID] = true
	}
	prev := 0
	for _, e := range r.Events {
		if e.Step < prev || len(e.Kind) == 0 || len(e.Kind) > 128 || len(e.Updates) > len(ids) {
			return ErrReport
		}
		prev = e.Step
		seen := make(map[int]bool, len(e.Updates))
		for _, u := range e.Updates {
			if !ids[u.ID] || seen[u.ID] || !valid(u) {
				return ErrReport
			}
			seen[u.ID] = true
		}
	}
	return nil
}

// Checkpoint is a complete visible board after BaseSeq events. A nonempty
// Result always refers to THIS cursor, never a later unreleased outcome.
type Checkpoint struct {
	ID, Revision  string
	BaseSeq, Step int
	Units         []Unit
	Result        string `json:",omitempty"`
}
type Page struct {
	ID, Revision string
	After        int
	Events       []Event
	StepEnd      bool
	Result       string `json:",omitempty"`
}
type Source struct {
	r      Report
	rev    string
	points []Checkpoint
}

// New freezes a copy (including all nested slices), indexes sparse checkpoints
// at whole-step boundaries, and binds cursors to this exact report revision.
func New(r Report) (*Source, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	r.Initial = slices.Clone(r.Initial)
	r.Events = slices.Clone(r.Events)
	for i := range r.Events {
		r.Events[i].Updates = slices.Clone(r.Events[i].Updates)
	}
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(r); err != nil {
		return nil, err
	}
	s := &Source{r: r, rev: hex.EncodeToString(h.Sum(nil))}
	b := slices.Clone(r.Initial)
	idx := map[int]int{}
	for i, u := range b {
		idx[u.ID] = i
	}
	add := func(seq, step int) {
		p := Checkpoint{ID: r.ID, Revision: s.rev, BaseSeq: seq, Step: step, Units: slices.Clone(b)}
		if seq == len(r.Events) {
			p.Result = r.Result
		}
		s.points = append(s.points, p)
	}
	add(0, 0)
	for i, e := range r.Events {
		for _, u := range e.Updates {
			b[idx[u.ID]] = u
		}
		end := i + 1
		if end == len(r.Events) || (end-s.points[len(s.points)-1].BaseSeq >= 32 && r.Events[end].Step != e.Step) {
			add(end, e.Step)
		}
	}
	return s, nil
}
func (s *Source) Len() int { return len(s.r.Events) }

// visible is a SERVER-chosen event ceiling for this authorized view. Releasing
// a prefix of a step does not release that step. A full replay uses Len().
func (s *Source) ceiling(visible int) (int, error) {
	if visible < 0 || visible > s.Len() {
		return 0, ErrCursor
	}
	if visible > 0 && visible < s.Len() && s.r.Events[visible-1].Step == s.r.Events[visible].Step {
		step := s.r.Events[visible].Step
		visible = sort.Search(visible, func(i int) bool { return s.r.Events[i].Step >= step })
	}
	return visible, nil
}
func (s *Source) Snapshot(target, visible int) (Checkpoint, error) {
	v, e := s.ceiling(visible)
	if e != nil || target < 0 || target > v {
		return Checkpoint{}, ErrCursor
	}
	i := sort.Search(len(s.points), func(i int) bool { return s.points[i].BaseSeq > target }) - 1
	p := s.points[i]
	p.Units = slices.Clone(p.Units)
	return p, nil
}
func (s *Source) Page(after, limit, visible int) (Page, error) {
	v, e := s.ceiling(visible)
	if e != nil || after < 0 || after > v || limit < 1 || limit > MaxPage {
		return Page{}, ErrCursor
	}
	end := min(v, after+limit)
	p := Page{ID: s.r.ID, Revision: s.rev, After: after, Events: make([]Event, end-after)}
	for j, ev := range s.r.Events[after:end] {
		ev.Updates = slices.Clone(ev.Updates)
		p.Events[j] = ev
	}
	p.StepEnd = end == 0 || end == s.Len() || s.r.Events[end-1].Step != s.r.Events[end].Step
	if end == s.Len() {
		p.Result = s.r.Result
	}
	return p, nil
}
