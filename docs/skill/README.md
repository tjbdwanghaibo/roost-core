# 游戏技能专项手册

这个目录讲游戏里的技能，比如火球、治疗、召唤。代码在 `gameplay/skill` 包里，和 roost-core 用同一个 tag 发布。这里的 Skill 和给开发用的 AI 提示词无关。

想先看整体设计，读[技能、战斗与空间](../framework/guide/08-skill.md)。要写技能 DSL、接战斗属性或者做表现同步时，回到这里按需查。

## 最短上手

火球示例不依赖外部服务，在独立模块 `gameplay/skill/examples` 里：

```sh
cd gameplay/skill/examples
GOWORK=off go run ./fireball
```

## 按任务找文档

| 你要做的事 | 读哪篇 |
| --- | --- |
| 了解整体设计和边界 | [技能、战斗与空间](../framework/guide/08-skill.md) |
| 查实现、类型和回归测试入口 | [技能实现篇](../framework/impl/08-skill.md) |
| 写 DSL，做最小接入 | [稳定 Skill API 与最小接入](skill.md) |
| 理解施法和战斗语义 | [施法语义与战斗内容](skill-casting-and-combat.md) |
| 按实现细节深入学习 | [详细实现手册](skill-implementation-guide.md) |
| 给技能写测试 | [测试方法](skill-testing-guide.md) |
| 做表现和数据同步 | [表现与数据同步](visual-sync-production-guide.md) |

## 限制

- Runtime checkpoint 只接受当前格式版本 `RuntimeCheckpointVersion`。版本不符时恢复返回 `ErrCheckpointUnsupported`，旧格式的 checkpoint 不能直接恢复。
- Runtime 不在 Nest DAO 的回滚范围里。handler 失败时，Runtime 里已经发生的变化不会自动撤销。
- Spawn、Summon 和业务实体各有不同的拥有者。召唤出的单位，它的实体同步由业务负责。
- Host 必须如实声明自己有哪些能力。如果你包装了一层 Host，包装层也要把可选接口转发下去。
- 游戏的确定性和真实引擎上的验收由业务自己完成。
