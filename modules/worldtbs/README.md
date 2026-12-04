# worldtbs

给业务服务安装一个单进程纯内存战役宿主 `game/modules/worldcampaign`。业务提供参战部队与常驻战线命令，宿主在每个逻辑回合把活动战线封盘交给核心回合引擎 `gameplay/worldtbs` 结算。适合单进程业务服务器上持续推进的野战：两支军队跨区接敌互攻，后续增援入场时原交战双方无需重复下令。

```sh
roost module add worldtbs
```

在含业务服务的生成工程根目录执行。CLI 与工程依赖的 `roost-core` 均需包含 `worldtbs`。

- **无前置依赖**：不依赖其他模块，也不影响 `cellworld`、`turn`、`combat`。
- **纯内存可释放边界**：安装后只生成 `game/modules/worldcampaign` 宿主代码与测试；不投放怪物或城市，不挂持久实体，不加协议或 Player 状态，不注册时钟，不扫全图，**不跨进程重启恢复战斗**。
- **需要持久化业务实体与 settled 提交协调时**：请继续安装可选持久化模块 [worldtbs_owner](../worldtbs_owner/README.md)。核心引擎架构、v1/v2 战斗档位与升级说明见 [WorldTBS 框架文档](../../docs/gameplay/world-tbs.md)。

## 最短用法

```go
// troops 是业务层刚读取的权威部队快照，各部队历史 Round 允许不同
units, baseline, err := worldtbs.FreshBattleUnits(troops)
if err != nil { return err }

store, err := worldtbs.NewMemoryStore(units)
if err != nil { return err }
campaign, err := worldcampaign.New(worldtbs.Config{
    ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 4, MaxAttempts: 1,
}, store)
if err != nil {
    _ = store.Close()
    return err
}
defer func() {
    campaign.Close()
    _ = store.Close()
}()

front := worldcampaign.Front{11: 22, 22: 11} // 11 和 22 互攻
plan, err := campaign.Seal("ford.1", baseline+1, front) // plan 为 nil 表示无有效战线，不要提交
if err != nil || plan == nil { return err }
run, err := campaign.Submit(ctx, *plan)
if err != nil { return err }
rows, err := run.Wait(ctx)
```

## 创建与关闭战役

战役宿主由服务端显式创建、复用和关闭，安装模块不会自动启动任何战役：

1. 从业务权威实体读取参战部队快照，调用 `units, baseline, err := worldtbs.FreshBattleUnits(current)` 重定新交战的独立逻辑时钟（保留 HP、护盾与活跃 Effect 剩余寿命，不恢复旧 `Plan`，首回合从 `baseline + 1` 开始）。
2. 调用 `worldtbs.NewMemoryStore(units)` 创建本场交战的可释放内存状态，再通过 `worldcampaign.New(cfg, store)` 创建宿主。一份 `MemoryStore` 只配一个宿主。
3. 结束或停服时按顺序先调用 `campaign.Close()` 排空在途计算，再调用 `store.Close()` 释放内存工作集。

### 引擎配置

`worldtbs.Config` 的主要字段：

| 字段 | 取值 | 说明 |
| --- | --- | --- |
| `ZoneWorkers` | 1～1,024，必填 | 战区 worker 数 |
| `ComputeWorkers` | 1～1,024，必填 | 计算 worker 数 |
| `MaxActive` | 1～8,192，必填 | 同时推进中的计划上限 |
| `MaxAttempts` | 1～1,024，必填 | 单次计算最大尝试次数 |
| `Compute` | 可选 | 自定义纯伤害提议函数；不填使用 `worldtbs.DefaultCompute` |
| `CombatProfile` | 可选 | 战斗规则档位：`""`（默认）、`worldtbs.SkillCombatV1` 或 `worldtbs.SkillCombatV2` |
| `RuleID` | 自定义 `Compute` 时必填 | 规则版本号；使用内置 `Compute` 时留空或匹配对应档位默认值 |
| `DirectSiegeCommit` | 默认 `false` | 仅影响攻城（`Siege`）构图；本宿主仅派野战（`Clash`）线可不填，且与 `SkillCombatV2` 互斥 |

自定义 `Compute` 必须是确定性、无副作用的纯函数。调整确定性规则输出时必须更换新的 `RuleID`。

## 下达常驻命令与每轮封盘

`Front` 是活动战线的常驻命令表（`map[worldtbs.UnitID]worldtbs.UnitID`）。键为在场部队，值为目标部队 ID，`0` 表示在场不出手。表内命令跨回合持续有效：

```go
front := worldcampaign.Front{11: 22, 22: 11}
front[33] = 22     // 33 增援攻击 22
front[11] = 44     // 11 改换目标
front.Withdraw(22) // 22 撤退：删除自身命令，并将所有指向 22 的目标清零
```

外部逻辑时钟到达结算点时调用封盘：

```go
plan, err := campaign.Seal(id, round, front)
```

