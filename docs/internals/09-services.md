# 09 Service 领域能力

本篇覆盖全部 13 个领域服务（`service/*`）、服务 RPC 传输与路由层（`infra/network/servicerpc`）、服务指标（`infra/observe/servicemetrics`）以及与 `wiring/*` 的分层边界。日常接入见 [领域服务使用指南](../services/domain-services.md)、[大厅与转发指南](../networking/lobby.md)、[Relay 转发指南](../networking/relay.md) 和 [物理房间指南](../services/physics-room.md)。

## 1. 两层架构与 13 个领域服务全景

每个领域服务均拆分为**领域运行层（`service/<domain>`）**与**进程接线层（`wiring/<domain>`）**：
- `service/<domain>` 持有领域接口、数据模型、存储后端、运行循环及生成的传输文件 `*_rpc_gen.go`。
- `wiring/<domain>` 只负责读配置、构造 `Mod` / `ClientMod`、执行 `*_rpc_assembly_gen.go` 装配以及委托生命周期，不保留领域类型别名，也不在 Mod 中绕过领域逻辑重复执行写操作。

```mermaid
flowchart LR
  Caller[业务进程 / 上游服务] --> Client["wiring/<domain> ClientMod\n或本地 Mod 直调"]
  Client --> RPC["infra/network/servicerpc\n普通队列组 RPC / 路由 RPC (CallRoutedChecked)"]
  RPC --> Svc["service/<domain>\n模型 · 存储(CAS/Redis/Mongo) · 状态机 · 运行循环"]
  Wiring["wiring/<domain> Mod / Server\n配置校验 · 依赖注入 · 启停委托"] --> Svc
  Metrics["infra/observe/servicemetrics"] -.-> Svc
```

| 领域 | 运行实现 | 接线包 | 职责与核心特征 |
| --- | --- | --- | --- |
| `account` | [service/account](../../service/account) | [wiring/account](../../wiring/account) | 账号认证、区服登记与 `gt2` 游戏账号令牌；`NewMod` 强制注入 `IdentityVerifier`/`PlayerIDAllocator`/`NameValidator`/`Reporter`，`account.key_prefix` 必填 |
| `activity` | [service/activity](../../service/activity) | [wiring/activity](../../wiring/activity) | 活动生命周期、进度与跨服玩家活动状态 |
| `chat` | [service/chat](../../service/chat) | [wiring/chat](../../wiring/chat) | 频道消息与裁剪；进程内按频道排队串行写入 versionstore，避免同进程 CAS 冲突风暴 |
| `directory` | [service/directory](../../service/directory) | [wiring/directory](../../wiring/directory) | 实体/玩家基础目录与归属查找 |
| `global` | [service/global](../../service/global) | [wiring/global](../../wiring/global) | 全局轻量键值与全服共享状态 |
| `lobby` | [service/lobby](../../service/lobby) | [wiring/lobby](../../wiring/lobby) | 无状态开房大厅：Redis 房间目录、etcd Relay 发现、`gt2` 验权与 NATS 房间事件/命令协调 |
| `mail` | [service/mail](../../service/mail) | [wiring/mail](../../wiring/mail) | 个人邮箱与全服邮件 `LazyBroadcast`（账本 CAS 分配全局 ID + 版本提示键 O(1) 判变） |
| `match` | [service/match](../../service/match) | [wiring/match](../../wiring/match) | 匹配队列与成局编排 |
| `physicsroom` | [service/physicsroom](../../service/physicsroom) | [wiring/physicsroom](../../wiring/physicsroom) | PhysX 物理房间步进、`chunksync` 增量视野复制、抓取机制与关卡流程视图 |
| `platform` | [service/platform](../../service/platform) | [wiring/platform](../../wiring/platform) | 平台回调、充值订单与外部渠道协作者（支持 `RegistryBound` 接线期检查） |
| `rank` | [service/rank](../../service/rank) | [wiring/rank](../../wiring/rank) | 排行榜写入、分段与榜单查询 |
| `relay` | [service/relay](../../service/relay) | [wiring/relay](../../wiring/relay) | 无逻辑帧转发服（TCP/WS）：令牌首帧+大厅准入、游戏/房间双通道限流与房主容灾切换 |
| `session` | [service/session](../../service/session) | [wiring/session](../../wiring/session) | 副本/试炼 Run 生命周期编排（与 Gate 网络连接无关） |

## 2. 通用契约与核心传输机制

### 领域服务共同约束

