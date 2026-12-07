//go:build jolt && cgo

package jolt

import (
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
)

const tick = float32(1.0 / 60)

func newTestWorld(t *testing.T, cfg Config) *World {
	t.Helper()
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	return w
}

func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func position(t *testing.T, w *World, id uint64) Vec3 {
	t.Helper()
	p, err := w.Pose(id)
	requireOK(t, err)
	return p.Position
}

func touching(t *testing.T, w *World, a, b uint64) bool {
	t.Helper()
	c, err := w.InContact(a, b)
	requireOK(t, err)
	return c
}

func near(t *testing.T, x, want, tolerance float32) {
	t.Helper()
	if !(math.Abs(float64(x-want)) <= float64(tolerance)) {
		t.Fatalf("got %g, expected %g ± %g", x, want, tolerance)
	}
}

func TestSDKFloorAndManifold(t *testing.T) {
	for _, workers := range []int{0, 2} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			w := newTestWorld(t, Config{Gravity: Vec3{0, -9.81, 0}, Workers: workers})
			const ball = ^uint64(0)
			requireOK(t, w.Add(Body{ID: 0, Shape: Box, Size: Vec3{4, 0.2, 4}, Pose: Pose{Position: Vec3{0, -0.2, 0}}}))
			requireOK(t, w.Add(Body{ID: ball, Motion: Dynamic, Shape: Sphere, Size: Vec3{0.5}, Pose: Pose{Position: Vec3{0, 3, 0}}}))
			if touching(t, w, ball, 0) {
				t.Fatal("contact before simulation")
			}
			for i := 0; i < 12; i++ {
				requireOK(t, w.Step(tick))
			}
			if y := position(t, w, ball)[1]; !(y < 2.9 && y > 2.6) || touching(t, w, 0, ball) {
				t.Fatalf("bad free fall: y=%g", y)
			}
			for i := 12; i < 180; i++ {
				requireOK(t, w.Step(tick))
			}
			y := position(t, w, ball)[1]
			near(t, y, 0.5, 0.025)
			if !touching(t, w, 0, ball) || !touching(t, w, ball, 0) || touching(t, w, ball, ball) {
				t.Fatal("incorrect resting SDK pair cache")
			}
			t.Logf("after 3 s: sphere center y=%.5f m, floor contact=true", y)
		})
	}
}

func TestSDKKinematicNarrowPhase(t *testing.T) {
	w := newTestWorld(t, Config{})
	requireOK(t, w.Add(Body{ID: 1, Shape: Sphere, Size: Vec3{0.5}}))
	p := Pose{Position: Vec3{0.8, 0.8, 0}}
	requireOK(t, w.Add(Body{ID: 2, Motion: Kinematic, Shape: Sphere, Size: Vec3{0.5}, Pose: p}))
	requireOK(t, w.Step(tick))
	if touching(t, w, 1, 2) {
		t.Fatal("separated spheres with overlapping AABBs are not a contact")
	}
	goal := Pose{Position: Vec3{0.6, 0.6, 0}, Rotation: Quat{0, 0, 0, 7}}
	requireOK(t, w.MoveKinematic(2, goal, tick))
	near(t, position(t, w, 2)[0], 0.8, 1e-5) // submitting must not teleport
	requireOK(t, w.Step(tick))
	near(t, position(t, w, 2)[0], 0.6, 1e-4)
	requireOK(t, w.MoveKinematic(2, goal, tick))
	requireOK(t, w.Step(tick))
	if !touching(t, w, 1, 2) {
		t.Fatal("missing static/kinematic manifold")
	}
	requireOK(t, w.MoveKinematic(2, p, tick))
	requireOK(t, w.Step(tick))
	requireOK(t, w.MoveKinematic(2, p, tick))
	requireOK(t, w.Step(tick))
	if touching(t, w, 1, 2) {
		t.Fatal("stale contact after separation")
	}
}

func TestSDKPointAnchors(t *testing.T) {
	w := newTestWorld(t, Config{Gravity: Vec3{0, -9.81, 0}})
	requireOK(t, w.Add(Body{ID: 1, Shape: Sphere, Size: Vec3{0.1}, Pose: Pose{Position: Vec3{0, 2, 0}}}))
	requireOK(t, w.Add(Body{ID: 2, Motion: Dynamic, Shape: Sphere, Size: Vec3{0.1}, Pose: Pose{Position: Vec3{0, 1, 0}}}))
	requireOK(t, w.PointConstraint(1, 2, Vec3{0, 1.5, 0}))
	// Static body's local X points along world +Y. The initially misaligned
	// endpoints must converge, not just be pinned at their initial separation.
	requireOK(t, w.Add(Body{ID: 3, Shape: Box, Size: Vec3{0.1, 0.1, 0.1}, Pose: Pose{Position: Vec3{2, 2, 0}, Rotation: Quat{0, 0, 1, 1}}}))
	requireOK(t, w.Add(Body{ID: 4, Motion: Dynamic, Shape: Capsule, Size: Vec3{0.1, 0.2}, Pose: Pose{Position: Vec3{2, 1.7, 0}}}))
	requireOK(t, w.PointConstraintLocal(3, 4, Vec3{-0.8, 0, 0}, Vec3{0, 0.4, 0}))
	for i := 0; i < 120; i++ {
		requireOK(t, w.Step(tick))
	}
	near(t, position(t, w, 2)[1], 1, 0.015)
	p := position(t, w, 4)
	near(t, p[0], 2, 0.015)
	near(t, p[1], 0.8, 0.015)
	t.Logf("world-anchor sphere y=%.5f m, rotated local-anchor capsule y=%.5f m", position(t, w, 2)[1], p[1])
}

