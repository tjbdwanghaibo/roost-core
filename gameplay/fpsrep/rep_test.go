package fpsrep

import (
	"bytes"
	"maps"
	"math"
	"reflect"
	"sync"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func entity(id uint64, x float64) fpsarena.Entity {
	return fpsarena.Entity{ID: id, Kind: fpsarena.Player, Pos: fpsarena.Vec3{X: x}, HP: 100}
}
func index(t *testing.T, s fpsarena.Snapshot) *Index {
	t.Helper()
	i, err := Build(s)
	if err != nil {
		t.Fatal(err)
	}
	return i
}
func encode(t *testing.T, e *Encoder, i *Index, seat uint64, m Mode) []byte {
	t.Helper()
	b, err := e.Encode(i, seat, m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func apply(t *testing.T, d *Decoder, b []byte) {
	t.Helper()
	if err := d.Apply(b); err != nil {
		t.Fatal(err)
	}
}
func closeToWire(got, want fpsarena.Entity) bool {
	if got.ID != want.ID || got.Kind != want.Kind || got.HP != want.HP || got.Flags != want.Flags {
		return false
	}
	a := [6]float64{got.Pos.X, got.Pos.Y, got.Pos.Z, got.Vel.X, got.Vel.Y, got.Vel.Z}
	b := [6]float64{want.Pos.X, want.Pos.Y, want.Pos.Z, want.Vel.X, want.Vel.Y, want.Vel.Z}
	for j := range a {
		if a[j] != math.Round(b[j]*1000)/1000 {
			return false
		}
	}
	return true
}

func TestModesSamplingAgainstAuthority(t *testing.T) {
	modes := []Mode{GlobalFull, AOIFull, AOIDelta, TieredDelta}
	var es [4]Encoder
	var ds [4]Decoder
	var counts [4][8]int
	var total [4]int
	s := fpsarena.Snapshot{Epoch: 7, Entities: []fpsarena.Entity{entity(1, 0), entity(2, -12), entity(3, 40), entity(4, 81), entity(5, 90), entity(6, 120), entity(7, 3)}, Hot: []fpsarena.Pair{{A: 1, B: 5}, {A: 1, B: 6}}}
	s.Entities[6].Pos.Y = 140
	for tick := uint64(0); tick < 60; tick += 2 {
		s.Tick = tick
		for n := range s.Entities {
			s.Entities[n].Pos.Z = float64(tick) * 0.000987
			s.Entities[n].Vel.Y = -float64(n)*0.1234 - float64(tick)/1000
		}
		i := index(t, s)
		for k, m := range modes {
			b := encode(t, &es[k], i, 1, m)
			total[k] += len(b)
			apply(t, &ds[k], b)
			d := &ds[k]
			if d.Tick != tick || d.Epoch != 7 {
				t.Fatal("frame clock")
			}
			selfContained := m == GlobalFull || m == AOIFull || tick == 0
			var fresh Decoder
			if err := fresh.Apply(b); (err == nil) != selfContained {
				t.Fatalf("%s %d self-contained=%v", m, tick, err == nil)
			}
			for _, want := range s.Entities {
				got, ok := d.Objects[want.ID]
				visible := m == GlobalFull || want.ID <= 6
				if ok != visible {
					t.Fatalf("%s %d object %d visibility=%v", m, tick, want.ID, ok)
				}
				if !ok {
					continue
				}
				hz := 30
				tier := TierHot
				if m == TieredDelta {
					switch want.ID {
					case 3:
						hz = 10
						tier = TierWarm
					case 4:
						hz = 2
						tier = TierCold
					}
				}
				period := uint64(fpsarena.SimHz / hz)
				if got.SourceTick != tick-tick%period || got.Tier != tier {
					t.Fatalf("%s %d object %d: age/tier %+v", m, tick, want.ID, got)
				}
				if got.SourceTick == tick {
					counts[k][want.ID]++
					if !closeToWire(got.Entity, want) {
						t.Fatalf("sample differs from authority %s %d object %d: %+v want %+v", m, tick, want.ID, got, want)
					}
				}
			}
		}
	}
	if !(total[0] > total[1] && total[1] > total[2] && total[2] > total[3]) {
		t.Fatalf("traffic did not distinguish four modes: %v", total)
	}
	if counts[3][1] != 30 || counts[3][2] != 30 || counts[3][3] != 10 || counts[3][4] != 2 || counts[3][5] != 30 || counts[3][6] != 30 {
		t.Fatalf("actual per-object samples: %v", counts[3])
	}
	t.Logf("one second including initial keyframe: bytes %v, tiered sample counts %v", total, counts[3])
}

func TestScopedHysteresisAndLifeCycle(t *testing.T) {
	for _, mode := range []Mode{AOIFull, AOIDelta, TieredDelta} {
		t.Run(string(mode), func(t *testing.T) {
			var e Encoder
			var d Decoder
			s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, -64), entity(2, 36)}}
			for n, c := range []struct {
				x       float64
				visible bool
			}{{100, true}, {110, true}, {110.000001, false}, {100.000001, false}, {100, true}} {
				s.Tick = uint64(n * 2)
				s.Entities[1].Pos.X = s.Entities[0].Pos.X + c.x
				i := index(t, s)
				apply(t, &d, encode(t, &e, i, 1, mode))
				got, ok := d.Objects[2]
				if ok != c.visible {
					t.Fatalf("at %v visibility %v", c.x, ok)
				}
				if n == 4 && (!closeToWire(got.Entity, s.Entities[1]) || got.SourceTick != s.Tick) {
					t.Fatal("re-entry missing full state")
				}
				if n == 1 {
					var reconnected Encoder
					var fresh Decoder
					apply(t, &fresh, encode(t, &reconnected, i, 1, mode))
					if _, seen := fresh.Objects[2]; seen {
						t.Fatal("reconnect inherited hysteresis")
					}
				}
			}
			s.Tick += 2
			s.Entities = s.Entities[:1]
			apply(t, &d, encode(t, &e, index(t, s), 1, mode))
			if _, ok := d.Objects[2]; ok {
				t.Fatal("despawn not immediate")
			}
		})
	}
}

