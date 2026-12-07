# Roost native 客户端

这是一套 C++17 客户端，实现了 Core 的 TCP/RS v2 协议、业务 PB、EntitySync、Lockstep 和场景时间域。Unity、UE 和其他宿主共用同一个网络核心，业务状态只在消费线程上应用。要在原生宿主里接 Roost，或者想让 Unity 走原生网络层，就读这篇。原来的 C# 客户端继续保留。

## 最短用法

构建并安装 SDK：

```bash
cmake -S client/cpp -B /tmp/roost-client-build -DBUILD_SHARED_LIBS=ON
cmake --build /tmp/roost-client-build --parallel 4
cmake --install /tmp/roost-client-build --prefix /path/to/sdk
```

在你的工程里引用：

```cmake
find_package(roost_client CONFIG REQUIRED)
target_link_libraries(game PRIVATE roost::roost_client)
```

C/C++ 宿主启动时先检查 `roost_abi_version()==2`。托管绑定会自动检查。

## ABI 版本

当前 native 网络 ABI 是 **ABI 2**。和上一版相比，事件里多了结构化的请求状态，`roost_options` 里多了独立的心跳应答期限 `heartbeat_timeout_ms`。

ABI 2 和旧二进制不兼容。库、头文件和托管绑定要一起更新。

## 文件与职责

| 文件 | 作用 |
| --- | --- |
| `src/stream_transport.cpp`、`include/roost/transport.h` | 原 TCP 与新 Dual TCP/KCP/Hybrid 可靠字节流；共享会话、确认缓存、认证加密与故障接管。C ABI 供托管 SDK 复用。 |
| `src/client.cpp` | 每个连接一个网络线程，驱动传输、请求、心跳与 RS 编解码。Windows 用 Winsock，其他平台用 BSD sockets。用 CMake 编成静态库或动态插件，不依赖 Unity 或 UE。 |
| `include/roost/client.h` | C ABI。结构里只有定宽整数、指针和 `size_t`，不跨 ABI 传 STL、异常或分配器。`roost_poll` 返回的 payload 只在下一次 Poll 或 Destroy 之前有效，跨线程使用要先复制。 |
| `client.hpp` | 消费线程用的 C++ 封装：请求完成和失败回调、通用事件、Pump。`request_pb` 直接接收 protoc 生成的消息，不复制一份业务协议定义。 |
| `game_client.hpp` | 业务入口，可选完整 Protobuf runtime。提供 typed request/push 路由、DAO 变化和重置通知、Lockstep 路由，以及可选的有界指数退避重连。 |
| `lockstep.hpp` / `lockstep.h` | Lockstep：输入、哈希、追帧、乱序组装、C9 v2 恢复失败、CA01 分块快照、SHA-256 和业务状态哈希校验。C ABI 不用 STL，不抛异常。 |
| `time_domain.hpp` | 用估计出的服务端业务时间外推场景时间，处理暂停、倍率和单调性。 |
| `network_time.hpp`、`prediction.hpp`、`client_trace.hpp` | 显式的 Gate 时钟探测、有界的表现插值、输入 ACK 与重放，以及客户端应用和展示诊断。接入方法见[网络体验](../../docs/networking/network-experience.md)。新增的 `roost_clock_probe` 导出需要 native 库和 Unity 绑定一起更新。 |
| `views.h` | 可选的 Protobuf 视图 C ABI。加载 protoc 生成的 descriptor set，输出 Full、Delta、Remove，以及应用增量之后的完整 PB。给 UE 这类禁用异常的宿主用。 |
| `sync.hpp` | EntitySync：校验流、epoch、tick、对象代际和 Subject 版本，输出 Full、Delta、Remove。重复帧不通知。校验失败后等待下一个 Full。 |
| `protobuf.hpp` / `entity_views.hpp` | 可选的 Google Protobuf 完整 runtime。按 namespace、profile、encoding、schema 注册 DAO 类型。先解码并应用整批，再替换视图，回调拿到只读的前后快照。字段包装存在时才替换，集合不做 MergeFrom 追加。空 Delta 只推进版本。 |
| `unity/NativeClient.cs` | PInvoke 绑定。 |
| `unity/NativeGameClient.cs` | 把 native 事件转成业务请求回调和现有 C# EntityViews 的变化回调。复用 C++ 网络和已有的 C# DAO 解码，不再开第二条 TCP 连接。 |
| `unity/NativeLockstep.cs` | 绑定 native Lockstep 状态机。 |
| `unity/NativeReconnect.cs` | 可选的重连策略。 |
| `unreal/RoostClient.Build.cs` | UE 外部库接线参考。把 include 和对应平台的库放进这个模块。 |

