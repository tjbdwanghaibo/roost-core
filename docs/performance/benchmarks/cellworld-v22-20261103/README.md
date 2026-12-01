# cellworld v2.2：game-demo 接入分区 Scene 的端到端演练

这个目录保存 game-demo 接入分区 Scene 之后的一次多进程端到端演练，以及同一时期的不回归结果。演练用真实客户端走完跨格攻击、Cell 进程崩溃重启等步骤，各步计数在 `e2e-evidence.json` 里。不回归全套在 `regression-summary.txt` 里逐项为 PASS，demo 机器人在普通场景（sid 1003）上 2 个全部成功。

CellWorld 本身的用法见 [CellWorld](../../../../gameplay/cellworld/README.md)。

## 测量时间与版本

2026-11-03，分支 `feat/seamless-world-prototype`，macOS（Apple M5）同机。

## 文件

| 文件 | 内容 |
| --- | --- |
| `strict-getter-red-before.txt` | `TestWorldWithAGetterThatRefusesAbsentEntities` 在修复前的红色输出。修复前 Node 会把每个 ID 放进加锁集合 |
| `self-mirror-red-before.txt` | `TestCellCrashPlayerReentersFromSnapshot` 的客户端断言在修复前的红色输出 |
| `e2e-drill.log` / `e2e-evidence.json` | `scripts/test-seamless-demo.sh` 的测试客户端输出与各步计数。其中 `cell_crash_trace` 是崩溃期间每 500ms 一次的 Base 路由状态，另有首末两次各进程的 `gm.scene.partition` 结果 |
| `e2e-partition-log-lines.txt` | 各 game 进程加入分区场景、刷怪的日志行 |
| `e2e-robots-sid1003.txt` | demo 机器人（`cmd/loadtest -count 2`）在普通场景（sid 1003）上的结果 |
| `regression-summary.txt` | 不回归全套的逐项结果与耗时 |

各进程的完整日志没有随仓库发布。

## 复跑演练

演练脚本是 [`scripts/test-seamless-demo.sh`](../../../../scripts/test-seamless-demo.sh)。它生成一个 game-demo 工程，起全部 demo 进程和额外的 game 进程，跑完测试客户端和 demo 机器人后停掉进程、删掉本次的库。

脚本需要私有的 Mongo 副本集、NATS JetStream 和 Redis。这次测量用的是 `scripts/mirror-local.sh` 起的私有实例，端口偏移 30000。etcd 由脚本自己在私有端口 58379 上起。

```sh
ROOST_DATAENGINE_IT_MONGO_URI=… ROOST_DATAENGINE_IT_NATS_URL=… ROOST_DATAENGINE_IT_REDIS_ADDR=… \
ROOST_SEAMLESS_ETCD_PORT=58379 ROOST_SEAMLESS_OUT=/abs/dir scripts/test-seamless-demo.sh
```

`ROOST_SEAMLESS_OUT` 要给绝对路径。客户端输出、`evidence.json` 和各进程日志都会留在这个目录里。

`self-mirror-red-before.txt` 对应的用例可以这样单独跑：

```sh
GOWORK=off go test -count=1 -run TestCellCrashPlayerReentersFromSnapshot ./gameplay/cellworld/
```

## 限制

- 这是同一台 Apple M5 机器上的一次运行。计数只说明这次演练各步的结果，不能当容量数据用。
- 测量之后脚本又加了进程和步骤（比如只做 Base 的 sid 1004），现在复跑的输出和这里的文件不会一一对应。
- 两份 `*-red-before.txt` 是修复前代码的输出，只能对照当时的代码看。
- `TestWorldWithAGetterThatRefusesAbsentEntities` 已经不在当前源码里，没法再单独复跑。
