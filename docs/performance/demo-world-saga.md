# game-demo：World 写入与 Saga 首次投递等待

本报告记录 100 个机器人运行完整 `game-demo` 场景时的本机基线：比较同秒入场（`burst`）与分批入场（`ramp20`）的整体耗时、Saga 首次投递（首投）两段等待分布，以及共享 World 写入 handler 的持久化语义。

数据采集自单台 darwin/arm64 开发机（Go 1.27.3），使用 `scripts/perf/demo-robot.sh`，每档各自独立启动一套私有依赖（etcd、Mongo、Redis、NATS）与全新生成工程。数字仅用于定位等待分布，不作生产容量承诺。

## 核心结论

- **整体通过**：100 人同秒入场与分批入场（每秒 20 人）均实现 **100/100** 完整场景成功，无调度丢弃、无命令执行前过期；整场景耗时 P95 分别为 **29.41s**（同秒）与 **24.45s**（分批）。
- **赠礼与补偿终态一致**：每档结束后协调器中均存在 100 笔 `completed` 与 100 笔 `compensated` 赠礼记录，第 20 步等待补偿的 P95 均为 **7.70s**（最多轮询 23 / 21 次）。
- **等待集中在回调之前**：把首投拆成“追加 → 进入消费者回调”和“回调 → 开始处理”两段后，绝大部分延迟发生在进入回调之前（含 broker 排队与串行消费者背压），回调内部排队极短。

## 首次投递两段拆解

**首投**指 Saga 消息的第一次投递（不含重投）。两段耗时统计自同一次投递（P95 为累计直方图桶上界，最小桶 1ms）：

| 逻辑主题与入场模式 | 首投样本数 | 追加 → 进入回调（均值 / P95 桶上界） | 回调 → 开始处理（均值 / P95 桶上界） |
| --- | ---: | ---: | ---: |
| `gift_item.deliver` 同秒（burst） | 200 | 370.8 ms / 2048 ms | <0.001 ms / 1 ms |
| `gift_item.deliver` 分批（ramp20） | 200 | 170.0 ms / 1024 ms | <0.001 ms / 1 ms |
| `saga.start` 同秒（burst） | 500 | 2614.2 ms / 8192 ms | 45.9 ms / 256 ms |
| `saga.start` 分批（ramp20） | 500 | 1900.0 ms / 4096 ms | 39.6 ms / 256 ms |

### 其他各段参考均值（game 进程）

按 `game-metrics-after.txt` 减去 `game-metrics-before.txt` 统计（均值 = `Δsum_nanos / Δcount`，各段非同一批请求，不可直接相加）：

| 阶段 | 同秒均值（ms） | 分批均值（ms） |
| --- | ---: | ---: |
| outbox 入队 → 尝试发布 | 71.5 | 66.3 |
| outbox 单次发布 | 11.1 | 10.6 |
| start 协调器调用 | 191.6 | 182.2 |
| native step 首投年龄 | 48.4 | 48.4 |
| Mongo inbox 执行 | 130.4 | 139.8 |

### 读数要点

- 突发场景下“追加 → 进入回调”拉长不一定等同于 broker 自身卡顿：消费者串行处理上一条消息时，下一条无法进入回调，下游背压同样表现为第一段变长。
- 若需进一步细化定位，应对目标 durable 分 stream 同步采样 JetStream `NumPending`、`NumAckPending` 与消费者回调忙碌时间，并对照日志中的 `append_to_callback_ns` 与 `callback_to_worker_ns`。
- 跨机测量前须先完成主机校时；缺失或未来时间戳不计入统计。

## 共享 World 写语义

`game-demo` 中 5 个写 World 的 handler 声明为 `durability=pipelined completion=async`：同一 World 上，上一笔入队后下一笔即可执行，不必每次 fsync 串行阻塞，回复仍在 WAL 落盘后按序返回，持久保证与事务边界均未放宽，且无 `AfterCommit` 钩子：

| handler | 写入行为 | 注意事项 |
| --- | --- | --- |
| `RecordEnter` | 登录时异步投递，World 独立事务累加 | 共享 World 热点；投递成功不等于已提交，累计值不可用于单事件去重 |
| `RecordMatch` | 匹配后独立记数 | 同上 |
| `AddExp` | Player 经验、World 统计与升级效果同笔 WAL 写入 | 不拆分事务；超时后不可直接重发 |
| `ClaimDungeon` | 奖励、领取账本与 World 变动同笔写入 | 不拆分事务；重放按领取键幂等处理 |
| `SettleActivity` | 写入结算标记 | — |

只读 handler 中，`ActivitySettled` 保持 `strict` 声明但不写 WAL，`WorldStats` 为纯只读。

## 复跑与排查命令

在仓库根目录执行，`DEMO_ROBOT_OUT` 必须是尚不存在的绝对路径：

```bash
# 1. 运行 100 人同秒（burst）或分批（ramp20）
DEMO_ROBOT_COUNT=100 \
DEMO_ROBOT_MODE=burst \
DEMO_ROBOT_OUT=/tmp/demo-robot-burst \
bash scripts/perf/demo-robot.sh

# 2. 开启逐笔赠礼只读追踪（不改变判定，也不重发赠礼）
DEMO_ROBOT_TRACE_GIFTS=1 \
DEMO_ROBOT_COUNT=100 \
DEMO_ROBOT_MODE=burst \
DEMO_ROBOT_OUT=/tmp/demo-robot-burst-trace \
bash scripts/perf/demo-robot.sh

# 3. 离线重算该档各主题首投两段等待
python3 scripts/testdata/demo-robot/split-waits.py /tmp/demo-robot-burst
```

- 同一主机连续或隔离对比时，可配合 `DEMO_ROBOT_MIRROR_OFFSET`、`DEMO_ROBOT_PORT_SHIFT` 与 `DEMO_ROBOT_ETCD_PORT` 避免端口冲突。
- 开启 `DEMO_ROBOT_TRACE_GIFTS=1` 后，失败行中的 `saga_record` 可与 game 日志里的 `saga_id` 对应；输出目录另生成只读快照 `gift-snapshot.json`（最多 200 条）和终态跟进 `gift-followup.jsonl`。

## 限制

- 数据来自单台 darwin/arm64 开发机，单档单轮，不能作为生产容量或并发调参依据。
- 分段指标仅覆盖 game 进程，且 P95 为直方图桶上界而非精确分位数。
- 共享 World 改为 `pipelined` 后，200 人同秒档尚未在隔离多核服务器上完成系统复测，高并发下瓶颈会向 Saga 状态轮询与协调器并发转移。
