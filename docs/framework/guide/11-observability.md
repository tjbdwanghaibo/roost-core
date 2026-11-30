# 观测、安全与运维

服务变慢或出错时，你要用到三样东西：指标告诉你发生了多少次，日志帮你定位某一次，健康检查决定这个进程还接不接流量。指标和健康检查由 ops 端点对外提供，管理命令也走同一个端点。

要给业务加指标、接健康检查、开管理（GM）命令，或者排查线上问题，读这篇。名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)。实现细节在[实现篇](../impl/11-observability.md)，框架自带的指标列在[指标清单](../OBSERVABILITY.md)。

## 打开 ops 端点

在服务配置里打开 ops：

```yaml
ops:
  enabled: true
  addr: 127.0.0.1:9100
```

进程启动后会在这个地址上提供下面这些端点：

| 端点 | 方法 | 用途 |
| --- | --- | --- |
| `/healthz` | GET | 存活探针。进程活着就返回 200 |
| `/readyz` | GET | 就绪探针。见下面“就绪检查”一节 |
| `/metrics` | GET | Prometheus 文本格式的指标，不鉴权 |
| `/statsz` | GET | 周期统计，需要进程里装配了 statslog |
| `/admin/commands` | GET | 列出已登记的管理命令，需要令牌 |
| `/admin/execute` | POST | 执行一条管理命令，需要令牌 |

ops 端点的请求体上限是 1 MiB。

## 选对工具

指标、健康检查和审计各管一件事，不能互相替代：

- metrics 记录 counter、gauge、duration、histogram 四类数据，用来看趋势和告警。
- health 评估各组件的状态，决定 `/readyz` 的结果。
- 日志和审计记录单次请求、单条命令的经过。

错误计数涨了，不一定要让进程退出。反过来，fence 这类必须立即处理的状态也不能只靠人盯仪表盘发现。

## 就绪检查

就绪位跟着服务生命周期走：服务进入 started 时置为就绪，进入 stopping 时撤掉。

`/readyz` 同时看就绪位和所有健康检查的结果：

| 情况 | HTTP 状态 | 响应体 |
| --- | --- | --- |
| 就绪位为真，所有 checker 为 OK | 200 | `ok: true` |
| 就绪位为真，没有 Fail，但有 checker 为 Degraded | 200 | `ok: true`，`degraded: true`，降级项列在 `degraded_dependencies` |
| 有 checker 为 Fail，或状态值不认识 | 503 | `ok: false` |
| 就绪位为假（启动中、停机中） | 503 | `ok: false` |

**Degraded** 表示还能服务、需要关注，比如容量接近上限、积压告警。**Fail** 表示不能再安全工作。响应体的 `dependencies` 总是列出全部 checker 的结果。

Nest 队列、持久化积压、entitysync 容量和驱动状态的检查由框架的正式装配注册，你不用自己加。

业务要加自己的检查，在 Mod 的 `Provide` 里从 App 注册表取 health 注册表再登记：

```go
h, ok := app.Lookup[*health.Registry](r, app.ModHealth)
if ok {
	h.Register("game.match_queue", health.CheckerFunc(func(ctx context.Context) health.Result {
		return health.Result{Status: health.StatusOK}
	}))
}
```

所有 checker 并发调用，每个默认有 1.5 秒期限（`health.DefaultCheckTimeout`），可以用 `SetCheckTimeout` 调整。到期没返回的 checker 记为 Fail，不会拖住整个 `/readyz`。

依赖缺失、恢复还没完成这类情况，按业务自己的准入规则处理，不要拿 HTTP 能访问当作服务可写。

## 指标

### 给业务代码加指标

直接调 `infra/observe/metrics` 的包级函数。App 创建的注册表就是包级默认注册表（`app.NewRegistry` 里调了 `metrics.SetDefaultRegistry`），ops 的 `/metrics` 导出的也是它，所以不需要另外注册或接线。

```go
import "github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"

// 计数：点号分层、_total 结尾；label 只放有界枚举（结果、原因），不放玩家 ID。
metrics.IncCounter("game.shop.buy_total", metrics.Labels{"result": "ok"}, 1)
// 需要 P99 等分位数的时延用 histogram；只要次数与总耗时用 ObserveDuration。
started := time.Now()
// ... 业务 ...
metrics.ObserveHistogram("game.shop.buy_latency", metrics.Labels{"result": "ok"}, time.Since(started))
// 当前值（在线人数、队列长度）用 gauge。
metrics.SetGauge("game.room.open", nil, int64(openRooms))
```

命名规则、四类指标的区别和 series 上限见[指标清单](../OBSERVABILITY.md)里的“命名规范”一节。框架自带的指标名、这份清单和总览仪表盘 `observability/grafana-roost-overview.json` 由根包的测试保持一致，新增或改名框架指标时要一起改。

### 选指标类型

| 类型 | 含义 | 用法 |
| --- | --- | --- |
| counter | 累计数 | 次数、条数 |
| gauge | 当前值 | 在线人数、队列长度 |
| duration | 次数和总耗时 | 只看平均耗时 |
| histogram | 分桶分布 | 要 P99 这类分位数 |

P99 只能从 histogram 算。duration 只有累加值，算不出分位数。

### 控制 label 基数

label 的取值必须有界。`playerID`、`requestID` 这类无限取值的字段不能做 label。

每个指标的 series 数有上限，默认 2048，可以用配置键 `metrics.max_series_per_metric` 调整，写 0 取默认值。

### 报告数字

报告压测或线上数据时，统计窗口、拒绝数、全量最大值和成功样本的吞吐要分开写。

## 日志与失败记录

