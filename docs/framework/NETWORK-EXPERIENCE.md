# 网络体验：时间、调度、预测与诊断

这篇讲怎么在 Gate、EntitySync 和 C# / native 客户端上改善实时手感：诊断延迟花在哪一段，估计服务器时间并平滑插值，限制每个连接的状态发送字节，以及做客户端输入预测。这些能力都是可选的，默认不开。做移动、物理这类对手感敏感的玩法，或者排查“同步慢”时读这篇。

服务端的同步方式不变：handler 提交后照常走 on_change 或周期 tick，没有全世界统一的固定帧循环。

## 最短用法

在服务端打开同步阶段诊断：

```go
trace, err := entitysync.NewSyncTrace(4096)
if err != nil {
    return err
}
cfg.Trace = trace // cfg 是 entitysync.ManagerConfig
```

在 C# 客户端低频探测一次 Gate 时间：

```csharp
var clock = new NetworkClock();
client.ProbeClock(sample => clock.Observe(sample), error => Console.WriteLine(error));
```

## 默认状态

| 能力 | 在哪里打开 | 默认 |
| --- | --- | --- |
| 服务端同步阶段记录 | `ManagerConfig.Trace = entitysync.NewSyncTrace(...)` | nil，不记录 |
| Gate socket 写记录 | `TCPConfig.WriteTrace = gateway.NewTCPWriteTrace(...)` | nil，不记录 |
| 客户端应用记录 | C# `EntityViews.Trace`，C++ `entity_views.trace` | null / nullptr，不记录 |
| Gate 校时探针 | 客户端显式调用 `ProbeClock` / `probe_clock` | 不自动探测；Gate 端跟随 `HeartbeatEnabled` |
| 表现插值 | 业务自己用 `SnapshotBuffer<T>` / `snapshot_buffer<T>` | 不参与权威应用 |
| 连接发送预算 | `ManagerConfig.SendBudget` | `MaxBytes` 为 0，关闭 |
| 输入预测 | 业务自己用 `PredictionHistory<T>` / `prediction_history<Input>` | 不参与服务端 |

## 诊断延迟

诊断链路把一帧状态从服务端提交到客户端展示的各个阶段串起来。服务端、Gate 和客户端各有一个固定容量的环形记录。记录满了会覆盖旧条目，并累计覆盖次数。记录里不保存业务 payload。

### 记录服务端同步阶段

`entitysync.NewSyncTrace(capacity)` 返回 `(*SyncTrace, error)`，容量范围是 1 到 1048576。挂到 `ManagerConfig.Trace` 后，Manager 会记录提交就绪、捕获、选择、编码和传输准入这几个阶段。每条记录带 session、lifetime、epoch、tick。

### 记录 Gate 的 socket 写

`gateway.NewTCPWriteTrace(capacity)` 返回 `(*TCPWriteTrace, error)`，容量范围同样是 1 到 1048576。挂到 `TCPConfig.WriteTrace` 后，Gate 每次逻辑连接写尝试记一条。原 TCP 对应 socket 写出；[Dual](GATE-DUAL-TRANSPORT.md) 对应可靠会话缓存准入，不是 UDP/TCP 物理写出，字节数不含加密、KCP、探活和重传：

| 字段 | 含义 |
| --- | --- |
| `At` | 写调用结束时的 Unix 纳秒，只适合同机比较 |
| `PlayerID` | 玩家 |
| `Connection` | 连接 nonce |
| `MessageID`、`Sequence` | 消息 ID 和请求序号 |
| `Kind` | 载荷类型 |
| `Epoch`、`Tick` | 从 Sync 帧头取出的 epoch 和 tick，只用于诊断 |
| `Bytes` | 实际写入的字节 |
| `Failed` | 写失败 |
| `Duration` | 写耗时 |

`Duration` 包含等待 `writeMu` 的时间，不含入队前和出站队列里的等待。它只说明本机的写调用完成了，说明不了远端已经 ACK、解码或显示。

### 记录客户端应用和展示

C# `EntityViews.Trace` 和 C++ `entity_views.trace` 在一帧成功应用后记录 Apply 阶段。展示阶段由显示层自己记录：C# 用 `ClientStage.Present`，C++ 用 `client_stage::present`，epoch 和 tick 用同一帧的值。如果显示的是插值结果，由业务决定这次展示代表哪一个快照。

