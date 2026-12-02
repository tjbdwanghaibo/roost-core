# WorldTBS：大世界的区域并行回合战斗

`gameplay/worldtbs` 是一个服务端回合战斗引擎，用来结算大地图上同时发生的多场交战。区域只决定谁能写某支部队，战线决定谁和谁交战，地图上的区界不影响胜负。宿主想让野战、拦截和攻城按逻辑回合并行结算，又不想给每个区建一套定时器时，读这篇。

WorldTBS 只做战斗结算。它不启动地图，不依赖 `ai` 或 `level`。它和 `cellworld`、房间 `turn`、双人 `combat` 是各自独立的能力。

最快的接入方式是装模块：

```sh
roost module add worldtbs
```

它会在工程里加一个[小型战役宿主](../../modules/worldtbs/README.md)。如果你有自己的地图和时钟，也可以直接导入 Go 包，用法见下一节。

## 最短用法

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

部队 11 出手 `min(20, 7) = 7` 点伤害。部队 22 先用 3 点盾挡掉一部分，剩下 4 点扣兵力，从 16 降到 12。

完整的例子见[一场可重复的三回合野战与攻城](WORLD-TBS-FIELD-REPLAY.md)，里面有完整 JSON 战报和 CLI。性能数据见[性能文档](../performance/WORLD-TBS.md)，包括两种构图的配对对照、每轮的垃圾与 GC 相位，以及目标机验收需要的输入。

## 引擎配置

`NewEngine(cfg Config, store SnapshotStore)` 的参数：

| 字段 | 取值 | 说明 |
| --- | --- | --- |
| `ZoneWorkers` | 1–1024 | 战区 worker 数。源区和目标区的工作都由它们执行。 |
| `ComputeWorkers` | 1–1024 | 计算 worker 数，同一引擎内共享的有界池。 |
| `MaxActive` | 1–8192 | 引擎同时推进的清单数。满了直接拒绝，返回 `ErrMaxActive`。 |
| `MaxAttempts` | 1–1024 | 每个计算任务最多算几次，第一次也算在内。出错后用同一份快照重算。 |
| `Compute` | 默认 `DefaultCompute` | 伤害公式，见“自定义伤害公式”。 |
| `RuleID` | 默认 `DefaultRuleID`（`worldtbs.v1`） | 规则版本。自定义 `Compute` 时必填。 |
| `DirectSiegeCommit` | 默认 `false` | 可选的攻城构图，见“直接提交攻城相”。 |

## 一个回合里谁做什么

| 角色 | 读什么 | 做什么 |
| --- | --- | --- |
| 调度 | 宿主提交的活动名单、到期的逻辑时刻、每个阶段期待的线 ID。`Agenda` 用小顶堆看队首。`Engine` 只为封盘的名单建依赖，不扫全图。 | 宣布封盘，派发就绪的工作。宿主已有调度循环时直接调 `Dispatch`。没有的话用 `NewClockWorker` 单独起一个调度 goroutine，它只接收可信的逻辑时钟脉冲，不等战果。不会给每个区建 ticker。 |
| 源区 worker | 两端冻结的前阶段快照、攻击者整回合的行动槽、目标身份和阶段。 | 源区派单。一个槽只能给一个目标，跨阶段也只能花一次。源区不能直接改别人的兵力。 |
| 计算 worker | 不可变的 `Task{Key,Source,Target}`。 | 返回 `Hit`。不读活动 DAO，不发战报，不发奖。回调必须确定、没有外部副作用，并且响应取消。 |
| 目标区 worker | 本阶段所有已登记来袭的完成结果。 | 按稳定的线 ID 归并，同一个目标共用一份盾。按规则选出至多一次反击，回到原攻击方那里权威结算。一支部队最后的状态、事实和移交回执一起提交。 |

源区和目标区是同一组战区 worker 的两种工作，部署上是一个服务。多个逻辑战区可以落到同一个串行执行通道。通道里没有就绪任务就让出 CPU。持有某个战区的执行权时，不会去等另一个区完成。

计算 worker 的数量由配置单独决定，和战线数、城市数无关。

## 交战的先后顺序

### 有依赖的线先后结算

举个例子：A 区部队拦截 B 区的攻城者，B 又在攻打 C 区城门。A→B 必须先结算，B 才能用拦截后剩下的兵力发动 B→C。B 如果在拦截中阵亡，就没有后续出手。

