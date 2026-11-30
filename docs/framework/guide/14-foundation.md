# 其他包与公共基础设施

除了 Nest、DataEngine、Sync 这些核心链路，框架还带了一批工具包：集合、索引、网络与存储驱动、游戏 AI 等。每个包只解决一个较小的问题。需要某项能力时来这里查表，不用把所有包都接进项目。

名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/14-foundation.md)，所有手册的目录在[模块总目录](../README.md)。

## 查一个包能做什么

| 包 | 路径 | 提供什么 | 使用要点 |
| --- | --- | --- | --- |
| ai | `gameplay/ai` | 黑板、行为树、策略与控制器 | 用于游戏里的 AI，由实体宿主推进 |
| container | `infra/base/container` | 桶、池、拓扑排序等 | 对象还回池之后，不要继续持有它的可变引用。遍历时能不能增删，逐个 API 看说明 |
| safemap | `infra/base/safemap` | 分片并发 map | `Range` 先复制快照再在锁外回调，回调里可以读写同一个 map。`Read` 的回调在分片读锁内执行，不能写同一个 map。`Compute` 的回调在分片写锁内执行，不能访问同一个 map。`Range` 的可重入约定不适用于其他回调 |
| index | `infra/base/index` | 泛型内存索引 | 只在内存里，不是数据库索引，也不是持久的权威数据。生命周期由宿主管理 |
| misc | `infra/base/misc` | 整数约束、hash 等叶子工具 | 输入范围和溢出按具体类型约束 |
| migration | `infra/storage/migration` | 按版本显式登记迁移步骤的 Registry | 步骤和落库都由调用方管理。`EntityRepository` 不会自动迁移 DAO schema |
| etcd、etcd/driver | `infra/network/etcd`、`infra/network/etcd/driver` | 服务发现、选举、watch 和具体驱动 | 发现到一个服务，不等于拿到了实体的写权限。连接、重新订阅和关闭由 Mod 管理 |
| nats、nats/driver | `infra/network/nats`、`infra/network/nats/driver` | 消息与 JetStream 的契约和驱动 | 见下文 [JetStream 消息的结算](#jetstream-消息的结算) |
| mongo、redis 及 driver | `infra/storage/mongo`、`infra/storage/redis` 及各自的 `driver` | 数据库契约和具体客户端 | 写入结果未知时保留“未知”，不折算成成功或失败。驱动和接口分在不同的包，core 的契约不反过来依赖具体驱动 |
| bus、servicerpc | `infra/network/bus`、`infra/network/servicerpc` | 服务间调用和 RPC 运行能力 | 传输成功、业务成功、幂等和 affinity 是四件分开的事，分别处理 |
| ownerroute | `infra/network/ownerroute` | 所有者路由 | 路由结果只是提示，写入前仍要做持久的 fence 校验 |
| security | `infra/base/security` | 令牌、签名和限流原语 | 业务授权、密钥轮换和生产网络由宿主负责 |
| httpclient、httpserver、webroute | `infra/network/httpclient`、`infra/network/httpserver`、`infra/network/webroute` | HTTP 出站、入站和生成路由的支撑 | 见下文 [HTTP 路由的超时、错误和压缩](#http-路由的超时错误和压缩) |
| internal/operation、internal/stopcontract | `internal/operation`、`internal/stopcontract` | 操作的准入与排空、共用的停机协议 | 停止返回 nil 时，必须真的已经停完 |
| internal/rangecontract | `internal/rangecontract` | 集合遍历回调的契约测试辅助 | 测试工具，不用于业务存储 |

### JetStream 消息的结算

JetStream 消费者要处理 ACK、NAK、Term、最大投递次数和订阅关闭这几种状态。不同业务对同一种错误的结算方式不同，由业务自己定义。

默认情况下，handler 返回时按返回值自动结算。想把结算放到后台做，调用 `JetStreamMsg.DeferSettle`，把它返回的 settle 交给后台工作，handler 返回 nil。`DeferSettle` 返回 nil 表示这次不能推迟，handler 照旧同步处理并按返回值结算。

推迟中的消息仍算未确认，受消费者的 `MaxAckPending` 约束，超过 `AckWait` 没结算会被 broker 重投。订阅的 `Closed` 会等所有推迟的结算完成后才关闭，所以 settle 最终一定要调用。

### HTTP 路由的超时、错误和压缩

请求体限长、超时、取消、认证和停机都要按应用配置。业务路由通过 wiring/web 的 `web.*` 配置超时和请求体上限。

| 情况 | 行为 |
| --- | --- |
| handler 返回错误，没有自定义错误映射 | webroute 按 errcode 回 400 或 500，内部错误文本不发给客户端 |
| handler panic | httpserver 恢复，回 500。响应已经开始写出时无法改写，直接中断连接 |
| 路由写了 `compress=gzip`，响应成功 | 经 `httpserver.JSONCompressed` 按 `Accept-Encoding` 协商 gzip。只压缩不小于 1 KiB 的响应，响应带 `Vary` 头 |

## 决定新代码放在哪里

只服务某一个核心模块的实现，放在那个模块旁边。被多个模块复用的并发、集合、日志和资源协议，留在基础设施里。

公开的工具 API 可以直接保留，不需要为了“有人用”去造一个框架内部的调用者。

## 找其他包的说明

下面这些包不在本篇，跟着各自的主题讲：

| 包 | 在哪篇 |
| --- | --- |
| actionflow、event、fctx、lock、worker、goroutine | [Nest 调度与实体](02-nest-entity.md) |
| cache、versionstore | [DataEngine 持久化](03-dataengine.md) |
| app、lifecycle、manager | [App 与生命周期](01-app-lifecycle.md) |
| clock、timer | [时间与定时器](10-time.md) |
| metrics、health、log、failurelog、admin | [观测、安全与运维](11-observability.md) |
| attribute、spatial | [游戏技能、战斗与空间](08-skill.md) |

## 查完整包目录

[全包源码索引](../PACKAGES.md)列出每个包的目录、源码文件数、测试文件数和它归哪篇文档讲。这张表从 Git 跟踪的 Go 源文件里提取，不含 docs 和 testdata，但包含示例、命令和脚本包，所以包数和 `go test ./...` 跑到的包数对不上。

C#/Unity 客户端的说明在[客户端 README](../../../client/README.md)。

## 修改基础包

动手前先弄清这几件事：

- 谁拥有这个对象。
- 回调执行时是否持锁，是否允许重入。
- 对象会不会被复用。
- 关闭能不能被取消。

改协议适配时，除了正常路径，还要测取消和结果未知。改集合时，要测遍历中增删、提前返回和资源回收。

比较性能时，在同一台机器上用同样的参数跑多轮。

## 限制

- 有些公开工具包框架内部并不调用，包在仓库里也不说明它经过了生产验证。接入前按你的场景自己测。
- `internal/` 下的包不是对外的稳定 API，业务代码不要依赖它们。
- 一个容器的微基准结果不能外推成整服容量。要估容量，测整服。
