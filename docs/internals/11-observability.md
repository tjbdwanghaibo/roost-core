# 11 观测、安全与运维

本篇覆盖指标、健康检查、日志、失败记录、运维命令与探针服务（`infra/observe/*`），限流/签名/会话令牌与错误码（`infra/base/security`、`errcode`），以及 HTTP 服务端、路由桥接与客户端（`infra/network/httpserver`、`webroute`、`httpclient`）。业务接入与指标参考见 [观测接入指南](../operations/observability-guide.md) 和 [指标清单](../operations/observability.md)。

## 1. 内部架构与边界划分

```mermaid
flowchart LR
  subgraph Observe["观测与运维 (infra/observe/*)"]
    Metrics["metrics.Registry\n序列基数上限 + 固定桶直方图"] --> Ops["ops.Server\n/metrics · /readyz · /healthz · /admin"]
    Health["health.Registry\n并发 Checker + 1.5s 超时"] --> Ops
    Admin["admin.Registry\n命令执行 + 脱敏审计日志"] --> Ops
    Log["log / ELog\n帧号注入 + 按时轮转"]
    FailLog["failurelog.RedisList\nLua 原子追加 + 未知结果不重放"]
  end

  subgraph Edge["安全、错误码与 HTTP 边界"]
    Sec["security\n令牌桶限流 · SessionToken · 载荷签名"]
    Err["errcode\n1-999 框架错误段 + 内部错误隐匿"]
    HTTP["httpserver.Engine + webroute.Registrar\nCORS 严格校验 · gzip 协商 · Panic 隔离"] --> Err
    Client["httpclient.Client\n签名头 · 独立克隆超时 · StatusError"] --> Sec
  end

  App["App 生命周期就绪位 & ModLogFrame"] --> Ops
  App --> Log
```

## 2. 关键设计不变量与核心契约

### 健康检查与 `/readyz` 摘流规则

- **三态语义**：checker 返回 `ok`、`degraded` 或 `fail`。`Degraded` 视为**可用**（仅将快照 `Degraded=true` 并在响应体 `degraded_dependencies` 中列出，**不会**让 `/readyz` 返回 503）；只有存在 `Fail`（含未知状态、panic 恢复或超时）或 App 生命周期就绪位为假时，`/readyz` 才返回 503 摘流。
- **有界并发检查**：每个 checker 受统一超时（`DefaultCheckTimeout = 1.5s`，可由 `Registry.SetCheckTimeout` 调整）约束，超时直接记为 `Fail`，绝不拖垮整个健康快照。

### 指标基数门禁与单一真相源

- **序列基数硬上限与直方图分位数**：[metrics.go](../../infra/observe/metrics/metrics.go) 限制总序列数防止标签爆炸（超限丢弃显式计数，`DeleteSeries` 归还配额）；分位数严格基于直方图固定桶估算，禁止用累计总量与次数反推。
- **指标名多处同步门禁**：根包 `metric_names_gate_test.go` 从源码静态提取全部注册指标名与标签键，并与 [指标清单](../operations/observability.md)、`observability/grafana-roost-overview.json` 及 demo 仪表盘模板比对；新增或改名任何指标必须同步更新这些文件。

### 日志、帧号与脱敏审计

- **日志 `frame` 字段三级回落**：在 Nest 请求中取 `fctx` 携带的帧号 → 请求外通过 `ModLogFrame` 注入的 `*app.LogFrame` 取运行中 Nest Ticker 帧号 → 无 Nest 进程时为 `0`。日志时间戳 `server_time` 在业务上下文内仍取系统时钟，不随业务时钟偏移污染排障时间线。
- **文件轮转与回落**：[rotation.go](../../infra/observe/log/rotation.go) 轮转失败时继续写入当前分片不丢日志；仅文件输出在关闭后回落 `stderr`，控制台输出失败不阻塞文件 sink。
- **Admin 审计与审批边界**：[admin.go](../../infra/observe/admin/admin.go) 的 `Registry.Execute` 只做执行、panic 恢复与审计记录（记命令名、`trace_id`、`operator`、`source`、结果分类、耗时，**严禁记录 payload、错误详情与令牌**）；`operator`/`source` 为调用方自报，`CommandMeta` 中的 `ApprovalRequired`/`DryRunSupported`/`Hidden` 仅给运维界面展示，不改变执行语义。

### 失败日志、安全与 HTTP 边界

