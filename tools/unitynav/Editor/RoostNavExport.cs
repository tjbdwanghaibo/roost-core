// Part of the Editor-only UPM package com.roost.navmesh-export (see the package README).
// No runtime scripts, AI Navigation package reference, third-party JSON library,
// reflection into Unity, or unsafe code required.
#if UNITY_EDITOR
using System;
using System.Collections.Generic;
using System.IO;
using System.Text;
using UnityEditor;
using UnityEngine;
using UnityEngine.AI;
#if UNITY_6000_3_OR_NEWER
using Unity.Collections;
using QueryAPI = UnityEngine.Experimental.AI;
#endif

namespace Roost.Navigation.EditorTools
{
    public static class RoostNavExport
    {
        [MenuItem("Tools/Roost/Export baked NavMesh...")]
        private static void Open() => EditorWindow.GetWindow<RoostNavExportWindow>(true, "Export baked NavMesh");

        /// <summary>Export the loaded default NavMesh world synchronously on the Editor main thread.
        /// The caller must finish the bake and register its NavMeshData first. Never overwrites.</summary>
        public static void Export(string path, int agentTypeId)
        {
#if UNITY_6000_3_OR_NEWER
            if (string.IsNullOrWhiteSpace(path)) throw new ArgumentException("Choose a new JSON file path.", nameof(path));
            path = Path.GetFullPath(path);
            var dir = Path.GetDirectoryName(path);
            if (Directory.Exists(path)) throw new IOException("Expected a new file, not a directory: " + path);
            if (!Directory.Exists(dir)) throw new DirectoryNotFoundException("Export directory does not exist: " + dir);
            if (File.Exists(path)) throw new IOException("Refusing to overwrite existing file: " + path);
            int n = NavMesh.GetSettingsCount();
            var agents = new List<int>(n);
            for (int i = 0; i < n; ++i) agents.Add(NavMesh.GetSettingsByIndex(i).agentTypeID);
            if (!agents.Remove(agentTypeId)) throw Error("Unknown agentTypeId " + agentTypeId + ". Check Navigation > Agents.");
            var settings = NavMesh.GetSettingsByID(agentTypeId);
            if (!(Finite(settings.agentRadius) && settings.agentRadius > 0 && Finite(settings.agentHeight) && settings.agentHeight > 0))
                throw Error("Invalid radius/height in the selected Unity agent settings.");
            RejectSceneLinks();
            var package = BakedQuery.Read(agentTypeId, agents.ToArray());
            package.agentRadius = settings.agentRadius;
            package.agentHeight = settings.agentHeight;
            package.unityVersion = Application.unityVersion;
            // Stage in the same directory; a failed validation or serialization never publishes a prefix.
            string tmp = Path.Combine(dir, ".roost-nav-" + Guid.NewGuid().ToString("N") + ".tmp");
            using (var stream = new FileStream(tmp, FileMode.CreateNew, FileAccess.Write, FileShare.None))
            {
                try
                {
                    using (var writer = new StreamWriter(stream, new UTF8Encoding(false), 8192, true))
                    { writer.Write(JsonUtility.ToJson(package)); writer.Write('\n'); }
                }
                catch { stream.Close(); File.Delete(tmp); throw; }
            }
            try { File.Move(tmp, path); } // two-argument Move refuses an existing destination
            finally { if (File.Exists(tmp)) File.Delete(tmp); }
#else
            throw new PlatformNotSupportedException("Roost NavMesh export requires the Unity 6000.3+ Editor with the AI module (target: 6000.3.12f1).");
#endif
        }

#if UNITY_6000_3_OR_NEWER
        [Serializable] private sealed class Package
        {
            public string format = "roost.navmesh";
            public int version = 1;
            public string units = "m", up = "Y";
            public int agentTypeId;
            public string unityVersion;
            public float agentRadius, agentHeight;
            public Area[] areas;
            public Face[] polygons;
            public Portal[] portals;
        }
        [Serializable] private sealed class Area { public int id; public float cost; }
        [Serializable] private sealed class Face { public int id, area; public Vector3[] vertices; }
        [Serializable] private sealed class Portal { public int from, to; public Vector3 left, right; }
        private static InvalidOperationException Error(string s) => new InvalidOperationException("Roost NavMesh V1: " + s);
        private static bool Finite(float v) => !float.IsNaN(v) && !float.IsInfinity(v);
        private static bool Finite(Vector3 v) => Finite(v.x) && Finite(v.y) && Finite(v.z);
        private static void RejectSceneLinks()
        {
            // Also catches unbound/disabled scene link components, which have no traversable neighbor.
            // Use public type identities without requiring the optional package at compile time.
            foreach (var assembly in AppDomain.CurrentDomain.GetAssemblies())
                foreach (var name in new[] { "UnityEngine.AI.OffMeshLink", "Unity.AI.Navigation.NavMeshLink", "UnityEngine.AI.NavMeshLink" })
                {
                    var type = assembly.GetType(name, false);
                    if (type == null || !typeof(Component).IsAssignableFrom(type)) continue;
                    foreach (var obj in Resources.FindObjectsOfTypeAll(type))
                    {
                        var c = (Component)obj;
                        if (c.gameObject.scene.IsValid() && c.gameObject.scene.isLoaded && !EditorUtility.IsPersistent(c))
                            throw Error("OffMeshConnection/NavMeshLink not representable: " + c.name + " (" + name + "). Remove the link before exporting.");
                    }
                }
        }

