package wire

import (
	"bufio"
	"encoding/binary"
	"io"
)

// 普通房定向短头 v1：两条协商控制帧本身始终使用 RS，槽位 0，正文恰好 01。
const (
	RelayOpShortOffer  uint32 = 88 // 客户端 → relay，Welcome 之后
	RelayOpShortAccept uint32 = 73 // relay → 客户端；此帧是发送队列中的切换边界
	relayShortMax             = 64 << 10
)

func relayShortFlags(f byte) bool {
	// 两个通道各有 PB / Sync / Lockstep（每种含 push 与非 push）；其他首字节保留。
	return (0x08 <= f && f <= 0x0d) || (0x10 <= f && f <= 0x15)
}

func validateRelayShort(p *Packet, maxPayload int) error {
	if p == nil || maxPayload <= 0 || !relayShortFlags(p.Flags) || p.Seq == 0 {
		return ErrInvalidPacket
	}
	if len(p.Payload) > min(maxPayload, relayShortMax) {
		return ErrPacketTooBig
	}
	return nil
}

// RelayShortEligible 只检查帧字段，不代表连接已协商或该次路由是定向的。
// 普通载荷上限须显式为正；超过短头硬顶但符合 RS 上限的帧由调用方选 RS。
func RelayShortEligible(p *Packet, maxPayload int) bool {
	return validateRelayShort(p, maxPayload) == nil
}

// EncodeRelayShort 只编码一条短帧，返回自持有的整帧；不自动尝试 RS。
func EncodeRelayShort(p *Packet, maxPayload int) ([]byte, error) {
	if err := validateRelayShort(p, maxPayload); err != nil {
		return nil, err
	}
	var head [1 + 5 + 5 + 3]byte
	head[0] = p.Flags
	h := binary.AppendUvarint(head[:1], uint64(p.MsgID))
	h = binary.AppendUvarint(h, uint64(p.Seq))
	h = binary.AppendUvarint(h, uint64(len(p.Payload)))
	out := make([]byte, len(h)+len(p.Payload))
	copy(out, h)
	copy(out[len(h):], p.Payload)
	return out, nil
}

// readShortUint 解规范的无符号 LEB128。坏的末组不再从下一字段取字节。
func readShortUint(r *bufio.Reader, width int) (uint32, error) {
	var n uint32
	for i := 0; i < width; i++ {
		b, err := r.ReadByte()
		if err != nil {
			return 0, shortTruncated(err)
		}
		if i == 4 && b > 0x0f || i != 0 && b == 0 {
			return 0, ErrInvalidPacket // u32 溢出，或冗余高零组
		}
		n |= uint32(b&0x7f) << (7 * i)
		if b&0x80 == 0 {
			return n, nil
		}
	}
	return 0, ErrInvalidPacket
}

func shortTruncated(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// ReadRelayShort 从已知帧边界读取一条短帧；首字节必须是合法数据 flags，绝不回退或扫描重同步。
func ReadRelayShort(r *bufio.Reader, maxPayload int) (*Packet, error) {
	if maxPayload <= 0 {
		return nil, ErrInvalidPacket
	}
	flags, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if !relayShortFlags(flags) {
		return nil, ErrInvalidPacket
	}
	id, err := readShortUint(r, 5)
	if err != nil {
		return nil, err
	}
	slot, err := readShortUint(r, 5)
	if err != nil {
		return nil, err
	}
	if slot == 0 {
		return nil, ErrInvalidPacket
	}
	n, err := readShortUint(r, 3)
	if err != nil {
		return nil, err
	}
	if n > uint32(min(maxPayload, relayShortMax)) {
		return nil, ErrPacketTooBig
	}
	p := &Packet{Flags: flags, MsgID: id, Seq: slot, Payload: make([]byte, int(n))}
	if _, err := io.ReadFull(r, p.Payload); err != nil {
		return nil, shortTruncated(err)
	}
	return p, nil
}
