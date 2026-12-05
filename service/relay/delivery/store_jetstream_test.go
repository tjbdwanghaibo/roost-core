package delivery

import (
	"context"
	"errors"
	"fmt"
	"testing"

	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

// Embedding nil interfaces makes any accidental fallback to auto-mutating
// KeyValue, stale direct Get, blind Put or KV Delete fail the test immediately.
type storeTestLog struct {
	fnats.JetStreamLog
	fnats.LogKV
	bucket                string
	value                 []byte
	seq                   uint64
	subject               string
	failBefore, failAfter bool
	updates               int
}

func (f *storeTestLog) ExactKeyValue(_ context.Context, cfg fnats.LogKVConfig) (fnats.LogKV, error) {
	if cfg != (fnats.LogKVConfig{Bucket: f.bucket, Replicas: 3, History: 1, MaxValueSize: 768 << 10, MaxBytes: 1 << 30}) {
		return nil, fmt.Errorf("wrong exact config: %+v", cfg)
	}
	return f, nil
}
func (f *storeTestLog) LastMsg(_ context.Context, stream, subject string) (fnats.LogMsg, error) {
	if stream != "KV_"+f.bucket {
		return fnats.LogMsg{}, ErrStoreInvalid
	}
	if f.seq == 0 || subject != f.subject {
		return fnats.LogMsg{}, fnats.ErrLogNotFound
	}
	return fnats.LogMsg{Seq: f.seq, Subject: f.subject, Data: f.value}, nil
}
func (f *storeTestLog) Update(_ context.Context, k string, data []byte, seq uint64) (uint64, error) {
	f.updates++
	if f.failBefore {
		return 0, context.DeadlineExceeded
	}
	if f.seq != seq {
		return 0, fnats.ErrLogKVConflict
	}
	f.seq++
	f.subject = "$KV." + f.bucket + "." + k
	f.value = data
	if f.failAfter {
		return 0, context.DeadlineExceeded
	}
	return f.seq, nil
}

func TestDeliveryStoreRequiresExactProvider(t *testing.T) {
	type mutableOnly struct{ fnats.JetStreamLog }
	if s, err := NewJetStreamStore(t.Context(), mutableOnly{}, "TEST"); s != nil || !errors.Is(err, fnats.ErrLogUnsupportedServer) {
		t.Fatalf("unsupported backend: %v, %v", s, err)
	}
}

func TestDeliveryStoreAmbiguousSaveReconfirmOrStop(t *testing.T) {
	for _, after := range []bool{false, true} {
		t.Run(fmt.Sprintf("commit=%t", after), func(t *testing.T) {
			ctx := t.Context()
			f := &storeTestLog{bucket: "TEST"}
			s, err := NewJetStreamStore(ctx, f, "TEST")
			if err != nil {
				t.Fatal(err)
			}
			const k = "/.*\\>非ASCII"
			if _, err = s.Acquire(ctx, k, 1, "a", true); err != nil {
				t.Fatal(err)
			}
			if _, err = s.Save(ctx, k, 1, 0, "a", []byte("acknowledged")); err != nil {
				t.Fatal(err)
			}
			f.failBefore, f.failAfter = !after, after
			prior := f.updates
			rev, err := s.Save(ctx, k, 1, 1, "a", []byte("candidate"))
			expectStoreErr(t, err, ErrStoreOutcomeUnknown)
			expectStoreErr(t, err, context.DeadlineExceeded)
			if rev != 0 || f.updates != prior+1 {
				t.Fatalf("uncertain Save acked or retried: rev=%d, attempts=%d", rev, f.updates-prior)
			}
			f.failBefore, f.failAfter = false, false
			r, err := s.Acquire(ctx, k, 1, "a", false)
			if err != nil {
				t.Fatal(err)
			}
			if after {
				if r.Revision != 2 || string(r.Data) != "candidate" {
					t.Fatalf("committed but rolled back: %+v", r)
				}
				_, err = s.Save(ctx, k, 1, 1, "a", []byte("acknowledged"))
				expectStoreErr(t, err, ErrStoreConflict)
			} else {
				if r.Revision != 1 || string(r.Data) != "acknowledged" {
					t.Fatalf("unconfirmed write published: %+v", r)
				}
				if _, err = s.Save(ctx, k, 1, 1, "a", []byte("candidate")); err != nil {
					t.Fatal(err)
				}
			}
			// Boot a new independent handle, with no old process state.
			next, err := NewJetStreamStore(ctx, f, "TEST")
			if err != nil {
				t.Fatal(err)
			}
			r, err = next.Acquire(ctx, k, 2, "b", false)
			if err != nil || r.Revision != 2 || string(r.Data) != "candidate" {
				t.Fatalf("takeover %+v, %v", r, err)
			}
			_, err = s.Save(ctx, k, 1, 2, "a", nil)
			expectStoreErr(t, err, ErrStoreFenced)
		})
	}
}
