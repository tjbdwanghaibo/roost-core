using System;
using System.IO;
using FpsArena.Net;

// Only compiles the native Unity project's actual wire encoder and value types.
// No game build, network connection, simulation, or synthesized keyboard input.
// Pass an output file; the Go loopback test consumes it via FPSROOM_SPRINT_WIRE_FRAMES.
internal static class Program
{
    static void Main(string[] args)
    {
        if (args.Length != 1) throw new ArgumentException("Expected output file");
        if (V1Wire.InputFrame(1, 0, 0, RoomAction.None, 0, 0, 0, 0, false, true, 1, 2, true) != null)
            throw new Exception("Sprinting a navigation route is invalid");
        using var output = File.Open(args[0], FileMode.CreateNew, FileAccess.Write);
        for (uint seq = 1; seq <= 5; ++seq)
        {
            bool sprint = seq == 2 || seq == 5;
            var bytes = V1Wire.InputFrame(seq, seq == 4 ? 0 : 1, 0, RoomAction.None, 0, 0, 0, 0, false, false, 0, 0, sprint);
            output.Write(bytes, 0, bytes.Length);
        }
    }
}
