package dualconn

import (
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/subtle"
	"encoding/binary"
	"io"

	"golang.org/x/crypto/blake2b"
	"golang.org/x/crypto/chacha20poly1305"
)

const (
	helloSize     = 128
	chunkSize     = 16 << 10
	recordHeader  = 32
	messageHeader = 32
	maxRecord     = recordHeader + messageHeader + chunkSize + 16
	helloOpen     = 1
	helloCookie   = 2
	helloConfirm  = 3
	helloReady    = 4
	linkTCP       = 1
	linkUDP       = 2
	udpControl    = 1
	udpBulk       = 2
	msgData       = 1
	msgAck        = 2
	msgPing       = 3
	msgPong       = 4
	msgSwitch     = 5
	msgClose      = 6
	laneRealtime  = 0
	laneBulk      = 1
	maxChunks     = 4096 // 一个 Session 一个方向上未读走的块数上限（两条 lane 合计）。
)

// 握手固定 128 字节，UDP cookie 应答不放大请求。双方固定服务端 X25519 公钥，
// 主密钥绑定临时公钥、服务端公钥和随机 nonce；四个方向/链路独立派生 AEAD 密钥。
// 不共用 KCP 序号或 PB Sequence 作加密 nonce。
type hello [helloSize]byte

// Open 和 Confirm 的空闲字段在旧版也受签名覆盖；Ready 使用已认证的超时高位确认协商。
const compactOffer = "RC01"
const compactReadyBit uint32 = 1 << 31

func (h *hello) offerCompact()       { copy(h[92:96], compactOffer) }
func (h *hello) offersCompact() bool { return string(h[92:96]) == compactOffer }

func (h *hello) mode() Mode { return Mode(h[5]) }
func (h *hello) valid() bool {
	if string(h[:4]) != "RH04" || h[4] < helloOpen || h[4] > helloReady || h.mode() < TCP || h.mode() > Hybrid {
		return false
	}
	// Ready 的保留位承载协商会话期限（100ms 单位）；其余握手必须为零。
	timeout := binary.BigEndian.Uint16(h[6:8])
	if h[4] == helloReady {
		return timeout > 0 && timeout <= 3000
	}
	return timeout == 0
}

func digest(size int, key []byte, parts ...[]byte) []byte {
	h, _ := blake2b.New(size, key)
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	return h.Sum(nil)
}

func masterKey(private *ecdh.PrivateKey, peer *ecdh.PublicKey, clientPublic, serverPublic, nonce []byte) ([]byte, error) {
	shared, err := private.ECDH(peer)
	if err != nil {
		return nil, ErrProtocol
	}
	return digest(32, nil, []byte("roost-dual-v4"), shared, clientPublic, serverPublic, nonce), nil
}

func (h *hello) sign(key []byte) { copy(h[96:], digest(32, key, h[:96])) }
func (h *hello) verify(key []byte) bool {
	return subtle.ConstantTimeCompare(h[96:], digest(32, key, h[:96])) == 1
}

type sessionID [16]byte

func identify(key []byte) sessionID {
	var id sessionID
	copy(id[:], digest(16, nil, key, []byte("id")))
	return id
}

// UDP 记录在共享 socket 上先按公开 ID 分发；只有 AEAD 验证成功后才接受源地址和内容。
func udpRecordSession(b []byte) (id sessionID, compact, ok bool) {
	if len(b) > 1200 {
		return id, false, false
	}
	if len(b) >= recordHeader+16 && string(b[:4]) == "RD04" && b[4] == linkUDP {
		return sessionID(b[8:24]), false, true
	}
	id, ok = compactUDPID(b)
	return id, true, ok
}

type protector struct {
	compact  bool // 握手决定，整个 Session 使用同一种记录与消息格式。
	id       sessionID
	send     [2]cipher.AEAD
	recv     [2]cipher.AEAD
	counters [2]uint64
	replay   [2]replayWindow
}

func newProtector(key []byte, server bool) *protector {
	p := &protector{id: identify(key)}
	for i, channel := range []string{"tcp", "udp"} {
		c2s, _ := chacha20poly1305.NewX(digest(32, nil, key, []byte("c2s-"+channel)))
		s2c, _ := chacha20poly1305.NewX(digest(32, nil, key, []byte("s2c-"+channel)))
		p.send[i], p.recv[i] = c2s, s2c
		if server {
			p.send[i], p.recv[i] = s2c, c2s
		}
	}
	return p
}

func (p *protector) seal(link byte, payload []byte) []byte {
	return p.sealRecord(link, 0, payload)
}

func (p *protector) sealRecord(link, flags byte, payload []byte) []byte {
	if p.compact {
		return p.sealCompactRecord(link, flags, payload)
	}
	i := int(link) - 1
	if p.counters[i] == ^uint64(0) {
		return nil
	}
	p.counters[i]++
	b := make([]byte, recordHeader, recordHeader+len(payload)+16)
	copy(b, "RD04")
	b[4] = link
	b[5] = flags
	copy(b[8:24], p.id[:])
	binary.BigEndian.PutUint64(b[24:32], p.counters[i])
	var nonce [24]byte
	copy(nonce[16:], b[24:32])
	return p.send[i].Seal(b, nonce[:], payload, b)
}

