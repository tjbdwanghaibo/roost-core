#if UNITY_EDITOR
using System;
using System.Globalization;
using System.IO;
using UnityEditor;
using UnityEditor.SceneManagement;
using UnityEngine;
using UnityEngine.SceneManagement;

namespace Roost.Navigation.EditorTools
{
    /// <summary>CI entry point: export a saved scene's already-baked, registered surfaces. Does not rebake or save the scene.</summary>
    public static class RoostNavBatch
    {
        public static void ExportScene()
        {
            if (!Application.isBatchMode) throw new InvalidOperationException("Use the menu in interactive work; this entry opens a scene in a separate batch Editor.");
            var scene = Environment.GetEnvironmentVariable("ROOST_NAV_SCENE") ?? "";
            var output = Environment.GetEnvironmentVariable("ROOST_NAV_OUT") ?? "";
            var agent = Environment.GetEnvironmentVariable("ROOST_NAV_AGENT") ?? "0";
            if (!scene.StartsWith("Assets/", StringComparison.Ordinal) || !scene.EndsWith(".unity", StringComparison.OrdinalIgnoreCase) || AssetDatabase.LoadAssetAtPath<SceneAsset>(scene) == null)
                throw new ArgumentException("ROOST_NAV_SCENE must name an existing project asset: Assets/.../Level.unity");
            if (!Path.IsPathRooted(output)) throw new ArgumentException("ROOST_NAV_OUT must be an absolute new file path; its directory must exist.");
            if (!int.TryParse(agent, NumberStyles.AllowLeadingSign, CultureInfo.InvariantCulture, out int id)) throw new ArgumentException("ROOST_NAV_AGENT must be an integer agentTypeId.");
            for (int i = 0; i < SceneManager.sceneCount; i++) if (SceneManager.GetSceneAt(i).isDirty) throw new InvalidOperationException("Dirty scene is already open; refusing to discard changes.");
            var opened = EditorSceneManager.OpenScene(scene, OpenSceneMode.Single);
            if (!opened.isLoaded || opened.path != scene) throw new InvalidOperationException("Could not load the requested scene.");
            RoostNavExport.Export(output, id);
            Debug.Log("ROOST_NAV_EXPORTED " + output);
        }
    }
}
#endif