结构化日志会带上请求和实体的上下文。换到别的 goroutine 时，上下文要显式传过去，不会自动复制。审计按系统时间排序。

failurelog 把失败记录写进 Redis 列表。它有条数上限，`Config.MaxEntries` 不写时是 10000，超出的旧记录会被裁掉。裁剪和写入结果都有指标，`failurelog_trim_total` 和 `failurelog_append_total`。要长期保留，由部署方把记录归档到外部平台。

## 管理与安全

### 开启管理命令

管理命令经 ops 的 `/admin/*` 端点执行，相关配置如下：

| 配置键 | 默认值 | 说明 |
| --- | --- | --- |
| `ops.enabled` | `false` | 打开 ops 端点 |
| `ops.addr` | `127.0.0.1:9100` | 监听地址 |
| `ops.allow_public_addr` | `false` | 生产环境允许 `ops.addr` 不是回环地址。端点放在鉴权代理之后才写 `true` |
| `ops.admin_enabled` | `false` | 打开 `/admin` 命令，打开时必须写 `ops.admin_token` |
| `ops.admin_token` | 空 | `/admin` 的令牌，敏感值 |
| `ops.allow_dev_token` | `false` | 非生产环境允许用 `dev-` 开头的令牌 |
| `ops.admin_timeout` | `10s` | `/admin/execute` 交给命令的期限 |

启动时会检查：

- 打开了 `ops.admin_enabled` 却没写令牌，启动失败。
- 打开了 `ops.admin_enabled`，令牌又以 `dev-` 开头：生产环境启动失败；其他环境要写 `ops.allow_dev_token: true` 才能启动。
- 生产环境打开了 ops，`ops.addr` 不是回环地址，又没写 `ops.allow_public_addr: true`，启动失败。只写端口或主机为空都算绑所有网卡。

### 调用命令

令牌放在 `Authorization: Bearer <token>` 或 `X-Admin-Token: <token>` 头里。不带 `Bearer ` 前缀的 `Authorization` 头不算数。

```bash
curl -X POST http://127.0.0.1:9100/admin/execute \
  -H "Authorization: Bearer $OPS_ADMIN_TOKEN" \
  -d '{"name":"configdata.status"}'
```

请求体是一条命令，字段有 `name`、`payload`、`trace_id`、`operator`、`source`、`created_at`。没写 `trace_id` 时服务会生成一个，没写 `source` 时填 `ops:<服务类型>:<sid>`。

每次执行的开始和结束都会写审计日志，记录命令名、`trace_id`、`operator`、`source`、结果分类和耗时，不记 payload 和令牌。`operator` 和 `source` 是调用方自己填的，不是认证过的身份。令牌不对或服务正在停机而拒绝的请求也会写日志，并计入 `admin.http_refused.total`（`reason` 为 `unauthorized` 或 `stopping`）。

| 结果 | HTTP 状态 |
| --- | --- |
| 执行成功 | 200 |
| 请求体不是合法 JSON，或命令参数不合法（handler 返回的错误包着 `admin.ErrCommandInvalid`） | 400 |
| 令牌不对 | 401 |
| 没打开 admin，或命令不存在 | 404 |
| 请求体超过 1 MiB | 413 |
| 命令执行出错或 panic | 500 |
| 服务正在停机，命令没有执行 | 503 |
| 超过 `ops.admin_timeout` | 504 |

### 登记业务命令

业务命令登记到 App 的 admin 注册表。和健康检查一样，在 Mod 的 `Provide` 里取注册表再登记：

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

同名命令再登记会覆盖旧的。命令要配合 `ctx`，到 `ops.admin_timeout` 时及时返回。

### 安全分工

认证、参数限长、审计、调用超时和危险操作授权要一起配置，缺一项都不完整。

令牌和 HMAC 只证明调用方持有相应凭据。调用方能不能动某个业务对象，仍由服务自己检查。

默认的开发凭据不能用于生产。密钥不要写进日志、文档或 Git。

## 接外部 HTTP

`infra/network/httpclient` 和 `infra/network/httpserver` 是接外部 HTTP 服务的基础包。框架里并非所有链路都默认用它们。

TLS、代理、网络策略、限流和取消传播由接入方负责。

## 限制

- `/healthz` 返回 200 只说明进程活着，`/readyz` 返回 200 也不代表所有业务都成功了。业务能否写入要看业务自己的准入规则。
- Degraded 仍算就绪，`/readyz` 照样返回 200。要对降级告警，读响应体的 `degraded` 和 `degraded_dependencies`。需要摘流量的情况，checker 要报 Fail。
- `/metrics` 不鉴权。生产环境把 ops 端点绑在回环地址，或者放在鉴权代理之后。
- 框架只提供 `/metrics` 端点，不会替你接到某个监控平台。`syncstream` 和 `skillsync` 的 `ExportMetrics` 要宿主显式调用，不会随 App 自动注册。
- 包级的 `health.Register` 和 `admin.Register` 写的是包级默认注册表，不是 App 的注册表。登记在那里的检查和命令不会出现在 `/readyz` 和 ops 的 `/admin` 里，要用 `app.Lookup` 取 App 的注册表。
- failurelog 有条数上限，旧记录会被裁掉。要长期保留，自己归档到外部平台。
- admin 不是人工审批系统。`admin.CommandMeta` 里的 `ApprovalRequired`、`DryRunSupported`、`Hidden` 只是给运维界面看的描述，执行时不起作用，要落实就在宿主里自己做。
- 命令超过 `ops.admin_timeout` 返回 504 时，命令可能已经做了一部分。不理会 ctx 的命令停不下来，客户端可能只看到传输错误，结果同样未知。先按 `trace_id` 核对结果，再决定要不要重试。
