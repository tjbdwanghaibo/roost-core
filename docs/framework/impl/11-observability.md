# 观测、安全与运维：实现与维护

这一页写给要改观测、安全和 HTTP 相关代码的人：指标、健康检查、日志、失败记录、admin 命令、限流与令牌、HTTP 客户端和服务端、错误码。它列出改动时必须守住的契约、代码在哪、改完怎么跑测试。

只是想在业务里加指标、看日志、接健康检查，读[设计与使用](../guide/11-observability.md)就够了。

改完先跑这一组包的测试：

```sh
go test ./infra/observe/... ./infra/base/security ./infra/base/errcode ./infra/network/httpclient ./infra/network/httpserver ./infra/network/webroute
```

## 包和职责

| 包 | 负责 |
| --- | --- |
| `infra/observe/metrics` | 指标注册表：counter、gauge、timer、histogram，快照与 Prometheus 文本导出，序列基数上限 |
| `infra/observe/health` | 健康检查注册表，并发调用各 checker 并聚合成一次快照 |
| `infra/observe/log` | 基于 slog 的日志：上下文与运行时属性、`ELog`、文件轮转 |
| `infra/observe/failurelog` | 存在 Redis 列表里的失败记录 |
| `infra/observe/admin` | 运维命令的注册、执行和审计日志，以及给运维界面用的命令元数据 |
| `infra/base/security` | 限流、会话令牌、payload 签名 |
| `infra/network/httpclient` | JSON HTTP 客户端，带签名头和 `StatusError` |
| `infra/network/httpserver` | HTTP 引擎、路由组、CORS |
| `infra/network/webroute` | 生成的 HTTP 路由在运行时用到的注册、解码和错误映射 |
| `infra/base/errcode` | 错误码定义，以及内部错误到客户端错误码的映射 |

## 必须保持的契约

### 健康与就绪

- checker 返回三种状态：`ok`、`degraded`、`fail`。
- `Degraded` 算可用。它只把快照的 `Degraded` 置真，不影响 `OK`。`Fail` 和未知状态会让 `OK` 为假。
- ops 的 `/readyz` 只在两种情况下返回 503：有 checker 为 `Fail`，或者进程的生命周期就绪位为假。降级项列在响应体的 `degraded_dependencies` 里。
- 每个 checker 默认最多等 `DefaultCheckTimeout`（1.5s），可以用 `Registry.SetCheckTimeout` 改。到期没返回的记为 `Fail`，不拖住整个快照。

### 指标

- 指标定义和文档用同一份来源核对。根包的 `metric_names_gate_test.go` 从源码收集所有写进注册表的指标名、类型和标签键，再和 [OBSERVABILITY](../OBSERVABILITY.md) 的指标清单、`observability/grafana-roost-overview.json`、demo 的仪表盘模板与 README 对照。新增或改名指标时，这几处要一起改。
- 分位数从直方图的固定桶里估算，不用累计总量和次数去推。

### admin 与敏感数据

- admin 的认证和审计与上层审批分开。`Registry.Execute` 只负责执行和写审计日志。
- 审计日志记录命令名、`trace_id`、`operator`、`source`、结果分类和耗时，不记录 payload 和令牌。
- 敏感数据不进日志。

### 日志的帧号

日志行的 `frame` 字段按下面的顺序取值：

1. 在 Nest 请求里，取 fctx 带的帧号。
2. 在请求外，取运行中 Nest Ticker 的帧号。App 通过 `ModLogFrame` 提供 `*app.LogFrame`，Nest Mod 在 Provide 时把自己的帧号接上去。
3. 进程里没有 Nest 时为 0。

## 修改前要确认的事

沿着正式调用入口，先弄清楚这几件事：

- 谁拥有这份状态，锁和事务的作用范围在哪。
- 请求在哪里被准入，资源在哪里释放。
- 明确拒绝、已经接纳、结果未知、持久确认、投影完成这几种情况，各自返回什么错误，由谁收尾。

改了公开类型、配置或线格式，要同时改生成器、调用方和[设计与使用](../guide/11-observability.md)。否则同一个版本里，实现和文档会是两套契约。

## 写测试

- 修并发问题时，用可控的 barrier 或时钟先构造出修复前的失败。不要靠 sleep 碰运气通过。
- 停机测试要检查在途回调是否完成、依赖是否释放。
- 持久化测试要检查恢复后的数据，以及重复输入的处理。
- 需要真实外部系统才能复现的故障，单独写成集成测试。

## 运行测试

