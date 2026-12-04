# Roost 框架手册

这里是 Roost 框架各模块说明的总目录。你想知道某块能力怎么用、为什么这样设计、有什么限制，或者要改框架代码时先找到对应源码，都从这里进。

第一次接触框架，先读[入门手册](../GETTING-STARTED.md)。想知道 core 有没有某项能力、怎么接入、有没有现成参考，查[能力清单](CAPABILITIES.md)。生成器标记、字段选项、默认值和组合限制，按声明位置查 [Roost 标记与字段 tag 手册](../../codegen/docs/TAGS.zh-CN.md)。版本变化看 [CHANGELOG](../../CHANGELOG.md)。

## 怎么读模块文档

下面每个模块都有两篇：

| 篇 | 讲什么 | 什么时候读 |
| --- | --- | --- |
| 设计与使用 | 职责、用法、状态与限制 | 先读这篇 |
| 实现与源码 | 契约、逐包源码和回归测试入口 | 要定位或修改代码时再读 |

## 按玩法学框架

如果你准备用 core 写游戏服务端，想先看一条完整业务怎样落到框架上，先读[入门手册](../GETTING-STARTED.md)，再从下表挑一份。第一次学建议从 SLG 开始。

每份手册分两部分。第一部分是学习：框架怎么用、为什么这样设计、阅读顺序和能编译的示例。第二部分是验收：每个脚本证明什么、不证明什么，以及怎么自己跑。学习时只读第一部分就够了。

| 手册 | 内容 |
| --- | --- |
| [SLG](SLG-INTEGRATION.md) | 从模块分工讲起。用建造、行军、取消退款、离线收益、两名玩家抢地的生成工程，讲 Entity、DAO、Nest 和实体定时器怎么接。再讲跨服联盟活动：哪些框架已有、哪些业务要做、哪些框架没有；联盟权威放进 Remote 托管实体并交接 owner；Interest 来源归并，以及先停发布再读权限的视野；活动贡献意图补报、阶段屏障和原服奖励义务；Player 永久到账和 SIGKILL 恢复；普通 Bus RPC 不传调用方期限，接收端要自己限时。最后给出排行、邮件、商城等路线的源码入口和通用接入原则 |
| [MMORPG](MMORPG-INTEGRATION.md) | 四种状态各归谁。组队、托管交易、战斗与 Buff 的生成工程，同进程多地图切换与重连，静态 sid 跨服赠礼。验收部分讲真实 WAL / Mongo 下的正常停机两进程恢复、SIGKILL 崩溃恢复（定时器经驱动投递循环），以及双 sid 起栈步骤 |
| [MOBA](MOBA-INTEGRATION.md) | 局内状态和局外事实的分工，匹配成局的幂等语义。Lockstep 的输入准入、冗余广播、断线追帧、历史窗口和分歧检测，服务器参考模拟判胜负后的多实体结算。5v5 三路夹具，加上比赛目录、先提交后广播的持久对局、battle host 代际与交接、原服奖励回执。验收部分讲真实 loopback KCP 收敛、真实 WAL / Mongo 两进程结算恢复、活动对局 SIGKILL 后从 WAL 续赛，以及同机五进程下的 NATS 宿主交接和奖励重投 |
| [卡牌 RPG](CARD-RPG-INTEGRATION.md) | 配置按值捕获与热更，抽卡保底和养成的幂等序号账本，开局多实体事务与属性生成，服务器权威回合，持久回合定时器（离线只补一回合）与领奖。验收部分讲 strict WAL 还没投影时 SIGKILL 后的冷加载：驱动在加载后补触发一回合，第三个进程重试也不会重复发奖 |
| [合作塔防](TOWER-DEFENSE-INTEGRATION.md) | 四人共享一个房间实体。共享金币建塔，阻路校验和命令序号在同一事务里。准备屏障，按期开波。服务器一步步推进战斗，每次触发只算一步，框架不追帧。基地胜负和多实体团队领奖。验收部分讲第一波进行中、strict WAL 还没投影时 SIGKILL，之后完整恢复怪物和塔，驱动投递循环补触发一步并打完三波，第三个进程重试不会重复发奖 |
| [合作生存撤离](SURVIVAL-EXTRACTION-INTEGRATION.md) | 局内物资只在探险实体里换手。永久资产只经过两个多实体事务跨到 Player：入场扣费和撤离兑付。讲共享采集、制作预扣与背包容量、死亡掉落与拾取竞争、撤离读条与封存清单、整局物资守恒校验。一个定时器节点取最早期限，一次触发处理全部到期事件，环境伤害只算一次。验收部分讲制作和撤离都在途时、strict WAL 还没投影就 SIGKILL，之后完整恢复，驱动投递循环补触发一次并按期收局，第三个进程重试不会重复扣费或兑付 |
| [合成休闲](MERGE-CASUAL-INTEGRATION.md) | 单人玩法的状态都归 Player。服务器重新执行离线上传的命令批次：整批原子，处理序号和存档版本冲突，设备代际接管，按原身份查回执。按服务器时间惰性恢复体力。限时挑战用持久定时器，由服务器判胜负。还有模拟的签名广告回调和永久到账账本。验收部分讲 strict WAL 还没投影时 SIGKILL 后的冷加载，迟到的期限只判负一次，第三个进程重试不会重复到账 |
| [放置模拟](IDLE-SIM-INTEGRATION.md) | 多工坊生产队列在入队时冻结工时和投入。离线收益只在最后一条有效命令之后的有界窗口内，按区间一次积分，处理倍率分段、余数、封顶和待领格满暂停。唤醒定时器准点走 Nest 消息，离线只补一次。仓库、出售、订单和 UTC 每日奖励都有永久回执。验收部分讲 strict WAL 还没投影时 SIGKILL 后的冷加载，驱动只投递一次、只积分到原窗口，第三个进程重放不会重复结算 |
| [自走棋](AUTO-CHESS-INTEGRATION.md) | 一局一个权威实体，管八席共享卡池、商店和经济。成局时冻结配置和服务器种子。每席有命令序号和连接代际，接管后旧连接被隔离。准备和战斗阶段的定时器每次只推进一个阶段，离线只补一次。确定性战斗，轮空、淘汰与排名，按排名的多实体领奖，按观察者裁剪的视图。验收部分讲八人战斗冻结后 SIGKILL 的冷加载，驱动投递循环续完整局，第三个进程重试不会重复发奖 |
| [实时派对房间](PARTY-ROOM-INTEGRATION.md) | 2～8 人的短局房间。service/match 负责成局，service/session 负责进房和重连。房间实体心跳（100ms）按业务时间推进回合，持久期限兜底强制结算。`policy.Group` 把同一份记分板推给全体成员。还讲输入去重、人满、房主转移、断线宽限，以及多实体领奖后归还座位并销毁房间。框架没有的部分见手册第 8 节“框架没有什么” |

