# App 与生命周期

游戏服启动时需要有序加载配置、获取进程锁、初始化基础设施并拉起业务服务；退出时则必须先截断外部流量、排空在途请求，再逆序释放资源。`framework/app` 提供的 `App` 是这套全生命周期的总编排入口，负责服务选择、Mod 依赖拓扑排序、配置声明校验、实例能力表（Registry）、单实例锁以及优雅停机。

编写自定义 Mod 或 Service、配置单实例防脑裂保护，或排查启停卡死问题时，参考本文。底层的状态机与代码走读见[App 生命周期实现](../internals/01-app-lifecycle.md)。

## 1. 全生命周期概览

一个二进制可以声明多种服务类型，每次启动根据子命令选定其一运行。其中 **Mod** 负责基础设施（数据库、总线、Nest、DataEngine 等），**Service** 负责具体的业务编排。

```mermaid
flowchart TD
    Start([进程启动]) --> Cfg[加载配置与 Schema 校验]
    Cfg --> Reg[静态注册 Kind / Builder / Handler / 路由]
    Reg --> Lock{启用单实例锁?}
    Lock -- 是 --> Acq[等待并获取单实例锁<br/>分配本次启动 Incarnation Token]
    Lock -- 否 --> ModInit
    Acq --> ModInit[按依赖拓扑序执行<br/>共享 Mod -> 服务专属 Mod<br/>Init / Provide / Start]
    ModInit --> SvcInit[执行 Service.Init]
    SvcInit --> Running([运行中<br/>定时续期单实例锁])

    Running -->|失锁 / 致命异常| Fail[触发 RuntimeFailure<br/>Nest 安全熔断 fence 并 fail-stop]
    Running -->|收到停机信号| Stopping[1. 发布 service.stopping<br/>ops 撤销 /readyz 就绪]
    Fail --> Stopping

    Stopping --> Ingress[2. 并发调用全部 CloseIngress<br/>关闭外部准入并等待排空]
    Ingress --> DrainOK{全部输入在预算内排空?}
    DrainOK -- 否 --> Abort[视为停机不完整<br/>跳过 Shutdown / Mod Stop / 释放锁<br/>直接返回错误]
    DrainOK -- 是 --> SvcDown[3. 执行 Service.Shutdown]
    SvcDown --> ModStop[4. 按依赖逆序停止<br/>服务专属 Mod -> 共享 Mod]
    ModStop --> RelLock[5. 释放单实例锁]
    RelLock --> Stopped[6. 发布 service.stopped<br/>进程退出]
```

## 2. 启动与装配

### 启动顺序与静态注册

配置加载和声明式校验必须在任何外部副作用发生之前完成。静态注册（包括实体 Kind、Builder、Handler 与协议路由）不允许执行网络 I/O，代码生成器产出的 `registry` 会把它们收敛为一个统一入口。

编排 Mod 依赖时需要注意两条约束：
- 共享 Mod 与服务专属 Mod 不允许重名。
- 声明依赖时必须填写目标 Mod 的名称，而不是某个 Mod 恰好发布的能力（capability）名称。

单实例锁在首个 Mod 初始化之前获取。锁值中携带的随机 token 标识了本次启动代际（`Incarnation`），当同一个 `sid` 发生重启时，新进程可以借此区分并接管旧进程遗留的协调状态，而不会误认身份。

### 从 Registry 获取能力

`Registry` 是当前 App 实例私有的能力表。模块与服务通过泛型函数 `app.Lookup` 获取所需接口：

```go
lease, ok := app.Lookup[app.SingletonLease](registry, app.ModSingletonLease)
```

除了 `ModSingletonLease`，启用单实例锁时还会登记 `ModSingleton`（用于查询其他进程的活性 `SingletonLiveness`）以及 `ModSingletonIncarnation`（本进程的锁键、`sid` 与随机 token）。

### 装配失败时的清理

如果装配过程在中途失败，已经成功创建的底层连接或句柄必须立刻回收，不能寄希望于完整启动成功后的 `Shutdown` 流程。

## 3. 运行态故障与安全熔断

**RuntimeFailure** 是进程级故障信号，表示当前实例已经丧失继续安全写入的前提。当它触发时，App 会同步执行已登记的失败回调，其中包含对 Nest 引擎执行安全熔断（fence，即禁止新写入以防脑裂）。

需要明确区分几类信号的职责边界：
- **安全熔断（fence）** 保护数据写入不被旧进程污染；**就绪探针（readiness）** 仅告知流量入口是否应继续转发请求。健康接口返回 200 不能替代恢复门控或写入熔断。
- 单实例锁一旦丢失，进程直接 fail-stop，不会仅打印警告后继续带病服务。
- 活性查询（`SingletonLiveness.Live`）只回答“目标进程当前是否仍持有进程锁”，既不代表实体写权限，也不等价于业务健康；且停机中的进程在释放锁之前仍被视为存活。

