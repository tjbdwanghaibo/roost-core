# 观测、安全与运维操作手册

Roost 服务的指标、健康探针与管理命令统一由 `ops` HTTP 端点暴露。本文按运维操作手册（Runbook）组织，涵盖上线前检查、观测与管理命令接入、故障应急与回滚、以及常见问题排查。

相关参考：[指标清单与告警基线](observability.md)、[可观测性实现](../internals/11-observability.md)、[入门与术语](../getting-started/quickstart.md)。

## 1. 上线前准备

生产部署前逐项确认以下配置与网络前提：

1. **隔离监听地址**：`/metrics`、`/healthz`、`/readyz` 与 `/statsz` 不鉴权。生产环境将 `ops.addr` 绑定到回环地址（默认 `127.0.0.1:9100`）；若必须跨机采集，将端点放在鉴权代理或内网隔离策略后，并显式设置 `ops.allow_public_addr: true`。
2. **禁止开发凭据**：开启 `ops.admin_enabled: true` 时必须配置非空强随机 `ops.admin_token`，严禁使用 `dev-` 前缀令牌（生产环境启动会直接拒绝；非生产环境须显式设 `ops.allow_dev_token: true`）。凭据不得写入 Git、文档或日志。
3. **区分三类信号职责**：
   - **指标（metrics）**：观察吞吐、延迟趋势并触发告警，不直接驱动进程摘流。
   - **健康检查（health）**：控制 `/readyz` 状态码与降级上报，决定负载均衡是否转发流量。
   - **日志与审计（log / failurelog）**：还原单次请求与单条管理命令的完整经过。