### KCP Dual 短帧

当前客户端在已签名的 Open 与 UDP Confirm 中声明 `RC01`；Gate 确认后，该 Session 的 TCP 与 UDP 承载都使用 `RD05`。旧端应答时双方继续使用 `RD04`。接收端在握手时固定线格式，切换 Link 时保持该选择。新格式在 TCP 上省去 Session ID，UDP 仍携带完整的 16 字节 ID 供 Gate 路由。AEAD 计数器以及会话的块序号、累计确认和未消费块数都采用最短无符号变长整数，控制包省去数据序号。每个包继续使用完整的 16 字节认证标签。以计数器、确认值均小于 128的独立 ACK 为例，编码为 3 字节会话消息、23 字节 UDP 认证头及 16 字节标签，UDP 载荷由 80 字节降至 42 字节。缓存准入仍为每块预留 32 字节元数据，传输压缩不会扩大每个连接能持有的块数。

Native 不另存或补发实时小包密文。实时、恢复两条 lane 继续使用上游 KCP 的 ACK、正常 update/flush、拥塞控制及快重传。收包循环不单独冲刷 ACK。Dual 会话层按 lane 累计确认；已进入发送窗口的同 lane DATA 可捎带确认，否则累计四个新块或达到 `min(20ms, failover/8)` 的调度期限时独立确认。换代 Ready 后立即确认两条 lane。应用必须继续驱动 poll；传输确认不等于业务已处理。

#### SDK 与 ABI 2

使用普通 `roost_connect_dual`，或底层六参数 `roost_transport_create`。SDK 不提供实验性的 KCP 调参、计数或兼容壳。曾依赖这组工作树接口的 C/C++ 源码或绑定须删除相应调用并重新构建；已绑定这些符号的旧二进制不能直接替换动态库。它们不属于已提交的 ABI 2；现有的 `roost_options`、`roost_event`、托管插件调用和 ABI 版本保持不变。

CMake 和手写清单都应直接编译固定的 `third_party/kcp/ikcp.c` 一次。离线检查开启 `ROOST_BUILD_TESTS` 与 `BUILD_SHARED_LIBS`，构建 `roost_transport_test`、`roost_abi_smoke` 后执行 `ctest -R '^native_(kcp_baseline|abi_smoke|public_headers|public_exports)$' --output-on-failure`。测试覆盖原生 KCP 收发、会话累计 ACK、普通 C 消费者和公共头/动态符号，不需 Gate。

### KCP Hybrid 的移动网络恢复

默认 KCP 插件支持已协商 `RM01` 的 Hybrid。Unity 可在平台网络变更通知回到引擎线程后调用 `game.NotifyNetworkChanged()`，C++ 调用 `client.notify_network_changed()`，托管 .NET 调用 `game.Connection.NotifyNetworkChanged()`。C ABI 对应 `roost_network_changed`、`roost_transport_network_changed`。接入仍使用 KCP 端口、已固定的 X25519 公钥和原业务票据，默认构建即可使用。回调返回 true 表示受理探测。

客户端先从新 UDP socket 与原 Gate 交换带认证的路径挑战，验证完成后切换，沿用原 Session 的业务序号、累计 ACK 与未读数据。新一代使用新的流量密钥和防重放窗口。已交付的消息保持其前沿，未确认的可靠块可以在新路径重发。UDP 换路后另行认证本代 TCP 备用连接。TCP 握手在发送确认前失败时，客户端按 1、2、4、8 秒退避重试，健康 UDP 继续交付业务。确认结果不明时，本代暂停备用尝试，下一次主路径认证使用新代号。

收到新代 Ready 后，即使玩家只订阅服务器推送，客户端也会立刻发送两条 lane 各自的累计 ACK。Gate 收到新代的认证记录后开始发送业务，避免握手尚未结束时丢失第一个 KCP 分片。默认情况下，之后同一 lane 可用已进入 KCP 发送窗口的 DATA 携带 ACK，独立 ACK 的调度期限为 20ms（受 failover/8 限制），累计四个新块可提前确认。

新 UDP 不通时，客户端可用新 TCP 续传。两个旧承载同时失效时，网络 worker 会在 Session 恢复期限内自动尝试恢复。成功保留 Binding、pending 请求与 Sync 基线。业务主动关闭、Gate 进程或 Session 消失、超出恢复期限，按正常断线处理。KCP 的 TCP-only、UDP-only 或未协商 RM01 的旧 Gate 仍按原模式处理。

