# roost-core main 续审 · 2026-12-01

从上次审核的 `108ff00b8b19737d880c023ddd9435b4a92ccdb3` 到远端 main `cdc3420aa59274deddc82a952c4266e661b2b795` 共 60 个提交。最新发布标签 v1.62.0 指向 `63e7c2120174250f0e442fd809331b4c87ddc901`。标签后只有生成物最低 core 版本、对应工作流与 CHANGELOG 变化。本轮在 main 实测，下述三项对应源码在标签与 main 间逐路径比对相同。[提交清单](evidence/main-review-20261201/commits.log) · [复跑说明](evidence/main-review-20261201/README.md)

## RV-20261201-01 · P2 · 撤回后以相同 ID 重排，旧请求能修改或撤掉新名单

WorldTBS 的宿主读取名单修订号后，用它替换或撤回名单。若名单尚未提交到引擎，宿主先撤回，再用相同 ID、相同轮次、不同截止时间和成员重排，`Schedule` 会把修订号重置为 1。旧名单和新名单此时都能匹配同一个修订号。迟到的操作返回成功，结果直接影响这轮的实际结算。[排期分配修订号](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/gameplay/worldtbs/agenda.go#L97) · [替换检查](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/gameplay/worldtbs/agenda.go#L136) · [撤回检查](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/gameplay/worldtbs/agenda.go#L216)

| 操作时序 | 使用旧修订号的结果 | 到期后实际结算 |
| --- | --- | --- |
| 同一名单从成员 1 正常改为成员 2，再提交按旧版本发起的修改 | 修订冲突 | 单位 2 |
| 撤回含成员 1 的名单，按原 ID 重排成员 2，迟到的修改要求换成成员 3 | 成功 | 单位 3 |
| 同样重排成员 2，迟到的撤回仍携带原修订号 | 成功 | 无名单派发 |

三组均走公开 Agenda、Dispatch、Engine、MemoryStore 和 Run.Wait。验收应确保后两组的旧请求不能生效且仍结算单位 2，并保留当前版本的合法编辑和同一笔编辑重试。[探针与逐组输出](evidence/main-review-20261201/agenda.log)

## RV-20261201-02 · P3 · Go 可发布的骨骼旋转偏移被查看器拒绝

多刚体角色的 `RotationOffset` 使用四元数，双方都允许模长平方偏离 1 至多 0.0001。普通的四分量输入 `[0.1, 0, 0, 0.995037675]` 以 float32 存储。Go 用 float64 累加平方得到约 1.000099975，通过正式 `Level.Content` 校验并发布。C# 查看器用 float 累加得到约 1.000100017，在 `BuildLevel` 调用的校验器中抛出 `Rig rotation offset`。同一关卡改用单位旋转，两端均接受；明显越界的输入在 Go 发布前即被拒绝。该问题限于容差边界附近的资产，未启动 Unity Player。[Go 校验](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/gameplay/physics/level.go#L211) · [C# 校验](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/client/physics-viewer/RigBinding.cs#L41) · [关卡加载入口](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/client/physics-viewer/LevelViewer.cs#L83) · [两端输出](evidence/main-review-20261201/rig.log)

## RV-20261201-03 · P3 · entitysync 超限通知测试依赖 20 ms 内完成多次 Flush

初次并行运行多个包时，`TestOverLimitRenotifiesWhileStillWaiting` 报出提前重复通知。测试把再次通知间隔设为 20 ms，然后在连续几次 Flush 后按调用次数断言。独立连跑原测试 30 次通过。在第一、第二次 Flush 之间仅给测试加入 40 ms 的调度停顿，三次均在同一断言失败，此时运行时已经满足再通知间隔。整个 entitysync 包随后独立连跑三次通过。断言来自既有提交 `5c2376c527`，本轮结果属于测试误报，未发现运行时提前通知的证据。用可控时钟分别验证到期前后即可独立于机器负载。[测试断言](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/framework/sync/entitysync/over_limit_test.go#L736) · [再次通知条件](https://github.com/tjbdwanghaibo/roost-core/blob/cdc3420aa59274deddc82a952c4266e661b2b795/framework/sync/entitysync/over_limit.go#L202) · [调度停顿对照](evidence/main-review-20261201/schedule-gap.log)

## 上轮问题与覆盖范围

- **RV-20261120-03，原场景已修。** 独立 Gate 有第二条已认证未进图连接时，进图连接关闭后，场景成员 0、Manager 会话已关闭、同步帧 0。最后一条连接关闭、嵌入 TCP 以及新连接已接替才收到旧关闭的对照均通过。仓库另有 v1.60.0 的实网记录，涉及仍然存活的旧连接在接替后继续收到帧，属于不同的时序，本轮未做实网复验。[本轮 Gate 输出](evidence/main-review-20261201/gate.log) · [既有实网记录](https://github.com/tjbdwanghaibo/roost-core/blob/50896601af2029f1eada928aa57afeb9e704fa28/docs/maintenance/evidence/oldsocket-frames-20261122/README.md)
- **RV-20261121-01，原场景已修。** block、crosslist、kdtree 三种索引的单区与双区共 48 步断言全部通过，已可见目标跨区从距离 6 到 9 保持可见，越过离开半径后才发 Leave。[逐步输出](evidence/main-review-20261201/aoi.log)
- **增量核查。** 按 60 项提交清单梳理变更，对 WorldTBS、物理复制及查看器、DAO 声明伴生与同步 schema、实体及订阅策略、区域视图、决策策略做了定向验证。WorldTBS 回放与示例、Go 物理与 physicsroom 默认构建、区域与决策包、DAO 生成与声明伴生定向用例、.NET 查看器测试均通过。[包运行结果](evidence/main-review-20261201/packages.log) · [生成器](evidence/main-review-20261201/codegen.log) · [查看器](evidence/main-review-20261201/viewer-tests.log)
- **未验范围。** 本轮未逐文件审完全部差异，未跑全仓 CI、所有生成玩法、原生 PhysX、Unity 场景、真实多进程 Gate 或外部存储集成与容量压测。当前无代码图谱工具，位置与版本按固定 Git 检出的源码核对。
