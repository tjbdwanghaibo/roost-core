# 可观测性规范与指标清单

这份文档讲 roost 的指标怎么命名、怎么导出，并列出框架自带的指标。排查线上问题、搭监控面板、给业务加指标时查这里。

所有指标都登记在 `roost-core/infra/observe/metrics` 的注册表里，分 Counter、Gauge、Duration、Histogram 四类。`metrics.Snapshot()` 导出快照，`metrics.PrometheusText(metrics.Snapshot())` 把快照转成 Prometheus 文本格式。

## 暴露抓取端点

宿主服务只要暴露一个端点：

```go
http.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
    _, _ = w.Write(metrics.PrometheusText(metrics.Snapshot()))
})
```

## 命名规范

### 给新指标起名

新指标用点号分层：`<子系统>.<对象>.<动作>`。计数器以 `_total` 结尾。导出 Prometheus 时点号会自动转成下划线。

例子：`nest.handler.lock_hold.slow.total`、`nestwal.reject.total`。

已有的下划线命名保持不变，比如 `bus_*`、`failurelog_*`、`entitysync_*`。改名会打断已有的采集，所以命名规范只管新增的指标。

### 控制 label 基数

label 的取值必须有界。handler 名、result 枚举、reason 枚举可以用。实体 ID、玩家 ID、技能 ID 不能用。

`metrics.Registry` 对每个指标的 series 数有上限兜底，默认 2048。自建注册表时可以用 `metrics.NewRegistry(metrics.WithMaxSeriesPerMetric(n))` 调整。**打到上限本身就是事故**，别把它当成正常的保护。

### 记录时长

时长一律用 `metrics.ObserveDuration`，不要把毫秒数塞进 Counter。

需要分位数的时长用 `metrics.ObserveHistogram`：

- 桶是 17 个固定的指数桶，从 1ms 起逐桶翻倍，到约 65s。`metrics.HistogramBounds()` 返回各桶的上界，单位是纳秒。
- `metrics.HistogramQuantile(name, labels, q)` 在桶内线性插值，取分位数。
- 导出 Prometheus 时是标准的累积 `_bucket{le}`，加上 `_sum_nanos` 和 `_count`，可以直接交给 `histogram_quantile()`。

桶是固定的，没有采样窗口，记录的是进程整个生命期的累积分布。压测这类要看“单场分布”的场景，在场景开始前用 `metrics.DefaultRegistry().Reset()` 清空，或者用 label 区分场次。

### 技能与同步流的指标

- `skill` 直接记录衍生物和被动派发的指标。
- `skill/combat` 的业务观测由宿主提供。
- `syncstream` 和 `skillsync` 的 `ExportMetrics` 要宿主显式调用，不会随 App 自动注册。

### 业务指标

业务代码也用包级的 `metrics.IncCounter`、`SetGauge`、`ObserveDuration`、`ObserveHistogram`。App 的注册表就是包级默认注册表，ops 的 `/metrics` 会一起导出。

业务指标用自己的前缀，例如 `game.shop.buy_total`，规则和上面一样。它们不列进下面的框架清单。示例见[观测、安全与运维指南](observability-guide.md)的“指标”一节。

## 指标清单

按监控面板分组。

### 物理房间同步

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `physics.room.payload_bytes.total{kind}` | Counter | Poll 返回的载荷字节，kind=new/retry。不含 RPC/TCP/IP 开销，也不表示 socket 实际写成功 |
| `physics.room.frames.total{mode}` | Counter | 编码的新帧数，mode=full/delta。重试不重复统计 |
| `physics.room.fields.total{field}` | Counter | RC2 实际编码各字段的次数，field 为 position/rotation/velocity/angular_velocity/sleep。sleep 字段在 RP2 中同时携带展示档标记 |
| `physics.room.view_changes.total{class}` | Counter | 新可见或内容有变化的对象数，class=near/middle/far/motion |
| `physics.room.view_deferred.total{class}` | Counter | 因分频而保留旧样本的次数。这里不是对象被删除，也不是网络丢包 |
| `physics.room.ack_wait` | Histogram | 从新的 pending 帧建立，到成功收到这一帧 ACK 的耗时。包含客户端处理和轮询时间，不能当成纯 RTT |
| `physics.room.ack.total` | Counter | 成功推进游标的帧确认数 |

标签固定有界，不按房间或玩家开序列。用采集窗口内的增量算每秒载荷、完整帧占比和字段变化率。同一进程里有多个 Room 服务实例时，数值是它们的合计。配置、精度和适用边界见[物理房间手册](../services/physics-room.md)。

### 调度与事务（framework/nest）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `nest.dispatch.total` / `nest.dispatch.remote.total` | Counter | 分发量，labels 为 handler/result/type |
| `nest.dispatch.cost` | Duration | 单次分发耗时 |
| `nest.dispatch.slow_trace_suppressed` | Counter | 被进程级采样窗口压掉的重复详细慢日志数，没有实体 ID 标签 |
| `nest.dispatch.queue_len` / `worker_num` / `delayed_messages` | Gauge | 队列长度和 worker 数分 dispatcher 和 pool 两种；delayed_messages 只有 dispatcher 有。派发器排空停止后删除这些序列，但同名派发器还有活着的就不删 |
| `nest.dispatch.requeue.total` | Counter | 锁冲突导致的重排队 |
| `nest.dispatch.try_batch.cost{dispatcher}` | Duration | 批量作业（`DispatchTryBatch`，心跳投递用）由一个 worker 连续执行的一段的耗时，一段至多是一个 100µs 时间片加一组的执行时间。批内目标不逐条记 `nest.dispatch.total`、`cost` 和慢派发 trace；`nest.handler.lock_hold` 也不逐条记，只记超过慢阈值的 |
| `nest.dispatch.try_batch.executed.total` / `failed.total{dispatcher}` | Counter | 批量作业里执行了 handler 的目标数 / 其中 handler 返回错误的数。返回错误的已回滚，并记 Warn `async handler failed` |
| `nest.dispatch.try_batch.converted.total{dispatcher}` | Counter | 批量作业里遇到同 ID 冲突、当场转成单目标作业的目标数。冲突指已有准入但未完成的作业，或者取不到实体锁；转换后的作业排在冲突作业之后执行，计入普通的 `nest.dispatch.*`。这个数反映同 ID 业务消息和心跳碰撞的频度 |
| `nest.dispatch.try_batch.handed_back.total{dispatcher}` | Counter | 批量作业执行期交回调用方、没有执行的目标数。原因包括：转单目标时被准入拒绝、目标不在内存、fence、取消、handler 不存在。心跳侧对应 `heartbeat.skipped_total` 和 `dropped_total{reason="not_loaded"}` |
| `nest.handler.lock_hold` | Duration | 从进入事务执行，到调用 release 之前或事务返回。不含等锁时间，也不含完整的 release hook 成本 |
| `nest.handler.lock_hold.slow.total` | Counter | 持锁超过阈值的次数。阈值默认 100ms，用 `NestOptionWithSlowLockThreshold` 设置 |
| `nest.pipelined.durable_wait` | Duration | 内联时是等 ticket 的时间；异步时从建立完成任务开始，到解锁、前序完成之后。不能当成纯 fsync 耗时 |
| `nest.pipelined.async_total` | Counter | Phase 2 的完成结果，labels.result 为 ok/degraded/completion_failed/indeterminate。**indeterminate 非零即事故** |
| `nest.entity_group.transition.total` | Counter | 锁组迁移 |

#### 慢请求日志

- 耗时达到 200ms 的慢请求逐个记录完成日志和耗时。
- 带消息身份和上下文的详细慢日志，每个进程每 5 秒至多记一次。`suppressed_since_last_trace` 是这期间跳过的重复诊断数。
- 详细慢日志可能在 handler 还在执行时打印，这时 `result=running`。
- 因此 `param_samples` 不用反射读参数。它只打印按值装箱的标量（布尔、数字、字符串）和实现了 `fmt.GoStringer` 的参数，其余只给类型名，形如 `<*pkg.T>`，类型另见 `param_types`。
- 想在慢日志里看到某个参数的内容，让它的类型实现 `GoString`，并且只读构造后不再变的字段。`*heartbeat.Reg` 就是这样做的。
- 自动慢诊断不采集全部 goroutine 的堆栈。抓栈会 STW，可能把短暂的延迟放大成网络超时。

需要全栈时，由运维通过已经启用的 pprof 或 admin 诊断入口显式采集，并先评估暂停的开销。没有开启这类入口的服务拿不到全栈。

#### 分阶段耗时

`NestOptionWithStageMetrics(true)` 打开 `nest.stage.duration{handler,stage}`。它是 Duration，默认关闭。各阶段的计时边界：

| stage | 计时边界 |
| --- | --- |
| queue | 本次消息进入 worker 准入前 → 开始 dispatch。主动延迟不计入，重排队后重新起算 |
| load / lock | 普通路由和广播的实体加载 / 初始实体及组锁的获取。动态 Cast 的成本算在 handler 里 |
| capture / handler | 事务初始实体捕获 / 业务调用，包含内部的动态 Cast |
| prepare / enqueue / durable_commit | 构建提交记录 / pipelined Enqueue / strict Commit 调用。不是磁盘层 fsync 的分解 |
| admission | 成功准入回调，以及 Sync 锁内冻结。后续 Commit 的幂等准入不重复统计 |
| durable_wait / commit_queue | 当前执行者等 ticket / ticket 进入异步等待队列后到被取出 |
| release / cleanup | 路由实体释放（含 hook）/ 外层 Guard 剩余的清理和 after-unlock 回调 |
| completion_queue / completion_unlock / completion_order | 已完成的 ticket 等完成 worker / 等本事务解锁 / 等同一主实体的前序完成 |
| completion / rollback / remote_confirm | 异步完成回调与回复 / 失败回滚 / 已有远端写批次的最终收尾 |

阅读这些数据时注意：

- 阶段只在实际经过的路径上产生。广播按实体采样。
- 并发的阶段可能重叠。嵌套事务、动态实体提前释放等成本也可能算进外层阶段。所以各阶段不能直接相加当作端到端延迟。
- Duration 适合看次数、总耗时和平均值，不提供 p99。客户端延迟的分位数仍由业务压测统计。

### Durability 管线（framework/dataengine + framework/nestwal）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `nestwal.batch.total` / `nestwal.append.total` | Counter | 组提交的批数 / 记录数。两者之比就是合批放大率 |
| `nestwal.bytes.total` | Counter | 写入字节 |
| `nestwal.fsync.duration` | Duration | 物理 WAL 段每次刷盘尝试的时延，失败的也算。覆盖 strict 写批、后台 ticker、Ack、轮转和关闭；不含 checkpoint 和目录刷盘。fsync 在独立的刷盘 goroutine 上执行，不持写入锁，async 记录不用等正在进行的 fsync。在 macOS 上，`F_FULLFSYNC` 期间对同一文件的 write 仍会在内核里等 |
| `nestwal.pending.tickets` | Gauge | 还没 durable 的 pipelined ticket 数，是 durable lag 在实体侧的读数 |
| `nestwal.disk.bytes` | Gauge | 段文件占用的空间，反映回收压力 |
| `nestwal.reject.total` | Counter | 容量拒绝，labels.reason 为 queue_full/disk_cap |
| `entitysync_durability_gate_deferred_total` | Counter | subject 捕获被 durable watermark 推迟的次数。被推迟时整个 subject 本 tick 不发 |
| `entitysync_frames_admitted_total` | Counter | 传输层接受的会话帧数 |
| `entitysync_sessions_lost_total` | Counter | 被 Manager 自己关闭的会话数，原因是推送被拒或编码失败，按 `SessionLost` 回调政策处理。原因分类见 `entitysync.LossReason` |
| `entitysync_over_limit_deferred_total{namespace,reason}` | Counter | 会话里某一类对象已满时被暂缓的订阅数，即超额降级，见[Entity Sync](../core/entity-sync.md) 的“超额降级”一节。`reason` 取值：`deferred` 表示新对象放不下，本轮不创建；`evicted` 表示已持有的对象被 remove，给钉住的订阅（玩家自己）让位；`pinned_blocked` 表示同类全是钉住的对象，钉住的也只能等，这是配置错误。`namespace` 是 `ManagerConfig.Namespaces` 里的名字，没列出的那一类记为 `*`。会话不关闭，也不断开。正常为 0。持续增长说明政策的上限（各视野 `MaxVisible` 之和 + 关系视野 + 自身）大于会话上限，看限频 Warn `entitysync: a session is over its object limit …` 里的 `manager`、`session`、`namespace`、`limit`、`held` |
| `entitysync_codec_resyncs_total{namespace}` | Counter | 增量载荷的 codec 和会话持有的基线（最近一次全量）不同、改发全量的次数，在 `framework/sync/entitysync/flush.go` 里计数。每个会话每次计一；`namespace` 是 subject 的同步命名空间，随实体类型有限。增量信封不带 codec，接收端按基线的 codec 解增量，所以服务端不发这样的增量：订阅转回待快照，下一次 Flush 收到全量（Reason = Resync），见[Entity Sync](../core/entity-sync.md) 的“线格式”一节。正常为 0。不为 0 说明有 packer 在同一视图里换了 codec，或者空载荷的全量之后出现了非空增量；这时还会有限频 Warn `entitysync: a delta's codec differs from the session's baseline …`，每个 Manager 10 秒至多一条。`ManagerStats.CodecResyncs` / `ManagerCounters.CodecResyncs` 是同一个计数 |
| `entitysync_over_limit_waiting{namespace}` | Gauge | 此刻处于超额暂缓的订阅数，是进程内所有 Manager 按命名空间的合计，每次 Flush 末尾和 Close 时更新。大于 0 时，对应 Manager 的 `CheckHealth` 为 degraded，消息里带 `over_limit_waiting=N`。用了 Interest 时通常在秒级回到 0，因为 Interest 收紧视野后被暂缓的对象会离开。Group、Direct 这类没有距离的政策不会收紧，暂缓会一直持续到有空位 |
| `entitysync_interest_over_limit_total{action}` | Counter | Interest 对超额暂缓通知的反应。`tighten`：收紧一个空间视野的可见上限，从最远的开始退订；`raise`：冷却到期后上调一档；`lift`：撤掉收紧，回到 `MaxVisible`；`untightened`：通知里的 pair 不来自任何空间视野，玩家也没有主视野，没有可收紧的 |
| `entitysync_interest_limited_views` | Gauge | 此刻收紧着可见上限的空间视野数，是进程内所有 Interest 的合计。拥挤时不为 0 是正常的降级；拥挤散去后应在冷却时间（1～32 秒）内回到 0 |
| `entitysync_subscriber_limit_refused_total` | Counter | 被每个 subject 的订阅者上限拒绝的订阅次数，对应 `ManagerStats.SubscriberLimitRefused`。上限是 `ManagerConfig.MaxSubscribersPerSubject`，缺省 1024。钉住的订阅（玩家看自己）不受上限。Interest 对被拒的 pair 会等到该 subject 有空位才重新提交，所以稳态下不随 Flush 增长；持续增长说明有政策在没有空位时反复提交 |
| `entitysync_interest_room_waiting` | Gauge | 此刻因每 subject 订阅者上限而等空位的（玩家, 实体）pair 数，是进程内所有 Interest 的合计。不为 0 表示有实体的观察者多于上限，典型场景是大联盟或公会互见。多出来的观察者看不到这个实体，直到有观察者离开。看汇总 Warn `entitysync/policy: subscriptions wait for subscriber room` 里的 `busiest` 和 `max_subscribers_per_subject`，按需调大上限 |
| `entitysync_interest_room_waiting_subjects` | Gauge | 此刻有 pair 在等空位的实体数，是进程内所有 Interest 的合计。每次结算会对每个这样的实体查一次空位 |
| `entitysync_interest_room_refused_total` | Counter | pair 进入等空位队列的次数。每次进入计一次，排队期间不再计 |
| `entitysync.self_view.stranded_players` | Gauge | 自身视图里在线（至少一条连接）、却超过 3 个同步周期没有打开同步会话的玩家数。每个政策阶段由 `wiring/selfsync` 写入，见 `SelfView.Stranded`。正常为 0。持续不为 0 说明有连接活着却收不到自己的状态：要么传输层没有关闭拒收的连接，要么会话打开被持续拒绝（会话数到了上限）。玩家实体的帧编码失败会断开这个玩家，计入 `player.sync.session_lost_disconnect.total`，不会滞留在这里 |
| `player.sync.push_refused.total{outcome}` | Counter | `wiring/selfsync.PushPlayerFrame` 处理的 Sync 推送拒收，自身视图和 game-demo 场景共用这个函数。`closed`：活着的连接拒收，关闭了该玩家的全部连接。`retried`：整个进程的驻留预算耗尽，交还 `ErrRetryLater` 重试；只作废没交付到的 subject，下一轮从被拒的会话开始轮转。接入层未就绪和玩家没有连接的情况不计 |
| `player.sync.session_lost_disconnect.total{reason}` | Counter | `wiring/selfsync.DisconnectLostPlayer` 断开玩家的次数，自身视图和 game-demo 场景共用这个函数。触发条件是同步会话被 Manager 丢掉、原因不是推送拒收、连接仍然活着；只计确实关掉了连接的。`reason`：`too_large` 表示单个实体超过帧或组件上限；`encode_failed` 表示其他编码错误；`unknown` 表示原因不是 Manager 给出的。持有对象超过 `MaxObjects` 不会丢会话，走超额降级，见 `entitysync_over_limit_*`。正常为 0。持续增长说明同一原因让玩家反复被踢、重连，看限频 Warn `selfsync: a player's sync session was lost …` 里的 `player_id` 和 `reason`，检查 `MaxVisible` 和实体大小 |
| `entitysync_drain_timeout_total` | Counter | `Manager.Drain` 因 ctx 超时或取消而没有排空的次数，说明停机预算不够或有条目卡住。卡住的条目见返回的 `*DrainStalledError` |
| `entitysync_drain_remaining_entries` | Gauge | 最近一次 Drain 结束时仍未排空的条目数。成功排空时为 0 |
| `entitysync_interest_fact_backlog` | Gauge | Interest 排队事实的积压，包括排队中、应用中、已应用未结算三部分。同一进程有多个 Interest 时，是最近一次写入者的值。持续逼近 `MaxQueuedFacts`（缺省 65536）说明应用线程跟不上（ApplyAsync）或 Flush 停摆了，`Queue*` 会返回 `ErrInterestQueueFull` |
| `entitysync_interest_apply_duration` | Histogram | Interest 应用每一批排队事实的耗时，包括取一批已确认事实、AOI 写阶段和并行重评。ApplyAsync 下是应用线程每一步的耗时，Flush 撞上正在计算的一批时最多等这么久；ApplySync 下是 Flush 政策阶段里的应用部分 |
| `entitysync_interest_settle_delay` | Histogram | 一批事实从应用完成到被结算的等待，结算发生在 Flush 政策阶段或直接调用 `Apply` 时。ApplyAsync 在 periodic 下通常不超过一个同步周期；ApplySync 应用后随即结算，接近 0 |
| `entitysync.interest.policy_duration` | Histogram | Interest 一次 Flush 政策阶段的耗时，两种模式都有。ApplySync 下是执行日志加结算，受“同步周期的一半”这个预算约束：预计超出时停下，只有单个执行单位本身就超预算时才会超出。ApplyAsync 下只有结算 |
| `entitysync.interest.settle_duration` | Histogram | 政策阶段里结算的耗时，结算包括 AOI 事件归并、把订阅提交给 Manager、释放发布屏障和 `OnRefusal`。ApplySync 按它把结算成本摊到每个执行单位上，为结算预留预算 |
| `entitysync.interest.log_backlog` | Gauge | ApplySync 每次政策阶段结束时日志里剩下的条目数，包括门控事实和命令，也包括等提交确认的事实。同一进程有多个 Interest 时，是最近一次写入者的值。持续不为 0 且在增长，说明政策阶段的预算排不完积压，AOI 可见性在滞后；和 `entitysync_interest_fact_backlog` 一起看是否逼近 `MaxQueuedFacts` |
| `entitysync.interest.budget_stop.total` | Counter | ApplySync 政策阶段因预算停下、仍留有可执行条目的次数。剩下的留给之后的 Flush，on_change 模式下会立即再来一轮。偶发是正常的削峰；如果和 Flush 次数同一量级，说明每个周期都排不完，考虑减少每个玩家的视野，或者改用 ApplyAsync |

