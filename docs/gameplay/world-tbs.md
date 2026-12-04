# WorldTBS：大世界区域并行回合战斗

`gameplay/worldtbs` 是面向大地图并发交战的服务端回合战斗引擎。战区（Zone）只划分部队写权，战线（Order）决定交战关系，跨区边界不影响胜负结算。引擎只负责战斗结算，不启动地图、不依赖 `ai` 或 `level`，与 `cellworld`、房间 `turn` 及双人 `combat` 相互独立。

- 完整三回合实战演练与 CLI 战报见 [WorldTBS 参考战斗回放](world-tbs-replay.md)
- 构图对比、GC 相位与本机压测数据见 [WorldTBS 性能基线](../performance/world-tbs.md)
- 单进程战役宿主模块见 [worldtbs 模块说明](../../modules/worldtbs/README.md)
- 可选持久化业务 owner 模块见 [worldtbs_owner 模块说明](../../modules/worldtbs_owner/README.md)

## 升级说明与核心定位

### 核心定位：不跨重启续战

WorldTBS 是进程内、可释放的战斗结算执行器，**不提供跨进程重启续战**。

- `MemoryStore`、`Campaign`、`Plan`、施法控制器（`skillcast.Controller`）以及在途付费前摇均属于进程内临时战斗状态，进程重启或交战中断后直接废弃，不从战斗日志恢复，也不替代业务层的持久实体。
- 业务持久实体只保存已确认的单位快照与资源余额；每场新交战都直接从当前权威实体状态重新起盘。

### 已移除的旧接口与现行错误语义

以下旧接口与单机文件恢复链路已从 `gameplay/worldtbs` 移除：

- **文件账本与分平台锁**：移除 `FileStore`、`OpenFileStore` 以及原 `ledger.go`（含分平台文件锁实现 `ledger_unix.go`、`ledger_windows.go`、`ledger_other.go`）。
- **部分回执重放恢复**：移除 `PendingPlans()` 与原 `scheduler_replay.go` 的重放恢复路径，引擎不再接受已发布过部分回执的计划重新进入执行。

现行容量与失败错误语义如下：

| 错误 | 现行语义 |
| --- | --- |
| `ErrStoreFull` | `MaxStoreUnits`（262,144）、`MaxStorePlans`（65,536）与 `MaxStoreBytes`（512 MiB 编码工作集预算）仅约束当前活跃单位与在途执行的工作集；每轮 `Finish` 后立即释放该轮计划占位，不再永久留存历史账本 |
| `ErrBattleEnded` | 某轮计算、提交或等待失败时，`Finish` 会封锁本场交战中该轮涉及的参战单位（拒绝重放已放弃的回合）；继续在旧 `MemoryStore` 上提交包含这些单位的新计划将返回 `ErrBattleEnded` |
| `ErrPlanExpired` | 目标计划已完结或已从活跃集合清理，向已失效的计划 ID 发起 `Commit`、`SealEffects` 或 `Finish` 时返回此错误 |

### 从实体当前权威状态新建交战

无论服务冷启动，还是交战中途遭遇异常，新建交战都按以下四步执行：

1. **读取权威实体快照**：从业务持久层或内存实体表读取全部参战单位的最新快照（允许各单位此前已提交的 `Round` 互不相同）。
2. **调用 `worldtbs.FreshBattleUnits(current)` 重定战斗时钟**：
   - 返回 `(units, baseline, err)`，为本场新交战建立独立的战斗逻辑时钟。
   - 保留各单位的 `HP`、`Shield`、活跃 Effect 身份与剩余寿命，并将所有活跃 Buff 的 `AppliedTick` 与 `DueTick` 平移到新基线；**不恢复旧 `Plan`，也不补跑过期结算或 DOT**。
   - 新交战的首回合轮次为 `baseline + 1`。
   - 持久化实体版本号（如 DAO `Version`）独立于此重定后的战斗时钟，调用方须保留原始输入快照或实体版本号，供业务层提交时做 CAS。
3. **构造新交战实例**：使用 `NewMemoryStore(units)` + `NewEngine(cfg, store)`，或使用带技能前摇控制的高层入口（`skillbattle.New`、`worldcampaign.NewSkillCampaign`、`worldcampaign.NewPersistentSkillCampaign` 及其显式内存候选入口）启动交战。
4. **遇错即弃、关旧开新**：交战中途若遇部分业务提交失败、`ErrBattleEnded` 或 `skillbattle.ErrFenced`，必须放弃本场交战并关闭旧实例（先 `engine.Close()` 再 `store.Close()`，或关闭对应 `Campaign`），随后重新读取权威实体状态、再次经 `FreshBattleUnits` 开新局。

