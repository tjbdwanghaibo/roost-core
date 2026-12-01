// 仅 dotnet 测试用。Transform 保留父子局部坐标语义，用来验证真实 Binder 的父先子后更新。
using System.Collections.Generic;
using NVector = System.Numerics.Vector3;
using NQuaternion = System.Numerics.Quaternion;
namespace UnityEngine
{
    public struct Vector3
    {
        public float x,y,z;
        public Vector3(float x,float y,float z) { this.x=x; this.y=y; this.z=z; }
        public static Vector3 operator +(Vector3 a,Vector3 b)=>new Vector3(a.x+b.x,a.y+b.y,a.z+b.z);
        public static Vector3 operator -(Vector3 a,Vector3 b)=>new Vector3(a.x-b.x,a.y-b.y,a.z-b.z);
    }
    public struct Quaternion
    {
        public float x,y,z,w;
        public Quaternion(float x,float y,float z,float w) { this.x=x; this.y=y; this.z=z; this.w=w; }
        public static Quaternion identity=>new Quaternion(0,0,0,1);
        public static float Dot(Quaternion a,Quaternion b)=>a.x*b.x+a.y*b.y+a.z*b.z+a.w*b.w;
        static NQuaternion N(Quaternion a)=>new NQuaternion(a.x,a.y,a.z,a.w);
        static Quaternion U(NQuaternion a)=>new Quaternion(a.X,a.Y,a.Z,a.W);
        public static Quaternion Inverse(Quaternion a)=>U(NQuaternion.Inverse(N(a)));
        public static Quaternion operator *(Quaternion a,Quaternion b)=>U(N(a)*N(b));
        public static Vector3 operator *(Quaternion a,Vector3 b) { var v=NVector.Transform(new NVector(b.x,b.y,b.z),N(a)); return new Vector3(v.X,v.Y,v.Z); }
    }
    public sealed class GameObject
    {
        public readonly string name;
        public readonly Transform transform;
        public bool activeSelf=true;
        public GameObject(string name) { this.name=name; transform=new Transform(this); }
        public void SetActive(bool value)=>activeSelf=value;
    }
    public sealed class Transform
    {
        public readonly GameObject gameObject;
        readonly List<Transform> children=new List<Transform>();
        Transform ancestor;
        Vector3 localPosition;
        Quaternion localRotation=Quaternion.identity;
        public Transform(GameObject owner) { gameObject=owner; }
        public Transform parent { get=>ancestor; set { ancestor?.children.Remove(this);ancestor=value;ancestor?.children.Add(this); } }
        public Vector3 position { get=>parent==null?localPosition:parent.position+parent.rotation*localPosition; set=>localPosition=parent==null?value:Quaternion.Inverse(parent.rotation)*(value-parent.position); }
        public Quaternion rotation { get=>parent==null?localRotation:parent.rotation*localRotation;set=>localRotation=parent==null?value:Quaternion.Inverse(parent.rotation)*value; }
        public void SetPositionAndRotation(Vector3 p,Quaternion r) { position=p;rotation=r; }
        public Transform Find(string path)
        {
            Transform current=this;
            foreach(string part in path.Split('/')) { current=current.children.Find(child=>child.gameObject.name==part);if(current==null)return null; }
            return current;
        }
    }
}