## 核心模块：Nest、DataEngine、Sync

| 模块 | 设计 | 实现 |
| --- | --- | --- |
| Nest 调度与实体 | [设计与使用](guide/02-nest-entity.md) | [实现与源码](impl/02-nest-entity.md) |
| DataEngine 持久化 | [设计与使用](guide/03-dataengine.md) | [实现与源码](impl/03-dataengine.md) |
| Sync、Lockstep 与客户端 | [设计与使用](guide/04-sync.md) | [实现与源码](impl/04-sync.md) |

想判断一次回复失败时事务是否可能已经提交、能不能重试，看 [Nest 设计篇](guide/02-nest-entity.md)第 6 节“回复错误判别”里的判别表。

围绕这三块的专题：

| 专题 | 内容 |
| --- | --- |
| [Nest 三池与 Await](NEST-AWAIT.md) | 用 Kind 选择长短业务池，共享目标顺序，I/O 查询与匿名恢复，配置和迁移 |
| [Nest 消息热路径优化](NEST-OPTIMIZATION.md) | 分组预分配、上下文、临时存储和前驱边等六项局部优化。目标视图缓存与指标预绑定没有实施。附同机测量数据 |
| [DataEngine 递归增量持久化](DATAENGINE-INCREMENTAL-PERSISTENCE.md) | DataEngine 的更新粒度，以及怎么验证 |
| [网络体验：时间、调度、预测与诊断](NETWORK-EXPERIENCE.md) | Gate 校时，C# / native 的有界插值与预测，按连接状态的发送预算，Sync、socket 和客户端各阶段的关联 |
| [Interest 的 Block AOI 与手写空间组件](INTEREST-BLOCK-AOI.md) | 接在正式提交门上。支持多块被观察、有界事实队列、并行计算观察者和内容发布屏障。不同参数下的性能数据见 [Gate AOI 性能报告](../performance/GATE-AOI.md) |
| [Chunk 同步与原生 PhysX](CHUNK-PHYSICS.md) | 可选的原生 CPU 物理后端，Nest 提交瞬态物理结果，区域基线与增量，本地 Unity 双视图检查。正式装配方式见 [物理房间 service](PHYSICS-ROOM-SERVICE.md) |
| [大世界回合战斗 WorldTBS](WORLD-TBS.md) | 按战线并行计算，按战区归并。多方野战和攻城共用一个单进程内核。不接管 CellWorld，也不接管全局时钟 |
| [实体 AI 的决策树、行为树与选策接线](AI-DECISIONS.md) | 用同一份权威输入产生有序意图，复用跨拍的执行策略。另有一篇[与关卡规则逐步对照](AI-DECISION-VS-LEVEL.md) |
| [通用 LevelComponent](LEVEL-COMPONENT.md) | 多阶段 / ECA 与变量作用域，接入 Nest 事务、宿主时钟和外部动作回执。包含 UGC / PvE 配置和正式的生成消费者 |

