using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Security.Cryptography;
using System.Text.Json;
using System.Threading;
using System.Threading.Tasks;
using Roost.Client.Relay;

internal static partial class Program
{
    private static async Task DeliveryChunkTests(string path)
    {
        using var cases = JsonDocument.Parse(File.ReadAllText(path));
        foreach (var sample in cases.RootElement.EnumerateArray())
        {
            byte[] env = Convert.FromHexString(sample.GetProperty("envelope_hex").GetString()!);
            var parts = sample.GetProperty("chunks_hex").EnumerateArray().Select(f => Convert.FromHexString(f.GetString()!)).ToArray();
            var generated = DeliveryChunks.Split(env, sample.GetProperty("max_frame_payload").GetInt32(), DeliveryChunks.MaxAssembly).ToArray();
            Check(parts.Length == generated.Length && parts.Select(Hex).SequenceEqual(generated.Select(Hex)), "chunk golden split: " + sample.GetProperty("name"));
            var reader = new DeliveryChunks.Reader();
            for (int i = 0; i < parts.Length; i++)
            {
                byte[]? got = reader.Push(parts[i], i, DeliveryChunks.MaxAssembly);
                Check(i + 1 == parts.Length ? got != null && got.SequenceEqual(env) : got == null, "chunk golden join/atomic delivery");
            }
            Refuses(() => reader.Push(parts[1], 0, DeliveryChunks.MaxAssembly), "nonzero first offset");
            reader.Push(parts[0], 0, DeliveryChunks.MaxAssembly);
            Refuses(() => reader.Push(parts[1], TimeSpan.TicksPerSecond * 5, DeliveryChunks.MaxAssembly), "baseline timeout from first fragment");
            Check(!reader.Pending, "expired assembly discarded");
            reader.Push(parts[0], 0, DeliveryChunks.MaxAssembly);
            Refuses(() => reader.Push(parts[0], 1, DeliveryChunks.MaxAssembly), "repeated offset");
            foreach (int field in new[]{1,2,6,10})
            {
                reader.Push(parts[0], 0, DeliveryChunks.MaxAssembly); var bad = parts[1].ToArray(); bad[field] ^= 8;
                Refuses(() => reader.Push(bad, 1, DeliveryChunks.MaxAssembly), "changed chunk header");
            }
            var damaged = parts.Select(b => b.ToArray()).ToArray(); damaged[damaged.Length-1][^1] ^= 1;
            Refuses(() => { foreach (var b in damaged) reader.Push(b, 1, DeliveryChunks.MaxAssembly); }, "wrong assembled SHA256");
            var other = parts.Select(b => b.ToArray()).ToArray(); foreach (var b in other) b[1] = b[1] == 3 ? (byte)9 : (byte)3;
            Refuses(() => { foreach (var b in other) reader.Push(b, 1, DeliveryChunks.MaxAssembly); }, "inner kind differs from outer");
            var huge = parts[0].ToArray(); BinaryPrimitives.WriteUInt32BigEndian(huge.AsSpan(2), 384 * 1024 + 1);
            Refuses(() => reader.Push(huge, 0, int.MaxValue), "assembly hard cap");
        }

        const int slice = 128;
        var welcome = RelayCodec.Encode(new RelayFrame(RelayChannel.Control, 1, RelayOps.Welcome, RelayCodec.EncodeWelcome(new RelayWelcome(1, true, 1, 6))));
        var io = new FakeMessageTransport(welcome);
        using var c = new RelayClient(null, new RelayClientOptions { Game = Game, TransportFactory = () => io, DeliveryFrameBytes = slice });
        var appliedVersions = new List<ulong>(); byte[]? received = null; bool marked = false;
        c.OnDelivery((d, m) => { if (m.Kind == DeliveryKind.Latest) { appliedVersions.Add(m.Meta.Version); received = m.Body.ToArray(); } else if (m.Meta.Code == "marker") marked = true; return true; });
        await c.ConnectAsync(new RoomTicket(new RoomInfo { Id = "large" }, "fake", "rt2.fake", 0, "session", 1, "inc"));
        var h = c.GetDelivery(); byte[] bytes = Enumerable.Range(0, 8193).Select(i => (byte)i).ToArray();
        // Race two fragmented messages with ordinary DL1 frames. Each complete frame group must remain adjacent on the transport.
        await Task.WhenAll(Task.Run(() => h.PublishLatest(203, "ball", 1, bytes)), Task.Run(() => h.Checkpoint(4, bytes)), Task.Run(() => { for (int i = 0; i < 8; i++) h.Query("r"); }));
        var assembly = new DeliveryChunks.Reader(); var kinds = new List<DeliveryKind>(); byte[][]? latest = null; var batch = new List<byte[]>();
        foreach (var encoded in io.Sent)
        {
            var f = RelayCodec.Decode(encoded);
            if (f.MessageId != 87) { Check(!assembly.Pending, "ordinary send did not bisect chunk batch"); continue; }
            Check(f.Slot == 0 && f.Channel == RelayChannel.Control && f.Payload.Length <= slice, "chunk RS header/size");
            batch.Add(f.Payload.ToArray()); var result = assembly.Push(f.Payload.Span, 0, DeliveryChunks.MaxAssembly);
            if (result == null) continue;
            var message = DeliveryCodec.Decode(result); kinds.Add(message.Kind);
            Check(message.Body.Span.SequenceEqual(bytes) && message.Meta.Epoch == 6 && message.Meta.Generation == 1, "complete SDK chunked uplink");
            if (message.Kind == DeliveryKind.Latest) latest = batch.ToArray();
            batch.Clear();
        }
        Check(kinds.OrderBy(k => k).SequenceEqual(new[] { DeliveryKind.Latest, DeliveryKind.Checkpoint }) && latest != null, "both full-baseline kinds fragmented");
        Refuses(() => h.CommitEvent("large", 202, bytes, "play"), "fragmenting a strict event");
        void Feed(byte[] b) => io.Feed(RelayCodec.Encode(new RelayFrame(RelayChannel.Control, 0, 72, b)));
        var down = latest ?? throw new InvalidDataException("No emitted Latest chunks.");
        foreach (var b in down.Take(down.Length - 1)) Feed(b);
        Thread.Sleep(20); c.Pump(); Check(appliedVersions.Count == 0, "no partial baseline given to gameplay");
        Feed(down[^1]);
        // Correct hash alone is insufficient: old epoch after assembly is dropped.
        var stale = DeliveryCodec.Encode(new DeliveryMessage(DeliveryKind.Latest, new DeliveryMeta { Epoch = 5, Generation = 1, Key = "x", Version = 2, Msg = 203 }, bytes));
        foreach (var b in DeliveryChunks.Split(stale, slice, DeliveryChunks.MaxAssembly)) Feed(b);
        io.Feed(RelayCodec.Encode(new RelayFrame(RelayChannel.Control, 0, 71, DeliveryCodec.Encode(new DeliveryMessage(DeliveryKind.Receipt, new DeliveryMeta { Epoch = 6, Generation = 1, Code = "marker" })))));
        var timeout = DateTime.UtcNow.AddSeconds(4); while (!marked && DateTime.UtcNow < timeout) { c.Pump(); Thread.Sleep(1); }
        Check(marked && appliedVersions.SequenceEqual(new ulong[]{1}) && received!.SequenceEqual(bytes), "assembled downlink obeys epoch and applies once");
        Feed(down[0]); io.Dispose(); await c.Completion.WaitAsync(TimeSpan.FromSeconds(2)); c.Pump();
        Check(appliedVersions.Count == 1, "disconnect with partial baseline did not apply");
    }
}
