# Unity WebGL 冒烟工程

这是一个最小的 Unity 工程，用来检查 C# 客户端在 Unity 的调度下能不能跑，重点是 **WebGL 单线程**。它包含两个冒烟：

- **RelaySmoke**：开房间 SDK `Roost.Client.Relay` 经 lobby 建房、连 relay、收发帧、靠心跳保持连接、离开。
- **GateSmoke**：`Roost.Client` 经 WebSocket 连进玩家接入（嵌入 TCP 或独立 Gate），完成鉴权握手，再只靠 `Pump` 驱动的心跳把连接保持到超过服务端 `idle_timeout`。

改了 Unity 包（`client/unity`）里的传输、浏览器桥接或 `PumpDriven` 调度之后，照这篇跑一遍。

## 工程里有什么

| 文件 | 作用 |
|---|---|
| `Assets/RelaySmoke/RelaySmoke.cs` | RelaySmoke 本体，检查项见“RelaySmoke 检查什么” |
| `Assets/RelaySmoke/RelaySmokeBehaviour.cs` | RelaySmoke 的播放器入口：`Update` 每帧驱动，`OnGUI` 显示日志，记录切前后台 |
| `Assets/Editor/RelaySmokeEditor.cs` | RelaySmoke 的批处理入口：`RunInEditor`、`BuildWebGL`、`BuildMac` |
| `Assets/GateSmoke/GateSmoke.cs` | GateSmoke 本体，检查项见“GateSmoke 检查什么” |
| `Assets/GateSmoke/GateSmokeBehaviour.cs` | GateSmoke 的播放器入口：用 Unity 包的 `RoostClientDriver` 驱动，`LateUpdate` 判定，`OnGUI` 显示日志 |
| `Assets/Editor/GateSmokeEditor.cs` | GateSmoke 的批处理入口：`RunInEditor`、`BuildWebGL` |
| `prepare.sh` | 把工程拷到仓库外的新目录，并放进打好的 Unity 包 |
| `serve.mjs` | 起 RelaySmoke 的测试对端（真实 relay + lobby，带 WebSocket 监听），发静态目录，把 `/lobby/*` 同源代理到 lobby |
| `serve-gate.mjs` | 起 GateSmoke 的玩家接入对端，发 WebGL 构建目录 |
| `check-jslib.mjs` | 不经 Unity 和浏览器，在 node 里核对包里 jslib 的 JS 逻辑，连真实 relay 对端 |
| `check-jslib-frames.mjs` | 不经 Unity 和浏览器，也不要对端，核对包里 jslib 交出的字节能拼回完整、有序的帧 |

工程自己不带浏览器桥接，和游戏工程一样用 Unity 包里的。`RoostPlatform` 按平台选传输：WebGL 上换成包里的浏览器 WebSocket 桥接（C# 传输加 jslib），打开 `PumpDriven`，lobby 的 HTTP 走 `UnityWebRequest`。

`Packages/manifest.json` 只用编辑器自带的内置模块（imgui、jsonserialize、unitywebrequest），不从网上取包。

## 准备工程

两个冒烟用同一个 `prepare.sh` 准备：

```sh
client/dotnet/unity-webgl-smoke/prepare.sh /tmp/roost-relay-smoke
```

它做三件事：

1. 把 `Assets`、`Packages`、`ProjectSettings` 拷到你给的新目录。目录必须不存在。
2. 用 `scripts/client/build-unity.py --managed-only` 打 Unity 包，放进 `<目录>/RoostSdk`。
3. 在 `Packages/manifest.json` 里以 `file:` 引用这个包。

包里有 `Roost.Client.dll`、`Roost.Client.Relay.dll`、`RoostClientDriver`、`RoostPlatform` 和浏览器桥接。GateSmoke 只用其中的 `Roost.Client.dll`、`RoostClientDriver`、`RoostPlatform` 和桥接。

Unity 打开工程时会生成 `Library/` 和 `.meta`，所以不要在仓库里直接打开这个工程。

## 批处理入口

| 方法 | 作用 |
|---|---|
| `RelaySmokeEditor.RunInEditor` | 在编辑器里直接跑 RelaySmoke，用 SDK 自带的 `ClientWebSocket` 或 TCP，由 `EditorApplication.update` 驱动。结束时以 0（通过）或 1（失败）退出 |
| `RelaySmokeEditor.BuildWebGL` | 生成场景，构建不压缩的 WebGL 开发版，输出 `Build/WebGL` |
| `RelaySmokeEditor.BuildMac` | 用同一场景构建 macOS 播放器（Mono），输出 `Build/RelaySmoke.app` |
| `GateSmokeEditor.RunInEditor` | 在编辑器里直接跑 GateSmoke，用 SDK 自带的 `ClientWebSocket`，打开 `PumpDriven`，在 `EditorApplication.update` 里 `Pump`。结束时以 0 或 1 退出 |
| `GateSmokeEditor.BuildWebGL` | 生成 GateSmoke 场景，构建不压缩的 WebGL 开发版，输出 `Build/GateWebGL` |

