package account

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
)

const presenceOwnerA = "0123456789abcdef0123456789abcdef"
const presenceOwnerB = "abcdef0123456789abcdef0123456789"

type splitTestSnapshot struct {
	fetcd.IEtcd
	rows []*fetcd.KV
	err  error
}

func (s *splitTestSnapshot) GetWithPrefix(ctx context.Context, k string) ([]*fetcd.KV, error) {
	return s.rows, s.err
}

type splitTestEval func(context.Context, string, []string, ...any) (any, error)

func (f splitTestEval) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return f(ctx, script, keys, args...)
}

func TestSplitPresenceOnlyJoinsValidLeasedEndpointsAndMatchingSamples(t *testing.T) {
	ctx := context.Background()
	ep := `{"addr":"h:99","ws_addr":"wss://h/play","tags":["blue"],"owner":"` + presenceOwnerA + `"}`
	const rev int64 = 9007199254740993
	ec := &splitTestSnapshot{rows: []*fetcd.KV{
		{Key: "/p/1", Value: ep, Lease: 3, ModRevision: rev}, {Key: "/p/2", Value: ep, Lease: 0, ModRevision: 54}, {Key: "/p/3", Value: strings.Replace(ep, presenceOwnerA, "invalid", 1), Lease: 1, ModRevision: 88}, {Key: "/p/01", Value: ep, Lease: 3, ModRevision: 99}, {Key: "/p/_admission", Lease: 3, ModRevision: 99},
	}}
	for _, tt := range []struct {
		name  string
		reply []any
		known bool
	}{
		{"known-zero", []any{"1", presenceOwnerA, sampleRevision(rev), "0", "1", "12345"}, true},
		{"prior-heartbeat", []any{"1", presenceOwnerA, sampleRevision(rev - 1), "7", "1", "12345"}, false},
		{"other-owner", []any{"1", presenceOwnerB, sampleRevision(rev), "7", "1", "12345"}, false},
		{"other-sid", []any{"2", presenceOwnerA, sampleRevision(rev), "7", "1", "12345"}, false},
		{"unknown", []any{"1", presenceOwnerA, sampleRevision(rev), "7", "0", "12345"}, false},
		{"missing-time", []any{"1", presenceOwnerA, sampleRevision(rev), "7", "1", nil}, false},
		{"missing", nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := splitTestEval(func(_ context.Context, _ string, keys []string, _ ...any) (any, error) {
				if len(keys) != 1 {
					t.Fatalf("read samples without a live valid endpoint: %v", keys)
				}
				return []any{tt.reply}, nil
			})
			store, err := NewSplitPresenceStore(ec, r, "/p", "a")
			if err != nil {
				t.Fatal(err)
			}
			s := &Service{presence: store}
			list, err := s.ListServerPresence(ctx)
			if err != nil || len(list) != 1 {
				t.Fatalf("list=%v err=%v", list, err)
			}
			v := list[0]
			if v.ServerID != 1 || v.Owner != presenceOwnerA || v.Addr != "h:99" || v.WSAddr != "wss://h/play" || !slices.Equal(v.Tags, []string{"blue"}) || v.LoadKnown != tt.known || v.Load != 0 || tt.known && v.SampledAtUnixMilli != 12345 || !tt.known && v.SampledAtUnixMilli != 0 {
				t.Fatalf("unexpected join: %+v", v)
			}
		})
	}
	fail := errors.New("unavailable")
	reads := 0
	store, _ := NewSplitPresenceStore(ec, splitTestEval(func(context.Context, string, []string, ...any) (any, error) { reads++; return nil, fail }), "/p", "a")
	s := &Service{presence: store}
	if list, err := s.ListServerPresence(ctx); err != nil || len(list) != 1 || list[0].LoadKnown || list[0].SampledAtUnixMilli != 0 || list[0].Addr != "h:99" {
		t.Fatalf("Redis read outage: %+v, %v", list, err)
	}
	ec.err = fail
	if list, err := s.ListServerPresence(ctx); !errors.Is(err, fail) || len(list) != 0 || reads != 1 {
		t.Fatalf("etcd outage produced fallback: %+v, %v, Redis reads=%d", list, err, reads)
	}
}

func TestSplitPresenceCannotBypassFencedAPI(t *testing.T) {
	store, err := NewSplitPresenceStore(&splitTestSnapshot{}, splitTestEval(func(context.Context, string, []string, ...any) (any, error) { panic("unexpected write") }), "/p", "a")
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{presence: store}
	ctx := context.Background()
	p := ServerPresence{ServerID: 1, Addr: "localhost:9", Owner: presenceOwnerA}
	for _, bad := range []string{"", strings.ToUpper(p.Owner), p.Owner + "0", p.Owner[:31], strings.Repeat("g", 32)} {
		p.Owner = bad
		if err := s.ReportServerPresence(ctx, p, 1); !errors.Is(err, ErrRangeInvalid) {
			t.Errorf("accepted owner %q: %v", bad, err)
		}
		if err := s.WithdrawOwnedServerPresence(ctx, 1, bad); !errors.Is(err, ErrRangeInvalid) {
			t.Errorf("accepted withdrawal owner %q: %v", bad, err)
		}
	}
	if err := s.WithdrawServerPresence(ctx, 1); !errors.Is(err, ErrRangeInvalid) {
		t.Fatal(err)
	}
	p.Owner = presenceOwnerA
	for _, bad := range []time.Duration{0, 1500 * time.Millisecond, (MaxPresenceTTLSeconds + 1) * time.Second} {
		if err := store.Put(ctx, p, bad); !errors.Is(err, ErrRangeInvalid) {
			t.Fatalf("accepted TTL %v: %v", bad, err)
		}
	}
	mem := NewMemoryPresenceStore(nil)
	s.presence = mem
	loopback := &loopbackBus{handlers: map[string]bus.RpcHandlerFunc{}}
	if err := RegisterHandlers(loopback, s); err != nil {
		t.Fatal(err)
	}
	rpc, err := NewBusClient(loopback, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	p.LoadKnown = true
	p.SampledAtUnixMilli = 1234
	if err := rpc.ReportServerPresence(ctx, p, 10); err != nil {
		t.Fatal(err)
	}
	if got, err := rpc.ListServerPresence(ctx); err != nil || len(got) != 1 || got[0].Owner != p.Owner || got[0].SampledAtUnixMilli != p.SampledAtUnixMilli {
		t.Fatalf("RPC lost owner or time: %+v %v", got, err)
	}
	if err := rpc.WithdrawOwnedServerPresence(ctx, 1, presenceOwnerB); !errors.Is(err, ErrRangeInvalid) {
		t.Fatal(err)
	}
	if l, _ := mem.List(ctx); len(l) != 1 {
		t.Fatal("unrelated memory endpoint removed")
	}
	if err := rpc.WithdrawOwnedServerPresence(ctx, 1, presenceOwnerA); err != nil {
		t.Fatal(err)
	}
}
