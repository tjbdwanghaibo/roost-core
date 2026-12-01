# Chunk 同步与原生 PhysX

Roost 的服务器物理由三个包组成。`infra/physics/physx` 是可选的原生 PhysX 后端；`gameplay/physics` 用固定步长推进世界，把每一拍的结果交给 Nest 提交；`framework/sync/chunksync` 把已提交的状态按区域编码成基线和增量发给客户端。

这篇讲这三个包本身：怎么构建原生库，怎么推进世界和提交结果，同步协议有哪些契约，以及怎么用 Unity 对照原生 PhysX 的数值。要开多人物理房间、接 Gate，读[物理房间 service](PHYSICS-ROOM-SERVICE.md)，它就建在这三个包上。

## 最短路径

```sh
scripts/physics/build-native.sh
scripts/physics/run-viewer-server.sh -send-hz 20
```

第一条拉取并编译 PhysX。第二条构建并启动对照宿主，监听 `127.0.0.1:19091`。然后用 Unity 打开对照工程的 `Assets/Scenes/PhysicsComparison.unity` 并 Play。对照工程怎么创建，见“与 Unity 对照数值”。

## 包和工具

| 位置 | 作用 |
| --- | --- |
| `infra/physics/physx` | 可选的 CPU 原生后端。薄 C ABI，批量命令和快照，原生资源由原生层持有。不用物理的工程不需要它。 |
| `gameplay/physics` | 单世界执行权、固定步长、输入与结果交接，内置场景与地形，AOI 视图和量化编码。 |
| `framework/sync/chunksync` | 按区域聚合的版本化基线与增量。对象 ID 稳定，跨区更新原子应用，帧序显式，可靠连接断开后重建基线，不按任意字节拆对象。 |
| `service/physicsroom`、`wiring/physicsroom` | 正式的物理房间服务，见[物理房间 service](PHYSICS-ROOM-SERVICE.md)。 |
| `scripts/physics/comparison-host` | 原生 PhysX 与 Unity 的数值对照宿主，只监听 loopback，只 import core 包。 |
| `client/physics-viewer` | Unity 客户端源码。`scripts/physics/create-viewer.sh` 把它复制成一个独立工程。 |

Chunk 是一套独立的协议，和 EntitySync 没有关系。它的载荷不能交给 EntitySync 的 `SyncReceiver`。

## 构建原生库

### 准备

需要 CMake、Ninja、C/C++ 编译器、Python 3、Git、Go 和 CGO。

```sh
scripts/physics/build-native.sh
```

脚本做的事：

