package delivery

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 一个授权域只留一个版本水位。仅独立完整值保留正文；Delta 盖过它后不能再拿旧值补帧。
// Targets 冻结发布时仍被保留的席位（含离线），并绑定账号。退组/退席会缩小此集合，
// 重入不反向扩张。Uplink 是相同任期中“仅当前 ready host 可读”的另一种域。
type fullStateDL1 struct {
	Message wire.DeliveryMessage `json:"m"`
	Owner   string               `json:"o"`
	Targets map[uint32]string    `json:"t,omitempty"`
	Uplink  bool                 `json:"u,omitempty"`

	// Sparse retry suppression between authenticated discoveries, NOT proof of
	// delivery or an ACK. It is deliberately absent from durable room state.
	repairs map[uint32]uint8
}

func stateIDDL1(uplink bool, m wire.DeliveryMeta) string {
	// NUL is not legal in any protocol string. The fixed-size digest also bounds
	// JSON key cost for escape-heavy stream/group/object names.
	d := sha256.Sum256([]byte(fmt.Sprintf("%t/%d/%d/%d\x00%s\x00%s\x00%s", uplink, m.From, m.Target, m.Msg, m.Stream, m.Group, m.Key)))
	return base64.RawURLEncoding.EncodeToString(d[:])
}

func (s *fullStateDL1) weight() int {
	if s == nil {
		return 0
	}
	n := 112 + msgWeight(s.Message) + 6*len(s.Owner)
	for _, account := range s.Targets {
		n += 24 + 6*len(account)
	}
	return n
}

func (l *Ledger) stateWeightDL1() int {
	n := 0
	for _, s := range l.States {
		n += s.weight()
	}
	return n
}

func (l *Ledger) stateAppliedDL1(slot uint32, x wire.DeliveryMeta) bool {
	if x.After == 0 {
		return true
	}
	p := l.readLane(slot, x.Stream)
	return p != nil && (p.Group == "" || l.Groups[p.Group][slot]) && p.Reset < x.After && x.After <= p.High-uint64(len(p.IDs))
}

func (s *fullStateDL1) readable(l *Ledger, a Actor, seats map[uint32]Seat) bool {
	if s == nil || a.Candidate || a.Epoch != s.Message.Meta.Epoch || a.Epoch < l.Term || !seats[a.Slot].Online {
		return false
	}
	x := s.Message.Meta
	return a.Slot != x.From && s.Owner != "" && seats[x.From].Account == s.Owner &&
		((s.Uplink && a.Host) || (!s.Uplink && !a.Host && s.Targets[a.Slot] != "" && s.Targets[a.Slot] == seats[a.Slot].Account && (x.Group == "" || l.Groups[x.Group][a.Slot])))
}

// Repair only the original publication domain. From is the authenticated
// requesting seat (or zero for a relay-detected break), not a return address
// chosen by the sender. Output.Slot, not Meta.Target, addresses the producer.
func (s *fullStateDL1) repair(requester uint32) Output {
	x := s.Message.Meta
	x.From, x.After, x.Base = requester, 0, 0
	return Output{s.Message.Meta.From, wire.DeliveryMessage{Kind: wire.DeliveryNeedFull, Meta: x}}
}

func (s *fullStateDL1) replay(a Actor, seats map[uint32]Seat) []Output {
	if s.Message.Kind == wire.DeliveryLatest {
		to := a.Slot
		if s.Uplink {
			to = 0 // remain a ready-authority route even on explicit/reconnect replay
		}
		return []Output{{to, s.Message}}
	}
	if seats[s.Message.Meta.From].Online {
		return []Output{s.repair(a.Slot)}
	}
	return nil
}

