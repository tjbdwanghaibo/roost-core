# DataEngine 递归持久化与落库路径基线

本报告汇总 DataEngine 当前持久化实现的实测基线：包括基于路径补丁的递归持久化、完整字段位掩码轻量标记、必填 `store` 数字短键，以及真实文件 WAL + 本机 Mongo 副本集的积压追平与 Nest 多实体链路表现。实现细节见 [增量持久化说明](../core/dataengine-incremental.md)。

所有数据采集自 Apple M5（macOS arm64、Go 1.27.3、默认 `GOMAXPROCS=10`）与本机 MongoDB 8.0 单成员副本集，适合评估路径特性与相对差异，不外推为生产硬件容量。

## 核心结论

- **集合与嵌套稀疏修改**：路径补丁将 1,000 元素集合稀疏/嵌套修改的 `Patch.SetBSON` 载荷从 12.9 KiB / 76.1 KiB 压缩至 **38 B / 51 B**，准备耗时降至 **4.56 µs / 6.23 µs**。
- **真实 Mongo 积压追平（8 projection workers）**：128 DAO × 1,000 元素下，追平速率达到稀疏 **40,747 条/s（5.1×）**、嵌套 **40,492 条/s（31.2×）**、密集 **4,584 条/s（4.7×）**。
- **普通标量与轻量标记**：完整字段采用位掩码轻量标记，避免路径树分配；四 DAO 各改两标量的准备耗时为 **7.96 µs/tx**（11.74 KiB、221 allocs、116 B BSON）。
- **数字短键**：完整 BSON 文档体积减少 **35.6%**（267 B → 172 B），输出缓冲分配减少 **11.9%**，编码耗时基本不变。
- **正式 Nest 多实体端到端（标量业务）**：在 32 调用方、每事务 2 Entity × 2 DAO 下，可稳定承载 30s 固定输入 `async 2000 TPS` 与 `pipelined 3000 TPS`；饱和完成区间约 `async 2,405～2,581`、`strict 1,141～1,215`、`pipelined 3,822～5,064 TPS`。普通小标量业务受持久等待主导，短键和路径补丁不带来稳定端到端 TPS 跃升。

## 准备成本微基准

测量覆盖 `setter → 隔离事务与撤销记账 → PrepareMutation BSON 冻结 → ValidateCommitRecord 准入校验 → Sync 确认清理`（内存提交器，不含 WAL/Mongo I/O 与 Nest 队列），每档 10 轮、`benchtime=300ms` 取 benchstat 中位数。

### 标量、集合与嵌套场景

| 每事务场景 | 准备耗时 | 分配字节 | 分配次数 | BSON Set 载荷 |
| --- | ---: | ---: | ---: | ---: |
| 4 DAO × 各改 2 标量 | 7.964 µs | 11.74 KiB | 221 | 116 B |
| 100 元素 / map key + list index | 4.253 µs | — | — | 38 B |
| 100 元素 / 两处嵌套叶子 | 6.381 µs | — | — | 51 B |
| 100 元素 / map 与 list 全改 | 98.16 µs | — | — | 1.964 KiB |
| 1,000 元素 / map key + list index | 4.559 µs | 7.71 KiB | 101 | 38 B |
| 1,000 元素 / 两处嵌套叶子 | 6.225 µs | 12.92 KiB | — | 51 B |
| 1,000 元素 / map 与 list 全改 | 1.358 ms | — | — | 21.30 KiB |

- BSON 仅统计 `Patch.SetBSON`，不含 Mutation 元数据、Unset、WAL 信封与网络头。
- `store` tag 缺失校验与变更告警在代码生成阶段完成，运行期无额外开销。

### 长键 vs 数字短键（完整 BSON 编码）

`BenchmarkStorageKeyEncoding`：字段与值完全相同的两个生成 DAO（1 标量 + 3 map 项 + 2 list 项，每嵌套对象含 2 个 int32），10 轮 × 300ms：

| 指标 | 可读长键 | 数字短键 | 变化 |
| --- | ---: | ---: | ---: |
| 完整 BSON 文档 | 267 B | 172 B | −35.6% |
| 编码耗时中位数 | 1.135 µs | 1.115 µs | 基本持平 |
| 分配字节 | 945 B | 833 B | −11.9% |
| 分配次数 | 17 | 17 | 不变 |

短键收益取决于字段名在文档中的占比；PB 同步本身使用字段号，不受 BSON 键名影响。

## 真实 Mongo 积压追平

`TestPersistPathsPressure`：128 个 DAO（每集合 1,000 元素），每档 10,000 次事务经隔离事务异步写入本地 SSD 文件 WAL 并统一 Sync，再用 8 个 projection worker 排空至本机 MongoDB 8.0 单成员副本集，最后全量核对 128 份文档内容与版本（零投影失败、WAL 剩余 0）：

| 修改形状 | 当前追平速度（两轮，条/s） | 相对整字段替换提速 | 准备 + WAL 追加耗时（两轮，秒） |
| --- | ---: | ---: | ---: |
| 稀疏 map key + list index | 40,828 / 40,665 | 5.08× | 12.67 / 12.60 |
| 两处嵌套叶子 | 41,160 / 39,824 | 31.20× | 12.68 / 12.86 |
| map 与 list 全改 | 4,586 / 4,582 | 4.73× | 33.35 / 33.93 |

