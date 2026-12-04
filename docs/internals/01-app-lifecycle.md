# 01 App 与生命周期

`App` 编排游戏服进程的启动、依赖排序、外部输入排空、停机预算分配、单实例租约和 fail-stop。接入说明见 [App 与生命周期使用指南](../core/app-lifecycle.md)。

## 1. 内部架构与启停状态机

启动与停机由四层协作完成：`framework/app` 驱动进程主状态机，`infra/base/lifecycle` 管理生命周期事件与 `ManagerGroup`，`framework/manager` 负责进程内后台 Manager 的拓扑启停，`internal/stopcontract` 提供可停机组件的契约校验骨架。

```mermaid
stateDiagram-v2
  [*] --> LoadConfig: 读配置并全量 Schema 校验
  LoadConfig --> AcquireSingleton: 启用 singleton 时等待并占锁
  AcquireSingleton --> RegisterService: 登记 app.ModService（未 Init）
  RegisterService --> StartSharedMods: 共享 Mod 拓扑排序\nInit → Provide → Start
  StartSharedMods --> StartServiceMods: 服务专属 Mod 拓扑排序\nInit → Provide → Start\n（Nest Mod 调用 NestHandlerInstaller）
  StartServiceMods --> ServiceInit: Service.Init → 发布 service.started
  ServiceInit --> Serving: Service.Serve 运行中

  Serving --> Stopping: 退出信号 / Serve 返回 / RuntimeFailure
  Stopping --> CloseIngress: 1. 发布 service.stopping\n2. 并发 CloseIngress 排空外部输入
  CloseIngress --> ServiceShutdown: 3. 等 Serve 与 Service.Shutdown
  ServiceShutdown --> StopMods: 4. 逆序停专属 Mod → 逆序停共享 Mod\n（按 ModStopBudgetProvider 切预算）
  StopMods --> ReleaseLock: 5. 发布 service.stopped → 释放单实例锁
  ReleaseLock --> [*]

  CloseIngress --> AbortDirty: 任一步超时/未排空\n保留依赖与单实例锁直接返回
  ServiceShutdown --> AbortDirty
  StopMods --> AbortDirty
```

## 2. 关键设计不变量与并发约束

### Mod 注册、拓扑排序与服务前置登记

- **重名零容忍**：共享 Mod 与服务专属 Mod 之间也不允许同名，启动前即拒绝。`DependsOn` 必须声明 **Mod 名称**，而非 Registry 里的 capability 名；可选依赖仅在目标 Mod 存在时生效，且同样参与环检测。
- **`app.ModService` 前置可见**：App 在任何 Mod `Init` 之前先把本次运行的 `Service` 登记到 Registry 的 `app.ModService`（未知服务类型不登记并启动失败），阶段顺序不变（仍是 Mod Init → Provide → Start → `Service.Init`）。
- **唯一同步钩子**：目前 `wiring/nest` 在 Nest 引擎 `Start` 前同步调用可选的 `NestHandlerInstaller.InstallNestHandlers(corenest.HandlerRegistrar)`，注册实例级 handler。该钩子同步执行且不得阻塞；实例表在引擎 `Start` 后封闭。

### 停机顺序、预算切分与“不完整即保锁”

正常停机严格按 5 步在 `shutdown.total_timeout` 总预算内推进，每一步都有明确的失败收尾语义：

