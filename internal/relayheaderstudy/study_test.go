// 仅测试：未实现协商、房间路由或网络接入，不被线上包引用。
package relayheaderstudy

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"testing"
	"testing/iotest"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

const hardCap = 64 << 10 // 仅 compact，RS 仍用传入的 MaxPayloadBytes

func compactFlags(f byte) bool {
	return (0x08 <= f && f <= 0x0d) || (0x10 <= f && f <= 0x15)
}

// strictCompact 不自行回落；ID 和槽位沿用 wire 的 uint32 类型，slot=0 不纳入候选。
func strictCompact(p *wire.Packet, limit int) ([]byte, error) {
	if limit <= 0 || p == nil || !compactFlags(p.Flags) || p.Seq == 0 {
		return nil, wire.ErrInvalidPacket
	}
	if len(p.Payload) > min(limit, hardCap) {
		return nil, wire.ErrPacketTooBig
	}
	var head [1 + 5 + 5 + 3]byte
	head[0] = p.Flags
	h := binary.AppendUvarint(head[:1], uint64(p.MsgID))
	h = binary.AppendUvarint(h, uint64(p.Seq))
	h = binary.AppendUvarint(h, uint64(len(p.Payload)))
	// 与 wire.EncodeRelay 同样返回自持有的字节，先 append 头再 append 正文。
	out := append([]byte(nil), h...)
	return append(out, p.Payload...), nil
}

// mixed 表示本连接已经显式协商成功；directed 由转发决策提供，不能从下行 Seq 倒推。
func encodeFrame(p *wire.Packet, mixed, directed bool, limit int) ([]byte, error) {
	if limit <= 0 || p == nil {
		return nil, wire.ErrInvalidPacket
	}
	if mixed && directed && compactFlags(p.Flags) && p.Seq != 0 && len(p.Payload) <= hardCap {
		return strictCompact(p, limit)
	}
	return wire.EncodeRelay([]*wire.Packet{p}, limit)
}

// 读 canonical ULEB128。即使一个字段坏了，也不读第 width+1 字节。
func readUint(r *bufio.Reader, width int) (uint32, error) {
	var v uint32
	for i := 0; i < width; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, insideFrame(err)
		}
		if i == 4 && b > 0x0f { // uint32 的第五组只有四位
			return 0, wire.ErrInvalidPacket
		}
		v |= uint32(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			if i != 0 && b == 0 { // 高组不能用 0 凑长
				return 0, wire.ErrInvalidPacket
			}
			return v, nil
		}
	}
	return 0, wire.ErrInvalidPacket
}

func insideFrame(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// 流中只读下一帧，不试另一个解码器。首字节前的 EOF 是正常流结束；帧内 EOF 是截断。
func next(r *bufio.Reader, mixed bool, limit int) (*wire.Packet, error) {
	if limit <= 0 {
		return nil, wire.ErrInvalidPacket
	}
	first, err := r.Peek(1)
	if err != nil {
		return nil, err
	}
	f := first[0]
	if f == 'R' {
		p, err := wire.ReadRelay(r, limit)
		if err != nil {
			return nil, insideFrame(err)
		}
		return p, nil
	}
	if !mixed || !compactFlags(f) {
		return nil, wire.ErrInvalidPacket
	}
	_, _ = r.Discard(1) // Peek(1) 已成功
	id, err := readUint(r, 5)
	if err != nil {
		return nil, err
	}
	slot, err := readUint(r, 5)
	if err != nil {
		return nil, err
	}
	if slot == 0 {
		return nil, wire.ErrInvalidPacket
	}
	n, err := readUint(r, 3)
	if err != nil {
		return nil, err
	}
	if uint64(n) > uint64(min(hardCap, limit)) {
		return nil, wire.ErrPacketTooBig
	}
	p := &wire.Packet{Flags: f, MsgID: id, Seq: slot, Payload: make([]byte, int(n))}
	if _, err := io.ReadFull(r, p.Payload); err != nil {
		return nil, insideFrame(err)
	}
	return p, nil
}

func equal(a, b *wire.Packet) bool {
	return a != nil && b != nil && a.Flags == b.Flags && a.MsgID == b.MsgID && a.Seq == b.Seq && bytes.Equal(a.Payload, b.Payload)
}

func reader(data []byte) *bufio.Reader { return bufio.NewReader(bytes.NewReader(data)) }

func must(t testing.TB, p *wire.Packet, mixed, directed bool, limit int) []byte {
	t.Helper()
	b, err := encodeFrame(p, mixed, directed, limit)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func blob(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i)
	}
	return b
}

