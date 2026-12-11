package fpsroom

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	a "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
)

// Real TCP/graphics stream, fixed 60 Hz authority, no camera or prediction. Use a
// clear lane in the frozen Unity export and its supported spread pads; no AI or
// live launcher is started. Compare position deltas, not just reported velocity.
// Optionally feed frames emitted by the production C# encoder (testdata/sprintwire).
func TestSprintCrosscourtLoopback(t *testing.T) {
	const dir = "../../testdata/fps/crosscourt"
	f, err := os.Open(filepath.Join(dir, "crosscourt.navsource.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	src, err := navbake.Read(f)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "placements.json"))
	if err != nil {
		t.Fatal(err)
	}
	var layout struct{ Spread []struct{ Pos a.Vec3 } }
	if err := json.Unmarshal(data, &layout); err != nil {
		t.Fatal(err)
	}
	pads := make([]a.Vec3, len(layout.Spread))
	for i, p := range layout.Spread {
		pads[i] = p.Pos
	}
	level, err := a.NewImportedLevel(src, pads, "court-gate")
	if err != nil {
		t.Fatal(err)
	}
	cfg := config()
	cfg.Scenario = a.Scenario{Imported: level, TraceMode: "mesh", AllowSprint: true}
	room := runRoom(t, cfg, false)
	c, err := DialWithShots(room.ctx, room.addr, "one")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	phases := []struct {
		x      float64
		sprint bool
		speed  float64
	}{{1, false, 6}, {1, true, 9}, {1, false, 6}, {0, false, 0}, {1, true, 9}}
	var wire []byte
	if path := os.Getenv("FPSROOM_SPRINT_WIRE_FRAMES"); path != "" {
		wire, err = os.ReadFile(path)
		if err != nil || len(wire) != (5+inputSize)*len(phases) {
			t.Fatalf("C# frame file: %d bytes, %v", len(wire), err)
		}
	}
	prev := read(t, c).Objects[1]
	for i, p := range phases {
		frame, err := inputFrame(a.Input{Seq: uint32(i + 1), MoveX: p.x, Sprint: p.sprint})
		if err != nil {
			t.Fatal(err)
		}
		if wire != nil {
			actual := wire[i*len(frame) : (i+1)*len(frame)]
			if !bytes.Equal(actual, frame) {
				t.Fatalf("phase %d: Unity %x != Go %x", i, actual, frame)
			}
			frame = actual
		}
		if err := writeAll(c.conn, frame); err != nil {
			t.Fatal(err)
		}
		start := prev.SourceTick
		streak := 0
		for streak < 2 {
			u := read(t, c)
			s := u.Objects[1]
			dt := s.SourceTick - prev.SourceTick
			if u.Tick != s.SourceTick || dt != 2 || s.SourceTick-start > 20 || s.HP != 100 {
				t.Fatalf("phase %d: stale sample or missed transition at tick %d, %+v", i, u.Tick, s)
			}
			dx := s.Pos.X - prev.Pos.X
			want := p.speed * float64(dt) / a.SimHz
			if math.Abs(dx-want) < 1e-9 && s.Pos.Y == prev.Pos.Y && s.Pos.Z == prev.Pos.Z && s.Vel.X == p.speed {
				streak++
			} else {
				streak = 0
			}
			prev = s
			if streak == 2 {
				t.Logf("phase %d: seat 1 tick %d, dx %.3f m / %d ticks = %.1f m/s", i+1, u.Tick, dx, dt, dx*a.SimHz/float64(dt))
			}
		}
	}
	c.Close() // last accepted frame still holds Sprint and +X
	await(t, func() bool { room.mu.Lock(); defer room.mu.Unlock(); return room.active[1] == nil })
	again := room.dial(t, "one")
	if again.Welcome().LastAcceptedSeq != uint32(len(phases)) {
		t.Fatal("replacement lost accepted input sequence")
	}
	first := read(t, again).Objects[1]
	for range 7 {
		s := read(t, again).Objects[1]
		if s.Pos != first.Pos || s.Vel != (a.Vec3{}) || first.Vel != (a.Vec3{}) {
			t.Fatal("replacement inherited held sprint", first, s)
		}
	}
}

func TestSprintLegacySocketStillRejectsReservedBit(t *testing.T) {
	start := make(chan struct{})
	cfg := config()
	cfg.Start = start
	room := runRoom(t, cfg, false)
	c := room.dial(t, "one")
	if err := c.Send(a.Input{Seq: 1, MoveX: 1, Sprint: true}); err != nil {
		t.Fatal(err)
	}
	await(t, func() bool { room.mu.Lock(); defer room.mu.Unlock(); return room.active[1] == nil })
	again := room.dial(t, "one")
	if again.Welcome().LastAcceptedSeq != 0 {
		t.Fatal("legacy owner received reserved bit")
	}
}