`ClientTrace` / `client_trace` 默认容量 1024。C++ 的 `client_trace` 指针由调用方持有，生命周期必须长于 views。

### 取出记录

| 环 | 取出 | 覆盖计数 |
| --- | --- | --- |
| `SyncTrace` | `Drain()` 返回记录和累计覆盖数 | 返回值的第二项 |
| `TCPWriteTrace` | `Drain()` 返回记录和累计覆盖数 | 返回值的第二项 |
| C# `ClientTrace` | `Drain()` | `Overwritten` |
| C++ `client_trace` | `drain()` | `overwritten()` |

每个环都要定期取出。覆盖计数是累计值，非零表示有诊断记录丢了，不表示那个阶段没有发生。

### 把三段记录对上

用玩家、业务路由、连接代际、epoch 和 tick 关联 SyncTrace、Gate 写记录和客户端记录。同一个连接上如果有多个 Manager 的流，要靠业务路由区分，只按 tick 合并会串。

各台机器的 UTC、客户端的单调时钟和 Game 的场景时间是不同的时间域。没有校准时，只比较每台机器上各自阶段的耗时，不要把不同机器的时间戳直接相减。应用延迟和展示年龄分开报告。

## 估计服务器时间

客户端通过 Gate 的控制通道发探针，用本地单调时钟测往返，再用 `NetworkClock` 平滑修正时钟。探针不经过 Nest 业务 handler。

### 协议

探针复用心跳帧，只在鉴权之后有效。鉴权前的首包仍按票据解释。

| 项 | 内容 |
| --- | --- |
| 请求 | message ID = 0，flags = 0，payload = `RCN1`（4 字节） |
| 回复 | 沿用请求的 sequence |
| 回复载荷 | `RCN1` + Gate 收到请求时的 UTC Unix 纳秒（int64）+ 写入发送队列前的 UTC Unix 纳秒（int64），共 20 字节，大端 |
| 空 payload | 仍是普通心跳 |
| 开关 | 跟随 `HeartbeatEnabled`，关掉心跳也就关掉了校时 |
| 限流 | 和普通请求一样消耗每连接的请求令牌 |
| 非法帧 | 心跳关闭时发送、flags 不为 0，或 payload 既不为空也不是 `RCN1`，Gate 按帧错误断开连接 |

### 客户端入口

| 客户端 | 入口 | 回调或结果 |
| --- | --- | --- |
| C# | `GameClient.ProbeClock(received, failed)` | 回调在 Pump 中执行 |
| C# 底层 | `Connection.ProbeClockAsync()` | 返回 `Task<ClockSample>` |
| Unity native | `NativeGameClient.ProbeClock(completed, failed, timeoutMilliseconds)` | 回调在 Pump 中执行 |
| C++ | `game_client.probe_clock(...)` | 回调拿到解析后的 `clock_sample` |
| C++ 底层 | `client.clock_probe(...)` | 普通的 RESPONSE / REQUEST_FAILED 事件 |
| C ABI | `roost_clock_probe` | 普通的 RESPONSE / REQUEST_FAILED 事件 |

### 平滑时钟

`NetworkClock` / `network_clock` 消费探针样本，输出估计的 Gate 时间：

| 参数或属性 | 默认 | 说明 |
| --- | --- | --- |
| `maxRoundTrip` / `max_rtt` | 2 秒 | 往返超过它的样本拒绝 |
| `slewRate` / `slew` | 0.05 | 每过 1 秒最多修正 0.05 秒，输出不倒退 |
| 高 RTT 过滤 | | 已有样本后，RTT 超过 max(50ms, 上次 RTT × 3) 的样本拒绝 |
| `Uncertainty` / `uncertainty()` | | RTT 的一半加上尚未完成的修正量 |
| `Reset()` / `reset()` | | 断线、重连、换服时调用 |

时间倒退、处理时间为负这类异常样本同样会被拒绝。`Observe` / `observe` 返回 false 表示这条样本没被采用。

### 使用规则

