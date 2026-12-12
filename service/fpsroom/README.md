# fpsroom：一个权威区，一条 TCP 流一个座席

适用于本机集成、单区服务验证及受控可信网络。`Config.Tokens` 是进程启动时复制的 **token → 连接 ID** 一对一表；默认每个 ID 都必须是世界中已有的 Player.ID。它不是账户、TLS、凭据轮换或公网接入方案。示例只监听回环；不要在不可信网络上明文发送这个 bearer token。房间没有持久化、迁移或跨机时钟同步。

使用自己的 FPS 关卡，请优先走 [`LoadAuthorityMap` / `NewAuthority`](authority.go)：要求合法出生走面、只给玩家发控制凭据、使用完整碰撞 Trace；静态导入和动态重烘是两种明确的地图来源。下方 `New(Config)` 仍是通用/旧实验入口，不隐式开启该配置。

## Gate-only 多局 owner（`managed`）

部署 [managed.Host](managed/host.go) 时，`managed.New` 的 `LoadMap` 为每个业务局键加载独占的 `AuthorityMap`（可复用不可变的源字节，不共享会动态更新的导航 manager）。`Profile` 必须与装配的协议清单摘要一致；`Instance` 留空会为本进程生成随机代次。`Push(ctx, Frame)` 由受信适配器实现，按 `Frame.Grant.Binding.Gate` 投递；必须遵守取消/截止，失败返回 error，不能暗中丢帧。宿主使用 `NewAuthority` 的 `NativeSeats`，**不监听 FPS TCP，也不生成入场 token**。下文的独立 TCP 模式不用于此路径。

- `Open(ctx, Spec)` 冻结配置。创建窗后只能读回仍有效的原 `Ref`；`End(ctx, Spec, Ref{})` 可在尚未创建时先插入取消记录。同键冲突、过期或容量不足均不驱逐未到期事实。活局槽在模拟、席流和地图资源排空后才释放；局记录保留至其绝对截止。
- `Prepare(ctx, Grant)` 在两次物理步之间读取本席 `Welcome`，但在 `Ready` 前不订阅更新；同一 Grant 重试不刷新入席水位。`Ready` 幂等。`Frame.Seq=1` 是按席完整基线，之后以同一编码器连续发布；`Frame.Body` 是原 `0x14`，或该席协商了 shots 时的 `0x17` **负载**。`Input` 接收原始 53 字节，无身份字段；入队成功不等于世界已经采纳。
- 断线或流失败不换世界。业务 Game 验证本人及新 Binding 后，用 `SeatGrant(ctx, spec, ref, playerID)` **条件匹配旧句柄**，向旧 Gate 确认精确撤销，再 `Revoke`，然后以全新 Grant/Binding `Prepare` 原席。不会因为一次查询自动抢走在线玩家的席位。同一绑定恢复也须以新 Grant 建基线。未提交的输入不会越过撤销；新水位来自世界而非本地写出记录。v1 的 Grant 有固定绝对期限，不提供延租调用。
- 收局时先 `Freeze`，得到所有仍待清理的完整 Grant（含等待 Ready、故障流、Gate 安装结果未知的预留）。清单在 owner 而非 Game 本地。向各自 Gate 确认销权后逐项 `Revoke`，最后 `End` 等待回收。超时按原键重试，不能因某个 Game 本地记录消失而声称撤干净。
- `Stats()` 返回当前资源/墓碑用量、实际 `Push` 成功数及意外退出计数；不返回 token、Grant、名单或连接身份。`MaxRuns` 限制正在建、运行和排空的世界总数；`MaxRecords` 包含活局与局墓碑；`MaxGrants` 限制授权记录及绑定高水位。满时显式拒绝，不逐出仍可抗迟到操作的记录。使用完毕调用 `Close(ctx)`，超时可重试。进程重启不恢复进程内世界，不能复用旧 incarnation。

`managed.Config` 的上限字段写 0 时取默认值；负数或不满足范围的值让 `managed.New` 返回 `ErrInvalid`：

| 字段 | 零值时 | 范围 | 管什么 |
| --- | --- | --- | --- |
| `MaxRuns` | 16 | ≥ 1 | 同时在建、运行和排空的世界数 |
| `MaxRecords` | `max(128, MaxRuns)` | ≥ `MaxRuns` | 活局记录加局墓碑 |
| `MaxGrants` | 4096 | ≥ 1 | 授权记录及绑定高水位 |
| `PushTimeout` | 1 s | (0, 10 s] | 每帧调用 `Push` 的期限，超时算这条席流失败 |
| `Instance` | 随机生成 | 合法的进程代次 | 本 owner 的 incarnation |