type sample struct {
	name string
	p    wire.Packet
	head int // 独立预期，不用候选编码器推算
}

func samples() []sample {
	return []sample{
		{"gold-to-host", wire.Packet{Flags: 8, MsgID: 101, Seq: 3, Payload: []byte{1, 2}}, 4},
		{"gold-to-slot", wire.Packet{Flags: 11, MsgID: 202, Seq: 3, Payload: []byte{9}}, 5},
		{"sdk-state", wire.Packet{Flags: 11, MsgID: 202, Seq: 2, Payload: []byte("state")}, 5},
		{"sdk-room", wire.Packet{Flags: 16, MsgID: 7, Seq: 3, Payload: []byte("psst")}, 4},
		{"route-room-64", wire.Packet{Flags: wire.FlagRelayRoom, MsgID: 101, Seq: 3, Payload: make([]byte, 64)}, 4}, // 路由对照首帧（i=0）
		{"empty", wire.Packet{Flags: 8, Seq: 1}, 4},
		{"one-byte-end", wire.Packet{Flags: 8, MsgID: 127, Seq: 127, Payload: blob(127)}, 4},
		{"two-byte-start", wire.Packet{Flags: 8, MsgID: 128, Seq: 128, Payload: blob(128)}, 7},
		{"medium", wire.Packet{Flags: 20, MsgID: 16383, Seq: 128, Payload: blob(1200)}, 7},
		{"three-byte-start", wire.Packet{Flags: 8, MsgID: 16384, Seq: 16384, Payload: blob(16384)}, 10},
		{"widest", wire.Packet{Flags: 21, MsgID: math.MaxUint32, Seq: math.MaxUint32, Payload: blob(hardCap)}, 14},
	}
}

func TestSizes(t *testing.T) {
	for _, s := range samples() {
		p := &s.p
		rs := must(t, p, false, true, hardCap)
		c := must(t, p, true, true, hardCap)
		n := len(p.Payload)
		if len(rs) != 16+n || len(c) != s.head+n || !bytes.Equal(rs[16:], c[s.head:]) {
			t.Fatalf("%s: sizes %d/%d or body mismatch", s.name, len(rs), len(c))
		}
		for _, raw := range [][]byte{rs, c} {
			r := reader(raw)
			got, err := next(r, true, hardCap)
			if err != nil || !equal(p, got) {
				t.Fatalf("%s: round trip: %v", s.name, err)
			}
			if _, err = next(r, true, hardCap); err != io.EOF {
				t.Fatalf("%s trailing bytes: %v", s.name, err)
			}
		}
		t.Logf("%-16s id=%d slot=%d body=%d header=16/%d total=%d/%d saved=%d", s.name, p.MsgID, p.Seq, n, s.head, len(rs), len(c), len(rs)-len(c))
	}
}

func TestKnownBytesAndOwnership(t *testing.T) {
	for _, v := range []struct {
		p   wire.Packet
		hex string
	}{
		{wire.Packet{Flags: 8, MsgID: 101, Seq: 3, Payload: []byte{1, 2}}, "086503020102"},
		{wire.Packet{Flags: 11, MsgID: 202, Seq: 3, Payload: []byte{9}}, "0bca01030109"},
		{wire.Packet{Flags: 21, MsgID: math.MaxUint32, Seq: 16384, Payload: []byte{0, 255, 'R', 'S'}}, "15ffffffff0f8080010400ff5253"},
	} {
		p := &v.p
		got := must(t, p, true, true, hardCap)
		if hex.EncodeToString(got) != v.hex {
			t.Fatalf("got %x want %s", got, v.hex)
		}
		p.Payload[0] ^= 0xff
		if hex.EncodeToString(got) != v.hex {
			t.Fatal("encode aliases input")
		}
		decoded, err := next(reader(got), true, hardCap)
		if err != nil {
			t.Fatal(err)
		}
		decoded.Payload[0] ^= 0xff
		if !equal(p, decoded) || hex.EncodeToString(got) != v.hex {
			t.Fatal("decode round trip or ownership")
		}
	}
}

func TestThresholds(t *testing.T) {
	for _, x := range []uint32{0, 1, 127, 128, 16383, 16384, 1<<21 - 1, 1 << 21, 1<<28 - 1, 1 << 28, math.MaxUint32} {
		for _, n := range []int{0, 1, 127, 128, 16383, 16384, hardCap - 1, hardCap} {
			p := &wire.Packet{Flags: 13, MsgID: x, Seq: max(1, x), Payload: blob(n)}
			got, err := next(reader(must(t, p, true, true, hardCap)), true, hardCap)
			if err != nil || !equal(got, p) {
				t.Fatalf("x=%d n=%d: %v", x, n, err)
			}
		}
	}
}

