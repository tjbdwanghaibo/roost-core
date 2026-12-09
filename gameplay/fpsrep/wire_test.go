package fpsrep

import (
	"bytes"
	"hash/crc32"
	"maps"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func reseal(b []byte) []byte {
	le.PutUint32(b[len(b)-4:], crc32.Checksum(b[:len(b)-4], crcTable))
	return b
}
func withBody(b, body []byte, n uint32) []byte {
	out := bytes.Clone(b[:headerSize])
	le.PutUint32(out[44:], n)
	le.PutUint32(out[48:], uint32(len(body)))
	out = append(out, body...)
	out = append(out, 0, 0, 0, 0)
	return reseal(out)
}

func TestTransactionalWireValidation(t *testing.T) {
	var e Encoder
	var d Decoder
	s := fpsarena.Snapshot{Epoch: 11, Entities: []fpsarena.Entity{entity(2, 0), entity(9, 2)}}
	full := encode(t, &e, index(t, s), 2, AOIDelta)
	apply(t, &d, full)
	s.Tick = 2
	s.Entities[0].Flags = 0xafec
	s.Entities[1].Pos.X = -12.222
	valid := encode(t, &e, index(t, s), 2, AOIDelta)
	prior := maps.Clone(d.Objects)
	originalSum := d.sum
	reject := func(text string, b []byte) {
		t.Helper()
		if err := d.Apply(b); err == nil {
			t.Fatalf("accepted %s", text)
		}
		if d.Tick != 0 || d.Epoch != 11 || d.sum != originalSum || !maps.Equal(d.Objects, prior) {
			t.Fatalf("%s partially applied", text)
		}
	}
	for n := range len(valid) {
		reject("truncation", valid[:n])
	}
	for _, offset := range []int{0, 4, 5, 6, 7, 8, 16, 24, 32, 40, 44, 48, 52, 53, 54, len(valid) - 5, len(valid) - 1} {
		b := bytes.Clone(valid)
		b[offset] ^= 0x80
		reject("unchecked bit flip", b)
	}
	for _, p := range []struct {
		i int
		v byte
	}{{0, 'X'}, {4, 2}, {5, 12}, {5, 1}, {6, 3}, {7, 1}, {8, 3}, {24, 2}, {32, 4}, {40, 255}, {44, 250}, {48, 0}} {
		b := bytes.Clone(valid)
		b[p.i] = p.v
		reject("resealed bad header", reseal(b))
	}
	// All record errors below have valid lengths and checksums, so they exercise the parser, not the envelope.
	for name, body := range map[string][]byte{
		"duplicate": {patch, 2, 0, patch, 2, 0}, "out of order": {patch, 9, 0, patch, 2, 0}, "truncated pos": {patch, 2, 0, patch, 9, 1, 4, 3}, "missing mask": {patch, 2, 0, patch, 9}, "missing object": {patch, 2, 0, patch, 8, 0}, "mixed valid plus bad delete": {patch, 2, 128, 8, 0, remove, 10}, "remove myself": {remove, 2, patch, 9, 0}, "tier reserved": {patch, 2, 0, patch | 3<<2, 9, 0}, "tier in non-tiered": {patch, 2, 0, patch | 1<<2, 9, 0}, "op reserved": {patch, 2, 0, 0, 9, 0}, "trailing byte": {patch, 2, 0, patch, 9, 0, 7}, "id zero": {patch, 0, 0, patch, 9, 0}, "id overlong": {patch, 0x82, 0, 0, patch, 9, 0}, "invalid kind": {patch, 2, 0, put, 9, 77}, "illegal replacement": {patch, 2, 0, put, 9, 1}, "id overflow": {patch, 2, 0, patch, 255, 255, 255, 255, 255, 255, 255, 255, 255, 255, 1},
	} {
		reject(name, withBody(valid, body, 2))
	}
	reject("missing required object sample", withBody(valid, []byte{patch, 2, 0}, 1))
	reject("empty heartbeat", withBody(valid, nil, 0))
	reject("huge advertised count", withBody(valid, nil, 0xffffffff))
	reject("oversize envelope", make([]byte, maxFrame+1))
	apply(t, &d, valid)
	if d.Objects[2].Flags != 0xafec || d.Objects[9].Pos.X != -12.222 {
		t.Fatal("reject damaged the next good delta")
	}
}

func TestSwappedBaselinesAndReset(t *testing.T) {
	s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, 0), entity(2, 8)}}
	var a, b Encoder
	var d Decoder
	apply(t, &d, encode(t, &a, index(t, s), 1, TieredDelta))
	s.Entities[1].HP = 84
	encode(t, &b, index(t, s), 1, TieredDelta)
	s.Tick = 2
	if err := d.Apply(encode(t, &b, index(t, s), 1, TieredDelta)); err == nil {
		t.Fatal("same epoch/seat/tick but different predecessor accepted")
	}
	i := index(t, s)
	if _, err := a.Encode(i, 100, TieredDelta); err == nil {
		t.Fatal("nonexistent seat")
	}
	if _, err := a.Encode(i, 1, "unknown"); err == nil {
		t.Fatal("bad mode")
	}
	apply(t, &d, encode(t, &a, i, 1, TieredDelta))
	s.Tick = 4
	apply(t, &d, encode(t, &a, index(t, s), 2, AOIDelta))
	if d.seat != 2 || d.mode != AOIDelta {
		t.Fatal("view did not reset")
	}
}

func FuzzApply(f *testing.F) {
	s := fpsarena.Snapshot{Epoch: 3, Entities: []fpsarena.Entity{entity(1, 0), entity(2, 45)}}
	i, _ := Build(s)
	var e Encoder
	first, _ := e.Encode(i, 1, TieredDelta)
	s.Tick = 2
	i, _ = Build(s)
	second, _ := e.Encode(i, 1, TieredDelta)
	f.Add(first)
	f.Add(second)
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		var d Decoder
		apply(t, &d, first)
		prior := maps.Clone(d.Objects)
		if err := d.Apply(b); err != nil && (d.Tick != 0 || d.Epoch != 3 || !maps.Equal(d.Objects, prior)) {
			t.Fatal("rejected bytes changed state")
		}
	})
}
