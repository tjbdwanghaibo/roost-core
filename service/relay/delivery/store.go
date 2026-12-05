package delivery

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"time"
)

// Record is one complete, caller-owned room snapshot. Revision starts at zero,
// advances once per successful Save, and is preserved (with Data) on takeover.
// It is a room revision, not the bucket's sequence number.
type Record struct {
	Generation, Revision uint64
	Data                 []byte
}

// Store is the injectable authority for a room incarnation, not a room number
// that may be reused. The caller supplies a trusted, control-plane-issued
// generation and unique writer identity. A client may not choose either.
// A durable implementation must replicate the complete snapshot, fence and
// permanent end marker together and return success only after its commit ack.
// Supplying NewMemoryStore does NOT confer these durability guarantees.
type Store interface {
	// Acquire: only create=true at generation 1 can initialize an absent key.
	// Opening the current generation/owner is idempotent. A higher generation
	// atomically takes over an existing live record; nothing can revive an end.
	Acquire(ctx context.Context, key string, generation uint64, owner string, create bool) (Record, error)
	// Save checks generation, owner and revision in the same atomic update as
	// replacing the entire image. After ErrStoreOutcomeUnknown stop publishing
	// and reopen with create=false. Confirm the intended next revision AND
	// its contents before acknowledging. If still at the base, an earlier write
	// could still be in flight: only retry the identical CAS, or stop. Never
	// compensate by saving the previous image or by rebasing a speculative one.
	Save(ctx context.Context, key string, generation, revision uint64, owner string, data []byte) (uint64, error)
	// End is the same fenced CAS, replacing data with a permanent tombstone.
	End(ctx context.Context, key string, generation, revision uint64, owner string) error
}

var (
	ErrStoreInvalid        = errors.New("delivery store: invalid argument")
	ErrStoreNotFound       = errors.New("delivery store: room incarnation not found")
	ErrStoreFenced         = errors.New("delivery store: generation or writer fenced")
	ErrStoreConflict       = errors.New("delivery store: revision conflict")
	ErrStoreEnded          = errors.New("delivery store: room incarnation permanently ended")
	ErrStoreCapacity       = errors.New("delivery store: capacity exceeded")
	ErrStoreOutcomeUnknown = errors.New("delivery store: write outcome unknown; reconfirm or stop")
	ErrStoreCorrupt        = errors.New("delivery store: invalid stored image; refusing to write")
)

const (
	// One stored value: magic, generation, logical revision, owner length,
	// owner, raw payload. Owner length zero exclusively identifies a tombstone.
	imageMagic         = "DLS1"
	imageHeader        = len(imageMagic) + 8 + 8 + 2
	maxStoreIDBytes    = 256
	maxStoreValueBytes = 768 << 10
	// MaxStoreDataBytes leaves room for even the longest subsequent owner.
	MaxStoreDataBytes = maxStoreValueBytes - imageHeader - maxStoreIDBytes
)

type storeImage struct {
	Record
	owner string
}

func (i storeImage) encode() []byte {
	v := make([]byte, imageHeader+len(i.owner)+len(i.Data))
	copy(v, imageMagic)
	binary.BigEndian.PutUint64(v[4:12], i.Generation)
	binary.BigEndian.PutUint64(v[12:20], i.Revision)
	binary.BigEndian.PutUint16(v[20:22], uint16(len(i.owner)))
	copy(v[imageHeader:], i.owner)
	copy(v[imageHeader+len(i.owner):], i.Data)
	return v
}

func decodeStoreImage(v []byte) (storeImage, error) {
	if len(v) < imageHeader || len(v) > maxStoreValueBytes || string(v[:4]) != imageMagic {
		return storeImage{}, ErrStoreCorrupt
	}
	i := storeImage{Record: Record{Generation: binary.BigEndian.Uint64(v[4:12]), Revision: binary.BigEndian.Uint64(v[12:20])}}
	n := int(binary.BigEndian.Uint16(v[20:22]))
	if i.Generation == 0 || n > maxStoreIDBytes || len(v)-imageHeader < n ||
		len(v)-imageHeader-n > MaxStoreDataBytes || n == 0 && len(v) != imageHeader {
		return storeImage{}, ErrStoreCorrupt
	}
	i.owner = string(v[imageHeader : imageHeader+n])
	i.Data = v[imageHeader+n:]
	return i, nil
}

