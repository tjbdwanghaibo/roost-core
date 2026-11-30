# mongo/driver

`mongo/driver` 用 mongo-driver v2.6.0 实现 `fmongo.IMongo`（接口在上一级目录 `mongo/`）。Wiring 的 MongoMod（`wiring/mongo/mongo_mod.go`）用的就是它，工程里一般从 MongoMod 拿客户端，不用自己构造。

框架的约定是：**结果未知**时交给调用方处理，驱动不替你猜。本页说明驱动在哪里自动重试、事务返回的错误怎么判断、哪里换了 ctx、默认超时是多少。新增 Mongo 调用点之前先看一遍。Redis 侧的同类说明见 [redis/driver](../../redis/driver/README.md)。

## 最短用法

`client` 是 `fmongo.IMongo`，`coll` 是 `client.Database(name).Collection(name)`。

```go
sess, err := client.StartSession(ctx)
if err != nil {
	return err
}
defer sess.EndSession(ctx)

err = sess.WithTransaction(ctx, func(txCtx context.Context) error {
	_, err := coll.InsertOne(txCtx, doc) // 事务里的操作都用 txCtx
	return err
})
if errors.Is(err, fmongo.ErrCommitResultUnknown) {
	// 可能已经提交。先按回执或 ID 回读，再决定要不要重做
}
```

不经过 MongoMod 时，用 `driver.NewClient(cfg *fmongo.Config, policy driver.IndexMigrationPolicy)` 构造，`cfg` 从 `fmongo.DefaultConfig(uri)` 开始改。`NewClient` 不检查部署，需要时自己调用 `(*driver.Client).ValidateDeployment(ctx)`。MongoMod 启动时会调它。

## 自动重试

| 操作 | 行为 |
| --- | --- |
| 事务外的单条读、单条写 | 开了驱动的 retryable reads 和 retryable writes（`SetRetryReads(true)`、`SetRetryWrites(true)`）。遇到网络错误、主节点切换这类可重试错误时重试一次。可重试写带 txnNumber，由服务端去重，同一笔写至多生效一次 |
| 事务外的多文档写（`UpdateMany`、`DeleteMany`） | 不重试，出错时结果未知 |
| 事务内的单条操作 | 驱动不单独重试 |
| `ISession.WithTransaction` | 由本包自己的循环重试，规则见下 |

`WithTransaction` 没有用驱动的便捷 API，重试规则和它相同：

- 回调返回 TransientTransactionError：整个回调重跑。
- 提交返回 UnknownTransactionCommitResult：只重试提交。MaxTimeMSExpired 除外，它不重试。
- 提交返回 TransientTransactionError：整个回调重跑。

两次重跑之间会退避：5ms 起，每次乘 1.5，封顶 500ms，带全抖动。整个过程连同提交都受 `TransactionTimeout` 限制。

## 判断事务错误

`WithTransaction` 返回错误时，先分清事务有没有可能已经提交。

| 情况 | 返回的错误 | 事务结果 |
| --- | --- | --- |
| 回调返回错误 | 回调的错误。返回前会尽力 abort | 确定没提交 |
| `StartTransaction` 失败 | 驱动的错误 | 确定没提交 |
| 截止时间在提交之前到期 | ctx 错误。这时不会发提交 | 确定没提交 |
| 回调或提交返回 TransientTransactionError，窗口在重跑前的退避里关闭 | `errors.Join(ctx.Err(), 最后一次错误)` | 确定没提交 |
| 提交命令发出之后才失败：网络中断、截止时间落在提交中途、MaxTimeMS 到期 | 包着 `fmongo.ErrCommitResultUnknown`，原错误链和标签都保留。截止导致的仍满足 `errors.Is(err, context.DeadlineExceeded)` | 结果未知，可能已提交 |

结果未知时，不能当成没提交去重做业务。按持久身份或回执裁决：回读回执，或者按 ID 幂等重放。

确定没提交时，可以按没提交处理。最后一次错误的链会保留下来，例如 `fmongo.ErrDuplicateKey`，你可以按它分流。

判断“可能已提交”只用 `errors.Is(err, fmongo.ErrCommitResultUnknown)`。框架自己的调用方（DataEngine 投影与加载、Remote committer、Saga、effect inbox）更保守，对 `WithTransaction` 返回的任何错误都按持久回执裁决。

## ctx 与超时

驱动在下面几处不直接用你传进来的 ctx。

| 位置 | 用的 ctx |
| --- | --- |
| 事务的回调与提交 | 你的 ctx 外面套一层 `TransactionTimeout` 截止。提交也受它约束 |
| 回调失败后的 abort | `context.WithoutCancel(ctx)`，另加 5s 上限（`transactionAbortTimeout`） |
| `EndSession` | 同样是 `WithoutCancel` 加 5s。没有进行中的事务时不发命令。提交因截止失败后，驱动会在这里补发 abort |
| 其他读写 | 你的 ctx，原样使用 |

