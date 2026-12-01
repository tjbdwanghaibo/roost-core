# Robot / Gate 混合压测

这份报告测了三件事：单个真实账号经 Gate 打 strict WAL/Mongo 持久热点，1000 玩家加 10000 Entity 的内存业务与 Sync，以及重档 MMO 和少量 Saga 同机混跑。持久热点在 20 请求/s 一致并排空通过；100 请求/s 起初卡在 Mongo 投影排空，原因是验收夹具把投影降级成了逐笔，修好后同配置两次短测都能排空，但仍有少量丢拍。1000 玩家两档的 Sync 提交到客户端 P99 都在 10ms 以内。所有结果只来自一台 Mac 上的短测。

## 测量环境

数据在 2026-11-01 测得，代码是 v1.35.0（83d7a3b1）加当时的 Robot 与夹具改动。

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5（10 核） |
| 系统 | macOS arm64 |
| Go | 1.27.3 |
| GOMAXPROCS | 缺省 0 |
| 依赖 | 任务私有的 Mongo 8.0 副本集、Redis、三节点 NATS，不连云库或已有业务库 |

原始数据没有随仓库发布。

## 单账号持久热点

### 测试链路

入口是 `scripts/perf/gate-mixed.sh`。链路为：正式 account/Redis/NATS → TCP Gate → PB/Nest → strict WAL/Mongo → PB EntitySync。

- 一个 Player 和一个共享 World。
- 8 个 short worker，等待容量 65536，IO/long 用默认的 32/8。
- 10Hz heartbeat，每 20 拍修改一次 World。
- 普通 AddExp 同时修改 Player 和 World，包含 WAL fsync。
- Mongo 后台投影不在普通请求的回执等待之内。
- on_change 汇总 handler 的变化。夹具的 Interval=1h，专门用来证明主动唤醒，不是推荐的生产兜底配置。

### 结果

| 档位 | 测量区间 | 普通请求完成 | 丢拍 | 测量结束未投影 | 结论 |
| --- | --- | --- | --- | --- | --- |
| 100 请求/s | 30s | 2981 | 19 | 1906 | 排空再等 30s 仍剩 314，失败 |
| 20 请求/s | 30.0004s | 600 | 0 | 0 | 一致性及排空通过 |

100/s 卡在 Mongo 投影排空。测量结束时 committed=2996、projected=1090，没有冲突或投影错误。排空超时后 projected=2684、WALUnacked=314，记录到一次 context deadline。Gate 和 Sync 都没有超时。

原因是验收记录器隐藏了 MongoStore 的批量接口，这条夹具因此退化成逐笔投影加 checkpoint。根因和修复后的复测见下一节。这次失败反映的是夹具问题，不是正式 MongoStore 的容量。20/s 是另加的一档，不替代 100/s 的结果。100/s 档为了补定位日志重跑过几次，最后一次确认卡在 drain，这几次不算独立的性能样本。

20/s 全程包含 300 次心跳和 15 次心跳修改，最后多发 1 次双实体排空事务。请求总数 601，TPS 只计测量区间的 600 次。RPC 成功 601，失败、超时、拒绝都是 0。最终 WAL=0、投影冲突=0，重复投影和 DAO 冷水合结果一致。

| 客户端指标 | 样本数 | P99 | 最大值 |
| --- | --- | --- | --- |
| PB 请求回复 | 601 | 12.01ms | 14.51ms |
| Full 应用 | 2 | 2.77ms | 2.77ms |
| Delta 应用 | 601 | 13.09ms | 14.76ms |
| Remove 应用 | 1 | 0.52ms | 0.52ms |

Sync 延迟从动作发起算到成功解码并应用，业务值核对通过才记一个样本。时钟是同进程单调时钟，分位数按约 9% 的桶宽估算。没有超过 50ms 的样本。Full 和 Remove 样本很少，说明不了冷启动容量。

| 资源 | 值 |
| --- | --- |
| TCP 读 | 101780 字节 |
| TCP 写 | 11068 字节 |
| CPU（客户端与服务端合进程） | 3.63 秒 / 30.07 秒（单核 12.08%） |
| RSS 生命期高水位 | 105185280 字节 |
| 采样 goroutine 峰值 | 524 |

TCP 字节数包含握手、回复、同步与重连。资源数不含依赖进程，所以不能用它们排除 Mongo 磁盘瓶颈。

### 复跑

脚本需要三个隔离依赖的地址：`ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_REDIS_ADDR`、`ROOST_DATAENGINE_IT_NATS_URL`。由你自己按隔离环境设置，凭据不要写进报告。

```bash
ROOST_PERF_CPU=0 ROOST_GATE_LOAD_SECONDS=30 ROOST_GATE_LOAD_RATE=20 \
  ROOST_PERF_LABEL=gate-stable-new bash scripts/perf/gate-mixed.sh
# 较高输入档；失败结果也要保留。
ROOST_PERF_CPU=0 ROOST_GATE_LOAD_SECONDS=30 ROOST_GATE_LOAD_RATE=100 \
  ROOST_PERF_LABEL=gate-hotspot-new bash scripts/perf/gate-mixed.sh
```