func TestSDKWorldForceAndPillar(t *testing.T) {
	w := newTestWorld(t, Config{Workers: 1})
	requireOK(t, w.Add(Body{ID: 11, Shape: Box, Size: Vec3{0.25, 2, 2}, Pose: Pose{Position: Vec3{2, 0, 0}}}))
	requireOK(t, w.Add(Body{ID: 12, Motion: Dynamic, Shape: Capsule, Mass: 2, Size: Vec3{0.2, 0.3}, Pose: Pose{Rotation: Quat{0, 0, 1, 1}}}))
	// F=40 N on 2 kg for 0.1 s. Two submissions accumulate. With no second
	// submission, next displacement is almost unchanged (ordinary SDK damping).
	for i := 0; i < 2; i++ {
		requireOK(t, w.AddForce(12, Vec3{20, 0, 0}))
	}
	requireOK(t, w.Step(0.1))
	x1 := position(t, w, 12)[0]
	near(t, x1, 0.2, 0.005)
	requireOK(t, w.Step(0.1))
	near(t, position(t, w, 12)[0]-x1, x1, 0.005)
	for i := 0; i < 120; i++ {
		requireOK(t, w.AddForce(12, Vec3{40, 0, 0}))
		requireOK(t, w.Step(tick))
	}
	p := position(t, w, 12)
	near(t, p[0], 1.25, 0.04) // left face = 1.75, rotated half-length = 0.5
	near(t, p[1], 0, 0.04)
	if !touching(t, w, 11, 12) {
		t.Fatal("force-driven capsule must be stopped by pillar")
	}
	t.Logf("first displacement %.5f m; capsule held at x=%.5f m, pillar contact=true", x1, p[0])
}

func TestSDKConstrainedLinkAgainstPillar(t *testing.T) {
	// A matched free-space control distinguishes obstruction from a joint that
	// simply refuses to swing. The link remains attached in both scenes.
	for _, pillar := range []bool{false, true} {
		w := newTestWorld(t, Config{Gravity: Vec3{0, -9.81, 0}, MaxBodies: 3})
		requireOK(t, w.Add(Body{ID: 1, Motion: Kinematic, Shape: Sphere, Size: Vec3{0.02}, Pose: Pose{Position: Vec3{0, 1.1, 0}}}))
		requireOK(t, w.Add(Body{ID: 2, Motion: Dynamic, Shape: Capsule, Size: Vec3{0.1, 0.45}, Mass: 1, Pose: Pose{Position: Vec3{0, 0.5, 0}}}))
		requireOK(t, w.PointConstraintLocal(1, 2, Vec3{}, Vec3{0, 0.6, 0}))
		if pillar {
			requireOK(t, w.Add(Body{ID: 3, Shape: Box, Size: Vec3{0.12, 2, 2}, Pose: Pose{Position: Vec3{0.52, 1, 0}}}))
		}
		var maxX float32
		var contacts int
		for i := 0; i < 240; i++ {
			requireOK(t, w.AddForce(2, Vec3{20, 0, 0}))
			requireOK(t, w.Step(tick))
			p, err := w.Pose(2)
			requireOK(t, err)
			maxX = max(maxX, p.Position[0])
			if pillar && touching(t, w, 3, 2) {
				contacts++
			}
			q := p.Rotation
			// Position + rot*(0,0.6,0) must still meet the kinematic anchor.
			near(t, p.Position[0]+1.2*(q[0]*q[1]-q[2]*q[3]), 0, 0.02)
			near(t, p.Position[1]+0.6*(1-2*(q[0]*q[0]+q[2]*q[2])), 1.1, 0.02)
		}
		if (!pillar && maxX < 0.5) || (pillar && (maxX > 0.35 || contacts == 0)) {
			t.Fatalf("pillar=%v: max link x=%g, contact ticks=%d", pillar, maxX, contacts)
		}
		t.Logf("pillar=%v: max link x=%.5f m, contact ticks=%d/240", pillar, maxX, contacts)
		w.Close()
	}
}

