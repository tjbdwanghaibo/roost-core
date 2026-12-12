#if UNITY_EDITOR
using System;
using System.Collections.Generic;
using System.Globalization;
using System.IO;
using System.Text;
using UnityEditor;
using UnityEditor.SceneManagement;
using UnityEngine;
using UnityEngine.AI;
using UnityEngine.SceneManagement;

namespace Roost.Navigation.EditorTools
{
    /// <summary>Explicit authoring contract, not a reverse engineering of a baked NavMeshSurface.
    /// Each exact GameObject supplies one source in the chosen mode; never descend, collect by bounds,
    /// or silently switch modes. The allow-list (including omissions) is authoritative. No global
    /// modifier volumes, links, layer masks, surface overrides, or inferred navigation areas.
    /// Saved GameObject IDs identify sources across transform/geometry edits, not across deletion.
    /// Coordinates stay Unity world XYZ; a right-hand cross on a front-facing floor points up.</summary>
    public static class RoostNavSources
    {
        public enum SourceMode { RenderMeshes, PhysicsColliders }

        public sealed class Input
        {
            public readonly GameObject Object;
            public readonly string Id;
            public readonly int? Area;
            // No override: use the object's legacy Navigation area (normally Walkable = 0).
            public Input(GameObject obj, string id = null, int? area = null) { Object = obj; Id = id; Area = area; }
        }

        [Serializable] sealed class Part { public string id; public int area; public Vector3[] vertices; public int[] indices; }
        [Serializable] sealed class SourceFile
        {
            public string format = "roost.navsource";
            public int version = 1, agentTypeId;
            public Vector3 boundsMin, boundsMax;
            public float cellSize, cellHeight;
            public int tileSize;
            public float agentRadius, agentHeight, agentClimb, agentSlope;
            public float[] areaCosts;
            public Part[] objects;
        }

        internal const string Contract = "Exact selected scene objects only, no children. Render mode reads MeshFilter + MeshRenderer; collider mode reads one BoxCollider or non-convex MeshCollider per object. The other mode is intentionally excluded. Not a NavMeshSurface replay: no scene-wide volumes, links, masks or surface settings. Omit excluded objects explicitly; review volumes separately. Legacy object areas and all active Unity area costs are exported. Fixed world bounds require one cell of padding; never move sources outside the map.";
        [MenuItem("Tools/Roost/Export selected build geometry...")]
        static void Open() => EditorWindow.GetWindow<RoostNavSourcesWindow>(true, "Export build geometry");

        static Exception Error(string message) => new InvalidOperationException("Roost build geometry: " + message);
        static bool Finite(float v) => !float.IsNaN(v) && !float.IsInfinity(v);
        static bool Finite(Vector3 v) => Finite(v.x) && Finite(v.y) && Finite(v.z);
        static void Require(bool ok, string message) { if (!ok) throw Error(message); }
        static readonly CultureInfo Invariant = CultureInfo.InvariantCulture;

        // All aliases are caller-provided persistent keys, never instance IDs or name guesses.
        public static string SceneId(GameObject go)
        {
            Require(go != null && go.scene.IsValid() && go.scene.isLoaded && !string.IsNullOrEmpty(go.scene.path) && !EditorUtility.IsPersistent(go), "choose an object in a saved scene");
            Require(PrefabStageUtility.GetPrefabStage(go) == null && !EditorSceneManager.IsPreviewSceneObject(go), "prefab/preview stage is not a saved scene instance");
            var id = GlobalObjectId.GetGlobalObjectIdSlow(go);
            Require(id.targetObjectId != 0 && GlobalObjectId.GlobalObjectIdentifierToObjectSlow(id) == go, "save the scene to obtain a persistent ID for " + go.name);
            return id.ToString();
        }

        internal static List<Input> CurrentSelection()
        {
            var result = new List<Input>();
            foreach (var obj in Selection.objects)
            {
                Require(obj is GameObject, "select scene GameObjects only, not components or assets");
                var go = (GameObject)obj;
                SceneId(go);
                result.Add(new Input(go));
            }
            Require(result.Count > 0, "select each source explicitly; selecting only a parent does not include children");
            return result;
        }

