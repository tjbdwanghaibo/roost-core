using System;
using System.Collections.Generic;
using System.Linq;
using UnityEngine;
using Object = UnityEngine.Object;

namespace Roost.DungeonViewer
{
    // Rendering/display calibration only. No colliders, integration, attack tests or damage authority.
    public sealed class DragonRig
    {
        public GameObject Root { get; private set; }

        GameObject model;
        AnimationClip clip;
        Package pkg;
        SourceHashes hashes;
        public string Clip => pkg.clip;
        public string Hash => pkg.sourceSHA256;
        public string PackageHash { get; private set; }
        public int CalibratedFrames => pkg.frames.Length;

        public float MaxBindError, MaxAxisError, LastEndpointError, MaxLocalLengthChange, LastDisplacement;
        class Drive
        {
            public Transform t;
            public int index, a = -1, b = -1;
            public float u;
            public Vector3 p, to, local;
            public Quaternion q, rot;
        }

        Transform[] bones;
        Quaternion[] bias;
        readonly Dictionary<string, int> parts = new Dictionary<string, int>();
        Drive[] drives;
        Vector3[] baseP, desiredP;
        Quaternion[] baseQ, desiredQ;
        bool[] present;
        public static DragonRig Load()
        {
            var r = new DragonRig();
            try
            {
                r.Initialize();
                return r;
            }
            catch
            {
                if (r.Root != null)
                    Object.DestroyImmediate(r.Root);
                throw;
            }
        }