- **`failurelog` 结果未知不重放**：[failurelog.go](../../infra/observe/failurelog/failurelog.go) 优先用 Lua 原子追加并原地裁剪（`LTRIM`/`LREM` 绝不删重建键）；Lua 脚本回复丢失进入“结果未知”时直接向上返回错误，**绝不重试追加**以免重复写入；退化到无 Lua 适配器时显式计降级指标。
- **限流器防内存打爆**：[ratelimit.go](../../infra/base/security/ratelimit.go) 连续补充令牌，超额请求直接拒绝且不消费配额、不创建新键；限制总键数与单 owner 键数，周期性回收空闲键（满表拒绝在回收间隔内不触发高频扫描）。
- **错误码与 HTTP 响应完整性**：[errcode.go](../../infra/base/errcode/errcode.go) 独占 `1–999` 框架错误码段（与 `codegen/internal/roost/manifest.go` 中的 `frameworkErrcodeLast` 保持同步）；[webroute/route.go](../../infra/network/webroute/route.go) 向客户端隐藏内部错误原文，仅透传映射后的客户端错误码。
- **HTTP 服务端边界**：[httpserver/server.go](../../infra/network/httpserver/server.go) 统一施加生产超时与请求体上限；JSON 编码失败在未写头前返回 500（绝不返回 200 空体），响应开始后发生 panic 直接中止连接（`http.ErrAbortHandler` 透传不二次应答），`Early Hints` 不算已开始响应；`CORS` 仅接受浏览器合法序列化的 Origin，拒绝裸 IPv6 或非法格式。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **指标与运维服务** | [infra/observe/metrics/metrics.go](../../infra/observe/metrics/metrics.go)、[prometheus.go](../../infra/observe/metrics/prometheus.go)、[infra/observe/ops/server.go](../../infra/observe/ops/server.go) | 指标注册/基数上限/直方图分位数、Prometheus 文本导出、`/readyz` 与运维 HTTP 服务 |
| **健康、日志与审计** | [infra/observe/health/health.go](../../infra/observe/health/health.go)、[infra/observe/log/log.go](../../infra/observe/log/log.go)、[elog.go](../../infra/observe/log/elog.go)、[rotation.go](../../infra/observe/log/rotation.go)、[infra/observe/admin/admin.go](../../infra/observe/admin/admin.go) | 依赖健康并发快照、结构化日志/帧号/轮转、Admin 命令注册与脱敏审计 |
| **失败日志与安全** | [infra/observe/failurelog/failurelog.go](../../infra/observe/failurelog/failurelog.go)、[infra/base/security/ratelimit.go](../../infra/base/security/ratelimit.go)、[session_token.go](../../infra/base/security/session_token.go)、[payload_signature.go](../../infra/base/security/payload_signature.go)、[infra/base/errcode/errcode.go](../../infra/base/errcode/errcode.go) | Redis 失败队列 Lua 追加、限流桶与空闲回收、会话令牌/载荷签名、错误码段映射 |
| **HTTP 服务端与客户端** | [infra/network/httpserver/server.go](../../infra/network/httpserver/server.go)、[cors.go](../../infra/network/httpserver/cors.go)、[infra/network/webroute/route.go](../../infra/network/webroute/route.go)、[infra/network/httpclient/client.go](../../infra/network/httpclient/client.go) | 路由组/panic 隔离/gzip/CORS 校验、代码生成路由运行时注册与解码、签名 JSON 客户端 |

## 4. 验证与回归测试入口

```bash
# 全量单测 + 竞态检测（覆盖观测、安全、错误码与 HTTP 栈）
GOWORK=off go test -race -count=1 ./infra/observe/... ./infra/base/security ./infra/base/errcode \
  ./infra/network/httpclient ./infra/network/httpserver ./infra/network/webroute

# 指标名与仪表盘一致性的根包门禁（新增/改名指标必跑）
GOWORK=off go test -count=1 -run 'TestObservabilityDocNamesExistingMetrics|TestDashboardsQueryExistingMetricsAndLabels|TestDemoObservabilityReadmeNamesExistingMetrics' .

# 响应零拷贝基准单测（-race 下因 sync.Pool 随机丢弃对象会自动跳过，需单独无 race 跑）
GOWORK=off go test -count=1 -run TestJSONDoesNotCopyTheEncodedBodyPerResponse ./infra/network/httpserver

# 真实 Redis 集成测试：验证 Lua 脚本回复丢失不重复追加（需真实 Redis 实例）
ROOST_REDIS_TEST_ADDR=127.0.0.1:6379 GOWORK=off go test -tags integration -count=1 \
  -run TestIntegrationLostScriptReplyDoesNotAppendTwice ./infra/observe/failurelog
```
