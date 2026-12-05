using System;
using System.Collections.Generic;
using System.Linq;
using System.Threading;
using System.Threading.Tasks;
using Roost.Client.Relay;

internal static partial class Program
{
    private static async Task DeliverySubscriptionFloors()
    {
        const string stream = "tactics", group = "red";
        const ulong gen = ulong.MaxValue - 1, epoch = 5;
        RelayFrame Control(uint op, uint slot, byte[] bytes) => new RelayFrame(RelayChannel.Control, slot, op, bytes);
        foreach (bool offline in new[] { false, true })
        {
            var sockets = new Queue<FakeMessageTransport>();
            FakeMessageTransport Socket(uint slot) => new FakeMessageTransport(RelayCodec.Encode(Control(RelayOps.Welcome, slot,
                RelayCodec.EncodeWelcome(new RelayWelcome(slot, false, 1, epoch)))));
            var live = Socket(2); sockets.Enqueue(live);
            var lobby = new LobbyClient("http://fake", "gt", new TicketHttp());
            var ticket = await lobby.JoinRoomAsync("r", new JoinRoomRequest { Game = Game, Delivery = DeliveryPolicy.Recoverable });
            using var c = new RelayClient(lobby, new RelayClientOptions { Game = Game, Transport = RelayTransport.Ws, TransportFactory = () => sockets.Dequeue() });
            var events = new List<ulong>(); var caught = new List<ulong>(); int resets = 0, markers = 0;
            const string pages = "pages"; bool pageRecovered = false;
            c.OnDelivery((d,m) => {
                if (m.Kind == DeliveryKind.Event && m.Meta.Stream == pages) return m.Meta.Cursor == 1 || pageRecovered;
                if (m.Kind == DeliveryKind.Event) { events.Add(m.Meta.Cursor); return m.Meta.Cursor == 2; }
                if (m.Meta.Code == "marker") markers++;
                if (m.Meta.Code == "reset" && m.Meta.Stream == stream && m.Meta.Group == group) resets++;
                if (m.Meta.Code == "caught_up") caught.Add(m.Meta.Cursor);
                return false;
            });
            await c.ConnectAsync(ticket);
            void Feed(DeliveryKind kind, DeliveryMeta m)
            {
                m.Generation = gen; m.Epoch = epoch;
                live.Feed(RelayCodec.Encode(Control(RelayOps.DeliveryDown, 0, DeliveryCodec.Encode(new DeliveryMessage(kind, m, default)))));
            }
            void Receipt(string code, ulong n, string lane = stream) => Feed(DeliveryKind.Receipt, new DeliveryMeta { Code=code, Stream=lane, Group=group, Cursor=n });
            void Event(ulong n, string lane = stream) => Feed(DeliveryKind.Event, new DeliveryMeta { Stream=lane, Group=group, Request="e" + n, Msg=17, Cursor=n });
            void Drain()
            {
                int target = markers + 1; Receipt("marker", 0, ""); var end = DateTime.UtcNow.AddSeconds(4);
                while (DateTime.UtcNow < end) { c.Pump(); if (markers >= target) return; Thread.Sleep(1); }
                throw new Exception("Timed out waiting for DL1 subscription marker");
            }
            ulong[] Writes(DeliveryKind kind, string lane = stream) => live.Sent.Select(bytes => RelayCodec.Decode(bytes)).Where(f => f.MessageId == RelayOps.DeliveryUp)
                .Select(f => DeliveryCodec.Decode(f.Payload.Span)).Where(m => m.Kind == kind && m.Meta.Stream == lane).Select(m => m.Meta.Cursor).ToArray();
            async Task Rejoin(uint slot)
            {
                live.Dispose(); await c.Completion.WaitAsync(TimeSpan.FromSeconds(3));
                live = Socket(slot); sockets.Enqueue(live); await c.RejoinAsync();
            }
            void NoAck() => Check(!c.CaptureDeliveryProgress().Applied.ContainsKey(stream) && !c.GetDelivery().Applied(stream) &&
                Writes(DeliveryKind.Applied).Length == 0, "subscription reset is not gameplay progress or an ACK");
            Event(1); Drain(); NoAck();
            if (offline)
            {
                await Rejoin(2); // missed both ACL edits; discovery names the now-readable stream
                Receipt("resume_required", 0); Drain();
                Check(Writes(DeliveryKind.Resume).SequenceEqual(new ulong[] {0}), "unknown subscription floor resumes from local gameplay");
                Receipt("reset", 1); Receipt("reset", 1); Drain(); NoAck();
                Check(Writes(DeliveryKind.Resume).SequenceEqual(new ulong[] {0, 1}), "retry a requested stream once, from its new floor");
            }
            else
            {
                Receipt("reset", 0, ""); Receipt("reset", 1); // old obligations ended on removal
                Receipt("reset", 0, ""); Receipt("reset", 1); // reauthorized, same boundary
                Receipt("gap", 8); Receipt("caught_up", 1); Event(1); Drain(); NoAck();
                Check(resets == 2 && caught.SequenceEqual(new ulong[] {1}) && Writes(DeliveryKind.Resume).Length == 0,
                    "reset reaches gameplay; ACL pushes alone never request revoked data; caught_up compares with floor");
                c.GetDelivery().Resume("other");
                Check(Writes(DeliveryKind.Resume, "other").SequenceEqual(new ulong[] {0}), "floor cannot leak to another stream");
                c.GetDelivery().Resume(stream);
                Check(Writes(DeliveryKind.Resume).SequenceEqual(new ulong[] {1}), "ordinary gap(8) cannot become the resume cursor");
            }
            Event(2); Receipt("caught_up", 2); Drain();
            Check(events.SequenceEqual(new ulong[] {1, 2}) && c.CaptureDeliveryProgress().Applied[stream] == 2 &&
                Writes(DeliveryKind.Applied).SequenceEqual(new ulong[] {2}), "only event 2 of the new subscription is ACKed");
            if (!offline)
            {
                void Page(ulong n) => Receipt(n == 0 ? "resume_required" : "resume_page", n, pages);
                void Row(ulong n) => Event(n, pages);
                ulong[] Resumes() => Writes(DeliveryKind.Resume, pages);
                Page(0); Drain(); Check(Resumes().SequenceEqual(new ulong[]{0}), "discovery resumes");
                Row(1); Row(2); Row(3); Drain(); Check(Resumes().SequenceEqual(new ulong[]{0,1}), "bounded gap request after row 2 failed");
                Page(3); Row(2); Row(3); Row(4); Page(4); Drain();
                Check(Resumes().SequenceEqual(new ulong[]{0,1}) && Writes(DeliveryKind.Applied,pages).SequenceEqual(new ulong[]{1}) &&
                    c.CaptureDeliveryProgress().Applied[pages] == 1, "unapplied page-end receipts neither request another page nor ACK it");
                pageRecovered = true; Check(c.GetDelivery().Resume(pages), "game explicitly resumes after recovery");
                Row(2); Row(3); Row(4); Page(4); Drain();
                Check(Resumes().SequenceEqual(new ulong[]{0,1,1,4}) && Writes(DeliveryKind.Applied,pages).SequenceEqual(new ulong[]{1,2,3,4}),
                    "applied page-end receipt requests the next page from gameplay's cursor");
            }
            await Rejoin(9); Receipt("resume_required", 0); Drain();
            Check(Writes(DeliveryKind.Resume).SequenceEqual(new ulong[] {0}), "new seat cannot inherit the subscription floor or applied cursor");
        }
    }