### 总线、路由与日志

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `bus_dispatch_total` / `bus_dispatch_drop_total` / `bus_dispatch_duration` | C/C/D | 总线吞吐与丢弃 |
| `bus_dead_letter_total` / `_requeue_total` / `_purge_total` | Counter | 死信的生命周期 |
| `bus_duplicate_total`、`bus_rpc_*` | Counter/Gauge | 去重与 RPC 水位。可靠 RPC 的 `method` 标签有界：被调方只用注册过的方法名，其余记为 `_unregistered`。调用方每个 Bus 最多记 256 个方法，其余记为 `_other` |
| `servicerpc_route_lookup_total{service,source}` | Counter | 路由 RPC 查 owner 的来源。`source=cache` 是命中本客户端的路由缓存，`source=resolver` 是问查找接口（先 Redis 登记，再所有权记录）。`service` 是被调服务的类型 |
| `servicerpc_route_redirect_total{service}` | Counter | 服务端答复改投、客户端改投一次的次数。迁移或登记过期期间会增长 |
| `servicerpc_route_relookup_total{service}` | Counter | 收到 no responders 后删掉缓存、重新查找的次数。缩容、owner 下线或恢复期间会增长 |
| `failurelog_*_total` | Counter | 失败日志的生命周期：append / delete / purge / trim，都带 `namespace` 标签 |
| `failurelog_degraded_total{namespace,op}` | Counter | 适配器没有 Lua（Eval 返回空结果），走了非原子回退。生产驱动不会出现这一项，非零说明接了不支持脚本的 IRedis。脚本报错时结果未知，不会降级：计入 `failurelog_append_total{result="error"}` 等计数并返回错误 |
| `obs.series.dropped{metric}` | Counter | 指标基数打满后被丢弃的写入数。**非零就告警**：这个 metric 的新 label 组合已经静默失效 |
| `log.rotate_failures` | Counter | 日志轮转打不开新分片的次数，原因可能是 EMFILE、ENOSPC 或权限。失败期间继续写上一个分片，1s 后重试。**非零就查磁盘和日志目录** |
| `log.write_errors{sink}` | Counter | 日志写失败的行数，`sink` 是 `console` 或 `file`。一个 sink 出错不影响另一个。slog 会吞掉写错误，这是唯一能看到日志在丢的地方 |

RefHMap 的 Eval 失败时，原始错误会交给调用方，不会降级成非原子写，所以缓存这里没有降级计数。结果未知时怎么判断，见 [Nest 实体指南](../core/nest-entity.md)的“回复错误判别”一节。

### 跨服实体（framework/remoteentity）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `remote_entity.remote.{read,prepare,apply}_total` / `_latency` | Counter/Duration | 远程实体的三段操作 |
| `remote_entity.write_admission_rejected_total` | Counter | Remote 完整写生命周期的预算耗尽。`Stats` 同时公开 `WritesInFlight` / `WriteLimit` / `WriteRejected` |
| `remote_entity.remote.write_gate_wait` | Duration | 写闸门的等待时间 |
| `remote_entity.remote.interest_rejected_total` | Counter | 被拒绝的 interest |
| `remote_entity.finalize_retry_total` / `release_failure_total` / `quarantine_error_total` / `remote_entity_transaction_tracker_drop_total` | Counter | 收尾和隔离异常。基线都应为零 |
| `remote_entity.deferred_outcome_not_run_total{outcome}` | Counter | 结果未知的 Remote 事务拿到持久结论时，Nest 已经停机或已被 fence，提交后的工作（AfterCommit、Sync 放行）没有执行。停机窗口之外应为零 |
| `remote_entity.stale_reload_total` | Counter | 写准入发现本进程的内存实例落后于权威，或停在 Fenced，于是只在内存里卸载它、从权威重载的次数。落后的原因是共享模式下别的进程写过，或所有权转走期间新所有者写过。共享模式下多个写者交替写时正常增长，独占模式下应接近零 |
| `remote_entity.foreign_kind_rejected_total` | Counter | 实体归属守卫拒绝的写准入和所有权操作。这些 kind 声明归属于别的服务（`ForeignKinds`），本进程不认领也不写。应为零。增长说明有代码在别的服务的进程里直接写这类实体，写操作应改走归属服务的 RPC |
| `remote_entity.exclusive_admission_total{path}` | Counter | 独占实体的写准入，见 [Remote Entity 协议](../core/remote-entity.md)的“独占写准入”一节。`path=held` 是稳定持有，不读写 Mongo。`path=aligned` 是在加载、取得归属或退出共享之后读了一次权威来对齐。正常运行时几乎全是 `held`，`aligned` 约等于冷加载和所有权变更的次数 |
| `remote_entity.commit_conflict_total` | Counter | Remote 提交的元数据 CAS 没有命中，同时记一条 ERROR 写明提交和权威的差别。没命中是因为权威的 `_ver` 或所有权代际变了，共享模式下还可能是写许可的 fence 被取代。应为 0。独占实体出现它，说明单实例前提被打破，两个进程都以为自己是 owner。这时 memory 写会被明确拒绝、实例重新对齐，WAL 写会让投影器 fatal、进程 fail-stop |
| `remote_entity.foreign_ack_skipped_total` | Counter | outbox 协调者代发的提交不是本进程的内存实例写的，因此没有推进这份实例版本的次数。这类提交来自共享 outbox 里别的进程的事务，或重启后重放到一个加载时还没带上它的实例。之后这份实例由写准入从权威重载 |
| `remote_entity.outbox.takeover_total{reason}` | Counter | 本进程代发别的进程写的 Remote 提交，见 [Remote Entity 协议](../core/remote-entity.md)的“outbox 发布归属”一节。`reason=grace`：写入后超过 `outbox_takeover_grace` 还没发布，写者多半已崩溃。`reason=successor`：同一实体上排在后面的提交要发布，而前面的写者已经失去这个实体。稳定运行时应为零。增长对应进程崩溃或接管，也可能是写者活着但发布慢过宽限期（到 NATS / Redis 的链路故障），或本进程时钟快出接近宽限期（见同一节的时钟同步要求） |
| `remote_entity.outbox.detached_total` | Counter | 后台发布循环的一页里只剩慢发布时，把它们转到后台继续的发布数。“只剩慢发布”指 100 ms 内在途的发布一项都没有结束，见 [Remote Entity 协议](../core/remote-entity.md)的“outbox 发布并发”一节。正常负载下应该很少。持续增长说明 Mongo 标记或快照发布在变慢 |
| `remote_entity.finalize_projection_timeout_total` | Counter | Durability 1/2/3 的延迟收尾等到 `finalize_projection_timeout` 期限，tracker 仍没有结论，只好回源权威的次数。应为零。增长说明投影器停滞，或写者发布慢过宽限期、代发方时钟快出接近宽限期，提交被别的进程抢先代发。后一种情况每笔被抢先的写计一次，同时别的进程的 `outbox.takeover_total` 也会增长 |
| `remote_entity.route_register_total{result}` | Counter | 路由登记的结果，见 [Remote Entity 协议](../core/remote-entity.md)的“路由登记”一节。`ok` 是登记成功。`stale` 表示 Redis 里已有更新的代际，本进程是迟到的旧 owner。`error` 表示 Redis 失败，只影响路由效率，续期时会重新登记。`error` 持续增长说明 Redis 不可用，调用方在回退读所有权记录 |
| `remote_entity.route_renew_total{result}` | Counter | 每轮续期里每个键的结果。`renewed` 是续期成功。`replaced` 表示值已被新 owner 换掉，不再续。`missing` 表示键丢了，向权威确认后重新登记。`error` 表示整批失败。`replaced` 和 `missing` 出现在迁移或 Redis 丢键之后，稳定运行时只有 `renewed` |
| `remote_entity.route_delete_total{result}` | Counter | 转移出去、失去所有权和停机时按值删除登记：`ok`，或 `error`（登记按 TTL 过期） |
| `remote_entity.route_lookup_total{source}` | Counter | 路由查找的来源。`redis` 是命中 Redis 登记。`authority` 表示 Redis 没有登记或读不了，回退读所有权记录。`not_found` 表示实体不存在。`error` 表示所有权记录也读不了。`authority` 占比高说明登记缺失（Redis 不可用、刚重启或续期失败），每次查找多一次 Mongo 点读 |
| `remote_entity.route_lookup_fallback_total{reason}` | Counter | 查找回退到所有权记录的原因：`redis_missing` / `redis_error` |
| `remote_entity.preload_total{result}` | Counter | 起服预加载每个实体的结果。`ok` 是加载成功。`skipped` 表示枚举之后所有权已变。`empty` 是空认领，即所有权属于本 sid 但权威里没有聚合。`deleted` 表示删过档。`error` 表示加载失败，留给按需冷加载，应为零 |
| `remote_entity.empty_claim_total{event}` | Counter | 空认领的累积计数，删除方法见 [Remote Entity 协议](../core/remote-entity.md)的“路由登记”一节。`event=left`：本进程的写准入插入了第一代所有权记录，但这个实体最终没有提交落进权威，例如建盟被业务拒绝，或对内存里新建、还没提交的实例只做了读。实体在内存和权威里都不存在时，请求答 `entity_not_found`、不认领，也不计数。`event=deleted`：运维命令 `remote_entity.empty_claims delete=true` 删掉的条数。`left` 持续增长说明空认领在累积，每条占一条 `_remote_entity_meta`，按需运行删空认领。两者之差不是现存数：留下的空认领之后可能被同 ID 的首写填上，提交前崩溃留下的空认领也不计入 `left`。要看现存数，用不带 `delete` 的命令列出；对重启时会预加载的 kind，看 `preload_total{result="empty"}` |

### Relay 实例规模（不经指标注册表）

[`relay.Server.Stats()`](../../service/relay/relay.go) 返回本实例已建成的房间数 `Rooms` 和已接受的连接数 `Connections`（含等待令牌的连接）。[Relay 服务发现](../../wiring/relay/server.go) 将其中的房间数写入带 TTL 的 Redis 实例样本；etcd 公告保留带租约的地址和能力；这两个数不是 `/metrics` 导出的序列，也不能用来判断消息是否已送达玩家。

### Relay DL1 房间交付

| 指标 | 类型 | 含义 |
|---|---|---|
| `relay.delivery.store.save` | Histogram | 可接管房一次 `Store.Save` 调用的耗时，无标签。包含失败、结果未知；不含本地序列化。不是提交到玩家应用的耗时。 |

`Server.DeliveryStats()` 另提供单实例、无标签的数值快照；`DeliveryStats.Metrics()` 可交给 Prometheus 文本导出。读取不会清零。`EnqueuedBytes` 包括后来被替换的值；`FanoutBytes` 仅计算实际连接写入的 RS 字节（含短写），不含 TCP/TLS/IP 开销。`QueuePeakBytes` 不含已交给 writer 的一批，后者单列为 `WritingPeakBytes`；两者各自的峰值不一定同时发生。服务端统计不等同于逐席玩法应用或屏幕显示。

