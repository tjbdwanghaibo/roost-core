# Unity 客户端接入

`client/unity` 是 Roost 的 Unity 包源码。它把 C# SDK `Roost.Client` 接到 Unity 主线程上：每帧驱动网络、派发回调，WebGL 上换成浏览器 WebSocket。要在 Unity 游戏里连 Roost 服务端时读这篇。

## 最短用法

缺省走托管路线，只要 .NET SDK。先打包：

```bash
python3 scripts/client/build-unity.py --managed-only --output /tmp/roost-unity-sdk
```

在 Unity Package Manager 里用 **Add package from disk** 选 `/tmp/roost-unity-sdk/com.roost.client/package.json`。再把服务端导出目录的 `csharp/` 用 `roost client sync` 同步进 Unity 工程，引用 `Roost.Client`、`Roost.Client.Codecs` 与 Google.Protobuf 3.31.1。

然后在一个持续存在的 GameObject 上加 `RoostClientDriver`，在主线程上连接：

```csharp
var client = new GameClient(RoostPlatform.Configure(new ConnectionOptions { WebSocketUrl = wsUrl, AutoReconnect = true }));
driver.Attach(client);                                   // RoostClientDriver：每帧先 RoostPlatform.Poll，再 Pump
await client.Connection.ConnectAsync(ticketProvider);    // 在主线程上
```

