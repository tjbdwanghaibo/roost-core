# redis/driver

`redis/driver` 是 `fredis.IRedis`（[`redis/client.go`](../client.go)）在 go-redis v9.22.0 上的实现。Wiring 的 `RedisMod` 用它连 Redis，没有注册表的集成测试和运维工具用 `NewClient` 直接建客户端。

它和直接用 go-redis 的区别在写命令。go-redis 在连接断开或读超时后会换一条连接把命令再发一遍，回复丢了的写命令因此可能执行两次。本包对写命令、脚本和含写的 pipeline 只发一次，只有错误能证明命令没执行时才重发。其余情况是**结果未知**，交给调用方按业务语义处理。

新增 Redis 调用点之前，先读“处理写命令的错误”一节。

## 建一个客户端

```go
import (
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/redis/driver"
)

client, err := driver.NewClient(fredis.DefaultConfig("127.0.0.1:6379"))
if err != nil {
	return err
}
defer client.Close()
```

连 Cluster 时填 `Config.ClusterAddrs`，填了以后 `Addr` 不再使用。两项都为空时 `NewClient` 返回错误。

服务进程里不用自己建客户端。把 `wiring/redis` 的 `NewRedisMod()` 加进应用，再从注册表按 `mods.ModRedis` 取 `fredis.IRedis`。Mod 负责读 `redis.*` 配置、启动时 Ping、注册健康检查和停机时关闭，实现在 [`wiring/redis/redis_mod.go`](../../../../wiring/redis/redis_mod.go)。

## 处理写命令的错误

写命令返回错误时，命令可能已经在服务端执行。调用点按下面几条来写：

1. 不要把错误当成“没写”，然后再写一遍。需要重试的写，先让它可以安全重复执行：带请求 ID、按版本做 CAS，或者带值守卫令牌。也可以先回读，再决定怎么办。
2. 只想在命令确定没执行时重试，用 `driver.IsDefinitelyNotExecuted(err)` 判断。不要自己匹配错误文本。
3. 写命令的返回值只在 `err == nil` 时可信。这包括 SETNX 的 bool、DEL 和 SADD 的计数、INCR 的新值、LPOP 弹出的元素。
4. 多步写的第一步结果未知时，后面起保护作用的那一步仍然要做。比如先写再 EXPIRE，写的结果未知也要照样补发 EXPIRE，否则可能留下永不过期的键。`cache.RedisJSONHashStore.Set` 和 `cache.RedisRawSortedSetStore.SetScore` 就是这样做的。
5. 有意吞掉错误的路径，要在代码里写明：结果未知时会留下什么状态，留多久。

所有写命令都不重放，SET、EXPIRE 这类结果看起来幂等的命令也一样。重放会和别的写者交错：A 的 SET 回复丢了，B 随后写入，A 被重放的 SET 会把 B 的值覆盖掉。

## 命令的重放规则

| 命令 | 驱动行为 |
| --- | --- |
| 读命令：GET、MGET、EXISTS、TTL、HGET、HGETALL、HEXISTS、LLEN、LRANGE、ZSCORE、ZRANK、ZREVRANK、ZRANGE / ZREVRANGE WITHSCORES、ZCARD、SMEMBERS、SISMEMBER、PING。只含读命令的 pipeline 也算 | go-redis 自动重试，最多 `MaxRetries` 次。会重试的错误有：EOF、连接重置、读写超时（命令没有显式读超时时）、等池超时、拨号失败，以及 LOADING、READONLY、MASTERDOWN、CLUSTERDOWN、TRYAGAIN、NOREPLICAS、max clients。Cluster 下还会按 `MaxRedirects` 换节点重试 |
| 写命令：SET、SETNX、DEL、EXPIRE、INCR、INCRBY、HSET、HDEL、LPUSH、RPUSH、LPOP、RPOP、LTRIM、LREM、ZADD、ZREM、SADD、SREM、PUBLISH | 每条都带 `NoRetry` 标记交给 go-redis，go-redis 在任何错误上都不重发。错误满足 `IsDefinitelyNotExecuted` 时，由本包重发（[`replay.go`](replay.go)） |
| 脚本：`Client.Eval`、`Client.EvalSha` | 与写命令相同。回复丢了不重发，确定没执行时重发 |
| `Client.EvalReplicated` | 见“等副本确认的脚本”一节 |
| 含写命令的 pipeline。`IPipeline` 的写命令是 Set、Del、HSet、Incr、Expire、ZAdd、RPush、LPop、Eval | 整条不重放，因为回复丢失时前面的写可能已经执行。每条命令的错误都证明没执行时，才整条重发 |
| Subscribe | go-redis 的 PubSub 断线后自动重连并重新订阅 |
| 经 `Client.Raw()` 直接发出的命令 | 不受本表约束，按 go-redis 的缺省规则重放 |

