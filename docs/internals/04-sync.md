# 04 Sync、Lockstep 与客户端传输

本篇覆盖服务端权威状态同步（`entitysync` / `policy`）、帧同步对局（`lockstep`）、跨服广播总线（`syncbus` / `syncstream`）以及客户端接入与传输层（`gateway`、`nettransport`、`dualconn`、`wsconn`、`client/wire`）。使用方式与生产契约见 [Sync 使用指南](../core/sync.md)、[Entity Sync 生产契约](../core/entity-sync.md)、[DAO 同步与 Protobuf](../core/dao-sync-protobuf.md) 和 [Block AOI 说明](../core/interest-block-aoi.md)。

## 1. 内部架构与传输分层

```mermaid
flowchart TB
  subgraph StateSync["状态同步 (EntitySync)"]
    Ent["Entity / SubjectSyncState\nGuard 内冻结视图 + CommitLSN"] --> Mgr["entitysync.Manager\n捕获 / 预算 / 超额降级 / 帧 v2 + 信封 v3"]
    Pol["policy: SelfView / GroupView / Direct\nInterest (AOI / Block AOI) / Mirrors"] -- "Flush 前政策阶段对齐" --> Mgr
  end

  subgraph Lockstep["帧同步 (Lockstep)"]
    Cmd["HandleCommand (Match 串行)"] --> Match["lockstep.Match\nTick: 切帧→历史→追帧→广播→快照分块→裁剪"]
  end

  subgraph Access["接入与传输层"]
    SelfW["wiring/selfsync\nPushPlayerFrame / DisconnectLostPlayer"]
    GW["infra/network/gateway\n嵌入 TCP / 独立 Gate / Game Ingress"]
    NT["framework/sync/nettransport\nAsyncTransport / UDP / KCP / QUIC / AEAD"]
    DC["infra/network/dualconn\n玩家 Gate Dual：TCP + KCP 单一 Session"]
    WS["infra/network/wsconn\nWebSocket 升级 → net.Conn"]
    Wire["client/wire\nRS v2 帧头校验"]
  end

  Mgr --> SelfW --> GW
  Match --> NT --> GW
  GW --> DC
  GW --> WS
  GW --> Wire
```

## 2. 关键设计不变量与并发/背压约束

### 状态同步冻结、单主与结算顺序

1. **冻结校验三元组**：`CaptureSync` 在 Guard 内冻结视图（`FreezeSyncViews`），用 CAS 计入 `MaxFrozenBytes`（默认 64MiB）并返回一次性释放闭包。发送前 `frozenSubjectSync.prepare` 必须同时校验**内容代际、CommitLSN、增量基线版本**，任一不符即释放冻结物并回 Entity 锁重捕获（缺基线校验会导致在途捕获重放已交付列表操作）。
2. **先交付结果，后结算基线**：[flush.go](../../framework/sync/entitysync/flush.go) 严禁先清脏位再尝试发送；所有订阅基线和 `subscription.codec` 只能在 `Transport` 实际返回推入结果之后结算。交付失败时已发帧时钟不回退，存活订阅转为 Full 重排，绝不在失效基线上续发 Delta。
3. **单 Manager 归属**：一个 `SubjectSyncState` 同时只能属于一个 `entitysync.Manager`（`ClaimSyncOwner` / `ReleaseSyncOwner`），锁序固定为 **`m.mu → subj.mu`**。注销后必须等退役（remove 交付或订阅者关闭）才释放归属，否则旧 Manager 的 `forget` 会清掉新 Manager 的通知器。
4. **Epoch 单调与空 Full**：`OpenSession` 与 `HoldSession` 均单调递增 epoch；Hold 换 epoch 后首帧必为 Full，若已无任何订阅必须经 `session.owesEmptyFull` 补发**空 Full**，否则接收端会永久残留旧对象。`Manager.Drain` 永不放弃条目，超时返回 `*DrainStalledError`（保持 `errors.Is` 匹配 ctx 错误）。

