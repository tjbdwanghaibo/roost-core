# fpsroom：一个权威区，一条 TCP 流一个座席

适用于本机集成、单区服务验证及受控可信网络。`Config.Tokens` 是进程启动时复制的 **token → Player.ID** 一对一表，它不是账户、TLS、凭据轮换或公网接入方案。示例只监听回环；不要在不可信网络上明文发送这个 bearer token。房间没有持久化、迁移或跨机时钟同步。

## 世界时钟与回调

[core 固定步时钟](../../infra/base/fixedstep/clock.go)只等固定单调截止点、检查取消并在当前 owner 上调用 [FPS 每拍回调](world_tick.go)；同一世界不并发执行回调。一个可复用的 `time.Timer` 负责唤醒，不按通知条数推进。每次 `onWorldTick` 依次调用 `processJoins`（拍首 FIFO 队列快照）、`advanceWorld`（输入和一步模拟）、`finishWorldTick`（快照回调、偶数拍发布）。网络写不在 owner 回调内。

尚未打开 `Config.Start` 时仍可立即握手。开局后，拍首处理当时已排队的 join，而不是每来一个 join 就唤醒并重设定时器；新到请求留到下一拍。正常空载下可能多等接近 16.7 ms，这不是过载时的延迟保证。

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

## 时钟、投影与统计口径

| 顺序 | 处理 |
| --- | --- |
| 每一模拟步 | 从同一个单调原点计算 `n/60` 秒的绝对截止时间；超期则逐步追赶，不跳过 `World.Step`。收席位输入，执行 `BeforeStep(next, w)`。 |
| 权威采样 | 紧接着在 `World.Step()` **之前**记录 `SourceUnixNano`。步完成后**每步**同步调用 `OnSnapshot`，给出与世界分离的只读快照，先于本步构建索引或分发。两 hook 仅限可信 owner 测试/测量，不可阻塞 I/O，也不可把 `World` 指针交给其他 goroutine。 |
| 发布 | 每个偶数步构建一次共享只读 `fpsrep.Index`。奇步的事件留至下一偶步，与偶步事件按顺序合送；只有当事人（Actor 或 Target 是此认证席位）收到事件，同席位不重复。每席有独立队列、writer 与 Encoder。 |
| `Client.Read()` | 一次成功表示**一整帧已经实际解码并通过 epoch、偶数步、连续步号、事件所属席和事件窗口/顺序校验**。返回独立可留存的 `Objects` 完整视图，而非差量列表；`Sample.SourceTick` 是对应对象的实际采样步号。错误不计为成功应用。 |

`Update.WireBytes` 为此次成功 `Read` 的实际下行应用帧：4 B 长度、1 B 类型、8 B 源时间戳、4 B 复制负载长度、2 B 事件数、完整复制负载和全部私有事件。**不含** `hello`（5 B + token 字节数）、`welcome`（25 B）、上行输入（58 B/帧）、TCP/IP 头、链路层及 TCP 重传。`Read()` 后本机 `time.Now().UnixNano() - u.SourceUnixNano` 是采样开始至完整应用后的年龄，包含本步模拟/测量 hook、复制和读写开销；不是 RTT，也不是跨机无同步的单向时延。不能以连续 tick 编号证明墙钟确实达到目标频率。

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

官测涵盖四种模式的真实 TCP 闸门、首帧及实读字节核对，私有奇步事件、重连权威水位和完整基线、旧会话隔离、取消解阻塞、过期追步、坏帧及写截止。慢读回归用**真实回环 TCP**、较小内核缓冲和放大的测试场景稳定制造背压；健康席位继续收包，不把此回归当作生产吞吐数据。