没有系统切网通知时，KCP 窗口仍有业务包且 UDP 静默，客户端可单独确认备用 TCP 的可用性。保护时间取 `3 × SRTT + 4 × RTTVAR + 20ms`，通常至少 200ms，上限为协商的接管期限。无有效样本时取 250ms，并遵守同一上限。静默达到保护时间的一半后可发送一次额外的 TCP Ping。只有这次探测收到认证 Pong、且整个保护时间内 UDP 都没有新进展时，才提早切到原 TCP。UDP 再次活跃会使此前的探测证据失效。如果旧 TCP 已明确关闭且 UDP 持续静默，客户端可以提前认证新 UDP 或新 TCP。普通空闲连接仍按协商期限探活。

自动恢复时，上述保护时间只用于等待新 UDP 的首份认证 Challenge。一旦收到 Challenge，客户端可以在本次握手的完整期限内等 Ready。该期限从尝试开始计算，取接管期限、客户端的连接超时和剩余 Session 恢复期限的一半三者中的最小值。无响应的新路由会尽早让位给新 TCP，已出现进展的较慢路由仍有时间完成第二次往返。

Unity 的原生与托管 Driver 在 Android/iOS 前台跟踪 Wi-Fi 与蜂窝类别，观察到切换时通知已连接的 Session。同类网络间无离线间隔的切换需接入系统路由事件，例如 Android 的默认网络回调。游戏接入此类事件后在 Driver Inspector 中关闭 `Watch Network Changes`，将系统事件投回 Unity 主线程再调用 `NotifyNetworkChanged()`。详细生命周期见 [Unity 接入手册](../unity/README.md)。

## QUIC 与移动网络切换

同一客户端可以同时提供两种 Dual 接入。调用 `ConnectDual` 选择 KCP 端口和部署时固定的 X25519 公钥。调用 `ConnectQuic` 选择 Gate 的 QUIC 端口，提供证书名称和可选的私有 CA PEM。QUIC/UDP 和备用 TLS/TCP 均使用 TLS 1.3 校验服务端身份，公有证书默认使用系统信任根。拨号目标是 IP、证书签给域名时，仍传证书上的域名。两种接入共用现有的业务票据、PB、Sync、Lockstep 和引擎线程回调。

| 客户端 | 建立 Hybrid 连接 | 收到平台网络变更通知后 |
| --- | --- | --- |
| C++ | `client.connect_quic(ip, port, ticket, "gate.example.com")` | `client.notify_network_changed()` |
| Unity Native | `game.ConnectQuic(ip, port, ticket, "gate.example.com")` | 在引擎线程调用 `game.NotifyNetworkChanged()` |
| 托管 .NET | `new ConnectionOptions { Host = host, Port = port, DualMode = DualMode.Hybrid, DualProtocol = DualProtocol.Quic, QuicServerName = "gate.example.com" }` | `game.Connection.NotifyNetworkChanged()` |

仅需加密 TCP 时向该端口传 `ROOST_DUAL_TCP` / `LinkMode.Tcp` / `DualMode.Tcp`，使用 TLS 1.3 over TCP。UDP 单承载用 `ROOST_DUAL_UDP` / `LinkMode.Udp` / `DualMode.Udp`。Hybrid 使用同一业务 Session，默认走 QUIC，必要时经已验证的 TCP 续传。切网通知会异步探测新的本地 UDP 路径。返回 true 表示请求已受理；路径挑战成功后才切换。引擎继续按原频率 Pump。账号重连只在业务 Session 关闭后处理。使用 C++ 的自动重连时在票据上填 `quic_server_name`，Unity 的重连票据对应 `QuicServerName`。

### 构建 QUIC 插件

`ROOST_WITH_QUIC` 是插件的 CMake 开关，不是 Gate 运行时配置。两种构建都保留原 TCP、KCP 三种模式及协商后的 KCP Hybrid/RM01。网络 ABI 均为 **2**，`roost_options` / `roost_event` 布局不变；版本号不表示新增函数一定存在，更不能代替能力探测。

| 已加载的 `roost_client` | 能力探测与 QUIC 调用 |
| --- | --- |
| 当前源码，`ROOST_WITH_QUIC=OFF`（默认） | 公开 QUIC 符号仍可链接，`roost_has_quic()` 为 0；`roost_connect_quic` 返回 0，低层 `roost_transport_create_quic` 返回空指针。.NET 与 Unity 选择 QUIC 会报 `NotSupportedException`，不会改用 KCP。 |
| 当前源码，`ROOST_WITH_QUIC=ON` | 将同源 Go QUIC/TLS 传输静态链接到插件；`roost_has_quic()` 为 1（Unity `NativeClient.SupportsQuic` 为 true）。表明可以尝试 QUIC，不能代替证书校验、握手或换路成功。 |
| 新绑定配旧 ABI 2 插件 | 旧插件可能连探测函数或切网导出都没有。按目标架构同时更换插件与绑定，再探测；不要把缺符号当作正常的 OFF 构建。 |

