using System;
using System.Collections.Generic;
using System.IO;
using System.Threading;

namespace Roost.Client.Relay
{
    /// <summary>游戏发布 FIFO 的独立上限。Interval=0 只用玩法的 Flush 时钟，Unity WebGL/PumpDriven 应使用零。</summary>
    public sealed class DeliveryOutboxOptions
    {
        public int MaxFrames { get; set; } = 128;
        // Encoded DL1 metadata/header before the handle adds epoch/generation, plus owned body (includes writing head).
        public int MaxBytes { get; set; } = 4 * 1024 * 1024;
        public int MaxRequests { get; set; } = 128;
        public TimeSpan Interval { get; set; } = TimeSpan.Zero;
    }

    /// <summary>只绑定传入的一条 DL1 连接/任期。new DeliveryOutbox(client.GetDelivery(), options)。
    /// 同一生产者的操作、完整值、增量与改组都走同一队列；必须排序的其他 API 先串行 Flush 再直接写。
    /// 外部撤权时弃用旧范围的待发队列，不能把旧私密数据带到新权限下。入队成功不是写出，写出也不是提交。玩法负责持久保存稳定 ID 和不可变命令，以便重连或崩溃后核对。
    /// 句柄本地一定发不出去的大小（超过单帧且不能分片，或超过组装上限）在入队时就抛 InvalidDataException：放进队列只会在队头
    /// 每次 Flush 都失败，非请求项又无从 Settle，后面的全被挡住。</summary>
    public sealed class DeliveryOutbox : IDisposable
    {
        private sealed class Entry
        {
            internal readonly DeliveryMessage Message; internal readonly int Size;
            internal Entry(DeliveryMessage message, int size) { Message = message; Size = size; }
        }
        private readonly object gate = new object();
        private readonly LinkedList<Entry> items = new LinkedList<Entry>();
        private readonly Dictionary<string,bool> requests = new Dictionary<string,bool>(StringComparer.Ordinal);
        private readonly Func<DeliveryMessage,bool> send;
        /// <summary>入队前按句柄的发送规则查大小（DeliveryHandle.CheckSize）；测试用的裸写函数没有这一层。</summary>
        private readonly Action<DeliveryKind,DeliveryMeta,int>? admit;
        private readonly int maxFrames, maxBytes, maxRequests;
        private readonly TimeSpan interval;
        private Timer? timer;
        private int used;
        private bool closed, writing;
        private Exception? failure;

        public DeliveryOutbox(RelayClient.DeliveryHandle handle, DeliveryOutboxOptions? options = null) : this(Bind(handle), options) { admit = handle.CheckSize; }
        private static Func<DeliveryMessage,bool> Bind(RelayClient.DeliveryHandle handle)
        {
            if (handle == null) throw new ArgumentNullException(nameof(handle));
            return message => {
                var m = message.Meta; var body = message.Body;
                switch (message.Kind)
                {
                    case DeliveryKind.Latest: return handle.PublishLatest(m.Msg,m.Key,m.Version,body,m.Target,m.Group,m.Stream,m.After);
                    case DeliveryKind.Delta: return handle.PublishDelta(m.Msg,m.Key,m.Version,m.Base,body,m.Target,m.Group,m.Stream,m.After);
                    case DeliveryKind.Event: return handle.CommitEvent(m.Request,m.Msg,body,m.Stream,m.Target,m.Group,m.From,m.Ref);
                    case DeliveryKind.Intent: return handle.SubmitIntent(m.Request,m.Msg,body);
                    case DeliveryKind.Group: return handle.SetGroup(m.Group,m.Slots);
                    default: throw new InvalidOperationException("Unexpected DL1 outbox kind.");
                }
            };
        }
        internal DeliveryOutbox(Func<DeliveryMessage,bool> send, DeliveryOutboxOptions? options = null)
        {
            var o = options ?? new DeliveryOutboxOptions();
            this.send = send; maxFrames=o.MaxFrames; maxBytes=o.MaxBytes; maxRequests=o.MaxRequests; interval=o.Interval;
            if (maxFrames <= 0 || maxBytes <= 0 || maxRequests <= 0 || interval < TimeSpan.Zero ||
                interval > TimeSpan.Zero && interval < TimeSpan.FromMilliseconds(1) || interval.TotalMilliseconds > int.MaxValue)
                throw new ArgumentOutOfRangeException(nameof(options));
        }
        public int PendingFrames { get { lock (gate) return items.Count; } }
        public int PendingBytes { get { lock (gate) return used; } }
        public int UnsettledRequests { get { lock (gate) return requests.Count; } }
        /// <summary>包括后台发送时钟的失败；Flush 不会自动重试。</summary>
        public Exception? Failure { get { lock (gate) return failure; } }

