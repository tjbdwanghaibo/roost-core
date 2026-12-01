# 20 人 / 20Hz / 3D PhysX 场景性能

这份测量看 20 个控制客户端在 3D PhysX 地形上跑 60 秒时服务器的开销。结果是 71 个动态刚体、50Hz 物理、20Hz 同步下，服务器 CPU 为 10.14%（一个核心为 100%），最大 RSS 21.72 MiB，总下行 2.765 Mbps，没有失败客户端。数据只适用于单机本地链路，没有覆盖生产 Gate、真实网络、Linux 和长期运行。

## 场景

Crowd 场景有 20 个独立的 TCP 控制客户端、50 个 NPC 胶囊和一个自由大球，共 71 个动态刚体。场地 50×50m。

物理步频是 50Hz。20Hz 指的是每个客户端的控制输入频率和状态同步频率。

地形由 Go 和 Unity 共用 `gameplay/physics/terrain.json`。里面有：

- 4m 和 6m 平台
- 约 21.8° 的坡道
- 12 级台阶
- 高架桥及护栏、桥下通道
- 低顶隧道
- 台座、柱阵
- 15° 侧坡

43 个静态 box 都是服务器上真实的碰撞体，旋转由原生 PhysX 处理。玩家有真实重力和垂直运动。围墙高 12m，显示用半透明材质。

AOI 先用 10m 的 XZ Block 粗筛，再按 XYZ 球形距离精筛。12m 进入，14m 退出，自己始终可见。Chunk 大小 25m，处理进入、移除和重入。不做视线遮挡。

Unity 的槽位 0 是全场只读观察者，不算在下表的 20 个控制连接里。

## 测试环境

| 项目 | 值 |
| --- | --- |
| 系统 | macOS 26.5.2 arm64 |
| CPU | 10 个逻辑 CPU |
| Go | 1.27.3 |
| PhysX | 4.1.2 |
| 原生物理 worker | 1 |
| Nest short / long / io | 2 / 1 / 1 |
| 时长 | 60 秒，实际墙钟 60.55 秒 |
| race 编译 | 未使用 |

测试期间没有同时运行 Unity、race、编译或图谱重建。

数据于 2026-10-25 测得。源码基线和每个源文件、二进制的摘要记在 [source-manifest.json](source-manifest.json)。

## 结果

原始结果在 [result.json](20hz/result.json) 和 [host.log](20hz/host.log)。

| 指标 | 结果 |
| --- | ---: |
| 控制输入发送 / 接收 / 拒绝 | 24,000 / 24,000 / 0 |
| 失败客户端 | 0 / 20 |
| CPU（一个核心为 100%） | 10.14% |
| 最大 RSS | 21.72 MiB |
| 服务器总下行 | 2.765 Mbps |
| 平均每客户端下行 | 17.28 KB/s |
| 总上行 | 4.76 KB/s |
| 平均 / 最大可见对象 | 13.88 / 55 |
| 单步物理平均 / 最大 | 491.98µs / 3452µs |
| 物理完成 tick | 2999 |
| AOI 进入 / 离开 / 重入 | 4891 / 4628 / 3486 |
| 垂直位移超过 1m 的玩家 | 20 / 20 |
| 玩家中心高度范围 | 0.382～6.588m |

带宽是 TCP 应用数据量，不含 TCP/IP、加密和生产 Gate 的开销。表里的带宽是平均值，不是峰值。CPU 和 RSS 只算服务器进程，不含 Python 客户端。

## 边界回归

围墙最早是 4m，比 6m 平台还低，玩家能越墙掉出有限地面，最低 y 到过 -16452.576m。当时的验收只检查 AOI 和移动，不检查边界，所以那次结果里的 `failed_clients=0` 不能算通过。那次的原始数据留在 [invalid-low-walls/result.json](invalid-low-walls/result.json)，其中的性能数字不参与本文的结论。

修复是把场景边界升到 12m，没有用逐拍钳制坐标的办法掩盖碰撞。

完整世界回归跑 3000 tick，检查全部 71 个动态对象，每拍要求 y≥-0.1、|x|/|z|≤25.1。网络验收对收到的所有对象做同样的检查。

把围墙改回 4m 做负对照，回归在 tick 88 检出 ID 59 越界。恢复 12m 后通过。输出见[修前](low-wall-regression-before.txt)和[修后](low-wall-regression-after.txt)。

定向回归还覆盖旋转坡道滚落、XYZ 高度 AOI，以及地形和人口元数据的一致性。

## 跑回归

下面是测量时用的命令：四个包各跑两轮 race 测试，再跑 vet 和 Python、shell 的语法检查。

```sh
GOCACHE=/tmp/roost-physics-gocache GOWORK=off go test -race -tags physx -count=2 ./infra/physics/physx ./gameplay/physics ./cmd/physics-viewer ./framework/sync/chunksync
GOCACHE=/tmp/roost-physics-gocache GOWORK=off go vet -tags physx ./infra/physics/physx ./gameplay/physics ./cmd/physics-viewer
PYTHONPYCACHEPREFIX=/tmp/roost-physics-pycache python3 -m py_compile scripts/physics/measure-crowd.py
bash -n scripts/physics/verify-crowd.sh scripts/physics/create-viewer.sh
```

## 构建与复跑

原生 API 加了刚体旋转，添加刚体改用 `rp_add_pose`。所以要重建 native 动态库和 Go 宿主。

Unity 端要同步这些文件：C# 文件、`Editor/ViewerProject.cs` 和 `Resources/PhysicsTerrain.json`。包依赖里要有 `com.unity.modules.jsonserialize: 1.0.0`。新建工程的脚本已经包含这些。

```sh
scripts/physics/build-native.sh
GOWORK=off go build -tags physx -o artifacts/physics-viewer ./cmd/physics-viewer
python3 scripts/physics/measure-crowd.py --seconds 60 --hz 20 --port 19092 --output artifacts/crowd-3d-20hz
scripts/physics/verify-crowd.sh /absolute/unity/project
```

## Unity 画面

Unity 6000.3.12f1 实际运行通过，输出 `frames=200 tick=766 bodies=71 bytes=842020`，完整输出见 [unity-validation.txt](unity-validation.txt)。这次运行时编辑器在抢资源，所以不算性能样本。

Crowd 画面显示的是服务器权威状态，不是两端用同一输入跑出的确定性对照。原来的单机 / 客户端物理对照场景仍然保留。

![服务器权威 3D 场景](crowd-3d.png)

## 限制

- 宿主是本地原生 PhysX + Nest 提交 + Chunk TCP 展示链路。没有接生产 Gate 的身份认证、输入限流，也没有走真实网络。
- 没有测生产网络延迟、Linux 和长期容量。
- 带宽不含 TCP/IP、加密和 Gate 开销，而且只有平均值。估算生产带宽要自己加上这部分，并另测峰值。
- 此前的 50 人平面场景人数、地形和可见数量都不同。两组数据不能直接算出性能提升比例。
- 边界回归只保证不越界、不坠落。它不保证没有瞬时穿透，也不保证任何控制输入都出不了场地。
- `cmd/physics-viewer`、`scripts/physics/measure-crowd.py` 和 `scripts/physics/verify-crowd.sh` 后来已从仓库删除。上面的测试和复跑命令要在测量时的源码上才能运行，源码基线见 [source-manifest.json](source-manifest.json)。