func TestFlagsAndPolicy(t *testing.T) {
	for i := range 256 {
		f := byte(i)
		h := wire.Header{Flags: f, MsgID: 1, Seq: 2}
		ok := h.ValidateRelay(hardCap) == nil && (h.RelayChannel() == wire.RelayGame || h.RelayChannel() == wire.RelayRoom)
		p := &wire.Packet{Flags: f, MsgID: 1, Seq: 2}
		_, encErr := strictCompact(p, hardCap)
		dec, decErr := next(reader([]byte{f, 1, 2, 0}), true, hardCap)
		if (encErr == nil) != ok || (decErr == nil) != ok || (ok && !equal(dec, p)) {
			t.Fatalf("flags %02x enc=%v dec=%v", f, encErr, decErr)
		}
	}
	p := &wire.Packet{Flags: 8, MsgID: 7, Seq: 3, Payload: []byte("hi")}
	legacy := must(t, p, false, true, hardCap)
	// 广播转出时非零的是来源槽；升级的接收连接也应写 RS。
	if got := must(t, p, true, false, hardCap); !bytes.Equal(legacy, got) {
		t.Fatal("compacted non-directed fanout")
	}
	compact := must(t, p, true, true, hardCap)
	if _, err := next(reader(compact), false, hardCap); !errors.Is(err, wire.ErrInvalidPacket) {
		t.Fatalf("not negotiated: %v", err)
	}
	for _, q := range []*wire.Packet{{}, {Flags: 16, MsgID: 7}, {Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPing}} {
		if _, err := strictCompact(q, hardCap); !errors.Is(err, wire.ErrInvalidPacket) {
			t.Fatal("compact eligibility")
		}
		if !bytes.Equal(must(t, q, true, true, hardCap), must(t, q, false, true, hardCap)) {
			t.Fatal("legacy bytes changed")
		}
	}
	p.Payload = blob(hardCap + 1)
	if _, err := strictCompact(p, hardCap+1); !errors.Is(err, wire.ErrPacketTooBig) {
		t.Fatalf("compact cap: %v", err)
	}
	rs := must(t, p, true, true, hardCap+1)
	got, err := next(reader(rs), true, hardCap+1)
	if rs[0] != 'R' || err != nil || !equal(p, got) {
		t.Fatal("legal larger RS did not round-trip")
	}
	for _, n := range []int{2, hardCap, hardCap + 1} {
		p.Payload = blob(n)
		if _, err := encodeFrame(p, true, true, n-1); !errors.Is(err, wire.ErrPacketTooBig) {
			t.Fatalf("limit %d: %v", n, err)
		}
	}
	for _, limit := range []int{0, -1} {
		if _, err := encodeFrame(p, true, true, limit); err == nil {
			t.Fatal("invalid encode limit")
		}
		if _, err := next(reader(compact), true, limit); err == nil {
			t.Fatal("invalid decode limit")
		}
	}
}

func TestMalformed(t *testing.T) {
	bad, big := wire.ErrInvalidPacket, wire.ErrPacketTooBig
	type rejection struct {
		hex   string
		limit int
		err   error
	}
	cases := []rejection{
		{"7f", hardCap, bad}, {"08000000", hardCap, bad}, // unknown lead; zero slot
		{"52080200000000000000000000000000", hardCap, bad},       // 'R' but not RS
		{"52530308000000010000000300000000", hardCap, bad},       // bad RS version
		{"52530208000000010000000300000004", 3, big},             // RS local limit
		{"08010204", 3, big}, {"080102818004", hardCap + 1, big}, // local / hard length
		{"080102808080", hardCap, bad}, // length needs a fourth byte
	}
	for _, prefix := range []string{"08", "0801", "080102"} {
		for _, redundant := range []string{"8000", "8100", "ff8000"} {
			cases = append(cases, rejection{prefix + redundant + "010200", hardCap, bad})
		}
	}
	for _, prefix := range []string{"08", "0801"} {
		for _, overflow := range []string{"ffffffff10", "8080808080"} {
			cases = append(cases, rejection{prefix + overflow, hardCap, bad})
		}
	}
	for _, c := range cases {
		data, e := hex.DecodeString(c.hex)
		if e != nil {
			t.Fatal(e)
		}
		got, err := next(reader(data), true, c.limit)
		if got != nil || !errors.Is(err, c.err) {
			t.Errorf("%s limit=%d: %v, want %v", c.hex, c.limit, err, c.err)
		}
	}
}

