package worldtbs

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// FileStore is a single-writer reference for a trusted, dedicated directory on a
// local filesystem. No network leases, replication, multi-host fencing or archival
// compaction. Each admission / unit commit appends ONE bounded frame and atomically
// replaces a 48-byte committed head. A successful call has synced its data + head.
// On ambiguous I/O errors do not keep writing: reopen and replay the same input.
// Kept receipts never expire. Back up the entire closed directory together.
type FileStore struct {
	*storeState
	file *fileLedger
}

const (
	ledgerLockName = "ledger.lock"
	ledgerName     = "ledger.wal"
	headName       = "ledger.head"
	nextName       = "ledger.head.next"
	headMagic      = "WTBS01\r\n"
	headSize       = 8 + 8 + sha256.Size
	prefixSize     = 4 + sha256.Size
	maxFrameBytes  = 96 << 20
)

type ledgerRecord struct {
	Op      string   `json:"op"`
	Seeds   []Unit   `json:"units,omitempty"`
	Plan    *Plan    `json:"plan,omitempty"`
	ID      string   `json:"id,omitempty"`
	Outcome *Outcome `json:"outcome,omitempty"`
}
type fileLedger struct {
	dir        string
	guard, wal *os.File
	end        int64
	digest     [sha256.Size]byte
}

func (j *fileLedger) close() error {
	var a, b error
	if j.wal != nil {
		a = j.wal.Close()
	}
	if j.guard != nil {
		b = j.guard.Close()
	}
	return errors.Join(a, b)
}
func (s *FileStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	return s.file.close()
}

