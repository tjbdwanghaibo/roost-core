# 物理房间 Go 分配 profile 与削减

这个目录保存物理房间 8 房间负载下 Go 分配削减的原始输出、profile 和测量脚本。按 `m-c8.txt` 的中位数，机关 8 房间从 81.57MB/s 降到 31.15MB/s，普通 8 房间从 70.04MB/s 降到 27.38MB/s。这些数据对应 [PHYSICS-ROOM-SERVICE](../../../framework/PHYSICS-ROOM-SERVICE.md) “Go 分配”一节的第一组削减，结论、逐项改动和效果表都在那一节。

## 测量环境与负载

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5（10 核） |
| 系统 | macOS 26 |
| Go | 1.27.3，GOMAXPROCS=10 |
| 原生库 | PhysX 4.1.2 ABI 2 arm64 动态库 |
| 负载 | `TestMultiRoomReplicationLoad` 的 crowd/8 与 mechanisms/8 |
| 时长 | 预热 1 秒，采集 5 秒 |
| 测量时间 | 2026-10-29 |

分配是进程级统计，包含测试驱动本身。

## 二进制标签与提交

标签 `before` 是基线 c8825078 加上测试提交 `48607d55` 编出的二进制。`48607d55` 只给负载输出增加报告字段。

测量跑在 rebase 进 main 之前的等价提交上。下面文件表里的提交号已换成 main 上的对应提交，物理房间依赖的代码与测量时逐字相同。pprof 文件名保留了 rebase 前的前缀 92f7e6f9，它对应 main 上的 `c59eb16e`。

## 文件

| 文件 | 内容 |
| --- | --- |
| `baseline-6levels.txt` | 基线（c8825078）六档各一次的原始 `MULTI_ROOM_RESULT` |
| `m-c1.txt` … `m-c8.txt` | 逐项改动的同机交替 3 轮原始输出（标签对应前后两个测试二进制；c6 为 4 个二进制交替） |
| `m-final.txt` | 基线与 `c59eb16e` 交替 3 轮 |
| `m-c8.txt` | 基线、`c59eb16e`（c7）、`188e302e`（c8）交替 3 轮，即“Go 分配”一节第一组削减前后的表 |
| `baseline-mechanisms8.alloc.pprof` / `baseline-alloc-top.txt` | 基线机关 8 房间 alloc profile（memprofilerate=65536）及 top |
| `92f7e6f9-mechanisms8.alloc.pprof` / `92f7e6f9-alloc-top.txt` | `c59eb16e` 同口径 profile 及 top |
| `baseline-8rooms.cpu.pprof` / `baseline-cpu-top.txt` | 基线两档 8 房间单独一次 CPU profile |
| `measure.sh` / `summ.py` | 交替运行与中位数汇总脚本 |

## 复跑

`measure.sh` 接收若干 `标签=测试二进制` 参数，进入 `wiring/physicsroom`，按轮次交替运行每个二进制，只保留 `MULTI_ROOM_RESULT` 行。脚本自己设置 `ROOST_PHYSICS_LOAD=1`。环境变量 `ROUNDS` 控制轮数，默认 3。`RUN` 控制测试正则，默认 `TestMultiRoomReplicationLoad/(crowd|mechanisms)/8$`。它是 zsh 脚本，要在仓库里运行。脚本会进入别的目录，所以二进制要写绝对路径。

`summ.py` 读 `measure.sh` 的输出，按场景、房间数和标签分组，打印各项指标的中位数和每轮样本。GC 次数只列样本，不取中位数。在本目录运行：

```sh
./measure.sh before=/abs/path/before.test after=/abs/path/after.test > m.txt
python3 summ.py m.txt
```

测试二进制要先构建好 PhysX 原生库，再带 `physx` 构建标签、在开启 cgo 的环境里编出。在仓库根目录运行，例如：

```sh
go test -c -tags physx -o /abs/path/after.test ./wiring/physicsroom
```

## 限制

- 数字只在本目录内互相比较，和别的机器、别的版本上的结果不能直接对照。
- 分配和 GC 统计的是整个测试进程，含驱动，不含 PhysX 原生堆，也不是 RSS。
- 只测了 8 房间两档。其他房间数只有基线的六档单次结果（`baseline-6levels.txt`）。