| 停机阶段 | 入口函数 | 超时或失败时的行为 |
| --- | --- | --- |
| 1. 停机通知 | `emitStopLifecycle(service.stopping)` | 返回错误，按不完整停机保留依赖与锁 |
| 2. 排空外部输入 | `closeIngress`（并发调全部 `CloseIngress`） | 任一输入返回 `app.ErrDrainIncomplete`、ctx 错误、发生 panic 或预算到期未返回即判定不完整，不调 `Service.Shutdown`、不停 Mod、不放锁；普通错误仅汇总不阻断 |
| 3. 服务收尾 | `awaitServeAndShutdown` | 超时即直接返回，保留依赖与锁 |
| 4. 逆序停 Mod | `stopModsReverseBefore` + `modStopBudget` | 先逆序停专属 Mod、再逆序停共享 Mod；若任一 Mod 停机未完成，后续依赖和锁保持不动 |
| 5. 完结与放锁 | `emitStopLifecycle(service.stopped)` → `finishSingleton` | 仅在全部 Mod 完整停完后释放单实例锁 |

- **停机预算分配**：`modStopBudget`（[app.go](../../framework/app/app.go)）为实现 `ModStopBudgetProvider` 的 Mod 保留声明预算；停服务专属 Mod 时会先把后续共享 Mod（如 DataEngine 排空 WAL/投影）的声明预算留出来，避免前排 Mod 吃光总预算。
- **不完整即保锁**：任何一步未在预算内结束时，旧 goroutine 仍可能使用底层连接或写入存储；提前释放单实例锁会导致新实例拉起并发双写。单实例锁只能等到 TTL 自然过期后再由新实例接管。

### 外部输入（`IngressCloser` / `AddIngress`）

外部输入指能主动把外部请求送入本进程的入口（总线 RPC/消息、JetStream 消费者、运维命令等）。拥有输入的 Mod/Service 实现 `IngressCloser`；运行期动态建立的输入（如 `Service.Init` 中启动的消费者）经 `app.AddIngress` 登记，不要拖到各 Mod 的 `Stop` 里各自关闭。

| 约束 | 必须守住的行为 |
| --- | --- |
| **幂等** | 启动被打断时 App 会调用两次 `CloseIngress`，二次调用必须安全 |
| **只停接收** | 关闭准入后拒绝新请求并答复可重试（RPC 回 `errcode.CodeRetryable` 或 no responders；流消费者留给 broker） |
| **等在途处理** | 在传入 `ctx` 预算内等待已接纳处理完成 |
| **ctx 取消可续等** | `ctx` 到期时返回 ctx 错误；用新 `ctx` 再次调用能继续等待同一次排空 |
| **排空未知显式标错** | 无法确认排空完成的其他失败必须返回包装 `app.ErrDrainIncomplete` 的错误（推荐 `errors.Join` 保留具体原因），不要伪造 ctx 超时或依赖主动 panic；仅用于入口关闭，不改变其他 `Stop`/`Shutdown` 错误分类 |
| **不碰出向能力** | 出向调用与自身底层资源留给后续 Mod `Stop` 释放 |

- 停机进入第 2 步后，新调用 `AddIngress` 直接返回错误，调用方需自行撤销刚建立的输入。
- 若玩家 TCP/网关/实体定时器等输入通过 Mod 依赖顺序已保证最先停止，则不必重复实现 `IngressCloser`。
- 不经 `App` 直接驱动 Mod / Service 的工具或测试，调用 `app.CloseRegisteredIngress(ctx, r)` 并发关闭全部经 `AddIngress` 登记的输入并在之后拒绝新的 `AddIngress`；未完成排空时返回的错误可通过 `errors.Is(err, app.ErrDrainIncomplete)` 识别，同时保留原始 ctx 错误与具体失败原因。

### 启动中断、失败与 fail-stop

启动收尾与正常停机走同一顺序（关输入 → `Service.Shutdown` → 逆序停已 Provide 的 Mod → 放锁），但因尚未发布过 `service.started`，**不发布** `service.stopping` / `service.stopped`：