| 改了什么 | 怎么跑 |
| --- | --- |
| 单个包 | 跑这个包的测试 |
| 跨包的行为 | 跑全仓测试 |
| 并发相关 | 再加 `-race` 跑一遍 |
| 生成器相关 | 重新生成，确认没有漂移，再在生成出来的工程里跑测试 |
| 指标名或标签 | 跑根包的指标名门禁，命令见下 |

指标名门禁在仓库根目录跑：

```sh
go test -run 'TestObservabilityDocNamesExistingMetrics|TestDashboardsQueryExistingMetricsAndLabels|TestDemoObservabilityReadmeNamesExistingMetrics' .
```

以 `go test` 实际输出的 PASS、FAIL、SKIP 为准，SKIP 不算通过。按名字筛选时，常用 `-run` 里带 `Metric`、`Ready`、`Admin`。

failurelog 有一个需要真实 Redis 的集成测试，带 `integration` 构建标签。设置 `ROOST_REDIS_TEST_ADDR` 或 `ROOST_DATAENGINE_IT_REDIS_ADDR` 后运行：

```sh
ROOST_REDIS_TEST_ADDR=127.0.0.1:6379 go test -tags integration -run TestIntegrationLostScriptReplyDoesNotAppendTwice ./infra/observe/failurelog
```

它用 `roostrevn12:failurelog:` 前缀的键，用例结束时删除。

容量数字只能来自新的测量。性能结论看[性能报告](../../performance/README.md)。

## 源码位置

<details>
<summary>展开源码文件与导出类型</summary>

| 包 | 源码 | 导出类型 |
| --- | --- | --- |
| admin | [admin.go](../../../infra/observe/admin/admin.go) | `Command`、`Result`、`Handler`、`CommandDef`、`RiskLevel`、`CommandMeta`、`Registry`、`MetadataRegistry` |
| errcode | [errcode.go](../../../infra/base/errcode/errcode.go) | `Definition`、`IntError` |
| failurelog | [failurelog.go](../../../infra/observe/failurelog/failurelog.go) | `Config`、`RedisList` |
| health | [health.go](../../../infra/observe/health/health.go) | `Status`、`Result`、`Snapshot`、`Checker`、`CheckerFunc`、`Registry` |
| httpclient | [client.go](../../../infra/network/httpclient/client.go) | `Option`、`Client`、`StatusError` |
| httpserver | [server.go](../../../infra/network/httpserver/server.go) | `Config`、`Option`、`Engine`、`RouteRegistrar`、`Group` |
| httpserver | [cors.go](../../../infra/network/httpserver/cors.go) | `CORS` |
| httpserver | [browser_host.go](../../../infra/network/httpserver/browser_host.go) | 无导出类型 |
| log | [elog.go](../../../infra/observe/log/elog.go) | `IDProvider`、`ELog` |
| log | [log.go](../../../infra/observe/log/log.go) | `Options` |
| log | [ordered_text_handler.go](../../../infra/observe/log/ordered_text_handler.go) | 无导出类型 |
| log | [rotation.go](../../../infra/observe/log/rotation.go) | 无导出类型 |
| metrics | [metrics.go](../../../infra/observe/metrics/metrics.go) | `Kind`、`Labels`、`Metric`、`Registry`、`RegistryOption` |
| metrics | [prometheus.go](../../../infra/observe/metrics/prometheus.go) | 无导出类型 |
| security | [payload_signature.go](../../../infra/base/security/payload_signature.go) | 无导出类型 |
| security | [ratelimit.go](../../../infra/base/security/ratelimit.go) | `RateLimitKey`、`RateLimitConfig`、`RateLimitStats`、`RateLimiter` |
| security | [session_token.go](../../../infra/base/security/session_token.go) | `SessionClaims` |
| webroute | [route.go](../../../infra/network/webroute/route.go) | `Registerer`、`Module`、`Registrar`、`RawRequest`、`ErrorMapper` |

</details>

## 测试位置

<details>
<summary>展开测试文件与用例</summary>