### 帧同步（framework/sync/lockstep）

这一组指标名是 `framework/sync/lockstep` 的导出常量 `Metric*`。写面板或告警时可以直接引用这些常量。

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `lockstep.frame.total` | Counter | 切帧数。速率约等于房间数 × 逻辑帧率，掉速说明 tick 驱动异常 |
| `lockstep.input.late.total` | Counter | 迟到输入折入后续帧的次数，反映客户端上行 RTT 的健康度。占比高时调大 `SubmitWindow` 或降低逻辑帧率 |
| `lockstep.input.rejected.total{reason}` | Counter | 被拒的输入和哈希上报，reason 有 `unknown_player`、`too_early`、`payload_too_big`、`hash_*` 等。这是识别恶意或错版客户端的第一现场 |
| `lockstep.catchup.frames.total` | Counter | 追帧下发的历史帧数，反映重连和中途加入的压力 |
| `lockstep.catchup.unservable.total` | Counter | 起点已被裁出保留窗口而失败的追帧。可能是请求时就被拒绝，也可能是追帧途中被窗口越过。客户端收到失败通知后终止本场。只在 catchup 模式计数，auto 和 snapshot 模式下越界会改走快照，失败看 `lockstep.snapshot.failed.total`。持续增长说明 `HistoryRetainFrames` 短于实际断线时长 |
| `lockstep.snapshot.total{reason}` | Counter | 进入快照阶段的会话数，每个会话每次进入计一次。多个会话共用一次取快照时按会话各计一次。客户端重试同一次恢复、快照正在取或正在传时的重复请求不计。reason 见下表 |
| `lockstep.snapshot.bytes.total{transfer}` | Counter | 确认写出的快照分块**数据**字节，不含分块头，每批结算时按确认部分计入。transfer 是 `recovery`（强制恢复）或 `download`（后台下载）。说明见下文 |
| `lockstep.snapshot.failed.total{reason,transfer}` | Counter | 快照恢复或后台下载的失败。reason 见下表，transfer 同上。告警只看 `transfer="recovery"`：恢复失败时玩家卡住，下载失败时玩家照常在玩 |
| `lockstep.desync.total` | Counter | 关键帧哈希裁决识别出的离群玩家数。**非零就是事故**：作弊或确定性 bug。全部座位都已上报、却没有哈希达到 quorum 时裁为 `NoMajority`，全部座位都计入。例如 2 人房哈希不同、2:2、全部不同 |

`lockstep.snapshot.total` 的 reason：

- `out_of_window`：请求起点或追帧游标早于保留窗口
- `over_threshold`：auto 模式下缺口超过 `AutoCatchupMaxFrames`
- `mode_snapshot`：snapshot 模式
- `host_forced`：宿主调用了 `StartSnapshot` / `SpectatorSnapshot`
- `background_download`：宿主调用了 `StartSnapshotDownload` / `SpectatorSnapshotDownload`；只下载检查点，不暂停实时帧或替换当前状态

这个计数不分会话。如果恢复原因的计数和 `failed{reason="detached"}` 在同一时段一起增长，可能有会话在“快照、断开、重连”里循环；需结合断线日志确认；后台下载中断计在 `failed{reason="detached",transfer="download"}`，不混进恢复。独立 Gate 下的情况见 [同步指南](../core/sync.md)的“经嵌入 TCP 追帧：随链路放慢”一节。

`lockstep.snapshot.bytes.total` 里“确认写出”的含义随可靠通道而定：嵌入 TCP 是写进本机 socket 发送缓冲，客户端不一定已收到；底层 `nettransport` 的 KCP / QUIC 是进入可靠流；经独立 Gate 则只是 Game 本地准入。超时但其实已写出的块重发时会再计一次，每次重连从头重传也会重新计入。所以它衡量的是服务端用于恢复（`transfer="recovery"`）与后台下载（`transfer="download"`）的字节，不是客户端成功收到的快照大小之和。

`lockstep.snapshot.failed.total` 的 reason 分两类。取快照类按每次 Provider 调用的结果计一次，不按等待的会话数；一次调用同时服务恢复与下载时，两个 transfer 各计一次：

- `unavailable`：Provider 返回 `ErrSnapshotUnavailable` 或其他错误、超过 `FetchTimeout`、panic。auto 超阈值后回退追帧的那次也计，虽然客户端不受影响
- `too_large`：快照超过 `MaxBytes`。这是确定失败，客户端收到 C9 v2 失败通知后终止。非零说明业务快照超过了上限
- `invalid`：帧号越界、数据为空，或宿主手动调用 `TrimHistory` 越过钉住点导致已取回的恢复快照失效（见下文）

按会话计的一类：

- `abandoned`：分块，或快照之后的续帧页，连续发送失败达到 `CatchupMaxFailures`。不发通知
- `expired`：钉住超过 `PinFrames`，客户端收到 `recovery_expired` 后终止。持续增长说明链路慢于窗口推进
- `detached`：正在等快照、传快照或续帧的会话被 `Detach` / `DetachSession` / `DetachSpectator`，或同一席位 Attach 到新会话。`Match.Close`、普通追帧、已在发失败通知的会话不计。持续增长说明恢复中的玩家掉线，独立 Gate 下多半是快照被 Gate 断开后反复重传

宿主手动调用 `TrimHistory`、越过钉住点导致已取回的恢复快照失效（快照之后的帧已不在历史窗口内）时，除计入受影响会话的失败次数和 `Tick` 错误外，**会**按该次共享取回计一次 `lockstep.snapshot.failed.total{reason="invalid",transfer="recovery"}`（不按等待会话数重复计；后台下载不需要续帧，不受此影响）。

后台下载复用取图、分块与失败计数，但没有历史钉住或后续追帧，因此不会因下载触发 `expired`；下载路由的 C9 只结束该次下载，不终止正在运行的模拟。真正恢复主动取消下载不计失败。下载的失败只出现在 `transfer="download"` 下，`expired` 只会是 `transfer="recovery"`。

### Saga（framework/saga）

标签只用有限集合：订阅时的逻辑步骤主题、阶段、原因等。投递耗时的标签里不放分区、路由、saga ID、业务键或玩家号。

`delivery=first/retry` 按 JetStream **同一条消息**的投递次数区分。重投的年龄从最初追加算起；协调器新派发的一次尝试是一条新消息。

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `saga.start.rejected_total{saga_type,reason}` | Counter | 被永久拒绝的启动意图：发起方的 Nest 事务已经提交，但 saga 不会创建。**非零要人核对**，ERROR 日志会点名业务键 |
| `saga.consumer.delivery_age{stage,delivery}` | Histogram | 从原始追加到开始处理。`stage` 是 `nest_start` / `native_step` / `mongo_step` |
| `saga.consumer.append_to_callback{stage,delivery,topic}` | Histogram | 从原始追加到进入 Saga 订阅回调。包含服务端等待、传输、SDK 缓冲和串行回调的背压，不只是 broker 排队。`topic` 是订阅的逻辑主题，例如 `gift_item.deliver` |
| `saga.consumer.callback_to_worker{stage,delivery,topic}` | Histogram | 同一次投递从进入回调到开始处理。包含本地等待在途槽和 goroutine 调度，不含解码、步骤和结算的耗时。它和上一项以同一个开始点成对采样。取消且未开工的不计。缺投递元数据或 broker 时间晚于回调时不造零样本。跨机比较需要校时，两项的 P95 不能相加。过期未执行的命令日志在元数据有效时会给出这次投递两段的纳秒值 |
| `saga.start.coordinator_duration` | Histogram | 启动中继调用 `StartSaga` 的时长，含返回错误的调用。和开始处理前的等待分开统计 |
| `saga.step.mongo_inbox_duration` | Histogram | 调用 Mongo `inbox.Handle` 到返回的时长，含回执和事务，不只是数据库 CPU 时间 |
| `saga.consumer.rejected_total{consumer}` | Counter | saga 消费者（启动中继、原生步骤、Mongo 步骤）拒收并直接 Term 的坏信封：空消息、超长帧、JSON 损坏、未知 WireVersion、内容校验不过 |
| `saga.reopened_total{saga_type,from_status,reason}` | Counter | saga 重开。`late_success`：已结束的 Failed / Compensated 收到迟到的正向成功，带回补偿。`resume` / `compensate`：ManualRequired 期间记下的迟到步骤在运维操作时补上。按终态做业务的一方见 [Saga 手册](../core/saga-reference.md)的“运维观察”一节 |
| `saga.completion.stale_incarnation_total{saga_type,phase}` | Counter | 拒收的旧一生的结果。Resume 之后的正常现象，只计数并记 WARN |
| `saga.completion.stale_attempt_total{saga_type,phase}` | Counter | 拒收的同一生里较早尝试的可重试失败，协调器在等之后的那次尝试 |
| `saga.completion.late_after_abandon_total{saga_type,phase}` | Counter | 放弃之后才到的结果，含补偿方向。Resume 后新的一生会回放这次成功，不会再执行一次 |
| `saga.completion.unknown_saga_total` | Counter | 结果对应的 saga 不在分区里，因为过了终态保留期被剪掉了。迟到的成功找不到归宿，ERROR 日志点名 saga 和命令。**非零要人核对** |
| `saga.step.expired_unexecuted_total` | Counter | 过了截止时间、没有回执，没执行就 ack 的步骤命令 |
| `saga.step.attempt_replayed_total` | Counter | 同一操作实例已有回执（成功，或本代际的拒绝），这次尝试不执行，把上次的结果再发一次 |
| `saga.step.run_total{consumer,result}` | Counter | 业务步骤运行时（`wiring/saga` 的 `Steps`）执行步骤体的次数。`consumer` 是 durable 名 `<group>-<step>`。原生步骤：`ok` 表示 Nest 调用成功，业务拒绝也算 `ok`，结论在回执里；`error` 表示结果未知。Mongo 步骤：`ok` / `refused`（completion 失败）/ `error`。Mongo 事务重试会重复调用步骤体，按调用计。回放和重复投递不计 |
| `saga.step.run_duration{consumer}` | Histogram | 上一项每次执行的耗时。原生步骤含 Nest 提交和 strict 落盘 |
| `saga.step.admit_refused_total{consumer}` | Counter | `WithAdmit` 没有放行的投递，包括暂时不能执行而 nak 的，以及下面两项的退回和拒收。按 sid 路由的步骤只投给属主，正常时接近 0。某个 consumer 持续偏高、步骤又迟迟不完成，说明属主一直不准入：归属表、卸载卡住，或路由地址错了 |
| `saga.step.bounced_total{consumer}` | Counter | 准入退回发送端的命令（`saga.BounceStep`）：实体不绑定本 sid 或正在换服。发回可重试的失败，可以带新地址，协调器消耗一次尝试改投。持续增长说明路由地址和实体绑定不一致，或换服迟迟不完成 |
| `saga.step.rejected_total{consumer}` | Counter | 准入拒收的命令（`saga.RejectStep`）：永远不能执行，例如载荷里没有路由需要的 sid。发回不可重试的失败并记 ERROR。应为 0 |
| `saga.step.mongo_txn_lifetime_exceeds_budget{group}` | Counter | 参与方启动探针读到 Mongo `transactionLifetimeLimitSeconds` 长于缺省步骤预算窗口。窗口是 `saga.step_defaults` 补齐缺省后的 MaxAttempts × Timeout 加退避，框架缺省是 26.5s。每组步骤启动时最多计一次，同时记 WARN。**非零就是部署违约**，部署要求设为 20s，原因见 [Saga 手册](../core/saga-reference.md)的“进程被强杀时遗留的 Mongo 事务”。托管库拒绝 `getParameter` 时只记一条 INFO“未探测” |
| `saga.partition.rejected_input_total{kind,reason}` | Counter | 协调器分区跳过的坏输入。`kind` 是 `start` / `result` / `op` / `unknown`。`reason` 是 `decode` / `content` / `route` / `identity` / `not_waiting` / `definition_missing` / `subject`。日志里的输入不能 Term，跳过后输入水位照常前进 |
| `saga.partition.fail_stop_total{reason}` | Counter | 协调器分区 fail-stop。`fenced`：期望序号被别的写者推进。`publish_unknown`：发布结果未知超过 `saga.publish_unknown_budget`。`rejected`：服务端明确拒绝，例如流满。`error`：其他错误。**非零就查**，进程会经 RuntimeFailure 停下 |
| `saga.partition.snapshot_failures_total` | Counter | 分区快照写失败，下一次到点重试。持续增长说明 KV 或对象桶不可写，日志清理也会随之停止 |
| `saga.log.purge_blocked_seconds{stream,consumer}` | Gauge | 某个 durable 的 ack floor 卡在分区清理目标之下的时长。超过 `saga.purge_stall_alarm` 时记 WARN 点名。下线的步骤要由运维删掉它的 durable |
| `saga.admission.hint_failures_total` | Counter | 协调器写准入提示（LoadBucket 的 `admit` 键）失败。提示不是权威，持续增长时发起方只能等所有者的判定 |
| `saga.admission.signal_failures_total` | Counter | 参与方 `LoadPublisher` 写准入信号（LoadBucket 的 `part.<group>.<sid>` 键）失败。持续增长时，协调器会因为信号停更而关闭准入（`backpressure_stale_signal`） |
| `saga.query.dropped_total` | Counter | 协调器分区查询队列满了、丢弃的查询。发起方会超时 |
| `saga.query.reply_failures_total` | Counter | 判定和查询的回复经核心 NATS 发送失败。发起方靠超时和 Get 补查兜底 |
| `saga.query.subscription_errors_total` | Counter | 查询和回复订阅的慢消费者或订阅错误 |
| `saga.cold_copy.events_total` | Counter | 冷副本投影（`saga.cold_copy.enabled`，在协调器进程里）收下并写过的事件条数，含重投。它和 `writes_total` 的差是同一批里同一 saga 的旧版本 |
| `saga.cold_copy.writes_total` | Counter | 冷副本 BulkWrite 里的写模型数，按批内 saga 去重之后计。被版本门挡掉的旧版本也算一次写 |
| `saga.cold_copy.write_failures_total` | Counter | 冷副本有一批写失败：这批投递逐条 nak，按退避重投，重写是幂等的。持续增长说明 Mongo 不可写。冷副本 durable 的 ack floor 会停住，它是清理守卫，所以**分区清理也会停住**，流按 `stream_max_bytes` 写满后会 fail-stop |
| `saga.cold_copy.resubscribed_total` | Counter | 冷副本 durable 不见了，或订阅意外结束，投影器重建了它。R1 的内存消费者会随承载它的服务端重启而消失。重建期间分区清理停着，重建后从流里还在的事件开始重投 |
| `saga.cold_copy.corrupt_record_total` | Counter | 冷副本 `List` 跳过的校验不过的文档（被手工改坏），ERROR 日志点名 `_id` |
| `saga.cold_copy.fallback_reads_total{op}` | Counter | 发起方回落读冷副本的次数。`op=get`：所有者内存里没有这条（`Get` / `GetByBusinessKey`）。`op=list`：`List` 从冷副本读了一页 |

### 技能运行时（gameplay/skill）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `skill.passive.dispatch_rejected.total{reason}` | Counter | 事件派发时被永久拒绝的被动候选。`host_capability`：路由给出的被动 Program 不在 Host 能力表里。`queue_full`：排队任务已到 `MaxQueuedTasks`。`rejected`：其他入队错误 |
| `skill.root_event.capacity_dropped.total` | Counter | 根事件表已满、表里每个根都还被引用，因此跳过被动路由的事件 |
| `skill.spawn.stop_retry_exhausted.total` | Counter | 衍生物的 StopSpawn 重试到上限仍未确认 |
| `skill.spawn.abandoned.total` | Counter | 超过待停止上限、被挪进已放弃分区的衍生物 |
| `skill.spawn.abandoned_pruned.total` | Counter | 已放弃分区超过 `MaxAbandonedSpawns` 后，在 Advance 末尾删掉的记录 |

