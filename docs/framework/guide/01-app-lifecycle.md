# App 与生命周期

一个游戏服启动时要加载配置、连接资源，退出时要把手上的工作收好。App 是组织这些步骤的入口：它决定谁先启动、谁后停，以及每个资源由谁创建、由谁关闭。写 Mod 或 Service、配置单实例锁、排查停机卡住时读这一篇。

名词不熟的话先读[入门](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/01-app-lifecycle.md)，其他模块见[模块总目录](../README.md)。

## 1. App 负责什么

App 提供这些能力：

- 服务选择
- Mod 依赖排序
- 配置声明检查
- 实例 Registry
- 单实例身份
- 生命周期事件
- 停机

一个二进制可以声明多个服务类型，每次启动选其中一个。Mod 负责基础设施，Service 负责业务运行。

## 2. 启动

### 启动顺序

配置加载和声明检查在任何外部业务副作用之前完成。

共享 Mod 和服务专属 Mod 不能重名。依赖写 Mod 的名称，不要写某个 Mod 恰好发布的 capability 名称。

静态注册不做网络 I/O，包括实体 kind、builder、handler、协议路由。生成的 registry 把这些注册聚合成一个正式入口。

单实例锁在 Mod 初始化之前获取。锁里的持有者 token 标识本次启动（incarnation）。同一个 sid 重启时，新进程不会把旧进程的工作误认成自己的。

### 从 Registry 取能力

Registry 是本 App 的能力表。业务通过 `app.Lookup` 取接口：

```go
lease, ok := app.Lookup[app.SingletonLease](registry, app.ModSingletonLease)
```

### 装配失败时的清理

装配中途失败时，已经成功创建的资源要释放。只在全部启动成功后的 Shutdown 里清理是不够的。

## 3. 运行与失败

**RuntimeFailure** 是进程级的信号：进程已经不能继续安全写入。它的失败回调里包含 Nest 的写入围栏（fence）。

fence 和 readiness 各管一件事。fence 保护写入，readiness 告诉流量入口还能不能送流量。

单实例锁丢失时，进程会 fail-stop，不会只记一条警告继续服务。

活性查询只回答“这个进程是否仍持有进程锁”。它不说明实体写权限，也不说明业务健康。

## 4. 单实例锁

**单实例锁**保证同一服务类型加同一个 sid 同一时刻只有一个进程在跑 Mod。它针对的场景是：旧进程卡住了，新进程已经被拉起。

### 配置

| 键 | 缺省 | 说明 |
| --- | --- | --- |
| `singleton.enabled` | false | 是否启用单实例锁 |
| `singleton.key_prefix` | 无 | 锁键前缀，同一套部署的全部服务相同；启用时必填，不能含空白 |
| `singleton.ttl` | 15s | 锁的有效期；用 etcd 后端时必须是整秒 |
| `singleton.renew_interval` | 3s | 续期节拍 |
| `singleton.guard` | 5s | 有效期末尾的保护段 |
| `singleton.startup_wait` | 2 × `ttl` | 启动时等锁的上限；生成工程写 35s |

启用时 App 会检查三条时间关系：

- `renew_interval` ≤ `guard`
- 2 × `renew_interval` ≤ `ttl − guard`
- `startup_wait` ≥ `ttl` + 2 × `renew_interval`

### 续期节拍

续期按固定节拍进行。上一次及时 Applied 的续期，其发起时刻记为 T。之后的节拍点是 T + k × `renew_interval`。

每一拍的结果按下面处理：

| 续期结果 | 处理 |
| --- | --- |
| 及时 Applied | 继续持有，T 更新为这一拍的发起时刻 |
| 报错或超时 | 记为“结果未知”，下一拍重试 |
| 失败回复不早于 T + `ttl − guard` | 判定失锁，fail-stop |

最后一条让进程在键可能过期之前停下。

### 后端短暂不可用时能扛多久

