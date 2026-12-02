using System;
using System.Collections.Generic;
using System.IO;
using Roost.PhysicsViewer;
using UnityEngine;
using NV=System.Numerics.Vector3;
using NQ=System.Numerics.Quaternion;

static class RigTests
{
    static void Check(bool condition,string reason) { if(!condition)throw new Exception(reason); }
    static void Reject(Action action,string reason) { try{action();}catch(InvalidDataException){return;}throw new Exception("accepted: "+reason); }
    static RigBone Bone(ulong id,string path) => new RigBone{BodyID=id,Bone=path,PositionOffset=new float[3],RotationOffset=new float[4]};
    static RigDefinition Definition()=>new RigDefinition{Root=1,Bones=new[]{Bone(2,"Hip/Arm"),Bone(1,"Hip")}};
    static GameObject Model(out Transform hip,out Transform arm)
    {
        var model=new GameObject("model"); hip=new GameObject("Hip").transform;hip.parent=model.transform;
        arm=new GameObject("Arm").transform;arm.parent=hip;
        return model;
    }
    public static void Run()
    {
        Check(LevelBodyRules.IsDynamic(1,0)&&LevelBodyRules.IsDynamic(2,0)&&!LevelBodyRules.IsDynamic(0,0),"default Motion matches Go: capsule/sphere dynamic, box static");
        Check(LevelBodyRules.IsDynamic(0,2)&&!LevelBodyRules.IsDynamic(1,1)&&!LevelBodyRules.IsDynamic(1,3),"explicit dynamic/static/kinematic motion");
        LevelBodyRules.ValidateCapsuleRotation(1,0,true);
        LevelBodyRules.ValidateCapsuleRotation(1,2,true);
        foreach(int shape in new[]{0,2}) Reject(()=>LevelBodyRules.ValidateCapsuleRotation(shape,2,true),"free rotation on non-capsule");
        foreach(int motion in new[]{1,3}) Reject(()=>LevelBodyRules.ValidateCapsuleRotation(1,motion,true),"free rotation on nondynamic capsule");
        var ids=new HashSet<ulong>{1,2};var definition=Definition();
        RigDefinitions.Validate(new[]{definition},ids);
        var model=Model(out var hip,out var arm);
        definition.Bones[0].PositionOffset=new[]{1f,0,0};
        definition.Bones[0].RotationOffset=new[]{0f,1,0,0};
        var binding=new RigBinding(model.transform,definition);
        var samples=new Dictionary<ulong,BodyState>{{1,new BodyState{Id=1,SampleTick=4}},{2,new BodyState{Id=2,SampleTick=1}}};
        // Arm listed first on purpose. Its parent update must not move the already placed child.
        var poses=new Dictionary<ulong,DisplayPose>{{1,new DisplayPose{Position=new NV(10,0,0),Rotation=NQ.Identity}},
            {2,new DisplayPose{Position=new NV(3,0,0),Rotation=NQ.CreateFromAxisAngle(NV.UnitZ,(float)Math.PI/2)}}};
        binding.Apply(samples,poses);
        Check(binding.Visible&&model.activeSelf&&Math.Abs(hip.position.x-10)<.0001f,"root world pose");
        Check(Math.Abs(arm.position.x-3)<.0001f&&Math.Abs(arm.position.y-1)<.0001f,"body-to-bone offset and parent-first world pose");
        var expected=poses[2].Rotation*new NQ(0,1,0,0);
        Check(Math.Abs(Quaternion.Dot(arm.rotation,new Quaternion(expected.X,expected.Y,expected.Z,expected.W)))>.99999f,"rotation offset order");
        samples.Remove(2);binding.Apply(samples,poses);
        Check(!binding.Visible&&!model.activeSelf,"partial rig hidden as a whole");
        samples[2]=new BodyState{Id=2,SampleTick=5};binding.Apply(samples,poses);
        Check(binding.Visible&&model.activeSelf,"whole rig visible again");
        Reject(()=>new RigBinding(new GameObject("empty").transform,definition),"missing prefab bone");
        foreach(string path in new[]{"","/Hip","Hip/","Hip//Arm","Hip/../Arm","Hip/./Arm","Hip\\Arm"," Hip","Hip\n",new string('雪',43)})
        { var invalid=Definition();invalid.Bones[0].Bone=path;Reject(()=>RigDefinitions.Validate(new[]{invalid},ids),"path "+path); }
        var bad=Definition();bad.Bones[0].BodyID=1;Reject(()=>RigDefinitions.Validate(new[]{bad},ids),"duplicate member");
        bad=Definition();bad.Root=3;Reject(()=>RigDefinitions.Validate(new[]{bad},ids),"root not a member");
        bad=Definition();bad.Bones[0].PositionOffset[0]=101;Reject(()=>RigDefinitions.Validate(new[]{bad},ids),"offset limit");
        bad=Definition();bad.Bones[0].RotationOffset[3]=2;Reject(()=>RigDefinitions.Validate(new[]{bad},ids),"nonunit rotation");
        bad=Definition();bad.Bones[0].PositionOffset[0]=float.NaN;Reject(()=>RigDefinitions.Validate(new[]{bad},ids),"nonfinite offset");
        Reject(()=>RigDefinitions.Validate(new[]{Definition(),Definition()},ids),"cross-rig duplicate member");
        // 服务器（Go）按 float64 累加模长平方，容差 1e-4。查看器必须接受服务器能发布的同一个值，
        // 否则容差边界附近的关卡在 Go 侧发布成功、在客户端加载失败。
        var edge=Definition();edge.Bones[0].RotationOffset=new[]{0.1f,0f,0f,0.995037675f};
        RigDefinitions.Validate(new[]{edge},ids);
        Console.WriteLine("PASS rig binding: offsets, parent-before-child, whole-group visibility, unchanged member, malformed metadata");
    }
}
