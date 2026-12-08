# 离线骨骼 → 战斗球代理（v1）

输入是现有的可信美术 **GLB / 二进制 FBX** 和一份由玩法维护的 JSON 映射；不要求美术再次导出，不使用网格颜色、顶点名称或默认骨名推断部位。运行时只读取小型战斗包，不需要 Blender、模型网格或贴图。本工具不生成或修改美术资源。

## 使用

本机安装 Python 3.9+ 和 **Blender 5.2.x**（实测 5.2.1，使用随 Blender 安装的 glTF/FBX 导入器）。不需要联网或 pip。让 `blender` 在 PATH 中，或设置 `BLENDER_BIN` 为本机可执行文件；也可在子命令**之前**传 `--blender <可执行文件>`；两处都可以写相对路径，按运行命令时所在的目录解析。从仓库根目录运行：

```sh
python3 tools/battleasset/cli.py list art/rig.glb
python3 tools/battleasset/cli.py extract art/rig.glb --map attack.map.json --out attack.battle.json
# FBX 同样先 list，映射使用该文件列出的名字
python3 tools/battleasset/cli.py list art/rig.fbx
python3 tools/battleasset/cli.py extract art/rig.fbx --map attack-fbx.map.json --out attack-fbx.battle.json
```

`list` 的 stdout 是纯 JSON，包含 `sourceSHA256`、`armatures[].{name,bones,skinnedMeshes}` 和 `clips[].{name,duration,rigBound,bindings}`。每个 bone 列出名字和 parent；每条绑定列出 **object / action / slot**。映射填的是 `clips[].name`，不是 action 或 slot 名。`rigBound:false` 表示动作只绑定到旁支对象，不能用作该骨架的战斗动作。**独立动作 FBX 不需要有 mesh**，也不需要指定基础模型：对 `Dragon@TailSweep.fbx` 这样的文件直接运行 `list/extract`。已实测一份原装文件列出 `DragonRig`、102 根骨、`skinnedMeshes:[]`、take `Dragon`；用该 take 和 `Tail14` 成功采样。不要从 `@` 后文件名猜 `clip`。`duration` 为秒。`extract` 仅接受**尚不存在**的输出 `.json`；错误写 stderr，退出非零。后台 factory startup、关闭文件自动执行；不打开或保存任何 `.blend`，临时基准和中间结果在退出时清除。

`attack.map.json` 示例（`Rig`、`Attack`、`Head` 替换为实际 `list` 结果，窗口也应落在实际片段时长内）：

```json
{
  "armature": "Rig",
  "clip": "Attack",
  "hz": 30,
  "active": [0.1, 0.4],
  "parts": [
    {"id": "head", "bone": "Head", "offset": [0, 0, 0], "radius": 0.15},
    {"id": "muzzle", "bone": "Head", "offset": [0, 0.12, 0], "radius": 0.08}
  ]
}
```

`id` 是稳定、唯一的玩法字符串，同一根骨可布多个球。`offset` 可省略，默认骨头部 `[0,0,0]`。它是**导入后的骨局部坐标**，+Y 沿骨长；不是世界米数：与该骨的局部几何同单位，再经骨、对象、祖先的完整旋转和缩放。某些 FBX 用骨架对象的缩放做厘米换算，此时不要把 1 个局部单位误当成世界 1 米。`radius` 则始终是**最终资产空间的米数**，即使有非均匀缩放，代理也保持指定半径的球，不拟合皮肤表面。

## 文件语义

输出正是 `{version,sourceSHA256,clip,hz,parts,frames,active}`；`version:1`，源哈希为原 FBX/GLB **全部字节**的 SHA-256 小写 hex（映射变化不会改变源哈希）。`parts[i]` 只含 `{id,bone,radius}`；`frames[j]` 为 `{t,poses}`，其中 `poses[i]` 为 `{p:[x,y,z],q:[x,y,z,w]}`，顺序严格对应映射。球心已含 offset，消费端不要再加一次。