## 次核心模块：Service、Codegen、Wiring

| 模块 | 设计 | 实现 |
| --- | --- | --- |
| Service 领域能力 | [设计与使用](guide/09-services.md) | [实现与源码](impl/09-services.md) |
| Codegen 与工程工具 | [设计与使用](guide/12-codegen.md) | [实现与源码](impl/12-codegen.md) |
| Wiring 装配 | [设计与使用](guide/13-wiring.md) | [实现与源码](impl/13-wiring.md) |

相关专题：

| 专题 | 内容 |
| --- | --- |
| [玩家协议处理教程](PLAYER-ACCESS.md) | 用 demo 的穿戴装备讲协议定义、Controller、生成的 Sender 和 Nest handler，并区分网络会话和 Session 运行服务 |
| [Controller 生成与 Sync 局部优化](SYNC-OPTIMIZATION.md) | 自动补齐业务骨架的边界，以及 Flush、AOI、Relation、Lockstep 的实现和同机基准 |
| [网关与独立 Gate](GATEWAY.md) | 嵌入式 Gate 和独立 Gate 的正式接入方式与 API |
| [Gate TCP / KCP 双链路](GATE-DUAL-TRANSPORT.md) | Session / Link / 有序通道、故障续传与快照依赖、客户端接入；末尾附 TCP / Hybrid 弱网对比 |
| [Gate 实现契约](GATEWAY-IMPLEMENTATION.md) | 目录结构、绑定身份、NATS 转发、统一发送、Nest / Sync 接线。Gate / Game、MessagePack、广播和 Sync / Lockstep 都已实现 |
| [包目录与职责边界](PACKAGE-REORGANIZATION.md) | Framework / Infra / Gameplay / Service / Wiring 的分类，Session 的含义，运行实现为什么移出接线层，便捷接入方式 |

## 其他模块

| 模块 | 设计 | 实现 |
| --- | --- | --- |
| 总览与端到端设计 | [设计与使用](guide/00-overview.md) | [实现与源码](impl/00-overview.md) |
| App 与生命周期 | [设计与使用](guide/01-app-lifecycle.md) | [实现与源码](impl/01-app-lifecycle.md) |
| Remote Entity 与 Mirror | [设计与使用](guide/05-remote-mirror.md) | [实现与源码](impl/05-remote-mirror.md) |
| Saga 长事务 | [设计与使用](guide/06-saga.md) | [实现与源码](impl/06-saga.md) |
| 配置、数据表与热更 | [设计与使用](guide/07-config.md) | [实现与源码](impl/07-config.md) |
| 游戏技能、战斗与空间 | [设计与使用](guide/08-skill.md) | [实现与源码](impl/08-skill.md) |
| 时间与定时器 | [设计与使用](guide/10-time.md) | [实现与源码](impl/10-time.md) |
| 观测、安全与运维 | [设计与使用](guide/11-observability.md) | [实现与源码](impl/11-observability.md) |
| 其他包与公共基础设施 | [设计与使用](guide/14-foundation.md) | [实现与源码](impl/14-foundation.md) |

## 专项契约参考

