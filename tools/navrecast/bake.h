#pragma once
#include <algorithm>
#include <array>
#include <cmath>
#include <cstdint>
#include <stdexcept>
#include <string>
#include <vector>

namespace roost {
using Blob = std::vector<unsigned char>;
constexpr size_t MiB = 1024 * 1024;
constexpr size_t tileBytes = 8 * MiB, allTileBytes = 64 * MiB, jsonBytes = 64 * MiB;
inline void require(bool ok, const char* why) { if (!ok) throw std::runtime_error(why); }
struct Settings {
    int nx, nz, cells, agent;
    float lo[3], hi[3], cs, ch, radius, height, climb, slope;
    int border, heightCells, climbCells, maxTiles, maxPolys;
    double width() const { return double(cells)*cs; }
    double anchor(int axis, int tile) const { return lo[axis] + tile*width(); }
    void check();
};
struct Triangle {
    std::array<float,9> v;
    unsigned char area; // 已转换到 Recast 内部区域；标记 63 表示显式禁止行走。
};
struct Slot {
    bool rebuild = false;
    Blob bytes;                       // 未经 addTile 修改，可逐字节复用。
    std::vector<unsigned> candidates; // 仅脏瓦片使用，同一输入顺序。
};
void bake(const Settings&, const std::vector<Triangle>&, std::vector<Slot>&);
std::string asset(const Settings&, const std::vector<Slot>&);
} // namespace roost