宿主在进程运行期间保持启用 QUIC 的插件加载。

```bash
cmake -S client/cpp -B /tmp/roost-client-quic -DROOST_WITH_QUIC=ON -DBUILD_SHARED_LIBS=ON
cmake --build /tmp/roost-client-quic --parallel 4
scripts/test-gate-quic.sh
```

本机构建使用仓库要求的 Go 工具链和 cgo。交叉编译按每个 SDK、架构分别构建 `roost_quic.a` 与同目录的 `roost_quic.h`。从仓库根目录执行 `CGO_ENABLED=1 GOOS=<target> GOARCH=<arch> CC=<target-compiler> go build -buildmode=c-archive -o /path/to/roost_quic.a ./client/cpp/quicbridge`，然后向对应架构的插件 CMake 传入 `-DROOST_WITH_QUIC=ON -DROOST_QUIC_ARCHIVE=/path/to/roost_quic.a`。Android 使用 NDK 提供的目标编译器，Apple 真机与模拟器分别使用相应 SDK 和部署目标。UE 使用安装的静态 SDK 时，把 `roost_quic.a` 放在平台目录的客户端静态库旁，随附的 `RoostClient.Build.cs` 会链接两者。Windows 编译 c-archive 需要支持 cgo 的目标 C 编译器。交付前在目标设备验证系统信任根、网络变更通知和切换。浏览器客户端沿用 WebSocket。

## 线程规则

- 生命周期操作和 Poll 只在消费线程调用。C++ 和 C# 便利层也只在消费线程使用。
- C ABI 的 request 可以从多个线程并发提交，但不能和 Destroy 同时发生。
- 网络线程选下一个包、给心跳取序号，都和请求准入在同一把锁里完成，编码和 socket 操作在锁外。所以不管请求从哪个线程提交，线上的序号都严格按发送顺序递增，Gate 的递增序号校验不会误断连接。
- 不要在 C++ Pump 的回调里销毁客户端，也不要在回调里重入 Pump 或 Connect。退出 Pump 之后再处理生命周期。
- Dispose 和 Destroy 会通知网络线程退出并 join，不会留下后台连接。
- 业务 socket 由网络线程独占。请求准入、取消和停止会通知并唤醒 select，不再等待下一次 10ms 轮询；10ms 仍用于定时推进和通知异常时兜底。关停不是硬实时的，DNS 等同步连接准备不由该通知中断。

## 连接

原有 `connect(address, port, ticket)` 继续直连旧 TCP 端口。Dual 使用新的监听和固定公钥：`connect_dual(address, port, ticket, ROOST_DUAL_HYBRID, public_key)`，mode 1 / 2 / 3 分别为 TCP / UDP / Hybrid。C API 为 `roost_connect_dual`，Unity `NativeClient.ConnectDual` 默认 Hybrid。详细配置、预算与验收入口见 [Gate 双链路](../../docs/networking/gateway-dual-transport.md)。

Hybrid 接管不产生 Closed/Ready，也不重置 pending request 或 Sync 基线。请求 SENT / transport write 完成在原 TCP 表示实际 socket 写出，在 Dual 表示可靠会话缓存准入；数据仍保存到对端传输 ACK，不代表业务已经执行。新增导出没有改变 ABI 2 的既有结构布局，但旧插件没有这些函数。请配套升级头文件和插件：新版 `game_client` 根据票据在运行时选择 TCP、Dual 或 QUIC，即使只传普通 TCP 票据，链接时也需要相应导出。


`roost_connect` 返回成功只表示开始尝试连接。收到 READY 才说明握手成功。连接失败时会收到 CLOSED，里面带着原因。

每次连接有独立的 generation，就是事件里的连接计数。

### 鉴权首包的连接代号

鉴权首包会把票据包进一个**连接代号**信封：`0x00 'G' <8 字节大端代号> <票据>`。

- 每次 `roost_connect`（包括重连）都取一个进程内的新代号：`max(上一个 + 1, 当前 UTC Unix 纳秒)`。
- 进程里所有 `roost_client` 共用同一个递增序列。
- 同一会话跨 Gate 重连时，Game 靠它认出迟到完成的旧握手，不让旧握手断开新连接。
- 业务鉴权只看到票据原文。
- 票据为空或以 `0x00` 开头时原样发出，由服务端拒绝。