后端不可用时，最后一次能挽回的是“失败回复第一次落到 T + `ttl − guard` 之后”的那一拍。后端在这一拍之前恢复，就继续持有；晚于这一拍，就失锁。

后端不可用可能在 T 之后将近一个 `renew_interval` 才开始。所以从断开时算起，对任意相位都扛得住的时长要再减一个 `renew_interval`。

| 故障表现 | 最后能挽回的一拍 | 缺省配置下（`ttl` 15s、`renew_interval` 3s、`guard` 5s） | 从断开算起稳妥能扛的时长 |
| --- | --- | --- | --- |
| 立即失败（连接被拒） | T 之后第一个不早于 T + `ttl − guard` 的节拍，即 T + ⌈(`ttl − guard`) / `renew_interval`⌉ × `renew_interval` | T+12s | 9～12s |
| 请求挂到单次超时才失败（丢包） | 比上一行再早一拍 | T+9s，它的超时结论落在 T+12s | 6～9s |

注意这个时长短于 `ttl − guard`。

后端恢复后，客户端重连还有延迟。etcd 客户端是 gRPC 连接的重连退避，这段时间里续期仍然失败。依赖“短断开不停服”的用例或运维预案，要按上表的时长留出余量。重连延迟只会让失锁提前，不会让两个进程同时持锁。

### 后端：etcd

生成工程的后端是 `kitetcd.SingletonStore`（[wiring/etcd/singleton.go](../../../wiring/etcd/singleton.go)，import 路径 `github.com/tjbdwanghaibo/roost-core/wiring/etcd`）。生成的 bootstrap 在 `*app.App` 上这样安装：

```go
a.Singleton(kitetcd.SingletonStore)
```

锁和服务发现共用一个 etcd 集群，也就是同一组 `etcd.endpoints`。

- 锁键是 `<singleton.key_prefix>:<server_type>:<sid>`，挂在持有者申请的 `ttl` 秒租约上。
- 续锁就是续租约：先 KeepAlive，再核对键值与租约。
- 业务时间高水位存在 `<key_prefix>:business_time`，不挂租约。
- `singleton.ttl` 必须是整秒，因为 etcd 租约以秒计。不是整秒时 opener 直接拒绝，不会偷偷取整。
- 续锁和 Live 查询用两个独立的 etcd 客户端。Live 的并发读不会把续锁排在后面。

框架层的接口、状态机和时间关系与后端无关。

#### 整个工程用同一套 etcd

Live、Gate 和 cellworldhost 的 IdentityChecker 要读别的进程的锁键。所以一个工程里所有开锁或读锁的服务，必须用同一组 `etcd.endpoints` 和同一个 `singleton.key_prefix`。`roost doctor` 的 `singleton:etcd-consistent` 检查这一条。

#### etcd 换 leader 时的启动等待

etcd 租约由 leader 从收到 Grant / KeepAlive 时开始计时，不早于 App 读取的 `asked`。etcd 换 leader 时会把全部租约续满一次。旧锁只会更晚过期，互斥不受影响。

代价是新进程最坏要等 2 × `ttl` 再多约 1s。缺省的 2 × `ttl` = 30s 没有余量，所以生成的 `singleton.startup_wait` 是 35s。手写配置不写 `startup_wait` 时仍取 2 × `ttl`。

### 有效窗口过期后不再恢复

单实例锁的本地有效窗口是上一次及时续期的发起时刻加 `ttl`。窗口一过，进程**永久失锁并 fail-stop**。之后即使续期 Applied、后端的键仍是自己的，也不会恢复。

这对所有开了 singleton 的服务都生效。进程被 SIGSTOP、长 GC、调试器断点或虚拟机暂停超过 `ttl`（缺省 15s），恢复后就会停下，由编排重启。

续期 goroutine 在每次 CAS 之前和之后都核对一次窗口。迟到的 Applied 不会延长写入许可。

### 在业务入口检查租约

