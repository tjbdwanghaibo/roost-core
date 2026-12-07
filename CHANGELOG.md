# Changelog

本文件仅保留当前上线版本基线及后续发版记录，完整提交历史请查阅 Git。

## [Unreleased]

## [v1.63.0] - 2026-12-07

**本版生成器的最低 core 为 `v1.63.0`。** 新工具不支持继续钉旧 core 生成玩家接入和 WorldTBS 等新模板；保留旧工程请同时固定 `v1.62.0` CLI、core 和配套 SDK。主动升级时先复制工程、备份数据，确认目标正式版本可从使用的代理取得后再执行。

- **Saga 回执过窗不重做**：若一笔操作可能已生效，但已有记录不能证明它仍在去重保护期内，协调器停在可查询的 `ManualRequired`，不重签、不自动冲正。参与方仍可回放有效旧回执；已签发而没有历史窗口的旧命令无回执时不再执行。先停旧派发、排清在途，统一升级消费者、核对 TTL 索引后再启用新协调器；不能把新旧执行者混跑当作安全迁移。见 [Saga 失败与人工处理](docs/core/saga-reference.md#失败人工处理重开与强杀恢复)。

- **分区场景的连接接替**：玩家有历史准入水位后，无连接 `Enter` / `EnsureEntered` 返回 `cellworld.ErrSessionRequired`；用 `AdmitSession` 带连接重入，查状态用 `BaseStateOf`。新生成的 game-demo 只向当前进场的连接发新场景帧，接替前已入队的帧不能撤回。旧连接可继续其他业务；不改变 Gate 原有的同一登录 SessionID 替换规则。已有工程须同步更新框架与对应场景接线，仅升级依赖不会改写已生成的业务文件。

- **历史锁步账本验收**：`inspect_ls5.py --check` 分开报告玩家实际应用的帧和连接到采集截止的健康状态。已确认失败、证据不足不再能通过自动验收；不带此选项仍是诊断模式。这不是对现行传输的新一轮百人压测。
- **查询与运维工具**：Saga 列表在翻页间清理或更新记录时，同一 ID 不会重复占位；不是跨页快照。生成的 `sidmove players` 核对前后完整玩家集合，并拒绝用输出覆盖待比较的基线。
- **配置与生成实体**：托管 account 的预检会检查启动同样要求的游戏目录，以及实际选择声明配置的协作者；不改变登录政策和 `--keys-only` 的范围。新生成的实体在组件初始化失败时标记该未发布实例，让定时器在到期检查时将它淘汰，避免反复投递。旧工程需要重新生成对应构造代码才能取得该修复。
- **移动与锁步观测**：普通网格 Terrain 检查斜向线段实际穿过的格，阻挡停点与 Surface 的移动预算不变。手动剪历史使取回的恢复快照失效时，失败指标按一次取回记录，不改变恢复或下载行为。

**升级是整套部署的主动选择。** 旧代码、旧存档或插件不能升级时，保留原源码、依赖、工具链、数据库/日志目录及备份，由项目方自行维护。本版不自动转换旧格式，不要求旧客户端连接新版服务。新旧服务分池、存储与消息命名空间隔离；新版开始写入后，不要让旧服务直接回读新数据。

**继续使用 v1.62.0 不需要升级。** 已部署的旧服和 SDK 可保留原组合。要让下次生成和构建也停留在旧版，将 `roost.yaml` 的 `versions.core`、生成 Makefile 的 `CORE_VERSION` 和 CI 中实际调用的 `roost` 固定为 `v1.62.0`，保留原 `go.mod` / `go.sum` 并核对构建最终选择的 core。不要在留版 CI 中调用 `cmd/roost@latest` 或自动合并依赖升级 PR；SDK、Unity 绑定及 Native 插件也使用同一发行版的工件。不承诺跨版本混部。

**主动升级普通生成工程：** 在独立副本备份并记录原 `roost.yaml`、业务文件、`go.mod/go.sum`、SDK/插件与数据快照。目标版本实际发布后，用该版本的 CLI（不是旧 CLI，也不是 `@latest`）先执行 `project upgrade --root . --dry-run -core <目标版本>`，审阅变更后再去掉 `--dry-run`。核对业务文件、数据目录和实际选中的 core，完成构建与业务验收后再切流量。正式升级不靠本地 `go.work` 隐式替换已发布依赖。如果依赖解析失败或项目依赖下列不支持的旧接口，不要用半升级的副本上线；保留原部署。不承诺新库的写入可以无损倒灌回旧库。

**保留已发布入口：** C++ `roost::client::connect(address, port, ticket)` 仍是唯一的三参 TCP 成员函数；新 Dual 用 `connect_dual`。Go `lockstep.NewTCPSender` 保留五参，用于原有的同一条有序 TCP/WebSocket 流。使用分开的实时/恢复通道（包括 Dual）必须选择 `NewTCPSenderWithFlush` 并接入真实可靠写屏障，让恢复尾帧先到再接实时帧。新生成的 battle 已这样接线；不要把旧工程切到分通道却仍沿用单流假设。

**生成器的版本错误：** 正常 `project upgrade` 在暂存副本中核对 Go 实际选中的 core，再一并提交生成文件和依赖。代理落后、拿不到最低版本时退出且不改变原工程。`--skip-deps` 不解析依赖，不构成已发布版本验收；普通 `project sync` 不等于事务升级，其依赖阶段失败前模板可能已经同步。

**定制 Go 代码的编译检查：** 如果曾按字段位置构造 `gateway.TCPConfig`、`client/relay.Options` 等公开结构体，改写成带字段名的字面量；新字段改变了按位置构造所需的参数。`lobby.GameRule`、`lobby.RedisRooms`、`lobby.Relay` 和 `wiring/relay.Advertisement` 的值现在不能作 map 键或直接用 `==` 比较。用业务已有的稳定 ID 作键，并按业务语义比较所需字段；不能修改的项目继续整套留版。

**配置文件发现：** 间接依赖 `locafero` 升到 `v0.12.0`，根模块不再需要原 `conc` 伪版本。框架按明确路径读配置，多个成功匹配项的顺序不变。业务自定义 Viper Finder 若并发依赖多处文件错误的返回顺序，需要注意：新版顺序查找，遇到第一个失败即返回。

- **新生成工程的 `roost doctor` 不再误报 Dual 保留段**：嵌入 TCP 用一个空的 `closed` 段封住 `player_access.tcp.dual`，`config-reads` 检查把它当成“声明了没人读”，新工程一生成就 FAIL。保留段没有值、段下的键一律被拒绝，现在不要求被读；不带 `closed` 的空段和有字段的段照旧检查。见[工程生成器](codegen/docs/PROJECT_GENERATOR.zh-CN.md)的 doctor 检查表。
- **实体 Kind 重复在编译期报出**：生成的 `internal/registry/generated.go` 把每个实体的 Kind 常量列进一个 `switch`，两个实体取值相同时工程编译失败（`duplicate case …`），不再等到启动注册 panic `duplicate entity builder`。取值由编译器按构建目标计算，覆盖 ID 扫描求不出值的写法（前向引用、按平台声明的常量）。不改标记写法，也不新增必填项；DAO 声明的伴生撞了主实体时，给主实体标记写 `id=` 后重新生成即改号。见 [DAO 声明的伴生](docs/core/dao-entity-relations.md)。
- **开房间（Lobby / Relay）**：新建大厅工程独立部署 Rank，只有大厅业务通过内部 RPC 使用，不新增玩家榜单接口。另补[游戏层发送规则](docs/networking/relay.md#4b-游戏层发送准则)，区分可覆盖状态和不能跳过的事件，不改 Relay 协议或 SDK。
- **开房间的可靠交付（DL1）修复**：Relay、Lobby 和 Go / TypeScript / C# 三个 SDK 一起改，升级时服务端和客户端一起换。线上格式没有新字段；说明见 [线上格式](docs/networking/relay-delivery-wire.md) 和 [大厅](docs/networking/lobby.md)。
  - 换主后成员不再停在追赶状态：SDK 确认新任期后重新发现各条流，从本地游标续读，并补发 relay 还没确认的 Applied。重复的 Applied 按累计确认回答；被移出组的流回 `reset` 边界。
  - 候选恢复的权威尾部按连接的发送进度分页下发，上次检查点之后提交得再多也不会把候选当慢连接断开。候选可以在 `authority` 流上 Resume；恢复流上的 `gap` 不作废已经给出的追平边界。
  - 上行按 relay 的单帧上限分片（缺省 64 KiB）。Go 新增 `Options.DeliveryFrameBytes`，TypeScript 新增 `delivery.maxFrameBytes`，relay 改过 `max_payload_bytes` 时客户端要配成同一个值。基线上限的缺省值与 relay 的组装预算对齐。分片上行超过 5 秒只作废这一笔并回 `timeout`，连接保留。
  - 状态的 `After` 只能配具名的流和单席 Target，广播或组发布带 `After` 在 relay 和三个 SDK 本地都被拒绝。
  - 成员来源的账本额度按账号分份，一个成员用完自己的份额不再让全房提交失败；踢人会释放它的去重表份额，`capacity` 回执带上卡住的席位。超过一秒额度的发布回 `too_big`，不再是一直 `busy`。
  - 可接管房在新 relay 上恢复后，候选掉线或没按时 Ready 时等后来的席位，到 `empty_room_timeout` 才结束。扩展房还没有检查点时，主动转交在入口被拒，房主收到 `need_checkpoint`。
  - Lobby：会话房的 relay 一次没在发现里读到时不再关房，这次加入返回 `no_relay`（503，可重试）；验权遇到同样情形回可重试的 `unavailable`。`modes` 的玩法名不分大小写匹配，策略名只接受小写并在加载配置时检查。
  - SDK：Outbox 会提前拒绝部分可在本地判定的无效发布。入队不等于实际写出或服务端接受；C# 的部分角色、失效句柄仍到 Flush 才拒绝。TypeScript 接收队列合并同键的 Latest，放不下时按断线重连。TypeScript 和 C# 在换主、断线前已收到的帧按到达顺序交付完。C# 在可接管房收到 relay 停机后按重连策略回去。重连票据与房间身份不符时不再重试。
  - 账本镜像的格式标记改为 `DLJ2`，旧镜像不再读取：升级前已存在的可接管房不能在新版本上恢复。
- **DualConn（玩家 Gate 双栈）**：
  - 生成的独立 Gate 可在不同端口同时开启 KCP 和 QUIC；生成的嵌入式玩家接入支持 `player_access.tcp.quic`，其 `player_access.tcp.dual` 是空的保留段，不接受 KCP 监听配置。底层自行装配的 `gateway.TCPConfig` 不等于生成模板的配置项。独立 Gate 的 Dual 走 KCP：RH04 协商 RD05（兼容 RD04），双方协商 RM01 的 Hybrid 可换源接回原会话。可选 QUIC 入口用 TLS 1.3 认证 QUIC/UDP 与 TLS/TCP，支持新 UDP 路径验证和 Hybrid 的 TCP 续传；两种入口均复用玩家鉴权及 Binding，不跨 Gate 或进程重启迁移。见 [Gate Dual 接入与部署](docs/networking/gateway-dual-transport.md)。
  - Go Robot 选 `player-dual` / `player-quic`；C++、.NET 和 Unity 的 Dual 需配套原生插件。默认 `ROOST_WITH_QUIC=OFF` 保留 KCP；`ON` 增加 QUIC。ABI 仍为 2，旧插件可能缺新增符号，绑定与插件须配套更新；WebGL 继续走 WebSocket。见[插件构建](client/cpp/README.md#构建-quic-插件)。
  - RD05 不发保护副本、不捎带旧 KCP 段、不额外提前刷 ACK；原生 KCP 的 ACK/UNA、快重传与超时重传仍在。删除开发版 KCP 调参调用和 `kcp_tuning` 配置后重新构建。Room 须验双向输入与逐席应用状态，Lockstep 须验逐席连续权威帧、操作内容并单查上行；传输 ACK 不能代替业务交付。见[迁移与分玩法验收](docs/networking/kcp-native-room-lockstep.md)。
- **WorldTBS（不跨重启续战 + 技能战役 + 可选持久 owner）**：
  - 新版不提供 `FileStore` / `OpenFileStore` / `PendingPlans` 和旧文件账本续战，`SnapshotStore` 的新版契约还要求 `Finish`。依赖这些接口或仍有旧战局的项目，不要只升级 `go.mod` 或把旧账本目录交给新服；保留整套旧实现、原数据与备份，由项目方维护。不提供自动迁移器。`worldtbs.FreshBattleUnits` 只从已确认的实体状态**开一场新战斗**，不重放旧战局。
  - 新增 `SkillCombatV1` / `SkillCombatV2`、`gameplay/worldtbs/skillbattle`、`gameplay/worldtbs/skillcast`、可选持久模块 `worldtbs_owner`（内置业务模块现共 56 个）与显式 C3 内存候选入口（详见 [WorldTBS 手册](docs/gameplay/world-tbs.md)）。
  - `framework/app` 新增 `ErrDrainIncomplete` 停机排空约束，用于显式表达输入关闭但排空未完成。
- **文档中心**：按读者动线重组，完整入口见 [docs/README.md](docs/README.md)。

## [v1.62.0]

此节以已发行的 `v1.62.0` 标签为准。该版使用 Go `1.27.0`；标签中生成器声明的最低 core 为 `v1.61.1`，个别功能要求更高版本。`v1.61.0` 已在 `go.mod` 中 `retract`。

- **核心与能力**：App 生命周期、Nest 三池调度与 Await、DataEngine 递归增量持久化与分级 WAL、EntitySync / Lockstep / 原生物理房（RP4 / Level schema 3 / ABI 4）、Remote Entity / Mirror、JetStream Saga、玩家 Gate（TCP / WebSocket；Dual 属于后续开发）、13 个领域服务、55 个业务模块（`[Unreleased]` 新增 `worldtbs_owner` 后共 56 个）与 3 套配方、Go / C# / Unity / TS / C++ 客户端 SDK 及 `roost` 代码生成器。详情见 [README](README.md) 与 [全量能力清单](docs/reference/capabilities.md)。
- **升级注意**：
  - 当前生成器产出的 DAO 声明伴生代码依赖 `roost-core >= v1.62.0`。
  - 物理房间升级至 RP4 / ABI 4 时须同步重建原生 PhysX 库、关卡文件与客户端。
  - `lockstep.snapshot.bytes.total` 与 `lockstep.snapshot.failed.total` 新增 `transfer` 标签（`recovery` / `download`）。
  - 新生成工程默认启用 `mongo.database_prefix`；已有线上工程升级时保持 `""` 或先停写排空 WAL 后再迁移。