- 业务按低频发探针。不要每个 handler 或每个渲染帧都发。
- 断线和换服时重置估计器。旧连接上迟到的探针结果不能更新新连接的时钟。
- 长时间没有数据后要重新探测。
- 探针给的是 **Gate UTC**。只有 Game 和 Gate 在同一个已校准的时间域时，才能把它交给 `SceneTimeDomain.Now`。
- 场景时间要另外同步权威时间戳或时间锚点。Sync 的 tick 是每个连接自增的帧号，on_change 模式下尤其如此，**不能用 tick × 50ms 推算服务器时间**。

## 平滑显示

`SnapshotBuffer<T>` / `snapshot_buffer<T>` 是给位姿这类表现数据用的插值缓冲。它和权威的 EntityViews 分开：EntityViews 照常立即应用资产、全量、增量和删除回调，插值缓冲只影响显示层。

| 构造参数 | 默认 | 说明 |
| --- | --- | --- |
| `capacity` | 32 | 最多保留的快照数，范围 2 到 65536 |
| `minimumDelay` / `minimum` | 0.05 秒 | 显示延迟下限 |
| `maximumDelay` / `maximum` | 0.2 秒 | 显示延迟上限 |

这些值是默认值，由业务按体验调整。缓冲的行为：

- 显示延迟在上下限之间，按快照的到达间隔和抖动自动调整。
- 倒序和重复的快照会被拒绝。
- 延迟变大时，显示时间不会倒放。
- 收包停顿时保持最新的权威值，不做无界外推。
- 实体删除、换 epoch、重生、传送时要调用 `Clear()` / `clear()` 清空缓冲。

统计时把显示延迟和同步应用延迟分开，后者是“同步应用 P99≤50ms”这类指标的口径。

## 限制每个连接的发送量

`ManagerConfig.SendBudget` 给每个连接设一个状态发送的软预算。被挡住的低优先级状态延后发送，等待太久的会被提到前面，避免永远饿着。

```go
cfg.SendBudget = entitysync.SendBudget{
    MaxBytes: 32 << 10, // 每个连接每个 Interval 的状态软预算，示意值，按业务实测调整
    MaxWait:  250 * time.Millisecond,
    Priority: map[entity.SyncProfile]int{
        {Key: "combat"}: -1,
    },
}
```

| 字段 | 默认 | 说明 |
| --- | --- | --- |
| `MaxBytes` | 0，关闭 | 每个连接在一个 `Interval` 内可尝试发送的状态字节，软上限 |
| `MaxWait` | 250ms | 等待超过它之后，最早等待的项优先 |
| `Priority` | 空 | 按 `SyncProfile` 排发送顺序，数值越小越先发 |

### 预算怎么算

- 范围是本 Manager 的 session 状态流。它不是整条 TCP 的带宽上限，管不到别的 Manager、PB 和 Lockstep。
- periodic 和 on_change 模式下，`Interval` 都是同一个连接窗口。即时 Flush 不增加额度。
- 空闲不攒额度。新的 lifetime 重置额度。
- 选择时按完整 subject 估算大小。真正尝试 Push 时按实际帧字节计费。
- 编码失败、取消前没有尝试、会话已失效，这几种不扣额度。
- 已尝试但返回 RetryLater 的照样计费，下一窗口恢复。这样重试绕不过限流。

### 软预算的超额

- 每个窗口的第一个完整大对象可以超过 `MaxBytes`，保证总有进度。
- remove 不受预算限制，删除总是优先发。
- 帧头可能带来少量超额。
- 硬性的帧上限和队列上限照常生效。

### 被挡的更新怎么恢复

没有交付的订阅不推进基线。如果期间全局内容版本已经提交，这个订阅转成欠当前全量，下一窗口从当前状态重建。不会保留已失效的 delta，也不会把跳过版本的增量拼起来。

这个策略可能增加全量字节。它适合压低低优先级状态的发送频率，不会降低任意负载下的总带宽。

### 和其他选择规则的关系

- `Priority` 只决定已授权视图的发送顺序。字段权限的选择仍由 `ProfilePriorities` 决定，两者互不替代。
- 冷创建先受原有 `SnapshotBudget` 的候选计划限制，再和发送预算组合，不额外占一条发送通道。

### 观察效果

- `Counters().SendDeferred`：被预算延后的次数。同一订阅重试会重复计数。
- SyncTrace 的 `send_budget_wait` 阶段：每次被延后时，这个订阅已经等了多久。