    // 成员分页追赶到一半换了房主：进入新任期后要重新发现、从本地游标续读，并把旧任期里可能没被收下的确认补一次。
    private static async Task NewTermRediscoversStreamsAndRepeatsTheApplied()
    {
        using var rig = new DeliveryRig();
        await rig.Connect(2, false, 1, 5);
        rig.Receipt("resume_required", "pages"); rig.Pump();
        rig.Event(1, "pages"); rig.Event(2, "pages"); rig.Receipt("resume_page", "pages", 2); rig.Pump();
        Check(rig.Cursors(DeliveryKind.Resume, "pages").SequenceEqual(new ulong[] { 0, 2 }) && rig.Cursors(DeliveryKind.Applied, "pages").SequenceEqual(new ulong[] { 1, 2 }) &&
            rig.Up().All(m => m.Meta.Epoch == 5), "first page applied; the next page was requested under the former term");
        // 这时 relay 已在任期 6：上面的 Applied(2) 与 Resume(2) 被答 stale，回执带新任期，旧句柄不认。之后只有 HostChanged 到达。
        int before = rig.Up().Count;
        List<DeliveryMessage> Since() => rig.Up().Skip(before).ToList();
        rig.Control(RelayOps.HostChanged, 3, RelayCodec.EncodeHostChanged(6, "a3"));
        rig.Settle(); rig.Epoch = 6;
        Check(Since().Count == 1 && Since()[0].Kind == DeliveryKind.Resume && Since()[0].Meta.Stream == "" && Since()[0].Meta.Epoch == 6, "entering a new term rediscovers the streams");
        rig.Receipt("resume_required", "pages"); rig.Pump();
        Check(Since().Count(m => m.Kind == DeliveryKind.Resume && m.Meta.Stream == "pages" && m.Meta.Cursor == 2 && m.Meta.Epoch == 6) == 1,
            "the stream resumes from the local cursor under the new term");
        Check(Since().Count(m => m.Kind == DeliveryKind.Applied && m.Meta.Stream == "pages" && m.Meta.Cursor == 2 && m.Meta.Epoch == 6) == 1,
            "an Applied the former term may not have accepted is repeated under the new term: [" + string.Join(",", Since().Select(m => m.Kind + "/" + m.Meta.Stream + "@" + m.Meta.Cursor)) + "]");
        rig.Receipt("resume_required", "pages"); rig.Pump();
        Check(Since().Count(m => m.Kind == DeliveryKind.Applied) == 1, "the repeated Applied is sent once per term, not per hint");
        rig.Event(3, "pages"); rig.Event(4, "pages"); rig.Receipt("caught_up", "pages", 4); rig.Pump();
        var last = rig.Up().Last(m => m.Kind == DeliveryKind.Applied);
        Check(rig.Client.CaptureDeliveryProgress().Applied["pages"] == 4 && last.Meta.Cursor == 4 && last.Meta.Epoch == 6 && rig.Seen.Last().Meta.Code == "caught_up",
            "the stream flows again after the switch");
    }

