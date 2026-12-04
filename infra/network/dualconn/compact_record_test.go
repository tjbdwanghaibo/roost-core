package dualconn

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"
)

func TestCompactWireSharedVectors(t *testing.T) {
	// C++ 插件使用相同的固定向量，包含跨字节边界的三个字段。
	m := message{kind: msgData, epoch: 2, lane: laneBulk, more: true, seq: 128, ack: 16384, held: 3, payload: []byte{0xab}}
	if got := hex.EncodeToString(appendCompactMessage(nil, m)); got != "39800180800103ab" {
		t.Fatalf("message %s", got)
	}
	for _, tc := range []struct {
		link, flags byte
		prefix      string
	}{
		{linkTCP, 0, "5244303501008001"},
		{linkUDP, udpControl, "524430350201000102030405060708090a0b0c0d0e0f8001"},
	} {
		key := bytes.Repeat([]byte{0x26}, 32)
		writer, reader := newProtector(key, false), newProtector(key, true)
		for i := range writer.id {
			writer.id[i] = byte(i)
			reader.id[i] = byte(i)
		}
		writer.counters[tc.link-1] = 127
		msg := appendCompactMessage(nil, m)
		packet := writer.sealCompactRecord(tc.link, tc.flags, msg)
		header, err := hex.DecodeString(tc.prefix)
		if err != nil || !bytes.HasPrefix(packet, header) || len(packet) != len(header)+len(msg)+16 {
			t.Fatalf("record %x", packet)
		}
		changed := bytes.Clone(packet)
		changed[len(header)-1] ^= 2
		if _, ok := reader.openCompactRecord(tc.link, changed); ok {
			t.Fatal("unauthenticated counter accepted")
		}
		got, ok := reader.openCompactRecord(tc.link, packet)
		if !ok || !bytes.Equal(got, msg) {
			t.Fatal("original record was lost")
		}
		if _, ok := reader.openCompactRecord(tc.link, packet); ok {
			t.Fatal("record delivered twice")
		}
		writer.counters[tc.link-1] = math.MaxUint64 - 1
		last := writer.sealCompactRecord(tc.link, tc.flags, msg)
		if _, ok := reader.openCompactRecord(tc.link, last); !ok {
			t.Fatal("largest valid counter rejected")
		}
		if writer.sealCompactRecord(tc.link, tc.flags, msg) != nil {
			t.Fatal("counter wrapped")
		}
	}
}

func TestCompactMessageSizeAndCanonicalEncoding(t *testing.T) {
	for _, tc := range []struct {
		seq, ack uint64
		size     int
	}{
		{1, 1, 4}, {127, 127, 4}, {128, 128, 6}, {16383, 16383, 6}, {16384, 16384, 8}, {math.MaxUint64, math.MaxUint64, 22},
	} {
		m := message{kind: msgData, epoch: 1, seq: tc.seq, ack: tc.ack, payload: []byte{0x11}}
		b := appendCompactMessage(nil, m)
		if len(b)-len(m.payload) != tc.size {
			t.Fatalf("header for seq=%d ack=%d: %d bytes", tc.seq, tc.ack, len(b)-1)
		}
		got, err := decodeCompactMessage(b)
		if err != nil || got.seq != m.seq || got.ack != m.ack {
			t.Fatalf("roundtrip: %v", err)
		}
	}
	for _, b := range [][]byte{
		{msgData, 0x81, 0x00, 0x00, 0x00, 0x11}, // non-minimal seq
		{msgAck, 0x80, 0x00, 0x00},              // non-minimal ack
		{msgAck, 0x00, 0x80, 0x00},              // non-minimal held
		append([]byte{msgAck}, bytes.Repeat([]byte{0xff}, 11)...),
		{msgAck, 0, 1}, {msgClose | 32, 0, 0},
	} {
		if _, err := decodeCompactMessage(b); err == nil {
			t.Fatalf("accepted %x", b)
		}
	}
}
