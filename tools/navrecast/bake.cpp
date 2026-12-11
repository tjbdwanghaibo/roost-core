#include "bake.h"
#include "Recast.h"
#include "DetourNavMesh.h"
#include "DetourNavMeshBuilder.h"
#include <cstring>
#include <memory>

namespace roost {
namespace {
class Context final : public rcContext {
    std::string issue;
    void doLog(rcLogCategory cat,const char* msg,int len) override {
        if (issue.empty() && (cat==RC_LOG_ERROR || cat==RC_LOG_WARNING)) issue.assign(msg,len);
    }
public:
    void check(bool ok, const char* stage) {
        if(!ok || !issue.empty()) throw std::runtime_error(std::string(stage)+(issue.empty()?" failed":": "+issue));
    }
};
int tileIndex(double q,int n) { return std::clamp(int(std::floor(q)),0,n-1); }
void assign(const Settings& s, const std::vector<Triangle>& tris, std::vector<Slot>& slots) {
    double pad=s.border*double(s.cs);
    size_t visits=0;
    for(unsigned i=0;i<tris.size();i++) {
        const auto& v=tris[i].v;
        int a[2],b[2];
        for (int j=0;j<2;j++) {
            int k=j*2,n=j?s.nz:s.nx;
            // Both tiles include a triangle touching their exact raster rectangle.
            double lo=std::min({v[k],v[k+3],v[k+6]}), hi=std::max({v[k],v[k+3],v[k+6]});
            a[j]=tileIndex(std::nextafter((lo-s.lo[k]-pad)/s.width(),-INFINITY),n);
            b[j]=tileIndex((hi-s.lo[k]+pad)/s.width(),n);
        }
        visits+=size_t(b[0]-a[0]+1)*(b[1]-a[1]+1); require(visits<=8000000,"triangle/tile candidate budget exceeded");
        for(int z=a[1];z<=b[1];z++) for(int x=a[0];x<=b[0];x++) {
            auto& slot=slots[z*s.nx+x]; if (slot.rebuild) slot.candidates.push_back(i);
        }
    }
}
Blob build(const Settings& s,int tx,int tz,const std::vector<Triangle>& tris,const std::vector<unsigned>& ids,uint64_t& requestWork) {
    if(ids.empty()) return {};
    Context ctx;
    const int dim=s.cells+2*s.border;
    const float pad=s.border*s.cs;
    // Raster in tile-relative XZ so coarse fp32 world origins don't swallow the
    // padding. Integer lattice coordinates become global only in the Detour tile.
    const float lo[]={-pad,s.lo[1],-pad},hi[]={float(s.width()+pad),s.hi[1],float(s.width()+pad)};
    rcHeightfield solid;
    ctx.check(rcCreateHeightfield(&ctx,solid,dim,dim,lo,hi,s.cs,s.ch),"create heightfield");
    uint64_t tileWork=0;
    for (unsigned i:ids) {
        const Triangle& t=tris[i]; auto v=t.v;
        for(int j=0;j<9;j+=3) { v[j]=float(double(v[j])-s.anchor(0,tx)); v[j+2]=float(double(v[j+2])-s.anchor(2,tz)); }
        int span[2];
        for(int j=0;j<2;j++) {
            int k=j*2;
            double a=std::max(double(lo[k]),double(std::min({v[k],v[k+3],v[k+6]})));
            double b=std::min(double(hi[k]),double(std::max({v[k],v[k+3],v[k+6]})));
            span[j]=std::max(0,int(std::ceil((b-a)/s.cs))+2);
        }
        uint64_t work=uint64_t(span[0])*span[1]; tileWork+=work; requestWork+=work;
        require(tileWork<=8000000 && requestWork<=200000000,"raster work budget exceeded");
        ctx.check(rcRasterizeTriangle(&ctx,v.data(),v.data()+3,v.data()+6,t.area,solid,0),"rasterize");
    }
    for(int i=0;i<dim*dim;i++) for(rcSpan* p=solid.spans[i];p;p=p->next) if(p->area==63) p->area=RC_NULL_AREA;
    // No low-hanging-obstacle promotion: it would convert explicit forbidden
    // surfaces back to walkable. Small walkable steps still use climb normally.
    rcFilterLedgeSpans(&ctx,s.heightCells,s.climbCells,solid);
    rcFilterWalkableLowHeightSpans(&ctx,s.heightCells,solid);
    int count=0;
    for(int i=0;i<dim*dim;i++) {
        int layers=0; for(rcSpan* p=solid.spans[i];p;p=p->next) if(p->area) layers++;
        require(layers<=63,"more than 63 compact layers in one column"); count+=layers;
    }
    if(!count) return {};
    require(count<=1000000,"too many compact spans in one tile");
    rcCompactHeightfield chf;
    ctx.check(rcBuildCompactHeightfield(&ctx,s.heightCells,s.climbCells,solid,chf),"compact heightfield");
    ctx.check(rcErodeWalkableArea(&ctx,s.border-3,chf),"erode radius");
    ctx.check(rcBuildDistanceField(&ctx,chf),"build distance field");
    // No arbitrary pruning of small islands; the padded heightfield is trimmed
    // back to the true tile interior by Recast's border regions.
    ctx.check(rcBuildRegions(&ctx,chf,s.border,0,0),"partition regions");
    require(chf.maxRegions < RC_BORDER_REG,"region count exceeds Recast border-bit budget");
    rcContourSet contours;
    ctx.check(rcBuildContours(&ctx,chf,1.0f,12,contours),"build contours");
    int upper=0;
    for(int i=0;i<contours.nconts;i++) upper+=std::max(0,contours.conts[i].nverts-2);
    if (!upper) return {};
    require(upper<=10000,"contour complexity exceeds per-tile 16-bit mesh edge budget");
    rcPolyMesh mesh;
    ctx.check(rcBuildPolyMesh(&ctx,contours,DT_VERTS_PER_POLYGON,mesh),"build polygons");
    if(!mesh.npolys) return {};
    require(mesh.npolys<=s.maxPolys && mesh.nverts<65535,"tile exceeds Detour reference budget");
    for(int i=0;i<mesh.npolys;i++) {
        require(mesh.areas[i]>0 && mesh.areas[i]<=32 && mesh.areas[i]!=2,"unexpected polygon area");
        --mesh.areas[i]; mesh.flags[i]=1;
    }
    dtNavMeshCreateParams p{};
    p.verts=mesh.verts; p.vertCount=mesh.nverts; p.polys=mesh.polys; p.polyAreas=mesh.areas; p.polyFlags=mesh.flags;
    p.polyCount=mesh.npolys; p.nvp=mesh.nvp; p.walkableHeight=s.height; p.walkableRadius=s.radius; p.walkableClimb=s.climb;
    p.tileX=tx; p.tileY=tz; p.cs=s.cs; p.ch=s.ch;
    p.bmin[0]=float(s.anchor(0,tx)); p.bmin[1]=s.lo[1]; p.bmin[2]=float(s.anchor(2,tz));
    p.bmax[0]=float(s.anchor(0,tx+1)); p.bmax[1]=mesh.bmax[1]; p.bmax[2]=float(s.anchor(2,tz+1));
    // v1 describes coarse faces, not a detail-height mesh. Detour generates its
    // standard local detail fan. BVH and offmesh links are not used by this path.
    unsigned char* ptr=nullptr; int len=0;
    require(dtCreateNavMeshData(&p,&ptr,&len),"dtCreateNavMeshData failed");
    std::unique_ptr<unsigned char,decltype(&dtFree)> owner(ptr,dtFree);
    require(len>0 && size_t(len)<=tileBytes,"built tile exceeds byte limit");
    // Canonicalize X/Z at a shared global voxel coordinate (one rounding, not
    // (float(tileOrigin)+local*cs)). Both sides of seams now agree even far out.
    auto* verts=reinterpret_cast<float*>(ptr+((sizeof(dtMeshHeader)+3)&~size_t(3)));
    for(int i=0;i<mesh.nverts;i++) for(int j:{0,2}) {
        int tile=j==0?tx:tz;
        verts[3*i+j]=float(double(s.lo[j])+double(tile*s.cells+mesh.verts[i*3+j])*s.cs);
    }
    return Blob(ptr,ptr+len);
}
} // namespace
void bake(const Settings& s, const std::vector<Triangle>& tris, std::vector<Slot>& slots) {
    assign(s,tris,slots);
    size_t sum=0; uint64_t work=0;
    for(size_t i=0;i<slots.size();i++) {
        auto& slot=slots[i];
        try { if (slot.rebuild) slot.bytes=build(s,int(i)%s.nx,int(i)/s.nx,tris,slot.candidates,work); }
        catch(const std::exception& e) { throw std::runtime_error("tile "+std::to_string(i)+": "+e.what()); }
        sum+=slot.bytes.size(); require(sum<=allTileBytes,"built tiles exceed 64 MiB");
    }
}
} // namespace roost