```go
// 1. current 为刚从业务权威实体读取的最新快照（各单位已有 Round 允许不同）
units, baseline, err := worldtbs.FreshBattleUnits(current)
if err != nil {
    return err
}

// 2. 用重定基线后的快照建立新的可释放内存战斗状态
store, err := worldtbs.NewMemoryStore(units)
if err != nil {
    return err
}
engine, err := worldtbs.NewEngine(worldtbs.Config{
    ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 8, MaxAttempts: 2,
}, store)
if err != nil {
    _ = store.Close()
    return err
}
defer func() {
    engine.Close()
    _ = store.Close()
}()

// 3. 首回合从 baseline + 1 开始
firstRound := baseline + 1
run, err := engine.Submit(ctx, worldtbs.Plan{
    ID:    "north-bridge-1",
    Round: firstRound,
    Members: []worldtbs.Member{
        {ID: units[0].ID, Zone: units[0].Zone, Epoch: units[0].Epoch},
        {ID: units[1].ID, Zone: units[1].Zone, Epoch: units[1].Epoch},
    },
    Orders: []worldtbs.Order{
        {Line: 81, Slot: 1, Phase: worldtbs.Clash, Source: units[0].ID, Target: units[1].ID},
    },
})
if err != nil {
    return err
}
rows, err := run.Wait(ctx)
if err != nil {
    // 遇到 ErrBattleEnded 或提交失败：退出本场，重新读取权威实体再经 FreshBattleUnits 开新局
    return err
}
_ = rows // 按 Unit.ID 升序返回；结合原始实体版本号在业务边界完成 CAS 落盘
```

## 快速接入

最快体验方式是安装自带单进程战役宿主的模块（见 [worldtbs 模块说明](../../modules/worldtbs/README.md)）：

```sh
roost module add worldtbs
```

已有地图与时钟的宿主也可直接导入 `gameplay/worldtbs`：

```go
units, baseline, err := worldtbs.FreshBattleUnits([]worldtbs.Unit{
    {ID: 11, Zone: 1, Epoch: 1, Faction: 1, HP: 20, Power: 7, Actions: 1},
    {ID: 22, Zone: 2, Epoch: 1, Faction: 2, HP: 16, Shield: 3},
})
if err != nil { return err }
store, err := worldtbs.NewMemoryStore(units)
if err != nil { return err }
engine, err := worldtbs.NewEngine(worldtbs.Config{
    ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 8, MaxAttempts: 2,
}, store)
if err != nil {
    _ = store.Close()
    return err
}
defer func() {
    engine.Close()
    _ = store.Close()
}()

run, err := engine.Submit(ctx, worldtbs.Plan{
    ID: "north-bridge-17", Round: baseline + 1,
    Members: []worldtbs.Member{{ID: 11, Zone: 1, Epoch: 1}, {ID: 22, Zone: 2, Epoch: 1}},
    Orders:  []worldtbs.Order{{Line: 81, Slot: 1, Phase: worldtbs.Clash, Source: 11, Target: 22}},
})
if err != nil { return err }
rows, err := run.Wait(ctx) // 11 出手 7 点：22 先扣 3 盾再扣 4 血，最终 HP=12、Shield=0
if err != nil { return err }
_ = rows // 按 Unit.ID 稳定排序，携带每目标本回合有序事实
```

## 引擎配置与战斗规则档位

### 引擎配置

`NewEngine(cfg Config, store SnapshotStore)` 支持的参数：

| 字段 | 取值 | 说明 |
| --- | --- | --- |
| `ZoneWorkers` | 1～1,024 | 战区 worker 数，同时承接源区派单与目标区归并提交 |
| `ComputeWorkers` | 1～1,024 | 共享有界计算池大小，与战线或城池数量解耦 |
| `MaxActive` | 1～8,192 | 并发推进中的清单上限，超限直接返回 `ErrMaxActive` |
| `MaxAttempts` | 1～1,024 | 单次计算最大尝试次数（含首次），失败用同一冻结快照重算 |
| `Compute` | 默认 `DefaultCompute` | 自定义纯伤害提议函数，不可修改其他单位 |
| `CombatProfile` | `""`、`SkillCombatV1` 或 `SkillCombatV2` | 战斗规则档位，必须与 `Plan.CombatProfile` 一致 |
| `RuleID` | 随档位缺省 | 规则版本标识；自定义 `Compute` 时必填，改动确定性输出必须升级 `RuleID` |
| `DirectSiegeCommit` | 默认 `false` | 攻城直交构图优化（见下文“攻城直交构图”），**与 `SkillCombatV2` 互斥** |