脚本在排空前会先保存 `result.json.load-phase.json`（verified=false）。即使后面的排空失败，负载阶段的数据也留得下来。

## 投影积压的根因与修复后复测

### 修复前

修复前的诊断用同样的 100/s × 30s、strict WAL、私有 Mongo/Redis/NATS：

- 普通请求完成 2956，丢拍 44。
- 负载结束时 WALUnacked=1921。排空 30s 超时后仍剩 496，projected=2477，记录到一次 context deadline。
- 单笔 Store 调用 2478 次，累计 26566.27ms，均值约 10.72ms，最长 81.94ms。

这些计时只包含 Store 调用，不含 WAL checkpoint，所以剩余耗时不能全部算到 fsync 头上。

### 根因

问题在 `codegen/internal/roost/testdata/gate/consumer_test.go.txt`。修复前，`gateProjection` 记录器只实现了 Project，把目标 MongoStore 的 BatchProjectionStore 藏了起来。

`framework/dataengine/engine/projector_replay.go` 遇到非批量 Store 时逐单元投影并立即 checkpoint，因为这类目标没有承诺批量重放安全。共享的 Player/World 本来就在同一条冲突链上，加并行 worker 也消除不了这次降级。

生产 MongoStore 本来就实现了批量接口。修复只动验收夹具，没有改框架的持久策略。

### 修复

只有目标明确实现 BatchProjectionStore 时，才用批量记录包装，同时转发目标的普通/Remote 并行能力。失败的批次不记为成功。

> **注意**：给 Store 加装饰层时，要保留它的能力契约。只转发最低接口会让投影降级，这时测出来的数不能当生产容量。

### 修复后结果

| 同配置 100/s × 30s | 普通完成 / 丢拍 | 负载末 WALUnacked | 排空后 WALUnacked | 批量调用 / 记录 | 单笔调用 | Store 累计时间 |
| --- | --- | --- | --- | --- | --- | --- |
| 修前诊断 | 2956 / 44 | 1921 | 496（排空失败） | 0 / 0 | 2478 | 26566.27ms |
| 修后第 1 轮 | 2981 / 19 | 6 | 0 | 947 / 2954 | 43 | 11027.90ms |
| 修后第 2 轮 | 2985 / 15 | 4 | 0 | 947 / 2959 | 42 | 11107.94ms |

修后两轮最终 committed/projected 分别是 2997/2997 和 3001/3001。投影失败和冲突都是 0，DAO 一致性和 WAL 重开检查通过。

读这张表时注意几点：

- 最终报告还计入了 1 次双实体排空请求，所以 Completed 比表里的普通请求多 1。heartbeat 修改另计。
- 统计快照的字段不是原子采集的。不要用某一瞬间的 committed−projected 代替 WALUnacked。
- 第 1 轮 WALSyncs=2997，strict 事务的 fsync 没有减少。checkpoint 是按已有的重放安全契约合并的。

Sync delta P99 两轮都是 18.477ms，最大值分别是 25.764ms 和 33.881ms。

这两次接近 100/s 的短测说明积压问题已经解决。但两轮仍分别丢了 19 和 15 个输入，所以不能据此说 100/s 能无限持续或不丢拍。Mongo 持久等级、排空时限都没有放宽，原来的失败数据也保留着。

修后结果 JSON 里的 ProjectionDiagnostics 和负载末的 phase 文件记录了单笔和批量的调用次数、记录数、Store 累计与最长耗时。负载阶段和排空阶段要分开看。

复跑仍用上一节的 `gate-mixed.sh`，速率设 100/s，换一个新的 label。开跑前先等所有编译和其他压测结束。

## 1000 玩家 / 10000 Entity

### 测试配置

两档都跑 30 秒，用正式生成的 Unit/DAO：

- 1000 玩家，每人每秒 10 条消息，经 Gate/NATS 接入。
- 10000 个 Entity 挂正式 heartbeat。
- AOI 每人最多 50 个，含自己。
- on_change 加 50ms 周期兜底。
- short=8、io=8、等待容量=65536、GOMAXPROCS=0。

这个夹具是内存业务和事务提交，结果不能套用到上面的 strict WAL/Mongo 热点。普通消息和心跳分别校验计数和最终 DAO。

### 结果

| 档位 | 普通消息/s | 心跳回调/s | Entity 修改/s | 消息 P99 | 服务端消息 P99 | 提交→客户端 P99 / max | Sync 超 50ms |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 1Hz / 1% 变化 | 9998.8 | 9995.5 | 199.9 | 12.13ms | 3.70ms | 6.27 / 14.86ms | 0/146550 |
| 10Hz / 5% 变化 | 9998.3 | 99949.8 | 5497.3 | 11.70ms | 3.40ms | 8.20 / 29.44ms | 0/1353586 |

两档普通请求各 300000 次，零拒绝。最终计数、DAO、Sync 值和延迟门禁都通过。两档实际可见数分别是 26～50 和 28～50。