需要跨进程接管的模块（例如 cellworld）经 `app.Lookup` 取 `ModSingletonLease` 能力，类型是 `SingletonLease`。在业务准入、提交、出站之前调用它的 `Check()`。

`Check()` 只看本地时钟，不访问协调存储。它覆盖的情况是：进程恢复后，业务 goroutine 比续期 goroutine 先被调度。

`Check()` 发现窗口已过时，会把锁置为 Lost，并**在调用方的 goroutine 上同步**执行 RuntimeFailure 的 OnFail 回调，包括 Nest 围栏。所以新加的 OnFail 回调：

- 不能假设自己由续期 goroutine 调用；
- 不能去拿业务入口正持有的锁。

### 运行相关测试

```sh
go test ./framework/app -run 'TestSingletonSurvivesAStoreOutageOnlyUntilTheLastChanceBeat|TestSingletonExpiredWindowCannotBeRevived|TestSingletonALateAppliedRenewalDoesNotCount|TestSingletonLocalGuardExpiresBeforeRenewalRuns'
```

前三个在 `singleton_test.go`，最后一个在 `singleton_identity_test.go`。

## 5. 停机

### 三步停机

停机分三步：

1. 发起关闭。发起关闭是幂等的。
2. 在调用方的 context 内等待真正排空。等待超时返回 context 错误，对象和底层资源保留，可以继续等。
3. 排空之后释放资源。

关闭 channel 不等于所有回调都已退出。等待超时也不能提前释放单实例锁。

### 停机顺序

整个停机共用一个 `shutdown.total_timeout` 窗口（缺省 30s），按下面的顺序进行：

1. 发布 `service.stopping`。ops 据此撤销就绪。
2. 关闭全部外部输入并排空。
3. `Service.Shutdown`。
4. 逆序停服务专属 Mod，再停共享 Mod。
5. 释放单实例锁。
6. 发布 `service.stopped`。

某个依赖没排空时，不会继续停它依赖的更底层 Mod。容器的终止宽限期要覆盖关输入、Service、所有 Mod 的预算和锁释放的时间。

### 5.1 关闭外部输入

规则：**任何外部输入，在它用到的依赖停止之前，已经关闭准入并排空。**

关闭之后到达的请求得到确定的答复：“没执行、可重试”（`errcode.CodeRetryable`）或 no responders。关闭之前已经接受的请求，处理完再往下走。这件事由 App 统一做，模块和生成模板不用各自实现。

#### 实现 IngressCloser

拥有外部输入的 Mod 或 Service 实现 `app.IngressCloser`：

```go
type IngressCloser interface {
	CloseIngress(ctx context.Context) error
}
```

`CloseIngress(ctx)` 的契约：

- 关闭准入，幂等。
- 在 ctx 内等已接受的处理完。ctx 先结束时返回 ctx 错误，之后可以再调用。
- 只停“接收”。出向能力留到它自己的 Stop。

运行中才建立的输入，例如在 `Service.Init` 里订阅的消费者，用 `app.AddIngress(registry, name, closer)` 登记。停机第一步开始之后再登记会被拒绝。

#### App 怎么调用

App 在 `service.stopping` 之后、`Service.Shutdown` 和任何 Mod 停止之前，**并发**调用全部 `CloseIngress`：

- 已 Start 的 Mod；
- Init 已返回的 Service；
- Registry 里登记的输入。

它们在同一个停机预算内等待返回。等在途请求的时间花在总预算里，不占某个 Mod 的停机份额。

任何一个没排空，都按停机不完整处理：不调 `Shutdown`、不停 Mod、不放锁。没排空包括返回 ctx 错误、到期不返回、panic。

#### 框架已经接上的输入

| 输入 | 关闭后的行为 |
| --- | --- |
| 总线（nats Mod → `Bus.CloseIngress`） | 全部已注册的 RPC 方法撤下，模块消息不再接收；出向发送照常，直到 Bus 停止 |
| ops 的 `/admin/execute` | 之后答 503 “service stopping”；健康、就绪、指标照常 |
| `kitdataengine.SubscribeEffects` 建的 effect 消费者 | Drain 并等在途处理 |
| `kitsaga.Steps` 的步骤消费者 | Drain 并等在途处理 |