func TestDirectedHotAndImmediateState(t *testing.T) {
	s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, 0), entity(2, 89), entity(3, 88)}}
	s.Entities[2].Kind = fpsarena.Glass
	s.Hot = []fpsarena.Pair{{A: 1, B: 2}}
	var e, reverse Encoder
	var d, rev Decoder
	i := index(t, s)
	apply(t, &d, encode(t, &e, i, 1, TieredDelta))
	apply(t, &rev, encode(t, &reverse, i, 2, TieredDelta))
	if d.Objects[2].Tier != TierHot || rev.Objects[1].Tier != TierCold {
		t.Fatal("combat relevance must be directional")
	}
	s.Hot = nil
	for _, change := range []struct {
		tick   uint64
		x      float64
		hp     int16
		flags  uint16
		tier   uint8
		sample uint64
		kind   fpsarena.Kind
	}{
		{2, 90, 100, 0, TierCold, 0, fpsarena.Glass}, {4, 91, 93, 0, TierCold, 4, fpsarena.Glass}, {6, 92, 93, 2, TierCold, 6, fpsarena.Glass}, {8, 62, 93, 2, TierCold, 6, fpsarena.Glass}, {10, 60, 93, 2, TierWarm, 10, fpsarena.Glass}, {12, 20, 93, 2, TierHot, 12, fpsarena.Glass}, {14, 30, 93, 2, TierWarm, 14, fpsarena.Glass}, {16, 30, 93, 2, TierWarm, 16, fpsarena.Door},
	} {
		s.Tick = change.tick
		g := &s.Entities[2]
		g.Pos.X, g.HP, g.Flags, g.Kind = change.x, change.hp, change.flags, change.kind
		apply(t, &d, encode(t, &e, index(t, s), 1, TieredDelta))
		got := d.Objects[3]
		if got.Tier != change.tier || got.SourceTick != change.sample || (got.SourceTick == s.Tick && !closeToWire(got.Entity, *g)) {
			t.Fatalf("tick %d: %+v", s.Tick, got)
		}
	}
	s.Tick = 18
	s.Hot = []fpsarena.Pair{{A: 1, B: 3}}
	s.Entities[2].Pos.X = 91
	apply(t, &d, encode(t, &e, index(t, s), 1, TieredDelta))
	if g := d.Objects[3]; g.Tier != TierHot || g.SourceTick != 18 || g.Pos.X != 91 {
		t.Fatal("promotion did not send current state")
	}
}

