# Unity 物理观察客户端

这个目录是一个 Unity 6 观察客户端的源码，用来在 Unity 里看服务器原生 PhysX 跑出来的结果。它有两种用法。PhysicsComparison 场景把服务器状态和一个独立的 Unity PhysicsScene 并排对照。Room 和 UGC 场景经 Gate 连上正式的物理房间服务，用按钮或键盘控制房间里的球。

想在本机看物理房间的同步效果、用 GoLand 调试房间链路，或者给自己的 Unity 工程接物理房间时，读这篇。服务端契约在[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md)。

## 最短路径

在 core 仓库根目录运行：

```sh
scripts/physics/build-native.sh
scripts/physics/create-viewer.sh /绝对路径/新项目
scripts/physics/run-viewer-server.sh
```

然后用本地 Unity 打开新项目的 `Assets/Scenes/PhysicsComparison.unity` 并 Play。这条路径只跑对照场景。Room 场景要先按“启动物理房间服务”一节起三个进程。

构建原生库需要 CMake、Ninja 和 C/C++ 编译器。

## 创建 Unity 工程

`scripts/physics/create-viewer.sh /绝对路径/新项目` 创建一个 Unity 6000.3.12f1 工程，并用 Unity 批处理生成场景。

- 目标目录已经存在时，脚本直接退出，不会覆盖已有项目。
- 不给参数时，工程建在 core 仓库同级的 `roost-physics-viewer` 目录。
- Unity 编辑器路径取环境变量 `UNITY_EDITOR`，默认是 `/Applications/Unity/Hub/Editor/6000.3.12f1/Unity.app/Contents/MacOS/Unity`。
- 工程只依赖 Unity 内置的 Physics、IMGUI、JSONSerialize 模块和仓库里的 RS v2 PacketCodec，不需要 Unity Server。

源码由 core 保存在 `client/physics-viewer`，没有放进现有的 `client/unity` UPM 包。原因是这里用到 Unity 6 的 Rigidbody / PhysicsMaterial API，放进去会抬高原客户端包的最低 Unity 版本。

### 场景

| 场景 | 服务端 | 用途 |
| --- | --- | --- |
| `Assets/Scenes/PhysicsComparison.unity` | `scripts/physics/run-viewer-server.sh` 启动的对照宿主，`127.0.0.1:19091` | 服务器 PhysX 与本地 Unity PhysicsScene 并排对照 |
| `Assets/Scenes/Room.unity` | 物理房间服务三进程，Gate `127.0.0.1:19093` | 在 20 人立体场景里控制一个球，默认槽 13 |
| `Assets/Scenes/UGC.unity` | 同上，game 加 `--level` | 加载服务器下发的关卡，带本地预测。由 `ViewerProject.OpenUGCInteractive` 生成 |
| `Assets/Scenes/Crowd.unity` | 无 | 服务端宿主已删除，场景文件和 C# 源码保持原样 |

## 更新已有工程

创建脚本复制的是当前 core 源码的一份固定副本。core 更新后，已有工程不会自动跟上，要手动同步 `Assets/Roost`。只同步下表里的文件，不要复制 Library、Temp、UserSettings 或其他项目资产。

| core 里的来源 | 工程里的位置 |
| --- | --- |
| `client/physics-viewer/*.cs` | `Assets/Roost/` |
| `client/physics-viewer/Editor/ViewerProject.cs` | `Assets/Roost/Editor/` |
| `client/dotnet/Roost.Client/Packet.cs`、`GateTransport.cs`、`PredictionHistory.cs`、`SnapshotBuffer.cs`、`NetworkClock.cs` | `Assets/Roost/Client/` |
| `gameplay/physics/terrain.json` | `Assets/Roost/Resources/PhysicsTerrain.json` |

老工程如果还没有 JSON 模块，在 `Packages/manifest.json` 的 `dependencies` 里加上 `"com.unity.modules.jsonserialize": "1.0.0"`。新建的工程已经包含。键盘和按钮输入不需要额外的 Unity 输入包。

**服务端和 Unity 工程必须一起更新。** 原生桥接 ABI、刚体载荷、RP4 帧头和 schema 3 关卡都不兼容旧版本，只更新一侧会连不上。旧工程连新服务时，第一帧就会报 `Room version`。更新时先停掉旧服务，再更新服务和客户端。更新 core 后要重新构建原生库和 Go 宿主。

