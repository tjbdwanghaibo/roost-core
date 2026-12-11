package physicsroom

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
)

func TestFencedCreateReplaysExistingButCannotReviveIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		w := &playProbe{interval: time.Second}
		cfg := playConfig(w)
		cfg.MaxLifetime = 10 * time.Second
		s := probeOwner(t, cfg)
		spec := playSpec(s)
		spec.CreateBeforeUnixMilli = time.Now().Add(time.Second).UnixMilli()
		spec.UntilUnixMilli = time.Now().Add(3 * time.Second).UnixMilli()
		ref := openProbe(t, s, spec)
		time.Sleep(2 * time.Second)
		if got := openProbe(t, s, spec); got != ref {
			t.Fatalf("lost response changed ref: %v", got)
		}
		other := spec
		other.ID = "unopened"
		if _, err := s.Create(ctx, other); !errors.Is(err, ErrCreateExpired) {
			t.Fatalf("late first create: %v", err)
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if w.closed != 1 {
			t.Fatalf("world ran past absolute Until (relative lifetime 10s): %d", w.closed)
		}
		time.Sleep(2 * cfg.MaxLifetime)
		if _, err := s.Create(ctx, spec); !errors.Is(err, ErrCreateExpired) {
			t.Fatalf("delayed beyond tombstone retention: %v", err)
		}
	})
}

func TestFencedCreateFactoryCrossesPublicationDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &playProbe{interval: time.Second}
		cfg := playConfig(w)
		allocations := 0
		cfg.OpenPlay = func(string) (PlayWorld, error) { allocations++; time.Sleep(2 * time.Second); return w, nil }
		cfg.Closed = func(Ref) { t.Error("unpublished world reported as an active room closing") }
		s := probeOwner(t, cfg)
		spec := playSpec(s)
		spec.CreateBeforeUnixMilli = time.Now().Add(time.Second).UnixMilli()
		spec.UntilUnixMilli = time.Now().Add(4 * time.Second).UnixMilli()
		for range 2 {
			if ref, err := s.Create(t.Context(), spec); !errors.Is(err, ErrCreateExpired) || ref != (Ref{}) {
				t.Fatalf("published after deadline: %v %v", ref, err)
			}
		}
		if allocations != 1 || w.closed != 1 || len(s.rooms) != 0 {
			t.Fatalf("allocations=%d closes=%d active=%d", allocations, w.closed, len(s.rooms))
		}
	})
}

func TestSpecZeroDeadlineOmittedAndFencesRoundTrip(t *testing.T) {
	for _, codec := range []struct {
		encode func(any) ([]byte, error)
		decode func([]byte, any) error
	}{{json.Marshal, json.Unmarshal}, {(bus.MessagePackCodec{}).Marshal, (bus.MessagePackCodec{}).Unmarshal}} {
		for _, spec := range []Spec{{ID: "legacy"}, {ID: "fenced", CreateBeforeUnixMilli: 1234, UntilUnixMilli: 5678}} {
			data, err := codec.encode(spec)
			if err != nil {
				t.Fatal(err)
			}
			var keys map[string]any
			if err = codec.decode(data, &keys); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"CreateBeforeUnixMilli", "UntilUnixMilli"} {
				if _, ok := keys[key]; ok != (spec.ID == "fenced") {
					t.Fatalf("unexpected wire field %s on %s", key, spec.ID)
				}
			}
			var got Spec
			if err = codec.decode(data, &got); err != nil || got.CreateBeforeUnixMilli != spec.CreateBeforeUnixMilli || got.UntilUnixMilli != spec.UntilUnixMilli {
				t.Fatalf("wire lost fence: %v %+v", err, got)
			}
		}
	}
}
