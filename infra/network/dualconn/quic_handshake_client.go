package dualconn

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"syscall"
	"time"

	"github.com/quic-go/quic-go"
)

// DialQUIC 通过独立的 QUIC 入口建立 UDP、Hybrid 或 TLS/TCP Session。
// Hybrid 先认证备用 TCP；UDP 完全不通时由双方在这条连接上确认降级。
func DialQUIC(ctx context.Context, opts DialOptions, tlsConfig *tls.Config) (*Conn, error) {
	if opts.ServerPublicKey != "" {
		return nil, errors.New("dualconn: QUIC uses TLS server verification instead of an X25519 pin")
	}
	if opts.Mode < TCP || opts.Mode > Hybrid {
		return nil, ErrProtocol
	}
	if opts.HandshakeTimeout == 0 {
		opts.HandshakeTimeout = 5 * time.Second
	}
	if opts.MaxBufferedBytes == 0 {
		opts.MaxBufferedBytes = 4 << 20
	}
	if opts.HandshakeTimeout < time.Millisecond || opts.HandshakeTimeout > time.Minute ||
		opts.MaxBufferedBytes < chunkSize+messageHeader || opts.MaxBufferedBytes > 64<<20 ||
		opts.SessionTimeout < 0 || opts.SessionTimeout > 5*time.Minute {
		return nil, ErrCapacity
	}
	cfg, err := clientTLSForAddress(opts, tlsConfig)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, opts.HandshakeTimeout)
	defer cancel()
	if opts.Mode == UDP {
		link, limits, err := dialQUICLink(ctx, opts.Address, cfg, opts, nil)
		if err != nil {
			return nil, err
		}
		conn, err := newQUICConn(limits, UDP, nil, link, nil)
		if err != nil {
			link.close()
			return nil, err
		}
		conn.start()
		return conn, nil
	}
	dialer := &tls.Dialer{Config: cfg}
	raw, err := dialer.DialContext(ctx, "tcp", opts.Address)
	if err != nil {
		return nil, err
	}
	tcp := raw.(*tls.Conn)
	succeeded := false
	var link *quicLink
	defer func() {
		if !succeeded {
			_ = tcp.Close()
			if link != nil {
				link.close()
			}
		}
	}()
	deadline, _ := ctx.Deadline()
	_ = tcp.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = tcp.Close() })
	defer stop()
	master, err := quicSecret(tcp.ConnectionState())
	if err != nil {
		return nil, err
	}
	if err = writeQUICOpen(tcp, opts.Mode, opts.MaxBufferedBytes); err != nil {
		return nil, err
	}
	limits, err := readQUICReady(tcp, opts)
	if err != nil {
		return nil, err
	}
	selected := TCP
	if opts.Mode == Hybrid {
		// 给已认证 TCP 上的最终确认留下预算，不等待 UDP 耗尽总握手期限。
		try, cancelProbe := context.WithTimeout(ctx, min(opts.HandshakeTimeout/2, time.Until(deadline)*2/3))
		var qLimits Config
		link, qLimits, err = dialQUICLink(try, tcp.RemoteAddr().String(), cfg, opts, master)
		cancelProbe()
		if err == nil {
			if limits != qLimits {
				return nil, ErrProtocol
			}
			selected = UDP
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		} else if !udpUnavailable(err) {
			return nil, err
		}
	}
	if err = writeAll(tcp, []byte{byte(selected)}); err != nil {
		return nil, err
	}
	if err = expectByte(tcp, byte(selected)); err != nil {
		return nil, err
	}
	if !stop() {
		return nil, ctx.Err()
	}
	_ = tcp.SetDeadline(time.Time{})
	conn, err := newQUICConn(limits, opts.Mode, tcp, link, nil)
	if err != nil {
		return nil, err
	}
	if opts.Mode == Hybrid {
		conn.resumeTCP = makeQUICResume(conn, tcp.RemoteAddr().String(), cfg, master, opts.HandshakeTimeout)
	}
	conn.start()
	succeeded = true
	return conn, nil
}

// 只把路径不可达或超时视作 UDP 不可用；对端拒绝握手和身份校验失败必须上报调用方。
func udpUnavailable(err error) bool {
	// QUIC TLS 错误可能包装证书回调自己的超时，仍属于身份验证失败。
	var protocol *quic.TransportError
	if errors.As(err, &protocol) {
		return false
	}
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &timeout) && timeout.Timeout()) ||
		errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ECONNREFUSED)
}

func dialQUICLink(ctx context.Context, address string, tlsConfig *tls.Config, opts DialOptions, tcpSecret []byte) (*quicLink, Config, error) {
	peer, err := net.ResolveUDPAddr("udp", address)
	if err != nil {
		return nil, Config{}, err
	}
	network := "udp6"
	if peer.IP.To4() != nil {
		network = "udp4"
	}
	socket, err := net.ListenUDP(network, nil)
	if err != nil {
		return nil, Config{}, err
	}
	transport := &quic.Transport{Conn: socket, ConnectionIDLength: 8}
	var conn *quic.Conn
	success := false
	defer func() {
		if !success {
			if conn != nil {
				_ = conn.CloseWithError(1, "handshake closed")
			}
			_ = transport.Close()
			_ = socket.Close()
		}
	}()
	// 由调用方保留初始 Transport 的所有权；之后可以从另一网卡探测新路径。
	conn, err = transport.Dial(ctx, peer, tlsConfig, quicSettings(opts.HandshakeTimeout, 5*time.Minute, opts.MaxBufferedBytes))
	if err != nil {
		return nil, Config{}, err
	}
	deadline, _ := ctx.Deadline()
	stop := context.AfterFunc(ctx, func() { _ = conn.CloseWithError(1, "handshake deadline") })
	defer stop()
	master, err := quicSecret(conn.ConnectionState().TLS)
	if err != nil {
		return nil, Config{}, err
	}
	real, err := conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, Config{}, err
	}
	_ = real.SetDeadline(deadline)
	if err = writeQUICOpen(real, opts.Mode, opts.MaxBufferedBytes); err != nil {
		return nil, Config{}, err
	}
	if opts.Mode == Hybrid {
		id := identify(tcpSecret)
		bind := append(id[:], attachProof(tcpSecret, master)...)
		if err = writeAll(real, bind); err != nil {
			return nil, Config{}, err
		}
	}
	bulk, err := conn.OpenStreamSync(ctx)
	if err != nil {
		return nil, Config{}, err
	}
	_ = bulk.SetDeadline(deadline)
	// 空流不会出现在服务端。前导字节同时确认第二条流的用途。
	if err = writeAll(bulk, []byte{laneBulk}); err != nil {
		return nil, Config{}, err
	}
	limits, err := readQUICReady(real, opts)
	if err != nil {
		return nil, Config{}, err
	}
	if !stop() {
		return nil, Config{}, ctx.Err()
	}
	_ = real.SetDeadline(time.Time{})
	_ = bulk.SetDeadline(time.Time{})
	link := newQUICLink(conn, real, bulk)
	link.initialSocket(transport, socket)
	success = true
	return link, limits, nil
}
