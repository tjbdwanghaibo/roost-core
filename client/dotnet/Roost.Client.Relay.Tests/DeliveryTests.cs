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
        public string Generation = "18446744073709551614", Incarnation = "room-instance";
        public string? LastBody, LastUrl; public int Calls;
        public Task<LobbyHttpResponse> SendAsync(string method, string url, string bearer, string? jsonBody, CancellationToken cancellation)
        {
            LastBody = jsonBody; LastUrl = url; Calls++;
            return Task.FromResult(new LobbyHttpResponse(200, "{\"room\":{\"id\":\"r\",\"delivery\":\"recoverable\"},\"relay_addr\":\"ws://fake\",\"token\":\"rt2.fake\",\"delivery\":\"recoverable\",\"incarnation\":\"" + Incarnation + "\",\"generation\":\"" + Generation + "\"}"));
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
        Check(!c.SendGame(0, 2, new byte[0]) && !c.HostReady(5) && !c.SendControl(86, 0, Array.Empty<byte>()) && !h.CommitEvent("e", 1, default) && h.SubmitIntent("i", 101, new byte[] {0xff}) && h.Query("i"), "real send API separates roles and legacy paths");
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
        Check(!Writes(one).Any(m => m.Kind == DeliveryKind.Applied) && !h.Applied("play"), "false application callback does not ACK even after Pump");
        received.Clear(); accept = true; Event(3); Event(1); Event(1); Event(2); Drain();
        Check(received.Where(x => x.kind == DeliveryKind.Event).Select(x => x.n).SequenceEqual(new ulong[]{1,2}) && Writes(one).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == "play" && m.Meta.Cursor == 0) && Writes(one).Last(m => m.Kind == DeliveryKind.Applied).Meta.Cursor == 2, "gap resume, replay, duplicate suppression and cumulative app ACK");
        State(DeliveryKind.Delta, 2, 1); State(DeliveryKind.Latest, 2); State(DeliveryKind.Delta, 3, 2); State(DeliveryKind.Latest, 1); State(DeliveryKind.Latest, 4, after:5); Drain();
        Check(received.Where(x => x.kind == DeliveryKind.Latest || x.kind == DeliveryKind.Delta).Select(x => x.n).SequenceEqual(new ulong[]{2,3}) && Writes(one).Count(m => m.Kind == DeliveryKind.NeedFull) == 2, "delta needs applied baseline; stale and causally premature full values suppressed");
        // Stop before the next queued frame is Pumped: never count network arrival as application.
        Event(3); one.Dispose(); await c.Completion.WaitAsync(TimeSpan.FromSeconds(3));
        http.Generation = second.ToString(); await c.RejoinAsync(); live = two; epoch = 6; generation = second;
        Check(!h.Query("i") && !c.GetDelivery().Ready(0) && Writes(two).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == ""), "new term discovers streams; stale handle cannot write");
        Feed(DeliveryKind.Receipt, new DeliveryMeta { Code = "resume_required", Stream = "play" });
        State(DeliveryKind.Delta, 4, 3); Event(2); Event(3); Drain();
        Check(Writes(two).Any(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == "play" && m.Meta.Cursor == 2) && Writes(two).Any(m => m.Kind == DeliveryKind.NeedFull) && c.CaptureDeliveryProgress().Applied["play"] == 3, "same seat takeover retains applied cursor, not an unapplied frame or a baseline");
        var prev = c.GetDelivery(); epoch = 7;
        live.Feed(RelayCodec.Encode(Control(RelayOps.YouAreHost, 2, RelayCodec.EncodeYouAreHost(new RelayYouAreHost(epoch, RelayStateSource.None, 0, TimeSpan.Zero, Array.Empty<RelaySeat>(), null)))));
        Drain(); var cand = c.GetDelivery();
        Check(!prev.Query("i") && !cand.Ready(8) && !cand.CommitEvent("too-soon", 202, default) && !two.Sent.Any(b => RelayCodec.Decode(b).MessageId == RelayOps.HostReady), "candidate and AutoHostReady cannot bypass recovery");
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
}
