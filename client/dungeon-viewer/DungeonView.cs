using System;
using System.Collections.Generic;
using System.Linq;
using System.Threading.Tasks;
using UnityEngine;
using UnityEngine.Rendering;

namespace Roost.DungeonViewer
{
    public sealed class DungeonView : MonoBehaviour
    {
        public static int SmokeCode = -1;
        class Seat
        {
            public DungeonSession net;
            public Snapshot f;
            public double due;
            public int attacks, polls;
            public bool sentAttack, sawFive, moved;
            public Vector3 start;
            public int hp0 = -1, lastBossHP;
        }

        readonly List<Seat> seats = new List<Seat>();
        readonly Dictionary<string, Transform> balls = new Dictionary<string, Transform>();
        readonly Dictionary<long, Transform> players = new Dictionary<long, Transform>();
        DragonRig rig;
        Info info;
        Snapshot shown;
        Camera cam;
        GameObject ballGroup;
        Transform pillar;
        Renderer pillarRenderer;
        bool overlay = false, correct = true, batch, strict, sawContact, toggleTest, capture, saved;
        bool restartWhenLeft;
        bool SoloFinished => !batch && shown != null && shown.players.Length == 1 && (shown.bossHP == 0 || shown.players[0].hp == 0);

        void RestartSolo()
        {
            if (ending >= 0 || !SoloFinished) return;
            restartWhenLeft = true;
            Finish(0, "Restarting solo encounter...");
        }

        float skinDelta;
        TextMesh readout;
        double deadline, nextAttack;
        float zoom = 1, range = 8, maxDelta;
        Vector3 focus;
        string status = "Connecting", assetStatus = "";
        Task closing;
        int ending = -1;
        static readonly Color Mint = new Color(.2f, .94f, .65f), Blue = new Color(.25f, .6f, 1), Stone = new Color(.36f, .39f, .41f), Hit = new Color(1, .32f, .15f);
        void Start()
        {
            SmokeCode = -1;
            string mode = Wire.Arg("-dungeonMode");
            capture = mode == "capture";
            batch = mode == "wire" || mode == "smoke" || capture;
            strict = mode == "smoke" || capture;
            Application.runInBackground = true;
            Application.targetFrameRate = 60;
            deadline = Time.realtimeSinceStartupAsDouble + 40;
            try
            {
                MakeCamera();
                try
                {
                    rig = DragonRig.Load();
                    assetStatus = "FBX + verified source animation";
                }
                catch (Exception e)
                {
                    assetStatus = "DRAGON UNAVAILABLE: " + e.Message;
                    Debug.LogWarning(assetStatus);
                    if (strict)
                        throw;
                }

                int count = batch ? 5 : 1;
                for (int i = 0; i < count; i++)
                {
                    var s = new Seat
                    {
                        net = new DungeonSession(Wire.Arg("-dungeonUrl", "http://127.0.0.1:7777"))
                    };
                    seats.Add(s);
                    s.net.Join();
                }
            }
            catch (Exception e)
            {
                Finish(1, e.GetBaseException().Message);
            }
        }

        void MakeCamera()
        {
            cam = new GameObject("Verification camera").AddComponent<Camera>();
            cam.orthographic = true;
            cam.clearFlags = CameraClearFlags.SolidColor;
            cam.backgroundColor = new Color(.065f, .085f, .10f);
            cam.nearClipPlane = .03f;
            cam.farClipPlane = 300;
            var sun = new GameObject("Key light").AddComponent<Light>();
            sun.type = LightType.Directional;
            sun.intensity = 1.25f;
            sun.transform.rotation = Quaternion.Euler(55, -28, 0);
            RenderSettings.ambientMode = AmbientMode.Flat;
            RenderSettings.ambientLight = new Color(.52f, .53f, .55f);
            CameraPose();
        }

        void CameraPose()
        {
            cam.transform.position = focus + new Vector3(1.45f, .75f, .45f).normalized * range * 3;
            cam.transform.LookAt(focus);
            cam.orthographicSize = range * zoom;
        }

