# 投影器按实体分片并行投影：本机与云 Mongo 对照

这份报告测的是 DataEngine 投影器把 WAL 积压投影进 Mongo 的速率，对比串行投影和按实体分片并行投影（`ProjectionWorkers` 取 1～16 档）。在本机和云 Mongo 上，普通记录在 w8 提升约 3.6～3.8 倍，带回执的记录基本随通道数线性增长；带 effect 的记录在测量时的缺省顺序规则下没有变化。所有数字来自单机、短时、每档 1～2 个样本的测量，只说明量级，不是容量保证。

样本在 [benchmarks/projector-entity-parallel-20261027](benchmarks/projector-entity-parallel-20261027/)。完整原始输出（含测试日志）没有随仓库发布。

## 结论

1. 普通记录（单 mutation，实体分散）：本机隔离副本集 6815 → 24717 条/s（w8，约 3.6 倍）；云 Mongo（测量时 ping P50 64ms）431 → 1653 条/s（w8，约 3.8 倍）。w16 与 w8 持平，没有更多收益。
2. 带回执、不带 effect 的记录（每条一个 Mongo 事务）：本机 65 → 493（w8）/ 793（w16）条/s，云上 2.4 → 19.5（w8）/ 37（w16）条/s，基本随通道数线性增长。这类记录的上限是单个事务的往返与提交等待，而不是服务端。
3. 带 effect 的记录（saga 原生步骤的形状）：在测量时的缺省顺序规则下没有变化。本机约 60 条/s，云上 1.8 条/s，任何档位都一样。原因是测量时带 effect 的记录之间仍按 WAL 顺序串行。
   - saga 原生步骤正向 scan（本机）上，实现与 main 在噪声内一致。
   - 实验 B 去掉了 effect 顺序类，c16 约 +30%、c64 约 +60%。
   - 现在的缺省已经改成实验 B 的规则，即按实体有序。原来的行为保留为 `dataengine.projection.effect_order: wal`，见[实现篇 DataEngine](../framework/impl/03-dataengine.md) 的“effect 顺序范围”一节。
4. 原型 cloud-part（参与方投影是普通记录）跑在实现代码上：同一时段、同一网络（RTT 约 64ms）下，参与方投影速率从 main 的约 384～400 条/s 提到约 950～1365 条/s。
   - c16 停止加压时积压 1844 条（main 1.49 万条），1.2s 追平（main 44s）。
   - c64 / c128 积压仍随时间增长：需要约 3140 / 5450 条/s，投影只有约 1300 条/s。但都在 120s 内追平（c64 47.6s、c128 102s）；main c64 在 120s 后仍剩 4.5 万条。
5. 热点（一半记录落在同一实体）：本机 6682 → 15470 条/s（w8）。热点实体的记录全部在一条通道里，其余记录分到别的通道，所以仍有约 2.3 倍。
6. 正确性：每档排空后逐实体核对 `_version`、effect 条数，并确认 WAL 已清空，全部通过。原型各档余额 / 复读 / Mongo 账户逐账户 0 差异。saga scan 各档 `business_verified=true`、残留 0。

## 测量方法

### 投影器吞吐夹具

夹具是 `framework/dataengine/engine` 的 `TestRealMongoProjectorParallelThroughput`（`-tags integration`），入口是 `scripts/perf/projector-parallel.sh`。

每档的做法：

1. 把 N 条记录以 async 写进一个新 WAL，然后 `Sync`。
2. 用 `ManualReplay` 的 Projector `Flush` 排空。Projector 用正式的 `MongoStore` 和缺省选项，只改 `ProjectionWorkers`。
3. 条/s = N ÷ 排空耗时，也就是“积压追平速率”。

每档用一个一次性库（`roost_sagaperf_projpar_<摘要>_…`），排空后删库。全部结束后用 `mongo-ceiling -leftover` 核对残留。

### 记录形状

| 形状 | 内容 |
| --- | --- |
| `plain` | 单 mutation（首写 Put、之后 Patch），实体在 4096 个里均匀随机 |
| `hot` | 同 `plain`，但一半记录落在实体 1 |
| `receipt` | 每条另带一条回执，走 Mongo 事务 + 事务标记 |
| `special` | 回执 + effect，即原生步骤去掉 lease fence 后的形状 |

### 对照组

| 名称 | 代码 | 说明 |
| --- | --- | --- |
| main | 基线 `8c691215` | 同机用这个工作树跑同一夹具的 w1（去掉 `ProjectionWorkers` 字段） |
| 实现 | 分支 `feat/projector-entity-parallel` 的提交 `67460265` | 之后改写历史为 `2adbbdf8`，代码差异只有一个局部变量改名。它的 w1 走原来的串行路径，应与 main 一致（见本机结果表的 main 列） |
| 实验 B | 在 `67460265` 上去掉 `effectOrderKey`，未提交 | effect 只按实体等键有序 |

### saga scan

