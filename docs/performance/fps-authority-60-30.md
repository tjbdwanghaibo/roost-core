# 大地图 FPS：权威判定与按席同步 V1

**服务器决定发生了什么；AOI（兴趣区域）决定每个玩家该收到什么。** V1 是可复用的[单区权威房](../../service/fpsroom/)和真实 TCP 客户端，默认使用分档增量复制，不依赖 Jolt/PhysX。没有改动 Game/Gate、Relay 或现有物理房的默认路径。

| 问题 | V1 已实现 |
|---|---|
| 大场景 | 2,048 × 2,048 米单区地图。静态几何用包围盒层次索引（BVH）做碰撞查询；动态物体按 64 米格建复制索引，每个采样 tick 全房只建一次。Trace 不按射手的 AOI 裁剪：没同步给玩家的墙仍能挡住游戏子弹。 |
| 子弹 | 客户端只提交有序输入。即时命中由服务端做线段 Trace，最多回看 12 个模拟步，同时取当时的射手、目标和动态掩体。飞行弹体由服务端每步扫过前后位置，不只检查末端。重复输入不重复结算。 |
| 地形、房间、窗和箱子 | 地形是真实三角面；静态墙体可切换三角面或子盒查询，窗框留空洞。门、玻璃、箱子有独立形状与状态。打碎玻璃后，旁观者可以收到破窗状态，但不因此收到射手的私有回执或窗后敌人的位置。两种后端对同一批 4,096 条线段，最近命中对象和位置一致。 |
| 模拟与同步频率 | 权威游戏步目标 60 Hz，每两个完成步生成一次复制样本。本人、20 米内或有定向战斗授权的目标每次采样；温档 10 Hz，超过 60 米的冷档 2 Hz。空间 AOI 在 100 米进入、超过 110 米退出；可信战斗订阅可以超距，只授给指定观察者。升档、重入、生命值或交互状态改变无需等冷档周期。 |

静态地图不逐拍发送。可靠连接先收全量基线，之后只发对象 ID、变化字段和删除；对象的 `SourceTick` 只在**确实采样了该对象**时推进。写失败或队列满时断开该席，重连从新基线开始，不跳过一帧再沿用错误差量。见[复制协议](../../gameplay/fpsrep/README.md)。这里的 FPSR 是独立的高频姿态路径，不是把 EntitySync 的检查周期改成 30 Hz。旧 PhysX Room 仍是 50 Hz 模拟、最多 20 Hz 新投递；[旧探针](../../internal/authority6030probe/probe.go.txt)的[20 席](../../internal/authority6030probe/20-observers.json)与[80 席](../../internal/authority6030probe/80-observers.json)数据没有经过网络，不与下面的成绩混算。

## 80 席真实 TCP 对照

Apple M5、Go 1.27.3、`GOMAXPROCS=3`、关闭 CGO。每组 80 个真实回环 TCP 客户端，地图固定 80 名玩家和 24 个可变物体。两种布局各跑四种策略，预热 1 秒，计量 10 秒。为保证公平，移动输入在 owner 端按同一脚本重放；同布局四次的完整权威轨迹哈希相同。客户端统计实际解码的下行应用字节（含协议头，不含握手及 TCP/IP 头）；除数是**源端计量时长**，不是慢席排空积压所用时间。

| 同步策略 | 分散：5 组 × 16 人，kB/s/席 | 热点：80 人同楼，kB/s/席 |
|---|---:|---:|
| 全图 30 Hz、全量 | 99.69 | 99.69 |
| 只开 AOI，仍是 30 Hz 全量 | 20.01 | 79.53 |
| 同一 AOI、30 Hz 字段增量 | 8.14 | 30.28 |
| 同一 AOI、分档＋字段增量 | **5.31** | **30.28** |

**AOI 的收益取决于局部密度。** 分散时每席从 104 个对象减到 19 个，单开 AOI 省 79.93%，再加分档和增量共省 **94.68%**。按每个可见对象实际收到的新 `SourceTick` 折算，热/温/冷约 **30.00 / 10.01 / 2.03 Hz**。全员同楼时，每席仍要看 83 个对象，且全是热档；此时总节省 **69.62%**，主要来自增量，分档没有再省一个字节。

**到达频率与及时性分开验。** 不重复采样、不拿插值凑数；15 米内持续可见的玩家（含其他席）逐样本对照权威的位置、速度、HP 和 tick。正常回环的两个分档场景，各席均应用了 300/300 个不同源样本，均在对应槽位的 50 ms 宽限内；最长应用间隔分别为 **36.2 / 39.3 ms**。最慢席按实际首末应用时间折算分别为 **29.999 / 29.991 Hz**，不向上取整宣称公网保底 30 Hz。[八组原始数据](../../internal/fpsarenacheck/testdata/v1/direct.json)

**只限制第 1 席下行至 64 KiB/s**，其余 79 席不变，分散布局再测 6 秒。全图全量时，受限席最终收齐 180 个样本，但按时 **0/180**，最老样本约 4.27 秒，实际应用约 18.74 Hz；其余每席 180/180 按时。换分档增量，受限席与其他席均 **180/180 按时**。这里只模拟字节限带，没有注入丢包或 WAN 抖动。[全图限带](../../internal/fpsarenacheck/testdata/v1/cap-global-full.json) · [分档限带](../../internal/fpsarenacheck/testdata/v1/cap-tiered-delta.json)

冻结同一份 80 人场景另测单条 Trace，mesh 和子形状三轮均约 **1.14–1.21 μs/次**、0 分配；这是查询耗时，不包括游戏步、复制或网络，也不是持续射击负载的容量承诺。[查询基准](../../internal/fpsarenacheck/testdata/v1/trace.txt)

## 复跑与边界

```bash
# 独立演示服（仅回环）；启动后会输出本次运行专用的 watch 客户端命令
CGO_ENABLED=0 go run ./cmd/fpsarena serve -players 4 -trace proxy
# 同图、同输入，全图全量 / AOI 全量 / AOI 字段增量 / AOI 分档增量
CGO_ENABLED=0 GOMAXPROCS=3 go run ./cmd/fpsarena bench -players 80 -seconds 10
# 对单席下行限带；另以 -mode global-full 作同条件对照
CGO_ENABLED=0 GOMAXPROCS=3 go run ./cmd/fpsarena bench -players 80 -seconds 6 -layout spread -mode tiered-delta -seat1-kib 64
```

这不是跨进程分区、遮挡可见性或公网 SLA。全图全量仅作对照，不用于隐藏信息的正式对局。V1 没有客户端渲染/预测、正式账号与 TLS、离线事件重放；跨机 RTT、丢包、持续热点和长稳仍须单独验证。设计参考：[Valve 的服务端历史回溯](https://github.com/ValveSoftware/source-sdk-2013/blob/master/src/game/server/player_lagcompensation.cpp)与 [Riot 对模拟步和渲染频率的区分](https://www.riotgames.com/en/news/peeking-valorants-netcode)。