和这两条线无关的 D→E 不用等城门结算。

两个 worker 同时在算打同一座城的攻击时，各自只产生提议。城门那边权威地归并一次，不会各自判胜。

### 互相影响的线要放进同一份名单

两份相互独立的清单如果都要写同一个单位，后提交的会被拒绝。引擎不会在同一回合里用两份旧快照各扣一次。

互相影响的线必须由宿主登记进同一份名单。运行时不会根据 AOI 或地图相邻关系去猜谁参战。

### 三个阶段

原生一轮固定有三个有序阶段：

| 阶段 | 含义 |
| --- | --- |
| `Intercept` | 拦截 |
| `Clash` | 交锋 |
| `Siege` | 攻城 |

每条线选择自己所在的阶段。**同一阶段内的线都读这个阶段开始时的状态**，所以互殴的双方可能同时阵亡。没有因果依赖的目标不用等全图的阶段屏障。

一条线的主击确定后，先由目标挑选反击，再在本阶段汇回原来源。反击不会再触发反击。

`Run.Wait` 是调用方等这一整份清单的接口，和全地图的推进无关。远区单位先完成交接，就可以参加下一轮，哪怕同一份名单里的热门城池还没提交。

## 伤害与反击规则

默认伤害是 `min(出手时的兵力, Power)`。先扣盾，再扣实际剩余的兵力。

按线 ID 升序决定消耗哪份盾、哪条线命中最后一点城防。城破后记录归属，HP 置为 0，不会自动重建一座新城。

存活的部队每回合只反击一次，目标是第一条满足条件的正伤害来袭线。

内核里没有兵种、技能或军团数值。

### 自定义伤害公式

`Config.Compute` 可以换成你自己的**纯伤害公式**。它只能算伤害，不能用来修改其他单位。

换了公式就必须声明 `RuleID`：

- 会改变结果的规则必须换一个新的 `RuleID`。
- 不同的规则不能用同一个 ID 冒充旧版。
- 回放必须用封盘时的那个实现。

## 提交一份清单

`Plan` 是一次封盘，只包含这一组活动单位，不是全服名单。

- 回合号来自可信的宿主。空闲单位可以跳过没有交互的回合，但回合号不能倒退。
- `Member{Zone,Epoch}` 必须和当前权威一致。
- `MoveTo` 在回合末和最终兵力一起更换区和代际。换区后，旧区不能再为这个单位另起一单。
- 同一个已接受的 ID 带着同样的内容重投，只会回放原来的结果。

示例里的 `Epoch` 是地图内战斗写权的版本号，不是分布式租约。

### 连续交战

模块生成的 `worldcampaign.Front` 保存活动部队和它们当前的目标，按宿主时钟封出下一轮。没有有效战线时不会唤醒。

更换目标、撤退、增援都由业务所有者接收。核心接收的是可信的派线。不要让客户端自报参战人、伤害或阵营。

### 按截止时刻封盘

用 `Agenda.Schedule(due, plan)` 登记一份带截止时刻的名单。封盘前可以用 `Inspect` 查看，再用 `Replace(expectedRevision, plan)` 整份替换参与者和战线。

修订号由整个 `Agenda` 统一发放，不会重复。用 `Withdraw` 撤回后再用同一个 ID 登记，新名单拿到的是新号，撤回前读到的修订号对它的 `Replace` 和 `Withdraw` 都只会得到 `ErrRevision`。同一笔 `Replace` 的重试（同一个旧修订号、同一份名单）返回当前修订号，不算冲突。

`Dispatch(ctx, engine, now, limit)` 会让所有 `due<=now` 的名单不再可改，然后分批提交，不等战果。迟到的增援由宿主明确安排到后续回合。判断依据是权威的接收截止时刻，和客户端时钟无关。

`DispatchResult.Err` 表示准入失败。这份名单会冻结并停放，需要你显式调用 `Retry` 或 `Withdraw`。停放的名单不会挡住下一个活动区。

### 单独起一个调度 worker

```go
w, err := worldtbs.NewClockWorker(agenda, engine, queueCap, maxAdmissions)
pulse, err := w.Post(now)          // 非阻塞，队列满时返回 ErrClockBusy
receipts, err := pulse.Wait(ctx)   // 逐单的准入回执
```

`pulse.Wait(ctx)` 拿到的是每份名单的准入回执，不是战果。战果要再等各自的 `Run`。

