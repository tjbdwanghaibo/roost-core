using System;
using System.Collections.Generic;
using System.Net;
using System.Net.Sockets;
using System.Threading;
using System.Threading.Tasks;

namespace FpsArena.Net
{
    // 单次连接的生命周期。所有网络 I/O 均在后台；gate 只保护短小的队列/状态操作。
    public sealed class FpsRoomClient : IDisposable
    {
        private const int ReceiveCapacity = 64, QueuedObjectLimit = 2 * 65536, SendCapacity = 4;
        private readonly object gate = new object();
        private readonly TaskCompletionSource<bool> ended = new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);
        private readonly Queue<RoomUpdate> updates = new Queue<RoomUpdate>(ReceiveCapacity);
        private readonly Queue<byte[]> outgoing = new Queue<byte[]>(SendCapacity);
        private int queuedObjects;
        private RoomState state = RoomState.Idle;
        private string error = string.Empty;
        private TcpClient active;
        private RoomWelcome welcome;
        private uint lastQueuedSeq;

        public RoomState State { get { lock (gate) return state; } }
        public string Error { get { lock (gate) return error; } }

        public void Connect(string host, int port, string token) => Connect(host, port, token, false);

        public void Connect(string host, int port, string token, bool graphics)
        {
            if (string.IsNullOrWhiteSpace(host)) throw new ArgumentException("Host is required.", nameof(host));
            if (port < 1 || port > 65535) throw new ArgumentOutOfRangeException(nameof(port));
            byte[] hello = V1Wire.HelloFrame(token, graphics);
            lock (gate)
            {
                if (state != RoomState.Idle)
                {
                    Array.Clear(hello, 0, hello.Length);
                    throw new InvalidOperationException("Create a fresh FpsRoomClient for each connection.");
                }
                state = RoomState.Connecting;
            }
            // 不捕获 Unity SynchronizationContext；密钥字符串不保存在实例或后台闭包中。
            Task.Run(() => Run(host, port, hello, graphics));
        }

        public bool TryGetWelcome(out RoomWelcome value)
        {
            lock (gate) { value = welcome; return welcome.Seat != 0; }
        }

        public bool TryDequeue(out RoomUpdate update)
        {
            lock (gate)
            {
                if (updates.Count == 0) { update = null; return false; }
                update = updates.Dequeue();
                queuedObjects -= update.Objects.Count;
                Monitor.PulseAll(gate);
                return true;
            }
        }

        public bool SendMove(double moveX, double moveZ) => SendMove(moveX, moveZ, out _);
        public bool SendMove(double moveX, double moveZ, out uint seq) =>
            SendInput(moveX, moveZ, RoomAction.None, 0, 0, 0, 0, out seq);

        public bool SendInput(double moveX, double moveZ, RoomAction action, double aimX, double aimY,
                              double aimZ, ulong seenTick, out uint seq, bool sprint = false) =>
            SendMotion(moveX, moveZ, action, aimX, aimY, aimZ, seenTick, false, false, 0, 0, out seq, sprint);

        public bool SendMotion(double moveX, double moveZ, RoomAction action, double aimX, double aimY,
                               double aimZ, ulong seenTick, bool jump, bool navigate, double goalX, double goalZ,
                               out uint seq, bool sprint = false)
        {
            seq = 0;
            lock (gate)
            {
                if (state != RoomState.Ready || lastQueuedSeq == uint.MaxValue || outgoing.Count >= SendCapacity) return false;
                uint nextSeq = lastQueuedSeq + 1;
                var frame = V1Wire.InputFrame(nextSeq, moveX, moveZ, action, aimX, aimY, aimZ, seenTick,
                                              jump, navigate, goalX, goalZ, sprint);
                if (frame == null) return false;
                outgoing.Enqueue(frame);
                seq = lastQueuedSeq = nextSeq;
                Monitor.PulseAll(gate);
                return true;
            }
        }