### 战斗规则档位

引擎提供三个显式版本化的战斗档位，`Config.CombatProfile` 与 `Plan.CombatProfile` 必须精确一致：

| 档位 | `CombatProfile` 常量 | 缺省 `RuleID` | 能力范围与约束 |
| --- | --- | --- | --- |
| 基础规则 | `""` | `DefaultRuleID`（`worldtbs.v1`） | 原始简洁结算：`min(HP, Power)` 先扣护盾再扣兵力；不接受护甲、暴击、v2 状态字段或 `CombatSeed` |
| 数值战斗 v1 | `SkillCombatV1`（`skill.combat.v1`） | `DefaultCombatRuleID`（`worldtbs.combat.v1`） | 启用伤害类型（`DamageType`）、护甲（`Armor`）、魔抗（`MagicResistance`）、穿透（`Penetration`）与确定性暴击（`CriticalChanceBP`、`CriticalMultiplierBP`）；`Compute` 返回原始伤害提议，减伤与暴击统一在目标归并阶段应用；任一单位暴击率 > 0 时必须提供 32 字节（64 位小写十六进制编码）的 `Plan.CombatSeed` |
| 效果与连锁 v2 | `SkillCombatV2`（`skill.combat.v2`） | `DefaultEffectsRuleID`（`worldtbs.combat.v2`） | 在 v1 数值结算基础上启用完整状态效果、撤退截断、吸血/反伤反馈与有界连锁；**要求 store 实现 `EffectsStore`**（`MemoryStore` 已内置实现），**禁止启用 `DirectSiegeCommit`** |

`SkillCombatV1` 与 `SkillCombatV2` 的暴击判定均基于 `HMAC-SHA256(CombatSeed, profile, RuleID, Plan.ID)` 派生的确定性随机流，严格绑定轮次、阶段、线号与源/目标 ID，不受 worker 并发顺序或计算重试影响。`CombatSeed` 属于服务端私有输入，切勿在对外战报中暴露给客户端。

#### v2 效果系统（`SkillCombatV2`）结算顺序

在 `SkillCombatV2` 档位下，每一条相互关联的独立战线按固定顺序完成全战线确定性结算：

1. **回合开场（Round Open）**：按顺序结算到期或生效中的持续伤害（`EffectDOT`）并清理过期状态，随后确定开场后的存活、沉默（`EffectSilence`）与撤退（`Plan.Withdrawn`）资格；撤退成员不可作为本轮攻击线、状态或连锁的端点。
2. **三阶段主击与有界连锁**：同一阶段内全部提议读取该阶段起始快照；实际扣血按目标 ID 与线 ID 升序执行。主击命中后，挂接在对应根线上的 `Plan.Chains`（每条链最多 `MaxChainTargets = 4` 个额外目标，按 `RateBP` 衰减）按广度优先波次展开；全部波次结束后，存活的根线受击方每轮至多触发一次反击。
3. **反馈结算（反伤与吸血）**：按主击结算顺序接反击结算顺序收集反馈队列，**先执行全部反伤（`ReflectBP`），再执行全部吸血治疗（`VampBP`，受 `MaxHP` 上限约束）**；目标已阵亡时的丢弃量记为抑制事实（`*_suppressed`），不改动血池。
4. **回合收尾（Round Close）**：安装宿主封盘的 `Plan.Statuses`（护盾 `EffectShield`、沉默 `EffectSilence`、持续伤害 `EffectDOT`，持续 1～1,024 轮）并执行换区交接。
5. **独立 Proof 校验**：在任何 owner 提交最终 `Outcome` 之前，引擎先将本战线的根提议磁带封装为 `EffectsSettlement` 交给 `EffectsStore.SealEffects`；store 在锁外独立重算整条战线并校验每名成员的期望回执完全一致，未通过 proof 校验前拒绝任何 `Commit`。

