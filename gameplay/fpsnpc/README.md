# fpsnpc：FPS 基准场景的固定脚本 NPC

`fpsnpc` 给 [fpsarena](../fpsarena/world.go) 的 NPC 对战场景生成普通玩家输入：移动轴、朝向和 `fire` / `bolt` / `use` 动作。它是**固定脚本的基准负载**，用来让 100 个 NPC 在同一场景里按可复现的节奏走动、交火，检验权威世界、导航和复制。它不是通用战术 AI：没有仇恨、掩护、协同、难度或随机性，换地图或换玩法不能直接套用。

## 它做什么，不做什么

- 只产出 `fpsarena.Input`。位置、碰撞、寻路、命中和伤害都由世界决定；`Brain` 不改世界，也不读世界之外的状态。
- 不持有世界、时钟、网络连接或随机数，不分配 `Input.Seq`，不做身份认证。调用方负责这些。
- 只认 `fpsarena` 固定名单里的 NPC 席位 3..102。每个席位每 6 个模拟步决策一次，三组错开；其他步和其他席位返回 `false`，表示这一步不提交。
- 选目标只看名单和距离（18 m 内），不判断视线；墙是否挡住由世界的 Trace 决定。NPC 开火不带 `SeenTick`，不用命中回看。

## Profile

| `Brain.Profile` | 场景 | 行为 |
| --- | --- | --- |
| `""` 或 `"standard"` | `Scenario{NPCBattle: true}` | 无状态游走，每秒两发，较少的 `bolt` |
| `"burst"` | 另加 `NPCComplex: true` | 沿场地固定巡逻路线移动，按周期集中开火 |
| `"sustain"` | 另加 `NPCComplex: true` | 同上，持续开火 |

`burst` / `sustain` 在 `NPCDynamic: true` 的场景里改用 `DynamicInput`：移动方向由世界的导航给出；席位 3、4 按固定日程开门、打穿可破坏的墙板，其余 NPC 照常巡逻交火。同一局不要交替调用 `Input` 和 `DynamicInput`，每局用一个新的 `Brain`。

## 用法

在串行推进世界的 owner 上，每个模拟步对所有 NPC 席位调用一次，`tick` 传**上一个已完成的步号**：

```go
world, err := fpsarena.NewWorld(fpsarena.Scenario{NPCBattle: true, TraversalCourse: true})
if err != nil { return err }
var brain fpsnpc.Brain // 零值即 standard
var seq [103]uint32
prev := world.Snapshot()
for {
    for id := uint64(3); id <= 102; id++ {
        in, ok := brain.Input(id, prev.Tick, world.NPCEntity)
        if !ok { continue }
        seq[id]++
        in.Seq = seq[id]
        if err := world.Submit(id, in); err != nil { return err }
    }
    prev, _ = world.StepWithShots()
}
```

`Input` 的第三个参数是 `Lookup`：返回该席位当前能看到的实体。owner 上直接用 `world.NPCEntity`；在客户端侧驱动时传本席最近一帧复制视图的查询。

## 谁在用

目前只有本包的测试：[field_test.go](field_test.go)、[patrol_field_test.go](patrol_field_test.go)、[dynamic_field_test.go](dynamic_field_test.go) 用真实的 60 Hz 世界跑完整场景并核对命中、移动和门墙状态。Gate 链路压测 `scripts/fpsgatebench` 另有一份按自己场景写的 NPC 逻辑（[owner_brain.go](../../scripts/fpsgatebench/owner_brain.go)），不依赖本包。
