# Roost 框架模块目录

DataEngine 更新粒度与验证：[递归增量持久化](DATAENGINE-INCREMENTAL-PERSISTENCE.md)。

本目录描述当前 main；最新发布版本与之后未发版的变化见 [CHANGELOG](../../CHANGELOG.md)，各功能版本的升级要求见 [docs/release](../release/README.md)。设计篇写职责、使用、状态与限制；实现篇给出契约、逐包源码和回归入口。

第一次接触框架，请先读 [入门手册](../GETTING-STARTED.md)。要按需求找“core 有没有这项能力、怎么接入、有没有现成参考”，查[能力清单](CAPABILITIES.md)。下面每组先读“设计与使用”；只有需要定位或修改代码时才打开实现篇的源码/测试目录。

[Roost 标记与字段 tag 手册](../../codegen/docs/TAGS.zh-CN.md)：按声明位置查询生成器标记、字段选项、默认值与组合限制。

## 学习文档：按游戏场景学框架

给准备用 core 写游戏服务端、想先看一条完整业务怎样落到框架上的工程师。先读[入门手册](../GETTING-STARTED.md)，再选一份手册；每份都分“学习”（框架怎么用、为什么这样设计、阅读顺序与可编译示例）与“验收”（每个脚本证明什么、不证明什么）两部分，学习时只读第一部分即可。

- [SLG 框架学习与验收](SLG-INTEGRATION.md)：从模块分工讲起，用建造 → 行军、取消退款、离线收益、两名玩家抢地的生成工程讲 Entity / DAO / Nest / 实体定时器的接法，跨服联盟活动的联合链路（框架已有 / 业务要做 / 框架没有的区分，联盟权威放进 Remote 托管实体并交接 owner，Interest 来源归并与先停发布再读权限的视野，活动贡献意图补报、阶段屏障与原服奖励义务，Player 永久到账与 SIGKILL 恢复，普通 Bus RPC 不传调用方期限时接收端自己限时），以及排行、邮件、商城等路线的源码入口和通用接入原则。第一次学建议从这份开始。
- [MMORPG 框架学习与验收](MMORPG-INTEGRATION.md)：四种状态的归属，组队、托管交易、战斗与 Buff 的生成工程，同进程多地图切换与重连、静态 sid 跨服赠礼的接法；验收部分含真实 WAL / Mongo 的正常停机两进程恢复与 SIGKILL 崩溃恢复（定时器经驱动投递循环）、双 sid 起栈步骤。
- [MOBA 框架学习与验收](MOBA-INTEGRATION.md)：局内状态与局外事实的分工，匹配成局的幂等语义，Lockstep 的输入准入、冗余广播、断线追帧、历史窗口与分歧检测，服务器参考模拟判胜负后的多实体结算；5v5 三路夹具加比赛目录、先提交后广播的持久对局、battle host 代际与交接、原服奖励回执。验收部分含真实 loopback KCP 收敛、真实 WAL / Mongo 两进程结算恢复、活动对局 SIGKILL 后从 WAL 续赛与同机五进程 NATS 宿主交接 / 奖励重投。
- [卡牌 RPG 框架学习与验收](CARD-RPG-INTEGRATION.md)：配置按值捕获与热更，抽卡保底与养成的幂等序号账本，开局多实体事务与属性生成，服务器权威回合、持久回合定时器（离线只补一回合）与领奖；验收部分含 strict WAL 未投影时 SIGKILL 后的冷加载、驱动在加载后补触发一回合与第三进程重试不重复发奖。
- [合作塔防框架学习与验收](TOWER-DEFENSE-INTEGRATION.md)：四人共享一个房间实体：共享金币建塔、阻路校验与命令序号同事务，准备屏障与按期开波，服务器一步步推进战斗（每次触发只算一步，框架不追帧），基地胜负与多实体团队领奖；验收部分含第一波进行中 strict WAL 未投影时 SIGKILL 后完整恢复怪物与塔、驱动投递循环补触发一步并打完三波、第三进程重试不重复发奖。
- [合作生存撤离框架学习与验收](SURVIVAL-EXTRACTION-INTEGRATION.md)：局内物资只在探险实体里换手、永久资产只经入场扣费与撤离兑付两个多实体事务跨到 Player；共享采集、制作预扣与背包容量、死亡掉落与拾取竞争、撤离读条与封存清单、整局物资守恒校验，一个定时器节点取最早期限（一次触发处理全部到期事件、环境伤害只算一次）；验收部分含制作与撤离都在途时 strict WAL 未投影 SIGKILL 后完整恢复、驱动投递循环补触发一次并按期收局、第三进程重试不重复扣费或兑付。
- [合成休闲框架学习与验收](MERGE-CASUAL-INTEGRATION.md)：单人玩法的状态都归 Player，服务器重新执行离线上传的命令批次（整批原子、序号与存档版本冲突、设备代际接管与按原身份查回执），按服务器时间惰性恢复体力，限时挑战用持久定时器、由服务器判胜负，模拟的签名广告回调与永久到账账本；验收部分含 strict WAL 未投影时 SIGKILL 后的冷加载、迟到的期限只判负一次与第三进程重试不重复到账。
- [放置模拟框架学习与验收](IDLE-SIM-INTEGRATION.md)：多工坊生产队列在入队时冻结工时与投入，离线收益只在最后一条有效命令之后的有界窗口内按区间一次积分（倍率分段、余数、封顶、待领格满暂停），唤醒定时器准点走 Nest 消息、离线只补一次，仓库 / 出售 / 订单 / UTC 每日奖励的永久回执；验收部分含 strict WAL 未投影时 SIGKILL 后的冷加载、驱动只投递一次且只积分到原窗口与第三进程重放不重复结算。
- [自走棋框架学习与验收](AUTO-CHESS-INTEGRATION.md)：一局一个权威实体管八席共享卡池、商店与经济，成局冻结配置与服务器种子，每席命令序号与连接代际（接管后旧连接被隔离），准备 / 战斗阶段定时器每次只推进一个阶段、离线只补一次，确定性战斗与轮空 / 淘汰 / 排名，按排名的多实体领奖与按观察者裁剪的视图；验收部分含八人冻结战斗后 SIGKILL 的冷加载、驱动投递循环续完整局与第三进程重试不重复发奖。
- [实时派对房间框架学习与验收](PARTY-ROOM-INTEGRATION.md)：2～8 人短局房间：service/match 成局与 service/session 进房 / 重连，房间实体心跳（100ms）按业务时间推进回合、持久期限兜底强制结算，`policy.Group` 把同一份记分板推给全体成员，输入去重、人满、房主转移、断线宽限，多实体领奖后归还座位并销毁房间；第 8 节列出框架没有的部分（>20Hz、固定步长、UDP 接入、房间跨机接管、房间同步生成器）。

