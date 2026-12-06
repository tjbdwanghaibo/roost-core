package dualconn

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strconv"
	"time"
)

type Mode uint8

const (
	TCP    Mode = 1
	UDP    Mode = 2
	Hybrid Mode = 3
)

var (
	ErrProtocol = errors.New("dualconn: invalid transport protocol")
	ErrCapacity = errors.New("dualconn: session capacity exhausted")
)

// Config 只控制传输层。空 Addr 表示 Gate 不启用这个监听；私钥不能写入日志。
// TCP 与 UDP 共用端口号；两个端口必须转发到同一个 Gate 进程。
type Config struct {
	Addr             string
	PrivateKey       string
	MaxSessions      int
	MaxSessionsPerIP int
	MaxBufferedBytes int
	ResidentBytes    int64
	HandshakeTimeout time.Duration
	FailoverTimeout  time.Duration
	SessionTimeout   time.Duration
	// Diagnostics 开启逐连接 KCP segment/retransmit 计数；不记录业务载荷。
	Diagnostics bool
}

func (c Config) normalized() Config {
	if c.MaxSessions == 0 {
		c.MaxSessions = 4096
	}
	if c.MaxSessionsPerIP == 0 {
		c.MaxSessionsPerIP = 128
	}
	if c.MaxBufferedBytes == 0 {
		c.MaxBufferedBytes = 4 << 20
	}
	if c.ResidentBytes == 0 {
		c.ResidentBytes = 256 << 20
	}
	if c.HandshakeTimeout == 0 {
		c.HandshakeTimeout = 5 * time.Second
	}
	if c.FailoverTimeout == 0 {
		c.FailoverTimeout = 750 * time.Millisecond
	}
	if c.SessionTimeout == 0 {
		c.SessionTimeout = 10 * time.Second
	}
	return c
}

func (c Config) Validate() error {
	if _, err := parseKey(c.PrivateKey); err != nil {
		return fmt.Errorf("dualconn private key: %w", err)
	}
	return c.validateLimits()
}

// ValidateQUIC 校验独立 QUIC 入口的地址和预算；身份由 TLS 证书验证。
func (c Config) ValidateQUIC() error {
	if c.PrivateKey != "" {
		return errors.New("dualconn: QUIC uses a TLS certificate instead of an X25519 private key")
	}
	return c.validateLimits()
}

func (c Config) validateLimits() error {
	c = c.normalized()
	if c.Addr != "" {
		_, port, err := net.SplitHostPort(c.Addr)
		number, portErr := strconv.Atoi(port)
		if err != nil || portErr != nil || number < 0 || number > 65535 {
			return errors.New("dualconn: Addr must be host:port with a numeric port in 0..65535")
		}
	}
	if c.MaxSessions < 1 || c.MaxSessions > 100000 || c.MaxSessionsPerIP < 1 || c.MaxSessionsPerIP > c.MaxSessions || c.MaxBufferedBytes < chunkSize+messageHeader || c.MaxBufferedBytes > 64<<20 || c.ResidentBytes < int64(c.MaxBufferedBytes) || c.ResidentBytes > 1<<40 {
		return ErrCapacity
	}
	if c.HandshakeTimeout < time.Millisecond || c.HandshakeTimeout > time.Minute || c.FailoverTimeout < 100*time.Millisecond || c.FailoverTimeout > 30*time.Second || c.SessionTimeout <= c.FailoverTimeout || c.SessionTimeout > 5*time.Minute {
		return errors.New("dualconn: invalid handshake/failover/session timeout")
	}
	return nil
}

// GenerateKey 产生服务端私钥和供客户端固定的公钥（hex）；部署时私钥只放服务端配置。
func GenerateKey() (private, public string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return "", "", err
	}
	return hex.EncodeToString(k.Bytes()), hex.EncodeToString(k.PublicKey().Bytes()), nil
}

func parseKey(value string) ([]byte, error) {
	b, err := hex.DecodeString(value)
	if err != nil || len(b) != 32 {
		return nil, errors.New("expected 32-byte hex key")
	}
	return b, nil
}