| 包 | 测试文件 | 用例 |
| --- | --- | --- |
| admin | [admin_test.go](../../../infra/observe/admin/admin_test.go) | `TestRegistryExecute`、`TestRegistryRegisterReplacesExistingCommand`、`TestRegistryExecuteRecoversHandlerPanic`、`TestMetadataRegistryRegistersAndListsSortedCommands`、`TestRegistriesRefuseNilReceiversAndUnknownCommands`、`TestAdminRegistriesRefuseNamelessAndHandlerlessCommands`、`TestAdminExecutionWritesCorrelatedAuditWithoutPayload` |
| admin | [schema_ownership_test.go](../../../infra/observe/admin/schema_ownership_test.go) | `TestMetadataOwnership`、`TestSchemaPreservesNilAndEmptyContainers`、`TestSchemaNestedArraysAndStringsHaveIndependentOwnership`、`TestConcurrentMetadataConsumersOnlyMutateTheirCopies` |
| errcode | [errcode_test.go](../../../infra/base/errcode/errcode_test.go) | `TestIntErrorMapsClientCodeAndPreservesCause`、`TestClientErrorFallsBackForPlainError`、`TestRemoteErrorPreservesClientCode`、`TestFrameworkCodesAreExactlyAsAllocated`、`TestEntityNotFoundWrapKeepsCauseAndCode` |
| failurelog | [failurelog_test.go](../../../infra/observe/failurelog/failurelog_test.go) | `TestRedisListAppendRawKeepsNewestEntries`、`TestRedisListListRawSupportsSingleElementRange`、`TestRedisListPurgeReturnsEntryCount`、`TestRedisListCountRawReturnsListLength`、`TestRedisListMetricsIncludeNamespace`、`TestRedisListMetricsRecordAppendErrors`、`TestTrimUsesInPlaceLTrimWithoutDelete`、`TestDeleteRawUsesInPlaceLRemWithoutDelete`、`TestScriptFallbackIsCountedAsDegraded`、`TestRedisListRefusesAnEmptyKeyOnEveryOperation`、`TestLuaAppendCountsTrimmedRecords`、`TestUnknownScriptResultIsReturnedWithoutReplayingTheWrite`、`TestAdapterWithoutLuaStillUsesTheFallback` |
| failurelog | [unknown_result_integration_test.go](../../../infra/observe/failurelog/unknown_result_integration_test.go) | `TestIntegrationLostScriptReplyDoesNotAppendTwice`（`integration` 标签，需要真实 Redis） |
| health | [health_test.go](../../../infra/observe/health/health_test.go) | `TestRegistrySnapshotAggregatesDependencyHealth`、`TestRegistrySnapshotRecoversCheckerPanic`、`TestRegistrySnapshotCountsDegradedAsAvailable`、`TestSnapshotBoundsEveryCheckerByOneDeadline` |
| httpclient | [httpclient_test.go](../../../infra/network/httpclient/httpclient_test.go) | `TestClientPostJSONSendsSignatureHeadersAndDecodesResponse`、`TestClientPostJSONDecodesErrorBodyAndReturnsStatusError`、`TestClientClonePreservesBaseURLAndAddsHeaders`、`TestClientDeadlines`、`TestCloneHeaderIsolation`、`TestStatusErrorClassification`、`TestCloneTimeoutPreservesParentAndCustomClient`、`TestCloneTimeoutConcurrentRequestsKeepParentDeadline`、`TestStatusErrorPreservesReadAndDecodeFailures`、`TestDoJSONOnANilClientFails` |
| httpserver | [httpserver_test.go](../../../infra/network/httpserver/httpserver_test.go) | `TestEngineRoutesGroupsAndJSONHandlersWithRequestID`、`TestReadBodyUsesEngineBodyLimit`、`TestEngineRecoversPanicAsJSON`、`TestNewServerAppliesProductionTimeouts`、`TestJSONRequestBoundary`、`TestJSONEncodeFailureAnswers500InsteadOfAnEmptySuccess`、`TestJSONSuccessKeepsTheEncoderByteShape`、`TestPanicAfterTheResponseStartedAbortsTheConnection`、`TestErrAbortHandlerIsPropagatedNotAnswered`、`TestEarlyHintsDoNotCountAsAStartedResponse`、`TestTrackedWriterKeepsHijackFlushAndResponseController`、`TestPanicAfterHijackWritesNothingMore`、`TestResponseControllerFlushErrorsPassThroughTheTracker`、`TestAcceptsGzipFollowsTheAcceptEncodingQualities`、`TestJSONCompressedReportsAnEncodeFailureUncompressed` |
| httpserver | [cors_test.go](../../../infra/network/httpserver/cors_test.go) | `TestCORSAllowsOnlyListedOriginsThroughTheEngine`、`TestCheckCORSOriginsRefusesWhatABrowserNeverSends`、`TestCheckCORSOriginsAcceptsOnlyWhatTheBrowserSerializes`、`TestBrowserHostRefusesIPv6WithoutBrackets` |
| httpserver | [response_buffering_test.go](../../../infra/network/httpserver/response_buffering_test.go) | `TestJSONDoesNotCopyTheEncodedBodyPerResponse`（只在非 race 构建运行） |
| log | [log_test.go](../../../infra/observe/log/log_test.go) | `TestContextAttrsArePrepended`、`TestRuntimeAttrsAreWrittenBetweenLevelAndMessage`、`TestCallerAttrsIncludeFileLineAndFunction`、`TestELogCallerAttrsIncludeUserFunction`、`TestGoIDKey`、`TestELogKeepsFixedContextBeforeCallAttrs`、`TestELogWithDoesNotMutateBase`、`TestNilELogIsSafe`、`TestFileLogRotatesByTime`、`TestLogsAfterCloseOfAFileOnlySinkReachStderr`、`TestLogsAfterCloseKeepTheConsoleWriter`、`TestRotatingWriterRefusesNonPositiveIntervalsAndWritesAfterClose`、`TestServerTimeUsesSystemClockInsideBusinessContext`、`TestRotationFailureKeepsWritingTheCurrentSlice`、`TestAFailingConsoleDoesNotStopTheFileSink` |
| metrics | [metrics_test.go](../../../infra/observe/metrics/metrics_test.go) | `TestRegistrySnapshot`、`TestPrometheusTextDoesNotDoubleTotalSuffix`、`TestRegistryLimitsMetricSeriesCardinality`、`TestSeriesLimitDropIsVisible`、`TestHistogramObserveQuantileAndExport`、`TestMetricKeyRetainsCanonicalEscapingAndOrder`、`TestDeleteSeriesRemovesEveryKindByLabelAndReturnsTheQuota`、`TestHistogramQuantileNeverExceedsTheSlowestObservation`、`TestHistogramQuantileInTheOverflowIsNotUnderstated`、`TestHistogramQuantileOfIdenticalSamplesIsThatSample`、`TestPrometheusLabelValuesUseTheExpositionEscapes` |
| security | [ratelimit_test.go](../../../infra/base/security/ratelimit_test.go) | `TestRateLimiter`、`TestRateLimiterBoundsKeyCardinality`、`TestRateLimiterAutomaticallyReclaimsIdleKeys`、`TestRateLimiterActivityExtendsIdleLifetime`、`TestRateLimiterRefillsContinuously`、`TestRateLimiterRefusesOversizedRequestsWithoutConsuming`、`TestOversizedDemandHasNoKeySideEffects`、`TestOneOwnerCannotFillTheKeyTableForOthers`、`TestOwnerKeyLimitIsCountedAndReleasedByIdleSweep`、`TestFullTableRejectionDoesNotSweepBeforeTheSweepInterval` |
| security | [session_token_test.go](../../../infra/base/security/session_token_test.go) | `TestSessionTokenRoundTrip`、`TestSessionTokenRefusesEachMalformedOrForgedToken` |
| webroute | [result_encoding_test.go](../../../infra/network/webroute/result_encoding_test.go) | `TestUnencodableRouteResultReachesTheClientAs500`、`TestACompressedRouteNegotiatesGzipWithTheClient` |
| webroute | [route_test.go](../../../infra/network/webroute/route_test.go) | `TestRegistrarRoutesOptionsForCORSPreflight`、`TestDecodeJSONRejectsMalformedBody`、`TestReadRawCopiesRequestData`、`TestReadRawCarriesTheQueryValues`、`TestRegisterModulesStopsOnFirstError`、`TestRegisterModulesRefusesANilModule`、`TestRegistrarRefusesEachInvalidRouteByMessage`、`TestRegisterRejectsMalformedPatternsBeforeInstallation`、`TestRegisterInstallationPanicDoesNotReservePair`、`TestRegisterAcceptsChiPatterns`、`TestWriteResultMapsErrcodeAndHidesInternalErrors`、`TestSuccessStatusTakesOnlyA2xxFromTheResponse`、`TestWriteCompressedResultWithMapperMapsErrorsThroughTheMapper` |

</details>

## 限制

- `Degraded` 的 checker 不会让 `/readyz` 返回 503，进程会继续接流量。需要摘流量的情况要报 `Fail`。
- 审计日志里的 `operator` 和 `source` 是调用方自己声明的，不是认证过的身份。
- 审计日志只记录结果分类，不记录 payload 和错误详情。需要安全细节的业务要自己另外记录。
- `CommandMeta` 的 `ApprovalRequired`、`DryRunSupported`、`Hidden` 只给运维界面看，不会改变 `Registry.Execute` 的行为。需要审批或演练，由宿主自己实现。
- failurelog 的集成测试不设置 Redis 地址时会 SKIP，默认的 `go test` 不覆盖“脚本执行了但回复丢失”这种情况。
- `TestJSONDoesNotCopyTheEncodedBodyPerResponse` 在 `-race` 下不运行，因为 race 模式下 `sync.Pool` 会随机丢弃对象。