// Backends return immutable values. seq is an opaque per-key storage CAS
// token independent of room revision; zero means verified absent, never ended.
type storeCAS interface {
	load(context.Context, string) (value []byte, seq uint64, err error)
	swap(ctx context.Context, key string, seq uint64, value []byte) error
}

type roomStore struct{ db storeCAS }

// Only explicit CAS denials are safe to re-evaluate. R3 can briefly report a
// conflict even with the most recent revision while a proposal is in flight.
func (s roomStore) apply(ctx context.Context, key string, gen uint64, owner string, fn func(*storeImage) (write bool, err error)) (storeImage, error) {
	if ctx == nil || key == "" || owner == "" || gen == 0 || len(key) > maxStoreIDBytes || len(owner) > maxStoreIDBytes {
		return storeImage{}, ErrStoreInvalid
	}
	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return storeImage{}, err
		}
		v, seq, err := s.db.load(ctx, key)
		if err != nil {
			return storeImage{}, err
		}
		var i storeImage
		if seq != 0 {
			i, err = decodeStoreImage(v)
			if err != nil {
				return storeImage{}, err
			}
			if i.owner == "" {
				return storeImage{}, ErrStoreEnded
			}
			if gen < i.Generation || gen == i.Generation && owner != i.owner {
				return storeImage{}, ErrStoreFenced
			}
		}
		write, err := fn(&i)
		if err != nil {
			return storeImage{}, err
		}
		if !write {
			return i, nil
		}
		err = s.db.swap(ctx, key, seq, i.encode())
		if err == nil {
			return i, nil
		}
		if !errors.Is(err, ErrStoreConflict) || attempt == 6 {
			return storeImage{}, err
		}
		select {
		case <-ctx.Done():
			return storeImage{}, ctx.Err()
		case <-time.After(time.Millisecond << attempt):
		}
	}
}

func (s roomStore) Acquire(ctx context.Context, key string, generation uint64, owner string, create bool) (Record, error) {
	i, err := s.apply(ctx, key, generation, owner, func(i *storeImage) (bool, error) {
		if i.Generation == 0 && (!create || generation != 1) {
			return false, ErrStoreNotFound
		}
		if i.Generation == generation {
			return false, nil
		}
		i.Generation, i.owner = generation, owner
		return true, nil
	})
	if err != nil {
		return Record{}, err
	}
	i.Data = bytes.Clone(i.Data)
	return i.Record, nil
}

func (i storeImage) writable(generation, revision uint64) error {
	switch {
	case i.Generation == 0:
		return ErrStoreNotFound
	case i.Generation != generation:
		return ErrStoreFenced
	case i.Revision != revision:
		return ErrStoreConflict
	default:
		return nil
	}
}

func (s roomStore) Save(ctx context.Context, key string, generation, revision uint64, owner string, data []byte) (uint64, error) {
	if len(data) > MaxStoreDataBytes {
		return 0, ErrStoreCapacity
	}
	i, err := s.apply(ctx, key, generation, owner, func(i *storeImage) (bool, error) {
		if err := i.writable(generation, revision); err != nil {
			return false, err
		}
		if revision == math.MaxUint64 {
			return false, ErrStoreCapacity // no revision wrap / ABA
		}
		i.Revision++
		i.Data = data
		return true, nil
	})
	return i.Revision, err
}

func (s roomStore) End(ctx context.Context, key string, generation, revision uint64, owner string) error {
	_, err := s.apply(ctx, key, generation, owner, func(i *storeImage) (bool, error) {
		if err := i.writable(generation, revision); err != nil {
			return false, err
		}
		i.owner, i.Data = "", nil
		return true, nil
	})
	return err
}