### 进程与配置表（framework/statslog、wiring/configdata）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `runtime.goroutines` / `heap_alloc_bytes` / `heap_sys_bytes` / `sys_bytes` / `num_gc` | Gauge | 进程运行时读数。`stats_log.enabled` 打开时按 `stats_log.interval` 刷新，默认 1m |
| `entity.count` / `entity.count_by_kind{kind}` / `entity.count_by_category{category}` | Gauge | 已加载的实体数，同样由 stats_log 刷新。消失的 kind 或 category 置 0 |
| `configdata.version` | Gauge | 正在服务的配置表版本号。版本号由单调计数器分配，失败和撤回的 reload 也占号 |
| `configdata.reload.total{result}` | Counter | reload 结果。`ok`：成功。`unchanged`：发布成功但内容和上一代相同，例如只改了 CSV、没生成 JSON。`failed`：失败，含规则违反 |
| `configdata.rollback.total{trigger}` | Counter | 回到上一代。`apply_failed`：新一代应用失败，自动撤回。`operator`：运维撤回 |

### NATS（infra/network/nats）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `nats.jetstream.terminal.total{reason}` | Counter | 消费者终止（Term）的投递。`max_deliver`：重试到上限仍失败。`permanent`：处理方返回永久错误。**非零即事故** |
| `nats.jetstream.settle_failures.total{op}` | Counter | 结算本身失败，`op` 是 `ack` / `nak` / `nak_delay` / `term`。broker 会在 ack wait 之后重投 |
| `nats.jetstream.consumer_create_retry.total` | Counter | 建 durable 消费者时单次 2s 没收到回答、用同一配置重发的次数。多个实例同时建同一个 durable 时，集群可能只回答其中一个，详见[服务手册](../services/domain-services.md)。偶尔出现是正常的；持续增长说明 JetStream API 回答慢 |

### 机器人与压测（robot）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `robot.session.call{msg,result}` | Histogram | 每次请求/响应调用的时延分布。`result` 取 `ok` / `timeout` / `closed` / `error` / `encode_error` / `send_error` / `mismatch` / `decode_error`。非 `ok` 的占比是被测服务最先该看的告警 |
| `robot.session.late_response{msg}` | Counter | Call 已经超时或放弃之后才到的应答，即 seq 非 0 且没有等待者。这类应答直接丢弃，不当推送分发。持续增长说明被测服务的应答慢于剧本超时 |
| `robot.runner.scenario.cost{profile,run,scenario,result}` | Histogram | 一次场景执行的全程耗时，`result` 取 `ok` / `error` / `canceled`。loadtest 的阈值裁决从这里取 p50–p99。`run` 标签每场压测唯一，同一个 profile 连跑两场，分布互不污染。运行记录被挤出 loadtest 历史（`HistoryLimit`，缺省 20 场）时，这场的 `run` 序列随之删除 |
| `robot.runner.scenario.total{profile,run,scenario,result}` | Counter | 场景执行结果计数，是 error_rate 的分子和分母 |
| `robot.runner.target` / `robot.runner.online{profile,run,scenario}` | Gauge | 目标并发和实际在线的机器人数，用来看 Stages 升降有没有按预期跟上 |
| `robot.loadtest.active{profile}` | Gauge | 这个 profile 有没有活跃的 run。loadtest 同一时间只允许一个活跃 run，这个 Gauge 把这条约束显示出来 |

### 实体定时器（infra/base/timer、framework/nest/entitytimer）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `timer.invalid_dropped_total` | Counter | 正常 Tick 删掉的存量非法节点，非法指 id、type 或 deadline 不合法。加载时只打 Warn 并标记待清理，到 Tick 时才发宿主 ChangeDelete。事务回滚后重建可能再计一次，所以它不是去重后的记录数 |
| `timer.unhandled_dropped_total{kind}` | Counter | 到期时因为类型没有注册 handler 而删掉的定时器节点，`kind` 是类型号。**基线应为零**。非零说明存储里还有某种已下线或漏注册类型的节点，它们到期时被丢弃。每次删除另打一条 Warn `timer: dropped a due timer with no handler registered for its type`。宿主加载时，每种这样的存量类型告警一次：`timer: stored timers have no handler registered for their type`。宿主事务回滚后重试同一次 Tick 会再计一次 |
| `entitytimer.delivered_total{driver}` | Counter | 实体持久定时器驱动投递出去的 Tick 消息。`driver` 是生成组件的驱动名，例如 `player.timer`。只有已加载实例的最早期限到了才投递，不随在线人数增长 |
| `entitytimer.redelivered_total{driver}` | Counter | 其中因为上次投递之后没收到实例的提交报告而重投的，等待时间缺省 10s。**基线应接近零**。持续增长说明 Tick handler 在报错、回滚，或提交被拒 |
| `entitytimer.deliver_failed_total{driver}` | Counter | Tick 准入失败，例如队列满、引擎停止中。这一轮投递就此结束，整个 Driver 1s 后重试 |
| `entitytimer.dropped_total{driver}` | Counter | 到期时发现实例已卸载、已删档，或已被同 ID 的新实例取代，因此丢弃、不投递的条目。驱动不会唤醒不在内存里的实体 |
| `entitytimer.pending{driver}` | Gauge | 索引里等待到期的实例数，含已投递、等待报告的 |
| `entitytimer.overdue_ms{driver}` | Gauge | 每轮投递之后，堆顶条目超过期限多久，单位毫秒，未到期为 0。单个 Driver 的上限是 `BatchLimit / BatchInterval`，缺省每秒 12,800 条。**持续上升要告警**：到期速率超过了预算，或 Nest 准入跟不上 |

### 实体心跳（gameplay/heartbeat）

标签 `driver` 是 `heartbeat.Config.Name`，一个 Nest 引擎一个驱动。驱动在内部计数，每秒刷一次进注册表。拍率再高，热路径上也不写注册表。

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `heartbeat.delivered_total{driver}` | Counter | 交给 Nest 的拍。每拍每个到期的登记算一个目标，不合并。批量作业里的目标和单目标 `Dispatch` 都算，准入被拒的不算。批量作业里因冲突转成单目标的拍不另计 |
| `heartbeat.executed_total{driver}` | Counter | 执行了回调的拍。它和 `delivered_total` 的差，是执行时按规则丢弃的拍（见 `dropped_total`）加上还在队列里的拍 |
| `heartbeat.skipped_total{driver,reason}` | Counter | 跳过的拍。`inflight`：上一拍还没执行完。`queue_full`：快池准入满，含 Nest 批量作业里同 ID 冲突转单目标后被拒。`rejected`：其他准入失败，例如引擎停止中。**基线应为零**；持续增长说明实体所在的 worker 跟不上，或回调太慢。同时打限频 Warn `heartbeat: beats skipped`，缺省 10s 一条，汇总间隔内的计数，并带一个样本实体 |
| `heartbeat.stalled_total{driver}` | Counter | 在途超过 `StallAfter`、被视为丢失而重投的拍。`StallAfter` 缺省 10s，同一个登记连续卡住时翻倍。**基线应为零**。非零说明 Nest 在执行 handler 之前放弃了消息，例如 Remote 写准入被拒、准入后卸载且重载失败；或者 worker 排队超过了 10s。同样计入上面的 Warn |
| `heartbeat.dropped_total{driver,reason}` | Counter | 按规则丢弃、不执行回调的拍，不打日志。各个 `reason` 见下表 |
| `heartbeat.stopped_total{driver,reason}` | Counter | 框架自动停掉的登记。`remote_shared`：Remote 托管实体进入了共享模式，共享模式不允许挂心跳。同时打 Warn `heartbeat: registrations stopped because their Remote entity entered shared mode`，按 `WarnInterval` 限频，缺省 10 秒一条，带间隔内停掉的个数和一个样本实体。非零说明有组件给会进入共享模式的 Remote 实体挂了心跳，这类实体应改由业务层驱动 |
| `heartbeat.registered{driver}` | Gauge | 正在跳的登记数，即启动已生效的登记 |

`heartbeat.dropped_total` 的 `reason`：

- `removed`：实例已卸载或删档。驱动随即撤销这个实例的全部登记，每个登记至多计一次
- `stale`：实例已被同 ID 的新实例取代、已 OnDestroy，或登记已 `Close`。卸载窗口里旧实例的拍到达新实例、换场景重建后旧登记的在途拍，都计在这里
- `not_loaded`：实例还没发布
- `stopped`：停止生效之后才到达
- `not_owner`：Remote 托管实体，本进程不是独占拥有方
- `duplicate`：这一代投递已经结算或正在执行：卡住重投后，同一代的另一份已经执行、被拒或被批量作业交回。下一拍投出之后才到的旧重投和旧交回也计在这里。只计数，不执行回调，也不动下一拍的在途状态

移动和动作（`gameplay/movement`、`actionflow.BeatRunner`）没有自己的指标，都计在上面这组里：

- 每个组的当前动作需要周期 tick 时，有一个 `"actionflow/<组号>"` 登记。移动中的实体只有移动组这一个。
- 配了周期落库的实体，在场景里有一个 `"map.save"` 登记。
- `registered` 随动作开始、结束涨落，空闲实体不计。

指标不带登记名标签，以保持低基数。要按登记名排查，看限频 Warn 里的样本字段 `sample_registration`。

换场景重建行为组件时（`Behavior.Close` / `Controller.Close` → `Reg.Close`），旧登记离开、新登记加入，`registered` 不变。旧登记已经在队列里的拍计 `dropped{reason="stale"}`。

组件漏调 `Host.OnDestroy` 时，实例已移除的登记会在到期时被驱动撤销，计一次 `dropped{reason="removed"}`（每个登记至多一次），之后 `registered` 随之减少。

### 动作（gameplay/actionflow，可选）

这组指标只由 `actionflow.BehaviorConfig.Metrics` 为 true 的 Behavior 写，缺省关闭。每个动作开始、结束各写一次注册表。标签 `kind` 是动作种类编号（uint8，有界）。`status` 取 `idle` / `running` / `success` / `failed` / `canceled` / `expired`。

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `actionflow.actions.started_total{kind}` | Counter | 成为组的当前动作的次数，含 Start 即完成的瞬时动作 |
| `actionflow.actions.ended_total{kind,status}` | Counter | 结束的动作，按结束状态分。从未启动就被丢弃的排队项和被拒绝的延后 Start 也计在内，所以可以多于 `started_total` |
| `actionflow.actions.running` | Gauge | 此刻作为某组当前动作的动作数，所有打开指标的 Behavior 合计。实体卸载时，`Behavior.OnDestroy` 结束在途动作并把它减回来。组件要在实体的 `OnDestroy` 里调它，生成的 `BehaviorComponent` 和 game-demo 已经调了。只升不降说明有动作卡住（不结束，或组被冻结后没有解冻），或某个组件漏调了 `OnDestroy` |

### 服务事件（wiring 下的服务 Mod 与 service）

生成工程里，每个托管服务默认用 `servicemetrics.NewMetricsReporter("<服务名>")` 上报事件。它写在 `services/<svc>/collaborators.go` 的 `Metrics()` 里。事件写进进程的 metrics 注册表，经 ops `/metrics` 导出。

要关掉，有两种办法：

- 配置 `service_metrics.enabled: false`。所有 Wiring 服务 Mod 在 Init 时就不再把 Reporter 交给服务。
- 在 collaborators 里让 `Metrics()` 返回 nil。

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `service.accepted.total{service,op}` | Counter | 完成并改了状态的操作 |
| `service.refused.total{service,op,reason}` | Counter | 因业务原因拒绝的操作，例如限额、权限、过期令牌。基础设施故障不计在这里 |
| `service.replayed.total{service,op}` | Counter | 由幂等记录直接回答、没有再执行的请求。上升说明传输在重投 |
| `service.dropped.total{service,op}` | Counter | 按保留期或上限丢弃、清扫掉的条数，按条数累加。session 的 `op="run.swept"` 是每次清扫处理的 run 数 |
| `service.conflict.total{service,op}` | Counter | CAS 重试耗尽，说明同一逻辑键有争用 |
| `service.depth{service,name[,key]}` | Gauge | 当前大小。match 的队列长度是 `name="queue"`，`key` 是 `Queue.Key()`，形如 `{<Mode>:<人数段>}:<Partition>`。rank 的看板大小是 `name="board"`，`key` 是 `Board.ID` |

#### 控制基数

`service`、`op`、`reason`、`name` 都是代码里的常量或枚举。`key` 是调用方给的对象标识，**队列的 Partition 和看板 ID 必须是有限枚举**，例如区服、模式、看板种类。不要把玩家、公会或场次 ID 拼进去。

默认 Reporter 不会替你删序列。注册表提供 `metrics.DeleteSeries(name, match)`，由对象的拥有者在销毁对象时调用。loadtest 的 `run` 序列就是这样随运行记录一起删除的。

`service.depth` 每个指标最多 2048 条序列。超过之后，新组合被丢弃，并计 `obs.series.dropped{metric="service.depth"}`。

看板的 scope 和 season 不进 `key`。同一种看板的不同 scope 共用一条序列，读到的是最近一次 Page 的那个。

默认 Reporter 不加按运行、按请求或按实体变化的标签。项目自己写的 Reporter 如果不实现 `servicemetrics.KeyedReporter`，深度事件会以 `Depth("queue.<key>")` 的形状到达，由它自己决定怎么拆。

### 持久化与实体迁移（framework/dataengine）

