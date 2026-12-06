// TCP 接入共用运行实现；业务协议与部署接线由调用方注入。
package gateway

import (
	"crypto/tls"
	"errors"
	"fmt"
	"math"
	"net"
	"strings"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/wsconn"
)

type TCPConfig struct {
	// WriteTrace 诊断 net.Conn 写出；Dual 表示会话缓存准入，不是 UDP/TCP 实际字节；nil 不记录。
	WriteTrace          *TCPWriteTrace
	HeartbeatEnabled    bool
	RequestRate         float64
	RequestBurst        int
	Enabled             bool
	Addr                string
	MaxConnections      int
	MaxConnectionsPerIP int
	MaxHandshakes       int
	MaxHandshakeBytes   uint32
	MaxPayloadBytes     uint32
	HandshakeTimeout    time.Duration
	IdleTimeout         time.Duration
	WriteTimeout        time.Duration
	ShutdownTimeout     time.Duration
	// DispatchTimeout bounds one request: every Dispatch runs under a context
	// that ends this long after the frame was read. It is
	// meant to match nest.request_timeout — the budget one Nest call inside
	// the handler already has — and defaults to it when the key is absent.
	DispatchTimeout time.Duration
	// LoginTimeout is the part of a login request's DispatchTimeout that
	// taking the player into service (ownership claim + cold load) may use.
	// It is not applied by the transport: the login endpoint reads it through
	// TCPRuntime.LoginTimeout, so what is left of the dispatch budget still
	// covers the answer and the placement steps after the load.
	LoginTimeout time.Duration
	// OutboundResidentBytes 是 player_access.tcp.outbound.resident_bytes：全进程所有连接出站队列
	// “排队 + 写协程已取走未写完”的字节合计上限（与独立 Gate 的 outbound.resident_bytes 同一口径）。
	// 一帧入队会超过它时被拒（ErrResidentBudgetExhausted），不关闭连接；读循环自己的回包与心跳 ACK 计入但不被拒。
	// 0 表示取缺省值（NewTCPServer 补上，与 DispatchTimeout 相同）。
	OutboundResidentBytes int64
	// WebSocket 在同一个 TCPServer 上另开一个 WebSocket 监听（infra/network/wsconn，GATEWAY.md“WebSocket 接入”）。
	// 升级后的连接包成 net.Conn，走与 TCP 连接完全相同的会话路径：同一个 accept 循环、连接与按 IP 上限、握手、票据
	// 与连接代号、路由、出站预算、空闲与写超时。Addr 为空不开。
	WebSocket WebSocketConfig
	// Dual 是新传输监听；其逻辑连接沿用同一个鉴权、Binding 与业务生命周期。
	Dual DualConfig
	// QUIC 以独立端口提供 QUIC/UDP 和 TCP 接管，允许与 KCP Dual 同时开放。
	QUIC QUICConfig
}

// DualConfig 供 Gate 接线使用，协议实现位于网络基础层。
type DualConfig = dualconn.Config

// QUICConfig 用同一张证书认证 QUIC 主链路与备用 TLS/TCP 链路。
type QUICConfig struct {
	DualConfig
	TLSCertFile string
	TLSKeyFile  string
}

func (c QUICConfig) tlsConfig() (*tls.Config, error) {
	if c.TLSCertFile == "" || c.TLSKeyFile == "" {
		return nil, errors.New("tls_cert_file and tls_key_file are required")
	}
	cert, err := tls.LoadX509KeyPair(c.TLSCertFile, c.TLSKeyFile)
	if err != nil {
		return nil, err
	}
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}, nil
}

