# WorldTBS 性能工具与本机结果

结论见 [WorldTBS 性能：现行结论与本机数据](../../../docs/performance/WORLD-TBS.md)。这里的一切都是进程内对照，不安装服务、不连数据库、不改生产配置；所有 Go 文件带 `worldtbsperf` 构建标签，平时不参与构建。

| 路径 | 作用 |
|---|---|
| [`soak`](soak/main.go) | 负载驱动。`-scene mixed/after/far`，`-direct` 打开 `Config.DirectSiegeCommit`，`-z`、`-c`、`-city-size`、`-rounds`、`-epochs`，`-gap-us`（远区发出前的空闲等待，不计入远区时钟），`-ballast-mb`（不含指针的常驻内存）。每个窗口输出一行 JSON；完整有序回执的摘要写到 stderr。 |
| [`ab`](ab/main.go) | 逐组运行若干对照对象（`-arm 'name=path [驱动参数]'`，可重复，第一个是基准），相邻进程、轮换先后；给出每个进程的远区 p50 / p95 / p99、整批吞吐和逐对差。`-gogc`、`-p`、`-extra` 作用于所有对象。 |
| [`sweep`](sweep/main.go) | after 场景的相位扫描：按 `-delays` 逐点配对，给出 p95 逐对差中位数、更慢 / 更快的组数和符号检验 p 值；加 `-gc` 时用 `gctrace` 还原 GC 周期，统计每个进程里远区撞上标记阶段的请求占比，并逐组列出延迟 0。 |
| [`local.sh`](local.sh) | 一条命令的本机对照：构建、核对两种构图的回执摘要相同，再跑 `ab`（三个场景 × C=1/2，另加 64 MB 常驻内存的 after）和 `sweep -gc`（延迟 0、100、600 µs）。约 6 分钟，期间不要并行跑别的测量。 |

```sh
sh scripts/perf/worldtbs/local.sh /tmp/wtbs-local 12            # 目录必须尚不存在
# 单独使用：
go build -tags worldtbsperf -o /tmp/soak ./scripts/perf/worldtbs/soak
go run -tags worldtbsperf ./scripts/perf/worldtbs/ab -arm default=/tmp/soak -arm 'direct=/tmp/soak -direct' -scene mixed -c 2 -pairs 8
```

口径：每个进程连续 10 窗 × 96 轮，去掉 2 个预热窗和每窗前 16 轮，640 个正式远区请求取最近秩 p95；进程是配对单位。带 `-gc` 的运行有 `gctrace` 的打印扰动，只用来回答「慢请求落在哪一类、占比多少」，延迟结论取不带 `-gc` 的运行。

## 已归档的本机结果

都来自同一台 darwin/arm64 开发机，机器上同时有其他进程，不代表目标机。每个目录有 `host.txt`、文本摘要和 `SHA256.txt`。逐进程原始数据（`*.jsonl.gz`，合计约 8 MB）没有放进仓库，留在维护者本机的 `artifacts/perf/`；`SHA256.txt` 里有它们的校验值。

| 目录 | 内容 | 对照对象 |
|---|---|---|
| [`worldtbs-direct-20261129`](../../../docs/performance/benchmarks/worldtbs-direct-20261129/) | `local.sh` 的一次完整运行，12 组 | `default` 与 `direct` 是同一个驱动；`before`、`before-lean` 是减垃圾之前留下的可执行文件，仓库里不能重建，只作参照 |
| [`worldtbs-after-gc-20261128`](../../../docs/performance/benchmarks/worldtbs-after-gc-20261128/) | after 的 p95 归因：配对、GC 余量、常驻内存、按 GC 位置分类、分配剖面，12 组 | 三个只替换 `scheduler.go` 的构建：`stock` 是当时的默认；`named` 是评审过的显式前驱补丁；`lean` 是现在 `DirectSiegeCommit` 的构图 |
| [`worldtbs-sweep-20261129`](../../../docs/performance/benchmarks/worldtbs-sweep-20261129/) | 相位扫描，8 个延迟点 × C=1/2 × 20 组，带与不带 GC 占比各一轮 | 同上三个构建 |

后两个目录是用当时的一次性构建脚本产生的，脚本和那三个构建已不在仓库里；`build.txt` 记着当时三份 `scheduler.go` 的 SHA-256、冻结图指纹和回执摘要。
