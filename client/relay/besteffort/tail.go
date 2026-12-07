// Package besteffort helps a client-hosted game reuse already received results
// on host migration. It defines no wire format and sends no messages.
package besteffort

import (
	"bytes"
	"cmp"
	"errors"
	"slices"
	"sync"
)

// Scope identifies one producer's result stream. Timeline is assigned by the
// game: never reuse it for another room instance, round reset, or divergent
// history. Epoch is the producing host's term, not the candidate's new term.
// Record both, plus the last included revision, inside the game checkpoint.
type Scope struct {
	Timeline string
	Epoch    uint64
}

// Result is an opaque, individually applicable result selected by the game.
// Revisions start at 1 and are contiguous within this stream; do not use
// transport sequence numbers or count every pose update as a result.
type Result struct {
	Revision uint64
	Body     []byte
}

// Tail is a bounded in-memory cache on a potential successor, not a journal.
// Feed it only results this client is authorized to receive from the current
// host. Create a new Tail on a change of scope. Methods are concurrency-safe.
type Tail struct {
	mu                 sync.Mutex
	scope              Scope
	maxCount, maxBytes int
	bytes              int
	items              []Result // ascending revision, unique
}

// NewTail sets independent caps on retained entries and total body bytes.
func NewTail(scope Scope, maxCount, maxBytes int) (*Tail, error) {
	if scope.Timeline == "" || maxCount <= 0 || maxBytes <= 0 {
		return nil, errors.New("besteffort: timeline and positive cache limits required")
	}
	return &Tail{scope: scope, maxCount: maxCount, maxBytes: maxBytes}, nil
}

func compare(r Result, revision uint64) int { return cmp.Compare(r.Revision, revision) }

// Observe copies a result if it fits. Duplicates and foreign scopes are
// ignored. Under pressure the newest revisions win; an older result cannot
// evict newer ones just to be discarded itself. False is not a delivery NACK.
func (t *Tail) Observe(scope Scope, revision uint64, body []byte) bool {
	if t == nil || scope != t.scope || revision == 0 || len(body) > t.maxBytes {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	i, found := slices.BinarySearchFunc(t.items, revision, compare)
	if found {
		return false
	}
	// Check admission before mutating: a late insert may not fit even if
	// all older entries are evicted. Avoid overflow in the byte limit check.
	drop, kept := 0, t.bytes
	for len(t.items)-drop >= t.maxCount || kept > t.maxBytes-len(body) {
		if drop == i {
			return false
		}
		kept -= len(t.items[drop].Body)
		drop++
	}
	t.items = slices.Delete(t.items, 0, drop)
	t.items = slices.Insert(t.items, i-drop, Result{revision, bytes.Clone(body)})
	t.bytes = kept + len(body)
	return true
}

// After returns independent copies of the longest *locally available*
// consecutive prefix after a checkpoint. A missing entry or foreign scope
// ends replay; do not wait for unknown results or reinterpret a gap as an
// applied event. The caller advances its game cursor only on successful apply.
// An empty slice does not prove the old host had no newer results.
func (t *Tail) After(scope Scope, checkpointRevision uint64) []Result {
	if t == nil || scope != t.scope || checkpointRevision == ^uint64(0) {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	next := checkpointRevision + 1
	i, found := slices.BinarySearchFunc(t.items, next, compare)
	if !found {
		return nil
	}
	var out []Result
	for _, r := range t.items[i:] {
		if r.Revision != next {
			break
		}
		out = append(out, Result{r.Revision, bytes.Clone(r.Body)})
		next++
	}
	return out
}