| 指标 | 类型 | 说明 |
| --- | --- | --- |
| `dataengine.load.skipped.total{resource}` | Counter | 非 strict 载入模板因为无法解码而跳过的行数。**基线应为零**。持续增长说明字段改名或编解码变更正在让整张表静默加载不全。strict 模板会直接失败，非 strict 只会跳过，所以这条曲线是唯一的信号 |
| `dataengine.aggregate.dao_filled.total{kind,collection}` | Counter | 冷加载时，一个实体的部分 DAO 没有文档、也没有墓碑，缺的 DAO 按初值补上的次数。同时打 WARN，带 kind、实体 ID 和集合名。补上的 DAO 由这个实体的下一笔持久提交写出。给已有的 kind 新增 DAO 之后，每个存量实体第一次加载各计一次，随后归零，这是正常的。**其他时候非零要人核对**：没有新增 DAO 时同一个集合在增长，或者同一个实体反复出现，说明有丢写、误删或投影缺口。详见 [DataEngine 手册](../core/dataengine.md)的“冷加载与 schema”一节 |
| `dataengine.dao.unknown_stored_key.total{dao}` | Counter | 生成 DAO 冷加载时，库里文档有、持久文档结构体里没有的键，每出现一次计一次。标签只有 DAO 类型名；键名只写在 WARN 日志里，每个进程、每个 DAO、每个键一次。**基线应为零**。非零说明字段改了名却没保留 `bson` 名、删了字段，或改成了 nopersist。这个键不会再被读取，下一次整文档写回会删除它。要保留数据，给字段写上原来的 `bson` 名，或者先按 [Schema 迁移](schema-migration.md)离线迁移 |
| `dataengine.effect_consumer.handled_total{consumer,result}` | Counter | 业务 effect 消费者（`wiring/dataengine` 的 `SubscribeEffects`）每次投递的结论，`consumer` 是 durable 名。reliable 消费者的 `result` 见下方“effect 消费结论”。Workers > 1 时 handler 在派发它的 goroutine 里跑，计数时刻是 handler 返回时，在结算之前 |
| `dataengine.effects.best_effort_total{result}` | Counter | best_effort effect（`nest.EffectBestEffort`）的发送结论。`published`：已交给 core NATS。`dropped`：发送队列（`dataengine.effects.best_effort_queue`）满，丢弃。`failed`：发布出错。`stopped`：进程正在停机。`unavailable`：本进程没有 NATS 客户端。除 `published` 外，每一条都是一次已持久的变更没有通知出去。按契约这类通知至多一次，丢了就丢了，不重试。持续增长时，查 NATS 连接和消费方速度 |
| `dataengine.entity_unload.total{result}` | Counter | 运维命令 `entity.unload` 每次执行的结论。`unloaded`：已卸载。`not_resident`：实体不在内存里，什么也没做。`resident`：实体是 `lifetime=resident` 而命令没带 force，被拒绝。`busy`：持有实体的事务在 timeout 内没结束、另一次卸载正在进行，或 Remote 所有权不稳定。`timeout`：在途投影没在 timeout 内完成。`failed`：其他错误，例如非持久实体、Runtime 不可用。只有运维手动触发，平时只会零星出现 |
| `dataengine.entity_unload.admission_rejected.total` | Counter | 卸载屏障在 WAL 准入处拒绝的写事务数，调用方拿到可重试的 `ErrEntityUnloading`。只有卸载期间写这个实体的请求才会计入，所以正常只在 `entity.unload` 前后零星出现。持续增长说明卸载卡在投影上 |
| `dataengine.entity_handoff.total{result}` | Counter | 交出实体（`Runtime.HandOffEntity`，单个玩家换服时源服一侧）每次调用的结论。`handed_off`：已交出。`already`：实体已经处于交出状态，幂等返回同一份交出。`busy`：持有实体的事务在期限内没结束，或同一实体上另一次交出、卸载、Release 正在进行。`timeout`：在途投影或 WAL checkpoint 没在期限内完成。`failed`：其他错误，例如非持久实体、不是完整的 Entity ID、Remote 托管实体、Runtime 不可用、被停机打断。只在换服时出现；`timeout` 增多时，查投影积压和 Mongo |
| `dataengine.entity_handoff.admission_rejected.total` | Counter | 交出屏障在 WAL 准入处拒绝的写事务数。调用方拿到 `ErrEntityHandedOff`，这个错误不可重试。正常接近 0，因为业务准入应该先把请求退回，或指到实体当前绑定的服。持续增长说明有入口没经过业务准入，就在已交出的实体上写，例如 GM、定时器、迟到的 saga 步骤 |
| `dataengine.entity_handoff.held` | Gauge | 本进程当前保持着交出屏障、尚未 `Release` 的实体数。屏障只在内存里，进程重启后归零。换了服的玩家不回来，就一直计着，所以它随换服次数增长是预期的 |
| `dataengine.entity_copy.total{result}` | Counter | 搬档（`Runtime.CopyHandedOffEntity`）：rehome 换服时，把交出实体的 `dbscope=sid` 文档复制到目标服的库。`ok`：成功。`conflict`：目标库已有别的版本，没有覆盖，留给运维处理。`not_handed_off`：实体不在交出状态。`failed`：其他错误 |
| `dataengine.entity_copy_drop.total` | Counter | `Runtime.DropEntityCopy` 按版本条件删掉的文档份数，包括提交后删掉的源库文档和中止时删掉的目标副本 |
| `dataengine.local_preload_total{kind,result}` | Counter | 本地实体起服预加载（`Runtime.PreloadLocalEntities`，`preload=startup`）每个实体的结果。`ok`：已加载。`deleted`：遇到墓碑。`missing`：枚举之后已不在库里。`error`：加载失败，留给按需加载，同时记 ERROR 日志。`skipped`：准入检查否决、不加载，例如 rehome 认出的、已迁走玩家的旧档 |
| `dataengine.resident_reload_total{kind,reason,result}` | Counter | 框架把 `lifetime=resident` 的实体重新载入内存。`reason` 取 `refresh`（运维 `entity.unload force=true`，即 `Runtime.RefreshEntity`）或 `handoff_release`（常驻实体的交出被解除）。`result` 取 `ok` 或 `error`；`error` 时同时记 ERROR，实体在下一次访问时冷加载 |
| `entity.resident_unload_refused_total{kind}` | Counter | 只从内存卸载 `lifetime=resident` 实体的调用被拒绝的次数，错误是 `entity.ErrEntityResident`，同时打 WARN。来源包括业务的空闲卸载、`ManagerAccess.Unload`、不带 force 的运维卸载 |
| `dataengine.startup_drain_retry_total` | Counter | 启动排空失败后，在启动期限（`dataengine.startup_timeout`）内退避重试的次数，同时打 WARN。启动排空是把 WAL 里未投影的记录写进 Mongo。重启时偶尔出现是正常的，原因见表后说明。期限到了仍失败，启动就失败，按 WARN 里的错误排查 |

#### effect 消费结论

reliable 消费者的 `result`：

- `ok`：回执已提交
- `duplicate`：读到已有回执，跳过
- `retry`：handler 失败，nak 后重投。持续增长说明下游不可用。耗尽 MaxDeliver 后由 `nats.jetstream.terminal.total{reason="max_deliver"}` 计
- `poison`：毒消息，直接 Term。包括 handler 返回 `PoisonEffect`、信封解不开、同一个 EffectID 内容不同。**非零要人核对**：那个 effect 已被丢弃，ERROR 日志里点名了 durable 和流序号

best_effort 消费者（`EffectConsumer.Delivery` 为 best_effort）没有 inbox，也不重投。它的 `result`：

- `ok`：handler 处理成功
- `failed`：handler 出错或 panic。只记日志，这条通知就此丢失
- `poison`：信封解不开
- `stopped`：订阅已停之后才到达

#### 启动排空重试的来源

被 kill -9 的进程会留下投影事务，这些事务一直持锁，直到 Mongo 的 `transactionLifetimeLimitSeconds` 到期才被回收。服务端每半个参数周期扫一次，所以最晚要 1.5 倍参数时间。在这之前重启，启动排空会撞上这些锁并重试。[Saga 契约参考](../core/saga-reference.md)的“进程被强杀时遗留的 Mongo 事务”一节有完整说明。

### 全部源码指标索引

上面各小节按场景讲指标。这张表按名字列出源码里的指标和写入位置，用来查量纲、标签和触发条件。

读表时注意：

- 名字是注册表里的写法。导出到 Prometheus 时点号变成下划线，Counter 会补上 `_total`。
- Gauge 是当前值，不要对它做 `rate`。
- 标签都是有界的，具体取哪些值，看来源列的写入点。
- 来源标了 (template) 的，写在模块或 demo 的模板里，生成进工程以后才有。

