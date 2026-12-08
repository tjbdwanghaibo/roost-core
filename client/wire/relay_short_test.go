package wire_test

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"
	"testing/iotest"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func TestRelayShortSharedGolden(t *testing.T) {
	var fixture struct {
		Version   int      `json:"version"`
		OfferHex  string   `json:"offer_hex"`
		AcceptHex string   `json:"accept_hex"`
		Invalid   []string `json:"invalid_hex"`
		Valid     []struct {
			Name     string `json:"name"`
			Flags    byte   `json:"flags"`
			ID       uint32 `json:"msg_id"`
			Slot     uint32 `json:"slot"`
			BodyHex  string `json:"body_hex"`
			FrameHex string `json:"frame_hex"`
		} `json:"valid"`
	}
	b, err := os.ReadFile("../spec/relay-short-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &fixture); err != nil || fixture.Version != 1 || len(fixture.Valid) == 0 || len(fixture.Invalid) == 0 {
		t.Fatalf("invalid SH1 fixture: %v", err)
	}
	for op, want := range map[uint32]string{wire.RelayOpShortOffer: fixture.OfferHex, wire.RelayOpShortAccept: fixture.AcceptHex} {
		data, err := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Payload: []byte{1}}}, 1)
		if err != nil || hex.EncodeToString(data) != want {
			t.Fatalf("control %d: got %x (%v), want %s", op, data, err, want)
		}
	}
	decode := func(s string) []byte {
		t.Helper()
		b, err := hex.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, v := range fixture.Valid {
		t.Run(v.Name, func(t *testing.T) {
			p := &wire.Packet{Flags: v.Flags, MsgID: v.ID, Seq: v.Slot, Payload: decode(v.BodyHex)}
			data, err := wire.EncodeRelayShort(p, 65536)
			if !wire.RelayShortEligible(p, 65536) || err != nil || !bytes.Equal(data, decode(v.FrameHex)) {
				t.Fatalf("encode: %x, %v", data, err)
			}
			r := bufio.NewReader(iotest.OneByteReader(bytes.NewReader(data)))
			got, err := wire.ReadRelayShort(r, 65536)
			if err != nil || got.Flags != p.Flags || got.MsgID != p.MsgID || got.Seq != p.Seq || !bytes.Equal(got.Payload, p.Payload) {
				t.Fatalf("decode: %+v, %v", got, err)
			}
			if _, err := wire.ReadRelayShort(r, 65536); err != io.EOF {
				t.Fatalf("after frame: %v", err)
			}
			for cut := 1; cut < len(data); cut++ {
				p, err := wire.ReadRelayShort(bufio.NewReader(bytes.NewReader(data[:cut])), 65536)
				if p != nil || err != io.ErrUnexpectedEOF {
					t.Fatalf("cut %d: %+v, %v", cut, p, err)
				}
			}
		})
	}
	for _, raw := range fixture.Invalid {
		if p, err := wire.ReadRelayShort(bufio.NewReader(bytes.NewReader(decode(raw))), 65536); p != nil || err == nil {
			t.Fatalf("accepted %s: %+v", raw, p)
		}
	}
}

func TestRelayShortLimitsAndFlags(t *testing.T) {
	for f := range 256 {
		p := &wire.Packet{Flags: byte(f), MsgID: 0, Seq: 1}
		valid := (8 <= f && f <= 13) || (16 <= f && f <= 21)
		if eligible := wire.RelayShortEligible(p, 1); eligible != valid {
			t.Fatalf("flags %02x: eligible=%t", f, eligible)
		}
		if _, err := wire.EncodeRelayShort(p, 1); (err == nil) != valid {
			t.Fatalf("encode flags %02x: %v", f, err)
		}
		if _, err := wire.ReadRelayShort(bufio.NewReader(bytes.NewReader([]byte{byte(f), 0, 1, 0})), 1); (err == nil) != valid {
			t.Fatalf("decode flags %02x: %v", f, err)
		}
	}
	p := &wire.Packet{Flags: wire.FlagRelayRoom, Seq: 1, Payload: make([]byte, 65536)}
	data, err := wire.EncodeRelayShort(p, 100000)
	if err != nil || len(data) != 65536+6 {
		t.Fatalf("at hard cap: %d, %v", len(data), err)
	}
	p.Payload[0] = 7
	q, err := wire.ReadRelayShort(bufio.NewReader(bytes.NewReader(data)), 65536)
	if err != nil || len(q.Payload) != 65536 || q.Payload[0] != 0 {
		t.Fatalf("at cap / encoder ownership: %v", err)
	}
	data[6] = 8
	if q.Payload[0] != 0 {
		t.Fatal("decoded packet aliases input")
	}
	for _, size := range []int{65535, 100000} {
		p.Payload = make([]byte, min(size, 65536)+1)
		if _, err := wire.EncodeRelayShort(p, size); !errors.Is(err, wire.ErrPacketTooBig) || wire.RelayShortEligible(p, size) {
			t.Fatalf("encode over cap %d: %v", size, err)
		}
	}
	// 已知超上限，无正文也必须立即报 TooBig（不能分配后等 EOF）。
	for _, tc := range []struct {
		n     []byte
		limit int
	}{{[]byte{2}, 1}, {[]byte{0x81, 0x80, 4}, 100000}} {
		head := append([]byte{8, 0, 1}, tc.n...)
		if _, err := wire.ReadRelayShort(bufio.NewReader(bytes.NewReader(head)), tc.limit); !errors.Is(err, wire.ErrPacketTooBig) {
			t.Fatalf("length %x limit %d: %v", tc.n, tc.limit, err)
		}
	}
	for _, tc := range []struct {
		p     *wire.Packet
		limit int
	}{{nil, 1}, {&wire.Packet{Flags: 8}, 1}, {&wire.Packet{Flags: 8, Seq: 1}, 0}} {
		if _, err := wire.EncodeRelayShort(tc.p, tc.limit); !errors.Is(err, wire.ErrInvalidPacket) || wire.RelayShortEligible(tc.p, tc.limit) {
			t.Fatalf("eligible invalid packet %+v limit %d: %v", tc.p, tc.limit, err)
		}
	}
}
