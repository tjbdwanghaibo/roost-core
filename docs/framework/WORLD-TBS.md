# WorldTBS：大世界的区域并行回合战斗

`gameplay/worldtbs` 是独立服务端能力。地图区界不决定胜负；区域指定谁能写部队，战线指定谁与谁交战。它不启动地图、不替换 `cellworld`、不依赖 `ai` 或 `level`，也不是房间 `turn` 或双人 `combat` 的另一种模式。`roost module add worldtbs` 可安装 [小型战役宿主](../../modules/worldtbs/README.md)。使用自己的地图/时钟时也可以直接导入 Go 包。

**实例与测量：**[一场可重复的三回合野战与攻城](WORLD-TBS-FIELD-REPLAY.md)（附完整 JSON 战报和 CLI）；[性能现行结论与本机数据](../performance/WORLD-TBS.md)（两种构图的配对对照、每轮垃圾与 GC 相位、目标机验收需要的输入）。

## 一个回合由谁做什么

| 角色 | 读什么 | 写什么／不做什么 |
| --- | --- | --- |
| 调度 | 宿主提交的**活动**名单、到期逻辑时刻和每个阶段期待的线 ID。`Agenda` 用小顶堆看队首；`Engine` 为封盘的名单建依赖，不扫全图。 | 宣布封盘、派发就绪工作。宿主已有调度循环可直接调 `Dispatch`；否则用 `NewClockWorker` 单独启动一个调度 goroutine，只收可信逻辑时钟脉冲、不等战果。不给每个区建 ticker。 |
| 源区 worker | 已冻结的两端前阶段快照、攻击者整回合的行动槽、目标身份和阶段 | 源区派单。一个槽不能给多个目标、不能跨阶段重复花。源区不能直接改别人兵力。 |
| 计算 worker | 不可变的 `Task{Key,Source,Target}`。用同一引擎共享的有界池处理战线。 | 返回 `Hit`；不读活动 DAO，不发战报，不发奖。回调须确定、无外部副作用，并响应取消。 |
| 目标区 worker | 本阶段所有已登记来袭的完成结果 | 按稳定的线 ID 归并，同一个目标共用一份盾；按规则选出至多一次反击，回到原攻击方权威结算。一个部队最后的状态、事实和移交回执一起提交。 |

源区/目标区是同一组战区 worker 的两种工作，不是两个部署服务。多个逻辑战区能落到一个串行执行通道；通道没有就绪任务就让出 CPU，不在持有战区执行权时等另一区完成。计算 worker 的数量由配置单独决定。不是每线一个 goroutine，也不是一座城独占一个计算线程。

## 哪些交互要相互等待

以 A 区部队拦截 B 区攻城者、B 又攻打 C 区城门为例：A→B 必须先结算，B 才能用拦截后的兵力发动 B→C；早先阵亡就没有后续出手。与这两条线无关的 D→E 不必等城门。两个 worker 都算同一座城的攻击时，只产生提议，城门权威一次归并，不能各自判胜。两份**相互独立**的清单若都要写同一单位，后来的会被拒绝，而非在同回合把两份旧快照都扣一次；互相影响的线须由宿主登记进同一份名单。运行时不从 AOI 或地图相邻关系猜谁参战。

原生一轮固定三个有序阶段：`Intercept`（拦截）、`Clash`（交锋）、`Siege`（攻城）。线选择所在阶段，**阶段内部读同一阶段起始状态**，互殴可能同时阵亡；没有因果依赖的目标不等全图阶段屏障。一条线的主击确定后，先由目标挑选反击，再在本阶段汇入原来源，反击不会递归触发反击。`Run.Wait` 是调用方等整份清单的接口，不是全地图的推进条件：先完成交接的远区单位可以参加下一轮，即使同名单热城尚未提交。

