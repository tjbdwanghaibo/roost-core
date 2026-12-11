# FPS 受信进程传输

**状态帧默认不等回执（`fpsr2`）：** 同一授权的 `NativeSeat.Stream` 串行把完整授权、序号和帧体 Publish 到同一固定 NATS lane。`Node.Push` 成功只证明本地 NATS 已受理；不是 Gate 入队、socket 写完或玩家已收。没有持久化、重放、专用发送队列或逐帧 ACK。Ready/Input 及冷控制仍是 RPC。Gate 在 FPS 组 Ready 后检查连续前缀；缺首或尾时按固定节拍的 2 秒静默窗（由 Gate 扫描发现）恢复，不把普通业务空闲当断线。丢失不能由重发旧增量补救，需重新连接/授权并收到新基线。

**升级或回退：** 三类进程和 broker ACL 必须统一切换。先用 `ValidateCapacityDeployment` 检查整套配置，再从 `Permissions` 生成字面权限；不要同时开放两个版本来模拟协商。只有显式 `Config.LegacyPushACK=true` 才使用 `fpsr1` 的旧逐帧回执与欠账语义。新版没有 Gate→owner 的逐帧 `acki` 权限，版本不匹配不会降级。切换版本前结束/排空原代次的局，勿沿用旧凭证和授权。

**选择容量档：** `Config.Capacity=nil` 不承诺部署预算；多房部署可显式启用 `CapacityProfile`。先检查整套拓扑和预算，再让 Game 在 Gate/owner 两侧预留冻结名单。默认模式下，owner 的本地在途槽覆盖整个 Publish 调用，必须匹配已 Prepare 的完整授权；没有远端 Push ACK 债务。Gate 仍由独立的订阅限额、有界回调和真实 player writer 占账，已 End 房的排队旧包不能借新房份额。上行/冷 RPC 仍可能有 ACK 债务。[用户接入、错误恢复和监控](../../wiring/fpsroute/capacity.go)。

本包只装配 Core NATS 数据/控制适配器；不监听玩家端口，不做登录、选房、Ready 状态机或协议解码。使用独立于玩家和普通业务 RPC 的部署命名空间与固定的进程代次。接线次序：`node, err := fpsroute.New(nc, cfg)`，创建客户端 / 本地业务对象，再 `node.Start(ctx, fpsroute.Handlers{...})`。`New` 不建网络连接；`nc` 由应用持有，`node.Close(ctx)` 不关闭它。

业务 Game 为已选的固定 owner 调 `node.Owner(ownerProcess)` 取客户端；Gate 安装/撤销用 `node.Gates()`，目标始终取自完整授权的 Binding.Gate。Gate→owner、owner→Gate 的适配器都由本进程的 node 提供。每进程独立构造 `Config{Namespace: ns, Local: fpsroute.Peer{Role: fpsroute.Game, Process: gameProcess}, Peers: []fpsroute.Peer{...}}`，绝不能用玩家提供的地址、subject 或角色配置。每个 owner 当前只接受一个配置的 Game 控制方；多 Game 部署请为各控制方分配不同 owner 进程，防止跨控制方 Open/End。每个 Gate 可以服务多个已登记 Game。Game 端 `node.Owner(id)` 返回 `(managed.Owner,error)`，`node.Gates()` 实现 `roomrun.FPSGateControl` 的 `InstallGrant/RevokeGrant`；Gate 使用 `node.RouteOptions()`、`Handlers{Gate:gate}`；owner 使用 `managed.Config{Instance:local.Process.Incarnation, Push:node.Push,...}`、`Handlers{Owner:host}`；Game 使用 `Handlers{}`。所有进程传相同的 `Config.Catalog` 契约。

`gateway.RouteGrant` 保留 RunID、InstallVersion，`managed.Grant` 保留 AdmissionID；转换可逆，热路径不按可复用短号重查内部授权。`Permissions` 返回每个 broker 账号的精确权限；部署必须实际应用它们，不要给匿名客户端、玩家或通配符账号开放内部频道。带身份拒绝和停机检查的独立 owner 子进程烟测：`go test -race -tags=integration -count=1 ./wiring/fpsroute`。[端到端装配与边界](../../wiring/fpsroute/state_push_integration_test.go)。