确定没执行时的重发次数由 `Config.MaxRetries` 换算，规则与 go-redis 相同：

| `MaxRetries` | 重发次数 |
| --- | --- |
| -1 | 不重发 |
| 0 | 3 |
| 其他值 | 照用 |

每次重发前会退避，公式与 go-redis 的缺省相同：10ms 起，按重发次数翻倍并取随机值，封顶 1s。退避期间调用方的 ctx 结束时，返回的错误是“上一次错误 + ctx 错误”，用 `errors.Join` 合并。这个错误仍然满足 `IsDefinitelyNotExecuted`。

### Cluster 重定向

MOVED 和 ASK 表示命令没有在回复的节点上执行。带 `NoRetry` 的写命令照常跟随重定向，Cluster 客户端先在自己的 `MaxRedirects` 预算内换节点。预算用完仍然收到重定向时，本包把它归为确定没执行，按上面的重发次数和退避再发。按默认值算，最多四轮，每轮最多四次发送。调用方的 ctx 可以更早结束它。

某一次发送执行了但回复丢失时，得到的是 EOF 或读超时，属于结果未知，重发立即停止。

## 错误分类

`IsDefinitelyNotExecuted(err)` 只对“确定没执行”这一类返回 true。

| 类别 | 错误 | 调用方怎么做 |
| --- | --- | --- |
| 确定没执行 | 取连接阶段失败，请求还没写出：拨号失败（`*net.OpError` 且 `Op == "dial"`，包括拨号超时）、`ErrPoolTimeout`、`ErrPoolExhausted`、`ErrClosed` | 可以安全重试。`ErrClosed` 表示客户端已关闭，重试没有意义，驱动也不重发 |
| 确定没执行 | 服务端在执行前拒绝：LOADING、MASTERDOWN、TRYAGAIN、CLUSTERDOWN、`ERR max number of clients reached`、READONLY、NOREPLICAS。判定沿用 go-redis 的 `IsXxxError`：认类型化错误，也认以该前缀开头的错误文本 | 可以安全重试。脚本里遇到 READONLY 或 NOREPLICAS 时，被拒的是脚本的第一条写，之前没有写入 |
| 确定没执行 | Cluster 的 MOVED、ASK | 可以安全重试。驱动已经按“Cluster 重定向”一节重发过 |
| 结果未知 | EOF、`io.ErrUnexpectedEOF`、连接重置、读写超时（i/o timeout）、调用方 ctx 取消或到期、建连握手阶段的失败，以及不属于其他几类的错误 | 不能当成“没写”，按“处理写命令的错误”一节处理 |
| 已执行并报错 | 服务端回了针对命令本身的错误，例如 WRONGTYPE、脚本里的 `ERR ... user_script` | 命令已经被处理，按业务错误对待 |

几点说明：

- ctx 取消或到期可能落在请求写出之后，所以归为结果未知。
- 握手阶段的失败从错误值上无法和写出之后的失败区分，保守归为结果未知。
- pipeline 只有每条命令的错误都满足 `IsDefinitelyNotExecuted` 时，才算整条没执行。
- 池里的坏连接不会以错误形式出现。比如服务端已经关掉的空闲连接，取出时由 go-redis 的健康检查丢弃并换成新连接。换新连接时拨号失败，归入表格第一行。

`EvalSha` 收到 NOSCRIPT 时，脚本一行都没跑，服务端缓存里没有这个摘要。驱动把这个错误原样返回，不重发，`IsDefinitelyNotExecuted` 对它返回 false。调用方识别到 NOSCRIPT 后，改用脚本原文调 `Eval`。

## 等副本确认的脚本

`Client.EvalReplicated` 执行一条脚本，然后在同一条连接上用 WAIT 等副本确认。它实现 `fredis.ReplicatedEvaler`：

```go
EvalReplicated(ctx context.Context, script string, keys []string, numReplicas int, timeout time.Duration, args ...any) (ReplicatedEvalResult, error)
```

