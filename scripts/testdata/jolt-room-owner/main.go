//go:build jolt && cgo

// Test-only Rooms RPC owner. Two unconnected spheres in free fall: gravity
// advances Y even without a member; only an input to that seat can change X.
package main

import (
	"fmt"
	"os"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
	"github.com/tjbdwanghaibo/roost-core/scripts/testdata/jolt-room-owner/observation"
	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	ketcd "github.com/tjbdwanghaibo/roost-core/wiring/etcd"
	knats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	wiring "github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
	"google.golang.org/protobuf/proto"
)

const interval = 20 * time.Millisecond

type control struct {
	force            jolt.Vec3
	pending, applied uint64
}

type world struct {
	sdk       *jolt.World
	completed uint64
	controls  [observation.BodyCount]control
}

func openWorld(key string) (rooms.PlayWorld, error) {
	if key != observation.Play {
		return nil, rooms.ErrRequestInvalid
	}
	sdk, err := jolt.New(jolt.Config{Gravity: jolt.Vec3{0, -9.81, 0}, MaxBodies: observation.BodyCount})
	if err != nil {
		return nil, err
	}
	for i := range observation.BodyCount {
		id := observation.FirstBody + uint64(i)
		if err := sdk.Add(jolt.Body{ID: id, Motion: jolt.Dynamic, Shape: jolt.Sphere, Mass: 1,
			Size: jolt.Vec3{.25}, Pose: jolt.Pose{Position: jolt.Vec3{0, 4, float32(4 * i)}}}); err != nil {
			sdk.Close()
			return nil, err
		}
	}
	return &world{sdk: sdk}, nil
}

func (*world) Interval() time.Duration { return interval }
func (*world) ValidSeat(id uint64) bool {
	return id >= observation.FirstBody && id < observation.FirstBody+observation.BodyCount
}
func (w *world) Join(id uint64) error {
	if !w.ValidSeat(id) {
		return rooms.ErrMember
	}
	return nil
}
func (w *world) Leave(id uint64) { w.controls[id-observation.FirstBody] = control{} }
func (w *world) Submit(id, seq uint64, in rooms.PlayInput) error {
	if !w.ValidSeat(id) || in.Z != 0 || in.Attack || in.Roll {
		return rooms.ErrRequestInvalid
	}
	c := &w.controls[id-observation.FirstBody]
	c.pending, c.force = seq, jolt.Vec3{100 * in.X, 0, 0}
	return nil
}
func (w *world) Step(time.Time) error {
	for i, c := range w.controls {
		if c.pending != 0 {
			if err := w.sdk.AddForce(observation.FirstBody+uint64(i), c.force); err != nil {
				return err
			}
		}
	}
	if err := w.sdk.Step(float32(interval.Seconds())); err != nil {
		return err
	}
	// HEAD does not expose a Jolt tick getter. Count only *completed* SDK
	// updates, never timer events, deliveries, polls or accepted inputs.
	w.completed++
	for i := range w.controls {
		c := &w.controls[i]
		if c.pending != 0 {
			c.applied, c.pending = c.pending, 0
		}
	}
	return nil
}
func (w *world) Frame(id uint64) ([]byte, error) {
	if !w.ValidSeat(id) {
		return nil, rooms.ErrMember
	}
	s := &observation.Sample{CompletedSteps: proto.Uint64(w.completed), Recipient: proto.Uint64(id)}
	for i, c := range w.controls {
		body := observation.FirstBody + uint64(i)
		p, err := w.sdk.Pose(body)
		if err != nil {
			return nil, err
		}
		s.Bodies = append(s.Bodies, &observation.Body{Id: proto.Uint64(body), X: proto.Float32(p.Position[0]),
			Y: proto.Float32(p.Position[1]), Z: proto.Float32(p.Position[2]), AppliedInput: proto.Uint64(c.applied)})
	}
	return proto.Marshal(s)
}
func (w *world) Close() { w.sdk.Close() }

func main() {
	cfg := rooms.DefaultConfig(nil)
	cfg.OpenPlay = openWorld
	a := app.New("room-probe", "test").Singleton(ketcd.SingletonStore)
	a.RegisterServer(app.ServiceName(rooms.ServiceType), wiring.NewServer(), knats.NewNatsMod(nil), wiring.NewMod(cfg))
	if err := a.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
