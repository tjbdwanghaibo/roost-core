using System.Text.Json;
using Roost.Client.Relay;

var (url, room, who) = (args[0], args[1], args[2]);
var transport = who == "cs-ws" ? RelayTransport.Ws : RelayTransport.Tcp;
var lobby = new LobbyClient(url, who);
using var c = new RelayClient(lobby, new RelayClientOptions { Game="shortinterop", Transport=transport, ShortHeader=true });
void Emit(object v) => Console.WriteLine(JsonSerializer.Serialize(v));
void Data(RelayFrame f) => Emit(new { type="data", ch=(int)f.Channel, src=f.Slot, msg=f.MessageId, flags=f.GameFlags, body=Convert.ToHexString(f.Payload.Span).ToLowerInvariant() });
c.GameFrame += Data; c.RoomFrame += Data;
c.Error += e => Emit(new { type="error", reason=e.Message });
var t=await lobby.JoinRoomAsync(room,new JoinRoomRequest{Game="shortinterop",Transport=transport});
if (!t.ShortHeader || t.Room.Id!=room || !t.Token.StartsWith("rt1.",StringComparison.Ordinal) || t.RelayAddr.StartsWith("ws://",StringComparison.Ordinal)!=(transport==RelayTransport.Ws)) throw new Exception("wrong C# ticket");
var w=await c.ConnectAsync(t);
if (w.IsHost) throw new Exception("unexpected C# host");
Emit(new { type="ready", slot=w.Slot, host=w.HostSlot, room });
using var stop=new CancellationTokenSource();
var pump=Task.Run(async()=>{while(!stop.IsCancellationRequested){c.Pump();await Task.Delay(2);}});
try {
    while(await Console.In.ReadLineAsync() is string cmd && cmd!="quit") {
        var a=cmd.Split(' '); var to=uint.Parse(a[1]); var msg=uint.Parse(a[2]); var b=Convert.FromHexString(a[3]);
        bool ok=a[0] switch { "room"=>c.SendRoom(to,msg,b,3), "game"=>c.SendGame(to,msg,b,3), _=>throw new ArgumentException("unknown command") };
        if(!ok)throw new Exception("send failed"); Emit(new { type="done", cmd });
    }
} finally { stop.Cancel(); await pump; }