        // AI Navigation package components are optional. Inspect type names only on the selected
        // object / ancestry: no dependency on AI Navigation, physics2d, or terrain assemblies.
        static void RejectUnsupported(GameObject go, SourceMode mode)
        {
            Require(go.activeInHierarchy, go.name + " is inactive; omit deliberately excluded sources");
            for (var tr = go.transform; tr != null; tr = tr.parent)
                foreach (var c in tr.GetComponents<Component>())
                {
                    Require(c != null, tr.name + " has a missing component; cannot determine source semantics");
                    for (var t = c.GetType(); t != null && t != typeof(Component); t = t.BaseType)
                    {
                        string n = t.FullName;
                        // Conservative on declarations, including disabled components. Do not silently
                        // reintroduce an ignored source or flatten an area override to Walkable.
                        if (n == "Unity.AI.Navigation.NavMeshModifier" || n == "Unity.AI.Navigation.NavMeshModifierVolume" ||
                            n == "UnityEngine.AI.NavMeshObstacle" || n == "UnityEngine.AI.NavMeshAgent" ||
                            n == "Unity.AI.Navigation.NavMeshLink" || n == "UnityEngine.AI.OffMeshLink" ||
                            (mode == SourceMode.RenderMeshes && n == "UnityEngine.LODGroup"))
                            throw Error(go.name + " has unsupported navigation/LOD semantics on " + tr.name + ": " + n);
                        if (tr != go.transform) continue;
                        if (n == "UnityEngine.Terrain" || n == "UnityEngine.TerrainCollider" || n == "Unity.AI.Navigation.NavMeshSurface" ||
                            (mode == SourceMode.PhysicsColliders && n == "UnityEngine.Collider2D"))
                            throw Error(go.name + " has unsupported source type " + n);
                    }
                }
        }

        static void MeshGeometry(Mesh mesh, string name, out Vector3[] vertices, out int[] indices)
        {
            Require(mesh != null && mesh.isReadable, name + " needs a readable shared Mesh asset (Read/Write enabled)");
            vertices = mesh.vertices;
            var all = new List<int>();
            for (int i = 0; i < mesh.subMeshCount; ++i)
            {
                Require(mesh.GetTopology(i) == MeshTopology.Triangles, name + " has a non-triangle submesh");
                all.AddRange(mesh.GetTriangles(i, true)); // include submesh baseVertex
            }
            indices = all.ToArray();
        }

        // Eight shared corners and twelve outward triangles, not just the upward walkable face.
        static readonly int[] BoxFaces = { 0,2,3, 0,3,1, 4,5,7, 4,7,6, 0,4,6, 0,6,2, 1,3,7, 1,7,5, 0,1,5, 0,5,4, 2,6,7, 2,7,3 };
        static void LocalGeometry(GameObject go, SourceMode mode, out Vector3[] v, out int[] ix)
        {
            if (mode == SourceMode.RenderMeshes)
            {
                var filters = go.GetComponents<MeshFilter>();
                var renderers = go.GetComponents<Renderer>();
                Require(filters.Length == 1 && renderers.Length == 1 && renderers[0] is MeshRenderer && renderers[0].enabled && !renderers[0].isPartOfStaticBatch,
                    go.name + " needs exactly one enabled, unbatched MeshRenderer with one MeshFilter");
                MeshGeometry(filters[0].sharedMesh, go.name, out v, out ix);
                return;
            }
            Require(mode == SourceMode.PhysicsColliders, "unknown source mode");
#if ENABLE_PHYSICS
            var colliders = go.GetComponents<Collider>();
            Require(colliders.Length == 1 && colliders[0].enabled && !colliders[0].isTrigger, go.name + " needs one enabled non-trigger 3D collider; split compounds explicitly");
            if (colliders[0] is MeshCollider mc)
            {
                Require(!mc.convex, go.name + " has a convex MeshCollider; its cooked hull cannot be reconstructed from sharedMesh");
                MeshGeometry(mc.sharedMesh, go.name, out v, out ix);
                return;
            }
            if (colliders[0] is BoxCollider box)
            {
                var size = box.size;
                Require(Finite(size) && size.x > 0 && size.y > 0 && size.z > 0 && Finite(box.center), go.name + " has an invalid BoxCollider size/center");
                // A sheared transform maps corners into a parallelepiped, not a Unity box collider.
                var m = go.transform.localToWorldMatrix;
                var a = ((Vector3)m.GetColumn(0)).normalized; var b = ((Vector3)m.GetColumn(1)).normalized; var c = ((Vector3)m.GetColumn(2)).normalized;
                Require(Mathf.Abs(Vector3.Dot(a,b)) < 1e-5f && Mathf.Abs(Vector3.Dot(a,c)) < 1e-5f && Mathf.Abs(Vector3.Dot(b,c)) < 1e-5f, go.name + " has a sheared box; use an explicit triangle mesh instead");
                v = new Vector3[8];
                for (int j = 0; j < 8; ++j) v[j] = box.center + Vector3.Scale(size, new Vector3((j & 1) - .5f, ((j >> 1) & 1) - .5f, ((j >> 2) & 1) - .5f));
                ix = (int[])BoxFaces.Clone();
                return;
            }
            throw Error(go.name + " uses unsupported collider " + colliders[0].GetType().Name);
#else
            throw Error("PhysicsColliders mode needs the project's built-in 3D physics module enabled; use RenderMeshes otherwise");
#endif
        }

