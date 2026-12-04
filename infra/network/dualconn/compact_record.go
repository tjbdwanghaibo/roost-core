package dualconn

import "encoding/binary"

const compactRecordMagic = "RD05"
const compactRecordPrefix = 6 // magic、link 和 flags
const compactUDPCounter = compactRecordPrefix + len(sessionID{})

// 共享 UDP listener 按完整的 Session ID 查表；TCP 已经绑定 Session，省去该字段。
// 查表只负责分发，收端仍须验证 AEAD 才能推进防重放窗口或确认消息。
func compactUDPID(packet []byte) (sessionID, bool) {
	if len(packet) < compactUDPCounter+1+16 || len(packet) > 1200 ||
		string(packet[:4]) != compactRecordMagic || packet[4] != linkUDP || packet[5] > udpBulk {
		return sessionID{}, false
	}
	return sessionID(packet[compactRecordPrefix:compactUDPCounter]), true
}

func (p *protector) sealCompactRecord(link, flags byte, payload []byte) []byte {
	index := int(link) - 1
	if p.counters[index] == ^uint64(0) {
		return nil
	}
	p.counters[index]++
	counter := p.counters[index]
	cipher := p.send[index]
	// 最坏 UDP 头为 32 字节，与原 KCP MTU 和现有缓存上限一致。
	b := make([]byte, 0, recordHeader+len(payload)+cipher.Overhead())
	b = append(b, compactRecordMagic...)
	b = append(b, link, flags)
	if link == linkUDP {
		b = append(b, p.id[:]...)
	}
	b = binary.AppendUvarint(b, counter)
	var nonce [24]byte
	binary.BigEndian.PutUint64(nonce[16:], counter)
	return cipher.Seal(b, nonce[:], payload, b)
}

func (p *protector) openCompactRecord(link byte, packet []byte) ([]byte, bool) {
	if len(packet) < compactRecordPrefix+1+16 || len(packet) > maxRecord ||
		string(packet[:4]) != compactRecordMagic || packet[4] != link {
		return nil, false
	}
	offset := compactRecordPrefix
	switch link {
	case linkUDP:
		id, ok := compactUDPID(packet)
		if !ok || id != p.id {
			return nil, false
		}
		offset = compactUDPCounter
	case linkTCP:
		if packet[5] != 0 {
			return nil, false
		}
	default:
		return nil, false
	}
	index := int(link) - 1
	cipher := p.recv[index]
	bodyEnd := len(packet) - cipher.Overhead()
	counter, n := compactUint(packet[offset:bodyEnd])
	if n == 0 || !p.replay[index].allows(counter) {
		return nil, false
	}
	header := packet[:offset+n]
	var nonce [24]byte
	binary.BigEndian.PutUint64(nonce[16:], counter)
	payload, err := cipher.Open(nil, nonce[:], packet[len(header):], header)
	if err != nil {
		return nil, false
	}
	p.replay[index].add(counter)
	return payload, true
}
