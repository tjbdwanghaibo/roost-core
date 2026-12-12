# FPS 受信进程传输

`fpsroute` 把 Game、Gate 和 FPS owner（`service/fpsroom/managed`）三类进程用 Core NATS 接起来。它是库，不是服务：**没有服务进程入口，也没有配置键**，`roost` 生成的工程不会自动装它。业务在自己的 Mod 或 `main` 里手工构造 `Config`、建 `Node`、在 `Start` 里交出本进程的处理对象，写法与 [roomrun](../roomrun/README.md) 相同。

## 使用前提

`fpsroute.New(nc, cfg)` 只检查、不建连接。`nc` 由业务自己 `nats.Connect` 得到并持有，`node.Close(ctx)` 不关闭它。不满足下表时 `New` 返回包着 `ErrConfig` 的错误，错误文字写明是哪一项（用 `errors.Is(err, fpsroute.ErrConfig)` 判断类别）。

| 要求 | 怎么满足 |
| --- | --- |
| 连接已建立 | `nc` 非 nil，且 `nc.IsConnected()` 为真 |
| 写超时有界 | `nats.FlusherTimeout(d)`，`0 < d ≤ Config.DataTimeout`。nats.go 默认是 1 分钟，必须显式设置 |
| 不缓冲重连期间的写 | `nats.ReconnectBufSize(-1)` 或 `nats.NoReconnect()`。默认的重连缓冲会让断线期间的帧晚到，所以不接受 |
| broker 能装下最大帧 | broker 的 `max_payload` ≥ `Catalog.FrameLimit()` + 8 KiB；帧上限本身是 1 B..1 MiB |
| 启用容量档时 | 连接的 `WriteBufferSize` ≤ 1 MiB，broker `max_payload` ≤ 64 MiB；超出返回 `ErrCapacity` |

`Config` 的两个超时：

| 字段 | 零值时 | 允许范围 | 管什么 |
| --- | --- | --- | --- |
| `Timeout` | 3 s | 0..1 min | Open / End / Install 等冷控制 RPC 的期限 |
| `DataTimeout` | `min(Timeout, 250 ms)` | 0..1 s | Gate 读、owner 发数据的等待；也是 `FlusherTimeout` 的上限 |

一个满足要求的连接：

```go
nc, err := nats.Connect(url, nats.UserInfo(user, pass),
    nats.FlusherTimeout(100*time.Millisecond), nats.ReconnectBufSize(-1))
```

## 容量档配置文件

`ReadCapacitySelection(r)` 读部署方自己的一份 JSON，返回 `*CapacityProfile` 填进 `Config.Capacity`。它不读环境变量和磁盘，文件最多 8 KiB；未知键、重复键、`null`、键名大小写不符和尾随内容都拒绝。参与部署的每个进程在建 `Node` 前各读一份。

- `{"mode":"off"}`：返回 nil，不启用容量档。`off` 时不能带其他键。
- `{"mode":"reserved", ...}`：以下键按需给出，`rooms`、`seats_per_room`、`budget_bytes` 必填。

| 键 | 含义 | 取值 |
| --- | --- | --- |
| `rooms` | 本节点最多同时承接的房数（最坏情况包络，不假设均匀分到各 Gate） | 1..65536 |
| `seats_per_room` | 每房席数 | 1..128 |
| `overlap` | 每个数据对端额外的未结信用，0 有意义 | 0..65536，缺省 0 |
| `budget_bytes` | 本节点给这套传输的内存预算，不是进程 RSS 上限 | > 0 |
| `other_resident_bytes` | 运维另外声明、要计入本账的常驻内存 | ≥ 0，缺省 0 |
| `per_room_resident_bytes` | 每房另外声明的常驻内存 | ≥ 0，缺省 0 |
| `safety_percent` | 安全余量百分比 | 0..1000，0 取 25 |
| `records` | 房记录上限 | 0 取 `max(16, 2*rooms)`；非 0 时须 ≥ `rooms` 且 ≤ 1048576 |

`New` 按同一套算法估算所需字节（`EstimateCapacity`），超过 `budget_bytes` 返回 `ErrCapacity`。发布整套部署前，把所有进程的 `Config` 交给 `ValidateCapacityDeployment`：它检查各进程互相登记为对端、协议清单和 `overlap` 相同、没有一端启用一端关闭；各节点的房数和预算可以不同。

## 正式 Gate 启用容量档

启用 `reserved` 的 Gate 在 `node.Start` 时必须同时给出 Gate 运行时和与它握手绑定的玩家 TCPServer：`Handlers{Gate: g, PlayerTCP: tcp}`，缺一个返回 `ErrConfig`。用 `wiring/gate.GateMod` 时这样取：

1. 先建 Gate 角色的 `node`，把 `node.RouteOptions()` 放进 `gate.Options.Routes`，再 `gate.NewGateMod(options)`。
2. 业务 Mod 依赖 `gate.GateName`，用 `app.Lookup[*gateway.Gate](r, gate.GateName)` 和 `app.Lookup[*gateway.TCPServer](r, gate.GatePlayerTCPName)` 取这一对。
3. `node.Start` 必须在这个 Gate 接受第一个玩家绑定之前返回，否则 Gate 拒绝开启容量计量。做法是让 `Options.Ready` 在 `node.Start` 返回前为 false：Gate 未就绪时拒绝新握手。