**跑 `RunInEditor` 时不要加 `-quit`**。它要等 update 循环跑完才退出。

构建 WebGL 要装 Unity 的 WebGL 模块。下面的命令里，RelaySmoke 的编辑器批处理用 6000.3.12f1，WebGL 构建和 GateSmoke 的编辑器批处理用 6000.7.0b7。换成你本机装的版本路径即可。

## RelaySmoke 检查什么

按顺序跑下面几段。第 2、3 段只在 WebGL 上跑。

1. 调度原语探针：分别起 `Task.Run`、`Task.Delay`、`SemaphoreSlim.WaitAsync(超时)`、`CancelAfter`、`ConfigureAwait(false)` 之后的续行和 `ThreadPool.QueueUserWorkItem`，看它们 3 秒内有没有完成。对照组是回到 Unity 上下文的 `await`。
2. 只走桥接：用 `UnityWebRequest` 向 lobby 要票据，用包里的 `BrowserWebSocket` 连 relay，发令牌和 Ping，收 Welcome 和 Pong。这一段不经 SDK 的调度，用来把“桥接本身能不能用”和“SDK 的调度能不能跑”分开。
3. 取消：三个场景，每个连接任务都要在 5 秒内以取消结束，不能一直挂着。
   - relay 调用前已取消。
   - relay 刚发起连接就取消。
   - 公开的 `TcpSession.ConnectAsync` 调用前已取消。
4. 端到端经 SDK：选项和 lobby 经 `RoostPlatform` 配置，WebGL 上打开 `PumpDriven`。房主建房，成员加入，成员向房主发 5 帧，房主广播，走房间通道。然后停 `hold` 秒看心跳，`hold` 要大于 relay 的空闲超时 30s。最后离开，成员正常离开时 `RoomGone` 为 false。

冒烟自己的等待都按帧计时，不借助被测的原语。某一步超过 `hold + 20` 秒没往下走，就报卡住并结束。

## RelaySmoke 的设置

| 设置 | WebGL 页面参数 | 桌面播放器参数 | 编辑器环境变量 | 缺省 |
|---|---|---|---|---|
| lobby 地址 | `lobby` | `-roostLobby` | `ROOST_SMOKE_LOBBY` | WebGL 上是同源的 `/lobby`，其他是 `http://127.0.0.1:8787/lobby` |
| 连 relay 的传输 | 无，由 `RoostPlatform` 选浏览器 WebSocket | `-roostTransport ws\|tcp` | `ROOST_SMOKE_TRANSPORT`（`ws` 或 `tcp`） | `ws` |
| 在房间里停的秒数 | `hold` | `-roostHold` | `ROOST_SMOKE_HOLD` | 40 |
| `PumpDriven` | 无，由 `RoostPlatform` 打开 | `-roostPumpDriven 1` | `ROOST_SMOKE_PUMP_DRIVEN=1` | WebGL 上开，其他关 |

## 跑 RelaySmoke

先编对端、核对 jslib、准备工程：

```sh
source ~/.roost-it/roost-dataengine-it/env.sh                       # 可选：房间目录用 Redis，否则用内存
go test -c -o /tmp/relaypeer ./client/relay                         # 对端，serve.mjs / check-jslib.mjs 用 ROOST_RELAYPEER_BIN 复用
node client/dotnet/unity-webgl-smoke/check-jslib.mjs                # jslib 的 JS 逻辑
client/dotnet/unity-webgl-smoke/prepare.sh /tmp/roost-relay-smoke   # 拷工程 + 打 Unity 包
```

在编辑器里跑，用的是 SDK 自带的 `ClientWebSocket` 或 TCP。先起服务，再批处理：

```sh
ROOST_RELAYPEER_BIN=/tmp/relaypeer node client/dotnet/unity-webgl-smoke/serve.mjs /tmp/empty 8788 &
UNITY=/Applications/Unity/Hub/Editor/6000.3.12f1/Unity.app/Contents/MacOS/Unity
ROOST_SMOKE_LOBBY=http://127.0.0.1:8788/lobby ROOST_SMOKE_TRANSPORT=ws ROOST_SMOKE_HOLD=40 \
  "$UNITY" -batchmode -nographics -projectPath /tmp/roost-relay-smoke -executeMethod RelaySmokeEditor.RunInEditor -logFile /tmp/smoke-editor.log
grep SMOKE /tmp/smoke-editor.log
```

在 WebGL 里跑：先构建，再用 `serve.mjs` 发构建目录，用浏览器打开页面：