## 对照场景

对照场景用来比较服务器 PhysX 和 Unity 自己的物理在同一组输入下跑出来的差别。

先运行 `scripts/physics/build-native.sh`，再运行 `scripts/physics/run-viewer-server.sh`。后者构建并启动 `scripts/physics/comparison-host` 对照宿主，默认监听 `127.0.0.1:19091`。然后在 Unity 里打开 `Assets/Scenes/PhysicsComparison.unity` 并 Play。

画面左侧是服务器原生 PhysX 经 Nest/Chunk 同步过来的状态，右侧是独立的 Unity PhysicsScene。场景有 21 个动态刚体，分布在四块 25×25 米的区域。初始订阅完成后服务器才开始推进。

两端的设定是一样的：

- 出生位置和施力是固定的输入带，没有随机运动采样。连接 epoch 不参与物理。
- 固定 20ms 步长，相同的刚体创建顺序和显式刚体参数。
- 客户端按本地时间独立模拟，保存 512 拍历史。对比时从历史里取相同 Tick，不拿当前屏幕上的位置相减。
- 首次基线之后，右侧不再接受服务器纠正。

默认开着插值，最多多加一个接收间隔的延迟。可以在画面上关掉，不影响同 Tick 指标。

`PhysicsComparison` 组件的 `TraceContacts` 字段会记录前 12 拍里第一个胶囊在两端的位置和速度，默认关闭。

### 输出的 CSV

每次运行会在 `Application.persistentDataPath/PhysicsComparison` 下输出一个 CSV，包含：

- 同 Tick 的位置、旋转、速度误差
- 球的位置
- 本地追赶耗时
- 累计接收字节

追赶耗时是这一渲染帧追赶的总耗时，不是单个物理拍的 p99。

### 批处理运行对照检查

先启动对照宿主，再运行：

```sh
"$UNITY_EDITOR" -batchmode -projectPath /绝对路径/项目 \
  -executeMethod ViewerProject.VerifyConnection -logFile /绝对路径/验证.log
```

不要加 `-quit`。它要进入 Play Mode，由回调自己退出。

在 60 秒内完成至少 240 次对比、服务器推进到 Tick 599 就算通过。超时、网络错误、协议缺口都算失败。启用图形设备时会导出 `Artifacts/comparison.png`；加 `-nographics` 只检查物理与通信，不出图片。

这条检查只证明两端能连通、能跑完。两端的物理偏差是允许的，会被记录下来，但连通成功不等于数值一致。

### 对照宿主的协议

对照宿主是一个只监听 loopback 的验证应用，没有接生产 Gate，也没有账号鉴权。

它复用 RS v2 公共包头，载荷类型是 Sync。消息 ID `0x50485901` 在这个场景 v1 里专门承载 RC v1 Chunk 载荷。不要把它交给 EntitySync 的 `SyncReceiver`。

改了场景或物理参数，两端要一起升级场景消息 ID，或者加一次协商，不能静默混用。

## 20 人立体场景

Room 场景不带 `--level` 时跑的是这个场景，Crowd.unity 用的也是它：

- 20 个控制小球、50 个胶囊和 1 个大球，共 71 个动态刚体。
- 物理 50Hz，同步默认 20Hz。
- 50×50 米场地，包括 4m / 6m 平台、坡道、12 级阶梯、高架桥及护栏、桥下通道、低顶隧道、柱阵和不同高度的障碍。
- 房间服务给每个成员用 XYZ 球形 AOI：12m 进入，14m 离开。

静态几何只有一份配置：`gameplay/physics/terrain.json`。服务器把它编进 Go 代码，创建工程时它被复制到 `Assets/Roost/Resources/PhysicsTerrain.json`，由 Crowd.unity 读取。Room 和 UGC 场景通过内容握手从服务器取关卡，不读这份本地资源。

改地形时要同时同步这份资源和 `client/physics-viewer/*.cs`，不能只改 Unity 里的外观。服务器的原生碰撞体支持旋转。

这个场景的服务器资源测量见 [20 人 3D 报告](../../docs/performance/benchmarks/chunk-physx-3d-20261025/README.md)。

## 启动物理房间服务