你自己写的收尾操作（abort、释放）如果要在调用方 ctx 之外执行，也照这个做法：用 `context.WithoutCancel` 并加上限，不要拿 `context.Background()` 无限等待。

## 默认值

| 项 | 默认值 | 配置键 |
| --- | --- | --- |
| `ConnectTimeout`，同时用作 ServerSelectionTimeout | 10s | `mongo.connect_timeout` |
| `TransactionTimeout` | 30s | `mongo.transaction_timeout` |
| `MaxPoolSize` | 100 | `mongo.max_pool_size` |
| `MinPoolSize` | 10 | `mongo.min_pool_size` |
| `MaxIdleTime` | 5m | `mongo.max_idle_time` |
| `RequireReplicaSet` | true | `mongo.require_replica_set` |
| abort 与 `EndSession` 的上限 | 5s | 不可配置，写在 `session.go` |
| 写关注 | majority 加 journal | 不可配置，写在 `client.go` |
| 读关注 | majority，事务内用 snapshot | 不可配置，写在 `client.go` |

前六项的默认值来自 `fmongo.DefaultConfig`。超时和连接池的配置键不写或写 0 时取默认值。

直接构造 `fmongo.Config` 并把 `TransactionTimeout` 设成 `<= 0` 时，事务窗口是 120s，和驱动便捷 API 相同。

`RequireReplicaSet` 为 true 时，MongoMod 启动会检查部署，单机 mongod 会让启动失败。事务需要副本集，只有确定用不到事务的单机环境才写 false。

## 关闭客户端

`Client.Close` 和 MongoMod 的 `StopWithContext` 都可以重复调用、并发调用。

| 情况 | `Client.Close(ctx)` | `MongoMod.StopWithContext(ctx)` |
| --- | --- | --- |
| 已经关闭后再调用 | 返回 nil | 返回 nil |
| 传入的 ctx 已过期 | 照样断开并释放连接，返回 nil。驱动断开各 server 时忽略 ctx 错误 | 不调 Close，返回 `ctx.Err()`，保留 client，下次再调会重试 |
| 断开失败 | 返回错误，拓扑没有断开，再调会重做一遍断开。只有 FLE 客户端断开失败会走到这里，框架不配置 FLE | 返回错误，保留 client，下次再调会重试 |
| 并发调用 | 串行执行。后到者在自己的 ctx 内等第一个断开做完，然后返回 nil。ctx 先结束就返回 ctx 错误，可以再调用 | 相同 |

关闭之后，命令返回 `mongo.ErrClientDisconnected`，可以用 `errors.Is` 判断。`StartSession` 本身不报错，会话上的第一条命令才报。

驱动对已经断开的客户端返回 `mongo.ErrClientDisconnected` 时，`Close` 把它当作已关闭，返回 nil。

## 按顺序原子领取一条文档

`FindOneAndUpdateOption.Sort` 把排序选项传给 Mongo：在多条匹配的文档里选第一条，并原子更新它。选择条件和更新在同一条命令里裁决，适合“按到期时间领取一条并写上租约”这类用法。

需要稳定顺序时，`Sort` 用 `bson.D`，并以 `_id` 收尾。

测试替身 `mongotest` 的行为相同：在一把锁内排序、选择、按选中的文档更新，返回它的前像或后像。

## 测试

```sh
go test -count=1 ./infra/storage/mongo/driver
```

这一条不连数据库。连真实副本集的用例带 `integration` 标签，需要隔离集成环境导出的 `ROOST_DATAENGINE_IT_MONGO_URI`，由下面的命令起环境并运行：

```sh
bash wiring/scripts/integration/dataengine-env.sh test
```

它会跑全部 integration 套件，本包在其中。环境的用法见 [隔离集成环境](../../../../wiring/scripts/integration/README.md)。提交截止相关的用例还需要 toxiproxy，环境里没有时会跳过。

## 限制

- 事务外的多文档写（`UpdateMany`、`DeleteMany`）出错后结果未知，驱动不会重试。和 Redis 写命令一样处理：先让写可以安全地重复执行，或者先回读再决定。
- 客户端没有设置 CSOT（`SetTimeout`）。事务外的读写如果 ctx 不带截止时间，就没有操作级超时。给 ctx 加上截止时间。
- 不要用 `UnknownTransactionCommitResult` 标签或 `context.DeadlineExceeded` 判断事务是否已提交。标签可能被驱动内部重试的错误覆盖，`DeadlineExceeded` 在“提交前就到期”时也会出现。只认 `fmongo.ErrCommitResultUnknown`。
- abort 是尽力而为，5s 内没送达就放弃。留下的服务端事务由服务端在 `transactionLifetimeLimitSeconds`（缺省 60s）后自行中止。在此之前，写同一文档的事务会得到 WriteConflict，按 TransientTransactionError 重跑。
- `WithTransaction` 的重试循环是照 mongo-driver v2.6.0 的规则自己实现的。升级驱动后，要对照驱动 `mongo.Session.WithTransaction` 的规则重新核对 `session.go`。