1. 克隆官方 PhysX 4.1.2（分支 4.1），并检查提交必须是 NVIDIA 上游的 [a2c0428acab643e60618c681b501e86f7fd558cc](https://github.com/NVIDIAGameWorks/PhysX/commit/a2c0428acab643e60618c681b501e86f7fd558cc)。这是第三方仓库的提交，不属于 Roost。
2. 给现代编译器和 Apple Silicon 打补丁，不改物理求解算法。
3. 编译出 `infra/physics/physx/lib/libroost_physx.dylib`（Linux 上是 `.so`），并把 NVIDIA 许可证复制到同目录的 `PhysX-LICENSE.md`。

依赖源码和编译产物不进 Git。

| 环境变量 | 作用 | 默认值 |
| --- | --- | --- |
| `ROOST_PHYSICS_DEPS` | 放 PhysX 源码和中间构建的目录 | 仓库根下的 `artifacts/physics-deps` |
| `ROOST_BUILD_JOBS` | 并行编译数 | `4` |

想用一套隔离的构建工具、又不改系统 Python，可以这样跑。`DEPS` 是放隔离依赖的目录，例如 `<工作区>/.physics-deps`：

```sh
PATH="$DEPS/build-tools/bin:$PATH" \
ROOST_PHYSICS_DEPS="$DEPS" \
scripts/physics/build-native.sh
```

### 补丁内容

选 4.1 是因为 5.4.2 和 5.1.2 的公开源码构建包里没有 Mac 平台的 CMake 文件。4.1 的补丁有三处：

- Mac 和 Linux 的 CMake 配置去掉第三方旧代码的 `-Werror` 和 `-Weverything`。其他 warning 照常保留。
- 在 arm64 Mac 上，把原来的 x86_64 构建改成 arm64，deployment target 改为 11.0。
- `V4SplatElement` 模板改走同一函数里已有的常量 lane 分支。新版 clang 会检查未选中分支的 lane 参数，不改会编译失败。

### 在 Go 里启用

- 默认构建不依赖 PhysX。这时 `physx.New` 和 `World` 的各个方法（`Close` 除外，它什么也不做）都返回 `ErrUnavailable`，`Version()` 返回 `"unavailable"`。
- 加 `-tags physx` 并且 CGO 可用，才会链接原生库。
- 运行时要能找到动态库：保留库文件，或者按部署方式配置动态库搜索路径。
- `physx.New` 会检查原生库的 ABI 版本（`rp_abi_version`），当前是 4。不一致时返回 `physx: native ABI mismatch; rebuild native library`。原生库和 Go 程序要一起重建，没有旧 ABI 的兼容层。
- `physx.Version()` 返回 `PhysX 4.1.2 / a2c0428acab643e60618c681b501e86f7fd558cc`。

## 创建世界并推进

### API

| 签名 | 说明 |
| --- | --- |
| `New(gravity float32, workers int) (*World, error)` | 创建世界。`workers` 是原生 CPU 线程数，取 1 到 64。物理房间服务和对照宿主都用 1。 |
| `(*World) Add(Body) error` | 加入刚体。每个世界最多 16384 个，ID 不能重复。 |
| `(*World) Step(dt float32, commands []Command) ([]State, error)` | 推进一步，返回全部非静态刚体的状态。`dt` 在 (0, 0.1] 秒内，`commands` 最多 16384 条。 |
| `(*World) SetPose(id uint64, position Vec3, rotation Quat, velocity, angularVelocity Vec3) error` | 把一个动态刚体直接放到指定位姿和速度，用于传送和重生。休眠体会被唤醒。只能由房间执行器或可信业务调用，不能来自玩家输入。它不处理关节，被关节连着的刚体由调用方决定拒绝还是先 `RemoveJoint`。 |
| `(*World) AddJoint(Joint) error` | 加入关节，`Distance`（有界弹簧绳）或 `Hinge`（绕锚点局部 X 轴）。每个世界最多 1024 个。 |
| `(*World) RemoveJoint(uint64) error` | 删除关节。 |
| `(*World) Close()` | 释放原生资源。必须在所属执行器结束之后调用。 |
| `Version() string` | 原生库版本。 |

| 错误 | 含义 |
| --- | --- |
| `ErrUnavailable` | 没有用 `-tags physx` 和 CGO 构建。 |
| `ErrClosed` | 世界已经 `Close`。 |
| `ErrPoseTarget` | `SetPose` 的目标是静态、运动学刚体或未知 ID。世界没有被改动。 |

### 刚体与命令

坐标单位是米，Y 轴向上。

| `Body` 字段 | 说明 |
| --- | --- |
| `ID` | 非零。不同世界可以复用同一个 ID。 |
| `Shape` | `Box`、`Capsule`、`Sphere`。 |
| `Motion` | `MotionDefault`、`Static`、`Dynamic`、`Kinematic`。`MotionDefault` 时 Box 为静态，其余为动态。新关卡建议显式指定。 |
| `Position` | 坐标绝对值不超过 1e6。 |
| `Rotation` | 四元数。零值表示单位旋转；非零值必须是单位四元数，否则拒绝。静态碰撞体也按这个姿态创建。 |
| `Dimensions` | Box 是三轴半尺寸；Capsule 是（半径，半高）；Sphere 是半径。 |
| `Mass` | 非静态刚体必须大于 0。 |

PhysX 的胶囊沿 X 轴。原生层把胶囊 shape 的局部姿态转到 Y 轴，所以 actor 的姿态和 Unity 一致。

`Command` 是一拍的输入：

| 字段 | 说明 |
| --- | --- |
| `ID` | 目标刚体。不能是静态刚体，同一拍里每个 ID 最多一条。 |
| `Acceleration` | 期望加速度。 |
| `Jump` | 跳跃请求。原生层用一次向下射线判定是否站在支撑物上。 |
| `Target`、`Position`、`Rotation` | 只用于运动学刚体，运动学刚体也必须用它们驱动。由可信的关卡驱动填写，不能来自玩家输入。 |

`State` 带回 `ID`、`Position`、`Rotation`、`Velocity`、`AngularVelocity`、`Sleeping`。`InputGeneration`、`InputSequence`、`InputActive`、`Teleports` 由物理房间填写，不进原生层。

### 刚体的固定参数

这些参数在原生层写死，不依赖 SDK 默认值。Unity 对照场景要用同样的值。

| 参数 | 值 |
| --- | --- |
| 材质静摩擦 / 动摩擦 / 弹性 | 0.6 / 0.6 / 0.1 |
| 线阻尼 / 角阻尼 | 0 / 0.05 |
| 最大角速度 | 50 |
| 最大脱离速度 | 10 |
| 休眠阈值 | 0.005 |
| 求解迭代（位置 / 速度） | 6 / 1 |
| CCD | 场景、非运动学动态刚体和非 trigger 接触对都开启 |
| 非运动学胶囊 | 锁住三轴转动，并设为无限转动惯量（PhysX 里用零值表示） |

胶囊只锁转动不够。接触求解仍会按有限转动惯量把一部分摩擦冲量分给随后被锁掉的角速度，切向冲量就会偏小。所以两者都要设。

CCD 也要三处一起开。默认 filter shader 只给接触对离散检测，原生层用自己的 shader 给非 trigger 接触对加上 CCD。

### 线程规则

- `New`、`Add`、`Step`、`SetPose`、`AddJoint`、`RemoveJoint` 在 Nest 的 short 或 long worker 上调用会返回错误。`Close` 在那里调用会 panic。
- `Step` 在 io worker 上调用也会返回错误。CPU 模拟不放进 io 池。
- 同一个 `World` 的操作在内部用锁串行，关闭和 `Step` 不会交错。
- 原生句柄不保留 Go 指针。
- 一个进程可以有多个世界。进程级的 Foundation/PxPhysics 是共享的，创建和释放在一把锁下串行，保护引用计数。各世界的模拟可以并发。

## 用固定步长推进并提交

物理世界只有一个写入者：物理执行 goroutine。它调用 `physics.Run`：

```go
func Run(ctx context.Context, w *physx.World, config RunConfig, commit Commit) error
type Commit func(context.Context, Frame) error
```

| `RunConfig` 字段 | 说明 |
| --- | --- |
| `Epoch` | 必须非零。用来区分连接代际。 |
| `Step` | 固定步长，取 (0, 100ms]。内置场景用 `physics.StepSeconds`（0.02 秒，即 50Hz）。 |
| `Input func(uint64) []physx.Command` | 每拍取输入。在物理执行器上运行，不能直接修改 Entity。 |
| `BeforeStep func(uint64) error` | 每拍推进前的可信机制维护。返回错误会停止运行。 |

`Run` 的行为：

- Tick 从 1 开始，每拍依次调用 `BeforeStep`、`Input`、`Step`、`commit`。
- `commit` 返回错误，`Run` 就返回，不会跳过这一拍继续推进。
- 宿主调度落后时不追赶积压。模拟时钟会放慢，Tick 和固定 dt 仍然一致。
- 等 Nest 提交发生在物理执行器上，业务 worker 不等 PhysX。

### 在 Nest 里接受一帧

`commit` 里用 `StateDAO.Accept` 接受这一帧。调用方在所属 Entity 的 Guard 内、`rollback=undo` 的 handler 里调用它。`Accept` 检查：

| 检查 | 失败时的错误 |
| --- | --- |
| `Epoch`、`Tick` 非零，状态数不超过 16384 | `physics: invalid frame` |
| 和上一帧同一个 Epoch，且 Tick 正好加 1 | `physics: out-of-order result` |
| ID 非零且不重复 | `physics: duplicate body` |
| 位置、旋转、速度、角速度都是有限数 | `physics: non-finite result` |
| 旋转四元数的模平方在 [0.5, 1.5] 内 | `physics: invalid rotation` |
| 当前在 Nest undo 事务里 | `physics: StateDAO requires Nest undo transaction` |

通过后它复制这帧的状态并登记回滚。`StateDAO` 只保存瞬态物理事实，不落库。`Snapshot()` 返回一份副本。`InitialFrame(epoch, bodies)` 生成刚体刚创建、还没推进时的基线。

Nest 成功提交、Guard 释放之后，执行器才把这帧交给网络。发布出去的结果不可变。

**原生模拟是不可回滚的外部状态。** Nest 拒绝提交时要停止这次运行，不能继续模拟，也不能当作已经回滚。

## Chunk 同步协议

### 发送和接收

快照是 `chunksync.Snapshot{Epoch, Tick, Objects}`，每个对象是 `Object{ID, Chunk, Data}`，`Chunk` 是区域坐标 `Key{X, Z}`。

发送方每条可靠连接一个 `Cursor`：

1. `Plan(s)` 或 `PlanFields(s, layout)` 算出这次要发的包。这一步不推进游标。
2. 把 `Plan.Data` 整包写出去。
3. 写成功后 `Commit(plan)`。

写失败就关闭连接，或者重发同一个 Plan。Plan、发送、Commit 要串行执行。`Cursor` 不能按值复制后分开用，两份副本会共享内部的基线表。

接收方用 `Replica.Apply` 或 `Replica.ApplyFields`。整帧验证通过后才替换副本，失败不会留下半帧状态。

### 契约

- 基线清空接收方的对象表。增量包含删除，以及按 Chunk 聚合的绝对对象值。
- 第一次发送、Epoch 变了、字段布局变了，都会发新基线。
- Tick 倒退时 `Plan` 返回 `ErrSequence`。
- 对象 ID 稳定。一个对象只属于一个 Chunk，跨 Chunk 移动时新归属覆盖旧归属。
- 值没变的对象不重复发送。
- 每条连接有自己的游标。断线重连用新游标，从新基线开始。

| 限制 | 值 |
| --- | --- |
| 单个快照或单个包 | `MaxPayload` = 1 MiB（`1 << 20`）。在复制内存之前检查。 |
| 对象数 | 16384 |
| 包头 | 至少 36 字节 |

超过上限直接失败，不会把对象拆开分包。

### 两种格式

| 格式 | 发送 / 接收 | 内容 | 使用者 |
| --- | --- | --- | --- |
| RC1 | `Plan` / `Apply` | 变化对象的完整载荷 | 对照宿主，载荷由 `physics.Snapshot` 生成，每个对象 70 字节 |
| RC2 | `PlanFields` / `ApplyFields` | 按字段位图只发变化的字段 | 物理房间，载荷由 `physics.QuantizedSnapshot` 生成，完整对象 34 字节 |

`physics.Snapshot(f, chunkSize)` 生成的 70 字节无损载荷，全部小端：

| 偏移 | 内容 |
| --- | --- |
| 0–11 | 位置，3 个 float32。X、Z 是相对所在 Chunk 原点的局部坐标，Y 是绝对值。 |
| 12–27 | 旋转，4 个 float32 |
| 28–39 | 线速度，3 个 float32 |
| 40–51 | 角速度，3 个 float32 |
| 52 | 休眠，1 字节 |
| 53–60 | 实际采样的输入序号，uint64 |
| 61 | 输入有效标志，1 字节 |
| 62–69 | 成员代际，uint64 |

量化格式的字段布局是 `QuantizedLayout()`，即位置 8、旋转 7、线速度 12、角速度 6、休眠 1 字节。它固定使用 25m Chunk，位置、线速度、角速度的步长都是 0.01。物理房间在 RC2 前面再加一个 24 字节的 RP4 私有帧头和可为空的关节变化段，详见[物理房间 service](PHYSICS-ROOM-SERVICE.md)。服务器始终用完整精度模拟，量化只用于网络表示。

### 发送频率

物理按 50Hz 求解。发送定时器每次取最新的已提交快照，每条连接拿它和自己上次成功发出的对象表比较，算出变化。

所以 20Hz 发送合并的是物理结果的绝对状态，不会丢掉已经生成的可靠增量。50Hz 选项也一样，调度迟到时会合并，它是发送上限，不保证一拍一包。不可丢的业务事件不能走这种合并。

## 按距离筛选可见对象

每次 Nest 成功提交后，用这一帧建一个 `SpatialFrame`。它同时冻结快照和空间索引，各连接共享只读。

| 函数 | 说明 |
| --- | --- |
| `NewSpatialFrame(f Frame, chunkSize, blockSize float32) (*SpatialFrame, error)` | RC1 快照加空间索引。 |
| `NewQuantizedSpatialFrame(f Frame, blockSize float32) (*SpatialFrame, error)` | 量化快照加空间索引。AOI 仍按原始权威坐标判断。 |
| `(*SpatialFrame) Visible(observer uint64, radius, margin float64, previous map[uint64]bool) (chunksync.Snapshot, map[uint64]bool, error)` | 返回观察者这一帧的可见快照和新的可见集合。 |
| `(*SpatialFrame) VisibleInto(objects []chunksync.Object, selected map[uint64]bool, observer uint64, radius, margin float64, previous map[uint64]bool) (chunksync.Snapshot, map[uint64]bool, error)` | 同 `Visible`，复用调用方交回的存储。`selected` 必须是已经不用的旧视野，不能是 `previous`。 |

筛选规则：

- 先按 XZ 平面的 Block 粗筛，再按 XYZ 中心距离精筛。楼层高度差计入距离。
- 新对象进入 `radius` 才可见，已可见的对象保留到 `radius+margin` 之外才离开。
- 观察者自己始终可见。观察者不在这一帧里时返回 `physics: missing observer`。
- Block 和 Chunk 是两个独立的尺寸：Block 只用于 AOI 查询，Chunk 只用于协议分组。

| 参数检查 | 失败时的错误 |
| --- | --- |
| `blockSize` 至少 1m 且是有限数 | `physics: invalid AOI block size` |
| `radius` > 0，`margin` ≥ 0，`radius+margin` ≤ 1000 | `physics: invalid AOI radius` |
| 单次查询最多扫描 4096 个 Block | `physics: AOI query exceeds block budget` |

物理房间服务默认 `Radius` 12、`Margin` 2、Block 10m。

把可见快照交给连接的 `Cursor` 之后：进入或重新进入的对象发完整对象，离开的对象发删除。滞留判断以上次成功发出的可见集合为准，写失败时不提交游标，也不更新视野。观察者移动、对象移动、跨 Chunk 同时发生时，都用同一帧的坐标。重连时重建基线，不沿用旧连接的可见集合。

网络上看不见的对象仍然在原生世界里参与碰撞。

## 内置场景

| 场景 | 内容 |
| --- | --- |
| `ComparisonScene()` | 50×50 米平地，四面 4m 高的围墙。20 个胶囊（ID 1–20，半径 0.4m、总高 2m、质量 10），出生在半径 12m 的圆周上。一个大球（ID 21，半径 2m、质量 80）在中心。 |
| `CrowdScene()` | 立体地形上 71 个动态刚体：ID 1–50 是胶囊（半径 0.4m、质量 10，出生在半径 10m 的圆周上），51–70 是玩家控制的小球（半径 0.5m、质量 5），71 是大球（半径 2m、质量 80）。 |

`ComparisonScene` 用 25m Chunk，正好四块。四块共享一个原生物理世界，对象可以跨块。

### 输入带

两个场景都没有运动随机数。

- `Commands(tick)` 是对照场景的输入带。施力只由 ID、tick 和四个阶段决定，每 150 拍换一个方向：朝中心、切向、反向、另一切向。
- `CrowdCommands(tick)` 只生成胶囊的输入，同样是四阶段规则。小球的输入来自各自的网络连接。物理房间服务不运行胶囊的自动移动，NPC 行为由业务加。

Epoch 用随机数生成，只用来区分连接代际，不参与模拟。不要为了“固定种子”把 Epoch 固定下来，那会破坏流的身份隔离。以后加入随机业务输入时，生成一份带种子的公共输入带给两端用，不要让 Go 和 Unity 各用各的随机数生成器。

### 地形

`CrowdScene` 的静态几何只有一个来源：`gameplay/physics/terrain.json`。Go 用 embed 读取它创建静态碰撞体，ID 从 1001 起。Unity 从同一份 JSON 创建显示网格，新建工程时它会被复制到 `Assets/Roost/Resources/PhysicsTerrain.json`。

地形包括地面、12m 高的围墙、4m 低平台、6m 高平台、约 21.8° 的连接坡道、12 级台阶、高架窄桥和护栏、桥下通道、低顶隧道、柱阵、台座和 15° 侧坡。桥下和平台下留有可通行的空间。

- 全部是解析 box 几何，不需要网格 cooking。
- 每个 box 只能绕 Z 轴倾斜（`tilt_degrees`）。
- 出生点按 box 顶面和物体的投影半径抬高，避免生成在平台或坡道内部。之后的运动全部由原生碰撞决定，不逐拍贴地。
- 加速度输入只有水平分量。垂直位移来自重力、坡面和碰撞。

改地形时要同时更新 Unity 工程里的 `PhysicsTerrain.json`，只改 Unity 外观会让两边的碰撞世界不一致。

## 与 Unity 对照数值

对照宿主跑一个初态确定的世界：`ComparisonScene` 加固定输入带 `Commands`。它等第一个订阅建立后才开始推进，把整个场景广播给只做旁观的 Unity。Unity 左侧显示服务器状态，右侧用相同的输入、场景参数和 Tick 独立跑 Unity PhysX，按同一个 Tick 记录误差。

### 创建 Unity 工程

需要 Unity 6000.3.12f1。编辑器路径用 `UNITY_EDITOR` 环境变量覆盖。

```sh
scripts/physics/create-viewer.sh /绝对路径/新Unity工程
```

源码在 core 里维护，创建出来的是一个独立工程。不给路径时创建在仓库同级目录的 `roost-physics-viewer`。脚本拒绝覆盖已有目录。打开 `Assets/Scenes/PhysicsComparison.unity` 并 Play。

已有工程要手动同步 `client/physics-viewer/*.cs`、`client/physics-viewer/Editor/ViewerProject.cs`、地形资源，以及脚本复制到 `Assets/Roost/Client` 的 `client/dotnet/Roost.Client` 文件，并在 `Packages/manifest.json` 的 dependencies 里加入 `"com.unity.modules.jsonserialize": "1.0.0"`。新建脚本已经包含这些。客户端的详细行为见[客户端说明](../../client/physics-viewer/README.md)。

### 对照宿主

`scripts/physics/run-viewer-server.sh` 构建并启动宿主，参数原样传给它。原生库还没构建时脚本直接退出。

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-listen` | `127.0.0.1:19091` | 只接受 loopback 地址。 |
| `-send-hz` | `20` | 只能是 20 或 50。 |
| `-duration` | `0` | 可选的运行时长，0 表示一直运行。 |

宿主复用 RS v2 包头，消息 ID 是 `0x50485901`，载荷是 RC1、25m Chunk。原生世界用 1 个 worker。退出时打印 `ticks=…`、`physics_mean_us`、`physics_max_us`。

### 批处理验收

```sh
scripts/physics/verify-viewer.sh /绝对路径/Unity工程 20
scripts/physics/verify-viewer.sh /绝对路径/Unity工程 50
```

脚本构建并启动宿主（运行 90 秒），再用 Unity 批处理调用 `ViewerProject.VerifyConnection`，日志里出现 `ROOST_VIEWER_TCP_PHYSICS_PASS` 算通过。它独占 19091 端口，不会停止已有进程。

只编译成功或通信成功，不说明两端数值一致。要看同 Tick 误差。

### 测服务器资源

先单独构建宿主，排除编译耗时，再测量：

```sh
GOWORK=off go build -tags physx -o artifacts/physics-comparison-host ./scripts/physics/comparison-host
python3 scripts/physics/measure-server.py --server artifacts/physics-comparison-host --seconds 60 --hz 20 --output <输出目录>
```

脚本启动一个宿主、接一个接收客户端，不包含 Unity 编辑器的 CPU。CPU 是服务器进程（全部 Go 和原生线程）的 user+system 时间除以墙钟时间，100% 等于一个核。字节数是 RS v2 应用层字节，不含以太网和 TCP 开销。`--seconds` 至少 10，`--port` 默认 19092。

### 对齐两端

- Unity 按原生层的顺序创建球和胶囊。
- 两端都显式设置最大角速度 50、最大脱离速度 10、休眠阈值 0.005，不依赖各自的默认值。
- 先比较完整精度，再比较量化后的值。
- 按同一个 Tick 比较，不要把画面延迟当成物理误差。

## 正式运行：物理房间服务

20 人 CrowdScene（71 个动态刚体、立体地形、XYZ AOI、20Hz 同步）只由物理房间服务承载，Unity 经 Gate 连接。本机入口是 `wiring/physicsroom/cmd/physicsroom-local`，它的 `physicsroom`、`game`、`gate` 三个子命令都用正式 Mod 装配。启动方式见[物理房间 service](PHYSICS-ROOM-SERVICE.md)里的“本机三进程”一节。

房间服务通过 `Level.Rigs` / `Spec.Rigs` 支持多刚体角色：骨骼映射固定发布，AOI/LOD 按组处理，关节关系随已提交帧按变化复制；复用同一个 Chunk 流与 ACK，不逐帧重发骨骼路径。细节见[多刚体角色](PHYSICS-ROOM-SERVICE.md#多刚体角色骨骼与连接事实)。

房间服务在这三个包上加了 UGC 能力：运动学平台和转轮、弹簧抓取、铰链马达、关卡版本与 SHA-256 加载，以及 Unity 的有界预测与纠偏。内容握手和输入里的 `grab_target` 由 `wiring/physicsroom.PlayerIngress` 处理，用 `physicsroom-local game --level <关卡.json>` 加载自定义关卡。

| 链路 | 帧格式 |
| --- | --- |
| 物理房间 | RP4 私有帧头（接收成员输入确认）+ 关节关系增量 + RC2 姿态字段增量，完整量化对象 34 字节 |
| 对照宿主 | RC1，70 字节无损对象 |

多人负载直接对正式服务测量，见 `wiring/physicsroom` 的 `TestMultiRoomReplicationLoad`。`CrowdCommands` 仍是 `gameplay/physics` 的确定性回归输入。

## 跑测试

先构建原生库，然后：

```sh
go test -race -tags physx -count=2 ./infra/physics/physx ./framework/sync/chunksync ./gameplay/physics
go vet -tags physx ./infra/physics/physx ./framework/sync/chunksync ./gameplay/physics
```

覆盖落球接地、胶囊推球、多世界生命周期、业务 worker 禁止模拟、Chunk 迁移、删除、失序和截断、Nest 回滚与连续帧。不带 `-tags physx` 也能跑，但原生相关的用例不会编译进来。

## 限制

- 原生 PhysX 和 Unity 的物理集成不是同一个实现，不保证跨平台或跨宿主逐位确定。对照场景前约 88 拍的同 Tick 误差在 0.01mm 以内，大约从第 89 拍多刚体接触开始差异放大。正式方向是服务器权威状态同步，不要据此改成只同步输入。
- 对照工程右侧在首个基线之后不接受纠正。中途重连初始化恢复不了求解器内部的接触缓存，不能当作从初态同跑的确定性试验。
- 原生模拟不能回滚。Nest 提交失败时这次运行会停止，不会继续推进。
- CPU 过载时模拟时钟会放慢。不能只凭 Tick×dt 判断墙钟吞吐是否达标。
- 不持久化逐拍位置，`StateDAO` 不落库。
- 没有删除刚体的接口，也没有公开的 Raycast、碰撞业务事件和资源 cooking。场景在建世界时一次加好。
- 不提供 UGC 编辑存储、跨机器的物理世界迁移、跨物理世界的动态刚体碰撞或经济事务。
- AOI 按中心距离判断，不按包围体表面。没有遮挡剔除，不按楼层隔离，也没有“最多 N 个对象”的截断。密集聚集时仍可能看到全场。
- 发送合并只适用于绝对状态。开火、交易这类不可丢的事件要走可靠的业务通道。
- 对照宿主只监听 loopback，没有接入 Gate、账号鉴权或玩家 AOI。不要拿它的结果当成多人容量验收。
- 对照场景的消息 ID 绑定当前的场景和物理参数。改场景或参数时，两端要一起换消息 ID 或者加协商，不能静默混用。
- 原生 ABI 4、RP4 帧头和 Level schema 3 都不兼容旧版本。升级时先停旧服务，用 `scripts/physics/build-native.sh` 重建原生库，重建 Go 程序，重新发布关卡，再同步 Unity 工程的全部 viewer 源码。只更新一侧，旧客户端会在第一帧报帧格式错误。
- 构建脚本只为 macOS（含 arm64 补丁）和 Linux 准备了配置，Windows 没有。
- PhysX 4.1.2 上游比较旧。这里不对它的安全维护状态做任何保证。