func TestReconnectMissingBaselineAndEpoch(t *testing.T) {
	s := fpsarena.Snapshot{Epoch: 8, Entities: []fpsarena.Entity{entity(1, 0), entity(2, 1)}}
	var e Encoder
	var d Decoder
	pack := func() []byte { return encode(t, &e, index(t, s), 1, TieredDelta) }
	b0 := pack()
	apply(t, &d, b0)
	s.Tick = 2
	s.Entities[1].HP = 47
	b2 := pack()
	s.Tick = 4
	s.Entities[1].HP = 72
	b4 := pack()
	original := maps.Clone(d.Objects)
	for _, bad := range [][]byte{b4, b0} {
		if err := d.Apply(bad); err == nil || d.Tick != 0 || !maps.Equal(original, d.Objects) {
			t.Fatal("missing/replayed baseline accepted or state mutated")
		}
	}
	var empty Decoder
	if err := empty.Apply(b2); err == nil || empty.Objects != nil {
		t.Fatal("delta bootstrapped empty decoder")
	}
	apply(t, &d, b2)
	apply(t, &d, b4)
	// Failed write of b4: new connection has neither cursor, not an incremental continuation.
	var newE Encoder
	var newD Decoder
	restart := encode(t, &newE, index(t, s), 1, TieredDelta)
	apply(t, &newD, restart)
	if !reflect.DeepEqual(d.Objects, newD.Objects) {
		t.Fatal("reconnect did not restore authority")
	}
	s.Epoch++
	s.Tick = 0
	s.Entities[1].HP = 99
	apply(t, &d, pack())
	if d.Tick != 0 || d.Epoch != 9 || d.Objects[2].HP != 99 {
		t.Fatal("world reset")
	}
}

func TestIndexValidationAndOwnership(t *testing.T) {
	s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, math.MaxInt32/1000.0), entity(math.MaxUint64, math.MinInt32/1000.0)}}
	s.Entities[0].Vel = fpsarena.Vec3{X: -0.0005, Y: 0.0005, Z: 0.00049}
	s.Entities[1].HP = math.MinInt16
	s.Entities[1].Flags = math.MaxUint16
	i := index(t, s)
	s.Entities[0].HP--
	var e Encoder
	var d Decoder
	b := encode(t, &e, i, 1, GlobalFull)
	apply(t, &d, b)
	if d.Objects[1].HP != 100 || d.Objects[1].Vel != (fpsarena.Vec3{X: -0.001, Y: 0.001}) || !closeToWire(d.Objects[math.MaxUint64].Entity, s.Entities[1]) {
		t.Fatal("snapshot alias or quantization failure")
	}
	b[0] = 0
	var other Encoder
	var otherD Decoder
	apply(t, &otherD, encode(t, &other, i, 1, GlobalFull))
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), (math.MaxInt32 + 1) / 1000.0, (math.MinInt32 - 1) / 1000.0} {
		s.Entities[0].Vel.X = v
		if _, err := Build(s); err == nil {
			t.Fatal("invalid value accepted", v)
		}
	}
	for _, es := range [][]fpsarena.Entity{{entity(0, 0)}, {entity(1, 0), entity(1, 1)}, {{ID: 1, Kind: 64}}, make([]fpsarena.Entity, maxObjects+1)} {
		if _, err := Build(fpsarena.Snapshot{Entities: es}); err == nil {
			t.Fatal("invalid entities accepted")
		}
	}
	s.Entities = []fpsarena.Entity{entity(1, 0)}
	s.Hot = make([]fpsarena.Pair, maxPairs+1)
	if _, err := Build(s); err == nil {
		t.Fatal("oversize hot list")
	}
}

func TestSharedIndexConcurrentSeats(t *testing.T) {
	s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, 0), entity(2, 50), entity(3, 140)}}
	i := index(t, s)
	var wg sync.WaitGroup
	for k := range 48 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var e Encoder
			var d Decoder
			mode := []Mode{AOIFull, GlobalFull, AOIDelta, TieredDelta}[k%4]
			seat := uint64(k%3 + 1)
			b, err := e.Encode(i, seat, mode)
			if err != nil {
				t.Error(err)
				return
			}
			if err = d.Apply(b); err != nil {
				t.Error(err)
			}
			if d.Objects[seat].ID != seat {
				t.Error("missing self")
			}
		}()
	}
	wg.Wait()
}

func TestZeroMaskIsObjectSampleNotFrameHeartbeat(t *testing.T) {
	s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, 0), entity(2, 90)}}
	var e Encoder
	var d Decoder
	apply(t, &d, encode(t, &e, index(t, s), 1, TieredDelta))
	s.Tick = 2
	b := encode(t, &e, index(t, s), 1, TieredDelta)
	if !bytes.Equal(b[headerSize:len(b)-trailerSize], []byte{patch, 1, 0}) {
		t.Fatalf("unexpected sample body: %x", b[headerSize:len(b)-trailerSize])
	}
	apply(t, &d, b)
	if d.Objects[1].SourceTick != 2 || d.Objects[2].SourceTick != 0 {
		t.Fatal("host frame aged an unsampled cold object")
	}
}