        private static int Compare(Vector3 a, Vector3 b)
        {
            int d = a.x.CompareTo(b.x); if (d != 0) return d;
            d = a.y.CompareTo(b.y); return d != 0 ? d : a.z.CompareTo(b.z);
        }
        private static double Turn(Vector3 a, Vector3 b, Vector3 p) =>
            ((double)b.x - a.x) * ((double)p.z - a.z) - ((double)b.z - a.z) * ((double)p.x - a.x);
        private static double TwiceArea(Vector3[] p)
        {
            double s = 0;
            for (int i = 1; i + 1 < p.Length; ++i) s += Turn(p[0], p[i], p[i+1]);
            return s;
        }
        // Canonicalize the ring without rounding, welding or simplifying. IDs do not depend on tile load order.
        private static Vector3[] Canonical(Vector3[] raw)
        {
            int n = raw.Length, first = 0;
            double area = TwiceArea(raw);
            if (area == 0) throw Error("A ground polygon has zero XZ footprint.");
            int step = area > 0 ? 1 : -1;
            for (int i = 0; i < n; ++i)
            {
                if (!Finite(raw[i])) throw Error("Non-finite polygon vertex.");
                for (int j = 0; j < i; ++j)
                    if (raw[i].x == raw[j].x && raw[i].z == raw[j].z) throw Error("Repeated ground polygon corner in XZ.");
                if (Compare(raw[i], raw[first]) < 0) first = i;
            }
            var ring = new Vector3[n];
            for (int i = 0; i < n; ++i) ring[i] = raw[(first + step*i + n) % n];
            for (int i = 0; i < n; ++i)
                foreach (var v in ring) if (!InsideEdge(ring[i], ring[(i+1)%n], v)) throw Error("Non-convex ground polygon in XZ.");
            return ring;
        }
        // Metre-scale numeric checks only. None of these tests can create an adjacency or move an endpoint.
        private const double XZEps = 0.0001;
        private static bool InsideEdge(Vector3 a, Vector3 b, Vector3 v)
        {
            double dx = (double)b.x-a.x, dz = (double)b.z-a.z;
            return Turn(a,b,v) >= -XZEps * Math.Sqrt(dx*dx+dz*dz);
        }
        private static bool InsideRing(Vector3[] ring, Vector3 v)
        {
            for (int i = 0; i < ring.Length; ++i) if (!InsideEdge(ring[i], ring[(i+1)%ring.Length], v)) return false;
            return true;
        }
        private static bool OnEdge(Vector3 a, Vector3 b, Vector3 v)
        {
            double dx = (double)b.x-a.x, dz = (double)b.z-a.z, len2 = dx*dx+dz*dz;
            if (len2 == 0) return false;
            double t = Math.Max(0, Math.Min(1, (((double)v.x-a.x)*dx + ((double)v.z-a.z)*dz)/len2));
            double ex = ((double)v.x-a.x)-t*dx, ez = ((double)v.z-a.z)-t*dz;
            return ex*ex+ez*ez <= XZEps*XZEps;
        }
        private static int CompareFaces(Face a, Face b)
        {
            int n = Math.Min(a.vertices.Length, b.vertices.Length);
            for (int i = 0; i < n; ++i) { int d = Compare(a.vertices[i],b.vertices[i]); if (d != 0) return d; }
            return a.vertices.Length.CompareTo(b.vertices.Length);
        }

