using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Threading.Tasks;
using Roost.Client.Relay;

internal static partial class Program
{
    // Offline only: actual RelayClient/DeliveryHandle for wire assertions, a failing writer for
    // deterministic post-write uncertainty, and an independent clock for the idle producer.
    private static async Task DeliveryOutboxTimeline()
    {
        var http = new TicketHttp(); var lobby = new LobbyClient("http://fake", "gt", http);
        var ticket = await lobby.CreateRoomAsync(new CreateRoomRequest { Game=Game,Mode="ball",Delivery=DeliveryPolicy.Recoverable });
        FakeMessageTransport Socket() => new FakeMessageTransport(RelayCodec.Encode(new RelayFrame(RelayChannel.Control,1,RelayOps.Welcome,
            RelayCodec.EncodeWelcome(new RelayWelcome(1,true,1,4)))));
        var one=Socket(); var two=Socket(); var sockets=new Queue<FakeMessageTransport>(new[]{one,two});
        using var client = new RelayClient(lobby,new RelayClientOptions { Game=Game,Transport=RelayTransport.Ws,TransportFactory=()=>sockets.Dequeue() });
        await client.ConnectAsync(ticket);
        using var q=new DeliveryOutbox(client.GetDelivery());
        DeliveryMessage[] Writes(FakeMessageTransport s) => s.Sent.Select(bytes=>RelayCodec.Decode(bytes)).Where(f=>f.MessageId==RelayOps.DeliveryUp && f.Slot==0)
            .Select(f=>DeliveryCodec.Decode(f.Payload.Span)).Where(m=>m.Kind!=DeliveryKind.Resume).ToArray();
        for (byte i=1;i<=12;i++) { var b=new[]{i}; Check(q.PublishLatest(203,"ball:7:1/pose",i,b,stream:"play"),"admitted complete sample"); b[0]=0; }
        foreach (string id in new[]{"e1","e2"}) Check(q.CommitEvent(id,202,new byte[]{12},stream:"play",from:2,intentRef:"intent-"+id),"admitted strict event");
        Check(Writes(one).Length==0 && !q.Settle("e2"),"admission isn't a transport write or terminal result");
        Check(q.Flush(),"healthy DL1 writer"); var sent=Writes(one);
        Check(sent.Length==3 && sent.Select(m=>m.Kind).SequenceEqual(new[]{DeliveryKind.Latest,DeliveryKind.Event,DeliveryKind.Event}) &&
            sent[0].Meta.Version==12 && sent[0].Body.Span[0]==12 && sent[1].Meta.Request=="e1" && sent[2].Meta.Request=="e2" &&
            sent[2].Meta.From==2 && sent[2].Meta.Ref=="intent-e2" && sent.All(m=>m.Meta.Epoch==4 && m.Meta.Generation==ticket.Generation),"wire: 12 samples to one, two unreplaced events, pinned term");
        Check(q.UnsettledRequests==2 && q.PendingBytes==0 && q.PublishLatest(203,"ball:7:1/pose",13,default),"write not commit");
        one.Dispose(); await client.Completion.WaitAsync(TimeSpan.FromSeconds(3)); await client.RejoinAsync();
        Check(!q.Flush() && q.Failure!=null && q.PendingFrames==1 && Writes(two).Length==0,"old queue did not redirect to the new transport");
        OutboxIntervals(); OutboxFailureAndBounds(false); OutboxFailureAndBounds(true); await OutboxBlockedWriter();
        var last=new TaskCompletionSource<ulong>(TaskCreationOptions.RunContinuationsAsynchronously);
        using var clock=new DeliveryOutbox(m=>{last.TrySetResult(m.Meta.Version); return true;},new DeliveryOutboxOptions {Interval=TimeSpan.FromMilliseconds(2)});
        Check(clock.PublishLatest(203,"x",99,default) && await last.Task.WaitAsync(TimeSpan.FromSeconds(3))==99,"clock delivered the trailing value with no new input");
    }

    private static async Task OutboxBlockedWriter()
    {
        var entered=new TaskCompletionSource<bool>(TaskCreationOptions.RunContinuationsAsynchronously);
        using var release=new System.Threading.ManualResetEventSlim(false);
        using var q=new DeliveryOutbox(m=>{entered.SetResult(true); release.Wait(TimeSpan.FromSeconds(4)); return false;},new DeliveryOutboxOptions{MaxFrames=1});
        Check(q.SubmitIntent("one",1,new byte[]{1}),"queued blocked writer head"); int bytes=q.PendingBytes;
        var flush=Task.Run(q.Flush); await entered.Task.WaitAsync(TimeSpan.FromSeconds(3));
        try { Check(!await Task.Run(()=>q.SubmitIntent("two",1,default)).WaitAsync(TimeSpan.FromSeconds(2)),"writer busy: backpressure, not more retained callers"); }
        finally { release.Set(); }
        Check(!await flush && q.PendingFrames==1 && q.PendingBytes==bytes && q.UnsettledRequests==1,"writing head kept its reservation through ambiguous failure");
    }

