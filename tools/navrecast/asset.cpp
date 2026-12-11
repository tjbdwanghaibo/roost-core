#include "bake.h"
#include "DetourNavMesh.h"
#include <charconv>
#include <cstring>
#include <limits>
#include <utility>

namespace roost {
namespace {
using V = std::array<double,3>;
V point(const float* p) { return {p[0],p[1],p[2]}; }
V lerp(V a,V b,double t) { for(int i=0;i<3;i++) a[i]+=(b[i]-a[i])*t; return a; }
double length(V a,V b) { return std::hypot(b[0]-a[0],b[2]-a[2]); }
double cross(V a,V b,V p) { return (b[0]-a[0])*(p[2]-a[2])-(b[2]-a[2])*(p[0]-a[0]); }
void polygon(const float* verts,const dtPoly& p) {
    V v[DT_VERTS_PER_POLYGON],c{}; int n=p.vertCount;
    for(int i=0;i<n;i++) {
        v[i]=point(verts+3*p.verts[i]); for(int j=0;j<i;j++) require(length(v[i],v[j])>1e-5,"coincident polygon vertices");
        for(int k=0;k<3;k++) c[k]+=v[i][k]/n;
    }
    // Recast's projected winding is clockwise; derive sign for the v1 tests.
    double area=0; for(int i=0;i<n;i++) area+=cross(v[0],v[i],v[(i+1)%n]);
    for(int i=0;i<n;i++) {
        V a=v[i],b=v[(i+1)%n]; double inv=(area<0?-1.:1.)/length(a,b);
        require(cross(a,b,c)*inv>1e-5,"degenerate polygon projection");
        for(int j=0;j<n;j++) require(cross(a,b,v[j])*inv>=-1e-9,"non-convex polygon after float32 quantization");
    }
}
size_t align4(size_t n) { return (n+3)&~size_t(3); }
// addTile() is NOT a deserializer for untrusted bytes. Accept only our closed
// subset; validate bounded offsets, all active array indices and external edge
// axes BEFORE Detour sees any pointer. Cached input must still be server-owned.
void validate(const Settings& s,int x,int z,const Blob& b) {
    dtMeshHeader h;
    require(b.size()>=sizeof h && b.size()<=tileBytes,"bad tile length"); memcpy(&h,b.data(),sizeof h);
    require(h.magic==DT_NAVMESH_MAGIC && h.version==DT_NAVMESH_VERSION && h.x==x && h.y==z && h.layer==0 && h.userId==0,"tile magic, position or version mismatch");
    require(h.polyCount>0 && h.polyCount<=s.maxPolys && h.vertCount>=3 && h.vertCount<65535 &&
        h.offMeshConCount==0 && h.offMeshBase==h.polyCount && h.bvNodeCount==0 && h.detailVertCount==0 && h.detailMeshCount==h.polyCount &&
        h.detailTriCount>=h.polyCount && h.detailTriCount<=4*h.polyCount && h.maxLinkCount>0 && h.maxLinkCount<=18*h.polyCount,"unsupported Detour tile layout/counts");
    require(h.walkableHeight==s.height && h.walkableRadius==s.radius && h.walkableClimb==s.climb && h.bvQuantFactor==1.f/s.cs &&
        h.bmin[0]==float(s.anchor(0,x)) && h.bmin[1]==s.lo[1] && h.bmin[2]==float(s.anchor(2,z)) &&
        h.bmax[0]==float(s.anchor(0,x+1)) && h.bmax[2]==float(s.anchor(2,z+1)) && h.bmax[1]==s.hi[1]+s.heightCells*s.ch,"cached tile settings or bounds mismatch");
    size_t off=align4(sizeof h);
    auto take=[&](size_t n) { size_t old=off; off+=align4(n); require(off<=b.size(),"truncated Detour tile block"); return b.data()+old; };
    const auto* vs=reinterpret_cast<const float*>(take(size_t(h.vertCount)*3*sizeof(float)));
    const auto* ps=reinterpret_cast<const dtPoly*>(take(size_t(h.polyCount)*sizeof(dtPoly)));
    take(size_t(h.maxLinkCount)*sizeof(dtLink)); // all links reinitialized by Detour
    const auto* detail=reinterpret_cast<const dtPolyDetail*>(take(size_t(h.polyCount)*sizeof(dtPolyDetail)));
    const auto* ts=take(size_t(h.detailTriCount)*4);
    require(off==b.size(),"trailing Detour tile bytes");
    for(int i=0;i<h.vertCount;i++) for(int k=0;k<3;k++) {
        float f=vs[i*3+k]; require(std::abs(f)<=100000 && f>=h.bmin[k] && f<=h.bmax[k],"bad cached vertex");
    }
    int tris=0,edges=0,seams=0;
    for(int i=0;i<h.polyCount;i++) {
        const auto& p=ps[i]; int n=p.vertCount;
        require(n>=3 && n<=DT_VERTS_PER_POLYGON && p.getType()==DT_POLYTYPE_GROUND && p.flags==1 && p.getArea()<32 && p.getArea()!=1,"invalid cached ground polygon");
        for(int j=0;j<n;j++) require(p.verts[j]<h.vertCount,"cached vertex index out of bounds");
        polygon(vs,p);
        for(int j=0;j<n;j++) {
            int nb=p.neis[j]; edges++;
            if(nb&DT_EXT_LINK) {
                int side=nb^DT_EXT_LINK; require(side==0 || side==2 || side==4 || side==6,"bad Detour side"); seams++;
                int k=(side==0 || side==4)?0:2;
                float plane=(side==0 || side==2)?h.bmax[k]:h.bmin[k];
                require(vs[3*p.verts[j]+k]==plane && vs[3*p.verts[(j+1)%n]+k]==plane,"external link edge off tile boundary");
            } else require(nb<=h.polyCount && nb!=i+1,"bad internal neighbor index");
        }
        const auto& d=detail[i]; require(d.vertCount==0 && d.vertBase==0 && d.triBase==unsigned(tris) && d.triCount==n-2,"bad detail index range");
        tris+=d.triCount; require(tris<=h.detailTriCount,"bad detail count");
        for(int j=tris-d.triCount;j<tris;j++) for(int k=0;k<3;k++) require(ts[4*j+k]<n,"bad local detail vertex index");
    }
    require(tris==h.detailTriCount && h.maxLinkCount==edges+2*seams,"cached tile section counts disagree");
}
// v1.6.0 returns at most four neighbors per external edge, without an overflow
// flag. When exactly four arrive, prove no fifth polygon could overlap in XZ.
// This is an audit ONLY: it cannot produce a portal. A crowded multi-deck seam
// that fails this conservative proof is rejected instead of publishing a cut.
void auditFullEdge(const dtMeshTile& src,const dtPoly& p,int edge,const dtMeshTile& dst,int side) {
    const int k=(side==0 || side==4)?2:0;
    float a=src.verts[3*p.verts[edge]+k],b=src.verts[3*p.verts[(edge+1)%p.vertCount]+k];
    if(a>b) std::swap(a,b);
    int possible=0;
    for(int n=0;n<dst.header->polyCount;n++) {
        const auto& q=dst.polys[n];
        for(int j=0;j<q.vertCount;j++) if(q.neis[j]==(DT_EXT_LINK|((side+4)%8))) {
            float c=dst.verts[3*q.verts[j]+k],d=dst.verts[3*q.verts[(j+1)%q.vertCount]+k];
            if(c>d) std::swap(c,d);
            // Same horizontal shrink as upstream overlapSlabs; omit vertical
            // rejection so this count is always an upper bound, never lower.
            if(std::max(a+.01f,c+.01f)<=std::min(b-.01f,d-.01f)) { possible++; break; }
        }
    }
    require(possible==4,"saturated Detour seam has other potential neighbors; split geometry or use smaller tiles");
}
struct Opening { V left,right; };
Opening portal(const dtMeshTile& from,const dtPoly& p,const dtLink& link,const dtMeshTile& to,const dtPoly& q) {
    const unsigned short ia=p.verts[link.edge], ib=p.verts[(link.edge+1)%p.vertCount];
    V a=point(from.verts+3*ia),b=point(from.verts+3*ib);
    if(link.side==0xff) {
        require(&from==&to,"internal link crossed tiles");
        for(int j=0;j<q.vertCount;j++) if(q.verts[j]==ib && q.verts[(j+1)%q.vertCount]==ia) return {a,b};
        throw std::runtime_error("internal linked polygons lack a shared edge");
    }
    // A native directed link names the target *polygon*, not the matching edge.
    // Recover that edge on the opposite tile side, intersect BOTH finite edges
    // and the link's quantized interval. Never create a link via proximity.
    int k=(link.side==0 || link.side==4)?2:0; // seam tangent axis
    int opposite=(link.side+4)%8; double delta=b[k]-a[k];
    require(delta!=0 && link.bmin<=link.bmax,"degenerate Detour slab");
    int hits=0; Opening result{};
    for(int j=0;j<q.vertCount;j++) {
        if(q.neis[j]!=(DT_EXT_LINK|opposite)) continue;
        V c=point(to.verts+3*q.verts[j]), d=point(to.verts+3*q.verts[(j+1)%q.vertCount]);
        if((d[k]-c[k])*delta>=0 || c[2-k]!=a[2-k]) continue;
        double u=(c[k]-a[k])/delta, v=(d[k]-a[k])/delta;
        double lo=std::max(double(link.bmin)/255.,std::min(u,v));
        double hi=std::min(double(link.bmax)/255.,std::max(u,v));
        if(hi<=lo) continue;
        V l=lerp(a,b,lo),r=lerp(a,b,hi);
        for(V* t : {&l,&r}) {
            V other=lerp(c,d,((*t)[k]-c[k])/(d[k]-c[k]));
            require(std::abs((*t)[1]-other[1])<=.6000001,"native step exceeds navasset's 0.60 m maximum");
            (*t)[1]=((*t)[1]+other[1])/2;
        }
        hits++; result={l,r};
    }
    require(hits==1,"native portal lacks a unique nonempty matching boundary interval"); return result;
}
// Locale-independent numbers; preserve actual float vertices and the double
// seam-clipping arithmetic rather than introducing another mm-scale rounding.
struct Json {
    std::string out;
    template<class T> void num(T v) { char buf[64]; auto r=std::to_chars(buf,buf+sizeof buf,v); require(r.ec==std::errc{},"number formatting failed"); out.append(buf,r.ptr); }
    void vec(V p) { out+="{\"x\":"; num(p[0]); out+=",\"y\":"; num(p[1]); out+=",\"z\":"; num(p[2]); out+='}'; }
    void check() const { require(out.size()<=jsonBytes,"v1 graph exceeds 64 MiB"); }
};
} // namespace
std::string asset(const Settings& s,const std::vector<Slot>& slots) {
    // Owned byte copies outlive the canvas. addTile writes its freelist and
    // neighbors into these copies only, never into the immutable cache response.
    std::vector<Blob> storage(slots.size()); dtNavMesh mesh;
    dtNavMeshParams params{}; std::copy(s.lo,s.lo+3,params.orig); params.tileWidth=params.tileHeight=float(s.width());
    params.maxTiles=s.maxTiles; params.maxPolys=s.maxPolys;
    require(dtStatusSucceed(mesh.init(&params)),"Detour tiled mesh init failed");
    std::vector<int> base(slots.size()); std::vector<const dtMeshTile*> tiles(slots.size());
    int polygons=0; bool areas[32]{};
    for(size_t i=0;i<slots.size();i++) {
        const auto& bytes=slots[i].bytes; if(bytes.empty()) continue;
        int x=int(i)%s.nx,z=int(i)/s.nx;
        try { validate(s,x,z,bytes); } catch(const std::exception& e) { throw std::runtime_error("tile "+std::to_string(i)+": "+e.what()); }
        storage[i]=bytes; dtTileRef ref=0;
        require(dtStatusSucceed(mesh.addTile(storage[i].data(),int(bytes.size()),0,0,&ref)),"Detour addTile failed");
        auto t=tiles[i]=mesh.getTileByRef(ref); require(t && t->header,"missing added tile");
        base[i]=polygons; polygons+=t->header->polyCount; require(polygons<=200000,"too many navasset polygons");
        for(int j=0;j<t->header->polyCount;j++) areas[t->polys[j].getArea()]=true;
    }
    require(polygons>0,"no navigable polygons (roost.navmesh v1 requires ground)");
    Json j; auto& o=j.out;
    o="{\"format\":\"roost.navmesh\",\"version\":1,\"units\":\"m\",\"up\":\"Y\",\"unityVersion\":\"Recast v1.6.0\",\"agentTypeId\":";
    j.num(s.agent); o+=",\"agentRadius\":"; j.num(double(s.radius)); o+=",\"agentHeight\":"; j.num(double(s.height));
    o+=",\"areas\":["; bool first=true; for(int a=0;a<32;a++) if(areas[a]) { if(!first)o+=','; first=false; o+="{\"id\":";j.num(a);o+=",\"cost\":1}"; }
    o+="],\"polygons\":["; int verts=0;
    for(size_t i=0;i<tiles.size();i++) if(auto t=tiles[i]) for(int n=0;n<t->header->polyCount;n++) {
        const auto& p=t->polys[n]; if(base[i]+n) o+=',';
        o+="{\"id\":";j.num(base[i]+n);o+=",\"area\":";j.num(int(p.getArea()));o+=",\"vertices\":[";
        verts+=p.vertCount; require(verts<=1000000,"too many navasset vertices");
        for(int k=0;k<p.vertCount;k++) { if(k)o+=','; j.vec(point(t->verts+3*p.verts[k])); }
        o+="]}"; j.check();
    }
    o+="],\"portals\":["; int portals=0;
    for(size_t i=0;i<tiles.size();i++) if(auto t=tiles[i]) for(int n=0;n<t->header->polyCount;n++) {
        const auto& p=t->polys[n]; int perEdge[DT_VERTS_PER_POLYGON]{}; std::vector<int> targets;
        for(unsigned ix=p.firstLink;ix!=DT_NULL_LINK;) {
            require(ix<unsigned(t->header->maxLinkCount),"bad runtime link index"); const auto& link=t->links[ix]; ix=link.next;
            require(link.edge<p.vertCount && ++perEdge[link.edge]<=4,"invalid Detour links per source edge");
            const dtMeshTile* u=nullptr; const dtPoly* q=nullptr;
            require(dtStatusSucceed(mesh.getTileAndPolyByRef(link.ref,&u,&q)),"invalid active link reference");
            if(perEdge[link.edge]==4) auditFullEdge(*t,p,link.edge,*u,link.side);
            int id=base[u->header->y*s.nx+u->header->x]+int(q-u->polys);
            require(id!=base[i]+n && std::find(targets.begin(),targets.end(),id)==targets.end(),"multiple portals for a directed polygon pair not supported by v1"); targets.push_back(id);
            auto window=portal(*t,p,link,*u,*q); require(length(window.left,window.right)>.004,"native portal too narrow for navasset");
            if(portals) o+=','; require(++portals<=600000,"too many navasset portals");
            o+="{\"from\":";j.num(base[i]+n);o+=",\"to\":";j.num(id);o+=",\"left\":";j.vec(window.left);o+=",\"right\":";j.vec(window.right);o+='}';j.check();
        }
        require(t->linksFreeList!=DT_NULL_LINK,"Detour link pool exhausted; cannot guarantee complete adjacency");
    }
    o+="]}"; j.check(); return std::move(o);
}
} // namespace roost
