using System;
using System.Collections.Generic;
using System.IO;
using UnityEngine;

namespace Roost.PhysicsViewer
{
    public sealed partial class CrowdViewer
    {
        RigDefinition[] rigDefinitions=Array.Empty<RigDefinition>();
        readonly Dictionary<ulong,RigBinding> rigBindings=new Dictionary<ulong,RigBinding>();
        readonly Dictionary<ulong,DisplayPose> displayedPoses=new Dictionary<ulong,DisplayPose>();
        readonly Dictionary<ulong,ulong> rigSampleTicks=new Dictionary<ulong,ulong>();
        readonly HashSet<ulong> hiddenRigBodies=new HashSet<ulong>();
        public bool ShowJoints=true;
        public IReadOnlyDictionary<ulong,JointRelation> Joints => replica.Joints;
        public IEnumerable<ulong> RigRoots { get { foreach(var rig in rigDefinitions) yield return rig.Root; } }
        // 两个事件均在主线程执行；LevelReady 后可实例化 SkinnedMesh prefab 并调用 BindRig。
        public event Action LevelReady;
        public event Action<JointChange> JointChanged;

        public RigBinding BindRig(ulong root,Transform modelRoot)
        {
            var definition=Array.Find(rigDefinitions,rig=>rig.Root==root);
            if(definition==null) throw new InvalidDataException("Unknown rig root");
            var binding=new RigBinding(modelRoot,definition);
            rigBindings[root]=binding;
            return binding;
        }
        public void UnbindRig(ulong root) => rigBindings.Remove(root);
        bool IsMultiBodyRig(ulong bodyID) => Array.Exists(rigDefinitions,rig=>rig.Bones.Length>1 && Array.Exists(rig.Bones,bone=>bone.BodyID==bodyID));
        ulong RigSampleTick(BodyState body) => rigSampleTicks.TryGetValue(body.Id,out var tick)?tick:body.SampleTick;
        void RefreshRigSamples()
        {
            rigSampleTicks.Clear(); hiddenRigBodies.Clear();
            foreach(var rig in rigDefinitions)
            {
                ulong tick=0; bool visible=true;
                foreach(var bone in rig.Bones)
                {
                    if(replica.Bodies.TryGetValue(bone.BodyID,out var state)) tick=Math.Max(tick,state.SampleTick);
                    else visible=false;
                }
                foreach(var bone in rig.Bones)
                    if(visible) rigSampleTicks[bone.BodyID]=tick;
                    else hiddenRigBodies.Add(bone.BodyID);
            }
        }
        void PublishJointChanges()
        {
            foreach(var change in replica.JointChanges) JointChanged?.Invoke(change);
        }
        void UpdateRigPresentation()
        {
            displayedPoses.Clear();
            foreach(var pair in replica.Bodies)
            {
                if(hiddenRigBodies.Contains(pair.Key)) continue;
                var body=bodies[pair.Key];
                displayedPoses[pair.Key]=new DisplayPose{Position=N(body.position),
                    Rotation=new System.Numerics.Quaternion(body.rotation.x,body.rotation.y,body.rotation.z,body.rotation.w)};
            }
            foreach(var binding in rigBindings.Values) binding.Apply(replica.Bodies,displayedPoses);
            if(!ShowJoints) return;
            foreach(var joint in replica.Joints.Values)
            {
                if(!TryJointAnchor(joint.A,joint.AnchorA,out var a) || !TryJointAnchor(joint.B,joint.AnchorB,out var b)) continue;
                // Broken 保留成红色关系线，便于区分断裂与被删除；该线不产生碰撞或约束。
                Debug.DrawLine(a,b,joint.Broken?Color.red:Color.green);
            }
        }
        bool TryJointAnchor(ulong id,Vector3 local,out Vector3 world)
        {
            world=local;
            if(id==0) return true;
            if(!bodies.TryGetValue(id,out var body) || (!staticBodies.Contains(id) && !replica.Bodies.ContainsKey(id))) return false;
            world=body.position+body.rotation*local;
            return true;
        }
    }
}
