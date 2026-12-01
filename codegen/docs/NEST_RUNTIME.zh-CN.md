# Nest 业务执行模型与生成器

业务逻辑在 Nest 里以 handler 的形式运行：一个函数锁住它要改的实体，在一笔事务里完成修改。你用 `//roost:nest` 标记 handler，生成器会产出注册函数和调用它用的 Sender。写新 handler、在接入层调用 handler、或者把旧项目迁到现行写法时读这篇。

## 写一个 handler

在函数上写 `//roost:nest`，用 `target` 或 `targets` 说明开头几个参数是要锁的实体：

```go
type BagOwner interface {
	Bag() BagComponent
}

//roost:nest target=player
func handlerUseItem(owner BagOwner, cmd UseItemCommand) (UseItemResult, error) {
	return owner.Bag().Use(cmd)
}

//roost:nest targets=player,player rollback=undo
func handlerTransfer(from BagOwner, to BagOwner, cmd TransferCommand) error {
	return transfer(from.Bag(), to.Bag(), cmd)
}
```

然后运行 `roost generate`。

实体参数叫 **capability**：一个只暴露 handler 需要的组件的窄接口。写了 `target(s)`，生成器按声明的个数取开头的参数，所以 capability 的类型名不必带 `Entity`。

没写 `target(s)` 时，类型名含 `Entity` 的参数会被推断为锁目标。两者都没有的 `//roost:nest` 函数在 generate 时报错。

参数规则：

- 实体参数必须写在普通参数前面。
- 切片 capability（例如 `[]UnitOwner`）表示一组实体，生成 MultiGroup 调用。
- 返回值里如果有 `error`，它只能有一个，而且必须在最后。

### 标记选项

| 选项 | 取值 | 不写时 | 作用 |
| --- | --- | --- | --- |
| `target` | 一个实体名 | 按类型名含 `Entity` 推断 | 声明开头 1 个参数是锁目标 |
| `targets` | 逗号分隔的实体名，不含空格 | 同上 | 声明开头 N 个参数是锁目标。不能和 `target` 同时写 |
| `rollback` | `state`、`undo` | `state`；`durability=memory` 时不回滚 | 事务失败时怎样撤销内存修改 |
| `durability` | `memory`、`async`、`strict`、`pipelined` | `async` | 修改的持久级别 |
| `completion` | `async` | 不启用 | 只能和 `durability=pipelined` 一起用，生成 `HandlerMeta.AsyncCompletion` |
| `sync` | 无值的开关 | 关 | 没有返回值的 handler 也生成等待完成的同步 Sender |

`durability=pipelined` 生成的代码照样要过 Nest 的 committer 能力检查和 handler allowlist。

`durability=pipelined completion=async` 让热点实体上的同步请求不必每次 fsync 只处理一条。代价是 AfterCommit 改在完成池上执行。怎么选持久级别见 [Pipelined 提交](../../docs/framework/NEST_PIPELINED_COMMIT.md) 的“选择持久级别”一节。

## 生成的文件

以源文件 `handler_bag.go` 为例，`<包名>` 是源文件所在的包：

| 文件 | 包 | 内容 |
| --- | --- | --- |
| `handler_bag_nest_gen.go` | `<包名>`（与源文件同包） | 分发包装和注册函数 `RegisterHandlerBagNestHandlers` |
| `sender/handler_bag_nest_gen.go` | `<包名>_sender` | 异步 Sender `BagSender` |
| `syncsender/handler_bag_nest_gen.go` | `<包名>_syncsender` | 同步 Sender `BagSender` |

Sender 类型名取自源文件名：去掉 `handler_` 前缀，转成驼峰，加 `Sender`。方法名里的 `X` 是 handler 名去掉 `handler` 前缀，例如 `handlerUseItem` 对应 `UseItem`。

## 给 handler 注入依赖

handler 需要配置、时钟或只读查询时，写成指针接收者的方法：

```go
type BagHandler struct {
	configs ConfigReader
	clock   clock.Clock
}

//roost:nest target=player
func (h *BagHandler) handlerUseItem(owner BagOwner, cmd UseItemCommand) error {
	return owner.Bag().Use(h.configs, h.clock, cmd)
}

handler := &BagHandler{configs: configs, clock: clock}
baghandler.RegisterHandlerBagNestHandlers(handler)
```

方法 handler 需要实例，所以不会进入无参的 bootstrap。启动层要自己构造实例并调用注册函数。传入 nil 会立即 panic。

同一个源文件里只能放一种 handler：要么都是包函数，要么都是同一个接收者类型的方法。

## 调用 handler

在接入层构造 Sender，然后调用它的方法：

```go
asyncSender := bagsender.NewBagSender(nestClient)
syncSender := bagsyncsender.NewBagSender(nestClient)

if err := asyncSender.Send_UseItem(ctx, playerID, cmd); err != nil {
	// queue full、engine stopped、context canceled 必须在接入层处理
}

result, err := syncSender.Sync_UseItem(ctx, playerID, cmd)
```

