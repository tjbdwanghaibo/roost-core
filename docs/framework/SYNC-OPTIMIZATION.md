# Sync 优化与接入

这篇说明 Sync 已经做过的局部优化：Flush、AOI、关系视野、OnChange、Lockstep 和玩家 Controller。业务上线前读前半部分：要做的配置选择和要在目标环境验证的事。想了解某项优化怎么实现、或者自己复跑测量时，读后半部分。

配置和代码示例见 [Sync 使用指南](guide/04-sync.md)，玩家协议接入见 [Controller 教程](PLAYER-ACCESS.md)。

## 已完成的优化

| 模块 | 已完成内容 | 使用时需要注意 |
| --- | --- | --- |
| Flush | 修订表与编码工作区复用 | 在途发送字节仍独立，没有池化 |
| AOI | 事件归集、分类重算、有界工作区、候选过滤与提前结束 | 小批量不保证并行更快，集中热点仍需在目标环境验证 |
| Relation | 已由关系视野取代：`DefineRelationView` / `SetViewMembers` / `AddViewMembers` / `RemoveViewMembers`，直接调用，按变化的成员扇出。后文 Relation 的测量针对旧实现 | 共享视野的扇出成本 = 变化量 × 挂接人数，大联盟还没有压测 |
| OnChange | 可配置的固定合批窗口 | 默认 0；开启后会增加等待，周期检查可以提前触发 |
| Lockstep | 广播名单缓存、滚动历史裁剪与容量回收；默认自动保留窗口（3600 帧）与追帧失败通知；全量快照恢复 | 窗口按“允许断线时长 × 帧率”核对；没配快照来源时越界追帧明确失败，配了时越界改发业务快照 |
| 玩家 Controller | 自动补齐缺少的方法、保留已有业务、修复 typed nil 响应 | 方法内容由业务编写，生成器不会代办 Entity 操作 |

后面各节的测量数字只适用于对应场景。

## 上线前要做的选择

| 项目 | 业务需要做什么 | 完成判据 |
| --- | --- | --- |
| OnChange 合批 | 按延迟要求决定是否设置 `on_change_batch_window`；0 保持即时唤醒 | 部署配置与预期一致；功能验证中最终状态正确，版本连续 |
| Relation 增量 | 已知新增或移除的成员时用 `AddViewMembers` / `RemoveViewMembers`，给完整列表时用 `SetViewMembers`。旧的 `QueueRelationDelta` / `QueueRelation` 已删除 | 视野操作不走提交门；事务内决定的变化在提交后再调用 |
| Lockstep 保留 | 核对默认 3600 帧（60Hz 下 60 秒，30Hz 下 120 秒）能否覆盖允许的断线时长，不够就按“秒 × 帧率”配置 `HistoryRetainFrames`。需要整局回放时，自己复制并持久化历史，或配置 `RetainFullHistory` 后自行裁剪 | 正常追帧范围内仍可服务；客户端收到恢复失败后有业务处理（踢出、回大厅或开新局）；`lockstep.catchup.unservable.total` 符合预期 |
| Lockstep 快照恢复 | 断线可能超过窗口时，在 `MatchConfig.Snapshots.Provider` 提供 `SnapshotProvider`，快照来自服务器参考模拟发布的检查点。配了 Provider 后 `Recovery` 零值就是 auto。按快照大小和最低带宽核对 `MaxBytes` 和每 Tick 预算；独立 Gate 下尤其要按使用指南“经嵌入 TCP 追帧：随链路放慢”一节的实测建议配置。客户端要接 restore 并核对状态 hash | 越界重连经快照回到头部，状态 hash 一致；`lockstep.snapshot.failed.total` 符合预期 |
| 版本升级 | 业务固定到带有所需配置和 API 的正式版本，并编译所有消费者 | 新配置和 API 随正式版本交付；只升级文档、仍用旧 tag 不算完成 |

Lockstep 默认保留 3600 帧，取值依据见使用指南的“长局如何控制内存：历史保留窗口”一节。这个值不适合所有游戏，要按自己的帧率和断线时长核对。

