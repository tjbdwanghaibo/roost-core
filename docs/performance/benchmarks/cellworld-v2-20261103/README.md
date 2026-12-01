# CellWorld v2 原型测量

这个目录记录 CellWorld v2 原型在单机多进程下的一次测量。负载和 [v1 的测量](../cellworld-v1-20261103/README.md)相同，两者可以直接对照。目录里只有环境说明和原始输出，没有另外整理结论，数字请直接看 `measure-v2-raw.txt`。数据是原型量级，只适用于单机。

## 测量时间与版本

数据在 2026-11-03 测得。代码在分支 `feat/seamless-world-prototype` 上，基线是 ce9f4126。测量时工作树里还有未提交的 `process_test.go` 和 `measure_test.go`，内容就是随后的提交 0f8b3942。

## 环境

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5，10 核，macOS 26.5.2 |
| Go | go1.27.3 |
| nats-server | v2.14.5 |
| redis-server | 8.10.1 |

## 负载

负载和 v1 相同：

- 2×2 网格，格边 50000、G 3000、H 200、R 2500。
- 每格一个 OS 进程，单机一个 nats-server。
- 每格 N 个 NPC，以 3 m/s 随机游走。N 取 1000 和 5000 两档。
- 父进程 Base 上有 40 个玩家随机游走。

## v2 和 v1 的差别

- 每个 Cell 子进程是带单实例锁的 App，锁放在它私有的 redis-server 上。
- NPC 和玩家都是 Nest 实体，各有一个 50ms 心跳。
- 区域表放在 Scene 实体上。
- Base 进程多了 Sync mirror：witness 交给 entitysync Manager，再由客户端替身解帧。

## 复跑

测量命令如下。这组数据是连续执行两轮得到的，没有开 `-race`。

```sh
ROOST_CELLWORLD_PERF=1 GOWORK=off go test -count=1 -run TestCellWorldMeasure -v -timeout 0 ./gameplay/cellworld/
```

要得到和这里相同的负载，请在提交 0f8b3942 上运行。当前代码里 `measure_test.go` 的缺省值已经改过，见下面的限制。

## 目录里的文件

| 文件 | 内容 |
| --- | --- |
| `measure-v2-raw.txt` | 两轮测量的原始输出 |
| `mirror-red-before.txt` | Sync mirror 测试在修复前的失败输出 |
| `mutation-checks.txt` | 三处代码变异后测试断言的失败输出 |
| `probe-heartbeat-cost.txt` | 空心跳成本探针的输出 |

## 限制

- 数据来自单机 macOS，Cell 和 nats-server 同机运行。它是原型量级，不能当作多机部署的容量。
- 当前的 `measure_test.go` 改过缺省值：NPC 档位、玩家数和格的几何都和这次不同。在当前代码上照抄上面的命令，测的不是这组负载。