不启用容量档的 Gate 只需 `Handlers{Gate: g}`。

## 传输语义

**状态帧默认不等回执（`fpsr2`）：** 同一授权的 `NativeSeat.Stream` 串行把完整授权、序号和帧体 Publish 到同一固定 NATS lane。`Node.Push` 成功只证明本地 NATS 已受理；不是 Gate 入队、socket 写完或玩家已收。没有持久化、重放、专用发送队列或逐帧 ACK。Ready/Input 及冷控制仍是 RPC。Gate 在 FPS 组 Ready 后检查连续前缀；缺首或尾时按固定节拍的 2 秒静默窗（由 Gate 扫描发现）恢复，不把普通业务空闲当断线。丢失不能由重发旧增量补救，需重新连接/授权并收到新基线。

**升级或回退：** 三类进程和 broker ACL 必须统一切换。先用 `ValidateCapacityDeployment` 检查整套配置，再从 `Permissions` 生成字面权限；不要同时开放两个版本来模拟协商。只有显式 `Config.LegacyPushACK=true` 才使用 `fpsr1` 的旧逐帧回执与欠账语义。新版没有 Gate→owner 的逐帧 `acki` 权限，版本不匹配不会降级。切换版本前结束/排空原代次的局，勿沿用旧凭证和授权。

**选择容量档：** `Config.Capacity=nil` 不承诺部署预算；多房部署可显式启用 `CapacityProfile`。先检查整套拓扑和预算，再让 Game 在 Gate/owner 两侧预留冻结名单。默认模式下，owner 的本地在途槽覆盖整个 Publish 调用，必须匹配已 Prepare 的完整授权；没有远端 Push ACK 债务。Gate 仍由独立的订阅限额、有界回调和真实 player writer 占账，已 End 房的排队旧包不能借新房份额。上行/冷 RPC 仍可能有 ACK 债务：发出后既没等到回执、也没有迟到回执的信用一直记为欠账，不随时钟、过期或 `End` 清掉。数据信用欠账会让这一席（按房间和席位计，换新授权也一样）在这一局里再发不出输入，这一局在 Gate 上的预留也收不回；同一对端积满 8 笔冷控制欠账后，后续 `End` 等回收调用返回 `ErrCapacity`。只能等迟到回执或重启进程恢复，用 `CapacityStats` 的 `Debt` / `ControlDebt` 监控。`Publish` 在写进 NATS 缓冲之前就失败（连接已关闭、正在 drain、重连缓冲已满、包过大）时包没有发出，信用当场归还，不记欠账。[用户接入、错误恢复和监控](../../wiring/fpsroute/capacity.go)。

本包只装配 Core NATS 数据/控制适配器；不监听玩家端口，不做登录、选房、Ready 状态机或协议解码。使用独立于玩家和普通业务 RPC 的部署命名空间与固定的进程代次。接线次序：`node, err := fpsroute.New(nc, cfg)`，创建客户端 / 本地业务对象，再 `node.Start(ctx, fpsroute.Handlers{...})`。`New` 不建网络连接；`nc` 由应用持有，`node.Close(ctx)` 不关闭它。

业务 Game 为已选的固定 owner 调 `node.Owner(ownerProcess)` 取客户端；Gate 安装/撤销用 `node.Gates()`，目标始终取自完整授权的 Binding.Gate。Gate→owner、owner→Gate 的适配器都由本进程的 node 提供。每进程独立构造 `Config{Namespace: ns, Local: fpsroute.Peer{Role: fpsroute.Game, Process: gameProcess}, Peers: []fpsroute.Peer{...}}`，绝不能用玩家提供的地址、subject 或角色配置。每个 owner 当前只接受一个配置的 Game 控制方；多 Game 部署请为各控制方分配不同 owner 进程，防止跨控制方 Open/End。每个 Gate 可以服务多个已登记 Game。Game 端 `node.Owner(id)` 返回 `(managed.Owner,error)`，`node.Gates()` 实现 `roomrun.FPSGateControl` 的 `InstallGrant/RevokeGrant`；Gate 使用 `node.RouteOptions()`、`Handlers{Gate:gate}`；owner 使用 `managed.Config{Instance:local.Process.Incarnation, Push:node.Push,...}`、`Handlers{Owner:host}`；Game 使用 `Handlers{}`。所有进程传相同的 `Config.Catalog` 契约。

`gateway.RouteGrant` 保留 RunID、InstallVersion，`managed.Grant` 保留 AdmissionID；转换可逆，热路径不按可复用短号重查内部授权。`Permissions` 返回每个 broker 账号的精确权限；部署必须实际应用它们，不要给匿名客户端、玩家或通配符账号开放内部频道。带身份拒绝和停机检查的独立 owner 子进程烟测：`go test -race -tags=integration -count=1 ./wiring/fpsroute`。这组用例自起一个只听回环、按进程配 ACL 的私有 nats-server，需要 PATH 里有 `nats-server`，没有时跳过。[端到端装配与边界](../../wiring/fpsroute/state_push_integration_test.go)。
