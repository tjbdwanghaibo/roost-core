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
}
