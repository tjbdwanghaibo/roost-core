# M-16：发布屏障期间的真实 Prepare 重试

本目录记录千人场景下 Prepare 在发布屏障期间被拒、重试的测量，以及一个候选优化的固定输入对比和离线复算材料。要评估同步尾延迟、或考虑改动 Prepare 重试路径时读它。

结论：保留现行实现，不采用延后构造修订哈希表的候选改动。候选改动让密集的拒绝重试明显变快，但正常成功路径每次 Flush 多出 2 次堆分配、192 B，没有通过事先定好的门槛。千人全规模运行里，现行实现的 55,087 条增量全部晚于截止时间送达，p99 远超 100 ms 的要求。

## 两个版本

下文用 A、B 区分两个版本：

| 代号 | 内容 |
|---|---|
| A | 现行实现。全规模数据来自加了观测接线的 A（`observe.patch.gz`），不是产品验收 |
| B | 候选改动：延后构造修订哈希表。源码只在 `fixed-rejected.zip` 里，没有进入产品代码 |

测量基于 `fix/main-review-fixes@24b704bf`。B 没有跑原尺度、不带探针的 c4。

## 千人场景的逐交付结果

测试条件：1000 玩家、10000 实体，预热 30 秒，正式 30 秒，收尾上限 60 秒。Gate 和 NATS 跑在私有 localhost 上，测量期间独占测量锁。

整个窗口内，业务、心跳和 Gate RTT 都通过。

原程序结果是 **FAIL / exit 1**。正式窗口提交的 55,087 条增量全部在截止后才收到，截止前的样本为空，所以没有截止前的 p99 可报。

| 全部交付 | 宽桶上界（ms） |
|---|---:|
| p50 | 10,360 |
| p95 | 11,140 |
| p99 | 11,160 |

要求是 p99 不超过 100 ms。没有负值，也没有超过 60 秒的溢出。收尾用了 25.127 秒，含 self 的全员最终视图通过。

小规模 Gate 场景下原程序是 PASS/0。472 条增量全部在窗口内送达，All p99 的桶上界是 10 ms，原门限是 50 ms。

## Prepare 在哪里被拒

分母是正式窗口内完整、成功返回的普通轮，共 157 轮，不含跨边界的轮和强制轮。

结果在原状态锁的判定点读取。不预检屏障，也不推测 commit gate。判定点的条件是 `s.policyHolds != 0 || !s.commitGate.ready()`（`framework/entity/subject_sync.go`），原有短路保留，所以没有统计 hold 和 gate 同时受阻的次数。

| 结果 | 次数 |
|---|---:|
| 命中 `policyHolds` 分支 | 659,932 |
| 命中 `!commitGate.ready()` 分支 | 0 |
| dirty 成功 | 528 |
| 无 Prepare | 25,741 |

每次 hold 拒绝都会实际追加一条 commit_pending。其中 `settleDeferrals` 新插入 422,846 次，另有 237,086 次对象已经在 pending 里。两者之和等于拒绝总数。

## 被拒访问的时间花在哪里

下表是 hold 拒绝时对象访问的累计墙钟：

| hold 拒绝对象访问：观察到的累计墙钟 | 秒 |
|---|---:|
| 对象访问合计 | 23.967 |
| 订阅预处理（含首次对象锁等待） | 17.245 |
| profile 与捕获判定 | 2.464 |
| 修订表采样 | 2.762 |
| Prepare API（包括锁/回调） | 0.313 |
| 重锁及其余尾部等 | 1.184 |

有 657,245 次在相邻轮再次被拒。

最慢 1% 的交付有 551 条，涉及 3 个事实。它们从 Eligible 到 Selected 的去重等待是 10.512 秒，其中和实际 hold 拒绝对象访问相交的部分是 8.239 秒。

在重复拒绝的访问里，原修订表采样的严格界是 2.757–2.762 秒。它落在上述尾部等待并集内的部分是 0.9425–0.9437 秒，数据在 `revision-bounds.json`。

统计时没有把组均值分摊到单个对象上。

## 候选改动 B

B 的做法：如果同一 subject/state 上一次真实 Prepare 走了 commit_pending 分支，就把这当作提示，改用临时表示。提示只决定用哪种表示，Prepare 照样要真实调用。B 仍然在原对象锁下采样全部指针和修订，照常解锁、调用原 Prepare、重锁，再重试或结算。只有成功走到分发时才回填哈希。没有提示时沿用原表示。

B 不改变发布时机、异步默认、预算、容量和收尾条件。

## B 的固定输入对比

A 的真实 hold 拒绝里，扇出 65+ 的对象占了 23.416 / 23.967 秒，所以事先选定 `dense_held` 作为主场。

对比设置：