    // 落后的席位每次提交都会收到一条 resume_required；本地游标没动时只该要一次重放。较早请求的迟到边界不能把更新的请求清掉。
    private static async Task ResumeHintsCoalesceAndBoundariesKeepNewerRequests()
    {
        using var rig = new DeliveryRig();
        await rig.Connect(2, false, 1, 5);
        string Resumes() => string.Join(",", rig.Cursors(DeliveryKind.Resume, "play"));
        rig.Receipt("resume_required", "play"); rig.Receipt("resume_required", "play"); rig.Receipt("resume_required", "play"); rig.Pump();
        Check(Resumes() == "0", "hints at an unchanged cursor request one replay: [" + Resumes() + "]");
        rig.Accept = _ => false; rig.Event(1); rig.Pump(); rig.Accept = _ => true;
        rig.Receipt("resume_required", "play"); rig.Receipt("resume_required", "play"); rig.Pump();
        Check(Resumes() == "0,0", "after gameplay declined the replay a hint may ask once more: [" + Resumes() + "]");
        Check(rig.Client.GetDelivery().Resume("play") && Resumes() == "0,0,0", "an explicit Resume is always written");
        for (ulong n = 1; n <= 7; n++) rig.Event(n);
        rig.Event(9); rig.Pump();
        Check(Resumes() == "0,0,0,7", "a gap is requested from the applied prefix: [" + Resumes() + "]");
        rig.Receipt("caught_up", "play", 5); // 更早一次请求的边界，此时才到
        rig.Event(10); rig.Pump();
        Check(Resumes() == "0,0,0,7", "a late boundary below the outstanding request does not reopen it: [" + Resumes() + "]");
    }

    // 同一个 msg/key 可以同时发给一个组和一个单席。请求完整值时带上原来的受众，relay 才分得清要补哪一份。
    private static async Task NeedFullNamesTheOriginalAudience()
    {
        using var rig = new DeliveryRig();
        await rig.Connect(2, false, 1, 5);
        rig.Feed(DeliveryKind.Delta, new DeliveryMeta { Msg = 203, Stream = "play", Key = "bag", Group = "red", From = 1, Version = 2, Base = 1 });
        rig.Feed(DeliveryKind.Latest, new DeliveryMeta { Msg = 203, Stream = "play", Key = "bag", Target = 2, From = 1, Version = 3, After = 5 });
        rig.Pump();
        var asked = rig.Up().Where(m => m.Kind == DeliveryKind.NeedFull).Select(m => m.Meta.Group + "/" + m.Meta.Target + "/" + m.Meta.Key + "@" + m.Meta.Version).ToArray();
        Check(asked.SequenceEqual(new[] { "red/0/bag@2", "/2/bag@3" }), "NeedFull carries the group or target of the state it could not apply: [" + string.Join(",", asked) + "]");
    }
}
