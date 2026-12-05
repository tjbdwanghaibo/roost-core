using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;

namespace Roost.Client.Relay
{
    /// <summary>只与同一份玩法状态一起保存和恢复；不能用 Relay 回执或服务器水位代替。</summary>
    public sealed class DeliveryProgress
    {
        public string RoomId { get; }
        public string Incarnation { get; }
        public uint Slot { get; }
        public IReadOnlyDictionary<string, ulong> Applied { get; }
        public DeliveryProgress(string roomId, string incarnation, uint slot, IReadOnlyDictionary<string, ulong> applied)
        { RoomId = roomId; Incarnation = incarnation; Slot = slot; Applied = applied.ToDictionary(p => p.Key, p => p.Value, StringComparer.Ordinal); }
    }

    public sealed partial class RelayClient
    {
        private string lastPolicy = "", lastIncarnation = "";
        private ulong lastGeneration;
        private int DeliveryFrameLimit => Math.Min(options.DeliveryFrameBytes, options.MaxPayloadBytes);
        private int DeliveryAssemblyLimit => (int)Math.Min(DeliveryChunks.MaxAssembly, (long)options.SnapshotMaxBytes + 8192);
        private string progressRoom = "", progressIncarnation = "";
        private uint progressSlot;
        private Dictionary<string, ulong> applied = new Dictionary<string, ulong>(StringComparer.Ordinal);
        // 已撤销的旧义务止于 floor；它不是玩法进度，不进入存档或 Applied。
        private readonly Dictionary<string, ulong> floors = new Dictionary<string, ulong>(StringComparer.Ordinal);
        private ulong ResumeCursorLocked(string stream)
        { applied.TryGetValue(stream, out var cursor); floors.TryGetValue(stream, out var floor); return Math.Max(cursor, floor); }
        private DeliveryHandle? deliveryHandle;
        private Func<DeliveryHandle, DeliveryMessage, bool>? onDelivery;

        /// <summary>Pump 线程派发。仅在玩法真正应用 Event、Latest/Delta 或 Checkpoint 后返回 true。通知类消息的返回值忽略。</summary>
        public void OnDelivery(Func<DeliveryHandle, DeliveryMessage, bool>? handler) { lock (gate) onDelivery = handler; }

        public DeliveryProgress CaptureDeliveryProgress()
        { lock (gate) return new DeliveryProgress(progressRoom, progressIncarnation, progressSlot, applied); }

        public void RestoreDeliveryProgress(DeliveryProgress progress)
        {
            if (progress == null || string.IsNullOrEmpty(progress.RoomId) || string.IsNullOrEmpty(progress.Incarnation) || progress.Slot == 0)
                throw new ArgumentException("Missing DL1 save identity.", nameof(progress));
            lock (gate)
            {
                if (disposed || running) throw new InvalidOperationException("Restore gameplay and its saved progress before connecting.");
                progressRoom = progress.RoomId; progressIncarnation = progress.Incarnation; progressSlot = progress.Slot;
                floors.Clear();
                applied = progress.Applied.ToDictionary(p => p.Key, p => p.Value, StringComparer.Ordinal);
            }
        }

        private void InstallDeliveryLocked(RelaySession s)
        {
            lastPolicy = s.Delivery; lastGeneration = s.Generation; lastIncarnation = s.Incarnation;
            if (s.Delivery == "" || progressRoom != s.Room || progressIncarnation != s.Incarnation || progressSlot != s.Welcome.Slot)
            {
                applied = new Dictionary<string, ulong>(StringComparer.Ordinal);
                floors.Clear();
            }
            progressRoom = s.Room; progressIncarnation = s.Incarnation; progressSlot = s.Welcome.Slot;
            deliveryHandle = null; // Never reuse a state baseline, repair request or candidate proof on a new connection.
        }

        /// <summary>取得绑定眼下连接、任期与角色的发送句柄。异步裁决前留住该句柄，不能在完成后另取一个为旧结果续权。</summary>
        public DeliveryHandle GetDelivery()
        {
            lock (gate)
            {
                if (disposed || current == null || current.Delivery == "") throw new InvalidOperationException("No negotiated DL1 connection.");
                if (deliveryHandle == null || !deliveryHandle.LiveLocked()) deliveryHandle = new DeliveryHandle(this, current, role.Epoch, role.IsHost, candidate);
                return deliveryHandle;
            }
        }

        private void ResumeStreams(RelaySession s)
        {
            if (s.Delivery == "") return;
            DeliveryHandle h;
            lock (gate)
            {
                if (disposed || current != s) return;
                h = GetDelivery();
            }
            h.Resume(""); // Discovery only. The server returns the streams this incarnation/seat may still read.
        }

