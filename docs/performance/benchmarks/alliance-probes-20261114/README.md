# 联盟重试与数据成本探针

这里是联盟服务的四个性能探针：RPC 并发、Join 重试、正式上限内的大联盟数据成本，以及超过上限的合成名单数据成本。下面的数字都来自小规模功能冒烟，只说明入口能跑通，不能当作容量结论。正式联盟仍然最多 500 人，超过 500 人的规模只有生成 DAO / DTO 的合成探针，业务并不支持。

测量时间：2026-11-14，用当时的 CLI 生成工程跑脚本。跑的时候机器在并行编译。要自己复跑或在空闲机器上测正式容量，直接看“复跑”一节。

## 探针

| 用例 | 路径与边界 |
| --- | --- |
| `TestAllianceE2ERPCConcurrency` | `ALLIANCE_E2E_RPC_CONCURRENCY=16`（1～256），写额度固定 512。Info / Join 分散到 16 个联盟与单热点对照；单热点新增入会总数至多 256，保持 500 人准入上限。Found 初始化固定顺序和 16 并发。报告耗时至少 3 秒样本的开始时间、错误与数量；没有自动重试。 |
| `TestAllianceE2EJoinRetryableSources` | 真实联盟进程、NATS RPC、Mongo 与 Redis。可配置 `dataengine.effect_consumer.workers`，对明确的 retryable 沿用玩家号与请求号退避重试，最多 8 次；unknown 不自动重试。RPC 答复次数与逻辑请求终态分开计数。没有 unknown 时，最终人数必须等于创始人加成功入会数。 |
| `TestAllianceE2ELargeAllianceFootprint` | 正式 RPC 建盟和入会，1～500 人。读取 Mongo Remote 外层文档及其 `data` 中 DAO BSON，核对名单；再经正式 SnapshotClient、Redis L2、Mongo 回源、生成 Mirror 解码器冷读。 |
| `TestAllianceE2ESyntheticRosterFootprint` | 默认 1000 / 5000 / 10000 人。用持久文档形状经 `RestorePersisted` 加载生成的 AllianceDao，再用 DAO 编码及生成 Mirror 解码器读取 BSON；每名成员保留一条入会回执。不开服务、不经过存储和 L1，也不表示业务支持超额联盟。 |

## 怎么测的

堆成本的算法：先预热共享连接和 BSON 类型元数据，GC 后取两次 `HeapAlloc` 的差值。正式入口保留各客户端的 L1 和独立 DTO，合成入口只保留 DTO。

冷读是空 L1 的按需读取。这时 Redis L2 可能已经预热。

正式 Remote 文档是一层元数据包着 `data`，DAO 在 `data` 里面，所以不能按外层的 `leader_id` 去查 DAO。探针分别报告外层字节和 DAO 字节，并解码核对成员。

合成探针经 `RestorePersisted` 这个正式加载入口装数据。直接调用 setter 会被 Nest 的事务约束拒绝。

生成工程的配置里没有 `effect_consumer` 节。夹具会按精确层级补上缺失的默认节，不会误改 `projection.workers`。

## 结果

### 正式大联盟：8 人、4 份 Mirror

| 指标 | 数值 |
| --- | --- |
| 外层 BSON | 1967 B |
| DAO | 1858 B |
| 一次预热后的堆差 | 88352 B（22088 B/份） |
| 冷读 P50 | 100 μs |
| 冷读 P99 | 160 μs |
| 冷读 max | 220 μs |

样本少，机器又在并行编译，不要据此外推吞吐和延迟。

### Join 重试：低写额度

低写额度下跑三轮，既出现了 retryable，也完成了入会，最终名单核对一致。Join 重试和正式大联盟这两个探针合计耗时 8.054 s，不含生成和编译。

### 合成名单：8 人、4 份视图

DAO BSON 1864 B。这个小样本的堆差被进程噪声主导，不能当作每成员大小。

### RPC 并发：4 并发

在同一个私有 offset 22000 环境里，用下面的参数跑脚本：

```sh
ALLIANCE_E2E_PERF=1 ALLIANCE_E2E_RPC_CONCURRENCY=4 ALLIANCE_E2E_RUN='^TestAllianceE2ERPCConcurrency$'
```

