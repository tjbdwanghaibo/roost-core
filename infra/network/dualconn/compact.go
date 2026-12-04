package dualconn

import "encoding/binary"

// compactHeaderLimit 给三个整数都保留最大编码空间。内存预算仍按原 32 字节
// 逐块计费，避免同一条业务消息因选择不同承载而改变准入或背压。
const compactHeaderLimit = 1 + 3*binary.MaxVarintLen64

func appendCompactMessage(dst []byte, m message) []byte {
	flags := m.kind | m.lane<<3 | byte(m.epoch-1)<<4
	if m.more {
		flags |= 1 << 5
	}
	if dst == nil {
		dst = make([]byte, 0, compactHeaderLimit+len(m.payload))
	}
	dst = append(dst, flags)
	if m.kind == msgData {
		dst = binary.AppendUvarint(dst, m.seq)
	}
	dst = binary.AppendUvarint(dst, m.ack)
	dst = binary.AppendUvarint(dst, uint64(m.held))
	return append(dst, m.payload...)
}

// 整数只接受唯一最短 ULEB128。含多余高位零、溢出或截断时返回 count=0。
func compactUint(b []byte) (uint64, int) {
	value, n := binary.Uvarint(b)
	if n <= 0 || (n > 1 && b[n-1] == 0) {
		return 0, 0
	}
	return value, n
}

func decodeCompactMessage(b []byte) (message, error) {
	if len(b) < 3 || len(b) > compactHeaderLimit+chunkSize {
		return message{}, ErrProtocol
	}
	flags := b[0]
	m := message{kind: flags & 7, lane: flags >> 3 & 1, epoch: uint32(flags>>4&1) + 1, more: flags&(1<<5) != 0}
	if flags>>6 != 0 || m.kind < msgData || m.kind > msgClose {
		return message{}, ErrProtocol
	}
	b = b[1:]
	if m.kind == msgData {
		seq, n := compactUint(b)
		if n == 0 || seq == 0 {
			return message{}, ErrProtocol
		}
		m.seq, b = seq, b[n:]
	}
	ack, n := compactUint(b)
	if n == 0 {
		return message{}, ErrProtocol
	}
	b = b[n:]
	held, n := compactUint(b)
	if n == 0 || held > ack || held > maxChunks {
		return message{}, ErrProtocol
	}
	m.ack, m.held, m.payload = ack, uint32(held), b[n:]
	if m.kind == msgData {
		if len(m.payload) == 0 || len(m.payload) > chunkSize {
			return message{}, ErrProtocol
		}
	} else if len(m.payload) != 0 || m.more {
		return message{}, ErrProtocol
	}
	return m, nil
}