// WebSocketConfig 是玩家接入的 WebSocket 监听。单条消息上限取一个最大帧（MaxPayloadBytes + 帧头），升级请求的
// 期限取 HandshakeTimeout；TLS 交给前置负载均衡，这里只监听明文 ws。
type WebSocketConfig struct {
	// Addr 是 WebSocket 监听地址 host:port；空串表示不开。
	Addr string
	// Path 是接受升级的路径（精确匹配）；空串取 /ws。缺省值不写进 DefaultTCPConfig：没开 WebSocket 的配置
	// 与之前逐字段相同（生成工程的 TestDeclaredDefaultsAreDefaultConfig 比较整份配置）。
	Path string
	// AllowedOrigins 是允许的浏览器页面来源，逗号分隔（如 "game.example.com, https://*.cdn.example.com"）；
	// 为空时拒绝所有带 Origin 头的请求（含同源页面），不带 Origin 的原生客户端总是放行。每一项的写法见
	// wsconn.Config.AllowedOrigins。用字符串而不是切片：TCPConfig 要保持可比较（生成的测试用 != 比较整份配置）。
	AllowedOrigins string
	// TrustedProxies 是可信的前置代理（七层负载均衡），逗号分隔的 CIDR 或单个地址（如 "10.0.0.0/8, 192.168.1.10"）。
	// 为空（缺省）时不看请求头，按 IP 的连接上限按 TCP 对端计数——经七层负载均衡时全部连接算负载均衡一个 IP。
	// 列出负载均衡后，直连对端在列表里的连接按 X-Forwarded-For 从右往左第一个不可信的地址计数与鉴权（取不出时退回对端
	// 地址，计 player_tcp_websocket_forwarded_fallback_total）。规则与写法见 wsconn.Config.TrustedProxies；全零前缀被拒。
	// 同样用字符串保持 TCPConfig 可比较。
	TrustedProxies string
}

// Proxies 是 TrustedProxies 拆开、去掉空白与空项后的列表。
func (config WebSocketConfig) Proxies() []string { return splitList(config.TrustedProxies) }

// Origins 是 AllowedOrigins 拆开、去掉空白与空项后的列表。
func (config WebSocketConfig) Origins() []string { return splitList(config.AllowedOrigins) }