Room 和 UGC 场景都连这套服务。本机需要 NATS `127.0.0.1:4222` 和 etcd `127.0.0.1:2379`。etcd 用来存 App 单实例锁，也用来让 Gate 发现 Game。

在 GoLand 里 Debug **Physics Stack**，或者分别 Debug 三个配置，顺序不限。看到 `physics gate ready` 之后再在 Unity 里 Play。命令行的等价写法见[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md) 的“本机三进程”一节，也可以参考下文“启动带关卡的服务”里的命令。

| 进程 | 子命令 | sid | 职责 |
| --- | --- | --- | --- |
| Physics Service | `physicsroom` | 7801 | EntityHostMod 承载房间执行、PhysX、RoomEntity / Nest，经 NATS 提供 Rooms RPC |
| Physics Game | `game` | 22 | GameIngressMod + PlayerIngress。首个输入时建一个 CrowdScene 房间，寿命 1h，停服时销毁。slot N 控制刚体 50+N。内部 RPC 用 MessagePack |
| Physics Gate | `gate` | 11 | GateMod 监听 `127.0.0.1:19093`，经 etcd 找到 game，转发全部走 NATS |

Unity 一侧打开 `Room.unity`，`UseGate=true`。它用 RS v2 握手，用 `room_input.proto` 的 Protobuf 发送输入，收到的是 Chunk 同步帧，格式见“Room 同步压缩”。

Gate 只接受 `physics-slot-N` 票据，N 取 1 到 20。这种票据只用于 loopback 本地认证。

停止时先停 Gate、Game，再停 Physics Service。重启 Physics Service 后，旧房间随旧 owner 作废，要重开 Game 并重新 Play。

三个配置都是 `log.level: debug`，日志打印到各自的 GoLand Console：

- 连接、加入、离开逐次记录。
- 输入每 20 个序号记录一次，跳跃单独记录。
- Chunk 每 20 帧记录一次，含首帧和字节数。

### 用 GoLand 调试

core 工程的 `.run/` 提供 Physics Service、Physics Game、Physics Gate 三个配置，以及一次起三个的 Physics Stack。第一次用之前先构建 `infra/physics/physx/lib` 里的原生库。

配置会自动设置 `CGO_ENABLED=1`、`GOWORK=off` 和 `-tags=physx`。入口是 `wiring/physicsroom/cmd/physicsroom-local` 的三个子命令。

这是 Go 调试器。可以在 PlayerIngress、房间输入、Nest 提交、Chunk 编码这些 Go 代码里打断点。要单步进 C++ PhysX 内部，得用原生调试器。

## Room 场景：控制房间里的球

先构建原生库，按“启动物理房间服务”起三个进程，然后在 Unity 里打开 `Assets/Scenes/Room.unity` 并 Play。Inspector 里保持 `UseGate=true`。

操作：

- 方向按钮按住移动，JUMP 点击跳跃。也支持 WASD、方向键和空格。
- 松开方向键就停止施加加速度，刚体仍按惯性和摩擦运动。
- 默认控制第 13 个小球，摄像机跟随。可以在 Inspector 里把 `PlayerSlot` 改成 1～20。不同客户端不能占用同一个槽。

场景是上面的 20 人立体场景。房间不运行自动 NPC 移动，需要的话由业务加。

### 链路

Unity 输入 → Gate → GameIngress → PlayerIngress → Rooms RPC（`physicsroom.Submit`）→ 原生 PhysX 50Hz → RoomEntity 的 Nest Guard / StateDAO → AOI / Chunk → Unity。

- 同步上限 20Hz。普通单刚体可开启有限的本地输入预测；多刚体 Rig 统一使用服务器权威插值。
- 移动只能施加水平加速度。
- 跳跃请求由服务器用落地射线判定。一个请求只消费一次，空中不追加冲量。

客户端先经 Gate 握手，票据是 `physics-slot-N`。然后发内容握手 `0x50485903`，拿到关卡和受控刚体，之后才发输入。输入用 Protobuf `room_input.proto` 发送，`grab_target` 字段和 `RoomInputAck` 应答的定义也在这个文件里。

Room 场景里没有 Rigidbody，客户端也不调用 `Physics.Simulate`。Unity 会初始化自己的 PhysX 模块，但并不在模拟这些物体。只有 PhysicsComparison 场景运行独立的 Unity 物理。