| 指标 | 类型 | 来源 |
| --- | --- | --- |
| `actionflow.actions.ended_total` | Counter | `gameplay/actionflow/behavior.go:IncCounter` |
| `actionflow.actions.running` | Gauge | `gameplay/actionflow/behavior.go:AddGauge` |
| `actionflow.actions.started_total` | Counter | `gameplay/actionflow/behavior.go:IncCounter` |
| `admin.execute.total` | Counter | `infra/observe/admin/admin.go:IncCounter` |
| `alliance.guard_finish_lost_total` | Counter | `modules/alliance/files/internal/rpc/alliance/guard.go.tmpl` (template) |
| `alliance.guard_healed_total` | Counter | `modules/alliance/files/internal/rpc/alliance/guard.go.tmpl` (template) |
| `alliance.member_notice_lost_total` | Counter | `modules/alliance/files/internal/rpc/alliance/guard.go.tmpl` (template) |
| `alliance.war_ack_retry_total` | Counter | `modules/alliance/files/internal/rpc/alliance/war.go.tmpl` (template) |
| `admin.http_refused.total` | Counter | `infra/observe/ops/server.go:IncCounter` |
| `app.business_time.advance_failed.total` | Counter | `framework/app/business_time.go:IncCounter` |
| `bus_dead_letter_purge_total` | Counter | `infra/network/bus/bus.go:IncCounter` |
| `bus_dead_letter_requeue_total` | Counter | `infra/network/bus/bus.go:IncCounter` |
| `bus_dead_letter_total` | Counter | `infra/network/bus/bus.go:IncCounter` |
| `bus_dispatch_drop_total` | Counter | `infra/network/bus/bus.go:IncCounter` |
| `bus_dispatch_duration` | Duration | `infra/network/bus/bus.go:ObserveDuration` |
| `bus_dispatch_total` | Counter | `infra/network/bus/bus.go:IncCounter` |
| `bus_duplicate_total` | Counter | `infra/network/bus/bus.go:IncCounter` |
| `bus_rpc_call_total` | Counter | `infra/network/bus/jetstream_rpc.go:IncCounter` |
| `bus_rpc_consumer_delivery` | Gauge | `infra/network/bus/jetstream_rpc.go:SetGauge` |
| `bus_rpc_in_progress_failures_total` | Counter | `infra/network/bus/jetstream_rpc.go:IncCounter` |
| `bus_rpc_pending` | Gauge | `infra/network/bus/jetstream_rpc.go:SetGauge` |
| `bus_rpc_pending_requests` | Gauge | `infra/network/bus/jetstream_rpc.go:SetGauge` |
| `bus_rpc_request_total` | Counter | `infra/network/bus/jetstream_rpc.go:IncCounter` |
| `cache.layered.backfill_failed.total` | Counter | `framework/cache/layered.go:IncCounter` |
| `configdata.reload.total` | Counter | `wiring/configdata/configdata.go:IncCounter` |
| `configdata.rollback.total` | Counter | `wiring/configdata/configdata.go:IncCounter` |
| `configdata.version` | Gauge | `wiring/configdata/configdata.go:SetGauge` |
| `dataengine.aggregate.dao_filled.total` | Counter | `framework/dataengine/engine/entity_repository.go:IncCounter` |
| `dataengine.dao.unknown_stored_key.total` | Counter | `framework/dataengine/stored_keys.go:IncCounter` |
| `dataengine.effect_consumer.handled_total` | Counter | `wiring/dataengine/effects.go:IncCounter` |
| `dataengine.effects.best_effort_total` | Counter | `wiring/dataengine/effects_best_effort.go:IncCounter` |
| `dataengine.entity_handoff.admission_rejected.total` | Counter | `framework/dataengine/engine/entity_handoff.go:IncCounter` |
| `dataengine.entity_handoff.held` | Gauge | `framework/dataengine/engine/entity_handoff.go:SetGauge` |
| `dataengine.entity_handoff.total` | Counter | `framework/dataengine/engine/entity_handoff.go:IncCounter` |
| `dataengine.entity_unload.admission_rejected.total` | Counter | `framework/dataengine/engine/entity_unload.go:IncCounter` |
| `dataengine.entity_unload.total` | Counter | `framework/dataengine/engine/entity_unload.go:IncCounter` |
| `dataengine.entity_copy.total` | Counter | `framework/dataengine/engine/entity_copy.go:IncCounter` |
| `dataengine.entity_copy_drop.total` | Counter | `framework/dataengine/engine/entity_copy.go:IncCounter` |
| `dataengine.local_preload_total` | Counter | `framework/dataengine/engine/local_preload.go:IncCounter` |
| `dataengine.resident_reload_total` | Counter | `framework/dataengine/engine/entity_unload.go:IncCounter` |
| `dataengine.startup_drain_retry_total` | Counter | `framework/dataengine/engine/runtime.go:IncCounter` |
| `dataengine.load.skipped.total` | Counter | `framework/dataengine/load.go:IncCounter` |
| `dataengine.outbox.oldest_age_ms` | Gauge | `framework/dataengine/engine/outbox_worker.go:SetGauge` |
| `dataengine.outbox.age_at_publish` | Histogram | `framework/dataengine/engine/outbox_worker.go:ObserveHistogram` |
| `dataengine.outbox.publish_duration` | Histogram | `framework/dataengine/engine/outbox_worker.go:ObserveHistogram` |
| `dataengine.outbox.pending` | Gauge | `framework/dataengine/engine/outbox_worker.go:SetGauge` |
| `dataengine.projection.pending` | Gauge | `framework/dataengine/engine/projector.go:SetGauge` |
| `dataengine.projector.parallel_window.lanes.total` | Counter | `framework/dataengine/engine/projector_parallel.go:IncCounter` |
| `dataengine.projector.parallel_window.records.total` | Counter | `framework/dataengine/engine/projector_parallel.go:IncCounter` |
| `dataengine.projector.parallel_window.total` | Counter | `framework/dataengine/engine/projector_parallel.go:IncCounter` |
| `dataengine.projector.parallel_window.truncated.total` | Counter | `framework/dataengine/engine/projector_parallel.go:IncCounter` |
| `dataengine.projector.remote_publication_deferred.total` | Counter | `framework/dataengine/engine/mongo_projection.go:IncCounter` |
| `entity.count` | Gauge | `framework/statslog/statslog.go:SetGauge` |
| `entity.count_by_category` | Gauge | `framework/statslog/statslog.go:publishCounts` |
| `entity.count_by_kind` | Gauge | `framework/statslog/statslog.go:publishCounts` |
| `entity.resident_unload_refused_total` | Counter | `framework/entity/resident.go:IncCounter` |
| `entity.unload_resync.backlog` | Gauge | `framework/entity/unload_resync.go:SetGauge` |
| `entitysync.interest.budget_stop.total` | Counter | `framework/sync/entitysync/policy/interest_queue.go:IncCounter` |
| `entitysync.interest.log_backlog` | Gauge | `framework/sync/entitysync/policy/interest_queue.go:SetGauge` |
| `entitysync.interest.policy_duration` | Histogram | `framework/sync/entitysync/policy/interest_queue.go:ObserveHistogram` |
| `entitysync.interest.settle_duration` | Histogram | `framework/sync/entitysync/policy/interest_queue.go:ObserveHistogram` |
| `entitysync.self_view.stranded_players` | Gauge | `wiring/selfsync/selfsync.go:SetGauge` |
| `entitysync_drain_remaining_entries` | Gauge | `framework/sync/entitysync/drain.go:SetGauge` |
| `entitysync_drain_timeout_total` | Counter | `framework/sync/entitysync/drain.go:IncCounter` |
| `entitysync_durability_gate_deferred_total` | Counter | `framework/sync/entitysync/flush.go:IncCounter` |
| `entitysync_flush_duration` | Histogram | `framework/sync/entitysync/flush.go:ObserveHistogram` |
| `entitysync_frames_admitted_total` | Counter | `framework/sync/entitysync/flush.go:IncCounter` |
| `entitysync_full_captures_total` | Counter | `framework/sync/entitysync/flush.go:IncCounter` |
| `entitysync_interest_apply_duration` | Histogram | `framework/sync/entitysync/policy/interest_queue.go:ObserveHistogram` |
| `entitysync_interest_fact_backlog` | Gauge | `framework/sync/entitysync/policy/interest_queue.go:SetGauge` |
| `entitysync_interest_limited_views` | Gauge | `framework/sync/entitysync/policy/interest_over_limit.go:SetGauge` |
| `entitysync_interest_over_limit_total` | Counter | `framework/sync/entitysync/policy/interest_over_limit.go:IncCounter` |
| `entitysync_interest_retry_stalled_total` | Counter | `framework/sync/entitysync/policy/interest_queue.go:IncCounter` |
| `entitysync_interest_room_refused_total` | Counter | `framework/sync/entitysync/policy/interest_queue.go:IncCounter` |
| `entitysync_interest_room_waiting` | Gauge | `framework/sync/entitysync/policy/interest_queue.go:SetGauge` |
| `entitysync_interest_room_waiting_subjects` | Gauge | `framework/sync/entitysync/policy/interest_queue.go:SetGauge` |
| `entitysync_interest_settle_delay` | Histogram | `framework/sync/entitysync/policy/interest_queue.go:ObserveHistogram` |
| `entitysync_interest_view_limit_rejected_total` | Counter | `framework/sync/entitysync/policy/view.go:IncCounter` |
| `entitysync_interest_view_rejected_total` | Counter | `framework/sync/entitysync/policy/interest.go:IncCounter` |
| `entitysync_over_limit_deferred_total` | Counter | `framework/sync/entitysync/over_limit.go:IncCounter` |
| `entitysync_over_limit_waiting` | Gauge | `framework/sync/entitysync/over_limit.go:SetGauge` |
| `entitysync_sessions_lost_total` | Counter | `framework/sync/entitysync/subscriptions.go:IncCounter` |
| `entitysync_subscriber_limit_refused_total` | Counter | `framework/sync/entitysync/subscriptions.go:IncCounter` |
| `entitytimer.deliver_failed_total` | Counter | `framework/nest/entitytimer/driver.go:IncCounter` |
| `entitytimer.overdue_ms` | Gauge | `framework/nest/entitytimer/driver.go:SetGauge` |
| `entitytimer.delivered_total` | Counter | `framework/nest/entitytimer/driver.go:IncCounter` |
| `entitytimer.dropped_total` | Counter | `framework/nest/entitytimer/driver.go:IncCounter` |
| `entitytimer.pending` | Gauge | `framework/nest/entitytimer/driver.go:SetGauge` |
| `entitytimer.redelivered_total` | Counter | `framework/nest/entitytimer/driver.go:IncCounter` |
| `heartbeat.delivered_total` | Counter | `gameplay/heartbeat/observe.go:incCounter` |
| `heartbeat.dropped_total` | Counter | `gameplay/heartbeat/observe.go:incCounter` |
| `heartbeat.executed_total` | Counter | `gameplay/heartbeat/observe.go:incCounter` |
| `heartbeat.registered` | Gauge | `gameplay/heartbeat/observe.go:SetGauge` |
| `heartbeat.skipped_total` | Counter | `gameplay/heartbeat/observe.go:incCounter` |
| `heartbeat.stalled_total` | Counter | `gameplay/heartbeat/observe.go:incCounter` |
| `failurelog_append_total` | Counter | `infra/observe/failurelog/failurelog.go:IncCounter` |
| `failurelog_degraded_total` | Counter | `infra/observe/failurelog/failurelog.go:IncCounter` |
| `failurelog_delete_total` | Counter | `infra/observe/failurelog/failurelog.go:IncCounter` |
| `failurelog_purge_total` | Counter | `infra/observe/failurelog/failurelog.go:IncCounter` |
| `failurelog_trim_total` | Counter | `infra/observe/failurelog/failurelog.go:IncCounter` |
| `login.notice_dropped_total{reason}` | Counter | `modules/login/files/game/modules/login/login_active.go.tmpl` (template) |
| `lockstep.catchup.frames.total` | Counter | `framework/sync/lockstep/match.go:IncCounter` |
| `lockstep.catchup.unservable.total` | Counter | `framework/sync/lockstep/match.go:IncCounter` |
| `lockstep.desync.total` | Counter | `framework/sync/lockstep/match.go:IncCounter` |
| `lockstep.snapshot.bytes.total{transfer}` | Counter | `framework/sync/lockstep/snapshot.go:IncCounter`（`transfer` 为 `recovery` / `download`） |
| `lockstep.snapshot.failed.total{reason,transfer}` | Counter | `framework/sync/lockstep/match.go:IncCounter`、`framework/sync/lockstep/snapshot.go:IncCounter`（`reason` 为 `unavailable` / `too_large` / `invalid` / `abandoned` / `expired` / `detached`；`transfer` 为 `recovery` / `download`） |
| `lockstep.snapshot.total{reason}` | Counter | `framework/sync/lockstep/snapshot.go:IncCounter`（`reason` 为 `out_of_window` / `over_threshold` / `mode_snapshot` / `host_forced` / `background_download`） |
| `lockstep.frame.total` | Counter | `framework/sync/lockstep/match.go:IncCounter` |
| `lockstep.input.late.total` | Counter | `framework/sync/lockstep/match.go:IncCounter` |
| `lockstep.input.rejected.total` | Counter | `framework/sync/lockstep/match.go:IncCounter` |
| `log.rotate_failures` | Counter | `infra/observe/log/rotation.go:IncCounter` |
| `log.write_errors` | Counter | `infra/observe/log/log.go:IncCounter` |
| `manager.start.duration` | Histogram | `framework/manager/engine.go:ObserveHistogram` |
| `manager.started` | Gauge | `framework/manager/engine.go:SetGauge` |
| `mongo.ensure_index.election_retries.total` | Counter | `infra/storage/mongo/driver/collection.go:IncCounter` |
| `nats.jetstream.consumer_create_retry.total` | Counter | `infra/network/nats/driver/jetstream.go:IncCounter` |
| `nats.jetstream.settle_failures.total` | Counter | `infra/network/nats/driver/jetstream.go:IncCounter` |
| `nats.jetstream.terminal.total` | Counter | `infra/network/nats/driver/jetstream.go:IncCounter` |
| `nats.rpc.callback.latency` | Histogram | `infra/network/nats/driver/rpc.go:ObserveHistogram` |
| `nats.rpc.completed.total` | Counter | `infra/network/nats/driver/rpc.go:IncCounter` |
| `nats.rpc.pending` | Gauge | `infra/network/nats/driver/rpc.go:AddGauge` |
| `nats.rpc.queue_rejected.total` | Counter | `infra/network/nats/driver/rpc.go:IncCounter` |
| `nats.rpc.started.total` | Counter | `infra/network/nats/driver/rpc.go:IncCounter` |
| `nats.subscription.handler_panic.total` | Counter | `infra/network/nats/driver/client.go:IncCounter` |
| `nest.dispatch.cost` | Duration | `framework/nest/trace.go:ObserveDuration` |
| `nest.dispatch.delayed_messages` | Gauge | `framework/nest/dispatcher.go:SetGauge` |
| `nest.dispatch.short_continuations` | Gauge | `framework/nest/dispatcher.go:SetGauge` |
| `nest.dispatch.queue_len` | Gauge | `framework/nest/dispatcher.go:SetGauge` |
| `nest.dispatch.remote.total` | Counter | `framework/nest/trace.go:IncCounter` |
| `nest.dispatch.requeue.total` | Counter | `framework/nest/group_transition.go:IncCounter` |
| `nest.dispatch.io_reroute.total` | Counter | `framework/nest/dispatch_queue.go:IncCounter` |
| `nest.dispatch.slow_trace_suppressed` | Counter | `framework/nest/trace.go:IncCounter` |
| `nest.dispatch.try_batch.converted.total` | Counter | `framework/nest/try_batch.go:IncCounter` |
| `nest.dispatch.try_batch.cost` | Duration | `framework/nest/try_batch.go:ObserveDuration` |
| `nest.dispatch.try_batch.executed.total` | Counter | `framework/nest/try_batch.go:IncCounter` |
| `nest.dispatch.try_batch.failed.total` | Counter | `framework/nest/try_batch.go:IncCounter` |
| `nest.dispatch.try_batch.handed_back.total` | Counter | `framework/nest/try_batch.go:IncCounter` |
| `nest.dispatch.total` | Counter | `framework/nest/trace.go:IncCounter` |
| `nest.dispatch.worker_num` | Gauge | `framework/nest/dispatcher.go:SetGauge` |
| `nest.entity_group.transition.total` | Counter | `framework/nest/group_transition.go:IncCounter` |
| `nest.handler.lock_hold` | Duration | `framework/nest/trace.go:ObserveDuration` |
| `nest.handler.lock_hold.slow.total` | Counter | `framework/nest/trace.go:IncCounter` |
| `nest.pipelined.async_total` | Counter | `framework/nest/pipelined_completion.go:IncCounter` |
| `nest.pipelined.durable_wait` | Duration | `framework/nest/execution.go:ObserveDuration` |
| `nest.remote.deferred_after_commit_error_total` | Counter | `framework/nest/msg.go:IncCounter` |
| `nest.remote.post_commit_without_outcome_total` | Counter | `framework/nest/msg.go:IncCounter` |
| `nest.stage.duration` | Duration | `framework/nest/trace.go:ObserveDuration` |
| `nest.trace.cost` | Duration | `framework/nest/trace.go:ObserveDuration` |
| `nest.trace.events.total` | Counter | `framework/nest/trace.go:IncCounter` |
| `nestwal.append.total` | Counter | `framework/nestwal/wal.go:IncCounter` |
| `nestwal.batch.total` | Counter | `framework/nestwal/wal.go:IncCounter` |
| `nestwal.bytes.total` | Counter | `framework/nestwal/wal.go:IncCounter` |
| `nestwal.disk.bytes` | Gauge | `framework/nestwal/wal.go:SetGauge` |
| `nestwal.fsync.duration` | Duration | `framework/nestwal/wal.go:ObserveDuration` |
| `nestwal.pending.tickets` | Gauge | `framework/nestwal/wal.go:SetGauge` |
| `nestwal.recovery.tail_truncated.bytes` | Counter | `framework/nestwal/wal.go:IncCounter` |
| `nestwal.recovery.tail_truncated.total` | Counter | `framework/nestwal/wal.go:IncCounter` |
| `nestwal.reject.total` | Counter | `framework/nestwal/wal.go:IncCounter` |
| `obs.series.dropped` | Counter | `infra/observe/metrics/metrics.go:Metric literal` |
| `player.sync.push_refused.total` | Counter | `wiring/selfsync/selfsync.go:IncCounter` |
| `player.sync.session_lost_disconnect.total` | Counter | `wiring/selfsync/selfsync.go:IncCounter` |
| `player_tcp_auth_failure_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_connection_rejected_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_connections` | Gauge | `infra/network/gateway/tcp.go:AddGauge` |
| `player_tcp_dispatch_duration` | Duration | `infra/network/gateway/tcp.go:ObserveDuration` |
| `player_tcp_dispatch_error_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_dispatch_timeout_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_frame_error_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_outbound_budget_exhausted_total` | Counter | `infra/network/gateway/tcp_session.go:IncCounter` |
| `player_tcp_outbound_overflow_total` | Counter | `infra/network/gateway/tcp_session.go:IncCounter` |
| `player_tcp_push_closed_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_push_error_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_push_no_session_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_push_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_rate_limited_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_session_closed_callback_panics_total` | Counter | `infra/network/gateway/tcp_runtime.go:IncCounter` |
| `player_tcp_session_closed_dropped_total` | Counter | `infra/network/gateway/tcp_runtime.go:IncCounter` |
| `player_tcp_websocket_rejected_total` | Counter | `infra/network/gateway/tcp.go:IncCounter` |
| `player_tcp_write_deadline_total` | Counter | `infra/network/gateway/tcp_session.go:IncCounter` |
| `player_tcp_write_error_total` | Counter | `infra/network/gateway/tcp_session.go:IncCounter` |
| `remote_entity.commit_conflict_total` | Counter | `framework/remoteentity/mongo_committer.go:IncCounter` |
| `remote_entity.deferred_outcome_error_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.deferred_outcome_not_run_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.empty_claim_total` | Counter | `framework/remoteentity/batch.go:IncCounter`、`framework/remoteentity/empty_claim.go:IncCounter` |
| `remote_entity.exclusive_admission_total` | Counter | `framework/remoteentity/batch.go:IncCounter` |
| `remote_entity.finalize_projection_timeout_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.finalize_retry_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.finalize_status_read_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.foreign_ack_skipped_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.foreign_kind_rejected_total` | Counter | `framework/remoteentity/manager.go:IncCounter` |
| `remote_entity.lock_takeover_total` | Counter | `framework/remoteentity/versioned_lock.go:IncCounter` |
| `remote_entity.outbox.scan` | Duration | `framework/remoteentity/transaction_manager.go:ObserveDuration` |
| `remote_entity.outbox.snapshots` | Duration | `framework/remoteentity/transaction_manager.go:ObserveDuration` |
| `remote_entity.outbox.mark_published` | Duration | `framework/remoteentity/transaction_manager.go:ObserveDuration` |
| `remote_entity.outbox.transaction` | Histogram | `framework/remoteentity/transaction_manager.go:ObserveHistogram` |
| `remote_entity.outbox.detached_total` | Counter | `framework/remoteentity/outbox_publish.go:IncCounter` |
| `remote_entity.outbox.takeover_total` | Counter | `framework/remoteentity/outbox_publish.go:IncCounter` |
| `remote_entity.preload_total` | Counter | `framework/remoteentity/route.go:routeMetric` |
| `remote_entity.quarantine_error_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.rejected_unload_error_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.rejected_unload_total` | Counter | `framework/remoteentity/local_runtime.go:IncCounter` |
| `remote_entity.rejected_unload_unsupported_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.release_failure_total` | Counter | `framework/remoteentity/manager.go:IncCounter` |
| `remote_entity.remote.apply_latency` | Duration | `framework/remoteentity/transaction_manager.go:ObserveDuration` |
| `remote_entity.remote.apply_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.remote.confirm_wait` | Duration | `framework/remoteentity/transaction_tracking.go:ObserveDuration` |
| `remote_entity.remote.release_latency` | Duration | `framework/remoteentity/transaction_manager.go:ObserveDuration` |
| `remote_entity.remote.interest_refresh_renewed_total` | Counter | `framework/remoteentity/interest_refresh.go:IncCounter` |
| `remote_entity.remote.interest_refresh_requests_total` | Counter | `framework/remoteentity/interest_refresh.go:IncCounter` |
| `remote_entity.remote.interest_refresh_sent_total` | Counter | `framework/remoteentity/interest_refresh.go:IncCounter` |
| `remote_entity.remote.interest_rejected_total` | Counter | `framework/remoteentity/interest.go:IncCounter` |
| `remote_entity.remote.interest_renew_refused_total` | Counter | `framework/remoteentity/snapshot_client.go:IncCounter` |
| `remote_entity.remote.prepare_latency` | Duration | `framework/remoteentity/batch.go:ObserveDuration` |
| `remote_entity.remote.prepare_total` | Counter | `framework/remoteentity/batch.go:IncCounter` |
| `remote_entity.remote.read_latency` | Duration | `framework/remoteentity/snapshot_client.go:ObserveDuration` |
| `remote_entity.remote.read_total` | Counter | `framework/remoteentity/snapshot_client.go:IncCounter` |
| `remote_entity.remote.republish_scheduled_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.remote.republish_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.remote.write_gate_wait` | Duration | `framework/remoteentity/batch.go:ObserveDuration` |
| `remote_entity.route_delete_total` | Counter | `framework/remoteentity/route.go:routeMetric` |
| `remote_entity.route_lookup_fallback_total` | Counter | `framework/remoteentity/route_store.go:IncCounter` |
| `remote_entity.route_lookup_total` | Counter | `framework/remoteentity/route_store.go:IncCounter` |
| `remote_entity.route_register_total` | Counter | `framework/remoteentity/route.go:routeMetric` |
| `remote_entity.route_renew_total` | Counter | `framework/remoteentity/route.go:routeMetric` |
| `remote_entity.snapshot_bootstrap_overflow_total` | Counter | `framework/entity/remote_snapshot.go:IncCounter` |
| `remote_entity.snapshot_bootstrap_replay_failed_total` | Counter | `framework/entity/remote_snapshot.go:IncCounter` |
| `remote_entity.snapshot_l2_tombstone_wait_total` | Counter | `framework/remoteentity/snapshot_l2.go:IncCounter` |
| `remote_entity.snapshot_push_enabled` | Gauge | `framework/remoteentity/snapshot_client.go:SetGauge` |
| `remote_entity.snapshot_replica_historic_dropped_total` | Counter | `framework/remoteentity/syncer.go:IncCounter` |
| `remote_entity.stale_reload_total` | Counter | `framework/remoteentity/batch.go:IncCounter` |
| `remote_entity.unresolved_reject_error_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.unresolved_resolved_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity.write_admission_rejected_total` | Counter | `framework/remoteentity/transaction_manager.go:IncCounter` |
| `remote_entity_transaction_final_overwrite_ignored_total` | Counter | `framework/remoteentity/transaction_tracking.go:IncCounter` |
| `remote_entity_transaction_tracker_drop_total` | Counter | `framework/remoteentity/transaction_tracking.go:IncCounter` |
| `remote_entity_write_gate_timeout_total` | Counter | `framework/remoteentity/batch.go:IncCounter` |
| `robot.loadtest.active` | Gauge | `robot/loadtest/manager.go:SetGauge` |
| `robot.loadtest.run.duration` | Duration | `robot/loadtest/manager.go:ObserveDuration` |
| `robot.loadtest.run.total` | Counter | `robot/loadtest/manager.go:IncCounter` |
| `robot.runner.online` | Gauge | `robot/runner/runner.go:AddGauge` |
| `robot.runner.scenario.cost` | Histogram | `robot/runner/runner.go:ObserveHistogram` |
| `robot.runner.scenario.total` | Counter | `robot/runner/runner.go:IncCounter` |
| `robot.runner.target` | Gauge | `robot/runner/runner.go:SetGauge` |
| `robot.session.call` | Histogram | `robot/session/session.go:ObserveHistogram` |
| `robot.session.late_response` | Counter | `robot/session/session.go:IncCounter` |
| `runtime.goroutines` | Gauge | `framework/statslog/statslog.go:SetGauge` |
| `runtime.heap_alloc_bytes` | Gauge | `framework/statslog/statslog.go:SetGauge` |
| `runtime.heap_sys_bytes` | Gauge | `framework/statslog/statslog.go:SetGauge` |
| `runtime.num_gc` | Gauge | `framework/statslog/statslog.go:SetGauge` |
| `runtime.sys_bytes` | Gauge | `framework/statslog/statslog.go:SetGauge` |
| `saga.completion.late_after_abandon_total` | Counter | `framework/saga/observe.go:IncCounter` |
| `saga.completion.stale_attempt_total` | Counter | `framework/saga/observe.go:IncCounter` |
| `saga.completion.stale_incarnation_total` | Counter | `framework/saga/observe.go:IncCounter` |
| `saga.admission.hint_failures_total` | Counter | `framework/saga/admission.go:IncCounter` |
| `saga.admission.signal_failures_total` | Counter | `framework/saga/admission.go:IncCounter` |
| `saga.completion.unknown_saga_total` | Counter | `framework/saga/partition.go:IncCounter` |
| `saga.log.purge_blocked_seconds` | Gauge | `framework/saga/partition_replay.go:SetGauge` |
| `saga.partition.fail_stop_total` | Counter | `framework/saga/partition.go:IncCounter` |
| `saga.partition.rejected_input_total` | Counter | `framework/saga/partition.go:IncCounter` |
| `saga.partition.snapshot_failures_total` | Counter | `framework/saga/partition_replay.go:IncCounter` |
| `saga.query.dropped_total` | Counter | `framework/saga/query.go:IncCounter` |
| `saga.query.reply_failures_total` | Counter | `framework/saga/query.go:IncCounter` |
| `saga.query.subscription_errors_total` | Counter | `framework/saga/query.go:IncCounter` |
| `saga.cold_copy.corrupt_record_total` | Counter | `framework/saga/cold_copy.go:IncCounter` |
| `saga.cold_copy.events_total` | Counter | `framework/saga/cold_copy.go:IncCounter` |
| `saga.cold_copy.fallback_reads_total` | Counter | `framework/saga/engine.go:IncCounter` |
| `saga.cold_copy.resubscribed_total` | Counter | `framework/saga/cold_copy.go:IncCounter` |
| `saga.cold_copy.write_failures_total` | Counter | `framework/saga/cold_copy.go:IncCounter` |
| `saga.cold_copy.writes_total` | Counter | `framework/saga/cold_copy.go:IncCounter` |
| `saga.consumer.rejected_total` | Counter | `framework/saga/nest_start_consumer.go:IncCounter` |
| `saga.reopened_total` | Counter | `framework/saga/observe.go:IncCounter` |
| `saga.start.rejected_total` | Counter | `framework/saga/nest_start_consumer.go:IncCounter` |
| `saga.step.admit_refused_total` | Counter | `wiring/saga/steps.go:IncCounter` |
| `saga.step.attempt_replayed_total` | Counter | `framework/saga/step_consumer.go:IncCounter` |
| `saga.step.bounced_total` | Counter | `framework/saga/step_consumer.go:IncCounter` |
| `saga.step.expired_unexecuted_total` | Counter | `framework/saga/step_consumer.go:IncCounter` |
| `saga.step.mongo_txn_lifetime_exceeds_budget` | Counter | `wiring/saga/steps.go:IncCounter` |
| `saga.step.rejected_total` | Counter | `framework/saga/step_consumer.go:IncCounter` |
| `saga.step.run_duration` | Histogram | `wiring/saga/steps.go:ObserveHistogram` |
| `saga.step.run_total` | Counter | `wiring/saga/steps.go:IncCounter` |
| `scene_session_open_failed_total` | Counter | `demo/internal/service/game/scene.go.tmpl` (template) |
| `service.accepted.total` | Counter | `infra/observe/servicemetrics/metrics_reporter.go:IncCounter` |
| `service.conflict.total` | Counter | `infra/observe/servicemetrics/metrics_reporter.go:IncCounter` |
| `service.depth` | Gauge | `infra/observe/servicemetrics/metrics_reporter.go:SetGauge` |
| `service.dropped.total` | Counter | `infra/observe/servicemetrics/metrics_reporter.go:IncCounter` |
| `service.refused.total` | Counter | `infra/observe/servicemetrics/metrics_reporter.go:IncCounter` |
| `service.replayed.total` | Counter | `infra/observe/servicemetrics/metrics_reporter.go:IncCounter` |
| `servicerpc_route_lookup_total` | Counter | `infra/network/servicerpc/routed.go:IncCounter` |
| `servicerpc_route_redirect_total` | Counter | `infra/network/servicerpc/routed.go:IncCounter` |
| `servicerpc_route_relookup_total` | Counter | `infra/network/servicerpc/routed.go:IncCounter` |
| `skill.passive.dispatch_rejected.total` | Counter | `gameplay/skill/runtime_dispatch.go:IncCounter` |
| `skill.root_event.capacity_dropped.total` | Counter | `gameplay/skill/runtime_dispatch.go:IncCounter` |
| `skill.spawn.abandoned.total` | Counter | `gameplay/skill/runtime_spawn_stop.go:IncCounter` |
| `skill.spawn.abandoned_pruned.total` | Counter | `gameplay/skill/runtime_spawn_stop.go:IncCounter` |
| `skill.spawn.stop_retry_exhausted.total` | Counter | `gameplay/skill/runtime_spawn_stop.go:IncCounter` |
| `stats_log.write_failures` | Counter | `framework/statslog/statslog.go:IncCounter` |
| `syncstream.recovery.tail_truncated.bytes` | Counter | `framework/sync/syncstream/file_journal.go:IncCounter` |
| `syncstream.recovery.tail_truncated.total` | Counter | `framework/sync/syncstream/file_journal.go:IncCounter` |
| `timer.invalid_dropped_total` | Counter | `infra/base/timer/scheduler.go:IncCounter` |
| `timer.unhandled_dropped_total` | Counter | `infra/base/timer/scheduler.go:IncCounter` |
| `versionstore.cas.total` | Counter | `infra/storage/versionstore/versionstore.go:IncCounter` |
| `versionstore.conflict.total` | Counter | `infra/storage/versionstore/versionstore.go:IncCounter` |
| `versionstore.unknown_outcome.total` | Counter | `infra/storage/versionstore/write_token.go:IncCounter` |
| `web.request.duration` | Histogram | `wiring/web/metrics.go:ObserveHistogram` |
| `web.request.total` | Counter | `wiring/web/metrics.go:IncCounter` |

