# navmanager：按帧固定导航快照

普通 Go 包，不读 world，不启动全局服务。一个 `*Snapshot` 绑定发布序号以及（1）`navbake.State` 内的三角几何、每 tile 缓存和可查询图，或（2）普通 `navasset.Mesh` 与自定义源字节。`Pin()` 是一次 atomic load；CAS 成功才换版，初版 revision = 1。每次发布创建新包装，即使几何没变也不复用旧快照身份。旧帧和在飞查询持有指针即可保活，无须 Release。不要复制 Manager，也不要给 `*snapshot` 整体赋值；调用和传递 `Pin` 返回的原始指针，不用结构体副本充当已发布身份。`Pin` 对 nil receiver / 未初始化的 Manager 返回 nil；其他方法要求已通过 `New` 构造。

## 接入 API

```go
New(initial *navasset.Mesh, opts Options) (*Manager, error)
// Options: QueryWorkers, QueryQueue, BuildWorkers, BuildQueue int; InitialSource []byte; InitialBake *navbake.State; ObserveQuery func(QueryTiming)
(*Manager).Pin() *Snapshot
(*Snapshot).Revision() uint64
(*Snapshot).Source() []byte                  // 独立副本
(*Snapshot).Bake() *navbake.State            // 独立只读头；普通模式返回 nil
(*Snapshot).Mesh() *navasset.Mesh            // 独立的只读 Mesh 头，共享不可变几何
(*Snapshot).Route(start, goal navasset.Vec3, verticalTolerance float64) (navasset.RouteResult, error)
(*Snapshot).RouteContext(ctx context.Context, start, goal navasset.Vec3, verticalTolerance float64) (navasset.RouteResult, error)
(*Manager).TryRoute(ctx context.Context, s *Snapshot, start, goal navasset.Vec3, verticalTolerance float64) (Ticket[RouteResult], error)
(*Manager).TryRebuild(ctx context.Context, base *Snapshot, op BuildFunc) (Ticket[BuildResult], error)
(*Manager).Close()

type BuildFunc func(context.Context, *Snapshot) (Candidate, error)
type Candidate struct { Mesh *navasset.Mesh; Source []byte; Bake *navbake.State }
type Ticket[T any] struct { RequestID uint64; Done <-chan T }
// RouteResult: Snapshot *Snapshot; RequestID uint64; Path navasset.RouteResult; Err error
// BuildResult: Base, Published *Snapshot; RequestID uint64; Operation BuildFunc; Err error
(RouteResult).Matches(tick *Snapshot, latestRequestID uint64) bool
```

在模拟线程的 **tick 入口** 只 `tick := m.Pin()` 一次；所有单位共享这份指针。取得输入值后调用 `t, err := m.TryRoute(ctx, tick, from, to, dy)`。受理成功才在该单位上记下 `latest = t.RequestID`。后续 tick 从 `t.Done` 非阻塞取结果，先 `r.Matches(tick, latest)` 再判断 `r.Err`，最后由模拟线程决定是否应用 `r.Path`。`Matches` 只表示身份与请求号匹配，**不**表示寻路成功；同一帧内即使后台已发布，也不要重新 `Pin()` 检验旧结果。revision / request ID 都不是跨 manager 的全局身份。调用者负责单位是否已死亡、换目标等 gameplay 条件。同步 `tick.Route(...)` 不经池，会占用调用者线程。

## 构建操作和冲突

**动态分块几何（优先使用）**：由后端（`Full` / `Update`、`Change` 与 `roost.navsource` 格式见 [navbake](../navbake/README.md)）全量构建一次 `state`，调用 `New(nil, Options{InitialBake: state})`。在 `BuildFunc` 中调用 `next, err := backend.Update(ctx, base.Bake(), change)`，返回 `Candidate{Bake: next}, err`。`change` 是调用者已准备好的不可变操作。State 是唯一权威来源，图只能取自 `state.Mesh()`；不要把 tile 缓存交给外部序列化，也不要独立发布几何。只复制 State/Mesh 的值头，共享底层的只读数据。一起传独立 Mesh 或非空 Source 会得 `ErrInvalidBake`，已绑定 Bake 的地图也不能退回单图模式。两个构建任务即使拿到同一版 State，仍只有一份包含几何、缓存、图的候选能赢得 CAS。

CAS 检查的是预期快照，`IsSuccessorOf` 另外检查候选**确实由该版 State 直接更新而来**。旧候选即使配上新的预期快照重提也只会得到 `ErrInvalidBake`；复用当前 State、退回旧版或拿无父的 Full 覆盖已绑定 State 同样不行。一次操作中的多个变更应传给一次 `backend.Update(ctx, base.Bake(), changes...)`，不要先连做数次 Update 再提交孙辈。普通网格可显式采用第一份兼容 Bake 作为新权威源；在这次转换前没有可检查的几何父状态，因此调用者负责选对初始 State。从下一版起必须通过直接父状态校验。

