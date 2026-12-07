# 龙尾：固定步双场对照宿主

从仓库根目录执行（Bash，已用 `scripts/jolt/build-native.sh` 构建 SDK）：

```sh
source /path/to/jolt-sdk/env.sh
go run -tags=jolt ./scripts/jolt/dragon-drill -clip path/to/v1.json -scene path/to/fixture.json -trace path/to/new-trace.jsonl
```

`-clip` 必须是离线导出的 `gameplay/battleasset` v1 包；没有默认动作/轨迹或 Go 物理替代实现。`-scene` 与动作分开编写。下面仅展示场景 JSON 的**格式和单位**，不是龙资源或验收数据；替换 ID、位置、半径、柱、频率和驱动常数后再用。

```json
{
  "version": 1,
  "tickHz": 120,
  "chain": ["root_part_id", "middle_part_id", "tip_part_id"],
  "players": [
    {"id": 1, "center": [3, 1, 0], "radius": 0.15},
    {"id": 2, "center": [0, 1, 3], "radius": 0.15},
    {"id": 3, "center": [5, 1, 0], "radius": 0.15},
    {"id": 4, "center": [6, 1, 0], "radius": 0.15},
    {"id": 5, "center": [7, 1, 0], "radius": 0.15}
  ],
  "protectedPlayer": 1,
  "pillar": {"center": [2, 1, 0], "halfExtents": [0.25, 1, 0.25]},
  "drive": {"massKg": 1.0, "kp": 180, "kd": 22, "maxForceN": 250}
}
```

- 必填字段如上；坐标为右手 Y-up、米，与导出动作同原点同尺度。`chain` 按尾根到尾尖列出至少 3 个不重复 part ID；球半径取自 clip 部件，不另设可作弊的打击半径。首个为 Kinematic，后续均为 Dynamic。相邻二体在第零帧两球心中点设世界空间点约束。场景中所有探针均须在柱外，初始尾链不可与柱重叠。
- `players` 恰好五人，ID 为不重复正整数，`protectedPlayer` 从中选择。这是每个 Manager 的五个固定成员/不施力的世界球探针，**不是五个客户端，也不是会挡住尾巴的角色刚体**。独立 Manager 使用相同 TickInterval、零重力、初态、质量、约束和驱动；有柱场仅多一个轴对齐静态 Box 和相应接触查询。柱不会被动画推走。
- 每个动态节共用质量 `massKg`（kg）；控制力 `kp*(目标初位置-本帧实测位置) + kd*(本步目标速度-上步实测速度)`，在质心施加。`kp` 单位 N/m，`kd` 单位 N·s/m，`maxForceN` 限制整个力矢量模长（N），不钳位/覆盖动态姿态。初速度按静止，后续速度由已发布的位置差除以步长。尾根逐步 MoveKinematic 到烘焙的球心和旋转。
- `tickHz` 为 4–1000 的整数；时钟使用 `TickInterval = time.Second / tickHz` 的实际整纳秒长度，报告同时给出传给原生 SDK 的 float32 秒数。固定物理步从不缩短。最后一步若跨过 clip 末尾，驱动的末目标取末样本，以完整物理步长计算速度；`Strike.Step` 仍用完整首尾实测弦段和真实步区间，有效窗 `[start,end)` 不会因末步被拉伸。球扫只取动态尾节，不取尾根或目标动画。它近似两个原生快照之间的弦，不是求解器子步曲线。
- stdout 为单个 JSON 报告，含是否通过、各项检查、源/数据包/场景 SHA-256、逐人命中、各场帧数、首次接触与相同 tick 同一接触尾节在两场的球心差。不合格、缺 SDK、文件错误或运行错误均为非零退出。报告中的源哈希是导出包声明的值；包哈希和场景哈希由输入字节重算。
- `-trace` 可选，写 JSON Lines（**新文件**，禁止覆盖已有文件）。首行是元数据；其后第零帧和每个完整 tick 各一行，包括目标球心、两场按 `chain` 排列的实际球心、动态节接触、两场该步命中。`-diagnostics` 另列两场每人的窗口内最近尾节、时刻与球面间隙，负数为相交；不改变驱动、验收条件或进程码。

## 如何判读报告

所有 `checks` 必须同时为真：两场各 `ceil(durationS/tickIntervalS)` 个物理步并保留第零帧；`protectedPlayer` 在无柱场命中恰一次、在柱场未中；至少一位其他人在柱场命中，每人在每场最多一次。无柱场该玩家首次命中的 tick（含）以前，须有某个**动态**尾节与柱的原生接触：同 tick 同尾节在无柱场球面侵入假想柱，实柱场的球面到柱间隙比它至少大 **0.001 m**。记录其中间隙改善最大者及两场实际球心；这个时间顺序避免用命中之后才出现的接触解释保护效果。柱间隙是按名义轴对齐盒计算的量尺，不是 Jolt 流形的穿透深度。报告另列动态尾节在所有物理步末相对烘焙目标球心的 RMS/峰值误差（米），方便区分动画跟随偏差和阻挡造成的偏移；该偏差不是命中依据。

调场顺序：先把柱和探针放到远处，运行 `-diagnostics -trace ...`（预期非零）取得无柱场活动窗中的实测轨迹；再将柱布置在目标轨迹途中、初始链外；重新采样，把受保护者放到该柱后的无柱场扫过区、另一人放到柱场仍能扫过的区。每次使用新的 trace 文件名。

## 宿主回归，不代替龙验收

```sh
go test -count=1 ./scripts/jolt/dragon-drill
source /path/to/jolt-sdk/env.sh
go test -tags=jolt -count=1 -v ./scripts/jolt/dragon-drill
```

负对照使用无动作的三球，恒力标定独立测量机械挡柱。另有 `TestShippedDragonTailAgainstPillar` 从[原版龙资产夹具](../testdata/dragon/README.md)加载独立 FBX 动作的真实烘焙包，核对动作文件哈希，验证五个探针在两场的结果；要同时检查从源 FBX 重新烘焙的流程，使用 `scripts/jolt/verify-dragon.sh`。
