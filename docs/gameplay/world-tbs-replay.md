# WorldTBS 参考战斗回放（`worldtbs-replay`）

`cmd/worldtbs-replay` 基于真实的 `worldtbs.Engine` 与 `MemoryStore`，演示一场包含截击、换目标、蓄力待办、迟到援军与攻城破防的三回合参考战斗，用于验证多 worker 并发确定性与战线归属语义。引擎接入见 [WorldTBS 手册](world-tbs.md)。

## `cmd/worldtbs-replay` 用法示例

在仓库根目录执行（纯本地数据，不连在线服务，也不启动时钟）：

```sh
# 1. 运行内置场景并对比 1 worker 与 4 worker 的输出是否逐字节一致，再与仓库标准战报比对
go run ./cmd/worldtbs-replay \
  -input cmd/worldtbs-replay/testdata/p0-input.json \
  -workers 1 -compare-workers 4 > /tmp/replay.json
cmp /tmp/replay.json cmd/worldtbs-replay/testdata/p0-trace.json

# 2. 导出内置输入 JSON 作为自定义实验模板
go run ./cmd/worldtbs-replay -print-input > /tmp/my-battle.json

# 3. 修改后从文件或标准输入重放
go run ./cmd/worldtbs-replay -input /tmp/my-battle.json -workers 4 > /tmp/my-trace.json
cat /tmp/my-battle.json | go run ./cmd/worldtbs-replay -input - -workers 2 -compare-workers 8 > /tmp/my-trace.json
```

### 命令行参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-input <路径>` | 空（使用内置场景） | 读取输入 JSON；传 `-` 时从 stdin 读取。单文件上限 1 MiB，仅允许单个 JSON 值，拒绝未知字段。 |
| `-print-input` | `false` | 仅向 stdout 打印内置输入 JSON，不运行引擎（不可与 `-compare-workers` 同时使用）。 |
| `-workers <n>` | `1` | 同时设置 `ZoneWorkers` 与 `ComputeWorkers`，范围 1～32。 |
| `-compare-workers <n>` | `0`（关闭） | 以新引擎和空账本按该 worker 数再跑一遍，要求整份 JSON 战报逐字节一致，范围 0～32。 |

### 输出行为

- **stdout**：仅在全部运行（含可选对比）成功后输出缩进格式的完整 JSON 战报；出错或两遍结果不一致时 stdout 为空并以非零退出。
- **stderr**：开启 `-compare-workers` 时输出一行紧凑 JSON 内容的 SHA-256 摘要（用于快速核对内容一致，与缩进文件的字节哈希不同）。

## 三回合结算轨迹

参考输入见 [p0-input.json](../../cmd/worldtbs-replay/testdata/p0-input.json)，标准战报见 [p0-trace.json](../../cmd/worldtbs-replay/testdata/p0-trace.json)（“截止”指权威收件截止时刻）：

| 回合 / 截止 | 关键事件 | 已提交结果 |
| --- | --- | --- |
| **第 1 回合（截止 10）** | 20 号枪兵拦截 11 号骑兵；42 号援军时刻 9 到达参战，53 号未到。 | 拦截伤害 `8 × 150% = 12`，11 号兵力 `24 → 12`；攻城按剩余兵力结算 `12 × 75% = 9`，城防 `25 → 16`；42 对 22 造成 3 点伤害。 |
| **第 2 回合（截止 20）** | 31 号双槽均选中 20 号：一槽普攻，另一槽消耗唯一蓄力费用并登记不可变待办（记录施放回合、到期回合、来源、目标、线与槽）。53 号时刻 21 才收到，延后至下回合。 | 普攻 `floor(6 × 75%) = 4`，20 号 `16 → 12`；蓄力当回合零伤害，待办 +1、剩余费用 0；城防 `16 → 7`。 |
| **第 3 回合（截止 30）** | 53 号入场（兵力 5）成为 31 号普攻新目标；上一回合已付费的蓄力待办仍绑定原战线与 20 号。 | 普攻向 53 提议 6 点（实际扣 5 致死），53 同阶段已封闭出手仍对 42 造成 1 点；蓄力对 20 造成 `floor(6 × 125%) = 7`（`12 → 5`，不再扣费）；攻城提议 9 点打掉最后 7 点城防，阵亡与归属变更各仅提交一次，城池归阵营 1。 |

## 换目标与失败重试语义

战报逐回合记录封盘命令、候选目标、命中提议（`Hit.Damage`）、实际扣盾/扣血、阵亡与城池归属、待办队列与费用余额，重点演示四条语义：

1. **旧战线保活**：来源更换当前目标后，仍挂有待办任务的旧战线不会立即删除。
2. **绑定原目标**：待办任务严格按施放时记录的线与目标结算，不随来源当前目标漂移；若旧目标已失效，释放取消且不改投新目标、不退已消费费用。
3. **稳定平局裁决**：候选平局按稳定的目标号与线号排序，与 Go map 遍历顺序无关。
4. **同进程 `Session` 重试**：`Step` 仅在整轮 `Wait` 成功后推进游标与待办；若中途准入、等待或部分提交失败，用有效 context 重调 `Step` 会保留原计划、候选决定与已付费待办。

## 运行测试

```sh
go test ./cmd/worldtbs-replay ./gameplay/worldtbs/examples/fieldbattle
```

覆盖范围：

- [field_trace_test.go](../../cmd/worldtbs-replay/field_trace_test.go)：独立手算断言核对每回合关键血量、待办与归属数值。
- [fieldbattle_test.go](../../gameplay/worldtbs/examples/fieldbattle/fieldbattle_test.go)：旧目标阵亡/撤出、前阶段阵亡、同槽占用、多并发度一致性及部分提交后重试。

> [WorldTBS 性能基线](../performance/world-tbs.md) 复用了本例的 `fieldbattle.Compute` 作为伤害公式，但规模化压测预先封盘，不含本例的目标筛选、待办调度与 JSON 编码开销。

## 限制

- 兵种倍率、蓄力费用与“次回合释放”属于示例自定义规则，并非引擎内置规则；示例待办仅存内存，不支持宕机续跑或线上发奖。
- 战报中的线 ID 为 `uint64`，使用 JavaScript 默认 `Number` 解析会丢失精度，核对身份请使用支持 64 位整数的工具。
- `Hit.Damage` 是伤害提议（可能高于目标剩余血量），统计真实战损请读取实际扣盾与扣血字段。