func (l *Ledger) needFullDL1(a Actor, seats map[uint32]Seat, x wire.DeliveryMeta) ([]Output, error) {
	if x.From != 0 { // never accept an asserted requester identity
		return nil, ErrInvalid
	}
	var hit *fullStateDL1
	for _, s := range l.States {
		if !s.readable(l, a, seats) {
			continue
		}
		y := s.Message.Meta
		// Some SDKs omit the original target/group. Accept this only for a
		// unique authorized domain; never guess among producers/subscriptions.
		if x.Msg != y.Msg || x.Key != y.Key || x.Stream != y.Stream || x.Generation != y.Generation || x.Version > y.Version ||
			(x.Group != "" && x.Group != y.Group) || (x.Target != 0 && x.Target != y.Target) {
			continue
		}
		if hit != nil {
			return nil, ErrInvalid
		}
		hit = s
	}
	if hit == nil {
		return nil, ErrUnauthorized
	}
	if !l.stateAppliedDL1(a.Slot, hit.Message.Meta) {
		return nil, nil // the corresponding gameplay ACK releases the current value
	}
	// A failed apply (or a locally rolled-back cursor) may immediately send
	// NeedFull again. One cached Full, then one producer refresh per discovery
	// and version: do not create an automatic request -> identical body loop.
	slot := a.Slot
	if hit.Uplink {
		slot = 0 // the sole ready host is a role, not an unbounded list of seats
	}
	makeMap(&hit.repairs)
	if hit.Message.Kind == wire.DeliveryLatest && hit.repairs[slot] == 0 {
		hit.repairs[slot] = 1
		return hit.replay(a, seats), nil
	}
	if hit.repairs[slot] < 2 && seats[hit.Message.Meta.From].Online {
		hit.repairs[slot] = 2
		return []Output{hit.repair(a.Slot)}, nil
	}
	return nil, nil
}

func (l *Ledger) handleStateDL1(a Actor, seats map[uint32]Seat, m wire.DeliveryMessage) ([]Output, error) {
	// Handle has authenticated the roster/term and checked the per-kind field
	// allowlist (including TTL, From, Base/Version and body/metadata limits).
	if a.Candidate {
		return nil, ErrUnauthorized
	}
	if m.Kind == wire.DeliveryNeedFull {
		return l.needFullDL1(a, seats, m.Meta)
	}
	m.Meta.From = a.Slot
	x := m.Meta
	var targets []uint32
	if a.Host {
		var err error
		targets, err = l.audience(a, seats, x)
		if err != nil {
			return nil, err
		}
	} else {
		if x.Target != 0 || x.Group != "" || x.After != 0 {
			// Upstream has no addressed member lane. Its only legal destination
			// is the ready authority, not a member or a member-stream cursor.
			return nil, ErrUnauthorized
		}
		targets = []uint32{0}
	}
	if msgWeight(m)*len(targets) > maxFanoutBytes {
		return nil, ErrCapacity
	}
	if m.Kind == wire.DeliveryTransient {
		m = owned(m)
		var out []Output
		for _, slot := range targets {
			if slot == 0 || seats[slot].Online && l.stateAppliedDL1(slot, x) {
				out = append(out, Output{slot, m})
			}
		}
		l.Term = a.Epoch
		return out, nil // never remembered or acknowledged as gameplay progress
	}

	key := stateIDDL1(!a.Host, x)
	old := l.States[key]
	weight, count := l.weight(), len(l.States)
	// Takeover always increments the host term. Old private data is not
	// re-stamped for a new writer; reclaim its store budget atomically.
	for _, s := range l.States {
		if s.Message.Meta.Epoch < a.Epoch {
			weight -= s.weight()
			count--
		}
	}
	if old != nil && old.Message.Meta.Epoch < a.Epoch {
		old = nil
	}
	if old != nil && (old.Owner != seats[a.Slot].Account || old.Message.Meta.Generation != x.Generation) {
		return nil, ErrUnauthorized
	}
	equalRepair := old != nil && old.Message.Kind == wire.DeliveryDelta && m.Kind == wire.DeliveryLatest && x.Version == old.Message.Meta.Version
	if old != nil {
		if x.Version < old.Message.Meta.Version || (x.Version == old.Message.Meta.Version && !equalRepair) || (equalRepair && x.After != 0 && x.After != old.Message.Meta.After) {
			return nil, ErrInvalid
		}
		if equalRepair { // repair cannot drop or change an accepted prerequisite
			x.After = old.Message.Meta.After
			m.Meta.After = x.After
		}
		weight -= old.weight()
	} else if count >= maxRoutes {
		return nil, ErrCapacity
	}

	next := &fullStateDL1{Message: m, Uplink: !a.Host, Owner: seats[a.Slot].Account}
	if m.Kind == wire.DeliveryDelta {
		next.Message.Body = nil
	}
	if a.Host {
		next.Targets = make(map[uint32]string, len(targets))
		for _, slot := range targets {
			account := seats[slot].Account
			if !equalRepair || old.Targets[slot] == account {
				next.Targets[slot] = account
			}
		}
	}
	if !next.Uplink && len(next.Targets) == 0 {
		// Keep the anti-rollback watermark, but nobody can ever lawfully
		// replay this publication. Do not pin the private body.
		next.Message.Body = nil
	}
	if weight+next.weight() > imageBudget {
		return nil, ErrCapacity
	}
	if next.Uplink {
		// 上行状态占路由表和镜像：成员只能占自己的份额，占满不影响别的成员和房主的发布。
		mine, all := l.memberUse(next.Owner, a.Epoch)
		if old != nil {
			w := old.weight()
			mine.routes, all.routes, mine.bytes, all.bytes = mine.routes-1, all.routes-1, mine.bytes-w, all.bytes-w
		} else if mine.routes >= a.share(memberRoutes) || all.routes >= memberRoutes {
			return nil, ErrCapacity
		}
		if w := next.weight(); mine.bytes+w > a.share(memberBudget) || all.bytes+w > memberBudget {
			return nil, ErrCapacity
		}
	}
	if next.Uplink || len(next.Targets) != 0 {
		m = owned(m) // one copy for all immutable outputs and the retained Full
		if m.Kind == wire.DeliveryLatest {
			next.Message = m
		}
	}
	for id, s := range l.States {
		if s.Message.Meta.Epoch < a.Epoch {
			delete(l.States, id)
		}
	}
	makeMap(&l.States)
	l.States[key] = next
	l.Term = a.Epoch

	// A missing link cannot be manufactured from opaque deltas. Deliver
	// usable live links only; the SDK additionally checks the applied baseline.
	// Ask once per domain, not once per recipient of the same broken chain.
	var out []Output
	need := false
	for _, slot := range targets {
		if slot != 0 && (next.Targets[slot] == "" || !seats[slot].Online || !l.stateAppliedDL1(slot, x)) {
			continue
		}
		if m.Kind == wire.DeliveryDelta && (old == nil || old.Message.Meta.Version != x.Base || slot != 0 && old.Targets[slot] != next.Targets[slot]) {
			need = true
			continue
		}
		out = append(out, Output{slot, m})
	}
	if need {
		out = append(out, next.repair(0))
	}
	return out, nil
}

