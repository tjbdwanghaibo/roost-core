# 超过每 subject 订阅者上限后的重试：修前修后对比

联盟人数超过每 subject 订阅者上限时，被上限拒绝的 pair 以前每轮都全部重说一遍；修复后改为按 subject 排队，等出现空位再订阅。2000 人联盟、缺省上限 1024 的超上限基准，每轮耗时从 985 ms 降到 6.40 ms，每轮分配从 570.8 MiB 降到 1.125 MiB。上限内的 Flush 档和三组回归守卫基准都没有可检出的变化。

数据是在有其他负载的开发机上测的，单档离散度较大，结论只到量级，测不出几个百分点的差异。

## 对比的两个版本

| 侧 | 提交 | 内容 |
| --- | --- | --- |
| 修前 | `e7ae5ceb` | 只改了基准：联盟基准的上限随人数提高，新增超上限基准 |
| 修后 | `f4117a45` | 在修前基础上加两个修复提交：`e5292281`（超上限被拒的 pair 按 subject 等空位，钉住订阅不受上限）和 `f4117a45`（GroupView 成员被拒后，组实体没有空位时不再每个阶段重说） |

两侧都用 `go test -c` 编出测试二进制，在 `framework/sync/entitysync/policy` 包目录下运行。

## 测量环境

- 机器：Apple M5（10 核）、32 GB、macOS。
- 同机另有其他会话的负载（Unity 编辑器、另一组测试）。开始时 loadavg 4～6，守卫基准顺序跑时一度到 22～32。每段开始和结束时的负载记录在 [host.txt](host.txt)。
- 测量时间与版本：2026-11-19 上午，在上表两个提交上测得。

## 测量方法

### 联盟基准

参数：`-test.bench 'RelationViewAlliance(Flush|OverCap)' -test.benchtime 20x -test.count 6`。

修前、修后各跑两轮，交替进行：修前 07:54、08:16，修后 08:12、08:21。每侧合并成 12 个样本，分别在 [before-alliance.txt](before-alliance.txt) 和 [after-alliance.txt](after-alliance.txt)。脚本是 [run.sh](run.sh)。

### 回归守卫

基准选择：`RelationViewMemberChange|GroupViewFlush|ClusterFlushRandomWalk$`，带 `-test.benchmem`。跑了两种方式：

| 方式 | 做法 | 原始数据 | 脚本 |
| --- | --- | --- | --- |
| 顺序跑 | 修前、修后各 `-test.count 6`，先后连续跑 | [before-g-guards.txt](before-g-guards.txt)、[after-g-guards.txt](after-g-guards.txt) | [run.sh](run.sh) |
| 交替跑 | 每轮修前、修后各 `-test.count 1`，共 6 轮，抵消负载漂移 | [before-gi.txt](before-gi.txt)、[after-gi.txt](after-gi.txt) | [guards-interleaved.sh](guards-interleaved.sh) |

顺序跑的修后那段负载到了 22～32，结果被负载污染，见“回归守卫结果”。

## 联盟基准结果

benchstat 输出在 [benchstat-alliance.txt](benchstat-alliance.txt)。

| 档 | 修前 | 修后 | 变化 |
| --- | --- | --- | --- |
| OverCap 2000 人、缺省上限 1024：每轮耗时 | 985 ms ± 18% | 6.40 ms ± 23% | −99.35%（p=0.000） |
| 同上：每轮分配 | 570.8 MiB / 299,871 次 | 1.125 MiB / 6,937 次 | −99.80% / −97.69% |
| 同上：收敛后堆增量 | 3.588 GiB | 3.359 GiB | −6.37%（每个被拒 pair 不再有 `retry` + `refused` 两条记录） |
| Flush 1000 人（上限内）：每轮耗时 | 3.34 ms ± 26% | 3.15 ms ± 46% | ~（p=0.932） |
| Flush 2000 人（上限 2016）：每轮耗时 | 14.5 ms ± 17% | 14.3 ms ± 17% | ~（p=0.347） |
| Flush 两档：分配 / 字节 / 堆 | — | — | 全部 ~（分配次数逐样本相同） |

对照修复前定下的目标：

| 目标 | 结果 |
| --- | --- |
| OverCap 降到上限内档的量级 | 6.4 ms，低于同机 Flush 2000 档的 14.3 ms，达到 |
| 每轮分配不超过 2 倍 2 MB | 1.125 MiB，达到 |
| 上限内各档无显著变化 | 两档都是 `~`；分配次数与字节逐样本相同，上限内路径没有多出分配 |
| 超上限的 WARN 日志汇总输出 | 基准把日志丢弃了，由 `TestSubscriberRoomWarnIsAggregated` 管住：200 个观察者 30 次 Flush 只有 1 条汇总，修前 198 条 |

## 回归守卫结果