    private static void OutboxIntervals()
    {
        var sent=new List<DeliveryMessage>(); using var q=new DeliveryOutbox(m=>{sent.Add(m);return true;});
        void Pose(ulong v, ulong after=0, uint target=0, string group="g") => Check(q.PublishLatest(203,"ball:7:1/pose",v,default,target,group,"play",after),"sample admitted");
        Pose(1);Pose(3);Pose(2);Pose(4,target:2,group:"");Pose(5);Pose(6,1);Pose(7);
        var slots=new uint[]{2,3};Check(q.SetGroup("g",slots),"group barrier admitted");slots[0]=99;Pose(8);
        Check(q.PublishDelta(203,"ball:7:1/pose",9,8,default,group:"g",stream:"play"),"delta barrier admitted");Pose(10);
        Check(q.CommitEvent("shot",202,default),"event barrier admitted");Pose(11);Pose(12);
        Check(q.Flush() && sent.Select(m=>m.Meta.Version).SequenceEqual(new ulong[]{3,4,5,6,7,0,8,9,10,0,12}) &&
            sent[1].Meta.Target==2 && sent[3].Meta.After==1 && sent[5].Kind==DeliveryKind.Group && sent[5].Meta.Slots.SequenceEqual(new uint[]{2,3}) &&
            sent[7].Kind==DeliveryKind.Delta && sent[7].Meta.Base==8 && sent[9].Meta.Request=="shot","audience/dependency changes, grants, deltas and strict events delimit replacement");
    }

    private static void OutboxFailureAndBounds(bool settle)
    {
        var attempts=new List<string>();bool fail=true;
        using var q=new DeliveryOutbox(m=>{attempts.Add(m.Meta.Request+":"+m.Body.Span[0]);if(fail && m.Meta.Request=="b")
            { if(settle) throw new IOException("unknown after write"); return false; } return true; },new DeliveryOutboxOptions {MaxFrames=3,MaxRequests=3});
        foreach(byte i in new byte[]{0,1,2}){string id="abc"[i].ToString();var b=new[]{i};Check(q.SubmitIntent(id,1,b),"accepted "+id);b[0]=99;}
        Check(!q.SubmitIntent("d",1,default) && !q.Settle("c"),"frame bound and unattempted request");
        Check(!q.Flush() && q.Failure!=null && q.FailedRequest=="b" && q.PendingFrames==2 && q.PendingBytes>0 && !q.Flush() && !q.Settle("c"),"failure retains uncertain head + suffix, never automatically retries");
        fail=false;
        if(settle) Check(q.Settle("b") && q.Flush(),"terminal response resolves uncertain head"); else Check(q.Retry(),"explicit retry of exact ID and bytes");
        Check(attempts.SequenceEqual(settle?new[]{"a:0","b:1","c:2"}:new[]{"a:0","b:1","b:1","c:2"}),"surviving operations and stable IDs in order");
        Check(!q.SubmitIntent("a",1,default) && (settle || !q.SubmitIntent("d",1,default)) && q.Settle("a") && q.SubmitIntent("d",1,default),"unsettled ID backpressure outlives successful writes");
        ulong got=0; using var bq=new DeliveryOutbox(m=>{got=m.Meta.Version;return true;},new DeliveryOutboxOptions {MaxFrames=1,MaxBytes=200});
        Check(bq.PublishLatest(1,"x",1,default),"initial sample");int n=200-bq.PendingBytes;
        Check(bq.PublishLatest(1,"x",2,new byte[n]) && bq.PendingBytes==200 && !bq.PublishLatest(1,"x",3,new byte[n+1]) && bq.Flush() && got==2,"exact byte budget, oversize replacement leaves accepted value intact");
    }

    // 进了队列的项只能按序写出。句柄本地一定发不出去的大小要在接纳处就拒绝：否则它卡在队头，
    // 没有请求 ID 的 Latest/Delta 连 Settle 都摘不掉，后面的项永远发不出去。
    private static async Task OutboxRefusesAtAdmissionWhatTheHandleCanNeverSend()
    {
        using var rig = new DeliveryRig();
        await rig.Connect(1, true, 1, 4);
        using var q = new DeliveryOutbox(rig.Client.GetDelivery());
        bool Refused(Func<bool> publish) { try { publish(); return false; } catch (InvalidDataException) { return true; } }
        // Delta 不能分片，超过单帧（缺省 64 KiB）就发不出去；Latest 可以分片，但有组装上限。
        bool delta = Refused(() => q.PublishDelta(203, "bag", 2, 1, new byte[70 << 10], stream: "play"));
        bool latest = Refused(() => q.PublishLatest(203, "map", 1, new byte[300 << 10]));
        bool next = q.PublishLatest(203, "ball", 1, new byte[] { 1 }), flushed = q.Flush();
        Check(delta && latest && next && flushed && q.PendingFrames == 0,
            $"an item the handle can never send is refused at admission and never blocks the queue: delta refused={delta}, latest refused={latest}, flushed={flushed}, " +
            $"failure={q.Failure?.Message}, pending={q.PendingFrames}, retry={q.Retry()}, settle={q.Settle("")}");
        // 边界：编码后恰好一帧的事件接纳并写出，多一个字节就拒绝。
        var probe = new DeliveryMeta { Request = "edge", Msg = 202, Stream = "play", Epoch = 4, Generation = rig.Generation };
        int room = (64 << 10) - DeliveryCodec.Encode(new DeliveryMessage(DeliveryKind.Event, probe)).Length;
        Check(Refused(() => q.CommitEvent("edge", 202, new byte[room + 1], "play")) && q.CommitEvent("edge", 202, new byte[room], "play") && q.Flush() &&
            rig.Up().Last().Body.Length == room, "whatever is admitted passes the handle's own size check");
        Check(q.PublishLatest(203, "map", 2, new byte[100 << 10]) && q.Flush() && q.Failure == null, "a Latest within the assembly limit is admitted and goes out in fragments");
    }
}