执行过程：

1. 选节点。单机用客户端本身。Cluster 按脚本的第一个键取所在槽位的主节点（`MasterForKey`），WAIT 只发给它。
2. 在一条独占连接上用一条流水线发 EVAL 和 ROLE。脚本不经驱动重放。流水线里每条命令的错误都证明没执行时，才换一条新连接整条重发。
3. ROLE 报告主节点没有连着的副本时，不发 WAIT。否则在同一条连接上发 `WAIT numReplicas timeout`。

WAIT 从不重放。换了连接的 WAIT 只统计新连接上的写，那里没有写，所以会立刻返回一个假的确认。

返回的 `error` 只属于脚本，分类与 `Eval` 相同。脚本成功以后的情况都在 `ReplicatedEvalResult` 里：

| 字段 | 含义 |
| --- | --- |
| `Result` | 脚本的回复 |
| `Waited` | 是否发了 WAIT |
| `Replicas` | WAIT 回复的副本确认数。没发 WAIT 时为 0 |
| `Skipped` | 没发 WAIT 的原因。`Waited` 为 true 或 `WaitErr` 非空时为空 |
| `WaitErr` | ROLE 或 WAIT 的错误。脚本已经执行，副本是否收到未知 |

`Skipped` 的取值：

| 常量 | 值 | 什么时候出现 |
| --- | --- | --- |
| `fredis.ReplicatedSkipDisabled` | `disabled` | `numReplicas` 或 `timeout` 不是正数 |
| `fredis.ReplicatedSkipNoReplicas` | `no_replicas` | 主节点当前没有连着的副本，例如单机开发环境 |
| `fredis.ReplicatedSkipRedirected` | `redirected` | Cluster 下脚本回了 MOVED / ASK，或者取不到槽位主节点。脚本改经集群客户端普通发送一次 |
| `fredis.ReplicatedSkipUnsupported` | `unsupported` | 客户端类型不支持同连接 WAIT，或者 Cluster 下脚本没有键。脚本普通发送 |

WAIT 正常返回但 `Replicas` 少于要求时不算错误。这时写已经在主节点上，只是还没确认复制，切主可能丢。`WaitErr` 非空时同理，复制结果未知。两种情况下调用方都应该计数或告警，不要回滚，也不要把已经执行的写报成失败。

## ctx 与超时

驱动在下面几处决定用哪个 ctx：

| 位置 | 用的 ctx |
| --- | --- |
| 命令的读写 | 调用方的 ctx。客户端打开了 `ContextTimeoutEnabled`，ctx 的截止时间会下发为 socket deadline。ctx 没有截止时间时，由 ReadTimeout / WriteTimeout 兜底 |
| 拨号 | 调用方的 ctx 外面再套一层 DialTimeout，取两者中更早的。每次拨号单独计时 |
| 等待池连接 | PoolTimeout 与调用方 ctx，取先到期的 |
| 确定没执行时的重发退避 | 调用方的 ctx |
| Cluster 断连后的拓扑刷新 | `clusterRecoveryHook` 用 `context.Background()` 异步调用 `ReloadState`。不阻塞调用方，原错误原样返回 |

## 默认值

| 项 | 默认值 | 来源 |
| --- | --- | --- |
| DialTimeout / ReadTimeout / WriteTimeout | 5s / 3s / 3s | `fredis.DefaultConfig`（[`redis/config.go`](../config.go)）。Wiring 的 `redis.*` 配置不暴露这三项 |
| MaxRetries | 3。读命令最多重试 3 次，写命令只在确定没执行时最多重发 3 次 | `fredis.DefaultConfig` |
| PoolSize / MinIdleConns | 10 / 5 | `fredis.DefaultConfig`。Wiring 用 `redis.pool_size`、`redis.min_idle_conns` 覆盖，写 0 取这里的默认值 |
| PoolTimeout | ReadTimeout + 1s = 4s | go-redis 缺省 |
| 重试与重发退避 | 10ms 起，封顶 1s | go-redis 缺省的 MinRetryBackoff / MaxRetryBackoff，本包的重发沿用同一公式 |
| 连接池内部重拨 | 5 次 | go-redis `DialerRetries` 缺省 |
| Cluster MaxRedirects | 3 | go-redis 缺省 |

## 关闭客户端

