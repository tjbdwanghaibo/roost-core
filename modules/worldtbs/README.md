# worldtbs：指定一条活动战线，按逻辑回合派单

适用于单进程业务服务器上的持续野战：两支军队在不同区接敌，保留互攻命令；第二轮第三阵营增援，无需让原来的玩家再点一次攻击。安装后只有 `game/modules/worldcampaign` 的宿主与测试，不投放怪物或城市，不装协议、Player 状态、管理器、默认时钟或全图扫描。与 `cellworld`、`turn`、`combat` 无依赖，不改变它们的语义。

```sh
# 在含业务服务的生成工程根目录执行，CLI 与工程依赖都需使用带 worldtbs 的 core。
roost module add worldtbs
roost module verify worldtbs --json
go test -count=1 -v ./game/modules/worldcampaign -run '^TestWorldCampaign'
```

## 业务接线

1. **建战役**：将权威部队快照传给 `worldtbs.NewMemoryStore`，或用 `OpenFileStore(dir, seeds)` 创建本地文件账本；重开已有账本时用 `nil`，不要重新播种。`worldcampaign.New(cfg, store)` 显式创建宿主，同一账本复用一个宿主；停服先 `campaign.Close()` 再关闭文件账本。配置需明确填写 `ZoneWorkers`、`ComputeWorkers`、`MaxActive`、`MaxAttempts`。默认计算由 core 提供；定制 `Compute` 应为可信、可重放的纯函数，同时指定稳定 `RuleID`。`Seal` 会把该版本写入单据；规则输出变化就换版本，保留旧实现直到待恢复回合全部完成。
2. **下达常驻命令**：`front := worldcampaign.Front{11: 22, 22: 11}` 表示 11、22 互攻。键表示仍在场，值为当前目标（0 只在场不攻击）。增援 `front[33] = 22`，换目标 `front[11] = 44`，撤退 `front.Withdraw(22)`（同时取消指向 22 的旧攻击，重入也不复活）。业务负责鉴权、归属、距离、接敌与军令顺序；不要把此 map、战力、阵营、路由、逻辑时间或 Plan 暴露为客户端可写参数。一个活动集只留一份当前命令，所有者串行改令、封盘；目标撤退或任一端已阵亡，就不再生成旧线。
3. **逐轮推进**：可信时钟通知这条战线到期时，调用 `campaign.Seal(稳定单号, 逻辑轮次, front)`。宿主只从账本读取战线上单元的当前区、迁移代数（Epoch）、已结算轮次和存活状态。每个有效出手者仅派一条 `Clash` 野战线，伤害、反击、归并和提交均由 core 完成。无有效线返回 `nil, nil`，不派空单也不续排。其他情况下由业务决定下次唤醒；同样的 `front` 就能用于下一轮。**不要把封盘失败当作空战线停掉其他战役。**
4. **处理每张单**：明确封盘后可以直接 `campaign.Submit(ctx, *plan)`，或交给同一活动日程 `agenda.Schedule(due, *plan)`。外部时钟调用 `agenda.Dispatch(ctx, campaign.Engine, now, limit)`；不启动轮询协程。检查批次级错误，然后**逐个**处理结果：`result.Err != nil` 记录该单拒绝并继续；其他 `result.Run` 分别 `Wait`。旧路由拒单不能吞掉同批有效单的结果。业务应在自己设定的并发上限内消费回执，不在全图做统一等待；若提交前还需容灾，先在业务层保存封盘输入和持久时钟。
5. **失败与恢复**：等待超时不是撤销命令；计算或提交错误也不能当作零伤害成功。`store.Results(plan.ID)` 返回已经发布的单元回执和“整单完成”标记，`false` 不等于零发布。重开文件账本后，对 `PendingPlans()` 里的**原单**用匹配版本的 `campaign.Submit` 重新受理，不从最新位置/命令重新拼原单，也不要修改 `RuleID` 绕过拒绝。游戏奖励、通知等外部副作用要用稳定业务键单独做幂等。

### 生成工程可执行的四个场景

| 测试（均以 `TestWorldCampaign` 开头） | 检查的数据 |
| --- | --- |
| `StandingOrdersAndRelief` | 外部逻辑时刻 10/20（提前不派），两轮内同一对部队 HP 从 30/30 到 26/25、22/17。第二轮多出第三阵营造成的 3 点伤害回执。 |
| `WithdrawRetargetAndDeath` | 首轮 3 号阵亡；次轮 4 号撤退、1 号改令，剩 1→5 一条线。阵亡/撤退单位不再结算，5 号剩 8 HP；失去最后一条有效线后停排。 |
| `StaleRouteDoesNotHideResults` | 1 号真实迁区后 Epoch 从 1 到 2。同一逻辑时刻派 3 单，陈旧归属拒 1 单，其前后的 2 单分别留下 17 和 16 HP；旧轮次亦拒绝。 |
| `RecoverPartialFileLedger` | 在第一次真实文件提交后注入故障：1/2 回执仍可读。关闭并重开，拒绝错误规则版本，按原单重放至 2/2（17/15 HP）；再次重放不多扣血、不增事实。 |

本模块只示范**业务已经选出的一个小型活动集**，不自动发现、合并全图交战，也不跨服抢占或认领部队。`Front` 和尚未提交的日程只在内存；存储常驻命令、持久化受理前输入、调停重叠战线属于业务侧。文件账本是本地恢复参考，不是生产分布式数据库。这里的验收不含真实客户端连接、集群容灾或性能承诺。