func TestMixedAndStreamCuts(t *testing.T) {
	dl, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryTransient, Meta: wire.DeliveryMeta{Msg: 8}, Body: []byte{0xff}})
	if err != nil {
		t.Fatal(err)
	}
	packets := []*wire.Packet{
		{Flags: 8, MsgID: 1 << 28, Seq: 1 << 21, Payload: blob(128)},
		{Flags: 8, Seq: 1}, // 连续短帧，其中一帧小于 RS 帧头本身
		{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPing, Payload: []byte{8, 1, 2, 0}},
		{Flags: 16, MsgID: 71, Seq: 1, Payload: append([]byte("RS"), dl...)}, // ID 与控制操作码重合，不猜正文
		{Flags: 16, MsgID: 7, Payload: []byte("all")},
	}
	var stream []byte
	for _, p := range packets {
		raw := must(t, p, true, true, hardCap)
		for i := range len(raw) {
			got, err := next(reader(raw[:i]), true, hardCap)
			want := io.ErrUnexpectedEOF
			if i == 0 {
				want = io.EOF
			}
			if got != nil || err != want {
				t.Fatalf("cut %d/%d: %v", i, len(raw), err)
			}
		}
		stream = append(stream, raw...)
	}
	for split := 0; split <= len(stream); split++ {
		r := io.MultiReader(bytes.NewReader(stream[:split]), bytes.NewReader(stream[split:]))
		checkStream(t, bufio.NewReader(r), packets)
	}
	checkStream(t, bufio.NewReader(iotest.OneByteReader(bytes.NewReader(stream))), packets)
	// 好帧之后的尾部也要检查；未知 tag 后有合法帧，不能扫描恢复并当作成功。
	for _, tail := range [][]byte{{8}, append([]byte{0x7f}, stream...)} {
		r := reader(append(bytes.Clone(stream), tail...))
		for _, p := range packets {
			if got, err := next(r, true, hardCap); err != nil || !equal(p, got) {
				t.Fatal("good prefix changed")
			}
		}
		want := wire.ErrInvalidPacket
		if len(tail) == 1 {
			want = io.ErrUnexpectedEOF
		}
		if got, err := next(r, true, hardCap); got != nil || !errors.Is(err, want) {
			t.Fatalf("bad tail: %v", err)
		}
	}
	// DL1 是另一种会话：即便只看 framing，也必须产出逐字节相同的 RS control。
	for _, op := range []uint32{wire.RelayOpDeliveryUp, wire.RelayOpDeliveryDown} {
		p := &wire.Packet{Flags: wire.FlagRelayControl, MsgID: op, Payload: dl}
		rs := must(t, p, false, false, hardCap)
		if !bytes.Equal(rs, must(t, p, true, true, hardCap)) {
			t.Fatal("DL1 outer frame changed")
		}
	}
}

func checkStream(t *testing.T, r *bufio.Reader, packets []*wire.Packet) {
	t.Helper()
	for i, p := range packets {
		got, err := next(r, true, hardCap)
		if err != nil || !equal(p, got) {
			t.Fatalf("frame %d: %v", i, err)
		}
	}
	if _, err := next(r, true, hardCap); err != io.EOF {
		t.Fatalf("end: %v", err)
	}
}

// 相同输入、同样所有权；RS 为现成 codec，compact 含会话分流。没有 socket 或流量生成器。
func BenchmarkFrame(b *testing.B) {
	for _, s := range samples() {
		if s.name != "gold-to-slot" && s.name != "medium" && s.name != "widest" {
			continue
		}
		p := &s.p
		for _, mixed := range []bool{false, true} {
			label := "RS"
			if mixed {
				label = "compact"
			}
			raw := must(b, p, mixed, true, hardCap)
			b.Run(fmt.Sprintf("%s/%s/encode", s.name, label), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					var out []byte
					var err error
					if mixed {
						out, err = encodeFrame(p, true, true, hardCap)
					} else {
						out, err = wire.EncodeRelay([]*wire.Packet{p}, hardCap)
					}
					if err != nil || len(out) != len(raw) {
						b.Fatal("encode")
					}
				}
			})
			b.Run(fmt.Sprintf("%s/%s/decode", s.name, label), func(b *testing.B) {
				var src bytes.Reader
				r := bufio.NewReader(&src)
				b.ReportAllocs()
				for b.Loop() {
					src.Reset(raw)
					r.Reset(&src)
					var got *wire.Packet
					var err error
					if mixed {
						got, err = next(r, true, hardCap)
					} else {
						got, err = wire.ReadRelay(r, hardCap)
					}
					if err != nil || got.MsgID != p.MsgID {
						b.Fatal("decode")
					}
				}
			})
		}
	}
}
