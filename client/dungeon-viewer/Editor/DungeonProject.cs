using System;
using System.IO;
using System.Linq;
using UnityEditor;
using UnityEditor.Build.Reporting;
using UnityEditor.SceneManagement;
using UnityEngine;
using UnityEngine.SceneManagement;
using Roost.DungeonViewer;

public sealed class DungeonFbxImport : AssetPostprocessor
{
    public override uint GetVersion()=>2;
    void OnPreprocessTexture()
    {
        if(!assetPath.StartsWith("Assets/Dungeon/Resources/T_Dragon"))return;
        var t=(TextureImporter)assetImporter;
        if(assetPath.EndsWith("_Normal.png"))t.textureType=TextureImporterType.NormalMap;
        t.alphaIsTransparency=false;
    }
    void OnPreprocessModel()
    {
        if (assetPath != "Assets/Dungeon/Resources/Dragon.fbx" && !(assetPath.StartsWith("Assets/Dungeon/Resources/Motion/") && assetPath.EndsWith(".fbx",StringComparison.OrdinalIgnoreCase))) return;
        var m = (ModelImporter)assetImporter;
        m.globalScale=1; m.useFileScale=true; m.bakeAxisConversion=true;
        m.preserveHierarchy=true; m.optimizeGameObjects=false; m.importAnimation=true;
        // Raw local Transform curves: no humanoid retarget, root motion or Animator clock.
        m.animationType=ModelImporterAnimationType.Legacy; m.animationCompression=ModelImporterAnimationCompression.Off; m.resampleCurves=false;
        m.importCameras=false; m.importLights=false; m.addCollider=false;
    }
}

[InitializeOnLoad]
public static class DungeonProject
{
    const string ScenePath="Assets/Dungeon/Dungeon.unity", Key="Roost.Dungeon.SmokeDeadline";
    static DungeonProject(){ EditorApplication.update+=CheckSmoke; }
    public static void Prepare()
    {
        EditorSceneManager.NewScene(NewSceneSetup.EmptyScene,NewSceneMode.Single);
        new GameObject("Dungeon observer").AddComponent<DungeonView>();
        EditorSceneManager.SaveScene(SceneManager.GetActiveScene(),ScenePath);
        EditorBuildSettings.scenes=new[]{new EditorBuildSettingsScene(ScenePath,true)};
        AssetDatabase.SaveAssets();
        var pkg=Resources.Load<TextAsset>("BattleClip");
        if(pkg!=null) { var rig=DragonRig.Load(); UnityEngine.Object.DestroyImmediate(rig.Root); }
        Debug.Log("DUNGEON_PREPARED Unity="+Application.unityVersion+" asset="+(pkg==null?"MISSING":"verified"));
    }
    static void Enter(){ if(!File.Exists(ScenePath)) Prepare(); EditorSceneManager.OpenScene(ScenePath); EditorApplication.isPlaying=true; }
    public static void Play(){ Enter(); }
    public static void Smoke(){ SessionState.SetString(Key,DateTime.UtcNow.AddSeconds(75).Ticks.ToString()); Enter(); }
    static void CheckSmoke()
    {
        if(!long.TryParse(SessionState.GetString(Key,""),out var stop))return;
        int exit=DateTime.UtcNow.Ticks>=stop?1:-1;
        if(EditorApplication.isPlaying && DungeonView.SmokeCode>=0) exit=DungeonView.SmokeCode;
        if(exit<0)return;
        SessionState.EraseString(Key);
        if(exit==0 && Wire.Arg("-dungeonMode")=="capture")foreach(var shader in Resources.LoadAll<Shader>(""))if(ShaderUtil.ShaderHasError(shader)){Debug.LogError("Capture shader failed: "+shader.name);exit=1;}
        if(exit!=0)Debug.LogError("DUNGEON_SMOKE_FAILED (see previous status / deadline)"); EditorApplication.Exit(exit);
    }
    public static void Build()
    {
        Prepare(); Directory.CreateDirectory("Builds");
        var report=BuildPipeline.BuildPlayer(new BuildPlayerOptions{scenes=new[]{ScenePath},locationPathName="Builds/DungeonViewer.app",target=BuildTarget.StandaloneOSX,options=BuildOptions.None});
        if(report.summary.result!=BuildResult.Succeeded) throw new Exception("Player build: "+report.summary.result);
    }
}
