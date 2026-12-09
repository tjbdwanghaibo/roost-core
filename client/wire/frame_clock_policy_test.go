package wire

import "testing"

func TestFrameClockDigestSeparatesRateAndLanes(t *testing.T) {
	p := FrameClockPolicy{60, []uint32{7, 1}, []uint32{99}}
	h := p.Digest()
	if len(h) != 64 || h != (FrameClockPolicy{60, []uint32{1, 7}, []uint32{99}}).Digest() || p.Inputs[0] != 7 {
		t.Fatal("noncanonical policy")
	}
	for _, q := range []FrameClockPolicy{{30, p.Inputs, p.Latest}, {60, []uint32{1}, []uint32{7, 99}}} {
		if q.Digest() == h {
			t.Fatal("ambiguous policy")
		}
	}
	for _, q := range []FrameClockPolicy{{}, {59, []uint32{1}, nil}, {60, []uint32{0}, nil}, {60, []uint32{1}, []uint32{1}}, {30, make([]uint32, 257), nil}} {
		if q.Validate() == nil || q.Digest() != "" {
			t.Fatal("invalid profile accepted")
		}
	}
}
