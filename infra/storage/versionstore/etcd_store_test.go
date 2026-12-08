package versionstore

import (
	"context"
	"errors"
	"io"
	"testing"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
)

// Single-key transaction harness. Hooks drop a reply either before or after the command runs;
// tests can also cut the first read-back, forcing the real Resume path.
type faultyEtcd struct {
	fetcd.IEtcd
	value                                           string
	sends                                           int
	lastDroppedPut                                  string
	dropBefore, dropAfter, cutReadBack, cutNextRead bool
}

func (f *faultyEtcd) Get(_ context.Context, key string) (*fetcd.KV, error) {
	if f.cutNextRead {
		f.cutNextRead = false
		return nil, io.ErrClosedPipe
	}
	if f.value == "" {
		return nil, fetcd.ErrKeyNotFound
	}
	return &fetcd.KV{Key: key, Value: f.value}, nil
}

func (f *faultyEtcd) Txn(_ context.Context, cmp fetcd.Cmp, then, otherwise []fetcd.Op) (*fetcd.TxnResponse, error) {
	if cmp.Op != fetcd.CmpEqual || len(then) != 1 || len(otherwise) != 0 || then[0].Lease != 0 || then[0].Key != cmp.Key {
		panic("not a single persistent CAS")
	}
	f.sends++
	if f.dropBefore {
		f.lastDroppedPut = then[0].Value
		f.dropBefore = false
		return nil, io.ErrUnexpectedEOF
	}
	ok := (cmp.Target == fetcd.CmpVersion && cmp.Value == int64(0) && f.value == "") ||
		(cmp.Target == fetcd.CmpValue && cmp.Value == f.value)
	if ok {
		f.value = then[0].Value
		if then[0].Type == fetcd.OpDelete {
			f.value = ""
		}
	}
	if f.dropAfter {
		f.dropAfter = false
		f.cutNextRead = f.cutReadBack
		return nil, io.ErrUnexpectedEOF
	}
	return &fetcd.TxnResponse{Succeeded: ok}, nil
}

func TestEtcdStoreSettlesLostRepliesWithoutReapplyingMutation(t *testing.T) {
	ctx := context.Background()
	client := &faultyEtcd{dropAfter: true}
	store, err := NewEtcdStore(client, "exact:", func(k string) string { return k }, JSONCodec[int]{})
	if err != nil {
		t.Fatal(err)
	}
	create, created, err := store.Create(ctx, "n", 10)
	if err != nil || !created || create != (Versioned[int]{10, 1}) || client.sends != 1 {
		t.Fatalf("lost create reply: %+v created=%v err=%v sends=%d", create, created, err, client.sends)
	}
	if collision, created, err := store.Create(ctx, "n", 999); err != nil || created || collision != (Versioned[int]{}) {
		t.Fatalf("create collision: %+v %v %v", collision, created, err)
	}
	inc := func(n int, _ bool) (int, bool, error) { return n + 1, true, nil }
	client.dropAfter, client.cutReadBack = true, true
	_, _, lost := store.Update(ctx, "n", inc)
	if !errors.Is(lost, ErrOutcomeUnknown) || !errors.Is(lost, io.ErrUnexpectedEOF) || client.sends != 3 {
		t.Fatalf("lost write and readback: %v, sends=%d", lost, client.sends)
	}
	resume := Resume(ctx, lost)
	// Another successful mutation before recovery must not turn our write into a second increment.
	if next, ok, err := store.Update(ctx, "n", inc); err != nil || !ok || next != (Versioned[int]{12, 3}) {
		t.Fatalf("other writer: %+v %v %v", next, ok, err)
	}
	if _, _, err := store.Update(resume, "n", func(n int, _ bool) (int, bool, error) { return n + 7, true, nil }); !errors.Is(err, ErrWriteTokenMismatch) {
		t.Fatalf("resume of a different update: %v", err)
	}
	if next, ok, err := store.Update(resume, "n", inc); err != nil || !ok || next != (Versioned[int]{11, 2}) || client.sends != 4 {
		t.Fatalf("resume must report its own result without writing: %+v %v %v sends=%d", next, ok, err, client.sends)
	}
	client.dropBefore = true // retry allowed: original tokenized base still intact
	last, ok, err := store.Update(ctx, "n", inc)
	if err != nil || !ok || last != (Versioned[int]{13, 4}) || client.sends != 6 || client.value != client.lastDroppedPut {
		t.Fatalf("verified resend: %+v %v %v sends=%d", last, ok, err, client.sends)
	}
	if err := store.Delete(ctx, "n", create); !errors.Is(err, ErrVersionMismatch) {
		t.Fatalf("stale delete: %v", err)
	}
	client.cutReadBack, client.dropAfter = false, true
	err = store.Delete(ctx, "n", last)
	if !errors.Is(err, ErrOutcomeUnknown) || client.sends != 7 {
		t.Fatalf("absent key cannot identify the deleter: %v sends=%d", err, client.sends)
	}
	if err := store.Delete(Resume(ctx, err), "n", last); !errors.Is(err, ErrOutcomeUnknown) || client.sends != 7 {
		t.Fatalf("unresolved delete must not run again: %v sends=%d", err, client.sends)
	}
	client.dropBefore = true
	if _, _, err := store.Create(ctx, "n", 10); !errors.Is(err, ErrOutcomeUnknown) || client.sends != 8 {
		t.Fatalf("absent key after an unknown create must not cause a replay: %v sends=%d", err, client.sends)
	}
}

func TestEtcdStoreDoesNotRewriteBrokenRecords(t *testing.T) {
	client := &faultyEtcd{}
	store, err := NewEtcdStore(client, "test/", func(k string) string { return k }, JSONCodec[int]{})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"not-an-envelope", "3|token\ninvalid-json", "18446744073709551615|token\n1"} {
		client.value = bad
		_, _, err := store.Update(t.Context(), "key", func(n int, _ bool) (int, bool, error) { return n + 1, true, nil })
		if !errors.Is(err, ErrMalformedRecord) || client.sends != 0 || client.value != bad {
			t.Fatalf("broken input %q: err=%v sends=%d", bad, err, client.sends)
		}
	}
}
