package wire_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// DL1 的金样是正文，不是 RS 包。始终从文件中读测试字节，不能只测自编码自解码。
func TestDeliveryProtocolGolden(t *testing.T) {
	const large uint64 = 9007199254740993 // JS Number 已不能精确表示的第一个正整数
	cases := []struct {
		name string
		kind uint8
		meta wire.DeliveryMeta
		body []byte
	}{
		{"intent", wire.DeliveryIntent, wire.DeliveryMeta{Request: "i-1", Msg: 101}, []byte{0, 0xff, 0x80}},
		{"event", wire.DeliveryEvent, wire.DeliveryMeta{Request: "e-1", Stream: "play", Ref: "i-1", Msg: 202, From: 3, Epoch: 7, Cursor: large}, []byte{0x80, 0, 1, 0xff}},
		{"latest", wire.DeliveryLatest, wire.DeliveryMeta{Key: "球7:1/位置", Msg: math.MaxUint32, Target: math.MaxUint32, Version: math.MaxUint64, After: large + 2}, []byte{1, 'R', 'S'}},
		{"delta", wire.DeliveryDelta, wire.DeliveryMeta{Key: "ball:7:1/pose", Group: "blue", Msg: 203, Version: large, Base: large - 1}, []byte{0xaf}},
		{"transient", wire.DeliveryTransient, wire.DeliveryMeta{Msg: 204, TTL: math.MaxUint32}, []byte{0}},
		{"applied", wire.DeliveryApplied, wire.DeliveryMeta{Stream: "play", Cursor: math.MaxUint64}, nil},
		{"resume", wire.DeliveryResume, wire.DeliveryMeta{Stream: "play", Cursor: large}, nil},
		{"group", wire.DeliveryGroup, wire.DeliveryMeta{Group: "blue", Slots: []uint32{1, 3, math.MaxUint32}}, nil},
		{"checkpoint", wire.DeliveryCheckpoint, wire.DeliveryMeta{Stream: "play", Epoch: large, Cursor: 42, Generation: math.MaxUint64}, []byte{0, '{', 0xff, 0, '}'}},
		{"ready", wire.DeliveryReady, wire.DeliveryMeta{Epoch: 9, Cursor: 42, Generation: 2}, nil},
		{"query", wire.DeliveryQuery, wire.DeliveryMeta{Request: "e-1"}, nil},
		{"receipt", wire.DeliveryReceipt, wire.DeliveryMeta{Request: "e-1", Stream: "play", Code: "committed", Cursor: 42}, nil},
		{"reject_intent", wire.DeliveryRejectIntent, wire.DeliveryMeta{Ref: "i-2", From: 3, Epoch: 9}, nil},
		{"need_full", wire.DeliveryNeedFull, wire.DeliveryMeta{Key: "ball:7:1/pose", Msg: 203, Version: 12}, nil},
	}
	data, err := os.ReadFile("../spec/relay-delivery.json")
	if err != nil {
		t.Fatal(err)
	}
	var entries []struct {
		Name string `json:"name"`
		Hex  string `json:"hex"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(cases) {
		t.Fatalf("got %d shared vectors, want %d", len(entries), len(cases))
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			entry := entries[i]
			if entry.Name != tc.name {
				t.Fatalf("vector %d name %q, want %q", i, entry.Name, tc.name)
			}
			gold, err := hex.DecodeString(entry.Hex)
			if err != nil {
				t.Fatal(err)
			}
			got, err := wire.DecodeDelivery(gold)
			if err != nil || got.Kind != tc.kind || !reflect.DeepEqual(got.Meta, tc.meta) || !bytes.Equal(got.Body, tc.body) {
				t.Fatalf("golden decode: %+v, %v", got, err)
			}
			enc, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: tc.kind, Meta: tc.meta, Body: tc.body})
			if err != nil || !bytes.Equal(enc, gold) {
				t.Fatalf("golden encode: %x, %v\nwant %x", enc, err, gold)
			}
		})
	}
	if wire.RelayOpDeliveryUp != 86 || wire.RelayOpDeliveryDown != 71 {
		t.Fatal("incorrect DL1 RS control opcodes")
	}
}

func TestDeliveryOuterRelayBudget(t *testing.T) {
	// RS 的部署上限要计算整份 DL1 正文，而不是只计算它里面的玩法 body。
	for _, op := range []uint32{wire.RelayOpDeliveryUp, wire.RelayOpDeliveryDown} {
		dl1, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Msg: 7}, Body: []byte{0xff}})
		if err != nil {
			t.Fatal(err)
		}
		packets := []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Seq: 0, Payload: dl1}}
		raw, err := wire.EncodeRelay(packets, len(dl1))
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := wire.DecodeRelay(raw, len(dl1))
		if err != nil || len(parsed) != 1 || parsed[0].Flags != wire.FlagRelayControl || parsed[0].MsgID != op || parsed[0].Seq != 0 || !bytes.Equal(parsed[0].Payload, dl1) {
			t.Fatalf("RS/DL1 frame mismatch: %+v, %v", parsed, err)
		}
		if _, err := wire.EncodeRelay(packets, len(dl1)-1); !errors.Is(err, wire.ErrPacketTooBig) {
			t.Errorf("RS did not count DL1 envelope on write: %v", err)
		}
		if _, err := wire.DecodeRelay(raw, len(dl1)-1); !errors.Is(err, wire.ErrPacketTooBig) {
			t.Errorf("RS did not count DL1 envelope on read: %v", err)
		}
	}
}

// 手写 DL1 envelope：反例不得由 EncodeDelivery 先行校验或规范化。
func dl1Frame(meta string, body ...byte) []byte {
	b := make([]byte, 4+len(meta)+len(body))
	b[0], b[1] = 1, 2
	binary.BigEndian.PutUint16(b[2:4], uint16(len(meta)))
	copy(b[4:], meta)
	copy(b[4+len(meta):], body)
	return b
}

func expectInvalidDL1(t *testing.T, b []byte) {
	t.Helper()
	got, err := wire.DecodeDelivery(b)
	if !errors.Is(err, wire.ErrInvalidPacket) || !reflect.DeepEqual(got, wire.DeliveryMessage{}) {
		t.Fatalf("bad DL1 accepted or partially decoded (prefix %.96x): %+v, %v", b, got, err)
	}
}

func TestDeliveryRejectsMalformedEnvelope(t *testing.T) {
	for _, b := range [][]byte{nil, {1}, {1, 1}, {1, 1, 0}, {1, 1, 0, 0}, {1, 1, 0, 3, '{', '}'}, {1, 1, 0xff, 0xff},
		{0, 1, 0, 2, '{', '}'}, {2, 1, 0, 2, '{', '}'}, {1, 0, 0, 2, '{', '}'}, {1, 15, 0, 2, '{', '}'}, {1, 255, 0, 2, '{', '}'},
		{'R', 'S', 2, wire.FlagRelayControl}} {
		expectInvalidDL1(t, b)
	}
	for _, kind := range []uint8{0, 15, 255} {
		if b, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind}); !errors.Is(err, wire.ErrInvalidPacket) || b != nil {
			t.Errorf("encoded unknown kind %d: %x, %v", kind, b, err)
		}
	}
}

func TestDeliveryMetadataSyntax(t *testing.T) {
	for _, text := range []string{
		"", " ", "null", "[]", "42", `"{}"`, `{} {}`, `{}true`, `{}x`, `{`, `{"key":"x",}`, `{"key":}`, `{"key":"unterminated}`,
		`{"extra":0}`, `{"Request":"r"}`, `{"request":"r","request":"r"}`, `{"msg":1,"m\u0073g":2}`,
		`{"slots":[],"slots":[]}`, `{"__proto__":{}}`, `{"key":"\ud800"}`, `{"key":"\udfff"}`, `{"key":"\ud800\u0041"}`,
		"{\"key\":\"\xff\"}", "{\"key\":\"\xed\xa0\x80\"}", "{\"\xc3\":0}", "\xef\xbb\xbf{}", `{"target":1,"group":"blue"}`,
	} {
		expectInvalidDL1(t, dl1Frame(text))
	}
	// null 不等于缺席；数值字段和数组元素不能经 float64 或字符串的宽松转换。
	fields := []struct {
		names []string
		bad   []string
	}{
		{[]string{"request", "stream", "key", "group", "code", "ref"}, []string{"null", "1", "false", "{}", "[]"}},
		{[]string{"msg", "target", "from", "ttl"}, []string{"null", `"1"`, "false", "0.0", "1e0", "-1", "-0", "4294967296", "{}", "[]"}},
		{[]string{"epoch", "cursor", "version", "base", "after", "generation"}, []string{"null", "0", "9007199254740993", `""`, `"01"`, `"00"`, `"+1"`, `"-1"`, `"-0"`, `" 1"`, `"1 "`, `"１"`, `"1.0"`, `"1e0"`, `"18446744073709551616"`, "false", "{}", "[]"}},
		{[]string{"slots"}, []string{"null", `"[1]"`, "1", "{}", "[null]", "[1,null]", `["1"]`, "[1.0]", "[1e0]", "[-1]", "[4294967296]", "[[1]]", "[true]"}},
	}
	for _, group := range fields {
		for _, name := range group.names {
			for _, val := range group.bad {
				expectInvalidDL1(t, dl1Frame(fmt.Sprintf(`{%q:%s}`, name, val)))
			}
		}
	}
}

func TestDeliveryCanonicalMetadata(t *testing.T) {
	// 相同请求重排成员、变换合法转义/空白、显式给出零值，不影响 Go 的稳定编码。
	meta := " \r\n" + `{"cursor":"\u0030","msg":7,"r\u0065quest":"\ud83d\ude80","ttl":0,"target":0,"slots":[],"ref":""}` + " \t"
	b := dl1Frame(meta, 0xff, 0, '}', 0xc3, 0)
	got, err := wire.DecodeDelivery(b)
	if err != nil {
		t.Fatal(err)
	}
	if got.Meta.Request != "🚀" || got.Meta.Msg != 7 || got.Meta.Cursor != 0 || len(got.Meta.Slots) != 0 {
		t.Fatalf("wrong metadata: %+v", got.Meta)
	}
	b[len(b)-1] = 0xfa
	wantBody := []byte{0xff, 0, '}', 0xc3, 0}
	if !bytes.Equal(got.Body, wantBody) {
		t.Fatalf("body was decoded as text or aliases input: %x", got.Body)
	}
	out, err := wire.EncodeDelivery(got)
	want := dl1Frame(`{"request":"🚀","msg":7}`, wantBody...)
	if err != nil || !bytes.Equal(want, out) {
		t.Fatalf("canonical metadata mismatch: %x != %x (%v)", out, want, err)
	}
	got.Body[0] = 0
	if !bytes.Equal(out, want) {
		t.Fatal("encoded body aliases input")
	}
	if got, err := wire.DecodeDelivery(dl1Frame(`{}`)); err != nil || !reflect.DeepEqual(got.Meta, wire.DeliveryMeta{}) {
		t.Fatalf("omitted members: %+v, %v", got, err)
	}
}

func TestDeliveryMetadataLength(t *testing.T) {
	const maxMeta = 4096
	// 按 UTF-8 字节数而非字符数检查 4096 边界。正文可以超过 4 KiB。
	key := strings.Repeat("球", 1300) + strings.Repeat("a", maxMeta-len(`{"key":""}`)-1300*3)
	for _, extra := range []string{"", "x"} {
		text := `{"key":"` + key + extra + `"}`
		body := bytes.Repeat([]byte{0xff}, 9000)
		b := dl1Frame(text, body...)
		enc, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: wire.DeliveryMeta{Key: key + extra}, Body: body})
		if extra == "" {
			if err != nil || !bytes.Equal(enc, b) || binary.BigEndian.Uint16(enc[2:]) != maxMeta {
				t.Fatalf("encode at 4096 bytes: len %d, %v", len(enc), err)
			}
			got, err := wire.DecodeDelivery(b)
			if err != nil || got.Meta.Key != key || !bytes.Equal(got.Body, body) {
				t.Fatalf("decode at 4096 bytes: %v", err)
			}
		} else {
			if !errors.Is(err, wire.ErrInvalidPacket) || enc != nil {
				t.Errorf("encoded 4097 bytes of metadata: %v", err)
			}
			expectInvalidDL1(t, b)
		}
	}
	for _, meta := range []wire.DeliveryMeta{
		{Request: "\xff"}, {Stream: "\xff"}, {Key: "\xff"}, {Group: "\xff"}, {Code: "\xff"}, {Ref: "\xff"},
		{Target: 2, Group: "blue"}, {Slots: make([]uint32, maxMeta)}, {Request: strings.Repeat("\x00", maxMeta)},
	} {
		if enc, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryEvent, Meta: meta}); !errors.Is(err, wire.ErrInvalidPacket) || enc != nil {
			t.Errorf("encoded invalid metadata: len %d, %v", len(enc), err)
		}
	}
}