## 执行角色与并行模型

| 角色 | 输入 | 职责 |
| --- | --- | --- |
| 调度（`Agenda` / `ClockWorker`） | 活动名单、到期逻辑时刻、每阶段线列表 | 按到期时刻封盘并派发就绪任务；只为封盘名单建图，不扫全图，不按区建 ticker |
| 源区 worker | 冻结前阶段快照、攻击方整回合行动槽 | 源区派单；单槽跨阶段仅能消费一次，不能直接改其他单位兵力 |
| 计算 worker | 不可变 `Task{Key, Source, Target}` | 执行确定性、无副作用、响应取消的纯函数并返回 `Hit` |
| 目标区 worker | 本阶段全部来袭线的计算结果 | 按线 ID 升序权威归并（共用一份盾），择一反击汇回攻击方，提交终态、事实与移交回执 |

源区与目标区运行在同一组战区 worker 上，多逻辑战区可复用同一串行通道；持有某区执行权时绝不阻塞等待另一战区完成。

## 阶段、因果与结算规则

### 三阶段与局部因果

每轮包含三个有序阶段：`Intercept`（拦截） → `Clash`（交锋） → `Siege`（攻城）。

- **跨阶段因果**：例如 A 拦截 B（`Intercept`），B 攻打 C 城门（`Siege`）；A→B 先结算，B 以剩余兵力发动攻城（若阵亡则无后续出手）。
- **同阶段快照读**：同一阶段内的所有线都读取该阶段起始状态，双方互击可同时阵亡；反击在本阶段汇回原来源，且不再触发二次反击。
- **局部并行**：无因果依赖的战线（如远区 D→E）不等待热门城池的全局阶段屏障；远区单位完成交接即可参与下一轮。
- **显式封盘**：互相影响的战线必须由宿主放入同一份 `Plan`。两份独立清单同时写同一单位时，后提交者直接被拒绝；引擎不靠 AOI 或相邻关系猜测参战方。

### 默认伤害、反击与换区

- 默认规则下伤害提议为 `min(出手时兵力, Power)`，先扣盾再扣兵力；消耗顺序与最后一击归属严格按线 ID 升序决定。城破后记录归属并将 HP 置 0。
- 存活部队每回合最多反击一次，目标为第一条满足条件的正伤害来袭线（即使该来袭伤害被护甲/护盾完全吸收，只要原始提议为正即触发反击选择）。
- `MoveTo` 在回合末随终态一起更新单位的 `Zone` 与 `Epoch`（战斗写权版本号），换区后旧区无法再起新单。
- 仅在某份 `Plan` 仍在活跃执行期间，同 ID 同内容的并发重复 `Submit` 会复用同一次执行句柄；计划完结并 `Finish` 后即从活跃集合移除。

## 封盘调度（`Agenda` 与 `ClockWorker`）

需要按权威截止时刻动态增改名单时，使用 `Agenda`：

1. `Agenda.Schedule(due, plan)` 登记带截止时刻的名单；封盘前可 `Inspect` 并凭 `Replace(expectedRevision, plan)` 整份替换（修订号由 `Agenda` 全局单调发放，撤回再登记发放新号，防旧号误改；同旧号同内容重试幂等）。
2. `Dispatch(ctx, engine, now, limit)` 冻结所有 `due <= now` 的名单并分批提交，不等待战果。准入失败的名单会停放并返回 `DispatchResult.Err`，需宿主显式 `Retry` 或 `Withdraw`，不会阻塞后续名单。
3. 宿主若无现成调度循环，可用 `NewClockWorker(agenda, engine, queueCap, maxAdmissions)` 单独起调度协程：

```go
w, err := worldtbs.NewClockWorker(agenda, engine, queueCap, maxAdmissions)
pulse, err := w.Post(now)        // 非阻塞，队列满返回 ErrClockBusy
receipts, err := pulse.Wait(ctx) // 返回各清单准入回执（非战果），战果另等各 Run.Wait
```

> 优雅关停顺序：`w.Close()`（排完已受理脉冲） → `engine.Close()`（排空全部计算与提交回调） → `store.Close()`（释放内存工作集）。

### 异常与放弃契约

