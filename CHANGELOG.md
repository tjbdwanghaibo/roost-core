# Changelog

本文件仅保留当前上线版本基线及后续发版记录，完整提交历史请查阅 Git。

## [Unreleased]

- **新生成工程的 `roost doctor` 不再误报 Dual 保留段**：嵌入 TCP 用一个空的 `closed` 段封住 `player_access.tcp.dual`，`config-reads` 检查把它当成“声明了没人读”，新工程一生成就 FAIL。保留段没有值、段下的键一律被拒绝，现在不要求被读；不带 `closed` 的空段和有字段的段照旧检查。见[工程生成器](codegen/docs/PROJECT_GENERATOR.zh-CN.md)的 doctor 检查表。
- **实体 Kind 重复在编译期报出**：生成的 `internal/registry/generated.go` 把每个实体的 Kind 常量列进一个 `switch`，两个实体取值相同时工程编译失败（`duplicate case …`），不再等到启动注册 panic `duplicate entity builder`。取值由编译器按构建目标计算，覆盖 ID 扫描求不出值的写法（前向引用、按平台声明的常量）。不改标记写法，也不新增必填项；DAO 声明的伴生撞了主实体时，给主实体标记写 `id=` 后重新生成即改号。见 [DAO 声明的伴生](docs/core/dao-entity-relations.md)。
- **开房间（Lobby / Relay）**：新建大厅工程独立部署 Rank，只有大厅业务通过内部 RPC 使用，不新增玩家榜单接口。另补[游戏层发送规则](docs/networking/relay.md#4b-游戏层发送准则)，区分可覆盖状态和不能跳过的事件，不改 Relay 协议或 SDK。
- **DualConn（原生 KCP + RD05）**：
  - Gate Dual 经 RH04 协商 RD05 紧凑编码（兼容 RD04）并保留 RM01 换网恢复与可选 QUIC 入口，底层采用原生 KCP 确认与重传（详见 [Gate Dual 传输设计与接入](docs/networking/gateway-dual-transport.md)）。
  - 移除实验性小包冗余、快 ACK 及临时 KCP 调参 Go/C/C++ ABI 与 YAML 配置，不做静默降级；使用过开发版接口的客户端与配置须删除旧调用并重编（详见 [迁移与分玩法验收](docs/networking/kcp-native-room-lockstep.md)）。
- **WorldTBS（不跨重启续战 + 技能战役 + 可选持久 owner）**：
  - 移除 `FileStore` / `OpenFileStore` / `PendingPlans` 等旧账本与跨重启恢复接口，改由 `worldtbs.FreshBattleUnits` 从实体当前权威状态新建交战。
  - 新增 `SkillCombatV1` / `SkillCombatV2`、`gameplay/worldtbs/skillbattle`、`gameplay/worldtbs/skillcast`、可选持久模块 `worldtbs_owner`（内置业务模块现共 56 个）与显式 C3 内存候选入口（详见 [WorldTBS 手册](docs/gameplay/world-tbs.md)）。
  - `framework/app` 新增 `ErrDrainIncomplete` 停机排空约束，用于显式表达输入关闭但排空未完成。
- **文档中心**：按读者动线重组，完整入口见 [docs/README.md](docs/README.md)。

## [v1.62.0]

当前稳定发行版，最低兼容框架版本 `v1.62.0`（`v1.61.0` 已在 `go.mod` 中 `retract`），要求 Go `1.27+`（macOS / Linux）。

- **核心与能力**：App 生命周期、Nest 三池调度与 Await、DataEngine 递归增量持久化与分级 WAL、EntitySync / Lockstep / 原生物理房（RP4 / Level schema 3 / ABI 4）、Remote Entity / Mirror、JetStream Saga、Gate（TCP / WebSocket / Dual）、13 个领域服务、55 个业务模块（`[Unreleased]` 新增 `worldtbs_owner` 后共 56 个）与 3 套配方、Go / C# / Unity / TS / C++ 客户端 SDK 及 `roost` 代码生成器。详情见 [README](README.md) 与 [全量能力清单](docs/reference/capabilities.md)。
- **升级注意**：
  - 当前生成器产出的 DAO 声明伴生代码依赖 `roost-core >= v1.62.0`。
  - 物理房间升级至 RP4 / ABI 4 时须同步重建原生 PhysX 库、关卡文件与客户端。
  - `lockstep.snapshot.bytes.total` 与 `lockstep.snapshot.failed.total` 新增 `transfer` 标签（`recovery` / `download`）。
  - 新生成工程默认启用 `mongo.database_prefix`；已有线上工程升级时保持 `""` 或先停写排空 WAL 后再迁移。