- 64 个对象，稠密场每个对象 128 个订阅。
- 另有稀疏场和正常成功的对照。
- 按 A1/B1/B2/A2 的顺序跑，每场每组 5 个样本 × 32 次 Flush。

| 固定输入，合并中位数 | 完整 Flush：A → B（µs） | 分配次数：A → B / Flush | 字节：A → B / Flush |
|---|---:|---:|---:|
| 稠密，被拒 | 376.101 → 241.972 | 221 → 210 | 41,800 → 32,448 |
| 稀疏，被拒 | 30.240 → 17.798 | 161 → 161 | 30,272 → 30,272 |
| 稠密，成功 | 1,860.759 → 1,607.232 | 1,250 → 1,252 | 335,936 → 336,128 |
| 稀疏，成功 | 35.530 → 35.131 | 288 → 290 | 38,004 → 38,196 |

主场的完整 Flush 在两对里都变快，合计快 35.7%。但两种成功对照的 `allocs/op` 都多 2，独立统计的 `heap-allocs/sample` 都多 64（32 次调用），正序和反序都复现。

冻结门的结果是 **STOP**。门槛没有调整，也没有换样本补跑。

## 离线复算

复算只用 Python，不跑 Go，也不启动服务。在本目录运行：

```bash
python3 -B verify.py small
python3 -B verify.py c4
```

`small` 用 Python 3.9 即可。`c4` 需要 Python 3.10+，因为 `analyze.py` 用到了 `bisect` 的 `key=` 参数。

两条命令分别读取 `*-raw.zip`，把结果和同名的 `*-checked.json.gz` 解压后的 JSON 比较。

`verify.py` 会用到父目录的 [`audit.py`](../audit.py)、[`analyze.py`](../analyze.py) 和 [`validate100.py`](../validate100.py)。它们和 `fix/main-review-fixes@bddcf653` 中的同名文件相同。

千人原始包 `c4-raw.zip` 没有随仓库发布。它大小 17.6 MB，SHA-256 是 `704f1e540e0f39c22c28dbb31103ac5fa59cf0e53ba919da0706c3065d8af609`。有这个文件时，把它放回本目录再复算 c4。`c4-checked.json.gz` 在仓库里。

复算冻结门：把 `fixed-rejected.zip` 解压到一个临时目录，在该目录运行：

```bash
PYTHONPATH=fixed python3 -B -c "from gate import score; print(score('fixed-pair','dense_held')['pass'])"
```

预期输出 `False`。

`fixed-rejected.zip` 和 `meter-source.zip` 里都有 `review/bounds.py`，它从原始 `trace.json.gz` 复算修订表采样的严格界。

## 目录里的文件

| 文件 | 内容 |
|---|---|
| `verify.py` | 离线复算入口 |
| `small-raw.zip`、`small-checked.json.gz` | 小规模原始包和复算用的对照结果 |
| `c4-checked.json.gz` | 千人场景复算用的对照结果（原始包未发布） |
| `screen.py`、`candidate-screen.json` | 候选改动 B 的计时前筛查脚本及其结果 |
| `revision-bounds.json` | 修订表采样严格界及与尾部等待的相交量 |
| `schema.json` | 时钟范围 |
| `observe.patch.gz`、`build.json`、`meter-source.zip` | 观测来源、测试和旧轮分层 |
| `fixed-rejected.zip` | 冻结门、四组日志、已执行的负对照、结果，以及被否决的小范围产品差异 |

## 限制

- 文中的时间数字是原有工作量和时间重叠，不是改动后能省下的时间，也不能拿来预测生产延迟。
- 没有测 B 能否达到千人场景 p99 100 ms 的门槛。
- 以前的混合轮和严重积压轮只能按扇出和整次访问比较，数据在 `meter-source.zip` 的 `prior/` 下。无法回头确定那些旧轮在锁内返回的原因。
- `fixed-rejected.zip`、`meter-source.zip`、`small-raw.zip` 里的本机路径已替换成 `$MESHY_WORK`、`$MESHY_PROJECT`、`$HOME`。涉及 overlay、pins、`*.exit.json`、`selected-product.json`、`product-b.json`、`build-and-contracts.log`、`runner.log`。
- 因此这些文件里记录的内部哈希对应的是脱敏前的原件，用发布的文件算不出同样的值。包括 `pins.json`、`inputs.json` 的 `pins_sha256`、`selected-product.json` 的 `overlay_sha256`、`exit.json` 的 `runner`。原件和对应的 `SHA256SUMS` 没有随仓库发布。
- `verify.py` 校验的 `sample.json`、`run.log`、`trace.json.gz`、`nats-*.log` 不含本机路径，没有改动。脱敏后的 `fixed-rejected.zip` 跑冻结门仍得到 `False`。