- `Run.Wait` 超时仅代表调用方停止等待，不会取消已受理的一轮结算。
- 任一计算或提交失败时，引擎会等待该轮全部在途回调退出后调用 `store.Finish(plan, cause)` 封锁该轮参战单位；已向外部业务发布的成员回执不会回滚。
- 收到失败结果或 `ErrBattleEnded` 后，不得在旧 `MemoryStore` 上重放该轮；必须关闭旧引擎与旧 `MemoryStore`，从权威实体重新读取状态并经 `FreshBattleUnits` 开新局。

## 攻城直交构图（`DirectSiegeCommit`）

默认关闭，仅适用于默认档位与 `SkillCombatV1`（与 `SkillCombatV2` 互斥）。开启后，`Siege` 相攻击方的提交节点直接依赖前一相端点与己方目标城主击，跳过本相两次不改状态的空归并（攻城相无针对攻击方的来袭且城池不反击），单城 128 部队调度节点数减少约 40%，战果与回执顺序与默认构图完全一致。

## 技能施法子包：`skillcast` 与 `skillbattle`

核心包下新增两个子包，用于把 `gameplay/skill` 的受控施法状态机接入 WorldTBS 逻辑回合：

### `gameplay/worldtbs/skillcast`

面向单所有者的纯控制桥接，负责把 `gameplay/skill.Runtime` 映射到 WorldTBS 逻辑回合（1 tick = 1 回合）：

- **职责边界**：只负责校验受控技能模板、扣除 `worldtbs_charge` 资源（`ResourceKey = "worldtbs_charge"`、`ResourceHandle = 60000`）、管理 1 逻辑回合的不可退费前摇（`windup_ticks=1, commit_tick=0, recovery_ticks=0`）与冷却，前摇完成后释放冻结的 `Binding{CastID, Line, Slot, Source, Target}`。**本身不计算伤害，也不修改任何单位 HP/护盾。**
- **环境与模板**：提供 `ConfigureEnvironment(*skill.CompileEnvironment)` 向技能编译器幂等注册 `worldtbs_charge` 资源，并提供 `Definition(id)` 产出标准控制技能定义。
- **候选隔离**：`Controller` 非并发安全，支持 `Checkpoint`/`Restore` 字节检查点以及 `CaptureCandidate`/`RestoreCandidate` 进程内强类型候选边界（详见下文 C3 入口说明）。两类快照均用于单步计算前的隔离回退，而非重启凭证。

### `gameplay/worldtbs/skillbattle`

把 `skillcast.Controller` 与 `worldtbs.Engine` / `MemoryStore` 组合成按回合推进的技能战役 `skillbattle.Campaign`：

- **两段式 `Step(ctx, round)`**：
  1. 在隔离的候选控制器上完成前摇推进、新施法扣费、撤退/阵亡/沉默截断、冻结 `CastEffects` 载荷校验与 `worldtbs.Plan` 装配；**任何纯校验错误都不会污染当前战役状态**；
  2. 交给 `worldtbs.Engine` 完成纯计算，全部成功后按 `UnitID` 升序同步调用 `Config.Commit(ctx, OwnerCommit)`；每个 `OwnerCommit` 携带本次实例唯一的 `BattleID`、`PlanID`、本轮变更前快照 `Before`（首轮为原始实体快照而非重定基线副本）、完整 `Outcome` 以及 `ChargeBefore`/`ChargeAfter`。
- **单向熔断 `ErrFenced`**：一旦进入执行后发生计算失败、等待取消、`Commit` 返回错误或 panic，`Campaign` 立即关闭内部 `MemoryStore` 并封锁自身，返回包装 `skillbattle.ErrFenced` 的错误；后续所有调用均直接返回 `ErrFenced`，调用方须放弃该实例并从权威实体重新开局。
- **纯内存模拟模式**：当 `Config.Commit == nil` 时，战役仅作为进程内纯内存推演运行，不落盘业务状态。

## 模块接入与持久化边界

根据业务是否需要技能前摇控制、持久化实体落盘以及高频内存候选优化，接入分为三层：