## 4. 单实例锁

单实例锁保证同一个 `server_type` 与 `sid` 组合在任意时刻最多只有一个进程在运行 Mod，核心目标是防范“旧进程卡死（如 `SIGSTOP`、长 GC 或宿主机暂停），编排器拉起新进程导致双写脑裂”。

### 配置与时间约束

| 配置键 | 缺省值 | 说明 |
| --- | --- | --- |
| `singleton.enabled` | `false` | 是否启用单实例锁 |
| `singleton.key_prefix` | 无 | 锁键前缀，整套部署的全部服务必须一致；启用时必填且不可含空白 |
| `singleton.ttl` | `15s` | 锁有效期；使用 etcd 后端时必须为整秒 |
| `singleton.renew_interval` | `3s` | 续期节拍 |
| `singleton.guard` | `5s` | 有效期末尾的保护窗口 |
| `singleton.startup_wait` | `2 × ttl` | 启动时等待旧锁释放的上限；代码生成器默认写入 `35s` |

启用单实例锁时，App 会在启动前强制校验三条时间不等式，不满足则拒绝启动：
- `renew_interval <= guard`
- `2 * renew_interval <= ttl - guard`
- `startup_wait >= ttl + 2 * renew_interval`

### 续期节拍与容灾窗口

续期按固定节拍执行。设上一次及时生效（Applied）的续期发起时刻为 $T$，后续节拍依次为 $T + k \times \text{renew\_interval}$：

| 续期结果 | 处理动作 |
| --- | --- |
| 及时生效（Applied） | 继续持锁，将 $T$ 更新为本次续期的发起时刻 |
| 报错或单次超时 | 记为结果未知，等待下一拍重试 |
| 失败回复不早于 $T + \text{ttl} - \text{guard}$ | 判定失锁，触发 fail-stop，确保在锁键过期前停止写入 |

当协调存储短暂不可用时，最后一次能挽回持锁的时机是“失败回复首次落入 $T + \text{ttl} - \text{guard}$ 之后”的那一拍。考虑到故障可能发生在 $T$ 之后接近一个完整 `renew_interval` 的时刻，对任意相位都稳妥扛得住的断连时长需要再减去一个 `renew_interval`：

| 故障形态 | 最后可挽回节拍 | 缺省参数下（`ttl=15s`, `renew=3s`, `guard=5s`） | 任意相位下可扛住的断连时长 |
| --- | --- | --- | --- |
| 立即失败（如连接被拒） | $T + \lceil (\text{ttl} - \text{guard}) / \text{renew\_interval} \rceil \times \text{renew\_interval}$ | $T + 12\text{s}$ | 9～12s |
| 挂起至超时失败（如网络丢包） | 比上行提前一拍 | $T + 9\text{s}$（超时结论落于 $T+12\text{s}$） | 6～9s |

可见实际容忍时长严格短于 `ttl - guard`。此外，后端恢复后客户端还要重新连上才能续期，这段时间续期仍会失败。重连延迟只会让失锁提前发生，不会破坏互斥性，但制定运维预案时必须为此预留余量。

etcd 后端按第二行估算：它的续期调用会等连接恢复，etcd 进程退出、连接被拒时也是挂到单次超时才失败，不是立即失败。锁客户端断线后约每秒重拨一次（0.25s 起，1s 封顶），etcd 恢复后最多约 1.2s 连上，等在途中的那次续期随即完成。

### etcd 后端实现与集群一致性

生成工程默认采用 `kitetcd.SingletonStore`（[wiring/etcd/singleton.go](../../wiring/etcd/singleton.go)，包路径 `github.com/tjbdwanghaibo/roost-core/wiring/etcd`），在 bootstrap 中通过 `a.Singleton(kitetcd.SingletonStore)` 装配。它与服务发现共用同一组 `etcd.endpoints`：

- 锁键格式为 `<singleton.key_prefix>:<server_type>:<sid>`，绑定在持锁进程申请的 `ttl` 秒租约上；续期时先执行 `KeepAlive`，再核对键值与租约归属。
- 业务时间高水位保存在 `<key_prefix>:business_time`，不绑定租约。
- 因 etcd 租约按整秒计数，`singleton.ttl` 必须为整秒，否则 opener 直接报错拒绝，不做隐式取整。
- 续期操作与 `Live` 只读查询使用两个独立的 etcd 客户端，防止高频 `Live` 查询阻塞续期请求。

因为 `Live`、Gate 和 cellworldhost 的 `IdentityChecker` 需要跨服务读取其他进程的锁键，同一工程内所有开启或读取单实例锁的服务必须共享同一组 `etcd.endpoints` 与 `singleton.key_prefix`（可用 `roost doctor` 的 `singleton:etcd-consistent` 校验）。

