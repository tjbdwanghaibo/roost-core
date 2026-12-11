package fpsroute

import (
	"maps"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

type capRunKey struct {
	game, owner Peer
	id          string
}

type capSeat struct {
	busy, base bool
	version    uint64
	// Only on an fpsr2 owner: one confirmed Prepare per reserved seat. A
	// reservation identifies a roster, not the grant/version/epoch to publish.
	prepared *managed.Grant
}
type capRun struct {
	key                  capRunKey
	spec                 managed.Spec
	seats                map[uint64]*capSeat
	closed, charged      bool
	waiters, outstanding int
	callbacks            int
}

// Only immutable correlation data survives a timeout. No body, waiter channel,
// context or caller stack is referenced by the credit record.
type dataCredit struct {
	id            uint64
	peer          Peer
	op            method
	until         int64
	run           *capRun
	seat          *capSeat
	base, waiting bool
}

type capacityLedger struct {
	estimate                CapacityEstimate
	writerPending           func(capRunKey) bool // 独立短锁，不可反向取得 Node.mu
	records                 map[capRunKey]*capRun
	credits                 map[uint64]*dataCredit
	control                 map[uint64]*controlCredit
	controlEdges            map[Peer]controlUsage
	normalWait, controlDebt int
	extra                   map[Peer]int
	rooms, seats, debt      int
	late, invalidACK        uint64
}

func newCapacityLedger(e CapacityEstimate) *capacityLedger {
	return &capacityLedger{estimate: e, records: make(map[capRunKey]*capRun), credits: make(map[uint64]*dataCredit), extra: make(map[Peer]int), control: make(map[uint64]*controlCredit), controlEdges: make(map[Peer]controlUsage)}
}

func nowMillis() int64 { return time.Now().UnixMilli() }

func sameCapacitySpec(a, b managed.Spec) bool {
	return a.ID == b.ID && a.Instance == b.Instance && a.Profile == b.Profile && a.CreateBeforeUnixMilli == b.CreateBeforeUnixMilli && a.UntilUnixMilli == b.UntilUnixMilli && maps.Equal(a.Seats, b.Seats)
}

// 终态且无未知旧工作才实际还房。丢 ACK 的房可隔离至代次被外部栅栏化；
// 不能因为本地超时或绝对租期到期就把旧信用借给另一局。
func (c *capacityLedger) reap(r *capRun, now int64) {
	if r.spec.UntilUnixMilli <= now {
		r.closed = true
	}
	if !r.closed || r.waiters != 0 || r.outstanding != 0 || r.callbacks != 0 {
		return
	}
	if r.charged && c.writerPending != nil && c.writerPending(r.key) {
		return
	}
	if r.charged {
		c.rooms--
		c.seats -= len(r.spec.Seats)
		r.charged = false
		r.seats = nil
	}
	if r.spec.UntilUnixMilli <= now {
		delete(c.records, r.key)
	}
}

func (c *capacityLedger) collect(now int64) {
	for _, r := range c.records {
		c.reap(r, now)
	}
}

func (n *Node) capScope(game, owner Peer) bool {
	return game.Role == Game && owner.Role == FPS && n.known[game] && n.known[owner] && (n.cfg.Local == owner || n.cfg.Local.Role == Gate)
}

func (n *Node) capSpec(game, owner Peer, s managed.Spec) error {
	if n.capacity == nil {
		return ErrCapacity
	}
	if !n.capScope(game, owner) || s.Instance != owner.Process.Incarnation || s.Profile != n.cfg.Catalog.Profile() {
		return ErrDenied
	}
	if !textOK(s.ID) || len(s.Seats) == 0 || len(s.Seats) > maxCapSeats || s.CreateBeforeUnixMilli <= 0 || s.UntilUnixMilli < s.CreateBeforeUnixMilli {
		return managed.ErrInvalid
	}
	var seen [maxCapSeats + 1]bool
	for player, seat := range s.Seats {
		if player <= 0 || seat == 0 || seat > maxCapSeats || seen[seat] {
			return managed.ErrInvalid
		}
		seen[seat] = true
	}
	return nil
}

func (n *Node) capReserve(game, owner Peer, s managed.Spec) error {
	if err := n.capSpec(game, owner, s); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.running {
		return ErrClosed
	}
	c := n.capacity
	now := nowMillis()
	c.collect(now)
	k := capRunKey{game, owner, s.ID}
	if r := c.records[k]; r != nil {
		if !sameCapacitySpec(s, r.spec) {
			return managed.ErrInvalid
		}
		if r.closed {
			return managed.ErrEnded
		}
		return nil
	}
	if now >= s.CreateBeforeUnixMilli {
		return managed.ErrExpired
	}
	p := n.cfg.Capacity
	if len(s.Seats) > p.SeatsPerRoom || len(c.records) >= c.estimate.RecordLimit || c.rooms >= p.Rooms || c.seats+len(s.Seats) > c.estimate.LiveSlots {
		return ErrCapacity
	}
	s.Seats = maps.Clone(s.Seats)
	c.records[k] = &capRun{key: k, spec: s, seats: make(map[uint64]*capSeat), charged: true}
	c.rooms++
	c.seats += len(s.Seats)
	return nil
}

func (n *Node) capRelease(game, owner Peer, s managed.Spec) error {
	if err := n.capSpec(game, owner, s); err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.running {
		return ErrClosed
	}
	c := n.capacity
	now := nowMillis()
	c.collect(now)
	k := capRunKey{game, owner, s.ID}
	r := c.records[k]
	if r == nil {
		// This immutable spec can never be admitted on this frozen node. There is nothing to undo
		// and no possible late hold to fence (a different spec is not this intent).
		if len(s.Seats) > n.cfg.Capacity.SeatsPerRoom {
			return nil
		}
		if s.CreateBeforeUnixMilli <= now {
			return nil
		} // same late request can no longer open
		// The original Reserve might still arrive. A successful unknown release
		// needs a fence too; fail closed rather than evict an unexpired tombstone.
		if len(s.Seats) > n.cfg.Capacity.SeatsPerRoom {
			return nil
		} // cannot be admitted by this frozen profile
		if len(c.records) >= c.estimate.RecordLimit {
			return ErrCapacity
		}
		s.Seats = maps.Clone(s.Seats)
		c.records[k] = &capRun{key: k, spec: s, closed: true}
		return nil
	}
	if !sameCapacitySpec(s, r.spec) {
		return managed.ErrInvalid
	}
	r.closed = true
	c.reap(r, now)
	return nil
}

func (n *Node) capHas(game, owner Peer, s managed.Spec) bool {
	if n.capacity == nil || !n.capScope(game, owner) {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.capacity.records[capRunKey{game, owner, s.ID}]
	return n.running && r != nil && !r.closed && nowMillis() < r.spec.UntilUnixMilli && sameCapacitySpec(r.spec, s)
}

func (n *Node) capAllows(game, owner Peer, g managed.Grant) bool {
	if n.capacity == nil {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.capGrantLocked(game, owner, g) != nil
}

// 跨越从准入检查到 Gate 实际入队的临界窗口：回调返回之后再查 writer，
// 否则冷释放可能在“检查已过、writer 尚为空”的间隙重新发放该份额。
func (n *Node) capEnterData(game, owner Peer, g managed.Grant) (leave func(), ok bool) {
	if n.capacity == nil {
		return func() {}, true
	}
	n.mu.Lock()
	r := n.capGrantLocked(game, owner, g)
	if r == nil {
		n.mu.Unlock()
		return nil, false
	}
	r.callbacks++
	n.mu.Unlock()
	return func() { n.mu.Lock(); defer n.mu.Unlock(); r.callbacks--; n.capacity.reap(r, nowMillis()) }, true
}

func (n *Node) capGrantLocked(game, owner Peer, g managed.Grant) *capRun {
	if !n.running || !n.capScope(game, owner) || g.Binding.Game != game.Process || n.cfg.Local.Role == Gate && g.Binding.Gate != n.cfg.Local.Process || n.check(g, owner.Process) != nil || g.GrantID == g.AdmissionID {
		return nil
	}
	r := n.capacity.records[capRunKey{game, owner, g.Ref.ID}]
	if r == nil || r.closed || g.UntilUnixMilli <= nowMillis() || g.UntilUnixMilli > r.spec.UntilUnixMilli || r.spec.Seats[g.Binding.PlayerID] != g.Seat {
		return nil
	}
	return r
}

// Remember the confirmed lifecycle watermark, plus the exact active grant only
// on an fpsr2 owner. A delayed/idempotent Revoke must not clear its successor.
func (n *Node) capacityWatermark(g managed.Grant, owner Peer, version uint64) {
	if n.capacity == nil {
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	r := n.capGrantLocked(Peer{Game, g.Binding.Game}, owner, g)
	if r == nil {
		return
	}
	seat := r.seats[g.Seat]
	if seat == nil {
		seat = &capSeat{}
		r.seats[g.Seat] = seat
	}
	seat.version = max(seat.version, version)
	if !n.cfg.LegacyPushACK && n.cfg.Local == owner {
		if version == g.Version {
			seat.prepared = &g
		} else if seat.prepared != nil && *seat.prepared == g {
			seat.prepared = nil
		}
	}
}

// Check a genuine older grant before pool occupancy. A delayed old action must not be
// reported as room capacity exhaustion merely because its successor is sending this tick.
func (n *Node) supersededLocked(dst Peer, m method, meta any) error {
	var g managed.Grant
	owner := dst
	switch v := meta.(type) {
	case frameRequest:
		g = v.Grant
		owner = n.cfg.Local
	case managed.Grant:
		g = v
	default:
		return nil
	}
	r := n.capacity.records[capRunKey{Peer{Game, g.Binding.Game}, owner, g.Ref.ID}]
	if r != nil {
		if s := r.seats[g.Seat]; s != nil && g.Version < s.version {
			if m == push {
				return gateway.ErrBindingStale
			}
			return managed.ErrGrant
		}
	}
	return nil
}

// 所有席位在同一个 owner 上只有一份 base 信用，而不是每 Gate 各一份。
// 同一席同时最多一个 caller；旧工作占 base 时，新尝试只能用该边有限的
// overlap。这样一个慢席/一局不能借用另一席/另一局的 base。调用者持有 n.mu。
func (n *Node) takeCredit(dst Peer, p packet, meta any) (*dataCredit, error) {
	var g managed.Grant
	var owner Peer
	switch v := meta.(type) {
	case frameRequest:
		if p.op != push || dst != (Peer{Gate, v.Grant.Binding.Gate}) {
			return nil, ErrDenied
		}
		g, owner = v.Grant, n.cfg.Local
	case managed.Grant:
		if p.op != input && p.op != ready {
			return nil, ErrDenied
		}
		g, owner = v, dst
	default:
		return nil, ErrDenied
	}
	r := n.capGrantLocked(Peer{Game, g.Binding.Game}, owner, g)
	if r == nil {
		return nil, ErrCapacity
	}
	c := n.capacity
	s := r.seats[g.Seat]
	if s == nil {
		s = &capSeat{}
		r.seats[g.Seat] = s
	}
	if s.busy || s.base && c.extra[dst] >= n.cfg.Capacity.Overlap || len(c.credits) >= c.estimate.NodeCredits {
		return nil, ErrCapacity
	}
	x := &dataCredit{id: p.id, peer: dst, op: p.op, until: p.until, run: r, seat: s, base: !s.base, waiting: true}
	if x.base {
		s.base = true
	} else {
		c.extra[dst]++
	}
	c.credits[p.id] = x
	s.busy = true
	r.waiters++
	r.outstanding++
	return x, nil
}

// Only an exact terminal ACK (or proof Publish was never attempted) settles an
// ID. Unsubscription/Close/timeout alone do not drain an external connection.
func (c *capacityLedger) settle(x *dataCredit) {
	delete(c.credits, x.id)
	if x.base {
		x.seat.base = false
	} else {
		c.extra[x.peer]--
	}
	if !x.waiting {
		c.debt--
	}
	x.run.outstanding--
	c.reap(x.run, nowMillis())
}

func (c *capacityLedger) finish(x *dataCredit, attempted bool) {
	x.waiting = false
	x.seat.busy = false
	x.run.waiters--
	if c.credits[x.id] != nil {
		c.debt++
		if !attempted {
			c.settle(x)
			return
		}
	}
	c.reap(x.run, nowMillis())
}

func (c *capacityLedger) dataACK(l permission, p packet) bool {
	x := c.credits[p.id]
	if l.ch != "acki" || x == nil || p.op != x.op || p.until != x.until || l.src != x.peer || int(p.code) >= len(codes) || len(p.meta) != 0 || len(p.body) != 0 {
		c.invalidACK++
		return false
	}
	if !x.waiting {
		c.late++
	}
	c.settle(x)
	return true
}
