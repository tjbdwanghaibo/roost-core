using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using Roost.Client.Relay;

internal static partial class Program
{
    private static void DeliveryGolden(string path)
    {
        var names = new[] { "intent", "event", "latest", "delta", "transient", "applied", "resume", "group", "checkpoint", "ready", "query", "receipt", "reject_intent", "need_full" };
        using var document = JsonDocument.Parse(File.ReadAllText(path));
        var cases = document.RootElement.EnumerateArray().ToDictionary(f => f.GetProperty("name").GetString()!, f => Convert.FromHexString(f.GetProperty("hex").GetString()!));
        for (int i = 0; i < names.Length; i++)
        {
            byte[] bytes = cases[names[i]];
            var msg = DeliveryCodec.Decode(bytes);
            Check(msg.Kind == (DeliveryKind)(i + 1) && DeliveryCodec.Encode(msg).SequenceEqual(bytes), "DL1 body golden: " + names[i]);
        }
        var latest = DeliveryCodec.Decode(cases["latest"]);
        Check(latest.Meta.Version == ulong.MaxValue && latest.Meta.After == 9007199254740995 && latest.Meta.Msg == uint.MaxValue &&
            latest.Meta.Key == "球7:1/位置" && latest.Body.Span.SequenceEqual(new byte[] { 1, 82, 83 }), "DL1 exact 32/64-bit, UTF-8 and binary body");
        byte[] Env(string json)
        {
            byte[] meta = Encoding.UTF8.GetBytes(json), data = new byte[4 + meta.Length];
            data[0] = data[1] = 1; BinaryPrimitives.WriteUInt16BigEndian(data.AsSpan(2), (ushort)meta.Length); meta.CopyTo(data, 4); return data;
        }
        string[] bad = { "{\"msg\":\"1\"}", "{\"msg\":1e0}", "{\"msg\":0.0}", "{\"msg\":-0}", "{\"msg\":4294967296}", "{\"slots\":[1.0]}",
            "{\"slots\":[\"1\"]}", "{\"slots\":[1e0]}", "{\"slots\":[null]}", "{\"epoch\":1}", "{\"cursor\":\"01\"}", "{\"base\":\"-0\"}", "{\"generation\":\"18446744073709551616\"}",
            "{\"cursor\":null}", "{\"msg\":1,\"m\\u0073g\":2}", "{\"Key\":\"x\"}", "{\"key\":\"\\ud800\"}", "{\"group\":\"g\",\"target\":1}", "{} []", "null", "[]" };
        foreach (var s in bad) Refuses(() => DeliveryCodec.Decode(Env(s)), "DL1 " + s);
        byte[] invalid = Env("{\"key\":\"x\"}"); invalid[invalid.Length - 3] = 0xff;
        Refuses(() => DeliveryCodec.Decode(invalid), "DL1 invalid UTF8");
        Refuses(() => DeliveryCodec.Decode(Env(new string(' ', 4095) + "{}")), "DL1 metadata too long");
        Check(DeliveryCodec.Decode(Env("{\"slots\":[4294967295],\"epoch\":\"\\u0030\"}")).Meta.Slots[0] == uint.MaxValue, "valid alternate JSON spelling");
    }

    private sealed class TicketHttp : ILobbyHttp
    {
        public string Generation = "18446744073709551614", Incarnation = "room-instance", Delivery = "recoverable";
        public string? LastBody, LastUrl; public int Calls;
        public Task<LobbyHttpResponse> SendAsync(string method, string url, string bearer, string? jsonBody, CancellationToken cancellation)
        {
            LastBody = jsonBody; LastUrl = url; Calls++;
            return Task.FromResult(new LobbyHttpResponse(200, "{\"room\":{\"id\":\"r\",\"delivery\":\"" + Delivery + "\"},\"relay_addr\":\"ws://fake\",\"token\":\"rt2.fake\",\"delivery\":\"" + Delivery + "\",\"incarnation\":\"" + Incarnation + "\",\"generation\":\"" + Generation + "\"}"));
        }
    }