        static Transform Primitive(PrimitiveType shape, string name, Color c)
        {
            var go = GameObject.CreatePrimitive(shape);
            go.name = name;
            var collider = go.GetComponent<Collider>();
            if (collider)
            {
                collider.enabled = false;
                Destroy(collider);
            }

            var r = go.GetComponent<Renderer>();
            var m = new Material(Shader.Find("Standard"));
            m.color = c;
            r.sharedMaterial = m;
            return go.transform;
        }

        void Setup(Info i)
        {
            info = i;
            if (rig != null)
            {
                try
                {
                    rig.Match(i);
                }
                catch (Exception e)
                {
                    assetStatus = "WRONG SOURCE: " + e.Message;
                    rig.Root.SetActive(false);
                    rig = null;
                    if (strict)
                        throw;
                }
            }

            ballGroup = new GameObject("Jolt · real collision spheres");
            var sphereMaterial = new Material(Resources.Load<Shader>("ActualSphere"));
            foreach (var p in i.parts)
            {
                var t = Primitive(PrimitiveType.Sphere, p.id + " · " + p.bone, new Color(.96f, .62f, .14f));
                t.GetComponent<Renderer>().sharedMaterial = sphereMaterial;
                t.SetParent(ballGroup.transform, false);
                t.localScale = Vector3.one * (2 * p.radius);
                balls.Add(p.id, t);
            }

            pillar = Primitive(PrimitiveType.Cube, "Server pillar", Stone);
            pillar.position = Wire.V(i.pillar.center);
            var h = i.pillar.halfExtents;
            pillar.localScale = new Vector3(h[0], h[1], h[2]) * 2;
            pillarRenderer = pillar.GetComponent<Renderer>();
            var ground = Primitive(PrimitiveType.Cube, "Reference floor", new Color(.17f, .21f, .22f));
            ground.position = Vector3.down * .07f;
            ground.localScale = new Vector3(44, .10f, 44);
            status = "Connected";
        }

        void Show(Snapshot f, long ownID)
        {
            shown = f;
            rig?.Apply(f, correct);
            if (rig != null)
                maxDelta = Mathf.Max(maxDelta, rig.LastDisplacement);
            foreach (var p in f.parts)
                balls[p.id].SetPositionAndRotation(Wire.V(p.p), Wire.Q(p.q));
            ballGroup.SetActive(overlay);
            pillarRenderer.sharedMaterial.color = f.contact ? Hit : Stone;
            foreach (var t in players.Values)
                t.gameObject.SetActive(false);
            foreach (var p in f.players)
            {
                if (!players.TryGetValue(p.id, out var t))
                {
                    t = Primitive(PrimitiveType.Capsule, "P" + p.id, p.id == ownID ? Mint : Blue);
                    t.localScale = new Vector3(.50f, .50f, .50f);
                    players.Add(p.id, t);
                }

                t.gameObject.SetActive(true);
                t.position = Wire.V(p.p);
            }

            sawContact |= f.contact;
            if (!framed)
            {
                Bounds b = rig != null ? rig.Bounds() : new Bounds(pillar.position, Vector3.one);
                b.Encapsulate(pillar.position);
                foreach (var t in balls.Values)
                    b.Encapsulate(t.position);
                foreach (var p in f.players)
                    b.Encapsulate(Wire.V(p.p));
                focus = b.center;
                range = Mathf.Max(4, b.extents.magnitude * .86f);
                CameraPose();
                framed = true;
            }
        }

        bool framed;
        void ToggleOverlay()
        {
            overlay = !overlay;
            if (ballGroup)
                ballGroup.SetActive(overlay);
        }

        void Update()
        {
            try
            {
                Loop();
            }
            catch (Exception e)
            {
                Finish(1, e.GetBaseException().Message);
            }
        }