默认伤害是 `min(出手时的兵力, Power)`，先扣盾，再扣实际剩余兵力。按线 ID 升序确定消耗哪份盾、哪条线命中最后一点城防；城破后记录归属且 HP=0，不会自动重建一座新城。存活部队每回合只向首条满足条件的正伤害来袭线反击一次。`Config.Compute` 可换**纯伤害公式**，而非任意修改其它单位；它必须声明 `RuleID`。改变结果的规则必须换版本；回放必须用封盘时的实现。不同规则不能用同一个 ID 冒充旧版。内核不含兵种、技能或军团数值。

## 服务端接入

```go
store, err := worldtbs.NewMemoryStore([]worldtbs.Unit{
    {ID: 11, Zone: 1, Epoch: 1, Faction: 1, HP: 20, Power: 7, Actions: 1},
    {ID: 22, Zone: 2, Epoch: 1, Faction: 2, HP: 16, Shield: 3},
})
if err != nil { return err }
engine, err := worldtbs.NewEngine(worldtbs.Config{
    ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 8, MaxAttempts: 2,
}, store)
if err != nil { return err }
defer engine.Close()
run, err := engine.Submit(ctx, worldtbs.Plan{
    ID: "north-bridge-17", Round: 17,
    Members: []worldtbs.Member{{ID:11, Zone:1, Epoch:1}, {ID:22, Zone:2, Epoch:1}},
    Orders: []worldtbs.Order{{Line:81, Slot:1, Phase:worldtbs.Clash, Source:11, Target:22}},
})
if err != nil { return err }
rows, err := run.Wait(ctx) // 目标结果：HP=12，Shield=0；2 个单位均已结清第 17 回合。
if err != nil { return err }
_ = rows // 按 Unit.ID 稳定排序，含每个目标本回合的有序事实。
```

`Plan` 是一次封盘，不是全服名单。回合号来自可信宿主；空闲单位允许跳过没有交互的回合，不允许倒退。`Member{Zone,Epoch}` 必须匹配当前权威；`MoveTo` 在**回合末**与最终兵力一起更换区和代际。旧区不能另起一单；同一已接受 ID 及同内容的重投只回放原结果。示例里的 `Epoch` 是地图内战斗写权的版本，并非分布式租约。

- **连续交战：**生成模块 `worldcampaign.Front` 保存活动部队及当前目标，按宿主时钟封出下一轮；没有有效战线就不唤醒。更换目标、撤退、增援均由业务所有者接收。核心接收的是可信派线，不是给客户端自报参战人、伤害或阵营的接口。
- **有截止时刻：**`Agenda.Schedule(due,plan)` 后可用 `Inspect` + `Replace(expectedRevision,plan)` 整份替换尚未封盘的参与者/战线。`Dispatch(ctx,engine,now,limit)` 使所有 `due<=now` 的名单不再可改，分批提交而不等战果；迟到增援由宿主明确安排到后续回合。判据是权威接收截止，不是客户端时钟。`DispatchResult.Err` 为准入失败；该名单冻结并停放，显式 `Retry` 或 `Withdraw`，不挡住下一个活动区。尚未准入的 Agenda 在内存中；需要恢复这部分，宿主要重供原始可信命令。
- **显式调度 worker：**`w, err := NewClockWorker(agenda, engine, queueCap, maxAdmissions)`；`pulse, err := w.Post(now)` 非阻塞投递，满时返回 `ErrClockBusy`。`pulse.Wait(ctx)` 领到的是逐单准入回执，不是战果；再等各自的 `Run`。一次限量未投完可重复提交同一 `now`，取消等待不撤销已接受的时钟脉冲。关闭顺序为 `w.Close()`（排完已接受脉冲）、`engine.Close()`、`store.Close()`。
- **可选构图：**`Config.DirectSiegeCommit` 默认关闭。打开后，Siege 相出击方的提交直接等待前相端点和它每条出线的目标城主击，不再经过本相的两次归并（本相没有人打它，城市不反击，两次归并都不改状态）。战果、回执顺序和恢复语义与默认相同，可以在重启之间切换；单城 128 人的一轮少调度约四成节点。本机数据和它在「城战结束后立刻发远区」时的取舍见[性能文档](../performance/WORLD-TBS.md)，是否打开由宿主按自己的延迟预算决定。
- **队列与错误：**`MaxActive` 限制引擎同时推进的清单数；满时拒绝，不无限排队。超时等候不取消已受理的一轮。计算出错只用同一快照有限次重算，不把超时当零伤害。中断后可能只有部分单位已发布；`Wait` 报错不等于全图回滚。用原计划和相同规则重试，不改 ID 再结一遍。

