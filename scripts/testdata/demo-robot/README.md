# game-demo Robot 单档入口

`scripts/perf/demo-robot.sh` 每次跑一档完整的 game-demo Robot 测试。它用当前 CLI 生成一个全新的 game-demo 工程，复用 `demo-drill/lib.sh` 启动 11 个服务，再用正式的 `bin/loadtest` 走总线登录、TCP 连接和完整的 `demo` 场景。想看 game-demo 在 100 或 200 人下能不能跑通整套场景、时间花在哪里，就读这一篇。

脚本不改 demo 的生产逻辑和场景。生成工程的开发配置会被改成指向私有依赖、平移端口，另外把单 IP 连接上限从 128 调到 512。

## 最短用法

```sh
# 默认是 2 人功能冒烟，不是容量测量。
DEMO_ROBOT_OUT=/private/tmp/demo-robot-smoke-new bash scripts/perf/demo-robot.sh

# 在获准的空闲测量窗口逐档运行；下面一次只选一档。
DEMO_ROBOT_COUNT=100 DEMO_ROBOT_MODE=burst \
  DEMO_ROBOT_OUT=/private/tmp/demo-robot-100-burst-new bash scripts/perf/demo-robot.sh
```

## 准备运行环境

`DEMO_ROBOT_OUT` 必须是一个**尚不存在的绝对路径**。脚本在里面创建本次私有的 mirror HOME 和工程，不会复用上一档的目录。每跑一档都换一个新目录。

依赖工具和 `mirror-local.sh` 相同，另外需要 etcd、jq、curl 和 Python 3。缺任何一个，脚本启动前就退出。

脚本固定这些编译和运行参数：

| 变量 | 值 |
| --- | --- |
| `GOMAXPROCS` | `0` |
| `GOWORK` | `off` |
| `GOFLAGS` | `-p=2 -mod=mod` |

正式测量不要和编译、race 测试、索引或其他负载同时跑。脚本在生成和编译完成后才采集 `host-before.txt`，然后启动 Robot。

## 选择档位

正式测量一共六档：`DEMO_ROBOT_COUNT` 取 `100` 或 `200`，`DEMO_ROBOT_MODE` 取下面三种之一。不设时是 2 人、`burst`。`DEMO_ROBOT_COUNT` 只接受 `2`、`100`、`200`。

| `DEMO_ROBOT_MODE` | 启动方式 | 传给 loadtest 的参数 |
| --- | --- | --- |
| `burst`（默认） | 一批启动全部 | `-ramp-step <count> -ramp-interval 0` |
| `ramp20` | 每秒加 20 人，第一批立即启动 | `-ramp-step 20 -ramp-interval 1s` |
| `ramp10` | 每秒加 10 人，第一批立即启动 | `-ramp-step 10 -ramp-interval 1s` |

`count` 是人数，每人执行一次完整场景。它不是每个请求的固定速率，也不能当作消息 TPS。

每档固定使用 `-executor pool -duration 0 -seed 1 -scenario demo -login bus`。

## 门槛

脚本保留正式 CLI 的门槛，失败时不会放宽门槛换绿：

| 门槛 | 判定内容 |
| --- | --- |
| 错误率 0 | 任何一个场景失败都算不通过 |
| drop 0 | 不能有因容量或调度丢弃的场景 |
| p95 16s | 判的是**除去 saga 组之后**的场景时间（`-p95-exclude-group saga`，指标 `p95_excluding:saga`） |

**saga 组**是场景里的 5 个 saga 状态轮询。这一组只看成败：没到期望终态，机器人照样失败并计入错误率。它的延迟只在 `groups.saga` 里报告，不参与 p95 门槛。

不通过时，脚本照样保留报告，并以非零退出。

## 设置端口

| 变量 | 默认值 | 说明 |
| --- | --- | --- |
| `DEMO_ROBOT_MIRROR_OFFSET` | macOS `21000`，其他 `37000` | 私有 mirror 的端口偏移，最大 `38135`，不能是共享环境用的 `1000`。缺省值让端口最大的 Mongo（27017 + 偏移）落在系统临时端口段之外 |
| `DEMO_ROBOT_PORT_SHIFT` | `31000` | 11 个服务的端口偏移，最大 `56235` |
| `DEMO_ROBOT_ETCD_PORT` | `35479` | 私有 etcd 的端口 |

启动任何依赖之前，脚本会检查这三组端口是否被占用、相互之间是否重叠。有一个不满足就立即失败。

同一组端口只能在前一档清理完成后复用。有别的任务在这台机器上并行时，先协调好偏移。

## 读输出

所有输出都在 `DEMO_ROBOT_OUT` 下：