        static Part ReadPart(GameObject go, string id, int area, SourceMode mode, SourceFile map)
        {
            RejectUnsupported(go, mode);
            LocalGeometry(go, mode, out var v, out var ix);
            Require(v.Length >= 3 && ix.Length >= 3 && ix.Length % 3 == 0, go.name + " has empty or incomplete triangles");
            var m = go.transform.localToWorldMatrix;
            var determinant = m.determinant;
            Require(Finite(determinant) && determinant != 0, go.name + " has a singular or non-finite transform");
            var pad = new Vector3(map.cellSize, map.cellHeight, map.cellSize);
            for (int j = 0; j < v.Length; ++j)
            {
                v[j] = m.MultiplyPoint3x4(v[j]);
                if (!Finite(v[j])) throw Error(go.name + " contains a non-finite world vertex");
                for (int k = 0; k < 3; ++k)
                    if (v[j][k] < (double)map.boundsMin[k] + pad[k] || v[j][k] > (double)map.boundsMax[k] - pad[k])
                        throw Error(go.name + " is outside the fixed, one-cell-padded world bounds; choose bounds for the entire revision series");
            }
            for (int j = 0; j < ix.Length; j += 3)
            {
                for (int k = 0; k < 3; ++k)
                    if ((uint)ix[j+k] >= (uint)v.Length) throw Error(go.name + " has an out-of-range triangle index");
                // Mirroring flips winding. Preserve authored front faces, including ceilings and slopes.
                if (determinant < 0) { int tmp = ix[j+1]; ix[j+1] = ix[j+2]; ix[j+2] = tmp; }
                var normal = Vector3.Cross(v[ix[j+1]] - v[ix[j]], v[ix[j+2]] - v[ix[j]]);
                if (!Finite(normal) || (normal.x == 0 && normal.y == 0 && normal.z == 0)) throw Error(go.name + " contains a degenerate world triangle");
            }
            return new Part { id = id, area = area, vertices = v, indices = ix };
        }