#### Outbox 与投影

| 指标 | 含义 |
| --- | --- |
| `dataengine.outbox.age_at_publish` | 从 effect 暂存到本次发布开始的时间。创建时间缺失或晚于当前时间的条目不计 |
| `dataengine.outbox.publish_duration` | 本次发布调用的耗时，返回错误的调用也计 |
| `dataengine.outbox.pending` | outbox 积压的条数，随后台采样和健康采样更新 |
| `dataengine.outbox.oldest_age_ms` | 积压里最老一条的年龄，单位毫秒，随后台采样和健康采样更新 |
| `dataengine.projection.pending` | 已准入、还没确认或撤销的投影记录数，在准入、确认和撤销时更新 |

`dataengine.projector.parallel_window.*` 统计按实体分片并行投影的窗口：

| 指标 | 含义 |
| --- | --- |
| `dataengine.projector.parallel_window.total` | 用并行通道投影的窗口数 |
| `dataengine.projector.parallel_window.lanes.total` | 这些窗口的通道数合计。除以窗口数得到平均通道数 |
| `dataengine.projector.parallel_window.records.total` | 这些窗口的记录数合计。除以窗口数得到平均窗口大小 |
| `dataengine.projector.parallel_window.truncated.total` | 某个通道因为逐条退回而提前停下、本轮只确认到前缀的窗口数 |

窗口里的记录全部互相冲突时走串行路径，不计入这组指标。`truncated.total` 偶尔增长是正常的。持续增长说明重放的已应用记录多，查一下 WAL 是否受阻。

#### 管理命令

`admin.execute.total` 有两个标签：

- `command` 是已注册的命令名。未注册的名字归到 `_unregistered`。
- `outcome` 取 `ok`、`error`、`invalid`、`not_found`、`unknown`、`panic` 之一。命令超时或 ctx 被取消时记 `unknown`。

`admin.http_refused.total` 记录 HTTP 入口拒绝的命令，标签 `reason`：

| reason | 含义 |
| --- | --- |
| unauthorized | 鉴权没通过 |
| stopping | App 停机的第一步已经关闭命令准入，之后到达的命令答 503，没有执行。见 [App 生命周期](../core/app-lifecycle.md) |

Ops 端点的接线见[可观测性实现](../internals/11-observability.md)。

每条命令写两条审计日志：开始一条，结束一条。两条都带命令名、trace_id 和调用方声明的 operator、source，结束那条再加 outcome 和耗时。payload、token 和返回的 Data 不进日志。

`entity.kick` 和 `entity.unload` 还会各自多写一条 Info 日志，带 player_id 或 entity、reason、trace_id、operator 和结果。用 trace_id 可以把它和审计日志对上。`entity.unload` 返回 busy 或 timeout 时，实体确定没有卸载。这个错误不包裹 ctx 错误，所以 outcome 记 `error`，不记 `unknown`。

#### 总线 RPC 在途数

`bus_rpc_pending_requests{transport}` 是 RPC 全部在途请求数，类型 Gauge。按方法拆分的在途数看 `bus_rpc_pending`，它多一个 `method` 标签。

#### 登录告知丢弃

`login.notice_dropped_total{reason}` 由登录模块写，计会话激活后没有发出告知的会话数：

| reason | 含义 |
| --- | --- |
| busy | 同时在途的告知已满 256 条 |
| stopping | 会话在告知器停止之后才到 |

这个计数非零，说明登录高峰时有玩家的激活告知没送到。细节见[登录模块说明](../../modules/login/README.md)。

### 嵌入 TCP 出站

这些指标来自玩家 TCP / WebSocket 接入（`infra/network/gateway`）。

| 指标 | 含义与口径 |
| --- | --- |
| `player_tcp_outbound_budget_exhausted_total` | 一帧因全进程出站驻留预算放不下而被拒的次数。预算是 `player_access.tcp.outbound.resident_bytes`，缺省 256 MiB，按所有连接“排队 + 写协程在途”的字节合计。被拒时**不关闭连接**。推给玩家多条连接时，每条各计一次。持续增长说明很多连接同时停读，或健康流量超过了发送能力：Entity Sync 收到 `ErrRetryLater` 后重试，延迟上升（同时看 `player.sync.push_refused.total{outcome="retried"}`）；Lockstep 实时帧靠冗余补。 |
| `player_tcp_outbound_overflow_total` | 一帧入队会让该连接“排队 + 写协程在途”超过 1024 帧，或超过 `max(2 MiB, 2 × (max_payload_bytes + 16))` 字节，因而被拒的次数。被拒即关闭连接。计的是被拒次数，不是关闭的连接数：并发推送方同时撞到上限时各计一次。 |
| `player_tcp_push_closed_total` | 推送路径因 `errConnectionBroken` 注销并关闭连接的次数。`errConnectionBroken` 的来源是溢出，或连接已被写协程关闭但还没注销。同一连接在注销前收到多次推送，会多次计入；写协程关闭后再没有推送到达的连接不计。 |
| `player_tcp_write_error_total` | 写 socket 失败的次数。写方包括写协程、读循环直写和 Gate 的 `WritePacket`。原因有写超时、半帧、reset，以及关闭连接时被打断的那次写。连接已关闭后被拒的写不计。 |
| `player_tcp_write_deadline_total{deadline}` | 上一项里因写期限到期而关闭连接的次数，按到期的期限分。`write_timeout` 是连接自己的写期限，缺省 5s，嵌入 TCP 的写协程只用它。`send_budget` 是调用方给的更早的期限，也就是独立 Gate 的 `WritePacket` 传入的单帧发送预算（缺省不超过 `outbound.send_timeout` 250ms），在写出部分字节后到期。一个字节都没写出就被调用方期限切断的写，不关连接，也不计数。关闭原因的错误文本同样写明是哪一个期限。 |
| `player_tcp_websocket_rejected_total{reason}` | WebSocket 接入（`player_access.*.websocket`）拒绝升级的次数。`origin`：请求带 Origin，但不在 `allowed_origins` 白名单里；白名单为空时，所有带 Origin 的请求都被拒。`upgrade`：其余升级失败，比如路径不对、不是 WebSocket 握手。这项不计入 `player_tcp_connection_rejected_total`。 |
| `player_tcp_websocket_forwarded_fallback_total{reason}` | WebSocket 连接的直连对端是可信代理（`websocket.trusted_proxies`），却从 `X-Forwarded-For` 取不出客户端地址，只好按代理地址计数的次数。`missing`：头缺失或为空。`invalid`：剥到的某一项不是 IP 地址。`all_trusted`：每一项都在可信列表里。持续增长多半是负载均衡没加这个头，或者列表把客户端网段也写进去了。部署要点见[Gate 与 Game 接入](../networking/gateway.md)的“WebSocket 接入”一节。 |

一个停读连接因溢出被关闭时，`overflow_total`、`push_closed_total`、`write_error_total` 三项通常各至少加一。写协程因 `write_timeout` 关闭的连接，只保证 `write_error_total` 加一。出站队列的行为见[Gate 与 Game 接入](../networking/gateway.md)的“嵌入 TCP 的出站”一节。

### 玩家 TCP 入站限流

每条连接有一个令牌桶，默认每秒 100 个请求、突发 200。心跳也消耗令牌。超出时连接被断开，`player_tcp_rate_limited_total` 加一。这是无标签 Counter。设 `request_rate: 0` 可以关闭限流。