        // This adapter is the sole user of Unity's deprecated Experimental.AI query types.
#pragma warning disable 0618
        private static class BakedQuery
        {
            private sealed class Cell
            {
                internal Face face;
                internal double seedArea2;
                internal Dictionary<QueryAPI.PolygonId, Portal> exits = new Dictionary<QueryAPI.PolygonId, Portal>();
            }
            internal static Package Read(int agent, int[] others)
            {
                var world = QueryAPI.NavMeshWorld.GetDefaultWorld();
                if (!world.IsValid()) throw Error("Default NavMesh world is unavailable on this Editor/platform.");
                var tri = NavMesh.CalculateTriangulation();
                if (tri.indices == null || tri.indices.Length == 0) throw Error("No baked polygons: load/register a baked NavMesh before exporting.");
                if (tri.indices.Length % 3 != 0 || tri.areas == null || tri.areas.Length != tri.indices.Length/3 || tri.vertices == null)
                    throw Error("Incomplete Unity triangulation (triangle/area counts do not match).");
                var tris = new Seed[tri.areas.Length];
                var cells = new Dictionary<QueryAPI.PolygonId, Cell>();
                var areas = new SortedSet<int>();
                using (var q = new QueryAPI.NavMeshQuery(world, Allocator.Temp))
                using (var vs = new NativeArray<Vector3>(6, Allocator.Temp))
                using (var ns = new NativeArray<QueryAPI.PolygonId>(32, Allocator.Temp))
                using (var es = new NativeArray<byte>(32, Allocator.Temp))
                {
                    for (int i = 0; i < tris.Length; ++i)
                    {
                        int k = 3*i, area = tri.areas[i];
                        if (area < 0 || area >= 32) throw Error("Invalid Unity area at triangle " + i);
                        for (int j = k; j < k+3; ++j)
                            if ((uint)tri.indices[j] >= (uint)tri.vertices.Length) throw Error("Invalid vertex index at triangle " + i);
                        var s = new Seed(i, tri.vertices[tri.indices[k]], tri.vertices[tri.indices[k+1]], tri.vertices[tri.indices[k+2]]);
                        tris[i] = s;
                        Vector3 center = s.a + ((s.b-s.a)+(s.c-s.a))/3f;
                        // Small XZ search; bounded vertical range permits height detail on a ramp.
                        var ext = new Vector3(.02f,.5f,.02f);
                        foreach (var other in others)
                            if (q.IsValid(q.MapLocation(center, ext, other, NavMesh.AllAreas)))
                                throw Error("Mixed agent types: found " + other + " at triangle " + i + ". Export one baked agent type per world.");
                        var loc = q.MapLocation(center, ext, agent, 1 << area);
                        if (!q.IsValid(loc) || !Finite(loc.position) || Math.Abs((double)loc.position.x-center.x)>XZEps ||
                            Math.Abs((double)loc.position.z-center.z)>XZEps || Math.Abs((double)loc.position.y-center.y)>.5)
                            throw Error("Triangle " + i + " (area " + area + ") could not be mapped unambiguously to selected agent " + agent + ". Check mixed types, layers and bake registration.");
                        var id = loc.polygon;
                        if (!cells.TryGetValue(id, out Cell cell))
                        {
                            cell = ReadCell(q,id,agent,area,vs,ns,es);
                            cells.Add(id,cell);
                        }
                        if (cell.face.area != area || !InsideRing(cell.face.vertices,s.a) || !InsideRing(cell.face.vertices,s.b) || !InsideRing(cell.face.vertices,s.c))
                            throw Error("Triangle " + i + " is not contained in one queried polygon of the same area. Ambiguous/unsupported bake.");
                        cell.seedArea2 += s.area2;
                        areas.Add(area);
                    }
                }
                RejectOverlaps(tris);
                var faces = new List<Face>(cells.Count);
                foreach (var cell in cells.Values)
                {
                    double actual = TwiceArea(cell.face.vertices);
                    if (Math.Abs(actual-cell.seedArea2) > actual*1e-6)
                        throw Error("Triangle coverage differs from queried polygon area near " + cell.face.vertices[0] + ": projected doubled areas " + cell.seedArea2 + " / " + actual + ". Overlap, missing face or unsupported bake.");
                    faces.Add(cell.face);
                }
                faces.Sort(CompareFaces);
                for (int i = 0; i < faces.Count; ++i)
                {
                    if (i != 0 && CompareFaces(faces[i-1],faces[i]) == 0) throw Error("Two ground polygons have identical geometry.");
                    faces[i].id = i+1;
                }
                var portals = new List<Portal>();
                foreach (var source in cells)
                    foreach (var kv in source.Value.exits)
                    {
                        if (!cells.TryGetValue(kv.Key, out Cell dest)) throw Error("An adjacent ground polygon has no same-area triangle seed: incomplete world.");
                        if (!dest.exits.TryGetValue(source.Key,out Portal back)) throw Error("One-way/asymmetric ground adjacency: V1 cannot represent this bake.");
                        var p = kv.Value;
                        // The two directions can have different Y on opposite sides of a baked step.
                        // Compare directed XZ sense, but emit both API results, never a synthesized reverse.
                        double dx = (double)p.right.x-p.left.x, dz = (double)p.right.z-p.left.z;
                        double r0 = ((double)back.left.x-p.left.x)*dx + ((double)back.left.z-p.left.z)*dz;
                        double r1 = ((double)back.right.x-p.left.x)*dx + ((double)back.right.z-p.left.z)*dz;
                        if (r0 <= r1 || Math.Min(r0,dx*dx+dz*dz) <= Math.Max(r1,0)) throw Error("Reciprocal portals do not have reversed, overlapping spans.");
                        p.from = source.Value.face.id; p.to = dest.face.id; portals.Add(p);
                    }
                portals.Sort((a,b) => a.from != b.from ? a.from.CompareTo(b.from) : a.to.CompareTo(b.to));
                var costs = new List<Area>();
                foreach (int area in areas)
                {
                    float cost = NavMesh.GetAreaCost(area);
                    if (!Finite(cost) || cost < 1) throw Error("Area " + area + " has a non-finite cost or cost below 1.");
                    costs.Add(new Area { id=area, cost=cost });
                }
                return new Package { agentTypeId=agent, areas=costs.ToArray(), polygons=faces.ToArray(), portals=portals.ToArray() };
            }
            private static void Ground(QueryAPI.NavMeshQuery q, QueryAPI.PolygonId id, int agent)
            {
                if (!q.IsValid(id)) throw Error("Unity returned an invalid neighbor/polygon.");
                if (q.GetPolygonType(id) != QueryAPI.NavMeshPolyTypes.Ground) throw Error("OffMeshConnection/NavMeshLink found in the baked graph. V1 supports only ground polygons.");
                if (q.GetAgentTypeIdForPolygon(id) != agent) throw Error("Mixed baked agent types.");
            }
            private static Cell ReadCell(QueryAPI.NavMeshQuery q, QueryAPI.PolygonId id, int agent, int area,
                NativeArray<Vector3> vs, NativeArray<QueryAPI.PolygonId> ns, NativeArray<byte> es)
            {
                Ground(q,id,agent);
                var up = q.PolygonLocalToWorldMatrix(id).MultiplyVector(Vector3.up);
                if (!Finite(up) || (up-Vector3.up).sqrMagnitude > 1e-10f) throw Error("Tilted NavMesh surface: V1 requires world Y-up.");
                var status = q.GetEdgesAndNeighbors(id,vs,ns,es,out int nv,out int nn);
                if ((status & QueryAPI.PathQueryStatus.BufferTooSmall) != 0 && nn > ns.Length && nv <= vs.Length)
                {
                    // Per-edge tile splits can yield many more neighbors than vertices.
                    using (var more = new NativeArray<QueryAPI.PolygonId>(nn,Allocator.Temp))
                    using (var edges = new NativeArray<byte>(nn,Allocator.Temp))
                        return ReadCell(q,id,agent,area,vs,more,edges);
                }
                if (status != QueryAPI.PathQueryStatus.Success || nv < 3 || nv > vs.Length || nn < 0 || nn > ns.Length)
                    throw Error("Unity could not return complete ground polygon topology: " + status + ", vertices=" + nv + ", neighbors=" + nn);
                var raw = new Vector3[nv];
                for (int j = 0; j < nv; ++j) raw[j] = vs[j];
                var c = new Cell { face = new Face { area = area, vertices = Canonical(raw) } };
                for (int j = 0; j < nn; ++j)
                {
                    var neighbor = ns[j]; Ground(q,neighbor,agent);
                    if (neighbor.Equals(id) || c.exits.ContainsKey(neighbor)) throw Error("Ambiguous multiple links for one polygon pair; GetPortalPoints cannot distinguish them.");
                    if (es[j] >= nv || !q.GetPortalPoints(id,neighbor,out Vector3 l,out Vector3 r) || !Finite(l) || !Finite(r) || (l.x == r.x && l.z == r.z))
                        throw Error("Missing, invalid or zero-width directed portal in Unity topology.");
                    var a = raw[es[j]]; var b = raw[(es[j]+1)%nv];
                    if (!OnEdge(a,b,l) || !OnEdge(a,b,r)) throw Error("Unity portal endpoints are not on the reported source edge.");
                    c.exits.Add(neighbor, new Portal { left=l, right=r });
                }
                return c;
            }
        }
#pragma warning restore 0618

