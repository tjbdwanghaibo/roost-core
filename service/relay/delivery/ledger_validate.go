package delivery

import (
	"crypto/sha256"
	"encoding/base64"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// The checksum protects the encoding, not the relationships inside it. Check
// the decoded candidate without changing it or the installed ledger. Never
// rebuild a missing verdict, cursor or debt by guessing what a seat received.
func (l *Ledger) validateRestoredDL1() error {
	if l == nil || len(l.Requests) > maxRequests || len(l.Events) > maxEvents ||
		l.Tail > uint64(len(l.Requests)) || len(l.Readers) > maxSeats || len(l.Groups) > maxGroups {
		return ErrStoreCorrupt
	}
	var base uint64
	if cp := l.Checkpoint; cp != nil {
		if cp.Kind != wire.DeliveryCheckpoint || cp.Meta.Stream != authorityStream ||
			cp.Meta.Cursor > l.Tail || cp.Meta.Epoch > l.Term || !validateMeta(*cp) {
			return ErrStoreCorrupt
		}
		base = cp.Meta.Cursor
	}
	if l.Tail-base > uint64(len(l.Events)) {
		return ErrStoreCorrupt
	}
	// requestKey includes the authenticated account, which is not stored in a
	// Ledger. Within the ledger a seat generation and request must still be
	// unique for every source that remains identifiable.
	sources := make(map[restoredSourceDL1]bool)
	digests := make(map[uint64]string, len(l.Events))
	decisions := 0
	var prevEpoch uint64
	// Tail is bounded by maxRequests above, not an untrusted loop bound.
	for seq := uint64(1); seq <= l.Tail; seq++ {
		e, exists := l.Events[seq]
		if !exists && seq <= base {
			continue // checkpointed, and all frozen obligations have ended
		}
		if e == nil || e.Debts < 0 || e.Debts >= maxSeats || (seq <= base && e.Debts == 0) {
			return ErrStoreCorrupt
		}
		m := e.Message
		x := m.Meta
		if m.Kind != wire.DeliveryEvent || x.From == 0 || x.Epoch > l.Term || x.Epoch < prevEpoch ||
			(l.Checkpoint != nil && ((seq <= base && x.Epoch > l.Checkpoint.Meta.Epoch) ||
				(seq > base && x.Epoch < l.Checkpoint.Meta.Epoch))) {
			return ErrStoreCorrupt
		}
		prevEpoch = x.Epoch
		id := x.Ref
		if id == "" {
			if x.Target == x.From {
				return ErrStoreCorrupt
			}
			id = x.Request
			m.Meta.From = 0 // relay stamped the publishing seat after digesting
		} else {
			decisions++
		}
		src := restoredSourceDL1{x.From, id}
		if sources[src] || !validateMeta(m) || e.Debts > maxFanoutBytes/msgWeight(m) {
			return ErrStoreCorrupt
		}
		sources[src] = true
		sum, err := digest(m)
		if err != nil {
			return ErrStoreCorrupt
		}
		digests[seq] = sum
	}
	if len(digests) != len(l.Events) { // keys zero or beyond Tail, including null entries
		return ErrStoreCorrupt
	}
	active := make(map[uint32]bool)
	if !l.validRestoredRequestsDL1(digests, sources, decisions, active) || !l.validRestoredDebtsDL1(active) {
		return ErrStoreCorrupt
	}
	for group, members := range l.Groups {
		if group == "" || !validText(group, maxName) || len(members) == 0 || len(members) > maxSeats {
			return ErrStoreCorrupt
		}
		for slot, member := range members {
			if slot == 0 || !member {
				return ErrStoreCorrupt
			}
			active[slot] = true
		}
	}
	// weight dereferences nested records: it may only run after structural
	// checks, including validation of the state cache.
	if !l.validRestoredStatesDL1(active) || len(active) > maxSeats || l.weight() > imageBudget {
		return ErrStoreCorrupt
	}
	return nil
}

// A Delta caches a version watermark, not a usable baseline body. Targets can
// shrink after revocation and need not contain all of today's group members.
// Older terms may remain cached; eligibility for replay is checked on read.
func (l *Ledger) validRestoredStatesDL1(active map[uint32]bool) bool {
	if len(l.States) > maxRoutes {
		return false
	}
	accounts := make(map[uint32]string)
	slots := make(map[string]uint32)
	bind := func(slot uint32, account string) bool {
		if slot == 0 || account == "" || !validText(account, 256) ||
			(accounts[slot] != "" && accounts[slot] != account) || (slots[account] != 0 && slots[account] != slot) {
			return false
		}
		accounts[slot], slots[account], active[slot] = account, slot, true
		return len(active) <= maxSeats
	}
	for key, s := range l.States {
		if s == nil || len(s.Targets) >= maxSeats {
			return false
		}
		m := s.Message
		x := m.Meta
		if (m.Kind != wire.DeliveryLatest && m.Kind != wire.DeliveryDelta) || (m.Kind == wire.DeliveryDelta && len(m.Body) != 0) ||
			x.Epoch > l.Term || !bind(x.From, s.Owner) || (x.Target != 0 && x.Target == x.From) ||
			(s.Uplink && (x.Target != 0 || x.Group != "" || x.After != 0 || len(s.Targets) != 0)) {
			return false
		}
		m.Meta.From = 0 // producer was authenticated and stamped by the relay
		if !validateMeta(m) || key != stateIDDL1(s.Uplink, x) || len(s.Targets) > maxFanoutBytes/msgWeight(m) {
			return false
		}
		for slot, account := range s.Targets {
			if slot == x.From || (x.Target != 0 && slot != x.Target) || (x.Group != "" && !l.Groups[x.Group][slot]) || !bind(slot, account) {
				return false
			}
		}
	}
	return true
}

// UnmarshalBinaryForRoom binds the structurally valid candidate to the roster
// and epoch from the same durable room image. A departure removes live access
// and pending intents, but historical events and their retry identities can
// legally outlive the account's seat. Do not install even an intermediate
// candidate on the receiver before *both* checks pass.
func (l *Ledger) UnmarshalBinaryForRoom(b []byte, seats map[string]uint32, nextSlot uint32, epoch uint64) error {
	var next Ledger
	if l == nil || next.UnmarshalBinary(b) != nil || next.Term > epoch || len(seats) == 0 || len(seats) > maxSeats || nextSlot < 2 {
		return ErrStoreCorrupt
	}
	accounts := make(map[uint32]string, len(seats))
	for account, slot := range seats {
		if account == "" || slot == 0 || slot >= nextSlot || accounts[slot] != "" {
			return ErrStoreCorrupt
		}
		accounts[slot] = account
	}
	for slot := range next.Readers {
		if accounts[slot] == "" {
			return ErrStoreCorrupt
		}
	}
	for _, members := range next.Groups {
		for slot := range members {
			if accounts[slot] == "" {
				return ErrStoreCorrupt
			}
		}
	}
	for key, r := range next.Requests {
		if p := r.Pending; p != nil {
			account := accounts[p.Meta.From]
			if account == "" || key != requestKey(account, p.Meta.Request) || r.Owner != ownerTag(account) {
				return ErrStoreCorrupt
			}
		}
	}
	for seq, e := range next.Events {
		x := e.Message.Meta
		if x.From >= nextSlot || x.Target >= nextSlot {
			return ErrStoreCorrupt
		}
		if account := accounts[x.From]; account != "" {
			id, cursor := x.Request, seq
			if x.Ref != "" {
				id, cursor = x.Ref, 0 // From identifies the intent, not the writer
			}
			r := next.Requests[requestKey(account, id)]
			if r == nil || r.Code != "committed" || r.Cursor != cursor {
				return ErrStoreCorrupt
			}
		}
	}
	for _, s := range next.States {
		x := s.Message.Meta
		if accounts[x.From] != s.Owner || x.Target >= nextSlot {
			return ErrStoreCorrupt
		}
		for slot, account := range s.Targets {
			if accounts[slot] != account {
				return ErrStoreCorrupt
			}
		}
	}
	*l = next
	return nil
}

type restoredSourceDL1 struct {
	slot uint32
	id   string
}

func validRestoredHashDL1(s string) bool {
	if len(s) != base64.RawURLEncoding.EncodedLen(sha256.Size) {
		return false
	}
	var sum [sha256.Size]byte
	n, err := base64.RawURLEncoding.Strict().Decode(sum[:], []byte(s))
	return err == nil && n == len(sum)
}

func (l *Ledger) validRestoredRequestsDL1(digests map[uint64]string, sources map[restoredSourceDL1]bool, decisions int, active map[uint32]bool) bool {
	writers := make(map[uint64]bool)
	orders := make(map[uint64]bool)
	settled := 0
	for key, r := range l.Requests {
		if r == nil || !validRestoredHashDL1(key) || !validRestoredHashDL1(r.Digest) {
			return false
		}
		// 事件自己的结果（带权威游标）属于房主，没有来源标记；意图的结果必须带。
		if (r.Cursor != 0) != (r.Owner == "") || (r.Owner != "" && len(r.Owner) != len(ownerTag(""))) {
			return false
		}
		if r.Pending != nil {
			m := *r.Pending
			if r.Code != "admitted" || r.Cursor != 0 || r.Order == 0 || orders[r.Order] ||
				r.Order > uint64(len(l.Requests))-l.Tail || m.Kind != wire.DeliveryIntent || m.Meta.From == 0 || m.Meta.Epoch > l.Term {
				return false
			}
			src := restoredSourceDL1{m.Meta.From, m.Meta.Request}
			active[src.slot] = true
			m.Meta.From = 0
			if sources[src] || !validateMeta(m) {
				return false
			}
			sum, err := digest(m)
			if err != nil || sum != r.Digest {
				return false
			}
			sources[src], orders[r.Order] = true, true
			if len(orders) > maxPending {
				return false
			}
			continue
		}
		if r.Order != 0 {
			return false
		}
		switch r.Code {
		case "rejected":
			if r.Cursor != 0 {
				return false
			}
		case "committed":
			if r.Cursor == 0 {
				settled++ // intent adjudicated, not a second writer/sequence
			} else {
				if r.Cursor > l.Tail || writers[r.Cursor] {
					return false
				}
				if sum, ok := digests[r.Cursor]; ok && sum != r.Digest {
					return false
				}
				writers[r.Cursor] = true
			}
		default:
			return false
		}
	}
	// Exactly one writer result per allocated sequence, even after pruning.
	// A pruned event no longer tells us whether it settled an intent.
	return uint64(len(writers)) == l.Tail && settled >= decisions && settled-decisions <= int(l.Tail)-len(digests)
}

func (l *Ledger) validRestoredDebtsDL1(active map[uint32]bool) bool {
	refs := make(map[uint64]int, len(l.Events))
	byStream := make(map[string]uint64)
	for _, e := range l.Events {
		byStream[e.Message.Meta.Stream]++
	}
	for slot, r := range l.Readers {
		if slot == 0 || r == nil || len(r.Streams) == 0 || len(r.Streams) > maxStreamsPerSeat || r.Bytes < 0 || r.Bytes > maxSeatDebtBytes {
			return false
		}
		active[slot] = true
		bytes := 0
		pruned := l.Tail - uint64(len(l.Events))
		for stream, p := range r.Streams {
			if stream == "" || stream == authorityStream || !validText(stream, maxName) || p == nil || !validText(p.Group, maxName) ||
				p.High == 0 || p.High > byStream[stream]+pruned || len(p.IDs) > maxOutstandingPerStream || uint64(len(p.IDs)) > p.High {
				return false
			}
			// Each unknown (pruned) event can account for at most one lane
			// cursor at this seat. Never assume which stream it belonged to.
			if n := byStream[stream]; p.High > n {
				pruned -= p.High - n
			}
			low := p.High - uint64(len(p.IDs))
			if p.Reset > low || low > p.Offered || p.Offered > p.High ||
				(p.Catching && (p.Reset == p.High || p.Offered == 0)) ||
				(p.Group != "" && !l.Groups[p.Group][slot] && p.Reset != p.High) {
				return false
			}
			var prev uint64
			for i, seq := range p.IDs {
				e := l.Events[seq]
				if seq <= prev || seq <= low+uint64(i) || e == nil {
					return false
				}
				x := e.Message.Meta
				if x.Stream != stream || x.Group != p.Group || (x.Target != 0 && x.Target != slot) || (x.Ref == "" && x.From == slot) {
					return false
				}
				prev = seq
				refs[seq]++
				bytes += msgWeight(e.Message)
				if bytes > r.Bytes {
					return false
				}
			}
		}
		if bytes != r.Bytes {
			return false
		}
	}
	for seq, e := range l.Events {
		if refs[seq] != e.Debts {
			return false
		}
	}
	return true
}
