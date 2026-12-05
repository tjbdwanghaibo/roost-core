package delivery

import (
	"context"
	"math"
	"strings"
	"sync"
)

// NewMemoryStore returns an explicitly volatile contract/reference store. It
// has no disk, replication or process-restart recovery, and must never be
// wired as the production backend of recoverable rooms. Keys including all
// tombstones count toward 4096 slots; keys + encoded values share 64 MiB.
func NewMemoryStore() Store { return newMemoryStore(4096, 64<<20) }

func newMemoryStore(maxKeys, maxBytes int) Store {
	return roomStore{&memoryStoreCAS{rows: make(map[string]memoryStoreRow), maxKeys: maxKeys, maxBytes: maxBytes}}
}

type memoryStoreRow struct {
	seq   uint64
	value []byte // immutable after swap
}

type memoryStoreCAS struct {
	mu                      sync.Mutex
	rows                    map[string]memoryStoreRow
	maxKeys, maxBytes, used int
}

func (m *memoryStoreCAS) load(ctx context.Context, key string) ([]byte, uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	r := m.rows[key]
	return r.value, r.seq, nil
}

func (m *memoryStoreCAS) swap(ctx context.Context, key string, seq uint64, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	old := m.rows[key]
	if seq != old.seq {
		return ErrStoreConflict
	}
	delta := len(value) - len(old.value)
	if seq == 0 {
		if len(m.rows) >= m.maxKeys {
			return ErrStoreCapacity
		}
		delta += len(key)
	}
	if seq == math.MaxUint64 || delta > m.maxBytes-m.used {
		return ErrStoreCapacity
	}
	// A short substring supplied by a caller must not pin a huge allocation.
	m.rows[strings.Clone(key)] = memoryStoreRow{seq: seq + 1, value: value}
	m.used += delta
	return nil
}