4. **规划告警与归档**：
   - 接入 Prometheus 抓取 `/metrics` 并导入总览面板（见[指标清单](observability.md#grafana-总览面板)）。
   - 若使用 `failurelog`（写入 Redis 列表），规划外部归档链路，避免达到默认 `Config.MaxEntries = 10000` 后旧记录被自动裁剪。

### ops 配置键参考

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `ops.enabled` | `false` | 启用 ops HTTP 服务 |
| `ops.addr` | `127.0.0.1:9100` | 监听地址；只写端口或主机为空视为绑定全部网卡 |
| `ops.allow_public_addr` | `false` | 生产环境允许 `ops.addr` 为非回环地址（放在鉴权代理之后时开启） |
| `ops.admin_enabled` | `false` | 开启 `/admin/*` 管理命令端点；开启时必填 `ops.admin_token` |
| `ops.admin_token` | 空 | `/admin/*` 鉴权令牌（敏感值） |
| `ops.allow_dev_token` | `false` | 允许非生产环境使用 `dev-` 前缀令牌 |
| `ops.admin_timeout` | `10s` | `/admin/execute` 传入命令 `ctx` 的超时期限 |
| `metrics.max_series_per_metric` | `2048` | 单指标允许的最大时间序列数（填 `0` 取默认值） |

启动门禁会在配置不合规范时直接拒绝启动：开启 `ops.admin_enabled` 但令牌为空、生产环境令牌以 `dev-` 开头、或生产环境绑定非回环地址且未设 `ops.allow_public_addr: true`。

## 2. 执行步骤

### 2.1 开启并验证 ops 端点

在服务配置中启用 ops：

```yaml
ops:
  enabled: true
  addr: 127.0.0.1:9100
```

进程启动后可验证以下端点（请求体上限均为 1 MiB）：

| 端点 | 方法 | 鉴权 | 用途 |
| --- | --- | --- | --- |
| `/healthz` | GET | 无 | 存活探针，HTTP 可应答即返回 200 |
| `/readyz` | GET | 无 | 就绪探针，汇总就绪位与全部健康 checker |
| `/metrics` | GET | 无 | Prometheus 文本格式指标 |
| `/statsz` | GET | 无 | 周期运行时与实体统计（需装配 `statslog` Mod） |
| `/admin/commands` | GET | 令牌 | 列出已注册的管理命令 |
| `/admin/execute` | POST | 令牌 | 执行单条管理命令 |

### 2.2 接入健康检查与就绪探针

服务进入 `started` 时置就绪位为真，进入 `stopping` 时撤掉。Nest 队列、持久化积压、EntitySync 容量和存储驱动检查已由框架自动注册。

`/readyz` 判定规则：

| 就绪位与 checker 状态 | HTTP 状态 | 响应体关键字段 |
| --- | --- | --- |
| 就绪且全部 checker 为 `OK` | 200 | `ok: true` |
| 就绪、无 `Fail`、存在 `Degraded` | 200 | `ok: true`，`degraded: true`，降级项列于 `degraded_dependencies` |
| 任一 checker 为 `Fail` 或返回未知状态 | 503 | `ok: false` |
| 就绪位为假（启动中或停机中） | 503 | `ok: false` |

响应体的 `dependencies` 始终包含所有 checker 详情。所有 checker 并发执行，单项默认 1.5s 超时（`health.DefaultCheckTimeout`，可通过 `SetCheckTimeout` 调整），超时记为 `Fail` 而不阻塞整体探针。

为业务新增 checker 时，**必须**在 Mod 的 `Provide` 中通过 `app.Lookup` 获取 App 实例的注册表（调用包级 `health.Register` 不会出现在 ops `/readyz` 中）：

```go
h, ok := app.Lookup[*health.Registry](r, app.ModHealth)
if ok {
	h.Register("game.match_queue", health.CheckerFunc(func(ctx context.Context) health.Result {
		return health.Result{Status: health.StatusOK}
	}))
}
```

### 2.3 为业务代码埋点指标

App 初始化时会将默认指标注册表绑定到 `/metrics`（`app.NewRegistry` 调用 `metrics.SetDefaultRegistry`），业务代码直接调用 `infra/observe/metrics` 包级函数即可，无需重复接线：

```go
import "github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"

// Counter：点号分层、_total 结尾；label 仅使用有界枚举（result/reason），禁止放玩家 ID 或请求 ID。
metrics.IncCounter("game.shop.buy_total", metrics.Labels{"result": "ok"}, 1)

// Histogram：需要计算 P95/P99 分位数的耗时；只需次数与平均耗时时用 ObserveDuration。
started := time.Now()
// ... 业务处理 ...
metrics.ObserveHistogram("game.shop.buy_latency", metrics.Labels{"result": "ok"}, time.Since(started))

// Gauge：当前瞬时水位（在线人数、房间数、队列长度）。
metrics.SetGauge("game.room.open", nil, int64(openRooms))
```

指标选型速查：

| 类型 | 适用场景 | 备注 |
| --- | --- | --- |
| Counter | 累计数（次数、条数、字节数） | 配合 `rate()` 计算速率 |
| Gauge | 当前水位（在线数、队列长度） | 禁止直接 `rate()` |
| Duration | 仅看次数与平均耗时 | 无分桶，不能算 P99 |
| Histogram | 需要 P95/P99 等分位数 | 导出累积 `_bucket{le}`，支持 `histogram_quantile()` |

说明：
- 命名规则、框架指标全表与总览仪表盘约束见[指标清单](observability.md)；修改框架指标名需同步更新清单与 `observability/grafana-roost-overview.json`。
- `syncstream` 与 `skillsync` 的 `ExportMetrics` 不会随 App 自动注册，需宿主显式调用。
- 报告压测或线上指标时，应把统计窗口、拒绝数、全量最大值与成功样本吞吐分开列明。

### 2.4 注册与执行管理（GM）命令

管理命令必须注册到 App 的 `app.ModAdmin` 注册表（包级 `admin.Register` 不会接入 ops `/admin/*`）。同名重复注册会覆盖旧定义；handler 必须响应 `ctx.Done()`，在达到 `ops.admin_timeout` 时及时退出：

```go
cmds, ok := app.Lookup[*admin.Registry](r, app.ModAdmin)
if ok {
	err := cmds.Register(admin.CommandDef{
		Name:        "game.match_queue.status",
		Description: "查看匹配队列",
		Handler: func(ctx context.Context, cmd admin.Command) (admin.Result, error) {
			return admin.Result{OK: true, Data: map[string]any{"waiting": 0}}, nil
		},
	})
	if err != nil {
		return err
	}
}
```

调用命令时通过 `Authorization: Bearer <token>`（必须带 `Bearer ` 前缀）或 `X-Admin-Token: <token>` 传递令牌：

```bash
curl -X POST http://127.0.0.1:9100/admin/execute \
  -H "Authorization: Bearer $OPS_ADMIN_TOKEN" \
  -d '{"name":"configdata.status","operator":"alice","source":"runbook"}'
```

请求体支持 `name`、`payload`、`trace_id`、`operator`、`source`、`created_at`。未填 `trace_id` 时自动生成，未填 `source` 时填 `ops:<服务类型>:<sid>`。每次执行在开始和结束各记录一条审计日志（含命令名、`trace_id`、`operator`、`source`、结果分类与耗时，不记录 `payload` 与令牌）；令牌错误或停机拒绝同样记日志并累加 `admin.http_refused.total{reason}`（`unauthorized` / `stopping`）。

HTTP 状态码与结果对应关系：

| HTTP 状态 | 触发条件 |
| --- | --- |
| 200 | 命令执行成功 |
| 400 | JSON 非法，或 handler 返回包裹 `admin.ErrCommandInvalid` 的参数错误 |
| 401 | 令牌校验失败 |
| 404 | 未开启 admin，或命令名未注册 |
| 413 | 请求体超过 1 MiB |
| 500 | 命令返回内部错误或 panic |
| 503 | 服务进入停机阶段，命令未执行 |
| 504 | 超过 `ops.admin_timeout`，结果未知 |

### 2.5 日志、失败记录与外部 HTTP

- **结构化日志**：自动附带请求与实体上下文；跨 goroutine 切换时需显式传递上下文，不会自动继承。审计日志按系统时间排序。
- **failurelog**：写入 Redis 有界列表，关注 `failurelog_append_total` 与 `failurelog_trim_total` 监控写入失败与裁剪频率。
- **外部 HTTP 接入**：`infra/network/httpclient` 与 `infra/network/httpserver` 为基础包，框架并非所有链路都默认使用；TLS、代理、网络策略、限流与取消传播由业务接入方配置。
- **安全边界**：令牌、HMAC 仅校验调用方凭据，业务对象级权限由服务 handler 自行校验；`admin.CommandMeta` 的 `ApprovalRequired`、`DryRunSupported`、`Hidden` 仅供运维界面展示，执行期不自动拦审批。

## 3. 应急与回滚预案

| 异常场景 | 判定信号 | 处置与止损步骤 |
| --- | --- | --- |
| 节点持续 `Degraded` | `/readyz` 返回 200 但响应体 `degraded: true` | 负载均衡不会自动摘流。查看 `degraded_dependencies[].name` 定位具体组件（如单实例锁续期未知、投影积压、同步容量超 80%），结合对应指标扩容或限流；若需强制摘流，让 checker 上报 `Fail` 或优雅停机 |
| 管理命令返回 504 或连接中断 | `/admin/execute` 返回 504 或客户端看到传输错误 | **禁止盲目重试**。命令可能已部分执行，若 handler 未响应 `ctx` 甚至仍在后台运行。先按 `trace_id` 查询审计日志与目标业务状态核对结果，确认未生效后再决定是否重发 |
| 指标基数打满 | `obs.series.dropped{metric}` > 0 | 新增 label 组合已静默丢弃。立即按 `metric` 名排查是否混入了玩家 ID、请求 ID 等高基数标签并修复发布；若是合法枚举扩容，临时调大 `metrics.max_series_per_metric` 并重启恢复采集 |
| 误配配置或热更异常 | `configdata.reload.total{result="failed"}` 或业务异常 | 若新配置已加载生效，立即通过 `/admin/execute` 执行 `configdata.rollback` 回退至上一快照版本，并核查 `configdata.version` |
| 管理令牌疑似泄露 | 审计日志出现异常 `operator`/`source` 或 401 激增 | 立即在接入层或防火墙收紧 ops 端口来源，轮换 `ops.admin_token` 并滚动重启服务；若为非核心操作可先置 `ops.admin_enabled: false` 关闭入口 |

## 4. 常见问题与排查

| 现象 | 常见原因 | 处理方式 |
| --- | --- | --- |
| 自定义 health checker 或 admin 命令在 `/readyz` / `/admin/commands` 中看不到 | 误调了包级 `health.Register` 或 `admin.Register` | 改为在 Mod `Provide` 中通过 `app.Lookup` 获取 `app.ModHealth` / `app.ModAdmin` 后注册 |
| `/readyz` 返回 200，但业务写请求仍报错 | `/readyz` 仅代表进程就绪且无 `Fail` checker，不保证业务准入或恢复已完成 | 核查业务自身准入条件、单实体 fence 状态及 DataEngine 投影积压，不要把 HTTP 200 等同于业务可写 |
| 审计日志里的 `operator` 与实际操作人不一致 | `operator` 与 `source` 由调用方在请求体自报，未经服务端身份认证 | 在 ops 前置鉴权代理层记录真实操作人身份并透传/校验，或结合 `trace_id` 与代理访问日志关联 |
| `metrics` 导出中看不到 `syncstream` / `skillsync` 指标 | 二者不随 App 自动注册 | 在宿主初始化逻辑中显式调用对应的 `ExportMetrics` |
| 启动直接失败并报 `ops.addr` 或 `ops.admin_token` 错误 | 触发了生产门禁（绑定非回环地址或使用了 `dev-` 令牌） | 改为回环地址（或放到鉴权代理后配置 `ops.allow_public_addr: true`），替换正式随机令牌 |
