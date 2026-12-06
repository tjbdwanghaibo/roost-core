package dualconn

import (
	"encoding/binary"
	"io"
)

// QUIC stream 和备用 TLS/TCP 都以两字节长度分隔消息。KCP 使用相同消息体，
// 自身已有消息边界，因此不再写入长度。
const maxQUICFrame = compactHeaderLimit + chunkSize

func appendQUICFrame(m message) []byte {
	b := make([]byte, 2, 2+compactHeaderLimit+len(m.payload))
	b = appendCompactMessage(b, m)
	binary.BigEndian.PutUint16(b, uint16(len(b)-2))
	return b
}

func readQUICFrame(r io.Reader) (message, error) {
	var size [2]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return message{}, err
	}
	n := int(binary.BigEndian.Uint16(size[:]))
	if n < 3 || n > maxQUICFrame {
		return message{}, ErrProtocol
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return message{}, err
	}
	return decodeCompactMessage(b)
}