- `id`：本次封盘的稳定唯一单号（1～128 字节，允许字母、数字、`-`、`_`、`.`，`.` 不能在首尾或连用）。
- `round`：从 1 开始的逻辑轮次，必须严格大于战线上每个参战部队已结算到的轮次。
- 封盘只为在场且双端存活的有效命令生成 `Clash` 攻击线。
- 返回 `plan != nil` 时直接 `Submit`（或登记到 `Agenda`）；返回 `nil, nil` 表示战线已无有效攻击线，调用方应撤掉该战线的后续唤醒；返回 `err != nil` 时记录并隔离处理，不要把它当成空战线。

## 提交、调度与故障重开

直接提交或交由 `worldtbs.Agenda` 按逻辑时刻批派：

```go
// 直接提交
run, err := campaign.Submit(ctx, *plan)
rows, err := run.Wait(ctx)

// 或使用 Agenda 到点派发
agenda, err := worldtbs.NewAgenda(capacity)
err = agenda.Schedule(due, *plan)
batch, err := agenda.Dispatch(ctx, campaign.Engine, now, limit)
```

`Submit` 的 `ctx` 仅约束受理阶段，受理后调用方放弃 `Wait` 不会取消结算。处理 `Dispatch` 批次时应逐项检查 `DispatchResult.Err`，单张单据因路由过期被拒不能丢弃同批其他有效单据的 `Run`。

### 部分失败后放弃旧局、新建交战

引擎**不跨重启续战，也不重放已失败或部分发布的回合**：

- 任一计算或业务写入失败后，已确认发布的前置单位不会回滚；引擎在 `Finish` 时会封锁该轮参战单位，继续在旧 `MemoryStore` 上提交将返回 `worldtbs.ErrBattleEnded`。
- 正确恢复方式：先 `campaign.Close()` 与 `store.Close()` 丢弃旧实例，重新读取各参战实体的当前权威快照，调用 `worldtbs.FreshBattleUnits(current)` 重定基线后用新的 `MemoryStore` 与 `Campaign` 从 `baseline + 1` 开新局。
- 奖励发放、战报推送等外部副作用由业务方以稳定幂等键自行去重。

## 与 `skillbook` 联动

当工程同时安装了 `worldtbs` 与 `skillbook`（`roost module add worldtbs skillbook`）时，会自动生成以下联动文件：

| 文件 | 作用 |
| --- | --- |
| `game/modules/skillbook/worldtbs_environment.go` | 在 `init()` 中调用 `OnCompileEnvironment("worldtbs", skillcast.ConfigureEnvironment)`，向技能编译器注册 `worldtbs_charge` 资源 |
| `game/modules/skills/worldtbs_volley.json` | 标准控制技能 `skill.<PROJECT>.worldtbs.volley`：消耗 1 点 `worldtbs_charge`，1 逻辑回合不可退费前摇，次轮释放冻结齐射 |
| `game/modules/worldcampaign/skillbook.go` | 提供 `NewSkillCampaign`、显式内存候选入口 `NewSkillCampaignWithMemoryCandidates` 以及 `CastEffects` 类型别名 |
| `game/modules/worldcampaign/skillbook_test.go` 与 `memory_candidate_test.go` | 13 个联动用例，覆盖收费前摇、撤退不退费、新局丢弃未释放前摇、部分提交失败重开、v1 护甲暴击、v2 DOT/护盾/沉默/反伤吸血/有界连锁与内存候选等价校验 |

### 技能战役入口与显式 C3 内存候选入口

```go
// 标准入口：每轮准备阶段通过字节/JSON 检查点隔离候选状态
camp, err := worldcampaign.NewSkillCampaign(registry, skillbattle.Config{
    Workers:       2,
    CombatProfile: worldtbs.SkillCombatV2, // 可选："" / SkillCombatV1 / SkillCombatV2
    CombatSeed:    seedHex64,              // 存在暴击率时必填 64 位小写十六进制种子
    Commit:        commitOwnerFunc,        // 可选：按 UnitID 升序同步提交业务实体；nil 表示纯内存模拟
}, currentUnits, chargeMap)
if err != nil { return err }
defer camp.Close()

// 显式 C3 入口：进程内强类型内存候选边界（不受 64 MiB 字节检查点限制，减少编解码开销）
fastCamp, err := worldcampaign.NewSkillCampaignWithMemoryCandidates(registry, cfg, currentUnits, chargeMap)
```

关于 `NewSkillCampaignWithMemoryCandidates` 的关键边界：

