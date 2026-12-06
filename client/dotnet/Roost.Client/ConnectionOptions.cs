using System;

namespace Roost.Client
{
    public sealed class ConnectionOptions
    {
        // TCP 或 Dual 的显式端点；设了 WebSocketUrl 时不用。Dual 必须填新监听端口。
        public string Host { get; set; } = "localhost";
        public int Port { get; set; } = 9000;
        /// <summary>新双链路端点的模式。Disabled 使用原 TCP/WS；Hybrid 默认 UDP、失败由 TCP 续传。</summary>
        public DualMode DualMode { get; set; }
        /// <summary>部署时固定的服务端 X25519 公钥，64 位 hex；不是账号票据。</summary>
        public string DualServerPublicKey { get; set; } = "";
        public DualProtocol DualProtocol { get; set; } = DualProtocol.Kcp;
        /// <summary>默认验证 Host。使用 IP 拨号而证书签给域名时，显式填域名。</summary>
        public string? QuicServerName { get; set; }
        /// <summary>私有 CA 的 PEM 内容，留空使用系统信任根。</summary>
        public string? QuicRootCertificatePem { get; set; }
        public int DualMaxBufferedBytes { get; set; } = 4 * 1024 * 1024;

        // ---------- 传输（维护者 2026-11-18：C# 经 WebSocket 连玩家接入，照开房间 SDK 的形状） ----------

        /// <summary>
        /// ws:// 或 wss:// 地址（例如 ws://game.example.com:7080/ws，路径与服务端 player_access.{tcp,gate}.websocket.path 一致，缺省 /ws）。
        /// 设了就经 WebSocket 连玩家接入（嵌入 TCP 或独立 Gate 的 websocket 监听），Host / Port 不用；每帧一条二进制消息，握手、票据、
        /// 连接代号、心跳与 TCP 相同。null（缺省）走 TCP。地址原样使用，SDK 不从 TCP 地址推算：通常取 portal 进服应答的地址
        /// （进服请求带 "transport":"ws" 时返回完整的 ws(s)://host:port/path）。
        /// </summary>
        public string? WebSocketUrl { get; set; }
        /// <summary>
        /// 每次连接（含自动重连）新建一个传输。DualMode 启用时使用 DualGateTransport，不能同时设置本工厂。
        /// 未启用 Dual 且本工厂为 null 时按 WebSocketUrl 用 SDK 自带的 WebSocketGateTransport，否则 TcpGateTransport。
        /// Unity WebGL 上没有套接字，用浏览器 WebSocket 实现的 IGateTransport（Unity 包的 BrowserWebSocket；RoostPlatform.Configure
        /// 在 WebGL 上替你填，同时要求设了 WebSocketUrl）。传输的 ConnectAsync 收到的地址是 WebSocketUrl，没设时是 host:port。
        /// </summary>
        public Func<IGateTransport>? TransportFactory { get; set; }
        /// <summary>
        /// 由 Pump 驱动（Unity WebGL 必开；缺省 false，其他平台行为不变）。打开时 SDK 不用线程池与计时器：所有等待回到调用者的
        /// 上下文（Unity 主线程），连接 / 请求 / 心跳超时、心跳间隔、重连退避都由 GameClient.Pump（直接用 Connection 时是
        /// Connection.Pump）按时钟检查。要求：在有 SynchronizationContext 的线程（Unity 主线程）上 ConnectAsync 并每帧 Pump；
        /// 传输的 ConnectAsync / ReceiveAsync 在同一线程上完成、SendAsync 同步完成（浏览器桥接每帧先轮询再 Pump）。
        /// 代价：不 Pump（加载场景卡住主线程、切后台）就不发心跳、不判超时、不重连，超过服务端 idle_timeout 被断开，恢复 Pump 后
        /// 按 AutoReconnect 重连。
        /// </summary>
        public bool PumpDriven { get; set; }
        public TimeSpan ConnectTimeout { get; set; } = TimeSpan.FromSeconds(10);
        public TimeSpan RequestTimeout { get; set; } = TimeSpan.FromSeconds(10);
        public TimeSpan HeartbeatInterval { get; set; } = TimeSpan.FromSeconds(15);
        // 首次连接失败交给调用方；建立连接后异常断线才自动重连。
        // 由业务显式启用；默认只报告断线，业务可重新调用 ConnectAsync。
        public bool AutoReconnect { get; set; } = false;
        public int MaxReconnectAttempts { get; set; } = 8;
        public TimeSpan ReconnectInitialDelay { get; set; } = TimeSpan.FromSeconds(1);
        public TimeSpan ReconnectMaxDelay { get; set; } = TimeSpan.FromSeconds(30);
        public TimeSpan HeartbeatTimeout { get; set; } = TimeSpan.FromSeconds(5);
        public int MaxPayloadBytes { get; set; } = 1024 * 1024;
        public int MaxPendingRequests { get; set; } = 64;
        public int MaxQueuedPushes { get; set; } = 256;

