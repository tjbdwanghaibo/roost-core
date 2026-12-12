//go:build jolt && cgo

package main

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	"google.golang.org/protobuf/encoding/protowire"
)

// 主线龙场也走同一个 Rooms（无狩猎原型依赖）。只剩零人时，重新入场不应重开同一 Epoch 的世界。
func TestDragonThroughRooms(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	cfg := rooms.DefaultConfig(nil)
	cfg.OpenPlay = dragonFactory("../testdata/dragon/TailSweep.battle.json", "../testdata/dragon/encounter.json")
	s, e := rooms.New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer s.Shutdown(context.Background())
	instance, e := s.Describe(ctx)
	if e != nil {
		t.Fatal(e)
	}
	const player int64 = 1<<42 + 7
	const seat uint64 = 5
	r, e := s.Create(ctx, rooms.Spec{ID: "dragon-test", Instance: instance, LifetimeSeconds: 10, Play: "jolt-dragon", Seats: map[int64]uint64{player: seat}})
	if e != nil {
		t.Fatal(e)
	}
	b := gateway.Binding{PlayerID: player, SessionID: "dragon", ConnectionNonce: "0123456789abcdef0123456789abcdef", BindID: "1123456789abcdef0123456789abcdef", Gate: gateway.ProcessIdentity{ServerID: 1, Incarnation: "0123456789abcdef"}, Game: gateway.ProcessIdentity{ServerID: 2, Incarnation: "1123456789abcdef"}}
	if _, e = s.Join(ctx, r, b, 1); e == nil {
		t.Fatal("foreign seat accepted")
	}
	m, e := s.Join(ctx, r, b, seat)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Submit(ctx, m, rooms.Input{Sequence: 1, Play: rooms.PlayInput{Roll: true}}); !errors.Is(e, rooms.ErrRequestInvalid) {
		t.Fatalf("unsupported roll = %v", e)
	}
	if e = s.Submit(ctx, m, rooms.Input{Sequence: 1, Play: rooms.PlayInput{X: .25, Attack: true}}); e != nil {
		t.Fatal(e)
	}
	readFrame := func(m rooms.Member, ack uint64) (frameDTO, uint64) {
		t.Helper()
		for ctx.Err() == nil {
			d, e := s.Poll(ctx, m, ack)
			if e != nil {
				t.Fatal(e)
			}
			if len(d.Payload) == 0 {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			data := d.Payload
			n, typ, k := protowire.ConsumeTag(data)
			if k < 0 || n != 1 || typ != protowire.VarintType {
				t.Fatal("missing seat")
			}
			v, k2 := protowire.ConsumeVarint(data[k:])
			if k2 < 0 || v != seat {
				t.Fatalf("wrong seat %d", v)
			}
			data = data[k+k2:]
			n, typ, k = protowire.ConsumeTag(data)
			if k < 0 || n != 2 || typ != protowire.BytesType {
				t.Fatal("missing frame")
			}
			j, k2 := protowire.ConsumeBytes(data[k:])
			if k2 < 0 || k+k2 != len(data) {
				t.Fatal("invalid frame length")
			}
			var f frameDTO
			if e = json.Unmarshal(j, &f); e != nil {
				t.Fatal(e)
			}
			if len(f.Players) != 1 || f.Players[0].ID != int64(seat) || len(f.Parts) == 0 {
				t.Fatalf("bad scene players=%v parts=%d", f.Players, len(f.Parts))
			}
			return f, d.Sequence
		}
		t.Fatal(ctx.Err())
		return frameDTO{}, 0
	}
	var f frameDTO
	var ack uint64
	for f.Tick < 3 {
		f, ack = readFrame(m, ack)
	}
	if e = s.Leave(ctx, m); e != nil {
		t.Fatal(e)
	}
	b.SessionID = "dragon-return"
	b.BindID = "2123456789abcdef0123456789abcdef"
	next, e := s.Join(ctx, r, b, seat)
	if e != nil {
		t.Fatal(e)
	}
	if e = s.Submit(ctx, m, rooms.Input{Sequence: 2}); !errors.Is(e, rooms.ErrMember) {
		t.Fatalf("old member = %v", e)
	}
	f2, _ := readFrame(next, 0)
	if f2.Tick < f.Tick {
		t.Fatalf("world reset on reconnect: %d -> %d", f.Tick, f2.Tick)
	}
	if e = s.Destroy(ctx, r); e != nil {
		t.Fatal(e)
	}
}