    private static async Task DeliveryTimeline()
    {
        const ulong first = ulong.MaxValue - 1, second = ulong.MaxValue;
        RelayFrame Control(uint op, uint slot, byte[] body) => new RelayFrame(RelayChannel.Control, slot, op, body);
        FakeMessageTransport Socket(uint slot, ulong epoch) => new FakeMessageTransport(RelayCodec.Encode(Control(RelayOps.Welcome, slot,
            RelayCodec.EncodeWelcome(new RelayWelcome(slot, false, 1, epoch)))));
        List<DeliveryMessage> Writes(FakeMessageTransport s) => s.Sent.Select(bytes => RelayCodec.Decode(bytes)).Where(f => f.Channel == RelayChannel.Control && f.MessageId == 86 && f.Slot == 0).Select(f => DeliveryCodec.Decode(f.Payload.Span)).ToList();
        var one = Socket(2, 5); var two = Socket(2, 6); var three = Socket(9, 8);
        var transports = new Queue<FakeMessageTransport>(new[] {one, two, three});
        var http = new TicketHttp(); var lobby = new LobbyClient("http://fake", "gt", http);
        var create = new CreateRoomRequest { Game = Game, Mode = "play", Delivery = DeliveryPolicy.Recoverable };
        var ticket = await lobby.CreateRoomAsync(create);
        Check(ticket.Generation == first && ticket.Incarnation == "room-instance" && JsonDocument.Parse(http.LastBody!).RootElement.GetProperty("delivery").GetString() == "recoverable", "DL1 Create negotiates delivery; exact ticket generation");
        var join = new JoinRoomRequest { Game = Game, Delivery = DeliveryPolicy.Recoverable };
        await lobby.JoinRoomAsync("r", join);
        Check(http.LastUrl!.EndsWith("/rooms/r/join", StringComparison.Ordinal) && JsonDocument.Parse(http.LastBody!).RootElement.GetProperty("delivery").GetString() == "recoverable", "DL1 Join negotiates delivery");
        await Throws<InvalidDataException>(() => lobby.JoinRoomAsync("r", new JoinRoomRequest { Game = Game }));
        http.Generation = "01"; await Throws<InvalidDataException>(() => lobby.JoinRoomAsync("r", join)); http.Generation = first.ToString();
        using var c = new RelayClient(lobby, new RelayClientOptions { Game = Game, AutoHostReady = true, Transport = RelayTransport.Ws, TransportFactory = () => transports.Dequeue() });
        await Throws<ArgumentException>(() => c.ConnectAsync(new RoomTicket(ticket.Room, "fake", "rt1.fake", 0, "recoverable", first, "room-instance")));
        c.RestoreDeliveryProgress(new DeliveryProgress("r", "room-instance", 2, new Dictionary<string,ulong> { ["old"] = 9007199254740993 }));
        await c.ConnectAsync(ticket);
        var h = c.GetDelivery();
        Check(Encoding.ASCII.GetString(RelayCodec.Decode(one.Sent[0]).Payload.Span) == "DL1\nrt2.fake" && Writes(one).Single().Kind == DeliveryKind.Resume && Writes(one)[0].Meta.Stream == "" && Writes(one)[0].Meta.Cursor == 0, "DL1 handshake and stream discovery");
        Check(!c.SendGame(0, 2, new byte[0]) && !c.HostReady(5) && !c.SendControl(86, 0, Array.Empty<byte>()) && !h.CommitEvent("e", 1, default, "play") && h.SubmitIntent("i", 101, new byte[] {0xff}) && h.Query("i"), "real send API separates roles and legacy paths");
        var received = new List<(DeliveryKind kind, ulong n)>(); int marker = 0, pumpTid = 0; bool accept = false, rightThread = true;
        c.OnDelivery((handle, m) =>
        {
            rightThread &= Environment.CurrentManagedThreadId == pumpTid;
            if (m.Kind == DeliveryKind.Receipt && m.Meta.Code == "marker") { marker++; return false; }
            received.Add((m.Kind, m.Kind == DeliveryKind.Latest || m.Kind == DeliveryKind.Delta ? m.Meta.Version : m.Meta.Cursor));
            return accept;
        });
        FakeMessageTransport live = one; ulong epoch = 5, generation = first;
        void Feed(DeliveryKind kind, DeliveryMeta m, params byte[] body)
        {
            m.Epoch = epoch; m.Generation = generation;
            live.Feed(RelayCodec.Encode(Control(71, 0, DeliveryCodec.Encode(new DeliveryMessage(kind, m, body)))));
        }
        void Drain()
        {
            int target = marker + 1; Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "marker" });
            var until = DateTime.UtcNow.AddSeconds(4);
            do { pumpTid = Environment.CurrentManagedThreadId; c.Pump(); if (marker >= target) return; Thread.Sleep(1); } while (DateTime.UtcNow < until);
            throw new Exception("DL1 timed out waiting for Pump (connected=" + c.IsConnected + ")");
        }
        void Event(ulong n, string stream = "play") => Feed(DeliveryKind.Event, new DeliveryMeta { Stream = stream, Request = "e" + n, Cursor = n, Msg = 202 }, 0, 254);
        void State(DeliveryKind kind, ulong n, ulong b = 0, ulong after = 0) => Feed(kind, new DeliveryMeta { Msg = 203, Stream = "play", Key = "x:1/p", From = 1, Version = n, Base = b, After = after });
        Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "resume_required", Stream = "old", Cursor = ulong.MaxValue });
        Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "resume_required", Stream = "offline-only", Cursor = 99 });
        Event(1); Drain();
        Check(Writes(one).Any(x => x.Kind == DeliveryKind.Resume && x.Meta.Stream == "old" && x.Meta.Cursor == 9007199254740993) &&
            Writes(one).Any(x => x.Kind == DeliveryKind.Resume && x.Meta.Stream == "offline-only" && x.Meta.Cursor == 0) &&
            !c.CaptureDeliveryProgress().Applied.ContainsKey("offline-only"), "discovery does not trust a receipt cursor or mark it applied");
        // The restored cursor of "old" is acknowledged again once the relay names that stream; "play" was never applied.
        Check(!Writes(one).Any(m => m.Kind == DeliveryKind.Applied && m.Meta.Stream == "play") && !h.Applied("play"), "false application callback does not ACK even after Pump");
        received.Clear(); accept = true; Event(3); Event(1); Event(1); Event(2); Drain();
        Check(received.Where(x => x.kind == DeliveryKind.Event).Select(x => x.n).SequenceEqual(new ulong[]{1,2}) && Writes(one).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == "play" && m.Meta.Cursor == 0) && Writes(one).Last(m => m.Kind == DeliveryKind.Applied).Meta.Cursor == 2, "gap resume, replay, duplicate suppression and cumulative app ACK");
        State(DeliveryKind.Delta, 2, 1); State(DeliveryKind.Latest, 2); State(DeliveryKind.Delta, 3, 2); State(DeliveryKind.Latest, 1); State(DeliveryKind.Latest, 4, after:5); Drain();
        Check(received.Where(x => x.kind == DeliveryKind.Latest || x.kind == DeliveryKind.Delta).Select(x => x.n).SequenceEqual(new ulong[]{2,3}) && Writes(one).Count(m => m.Kind == DeliveryKind.NeedFull) == 2, "delta needs applied baseline; stale and causally premature full values suppressed");
        // The connection ends here. What a frame read just before the end does is pinned by ReceivedFramesReachGameplayInArrivalOrder.
        one.Dispose(); await c.Completion.WaitAsync(TimeSpan.FromSeconds(3));
        http.Generation = second.ToString(); await c.RejoinAsync(); live = two; epoch = 6; generation = second;
        Check(!h.Query("i") && !c.GetDelivery().Ready(0) && Writes(two).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == ""), "new term discovers streams; stale handle cannot write");
        Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "resume_required", Stream = "play" });
        State(DeliveryKind.Delta, 4, 3); Event(2); Event(3); Drain();
        Check(Writes(two).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == "play" && m.Meta.Cursor == 2) && Writes(two).Any(m => m.Kind == DeliveryKind.NeedFull) && c.CaptureDeliveryProgress().Applied["play"] == 3, "same seat takeover retains applied cursor, not an unapplied frame or a baseline");
        var prev = c.GetDelivery(); epoch = 7;
        live.Feed(RelayCodec.Encode(Control(RelayOps.YouAreHost, 2, RelayCodec.EncodeYouAreHost(new RelayYouAreHost(epoch, RelayStateSource.None, 0, TimeSpan.Zero, Array.Empty<RelaySeat>(), null)))));
        Drain(); var cand = c.GetDelivery();
        Check(!prev.Query("i") && !cand.Ready(8) && !cand.CommitEvent("too-soon", 202, default, "play") && !two.Sent.Any(b => RelayCodec.Decode(b).MessageId == RelayOps.HostReady), "candidate and AutoHostReady cannot bypass recovery");
        accept = false; Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 8 }, 1); Event(9, "authority"); Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "caught_up", Stream = "authority", Cursor = 9 }); Drain();
        Check(!Writes(two).Any(m => m.Kind == DeliveryKind.Ready || (m.Kind == DeliveryKind.Applied && m.Meta.Stream == "authority")), "unapplied checkpoint cannot enable authority or seat ACK");
        accept = true; Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 8 }, 1); Event(9, "authority");
        Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "caught_up", Stream = "authority", Cursor = 10 }); Drain();
        Check(!cand.Ready(10) && !Writes(two).Any(m => m.Kind == DeliveryKind.Ready), "ahead-of-application recovery boundary denied");
        Event(10, "authority"); Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "caught_up", Stream = "authority", Cursor = 10 }); Drain();
        Check(Writes(two).Count(m => m.Kind == DeliveryKind.Ready && m.Meta.Cursor == 10 && m.Meta.Epoch == 7 && m.Meta.Generation == second) == 1 && !c.IsHost, "only proven DL1 Ready, no authority until HostChanged");
        two.Feed(RelayCodec.Encode(Control(RelayOps.HostChanged, 2, RelayCodec.EncodeHostChanged(epoch, "candidate")))); Drain();
        var host = c.GetDelivery();
        Check(host.CommitEvent("e", 202, new byte[]{1}, "play", group:"g", from:3, intentRef:"i") && host.EmitTransient(204, 5, default) &&
            host.PublishLatest(203, "x", 3, default) && host.PublishDelta(203, "x", 4, 3, default) && host.RejectIntent(3, "j") && host.SetGroup("g", new uint[]{2,3}) && host.Checkpoint(12, new byte[]{1}), "authenticated host message family");
        two.Dispose(); await c.Completion.WaitAsync(TimeSpan.FromSeconds(3)); http.Incarnation = "different";
        await Throws<InvalidDataException>(() => c.RejoinAsync()); http.Incarnation = "room-instance";
        await c.RejoinAsync(); live = three; epoch = 8;
        Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "resume_required", Stream = "play" }); Drain();
        Check(!c.CaptureDeliveryProgress().Applied.ContainsKey("play") && Writes(three).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == "play" && m.Meta.Cursor == 0) && rightThread, "different seat starts clean; delivery callbacks only via Pump");
    }

    /// <summary>
    /// 离线 DL1 时间线的脚手架：假 lobby、假消息连接。Settle 不调 Pump，只等网络线程把喂进去的帧都分发完，
    /// 用来摆出“帧已收到、还没 Pump”的时刻；Pump 先 Settle 再派发，所以喂进去的帧这一轮一定都交付了。
    /// </summary>
    private sealed class DeliveryRig : IDisposable
    {
        public readonly TicketHttp Http = new TicketHttp();
        public readonly RelayClient Client;
        /// <summary>OnDelivery 收到的消息，按交付顺序。</summary>
        public readonly List<DeliveryMessage> Seen = new List<DeliveryMessage>();
        /// <summary>回调的先后：DL1 消息、换主、断线与重连。</summary>
        public readonly List<string> Order = new List<string>();
        public Func<DeliveryMessage, bool> Accept = _ => true;
        public FakeMessageTransport Live = null!;
        public ulong Epoch;
        private readonly LobbyClient lobby;
        private readonly Queue<FakeMessageTransport> sockets = new Queue<FakeMessageTransport>();

        public DeliveryRig(Action<RelayClientOptions>? configure = null)
        {
            lobby = new LobbyClient("http://fake", "gt", Http);
            var options = new RelayClientOptions { Game = Game, Transport = RelayTransport.Ws, TransportFactory = () => { lock (sockets) return sockets.Dequeue(); } };
            configure?.Invoke(options);
            Client = new RelayClient(lobby, options);
            Client.OnDelivery((_, m) =>
            {
                Seen.Add(m);
                Order.Add(m.Kind == DeliveryKind.Receipt ? "receipt:" + m.Meta.Code : m.Kind.ToString().ToLowerInvariant() + ":" + m.Meta.Cursor);
                return Accept(m);
            });
            Client.OnHostChanged(e => Order.Add("host_changed:" + e.Epoch));
            Client.OnYouAreMember(e => Order.Add("you_are_member:" + e));
            Client.Disconnected += d => Order.Add("disconnected:" + d.Reason + (d.Reconnecting ? "+" : ""));
            Client.Reconnected += w => Order.Add("reconnected:" + w.Slot);
        }

        public ulong Generation => ulong.Parse(Http.Generation);
        public string Log => string.Join(",", Order);
        public static byte[] Frame(uint op, uint slot, byte[] payload) => RelayCodec.Encode(new RelayFrame(RelayChannel.Control, slot, op, payload));
        public static byte[] Offer(ulong epoch) => RelayCodec.EncodeYouAreHost(new RelayYouAreHost(epoch, RelayStateSource.None, 0, TimeSpan.Zero, Array.Empty<RelaySeat>(), null));

        /// <summary>排一条连接：对端收到令牌后先回这条 Welcome。</summary>
        public FakeMessageTransport Socket(uint slot, bool host, uint hostSlot, ulong epoch)
        {
            var socket = new FakeMessageTransport(Frame(RelayOps.Welcome, slot, RelayCodec.EncodeWelcome(new RelayWelcome(slot, host, hostSlot, epoch))));
            lock (sockets) sockets.Enqueue(socket);
            return socket;
        }

        public Task<RoomTicket> Ticket() => lobby.JoinRoomAsync("r", new JoinRoomRequest { Game = Game, Delivery = Http.Delivery });

        public async Task Connect(uint slot, bool host, uint hostSlot, ulong epoch)
        {
            Live = Socket(slot, host, hostSlot, epoch); Epoch = epoch;
            await Client.ConnectAsync(await Ticket());
        }

        public void Control(uint op, uint slot, byte[] payload) => Live.Feed(Frame(op, slot, payload));
        public void Feed(DeliveryKind kind, DeliveryMeta meta, params byte[] body)
        {
            meta.Epoch = Epoch; meta.Generation = Generation;
            Control(RelayOps.DeliveryDown, 0, DeliveryCodec.Encode(new DeliveryMessage(kind, meta, body)));
        }
        public void Event(ulong cursor, string stream = "play") =>
            Feed(DeliveryKind.Event, new DeliveryMeta { Stream = stream, Request = stream + "-" + cursor, Cursor = cursor, Msg = 202 }, 7);
        public void Receipt(string code, string stream = "", ulong cursor = 0, string request = "") =>
            Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = code, Stream = stream, Cursor = cursor, Request = request });

        /// <summary>某条连接上写出的 DL1 上行，按写出顺序。</summary>
        public List<DeliveryMessage> Up(FakeMessageTransport? socket = null) => (socket ?? Live).Sent.Select(bytes => RelayCodec.Decode(bytes))
            .Where(f => f.Channel == RelayChannel.Control && f.MessageId == RelayOps.DeliveryUp).Select(f => DeliveryCodec.Decode(f.Payload.Span)).ToList();
        public ulong[] Cursors(DeliveryKind kind, string stream) => Up().Where(m => m.Kind == kind && m.Meta.Stream == stream).Select(m => m.Meta.Cursor).ToArray();

        public void Settle()
        {
            var until = DateTime.UtcNow.AddSeconds(4);
            while (!Live.Idle)
            {
                if (DateTime.UtcNow > until) throw new Exception("DL1 rig: the network side did not drain");
                Thread.Sleep(1);
            }
        }
        public void Pump() { Settle(); Client.Pump(); }
        public void PumpUntil(Func<bool> done, string what)
        {
            var until = DateTime.UtcNow.AddSeconds(4);
            while (true)
            {
                Client.Pump();
                if (done()) return;
                if (DateTime.UtcNow > until) throw new Exception("DL1 rig: timed out waiting for " + what + ": " + Log);
                Thread.Sleep(1);
            }
        }
        public void Dispose() => Client.Dispose();
    }

    // 网络线程收到的帧要等 Pump 才交给玩法；其间换了角色、连接结束了，都不能把已收到的帧丢掉。
    private static async Task ReceivedFramesReachGameplayInArrivalOrder()
    {
        using (var rig = new DeliveryRig())
        {
            // 房主提交后收到 committed，紧跟着转交生效（任期 5，自己降为成员），两帧都在 Pump 之前到。
            await rig.Connect(1, true, 1, 4);
            Check(rig.Client.GetDelivery().CommitEvent("e1", 202, new byte[] { 1 }, "play"), "host commits an event");
            rig.Receipt("committed", cursor: 1, request: "e1");
            rig.Control(RelayOps.YouAreMember, 1, RelayCodec.EncodeEpoch(5));
            rig.Settle();
            Check(rig.Client.Role.Epoch == 5 && !rig.Client.IsHost && rig.Order.Count == 0, "the role switched on the network side before any Pump");
            rig.Client.Pump();
            Check(rig.Order.SequenceEqual(new[] { "receipt:committed", "you_are_member:5" }), "a receipt received before a role switch still reaches gameplay, in arrival order: " + rig.Log);
        }
        using (var rig = new DeliveryRig())
        {
            // 成员：第 2 条事件在 HostChanged 之前收到。旧任期的句柄已经写不出去，确认要按新任期发。
            await rig.Connect(2, false, 1, 5);
            rig.Event(1); rig.Pump();
            rig.Event(2);
            rig.Control(RelayOps.HostChanged, 3, RelayCodec.EncodeHostChanged(6, "a3"));
            rig.Settle();
            Check(rig.Client.Role.Epoch == 6 && rig.Client.CaptureDeliveryProgress().Applied["play"] == 1 && rig.Cursors(DeliveryKind.Applied, "play").SequenceEqual(new ulong[] { 1 }),
                "network arrival alone is neither application nor an ACK");
            rig.Client.Pump();
            Check(rig.Order.SequenceEqual(new[] { "event:1", "event:2", "host_changed:6" }), "an event received before the host changed is applied before the change is announced: " + rig.Log);
            var ack = rig.Up().Last(m => m.Kind == DeliveryKind.Applied);
            Check(rig.Client.CaptureDeliveryProgress().Applied["play"] == 2 && ack.Meta.Cursor == 2 && ack.Meta.Epoch == 6, "its ACK goes out under the term that is current when gameplay applied it");
        }
        using (var rig = new DeliveryRig())
        {
            // 房间关闭前的最后一条事件与关闭帧同一批到达。
            await rig.Connect(2, false, 1, 5);
            rig.Event(1);
            rig.Control(RelayOps.Closed, 0, new[] { (byte)RelayReason.RoomClosed });
            await rig.Client.Completion.WaitAsync(TimeSpan.FromSeconds(3));
            rig.Client.Pump();
            Check(rig.Order.SequenceEqual(new[] { "event:1", "disconnected:RoomClosed" }) && rig.Client.CaptureDeliveryProgress().Applied.TryGetValue("play", out var last) && last == 1,
                "the last event before the room closed is applied before the disconnect is announced: " + rig.Log);
        }
        foreach (uint seat in new uint[] { 2, 9 })
        {
            // 断线时队列里还有一条没 Pump 的事件。回到原席位：它仍按序应用，确认在新连接上发；换了席位：旧席位的帧不算进新席位。
            using var rig = new DeliveryRig();
            await rig.Connect(2, false, 1, 5);
            rig.Event(1); rig.Settle();
            var old = rig.Live; old.Dispose();
            await rig.Client.Completion.WaitAsync(TimeSpan.FromSeconds(3));
            rig.Live = rig.Socket(seat, false, 1, 5);
            await rig.Client.RejoinAsync();
            Check(!rig.Client.CaptureDeliveryProgress().Applied.ContainsKey("play") && rig.Up(old).All(m => m.Kind != DeliveryKind.Applied), "a frame that was never pumped is not progress");
            rig.Pump();
            var applied = rig.Client.CaptureDeliveryProgress().Applied;
            if (seat == 2)
                Check(rig.Order.SequenceEqual(new[] { "event:1", "disconnected:Disconnected" }) && applied.TryGetValue("play", out var n) && n == 1 && rig.Cursors(DeliveryKind.Applied, "play").SequenceEqual(new ulong[] { 1 }),
                    "back on the same seat, the queued event is applied in order and acknowledged on the new connection: " + rig.Log);
            else
                Check(rig.Order.SequenceEqual(new[] { "disconnected:Disconnected" }) && applied.Count == 0 && rig.Up().All(m => m.Kind != DeliveryKind.Applied),
                    "a frame of the former seat never becomes progress of another seat: " + rig.Log);
        }
        using (var rig = new DeliveryRig())
        {
            // 候选超时被换下：还没 Pump 的检查点与权威尾段只对那一轮候选有用，不再交给玩法。
            await rig.Connect(2, false, 1, 5);
            rig.Control(RelayOps.YouAreHost, 2, DeliveryRig.Offer(6));
            rig.Settle(); rig.Epoch = 6;
            rig.Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 8 }, 1); rig.Event(9, "authority"); rig.Receipt("caught_up", "authority", 9);
            rig.Control(RelayOps.YouAreMember, 2, RelayCodec.EncodeEpoch(6));
            rig.Pump();
            Check(rig.Order.SequenceEqual(new[] { "you_are_member:6" }) && rig.Up().All(m => m.Kind != DeliveryKind.Ready), "authority restoration queued for a candidacy that ended is not handed to gameplay: " + rig.Log);
        }
    }

    // 候选恢复：检查点之后的权威尾段可以分页下发。候选在恢复流上的本地游标是它应用到的恢复游标，
    // 不是席位流的 Applied（恢复从不算席位确认）。
    private static async Task CandidateRecoveryContinuesFromItsOwnCursor()
    {
        async Task<DeliveryRig> Candidate()
        {
            var rig = new DeliveryRig(o => o.AutoHostReady = true);
            await rig.Connect(2, false, 1, 5);
            rig.Control(RelayOps.YouAreHost, 2, DeliveryRig.Offer(6));
            rig.Settle(); rig.Epoch = 6; rig.Client.Pump();
            rig.Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 8 }, 1);
            return rig;
        }
        ulong[] Asked(DeliveryRig r) => r.Cursors(DeliveryKind.Resume, "authority");
        int Readies(DeliveryRig r, ulong cursor) => r.Up().Count(m => m.Kind == DeliveryKind.Ready && m.Meta.Cursor == cursor && m.Meta.Epoch == 6);
        bool Boundary(DeliveryRig r) => r.Seen.Any(m => m.Kind == DeliveryKind.Receipt && m.Meta.Code == "caught_up");
        using (var rig = await Candidate())
        {
            rig.Event(9, "authority"); rig.Event(10, "authority"); rig.Receipt("resume_page", "authority", 10); rig.Pump();
            Check(Asked(rig).SequenceEqual(new ulong[] { 10 }), "a candidate that applied the whole page asks for the next one from its recovery cursor: [" + string.Join(",", Asked(rig)) + "]");
            rig.Event(11, "authority"); rig.Event(13, "authority"); rig.Event(14, "authority"); rig.Pump();
            Check(Asked(rig).SequenceEqual(new ulong[] { 10, 11 }), "a hole in the tail is requested once, from the recovery cursor: [" + string.Join(",", Asked(rig)) + "]");
            rig.Receipt("caught_up", "authority", 14); rig.Pump();
            Check(Asked(rig).SequenceEqual(new ulong[] { 10, 11 }) && Readies(rig, 14) == 0 && !Boundary(rig), "a boundary ahead of what gameplay applied is neither readiness nor shown as caught up");
            rig.Event(12, "authority"); rig.Event(13, "authority"); rig.Event(14, "authority"); rig.Receipt("caught_up", "authority", 14); rig.Pump();
            Check(Readies(rig, 14) == 1 && Boundary(rig) && rig.Up().All(m => m.Kind != DeliveryKind.Applied) && rig.Client.CaptureDeliveryProgress().Applied.Count == 0,
                "the proven boundary alone enables Ready; restoration is never a seat ACK");
        }
        using (var rig = await Candidate())
        {
            // 玩法暂时应用不了最后一条：边界超前时从恢复游标再要一次，重放仍被拒就停下，不循环。
            rig.Accept = m => !(m.Kind == DeliveryKind.Event && m.Meta.Cursor == 10);
            rig.Event(9, "authority"); rig.Event(10, "authority"); rig.Receipt("caught_up", "authority", 10); rig.Pump();
            rig.Event(10, "authority"); rig.Receipt("caught_up", "authority", 10); rig.Pump();
            Check(Asked(rig).SequenceEqual(new ulong[] { 9 }) && Readies(rig, 10) == 0, "a declined tail is requested again once, not in a loop: [" + string.Join(",", Asked(rig)) + "]");
            rig.Accept = _ => true;
            Check(rig.Client.GetDelivery().Resume("authority") && Asked(rig).SequenceEqual(new ulong[] { 9, 9 }), "an explicit Resume of the recovery stream starts at the recovery cursor: [" + string.Join(",", Asked(rig)) + "]");
            rig.Event(10, "authority"); rig.Receipt("caught_up", "authority", 10); rig.Pump();
            Check(Readies(rig, 10) == 1, "Ready follows once gameplay applied the tail");
        }
        using (var rig = await Candidate())
        {
            // relay 把权威尾段连续分页发完（恢复流上没有 resume_page，只在末页给边界）；游戏这期间没 Pump，整条尾段都压在接收队列里。
            const ulong tail = 8 + 1190;
            for (ulong n = 9; n <= tail; n++) rig.Event(n, "authority");
            rig.Receipt("caught_up", "authority", tail); rig.Settle();
            Check(!rig.Client.Completion.IsCompleted && rig.Seen.Count == 0, "a long authority tail waits for Pump without ending the candidate's connection");
            rig.PumpUntil(() => Readies(rig, tail) == 1, "Ready after the long tail");
            Check(Asked(rig).Length == 0 && rig.Seen.Count(m => m.Kind == DeliveryKind.Event) == 1190 && !rig.Client.Completion.IsCompleted && !rig.Order.Any(o => o.StartsWith("disconnected")),
                "the whole tail is applied in order and proven by its final boundary alone: " + Asked(rig).Length + " resumes");
        }
    }

    // relay 在恢复流上只认“最近一次追平边界”上的 Ready。候选的 Resume 游标越界时它只答 gap、不重放，原边界照旧有效、
    // 不会重发；游标在范围内时它重放并重新给边界，这期间到达的 Ready 得到 not_ready。
    private static async Task CandidateKeepsAProvenBoundaryAndReadiesOnEachOne()
    {
        async Task<DeliveryRig> Candidate(bool auto)
        {
            var rig = new DeliveryRig(o => o.AutoHostReady = auto);
            await rig.Connect(2, false, 1, 5);
            rig.Control(RelayOps.YouAreHost, 2, DeliveryRig.Offer(6));
            rig.Settle(); rig.Epoch = 6; rig.Client.Pump();
            return rig;
        }
        ulong[] Asked(DeliveryRig r) => r.Cursors(DeliveryKind.Resume, "authority");
        int Readies(DeliveryRig r, ulong cursor) => r.Up().Count(m => m.Kind == DeliveryKind.Ready && m.Meta.Cursor == cursor && m.Meta.Epoch == 6);
        using (var rig = await Candidate(auto: false))
        {
            // 检查点还没应用时就要了一次恢复流：候选在这条流上还没有权威游标，这条 Resume 从 0 起，relay 答 gap。
            rig.Accept = m => { if (m.Kind == DeliveryKind.Checkpoint) rig.Client.GetDelivery().Resume("authority"); return true; };
            rig.Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 8 }, 1);
            rig.Event(9, "authority"); rig.Receipt("caught_up", "authority", 9); rig.Receipt("gap", "authority", 8); rig.Pump();
            bool ready = rig.Client.GetDelivery().Ready(9);
            Check(Asked(rig).SequenceEqual(new ulong[] { 0 }) && ready && Readies(rig, 9) == 1,
                $"a gap answer on the recovery stream leaves the proven boundary usable: asked [{string.Join(",", Asked(rig))}], Ready(9)={ready}, written {Readies(rig, 9)}");
        }
        using (var rig = await Candidate(auto: true))
        {
            rig.Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 40 }, 1);
            rig.Event(41, "authority"); rig.Receipt("caught_up", "authority", 41); rig.Pump();
            Check(Readies(rig, 41) == 1, "the first proven boundary is answered with Ready");
            // relay 正在为一条更早的 Resume 重放：这次 Ready 被拒；重放对候选全是重复，之后边界重新给出。
            rig.Receipt("not_ready"); rig.Event(41, "authority"); rig.Receipt("caught_up", "authority", 41); rig.Pump();
            Check(Readies(rig, 41) == 2, "a boundary the relay gives again is answered with Ready again: " + Readies(rig, 41) + " written");
            // 候选自己再要一次恢复流：relay 收到就作废边界，本地也不能再凭旧边界 Ready；重新给出、且确实应用到那里才行。
            bool resumed = rig.Client.GetDelivery().Resume("authority"), early = rig.Client.GetDelivery().Ready(41);
            rig.Event(42, "authority"); rig.Pump();
            rig.Receipt("caught_up", "authority", 43); rig.Pump();
            Check(resumed && !early && Asked(rig).SequenceEqual(new ulong[] { 41, 42 }) && Readies(rig, 41) == 2 && Readies(rig, 42) == 0 && Readies(rig, 43) == 0,
                $"its own Resume voids the local boundary, and a boundary ahead of the applied tail is never ready: resumed={resumed}, early Ready={early}, asked [{string.Join(",", Asked(rig))}]");
            rig.Event(43, "authority"); rig.Receipt("caught_up", "authority", 43); rig.Pump();
            Check(Readies(rig, 43) == 1, "Ready follows the boundary gameplay actually reached");
        }
        using (var rig = await Candidate(auto: false))
        {
            rig.Feed(DeliveryKind.Checkpoint, new DeliveryMeta { Stream = "authority", Cursor = 8 }, 1);
            rig.Event(9, "authority"); rig.Receipt("caught_up", "authority", 9); rig.Pump();
            var h = rig.Client.GetDelivery();
            bool resumed = h.Resume("authority"), early = h.Ready(9);
            rig.Receipt("caught_up", "authority", 9); rig.Pump();
            bool again = h.Ready(9);
            Check(resumed && !early && again && Readies(rig, 9) == 1,
                $"between its own recovery Resume and the boundary given again the candidate does not send a Ready the relay would refuse: early Ready={early}, after the new boundary={again}, written {Readies(rig, 9)}");
        }
    }

    // relay 的拒绝类回执只是通知：交给回执回调，不结束连接，SDK 不据此自己发任何东西；带流名的 reset 只抬高该流的订阅下限。
    private static async Task RefusalReceiptsOnlyNotifyGameplay()
    {
        using var rig = new DeliveryRig();
        await rig.Connect(1, true, 1, 4);
        rig.Settle(); int before = rig.Up().Count;
        rig.Receipt("stale");                                   // 分片基线被换任期作废，不带 request
        rig.Receipt("not_ready");                               // 分片基线遇上换主中
        rig.Receipt("need_checkpoint");                         // 没有检查点就转交
        rig.Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "capacity", Request = "e9", Target = 3, Stream = "play" }); // 指明卡住提交的席位和流
        rig.Receipt("reset", "play", 5);                        // 升为房主后，旧的席位流欠账到此为止
        rig.Event(5); rig.Event(6);
        rig.Pump();
        Check(rig.Order.SequenceEqual(new[] { "receipt:stale", "receipt:not_ready", "receipt:need_checkpoint", "receipt:capacity", "receipt:reset", "event:6" }) &&
            rig.Seen[3].Meta.Target == 3 && rig.Seen[3].Meta.Stream == "play" && !rig.Client.Completion.IsCompleted,
            "refusal receipts reach gameplay in order and the connection stays up: " + rig.Log);
        var up = rig.Up().Skip(before).ToList();
        Check(up.Count == 1 && up[0].Kind == DeliveryKind.Applied && up[0].Meta.Stream == "play" && up[0].Meta.Cursor == 6,
            "no receipt makes the SDK write; after the reset boundary the stream continues from the next event: " + string.Join(",", up.Select(m => m.Kind + "@" + m.Meta.Cursor)));
    }

    // relay 关停（Closed{Shutdown}）：可接管房换一台 relay 续局，SDK 按重连策略回去；会话房随 relay 结束，不重连。
    private static async Task RelayShutdownReconnectsOnlyARecoverableRoom()
    {
        foreach (string policy in new[] { DeliveryPolicy.Recoverable, DeliveryPolicy.Session })
        {
            using var rig = new DeliveryRig(o => { o.ReconnectAttempts = 2; o.ReconnectMinBackoff = TimeSpan.FromMilliseconds(5); });
            rig.Http.Delivery = policy;
            if (policy == DeliveryPolicy.Session) rig.Http.Generation = "1";
            await rig.Connect(2, false, 1, 5);
            var next = rig.Socket(2, false, 1, 5);
            int joins = rig.Http.Calls;
            if (policy == DeliveryPolicy.Recoverable) rig.Http.Generation = ulong.MaxValue.ToString(); // 接管后的新代次
            rig.Control(RelayOps.Closed, 0, new[] { (byte)RelayReason.Shutdown });
            rig.PumpUntil(() => rig.Order.Contains("reconnected:2") || rig.Order.Contains("disconnected:Shutdown"), "the shutdown to be reported");
            if (policy == DeliveryPolicy.Recoverable)
            {
                Check(rig.Order.SequenceEqual(new[] { "disconnected:Shutdown+", "reconnected:2" }) && rig.Http.Calls == joins + 1,
                    "a recoverable room reconnects after its relay shut down: " + rig.Log);
                var up = rig.Up(next);
                Check(up.Count == 1 && up[0].Kind == DeliveryKind.Resume && up[0].Meta.Stream == "" && up[0].Meta.Generation == ulong.MaxValue,
                    "the new connection rediscovers its streams under the takeover generation");
            }
            else
            {
                await rig.Client.Completion.WaitAsync(TimeSpan.FromSeconds(3));
                Check(rig.Order.SequenceEqual(new[] { "disconnected:Shutdown" }) && rig.Http.Calls == joins, "a session room ends with its relay: " + rig.Log);
            }
        }
    }

    // 重入拿到的票据不是原房间实例的延续（同一个房间号下已是另一局）：再试也不会变，自动重连立即停下。
    private static async Task AutoReconnectStopsWhenTheTicketIsAnotherRoomInstance()
    {
        using var rig = new DeliveryRig(o => { o.ReconnectAttempts = 3; o.ReconnectMinBackoff = o.ReconnectMaxBackoff = TimeSpan.FromMilliseconds(5); });
        await rig.Connect(2, false, 1, 5);
        int joins = rig.Http.Calls;
        rig.Http.Incarnation = "another-instance";
        rig.Live.Dispose();
        await rig.Client.Completion.WaitAsync(TimeSpan.FromSeconds(3));
        rig.Client.Pump();
        Check(rig.Http.Calls == joins + 1 && rig.Order.SequenceEqual(new[] { "disconnected:Disconnected+", "disconnected:Disconnected" }),
            "a ticket for another room instance ends the reconnect at once: " + (rig.Http.Calls - joins) + " joins, " + rig.Log);
    }

    // DL1 上行的本地校验与 relay 的准入逐条一致。样例文件每一行是一条上行消息和 relay 的结论（relay 侧有对照测试），
    // 本地规则对每一行给出同样的结论；relay 必拒的发布走公开接口时当场失败，不写出任何上行帧，Outbox 也不接纳。
    private static async Task LocalValidationFollowsRelayAdmission(string path)
    {
        var failed = new List<string>();
        void Expect(bool ok, string what) { if (ok) checks++; else failed.Add(what); }
        // 字段不合规则是调用方的错误，一律抛 ArgumentException；写出去了、或者抛了别的异常都不算。
        string Outcome(Func<bool> call)
        {
            try { return call() ? "accepted" : "returned false"; }
            catch (ArgumentException) { return "refused"; }
            catch (Exception error) { return "threw " + error.GetType().Name; }
        }

        int rows = 0;
        using (var document = JsonDocument.Parse(File.ReadAllText(path)))
        {
            foreach (var row in document.RootElement.EnumerateArray())
            {
                rows++;
                var meta = new DeliveryMeta();
                foreach (var f in row.GetProperty("meta").EnumerateObject())
                {
                    switch (f.Name)
                    {
                        case "request": meta.Request = f.Value.GetString()!; break;
                        case "stream": meta.Stream = f.Value.GetString()!; break;
                        case "key": meta.Key = f.Value.GetString()!; break;
                        case "group": meta.Group = f.Value.GetString()!; break;
                        case "code": meta.Code = f.Value.GetString()!; break;
                        case "ref": meta.Ref = f.Value.GetString()!; break;
                        case "msg": meta.Msg = f.Value.GetUInt32(); break;
                        case "target": meta.Target = f.Value.GetUInt32(); break;
                        case "from": meta.From = f.Value.GetUInt32(); break;
                        case "ttl": meta.TTL = f.Value.GetUInt32(); break;
                        case "slots": meta.Slots = f.Value.EnumerateArray().Select(n => n.GetUInt32()).ToArray(); break;
                        case "epoch": meta.Epoch = ulong.Parse(f.Value.GetString()!); break;
                        case "cursor": meta.Cursor = ulong.Parse(f.Value.GetString()!); break;
                        case "version": meta.Version = ulong.Parse(f.Value.GetString()!); break;
                        case "base": meta.Base = ulong.Parse(f.Value.GetString()!); break;
                        case "after": meta.After = ulong.Parse(f.Value.GetString()!); break;
                        case "generation": meta.Generation = ulong.Parse(f.Value.GetString()!); break;
                        default: throw new InvalidDataException("Unknown admission vector field: " + f.Name);
                    }
                }
                bool admits = row.GetProperty("ok").GetBoolean();
                bool local = DeliveryAdmission.Admissible((DeliveryKind)row.GetProperty("kind").GetByte(), meta, row.GetProperty("body").GetInt32());
                Expect(local == admits, $"{row.GetProperty("name").GetString()}: local={local}, relay admits={admits}");
            }
        }
        Expect(rows != 0, "shared admission vectors are present");

        // 孤立代理项不是合法文本，编不成 UTF-8；JSON 样例写不出这样的字符串，在这里单独确认。成对的代理项照常按 4 字节计。
        bool Named(string key) => DeliveryAdmission.Admissible(DeliveryKind.Latest, new DeliveryMeta { Msg = 203, Key = key, Version = 2 }, 0);
        foreach (var (what, key) in new[] { ("a lone high surrogate", "a\ud83d"), ("a lone low surrogate", "\ude00a"), ("a reversed surrogate pair", "\ude00\ud83d") })
            Expect(!Named(key), "text with " + what + " is not admissible");
        Expect(Named("\ud83d\ude00") && Named(string.Concat(Enumerable.Repeat("\ud83d\ude00", 32))) && !Named(string.Concat(Enumerable.Repeat("\ud83d\ude00", 32)) + "a"),
            "a surrogate pair is one 4-byte character of the 128-byte limit");
        // 没给的字段按零值算：null、空串、0、空数组是同一回事。
        Expect(DeliveryAdmission.Admissible(DeliveryKind.Intent, new DeliveryMeta { Request = "i-1", Msg = 101, Stream = null!, Key = null!, Group = null!, Code = null!, Ref = null!, Slots = null! }, 0),
            "null strings and a null slot list count as absent");

        using (var rig = new DeliveryRig())
        {
            await rig.Connect(1, true, 1, 4);
            var host = rig.Client.GetDelivery();
            using var q = new DeliveryOutbox(host);
            rig.Settle(); int before = rig.Up().Count;
            string longKey = new string('球', 43); // 129 字节
            foreach (var (what, call) in new (string, Func<bool>)[]
            {
                ("a delta without a base", () => host.PublishDelta(203, "ball", 2, 0, default, stream: "play")),
                ("a latest without a message type", () => host.PublishLatest(0, "ball", 2, default, stream: "play")),
                ("a latest for a seat and a group", () => host.PublishLatest(203, "ball", 2, default, target: 2, group: "g", stream: "play")),
                ("a latest with a 129-byte key", () => host.PublishLatest(203, longKey, 2, default, stream: "play")),
                ("an event without a stream", () => host.CommitEvent("e-1", 201, default)),
                ("an event on the reserved stream", () => host.CommitEvent("e-1", 201, default, "authority")),
                ("an event with a control character in its request", () => host.CommitEvent("e\n1", 201, default, "play")),
                ("an event with a lone surrogate in its request", () => host.CommitEvent("e\ud83d", 201, default, "play")),
                ("a transient above the TTL cap", () => host.EmitTransient(204, 60001, default)),
                ("a checkpoint without a body", () => host.Checkpoint(8, default)),
                ("a request for a full value without its key", () => host.NeedFull(203, "")),
                ("a resume of an over-long stream name", () => host.Resume(new string('s', 129))),
                ("a queued delta without a base", () => q.PublishDelta(203, "ball", 2, 0, default, stream: "play")),
                ("a queued latest without a message type", () => q.PublishLatest(0, "ball", 2, default, stream: "play")),
                ("a queued latest for a seat and a group", () => q.PublishLatest(203, "ball", 2, default, target: 2, group: "g", stream: "play")),
                ("a queued latest with a 129-byte key", () => q.PublishLatest(203, longKey, 2, default, stream: "play")),
                ("a queued event without a stream", () => q.CommitEvent("e-1", 201, default)),
                ("a queued event on the reserved stream", () => q.CommitEvent("e-1", 201, default, "authority")),
                ("a queued intent without a message type", () => q.SubmitIntent("i-1", 0, default)),
            })
            {
                string outcome = Outcome(call);
                Expect(outcome == "refused", what + " is refused locally with ArgumentException: " + outcome);
            }
            Expect(q.PendingFrames == 0 && q.PendingBytes == 0 && q.UnsettledRequests == 0 && q.Flush() && q.Failure == null, "no refused publication was queued: " + q.PendingFrames + " pending");
            rig.Settle();
            Expect(rig.Up().Count == before, "no refused publication was written: " + string.Join(",", rig.Up().Skip(before).Select(m => m.Kind + "/" + m.Meta.Key + m.Meta.Request)));
            // 边界上的合规发布照常写出：128 字节的 key、TTL 上限、Base 比 Version 小 1。
            Expect(host.PublishLatest(203, new string('球', 42) + "ab", 2, default, stream: "play") && host.EmitTransient(204, 60000, default) && host.PublishDelta(203, "ball", 2, 1, default) &&
                q.CommitEvent("e-1", 201, default, "play") && q.Flush() && rig.Up().Count == before + 4, "publications at the limits still go out");
        }
        using (var rig = new DeliveryRig(o => { o.DeliveryFrameBytes = 1 << 20; o.MaxPayloadBytes = 1 << 20; }))
        {
            // relay 受理的正文上限与单帧上限无关：单帧配得再大，超过它的正文也发不出去。大小类失败仍是 InvalidDataException。
            await rig.Connect(1, true, 1, 4);
            var host = rig.Client.GetDelivery();
            using var raw = new DeliveryOutbox(m => true);
            rig.Settle(); int before = rig.Up().Count;
            var over = new byte[(384 << 10) + 1];
            bool TooLarge(Func<bool> call) { try { call(); return false; } catch (InvalidDataException) { return true; } }
            bool direct = TooLarge(() => host.CommitEvent("big", 201, over, "play")), queued = TooLarge(() => raw.CommitEvent("big", 201, over, "play"));
            Expect(direct && queued && raw.PendingFrames == 0 && rig.Up().Count == before,
                $"a body above what the relay admits is a size failure whatever the frame limit: direct refused={direct}, queued refused={queued}");
        }
        if (failed.Count != 0) throw new Exception("Check failed (" + failed.Count + "): " + string.Join("\n  ", failed));
    }

    // 对端违反协议时结束连接，调用方填错发送字段时本地拒绝；两者都不该变成一帧发出去再等对端回执。
    private static async Task DeliveryRefusesMalformedPeerAndCallerInput()
    {
        var failed = new List<string>();
        void Expect(bool ok, string what) { if (ok) checks++; else failed.Add(what); }
        async Task<bool> Fails<T>(Func<Task> action) where T : Exception { try { await action(); return false; } catch (T) { return true; } }
        bool Refused<T>(Action action) where T : Exception { try { action(); return false; } catch (T) { return true; } }

        var broken = new (string what, Action<DeliveryRig> feed)[]
        {
            ("a discovery receipt without a stream", r => r.Receipt("resume_required")),
            ("HostChanged naming this seat without its proven Ready", r => r.Control(RelayOps.HostChanged, 2, RelayCodec.EncodeHostChanged(6, "me"))),
            ("YouAreHost addressed to another seat", r => r.Control(RelayOps.YouAreHost, 3, DeliveryRig.Offer(6))),
        };
        foreach (var (what, feed) in broken)
        {
            using var rig = new DeliveryRig();
            await rig.Connect(2, false, 1, 5);
            feed(rig);
            await Task.WhenAny(rig.Client.Completion, Task.Delay(TimeSpan.FromSeconds(1)));
            rig.Client.Pump();
            Expect(rig.Client.Completion.IsCompleted && rig.Order.LastOrDefault() == "disconnected:Protocol", what + " ends the connection as a protocol error (saw: " + rig.Log + ")");
        }
        using (var rig = new DeliveryRig())
        {
            rig.Socket(0, false, 1, 5);
            Expect(await Fails<InvalidDataException>(async () => await rig.Client.ConnectAsync(await rig.Ticket())), "a DL1 Welcome without a seat is refused");
        }
        using (var rig = new DeliveryRig())
        {
            await rig.Connect(2, false, 1, 5);
            rig.Live.Dispose();
            await rig.Client.Completion.WaitAsync(TimeSpan.FromSeconds(3));
            rig.Socket(2, false, 1, 4);
            Expect(await Fails<InvalidDataException>(() => rig.Client.RejoinAsync()), "a Welcome whose term went backwards for the same room instance is refused");
        }
        using (var rig = new DeliveryRig())
        {
            rig.Http.Delivery = DeliveryPolicy.Session; rig.Http.Generation = "1";
            var ticket = await rig.Ticket();
            rig.Socket(2, false, 1, 5);
            var forged = new RoomTicket(ticket.Room, ticket.RelayAddr, ticket.Token, 0, DeliveryPolicy.Session, 2, ticket.Incarnation);
            Expect(await Fails<ArgumentException>(() => rig.Client.ConnectAsync(forged)), "a session room has no takeover generation other than 1");
        }
        using (var rig = new DeliveryRig())
        {
            await rig.Connect(2, false, 1, 5);
            var member = rig.Client.GetDelivery(); int before = rig.Up().Count;
            foreach (var (what, call) in new (string, Action)[]
            {
                ("an intent without a request", () => member.SubmitIntent("", 101, default)),
                ("a query without a request", () => member.Query("")),
                ("a latest without a key", () => member.PublishLatest(203, "", 1, default)),
                ("a latest without a version", () => member.PublishLatest(203, "k", 0, default)),
                ("a delta whose base is not below its version", () => member.PublishDelta(203, "k", 2, 2, default)),
                ("a transient without a ttl", () => member.EmitTransient(204, 0, default)),
                // after 是“这个席位在该流上先应用到第几条”，各席的流序号互不相同，只能配单席 target 和具名流。
                ("a broadcast latest that waits on an event", () => member.PublishLatest(203, "k", 1, default, stream: "play", after: 1)),
                ("a group delta that waits on an event", () => member.PublishDelta(203, "k", 2, 1, default, group: "g", stream: "play", after: 1)),
                ("a targeted latest that waits on an event of no stream", () => member.PublishLatest(203, "k", 1, default, target: 1, after: 1)),
            }) Expect(Refused<ArgumentException>(call), what + " is refused locally");
            Expect(rig.Up().Count == before, "no malformed member message was written");
            Expect(member.PublishLatest(203, "k", 1, default, target: 1, stream: "play", after: 1) && member.PublishDelta(203, "k", 2, 1, default, target: 1, stream: "play", after: 1) &&
                rig.Up().Skip(before).Select(m => (m.Kind, m.Meta.Target, m.Meta.After)).SequenceEqual(new[] { (DeliveryKind.Latest, 1u, 1UL), (DeliveryKind.Delta, 1u, 1UL) }),
                "state for one seat may wait on an event of a named stream");
        }
        using (var rig = new DeliveryRig())
        {
            await rig.Connect(1, true, 1, 4);
            var host = rig.Client.GetDelivery(); int before = rig.Up().Count;
            foreach (var (what, call) in new (string, Action)[]
            {
                ("an event without a request", () => host.CommitEvent("", 202, default, "play")),
                ("an event answering an intent without naming its seat", () => host.CommitEvent("e", 202, default, "play", intentRef: "i")),
                ("a group without a name", () => host.SetGroup("", new uint[] { 2 })),
                ("an intent rejection without its seat", () => host.RejectIntent(0, "i")),
                ("an intent rejection without its intent", () => host.RejectIntent(2, "")),
            }) Expect(Refused<ArgumentException>(call), what + " is refused locally");
            Expect(rig.Up().Count == before, "no malformed host message was written");
            // DL1 房换主走检查点，relay 不转交 handoff 字节；带着它转交只会让游戏以为数据交过去了。
            int Transfers() => rig.Live.Sent.Count(bytes => RelayCodec.Decode(bytes).MessageId == RelayOps.Transfer);
            Expect(Refused<InvalidOperationException>(() => rig.Client.Transfer(2, new byte[] { 1 })) && Transfers() == 0, "handoff bytes are refused in a DL1 room");
            Expect(rig.Client.Transfer(2, default) == RelayTransferResult.Sent && Transfers() == 1, "a transfer without handoff bytes still goes out");
        }
        if (failed.Count != 0) throw new Exception("Check failed: " + string.Join("; ", failed));
    }
}
