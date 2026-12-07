package dualconn

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"encoding/binary"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

const (
	roamMagic            = "RM01"
	roamReadyBit  uint32 = 1 << 30
	roamOpen             = 1
	roamChallenge        = 2
	roamConfirm          = 3
	roamReady            = 4
	standbyRole          = 1
)

type kcpRoam struct {
	key    []byte
	id     sessionID
	server bool
	dial   func(context.Context, *net.UDPAddr, time.Duration) error
	repair atomic.Pointer[roamStandbyRepair]

	// Gate 只保留已确认的一代。同一 UDP confirm 的重传只重新发 Ready。
	mu        sync.Mutex
	committed uint64
	lastUDP   roamPacket
	peer      string
	standby   bool
	host      string // listener.mu 保护的 Session 配额归属。
}

func newKCPRoam(sessionKey []byte, server bool) *kcpRoam {
	return &kcpRoam{key: digest(32, sessionKey, []byte("roost-kcp-roam/1")), id: identify(sessionKey), server: server}
}

type roamPacket [helloSize]byte

func (p *roamPacket) generation() uint64 { return binary.BigEndian.Uint64(p[24:32]) }
func (p *roamPacket) sign(key []byte)    { copy(p[96:], digest(32, key, p[:96])) }

func (p *roamPacket) valid(key []byte, link byte) bool {
	if string(p[:4]) != roamMagic || p[4] < roamOpen || p[4] > roamReady || p[5] != link ||
		p[6] > standbyRole || (p[6] == standbyRole && link != linkTCP) || p[7] != 0 || p.generation() == 0 ||
		[32]byte(p[64:96]) != ([32]byte{}) || (p[4] == roamOpen && [16]byte(p[48:64]) != ([16]byte{})) {
		return false
	}
	return hmac.Equal(p[96:], digest(32, key, p[:96]))
}

func (r *kcpRoam) open(link, role byte, generation uint64) roamPacket {
	var p roamPacket
	copy(p[:4], roamMagic)
	p[4], p[5], p[6] = roamOpen, link, role
	copy(p[8:24], r.id[:])
	binary.BigEndian.PutUint64(p[24:32], generation)
	rand.Read(p[32:48])
	p.sign(r.key)
	return p
}

// challenge 在 Gate 上无状态；原端点、新端点以及本次客户端 nonce 都受保护。
func (l *Listener) roamCookie(p *roamPacket, peer net.Addr) []byte {
	return digest(12, l.cookieKey[:], []byte("roam-cookie/1"), p[5:52], []byte(peer.String()))
}

func (l *Listener) challenge(p roamPacket, peer net.Addr, r *kcpRoam) roamPacket {
	p[4] = roamChallenge
	binary.BigEndian.PutUint32(p[48:52], uint32(time.Now().Add(30*time.Second).Unix()))
	copy(p[52:64], l.roamCookie(&p, peer))
	p.sign(r.key)
	return p
}

func (l *Listener) validRoamCookie(p *roamPacket, peer net.Addr) bool {
	expiry := int64(binary.BigEndian.Uint32(p[48:52]))
	now := time.Now().Unix()
	return expiry >= now && expiry <= now+30 && hmac.Equal(p[52:64], l.roamCookie(p, peer))
}

func (p *roamPacket) replyMatches(request *roamPacket, kind byte, key []byte) bool {
	return p[4] == kind && p.valid(key, request[5]) && [43]byte(p[5:48]) == [43]byte(request[5:48]) &&
		(kind != roamReady || [16]byte(p[48:64]) == [16]byte(request[48:64]))
}

func releaseIP(counts map[string]int, host string) {
	counts[host]--
	if counts[host] == 0 {
		delete(counts, host)
	}
}