这段代码所有平台通用。`wsUrl` 是 portal 进服应答返回的地址，见[经 WebSocket 连接与 Unity WebGL](#经-websocket-连接与-unity-webgl)。非 WebGL 平台也可以连 TCP：不设 `WebSocketUrl`，改设 `Host` 和 `Port`。更多用法见[客户端手册](../README.md)的“标准业务入口”一节。

## 选择接入路线

| | 托管路线（缺省） | 原生路线（可选） |
|---|---|---|
| 入口 | `GameClient` + `RoostClientDriver` | `NativeGameClient` + `RoostNativeDriver` |
| 玩家到 Gate 的默认连接 | 纯 C# TCP；也支持 WebSocket | `client/cpp` 原 TCP |
| 可选 Gate KCP Dual | 非 WebGL，可经同版本原生插件使用 `DualGateTransport`；纯托管包不含插件 | 非 WebGL，`NativeGameClient.ConnectDual`；插件默认包含 KCP |
| 构建要求 | TCP / WebSocket 只需 .NET SDK；使用 Dual 还需目标平台的原生插件 | CMake、C++17 编译器、.NET SDK、protoc，按平台构建原生插件 |
| WebSocket / WebGL | 支持；WebGL 只能用浏览器 WebSocket | 不支持 |
| 适合 | 大多数项目 | 要原生网络内核的项目，例如网络线程与 Unity 主线程隔离、移动端原生 socket 行为，或要与 C++ 客户端行为一致 |

两条路线的业务 PB 与 EntitySync 都复用 `Roost.Client` 和同一份导出的 C#。玩家到 Gate 不支持 QUIC。表中的 KCP Dual 不对接 [5v5 房间示例](../../docs/genres/moba.md)的 `nettransport.KCPTransport`；房间传输与 Gate 传输不能互拨。

同一个连接只选一条路线，不要让两个 Driver 同时消费。

## 托管路线接入

缺省的 TCP / WebSocket 路线不需要原生插件或 C++ 构建环境。若要保留 `GameClient` 的业务 API 但改用 Gate KCP Hybrid，在非 WebGL 平台安装包含同版本 `roost_client` 插件的包，将 `ConnectionOptions.Host` / `Port` 指向 Dual 监听，设置 `DualMode = DualMode.Hybrid`、`DualServerPublicKey = publicKey`（部署提供的 32 字节 X25519 公钥，编码为 64 个十六进制字符）。不要同时设置 `WebSocketUrl`、`TransportFactory` 或启用 `PumpDriven`；连接和 Pump 仍按下面的步骤执行。

1. 把服务端导出目录的 `csharp/` 用 `roost client sync` 同步进 Unity 工程，直接编译。导出目录由 `roost.yaml` 的 `client_export` 配置，见[客户端手册](../README.md)的“前后端公共协议目录（client_export）”一节。
2. 引用 `Roost.Client`、`Roost.Client.Codecs` 与 Google.Protobuf 3.31.1。
3. 在持续存在的 GameObject 上加 `RoostClientDriver`，调用 `Attach(client)`。
4. 用 `client.Connection.ConnectAsync` 连接。用法见[客户端手册](../README.md)的“标准业务入口”一节。

`Attach` 之后，`RoostClientDriver` 每帧在主线程上先轮询 WebGL 浏览器桥接，再调 `Pump`。非 WebGL 平台上轮询什么也不做。Driver 销毁时会 `Dispose` 掉 client。

## 经 WebSocket 连接与 Unity WebGL

托管路线可以经 WebSocket 连玩家接入，也就是嵌入式玩家接入或独立 Gate 上开的 `websocket` 监听。做法：

1. 登录时在 portal 的进服请求里带 `"transport":"ws"`。
2. 把 portal 返回的完整 `ws(s)://` 地址填进 `ConnectionOptions.WebSocketUrl`。

其余用法不变。编辑器、桌面与移动端用 SDK 自带的 `ClientWebSocket`。

**WebGL 只能走托管路线**，因为浏览器里没有原生插件，也没有套接字。WebGL 上要换两样东西：调度改成 `PumpDriven`，传输改成浏览器 WebSocket。包里的 `RoostPlatform` 会按平台替你换好，浏览器桥接也在包里，游戏不用再从冒烟工程拷代码。用法就是[最短用法](#最短用法)那段代码：

- WebGL 上，`RoostPlatform.Configure` 设 `PumpDriven = true`，`TransportFactory` 设为浏览器 WebSocket。
- 其他平台上，`Configure` 原样返回选项。
- `RoostClientDriver` 每帧先调 `RoostPlatform.Poll`，再 `Pump`。

完整示例和不 `Pump` 的后果见[客户端手册](../README.md)的“C# 经 WebSocket 连玩家接入（含 Unity WebGL）”一节。

### 开房间

开房间 SDK（`Roost.Client.Relay`）的用法相同：

- `RoostPlatform.Configure(new RelayClientOptions { … })` 在 WebGL 上设 `Transport = Ws`、`PumpDriven = true` 和浏览器传输。
- `RoostPlatform.CreateLobby(url, gt2)` 在 WebGL 上用 `UnityWebRequest`，并以 `pumpDriven` 构造。
- 游戏每帧先调 `RoostPlatform.Poll()`，再调 `relay.Pump()`。
- 建房和加入请求的 `Transport` 填 `options.Transport`。

### 包里的 WebGL 相关文件

| 包里的文件 | 作用 |
|---|---|
| `Runtime/RoostPlatform.cs` | 按平台选传输：`InBrowser`、`Configure(ConnectionOptions)`、`Configure(RelayClientOptions)`、`CreateLobby`、`Poll`。只在 WebGL 播放器里（`UNITY_WEBGL && !UNITY_EDITOR`）改选项，编辑器切到 WebGL 目标时仍用 SDK 自带传输 |
| `Runtime/BrowserWebSocket.cs` | 浏览器 WebSocket 的 C# 一侧，同时实现 `IGateTransport` 与 `IRelayTransport`。每帧 `PollAll` 把 JS 排好的字节交给 SDK 的读循环，续行在主线程。发送直接交给浏览器、同步完成，积压超过 16 MiB 当写失败。浏览器句柄 Open 一次、Dispose 时 Close 一次。调用前令牌已取消（此时 SDK 已先 Dispose 了这个连接）或对象已 Dispose 时，`ConnectAsync` 不打开句柄，直接以取消或 `ObjectDisposedException` 结束。连接中途令牌取消时，下一次 `PollAll` 以取消结束并关句柄 |
| `Runtime/WebGL/RoostWebSocket.jslib` | JS 一侧：收到的二进制消息排成字节队列，不从 JS 回调 C#。文本消息当协议错误，关掉连接 |
| `Runtime/UnityWebRequestLobbyHttp.cs` | lobby 的 `ILobbyHttp`，经 `UnityWebRequest` 在主线程上发请求，答复在主线程完成。其他平台也能用 |
| `Runtime/Roost.Client.Relay.dll` | 开房间 C# SDK，与 `Roost.Client.dll` 一起由 `build-unity.py` 放进包。`Roost.Unity` 引用两者 |

`--managed-only` 打出的包够 WebGL 用。[`client/dotnet/unity-webgl-smoke`](../dotnet/unity-webgl-smoke/README.md) 里的 GateSmoke 与 RelaySmoke 只用包里的桥接，可以当参考。

包里原生绑定的 C# 源码在 WebGL 上也参与编译。只要不调用原生路线，就不会去找原生库。

## 构建可导入包

`scripts/client/build-unity.py` 在仓库根目录执行。输出目录必须是新目录，脚本不修改业务 Unity 工程。

不要直接导入仓库里未经构建的 `client/unity`：那里没有 DLL、native 插件和示例生成物。

### 托管包

只要 .NET SDK，不要 CMake、C++ 编译器和 protoc：

```bash
python3 scripts/client/build-unity.py --managed-only --output /tmp/roost-unity-sdk
```

包里有：

- `Roost.Client.dll`、`Roost.Client.Relay.dll`。
- `RoostClientDriver` 等主线程 Driver。
- `RoostPlatform` 与 WebGL 浏览器桥接（`BrowserWebSocket`、`RoostWebSocket.jslib`、`UnityWebRequestLobbyHttp`）。
- 原生绑定的 C# 源码。`RoostNativeDriver` 引用它，没有插件时只在真用原生路线时才报找不到库。
- IL2CPP 保留声明与稳定 GUID。

包里没有 native 插件和原生示例，`build-info.json` 的 `target` 是 `managed`。`Roost.Client.Codecs`、Google.Protobuf 与导出的 C# 仍按[托管路线接入](#托管路线接入)放进业务工程。

### 原生包

要求 CMake、C++17 编译器、.NET SDK 和 protoc：

```bash
python3 scripts/client/build-unity.py --target macos --output /tmp/roost-unity-sdk \
  --protoc /path/to/protoc
```

得到 `/tmp/roost-unity-sdk/com.roost.client/package.json`，在 Unity Package Manager 里用 **Add package from disk** 选它。包里有托管 DLL、原生绑定、插件导入规则、主线程 Driver、IL2CPP 保留声明、稳定 GUID 和源码指纹。

`--target` 支持的平台：

| 目标 | 说明 |
|---|---|
| `macos` | macOS ARM64，缺省值 |
| `windows`、`linux` | x86_64，在对应宿主上构建 |
| `android` | Android ARM64，需要 `ANDROID_NDK_HOME` |
| `ios` | iOS ARM64，Xcode 静态库，使用 `__Internal` |

移动包可以用 `--merge-plugins-from /path/to/host/com.roost.client` 合入同一份源码构建的 Editor 插件。源码指纹不同时会拒绝合入。

需要 KCP Hybrid 时，按目标 Editor 和 Player 平台配套更新绑定与原生插件；ABI 版本同为 2 不保证旧插件有新增的 Dual 和换网导出。桌面 C# 联调不代替 Windows、Android/iOS、IL2CPP 或运营商网络的实机验收。交付前在目标设备验证插件加载、固定的 Gate 公钥、前后台生命周期及 Wi-Fi/蜂窝切换；WebGL 只走浏览器 WebSocket，不加载原生插件。

## 原生路线接线

原生路线的网络内核来自 `client/cpp`，支持原 TCP 和独立端口上的 KCP Dual，不支持 WebSocket。Unity 主线程通过 `RoostNativeDriver` 消费事件，不会再开第二条 C# TCP 连接。业务 PB 和 EntitySync 复用 `Roost.Client` 与项目生成的 DAO codec。

网络 ABI 版本是 2。插件、绑定和 DLL 必须一起更新。

1. 在持续存在的 GameObject 上添加 `RoostNativeDriver`。业务先异步完成 DNS 解析和账号取票，再传入数值 IP 和当前票据。每次连接（包括重连）时，native 库会自动在鉴权首包里带上新的连接代号，业务不用处理。连接代号见[客户端手册](../README.md)的“鉴权首包的连接代号”一节。
2. 创建 `NativeGameClient`，注册 PB 回复和推送的 parser，以及 EntityViews 的 DAO、profile、schema codec。用生成的 `Parser.ParseFrom(payload).Apply(previous)` 合并增量。Full、Delta、Remove 都通过 `EntityChanged` 通知，不要把 delta 当完整 DAO 覆盖。
3. 需要重连时创建 `NativeReconnect`。然后调用 `driver.Attach(game, reconnect)` 和 `game.Connect(...)`。`Attach` 把所有权交给 Driver，不要再另外调用 Pump 或 Tick。每帧回调预算默认 64，可以在 Inspector 里调。回调在 Unity 主线程上执行。
4. 业务请求失败或超时，按业务的幂等规则处理。超时的请求可能已经执行，重连也不会自动重发。重连的票据 provider 只读取异步准备好的新票据，不能阻塞主线程。首次连接失败由业务处理。
5. Driver 被禁用或进入后台时，停止重连并断开。重新启用或回到前台时发出 `ResumeRequested`，由业务重新取票登录，不会重用旧会话自动恢复。销毁或主动退出时调用 `Detach`，并先释放依赖 game 的 Lockstep 对象。不要在后台或禁用状态下调用 `Attach`。

### 移动端前台切网

原生路线显式连接 Dual 监听：`game.ConnectDual(address, port, ticket, serverPublicKey)`，默认模式为 Hybrid。只有与 Gate 协商了 RM01，客户端才可验证新 UDP 路径、必要时通过新 TCP 续传；两种新链路都必须回到仍持有原 Session 的同一个 Gate。普通 TCP、WebSocket 与 Dual 单承载模式不提供这项恢复。

Android/iOS 播放器（不含 Editor）的 `RoostNativeDriver` 和 `RoostClientDriver` 默认在 Update 中读取 `Application.internetReachability`。第一次上线建立基线，随后 Wi-Fi 与蜂窝网络互换，或离线后重新上线时，各通知一次。普通 TCP 连接继续使用自身的断线处理。SDK 收到切网通知后会在传输层认证新路径，业务继续按原频率 Pump。

Unity 的这个属性只能区分网络类别。两个 Wi-Fi 间的无缝切换可能呈现同一类别。需要识别这类切换时，关闭 Driver 的 `Watch Network Changes`，将平台默认路由的变化事件投回 Unity 主线程，原生客户端调用 `game.NotifyNetworkChanged()`，托管客户端调用 `game.Connection.NotifyNetworkChanged()`。前台 Session 的失联探测也可在旧路径失效时触发恢复。原生 Driver 进入后台后仍沿用第 5 步的生命周期。

业务 PB 的 `.proto` 是服务端协议源。C# 用服务端导出目录里 protoc 31.1 生成的那份，与 Google.Protobuf 3.31.1 同版本，客户端不用自己跑 protoc。SDK 不会靠反射猜业务路由。DAO 生成、回调语义和 C# API 见[客户端手册](../README.md)和 [native 手册](../cpp/README.md)。

## 运行包内示例

原生包的 Samples 里有 Native Session 示例，用 SDK 的回环夹具路由，覆盖：

- PB 请求与推送。
- EntitySync 全量、零值与空集合增量、删除。
- Lockstep 输入与快照。
- 断线重连。

示例没有接账号服务。正式的账号、Gate、WAL、Mongo 链路用 `scripts/test-gate-real.sh` 跑。

导入示例需要两个 netstandard2.0 DLL：Google.Protobuf 3.31.1 和 System.Runtime.CompilerServices.Unsafe 4.5.2。Unity 6 自带 System.Memory，不要重复拷入。业务工程要统一依赖版本，避免出现重复程序集。

下面的命令创建一个独立的验收工程，分别用 Mono 和 IL2CPP 构建，再跑测试：

```bash
python3 scripts/client/unity-project.py \
  --package /tmp/roost-unity-sdk/com.roost.client --project /tmp/roost-unity-check \
  --protobuf-dll /path/to/Google.Protobuf.dll \
  --unsafe-dll /path/to/System.Runtime.CompilerServices.Unsafe.dll
UNITY=/Applications/Unity/Hub/Editor/6000.3.12f1/Unity.app/Contents/MacOS/Unity
"$UNITY" -batchmode -nographics -quit -projectPath /tmp/roost-unity-check \
  -executeMethod UnityAcceptanceBuild.Run -logFile /tmp/roost-unity-build.log
# 用相同入口构建 IL2CPP，先等前一个 Unity 进程结束。
ROOST_UNITY_BACKEND=il2cpp "$UNITY" -batchmode -nographics -quit \
  -projectPath /tmp/roost-unity-check -executeMethod UnityAcceptanceBuild.Run \
  -logFile /tmp/roost-unity-il2cpp-build.log
ROOST_TEST_SYNC=1 python3 client/cpp/tests/game.py \
  /tmp/roost-unity-check/Build/RoostNative-mono.app/Contents/MacOS/RoostNative \
  -batchmode -nographics -logFile /tmp/roost-unity-player.log -roostPort
```

`UnityAcceptanceBuild.Run` 先在 Editor 里加载插件，检查 ABI 和网络 worker，再生成场景，构建 ARM64 Development Player。架构通过 [Unity 的平台构建设置](https://github.com/Unity-Technologies/UnityCsReference/blob/master/Editor/Mono/BuildPipeline/DesktopStandaloneBuildWindowExtension.cs)指定，与包内的 ARM64 插件一致。

示例里的按钮用来手动连接夹具。实际游戏要换成自己的消息 ID、票据获取与业务模型。容量与弱网测试的复跑命令见[客户端性能报告](../../docs/performance/README.md)。

## 限制

- 同一个连接只选一条路线，不要让托管和原生两个 Driver 同时消费。
- WebGL 只能走托管路线，只能经 WebSocket 连接，并且要用 `PumpDriven` 与浏览器传输。`RoostPlatform.Configure` 会替你配好；没设 `WebSocketUrl` 时它在 WebGL 上直接抛 `ArgumentException`。
- 原生路线的插件、绑定和 DLL 绑在 ABI 2 上，任何一个更新了，三者都要一起换。
- 旧版本打的原生包不带连接代号，要重新打包。
- `build-unity.py` 能构建的平台并没有都实机跑过。各平台的实跑范围见[客户端性能报告](../../docs/performance/README.md)。
- Android 的网络权限、设备签名和应用生命周期由业务工程负责。
- 原生路线的请求超时后可能已经执行，重连不自动重发。业务要按幂等规则处理。
- 原生路线切后台或禁用后不会自动恢复旧会话。回到前台收到 `ResumeRequested` 时，业务要重新取票登录。
