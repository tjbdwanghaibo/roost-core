using System.Collections.Generic;
using System.Collections.ObjectModel;

namespace FpsArena.Net
{
    public enum RoomState { Idle, Connecting, Ready, Closed, Faulted }
    public enum RoomAction : byte { None = 0, Fire = 1, Bolt = 2, Use = 3 }
    public enum EntityKind : byte { Player = 1, Crate, Door, Glass, Bolt }
    public enum SampleTier : byte { Hot, Warm, Cold }
    public enum ReplicationMode : byte { GlobalFull = 1, AoiFull, AoiDelta, TieredDelta }

    public readonly struct RoomWelcome
    {
        public readonly ulong Seat, Epoch;
        // 握手时服务端已接纳的最高序号；本地入队或写入 socket 都不改变它。
        public readonly uint LastAcceptedSeq;
        internal RoomWelcome(ulong seat, ulong epoch, uint seq)
        { Seat = seat; Epoch = epoch; LastAcceptedSeq = seq; }
    }

    public readonly struct RoomVector
    {
        public readonly double X, Y, Z;
        internal RoomVector(double x, double y, double z) { X = x; Y = y; Z = z; }
    }

    public readonly struct EntitySample
    {
        public readonly ulong Id, SourceTick;
        public readonly EntityKind Kind;
        public readonly RoomVector Pos, Vel; // 米、米/秒；权威坐标系，Y 向上。
        public readonly short HP;
        public readonly ushort Flags;
        public readonly SampleTier Tier;
        internal EntitySample(ulong id, EntityKind kind, RoomVector pos, RoomVector vel,
                              short hp, ushort flags, ulong sourceTick, SampleTier tier)
        { Id = id; Kind = kind; Pos = pos; Vel = vel; HP = hp; Flags = flags; SourceTick = sourceTick; Tier = tier; }
    }

    public readonly struct RoomEvent
    {
        public readonly ulong Tick, Actor, Target;
        public readonly uint Seq;
        public readonly string Kind;
        internal RoomEvent(ulong tick, ulong actor, ulong target, uint seq, string kind)
        { Tick = tick; Actor = actor; Target = target; Seq = seq; Kind = kind; }
    }

    // 权威实际执行的短表现段，不是伤害或目标回执。Start == End 时仅显示枪口。
    public readonly struct RoomShot
    {
        public readonly ulong Tick, Actor;
        public readonly uint Seq;
        public readonly RoomAction Kind;
        public readonly RoomVector Start, End;
        internal RoomShot(ulong tick, ulong actor, uint seq, RoomAction kind, RoomVector start, RoomVector end)
        { Tick = tick; Actor = actor; Seq = seq; Kind = kind; Start = start; End = end; }
    }

    // 无论底层帧是否为 delta，Objects 都是该拍独立、不可变的完整可见集，可跨帧保留。
    public sealed class RoomUpdate
    {
        public readonly ulong Epoch, Tick;
        public readonly long SourceUnixNano;
        public readonly int WireBytes; // 含外层长度和类型，不含 TCP/IP 头或握手。
        public readonly bool IsFull;
        public readonly ReplicationMode Mode;
        public readonly IReadOnlyDictionary<ulong, EntitySample> Objects;
        public readonly IReadOnlyList<RoomEvent> Events;
        public readonly IReadOnlyList<RoomShot> Shots;

        internal RoomUpdate(ulong epoch, ulong tick, long stamp, int bytes, bool full, ReplicationMode mode,
                            Dictionary<ulong, EntitySample> objects, RoomEvent[] events, RoomShot[] shots = null)
        {
            Epoch = epoch; Tick = tick; SourceUnixNano = stamp; WireBytes = bytes; IsFull = full; Mode = mode;
            Objects = new ReadOnlyDictionary<ulong, EntitySample>(objects);
            Events = System.Array.AsReadOnly(events);
            if (shots == null || shots.Length == 0) Shots = System.Array.Empty<RoomShot>();
            else Shots = System.Array.AsReadOnly(shots);
        }
    }
}
