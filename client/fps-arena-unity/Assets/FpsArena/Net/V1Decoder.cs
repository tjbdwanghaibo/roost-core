using System;
using System.Buffers.Binary;
using System.Collections.Generic;
using System.IO;

namespace FpsArena.Net
{
    // 一条连接一个实例，只在接收线程使用。先验完整帧、事件和所有记录，最后一次性交换基线。
    internal sealed class V1Decoder
    {
        private const int Header = 52, Trailer = 4, MaxObjects = 65536, MaxRecords = 2 * MaxObjects;
        private readonly RoomWelcome welcome;
        private Dictionary<ulong, EntitySample> previous;
        private ulong previousTick;
        private uint previousSum;
        private ReplicationMode previousMode;

        private readonly bool graphics;
        internal V1Decoder(RoomWelcome welcome, bool graphics = false) { this.welcome = welcome; this.graphics = graphics; }

        internal RoomUpdate Apply(byte[] body)
        {
            Check(body.Length >= 14 && body.Length <= V1Wire.MaxUpdate, "invalid update size");
            var outer = new Cursor(body);
            var shots = graphics ? ReadShots(ref outer) : Array.Empty<RoomShot>();
            long stamp = unchecked((long)outer.Big64());
            uint repLength = outer.Big32();
            int eventCount = outer.Big16();
            Check(stamp > 0 && repLength >= Header + Trailer && repLength <= (uint)outer.Left, "bad update envelope");
            var rep = outer.Take((int)repLength);
            Check(eventCount <= V1Wire.MaxEvents && eventCount <= outer.Left / 30, "event count");

            var r = new Cursor(rep.Slice(0, rep.Length - Trailer));
            Check(r.Byte() == 'F' && r.Byte() == 'P' && r.Byte() == 'S' && r.Byte() == 'R' && r.Byte() == 1, "magic/version");
            var mode = (ReplicationMode)r.Byte();
            byte fullFlag = r.Byte();
            Check(mode >= ReplicationMode.GlobalFull && mode <= ReplicationMode.TieredDelta && fullFlag <= 1 && r.Byte() == 0, "mode/flags");
            bool full = fullFlag == 1;
            ulong epoch = r.Le64(), tick = r.Le64(), baseTick = r.Le64(), seat = r.Le64();
            uint baseSum = r.Le32(), count = r.Le32(), payloadLength = r.Le32();
            uint sum = BinaryPrimitives.ReadUInt32LittleEndian(rep.Slice(rep.Length - Trailer));
            Check(epoch == welcome.Epoch && (mode == ReplicationMode.GlobalFull ? seat == 0 : seat == welcome.Seat), "welcome mismatch");
            Check(tick != 0 && (tick & 1) == 0 && (previous == null || (tick > previousTick && tick - previousTick == 2)), "tick order");
            Check(count <= MaxRecords && payloadLength == (uint)r.Left && count <= payloadLength / 2, "record count/length");
            Check(Crc32C(rep.Slice(0, rep.Length - Trailer)) == sum, "CRC32C mismatch");

            if (full)
                Check(baseTick == 0 && baseSum == 0 && count <= MaxObjects && count <= payloadLength / 31, "full header");
            else
                Check(previous != null && (mode == ReplicationMode.AoiDelta || mode == ReplicationMode.TieredDelta) &&
                      mode == previousMode && baseTick == previousTick && baseSum == previousSum, "missing or mismatched baseline");

            var events = eventCount == 0 ? Array.Empty<RoomEvent>() : new RoomEvent[eventCount];
            for (int i = 0; i < events.Length; i++)
            {
                ulong et = outer.Big64(), actor = outer.Big64(), target = outer.Big64();
                uint seq = outer.Big32();
                int length = outer.Byte();
                Check(length > 0 && (actor == welcome.Seat || target == welcome.Seat), "event kind/seat");
                Check(et >= tick - 1 && et <= tick && (i == 0 || et >= events[i - 1].Tick), "event tick/order");
                string kind = V1Wire.Utf8.GetString(outer.Take(length));
                events[i] = new RoomEvent(et, actor, target, seq, kind);
            }
            Check(outer.Left == 0, "trailing event data");

            var next = full ? new Dictionary<ulong, EntitySample>((int)count) : new Dictionary<ulong, EntitySample>(previous);
            ulong lastId = 0;
            int deletes = 0;
            for (uint n = 0; n < count; n++)
            {
                byte tag = r.Byte();
                int op = tag & 3;
                var tier = (SampleTier)(tag >> 2);
                ulong id = r.ObjectId();
                Check(id > lastId && tier <= SampleTier.Cold && (mode == ReplicationMode.TieredDelta || tier == SampleTier.Hot), "ID order/tier");
                Check(!full || op == 1, "full frame requires put");
                lastId = id;
                if (op == 3)
                {
                    Check(tier == SampleTier.Hot && next.Remove(id), "invalid remove");
                    deletes++;
                    continue;
                }
                bool exists = next.TryGetValue(id, out var old);
                byte mask = r.Byte();
                EntityKind kind;
                if (op == 1)
                {
                    kind = (EntityKind)mask;
                    Check(kind >= EntityKind.Player && kind <= EntityKind.Bolt && (!exists || kind != old.Kind), "invalid put/kind");
                    mask = 255;
                }
                else
                {
                    Check(op == 2 && exists, "invalid patch");
                    kind = old.Kind;
                }
                RoomVector pos = ReadVector(ref r, mask, old.Pos);
                RoomVector vel = ReadVector(ref r, mask >> 3, old.Vel);
                short hp = (mask & 64) != 0 ? unchecked((short)r.Le16()) : old.HP;
                ushort flags = (mask & 128) != 0 ? r.Le16() : old.Flags;
                // 即使 patch 掩码为零，采样时间也前移。未携带的对象不前移。
                next[id] = new EntitySample(id, kind, pos, vel, hp, flags, tick, tier);
            }
            Check(r.Left == 0 && next.Count <= MaxObjects, "trailing records or too many objects");
            Check(mode != ReplicationMode.AoiDelta || next.Count + deletes == (int)count, "missing AOI sample");
            Check(next.TryGetValue(welcome.Seat, out var me) && me.Kind == EntityKind.Player && me.Tier == SampleTier.Hot && me.SourceTick == tick,
                  "missing current seat sample");

            foreach (var shot in shots)
                Check(shot.Tick >= tick - 1 && shot.Tick <= tick && next.TryGetValue(shot.Actor, out var a) && a.Kind == EntityKind.Player,
                      "shot tick/actor");
            var update = new RoomUpdate(epoch, tick, stamp, body.Length + 5, full, mode, next, events, shots);
            previous = next; previousTick = tick; previousSum = sum; previousMode = mode;
            return update;
        }

