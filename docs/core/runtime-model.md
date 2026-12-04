# Roost 业务执行模型

本文说明一条玩家请求如何在 Roost 中流转——从网络接入层进入，经由 Nest 获取实体锁，最终在业务 Component 上完成状态变更。它约定了 handler 的边界、外部 I/O 的安置方式以及业务依赖的注入规范。编写新 handler、接入新协议或改动 Nest、Wiring、Codegen 之前，先对齐这套执行模型。

这套模型刻意不引入额外的“业务 Runtime 门面”，常规请求处理直接依赖 Nest、代码生成器产出的强类型入口以及构造函数注入的依赖。

## 1. 请求执行链路

```text
player transport
  -> endpoint / protocol binder
  -> generated typed sender
  -> nest.Client
  -> generated handler adapter
  -> narrow entity capability
  -> component
```

链路中各节点职责单一：
- **接入层（transport / endpoint）**：只处理认证、会话管理、限流、协议编解码和回复拼装，不直接触碰实体状态。
- **Nest**：修改 Entity 的唯一命令入口。它负责实体定位、按确定顺序加锁、执行 handler、失败回滚以及采集指标。
- **业务 handler**：只依赖两类输入——在参数中声明的窄实体能力接口（Entity capability），以及通过构造函数显式注入的只读服务。

## 2. 编写 handler 的核心规则

1. **显式声明所有修改目标**：handler 将要修改的每一个 Entity，都必须出现在 handler 的目标声明与参数列表中。
2. **禁止绕过 Nest 临时取实体**：handler、Entity 和 Component 均不得通过 `EntityManager` 临时查找另一个未声明的 Entity 并直接修改它。
3. **实体锁内不做外部 I/O**：跨服务调用、数据库直查、第三方 HTTP 请求等操作必须移出实体锁外，使用 `nest.Await`、Saga 或 Transactional Outbox 编排。
4. **依赖通过构造函数注入**：`app.Registry` 只用于进程启动阶段的装配接线，不要将其传入业务逻辑当作全局 Service Locator。
5. **克制使用 Runtime 命名**：常规业务逻辑不要再包一层 `PlayerRuntime`、`BagRuntime` 之类的门面对象。`Runtime` 一词只保留给真正拥有独立生命周期、调度循环和底层资源所有权的引擎级模块（如 Scene、Battle、Replication）。

## 3. 慢查询与长业务协作

Nest 将工作划分为三个执行池：短业务池、长业务池和 I/O 池。每个实体 Kind 在初始化阶段选定归属短业务池还是长业务池；三个池共享同一份实体 ID 顺序账本，因此同一实体上的消息不会因路由到不同池而乱序超车。

当无事务的内存 handler 需要发起慢查询时，使用 `return nest.Await(work, resume)` 将一次处理拆成两段：
1. 当前执行段结束并释放实体锁，避免持锁等待拖垮并发；
2. `work` 闭包在 I/O 池执行外部查询（不得持有原实体指针，也不能获取 Guard）；
3. 查询完成后，框架重新准入目标实体、重新加锁，并调用 `resume` 回调应用结果。若恢复段要修改的实体需依赖查询结果才能确定，通过 `nest.WithResumeTargets` 动态声明。

使用 `Await` 时有两点边界需牢记：
- **无跨段事务**：`Await` 仅支持不带回滚的 `durability=memory` handler；需要事务保障的持久化写入仍走标准持久 handler，且 `Cast` 无法突破当前段已声明的目标集合。
- **反射调用开销**：普通 handler 走代码生成的静态适配器，几乎零开销；而 `Await` 的 `resume` 是变参回调，框架在运行时需做签名校验并通过反射调用，热路径若对纳秒级开销敏感应单独压测评估。

完整示例、配置与失败处理见[Nest 三池与异步业务续行](nest-await.md)。

## 4. 分层职责与生产入口

| 模块位置 | 职责范围 |
| --- | --- |
| `framework/nest` | 实例化的 `Client`、三池调度、实体锁、事务回滚、背压与观测 |
| `infra/network/gateway` | 客户端接入，以及 Gate 与 Game 之间的传输协议 |
| `wiring/nest`、`wiring/gate` | 配置读取、依赖装配与生命周期接入（领域运行实现归 `service/`） |
| `codegen/` | 生成 handler 适配器、强类型 Sender 与 endpoint 绑定代码 |

业务代码不应访问任何全局单例 Nest。生产环境统一使用以下四类入口（旧版全局 `InitNest`、`nest.Nest` 及包级 `Send`/`Sync` 已彻底移除）：
- `nest.NewEngine`
- `nest.Client`
- `//roost:nest target=...` 生成标记
- 通过依赖注入传入的强类型 Sender

此外，异步入队失败返回的错误必须传回接入层做降级或告知客户端，不能静默吞掉。

## 5. 修改核心层后的验证基线

改动运行时、Wiring 或 Codegen 后，必须通过以下三项基础检查：

```sh
go test ./...
go test -race ./...
go vet ./...
```

提交前需确认针对以下边界场景具备确定性测试：队列满入队失败、Context 取消、停机期间的并发调用、重复启动或重复停止、以及实体类型不匹配。Codegen 的修改还需配合 golden / 编译测试，覆盖单实体、多实体、分组实体、多返回值及所有在用的生成标记。Nest 热路径须保留基准测试，且任何改动都不得引入无界 goroutine 或无界队列。

## 6. 版本升级约定

运行时、Wiring 与 Codegen 位于同一模块，随同一个 `roost-core` tag 发布。业务应用升级 `roost-core` 版本后，必须重新执行代码生成以对齐适配器与运行时契约。本地联调期间在 `go.mod` 中添加的 `replace` 指令不得带入正式发布，生成器要求的最低运行时版本由版本清单与兼容测试共同保障。