### 批处理运行 Room 检查

自动检查和手动操作共用输入队列与发送路径。它驱动水平移动和两次跳跃请求，但不模拟鼠标点击。

```sh
"$UNITY_EDITOR" -batchmode -projectPath /绝对路径/项目 \
  -executeMethod ViewerProject.VerifyRoom -logFile /绝对路径/room.log
```

不要加 `-quit` 或 `-nographics`。在 60 秒内满足下面几条就算通过，并截图到 `Artifacts/room.png`：

- 收到至少 200 帧
- 水平位移超过 2m
- 离地高度超过 0.8m
- 发出至少两次跳跃请求

手动打开的场景不会启用自动输入。

## UGC 关卡与本地预测

Gate 连接的 Room 先从服务器取三样东西：固定的 Level JSON、它的 SHA-256、和认证绑定的 Body ID。然后按关卡描述创建 Box / Capsule / Sphere，不依赖本地 `PhysicsTerrain`，也不硬编码对象 ID。Crowd 和 Comparison 保持原来的对照用途。UGC 输入与采样确认的契约见[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md) 的“Unity UGC 多人闯关”一节。

### 启动带关卡的服务

```sh
# 先构建 native（需要 CMake、Ninja、C/C++ 编译器）与本机三进程入口。
bash scripts/physics/build-native.sh
GOWORK=off go build -tags physx -o artifacts/physicsroom-local ./wiring/physicsroom/cmd/physicsroom-local
# 导出可编辑的示例：两玩家球、可抓球、升降台、转杆、马达锤；带掉落区、两个检查点、终点与流程。
artifacts/physicsroom-local export-level artifacts/obstacles.json
# 三个终端（或 GoLand Physics Stack，给 Physics Game 加 --level）；依赖见上文“启动物理房间服务”。
cfg=wiring/physicsroom/cmd/physicsroom-local/configs
artifacts/physicsroom-local physicsroom --config $cfg/config.physicsroom.yaml
artifacts/physicsroom-local game --level artifacts/obstacles.json --config $cfg/config.game.yaml
artifacts/physicsroom-local gate --config $cfg/config.gate.yaml
```

改关卡时编辑 JSON 里的 `Bodies` / `Motions` / `Joints` / `Rigs` / `Regions` / `Spawns` / `Flow`，改 `Revision`，然后重启 game 开新房。不要只改 Unity 资源而保留旧的服务器碰撞世界。

去掉 `--level` 就用原来的 Crowd 关卡，它同样经内容握手加载。

### 打开 UGC 场景

新工程照样用 `scripts/physics/create-viewer.sh` 创建。已有工程按“更新已有工程”同步文件。

在 Unity 里调用 `ViewerProject.OpenUGCInteractive`。也可以给一个新 GameObject 挂 `CrowdViewer`，设置 `ControlRoom=true`、`UseGate=true`、`Port=19093`、`PlayerSlot=1`。

第二个客户端用槽 2。示例关卡只定义了两个槽，Room 场景默认的槽 13 在这里不能用。

### 操作

- WASD / 方向键移动，Space 跳跃。
- 按住 E 抓最近的对象，松开 E 释放。最终能不能抓由服务器检查。
- `CrowdViewer` 的 `PredictLocalInput` 开关用来对比本地预测和纯插值，默认打开。

预测只作用于自己的刚体，其他对象仍然用服务器快照插值。本地胶囊扫掠不向服务器回写坐标。

断线后不会自动重连。重新启动连接时，客户端会重新取内容并获取成员代际。

### 消息

| 消息 ID | Protobuf 消息 | 说明 |
| --- | --- | --- |
| `0x50485901` | 无，Sync 帧 | Room 用 RP4 帧头 + RC2 载荷；Comparison 用 RC1 |
| `0x50485902` | `RoomInput` / `RoomInputAck` | 输入，含 `grab_target` 字段。应答 `RoomInputAck` 返回成员代际 |
| `0x50485903` | `RoomLevel` | 内容握手，返回关卡内容、SHA-256 和受控刚体，先于输入 |
| `0x50485904` | `RoomLevelView` | 流程视图，关卡没有流程时不推送 |

真正的输入采样确认在 RP4 的私有帧头里。不要用 RPC 应答去裁剪预测历史。