## 世界时钟与回调

[core 固定步时钟](../../infra/base/fixedstep/clock.go)只等固定单调截止点、检查取消并在当前 owner 上调用 [FPS 每拍回调](world_tick.go)；同一世界不并发执行回调。一个可复用的 `time.Timer` 负责唤醒，不按通知条数推进。每次 `onWorldTick` 依次调用 `processJoins`（拍首 FIFO 队列快照）、`advanceWorld`（输入、导航和一步模拟）、`finishWorldTick`（业务和观测 hook、偶数拍发布）。网络写与异步编码不在 owner 回调内。

尚未打开 `Config.Start` 时仍可立即握手。开局后，新入队的 join 在下一次拍首处理，而不是立即唤醒并重设定时器；队列只在拍首读取一次长度，处理过程中到达的新请求留到下一拍。正常空载下因此可能多等接近 16.7 ms，迟醒和请求排队不在这个数的保证范围内。

## 启动与接入

以下为返回 `error` 的 Go 函数中的接线片段；`room`、`arena`、`rep` 分别是 `service/fpsroom`、`gameplay/fpsarena`、`gameplay/fpsrep` 的导入别名。

```go
start := make(chan struct{})
s, err := room.New(room.Config{
    Scenario: arena.Scenario{Players: 2, Layout: "spread", Epoch: 1},
    Mode: rep.TieredDelta,
    Tokens: map[string]uint64{"local-seat-a": 1, "local-seat-b": 2},
    Start: start,
})
if err != nil { return err }
ln, err := net.Listen("tcp4", "127.0.0.1:0")
if err != nil { return err }
ctx, cancel := context.WithCancel(context.Background())
served := make(chan error, 1)
go func() { served <- s.Serve(ctx, ln) }()
defer func() { cancel(); <-served }()

a, err := room.Dial(ctx, ln.Addr().String(), "local-seat-a")
if err != nil { return err }; defer a.Close()
b, err := room.Dial(ctx, ln.Addr().String(), "local-seat-b")
if err != nil { return err }; defer b.Close()
close(start) // 两个 Dial 均已返回：owner 已登记两席，但物理钟还没启过。
u, err := a.Read() // 第一个基线：tick 2。持续运行时每席各自循环 Read。
if err != nil { return err }
seq, ok := a.Welcome().NextInputSeq()
if !ok { return fmt.Errorf("epoch %d: input sequence exhausted", u.Epoch) }
return a.Send(arena.Input{Seq: seq, MoveX: 0.5})
```

- `Start=nil` 直接启钟；中途加入者收到**下一次**偶数步的完整基线。要从第 2 步齐读，先完成所有 `Dial`，再关闭 `Start`。欢迎帧不依赖物理钟。每个 `Server` 只 `Serve` 一次，`Serve` 接管监听器；取消上下文会关闭监听器及所有子连接并等待退出。
- 客户端的 `Dial` 上下文覆盖整个连接，不是只管拨号；取消它或调用 `Close` 会解除阻塞的 `Read`/`Send`。读写可并行。`Send` 成功只说明写入本地 TCP，不代表权威世界已接纳。
- 连接上持续产生输入时，自欢迎中的起始值逐条递增。`Input` 只有 `Seq`、移动轴、朝向、动作及观测步号；不能指定发送者、位置、目标或伤害。权威世界验证范围、序列窗口、动作预算与历史步。单连接最多缓存 8 个输入，每步按席位 ID 顺序各处理至多 1 个，过量连接断开。世界拒绝的输入可从 `RejectedInputs()` 观察总数，不是逐包 ACK。

## 重连不是重新从 1 开始