// OpenFileStore creates an empty/deterministically seeded journal in an empty
// directory (the parent must exist). Once initialized, reopen with nil seeds.
// Recovery replays from genesis, checking every frame and the exact committed end.
// Only a suffix BEYOND the committed head can be discarded as an interrupted append.
// Missing/torn committed evidence fails closed, never silently starts a new world.
func OpenFileStore(dir string, seeds []Unit) (_ *FileStore, err error) {
	if dir == "" {
		return nil, errors.New("worldtbs: empty ledger path")
	}
	if len(seeds) > MaxStoreUnits {
		return nil, ErrStoreFull
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = os.Mkdir(dir, 0700); err == nil {
		if err = syncLedgerDir(filepath.Dir(dir)); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	j := &fileLedger{dir: dir}
	j.guard, err = lockLedger(filepath.Join(dir, ledgerLockName))
	if err != nil {
		return nil, fmt.Errorf("worldtbs: cannot exclusively open local ledger: %w", err)
	}
	defer func() {
		if err != nil {
			_ = j.close()
		}
	}()
	// No path derived from input IDs; reject other content instead of reseeding it.
	df, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	entries, e := df.ReadDir(6)
	_ = df.Close()
	if e != nil && e != io.EOF {
		return nil, e
	}
	var wal, head, next bool
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			return nil, fmt.Errorf("worldtbs: unexpected nonregular ledger entry %q", entry.Name())
		}
		switch entry.Name() {
		case ledgerName:
			wal = true
		case headName:
			head = true
		case nextName:
			next = true
		case ledgerLockName:
		default:
			return nil, fmt.Errorf("worldtbs: directory contains unrelated entry %q", entry.Name())
		}
	}
	lockInfo, err := j.guard.Stat()
	if err != nil {
		return nil, err
	}
	var state *storeState
	switch {
	case !wal && !head && !next && lockInfo.Size() == 0:
		state, err = newStoreState(seeds)
		if err != nil {
			return nil, err
		}
		// Even if both WAL and head are lost later, their surviving initialized
		// guard must not be mistaken for an empty directory.
		if _, err = j.guard.WriteAt([]byte(headMagic), 0); err != nil {
			return nil, err
		}
		if err = j.guard.Sync(); err != nil {
			return nil, err
		}
		ordered := slices.Clone(seeds)
		slices.SortFunc(ordered, func(a, b Unit) int { return cmp.Compare(a.ID, b.ID) })
		j.wal, err = os.OpenFile(filepath.Join(dir, ledgerName), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
		if err == nil {
			err = j.append(ledgerRecord{Op: "seed", Seeds: ordered})
		}
	case wal && head:
		var mark [len(headMagic)]byte
		if _, e := j.guard.ReadAt(mark[:], 0); e != nil || lockInfo.Size() != int64(len(mark)) || string(mark[:]) != headMagic {
			return nil, errors.New("worldtbs: missing or damaged initialization marker")
		}
		if len(seeds) != 0 {
			return nil, errors.New("worldtbs: nonempty ledger cannot be reseeded")
		}
		j.wal, err = os.OpenFile(filepath.Join(dir, ledgerName), os.O_RDWR, 0600)
		if err == nil {
			state, err = j.recover()
		}
	default:
		return nil, errors.New("worldtbs: incomplete genesis or missing ledger evidence; restore a verified backup")
	}
	if err != nil {
		return nil, err
	}
	state.appendRecord = j.append
	return &FileStore{state, j}, nil
}

func frameDigest(prev [sha256.Size]byte, data []byte) (sum [sha256.Size]byte) {
	h := sha256.New()
	h.Write(prev[:])
	h.Write(data)
	h.Sum(sum[:0])
	return sum
}
func (j *fileLedger) append(rec ledgerRecord) error {
	data, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	n := len(data)
	end := j.end + int64(prefixSize+n)
	if n > maxFrameBytes || end > MaxStoreBytes {
		return ErrStoreFull
	}
	sum := frameDigest(j.digest, data)
	var prefix [prefixSize]byte
	binary.BigEndian.PutUint32(prefix[:4], uint32(n))
	copy(prefix[4:], sum[:])
	if _, err = j.wal.WriteAt(prefix[:], j.end); err != nil {
		return err
	}
	if _, err = j.wal.WriteAt(data, j.end+prefixSize); err != nil {
		return err
	}
	if err = j.wal.Sync(); err != nil {
		return err
	}
	var head [headSize]byte
	copy(head[:8], headMagic)
	binary.BigEndian.PutUint64(head[8:16], uint64(end))
	copy(head[16:], sum[:])
	next := filepath.Join(j.dir, nextName)
	f, err := os.OpenFile(next, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(head[:])
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = replaceLedgerHead(next, filepath.Join(j.dir, headName)); err != nil {
		return err
	}
	if err = syncLedgerDir(j.dir); err != nil {
		return err
	}
	j.end = end
	j.digest = sum
	return nil
}
func (j *fileLedger) recover() (*storeState, error) {
	f, err := os.Open(filepath.Join(j.dir, headName))
	if err != nil {
		return nil, err
	}
	var head [headSize + 1]byte
	n, e := io.ReadFull(f, head[:])
	_ = f.Close()
	if n != headSize || e != io.ErrUnexpectedEOF || string(head[:8]) != headMagic {
		return nil, errors.New("worldtbs: corrupt ledger head")
	}
	end := int64(binary.BigEndian.Uint64(head[8:16]))
	st, err := j.wal.Stat()
	if err != nil {
		return nil, err
	}
	if end <= prefixSize || end > MaxStoreBytes || st.Size() < end || st.Size() > MaxStoreBytes {
		return nil, errors.New("worldtbs: truncated or oversized committed ledger")
	}
	stream := io.NewSectionReader(j.wal, 0, end)
	var state *storeState
	for j.end < end {
		var hdr [prefixSize]byte
		if _, err = io.ReadFull(stream, hdr[:]); err != nil {
			return nil, err
		}
		size := int64(binary.BigEndian.Uint32(hdr[:4]))
		if size <= 0 || size > maxFrameBytes || size > end-j.end-prefixSize {
			return nil, errors.New("worldtbs: invalid ledger frame length")
		}
		data := make([]byte, int(size))
		if _, err = io.ReadFull(stream, data); err != nil {
			return nil, err
		}
		sum := frameDigest(j.digest, data)
		if !bytes.Equal(sum[:], hdr[4:]) {
			return nil, fmt.Errorf("worldtbs: ledger chain mismatch at %d", j.end)
		}
		var rec ledgerRecord
		if err = json.Unmarshal(data, &rec); err != nil {
			return nil, err
		}
		state, err = recoverRecord(state, rec)
		if err != nil {
			return nil, fmt.Errorf("worldtbs: invalid record at %d: %w", j.end, err)
		}
		j.end += prefixSize + size
		j.digest = sum
	}
	if state == nil || !bytes.Equal(j.digest[:], head[16:headSize]) {
		return nil, errors.New("worldtbs: committed head digest mismatch")
	}
	// Only after successful validation of ALL committed evidence. The head is the
	// sole visibility boundary. A leftover next-head or uncommitted frame is not a receipt.
	if st.Size() > end {
		if err = j.wal.Truncate(end); err != nil {
			return nil, err
		}
		if err = j.wal.Sync(); err != nil {
			return nil, err
		}
	}
	if err = os.Remove(filepath.Join(j.dir, nextName)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return state, nil
}
func recoverRecord(s *storeState, r ledgerRecord) (*storeState, error) {
	if s == nil {
		if r.Op != "seed" || r.Plan != nil || r.Outcome != nil || r.ID != "" {
			return nil, errors.New("expected genesis")
		}
		return newStoreState(r.Seeds)
	}
	if len(r.Seeds) == 0 {
		switch r.Op {
		case "begin":
			if r.Plan != nil && r.Outcome == nil && r.ID == "" {
				p, err := NormalizePlan(*r.Plan)
				if err != nil {
					return nil, err
				}
				digest, err := planDigest(p)
				if err != nil {
					return nil, err
				}
				_, fresh, err := s.admit(p, digest)
				if err != nil {
					return nil, err
				}
				if fresh {
					return s, nil
				}
			}
		case "commit":
			if r.Plan == nil && r.Outcome != nil {
				fresh, err := s.publish(r.ID, *r.Outcome)
				if err != nil {
					return nil, err
				}
				if fresh {
					return s, nil
				}
			}
		}
	}
	return nil, errors.New("unexpected or duplicate ledger record")
}

var _ SnapshotStore = (*FileStore)(nil)