        public static void Export(string path, int agentTypeId, SourceMode mode, Vector3 boundsMin, Vector3 boundsMax,
            IReadOnlyList<Input> inputs, float? cellSize = null, float? cellHeight = null, int? tileSize = null)
        {
            Require(!string.IsNullOrWhiteSpace(path) && Path.IsPathRooted(path), "output must be an absolute new file path");
            path = Path.GetFullPath(path);
            string dir = Path.GetDirectoryName(path);
            Require(Directory.Exists(dir) && !Directory.Exists(path) && !File.Exists(path), "output directory must exist and destination must be new: " + path);
            Require(inputs != null && inputs.Count > 0, "explicit source list must not be empty");
            bool known = false;
            for (int i = 0; i < NavMesh.GetSettingsCount(); ++i) known |= NavMesh.GetSettingsByIndex(i).agentTypeID == agentTypeId;
            Require(known, "unknown agent type " + agentTypeId);
            var s = NavMesh.GetSettingsByID(agentTypeId);
            Require(Finite(s.agentHeight) && s.agentHeight > 0 && Finite(s.agentRadius) && s.agentRadius > 0 && Finite(s.agentClimb) && s.agentClimb >= 0 && s.agentClimb < s.agentHeight && Finite(s.agentSlope) && s.agentSlope >= 0 && s.agentSlope < 90, "invalid agent dimensions, step (must be below height) or slope");
            // Explicit overrides > project agent build overrides > conventional 3 voxels/radius,
            // 256 horizontal cells/tile. Unity does not expose separate vertical resolution here;
            // cellHeight is our rebaker setting (half cellSize by default), not recovered Unity data.
            float cs = cellSize ?? (s.overrideVoxelSize ? s.voxelSize : s.agentRadius / 3f);
            float ch = cellHeight ?? cs * .5f;
            int ts = tileSize ?? (s.overrideTileSize ? s.tileSize : 256);
            Require(Finite(cs) && cs > 0 && Finite(ch) && ch > 0 && ts > 0, "invalid voxel or tile dimensions");
            Require(Finite(boundsMin) && Finite(boundsMax) && boundsMin.x < boundsMax.x && boundsMin.y < boundsMax.y && boundsMin.z < boundsMax.z, "bounds must be finite, ordered world-space min/max");
            var map = new SourceFile { agentTypeId = agentTypeId, boundsMin = boundsMin, boundsMax = boundsMax, cellSize = cs, cellHeight = ch, tileSize = ts,
                agentRadius = s.agentRadius, agentHeight = s.agentHeight, agentClimb = s.agentClimb, agentSlope = s.agentSlope, areaCosts = new float[32], objects = new Part[inputs.Count] };
            for (int i = 0; i < 32; ++i)
            {
                map.areaCosts[i] = NavMesh.GetAreaCost(i);
                Require(Finite(map.areaCosts[i]) && map.areaCosts[i] >= 1, "invalid Unity area cost at index " + i);
            }
            var sources = new HashSet<string>(StringComparer.Ordinal); var ids = new HashSet<string>(StringComparer.Ordinal);
            for (int i = 0; i < inputs.Count; ++i)
            {
                var item = inputs[i];
                Require(item != null, "null entry in source list");
                var go = item.Object;
                string global = SceneId(go), id = item.Id ?? global;
                Require(sources.Add(global), "same GameObject listed more than once: " + go.name);
                Require(!string.IsNullOrWhiteSpace(id) && ids.Add(id), "empty or duplicate source ID " + id);
                int area = item.Area ?? GameObjectUtility.GetNavMeshArea(go);
                Require(area >= 0 && area < 32, go.name + " has area outside [0,31]");
                map.objects[i] = ReadPart(go, id, area, mode, map); // area 1 remains solid source geometry
            }
            Array.Sort(map.objects, (a,b) => string.CompareOrdinal(a.id, b.id));
            string tmp = Path.Combine(dir, ".roost-source-" + Guid.NewGuid().ToString("N") + ".tmp");
            using (var stream = new FileStream(tmp, FileMode.CreateNew, FileAccess.Write, FileShare.None))
            {
                try { using (var w = new StreamWriter(stream, new UTF8Encoding(false), 8192, true)) w.WriteLine(JsonUtility.ToJson(map)); }
                catch { stream.Close(); File.Delete(tmp); throw; }
            }
            try { File.Move(tmp, path); } finally { if (File.Exists(tmp)) File.Delete(tmp); }
        }