        /// <summary>失败队头需查询的稳定请求 ID；非业务请求返回空串。</summary>
        public string FailedRequest { get { lock (gate) return failure == null ? "" : items.First?.Value.Message.Meta.Request ?? ""; } }

        private void ArmLocked()
        {
            if (timer != null || interval == TimeSpan.Zero || closed || failure != null || items.Count == 0) return;
            Timer? mine = null;
            mine = new Timer(_ => { lock (gate) { if (timer == mine) FlushLocked(); } }, null, interval, Timeout.InfiniteTimeSpan);
            timer = mine;
        }
        private void StopLocked() { timer?.Dispose(); timer=null; }
        private void RemoveLocked(LinkedListNode<Entry> node) { used -= node.Value.Size; items.Remove(node); }
        private bool Push(DeliveryKind kind, DeliveryMeta meta, ReadOnlyMemory<byte> body)
        {
            // Do not create an unbounded second queue of producer threads behind a blocked write.
            if (!Monitor.TryEnter(gate)) return false;
            try
            {
                if (closed || writing || failure != null || body.Length > maxBytes) return false;
                var header = DeliveryCodec.Encode(new DeliveryMessage(kind,meta)); // validate/count before copying body
                if (header.Length > maxBytes - body.Length) return false;
                admit?.Invoke(kind, meta, body.Length); // 句柄永远发不出的大小：抛异常，不入队
                int size = header.Length + body.Length;
                LinkedListNode<Entry>? replace = null;
                if (kind == DeliveryKind.Latest) for (var node = items.Last; node != null; node=node.Previous)
                {
                    var p = node.Value.Message; var a=p.Meta;
                    if (p.Kind != kind) break;
                    if (a.Stream != meta.Stream || a.Msg != meta.Msg || a.Key != meta.Key) continue;
                    if (a.Target != meta.Target || a.Group != meta.Group) break;
                    if (meta.Version <= a.Version) return true;
                    if (a.After == meta.After) replace=node;
                    break;
                }
                if ((replace==null && items.Count>=maxFrames) || size > maxBytes-used+(replace?.Value.Size ?? 0)) return false;
                if (meta.Request.Length != 0 && (requests.ContainsKey(meta.Request) || requests.Count >= maxRequests)) return false;
                var owned = new DeliveryMessage(kind,DeliveryCodec.Decode(header).Meta,body.ToArray());
                if (replace != null) RemoveLocked(replace); // preserve order of surviving samples
                items.AddLast(new Entry(owned,size)); used+=size;
                if (owned.Meta.Request.Length != 0) requests.Add(owned.Meta.Request,false);
                ArmLocked(); return true;
            }
            finally { Monitor.Exit(gate); }
        }
        /// <summary>after 只配单席 target 和具名流（规则见 DeliveryHandle.AfterAllowed）；否则 relay 必拒，入队时就抛 ArgumentException。</summary>
        private static DeliveryMeta After(DeliveryMeta meta) =>
            RelayClient.DeliveryHandle.AfterAllowed(meta) ? meta : throw new ArgumentException("DL1 state may wait on an event only for one target seat and a named stream.");
        /// <summary>false 表示未接受（包括 writer 忙）；元数据格式错误抛 ArgumentException，句柄发不出的大小抛 InvalidDataException。Key 应包括对象代次和属性组。</summary>
        public bool PublishLatest(uint msg, string key, ulong version, ReadOnlyMemory<byte> body, uint target=0, string group="", string stream="", ulong after=0)
        {
            if (string.IsNullOrEmpty(key) || version==0) throw new ArgumentException("DL1 latest requires key/version.");
            return Push(DeliveryKind.Latest,After(new DeliveryMeta { Msg=msg, Key=key, Version=version, Target=target, Group=group, Stream=stream, After=after }),body);
        }
        public bool PublishDelta(uint msg, string key, ulong version, ulong baseline, ReadOnlyMemory<byte> body, uint target=0, string group="", string stream="", ulong after=0)
        {
            if (string.IsNullOrEmpty(key) || version==0 || baseline>=version) throw new ArgumentException("Invalid DL1 delta key/version/base.");
            return Push(DeliveryKind.Delta,After(new DeliveryMeta { Msg=msg, Key=key, Version=version, Base=baseline, Target=target, Group=group, Stream=stream, After=after }),body);
        }
        public bool CommitEvent(string request, uint msg, ReadOnlyMemory<byte> body, string stream="", uint target=0, string group="", uint from=0, string intentRef="")
        {
            if (string.IsNullOrEmpty(request) || (from==0)!=string.IsNullOrEmpty(intentRef)) throw new ArgumentException("Invalid DL1 event identity.");
            return Push(DeliveryKind.Event,new DeliveryMeta { Request=request,Msg=msg,Stream=stream,Target=target,Group=group,From=from,Ref=intentRef },body);
        }
        public bool SubmitIntent(string request, uint msg, ReadOnlyMemory<byte> body)
        {
            if (string.IsNullOrEmpty(request)) throw new ArgumentException("DL1 intent requires request ID.");
            return Push(DeliveryKind.Intent,new DeliveryMeta { Request=request,Msg=msg },body);
        }
        public bool SetGroup(string group, uint[] slots)
        {
            if (string.IsNullOrEmpty(group)) throw new ArgumentException("DL1 group requires name.");
            return Push(DeliveryKind.Group,new DeliveryMeta { Group=group, Slots=slots },default);
        }