        /// <summary>上行调用成功只表示写出，不表示 admitted/committed/applied；终态、gap、caught_up、need_full 等均由 Receipt 说明。</summary>
        public sealed class DeliveryHandle
        {
            private readonly RelayClient c;
            private readonly RelaySession session;
            private readonly bool host, candidate;
            public ulong Epoch { get; }
            public ulong Generation => session.Generation;
            public string Incarnation => session.Incarnation;
            internal DeliveryHandle(RelayClient c, RelaySession s, ulong epoch, bool host, bool candidate)
            { this.c = c; session = s; Epoch = epoch; this.host = host; this.candidate = candidate; }
            internal bool LiveLocked() => !c.disposed && c.deliveryHandle == this && c.current == session && !session.Stop.IsCancellationRequested && c.role.Epoch == Epoch && c.candidate == candidate && c.role.IsHost == host;

            // All metadata used for an outbound command is created here; no public path accepts forged cursors/from or a raw Applied/Ready.
            private bool Send(DeliveryKind kind, DeliveryMeta meta, ReadOnlyMemory<byte> body = default)
            {
                lock (c.gate) if (!LiveLocked()) return false;
                int frameLimit = c.DeliveryFrameLimit;
                if (frameLimit <= 0 || body.Length > Math.Max(frameLimit, DeliveryChunks.Allowed(kind) ? c.DeliveryAssemblyLimit : 0)) throw new InvalidDataException("DL1 payload exceeds the limit.");
                meta.Epoch = Epoch; meta.Generation = Generation;
                var payload = DeliveryCodec.Encode(new DeliveryMessage(kind, meta, body));
                if (payload.Length > frameLimit)
                {
                    if (!DeliveryChunks.Allowed(kind) || payload.Length > c.DeliveryAssemblyLimit || frameLimit <= DeliveryChunks.Header)
                        throw new InvalidDataException("Only a bounded Latest or Checkpoint may exceed the DL1 frame limit.");
                    lock (c.gate) if (!LiveLocked()) return false;
                    return session.WriteFragments(payload, frameLimit, c.DeliveryAssemblyLimit);
                }
                var data = RelayCodec.Encode(new RelayFrame(RelayChannel.Control, 0, RelayOps.DeliveryUp, payload), frameLimit);
                // Pin the transport. A role switch after the check is fenced at Relay by the encoded epoch and generation.
                lock (c.gate) if (!LiveLocked()) return false;
                return session.Write(data);
            }

            public bool SubmitIntent(string request, uint msg, ReadOnlyMemory<byte> body) => !host && !candidate &&
                Send(DeliveryKind.Intent, new DeliveryMeta { Request = request, Msg = msg }, body);
            public bool CommitEvent(string request, uint msg, ReadOnlyMemory<byte> body, string stream = "", uint target = 0, string group = "", uint from = 0, string intentRef = "") =>
                host && (from == 0) == string.IsNullOrEmpty(intentRef) && Send(DeliveryKind.Event, new DeliveryMeta { Request = request, Msg = msg, Stream = stream, Target = target, Group = group, From = from, Ref = intentRef }, body);
            public bool PublishLatest(uint msg, string key, ulong version, ReadOnlyMemory<byte> body, uint target = 0, string group = "", string stream = "", ulong after = 0) =>
                !candidate && Send(DeliveryKind.Latest, new DeliveryMeta { Msg = msg, Key = key, Version = version, Target = target, Group = group, Stream = stream, After = after }, body);
            public bool PublishDelta(uint msg, string key, ulong version, ulong baseline, ReadOnlyMemory<byte> body, uint target = 0, string group = "", string stream = "", ulong after = 0) =>
                !candidate && Send(DeliveryKind.Delta, new DeliveryMeta { Msg = msg, Key = key, Version = version, Base = baseline, Target = target, Group = group, Stream = stream, After = after }, body);
            public bool EmitTransient(uint msg, uint ttl, ReadOnlyMemory<byte> body, uint target = 0, string group = "") =>
                !candidate && Send(DeliveryKind.Transient, new DeliveryMeta { Msg = msg, TTL = ttl, Target = target, Group = group }, body);
            public bool SetGroup(string group, uint[] slots) => host && Send(DeliveryKind.Group, new DeliveryMeta { Group = group, Slots = slots });
            public bool Checkpoint(ulong cursor, ReadOnlyMemory<byte> state) => host && Send(DeliveryKind.Checkpoint, new DeliveryMeta { Cursor = cursor }, state);
            public bool RejectIntent(uint from, string intentRef) => host && Send(DeliveryKind.RejectIntent, new DeliveryMeta { From = from, Ref = intentRef });
            public bool Query(string request) => Send(DeliveryKind.Query, new DeliveryMeta { Request = request });
            public bool NeedFull(uint msg, string key, string stream = "", ulong version = 0) =>
                Send(DeliveryKind.NeedFull, new DeliveryMeta { Msg = msg, Stream = stream, Key = key, Version = version });

