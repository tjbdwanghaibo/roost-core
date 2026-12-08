using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Net;
using System.Net.Sockets;
using System.Net.WebSockets;
using System.Security.Cryptography;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using Roost.Client.Relay;

internal static partial class Program
{
    private static byte[] ShortWelcome() => DeliveryRig.Frame(RelayOps.Welcome, 2, RelayCodec.EncodeWelcome(new RelayWelcome(2, false, 1, 1)));
    private static byte[] ShortAccept() => DeliveryRig.Frame(RelayOps.ShortHeaderAccept, 0, new byte[]{1});
    private static RoomTicket OrdinaryTicket(bool advertised, string addr = "fake") => new RoomTicket(new RoomInfo(), addr, "rt1.fake", 0, "", 0, "", advertised);

    private static async Task ShortHeaderGolden(string path)
    {
        using var json = JsonDocument.Parse(File.ReadAllText(path));
        var spec = json.RootElement;
        Check(spec.GetProperty("version").GetInt32() == ShortHeader.Version, "SH1 golden version");
        Check(Hex(DeliveryRig.Frame(RelayOps.ShortHeaderOffer, 0, new byte[]{1})) == spec.GetProperty("offer_hex").GetString() &&
              Hex(ShortAccept()) == spec.GetProperty("accept_hex").GetString(), "SH1 handshake golden bytes");
        async Task<RelayFrame> Read(byte[] data, int limit = 65536, int chunk = 1)
        {
            using var ms = new MemoryStream(data);
            var r = new RelayFrameReader((b, o, n, ct) => ms.ReadAsync(b, o, Math.Min(chunk, n), ct), false);
            return await r.ReadAsync(RelayCodec.DefaultMaxPayload, limit, default);
        }
        foreach (var v in spec.GetProperty("valid").EnumerateArray())
        {
            byte flags = v.GetProperty("flags").GetByte();
            var f = new RelayFrame((RelayChannel)(flags >> 3), v.GetProperty("slot").GetUInt32(), v.GetProperty("msg_id").GetUInt32(),
                Convert.FromHexString(v.GetProperty("body_hex").GetString()!), (byte)(flags & 7));
            byte[] bytes = Convert.FromHexString(v.GetProperty("frame_hex").GetString()!);
            var got = await Read(bytes);
            Check(RelayCodec.Encode(f, 65536, 65536).SequenceEqual(bytes) && got.Channel == f.Channel && got.GameFlags == f.GameFlags &&
                got.Slot == f.Slot && got.MessageId == f.MessageId && got.Payload.Span.SequenceEqual(f.Payload.Span), "SH1 golden " + v.GetProperty("name"));
            await Throws<InvalidDataException>(() => Read(bytes, 0));
            for (int cut = 1; cut < bytes.Length; cut++) await Throws<EndOfStreamException>(() => Read(bytes[..cut]));
        }
        foreach (var v in spec.GetProperty("invalid_hex").EnumerateArray())
        {
            try { await Read(Convert.FromHexString(v.GetString()!)); }
            catch (Exception e) when (e is InvalidDataException || e is EndOfStreamException) { checks++; continue; }
            throw new Exception("Accepted invalid SH1 golden: " + v);
        }
        var max = new RelayFrame(RelayChannel.Room, uint.MaxValue, uint.MaxValue, new byte[65536], 5);
        byte[] encoded = RelayCodec.Encode(max, 65536, 65536);
        Check(encoded.Length == 65550 && (await Read(encoded, chunk: 4096)).Payload.Length == 65536, "14-byte header, exact hard cap");
        await Throws<InvalidDataException>(() => Read(encoded[..14], 65535)); // header alone, no allocation or body read
        await Throws<InvalidDataException>(() => Read(Convert.FromHexString("08000180"), 127)); // continuation alone already exceeds bound
        await Throws<InvalidDataException>(() => Read(new byte[]{0x52, 0x53, 3}.Concat(new byte[13]).ToArray())); // RS prefix never falls back
    }

    private static async Task NetworkIdle(FakeMessageTransport t)
    {
        using var timeout = new CancellationTokenSource(TimeSpan.FromSeconds(3));
        while (!t.Idle) await Task.Delay(1, timeout.Token); // intentionally no Pump
    }