`scripts/perf/saga-scan.sh`，`ROOST_SCAN_TARGET=local`，原生步骤正向，c16 / c64，每档 60s，`pairs=256`、`HOPS=0`。main / 实现 / 实验 B 交替，各跑两轮。

### 原型 cloud-part

原型是分支 `proto/saga-jetstream-log` 的 `scripts/perf/saga-jslog-proto`。把这个目录复制到临时工作树，分别放到 main（`8c691215`）和实现代码上运行，不往原型分支提交。

运行 `run-perf.sh cloud-part`：P=4、4 条流、每档 30s、追平上限 120s。NATS 是本机私有三节点，参与方投影写云库。

### 测量时间与机器

数据是 2026-10-27 晚上测的，各组的具体时段写在对应结果表前。

机器是 macOS arm64，GOMAXPROCS=4，`go1.27.3`。测量时本机另有一组原型短测在跑。每组开跑前门控 1 分钟 loadavg < 8，实际 loadavg 记在各 `runs.log` 里：投影器组约 3～6，saga scan 组 4～13。

## 本机隔离副本集

副本集三成员同盘。基线：ping P50 0.06ms，单文档 update c1 P50 9.9ms、c16 1052 次/s，单文档事务 c1 P50 10.4ms。

条/s，两轮（2026-10-27 21:37～22:10）：

| 形状（记录数） | main w1 | w1 | w2 | w4 | w8 | w16 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| plain（20000） | 6852 / 6655 | 7052 / 6579 | 10319 / 10434 | 18813 / 17151 | 25937 / 23498 | 24604 / 24688 |
| hot（20000） | 6925 / 6684 | 6646 / 6718 | 10982 / 9990 | 14032 / 13943 | 15044 / 15896 | 15746 / 15475 |
| receipt（3000） | 61 | 65 / 65 | 136 / 143 | 285 / 271 | 502 / 485 | 790 / 797 |
| special（3000） | 59 | 62 / 65 | 62 / 59 | 60 / 58 | 63 / 64 | 64 / 64 |

本机副本集的单文档写受提交和刷盘等待限制（c1 约 10ms）。并发提交能合并刷盘，所以带回执的记录几乎线性增长。普通记录本来就合批，每批 256 条一个事务，w8 之后被服务端吞吐挡住。

### 一轮读多少条

每轮回放读 `batch_records × workers` 条，让每条通道仍拿到满批。

冒烟时试过一轮仍只读 256 条、再分给各通道。结果 2000 条 / 512 实体 w8 只有 3857 条/s，低于串行的 5418：一个批被拆成 8 个小事务，而本机是提交受限，不是 RTT 受限。这个做法没有进入正式实现。

## saga 原生步骤正向 scan（本机）

成功吞吐 TPS（P50 / P99 ms），两轮交替（22:10～22:26）：

| 版本 | c16 | c64 |
| --- | --- | --- |
| main 第 1 轮 | 7.08（2239 / 3078） | 7.31（8517 / 15173） |
| 分支 第 1 轮 | 8.35（1891 / 2714） | 8.12（7505 / 14911） |
| 实验 B 第 1 轮 | 9.71（1600 / 2575） | 12.63（4987 / 8665） |
| main 第 2 轮 | 7.98（1946 / 2785） | 9.12（6806 / 9500） |
| 分支 第 2 轮 | 6.64（2368 / 3370） | 6.74（8708 / 15658） |
| 实验 B 第 2 轮 | 10.21（1514 / 2451） | 13.46（4755 / 10375） |

表里的“分支”就是实现代码。

- 实现与 main 的差在两轮之间方向相反（±15%），按没有差别处理。原生步骤的两条记录都带 completion effect，或与带 effect 的记录共享实体，按测量时的缺省规则整窗串行。
- 实验 B（effect 只按实体等键有序）c16 +30%、c64 +60% 左右，远小于投影器微基准的倍数。投影器已经不是唯一瓶颈，余下的是步骤租约、同实体屏障与 checkpoint 之外的环节，这次没有拆分。
- 各档 `business_verified=true`，终态全部完成，残留库 / 流为 0。

## 云 Mongo

网络基线用 `mongo-ceiling` 测了三次（22:27 / 22:31 / 22:45）：

- ping P50 64.0～64.3ms（P99 67～113ms）。
- 单文档 update c1 P50 67.5ms、c16 212 次/s。
- 单文档事务 c1 P50 132ms。

这组数据属于高 RTT 档，与 10-26 测到的约 60ms 相当。10-27 下午另一次原型测量时云库 RTT 约 8ms，两者不是同一网络条件，结果不能直接比。

### 投影器吞吐

条/s（22:27～23:08）：

| 形状（记录数） | w1 | w2 | w4 | w8 | w16 |
| --- | ---: | ---: | ---: | ---: | ---: |
| plain（10000） | 431 / 428 | 816 / 804 | 1272 / 1300 | 1616 / 1691 | 1652 / 1607 |
| receipt（1000） | 2.45 / 2.45 | 5.05 / 5.03 | 9.87 / 10.0 | 20.0 / 19.0 | 38.1 / 36.0 |
| special（500） | 1.85 | — | — | 1.84 | — |