        private static RoomShot[] ReadShots(ref Cursor r)
        {
            int count = r.Big16();
            Check(count <= V1Wire.MaxShots && count <= r.Left / V1Wire.ShotSize, "shot count");
            if (count == 0) return Array.Empty<RoomShot>();
            var shots = new RoomShot[count];
            for (int i = 0; i < count; i++)
            {
                ulong tick = r.Big64(), actor = r.Big64();
                uint seq = r.Big32(); var kind = (RoomAction)r.Byte();
                Check(tick != 0 && actor != 0 && seq != 0 && (kind == RoomAction.Fire || kind == RoomAction.Bolt) &&
                      (i == 0 || tick >= shots[i - 1].Tick), "shot identity/kind/order");
                var start = ShotVector(ref r); var end = ShotVector(ref r);
                double dx = end.X - start.X, dy = end.Y - start.Y, dz = end.Z - start.Z;
                // Each endpoint rounds to mm. Allow only the resulting < 2mm length error.
                double limit = kind == RoomAction.Fire ? 24.002 : 2.002;
                Check(dx * dx + dy * dy + dz * dz <= limit * limit, "shot length");
                shots[i] = new RoomShot(tick, actor, seq, kind, start, end);
            }
            return shots;
        }

        private static RoomVector ShotVector(ref Cursor r) => new RoomVector(
            unchecked((int)r.Big32()) / 1000.0, unchecked((int)r.Big32()) / 1000.0, unchecked((int)r.Big32()) / 1000.0);

        private static RoomVector ReadVector(ref Cursor r, int mask, RoomVector old)
        {
            return new RoomVector((mask & 1) != 0 ? unchecked((int)r.Le32()) / 1000.0 : old.X,
                                  (mask & 2) != 0 ? unchecked((int)r.Le32()) / 1000.0 : old.Y,
                                  (mask & 4) != 0 ? unchecked((int)r.Le32()) / 1000.0 : old.Z);
        }

        private static void Check(bool ok, string reason)
        {
            if (!ok) throw new InvalidDataException("FPS V1: " + reason + ".");
        }

        // hash/crc32.Castagnoli: reflected polynomial, complemented initial/final state.
        private static readonly uint[] Table = BuildTable();
        private static uint[] BuildTable()
        {
            var table = new uint[256];
            for (uint i = 0; i < 256; i++)
            {
                uint v = i;
                for (int b = 0; b < 8; b++) v = (v >> 1) ^ ((v & 1) != 0 ? 0x82f63b78u : 0u);
                table[i] = v;
            }
            return table;
        }
        private static uint Crc32C(ReadOnlySpan<byte> bytes)
        {
            uint c = uint.MaxValue;
            foreach (byte b in bytes) c = Table[(c ^ b) & 255] ^ (c >> 8);
            return ~c;
        }
    }
}
