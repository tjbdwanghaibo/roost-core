package dualconn

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"

	"github.com/quic-go/quic-go"
)

// QUICALPN 标识同一 Dual Session 使用的 QUIC 和备用 TLS/TCP 端点。
const QUICALPN = "roost-dual-quic/1"

func quicTLSConfig(config *tls.Config, server bool) (*tls.Config, error) {
	if config == nil {
		config = new(tls.Config)
	}
	if config.InsecureSkipVerify || config.MinVersion > tls.VersionTLS13 || (config.MaxVersion != 0 && config.MaxVersion < tls.VersionTLS13) {
		return nil, errors.New("dualconn: QUIC requires verified TLS 1.3")
	}
	if server && len(config.Certificates) == 0 && config.GetCertificate == nil {
		return nil, errors.New("dualconn: QUIC server certificate is required")
	}
	if server && config.GetConfigForClient != nil {
		return nil, errors.New("dualconn: use GetCertificate for QUIC certificate selection")
	}
	cfg := config.Clone()
	cfg.MinVersion = tls.VersionTLS13
	cfg.MaxVersion = tls.VersionTLS13
	cfg.NextProtos = []string{QUICALPN}
	return cfg, nil
}

func quicSettings(handshake, idle time.Duration, window int) *quic.Config {
	// 克制慢读者占用。Session 的重组/重发缓存还会单独按 Config 的预算计费。
	return &quic.Config{
		HandshakeIdleTimeout: handshake, MaxIdleTimeout: idle,
		MaxIncomingStreams: 2, MaxIncomingUniStreams: -1,
		InitialStreamReceiveWindow: min(uint64(window), 64<<10), MaxStreamReceiveWindow: uint64(window),
		InitialConnectionReceiveWindow: min(uint64(window), 128<<10), MaxConnectionReceiveWindow: uint64(window),
	}
}

func quicSecret(state tls.ConnectionState) ([]byte, error) {
	if state.NegotiatedProtocol != QUICALPN || state.Version != tls.VersionTLS13 {
		return nil, ErrProtocol
	}
	return state.ExportKeyingMaterial("EXPORTER-"+QUICALPN, nil, 32)
}

// attachProof 把两个已认证握手绑定在一起。公开的 Session ID 只用于定位，不能单独挂接链路。
func attachProof(master, exporter []byte) []byte {
	h := hmac.New(sha256.New, master)
	h.Write([]byte("roost-dual-quic-bind/1"))
	h.Write(exporter)
	return h.Sum(nil)
}

func writeQUICOpen(w io.Writer, mode Mode, capacity int) error {
	return writeQUICPreface(w, mode, uint32(capacity))
}

func writeQUICPreface(w io.Writer, mode Mode, value uint32) error {
	var h [5]byte
	h[0] = byte(mode)
	binary.BigEndian.PutUint32(h[1:], value)
	return writeAll(w, h[:])
}

func readQUICOpen(r io.Reader) (Mode, uint32, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, 0, err
	}
	mode, size := Mode(h[0]), binary.BigEndian.Uint32(h[1:])
	if mode == resumeQUIC && size != 0 {
		return mode, size, nil
	}
	if mode < TCP || mode > Hybrid || size < chunkSize+messageHeader || size > 64<<20 {
		return 0, 0, ErrProtocol
	}
	return mode, size, nil
}

func writeQUICReady(w io.Writer, cfg Config) error {
	var h [12]byte
	binary.BigEndian.PutUint32(h[:4], uint32(cfg.MaxBufferedBytes))
	binary.BigEndian.PutUint32(h[4:8], uint32(cfg.FailoverTimeout.Milliseconds()))
	binary.BigEndian.PutUint32(h[8:], uint32(cfg.SessionTimeout.Milliseconds()))
	return writeAll(w, h[:])
}
func readQUICReady(r io.Reader, opts DialOptions) (Config, error) {
	var h [12]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return Config{}, err
	}
	window := binary.BigEndian.Uint32(h[:4])
	failover := time.Duration(binary.BigEndian.Uint32(h[4:8])) * time.Millisecond
	timeout := time.Duration(binary.BigEndian.Uint32(h[8:])) * time.Millisecond
	if opts.SessionTimeout > 0 {
		timeout = min(timeout, opts.SessionTimeout)
	}
	if window < chunkSize+messageHeader || window > uint32(opts.MaxBufferedBytes) || failover < 100*time.Millisecond || failover > 30*time.Second || timeout <= failover || timeout > 5*time.Minute {
		return Config{}, ErrProtocol
	}
	return Config{MaxBufferedBytes: int(window), FailoverTimeout: failover, SessionTimeout: timeout, Diagnostics: opts.Diagnostics}.normalized(), nil
}

func expectByte(r io.Reader, want byte) error {
	var b [1]byte
	if _, err := io.ReadFull(r, b[:]); err != nil {
		return err
	}
	if b[0] != want {
		return ErrProtocol
	}
	return nil
}

func clientTLSForAddress(opts DialOptions, config *tls.Config) (*tls.Config, error) {
	cfg, err := quicTLSConfig(config, false)
	if err != nil {
		return nil, err
	}
	host, _, err := net.SplitHostPort(opts.Address)
	if err != nil {
		return nil, err
	}
	if cfg.ServerName == "" {
		if host == "" {
			return nil, errors.New("dualconn: QUIC requires a server name or IP")
		}
		cfg.ServerName = host
	}
	return cfg, nil
}