        void Initialize()
        {
            var json = Resources.Load<TextAsset>("BattleClip");
            var h = Resources.Load<TextAsset>("SourceHashes");
            var prefab = Resources.Load<GameObject>("Dragon");
            Wire.Need(prefab && h && json, "Missing Dragon.fbx / battle package / source binding; no substitute model");
            using (var sha = System.Security.Cryptography.SHA256.Create())
                PackageHash = BitConverter.ToString(sha.ComputeHash(json.bytes)).Replace("-", "").ToLowerInvariant();
            pkg = JsonUtility.FromJson<Package>(json.text);
            hashes = JsonUtility.FromJson<SourceHashes>(h.text);
            Wire.Need(pkg.version == 1 && pkg.frames.Length >= 2 && hashes.source == Hash, "Wrong animation FBX/package");
            var clips = Resources.LoadAll<AnimationClip>(hashes.motionPath).Where(c => !c.name.StartsWith("__preview__")).ToArray();
            clip = clips.SingleOrDefault(c => c.name == hashes.unityClip);
            Wire.Need(clip != null, "Explicit clip alias '" + hashes.unityClip + "' absent at " + hashes.motionPath + "; imported clips: " + string.Join(",", clips.Select(c => c.name)));
            Wire.Need(Mathf.Abs(clip.length - pkg.frames.Last().t) < .001f, "Wrong clip duration: " + clip.length + " vs " + pkg.frames.Last().t);
            Root = new GameObject("Calibrated source axis");
            model = Object.Instantiate(prefab, Root.transform, false);
            foreach (var a in model.GetComponentsInChildren<Animation>(true))
                a.enabled = false;
            foreach (var a in model.GetComponentsInChildren<Animator>(true))
                a.enabled = false;
            var skins = model.GetComponentsInChildren<SkinnedMeshRenderer>(true);
            var skeleton = new HashSet<Transform>(skins.SelectMany(s => s.bones));
            // Weights may reference a joint's parent while an end joint has no direct weight. Resolve only inside this skin hierarchy.
            foreach (var s in skins)
            {
                Wire.Need(s.sharedMesh && s.bones.Length == s.sharedMesh.bindposes.Length && s.bones.All(t => t != null), "Broken skin bindings: " + s.name);
                s.updateWhenOffscreen = true;
            }

            var nodes = model.GetComponentsInChildren<Transform>(true);
            int n = pkg.parts.Length;
            bones = new Transform[n];
            bias = new Quaternion[n];
            for (int i = 0; i < n; i++)
            {
                Part p = pkg.parts[i];
                parts.Add(p.id, i);
                bones[i] = nodes.SingleOrDefault(t => t.name == p.bone);
                Wire.Need(bones[i] != null && (skeleton.Contains(bones[i]) || skeleton.Any(t => bones[i].IsChildOf(t))), "Missing named bone in skin hierarchy: " + p.bone);
            }

            Wire.Need(bones.Distinct().Count() == n, "Origin-based v1 rig requires one proxy per joint");
            string[] materialMeshes =
            {
                "DragonBody",
                "DragonWingMembrane"
            }, textures =
            {
                "T_Dragon",
                "T_DragonWing"
            };
            for (int k = 0; k < 2; k++)
            {
                var s = skins.SingleOrDefault(v => v.name == materialMeshes[k] || v.sharedMesh.name == materialMeshes[k]);
                Wire.Need(s != null, "FBX missing skin " + materialMeshes[k] + "; available: " + string.Join(",", skins.Select(v => v.name + "/" + v.sharedMesh.name)));
                var albedo = Resources.Load<Texture2D>(textures[k]);
                var normals = Resources.Load<Texture2D>(textures[k] + "_Normal");
                var shader = Resources.Load<Shader>("DragonCoat");
                Wire.Need(albedo && normals && shader, "Missing authored coat/normal/shader: " + textures[k]);
                var mat = new Material(shader)
                {
                    name = textures[k],
                    mainTexture = albedo
                };
                mat.SetTexture("_BumpMap", normals);
                s.sharedMaterials = Enumerable.Repeat(mat, s.sharedMaterials.Length).ToArray();
            }

            // FBX importer basis is not assumed to match streamed coordinates. Choose the best proper Y-axis quarter-turn
            // against actual named pose origins, then reject excessive residual anywhere in the clip (no arbitrary scale/translation fit).
            var first = pkg.frames[0];
            float best = float.PositiveInfinity;
            int yaw = 0;
            for (int angle = 0; angle < 360; angle += 90)
            {
                Root.transform.rotation = Quaternion.Euler(0, angle, 0);
                clip.SampleAnimation(model, first.t);
                float e = 0;
                for (int i = 0; i < n; i++)
                    e += (bones[i].position - Wire.V(first.poses[i].p)).sqrMagnitude;
                if (e < best)
                {
                    best = e;
                    yaw = angle;
                }
            }

            Root.transform.rotation = Quaternion.Euler(0, yaw, 0);
            clip.SampleAnimation(model, first.t);
            for (int i = 0; i < n; i++)
                bias[i] = Quaternion.Inverse(Wire.Q(first.poses[i].q)) * bones[i].rotation;
            foreach (var f in pkg.frames)
            {
                clip.SampleAnimation(model, f.t);
                for (int i = 0; i < n; i++)
                {
                    MaxBindError = Mathf.Max(MaxBindError, Vector3.Distance(bones[i].position, Wire.V(f.poses[i].p)));
                    MaxAxisError = Mathf.Max(MaxAxisError, Quaternion.Angle(Wire.Q(f.poses[i].q) * bias[i], bones[i].rotation));
                }
            }

            Debug.Log($"DUNGEON_BIND clip={Clip} unity={clip.name} seconds={clip.length:F4} yaw={yaw} frames={pkg.frames.Length} joints={n} maxPosM={MaxBindError:F6} maxRotDeg={MaxAxisError:F4} skins={skins.Length} bodyWingTextures=2 sha={Hash}");
            Wire.Need(MaxBindError <= .02f && MaxAxisError <= 1f, "Source bone trajectories or basis do not agree with FBX import; see DUNGEON_BIND");
            clip.SampleAnimation(model, 0);
            baseP = new Vector3[n];
            desiredP = new Vector3[n];
            baseQ = new Quaternion[n];
            desiredQ = new Quaternion[n];
            present = new bool[n];
            // Skin keeps original weights, binding matrices and unit scales. Fill skipped joints by blending the two adjacent
            // anchor corrections; writing only Tail3,5,7... would fold each un-driven intermediate joint onto its neighbour.
            var list = bones.Select((t, i) => new Drive { t = t, index = i }).ToList();
            for (int b = 0; b < n; b++)
            {
                var path = new List<Transform>();
                var t = bones[b].parent;
                while (t != null && !bones.Contains(t))
                {
                    path.Add(t);
                    t = t.parent;
                }

                int a = Array.IndexOf(bones, t);
                if (a < 0 || path.Count == 0)
                    continue;
                // Only fill a strictly linear chain. In a branching spine the original animation owns the unmapped joints.
                if (path.Any(j => j.childCount != 1))
                    continue;
                path.Reverse();
                float sum = 0;
                var prev = bones[a];
                foreach (var j in path)
                {
                    sum += Vector3.Distance(prev.position, j.position);
                    prev = j;
                }

                sum += Vector3.Distance(prev.position, bones[b].position);
                if (sum < 1e-6f)
                    continue;
                float dist = 0;
                prev = bones[a];
                foreach (var j in path)
                {
                    dist += Vector3.Distance(prev.position, j.position);
                    prev = j;
                    list.Add(new Drive { t = j, index = -1, a = a, b = b, u = dist / sum });
                }
            }

            drives = list.OrderBy(d => Depth(d.t)).ToArray();
        }

        static int Depth(Transform t)
        {
            int i = 0;
            while (t != null)
            {
                t = t.parent;
                i++;
            }

            return i;
        }