重复 Close 返回 nil，不需要特判。第一次 Close 的错误只报给那一次调用。并发 Close 时，后到的调用等第一个做完再返回 nil。单机和 Cluster 的行为相同。

| 对象 | 第二次 Close | 第一次 Close 出错后再调用 | Close 之后的操作 | 并发 Close |
| --- | --- | --- | --- | --- |
| `Client.Close` / `Assembly.Close` | nil | 第一次不论成败都已经关完全部连接池，因为 go-redis 遇到错误会继续关。再调返回 nil | 一律返回 `goredis.ErrClosed`。`IsDefinitelyNotExecuted` 对它为真，写命令不重发 | 后到者等第一个做完，返回 nil |
| `IPubSub.Close` | nil | 只在第一次释放，之后返回 nil | 消息 channel 已关闭 | 后到者等第一个做完，返回 nil |
| Wiring 的 `RedisMod.StopWithContext` | nil。第一次调用就交出连接 | 第一次返回错误，错误里写明连接池照样已经关闭。之后返回 nil | — | 串行执行，后到者等第一个关完，返回 nil |

判断客户端是不是已经关了，用 `errors.Is(err, goredis.ErrClosed)`。

## 升级 go-redis

本页的重放规则和错误分类是按 go-redis v9.22.0 的源码写的。升级时重新核对这几处，再改本页和 `replay.go`：

- `error.go`：`shouldRetry`、`isBadConn`
- `redis.go`：`processWithRetry`、`generalProcessPipeline`
- `osscluster.go`：`process`
- `internal/pool`

## 测试

```sh
GOWORK=off go test -count=1 ./infra/storage/redis/driver/
```

这条命令用本地的 RESP 替身服务端，不需要 Redis。要对真实 Redis 跑，加上 `-tags integration` 并设置 `ROOST_REDIS_TEST_ADDR`：

```sh
ROOST_REDIS_TEST_ADDR=127.0.0.1:6379 GOWORK=off go test -count=1 -tags integration ./infra/storage/redis/driver/
```

Cluster 用例还要 `ROOST_REVIEW_CLUSTER`，值是逗号分隔的节点地址。回复丢失的用例需要 toxiproxy，用 `wiring/scripts/integration/dataengine-env.sh test` 起环境。缺少对应环境变量的用例会跳过。

## 限制

- 写命令、脚本和含写的 pipeline 出错时，结果可能未知，驱动不会替你重试。调用方要按“处理写命令的错误”一节自己处理。
- 经 `Client.Raw()` 发出的命令会按 go-redis 的缺省规则重放。业务代码不要用 Raw 发写命令。
- Subscribe 的推送不保证送达，断线重连期间的消息会丢。不能丢的消息不要走 Pub/Sub。
- 多命令业务不能只凭最后一条命令的 MOVED 判断前面的写都没执行，要逐条看错误。pipeline 同样要求每条都证明没执行。
- Cluster 拓扑持续异常时，重定向和重发的预算用完以后，MOVED / ASK 仍然会返回给调用方。它属于确定没执行，可以稍后重试。
- Cluster 下跨槽的多键 DEL 会被服务端以 CROSSSLOT 拒绝，驱动不拆分。core 的命令没有默认路由策略，调用方要保证多键命令的键在同一个槽位。
- 脚本中途报错时，报错之前的写不会回滚。
- 自己写的脚本不要返回以“服务端在执行前拒绝”那一行的前缀（LOADING、READONLY、NOREPLICAS 等）开头的错误回复。驱动会把它当成确定没执行，从而重发脚本。框架自带的脚本不会这样返回。
- `EvalSha` 遇到 NOSCRIPT 不会自动改用 EVAL，调用方要自己用脚本原文重发。
- `EvalReplicated` 在 Cluster 下遇到重定向时不发 WAIT，这次写没有副本确认。调用方看 `Skipped` 决定要不要计数或告警。
- Redis 宕机期间，PoolSize 小的客户端在驱动层的重发基本都会很快失败。连接池自己会先重拨 `DialerRetries` 次。连续拨号失败达到 `PoolSize` 次以后，在后台探测恢复之前，取连接会直接返回上一次的拨号错误。
- Wiring 的 `redis.*` 配置改不了三个超时和 MaxRetries。需要别的值时，用 `fredis.Config` 自己建客户端。
- 本包不带分布式锁。进程或 sid 级的单例用 App 的单实例锁，需要隔离旧持有者时用 `fredis.IVersionedLock`。