### 背压、断连分类与超额降级

- **帧上限前置对齐**：`MaxFrameBytes` 在 `NewManager` 时经 `FrameSizeLimiter` 冻结，取配置、`player_access.tcp.max_payload_bytes` 与独立 Gate `IngressMod` 上限中的最小非零值，避免超大帧漏到接入层。
- **推送拒收与编码失败处理**（[wiring/selfsync/selfsync.go](../../wiring/selfsync/selfsync.go) `PushPlayerFrame` / `DisconnectLostPlayer`）：

| 失败来源 | 处理动作 | 会话与连接后果 |
| --- | --- | --- |
| `ctx` 已结束或接入层未就绪/已关闭 | 返回原错或 `entitysync.ErrRetryLater` | 不断开连接，会话不动 |
| 玩家**全部连接**因进程驻留预算耗尽拒收 | 返回 `ErrRetryLater`，计 `push_refused{retried}` | 不断开；仅作废未交付 subject 保留脏位，下轮从被拒会话 `retryFrom` 轮转 |
| 全部报 `ErrSessionNotFound` 且无连接 | 原样返回 | Manager 关闭会话，等待新登录打开 |
| 其余拒收（队满/超限/部分连接预算拒收） | 非阻塞 `CloseSessions` 关闭玩家**全部连接**，计 `closed` | Manager 关闭会话，消除“连接活、会话死” |
| 帧编码失败（`too_large` / `encode_failed`） | `SessionLost` 触发 `DisconnectLostPlayer` 断连 | 同上；Game Ingress 在 `OnActive` 运行中即视为可推送，防首帧落空 |

- **超额降级不关会话**（[over_limit.go](../../framework/sync/entitysync/over_limit.go) / [interest_over_limit.go](../../framework/sync/entitysync/policy/interest_over_limit.go)）：按会话类别计上限，未超额路径零分配且帧逐字节不变；超额时按「钉住 → 优先级 → ID」排序将超出订阅置 `overLimit` 暂缓（不进引用表、不卡 `Drain`），钉住对象（如 `SelfView`）必要时挤掉最低优先级未钉住对象，并周期通知 Interest 按「独占空间视野 → 主视野 → 共享空间视野」收缩 AOI 上限、待冷却后按指数退避恢复。

### 策略层（SelfView / GroupView / Interest / Mirrors）单写与锁序

- **回调只记事实**：`SelfView`、`GroupView` 的所有生命周期回调仅在各自短锁下改状态并标记 pending，**锁内严禁调 Manager 或等待**；全部 `OpenSession`/`Register`/`Bind` 在 Flush 开头由 `flushGate` 串行对齐（`SelfView` 先于 `GroupView` 登记，确保同一阶段建会话并订房间）。
- **Interest 登记单写者与日志切点**：[view.go](../../framework/sync/entitysync/policy/view.go) 的 `viewRegistry` 独占 `registry.mu`，锁序固定为 **`Interest.mu → registry.mu`**。应用侧 [interest_queue.go](../../framework/sync/entitysync/policy/interest_queue.go) 经 `takeLog → executeLogLocked → requeue` 按日志顺序推进，切点严格落在“已取用提交全部结束”的前缀边界，保证命令与门控事实互不越序、同一提交不被切半。
  - **应用模式**：缺省 `ApplySync` 在政策阶段按周期预算（`syncBudget`）分步执行并限制 `MaxViewsPerPlayer ≤ 9`；`ApplyAsync` 由独立 goroutine 批处理，`Close` 必须先停线程再释放发布屏障 `HoldSyncPublication`。
  - **订阅者上限等空位**：被 `ErrSubscriberLimit` 拒绝的 pair 进入 `roomWait[subject]`（钉住订阅不受此限），每阶段只按 `SubscriberRoom` 检查有空位的 subject，避免 O(N) 重复拒绝。
