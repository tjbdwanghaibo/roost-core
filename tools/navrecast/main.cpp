#include "bake.h"
#include <cstdio>
#include <cstring>
#include <limits>
#ifdef _WIN32
#include <fcntl.h>
#include <io.h>
#endif

namespace roost {
static_assert(sizeof(float)==4 && std::numeric_limits<float>::is_iec559 && sizeof(int)==4);
static void read(void* p, size_t n) { require(fread(p,1,n,stdin)==n, "truncated RNB1 request"); }
template<class T> static T read() { T t; read(&t,sizeof t); return t; }
static void write(const void* p, size_t n) { require(fwrite(p,1,n,stdout)==n,"writing RNO1 failed"); }
static void word(uint32_t n) { write(&n,sizeof n); }
static int bounded(uint32_t n, uint32_t limit, const char* why) { require(n<=limit,why); return int(n); }
void Settings::check() {
    require(nx>0 && nz>0 && int64_t(nx)*nz<=16384 && cells>=4 && cells<=512,"invalid tile grid (max 16384 tiles; 4..512 cells per side)");
    for (int i=0;i<3;i++) require(std::abs(lo[i])<=100000 && std::abs(hi[i])<=100000 && hi[i]>lo[i],"invalid build bounds");
    require(cs>=.005f && cs<=100 && ch>=.001f && ch<=100,"invalid cell size/height");
    require(radius>0 && radius<=1000 && height>0 && height<=1000 && climb>=0 && climb<height && slope>=0 && slope<90,"invalid agent dimensions, climb (must be below height) or slope");
    require(height/ch<=255 && radius/cs<=127 && climb/ch<=255 && (double(hi[1])-lo[1])/ch<=8190,"agent or world exceeds voxel height/radius limits");
    for (int axis : {0,2}) {
        int n=axis==0?nx:nz;
        // The Go grid may be computed in float64 before serialization to float32.
        const double tol=8*std::numeric_limits<float>::epsilon()*std::max({1.,std::abs(double(lo[axis])),std::abs(double(hi[axis])),width()*n});
        require(hi[axis] <= anchor(axis,n)+tol && hi[axis]>=anchor(axis,n-1)-tol,"grid and build bounds disagree");
    }
    border=int(std::ceil(radius/cs))+3;
    heightCells=int(std::ceil(height/ch)); climbCells=int(std::floor(climb/ch));
    maxTiles=1; while(maxTiles<nx*nz) maxTiles*=2;
    maxPolys=std::min(32768,(1<<22)/maxTiles); // 10 salt bits left for Detour 32-bit refs.
}
static void run() {
    uint32_t endian=1; require(*reinterpret_cast<unsigned char*>(&endian)==1,"little-endian build required");
    char magic[4]; read(magic,4); require(!memcmp(magic,"RNB1",4),"expected RNB1");
    Settings s{};
    s.nx=bounded(read<uint32_t>(),16384,"nx exceeds grid limit"); s.nz=bounded(read<uint32_t>(),16384,"nz exceeds grid limit");
    s.cells=bounded(read<uint32_t>(),512,"tileSize exceeds limit"); s.agent=read<int32_t>();
    read(s.lo,12); read(s.hi,12);
    s.cs=read<float>(); s.ch=read<float>(); s.radius=read<float>(); s.height=read<float>(); s.climb=read<float>(); s.slope=read<float>(); s.check();
    int count=bounded(read<uint32_t>(),1000000,"more than one million source triangles");
    std::vector<Triangle> tris(count);
    double slopeCos=std::cos(s.slope*3.14159265358979323846/180.);
    for (Triangle& t : tris) {
        auto a=read<uint32_t>(); require(a<32,"area outside 0..31"); read(t.v.data(),36);
        for (int k=0;k<9;k++) require(t.v[k]>=s.lo[k%3] && t.v[k]<=s.hi[k%3],"triangle non-finite or outside build bounds");
        double u[3],v[3],norm[3]; for (int k=0;k<3;k++) { u[k]=double(t.v[3+k])-t.v[k]; v[k]=double(t.v[6+k])-t.v[k]; }
        for (int k=0;k<3;k++) norm[k]=u[(k+1)%3]*v[(k+2)%3]-u[(k+2)%3]*v[(k+1)%3];
        double len=std::hypot(norm[0],norm[1],norm[2]); require(len>0,"degenerate source triangle");
        // All slopes/walls still enter rasterization. At equal voxel tops an explicit
        // Not Walkable surface wins, including a coplanar overlay on ordinary ground.
        t.area = a==1 ? 63 : (norm[1]>0 && norm[1]>=slopeCos*len ? static_cast<unsigned char>(a+1) : 0);
    }
    uint32_t n=read<uint32_t>(); require(n==unsigned(s.nx*s.nz),"tile count mismatch");
    std::vector<Slot> slots(n); size_t total=0;
    for (auto& slot:slots) {
        auto len=read<int32_t>(); require(len>=-1 && len<=int(tileBytes),"invalid cached tile length"); slot.rebuild=len==-1;
        if (len>0) { total+=len; require(total<=allTileBytes,"cached tiles exceed 64 MiB"); slot.bytes.resize(len); read(slot.bytes.data(),len); }
    }
    require(fgetc(stdin)==EOF && !ferror(stdin),"trailing input or read failure");
    bake(s,tris,slots);
    auto json=asset(s,slots);
    write("RNO1",4); word(n); for (const auto& slot:slots) { word(uint32_t(slot.bytes.size())); if(!slot.bytes.empty()) write(slot.bytes.data(),slot.bytes.size()); }
    word(uint32_t(json.size())); write(json.data(),json.size()); require(fflush(stdout)==0,"output failure");
}
} // namespace roost
int main() {
#ifdef _WIN32
    _setmode(_fileno(stdin),_O_BINARY); _setmode(_fileno(stdout),_O_BINARY);
#endif
    try { roost::run(); return 0; } catch(const std::exception& e) { fprintf(stderr,"roost-navbake: %s\n",e.what()); return 1; }
}