这个连接代号和事件里的连接 generation 不是一回事。信封布局见[客户端说明](../README.md)里“鉴权首包的连接代号”一节。

## 重连

默认由业务自己决定何时重连。也可以开启自动策略：C++ 调 `game_client.configure_reconnect`，Unity 创建 `NativeReconnect`。

| 项 | 规则 |
| --- | --- |
| 触发 | 只有连接成功之后的断线才触发。首次连接失败由业务处理。 |
| 默认次数与间隔 | 最多 8 次，从 1 秒开始指数退避，30 秒封顶。 |
| 票据和地址 | 每次尝试都用业务异步准备好的新 ticket 和数值地址。 |
| provider | 返回空表示还在准备，继续等待。抛错算一次失败。provider 不能阻塞。 |
| 回调 | 尝试、成功、耗尽、错误。 |
| 主动离线 | 先停止策略。 |
| 恢复业务 | 重新登录和重新订阅由业务完成。未完成的请求不会自动重发。 |

移动端进入后台时，由引擎断开连接。回到前台后重新取票、重新连接。客户端不保证后台保活。

## 请求与失败

### 准入

C ABI 的请求返回 sequence=0 表示没有准入。C++ 和 C# 便利层准入失败时抛异常。

队列容量同时算上等待响应的请求和已完成但还没被消费的请求。

### 完成

已准入的请求最终以 RESPONSE 或 REQUEST_FAILED 结束。连接级的 CLOSED 会让所有未完成的请求失效。

事件类型：

| 事件 | 含义 |
| --- | --- |
| `ROOST_READY` | 握手成功 |
| `ROOST_RESPONSE` | 请求收到响应 |
| `ROOST_PUSH` | 服务端推送 |
| `ROOST_REQUEST_FAILED` | 请求失败，原因看 `status` |
| `ROOST_CLOSED` | 连接关闭，带失败原因 |
| `ROOST_SENT` | `roost_notify` 已完整写入 socket |

REQUEST_FAILED 的 `status`：

| status | 含义 |
| --- | --- |
| `ROOST_TIMEOUT_UNSENT` | 发送前已过期，请求没有发出 |
| `ROOST_TIMEOUT_UNKNOWN` | 已发出，等响应超时，服务端是否执行未知 |
| `ROOST_CANCELED_UNSENT` | 发送前被取消，请求没有发出 |
| `ROOST_CANCELED_UNKNOWN` | 发出后被取消，服务端是否执行未知 |
| `ROOST_INVALID_PAYLOAD` | C++ 层业务解码失败 |

`roost_cancel` 是尽力取消。响应和取消同时到达时，只会消费其中一个终态。

**超时不等于服务器没有执行。** 看到 `*_UNKNOWN` 时，业务要按结果未知处理。

### 通知

`roost_notify` 支持 PB（kind=0）和 Lockstep（kind=2）。`SENT` 只表示已完整写入 socket，不是业务确认。

### 期限

- 网络帧有载荷上限。
- 写入、连接鉴权、心跳和请求都有期限。计时用 steady_clock。
- `roost_request_with_timeout` 可以给单个请求指定期限，从准入时开始算。
- 心跳间隔 `heartbeat_ms` 和应答期限 `heartbeat_timeout_ms` 分开配置。`heartbeat_timeout_ms` 为 0 时用 `request_timeout_ms`。

### 事件队列满

事件队列满时，客户端关闭连接，清掉队列里的事件，发一个终态 CLOSED，并丢弃当前的 Sync 基线。它不会丢掉单条 Delta 继续运行。

这次关闭会让还没派发的响应也变成结果未知。

## 端点地址

端点必须是数值形式的 IPv4 或 IPv6 地址。DNS 解析和候选地址选择交给引擎或平台异步完成，这样销毁客户端时不会卡在不可取消的系统 DNS 调用上。

移动网络下，用平台解析出的当前地址，包括 IPv6。不要在游戏逻辑里写死公网 IP。

## 接收实体同步

C++ 用 `entity_views` 接 DAO 同步推送：

```cpp
roost::client connection;
roost::entity_views entities;
entities.register_dao<roost::dao::sync::SyncPlayerDao>("player", "default");
connection.on_event = [&](const roost::client_event& event) {
    if (event.type == ROOST_CLOSED) { entities.reset(); return; }
    if (event.type != ROOST_PUSH || event.kind != 1) return;
    std::vector<roost::protobuf_change> changes;
    try {
        if (!entities.receive(event.payload.data(), event.payload.size(), changes)) return;
    } catch (...) {
        connection.disconnect(); entities.reset(); throw;
    }
    for (const auto& change : changes) {
        // change.wire.kind: full / delta / remove
        // previous/current: 不可变 PB 完整状态；Remove 的 current 为空。
        // 在此更新引擎展示；Remove 表示不可见，不代表业务实体销毁。
    }
};
```

