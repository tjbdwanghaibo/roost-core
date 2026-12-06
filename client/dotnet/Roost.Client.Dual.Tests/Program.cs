using System;
using System.IO;
using System.Linq;
using System.Net;
using System.Net.Sockets;
using System.Threading;
using System.Threading.Tasks;
using Roost.Client;

bool kcpMove = args.Length == 4 && args[3] == "--kcp-move", kcpAuto = args.Length == 4 && args[3] == "--kcp-auto";
bool quic = args.Length == 4 && !kcpMove && !kcpAuto;
if (args.Length != 3 && args.Length != 4) throw new ArgumentException("port public-key-or-ca-file mode [tls-name]");
var mode = (DualMode)uint.Parse(args[2]);
using var deadline = new CancellationTokenSource(TimeSpan.FromSeconds(20));
if (!quic && mode == DualMode.Tcp) await CheckTransportCancellation(args[1]);
using var connection = new Connection(new ConnectionOptions
{
    // localhost 会返回 IPv6/IPv4；Go fixture 只监听 IPv4，不能假设 DNS 第一项可连。
    Host = "localhost", Port = int.Parse(args[0]), DualMode = mode, DualServerPublicKey = args[1],
    DualProtocol = quic ? DualProtocol.Quic : DualProtocol.Kcp,
    QuicServerName = quic ? args[3] : null, QuicRootCertificatePem = quic ? File.ReadAllText(args[1]) : null,
    ConnectTimeout = TimeSpan.FromSeconds(5), RequestTimeout = TimeSpan.FromSeconds(5),
    HeartbeatInterval = TimeSpan.Zero
});
await connection.ConnectAsync("dual-test", deadline.Token);
int responses = 0, pushes = 0;
for (int i = 0; i < 32; ++i)
{
    if ((quic || kcpMove) && (i == 4 || i == 14) && connection.NotifyNetworkChanged() != (mode != DualMode.Tcp)) throw new Exception("Migration request rejected");
    byte[] body = Enumerable.Repeat((byte)i, i % 2 == 0 ? 20 * 1024 : 128).ToArray();
    Packet response = await connection.RequestAsync(100, 101, body, deadline.Token);
    if (!response.Payload.Span.SequenceEqual(body)) throw new Exception("Incorrect response");
    ++responses;
    while (pushes <= i)
    {
        if (connection.State != ConnectionState.Ready) throw new Exception("Business session disconnected during takeover", connection.LastError);
        if (connection.TryDequeuePush(out var push, out long version))
        {
            if (version != 1 || push!.MessageId != 200 || push.Kind != PayloadKind.Sync || !push.Payload.Span.SequenceEqual(body))
                throw new Exception("Duplicate or reordered Sync push");
            ++pushes;
        }
        else await Task.Delay(1, deadline.Token);
    }
}
if (connection.State != ConnectionState.Ready || connection.ConnectionVersion != 1 || connection.TryDequeueReconnectResult(out _))
    throw new Exception("Business session ended or reconnected");
Console.WriteLine($"responses={responses} sync={pushes} closed=0 version={connection.ConnectionVersion} options-mode={mode}");

// 真实 socket 已接受、但对端不回复传输握手：取消、Dispose 与自身连接期限都必须结束等待并关闭 FD。
static async Task CheckTransportCancellation(string publicKey)
{
    foreach (string action in new[] { "cancel", "dispose", "timeout" })
    {
        var listener = new TcpListener(IPAddress.Loopback, 0);
        listener.Start();
        try
        {
            using var transport = new DualGateTransport(DualMode.Tcp, publicKey, connectTimeoutMilliseconds: action == "timeout" ? 100 : 5000);
            using var canceled = new CancellationTokenSource();
            var connecting = transport.ConnectAsync(listener.LocalEndpoint.ToString()!, canceled.Token);
            using var peer = await listener.AcceptTcpClientAsync().WaitAsync(TimeSpan.FromSeconds(2));
            if (action == "cancel") canceled.Cancel();
            if (action == "dispose") transport.Dispose();
            try
            {
                await connecting.WaitAsync(TimeSpan.FromSeconds(2));
                throw new Exception($"{action} unexpectedly completed handshake");
            }
            catch (OperationCanceledException) { }
            catch (ObjectDisposedException) when (action == "dispose") { }
            catch (IOException) when (action == "timeout") { }
            // Hello 可能已经写出；一直读到 EOF，证明失败路径确实释放了底层 socket。
            var buffer = new byte[256];
            using var closeBudget = new CancellationTokenSource(TimeSpan.FromSeconds(2));
            while (await peer.GetStream().ReadAsync(buffer, closeBudget.Token) != 0) { }
            transport.Dispose(); // 幂等；不能再次访问已释放 native handle。
        }
        finally { listener.Stop(); }
    }
    Console.WriteLine("cancel/dispose/timeout close native sockets");
}