- **远端只读镜像**（[mirror.go](../../framework/sync/entitysync/policy/mirror.go)）：`policy.Mirrors[T]` 用 `(Epoch, Seq)` 严格递增版本与删除墓碑防止乱序复活；`Hide` 会清出关系视野，过期重现后需调用方重刷关系成员。

### Lockstep 串行、快照恢复与已提交门

- **串行与 Tick 固定六步**：`HandleCommand` 必须在 Match 串行 handler 内执行，席位严格取自认证 session（客户端不能篡改）。[match.go](../../framework/sync/lockstep/match.go) 的 `Tick` 严格按「切帧 → 追加历史 → 结算上次追帧 → 实时广播 → 发本次追帧/快照块 → `retainWindow` 裁剪历史」执行，**裁剪绝不能早于追帧发送**。
- **快照恢复四阶段与不阻塞 Tick**（[snapshot.go](../../framework/sync/lockstep/snapshot.go)）：

| 会话恢复阶段 | `pumpCatchup` 动作 | 历史钉住点（`recoveryPin`） |
| --- | --- | --- |
| **追帧 / 续帧** | 发下一页 C7；越界时 `catchup` 置失败，`auto`/`snapshot` 转快照 | 续帧（`recovered`）钉游标，普通追帧不钉 |
| **等快照** | 不发，由独立 goroutine 拉取并做 SHA-256（每局至多 1 次在途） | 进入快照阶段时的窗口起点 `snapshot.pin` |
| **传快照** | 后台按预算发 CA 01 分块；超时重发由接收端按偏移去重 | `image.Frame + 1` |
| **失败待通知** | 发 C9 v2 终结通知，结算后删除状态 | 不钉；无人等快照时立即 `releaseIdleFetch` |

- **已提交门与客户端恢复**：配置 `CommittedFrame` 后，追帧与快照最大帧号统一受 `servableHead() = min(history.Latest(), committed())` 限制；客户端调用 `ResumeAfterSnapshot` 时必须**清空整个乱序缓冲**（仅清 `<= frame` 会令 `frame+1` 卡死 `Gap()`）。

### 传输层（`dualconn` / `wsconn`）与线格式不变量

- **线格式（帧 v2 / 信封 v3）**：[codec.go](../../framework/sync/frame/codec.go) 要求最短 uvarint，解码前不按声明计数分配；增量帧 `BaseTick < Tick`；增量信封 [wire.go](../../framework/sync/entitysync/wire.go) 省略身份元数据，基线 Codec 仅随 Full 更新，Codec 切换时服务端自动转 Full 重同步。
- **双通会话 `infra/network/dualconn`**：把 TCP 与可靠 UDP（KCP）封装为单一可靠逻辑 Session（Gate 身份、Binding、关闭回调绑定到逻辑会话而非单 socket）。
  - 实时通道（`Write`/`WriteMessage`）与大块通道（`WriteBulkMessage`）各自有序、累计确认和重放，**跨通道无序**；Hybrid 下小消息走 UDP，大块及 `>= 16KiB` 写入优先 TCP；UDP-only 或 TCP 失效时两通道使用独立 KCP 并共用原驻留预算。
  - TCP bulk 软停滞仅对已排队前沿经 KCP 补发一次，TCP 硬关闭会停用该物理链路。UDP 失效而原 TCP 仍可用时，切入 `epoch2` 经它重放未确认数据。双方协商 RM01 的 Hybrid 客户端还可在系统通知换网或旧双链失效时验证新路径：在原 Gate 进程仍持有 Session 且未超时时续传；否则需要重连，不是跨进程恢复。
  - **原生 KCP 确认与 RD05 紧凑编码**：KCP 固定采用原生参数（`NoDelay(1,10,2,0)`、收发窗口 128/128、KCP MTU 1152B、认证封装后 UDP ≤ 1200B），收包经 `Input(..., false)` 交由原生 KCP 处理 ACK/UNA、快速重传与超时重传；不主动发送保护副本、不触发每包/每批快 ACK，也不暴露运行时 KCP 调参接口。两端在 RH04 握手中经签名覆盖的 `RC01` 协商 RD05 紧凑消息与记录格式（最短 ULEB128 序号/ACK/计数器，向后兼容 RD04）；会话层双 lane 累计确认独立于 KCP ACK，紧凑模式下优先由反向 DATA 捎带，累计推进 4 块或达 `min(20ms, failover_timeout/8)` 时发独立控制 ACK。