所以 owner Mod、生成的独立进程 `Server`、内置服务的 Mod 都不用自己撤 handler。

#### 不在这一步关的输入

玩家 TCP、网关、实体定时器的 Mod 依赖它们用到的 Mod。按依赖逆序停止时它们先停，所以不在第一步处理。

业务在 `Service.Init` 里直接用 `IJetStream.Subscribe` 建的消费者不会自动登记。由业务在 `Shutdown` 里关闭，或者自己调用 `AddIngress` 登记。

### 5.2 启动中收到停机信号

启动中收到信号，指某个 Mod 的 Start 或 `Service.Init` 还没返回。这时走同一套有序停机，只停已经开始的部分：

1. 停机预算开始计时。
2. 关闭已启动部分的输入。在途请求答完，之后到达的答“没执行”。
3. 在预算内等正在跑的那一步返回。Mod 的 Init / Start 和 `Service.Init` 不收 ctx，只能等。
4. 它返回了，就算已启动。
5. `Service.Shutdown`，仅当 Init 已返回。
6. 逆序停已 Provide 的 Mod。
7. 释放锁。

如果那一步在预算内不返回，App 保留依赖和锁，直接返回。

### 5.3 启动超时与启动失败

`startup.timeout`（缺省 2m）到期时，App 只关输入，不等那个已经超时的步骤，保留依赖和锁返回。

启动失败指某一步返回错误，或启动检查点发现 fail-stop。这时同样先关输入，再 `Service.Shutdown`，再停 Mod。

## 6. 配置检查与观测

ConfigSchema 声明键和约束，Validator 负责跨字段的条件。

`--check-config` 检查真实的配置文件存在且值合法，缺文件会报错，不会当成成功。入口文件写了 `config.includes` 时，检查的是叠加后的结果，被引入的文件缺失同样报错。叠加规则见[配置与数据表](07-config.md)的“把配置拆成多个文件”一节。

`/readyz` 上 Degraded 仍算就绪，只有 Fail 才阻断。关闭服务时先撤销就绪。

## 限制

- etcd 连续不可用的时间超过“后端短暂不可用时能扛多久”一节算出的时长，所有开着单实例锁的进程都会在窗口末尾停下。etcd 因此同时决定路由和存活，生产环境要用三节点或更多的 etcd。
- 后端恢复后客户端重连有延迟，这段时间续期仍会失败。依赖“短断开不停服”的预案，要按“后端短暂不可用时能扛多久”一节的时长再留余量。
- 进程暂停超过 `ttl`（SIGSTOP、长 GC、调试器、虚拟机暂停）后会永久失锁并停下。要靠编排把它重启。
- etcd 换 leader 时，新进程最坏要等 2 × `ttl` 再多约 1s 才能拿到锁。手写配置不写 `startup_wait` 时可能因此启动超时失败，由部署重启兜底；需要避免的话照生成工程写 35s。
- `Check()` 之后、真正写入之前仍有一个空档，单靠本地时钟消除不了。跨进程写入的最终防线是存储侧的条件写，例如 cellworld 对授权记录做 CAS。
- 活性查询只说明进程持有锁，不说明实体写权限或业务健康。健康接口返回 200 不能代替恢复 gate 或写入 fence。
- 停机时有外部输入没排空，App 不调 `Service.Shutdown`、不停 Mod、不释放锁。把容器终止宽限期设得足够长。
- Mod 的 Init / Start 和 `Service.Init` 不收 ctx。启动中收到停机信号时，如果它们在预算内不返回，依赖和锁会一直保留到进程退出。
- 在 `Service.Init` 里直接用 `IJetStream.Subscribe` 建的消费者不会在停机第一步自动关闭。要么在 `Shutdown` 里关，要么用 `AddIngress` 登记。