需要注意：etcd 发生 leader 切换时，新 leader 会将所有租约重新续满一个完整 `ttl`。这只会推迟旧锁过期、不影响互斥，但会导致刚拉起的新进程最坏需要等待约 `2 × ttl + 1s`。缺省 `2 × ttl`（30s）没有留出余量，因此生成工程将 `singleton.startup_wait` 设为 `35s`；手写配置时也应保留相应余量，避免偶发启动超时。

### 本地窗口过期不可逆与业务入口校验

单实例锁的本地有效窗口截止于“上次及时续期的发起时刻 + `ttl`”。一旦窗口耗尽，进程**永久失锁并 fail-stop**——即便后续收到迟到的 Applied 回复或后端键值仍属于本进程，也绝不恢复写权限。如果进程因 `SIGSTOP`、长 GC、调试断点或虚拟机暂停超过 `ttl`，恢复运行后会立刻停机，交由编排系统重启。

对于需要跨进程接管资源的模块（如 cellworld），应通过 `app.Lookup` 获取 `SingletonLease` 能力，在业务准入、提交与出站前调用其 `Check()` 方法。`Check()` 仅读取本地单调时钟、不访问协调存储，专门兜底“进程恢复后业务 goroutine 早于续期 goroutine 被调度”的窗口。

调用 `Check()` 发现窗口过期时，会在**当前调用方的 goroutine 上同步执行** `RuntimeFailure` 的 `OnFail` 回调（含 Nest 安全熔断）。因此，新增任何 `OnFail` 回调时都必须遵守两条规则：
1. 不能假设自己运行在续期 goroutine 上；
2. 不能去获取业务入口当前正持有的锁，以免自死锁。

相关回归测试：

```sh
go test ./framework/app -run 'TestSingletonSurvivesAStoreOutageOnlyUntilTheLastChanceBeat|TestSingletonExpiredWindowCannotBeRevived|TestSingletonALateAppliedRenewalDoesNotCount|TestSingletonLocalGuardExpiresBeforeRenewalRuns'
```

## 5. 停机流程与外部输入排空

### 三步停机与总预算

App 的优雅停机遵循“关闭准入 → 在 context 预算内排空 → 释放底层资源”的三步原则：发起关闭是幂等的；等待排空超时时返回 context 错误，保留底层对象和单实例锁以便继续等待，绝不提前销毁资源。

整个停机流程共用一个 `shutdown.total_timeout` 窗口（缺省 `30s`，内部为单实例锁释放预留 `3s` 预算），严格按以下 6 步推进：

1. 发布 `service.stopping` 事件，ops 随即将 `/readyz` 置为未就绪。
2. 并发关闭全部外部输入并等待在途请求排空。
3. 执行 `Service.Shutdown`。
4. 按依赖逆序先停止服务专属 Mod，再停止共享 Mod（每个声明了 `StopBudget` 的 Mod 优先分配预算，未声明的均分剩余时间）。
5. 释放单实例锁。
6. 发布 `service.stopped` 事件。

若任一外部输入或前置依赖未能确认排空完成（包括 `ctx` 超时/取消、返回包含 `app.ErrDrainIncomplete` 的错误或发生 panic），App 会把此次停机视为不完整：不再调用 `Service.Shutdown`，不停止下游 Mod，也不释放单实例锁，防止正在收尾的回调访问已销毁的依赖。

### 5.1 统一关闭外部输入（IngressCloser）

为了保证“任何外部输入都在它依赖的资源停止前关闭准入并排空”，拥有外部输入的 Mod 或 Service 需实现 `app.IngressCloser`：

```go
type IngressCloser interface {
	CloseIngress(ctx context.Context) error
}
```

`CloseIngress(ctx)` 需满足以下契约：
- **幂等关准入**：关闭后新到达的请求直接返回明确答复——“未执行、可重试”（`errcode.CodeRetryable` 或 no responders）。
- **排空在途请求**：在 `ctx` 预算内等待已接受的请求处理完毕；若 `ctx` 先到期，返回 context 错误且允许后续重新调用继续等待。
- **排空结果未知时显式返回 `app.ErrDrainIncomplete`**：如果入口已关闭准入，但发生非 context 取消的失败（例如内部控制器关闭失败或异常）导致**无法确认已接受的处理已排空**，必须显式返回包装 `app.ErrDrainIncomplete` 的错误（例如用 `errors.Join(app.ErrDrainIncomplete, cause)` 保留具体原因），**不要伪造 `ctx` 超时，也不要依赖主动 panic 传达**。App 会据此保留 `Service`、下游 Mod 与单实例锁；普通非排空错误只会汇总进返回结果，不阻断后续停机。`ErrDrainIncomplete` 仅用于外部输入关闭，不改变其他 `Stop` / `Shutdown` 的错误分类。
- **只停入站**：仅关闭接收入口，出向调用能力（如发 RPC 或投递消息）保留到对应 Mod 自身的 `Stop` 阶段。