```sh
UNITY7=/Applications/Unity/Hub/Editor/6000.7.0b7/Unity.app/Contents/MacOS/Unity
"$UNITY7" -batchmode -nographics -quit -projectPath /tmp/roost-relay-smoke -buildTarget WebGL \
  -executeMethod RelaySmokeEditor.BuildWebGL -logFile /tmp/smoke-webgl-build.log
ROOST_RELAYPEER_BIN=/tmp/relaypeer node client/dotnet/unity-webgl-smoke/serve.mjs /tmp/roost-relay-smoke/Build/WebGL 8789
# 浏览器开 http://127.0.0.1:8789/?hold=40 ，看页面上（或控制台里）的 SMOKE 行
```

`serve.mjs` 的参数是 `<静态目录> [端口]`，端口缺省 8788。不设 `ROOST_RELAYPEER_BIN` 时它自己 `go test -c ./client/relay`。按 Ctrl-C 结束。

## RelaySmoke 的结果

日志行都以 `SMOKE` 开头，最后一行是 `SMOKE PASS` 或 `SMOKE FAIL …`。

| 日志行 | 含义 |
|---|---|
| `probe <原语>: …` | 这个原语完成了，后面写着在哪个线程上 |
| `probe <原语>: DID NOT COMPLETE within 3s` | 这个原语在该平台上不跑 |
| `probe <原语>: completed LATE at …s, …` | 这个原语过了 3 秒才完成，汇总之后补记 |
| `probes: all completed` / `probes: N did not complete …` | 探针汇总 |
| `bridge: ok` | 桥接本身能用（只在 WebGL） |
| `cancel: ok` | 三个取消场景都在 5 秒内以取消结束（只在 WebGL） |
| `lobby created room …` | 端到端：建房成功 |
| `host connected` / `member connected` | 端到端：房主、成员连上 relay |
| `frames: ok` | 端到端：成员到房主 5 帧、房主广播 1 帧、房间通道 1 帧都对 |
| `held …: still connected, rtt …` | 端到端：停够 `hold` 秒仍在线，Rtt 非 0，说明心跳在跑 |
| `left: ok` | 端到端：离开成功 |
| `PASS` | 全部通过 |
| `FAIL stuck at step '…'` | 某一步超过 `hold + 20` 秒没往下走 |
| `FAIL editor run did not finish before its deadline` | 编辑器批处理在 `hold + 120` 秒内没跑完 |
| `application paused: …` / `application focus: …` | 切到别的标签页再回来。看这之后连接是否还在 |

## GateSmoke 检查什么

GateSmoke 用 `GameClient` 连玩家接入，写法和游戏一样：`RoostPlatform.Configure(new ConnectionOptions { WebSocketUrl, … })`。自动重连是关的。

1. 连上并完成握手。30 秒内没握手成功算失败。
2. 保持连接 `hold` 秒。期间连接一断就报 `SMOKE FAIL`。
3. 到时检查心跳往返次数 `Connection.HeartbeatRoundTrips`。缺省心跳间隔 15s，次数不少于 `hold/15 - 1`（至少 1）就通过。

在播放器里，`RoostClientDriver`（`Attach(client)`）每帧先轮询浏览器桥接再 `Pump`，和游戏的接法相同。

## GateSmoke 的设置

| 设置 | WebGL 页面参数 | 桌面播放器参数 | 编辑器环境变量 | 缺省 |
|---|---|---|---|---|
| 玩家接入的 WebSocket 地址 | `ws` | `-roostWs` | `ROOST_SMOKE_WS` | `ws://127.0.0.1:7080/ws` |
| 握手后保持的秒数 | `hold` | `-roostHold` | `ROOST_SMOKE_HOLD` | 100 |

`hold` 要超过服务端 `idle_timeout` 至少 10s，才能证明心跳在跑。`serve-gate.mjs` 会按对端的 `idle_timeout` 算好 `hold`，和地址一起交给页面，或打印给编辑器用。

## GateSmoke 的对端

`serve-gate.mjs` 起的对端是 `infra/network/gateway` 里的测试 `TestServeAWebSocketPlayerAccessForTheBrowserSmoke`：

- 用 `DefaultTCPConfig` 的缺省值，`idle_timeout` 是 90s。
- 加一个 WebSocket 监听。
- 放行 `127.0.0.1:*` 和 `localhost:*` 来源。
- 任何票据都认。

它的参数是 `<WebGL 构建目录> [端口]`，端口缺省 8790。打开 `/` 时会自动补上 `?ws=<对端>&hold=<idle_timeout + 10>`。目录写 `-` 时只起对端、不发页面，编辑器批处理用这种方式。它会打印编辑器要用的 `ROOST_SMOKE_WS` 和 `ROOST_SMOKE_HOLD`。不设 `ROOST_GATEPEER_BIN` 时它自己编对端。按 Ctrl-C 结束。

## 跑 GateSmoke

