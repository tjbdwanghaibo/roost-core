using System;
using System.IO;
using System.Linq;
using System.Text.Json;
using Roost.PhysicsViewer;

static class JointTests
{
    static void Check(bool value,string reason) { if(!value)throw new Exception(reason); }
    static void Reject(Action action,string reason)
    {
        try{action();}catch(InvalidDataException){return;}catch(EndOfStreamException){return;}
        throw new Exception("accepted: "+reason);
    }
    static byte[] Relation(ulong id=10,ulong a=1,ulong b=2,byte kind=0,byte flags=0)
    {
        using var stream=new MemoryStream(); using var writer=new BinaryWriter(stream);
        writer.Write(id);writer.Write(a);writer.Write(b);writer.Write(kind);writer.Write(flags);
        foreach(int coordinate in new[]{25,0,0,0,-50,0})writer.Write(coordinate);
        return stream.ToArray();
    }
    static byte[] Section(ulong[] removed,params byte[][] upserts)
    {
        using var stream=new MemoryStream();using var writer=new BinaryWriter(stream);
        writer.Write((ushort)removed.Length);writer.Write((ushort)upserts.Length);
        foreach(var id in removed)writer.Write(id);foreach(var value in upserts)writer.Write(value);
        return stream.ToArray();
    }
    static byte[] Frame(byte[] room,byte[] section)
    {
        int oldLength=BitConverter.ToInt32(room,20);
        using var stream=new MemoryStream();using var writer=new BinaryWriter(stream);
        writer.Write(room,0,20);writer.Write(section.Length);writer.Write(section);writer.Write(room,24+oldLength,room.Length-24-oldLength);
        return stream.ToArray();
    }
    static byte[] EmptyDelta(ulong sequence,ulong tick)
    {
        using var stream=new MemoryStream();using var w=new BinaryWriter(stream);
        w.Write(new byte[]{(byte)'R',(byte)'P',4,0});w.Write(0UL);w.Write(0UL);w.Write(0U);
        w.Write(new byte[]{(byte)'R',(byte)'C',2,0});w.Write(1UL);w.Write(sequence);w.Write(tick);w.Write(0U);w.Write(0U);
        return stream.ToArray();
    }
    static void SharedGolden()
    {
        using var doc=JsonDocument.Parse(File.ReadAllText("client/physics-viewer/tests/rig-joints.json"));
        byte[] Frame(string key)=>Convert.FromBase64String(doc.RootElement.GetProperty(key).GetString());
        var replica=new ChunkReplica();
        Check(replica.Apply(Frame("Full")),"joint full golden");
        Check(replica.Tick==1&&replica.Bodies[1].Position.x==1&&replica.Bodies[2].Position.x==2,"joint full body golden");
        Check(replica.Joints[10].Kind==JointKind.Hinge&&replica.Joints[10].AnchorA.x==.25f&&replica.Joints[11].B==0&&replica.Joints[11].AnchorB.y==5,"joint full relation golden");
        replica.Apply(Frame("Broken"));
        Check(replica.Tick==2&&replica.Bodies[1].Position.x==1.5f&&replica.Joints[10].Broken&&replica.JointChanges.Single().Kind==JointChangeKind.Broken,"joint broken body and relation golden");
        replica.Apply(Frame("Removed"));
        Check(replica.Tick==3&&!replica.Joints.ContainsKey(10)&&replica.JointChanges.Single().Kind==JointChangeKind.Removed,"joint removed golden");
        replica.Apply(Frame("Updated"));
        Check(replica.Tick==4&&replica.Joints[11].AnchorB.y==6&&replica.JointChanges.Single().Kind==JointChangeKind.Updated,"joint updated golden");
        Check(replica.Apply(Frame("Reset")),"joint reset is full");
        Check(replica.Epoch==2&&replica.Tick==1&&replica.Joints.Count==1&&replica.Joints.ContainsKey(12)&&replica.JointChanges.Count==2,"joint new epoch replaces baseline");
        Console.WriteLine("PASS RP4 Go/C# shared golden: Full, Broken with pose, Removed, Updated, Reset epoch");
    }
    public static void Run()
    {
        SharedGolden();
        using var golden=JsonDocument.Parse(File.ReadAllText("client/physics-viewer/tests/packed.json"));
        var bodyFull=Convert.FromBase64String(golden.RootElement.GetProperty("RoomFull").GetString());
        var full=Frame(bodyFull,Section(Array.Empty<ulong>(),Relation(),Relation(11,2,0,1)));
        var replica=new ChunkReplica();replica.Apply(full);
        Check(replica.Joints.Count==2&&replica.JointChanges.All(c=>c.Kind==JointChangeKind.Created),"created relations and world anchor");
        Check(replica.Joints[10].AnchorA.x==.25f&&replica.Joints[11].AnchorB.y==-.5f,"centimeter anchors");
        // Use actual epoch from the body fixture in synthetic deltas.
        byte[] Delta(ulong sequence,byte[] section)
        {
            byte[] frame=EmptyDelta(sequence,sequence);BitConverter.GetBytes(replica.Epoch).CopyTo(frame,28);
            return Frame(frame,section);
        }
        replica.Apply(Delta(2,Array.Empty<byte>()));
        Check(replica.Joints.Count==2&&replica.JointChanges.Count==0,"idle does not repeat relations");
        replica.Apply(Delta(3,Section(Array.Empty<ulong>(),Relation(flags:1))));
        Check(replica.Joints[10].Broken&&replica.JointChanges.Single().Kind==JointChangeKind.Broken,"broken transition");
        replica.Apply(Delta(4,Section(Array.Empty<ulong>(),Relation(10,1,999,1,1))));
        Check(replica.Joints[10].B==999&&replica.JointChanges.Single().Kind==JointChangeKind.Updated,"AOI missing endpoint allowed");
        replica.Apply(Delta(5,Section(new[]{10UL})));
        Check(!replica.Joints.ContainsKey(10)&&replica.JointChanges.Single().Kind==JointChangeKind.Removed,"removed transition");
        var previousJoints=replica.Joints;var previousBodies=replica.Bodies;var previousChanges=replica.JointChanges;
        foreach(var invalid in new[]{
            Section(Array.Empty<ulong>(),Relation(0)),Section(Array.Empty<ulong>(),Relation(a:0)),
            Section(Array.Empty<ulong>(),Relation(a:1,b:1)),Section(Array.Empty<ulong>(),Relation(kind:2)),
            Section(Array.Empty<ulong>(),Relation(flags:2)),Section(Array.Empty<ulong>(),Relation(),Relation()),
            Section(new[]{10UL},Relation()),Section(new[]{0UL}),Section(Array.Empty<ulong>())})
        {
            Reject(()=>replica.Apply(Delta(6,invalid)),"malformed relation");
            Check(replica.Sequence==5&&ReferenceEquals(replica.Joints,previousJoints)&&ReferenceEquals(replica.Bodies,previousBodies)&&ReferenceEquals(replica.JointChanges,previousChanges),"bad frame is atomic");
        }
        // A body full frame is valid, but its joint section is invalid; neither baseline may change.
        Reject(()=>replica.Apply(Frame(bodyFull,Section(new[]{11UL}))),"full removes joint");
        Check(replica.Sequence==5&&ReferenceEquals(replica.Bodies,previousBodies),"valid poses plus bad joints publish nothing");
        var extremes=Relation();
        BitConverter.GetBytes(int.MaxValue).CopyTo(extremes,26);
        BitConverter.GetBytes(int.MinValue).CopyTo(extremes,30);
        BitConverter.GetBytes(5).CopyTo(extremes,34);
        var ranged=new ChunkReplica();ranged.Apply(Frame(bodyFull,Section(Array.Empty<ulong>(),extremes)));
        Check(ranged.Joints[10].AnchorA.x==int.MaxValue/100f&&ranged.Joints[10].AnchorA.y==int.MinValue/100f&&ranged.Joints[10].AnchorA.z==.05f,"all int32 anchors decode with Go float32 division semantics");
        var cut=Delta(6,Section(Array.Empty<ulong>(),Relation()));
        for(int i=0;i<cut.Length;i++) Reject(()=>replica.Apply(cut.Take(i).ToArray()),"truncated joint frame");
        Check(replica.Sequence==5&&ReferenceEquals(replica.Joints,previousJoints),"truncation leaves joints intact");
        var many=Enumerable.Range(1,1024).Select(id=>Relation((ulong)id)).ToArray();
        var bounded=new ChunkReplica();bounded.Apply(Frame(bodyFull,Section(Array.Empty<ulong>(),many)));
        Check(bounded.Joints.Count==1024,"joint table at limit");
        byte[] extra=EmptyDelta(2,2);BitConverter.GetBytes(bounded.Epoch).CopyTo(extra,28);
        Reject(()=>bounded.Apply(Frame(extra,Section(Array.Empty<ulong>(),Relation(1025)))),"joint table over limit");
        Check(bounded.Joints.Count==1024&&bounded.Sequence==1,"limit rejection leaves baseline");
        Reject(()=>new ChunkReplica().Apply(Frame(bodyFull,Section(Array.Empty<ulong>(),many.Concat(new[]{Relation(1025)}).ToArray()))),"joint upsert count over limit");
        var malformedLength=(byte[])full.Clone();BitConverter.GetBytes(uint.MaxValue).CopyTo(malformedLength,20);
        Reject(()=>new ChunkReplica().Apply(malformedLength),"joint length overflow");
        replica.Apply(bodyFull);
        Check(replica.Joints.Count==0&&replica.JointChanges.Single().Kind==JointChangeKind.Removed,"full resets relationship baseline");
        replica.Apply(full);replica.Reset();
        Check(replica.Joints.Count==0&&replica.Bodies.Count==0&&replica.Sequence==0&&replica.JointChanges.Count==0,"reset drops every baseline");
        Reject(()=>replica.Apply(Delta(2,Array.Empty<byte>())),"delta after reconnect without full");
        Console.WriteLine("PASS RP4 joints: created/updated/broken/removed, missing endpoint, atomic rollback, truncation, reconnect reset");
    }
}
