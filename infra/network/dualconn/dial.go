package dualconn

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

// DialOptions 使用固定服务端公钥验证握手。Address 是新 dual 监听地址，不是旧 RS/TCP 端口。
type DialOptions struct {
	Address          string
	ServerPublicKey  string
	Mode             Mode
	MaxBufferedBytes int
	HandshakeTimeout time.Duration
	Diagnostics      bool
	// SessionTimeout 为零时使用 Ready 的服务端值；非零时作为客户端上限。
	SessionTimeout time.Duration
}

func Dial(ctx context.Context, options DialOptions) (*Conn, error) {
	if options.Mode < TCP || options.Mode > Hybrid {
		return nil, ErrProtocol
	}
	if options.MaxBufferedBytes == 0 {
		options.MaxBufferedBytes = 4 << 20
	}
	if options.HandshakeTimeout == 0 {
		options.HandshakeTimeout = 5 * time.Second
	}
	if options.MaxBufferedBytes < chunkSize+messageHeader || options.MaxBufferedBytes > 64<<20 || options.HandshakeTimeout <= 0 || options.HandshakeTimeout > time.Minute || options.SessionTimeout < 0 || options.SessionTimeout > 5*time.Minute {
		return nil, ErrCapacity
	}
	keyBytes, err := parseKey(options.ServerPublicKey)
	if err != nil {
		return nil, err
	}
	peer, err := ecdh.X25519().NewPublicKey(keyBytes)
	if err != nil {
		return nil, err
	}
	private, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	var h hello
	copy(h[:4], "RH04")
	h[4] = helloOpen
	h[5] = byte(options.Mode)
	copy(h[8:40], private.PublicKey().Bytes())
	if _, err = rand.Read(h[40:56]); err != nil {
		return nil, err
	}
	binary.BigEndian.PutUint32(h[88:92], uint32(options.MaxBufferedBytes))
	key, err := masterKey(private, peer, h[8:40], keyBytes, h[40:56])
	if err != nil {
		return nil, err
	}
	h.offerCompact()
	if options.Mode == Hybrid {
		copy(h[56:60], roamMagic)
	}
	h.sign(key)
	handshakeCtx, cancel := context.WithTimeout(ctx, options.HandshakeTimeout)
	defer cancel()
	deadline, _ := handshakeCtx.Deadline()
	var tcp net.Conn
	var udp net.PacketConn
	var udpPeer net.Addr
	var reply hello
	success := false
	defer func() {
		if !success {
			if tcp != nil {
				_ = tcp.Close()
			}
			if udp != nil {
				_ = udp.Close()
			}
		}
	}()
	if options.Mode != UDP {
		tcp, err = (&net.Dialer{}).DialContext(handshakeCtx, "tcp", options.Address)
		if err != nil {
			return nil, err
		}
		stop := context.AfterFunc(handshakeCtx, func() { _ = tcp.Close() })
		defer stop()
		_ = tcp.SetDeadline(deadline)
		if err = writeAll(tcp, h[:]); err != nil {
			return nil, err
		}
		if _, err = io.ReadFull(tcp, reply[:]); err != nil {
			return nil, err
		}
		_ = tcp.SetDeadline(time.Time{})
	}
	if options.Mode != TCP {
		udpAddress := options.Address
		if tcp != nil {
			// Hybrid 必须沿已建立 TCP 的同一个 Gate 地址发 UDP，不能再次
			// 解析多地址 DNS 后随机落到另一台 Gate。
			udpAddress = tcp.RemoteAddr().String()
		}
		udpPeer, err = net.ResolveUDPAddr("udp", udpAddress)
		if err != nil {
			return nil, err
		}
		network, local := "udp4", "0.0.0.0:0"
		if udpPeer.(*net.UDPAddr).IP.To4() == nil {
			network, local = "udp6", "[::]:0"
		}
		udp, err = net.ListenPacket(network, local)
		if err != nil {
			return nil, err
		}
		if options.Mode == UDP {
			stop := context.AfterFunc(handshakeCtx, func() { _ = udp.Close() })
			defer stop()
			buf := make([]byte, 2048)
			for {
				if err = handshakeCtx.Err(); err != nil {
					return nil, err
				}
				_, err = udp.WriteTo(h[:], udpPeer)
				if err != nil {
					return nil, err
				}
				_ = udp.SetReadDeadline(minTime(deadline, time.Now().Add(250*time.Millisecond)))
				n, source, e := udp.ReadFrom(buf)
				if e != nil {
					if timeout, ok := e.(net.Error); ok && timeout.Timeout() {
						continue
					}
					return nil, e
				}
				if n != helloSize || source.String() != udpPeer.String() {
					continue
				}
				copy(reply[:], buf[:n])
				if !validReply(h, reply, key) {
					continue
				}
				if reply[4] == helloCookie {
					h = reply
					h[4] = helloConfirm
					h.offerCompact()
					h.sign(key)
					continue
				}
				if reply[4] == helloReady {
					break
				}
			}
			_ = udp.SetReadDeadline(time.Time{})
		}
	}
	if !validReply(h, reply, key) || reply[4] != helloReady {
		return nil, ErrProtocol
	}
	capacity := int(binary.BigEndian.Uint32(reply[88:92]))
	failoverWord := binary.BigEndian.Uint32(reply[92:96])
	compact := failoverWord&compactReadyBit != 0
	roam := failoverWord&roamReadyBit != 0
	if roam && (!compact || options.Mode != Hybrid) {
		return nil, ErrProtocol
	}
	failover := time.Duration(failoverWord&^(compactReadyBit|roamReadyBit)) * time.Millisecond
	serverTimeout := time.Duration(binary.BigEndian.Uint16(reply[6:8])) * 100 * time.Millisecond
	if options.SessionTimeout == 0 {
		options.SessionTimeout = serverTimeout
	} else {
		options.SessionTimeout = min(options.SessionTimeout, serverTimeout)
	}
	if capacity < chunkSize+messageHeader || capacity > options.MaxBufferedBytes || failover < 100*time.Millisecond || failover >= options.SessionTimeout {
		return nil, ErrProtocol
	}
	if err = handshakeCtx.Err(); err != nil {
		return nil, err
	}
	cfg := Config{MaxBufferedBytes: capacity, FailoverTimeout: failover, SessionTimeout: options.SessionTimeout, Diagnostics: options.Diagnostics}.normalized()
	sessionKey := digest(32, nil, key, reply[56:88], []byte("session"))
	c, err := newConn(cfg, options.Mode, sessionKey, false, tcp, udp, udpPeer, nil)
	if err != nil {
		return nil, err
	}
	c.protect.compact = compact
	if roam {
		c.roam = newKCPRoam(sessionKey, false)
		c.recovery = newLinkRecovery()
		c.roam.dial = c.makeRoamDial(tcp.RemoteAddr().String(), udpPeer.(*net.UDPAddr), options.HandshakeTimeout)
	}
	c.ownUDP = udp != nil
	c.start()
	success = true
	return c, nil
}
func validReply(sent, reply hello, key []byte) bool {
	return reply.valid() && reply.mode() == sent.mode() && string(reply[8:56]) == string(sent[8:56]) && reply.verify(key)
}
func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// reader 固定持有启动时的 socket 和对端。换网关闭旧 socket 时，即使其错误迟到，
// 也不会把新路径置为失效。
func (c *Conn) startUDPReader() {
	udp, peer, id, compact := c.udp, c.udpPeer, c.protect.id, c.protect.compact
	c.workers.Go(func() { c.readOwnUDP(udp, peer, id, compact) })
}

func (c *Conn) readOwnUDP(udp net.PacketConn, expected net.Addr, session sessionID, compactMode bool) {
	buf := make([]byte, 2048)
	for {
		n, peer, err := udp.ReadFrom(buf)
		if err != nil {
			select {
			case <-c.done:
				return
			default:
			}
			if errors.Is(err, net.ErrClosed) {
				c.feed(incoming{link: linkUDP, udpSource: udp, err: err})
				return
			}
			// 瞬时错误（ICMP 不可达、缓冲不足）等同丢包，链路是否失效由期限判断。
			time.Sleep(time.Millisecond)
			continue
		}
		// 只让已协商的记录进入本 Session；完整认证仍由 run 串行执行。
		if peer.String() != expected.String() {
			continue
		}
		id, compact, ok := udpRecordSession(buf[:n])
		if ok && id == session && compactMode == compact {
			c.feedUDP(append([]byte(nil), buf[:n]...), peer)
		}
	}
}
