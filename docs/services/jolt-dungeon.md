# Jolt Dungeon：从美术动作到 Unity 权威战斗验证

`service/dungeon` 提供可嵌入的进程内战斗实例。它既不是 `modules/dungeon` 的业务副本记录，也不替换 `service/physicsroom` 的 PhysX 后端。一个实例独占一个真实 Jolt 世界；宿主决定固定步长，成员与刚体清单在建场时确定。服务不隐式启动监听器或时钟，不要求所有构建启用 CGO。源码发布不包含预编译的原生库。

## 最短复跑

从 Core 根目录运行，两个路径都选在仓库外面；第二个输出目录必须尚不存在。初次构建要从官方仓库取固定提交，以后复用本地 SDK。离线提取机需 Blender 5.2；`--unity` 的展示机另需可工作的 Unity 6 编辑器（示例目标 6000.3.12f1）。

```bash
bash scripts/jolt/verify-dragon.sh /path/to/jolt-sdk /path/to/new-check
# 加上真实客户端，输出 go host、独立 Unity 验证工程、日志和物理轨迹：
bash scripts/jolt/verify-dragon.sh /path/to/jolt-sdk /path/to/new-unity-check --unity
# 自己操作：打开 Unity Play Mode；关闭该 Editor 时脚本会结束自己的本地 Go 服务。
bash scripts/jolt/verify-dragon.sh /path/to/jolt-sdk /path/to/new-play --play
```

为防新包与旧资源错配，示例不复用结果目录。只运行已经烘焙好的权威服不需要安装 Blender 或 Unity：

```bash
bash scripts/jolt/build-native.sh /path/to/jolt-sdk
source /path/to/jolt-sdk/env.sh
S=scripts/jolt/testdata/dragon
go run -tags=jolt ./scripts/jolt/dungeon-host -clip "$S/TailSweep.battle.json" -scene "$S/encounter.json" -listen 127.0.0.1:19120
```

另开终端，用 `DUNGEON_UNITY_PROJECT` 指定一个新的本地路径（留给自己的可玩工程），第一次先 `prepare`，再 `play`。现有普通 Unity 工程不能被这个脚本覆盖。macOS 的 Unity/Bee 使用长度有限的本地域套接字；若 shell 的 `TMPDIR` 很长，可把 `DUNGEON_SHORT_TMP` 设为一个已有、可写的短临时目录（例如 `$(getconf DARWIN_USER_TEMP_DIR)`）。

```bash
export DUNGEON_UNITY_PROJECT=/path/to/DragonDungeonViewer
bash client/dungeon-viewer/viewer.sh prepare
bash client/dungeon-viewer/viewer.sh play http://127.0.0.1:19120
```

## 谁读取哪份资产

1. 美术提供现有带骨架和动作的 FBX/GLB。示例用同一作者的两个原版发行格式交叉验证，**不重新绑骨、不手抄动画、不要求合并 Unity 的分离式动作 FBX**。
2. 接入者维护独立映射：哪些骨骼算受击/攻击部位、球半径、动作为何时生效。提取器自动解析骨骼父链、对象变换、动画栈和时间并烘焙为右手 Y-up 米制包。换动画后重新执行命令，不需要手工复制每一帧。详见[工具和格式边界](../../tools/battleasset/README.md)。
3. Go 的 `gameplay/battleasset` 校验包、插值并提供单次招式的命中账本。`infra/physics/jolt` 和 `service/dungeon` 不处理网格、贴图和 Unity 动画。限定力驱动的动态尾节会被柱阻挡；命中取 Jolt 步前步后的实际球心，而不是只测试动画目标。球扫近似离散子步间的弦，不是求解器内部曲线。
4. Unity 渲染原装蒙皮龙，采样动画并接收权威状态。在线验证用 HTTP/JSON 和五个本地席位，监听限制在 loopback，仅用于验证；不是生产 Gate 协议。动画和 Jolt 实际姿态能否对齐，应分别检查未经物理覆盖的采样基准和碰撞后的显示结果。

## 分层验收

- **原生/副本：** 无标签时建场明确失败；原生模式检查独立世界、约束和力、接触与容量、代际销毁和关闭。可向不同副本分配不同 worker 数，但本示例不证明单房多核加速比。见[副本 API](../../service/dungeon/README.md)。
- **离线：** 同一龙、同一动作、同五个角色探针仅增减一根柱。空场应命中保护目标，柱场不应命中，至少一个其他目标仍被命中。还须有真实接触与相同尾节在两场的实测位置差。见[来源、许可、映射与复跑](../../scripts/jolt/testdata/dragon/README.md)和[双场宿主](../../scripts/jolt/dragon-drill/README.md)。
- **联机：** `dungeon-host` 接收玩家意图，服务器推进时钟和物理、计算生命值；第六席被拒绝。五个探针、五个 HTTP 会话、一个 Unity 进程的五会话、五台机器真人联机是不同层级，不能互相替代。该演示不含跨机部署、容灾、房间发现、生产吞吐承诺或完整游戏内容。

## 本地实测基线

macOS arm64，Jolt v5.3.0，Blender 5.2.1，Unity 6000.3.12f1。用全新的 Unity 工程跑 `verify-dragon.sh ... --unity`：直接从 `Dragon@TailSweep.fbx` 重新提取的包与仓内样本逐字节相同；Unity 全段 109 帧、12 个部位与烘焙包对照，最大位置差 0.000135 m。一个真实 Editor Play Mode 进程建立了 5 份不同的会话，五端均收到五席状态、实际移动并发送攻击，观察到同一 Boss 血量从 100 降到 60。扫尾时接触柱子，客户端的蒙皮使用了 Jolt 关节校正；不是动画回放或五台设备。独立的 Go HTTP 实测另覆盖第六席拒绝和退场。此项只验证这场功能链路，不是调度性能基准。