| 档位 | 并发 | 请求数 |
| --- | --- | --- |
| Info 分散 | 4 | 400 |
| Join 热点 | 4 | 32 |

各档错误数和 ≥3 秒样本数都是 0。这只是功能验证，不能用这次的耗时推断正式容量。

原始日志没有随仓库发布。

## 复跑

用你自己的 `mirror-local.sh` 环境。先确认端口没被占用，跑完保留环境数据。不要对共享环境做故障注入或清库。依赖的启动、测试和停止放在同一个 shell 生命周期里。生成脚本会清理它自己生成的临时工程，以及本次命名前缀下的数据。

```sh
export GOWORK=off GOFLAGS=-p=2
export ROOST_MIRROR_LOCAL_HOME=/private/tmp/v147-alliance-probe-22000
export ROOST_MIRROR_LOCAL_OFFSET=22000
bash scripts/mirror-local.sh up
trap 'bash scripts/mirror-local.sh down' EXIT
source "$ROOST_MIRROR_LOCAL_HOME/roost-dataengine-it/env.sh"
export ALLIANCE_E2E_ETCD_PORT=43379 ALLIANCE_E2E_PORT_BASE=43500
export ALLIANCE_E2E_PERF=1

# Functional smoke: force admission pressure, stable-ID bounded retry.
ALLIANCE_E2E_EFFECT_WORKERS=2 ALLIANCE_E2E_RETRY=1 \
ALLIANCE_E2E_RETRY_WRITES=2 ALLIANCE_E2E_RETRY_CONCURRENCY=8 \
ALLIANCE_E2E_RETRY_SECONDS=1 ALLIANCE_E2E_MEMBERS=8 ALLIANCE_E2E_MIRROR_COPIES=4 \
ALLIANCE_E2E_RUN='^TestAllianceE2E(JoinRetryableSources|LargeAllianceFootprint)$' \
  bash scripts/test-alliance-e2e.sh

ALLIANCE_E2E_SHAPE_COUNTS=8 ALLIANCE_E2E_MIRROR_COPIES=4 \
ALLIANCE_E2E_RUN='^TestAllianceE2ESyntheticRosterFootprint$' \
  bash scripts/test-alliance-e2e.sh

# Idle-machine measurement; keep these separate from the smoke results.
ALLIANCE_E2E_MEMBERS=500 ALLIANCE_E2E_MIRROR_COPIES=16 \
ALLIANCE_E2E_RUN='^TestAllianceE2ELargeAllianceFootprint$' \
  bash scripts/test-alliance-e2e.sh
ALLIANCE_E2E_SHAPE_COUNTS=1000,5000,10000 ALLIANCE_E2E_MIRROR_COPIES=16 \
ALLIANCE_E2E_RUN='^TestAllianceE2ESyntheticRosterFootprint$' \
  bash scripts/test-alliance-e2e.sh
```

### 正式测量 effect worker

在空闲机器上，`TestAllianceE2EJoinRetryableSources` 保持缺省的 256 并发、写额度 512，设 `ALLIANCE_E2E_RETRY=1`，effect workers 在 16 和 1 之间交替跑三轮。每次脚本内部有三个 15 秒样本。开始前记下 load 和 swap，并确认没有别的编译、race 或索引任务在跑。

### 测 128 / 256 并发

`TestAllianceE2ERPCConcurrency` 读取 `ALLIANCE_E2E_RPC_CONCURRENCY`，范围 1～256。分散目标始终是 16 个联盟，单热点的请求规模不会突破 500 人上限。Found 初始化固定用顺序和 16 并发，不随这个参数变化。要测 128 或 256 并发，在目标机器上设这个变量即可。

## 限制

- 正式联盟上限 500 人。超过这个人数只有合成探针，它不开服务、不经过存储和 L1，也不代表业务能支持。
- 合成探针每名成员只带一条入会回执。更长的回执历史、捐赠和战争记录需要另给数据形状。
- 堆差包含进程背景分配噪声，可能为负。它不是 RSS，也不包含独立联盟服务的整进程占用。
- 冷读不等于冷 Mongo 磁盘读取，也不含推送订阅。
- 上面的数字都是并行编译时的小规模冒烟。正式容量和 effect worker 对照还要在空闲机器上测。
