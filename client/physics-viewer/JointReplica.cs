using System;
using System.Collections.Generic;
using System.IO;
using UnityEngine;

namespace Roost.PhysicsViewer
{
    public enum JointKind : byte { Distance, Hinge }
    public enum JointChangeKind { Created, Updated, Broken, Removed }

    // 仅复制公开连接关系和锚点，不在客户端重建服务器求解器或马达。
    public readonly struct JointRelation : IEquatable<JointRelation>
    {
        public readonly ulong ID, A, B;
        public readonly JointKind Kind;
        public readonly bool Broken;
        public readonly Vector3 AnchorA, AnchorB;
        public JointRelation(ulong id, ulong a, ulong b, JointKind kind, bool broken, Vector3 anchorA, Vector3 anchorB)
        { ID=id; A=a; B=b; Kind=kind; Broken=broken; AnchorA=anchorA; AnchorB=anchorB; }
        public bool Equals(JointRelation other) => ID==other.ID && A==other.A && B==other.B && Kind==other.Kind && Broken==other.Broken && AnchorA.Equals(other.AnchorA) && AnchorB.Equals(other.AnchorB);
        public override bool Equals(object value) => value is JointRelation other && Equals(other);
        public override int GetHashCode() => ID.GetHashCode();
    }
    public readonly struct JointChange
    {
        public readonly JointChangeKind Kind;
        // Removed 携带旧关系，其余携带当前关系；Created 时也可能已经 Broken。
        public readonly JointRelation Relation;
        public JointChange(JointChangeKind kind, JointRelation relation) { Kind=kind; Relation=relation; }
    }

    internal sealed class JointDelta
    {
        internal const int MaxJoints = 1024;
        readonly List<ulong> removed = new List<ulong>();
        readonly List<JointRelation> upserts = new List<JointRelation>();

        internal static JointDelta Read(BinaryReader reader)
        {
            uint length=reader.ReadUInt32();
            var delta=new JointDelta();
            if(length==0) return delta;
            if(length<4 || length>4+MaxJoints*58 || length>reader.BaseStream.Length-reader.BaseStream.Position)
                throw new InvalidDataException("Joint section length");
            ushort removeCount=reader.ReadUInt16(), upsertCount=reader.ReadUInt16();
            if(removeCount>MaxJoints || upsertCount>MaxJoints || length!=4+removeCount*8+upsertCount*50 || removeCount+upsertCount==0)
                throw new InvalidDataException("Joint section count");
            var seen=new HashSet<ulong>();
            for(int i=0;i<removeCount;i++)
            {
                ulong id=reader.ReadUInt64();
                if(id==0 || !seen.Add(id)) throw new InvalidDataException("Duplicate joint change");
                delta.removed.Add(id);
            }
            for(int i=0;i<upsertCount;i++)
            {
                ulong id=reader.ReadUInt64(), a=reader.ReadUInt64(), b=reader.ReadUInt64();
                byte kind=reader.ReadByte(), flags=reader.ReadByte();
                if(id==0 || !seen.Add(id) || a==0 || a==b || kind>1 || flags>1)
                    throw new InvalidDataException("Joint relation");
                var anchorA=Anchor(reader); var anchorB=Anchor(reader);
                delta.upserts.Add(new JointRelation(id,a,b,(JointKind)kind,flags!=0,anchorA,anchorB));
            }
            return delta;
        }
        static Vector3 Anchor(BinaryReader reader) => new Vector3(reader.ReadInt32()/100f,reader.ReadInt32()/100f,reader.ReadInt32()/100f);

        internal Dictionary<ulong,JointRelation> Apply(IReadOnlyDictionary<ulong,JointRelation> current, bool full, out JointChange[] changes)
        {
            if(full && removed.Count!=0) throw new InvalidDataException("Full frame joint removals");
            var next=new Dictionary<ulong,JointRelation>();
            if(!full) foreach(var pair in current) next.Add(pair.Key,pair.Value);
            foreach(var id in removed) next.Remove(id);
            foreach(var value in upserts) next[value.ID]=value;
            if(next.Count>MaxJoints) throw new InvalidDataException("Joint limit");
            // 基线替换也报告退出 AOI 的关系；回调在整帧成功后由 Unity 主线程消费。
            var result=new List<JointChange>();
            foreach(var pair in current)
                if(!next.ContainsKey(pair.Key)) result.Add(new JointChange(JointChangeKind.Removed,pair.Value));
            foreach(var pair in next)
            {
                if(!current.TryGetValue(pair.Key,out var old)) result.Add(new JointChange(JointChangeKind.Created,pair.Value));
                else if(!old.Equals(pair.Value)) result.Add(new JointChange(!old.Broken && pair.Value.Broken?JointChangeKind.Broken:JointChangeKind.Updated,pair.Value));
            }
            changes=result.ToArray();
            return next;
        }
    }
}