老连接仍有效时，第二个同 token 握手被拒绝；释放后可在调用方截止时间内退避重试。owner 在物理步之间登记新会话，直接读 `World.LastAcceptedSeq(seat)`，包括此前由可信 hook 提交的输入。`c.Welcome()` 是这次注册时的 `Seat`、`Epoch` 和 `LastAcceptedSeq`，**不是上次写到 socket 的序号**。首次为 0。用 `c.Welcome().NextInputSeq()` 为**新意图**起号；返回 `false` 表示 `uint32` 在本 epoch 已耗尽，不回绕。不要自动重放断线前未确认的动作。丢弃旧 socket 的编码器、解码器、待处理输入和待发更新，不能把它们带入新连接。新连接第一帧是同一世界当前的完整座席视图；断线期间的事件没有持久重放。

## 可选：只读观察连接

可信宿主可登记额外 token，例如 `Tokens["watch-a"] = 103` 和 `ReadOnlyViews[103] = 1`。两表由 `New` 复制；只允许 **103..200** 中未占用世界玩家 ID 的独立连接身份，视角只允许已存在的 **1 或 2**。缺少对应 token、重复身份或目标无效都在 `New` 报错。不增加玩家，不要求该视角席此时在线，不提供客户端选择视角的消息。

观察者使用原 `Dial` 或 `DialWithShots`；欢迎帧的 `Seat` 是视角，输入水位始终为 0，**不能发送输入**。观察连接有自己的有界队列、编码器、基线和 TCP 写入；复制和可选发射表现按视角投影，但不投递私有事件。收到输入帧就关闭这条观察连接，不向世界提交。重复接入同一观察 token 同样被拒；观察连接离开或回连不取消视角席玩家的寻路，也不改变玩家的控制权。

## 时钟、投影与统计口径

| 顺序 | 处理 |
| --- | --- |
| 每一模拟步 | 从同一个单调原点计算 `n/60` 秒的绝对截止时间；超期则逐步追赶，不跳过 `World.Step`。收席位输入，执行 `BeforeStep(next, w)`。 |
| 权威采样 | 紧接着在 `World.Step()` **之前**记录 `SourceUnixNano`。步完成后**每步**同步调用 `OnSnapshot`，给出与世界分离的只读快照，先于本步构建索引或分发。两 hook 仅限可信 owner 测试/测量，不可阻塞 I/O，也不可把 `World` 指针交给其他 goroutine。 |
| 发布 | 每个偶数步构建一次共享只读 `fpsrep.Index`。奇步的事件留至下一偶步，与偶步事件按顺序合送；只有当事人（Actor 或 Target 是此认证席位）收到事件，同席位不重复。每席有独立队列、writer 与 Encoder。 |
| `Client.Read()` | 一次成功表示**一整帧已经实际解码并通过 epoch、偶数步、连续步号、事件所属席和事件窗口/顺序校验**。返回独立可留存的 `Objects` 完整视图，而非差量列表；`Sample.SourceTick` 是对应对象的实际采样步号。错误不计为成功应用。 |

`Update.WireBytes` 为此次成功 `Read` 的实际下行应用帧：4 B 长度、1 B 类型、8 B 源时间戳、4 B 复制负载长度、2 B 事件数、完整复制负载和全部私有事件。**不含** `hello`（5 B + token 字节数）、`welcome`（25 B）、上行输入（58 B/帧）、TCP/IP 头、链路层及 TCP 重传。`Read()` 后本机 `time.Now().UnixNano() - u.SourceUnixNano` 是采样开始至完整应用后的年龄，包含本步模拟/测量 hook、复制和读写开销；不是 RTT，也不是跨机无同步的单向时延。不能以连续 tick 编号证明墙钟确实达到目标频率。

启用 `Telemetry.PerLink` 后，`s.LinkTotals(dst)` 按认证 ID 递增顺序返回每个配置连接的采样，复用 `dst` 容量。`ReadBytes` / `WriteBytes` 是欢迎握手之后服务端 socket 对应用帧实际返回的正字节数（包括不完整帧、不含握手和 TCP/IP 开销）。`EncodeNS` / `FramesEncoded` 是本连接实际完成的复制和封包编码耗时与次数，写失败仍可能有已编码帧。以上均跨同一 ID 回连累计；`Queue` 只是当下待发数，不含正在写的帧。未连接或已断开的 ID 待发为 0。采样不暂停 writer，不把一次调用当作全房间在同一时刻冻结；需要严格窗口时由宿主冻结起止样本并作差。原分组仍按认证连接 ID 汇总，不按相同视角合并。关闭 `PerLink` 时不建逐连接计数器，`LinkTotals` 返回空切片。

## 可选：权威发射表现（同一 TCP 连接）

