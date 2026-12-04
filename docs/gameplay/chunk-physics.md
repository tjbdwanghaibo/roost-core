# Chunk 同步与原生 PhysX

Roost 的服务端物理能力由三个核心包组成：`infra/physics/physx` 提供可选的原生 CPU PhysX 后端，`gameplay/physics` 以固定步长推进物理世界并将结果提交给 Nest，`framework/sync/chunksync` 将已提交状态按区域编码为基线与增量下发。

本文覆盖这三个基础包的原生构建、推进提交、同步契约与 Unity 数值对照；多人物理房间与 Gate 接入请阅读 [物理房间服务](../services/physics-room.md)。

## 快速启动（本地对照）

```sh
scripts/physics/build-native.sh
scripts/physics/run-viewer-server.sh -send-hz 20
```

第一条拉取并编译原生 PhysX 动态库；第二条启动仅监听 `127.0.0.1:19091` 的对照宿主。随后在 Unity 中打开对照工程的 `Assets/Scenes/PhysicsComparison.unity` 并运行。

## 模块分工

| 路径 | 职责 |
| --- | --- |
| `infra/physics/physx` | 可选的 CPU 原生 PhysX 后端（薄 C ABI，批量命令与快照，原生资源由原生层持有）。 |
| `gameplay/physics` | 单写入者固定步长循环、Nest 帧提交、内置场景与地形、SpatialFrame AOI 筛选与量化编码。 |
| `framework/sync/chunksync` | 按 Chunk 聚合的版本化基线与增量同步协议（独立于 EntitySync，不可交给 `SyncReceiver`）。 |
| `service/physicsroom`、`wiring/physicsroom` | 多人物理房间服务与装配，见 [物理房间服务](../services/physics-room.md)。 |
| `scripts/physics/comparison-host` | 原生 PhysX 与 Unity 的数值对照宿主（仅 loopback）。 |
| `client/physics-viewer` | Unity 对照与查看器源码，通过 `scripts/physics/create-viewer.sh` 生成独立工程。 |

## 构建原生 PhysX 库

### 前置依赖与编译

需要 CMake、Ninja、C/C++ 编译器、Python 3、Git、Go 与 CGO（当前脚本面向 macOS 与 Linux）：

```sh
scripts/physics/build-native.sh
```

