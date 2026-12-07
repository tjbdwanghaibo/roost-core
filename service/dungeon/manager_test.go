package dungeon

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

// probe 只记录服务调用和注入故障，不实现物理；不会编进生产包。
type probe struct {
	events         []string
	poses          map[uint64]jolt.Pose
	fail           string
	stepDT, moveDT float32
	closes         int
}

var errInjected = errors.New("injected failure")

func (p *probe) event(name string) error {
	p.events = append(p.events, name)
	if p.fail == name {
		return errInjected
	}
	return nil
}
func (p *probe) Add(b jolt.Body) error {
	if p.poses == nil {
		p.poses = make(map[uint64]jolt.Pose)
	}
	p.poses[b.ID] = b.Pose
	return p.event("add")
}
func (p *probe) PointConstraint(a, b uint64, _ jolt.Vec3) error {
	if _, ok := p.poses[a]; !ok {
		return errors.New("point before body A")
	}
	if _, ok := p.poses[b]; !ok {
		return errors.New("point before body B")
	}
	return p.event("point")
}
func (p *probe) MoveKinematic(_ uint64, _ jolt.Pose, dt float32) error {
	p.moveDT = dt
	return p.event("move")
}
func (p *probe) AddForce(_ uint64, _ jolt.Vec3) error { return p.event("force") }
func (p *probe) Step(dt float32) error                { p.stepDT = dt; return p.event("step") }
func (p *probe) Pose(id uint64) (jolt.Pose, error)    { return p.poses[id], p.event("pose") }
func (p *probe) InContact(a, b uint64) (bool, error)  { return a == 2 && b == 1, p.event("contact") }
func (p *probe) Close()                               { p.closes++; _ = p.event("close") }