| 文档 | 内容 |
| --- | --- |
| [业务执行模型](RUNTIME_EXECUTION_MODEL.md) | 玩家请求、Entity 互斥、跨 Entity 命令和基础设施依赖怎么承接 |
| [Nest 事务与 WAL](NEST_TRANSACTION_WAL.md) | Nest 事务、WAL 与 Outbox：失败回滚、多实体原子提交、可选严格刷盘、崩溃后顺序恢复 |
| [Pipelined 提交](NEST_PIPELINED_COMMIT.md) | pipelined 提交模式 |
| [Entity Sync](ENTITY_SYNC.md) | 实体同步契约 |
| [DAO 的 PB 增量同步与客户端接入](DAO-SYNC-PROTOBUF.md) | DAO 的 protobuf 增量同步，以及客户端怎么接 |
| [Remote Entity](REMOTE_ENTITY.md) | 跨进程实体 |
| [DAO 声明的伴生、managed 与 Mirror](DAO-ENTITY-RELATIONS.md) | 在 DAO 上声明附属 Entity：身份规则、自动生成和生命周期。手写的伴生和它的锁域、合分见 [Entity 伴生](ENTITY-COMPANIONS.md) |
| [Saga](SAGA.md) | 跨多个独立事务域的长事务 |
| [业务 schema 变更操作手册](SCHEMA-MIGRATION.md) | 停写、备份、转换、校验、切换版本、回退。附 demo 离线迁移示例和真实 Mongo 演练 |
| [静态 Player 跨机迁移参考流程](PLAYER-MIGRATION.md) | 按 sid 搬机的每一步、用到的现有能力和检查点，附 demo 检查工具和本机演练 |
| [指标与告警清单](OBSERVABILITY.md) | 指标和告警 |

## 房间、地形与更多玩法

| 文档 | 内容 |
| --- | --- |
| [物理房间 service](PHYSICS-ROOM-SERVICE.md) | 固定 owner 的瞬态房间，Nest 提交，Chunk 与 Gate 接线，容量和生命周期边界 |
| [大厅服 lobby](LOBBY.md) | 开房间联机用。HTTP 建房、列房、加入，Redis 房间目录，签发 relay 令牌 |
| [relay 转发服](RELAY.md) | TCP / WebSocket 转发，只读帧头、不解析载荷，支持换 host |
| [可编辑地形底座 gameplay/terrain](../../gameplay/terrain/README.md) | 2.5D 高度场的块坐标（世界单位是厘米），原始地形包的格式与读写，地形视图（原始块加覆盖块）的并发契约和整数定点查询，笔刷（抬高、降低、整平、改材质）的纯整数计算 |
| [回合 PvP、合作 Roguelike、异步社交经营](SESSION-GENRES.md) | 三类玩法，各有正式生成工程，包括公共的 Robot 网络用例。边界和命令见手册 |
| [Robot](ROBOT.md) | Robot 的统一接入，13 类玩法的生成验收，负载测试和报告怎么读 |

lobby 和 relay 用于房主客户端做 host 的开房间联机，工程里可以没有 game。生成工程用 `roost add lobby`、`roost add relay` 托管它们，或者直接用 `roost project new -template lobby` 起一个托管 account、lobby、relay 和独立 rank 的工程。排行榜仅供大厅业务通过内部 RPC 调用，不对玩家开放。用法见 `roost help lobby`。

`gameplay/terrain` 只提供地形底座。`TerrainChunk` 实体、编辑事务和同步在 game-demo 模板里。

## 其他入口

| 想找的 | 看哪里 |
| --- | --- |
| 性能报告和复跑方法 | [性能文档](../performance/README.md) |
| 全部 Go 包和它们的职责 | [包索引](PACKAGES.md) |
| 写技能和战斗 | [游戏 Skill 专项手册](../skill/README.md) |
| 客户端怎么接 | [客户端接入](../../client/README.md) |
| 生成器入门 | [Codegen 入口与快速上手](../../codegen/README.md) |
| 生成器命令和标记 | [命令与标记参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) |
| 项目生成器 | [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md) |
| 示例工程 | [game-demo 模板](../../demo/README.md)、[功能逐项说明](../../demo/WALKTHROUGH.md) |
| 现成业务单元（货币、签到……）和写法约定 | [业务模块](../../modules/README.md)，用 `roost module add` 安装 |

## 限制

- 原生 PhysX 后端在 Linux amd64 上做过原生构建和功能验证，但多房间负载、内存和长时间运行的数据只在 macOS ARM64 上测过。在 Linux 上部署前请自己复测。
- 独立 Gate 的功能在本机通过，但性能和多进程、跨机场景还没有完整验收。上生产前请按自己的部署做压测。
- 实时派对房间这条路不支持 >20Hz、固定步长、UDP 接入和房间跨机接管，也没有房间同步生成器。动作或物理对抗类玩法改用 Lockstep（见 MOBA 手册）或物理房间 service。