在运行期间动态创建的外部输入（例如在 `Service.Init` 中手动订阅的消费者，或 `worldtbs_owner` 协调器），可通过 `app.AddIngress(registry, name, closer)` 登记到 App；一旦停机第一步开始，再调用 `AddIngress` 会被拒绝。

若在没有完整 `App` 编排而直接驱动 Mod / Service 的工具或测试中，需要按同样语义排空已登记的外部输入，可调用 `app.CloseRegisteredIngress(ctx, registry)`：它会并发关闭全部经 `AddIngress` 登记的输入并在之后拒绝新的 `AddIngress`；任一输入未能确认排空时，返回错误可通过 `errors.Is(err, app.ErrDrainIncomplete)` 识别，同时保留原始 `ctx` 错误与具体原因。正常经 `App` 运行的服务无需手动调用该函数。

App 在 `service.stopping` 之后，会**并发**调用所有已启动 Mod、已完成 `Init` 的 Service 以及 `Registry` 中登记的 `IngressCloser`，共享同一个停机预算。框架已内置接入的输入包括：

| 外部输入 | 关闭后的行为 |
| --- | --- |
| 总线（nats Mod → `Bus.CloseIngress`） | 撤销全部已注册 RPC 与模块消息订阅；出向发送照常维持直至 Bus 停止 |
| ops `/admin/execute` | 新请求返回 `503 service stopping`；健康检查、就绪探针与指标接口保持可用 |
| `kitdataengine.SubscribeEffects` 消费者 | Drain 并等待在途消息处理完成 |
| `kitsaga.Steps` 步骤消费者 | Drain 并等待在途步骤完成 |

玩家 TCP、网关和实体定时器等 Mod 因在依赖图中位于上层，按依赖逆序停止时本就会最先关闭，因此无需在第一步重复处理。需要注意的是，业务若在 `Service.Init` 中直接调用底层 `IJetStream.Subscribe` 创建消费者，App 不会自动接管它，业务必须显式在 `Service.Shutdown` 中关闭或通过 `app.AddIngress` 登记。

### 5.2 启动中断、超时与失败处理

- **启动中收到停机信号**：若某个 Mod 的 `Start` 或 `Service.Init` 尚未返回时收到停机信号，App 立刻开启 `shutdown.total_timeout` 计时，先并发关闭已启动部分的外部输入，再在预算内等待正在执行的那一步返回（由于 Mod 的 `Init`/`Start` 和 `Service.Init` 不接收 `ctx`，只能等待其自然结束）。若返回，则照常执行已初始化的 `Service.Shutdown`、逆序停止已 `Provide` 的 Mod 并释放锁；若预算耗尽仍未返回，则保留依赖与锁直接退出。
- **启动超时（`startup.timeout`，缺省 `2m`）**：到期后说明当前启动步骤多半已卡死，App 仅关闭已启动部分的输入，不再等待超时步骤，直接保留依赖与锁返回。
- **启动失败**：某一步返回错误或检查点检测到 fail-stop 时，同样先关闭已打开的输入，再依次执行 `Service.Shutdown`（如已初始化）、逆序停止 Mod 并释放锁。

## 6. 配置检查与就绪探针

App 使用 `ConfigSchema` 声明单个配置键的类型与范围约束，用 `Validator` 校验跨字段条件。

启动参数 `--check-config` 会验证真实的配置文件是否存在且所有取值合法（缺文件直接报错）。若入口配置使用了 `config.includes` 拆分文件，校验针对的是合并后的最终视图，任何被引入的文件缺失同样报错。具体叠加规则见[配置与数据表](config.md)。

健康检查端点 `/readyz` 上，`Degraded` 状态仍视为就绪，仅 `Fail` 会阻断流量；停机开始时优先撤销就绪状态。

## 上线注意事项

- **etcd 生产高可用**：开启单实例锁后，etcd 同时决定路由与进程存活，连续不可用超过容灾窗口（缺省配置下 6～12s）会导致所有持锁进程同时停机。生产环境必须部署三节点及以上的 etcd 集群。
- **跨进程写入的最终防线**：`SingletonLease.Check()` 仅靠本地时钟拦截陈旧写入，在 `Check()` 返回后到数据真正落盘之间仍存在极短空档。强一致性跨进程写操作必须在存储侧配合条件写（如 cellworld 对授权记录的 CAS）兜底。
- **容器优雅退出宽限期**：Kubernetes 等编排环境的 `terminationGracePeriodSeconds` 必须大于 `shutdown.total_timeout`（覆盖外部输入排空、Service 停机、全部 Mod 停机预算及锁释放），避免进程在排空完成前被 `SIGKILL` 强杀。