- **WebSocket 接入 `infra/network/wsconn`**：将 `coder/websocket` 升级连接包装为 `net.Conn`（`Listen` 独立监听或 `NewListener` 挂入现有 HTTP 路由），供嵌入 TCP、独立 Gate 与 relay 共用，握手/票据/限额完全复用原有 TCP 路径；`WriteMessage` 把每个 RS v2 帧写成单条二进制消息，TLS 由前置负载均衡终结。
  - **Origin 与代理安全边界**：空 `AllowedOrigins` 默认拒绝一切带 `Origin` 头的跨站请求（不信任 `Host` 同源判定）；`TrustedProxies` 为空时完全忽略转发头，非空时仅认 `X-Forwarded-For` 并**从右向左剥离可信网段**取首个不可信 IP（取不出时按 `FallbackMissing`/`FallbackInvalid`/`FallbackAllTrusted` 回落并上报），启动校验拒绝 `0.0.0.0/0`、`::/0` 与 IPv4 映射 IPv6 前缀。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **EntitySync 内核** | [framework/sync/entitysync/manager.go](../../framework/sync/entitysync/manager.go)、[flush.go](../../framework/sync/entitysync/flush.go)、[mode.go](../../framework/sync/entitysync/mode.go)、[session.go](../../framework/sync/entitysync/session.go)、[over_limit.go](../../framework/sync/entitysync/over_limit.go)、[drain.go](../../framework/sync/entitysync/drain.go)、[wire.go](../../framework/sync/entitysync/wire.go) | 捕获冻结、Flush 结算、重试轮转、超额降级、Drain 诊断、信封 v3 与客户端 `Decoder` |