        void Loop()
        {
            if (ending >= 0)
            {
                if (closing != null && closing.IsCompleted)
                {
                    if (closing.IsFaulted)
                    {
                        status += "; leave: " + closing.Exception.GetBaseException().Message;
                        ending = 1;
                        Debug.LogError(status);
                    }

                    if (batch)
                        SmokeCode = ending;
                    if (restartWhenLeft)
                    {
                        restartWhenLeft = false;
                        // Leave must settle before rejoining: the last member retires the old Jolt world.
                        if (ending == 0)
                            UnityEngine.SceneManagement.SceneManager.LoadScene(UnityEngine.SceneManagement.SceneManager.GetActiveScene().name);
                    }
                }

                return;
            }

            double now = Time.realtimeSinceStartupAsDouble;
            if (!batch)
            {
                if (SoloFinished && Input.GetKeyDown(KeyCode.R)) { RestartSolo(); return; }
                if (Input.GetKeyDown(KeyCode.C))
                    ToggleOverlay();
                if (Input.GetKeyDown(KeyCode.V))
                {
                    correct = !correct;
                    if (shown != null)
                        rig?.Apply(shown, correct);
                }

                if (Input.GetKeyDown(KeyCode.Space))
                    seats[0].attacks++;
                if (Input.GetKeyDown(KeyCode.Escape))
                {
                    Finish(0, "Left room");
                    return;
                }

                float wheel = Input.mouseScrollDelta.y;
                if (wheel != 0)
                {
                    zoom = Mathf.Clamp(zoom - wheel * .1f, .45f, 1.8f);
                    CameraPose();
                }
            }
            else if (now > deadline)
            {
                Finish(1, "Smoke deadline: " + Stats());
                return;
            }

            if (batch && now >= nextAttack)
            {
                foreach (var s in seats)
                    if (s.f != null && (!s.sentAttack || sawContact))
                        s.attacks++;
                nextAttack = now + .55;
            }

            for (int j = 0; j < seats.Count; j++)
            {
                var s = seats[j];
                if (!s.net.Pending.IsCompleted)
                    continue;
                if (s.net.Pending.IsFaulted)
                    throw s.net.Pending.Exception.GetBaseException();
                if (info == null && j == 0)
                    Setup(s.net.Info);
                if (s.net.Poll != null && s.net.Poll != processed(s))
                {
                    var f = s.net.Poll.GetAwaiter().GetResult();
                    SetProcessed(s);
                    long id = s.net.Ticket.id;
                    var me = Array.Find(f.players, p => p.id == id);
                    if (s.polls == 0)
                    {
                        s.start = Wire.V(me.p);
                        s.hp0 = f.bossHP;
                        if (!batch) Debug.Log($"DUNGEON_ENTER P{id} tick={f.tick} hp={me.hp} x={me.p[0]:F2} z={me.p[2]:F2}");
                    }

                    Wire.Need(s.f == null || f.tick >= s.f.tick, "Authority tick regressed");
                    s.f = f;
                    s.polls++;
                    s.lastBossHP = f.bossHP;
                    s.moved |= Vector3.Distance(s.start, Wire.V(me.p)) > .05f;
                    s.sawFive |= f.players.Length == 5;
                    if (j == 0 && info != null)
                    {
                        Show(f, id);
                        if (batch && f.contact && rig != null && skinDelta == 0 && f.players.Length == 5)
                        {
                            skinDelta = rig.InspectSkin(f);
                            if (capture)
                                Capture(f, id);
                        }

                        if (batch && !toggleTest)
                        {
                            bool was = overlay;
                            ToggleOverlay();
                            Wire.Need(ballGroup.activeSelf != was, "Sphere toggle failed");
                            ToggleOverlay();
                            if (rig != null)
                            {
                                rig.Apply(f, false);
                                rig.Apply(f, true);
                                Wire.Need(rig.LastEndpointError < .003f, "Skin did not return to actual joint centres");
                            }

                            toggleTest = true;
                        }
                    }
                }

                if (now < s.due)
                    continue;
                Vector2 move = Vector2.zero;
                if (batch && s.f != null)
                {
                    var me = Array.Find(s.f.players, p => p.id == s.net.Ticket.id);
                    var target = Array.Find(s.f.parts, p => p.id == "chest") ?? s.f.parts[0];
                    move = new Vector2(target.p[0] - me.p[0], target.p[2] - me.p[2]);
                    if (!s.moved && move.magnitude > .35f)
                        move.Normalize();
                    else
                        move = Vector2.zero;
                }
                else if (!batch)
                { // Camera-relative world direction; reflect Unity X back to the server exactly once.
                    int dx = (Input.GetKey(KeyCode.D) || Input.GetKey(KeyCode.RightArrow) ? 1 : 0) - (Input.GetKey(KeyCode.A) || Input.GetKey(KeyCode.LeftArrow) ? 1 : 0);
                    int dz = (Input.GetKey(KeyCode.W) || Input.GetKey(KeyCode.UpArrow) ? 1 : 0) - (Input.GetKey(KeyCode.S) || Input.GetKey(KeyCode.DownArrow) ? 1 : 0);
                    var forward = Vector3.ProjectOnPlane(cam.transform.forward, Vector3.up).normalized;
                    var v = Vector3.ClampMagnitude(cam.transform.right * dx + forward * dz, 1);
                    move = new Vector2(-v.x, v.z);
                }

                bool attack = s.attacks > 0;
                if (attack)
                {
                    s.attacks--;
                    s.sentAttack = true;
                }

                s.net.Step(move.x, move.y, attack);
                s.due = now + .05;
            }

            if (batch && seats.Count == 5 && seats.All(s => s.sawFive && s.moved && s.sentAttack && s.polls >= 10) && seats.Select(s => s.net.Ticket.id).Distinct().Count() == 5 && seats.Select(s => s.net.Ticket.token).Distinct().Count() == 5 && seats.Any(s => s.lastBossHP < s.hp0) && sawContact && toggleTest && (!strict || (rig != null && maxDelta > .002f && skinDelta > .002f && rig.LastEndpointError < .003f && (!capture || saved))))
            {
                Finish(0, "DUNGEON_SMOKE_OK " + Stats());
            }
        }

