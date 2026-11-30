# Roost 业务执行模型

这篇讲一个玩家请求在 Roost 里怎么走：从接入层进来，经过 Nest 给 Entity 加锁，最后落到业务 Component。它规定了 handler 能改什么、外部 I/O 放在哪里、业务依赖怎么拿到。写新的 handler、接入新协议或者改动 Nest、wiring、codegen 之前读它。

这套模型不引入业务 Runtime 门面，普通请求处理只靠 Nest、生成代码和注入的依赖。

## 请求经过的链路

```text
player transport
  -> endpoint / protocol binder
  -> generated typed sender
  -> nest.Client
  -> generated handler adapter
  -> narrow entity capability
  -> component
```

接入层只做认证、会话、限流、协议转换和响应。

Nest 是修改 Entity 的唯一命令入口。它负责定位 Entity、按确定的顺序加锁、执行 handler、出错时回滚，并记录指标。

业务 handler 只依赖两样东西：它声明的 Entity capability，以及显式注入的只读服务。

## 写 handler 的规则

1. handler 会修改的每个 Entity，都要出现在 handler 的 Entity 参数里。
2. handler、Entity 和 Component 不能通过 EntityManager 临时拿到另一个 Entity 再去改它。
3. 跨服务的操作放到锁外，用 Saga、Outbox 或别的应用编排来做。外部 I/O 不能在 Entity mutex 里执行。
4. 业务依赖通过构造函数注入。`app.Registry` 只在进程装配阶段使用，不要把它当成业务里的 Service Locator。
5. 普通请求处理不要定义 `PlayerRuntime`、`BagRuntime` 这类门面。Runtime 这个名字只留给有独立生命周期、调度循环和资源所有权的引擎，比如 Scene、Battle、Replication。

## 处理慢查询和长业务

Nest 有三个池：短业务池、长业务池和 I/O 池。每个实体 Kind 在初始化时选择走短业务池还是长业务池。三个池共用同一套声明 ID 顺序，同一个实体上的消息不会因为走了不同的池而互相越过。

handler 里遇到慢查询，写 `return nest.Await(work, resume)`：

- 当前执行段先结束，释放实体锁。
- `work` 在 I/O 池里执行查询。
- 框架重新给实体加锁，再用这些实体参数调用 `resume`。

查询之后才知道恢复段要用哪些实体时，用 `WithResumeTargets` 声明新目标。

使用时注意：

- 只有不带回滚的 memory handler 能用 `Await`。
- `Cast` 不能扩大当前执行段的目标范围。
- I/O 池里的代码不能取得 Guard。

完整例子和失败时的行为见 [Nest 三池与 Await](NEST-AWAIT.md)。

## 各层的分工

| 位置 | 负责什么 |
| --- | --- |
| `framework/nest` | 实例化的 Client、调度、Entity 锁、回滚、背压和观测 |
| `infra/network/gateway` | 接入，以及 Gate 和 Game 之间的传输 |
| `wiring/nest`、`wiring/gate` | 装配配置、依赖和生命周期。领域上的运行实现放在 `service/` |
| `codegen/` | 生成 handler adapter、强类型 Sender 和 endpoint binder |

业务代码不访问全局的 Nest 实例。

## 生产代码使用的入口

生产代码只用这几样：

- `NewEngine`
- `nest.Client`
- `//roost:nest target=...` 生成标记
- 注入的 Sender

全局的 `InitNest`、`nest.Nest`，以及 codegen 生成的包级 Send/Sync 都已经删除。只有这一套实现，没有新旧两版并存。

异步入队失败时，错误要返回给接入层处理。

## 改动运行时、wiring 或 codegen 后要过的检查

运行时、wiring 和 codegen 都要通过下面三条命令：

```sh
go test ./...
go test -race ./...
go vet ./...
```

下面这些情况要有确定性的测试：

- 入队失败
- Context 取消
- 停止期间的调用
- 重复启动或重复停止
- Entity 类型错误

codegen 要有 golden/compile 测试，覆盖单 Entity、多 Entity、分组 Entity、多返回值，以及当前在用的生成标记。

Nest 热路径保留基准测试。改动不能引入无界的 goroutine 或无界的队列。

## 升级版本

运行时、wiring 和 codegen 在同一个模块里，用同一个 roost-core tag 发布。应用升级到新版本后要重新生成代码。

本地联调时用的 `replace` 不要带进发布。生成器要求的最低运行时版本由清单和兼容测试一起检查。

## 限制

- `Await` 的两段之间没有事务，只能用在不带回滚的 memory handler 里。需要事务的持久写入继续走普通的持久事务 handler。
- 普通 handler 用生成的适配器调用。`Await` 的 `resume` 是匿名的变参回调，框架用签名检查和反射来调用它，有额外开销，不是零成本。在意这部分成本就单独测一下。
