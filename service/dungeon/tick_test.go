package dungeon

import (
	"errors"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

func TestCommandsContactAndSnapshotOwnership(t *testing.T) {
	cfg := DefaultConfig()
	cfg.TickInterval = 20 * time.Millisecond
	cfg.Workers = 0
	p := new(probe)
	m := managerFor(t, cfg, func(c jolt.Config) (world, error) {
		if c.Workers != 0 || c.MaxBodies != cfg.MaxBodies || c.Gravity != cfg.Gravity {
			t.Fatal(c)
		}
		return p, nil
	})
	s := scene("party")
	r := create(t, m, s)
	pair := s.ContactPairs[0]
	s.ContactPairs[0] = Pair{}
	s.Members[0] = 999
	s.Bodies[0].ID = 99
	if !slices.Equal(p.events, []string{"add", "add", "point", "pose", "pose"}) {
		t.Fatal(p.events)
	}
	p.events = nil
	var retained Frame
	target := jolt.Pose{Position: jolt.Vec3{10, 0, 0}}
	f, err := m.Tick(r, Hooks{
		Before: func(i TickInfo, prev Frame) ([]Drive, error) {
			if i.Ref != r || i.Tick != 1 || i.DT != .02 || prev.Tick != 0 || len(prev.Contacts) != 0 {
				t.Fatal(i, prev)
			}
			prev.Members[0] = 0
			delete(prev.Poses, 1)
			return []Drive{{1, target}}, p.event("before")
		},
		Forces: func(i TickInfo, prev Frame) ([]Force, error) {
			if _, ok := prev.Poses[1]; !ok || prev.Members[0] != 11 {
				t.Fatal(prev)
			}
			return []Force{{ID: 2, F: jolt.Vec3{0, 1, 0}}}, p.event("forces")
		},
		After: func(next Frame) error {
			retained = next
			delete(next.Poses, 1)
			next.Members[0] = 0
			next.Contacts[pair] = false
			return p.event("after")
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"before", "forces", "move", "force", "step", "pose", "pose", "contact", "after"}; !slices.Equal(p.events, want) {
		t.Fatalf("order: %v", p.events)
	}
	if p.moveDT != p.stepDT || p.stepDT != .02 {
		t.Fatal(p.moveDT, p.stepDT)
	}
	verify := func(f Frame) {
		t.Helper()
		if f.Ref != r || f.Tick != 1 || len(f.Poses) != 2 || f.Poses[1] == target || !f.Contacts[pair] || len(f.Contacts) != 1 || f.Members[0] != 11 {
			t.Fatal(f)
		}
	}
	verify(f)
	retained.Contacts[pair] = false
	f.Poses[1] = target
	f.Members[0] = 0
	delete(f.Contacts, pair)
	latest, err := m.Snapshot(r)
	if err != nil {
		t.Fatal(err)
	}
	verify(latest)
	delete(latest.Poses, 2)
	latest, err = m.Snapshot(r)
	if err != nil {
		t.Fatal(err)
	}
	verify(latest)
}

func TestFailedTickIsNeverPublishedOrReplayed(t *testing.T) {
	for _, stage := range []string{"before", "forces", "move", "force", "step", "pose", "contact", "after", "panic"} {
		t.Run(stage, func(t *testing.T) {
			p := new(probe)
			m := managerFor(t, DefaultConfig(), func(jolt.Config) (world, error) { return p, nil })
			r := create(t, m, scene("x"))
			if _, err := m.Tick(r, Hooks{}); err != nil {
				t.Fatal(err)
			}
			p.fail = stage
			hooks := Hooks{Before: func(TickInfo, Frame) ([]Drive, error) { return []Drive{{ID: 1}}, p.event("before") }, Forces: func(TickInfo, Frame) ([]Force, error) { return []Force{{ID: 2}}, p.event("forces") }, After: func(Frame) error {
				if stage == "panic" {
					panic("uncaught")
				}
				return p.event("after")
			}}
			if f, err := m.Tick(r, hooks); !errors.Is(err, ErrStopped) || stage != "panic" && !errors.Is(err, errInjected) || f.Ref != (Ref{}) {
				t.Fatal(f, err)
			}
			count := len(p.events)
			f, err := m.Snapshot(r)
			if !errors.Is(err, ErrStopped) || f.Tick != 1 || !f.Contacts[Pair{2, 1}] {
				t.Fatal(f, err)
			}
			if _, err := m.Tick(r, hooks); !errors.Is(err, ErrStopped) || len(p.events) != count || p.closes != 1 {
				t.Fatal(err, p.events)
			}
			if _, err := m.CreateDungeon(scene("x")); !errors.Is(err, ErrExists) {
				t.Fatal(err)
			}
			if err := m.Destroy(r); err != nil || p.closes != 1 {
				t.Fatal(err, p.closes)
			}
		})
	}
}

func TestInvalidCommandsDoNotPartiallyApply(t *testing.T) {
	for _, tc := range []struct {
		name   string
		moves  []Drive
		forces []Force
	}{
		{"wrong motion", []Drive{{ID: 2}}, nil}, {"repeat drive", []Drive{{ID: 1}, {ID: 1}}, nil}, {"wrong id", []Drive{{ID: 99}}, nil},
		{"bad rotation", []Drive{{ID: 1, Target: jolt.Pose{Rotation: jolt.Quat{0, 0, 0, float32(math.NaN())}}}}, nil},
		{"force on kinematic", []Drive{{ID: 1}}, []Force{{ID: 1}}}, {"repeat force", []Drive{{ID: 1}}, []Force{{ID: 2}, {ID: 2}}},
		{"unbounded force", []Drive{{ID: 1}}, []Force{{ID: 2, F: jolt.Vec3{float32(math.Inf(1)), 0, 0}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := new(probe)
			m := managerFor(t, DefaultConfig(), func(jolt.Config) (world, error) { return p, nil })
			r := create(t, m, scene("x"))
			p.events = nil
			_, err := m.Tick(r, Hooks{Before: func(TickInfo, Frame) ([]Drive, error) { return tc.moves, nil }, Forces: func(TickInfo, Frame) ([]Force, error) { return tc.forces, nil }})
			if !errors.Is(err, ErrInvalid) || !errors.Is(err, ErrStopped) || !slices.Equal(p.events, []string{"close"}) {
				t.Fatal(err, p.events)
			}
		})
	}
}

func TestShutdownWaitsForConstructionAndOtherShutdowns(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	p := new(probe)
	m := managerFor(t, DefaultConfig(), func(jolt.Config) (world, error) { close(entered); <-release; return p, nil })
	created := make(chan error, 1)
	go func() { _, err := m.CreateDungeon(scene("x")); created <- err }()
	<-entered
	const n = 8
	done := make(chan struct{}, n)
	for range n {
		go func() { m.Shutdown(); done <- struct{}{} }()
	}
	// 直到准入门关闭才检查 drain；不靠固定睡眠猜测 Shutdown 是否已开始。
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, err := m.Snapshot(Ref{})
		if errors.Is(err, ErrClosed) {
			break
		}
		if time.Now().After(deadline) {
			close(release)
			t.Fatal("admission still open")
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case <-done:
		close(release)
		t.Fatal("shutdown returned during construction")
	default:
	}
	close(release)
	if err := <-created; err != nil {
		t.Fatal(err)
	}
	for range n {
		<-done
	}
	if p.closes != 1 {
		t.Fatal(p.closes)
	}
}