没配快照来源时（catchup 模式），过期的追帧请求返回 `ErrCatchupUnservable`，并给客户端发恢复失败通知。业务要明确选择怎么处理：重新入场，或者退出对局并给出原因。配了 `SnapshotProvider` 时，越界请求改发业务快照，见[快照恢复](#lockstep-快照恢复)。

hash 报告默认跟随同一个保留窗口。判定窗口更短时，宿主可以再调用 `TrimHashReports`。

## 在目标环境验证

本地回归测试不能代替真实客户端和部署环境。上线前在目标环境验证下面几类场景，它们包含正确性和恢复，不只是吞吐：

| 类别 | 场景 | 需要留下的结果 |
| --- | --- | --- |
| 恢复正确性 | 断线重连、裁剪边界内外追帧、慢客户端、连接替换 | 版本和帧序号没有缺口，旧连接不污染新连接，失败有明确终态 |
| 故障稳定性 | 跨机断连、丢包、进程退出及恢复 | 在既定超时内退出或恢复，资源与队列最终收敛 |
| 性能与容量 | 集中热点、批量入场、真实业务、长时间运行 | 成功完成量、P99/max、拒绝、队列高水位与进程内存趋势 |
| 客户端兼容 | 实际使用的 Unity / Godot / Unreal 与目标平台 | 协议处理、线程使用、重连与确定性符合业务要求 |

压测时在实际部署的 macOS / Linux 环境，用真实业务 handler 和客户端网络跑 Gate/Nest/Sync。分别测常规布局、集中热点、批量入场重连和慢客户端。窗口目标、在线人数和单实体载荷按业务配置设置，不要照搬微基准的参数。至少复跑 15 分钟重档，再按计划的运行时长验证容量。

## 尚未做的优化

下面两项是候选方向，还没有实施。

| 方向 | 解决什么问题 | 开始前需要的依据 |
| --- | --- | --- |
| AOI 候选选择算法 | 进一步减少密集场景的排序与扫描 | 当前负载 profile 仍显示这些步骤是主要开销，并且能保持距离、同距顺序的语义 |
| AOI 小批量串并行选择 | 避免小任务的并行调度成本高于计算收益 | 同一环境下不同批量的对照，切换规则明确；不能硬编码某次微基准的阈值 |

建议先在真实环境验证 Lockstep 保留窗口和过期恢复：正常追帧、慢追帧、过期失败与客户端终止、回放历史归谁保存。之后再按实际负载决定要不要做这两项算法优化。

## 生成和维护玩家 Controller

协议定义写 `handler=player` 后，`go generate ./...` 会写生成的 `game/controllers/controller.go`，并把缺少的业务方法追加到 `game/controllers/player.go`。`game/controllers` 是一个包。

Controller 持有 Nest Client，但不会自动执行任何 Entity 操作。每个新方法只有参数、返回类型、中文说明和明确的未实现错误。参数是 `*playeraccess.Context` 和对应的 PB 请求。剩下的逻辑由业务编写，重复生成不会覆盖。

生成器会先解析同包所有非测试 Go 文件，按 Controller 方法名查重。方法挪到别的文件后，也不会再补出一个重复的方法。

`Controller` 和 `FromRegistry` 只在生成的 `controller.go` 里。业务文件再声明它们，生成时会报错。

删除协议不会删除业务方法。修改了签名，要由你调整方法并编译验证。

生成在暂存目录里以事务方式进行。新增的骨架作为首次创建的业务文件提交。已存在的骨架不覆盖、不删除，也仍参与业务输入的并发修改检查。

`--check` 会把骨架单独纳入内容快照，能发现骨架缺失，但不会把骨架当成允许覆盖的生成文件。

直接调用底层 `protocol` 工具时，可以显式传 `-controllers`。正式业务推荐用 `go generate` 的事务入口。

手动响应要走当前连接的 `Session.Reply`。`Push` 发往该 PlayerID 的所有连接，不能当请求响应用。实际用法见[玩家协议教程](PLAYER-ACCESS.md)。

## Controller 返回 nil 响应

返回类型为 `*pb.Response` 的 Controller 返回 nil 时，经泛型注册器包装成 `any` 后仍带着动态类型。以前 Dispatch 只检查 `response == nil`，这种值会误入自动编码。业务已经调用过 `Session.Reply` 时，可能再回一条空响应，或者因编码错误断开连接。

现在 Dispatch 在编码前会识别 nil 指针和其他可为 nil 的值，把它们还原成“不自动回复”。非 nil 响应和业务错误仍走原来的路径。

这个处理不提供通用的重复请求防护，也不阻止业务主动调用两次 `Reply`。

## 优化的共同约束

后面各节记录每项优化的做法和同机测量，以 `a0ecc74f` 为起点。原有包目录、线协议和持久化边界都没有变。OnChange 后来增加了显式可选的合批窗口，零值保持原行为。

这些优化遵守几条约束：默认不增加延迟合并窗口，Flush 保持串行交付，不引入无锁队列。没有收益或代价明显的优化会撤回或明确限制，不靠改测试断言或降低负载来通过。

## 修订表、事件归集、反向索引与名单缓存

1. Flush：修订号快照只在当前 subject 的捕获与结算准备之间使用，同一轮复用一张临时表，不再每个 subject 单独分配。Prepared 的内容不共享，Transport 已接纳的字节不复用。
2. AOI：串行阶段直接汇集事件。并行计算仍写 observer 私有的缓冲，整批完成后由协调者归集。Flush 只取事件，不再扫描全部观察者。同一 pair 的事件顺序、移除后重建的生命周期都保持不变。
3. Relation：在同一把锁下维护 subject 到 observers 的反向索引，Forget 只遍历真正持有关系的观察者，Set/Clear 同步维护正反两个索引。代价是每条关系多一份索引内存。这套实现后来被关系视野取代。
4. Lockstep：成员变化时作废广播名单缓存，Tick 复用确定的顺序。退出、重绑、旁观者和 Close 都会处理缓存。单所有者模型、逐接收者的准入错误和帧序列都不变。

### 同机测量

环境：Windows/amd64，Go 1.27.0，AMD Ryzen 7 5800H，GOMAXPROCS=4。先在基线 `a0ecc74f` 加入相同的 benchmark 跑 before，再跑优化后的实现。计时期间没有并发执行 build、test 或 race。每组 `200ms × 3`，下表耗时取中位数，分配取该样本的值。

| 场景 | 优化前 ns/op | 优化后 ns/op | B/op 前 → 后 | allocs/op 前 → 后 |
| --- | ---: | ---: | ---: | ---: |
| Flush 1 会话、32 实体、1 profile | 66,781 | 54,911 | 50,136 → 50,136 | 245 → 245 |
| Flush 64 会话、32 实体、1 profile | 1,883,592 | 1,573,727 | 1,087,762 → 1,017,203 | 850 → 763 |
| Flush 64 会话、32 实体、4 profiles | 1,977,582 | 1,638,951 | 1,185,375 → 1,114,768 | 948 → 861 |
| Flush 256 会话、32 实体、1 profile | 7,811,413 | 5,535,216 | 4,250,910 → 3,965,370 | 2,389 → 2,305 |
| Flush 256 会话、32 实体、4 profiles | 6,915,964 | 5,858,103 | 4,348,582 → 4,063,040 | 2,488 → 2,405 |
| AOI 1,000 观察者、空闲 | 29,981 | 11.17 | 0 → 0 | 0 → 0 |
| AOI 1,000 观察者、单实体来回移动 | 36,348 | 485.3 | 104 → 72 | 4 → 3 |
| AOI 10,000 观察者、空闲 | 435,472 | 10.5 | 0 → 0 | 0 → 0 |
| AOI 10,000 观察者、单实体来回移动 | 422,628 | 501.6 | 104 → 72 | 4 → 3 |
| Relation 10 观察者、重复 Set | 279.1 | 271.3 | 192 → 192 | 2 → 2 |
| Relation 10 观察者、Forget 后重加 | 669.7 | 648.5 | 288 → 480 | 4 → 6 |
| Relation 10,000 观察者、重复 Set | 297.6 | 270.1 | 192 → 192 | 2 → 2 |
| Relation 10,000 观察者、Forget 后重加 | 269,422 | 659.3 | 288 → 480 | 4 → 6 |
| Lockstep 10 玩家 Tick | 4,576 | 3,656 | 2,600 → 2,394 | 20 → 18 |

怎么读这些数字：

- Flush：前后样本的帧数、打包次数和传输字节一致。多会话档的分配下降，符合复用修订表的目标。单会话档分配不变，它的短测耗时变化不归因于这项改动。
- AOI：空闲值只包含两个事件来源的 Flush，不含空间更新、网络发送和实际业务。原来每次都遍历全部观察者，现在没有事件时直接返回。移动档是稀疏场景：观察者相距很远，一个实体只影响附近一个观察者。它反映不了全员集中移动、并行批量计算和大扇出容量。
- Relation：大表的退出原来要扫描所有观察者，现在按反向索引只处理真正的订阅者。小表几乎没有耗时收益，Forget 后重加反而多 192 B 和 2 次分配，静态存量也多一份反向关系。这是为大表退出的可扩展性付出的代价。
- Lockstep：耗时下降约 20%，每 Tick 少 2 次分配。当时历史仍按原逻辑增长，由宿主自己 Trim；自动保留窗口是之后加入的。这组数据没有覆盖长局容量、网络 P99、重档和跨机 HA。

## 实际重算与编码工作区

基线 `57a1eada`。包结构、公开 API、协议和调度语义不变，做了三项内部优化：

1. AOI 工作区：串行阶段和每个 AOI worker 各有一个独占工作区，复用可见 ID、块 ID、查询结果、候选切片和去重表。单个容器最多保留 4096 项，最多缓存 32 个并行工作区。超出时照常计算，只在批次结束时释放临时容量。工作区不持有对外事件，也不引入常驻 worker。
2. 分类重算：observer 的 dirty 原因分成“距离”和“额外块覆盖”两类。主体物理移动只标记距离。额外覆盖的修改只标记覆盖。观察者移动总是重算距离，订阅的块集合变了才标记覆盖。首次添加两类都标记。同一批的原因按位合并，移除后重建用新实例。
3. Flush 编码工作区：先采样 Flush 的分配再决定复用边界。样本中 `frame.Encode` 自身约占分配字节的 77.76%，`session.encode` 自身约占 15.85%。最终帧已经按精确长度分配，而且 Transport 可能继续持有，所以这部分不池化。只复用串行 Flush 内会话编码用的 `ObjectDelta` / `ComponentDelta` 临时切片：归还前清除引用，超过 256 项不保留。每个 Manager 只有一份，逐帧状态和发送字节仍然独立。

基准覆盖 512 subjects、128 observers，稀疏和集中两种布局，每批 32 次物理移动或额外覆盖切换，1 和 4 个 worker。混合行为测试用强制全量重算做对照，覆盖同批多原因、主体和观察者的退出与重建、距离分档和 MaxVisible。

这三项优化不改协议字节格式，业务也不需要增加配置。

### 测量结果

环境同上：Windows/amd64，Go 1.27.0，Ryzen 7 5800H，GOMAXPROCS=4。每档 `200ms × 3`，取耗时中位数和对应样本的分配值，计时和 build/race/profile 分开跑。

参数：稀疏布局间距 100，集中布局间距 10。块边长 100，进入/离开半径 120/150，MaxVisible=64。空间档每批让前 32 个主体来回移动 80。覆盖档在两个额外块和空集合之间切换。两者都经 `beginBatch` / `endBatch` 后收集空间和覆盖事件，不包含网络发送。

| AOI 场景 | worker | 前 → 后 µs/批 | 前 → 后 B/批 | 前 → 后分配次数/批 |
| --- | ---: | ---: | ---: | ---: |
| 稀疏、物理移动 | 1 | 136.94 → 82.74 | 23,963 → 2,960 | 260 → 70 |
| 稀疏、物理移动 | 4 | 128.88 → 95.27 | 25,451 → 4,453 | 284 → 94 |
| 稀疏、覆盖切换 | 1 | 135.29 → 55.64 | 29,526 → 11,522 | 222 → 63 |
| 稀疏、覆盖切换 | 4 | 142.93 → 89.82 | 39,559 → 21,557 | 319 → 160 |
| 集中、物理移动 | 1 | 58,108.85 → 51,212.40 | 6,727,622 → 303,278 | 4,590 → 400 |
| 集中、物理移动 | 4 | 26,942.96 → 21,226.84 | 6,773,013 → 373,604 | 4,777 → 607 |
| 集中、覆盖切换 | 1 | 57,167.90 → 1,558.29 | 7,307,360 → 885,585 | 5,045 → 974 |
| 集中、覆盖切换 | 4 | 26,079.85 → 1,502.70 | 7,479,410 → 1,059,686 | 5,812 → 1,746 |

覆盖切换收益大，是因为它不再触发距离候选排序和 MaxVisible 淘汰。物理移动拿不到同样的比例。

这一阶段集中物理移动单 worker 一批约 51ms。后面的候选计算优化又降低了这部分开销。

稀疏档 4 worker 比 1 worker 慢，说明小批次的并行收益可能抵不过 goroutine 调度开销。默认 worker 配置没有改。

| Flush 场景（32 实体，每实体载荷 256 B） | 前 → 后 µs/轮 | 前 → 后 B/轮 | 前 → 后分配次数/轮 |
| --- | ---: | ---: | ---: |
| 1 会话，1 profile | 68.46 → 62.43 | 50,136 → 47,832 | 245 → 243 |
| 64 会话，1 profile | 1,619.02 → 1,489.83 | 1,017,202 → 869,744 | 763 → 635 |
| 64 会话，4 profiles | 1,566.17 → 1,690.50 | 1,114,775 → 967,312 | 861 → 733 |
| 256 会话，1 profile | 5,417.15 → 5,188.20 | 3,965,370 → 3,375,547 | 2,305 → 1,793 |
| 256 会话，4 profiles | 5,621.57 → 5,503.61 | 4,063,034 → 3,473,192 | 2,405 → 1,893 |

Flush 每个会话稳定少两次临时切片分配，256 会话档每轮省约 590 KB。帧数、打包次数和 wire-B/op 前后一致。

64 会话 / 4 profiles 档首轮的耗时中位数反而上升了 7.9%。对这一档另做了 `1s × 5` 的串行前后对照：中位数从 1,632.88µs 到 1,597.64µs（约 -2.2%），样本区间明显重叠；861 → 733 次分配、每轮约 147 KB 的节省保持一致。所以保留这项优化的理由是稳定减少临时分配，这一档没有稳定的耗时提升。

profile 是采样估计，包含测试初始化。

## 集中布局的候选计算优化

基线 `1560fc2d`。目标是减少一种场景的重复计算：一个观察者附近实体很多，可见名额已经用满。没有增加缓存，也没有改对外 API。

### 做法与行为边界

原来的实现把订阅块中所有未可见的实体排序，再逐个尝试进入。满额后，每次尝试都要扫描当前可见集，找最远的成员。

现在先排除自身和进入半径以外的实体，再按原来的距离、ID 顺序排序。如果最近的剩余候选都替换不了最远的旧成员，后面的候选也不可能成功，可以立即结束。成功替换时仍产生原来的 Leave/Enter。距离相等时保留旧成员。最远成员同距时，仍淘汰 ID 较小的那个。

距离过滤继续用防溢出的 `WithinDistance`，排序和淘汰沿用 `DistanceSquared` 的饱和值语义，极大坐标的判断没有改成普通乘法。空间事实、覆盖订阅、批次屏障、并行所有权和默认 worker 配置都不变。

同时修了满额淘汰对负数 ID 的处理。公开的 `AddSubject` 接受任何非零 int64，但旧代码用 `farthest < 0` 判断“没找到成员”。最远成员 ID 是 -2 时，即使新实体更近也替换不了：修前得到 `[-2]`，预期是 `[3]`。现在改用独立的 found 标志。正数 ID 的行为不变。

### 同机测量

环境：Windows/amd64，Go 1.27.0，Ryzen 7 5800H，GOWORK=off，GOMAXPROCS=4。用 `BenchmarkAOIBatchRecompute`：512 实体、128 观察者，每批移动 32 个实体或切换额外覆盖，MaxVisible=64，初始化不计时。前后都是 `300ms × 3`，测试、race 和编译没有和基准并跑。下表是每批耗时的中位数，不是业务消息耗时。

| 场景 | workers | 优化前 µs | 优化后 µs |
| --- | ---: | ---: | ---: |
| 稀疏、物理移动 | 1 | 80.46 | 67.92 |
| 稀疏、物理移动 | 4 | 95.36 | 91.97 |
| 集中、物理移动 | 1 | 46,674.94 | 8,365.97 |
| 集中、物理移动 | 4 | 19,995.03 | 4,185.68 |
| 稀疏、覆盖切换 | 1 | 52.36 | 50.73 |
| 稀疏、覆盖切换 | 4 | 87.69 | 80.48 |
| 集中、覆盖切换 | 1 | 1,477.76 | 1,473.16 |
| 集中、覆盖切换 | 4 | 1,466.84 | 1,407.92 |

集中物理移动的耗时分别减少约 82.1% 和 79.1%。覆盖切换不经过这次修改的空间路径，差异属于测量波动。

分配不是这次的优化目标。集中物理移动单 worker 从约 313 KB/批变成 323 KB/批，4 worker 从约 369 KB 变成 365 KB。

对照测试保留了优化前的完整候选遍历算法，和新算法共用修正后的负数 ID 处理。容量取不限、1、12、64，worker 取 1 和 4；每组 80 个批次，每批 12 次混合的移动、覆盖变更、观察者和实体的删除重建，比较空间事件、覆盖事件和可见集。另外单独验证负数 ID、等距离保留旧成员和同距最远成员的淘汰顺序。这组对照验证的是候选算法前后等价。

## Relation 旧实现的两项优化

这一节记录的是 `RelationSource` 上做过的两项优化：重复 `Set` 复用候选集合，以及增量接口 `QueueRelationDelta`。`RelationSource`、`QueueRelation` 和 `QueueRelationDelta` 后来已整体删除，由关系视野取代：`DefineRelationView` 定义视野，`SetViewMembers` / `AddViewMembers` / `RemoveViewMembers` 维护成员。

下面的数字只用来对照新旧实现。现行关系视野的基准是 `BenchmarkRelationViewMemberChange`、`BenchmarkRelationViewAttach`、`BenchmarkRelationViewAllianceFlush` 和 `BenchmarkRelationViewAllianceOverCap`，都在 `framework/sync/entitysync/policy`，实现说明见 [Sync 实现篇](impl/04-sync.md)。

两组测量的环境相同：Windows/amd64，Go 1.27.0，Ryzen 7 5800H，`GOMAXPROCS=4`，`GOWORK=off`。表中是三次运行的中位数。

### 重复 Set 复用候选集合

重复 `Set` 原来每次都构建一张新关系表。优化后，`RelationSource` 在锁保护下复用一份有上限的候选集合。成员确实变化时，候选集合转交为正式集合，下次按需重新分配。成员不变时清空后复用。

实现上的取舍：

- 工作区只有一份，属于 `RelationSource`，不属于每个 observer。
- 上限是 1024 个输入成员。超过上限的大集合仍在锁外构表，避免大表延长锁占用。
- 输入里有重复成员时，也按输入长度选择路径。
- 候选表不和存量成员表共享，也不保留超大输入的临时容量。
- 零 ID 过滤、自关系、重复 ID 去重、负数 ID、正反索引和同 pair 事件顺序都保持不变。
- `Set` 仍是 O(n) 全量差分。收益只在关系不变的重复推送上，成员有变化的更新不会因此变成零分配。

测量参数：RelationUpdates 每组 500ms × 3，SetSize 每组 300ms × 3，单位 ns/op。“并发”是同一个 source 上并发调用的吞吐摊销，不是请求 P99。

| 场景 | 修前 → 修后 ns/op | B/op | allocs/op |
| --- | ---: | ---: | ---: |
| 10 观察者，单成员重复 Set | 280.0 → 166.5 | 192 → 0 | 2 → 0 |
| 10,000 观察者，单成员重复 Set | 261.7 → 145.1 | 192 → 0 | 2 → 0 |
| 32 成员，串行重复 Set | 2,741 → 2,052 | 1,240 → 0 | 4 → 0 |
| 32 成员，并发重复 Set | 3,067 → 2,819 | 1,240 → 0 | 4 → 0 |
| 1024 成员，串行重复 Set | 75,891 → 67,375 | 36,992 → 6 | 6 → 0 |
| 1024 成员，并发重复 Set | 78,226 → 66,821 | 36,992 → 8 | 6 → 0 |
| 8192 成员，串行重复 Set | 718,757 → 693,220 | 295,600 → 295,600 | 34 → 34 |
| 8192 成员，并发重复 Set | 624,855 → 594,969 | 295,601 → 295,601 | 34 → 34 |
| 10 观察者，退出重加 | 624.7 → 668.6 | 480 → 480 | 6 → 6 |
| 10,000 观察者，退出重加 | 618.3 → 637.7 | 480 → 480 | 6 → 6 |

1024 成员那两行剩下的几个字节来自首次构表的摊销，不是每次都分配。8192 档不走工作区复用，两边的差异不能算作这项优化的效果。

退出重加变慢了。对 10 观察者档单独跑 1s × 5，修前中位数 622.5ns，修后 653.0ns，约慢 4.9%，即每次约 31ns，分配仍是 480 B / 6 次。这是多了分支和所有权处理的代价。退出重建频繁的业务不能套用重复 `Set` 的收益，要按自己的变化率测量。

### 增量接口 QueueRelationDelta

`QueueRelationDelta(entity, source, added, removed)` 只复制变化的 ID。它和 `Set` 共用 `queueFact`，同样经过事实队列的确认、回滚、顺序、预算和发布屏障，然后才应用到 `RelationSource.ApplyDelta`。`ApplyDelta` 只访问变化成员，同时维护正反索引。业务 handler 不能绕过提交门直接修改 source。

语义：

- `next = (previous ∪ added) − removed`。同一批里删除优先。
- 零 ID 忽略，重复 ID 幂等，自关系和负数 ID 合法。
- 多次调用按队列顺序生效。`Set` 是全量替换，不和增量跨调用合并。
- Leave 清除观察者的旧事实。Hide / Leave 会把退出的 ID 从待应用的新增和移除集合里剔除，避免旧的新增在同 ID 重建后复活。
- 输入切片会被复制，不保存业务切片的引用。
- 没有新增消息格式、持久化格式、异步任务或默认延迟。

等价负载测量：每轮从固定规模的存量集合里移除一人、加入一人，Flush 必须恰好产生两个事件，最后核对完整成员表。初始化不计时，每组 500ms × 3。

| 存量成员 | 全量 Set ns/op | 增量 ApplyDelta ns/op | B/op 全量 → 增量 | 分配次数 全量 → 增量 |
| --- | ---: | ---: | ---: | ---: |
| 1 | 597.7 | 480.9 | 480 → 288 | 6 → 4 |
| 32 | 2,760 | 450.8 | 1,528 → 288 | 8 → 4 |
| 1024 | 72,695 | 455.8 | 37,280 → 288 | 10 → 4 |
| 8192 | 652,090 | 476.0 | 295,889 → 288 | 38 → 4 |

增量不再随存量大小扫描和构建全表，成本主要随变化量增长。这组测量只含关系源和事件收集，不含队列的切片复制、策略聚合、订阅调整、DAO、网络和业务 handler，表中的比例不能当成整服吞吐的提升。

内存上，增量原地修改活动成员表。删掉部分成员后，Go map 不保证立即释放历史峰值容量；删掉最后一个成员时整张表会被移除。

## OnChange 合批窗口

`entitysync.ManagerConfig.OnChangeBatchWindow` 对应配置键 `sync.entity.on_change_batch_window`。用法示例见 [Sync 使用指南](guide/04-sync.md)。

| 取值 | 行为 |
| --- | --- |
| `0`（默认） | 每次唤醒立即处理 |
| 正值 | 从首次唤醒起计时，窗口到期再处理；之后的唤醒不续期 |
| 负值 | `NewManager` 报错 |
| `periodic` 模式下的非零值 | `NewManager` 报错 |

窗口是从首次通知起算的固定窗口，持续更新不会让截止时间不断后移。周期 tick 可以提前处理积压。显式 `Flush`、`Drain` 和 `Stop` 的最终 Flush 都不等待窗口。

合批只延迟同步循环对唤醒的处理。冻结、提交水位、可靠增量和快照预算都不变。它减少的是 Flush 和发送批次，提交时捕获变化的工作量不变，也不保证网络延迟。

举个例子：在确定性虚拟时间下每 1ms 提交一次、共 20 次，窗口为 0 / 5ms / 10ms 时分别发出 20 / 4 / 2 个更新帧，最终值都是 20，版本和增量基线都连续。

## Lockstep 历史的滚动裁剪

`History.TrimBefore` 原来每裁一次都分配并复制剩余帧。现在它只清除丢弃部分的引用、移动切片起点，只有大幅缩容时才复制剩余帧。历史裁空时释放底层数组。持续裁剪下，容量和保留窗口保持同一量级。

`History` 额外记录了完整底层数组的容量。只看移动后切片的 cap 会漏掉仍被保留的旧前缀。

使用 `ReadRange` 的注意事项：

- 返回的是连续的只读临时页，下一次 `Append` 或 `TrimBefore` 之后不能继续持有。
- 回放要长期保存时，复制需要保留的数据。
- 发送追帧时，页面先编码成独立字节再异步发送，不受之后裁剪的影响。
- `limit` 可以传 `math.MaxInt`，会按剩余长度截断。

`FrameID` 是 `uint32`。`TrimBefore` 按差值计算裁剪数量，帧号接近 `uint32` 上限时也不会溢出。Match 本身不支持帧号回绕。

微基准只含追加、裁掉一帧和读取 32 帧页，不含业务、网络和载荷分配。环境是 Windows/amd64、Go 1.27.0、Ryzen 7 5800H、`GOMAXPROCS=4`，每组 300ms × 3，取中位数：

| 保留窗口 | 原耗时 ns/op | 最终耗时 ns/op | 原 B/op | 最终 B/op |
| --- | ---: | ---: | ---: | ---: |
| 300 帧 | 7086 | 40.37 | 28159 | 67 |
| 18000 帧 | 346829 | 74.49 | 1309985 | 152 |

输出里的 0 allocs/op 是摊销后取整，偶发的扩容和缩容分配仍然存在。这个倍数不能当成整服吞吐的提升。

长局模拟的容量数据：推进 108000 次 Tick，10 位玩家每帧提交 8 字节输入，相当于 30Hz 下一小时的逻辑帧。保留 1800 帧时，底层帧数组峰值是 2560 个槽位。每 30 帧报告一次 hash 时，裁剪后最多保留 60 个报告帧。这里的峰值是帧数组容量，不是进程 RSS。

## Lockstep 自动保留窗口与追帧失败通知

`MatchConfig.HistoryRetainFrames` 控制自动保留的历史帧数，含最新帧：

| 取值 | 含义 |
| --- | --- |
| `0` | 取 `DefaultHistoryRetainFrames`，即 3600 帧（60Hz 下 60 秒，30Hz 下 120 秒） |
| `RetainFullHistory`（`-1`） | 关闭自动裁剪，历史和 hash 报告随对局增长，由宿主自己调用 `TrimHistory` / `TrimHashReports` |
| 其他值 | 必须不小于 `MinHistoryRetainFrames`，它等于 `ReplayHorizon`，即 64；更小的值（含 -1 以外的负数）在 `NewMatch` 时报 `ErrMatchConfigInvalid` |

hash 报告按 64 帧的步长跟随同一窗口裁剪。判定窗口更短时，宿主可以再调用 `TrimHashReports`。

`Tick` 先发出本次的追帧页，再裁历史。如果切帧后立即裁剪，从当前最早帧开始的追帧会在同一次 `Tick` 里就被判定越界，窗口实际比配置少一帧，“从最早帧追”永远失败。页面发出前已编码成独立字节，之后的裁剪不影响在途页。

### 追帧起点越界时

没有配置快照来源时，恢复方式默认是 catchup。catchup 模式下越界的追帧会立即失败：

1. `StartCatchup` 对已被裁掉的起点直接返回 `*CatchupUnservableError`，它包装了 `ErrCatchupUnservable`。关闭自动裁剪、由宿主手动裁剪时也一样。
2. 下一次 `Tick` 经可靠通道给该会话发一条 C9 恢复失败通知。在通知发出前，`CatchingUp` 仍为真。
3. Go 的 `FrameAssembler` / `robot.LockstepBot` 和 C# 的 `LockstepAssembler` / `LockstepClient` 收到通知后终止本场，不再请求追帧。
4. 计数 `lockstep.catchup.unservable.total` 加一。

起点 0 表示从头追，按帧 1 核对是否越界。历史裁空后用内部起点判定，不会把“已裁空”当成“全部可服务”。

C9 通知现在是 v2，带失败原因：

```text
notice = magic(0xC9) version(2) reason(uvarint) from(uvarint) start(uvarint)
```

`from` 是客户端缺的第一帧，`start` 是服务端当时仍保留的最早帧。`reason` 的取值：

| 值 | 常量 | 名称 | 含义 |
| ---: | --- | --- | --- |
| 1 | `RecoveryHistoryTrimmed` | `history_trimmed` | 起点已被裁出历史 |
| 2 | `RecoverySnapshotUnavailable` | `snapshot_unavailable` | 快照来源连续失败达到 `MatchConfig.CatchupMaxFailures` |
| 3 | `RecoverySnapshotTooLarge` | `snapshot_too_large` | 快照超过 `SnapshotConfig.MaxBytes` |
| 4 | `RecoveryExpired` | `recovery_expired` | 恢复期间钉住的历史超过 `PinFrames` 上限 |

客户端收到通知后的处理由业务决定，例如踢出、回大厅或开新局。用法见 [Sync 使用指南](guide/04-sync.md) 的“越界的处理：按恢复方式区分”一节。

## Lockstep 快照恢复

快照恢复让断线超过保留窗口的会话也能回到对局。服务端按 `MatchConfig.Recovery` 判定走追帧还是走全量快照。用法见 [Sync 使用指南](guide/04-sync.md) 的“落后的会话怎样回来：追帧、快照或自动”一节，实现契约见 [Sync 实现篇](impl/04-sync.md) 的“2D. Lockstep 快照恢复”一节。

### 恢复方式

| `Recovery` | 行为 |
| --- | --- |
| `RecoveryUnset`（零值） | 配了 `Snapshots.Provider` 时解析为 `RecoveryAuto`，否则为 `RecoveryCatchup` |
| `RecoveryCatchup` | 只追帧，越界即失败并发 C9 通知 |
| `RecoverySnapshot` | 每个追帧请求都先发全量快照，再从快照帧之后追帧 |
| `RecoveryAuto` | 缺的帧都还在窗口内、且缺口不超过 `Snapshots.AutoCatchupMaxFrames` 时追帧，否则发快照；`AutoCatchupMaxFrames` 为 0 时只看窗口 |

`RecoverySnapshot` 和 `RecoveryAuto` 要求 `Snapshots.Provider` 与 `Reliable` 都非 nil，否则 `NewMatch` 报 `ErrMatchConfigInvalid`。在这两种模式下越界时，`StartCatchup` 不再返回 `*CatchupUnservableError`，而是返回 nil，在之后的 Tick 里取快照、分块下发、从快照帧续帧。只有快照路线最终失败才发 C9 通知。配了 Provider 但显式设成 `RecoveryCatchup` 时，行为和没配 Provider 一样。

`SnapshotConfig` 的字段，只在 `Provider` 非 nil 时生效：

| 字段 | 缺省 | 含义 |
| --- | --- | --- |
| `Provider` | nil | 业务快照来源；配置后 `Recovery` 零值解析为 `RecoveryAuto` |
| `AutoCatchupMaxFrames` | 只按窗口判断 | auto 模式的缺口阈值 |
| `MaxBytes` | `DefaultMaxSnapshotBytes`，4 MiB | 快照大小上限，不能超过 `MaxSnapshotBytes`（64 MiB） |
| `ChunkBytes` | `DefaultSnapshotChunkBytes`，16 KiB | 一个分块的数据字节数；加上分块头后不能超过可靠通道声明的单条上限 |
| `BytesPerTick` | `DefaultSnapshotBytesPerTick`，64 KiB | 随链路放慢的通道上，每会话每 Tick 最多发起的快照字节 |
| `UnpacedBytesPerTick` | `DefaultSnapshotUnpacedBytesPerTick`，16 KiB | 只准入的通道上，每会话每 Tick 的快照字节 |
| `FetchTimeout` | `DefaultSnapshotFetchTimeout`，2s | 一次 Provider 调用的时限 |
| `PinFrames` | `HistoryRetainFrames` | 恢复期间历史最多比保留窗口多留的帧数 |

任何字段为负数时 `NewMatch` 报 `ErrMatchConfigInvalid`。

### 快照来源

业务实现 `SnapshotProvider`，快照内容来自服务器参考模拟发布的检查点。框架不会凭输入历史自动生成权威快照。

- Provider 在 Match 自己起的 goroutine 上调用，不在调用 `Tick` 的协程上，也不在 Nest worker 上。`Tick` 只非阻塞地收结果。
- 同一局同一时刻至多一次调用在途。多个会话同时等快照时共用这一次的结果。
- 实现可以阻塞，但要响应 ctx，超时由 `SnapshotConfig.FetchTimeout` 控制。
- 实现必须并发安全，不能直接读房间 owner 独占的模拟状态，要读发布出来的不可变检查点。
- 返回的 `Snapshot.Data` 框架不复制，交出后业务不能再修改，多个恢复中的会话共用同一份。

### 下发与节流

快照以 `CA 01` 分块经可靠通道下发。首块带 SHA-256 摘要和可选的状态 hash。每个会话同时只有一批在途。快照之后，从快照帧 +1 续发历史页。

节流按可靠通道的类型选预算：

| 通道 | 每会话每 Tick 预算 |
| --- | --- |
| 发送随链路放慢的通道（实现 `nettransport.ReliablePacer` 且返回 true，例如嵌入 TCP） | `SnapshotConfig.BytesPerTick` |
| 只做准入、不随链路放慢的通道（独立 Gate 的 `gate.Transport`） | `SnapshotConfig.UnpacedBytesPerTick`，它就是这类通道上的快照发送速率，要低于最慢的目标链路 |

恢复期间历史被钉住，最多比保留窗口多留 `PinFrames` 帧。`PinFrames` 为 0 时取 `HistoryRetainFrames`，即最坏两倍窗口。超过的会话放弃恢复，收到 `recovery_expired` 通知。

### 客户端接入

| 客户端 | 接入点 |
| --- | --- |
| Go | `FrameAssembler.Receive` 交出快照，业务恢复状态并核对 hash 后调用 `ResumeAfterSnapshot(Snapshot.Frame)` |
| Go 机器人 | `robot.LockstepBotConfig.Restore` 回调，返回恢复后的状态 hash |
| C# | `LockstepClient` 构造时传入 `restore` |

`Restore` / `restore` 为 nil 时，客户端收到快照即终止。Go 机器人有一个例外：没有设置 `Simulate` 与 `Hash` 的纯线协议 bot，在快照带状态 hash 时直接以它为新的链值续帧。

### 已提交门

有的宿主“先切帧、后提交、提交后才广播”，例如 MOBA 的 `Room`。这类宿主要配 `MatchConfig.CommittedFrame`。

配置后，追帧页和取快照的上界都停在已提交帧。空闲的恢复会话落进冗余包覆盖范围后即切回实时。`CommittedFrame` 为 nil 时表示切出即提交，行为不变。

这道门只管 Match 经可靠通道发出的追帧页和快照。实时广播发什么仍由宿主的 `Datagrams` 决定，宿主要自己把实时广播挡到提交之后。`CommittedFrame` 在调用 `Tick` 的协程上调用，只在有恢复中的会话时调用，不能阻塞。宿主提交落后切帧超过 `RedundancyDepth-1` 帧时，恢复中的会话会一直经可靠通道逐页跟随，不切回实时广播。

### 失败计数

恢复进行中的会话被拆掉时，计一次 `lockstep.snapshot.failed.total{reason="detached",transfer="recovery"}`；后台下载中途被拆掉记在 `transfer="download"` 下。拆掉包括 Detach、`DetachSession`、`DetachSpectator`，以及同一席位 Attach 到新会话。这样独立 Gate 下“断开、重连、从头重传”的循环会在失败指标上看到。已经在发失败通知的恢复不重复计，普通追帧不计，`Match.Close` 不计。

### 性能与默认窗口

没有恢复中的会话时，`Tick` 只多一次空 map 判断，也不经过已提交门。加入快照恢复前后对照 `BenchmarkHistoryRollingWindow` 和 Match Tick，benchstat 没有差异。加入已提交门前后，`BenchmarkMatchTickTenPlayers` 从 1.147µs 到 1.079µs，p=0.616，n=10，分配不变。

默认窗口仍是 3600 帧。快照让窗口不再决定“断线多久还能回来”。但 3600 帧在 10 席下每局只有约 1.5MB，缩短窗口省下的内存不多，却会把更多短断线推到更贵的快照上，还要依赖业务的检查点间隔。要调整，先按真实断线分布和快照大小测量。

在本机限速代理下：嵌入 TCP 在 256 KB/s 和 64 KB/s 下传 1 MiB、4 MiB 快照都能恢复，连接不断，传输耗时和“大小 / 速率”之比在 1.00～1.04。独立 Gate 在 64 KB/s 传 1 MiB、256 KB/s 传 4 MiB 时，被 Gate 写 socket 超时断开，重连后从头再传，没有恢复成功。

## 自己跑测试与基准

回归测试：

```sh
go test ./framework/sync/... ./wiring/nest -count=1
go test -race ./framework/sync/entitysync ./framework/sync/lockstep ./wiring/nest -count=2
```

跑基准时，在同一台机器、同一工具链、同样的参数下，先后跑优化前和优化后的版本，保存全部样本和分配量。跑性能时不要并发执行 build 或 race。微基准不能用来推断端到端 P99 或跨机容量。

和基线对照时，两边要跑同一份基准代码：只把新的 benchmark 文件带回基线版本，不要把优化后的生产代码一起复制过去。

Flush、AOI 事件归集和 Lockstep Tick 的基准（PowerShell）。先切换到要对比的源码版本，并确保它有同样的 benchmark 文件：

```powershell
$env:GOWORK='off'
$env:GOMAXPROCS='4'
go test ./framework/sync/entitysync ./framework/sync/entitysync/policy ./framework/sync/lockstep -run '^$' -bench 'Benchmark(ManagerFlush|AOIEventCollection|RelationUpdates|MatchTickTenPlayers)$' -benchmem -benchtime=200ms -count=3 -timeout=5m
```

当前源码里已经没有 `BenchmarkRelationUpdates`，在当前版本上跑，这条命令只会跑另外三个基准。

AOI 批量重算用同样的环境变量：

```powershell
go test ./framework/sync/entitysync/policy -run '^$' -bench '^BenchmarkAOIBatchRecompute$' -benchmem -benchtime=200ms -count=3
```

候选计算优化那组用 `-benchtime=300ms`，分别在基线 `1560fc2d` 和修改后的版本上跑。Flush 用已有的 `BenchmarkManagerFlush`。

Lockstep 历史滚动裁剪：

```sh
go test ./framework/sync/lockstep -run '^$' -bench '^BenchmarkHistoryRollingWindow$' -benchmem -benchtime=300ms -count=3
```

做前后对照时，把当前的 `history_long_test.go` 放到旧版本的 worktree 里，只运行 benchmark。

`RelationSource` 的三个基准 `BenchmarkRelationUpdates`、`BenchmarkRelationSetSize` 和 `BenchmarkRelationMemberChange` 已随实现删除，只能在提交 `d2c2cdce` 之前的版本上运行：

```sh
go test ./framework/sync/entitysync/policy -run '^$' -bench '^BenchmarkRelationUpdates$' -benchmem -benchtime=500ms -count=3
go test ./framework/sync/entitysync/policy -run '^$' -bench '^BenchmarkRelationSetSize$' -benchmem -benchtime=300ms -count=3
go test ./framework/sync/entitysync/policy -run '^$' -bench '^BenchmarkRelationMemberChange$' -benchmem -benchtime=500ms -count=3
```

## 限制

### 性能数据

- 本文所有基准都在 Windows/amd64 本机测得，只覆盖各自的微场景。集中热点和真实业务负载下的 AOI、Flush 开销没有目标环境数据，上线前要按“在目标环境验证”一节压测，并做自己的容量测试。
- AOI 小批次用 4 个 worker 可能比 1 个更慢，默认 worker 配置没有为此调整（`InterestConfig.Workers` 零值取 GOMAXPROCS），小批量场景请用自己的负载对照后再定 worker 数。
- 共享关系视野的扇出成本等于变化量乘挂接人数，大联盟规模还没有压测，用大联盟前请先按自己的规模测。
- 开启 `on_change_batch_window` 会增加唤醒前的等待，对延迟敏感的服务保持 0。

### 玩家 Controller

- Controller 的 nil 响应处理不防重复请求，也不阻止业务调用两次 `Session.Reply`，回包次数要由业务自己保证。
- 删除协议不会删除对应的 Controller 方法，修改签名后要手动调整方法并重新编译。

### Lockstep 历史与恢复

- 默认 3600 帧不一定适合你的游戏，按“允许断线秒数 × 帧率”核对，不够就调 `HistoryRetainFrames` 或接快照恢复。
- 恢复方式是 catchup 时（没配 `SnapshotProvider` 的默认），断线超过保留窗口的追帧返回 `ErrCatchupUnservable`，会话只会收到恢复失败通知，业务要自己决定重新入场、踢出、回大厅或开新局。
- 框架不会从输入历史推出权威快照，越界恢复要靠业务的服务器参考模拟提供 `SnapshotProvider`。
- `ReadRange` 返回的页在下一次 `Append` / `TrimBefore` 后失效，要长期保存回放就先复制。
- Match 不支持帧号回绕，`FrameID` 是 `uint32`，对局帧数不能超过它的上限。
- C9 v2 和 `CA 01` 不兼容旧客户端，旧 SDK 会把它们当坏包终止，升级时服务端和 Go / C# 客户端要一起换。
- 独立 Gate 下快照传输可能被 Gate 写 socket 超时断开并从头重传，要把 `UnpacedBytesPerTick` 配得低于最慢目标链路，并盯住 `lockstep.snapshot.failed.total{reason="detached",transfer="recovery"}`。
- 快照恢复没有在真实移动网络和跨机环境下验证，C# 的 SHA-256 也没有在 Unity 编辑器和 IL2CPP 上验证，需要在目标环境自己验收。
- 持久对局 `Room` 没有覆盖真实 WAL 的提交延迟分布，也没有覆盖宿主交接和快照恢复同时发生的情况。