一次限量没投完，可以用同一个 `now` 再提交一次。取消等待不会撤销已经接受的时钟脉冲。

关闭顺序：

1. `w.Close()`：先排完已接受的脉冲。
2. `engine.Close()`
3. `store.Close()`：用文件账本时才有这一步。

### 容量、超时和重试

- `MaxActive` 满了会直接拒绝，返回 `ErrMaxActive`，不会无限排队。
- 等待超时不会取消已经受理的一轮。
- 计算出错只会用同一份快照重算，总共最多算 `MaxAttempts` 次，不会把超时当作零伤害。
- 中断后可能只有部分单位已经发布。`Wait` 报错时，已发布的部分不会回滚。
- 重试时用原计划和相同规则。不要换个 ID 再结算一遍。

## 直接提交攻城相

`Config.DirectSiegeCommit` 默认关闭。

打开后，Siege 相出击方的提交直接等待前一相的端点和它每条出线的目标城主击，跳过本相的两次归并。这两次归并在这里本来就不改状态：本相没有人打出击方，城市也不反击。

战果、回执顺序和恢复语义都和默认构图相同，可以在两次重启之间切换。单城 128 人的一轮少调度大约四成节点。

它在“城战结束后立刻发远区”时的取舍和本机数据见[性能文档](../performance/WORLD-TBS.md)。要不要打开，由宿主按自己的延迟预算决定。

## 账本与重启恢复

有两种账本：

| 账本 | 用途 |
| --- | --- |
| `MemoryStore` | 进程内运行。 |
| `OpenFileStore(专用本地目录, seeds)` | 参考用的持久账本，带单进程写锁。 |

账本先写封盘输入，再按单位写最后的战果。封盘时冻结的起始快照和权威代际，让部分发布之后仍然可以重算。

关服顺序是先 `engine.Close()`，再 `store.Close()`。`MemoryStore` 没有 `Close`。

重开已有的账本：

1. 用 `nil` 种子打开。
2. 取 `PendingPlans()`。
3. 用原来的规则逐个 `Submit`。

已完成的名单可以用 `Results` 取回原始回执。它不会覆盖后来回合的状态。

## 对外战报与奖励

对外的战报或奖励，用**清单 ID + 单位 ID + 阶段 + 线 ID + 事实种类**作为稳定的业务键，从已提交的事实里消费。

引擎不会自动给 Player 发奖，也不保证下游只收到一次。有资产效果的消费者要在自己的权威事务里去重。

## 运行测试

```sh
go test -count=1 ./gameplay/worldtbs
```

加 `-race` 时会少跑分配预算测试，它不在竞态构建里运行。

想看具体场景，可以读这些测试：

- [真实并发、阶段因果和移交](../../gameplay/worldtbs/scenarios_test.go)
- [强制中断子进程后从文件恢复](../../gameplay/worldtbs/restart_scenario_test.go)
- [独立串行参考结算](../../gameplay/worldtbs/oracle_test.go)
- [两种构图的图依赖与指纹](../../gameplay/worldtbs/scheduler_graph_test.go)
- [部分回执重放](../../gameplay/worldtbs/siege_direct_test.go)

装了模块的工程用 `roost module verify worldtbs` 验证。

## 限制

- 文件账本没有跨机仲裁，也没有跨目标的原子事务。测试覆盖的是单机上进程被强制中断后的恢复，跨机、断电和生产持久层都不在覆盖范围内。
- 文件账本会同步写记录，不适合用来承载热门城池的生产吞吐。
- 账本历史有明确的容量上限，满了会拒绝写入（`ErrStoreFull`），不会自动驱逐唯一回执。
- 尚未准入的 `Agenda` 只在内存里。要恢复这部分，宿主需要重新提供原始的可信命令。
- 内存和文件账本的样例用初始种子提供世界单位。对象动态创建、地形和射程验证、在线规则迁移、持久命令接入和存档归档，都要由具体宿主负责。
- 在本机的轻量公式下，多 worker 没有带来普遍的吞吐提升。远区不必等城战结束，但这不等于延迟隔离。数据和重跑方式见[性能文档](../performance/WORLD-TBS.md)。
- 只装了 `cellworld + turn`、没有公开 Player 同步字段的工程，原有的 CellWorld 测试会引用不存在的 `db.PlayerDaoSyncFields`，不装 `worldtbs` 也编译不过。加装 `worldtbs` 不会生成这个字段，也修不好这个测试。
