package fpsroom

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func TestMotionWireLegacyGolden(t *testing.T) {
	// 写死旧 V1 完整帧，不通过当前编码器生成期望值。含负零，可查出槽位被重新规范化。
	const golden = "0000003613" + "01020304" + "02" + "0102030405060708" +
		"bfe0000000000000" + "3fd0000000000000" +
		"3ff0000000000000" + "8000000000000000" + "bff0000000000000"
	want, err := hex.DecodeString(golden)
	if err != nil {
		t.Fatal(err)
	}
	in := fpsarena.Input{Seq: 0x01020304, Action: "bolt", SeenTick: 0x0102030405060708,
		MoveX: -.5, MoveZ: .25, Aim: fpsarena.Vec3{X: 1, Y: math.Copysign(0, -1), Z: -1}}
	b, err := inputFrame(in)
	if err != nil || !bytes.Equal(b, want) {
		t.Fatalf("legacy frame = %x, %v; want %x", b, err, want)
	}
	got, err := parseInput(want[5:], false)
	if err != nil || got != in || !math.Signbit(got.Aim.Y) {
		t.Fatalf("decoding legacy golden: %+v, %v", got, err)
	}
}

func TestMotionWireFlagCombinations(t *testing.T) {
	for flags := 0; flags < 256; flags++ {
		p := make([]byte, 53)
		p[4] = byte(flags)
		if _, err := parseInput(p, false); (err != nil) != (flags&0x3c != 0) {
			t.Fatalf("legacy flags 0x%02x: %v", flags, err)
		}
		if flags&0x1c != 0 || flags&0x60 == 0x60 { // sprint and navigation are mutually exclusive
			if _, err := parseInput(p, true); err == nil {
				t.Fatalf("accepted invalid bits in 0x%02x", flags)
			}
			continue
		}
		in := fpsarena.Input{Seq: 11, SeenTick: 9, Aim: fpsarena.Vec3{Z: 1},
			Action: [...]string{"", "fire", "bolt", "use"}[flags&3],
			Jump:   flags&0x80 != 0, Navigate: flags&0x40 != 0, Sprint: flags&0x20 != 0}
		x, z := -.75, .25
		if in.Navigate {
			x, z = 128, -256 // 米，不是 [-1,1] 的轴；解包后手动轴必须为零。
			in.GoalX, in.GoalZ = x, z
		} else {
			in.MoveX, in.MoveZ = x, z
		}
		b, err := inputFrame(in)
		if err != nil || len(b) != 58 || b[9] != byte(flags) || be.Uint64(b[18:]) != math.Float64bits(x) || be.Uint64(b[26:]) != math.Float64bits(z) {
			t.Fatalf("flags 0x%02x encoded %x, %v", flags, b, err)
		}
		got, err := parseInput(b[5:], true)
		if err != nil || got != in {
			t.Fatalf("flags 0x%02x decoded %+v, %v; want %+v", flags, got, err, in)
		}
	}
}

func TestMotionWireRejectsInvalidValues(t *testing.T) {
	for _, in := range []fpsarena.Input{
		{Action: "unknown", Jump: true}, {Navigate: true, Sprint: true},
		{Navigate: true, MoveX: .5}, {Navigate: true, MoveZ: .5},
		{GoalX: 1}, {GoalZ: -1},
		{GoalX: math.NaN()}, {Navigate: true, MoveZ: math.NaN()},
		{Navigate: true, GoalX: math.NaN()}, {Navigate: true, GoalZ: math.Inf(1)},
		{Jump: true, Aim: fpsarena.Vec3{X: math.Inf(-1)}},
	} {
		if b, err := inputFrame(in); err == nil || b != nil {
			t.Fatalf("encoded invalid intent %+v", in)
		}
	}
	for _, flags := range []byte{0, 0x20, 0xa0, 0x80, 0x40, 0xc0} {
		for i := 0; i < 5; i++ {
			for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
				p := make([]byte, 53)
				p[4] = flags
				be.PutUint64(p[13+i*8:], math.Float64bits(v))
				if _, err := parseInput(p, true); err == nil {
					t.Fatalf("flags 0x%02x: accepted non-finite slot %d (%v)", flags, i, v)
				}
			}
		}
	}
}
