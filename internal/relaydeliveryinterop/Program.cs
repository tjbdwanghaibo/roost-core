using System.Buffers.Binary;
using System.Text.Json;
using Roost.Client.Relay;

var (url, room, inc, who) = (args[0], args[1], args[2], args[3]);
var trans = who == "cs-ws" ? RelayTransport.Ws : RelayTransport.Tcp;
var lobby = new LobbyClient(url, who);
using var c = new RelayClient(lobby, new RelayClientOptions { Game="dl1interop", Transport=trans });
void Emit(object obj) => Console.WriteLine(JsonSerializer.Serialize(obj));
var books = new Dictionary<string,int>(); int position=0;
using var unblock = new ManualResetEventSlim(false);
int hold=0, restored=-1, score=0, wantGap=0;
ulong? boundary=null; bool gotGap=false;
c.OnDelivery((h, m) => {
    var a = m.Meta;
    var meta = new { request=a.Request, code=a.Code, stream=a.Stream, msg=a.Msg, from=a.From, key=a.Key,
        version=a.Version.ToString(), cursor=a.Cursor.ToString(), epoch=a.Epoch.ToString(), generation=a.Generation.ToString() };
    string body=Convert.ToHexString(m.Body.Span).ToLowerInvariant();
    bool gap=Volatile.Read(ref wantGap)!=0;
    if (a.Stream=="authority" && (m.Kind==DeliveryKind.Checkpoint || m.Kind==DeliveryKind.Event)) {
        int n=checked((int)a.Cursor);
        if (m.Kind==DeliveryKind.Checkpoint) {
            if(m.Body.Length!=4)throw new InvalidDataException("wrong checkpoint");
            if(gap && !h.Resume("authority"))throw new InvalidOperationException("pre-restore resume not accepted locally");
            score=BinaryPrimitives.ReadInt32BigEndian(m.Body.Span);
        } else {
            if(n!=restored+1 || m.Body.Length!=3)throw new InvalidDataException("noncontiguous authority effect");
            score+=m.Body.Span[2];
        }
        Volatile.Write(ref restored,n);
        Emit(new {type="authority",who,kind=(byte)m.Kind,meta,body,restored=n,score});
        return true;
    }
    if(m.Kind==DeliveryKind.Event) {
        if (a.Stream=="arena" && a.Cursor==(ulong)Volatile.Read(ref hold) && a.Cursor!=0) {
            Emit(new {type="held",who,cursor=a.Cursor,book=books.GetValueOrDefault(a.Stream),epoch=a.Epoch});
            if(!unblock.Wait(TimeSpan.FromSeconds(12)))throw new TimeoutException("gameplay gate not released");
        }
        books[a.Stream]=books.GetValueOrDefault(a.Stream)+1;
    }
    if(m.Kind==DeliveryKind.Latest && m.Body.Length==3)position=m.Body.Span[2];
    Emit(new {type="message", who, kind=(byte)m.Kind, book=books.GetValueOrDefault(a.Stream), position, meta, body});
    if(m.Kind==DeliveryKind.Receipt && a.Stream=="authority" && c.Role.IsCandidate) {
        if(a.Code=="caught_up")boundary=a.Cursor;
        else if(a.Code=="gap" && gap)gotGap=true;
        else return true;
        if(boundary.HasValue && (!gap||gotGap)) {
            if((ulong)restored!=boundary.Value||!h.Ready(boundary.Value))throw new InvalidOperationException("candidate could not Ready at restored boundary");
            Emit(new {type="ready-sent",who,epoch=a.Epoch,cursor=boundary.Value,score});
        }
    }
    return true;
});
c.OnHostChanged(e=>Emit(new {type="changed",who,slot=e.HostSlot,epoch=e.Epoch,self=c.Role.IsHost}));
c.Disconnected += d => Emit(new { type="disconnected", who, reason=d.Reason.ToString() });
var t = await lobby.JoinRoomAsync(room, new JoinRoomRequest { Game="dl1interop", Delivery=DeliveryPolicy.Session, Transport=trans });
if (t.Incarnation != inc || t.Generation != 1 || !t.Token.StartsWith("rt2.", StringComparison.Ordinal) || t.Delivery != DeliveryPolicy.Session || t.RelayAddr.StartsWith("ws://",StringComparison.Ordinal)!=(trans==RelayTransport.Ws)) throw new Exception("C# negotiation mismatch");
var welcome=await c.ConnectAsync(t);
if(welcome.IsHost || c.GetDelivery().Incarnation!=inc)throw new Exception("C# seat not installed");
Emit(new { type="ready", who, slot=welcome.Slot, incarnation=inc, transport=trans.ToString().ToLowerInvariant() });
// Only application dispatch is paused by the test; socket reception and the controller keep running.
using var stop=new CancellationTokenSource();
var pump=Task.Run(async()=>{ while(!stop.IsCancellationRequested){c.Pump(); await Task.Delay(2);} });
try {
    for(;;){var cmd=await Console.In.ReadLineAsync();if (cmd==null || cmd=="quit") break;
        switch(cmd){
            case "intent": if(!c.GetDelivery().SubmitIntent("request-"+who,4103,new byte[]{0,170,1}))throw new Exception("intent not sent");break;
            case "rejoin": await c.Completion;var next=await c.RejoinAsync();if(next.Slot!=welcome.Slot||c.GetDelivery().Incarnation!=inc)throw new Exception("C# seat changed");break;
            case string s when s.StartsWith("hold ",StringComparison.Ordinal): Volatile.Write(ref hold,int.Parse(s[5..]));break;
            case "release": Volatile.Write(ref hold,0);unblock.Set();break;
            case "expect-gap": Volatile.Write(ref wantGap,1);break;
            case "commit-next":
                int n=Volatile.Read(ref restored)+1;
                if(!c.Role.IsHost||n<=0)throw new InvalidOperationException("unrestored or ungranted host");
                var body=new byte[4];BinaryPrimitives.WriteInt32BigEndian(body,Volatile.Read(ref score)+n);
                if(!c.GetDelivery().CommitEvent("goal-"+n,4101,body,"arena"))throw new Exception("new host did not send");
                break;
            default: throw new ArgumentException("unknown command");
        }
        Emit(new { type="done",cmd });
    }
} finally {unblock.Set();stop.Cancel();await pump;}
