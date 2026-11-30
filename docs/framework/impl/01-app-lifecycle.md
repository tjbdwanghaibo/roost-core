# App 与生命周期：实现

游戏服启动时要加载配置、连接资源，退出时要把正在做的工作收好。**App** 就是组织这些步骤的入口。

这一页写给要改 App 本身的人：改之前要守住哪些契约，代码在哪里，改完跑哪些测试。只是接入 App 的话，读[设计与使用](../guide/01-app-lifecycle.md)就够了。

## 代码范围

App 的生命周期由四个包组成：

- `framework/app`：启动、停机、配置检查、单实例锁、fail-stop。
- `infra/base/lifecycle`：生命周期事件和 hook，以及 `ManagerGroup`。
- `framework/manager`：Manager 的依赖排序、启动和停止。
- `internal/stopcontract`：检查 Stop 实现是否符合共同的停机约定。

## 修改时要守住的契约

### Mod 注册与依赖

- Mod 名重复时，App 拒绝启动。服务专属 Mod 和共享 Mod 同名也一样拒绝。
- `DependsOn` 写 Mod 的名称，不要写某个 Mod 恰好在 Registry 里发布的 capability 名称。

### 服务在 Mod 之前登记

App 在任何 Mod Init 之前，把本次运行的 Service 登记为 `app.ModService`。服务类型未知时不登记，随后启动失败。

登记不改变阶段顺序：先 Mod Init → Provide → Start，然后才是 `Service.Init`。

`app.ModService` 只用来让 Mod 在自己的生命周期里调用服务声明的可选钩子。目前唯一的钩子是 `wiring/nest` 的 `NestHandlerInstaller`：

```go
// corenest 是 github.com/tjbdwanghaibo/roost-core/framework/nest
type NestHandlerInstaller interface {
	InstallNestHandlers(corenest.HandlerRegistrar) error
}
```

Nest Mod 在引擎 Start 之前调用一次 `InstallNestHandlers`，服务把只属于这个引擎实例的 handler 注册上去。实例表只在 Start 之前接受注册。钩子返回错误时，Nest Mod 启动失败。

回归测试：`app_test.go` 的 `TestModsSeeTheRunningServiceBeforeTheyStart`，`wiring/nest` 的 `TestServiceInstallsInstanceHandlersBeforeTheEngineStarts`。

### 停机顺序

正常停机按下面的顺序走，每一步都在停机总预算 `shutdown.total_timeout` 内完成：

1. 发布 `service.stopping`。
2. 关闭全部外部输入并排空（`ingress.go` 的 `closeIngress`）。
3. 等 Serve 和 `Service.Shutdown` 返回。
4. 逆序停服务专属 Mod，再逆序停共享 Mod。
5. 发布 `service.stopped`。

全部 Mod 停完，才允许释放单实例锁。

**任何一步没在预算内结束，App 就直接返回，不再往下走。** 后面的依赖和单实例锁保持不动，因为还可能有代码在用它们。Shutdown 超时绝不能提前释放仍被使用的依赖。

### 新增外部输入

外部输入指别的进程或客户端能主动送进来、会触发本进程业务处理的东西，比如总线 RPC 与模块消息、消费者投递、运维命令。

新增外部输入时，有两种接法：

- 拥有输入的 Mod 或 Service 实现 `IngressCloser`。
- 运行中才建立的输入（例如 `Service.Init` 里订阅的 JetStream 消费者），在建立处调用 `AddIngress` 登记。

不要在 Mod 的 Stop 里各自撤输入。停机第一步会并发调用全部 `CloseIngress`，排空时间取最长的一个。

`CloseIngress` 的要求：

| 要求 | 说明 |
| --- | --- |
| 幂等 | 可能被调用多次。启动被打断时，App 会关两次。 |
| 只停接收 | 关闭准入后，新到的输入不进处理，答复“没执行、可重试”。总线 RPC 答 `errcode.CodeRetryable` 或 no responders；消费者的消息留在流里。 |
| 等在途处理 | 在 ctx 内等已接受的处理完成。 |
| ctx 错误可重试 | ctx 先结束时返回 ctx 错误。用新 ctx 再调用，继续等同一次排空。 |
| 不碰出向能力 | 发消息、调别的服务这类出向能力，以及对象自己的资源，留到它自己的 Stop。 |

`CloseIngress` 返回 ctx 错误时，App 把停机当作不完整：不调 `Service.Shutdown`，不停 Mod，不释放单实例锁。

