# Service 领域能力：实现与维护

账号、邮件、聊天、排行这类能力有自己的数据和接口，可以在本进程里用，也可以拆成单独的进程。这一篇写给要改这些代码的人：代码放在哪里，哪些契约不能破，改完怎么重新生成和回归。

只是接入使用的话，先读[设计与使用](../guide/09-services.md)。

## 代码在哪里

Service 相关的代码在四个地方：`service`、`infra/network/servicerpc`、`infra/observe/servicemetrics`、`wiring`。

每个领域分成两半。领域包放接口、模型、存储和运行循环，生成的传输文件是 `*_rpc_gen.go`。接线包放 Mod、ClientMod 和 `*_rpc_assembly_gen.go`，生成声明指向领域源码，接线包里不保留领域类型的别名。

| 领域 | 运行实现 | 配置与进程接线 |
| --- | --- | --- |
| account | [account](../../../service/account) | [wiring/account](../../../wiring/account) |
| activity | [activity](../../../service/activity) | [wiring/activity](../../../wiring/activity) |
| chat | [chat](../../../service/chat) | [wiring/chat](../../../wiring/chat) |
| directory | [directory](../../../service/directory) | [wiring/directory](../../../wiring/directory) |
| global | [global](../../../service/global) | [wiring/global](../../../wiring/global) |
| mail | [mail](../../../service/mail) | [wiring/mail](../../../wiring/mail) |
| match | [match](../../../service/match) | [wiring/match](../../../wiring/match) |
| platform | [platform](../../../service/platform) | [wiring/platform](../../../wiring/platform) |
| rank | [rank](../../../service/rank) | [wiring/rank](../../../wiring/rank) |
| session | [session](../../../service/session) | [wiring/session](../../../wiring/session) |

`service/session` 管的是副本和试炼的 Run，和 Gate 的网络连接无关。

Account 和 Platform 的协作者如果需要注册表里的能力，就实现 `RegistryBound`，这一步检查留在 Wiring 里。领域包只通过明确注入的接口访问业务能力。

每个包的完整文件和分类见[全包索引](../PACKAGES.md)。

## 必须保持的契约

改任何一个领域，下面几条都不能破：

1. 公开接口和 `.local` 管理接口分开。
2. 幂等身份在重试之间保持不变。结果未知的请求不能当成没执行。
3. account 的身份校验、玩家号分配和名字规则是必需的协作者。
4. 领域模型、存储、RPC 传输和周期运行都放在 service 里。Wiring 只负责构造实例，并把生命周期委托给它。

路由 RPC 和 chat 频道写入还有各自的契约，见下面两节。

### 路由 RPC

路由 RPC 的客户端是 [routed.go](../../../infra/network/servicerpc/routed.go) 里的 `CallRoutedChecked`。它按实体 ID 找到 owner 再发请求，查找顺序是：

1. `BusClient` 自己的路由缓存。条目有效期 30 秒（`RouteCacheTTL`），每个客户端最多 65536 条（`RouteCacheCapacity`），满了按 LRU 淘汰。
2. 缓存没有时问 `RouteResolver`。

缓存和查找结果都只是路由提示，最终由服务端裁决。各种答复的处理如下：

| 情况 | 客户端做法 |
| --- | --- |
| 查找接口答“实体不存在” | 不发请求，原样返回 |
| 服务端答复改投，并带了另一个 sid | 把缓存改成改投目标，清零响应，改投一次。改投最多一次 |
| no responders | 删掉这条缓存，重新查找一次。查到别的 sid 才再发，否则原样返回 |

缓存不记“实体不存在”，也就是没有负缓存。

`Classify` 把错误归成四类：

| 类别 | 归入的错误 | 调用方怎么做 |
| --- | --- | --- |
| 成功 | 没有错误 | 用响应里的新状态 |
| 业务拒绝 | 业务错误码，包括“实体不存在” | 不重试 |
| 可重试 | 确定没执行的：no responders、`CodeRetryable`、`CodeRedirect` | 用同一个 RequestID 重试 |
| 结果未知 | 其他拿不准的错误，例如超时、取消、传输或解码错误、`CodeInternal` | 用同一个 RequestID 查结果或原样重发 |

Remote 一侧的三块实现在 [wiring/remoteentity](../../../wiring/remoteentity/route.go)，因为 infra 不能依赖 framework：

- 查找接口的实现：先读 Redis 登记，没有再读持久所有权记录。
- 服务端前置检查 `RPCRouteCheck`。
- 把 Remote 的写错误映射成答复的 `RPCWriteAnswer`。

缩容的入口是 `(*bus.Bus).LeaveRPCQueue`。它只退订这个方法的服务级队列组订阅，实例主题不动。退订的订阅会从 `b.subs` 里拿掉，停止时不会再退订一次。

