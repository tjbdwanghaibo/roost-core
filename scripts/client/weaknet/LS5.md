# LS5：只读复核百席锁步帧

从仓库根运行。`CASE` 须是**同一场、已开始的** `lockstep-runtime100-v1` 历史 Hybrid 对局目录，包含 `case.json`、`ready.json`、`server-final.json`、`client.json`。读取器不写输入目录，不启动服务或网络。场次归属依赖原始目录和启动标识；这不是归档签名验证器，无逐席账本的汇总表不能反推结果。

```sh
python3 -B scripts/client/weaknet/inspect_ls5.py "$CASE"          # 诊断：能出报告即返回 0
python3 -B scripts/client/weaknet/inspect_ls5.py --check "$CASE"  # 验收：退出码见下
# 两种模式都可以加 --frames，列出每席每个窗内权威帧的 prefix_exact
```

两种模式输出同一份 JSON。看 `verdict.overall`，不要把能读出文件、`summary.correctness_pass` 或某一席 `complete` 当成总判。

| `verdict.overall` | `--check` 退出码 | 含义 |
|---|---:|---|
| `passed` | 0 | 百席严格帧链、连接采集均通过，所需账本记录完整。 |
| `failed` | 1 | 有可归属的严格帧链或采集期连接失败反例；其他席缺席或损坏不能抹掉反例。 |
| `unknown` | 2 | 没有已证实的反例，但未能证明百席通过。查逐席原因、`notes` 和 `summary.metrics_reason`。 |

文件缺失、无法解析、场次身份不符等不能生成报告的输入，两种模式均在标准错误说明原因并返回 2。`summary` 保持原指标口径。以下两轴独立：错帧不等于断线，收齐帧也不等于连接健康。即使两轴均通过，若必需的 gap/progress 记录损坏，总判仍是 `unknown`；无 gap **事件**的合法空表则不是损坏。

## 严格帧链与快照后的真实续帧

`verdict.strict_frame_chain` 取原账本 `correctness_pass`。权威侧由压测程序在调用 `Match.Tick` 之前取时刻，帧取 Tick 的返回值，框架里没有观测钩子。Tick 先切帧并写入历史、再编码广播，所以这个时刻不晚于提交，也不晚于任何席位释放该帧；已切出但广播失败的帧同样记录。客户端在 `FrameAssembler` 真正释放帧、安装快照后观察消费。每席的原字段 `status=complete` 要求：对窗内每个权威帧，从第 1 帧开始唯一、按序释放，SHA-256 与操作数均相同。`failed` 有反例，`unknown` 证据不足。快照不会把越过的帧补记为逐条执行。

每席另列 `snapshot_resume`，只问：**在这次采集内，能否看见安装快照后的真实新增连续释放？**

- 从已安装帧号的下一帧起，按 `applied` 原记录顺序核对权威帧号、摘要、操作数。只有超过此前安装或释放的最高帧号才加到 `new_releases`；安装本身和回绕重放不加。跳号、重复或内容错误会断开该段，须新安装才能开始另一段。这个计数覆盖全采集（含预热、排空），不是只数 `[2s,10s)` 的提交。
- `observed` 是至少一次真实续帧的证据，不承诺此后一直正常；`not_installed` 是未记录安装；`not_observed` 是有安装但到截止没有证实新增连续释放。`unknown` / `null` 表示无法判断（如账本缺失、快照与释放同刻无先后、时钟因果异常）。不读取网络 ACK、传统计数或截止后的 `after_capture_end` 作为续帧。
- 例：只释放 1，随后安装到 3，未见后续释放，计数为 0。若再真实释放匹配的 4，则计数为 1；2、3 仍未逐条释放，4 的严格前缀仍失败。续帧不是对快照状态内容、传输路径或游戏逻辑的验证。

## 连接采集健康与时间归属

`verdict.connection_capture` 只判客户端已登记的采集期失败，不宣称网络无丢包。Go 的 `benchClient.fail` 在同一把锁内追加 `Errors`（最多八条字符串）并首次设置 `ClosedNS`。每条错误没有独立时间戳。`runClient` 排空后给所有席位写入同一个 `CaptureEndNS`，随后才等待控制面停止、取消、计划关连接并收集终端行。计划关连接本身不写 `ClosedNS`。因此不能把所有非空错误一律放在窗内，也不能把所有错误都当作收尾噪声。

| 终端席位证据 | 连接判定（相对**含端点**的采集截止） |
|---|---|
| `ClosedNS=0` 且 `Errors` 为 JSON `null`（Go nil slice）或 `[]` | 未记录 `fail`。截止覆盖测量窗才通过。 |
| `0 < ClosedNS <= CaptureEndNS` 且有错误记录 | 首次失败已在采集内，含预热、测量、排空以及恰在截止；失败。不能给其余错误编造具体时间。 |
| `ClosedNS > CaptureEndNS` 且有错误记录 | **首次**失败已在截止后，所以所有记录均不证明采集内失败；截止覆盖测量窗则通过。保留截止与首次失败时间，不宣称收尾也健康或这是计划关闭。 |
| 有错误但 `ClosedNS=0`；正 `ClosedNS` 却无错误；字段缺失、错误文本为空、类型/条数不符、截止无效 | 无法可靠归时或字段与写入契约矛盾；未知，不签发健康通过。 |

通过必须是 100 个唯一有效席位；缺席、重席、非法额外行不能当成健康席位。正常采集使用一个公共截止，席位间截止互相矛盾时，不选择某行替全场定时。只比较同一客户端起点上的整数纳秒；这里不用服务端时钟，也不把 `10s` 误当作排空后的连接截止。

## 帧测量的计时边界

选取换算到客户端单调时钟的权威提交 `[2s,10s)`（恰在 2s 入窗，恰在 10s 不入窗）。已提交的帧允许在排空期、乃至恰在 `CaptureEndNS` 时释放；严格晚于截止的分区不参与匹配。客户端已结束而权威提交尚未发生，是不可见，不是漏帧。

跨进程只比较同一 Linux boot、同一 time namespace 的 `CLOCK_MONOTONIC`。每端启动时用本地 elapsed 前后夹住一次时钟读取，以中点估算原点、半个夹取区间估算误差。ready 与客户端原点须在误差内一致；两端原点误差之和最多 **1 ms**。`boundary_near_cuts` 标示靠近窗界的入窗提交；提交到释放的负差不截成 0，超出合并误差的提前释放或安装不能证明完整通过。此界限是这次启动标定的接纳条件，**不是**实测长时间漂移上限；不外推到跨主机或长跑。

## 离线验证

```sh
(cd scripts/client/weaknet && python3 -B -m unittest test_lockstep_down_history5_metrics test_inspect_ls5)
```

测试使用合成终端账本，含 CLI 进程退出码，不产生网络流量。验证采集实现本身时在 **Linux** 运行：

```sh
tags='single_room_study repair_measure rolling_history lockstep_history5'
CGO_ENABLED=0 go test -count=1 -tags "$tags" -run 'TestLS5|TestRollingFrameClock|TestSingleRoomOrdinaryLimits' \
  ./scripts/client/weaknet-bench
```

普通 CLI 仍限 1–20 席、不注册 `-single-room-study`；历史标签的 benchmark 拒绝启动或写输出。离线通过或标签测试通过都不是新的百人运行证据。
