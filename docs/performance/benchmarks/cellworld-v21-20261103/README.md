# CellWorld v2 与 NPC 心跳分档对照测量

这个目录是 CellWorld 原型的一组对照测量：同一台机器上交替跑 v2 和 v2 加 NPC 心跳分档，玩家分别分散在四个格和集中在一个格。每档跑 1000 和 5000 NPC/格两个量级。

这是原型量级的数据，不是容量保证。这份 README 只记录测量环境和方法，每一轮的数字在 [measure-v21-raw.txt](measure-v21-raw.txt)。

**NPC 心跳分档**是指附近没有玩家的 NPC 把心跳降到慢档，有玩家靠近时回到快档。原始输出和文件名里用 `d1` 标记它，用 `v2` 标记不分档的对照组。

## 测量时间与版本

2026-11-03 测量。代码在分支 feat/seamless-world-prototype 的 91a76ccd 上，包含心跳分档的实现，档位判断和 witness 共用同一份索引。

## 环境

| 项目 | 值 |
| --- | --- |
| 机器 | Apple M5，10 核，macOS 26.5.2 |
| 后台负载 | 测量期间机器有常驻后台负载，load average 约 4.5，swap 已用约 3.5GB |
| Go | go1.27.3 |
| nats-server | v2.14.5 |
| redis-server | 8.10.1 |
| 编译方式 | 非 -race |

## 负载

负载和 [v1](../cellworld-v1-20261103/README.md)、[v2](../cellworld-v2-20261103/README.md) 相同，只有预热时长不同：

| 参数 | 值 |
| --- | --- |
| 网格 | 2×2 |
| 格边 | 50000 |
| G | 3000 |
| H | 200 |
| R | 2500 |
| 进程 | 每格一个 OS 进程，进程里是带单实例锁的 App |
| NATS | 单机 nats-server |
| NPC | 每格 N 个，3 m/s 随机游走 |
| 玩家 | 父进程 Base 上 40 个，5 m/s 随机游走 |
| 测量窗口 | 20s |
| 预热 | 6s（v1 / v2 是 3s，这里加长到盖过降档滞后 IdleAfter 的 2s） |

心跳分档的参数：

| 参数 | 值 |
| --- | --- |
| IdlePeriod | 1s |
| WakeRadius | 等于 R，即 2500 |
| IdleAfter | 2s |

玩家分布有两种。`spread` 是玩家分散在整个网格里。`cell` 是 40 个玩家全部在格 (0,0) 内出生并游走。

## 运行方式

先编出测试二进制，再按档位设环境变量，每次跑一个组合：

```sh
GOWORK=off go test -c ./gameplay/cellworld/
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_IDLE_MS=<0|1000> ROOST_CELLWORLD_PERF_PLAYERS=<spread|cell> ./cellworld.test -test.run TestCellWorldMeasure -test.v -test.timeout 0
```

| 环境变量 | 取值 | 含义 |
| --- | --- | --- |
| `ROOST_CELLWORLD_PERF` | `1` | 打开这个测量，不设时用例跳过 |
| `ROOST_CELLWORLD_PERF_IDLE_MS` | `0` 或 `1000` | `0` 是 v2，不分档；`1000` 是心跳分档，慢档 1s |
| `ROOST_CELLWORLD_PERF_PLAYERS` | `spread` 或 `cell` | 玩家分散或集中在一个格 |

七次运行的顺序是：v2 spread、分档 spread、v2 spread、分档 spread、分档 cell、分档 cell、v2 cell。

## 文件

| 文件 | 内容 |
| --- | --- |
| [measure-v21-raw.txt](measure-v21-raw.txt) | 七次运行的原始输出 |
| [d1-red-before.txt](d1-red-before.txt) | 降档逻辑实现前，心跳分档用例的失败输出 |
| [d1-mutation-checks.txt](d1-mutation-checks.txt) | 变异检查：逐一放回一个错误，看对应用例是否失败 |
| [measure-v21-first-attempt.txt](measure-v21-first-attempt.txt) | 早期实现的输出，见下一节 |

## 早期实现的数据

第一版实现里，档位判断让每个 NPC 查 3×3 观察者桶。那一版只跑完 v2 和分档各一轮，之后改成和 witness 共用索引。那份输出保存在 [measure-v21-first-attempt.txt](measure-v21-first-attempt.txt)，5k 时区域心跳 p50 约 2.1～2.4ms。

## 限制

- 数据来自单机原型，所有格进程和 nats-server 在同一台机器上，不能当作容量保证。
- 测量时机器有常驻后台负载，load average 约 4.5，swap 已用约 3.5GB。绝对值会受它影响。v2 和分档是在同一台机器上交替运行的，两边受到的是同一份后台负载。
- 测量用例后来改过，现在没法完全复现这里的负载。不设变量时是 2250 NPC/格、1000 个玩家。加上 `ROOST_CELLWORLD_PERF_NPCS=1000,5000` 和 `ROOST_CELLWORLD_PERF_COUNT=40` 能对上 NPC 数和玩家数，但格的几何已经换成 `ROOST_CELLWORLD_PERF_SCALE` 的 demo 尺度（格边 7500），不再是这里的格边 50000。代码也变了，复跑的数字不能直接和这里对比。
