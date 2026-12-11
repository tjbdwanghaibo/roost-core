using System;
using System.Buffers.Binary;
using System.IO;
using System.Text;

namespace FpsArena.Net
{
    // fpsroom 各外层消息全为大端；只有嵌套的 FPSR 是小端。
    internal static class V1Wire
    {
        internal const byte Hello = 0x11, Welcome = 0x12, Input = 0x13, Update = 0x14;
        internal const byte ShotHello = 0x15, ShotWelcome = 0x16, ShotUpdate = 0x17;
        internal const int MaxShots = 256, ShotSize = 45;
        internal const int MaxToken = 128, MaxUpdate = 1 << 20, MaxEvents = 4096;
        internal static readonly UTF8Encoding Utf8 = new UTF8Encoding(false, true);

        internal static byte[] ReadFrame(Stream stream, byte[] header, byte kind, int limit)
        {
            ReadExactly(stream, header);
            uint size = BinaryPrimitives.ReadUInt32BigEndian(header);
            if (size < 1 || size > (uint)limit + 1 || header[4] != kind)
                throw new InvalidDataException("V1: unexpected frame type or length.");
            var payload = new byte[(int)size - 1];
            ReadExactly(stream, payload);
            return payload;
        }

        private static void ReadExactly(Stream stream, byte[] dest)
        {
            for (int used = 0; used < dest.Length;)
            {
                int n = stream.Read(dest, used, dest.Length - used);
                if (n == 0) throw new EndOfStreamException("V1: peer closed the connection.");
                used += n;
            }
        }

        internal static byte[] HelloFrame(string token, bool graphics = false)
        {
            if (string.IsNullOrEmpty(token) || token.Length > MaxToken)
                throw new ArgumentException("Token must be 1..128 UTF-8 bytes.", nameof(token));
            int n = Utf8.GetByteCount(token);
            if (n > MaxToken) throw new ArgumentException("Token exceeds 128 UTF-8 bytes.", nameof(token));
            var data = MakeFrame(graphics ? ShotHello : Hello, n);
            Utf8.GetBytes(token, 0, token.Length, data, 5);
            return data;
        }

        internal static RoomWelcome ParseWelcome(byte[] p)
        {
            if (p.Length != 20) throw new InvalidDataException("V1: invalid welcome length.");
            var r = new Cursor(p);
            var welcome = new RoomWelcome(r.Big64(), r.Big64(), r.Big32());
            if (welcome.Seat == 0 || welcome.Epoch == 0) throw new InvalidDataException("V1: invalid welcome identity.");
            return welcome;
        }

        private const byte JumpBit = 0x80, NavigateBit = 0x40, SprintBit = 0x20;
        private static bool Axis(double x) => x >= -1 && x <= 1; // 同时拒绝 NaN、Infinity。
        // 与 fpsarena 当前 2048 米见方地图的权威坐标范围一致。
        private static bool GroundCoord(double x) => x >= -1024 && x <= 1024;

        internal static byte[] InputFrame(uint seq, double x, double z, RoomAction action,
                                          double aimX, double aimY, double aimZ, ulong seenTick) =>
            InputFrame(seq, x, z, action, aimX, aimY, aimZ, seenTick, false, false, 0, 0);

        // 非法输入不生成帧。导航目标和手动轴共用两个槽位，未选的字段必须为零。
        internal static byte[] InputFrame(uint seq, double x, double z, RoomAction action,
                                          double aimX, double aimY, double aimZ, ulong seenTick,
                                          bool jump, bool navigate, double goalX, double goalZ, bool sprint = false)
        {
            if (!Axis(x) || !Axis(z) || !Axis(aimX) || !Axis(aimY) || !Axis(aimZ) ||
                action > RoomAction.Use || (action != RoomAction.None && aimX * aimX + aimY * aimY + aimZ * aimZ < 1e-12))
                return null;
            if (navigate ? (sprint || x != 0 || z != 0 || !GroundCoord(goalX) || !GroundCoord(goalZ)) : (goalX != 0 || goalZ != 0))
                return null;
            var b = MakeFrame(Input, 53);
            BinaryPrimitives.WriteUInt32BigEndian(b.AsSpan(5), seq);
            b[9] = (byte)((byte)action | (jump ? JumpBit : 0) | (navigate ? NavigateBit : 0) | (sprint ? SprintBit : 0));
            BinaryPrimitives.WriteUInt64BigEndian(b.AsSpan(10), seenTick);
            PutDouble(b, 18, navigate ? goalX : x); PutDouble(b, 26, navigate ? goalZ : z);
            PutDouble(b, 34, aimX); PutDouble(b, 42, aimY); PutDouble(b, 50, aimZ);
            return b;
        }

        private static void PutDouble(byte[] b, int at, double value) =>
            BinaryPrimitives.WriteInt64BigEndian(b.AsSpan(at), BitConverter.DoubleToInt64Bits(value));

        private static byte[] MakeFrame(byte kind, int payload)
        {
            byte[] b = new byte[payload + 5];
            BinaryPrimitives.WriteUInt32BigEndian(b, (uint)payload + 1);
            b[4] = kind;
            return b;
        }
    }

    internal ref struct Cursor
    {
        private ReadOnlySpan<byte> remaining;
        internal Cursor(ReadOnlySpan<byte> bytes) { remaining = bytes; }
        internal int Left => remaining.Length;
        internal ReadOnlySpan<byte> Take(int count)
        {
            if ((uint)count > (uint)Left) throw new InvalidDataException("V1: truncated record.");
            var part = remaining.Slice(0, count);
            remaining = remaining.Slice(count);
            return part;
        }
        internal byte Byte() => Take(1)[0];
        internal ulong Big64() => BinaryPrimitives.ReadUInt64BigEndian(Take(8));
        internal uint Big32() => BinaryPrimitives.ReadUInt32BigEndian(Take(4));
        internal ushort Big16() => BinaryPrimitives.ReadUInt16BigEndian(Take(2));
        internal ulong Le64() => BinaryPrimitives.ReadUInt64LittleEndian(Take(8));
        internal uint Le32() => BinaryPrimitives.ReadUInt32LittleEndian(Take(4));
        internal ushort Le16() => BinaryPrimitives.ReadUInt16LittleEndian(Take(2));

        internal ulong ObjectId()
        {
            ulong value = 0;
            for (int i = 0; i < 10; i++)
            {
                byte b = Byte();
                if (i == 9 && b > 1) break;
                value |= (ulong)(b & 127) << (7 * i);
                if ((b & 128) != 0) continue;
                if (i > 0 && b == 0) break;
                return value;
            }
            throw new InvalidDataException("FPSR: invalid object ID varint.");
        }
    }
}
