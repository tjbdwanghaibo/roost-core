using System;
using System.Collections.Generic;
using System.Net.Http;
using System.Text;
using System.Threading.Tasks;
using UnityEngine;

namespace Roost.DungeonViewer
{
    [Serializable] public class Part { public string id,bone; public float radius; }
    [Serializable] public class Marker { public float[] p,q; }
    [Serializable] public class LivePart : Marker { public string id; }
    [Serializable] public class Pillar { public float[] center,halfExtents; }
    [Serializable] public class Info { public string clip,sourceSHA256,packageSHA256; public int hz; public float duration; public Part[] parts; public Pillar pillar; }
    // Seat ids are role ids: the host reads and sends int64, so every id here is a long.
    [Serializable] public class Member { public long id; public int hp; public float[] p; }
    [Serializable] public class Snapshot { public long tick; public float clipTime; public int bossHP; public Member[] players; public LivePart[] parts; public bool contact; }
    [Serializable] public class Ticket { public long id; public string token; }
    [Serializable] public class ExitMessage { public string token; }
    [Serializable] public class InputMessage : ExitMessage { public int sequence; public float x,z; public bool attack; }
    [Serializable] public class Ack { public bool ok; }
    [Serializable] public class BakedFrame { public float t; public Marker[] poses; }
    [Serializable] public class Package { public int version,hz; public string clip,sourceSHA256; public BakedFrame[] frames; public Part[] parts; }
    [Serializable] public class SourceHashes { public string source,mesh,unityClip,motionPath; }

    public static class Wire
    {
        public static void Need(bool ok,string reason){ if(!ok)throw new InvalidOperationException(reason); }
        static bool Number(float v)=>!float.IsNaN(v)&&!float.IsInfinity(v);
        public static Vector3 V(float[] p){ Need(p!=null&&p.Length==3&&Number(p[0])&&Number(p[1])&&Number(p[2]),"Invalid xyz"); return new Vector3(-p[0],p[1],p[2]); }
        // M=diag(-1,1,1); Unity rotation matrix is M R M, quaternion vector is det(M)*M*v.
        public static Quaternion Q(float[] q){ Need(q!=null&&q.Length==4,"Invalid xyzw"); var r=new Quaternion(q[0],-q[1],-q[2],q[3]); Need(Mathf.Abs(Quaternion.Dot(r,r)-1)<.002f,"Invalid quaternion length");return r.normalized; }
        public static void Validate(Info i){ Need(i!=null&&i.hz>0&&i.duration>0&&!string.IsNullOrEmpty(i.clip)&&i.sourceSHA256?.Length==64&&i.packageSHA256?.Length==64&&i.parts!=null&&i.parts.Length>0&&i.pillar!=null,"Invalid encounter info"); var ids=new HashSet<string>(); foreach(var p in i.parts)Need(p!=null&&p.radius>0&&!string.IsNullOrEmpty(p.bone)&&!string.IsNullOrEmpty(p.id)&&ids.Add(p.id),"Invalid/repeated part"); V(i.pillar.center);var v=V(i.pillar.halfExtents);Need(v.x<0&&v.y>0&&v.z>0,"Invalid pillar extents"); }
        public static void Validate(Snapshot f,Info i,long id){Need(f!=null&&f.tick>=0&&f.clipTime>=0&&f.clipTime<=i.duration+.0001f&&f.parts?.Length==i.parts.Length&&f.players!=null&&f.players.Length<=5,"Incomplete frame"); var ids=new HashSet<string>();foreach(var p in f.parts){Need(p!=null&&Array.Exists(i.parts,s=>s.id==p.id)&&ids.Add(p.id),"Wrong frame parts"); V(p.p);Q(p.q);} var members=new HashSet<long>();foreach(var p in f.players){Need(p!=null&&p.id>0&&members.Add(p.id),"Invalid member"); V(p.p);} Need(members.Contains(id),"Own member absent"); }
        public static string Arg(string name,string fallback=""){var a=Environment.GetCommandLineArgs();int i=Array.IndexOf(a,name);return i>=0&&i+1<a.Length?a[i+1]:fallback;}
    }

    // Session-owned transport; no proxy/redirect to a non-loopback destination. One command pair in flight.
    public sealed class DungeonSession
    {
        static readonly HttpClient http=new HttpClient(new HttpClientHandler{UseProxy=false,AllowAutoRedirect=false}){Timeout=TimeSpan.FromSeconds(3)};
        readonly Uri url;
        public Info Info {get;private set;} public Ticket Ticket {get;private set;}
        public Task Pending {get;private set;} public Task<Snapshot> Poll {get;private set;}
        int seq;
        public DungeonSession(string address){url=new Uri(address);Wire.Need(url.Scheme=="http"&&(url.Host=="localhost"||url.Host=="127.0.0.1"||url.Host=="[::1]")&&url.AbsolutePath=="/"&&url.UserInfo==""&&url.Query==""&&url.Fragment=="","Loopback HTTP origin required");}
        async Task<T> Json<T>(string path,object body=null) where T:class
        {
            using(var req=new HttpRequestMessage(body==null?HttpMethod.Get:HttpMethod.Post,new Uri(url,path))){if(body!=null)req.Content=new StringContent(body is string s?s:JsonUtility.ToJson(body),Encoding.UTF8,"application/json");
            using(var resp=await http.SendAsync(req).ConfigureAwait(false)){
                // Do not include a token-bearing path in errors or logs.
                if(!resp.IsSuccessStatusCode)throw new InvalidOperationException(path.Split('?')[0]+" HTTP "+(int)resp.StatusCode);
                string text=await resp.Content.ReadAsStringAsync().ConfigureAwait(false); return JsonUtility.FromJson<T>(text)??throw new InvalidOperationException("Missing response object");}}
        }
        public void Join(){Wire.Need(Pending==null,"Repeated join"); Pending=JoinAsync();}
        async Task JoinAsync(){Info=await Json<Info>("/v1/info").ConfigureAwait(false);Wire.Validate(Info);Ticket=await Json<Ticket>("/v1/join","{}").ConfigureAwait(false);Wire.Need(Ticket.id>0&&!string.IsNullOrEmpty(Ticket.token),"Invalid join");}
        public void Step(float x,float z,bool attack){Wire.Need(Pending!=null&&Pending.IsCompletedSuccessfully&&Ticket!=null,"Request overlap or not joined");Poll=StepAsync(x,z,attack);Pending=Poll;}
        async Task<Snapshot> StepAsync(float x,float z,bool attack){var cmd=new InputMessage{token=Ticket.token,sequence=checked(++seq),x=x,z=z,attack=attack};var ok=await Json<Ack>("/v1/input",cmd).ConfigureAwait(false);Wire.Need(ok.ok,"Input not accepted");var f=await Json<Snapshot>("/v1/frame?token="+Uri.EscapeDataString(Ticket.token)).ConfigureAwait(false);Wire.Validate(f,Info,Ticket.id);return f;}
        Task leaving;
        public Task Leave(){return leaving??(leaving=CloseAsync());}
        async Task CloseAsync(){if(Pending!=null)try{await Pending.ConfigureAwait(false);}catch{/* still leave after accepted join */}if(Ticket==null)return;var a=await Json<Ack>("/v1/leave",new ExitMessage{token=Ticket.token}).ConfigureAwait(false);Wire.Need(a.ok,"Leave not accepted");}
    }
}