            private bool SendCursor(DeliveryKind kind, string stream, ulong? gapFrom = null)
            {
                ulong cursor;
                lock (c.gate)
                {
                    if (!LiveLocked()) return false;
                    if (kind == DeliveryKind.Applied)
                    {
                        c.floors.TryGetValue(stream, out var floor);
                        if (stream.Length == 0 || !c.applied.TryGetValue(stream, out cursor) || cursor <= floor) return false;
                    }
                    else
                    {
                        cursor = stream.Length == 0 ? 0 : gapFrom ?? c.ResumeCursorLocked(stream);
                        if (gapFrom.HasValue && requests.TryGetValue(stream, out var prior) && prior.gap && prior.cursor == cursor) return true;
                        if (stream.Length != 0) requests[stream] = (cursor, gapFrom.HasValue);
                    }
                }
                return Send(kind, new DeliveryMeta { Stream = stream, Cursor = cursor });
            }
            public bool Resume(string stream) => SendCursor(DeliveryKind.Resume, stream);
            /// <summary>仅重发本地已确认前缀的 ACK；没有任意指定游标的入口。</summary>
            public bool Applied(string stream) => SendCursor(DeliveryKind.Applied, stream);

            // Per-connection, per-term. Requests are shared with public Resume and protected by gate.
            private readonly Dictionary<(string, string, string, uint, uint, uint), ulong> versions = new Dictionary<(string, string, string, uint, uint, uint), ulong>();
            private readonly Dictionary<string, (ulong cursor, bool gap)> requests = new Dictionary<string, (ulong, bool)>(StringComparer.Ordinal);
            private bool checkpoint, readySent;
            private string? recoveryStream;
            private ulong recoveryCursor;
            private ulong? boundary;
            public bool Ready(ulong cursor)
            {
                lock (c.gate)
                {
                    if (!LiveLocked() || !candidate || !checkpoint || boundary != cursor || recoveryCursor != cursor || readySent) return false;
                    readySent = true;
                }
                if (Send(DeliveryKind.Ready, new DeliveryMeta { Cursor = cursor })) return true;
                lock (c.gate) readySent = false;
                return false;
            }

            private void RequestGap(string stream, ulong cursor) => SendCursor(DeliveryKind.Resume, stream, cursor);