heartbeat 批量模式不逐拍测完整的调度队列。它的回调 Completion P99=0.01ms 不代表计划拍到客户端只要 0.01ms，所以表里单列的是 Sync 提交到应用。

输入发生器、客户端和服务器在同一台机器上，没有跨机网络。

### 复跑

入口是 `scripts/perf/nest-game.sh`。Gate 模式需要你提供隔离 NATS，地址填在 `ROOST_DATAENGINE_IT_NATS_URL`。

```bash
ROOST_PERF_CPU=0 ROOST_PERF_COUNT=1 ROOST_NEST_GAME_ENTITIES=10000 ROOST_NEST_GAME_PLAYERS=1000 \
  ROOST_NEST_GAME_MESSAGES_PER_PLAYER=10 ROOST_NEST_GAME_SHORT_WORKERS=8 ROOST_NEST_GAME_IO_WORKERS=8 \
  ROOST_NEST_GAME_SHORT_QUEUE=65536 ROOST_NEST_GAME_HEARTBEAT_DRIVER=heartbeat ROOST_NEST_GAME_GATE=1 \
  ROOST_NEST_GAME_SYNC=1 ROOST_NEST_GAME_DURATION=30s \
  ROOST_NEST_GAME_HZ=1 ROOST_NEST_GAME_DIRTY=1 bash scripts/perf/nest-game.sh
```

10Hz 档把最后两个变量换成 `ROOST_NEST_GAME_HZ=10 ROOST_NEST_GAME_DIRTY=5`。

## 重档与少量 Saga 同机混合

### 测试配置

把上面的 10Hz/5% 档延长到 60 秒，同时运行正式的 `TestRealSagaJSScanLevel`：

- 场景 native-forward，并发 1，预热 5 秒，16 分区。
- 参与方用 8 个 short worker。
- 默认 pipelined 异步完成，不是 strict。
- GOMAXPROCS 环境设为 0，运行时取 10。

两个测试进程共享宿主机和同一个 NATS 集群，Saga 另外用同一个隔离 Mongo。这是资源干扰测试，不是在同一个生成业务服务里调用 Saga 的端到端测试，也没有 Remote 分支。

### 结果

MMO 部分：

- 普通消息 9999.4/s。
- Sync 提交→应用 P99 10.37ms，最大 52.83ms，3/2649391 个样本超过 50ms。
- 计数、数据和 P99 门禁都通过。长尾样本保留在结果里。

Saga 部分：

- 共 1611 笔，稳态 26.89/s，约等于普通消息量的 0.27%。
- P50 36.79ms，P99 65.15ms。
- 异常终态、未知发布、未解决事务都是 0。
- Nest/Mongo 余额核对通过。积压峰值 3，负载结束和排空后都是 0。

Saga 延迟不套用客户端状态 Sync 的 50ms 指标。

### 复跑

先把两边都编译好再并行加压。加压期间不要同时跑 race、编译或索引。

1. 编译 Saga 测试二进制：

   ```bash
   go test -tags integration -c -o <新目录>/saga.test ./framework/saga
   ```

2. 设置环境变量后运行二进制的 `-test.run '^TestRealSagaJSScanLevel$'`：

   | 变量 | 值 |
   | --- | --- |
   | `ROOST_NATS_CLUSTER_URL` | 任务私有三节点集群地址 |
   | `ROOST_DATAENGINE_IT_MONGO_URI` | 隔离 Mongo 副本集地址 |
   | `ROOST_SAGA_SCAN_OUTPUT` | 新的 JSON 路径 |
   | `ROOST_SAGA_SCAN_SCENARIO` | `native-forward` |
   | `ROOST_SAGA_SCAN_CONCURRENCY` | `1` |
   | `ROOST_SAGA_SCAN_SECONDS` | `60` |
   | `ROOST_SAGA_SCAN_WARMUP` | `5` |
   | `ROOST_SAGA_SCAN_NEST_WORKERS` | `8` |

3. 同时按上一节的 10Hz 档配置运行 `nest-game.sh` 编译出的 `nest-game.test`，另设 `ROOST_NEST_GAME_DURATION=60s`，`ROOST_NEST_GAME_OUTPUT` 设为新的 JSON 路径。

两边的退出码和数据断言都要检查。

## 限制

- 只在一台 Apple M5 上做了短测。没有 Linux、跨机或设备容量的结论。
- 持久热点只测了一个真实账号，不是 1000 人场景。
- 账号上游用的是测试 HMAC，没有覆盖第三方平台登录。
- WAL 重开和对象冷水合的检查不能代替进程被 SIGKILL 后的恢复测试。
- 持久热点没有混入 Remote 或 Saga。Saga 只在单独的混合档里同机运行。
- 没有 Remote 或原生 C++ 解码的容量结论。
- 100/s 持久热点修复后仍有丢拍，没有测过更长时间的持续容量。
- 目标拓扑、多服资产守恒、完整服务恢复和移动引擎需要单独验收。