## Room 同步压缩

Room 同步只认 RP4 帧头加 RC2 载荷：

- 每帧只带自己的输入确认。RP4 固定头 24 字节，其中 4 字节声明关节变化段长度。
- 关节无变化时该段长度为 0；变更时先是两个 u16 的删除/新增或更新计数，删除仅发送 ID（8 字节），新增或更新每条 50 字节。完整帧同时重置姿态与关节基线。
- 对象先量化，再按位置、旋转、速度、角速度、休眠分字段发送。
- 完整对象 34 字节，位置精度 1cm。
- 重新连接、跨 Chunk 或重新可见时，必须重建完整对象。

涉及的客户端文件是 `PackedBodyCodec.cs`、`ChunkReplica.cs`、`JointReplica.cs`、`CrowdViewer.cs`。Comparison 保留 RC1 无损编码作对照。旧的 crowd 测速脚本测不出 Room 的压缩收益。

协议、实测载荷和测量范围见[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md) 的“Room 同步压缩”一节。

### 按接收者分频

分频还涉及 `ReplicationPlayback.cs` 和 `LevelViewer.cs`。

- 34 字节对象的状态位标明这一条是展示档还是轨迹档。展示档里的速度不是物理测量值。
- 客户端按对象自己的采样 tick 插值。
- 远处的规则平台、转轮读取 `Level.Motions`，用服务器姿态校准。收不到帧以后停止外推。
- 近处对象保留高频状态。动态马达和被抓取的物体不使用固定轨迹。

完整参数、关闭方法和统计见[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md) 的“按接收者分频、字段裁剪与轨迹显示”一节。

## 多刚体角色、骨骼与关节

服务器继续模拟全部物理；客户端接收刚体状态和关节关系，不接收求解器内部缓存。`Level.Rigs` 是固定内容，骨骼名和映射只在内容握手下发一次。下面将两个动态刚体映射到模型的两个骨骼：

```json
"Rigs": [{
  "Root": 1,
  "Bones": [
    {"BodyID": 1, "Bone": "Armature/Hips", "PositionOffset": [0,0,0], "RotationOffset": [0,0,0,1]},
    {"BodyID": 2, "Bone": "Armature/Hips/Spine", "PositionOffset": [0,0.1,0], "RotationOffset": [0,0,0,1]}
  ]
}]
```

每组最多 32 个动态刚体，一个刚体只能属于一组。Root 必须是组内成员，输入仍只控制 Root，不逐骨骼上行。路径是相对 prefab 根 Transform 的路径，必须真实存在。偏移从刚体坐标系到骨骼：世界位置为 `body.position + body.rotation * offset.position`，世界旋转为 `body.rotation * offset.rotation`；全零旋转偏移表示单位旋转。位置偏移每个分量的绝对值不超过 100。

给现有 SkinnedMesh prefab 接线时，在 Unity 主线程订阅内容就绪事件，然后绑定：

```csharp
viewer.LevelReady += () => {
    var avatar = Instantiate(avatarPrefab);
    // 关闭 Animator 对这些物理骨骼的写入，保留其它纯表现动画需自行协调执行顺序。
    viewer.BindRig(1, avatar.transform);
};
viewer.JointChanged += change => {
    // Created / Updated / Broken / Removed；Relation 含 ID、A/B、Kind、局部锚点和 Broken。
    // Removed 携带旧关系；Created 也可能带 Broken=true（例如进入 AOI 时已断裂）。
    Debug.Log($"joint {change.Relation.ID}: {change.Kind}");
};
```

`RigBinding` 在构造时解析一次路径，并按父先子后排序。每帧从 viewer 的同一批插值结果更新世界姿态，避免父骨骼移动覆盖子骨骼。组内任何成员不可见时整组隐藏，全部重入后重新显示。未变化成员不额外占网络字节，其旧姿态按组内最新采样 Tick 一同进入插值。现有 viewer 仍保留刚体形状显示，可同时对照骨骼与碰撞体。`UnbindRig` 只解除绑定，模型销毁由调用方负责。

胶囊用作可旋转肢体时，在对应 `Bodies` 项声明 `"CapsuleFreeRotation": true`。只允许动态 Capsule；省略时保留直立胶囊的锁旋转行为。Room viewer 显示权威旋转，不创建本地 Rigidbody。固定 scene v1 的 PhysicsComparison 继续使用默认直立胶囊，不加载这类关卡。

