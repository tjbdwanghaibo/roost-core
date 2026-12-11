package sessroute

import (
	"bytes"
	"slices"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func TestExactBytes(t *testing.T) {
	for _, tt := range []struct {
		tag  uint16
		want []byte
	}{{1, []byte{8, 1}}, {127, []byte{8, 127}}, {128, []byte{8, 128, 1}}, {16383, []byte{8, 255, 127}}} {
		for _, n := range []int{0, 1, 53, 127, 128, 16383, 16384, MaxFrameBody} {
			body := bytes.Repeat([]byte{9}, n)
			p, err := Encode(tt.tag, body)
			if err != nil || !bytes.HasPrefix(p, tt.want) || len(p) != EnvelopeSize(tt.tag, n) {
				t.Fatalf("tag=%d n=%d: %d %v", tt.tag, n, len(p), err)
			}
			if n == 0 && !bytes.Equal(p, tt.want) {
				t.Fatal(p)
			}
			tag, b, err := Decode(p)
			if err != nil || tag != tt.tag || !bytes.Equal(body, b) {
				t.Fatal(tag, err)
			}
			if n == 53 {
				want := 57
				if tt.tag >= 128 {
					want = 58
				}
				rs, err := wire.Encode([]*wire.Packet{{MsgID: FPSInput, Seq: 2, Payload: p}}, 4096)
				if err != nil || len(rs) != 16+want {
					t.Fatal(len(rs), err)
				}
			}
		}
	}
	if tag, b, err := Decode([]byte{18, 1, 42, 8, 1}); err != nil || tag != 1 || len(b) != 1 || b[0] != 42 {
		t.Fatal(tag, b, err)
	}
}
func TestMalformed(t *testing.T) {
	for _, p := range [][]byte{nil, {8}, {8, 0}, {8, 128, 0}, {8, 128, 128, 1}, {8, 128}, {8, 1, 8, 1}, {8, 1, 18, 0, 18, 0}, {18, 0}, {8, 1, 18, 128, 0}, {8, 1, 18, 4, 5}, {8, 1, 24, 1}, {8, 1, 16, 0}, {0x88, 0, 1}, {8, 1, 0xfb, 1, 1}} {
		if _, _, err := Decode(p); err == nil {
			t.Fatalf("accepted %x", p)
		}
	}
	for _, tag := range []uint16{0, 16384, 65535} {
		if _, err := Encode(tag, nil); err == nil {
			t.Fatal(tag)
		}
	}
	if _, err := Encode(1, make([]byte, MaxFrameBody+1)); err == nil {
		t.Fatal("oversize")
	}
}
func TestControl(t *testing.T) {
	p, err := EncodeFence(128, "round-15")
	tag, n, e := DecodeFence(p)
	if err != nil || e != nil || tag != 128 || n != "round-15" {
		t.Fatal(p, e)
	}
	if _, _, e = DecodeFence(append(slices.Clone(p), 18, 1, 2)); e == nil {
		t.Fatal("duplicate nonce")
	}
	p, err = EncodeClosed(Group, 7, "adm", "ended")
	g, tag, a, r, e := DecodeClosed(p)
	if err != nil || e != nil || g != Group || tag != 7 || a != "adm" || r != "ended" {
		t.Fatal(p, e)
	}
	if _, _, _, _, e = DecodeClosed(p[:len(p)-1]); e == nil {
		t.Fatal("truncated reason")
	}
	if _, _, e = DecodeFence([]byte{8, 1, 18, 1, 255}); e == nil {
		t.Fatal("non utf8")
	}
}
func FuzzDecode(f *testing.F) {
	for _, p := range [][]byte{{8, 1}, {8, 128, 1, 18, 2, 3, 4}, {8, 42, 18, 5, 'n', 'o', 'n', 'c', 'e'}} {
		f.Add(p)
	}
	f.Fuzz(func(t *testing.T, p []byte) {
		_, _, _ = Decode(p)
		_, _, _ = DecodeFence(p)
		_, _, _, _, _ = DecodeClosed(p)
	})
}