1. **接口隔离**：公开 RPC 接口与 `.local` 管理接口严格分离；接口参数中的身份仅在可信服务间成立，外部玩家接入必须把已认证连接身份显式映射为参数。
2. **幂等与结果未知**：重试之间必须保持同一幂等身份（`RequestID`），结果未知的请求绝不能按“未执行”直接丢弃或换 ID 重发。
3. **协作者注入**：`account`、`platform` 的协作者如需访问 App Registry，须实现 `RegistryBound`，该检查留在 Wiring 阶段；领域包只依赖显式接口。
4. **`chat` 频道写排队**：[service/chat/service.go](../../service/chat) 针对同一频道键通过 `channelStore.writers` 进程内串行排队再做 versionstore CAS（等待遵守 `ctx` 期限，空闲键自动清理），仅在单进程内生效；跨多进程同写仍依赖 CAS（最多重试 `versionstore.DefaultMaxAttempts` 次）。
5. **全服邮件 `LazyBroadcast`**：[service/mail/broadcast.go](../../service/mail/broadcast.go) 用单条 versionstore CAS 同步完成全局邮件 ID 分配与账本登记，旁路单调递增版本提示键提供 O(1) 变更判定；拉取合并（`mergeBroadcasts`）与水位推进在邮箱同一次 CAS（`refreshMailbox`）内原子完成。

### 路由 RPC（`servicerpc`）与缩容

[infra/network/servicerpc/routed.go](../../infra/network/servicerpc/routed.go) 的 `CallRoutedChecked` 按实体 ID 定向路由到 owner：
- **查找顺序**：先查客户端路由缓存（`RouteCacheTTL = 30s`、上限 `65536` 条 LRU、**不做负缓存**），未命中再查 `RouteResolver`。
- **答复与改投**：查找返回“实体不存在”直接返回不发请求；服务端答复改投新 sid 时更新缓存并清零响应改投一次（**最多改投一次**，再遇改投返回 `CodeRedirect`）；遇 `no responders` 删缓存并重查一次，仅在查到新 sid 时重发。
- **四类错误归类（`Classify`）**：成功 / 业务拒绝（含实体不存在，不重试）/ 可重试（`no responders`、`CodeRetryable`、`CodeRedirect`，复用同 `RequestID`）/ 结果未知（超时、取消、传输解码错、`CodeInternal`，须复用 `RequestID` 查结果或原样重发）。
- **Remote 侧适配与缩容**：`wiring/remoteentity/route.go` 提供基于 Redis 登记 + 持久所有权回落的查找器、服务端前置 `RPCRouteCheck` 与错误映射 `RPCWriteAnswer`；缩容通过 `(*bus.Bus).LeaveRPCQueue` 仅退订服务队列组订阅（保留实例直连主题并从 `b.subs` 摘除）。

## 3. 新增重点服务内部状态机：`lobby`、`relay` 与 `physicsroom`

### `service/lobby`（无状态开房大厅）

- **状态存储与续命不变量**：房间目录存 Redis（`RoomStore`），房间 TTL **仅由 relay 周期报告续命**（`Room.AliveUntilUnixMilli`），客户端反复 join 绝不续命；同一房间的并发加入、relay 事件汇报、房主状态变更全部走 `RoomStore.Update` CAS，消除读-判-写竞争。
- **房间状态机**：`open`（房主已连上 relay 且未满员时出现在列房中）→ `started`（对新人关闭、从列表移除，已入房成员可幂等重连；连上过 relay 的成员掉线保留席位直至主动离开、被踢或关房）。
- **鉴权与调度**：校验 `gt2` 令牌委托给 account RPC（`GameTokenValidator`），lobby 不持 account 密钥；通过 etcd `RelayDirectory` 发现可用实例，再依 Redis 房间数样本选较空的 relay（房间建好后固定实例，不迁移）；向 relay 签发 `service/relay/token` 令牌并通过 NATS 收发房间事件与 `leave` 命令。

### `service/relay`（无逻辑转发服与换 Host 状态机）

- **连接与双通道限流**：每条连接独立读/写 goroutine 与有界发送队列（队列满仅断该连接）；首帧验签通过后在**不持任何锁**时经 NATS 向 lobby `Admission` 验权。游戏通道（成员→房主 / 房主→指定或全体成员）与房间通道（聊天/语音，独立帧率与字节配额，超限丢弃不断连，可被房主禁言）严格隔离。
- **锁序不变量**：严格遵守 `Server.mu → room.mu → conn.mu`（持 `conn.mu` 不再取其他锁）；房间宽限期与 `host_ready` 定时器回调只在 `room.mu` 内修改状态；向 lobby 发送 `Reporter` 事件一律在释放锁后执行。
- **换 Host 状态机**（[room.go](../../service/relay/room.go)）：