| 接入层 | 依赖模块 / 入口 | 持久化与状态边界 | 适用场景 |
| --- | --- | --- | --- |
| **1. 基础 `worldtbs` 模块** | `roost module add worldtbs`（可选加 `skillbook`）<br/>`worldcampaign.New`、`worldcampaign.NewSkillCampaign` | 全内存可释放状态，不挂持久实体、不注册时钟、不跨重启恢复；`NewSkillCampaign` 由调用方自选 `cfg.Commit` | 已有外部持久层、或只需进程内野战/模拟战役的服务 |
| **2. 可选 `worldtbs_owner` 模块** | `roost module add worldtbs_owner`（配合 `skillbook`）<br/>`worldowners.FromRegistry`、`worldcampaign.NewPersistentSkillCampaign` | 提供本地持久实体 `WorldTbsOwner`（真实 DAO 版本 CAS、单调 `Generation` + `Executor` 拒旧、单字段原子落盘状态 + `worldtbs charge` + 最近回执）；仍不恢复旧 `Campaign` / `Plan` / 在途前摇 | 需要开箱即用的单 sid 本地持久业务单位与 settled 提交协调的服务 |
| **3. 显式 C3 入口（内存候选边界）** | `skillbattle.NewWithMemoryCandidates`<br/>`worldcampaign.NewSkillCampaignWithMemoryCandidates`<br/>`worldcampaign.NewPersistentSkillCampaignWithMemoryCandidates` | 仅切换进程内施法控制候选的拷贝表示，会话准入、业务提交与停机排空语义完全不变；**同样不启用重启续战** | 大规模参战或高频步进下希望省去每步字节/JSON 检查点编解码的场景 |

### 显式 C3 入口：进程内强类型内存候选边界

默认 `New` / `NewSkillCampaign` / `NewPersistentSkillCampaign` 入口在每轮准备阶段通过 `skillcast.Controller.Checkpoint()` / `Restore()` 生成并校验字节/JSON 快照以隔离候选状态。三个显式 `*WithMemoryCandidates` 入口改为使用进程内强类型、不可变的 `skillcast.Candidate`（底层调用 `skill.Runtime.CaptureControlCandidate` / `RestoreControlCandidate`）：

- **收益与界限**：省去每步 JSON 编解码与校验和计算，且不受 `skill.Runtime` 字节检查点 `64 MiB` 体积上限限制（仍受记录条数上限 `CheckpointMaxRecords` 与运行期容量限制约束）。
- **整场固定，不可热切**：是否启用内存候选在创建战役时确定并伴随该场交战的整个生命周期，不支持运行中途切换（因大内存候选本身可能超过字节检查点的 64 MiB 上限）。
- **无痛回退**：如需回退，只需为后续新建交战换回原 `New` / `NewSkillCampaign` / `NewPersistentSkillCampaign` 入口，配置结构无需改动。
- **不改变重启语义**：`skillcast.Candidate` 只是进程内隔离拷贝，不是持久化格式，不启用也不支持跨重启续战。

### 单 owner 原子提交边界（`worldtbs_owner`）

在接入 `worldtbs_owner` 后，业务持久化遵循以下硬边界：

- **走 `RequestSettled` 而非普通 `Request`**：每个 `WorldTbsOwner` 的读写与提交均经 `handler.WorldTbsSettled` 调用 `nest.RequestSettled`；普通生成接口调用的 `Request` 在等待超时后不会取消已受理写入，无法提供确定的收敛语义。
- **`rollback=undo durability=async` 持久性语义**：`WorldTbsOwner` 的 `Bootstrap`、`Read`、`Claim`、`Commit` 四个 Nest handler 均声明 `rollback=undo durability=async`，并将完整 `Unit`、`worldtbs_charge`、`Generation`、`Executor` 与最近回执 `Last` 打包写入单一 DAO 字段 `state_v1`（上限 `64 KiB`）。单 owner 内部状态不可撕裂，但 `async` 仅表示 **WAL 追加确认**，不等同于 `fsync` 或 Mongo 投影完成。
- **独立的 `worldtbs charge` 资源**：`worldtbs charge` 是模块自有作战资源，随 `WorldTbsOwner` 状态共同持久化，**不自动映射 `wallet` 或 `Player`**。
- **逐 owner 提交与 `ErrFenced`**：一轮纯计算完成后，按 `UnitID` 升序逐个调用 `Session.Commit`。任一 owner 提交失败、遇到 DAO 版本冲突（`ErrRevision`）、代际/执行者失配（`ErrGeneration`）或返回快照核验失败（`ErrCorrupt`），立即返回包装 `skillbattle.ErrFenced` 的错误并废弃整场交战（`PersistentSkillCampaign.Step` 同时调用 `owners.Close()`）。**已提交的前置 owner 保持为已确认的业务事实，不会回滚**；新交战必须重新从权威实体读取状态并经 `FreshBattleUnits` 开局。

