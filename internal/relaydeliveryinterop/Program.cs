using System.Text.Json;
using Roost.Client.Relay;

var (url, room, inc, who) = (args[0], args[1], args[2], args[3]);
var trans = who == "cs-ws" ? RelayTransport.Ws : RelayTransport.Tcp;
var lobby = new LobbyClient(url, who);
using var c = new RelayClient(lobby, new RelayClientOptions { Game="dl1interop", Transport=trans });
void Emit(object obj) => Console.WriteLine(JsonSerializer.Serialize(obj));
var books=new Dictionary<string,int>();int position=0;
c.OnDelivery((_, m) => {
    var a = m.Meta;
    if(m.Kind==DeliveryKind.Event)books[a.Stream]=books.GetValueOrDefault(a.Stream)+1;
    if(m.Kind==DeliveryKind.Latest && m.Body.Length==3)position=m.Body.Span[2];
    Emit(new { type="message", who, kind=(byte)m.Kind, book=books.GetValueOrDefault(a.Stream), position, meta=new { request=a.Request, code=a.Code, stream=a.Stream,
        msg=a.Msg, from=a.From, key=a.Key, version=a.Version.ToString(), cursor=a.Cursor.ToString(), generation=a.Generation.ToString() }, body=Convert.ToHexString(m.Body.Span).ToLowerInvariant() });
    return true;
});
c.Disconnected += d => Emit(new { type="disconnected", who, reason=d.Reason.ToString() });
var t = await lobby.JoinRoomAsync(room, new JoinRoomRequest { Game="dl1interop", Delivery=DeliveryPolicy.Session, Transport=trans });
if (t.Incarnation != inc || t.Generation != 1 || !t.Token.StartsWith("rt2.", StringComparison.Ordinal) || t.Delivery != DeliveryPolicy.Session || t.RelayAddr.StartsWith("ws://",StringComparison.Ordinal)!=(trans==RelayTransport.Ws)) throw new Exception("C# negotiation mismatch");
var welcome=await c.ConnectAsync(t);
if(welcome.IsHost || c.GetDelivery().Incarnation!=inc)throw new Exception("C# seat not installed");
Emit(new { type="ready", who, slot=welcome.Slot, incarnation=inc, transport=trans.ToString().ToLowerInvariant() });
// Pump drives application callbacks; reading the test controller's stdin must not stall it.
using var stop=new CancellationTokenSource();
var pump=Task.Run(async()=>{ while(!stop.IsCancellationRequested){c.Pump(); await Task.Delay(2);} });
try {
    for(;;){var cmd=await Console.In.ReadLineAsync();if (cmd==null || cmd=="quit") break;
        switch(cmd){
            case "intent": if(!c.GetDelivery().SubmitIntent("request-"+who,4103,new byte[]{0,170,1}))throw new Exception("intent not sent");break;
            case "rejoin": await c.Completion;var next=await c.RejoinAsync();if(next.Slot!=welcome.Slot||c.GetDelivery().Incarnation!=inc)throw new Exception("C# seat changed");break;
            default: throw new ArgumentException(cmd);
        }
        Emit(new { type="done",cmd });
    }
} finally {stop.Cancel();await pump;}