交替跑（[benchstat-guards-interleaved.txt](benchstat-guards-interleaved.txt)）：耗时、分配字节、分配次数 11 档全部 `~`，耗时几何平均 −1.92%。

顺序跑（[benchstat-guards-sequential.txt](benchstat-guards-sequential.txt)）：修后那段在负载 22～32 下运行。`ClusterFlushRandomWalk` +65%，`RelationViewMemberChange` 各档 +15%～+58%，`GroupViewFlush` 有的档反而 −9.6%。分配次数前后相同，交替复测的耗时也没有差异，所以判定为负载造成。原始数据保留在目录里。

## 修前失败的用例

[red-before-fix.txt](red-before-fix.txt) 是新用例在修前源码上的输出。

- Manager 侧和 Interest 侧的用例在 `e7ae5ceb` 上运行。为了让新用例能编译，只补上了新增的只读 API（`SubscriberRoom`、`MaxSubscribersPerSubject`、`SubscriberLimitRefused`，不含 `!pinned`），另加一个只定义 `waitWarnInterval` 常量的测试文件。
- GroupView 的用例在 `e5292281` 上运行。

`TestOverCapPairSubscribesInTheSettleAfterRoomIsFreed` 里“下一次 Flush 订阅上”这部分修前就通过，因为修前每轮都重说。它是守卫。修前失败的是同一用例里新增的 `subscriber_room` 诊断断言。它能变红，由下面的变异 M2 证明。

## 变异测试

[mutations.txt](mutations.txt) 记录了逐个应用变异、跑用例、再还原的结果：

| 变异 | 改动 | 变红的用例 |
| --- | --- | --- |
| M1 | 不看空位，全部重说 | `TestOverCapPairsWaitForRoomInsteadOfBeingSaidEverySettle` |
| M2 | 删掉等空位处理 | 空位后订阅（Flush 与 on_change 两个子用例）、不插队、Drain 三条 |
| M3 | 结算不检查是否有人排队 | `TestANewPairDoesNotJumpTheRoomQueue` |
| M4a | 结算不看 `hold.wait`，等待中的 pair 也直接说 | `TestARetriedPairTouchedAgainIsSaidOncePerSettle` |
| M4b | 只去掉 `queueRetryLocked` 的重复入队守卫 | 没有用例变红 |
| M5 | 去掉 `!pinned` | Manager、Interest、SelfView 三条钉住用例 |
| M6 | 每个 pair 一条 WARN | `TestSubscriberRoomWarnIsAggregated` |
| M7 | `queuedPending` 不看空位 | `TestOverCapWaitingHoldsDrainOnlyWhileThereIsRoom` |
| G1 | GroupView 不看空位 | `TestGroupViewMembersWaitForSubscriberRoom` |

M4b 没有变红是因为现有调用点都先把 `wait` 置回 `waitNone` 才调用 `queueRetryLocked`，这个守卫目前不可达，只是不变量的防线。

## 周期类型 subject 的 remove

周期类型 subject 的 remove 不等周期。`TestTypeScheduleRemoveFreesSubscriberRoomWithoutWaitingForTheInterval` 把周期设为 1 小时、时钟不前进，一次 Flush 后空位就出现了。所以被拒 pair 等空位的时延，对周期类型 subject 同样成立。

## 怎么复跑

1. 分别检出 `e7ae5ceb` 和 `f4117a45`，在各自的 `framework/sync/entitysync/policy` 目录下用 `go test -c` 编出测试二进制，命名为 `before.test` 和 `after.test`，放进输出目录 `B`。
2. [run.sh](run.sh) 和 [guards-interleaved.sh](guards-interleaved.sh) 里的 `B`（输出目录）和 `cd` 的包目录是测量时本机的绝对路径，先改成你自己的路径。
3. 跑 `run.sh`。它按 `after-1`、`before-2`、`after-2` 的顺序跑联盟基准，再顺序跑守卫。修前第一轮（07:54 那轮）不在脚本里，要先用同样的参数和 `before.test` 单独跑一次。
4. 把每侧两轮联盟基准的输出合并成 `before-alliance.txt` 和 `after-alliance.txt`。
5. 跑 `guards-interleaved.sh`。
6. 用 benchstat 对比，例如 `benchstat before-alliance.txt after-alliance.txt`。

## 限制

- 测量机器上有其他负载，单档离散度 17%～46%。上限内各档的 `~` 只说明没有可检出的变化，测不出 ±3% 这一级。分配次数与字节逐样本相同这一点不受负载影响。
- 顺序跑的守卫数据被负载污染，判断回归要看交替跑的结果。
- 基准丢弃日志，不测 WARN 行数。日志汇总只由 `TestSubscriberRoomWarnIsAggregated` 覆盖。
- `queueRetryLocked` 的重复入队守卫目前不可达，去掉它现有用例发现不了。它只在将来有调用点不先把 `wait` 置回 `waitNone` 时才起作用。
