# 物理房间长稳、RSS 与原生内存（macOS ARM64）

这个目录是物理房间 20 分钟长稳测试的原始数据和脚本，用来判断物理房间长时间运行时 Go 堆和 PhysX 原生内存会不会无界增长。想核对结论背后的数据，或者想在自己的机器上复跑，就读这篇。结论和分析写在 [物理房间 service](../../../framework/PHYSICS-ROOM-SERVICE.md) 的“长稳与内存”一节。

8 个机关房间连续跑 20 分钟。预热 300 秒后的稳定窗口里，估算原生内存均值 13.702MB，斜率 +0.0033MB/分钟。PhysX 侧 malloc 已分配 9.643MB，斜率 +0.0018MB/分钟。goroutine 一直是 206。没有发现无界增长。

## 测量环境与负载

测量时间与版本：2026-10-29，提交号见下面的文件表。

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5（10 核） |
| 系统 | macOS 26.5.2（25F84） |
| Go | 1.27.3，GOMAXPROCS=10 |
| PhysX | 4.1.2 ABI 2 arm64 动态库 |
| 测试 | `TestPhysicsRoomSoak` |
| 负载 | 机关场景 8 房间 × 20 逻辑客户端，每房 83 个非静态刚体 |
| 调用方式 | 直接调用 Service，不含 Gate/NATS/TCP |

## 文件

| 文件 | 内容 |
| --- | --- |
| `soak20-go.tsv` / `soak20-proc.tsv` / `soak20-summary.txt` | `067d4606`（物理房间依赖的产品代码同 `ddc3d3d0`）20 分钟：测试内每 15 秒的 Go 运行时指标、RSS 与频率；进程外每 30 秒 footprint、每 2 分钟 vmmap；汇总（预热 300 秒后的斜率） |
| `soak4-final-go.tsv` / `soak4-final-proc.tsv` / `soak4-final-summary.txt` | `c3946490`（两项削减之后）同口径 4 分钟复跑 |
| `m-frame.txt` | `067d4606` 与 `e04c2efd`（`ReplicationFrame` 改切片）交替 3 轮，`MULTI_ROOM_RESULT` 原始输出 |
| `m-spatial.txt` | `e04c2efd` 与 `c3946490`（`SpatialFrame` 改切片）交替 3 轮（`f9e01cfc` 只改未排序输入的复制路径与注释，对原生有序输出无影响） |
| `m-final.txt` | `067d4606` 与 `c3946490` 交替 3 轮，即合计 |
| `0b8e20ff-*.alloc.pprof` / `-alloc-top.txt`、`0d6be921-*` | 机关 8 房间 alloc profile（memprofilerate=65536）与 top |
| `run.sh` / `sample.py` / `summ.py` | 长稳运行、进程外采样（footprint / vmmap）、汇总脚本 |

两份 `*-summary.txt` 是 `summ.py` 的输出：每项指标的起点、预热结束、终点、稳定窗口均值和每分钟斜率。`soak4-final-summary.txt` 的稳定窗口从 60 秒算起。

## 提交号

测量跑在 rebase 进 main 之前的等价提交上。上面文件表里的提交号已经换成 main 上的对应提交，物理房间依赖的代码逐字相同，说明见 [物理房间 service](../../../framework/PHYSICS-ROOM-SERVICE.md) 的“Go 分配”一节。

pprof 文件名的前缀是 rebase 之前的提交号，和上表里 main 上的提交号不同。

## 复跑长稳测试

先编出测试二进制，再用 `run.sh` 跑，最后用 `summ.py` 汇总：

```sh
GOWORK=off go test -tags physx -c -o /tmp/soak.test ./wiring/physicsroom
docs/performance/benchmarks/physicsroom-soak-20261029/run.sh /tmp/soak.test /tmp/soak20 20   # 约 20 分钟
python3 docs/performance/benchmarks/physicsroom-soak-20261029/summ.py /tmp/soak20/go.tsv /tmp/soak20/proc.tsv 300
```

`run.sh` 的参数是 `<soak.test 二进制> <输出目录> [分钟=20]`。分钟数取值 (0, 55]，超出时测试直接失败，上限来自房间寿命上限 1 小时。它在输出目录写出 `go.tsv`、`proc.tsv` 和 `test.log`。下面的环境变量可以调整采样节奏：

| 环境变量 | 含义 | 缺省 |
| --- | --- | --- |
| `INTERVAL` | 测试窗口秒数 | 15 |
| `SAMPLE` | footprint 采样间隔秒数 | 30 |
| `VMMAP_EVERY` | 每几次 footprint 跑一次 vmmap | 5 |

`summ.py` 的第三个参数是预热秒数，缺省 300。

## 复跑交替测量

`m-*.txt` 的交替测量用的是 [physicsroom-alloc-20261029](../physicsroom-alloc-20261029/README.md) 里的 `measure.sh` 和 `summ.py`。

## 限制

- vmmap 会挂起目标进程约 0.4～0.5 秒。`soak*-proc.tsv` 里 `vmmap_ms` 非空的时刻，对应测试窗口的物理均频偏低，判断频率时要排除这些窗口。
- 只在 macOS ARM64 上测过，Linux 未测。
- 负载直接调用 Service，结果不含 Gate、NATS 和 TCP 的开销。