示例里的 `bagsender`、`bagsyncsender` 是导入 `sender`、`syncsender` 两个包时起的别名。

Sender 只依赖 `nest.Client`，不读全局的 `nest.Nest`。单元测试里可以注入一个假的 Client。生产环境从 `app.Registry` 取 `wiring/nest` 的 Nest Mod 提供的 Client。

按锁目标的形状，生成的方法如下：

| 锁目标 | 异步 Sender | 同步 Sender |
| --- | --- | --- |
| 一个实体 | `Send_X`、`Delay_X`、`Broadcast_X` | `Sync_X` |
| 多个实体 | `MultiSend_X`、`MultiDelay_X` | `MultiSync_X` |
| 含实体组（切片 capability） | `MultiGroupSend_X`、`MultiGroupDelay_X` | `MultiGroupSync_X` |

同步方法只在 handler 有返回值、返回 `error` 或标了 `sync` 时生成。

### 参数名冲突

handler 的参数可以正常叫 `id`、`ctx`、`client`、`err`。生成的 Sender 方法有自己的一套名字，冲突时只改 Sender 签名里的局部参数名，在后面加 `Arg`，还冲突就继续加。会触发改名的名字有：

- Sender 的路由参数、接收者和局部结果变量。
- 导入的包名。
- 所有预声明标识符，例如 `int64`、`string`、`error`、`nil`、`len`。`Sync_` 会按返回类型做类型断言，所以返回类型里的名字也算。
- 包级的 `handlerName…` 常量。改名的结果也会避开本文件生成的这些常量。

handler 元数据、参数顺序、类型和线协议都不变。调用者仍按原顺序传参。

### 延时发送

`Delay_X`、`MultiDelay_X`、`MultiGroupDelay_X` 把消息放进本进程内存里的延时队列，到期后再走正常准入。延时上限和队列容量由 `nest.max_delay`、`nest.delayed_capacity` 配置。

延时消息不写 WAL：

- 正常停机时，没到期的消息会被丢弃。异步消息没有等待者，每条记一条 Warn `async dispatch failed`，`err=ErrNestStopped`。同步 Request 收到 `ErrNestStopped`。
- 进程崩溃时，这些消息直接丢失。

所以 `Delay_` 只适合丢了也无妨、或另有兜底的事，例如短时提示、可以重算的刷新。

必须发生的定时，比如发奖、活动结束、冷却到期、Buff 到期，要用持久定时器：

1. 把期限存进 DAO。
2. 由 handler 在事务里触发并删除它。
3. 重启后按存储的期限重建。

用 `roost add timer --entity <Entity>` 生成这一套，说明见 [生成器参考](CODEGEN_REFERENCE.zh-CN.md) 的“roost add timer”一节。game-demo 的 World 没用生成器，手写了同样的接入，见[这个模板](../../demo/game/entities/world/timer_component.go.tmpl)。

驱动按已加载实体的最早期限投递 Tick。离线期间到期的定时器，在实体加载后只触发一次，框架不追帧。详见 [时间与定时器](../../docs/framework/guide/10-time.md) 的“按实体的持久定时器”一节。

## 锁与跨实体规则

- handler 里所有会被修改的实体，都必须出现在实体参数里。
- Multi 和 MultiGroup 调用由 core 统一排序并加锁。业务代码不要自己访问 EntityManager。
- handler 里不能再 Dispatch 或 Request，否则锁顺序会反转，导致死锁。
- 外部 I/O、跨服务 RPC 和消息发布放在锁外，用 Saga 或 Outbox 编排。
- handler 的参数和异步命令在成功入队后视为不可变。需要修改的 DTO 在接入层先复制一份。

## 修改持久字段

生成的 DAO 只把持久化变化记在当前 Nest 事务里，DAO 层没有另一套异步快照。

带持久化属性的 setter，以及 map 的 `Set`、`Del`，只能在 Nest handler 或 system transaction 里调用。在事务外修改会立即失败。

```go
//roost:nest target=player rollback=undo durability=async
func handlerRename(owner PlayerOwner, name string) error {
	owner.PlayerDAO().SetName(name) // transaction-local Patch
	return nil
}
```

### memory handler 不能改持久字段

`durability=memory` 的 handler 不能修改持久字段。隔离要求低、但改动仍要落地的操作，用 `durability=async`。

这条规则在运行期强制执行：

| 情况 | 结果 |
| --- | --- |
| `durability=memory` 且不写 `rollback`（rollback=none 的 memory 快路径） | 没有事务，持久 setter 直接 panic |
| `rollback=state` 或 `undo` 的 memory 事务改了持久字段，或调用了 `AddMutation`、写了 receipt | 在提交点整笔失败，按回滚策略撤销内存修改 |
| 带 Remote 批次的 memory handler 改了本地持久字段 | 同样被拒，Remote 批次 Abort |
| memory 事务只改 nopersist 字段 | 不受影响 |