func (p *protector) open(link byte, packet []byte) ([]byte, bool) {
	if p.compact {
		return p.openCompactRecord(link, packet)
	}
	if len(packet) < recordHeader+16 || len(packet) > maxRecord || string(packet[:4]) != "RD04" || packet[4] != link || packet[6] != 0 || packet[7] != 0 || string(packet[8:24]) != string(p.id[:]) {
		return nil, false
	}
	i := int(link) - 1
	seq := binary.BigEndian.Uint64(packet[24:32])
	if !p.replay[i].allows(seq) {
		return nil, false
	}
	var nonce [24]byte
	copy(nonce[16:], packet[24:32])
	b, err := p.recv[i].Open(nil, nonce[:], packet[recordHeader:], packet[:recordHeader])
	if err != nil {
		return nil, false
	}
	p.replay[i].add(seq)
	return b, true
}

// 防重放只在 AEAD 校验后推进。丢弃很旧的 UDP 包由 KCP 重传恢复；TCP/UDP 窗口互不挤占。
type replayWindow struct {
	high uint64
	seen [1024]uint64
}

func (w *replayWindow) allows(n uint64) bool {
	return n != 0 && (n > w.high || w.high-n < uint64(len(w.seen))) && w.seen[n%uint64(len(w.seen))] != n
}
func (w *replayWindow) add(n uint64) {
	w.seen[n%uint64(len(w.seen))] = n
	if n > w.high {
		w.high = n
	}
}

type message struct {
	kind     byte
	epoch    uint32
	seq, ack uint64
	payload  []byte
	lane     byte
	more     bool // 同一次 WriteMessage 还有后续块；跨通道只交付完整消息。
	// held 是接收窗口：发出方在本 lane 已确认（<= ack）但应用还没读走的块数，
	// 包括还没拼成完整消息的前缀。对端据此得出 ack-held 之前的块已被读走，
	// 已确认未读的块与未确认块合计不能超过协商的 MaxBufferedBytes / 4096 块。
	held uint32
}

func encodeMessage(m message) []byte {
	b := make([]byte, messageHeader+len(m.payload))
	b[0] = m.kind
	b[1] = m.lane
	if m.more {
		b[2] = 1
	}
	binary.BigEndian.PutUint32(b[4:8], m.epoch)
	binary.BigEndian.PutUint64(b[8:16], m.seq)
	binary.BigEndian.PutUint64(b[16:24], m.ack)
	binary.BigEndian.PutUint32(b[24:28], uint32(len(m.payload)))
	binary.BigEndian.PutUint32(b[28:32], m.held)
	copy(b[messageHeader:], m.payload)
	return b
}
func decodeMessage(b []byte) (message, error) {
	if len(b) < messageHeader || len(b) > messageHeader+chunkSize || b[0] < msgData || b[0] > msgClose || b[1] > laneBulk || b[2] > 1 || b[3] != 0 || int(binary.BigEndian.Uint32(b[24:28])) != len(b)-messageHeader {
		return message{}, ErrProtocol
	}
	m := message{kind: b[0], epoch: binary.BigEndian.Uint32(b[4:8]), seq: binary.BigEndian.Uint64(b[8:16]), ack: binary.BigEndian.Uint64(b[16:24]), payload: b[messageHeader:], lane: b[1], more: b[2] != 0, held: binary.BigEndian.Uint32(b[28:32])}
	if m.epoch < 1 || m.epoch > 2 || uint64(m.held) > m.ack || m.held > maxChunks || (m.kind == msgData && (m.seq == 0 || len(m.payload) == 0)) || (m.kind != msgData && (m.seq != 0 || len(m.payload) != 0 || m.more)) {
		return message{}, ErrProtocol
	}
	return m, nil
}

func (p *protector) encodeMessage(m message) []byte {
	if p.compact {
		return appendCompactMessage(nil, m)
	}
	return encodeMessage(m)
}

func (p *protector) decodeMessage(b []byte) (message, error) {
	if p.compact {
		return decodeCompactMessage(b)
	}
	return decodeMessage(b)
}

func readRecord(r io.Reader) ([]byte, error) { return readRecordAtLeast(r, recordHeader+16) }

func (p *protector) readRecord(r io.Reader) ([]byte, error) {
	if p.compact {
		return readRecordAtLeast(r, compactRecordPrefix+1+16)
	}
	return readRecord(r)
}

func readRecordAtLeast(r io.Reader, minimum uint32) ([]byte, error) {
	var size [4]byte
	if _, err := io.ReadFull(r, size[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(size[:])
	if n < minimum || n > maxRecord {
		return nil, ErrProtocol
	}
	b := make([]byte, int(n))
	_, err := io.ReadFull(r, b)
	return b, err
}
func writeAll(w io.Writer, b []byte) error {
	for len(b) != 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}
func writeRecord(w io.Writer, b []byte) error {
	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(b)))
	if tcp, ok := w.(*trackedTCP); ok {
		return tcp.writeRecord(size[:], b)
	}
	if err := writeAll(w, size[:]); err != nil {
		return err
	}
	return writeAll(w, b)
}