## 账本、回放和奖励边界

`MemoryStore` 用于进程内运行；`OpenFileStore(专用本地目录,seeds)` 是带单进程写锁的参考持久账本。先写封盘输入，再按单位写最后的战果；封盘时冻结的起始快照和权威代际使得部分发布后仍可重算。关服先 `engine.Close()`，再 `store.Close()`；重开既有账本用 `nil` 种子，取 `PendingPlans()`，以原规则 `Submit`。已完成的名单可用 `Results` 取得原始回执，不会覆盖后来回合的状态。它没有跨机仲裁或跨目标原子事务。

对外战报或奖励应以**清单 ID + 单位 ID + 阶段 + 线 ID + 事实种类**作为稳定业务键，从已提交事实消费。v1 不自动给 Player 发奖、不承诺下游只收到一次；有资产效果的消费者须在自身权威事务里去重。文件账本会同步写记录，**不是用来证明热城吞吐的生产数据库**；历史有明确容量上限，满时拒绝，不自动驱逐唯一回执。内存/文件样例用初始种子提供世界单位；对象动态创建、地形/射程验证、在线规则迁移、持久命令接入和存档归档由具体宿主负责。

## 本版验收记录

- 核心 `go test -count=1 ./gameplay/worldtbs`：49 个顶层测试、无跳过；带 `-race` 时为 48 个（分配预算测试不在竞态构建里跑）；另通过 `go vet`。独立串行参考计算对照 32 组固定输入与 1 / 4 个 worker 的逐单位状态，默认构图和 `DirectSiegeCommit` 各跑一遍；两种构图的冻结图各有指纹测试，默认图钉在引入开关之前的形状。观察到两场跨同一边界的独立野战及同一座城的两条战线能并发进入计算回调。文件恢复用例真的退出子进程，重开后与未中断结算一致；不是跨机、断电或生产持久层演练。
- 全新工程独装 `worldtbs` 的 4 项通过（引入开关后重跑过），build/vet/ID/生成一致性通过。已有 `cellworld + turn + wallet` 的工程增装后，`cellworld` 17、`room` 34、`turn` 25、`wallet` 17、`worldtbs` 4 共 97 项通过、无跳过，build/vet/ID/生成一致性通过；原文件除 `roost.yaml` 外字节不变，重装无变化。（联装这一条是引入开关之前的记录，开关不改生成模板。）
- 兼容性负对照：只装 `cellworld + turn`、没有公开 Player 同步字段的工程，原有 CellWorld 测试引用未生成的 `db.PlayerDaoSyncFields`，不装 `worldtbs` 也无法编译。加装 `worldtbs` 不会产生该字段，也不修复该旧测试；`wallet` 只是上述联装验收的一种现场配置，不是 WorldTBS 依赖。
- 本机轻量公式的多 worker 未显示普遍吞吐加速；远区不必等待城战结束，不等于延迟隔离。数据与重跑方式见[性能文档](../performance/WORLD-TBS.md)。

[真实并发、阶段因果和移交用例](../../gameplay/worldtbs/scenarios_test.go) · [强制中断子进程后从文件恢复](../../gameplay/worldtbs/restart_scenario_test.go) · [独立串行参考结算](../../gameplay/worldtbs/oracle_test.go) · [两种构图的图依赖与指纹](../../gameplay/worldtbs/scheduler_graph_test.go) · [部分回执重放](../../gameplay/worldtbs/siege_direct_test.go)
