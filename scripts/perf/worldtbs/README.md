# WorldTBS 性能工具

这里是 WorldTBS 的本机性能对照工具：一个负载驱动和两个对照程序。用它比较默认构图和打开 `Config.DirectSiegeCommit` 的构图，看远区请求的延迟和整批吞吐差多少。结论和数据解读见 [WorldTBS 性能：现行结论与本机数据](../../../docs/performance/WORLD-TBS.md)。

一切都在进程内完成，不安装服务，不连数据库，不改生产配置。所有 Go 文件带 `worldtbsperf` 构建标签，平时不参与构建。

## 一条命令跑完整对照

在仓库根目录执行：

```sh
sh scripts/perf/worldtbs/local.sh /tmp/wtbs-local 12
```

第一个参数是输出目录，必须尚不存在。第二个参数是组数，默认 12。之后还可以追加 `'name=path [驱动参数]'` 形式的额外对照对象，它们排在两种构图之后。

整场约 6 分钟，串行执行。期间不要并行跑别的测量。

脚本依次做这些事：

1. 构建 `soak`、`ab`、`sweep`。
2. 用两种构图各跑一次 mixed 场景，核对两边的完整有序回执摘要相同，不同就退出。
3. 跑 `ab`：三个场景 × C=1/2，另加一轮 after 场景带 64 MB 常驻内存。
4. 跑 `sweep -gc`：after 场景，延迟 0、100、600 µs。

输出目录里的文件：

| 文件 | 内容 |
|---|---|
| `host.txt` | Go 版本、提交号、系统、CPU 和前后两次 `uptime` |
| `proof-default.txt`、`proof-direct.txt` | 两种构图的回执摘要 |
| `ab.txt` | 三个场景的对照摘要 |
| `ab-ballast.txt` | 带 64 MB 常驻内存的 after 对照摘要 |
| `sweep-gc.txt` | 远区请求撞上 GC 标记的占比 |
| `ab.jsonl.gz`、`ab-ballast.jsonl.gz`、`sweep-gc.jsonl.gz` | 逐进程原始数据 |
| `SHA256.txt` | 以上文件的校验值 |

## 单独跑一组对照

先构建驱动，再用 `ab` 比较：

```sh
go build -tags worldtbsperf -o /tmp/soak ./scripts/perf/worldtbs/soak
go run -tags worldtbsperf ./scripts/perf/worldtbs/ab -arm default=/tmp/soak -arm 'direct=/tmp/soak -direct' -scene mixed -c 2 -pairs 8
```

每个对照对象用 `-arm 'name=path [驱动参数]'` 指定，可以重复，第一个是基准。对照对象可以是同一个驱动加不同参数。`ab` 逐组运行这些对象，同一组里是相邻进程，先后顺序逐组轮换。它给出每个进程的远区 p50 / p95 / p99、整批吞吐和逐对差。

## 统计口径

- 每个进程连续跑 10 个窗口，每窗 96 轮。
- 去掉 2 个预热窗和每窗前 16 轮，剩下 640 个正式远区请求。
- p95 取最近秩。
- 进程是配对单位。
- 远区延迟只计远区请求自己的 Submit 到 Wait。

## 三个场景

| 场景 | 内容 |
|---|---|
| `mixed` | 城战 Submit 之后立刻发远区请求 |
| `after` | 等城战 Wait 返回后才发同一条远区战线 |
| `far` | 只有远区 |

## 参数

### soak

负载驱动。同一个引擎和同一组 worker 跨所有窗口存活。每个窗口的全部 Wait 返回并核验回执之后，才换入同样初始条件的有界内存账本。每个窗口输出一行 JSON，完整有序回执的摘要写到 stderr。

| 参数 | 默认值 | 作用 |
|---|---|---|
| `-scene` | `mixed` | 场景：`mixed`、`after` 或 `far` |
| `-direct` | 关 | 打开 `Config.DirectSiegeCommit` |
| `-z` | 2 | 区域 worker 数 |
| `-c` | 2 | 计算 worker 数 |
| `-city-size` | 128 | 攻城方数量，1 到 999（城的 ID 是 1000） |
| `-rounds` | 96 | 每个窗口的轮数 |
| `-epochs` | 10 | 窗口数，含预热 |
| `-gap-us` | 0 | 远区发出前的空闲等待，单位 µs，不计入远区时钟 |
| `-ballast-mb` | 0 | 不含指针的常驻内存，单位 MB。抬高堆目标，不增加标记工作 |
| `-allocs-profile` | 空 | 退出时把分配剖面写到这个路径。配合 `GODEBUG=memprofilerate=1` 运行可以采到每一次分配 |

### ab