| 异常情况 | 收尾函数 | 处理边界 |
| --- | --- | --- |
| 收到退出信号 | `stopInterruptedStartup` | 关输入 → 在停机预算内等当前 `startupStep` 返回 → 二次关输入 → Shutdown → 停已 Provide Mod → 放锁 |
| `startup.timeout` 到期 | `stopInterruptedStartup` | Mod Init/Provide/Start 与 `Service.Init` 不收 ctx 无法强杀；关输入后不再等待卡住步骤，**保留依赖与单实例锁返回** |
| 步骤报错或 fail-stop | `cleanupAfterStartupFailure` | 关输入 → 若 `Service.Init` 已返回则调 Shutdown → 停已 Provide Mod → 放锁 |

- **统一 fail-stop**：失去单实例锁、持久化结果无法判定或 Saga 流满，均经 `RuntimeFailure` 触发优雅停机（运行中）或启动清理（启动检查点）。
- **业务时钟高水位**：`business_clock` / `business_time` 允许向前偏移或不变，拒绝回拨启动；偏移绝不影响单实例锁的物理租约计时。
- **Manager 引擎**：`framework/manager.Engine` 保证单次启动所有权、按依赖拓扑启动与逆序停止，某项失败自动回滚已启动项，并隔离 Stop panic 防止中断后续清理。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **App 主编排与停机预算** | [framework/app/app.go](../../framework/app/app.go)、[startup.go](../../framework/app/startup.go)、[mod.go](../../framework/app/mod.go)、[service.go](../../framework/app/service.go)、[registry.go](../../framework/app/registry.go) | 启停阶段顺序、Mod 拓扑排序、`modStopBudget` 切分、`runStartupStep` 中断收尾 |
| **外部输入排空** | [framework/app/ingress.go](../../framework/app/ingress.go) | `IngressCloser`、`ErrDrainIncomplete`、`AddIngress`、`CloseRegisteredIngress`、`closeIngress` 并发排空与不完整停机判定 |
| **单实例锁与 fail-stop** | [framework/app/singleton.go](../../framework/app/singleton.go)、[singleton_identity.go](../../framework/app/singleton_identity.go)、[runtime_failure.go](../../framework/app/runtime_failure.go) | 单实例抢锁/等待/丢失处理、incarnation 身份检查、`RuntimeFailure` 信号传播 |
| **配置校验与业务时钟** | [framework/app/config_schema.go](../../framework/app/config_schema.go)、[config_validation.go](../../framework/app/config_validation.go)、[business_time.go](../../framework/app/business_time.go) | 启动期跨 Mod 配置校验（`ModConfigCrossChecker`）、业务时钟偏移与高水位保护 |
| **事件与 Manager 引擎** | [infra/base/lifecycle/lifecycle.go](../../infra/base/lifecycle/lifecycle.go)、[manager_group.go](../../infra/base/lifecycle/manager_group.go)、[framework/manager/engine.go](../../framework/manager/engine.go)、[order.go](../../framework/manager/order.go) | 生命周期 Hook 派发与 panic 隔离、Manager 依赖排序、失败回滚与逆序停止 |
| **停机契约自检与构建信息** | [internal/stopcontract/stopcontract.go](../../internal/stopcontract/stopcontract.go)、[framework/app/buildinfo/buildinfo.go](../../framework/app/buildinfo/buildinfo.go) | 校验组件 Stop 幂等/有界/并发安全的公共测试套件、编译版本信息 |

## 4. 验证与回归测试入口

```bash
# 全量单测 + 竞态检测（覆盖启停、单实例锁、Ingress 排空、预算、时钟、Manager 引擎）
GOWORK=off go test -race -count=1 ./framework/app/... ./framework/manager/... ./infra/base/lifecycle/... ./internal/stopcontract/...

# 按专题快速定位回归
GOWORK=off go test -race -count=1 -run 'Test.*Singleton|Test.*Shutdown|Test.*Ingress|Test.*Budget|Test.*BusinessClock' ./framework/app/

# 验证 NestHandlerInstaller 前置登记钩子
GOWORK=off go test -race -count=1 -run 'TestServiceInstallsInstanceHandlersBeforeTheEngineStarts' ./wiring/nest/
```
