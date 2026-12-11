//go:build navintegration

package fpsroom

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"runtime"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

// Actual fpsroom simulation, no sockets/Unity rendering. Repeatedly edit lower-floor geometry. Never wait inside a room hook.
func TestNavigationRebakeAlongside60HzOwner(t *testing.T) {
	f, e := os.Open("../../tools/unitynav/verification~/samples/rebake-geometry.navsource.json")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	src, e := navbake.Read(f)
	if e != nil {
		t.Fatal(e)
	}
	backend := navbake.Backend{Executable: os.Getenv("ROOST_NAVBAKE")}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	initial, e := backend.Full(ctx, src)
	if e != nil {
		t.Fatal(e)
	}
	m, e := navmanager.New(nil, navmanager.Options{InitialBake: initial, QueryWorkers: 4, QueryQueue: 128, BuildWorkers: 1})
	if e != nil {
		t.Fatal(e)
	}
	defer m.Close()
	defer cancel()
	wall, ok := src.Object("fixture-wall")
	if !ok {
		t.Fatal("wall missing")
	}
	const steps = 240
	type Sample struct {
		Tick         uint64  `json:"tick"`
		Revision     uint64  `json:"revision"`
		OwnerMS      float64 `json:"ownerMs"`
		SameSnapshot bool    `json:"sameTickSnapshot"`
		InBake       bool    `json:"buildingAtTickEntry"`
	}
	type trial struct {
		Ticks, QueryWorkers, MaxQueriesInFlight, GoMaxProcs                                               int
		Accepted, Completed, Stale, PendingAtStop, QueueFull, Rebuilds, TicksDuringBuild, OwnerOverBudget int
		OwnerP99MS, OwnerMaxMS                                                                            float64
		Builds                                                                                            []navbake.Stats
		Samples                                                                                           []Sample
	}
	rep := trial{Ticks: steps, QueryWorkers: 4, MaxQueriesInFlight: 100, GoMaxProcs: runtime.GOMAXPROCS(0)}
	var slots [100]navmanager.Ticket[navmanager.RouteResult]
	var bake <-chan navmanager.BuildResult
	var working atomic.Bool
	var prev *navmanager.Snapshot
	var cur Sample
	asMS := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	var work []float64
	cfg := Config{Scenario: fpsarena.Scenario{Players: 2}, Tokens: map[string]uint64{"test-seat": 1}, Navigation: &NavigationHooks{Manager: m, Before: func(tick uint64, _ *fpsarena.World, s *navmanager.Snapshot) {
		prev = s
		cur = Sample{Tick: tick, Revision: s.Revision(), InBake: working.Load()}
		if cur.InBake {
			rep.TicksDuringBuild++
		}
		if bake != nil {
			select {
			case r := <-bake:
				if r.Err != nil {
					t.Fatal(r.Err)
				}
				rep.Rebuilds++
				rep.Builds = append(rep.Builds, r.Published.Bake().Stats())
				bake = nil
			default:
			}
		}
		if tick%20 == 3 && tick < steps-12 && bake == nil {
			change, e := func() (navbake.Change, error) {
				b := s.Bake().Source()
				if _, yes := b.Object(wall.ID); yes {
					return b.Change(wall.ID, nil)
				}
				return b.Change(wall.ID, &wall)
			}()
			if e != nil {
				t.Fatal(e)
			}
			task, e := m.TryRebuild(ctx, s, func(c context.Context, base *navmanager.Snapshot) (navmanager.Candidate, error) {
				working.Store(true)
				defer working.Store(false)
				state, e := backend.Update(c, base.Bake(), change)
				return navmanager.Candidate{Bake: state}, e
			})
			if e != nil {
				t.Fatal(e)
			}
			bake = task.Done
		}
		for i := range slots {
			q := slots[i]
			if q.Done != nil {
				select {
				case r := <-q.Done:
					rep.Completed++
					if !r.Matches(s, q.RequestID) {
						rep.Stale++
					}
					want := i%2 == 1 || r.Snapshot.Revision()%2 == 0
					if want && r.Err != nil || !want && !errors.Is(r.Err, navasset.ErrNoPath) {
						t.Fatalf("wrong pinned route on rev %d: %v", r.Snapshot.Revision(), r.Err)
					}
					slots[i] = navmanager.Ticket[navmanager.RouteResult]{}
				default:
					continue
				}
			}
			if tick == steps {
				continue
			}
			y := float64(i%2) * 4
			a, b := navasset.Vec3{X: -8, Y: y}, navasset.Vec3{X: 8, Y: y}
			next, e := m.TryRoute(ctx, s, a, b, .5)
			if errors.Is(e, navmanager.ErrBusy) {
				rep.QueueFull++
				continue
			}
			if e != nil {
				t.Fatal(e)
			}
			slots[i] = next
			rep.Accepted++
		}
	}, After: func(s fpsarena.Snapshot, mapAtTick *navmanager.Snapshot) {
		cur.SameSnapshot = prev == mapAtTick
		if !cur.SameSnapshot || cur.Tick != s.Tick {
			t.Fatal("map changed mid tick")
		}
	}}, Telemetry: &Telemetry{EndStep: func(timing TickTiming) {
		v := asMS(timing.Work)
		cur.OwnerMS = v
		rep.Samples = append(rep.Samples, cur)
		work = append(work, v)
		if timing.Work > time.Second/60 {
			rep.OwnerOverBudget++
		}
		if timing.Tick == steps {
			cancel()
		}
	}}}
	room, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	if e = room.simulate(ctx); e != nil {
		t.Fatal(e)
	}
	rep.PendingAtStop = rep.Accepted - rep.Completed
	if len(work) != steps || rep.Rebuilds < 2 || rep.Completed <= 0 {
		t.Fatalf("insufficient trial: steps=%d updates=%d queries=%d", len(work), rep.Rebuilds, rep.Completed)
	}
	sort.Float64s(work)
	rep.OwnerP99MS = work[int(math.Ceil(.99*float64(len(work))))-1]
	rep.OwnerMaxMS = work[len(work)-1]
	t.Logf("%d ticks, %d real tile updates, queries %d/%d (%d discarded on different revision), owner P99 %.3f ms max %.3f ms over-budget %d", steps, rep.Rebuilds, rep.Completed, rep.Accepted, rep.Stale, rep.OwnerP99MS, rep.OwnerMaxMS, rep.OwnerOverBudget)
	if p := os.Getenv("ROOST_NAV_PROFILE_OUT"); p != "" {
		f, e := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		if e != nil {
			t.Fatal(e)
		}
		enc := json.NewEncoder(f)
		enc.SetIndent("", "  ")
		e = enc.Encode(rep)
		ce := f.Close()
		if e != nil || ce != nil {
			t.Fatalf("report: %v / %v", e, ce)
		}
	}
}