        private async Task Run(string host, int port, byte[] hello, bool graphics)
        {
            TcpClient peer = null;
            try
            {
                RoomWelcome admitted;
                NetworkStream stream;
                byte[] header = new byte[5];
                // 总截止时间也覆盖 DNS、connect、碎片化欢迎帧；收到欢迎后可无限等开局。
                using (var timer = new Timer(_ => Fail("V1: connection/handshake timed out.", true), null, 5000, Timeout.Infinite))
                {
                    IPAddress[] addresses;
                    if (IPAddress.TryParse(host, out var ip)) addresses = new[] { ip };
                    else
                    {
                        // netstandard2.1 的系统 DNS 不支持取消。会话不等待迟到的系统解析，也不让它持有 token 或本实例。
                        var lookup = Dns.GetHostAddressesAsync(host);
                        if (await Task.WhenAny(lookup, ended.Task).ConfigureAwait(false) != lookup)
                        {
                            _ = lookup.ContinueWith(t => { _ = t.Exception; }, CancellationToken.None,
                                TaskContinuationOptions.OnlyOnFaulted | TaskContinuationOptions.ExecuteSynchronously, TaskScheduler.Default);
                            return;
                        }
                        addresses = await lookup.ConfigureAwait(false);
                    }
                    SocketException connectError = null;
                    foreach (IPAddress address in addresses)
                    {
                        if (address.AddressFamily != AddressFamily.InterNetwork && address.AddressFamily != AddressFamily.InterNetworkV6) continue;
                        lock (gate) { if (state != RoomState.Connecting) return; }
                        peer = new TcpClient(address.AddressFamily);
                        lock (gate)
                        {
                            if (state != RoomState.Connecting) return;
                            active = peer;
                        }
                        try { await peer.ConnectAsync(address, port).ConfigureAwait(false); break; }
                        catch (SocketException ex)
                        {
                            connectError = ex;
                            lock (gate) { if (ReferenceEquals(active, peer)) active = null; }
                            peer.Close(); peer = null;
                        }
                    }
                    if (peer == null) throw connectError ?? new SocketException((int)SocketError.HostNotFound);
                    peer.NoDelay = true;
                    stream = peer.GetStream();
                    stream.WriteTimeout = 1000;
                    stream.Write(hello, 0, hello.Length);
                    Array.Clear(hello, 0, hello.Length);
                    admitted = V1Wire.ParseWelcome(V1Wire.ReadFrame(stream, header, graphics ? V1Wire.ShotWelcome : V1Wire.Welcome, 20));
                    lock (gate)
                    {
                        if (state != RoomState.Connecting) return;
                        welcome = admitted;
                        lastQueuedSeq = admitted.LastAcceptedSeq;
                        state = RoomState.Ready;
                    }
                }
                // 唯一 writer 维护发送顺序；不让阻塞的下行 Read 卡住上行。
                var writer = new Thread(() => WriteLoop(stream)) { IsBackground = true, Name = "FPS V1 input" };
                writer.Start();
                var decoder = new V1Decoder(admitted, graphics);
                var updateKind = graphics ? V1Wire.ShotUpdate : V1Wire.Update;
                while (true)
                {
                    var u = decoder.Apply(V1Wire.ReadFrame(stream, header, updateKind, V1Wire.MaxUpdate));
                    lock (gate)
                    {
                        // 对慢主线程施加 TCP 背压；不跳过 delta、不丢事件。取消会 Pulse 解除等待。
                        while (state == RoomState.Ready &&
                               (updates.Count >= ReceiveCapacity || queuedObjects + u.Objects.Count > QueuedObjectLimit))
                            Monitor.Wait(gate);
                        if (state != RoomState.Ready) return;
                        updates.Enqueue(u);
                        queuedObjects += u.Objects.Count;
                    }
                }
            }
            catch (Exception ex) { Fail(ex.Message); }
            finally
            {
                if (peer != null) peer.Close();
                Array.Clear(hello, 0, hello.Length);
            }
        }

        private void WriteLoop(NetworkStream stream)
        {
            try
            {
                while (true)
                {
                    byte[] frame;
                    lock (gate)
                    {
                        while (state == RoomState.Ready && outgoing.Count == 0) Monitor.Wait(gate);
                        if (state != RoomState.Ready) return;
                        frame = outgoing.Dequeue();
                    }
                    stream.Write(frame, 0, frame.Length);
                }
            }
            catch (Exception ex) { Fail(ex.Message); }
        }

        private void Fail(string reason, bool handshakeOnly = false)
        {
            TcpClient old;
            lock (gate)
            {
                if (state != RoomState.Connecting && (handshakeOnly || state != RoomState.Ready)) return;
                state = RoomState.Faulted; error = reason;
                old = active; active = null;
                outgoing.Clear();
                Monitor.PulseAll(gate);
            }
            ended.TrySetResult(true);
            old?.Close(); // 只由后台线程调用，锁外关闭解除对端线程的阻塞。
        }

        public void Dispose()
        {
            TcpClient old;
            lock (gate)
            {
                if (state == RoomState.Closed) return;
                state = RoomState.Closed;
                old = active; active = null;
                welcome = default;
                outgoing.Clear(); updates.Clear(); queuedObjects = 0;
                Monitor.PulseAll(gate);
            }
            ended.TrySetResult(true);
            if (old != null) ThreadPool.QueueUserWorkItem(_ => old.Close());
        }
    }
}