        public void Match(Info info)
        {
            Wire.Need(info.sourceSHA256 == Hash && info.packageSHA256 == PackageHash && info.clip == Clip && Mathf.Abs(info.duration - pkg.frames.Last().t) < .001f, "Host source SHA / package SHA / clip / duration differs from local asset");
            foreach (var p in info.parts)
            {
                Wire.Need(parts.TryGetValue(p.id, out int i) && p.bone == pkg.parts[i].bone && Mathf.Abs(p.radius - pkg.parts[i].radius) < 1e-5f, "Host joint mapping differs: " + p.id);
            }
        }

        // BakeMesh deforms actual weighted vertices, not just the proxy transforms, including in headless mode.
        public float InspectSkin(Snapshot f)
        {
            var skins = model.GetComponentsInChildren<SkinnedMeshRenderer>();
            var baked = new Mesh();
            float maximum = 0;
            try
            {
                Apply(f, false);
                var source = new Vector3[skins.Length][];
                for (int k = 0; k < skins.Length; k++)
                {
                    skins[k].BakeMesh(baked);
                    source[k] = baked.vertices;
                }

                Apply(f, true);
                for (int k = 0; k < skins.Length; k++)
                {
                    skins[k].BakeMesh(baked);
                    var v = baked.vertices;
                    Wire.Need(v.Length == source[k].Length && v.Length > 0, "Lost skin vertices");
                    for (int j = 0; j < v.Length; j++)
                    {
                        var delta = skins[k].transform.TransformVector(v[j] - source[k][j]);
                        float d = delta.magnitude;
                        Wire.Need(!float.IsNaN(d) && !float.IsInfinity(d), "Non-finite skin vertex");
                        maximum = Mathf.Max(maximum, d);
                    }
                }

                return maximum;
            }
            finally
            {
                Object.DestroyImmediate(baked);
            }
        }

        public Bounds Bounds()
        {
            var renderers = model.GetComponentsInChildren<SkinnedMeshRenderer>();
            var b = renderers[0].bounds;
            foreach (var s in renderers)
                b.Encapsulate(s.bounds);
            return b;
        }

        public void Apply(Snapshot f, bool correct)
        {
            // Restore the animated pose on EVERY call, including channels not keyed by the FBX. Calibration never accumulates corrections.
            if (applied)
                foreach (var d in drives)
                {
                    d.t.localPosition = d.local;
                    d.t.localRotation = locals[d.t];
                }

            clip.SampleAnimation(model, f.clipTime);
            applied = false;
            LastEndpointError = 0;
            LastDisplacement = 0;
            if (!correct)
                return;
            for (int i = 0; i < bones.Length; i++)
            {
                baseP[i] = desiredP[i] = bones[i].position;
                baseQ[i] = desiredQ[i] = bones[i].rotation;
                present[i] = false;
            }

            foreach (var p in f.parts)
            {
                int i = parts[p.id];
                present[i] = true;
                desiredP[i] = Wire.V(p.p);
                desiredQ[i] = Wire.Q(p.q) * bias[i];
                LastDisplacement = Mathf.Max(LastDisplacement, Vector3.Distance(baseP[i], desiredP[i]));
            }

            foreach (var d in drives)
            {
                d.p = d.t.position;
                d.q = d.t.rotation;
                d.local = d.t.localPosition;
                locals[d.t] = d.t.localRotation;
                if (d.index >= 0)
                {
                    d.to = desiredP[d.index];
                    d.rot = desiredQ[d.index];
                }
                else
                {
                    var a = desiredQ[d.a] * Quaternion.Inverse(baseQ[d.a]);
                    var b = desiredQ[d.b] * Quaternion.Inverse(baseQ[d.b]);
                    d.to = Vector3.Lerp(desiredP[d.a] + a * (d.p - baseP[d.a]), desiredP[d.b] + b * (d.p - baseP[d.b]), d.u);
                    d.rot = Quaternion.Slerp(a, b, d.u) * d.q;
                }
            }

            foreach (var d in drives)
            {
                if (d.index >= 0 ? !present[d.index] : !(present[d.a] && present[d.b]))
                    continue;
                d.t.SetPositionAndRotation(d.to, d.rot);
            }

            foreach (var d in drives)
            {
                float l = d.local.magnitude;
                if (l > 1e-5f)
                    MaxLocalLengthChange = Mathf.Max(MaxLocalLengthChange, Mathf.Abs(d.t.localPosition.magnitude / l - 1));
            }

            foreach (var p in f.parts)
            {
                LastEndpointError = Mathf.Max(LastEndpointError, Vector3.Distance(bones[parts[p.id]].position, Wire.V(p.p)));
            }

            applied = true;
        }

        bool applied;
        readonly Dictionary<Transform, Quaternion> locals = new Dictionary<Transform, Quaternion>();
    }
}
