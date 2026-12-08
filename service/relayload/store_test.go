package relayload

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/redis/driver"
)

type runner func(context.Context, string, []string, ...any) (any, error)

func (f runner) Eval(c context.Context, s string, k []string, a ...any) (any, error) {
	return f(c, s, k, a...)
}

func TestLoadReadsOnlyRequestedGenerationsInBoundedBatches(t *testing.T) {
	var sizes []int
	var tag string
	run := runner(func(_ context.Context, script string, keys []string, _ ...any) (any, error) {
		if script != readScript || len(keys) == 0 || len(keys) > readBatch {
			t.Fatalf("unexpected access: %q %v", script, keys)
		}
		sizes = append(sizes, len(keys))
		out := make([]any, len(keys))
		for i, k := range keys {
			end := strings.Index(k, "}:")
			if end < 0 {
				t.Fatal("no deployment hash tag")
			}
			if tag == "" {
				tag = k[:end]
			}
			if k[:end] != tag {
				t.Fatal("batch would cross slots")
			}
			out[i] = "0"
		}
		return out, nil
	})
	s, e := New(run, "/a:b/{ns}/")
	if e != nil {
		t.Fatal(e)
	}
	refs := make([]Ref, 0, 602)
	for i := 1; i <= 600; i++ {
		refs = append(refs, Ref{fmt.Sprintf("relay-%d", i), int64(i)})
	}
	refs = append(refs, refs[3], refs[14])
	counts, e := s.Read(context.Background(), refs)
	if e != nil || len(counts) != 600 || len(sizes) != 3 {
		t.Fatalf("len %d, batches %v: %v", len(counts), sizes, e)
	}
	s2, _ := New(run, "/a:b/ns/")
	if s.prefix == s2.prefix {
		t.Fatal("different namespaces share a hash tag")
	}
}
func TestLoadNeverConvertsBadDataOrReadFailureToZero(t *testing.T) {
	ctx := context.Background()
	refs := []Ref{{"a", 1}, {"b", 2}, {"c", 3}, {"d", 4}, {"e", 5}, {"f", 6}, {"g", 7}}
	s, _ := New(runner(func(context.Context, string, []string, ...any) (any, error) {
		return []any{"0", nil, "-1", "+2", "02", strings.Repeat("9", 30), "5"}, nil
	}), "/test/")
	c, e := s.Read(ctx, refs)
	if e != nil || !maps.Equal(c, map[Ref]int{refs[0]: 0, refs[6]: 5}) {
		t.Fatalf("samples: %+v %v", c, e)
	}
	refused := errors.New("unavailable")
	s, _ = New(runner(func(context.Context, string, []string, ...any) (any, error) { return nil, refused }), "/another/")
	if got, e := s.Read(ctx, refs); !errors.Is(e, refused) || len(got) != 0 {
		t.Fatalf("unavailable: %v %v", got, e)
	}
	if e := s.Write(ctx, refs[0], 0, time.Second); !errors.Is(e, refused) {
		t.Fatal(e)
	}
	for _, bad := range []Ref{{"", 1}, {"r/else", 1}, {"r{tag}", 1}, {"r", 0}} {
		if _, e := s.key(bad); e == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

// Real Redis: zero is observable, expired is missing and a delayed sample from an old lease
// cannot replace its successor. The caller supplies a dedicated backend, never a default port.
func TestLoadExpiryAndLeaseIsolationOnRedis(t *testing.T) {
	addr := os.Getenv("ROOST_REDIS_TEST_ADDR")
	if addr == "" {
		t.Skip("set ROOST_REDIS_TEST_ADDR to a dedicated Redis")
	}
	c, e := driver.NewClient(fredis.DefaultConfig(addr))
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()
	s, e := New(c, "/relay-load-test/"+strconv.FormatInt(time.Now().UnixNano(), 10)+"/")
	if e != nil {
		t.Fatal(e)
	}
	old, newest := Ref{"r", 61}, Ref{"r", 62}
	for _, r := range []Ref{old, newest} {
		k, _ := s.key(r)
		t.Cleanup(func() {
			if _, err := c.Del(ctx, k); err != nil {
				t.Error(err)
			}
		})
	}
	write := func(r Ref, n int, ttl time.Duration) {
		t.Helper()
		if e := s.Write(ctx, r, n, ttl); e != nil {
			t.Fatal(e)
		}
	}
	read := func() map[Ref]int {
		t.Helper()
		got, e := s.Read(ctx, []Ref{old, newest})
		if e != nil {
			t.Fatal(e)
		}
		return got
	}
	write(old, 7, 10*time.Second)
	write(newest, 0, 300*time.Millisecond)
	write(old, 9, 10*time.Second)
	if got := read(); !maps.Equal(got, map[Ref]int{old: 9, newest: 0}) {
		t.Fatalf("late old sample: %v", got)
	}
	end := time.Now().Add(3 * time.Second)
	for {
		got := read()
		if maps.Equal(got, map[Ref]int{old: 9}) {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("expired sample still visible: %v", got)
		}
		time.Sleep(15 * time.Millisecond)
	}
}