// splitList 拆开逗号分隔的配置值，去掉空白与空项。
func splitList(value string) []string {
	var items []string
	for _, item := range strings.Split(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// defaultWebSocketPath 是 WebSocketConfig.Path 为空时的路径。
const defaultWebSocketPath = "/ws"

// path 是实际接受升级的路径。
func (config WebSocketConfig) path() string {
	if config.Path == "" {
		return defaultWebSocketPath
	}
	return config.Path
}

const (
	defaultDispatchTimeout = 3 * time.Second
	defaultLoginTimeout    = 2 * time.Second
	// defaultOutboundResidentBytes 取 256 MiB：独立 Gate 的缺省 128 MiB 对应 4096 个连接，嵌入接入缺省
	// max_connections 是 10000，按比例约 312 MiB，取整到 256 MiB。正常负载下写协程把帧很快交给 socket，
	// 全进程驻留接近 0；10000 个连接各有一帧 26 KiB 同时在途才用满，场景 Sync / Lockstep 每次每连接只推几帧、
	// 一帧通常几 KiB。超出时 Sync 整轮重试、不断开，代价只是延迟。修前最坏是 max_connections × 每连接字节上限（约 20 GiB）。
	defaultOutboundResidentBytes = 256 << 20
	maxOutboundResidentBytes     = 1 << 40
)

func DefaultTCPConfig() TCPConfig {
	return TCPConfig{
		Addr: "0.0.0.0:7000", MaxConnections: 10000,
		HeartbeatEnabled: true, RequestRate: 100, RequestBurst: 200,
		MaxConnectionsPerIP: 128, MaxHandshakes: 1024, MaxHandshakeBytes: 8 << 10,
		MaxPayloadBytes: 1 << 20, HandshakeTimeout: 5 * time.Second,
		IdleTimeout: 90 * time.Second, WriteTimeout: 5 * time.Second,
		ShutdownTimeout: 10 * time.Second,
		DispatchTimeout: defaultDispatchTimeout, LoginTimeout: defaultLoginTimeout,
		OutboundResidentBytes: defaultOutboundResidentBytes,
	}
}

// ValidateTCPConfig refuses every setting outside its bounds, each by its key,
// all at once. A limit bounded by another names that one too: a handshake runs
// on an accepted connection and one IP's connections are the server's, so
// max_handshakes and max_connections_per_ip cannot exceed max_connections, and
// the login runs inside one dispatch. One sentence for every limit used to
// leave the operator guessing which line to change (A9).
func ValidateTCPConfig(result TCPConfig) error {
	return ValidateTCPConfigSection(result, "player_access.tcp.")
}

// ValidateTCPConfigSection 与 ValidateTCPConfig 同一组规则，错误按 section（键前缀，如独立 Gate 的
// "player_access.gate."）点名。生成的配置声明在 ValidateConfig 里用它，--check-config 与 Mod Init 拒绝同样的值。
func ValidateTCPConfigSection(result TCPConfig, key string) error {
	var problems []error
	refuse := func(format string, args ...any) {
		problems = append(problems, fmt.Errorf("player tcp: "+format, args...))
	}
	if result.Addr == "" {
		refuse("%saddr is empty", key)
	} else if _, _, err := net.SplitHostPort(result.Addr); err != nil {
		refuse("%saddr = %q is not host:port: %w", key, result.Addr, err)
	}
	if math.IsNaN(result.RequestRate) || math.IsInf(result.RequestRate, 0) || result.RequestRate < 0 || result.RequestRate > 100000 {
		refuse("%srequest_rate must be finite and in [0,100000]", key)
	}
	if result.RequestBurst < 1 || result.RequestBurst > 100000 {
		refuse("%srequest_burst must be in [1,100000]", key)
	}
	connectionsValid := result.MaxConnections > 0 && result.MaxConnections <= hardMaxConnections
	if !connectionsValid {
		refuse("%smax_connections = %d is outside 1..%d", key, result.MaxConnections, hardMaxConnections)
	}
	for _, limit := range []struct {
		name  string
		value int
		why   string
	}{
		{"max_connections_per_ip", result.MaxConnectionsPerIP, "one IP's connections are counted inside the server's"},
		{"max_handshakes", result.MaxHandshakes, "every handshake runs on an accepted connection"},
	} {
		switch {
		case limit.value <= 0:
			refuse("%s%s = %d must be positive", key, limit.name, limit.value)
		case connectionsValid && limit.value > result.MaxConnections:
			refuse("%s%s = %d exceeds %smax_connections = %d; %s", key, limit.name, limit.value, key, result.MaxConnections, limit.why)
		}
	}
	for _, limit := range []struct {
		name       string
		value, max uint32
	}{{"max_handshake_bytes", result.MaxHandshakeBytes, 64 << 10}, {"max_payload_bytes", result.MaxPayloadBytes, hardMaxPayload}} {
		if limit.value == 0 || limit.value > limit.max {
			refuse("%s%s = %d is outside 1..%d", key, limit.name, limit.value, limit.max)
		}
	}
	for _, timeout := range []struct {
		name       string
		value, max time.Duration
	}{
		{"handshake_timeout", result.HandshakeTimeout, time.Minute},
		{"idle_timeout", result.IdleTimeout, 24 * time.Hour},
		{"write_timeout", result.WriteTimeout, time.Minute},
		{"shutdown_timeout", result.ShutdownTimeout, 5 * time.Minute},
		{"dispatch_timeout", result.DispatchTimeout, 5 * time.Minute},
	} {
		if timeout.value <= 0 || timeout.value > timeout.max {
			refuse("%s%s = %v is outside (0, %v]", key, timeout.name, timeout.value, timeout.max)
		}
	}
	switch {
	case result.LoginTimeout <= 0:
		refuse("%slogin_timeout = %v must be positive", key, result.LoginTimeout)
	case result.DispatchTimeout > 0 && result.LoginTimeout > result.DispatchTimeout:
		refuse("%slogin_timeout = %v exceeds %sdispatch_timeout = %v; the login runs inside one dispatch", key, result.LoginTimeout, key, result.DispatchTimeout)
	}
	// 下界是一个最大帧：预算放不下一个 max_payload_bytes 的帧时，那样的帧永远发不出去（与 Gate 的
	// resident_bytes >= max_packet_bytes 同一规则）。0 是代码构造的 TCPConfig 没有设置，NewTCPServer 取缺省值；
	// 配置文件里写 0 已被声明的 min 在加载时拒绝。
	frameBytes := int64(result.MaxPayloadBytes) + headerSize
	switch {
	case result.OutboundResidentBytes < 0 || result.OutboundResidentBytes > maxOutboundResidentBytes:
		refuse("%soutbound.resident_bytes = %d is outside 1..%d", key, result.OutboundResidentBytes, int64(maxOutboundResidentBytes))
	case result.OutboundResidentBytes > 0 && result.MaxPayloadBytes > 0 && result.OutboundResidentBytes < frameBytes:
		refuse("%soutbound.resident_bytes = %d is below one largest frame (%smax_payload_bytes + %d = %d)", key, result.OutboundResidentBytes, key, headerSize, frameBytes)
	}
	if result.WebSocket.Addr != "" {
		if _, port, err := net.SplitHostPort(result.WebSocket.Addr); err != nil {
			refuse("%swebsocket.addr = %q is not host:port: %w", key, result.WebSocket.Addr, err)
		} else if result.WebSocket.Addr == result.Addr && port != "0" {
			refuse("%swebsocket.addr = %q is the same as %saddr; the two listeners need their own ports", key, result.WebSocket.Addr, key)
		}
	}
	if err := result.WebSocket.Validate(key + "websocket."); err != nil {
		problems = append(problems, err)
	}
	for _, transport := range []struct {
		name   string
		config DualConfig
	}{
		{"dual", result.Dual}, {"quic", result.QUIC.DualConfig},
	} {
		c := transport.config
		if c.Addr == "" {
			continue
		}
		section := key + transport.name

		validate := c.Validate
		if transport.name == "quic" {
			validate = c.ValidateQUIC
		}
		if err := validate(); err != nil {
			problems = append(problems, fmt.Errorf("player tcp: %s: %w", section, err))
		}
		if _, port, err := net.SplitHostPort(c.Addr); err == nil && port != "0" &&
			(c.Addr == result.Addr || c.Addr == result.WebSocket.Addr) {
			refuse("%s.addr must use its own TCP port", section)
		}
		capacity := c.MaxBufferedBytes
		if capacity == 0 {
			capacity = 4 << 20
		}
		// 会话缓存保留完整一次 Write；合法最大 RS 帧连同分块头必须放得下。恢复快照与追帧页走 bulk 通道，
		// bulk 通道要给 ordered 通道留出一块（分块 + 头，至多容量的 1/4），所以按 bulk 的可用量判断。
		const chunk = (16 << 10) + 32
		cost := frameBytes + ((frameBytes+(16<<10)-1)/(16<<10))*32
		if bulk := int64(capacity) - min(chunk, int64(capacity)/4); bulk < cost {
			refuse("%s.max_buffered_bytes must fit the largest frame and transport headers on the bulk lane (%d bytes)", section, cost+chunk)
		}
	}
	if result.QUIC.Addr != "" {
		if _, port, err := net.SplitHostPort(result.QUIC.Addr); err == nil && port != "0" && result.QUIC.Addr == result.Dual.Addr {
			refuse("%squic.addr must use a different port from %sdual.addr", key, key)
		}
		if _, err := result.QUIC.tlsConfig(); err != nil {
			problems = append(problems, fmt.Errorf("player tcp: %squic: %w", key, err))
		}
	}
	return errors.Join(problems...)
}

// Validate 检查 WebSocket 段自己的写法，section 是段的键前缀（如 "player_access.tcp.websocket."）。Addr 为空（不开）时
// path 与 allowed_origins 不检查；trusted_proxies 写了就检查：一个相信所有人的列表不该等到打开监听那天才被发现。
// 与 TCP 地址相关的规则（同端口）在 ValidateTCPConfig。生成的配置声明在 ValidateConfig 里调它，所以进程的
// --check-config、roost config check 与 doctor 的 config-check 在启动前按同一条规则拒绝（规则本身只在 wsconn 一处）。
func (config WebSocketConfig) Validate(section string) error {
	var problems []error
	if config.Addr != "" {
		if err := wsconn.ValidatePath(config.path()); err != nil {
			problems = append(problems, fmt.Errorf("player tcp: %spath: %w", section, err))
		}
		if err := wsconn.ValidateOrigins(config.Origins()); err != nil {
			problems = append(problems, fmt.Errorf("player tcp: %sallowed_origins: %w", section, err))
		}
	}
	if err := wsconn.ValidateTrustedProxies(config.Proxies()); err != nil {
		problems = append(problems, fmt.Errorf("player tcp: %strusted_proxies: %w", section, err))
	}
	return errors.Join(problems...)
}