脚本会拉取官方 PhysX 4.1.2（上游 4.1 分支固定提交，链接见 [NVIDIA PhysX 上游提交](https://github.com/NVIDIAGameWorks/PhysX/commit/a2c0428acab643e60618c681b501e86f7fd558cc)），应用三处不改变求解算法的现代编译器 / Apple Silicon 补丁（移除第三方旧代码 `-Werror`/`-Weverything`、arm64 Mac 架构与 deployment target 11.0 适配、`V4SplatElement` 模板常量分支修正），产出 `infra/physics/physx/lib/libroost_physx.dylib`（Linux 为 `.so`）并复制许可证至 `PhysX-LICENSE.md`。

| 环境变量 | 作用 | 默认值 |
| --- | --- | --- |
| `ROOST_PHYSICS_DEPS` | PhysX 源码与中间构建目录 | `artifacts/physics-deps` |
| `ROOST_BUILD_JOBS` | 并行编译线程数 | `4` |

如需使用隔离构建工具链：

```sh
PATH="$DEPS/build-tools/bin:$PATH" ROOST_PHYSICS_DEPS="$DEPS" scripts/physics/build-native.sh
```

### Go 侧启用与版本契约

- 默认编译不依赖 PhysX：`physx.New` 及 `World` 方法（`Close` 除外）返回 `ErrUnavailable`，`Version()` 返回 `"unavailable"`。
- 启用方式：构建或测试时加 `-tags physx`（要求 CGO 可用），并在运行期确保动态库可被加载。
- **版本强校验（不向后兼容）**：
  - **Native ABI**：`nativeABI = 4`（`rp_abi_version` 校验，不匹配时 `physx.New` 返回 `physx: native ABI mismatch; rebuild native library`）；`physx.Version()` 返回当前编译绑定的 PhysX 4.1.2 版本标识。
  - **房间帧头**：`roomMagic = "RP\x04"`（RP4 帧头 + 关节关系增量段 + RC2 姿态字段增量）。
  - **关卡格式**：`LevelVersion = 3`（Level schema 3）。

任一版本升级均需按“停服 → 重建原生库与 Go 程序 → 重新发布关卡 → 同步客户端 viewer 源码”整体切换。

## 物理世界 API 与线程约束

### 核心接口

| 签名 | 说明 |
| --- | --- |
| `New(gravity float32, workers int) (*World, error)` | 创建物理世界；`workers` 为原生 CPU 线程数（1～64，房间服务与对照宿主均为 1）。 |
| `(*World) Add(Body) error` | 添加刚体（每世界上限 16,384 个，ID 唯一且非零）。 |
| `(*World) Step(dt float32, commands []Command) ([]State, error)` | 推进单步，返回全部非静态刚体状态；`dt ∈ (0, 0.1]` 秒，`commands` 上限 16,384 条。 |
| `(*World) SetPose(id uint64, position Vec3, rotation Quat, velocity, angularVelocity Vec3) error` | 直接置位动态刚体（传送/重生，会唤醒休眠体）；仅可信业务调用，静态/运动学或未知 ID 返回 `ErrPoseTarget`。不自动处理关节。 |
| `(*World) AddJoint(Joint) error` / `RemoveJoint(uint64) error` | 添加/移除 `Distance`（有界弹簧绳）或 `Hinge`（绕局部 X 轴）关节，每世界上限 1,024 条。 |
| `(*World) Close()` | 释放原生资源，必须在所属执行器退出后调用。 |

### 刚体、命令与固定求解参数

坐标采用米制、Y 轴向上：

- **`Body`**：`Shape` 支持 `Box` / `Capsule` / `Sphere`；`Motion` 支持 `MotionDefault`（Box 静态、其余动态）、`Static`、`Dynamic`、`Kinematic`（新关卡建议显式指定）。位置坐标绝对值 ≤ 1e6；旋转零值表示单位四元数，非零值须为单位四元数；非静态刚体 `Mass > 0`。原生层已将 PhysX 胶囊的局部姿态由 X 轴旋至 Y 轴，与 Unity 朝向一致。
- **`Command`**：每拍同 ID 最多一条（不可作用于静态体）。动态体使用 `Acceleration` 与 `Jump`（原生层向下射线判定接地）；运动学刚体仅由可信关卡驱动通过 `Target` / `Position` / `Rotation` 控制。
- **`State`**：返回 `ID`、`Position`、`Rotation`、`Velocity`、`AngularVelocity`、`Sleeping`；输入确认序号、代际与传送计数由房间层补充，不进原生层。

原生层写死的固定求解参数（Unity 对照场景须保持一致）：

| 参数 | 固定值 |
| --- | --- |
| 静摩擦 / 动摩擦 / 弹性 | 0.6 / 0.6 / 0.1 |
| 线阻尼 / 角阻尼 | 0 / 0.05 |
| 最大角速度 / 最大脱离速度 / 休眠阈值 | 50 / 10 / 0.005 |
| 求解迭代（位置 / 速度） | 6 / 1 |
| CCD | 场景、非运动学动态刚体及非 trigger 接触对三处均开启 |
| 非运动学胶囊 | 锁三轴转动并设无限转动惯量（PhysX 零值表示），避免接触摩擦冲量偏小 |

### 线程规则

- 在 Nest `short` 或 `long` worker 上调用 `New`/`Add`/`Step`/`SetPose`/`AddJoint`/`RemoveJoint` 返回错误，调用 `Close` 直接 panic；`Step` 在 `io` worker 上调用同样返回错误。
- 单个 `World` 内部加锁串行，关闭与推进不交错；进程级 Foundation/PxPhysics 共享并受引用计数锁保护，多个 `World` 可并发推进。

## 固定步长推进与 Nest 提交

每个物理世界由唯一的物理执行 goroutine 通过 `physics.Run` 驱动：

```go
func Run(ctx context.Context, w *physx.World, config RunConfig, commit Commit) error
type Commit func(context.Context, Frame) error
```

- `RunConfig`：`Epoch`（非零，标识连接代际）、`Step`（固定步长，`(0, 100ms]`，默认 `physics.StepSeconds = 0.02s` 即 50Hz）、`Input(tick)` 与可选 `BeforeStep(tick)`（均在物理执行器上运行，不可直接改 Entity）。
- 每拍顺序执行 `BeforeStep → Input → Step → commit`。调度落后时不追赶积压（模拟时钟自然放慢，保持固定 `dt`）。
- **`StateDAO.Accept`**：在 Nest 实体 Guard 内且 `rollback=undo` 的 handler 中调用，逐项校验非零 `Epoch`/`Tick`、Tick 严格递增、ID 非零不重、数值有限、四元数模平方 ∈ `[0.5, 1.5]` 及事务上下文，然后复制瞬态物理帧并登记撤销。`StateDAO` 不落库。
- **不可回滚原则**：原生模拟状态不可回滚，若 Nest 拒绝提交，`Run` 立即停止而不会跳过该拍继续推进。只有 Nest 成功提交并释放 Guard 后，执行器才将不可变帧交给网络层。

## Chunk 同步协议与 AOI

### Cursor 与 Replica 契约

快照结构为 `chunksync.Snapshot{Epoch, Tick, Objects}`，每条对象携带 `ID`、`Chunk{X, Z}` 与 `Data`。发送端每条可靠连接持有一个不可值复制的 `Cursor`，串行执行三步：

1. `Plan(s)` 或 `PlanFields(s, layout)` 计算本次包（不推进游标）；
2. 整包写出 `Plan.Data`；
3. 写成功后调用 `Commit(plan)`（失败则关连接或重发同一 Plan）。

接收端通过 `Replica.Apply` 或 `Replica.ApplyFields` 整帧校验后原子替换副本。关键约束：

- 首包、Epoch 变更或字段布局变更时发送完整基线并清空旧表；增量含删除及按 Chunk 聚合的绝对对象值，无变化对象不重发；Tick 倒退返回 `ErrSequence`。
- 单包/单快照上限 `MaxPayload = 1 MiB`、对象上限 16,384、包头至少 36 字节，超限直接失败，不拆对象。
- 50Hz 求解、20Hz（或 50Hz 上限）采样发送时，每条连接取最新已提交快照与上次成功发出的状态做差，自动合并物理绝对状态；不可丢业务事件须走可靠业务通道。

| 格式 | API | 载荷构成 | 使用方 |
| --- | --- | --- | --- |
| RC1 | `Plan` / `Apply` | 70 B 无损小端对象（Chunk 局部 XZ + 绝对 Y 位置 12B、旋转 16B、线速度 12B、角速度 12B、休眠 1B、输入序号 8B、输入标志 1B、成员代际 8B） | 对照宿主（`physics.Snapshot`） |
| RC2 | `PlanFields` / `ApplyFields` | 按字段位图仅发变化字段；完整量化对象 34 B（位置 8B、旋转 7B、线速度 12B、角速度 6B、休眠 1B，25m Chunk、步长 0.01） | 物理房间（`physics.QuantizedSnapshot` + 24 B RP4 帧头 + 关节关系增量段） |

### SpatialFrame 距离 AOI

每次 Nest 提交后构建只读 `SpatialFrame`（`NewSpatialFrame` / `NewQuantizedSpatialFrame` / `NewQuantizedSpatialFrameWithRigs`），冻结快照与空间索引供所有连接共享：

- **筛选规则**：先按 XZ 平面 Block 粗筛，再按 XYZ 球形中心距离精筛（楼层高度计入距离）；进入阈值 `Radius`，退出滞回 `Radius + Margin`；观察者自身恒可见（不在帧中返回 `physics: missing observer`）。
- **物理房间默认参数**：**Block 10m / Radius 12m / Margin 2m**（`service/physicsroom` 强制 `Radius + Margin ≤ 100`；`gameplay/physics` 单次查询最多扫描 4,096 个 Block，且 `Radius + Margin ≤ 1000`）。
- Block 尺寸仅用于 AOI 索引，Chunk 尺寸（25m）仅用于协议分组，两者独立。使用 `VisibleInto` 可复用调用方切片与旧视野 map。网络不可见的刚体仍在原生世界中正常参与碰撞。

## 内置场景、地形与 Unity 数值对照

### 内置场景与确定性输入带

| 场景 | 内容 |
| --- | --- |
| `ComparisonScene()` | 50×50m 平地 + 4m 围墙（25m Chunk 共 4 块），20 胶囊（ID 1–20，半径 0.4m、总高 2m、质量 10，生于 12m 圆周）+ 中心大球（ID 21，半径 2m、质量 80）。 |
| `CrowdScene()` | 立体地形上 71 动态刚体：50 胶囊（ID 1–50）+ 20 玩家小球（ID 51–70，半径 0.5m、质量 5）+ 1 大球（ID 71）。 |

`Commands(tick)` 与 `CrowdCommands(tick)` 均为无随机数的四阶段确定性输入带（每 150 拍换向）。`CrowdScene` 静态几何单一来源为 `gameplay/physics/terrain.json`（全解析 Box，支持绕 Z 轴 `tilt_degrees` 倾斜，ID 从 1001 起），新建 Unity 工程时自动同步到 `Assets/Roost/Resources/PhysicsTerrain.json`；修改地形须两边同步更新。

### Unity 对照与批处理验收

需要 Unity 6000.3.12f1（可通过 `UNITY_EDITOR` 覆盖路径）：

```sh
# 1. 创建独立 Unity 对照工程（拒绝覆盖已有目录）
scripts/physics/create-viewer.sh /绝对路径/新Unity工程

# 2. 启动对照宿主（RS v2 包头，消息 ID 0x50485901，RC1 25m Chunk）
scripts/physics/run-viewer-server.sh -listen 127.0.0.1:19091 -send-hz 20

# 3. Unity 批处理连接验收（日志出现 ROOST_VIEWER_TCP_PHYSICS_PASS 即通过）
scripts/physics/verify-viewer.sh /绝对路径/Unity工程 20
scripts/physics/verify-viewer.sh /绝对路径/Unity工程 50

# 4. 单独测量对照宿主 CPU 与应用层出站字节（先编后测）
GOWORK=off go build -tags physx -o artifacts/physics-comparison-host ./scripts/physics/comparison-host
python3 scripts/physics/measure-server.py --server artifacts/physics-comparison-host --seconds 60 --hz 20 --output /tmp/physics-measure
```

查看器客户端细节见 [client/physics-viewer/README.md](../../client/physics-viewer/README.md)。多人物理房间（含多刚体 Rig、UGC 运动学机关与关卡流程）启动与压测请见 [物理房间服务](../services/physics-room.md)。

## 运行测试

构建原生库后，在仓库根目录执行：

```sh
go test -race -tags physx -count=2 ./infra/physics/physx ./framework/sync/chunksync ./gameplay/physics
go vet -tags physx ./infra/physics/physx ./framework/sync/chunksync ./gameplay/physics
```

## 限制

- **跨引擎数值漂移**：服务端原生 PhysX 4.1.2 与 Unity 内置物理集成不保证逐位一致。对照场景前约 88 拍同 Tick 误差在 0.01mm 以内，第 89 拍多刚体接触起差异逐步放大，正式联机应采用服务器权威状态同步而非纯输入帧同步。
- **能力边界**：不支持运行期删除刚体、公开 Raycast、碰撞业务回调或网格 cooking，场景须在建世界时一次加入；不包含跨机物理世界迁移或跨世界碰撞。
- **AOI 形态**：按刚体中心点球形距离判定，不做包围体表面判定、遮挡剔除、楼层隔离或最大可见数量硬截断，人群高度聚集时可能看到全部刚体。
- **平台支持**：原生构建脚本仅覆盖 macOS（含 arm64 补丁）与 Linux，不提供 Windows 构建配置；PhysX 4.1.2 上游版本较旧，需自行评估安全维护要求。
