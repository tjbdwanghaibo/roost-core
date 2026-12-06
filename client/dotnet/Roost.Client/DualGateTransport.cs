using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.IO;
using System.Net;
using System.Runtime.InteropServices;
using System.Text;
using System.Threading;
using System.Threading.Tasks;

namespace Roost.Client
{
    public enum DualProtocol { Kcp, Quic }
    public enum DualMode : uint { Disabled = 0, Tcp = 1, Udp = 2, Hybrid = 3 }

    /// <summary>
    /// 共享 native 传输会话；Hybrid 默认使用选定的 UDP 承载，故障后由同一会话的 TCP 续传。
    /// 上层 TcpSession 始终持有同一实例，切换不会结束 ReceiveAsync 或触发业务断线。
    /// 依赖 roost_client 原生插件；浏览器 WebGL 使用现有 WebSocket。
    /// </summary>
    public sealed class DualGateTransport : IGateTransport
    {
#if UNITY_IOS && !UNITY_EDITOR
        private const string Library = "__Internal";
#else
        private const string Library = "roost_client";
#endif
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl, CharSet = CharSet.Ansi)]
        private static extern IntPtr roost_transport_create(string address, ushort port, uint mode, string key, uint capacity, uint timeout);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl, CharSet = CharSet.Ansi)]
        private static extern IntPtr roost_transport_create_quic(string address, ushort port, uint mode, string serverName, string? caPem, uint capacity, uint timeout);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern int roost_has_quic();
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern int roost_transport_network_changed(IntPtr handle);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern int roost_transport_poll(IntPtr handle, uint wait);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern int roost_transport_write(IntPtr handle, byte[] data, UIntPtr size);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern int roost_transport_read(IntPtr handle, byte[] data, UIntPtr size);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern void roost_transport_wake(IntPtr handle);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern uint roost_transport_active_link(IntPtr handle);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern UIntPtr roost_transport_error(IntPtr handle, StringBuilder error, UIntPtr size);
        [DllImport(Library, CallingConvention = CallingConvention.Cdecl)]
        private static extern void roost_transport_destroy(IntPtr handle);

        private readonly object gate = new object();
        private readonly DualMode mode;
        private readonly string publicKey;
        private readonly string? tlsName, caPem;
        private readonly uint capacity, timeout;
        private readonly CancellationTokenSource lifetime = new CancellationTokenSource();
        private IntPtr handle;
        private bool disposed, started;
        private Exception? failure;
        // 连上后由专用线程驱动 native：poll 在 select 里等待网络（最多 10ms），写入用 wake 打断，
        // 收到的数据移入有界 inbox。inbox 满时不再从 native 读，未读数据继续占用 Gate 的发送窗口。
        // raw poll 只因新网络事件、wake 或期限醒来，已有的 native 未读数据不会导致忙转。
        private Thread? driver;
        private readonly Queue<byte[]> inbox = new Queue<byte[]>();
        private int inboxBytes, inboxOffset, waitingWriters;
        private TaskCompletionSource<bool> changed = NewSignal();

        public DualGateTransport(DualMode mode, string serverPublicKey,
                                 int maxBufferedBytes = 4 * 1024 * 1024, int connectTimeoutMilliseconds = 5000)
            : this(mode, serverPublicKey, null, null, maxBufferedBytes, connectTimeoutMilliseconds) { }

        public static DualGateTransport Quic(DualMode mode, string serverName, string? caPem = null,
                                              int maxBufferedBytes = 4 * 1024 * 1024, int connectTimeoutMilliseconds = 5000)
        {
            if (mode < DualMode.Tcp || mode > DualMode.Hybrid) throw new ArgumentOutOfRangeException(nameof(mode));
            if (string.IsNullOrWhiteSpace(serverName)) throw new ArgumentException("QUIC TLS server name is required.", nameof(serverName));
            if (roost_has_quic() == 0) throw new NotSupportedException("Build the native roost_client plugin with ROOST_WITH_QUIC=ON.");
            return new DualGateTransport(mode, "", serverName, caPem, maxBufferedBytes, connectTimeoutMilliseconds);
        }

        private DualGateTransport(DualMode mode, string serverPublicKey, string? serverName, string? caPem,
                                  int maxBufferedBytes, int connectTimeoutMilliseconds)
        {
            if (mode < DualMode.Tcp || mode > DualMode.Hybrid) throw new ArgumentOutOfRangeException(nameof(mode));
            if (serverName == null) ValidatePublicKey(serverPublicKey);
            tlsName = serverName; this.caPem = caPem;
            if (maxBufferedBytes < 16416 || maxBufferedBytes > 64 * 1024 * 1024) throw new ArgumentOutOfRangeException(nameof(maxBufferedBytes));
            if (connectTimeoutMilliseconds <= 0) throw new ArgumentOutOfRangeException(nameof(connectTimeoutMilliseconds));
            this.mode = mode; publicKey = serverPublicKey;
            capacity = (uint)maxBufferedBytes; timeout = (uint)connectTimeoutMilliseconds;
        }

        /// <summary>主承载；Hybrid 返回 Udp 时，大块仍可同时经 TCP 发送。</summary>
        public DualMode ActiveLink
        {
            get { lock (gate) { Check(); return (DualMode)roost_transport_active_link(handle); } }
        }

        /// <summary>切网后认证 KCP Hybrid 或 QUIC 的新路径，返回是否已受理。</summary>
        public bool NotifyNetworkChanged()
        {
            lock (gate)
            {
                if (handle == IntPtr.Zero || disposed || failure != null) return false;
                roost_transport_wake(handle);
                return roost_transport_network_changed(handle) == 1;
            }
        }

        internal static void ValidatePublicKey(string key)
        {
            if (key == null || key.Length != 64) throw new ArgumentException("DualServerPublicKey must be a pinned 32-byte hex X25519 public key.");
            foreach (char c in key)
                if (!((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')))
                    throw new ArgumentException("DualServerPublicKey is not hexadecimal.");
        }

        public async Task ConnectAsync(string address, CancellationToken cancellation)
        {
            lock (gate)
            {
                if (disposed) throw new ObjectDisposedException(nameof(DualGateTransport));
                if (started) throw new InvalidOperationException("A transport instance connects once.");
                started = true;
            }
            // 一个总期限覆盖 DNS 与所有地址候选。重试只发生在传输握手内，业务鉴权由
            // TcpSession 在本方法成功后发送一次；Dispose 也要能打断仍在等待 DNS 的连接。
            using var budget = CancellationTokenSource.CreateLinkedTokenSource(cancellation, lifetime.Token);
            budget.CancelAfter(checked((int)timeout));
            using var canceled = budget.Token.Register(Dispose);
            var elapsed = Stopwatch.StartNew();
            try
            {
                var endpoint = new Uri("tcp://" + address);
                if (endpoint.Port < 1 || endpoint.Port > ushort.MaxValue) throw new ArgumentException("Gate address must have a port in 1..65535.", nameof(address));
                IPAddress[] addresses = await ResolveAsync(endpoint.Host.Trim('[', ']'), budget.Token).ConfigureAwait(false);
                budget.Token.ThrowIfCancellationRequested();
                if (addresses.Length == 0) throw new IOException("Gate address has no IP address.");
                Exception? lastError = null;
                for (int index = 0; index < addresses.Length; index++)
                {
                    budget.Token.ThrowIfCancellationRequested();
                    // 一个没有监听的 IPv6/IPv4 地址不能吃光后续候选的握手机会。
                    uint attemptTimeout = (uint)Math.Max(1, ((long)timeout - elapsed.ElapsedMilliseconds) / (addresses.Length - index));
                    try
                    {
                        await ConnectAddressAsync(addresses[index], (ushort)endpoint.Port, attemptTimeout, budget.Token).ConfigureAwait(false);
                        // 唯一的驱动线程只处理网络。业务回调仍走 SDK 的原有 Pump/派发路径。
                        lock (gate)
                        {
                            if (disposed) throw new ObjectDisposedException(nameof(DualGateTransport));
                            driver = new Thread(Drive) { IsBackground = true, Name = "roost-dual-transport" };
                            driver.Start();
                        }
                        return;
                    }
                    catch (IOException error)
                    {
                        lastError = error;
                        lock (gate) DestroyHandle();
                    }
                }
                throw new IOException("Dual transport could not connect to any resolved Gate address.", lastError);
            }
            catch { Dispose(); cancellation.ThrowIfCancellationRequested(); throw; }
        }

        private async Task ConnectAddressAsync(IPAddress address, ushort port, uint attemptTimeout, CancellationToken cancellation)
        {
            lock (gate)
            {
                if (disposed) throw new ObjectDisposedException(nameof(DualGateTransport));
                handle = tlsName == null
                    ? roost_transport_create(address.ToString(), port, (uint)mode, publicKey, capacity, attemptTimeout)
                    : roost_transport_create_quic(address.ToString(), port, (uint)mode, tlsName, caPem, capacity, attemptTimeout);
                if (handle == IntPtr.Zero) throw new IOException("Native dual transport creation failed.");
            }
            while (true)
            {
                cancellation.ThrowIfCancellationRequested();
                lock (gate)
                {
                    Check(); int result = roost_transport_poll(handle, 0);
                    if (result < 0) throw NativeError();
                    if (result == 1) return;
                }
                await Task.Delay(5, cancellation).ConfigureAwait(false);
            }
        }

        private static async Task<IPAddress[]> ResolveAsync(string host, CancellationToken cancellation)
        {
            cancellation.ThrowIfCancellationRequested();
            if (IPAddress.TryParse(host, out var literal)) return new[] { literal };
            var lookup = Dns.GetHostAddressesAsync(host);
            var canceled = new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);
            using (cancellation.Register(() => canceled.TrySetResult(true)))
            {
                if (await Task.WhenAny(lookup, canceled.Task).ConfigureAwait(false) != lookup)
                {
                    // netstandard2.1 的 DNS 没有取消入口；结束调用方等待，并观察系统查询的迟到失败。
                    _ = lookup.ContinueWith(task => { _ = task.Exception; }, CancellationToken.None,
                        TaskContinuationOptions.OnlyOnFaulted | TaskContinuationOptions.ExecuteSynchronously, TaskScheduler.Default);
                    cancellation.ThrowIfCancellationRequested();
                }
                return await lookup.ConfigureAwait(false);
            }
        }

        private static TaskCompletionSource<bool> NewSignal() =>
            new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);

        // 唤醒所有等待者重新检查状态（新数据、窗口腾出、失败或释放）。调用方持有 gate。
        private void SignalLocked()
        {
            var previous = changed;
            changed = NewSignal();
            previous.TrySetResult(true);
        }

        // poll 与 read 不持 gate：native 内部串行化调用，Dispose 先等本线程退出再销毁句柄。
        private void Drive()
        {
            var buffer = new byte[16384];
            IntPtr native;
            lock (gate) native = handle;
            try
            {
                while (true)
                {
                    lock (gate)
                    {
                        if (disposed || failure != null) return;
                    }
                    if (roost_transport_poll(native, 10) < 0) throw NativeError(native);
                    bool received = false;
                    while (true)
                    {
                        lock (gate)
                        {
                            if (disposed || inboxBytes >= capacity) break;
                        }
                        int n = roost_transport_read(native, buffer, (UIntPtr)buffer.Length);
                        if (n < 0) throw NativeError(native);
                        if (n == 0) break;
                        var data = new byte[n];
                        Buffer.BlockCopy(buffer, 0, data, 0, n);
                        lock (gate) { inbox.Enqueue(data); inboxBytes += n; }
                        received = true;
                    }
                    // 有新数据，或有写入在等背压解除（窗口可能在这一轮腾出）时才唤醒。
                    lock (gate)
                    {
                        if (received || waitingWriters != 0) SignalLocked();
                    }
                }
            }
            catch (Exception error)
            {
                lock (gate) { failure ??= error; SignalLocked(); }
            }
        }

        private async Task WaitChangedAsync(Task signal, CancellationToken cancellation)
        {
            if (!cancellation.CanBeCanceled) { await signal.ConfigureAwait(false); return; }
            var canceled = new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);
            using (cancellation.Register(() => canceled.TrySetResult(true)))
                await Task.WhenAny(signal, canceled.Task).ConfigureAwait(false);
            cancellation.ThrowIfCancellationRequested();
        }

        public async Task SendAsync(byte[] frame, CancellationToken cancellation)
        {
            if (frame == null) throw new ArgumentNullException(nameof(frame));
            if (frame.Length == 0) return;
            while (true)
            {
                cancellation.ThrowIfCancellationRequested();
                Task wait;
                lock (gate)
                {
                    Check();
                    // 先打断正在等待的 poll，写入不必等它的 10ms 超时才拿到 native 锁、才被发送。
                    roost_transport_wake(handle);
                    int count = roost_transport_write(handle, frame, (UIntPtr)frame.Length);
                    if (count < 0) throw NativeError();
                    if (count == frame.Length) { roost_transport_wake(handle); return; }
                    if (count != 0) throw new IOException("Partial session admission.");
                    wait = changed.Task;
                    waitingWriters++;
                }
                try { await WaitChangedAsync(wait, cancellation).ConfigureAwait(false); }
                finally { lock (gate) waitingWriters--; }
            }
        }

        public async Task<int> ReceiveAsync(byte[] buffer, int offset, int count, CancellationToken cancellation)
        {
            if (buffer == null) throw new ArgumentNullException(nameof(buffer));
            if (offset < 0 || count < 0 || offset > buffer.Length - count) throw new ArgumentOutOfRangeException(nameof(offset));
            if (count == 0) return 0;
            while (true)
            {
                cancellation.ThrowIfCancellationRequested();
                Task wait;
                lock (gate)
                {
                    if (inbox.Count != 0)
                    {
                        byte[] head = inbox.Peek();
                        int n = Math.Min(count, head.Length - inboxOffset);
                        Buffer.BlockCopy(head, inboxOffset, buffer, offset, n);
                        inboxOffset += n;
                        inboxBytes -= n;
                        if (inboxOffset == head.Length) { inbox.Dequeue(); inboxOffset = 0; }
                        // 腾出 inbox 后让驱动线程立刻继续读，native 再把窗口通告给 Gate。
                        if (driver != null && handle != IntPtr.Zero) roost_transport_wake(handle);
                        return n;
                    }
                    // 已收到的数据先交付；会话结束后才报告失败。
                    Check();
                    wait = changed.Task;
                }
                await WaitChangedAsync(wait, cancellation).ConfigureAwait(false);
            }
        }

        private void Check()
        {
            if (disposed) throw new ObjectDisposedException(nameof(DualGateTransport));
            if (failure != null) throw new IOException("Transport session failed.", failure);
            if (handle == IntPtr.Zero) throw new InvalidOperationException("Not connected.");
        }
        private IOException NativeError() => NativeError(handle);
        private static IOException NativeError(IntPtr native)
        {
            var text = new StringBuilder(512);
            roost_transport_error(native, text, (UIntPtr)512);
            return new IOException(text.ToString());
        }
        private void DestroyHandle()
        {
            if (handle != IntPtr.Zero) { roost_transport_destroy(handle); handle = IntPtr.Zero; }
        }
        public void Dispose()
        {
            Thread? running;
            lock (gate)
            {
                if (disposed) return;
                disposed = true;
                lifetime.Cancel();
                running = driver;
                if (running != null && handle != IntPtr.Zero) roost_transport_wake(handle);
                SignalLocked();
            }
            // 驱动线程在 gate 外调用 native：先等它退出，句柄销毁不能与 poll/read 重叠。
            if (running != null && running != Thread.CurrentThread) running.Join();
            lock (gate) DestroyHandle();
        }
    }
}