func managerFor(t *testing.T, c Config, open openWorld) *Manager {
	t.Helper()
	m, err := newManager(c, open)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Shutdown)
	return m
}
func withProbe(t *testing.T, c Config) *Manager {
	t.Helper()
	return managerFor(t, c, func(jolt.Config) (world, error) { return &probe{}, nil })
}
func create(t *testing.T, m *Manager, s Spec) Ref {
	t.Helper()
	r, err := m.CreateDungeon(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func scene(id string) Spec {
	return Spec{ID: id, Members: []int64{11, 12, 13, 14, 15}, Bodies: []jolt.Body{
		{ID: 1, Motion: jolt.Kinematic, Shape: jolt.Box, Size: jolt.Vec3{.5, 2, .5}},
		{ID: 2, Motion: jolt.Dynamic, Shape: jolt.Sphere, Size: jolt.Vec3{.25, 0, 0}, Pose: jolt.Pose{Position: jolt.Vec3{3, 0, 0}}},
	}, Points: []Point{{A: 1, B: 2}}, ContactPairs: []Pair{{A: 2, B: 1}}}
}

func TestConfigAndSpecLimits(t *testing.T) {
	for _, set := range []func(*Config){
		func(c *Config) { c.MaxInstances = 65 }, func(c *Config) { c.MaxBodies = 4097 }, func(c *Config) { c.MaxMembers = 0 },
		func(c *Config) { c.Workers = 9 }, func(c *Config) { c.TickInterval = time.Microsecond - 1 }, func(c *Config) { c.TickInterval = 250*time.Millisecond + 1 },
		func(c *Config) { c.Gravity[1] = float32(math.NaN()) }, func(c *Config) { c.Gravity[0] = 1e7 },
	} {
		cfg := DefaultConfig()
		set(&cfg)
		if _, err := New(cfg); !errors.Is(err, ErrInvalid) {
			t.Fatal(cfg, err)
		}
	}
	cfg := DefaultConfig()
	cfg.MaxInstances = 1
	cfg.MaxMembers = 5
	cfg.MaxBodies = 2
	cfg.Workers = 0
	m := withProbe(t, cfg)
	for _, tc := range []struct {
		s    Spec
		want error
	}{
		{Spec{}, ErrInvalid}, {Spec{ID: strings.Repeat("x", 129)}, ErrInvalid},
		{Spec{ID: "x", Members: []int64{1, 1}}, ErrInvalid}, {Spec{ID: "x", Members: []int64{0}}, ErrInvalid},
		{Spec{ID: "x", Members: []int64{1, 2, 3, 4, 5, 6}}, ErrCapacity}, {Spec{ID: "x", Bodies: make([]jolt.Body, 3)}, ErrCapacity},
		{Spec{ID: "x", Bodies: make([]jolt.Body, 2)}, ErrInvalid}, {Spec{ID: "x", Points: make([]Point, 9)}, ErrCapacity},
		{Spec{ID: "x", ContactPairs: make([]Pair, 9)}, ErrCapacity}, {Spec{ID: "x", ContactPairs: []Pair{{1, 2}}}, ErrInvalid},
		{Spec{ID: "x", Points: []Point{{A: 3, B: 4}}}, ErrInvalid},
	} {
		if _, err := m.CreateDungeon(tc.s); !errors.Is(err, tc.want) {
			t.Fatalf("spec=%+v: %v", tc.s, err)
		}
	}
	s := scene("party")
	s.ContactPairs = append(s.ContactPairs, Pair{1, 2})
	if _, err := m.CreateDungeon(s); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	r := create(t, m, scene("party"))
	if _, err := m.CreateDungeon(scene("party")); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if _, err := m.CreateDungeon(Spec{ID: "overflow"}); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	if err := m.Destroy(r); err != nil {
		t.Fatal(err)
	}
	cfg.MaxMembers = 6
	m2 := withProbe(t, cfg)
	s = scene("party")
	s.Members = append(s.Members, 16)
	create(t, m2, s)
}

func TestBuildFailureReleasesSlotAndWorld(t *testing.T) {
	for _, stage := range []string{"open", "add", "point", "pose"} {
		t.Run(stage, func(t *testing.T) {
			p := &probe{fail: stage}
			calls := 0
			m := managerFor(t, DefaultConfig(), func(jolt.Config) (world, error) {
				calls++
				if calls == 1 {
					if stage == "open" {
						return nil, errInjected
					}
					return p, nil
				}
				return &probe{}, nil
			})
			if r, err := m.CreateDungeon(scene("x")); r != (Ref{}) || !errors.Is(err, errInjected) {
				t.Fatal(r, err)
			}
			if p.closes != 0 && stage == "open" || p.closes != 1 && stage != "open" {
				t.Fatalf("close count: %d", p.closes)
			}
			create(t, m, scene("x"))
		})
	}
}

func TestGenerationAndConcurrentAdmission(t *testing.T) {
	cfg := DefaultConfig()
	cfg.MaxInstances = 2
	var allocated atomic.Int32
	m := managerFor(t, cfg, func(jolt.Config) (world, error) { allocated.Add(1); return &probe{}, nil })
	start := make(chan struct{})
	results := make(chan struct {
		ref Ref
		err error
	}, 64)
	for range cap(results) {
		go func() {
			<-start
			r, err := m.CreateDungeon(Spec{ID: "same"})
			results <- struct {
				ref Ref
				err error
			}{r, err}
		}()
	}
	close(start)
	var first Ref
	success := 0
	for range cap(results) {
		x := <-results
		if x.err == nil {
			success++
			first = x.ref
		} else if !errors.Is(x.err, ErrExists) {
			t.Fatal(x.err)
		}
	}
	if allocated.Load() != 1 || success != 1 {
		t.Fatal(allocated.Load(), success)
	}
	m2 := withProbe(t, cfg)
	cross := create(t, m2, Spec{ID: "same"})
	if err := m.Destroy(cross); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := m.Destroy(first); err != nil {
		t.Fatal(err)
	}
	if err := m.Destroy(first); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	next := create(t, m, Spec{ID: "same"})
	if next.Generation <= first.Generation {
		t.Fatal(first, next)
	}
	if _, err := m.Tick(first, Hooks{}); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if _, err := m.Snapshot(first); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := m.Destroy(first); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			_, err := m.CreateDungeon(Spec{ID: "unique-" + strconv.Itoa(i)})
			if err == nil {
				wins.Add(1)
			} else if !errors.Is(err, ErrCapacity) {
				t.Errorf("admission: %v", err)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 || allocated.Load() != 3 {
		t.Fatal(wins.Load(), allocated.Load())
	}
}

func TestConcurrentTicksAreOrdered(t *testing.T) {
	m := withProbe(t, DefaultConfig())
	r := create(t, m, scene("x"))
	var wg sync.WaitGroup
	var ticks []uint64 // 刻意不另加锁；必须由实例锁保护，-race 验证。
	for range 100 {
		wg.Go(func() {
			_, err := m.Tick(r, Hooks{After: func(f Frame) error { ticks = append(ticks, f.Tick); return nil }})
			if err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(ticks) != 100 {
		t.Fatal(len(ticks))
	}
	for i, tick := range ticks {
		if tick != uint64(i+1) {
			t.Fatal(ticks)
		}
	}
}

func TestIsolationDestroyAndShutdown(t *testing.T) {
	m := withProbe(t, DefaultConfig())
	a := create(t, m, scene("a"))
	b := create(t, m, scene("b"))
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	finished := make(chan error, 1)
	go func() {
		_, err := m.Tick(a, Hooks{After: func(Frame) error { close(entered); <-release; return nil }})
		finished <- err
	}()
	<-entered
	destroyed := make(chan error, 1)
	go func() { destroyed <- m.Destroy(a) }()
	other := make(chan error, 1)
	go func() {
		f, err := m.Tick(b, Hooks{})
		if err == nil && f.Tick != 1 {
			err = fmt.Errorf("other tick: %d", f.Tick)
		}
		other <- err
	}()
	select {
	case err := <-other:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked other world")
	}
	select {
	case err := <-destroyed:
		t.Fatal("destroy returned during callback", err)
	default:
	}
	unblock()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if err := <-destroyed; err != nil {
		t.Fatal(err)
	}
	if _, err := m.Snapshot(a); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	f, err := m.Snapshot(b)
	if err != nil || f.Tick != 1 || !slices.Equal(f.Members, scene("b").Members) {
		t.Fatal(f, err)
	}
	m.Shutdown()
	m.Shutdown()
	if _, err := m.CreateDungeon(Spec{ID: "never"}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if err := m.Destroy(b); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}