```sh
node client/dotnet/unity-webgl-smoke/check-jslib-frames.mjs                   # jslib 拼帧
client/dotnet/unity-webgl-smoke/prepare.sh /tmp/roost-gate-smoke              # 拷工程 + 托管包
UNITY7=/Applications/Unity/Hub/Editor/6000.7.0b7/Unity.app/Contents/MacOS/Unity
"$UNITY7" -batchmode -nographics -quit -projectPath /tmp/roost-gate-smoke -buildTarget WebGL \
  -executeMethod GateSmokeEditor.BuildWebGL -logFile /tmp/gate-webgl-build.log
GOWORK=off go test -c -o /tmp/gatepeer ./infra/network/gateway
ROOST_GATEPEER_BIN=/tmp/gatepeer node client/dotnet/unity-webgl-smoke/serve-gate.mjs /tmp/roost-gate-smoke/Build/GateWebGL 8790
# 浏览器开 http://127.0.0.1:8790/ ，等 hold（缺省 idle_timeout 90s + 10s = 100s），看页面上（或控制台里）的 SMOKE 行：
#   SMOKE handshake ok in …ms → SMOKE holding …（每 10s 一行）→ SMOKE PASS held 100s connected, heartbeat round trips N
# 编辑器（ClientWebSocket + PumpDriven）：serve-gate.mjs 打印的 ROOST_SMOKE_WS / ROOST_SMOKE_HOLD 加在下面命令前
"$UNITY7" -batchmode -nographics -projectPath /tmp/roost-gate-smoke -executeMethod GateSmokeEditor.RunInEditor -logFile /tmp/gate-editor.log
```

## GateSmoke 的结果

| 日志行 | 含义 |
|---|---|
| `SMOKE connecting …` | 开始连接，带地址、是否在浏览器、是否 `PumpDriven`、`hold` |
| `SMOKE handshake ok in …ms` | 握手成功 |
| `SMOKE holding …s/…s, heartbeat round trips N` | 保持中，每 10s 一行 |
| `SMOKE PASS held …s connected, heartbeat round trips N, handshake …ms` | 通过 |
| `SMOKE FAIL no handshake within 30s` | 30 秒内没握手成功 |
| `SMOKE FAIL handshake failed: …` | 握手出错 |
| `SMOKE FAIL disconnected after …s: …` | 保持期间断线 |
| `SMOKE FAIL held …s but only N heartbeat round trips (want ≥ M)` | 心跳往返次数不够 |
| `SMOKE FAIL editor run did not finish before its deadline` | 编辑器批处理在 `hold + 60` 秒内没跑完 |

## 在 node 里核对 jslib

两个脚本都用 Emscripten 替身加载包里的 jslib（`client/unity/Runtime/WebGL/RoostWebSocket.jslib`），用 node 自带的 WebSocket 当浏览器。

- `check-jslib.mjs` 连真实的 relay 对端：经 lobby 要 ws 地址，令牌和 Ping 分两条消息发，每次只收 7 字节，逼出跨消息、跨帧的拼接，解出 Welcome 和 Pong。设了 `ROOST_RELAYPEER_BIN` 就直接用编好的对端。
- `check-jslib-frames.mjs` 自带一个最小 WebSocket 服务端，不要对端。它核对 jslib 交出的字节能拼回完整、有序的帧，覆盖一帧拆成三条消息、三帧合成一条消息、接近 1 MiB 的大帧。它还核对每次 send 恰好是一条消息，收到文本消息之后状态是 3（出错）。

## 限制

- WebGL 上线程池类的调度不会运行。`Task.Run`、`Task.Delay`、`SemaphoreSlim.WaitAsync(超时)`、`CancelAfter`、`ConfigureAwait(false)` 之后的续行、`ThreadPool.QueueUserWorkItem` 都不会完成，只有回到 Unity 上下文的 `await` 会完成。所以 SDK 原有的线程调度（后台读循环、心跳、`ConfigureAwait(false)`）在 WebGL 上跑不起来，换传输也解决不了。WebGL 上要用 `PumpDriven`，选项经 `RoostPlatform.Configure` 配置就会自动打开。RelaySmoke 的探针在 WebGL 上报这 6 个不完成是正常的，`PumpDriven` 不依赖它们。
- GateSmoke 只测连接、握手和心跳保持，不测请求、推送和重连。WebSocket 之上的逻辑和 TCP 共用，由 `Roost.Client.Tests` 和 Go 驱动的用例覆盖，见 [client/README](../../README.md) 的“C# 经 WebSocket 连玩家接入（含 Unity WebGL）”一节。
- 两个 `check-jslib*.mjs` 只证明 jslib 里的 JS 逻辑对。Unity 的 `DllImport` 封送、WebGL 构建和浏览器里的行为，仍要在 WebGL 构建里看。