        // Both PNGs are direct renders of the same live authoritative tick; no model preview or author screenshot.
        void Capture(Snapshot f, long mine)
        {
            Wire.Need(SystemInfo.graphicsDeviceType != GraphicsDeviceType.Null, "No GPU device; use smoke for headless only");
            const int w = 1280, h = 720;
            var rt = RenderTexture.GetTemporary(w, h, 24, RenderTextureFormat.ARGB32);
            var original = RenderTexture.active;
            var oldTarget = cam.targetTexture;
            var tex = new Texture2D(w, h, TextureFormat.RGB24, false);
            var hud = new GameObject("Snapshot readout");
            readout = hud.AddComponent<TextMesh>();
            var font = Resources.GetBuiltinResource<Font>("LegacyRuntime.ttf");
            readout.font = font;
            readout.GetComponent<MeshRenderer>().sharedMaterial = font.material;
            readout.fontSize = 44;
            readout.anchor = TextAnchor.UpperLeft;
            readout.color = Color.white;
            readout.text = $"DUNGEON   /   P{mine}     TICK {f.tick}     BOSS {f.bossHP} HP     PILLAR: CONTACT\n" + string.Join("     ", f.players.Select(p => $"P{p.id}  {p.hp} HP"));
            var dir = System.IO.Path.Combine(Application.dataPath, "..", "Artifacts");
            System.IO.Directory.CreateDirectory(dir);
            try
            {
                cam.targetTexture = rt;
                cam.aspect = (float)w / h;
                hud.transform.SetPositionAndRotation(cam.ViewportToWorldPoint(new Vector3(.026f, .967f, 2)), cam.transform.rotation);
                font.RequestCharactersInTexture("H", readout.fontSize);
                Wire.Need(font.GetCharacterInfo('H', out var glyph, readout.fontSize) && glyph.glyphHeight > 0, "Cannot size live HUD font");
                readout.characterSize = (20f * 2 * cam.orthographicSize / h) * 10 / glyph.glyphHeight;
                foreach (var debug in new[]
                {
                    false,
                    true
                }

                )
                {
                    ballGroup.SetActive(debug);
                    cam.Render();
                    RenderTexture.active = rt;
                    tex.ReadPixels(new Rect(0, 0, w, h), 0, 0);
                    tex.Apply();
                    System.IO.File.WriteAllBytes(System.IO.Path.Combine(dir, debug ? "unity-proxies.png" : "unity-live.png"), tex.EncodeToPNG());
                }

                saved = true;
                Debug.Log($"DUNGEON_CAPTURE tick={f.tick} phase={f.clipTime:F4} hp={f.bossHP} gpu={SystemInfo.graphicsDeviceType} dir={dir}");
            }
            finally
            {
                ballGroup.SetActive(overlay);
                cam.targetTexture = oldTarget;
                cam.ResetAspect();
                RenderTexture.active = original;
                RenderTexture.ReleaseTemporary(rt);
                DestroyImmediate(tex);
                DestroyImmediate(hud);
            }
        }