## 客户端输入预测

`PredictionHistory<T>` / `prediction_history<Input>` 管理递增的输入序号、ACK、有界历史和纯函数重放。业务提供复制状态的函数和纯模拟函数，权威状态、预测状态和显示状态各自分开。

| API | C# | C++ |
| --- | --- | --- |
| 构造 | `new PredictionHistory<T>(capacity = 128)` | `prediction_history<Input>(capacity = 128)` |
| 记录输入 | `Record(sequence, input)` | `record(sequence, input)` |
| 处理 ACK | `Acknowledge(sequence, out lastInput)` | `acknowledge(sequence, last)` |
| 重放 | `Replay(authority, clone, simulate)` | `replay(authority, clone, simulate)` |
| 是否暂停预测 | `Held` | `held()` |

使用规则：

- ACK 是业务服务器确认的输入序号，不是网络请求的 seq，也不是 Sync tick。
- 历史溢出后进入 Held 状态。直到 ACK 覆盖了丢失的范围才恢复预测，不会对不完整的历史继续重放。
- 输入必须是值或不可变对象。clone 引用状态时要深复制。
- 重放里不做持久化、不发 RPC、不发奖。副作用由业务按输入序号去重。

### 物理 viewer 里的用法

[物理 viewer](../../client/physics-viewer/README.md) 的输入预测用的就是 `PredictionHistory`，保留了原来的 32 条历史、250ms 预测范围、单次 jump、最新输入邮箱和碰撞模拟接口。

物理 viewer 的服务器按“最新输入邮箱”合并输入，不是每条输入都在服务器上执行一帧。所以 viewer 按本地时间段重放，不调用通用的 `Replay`。接入时不要把它改成每条输入都在服务器执行一次。

viewer 的 `SparsePosePlayback` 用 `SnapshotBuffer` 平滑显示，32 个样本，延迟在 20～200ms 之间自适应：

- 样本时间是物理 tick × 20ms，表现时间从最新到达的样本推算。这不是经过 Gate UTC 校准的单向延迟。
- 重复或旧的 tick 不会重置插值。完整重同步会重建 playback。
- 播放头不会超过最后一个可显示的样本。服务器长时间暂停后恢复，插值能继续。

## 自己跑测试

Go 侧的发送预算、Gate 校时和写记录：

```sh
GOWORK=off go test -race -count=1 -run 'SendBudget' ./framework/sync/entitysync
GOWORK=off go test -race -count=1 -run 'ClockProbe|TCPWriteTrace' ./infra/network/gateway
```

C# SDK 自测，以及在真实生成工程上跑 Gate 校时、PB、Sync 和 Lockstep：

```sh
dotnet run --project client/dotnet/Roost.Client.Tests -- client/spec/packets.json
GOWORK=off go test -count=1 -timeout 10m -run '^TestClientSDKAgainstGeneratedPlayerTCP$' ./codegen/internal/roost
```

`scripts/test-client-dotnet.sh` 会跑这两步，同时跑其他客户端测试。

C++ 用 `-DROOST_BUILD_TESTS=ON` 构建 `client/cpp` 后用 CTest 跑，其中 `network_experience` 覆盖校时、插值、预测和诊断环。构建方法见 [C++ 客户端说明](../../client/cpp/README.md)。

## 限制

- 诊断链路只用来定位阶段，不会自动生成跨机的精确延迟报表。
- 客户端诊断没有单独拆出 native 工作线程到 Pump 的排队耗时。
- `Uncertainty` 只是估计。非对称链路下的时钟偏移和时钟漂移没有精确误差保证。
- 跨机时钟误差、生产负载，以及 Linux、移动设备、UE 上没有实测数据。物理 viewer 的插值只做过逻辑验证，没有做 Unity 渲染帧率压测。
- 不保证不同 PhysX 版本或不同平台的模拟结果一致，客户端预测是近似的。
- 发送预算在过载时不保证固定的交付期限。
- 没有 PVS、命中回溯和全局确定性回滚。
- 这些能力不改变 WAL、Remote、Saga 的持久化契约。
- native 库新增了导出函数（如 `roost_clock_probe`）。升级时要把动态库、头文件和托管绑定一起重新构建，不要用旧动态库配新客户端。