完整可运行的消费者见 `tests/gate.cpp`。

生成代码：

- DAO schema 和服务端一起生成，不要手写通用字段字典。
- 业务 PB 从 `protocol/proto/protocol.proto` 生成，DAO 从 `db/dao_sync.proto` 生成。
- 需要完整 Protobuf runtime 的 reflection，protobuf-lite 不行。
- 所有目标平台都要用版本匹配的 protoc 和 runtime。

### 同步格式

DAO 同步要求 `sync_format=3`：

- map 支持按 key 更新和删除。
- list 支持按索引更新和追加。
- 嵌套的 struct、map、list 支持递归子字段补丁。
- 全量、密集变化和清空可以用整字段替换。

服务端、生成的 proto 和客户端库要同时更新，旧格式会被明确拒绝。语义和回退规则见 [DAO PB 同步](../../docs/core/dao-sync-protobuf.md)。

### 线程

Sync 元数据解码和 PB 应用都在消费线程上做，网络帧解析和 I/O 在网络线程上做。引擎状态不会被多个线程同时修改。

视图按整帧 staging map 更新。

## Lockstep

每场比赛创建一个独立的 `lockstep_client`：

- sender 用 `connection.notify(commandID, 2, payload, completion)`。确认通知失败时，终止这场比赛的恢复。
- 广播 ID 的 kind=2 推送交给 `receive`。
- simulate 按顺序执行，每帧只执行一次。

默认参数：

| 参数 | 默认值 |
| --- | --- |
| 乱序预算 | 256 帧 |
| 重发追帧 | 连续 64 个停滞的广播包之后 |
| 快照预算 | 4MiB，上限 64MiB |

重发追帧按停滞的包数触发，不按墙钟定时。`lockstep_client` 不创建模拟线程，也不自动跑固定步长。

### 快照与失败

- 快照分块只缓存一份。完整的 SHA-256 校验通过后才调用 restore，业务提供恢复后的状态 hash。
- 校验、模拟、恢复或不可服务通知中任何一步失败，这场比赛就终止。不要吞掉异常继续模拟。
- 重连后重新创建实例，由业务选择追帧起点和恢复策略。
- 直接用低层 assembler 时，应用快照后要显式调用 `resume_after_snapshot(frame)`。

## Unity 接入

Unity 用 `NativeGameClient`：

```csharp
var options = NativeClient.DefaultOptions;
options.Heartbeat = 15000;
options.HeartbeatTimeout = 5000;
var game = new NativeGameClient(options);
game.Ready += OnReady;
game.Closed += OnClosed;
game.EntityChanged += OnEntityChanged; // Full / Delta / Remove，含前后状态
game.EntitiesReset += ClearScene;
game.Error += OnError;
// game.Subscribe(pushID, Reply.Parser.ParseFrom, OnReply) 返回可 Dispose 的订阅。
// game.Request(reqID, replyID, request.ToByteArray(), Reply.Parser.ParseFrom,
//              OnReply, OnRequestFailed) 返回 sequence，供 game.Cancel(sequence)。
// 每个比赛在 Ready/业务重新入场成功后创建 NativeLockstep，旧实例先 Dispose。
// Update: game.Pump(); 可选 reconnect.Tick();
```

完整可运行的用法见 `tests/game.cpp` 和 `tests/managed/Program.cs`，覆盖业务 PB、native Lockstep 和断线恢复。真实生成的 DAO 加 Gate 见 `tests/gate.cpp`。

- 在 Update 里先调 `Pump`，再调重连的 `Tick`。
- 场景时间沿用 `Roost.Client.SceneTimeDomain`，实体视图沿用已有的 EntityViews 和 PB codec。不要再建一条网络连接。
- 进入后台时，停止重连策略并 Disconnect。回到前台后重新获取票据。
- 销毁时先 Dispose 比赛和重连对象，最后 Dispose game。

### 在回调里 Dispose

`NativeGameClient` 允许在消费线程的回调里 Dispose。Error、请求成功和失败、Notify、PB 推送、校时和实体事件，都会逐个观察者检查是否已销毁。解析器或前一个观察者销毁了客户端，后面的业务回调就不再调用。错误观察者自己抛错，不会再递归报告。