## 核心三大模块

[网络体验：时间、调度、预测与诊断](NETWORK-EXPERIENCE.md)：Gate 校时、C# / native 有界插值与预测、连接状态发送预算、Sync / socket / 客户端阶段关联及验证边界。

| 模块 | 说明 | 实现 |
| --- | --- | --- |
| 核心：Nest 调度与实体（含[回复错误判别表](guide/02-nest-entity.md#6-回复错误判别是否可能已提交能否重试)） | [设计与使用](guide/02-nest-entity.md) | [实现与源码](impl/02-nest-entity.md) |
| 核心：DataEngine 持久化 | [设计与使用](guide/03-dataengine.md) | [实现与源码](impl/03-dataengine.md) |
| 核心：Sync、Lockstep 与客户端 | [设计与使用](guide/04-sync.md) | [实现与源码](impl/04-sync.md) |

[Interest 的 Block AOI 与手写空间组件](INTEREST-BLOCK-AOI.md)：已接入正式提交门，支持多块被观察、有界事实队列、并行观察者计算与内容发布屏障；无Guard业务回调/生成器改动。功能通过；不同参数下的15分钟性能结果见[性能报告](../performance/GATE-AOI.md)。

[Nest 三池与 Await](NEST-AWAIT.md)：Kind 选择长短业务池、共享目标顺序、I/O 查询与匿名恢复、配置和迁移；随 v1.26.0 发布。

[Nest 消息热路径优化设计](NEST-OPTIMIZATION.md)：分组预分配、上下文、临时存储和前驱边六项局部优化已实施；目标视图缓存与指标预绑定延期，包含同机证据及验证边界。

[Chunk 同步与原生 PhysX](CHUNK-PHYSICS.md)：可选原生 CPU 后端、Nest 瞬态物理结果提交、区域基线/增量，以及本地 Unity 双视图验收。当前正式装配与验证范围见 [物理房间 service](PHYSICS-ROOM-SERVICE.md)；Linux 运行尚未验收。

[大世界回合战斗 WorldTBS](WORLD-TBS.md)：按战线并行计算、按战区归并，多方野战与攻城共用单进程内核；不接管 CellWorld 或全局时钟。

[实体 AI 的决策树、行为树与选策接线](AI-DECISIONS.md)：用同一权威输入产生有序意图、复用跨拍执行策略；[与关卡规则逐步对照](AI-DECISION-VS-LEVEL.md)。

[通用 LevelComponent](LEVEL-COMPONENT.md)：多阶段／ECA 与变量作用域，接入 Nest 事务、宿主时钟和外部动作回执；包含 UGC／PvE 配置与正式生成消费者。

## 次核心模块

[玩家协议处理教程](PLAYER-ACCESS.md)：用 demo 穿戴装备说明协议定义、Controller、生成 Sender 和 Nest handler，区分网络会话与 Session 运行服务。

[Controller 生成与 Sync 局部优化](SYNC-OPTIMIZATION.md)：自动补齐业务骨架的边界，以及 Flush、AOI、Relation、Lockstep 的实现和同机基准。

[网关现状与独立 Gate 设计](GATEWAY.md)：嵌入与独立 Gate 的正式接入、已实施 API 与验证边界；新增能力随v1.25.0交付。

[Gate 实现契约](GATEWAY-IMPLEMENTATION.md)：具体目录、绑定身份、NATS 转发、统一发送、Nest/Sync 接线及验收条件，Gate/Game、MessagePack、广播与Sync/Lockstep已实施；本机功能通过，性能及多进程/跨机完整验收未收口。

[包目录与职责边界](PACKAGE-REORGANIZATION.md)：Framework/Infra/Gameplay/Service/Wiring 分类、Session 含义、运行实现迁出接线、便捷接入和同轮 Gate；目录与 Service/Wiring 拆分已实施并通过全仓验证；Gate 已随v1.25.0交付。

| 模块 | 说明 | 实现 |
| --- | --- | --- |
| 次核心：Service 领域能力 | [设计与使用](guide/09-services.md) | [实现与源码](impl/09-services.md) |
| 次核心：Codegen 与工程工具 | [设计与使用](guide/12-codegen.md) | [实现与源码](impl/12-codegen.md) |
| 次核心：Wiring 装配 | [设计与使用](guide/13-wiring.md) | [实现与源码](impl/13-wiring.md) |

## 总览、扩展与其他包

| 模块 | 说明 | 实现 |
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

## 维护入口

- [维护、升级、故障处理](../maintenance/README.md)
- [文档目录与维护规则](../maintenance/DOCUMENTS.md)
- [历史文档一致性核对（v1.24 基线）](https://github.com/tjbdwanghaibo/roost-core/blob/132ed79f689df01dc8df0ea3a44e9a768ee126d9/docs/maintenance/CONSISTENCY.md)
- [已知限制与待验证能力](../maintenance/KNOWN-LIMITS.md)
- [性能报告与复跑](../performance/README.md)
- [全部 Go 包映射](PACKAGES.md)
- [游戏 Skill 专项手册](../skill/README.md)
- [客户端接入](../../client/README.md)
- [Codegen 入口与快速上手](../../codegen/README.md) · [命令与标记参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)
- [game-demo 模板](../../demo/README.md) · [功能逐项说明](../../demo/WALKTHROUGH.md)
- [业务模块](../../modules/README.md)：`roost module add` 安装的现成业务单元（货币、签到……）与写法约定

## 专项契约参考

- [业务执行模型](RUNTIME_EXECUTION_MODEL.md)
- [Nest 事务与 WAL](NEST_TRANSACTION_WAL.md)
- [Pipelined 提交](NEST_PIPELINED_COMMIT.md)
- [Entity Sync](ENTITY_SYNC.md)
- [DAO 的 PB 增量同步与客户端接入](DAO-SYNC-PROTOBUF.md)
- [Remote Entity](REMOTE_ENTITY.md)
- [Saga](SAGA.md)
- [业务 schema 变更操作手册](SCHEMA-MIGRATION.md)：停写 → 备份 → 转换 → 校验 → 切换版本 → 回退，demo 离线迁移示例与真实 Mongo 演练
- [静态 Player 跨机迁移参考流程](PLAYER-MIGRATION.md)：按 sid 搬机的每一步、所用现有能力与检查点，demo 检查工具与本机演练
- [指标与告警清单](OBSERVABILITY.md)

[物理房间 service](PHYSICS-ROOM-SERVICE.md)：固定 owner 的瞬态房间、Nest 提交、Chunk 与 Gate 接线及容量/生命周期边界。

开房间联机（房主客户端做 host，可以不带 game）：[大厅服 lobby](LOBBY.md)（HTTP 建房 / 列房 / 加入，Redis 房间目录，签 relay 令牌）与 [relay 转发服](RELAY.md)（TCP / WebSocket，只读帧头、不解析载荷，换 host）。生成工程用 `roost add lobby`、`roost add relay` 或 `roost project new -template lobby` 托管它们（`roost help lobby`）；方案见 [FEATURE-2026-11-16-lobby-relay](../maintenance/FEATURE-2026-11-16-lobby-relay.md)。

[可编辑地形底座（gameplay/terrain）](../../gameplay/terrain/README.md)：2.5D 高度场的块坐标（世界单位厘米）、原始地形包格式与读写、地形视图（原始块 + 覆盖块）的并发契约与整数定点查询，以及笔刷（抬高 / 降低 / 整平 / 改材质）的纯整数计算；`TerrainChunk` 实体、编辑事务与同步在 game-demo 模板里（[方案](../maintenance/FEATURE-2026-11-08-editable-terrain.md)第 12、14 节）。

三类新增玩法：[回合 PvP、合作 Roguelike、异步社交经营](SESSION-GENRES.md)，各有正式生成工程，可运行场景分别为 10、10、9 个（含公共 Robot 网络用例）；边界与命令见手册。

Robot 的统一接入、13 类生成验收、负载与报告口径见 [Robot](ROBOT.md)。