- 带回执的单条事务在 64ms RTT 下约 410ms。它要走会话、查标记、查 / 写回执、写标记、提交，约 6 次往返。w16 仍线性增长。
- 普通记录 w8 之后不再增长。每条通道一个 256 条的事务约 1.2s，多于往返次数能解释的部分，余下是云库服务端的写入时间。服务端耗时没有拆分。

### 原型 cloud-part：main 与实现同时段对照

23:08～23:17：

| 版本 | 并发 | TPS | 端到端 P50 / P99 ms | 停止加压时积压（条） | 积压峰值（条，÷ 在途） | 投影速率 负载期 / 追平期（条/s） | 追平 | 余额 / 复读 / 账户 |
| --- | ---: | ---: | --- | ---: | --- | --- | --- | --- |
| main | 16 | 419.7 | 37.4 / 62.8 | 14859 | 14847（464×） | 384 / 336 | 44.3s | ok / ok / 0 差异 |
| main | 64 | 1540.4 | 40.3 / 72.5 | 82436 | 82340（643×） | 400 / 309 | 未追平（120s 后剩 45316） | ok / ok / 未核对 |
| 分支 | 16 | 492.2 | 31.5 / 56.6 | 1844 | 1947（60.8×） | 948 / 1579 | 1.2s | ok / ok / 0 差异 |
| 分支 | 64 | 1568.3 | 39.4 / 76.1 | 55441 | 55391（433×） | 1307 / 1154 | 47.6s | ok / ok / 0 差异 |
| 分支 | 128 | 2723.4 | 45.6 / 81.9 | 122692 | 122573（479×） | 1364 / 1198 | 102.4s | ok / ok / 0 差异 |

表里的“分支”就是实现代码。

- 两步正向每笔有 2 条参与方记录，需要的投影速率约等于 2 × TPS。
- c16 需要约 984 条/s，实现在负载期是 948 条/s，差约 4%。30s 里积压只到约 1.9k 条，main 同档是 1.5 万条。
- c64 / c128 需要约 3140 / 5450 条/s，投影只有约 1300 条/s，积压仍持续增长。
- 主要瓶颈见上一节：普通记录在这个云库上 w8 约 1650 条/s 封顶。原型负载期的速率（约 1300）低于微基准，因为同一进程里还在跑关键路径。

## 复跑

```sh
# 本机（先 source ~/.roost-it/roost-dataengine-it/env.sh；脚本自己持 remote-acceptance.lock）
ROOST_PROJPAR_SHAPES="plain hot" ROOST_PROJPAR_RECORDS=20000 scripts/perf/projector-parallel.sh
ROOST_PROJPAR_SHAPES="receipt special" ROOST_PROJPAR_RECORDS=3000 scripts/perf/projector-parallel.sh
# 云库（连接串只从 ~/.roost-it/cloud-mongo.env 读，输出脱敏）
ROOST_PROJPAR_TARGET=cloud ROOST_PROJPAR_SHAPES=plain ROOST_PROJPAR_RECORDS=10000 scripts/perf/projector-parallel.sh
# saga 原生步骤 scan
ROOST_SCAN_TARGET=local ROOST_SCAN_SCENARIOS=native-forward ROOST_SCAN_LEVELS="16 64" ROOST_SCAN_HOPS=0 scripts/perf/saga-scan.sh
```

`scripts/perf/saga-scan.sh` 已经从仓库删除（提交 `c776dbe6`），上面最后一条只记录当时怎么测的。

原型目录 `scripts/perf/saga-jslog-proto/` 也已删除，取代它的是正式实现和压测入口 `scripts/perf/saga-js-scan.sh`。要复跑原型对照，先取回目录：

```sh
git checkout c565c81b -- scripts/perf/saga-jslog-proto
```

然后把这个目录复制到要测的代码版本的临时工作树里，运行 `scripts/perf/saga-jslog-proto/run-perf.sh cloud-part`。测量时在 `tee` 前临时加了脱敏过滤，这个改动没有提交。

## 限制

- 每档只有 1～2 个样本，都是短时测量。本机有另一组短测的负载，saga scan 两轮之间 ±15% 的波动比实现与 main 的差还大。
- 云上只测了 64ms RTT 一档，8ms RTT 下的倍数没有测。10-27 下午 RTT 约 8ms 的那次原型测量中，main 是 500～590 条/s。
- 原型只测了正向。补偿方向、c1、长时（≥ 10 分钟）积压曲线都没有测。c16 只跑了 30s，更长时间里积压能否持平不知道。
- 投影器夹具是“预先写好的积压一次排空”，不是边写边投影。`special` 形状不含 lease fence 的协调文档读写。
- 实验 B 只在本机 saga scan 和规划器 / 用例层面的变异核对上测过。effect 乱序对下游的影响没有评估。