普通 `Dial` / Unity 三参 `Connect` 仍请求 `0x11` hello、接收 `0x12` welcome 和 `0x14` update；它们的负载逐字节不变，也不采集仅供表现的段（房间内没有图形席时）。`DialWithShots` / `Connect(host, port, token, true)` 改用 `0x15` hello，请求后必须得到 `0x16` welcome。两者负载与原 hello/welcome 相同；任一旧服不支持时本次握手失败，不静默重连。两种连接可共用房间；认证、`0x13` 输入、水位与当事人回执路由相同。

图形更新类型 `0x17` 的负载是：大端 `u16 shotCount`、`shotCount` 条固定 45 B 记录，然后是**完全相同**的普通 update 负载。每条依次为 `u64 tick, u64 actor, u32 seq, u8 kind(1=fire/2=bolt), i32 startXYZ[3], i32 endXYZ[3]`，大端有符号毫米。每两步最多 256 条，总负载仍 ≤1 MiB。`WireBytes` 对图形席另外包含 `2+45*shotCount` 字节。

`Update.Shots` 只含这两个权威步实际执行的发射，奇步在下一偶步交付一次。Fire 使用此次实际（含历史回看）射线，最长 24 m；Bolt 使用实际首步扫掠（最长 2 m），不是第二个弹体或预测命中。遇阻时不穿越接触点，未命中也可以有表现。没有目标、命中类型或伤害；`Start == End` 只画枪口，不造方向。仅射手本人或该帧空间订阅射手的附近观察者可收（全图复制模式也限附近）；AOI 边缘进一步缩短可观察长度，不可见动态接触不提供其终点。空间订阅是距离规则，不等于视线遮挡。不能用表现代替私有事件或用它更新游戏状态。

## 有界行为

- 最多 `len(Tokens)+8` 条已接收/握手中的连接；握手 socket 截止 3 s。输入包固定 53 B 负载，已接纳席位可不发心跳；收到首字节后须在 3 s 内读完整包。token 长度 1..128 B；类型、长度和非有限值在解包时拒绝。
- 默认每席队列 8 次发布，可配 1..32；另有正在写的一帧及 OS 的 TCP 缓冲。每帧写截止默认 1 s，最大 10 s。每席每次发布最多 4096 个关联事件，更新负载上限 1 MiB。不因一个席位慢而等待其网络 I/O。
- 队满、写超时、坏包等使连接终止，**不跳过任何差量继续使用旧基线**。已进入 TCP 的完整前缀可能仍能读到；下一次 `Read` 最终报错，调用方需重连。`QueueDisconnects()` 只计发布队列/事件上限断连，不统计超时等全部传输失败。

## 验证

在仓库根目录执行：

```sh
go test -count=3 ./service/fpsroom
go test -race ./service/fpsroom
go vet ./service/fpsroom
```

可选的真实 C# / Go 互通回归（需 .NET 10 SDK，仅测试程序依赖它，Unity 网络源码仍兼容 .NET Standard 2.1）：

```sh
out=$(mktemp -d)
dotnet build service/fpsroom/testdata/shotclient/ShotClient.csproj --artifacts-path "$out"
FPSROOM_SHOT_CLIENT="$out/bin/ShotClient/debug/ShotClient.dll" go test -tags shotinterop -run TestCSharpMixedShotStreams ./service/fpsroom
```

房间可选的 `Config.Navigation` 把[内部地图 manager](../../gameplay/navmanager/README.md) 的同一不可变快照传给本 tick 的 `Before`/`After`，不锁世界、不注册 core service。后台几何烘焙、CAS 冲突和陈旧结果的处理见 [navmanager](../../gameplay/navmanager/README.md)；与 60 Hz 房间并行反复重烘的回归在 [navigation_rebake_integration_test.go](navigation_rebake_integration_test.go)，要 `navintegration` 标签和 `ROOST_NAVBAKE` 指向的烘焙程序。缺省房间不创建导航 worker。

官测涵盖四种模式的真实 TCP 闸门、首帧及实读字节核对，私有奇步事件、重连权威水位和完整基线、旧会话隔离、取消解阻塞、过期追步、坏帧及写截止。慢读回归用**真实回环 TCP**、较小内核缓冲和放大的测试场景稳定制造背压；健康席位继续收包，不把此回归当作生产吞吐数据。
