package relay

import (
	"encoding/binary"
	"io"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// FC1 控制帧都用 RS、外槽 0。id 只在控制通道有这些含义，业务正文始终不透明。
const (
	frameHello             = "FC1\n"
	frameBegin      uint32 = 74
	frameCut        uint32 = 75
	frameKey        uint32 = 76
	frameInput      uint32 = 89
	frameCheckpoint uint32 = 90
	frameSync       uint32 = 91
	frameCutHeader         = 18
	frameItemHeader        = 14
)

type frameItem struct {
	slot, seq, msg uint32
	body           []byte
}

func frameRS(op uint32, payload []byte) []byte {
	// Fixed valid control flags/op/slot; the limit is exactly the prepared payload.
	b, err := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Payload: payload}}, len(payload))
	if err != nil {
		panic(err)
	}
	return b
}

func framePair(timeline, n uint64) []byte {
	return binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(make([]byte, 0, 21), timeline), n)
}

func encodeFrameBegin(timeline, base uint64, hz int, next uint32) []byte {
	return binary.BigEndian.AppendUint32(append(framePair(timeline, base), byte(hz)), next)
}

func encodeFrameCut(timeline, n uint64, entries []frameItem, size int) []byte {
	p := make([]byte, 0, frameCutHeader+size)
	p = binary.BigEndian.AppendUint64(p, timeline)
	p = binary.BigEndian.AppendUint64(p, n)
	p = binary.BigEndian.AppendUint16(p, uint16(len(entries)))
	for _, e := range entries {
		p = binary.BigEndian.AppendUint32(p, e.slot)
		p = binary.BigEndian.AppendUint32(p, e.seq)
		p = binary.BigEndian.AppendUint32(p, e.msg)
		p = binary.BigEndian.AppendUint16(p, uint16(len(e.body)))
		p = append(p, e.body...)
	}
	return frameRS(frameCut, p)
}

// Already bounded by MaxPayloadBytes at the outer frame header. Drain without allocating
// a business payload and correlate TooBig to the uint32 input seq or uint64 checkpoint frame.
func (c *conn) discardOversizedFrame(h wire.Header) error {
	if _, err := c.reader.Discard(wire.HeaderSize); err != nil {
		return err
	}
	var prefix [16]byte
	if _, err := io.ReadFull(c.reader, prefix[:]); err != nil {
		return err
	}
	if _, err := c.reader.Discard(int(h.PayloadSize) - 16); err != nil {
		return err
	}
	n := binary.BigEndian.Uint64(prefix[8:])
	if h.MsgID == frameInput {
		n = uint64(binary.BigEndian.Uint32(prefix[8:]))
	}
	rejectFrame(c, h.MsgID, wire.RelayRejectTooBig, n)
	return nil
}

func rejectFrame(c *conn, op uint32, code wire.RelayRejectCode, seq uint64) {
	c.enqueueClock(frameRS(wire.RelayOpRejected, wire.EncodeRelayRejected(wire.RelayRejected{Op: op, Code: code, Seq: seq})))
}