依赖顺序已经能保证先停的输入，不必实现 `IngressCloser`。玩家 TCP、网关、实体定时器就属于这一类：它们的 Mod 依赖自己用到的 Mod，所以会先停。

没有 App、直接驱动 Mod 或 Service 的工具和测试，用 `CloseRegisteredIngress` 关闭经 `AddIngress` 登记的输入。

### 启动被打断或失败

启动阶段的收尾和停机走同一顺序：关输入 → `Service.Shutdown` → 停已 Provide 的 Mod → 放锁。

| 情况 | 收尾函数 | 做法 |
| --- | --- | --- |
| 收到停机信号 | `stopInterruptedStartup` | 关输入，在停机预算内等正在跑的那一步返回。再关一次这期间新启动、新登记的输入，然后 Shutdown、停已 Provide 的 Mod、放锁。 |
| `startup.timeout` 到期 | `stopInterruptedStartup` | 关输入后不再等那一步，保留依赖和锁返回。 |
| 某一步返回错误，或启动检查点发现 fail-stop | `cleanupAfterStartupFailure` | 关输入。`Service.Init` 已返回时调 Shutdown。然后停已 Provide 的 Mod，放锁。 |

和正常停机一样，任何一步没在时限内结束，后面的依赖和锁都保持不动。启动被打断时不发布 `service.stopping` 和 `service.stopped`，因为 `service.started` 还没发布过。

`runStartupStep` 没等到结束的步骤会以 `startupStep` 交还。它仍在运行，不能当作已经结束。

### fail-stop

失去单实例锁，或者持久化结果无法判定时，都触发统一的 fail-stop（`RuntimeFailure`）。运行中触发时，App 走正常的优雅停机。启动阶段由检查点发现，走 `cleanupAfterStartupFailure`。

## 修改并发、失败与恢复逻辑

动手前，沿正式调用入口确认四件事：谁拥有这个对象，锁或事务的作用域，准入点在哪，释放点在哪。

对下面每种结果，分别写清返回什么错误、由谁收尾：

- 明确拒绝
- 已经接纳
- 结果未知
- 持久确认
- 投影完成

改公开类型、配置或线格式时，同时更新生成器、调用方和使用篇，免得同一个 tag 的实现和文档讲的是两套契约。

写测试的要求：

- 修并发问题，用可控的 barrier 或时钟构造出修复前的失败。不要靠 sleep 碰运气通过。
- 停机测试要检查在途回调和依赖释放。
- 持久化测试要检查恢复后的数据和重复输入。
- 外部系统的真实故障，单独写测试。

## 源码文件与导出类型

<details>
<summary>展开源码目录</summary>

### framework/app

| 源码 | 导出类型 |
| --- | --- |
| [app.go](../../../framework/app/app.go) | `App` |
| [business_clock.go](../../../framework/app/business_clock.go) | 无导出类型 |
| [business_time.go](../../../framework/app/business_time.go) | 无导出类型 |
| [config_schema.go](../../../framework/app/config_schema.go) | `ConfigSchema`、`ModConfigSchema`、`ModConfigCrossChecker`、`ServiceIdentity` |
| [config_validation.go](../../../framework/app/config_validation.go) | 无导出类型 |
| [config_values.go](../../../framework/app/config_values.go) | 无导出类型 |
| [ingress.go](../../../framework/app/ingress.go) | `IngressCloser`、`IngressFunc`（`AddIngress`、`CloseRegisteredIngress`） |
| [log_frame.go](../../../framework/app/log_frame.go) | `LogFrame` |
| [manager.go](../../../framework/app/manager.go) | `IManager`、`IManagerStopperWithContext`、`ManagerDependencyProvider` |
| [mod.go](../../../framework/app/mod.go) | `Mod`、`ModStopperWithContext`、`ModStopBudgetProvider`、`ModDependencyProvider`、`ModOptionalDependencyProvider` |
| [name.go](../../../framework/app/name.go) | `ModName`、`ServiceName` |
| [registry.go](../../../framework/app/registry.go) | `Registry`、`Capability` |
| [runtime_failure.go](../../../framework/app/runtime_failure.go) | `RuntimeFailure` |
| [service.go](../../../framework/app/service.go) | `Service` |
| [singleton.go](../../../framework/app/singleton.go) | `SingletonStore`、`SingletonOpener`、`SingletonLiveness`、`SingletonIncarnation` |
| [singleton_identity.go](../../../framework/app/singleton_identity.go) | `SingletonIdentityChecker`、`SingletonLease`、`ModSingletonLease` |
| [startup.go](../../../framework/app/startup.go) | 无导出类型；内部的 `runStartupStep`、`startupStep` |