    private static async Task ShortHeaderTimeline(bool pumpDriven)
    {
        var a = new FakeMessageTransport(ShortWelcome()); var b = new FakeMessageTransport(ShortWelcome());
        var sockets = new Queue<FakeMessageTransport>(new[]{a,b});
        using var c = new RelayClient(null, new RelayClientOptions { Game = Game, ShortHeader = true, PumpDriven = pumpDriven, TransportFactory = sockets.Dequeue });
        var seen = new List<uint>(); c.GameFrame += f => seen.Add(f.MessageId); c.RoomFrame += f => seen.Add(f.MessageId);
        c.OnControl(RelayOps.ShortHeaderAccept, _ => seen.Add(73));
        await c.ConnectAsync(OrdinaryTicket(true));
        var offer = DeliveryRig.Frame(RelayOps.ShortHeaderOffer, 0, new byte[]{1});
        Check(a.Sent.Count == 2 && a.Sent[1].SequenceEqual(offer), "Welcome then one RS Offer");
        Check(!c.SendControl(RelayOps.ShortHeaderOffer, 0, new byte[]{1}) && !c.Send(new RelayFrame(RelayChannel.Control, 0, RelayOps.ShortHeaderAccept, new byte[]{1})), "raw negotiation controls cannot be spoofed");
        Check(c.SendGame(3, 101, default) && a.Sent.Last()[0] == 'R', "RS uplink while pending");
        // A refreshed Welcome and RS data are legal while pending. Accept, short, RS and short
        // can share a WS message, or cross message/transport reads (cut inside the varint).
        byte[] rs = RelayCodec.Encode(new RelayFrame(RelayChannel.Room, 1, 32, default));
        byte[] mix = ShortWelcome().Concat(rs).Concat(ShortAccept()).Concat(Convert.FromHexString("0bca01030109")).Concat(rs).Concat(Convert.FromHexString("08000100")).ToArray();
        int split = ShortWelcome().Length + rs.Length + ShortAccept().Length + 2;
        a.Feed(mix[..split]); a.Feed(mix[split..]);
        await NetworkIdle(a);
        Check(seen.Count == 0 && c.SendRoom(3, 101, default) && Hex(a.Sent.Last()) == "10650300", "active before Pump");
        Check(c.SendRoom(0, 101, default) && a.Sent.Last()[0] == 'R' && c.SendRoom(3, 101, new byte[65537]) && a.Sent.Last()[0] == 'R' &&
            c.SendControl(RelayOps.Ping, 0, default) && a.Sent.Last()[0] == 'R', "broadcast, large body and control remain RS");
        Check(a.Sent.Count(f => f.SequenceEqual(offer)) == 1, "refreshed Welcome does not renegotiate");
        // End A with its data callbacks queued. B has a fresh offer but no Accept.
        // The protocol Accept is never dispatched to the application's OnControl observer.
        a.Dispose(); await c.Completion.WaitAsync(TimeSpan.FromSeconds(3));
        await c.ConnectAsync(OrdinaryTicket(true)); c.Pump();
        Check(seen.SequenceEqual(new uint[]{32,202,32,0}) && b.Sent[1].SequenceEqual(offer), "arrival order and fresh offer on new socket");
        Check(c.SendGame(1, 202, default) && b.Sent.Last()[0] == 'R', "old Accept cannot enable the new socket");
        var bad = new List<RelayDisconnect>(); c.Disconnected += bad.Add;
        b.Feed(Convert.FromHexString("08000100"));
        await c.Completion.WaitAsync(TimeSpan.FromSeconds(3)); c.Pump();
        Check(bad.Count == 1 && bad[0].Reason == RelayReason.Protocol && seen.Count == 4, "short frame on pending socket rejected without waiting for 16 bytes");
    }

    private sealed class ShortTicketHttp : ILobbyHttp
    {
        public string Fields = "";
        public Task<LobbyHttpResponse> SendAsync(string method, string url, string bearer, string? jsonBody, CancellationToken ct) =>
            Task.FromResult(new LobbyHttpResponse(200, "{\"room\":{\"id\":\"r\"},\"relay_addr\":\"fake\",\"token\":\"rt1.test\"" + Fields + "}"));
    }

