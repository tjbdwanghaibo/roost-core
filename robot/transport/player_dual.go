package transport

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

// PlayerDualType 默认使用 KCP 主链路和 TCP 备用链路。Gate 身份由部署的 X25519 公钥验证。
const PlayerDualType = "player-dual"

// PlayerQUICType 使用 TLS 认证的 QUIC/TCP 端点。
const PlayerQUICType = "player-quic"

// PlayerDualConfig 的公钥由部署配置提供，不从未认证的发现结果取得。
// Mode 为零时选 Hybrid；只允许 TCP、UDP、Hybrid 三种模式。
type PlayerDualConfig struct {
	ServerPublicKey  string
	Mode             dualconn.Mode
	MaxBufferedBytes int
	SessionTimeout   time.Duration
	Diagnostics      bool
}

// DialPlayerDual 先建立传输会话，再交给 PlayerConn；业务仍通过 AuthPacket 独立鉴权。
// DialTimeout 覆盖传输握手。Traffic 不统计此适配器：它只能看到逻辑流，不能冒充包含
// 加密、KCP、ACK 与续传的 socket 字节数。
func DialPlayerDual(ctx context.Context, cfg Config) (Conn, error) {
	return dialPlayerSession(ctx, cfg, false)
}

// DialPlayerQUIC 连接 Gate 的 QUIC 独立端点，继续使用相同的鉴权与业务帧。
func DialPlayerQUIC(ctx context.Context, cfg Config) (Conn, error) {
	return dialPlayerSession(ctx, cfg, true)
}

func dialPlayerSession(ctx context.Context, cfg Config, useQUIC bool) (Conn, error) {
	cfg = cfg.Normalize()
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("robot player dual: endpoint is required")
	}
	opts := playerDialOptions(cfg)
	var raw *dualconn.Conn
	var err error
	if useQUIC {
		tlsConfig := cfg.TLSConfig
		if tlsConfig == nil {
			tlsConfig = &tls.Config{MinVersion: tls.VersionTLS13}
		}
		raw, err = dualconn.DialQUIC(ctx, opts, tlsConfig)
	} else {
		raw, err = dualconn.Dial(ctx, opts)
	}
	if err != nil {
		return nil, fmt.Errorf("robot player dual: dial %s: %w", cfg.Endpoint, err)
	}
	return &PlayerConn{conn: raw, maxPayload: cfg.MaxPayloadSize, sequences: make(map[uint32]uint32)}, nil
}

func playerDialOptions(cfg Config) dualconn.DialOptions {
	mode := cfg.Dual.Mode
	if mode == 0 {
		mode = dualconn.Hybrid
	}
	return dualconn.DialOptions{
		Address: cfg.Endpoint, ServerPublicKey: cfg.Dual.ServerPublicKey, Mode: mode,
		MaxBufferedBytes: cfg.Dual.MaxBufferedBytes, HandshakeTimeout: cfg.DialTimeout,
		SessionTimeout: cfg.Dual.SessionTimeout, Diagnostics: cfg.Dual.Diagnostics,
	}
}

// DualStats 返回只读传输诊断；普通 TCP 返回 false。Robot 可据此区分 UDP
// 阶段、TCP 接管和发送积压，不把传输准入当成客户端已应用或实际网络字节数。
func (c *PlayerConn) DualStats() (dualconn.Stats, bool) {
	connection, ok := c.conn.(*dualconn.Conn)
	if !ok {
		return dualconn.Stats{}, false
	}
	return connection.Stats(), true
}

// NotifyNetworkChanged 由客户端的网络切换回调调用。local 为 nil 时使用新默认路由。
// 传输层验证新路径并保留原玩家会话，调用方继续通过当前 PlayerConn 收发。
func (c *PlayerConn) NotifyNetworkChanged(ctx context.Context, local *net.UDPAddr) error {
	raw, ok := c.conn.(*dualconn.Conn)
	if !ok {
		return fmt.Errorf("robot: network change requires Dual: %w", errors.ErrUnsupported)
	}
	return raw.NotifyNetworkChanged(ctx, local)
}

// MigrateQUIC 验证新本地 UDP 路径后迁移正在使用的 QUIC 会话。
func (c *PlayerConn) MigrateQUIC(ctx context.Context, local *net.UDPAddr) error {
	raw, ok := c.conn.(*dualconn.Conn)
	if !ok {
		return fmt.Errorf("robot: connection does not use QUIC")
	}
	return raw.MigrateQUIC(ctx, local)
}