| **同步策略与 AOI** | [framework/sync/entitysync/policy/self_view.go](../../framework/sync/entitysync/policy/self_view.go)、[group_view.go](../../framework/sync/entitysync/policy/group_view.go)、[interest.go](../../framework/sync/entitysync/policy/interest.go)、[interest_queue.go](../../framework/sync/entitysync/policy/interest_queue.go)、[view.go](../../framework/sync/entitysync/policy/view.go)、[aoi.go](../../framework/sync/entitysync/policy/aoi.go)、[mirror.go](../../framework/sync/entitysync/policy/mirror.go) | 自身/组视图生命周期、多视野登记与单写队列、AOI/Block AOI、超额收缩与远端镜像 |
| **帧编码与流同步** | [framework/sync/frame/codec.go](../../framework/sync/frame/codec.go)、[receiver.go](../../framework/sync/frame/receiver.go)、[framework/sync/chunksync/stream.go](../../framework/sync/chunksync/stream.go)、[framework/sync/syncbus/sync.go](../../framework/sync/syncbus/sync.go)、[framework/sync/syncstream/syncstream.go](../../framework/sync/syncstream/syncstream.go) | 帧 v2 编解码、块流同步、跨服 SyncBus 与有界历史日志流 |
| **Lockstep 帧同步** | [framework/sync/lockstep/match.go](../../framework/sync/lockstep/match.go)、[command.go](../../framework/sync/lockstep/command.go)、[snapshot.go](../../framework/sync/lockstep/snapshot.go)、[snapshot_wire.go](../../framework/sync/lockstep/snapshot_wire.go)、[assembler.go](../../framework/sync/lockstep/assembler.go)、[desync.go](../../framework/sync/lockstep/desync.go) | Tick 六步循环、席位命令、异步快照拉取与分块重组、哈希裁决 |
| **接入网关与 SelfSync 接线** | [wiring/selfsync/selfsync.go](../../wiring/selfsync/selfsync.go)、[groups.go](../../wiring/selfsync/groups.go)、[infra/network/gateway/tcp.go](../../infra/network/gateway/tcp.go)、[gate.go](../../infra/network/gateway/gate.go)、[ingress.go](../../infra/network/gateway/ingress.go)、[player_runtime.go](../../infra/network/gateway/player_runtime.go)、[client/wire/packet.go](../../client/wire/packet.go) | 推送拒收分类/断连、帧上限对齐、TCP/Gate/Ingress 路由、RS v2 包头校验 |
| **双通与 WebSocket 传输层** | [infra/network/dualconn/conn.go](../../infra/network/dualconn/conn.go)、[dial.go](../../infra/network/dualconn/dial.go)、[listener.go](../../infra/network/dualconn/listener.go)、[wire.go](../../infra/network/dualconn/wire.go)、[compact.go](../../infra/network/dualconn/compact.go)、[compact_record.go](../../infra/network/dualconn/compact_record.go)、[kcp_path.go](../../infra/network/dualconn/kcp_path.go)、[session_recovery.go](../../infra/network/dualconn/session_recovery.go)、[infra/network/wsconn/wsconn.go](../../infra/network/wsconn/wsconn.go)、[framework/sync/nettransport/channel.go](../../framework/sync/nettransport/channel.go) | 玩家 Gate TCP+KCP 双通、原生 KCP 确认与双 lane 流控、RH04（`RC01`）协商与 RD05 紧凑消息/记录编码、RM01 换网、软停滞与 `epoch2` 回退、WS 升级与 Origin/代理校验、底层 UDP/KCP/QUIC 传输 |

## 4. 验证与回归测试入口

```bash
# Sync、Lockstep、线协议与网关/双通/WS 全量竞态回归
GOWORK=off go test -race -count=1 ./framework/sync/... ./wiring/selfsync/... ./client/wire/... ./infra/network/gateway/... ./infra/network/dualconn/... ./infra/network/wsconn/...

# 高风险专题定向复测（超额降级、驻留预算轮转、Lockstep 快照/已提交门、双通 RD05 与原生 KCP 确认）
GOWORK=off go test -race -count=1 -run 'Test.*OverLimit|Test.*RetryLater|Test.*Hold|Test.*Drain' ./framework/sync/entitysync/...
GOWORK=off go test -race -count=1 -run 'Test.*Snapshot|Test.*CommittedFrame|Test.*Recovery' ./framework/sync/lockstep/...
# 覆盖 compact_record_test.go / compact_handshake_test.go / compact_dual_ack_test.go / immediate_test.go
GOWORK=off go test -race -count=1 -run 'Test(Compact|KCPReady|KCPRecordFormats|KCPNativeACKScheduling|UDPNewData|UDPImmediate|UDPNewBatch)' ./infra/network/dualconn/...

# 真实 Gate + Game Ingress + NATS 集成验收（需先起本地 NATS）
ROOST_DATAENGINE_IT_NATS_URL=nats://127.0.0.1:4222 GOWORK=off go test -tags integration -race -count=1 -run 'TestSelfSyncOverGate' ./wiring/selfsync/

# RM01：保留双 lane 状态、旧链路消失后的恢复及新路径修复
GOWORK=off go test -race -count=1 -run 'TestKCP(MovePreserves|AutomaticResume|Roam)' ./infra/network/dualconn

# 玩家 Gate Dual 跨客户端端到端（需 CMake、C++ 编译器与 .NET SDK）
bash scripts/test-gate-dual.sh
```

> 修改线格式或指标名后，同步核对 [观测指标契约](../operations/observability.md) 及 C#/C++ 客户端金样（`client/spec/packets.json`）。
