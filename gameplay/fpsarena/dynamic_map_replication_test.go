package fpsarena_test

import (
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

// Verify the existing observer codec and tier sampling, not just Snapshot().
// Neither observer submits any input or gets a special telemetry channel.
func TestDynamicMapReachesBothObserversOnNormalFrames(t *testing.T) {
	w, err := fpsarena.NewWorld(fpsarena.Scenario{NPCBattle: true, NPCComplex: true, NPCDynamic: true})
	if err != nil {
		t.Fatal(err)
	}
	var send [2]fpsrep.Encoder
	var recv [2]fpsrep.Decoder
	check := func(s fpsarena.Snapshot, hp int16, doorOpen bool) {
		t.Helper()
		index, err := fpsrep.Build(s)
		if err != nil {
			t.Fatal(err)
		}
		for i := range recv {
			frame, err := send[i].Encode(index, uint64(i+1), fpsrep.TieredDelta)
			if err != nil {
				t.Fatal(err)
			}
			if err = recv[i].Apply(frame); err != nil {
				t.Fatal(err)
			}
			wall := recv[i].Objects[fpsarena.DynamicWallID]
			door := recv[i].Objects[fpsarena.DynamicDoorID]
			if wall.Kind != fpsarena.Crate || wall.Flags != fpsarena.DynamicWallFlag || wall.HP != hp || wall.SourceTick != s.Tick || door.Kind != fpsarena.Door || (door.Flags&1 != 0) != doorOpen {
				t.Fatal("received", i+1, s.Tick, wall, door)
			}
		}
	}
	check(w.Snapshot(), 100, false)
	for i := 0; i < 5; i++ {
		if i == 0 {
			if err = w.Submit(fpsarena.DynamicDoorOperator, fpsarena.Input{Seq: 1, Action: "use", Aim: fpsarena.Vec3{Z: 1}}); err != nil {
				t.Fatal(err)
			}
		}
		if err = w.Submit(fpsarena.DynamicWallOperator, fpsarena.Input{Seq: uint32(i + 1), Action: "fire", Aim: fpsarena.Vec3{Z: -1}}); err != nil {
			t.Fatal(err)
		}
		w.Step()
		s := w.Step() // normal even-tick snapshot cadence
		check(s, int16(80-20*i), true)
		for n := 0; n < 4; n++ {
			w.Step()
		}
	}
}