        // Coverage certificate: every triangle has an owner and every queried neighbor an independently
        // seeded face. Equal area alone would miss a hole balanced by an overlap. Check positive-area
        // XZ intersections for intersecting/indistinguishable heights, allowing genuinely stacked floors.
        private sealed class Seed
        {
            internal int index;
            internal Vector3 a,b,c,lo,hi;
            internal double area2;
            internal Seed(int index,Vector3 a,Vector3 b,Vector3 c)
            {
                this.index=index;
                if (!Finite(a) || !Finite(b) || !Finite(c)) throw Error("Non-finite seed at triangle " + index);
                double area=Turn(a,b,c);
                if (area == 0) throw Error("Degenerate seed at triangle " + index);
                this.a=a; this.b=area>0 ? b:c; this.c=area>0 ? c:b; area2=Math.Abs(area);
                lo=Vector3.Min(a,Vector3.Min(b,c)); hi=Vector3.Max(a,Vector3.Max(b,c));
            }
            internal Vector3 Corner(int i) => i == 0 ? a : i == 1 ? b : c;
            internal double Y(Point p) => a.y + (((p.x-a.x)*((double)c.z-a.z)-(p.z-a.z)*((double)c.x-a.x))*((double)b.y-a.y) +
                (((double)b.x-a.x)*(p.z-a.z)-((double)b.z-a.z)*(p.x-a.x))*((double)c.y-a.y))/area2;
        }
        private struct Point { internal double x,z; internal Point(double x,double z){this.x=x;this.z=z;} }
        private static void RejectOverlaps(Seed[] tris)
        {
            var ordered=(Seed[])tris.Clone(); var root=new Box(ordered,0,ordered.Length);
            var u=new Point[10]; var v=new Point[10];
            foreach (var s in tris) root.Check(ordered,s,u,v);
        }
        private sealed class Box
        {
            private Vector3 lo,hi;
            private int begin,end;
            private Box l,r;
            internal Box(Seed[] t,int begin,int end)
            {
                this.begin=begin; this.end=end; lo=t[begin].lo; hi=t[begin].hi;
                for(int i=begin+1;i<end;i++){lo=Vector3.Min(lo,t[i].lo);hi=Vector3.Max(hi,t[i].hi);}
                if(end-begin<=8)return;
                int axis=(hi.x-lo.x)>(hi.z-lo.z)?0:2;
                Array.Sort(t,begin,end-begin,Comparer<Seed>.Create((a,b)=>((double)a.lo[axis]+a.hi[axis]).CompareTo((double)b.lo[axis]+b.hi[axis])));
                int mid=begin+(end-begin)/2; l=new Box(t,begin,mid);r=new Box(t,mid,end);
            }
            private static bool MayIntersect(Vector3 lo,Vector3 hi,Seed t) => t.hi.x>lo.x && hi.x>t.lo.x && t.hi.z>lo.z && hi.z>t.lo.z && t.hi.y+XZEps>=lo.y && hi.y+XZEps>=t.lo.y;
            internal void Check(Seed[] t,Seed s,Point[] u,Point[] v)
            {
                if (!MayIntersect(lo,hi,s))return;
                if(l!=null){l.Check(t,s,u,v);r.Check(t,s,u,v);return;}
                for(int i=begin;i<end;++i)
                    if(s.index<t[i].index && MayIntersect(t[i].lo,t[i].hi,s) && Ambiguous(s,t[i],u,v))
                        throw Error("Overlapping or crossing baked ground at triangles " + s.index + " and " + t[i].index + ". V1 cannot assign an unambiguous layer.");
            }
        }
        private static double Side(Vector3 a,Vector3 b,Point p) => ((double)b.x-a.x)*(p.z-a.z)-((double)b.z-a.z)*(p.x-a.x);
        private static bool Ambiguous(Seed a,Seed b,Point[] u,Point[] v)
        {
            // Unity reconstructs tile-local floats independently: a seam can be z=0 on one
            // tile and z=4.77e-7 on the next. Treat a float-thin strip as boundary contact
            // only if its penetration is also <1e-5 of BOTH triangles' depths on this axis.
            // A small duplicate/contained triangle is not exempt. Never use this to make a portal.
            for (int k = 0; k < 2; ++k)
            {
                var s = k == 0 ? a : b; var t = k == 0 ? b : a;
                for (int i = 0; i < 3; ++i)
                {
                    var m = s.Corner(i); var n = s.Corner((i+1)%3);
                    double u0 = Turn(m,n,t.a), u1 = Turn(m,n,t.b), u2 = Turn(m,n,t.c);
                    double penetration = Math.Max(u0, Math.Max(u1,u2));
                    if (penetration <= 0) return false;
                    double outside = -Math.Min(u0, Math.Min(u1,u2));
                    if (penetration >= 1e-5 * Math.Min(s.area2, outside)) continue;
                    double dx = (double)n.x-m.x, dz = (double)n.z-m.z;
                    const double seamLimit = 0.000002; // two micrometres in world space
                    if (penetration*penetration <= seamLimit*seamLimit*(dx*dx+dz*dz)) return false;
                }
            }
            int count=3;
            for(int i=0;i<3;++i){var p=a.Corner(i);u[i]=new Point(p.x,p.z);}
            for(int e=0;e<3;++e)
            {
                if(count<3)return false;
                int n=0; var m=b.Corner(e);var end=b.Corner((e+1)%3);
                Point prev=u[count-1]; double sp=Side(m,end,prev);
                for(int i=0;i<count;++i)
                {
                    Point cur=u[i];double sc=Side(m,end,cur);
                    if((sp<0 && sc>0)||(sp>0 && sc<0)){double f=sp/(sp-sc);v[n++]=new Point(prev.x+f*(cur.x-prev.x),prev.z+f*(cur.z-prev.z));}
                    if(sc>=0)v[n++]=cur;
                    prev=cur;sp=sc;
                }
                var tmp=u;u=v;v=tmp;count=n;
            }
            if(count<3)return false;
            double low=double.PositiveInfinity, high=double.NegativeInfinity;
            for(int i=0;i<count;++i){double d=a.Y(u[i])-b.Y(u[i]);low=Math.Min(low,d);high=Math.Max(high,d);}
            return low<=XZEps && high>=-XZEps;
        }
#endif
    }