### 停机排空边界（`worldowners.Coordinator` 与 `app.ErrDrainIncomplete`）

`worldowners.FromRegistry(registry)` 在进程内发布唯一协调器，并自动通过 `app.AddIngress(registry, "worldtbs-owner", c)` 接入 App 停机第一步：

1. **先拒新入口**：`CloseIngress(ctx)` 立即将协调器置为关闭态，拒绝新的 `Bootstrap`、`Read`、`Open` 与 `Commit`。
2. **排空全部会话与在途操作**：并发关闭当前登记的全部 `Session`——每个 `Session.Close()` 会先等待 `Builder` 构造结束，再执行其返回的 controller closer，随后等待全部在途操作 `operations.Wait()` 归零。
3. **关闭失败保占用、保锁**：若任一 controller closer 返回失败或发生 panic，`Session.Close()` 记录 `worldtbsstate.ErrCloseIncomplete`，**保留 `occupied` 与 `sessions` 占用而不释放**，同时 `CloseIngress` 返回包装 `app.ErrDrainIncomplete` 的错误。App 识别 `app.ErrDrainIncomplete` 后将本次停机判定为不完整，**保留 Nest、DataEngine 与单实例锁**，防止残留后台回调访问已销毁依赖或引发脑裂（详见 [App 与生命周期](../core/app-lifecycle.md#51-统一关闭外部输入ingresscloser)）。
4. **排空后方能重开**：只有旧会话成功排空并释放 `occupied` 占用后，才允许对同一 owner 重新调用 `Open` 开战。

## 下游消费与运行测试

### 外部战报与幂等键

- 原生引擎回执：下游战报或奖励系统应以 **`(Plan.ID, UnitID, Phase, Line, FactKind)`**（在 `SkillCombatV2` 下补充 `Stage`、`Effect`、`Hop`、`Cause`）作为稳定幂等键消费已提交事实；引擎不直接发奖，也不保证下游至多一次投递。
- `skillbattle` 业务提交：以 `OwnerCommit.Key()` 即 **`(BattleID, Round, UnitID)`** 标识单 owner 单轮业务投影（`PlanID` 仅为调用方标签）。

### 运行测试

```sh
# 核心引擎及 skillcast / skillbattle 子包全量单测
GOWORK=off go test -count=1 ./gameplay/worldtbs/...

# 竞态检测（-race 构建会自动跳过堆分配预算门禁测试）
GOWORK=off go test -race -count=1 ./gameplay/worldtbs/...
```

核心参考测试文件包括：

- 并发因果与串行预言机：`scenarios_test.go`、`oracle_test.go`
- 生命周期、放弃与新局重定基线：`runtime_lifecycle_test.go`、`store_test.go`
- 数值战斗 v1 与效果系统 v2：`combat_pipeline_test.go`、`effects_resolve_test.go`、`effects_boundary_golden_test.go`、`effects_v1_compat_test.go`
- 双构图指纹与攻城直交：`scheduler_graph_test.go`、`siege_direct_test.go`
- 技能控制与战役契约（含内存候选边界对照）：`skillcast/controller_test.go`、`skillcast/candidate_test.go`、`skillbattle/runtime_contract_test.go`、`skillbattle/candidate_oracle_test.go`

安装了模块的工程可通过 `roost module verify worldtbs`（及 `worldtbs_owner`）执行模块校验；隔离 Mongo 与文件 WAL 真实持久化验证见 [worldtbs_owner 模块说明](../../modules/worldtbs_owner/README.md)。

## 限制

- `MemoryStore` 与 `Campaign` 不提供跨重启恢复；未准入的 `Agenda` 与常驻 `Front` 同样仅驻留内存。动态造兵、地形射程校验、在线规则迁移与历史战报归档均由业务宿主承担。
- 战斗相关数值、战线、阵营、路由、逻辑时间与 `CombatSeed` 均须由服务端权威生成与校验，严禁从客户端直接透传。
- `worldtbs_owner` 仅覆盖单进程本地 `sid` 归属的持久单位，不提供跨多 owner 的分布式原子事务。
- 仅安装 `cellworld + turn` 而未定义公开 Player 同步字段的工程，其原有 CellWorld 测试会引用不存在的 `db.PlayerDaoSyncFields`，加装 `worldtbs` 不会生成该字段。