    private static async Task ShortHeaderRefusals()
    {
        var http = new ShortTicketHttp(); var lobby = new LobbyClient("http://fake", "gt", http);
        foreach (string field in new[]{"", ",\"short_header\":false", ",\"short_header\":\"true\"", ",\"short_header\":true"})
        {
            http.Fields = field;
            var t = await lobby.JoinRoomAsync("r", new JoinRoomRequest{Game=Game});
            Check(t.ShortHeader == field.EndsWith(":true", StringComparison.Ordinal), "only top-level JSON true advertises SH1");
        }
        async Task Refuse(RoomTicket ticket, bool opt, bool expectOffer, params byte[][] frames)
        {
            var socket = new FakeMessageTransport(ShortWelcome());
            using var c = new RelayClient(null, new RelayClientOptions{Game=Game, ShortHeader=opt, TransportFactory=()=>socket});
            RelayReason reason = RelayReason.None; c.Disconnected += d=>reason=d.Reason;
            await c.ConnectAsync(ticket);
            Check(socket.Sent.Any(p=>RelayCodec.Decode(p).MessageId==RelayOps.ShortHeaderOffer) == expectOffer, "both opt-ins on an ordinary socket required");
            foreach (var f in frames) socket.Feed(f);
            await c.Completion.WaitAsync(TimeSpan.FromSeconds(3)); c.Pump();
            Check(reason == RelayReason.Protocol, "refuse unnegotiated/malformed frame");
        }
        await Refuse(OrdinaryTicket(true), false, false, Convert.FromHexString("08000100"));
        await Refuse(OrdinaryTicket(false), true, false, ShortAccept());
        await Refuse(new RoomTicket(new RoomInfo{Id="r"}, "fake", "rt2.fake", 0, "session", 1, "id", true), true, false, Convert.FromHexString("10000100"));
        await Refuse(OrdinaryTicket(true), true, true, DeliveryRig.Frame(RelayOps.ShortHeaderAccept, 1, new byte[]{1}));
        await Refuse(OrdinaryTicket(true), true, true, DeliveryRig.Frame(RelayOps.ShortHeaderAccept, 0, new byte[]{2}));
        await Refuse(OrdinaryTicket(true), true, true, ShortAccept(), ShortAccept());

        // One transport read contains far more complete SH1 frames than the Pump queue holds.
        // As on the RS path, the frame that crosses its limit aborts the connection.
        var backlog = new FakeMessageTransport(ShortWelcome());
        using var bounded = new RelayClient(null, new RelayClientOptions{Game=Game, ShortHeader=true, MaxPendingEvents=2, TransportFactory=()=>backlog});
        int delivered = 0; bounded.GameFrame += _=>delivered++;
        await bounded.ConnectAsync(OrdinaryTicket(true));
        backlog.Feed(ShortAccept().Concat(Enumerable.Repeat(Convert.FromHexString("08000100"), 64).SelectMany(x=>x)).ToArray());
        await bounded.Completion.WaitAsync(TimeSpan.FromSeconds(3)); bounded.Pump();
        Check(delivered == 3 && !bounded.IsConnected, "read-ahead does not bypass the original Pump backlog limit");
    }

    private static async Task ShortHeaderRejoin()
    {
        var a = new FakeMessageTransport(ShortWelcome()); var b = new FakeMessageTransport(ShortWelcome());
        var sockets = new Queue<FakeMessageTransport>(new[]{a,b});
        var http = new ShortTicketHttp{ Fields=",\"short_header\":true" }; var lobby = new LobbyClient("http://fake", "gt", http);
        using var c = new RelayClient(lobby, new RelayClientOptions { Game = Game, ShortHeader = true, TransportFactory = sockets.Dequeue,
            ReconnectAttempts = 1, ReconnectMinBackoff = TimeSpan.FromMilliseconds(1) });
        await c.ConnectAsync(await lobby.JoinRoomAsync("r", new JoinRoomRequest{Game=Game}));
        a.Feed(ShortAccept()); await NetworkIdle(a);
        Check(c.SendGame(1, 1, default) && a.Sent.Last()[0] == 8, "first socket opted in");
        http.Fields = ""; a.Dispose(); await NetworkIdle(b); // new ticket omits advertisement
        c.Pump();
        Check(c.IsConnected && b.Sent.Count == 1 && c.SendGame(1, 1, default) && b.Sent.Last()[0] == 'R', "automatic rejoin uses fresh ticket and never sends old-format selection on new socket");
    }