    internal sealed class RoostNavExportWindow : EditorWindow
    {
        private int selected;
        private void OnGUI()
        {
            int n=NavMesh.GetSettingsCount();
            if(n<=0){EditorGUILayout.HelpBox("No configured Navigation agent types.",MessageType.Error);return;}
            var names=new string[n];var ids=new int[n];
            for(int i=0;i<n;++i){ids[i]=NavMesh.GetSettingsByIndex(i).agentTypeID;names[i]=NavMesh.GetSettingsNameFromID(ids[i])+" ("+ids[i]+")";}
            selected=EditorGUILayout.Popup("Baked agent type",Mathf.Clamp(selected,0,n-1),names);
            EditorGUILayout.HelpBox("Exports all registered ground islands in the loaded world. Bake just one agent type; remove off-mesh links. Existing files will not be replaced.",MessageType.Info);
            if(!GUILayout.Button("Export to a new JSON file..."))return;
            var path=EditorUtility.SaveFilePanel("Choose a NEW package path", "", "navigation", "json");
            if(string.IsNullOrEmpty(path))return;
            try { RoostNavExport.Export(path,ids[selected]); Debug.Log("Roost NavMesh exported: "+path); Close(); }
            catch(Exception ex){ Debug.LogException(ex); EditorUtility.DisplayDialog("NavMesh export failed",ex.Message,"OK"); }
        }
    }
}
#endif
