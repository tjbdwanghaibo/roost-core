# nats/driver

`infra/network/nats`（下文写作 `fnats`）各接口的实现，基于 nats-io/nats.go。它在一条 NATS 连接上装出四样东西：核心连接、JetStream、JetStream 日志原语和请求 / 应答 RPC。

进程里通常由 Wiring 的 `NatsMod` 调它，业务代码拿到的是 `fnats` 的接口。要在 Mod 之外自己连 NATS 时，直接用这个包。

本文讲两件事：关闭连接时各个调用会返回什么，日志原语在实现上有哪些约束。重试、超时和默认值写在各类型的 Go 注释里。

## 连接

```go
import (
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
)

asm, err := driver.Assemble(fnats.DefaultConfig("nats://127.0.0.1:4222"), driver.ClientOptions{})
if err != nil {
	return err
}
if err := asm.Client.Publish("demo.hello", []byte("hi")); err != nil {
	return err
}
// 用完之后
err = asm.Close(ctx)
```

启动时，`NewClient` / `Assemble` 只有在真正连上 NATS 后才成功返回。如果首次拨号或握手遇到网络错误、对端接受连接后在握手完成前就关闭（NATS 正在重启或前置代理的后端还没就绪时常见），或所有配置地址都暂不可用，驱动每次失败后等 500 ms 再试。重试窗口从首次尝试算起为 30 秒，窗口结束不再发起新尝试；已开始的拨号仍有自己的超时。鉴权和协议错误立即返回，不等待这个窗口。`MaxReconnects` 和 `ReconnectWait` 仍只控制**连上后**的断线重连。

30 秒窗口和 500 ms 间隔是常量，不能配置，首连也不接受 context。所以 NATS 不可达时：

| 谁在连 | 表现 |
| --- | --- |
| 服务进程启动（`NatsMod`） | 最多等约 30 秒，然后启动失败 |
| 离线工具：`wiring/sidmerge`（经 Wiring 的 `nats.Connect`）、demo 的 `cmd/loadtest`（直接 `Assemble`） | 同样最多等约 30 秒才拿到错误 |
| login 模块的 `accountctl population -mode live` | 在后台首连，每个区服只在自己的读时限（300 ms，整批 2 秒）内等连接。等不到时在线数输出为未知（`known: false`），注册数和角色数照常，命令在 `-timeout` 内正常结束 |

调用方需要更短的上限时，自己在 goroutine 里连、按自己的时限放弃等待，像 `accountctl` 那样。

`Assemble` 连上之后在同一条连接上建好 JetStream 和 RPC。JetStream 初始化失败时，它会把连接关掉再返回错误。

返回的 `Assembly` 有四个字段：