- 原点是**导入场景原点**，不移到根骨、不把首帧归零。采样每一帧的整个父链；保留骨架对象和祖先的位移、旋转、缩放以及根运动。蒙皮网格的位置遵循导入器的绑定，不把一个独立 mesh 的 world matrix 再乘到每个关节上（那会重复移动骨架）；mesh 若是骨架祖先，其变换自然已在世界矩阵中。
- 设 `W = C × evaluated_armature.matrix_world × evaluated_pose_bone.matrix`，其中 `C` 把 Blender 世界 `(x,y,z)` 变为右手 Y-up `(x,z,-y)`。`p=W×offset` 是米制球心；`q` 将**导入后的骨局部轴**旋转到此资产空间，取 `W` 线性部分极分解的正交旋转，归一化并使相邻帧四元数同半球。完整非均匀尺度/剪切仍作用于球心。镜像或奇异骨轴无法只用四元数表示，报错。
- `t` 是相对该 **clip 起点**的秒数，不是源帧号。按 `hz` 从 `0` 采样，最后一帧明确取 clip 终点，末间隔可能短于 `1/hz`。GLB 取本动作所有通道的最早/最晚键；FBX 优先读 stack 的 LocalStart/LocalStop，否则取同一个 stack 所有绑定的键范围。`active` 是同一相对时钟的判断窗口，不裁掉窗口外的动作。
- `hz=1..240`，`parts=1..512`，`frames=2..100000`，首帧 `t=0` 且严格递增，`0<=active[0]<active[1]<=duration`；`0<radius<=10000` 米，球心每分量绝对值不超过 `1e6` 米，发布前按**实际写出字节**检查 `<=64 MiB`。离线构建另有 200 万个 pose 的保护上限。带正时长和绑定的常值动作完全保留；只有单一时刻、没有可用窗口的动作可以枚举，不能伪造第二帧导出。

## 动作和输入边界

通过 Blender 导入绑定；提取时另取无动画的导入基准，仅绑定选定 clip 的 action/slot。同名骨不作为 action 归属证据。GLB 用导入器的 stash track 识别同一片段上多个对象的绑定。FBX 按源 stack、唯一层、对象及完整动作名恢复非活动的绑定；发生命名冲突或目标归属不明时报错，不猜。使用 FCurve 和 Blender 依赖图按子帧求值，不只抄 action 的关键帧。GLB 的 LINEAR 旋转按已转轴四元数的最短弧 SLERP 求值，不把四个分量独立线性插值误当作球面插值。

支持一个骨架、多个动作、常值动作、动画对象祖先、可表示的局部 TRS；GLB 为单 scene、内嵌资源、非 sparse FLOAT 的 LINEAR/STEP 节点 TRS。FBX 单 stack 单层（可有多个 stack）、线性/烘焙关键帧，使用 Blender 的单位、轴和 pre/post 旋转导入。FBX 曲线还原以 Blender 5.2 导入器的行为为准，并非 FBX SDK 或任意 DCC 的曲线求解器。

不支持：多个骨架、FBX 层混合、GLB CUBICSPLINE / morph / animation pointer、外部 GLB buffer、未能识别的动作绑定、坏或非有限数据。所列不支持的动画不会静默当成静止轨。它是**关节球代理**，不是逐顶点蒙皮碰撞，不输出网格、约束或动画层。只用于可信本地资产，不作为不可信文件上传服务。

## 复跑验证

从仓库根目录，安装上述 Blender 和仓库使用的本地 Go 工具链（Go 仅用于回归中调用实际 `gameplay/battleasset.Load`，不是提取依赖）：

```sh
python3 -B tools/battleasset/tests/test_cli.py
# 只跑门限，无需 Blender / Go
python3 -B tools/battleasset/tests/test_cli.py ContractTests
# 单独用当前 Go 读一个已导出的包
go run ./tools/battleasset/tests/testdata/checkload.go attack.battle.json
```

回归现场构造带逆绑定矩阵的两骨 GLB，另由 Blender 生成带蒙皮的厘米制 FBX；两者均走上面的实际 CLI。以独立数值对照检查子帧、旋转、父链、非恒等对象变换、偏移、顺序、尾帧及静止动作，且把导出的包交给 Go Load。还覆盖多 stack、源文件/映射未改、多层 FBX / 多骨架 GLB 和非法映射拒绝、v1 的数量/坐标/文件大小上下界。所有夹具、Go 测试读取器、测试包都在临时目录，用后清理。