### framework/app/buildinfo

| 源码 | 导出类型 |
| --- | --- |
| [buildinfo.go](../../../framework/app/buildinfo/buildinfo.go) | `BuildInfo` |

### internal/stopcontract

| 源码 | 导出类型 |
| --- | --- |
| [stopcontract.go](../../../internal/stopcontract/stopcontract.go) | `Hooks` |

### infra/base/lifecycle

| 源码 | 导出类型 |
| --- | --- |
| [lifecycle.go](../../../infra/base/lifecycle/lifecycle.go) | `Phase`、`Event`、`Handler`、`Hook`、`Registry` |
| [manager_group.go](../../../infra/base/lifecycle/manager_group.go) | `Manager`、`ManagerGroupState`、`ManagerGroup` |

### framework/manager

| 源码 | 导出类型 |
| --- | --- |
| [engine.go](../../../framework/manager/engine.go) | `Engine` |
| [order.go](../../../framework/manager/order.go) | 无导出类型 |

</details>

## 运行测试

改了哪块，就跑哪个包的测试，可以按主题筛选：

```sh
go test ./framework/app/ -run 'Test.*Singleton'
go test ./framework/app/ -run 'Test.*Shutdown'
go test ./framework/app/ -run 'Test.*Config'
```

跨包的行为变化跑全仓测试。并发相关的改动加 `-race`。改了生成器，要重新生成并确认没有漂移，再用正式消费工程验证一遍。

依赖真实外部资源的测试，没启用就不算跑过。结果以 `go test` 实际输出的 PASS、FAIL、SKIP 为准。

容量和性能数字以[性能报告](../../performance/README.md)为准。没有新的测量，不要改文档里的容量承诺。

下面按文件列出每个测试文件里的代表性用例，方便找到已有覆盖。每个文件只列了一部分，其余的看文件本身。

<details>
<summary>展开测试目录</summary>

### framework/app

- [app_test.go](../../../framework/app/app_test.go)：`TestAppReturnsServeError`、`TestAppExplicitConfigPathFailsClosed`、`TestAppInvalidDefaultConfigFailsClosed`、`TestAppReturnsShutdownError`、`TestAppReturnsServiceStoppingLifecycleError`、`TestModsSeeTheRunningServiceBeforeTheyStart`、`TestSignalDuringModStartStopsWhatStartedOnceTheStartReturns`
- [business_clock_contract_test.go](../../../framework/app/business_clock_contract_test.go)：`TestBusinessClockFollowsTheConfiguredOffset`、`TestOffsetMovesBusinessTimeButNotTheSingletonLease`、`TestBusinessTimeMovingBackRefusesToStart`、`TestBusinessTimeMayMoveForwardOrStay`、`TestTheHighWaterMarkAdvancesWhileRunning`
- [config_contract_test.go](../../../framework/app/config_contract_test.go)：`TestCheckConfigRequiresAnExistingFile`、`TestCheckConfigAcceptsExistingDefaultFileWithoutStartingService`、`TestSortModsRejectsNameAlreadyOwnedBySharedMod`、`TestConfigIntAcceptsWholeNumbersOnly`、`TestCheckConfigReportsEveryModsErrorsAtOnce`
- [example_test.go](../../../framework/app/example_test.go)：示例代码
- [ingress_test.go](../../../framework/app/ingress_test.go)：`TestRequestsAfterShutdownBeginsNeverReachTheHandler`、`TestWaitingForInFlightRequestsIsNotChargedToOneModsShare`、`TestInputsThatDoNotDrainKeepTheServiceAndTheMods`、`TestAddIngressIsClosedBeforeServiceShutdown`、`TestSignalDuringServiceInitStopsInOrderAndAnswersInFlightRequests`、`TestStartupTimeoutClosesTheInputsWithoutWaitingForTheStep`
- [mod_test.go](../../../framework/app/mod_test.go)：`TestSortModsOrdersPresentOptionalDependencies`、`TestSortModsIgnoresAbsentOptionalDependencies`、`TestSortModsDetectsOptionalDependencyCycle`、`TestSingleModValidation`、`TestSingleModExecuteFailsBeforeInit`
- [singleton_identity_test.go](../../../framework/app/singleton_identity_test.go)：`TestSingletonIdentityChecksTheCurrentToken`、`TestSingletonIdentityCapabilityUsesTheSameHeldLock`、`TestSingletonIncarnationIsTheHeldLocksIdentity`
- [singleton_test.go](../../../framework/app/singleton_test.go)：`TestSingletonWaitsForTheHolderBeforeAnyModInit`、`TestSingletonGivesUpAtStartupWaitWithoutTakingTheKey`、`TestSingletonTakesOverAfterTheHolderExpires`、`TestSingletonReportsAnUnavailableStoreAtStartupWait`、`TestSingletonClaimsItsOwnValueAfterALostAcquireReply`
- [stop_budget_test.go](../../../framework/app/stop_budget_test.go)：`TestGeneratedDefaultsGrantDataEngineItsScaledDeclaredBudget`、`TestServiceModStopPlansAroundLaterSharedDeclaredBudget`、`TestDeclaredStopBudgetAppliesWithoutTotalDeadline`、`TestAppShutdownGrantsDeclaredStopBudgetAcrossModGroups`、`TestDeclaredStopBudgetIsGrantedWhenTotalCoversItAndTheFloors`

