//go:build jolt && physx && cgo

package main

import (
	"context"
	"errors"
	"testing"
	"time"

	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	"google.golang.org/protobuf/encoding/protowire"
)

// 同一 owner 里各开一个原生世界，验证共享容量与独立代际；释放其中一个不能关掉另一个。
func TestNativeRoomEnginesCoexist(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cfg := rooms.DefaultConfig(func(context.Context, rooms.Ref, rooms.Tick) (rooms.Settled, error) { return rooms.Settled{}, nil })
	cfg.MaxRooms = 2
	cfg.OpenPlay = dragonFactory("../testdata/dragon/TailSweep.battle.json", "../testdata/dragon/encounter.json")
	s, err := rooms.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	instance, err := s.Describe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ps := rooms.Spec{ID: "rigid", Instance: instance, LifetimeSeconds: 10, Bodies: []physx.Body{{ID: 1, Shape: physx.Sphere, Position: physx.Vec3{0, 1, 0}, Dimensions: physx.Vec3{.5}, Mass: 1}}}
	px, err := s.Create(ctx, ps)
	if err != nil {
		t.Fatal(err)
	}
	js := rooms.Spec{ID: "dragon", Instance: instance, LifetimeSeconds: 10, Play: "jolt-dragon", Seats: map[int64]uint64{77: 5}}
	jo, err := s.Create(ctx, js)
	if err != nil {
		t.Fatal(err)
	}
	ps.ID = "third"
	if _, err = s.Create(ctx, ps); !errors.Is(err, rooms.ErrCapacity) {
		t.Fatalf("separate capacity pools? %v", err)
	}
	b := gateway.Binding{PlayerID: 77, SessionID: "mixed", ConnectionNonce: "0123456789abcdef0123456789abcdef", BindID: "1123456789abcdef0123456789abcdef", Gate: gateway.ProcessIdentity{ServerID: 1, Incarnation: "0123456789abcdef"}, Game: gateway.ProcessIdentity{ServerID: 2, Incarnation: "1123456789abcdef"}}
	pm, err := s.Join(ctx, px, b, 1)
	if err != nil {
		t.Fatal(err)
	}
	jm, err := s.Join(ctx, jo, b, 5)
	if err != nil {
		t.Fatal(err)
	}
	if pm.Play != "" || jm.Play != "jolt-dragon" {
		t.Fatal("wrong room codec")
	}
	d, err := s.Poll(ctx, pm, 0)
	if err != nil {
		t.Fatal(err)
	}
	var replica gamephysics.RoomReplica
	if err = replica.Apply(d.Payload); err != nil || replica.Epoch != px.Epoch {
		t.Fatalf("bad PhysX frame: %v", err)
	}
	if err = s.Destroy(ctx, px); err != nil {
		t.Fatal(err)
	}
	if err = s.Submit(ctx, jm, rooms.Input{Sequence: 1, Play: rooms.PlayInput{Attack: true}}); err != nil {
		t.Fatal(err)
	}
	d, err = s.Poll(ctx, jm, 0)
	if err != nil {
		t.Fatal(err)
	}
	n, typ, k := protowire.ConsumeTag(d.Payload)
	if d.Room != jo || k < 0 || n != 1 || typ != protowire.VarintType {
		t.Fatal("no Jolt frame after PhysX destroy")
	}
}