另在按实体分片并行投影专测（`scripts/perf/projector-parallel.sh`，`ProjectionWorkers=8`）中，本机普通记录可达 **24,717 条/s（3.6×）**，云 Mongo（RTT 64ms）可达 **1,653 条/s（3.8×）**。

## 正式 Nest 多实体链路（标量写入）

使用 `scripts/test-dataengine-generated.sh` 与 `scripts/perf/compare-dataengine-keys.py` 测量完整生成链路：1,000 Entity、32 调用方、每请求 2 Entity × 2 DAO（每 DAO 修改 2 个 int64 标量），short worker 8（队列 4,096）、I/O worker 128（队列 256），独立 MongoDB 8.0.32 单成员副本集与文件 WAL。所有档位结束后均全量核对内存与 Mongo 值及版本，零投影失败、零未确认 WAL。

### 30 秒固定负载（长键 / 数字短键）

| 策略 / 输入率 | 完成 TPS | 请求 P99（ms） | 记录至 Mongo P99（ms） | 发生器迟到 P99（ms） | 每请求总分配（B） |
| --- | ---: | ---: | ---: | ---: | ---: |
| `async` / 2000 | 1999.60 / 1999.86 | 20.44 / 22.99 | 51.47 / 60.17 | 10.98 / 20.95 | 90,237 / 82,684 |
| `strict` / 1000 | 999.70 / 999.34 | 48.03 / 32.05 | 87.93 / 69.42 | 1097.03 / 35.82 | 115,717 / 119,177 |
| `pipelined` / 3000 | 2998.73 / 2999.33 | 15.67 / 15.42 | 67.03 / 66.64 | 5.46 / 5.49 | 146,132 / 141,798 |

> `strict` 长键样本出现约 1.10s 的发生器 P99 迟到（伴随约 132～134ms 持锁告警），`strict` 同步落盘模式下的偶发长尾需结合目标盘 I/O 评估。

### 饱和完成吞吐区间（15s 阶梯输入，32 调用方）

| 策略 / 输入率 | 当前长键 TPS | 当前短键 TPS |
| --- | ---: | ---: |
| `async` / 3000 | 2,405.24 | 2,433.02 |
| `async` / 6000 | 2,543.46 | 2,580.64 |
| `strict` / 3000 | 1,200.91 | 1,215.38 |
| `strict` / 6000 | 1,174.79 | 1,141.32 |
| `pipelined` / 6000（首轮 / 反序复测） | 4,555.60 / 5,064.12 | 3,822.48 / 4,914.97 |

轮次间受宿主与落盘调度波动影响较大；小标量场景中建议按存储体积需要选择数字短键，不预期由此获得显著端到端 TPS 提升。

## 复跑命令

在仓库根目录执行，真实 Mongo 用例需先导出隔离的副本集地址 `ROOST_DATAENGINE_IT_MONGO_URI`：

```sh
# 1. 准备成本与短键编码微基准（无外部依赖）
ROOST_CORE_REPLACE="$PWD" \
ROOST_DAO_BENCH='BenchmarkPersistScalarDAOs|BenchmarkPersistPaths|BenchmarkStorageKeyEncoding' \
  sh codegen/scripts/dao-golden-runtime.sh

# 2. 正式 Nest 多实体链路（单档：async / strict / pipelined）
ROOST_DATAENGINE_IT_MONGO_URI='<isolated replica-set URI>' \
ROOST_DATAENGINE_PERF=1 ROOST_PERF_SHAPE=pair ROOST_PERF_ENTITIES=1000 \
ROOST_PERF_WRITERS=32 ROOST_PERF_REQUESTS=100000 ROOST_PERF_RATE=1000 \
ROOST_PERF_POLICY=pipelined ROOST_PERF_OUTPUT=/tmp/persist-nest-pipelined.json \
  bash scripts/test-dataengine-generated.sh

# 3. 长键 vs 数字短键端到端对比（--baseline 为干净导出的对照源码目录，--out 须不存在）
export ROOST_DATAENGINE_IT_MONGO_URI='<isolated replica-set URI>'
python3 scripts/perf/compare-dataengine-keys.py --baseline /path/to/baseline \
  --out /tmp/store-tps-pipelined --seconds 30 --rates 3000 --policies pipelined --reverse-order

# 4. 按实体分片并行投影吞吐扫描
ROOST_DATAENGINE_IT_MONGO_URI='<isolated replica-set URI>' \
ROOST_PROJPAR_TARGET=local ROOST_PROJPAR_WORKERS=1,2,4,8 \
ROOST_PERF_LABEL=proj-local bash scripts/perf/projector-parallel.sh
```

## 限制

- 所有数据采自单机 Apple M5 与本机单成员 MongoDB 副本集，不含远端多节点复制延迟、网络抖动、客户端网络与 Saga 叠加。
- 端到端单档最长 100 秒（固定负载 30 秒），不构成长时间稳态验收；“记录至 Mongo”延迟不等于客户端收到 Sync 的延迟。
- 密集集合修改仍需遍历全部改动元素，耗时随修改量增长；短键仅减少未压缩 BSON 载荷，压缩后的 Mongo 磁盘与网络收益需在目标集群实测。