多刚体组和自由旋转胶囊不使用当前单体直立胶囊扫掠预测，避免只移动 Root 而拉散其他骨骼，或把倾斜胶囊当成直立形状。

关节关系由 `ChunkReplica.Joints` 公开；`JointChanges` 是最近一次成功 Apply 的变化，`CrowdViewer.JointChanged` 在 Unity 主线程逐条通知。非法关系和姿态整帧原子拒绝，不会发布半个帧；重新连接先调用 `ChunkReplica.Reset`，丢弃全部旧基线，等待新完整帧。

关节端点可能暂时不在 AOI 内；关系仍保留，不能把缺失刚体当成坏包。`ShowJoints` 在 Scene 视图（Gizmos）画绿色关系线，Broken 为红色，端点不可见时不画。A/B 的非零锚点是刚体局部坐标，B=0 表示世界锚点；删除关系不等于断裂。完整锚点、绑定名、骨骼路径均不随输入上行。

## 关卡流程：重生、检查点与 HUD

带流程的关卡在客户端多三样东西。`export-level` 导出的示例就带流程。服务端契约见[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md) 的“关卡流程”一节。

### 传送

帧里对象状态字节的 bit3 表示这一帧位置不连续。

- `ChunkReplica` 把它读成 `Teleported`。
- `SparsePosePlayback.Sample` 收到它，就把对象直接放到新位置，不从旧位置插值过去。
- 自己的刚体被传送时，`InputPrediction.Reconcile` 丢弃已确认的历史，这一帧不拿旧输入外推，之后按下的输入照常重放。

在示例关卡里走出地面掉下去，约 1 秒后会回到最近的检查点。没经过检查点就回起点。

### 流程视图

消息 `0x50485904` 是 `room_input.proto` 里的 `RoomLevelView`，由 `RoomLevelView.cs` 解码。内容包括阶段、结果、活动的阶段和公开变量。

HUD 会多两行，例如 `flow: running | stages: run#1 | revision 6` 和 `global/falls=1`。到终点后第一行以 `flow: finishing result=clear` 开头。代码里可以读 `CrowdViewer.Level` 和 `LevelHud`。

### 关卡标记

`LevelMarkers.cs` 从关卡 JSON 读 `Regions` 和 `Spawns`。`JsonUtility` 读不了数组的数组，所以这部分单独写了解析。

`LevelViewer.cs` 把区域画成线框，把出生点画成小球。它们都没有碰撞体，不影响本地预测。

协议只认 RP4 帧头和 schema 3 关卡，服务端和 Unity 工程要一起更新。

### 批处理运行关卡流程检查

```sh
# 三进程 + Go 客户端：过检查点 → 掉落 → 重生 → 终点结算，再依次停三个进程，要求日志没有 WARN / ERROR
ROOST_PHYSICS_TEST_NATS_URL=nats://127.0.0.1:4222 ROOST_PHYSICS_TEST_ETCD=127.0.0.1:2379 scripts/physics/verify-level.sh
# 同样的三进程，客户端换成 Unity（批处理 Play Mode，ViewerProject.VerifyLevel）
ROOST_PHYSICS_TEST_NATS_URL=… ROOST_PHYSICS_TEST_ETCD=… scripts/physics/verify-level.sh /绝对路径/Unity工程
```

`ViewerProject.VerifyLevel` 建一个 `UseGate=true`、1 号槽的场景，进入 Play Mode 后自动向 +x 走出地面。60 秒内满足下面几条就算通过：

- 收到至少 200 帧
- 自己被传送至少 1 次
- 流程视图里 `global/falls ≥ 1`
- 从关卡里读出了区域和出生点

通过时日志里有一行 `ROOST_VIEWER_TCP_PHYSICS_PASS … teleports=1 regions=4 spawns=6 … hud=[…]`。这条检查不截图，可以加 `-nographics`。

它检查的是接线：传送标记到达了回放和预测，流程视图到达了 HUD 文字，关卡标记被读了出来。画面和手感要人在 Unity 里试玩。

## 运行测试

预测核心的 C# 测试从仓库根目录运行：

