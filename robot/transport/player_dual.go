package transport

import (
	"context"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

// PlayerDualType 选择 Gate 的双链路监听，继续使用 PlayerConn 的 RS v2 鉴权、推送与请求序号映射。
const PlayerDualType = "player-dual"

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
	cfg = cfg.Normalize()
	if ctx == nil {
		ctx = context.Background()
	}
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("robot player dual: endpoint is required")
	}
	mode := cfg.Dual.Mode
	if mode == 0 {
		mode = dualconn.Hybrid
	}
	raw, err := dualconn.Dial(ctx, dualconn.DialOptions{
		Address: cfg.Endpoint, ServerPublicKey: cfg.Dual.ServerPublicKey, Mode: mode,
		MaxBufferedBytes: cfg.Dual.MaxBufferedBytes, HandshakeTimeout: cfg.DialTimeout,
		SessionTimeout: cfg.Dual.SessionTimeout,
		Diagnostics:    cfg.Dual.Diagnostics,
	})
	if err != nil {
		return nil, fmt.Errorf("robot player dual: dial %s: %w", cfg.Endpoint, err)
	}
	return &PlayerConn{conn: raw, maxPayload: cfg.MaxPayloadSize, sequences: make(map[uint32]uint32)}, nil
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
