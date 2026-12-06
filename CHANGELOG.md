# Changelog

本文件仅保留当前上线版本基线及后续发版记录，完整提交历史请查阅 Git。

## [Unreleased]

**继续使用 v1.62.0 不需要升级。** 已部署的旧服和 SDK 可保留原组合。要让下次生成和构建也停留在旧版，将 `roost.yaml` 的 `versions.core`、生成 Makefile 的 `CORE_VERSION` 和 CI 中实际调用的 `roost` 固定为 `v1.62.0`，保留原 `go.mod` / `go.sum` 并核对构建最终选择的 core。不要在留版 CI 中调用 `cmd/roost@latest` 或自动合并依赖升级 PR；SDK、Unity 绑定及 Native 插件也使用同一发行版的工件。该路径不要求旧客户端连接尚未验收的新服务。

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
  - SDK：Outbox 入队时就拒绝句柄发不出去的发布，队列不再被一条发不出去的消息卡住。TypeScript 接收队列合并同键的 Latest，放不下时按断线重连。TypeScript 和 C# 在换主、断线前已收到的帧按到达顺序交付完。C# 在可接管房收到 relay 停机后按重连策略回去。重连票据与房间身份不符时不再重试。
  - 账本镜像的格式标记改为 `DLJ2`，旧镜像不再读取：升级前已存在的可接管房不能在新版本上恢复。
- **DualConn（原生 KCP + RD05）**：
  - Gate Dual 经 RH04 协商 RD05 紧凑编码（兼容 RD04）并保留 RM01 换网恢复与可选 QUIC 入口，底层采用原生 KCP 确认与重传（详见 [Gate Dual 传输设计与接入](docs/networking/gateway-dual-transport.md)）。
  - 移除实验性小包冗余、快 ACK 及临时 KCP 调参 Go/C/C++ ABI 与 YAML 配置，不做静默降级；使用过开发版接口的客户端与配置须删除旧调用并重编（详见 [迁移与分玩法验收](docs/networking/kcp-native-room-lockstep.md)）。
- **WorldTBS（不跨重启续战 + 技能战役 + 可选持久 owner）**：
  - 移除 `FileStore` / `OpenFileStore` / `PendingPlans` 等旧账本与跨重启恢复接口，改由 `worldtbs.FreshBattleUnits` 从实体当前权威状态新建交战。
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