```sh
dotnet run --project client/physics-viewer/tests/Prediction.Tests.csproj
```

它同时检查：

- 预测核心
- `tests/packed.json` 的 Go/C# 共享量化金样
- `tests/motion.json` 的 Go/C# 相位金样和稀疏插值
- RP4 关节增量、非法帧原子拒绝、重连清基线
- 真实 RigBinding 的父子 Transform 更新、偏移与整组可见性（使用最小 Unity 类型替身）

这套测试不启动 Unity 编辑器。还可用已安装 Unity 的真实程序集编译全部 viewer 脚本，检查实际 API 引用（不是 Play Mode 验收）：

```sh
dotnet build client/physics-viewer/tests/unity-compile/UnityCompile.csproj \
  -p:UnityManagedDirectory=/绝对路径/Unity.app/Contents/Resources/Scripting/Managed
```

`UnityManagedDirectory` 在其它平台指向等价的 Editor managed 目录。JSON 反射字段的未赋值编译警告符合 `JsonUtility` 的加载方式。

多房间服务的测量入口：

```sh
ROOST_PHYSICS_LOAD=1 go test -tags physx -run '^TestMultiRoomReplicationLoad$' -count=1 -timeout=2m -v ./wiring/physicsroom
```

它运行真实的 Room / PhysX / Nest 和独立的逻辑客户端，不启动 Unity，也不经过 Gate/TCP。场景、原始统计的含义和共享索引基准见[物理房间 service](../../docs/framework/PHYSICS-ROOM-SERVICE.md) 的“多房间负载测量”一节。

## 限制

### 对照场景与对照宿主

- 对照场景不能当成从初态同跑的确定性试验。重连时中途初始化无法恢复求解器内部的接触缓存，碰撞也会累积偏差。不能用固定随机种子承诺跨宿主确定性。
- 对照场景右侧的 Unity 物理没有预测和回滚纠正，不代表正式联机客户端的表现。
- 对照宿主只监听 loopback，没有接生产 Gate 和账号鉴权。

### 鉴权与内容

- `physics-slot-N` 票据只用于 loopback 本地认证，不能替代生产登录或开房鉴权。正式部署由业务提供账号鉴权、开房、选座和内容发布。
- 关卡的 SHA-256 只用来确认内容完全一致，不做作者认证或内容审核。发布权限、存储、CDN 和编辑器由游戏工程自己接入。

### 场景与客户端能力

- Crowd.unity 没有服务端。多人控制、AOI 和 Chunk 改由物理房间服务承担，请用 Room.unity 经 Gate 连接。Crowd 的 slot 0 全场旁观和胶囊 NPC 施力，在房间服务里没有对应能力。
- Room 场景验证的是刚体控制，不是完整的角色控制器，没有贴边起跳、台阶辅助这类处理。
- UGC 示例选抓取目标时不做射线遮挡判断，不是完整的商业抓取规则。
- 本地预测是近似预测加权威纠偏。服务器完整的 PhysX 世界不会搬到客户端做确定性重演。
- 断线不会自动重连，要重新 Play。
- 多刚体角色在客户端只做服务器权威插值，不是主动布娃娃控制器，没有整场物理回滚或关节预测。`RigBinding` 只用最小的 Unity 类型替身和真实程序集编译检查过，没有在 Play Mode 或真机上验收。
- 分频后展示档里的速度不是物理测量值，不要拿来做判定。

### 测量、调试与自动检查

- 多房间测量用的是逻辑客户端，结果不能当作真实玩家容量。
- 用 GoLand 断点让进程暂停太久，Unity 的网络读超时可能会断开。恢复服务后重新 Play 即可。
- Room 的批处理截图用相机渲染，不含 IMGUI 按钮。按钮只在交互 Play 模式下显示。
- Unity 6000.3.12f1 编辑器在批处理启动时出现过 QuickSearch 内部异常。检查结果不要以编辑器日志零异常为准。
- 自动检查覆盖不到 Unity 编辑器里的场景交互、画面表现、双客户端、弱网和移动设备。重生时画面是否跳得干净、HUD 是否好读，都没有人工确认过。HUD 到终点后的 `flow: finishing result=clear` 是按代码格式写的，没有在 Unity 里实际走到终点看过。在目标 Unity 工程里自己试玩确认。