        private bool FlushLocked()
        {
            StopLocked();
            if (closed || writing || failure != null) return false;
            writing=true;
            try
            {
                while (items.First != null)
                {
                    var node=items.First; var m=node.Value.Message;
                    if (m.Meta.Request.Length != 0) requests[m.Meta.Request]=true;
                    if (!send(m)) throw new IOException("DL1 outbox writer refused or the handle expired.");
                    RemoveLocked(node);
                }
                return true;
            }
            catch (Exception ex) { failure=ex; return false; }
            finally { writing=false; }
        }
        /// <summary>失败时保留可能已写出的队头及未尝试的后缀；不擅自重发或通行后面的操作。</summary>
        public bool Flush() { lock (gate) return FlushLocked(); }
        /// <summary>显式在原句柄上重试相同命令与 ID。先核对结果未知的业务操作。</summary>
        public bool Retry() { lock (gate) { if (writing) return false; failure=null; return FlushLocked(); } }
        /// <summary>仅在玩法核实本房间/席位上该 ID 的终态后调用；本地写成功、admitted 或超时均不是终态。</summary>
        public bool Settle(string request)
        {
            lock (gate)
            {
                if (writing || !requests.TryGetValue(request,out var attempted) || !attempted) return false;
                requests.Remove(request);
                if (failure != null && items.First?.Value.Message.Meta.Request == request)
                { RemoveLocked(items.First!); failure=null; ArmLocked(); }
                return true;
            }
        }
        /// <summary>显式丢弃本地调度，不代表撤销已写请求。玩法账本仍需用原 ID 查询。</summary>
        public void Dispose()
        {
            lock (gate)
            {
                if (writing) throw new InvalidOperationException("Cannot dispose DL1 outbox from writer callback.");
                StopLocked(); closed=true; items.Clear(); used=0; requests.Clear();
            }
        }
    }
}