| 参数 | 默认值 | 作用 |
|---|---|---|
| `-arm` | 无 | `name=path [驱动参数]`，可重复，第一个是基准 |
| `-scene` | `after` | 场景 |
| `-z` | 2 | 区域 worker 数 |
| `-c` | 1 | 计算 worker 数 |
| `-p` | 2 | 驱动进程的 `GOMAXPROCS` |
| `-city-size` | 128 | 攻城方数量 |
| `-rounds` | 96 | 每个窗口的轮数 |
| `-epochs` | 10 | 每个进程的窗口数 |
| `-warm-epochs` | 2 | 丢掉的开头窗口数 |
| `-drop` | 16 | 每个保留窗口丢掉的开头轮数 |
| `-gap-us` | 0 | 远区 Submit 之前的空闲等待，单位 µs |
| `-pairs` | 8 | 组数 |
| `-out` | 空 | 把原始数据按 JSON 行追加到这个文件 |
| `-extra` | 空 | 追加给所有对象的驱动参数，空格分隔 |
| `-gogc` | `100` | 驱动进程的 `GOGC`，只用于诊断 |

### sweep

`sweep` 做 after 场景的相位扫描。城战 Wait 返回后，驱动按 `-delays` 里的每个点空闲等待，再发远区请求。每个延迟点、每种计算 worker 数下，各对象相邻进程配对，先后逐组轮换，延迟点的先后也逐组轮换。它给出 p95 逐对差中位数、更慢 / 更快的组数和精确二项符号检验的双侧 p 值。

加 `-gc` 时，驱动进程另设 `GODEBUG=gctrace=1`。`sweep` 据此还原每个 GC 周期的起止，统计每个进程里远区提交时 GC 正在标记的请求占比，并逐组列出延迟 0 的 p95 与占比。

驱动进程固定用 `GOMAXPROCS=2`、`GOGC=100`、`-z=2`。

| 参数 | 默认值 | 作用 |
|---|---|---|
| `-arm` | 无 | `name=path [驱动参数]`，可重复，第一个是基准 |
| `-gc` | 关 | 加 `gctrace`，按 GC 位置给远区请求分类 |
| `-c` | `1,2` | 计算 worker 数，逗号分隔 |
| `-delays` | `0,50,100,200,300,400,600,1000` | 城战返回后的空闲等待，单位 µs，逗号分隔 |
| `-pairs` | 20 | 每个延迟点、每种 worker 数的组数 |
| `-epochs` | 10 | 每个进程的窗口数 |
| `-warm-epochs` | 2 | 丢掉的开头窗口数 |
| `-drop` | 16 | 每个保留窗口丢掉的开头轮数 |
| `-out` | 空 | 每个进程追加一行 JSON 到这个文件 |

## 读已有的本机结果

已有结果放在 `docs/performance/benchmarks/` 下以 `worldtbs-` 开头的目录里，都来自同一台 darwin/arm64 开发机。每个目录有 `host.txt`、文本摘要和 `SHA256.txt`。逐进程原始数据（`*.jsonl.gz`）没有放进仓库，`SHA256.txt` 里留着它们的校验值。

| 目录 | 内容 | 对照对象 |
|---|---|---|
| [`worldtbs-direct-20261129`](../../../docs/performance/benchmarks/worldtbs-direct-20261129/) | `local.sh` 的一次完整运行，12 组 | `default` 与 `direct` 是同一个驱动；`before`、`before-lean` 是减垃圾之前留下的可执行文件，只作参照 |
| [`worldtbs-after-gc-20261128`](../../../docs/performance/benchmarks/worldtbs-after-gc-20261128/) | after 的 p95 归因：配对、GC 余量、常驻内存、按 GC 位置分类、分配剖面，12 组 | 三个只替换 `scheduler.go` 的构建：`stock` 是当时的默认构图；`named` 是显式前驱的补丁；`lean` 是现在 `DirectSiegeCommit` 的构图 |
| [`worldtbs-sweep-20261129`](../../../docs/performance/benchmarks/worldtbs-sweep-20261129/) | 相位扫描，8 个延迟点 × C=1/2 × 20 组，带与不带 GC 占比各一轮 | 同上三个构建 |

后两个目录的 `build.txt` 记着三份 `scheduler.go` 的 SHA-256、冻结图指纹和回执摘要。

## 限制

- 测量只在进程内，不含网络、磁盘账本、多城并发或长历史。要估目标环境，需要在目标机上另测。
- 已有结果来自一台同时跑着其他进程的开发机，数字不能直接搬到目标机。
- 带 `-gc` 的运行有 `gctrace` 的打印扰动。它只用来回答慢请求落在哪一类、占比多少，延迟结论要取不带 `-gc` 的运行。
- `local.sh` 期间并行跑别的测量会污染结果。请让它独占机器跑完。
- `before`、`before-lean`、`stock`、`named`、`lean` 这些构建和产生后两个目录的构建脚本已不在仓库里，没法重建。这些数字只能作参照。
