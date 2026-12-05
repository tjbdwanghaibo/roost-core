using System;
using System.IO;
using System.Net;
using System.Net.Sockets;
using System.Text;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using Roost.Client.Relay;

internal static partial class Program
{
    // Real SDK HTTP + TCP connections, scripted loopback peer (not the Go authority/storage).
    // Drop socket after gameplay ACK; auto-rejoin must fetch a new signed-ticket-shaped response,
    // discover an offline-only stream and suppress an already applied replay.
    private static async Task DeliveryTcpTests()
    {
        using var stop = new CancellationTokenSource(TimeSpan.FromSeconds(10));
        using var http = new TcpListener(IPAddress.Loopback, 0); http.Start();
        using var relay = new TcpListener(IPAddress.Loopback, 0); relay.Start();
        string addr = relay.LocalEndpoint.ToString()!;
        var lobbyServer = Task.Run(async () =>
        {
            for (int n=0;n<2;n++)
            {
                using var sock = await http.AcceptTcpClientAsync(stop.Token); var stream = sock.GetStream();
                using var reader = new StreamReader(stream, Encoding.ASCII, false, 1024, true);
                string? line = await reader.ReadLineAsync(stop.Token);
                if (line != (n==0 ? "POST /rooms HTTP/1.1" : "POST /rooms/r/join HTTP/1.1")) throw new InvalidDataException("Unexpected lobby request: " + line);
                int size = -1; bool bearer = false;
                while (!string.IsNullOrEmpty(line=await reader.ReadLineAsync(stop.Token)))
                {
                    if (line.StartsWith("Content-Length:",StringComparison.OrdinalIgnoreCase)) size = int.Parse(line.Substring(15));
                    if (line.Equals("Authorization: Bearer gt2.demo",StringComparison.OrdinalIgnoreCase)) bearer=true;
                }
                if (size < 0 || size > 4096 || !bearer) throw new InvalidDataException("Incomplete lobby request.");
                char[] body = new char[size]; if (await reader.ReadBlockAsync(body.AsMemory(),stop.Token) != size) throw new EndOfStreamException();
                using var json = JsonDocument.Parse(new string(body));
                if (json.RootElement.GetProperty("delivery").GetString() != "session") throw new InvalidDataException("DL1 policy missing.");
                string payload = "{\"room\":{\"id\":\"r\",\"delivery\":\"session\"},\"delivery\":\"session\",\"incarnation\":\"tcp-inc\",\"generation\":\"1\",\"token\":\"rt2.test-" + n + "\",\"relay_addr\":\"" + addr + "\"}";
                await stream.WriteAsync(Encoding.ASCII.GetBytes("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\nContent-Length: " + payload.Length + "\r\n\r\n" + payload), stop.Token);
            }
        });
        Task server = Task.Run(async () =>
        {
            for (int n=0;n<2;n++)
            {
                using var socket = await relay.AcceptTcpClientAsync(stop.Token); var stream = socket.GetStream();
                Task<RelayFrame> Read() => RelayCodec.ReadAsync(stream, 4096, stop.Token);
                Task Write(uint op, uint slot, byte[] payload) => stream.WriteAsync(RelayCodec.Encode(new RelayFrame(RelayChannel.Control,slot,op,payload)),stop.Token).AsTask();
                async Task<DeliveryMessage> Up(DeliveryKind kind, string name, ulong cursor)
                {
                    var f = await Read(); var m = DeliveryCodec.Decode(f.Payload.Span);
                    if (f.Channel != RelayChannel.Control || f.MessageId!=86 || f.Slot!=0 || m.Kind!=kind || m.Meta.Cursor!=cursor || m.Meta.Stream!=name || m.Meta.Epoch!=7 || m.Meta.Generation!=1) throw new InvalidDataException("Unexpected DL1 uplink: " + m.Kind);
                    return m;
                }
                Task Down(DeliveryKind kind, DeliveryMeta m) { m.Epoch=7; m.Generation=1; return Write(71,0,DeliveryCodec.Encode(new DeliveryMessage(kind,m,new byte[]{0xff}))); }
                var t = await Read(); if (t.Channel!=RelayChannel.None || Encoding.ASCII.GetString(t.Payload.Span)!="DL1\nrt2.test-"+n) throw new InvalidDataException("Incorrect token from HTTP ticket.");
                await Write(RelayOps.Welcome, 3, RelayCodec.EncodeWelcome(new RelayWelcome(3,false,1,7))); await Up(DeliveryKind.Resume,"",0);
                await Down(DeliveryKind.Receipt,new DeliveryMeta{Code="resume_required",Stream="play",Cursor=400});
                await Up(DeliveryKind.Resume,"play",(ulong)n);
                if (n==1) await Up(DeliveryKind.Applied,"play",1); // the ACK written on the first connection is repeated once the relay names the stream
                if (n==1) { await Down(DeliveryKind.Receipt,new DeliveryMeta{Code="resume_required",Stream="offline-only"}); await Up(DeliveryKind.Resume,"offline-only",0); }
                await Down(DeliveryKind.Event,new DeliveryMeta{Request="a",Msg=202,Stream="play",Cursor=1}); await Up(DeliveryKind.Applied,"play",1);
                if (n==1) { await Down(DeliveryKind.Event,new DeliveryMeta{Request="b",Msg=202,Stream="offline-only",Cursor=1}); await Up(DeliveryKind.Applied,"offline-only",1); await Write(RelayOps.Closed,0,new[]{(byte)RelayReason.RoomClosed}); }
            }
        });
        var lobby = new LobbyClient("http://" + http.LocalEndpoint,"gt2.demo");
        using var c = new RelayClient(lobby,new RelayClientOptions{Game=Game, ReconnectAttempts=1,ReconnectMinBackoff=TimeSpan.FromMilliseconds(5)});
        int events=0, rejoins=0;
        c.OnDelivery((_,m)=> { if (m.Kind==DeliveryKind.Event) events++; return true; }); c.Reconnected += _=>rejoins++;
        var ticket = await lobby.CreateRoomAsync(new CreateRoomRequest{Game=Game,Mode="test",Delivery="session"},stop.Token);
        await c.ConnectAsync(ticket,stop.Token);
        while (!server.IsCompleted) { stop.Token.ThrowIfCancellationRequested(); c.Pump(); await Task.Delay(1,stop.Token); }
        await Task.WhenAll(server,lobbyServer,c.Completion).WaitAsync(stop.Token); c.Pump();
        var applied = c.CaptureDeliveryProgress().Applied;
        Check(rejoins==1 && events==2 && applied["play"]==1 && applied["offline-only"]==1,"real SDK loopback HTTP/TCP, new ticket, automatic reconnect and offline stream recovery");
    }
}