### framework/app/buildinfo

- [buildinfo_test.go](../../../framework/app/buildinfo/buildinfo_test.go)：`TestInfoDefaultsToDevVersion`、`TestInfoStringIncludesLinkedMetadata`

### internal/stopcontract

- [stopcontract_test.go](../../../internal/stopcontract/stopcontract_test.go)：`TestCheckPassesAStopperBuiltOnTheSharedLifetime`、`TestCheckCatchesKnownWrongStoppers`

### infra/base/lifecycle

- [lifecycle_test.go](../../../infra/base/lifecycle/lifecycle_test.go)：`TestEmitOrder`、`TestEmitAllContinuesAfterFailure`、`TestRegisterReplacesSamePhaseAndName`、`TestEmitRecoversHookPanic`、`TestEmitAllWatchedReportsEachHookBeforeItRuns`
- [manager_group_test.go](../../../infra/base/lifecycle/manager_group_test.go)：`TestManagerGroupLifecycleAndIdempotentStop`、`TestManagerGroupInitFailureRollsBackInitializedOnly`、`TestManagerGroupStartFailureContainsPanicAndContinuesCleanup`、`TestNewManagerGroupRejectsInvalidNames`

### framework/manager

- [engine_lifecycle_test.go](../../../framework/manager/engine_lifecycle_test.go)：`TestConcurrentStartHasOneOwner`、`TestSingleAttemptAfterFailureOrStop`、`TestProvidePreconditionDoesNotConsumeStartup`、`TestLastStartupHandoverAlsoContainsStopPanic`、`TestStopPanicPreservesCauseAndContinues`
- [engine_test.go](../../../framework/manager/engine_test.go)：`TestEngineStartsInRegistrationOrderAndStopsInReverse`、`TestEngineStartsDependenciesFirstAndTearsDownAfterDependents`、`TestEngineOrderIsStableAcrossRunsForIndependentManagers`、`TestEngineRollsBackStartedManagersWhenOneFails`、`TestEngineStopPrefersBoundedHookAndPassesContext`
- [order_test.go](../../../framework/manager/order_test.go)：`TestOrderRejectsCyclesByName`、`TestOrderRejectsMissingDependencyNamingBothSides`、`TestOrderRejectsDuplicateAndInvalidEntries`、`TestOrderHandlesDiamondDependencies`、`TestOrderIgnoresDependsOnListingOrder`

### wiring/nest

- [nest_mod_test.go](../../../wiring/nest/nest_mod_test.go)：`TestServiceInstallsInstanceHandlersBeforeTheEngineStarts`

</details>

## 限制

- Mod 的 Init、Provide、Start 和 `Service.Init` 都不接收 ctx。某一步卡住时，App 杀不掉它，只能等它自己返回。
- `startup.timeout` 到期时，App 不等卡住的那一步，直接保留依赖和单实例锁返回。启用单实例锁时，锁要等 TTL 过期才会释放，下一个实例在这之前拿不到锁。
- 停机任何一步超出 `shutdown.total_timeout`，同样保留依赖和锁返回，锁也要等 TTL 过期。
- 不配合 ctx 的 `CloseIngress` 到期还没返回时，会留在自己的 goroutine 里继续跑，App 按停机不完整处理。
- 停机第一步开始之后再调用 `AddIngress` 会返回错误。调用方要自己撤掉刚建立的输入，App 不会再关它。
- `NestHandlerInstaller` 钩子在 Mod Start 里同步执行，里面不能等待。