- `cfg.Program` 会被自动替换为 `skillbook` 启动期编译好的不可变 `skill.<PROJECT>.worldtbs.volley` 程序。
- 内存候选模式在整场交战的生命周期内固定，不可中途切换；如需回退，只需为后续新建交战改回调用 `NewSkillCampaign`。
- 两种入口**均不启用重启续战**；交战中若任一 owner 的 `Commit` 返回错误，战役立即熔断返回 `skillbattle.ErrFenced`，调用方须关闭旧实例、重新读取权威实体再开新局。
- 在 `SkillCombatV2` 档位下，可在 `skillbattle.Round.CastEffects` 中附带 `worldcampaign.CastEffects`（冻结的状态意图 `Statuses` 与有界连锁 `Chain`），前摇释放时自动进入 v2 proof 校验与结算；若施法者在开场被沉默、阵亡或端点撤退，前摇会被截断且不退还已付电荷。

## 需要持久化业务实体时

本模块刻意不包含数据库实体与 Nest 事务协调。如果希望直接获得带真实 DAO 版本 CAS、代际拒旧、单字段原子落盘（单位快照 + `worldtbs charge` + 最近回执）以及 App 停机排空保护的持久化业务单位，请加装可选模块：

```sh
roost module add worldtbs_owner
```

详细接入方式见 [worldtbs_owner 模块说明](../worldtbs_owner/README.md)。

## 参考：宿主 API

`worldcampaign` 包（`game/modules/worldcampaign`）：

| 名称 | 签名 | 作用 |
| --- | --- | --- |
| `New` | `New(cfg worldtbs.Config, store worldtbs.SnapshotStore) (*Campaign, error)` | 创建基础野战宿主 |
| `Campaign.Seal` | `Seal(id string, round uint64, front Front) (*worldtbs.Plan, error)` | 将常驻命令封盘为 `worldtbs.Plan` |
| `Campaign.Submit` / `Close` / `Engine` | 内嵌 `*worldtbs.Engine` | 提交计划、关闭引擎或传给 `Agenda.Dispatch` |
| `Front` / `Front.Withdraw` | `map[worldtbs.UnitID]worldtbs.UnitID` | 常驻命令表与撤退清理 |
| `NewSkillCampaign` | `NewSkillCampaign(registry *app.Registry, cfg skillbattle.Config, units []worldtbs.Unit, charges map[worldtbs.UnitID]int64) (*skillbattle.Campaign, error)` | （需 `skillbook`）创建标准技能战役 |
| `NewSkillCampaignWithMemoryCandidates` | 同上 | （需 `skillbook`）创建显式 C3 内存候选技能战役 |
| `CastEffects` | `type CastEffects = skillbattle.CastEffects` | （需 `skillbook`）单次付费施法绑定的 v2 冻结效果载荷 |

常用核心接口（`gameplay/worldtbs`）：`FreshBattleUnits`、`NewMemoryStore`、`MemoryStore.Lookup`、`MemoryStore.Results`、`MemoryStore.ActivePlans`、`MemoryStore.Close`、`NewAgenda`、`Agenda.Schedule`、`Agenda.Dispatch`、`Run.Wait`。

## 示例用例与测试

基础用例（`game/modules/worldcampaign/campaign_test.go`）：

| 用例 | 演示场景 |
| --- | --- |
| `TestWorldCampaignStandingOrdersAndRelief` | 外部逻辑时刻到点派发两轮野战；第二轮第三阵营增援介入，原双方无需重新下令 |
| `TestWorldCampaignWithdrawRetargetAndDeath` | 阵亡、撤退（`Front.Withdraw`）与改换目标后的战线收敛；无有效线时 `Seal` 返回 `nil, nil` |
| `TestWorldCampaignStaleRouteDoesNotHideResults` | 部队换区导致 `Epoch` 变化后，旧路由或旧轮次单据被拒，不影响同批其他有效单据 |
| `TestWorldCampaignFreshBattleAfterPartialFailure` | 部分提交失败后放弃旧局，保留已接受前缀，经 `FreshBattleUnits` 重定基线开新局 |

运行校验与测试：

```sh
# 模块基线验收
roost module verify worldtbs --json

# 运行基础宿主用例
go test -count=1 -v ./game/modules/worldcampaign -run '^TestWorldCampaign'

# 若同时安装了 skillbook，运行 13 个技能联动用例
go test -count=1 -v ./game/modules/worldcampaign -run '^TestWithWorldtbsSkillbook'
```

## 限制

- 只处理业务显式划定的活动战线，不自动扫描或合并全图交战，也不跨服抢占部队；互相影响的战线必须放入同一 `Front`。
- 同一单位已有在途计划未完结时，包含该单位的新计划会被拒绝。
- `MemoryStore`、`Front` 与未提交的 `Agenda` 均仅存内存，进程重启即丢弃；活跃工作集受 `MaxStoreUnits`、`MaxStorePlans` 与 `MaxStoreBytes`（512 MiB）限制。
- 所有战力、阵营、路由、逻辑时间与 `CombatSeed` 必须由服务端权威生成与校验，不得信任客户端透传。
- 不含客户端协议、集群仲裁与性能承诺；引擎压测基线见 [WorldTBS 性能文档](../../docs/performance/world-tbs.md)。
