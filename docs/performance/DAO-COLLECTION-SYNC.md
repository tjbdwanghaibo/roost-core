# DAO 递归增量同步微基准

这组微基准比较 DAO 集合字段的两种同步编码：完整编码整个脏字段，和只编码 setter 记录下来的变化路径。两个集合各 1000 项、每个集合只改一项时，追踪编码的包从 9,760 字节降到 30 字节，耗时从 106.716µs 降到 0.547µs。集合整体改写时两者基本持平。数字只反映编码这一段，不包括网络、客户端和数据库。

当前实现由 **setter 记录路径**，再按变化编码类型化 PB，不再比较历史全量快照。协议和边界见 [DAO 同步](../framework/DAO-SYNC-PROTOBUF.md)。

## 测量时间与环境

数据在 2026-11-02 测得，代码是本地 main `773ca443` 加当时工作树的改动。

| 项 | 值 |
| --- | --- |
| 机器 | Apple M5，macOS ARM64 |
| Go | 1.27.3 |
| GOMAXPROCS | 默认 10 |
| 轮数 | 每档三轮，表中取中位数 |

测量期间没有并行运行其他编译、测试或索引重建。宿主机电源和桌面活动没有固定。

源码摘要见 [tracked-source-sha256.txt](benchmarks/dao-collections/tracked-source-sha256.txt)。

## 编码成本与包大小

HeroDao 有 N 项 `map[int64]int32` 和 N 项 `[]int64`。稀疏档每个集合改一项，密集档改全部元素。两种路径编码同一份最终数据，Items/Friends 的 mask 也相同。

| 路径 | 做法 |
| --- | --- |
| `trackedfalse` | 完整编码两个脏字段。对照组只编码脏字段，没有拿整个 DAO 全量来对比。 |
| `trackedtrue` | 读取 setter 已记录的路径并编码。稀疏时只读对应元素，密集时直接整体替换。 |

这张表只测编码。setter、事务、网络、AOI、客户端应用和数据库都不在里面。setter 和事务的成本见下一节。

| 每集合大小 / 变化 | 完整 → 追踪 PB 字节 | 完整 → 追踪耗时 µs | 完整 → 追踪分配 B/op | 完整 → 追踪 allocs/op |
| --- | --- | --- | --- | --- |
| 100 / 各 1 项 | 815 → 29 | 8.758 → 0.483 | 13,624 → 664 | 134 → 19 |
| 100 / 全部 | 914 → 914 | 8.830 → 8.857 | 13,880 → 13,880 | 134 → 134 |
| 1000 / 各 1 项 | 9,760 → 30 | 106.716 → 0.547 | 175,705 → 664 | 1,049 → 19 |
| 1000 / 全部 | 9,886 → 9,886 | 114.418 → 109.567 | 175,705 → 175,705 | 1,049 → 1,049 |

1000 项稀疏档的包小了约 99.7%。追踪编码的成本跟着变化数走，不再随集合大小线性增长。

密集档和整字段替换基本一样。约 4% 的时间差不算稳定收益。

稀疏补丁按变化数决定怎么编码，不会为了比较字节数再做一次完整编码。所以某些业务数据上补丁可能并不比整字段小。

原始输出：[tracked-codec.txt](benchmarks/dao-collections/tracked-codec.txt)。

## 加上 setter 和事务

集合大小 1000。每轮改一个 map key 和一个 list index，经过 `nest.RunIsolatedTransaction`，再编码并确认变化版本。提交器是内存替身。两组都走当前的 setter，变化记录和 undo 的成本两边一样。

这组对照只比较当前链路里选完整编码还是追踪编码，测的不是整个框架改造前后的 TPS。

| 路径 | 耗时 µs/op | 分配 B/op | allocs/op | 最后一次 PB 字节 |
| --- | --- | --- | --- | --- |
| 完整字段编码 | 145.290 | 257,908 | 1,127 | 9,760 |
| 追踪编码 | 34.095 | 75,712 | 94 | 32 |

写入的数值每轮递增，PB varint 的宽度会变，所以最后一个包和上一节固定值的结果不完全一样。

事务、undo 和持久化准备仍然有成本。0.547µs 只是编码本身，不能当成 handler 的总成本。

原始输出：[tracked-mutation.txt](benchmarks/dao-collections/tracked-mutation.txt)。

## 已移除方案的对照数据

2026-11-01 测过一版全快照差分方案。1000 项稀疏场景下，完整字段编码 100.65µs / 9,761B，快照捕获加解码加比较 216.98µs / 30B。它省了带宽，但多花了 CPU，后来被变化追踪替代。

这份数据保存在 [codec.txt](benchmarks/dao-collections/codec.txt)、[before-wire-reuse.txt](benchmarks/dao-collections/before-wire-reuse.txt) 和 [source-sha256.txt](benchmarks/dao-collections/source-sha256.txt)。里面对应的旧源码文件已经删除，当前命令跑不出旧实现。两天的输入数值和格式不完全相同，绝对耗时不适合算严格倍率。

追踪编码的第一版会复制变化树，密集档 1000 项约 191.97µs / 372,185B。现在改成持元数据锁只读遍历，省掉了这次复制。改之前的数据在 [tracked-before-read-lock.txt](benchmarks/dao-collections/tracked-before-read-lock.txt)。

## 复跑

在仓库根目录运行：

```bash
ROOST_CORE_REPLACE="$PWD" ROOST_DAO_BENCH='BenchmarkTrackedSync' \
  sh codegen/scripts/dao-golden-runtime.sh
```

脚本先用当前检出的 roost-core 编译 DAO 生成器的金样，跑完运行回归，再执行 `-benchmem -count=3` 的基准。

运行回归覆盖这些情况：嵌套字段、map 内 map、list 内结构体、索引更新、nil、密集回退、非法补丁整体拒绝、BSON 和 undo。同一份 Go 金样也由 C# 和 C++ 客户端实际应用。另外还检查旧的确认不会吞掉新写入、回滚不会复活已确认的记录、元数据预算和冻结隔离。

## 限制

- 数据来自一台开发机，宿主机状态没有固定，不能当生产容量承诺。
- “加上 setter 和事务”这组测试没有经过完整的 Nest 队列，也没有 WAL 或 Mongo I/O。
- 没有在 Linux、Unity Editor/IL2CPP 上跑过，也没有测移动设备容量和生产网络长稳。
- 事务回滚快照仍会复制变化树。每个 DAO 的变化元数据预算是 4096 个节点，超过后回退为整个 DAO 全量同步。
- 编码期间，确认操作会短暂等待元数据锁。业务值仍由 Entity 锁保护。
- 当前协议和旧的 DAO 同步格式不兼容。升级时服务端、proto 和客户端要一起重新生成，客户端重连。BSON 和 WAL 格式不变。
