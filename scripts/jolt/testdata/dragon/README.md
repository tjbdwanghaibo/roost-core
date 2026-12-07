# 五人龙巢验证资产

模型和原装 `TailSweep` 动作来自 Daniel Gruginski（algumacoisaqq）的 [Fantasy Creatures: 26 rigged and animated](https://algumacoisaqq.itch.io/fantasy-creatures-wolf-giant-rat-spider-wasp-centipede)，以 [CC0 1.0](https://creativecommons.org/publicdomain/zero/1.0/) 发布。原作者的声明与完整许可证分别见 `SOURCE-LICENSE.txt`、`CC0-1.0.txt`。美术不属于 Jolt 或 Roost 代码许可证的授权范围。`dragon-review.jpg` 是这条龙在不同动作下的检查图，并非 Unity 联机截图。

## 不修改美术源文件的验收输入

- `Dragon.glb`：Godot 发行包中的原始模型（身体和独立翼膜网格，102 个蒙皮关节，30,908 三角面，14 段动作）。SHA-256：`f991fc94b27d393af4acd30b63497bda305994e700ce429183a4151101eab19b`。原包的红龙颜色使用独立材质和贴图；GLB 单文件不是完整的渲染材质包。
- `extract.glb.json`：工程侧映射。选择 `TailSweep`、60 Hz、12 个骨骼球体及生效窗 `[0.55,1.25)` 秒。半径、部位选择和生效窗是验证玩法配置，不是自动推断的美术属性。保留原根运动；右手 Y-up、米。
- `encounter.json`：120 Hz 独立 Jolt 双场的相同初态。尾链连接七个部位，根为运动学体，后六节为受限施力的动态体。五个玩家探针的初始位置在两场不变；唯一的环境差异是一根静态方柱。`protectedPlayer=1` 是实验前选定的柱后目标。不把探针当作五个网络连接。

## 作者原装 FBX 工作流（Unity）

`Dragon.fbx` 是作者的蒙皮基模；`Dragon@TailSweep.fbx` 是绑定同名骨架的独立动作文件，不含蒙皮网格。两者均未经重新导出。动画栈在该 FBX 内实际名为 `Dragon`，不要凭文件名把映射写成 `TailSweep`。`extract.fbx.json` 记录了真实栈名，`TailSweep.battle.json` 是从动作 FBX 直接生成的可运行包。动作文件 SHA-256：`e83d0ffb6d94b58e9dcb98726109ba6eef963fddc3766a69293308642e27168c`。基模 SHA-256：`ff428cc1865540c5ef8f6947b881f345d041f57d8181cda75da94906a54482dd`。不要把动作文件哈希误作网格、贴图或 sidecar 的哈希。

`red/` 是原作者红龙配色与法线的预览贴图，身体缩至 2048×2048、翼膜缩至 1024×1024；源贴图为 4096×4096。颜色图 alpha 表示光滑度而非透明度。服务端不读取这些纹理、FBX 或动画控制器。

用相同的 `encounter.json` 可以交叉检查两种格式。已在 109 帧 × 12 个部位上比较同一 `TailSweep` 的 FBX / GLB 样本，球心最大差 0.000006 m 以内，两份包均通过下述双场对照。

## 从原始 GLB 复跑

从仓库根目录用 Bash 运行；需要 Go、C++、CMake、Git，以及离线提取机上的 Blender 5.2。运行时的 Go 服务不调用 Blender，不加载 GLB 或渲染贴图。

```bash
S=scripts/jolt/testdata/dragon
WORK=$(mktemp -d)
bash scripts/jolt/build-native.sh "$WORK/jolt"
source "$WORK/jolt/env.sh"
python3 tools/battleasset/cli.py list "$S/Dragon.glb"
python3 tools/battleasset/cli.py extract "$S/Dragon.glb" --map "$S/extract.glb.json" --out "$WORK/sweep.json"
go run -tags=jolt ./scripts/jolt/dragon-drill -clip "$WORK/sweep.json" -scene "$S/encounter.json" -trace "$WORK/trace.jsonl"
```

运行将生成结构化验收结果，失败退出码非零。参考读数（macOS arm64，Jolt v5.3.0）：空地 1、2、3 号各命中一次，柱场只命中 2、3 号。首次求解器接触发生在第 98 个物理步，第 100 步 `tail11` 在两场的球心相距约 0.479 m。跨平台只要求行为检查通过，不把这几个浮点数当逐位金标准。零重力用于隔离扫尾驱动与挡柱效应，此场景不是单房多核容量测试。