        static string Env(string key) => Environment.GetEnvironmentVariable("ROOST_NAV_" + key);
        static int Int(string s) => int.Parse(s, NumberStyles.AllowLeadingSign, Invariant);
        static float Number(string s) => float.Parse(s, NumberStyles.Float, Invariant);
        static Vector3 Vec(string key)
        {
            var a = (Env(key) ?? "").Split(',');
            Require(a.Length == 3, "ROOST_NAV_" + key + " must be x,y,z");
            return new Vector3(Number(a[0]), Number(a[1]), Number(a[2]));
        }
        // ROOST_NAV_SOURCE_LIST = absolute UTF-8 TSV path. One exact scene GlobalObjectId per row;
        // optional second column = area [0,31], optional third = unique stable alias. No recursive
        // selectors; copy IDs with the export window. Blank area = legacy object area (default 0).
        public static void ExportScene()
        {
            Require(Application.isBatchMode, "ExportScene opens a saved scene and is batch-only");
            string scenePath = Env("SCENE"), listPath = Env("SOURCE_LIST"), mode = Env("SOURCE_MODE");
            Require(scenePath != null && scenePath.StartsWith("Assets/", StringComparison.Ordinal) && AssetDatabase.LoadAssetAtPath<SceneAsset>(scenePath) != null, "ROOST_NAV_SCENE must name a saved scene asset under Assets/");
            Require(!string.IsNullOrEmpty(listPath) && Path.IsPathRooted(listPath) && File.Exists(listPath), "ROOST_NAV_SOURCE_LIST must name an existing absolute TSV path");
            Require(mode == "meshes" || mode == "colliders", "ROOST_NAV_SOURCE_MODE must be meshes or colliders");
            for (int i = 0; i < SceneManager.sceneCount; i++) Require(!SceneManager.GetSceneAt(i).isDirty, "refusing to discard dirty scene");
            var scene = EditorSceneManager.OpenScene(scenePath, OpenSceneMode.Single);
            var guid = AssetDatabase.AssetPathToGUID(scenePath);
            var inputs = new List<Input>(); int row = 0;
            foreach (string line in File.ReadLines(listPath))
            {
                row++;
                var col = line.Split('\t');
                if (col.Length > 3 || !GlobalObjectId.TryParse(col[0], out var global)) throw Error("invalid source-list row " + row);
                Require(global.ToString() == col[0] && global.assetGUID.ToString() == guid, "source ID not in requested scene at row " + row);
                var go = GlobalObjectId.GlobalObjectIdentifierToObjectSlow(global) as GameObject;
                Require(go != null && go.scene == scene, "missing selected GameObject at row " + row);
                inputs.Add(new Input(go, col.Length == 3 ? col[2] : null, col.Length > 1 && col[1] != "" ? Int(col[1]) : (int?)null));
            }
            Export(Env("OUT"), Int(Env("AGENT") ?? "0"), mode == "meshes" ? SourceMode.RenderMeshes : SourceMode.PhysicsColliders,
                Vec("BOUNDS_MIN"), Vec("BOUNDS_MAX"), inputs, Env("CELL_SIZE") is string cs ? Number(cs) : (float?)null,
                Env("CELL_HEIGHT") is string ch ? Number(ch) : (float?)null, Env("TILE_SIZE") is string ts ? Int(ts) : (int?)null);
            Debug.Log("ROOST_NAV_SOURCE_EXPORTED " + Env("OUT"));
        }
    }

    internal sealed class RoostNavSourcesWindow : EditorWindow
    {
        int agent;
        RoostNavSources.SourceMode mode;
        Vector3 min = new Vector3(-32,-8,-32), max = new Vector3(32,16,32);
        bool customGrid; float cs = .125f, ch = .0625f; int ts = 64;
        void OnGUI()
        {
            int n = NavMesh.GetSettingsCount();
            if (n == 0) { EditorGUILayout.HelpBox("No configured Navigation agents.", MessageType.Error); return; }
            var names = new string[n]; var ids = new int[n];
            for (int i = 0; i < n; ++i) { ids[i] = NavMesh.GetSettingsByIndex(i).agentTypeID; names[i] = NavMesh.GetSettingsNameFromID(ids[i]) + " (" + ids[i] + ")"; }
            agent = EditorGUILayout.Popup("Agent type", Mathf.Clamp(agent,0,n-1), names);
            mode = (RoostNavSources.SourceMode)EditorGUILayout.EnumPopup("Selected geometry", mode);
            EditorGUILayout.HelpBox(RoostNavSources.Contract, MessageType.Info);
            min = EditorGUILayout.Vector3Field("Fixed world minimum", min); max = EditorGUILayout.Vector3Field("Fixed world maximum", max);
            customGrid = EditorGUILayout.Toggle("Override voxel / tile sizes", customGrid);
            if (customGrid) { cs = EditorGUILayout.FloatField("XZ cell size (m)", cs); ch = EditorGUILayout.FloatField("Y cell height (m)", ch); ts = EditorGUILayout.IntField("Tile width (cells)", ts); }
            try
            {
                if (GUILayout.Button("Copy selected GameObject IDs for batch list"))
                    EditorGUIUtility.systemCopyBuffer = string.Join("\n", RoostNavSources.CurrentSelection().ConvertAll(x => RoostNavSources.SceneId(x.Object)));
                if (!GUILayout.Button("Export selected sources to a new JSON file...")) return;
                var selected = RoostNavSources.CurrentSelection();
                var path = EditorUtility.SaveFilePanel("New navigation build source", "", "level.navsource", "json");
                if (string.IsNullOrEmpty(path)) return;
                RoostNavSources.Export(path, ids[agent], mode, min, max, selected, customGrid ? cs : (float?)null, customGrid ? ch : (float?)null, customGrid ? ts : (int?)null);
                Debug.Log("ROOST_NAV_SOURCE_EXPORTED " + path);
            }
            catch (Exception e) { Debug.LogException(e); EditorUtility.DisplayDialog("Build geometry not exported", e.Message, "OK"); }
        }
    }
}
#endif
