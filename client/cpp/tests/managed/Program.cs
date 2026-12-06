using System;
using System.Threading;
using Roost.Native;
internal static class Program
{
    private static void Main(string[] args)
    {
        DisposalTests.Run();
        if (args.Length == 4)
        {
            PathChange(ushort.Parse(args[0]), args[1], (NativeClient.LinkMode)uint.Parse(args[2]), args[3]);
            return;
        }
        if (args.Length != 0)
        {
            if (args.Length != 1 && args.Length != 3)
                throw new ArgumentException("port [public-key mode]");
            Game(ushort.Parse(args[0]), args.Length == 3 ? args[1] : null,
                 args.Length == 3 ? (NativeClient.LinkMode?)uint.Parse(args[2]) : null);
            return;
        }
        using var client = new NativeClient();
        client.Connect("not-an-ip", 1, "ticket");
        var deadline = DateTime.UtcNow.AddSeconds(3);
        while (DateTime.UtcNow < deadline)
        {
            if (client.Poll(out var message))
            {
                if (message.Type != NativeClient.EventType.Closed || message.Generation != 1 ||
                    message.Payload.Length == 0)
                    throw new Exception("C ABI event layout mismatch");
                Console.WriteLine("PASS managed/native PInvoke layout, worker error and disposal");
                return;
            }
            Thread.Sleep(1);
        }
        throw new Exception("Native worker did not report failure");
    }

    private static void PathChange(ushort port, string credential, NativeClient.LinkMode mode, string name)
    {
        using var game = new NativeGameClient();
        int ready = 0, responses = 0, pushes = 0;
        Exception failure = null;
        void CheckPayload(byte[] data, int i)
        {
            if (data.Length != (i % 2 == 0 ? 20 * 1024 : 128) || Array.Exists(data, b => b != (byte)i))
                throw new Exception("QUIC payload mismatch");
        }
        game.Error += e => failure = e;
        game.Closed += e => failure = new Exception("unexpected QUIC close");
        game.Ready += () => ready++;
        game.Push += e => { if (e.MessageId != 200) throw new Exception("unexpected push"); CheckPayload(e.Payload, pushes++); };
        bool kcpMove = name == "--kcp-move", kcpAuto = name == "--kcp-auto";
        if (kcpMove || kcpAuto) game.ConnectDual("127.0.0.1", port, "dual-test",credential,mode);
        else game.ConnectQuic("127.0.0.1", port, "dual-test", name, System.IO.File.ReadAllText(credential), mode);
        var deadline = DateTime.UtcNow.AddSeconds(15);
        void Until(Func<bool> done)
        {
            while (!done()) {
                game.Pump();
                if (failure != null) throw failure;
                if (DateTime.UtcNow >= deadline) throw new TimeoutException("QUIC native event");
                Thread.Sleep(1);
            }
        }
        Until(() => ready != 0);
        for (int i = 0; i < 32; ++i) {
            if (!kcpAuto && (i == 4 || i == 14) && game.NotifyNetworkChanged() != (mode != NativeClient.LinkMode.Tcp)) throw new Exception("migration request rejected");
            var data = new byte[i % 2 == 0 ? 20 * 1024 : 128];
            Array.Fill(data, (byte)i);
            game.Request(100, 101, data, b => b, b => CheckPayload(b, responses++), e => failure = e);
            Until(() => pushes == i+1 && responses == i+1);
        }
        if (ready != 1 || game.ActiveLink != (mode == NativeClient.LinkMode.Udp ? NativeClient.LinkMode.Udp : NativeClient.LinkMode.Tcp))
            throw new Exception("unexpected QUIC session or active link");
        Console.WriteLine($"ready={ready} responses={responses} pushes={pushes} closed=0 active={game.ActiveLink}");
    }

