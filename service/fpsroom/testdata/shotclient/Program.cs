using System;
using System.Collections.Generic;
using System.Diagnostics;
using System.Threading;
using FpsArena.Net;

// Runs against the real fpsroom Go fixture; no Unity scene or graphics device needed.
internal static class Program
{
    static void Check(bool ok, string why) { if (!ok) throw new Exception(why); }
    static RoomUpdate Read(FpsRoomClient client)
    {
        var clock = Stopwatch.StartNew();
        while (clock.ElapsedMilliseconds < 4000)
        {
            if (client.TryDequeue(out var update)) return update;
            Check(client.State != RoomState.Faulted, client.Error);
            Thread.Sleep(1);
        }
        throw new TimeoutException("No complete room update.");
    }
    static void Main(string[] args)
    {
        var port = int.Parse(args[0]);
        using var visual = new FpsRoomClient(); using var legacy = new FpsRoomClient();
        visual.Connect("127.0.0.1", port, "three", true);
        legacy.Connect("127.0.0.1", port, "two");
        var v = Read(visual); var l = Read(legacy);
        Check(v.Tick == 2 && l.Tick == 2 && v.Epoch == l.Epoch, "baseline identity");
        Check(v.Events.Count == 0 && l.Events.Count == 1 && l.Events[0].Kind == "hit" && l.Events[0].Target == 2, "receipt privacy");
        Check(l.Shots != null && l.Shots.Count == 0, "legacy shot list");
        IReadOnlyList<RoomShot> shots = v.Shots; Check(shots.Count == 2, "lost odd or even shot");
        var a = shots[0]; var b = shots[1];
        Check(a.Tick == 1 && a.Actor == 1 && a.Seq == 11 && a.Kind == RoomAction.Fire && a.Start.X == -2 && a.End.X == -.32 && a.Start.Y == 1.55 && a.End.Y == 1.55, "fire (signed mm)");
        Check(b.Tick == 2 && b.Actor == 5 && b.Seq == 75 && b.Kind == RoomAction.Bolt && b.Start.X == 29 && b.End.X == 29 && b.Start.Y == 1.55 && b.End.Y == 3.55, "bolt first sweep");
        var next = Read(visual); Check(next.Tick == 4 && next.Shots.Count == 0 && shots.Count == 2, "replay / mutated prior window");
        Console.WriteLine("C# graphics and legacy both applied Go TCP updates; private event and exact two shot segments verified.");
    }
}
