# Remote 故障矩阵与生成工程验收

这里记录 Remote 链路在故障下的正确性测试结果：生成工程的 Remote 功能验收跑了一次，21 格故障矩阵完整跑了两次，全部通过。所有格都开了 `-race`，日志里没有数据竞争和 panic。

结果说明在 Mongo 换主、Mongo 多数派丢失、NATS 单节点和全部节点停机、Redis Cluster 故障转移、进程被杀和网络分区这些故障下，Remote 链路的正式路径都通过了对应用例的校验。它只适用于单机隔离环境下的功能正确性。业务格只有 2 个实体，不是负载回归。

## 测量时间与版本

数据在 2026-10-29 测得，被测代码是 main `5c85223c`。

与 tag `v1.31.0` 相比，下面这些目录和矩阵脚本逐字相同：

- `framework/remoteentity`
- `framework/nest`
- `framework/dataengine`
- `wiring/dataengine`
- `infra/storage`
- `codegen/internal/entity`

`v1.31.0` 之后的其余代码改动（saga JetStream 日志、chunksync / physicsroom）不在 Remote 链路上。

运行时工作树里另有 `scripts/perf/remote.sh` 缺省时长和 `scripts/README.md` 的未提交改动。矩阵不调用它们。

## 测试环境

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5 |
| 系统 | macOS 26.5 / arm64 |
| Go | `go1.27.3` |
| 集成环境 | 共享隔离环境 `~/.roost-it/roost-dataengine-it`：Mongo 三节点副本集、NATS JetStream 三节点、Redis、toxiproxy。只 source 它的 env，不打印 |
| Redis Cluster | 两格由用例从 PATH 自起 3 主 3 从 |
| 验收锁 | `remote-acceptance.lock` 开始前空闲，由脚本取得与释放 |

## 结果

| 运行 | 命令 | 结果 | 墙钟 |
| --- | --- | --- | --- |
| 生成工程功能验收 | 持锁后 `bash scripts/test-remote-generated.sh`（功能模式，`^TestGeneratedRemote`） | 退出 0：15 个顶层用例 PASS，3 个按设计 SKIP（`TestGeneratedRemoteMirrorLocal` 要 `mirror-local.sh` 私有环境；`TestGeneratedRemoteMirrorLocalProcess`、`TestGeneratedRemoteMirrorReaderProcess` 是子进程入口，父用例 PASS） | 36s |
| 矩阵第 1 次 | `ROOST_REMOTE_MATRIX_LABEL=matrix-post-v1310-20261029 bash scripts/test-remote-matrix.sh` | 21/21 PASS，退出 0 | 265s |
| 矩阵第 2 次 | 同上，标签 `…-r2` | 21/21 PASS，退出 0 | 250s |

业务格每格 6～14s，整轮约 4.5 分钟。`ROOST_REMOTE_TIMEOUT=240s` 只是每格的上限。矩阵没有时长参数，也用不上。

所有格都是 `-race`。日志里没有 `DATA RACE`、`panic:`、`--- SKIP`、`no tests to run`。

### 逐格结果

下表是第 1 次的结果，第 2 次相同。

| 格 | 跑的用例 | 日志里看到的情况 |
| --- | --- | --- |
| 12 个业务格 `business-{mongo-primary,mongo-majority,nats-node,nats-all}-{async,strict,pipelined}` | 每格 `TestGeneratedRemoteNestFlow/<策略>` PASS | 确有注入与恢复：mongo-primary 停当前主，mongo-majority 停两个节点，nats-node 停 nats-1，nats-all 停全部三个。`flow_test.go:448` 报 “2 entities x 2 DAOs, rejection/panic rollback, all Mongo versions/values and 4 snapshots verified”。NATS 两种故障下 `authoritative_refill=true` |
| `lease-process` | `TestRealRemote{ProcessKillRecoversLease,ProcessPartitionFencesOldOwner,ColdAdmissionDeadlineUnderLatency}` | PASS |
| `redis-cluster` | `TestRealRemoteRedisClusterFailover` | PASS |
| `redis-unreplicated-fence` | `TestRealRemoteRedisClusterUnreplicatedFence` | PASS |
| `durable-process` | `TestRealRemoteDurableAuthorityProcessPartition` | PASS |
| `ownership-counters` | `TestRealRemoteOwnershipClaimAndTransfer` 与 `TestRealVersionedLock*` 10 个 | 13 条 PASS，含 2 个子用例 |
| `mongo-wal-recovery` | `TestRealDataEngineRemotePublicationAndWALRecovery` 及子用例 `published`、`stop-interrupts-publication` | PASS |
| `broker-failover` | `TestRealMongoPrimaryFailoverContinuesProjection`、`TestRealNATSOutageDoesNotBlockProjectionAndRecoversOutbox`、`TestRealJetStreamLeaderFailoverPreservesDedupAndOrder` | PASS |
| `broker-network` | `TestToxicNATS{LatencyKeepsTheCommitOnTheDurablePath,ConnectionResetDeliversTheEffectExactlyOnce,HalfOpenAckLossIsBoundedAndDeliversExactlyOnce}` | PASS |
| `final-health` | 环境状态检查 | Mongo 一主两从、NATS 三节点 JetStream、Redis 与 toxiproxy 运行 |

### 运行前后的环境状态

运行前后的只读快照一致：

- 共享 Mongo 只有 `admin` / `config` / `game` / `local` 四个库。
- Redis 17379 的键数是 11，键名清单不变。
- JetStream 流 0 个。
- toxiproxy 只有常驻的 `nats-1..3`、`redis` 代理。
- 锁目录不存在。
- 没有残留的测试进程。

## 文件

| 文件 | 内容 |
| --- | --- |
| `results-r1.tsv` / `results-r2.tsv` | 两次完整运行的逐格结果，脚本原样输出 |
| `env-head.txt` | `env.txt` 的前两行：Go 版本与提交。两次运行的源码 sha256 清单逐行相同 |

完整日志和生成工程验收日志没有随仓库发布。

## 复跑

先 source 隔离环境的 env，再跑上面结果表里的命令。

- 矩阵脚本会在 `$ROOST_DATAENGINE_IT_ROOT/remote-acceptance.lock` 取验收锁。锁已被别人持有时，它以退出码 2 拒绝运行。
- `ROOST_REMOTE_MATRIX_LABEL` 给这次运行起名，只能用字母、数字、`_` 和 `-`。同名的输出已存在时脚本也会以 2 退出。
- 功能模式下 `scripts/test-remote-generated.sh` 自己不取锁，只在带 `ROOST_REMOTE_FAULT` 时才取。本次功能验收是先持锁再运行的。
- 负载下的 Remote 回归用 `scripts/perf/remote.sh`，这次没有跑。

## 限制

- 矩阵经过的是下列 Remote 链路改动所在的正式路径：投影器按实体并行、删除 lease fence 的 Remote 分支、DataEngine 启动排空有界、Redis `EvalDurable` / DistLock / `IScript` 删除、Nest 按 handler 异步完成与同实体按提交序、remote-entity 停止用例合并。
- 业务格只有 2 个实体。投影器按实体并行只是被走到，没有被压到。
- DataEngine 启动排空的 60s 上限没有被这些故障触发，因为故障都在几秒内恢复。
- 这是单机结果。跨机、Linux、掉电和磁盘故障不在这些用例的覆盖范围内。
- 现在的 `scripts/test-remote-matrix.sh` 比本次多一格 `outbox-takeover`，复跑会得到 22 格。