func (l *Ledger) reconnectStatesDL1(a Actor, seats map[uint32]Seat) []Output {
	for _, s := range l.States {
		if s.Uplink && a.Host {
			delete(s.repairs, 0)
		} else {
			delete(s.repairs, a.Slot)
		}
	}
	return l.visibleStatesDL1(a, seats, "", 0, 0)
}

// On a successful, advancing Applied only, release dependencies the seat has
// just crossed. Repeated ACKs cannot amplify unrelated replay.
func (l *Ledger) appliedStatesDL1(a Actor, seats map[uint32]Seat, stream string, before, after uint64) []Output {
	if after <= before {
		return nil
	}
	return l.visibleStatesDL1(a, seats, stream, before, after)
}

func (l *Ledger) visibleStatesDL1(a Actor, seats map[uint32]Seat, stream string, before, after uint64) []Output {
	var out []Output
	for _, k := range slices.Sorted(maps.Keys(l.States)) {
		s := l.States[k]
		// A consumer may have asked while its producer was offline. When the
		// producer itself reconnects, one request repairs all authorized readers;
		// no per-version history or persistent per-request queue is needed.
		if stream == "" && !a.Candidate && s.Message.Kind == wire.DeliveryDelta && s.Message.Meta.Epoch == a.Epoch && a.Epoch >= l.Term &&
			s.Message.Meta.From == a.Slot && s.Owner == seats[a.Slot].Account && a.Host != s.Uplink && (s.Uplink || len(s.Targets) != 0) {
			out = append(out, s.repair(0))
			continue
		}
		if !s.readable(l, a, seats) {
			continue
		}
		x := s.Message.Meta
		if stream != "" && (x.Stream != stream || x.After <= before || x.After > after) {
			continue
		}
		if l.stateAppliedDL1(a.Slot, x) {
			out = append(out, s.replay(a, seats)...)
		}
	}
	return out
}

func (l *Ledger) revokeStateGroupDL1(group string, removed []uint32) {
	for _, s := range l.States {
		if !s.Uplink && s.Message.Meta.Group == group {
			for _, slot := range removed {
				delete(s.Targets, slot)
				delete(s.repairs, slot)
			}
			if len(s.Targets) == 0 {
				s.Message.Body = nil
			}
		}
	}
}

func (l *Ledger) revokeStatesDL1(slot uint32) {
	for key, s := range l.States {
		if s.Message.Meta.From == slot {
			delete(l.States, key)
		} else if !s.Uplink {
			delete(s.Targets, slot)
			delete(s.repairs, slot)
			if len(s.Targets) == 0 {
				s.Message.Body = nil
			}
		}
	}
}
