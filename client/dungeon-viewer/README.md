# Unity：五人龙巢权威模拟验证客户端

从仓库根目录按[Jolt Dungeon 接入与一键复跑](../../docs/services/jolt-dungeon.md)操作。默认读取仓内授权 FBX、独立动作和对应的战斗包，生成一个隔离的 Unity 6000.3.12f1 工程。使用真实回环 HTTP 连接 Go/Jolt，不在 Unity 内重演一遍碰撞。

- **玩：** `verify-dragon.sh ... --play`（完整路径见接入说明）。WASD 或方向键移动；空格攻击；滚轮缩放；Esc 离场；单人阵亡或击败 Boss 后按 R 满血重开。玩家用胶囊代替角色美术。C 显示实际部位球体；V 切换原动画与服务器姿态修正。橙红色柱表示该帧发生了原生接触。
- **自动验收：** `verify-dragon.sh ... --unity`。一次真实 Editor Play Mode 持有 5 个独立席位，不是 5 台设备。检查每席进入/移动/攻击和一致的队伍、Boss 受伤、柱接触、蒙皮修正与离场；HUD 显示权威 tick 和血量。
- **看真帧：** [权威蒙皮](../../docs/services/images/jolt-dungeon/unity-contact.png)和[同 tick 的碰撞球](../../docs/services/images/jolt-dungeon/unity-colliders.png)来自 Metal 相机实拍的游戏帧，不是原作者参考图或离线动画渲染。
- **采集：** 先生成工程，然后指定 `DUNGEON_UNITY_PROJECT` 和已编译的 `DUNGEON_HOST`，执行 `bash client/dungeon-viewer/with-host.sh capture`。脚本启动自有临时 loopback 端口，结束后回收服务。PNG 在生成工程的 `Artifacts` 目录；无 GPU 时改用 `smoke`，不要把无图形模式说成画面验证。

## 资产边界

`Dragon.fbx` 和 `Dragon@TailSweep.fbx` 来自[同一份作者发行包](../../scripts/jolt/testdata/dragon/README.md)。Unity 动作名 `TailSweep` 与源 FBX 栈名 `Dragon` 不同。生成器核对动作源哈希，客户端还核对整个服务端战斗包哈希，并对 109 个离线采样相位的 12 个同名骨原点进行验证。采样动作相位由服务器给出，不使用本地 Animator 时间裁定。该查看器的权威骨绑定目前要求碰撞球的偏移为零；提取器本身支持有偏移的代理。

本例不是正式线上传输、完整角色控制器或生产怪物 AI；仅验证真实模型接入、五席互动和局内碰撞/伤害。只为本机创建验证工程，不覆盖用户已有项目。