相关测试：`infra/network/servicerpc/routed_test.go`、`wiring/remoteentity/rpc_answer_test.go`、`wiring/remoteentity/route_test.go`、`infra/network/bus/rpc_contract_test.go`。怎么在业务里用路由 RPC，见[设计与使用](../guide/09-services.md)里“路由 RPC 与改投”一节。

### chat 频道写入

chat 一个频道的状态存成一个 versionstore 键。每次写（发消息、Prune）都是一次 compare-and-set。

同一进程里，对同一频道的写先在 `channelStore.writers` 排队，轮到了再做 compare-and-set。`writers` 是按频道键的进程内写锁：

- 等待时看 ctx，期限到了返回 ctx 的错误，不写。
- 没人用的键不留在表里。

排队是为了不在存储上互相抢。不排队时，同时写一个频道的人越多，抢输的越多，输满 `versionstore.DefaultMaxAttempts` 次就以 conflict 失败。在[千人登录潮压测](../../performance/benchmarks/login-burst-20261115/README.md)里，不排队时世界频道写成 281 条，抢输 6391 次。

相关测试在 [chat_test.go](../../../service/chat/chat_test.go)：`TestConcurrentPublishesToOneChannelQueueInsteadOfFightingOverTheWrite`、`TestAQueuedChannelWriteGivesUpAtItsDeadline`。

## 一个服务的两层实现

### mail：领域层和接线层

[service.go](../../../service/mail/service.go) 里的 `New`、`Send`、`deliverAndRecord` 负责领域输入、请求身份、信封和投递结果。存储由 store 和 redis_store 提供。

[mail_mod.go](../../../wiring/mail/mail_mod.go) 从配置和 Registry 接线，用生成的 `mail_rpc_assembly_gen.go` 发布能力，注册 Server 和 ClientMod。不要在 Mod 里另发一份邮件，那样会绕过 `Send` 的幂等。

全服邮件的内置策略是 [broadcast.go](../../../service/mail/broadcast.go) 里的 `LazyBroadcast`：

- 账本是一个 versionstore 文档。分配全局邮件 ID 和登记在同一次 CAS 里完成。
- 账本旁边有一个只增不减的版本提示键，读路径用它 O(1) 判断账本有没有变化。
- 合并（`Mailbox.mergeBroadcasts`）和水位在邮箱的同一次 CAS（`Service.refreshMailbox`）里一起移动。

策略没有自带账本时，Mod 才给它一个 Redis 账本。

### account：接线时必须给协作者

account 和其他领域不一样，Mod 不能只靠配置接线。[account_mod.go](../../../wiring/account/account_mod.go) 的 `NewMod` 要求传入 `IdentityVerifier`、`PlayerIDAllocator`、`NameValidator` 和 `Reporter`。领域逻辑仍在 [service.go](../../../service/account/service.go)。

Redis 键前缀 `account.key_prefix` 在声明里是必填的，没有默认值。这样不同项目不会静默共用同一组键。

## 修改并发、失败与恢复相关的代码

动手前，沿正式的调用入口确认这几件事：

- 谁是拥有者。
- 锁或事务的作用域。
- 准入点和释放点。

明确拒绝、已经接纳、结果未知、持久确认、投影完成，这五种状态要各自给出错误和收尾责任。

改了公开类型、配置或线格式，要同时更新生成器、调用方和使用篇，免得同一个 tag 的代码和文档说的是两套契约。

修并发问题时，用可控的 barrier 或时钟构造出修复前的失败，不要靠 sleep 碰运气通过。测试的要求：

- 停机测试检查在途回调和依赖的释放。
- 持久化测试检查恢复后的数据和重复输入。
- 外部系统真实故障的测试结果单独列出，不和本地测试混在一起。

## 改接口后重新生成与回归

改了接口，要把传输和接线两半都重新生成，并编译真正的消费者：

```sh
GOWORK=off go generate ./service/... ./wiring/...
GOWORK=off go test ./service/... ./wiring/...
GOWORK=off go test ./codegen/internal/servicerpc ./codegen/internal/roost
```

回归要分别覆盖：

- 本地领域行为。
- Init、Provide、Start、Stop。
- 周期任务和停止时的所有权。

## 限制

- 接口层参数里的身份只在可信的服务之间成立。外部玩家接入时，你要把认证过的连接身份映射到参数里。
- RPC 信封能还原业务错误，但不会替你校验终端玩家有没有权限。
- 路由 RPC 最多改投一次。改投后仍不是 owner，调用返回 `CodeRedirect`，按可重试处理。
- chat 的排队只在一个进程内有效。多个 chat 进程同时写一个频道时只靠 compare-and-set，抢输满 `versionstore.DefaultMaxAttempts` 次会以 conflict 失败。
- Redis 和 NATS 集成测试需要真实资源。默认单元测试会跳过它们，跳过不等于通过。
