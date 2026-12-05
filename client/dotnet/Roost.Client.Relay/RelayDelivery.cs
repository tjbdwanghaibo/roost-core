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
            s.Progress = applied; // 这条连接上收到的帧只记进这个席位的进度，见 DeliveryHandle.SeatLocked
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

        /// <summary>
        /// 连上（含重连）与确认进入新任期（HostChanged）之后都走这里：发一次发现，relay 逐条点名本席仍可读的流（resume_required），
        /// 句柄再从本地游标续读、并把这条流的确认补发一次（见 DeliveryHandle.Receive）。旧连接、旧任期里在途的请求与确认不作数。
        /// </summary>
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

        /// <summary>
        /// 确认某条流已应用到本地游标，经眼下的句柄发出。事件可能在旧句柄名下被应用（换任期或断线之后才 Pump 到），那个句柄
        /// 已经写不出去；此刻没有连接时不发，进度仍记着，下次连上后 relay 点名这条流时补发。
        /// </summary>
        private void Acknowledge(string stream)
        {
            DeliveryHandle h;
            lock (gate)
            {
                if (disposed || current == null || current.Delivery == "") return;
                h = GetDelivery();
            }
            h.Applied(stream);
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

            /// <summary>
            /// 这个句柄的连接所在的席位，仍是客户端眼下的席位进度（同一房间实例、同一席位；Dispose、换席位、恢复存档之后不是）。
            /// 收到的帧按它决定还交不交给玩法：句柄过期（换了任期或角色、连接结束）只是不能再写，已收到的帧照到达顺序交付。
            /// </summary>
            internal bool SeatLocked() => !c.disposed && ReferenceEquals(c.applied, session.Progress);
            internal bool ReadySentLocked => readySent;

            /// <summary>本地一定发不出去的正文大小：超过单帧，且不是可分片的 Latest / Checkpoint 或超过组装上限。</summary>
            private void CheckBody(DeliveryKind kind, int body)
            {
                int frameLimit = c.DeliveryFrameLimit;
                if (frameLimit <= 0 || body > Math.Max(frameLimit, DeliveryChunks.Allowed(kind) ? c.DeliveryAssemblyLimit : 0)) throw new InvalidDataException("DL1 payload exceeds the limit.");
            }

            /// <summary>编码后的整条消息（元数据 + 正文）超过单帧时，只有 Latest / Checkpoint 能在组装上限内分片。</summary>
            private void CheckEncoded(DeliveryKind kind, long encoded)
            {
                int frameLimit = c.DeliveryFrameLimit;
                if (encoded > frameLimit && (!DeliveryChunks.Allowed(kind) || encoded > c.DeliveryAssemblyLimit || frameLimit <= DeliveryChunks.Header))
                    throw new InvalidDataException("Only a bounded Latest or Checkpoint may exceed the DL1 frame limit.");
            }

            /// <summary>
            /// 与 Send 同一套大小规则，不写出：DeliveryOutbox 在接纳处调用，接纳了的项一定过得了发送时的本地检查。
            /// 超限抛 InvalidDataException。meta 的 Epoch / Generation 会被填成本句柄的值（它们计入编码长度）。
            /// </summary>
            internal void CheckSize(DeliveryKind kind, DeliveryMeta meta, int body)
            {
                CheckBody(kind, body);
                meta.Epoch = Epoch; meta.Generation = Generation;
                CheckEncoded(kind, (long)DeliveryCodec.Encode(new DeliveryMessage(kind, meta)).Length + body);
            }

            // All metadata used for an outbound command is created here; no public path accepts forged cursors/from or a raw Applied/Ready.
            private bool Send(DeliveryKind kind, DeliveryMeta meta, ReadOnlyMemory<byte> body = default)
            {
                lock (c.gate) if (!LiveLocked()) return false;
                CheckBody(kind, body.Length);
                int frameLimit = c.DeliveryFrameLimit;
                meta.Epoch = Epoch; meta.Generation = Generation;
                var payload = DeliveryCodec.Encode(new DeliveryMessage(kind, meta, body));
                CheckEncoded(kind, payload.Length);
                if (payload.Length > frameLimit)
                {
                    lock (c.gate) if (!LiveLocked()) return false;
                    return session.WriteFragments(payload, frameLimit, c.DeliveryAssemblyLimit);
                }
                var data = RelayCodec.Encode(new RelayFrame(RelayChannel.Control, 0, RelayOps.DeliveryUp, payload), frameLimit);
                // Pin the transport. A role switch after the check is fenced at Relay by the encoded epoch and generation.
                lock (c.gate) if (!LiveLocked()) return false;
                return session.Write(data);
            }

            /// <summary>
            /// 发送方自己负责的字段（与 Go SDK 的 validatePublication 相同）。填错是调用方的错误，抛 ArgumentException：
            /// 发出去只会换来一条对不上请求的 rejected 回执。角色、消息号是否登记仍由 relay 裁定。
            /// </summary>
            private static DeliveryMeta Valid(DeliveryKind kind, DeliveryMeta m)
            {
                bool ok;
                switch (kind)
                {
                    case DeliveryKind.Intent: case DeliveryKind.Query: ok = m.Request.Length != 0; break;
                    case DeliveryKind.Event: ok = m.Request.Length != 0 && (m.From == 0) == (m.Ref.Length == 0); break;
                    case DeliveryKind.Latest: ok = m.Key.Length != 0 && m.Version != 0 && AfterAllowed(m); break;
                    case DeliveryKind.Delta: ok = m.Key.Length != 0 && m.Version != 0 && m.Base < m.Version && AfterAllowed(m); break;
                    case DeliveryKind.Transient: ok = m.TTL != 0; break;
                    case DeliveryKind.Group: ok = m.Group.Length != 0; break;
                    case DeliveryKind.RejectIntent: ok = m.From != 0 && m.Ref.Length != 0; break;
                    default: ok = true; break;
                }
                if (!ok) throw new ArgumentException("Invalid DL1 " + kind + " fields.");
                return m;
            }
            /// <summary>
            /// 状态的 after 是“这个席位先在该流上应用到第几条”。各席的流序号从自己获得读权时起算、互不相同，所以它只能配
            /// 单席 target 和具名流；广播或组带 after 会让序号较小的席位永远等不到，relay 准入时拒绝，这里（和发件箱入队）先拒绝。
            /// </summary>
            internal static bool AfterAllowed(DeliveryMeta m) => m.After == 0 || (m.Stream.Length != 0 && m.Target != 0);
            private static string Text(string? value) => value ?? "";

            public bool SubmitIntent(string request, uint msg, ReadOnlyMemory<byte> body) => !host && !candidate &&
                Send(DeliveryKind.Intent, Valid(DeliveryKind.Intent, new DeliveryMeta { Request = Text(request), Msg = msg }), body);
            public bool CommitEvent(string request, uint msg, ReadOnlyMemory<byte> body, string stream = "", uint target = 0, string group = "", uint from = 0, string intentRef = "") =>
                host && Send(DeliveryKind.Event, Valid(DeliveryKind.Event, new DeliveryMeta { Request = Text(request), Msg = msg, Stream = Text(stream), Target = target, Group = Text(group), From = from, Ref = Text(intentRef) }), body);
            public bool PublishLatest(uint msg, string key, ulong version, ReadOnlyMemory<byte> body, uint target = 0, string group = "", string stream = "", ulong after = 0) =>
                !candidate && Send(DeliveryKind.Latest, Valid(DeliveryKind.Latest, new DeliveryMeta { Msg = msg, Key = Text(key), Version = version, Target = target, Group = Text(group), Stream = Text(stream), After = after }), body);
            public bool PublishDelta(uint msg, string key, ulong version, ulong baseline, ReadOnlyMemory<byte> body, uint target = 0, string group = "", string stream = "", ulong after = 0) =>
                !candidate && Send(DeliveryKind.Delta, Valid(DeliveryKind.Delta, new DeliveryMeta { Msg = msg, Key = Text(key), Version = version, Base = baseline, Target = target, Group = Text(group), Stream = Text(stream), After = after }), body);
            public bool EmitTransient(uint msg, uint ttl, ReadOnlyMemory<byte> body, uint target = 0, string group = "") =>
                !candidate && Send(DeliveryKind.Transient, Valid(DeliveryKind.Transient, new DeliveryMeta { Msg = msg, TTL = ttl, Target = target, Group = Text(group) }), body);
            public bool SetGroup(string group, uint[] slots) => host && Send(DeliveryKind.Group, Valid(DeliveryKind.Group, new DeliveryMeta { Group = Text(group), Slots = slots }));
            public bool Checkpoint(ulong cursor, ReadOnlyMemory<byte> state) => host && Send(DeliveryKind.Checkpoint, new DeliveryMeta { Cursor = cursor }, state);
            public bool RejectIntent(uint from, string intentRef) => host && Send(DeliveryKind.RejectIntent, Valid(DeliveryKind.RejectIntent, new DeliveryMeta { From = from, Ref = Text(intentRef) }));
            public bool Query(string request) => Send(DeliveryKind.Query, Valid(DeliveryKind.Query, new DeliveryMeta { Request = Text(request) }));
            /// <summary>
            /// 请求某个状态的完整值。target / group 填收到的那份状态的受众：同一个 msg、key 同时发给一个组和一个单席时，relay 靠它
            /// 分清要补哪一份（都不填时只在唯一匹配时受理）。
            /// </summary>
            public bool NeedFull(uint msg, string key, string stream = "", ulong version = 0, uint target = 0, string group = "") =>
                Send(DeliveryKind.NeedFull, new DeliveryMeta { Msg = msg, Stream = Text(stream), Key = Text(key), Version = version, Target = target, Group = Text(group) });

            /// <summary>
            /// 一条具名流上已发出、还没有结果的 Resume。Gap：缺口触发的请求，同一游标只发一次，玩法应用不了的那一段不会反复重放；
            /// Stalled：重放到了但玩法没应用（或页末、边界超前于本地游标），之后的提示可以在同一游标再要一次。
            /// </summary>
            private sealed class ResumeRequest { internal ulong Cursor; internal bool Gap, Stalled; }
            private enum ResumeMode { Explicit, Hint, Gap }

            // Per-connection, per-term. Requests and acks are shared with the public Resume/Applied and protected by gate.
            private readonly Dictionary<(string, string, string, uint, uint, uint), ulong> versions = new Dictionary<(string, string, string, uint, uint, uint), ulong>();
            private readonly Dictionary<string, ResumeRequest> requests = new Dictionary<string, ResumeRequest>(StringComparer.Ordinal);
            /// <summary>本句柄（这条连接、这个任期）已写出的 Applied 游标：补发确认时每条流每个游标只补一次。</summary>
            private readonly Dictionary<string, ulong> acks = new Dictionary<string, ulong>(StringComparer.Ordinal);
            private bool checkpoint, readySent;
            private string? recoveryStream;
            private ulong recoveryCursor;
            private ulong? boundary;

            /// <summary>
            /// 续读某条流时的本地可信游标。席位流：玩法已应用的游标与订阅下限的较大者。候选的恢复流：检查点加上已应用的权威尾段
            /// （恢复从不记成席位进度，所以不能拿席位游标去续）。
            /// </summary>
            private ulong LocalCursorLocked(string stream) => candidate && stream == recoveryStream ? recoveryCursor : c.ResumeCursorLocked(stream);

            /// <summary>
            /// 发一条 Resume。空流名是发现，不合并。具名流：显式请求（玩法调用、订阅下限变了之后的重试）总是发出；提示（发现点名、
            /// 页末已应用）在同一游标已有未停滞的请求时不再发；缺口请求只和同一游标的上一条缺口请求合并。
            /// </summary>
            private bool SendResume(string stream, ResumeMode mode, ulong gapFrom = 0)
            {
                ulong cursor = 0; ResumeRequest? prior = null, mine = null;
                lock (c.gate)
                {
                    if (!LiveLocked()) return false;
                    if (stream.Length != 0)
                    {
                        cursor = mode == ResumeMode.Gap ? gapFrom : LocalCursorLocked(stream);
                        if (requests.TryGetValue(stream, out prior) && prior.Cursor == cursor &&
                            ((mode == ResumeMode.Hint && !prior.Stalled) || (mode == ResumeMode.Gap && prior.Gap))) return true;
                        // 候选对恢复流的 Resume（游标在检查点与尾部之间）：relay 收到就作废此前给出的追平边界，重放完再给。
                        // 本地同步作废，免得凭旧边界发一条必被 not_ready 拒绝的 Ready。
                        if (candidate && checkpoint && stream == recoveryStream) boundary = null;
                        mine = new ResumeRequest { Cursor = cursor, Gap = mode == ResumeMode.Gap };
                        requests[stream] = mine; // 先登记再写：对端的答复可能在写调用返回之前就到
                    }
                }
                bool sent = false;
                try { return sent = Send(DeliveryKind.Resume, new DeliveryMeta { Stream = stream, Cursor = cursor }); }
                finally
                {
                    // 没写出去的登记不能挡住之后的提示。
                    if (!sent && mine != null)
                        lock (c.gate)
                        {
                            if (requests.TryGetValue(stream, out var now) && now == mine)
                            {
                                if (prior != null) requests[stream] = prior; else requests.Remove(stream);
                            }
                        }
                }
            }

            public bool Resume(string stream) => SendResume(Text(stream), ResumeMode.Explicit);

            /// <summary>仅重发本地已确认前缀的 ACK；没有任意指定游标的入口。</summary>
            public bool Applied(string stream)
            {
                stream = Text(stream);
                ulong cursor;
                lock (c.gate)
                {
                    if (!LiveLocked()) return false;
                    c.floors.TryGetValue(stream, out var floor);
                    if (stream.Length == 0 || !c.applied.TryGetValue(stream, out cursor) || cursor <= floor) return false;
                }
                if (!Send(DeliveryKind.Applied, new DeliveryMeta { Stream = stream, Cursor = cursor })) return false;
                lock (c.gate) { if (!acks.TryGetValue(stream, out var sent) || sent < cursor) acks[stream] = cursor; }
                return true;
            }

            /// <summary>
            /// relay 点名一条流（resume_required）时，把本地游标的确认在本句柄上补一次。上一条连接或上一个任期里发出的 Applied
            /// 可能没被收下（写出后断线，或任期已换、被答 stale 而回执带着新任期被旧句柄丢弃）；relay 不会从 Resume 的游标推断确认，
            /// 不补的话这条流不再有新事件时，本席的欠账一直挂着。本句柄已经写出过这个游标就不再发。
            /// </summary>
            private void RepeatApplied(string stream)
            {
                lock (c.gate)
                {
                    if (!LiveLocked()) return;
                    c.applied.TryGetValue(stream, out var cursor);
                    if (acks.TryGetValue(stream, out var sent) && sent >= cursor) return;
                }
                Applied(stream);
            }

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

            /// <summary>
            /// 在 Pump 线程上处理一条已收到的下行。句柄可能已经过期（帧到达之后换了任期、角色，或连接结束）：这时写不出去，
            /// 但帧照样按到达顺序交给玩法，事件进度照记；只有权威恢复材料例外，它只对发出它的那一轮候选有用。
            /// </summary>
            internal void Receive(DeliveryMessage message, Func<DeliveryHandle, DeliveryMessage, bool>? handler)
            {
                var m = message.Meta;
                // Snapshot keys and cursor BEFORE invoking user code (DeliveryMeta is a public codec DTO).
                string stream = m.Stream, code = m.Code; ulong cursor = m.Cursor, version = m.Version;
                var stateKey = (stream, m.Group, m.Key, m.From, m.Target, m.Msg);
                var repair = new DeliveryMeta { Msg = m.Msg, Stream = stream, Key = m.Key, Group = m.Group, Target = m.Target, Version = version };
                bool recovery;
                switch (message.Kind)
                {
                    case DeliveryKind.Event:
                    {
                        ulong previous; ResumeRequest? asked;
                        lock (c.gate)
                        {
                            if (!SeatLocked()) return;
                            recovery = candidate && stream == recoveryStream;
                            // 检查点没应用成的尾段不能当普通席位事件绕过去；过期候选的尾段不再交给玩法。
                            if (recovery && (!checkpoint || !LiveLocked())) return;
                            c.floors.TryGetValue(stream, out var floor);
                            if (!recovery && cursor <= floor) return;
                            previous = recovery ? recoveryCursor : c.ResumeCursorLocked(stream);
                            requests.TryGetValue(stream, out asked);
                        }
                        if (cursor <= previous) { if (!recovery) c.Acknowledge(stream); return; } // 重复投递只补确认，不再交给玩法
                        if (cursor - previous != 1)
                        {
                            if (recovery) lock (c.gate) boundary = null;
                            SendResume(stream, ResumeMode.Gap, previous);
                            return;
                        }
                        if (handler?.Invoke(this, message) != true)
                        {
                            // 玩法没应用不是进度。标成停滞后提示可以在同一游标再要一次；缺口请求仍只发一次。
                            lock (c.gate) { if (asked != null && requests.TryGetValue(stream, out var same) && same == asked) asked.Stalled = true; }
                            return;
                        }
                        lock (c.gate)
                        {
                            if (requests.TryGetValue(stream, out var pending) && pending.Cursor < cursor) requests.Remove(stream); // 更新的请求留着
                            if (recovery) { recoveryCursor = cursor; boundary = null; }
                            // Even when the socket dies or the term changes DURING Apply, this is the gameplay truth. Never transplant it into a new seat.
                            else session.Progress[stream] = cursor;
                        }
                        if (!recovery) c.Acknowledge(stream); // authority restoration is never a seat ACK
                        return;
                    }
                    case DeliveryKind.Latest:
                    case DeliveryKind.Delta:
                    {
                        bool known = versions.TryGetValue(stateKey, out var prior);
                        if (known && version <= prior) return;
                        ulong dependency, resume;
                        lock (c.gate)
                        {
                            if (!SeatLocked()) return;
                            c.applied.TryGetValue(stream, out dependency); resume = c.ResumeCursorLocked(stream);
                        }
                        if (m.After > dependency) { SendResume(stream, ResumeMode.Gap, resume); Send(DeliveryKind.NeedFull, repair); return; }
                        if (message.Kind == DeliveryKind.Delta && (!known || prior != m.Base)) { Send(DeliveryKind.NeedFull, repair); return; }
                        if (handler?.Invoke(this, message) == true) versions[stateKey] = version;
                        return;
                    }
                    case DeliveryKind.Checkpoint:
                        lock (c.gate)
                        {
                            if (!candidate || !LiveLocked()) return; // 过期候选拿它已经换不来 Ready
                            checkpoint = false; boundary = null; readySent = false; recoveryStream = stream;
                        }
                        versions.Clear();
                        if (handler?.Invoke(this, message) == true) { lock (c.gate) { checkpoint = true; recoveryCursor = cursor; } }
                        return;
                    case DeliveryKind.Receipt:
                    {
                        bool proven = false, retry = false, page = false, restorable; ulong local;
                        lock (c.gate)
                        {
                            if (!SeatLocked()) return;
                            recovery = candidate && stream == recoveryStream;
                            if (recovery && !LiveLocked()) return;
                            restorable = !recovery || checkpoint;
                            local = LocalCursorLocked(stream);
                            requests.TryGetValue(stream, out var asked);
                            switch (code)
                            {
                                case "reset":
                                    // 订阅下限是席位上的事实，句柄过期也要记；它不是玩法进度，不进 Applied。
                                    c.floors.TryGetValue(stream, out var floor);
                                    if (stream.Length != 0 && m.Key.Length == 0 && cursor > floor)
                                    {
                                        c.floors[stream] = cursor;
                                        retry = asked != null && asked.Cursor < cursor; // unsolicited revocation alone must not request private history
                                    }
                                    break;
                                case "gap":
                                    // 恢复流上的 gap 是 relay 对游标越界的 Resume 的回答：它没有重放，此前给出的追平边界照旧有效，
                                    // 也不会再发 caught_up，所以这里不动 boundary（清掉的话候选只能等超时）。
                                    requests.Remove(stream);
                                    break;
                                case "caught_up":
                                    proven = recovery && checkpoint && recoveryCursor == cursor;
                                    if (recovery) boundary = proven ? cursor : (ulong?)null;
                                    // relay 只认最近一次边界上的 Ready：边界重新给出（恢复流的 Resume 让它重放过）时，此前发的 Ready
                                    // 可能已被 not_ready 拒绝，在这个边界上要能再发一次。
                                    if (proven) readySent = false;
                                    if (asked != null)
                                    {
                                        // 本地到了这个边界：它答复的请求结束了，但比它更新的请求（更大的游标）留着。没到：停滞。
                                        if (recovery ? proven : local >= cursor) { if (asked.Cursor <= cursor) requests.Remove(stream); }
                                        else if (local < cursor) asked.Stalled = true;
                                    }
                                    break;
                                case "resume_page":
                                    // 只有本地进度确实到达页末才能自动续下一页；没到就停在这里，等玩法显式 Resume 或新的提示。
                                    page = restorable && stream.Length != 0 && cursor > 0 && local >= cursor;
                                    if (asked != null && local < cursor) asked.Stalled = true;
                                    break;
                            }
                        }
                        if (code == "reset")
                        {
                            foreach (var k in versions.Keys.Where(k => (stream == "" || k.Item1 == stream) &&
                                (m.Group == "" || k.Item2 == m.Group) && (m.Key == "" || k.Item3 == m.Key)).ToArray()) versions.Remove(k);
                        }
                        if (code == "caught_up" && (recovery ? !proven : local < cursor))
                        {
                            // 对端给了边界，玩法还没应用到：不当成追平交给玩法。从本地游标再要一次（同一游标的缺口请求只发一次）。
                            if (restorable && local < cursor) SendResume(stream, ResumeMode.Gap, local);
                            return;
                        }
                        handler?.Invoke(this, message); // 回执是通知，返回值不看
                        if (retry) SendResume(stream, ResumeMode.Explicit); // 具名请求按新的订阅下限重试一次
                        else if (page) SendResume(stream, ResumeMode.Hint);
                        else if (code == "resume_required" && restorable)
                        {
                            SendResume(stream, ResumeMode.Hint); // 发现只从本地续，不采用提示里的水位
                            if (!recovery) RepeatApplied(stream);
                        }
                        if (proven && c.options.AutoHostReady) Ready(cursor); // never legacy HostReady
                        return;
                    }
                }
                lock (c.gate) if (!SeatLocked()) return;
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
                // 发现的答复逐条点名流；没有流名的 resume_required 无从续读，是协议错误（与 Go SDK 相同）。
                if (message.Kind == DeliveryKind.Receipt && message.Meta.Code == "resume_required" && message.Meta.Stream.Length == 0)
                    throw new InvalidDataException("DL1 discovery receipt lacks a stream.");
            }
            // 帧绑定到达时的句柄：之后换了任期或角色、连接结束，都只是让它写不出去，已收到的帧仍按到达顺序交给玩法
            // （回执不会因为紧跟着一条换主帧就丢掉）。只有 Dispose、换了席位或恢复了存档之后才丢弃，见 DeliveryHandle.SeatLocked。
            Post(() =>
            {
                Func<DeliveryHandle, DeliveryMessage, bool>? handler;
                lock (gate) { if (!h.SeatLocked()) return; handler = onDelivery; }
                h.Receive(message, handler);
            });
            return RelayReason.None;
        }
    }
}