**普通网格 + 可选复制字节**：`BuildFunc` 应封装不可变的**原始操作**（如“增加障碍 A”而不是完整的、基于旧图的最终障碍列表）。在回调执行时，从传入 `base.Source()` 解码权威源，应用操作，生成匹配的 mesh 和完整新源，返回 `Candidate{Mesh: mesh, Source: newBytes}`。manager 不理解业务编码，不替调用者证明新图确实来自新源。`nil` 源表示没有额外数据，不表示“沿用”；要保留请显式返回 `base.Source()`。不要在回调里修改 world、向外部 store 提交或逃逸可变借用。初始源在 `New` 中复制；回调返回即移交候选，发布前再复制字节；已提交的输入不得在复制期间并发写。取源得到独立副本，取 mesh 得到独立的结构体头，索引/网格底层只读。

旧 base 仍可提交。已过时的构建任务可在调用 op 前被拒为 `ErrConflict`；执行期间才被抢先发布，则 CAS 失败也返回同一错误。`r.Published` 仅在成功时非 nil。冲突结果带原 `r.Base` 与 `r.Operation`，**不会重新执行**。上层应检查操作仍有效、能否合并，必要时重新声明覆盖/删除语义，才在最新 base 上显式重提（同一条操作会得到新 request ID）。失败、取消、空 mesh、单位/坐标或 agent 参数不兼容均不发布。若操作始终捕获旧完整源，在新 base 上重提仍会丢更新；manager 无法修正这种业务回调。

## 队列、取消与关闭

- A* 查询和局部重烘各自使用一个 `infra/base/worker.Pool`。`QueryWorkers` / `BuildWorkers` 是各自固定的消费者数，`QueryQueue` / `BuildQueue` 是整条通道共享的 FIFO 等待位置数，不按 worker 倍增，也不含正在执行的任务。请求不按 ID 哈希；哪个 worker 先空闲就能取下一项，多 worker 不保证完成顺序。一个通道满了不占用另一个通道的名额。满时 `Try*` 返回 `ErrBusy`，无 ticket、不消耗请求号；调用者可降频或稍后再试。
- `Options{}` 默认查询 **2 执行 + 64 等待**，构建 **1 执行 + 8 等待**。每个字段为 0 时单独取默认；负数或超过 256 个 worker / 65536 个等待位置无效。池仅在 `New` 时启动固定的消费循环，不按请求建立池或启动 worker。
- `Try*` 不等待队列位置或任务完成；短锁仅协调受理和关闭通道；`Pin`、快照查询、发布 CAS 均不取此锁。Close 在与发布相同的原子指针上 CAS 安装关闭哨兵，故即使构建已通过所有前置检查，其晚到的 CAS 也不可能覆盖关闭状态。哨兵解出的是最后发布的原始指针，不会破坏 `Matches`。不是全程序 wait-free。受理失败无结果通道；成功恰好产生一个结果然后关闭通道，不等待接收者。通过传入的 context 取消，没有每请求常驻 goroutine。取消排队的任务在轮到它时完成；取消不会立即腾出队列位置。
- `Close` 停止受理和发布，通知在执行的工作取消，排空已受理任务，等待两池退出；并发/重复调用都等待同一次关闭。`Pin()` 在关闭后仍读最后发布值，旧快照仍可同步查询。与关闭竞争的构建在关闭截止点前已提交则成功，否则不发布。与主动取消竞争的提交，以提交前最后一次取消检查为界；已经提交的结果不因稍后取消而撤销。
- worker 把调用者与池关闭的取消信号合入同一上下文，传入 `navasset.Mesh.RouteContext`；投影、搜索、路径还原均可配合取消，错误结果不带路径。同步 `tick.Route` 不绑定池生命周期。构建回调必须检查 ctx 并最终返回；不可在同一池回调里等待依赖该池空闲的工作，也不能从回调调用这个 manager 的 `Close`。不会为未配合取消的外部代码另起 goroutine 将其遗弃。
- **panic 按 ticket 隔离。** 寻路或 `ObserveQuery` 统计回调 panic 时，即使已算出路径，也返回携带原快照和请求号的 `ErrQueryPanic`，不交付路径。构建回调 panic 返回 `ErrBuildPanic`，保留原 base、操作和请求号，`Published` 为 nil。可用 `errors.Is` 判断；两种失败都不重试、不终止消费者，下一项仍会得到处理。`ObserveQuery` 在查询 worker 上同步执行，应快速返回，并能安全地被多个 worker 并发调用。
- request ID 或 revision 到达 `uint64` 上限后不回绕；耗尽的是请求号时拒绝新请求，耗尽的是 revision 时仅拒绝新发布。新建一个 manager 可开始新的独立版本域。

## 验证

```sh
GOPROXY=off go test -race ./gameplay/navmanager
GOPROXY=off go vet ./gameplay/navmanager
# 可选：构建 tools/navrecast 的真实 helper 后，验证生成图、状态头部隔离及跨包重基。
ROOST_NAVBAKE=/absolute/path/to/roost-navbake go test -race -tags=navintegration ./gameplay/navmanager ./gameplay/navbake
```

普通测试用屏障控制两次查询/构建的交错，不靠 sleep 猜调度；覆盖查询与重烘同时占满各自的并发名额、FIFO 与背压、搜索/统计/构建 panic 后继续消费、并发关闭中的 panic 与排空、丢弃完成通知、取消、溢出、陈旧结果和 CAS 输家显式重基。集成测试使用实际 Recast 产物，不从测试代码伪造可加载的 tile 缓存。