| 文件 | 内容 |
| --- | --- |
| `robot.json` | 正式 runner 的原始快照。包含分消息的请求结果（`requests`）和逐步计时（`steps`），含义见 [Robot 压测与功能验收手册](../../../docs/genres/robot.md) 的“读懂压测报告与门槛”一节 |
| `robot.log` | loadtest 进程输出 |
| `loadtest-args.json` | 实际传给 loadtest 的参数 |
| `test.log` | Go 夹具输出。`TestDemoRobotCapacity` 必须恰好 1 个 PASS、零 SKIP，否则本档不通过 |
| `summary.json` | 从正式 JSON 汇总的成功、失败、取消人数，run 级最终错误及其分类，整场景分位数和门槛结果。`steps_by_mean_ms` 把各步骤按平均耗时从大到小排好。`groups` 原样带出 `groups.saga` 的组内时间（`group_ms`）和除去 saga 组的场景时间（`excluding_ms`） |
| `diagnostic-matches.json` | 带源文件和行号的日志匹配：Saga still / unknown / waiting，以及 `nest: sync timeout` |
| `logs/` | 服务日志 |
| `dependency-logs/`、`etcd.log` | 私有依赖的日志 |
| `game-metrics-before.txt`、`game-metrics-after.txt` | 负载前后的游戏指标 |
| `environment.txt` | 源码版本、工作树状态、Go 版本和本档参数 |
| `host-before.txt`、`host-after.txt` | 实际的 CPU、内存、swap 和 load |
| `project-source.tgz` | 本次生成的工程源码与配置 |
| `mirror-up.log`、`generate.log`、`dev-run.log`、`services.txt`、`cleanup.log` | 环境启动、工程生成、服务启动和收尾的日志 |

`summary.json` 里还有两项：

- `startup_saga_replay`：启动时各分区 saga 重放的原值，字段是 `sagas`、`messages`、`pending_inputs`、`last_event`。`pending_inputs:0` 不算等待。
- `state`：原报告缺失时是 `not_reported`，不会被当成零失败。

## 离线分析 Saga 等待

游戏指标里有 Saga 分段观测时，可以在计时结束后离线拆分等待时间：

```sh
python3 scripts/testdata/demo-robot/split-waits.py "$DEMO_ROBOT_OUT"
```

它用负载前后两份游戏指标相减，按逻辑主题和首投、重投，复算“追加到回调”和“回调到 worker”两段的样本数、均值、P95 桶上界和超过 4.096s 的次数。指标被重置、桶布局不一致或两段样本数不配对时，脚本报错。

## 回查赠礼和联盟轮询失败

设置 `DEMO_ROBOT_TRACE_GIFTS=1`，脚本会在计时和指标采样都结束后，按记录 ID 只读查询赠礼和联盟轮询失败的项。联盟记录的类型和已认证 owner 必须和启动回包一致。

结果写在 `summary.json` 的 `status_poll_readback` 里，分为预期终态、其他终态和未知三类。它不改变本档是否通过。缺失或无法明确关联的旧样本保持未知。

对已有的输出目录也可以离线复算：

```sh
python3 scripts/testdata/demo-robot/poll_evidence.py "$DEMO_ROBOT_OUT"
```

## 超时与清理

| 进程 | 超时 |
| --- | --- |
| loadtest 负载子进程 | 5 分钟 |
| Go 夹具 `TestDemoRobotCapacity` | 6 分钟 |

超时只结束本次的子进程。超时或门槛失败时，脚本照常保存日志、停止应用并清理私有依赖。

清理只碰本次的工程前缀和本次的私有 mirror。脚本不读共享环境，也不重置共享服务。

这个入口不在 pretag 的默认负载里。它登记在根包的真实依赖入口覆盖检查中。

## 限制

- 默认 2 人只是功能冒烟。要测容量，显式设置 `DEMO_ROBOT_COUNT=100` 或 `200`。
- 正式 RunSnapshot 没有逐个 Robot 的错误明细。不要用日志出现次数去补算事务失败数。
- 场景里的 Retry 会吞掉中间失败。日志里的 `gift/alliance saga still` 主要是最终失败的上下文，不能当成轮询总次数、受影响的玩家数或剩余积压。
- WorldStats 和 RecordEnter 的超时分别列出。AddExp 同时锁 Player 和 World，它的超时不能单独归因于 World 锁。
- 其他 Nest timeout 保留原日志。只有核对过调用上下文，才能归为 World 热点。
- 日志统计只覆盖保留下来的启动、负载和停止日志。零匹配不能证明整个运行期间没有等待。
- `status_poll_readback` 不等于独立的账本对账。