    // Real ClientWebSocket, with one frame per upstream binary message. The scripted peer
    // deliberately splits one short header across two binary messages after RS Accept.
    private static async Task ShortHeaderWebSocket()
    {
        using var stop = new CancellationTokenSource(TimeSpan.FromSeconds(5));
        using var tcp = new TcpListener(IPAddress.Loopback, 0); tcp.Start();
        using var c = new RelayClient(null, new RelayClientOptions{Game=Game, ShortHeader=true, Transport=RelayTransport.Ws});
        var connect = c.ConnectAsync(OrdinaryTicket(true, "ws://" + tcp.LocalEndpoint + "/relay"), stop.Token);
        using var sock = await tcp.AcceptTcpClientAsync(stop.Token); var stream = sock.GetStream();
        using var lines = new StreamReader(stream, Encoding.ASCII, false, 1024, true);
        string key = ""; string? line;
        while (!string.IsNullOrEmpty(line = await lines.ReadLineAsync(stop.Token)))
            if (line.StartsWith("Sec-WebSocket-Key:", StringComparison.OrdinalIgnoreCase)) key = line.Substring(18).Trim();
        string accept = Convert.ToBase64String(SHA1.HashData(Encoding.ASCII.GetBytes(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")));
        await stream.WriteAsync(Encoding.ASCII.GetBytes("HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: " + accept + "\r\n\r\n"), stop.Token);
        using var ws = WebSocket.CreateFromStream(stream, true, null, Timeout.InfiniteTimeSpan);
        async Task<byte[]> Message()
        {
            var bytes = new byte[128]; int n = 0; ValueWebSocketReceiveResult res;
            do {
                res = await ws.ReceiveAsync(bytes.AsMemory(n), stop.Token); n += res.Count;
                if (res.MessageType != WebSocketMessageType.Binary || (n == bytes.Length && !res.EndOfMessage)) throw new InvalidDataException("Unexpected WebSocket message.");
            } while (!res.EndOfMessage);
            return bytes[..n];
        }
        Task Feed(byte[] data) => ws.SendAsync(data.AsMemory(), WebSocketMessageType.Binary, true, stop.Token).AsTask();
        Check((await Message()).SequenceEqual(RelayCodec.EncodeToken("rt1.fake")), "WS token is one message");
        await Feed(ShortWelcome()); await connect;
        Check((await Message()).SequenceEqual(DeliveryRig.Frame(RelayOps.ShortHeaderOffer, 0, new byte[]{1})), "WS Offer is one RS message");
        var seen = new List<uint>(); c.GameFrame += f => seen.Add(f.MessageId);
        await Feed(ShortAccept().Concat(Convert.FromHexString("0bca")).ToArray());
        await Feed(Convert.FromHexString("01030109").Concat(RelayCodec.Encode(new RelayFrame(RelayChannel.Game, 1, 101, default))).ToArray());
        while (seen.Count < 2) { c.Pump(); await Task.Delay(1, stop.Token); }
        Check(seen.SequenceEqual(new uint[]{202,101}) && c.SendGame(3, 202, new byte[]{9}, 3) && Hex(await Message()) == "0bca01030109", "mixed frames across WS messages; SH1 uplink is one binary message");
    }

    private static async Task ShortHeaderTcp()
    {
        using var stop = new CancellationTokenSource(TimeSpan.FromSeconds(5));
        using var tcp = new TcpListener(IPAddress.Loopback, 0); tcp.Start();
        using var c = new RelayClient(null, new RelayClientOptions{Game=Game, ShortHeader=true});
        var connect = c.ConnectAsync(OrdinaryTicket(true, tcp.LocalEndpoint.ToString()!), stop.Token);
        using var socket = await tcp.AcceptTcpClientAsync(stop.Token); var s = socket.GetStream();
        Check((await RelayCodec.ReadAsync(s, 64, stop.Token)).Channel == RelayChannel.None, "TCP token");
        await s.WriteAsync(ShortWelcome(), stop.Token); await connect;
        Check((await RelayCodec.ReadAsync(s, 64, stop.Token)).MessageId == RelayOps.ShortHeaderOffer, "TCP offer");
        bool empty = false; c.GameFrame += f=>empty=f.MessageId==0 && f.Slot==1 && f.Payload.Length==0;
        await s.WriteAsync(ShortAccept(), stop.Token);
        await s.WriteAsync(Convert.FromHexString("08000100"), stop.Token); // keep socket open, no padding or following frame
        while (!empty) { c.Pump(); await Task.Delay(1, stop.Token); }
        Check(c.SendGame(1, 0, default), "empty TCP short reply");
        var reply = new byte[4]; await s.ReadExactlyAsync(reply, stop.Token);
        Check(Hex(reply) == "08000100", "standalone 4B frame in both directions on open TCP");
    }
}