        readonly Dictionary<Seat, Task<Snapshot>> consumed = new Dictionary<Seat, Task<Snapshot>>();
        Task<Snapshot> processed(Seat s) => consumed.TryGetValue(s, out var t) ? t : null;
        void SetProcessed(Seat s)
        {
            consumed[s] = s.net.Poll;
        }

        string Stats() => "one Editor process; sessions=" + seats.Count + " ids=" + string.Join(",", seats.Select(s => s.net.Ticket?.id ?? 0L)) + " polls=" + string.Join(",", seats.Select(s => s.polls)) + " moved=" + seats.Count(s => s.moved) + " saw5=" + seats.Count(s => s.sawFive) + " attackIssued=" + seats.Count(s => s.sentAttack) + " boss=" + string.Join(",", seats.Select(s => s.hp0 + ">" + s.lastBossHP)) + " contact=" + sawContact + " toggle=" + toggleTest + " tick=" + (shown?.tick ?? -1) + " maxClipToActualM=" + maxDelta.ToString("F4") + " skinVertexDeltaM=" + skinDelta.ToString("F4") + " finalAnchorErrorM=" + (rig?.LastEndpointError.ToString("F6") ?? "NA") + " maxLocalLengthChange=" + (rig?.MaxLocalLengthChange.ToString("F3") ?? "NA") + " asset=" + assetStatus;
        void Finish(int code, string reason)
        {
            if (ending >= 0)
                return;
            ending = code;
            status = reason;
            if (code == 0)
                Debug.Log(reason);
            else
                Debug.LogError(reason);
            closing = Task.WhenAll(seats.Select(s => s.net.Leave()));
        }

        void OnDestroy()
        {
            if (seats.Count == 0)
                return;
            var t = closing ?? Task.WhenAll(seats.Select(s => s.net.Leave()));
            try
            {
                if (!t.Wait(7000))
                    Debug.LogWarning("Leave not confirmed before shutdown");
            }
            catch (Exception e)
            {
                Debug.LogWarning("Leave: " + e.GetBaseException().Message);
            }
        }

        void OnGUI()
        {
            if (batch)
                return;
            GUILayout.BeginArea(new Rect(14, 14, 455, 315), GUI.skin.box);
            GUILayout.Label("DUNGEON   /   LOCAL AUTHORITY");
            GUILayout.Label(status);
            GUILayout.Label(assetStatus);
            if (shown != null)
            {
                GUILayout.Label($"Tick {shown.tick}     clip {shown.clipTime:F3} s     Boss HP {shown.bossHP}     Pillar {(shown.contact ? "CONTACT" : "clear")}");
                GUILayout.Label("Team:  " + string.Join("     ", shown.players.Select(p => "P" + p.id + (p.id == seats[0].net.Ticket.id ? " (you)" : "") + "  " + p.hp + " HP")));
            }

            if (shown != null)
            {
                var own = Array.Find(shown.players, p => p.id == seats[0].net.Ticket.id);
                if (own != null) GUILayout.Label($"P{own.id} position: X {own.p[0]:F2}   Z {own.p[2]:F2} m");
                if (shown.bossHP == 0) GUILayout.Label("VICTORY - battle finished; simulation stopped.");
                else if (own != null && own.hp == 0) GUILayout.Label("DEFEATED - movement disabled at 0 HP.");
                if (SoloFinished && GUILayout.Button("R  /  Restart solo encounter at full HP")) RestartSolo();
            }
            GUILayout.Label("WASD / arrows: move    Space: attack    Wheel: zoom");
            if (GUILayout.Button("C  ·  Actual collision spheres: " + (overlay ? "on" : "off")))
                ToggleOverlay();
            if (GUILayout.Button("V  ·  Skin: " + (correct ? "authoritative joints" : "original clip only")))
            {
                correct = !correct;
                if (shown != null)
                    rig?.Apply(shown, correct);
            }

            GUILayout.EndArea();
        }
    }
}