被拒时的错误同时满足 `errors.Is(err, nest.ErrMemoryTransactionPersistentWrite)` 和 `ErrCommitRejected`，并点名 `collection/id` 和字段。

### 手写 HandlerMeta

不经 `//roost:nest`、手写 `nest.HandlerMeta` 时（例如动态注册或测试），只要 `Rollback` 不是 none，就必须显式写 `Durability`，从下面选一个：

- `DurabilityMemory`
- `DurabilityAsync`
- `DurabilityStrict`
- `DurabilityPipelined`

没写的在注册时失败，`RegisterHandlerWithMeta` 和实例级注册都一样。错误满足 `errors.Is(err, nest.ErrDurabilityUnset)`，并点名 handler、列出可选值。

`HandlerMeta{}`（rollback=none）仍是 memory 快路径。显式写 `DurabilityMemory` 照常可用。生成的 `HandlerMeta` 总是写明 durability，不受这条影响。

### 落库时的 mutation

同一事务对同一个 DAO 的改动合并成一个 mutation：

| 改动 | mutation |
| --- | --- |
| 新建、migration/replace、全字段写 | Put |
| 已存在文档的普通修改 | 字段级 Patch，不携带 full fallback |
| 删除 | 带 version 的 Delete/tombstone |

Entity release 只处理生命周期和 sync，不编码 BSON，也不触发落库。

## 在 handler 里启动 Saga

在 handler 里调用 `saga.EmitStart` 启动一个 Saga。

原生实体步骤的 handler 带一个 `saga.NativeStep` 参数。生成的分发代码在业务之前调用 `step.Begin`。业务修改和这一步的回执是同一笔 Nest 事务、同一条 CommitRecord，回执放在被改的实体里。结果落盘后直接发回协调器。原生步骤 handler 的 `durability` 必须是 `strict` 或 `pipelined`，第一个锁目标必须是单个实体。

Mongo 步骤使用 `MongoStepInbox`：在一个 Mongo 事务里读回执、执行、写回执。不要在这个 Mongo 事务里同时写 Nest 实体。

详见 [Saga 使用篇](../../docs/framework/guide/06-saga.md) 的“2.1 登记步骤”一节。

## 从历史快照数据迁移

运行时只有 `persistence.engine=dataengine`，没有双写，也不能切回旧引擎。迁移顺序：

1. 升级所有 WAL reader。
2. 启用 writer v2。
3. 重新生成 DAO，完成一次性数据验证。

完整的导入步骤见旧版[迁移说明（固定提交）](https://github.com/tjbdwanghaibo/roost-core/blob/9d955fb0df35f082dfc9be24c2f3a4524d437067/docs/DATA_ENGINE_MIGRATION.md)。现行的 schema 变更按 [schema 变更操作手册](../../docs/framework/SCHEMA-MIGRATION.md) 做。

## 把旧项目迁到现行写法

1. 把宽的 `IPlayerEntity` 拆成 handler 需要的窄 capability。
2. 把 marker 改成 `//roost:nest target=player`。
3. 重新运行 `roost generate` 或 `cmd/nest`。
4. 在 endpoint 的构造函数里注入生成的 Sender。
5. 把包级的 `Send_*`、`Sync_*` 调用改成 Sender 方法。生成器不会保留旧函数。
6. 删除业务 Runtime、Controller 透传层，以及通过全局 Access 获取 Nest 的代码。
7. 确认目标环境的 WAL reader 已兼容 v2、writer 已设为 v2，再重新生成持久化 DAO。
8. 用 strict、async、pipelined 三种 handler 测试 Put、Patch、Delete 和 rollback，确认只有 Data Engine 一条写路径。

## 限制

- 延时消息只在本进程内存里。停机时没到期的会被丢弃，崩溃时直接丢失。必须发生的定时用 `roost add timer` 生成的持久定时器。
- 方法 handler 不进入无参 bootstrap，要在启动层自己构造实例并调用注册函数。
- 一个源文件不能混放包函数 handler 和方法 handler，也不能混放不同接收者的方法 handler，否则 generate 报错。
- `rollback` 只接受 `state` 和 `undo`。旧的 `rollback=dirty` 会在 generate 时报错，改成 `state` 或 `undo` 后重新生成。
- `durability=memory` 的 handler 改持久字段会在运行期被拒或 panic。要落地的改动用 `async`、`strict` 或 `pipelined`。memory handler 只能改 nopersist 字段。
- `completion=async` 只能和 `durability=pipelined` 一起用。启用后 AfterCommit 在完成池上执行，不在请求上下文里，也不持有实体锁。
