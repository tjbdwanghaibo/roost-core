package dungeon

import (
	"fmt"
	"slices"
)

// RemoveBodies permanently removes a group of bodies, their constraints and their contact subscriptions
// between two steps. Surviving dynamics and the tick clock continue in the same world.
// The whole list is checked first (unknown or repeated IDs return ErrInvalid and change nothing).
// It takes the instance execution lock: calling it from a Tick hook deadlocks.
// If the native world still fails after that check, the instance stops like a failed tick (ErrStopped).
func (m *Manager) RemoveBodies(ref Ref, ids []uint64) error {
	d, err := m.lookup(ref)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.retired {
		return ErrStale
	}
	if d.failed != nil {
		return d.failed
	}
	if len(ids) > len(d.bodyIDs) {
		return ErrInvalid
	}
	remove := make(map[uint64]bool, len(ids))
	for _, id := range ids {
		if _, ok := d.motions[id]; !ok || remove[id] {
			return fmt.Errorf("%w: remove body %d", ErrInvalid, id)
		}
		remove[id] = true
	}
	native, ok := d.world.(interface{ RemoveBodies([]uint64) error })
	if !ok {
		return fmt.Errorf("%w: world cannot remove bodies", ErrInvalid)
	}
	if err := native.RemoveBodies(ids); err != nil {
		// The world may be partly changed and no longer matches bodyIDs/pairs: fail-stop, keep the last frame.
		d.failed = fmt.Errorf("%w after tick %d (remove): %w", ErrStopped, d.last.Tick, err)
		d.closeWorld()
		return d.failed
	}
	d.bodyIDs = slices.DeleteFunc(d.bodyIDs, func(id uint64) bool { return remove[id] })
	d.pairs = slices.DeleteFunc(d.pairs, func(p Pair) bool { return remove[p.A] || remove[p.B] })
	for id := range remove {
		delete(d.motions, id)
		delete(d.last.Poses, id)
	}
	for p := range d.last.Contacts {
		if remove[p.A] || remove[p.B] {
			delete(d.last.Contacts, p)
		}
	}
	return nil
}