| 字段 | 类型 | 用途 |
| --- | --- | --- |
| `Client` | `*Client` | 核心连接：发布、请求、订阅 |
| `JetStream` | `*JetStreamClient` | 同一条连接上的 JetStream：建流、发布、订阅 |
| `Log` | `*JetStreamLogClient` | 日志原语，实现 `fnats.JetStreamLog`，见 [JetStream 日志原语](#jetstream-日志原语) |
| `RPC` | `*RPCClient` | 请求 / 应答，支持异步回调 |

`ClientOptions` 是 `fnats.Config` 之外的连接选项，都可以留空：

| 字段 | 作用 |
| --- | --- |
| `IgnoreDiscoveredServers` | 只连配置里写的地址。不开的话，nats.go 会从集群学到其他成员的地址并重连过去。连接要经过代理或 NAT 时打开它 |
| `InboxPrefix` | 回信主题的前缀，让部署的 ACL 能限制本服务自己的回信命名空间 |
| `ReconnectBufferBytes` | 断线期间本地缓冲的发布字节上限。`-1` 禁止缓冲，`0` 用 nats.go 的默认值 |

## 关闭连接

关闭的规则和 [redis/driver](../../../storage/redis/driver/README.md)、[mongo/driver](../../../storage/mongo/driver/README.md) 相同：

- 重复关闭返回 nil。第一次关闭的错误只报一次。
- 并发关闭时，后到的调用等第一个做完。
- 关闭之后的其他调用返回已关闭错误。nats 的已关闭错误是 `fnats.ErrClosed`。

和关闭同时进行的调用，要么在关闭之前完成，要么返回 `fnats.ErrClosed`。

驱动还没标记关闭，但 nats.go 的连接正在排空，或者 nats.go 放弃重连后自己关了，这时失败的调用同样返回 `fnats.ErrClosed`。

### 用 Assembly.Close 关闭

`Assembly.Close(ctx)` 先停 RPC 并等回调返回，再排空连接。调用它之前先停掉 Bus，因为 Bus 的订阅挂在 `Client` 上。通过 `NatsMod` 停机时，这个顺序由它来保证。

它有两种错误，处理方式不同：

```go
err := asm.Close(ctx)
switch {
case err == nil:
case errors.Is(err, driver.ErrClosedUndrained):
	// 连接没排空就被硬关了。这是终态，记录下来即可，再调 Close 返回 nil
default:
	// ctx 先到了：RPC 回调还在跑，或者另一个 Close 还没做完。
	// Assembly 仍持有连接，换一个 ctx 再调 Close
}
```

- 等 RPC 回调或等另一个 `Close` 时 ctx 先结束：返回 ctx 错误。再调一次会继续等同一次排空。
- 排空连接失败，或者排空超出 ctx：驱动硬关连接，返回 `ErrClosedUndrained`。它包着排空错误，所以超时的情况仍然能 `errors.Is` 到 ctx 错误。这个错误只报给一次调用。

直接调过 `Client.Close()` 之后再调 `Assembly.Close`，返回 nil。

### 各个关闭入口

| 入口 | 重复调用 | 上一次出错后再调用 | 并发调用 |
| --- | --- | --- | --- |
| `Assembly.Close(ctx)` | nil。RPC 只停一次，连接已关闭就不再排空 | 见上一小节 | 串行。后到者在自己的 ctx 内等第一个做完，之后返回 nil。`ErrClosedUndrained` 只报给一个调用 |
| `Client.Close()` | 没有返回值，可以重复调 | — | 原子置位，不等待 |
| `RPCClient.StopWithContext(ctx)` | nil。只停一次 | ctx 先结束时返回 ctx 错误，再调继续等 | 后到者等同一次回调排空，各受自己的 ctx 约束 |
| `RPCClient.Stop()` | 没有返回值。已经请求过停止时立刻返回 | — | 第一个调用不限时地等回调排空。停止请求发出之后才到的调用立刻返回 |
| Wiring 的 `NatsMod.StopWithContext(ctx)` | nil | 遇到 `ErrClosedUndrained`：报告错误并释放 Assembly，之后返回 nil。Bus 或 RPC 回调超出 ctx：保留对象，可以再调 | 串行。后到者等第一个做完 |

`JetStreamClient` 和 `JetStreamLogClient` 没有自己的关闭方法，跟着连接一起关。

### 关闭之后的调用

| 对象 | 关闭之后 |
| --- | --- |
| `Assembly` | `Connected()` 返回 false |
| `Client` | Publish / Request / Subscribe / QueueSubscribe / Drain / DrainWithContext 返回 `fnats.ErrClosed`。PublishOnce / RequestContext / FlushContext / MaxPayload / SubscribeBounded / ForInbox 也一样。`Connected()` 返回 false |
| 之前拿到的订阅 | `Unsubscribe` 返回 `fnats.ErrClosed`，`IsValid` 返回 false |
| `JetStreamClient` | EnsureStream / Publish / Subscribe 返回 `fnats.ErrClosed` |
| `JetStreamLogClient`，以及它给出的 KV 和对象存储句柄 | 全部方法返回 `fnats.ErrClosed`。`ServerVersion()` 返回空字符串。`PublishFenced` 发送中途被关闭时，错误同时是 `fnats.ErrLogOutcomeUnknown` |
| Follow / Watch 的句柄 | `Stop(ctx)` 在 ctx 内等回调返回，超时可以再调 |
| `RPCClient` 的 Call / CallWithTimeout / Reply | 连接关闭后返回 `fnats.ErrClosed` |
| `RPCClient` 的 CallAsync | 见下文 |
| 经 `NatsMod` 发布的 IClient / IRpc / IJetStream / IBus | 返回可以 `errors.Is` 到 `fnats.ErrClosed` 的错误 |

`CallAsync` 的回调只会被调用一次，收到的错误看关的是什么：

- RPC 已停止：停止之后发起的调用，和停止时还在途的调用，回调都收到同一个错误。它同时能 `errors.Is` 到 `fnats.ErrCancelled` 和 `fnats.ErrClosed`。
- 只关了连接，没停 RPC：在途的调用等到 5 秒超时，回调收到 `fnats.ErrClosed`。

### 给驱动加导出方法

新方法的入口先调 `admit()`，nats.go 返回的失败经 `wrapError` 再返回。

`closed_state_test.go` 会解析本包源码，列出每个导出方法，并要求测试表里登记它在关闭之后的结果。新加的方法没登记，测试就失败。

是否已关闭只看 `Client` 上的原子标记。`Close` 一开始就置位，排空正常结束时也置位。不要改用 nats.go 的连接状态来判断：硬关打断排空之后，nats.go 会把状态翻回 `DRAINING_PUBS`，大约 5 秒内 `IsConnected` 仍然是 true。

## JetStream 日志原语

`JetStreamLogClient` 把一条 JetStream 流当作单写者的权威事件日志，Saga 协调器用它。接口的用法和结果分类写在 `fnats.JetStreamLog` 的注释里，这里只列实现上的约束。

### 服务端要求

最低 nats-server 2.12.1（`fnats.MinLogServerVersion`）。2.12.0 会拒绝原子批里的 `Nats-Msg-Id`。

`EnsureLogStream` 会查连接上的服务端版本，再按服务端回报的生效配置核对下面几项。有一项不符就返回 `fnats.ErrLogUnsupportedServer`。

- AllowAtomicPublish 和 AllowDirect 已打开
- Discard=New，MaxAge=0
- 文件存储
- 副本数与请求的一致
- 请求里设了去重窗口时，去重窗口与请求的一致

### 发布

`PublishFenced` 按条数走两条路：

- 1 条：普通发布，带 `WithRetryAttempts(0)`。nats.go 不会自己重试，重发由调用方做。
- 多条：原子批。nats.go v1.53.1 没有原子批的高层接口，驱动按 ADR-50 手写批头。非末条用核心 publish，末条用 request 取服务端的确认。

每条消息必须带 MsgID。批号每次调用新生成。期望序号只放在首条上，服务端按这一批写入之前的状态比较。

发布失败时按服务端的答复归类：

| 服务端的答复 | 返回的错误 | 含义 |
| --- | --- | --- |
| 错误码 10071 / 10164 | `fnats.ErrLogWrongLastSequence` | 期望序号没对上，没有写入 |
| 错误码 10201 | `fnats.ErrLogDuplicateBatch` | 批里的 MsgID 已在去重窗口内，之前那次已经整批落库 |
| 错误码 10176 | `fnats.ErrLogBatchIncomplete` | 服务端丢弃了这个批，没有写入，可以重发 |
| 错误码 10199 | `fnats.ErrLogBatchTooLarge` | 批的条数超过上限 |
| 错误码 10158 | `fnats.ErrLogOutcomeUnknown` | 同一个 MsgID 的前一次提交还在处理 |
| 其他错误码 | `fnats.ErrLogRejected` | 服务端明确拒绝，没有写入 |
| 没收到答复 | `fnats.ErrLogOutcomeUnknown` | 可能已经落库 |

### 原子批的上限

下面是服务端的缺省值，2.12.x 和 2.14.x 相同：

| 限制 | 缺省值 | 服务端配置 | 超出时 |
| --- | --- | --- | --- |
| 每批条数 | 1000 | `jetstream.limits.max_batch_size` | 错误码 10199 |
| 一条流同时打开的批 | 50 | `max_batch_inflight_per_stream` | 新批被丢弃，提交时收到 10176 |
| 一台服务端同时打开的批 | 1000 | `max_batch_inflight_total` | 新批被丢弃，提交时收到 10176 |
| 一个批从首条到提交的时长 | 10s | `max_batch_timeout` | 批被丢弃，提交时收到 10176 |

批没有总字节上限，单条消息受 `max_payload` 限制。

条数超过 `fnats.LogBatchMaxMessages`（1000）时，驱动不发送，直接返回 `fnats.ErrLogBatchTooLarge`。

### 读取

`LastMsg` 走 `$JS.API.STREAM.MSG.GET`，由流的 leader 回答。它不用 direct get，因为落后的副本可能答出一条旧消息，而重放终点和“结果未知”的判定都不能用旧值。

`ReadRange` 和 `Follow` 用 nats.go 的有序消费者和 `Messages().Next()`。回调在同一个 goroutine 里按顺序执行。断线、心跳丢失或选主之后，有序消费者从最后交付的序号之后重建，不跳号，不重复。`Follow` 自己还多守一道序号单调的检查。

## 有界订阅的丢弃通知

`SubscribeBounded` 建的订阅有待处理上限（`fnats.PendingLimits` 的 `Messages` 和 `Bytes`）。回调处理不过来、积压超过上限时，nats.go 丢掉后来的消息，并通过异步错误回调报一次慢消费者。驱动把这个错误交给该订阅的 `PendingLimits.OnError`。

只有建订阅时给了 `OnError` 的那个订阅会收到，别的订阅和普通的 `Subscribe` 都收不到。框架里用它的有 Gate 与 Game 之间的接入通道、Saga 的回信和查询、relay 的大厅命令，以及驱动自己的 `ForInbox` 回信通道。`ForInbox` 的句柄收到这个错误后永久失败；再按同一前缀调用 `ForInbox` 会退订旧订阅并重建，已拿着旧句柄的调用方仍看到失败。

收到的错误同时满足两个判断：

| 判断 | 含义 |
| --- | --- |
| `errors.Is(err, fnats.ErrSubscriptionDropped)` | 这个订阅丢过消息。订阅本身仍然有效，之后的消息照常交付 |
| `errors.Is(err, nats.ErrSlowConsumer)` | nats.go 的原始错误，驱动用 `errors.Join` 保留了它 |

调用方按 `fnats.ErrSubscriptionDropped` 判断，不要用 `==`，也不要只认 nats.go 的错误：前者是 `fnats` 接口的契约，换驱动也成立。通知里没有丢了几条、丢的是哪个连接或玩家的消息，所以调用方只能按“这条链路有缺口”处理。例如 Gate 收到它只记一条指标，哪条玩家连接受影响由缺口和续租水位另行判定，不会因此把正常的连接一起断开。

不是慢消费者的异步错误（例如权限被拒）原样交给 `OnError`，不带 `fnats.ErrSubscriptionDropped`。这类错误说明订阅已经不可靠，调用方一般要把这条链路标成故障。`OnError` 在 nats.go 的回调 goroutine 里执行，必须快速返回；它里面的 panic 会被驱动拦下并记日志。

## 测试

关闭行为、首连重试和丢弃通知的用例不需要真实的 NATS，和包里的其他单元测试一起跑：

```sh
GOWORK=off go test ./infra/network/nats/driver
```

日志原语的真实语义和 leader `kill -9` 的用例在 `jetstream_log_real_integration_test.go`，需要 `-tags integration` 和一个三节点集群。下面这条命令会起一个私有集群，跑完用例再清理：

```sh
scripts/nats-cluster.sh test
```

脚本是 [scripts/nats-cluster.sh](../../../../scripts/nats-cluster.sh)。它需要 2.12.1 以上的 `nats-server`，默认从 `PATH` 里找，也可以用 `NATS_SERVER_BIN` 指定。用例失败时集群会留着，查完后运行 `scripts/nats-cluster.sh clean`。

## 限制

- 判断“已经关了”要用 `errors.Is(err, fnats.ErrClosed)`。关闭之后的错误不再包着 nats.go 的 `ErrConnectionClosed`，按它判断会漏掉。
- `ErrClosedUndrained` 在超时的情况下也能 `errors.Is` 到 ctx 错误。先判断它，再判断 ctx 错误，否则会把已经硬关的连接当成还能重试。
- 只关连接、不停 RPC 时，在途的 `CallAsync` 要等 5 秒超时才收到 `fnats.ErrClosed`。想让它们立刻结束，用 `Assembly.Close`，或者先停 RPC。
- 在 RPC 回调里再次停止 RPC 时，用可取消的 ctx 调 `StopWithContext`。停止任务在等这个回调返回，回调里再不限时地等停止完成就会死锁。
- `EnsureLogStream` 只看得到当前连接的那个节点的版本。集群里其他节点的版本要你自己确认。
- 没收到答复的发布一律是 `fnats.ErrLogOutcomeUnknown`，这条消息可能已经落库。驱动不会重发，由调用方用同样的 MsgID 和同一个 fence 重发来判定。
- 一次发布超过 1000 条会得到 `fnats.ErrLogBatchTooLarge`。把消息切成几次顺序的 `PublishFenced`。
- 一条流同时打开的批超过 50 个时，新批会被服务端丢弃，返回 `fnats.ErrLogBatchIncomplete`。这次没有写入，可以重发。