    private static void Game(ushort port, string publicKey, NativeClient.LinkMode? mode)
    {
        using var game = new NativeGameClient();
        using var retry = new NativeReconnect(
            game,
            _ => new NativeReconnect.Ticket { Address = "127.0.0.1", Port = port, Value = "ticket", Mode = mode,
                                               ServerPublicKey = publicKey }, 2, 0.001, 0.002);
        int ready = 0, responses = 0, pushes = 0, frames = 0, recovered = 0, restored = 0;
        bool acknowledged = false;
        int clocks = 0;
        int resets = 0, attempts = 0;
        Exception failure = null;
        NativeLockstep match = null;
        game.ConnectionReset += () => resets++;
        game.Error += error => { if (!(error is System.IO.IOException)) failure = error; };
        retry.Attempting += _ => attempts++;
        retry.Reconnected += () => recovered++;
        retry.Error += e => throw e;
        using var subscription = game.Subscribe(9, b => b,
                                                b =>
                                                {
                                                    if (b.Length != 2 || b[1] != 3)
                                                        throw new Exception("push");
                                                    pushes++;
                                                });
        game.Ready += () =>
        {
            var expected = mode == NativeClient.LinkMode.Udp || mode == NativeClient.LinkMode.Hybrid
                ? NativeClient.LinkMode.Udp : NativeClient.LinkMode.Tcp;
            if (game.ActiveLink != expected) throw new Exception("game ticket transport mode lost");
            ready++;
            game.ProbeClock(sample =>
            {
                if (!new Roost.Client.NetworkClock().Observe(sample)) throw new Exception("clock sample");
                clocks++;
            }, error => throw error);
            match?.Dispose();
            match = new NativeLockstep(game, 50001, 50002,
                                       (frame, inputs) =>
                                       {
                                           if (frame == 1 && (inputs.Count != 2 || inputs[1].Player != -1))
                                               throw new Exception("native frame callback layout");
                                           frames++;
                                       },
                                       snapshot =>
                                       {
                                           if (System.Text.Encoding.UTF8.GetString(snapshot.Data) !=
                                               "roost-snapshot-golden-24")
                                               throw new Exception("native snapshot callback layout");
                                           restored++;
                                           return 9223372036854780468UL;
                                       });
            game.Request(42, 43, new byte[] { 8, 1 }, b => b,
                         b =>
                         {
                             if (b.Length != 2 || b[1] != 2)
                                 throw new Exception("PB response");
                             responses++;
                         },
                         e => throw e);
            match.Submit(1, new byte[] { 8, 42 });
        };
        if (mode.HasValue)
            game.ConnectDual("127.0.0.1", port, "ticket", publicKey, mode.Value);
        else
            game.Connect("127.0.0.1", port, "ticket");
        var deadline = DateTime.UtcNow.AddSeconds(5);
        try
        {
            while (DateTime.UtcNow < deadline)
            {
                game.Pump();
                retry.Tick();
                if (failure != null) throw failure;
                if (!acknowledged && responses == 1 && pushes == 1 && frames == 2 && restored == 1)
                {
                    if (mode == NativeClient.LinkMode.Hybrid && game.ActiveLink != NativeClient.LinkMode.Tcp)
                        throw new Exception("game did not survive hybrid takeover");
                    acknowledged = true;
                    game.Notify(99, 0, Array.Empty<byte>(),
                                _ =>
                                {});
                }
                if (ready == 2 && recovered == 1 && responses == 2 && pushes == 2 && frames == 4 && restored == 2 && clocks == 2)
                {
                    if (resets != 3 || attempts != 1)
                        throw new Exception($"extra reset/reconnect during takeover: resets={resets}, attempts={attempts}");
                    retry.Stop();
                    game.Disconnect();
                    Console.WriteLine("PASS managed/native PB callbacks, Lockstep reverse PInvoke, reconnect");
                    return;
                }
                Thread.Sleep(1);
            }
            throw new Exception("managed game deadline");
        }
        finally
        {
            match?.Dispose();
        }
    }
}
