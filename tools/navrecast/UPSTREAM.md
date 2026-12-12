# 上游出处和校验

`third_party/recastnavigation/` 内的 **26 个文件**逐字节取自 [recastnavigation/recastnavigation](https://github.com/recastnavigation/recastnavigation) 的官方发布标签 [v1.6.0](https://github.com/recastnavigation/recastnavigation/releases/tag/v1.6.0)，未改变源代码或授权声明。

- 附注标签 Git 对象（SHA-1）：b4554541b658630816dba41466eb1cefb624519e
- 标签所指提交：[6dc1667f580357e8a2154c28b7867bea7e8ad3a7](https://github.com/recastnavigation/recastnavigation/tree/6dc1667f580357e8a2154c28b7867bea7e8ad3a7)
- 所选文件内容清单的 SHA-256：`2ca10b18be55b8098a5ad5751585c2918712364e3cee167175d36969d40c70a9`
- 原始授权：[License.txt](third_party/recastnavigation/License.txt)（zlib）。

可复核（仓库根目录执行；只读）：

```sh
git ls-remote https://github.com/recastnavigation/recastnavigation.git \
  refs/tags/v1.6.0 'refs/tags/v1.6.0^{}'
(cd tools/navrecast/third_party/recastnavigation && \
  find . -type f | LC_ALL=C sort | xargs shasum -a 256 | shasum -a 256)
```

只带 Recast 高度场、栅格化、过滤、侵蚀、分区、轮廓和多边形构建，以及 Detour ground tile builder 和 tile/link core 所需的头文件及 `.cpp`。不带 Demo、Unity、Crowd、TileCache、Detour 查询、Recast 的 detail 高度采样或完整上游构建系统。`roost-navbake` 的协议、调用、缓存检查、资产导出和测试是本项目代码，不是上游 API。