func TestSDKValidationCapacityAndClose(t *testing.T) {
	for _, cfg := range []Config{{MaxBodies: -1}, {MaxBodies: 4097}, {Workers: 9}, {Workers: -1}, {Gravity: Vec3{float32(math.NaN())}}} {
		if w, err := New(cfg); err == nil {
			w.Close()
			t.Fatalf("accepted config %+v", cfg)
		}
	}
	w := newTestWorld(t, Config{MaxBodies: 2})
	b := Body{ID: 1, Motion: Dynamic, Shape: Sphere, Size: Vec3{0.2}}
	invalid := b
	invalid.Size = Vec3{}
	if w.Add(invalid) == nil {
		t.Fatal("zero radius accepted")
	}
	requireOK(t, w.Add(b)) // failed add did not consume ID
	if w.Add(b) == nil {
		t.Fatal("duplicate accepted")
	}
	b.ID, b.Motion, b.Pose.Position = 2, Kinematic, Vec3{0, 1, 0}
	requireOK(t, w.Add(b))
	if err := w.Add(Body{ID: 3}); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	for _, err := range []error{w.AddForce(2, Vec3{}), w.AddForce(1, Vec3{float32(math.Inf(1))}), w.MoveKinematic(1, Pose{}, tick), w.PointConstraint(1, 1, Vec3{}), w.PointConstraintLocal(1, 2, Vec3{}, Vec3{float32(math.NaN())}), w.Step(0)} {
		if err == nil {
			t.Fatal("invalid command accepted")
		}
	}
	if err := w.AddForce(9, Vec3{}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := w.InContact(1, 9); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for i := 0; i < 8; i++ {
		requireOK(t, w.PointConstraintLocal(2, 1, Vec3{}, Vec3{}))
	}
	if err := w.PointConstraint(1, 2, Vec3{}); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	alias := *w
	w.Close()
	alias.Close()
	if _, err := alias.Pose(1); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
	if err := w.AddForce(1, Vec3{}); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestSDKDenseSceneReportsSolverCapacity(t *testing.T) {
	w := newTestWorld(t, Config{MaxBodies: 64})
	for i := 0; i < 64; i++ {
		requireOK(t, w.Add(Body{ID: uint64(i), Motion: Dynamic, Shape: Sphere, Size: Vec3{0.5}, Pose: Pose{Position: Vec3{float32(i) * 0.001, 0, 0}}}))
	}
	if err := w.Step(tick); !errors.Is(err, ErrCapacity) {
		t.Fatalf("crowded step: %v", err)
	} else {
		t.Log(err)
	}
}

func TestSDKParallelWorldIsolation(t *testing.T) {
	// Open, step and close concurrently, reusing identical application IDs.
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			for k := 0; k < 4; k++ {
				w, err := New(Config{Gravity: Vec3{0, float32(i + 1), 0}, Workers: i % 2, MaxBodies: 1})
				if err != nil {
					t.Error(err)
					return
				}
				if err = w.Add(Body{Motion: Dynamic, Shape: Sphere, Size: Vec3{0.1}}); err == nil {
					err = w.Step(0.1)
				}
				p, perr := w.Pose(0)
				w.Close()
				if err != nil || perr != nil || math.Abs(float64(p.Position[1]-float32(i+1)*0.01)) > 0.001 {
					t.Errorf("world %d: pose=%v err=%v/%v", i, p, err, perr)
					return
				}
			}
		}(i)
	}
	close(start)
	wg.Wait()
}

func TestSDKCloseSerializesWithCalls(t *testing.T) {
	w := newTestWorld(t, Config{MaxBodies: 1, Workers: 1})
	requireOK(t, w.Add(Body{Motion: Dynamic, Shape: Sphere, Size: Vec3{0.2}}))
	var wg sync.WaitGroup
	start := make(chan struct{})
	entered := make(chan struct{}, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(alias World) {
			defer wg.Done()
			<-start
			for j := 0; j < 40; j++ {
				err := alias.Step(tick)
				if j == 0 {
					entered <- struct{}{}
				}
				if errors.Is(err, ErrClosed) {
					return
				}
				if err != nil {
					t.Error(err)
					return
				}
			}
		}(*w)
	}
	close(start)
	<-entered
	w.Close()
	wg.Wait()
	if err := w.Step(tick); !errors.Is(err, ErrClosed) {
		t.Fatal(err)
	}
}

func TestSDKProcessBudgetReleased(t *testing.T) {
	for _, tc := range []struct{ workers, limit int }{{8, 8}, {0, 64}} {
		var worlds []*World
		for i := 0; i < tc.limit; i++ {
			worlds = append(worlds, newTestWorld(t, Config{MaxBodies: 1, Workers: tc.workers}))
		}
		if w, err := New(Config{MaxBodies: 1, Workers: tc.workers}); !errors.Is(err, ErrCapacity) {
			if w != nil {
				w.Close()
			}
			t.Fatalf("budget did not reject: %v", err)
		}
		worlds[0].Close()
		replacement := newTestWorld(t, Config{MaxBodies: 1, Workers: tc.workers})
		for _, w := range worlds {
			w.Close()
		}
		replacement.Close()
	}
}
