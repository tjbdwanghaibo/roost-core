using System;
using System.Collections.Generic;
using System.IO;
using System.Text;
using UnityEngine;

namespace Roost.PhysicsViewer
{
    [Serializable] public sealed class RigDefinition
    {
        public ulong Root;
        public RigBone[] Bones;
    }
    [Serializable] public sealed class RigBone
    {
        public ulong BodyID;
        // 相对于模型根 Transform 的路径；只在绑定时解析一次。
        public string Bone;
        public float[] PositionOffset, RotationOffset;
    }

    public static class RigDefinitions
    {
        public const int MaxBones = 32;
        // 固定内容也需要校验，不能让不完整分组或重复映射悄悄变成不同客户端的表现差异。
        public static void Validate(RigDefinition[] rigs, ISet<ulong> bodyIDs)
        {
            if(rigs==null) return;
            if(rigs.Length>bodyIDs.Count) throw new InvalidDataException("Rig count");
            var assigned=new HashSet<ulong>();
            foreach(var rig in rigs)
            {
                if(rig==null || rig.Root==0 || rig.Root>=(1UL<<63) || rig.Bones==null || rig.Bones.Length==0 || rig.Bones.Length>MaxBones)
                    throw new InvalidDataException("Rig definition");
                bool root=false; var paths=new HashSet<string>(StringComparer.Ordinal);
                foreach(var bone in rig.Bones)
                {
                    if(bone==null || bone.BodyID==0 || bone.BodyID>=(1UL<<63) || !bodyIDs.Contains(bone.BodyID) || !assigned.Add(bone.BodyID) || !ValidPath(bone.Bone) || !paths.Add(bone.Bone))
                        throw new InvalidDataException("Rig bone mapping");
                    ValidateVector(bone.PositionOffset,3,100); ValidateVector(bone.RotationOffset,4,2);
                    // 和服务器 gameplay/physics 的 unitOrZero 同一算法：全零表示单位旋转，否则按 double 累加模长平方，
                    // 容差 1e-4。用 float 累加会把服务器已发布的边界值算出界。
                    bool zero=true; double norm=0;
                    foreach(float v in bone.RotationOffset){ zero&=v==0; norm+=(double)v*v; }
                    if(!zero && Math.Abs(norm-1)>1e-4) throw new InvalidDataException("Rig rotation offset");
                    root|=bone.BodyID==rig.Root;
                }
                if(!root) throw new InvalidDataException("Rig root is not a member");
            }
        }
        static bool ValidPath(string value)
        {
            if(string.IsNullOrEmpty(value) || Encoding.UTF8.GetByteCount(value)>128) return false;
            foreach(char c in value) if(char.IsControl(c)) return false;
            foreach(string part in value.Split('/')) if(part.Length==0 || part=="." || part==".." || part.Trim()!=part || part.IndexOf('\\')>=0) return false;
            return true;
        }
        static void ValidateVector(float[] value,int count,float limit)
        {
            if(value==null || value.Length!=count) throw new InvalidDataException("Rig offset size");
            foreach(float v in value) if(float.IsNaN(v) || float.IsInfinity(v) || Math.Abs(v)>limit) throw new InvalidDataException("Rig offset number");
        }
    }

    // 服务器刚体姿态 -> 模型骨骼；不创建 Rigidbody / Joint，不驱动客户端物理。
    // Animator 应关闭对这些骨骼的写入，或在其求值后调用 Apply。调用和 Transform 访问都留在 Unity 主线程。
    public sealed class RigBinding
    {
        sealed class Entry
        {
            internal ulong BodyID;
            internal Transform Bone;
            internal Vector3 PositionOffset;
            internal Quaternion RotationOffset;
            internal int Depth;
            internal Vector3 Position;
            internal Quaternion Rotation;
        }
        readonly Transform model;
        readonly Entry[] entries;
        public ulong Root { get; }
        public bool Visible { get; private set; }

        public RigBinding(Transform modelRoot,RigDefinition definition)
        {
            if(modelRoot==null || definition==null) throw new ArgumentNullException();
            var ids=new HashSet<ulong>();
            if(definition.Bones!=null) foreach(var bone in definition.Bones) if(bone!=null) ids.Add(bone.BodyID);
            RigDefinitions.Validate(new[]{definition},ids);
            model=modelRoot; Root=definition.Root;
            entries=new Entry[definition.Bones.Length];
            for(int i=0;i<entries.Length;i++)
            {
                var mapping=definition.Bones[i];
                Transform bone=modelRoot.Find(mapping.Bone);
                if(bone==null) throw new InvalidDataException("Rig bone not found: "+mapping.Bone);
                int depth=0; for(var parent=bone.parent;parent!=null;parent=parent.parent) depth++;
                var r=mapping.RotationOffset;
                var rotation=new Quaternion(r[0],r[1],r[2],r[3]);
                if(Quaternion.Dot(rotation,rotation)==0) rotation=Quaternion.identity;
                var p=mapping.PositionOffset;
                entries[i]=new Entry{BodyID=mapping.BodyID,Bone=bone,Depth=depth,
                    PositionOffset=new Vector3(p[0],p[1],p[2]),RotationOffset=rotation};
            }
            Array.Sort(entries,(a,b)=>a.Depth.CompareTo(b.Depth));
        }

        public void Apply(IReadOnlyDictionary<ulong,BodyState> samples,IReadOnlyDictionary<ulong,DisplayPose> poses)
        {
            for(int i=0;i<entries.Length;i++)
            {
                var entry=entries[i];
                if(!samples.TryGetValue(entry.BodyID,out var state) || !poses.TryGetValue(entry.BodyID,out var pose))
                { SetVisible(false); return; }
                var p=pose.Position; var r=pose.Rotation;
                var rotation=new Quaternion(r.X,r.Y,r.Z,r.W);
                entry.Position=new Vector3(p.X,p.Y,p.Z)+rotation*entry.PositionOffset;
                entry.Rotation=rotation*entry.RotationOffset;
            }
            // 全组数据准备好再改 Transform；父先子后，否则父节点会再次移动已写好的子骨骼。
            SetVisible(true);
            foreach(var entry in entries) entry.Bone.SetPositionAndRotation(entry.Position,entry.Rotation);
        }
        void SetVisible(bool value)
        {
            Visible=value;
            if(model.gameObject.activeSelf!=value) model.gameObject.SetActive(value);
        }
    }
}