        internal ConnectionOptions Snapshot()
        {
            if (WebSocketUrl != null)
            {
                if (!WebSocketGateTransport.IsWebSocketUrl(WebSocketUrl))
                    throw new ArgumentException($"WebSocketUrl '{WebSocketUrl}' is not a ws:// or wss:// URL.");
            }
            else
            {
                if (string.IsNullOrWhiteSpace(Host)) throw new ArgumentException("Host is required.");
                if (Port < 1 || Port > 65535) throw new ArgumentOutOfRangeException(nameof(Port));
            }
            if (DualProtocol != DualProtocol.Kcp && DualProtocol != DualProtocol.Quic)
                throw new ArgumentOutOfRangeException(nameof(DualProtocol));
            if (DualProtocol == DualProtocol.Quic && DualMode == DualMode.Disabled)
                throw new ArgumentException("The QUIC listener requires Tcp, Udp or Hybrid mode.");
            if (DualMode != DualMode.Disabled)
            {
                if (DualMode < DualMode.Tcp || DualMode > DualMode.Hybrid || WebSocketUrl != null || TransportFactory != null || PumpDriven)
                    throw new ArgumentException("Dual transport needs native sockets and its own host/port; it cannot be combined with WebSocket, PumpDriven or TransportFactory.");
                if (DualProtocol == DualProtocol.Kcp) DualGateTransport.ValidatePublicKey(DualServerPublicKey);
                else if (string.IsNullOrWhiteSpace(QuicServerName ?? Host)) throw new ArgumentException("QUIC TLS server name is required.");
                if (DualMaxBufferedBytes < 16416 || DualMaxBufferedBytes > 64 * 1024 * 1024)
                    throw new ArgumentOutOfRangeException(nameof(DualMaxBufferedBytes));
            }
            CheckTimeout(ConnectTimeout); CheckTimeout(RequestTimeout); CheckTimeout(HeartbeatTimeout);
            CheckTimeout(ReconnectInitialDelay); CheckTimeout(ReconnectMaxDelay);
            if (MaxReconnectAttempts < 1 || ReconnectMaxDelay < ReconnectInitialDelay)
                throw new ArgumentOutOfRangeException(nameof(MaxReconnectAttempts));
            if (HeartbeatInterval < TimeSpan.Zero || HeartbeatInterval.TotalMilliseconds > int.MaxValue)
                throw new ArgumentOutOfRangeException(nameof(HeartbeatInterval));
            if (MaxPayloadBytes <= 0 || MaxPendingRequests <= 0 || MaxQueuedPushes <= 0)
                throw new ArgumentOutOfRangeException(nameof(MaxPayloadBytes));
            return (ConnectionOptions)MemberwiseClone();
        }

        /// <summary>交给传输 ConnectAsync 的地址。</summary>
        internal string Address => WebSocketUrl ?? TcpGateTransport.Address(Host, Port);

        /// <summary>按选项新建一条连接：显式 DualMode 使用 Dual，否则选 TransportFactory 或 WebSocket / TCP。</summary>
        internal IGateTransport NewTransport()
        {
            if (DualMode != DualMode.Disabled)
            {
                int timeout = checked((int)Math.Ceiling(ConnectTimeout.TotalMilliseconds));
                return DualProtocol == DualProtocol.Quic
                    ? DualGateTransport.Quic(DualMode, QuicServerName ?? Host.Trim('[', ']'), QuicRootCertificatePem, DualMaxBufferedBytes, timeout)
                    : new DualGateTransport(DualMode, DualServerPublicKey, DualMaxBufferedBytes, timeout);
            }
            if (TransportFactory != null)
                return TransportFactory() ?? throw new InvalidOperationException("ConnectionOptions.TransportFactory returned null.");
            return WebSocketUrl != null ? (IGateTransport)new WebSocketGateTransport() : new TcpGateTransport();
        }

        private static void CheckTimeout(TimeSpan value)
        {
            if (value <= TimeSpan.Zero || value.TotalMilliseconds > int.MaxValue)
                throw new ArgumentOutOfRangeException(nameof(value));
        }
    }
}