客户端只会看到连接断开（EOF）。要按玩家查原因，看 Debug 日志 `player tcp rate limit exceeded, closing connection`，带 `player_id`、`request_rate`、`request_burst`。每条连接最多记一行。

这行日志和出站积压断开的日志（`player tcp: closing a connection that could not take a push`）一样是 Debug 级，不会升到 Warn，免得客户端把日志刷满。坏帧和认证失败只计数，不记日志。

鉴权之后，空载荷、MsgID=0 的帧是心跳。心跳同样要过序列检查，也受 `idle_timeout` 约束。

### 独立 Gate 接入

| 指标 | 含义与标签 |
| --- | --- |
| `gate.channel.result_total` | 按 `role`、`phase`、`result` 统计控制、转发、出站、广播的结果。`role` 是 `gate` 或 `game`；`result` 是 `completed`、`not_admitted` 或 `unknown`。`completed` 表示内部准入，不表示客户端已收到或已落库。 |
| `gate.channel.failure_total` | 按 `role`、`phase` 统计回信发布失败和异步出站失败。标签里没有票据、PlayerID、SessionID 或 incarnation。 |

Gate 和 Game 的 `Stats()` 给出当前绑定数、驻留请求数和驻留字节。Game 另外返回控制通道的驻留请求数和字节。

下游超时或回信丢失，结果记为未知。发送失败会结束整个旧绑定，以及它对应的 Sync lifetime。

### 业务 HTTP 路由（wiring/web）

| 指标 | 含义与标签 |
| --- | --- |
| `web.request.total` | 业务 HTTP 路由（`roost add webroute`）每个请求结束时加一。`route` 是 chi 匹配到的路由模板，例如 `/items/{id}`，不是原始路径；没匹配到路由的 404 / 405 记 `_unmatched`。`method` 是标准 HTTP 方法，其余记 `_other`。`class` 是状态码类别 `1xx`～`5xx`。handler panic 按 5xx 计。 |
| `web.request.duration` | 同一请求从进入路由中间件到 handler 返回的时长直方图。标签 `route`、`method`，口径同上。 |

标签基数有界：路由模板只来自 Service.Init 里登记的路由，方法和类别都是固定枚举。业务错误码不进标签，要看就查日志或业务自己的指标。

记的状态码是 handler 写出的那个。如果 handler 超过 `web.write_timeout` 才写完，客户端收到的是空回复（连接被关闭），但这次请求仍按 handler 写的状态计。时长直方图会显示它超过了写期限。

5xx 的排查线索在日志里，用 `request_id` 串起来：

- `web: request failed`（Warn）：每个 5xx 一条，带 `route`、`method`、`status`、`request_id`、`duration`
- `webroute: route failed with a server error`（Error）：映射成 5xx 的业务错误原文，带同一个 `request_id`
- `http server panic`（Error）：handler panic，带 `route` 和 `path`

路由的写法见[命令参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)的“webroute”一节。

### 业务时间高水位

`app.business_time.advance_failed.total`（Prometheus 名 `app_business_time_advance_failed_total`）记录推进协调存储里的业务时间高水位失败的次数。增长时排查到协调存储的连接和协调存储本身。这是业务时间守卫的故障，不要当成普通的时间漂移忽略。

### SyncBus 有限重投

JetStream 消费者的 `MaxDeliver` 是总投递次数的上限。到达上限的消息被终止：

- 指标 `nats.jetstream.terminal.total{reason="max_deliver"}` 加一。
- Error 日志 `nats jetstream: terminating failed delivery` 带 `stream`、`consumer`、`stream_sequence`，可以据此定位那条消息。

broker 端 ACK 超时次数到上限时，可能不经过本地的结算，上面两项都看不到。这种情况要另外观察 NATS 的 `MAX_DELIVERIES` 与 `MSG_TERMINATED` advisory。advisory 是普通 NATS 消息，不是持久的失败台账，没订阅就没有记录。

停止或重订阅期间出现的错误，要和业务成功区分开，不能当作已处理。

## 健康与就绪（`/healthz`、`/readyz`）

Wiring 的 `ops` Mod 提供两个探针端点。checker 经 `health.Registry` 注册（`app.ModHealth`），每项结果是 `ok`、`degraded` 或 `fail`。

| 端点 | 200 的条件 | 503 的条件 | 用作 |
| --- | --- | --- | --- |
| `/healthz` | 进程的 HTTP 在应答 | — | startup / liveness 探针 |
| `/readyz` | 就绪位为真（`service.started` 之后、`service.stopping` 之前），且没有 checker 为 `fail` | 就绪位为假，或任一 checker 为 `fail`（未知状态按 `fail` 算） | readiness 探针、compose healthcheck、shell `healthcheck.sh`、`make dev-run` |

### checker 的期限

所有 checker 并发调用，每个最多等 1.5s（`health.DefaultCheckTimeout`）。到期没返回的记 `fail`，`message` 是 `check timed out`，`error` 写明期限和已跑的时长。一个卡住的 checker 不会拖住整个 `/readyz`。

同一个 checker 同一时刻只有一次调用。卡住的 checker 不会随着每次探针堆出新的调用。

### Degraded 算就绪

有 `degraded` 项时，`/readyz` 仍返回 200，`ok: true`。响应体里：

| 字段 | 内容 |
| --- | --- |
| `degraded` | 为 `true` |
| `degraded_dependencies` | 每个降级项的 `name`、`status`、`message`、`error` |
| `dependencies` | 照常列出全部 checker |

`degraded` 的含义是“还能服务，需要关注”。现有来源：

- 单实例锁续期结果未知（`singleton`，窗口不超过 `singleton.renew_interval`）。
- entitysync 主体或会话达到容量的 80% 以上。
- remoteentity 写许可用满。
- remote_mirror 兴趣表容量告警。
- DataEngine 投影积压告警。

`fail` 的含义是“不能再安全工作”：fenced、Projector 或 Outbox 不健康、容量用尽、已关闭、失锁或未持有单实例锁。

部署侧的探针只看 HTTP 状态码。所以 Degraded 不会让 k8s 摘掉 endpoint，也不会让 compose 或 shell 部署判为未就绪。要对降级告警，抓 `/readyz` 响应体的 `degraded`，或者看各来源自己的指标（`entitysync_*`、`remote_entity.*`、`dataengine_*`）。

## 告警基线建议

下面是建议的告警起点，每条注明处理档位：立即告警、告警或关注。

1. `nest.pipelined.async_total{result="indeterminate"} > 0`：立即告警。fence 事故。
2. `lockstep.desync.total` 非零：立即告警。确定性被破坏：作弊或模拟 bug，两种都必须查。
3. `saga.partition.fail_stop_total` 非零：立即告警。协调器进程 fail-stop。`reason` 为 `fenced`：出现第二个写者，可能是崩溃重启的短暂重叠或部署错误；`publish_unknown`：一条流的发布结果未知超过预算；`rejected`：流满等明确拒绝。按 ERROR 日志点名的分区与流核对。同 sid 的进程重启后，从快照加日志重放恢复。
4. `nestwal.reject.total` 增长：告警。容量预算不足。
5. `nestwal.pending.tickets` 持续爬升：告警。durable 落后于提交，检查磁盘。
6. `remote_entity.release_failure_total` 或 `remote_entity.quarantine_error_total` 非零：告警。所有权收尾异常。
7. `obs_series_dropped_total` 非零：告警。某个指标的 label 基数打满，新组合的观测在静默丢失。排查 label 来源，或调整配置 `metrics.max_series_per_metric`。
8. `saga.log.purge_blocked_seconds` 超过 `saga.purge_stall_alarm`，或 `saga.partition.snapshot_failures_total` 持续增长：告警。日志清理停了：下线步骤的 durable 没删，或快照桶不可写。流会一直涨到 `saga.stream_max_bytes`，然后 fail-stop。
9. `saga.step.mongo_txn_lifetime_exceeds_budget` 非零：告警。部署不合要求：Mongo 的 `transactionLifetimeLimitSeconds` 应为 20s。
10. `entitysync_self_view_stranded_players > 0` 持续数分钟：告警。有玩家连着却收不到自己的状态：传输没有关闭拒收的连接，或会话打开被持续拒绝。查日志 `self view:` / `entitysync`。
11. `player_sync_session_lost_disconnect_total{reason}` 持续增长：告警。同步会话因编码失败被丢，玩家被断开、重连后又被断开，反复循环。按 Warn 里的 `player_id` / `reason` 查视野上限（`MaxVisible`）和实体大小。
12. `player_sync_push_refused_total{outcome="retried"}` 持续增长：告警。Game 进程的出站驻留预算长期耗尽。Sync 反复收到 `ErrRetryLater` 并重试（按 subject 作废，从被拒的会话轮转），延迟上升。查发送能力与 `outbound.resident_bytes`；嵌入 TCP 是 `player_access.tcp.outbound.resident_bytes`，同时看 `player_tcp_outbound_budget_exhausted_total`。
13. `nest.handler.lock_hold.slow.total` 出现新的 handler label：关注。这个 handler 是下一个 pipelined 灰度对象，见[Pipelined 提交](../core/nest-pipelined-commit.md)的“灰度与观测”一节。
14. `/readyz` 响应体 `degraded: true` 持续数分钟：关注。不会摘流量（见上一节）。按 `degraded_dependencies[].name` 查对应来源。
15. `heartbeat.skipped_total` 或 `heartbeat.stalled_total` 持续增长：关注。实体心跳跟不上：快池 worker 饱和、回调慢，或 Remote 写准入反复被拒。按 Warn `heartbeat: beats skipped` 里的样本实体和原因排查。
16. `entitysync_over_limit_waiting > 0` 持续数分钟：关注。有会话的某类对象一直放不下。这是超额降级：玩家少看了一些对象，但没有断开。用了 Interest 时，正常情况下秒级收敛。持续不为 0，说明政策的上限和会话上限不匹配（`MaxVisible` 之和 + 关系视野 + 自身 > `MaxObjects`），或 Group / Direct 订阅的对象超过上限。按限频 Warn 里的 `manager` / `namespace`，调大 `MaxObjects` 或调小 `MaxVisible`。

## Grafana 总览面板

[observability/grafana-roost-overview.json](../../observability/grafana-roost-overview.json) 是一份总览面板，分四组：调度与事务、Durability 管线、缓存 / 总线 / 跨服实体、进程运行时。导入后选择 Prometheus 数据源即可。

## 限制

### 指标与日志

- 每个指标的 series 数默认上限 2048。打到上限说明用了无界的 label，超出的新组合被静默丢弃，只计入 `obs.series.dropped`。看到它非零，就排查并收窄 label 基数。
- Histogram 记录的是进程生命期的累积分布，没有采样窗口。要看单场压测的分布，场景开始前用 `metrics.DefaultRegistry().Reset()` 清空，或用 label 区分场次。
- `syncstream` 和 `skillsync` 的指标不会随 App 自动注册，宿主要自己调用 `ExportMetrics`。
- DataEngine 的 gauge 按进程计，正式装配每个进程只有一个 Engine。在一个进程里自建多个 Engine 时，进程 gauge 不是它们的总和，需要自己按实例聚合。
- slog 会吞掉日志写错误，日志在丢时只有 `log.write_errors` 会增长，要给它配告警。
- IRedis 适配器不支持 Lua 时，失败日志会走非原子回退并计入 `failurelog_degraded_total`。生产环境要用支持脚本的驱动。

### 调度与持久化

- Nest 带上下文的详细慢日志每个进程每 5 秒至多一条，其余只计入 `suppressed_since_last_trace` 和 `nest.dispatch.slow_trace_suppressed`。
- 自动慢诊断不抓全部 goroutine 堆栈。需要全栈时通过已启用的 pprof 或 admin 入口手动采集，没开这类入口的服务拿不到。
- `nest.stage.duration` 不提供 p99，各阶段也不能相加当作端到端延迟。客户端延迟分位数要靠业务压测统计。
- 在 macOS 上，nestwal 执行 `F_FULLFSYNC` 期间，对同一文件的 write 仍会在内核里等。
- 非 strict 载入模板遇到解不开的行只会跳过，`dataengine.load.skipped.total` 是唯一信号，要对它的非零值告警。
- 库里文档有、DAO 结构体没有的键，在下一次整文档写回时会被删除。改字段名时要保留原 `bson` 名，或先离线迁移。
- 交出屏障只在内存里。进程重启后 `dataengine.entity_handoff.held` 归零，屏障也随之消失。
- 实体定时器驱动不补跑。单个 Driver 缺省每秒最多处理 12,800 条到期（`BatchLimit / BatchInterval`），`entitytimer.overdue_ms` 持续上升时要调大这个预算或分到更多 Driver。
- `timer.invalid_dropped_total` 和 `timer.unhandled_dropped_total` 在宿主事务回滚后重试时会重复计数，只能当趋势看，不能当去重后的条数。
- 心跳指标不带登记名标签。要定位具体登记，只能看限频 Warn 里的 `sample_registration`。

### 消息与 Saga

- best_effort effect 至多一次。发送队列满、发布出错、停机中或没有 NATS 客户端时，通知直接丢失、不重试。best_effort 消费者的 handler 出错或 panic 时，这条通知也就此丢失。
- broker 端 ACK 超时到达 `MaxDeliver` 时可能不经过本地结算，`nats.jetstream.terminal.total` 和日志都看不到。要另外订阅 `MAX_DELIVERIES` 与 `MSG_TERMINATED` advisory，advisory 没订阅就不会留下记录。
- Mongo 的 `transactionLifetimeLimitSeconds` 长于 saga 步骤预算窗口时，被强杀参与方遗留的事务可能拖过在途步骤的全部尝试。部署时把它设为 20s。
- 冷副本写不进 Mongo 时分区清理会停住，saga 流写满 `stream_max_bytes` 后协调器 fail-stop。看到 `saga.cold_copy.write_failures_total` 持续增长要尽快恢复 Mongo。
- 下线的 saga 步骤留下的 durable 会卡住分区清理。看到 `saga.log.purge_blocked_seconds` 告警后，由运维删掉它。

### 同步与玩家接入

- Group、Direct 这类没有距离的同步政策不会收紧视野，超额暂缓的订阅会一直等到会话里有空位。
- 一个实体的观察者超过 `MaxSubscribersPerSubject`（缺省 1024）时，多出来的观察者看不到它，直到有人离开。需要时调大这个上限。
- 嵌入 TCP 的出站驻留预算耗尽时，被拒的推送不会断开连接，Entity Sync 会反复重试、延迟上升。看到 `player_tcp_outbound_budget_exhausted_total` 持续增长，就查发送能力或调大 `player_access.tcp.outbound.resident_bytes`。
- 被每连接限流断开的客户端只看到 EOF，原因只在 Debug 日志里。排查具体玩家时要打开 Debug 级别。

### 服务、运维与探针

- 默认的服务 Reporter 不删序列，`service.depth` 每个指标超过 2048 条序列后新组合会被丢弃，所以队列 Partition 和看板 ID 只能用有限枚举。
- 同一种看板的不同 scope 和 season 共用一条 `service.depth` 序列，读到的只是最近一次 Page 的值。
- `web.request.total` 按 handler 写出的状态码计。handler 超过 `web.write_timeout` 时，客户端实际收到的是空回复，要结合 `web.request.duration` 判断。
- 管理命令审计里的 operator 和 source 是调用方自己声明的，没有经过验证，不能当作已认证的身份。
- 管理命令的 handler 长时间不理会 ctx 时，审计日志里可能只有开始那一条，看不到结果。
- `/readyz` 对 Degraded 仍返回 200，只看状态码的探针发现不了降级。要告警就抓响应体的 `degraded`，或看各来源自己的指标。