这条保证只在 C# 托管层。C++ 对象仍然不能在自己的 Pump 里销毁。

Unity 正式打包、Driver 和示例见 [Unity 接入](../unity/README.md)。

## UE 接入

禁用 C++ 异常的 UE 模块用 `client.h`、`lockstep.h` 和 `views.h` 三个 C ABI 头文件，不要直接 include 会抛异常的 C++ 便利层。C++ 便利层需要异常支持。UE 模块可以只通过 C ABI 调用已编译好的库，不用改引擎的全局异常设置。

- UE Tick 里先调 poll，再访问 UObject。
- C ABI 的返回值都要检查。错误不会以异常形式跨过 ABI。
- Lockstep 回调在调用线程上同步发生，输入指针只在回调期间有效。不要在回调里销毁或重入实例。
- `roost_views_receive` 返回的数组在下一次 Receive、Reset 或 Destroy 之前有效。跨线程使用要先复制。

### DAO 视图

生成 DAO descriptor set（proto path 按项目设置）：

```bash
protoc --include_imports --descriptor_set_out=dao.desc db/dao_sync.proto
```

注册时写 namespace、profile、schema 和完整消息名，和服务端保持一致。

返回的是合并好的完整 PB，宿主可以直接用生成的消息 Parse，不要自己 MergeFrom 增量。整包失败时基线被清空，重新连接或订阅后会收到 Full。

### 链接依赖

`unreal/RoostClient.Build.cs` 是外部模块的接线参考：Windows 自动链接 `ws2_32.lib` 与 `bcrypt.lib`，若平台库目录下同时放有 `roost_quic.a`，也会自动链接该静态库及对应平台的系统库/框架。PB 视图库依赖的 Protobuf、Abseil 等库需要按目标平台的 runtime 和编译器版本一起链接或打包。

## 构建

### macOS 和 Linux

