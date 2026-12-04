package worldtbs

import (
	"context"
	"errors"
	"math"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func engineUnit(id UnitID, zone ZoneID, side int32) Unit {
	return Unit{ID: id, Zone: zone, Epoch: 1, HP: 20, Power: 4, Faction: side, Actions: 2}
}
func enginePlan(name string, us []Unit, os ...Order) Plan {
	p := Plan{ID: name, Round: 1, Orders: os}
	for _, u := range us {
		p.Members = append(p.Members, Member{ID: u.ID, Zone: u.Zone, Epoch: u.Epoch})
	}
	return p
}
func engineLine(k uint64, from, to UnitID) Order {
	return Order{Line: k, Phase: Clash, Slot: 1, Source: from, Target: to}
}
func enginePair() ([]Unit, Plan) {
	us := []Unit{engineUnit(1, 1, 1), engineUnit(2, 2, 2)}
	return us, enginePlan("pair", us, engineLine(1, 1, 2))
}
func engineStore(t *testing.T, us []Unit) *MemoryStore {
	t.Helper()
	s, err := NewMemoryStore(us)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func engineConfig(fn Compute) Config {
	return Config{RuleID: DefaultRuleID, ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 2, MaxAttempts: 3, Compute: fn}
}
func engineStart(t *testing.T, c Config, s SnapshotStore) *Engine {
	t.Helper()
	e, err := NewEngine(c, s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}
func engineSubmit(t *testing.T, e *Engine, p Plan) *Run {
	t.Helper()
	r, err := e.Submit(context.Background(), p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func engineWait(t *testing.T, r *Run) ([]Outcome, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o, err := r.Wait(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("stalled run:", err)
	}
	return o, err
}
func engineReceive[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("missing worker event")
		var zero T
		return zero
	}
}

type engineBeginProbe struct {
	SnapshotStore
	count atomic.Int32
}

func (s *engineBeginProbe) Begin(p Plan) (map[UnitID]Unit, error) {
	s.count.Add(1)
	return s.SnapshotStore.Begin(p)
}

func TestEngineAdmissionAndNilBounds(t *testing.T) {
	us, p := enginePair()
	s := engineStore(t, us)
	c := engineConfig(nil)
	for _, store := range []SnapshotStore{nil, (*MemoryStore)(nil)} {
		if _, err := NewEngine(c, store); err == nil {
			t.Fatal("nil store accepted")
		}
	}
	for _, bad := range []func(*Config){
		func(c *Config) { c.ZoneWorkers = 0 }, func(c *Config) { c.ComputeWorkers = math.MaxInt }, func(c *Config) { c.MaxActive = -1 }, func(c *Config) { c.MaxAttempts = 0 }, func(c *Config) { c.MaxAttempts = math.MaxInt },
		func(c *Config) { c.RuleID = "other" }, func(c *Config) { c.Compute = DefaultCompute; c.RuleID = "" }, func(c *Config) { c.Compute = DefaultCompute; c.RuleID = "../rules" },
	} {
		b := c
		bad(&b)
		if e, err := NewEngine(b, s); err == nil {
			e.Close()
			t.Fatal("bad config accepted", b)
		}
	}
	probe := &engineBeginProbe{SnapshotStore: s}
	e := engineStart(t, c, probe)
	if _, err := e.Submit(nil, p); err == nil {
		t.Fatal("nil context accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := e.Submit(ctx, p); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	p.RuleID = "other.v1"
	if _, err := e.Submit(context.Background(), p); err == nil {
		t.Fatal("mismatch claimed")
	}
	if probe.count.Load() != 0 || len(s.PendingPlansForTest()) != 0 {
		t.Fatal("rejected input reached ledger")
	}
	if len(e.active) != 0 {
		t.Fatal("rejected input claimed active slot")
	}
	for _, r := range []*Run{nil, {}} {
		if _, err := r.Wait(context.Background()); err == nil {
			t.Fatal("nil run")
		}
	}
	var empty *Engine
	empty.Close()
	if _, err := empty.Submit(ctx, p); !errors.Is(err, ErrEngineClosed) {
		t.Fatal(err)
	}
	p.RuleID = ""
	r := engineSubmit(t, e, p)
	if _, err := r.Wait(nil); err == nil {
		t.Fatal("nil wait context")
	}
	if _, err := engineWait(t, r); err != nil {
		t.Fatal(err)
	}
}

func TestEngineActivePayloadSlotAndCloseDrain(t *testing.T) {
	us, p := enginePair()
	s := &engineBeginProbe{SnapshotStore: engineStore(t, us)}
	entered := make(chan struct{})
	cancelling := make(chan struct{})
	leave := make(chan struct{})
	defer closeIfOpen(leave)
	cfg := engineConfig(func(ctx context.Context, q Task) (Hit, error) {
		close(entered)
		<-ctx.Done()
		close(cancelling)
		<-leave
		return Hit{}, ctx.Err()
	})
	cfg.MaxActive = 1
	e := engineStart(t, cfg, s)
	r := engineSubmit(t, e, p)
	engineReceive(t, entered)
	same := p
	same.Members = slices.Clone(p.Members)
	slices.Reverse(same.Members)
	same.RuleID = DefaultRuleID
	if engineSubmit(t, e, same) != r {
		t.Fatal("same normalized payload did not share run")
	}
	conflict := p
	conflict.Members = slices.Clone(p.Members)
	conflict.Members[0].MoveTo = 9
	if _, err := e.Submit(context.Background(), conflict); err == nil {
		t.Fatal("active ID silently replaced payload")
	}
	other := p
	other.ID = "unrelated"
	if _, err := e.Submit(context.Background(), other); !errors.Is(err, ErrMaxActive) {
		t.Fatal(err)
	}
	if s.count.Load() != 1 {
		t.Fatal("duplicate/rejected manifest reached store")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-cancelling:
		t.Fatal("Wait canceled shared work")
	default:
	}
	done := make(chan struct{})
	go func() { e.Close(); close(done) }()
	engineReceive(t, cancelling)
	select {
	case <-done:
		t.Fatal("Close returned before callback drained")
	default:
	}
	if _, err := e.Submit(context.Background(), p); !errors.Is(err, ErrEngineClosed) {
		t.Fatal(err)
	}
	close(leave)
	engineReceive(t, done)
	if _, err := engineWait(t, r); !errors.Is(err, ErrEngineClosed) {
		t.Fatal(err)
	}
	e.Close()
}
func closeIfOpen(c chan struct{}) {
	select {
	case <-c:
	default:
		close(c)
	}
}

func TestEngineRetryImmutableTaskAndReplayDetached(t *testing.T) {
	us, p := enginePair()
	s := engineStore(t, us)
	transient := errors.New("temporary compute failure")
	var calls atomic.Int32
	var sent Task
	c := engineConfig(func(ctx context.Context, q Task) (Hit, error) {
		n := calls.Add(1)
		if n == 1 {
			sent = q
		}
		if sent != q {
			return Hit{}, errors.New("retry changed immutable task")
		}
		if n <= 4 {
			return Hit{}, transient
		}
		return DefaultCompute(ctx, q)
	})
	e := engineStart(t, c, s)
	r := engineSubmit(t, e, p)
	if _, err := engineWait(t, r); !errors.Is(err, transient) || calls.Load() != 3 {
		t.Fatalf("err=%v attempts=%d", err, calls.Load())
	}
	if rows, ok := s.Results(p.ID); ok || len(rows) != 0 {
		t.Fatal("failed compute became a hit", rows)
	}
	if _, err := e.Submit(t.Context(), p); !errors.Is(err, ErrBattleEnded) {
		t.Fatal("failed execution resumed", err)
	}
	e.Close()
	freshEngine := engineStart(t, c, engineStore(t, us))
	r2 := engineSubmit(t, freshEngine, p)
	out, err := engineWait(t, r2)
	if err != nil || calls.Load() != 5 {
		t.Fatal(err, calls.Load())
	}
	if len(out) != 2 || out[1].Unit.HP != 16 || len(out[1].Facts) != 1 {
		t.Fatal(out)
	}
	out[1].Facts[0].Amount = 999
	out[0].Unit.ID = 123
	fresh, err := engineWait(t, r2)
	again, err2 := engineWait(t, r2)
	if err != nil || err2 != nil || fresh[0].Unit.ID != 1 || fresh[1].Facts[0].Amount != 4 || !reflect.DeepEqual(fresh, again) || calls.Load() != 5 {
		t.Fatal(fresh, again, err, err2, calls.Load())
	}
}

func TestEngineRejectsInvalidProposalsWithoutRetryOrPublication(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*Hit)
	}{
		{"negative", func(h *Hit) { h.Damage = -1 }}, {"overflow", func(h *Hit) { h.Damage = math.MaxInt64 }}, {"plan", func(h *Hit) { h.Key.Plan = "alien" }}, {"round", func(h *Hit) { h.Key.Round++ }}, {"phase", func(h *Hit) { h.Key.Phase = Siege }}, {"line", func(h *Hit) { h.Key.Line++ }}, {"swapped", func(h *Hit) { h.Source, h.Target = h.Target, h.Source }}, {"panic", func(*Hit) { panic("broken callback") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			us, p := enginePair()
			s := engineStore(t, us)
			var calls atomic.Int32
			c := engineConfig(func(ctx context.Context, q Task) (Hit, error) {
				calls.Add(1)
				h, err := DefaultCompute(ctx, q)
				tc.edit(&h)
				return h, err
			})
			e := engineStart(t, c, s)
			if _, err := engineWait(t, engineSubmit(t, e, p)); err == nil {
				t.Fatal("invalid proposal accepted")
			}
			if rows, ok := s.Results(p.ID); len(rows) != 0 || ok || calls.Load() != 1 {
				t.Fatal(rows, ok, calls.Load())
			}
		})
	}
}

func TestEngineSkipsCallbacksForDeadEndpoints(t *testing.T) {
	us, p := enginePair()
	us[0].Power = 20
	us[1].HP = 1
	p.Orders = []Order{{Line: 1, Phase: Intercept, Slot: 1, Source: 1, Target: 2}, {Line: 2, Phase: Clash, Slot: 1, Source: 2, Target: 1}, {Line: 3, Phase: Clash, Slot: 2, Source: 1, Target: 2}}
	var calls atomic.Int32
	c := engineConfig(func(ctx context.Context, q Task) (Hit, error) {
		calls.Add(1)
		if q.Source.HP == 0 || q.Target.HP == 0 {
			return Hit{}, errors.New("dead task reached callback")
		}
		return DefaultCompute(ctx, q)
	})
	s := engineStore(t, us)
	e := engineStart(t, c, s)
	out, err := engineWait(t, engineSubmit(t, e, p))
	if err != nil || calls.Load() != 1 || out[1].Unit.HP != 0 || out[0].Unit.HP != 20 {
		t.Fatal(out, err, calls.Load())
	}
}