            internal void Receive(DeliveryMessage message, Func<DeliveryHandle, DeliveryMessage, bool>? handler)
            {
                var m = message.Meta;
                // Snapshot keys and cursor BEFORE invoking user code (DeliveryMeta is a public codec DTO).
                string stream = m.Stream; ulong cursor = m.Cursor, version = m.Version;
                var stateKey = (stream, m.Group, m.Key, m.From, m.Target, m.Msg);
                switch (message.Kind)
                {
                    case DeliveryKind.Event:
                        if (candidate && stream == recoveryStream)
                        {
                            if (!checkpoint || cursor <= recoveryCursor) return;
                            if (cursor - recoveryCursor != 1) { lock (c.gate) boundary = null; RequestGap(stream, recoveryCursor); return; }
                            if (handler?.Invoke(this, message) == true) { lock (c.gate) { recoveryCursor = cursor; boundary = null; requests.Remove(stream); } }
                            return; // authority restoration is never a seat ACK
                        }
                        Dictionary<string, ulong> progress; ulong previous;
                        lock (c.gate)
                        {
                            progress = c.applied;
                            if (c.floors.TryGetValue(stream, out var floor) && cursor <= floor) return;
                            previous = c.ResumeCursorLocked(stream);
                        }
                        if (cursor <= previous) { Applied(stream); return; }
                        if (cursor - previous != 1)
                        {
                            RequestGap(stream, previous);
                            return;
                        }
                        if (handler?.Invoke(this, message) == true)
                        {
                            // Even when the socket dies DURING Apply, this is the gameplay truth. Never transplant it into a new seat.
                            lock (c.gate) { progress[stream] = cursor; requests.Remove(stream); }
                            Applied(stream);
                        }
                        return;
                    case DeliveryKind.Latest:
                    case DeliveryKind.Delta:
                        bool known = versions.TryGetValue(stateKey, out var prior);
                        if (known && version <= prior) return;
                        ulong dependency, resume; lock (c.gate) { c.applied.TryGetValue(stream, out dependency); resume = c.ResumeCursorLocked(stream); }
                        if (m.After > dependency) { RequestGap(stream, resume); NeedFull(m.Msg, m.Key, stream, version); return; }
                        if (message.Kind == DeliveryKind.Delta && (!known || prior != m.Base))
                        { NeedFull(m.Msg, m.Key, stream, version); return; }
                        if (handler?.Invoke(this, message) == true) versions[stateKey] = version;
                        return;
                    case DeliveryKind.Checkpoint:
                        if (!candidate) return;
                        lock (c.gate) { checkpoint = false; boundary = null; readySent = false; recoveryStream = stream; }
                        versions.Clear();
                        if (handler?.Invoke(this, message) == true) { lock (c.gate) { checkpoint = true; recoveryCursor = cursor; } }
                        return;
                    case DeliveryKind.Receipt:
                        string code = m.Code;
                        if (code == "caught_up" && !(candidate && stream == recoveryStream))
                        {
                            ulong local; lock (c.gate) local = c.ResumeCursorLocked(stream);
                            if (cursor > local) { RequestGap(stream, local); return; }
                        }
                        if (code == "caught_up" || code == "gap") { lock (c.gate) requests.Remove(stream); }
                        if (code == "resume_required" && stream.Length != 0) Resume(stream); // 发现只从本地续，不采用提示水位
                        else if (code == "resume_page" && stream.Length != 0 && cursor > 0)
                        {
                            // 只有本地进度确实到达页末才能自动续下一页。
                            ulong local; lock (c.gate) local = c.ResumeCursorLocked(stream);
                            if (local >= cursor) Resume(stream);
                        }
                        if (code == "reset")
                        {
                            foreach (var k in versions.Keys.Where(k => (stream == "" || k.Item1 == stream) &&
                                (m.Group == "" || k.Item2 == m.Group) && (m.Key == "" || k.Item3 == m.Key)).ToArray()) versions.Remove(k);
                            bool retry = false;
                            lock (c.gate)
                            {
                                if (!LiveLocked()) return;
                                c.floors.TryGetValue(stream, out var oldFloor);
                                if (stream.Length != 0 && m.Key.Length == 0 && cursor > oldFloor)
                                {
                                    c.floors[stream] = cursor;
                                    retry = requests.TryGetValue(stream, out var sent) && sent.cursor < cursor;
                                }
                            }
                            if (retry) Resume(stream); // unsolicited revocation alone must not request private history
                        }
                        bool proven = candidate && checkpoint && stream == recoveryStream && code == "caught_up" && recoveryCursor == cursor;
                        if (candidate && stream == recoveryStream && (code == "caught_up" || code == "gap" || code == "reset"))
                        { lock (c.gate) boundary = proven ? cursor : (ulong?)null; }
                        handler?.Invoke(this, message);
                        if (proven && c.options.AutoHostReady) Ready(cursor); // never legacy HostReady
                        return;
                }
                handler?.Invoke(this, message);
            }
        }

        private RelayReason QueueDelivery(RelaySession session, RelayFrame frame)
        {
            if (session.Delivery == "" || frame.Slot != 0 || frame.Payload.Length > DeliveryFrameLimit) throw new InvalidDataException("Invalid DL1 down frame.");
            var payload = frame.Payload;
            if (frame.MessageId == RelayOps.DeliveryChunkDown)
            {
                var full = session.Baseline.Push(payload.Span, Clock.Elapsed.Ticks, DeliveryAssemblyLimit);
                if (full == null) return RelayReason.None;
                payload = full;
            }
            var message = DeliveryCodec.Decode(payload.Span);
            switch (message.Kind)
            {
                case DeliveryKind.Intent: case DeliveryKind.Event: case DeliveryKind.Latest: case DeliveryKind.Delta: case DeliveryKind.Transient:
                case DeliveryKind.Checkpoint: case DeliveryKind.Receipt: case DeliveryKind.NeedFull: break;
                default: throw new InvalidDataException("Unexpected DL1 down kind.");
            }
            DeliveryHandle h;
            lock (gate)
            {
                if (current != session || disposed) return RelayReason.None;
                h = GetDelivery();
                if (message.Meta.Generation != h.Generation || message.Meta.Epoch != h.Epoch) return RelayReason.None;
                if ((message.Kind == DeliveryKind.Event && message.Meta.Cursor == 0) ||
                    ((message.Kind == DeliveryKind.Latest || message.Kind == DeliveryKind.Delta) && (message.Meta.Version == 0 || message.Meta.Key.Length == 0)))
                    throw new InvalidDataException("DL1 event lacks a cursor or state lacks its key/version.");
            }
            Post(() =>
            {
                Func<DeliveryHandle, DeliveryMessage, bool>? handler;
                lock (gate) { if (!h.LiveLocked()) return; handler = onDelivery; }
                h.Receive(message, handler);
            });
            return RelayReason.None;
        }
    }
}