主机上可以编共享库（Unity 动态插件）或静态库（UE 和其他宿主），命令见[最短用法](#最短用法)。静态库去掉 `-DBUILD_SHARED_LIBS=ON` 即可。

默认的基础网络和 Lockstep 库不依赖 Protobuf，也不依赖 OpenSSL。需要 C ABI DAO 视图时，配置时加上：

```bash
-DROOST_WITH_PROTOBUF=ON -DCMAKE_PREFIX_PATH=/path/to/target-protobuf
```

**跨平台编译时必须用目标平台的完整 Protobuf runtime。** 不要把 macOS 主机上的库链接进 Android 或 iOS。

CMake 选项：

| 选项 | 默认 | 作用 |
| --- | --- | --- |
| `BUILD_SHARED_LIBS` | `OFF` | 编成共享库（引擎动态插件） |
| `ROOST_WITH_PROTOBUF` | `OFF` | 编入需要完整 Protobuf runtime 的 C ABI DAO 视图 |
| `ROOST_WITH_QUIC` | `OFF` | 静态链接 Go QUIC/TLS 传输（配合 `ROOST_QUIC_ARCHIVE` 支持交叉编译） |
| `ROOST_BUILD_TESTS` | `OFF` | 编译回环和 Sync 测试 |
| `ROOST_PROTOBUF_TESTS` | `OFF` | 编译生成 DAO 的 Protobuf 测试 |
| `ROOST_DEMO_ROOT` | 空 | 生成的 game-demo 目录，设置后编译 Gate 联调客户端 |

### Windows

在 MSVC 开发者终端里用同一个 CMake 入口，配置时加 `-A x64`，构建时加 `--config Release`。会自动链接 `ws2_32` 和 `bcrypt`。

### Android

需要本机装好 NDK。API level 按项目的最低版本调整：

```bash
cmake -S client/cpp -B /tmp/roost-android \
  -DCMAKE_TOOLCHAIN_FILE="$ANDROID_NDK_HOME/build/cmake/android.toolchain.cmake" \
  -DANDROID_ABI=arm64-v8a -DANDROID_PLATFORM=android-24 \
  -DBUILD_SHARED_LIBS=ON
cmake --build /tmp/roost-android --parallel 4
```

### iOS

需要完整的 Xcode，静态链接。模拟器和真机分别构建，不要混架构：

```bash
cmake -S client/cpp -B /tmp/roost-ios -G Xcode \
  -DCMAKE_SYSTEM_NAME=iOS -DCMAKE_OSX_ARCHITECTURES=arm64 -DBUILD_SHARED_LIBS=OFF
cmake --build /tmp/roost-ios --config Release
```

### 放进 Unity

把 `roost_client.dll`（Windows）、`libroost_client.dylib`（macOS）或 `libroost_client.so`（Android）放进 Unity 工程时，配置好对应的平台和架构。iOS 绑定用 `__Internal`，其他平台用插件名，见 [Unity iOS 原生插件](https://docs.unity.com/en-us/engine/6000.6/manual/platform-specific/iphone/ios-developing/plugins-for-ios/ios-native-plugin-create)。

工具链参数参考 [Android NDK CMake](https://developer.android.com/ndk/guides/cmake) 和 [CMake Apple/Android 工具链](https://cmake.org/cmake/help/latest/manual/cmake-toolchains.7.html)。SDK、签名、插件导入、移动网络权限和打包由引擎工程负责。

## 运行测试

```bash
bash scripts/test-client-cpp.sh
# 加上 Protobuf 和托管测试；前缀指向官方完整 Protobuf C++ runtime 和 protoc，二者版本一致：
ROOST_MANAGED_TESTS=1 ROOST_PROTOBUF_TESTS=ON ROOST_PROTOBUF_PREFIX=/path/to/protobuf bash scripts/test-client-cpp.sh
# 生成 game-demo 的正式 Gate/Nest/WAL 联调，以及同一会话跨两个 Gate 的迟到握手：
ROOST_GATE_CPP=1 ROOST_PROTOBUF_PREFIX=/path/to/protobuf bash scripts/test-gate-client.sh
# macOS 动态库 PInvoke 冒烟（替换成自己的构建目录）：
DYLD_LIBRARY_PATH=/tmp/roost-client-build dotnet run --project client/cpp/tests/managed/NativeInterop.csproj
```

`ROOST_MANAGED_TESTS=1` 会构建共享库并运行 `tests/managed` 下的托管测试，其中包括 `DisposalTests.cs` 的回调内 Dispose 用例。

### 用 sanitizer 跑

CMake 配置时追加：

```bash
-DCMAKE_CXX_FLAGS="-fsanitize=address,undefined -fno-omit-frame-pointer -g" \
-DCMAKE_EXE_LINKER_FLAGS="-fsanitize=address,undefined"
```

同时把 `ROOST_WITH_PROTOBUF`、`ROOST_PROTOBUF_TESTS`、`ROOST_BUILD_TESTS` 设为 `ON`，并给出正式的 Protobuf 前缀。构建后运行：

```bash
ctest --test-dir <build> --output-on-failure
```

macOS 要设置 `ASAN_OPTIONS=detect_leaks=0`，因为 Apple 的 runtime 不支持 LeakSanitizer，所以 macOS 上没有泄漏检查。

## 平台支持

| 目标 | 已提供 |
| --- | --- |
| macOS arm64 | BSD sockets、静态和动态库、C/C++ 与托管绑定 |
| Linux | BSD sockets 与 CMake |
| Windows x64 | Winsock 生命周期、DLL 导出、MSVC CMake |
| Android arm64 | NDK CMake 与 Unity 绑定 |
| iOS arm64 | CMake 静态库与 `__Internal` 绑定 |
| UE | C ABI 与 External Module 接线 |

macOS 上 Unity Editor、Mono/IL2CPP Player、可见集容量和 TCP 故障的实测数据见[客户端性能报告](../../docs/performance/README.md)。

移动路径恢复的真实 Gate 联调使用默认 KCP 插件。macOS arm64 上 C++、托管 .NET 和 Unity 绑定均覆盖主动连续换两条 UDP 路径及两个旧承载失效后自动重建 TCP。Linux arm64 的 C++ 插件也完成这两项及新备用 TCP 首次拒绝后重试，每项连续三轮。手机运营商网络及系统通知仍需真机验证。

## 限制

- 原 TCP 与 KCP Dual 包含在默认构建中；启用 `ROOST_WITH_QUIC` 后，同一个原生库还可连接 Gate QUIC 端口的 TLS/TCP、QUIC/UDP 与 Hybrid。WebSocket 由托管 SDK 提供。
- 端点只接受数值 IP。域名要先由平台异步解析。
- Windows、移动端（Unity/IL2CPP）和 UE 工程的原生与 QUIC 集成未在真机实跑，交付前需在目标设备上验证系统 CA、前后台切换以及 Wi-Fi 与蜂窝网络切换。
- 跨 Gate 迟到握手测试为单机多进程场景，未做跨机器验证。
- 客户端测试不提供网络吞吐或低端设备容量数据，大可见集的客户端容量需在目标设备上实测。
- 没有后台保活。移动端进入后台后要断开，回到前台重新取票连接。
- 关停会主动唤醒网络线程，但不是硬实时的；仍受线程调度和同步连接准备影响。