```mermaid
stateDiagram-v2
  [*] --> Active: 房主首帧验权成功建房
  Active --> Electing: 房主主动转交 / 离开
  Active --> HostGrace: 房主连接断开或 HostIdleTimeout(2s) 超时
  HostGrace --> Active: 原房主在 HostGrace(5s) 内重连
  HostGrace --> Electing: 宽限期满
  Electing --> WaitingReady: 按候选序发 you_are_host + 最新快照(≤256KB)
  WaitingReady --> Active: 新房主在 HostReadyTimeout(10s) 内回 host_ready
  WaitingReady --> Electing: 超时或断开 → 试下一候选
  Electing --> Closed: 无可用候选 / 空房超时(10m)
  Closed --> [*]: 保留 ClosedRoomRetention(2m) 禁旧令牌复建
```

### `service/physicsroom`（PhysX 物理房间与视野复制）

- **启动资源门禁**：`New(cfg)` 强制检查全部硬上限（`MaxRooms ≤ 1024`、`MaxPlayers ≤ 1024`、`MaxBodies ≤ 4096`、`MaxFrameBytes ≤ chunksync.MaxPayload`、`InputTTL`/`MemberTTL`/`ActionConcurrency`），0 不表示无限。
- **物理步进与只读快照分离**：房间内物理执行修改 `grabs`/`brokenGrabs`，仅在帧成功提交给 `Commit` 适配器后发布只读 `viewFrame` 与 `committedGrabs`。成员 `Poll` 在 `r.mu` 下复用临时对象切片，按 `chunksync.Cursor` 规划增量视野帧，随 `pending` / `pendingLevel` 一起冻结、重发与 ACK 回收上一代视野账本（`spareVisible`/`spareView`）。
- **关卡流程与动作并发**：可选 `flow` 记录成员加入/离开事件队列（`memberFacts`）并发布不可变 `levelView` 字节快照与 `levelRevision`；在途业务动作计数与指标上报在同一 `inflightMu` 下完成，避免后减先报导致仪表停留在旧值。

## 4. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **路由 RPC 与指标** | [infra/network/servicerpc/routed.go](../../infra/network/servicerpc/routed.go)、[wiring/remoteentity/route.go](../../wiring/remoteentity/route.go)、[infra/observe/servicemetrics](../../infra/observe/servicemetrics) | 路由缓存/改投、`Classify` 错误分类、Remote 侧路由核验与服务 RPC 指标 |
| **大厅与转发** | [service/lobby/lobby.go](../../service/lobby/lobby.go)、[rooms.go](../../service/lobby/rooms.go)、[redis_store.go](../../service/lobby/redis_store.go)、[events.go](../../service/lobby/events.go)、[service/relay/relay.go](../../service/relay/relay.go)、[room.go](../../service/relay/room.go)、[conn.go](../../service/relay/conn.go) | 房间目录 CAS、Relay 发现与令牌签发、帧转发限流、换 Host 宽限/选举状态机 |
| **物理房间** | [service/physicsroom/service.go](../../service/physicsroom/service.go)、[actions.go](../../service/physicsroom/actions.go)、[mechanisms.go](../../service/physicsroom/mechanisms.go)、[level_view.go](../../service/physicsroom/level_view.go)、[wiring/physicsroom/host_mod.go](../../wiring/physicsroom/host_mod.go) | PhysX 步进提交、`chunksync` 视图规划与 ACK、抓取/关卡流程、独立部署与 EntityHostMod 装配 |
| **社交、账号与邮件** | [service/account/service.go](../../service/account/service.go)、[service/mail/service.go](../../service/mail/service.go)、[broadcast.go](../../service/mail/broadcast.go)、[service/chat](../../service/chat)、[service/activity](../../service/activity)、[service/match](../../service/match)、[service/rank](../../service/rank)、[service/session](../../service/session) | 账号协作者与 `gt2`、全服邮件懒合并、频道写排队及各业务领域模型/存储 |

## 5. 验证与回归测试入口

```bash
# 改动服务接口后必须重新生成传输与接线两半，并校验无漂移
GOWORK=off go generate ./service/... ./wiring/...

# 全部领域服务、接线与路由 RPC 单测 + 竞态检测
GOWORK=off go test -race -count=1 ./service/... ./wiring/... ./infra/network/servicerpc/...

# 代码生成器中 servicerpc 与 roost 装配校验
GOWORK=off go test -count=1 ./codegen/internal/servicerpc ./codegen/internal/roost

# 定向核验新增核心服务与并发热点
GOWORK=off go test -race -count=1 ./service/lobby ./service/relay/... ./service/physicsroom ./service/chat
```

> 涉及真实 Redis/NATS/etcd 的集成测试默认跳过（SKIP 不算通过），验证真实链路需按对应包的 `*_integration_test.go` 环境变量单独运行。
