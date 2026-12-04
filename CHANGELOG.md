# Changelog

本文件从 v1.6.2 起维护；更早版本见 git 历史。格式遵循 Keep a Changelog，版本号遵循语义化版本。

## [Unreleased]

- **开房间（Lobby / Relay）**：新建大厅工程独立部署 Rank，只有大厅业务通过内部 RPC 使用，不新增玩家榜单接口。另补[游戏层发送规则](docs/framework/RELAY.md#4b-游戏层发送准则)，区分可覆盖状态和不能跳过的事件，不改 Relay 协议或 SDK。

- **基准证据不再带本机信息**（2026-12-02）：弱网与性能脚本的 `uname -a` 改为 `uname -srm`，不再写主机名；`scripts/client/weaknet/compare.py`、`summarize.py` 写进证据 JSON 的路径改为仓库相对路径或文件名，`case.json` 的 `server_hostname` 换成 `server_host`（`linux-vm` / `local`）。已提交的基准文本、zip 与 pprof 中的本机用户目录、临时目录、主机名和本机应用路径已替换为占位符（`<worktree>`、`$WORK`、`<host>` 等），数值不变。见[弱网工具说明](scripts/client/weaknet/README.md#证据与可重复性)。

- **Dual 共享窗口与托管客户端背压收尾**（2026-12-02）：修复恢复 lane 已读走的窗口仍挡住实时写入的问题；Go 的阻塞写按 Session 计数，探测所有仍占用共享容量的 lane。修复 C# inbox 满时 native 未读数据让驱动线程忙转：raw poll 等新网络事件、wake 或协议定时器，关闭后的未读数据仍先交付；高层 native 读取已有数据仍立即返回。native 接管测试偶发失败已通过单 record 消费确定性定位为断言时序：完整字节交付可能早于后续重放副本被读取，现按各自完成条件在原期限内验证，未放宽协议期限或容量。Wire v4 和公开函数签名不变，需重建 native 插件。见 [Dual 设计与验证](docs/framework/GATE-DUAL-TRANSPORT.md#验证入口与使用边界)。

- **快照字节与失败指标区分恢复和后台下载**（2026-12-02）：`lockstep.snapshot.bytes.total` 与 `lockstep.snapshot.failed.total` 增加 `transfer` 标签，`recovery` 是强制恢复，`download` 是后台下载检查点。恢复失败时玩家卡住，下载失败时玩家照常在玩，原来两者混在同一组序列里，失败告警会被下载噪声触发。取快照失败仍按每次 Provider 调用计，一次调用同时服务两类会话时各计一次。**升级要求**：按 `reason` 告警或画图的规则加上 `transfer="recovery"`，否则会把下载也算进去；只按指标名加总的不受影响。见 [OBSERVABILITY](docs/framework/OBSERVABILITY.md)。

- **Dual 审查修复：接收窗口、优雅关闭、握手限流与快照屏障**（2026-12-02）：Wire v4 消息头 [28:32] 由保留零改为 `held`（已确认未读块数），发送方把对端未读部分计入窗口，慢读者让写方背压，不再把对端接收缓存写满后被当作协议错误关掉会话；Go `Conn.Close` 先送完已写数据再发 Close，对端读完已收齐的数据才得到 `io.EOF`，native / C# 收到 Close 同样先交付再报关闭。握手限流拆成 TCP、UDP open、UDP confirm 三份，UDP 垃圾包不再挤掉 TCP / Hybrid 握手；UDP 暂时发送错误按丢包处理，TCP 认证失败时关掉 TCP 并归还中转预留，KCP 已在途的块不因 TCP 断开重复入队，非绑定地址的 UDP 包不推进防重放窗口。Match 发完快照尾块后经新的 `nettransport.ReliableFlusher` 等恢复 lane 被确认，实时帧不再越过快照尾块。C# Dual 传输改为独立驱动线程，不再每 5ms 轮询。**升级要求**：`lockstep.NewTCPSender` 新增第 6 个参数 `flushWritten`（接 `TCPRuntime.FlushLockstepSessionWritten`；没有 TCPRuntime 的接入传返回 nil 的空函数），生成的 game-demo 与弱网工具已同步；Go 与 native / C# 客户端须同版本（旧端会拒绝非零 `held`）。见 [Gate Dual 传输](docs/framework/GATE-DUAL-TRANSPORT.md)。

- **Dual 配置在启动前按完整规则检查**（2026-12-02）：`max_buffered_bytes` 下限改按 bulk 通道算（最大帧 + 分块头 + 给实时通道留的 16KiB + 32B），原来恰好放下最大帧的值会让恢复快照一直 `ErrCapacity`。新增 `gateway.ValidateTCPConfigSection`，独立 Gate 生成的 `ValidateConfig` 对 Mod Init 用的同一份配置跑它，与原 TCP 同端口、容量不足在 `--check-config` 就拒绝。`SnapshotConfig.DownloadSender` 与实时 / 恢复发送器都是 `TCPSender` 且消息号相同时 `NewMatch` 拒绝。已生成的工程要重新生成 Gate Mod 才有新的检查。见 [Gate Dual 传输](docs/framework/GATE-DUAL-TRANSPORT.md#gate-配置)。

- **Dual 实时消息与快照顺序隔离**（2026-12-02）：Wire v4 在同一传输 Session、每个方向中区分实时与恢复两条可靠有序 lane，各自维护序号和连续确认；共享原来的缓存上限、身份、epoch 与接管期限。Gate 的 Written 快照路径明确选恢复 lane，快照、追帧及恢复失败通知保持同 lane 顺序；普通回复和实时帧不再等待恢复 lane 的缺口。跨 lane 不保证先后，接收端只交付完整消息，不能用 RS Seq 充当跨 lane 依赖。Go/native 必须一起更新并重建插件，不兼容旧 Dual Wire；原 TCP/WebSocket 与内部 NATS 不变。强制恢复仍需基线，回执变快不表示模拟已恢复；测试新增“安装基线后首个实时帧”指标，实测与剩余长尾见[报告](docs/performance/GATE-DUAL-WEAKNET.md)。

- **Lockstep 后台快照下载**（2026-12-02）：增加 `SnapshotConfig.DownloadSender` 与 `StartSnapshotDownload` / `SpectatorSnapshotDownload`，使用独立消息路由重组检查点，实时帧继续发送；不替换正在运行的模拟、不续发恢复历史。真正的恢复优先取消下载，保持分块、背压和失败上限；强制恢复仍等待完整基线。Go/native 4MiB 弱网对照、原暂停原因和 Dual 长尾分母见[报告](docs/performance/GATE-DUAL-WEAKNET.md)。

- **弱网验收路径修正**（2026-12-02）：双点抓包与无 Roost 的 TCP 探针将下行停滞定位到 Colima/Lima 用户态 TCP 转发路径；弱网工具默认使用 Linux 内核直连，并补齐 Linux PhysX 服务端构建、连接级抓包和复跑入口。52 条有效 TCP/Hybrid 样本全部收齐业务回执，4 条宿主休眠干扰样本保留并单独补测；未修改生产传输策略、SDK 超时或宿主共享虚拟化工具。根因证据、上游机制推断和当前对照见[弱网报告](docs/performance/GATE-DUAL-WEAKNET.md)。

- **Dual 小包发送与 native 唤醒**（2026-12-01）：Go 新入队 KCP 数据立即执行一次 Flush，消除双层定时等待；固定上游 v5.6.72 核心并仅公开原 Flush，保留来源/许可证/哈希，不改拥塞与重传算法。native request/cancel/stop 主动唤醒网络线程，取消或过期队首不再让有效尾项逐个等待空闲轮询。Wire v3、Session 顺序/续传、超时和内部链路保持原契约；平台插件需重新构建。加入确定性首包/重复 Flush 负控、取消队列回归与唤醒前后对照，实测见[弱网报告](docs/performance/GATE-DUAL-WEAKNET.md)。

- **Dual 弱网修复与混合分流**（2026-12-01）：Wire v3 在 Hybrid 中让一次写入达到 16KiB 的大块使用现有 TCP，小消息继续 UDP/KCP，共享 Session 序号、有界乱序缓存与连续确认；TCP 大块软停滞只经 KCP 补发当前未确认范围，硬关闭才永久退回 KCP，UDP 失效时仍由 TCP 接管全部数据。备用 TCP 只保留一条未应答探活，减少全断恢复前的旧控制积压。认证 UDP 累计 ACK/探活不占 KCP 队列，RS 整帧原子准入、TCP 记录合并写入；嵌入 Gate 的可靠快照保留有界发送进度约束。另修复请求 payload 在回复前归还池导致内容串写，以及接管期限和真实关闭错误丢失；native 已有接收缓存时不再额外等待 socket。Go/native 必须一起升级，不保留旧 Wire 分支；内部 NATS 不变，不放宽期限/预算，不关闭 KCP 拥塞控制或采用实验性重传算法。实际 TCP 对照与失败分母见[弱网报告](docs/performance/GATE-DUAL-WEAKNET.md)。

- **Gate 弱网性能对照**（2026-12-01）：增加正式 Robot / Lockstep / PhysX Room 的 TCP 与 Hybrid 包级 netem 对比、快照目标玩家与其他玩家分组统计、失败和未完成分母，以及 Linux 直接链路复核入口。新增真实 C ABI native 的弱网入口，沿用 SDK 的有界准入与请求期限；修前失败与修后数据分别保留，旧矩阵的宿主休眠影响有显式标记。快照、接管、普通输入、SDK 失败分母和线上包计数分别报告，短时 netem 不等于生产容量或移动设备验收。详见[弱网报告](docs/performance/GATE-DUAL-WEAKNET.md)。

- **Gate 双链路传输**（2026-12-01）：增加独立 Dual 监听，提供 TCP-only、KCP/UDP-only 和 Hybrid。Hybrid 小消息默认 UDP、≥16KiB 的写入优先 TCP，在 UDP 活性或交付停滞后由原 TCP 续传未确认字节，保持同一次鉴权、Binding 与业务连接，不触发业务断线；内部 NATS 与 PB/Sync/Room/Lockstep 载荷不变。Gate 生成接线、Go Robot、native 与 C# 共用新协议；旧 TCP/WebSocket 仍保留。客户端需固定服务端公钥并更新原生插件。接管只覆盖同一 Gate 进程内的既有会话，容量与超时边界见 [双链路手册](docs/framework/GATE-DUAL-TRANSPORT.md)。

- **依赖安全升级**（2026-12-02）：`github.com/klauspost/compress` v1.18.5 → v1.18.7（CVE-2026-63209），`github.com/go-chi/chi/v5` v5.3.0 → v5.4.0（CVE-2026-114437）。core 没有用到两个公告涉及的函数：Mongo 驱动经 Snappy 引入 S2 包，但不调用 `s2.NewDict` / `Dict.Encode`，构建产物里也没有这两个符号；chi 只用路由，没有导入含 `ClientIPFromXFF` 的中间件包。生成工程按最小版本选择随新版 core 拿到修复后的版本。
- **WorldTBS 撤回后重排不再复用修订号**（2026-12-02）：`Agenda` 的修订号改由整个 Agenda 统一递增发放，撤回一份未封盘的名单、再用同一个 ID 重排后，撤回前读到的修订号不会再改写或撤掉新名单，迟到的 `Replace` / `Withdraw` 返回 `ErrRevision`。同一笔编辑的重试按“上一次编辑前的修订号”识别，照旧返回成功。见 [WorldTBS](docs/framework/WORLD-TBS.md)。
- **多刚体查看器的旋转偏移校验与服务器一致**（2026-12-02）：Unity 查看器按 double 累加四元数模长平方、全零判断与服务器相同，容差 1e-4 边界附近服务器能发布的骨骼偏移，查看器加载关卡时不再拒绝。见 [物理房间服务](docs/framework/PHYSICS-ROOM-SERVICE.md)。
- **伴生 Kind 避开主实体用常量声明的 Kind**（2026-12-02）：`//roost:entity` 没写 `id=`、只写 `entityKind=<常量>` 时，ID 扫描从同包整数常量求出 Kind（字面量、类型转换、iota 与加减乘），DAO 声明伴生不再分到同一个号、启动时 `duplicate entity builder` panic。已经分重的工程见下面“自动重新分号”一条。见 [DAO 声明的伴生](docs/framework/DAO-ENTITY-RELATIONS.md)。
- **`roost generate --check` 也比较服务配置**（2026-12-02）：DAO 声明装配会在普通生成里给 `configs/service/*.yaml` 补缺失的段，`--check` 现在同样比较这些文件，漏带配置时报出来，不再说最新。补段只加缺失部分、不改已填的值。见 [生成器参考](codegen/docs/CODEGEN_REFERENCE.zh-CN.md)。
- **`roost module verify` 按已装模块推导应有的联动**（2026-12-02）：两个模块和联动 `requires` 的模块都装着时，缺 `modules.<模块>.with.<另一个模块>` 登记或登记的文件不在磁盘上，都记为 `<模块>+<另一个模块>` 失败并返回非零，不再因为登记一起丢了而整组不验。缺的联动用下面“补写缺的联动”一条补回。见 [模块目录](modules/README.md)。
- **点名两个已装模块时补写缺的联动**（2026-12-02）：`roost module add task bag` 同时点名两个已装模块时，缺登记或缺文件的这组联动会补写回来；没点名的照旧不动，已在的联动文件内容不同照样拒绝。工程可以不升级已装模块：用别的版本装的模块缺联动时，`module verify` 只在 stderr 提示、不算失败，点名补写也会拒绝。见 [模块目录](modules/README.md)。
- **伴生 Kind 撞了自己的主实体时自动重新分号**（2026-12-02）：旧版生成器分重的工程，`roost generate` 给伴生改分一个空闲的号并打印 `NOTE`；这种分配启动注册就 panic，号下不可能有存档。撞的是别的实体时停下并写明两种改法。见 [DAO 声明的伴生](docs/framework/DAO-ENTITY-RELATIONS.md)。
- **latest 版本策略不再把 core 往下拉**（2026-12-02）：`project sync` / `project deps` 对 latest 改用 `go get …@upgrade`，有更新就升到最新，没有就保持当前要求。原来的 `@latest` 在工程用 `replace` 指向本地检出时会把 core 降成零伪版本，代理没收录新 tag 时也可能回落到低于最低 core 的版本。见 [生成器参考](codegen/docs/CODEGEN_REFERENCE.zh-CN.md)。
- **`module verify` 按模块装的那一版口径核对**（2026-12-02）：安装时把清单的 `verify` 记进 `roost.yaml` 的 `modules.<name>.verify`，联动的记在 `with_verify.<另一个模块>`。工程不升级已装模块时，模块目录后来改了场景数，verify 仍按记下的口径核对，不再误报条数不对。更早装、没有记录且版本与目录不同的模块，跑它装进工程的全部顶层测试，要求通过、零跳过，不核对条数。见 [模块目录](modules/README.md)。
- **Nest 慢分发诊断的计时器按引擎复用**（2026-12-02）：原来放在进程级 `sync.Pool` 里，测试在 `testing/synctest` 泡泡中新建引擎时，泡泡里建的计时器会被并行测试里泡泡外的引擎取出 `Reset`，运行时 `fatal error: reset of synctest timer from outside bubble`，整包测试崩溃（game-demo 的 game 包满载时偶发）。改为每个 `NestMgr` 一个池，生产只有一个引擎，复用效果与分配数不变。
- **超限再通知测试改用可控时钟**（2026-12-02）：entitysync 的测试不再受调度停顿影响误报“间隔内重复通知”，运行时行为不变。

- **生成物要求的最低 core 提到 v1.62.0**（2026-12-01）：DAO 声明伴生生成的注册代码调用 v1.62.0 新增的 `entity.RegisterDeclaredCompanion`，v1.61.1 编译不了。`framework-compat` 的 minimum 组合同步钉到 v1.62.0。

## [v1.62.0] - 2026-12-01

- **公开文档改写与 `roost help` 新主题**（2026-12-01）：框架、模块、生成器、客户端、示例和性能文档改成先讲用途和最短用法、按任务组织、限制放在最后，去掉评审编号、验收流水和指向已删除文件的固定提交链接；事实与测量数字不变。不少标题改了名，外部指向旧锚点的链接需要更新。`roost help` 新增 `companion`、`remoteview` 两个主题，能力清单与命令参考补上对应条目。
- **roost-genre 入口**（2026-12-01），入口版本 2026-12-01.1：升级 roost-core 时读 CHANGELOG 里从当前版本到新版本的各节（`docs/release` 已不随仓库发布）；CHANGELOG 写明不兼容的变化时，按那一条的升级顺序做，涉及客户端的通知客户端重新同步。
- **多刚体角色复制**（2026-12-01）：`Level.Rigs` / `Spec.Rigs` 声明刚体组与骨骼映射，自动接入整组 AOI/LOD、唯一控制 Root 和整组传送；服务端原生关节断裂事实随 Nest 提交，关系变化与 Chunk 姿态共用 ACK、重发及原子解码。Unity 增加骨骼绑定和关系变化回调，保持服务器权威。关节无变化时只增加 4 字节/帧；映射不逐帧发送。协议改为 RP4、Level schema 3、Native ABI 4，不兼容旧格式；升级须重建原生库/服务、重新发布关卡并更新客户端。见[物理房间](docs/framework/PHYSICS-ROOM-SERVICE.md#多刚体角色)，带宽见[多刚体角色的复制带宽](docs/performance/PHYSICS-RIG.md)。
- **DAO 声明的伴生、managed 与 Mirror**（2026-12-01）：父 DAO 用 `entity:"companion"` 或 `entity:"companion,remote=managed"` 引用独立 DAO，生成器生成子实体、保留稳定 Kind、登记关系并自动装配运行依赖。伴生沿用主体 UniqueID，完整 ID 由各自 Kind 区分；Mirror 直接引用权威 EntityID。普通伴生随主体事务创建，managed 伴生在 Nest I/O 阶段自动准备；主体删档将固定伴生纳入同一事务，单独删除子实体被拒。普通本地 Entity 的 `remoteview` 经文件 WAL、Mongo 原子投影与可靠 outbox 发布，复用原快照读取链路，保留原业务持久级别。定义与生命周期见 [DAO 声明的伴生、managed 与 Mirror](docs/framework/DAO-ENTITY-RELATIONS.md)。
- **大世界回合战斗 WorldTBS**（2026-11-30）：新增 `gameplay/worldtbs`，按战线并行计算、按战区权威归并的单进程回合结算内核：一轮三个有序阶段（拦截、交锋、攻城），封盘清单、行动槽、共享护盾与一次反击、回合末跨区移交；内存账本与带单进程写锁的文件账本，部分发布后可用原清单重放；`Agenda` / `ClockWorker` 按截止时刻封盘派单。`cmd/worldtbs-replay` 重放一场固定的三回合野战与攻城并输出完整战报；可选业务模块 `worldtbs`（`roost module add worldtbs`）提供小型战役宿主和四个场景。`Config.DirectSiegeCommit` 是可选构图，默认关闭：打开后攻城出击方的提交直接等前相端点和各目标城主击，本机数据为同时在途时整批吞吐约 +26%，没有目标机验收。不接管地图、全局时钟或 Player DAO，不是跨机仲裁或生产持久层。见 [内核说明](docs/framework/WORLD-TBS.md)、[性能文档](docs/performance/WORLD-TBS.md)。
- **生成物要求的最低 core 提到 v1.61.1**（2026-11-28）：`companionOf` 生成的注册代码与新模块用到 v1.61 新增的 `entity.RegisterCompanionKind`、`CompanionID` 等接口，v1.60.0 编译不了；v1.61.0 已撤回，最低版本直接取 v1.61.1。`framework-compat` 的 minimum 组合同步钉到 v1.61.1。

## [v1.61.1] - 2026-11-28

- **撤回 v1.61.0**（2026-11-28）：v1.61.0 误带了不应公开的对照文档与配套的配置导入器（已删除），`go.mod` 声明 `retract v1.61.0`，请改用 v1.61.1。v1.61.1 的功能与 v1.61.0 相同，只少了这部分内容；早先文档与注释里对外部项目的点名一并去掉，心跳调度基准原型改名为 `MultiRing`（`gameplay/heartbeat/internal/bench`，内部包）。

## [v1.61.0] - 2026-11-28

- **Entity 伴生与对等组**（2026-11-27）：`//roost:entity companionOf=<主实体>` 让一个主实体（如 Player）在同一进程内按类型直取伴生实体（如 ActivityPlayer），两者共用一个本地锁域，仍各自持久与回滚；对等组改为派发时逐个 Try 锁全部成员并纳入同一事务与 Sync。锁由框架持有，旧的 `GetMutex().Lock` / `NewGuardScope` 外部取锁入口收紧。`ownership=shared` 不能参与伴生，`roost generate` 时直接报错；只从内存卸载（`deleteFromDB=false`，不论 reason）保留已脱开伴生的声明，只有真正删档才结束主实体身份；memory 快路径准入后组关系发布复核失败时仍确认同步门，回复 `ErrAfterCommitFailed`。见 [ENTITY-COMPANIONS](docs/framework/ENTITY-COMPANIONS.md)、[ENTITY-PEER-GROUPS](docs/framework/ENTITY-PEER-GROUPS.md)。
- **DAO 同步 schema 发版兼容检查**（2026-11-27）：`roost verify-dao-sync` 把已发布的 DAO 同步 proto 与当前生成结果比较，拦下字段号易主、删除、类型变化等不兼容改动，末尾追加通过。值为切片的 map 的包装消息改为按元素类型命名（`SyncListInt32`、`SyncListSyncPair`），不再按生成顺序编号，前面新增字段不会让已发布的包装改名。见 [DAO-SYNC-PROTOBUF](docs/framework/DAO-SYNC-PROTOBUF.md)。
- **场景区域详情与计数视图**（2026-11-27）：`gameplay/regionsummary` 给 scenespace 增加可选的公开区域详情 / 计数视图。区域层因宿主破坏视图所有权而失败关闭后，`Space.Nearby` 退回普通 AOI；移动的提交后发布晚于 Forget 时放弃，不再重新计数已离开对象。见 [REGION-SUMMARY](docs/framework/REGION-SUMMARY.md)。
- **新业务模块 unlock / reward / itemuse / quota / quota_alliance 与可选实体 AI 模块**（2026-11-27）：task 区分任务状态与累计进度，activity 恢复锚点；`gameplay/ai/decision` 提供可配置决策策略，`modules/ai` 的 decisionai 在回执投递期间拒绝 Apply（返回 `ai.ErrReentrantSwitch`）。生成工程验收的联动检查覆盖全部 52 个已声明联动。见 [modules/README](modules/README.md)、[AI-DECISIONS](docs/framework/AI-DECISIONS.md)。
- **生成物要求的最低 core 提到 v1.60.0**（2026-11-22）：v1.60.0 的 game-demo 分区接线用到新接口 `gateway.GameIngress.SessionAdmission` 与 `cellworld.Node.AttackReceiptSession`，v1.59.0 编译不了。`framework-compat` 的 minimum 组合同步钉到 v1.60.0。

## [v1.60.0] - 2026-11-22

- **生成物要求的最低 core 提到 v1.59.0**（2026-11-22）：v1.59.0 发版时最低 core 留在 v1.58.0，生成工程的 `go.mod` 从 v1.58.0 起步，`project sync` 按 `latest` 解析到 v1.59.0 后改写 `go.mod`，“安装模块后 sync 不改工程”的三条用例因此在 v1.60.0 pretag 上失败。`framework-compat` 的 minimum 组合同步钉到 v1.59.0。本版的新接口（`GameIngress.SessionAdmission`、`Node.AttackReceiptSession`）在打 tag 后另行把最低 core 提到 v1.60.0。

- **AOI 跨区可见性**（RV-20261121-01）：已进入视野的目标跨区时仍按观察者的离开半径判断，不因换区先消失又出现；从未进入过视野的目标仍须满足进入半径。
- **game-demo 分区视野**（RV-20261120-03）：独立 Gate 按已进图连接释放复制视野，不因同玩家另有已认证连接而留下旧视野，也不因旧连接的迟到关闭事件移除接替者。视野回收不等于让 Cell 化身正式离场。

- **game-demo 分区命令**：移动与攻击先过场景的安装检查，入场已提交而视野没装好的连接不能写；带号攻击此时只读回放原回执（新增 `cellworld.Node.AttackReceiptSession`）。独立 Gate 下改为与嵌入 TCP 一样把连接绑定到 Base 会话：Admission 取 Game 绑定表的确认序号（新增 `gateway.GameIngress.SessionAdmission`），进场、移动、攻击都在 Player 事务内核对，被接替的旧连接不能再写。只对新生成工程生效。
- **game-demo 分区停机**：正常停机时某名玩家的正式离场失败，不再中断整个分区停机；其余玩家照常离场，Node 照常排空与卸载，服务继续关闭场景，失败汇总返回（`TestPartitionShutdownLeavesEveryPlayerPastAFailure`）。
- **最小分区配方**：`project new -template game -recipe cellworld` 用标准登录、一个 Base 和两个 Cell 完成玩家入场、跨格和重连，不依赖 demo 的战斗、地形或怪物。普通图默认不启动分区。`cellspace` 不自动升级旧版 `cellworld`。
- **分区攻击可安全补发**：`AttackTargetRequest` 可带每玩家 `RequestID`，窗口内同号同目标取回原准入回执，不再次出手。旧客户端和普通移动不增加持久等待。过期或结果未知不自动重打；详见[契约](gameplay/cellworld/ATTACK-REQUESTS.md)。
- **普通图位置同步**：Player 与 Monster 共用 movement 的 DAO 字段适配，保持各自原有发布时机。旁观者收到已提交位置和朝向，失败事务不发布幻影移动。
- **分区玩家命名**：新生成工程把 `SceneActor` / `SceneActorDao` 更名为 `CellPlayer` / `CellPlayerDao`，game-demo 的数字实体种类保持 5；保持旧模块已安装即不覆盖的约定。`Player` 的持久身份、格内写权和 `cellworld.Actor` 接口不变。更名不是自动升级业务工程，见 [cellworld 的旧名迁移说明](modules/cellworld/README.md#从旧名-sceneactor-升级)。

- **普通怪和移动组件**：默认怪在原 Nest 事务里直接选巡逻或追击，不再每拍新建 AI Controller。玩家移动 handler 直接调用组件的 `Walk/Follow/Stop/Position`；旧 `Body` 与 `MoveRefusal` 保留。未改协议、持久字段和默认持久级别。手写的 `view.Actor` 实现需要补齐新增方法。
- **CellWorld 验收**：同一个玩家从 Base 进图、跨格、当前 Cell 被终止重建，再从新 TCP 连接登录。演练核对恢复位置、HP 和当前 Cell 的唯一稳态写者，并要求重连后的移动确实在该 Cell 执行。

- **game-demo 写全服 World 的事务改为 `durability=pipelined completion=async`**（维护者 2026-11-18 按推荐定 A）：AddExp、ClaimDungeon、RecordEnter、RecordMatch、SettleActivity 不再每次 fsync 只放一条，同一 World 上的下一条在上一条入队后就开始；回复仍在 WAL 持久之后，持久保证与事务边界不变。只读的 ActivitySettled / WorldStats 不变。demo 测试的替身提交器补了 `Enqueue`。200 人同秒档未重测。
- **game-demo 普通图（RV-20261120-01）**：已保存场景号的 `(0,0)` 是有效存档，不再被冷重连替换为出生点。无位置存档的首次进入仍用出生点，非零旧存档沿用；不改 DAO 格式、分区场景或换服首次落点规则。
- **停机演练（RV-20261120-02）**：只在目标玩家的排空离场事务确实改变已保存坐标、调用成功且 Mongo 最终位置正确时认定排空写入。周期保存抢先时报告证据不足，不误报通过；`drain-event.json` 留存对应实体的结构化日志。

## [v1.59.0] - 2026-11-20

- **game-demo 普通图停机排空**：逐个保存驻留玩家时，某名玩家离场失败不再中止整轮，其余玩家照常保存最后位置，失败汇总返回、地图不确认关闭（回归 `TestOrdinaryDrainSavesEveryResidentBeforeReportingAFailure`）。真实进程演练 `scripts/test-demo-ordinary-drain.sh` 另外核对排空日志里确有这名玩家，周期存档抢先写入时不再误判通过。
- **生成器 / Mongo（RV-20261119-06）**：仅 `admin`、`local`、`config` 三个工程的新配置改用 `-data` 后缀，例如 `local-data_game`；`local_data` 等普通工程的库名不变。已有配置和数据不迁移，重新生成部署配置时要保留旧前缀；已混写的数据不能靠换前缀拆分。
- **换服演练（RV-20261119-07）**：玩家快照分别按源服、目标服实际启动配置和 Player DAO 选库，不再按工程名猜测；证据目录的 `player-databases.json` 记录两侧物理库。显式指定 `DEMO_REHOME_PROJECT` 时仍停进程，但不按自定义名字删除 Mongo 库、Redis 键或 NATS 流，请使用一次性私有依赖。

- **生成器 / Mongo（RV-20261119-03）**：新生成的超长工程名前缀包含完整名称的摘要，前 40 字节相同的工程不再因截断共用业务库、分服库。已有配置不自动改写；沿用旧库时保留原前缀，不要用新生成配置直接覆盖。若已撞库，升级不会拆分历史数据。
- **TS Gate（RV-20261119-05）**：`Connection.beginRequest` / `beginProbeClock` 的完成回调抛错时，通过 `error` 事件报告，不再中断后续请求的关闭通知；`notify` 写失败仍向调用方抛出 `GateClosedError`。

- **DataEngine / Mongo 恢复**：已批量投影的 async WAL 在丢尾后只剩一条时，单条回放不再把同一事务的已提交结果误报为版本冲突。仅用事务 ID 和摘要都吻合的批量标记放行；没有更改默认持久级别。故障注入与限制。

- **生成物要求的最低 core 提到 v1.58.0**（2026-11-19）：v1.58.0 的生成物用到新接口——生成配置的 `mongo.database_prefix`、邮箱模板的 `mail.BroadcastBinding` 与 `Mail.CloseBroadcastScope`——v1.57.1 编译不了。`framework-compat` 的 minimum 组合同步钉到 v1.58.0。

- **game-demo 普通图**：复用 `scenespace` 的空间、视野和成员规则，以及 `scene` 的实体生命周期。`scene.player_capacity` 默认 0（不限）；断线保留名额，正式离场或卸载才释放。正常停机拒绝新进入，保存驻留玩家最后位置后排空；不新增在线关图入口。
- **换服落点**：首次进入目标普通图时按目标出生点及地形落位，保存坐标与本次换服的落位标记同事务提交。到账前重连或冷加载不重复回出生点；同服重连、CellWorld 恢复规则不变。
- **Saga / outbox 诊断**：按步骤主题区分消息追加至订阅回调、回调至 worker 开始两段等待，首投与重投分开。机器人可在计时结束后只读核对赠礼终态；不改业务重试、WAL 或并发默认值。[测量与证据边界](docs/performance/DEMO-WORLD-SAGA.md) · 候选版本升级说明。

## [v1.58.0] - 2026-11-19

- **同步订阅槽接手**：Interest / GroupView 等待期间，若另一来源已为同一会话占槽，可以直接接手；真正需要新槽的会话仍按原规则等待。
- **TypeScript Gate 客户端**：写入失败关闭连接时，已登记请求只收到一次失败回调；没有回调的 `notify` 仍向调用方抛出写入错误。

- **换服、邮件与活动修复**：旧换服任务不跨绑定代数清理，保护实体交出句柄及副本删除凭据；邮箱离开时追平并停用旧范围，新服拉取失败后开列表可以重试，过期未读数无需先开列表即更新。错过相对活动不再阻塞首次进入，日历活动按实际本地日界和相邻期排期。邮件升级须暂停换服、先升级全部 mail，再升级 game；不自动补发旧游标已越过的邮件。见 [mailbox](modules/mailbox/README.md) 和。

- **gift 业务模块**：`roost module add gift` 安装玩家送礼（扣物、邮件投递、退款与状态查询）。game-demo 改用同一套实现，保留原消息号、Saga 类型、回执键、消费者名和重试预算。见 [gift](modules/gift/README.md)。

- **game-demo 复用 enter 的进入编排**：新增可选的 `EnterSessionWithPlacement`，在初始化提交后、进入后通知前运行宿主进场步骤。demo 保留旧协议、登录时限、错服回包以及普通地图与 CellWorld 的落位语义；不改 `Scene`、同步和存档。普通工程原 `EnterSession` / `Enter` API 不变。见 [enter 模块](modules/enter/README.md)。

- **Mongo 库名前缀：框架层统一加，生成工程写工程名**（2026-11-19，维护者：同一台机器上的数据库撞名，“在框架层加一个前缀能力，这个前缀统一配置在配置中，对于 skill 生成的模式这个配置变成项目名”，并且不放在 MongoDB 客户端底层）：
  - 新配置键 `mongo.database_prefix`：非空时 Mongo Mod 交给其他 Mod 的客户端（`wiring/mongo.WithDatabasePrefix` 封装，驱动与 `infra/storage/mongo` 不变）打开每个业务库都是 `<前缀>_<库名>`，按 sid 分库时 `<前缀>_<库名>_<sid>`，系统库 `admin` / `local` / `config` 不加；为空（运行期缺省）时库名就是配置与代码里写的名字。前缀只用字母、数字、`_`、`-`，至多 40 字节；DataEngine 在 `--check-config` 与 Init 按加了前缀之后的名字核对 63 字节上限。合服工具（`wiring/sidmerge`，直接用驱动）按同一规则 `mods.PrefixedDatabase` 算库名。
  - **生成配置**：`mongo.database_prefix` 写工程名（与系统库同名时加 `_data`，截到 40 字节），库名改写不带工程名的名字：`dataengine.database: game`、`dataengine.databases: {main: game}`、`saga.database: saga`、`remote_entity.mongo.database: remote_entity`。工程 planet 在 Mongo 里的库因此从 `planet`、`planet_saga`、`planet_remote` 变成 `planet_game`、`planet_saga`、`planet_remote_entity`（DAO 按 sid 分库时 `planet_game_<sid>`）。
  - **运维工具按实际库名**（同日评审 B）：`DAODatabaseFile` 返回加了前缀的实际库名，`schemamigrate` 与 `sidmove players` 不传 `-db` 时不再打开不带前缀的 `game` / `game_<sid>`；合服打开的库同一口径。评审 A（有未投影 WAL 时只改前缀，重启不拒绝，积压记录写进新前缀的库）按维护者决定不修，配置帮助、文档与写明警告：改前缀前先停写、排空 WAL、迁移数据。`coredata.DatabaseMap` 新增 `Effective` / `Effectives`，`wiring/dataengine.NewDatabaseMap` 多一个前缀参数。
  - **升级**（不兼容，线上未部署）：已有工程要么照新生成配置改（加 `mongo.database_prefix: <工程名>`，库名去掉工程名部分），并把数据迁到新库名；要么不加前缀、保持原有库名不变。不要两边都写工程名，否则成了 `<工程名>_<工程名>`。roost-genre 写明：同一台机器上的工程名不能重复，库名不手写工程名，要完全用业务库名时把前缀写成空串。[约定](docs/framework/guide/13-wiring.md#22-mongo-库名前缀mongodatabase_prefix)

- **审查修复 RV-20261119-01～02**（2026-11-19 审查报告的两项新问题，先红后绿，证据）：
  - RV-20261119-01（P2）：Unity 包的 `BrowserWebSocket` 收到调用前已取消的令牌时，SDK 用 `token.Register(transport.Dispose)` 先 Dispose 了它，`ConnectAsync` 随后仍打开浏览器连接、加入轮询；句柄没人关，PumpDriven `RelayClient.ConnectAsync` 永远挂起。现在已取消 / 已 Dispose 时不打开句柄、以取消 / `ObjectDisposedException` 结束；连接中途令牌取消时下一次 `PollAll` 以取消结束并关句柄；同一实例第二次连接抛 `InvalidOperationException`。Gate 经 `GameClient` 本来不受影响（取票前已检查令牌），公开的 `TcpSession.ConnectAsync` 同样挂起，一并修好。`IGateTransport` / `IRelayTransport` 的约定注释写明 Dispose 可能先于 ConnectAsync。新用例 `TestBrowserBridgeCancellation`；另在 Unity 6000.7 WebGL（IL2CPP）+ Chromium 里用 `unity-webgl-smoke` 新增的取消阶段补跑最小链路，修前两个“调用前已取消”场景挂起、修后都以取消结束且之后的端到端照常通过。
  - RV-20261119-02（P3）：`svcaccount.CheckWebSocketAddr`（`portal.websocket_servers`、`login.presence.ws_addr`、account 收上报）接受不带方括号的 IPv6 地址 `ws://2001:db8::1:7080/ws`，浏览器解析不了。规则在 `httpserver.BrowserHost`：不在方括号里的主机含冒号就拒绝并提示写成 `[…]`。CORS Origin 在 go1.27 缺省设置下已被 `url.Parse` 拒绝，`GODEBUG=urlstrictcolons=0` 时也会漏过，同样由这条规则挡住。
  - **升级**：Unity 工程重新执行 `scripts/client/build-unity.py`（或模板的同步脚本）拿到新的 `BrowserWebSocket.cs`。配置里写了不带方括号 IPv6 的 portal / login 工程，启动与 `--check-config` 会报错，照提示加方括号。生成物不用新 API，最低 core 不变。

- **生成物要求的最低 core 提到 v1.57.1**（2026-11-19）：没有新接口，只为让新装模块写入的依赖与 `roost project sync` 对齐到同一发布版（v1.57.1 发版后漏提，`TestModulePortal*` 的“同步不改工程”断言因此失败）。

- **修复：超过每 subject 订阅者上限的订阅改为等空位，不再每轮全量重说；玩家看自己不受这个上限**（2026-11-19，M-9 处置 B，方案与实施结果，[证据](docs/performance/benchmarks/sync-overcap-retry-20261119/README.md)）：
  - 原来被 `ErrSubscriberLimit` 拒绝的 (玩家, 实体) pair 留在 Interest 的重试表里每次 Flush 全部重说：2000 人联盟、缺省上限 1024 时 195 万个被拒 pair 让每轮 Flush 约 960 ms、分配约 600 MB，收敛期每个 pair 一条 WARN。现在按实体排队等空位，每次结算每个排队的实体只查一次空位（新增只读 `Manager.SubscriberRoom`），有观察者离开、remove 交付后的下一次 Flush 按入队先后订阅上（新来的不插队）。同一档修后每轮约 6～8 ms、分配约 1.2 MB。
  - 修 F1：重试中的 pair 被另一个视野再次持有后，每次结算说两遍、重试表里永久留两份。现在每次结算每个 pair 至多说一次。
  - 修 F2：钉住的订阅（Interest 的 self、SelfView）原来也会被上限拒绝，玩家可能看不到自己。现在钉住不受上限，每个实体至多超出钉住订阅的个数。
  - GroupView 的成员被上限拒绝后同样等空位，逐成员 WARN 改为每组每 10 秒一条。
  - **行为变化**：`InterestConfig.OnRefusal` 对等空位的 pair 只在进入队列时报告一次（`Err` 为 `ErrSubscriberLimit`），之后排队期间不再报告；其他原因仍每次结算报告。上限以外原因的重说每次政策阶段至多 4096 个（显式 `Apply()` 不限）。等空位的 pair 只在其实体此刻有空位时阻挡 `Drain`，Drain 诊断新增 `subscriber_room`。重试停滞告警由每个 pair 一条改为每个 Interest 每 10 秒一条汇总（`entitysync_interest_retry_stalled_total` 仍按 pair 计）。
  - **新 API 与指标**：`Manager.SubscriberRoom`、`Manager.MaxSubscribersPerSubject`、`ManagerStats.SubscriberLimitRefused`；`entitysync_subscriber_limit_refused_total`、`entitysync_interest_room_waiting`、`entitysync_interest_room_waiting_subjects`、`entitysync_interest_room_refused_total`。
  - 基准：`BenchmarkRelationViewAllianceFlush` 的上限随人数提到 players+16（量联盟本身）；新增 `BenchmarkRelationViewAllianceOverCap` 量超上限路径。不涉及协议与存储，生成物不用新 API，最低 core 不变。

- **物理房间可以带关卡流程：区域触发、检查点、掉落重生、终点与流程视图**（2026-11-19，分支 `feat/physx-level-actions`，方案、证据、[手册](docs/framework/PHYSICS-ROOM-SERVICE.md)；关闭）：
  - 关卡文件（`physics.Level`）新增区域、出生点、缺省出生点与流程（`gameplay/level` 的定义，时间用物理 Tick）。房间在服务器上按刚体中心点判定区域进出，流程按规则请求动作：`physics_teleport` / `physics_checkpoint` / `physics_respawn` 由房间在下一个 Tick 的 Step 之前执行，其余动作交给业务登记的 `ActionHandler`（独立 goroutine、按动作 ID 幂等、结果未知时同 ID 重试）。物理帧、流程状态与动作回执在同一笔 Nest undo 事务里提交。
  - 客户端：帧里对象的状态字节 bit3 标记“这一帧位置不连续”，回放直接放到新位置、本地预测不拿旧输入外推；流程的公开状态（阶段、结果、公开变量）用新消息推给房间里每个人。C# 观察器加了解码、HUD 与区域 / 出生点标记。
  - `LevelComponent.ForgetSettledActions()`（新）：动作账本只留未完成的动作。缺省不变（完成的也留着、计入 1024 的上限）；物理房间打开了它——长稳测量发现不打开时重生累计约 1000 次后房间停止、提交耗时随累计次数上涨。
  - 验收入口：`scripts/physics/verify-level.sh`（真实三进程 + Go 客户端走完“检查点 → 掉落 → 重生 → 终点”，可选换成 Unity 批处理客户端）；`scripts/physics/verify-service.sh` 多一条真实 Gate 的流程用例；压测夹具多一个“流程开”场景（`ROOST_PHYSICS_SOAK_FLOW=1`）。
  - 成本（macOS ARM64，机关场景 1 / 4 / 8 房间 × 20 逻辑客户端，32 个区域、每客户端约每 4 秒重生一次，与流程关交替 3 轮）：物理均频不变；Go 分配约 +21%、每客户端下行载荷约 +17%。不带流程的房间与改前（`ba158535`）相比没有回退。
  - **升级（不兼容，三处一起升）**：native ABI 2 → 3（新增 `rp_set_pose`，要用 `scripts/physics/build-native.sh` 重建原生库）；Level schema 1 → 2（关卡文件把 `Version` 改成 2 重新发布）；房间帧头 RP2 → RP3（客户端只认 RP3，Unity 工程用 `scripts/physics/create-viewer.sh` 同步全部源码）。`service/physicsroom` 的 `Commit` 签名改为 `func(ctx, Ref, Tick) (Settled, error)`：自己写提交 handler 的装配改用 `physicsroom.AcceptTick` 并把它的结果原样返回；自己建 `LevelComponent` 的要调用 `ForgetSettledActions()`。不用流程的房间除了这些升级不需要别的改动。
  - 没有验到的：只在 macOS ARM64 上跑过，Linux 未跑；Unity 侧是批处理 Play Mode 的接线验收，没有人看过画面与手感，没有双客户端与弱网；性能测量期间机器被别的会话占用，频率类数字的噪声见基准目录的说明。
  - 顺带修复：`scripts/physics/create-viewer.sh` 漏复制 `GateTransport.cs`，新建的 Unity 工程编译不过（`CS0246 IGateTransport`）。

- **文档：第二类 M 系列正式测量第一批（S1 微基准、S2 心跳投递）**（2026-11-19）：只有测量与记录，代码不变。M-1：回调 10µs 时时间片 50µs 比现缺省 100µs 业务 p99 低约 32%、CPU 与迟到不变，组 2 / 4 无差别，是否改缺省待维护者定；热点冲突转单目标 0.004%～0.007% / 拍，该项关闭。M-2 复测一致。M-9：上限内约 0.27µs / pair 更新、1.2KB / pair 常驻；计划命令的 2000 人档撞缺省每 subject 订阅者上限 1024，被拒 pair 每轮重说使 Flush 约 960ms，记为尚未确认的疑似问题。M-18：组同步成本只随成员总数线性，约 0.6µs / 成员·轮。[证据](docs/performance/benchmarks/m-series-s1-s2-20261119/README.md)
- **测试：C++ `native_weak` 的 `send_stall` 夹具不再与客户端发送期限赛跑**（2026-11-19）：`client/cpp/tests/weak.py` 的服务端停读后一直持有连接到客户端进程结束，不再固定 0.8s 后关闭。原来客户端从就绪到发出 16 MiB 请求若被调度拖过约 0.5s，就会报 `send failed`（EPIPE）而不是发送超时；注入延迟可确定性复现，修后 0～2000ms 全绿。客户端代码不变，只改测试。

## [v1.57.1] - 2026-11-19

- **修复：Unity 包的静态成员标注 `[NoAutoStaticsCleanup]`**（2026-11-19）：`BrowserWebSocket` 的 `Live`、`JsLib.Instance` 与 `NativeLockstep` 的三个反向回调委托，在关闭“进入 Play Mode 时重载域”的工程里（如客户端模板）被 Unity 6000.7 分析器报 UAL0010 / UAL0013。按 `UNITY_6000_7_OR_NEWER` 条件编译标注，旧版 Unity 不受影响。Unity 工程重新执行 `scripts/client/build-unity.py`（或模板的同步脚本）即可。

- **生成物要求的最低 core 提到 v1.57.0**（2026-11-19）：portal / login 模块模板按连接方式给地址（`ServerPresence.WSAddr`、`CheckWebSocketAddr`、错误码 `portal_transport_unavailable`），生成器按组件包写法生成，purchase / mailbox 用 `durability=pipelined`。

## [v1.57.0] - 2026-11-18

- **审查修复 RV-20261118-10～13**（2026-11-18 审查报告的四项新问题，先红后绿，证据）：
  - RV-20261118-10（P3）：`httpserver.CheckCORSOrigins`（`portal.cors_origins`、`lobby.cors_origins`）原来接受 `:0443`、`:08443` 这类带前导零的端口与空端口 `…:`，浏览器把它们规范化后与白名单逐字节对不上、预检 403。现在只收浏览器序列化出的写法，别的写法拒绝并给出该写的值；端口限 1～65535；数字主机同样按浏览器规则（`127.1`、`010.0.0.1` 拒绝并提示点分十进制，`192.0.2.300` 拒绝，IPv6 只收压缩写法）。合法的非默认端口（`:8443`）照常。
  - RV-20261118-11（P2）：TS Gate 在同步派发的 `Connecting` 监听器里 `disconnect()` 后，取票函数仍被调用、拿到的 `signal` 没有中止，`connect()` 等到连接超时才以 `GateTimeoutError` 结束。现在已断开（或调用方 `signal` 已中止）就不再取票，`connect()` 当场以 `GateClosedError` 结束。C# `Connection` 没有同步的状态回调，不会等到超时；对齐为已取消就不调用取票函数。
  - RV-20261118-12（P3）：`scripts/pretag-scope.py` 只改 `scripts/test-client-ts.sh` 时给出 `run_ts=0`，C# 的 `scripts/test-client-dotnet.sh` 也不是触发项。两个验收脚本现在各自触发自己的 SDK 门；新增自检 `scripts/pretag_scope_test.py`（根包 `TestPretagScopeSelfTest` 运行）。
  - RV-20261118-13（P3）：`svcaccount.CheckWebSocketAddr`（`portal.websocket_servers`、`login.presence.ws_addr`、account 收上报）接受 `ws://192.0.2.300:7080/ws` 这类浏览器解析不了的数字主机。现在按浏览器（WHATWG URL）规则检查数字主机：解析不了的拒绝，浏览器会改写的 IPv4 写法（`127.1`、`010.0.0.1`、末尾带点）拒绝并给出点分十进制；合法 IPv4、方括号 IPv6、DNS 名照常。规则在新的 `httpserver.BrowserHost`。
  - **升级**：配置里写了上述被拒写法的 portal / lobby / login 工程，启动与 `--check-config` 会报错并给出该写的值；照提示改。生成物不用新 API，最低 core 不变。
- **MOBA 原服到账与 SLG 联盟到账改 `durability=pipelined`**（维护者 2026-11-18 定 B）：
  - 改动原因：`MOBAAward` 回复后马上向权威 ackSeat，`AllianceCredit` 回复后马上在原服义务账本标完成，确认之后不再重投。用 async 时，整机掉电可能丢掉已回复的到账，奖励就丢了。
  - 现在的做法：入队后先放 Player 锁，fsync 之后才回复。
  - 运行要求：提交器要支持 pipelined（`Enqueue` / `DurableLSN`），DataEngine 的 Projector 已支持。工程写了非空 `nest.pipelined.allowlist` 时，要把这两个 handler 列进去；生成工程缺省是 `allowlist: []`，即全部允许。
  - 新增两条用例，用按 WAL 语义建模的替身证明回复在持久之后，退回 async 时变红；场景数 MOBA 28→29、SLG 8→9。证据 testdata-async-20261118 §8。
  - **升级**：只影响玩法夹具与 roost-genre 生成的工程；照 MOBA / SLG 手册生成过的工程，要手工把这两个标记改成 pipelined。
- **玩法夹具与 codegen 测试里的业务 handler 不再写 `durability=strict`**（维护者 2026-11-18；game-demo 本轮不改）：
  - `scripts/testdata` 的 80 个 `//roost:nest` 标记：
    - 64 个写 handler 取缺省 async，原来的 `rollback` 保留；
    - 16 个只读 handler 改 `memory`；
    - 夹具里没有 saga 步骤。
  - 玩法测试里手写注册的 handler：
    - 26 处改 `DurabilityAsync`，1 处只读的改 `DurabilityMemory`；
    - `remoteflow/` 与 `entity-review/` 的 7 处是 Remote / Nest 框架路径的用例，保留 strict。
  - codegen 测试夹具、写进生成工程的 handler、故意写坏的 handler 去掉 strict；nest 解析器的取值测试、生成器“不出现 strict”的守卫、demo 断言不变。
  - `scripts/perf/generated-tcp.sh`：
    - 夹具不写 durability，脚本按 `DURABILITY` 补上要测的级别，缺省仍是 strict，便于与历史基线比较；
    - wallet 夹具改为组件包写法：生成器改用组件包之后，这个脚本原本编译不过。
  - REAL 档的 SIGKILL 恢复不受影响：async 已回复的记录在 WAL 文件里，进程被杀不丢。日志文本 “strict records” 改为 “WAL records”。
  - 玩法文档、`guide/10-time` 的 Tick handler 标记、`guide/05-remote-mirror` 的示例改成现状。
  - 证据 testdata-async-20261118。
- **portal：进服按连接方式给地址**（维护者 2026-11-18）：
  - `/portal/servers`、`/portal/enter` 与 `/portal/login` 的 `enter` 加可选字段 `transport`：`"tcp"` 为缺省，`"ws"` 返回 WebSocket 地址，只认小写。
  - 返回的 `addr` 是所请求方式的地址，WebSocket 为完整的 `ws://` / `wss://` URL；响应回显 `transport`，清单里每个服带 `transports`。
  - 推荐服只在支持所请求方式的服里挑。指定的服没有该方式的地址时，答新错误码 `portal_transport_unavailable`，不回落到 TCP。
  - 不写 `transport` 的客户端行为不变。
  - WebSocket 地址有两种来源：
    - 静态：account 配置 `portal.websocket_servers`（服号 -> URL），`roost config check` 会校验写法；
    - 动态：login 模块的 `login.presence.ws_addr`。本进程开着嵌入的 WebSocket 监听时，不写也会按 `login.presence.addr` 的主机加监听端口与路径推导；前面有终结 TLS 的负载均衡或用独立 Gate 时，要自己写 `wss://` 地址。
  - `service/account`：`ServerPresence` 加可选字段 `WSAddr`（JSON 里是 `ws_addr`）与 `CheckWebSocketAddr`。不带新字段的旧登记等同只支持 TCP，存储格式不升版本。
  - 验证：portal 场景 17 → 21，login 34 → 35。证据 portal-transport-20261118。
  - **升级**：生成的 portal / login 模块用到新字段，发版后要在单独提交里提高最低 core 版本。已装 portal 的工程，`services/account/portal/portal_rules.go` 归工程所有、不会被重写（`ServerChoice` 多了 `Transports` 字段），新行为只对新装的工程保证。
- **C# 客户端经 WebSocket 连玩家接入，Unity WebGL 可以联机**（维护者 2026-11-18）：
  - `Roost.Client` 的连接抽成 `IGateTransport`，自带 `TcpGateTransport`（缺省，行为不变）与 `WebSocketGateTransport`（`ClientWebSocket`，可连 `wss://`）。
  - `ConnectionOptions` 新增 `WebSocketUrl`（调用方给完整 `ws(s)://` 地址）、`TransportFactory`、`PumpDriven`；新增 `Connection.Pump`、`Connection.HeartbeatRoundTrips`；`RoostClientDriver` 每帧先轮询浏览器桥接再 Pump。
  - 握手首包、连接代号、请求、推送、心跳与 TCP 相同；每帧一条二进制消息，接收按字节流拼帧。
  - `PumpDriven`（WebGL 必开）不用线程池与计时器，超时、心跳、重连退避只由 `Pump` 驱动。不 Pump 就不发心跳，超过 `idle_timeout` 被断开，恢复后重连。
  - 浏览器桥接在 Unity 包里，见下一条（方案 B）。
  - 验证：Unity 6000.7.0b7 的 WebGL 构建在 Chromium 内置浏览器面板里握手成功，只靠 Pump 的心跳保持 100s，通过。进入游戏后的自身视图同步在 IL2CPP 裁剪下没验证。证据 csharp-gate-ws-20261118。
  - **升级**：无破坏性变化；Unity 工程重新执行 `scripts/client/build-unity.py`（可加 `--managed-only`）才拿到新的 `Roost.Client.dll`。
- **Unity WebGL 的浏览器 WebSocket 桥接放进 Unity 包**（维护者 2026-11-18 定方案 B，取代 11-17 的 A“桥接只在冒烟工程给参考写法”）：
  - `client/unity/Runtime` 新增 `BrowserWebSocket`（同时实现 `IGateTransport` 与 `IRelayTransport`）+ `WebGL/RoostWebSocket.jslib`（JS 一侧，连玩家接入与开房间共用）、`UnityWebRequestLobbyHttp`（lobby 的 `ILobbyHttp`），都从 `unity-webgl-smoke` 挪来；两份几乎相同的 C# 桥接合成一个类。
  - 新增按平台选传输的 `RoostPlatform`：`Configure(ConnectionOptions)` / `Configure(RelayClientOptions)` 在 WebGL 播放器里设 `PumpDriven = true` 与浏览器传输（relay 另设 `Transport = Ws`；连玩家接入没设 `WebSocketUrl` 时抛 `ArgumentException`），`CreateLobby` 在 WebGL 上用 `UnityWebRequest` 并以 `pumpDriven` 构造，`Poll` 轮询桥接；编辑器与其他平台原样返回、行为不变。
  - `RoostClientDriver.Update` 每帧先 `BrowserWebSocket.PollAll()` 再 `Pump`（没有浏览器连接时什么也不做）；`Attach(client, beforePump)` 重载删除，统一 `Attach(client)`。只用 `RelayClient` 的游戏每帧 `RoostPlatform.Poll(); relay.Pump();`。
  - `scripts/client/build-unity.py`（含 `--managed-only`）把 `Roost.Client.Relay.dll` 一起放进包，`Roost.Unity` 引用它；包版本 0.3.0，声明依赖内置模块 `com.unity.modules.unitywebrequest`。
  - `unity-webgl-smoke` 不再自带桥接副本，GateSmoke 与 RelaySmoke 都经 `RoostPlatform` 用包里的（RelaySmoke 去掉页面参数 `pump=0` / `transport=tcp`）；`prepare.sh` 不再单独放 `Roost.Client.Relay.dll`；`check-jslib*.mjs` 改读包里的 jslib。
  - 验证：`Roost.Client.Tests` 新增 `TestBrowserBridgeRelay`（桥接当 relay 传输：Welcome 拆成三条消息、两帧合成一条、Ping / Pong，单线程零违规；把桥接改成按缓冲长度多取字节时变红）；用新包重新构建 WebGL（Unity 6000.7.0b7），在 Chromium 内置浏览器面板里实跑连玩家接入与开房间两条路径。Safari、Firefox、手机浏览器没测。证据 unity-webgl-bridge-20261118。
  - **升级**：Unity 工程重新执行 `scripts/client/build-unity.py`（可加 `--managed-only`）即可拿到桥接；之前照抄进工程的 `BrowserGateTransport.cs` / `BrowserRelayTransport.cs` / `UnityWebRequestLobbyHttp.cs` / `RoostRelayWebSocket.jslib` 要删掉（旧 jslib 与包里的定义同名函数，不要并存），也不要再单独放 `Roost.Client.Relay.dll`；`driver.Attach(client, …PollAll)` 改成 `driver.Attach(client)`，选项改成经 `RoostPlatform.Configure`。
- **网页 TS 客户端经 WebSocket 连玩家接入**（维护者 2026-11-18，第 1 轮，先只做浏览器）：
  - 新增 `@roost/client/gate`（`GameClient`、`Connection`，对应 C# 的 `Roost.Client`）与 `@roost/client/protobuf`（`request` / `subscribe` / `notify`，protobuf-es 2.17.0，int64 为 `bigint`）。自身视图同步与配置表读取还没有（后续轮次），Sync 推送进 `unhandledPush`。
  - `client_export.languages` 可写 `ts`，导出 `ts/protocol_pb.ts`、`ts/dao_sync_pb.ts`、`ts/message_ids.ts`、`ts/error_codes.ts`；manifest 记录 `protoc_gen_es` / `protobuf_es` 版本。`roost client sync` 加 `--lang csharp|ts`，服务端两种语言都声明时必须写。
  - 验证：node 自动化、Go 驱动对真实玩家接入的用例、Chromium 内置浏览器面板冒烟（连接、握手、心跳保持 100s）。证据 ts-gate-client-r1-20261118，方案 FEATURE-2026-11-18-ts-gate-client。
  - **不兼容**：
    - 包名 `@roost/relay-client` 改为 `@roost/client`，按子路径引用（`/relay`、`/web`、`/gate`、`/protobuf`）。
    - `client_export.csharp.protoc` 改为顶层 `client_export.protoc`（C# 与 TS 共用），旧写法报错。
    - 声明 `ts` 时服务端开发机要 node 22 以上与 protoc-gen-es 2.17.0。
- **Unity 托管路线打包只要 .NET SDK**（2026-11-18）：`scripts/client/build-unity.py --managed-only` 不建 native 插件、不生成原生示例，不再要求 CMake、C++ 编译器与 protoc。证据 unity-managed-only-20261118。
- **业务模块不再声明 `durability=strict`**（维护者 2026-11-18；strict 仍是框架能力，工程自己的 handler 可显式选择）：
  - 写 handler 取缺省 async，只读 handler 保留 memory。
  - alliance 里被 Saga 步骤经 RPC 调到的联盟服务写（建盟、两步建盟、捐赠、守卫预约、领奖、撤销领奖）改为 `pipelined`。它们在 Remote 实体上走 strict 路径，行为不变。
  - async 在写进 WAL 文件后回复：进程崩溃（kill -9、panic、OOM）不丢已回复的修改；整机掉电或内核崩溃可能丢最后一个组提交间隔（`dataengine.wal.group_commit_interval`，缺省 10ms）里的修改。
  - purchase 与 mailbox 原本依赖“回复前已落盘”，现已改用 `durability=pipelined`（维护者 2026-11-18：pipelined 已经够严格）。改用之后，fsync 完成才回复，实体锁在入队后就先放掉。
    - purchase 的 `handlerPurchaseGrant`：回执返回之后才 `Ack` 删 Redis 待发快照。fsync 结果未知（`ErrCommitIndeterminate`）时不 Ack，队列保留，下次补领时重放。修前整机掉电可能卡住补领，之后一直答 `purchase_sequence`。
    - mailbox 的 `handlerMailboxClaimReward`：发放之后才让 mail 服务 `CommitClaim`。fsync 结果未知时答错误码，邮件保持未领，预留归还。修前掉电可能出现邮件已领、附件未到账。
    - 工程写了非空 `nest.pipelined.allowlist` 时，要把这两个 handler 列进去。同日的上一版在确认前调 `WaitEntityProjection`，已被替换。
    - 场景数 purchase 21→23、mailbox 33→35。旧工程要手动把这两个标记改成 `durability=pipelined`，再执行 `roost generate`。证据 purchase-mailbox-durable-ack-20261118。
  - 证据 modules-async-20261118。
  - **升级**：已安装模块的工程不会自动变，新装或重装模块才生效。已有工程要手工去掉 handler 上的 `durability=strict`，alliance 的 6 个改为 `pipelined`。工程写了 `nest.pipelined.allowlist` 时，要把 alliance 的这 6 个 handler 列进去。
- **生成器按组件包写法生成，骨架不写 strict**（维护者 2026-11-18）：
  - `roost add component <X> --entity <E>` 写 `game/components/<包>/<包>.go` 与 `game/view/component_<包>.go`，实体只挂 `<x> *<包>.Component`；不再写实体包里的 `<x>_component.go` 与 `I<X>Entity`。
  - `roost add entity` 骨架不再声明 `I<E>Entity`。
  - `add handler` 与 `add saga -native` 按实体的 `comp:` 标签判断组件是否挂载；组件挂在多个实体上时写 `target=`。
  - 定时器、心跳、行为、时间域生成的 handler 收 `view.<E>Entity`，经 `<X>Of(target)` 取组件。`IHeartbeatEntity`、`IBehaviorEntity`、`ITimeDomainEntity` 移除；`I<Timer>Entity` 暂留为 `= view.<E>Entity` 的别名。
  - 生成器写出的骨架、生成工程的文档与 `roost help` 都不再写 `durability=strict`；saga 原生步骤仍是 `pipelined`。
  - 修复：给单行 import 的实体文件加组件或 DAO 时，`//roost:entity` 标记会被挪进 import 块。
  - 证据 generator-component-package-20261118。
  - **升级**：
    - 老工程实体包里的旧组件不迁移，只影响新加的组件；实体包里已有同名旧组件时，`add component` 拒绝。
    - `project sync` 后，生成的 Tick handler 参数变为 `view.<E>Entity`，实体要先跑过 `roost generate`。
    - 手写代码里引用 `IHeartbeatEntity`、`IBehaviorEntity`、`ITimeDomainEntity` 的地方，改成 `view.<E>Entity` 加 `<e>.<X>Of(target)`。
- **roost-genre skill 重写**（维护者 2026-11-18），入口版本 2026-11-18.1：
  - 流程重排为：问清需求 → 判断要不要 roost → 拆需求分端 → 接入 → 建工程装模块 → 手写 → 验收 → 起服冒烟 → 文档 → 报告。
  - 补客户端协同：
    - `docs/CLIENT.zh-CN.md` 固定结构，复制到 `shared/README.md`；
    - 服务器接入地址必须可配；
    - 按客户端类型列出能力表。
  - 新增专业模式决策单 `docs/DECISIONS.zh-CN.md`，以及被其他 agent 调用时的输入与交付摘要。
  - 样例一律用缺省 async；组件写法与 `roost add component` 对齐。
  - 维护规则移到 §9。
- **发版：pretag 只跑受影响的部分**（维护者 2026-11-18）：`scripts/pretag.sh` 先用新的 `scripts/pretag-scope.py` 按上一个发布 tag 以来的改动定范围——受影响的 Go 包（含反向依赖）、生成工程脚本（只在生成器目录或生成代码会用到的包改了时跑）、C# / TS SDK（客户端改了才跑）；改了 go.mod / 发版脚本、改动很多或设了 `ROOST_PRETAG_FULL=1` 时整跑。
- **生成物要求的最低 core 提到 v1.56.0**（2026-11-18）：portal 模块模板用 `httpserver.CheckCORSOrigins`、`RouteRegistrar.Options` 与登录时顺带进服，account 配置按游戏分账号号（`Identities`、`AccountIDs`、`Games`），relay 的转交帧带房主 epoch。

## [v1.56.0] - 2026-11-18

- **修复：旧任期发起的主动转交房主不再开启新任期**（RV-20261118-07）：三份 SDK 的 `Transfer` 原来压缩交接数据之后直接发出，压缩期间房主换过一圈（A→B→A）时，旧请求照样从 A 的连接发出、被 relay 当合法转交执行，新房主收到旧状态。现在 SDK 发起时记下连接与房主任期、压缩完核对，变了不发（Go `ErrTransferStale`、C# `RelayTransferResult.Stale`、TS `transfer` 返回 false）；relay 应用时也核对 epoch，过期答 `Rejected{stale_epoch}`。
  - **协议变更（升级）**：Transfer 载荷改为 `[epoch 8B][交接数据]`，Rejected 新增原因 6 `stale_epoch`，转交帧载荷上限 `snapshot_max_bytes + 8`。relay 与三份 SDK 必须同版本一起升级，先停旧再起新。
  - **API 变更**：C# `RelayClient.Transfer` 的返回值由 `bool` 改为 `RelayTransferResult {Sent, NotConnected, Stale}`。
- 测试：Go 自动快照用例改为等第三份快照写到连接上再触发离开，消除偶发 `offer seq 2`（RV-20261118-09，只改测试）。
- **修复：大厅新预留的席位被上一个席位迟到的在线报告记成“连上过”**（RV-20261118-06）：同一账号的上一个席位删除后（relay 报主动离开，或经 lobby 离开），开局前重新 join 得到的新预留，原来会被上一个席位晚到的在线报告记成已连接，开局后预留过期仍留座、可按重连回座。新席位的 `presence_seq` 改为从建席时的房间 `seq` 水位起算。同时修复同类路径：房主经 lobby 离开后、leave 命令到达 relay 前自己掉线（relay 以 `disconnected` 确认）时，旧在线报告晚到不再让他在已开始的房间里留座，relay 的这条确认按其序号记为主动离开。房间记录格式不变，无升级要求。
- **修复：合服前检查在途换服可能漏掉一笔**（RV-20261118-05）：`MergeServer` 的“被并走的服没有在途换服”检查原来按偏移每页 200 条翻页读在途索引，扫描期间有换服了结时后面的条目前移、下一页跳过一条，可能带着一直在途、以被并走的服为目标的换服写入合服关系。改为一次读出索引在同一时刻的全集（内存同一把锁、Redis 一条 `ZRANGEBYSCORE`）再逐条核对；`ListRoleTransfers` 同样不再漏列。无升级要求。
- **跨域白名单拒绝写明默认端口的 Origin；lobby 的跨域白名单也检查写法**（RV-20261118-08）：`portal.cors_origins` / `lobby.cors_origins` 写成 `https://…:443` 或 `http://…:80` 时浏览器发的 Origin 不带端口、永远对不上，现在读配置时拒绝并给出该写的值。`lobby.cors_origins` 以前完全不检查，现在与 portal 同一套规则（结尾斜杠、带路径、大写主机也拒绝）。**升级**：这类写法的配置启动会失败，按错误提示改。
- **portal：登录时可以顺带进服**（2026-11-18，通用能力）：`/portal/login` 新增可选的 `enter`：`{"server_id": N}` 进那个服，`{}` 进推荐的服（与 `/portal/servers` 同一条推荐规则，可加 `service`）；响应多一个 `enter`，字段与 `/portal/enter` 相同，客户端一个请求拿齐账号票据、握手票据与地址。没有推荐时登录成功、不带 `enter`；进服失败整个登录失败（同 `game`）；`enter` 写得不成样子在问 account 之前拒绝。不写 `enter` 时与以前相同。portal 场景 16 → 17。已安装 portal 的工程照模块模板更新 `services/account/portal/portal.go`、`portal_test.go`。
- **portal：新增 `portal.cors_origins`**（2026-11-18，通用能力）：account 的配置，按 Origin 白名单答浏览器的跨域调用：名单里的 Origin 四个端点预检 204、响应带 `Access-Control-Allow-Origin`，别的 Origin 预检 403；每个响应带 `Vary: Origin`，不发 `Access-Control-Allow-Credentials`，`null` 永不放行；带路径、结尾斜杠、大写主机的写法在配置检查时拒绝。不写时与以前相同（不允许跨域）。portal 场景 15 → 16。httpserver 新增 `CORS` / `CheckCORSOrigins`，`RouteRegistrar` 多了 `Options`（自己实现 `RouteRegistrar` 的代码要补这个方法）；webroute 接受 `OPTIONS` 路由（只给 CORS 预检用）。已安装 portal 的工程照模块模板更新 `services/account/portal/portal.go`、`portal_config.go`、`portal_test.go`。
- **account：一套服务多个游戏，账号号按游戏分开**（维护者 2026-11-18）：同一个人（渠道 + open id）在每个游戏里是不同的账号号，由 account 的全局计数器发（十进制、顺序，新存储键 `<key_prefix>:account_id`）；客户端、lobby、relay 与游戏代码只见到这个游戏的号，看不到别的游戏的号与“是同一个人”。身份级记录（新存储 `Config.Identities`）存各游戏的号、封号、凭证版本与 gt2 代数（各游戏共用：改密码在任一游戏登录后，所有游戏的 gt2 都失效）。`Login` 要带游戏（`Identity.Game`，portal 的 `game` 字段），不带时用 `account.default_game`，只配一个游戏时用它；`account.games` 必填。账号票据 at1 → at2（带游戏），`IssueGameToken` 只给票据自己的游戏刷新，跨游戏答 560120。封号改为身份级：`Admin.SetIdentityBanned`，login 模块的 accountctl 新增 `ban` / `unban -account <账号号> -note <备注>`（login 场景 33 → 34）。`Account` 去掉 `Channel` / `OpenID` / `Banned` / `GameTokenGeneration` / `CredentialVersion`，多 `Game`；`Identity.AccountID()` 删除。新工程的 `config.account.yaml` 写上工程名的游戏。顺带修复：票据签名改为严格 base64 解码（宽松解码时同一张票据有多种写法都能验过）。
  - **升级**：清空 account 的存储（Redis 前缀下全部键），先停旧进程再起新进程；已生成的工程手工给 account 配置补 `account.games`，自己构造 `svcaccount.Config` 的代码补 `Identities`、`AccountIDs`（`NewRedisStores` 已带）与 `Games`。
- 测试：`scripts/perf/gate-mixed.sh` 的 Gate 负载夹具把丢拍按原因分开（`drop_reasons`：`client_beat_lag` / `deadline_expired` / `admission_reject` / `heartbeat_skipped_beat` / `slow_round_trip`，合计等于 Dropped），并输出 `drop_detail`、`drop_events` 与负载区间计时 `load_timers`；`result.json` 不再有 `drop_reasons.client_pacing`，读它的脚本改为按合计校验。
- 测试：物理房间长稳 TSV 追加 `loop_mean` / `submit_mean` / `poll_mean` / `timer_late_mean` / `loadavg1` 五列，用于把交付频率拆成客户端循环的各段。
- **生成物要求的最低 core 提到 v1.55.0**（2026-11-18）：生成的 Remote 登记对 `ownership=shared` 的 kind 调 `entity.DeclareRemoteSharedKind`（facebook、team），game-demo 机器人场景写 `group`，mailbox+rehome 读 mail `Summary` 的 `BroadcastsBehind`。

## [v1.55.0] - 2026-11-18

- **测试：nest 完成泵饱和用例在负载下挂住整个包**（2026-11-18，v1.55.0 第一次 pretag 发现）：`TestAsyncCompletionKeepsOrderWhenPumpIsSaturated` 原来先等 3 次 Enqueue 再确认降级；泵还没取走第 1 条时是第 2 个事务降级、在本 worker 等票据，第 3 个进不了 Enqueue，用例失败后又没落定票据，`StopNest` 永远等。改为直接等降级、之后票据一律落定，失败路径也先落定票据。只改测试。并行 6 进程各 600 轮：旧版全部挂住，新版全部通过。同类写法统一修掉：测试用 `StopNest` 最多等 20s，停不下就落定本包测试提交器上的未决票据再等 20s，仍不行 panic；新增 `TestMain`，任何一次 `StopNest` 超时都判整包失败。注入失败的用例从挂到 `-timeout` 变为 20s 内 FAIL。
- **开房间 SDK（Go / TS / C#）：同一任期内并发推快照以发起顺序为准**（接 RV-20261118-02，按推荐定 A，2026-11-18）：同一任期里两份快照并发（游戏从几处同时调，或手动推与定时推重叠；TS 定时推送在 `take` 慢于 `intervalMs` 时也会重叠）时，原来先发起、取状态或压缩更慢的那份会拿到更大的 seq，盖掉 relay 已存的较新状态，下一任房主恢复成旧状态。现在每份在开始准备时取发起号，比它晚发起的一份已经发出时这一份丢弃、不发、不占 seq，报告方式与换任期相同：Go `ErrSnapshotStale`、C# `RelaySnapshotResult.Stale`、TS `pushSnapshot` 返回 `undefined`。见 [RELAY §4A](docs/framework/RELAY.md)，证据
- **lobby：已开局房间里经 relay 主动离开的人，left 报告晚于后续心跳到达也不再留座**（RV-20261118-03）：relay 的报告可以并发发出、乱序到达；只剩房主在线的心跳先到时，原来的 lobby 把迟到的 `member_left{left}` 当成旧报告丢掉，主动离开的人被当成掉线、还能再 join 回原座。现在每个席位记 `presence_seq`，“连上过 / 主动离开”按成员自己的事实序号收敛，新旧报告都看；迟到的旧 left 仍不清掉回座又连上的人。见 [LOBBY](docs/framework/LOBBY.md)，证据
- **开房间 SDK（Go / TS / C#）：快照绑定准备时的连接与房主任期**（RV-20261118-02）：取状态或压缩期间房主换了一圈（A→B→A）或断线重连时，旧状态原来会拿新任期的 seq 发出，relay 当成最新一份存下，下一任房主恢复成旧状态。现在这一份丢弃、不发、不占 seq：Go 返回新增的 `ErrSnapshotStale`，C# 返回新增的 `RelaySnapshotResult.Stale`，TS `pushSnapshot` 返回 `undefined`；定时快照在向游戏要状态之前记任期。见 [RELAY §4A](docs/framework/RELAY.md)，证据
- **测试：WebSocket 旧写期限回归在 Linux 上不再误报**（RV-20261118-04）：wsconn 与 gateway 的两条用例原来把客户端接收缓冲设成 4 KiB 再要求 5 秒内读完，Linux 建连时把窗口钳在这个大小、读不完而误报；现在显式检查“写已卡住”，客户端用缺省缓冲读完。产品代码未改。Linux 只在本机 Colima（arm64）上复跑（20/20 绿、撤修复红），amd64 实机尚未确认。
- **换服时邮箱满不再漏旧服全服邮件（RV-20261117-01，只对新生成的工程）**：mail 的 `Summary` 新增 `BroadcastsBehind`，表示这一次全服邮件合并因邮箱全是未读而停在半路（`Summary` 本身仍成功，普通 List / Summary 的满箱语义不变）。mailbox 的 `with/rehome` 离开钩子看到它就中止换服（错误带 `svcmail.ErrMailboxFull`），玩家留在本服、清掉一些邮件后再申请；修前钩子把 `Summary` 成功当作旧服邮件已合并完，换走后旧服那封补不回来。`mailbox+rehome` 场景 2 → 3。已生成的工程手动同步 `game/controllers/mailbox_rehome.go`。
- **C# 错误码常量避开生成器自身的名字（RV-20261117-02）**：`ErrorCodes.cs` 里与类名 `ErrorCodes`、方法 `Name` / `Message`、object 继承成员（`Equals` / `GetHashCode` / `ToString` / `GetType` / `ReferenceEquals` / `MemberwiseClone`）同名的常量加后缀 `_`（`name` → `Name_`），修前合法的 errcode 名 `name` / `message` / `error_codes` 等会让客户端编译失败；`ErrorCodes` 类补 XML 注释（开 XML 文档且警告即错误时不再 CS1591）。新增 dotnet 实际编译回归 `TestGenerateCSharpCompiles`（`ROOST_REQUIRE_DOTNET=1` 时缺 dotnet 失败）。**行为变化**：用到这些名字的客户端代码改用带 `_` 的常量名。
- **room 断线重试用例的夹具时序（RV-20261118-01，测试）**：`TestRoomPresenceRetriesAFailedDisconnectAndGivesUp` 先把三次失败入队再 `Track`，修前后台断线先跑时用例偶发 `no disconnect`（审查的自走棋矩阵首次失败）。产品代码不变。
- **team：Team 声明为 Remote 共享 kind**（维护者 2026-11-18）：Team 实体加 `ownership=shared`，建队认领的那一条插入就是共享的所有权记录，不再 `EnterRemoteSharedMode`（少一次所有权记录的 findAndModify，没有建队进程独占的中间态，建队中途崩溃留下的是不卡人的共享空认领）；认领答出非共享记录时建队报错（本进程登记没有声明共享）。Team 不能退出共享。team 场景 31 → 32（新增 `TestTeamCreateClaimsSharedInOneStep`，修前红，三个变异红），4 条社交真实依赖用例通过。只对新生成 / 重新装 team 的工程生效；不要新旧二进制混跑。
- **account：合服前检查在途换服**（换服遗留，方案三期，2026-11-18）：`MergeServer`（`accountctl merge-server`，含 `-dry-run`）在被并走的服是在途换服的来源或目标时拒绝（`ErrTransferInProgress`），
  `MergeResult.TransfersInFlight` 列出这些换服，错误给出 `transfer-role list / abort` 的提示；角色存储没有在途索引时答 `ErrNoTransferIndex`。
  合服 runbook 第 3 步加跑 `merge-server -dry-run`。测试用的进程内角色存储请用 `account.NewMemoryRoles()`（带索引）。

- **修复：DataEngine 预加载 Mod 不发布自己**：`LocalPreloadMod` 在 Provide 里把自己发布为 `dataengine.preload`。原来不发布，rehome 判断不出 Player 已起服预加载，
  预加载工程起服时除了预加载的准入检查，还会再把本服库列一遍、再问一遍 account。

- `scripts/test-rehome-preload-cluster.sh`：最小模块工程（enter + rehome + gm、Player `preload=startup`、account 走 Redis Cluster）的
  真实进程演练：不带 hash tag 的 `account.key_prefix` 在 Mod 初始化被拒；起服预加载的准入检查否决 account 绑在别处的旧档；
  源服从不启动的在途换服由 account 进程的清扫按期限中止。不进 pretag。联盟 e2e `TestAllianceE2ESocialRehome` 已按 handed-off / committed 不登录的写法跑通。维护者 2026-11-18 按推荐定：没有在途索引的角色存储拒绝合服；sidmerge 清单不另加项。
- **Robot 步骤组与“除去组”门槛**：YAML 场景的顶层步骤可写 `group: <组名>`（其他位置报错），代码搭的场景用 `scenario.StepInGroup(group, name, node)`。`RunSnapshot` / loadtest JSON 新增 `groups`：每个组的 `scenarios`（成功场景数）、`steps / steps_failed`、`group_ms`（每个成功场景在组内步骤上的时间）与 `excluding_ms`（场景时间减去组内时间），各含 mean / p50 / p90 / p95 / p99 / max；`steps` 每步带 `group`。门槛新增 `p50/p90/p95/p99_excluding:<组>`，原整场景 `p95` 等不变。`Runner.GroupReport(include...)` 可直接读取。见 [Robot 报告解释](docs/framework/ROBOT.md)。
- **game-demo 机器人的 p95 门槛不再卡 saga 等待时间**（维护者 2026-11-18：saga 有能力就行）：场景里的 saga 状态轮询（demo 的 5 个、两个联盟入会场景的 3 个）标为 `saga` 组；`cmd/loadtest` 新增 `-p95-exclude-group`（缺省 `saga`），`-max-p95`（缺省 16s）判 `p95_excluding:saga`，给空串回到整场景 `p95`。saga 仍要到期望终态，失败照样计入错误率；saga 组的时间在 `groups.saga` 里报告。没有 saga 组的场景（cellworld 等）门槛不变。`scripts/perf/demo-robot.sh` 显式传 `-p95-exclude-group saga`，`summary.json` 带 `groups`。新生成的 game-demo 需要包含此改动的 core（旧 core 不认场景里的 `group`）。100 人同秒忙机一轮：100 / 100，除去 saga 组 p95 8.32s（整场景 28.9s，saga 组 p95 22.6s），证据。
- **Remote 共享 kind，facebook 一步建立**（维护者 2026-11-18 选 A）：`//roost:entity … remote=managed ownership=shared` 声明这个 kind 的实体生来共享。首写认领（写准入与 `ClaimRemoteOwnership`）一条插入就写成共享的所有权记录，没有“先独占认领、再切共享”的中间态；两个进程同时第一次写都成功（插入输了的一方读回共享记录照常准入）；认领后崩溃留下的是共享空认领，不卡别人。这类实体不能退出共享（`LeaveRemoteSharedMode` 返回 `ErrRemoteOwnerTransition`）；非持久所有权存储（Redis marker）上认领共享 kind 返回 `ErrRemoteWriteCapabilityDisabled`。未声明的 kind 行为不变。生成的登记调 `entity.DeclareRemoteSharedKind`。框架层三条新用例与真实 Mongo / Redis 用例修前红，13 个变异（框架 5、codegen 3、生成工程 3 等）全红。
  - **变化**：`WriteAuthority.ClaimAuthorityState` 加 `shared` 参数（自定义实现要跟着改）。facebook：实体声明 `ownership=shared`；`Ensure` 只 `GetOrCreate` 进内存，不再认领、切共享；删除 `facebook.ErrOpening`。两个 game 同时第一次投给同一个人时两份邀请都进收件箱；读守卫保留，注释改为真实理由；场景数不变（9）。`TestAllianceE2ESocialTeamInvite` 加了两个 game 同时邀请同一人的一段，通过（修前的两步写法在真实依赖下没复现出红，确定性的红在框架层）。
  - **升级**：所有权记录格式不变；只对新生成 / 重新装 facebook 的工程生效，旧数据里“认领了还没切共享”的独占 Facebook 记录不会自动变成共享，未上线按清空处理。
- **修复：remoteentity——请求一个内存与权威里都不存在的 Remote 实体时，写准入不再先认领它**（2026-11-18，facebook 实施中发现，维护者定查清并修框架）：Nest 请求（含只读请求）声明一个没有所有权记录、在本进程内存与权威里都不存在的 Remote 实体时，先确认存在再认领；不存在就照旧答 `entity_not_found`、不留空认领。修前一次只读请求就会把它独占认领给本进程，别的进程之后认领不了、切不了共享，且没有时限（facebook 收件箱在真实依赖下踩到）。`remote_entity.empty_claim_total{left}` 不再计这种情形。新用例 `TestRequestOnAnEntityThatDoesNotExistClaimsNothing` 修前红，两个变异红；去掉 facebook 读守卫后 `TestAllianceE2ESocialTeamInvite` 修前红、修后绿。
- **C# 开房间 SDK 支持 Unity WebGL（维护者 2026-11-18 定 A1）**：
  - `RelayClientOptions.PumpDriven`（缺省 false，其他平台不变）打开时不用线程池与计时器：读循环在主线程上起，所有等待回到调用者的上下文；
    心跳、读超时、连接超时、重连退避由 `Pump` 按时钟检查。
  - `LobbyClient` 的 HTTP 抽成 `ILobbyHttp`：缺省 `HttpClientLobbyHttp`，WebGL 用 `UnityWebRequest` 实现，参考
    `unity-webgl-smoke/Assets/RelaySmoke/UnityWebRequestLobbyHttp.cs`，替换原来的 `UnityWebRequestHandler`。新构造函数
    `LobbyClient(url, token, ILobbyHttp, pumpDriven)`；`PumpDriven` 的 `RelayClient` 要求 lobby 也是 `pumpDriven`。
  - `RelayCodec.ReadAsync(IRelayTransport, …)` 多一个可选参数 `continueOnCapturedContext`。
  - 实测：Unity 6000.7.0b7 WebGL 构建在浏览器里建房、加入、收发、停 45s / 60s、离开，两次通过；同一构建关掉开关仍卡在第一个 lobby 请求。
    .NET 新增单线程用例组：关开关红、开开关绿，变异 6 处红。
  - 不 `Pump` 时：成员超过 relay `idle_timeout`（30s）、房主超过 `host_idle_timeout`（2s）被断开，恢复 `Pump` 后按 `ReconnectAttempts` 重连。
  - 测试对端新增 `ROOST_RELAYPEER_IDLE_MS`。
  - 证据
- **开房间 SDK 的高层离开多返回“房间已不在”标志（维护者 2026-11-18）**：签名改动，未上线不兼容。
  - Go `Client.Leave` 返回 `(LeaveResult, error)`；
  - C# `LeaveAsync` 返回 `RelayLeaveResult`；
  - TS `leave()` / `WebHost.leave()` 返回 `{ roomGone }`。

  lobby 答 `room_not_found` 时 `RoomGone` 为 true，正常离开为 false。
- **Go 开房间 SDK 的 deflate 复用压缩器与解压器**（`sync.Pool` + `Reset`）：
  - 压出的字节不变；
  - 1KiB 快照压缩每次分配 1.08 MB → 836 B、68 µs → 5.9 µs；24 个子项 B/op 几何平均 −92%。

  C# / TS 没有同类大分配，不改。
- **Robot 逐步计时**：YAML 场景的每个顶层步骤自动计时（名字为两位序号加子树摘要，如 `30 retry(wait 250ms,alliance_op_status)`），代码搭的场景用 `scenario.Step(name, node)`。`RunSnapshot` / loadtest JSON 新增 `steps`：每步样本数、ok / failed、mean / p50 / p95 / max、`wait_mean_ms`（场景 wait 节点睡掉的时间）、`retry_attempts_avg / max`。`Runner.StepReport()` 可直接读取。`scripts/perf/demo-robot.sh` 的 `summary.json` 增加 `steps_by_mean_ms`。见 [Robot 报告解释](docs/framework/ROBOT.md)。
- **测试：account 契约用例在 Redis Cluster 上的 10 条 `CROSSSLOT`**（2026-11-18，C6 B 实施时发现）：`createRoleService` 夹具在 Cluster 上前缀没带 hash tag（产品侧 Mod 本来就要求带），R2 只改了另一个夹具；改成同一写法后整包在 Cluster 上通过。
- **改密码自动吊销游戏账号 token（交接 C6 第 1 点，维护者 2026-11-18 选 B；账号记录多一个字段，未上线不兼容）**：`svcaccount.Verified` 多 `CredentialVersion`（不透明字符串，至多 128 字节，空 = 渠道不提供，行为不变），账号记录多 `CredentialVersion`。`Login` 在写账号记录的同一次比较后写入里比较：存过且不同就把 `GameTokenGeneration` 加一（与 `RevokeGameTokens` 同一个计数），此前签发的 gt2 全部失效、之后签发的可用；第一次见到只记录，相同或空不动；被封的账号登录照样被拒，但版本变化照样落库。并发登录不会多加或丢加（同一个新版本只加一次，两个不同新版本加两次）。account_auth 模板的开发登录支持 `<dev_token>#<密码版本>` 演示，`verifyChannel` 注释写明接法；场景 6 → 7（只对新安装的模块）。手动的 `RevokeGameTokens` / `accountctl revoke-game-tokens` 仍在，用于当场吊销。
- **生成物要求的最低 core 提到 v1.54.0**（2026-11-18）：生成的 bootstrap 把模块配置声明交给 `wiring/modulehost`（R5），声明了 websocket 的工程读 `trusted_proxies`，开房间工程装配 `wiring/lobby` / `wiring/relay`，都要 v1.54.0；framework-compat 的 minimum 一栏随之改为 v1.54.0。

## [v1.54.0] - 2026-11-18

- **性能：v1.54.0 发版前的压缩测量**（2026-11-18，维护者“性能测量先压缩”）：新增 `BenchmarkSnapshotCompression`（`client/relay`，三种载荷 × 1～256KiB）。deflate 把房间状态 JSON 压到约 0.20、二进制约 0.33，256KiB 一次 0.8～1.3 ms，每次压缩固定约 1 MB 分配。M-2 移动每拍 12 次分配、约 940 B。机器人同秒起跑：100 人 100 / 100（p95 24.8s 超门槛），200 人 80 / 200（AddExp sync timeout 108 次）。非空闲机，爬坡与 M-1、M-3～M-11 没跑。
- **C# 开房间 SDK 支持 WebSocket**（交接 C1，维护者 2026-11-17 按推荐）：传输抽成公开接口 `IRelayTransport`，自带 `TcpRelayTransport`（缺省）与 `WebSocketRelayTransport`（`ClientWebSocket`）；`RelayClientOptions.Transport` 决定向 lobby 要哪种地址，断线重连沿用同一种（原来重连固定要 TCP）；`TransportFactory` 可换成自己的实现。发送一帧一条二进制消息，接收按字节流拼帧。`RelayCodec.ReadAsync` 多一个 `IRelayTransport` 重载。Go SDK 不加 WebSocket。新增 `client/dotnet/unity-webgl-smoke`：Unity 最小冒烟工程与 WebGL 桥接参考（jslib + `BrowserRelayTransport` + `UnityWebRequestHandler`）。实测：Unity 编辑器上 TCP / WebSocket 可用；**Unity WebGL 上 SDK 现在跑不起来**（线程池、计时器与 `ConfigureAwait(false)` 之后的续行不运行），桥接本身可用，SDK 调度怎么改待维护者定。
- **修复：WebSocket 连接偶发被自己的旧写期限关掉（relay 与 Gate）**（2026-11-17，C1 实测发现）：`infra/network/wsconn` 原来把读写期限原样交给 coder/websocket 的 `NetConn`，它的期限计时器一直挂着；调用方每次写前设期限、写完不清（relay 的 `writeLoop`、Gate 的会话写），下一次写恰在上一次期限的到期点开始时，到期回调把新的写当成“写在期限处未完成”，关掉整条连接。relay 的 WebSocket 成员因此偶发在心跳的整 10s 点被断开（Unity 编辑器冒烟 13 次里 5 次；读报 `use of closed network connection`，写无错）；独立 Gate 按单帧发送预算的节奏推送时同样会撞上。另外期限已过时紧接着的写不是立即拒绝，而是照样写出或关掉连接。现在期限只在一次读写进行期间交给库：开始时已过期立即拒绝、连接保留；读写结束即停掉计时器。红用例 `TestAStaleWriteDeadlineDoesNotCloseALaterWrite`、`TestAnExpiredWriteDeadlineRefusesTheVeryNextWrite`（wsconn）、`TestAnEarlierFramesDeadlineDoesNotBreakTheNextWebSocketWrite`（gateway）在 GOMAXPROCS(1) 下固定调度次序，修前不带 -race 49～50/50 红；两个变异都红。
- **修复：房间里最后一个人离开时 SDK 不再报错**（Go / C# / TS，2026-11-17，C1 实测发现）：Go `Client.Leave`、C# `LeaveAsync`、TS `leave()` 遇到 lobby 答 `room_not_found`（房间已关或过了寿命，最常见的是 relay 收到最后一人的 `Leave` 帧随即关房、lobby 的 leave 晚到一步）算离开成功；其余 lobby 错误照常返回。lobby 的 HTTP 契约、房间寿命与“重启即丢房”不变，直接调 lobby 客户端的 leave 仍拿到 `room_not_found`。三份 SDK 的同形用例修前红、修后绿，变异红；`client/README.md` 更正：Go / C# 先在 relay 上发 Leave 再经 lobby，TS 只经 lobby。
- **测试：`scripts/test-seamless-demo.sh` 支持整体端口偏移**（`ROOST_SEAMLESS_PORT_OFFSET=N`，缺省 0 行为不变）：生成配置里 demo 的全部端口（玩家 TCP、ops、注册地址、account web / portal 目录）、派生的 sid 1001～1004、drill / loadtest 的地址、缺省 etcd 端口一起加 N，起进程前核对配置与 endpoints 一致，任何端口超过 65535 退出 2；端口占用检查多查 account 的 8081。CellWorld 业务适配进模块与 facebook 模块之后，在本机私有依赖（mirror-local）上以偏移 3000 复跑：缺省档 15 步 + 普通场景机器人、`ROOST_SEAMLESS_TERRAIN=1` 档 7 步全部通过（SceneActor 在真实格进程建出、kill -9 后按 Player 的恢复快照重建、重启回到保存位置、死亡回执、跨 game 队伍邀请）。
- **game-demo：通关榜用例在 R5 之后读到缺省榜 `total`**（2026-11-17）：`game/controllers` 的 `TestDungeonClearSubmitsTheSeasonCountAsASnapshot` 单测不经 bootstrap，没有装载 demo 写进 game 服务配置的 `leaderboard.board_id: clears`，读到模块声明的缺省值而失败。通关榜的端点用例改为先按进程的读法装载开发配置的 `leaderboard:` 段（与 `leaderboard_board_test.go` 同一做法），断言仍是 `clears`，运行时代码不变；两个变异（不装载、配置改回 total）都红。
- **新模块 facebook，队伍邀请跨 game 投递**（维护者 2026-11-17 推荐做法：每个 player 一个伴生的 facebook remote entity）：每名玩家一个伴生的共享 Remote 实体 Facebook（号由玩家号推出，归 game 服务、共享模式，符合 D14），记跨 game 的邀请收件箱（上限 64 条、同队再邀只延长、过期清理）。邀请提交后由第一次写它的 game 建出、strict 事务记入收件箱，并经 syncbus 主题 `facebook` 广播告知；哪个 game 上有被邀请人的会话就由哪个推 `TeamInvited`，离线的登录后用 `TeamInvites` 查到，接受仍以 Team 上的记录为准。业务按来源实体 kind 用 `facebook.OnInvite` 登记告知处理。facebook 9 个场景；team `requires: [facebook]`，场景 35 → 31（收件箱场景移到 facebook）。新增真实依赖用例 `TestAllianceE2ESocialTeamInvite`（两个 game 进程、真实 Mongo 副本集 / Redis / NATS JetStream，修前红），10 个变异全红。实施中发现：只读的 Nest 请求会认领还没有所有权记录的 Remote 实体，facebook 查收件箱前先看所有权绕开（框架行为没改）。
  - **升级**：存储变化——`PlayerDao.Team.Invited` 删除，新集合 `facebook`；game-demo 装 team 时先装 facebook，Team 及之后的实体 / 组件号顺移。只对新生成 / 新装 team 的工程生效，不兼容旧工程。
- **cellworld 模块：CellWorld 业务适配进模块（D21 后半第一块，维护者 2026-11-17“CellWorld 可以做了”）**：模块带来玩家在格上的 SceneActor 实体（`game/entities/scene_actor`、`db/def/scene_actor.go`）、分区状态的嵌套类型（`db/def/cellworld.go`）、Player 上的模块状态 `CellworldBase`（恢复快照与死亡回执，`cellworld_base`）与 `game/modules/cellworldhost` 里的 Node 安装点、格心跳登记、DAO 与 Actor / Base 状态的映射（`ReadActor` / `WriteActor` / `ReadBase` / `WriteBase`）、死亡回执；模块场景 10 → 17，9 个变异全红。game-demo 改为在 Monster 实体之后单独先装 cellworld，删掉自己的 `game/partition`、SceneActor 实体与 DAO，Player / 怪物 / 服务只写模块没覆盖的部分。
  - **升级**：game-demo 的 PlayerDao `schema` 5 → 6（`cell_recovery` / `cell_death_receipts` 移进 `cellworld_base`），实体号 SceneActor 9 → 5、Team 5 → 6、Alliance 6 → 7、AllianceMember 7 → 8、Room 8 → 9；未上线不兼容，旧 demo 数据清空、先停旧再起新。只对新生成 / 新装模块的工程负责。
- **游戏账号 token 改成 gt2，可按账号整代吊销（交接 C6 选项 2，维护者 2026-11-17；升级需让客户端重新取 token）**：格式 `gt2.<过期秒>.<游戏>.<账号>.<代数>.<签名>`，旧 gt1 一律答 `ErrSessionInvalid`（未上线，不兼容）。账号记录多 `GameTokenGeneration`；签发时写进 token（签名覆盖它），`ValidateGameToken` 与重读的账号比较（不多一次读）。新总线接口 `Accounts.RevokeGameTokens(ctx, accountID) (generation, error)`：代数加一并落库，在此之前签发的全部失效、之后签发的照常可用，封号行为不变。login 模块的 `cmd/accountctl` 新增 `revoke-game-tokens -account <账号号>`（只对新安装的模块；login 场景 32 → 33）。account 没有改密码路径，凭证变更由渠道 / 账号中心经总线调 `RevokeGameTokens`（account_auth README）。不做单张吊销、不断开已连上 relay 的房间、portal 不加登出。lobby 接口不变。证据 c6-gt-token-generation。
- **收口两条**（2026-11-17）：“锁改存 etcd（待最终全量）”删除——全量与真实进程演练在 v1.52.0 时已做，今天补了“去掉 KeepAliveOnce 失败即返回”的变异（变红）；“登录潮里 account CreateRole 超时”按维护者决定关闭（触发条件已由 chat 写排队与公告合并去掉，记为未归因）。
- **relay 协议：Welcome 带 epoch、前台上报、状态字节带压缩方式标识**（维护者 2026-11-17，交接 C2、C4 按推荐：C2 一 + 二的选项 1、C4 A + D）：
  - `Welcome` 固定 13 字节 `[角色][房主槽位 4B][epoch 8B]`；选人阶段进房的连接拿到房主槽位 0 和新一轮的 epoch；三份 SDK 在 Welcome 时（含重连）更新 `Role` 的 epoch。
  - 新控制帧 `Presence = 85`（成员 → relay，`[1/0]`）与 `MemberPresence = 70`（relay → 当前已就绪的房主，Seq 为成员槽位）；relay 只核格式，选人阶段 / 宽限期 / 房主自己发的丢弃，计入帧率限额。SDK 新增 `SetForeground`、`OnMemberPresence`，收到 HostChanged 与每次连上后自动重发；没连上时先记下、连上后发出。TS `WebHost` 按页面可见性上报；游戏没有显式声明候选顺序时，房主自动“前台在前、槽位升序”声明，游戏显式声明的优先。Go / C# 不自动排序。
  - 快照与交接数据非空时是 `[压缩方式 1B][压缩后]`：0 不压缩、1 deflate（谁都解得开），2～255 归游戏；不认识的标识报明确错误（Go `ErrUnknownCompression`、C# `RelayUnknownCompressionException`、TS `UnknownCompressionError`）。缺省仍用 deflate，不加依赖，三份 README 给了接入 zstd / LZ4 的示例（示例代码在各自测试里编译）。
  - 金样 `relay-packets.json` 变为 31 条（`relay_welcome` 与快照、交接各条变了，新增 4 条）。
  - **升级**：不兼容。relay 与三份 SDK 必须一起升级：旧客户端收到 13 字节 Welcome 按协议错误断开，新客户端不接受旧 relay 的 5 字节 Welcome；旧客户端的状态字节没有标识。
  - **验证**：金样先红，16 个变异全红；Go、TS 60/60、C# 409 项通过。浏览器真实切后台、Unity 没测。
- **换服：源服重启后不等登录也能恢复，committed 崩溃窗口（Q4）关闭**（R2，D7 A / D8 A，维护者 2026-11-14 已定）：
  - **account**：在途换服索引（Redis 上 `<key_prefix>:transfers` 有序集合，与角色记录同一个脚本维护）与 `ListRoleTransfers(from)` / `RoleBindingsAway(sid, ids)`（上总线）；每 30s 清扫过期的在途换服；期限（`now >= DeadlineUnix`）之后的 `CommitRoleTransfer` 答 `ErrTransferStale` 并记为已中止（`LastTransfer.Note` 以 `expired:` 开头），原来期限只记录。`accountctl transfer-role list [-from SID]`。**Redis Cluster 上 account 的 `key_prefix` 必须带 hash tag**，否则 Mod 初始化报错。
  - **DataEngine**：本地起服预加载的准入检查（`PreloadAdmitter`，`PreloadAdmitCapability(kind)`，被否决的计 `dataengine.local_preload_total{result="skipped"}`）与只列不加载的 `Mod.ListLocalEntityIDs`。
  - **rehome 模块**：恢复循环（`service.started` 之后起）——起服核对本服库里的玩家，account 绑在别处的旧档不加载、补搬确认后按版本删除（D7）；之后定期按在途索引接着做本服发起的换服（D8）。模块场景 50 → 62。演练中发现并修复：恢复循环早于 game-demo 的 Service.Init 发布 Residency，缺省实现抢先注册写闸门导致起服失败。
  - **验证**：`scripts/test-demo-rehome.sh` 六个真实 SIGKILL 点重启后都不登录，committed 点要求源档删除（原来按 Q4 保留），私有 mirror-local 连续两遍 7 / 7；12 个变异全红；account 契约在单机 Redis 与私有 Cluster（3 主 3 从）上通过。联盟 e2e 没跑（尚未确认）。
  - **升级**：先停旧 account 再起新的；已有的在途换服不在索引里（未部署，不做迁移），需要时用 `accountctl transfer-role abort` 了结。
- **生成器：生产 compose 发布 ops，只绑本机**（维护者 2026-11-17）：每个服务的容器里 ops 都是 9100，`docker-compose.prod.yaml` 现在给每个服务发布 `"127.0.0.1:<9100+端口块>:9100"`（与开发环境同一个号，各服务不撞）：管理端口不对公网，宿主机上的采集器能抓 `/metrics`、`/readyz`，与 k8s 只放行监控命名空间同一口径。之前 compose 不发布 ops，从容器外抓不到指标。所有工程的 compose 都多这一行（每个服务都有 `ports:`）；已有工程 `roost project sync` 后生效。新用例 `TestProductionComposePublishesOpsOnLoopback`（修前红，宿主机端口两两不同）。
- **模块清单可以声明配置（R5，D19 B，维护者 2026-11-14 已定）**：`module.yaml` 新增 `config: {package, type, use}`，指向模块包里带 `config` tag 的结构体（与 Mod 配置声明同一写法）；安装器从模块源码读出键，把起步 YAML 写进宿主服务的开发、生产示例与 k8s secret 示例配置，生成的 bootstrap 把声明交给 `wiring/modulehost`（托管服务上是模块入口的 Mod，业务服务上另加一个只带配置的 Mod），`--check-config`、`roost config check`、`--print-config(-schema)`、doctor 都看得见，结构体的 `ValidateConfig` 走 App 的跨 Mod 检查，启动时装载一次、经 `Value[T]` 读。迁成配置（缺省值与原常量相同）：`profile.exp_per_level`；`stamina.{max,hard_cap,regen_interval,refill_daily_limit,refill_price_step}`；`leaderboard.{board_id,season,min_score,max_score,default_top,max_top}`（原 `leaderboard_board.go`）；`mailbox.ledger_prune_grace`（原 600 秒常量，缺省 10m、下限 2m、整秒）；`portal.servers`（只声明）。demo 的 clears 榜改写配置。`wiring/modulehost` 新增 `ConfigOf`、`Value[T]`，`Module.Start` 可为空。
  - **行为变化**：装了带配置模块的业务服务多一个只带配置的 modulehost Mod，生成的 `shutdown.total_timeout` 多 3s；模块配置写错时 `roost config check` 退出 3（由进程判断，`--keys-only` 不认模块键）。
  - **升级**：只对新生成 / 新安装的工程生效，已有工程不迁移（线上未部署）；模块模板变了，digest 随之变化。
  - **验证**：修前六个写错的值 `config check` 全部通过，修后按键名报错；12 个变异全红；模块脚本 `modules: ok`（各模块场景数不变）、`TestDemo*`、`TestRecipesCreateBuildableCompositions`、card-rpg / merge-casual 两类玩法通过。没有用改过的配置真实启动业务进程演练（尚未确认）。
- **配置表：schema 包里的具名标量类型按底层类型处理**（交接 C5 (a)，维护者选推荐）：`type Rank int32` 这类声明在 schema 包里、底层是内建标量的具名类型，CSV 转换、index、客户端导出都按底层类型（C# 生成 `int`，不生成 enum；manifest 字段类型写底层类型）；服务端生成的 Go 写成 `meta0.Rank`（以前生成代码里是没有包名的类型名，无法编译）。别的包里的具名类型与底层不是内建标量的具名类型仍报错，报错说明原因。ref 的类型核对改按“导入路径 + 类型名”比较。
- **配置表：数字规范写法两端一致**（交接 C5 (b)）：C# 运行部分的 `ConfigJson.Canonical` 改成与 `rules.Canonical` 相同的规则（`1e+21`、`1e-05`、`1.2345675e+06`，超出 double 范围取原文）；修前 57 条样例里 C# 有 24 条与 Go 不同，不只是大小写。两端共用样例表 `framework/configdata/rules/testdata/canonical_numbers.json`。规范字符串不进入任何哈希，`data_version` 不变；导出的 `csharp/ConfigJson.cs` 内容变化，`roost generate --check` 会报过期，重新生成并提交。
- **配置表：横排表运行时转换报文件行号**（交接 C5 (c)）：生成的 `Convert<Type>CSV` 报错的 `row=` 是文件里的行号（注释行计数，跨行的带引号单元格报记录开始的行）。**升级**：重新生成并提交 `configs/generated/gen_table_config.go`。三项先红后绿、变异全红，证据
- **WebSocket 接入：七层负载均衡后取真实 IP**（维护者 2026-11-17 选 C3 推荐 A）：`wsconn.Config.TrustedProxies` / `gateway.WebSocketConfig.TrustedProxies`，生成工程的键 `player_access.tcp.websocket.trusted_proxies`、`player_access.gate.websocket.trusted_proxies`（逗号分隔的 CIDR 或单个地址）。不写时行为不变（不读请求头，按 TCP 对端计数）。写上负载均衡的地址后，对端在列表里的连接按 `X-Forwarded-For` 从右往左第一个不可信的地址计 `max_connections_per_ip`、交给鉴权器；取不出时退回对端地址并计 `player_tcp_websocket_forwarded_fallback_total{reason=missing|invalid|all_trusted}`。只认 `X-Forwarded-For`。`0.0.0.0/0`、`::/0` 与 IPv4 映射的 IPv6 前缀被拒（运行时 `ValidateTCPConfig`；生成工程的启动前检查、`--check-config`、`roost config check`、doctor `config-check`，生成的 `tcpConfig` / `gateConfig` 多了 `ValidateConfig`）。
  - **行为变化**：配了可信代理且对端可信时 `wsconn.Conn.RemoteAddr()` 返回转发的客户端地址（端口 0），TCP 对端改由 `Conn.PeerAddr()` 给出；按 IP 拒绝的连接写 Debug 日志（`client`、`peer`）。relay 不开放这一项、没有按 IP 的连接限额；PROXY protocol 不做。
  - **升级**：声明了 websocket 的已生成工程要 `roost project sync` 重新生成 `server_gen.go` 才读得到这个键。
  - **验证**：方案测试 1～6 先红后绿（含 Gate 端到端：同一可信代理后两个客户端地址、上限 1），6 个变异全红；没有经真实七层负载均衡演练。
- **根包门禁跳过以 `.` 开头的目录**（2026-11-17）：根包里遍历仓库的测试（依赖边界、真实依赖登记、指标名、验收锁等）原来只跳过 `.git`，`.claude/worktrees` 里 agent 的整仓副本被当成本仓的包与用例，`TestGeneratedProjectRealDependencyTestsHaveAnEntry` 报一串副本里的用例没登记。现在按 Go 工具链的惯例跳过所有以 `.` 开头的子目录（`hiddenDir`）。
- **relay 重启即丢房**（维护者 2026-11-17 选 A，多进程演练查出）：relay 在 `room_ttl` 内重启时，房主重连会在新进程上重建同一个房间号，比房主早到的成员收到 `Closed{room_not_found}` 被关在外面，新进程的报告序号从 1 重数，lobby 在追上旧序号之前不改在线名单（演练里 52 秒）。现在 lobby 验权对已被 relay 报告过的房间（`relay_seq > 0`）拒绝建房（`room_not_found`，relay 关成 `lobby_rejected`），房间按“relay 崩溃时房间丢失”处理，目录在 `room_ttl` 内消失。代价：relay 重启时所有已开的房间都丢，包括只有房主的。先红后绿（内存、Redis），变异红；`wiring/relay` 的踢人契约用例按新行为改写（重启后房主建房被拒、被踢者的旧令牌是 `room_not_found`）。[RELAY §7](docs/framework/RELAY.md) · [LOBBY §5.2](docs/framework/LOBBY.md)
- **lobby：relay 崩溃后，重连的 join 不再给房间续命**（2026-11-17，多进程演练查出）：客户端按 SDK 重连策略每次先向 lobby join，join（以及离开、改状态）写记录会重置 Redis 键的 TTL，relay 被 kill -9 后房间多活了约 87 秒、一直列在大厅里可加入；契约是最后一条 relay 报告之后 `room_ttl` 内消失。房间记录新增 `alive_until_unix_ms`，只在建房与接受 relay 报告时续命；join、leave、改状态、relay 验权、列表、报告入口都按它判断。修后重演：约 30s 从列表消失，客户端拿到 404 停止重连。先红后绿（内存、Redis），6 个变异全红。旧记录没有这个字段按已过期处理（线上未部署，不做兼容）。同一轮演练：两个 relay 的分布、kill -9 房主客户端、吞吐基线，LOBBY.md §7 补两条限制（同一秒连续建房会分到同一个 relay；relay 死后 etcd 租约到期前新房间仍可能分给它）。
- **pretag 缺 .NET SDK 时失败，不再静默跳过 C# 用例**（2026-11-17）：pretag 的 `go test ./...` 与 C# 金样步骤带 `ROOST_REQUIRE_DOTNET=1`；`TestClientConfigCSharpRuntime` 与 `TestClientSDKAgainstGeneratedPlayerTCP` 都认这个开关（缺 dotnet 时失败，不设时仍 SKIP）。发版机器必须装 .NET 10 SDK。
- **cellworld 模块：补 AddIngress 失败分支的场景**（只对新安装的工程）：`TestCellworldStartAfterInputsClosedTakesTheNodeDown`（Node 就绪后 AddIngress 失败时 Start 停下 Node、从 Host 拿下、回到未启动），4 个变异全红；`roost module verify cellworld` 9 → 10 条。同时在真实 Redis 上补跑了 account 的游戏账号 token 与多服务用例（整包 155 条通过，坏地址反证 7 条失败）。
- **生成器：生产 compose 发布玩家 TCP 7000**（2026-11-17，交接 A2）：`deploy/docker/docker-compose.prod.yaml` 自 2026-08-30 引入起没有给玩家 TCP 写 `ports`，而 docker run 示例、k8s 模板与生成工程的文档都声明 7000，按 compose 部署时玩家从宿主机外连不上（Colima 实测确认）。现在监听玩家 TCP 的服务（独立 Gate，或嵌入 TCP 所在的服务）多出 `"7000:7000"`，与 k8s 的 `player-tcp` 同一组判断；声明了 websocket 的工程同一段 `ports` 里是 7000 与 7080。没有玩家接入的工程生成结果不变；已有工程 `roost project sync` 后 compose 多出这两行。新用例 `TestProductionComposePublishesPlayerTCPOnTheListener`（Gate、嵌入两种，修前红）；`TestPlayerWebSocketPortIsDeployed` 的 compose 断言改为 7000 与 7080 都在。ops 9100 仍不发布，是否有意尚未确认。
- **lobby：离开房间不再被在途的 relay 报告撤销**（2026-11-17，交接 A1）：成员经 lobby 离开后，lobby 若再处理到 relay 在他离开前发出的在线名单（`seq` 更大、名单里还有他），以前会把他补回目录并记成连上过，再 join 就不查密码、人数和“已开始”。现在房间记录多一个 `leaving` 名单：`LeaveRoom` 记下，relay 报 `member_left` 或他重新 join 时清掉；名单里的人不被在线名单补回、不被记成 `connected`，新的报告里仍在线就再发一次 `leave` 命令。被踢的人原本就不受影响。先红后绿（内存、Redis 两种目录），5 个变异全红。2026-11-17 sdk 组那一次 `./client/relay` FAIL 是否就是它仍不能确定删去。证据 · 排查
- **不带 game 的开房间工程能登录、能拿 gt1 了：account 的登录协作者拆成 account_auth 模块，portal 不再依赖 login（维护者 2026-11-17；只对新装的模块）**：之前 `-template lobby` 工程（只托管 account、lobby、relay）装不上 login / portal，没有登录入口、换不了游戏账号 token，`services/account/collaborators.go` 是拒绝桩、doctor 的 `collaborators:account` 报 FAIL。现在 `roost module add portal` 一条命令装好（`roost help lobby` 与 `project new -template lobby` 的最后一行提示它；生成器仍只出框架骨架，不预装）。
  - **新模块 `account_auth`**：login 里只属于 account 的五个文件（`services/account/collaborators.go`、`login_dev.go`、`login_channels.go`、`login_player_id.go`、`login_test.go`）原样搬过来，`replaces` 接管 account 的协作者桩；6 条场景（`^TestLogin`）。`cmd/accountctl` 留在 login（它只登记区服，不带 game 的工程没有区服；装进去反而让 `make dev-run` 登记一个没人能进的服，清单就不空了）。
  - **login** `requires: [account_auth]`，`replaces` 只剩玩家 TCP 鉴权桩，场景数 38 → 32（account 一侧的 6 条随 account_auth 计）。HEAD 上 login 的清单写 37、实际 38（1e73fc0d 给 accountctl 加了一条没改数），`roost module verify login` 与 `TestModulePortalInstallsOnTheHostedAccountService`、`TestModuleLoginReplacesTheAuthenticatorAndAccountStubs` 在 HEAD 上是红的；后一个用例另有一处把 accountctl 里的 Go 复合字面量 `{{Name: …}}` 当成没渲染的占位，一并改成只认 `{{大写名字}}`。
  - **portal** `requires: [account_auth]`，不 import 任何 game 包：握手票据的 `enter:` 前缀由入口自己的 `EnterTicketPrefix` 拼（与 login 的认证器两边各写一份，新联动 `portal + login` 的 1 条场景用真实认证器核对）；portal 自己的 15 条场景改为直接问 account 的 `EnterServer`。在不带 game 的工程里：`/portal/login` 带 `game` 与 `/portal/game-token` 照常给 gt1，`/portal/servers` 的区服清单为空、推荐 0，`/portal/enter` 带 account 的 `560104`（server_invalid）拒绝。有 game 的工程单独装 portal 不再带上 login（握手、玩家 TCP、`cmd/accountctl` 要 `roost module add login`）。
  - **安装器**：工程没有运行 Nest 的业务服务时，不要业务服务的模块（`ModuleSpec.needsBusinessService` 为假：不带实体、状态、协议、manager、saga、新服务、玩家接入，没有 `game/` 等目录下的文件，入口在托管服务上）可以装，记录的 `service` 为空、`plan` 打印 `service: none`，`needs.uses` 只要求工程已托管那个框架服务；要业务服务的模块（login）拒绝并说明。联动清单新增 `with.<对方>.requires`（三方联动：portal 的 `with.enter` 还要 login，三个里最后装上的那个装上时写）。doctor 的 `collaborators:account` 失败说明里带上 `roost module add account_auth` / `portal`。
  - **生成结果变化**（旧生成器 HEAD 187e4a24 与新生成器各生成一遍对比）：plain、`-template game` 整目录相同；`-template game` + `module add login portal` 与 game-demo 只差四处——`roost.yaml` 的 `modules`（多 `account_auth` 记录，login 的 digest / `requires` / 文件少五个，portal 的 digest / `requires` / 多 `with.login`）、`services/account/portal/portal.go`（去掉 login 的 import，用 `EnterTicketPrefix`）、`portal_test.go`（握手改问 account）、新文件 `portal_login_test.go`；account 的五个文件逐字节相同，错误码号不变。
  - **升级**：线上未部署，不做兼容。已经装了 login（旧版本）的工程不会自动拆分；之后再装 portal 时安装器要先装 account_auth，而它的文件已被旧 login 写过，会被拒绝（`already exists and is not this module's file`）——这样的工程按旧清单手工照搬，或重新生成。
  - **验证**：`-template lobby` + `roost module add portal` 的工程 build、vet、`generate --check`、`module verify`（account_auth 6、portal 15）通过，doctor 0 FAIL；account、lobby、relay 三个真实进程（隔离环境的 Redis、NATS，私有 etcd）上用 Go SDK 走完：两个账号 `/portal/login` 带 `game` 拿 gt1、建房 / 加入、relay 游戏与房间通道各收发一帧、主动转交、lobby 房主变成新房主、新房主踢人后再 join 答 `kicked`、旧令牌连 relay 收到 `Closed{kicked}`。证据 lobby-relay-portal。
- **生成物要求的最低 core 提到 v1.53.0**（2026-11-17）：生成的 Gate 装配会传 `wiring/gate.Options` 的 `GateService` / `GameService`（RV-20261116-02 修复新增），要 v1.53.0；framework-compat 的 minimum 一栏随之改为 v1.53.0。
- **开房间联机：大厅 lobby + 转发 relay，房主的客户端做 host（维护者 2026-11-16、11-17，§6 是 12 条决定）**：新场景，不需要 game 服务。客户端凭 account 签的游戏账号 token 到 lobby 建房 / 加入，拿到 relay 地址与房间令牌后直连 relay；relay 只读帧头、不解析载荷，玩法逻辑跑在房主的客户端上，服务器不托管房间逻辑。下面按块列出：Gate 的 WebSocket 接入层、account、lobby、relay、生成器、三份客户端 SDK。
  - **升级与不兼容**：线上未部署，不做旧进程、旧数据兼容。relay 与 lobby **必须一起升级**：新 relay 每条连接都向 lobby 验权，旧 lobby 不答 `verify`，新 relay 会拒绝全部连接（`Closed{lobby_unavailable}`）。lobby 依赖 account 的新总线接口，account 先于 lobby 升级。没声明 lobby、relay、websocket 的工程生成结果不变（配置表的 `#` 注释行除外，见本节最后一条）。
  - **验证到哪**：Web 端房主在 Claude 桌面应用内置浏览器面板（Chromium）里两个标签页演练通过（建房、加入、主动转交、刷新恢复、隐藏让出），“切到后台”用演示页的模拟按钮触发；Safari、Firefox、手机浏览器没测，Unity Editor / IL2CPP 没跑，lobby + relay 的多进程演练（真实进程、kill -9、两个 relay 实例）没有做。与“客户端：遗留”，演练证据 browser。
- **Gate 的 WebSocket 接入层（方案 §4.7.1、§6 第 9 条）**：浏览器可以经 WebSocket 连玩家接入（独立 Gate 与嵌入 TCP 都能开）。契约见 [GATEWAY §6](docs/framework/GATEWAY.md#6-websocket-接入)。
  - **共用适配器** `infra/network/wsconn`：新依赖 `github.com/coder/websocket v1.8.15`。`wsconn.Listen` / `NewListener` 产出 `net.Listener`，Gate、嵌入 TCP 与 relay 共用。
  - **用法**：`gateway.TCPConfig.WebSocket{Addr, Path, AllowedOrigins}`，`Addr` 为空不开，`Path` 缺省 `/ws`；手工接线用 `wiring/gate.Options.TCP.WebSocket`。打开后多开一个监听，连接进同一个 accept 循环：握手、票据、连接代号、路由、出站预算、准入上限都与 TCP 相同。
  - **帧**：客户端每条二进制消息装一个 RS v2 帧，服务端按字节流读；服务端写出的每一帧恰好是一条消息。文本消息以 1003 关闭；超过一个最大帧以 1009 关闭。保活用 RS 心跳，不用 WebSocket ping。TLS（wss）由前置负载均衡终结。
  - **Origin**：不带 `Origin` 的请求（原生客户端、工具）总是放行；带 `Origin` 的必须匹配 `allowed_origins`，否则 403。**白名单为空时拒绝所有带 Origin 的请求，同源页面也拒绝。**
  - **与 TCP 的差别**：期限在一次读写进行中到期时关闭整条连接（TCP 只打断这一次）；换期限即生效、已过的期限在读写开始前即拒绝，这两点与 TCP 相同（2026-11-17 修复前不成立）；`Close` 立即关 socket，不做关闭握手。新指标 `player_tcp_websocket_rejected_total{reason}`。
  - **生成器**：`roost add transport websocket`（要求已有 tcp）在 `access.player.transports` 加 `websocket`；嵌入 TCP 读 `player_access.tcp.websocket.{addr,path,allowed_origins}`，独立 Gate 读 `player_access.gate.websocket.*`。命令不改配置文件，写上 `addr` 才开。
  - **部署与 doctor**：部署模板按约定的 7080 发布 `player-ws`（k8s 容器与 Service 端口、NetworkPolicy、生产 compose、docker 示例），开 WebSocket 时写 `addr: 0.0.0.0:7080`。`websocket.addr` 参与端口冲突检查；没声明 websocket 的工程写了 websocket 的键，`roost config check` 与 doctor 的 `config-schema` 报失败并给出 `roost add transport websocket`。生成工程的 `docs/ROOST_YAML.zh-CN.md`、`docs/PLAYER_ACCESS_TCP.zh-CN.md` 只在声明了 websocket 时写这一节。
  - 证据：ws 组、deploy 组。
- **account：游戏账号 token 与多个服务（方案 §4.1）**：
  - **游戏账号 token** `gt1.<过期秒>.<游戏>.<账号>.<签名>`：与 at1 / et1 同一把会话密钥、独立的域前缀，互相不能冒充。只带游戏，不带区服与角色。
  - **配置**（map 写法）：`account.games.<游戏>.token_ttl` 列出这套 account 服务的游戏（必填，至多 24h；空条目 `party: {}` 加载器看不到，所以 `token_ttl` 定为必填）；`account.services.<服务>.kind` 列出接受这套账号的服务（`game` / `lobby` / `relay`）。不写 `account.services` 时按单一 game 服务处理，行为不变。
  - **总线接口**：`IssueGameToken(ctx, accountTicket, game)`、`ValidateGameToken(ctx, token) (GameAccount{AccountID, Game, ExpiresAtUnix}, error)`、`ListServices(ctx)`；调用方用 `GameAccount.RequireGame` 核对自己的游戏。新错误码 `ErrGameInvalid`（560120）。封号对已签出的 gt1 当场生效。
  - **区服**：区服记录加 `service` 字段，没写时归唯一的 game 服务；所有 game 服务共用一个号段；`MaxServers` 256 → 1024（portal 的 `MaxEntries` 跟着）；合服只在同一个 game 服务里。
  - **portal 模块**（只对新安装的工程）：新增 `POST /portal/game-token`（请求体 `{account_ticket, game}`，答 `{ok, game, game_token, expires_at}`）；登录可选参数 `game`，答复多带一张 gt1；`/portal/servers` 可选 `service` 筛选，答复多 `services`（地址来自新配置 `portal.services`），每个服多 `service`。portal 场景 12 → 15。
  - **accountctl**（login 模块，只对新安装的工程）：`upsert-server -service <game 服务>`。记录已带服务名而这次没写 `-service` 时报错并点名。
  - 证据：account 组。
- **大厅服 lobby（新框架服务 `service/lobby`、`wiring/lobby`，方案 §4.2、§4.3）**：HTTP + JSON，无状态、可以多开。契约见 [LOBBY](docs/framework/LOBBY.md)。
  - **接口**：`POST /rooms`、`GET /rooms?game=&mode=`、`POST /rooms/{id}/join|leave|state`，返回 `{room, relay_addr, token, expires_at}`；请求带 `Authorization: Bearer gt1…`，可选 `transport`（tcp / ws）决定给哪个 relay 地址。错误名：`unauthorized`、`game_not_served`、`room_not_found`、`bad_request`、`room_full`、`wrong_password`、`not_host`、`room_started`、`no_relay`、`kicked`。
  - **鉴权**：经 account 的 `ValidateGameToken` + `RequireGame`；lobby 不持有账号密钥。只服务 `lobby.games` 里的游戏（每个游戏写 `max_members`），房间按游戏隔开。
  - **房间目录**：Redis，带 TTL（`lobby.room_ttl`），由 relay 的报告续期，按 `game/mode` 建索引；密码存哈希；只有房主能改状态；已开始的房间新人进不来。
  - **选 relay**：从 etcd 广播的实例里选房间数最少、有对应接入（tcp / ws）的。
  - **与 relay 的契约**（NATS）：收 `<subject>.events`（房间心跳、成员进出、换 host），发 `<subject>.relay.<实例>`（leave 命令），答 `<subject>.verify`（relay 的每条连接都来问）。`host_changed` 只认更大的 epoch；签出的令牌角色按当前房主填。
  - **被踢记在 lobby**（§6 第 11 条）：relay 报 `member_left{kicked}` 后，账号进房间记录的被踢名单（随记录过期），之后 join 答 403 `kicked`，验权也拒绝。
  - **开局后掉线的席位**（§6 第 12 条）：房间已开始时，连上过 relay 的成员掉线后席位一直保留，直到他主动离开（lobby leave 或 relay 的 Leave 控制帧）、被踢或房间关闭；他再 join 回到原座（不受“已开始”与人数限制，签新令牌）。没开局的房间沿用原规则（掉线且过了预留期就让出）；开局时还没连上的人仍按预留期让出。房间记录的成员多一个字段 `connected`（不兼容旧记录）。lobby 认 relay 报告 `member_left` 的原因 `left`。
  - **relay 令牌** `service/relay/token`：`rt1.<过期秒>.<实例>.<房间号>.<账号>.<host|member>.<最大人数>.<签名>`，HMAC-SHA256；lobby 签、relay 本地验签；密钥从 `token_key_env` 指的环境变量读（不足 16 字节起不来），lobby 与 relay 指向同一个变量。
  - CORS 可配置（`lobby.cors_origins`）。
  - 证据：lobby 组、seat 组。
- **转发服 relay（新框架服务 `service/relay`、`wiring/relay`，方案 §4.4、§4.6）**：只读帧头，不解析载荷。契约见 [RELAY](docs/framework/RELAY.md)。
  - **帧**：与 Gate 同一个 16 字节包头。`client/wire` 把 flags bits3..4 定为 relay 通道（01 游戏 / 10 房间 / 11 控制），relay 帧上 seq 是槽位（上行写目标、下行是发送者）。Gate 的编解码不变、仍拒绝通道位，`client/spec/packets.json` 不变；新增 `client/spec/relay-packets.json`。
  - **两种通道**：游戏通道里成员的帧只到房主，房主的帧按目标给某个成员或全体；房间通道（聊天、表情、语音）按目标直达，单独限额，可以禁言。
  - **控制帧**：成员进出通知房主，房主踢人、禁言；有座位但不在线的槽位也能踢（记被踢、删座位、报 `member_left{kicked}`，房主收到 `MemberLeft{kicked}` 作为确认）。
  - **限额**：单帧、每秒帧数、发送队列（满了只断开这一条慢连接，不阻塞别人）、空闲与令牌首帧超时、空房超时；缺省值见 RELAY §4。槽位在房间存续期间属于账号：重连拿回原槽位，新账号取下一个没用过的。
  - **换 host**：房主主动转交（`Transfer`，带交接数据）或离开（Leave 控制帧、lobby 的 leave）时立即换；房主断线（房主连接单独的空闲阈值 `host_idle_timeout` 缺省 2s，即约每 0.6s 要有一帧）进宽限期 `host_grace`（缺省 5s），期间同一账号回来仍是房主（`HostResumed`）；期满按房主声明的候选顺序（`Successors`）、兜底最小槽位选人，新房主在 `host_ready_timeout`（缺省 10s）内回 `HostReady` 才生效，超时或断开换下一个，都失败关房。迁移期间成员发给房主的游戏帧丢弃，并收到一次 `HostChanging`。没有在线成员时房主断开即关房。新控制帧 64～69、80～84（`relay-packets.json` 只追加）。
  - **快照**：只认当前房主；seq 在房间内递增（跨房主也一样）；同一房主两份之间不少于 `snapshot_min_interval`（1s）；`snapshot_max_bytes`（256 KiB）以内收下，超过但不到两倍回 `Rejected{too_big}`、连接保留，超过两倍断开；只存最新一份，换 host 时连同 seq 与年龄交给新房主。`YouAreHost` 不管来源是交接数据还是快照，都带 relay 存着的最新 seq（dd78962f）。
  - **每条连接向 lobby 验权**（§6 第 11 条）：本地验签 → 本地预检（房间不在且不是 host 令牌、关过的房间号、本地记着被踢）→ NATS request `<subject>.verify`。lobby 拒绝 `Closed{lobby_rejected}`（15）；出错、`admit_timeout`（缺省 2s）内没答、没有 lobby 订阅 `Closed{lobby_unavailable}`（16），失败即关闭，已连上的不受影响。被踢的人在同一个 relay 上再连收到 `Closed{kicked}`（本地记录在房间存续期间有效），relay 重启后由 lobby 挡住（`lobby_rejected`）。
  - **与 lobby / etcd**：经 NATS 报告房间（`<subject>.events`，带递增 `seq`、在线名单、最近一个已就绪的房主与 epoch），收 lobby 的 leave 命令；经 etcd 广播实例地址、`ws_addr` 与房间数，停机时撤销。
  - **WebSocket**：`relay.ws_listen` / `ws_path`（缺省 `/relay`）/ `ws_advertise_addr` / `ws_allowed_origins`，与 TCP 进同一批房间。空闲与令牌首帧超时改用每条连接一个计时器（WebSocket 的读期限到期会直接关掉连接，来不及发 `Closed`）。
  - **新配置键**：`relay.host_idle_timeout`、`host_grace`、`host_ready_timeout`、`snapshot_min_interval`、`snapshot_max_bytes`、`admit_timeout` 与上面四个 `ws_*`。
  - 证据：relay 组、host 组、seat 组（踢离线座位）。
- **生成器：lobby 与 relay（方案 §4.5）**：
  - **框架服务目录**：`frameworkCatalog` 加 `lobby`、`relay`，标为直接面向客户端（不在总线上应答）：业务服务不能 `uses` 它们，模块的 `runtime.framework` 不能指向它们；`-framework all` 仍是总线上的九个。`roost help services` 改为“九个 + lobby、relay”，新增 `roost help lobby`。
  - **命令**：`roost add lobby [<名字>]`、`roost add relay [<名字>]` 声明托管服务；工程没有托管 account 时一并声明。之后补上 account 的配置：`account.services`（每个 lobby、relay、玩家服务）与 `account.games`（lobby.games 里的游戏，`token_ttl: 2h`），新条目按名字排进已有条目之间。同名同种再加一次什么都不改；名字被业务服务占了时拒绝。
  - **不带 game 的工程**：`roost project new <名字> -template lobby` 只托管 account、lobby、relay。
  - **生成的配置**：端口按端口块派生（lobby 8080+N、relay 7100+N、relay WebSocket 7200+N，`ws_allowed_origins` 写 `localhost:*`）；`relay.instance` 不写，按 `<server_type>-<sid>` 取；`lobby.games` 写一个以工程名命名的游戏（`max_members: 8`）；两边的 `token_key_env` 都是 `ROOST_RELAY_TOKEN_KEY`，subject 与 registry 前缀两边相同；`make dev-run` 在变量没设时给开发密钥。`kitconfig_gen.go` 由 `configschemagen` 重新生成。
  - **部署模板**：k8s（容器与 Service 端口、NetworkPolicy）与生产 compose（`ports`）发布 lobby 的 HTTP 端口、relay 的 TCP 与 WebSocket 端口。relay 令牌密钥注入 lobby 与 relay：k8s 引用新的 Secret `<app>-relay-token`（`deploy/k8s/base/secret.relay-token.example.yaml`，只生成一次），compose 用环境变量（`env.example` 加一行），shell 的 `install.sh` 要求安装者环境里有它（不足 16 字节拒绝）并写进 release 的 `relay-token.env`。变量名取配置里 `token_key_env` 的实际值，改名后 `roost project sync` 跟着改。
  - **doctor**（只在托管了 lobby 或 relay 时出现）：`lobby-relay:account-services`（列全且 kind 对得上）、`lobby-relay:token-key-env`（全部 lobby、relay 指向同一个非空变量）、`lobby-relay:advertise-addr`（relay 生产示例不是回环地址）、`lobby-relay:account-games`（`lobby.games` 都在 `account.games` 里）。`relay.listen`、`relay.ws_listen`、`lobby.listen` 带 `listen` 标签，参与端口冲突检查（55a9fd02）。
  - 生成工程的 `docs/SERVICES.zh-CN.md` 加“大厅 lobby 与转发 relay”一节。
  - 证据：gen 组、deploy 组。
- **开房间的三份客户端 SDK（方案 §4.5、§4.6、§4.7.5）**：Go [`client/relay`](client/relay/README.md)（TCP）、C# [`Roost.Client.Relay`](client/dotnet/Roost.Client.Relay/README.md)（TCP，netstandard2.1，无第三方依赖）、TS [`client/ts`](client/ts/README.md)（`@roost/relay-client`，浏览器 WebSocket，运行时无依赖）。共同说明见 [client/README“开房间 SDK”](client/README.md#开房间-sdklobby--relay)。
  - **lobby**：建房、列房、加入、离开、改状态，错误名映射成各语言的错误类型（Go `*LobbyError` + `errors.Is`，C# `LobbyException.Code`，TS `LobbyError.code`，含 `kicked`）。
  - **relay**：首帧令牌、游戏 / 房间通道、成员上下线、踢人禁言；三份对 `client/spec/relay-packets.json` 逐字节一致。心跳成员每 10s、房主与候选每 600ms，Pong 测 RTT。自动重连缺省关闭；打开后断线先经 lobby join 拿新令牌再连 relay，遇 `lobby_rejected` / `kicked` 停，遇 `lobby_unavailable` 退避再试。
  - **换 host**：强类型回调 `OnYouAreHost` / `OnYouAreMember` / `OnHostChanging` / `OnHostChanged` / `OnHostResumed` / `OnRejected`（TS 为小写开头）；房主 `Transfer`、`SetSuccessors`、`Snapshot`，新房主 `HostReady`（可选自动回）；SDK 记当前角色（槽位、房主 / 候选、房主槽位、epoch）。快照 seq 取 `max(本地, YouAreHost 的 seq, epoch<<32) + 1`；设了状态回调时当房主每 3s 推一次、最小间隔 1s。快照与交接数据缺省用原始 deflate 压缩（Go `compress/flate`、C# `DeflateStream`、浏览器 `CompressionStream('deflate-raw')`，三方互通），可以换实现，**同一房间的客户端必须用同一种**；解压上限 16 MiB。`Leave` 先在 relay 上发 Leave，再经 lobby 离开。收帧上限放大到装得下 `YouAreHost`。
  - **Web 端房主辅助**（TS）：规则写成纯 TS 模块 `HostRules`，`WebHost` 接到 `RelayClient` 上；`serveRules` / `WorkerRunner` 在 Worker 里跑规则循环（不用 Worker 时 `LocalRunner`）；`FixedStepLoop` 按经过时间补帧、有上限；页面隐藏满 `hiddenHandoffMs`（缺省 5s，手机推荐 0）把房主转交给候选里第一个在线成员；`HostSessionStore` 把快照存进 `sessionStorage`，刷新后宽限期内回来仍是房主并恢复状态。最小演示页在 `client/ts/demo`（带“模拟隐藏 / 模拟回到前台”调试按钮）。`WebHost` 走 `RelayClient` 的内部监听（不导出的 Symbol，在业务回调之前调用），业务在同一个 client 上注册 `onXxx` 不会顶掉它；`WebHost.handOff(target?)` 可指定转交目标（f2532dba：修前浏览器演练里主动转交后新房主的规则不跑、快照不推不存）。
  - **测试对端**：`client/relay/peer_test.go` 在测试进程里起真实的 `service/relay` 与 `service/lobby`（Redis 房间目录），C# 与 TS 的用例把它当对端进程；`POST <lobby_url>/harness/admission {"mode":"ok|reject|down"}` 注入验权故障。
  - 证据：sdk 组、sdkhost 组、web 组、浏览器演练（内置浏览器面板通过，切到后台用模拟按钮；Safari、Firefox、手机浏览器与 Unity Editor / IL2CPP 没测）。
- **配置表导出给客户端（维护者 2026-11-17）**：服务端工程是配置的唯一源头，一次 `roost generate` 同时产出服务端的 JSON 与 Go 绑定、客户端的 JSON 与 C# 读取代码。说明见 [CODEGEN_REFERENCE §2.2](codegen/docs/CODEGEN_REFERENCE.zh-CN.md#22-配置表导出给客户端client_exportconfig) 与 §9.2。
  - **按端分组**：`//roost:table` / `//roost:object` 标记加 `side=c|s`（整张表只给一端），字段 tag 加 `side:"c"|"s"`，不写表示两端都要。服务端的 `configs/data`、`_manifest.json`、Go 绑定只含服务端投影：`side=c` 的表不登记，只给客户端的字段不进 JSON；**只给客户端的字段在服务端的 schema 结构体里仍在，值是零值**。生成时打印 `tablegen: server side omitted N tables / M fields (client only)`。主键不能带 side、`ref` 必须指向同一端的表、一端的字段全被排除时报错，两端每次生成都核对。
  - **竖排键值表 `layout=kv`**：`//roost:object` 的选项。CSV 三列 `key,value,note`，一行一个字段，生成的 JSON 与普通 object 相同，`note` 写进生成代码的注释；未知 / 重复 key、必填缺行报文件、行与 key。`roost generate` 的 config-go 步骤为此带 `-csv configs/table`。
  - **index**：字段 tag `index:"true"` 或 `index:"<名字>"`，服务端生成非唯一的 `<Type>By<Index>(v) []<Type>Cfg`，客户端生成 `By<Index>(value)`。只支持内建 string / 整数 / bool 字段。
  - **`#` 注释行**：CSV 里 `#` 开头的行在生成步骤与运行时 `Convert<Type>CSV` 里都忽略。**不兼容**：已有工程重新生成后 `configs/generated/gen_table_config.go` 每张横排表多一行 `reader.Comment = '#'`，升级需重新生成并提交；横排表转换报错的 `row=` 是去掉注释行后的记录序号（kv 表报文件行号）。
  - **`client_export.config`**：`roost.yaml` 里 `dir`（缺省 `shared/config`，不能放在 `configs/`、`game/` 等服务端源码目录下，不能与协议导出目录相同或互相包含）、`tables`（可选，缺省全部带客户端字段的表；被导出表 `ref` 到的表也必须导出）、`csharp.namespace`（缺省 `Roost.Config`）。要 config feature，不要 protoc。**只要配置、不要协议时写 `client_export.protocol: false`**（d2db29a8）；不写（或写 `true`）协议照常导出，已有工程加上 `config` 不会让协议导出停下。`protocol: false` 与 `dir` / `languages` / `csharp` 同时出现，或没有 `config`，读 `roost.yaml` 时报错。
  - **导出目录**：`data/<表>.json`（只含客户端字段，普通表 `{"rows":[...]}`，object / kv 单个对象）、`csharp/ConfigTables.cs`（入口）、`csharp/ConfigJson.cs`（运行部分）、每张表一个 `csharp/ConfigTables.<类型>.cs`、`manifest.json`（`kind: roost-config-export`，core / 生成器版本，数据版本，每张表的 schema / 数据哈希与行数，每个导出文件的哈希）。只给服务端的字段与表不出现在导出目录里。同样的输入逐字节相同。
  - **C# 读取**：netstandard2.1 纯 C#，自带 JSON 解析器，不用 `JsonUtility`、UnityEngine 与反射（IL2CPP 裁剪安全）。`ConfigTables.Load(Func<string,string> readText)` 返回一个实例，没有静态可变状态；加载时先核对每个数据文件的哈希（CRLF 统一成 LF），再查 `required` / `unique` / `min` / `enum` / `ref`，违反时抛 `ConfigLoadException`，写明表、行、主键与字段。支持内建标量、指向标量的指针、切片与 `map[string]T`；带 parser 的字段在客户端是 CSV 原文字符串；具名类型、结构体、`time.Duration` 生成时报错，提示改成 parser 或 `side:"s"`。
  - **数据版本号**：导出的全部表按表名排序，`表名 + 数据哈希` 合起来取 sha256，显示前 12 位。记在 `manifest.json` 的 `data_version` 与 C# 常量 `ConfigTables.DataVersion`；`roost generate`、doctor、`client sync` 都打印。**只记录、可查看，登录时不核对**，SDK 不比较。
  - **C# 运行用例**：`TestClientConfigCSharpRuntime` 有 dotnet 就跑，没有就 Skip；设 `ROOST_REQUIRE_DOTNET=1` 时没有 dotnet 就失败（d2db29a8）。
  - **检查**：`roost generate --check` 覆盖导出目录；doctor 新增 `config-export:fresh`（不重新生成，核对导出文件哈希、每张表的 schema / 数据哈希与数据版本；只改只给服务端的列不算过期）。
  - **`roost client sync`**：新增 `--config-code-to <目录>` / `--config-data-to <目录>`（必须一起给，可以与 `--to` 一起用，`--to` 改为可选）。`csharp/` 进代码目录、`data/` 进数据目录，服务端清单另存为代码目录的 `config-manifest.json`；报告数据版本旧 → 新、表增删、字段增删与改类型、行数变化。规则与协议同步相同：先核对哈希，上次写过、这次没有的删掉，不是上次同步写的同名文件拒绝覆盖，不生成 `.meta`。
  - 没声明 `client_export.config` 的工程，除上面的 `#` 注释行外生成结果不变。
  - 证据：tablegen 组、导出组。
- **roost-genre compose**（2026-11-17）：新增第 1B 步“开房间联机（lobby + relay，房主做 host）”（什么时候用、`-template lobby` / `roost add lobby|relay`、玩法逻辑必须跑在客户端、房间通道与游戏通道、换 host 与快照里放什么、Web 端用 `WebHost`、SDK 怎么选）与第 4F 步“配置表”（数值默认写进 `configs/table`、需求拆分时列出两端共用的表与只给服务端的字段写进 DEMO 边界表、已有工程的迁移步骤）；第 0C 步把“小人数房主做主机”指向 1B；第 1A 步与第 7 步的玩家接入改为 TCP 与 WebSocket；portal 一行改成四个端点。

## [v1.53.0] - 2026-11-17

- **`roost module verify` 两项行为修正**（维护者 2026-11-17，R9 §9.5；只对新安装的模块）：
  - **模块场景先装工程的配置表**：`roost module add` 会在每个放了模块测试文件（包括联动测试文件）的包里写一份公共夹具 `roost_config_data_test.go`。
    - 夹具的 `init` 按 game 进程正式启动的方式装载工程的 `configs/data`。
    - 包里已有这个文件就不动；写出后归工程所有。
    - 修复前，工程在 `EnterFirst` 监听里发道具表里的 bag 道具时，enter 的 29 条场景有 13 条答 `bag_item_invalid`。
    - 卡牌、放置夹具里的绕法已删掉。
  - **只统计模块自带文件里的用例**：
    - 用例名从 `roost.yaml` 记下的模块文件里读出（联动读 `with.<b>`），与清单的 `run` 取交集，拼成精确的 `-run`。
    - 工程里同前缀的测试不再被运行或计数。
    - 回合 PvP 去掉了构建标签 `turnreal`。
  - 各模块条数不变。
  - 已有工程不会补写夹具，要手抄一份。
- **roost-genre compose**（2026-11-17）：
  - **Unity 接入**（第 5A 步第 7 项）改为缺省走托管路线（`GameClient` + `RoostClientDriver`）；只有需要原生网络内核，或要与 C++ 客户端行为一致时，才走原生路线。
  - **协议代码**改为从 `client_export` 导出目录取，客户端用 `roost client sync` 同步，不再手跑 protoc。
  - **新工程**（第 2 步）：客户端是 Unity 或其他 C# 工程时，在 `roost.yaml` 里声明 `client_export`。
  - **验收**（第 5 步）：加查 `client-export:fresh`。
  - **改需求**（第 2A 步）：新增第 7 步，协议或同步字段变了，在 HISTORY 里写“客户端要重新同步”，并列出变化的消息号与错误码。
  - **DEMO 第 6、7 节**：写明导出目录与 manifest 哈希。
  - **第 1 步**：说明 13 类玩法夹具本身就是模块组合样板。
- **13 类玩法改成模块组合（R9，维护者 D21 A；Q1～Q8 按推荐；只影响仓库的玩法脚本与夹具）**：每类玩法改为“装模块 + 只写模块没覆盖的部分”。场景名与条数不变，只有 SLG 多了一条回归（7 → 8）；REAL 全绿。各类“旧断言 → 新断言”写在各自手册。
  - **各类装的模块**：

    | 玩法 | 模块 | 说明 |
    | --- | --- | --- |
    | 塔防 | `room wallet enter` | |
    | 回合 PvP | `turn wallet` | GameRoom 并入 room 的 Room，期限改用 turn 的 `TurnDeadline`，纵切与 `-recipe turn-pvp` 同一模型，每次命中 1 金币 |
    | 合作 Roguelike | `room wallet` | |
    | 社交经营 | `friends wallet` | 不再有房间，访客资格是主人的好友名单 |
    | 放置 | `enter wallet bag checkin` | 宝石是 bag 道具，每日奖励走 checkin |
    | 合成 | `enter wallet stamina` | 体力跟 stamina 的缺省规则 |
    | 卡牌 | `enter wallet bag stamina gacha task` | 抽卡调 `Gacha().Draw`，改扣金币；首胜是 task 任务 |
    | 撤离 | `room wallet bag enter` | 药剂按件入包 |
    | 自走棋 | `room wallet enter` | |
    | 派对 | `wallet enter` | PartyRoom 留手写 |
    | MMORPG | `wallet bag task` | 队伍 / 场景 / 怪物 / 战斗 / 副本留手写 |
    | SLG | `wallet` | |
    | MOBA | `wallet` | |

  - **房间类玩法（塔防、回合 PvP、合作、撤离、自走棋）**：
    - 玩法状态追加在 `RoomDao` 末尾，带玩法前缀；名单准入是 `RoomJoining` 监听。
    - 新命令先过 `Room().Authorize`。
    - 重启后要先 `RoomReconnect` 接管席位；旧代际的命令被拒，改按当前代际查回执。
    - 公共 PB 加 `Epoch`；`RoomID` 改为唯一号，由接入层换成 Entity ID。
    - 合作的 `cmd/robot` 新增必填参数 `-epoch` / `-peer-epoch`。
    - 删除 `loadtest.Smoke`。
  - **SLG 原服奖励**：保留 Player 上的永久到账回执 `SLGReceipts`，入账用 `Wallet().Add`。维护者收尾时定的，没有用 wallet 的 `Apply`：它的去重窗口只有 128 次，窗口外重投会重复发。新增回归 `TestSLGAllianceRewardOnceBeyondWalletWindow`。
  - **脚本**：
    - 新增 `scripts/testdata/genre-common/modules.sh`：装模块，并核对 `module verify` 的条数等于 `module.yaml` 的 `verify.pass`、0 skip。各玩法脚本都加跑它。
    - `test-genres-generated.py` 在自定义 module 名下再核对一次 `module verify`。
  - **修复**：
    - `scripts/pretag.sh` 清 REAL 开关时漏了 `ROOST_TURN_PVP_REAL`、`ROOST_COOP_ROGUELIKE_REAL`、`ROOST_SOCIAL_SIM_REAL`。外层 shell 带着这几个变量跑 pretag，会去连真实存储。
    - `slg.md` §3.1 的 perl 替换会写出两个 `dbscope`，生成器报错。
    - 派对房间的 REAL 用例漏删 `dbscope=sid` 的 `<库>_0`。
- **前后端公共协议目录 `client_export`（维护者 2026-11-17；不默认开启）**：`roost.yaml` 新增可选的 `client_export`（`dir` 缺省 `shared/protocol`、`languages: [csharp]`、可选 `csharp.namespace` / `csharp.protoc`）。声明后 `roost generate` 在全部生成器之后整份写出导出目录：`proto/protocol.proto`、`proto/dao_sync.proto` 的副本，protoc 生成的 `csharp/Protocol.cs` / `DaoSync.cs`，Go 生成的 `csharp/DaoSyncApply.cs`、`MessageIds.cs`（与 `-csharp` 同一个生成函数）、`ErrorCodes.cs`（新增：`errcode.Define` 的 PascalCase 常量与按码查名字 / 说明），以及 `manifest.json`（core / 生成器 / protoc / Google.Protobuf 版本，`protocol/def` 与同步字段的哈希，每个导出文件的哈希，消息号与错误码清单）；同样的输入输出逐字节相同。导出 C# 时要求 protoc 与 C# SDK 锁定的 Google.Protobuf 同版本（3.31.1 对应 protoc 31.1，版本由 csproj 推出、测试核对两处一致），按 `client_export.csharp.protoc`、`ROOST_PROTOC`、PATH 的顺序查找，版本不对或找不到时在运行任何生成器之前报错并写明需要的版本；生成器不下载 protoc。命名空间缺省 `Roost.Protocol` / `Roost.Dao.Sync` / `Roost.Generated`（消息号与错误码），配了 namespace 时协议、消息号、错误码在 `<namespace>`、DAO 同步在 `<namespace>.DaoSync`。`roost generate --check` 覆盖导出目录；`roost project doctor` 新增 `client-export:fresh`（不跑 protoc，核对文件哈希、`protocol/def` 与同步字段的哈希和错误码）。新命令 `roost client sync --from <服务端工程> --to <客户端目录> [--dry-run]`：核对服务端导出目录后把 `csharp/` 拷进客户端目录并另存 manifest，报告新增、变化、删除的消息号与错误码，不生成 Unity `.meta`。Unity 缺省接入改为托管路线（`GameClient` + `RoostClientDriver`，直接编译导出的 `csharp/`），原生 `RoostNativeDriver` 为可选路线（`client/README.md`、`client/unity/README.md`）。没有声明 `client_export` 的工程生成结果不变。说明见 `codegen/docs/CODEGEN_REFERENCE.zh-CN.md` §2.1。
- **地形 DAO 按地图归属选库，换服时建筑与全服邮件的归属（维护者 2026-11-14 D11 = Q17 A + N3 A，R3；只对新生成的工程）**：生成器的 `//roost:dao` 新增 `dbscope=boot`——库范围由进程起服时选，缺省按服分库，起服装配在本进程第一次读写之前调用生成的 `db.Set<Dao>DbScope(dataengine.DatabaseGlobal)` 改成共用；`DbScope()` 与提交记录的文档键都读它，DataEngine 不变。game-demo 的地形块（`terrain_chunks`）、建筑（`buildings`）、玩家编辑账本（`terrain_editors`）改为 `dbscope=boot`，`terrainmap.Open` 按新增的 `Region.Shared` 选：普通场景的图归本服（`<库>_<sid>`，与 terrain 模块的 `terrain_chunk` / `terrain_building` 一致），分区场景跨服共享的图各服共用（不变）。**行为变化**：普通场景里两个服各开同一张图互不相干（修前写同一份块文档，真实 Mongo 上投影版本冲突致命）；玩家换服只交出 Player，地形账本与建筑留在原服的库里（原来账本随玩家交出，`playerEvictor.playerScoped` 删除），新服的账本与建筑上限按那张图算。mailbox 新增联动 `with/rehome`（`game/controllers/mailbox_rehome.go`）：离开钩子按记着的画像（旧服范围）合并一次全服邮件，到新服由 `with/enter` 按新范围拉，合并不成中止换服；mailbox 的联动场景 +2（`mailbox+rehome` 2 条），`codegen/internal/roost/module_gm_test.go` 与 `scripts/test-modules-generated.sh` 的计数随之改。升级：未上线、不迁移；普通场景的旧地形文档在共享库里，新进程读不到，清空 `terrain_chunks` / `buildings` / `terrain_editors` 或重新生成。合服时普通场景的同一张图按 sidmerge 规则报冲突。
- **room 补公开的身份围栏 `Room().Authorize`（R9 §9.5，维护者 Q1 B；只对新安装的 room / turn）**：同一 Room 上的玩法命令要一并核对“代际 + 连接 + 在线”，原来 turn 组件私有的 `authorize` 与塔防夹具的 `towerMember` 各写一份，批 1 的撤离、自走棋、合作、回合 PvP 也都要。room 组件（与 `view.Room`）新增 `Authorize(playerID, epoch, connection) (*db.RoomSeat, error)`：先 `Member`（房间未开 / 已关、不在座照原样报 `room_unopened` / `room_closed` / `room_not_member`），再要求连接是席位认下的那条且现在在线，否则 `room_stale_epoch`；只读。没有新增错误码。turn 的 `Start` / `End` / `CheckEnd` / `View` 改调它，删掉私有 `authorize`，行为不变。塔防夹具的 `towerMember` 分两支：新命令经 `Authorize`；已有回执的重放与查回执不要求在线（重启后全员断线时原连接、原代际的重试仍得原回执），仍是 `Member` + 连接核对。room 场景 33 → 34（`TestRoomAuthorizeChecksGenerationConnectionAndPresence`），turn 25 不变；`module.yaml`、room / 模块总表 README、`codegen/internal/roost/module_{entity,timer,matchroom,matchmaking}_test.go`、`scripts/test-modules-generated.sh`、塔防手册与 genre 塔防参考的计数随之改。已有工程：重新安装 room / turn，或手工把 `game/components/room/room.go`、`game/view/component_room.go`、`game/components/turn/turn.go` 换成新版。
- **game-demo 自有组件改为组件包写法（维护者 2026-11-17；只对新生成的 game-demo）**：demo 自己的十个组件——Player 的 Map（`mapview`）、DungeonLedger，Monster 的 MonsterBody、MonsterActor，World 的 Stats、ActivityPhase，TerrainChunk 的 TerrainSurface，TerrainEditor 的 TerrainLedger，TerrainCellEditor 的 TerrainCellLedger，Building 的 BuildingSite——与模块一样挂载：类型号常量、`//roost:component` 与 `entity.RegisterComponentFactory` 在 `game/components/<包>/`，实体字段写 `<x> *<包>.Component \`comp:"<包>.CompType<X>"\``，访问器 `<X>()` 与 `game/view` 的实体接口由生成器写。类型号不变（2004、2103、2100、2101、2002、2102、2011、2012、2014、2013；存档与同步数据不带类型号）。`game/entities/*/` 下的十个 `<x>_component.go`（别名 `XComponent`、实体包里的 `I<X>Entity`、领奖事务的 `IDungeonClaimEntity`）删除；handler 改收 `view.I<X>Entity`（领奖收 `view.PlayerEntity`），调用由 `target.<X>Comp()` 改为 `target.<X>()`；`game/terrainmap` 同样收 view 接口，要组件包自己的类型时经新增的 `terrainsurface.Of` / `buildingsite.Of` 取回；框架要的 `MapBasic` / `MoveComponent` 留在实体包的 `player/map.go`、`monster/actor.go`。组件名随 view 的 Holder：Monster 上的 `BodyComp()` / `ActorComp()` 变成 `MonsterBodyComp()` / `MonsterActorComp()`，地形与建筑的 `SurfaceComp()` / `LedgerComp()` / `SiteComp()` 变成 `TerrainSurfaceComp()` / `TerrainLedgerComp()` / `TerrainCellLedgerComp()` / `BuildingSiteComp()`。生成步骤不再对这些组件跑 `roost add component` 与 `roost add handler --component`（生成的 game-demo 里随之没有了空的 `game/view/component_body.go` / `component_actor.go` 与 `view.IBodyEntity` / `IActorEntity`）。只结构迁移，不新增事件、行为不变；World 的定时器组件（`timer_component.go`，2006）是实体定时器宿主，按规则留在实体包。这些组件上现在可以写 `//roost:listen`。守卫 `TestDemoEntityPackagesHoldOnlyComponentWiring` 加了检查（实体包里除定时器外没有 `//roost:component`、组件别名与组件窄接口，十个组件包各一个类型号与一次工厂登记，步骤里没有 `add component`）。
- **自定义 Gate / 玩家服务名能握手了（修复 RV-20261116-02，P2，v1.51.0 起）**：`roost add gate edge` 或玩家服务不叫 game 时，Gate 按协议角色 gate / game 查单实例锁，查不到实际持锁实例，每次握手 `ErrBindingStale`、客户端 EOF。`wiring/gate.Options` 新增 `GateService` / `GameService`（缺省 gate / game，现有接线行为不变）：身份核对、发现登记与 Gate 查玩家服务候选都用实际服务名，NATS 主题里的角色不变，incarnation 照常核对；本端单实例锁键与接线的服务名不符时 `Provide` 直接拒绝启动。生成器在 Gate 的 `NewGateMod` 与玩家服务的 `gateIngressOptions` 里写入实际名字（已生成的工程 `roost project sync` 即可）。`scripts/test-gate-generated.sh` 增加 `edge` 一遍，`gate-drill.sh` 支持 `DRILL_GATE_NAME` / `DRILL_PLAYER_SERVICE`。证据。
- **room 连接登记随提交、按代际更新（修复 RV-20261116-01，P2，v1.49.0 起）**：断线订阅的连接登记原来由控制器在收到 Join / Reconnect 成功回包后 `Track`、Leave / Close 后 `Forget` / `ForgetRoom`；`Track` 没有代际比较且先删同玩家别的连接，`Forget` 无条件撤同玩家全部登记。于是旧 Join 回包迟到会覆盖新 Reconnect 的登记、旧 Leave 回包迟到会撤掉同玩家新 Join 的登记、同步等待被取消（`ErrNestCanceled`）而事务照样提交时根本不登记——三种情况下连接关了席位一直在线（补扫只扫已登记的连接）。现在 room 的 Join / Reconnect / Leave / Close handler 在组件成功后调 `TrackCommitted` / `ForgetCommitted` / `ForgetRoomCommitted`，经 `nest.AfterCommit` 在提交后更新本进程正在运行的 `Presence`（manager 的 `Start` 设、`Close` 撤），控制器不再碰登记；登记每个（房间, 玩家）一条、按席位代际单调，Leave 只撤它离开的那一代及更旧的，撤掉的留墓碑、关房留标记挡乱序迟到的旧登记（1 分钟后补扫时清）。`Presence.Forget` 多一个 `epoch` 参数（不兼容，只影响直接调它的代码）。room 场景 29 → 33（三条真实 Nest 回归 + 一条乱序单测），模块门禁（`codegen/internal/roost/module_{entity,timer,matchroom,matchmaking}_test.go`）与 `scripts/test-modules-generated.sh` 的计数随之改。已有工程：重新安装 room，或手工把 `game/handler/room_{join,reconnect,leave,close}.go`、`game/modules/room/room_presence.go`、`game/controllers/room.go`、`game/managers/room_presence.go` 换成新版。
- **生成物要求的最低 core 提到 v1.52.0**（2026-11-17）：生成的 bootstrap 用 `kitetcd.SingletonStore`、生成的 `<实体>_event_gen.go` 用 `entity.RegisterEventListener` / `SetEventDispatch`，都要 v1.52.0；framework-compat 的 minimum 一栏随之改为 v1.52.0。

## [v1.52.0] - 2026-11-17

- **单实例锁改存 etcd，与服务发现共用一个集群（维护者 2026-11-16，做法 A；不兼容，重新生成即可）**：新增 `wiring/etcd.SingletonStore`（`app.SingletonOpener`）：锁键 `<singleton.key_prefix>:<server_type>:<sid>` 挂在持有者申请的 `ttl` 秒租约上，续锁 = KeepAlive + 核对键值与租约，业务时间高水位不挂租约；从同一份配置的 `etcd.*` 自建两个独立客户端（锁操作 / Live 读），必须显式写 `etcd.endpoints` 或 `etcd.endpoints_env`，`singleton.ttl` 必须是整秒。**删除** `wiring/redis.SingletonStore`（Redis 版）及其测试；`framework/app` 的接口与锁语义不变。生成器：bootstrap 改写 `a.Singleton(kitetcd.SingletonStore)`，工程里有 etcd 或 dataengine 时安装；生成的 `singleton.key_prefix` 改为 `/<project>/singleton`；开锁的服务没有 etcd Mod 时只补 `etcd:` 配置段（开发 compose 随之带 etcd，不再为锁带 redis）；配置声明检查里开锁服务要求的连接组由 redis 改为 etcd。doctor 新增 `singleton:etcd-consistent`：所有开锁（或为业务时间高水位打开同一存储）的服务 `etcd.endpoints` 与 `singleton.key_prefix` 必须一致。`physicsroom-local`、演练用 drillgate、game-demo 的 `sidmove singleton`（改为 `-etcd`）随之改。**行为变化**：etcd 连续不可用超过续期窗口时，所有开锁进程 fail-stop（之前是 Redis 不可用时）；生产要求 etcd 三节点或更多。**升级**：线上未部署，不迁移旧锁键；已有生成工程按新版重新生成，或手改：bootstrap 的 `kitredis.SingletonStore` 换成 `kitetcd.SingletonStore`（import `github.com/tjbdwanghaibo/roost-core/wiring/etcd`），开锁服务的配置补 `etcd.endpoints`、`singleton.key_prefix` 改为 `/<project>/singleton`，先停全部旧进程再起新进程（新旧进程的锁不在同一个存储里，互相看不见）。真实进程演练脚本 `scripts/testdata/singleton-etcd-drill/singleton-etcd-drill.sh`。
- **生成的 `singleton.startup_wait` 由 30s 改为 35s（维护者 2026-11-16）**：etcd 换 leader 时把全部租约续满一次，旧持有者真死时新进程最坏要等 2 × ttl 再多约 1s。部署侧启动等待随之加大：k8s `startupProbe` 65s（33 次探测，阈值改为向上取整），shell `HEALTH_ATTEMPTS` 与 compose `start_period` 95（之前 90）；game-demo 赠礼退款预算的说明改为 35s + 15s + 45s = 95s（`max_attempts: 15` 约 98s 起，仍覆盖）。App 的启动检查（startup_wait ≥ ttl + 2 × renew_interval）不变。已有工程不改也能运行，只是没有这 5s 余量。
- **生成物要求的最低 core 提到 v1.51.0**（2026-11-16）：`roost add gate` 生成的 Gate 与 Game Ingress 接线要 v1.51.0；framework-compat 的 minimum 一栏随之改为 v1.51.0。
- **整理轮总述（维护者 2026-11-16，分支 `feat/round-20261116`；不兼容，只对新生成的工程）**：本轮除上面的单实例锁外，还有三项生成工程布局与写法的改动——`game/controllers` 合成一个包、组件类型号挪进组件包并由 view 窄接口相连、组件钩子改成实体事件。线上未部署，**不做旧工程兼容**：新生成的工程直接可用；已有工程按本段末尾“旧工程手动迁移”逐项改，或用新版重新生成后把业务文件搬回。
- **`game/controllers` 是一个包（不兼容）**：不再按分组建子目录。生成器所有的 `game/controllers/controller.go` 每次覆盖，包含 `Controller`、`FromRegistry`、`NestClient()`、`Registry()`、推送辅助 `PlayerTCPCapability` / `PlayerPusher` / `LookupPlayerTransport` / `PushToPlayer`、按模块名懒建状态的 `moduleState`、启动期依赖检查 `requireAtStart` / `Controller.CheckAtStart`。每个分组（模块）一个 `<分组>.go`，联动 `<模块>_<对方>.go`，测试同名加 `_test`（另认 `<模块>_integration_test.go`）；协议生成器把缺少的 `Handle*` 存根**追加**到 `<分组>.go` 末尾（只追加、不改已有内容），`roost add endpoint` 同一规则，自动转交仍在 `<协议>_endpoint_gen.go`。协议登记只构造一次 `controllers.FromRegistry`，各分组 `Register<分组>PlayerProtocolsWith` 收同一个 Controller。**模块启动检查的执行点**：原来十个模块（alliance、cdkey、chat、leaderboard、mailbox、purchase、team、rehome、monster、naming）在各自 `FromRegistry` 里做的依赖检查改为在 `init` 里 `requireAtStart` 登记，由生成的 `RegisterPlayerProtocols` 紧跟 `FromRegistry` 之后执行 `CheckAtStart`（按模块名排序、`errors.Join` 汇总），缺依赖时进程照旧起不来（执行点与合包前相同，不放进 `FromRegistry` 本身，模块测试可以用部分 Registry 构造 Controller）。模块的包级名字一律带模块前缀（`chatToPush`、`sceneRefusal` 等），导出的推送入口改名 `ServertimePushNow` / `RulesPushNow`，rehome 的入口变成 `Controller.RehomeMove` 与 `RehomeDriverFromRegistry`，purchase 的补领为 `Controller.PurchaseCollect`。安装器拒绝 controllers 下的子目录与别的文件名。
- **`game/event` 是第七个固定层（新增）**：与 components、controllers、entities、handler、managers、view 并列，放实体事件定义；模块只能放 `game/event/<模块>.go`（联动文件不能放），且只 import 标准库与 `<module>/db`，安装器检查。
- **组件包写法与 `component_package`（不兼容）**：模块组件的 `//roost:component type=N`、`CompType<X>` 常量与 `entity.RegisterComponentFactory` 挪进组件包 `game/components/<包>/`；实体字段写 `<x> *<包>.Component \`comp:"<包>.CompType<X>"\``（`comp` 标签可带包名，`<X>Comp()` 返回字段的具体类型）。模块清单新增 `component_package: game/components/<包>`，安装器按这种写法挂字段；挂 `requires` 里别的模块的组件包时不分配新号，**同一个组件只用一个类型号**（activity 挂在 Player、ActivityWorld、Alliance 上由 3 个号改为 1 个；类型号不进存档与同步数据，实体内组件按类型号升序初始化，顺序可能变）。activity 整包由 `game/modules/activity` 挪到 `game/components/activity`。约 30 个 `game/entities/*/<x>_component.go`（类型号、别名 `XComponent`、实体包里的 `I<X>Entity`、工厂登记）删除。`roost add component` 仍把组件写在实体包里（同时写 view 文件）。
- **view 窄接口与宿主方法（不兼容）**：`game/view` 的 `<X>Holder` 里，方法名等于 `X`、返回 view 类型的是访问器，其余是组件要实体提供的**宿主方法**（`BagState()`、`WalletState()` / `WalletLedger()`、`ActivityScope()`……）。`roost generate` 新写 `game/view/holder_entities_gen.go`：每个 Holder 一个 `view.I<X>Entity{ entity.IThreadSafeEntity; <X>Holder }`，Nest handler 与 endpoint 收它（不再收实体包的 `player.I<X>Entity`，调用由 `target.<X>Comp().M()` 改为 `target.<X>().M()`）；只交出 DAO 字段的宿主方法由生成器写进 `<实体>_gen_wire.go`，其余手写在 `game/entities/<实体>/<模块>.go`；接线末尾的 `var _ view.<E>Entity = (*E)(nil)` 让漏实现在编译期报出。取回具体组件用组件包的 `Of(holder)`（`activity.Of`、`combat.Of`、`matchmaking.Of`）。naming 原来在 handler 里对目标做 `target.(interface{...})` 的运行时断言，改为拦截事件 `ProfileRenaming`。
- **handler 归属按 view 类型解析；`//roost:nest` 与 `//roost:endpoint` 认 `target=`**：`view.<E>Entity` 归实体 E 的服务；`view.I<X>Entity` 按挂这个组件的全部实体解析，都在一个服务就用它，不同服务时生成失败、要求 `//roost:nest target=<实体>`。endpoint 同理：`//roost:endpoint nest=<H> target=<实体>`（`roost add endpoint --target`，生成工程 Makefile 的 `new-endpoint` 接 `TARGET=`）；handler 自己的 `target=` 对得上实体时 endpoint 沿用，两处写成不同实体时报错。
- **组件钩子改为实体事件（不兼容）**：core `entity.IThreadSafeEntity` 新增 `Publish(ev any) error`（`EntityBase` 实现），新增 `entity.RegisterEventListener` / `SetEventDispatch` / `DispatchEvent` / `SetEventLimits`、`*entity.EventError` 与 `ErrEventNotGuarded` / `ErrEventDispatchMissing` / `ErrEventLimit`。监听写成实体或组件方法上的 `//roost:listen [priority=N]`（签名：一个 `game/event` 结构体值参数、返回 `error`），生成器为每个有监听的实体写 `<实体>_event_gen.go`，按 priority 降序、实体先、组件类型号、方法名登记；同一实体、同一笔事务、立即深度优先执行，第一个错误即停并整笔回滚；嵌套 8 层、同一事件在栈上 3 次、一次最外层发布 256 次三道上限；memory 快路径与 `rollback=none` 里可以发布，错误外传但修改不撤销。组件包里带监听的组件被按旧写法（实体包别名）挂载时生成失败。**替换的钩子**（删掉 profile、wallet、shop、stamina、checkin、dungeon、equipment、rehome 的 `hooks.go`，attribute 的 `changed.go`，room 的 `join_checks.go`，enter 的 `enter_hooks.go` 与 team、matchmaking、scene 的登记表）：`OnProfileLevelUp` → `event.ProfileLevelUp`、`OnFirstEnter` → `event.EnterFirst`、`OnCreate` → `event.EnterCreate`、`OnWalletSpent`（含可选的宿主回调；现在任何宿主扣款都发布）→ `event.WalletSpent`、`OnShopBought` / `OnStaminaSpent` / `OnCheckinClaimed` / `OnDungeonClaimed` / `OnEquipmentChanged` / `OnAttributeChanged` → 同名事件、`OnRehomeApplying` / `OnRehomeArrived` → `event.RehomeApplying` / `RehomeArrived`、`OnTeamJoining` / `OnTeamChanged` → `event.TeamJoining` / `TeamChanged`、room 的入房检查 → `event.RoomJoining`（发布在 Room 上）、`OnMatchmakingStarting` → `event.MatchmakingStarting`、scene 的 `OnRegion` / `OnSceneInteract` → `event.SceneRegion` / `SceneInteract`，新增拦截事件 `event.ProfileRenaming`。拦截类事件的监听只读。**保留原登记方式**（在事务或实体锁之外，或是扩展提供方）：`game/modules/login` 的 `OnEntering` / `OnEntered` / `OnCreating` / `OnCreatePrepare`，rehome 的 `OnApplying` / `OnLeaving` / `OnArrived`，leaderboard 的 `OnSubmitted`，login 的 `OnSessionActive`，`OnActor` / `OnActorSyncFields` / `OnSceneFields` / `OnCompileEnvironment` / `OnAttributeGear` / `OnLocalChannel`。监听的 priority 按原来“按登记名字母序”换算，执行顺序不变；各模块场景数不变，profile 新增“升级事件的监听出错则经验与等级一起回滚”（20 → 21），enter 的 3 条登记表单元场景换成 3 条真实 Nest 场景（仍 29）。doctor 的 `event:*` 检查未实施。契约见 `docs/framework/guide/02-nest-entity.md` §3A。
- **删除 `roost add module`（不兼容）**：分组文件由协议存根（`roost add protocol --handler`）和 `roost add endpoint` 按需新建，单独建空分组文件没有用处，又容易与装业务模块的 `roost module add` 混淆；CLI、帮助、生成工程 Makefile 的 `new-module` 一并删除，输入它时报错并指向这两条路。
- **模块的泛化导出方法加前缀（不兼容）**：dungeon 的 `Controller.Open` / `Claim` 改为 `DungeonOpen` / `DungeonClaim`，cdkey 的 `Controller.Redeem` 改为 `CdkeyRedeem`（合包后同一个 Controller 上不能再用泛化名字）。
- **alliance-e2e 断 Redis 用例按锁已不在 Redis 简化**：`TestAllianceE2ERedisOutage` 去掉锁参数、按锁续期算的短断开上限、恢复后等 `/readyz` singleton 回到 ok 与长断开 fail-stop 段，新增断言断开期间两个实例一直活着；改后 alliance-e2e 11 条全部通过（2026-11-17）。
- **game-demo 跟上本轮布局**：`demo/game/controllers/player/*` 并入 `game/controllers` 单包（`player.go` 持依赖与运行期状态，各协议为 `player_*.go`；demo 的 `enter.go` 盖掉模块同名文件，进入交给模块的 `EnterGame` / `EnterCreate`）；处理器改收 view 窄接口；地图面板刷新、队伍分组改为 Player 上的 `//roost:listen`（`AttributeChanged`、`TeamChanged`），首登改发布 `event.EnterFirst`。demo 自有组件（monster、terrain、world、map、dungeonledger）仍按实体包写法挂载，这些组件上不能写 `//roost:listen`。
- **安装器往实体结构体追加字段时不再搬动注释（修复）**：新字段之前不带位置，`go/printer` 会把结构体后面紧跟的注释（下一个方法的说明）打印进结构体中间；`add component`、`add dao`、模块挂组件包三处都受影响。
- **`scripts/perf/generated-tcp.sh` 跟上 controllers 单包**：不再自写 Controller 夹具，EnterGame 填进生成的 `game/controllers/player.go`，AddGold handler 收 `view.IWalletEntity`。
- **etcd 不可达时停机不再卡住（修复）**：etcd Mod 停机时撤销服务发现注册最多等 5s（之前拿到停机预算剩下的全部时间，约 37s）。单实例锁因 etcd 不可达 fail-stop 后，进程原来要等到 etcd 恢复或预算耗尽才退出；没撤掉的注册在租约 ttl 后自行过期。`kitetcd.SingletonStore` 改为经配置声明读 `singleton.*`（行为不变）。
- **notice 缺 chat 时启动失败（修复）**：合包后 notice 的 `Start` 经公共 Controller，chat 能力改为用到时才取，缺 chat 也能启动；恢复为启动时检查，与 README 一致。notice 现在要求进程里已发布 Nest 客户端（装了协议的玩家服务总有）。
- **friends 补回合包时丢掉的端点测试**（5 条场景，模块场景数仍为 18）；cdkey/notice 门禁加装 gm，覆盖 notice+gm 的 4 条联动。
- **演练与脚本跟上**：rehome 演练插桩的 `handed-off` 停点跟上 RV-20261114-01 的复制重试（alliance-e2e 与 demo-rehome 演练原来在插桩时失败）；演练库只在有 account 服务的工程里改区服目录端口；故障矩阵补跑 `wiring/etcd`，Redis Cluster 清单去掉 `wiring/redis`；`test-modules-generated.sh` 认 `game/event` 层、profile 场景 21。
- **验证**：本轮全量、单实例锁 etcd 四步演练、Gate 演练、alliance-e2e 的结果与先红后绿。
- **心跳测试 `TestStartStopFollowTheTransaction` 的偶发失败（测试修复，v1.51.0 起就有）**：回调读到的 `Beat.Now` 是执行那一刻的假时钟，测试每格投递后不等执行就推进时钟，负载高时记下的时刻偏后、Elapsed 断言失败（v1.52.0 发版前的 pretag 撞到一次）。改为逐格等在途拍执行完再推进（`stepSettled`）；满载下 2000 次，修前失败 5 次，修后 0 次。驱动本身不变。
- **旧工程手动迁移（线上未部署，不做兼容；顺序照做）**：① 单实例锁按上面第一条改 bootstrap 与配置，**先停全部旧进程再起新进程**。② 把 `game/controllers/<分组>/` 下的文件合进 `game/controllers/<分组>.go`（`package controllers`），删掉各自的 `Controller` / `FromRegistry` / `NestClient` / `Registry` 样板与 `controller.go`，`roost generate` 写出公共 `controller.go`；包级名字重名的加分组前缀；原来在 `FromRegistry` 里做的依赖检查改成 `init` 里 `requireAtStart("<分组>", func(c *Controller) error {...})`。③ 引用过 dungeon 的 `Open` / `Claim`、cdkey 的 `Redeem`、servertime / rules 的 `PushNow`、rehome 的 `rehomecontroller.FromRegistry(...).Move` 的代码改成新名字。④ 每个 `game/entities/<实体>/<x>_component.go`（组件在组件包里的）：把 `//roost:component` 与 `CompType<X>` 挪到组件包、工厂登记挪进组件包的 `init`，实体字段改成 `<x> *<包>.Component \`comp:"<包>.CompType<X>"\``，删掉别名与实体包里的 `I<X>Entity`；实体给组件的方法写进 view 的 `<X>Holder`，`roost generate` 后按编译期断言上方的注释手写剩下的（`game/entities/<实体>/<模块>.go`）；挂在多个实体上的同一组件只留一个类型号，删掉多余的号（`roost id check`）。⑤ handler 参数从 `<实体包>.I<X>Entity` 改成 `view.I<X>Entity`，`target.<X>Comp()` 改成 `target.<X>()`（view 接口里缺的方法补上）；生成失败提示写 `target=` 时补上。⑥ 每个钩子登记表：在 `game/event/<模块>.go` 定义事件结构体，发布处改 `if err := owner.Publish(event.<X>{...}); err != nil { return err }`，删掉登记表；监听方的 `init` 登记改成组件（或实体）上的 `//roost:listen` 方法，需要保持原顺序时按原名字字母序换算 `priority=`；测试里的钩子改为测试 `init` 里 `entity.RegisterEventListener`。⑦ 删掉 Makefile 里的 `new-module`。⑧ `roost generate`、`go build ./... && go vet ./...`、`roost generate --check`、`roost id check`，再跑原有场景（场景数应不变）。

## [v1.51.0] - 2026-11-16

- **新增 `roost add gate`**（2026-11-16）：`roost add gate [<名字>] [--service <玩家服务>]` 一条命令把嵌入玩家 TCP 的工程改成独立 Gate。`roost.yaml` 新增 `access.player.gate`，Gate 是一个普通业务服务（etcd、nats，uses account），跑生成的 `accessplayertcp.NewGateMod()`（读 `player_access.gate.{namespace, addr, advertise_addr}`）；玩家服务的 `bootstrap.New()` 改走 Game Ingress（工程有 `NewAuthenticator` 时用它），配置关掉嵌入 TCP、两边同一命名空间、开单实例锁，装了 login 时 `login.presence.addr` 写成 Gate 地址；部署模板的 7000 端口移到 Gate。同名重跑什么都不改；没有玩家 TCP、没有托管 account、已有别的 Gate、名字冲突时拒绝并说明原因。没声明 Gate 的工程生成结果逐字节不变。
- **`roost project doctor` 检查 Gate 接法**（2026-11-16）：`gate:ingress`、`gate:player-tcp`、`gate:namespace`、`gate:etcd-singleton`、`gate:client-address`。离线脚本 `scripts/test-gate-generated.sh` 进 pretag；单机真实进程演练 `scripts/testdata/gate-drill/gate-drill.sh`（account + 经 Game Ingress 的 game + Gate，经 Gate 登录、建角、进入一次通过，证据）。
- **文档**（2026-11-16）：help、codegen README、PROJECT_GENERATOR、CODEGEN_REFERENCE 里误导的 `-services game,gate` 示例换掉（那个参数只会多出一个普通业务服务）；托管服务 collaborators 的路径更正为 `services/<名字>/collaborators.go`。
- **roost-genre**（2026-11-16，按使用反馈）：入口 skill 检查更新改为取到变量里比较、不在工作目录外落盘（入口版本 2026-11-16.1）；compose 新增 §1A“定接入方式”（短连接与开房间类用嵌入 TCP，长连接缺省加独立 Gate；业余模式按缺省、专业模式请开发者确认，结论写进 DEMO §5 与 HISTORY）；DEMO §7 补“Unity 客户端接入”要点；限制表写明玩家协议只有 TCP、HTTP 业务路由不是玩家协议、独立 Gate 没有跨机验证。
- **生成物要求的最低 core 提到 v1.50.0**（2026-11-16）：新生成物的 game/modules 布局（模块入口包与生成器功能目录）与 rehome 按“结果未知”清理目标副本都要 v1.50.0；framework-compat 的 minimum 一栏随之改为 v1.50.0。

## [v1.50.0] - 2026-11-16

- **生成工程的功能包移到 `game/modules/<包>/`（维护者 2026-11-15，只对新生成的工程）**：`game/` 下只留固定的框架层（`components`、`controllers`、`entities`、`handler`、`managers`、`view`）与 `game/modules/`。模块自带的 27 个包（activity actor alliance alliancerule cdkey cellworldhost chat combat dungeon equipment gameplay gm leaderboard login mailbox matchmaking matchroom monster notice purchase rehome room scene servertime skillbook skills terrain，子包保持相对路径，如 `game/modules/alliance/runtime`、`game/modules/gameplay/attribute`）与生成器的功能目录（`roost add skill` → `game/modules/skills`、`add effect` → `game/modules/effects`、`add heartbeat` → `game/modules/heartbeat`、`add attribute` → `game/modules/gameplay/attribute`）都搬过去；业务自己手写的玩法包也按同一规则放 `game/modules/<包>/`，roost-genre 的玩法夹具与指南已跟着改（`game/modules/cardrpg`、`moba`、`partyroom`、`partymatch`、`towerdefense`、`survival`、`mergecasual`、`idlesim`、`autochess`、`rules`、`scenarionet`、`robotaccess`，SLG 的 `alliance`）。包名与 import 关系不变，只是路径多一层。模块清单的落点由安装器在加载时检查（`validateModuleGamePath`：不能直接放在 `game/` 或 `game/modules/` 下，功能包必须在 `game/modules/<包>/`；`runtime.package` 必须在 `game/modules/` 或 `services/<服务>/` 下）。game-demo 里来自模块与生成器的包同样搬过去，它自己手写的包（scene、actor、dungeon、activity、settings……）暂留原处。**旧工程不兼容、没有迁移工具**，升级到本版本的生成器之前手工迁移：
  1. 在工程根目录把上面这些目录里存在的逐个搬走：`mkdir -p game/modules && for p in activity actor alliance alliancerule cdkey cellworldhost chat combat dungeon equipment gameplay gm leaderboard login mailbox matchmaking matchroom monster notice purchase rehome room scene servertime skillbook skills terrain effects heartbeat; do [ -d game/$p ] && git mv game/$p game/modules/$p; done`（工程自己手写的功能包同样搬进 `game/modules/`：`game/` 下不再留框架层以外的目录）。
  2. 改 import 路径：`<module>/game/<包>` → `<module>/game/modules/<包>`，例如 `grep -rl '"<module>/game/' --include='*.go' . | xargs sed -i '' -E 's#"(<module>)/game/(activity|actor|alliance|alliancerule|cdkey|cellworldhost|chat|combat|dungeon|equipment|gameplay|gm|leaderboard|login|mailbox|matchmaking|matchroom|monster|notice|purchase|rehome|room|scene|servertime|skillbook|skills|terrain|effects|heartbeat)([/"])#"\1/game/modules/\2\3#g'`（GNU sed 去掉 `-i` 后的 `''`），再 `gofmt -w` 整理 import 顺序。
  3. `roost.yaml` 的 `modules` 段里记的文件路径同样改成 `game/modules/<包>/...`（同一个 sed 对 `game/<包>/` 的路径做一遍），手写脚本、Makefile、CI 里写死的 `./game/<包>` 一并改。
  4. 跑 `roost project sync`、`roost generate`、`roost module verify` 与 `go build ./... && go test ./...`。
- **换服搬档：复制结果未知时不再直接中止并遗留目标副本**（RV-20261114-01，2026-11-15）：`CopyHandedOffEntity` 写目标库的事务出错（冲突除外，如提交应答丢失的 `ErrCommitResultUnknown`）时，连同错误返回可能已写入的文档（Outcome `unknown`，`wiring/dataengine.EntityCopyUnknown`）。rehome 驱动器先重做复制（最多 3 次，幂等），拿到确定结果照常改绑；都失败才中止，撤屏障之前按清单删掉目标库副本；中止时 account 答已在别处提交的，按没搬过补搬，不凭这份清单删本服的档。rehome 场景 47 → 50。只对新生成的工程。
- **生成物要求的最低 core 提到 v1.49.0**（2026-11-15）：新生成物的模块后台 manager（activity 恢复扫描、cellworld 宿主、login 区服上报、room 断线订阅）、`gateway.PlayerRuntime.ConnectionActive` / `SessionCount` 与 account 区服登记表都要 v1.49.0；framework-compat 的 minimum 一栏随之改为 v1.49.0。

## [v1.49.0] - 2026-11-15

- **Nest：业务 handler 可声明异步完成**（2026-11-15）：新增 `HandlerMeta.AsyncCompletion` 与 `//roost:nest completion=async`（只能与 `durability=pipelined` 一起用，否则 `ErrAsyncCompletionRequiresPipelined`），复用 saga 原生步骤的异步完成机制；同一实体的下一条请求不再等上一条持久与回复，热点实体微基准约 120 → 约 2900 次/秒，回复仍在持久之后。`wiring/dataengine`、`engine.Runtime` 总是传入 `nest.pipelined.async_workers` / `async_queue_capacity`。
- **nestwal：段 fsync 移到独立 goroutine**（2026-11-15）：fsync 进行中继续写入，strict 追加登记等待者、fsync 覆盖后才回复；async 追加不再等 strict 的 fsync（有 strict 负载时 async 吞吐 +135%）。macOS 上 `F_FULLFSYNC` 进行中同文件 write 仍在内核里等，Linux 未测。
- **login 模块：`login.notice_dropped_total{reason=busy|stopping}`**（2026-11-15）：会话激活告知溢出与停机后到达的丢弃现在计数（此前只记 Debug）。login 场景数合计 37。
- **demo 机器人：cellworld 预热分散改为分段到达**（2026-11-15）：比例控制在回传延迟下来回摆，预热结束时常在判定框外；改为走一段、停稳、再走，判定与阈值不变；未到达时报出走法诊断。M-15 分散三轮 0 / 0 / 0。
- **wiring/manager：ManagerMod 排在基础设施之后启动、之前停止**（2026-11-15）：以 `OptionalDependsOn` 排在 Nest、Remote（含预加载）、DataEngine（含预加载）、Redis、NATS、Saga、心跳等之后（服务没装的不算）。此前生成的 bootstrap 把它登记在 Nest 之前，manager 先于 Nest 启动、晚于 Nest 停止，停机排空后台工作（login 告知、rehome 后台步骤）时 Nest 已停。manager 的 Start 现在晚于预加载。回归 `TestManagerModStartsAfterAndStopsBeforeTheInfrastructureItsManagersUse`（修前 7 个 Mod 先后反了）。
- **模块后台循环改 manager 收尾（D22，2026-11-15）**：activity_world / activity_alliance 的恢复扫描改成 manager（`NewWorldActivityScan` / `NewAllianceActivityScan`，`game/activity.ScanHost`），跑在属主服务里；清单新增 `services.<服务>.managers`；activity_world 服务与 alliance 服务装上 manager Mod，RPC Mod 依赖 manager Mod；间隔、页大小、并行度、单次预算不变。cellworldhost 的 Node 由 manager `NewCellWorldHost` 托管：`Runtime.Start` 需要 manager 发布的 `Host`（没有就拒绝），manager 停时排空服务没停下的 Node；`Runtime.Stop` 可以重复调用。模块场景 activity_world 4 → 6、activity_alliance 5 → 7、cellworld 6 → 9。只对新生成的工程。
- **portal 动态区服目录（D23，2026-11-15）**：account 新增区服入口登记表（`ReportServerPresence` / `WithdrawServerPresence` / `ListServerPresence`，Redis `<prefix>:presence` 一个 hash，Lua 用 Redis `TIME` 判期，最多 256 个 sid）；login 模块新增 manager `NewLoginPresence`（配置 `login.presence.addr|interval|tags`，缺省每 10s 上报、TTL 30s，没配 addr 时不上报）；portal 缺省区服目录叠加 account 登记表（上报的优先），**删除** portal 进程内 `Registry` 目录。**升级顺序：先升 account，再升 game / manifest**（旧 account 不认新方法）。
- **room 断线订阅与重启后在线状态（D24，2026-11-15）**：`gateway.TCPSessionClosed.ConnectionID`；`gateway.PlayerRuntime` 接口新增 `ConnectionActive`、`SessionCount`（自行实现该接口的代码需补两个方法），两种部署都先摘查找表再发关闭事件。room 模块删除持久的 `RoomSeat.Connected`，在线状态改为 nopersist 的 `RoomDao.Online`（重启后全部断线）；新增 manager `NewRoomPresence` 订阅连接关闭自动 Disconnect（30s 补扫），模块依赖 nest、manager Mod。turn 鉴权读 `Room().Connected`。模块场景数 room 22 → 29、login 34 → 36。存储格式变化，只对新生成的工程。广播与 R11 按 D24 A 暂缓。
- **Remote 删空认领（D17，2026-11-15）**：新运维命令 `remote_entity.empty_claims {kinds?, after?, limit?, delete?, reason?}`（`RemoteEntityMod` 自动挂到 admin 注册表，经 ops `/admin/execute`）。不写 `delete` 列出本 sid 独占、从没有提交过的所有权记录（候选）；`delete=true` 逐个在实体写门下复核（权威 `_ver` 0、非墓碑，内存实例版本 0 或冷加载答“不存在”），再按判定时那一代（owner、非共享、`_owner_epoch`、`_owner_route`、`_ver` 0、非墓碑）比较删除，判定之后记录有变的不删（答 `changed`）。新指标 `remote_entity.empty_claim_total{event=left|deleted}`。框架 API：`Manager.ListEmptyClaims` / `DeleteEmptyClaim`、`remoteentity.EmptyClaimStore`（`MongoCommitter` 实现）、`remoteentity.RegisterAdminCommands`、`AuthorityState.Claimed`。测试替身 mongotest 支持 `$mod`。不改存储格式与协议，无升级要求。
- **生成物要求的最低 core 提到 v1.48.0**（2026-11-15）：新生成物的模块 manager 登记、CellWorld 线上格式 v13 与后台 checkpoint 缺省打开都要 v1.48.0；framework-compat 的 minimum 一栏随之改为 v1.48.0。

## [v1.48.0] - 2026-11-15

- **登录潮：game-demo 的 EnterGame 不再同步等 World 的登录计数**（2026-11-15）：改为投递 `Send_RecordEnter`，计数 handler 仍是 strict。此前 strict 计数在唯一 World 的锁内等 fsync（约每秒 110 笔），千人约 5 秒的登录潮里后到的玩家在 World 前等光 3 秒请求期限，进场景与进入钩子全部超时（M-15：进入路径失败 422 → 0，请求超时 438 → 0）。只对新生成工程生效。
- **service/chat：同一进程对同一频道的写先排队再 compare-and-set**（2026-11-15，`channelStore.writers`，等待看 ctx）。此前并发写同一频道互相抢写，登录潮里世界频道 281 条写成、6391 次抢输、大量 conflict；修复后 1000 / 0。多 chat 进程之间仍只靠 compare-and-set。
- **game-demo：进复制场景前请求期限已过时 EnterGame 答 `login_timeout`**（2026-11-15，维护者决定）：此前答成功而玩家不在场景里；demo 的 loadtest 机器人遇 `login_timeout` 退避重试（200ms 起翻倍，最多 4 次）。
- **game-demo：登录公告合并为每秒至多一条**（2026-11-15，维护者决定，新包 `game/announce`，尽力而为：停机时发出最后一批，进程崩溃丢不足 1 秒的一批）；新增 `scene.partition.spawn_spread`（缺省 0，按玩家号在出生点周围取固定点）。
- **性能段 s11（M-15）缺省进入点分散 1400**（`ROOST_SEAMLESS_SPAWN_SPREAD`，设 0 回到旧条件）：**测试条件已改，不能与此前的 M-15 直接比较**；记录见 `docs/performance/benchmarks/login-burst-20261115/`。
- **模块后台循环改成 manager（D22，2026-11-14）**：模块清单新增 `managers: [<构造函数>]`，安装器把它们登记进 `game/managers/managers.go` 的 `Managers()`（服务缺 manager Mod 时代办 `roost add mod manager`），由 manager Mod 启停。login 的会话激活告知（`EnterStatus`）改由 `NewLoginNotices()` 执行，认证器不再自己起协程；rehome 受理之后的后台步骤与重发循环改由 `NewRehomeBackground()` 执行，停机时取消、按崩溃处理（重启后 `Admit` 接着做），后台执行者不在时 `RehomeApply` / `Move` 答 retryable。只对新生成的工程生效：已有工程要在 `Managers()` 里手工加这两行（v1.47.0 之前的 `internal/service/<服务>/managers.go` 布局安装器拒绝）。login 场景 32→34、rehome 44→47。game-demo 的 game 服务因此多一个 Mod，生成的停机预算 +3s。
- **CellWorld：Base 按来源 Cell 分订阅、并行解码（D13 C，2026-11-14）**：内部线上格式 v12 → v13：收件主题改为 `roost.cellworld.<world>.<to>.c.<from>`（托管格的进程发件）与 `roost.cellworld.<world>.<to>.b`（只托管玩家的进程发件），每个进程对 Grid 里每个格各订一个来源主题、再订一个共用主题，`CloseIngress` / Run 结束全部退掉，订到一半失败退掉已订的。同一来源按序，不同来源并行，一个慢来源不挡别的来源；接收复制缓存按来源格分片，总量上限不变；来源主题上 From 不符、共用主题上冒充格的消息计 `DecodeErrors` 丢弃。每条消息自包含的契约不变。`cellworld.Subject` 删除，改用 `SubjectFromCell` / `SubjectFromBase`；`NodeConfig.Ext` 处理器与 `PlayerEntity` 会被不同来源并发调用，必须并发安全。本机同机对照：4 个来源的 Base 接收吞吐约 2×，千人核心测量 Witness P99 在过载宿主机上降 4～10 倍（不能据此判定 50ms 达标，M-15 待测）。**升级：先停全部旧 CellWorld 节点再起新版本**（不兼容 v12，混跑时消息按坏消息拒收）。NATS Subject 级 ACL 若按旧主题配置，要按新形状更新。
- **DataEngine 回放批内后台 checkpoint（合入，缺省打开）**（交接 B-3，2026-11-14 维护者决定合入并在 M-19 无退步后缺省打开）：新增 `dataengine.projection.background_checkpoint`（缺省 `true`，写 `false` 回到逐单元同步确认）。打开后，一轮 `ReplayPass` 内由一个单写者把“已成功投影、持久事务标记保证可幂等重放”的连续前缀交给 `WAL.Ack`，投影可继续下一单元，待写目标只保留最新前缀；单 mutation 快路、非批量 Store、含快路的并行窗口、下一并行窗口之前和每轮退出前仍等真实持久确认，`ReplayPass` 返回前排空并退出写者。`WAL.Ack` 的同步契约与 `syncActive → checkpoint → 内存确认 → 回收段` 顺序不变；未确认账本只在 checkpoint 持久成功后释放，ack 失败回传本轮并停止后续投影。关闭时行为与此前相同。M-19（2026-11-14，同一棵树切配置，128 / 256 并发开 / 关交替各 3 轮，load 约 3～5）：各阶段零失败，吞吐、p50 / p99 与 ≥3 秒样本数开 / 关在噪声内持平——无退步，也没测出收益（该夹具的瓶颈不在 checkpoint）；≥3 秒样本全部出在单联盟热点入会（join-same，约 21 次/秒串行排队），开 / 关一样（c128 581 / 584，c256 577 / 581）；栈采集器一次也没触发（没有 ≥1 秒无完成的阶段）。历史 128 / 256 并发约 3 秒全体超时簇本轮未复现，根因仍未确认，不能据此认定 checkpoint 是根因。联盟 RPC 并发探针保留 `ALLIANCE_E2E_BACKGROUND_CHECKPOINT=0|1` 与只装进临时生成工程的 `ALLIANCE_E2E_STACKS=1` 栈采集器，M-19 可直接在 main 上跑。回归：engine 四个定向用例与真实 Mongo `TestRealMongoSpecialRecordsReplayExactlyOnceAfterLostCheckpoint` 关 / 开两个子例；契约见 [实现篇 §2 第 7 条](docs/framework/impl/03-dataengine.md#2-必须保持的契约)，实验记录。
- **生成物要求的最低 core 提到 v1.47.0**（2026-11-14）：新生成物用到 v1.47.0 才有的 `infra/network/playeraccess`、`game/managers` 登记点与本地 Nest 实体起服预加载；framework-compat 的 minimum 一栏随之改为 v1.47.0。

## [v1.47.0] - 2026-11-14

- **game-demo 玩法产出金币**（D26，2026-11-14）：副本通关在领奖事务里经 wallet 模块的 `Add` 发 20 金币（`dungeon.ClearCoins`），只发一次由领奖账本保证、不用 wallet 业务键；活动结算按名次另发一封金币邮件（300 / 200 / 100，键 `activity-coins:<活动>:<玩家>`），领取时由 mailbox 经 wallet 到账，离线玩家照发。此前金币只有 GM 邮件一个来源。回归 `TestDungeonClearPaysCoinsIntoTheWalletOnce`、`TestActivitySettlementPaysCoinsIntoTheWallet` 修前红。只对新生成的工程生效。
- **game-demo 的新玩家初始化写进 enter 钩子**（D25，2026-11-14）：demo 覆盖 enter 模块的 `game/login/enter_first.go`，新玩家落库的位置在首次初始化的那笔事务里写成世界场景的出生点（加载或创建、新建两条路都经过，只执行一次）；demo 改写的 EnterGame 不变，不发初始道具或金币。回归 `TestANewPlayerStartsAtTheSpawnThroughTheFirstEnterHookOnce` 修前红。只对新生成的工程生效。
- **地形坏块按原始地形包确认**（N4 / D12 A，2026-11-14）：game-demo 启动时给本进程写的、装不进视图的块（原始块坏了、记录装不进来）同样登记就绪标记；`gameplay/terrain` 的 Replicator 对拥有者自己装不进的块按“原始块”答复与推送（仍计 `Unloaded`），副本有了说法、续期不再要；demo 的 Ghost 带不把这种块装进视图（行走与查询照旧不可用），只给客户端标记。客户端协议与 C# 不变。此前客户端永远等不到这些块的确认，分区场景每次续期都再问一次。回归 `TestTerrainABadBaseChunkIsConfirmedAsTheBasePack`、`TestTerrainPartitionChunksTheOwnerCannotLoadAreConfirmedAsTheBasePack`、`TestReplicaAnswersAChunkTheOwnerCannotLoadAsBase` 修前红。
- **DataEngine 缺省 WAL 目录按服务分**（2026-11-14，维护者决定 D18 A）：`dataengine.wal.dir` 不写时由 `data/wal/dataengine/<sid>` 改为 `data/wal/<服务>/<sid>`（服务即 `server_type`）。此前 `deploy/dev/run.sh` 用同一个 SID 起全部服务时，两个带 DataEngine 的服务（game 与 alliance）争同一个目录，第二个因目录锁退出；alliance 模块安装的开发配置不再写 `dir: data/wal/alliance`，`second-alliance.sh` 不再改 WAL 目录。不知道服务（没有 `server_type`）又没写 dir 时 Mod Init 与 `kitdataengine.WALDir` 报错，不退回共用目录；game-demo 的 `cmd/sidmerge` 读服务配置时补上 game 服务名，`sidmove` / 合服 / 换服脚本改用 `data/wal/game/<sid>`。**不兼容旧目录**：旧的 `data/wal/dataengine/<sid>` 不再被读取，升级前先排空 WAL（停服，`sidmove wal-drained` 通过）并重新生成工程（`roost project sync` / 重新生成 game-demo）；显式写了 `dataengine.wal.dir` 的配置（生产示例的 `/var/lib/roost/wal`）不受影响。回归 `TestDataEngineModWALDirectoryIsPerServiceAndSid`（两个真实进程同 sid 不同服务，修前第二个报 `nestwal: directory is already locked`）与 `TestWALDirDefaultIsPerServiceAndSid`。

- **Saga 原生正向档的推荐配置开准入**（2026-11-14，维护者决定 D16 A）：有原生步骤的部署保持 `saga.admission.enabled: true`（缺省与生成配置本来就是开），把持续负载压在参与方投影速率以内；`saga.admission.enabled` / `high_records` 的配置说明与 SAGA.md「准入」写明这条与调参口径（高水位 ≤ 投影速率 × 30s）。`scripts/perf/saga-js-scan.sh` 的原生档（native-forward、native-compensate、snapshot，含 `@strict<N>`）改为按推荐配置开准入跑（参与方发投影积压，30s 内追平仍是硬门槛），新增 `@noadmission` 诊断档测不开准入的原始接纳能力，缺省计划由 15 档变 16 档，`summary.tsv` 加 `admission` 列。投影器与准入实现不变。

- **修复邮件 Cluster 测量入口**（2026-11-14）：integration 夹具将 `REDIS_ADDR` 的逗号种子列表装配为 `ClusterAddrs`，单地址仍使用单机客户端；此前列表被当作一个地址，M-13 的 Cluster 档无法运行。真实私有集群修前红、修后四子项绿，单机同样通过；仅修测试配置，生产邮件与驱动不变。证据。

- **测试：game-demo 停机预算随 Room 定时器更新**（2026-11-14）：P9 新增正式 Room timer Mod 后，显式测试夹具为 28 Mods、126s/131s，默认 CLI 含 manager 为 29 Mods、129s/134s。修正 shutdown/singleton 的旧固定预期，保留 bootstrap 独立枚举、手改配置不被覆盖与 singleton 开关边界；不修改生产预算算法。31 项定向通过，漏计一 Mod 的变异被独立断言拒绝；原失败与红绿证据。

- **文档：维护者答复 D1～D26，发版清单加“上线前冻结模块协议号 / 错误码”**（2026-11-14）：D2～D6、D9、D10、D14 作为框架限制 / 既定契约（D6 account 换服方案 §6 第 1～4 项、D9 受理后中止即断线重选角、D14 Team 归 game 服务都已确认）；D15（#37 原型余额 false）关闭；D1、D12、D16、D18、D25、D26 的合入结果回写，相应条目移到一或已修复的历史；已决定、排在 v1.47.0 之后实施的 D7、D8、D11、D17、D19、D21～D24 在“二”改标“已决定，v1.47.0 之后实施”并指向交接 §四；D13 等 M-15、后台 checkpoint 等 M-19。D20：模块号按最小空号重排改记为限制。

- **文档：v147 遗留分类收口**（2026-11-14）：31 段既定设计/验收口径迁入，17 项过时表述收敛，按 B-1～16 报告逐项限定真实链路与崩溃窗口；新增 36 项外部环境入口/拓扑/关闭证据清单。修正 rehome committed 后登录自动清理的旧说法、玩法 REAL 与默认 TCP 不可合称联合链、Skill/框架接入事实及 M10 单位/M16 工作池/M17 负载口径。Q4、全部未答决定、C 与未运行的 M / E1 / E3 仍保留；生成器最后一轮 60m 整包复验主动中止，待接手补跑。本批不改变实现，只做轻量 diff 检查，最终文档检查留待续跑收尾。

- **测量入口：联盟 RPC 并发档可配置**（2026-11-14）：正式探针支持 `ALLIANCE_E2E_RPC_CONCURRENCY=1..256`（默认 16），写额度 512，分散 16 联盟与单热点对照保持 500 人业务限制，并打印 ≥3 秒样本。此前设置开关仍固定 16；后台 checkpoint 实验没有合入。见 [探针口径](docs/performance/benchmarks/alliance-probes-20261114/README.md)。

- **性能入口：AOI 支持自动 CPU 并发度**（2026-11-14）：`sync-aoi.sh` 接受并缺省使用 `ROOST_PERF_CPU=0`，与当前验证口径一致；原来校验直接拒绝 0。保留显式正整数档和原有延迟断言；真实 on_change 小规模功能运行通过，数字不作为容量。
- **game-demo Robot 单档入口**（M-12，2026-11-14）：新增 `scripts/perf/demo-robot.sh`，每次新私有依赖、新 CLI 工程，单 IP 512，支持 100/200 人同批与每秒 20/10 人爬坡；保留正式整场景门槛、报告、日志、Saga 启动空分区与超时诊断。2 人实际脚本通过且清理完整；正式六档仍待空闲窗口，不作容量结论。见证据与边界。
- **运营模块真实联合验收**（2026-11-14，B-8）：新增 GM ops HTTP→跨进程 mail→真实换服、purchase strict 后 Ack 前 SIGKILL→私有 Redis AOF 原目录重启→跨 sid 补领，以及 Player/World/Alliance 活动迁移和 SIGKILL 后定时器/扫描恢复档。各用例运行正式 Nest、生成 DAO、Mongo/WAL/NATS；移除购买重放处理或 World 扫描的临时变异分别失败。活动使用独立精简工程，完整 demo 的 64 字段组合上限保留；不宣称仅 WAL 未投影恢复或真实支付渠道验收。证据。

- **合作 Roguelike / 社交经营真实恢复档**（2026-11-14）：新增 `ROOST_COOP_ROGUELIKE_REAL=1`、`ROOST_SOCIAL_SIM_REAL=1`，共用正式 Nest/生成 DAO/文件 WAL/Mongo 装配；各两种仅 WAL 已确认、Mongo 尚无文档的 SIGKILL 窗口，恢复完整状态与最后回执、继续领奖，第三进程冷加载核对奖励不重复。默认10/9条场景不变，并编译/vet真实夹具；新档直接走Sender，TCP/真实账号/Gate联合链不在本批。证据与变异。
- **诊断：Gate 混合负载分清客户端漏发与服务端信号**（E-3，2026-11-14）：`Dropped` 唯一来源是客户端等待 PB/Sync 后错过的未发送槽位，新增明确原因和独立的 Nest 准入、请求拒绝/超时、heartbeat 原始计数；最终核对事务单列并验证计数平衡，失败也保留 `verified=false` 的诊断 JSON。实际脚本两轮通过、删除计数累加的变异变红；本批为功能验证，100/s × 30s × 5 的空闲复跑另计。见 [口径与证据](docs/performance/benchmarks/gate-pacing-20261114/README.md)。
- **修复与验收：社交模块排队屏障、跨 game 队伍和联盟换服**（2026-11-14）：组件拆分漏搬 `OnTeamJoining("matchmaking")`，导致 queued 玩家仍能建队 / 接受邀请；恢复同事务检查，取消未 Clear、成局未清理和 unknown 均保留屏障。新增 `test-social-real.sh`，并将三场景加入联盟脚本缺省集合：两个 game 共享 Team 的 toxiproxy 丢回包 / 延迟与重试、单排 SIGKILL 后原意图和唯一房号恢复、联盟成员跨 sid 在 handed-off / committed 两点 SIGKILL 后成员展示与捐献回执。Q4 与 #154 仍保留，详见 红绿证据和验收边界。

- **回合 PvP 真实验收与 demo Robot**（2026-11-14）：新增 `ROOST_TURN_PVP_REAL=1`，分别验证 GameRoom 纵切真实 Mongo/WAL 的持久定时器跨进程冷加载，以及正式 turn-pvp 配方经 account/match、独立 Gate/NATS 的对局、SIGKILL 恢复、代际接管与幂等重试。game-demo 追加正式 room/turn/matchroom/matchmaking 模块，`make dev-smoke` 新增双人 turn 场景，与既有 lockstep 匹配池独立；证据与边界。
- **测试：登录线真实进程与重启恢复**（2026-11-14，B-6）：`scripts/test-demo-login.sh` 在原 game-demo 演练后生成 casual + naming，验证双 account 跨副本票据、双 game sid 的真实 Redis 命名、双 Gate、game / Gate `SIGKILL` 后重连、首次金币与购买 / 改名回执，以及自身 Sync 的金币 / 背包 / 名字。每次进入记录实际服务器时间推送与应答顺序，并验证主动对时；去掉进入推送的变异被断言拒绝。单机范围与原始证据见登录线验收，不扩大为跨机或所有玩法恢复；运行时代码不变，协议注释补充独立 Gate 也须处理 game 重启断连。

- **测试：C++ 跨 Gate 同会话接管与完整 Protobuf 验收**（2026-11-14）：`ROOST_GATE_CPP=1 scripts/test-gate-client.sh` 增加两个真实 Gate / NATS 的迟到握手场景，要求旧连接被拒且新连接前后均可请求，Go 服务端带 race；暂时移除原生客户端连接代号后，同一用例发现新连接被关闭。`ROOST_PROTOBUF_TESTS=ON scripts/test-client-cpp.sh` 的 8 项 ctest 通过。两个 Gate 同处一个 Go 测试进程，C++ 独立进程，仅声明 macOS 本机验证；证据与复跑。运行逻辑不变。

- 新增 `scripts/perf/generated-tcp.sh` 与入库业务夹具：当前 CLI 生成 Player/endpoint，公共 Robot 经嵌入 TCP 调生成 Sender，每次金币 +1 走真实文件 WAL/Mongo；支持 strict/pipelined/async、self_sync、分散/同实体连接与有界开环到达。结束冷加载逐实体核对成功回包数、WAL 排空与客户端最终 Sync；JSON 分列往返、计划到回复、客户端排队、投影排空和 Robot 消息统计。10 秒冒烟用于验证接线，正式 M-17 性能对照仍需空闲机器；配置与边界见 `scripts/testdata/generated-tcp/README.md`。

- MOBA 真实依赖补齐三进程快照交接：独立权威从 SIGKILL 留下的 strict WAL 恢复；旧宿主快照分块在途时交接，旧提交被拒并排空，新宿主从已提交检查点恢复。原快照用例保留 100 次 strict Sender 耗时并输出 p50 / p99 诊断。验证：私有 Mongo / NATS 下 `ROOST_MOBA_REAL=1 ROOST_MOBA_ROUTING=1 bash scripts/test-moba-generated.sh` 全过；去掉已提交门变异被逐包水位断言拒绝。功能验收延迟不作为容量测量，真实客户端链路与跨机范围见 MOBA 手册 §11。

- **地形真实恢复验收与重复运行期号分配器收口**（2026-11-14，B-11）：game-demo 新增 `TestTerrainWALCrashRealMongo`，正式 strict handler 完成跨四块笔刷或跨两块整平建筑，Mongo 的块/建筑/账本仍为空时 SIGKILL 子进程；同 WAL 恢复后核对所有块版本/摘要、建筑完整状态、占位、账本与重复请求。恢复改用空 WAL 目录的变异两场景均红；真实入口 `GOWORK=off GOFLAGS=-p=2 bash scripts/test-demo-generated.sh`，见证据。删除 player controller 没人调用的同 sid `runtimeid` 分配器与 `RuntimeIDs()`，保留 spawner 的唯一分配器；game-demo 需重新生成。没有存储/协议格式变化，不扩大为 TCP 重连或跨机验收。
- **测试：单个玩家换服的真实进程崩溃验收**（B-1，2026-11-14）：新增 `scripts/test-demo-rehome.sh` 与 `demo-drill/rehome*` 夹具，在临时生成 game-demo 中锁定受理、断开排空、离开钩子、HandOffEntity、account 提交、删除源档六点，SIGKILL 源服后用原 WAL 重启。macOS ARM64 私有 Mongo / Redis / NATS / etcd 上连续两遍七场景通过，核对 account 与玩家入口归属、背包 / 钱包及扣款去重、Mongo 到达次数与源档、两侧 WAL 排空；额外场景压住最后 LeaveScene 的投影后 Ack，移除 HandOff checkpoint 等待的 overlay 变异以 `CHECKPOINT_BYPASS` 失败。只新增验收，不改生产行为；提交后删除前的 Q4 仍保留旧源档，已提交后的源服正常登录被归属检查拒绝，不保证触发清理，也未证明旧副本定时器写入全部隔离。模块说明修正该边界，真实进程入口单独登记。命令、失败保留、等待样本与最终文档回写文本见演练证据。
- **验证：联盟重试与大名单成本入口**（2026-11-14，交接 B-2）：真实探针新增 effect worker 配置和同请求 ID 的有界退避重试，分别统计 RPC 答复与调用终态，确定结果时核对最终名单。保留正式 500 人上限：上限内测 Remote BSON 文档、正式 Mirror L1/DTO 冷读；1000/5000/10000 人仅测生成 DAO/DTO 的合成形状。真实脚本小规模通过；误改 projection worker 的变异被配置核对拦下，恢复后通过。并行编译期数字不作为容量；空闲测量仍归 M-11。命令、口径和日志见 [探针报告](docs/performance/benchmarks/alliance-probes-20261114/README.md)。

- **测试：C# 地形确认来源用真实 entitysync 帧驱动**（client/dotnet，2026-11-14的 ④）：`Fixtures/regen.sh` 新增 `TestWriteTerrainConfirmFramesFixture`，用正式 entitysync Manager 给一个会话下发地形块对象的真实帧（就绪标记与 game-demo `terrain_chunk.Base` 同形、改过的块用生成 DAO 的全量 / 增量），写出 `terrain-confirm-frames.json`；`Roost.Client.Terrain.Tests` 新增 `TestChunkSyncFromFrames`：`EntityViews` 解码、生成 Apply 合并后按 client/README 的接线交给 `TerrainChunkSync`，逐帧核对确认时序（进场缺一块时依赖它的不显示、业务先装上那块也不确认、标记到达后确认、第一次改是 rebind 的全量且没有 remove、按下标的增量、离开撤销 / 再进入等 LoadBase、重连后新会话的 Full 帧逐块重新确认）。变异“视图装入时没有说法也确认”“Remove 不撤销确认”均红；“标记先于块装入就确认”被调度器自己的守卫挡住（等价变异）。client/README 写明地形视图线上 profile 是 `"default"`、块坐标取自 subject ID。没有行为改动；Unity 未跑。

- **测试：cellworld 模块补 Runtime 装配与启停的回归**（modules/cellworld，2026-11-14）：`roost module verify cellworld` 由 3 条增到 6 条：`TestCellworldNewCellBranchTakesAuthorityFromTheApp`（`New` 的 Cell 分支从 App 取授权记录、出生目录、启动令牌与租约检查，缺单实例令牌 / 租约 / 身份核对 / Redis、sid 对不上、令牌属于别的 sid 都拒绝）、`TestCellworldStartAndStop`（就绪后才返回、第二次 Start 拒绝、Stop 等 Node.Run 退出、没启动过的 Stop 无事可做）、`TestCellworldFailedStartLeavesRuntimeNotStarted`（Node 就绪前退出与 ctx 先到两种失败后不留 done / cancel、Stop 返回 nil、StartSpawns 拒绝、再 Start 仍拒绝）。替身 Redis / Nest / Transport，不连真实依赖。变异“去掉 38430d16 加的 Start 失败复位”时两个子用例都红（Stop 返回 `subscribe refused`、StartSpawns 被接受）。没有行为改动；`AddIngress` 失败分支仍没有用例。

- **修复：运行期号与 CellWorld 出生号在同一 sid 下撞号**（demo/game/runtimeid、modules/monster，2026-11-14）：`cellworldhost.SpawnID` 是 `Static | home<<34 | 1<<33 | seq`（home = Cell 进程的 sid），game-demo 的 `runtimeid` 与 monster 模块的怪物号是 `Static | sid<<34 | 序号`、序号可到 2^34−1，序号走到 2^33 以上就与同一 sid 的出生号重叠（序号 2^33+k 正好等于出生序号 k 的号）。现在两处序号都只用第 0～32 位（至多 2^33−1，用完拒绝、不回绕），sid 仍在第 34 位起，第 33 位留给出生号；其余号段（静态半区的出生号、动态半区的计数器）不变，没有别的分配器用 `sid<<34` 编码。**行为变化**：单进程可铸的运行期号上限从 2^34−1 降到 2^33−1。只对新生成的工程生效。
  - **先红后绿**：game-demo `TestSequenceStaysBelowTheCellWorldBirthBit` 修前 `runtime id 0x80fa200000000 carries bit 33: it lands in the CellWorld birth range of sid 1000`；monster `TestMonsterIDSequenceStaysBelowTheCellWorldBirthBit` 修前 `monster … (unique 0x80fa200000000) carries bit 33`；修后都通过。monster 模块场景 26 → 27。

- **修复：块覆盖扇出时超额暂缓的对象永远到不了客户端**（framework/sync/entitysync/policy，2026-11-14）：会话持有数到 `Limits.MaxObjects` 后，Manager 暂缓新对象并通知 Interest，Interest 按通知数把空间视野上限减一、让最远的成员离开。最远的成员同时经块覆盖（或关系视野、别的空间视野）被看见时，它离开这个视野后仍被订阅，会话里没有空出位置；冷却到期上调即撤掉收紧、Manager 每秒再通知又只减一，循环不收敛（nest-game `OBSERVED_BLOCKS=4` 三次都缺同一个对象）。现在收紧一直往下减，直到离开的成员里有足够多不再被这名玩家的别的来源持有（真正腾出位置）或上限到 0；没有别的来源时与原来一步相同。契约见 ENTITY_SYNC“超额降级”。
  - **先红后绿**：`TestInterestTightensPastMembersHeldByOtherSources`（块覆盖 / 关系视野两个子用例）修前客户端停在 `[1 2 3 1001]`、暂缓 1；变异 3 条（任何离开都算腾出、只认块覆盖为别的来源、只减一步）均变红，每步多减一个的变异由既有收紧用例抓住。nest-game 同参数修前红（1 次原样、2 次带诊断日志），修后 3/3 通过；`spread`、`concentrated`、`concentrated + OBSERVED_BLOCKS=4` 各 1 次通过。夹具核对（`Interest.Seen` 的全部来源）不变。
- **game-demo 演练与机器人覆盖：登录、改名、两个 game 互相入会、合服**（demo / scripts / wiring/sidmerge，2026-11-14 与“game-demo 接入登录链路的边界”）：
  - **改名进了机器人**（#87）：缺省场景在 `scene_expect` 之后加 `profile_rename`（请求 `" rn<玩家号> "`，存下的名字必须去掉首尾空白）、`profile_rename_refused`（17 个字符必须答 `profile_name_long`）、`profile_name_expect`（本人同步视图里的名字变成存下的那个）；离线用例 `cmd/loadtest/profile_rename_test.go`；真实进程上 `scripts/test-demo-login.sh` 的四轮缺省场景都跑（game 日志 `profile: rename completed name=rn100001` 等）。
  - **握手之后三步的离线场景**（#100 b）：`TestPortalRobotAfterTheHandshake` 对着按脚本应答的游戏服跑 `-login portal` 的 `enter_game`：告知要新建 → `EnterCreate` → `EnterGame`、告知不用新建只发 `EnterGame`、告知带码不再发请求、告知没来当作新建且 `enter_created` 也算过、`EnterGame` 带码失败，玩家号取自 `EnterGame` 的应答。
  - **登录演练做成脚本**（#100 a）：`scripts/test-demo-login.sh`（私有依赖）生成 game-demo、端口整体平移、`make dev-run` 起 11 个服务并自动登记、curl 三步（推荐服、平移后的地址、新号 role 为空、`enter:` 票据；开发渠道；错凭据 560102）、机器人 `-login portal` 与总线登录各跑缺省场景与 `alliance_offline_join`，最后把 game 1000 换成 Game Ingress 接法、起独立 Gate（`scripts/testdata/demo-drill/{ingress,gate}.go.txt`），机器人经 Gate 再跑整个缺省场景的两种登录。私有环境两次实跑全绿（Gate 段一次跑 alliance_offline_join、一次跑整个缺省场景），0 条 ERROR 日志。
  - **两个 game 互相入会**（#110）：机器人新旗标 `-identities name=sid@addr`（`login_as` 的身份在自己的 sid 上建角、连自己的 game）与场景 `alliance_cross_join`；离线用例 `TestIdentityRoutesPutEachIdentityOnItsGame`、`TestCrossJoinActions`；真实进程用例 `TestAllianceE2ERobotCrossGameJoin`（`scripts/test-alliance-e2e.sh` 缺省集合，总线与 `ALLIANCE_E2E_ROBOT_LOGIN=portal` 两种登录都实跑通过，两个 game 各服务 6 次进入）。
  - **合服演练做成脚本**（#128）：`scripts/test-demo-merge.sh` 重做 2026-10-20 的两服演练并补两段：game 1000 冷加载 `sidmerge` 拷进 `<工程>_1000` 的原服 1001 Player 文档（v1.47 起 dbscope=sid）并写入（背包 10 → 15、B 里 `_version` 3 → 5 / 4、A 的归档不动），原服 1001 的角色经独立 Gate 进到 1000，并经登录入口（portal）三步拿 1001 的进服票据（清单标 `merged_into: 1000`、角色承载在 1000、地址给 1000 的），在 1000 上嵌入 TCP 与经 Gate 各握手一次（EnterStatus 为能进、不用新建，进到原角色、背包延续）；其余（wal-drained、migrate 与重跑幂等、merge-server、误启动 A 被拒、revert + unmerge 后回到 A）照旧。
  - 机器人 11 条变异（不等告知、忽略告知的码、恒新建、改名应答不比对、拒绝时接受成功 / 任意码、视图名不比对、身份 sid / 地址不生效、入会读回不比对成员数 / 联盟号）均变红。
  - **修复：alliance-e2e 夹具在 984f426d 之后全栈起不来**（scripts/testdata/alliance-e2e）：夹具要求每个服务的配置都有 `remote_entity.snapshot_l2_key_prefix`，只有 game / alliance 有，`fullStack` 起 account 就 `Fatalf`；又因为 `derive` 在持锁时被调用，`Fatalf` 之后清理要同一把锁，用例挂到 60 分钟超时。修前 `TestAllianceE2ERobotOfflineJoin` 红（`account: remote_entity.snapshot_l2_key_prefix not found in the generated config`，进程挂住），修后绿。
  - **文字修正（行为不变）**：`sidmerge revert` 的 `new_in_target` 数的是 B 的按 sid 分库里不在清单上的全部文档（B 合服前自己的也算），注释与 PLAYER-MIGRATION §6.2 原写“合服期间新产生的”；业务合并清单的 World 单例补上 dbscope=sid 时 World(A) 被拷进 B 的库、没人加载、定时不触发。
- **修复（demo）：机器人的同步解码不认建筑**（demo `game/clientsync`，2026-11-14）：`clientsync.DecodeFields` 只认 player / monster / scene，开地形的场景把站着的建筑放进主视野之后，`cmd/loadtest` 的场景观察与无缝演练的客户端遇到建筑帧报 `unknown sync namespace "building"`、整条连接按失败处理。补上 `building`（`UnmarshalSyncBuildingDao` + `Values`）。红：测试客户端对建筑帧同样调一次 `DecodeFields` 后 `TestBuildingsReachAnotherClientOverRealTCP`、`TestBuildingsTakeMainViewPlacesLikeAnyoneElse`、`TestBuildingsAtTheTerrainMainViewScale` 红；补上后 `^TestBuildings` 全绿。无缝演练第一次放建筑时由它发现。

- **测试：开地形的无缝演练加放建筑一步**（scripts/testdata/seamless，2026-11-14）：`ROOST_SEAMLESS_TERRAIN=1 scripts/test-seamless-demo.sh` 的最后一步 `terrain_building_view`：连在只做 Base 的 1004 上的玩家在格 A 的块 (1,0) 放一座小屋（1004 转发给 A 执行），连在 A（1001）上的玩家主视野 63ms 内收到 create（锚点 105, 45），拆除后 34ms 收到 remove；连在 1002 / 1004 上的玩家没有持有（§27.6 建筑副本，只记录不断言）。私有环境（mirror-local，偏移 28000）真实多进程跑通全部 7 步。变异：生成工程里删掉 `attachBuildings` 的 `SetBuildingCommitted` → 这一步红。
  - **演练夹具：崩溃重启那一步的账本断言跟上转发编辑**：P5 起分区场景的笔刷一律经 Base 发号、再由格在另一笔事务里执行，kill -9 落在两笔之间时账本比块多一（这一轮第一次实跑原文：`after the restart pB2's ledger says 6, the burst chunk is at {owned true v5 …}; the last answered seq was 5`）。断言改为块版本等于 LastSeq 或少一，少一时照客户端规则用同一序号重发、要求格执行并追上；之后的重发答 Duplicate 不变。之后两次实跑都没有落进这个窗口（`issued_not_applied_resent: false`），新分支没有被实跑覆盖。

- **测试夹具：game-demo 主视野超额用例等超额放宽补满**（demo，2026-11-14）：负载下确认（8 个 `yes`、`GOMAXPROCS=2`、`-race`，生成的 game-demo 跑 `TestTheGameScaleMainViewHoldsTheNearest128 -count=300`）：15e08d66 之前的夹具 22/300 红（13 次是当初的原文“0 ever deferred”，另有“只持有 107 个”“丢近留远”与“161/164”）；15e08d66 的夹具 3/300 红，全是新的一种——超额那一档安定时玩家只持有 159～162 个（不是 164）、没有对象在等。诊断用例确认这是超额降级的放宽规则（D17）：负载下同一批 pair 在收紧结算前被再次暂缓，每条通知把上限减一，上限落到边界以下；一个冷却期（≥1s）后放宽上调，1.3s 后全部恰好 164。`flushOverCrowd` 在原来的两条之外再等“每名玩家恰好持有上限、没有对象在等、日志清空”（每 50ms 一次 Flush，至多 40s，最长冷却 32s），三处调用（主视野游戏尺度、默认尺度、开地形的玩家上限）都改；之后的断言不变（恰好上限、留最近、不断开）。改后同条件 0/300。变异：收紧每条通知减 2 → 用例红。非 `-race` 300 次新旧夹具都 0 红。只改测试。

- **测试：邮件端点经 NATS 上的 BusClient 调 Redis 存储的 mail 服务**（modules/mailbox，2026-11-14）：新增模块真实依赖档 `game/controllers/mailbox/mailbox_real_integration_test.go`（`-tags integration`，`ROOST_MAILBOX_IT_NATS_URL` / `ROOST_MAILBOX_IT_REDIS_ADDR`），走生成工程同一套装配（`wiring/nats.NatsMod`、`wiring/mail.ClientMod` / `Mod`），core 与 jetstream 两种 RPC 传输：答复超时（请求已生效）后重试、确认答复超时、服务停机与重启、jetstream 实例断开后 broker 重投给另一个实例，每封附件恰好到账一次。`scripts/test-demo-generated.sh` 运行，根包 `TestGeneratedProjectRealDependencyTestsHaveAnEntry` 钉住。私有环境（mirror-local）上 core 4.6s、jetstream 6.5s 通过；变异 2 条（不断开实例 A 的连接 → 没有重投；确认失败时归还预留并答错误 → 确认答复超时那一步红）。

- **玩法夹具：回合 PvP 的回合超时经房间持久定时器自动推进**（scripts/testdata/turn-pvp，2026-11-14）：`test-turn-pvp-generated.sh` 对 GameRoom 跑 `roost add timer`，夹具覆盖生成的示例回调（`timer_handlers.go.txt`）与开局 handler（`handlers.go.txt`，`run.sh` 优先用玩法自己的 handlers）；开局登记一个回合定时器，到期回调按新增的 `rules.State.Timeout` 消费当前回合，期限后移时续期、终局结束。新场景 `TestScenarioTurnTimesOutByTheRoomTimer`（真实驱动循环）：到期前 1ms 不消费、到期自动消费、按旧修订号的行动被拒、行动后旧触发不提前消费、到新期限消费并终局、定时器清空；场景数 9 → 10。变异 2 条（期限后移时不续期、开局不登记）都红。持久恢复（真实 DataEngine 重启后补触发）未做，见手册。

- **测试：activity_world 的自带场景不再读工程配置表**（modules/activity_world，2026-11-14）：新生成工程（`-template game`）装上 activity_world，按 README“复用方式”加一行逻辑号（`activity_scope.csv`）与一条 `Scope=world` 的活动（`activity.csv`）并 `roost generate` 后，`roost module verify activity_world` 2/4（`TestWorldActivityEmptyConfigurationDoesNothing`、`TestWorldActivityFailureLeavesNoActivation` 读到工程的活动，Pulse 答出一期）；场景改为装载自带的空 `activity` / `activity_scope` 表（按生成代码的名字、文件与键登记，结束时换回缺省 Store 与配置快照），换表后 4/4、换表前 4/4。只改模块场景，不改运行代码。

- **生成配置：Remote 的 Redis 键默认带工程前缀**（wiring/remoteentity、codegen，2026-11-14）：`remote_entity.snapshot_l2_key_prefix` 的生成值由空改为 `roost:<工程名>`。原来为空时 L2 快照键与路由键（`remote_entity:snapshot:*`、`remote_entity:route:*`）没有工程前缀，两个不同名的工程共用一个 Redis db 时互相覆盖（第 3 批真实进程演练里 alliance 进程一直报“同一快照版本内容不同”，换干净环境后消失），与 demo/README“不同名工程可以共用一套环境”不符。运行期契约不变（空值仍表示不带前缀）。已生成的工程重新生成配置或手工加上这个键；改正在运行的部署的前缀要整体重启。回归 `TestGeneratedRemoteEntityKeysCarryTheProjectPrefix`（改回空值时红）；alliance-e2e 夹具改为不论原值整行设置该键。

- **生成器与模块的遗留一批**（codegen / modules，2026-11-14）：
  - **`roost module verify` 只数顶层场景**（#92）：`verify.pass` 定为顶层测试数，`t.Run` 的子测试不另算；任何一层的 `--- SKIP` 仍算跳过。唯一用子测试的 rehome 由 46 改为 44。
  - **`-template game` 缺省带 Player 的主 DAO**（#58）：新工程有 `db/def/player.go` 的 `PlayerDao`，模块安装不再列这条前置；照旧再跑 `roost add dao Player --entity Player` 只报已有、不改文件（同一 DAO 已接在该实体上时）。
  - **嵌套类型的 nil map 往返不再改形状**（#60）：`null` 读回仍是 nil、再写仍是 `null`（原先变成 `{}`）。只改嵌套结构体的读回，顶层 map 本来就稳定。
  - **模块场景补用例 / 去掉对工程配置表的依赖**：stamina 免费补满（#78，25 → 26）、mailbox 等结果超时而已提交的领取（#83，32 → 33）；purchase+bag、bag+gm 的场景装载自带道具行，工程换表后不变红（#104）。
  - **Nest 生命周期用例与生成物同步**（#199）：handler 内新建的生命周期用例改用 `wiring/entitylifecycle.Lifecycle[T]` 的逐条同形测试副本，`TestEntityLifecycleTestCopyMatchesWiring` 守卫两边一致；`GetOrCreate` 的“没有记录”改按加载器契约的 `entity.ErrAuthorityEntityNotFound` 判断（DataEngine 下行为不变）。
  - **金样**：`client/spec/dao-collections.json` 跟上 578fa31f 起增量不带实体 ID（`dao-golden-runtime.sh` 的 `TestTrackedSyncChanges`）。
  - **nest-game 压测夹具**：`ROOST_NEST_GAME_HEARTBEAT_DELIVERY=batch|dispatch`（#15）；独立 Gate 可叠 `SELF_SYNC=1`（#45）；场景 Sync 的 `ROOST_NEST_GAME_LAYOUT=concentrated`、`ROOST_NEST_GAME_OBSERVED_BLOCKS=N` 与首错定位（#178）。`OBSERVED_BLOCKS=4` 短测发现的不收敛已修（见本节“块覆盖扇出时超额暂缓的对象永远到不了客户端”）。对照测量等机器空闲。

- **测试：独占模式 Remote 心跳在转移时的真实 Mongo 故障注入**（gameplay/movement，2026-11-14）：新增 `TestRealRemoteExclusiveTransferDuringAMongoFault`（`-tags integration`，要 toxiproxy）。旧 owner 的 Mongo 经本用例自建的代理直连主节点，三种故障时刻：转移前断开（确定未改、旧 owner 照常推进）、CAS 发出时断开（结果未知，旧实例冻结在 Recovering、零推进，恢复后解冻）、CAS 生效而回程超时（新 owner 立刻能写，旧实例冻结、恢复后被 fence）；都断言新 owner 拥有之后旧 owner 零推进。`realRemoteManagers` 抽出按 sid 换 Mongo 客户端与配置的 `realRemoteManagersWith`。变异“结果未知按未改处理”变红。独占模式不经 Redis，只注入 Mongo 故障。没有行为改动。

- **测试夹具：SLG 联盟 Remote 交接先退出共享再转移**（scripts/testdata/slg，2026-11-14）：`TestSLGAllianceRemoteDelivery` 在共享模式下直接 `TransferRemoteOwnership`，期望旧 owner 写入被拒；按 REMOTE_ENTITY“多写者：本地副本与权威”，共享模式下每个进程都能写，转移不撤销其他写者，2026-11-04 起 `Fenced` 的旧实例由写准入从权威重载后照常写，所以 20/20 失败（`old owner kept writing after transfer`）。夹具改为先 `LeaveRemoteSharedMode` 回到独占、再转给 2001（独占转移把旧实例 fence），断言改为退出共享与转移后都独占、代际前进。只改夹具，没有框架行为改动。修后私有隔离环境 `ROOST_SLG_REAL=1 scripts/test-slg-generated.sh` 全部通过；旧夹具同环境复现红。

- **测试：LevelComponent 持久模式的真实 Mongo / WAL 进程崩溃恢复**（gameplay/level，2026-11-14）：新增 `TestRealMongoLevelComponentRecoversFromACrashFromTheWAL`（`-tags integration`）：写子进程（正式 DataEngine Runtime + Nest，waves 定义）推进到第二波后拦住投影、再提交一笔只在 WAL 里的击杀，被 SIGKILL；恢复子进程回放 WAL，冷加载出的组件状态与崩溃前最后一笔提交后一致，随后结算并关闭。变异 2 条（恢复时丢 WAL、恢复时丢计时器）均变红。没有行为改动。

- **测试：共享模式两个真实进程交替写同一 Remote 实体**（scripts/testdata/remoteflow，2026-11-14）：新增 `TestGeneratedRemoteSharedEntityTwoWriterProcesses`，两个子进程（sid 1000 / 1001，各自正式装配）经 stdin 命令交替 8 笔写：每笔写后的本地值是此前全部写的累计（写准入先按权威换掉落后的本地副本），Mongo 权威版本 8、终值为各笔之和。变异“不换落后副本”时第三笔写版本冲突、用例红。没有行为改动。

- **测试：常驻实体的刷新与换服中止后的载回补真实副本集用例**（framework/dataengine/engine，2026-11-14）：新增 `TestRealMongoResidentEntityRefreshAndReloadAfterAbortedHandOff`（`-tags integration`），正式 Nest + 文件 WAL + 后台投影 + 真实 Mongo 副本集：运维卸载被拒、人工修库后 `RefreshEntity` 换成库里的状态并接着写、`HandOffEntity` 后另一个写者推进文档、`Release` 立刻载回那个版本（不等第一次访问）并接着写，投影器不 fence。真实 Mongo 用例的装配抽成 `newRealMongoUnloadFixture`，与 `TestRealMongoEntityHandOffThenAnotherWriterThenRelease` 共用。变异 2 条（Release 不载回、Refresh 不载回）均变红。没有行为改动。

- **修复：handler 里新建未声明的 Remote 托管实体被本地投影写成普通文档**（framework/nest，2026-11-14的 in_handler 用例发现）：消息声明了另一个 Remote 实体（所以带 Remote 批次）时，handler 里新建一个没声明的 Remote 托管实体，`CaptureEntities` 只看“消息带不带批次”，新实体的 DAO 没被批次认领，由本地投影以 `{_version,_last_tx,_schema,value}` 写进 `remote_*` 集合，没有 Remote 信封与所有权，回复成功。现在判据是“本消息的批次包含这个实体”（`remoteBatchCovers`，与 Remote 删除准入同一处），不在批次里时返回 `nest.ErrDurableRemoteWriteUnsupported`、撤销发布、整条事务回滚（与 `Cast` 拒绝未声明 Remote 目标同一结论，契约见 REMOTE_ENTITY“handler 内只能持久写本消息声明的 Remote 托管实体”）。**行为变化**：原来能“成功”的这种写法现在失败；Remote 托管实体要由以它为声明目标的消息写，或在 Nest 之外新建。
  - **先红后绿**：nest `TestCreateInHandlerRefusesARemoteEntityTheMessageDidNotDeclare` 修前新建返回 nil（两种子用例都红）；变异 3 条（判据恒假、恒真、去掉捕获失败记录）均变红。真实依赖 `scripts/test-remote-generated.sh`（共享隔离 Mongo / Redis / NATS）修前 `in_handler` 红、修后全套 `^TestGeneratedRemote` 通过。验证：nest、remoteentity、dataengine、entity `-race` 整包。
- **game-demo 与客户端的遗留收口**（demo / client / cellworld 测量，2026-11-14，第 3 批）：
  - **行为变化（demo，玩家离开本进程）**：闲置卸载与换服交出（`playerEvictor`）对仍在内存里的玩家先跑新 handler `LeaveScene`（`game/handler/leave_scene.go`，`MapBasic.Leave` 的 SaveOnLeave），最后的位置写进落库字段，不再只靠 10 秒一次的周期落库；这次保存失败时卸载保留驻留记录、换服在“离开”这一步中止。断线不离开地图。回归 `TestLeavingTheProcessSavesTheLastPosition`（关掉保存时 `saved position is {0 0}, want the last one {560 500}`）。
  - **行为变化（demo，换服交出）**：开了地形时玩家的编辑账本 `TerrainEditor`（全局库）与 Player 一起 `HandOffEntity`、一起撤屏障。修前源服内存里留着旧账本，玩家换回来后按旧版本写回，投影版本冲突致命（验收 agent 在真实 Mongo 上复现：`fatal projection version conflict: main/terrain_editors/… expected=4 next=5 stored=6`）。回归 `TestTerrainEditLedgerRealMongo` 的换进程子用例（真实 Mongo）。
  - **行为变化（demo，换服前检查）**：坐在本进程某一局 lockstep 对战里的玩家申请换服与离开时都答 `rehome_refused`（`battleManager.Seated`）；`PlayerOwners.Resident` 不再认迁出表里的玩家，离开中的玩家不会被本进程撮合进新的一局。匹配票据与副本 run 不拦（理由见 `rehome_checks.go`）。
  - **行为变化（demo）**：`Player.PublishSyncDirty` 改取客户端同步掩码（生成的 `TakeEntitySyncChanges`，与提交观察者同一份），模块写入（背包）发过之后不再随下一次 `PublishSyncDirty` 重发；服务间同步的掩码不再被它取走。闲置清扫认 `lifetime=resident`：Player 声明为常驻时不卸载、不离场景（`EvictPlayer` 在离场之前答 `ErrEntityResident`）。
  - **新增（client/unity）**：`RoostSceneTime`，场景时间域的 Unity 适配（每帧经 `SceneTimeDomain` 推进场景时间，给出 `NowNanos` / `DeltaSeconds`）；.NET 测试工程链接正式源码跑 `TestUnitySceneTime`。Unity Editor / Player 未实跑。
  - **行为变化（demo 机器人，lockstep 战斗）**：`cmd/loadtest` 的 `battle` 每帧输入改为不等应答（`Session.Notify`）；开房的第一条输入、关键帧哈希与追帧请求仍等应答。修前每帧等一个往返，toxiproxy 200ms ± 100ms 延迟下四个机器人都在第 10 帧左右被答 `battle not found`；修后 256 / 64 / 4 / 2 KB/s 与 200ms ± 100ms 下战斗都打完，1 KB/s 下帧流超过链路、最后的哈希晚于收尾窗口（链路容量）。回归 `TestBattleInputsDoNotWaitForTheirAnswers`。
  - **修复（demo 机器人，portal 登录）**：`-login portal` 的机器人建盟不再被拒为“联盟名无效”：两条登录路径都经 `adoptPlayer` 写 `player_id` 与 `alliance_name`（portal 路径原来写旧键 `guild_name`）。真实进程（mirror-local、十一进程）bus / portal / `alliance_offline_join` 各 2 个机器人通过；`test-alliance-e2e.sh`、`test-seamless-demo.sh`（含 `ROOST_SEAMLESS_TERRAIN=1`）在新认证器下全部通过。
  - **测试**：`scripts/perf/sync-business.sh` 加 `ROOST_SYNC_SCHEDULE=on_change`（生产接线：Nest 提交观察者 + on_change 场景与按类型例外），并修夹具对 profile 模块的编译失败（等级 / 经验已移进嵌套状态，修前两种口径都编译不过）；性能对照未跑。
  - **测试**：`flushOverCrowd` 等到 Interest 日志也清空（负载下政策阶段预算停止时旧条件误判稳定）；转发编辑用例按客户端规则重发到有结论（负载下 300ms 期限答 Unknown 是正确行为）；为地形 P5 三项未杀死的变异各补用例并全部变红；`TestCellWorldMeasure` 加 `ROOST_CELLWORLD_PERF_SCALE=game`（游戏尺度分区视野的成本对照入口，测量未跑）。
  - **生成物**：已生成的 game-demo 工程需重新生成（新增 `game/handler/leave_scene.go`、`cmd/loadtest/battle_client_test.go`，`cmd/loadtest/main.go`、`playerowner.go`、`rehome_checks.go`、`battle.go`、`terrain.go`、`service.go`、Player 的 `entity.go` 有改动）。

- **测试：`TestInterestShrinksAFullSessionToTheNearest/async` 偶发失败已定位为用例的时序假设**（framework/sync/entitysync/policy，2026-11-14）：异步模式的应用线程在第一条事实到达时就走第一步，可能只取走用例还在逐个 `Show` 的前半段；前半段先结算、Manager 按它暂缓，收紧时按通知到达时更大的可见数去减，停在比会话放得下多一个的上限上，要等 Manager 1 秒后的重新通知才收敛（异步模式的近似语义，行为不变）。用例的 `flush` 在结算前先把已登记的事实全部应用（`stepApplier`，与 `flushInterest` 相同）。修前 CPU 满载（10 核上 16 个 `yes`）下 `-race -count=500` 定向失败 36 次；修后 8 个 `yes` 500 次、16 个 `yes` 1000 次、8 个 `yes` + `GOMAXPROCS=2` 500 次全部通过。没有框架行为改动。

- **Entity Sync：传输 `ErrRetryLater` 不再整轮作废，下一轮从被拒的会话开始**（framework/sync/entitysync，2026-11-14自身视图第 4 条、自身视图整轮重试放大演练的冒烟观察；维护者 2026-11-14 决定 D1 合入）：
  - **行为变化**：传输对某个会话返回 `ErrRetryLater`（进程驻留预算耗尽、接入层未就绪等）时，本轮从这个会话起仍不再推送，但只作废“被拒及其后未尝试的会话本轮内容里出现的 subject”（保留脏状态、下一轮重新捕获），已经交付给每个拿到它内容的会话的 subject 照常提交；收到被作废 subject 内容的会话下一轮改收它的全量（原来是本轮全部准入会话的全部内容）。下一轮没有冷创建计费的会话从被拒的会话开始按 ID 轮转（原来每轮从最小 ID 开始，2026-09-27 接受的 C29 语义随之改变）。Flush 仍返回包了 `ErrRetryLater` 的错误；传输接口与线格式不变。
  - **原因**：整轮作废时，一轮的“已准入会话重收的全量 + 其余帧”超过预算后放大自我维持：每轮在同一位置被拒、前几个会话每轮重收全量且版本从不提交、后面的会话一帧也收不到。
  - **先红后绿**：`TestRetryLaterUnderAResidentBudgetStillCommitsEverySession`（20 会话、一轮放得下 3 个全量）修前 12 轮全部重试、没有一个会话的内容提交过，修后第 7 轮起每轮提交；`TestRetryLaterStartsTheNextTickAtTheRefusedSession`（12 会话、每轮只接 3 帧）修前会话 4～12 一帧也收不到，修后间隔不超过 ⌈N/k⌉ + 1 轮；两条都按客户端基线逐帧核对增量。变异 5 条（改回整轮作废、去掉轮转、只作废被拒会话、不为收到被作废内容的会话改发全量、不把被作废的 subject 放回 pending）都红。
  - **演练**（`TestSelfSyncResidentBudgetRetryDrill`，100 玩家、全量约 4 KiB、20Hz、10 秒，同机修前 / 修后）：预算 16 KiB 提交 0 → 167 / 200 轮、每个已提交轮字节 2544914 → 5507（缺省预算 5076）；64 KiB 提交 31 → 197 / 200、432907 → 5122；20 玩家 16 KiB 0 → 194 / 200。合入后同参数复测：16 KiB 171 / 200、64 KiB 200 / 200。
  - **剩余代价**：共享 subject（AOI 里被很多人看到的对象）只要有一个订阅者本轮没轮到，这一轮它的捕获就作废，已收到它的会话下一轮改收它的全量。验证：entitysync / policy / wiring/selfsync `-race`，entitysync 的下游包与 `GOWORK=off go build ./...`。

- **CellWorld witness 按区块合批、对齐全量刷新相位；复制缺口按对象 / 观察者修复**（cellworld，2026-11-14）：
  - **升级要求**：内部线上格式 v11 → v12（新增 `replicaReset` 请求体），不兼容旧节点，先停旧再起新。
  - **合批与相位**：Cell 按观察者所在的刷新区块（边长 2 × ViewRadius）排序后按 Base 合批；成员表全量刷新除了满一个 `ReplicaRefresh`，也在区块相位边界触发（同块观察者同拍刷新，强制全量的成员在一条消息里只编一次）。全量间隔仍不超过 `ReplicaRefresh`，整份视野自包含不变。
  - **按缺口修复**：有缺口的消息只拒绝解不出的部分——增量对不上的对象删出接收缓存、引用它的视野不交付（成员表照常推进），成员表对不上的观察者不交付；其余视野照常交付。接收方只请求发送方忘掉这些对象与观察者的基线，同一对象 / 观察者每个刷新窗口最多请求一次（原来是整个 peer 清空基线、全部退回全量，Robot 复跑里丢包 → 缺口 → 全量风暴反复）。
  - **先红后绿**：`TestReplicaLossResetsOnlyWhatItCovers` 修前丢一批后 256 个全量（这一批成员 64）、修后 64；`TestNearbyObserversRefreshTogether` 修前 4 个刷新周期 1280 个全量、修后 256；`TestWitnessesGroupObserversByArea` 修前按 ID 交错。变异 9 条（整 peer 重置、保留坏基线、不完整视野不推进 / 照常交付、去掉相位、按 ID 排序、忘基线不含观察者、去掉请求限频）全部变红。
  - **测量**（4 Cell，1000 + 9000，同机交替各 2 轮）：全量条目 / s 约 195k → 111k（−43%），Cell 出站 34～35 → 22～23.5MB/s（−34%）；Base 回调占用与 Witness P99 随宿主机负载波动，未据此宣称达标。见 docs/performance/CELLWORLD.md。验证：cellworld `-race` 整包。

- **CellWorld 千人档两处实现开销**（cellworld / sync policy / spatial，2026-11-14，千人容量排查）：行为不变，只减 CPU 与分配。
  - **Base 续活锁争用**：`feedMirrors` 每份视野逐个 `Mirrors.Touch`（千人档约每秒百万次，Nest 快池多个 worker 抢同一把锁），改为新增的 `policy.Mirrors.TouchMany` 整份一次加锁、只对未命中的逐个 `Apply`。5% 档 Base profile 里 feedMirrors 由 10.08s 降到 1.35s（30s 窗口）；`BenchmarkMirrorRenewView`（9000 个 mirror、64 对象视野、并行）6.65µs → 0.66µs。
  - **Cell 区域心跳算 witness**：`QueryRadius` 每个观察者建去重 map 再排序、`seen` 逐个追加扩容、截断时 `sort.Slice` 每次比较重算距离；改为新增的 `spatial.BlockIndex.AppendRadius`（复用缓冲，不建 map）、按 (距离, ID) 排序复用的候选、每份视野只分配一次结果。截断时距离相同按 ID 取（原来是不稳定排序的任意次序）。`BenchmarkRegionWitnesses`（250 观察者、3100 对象）8.44ms → 4.27ms（−49%），12.5MiB → 2.8MiB、8733 → 1704 次分配；4 Cell 测量里区域拍 p50 约 10～13ms → 5～6ms。
  - **未解决**：Witness P99 ≤ 50ms 仍未稳定达标；主因是 Base 单个 NATS 订阅回调串行解码（全量刷新帧占状态条目八成以上）与本机超载，见 docs/performance/CELLWORLD.md。验证：spatial / sync policy / cellworld `-race` 整包，`infra/base`、`framework/sync`、`gameplay` 与根包测试。

- **独立 Gate 慢链路纯追帧页的演练入口**（wiring/gate，2026-11-14能力表 Lockstep“独立 Gate 慢链路上的纯追帧页”）：新增 `TestRealGateLockstepCatchupOverASlowLinkDrill`（`-tags integration`，要 `LS_DRILL_RATES`、`ROOST_DATAENGINE_IT_TOXIPROXY_URL` 与私有 NATS），与 2026-10-20 夜间补测第 10 项嵌入 TCP 演练同一参数（8 席、50 B 输入、30Hz、下行限速），经真实 Gate + Game Ingress；报服务端追帧结束、客户端回到头部、与“积压 /（链路 − 每秒新帧）”之比、Gate 是否关连接。没有行为改动。
  - **验证**：私有 NATS + 私有 toxiproxy 上 300 帧冒烟：不限速 368ms 回到头部；256 KB/s 568ms、比值 1.10，连接不断、回到实时后帧流连续。3000 帧、256 / 64 KB/s 的正式测量未做；真实移动网络不在本机范围。

- **自身视图整轮重试放大的演练入口**（wiring/selfsync，2026-11-14第 7 条）：新增 `TestSelfSyncResidentBudgetRetryDrill`，只在 `ROOST_SELFSYNC_RETRY_DRILL=1` 时运行。真实嵌入 TCP + 正式装配的 Manager，全量比增量大（`DRILL_FULL_PAD`），预算可压到触发点（`DRILL_BUDGET` / `DRILL_MAX_PAYLOAD`），报 Flush / 重试 / 提交次数、全量与增量帧数和字节、`push_refused{retried|closed}`、丢失会话；断言只有不变式（不关连接、不丢会话、客户端基线不坏）。没有行为改动。
  - **冒烟观察（已确认，方向待维护者决定）**：预算 16 KiB、全量约 4 KiB 时，20 或 100 个一直在读的玩家 10 秒 200 轮全部 `ErrRetryLater`、0 轮提交，每轮前 3 个会话重收全量、其余会话一帧也收不到；预算 64 KiB / 100 玩家时 60 轮重试 3 轮、每轮字节约为缺省预算的 1.8 倍。即一轮的“重收全量 + 其余帧”超过预算后放大自我维持，不只是“延迟上升”。证据与命令见 impl/04-sync §2C。独立 Gate + self_sync 重档夹具仍没有；重档参数下的测量未做。

- **嵌入 TCP 出站驻留预算的停读演练**（infra/network/gateway，2026-11-14的“停读客户端 / 更高推送量下是否够用”）：新增 `TestOutboundBudgetDrill`，只在 `ROOST_TCP_BUDGET_DRILL=1` 时运行（测量入口，参数见 [GATEWAY](docs/framework/GATEWAY.md)），报驻留峰值、`budget_exhausted`、溢出 / 写期限关闭与健康连接收到的帧；断言只有不变式（峰值不超预算、计数与推送端一致、健康连接不被关）。没有行为改动，没有加 Gauge（维护者已定）。
  - **验证**：小规模冒烟（20 健康 + 10 停读、64 KiB 帧、预算压到 4 MiB）峰值 4129776 字节不超预算、拒绝计数一致；变异自检去掉预算的比较后峰值 20321120 字节，用例红。缺省 256 MiB 在 1000 健康 + N 停读、更高推送量下的测量未做。

- **sync-aoi 压测工具逐 tick 采样 Interest 日志积压**（scripts/perf，2026-11-14的“运行中的积压没有采样”）：测量循环在每个 tick 的 Flush 之后（计时之外）读 `entitysync.interest.log_backlog`，`server.json` 新增 `log_backlog_per_tick`（样本数、非零 tick 数、条目数分位）；原来只有 `interest_metrics` 里运行末的值。没有框架行为改动。
  - **验证**：`TestLogBacklogIsSampledFromTheInterestGauge`；变异自检（读错序列、汇总时改动样本顺序）都红；50 玩家 20 tick 的冒烟运行写出 20 个样本。16 视野诊断构建的复跑（测量）未做。

- **匹配补位在真实 Redis 与两个匹配器实例上的用例**（wiring/integration，2026-11-14）：新增 `TestMatchBackfillWithTwoMatchersOnRedis`（`-tags integration`，单机用 `REDIS_ADDR`、Cluster 用 `ROOST_REVIEW_CLUSTER`）。补位队列里房间票（Score = 空位数）+ 玩家票弹性成局，两个匹配器实例各用自己的连接与 `Store`、按相反票序提交互相重叠的票集合，玩家在匹配期间陆续排队，房间按剩余空位一轮轮挂票；断言每张票至多进一局、每局恰好一张房间票且玩家数不超过 Score、座位最终填满、存储里每张已匹配的票指向它的局。没有行为改动。
  - **验证**：单机 Redis 与 3 主 Redis Cluster 各 `-race -count=5` 通过（每次 8～17 次匹配器之间的提交冲突）；变异自检把 `Commit` 的“票必须在等待”放宽为“只拒绝已取消”后用例红（`ticket … is in two matches …`）。
  - **仍未覆盖**：用的是 party-room 夹具 `partymatch.Pass` 同一规则的副本，不经房间的进房 handler；补位吞吐没有测。

- **组同步的慢消费者、独立 Gate 用例与容量基准**（wiring/selfsync、entitysync/policy，2026-11-14）：`TestGroupsOverTCPCloseAStalledMemberOnlyAndTheReconnectGetsTheGroupFull`（停读成员只断自己、同组在读的成员收到每次变化、重连全量是最新值）、`TestGroupsOverGateRecoverAfterEveryRefusedPush`（`-tags integration`，真实 Gate + NATS，6 轮拒收各经一次重连恢复；`newGateSelfHarness` 接上 `harnessGroups`）、`BenchmarkGroupViewFlush`（房间数 × 成员数四档）。两条用例变异“会话释放时不置回未订阅”后都变红（重连后只有 `player/self`、没有 `room/room`）。只加测试，行为不变；容量数据**未测**（等机器空闲）。

- **玩家 TCP 写期限到期关闭连接时区分是哪一个期限**（infra/network/gateway，2026-11-14）：新指标 `player_tcp_write_deadline_total{deadline="write_timeout"|"send_budget"}`，关闭原因的错误文本写明 `write_timeout (5s) ran out` 或 `the frame's send budget ... ran out`，带已写出 / 总字节数；`player_tcp_write_error_total` 口径不变。`TestAWriteCutOffByTheCallerDeadlineBeforeAnyByteIsARefusal` 修前 `player_tcp_write_deadline_total{deadline=write_timeout} grew by 0, want 1`。独立 Gate 慢链路演练上两者的实测分布与纯追帧页的影响**未测**（等机器空闲）。

- **本地实体起服预加载加时间预算与数量上限**（dataengine / wiring，2026-11-13）：新配置 `dataengine.preload.timeout`（缺省 10m，最小 1s）限整次预加载，到期取消在途的查询与加载；`dataengine.preload.max_entities`（缺省 1000000）限全部 kind 合计载入的实体数。超出时 `Runtime.PreloadLocalEntities` 返回新哨兵 `engine.ErrLocalPreloadBudget`（超时同时满足 `context.DeadlineExceeded`），`dataengine.preload` Mod 让起服失败。API 变化：`PreloadLocalEntities(ctx, kinds, engine.LocalPreloadLimits)` 多一个参数（零值不限）。两个键并入生成器的 dataengine 配置段（`kitconfig_gen.go` 重新生成），不进入起步配置。先红：Mongo 卡住（列 ID 的查询不返回）时修前 `preload with a stuck Mongo did not return in 3s`；`TestPreloadLocalEntitiesGivesUpOnAStuckStoreAtItsTimeout`（枚举卡住与加载卡住两种）与 `TestPreloadLocalEntitiesStopsAtItsEntityLimit` 各自的变异（不设期限、不查上限）变红。验证：`framework/dataengine/engine` 预加载用例 `-race`、`wiring/dataengine` 整包、codegen `TestKitConfigSchemasMatchKitDeclarations` 与配置用例。

- **文档：Lockstep 历史窗口与快照预算的核对表**（guide/04-sync §6，2026-11-13）：按帧率（30 / 60Hz）× 断线时长（10 / 30 / 60 秒）核对只追帧所需窗口，按快照大小（1 / 4 / 16 MiB）× 链路（随链路放慢 256 / 64 KB/s、独立 Gate）核对钉住期限与发送预算；由缺省值推算，实测格单独标注。结论：60Hz 下缺省窗口 3600 帧不够 60 秒断线（没有余量），16 MiB 快照在 60Hz 下超过缺省钉住期限；只改文档。

- **sync-aoi 压测工具加 `-heartbeat-delivery=batch|dispatch`**（scripts/perf，2026-11-13）：心跳模式按开关设驱动的 `Delivery`（空是驱动缺省 `batch`），实际方式记进 `server.json` 的 `heartbeat.delivery`，未知值或全局循环模式下给值在启动校验时报错；说明见 HB-DRIVEN-LOAD 开关表。`TestHeartbeatDeliveryFlagReachesTheDriver` 修前不能编译（没有开关）、变异“不把方式交给驱动”后报 `driver delivery "batch", want "dispatch"`。两种方式的对照测量**未跑**（等机器空闲）。nest-game 夹具不在这次范围。

- **删除 `gameplay/terrain` 的 `Brush.ApplyIn` / `View.BrushChangesIn`**（2026-11-13，维护者选 B）：v1.43.0 为跨格笔刷按格拆分而加，跨格笔刷 2026-11-10 改为直接拒绝后仓内没有调用方。只按部分计算的入口删除，`Apply` / `BrushChanges` 行为不变；`Footprint`（Base 预扣配额）保留，原拆分用例改为 Footprint 上限用例。仓外调用方改用 `Apply` / `BrushChanges`。

- **嵌套类型字段上的 `persist` / `nopersist` / `sync` / `nosync` 生成期报错**（codegen dao，2026-11-13）：持久与同步只按 DAO 顶层字段决定，嵌套类型的全部字段随所在顶层字段整体落库、整体编进同步补丁（`sync_proto.go` 给嵌套类型生成同步消息、`template_nested.go` 生成持久路径都不看字段开关）。原来这些开关写在嵌套字段上被接受却不生效：v1.47 字段缺省“既持久又同步”后，嵌套类型里标了 `nosync` 的内部账本照样发给客户端。现在解析期拒绝，报错点名类型与字段，改法是把这部分状态拆进另一个嵌套类型、挂到单独的顶层字段上，在顶层字段写开关；嵌套字段上 `map=...` 与 `dao:"-"` 照常可用。Remote 视图里嵌套字段原来按 `nopersist` 跳过的分支随之删除（嵌套字段一律随所在字段进视图）。
  - **行为变化**：嵌套字段上写了这四个开关的定义重新生成时报错，按报错拆字段。仓内模板、模块、夹具与 `scripts/testdata` 逐个扫过，只有 `codegen/internal/dao/testdata/remoteviews` 的 `Member.Transient`（`nopersist,nosync`）一处，已删除（它原来在 Remote 视图里被跳过、却照样落库与同步）。
  - **先红后绿**：`TestParseRejectsPersistAndSyncOptionsOnNestedFields` 修前 `dao:"nosync" on a nested field was accepted; persistence and sync are per top-level field, so it would not take effect`；变异“放过 nosync”后同一用例变红。验证：`codegen/internal/dao/...` 整包。

- **常驻实体 `lifetime=resident`**（entity / dataengine / codegen，2026-11-13，维护者要求“预加载的实体要能常驻内存”，用已有标记、不加新标记）：
  - **语义**：`//roost:entity ... lifetime=resident [preload_order=<N>]` 隐含 `preload=startup`（同写也可以），起服由本服预加载载入，之后框架不把它移出内存。只从内存卸载（`Destroy(..., deleteFromDB=false)`、`ManagerAccess.Unload`、业务的空闲卸载、不带 force 的运维 `entity.unload`）返回 `entity.ErrEntityResident`，实体不受影响，记 WARN 与 `entity.resident_unload_refused_total{kind}`。
  - **允许离开内存的三处**：换服交出 `HandOffEntity`（写权连同实体交给目标服，到那里载入后常驻；`Release` 时框架立刻载回本服）、删档（`deleteFromDB=true` 准入后的收尾）、运维强制刷新 `entity.unload force=true`（新 `Runtime.RefreshEntity`：卸载后立刻从库重新载入，回答 `reloaded`；常驻实体此刻不在内存时直接载回，用来恢复预加载或载回失败的那一个）。新指标 `dataengine.resident_reload_total{kind,reason,result}`。新增 `entity.WithResidentRelease`（只给这三处用）、`entity.IsEntityKindResident`、`entity.ErrResidentDaoScope`。
  - **双重校验**：生成期拒绝 `lifetime=resident` 与 `remote=managed` / `noPersist=true` 同写、常驻实体有 `dbscope=global` 的 DAO；运行期 `ValidateEntityPolicy`（注册时）与 `ValidateEntityRegistry`（每个 DAO 必须 `dbscope=sid`）再查。
  - **行为变化**：原来 `lifetime=resident` 只是声明、可以被卸载；现在被拒绝。仓库里没有用到它的模板或模块。业务对常驻实体做空闲卸载会拿到错误，常驻实体不要写空闲卸载。
  - **先红后绿**：entity `TestResidentEntityStaysInMemory` 修前 `ManagerAccess.Unload on a lifetime=resident entity = <nil>, loaded afterwards: false`；`TestValidateEntityRegistryRejectsAResidentKindWithAGlobalDao` 修前没有报 kind 148；engine 的交出、删档、强制刷新三条修前分别报 `unload: entity: the entity is lifetime=resident ...`、`did not remove it from memory`、`entity.unload force=true = ... lifetime=resident ...`（Destroy 拦截先落地时）；生成器 `TestPreloadMarkerRules` 的两条 resident 冲突修前 `got <nil>`，`TestResidentLifetimeImpliesStartupPreload` 修前 `preload_order= needs preload=startup`，`TestResidentLifetimeMarkerConflicts` 修前 `err = <nil>`。变异 13 条，12 条变红；“Destroy 不拦”在 engine 用例里被提前拒绝挡住、在 entity 用例里变红（两层各有用例）。
  - **验证**：`-race` 跑 framework/entity、framework/dataengine/engine、wiring/dataengine 整包；codegen entity / nest / marker 整包与 roost 定向；`-template game` 探针工程 Player 标 `preload=startup lifetime=resident`（以及只写 `lifetime=resident`）build / vet / `generate --check` / `id check` 通过，装 rehome + enter 后 `module verify`：enter 29 / rehome 46 / rehome+enter 5 全过；`lifetime=resident noPersist=true` 生成期拒绝。

- **文档：全文整理**（2026-11-13，维护者要求“把框架本身的限制和目前遗留的问题区分开”）：分“框架本身的限制”（设计边界或取舍，要改需要新的框架能力或有意不做）、“遗留问题”（实现、生成物、模块、demo 或验收没做到位，含“尚未确认”的怀疑）与“已修复的历史”（每条一行结论）三部分，前两部分按领域分小节，原来按日期的审查小节拆开归类；已修复条目的原文移到 evidence/known-limits-history-20261113，被引用的旧锚点保留。只改文档，不改事实与状态。

- **组件 DAO 跟随宿主实体的 dbscope**（framework / gameplay / modules，2026-11-13，维护者选“Follow the host”）：本地实体的每个 DAO 必须与主 DAO 同一个库范围，`entity.ValidateEntityRegistry` 起服时拒绝不一致的组合（新哨兵 `entity.ErrMixedDaoScope`，托管实体照旧全部 global）。`combatcomponent.NewCombatDaoIn`、`level.NewLevelDAOIn` 带范围构造，`DbScope()` 与提交写入键的范围一致；combat、dungeon 模块按宿主（Player / Dungeon）主 DAO 的 `DbScope()` 构造。修前装 combat / dungeon 的实体一半文档在 `<库>_<sid>`、一半在共用库，不能预加载、换服不搬。先红：`TestValidateEntityRegistryRejectsALocalKindWhoseDaosMixScopes`（修前接受）、`TestCombatDaoFollowsItsHostsDatabaseScope` / `TestLevelDAOFollowsItsHostsDatabaseScope`（修前没有带范围的构造）；变异：去掉写入键的范围 → combat 用例报写入键范围 0；生成工程里把两个模块的 DAO 改回旧构造 → `registry.RegisterAll` 报 `ErrMixedDaoScope`。验证：`framework/entity`、`gameplay/skill/combatcomponent`、`gameplay/level` 整包，装 combat + dungeon 的 `-template game` 工程 `module verify` 通过。的预加载一节按“框架本身的限制 / 遗留问题”分开写。

- **本地 Nest 实体起服预加载与本地实体 DAO 缺省 dbscope=sid**（dataengine / codegen / modules，2026-11-13，维护者决定，计划 PLAN-2026-11-13-v147-layout-preload §3～4）：
  - **升级要求（不兼容，线上未部署）**：Player / World（game-demo 模板）与 room、monster、dungeon、terrain_building、terrain_chunk 模块的本地实体，以及 `add dao --entity` 新生成的本地实体 DAO 改为 `dbscope=sid`，文档从共用库搬到 `<物理库>_<sid>`。不迁移旧数据：升级前清空这些集合（或整库），先停旧进程再起新进程。Remote 托管实体（alliance、alliance_member、team、activity_world）仍是 global。
  - **起服预加载**：`//roost:entity ... preload=startup [preload_order=<N>]` 现在也可以写在本地实体上（原来只限 `remote=managed`）。生成器给持有它的服务装 `kitdataengine.NewLocalPreloadMod(registry.LocalPreloadKinds("<服务>")...)`（Mod `dataengine.preload`，依赖 DataEngine 与 Nest，在 `Service.Init` 之前跑完），生成 `internal/registry/preload_gen.go`；`project generate` 核对 bootstrap。运行期按 kind 的主 DAO 枚举本服库里未删除的文档（每页 1000、每批 16 并发），`preload_order`（即 `EntityBuilderParam.LoadPriority`，0～1000）小的先载入、同值并发、下一批等上一批结束。枚举失败让起服失败；单个实体加载失败只记日志与 `dataengine.local_preload_total{kind,result}`、留给按需加载。生成期拒绝：`preload_order` 不带 `preload`、不是 0～1000 的整数、写在 `remote=managed` 上；本地预加载用在 `nopersist` / ephemeral / runtime_rebuild 实体上、实体有 `dbscope=global` 的 DAO；没写 `service=` 而有 Nest 与 DataEngine 的业务服务不是恰好一个；写了 `service=` 而那个服务没有 nest 或 dataengine。预加载不等于常驻：框架没有冷热换出，卸载后按需加载。说明见 [guide/02“起服预加载与按服分库”](docs/framework/guide/02-nest-entity.md)、[impl/12 §2H1](docs/framework/impl/12-codegen.md)。
  - **框架新增**：`engine.Runtime.PreloadLocalEntities` / `ValidateLocalPreloadKinds`、`MongoStore.ListEntityIDs`（`mongo.FindOption.Projection` 为此新增，驱动在 Find / StreamFind 上生效）；搬档用的 `Runtime.CopyHandedOffEntity` / `DropEntityCopy`（wiring `dataengine.Mod` 同名方法，只在本进程保持实体的交出屏障时可用，一次在一个 Mongo 事务里，按 `_version` / `_last_tx` / `_deleted` 判断同一版本）；工具用的 `kitdataengine.DAODatabaseFile`（DAO 文档的物理库名，dbscope=sid 加 `_<sid>`）。
  - **rehome 模块换服搬档**：交出实体之后把玩家实体的 `dbscope=sid` 文档复制到目标服的库（覆盖旧副本），复制失败中止；提交后删源库的那几份（版本条件、失败一直重发）；中止且搬过时撤屏障前删目标副本；没经本进程搬档就归了别的服时先补搬（不覆盖，冲突记 Error 留给运维）。场景 40 → 46。崩溃窗口与前提见 [rehome README“搬档”](modules/rehome/README.md) 与。
  - **game-demo 随之改动**：赠礼 `deliver` 按收件人当前绑定的 sid 去那个服的库查他（`recipientPlayers`；原来固定读 sid 0 的库，Player 改 sid 后所有赠礼都会被当成“收件人从未进过游戏”补偿）；`cmd/sidmove players` 与 `cmd/schemamigrate` 读 `<库>_<sid>`（新增 `-sid`，缺省取配置的 sid）。合服步骤的抽样快照按 `-sid A` 记、`-sid B` 比较（PLAYER-MIGRATION §6）。
  - **先红后绿**：新功能修前不存在，红证据是变异自检（去掉分批、吞掉枚举错误、列出墓碑、不查交出屏障、忽略 overwrite、无条件删除、放过 global DAO、存储不按 sid 选库、复制到错的 sid、生成器不查 DAO 范围 / 不发 `LoadPriority` / 不核对 bootstrap / 放过多候选服务、rehome 不搬档 / 中止不删目标副本 / 补搬覆盖 / 冲突时删源档，各自让对应测试变红）。demo 赠礼：把收件人种在 Player 现在所在的 `<库>_1000` 后，原代码 `TestDeliverFindsTheRecipientInThePlayerDaoDatabase` 报 `deliver refused a recipient who has entered the game: "recipient has never entered the game"`。
  - **验证**（本地）：engine 受影响用例 `-race`、真实 Mongo 副本集上的 `TestRealMongoLocalPreloadAndCopyAcrossServers`（`-tags integration`，2500 文档分 3 页、两服隔离、跨库搬档）、codegen / wiring 受影响用例、`-template game` 探针工程（预加载两类实体 + rehome + enter）`module verify` 全部 ok、生成的 game-demo 里赠礼与 sidmove 用例。全仓 `go test ./...`、`TestDemo*` 全量、模块门禁脚本与各玩法脚本**没有跑**（玩法夹具已按 sid 库调整）。

- **变更（codegen + modules + game-demo）：game/view 接口包与 Player 组件拆分**（2026-11-13，维护者决定 §6）。只对新生成的工程生效；用旧版本生成的工程不迁移、不兼容（未上线）。
  - **新包 `game/view/`**，只放接口：模块带来 `component_<功能>.go`（组件对外的方法接口 `<X>` 与只有一个访问器的 `<X>Holder`，如 `ProfileHolder{ Profile() Profile }`），实体生成器写 `entity_<实体>.go`（`<E>Entity` 嵌入 `entity.IThreadSafeEntity`、非冷 DAO getter 与实体挂载组件的 Holder）。view 只依赖 framework、db、protocol 与 `game/actor`、`game/gameplay/attribute` 两个叶子类型包。组件接口列出 `*Component` 的全部导出方法（框架回调除外），签名用到的结构体也定义在 view、以功能名作前缀，组件包或功能包留同名别名：`view.CheckinResult`、`GachaResult`、`IdleResult`、`NamingTicket`、`ShopResult`、`CdkeyIntent`（`gamecdkey.Intent` 的别名，`ClaimKey` / `RequestID` 随类型进 view）、`PurchaseGrant` / `PurchaseReceipt` / `PurchaseGrantReward`（`purchase.Grant` / `Receipt` / `Reward` 的别名；`Grant.Validate()` 改为 `purchase.ValidateGrant(g)`，因为它要用工程错误码与平台的订单号上限）；activity 的接口加 `Rearm`。还没进 view 的方法（参数是另一个组件或实体的具体类型、结果类型在功能包里）列在 `TestModuleViewInterfacesListTheComponentMethods` 的豁免表里并写明原因；新增的导出方法既不进 view 也不进豁免表时这条用例报错（修前 cdkey checkin gacha idle naming purchase shop 七个组件的 11 个方法与 activity 的 2 个方法缺失时为红）。依赖方向：组件包、钩子、联动与 game/login → view；实体包 → 组件包，并实现 view。
  - **实体生成器**：`game/entities/` 下的实体包，每个在 view 里有 `<X>Holder` 的非冷组件在 `<实体>_gen_wire.go` 生成访问器 `func (e *Player) Profile() view.Profile`（原来的 `ProfileComp()` 照旧返回具体类型给 handler）；全量扫描（`game` 或 `game/entities`）时删掉不再对应实体的 `entity_*.go`。`project generate` 的生成前缀加上 `game/view/`。
  - **组件拆分**：actor alliance attribute bag cdkey checkin combat dungeon equipment friends gacha idle mailbox matchmaking naming profile purchase rehome rules scene shop stamina task team terrain wallet 与 enter 的组件逻辑都在 `game/components/<功能>/<功能>.go`（另有 hooks.go / rules.go / grant.go 等），宿主接口 `Owner` 只列用得到的 DAO 与 Holder；要把宿主交给钩子的组件 `type Owner = view.PlayerEntity`。`game/entities/player/<功能>_component.go` 只留组件号、类型别名、`I<X>Entity`、工厂登记与 Owner 方法；rules 的 `rules.go` 只留 `IRulesEntity` / `RulesSnapshot`。
  - 旧 → 新路径：

    | 旧 | 新 |
    | --- | --- |
    | `game/entities/player/<功能>_component.go` 的组件逻辑 | `game/components/<功能>/<功能>.go` |
    | `game/entities/player/<功能>_hooks.go` / `_rules.go` / `_changed.go` …… | `game/components/<功能>/hooks.go` / `rules.go` / `changed.go` …… |
    | `game/entities/player/enter_first.go`、`enter_hooks.go` | `game/login/enter_first.go`、`enter_hooks.go`（`gamelogin.OnFirstEnter` / `OnCreate` / `GrantFirstEnter`） |
    | `game/entities/player/profile_levelup.go`（工程自有） | `game/components/profile/levelup.go` |
    | `game/profile/rename.go` | `game/components/profile/rename.go` |
    | `with/<依赖>/game/entities/player/<联动>.go` | 登记方的组件包 `with/<依赖>/game/components/<功能>/` 或 `with/<依赖>/game/login/`（首次进入的联动） |
    | `game/lifecycle/monster_spawn.go` | 删除，monster 用 `lifecycle_gen.go` 的 `CreateWith` |
    | 配方 casual `game/entities/player/recipe_first_enter.go` | `game/login/recipe_first_enter.go` |

  - **签名变化**：所有 Player 钩子收 `view.PlayerEntity` 而不是 `*Player` / 具体组件（`OnProfileLevelUp`、`OnEquipmentChanged`、`OnWalletSpent`、`OnStaminaSpent`、`OnShopBought`、`OnCheckinClaimed`、`OnDungeonClaimed`、`OnFirstEnter`、`OnCreate`、`OnActor`、`OnAttributeGear`、`OnRegion`、`OnSceneInteract`、`OnTeamJoining`、`OnTeamChanged`、`OnMatchmakingStarting`、`OnRehomeApplying` / `OnRehomeArrived`、`RegisterPlayerRules` 的提供方），登记点从 Player 包移到发出钩子的组件包；跨组件调用经 view 访问器（`host.Wallet().Add`，不再 `Owner().WalletComp()`）；在组件类型上声明方法的联动改为函数（如 `scene.InteractObject`、`rules.Snapshot`、`attribute.CollectPlayerGear`）。matchmaking 的 `BeginMatching` / `UpdateMatching` 收 `[]*matchmaking.Component`，Player 包提供 `MatchmakingComps` 给 handler；activity 的 `PlayerCreatedAt` 是 `func(view.PlayerEntity) int64`。
  - 生成工程的 core 下限 `minimumVersions.Core` v1.45.0 → v1.46.0：v1.46.0 发版后下限没跟上，`versions.core` 缺省取最新，装完模块后 `project sync` 会把 go.mod 从 v1.45.0 升到 v1.46.0，于是 `TestModulePortalInstallsOnTheHostedAccountService` 与 `TestModuleAddDeclaresTheFrameworkServicesItUses` 的“sync 不漂移”断言失败（与目录重整、预加载无关）。
  - 留在 Player 包的：activity 的 `activity_timers.go`（方法挂在工程生成的定时器组件上，只能在实体包里声明），game-demo 的 `cell_base.go`（只剩 Player 对 `cellworld.BasePlayer` 的实现）、`saga_receipts.go`、`sync_packer.go`；wallet / attribute 在 Player 包的再导出保留。
  - **别的实体也拆**（2026-11-13，维护者：“组件的整理之前只做了 player，其他的需要都做了”）：每个实体的组件逻辑都在 `game/components/<包>/`，实体包只留接线；view 文件 `game/view/component_<包>.go`。

    | 实体 | 旧 | 新组件包 / view 接口 |
    | --- | --- | --- |
    | Alliance | `game/entities/alliance/roster_component.go` | `game/components/allianceroster` / `view.AllianceRoster` |
    | AllianceMember | `game/entities/alliance_member/guard_component.go` | `game/components/allianceguard` / `view.AllianceGuard` |
    | Room | `game/entities/room/room_component.go`、`room_join_checks.go` | `game/components/room`（`room.go`、`join_checks.go`）/ `view.Room` |
    | Room | `game/entities/room/matchroom_component.go` | `game/components/matchroom` / `view.Matchroom` |
    | Room | `game/entities/room/turn_component.go`、`turn_timers.go` 里的 `onDeadline` | `game/components/turn`（`OnDeadline`）/ `view.Turn`；Room 上留 `ArmTurnDeadline` / `CancelTurnDeadline` 与定时器登记 |
    | Monster（monster 模块） | `game/entities/monster/monster_actor_component.go` | `game/components/monsteractor` / `view.MonsterActor`（`MapBasic` / `MoveComponent` / `CreateParams` 留在实体包） |
    | Team | `game/entities/team/roster.go`（Team 的方法） | 新组件 TeamRoster：`game/components/teamroster` / `view.TeamRoster`（`module.yaml` `components: [TeamRoster]`） |
    | Alliance / ActivityWorld | `AllianceActivity` / `WorldActivity`（共用 `game/activity`） | 手写访问器 `Activity() view.Activity`，生成器按它嵌 `ActivityHolder` |
    | demo World | `game/entities/world/stats_component.go` | `game/components/stats` / `view.Stats`（定时器运行时 `timer_component.go` 留在实体包，关窗的业务见下面 ActivityPhase） |
    | demo Monster | `body_component.go`、`actor_component.go`、`cell.go` 的格心跳 | `game/components/monsterbody`、`game/components/monsteractor`（`cell.go`）/ `view.MonsterBody`、`view.MonsterActor` |
    | demo TerrainChunk | `surface_component.go`、`lots.go` | `game/components/terrainsurface` / `view.TerrainSurface`（`replica.go`、`sync_packer.go` 留在实体包） |
    | demo TerrainEditor / TerrainCellEditor | 两个 `ledger_component.go`（同名 `CompTypeLedger`） | `game/components/terrainledger`、`game/components/terraincellledger` / `view.TerrainLedger`、`view.TerrainCellLedger`；窗口规则的用例在 `terrainledger/window_test.go` |
    | demo Building | `site_component.go`、`spec.go` | `game/components/buildingsite` / `view.BuildingSite` |
    | demo Player | `map_component.go`、`cell_base.go` 的 cell.base 心跳与面板钩子 | `game/components/mapview`（`mapview.go`、`cell_base.go`）/ `view.Map` |
    | Dungeon（dungeon 模块） | `game/entities/dungeon/run.go`（Dungeon 的 `Open` / `Defeated` / `View` / `Reward` 与 `OnInitFinish` 的存档校验） | 新组件 DungeonRun：`game/components/dungeonrun` / `view.DungeonRun`（结果 `view.DungeonSnapshot`，`logic.Snapshot` 留别名；存档校验在组件的 `OnInitFinish`；Dungeon 嵌入 `ComponentManager`；handler 收 `IDungeonRunEntity`，`IDungeonEntity.RunState()` 删除） |
    | TerrainChunk / TerrainBuilding（terrain 模块） | 两个 `entity.go` 里的 `State` / `Initialize` / `Validate` / `Apply` / `SetLots` 与 `Validate` / `Set`、`OnInitFinish` 的存档校验 | 新组件 TerrainChunkData、TerrainSite：`game/components/terrainchunkdata` / `view.TerrainChunkData`、`game/components/terrainsite` / `view.TerrainSite`；`Initialize` / `Validate` 收纯数据（场景号、块、原始版本、原始块）而不是 `*terrain.World`；`ChunkState()` / `BuildingState()` 删除，handler 用 `TerrainChunkDataComp()` / `TerrainSiteComp()` |
    | Scene（scene 模块） | `entity.go` 的成员账本 `Admit` / `Depart` / `Close` / `BeginClosing` | 新组件 SceneMembers：`game/components/scenemembers` / `view.SceneMembers`；Scene 上留运行期对象与适配 `Capacity` / `MemberLoaded` / `ForgetMember` / `CloseSpace`（monster 模块的 handler 随之改为 `SceneMembersComp().Admit / Depart`） |
    | Player 的活动唤醒（activity 模块） | `activity_timers.go` 的 `onActivityDeadline` 业务与 `SetActivityDeadline` 的期限记账 | 回调是组件的 `OnDeadline`（`view.Activity` 新增），记账在组件的 `Rearm`；Player 上只留建 / 删节点的 `ArmActivityDeadline` / `CancelActivityDeadline` |
    | demo World 的活动关窗 | `timer_component.go` 里的 `ScheduleActivityPhase` / `PendingActivityPhase` / `onActivityPhase` | 新组件 ActivityPhase（组件号 2102）：`game/components/activityphase` / `view.ActivityPhase`（`Schedule` / `Pending` / `OnDue`）；定时器组件是实体基础设施，回调入口只交给 `OnDue`，World 上留节点适配 `ArmActivityPhase`；`handlerArmActivity` 收 `IActivityPhaseEntity` |
    | demo Player 的副本领奖账本 | `game/components/profile/dungeon_ledger.go`（给 profile 模块的组件加的 4 个方法） | 新组件 DungeonLedger（组件号 2103）：`game/components/dungeonledger` / `view.DungeonLedger`；`handlerClaimDungeon` 收 `IDungeonClaimEntity`（Profile 与账本同一把锁） |

    组件类型名与 view 名字不同时（共用组件、`Ledger` / `Site` / `Surface` / `Body` / `Actor` 这类泛名）在接线文件里手写访问器（如 `func (e *TerrainEditor) TerrainLedger() view.TerrainLedger`），实体生成器按手写的 view 访问器嵌入对应 Holder；只生成部分实体包时也删掉过期的 view 实体文件（修前只有全量扫描才删）。宿主还要实体上的方法时 `Owner` 嵌入 `view.<E>Entity` 再加方法（`EntityVersion`、`PublishSyncDirty`、`Key`、`Anchor`、`cellworld.Actor` / `BasePlayer`）。
  - **结果 / 参数类型进 view**（豁免表从 14 个组件 30 个方法收到 5 个组件 10 个方法）：`CombatResult`、`CombatInput`（`gamecombat.Input`）、`DungeonClaimResult`（`logic.ClaimResult`）、`FriendsSnapshot`、`MailboxAttachment` / `MailboxAttachmentType` / `MailboxClaimResult`（`gamemailbox.Attachment` / `Type` / `ClaimResult`）、`MatchSnapshot`（连同匹配阶段常量与 `Terminal`）、`ProfileCard`、`RehomeMove` / `RehomeArriveResult` / `RehomeArrival`、`StaminaGrantResult` / `StaminaRefillResult`、`TaskClaimResult`、`TeamSnapshot` / `TeamInvitation`（原 `team.Snapshot` / `Invitation`）、`TeamInvite`（原 `gameteam.TeamInvitation`，收件记录）、`AllianceReceipt` / `AllianceOutcome` / `AllianceView` / `AllianceMemberView` / `AllianceWarAck` / `AllianceMemberState`（`alliancerule.*` 留别名；`Outcome.Err()` 要工程错误码，改为 `alliancerule.OutcomeErr`，`Answer` / `GuardAnswer` 各自的 `Err()` 不变；嵌入字段名随之是 `AllianceReceipt`）、`RoomSnapshot` / `RoomSeatSnapshot`、`TurnSnapshot`、`MonsterSnapshot`、demo 的 `StatsSnapshot` 与 `TerrainBrushResult` / `TerrainChunkVersion` / `TerrainPointEdit`。`friends.Change` 收 `view.PlayerEntity`（`IFriendsEntity` 嵌入它），team 组件的 `Create / Accept / Invite / Leave / Info` 收 `view.TeamEntity`，`game/components/team` 不再 import `game/entities/team`。
  - **带规则方法的类型以纯数据进 view，规则改成函数**（维护者：“理论上都应该在view下”“理论上不能有未解决的问题”）：terrain 模块 `Command` / `Result` / `ChunkState` / `SiteState` → `view.TerrainCommand` / `TerrainResult` / `TerrainChunkState` / `TerrainSiteState`（`logic.*` 留别名），`Command` 的 `Validate` / `Digest` / `Point` / `Brush` / `Footprint` 改为 `ValidateCommand` / `CommandDigest` / `CommandPoint` / `CommandBrush` / `CommandFootprint`（摘要的 JSON 字段不变，已存账本的摘要照样匹配），`Terrain` 接口加 `Check` / `Record`。demo：`TerrainLedger` / `TerrainCellLedger` 加 `Window` / `Check`（`view.TerrainSeqWindow` / `TerrainVerdict` 与 `TerrainVerdictFresh` 等常量；`SeqWindow.Check` / `Record` 改为 `terrainledger.CheckSeq` / `RecordSeq`）；`TerrainSurface` 加 `Lots` / `Occupancy` / `AddLot` / `RemoveLot`（`view.TerrainLot` / `TerrainOccupancy`；`Lot` 的 `Valid` / `Pack` / `Contains` / `Overlaps` / `Chunks` / `Nodes` 改为 `ValidLot` / `PackLot` / `LotContains` / `LotsOverlap` / `LotChunks` / `LotNodes`，`Occupancy.Has` 改为 `terrainsurface.Occupied`）；`BuildingSite` 加 `State` / `Place`（`view.BuildingState` / `BuildingPlacement`；`State.Equal` 改为 `buildingsite.StatesEqual`，`Placement.Lot` 改为 `buildingsite.PlacementLot`）；`Map` 加 `Teleport`，参数是 view 里的小接口 `MapGround{ Standable }`（handler 照旧交场景的 `gamescene.Terrain`）。只做格式化的 `String()` 留在 view 类型上。
  - 仍豁免（`TestModuleViewInterfacesListTheComponentMethods` 写明原因；豁免表收到 4 个组件 8 个方法，表里不再有陈项，有陈项时报错）：`activity.Host`、`actor.SavedPosition`、`attribute.Container`、`combat.Core`（core 运行时对象）、`combat` 的 `Cast / Step / Tick / Leave`（要对方的 `*Component`，读对方战斗内核）。game-demo 没有豁免。
  - **守卫**：新增 `TestDemoViewInterfacesListTheComponentMethods` / `TestDemoEntityPackagesHoldOnlyComponentWiring`（game-demo 按模块模板的同一套规则查；demo 往模块组件包里加的方法按模块的 view 文件查）；两套实体包守卫另查每个 `//roost:entity` 结构体嵌入 `entity.ComponentManager`、实体类型自己的方法不调用 `Set…` / `Del…` 改状态（例外是 demo 的 `cellworld.Actor` / `BasePlayer` 实现与场景时间域，用例里写明原因）、定时器组件上的回调只有一句交给组件。修前在 6cfe2222 上红：demo 15 个方法不在 view、terrain 的 `Check / Record`、Dungeon / TerrainChunk / TerrainBuilding 没有 `ComponentManager`、Dungeon / Scene / TerrainChunk / TerrainBuilding 的 11 个实体方法改状态、activity 的 `SetActivityDeadline` 与两个定时器回调带业务。
  - 留在实体包、不拆的：定时器组件（生成的，以及 demo World 手写的 `timer_component.go`：实体定时器运行时，与 `roost add timer` 生成的同层；回调入口只交给组件），各实体的同步打包器、`replica.go`、`mirror.go`、`target.go`，实体号与坐标换算（`UniqueID` / `EntityID` / `KeyOf` / `AnchorOf`），实体的运行期对象（Scene 的 AOI 空间、时间域、配置），框架接口的实现（`cellworld.Actor` / `BasePlayer`、`movement.MapOwner`），以及定时节点与同步脏位的适配。
  - 回归：`TestRunGeneratesViewEntityAndAccessors`（实体生成器写 `entity_player.go`、访问器、冷组件不生成、全量扫描删旧文件；关掉生成时红）；各模块场景数（module.yaml 的 `verify.pass`）未改；gacha idle rules shop stamina task 的 `verify.packages` 从 Player 包改到组件包（不改时场景少算，例如 idle 15/19）。
  - 验证（本地，2026-11-13）：`GOWORK=off go build ./...`、`go vet ./codegen/... ./infra/... ./wiring/... ./framework/...`、`./codegen/internal/entity` 整包、根包 `go test -count=1 .`；新生成装 36 个模块的 `-template game` 工程 build / vet / gofmt / `generate --check` / `module verify` / `go test ./...`，除下面两处外全部通过；新生成的 game-demo build / vet / `generate --check` 通过，`module verify` 只差 rehome+gm 一条；`-recipe casual`、`-recipe turn-pvp` 的 build / vet / verify / `go test ./...` 全部通过；codegen 受影响用例（各 `TestModule*`、`TestRecipe*`、`TestEntityOwner*`、`TestLocalPreload*`、`TestRenderGoModUsesPublishedModulesWithoutReplace`、`TestDemoTemplateGeneratesABuildableWritePath`、`TestGameTemplate*`、`TestExplicitFirstBusinessWorkflow`）除 terrain 外通过。没过的两处都在 sid 改动一侧：terrain 的两条场景按 `Scope 0` 的键期望地块文档（`terrain_chunk` 改成 dbscope=sid 后是 `Scope 1`），rehome+gm 的 `TestWithRehomeGMSuccess` 搬档时找不到 `dataengine` 能力（测试夹具没装）。全仓 `go test ./...`、模块门禁脚本、各玩法脚本没有跑。

- **变更（codegen + modules + game-demo）：生成工程目录重整**（2026-11-13，维护者决定 §1、§2）。只对新生成的工程生效；用旧版本生成的工程不迁移、不兼容（未上线）。
  - 新目录：`services/<服务>/` 放托管框架服务的手写代码（只有工程托管的服务才有）；`game/login/` 合并登录链（票据校验、进入 / 新建登记点、新建时的角色名校验）；`game/components/<功能>/<功能>.go` 放组件逻辑（宿主接口 Owner）；`game/entities/<实体>/` 只剩实体本体、`_gen` 文件（含 `lifecycle_gen.go`）与每个组件的薄接线；`game/managers/managers.go` 是 manager 登记点（新工程为空列表）；`internal/service/game` 仍是 game 服务的生成接线。
  - 旧 → 新路径：

    | 旧 | 新 |
    | --- | --- |
    | `internal/service/<托管服务>/`（collaborators.go、account 的 login_*.go） | `services/<托管服务>/` |
    | `game/portal/` | `services/account/portal/`（portal 模块 `runtime.package: services/account/portal`） |
    | `game/enter/`（`OnEntering` / `OnEntered` / `RequireCreateFirst` / `EnterCreate` …） | `game/login/`（与原 game/login 同包；`InitResult` 在 `game/components/enter`） |
    | `game/profile/enter_profile.go`（enter × profile 联动） | `game/login/enter_profile.go` |
    | `game/entities/player/enter_component.go` 的组件逻辑 | `game/components/enter/enter.go`（Player 包留组件号、别名、工厂与 Owner 方法） |
    | `game/components/{bag,wallet,attribute}/component.go` | `game/components/{bag,wallet,attribute}/{bag,wallet,attribute}.go` |
    | `internal/service/game/managers.go` 的 `Managers()` | `game/managers/managers.go` 的 `managers.Managers()` |
    | `game/protocol_handlers/<功能>/` + `game/protocol_bootstrap/` | `internal/access/player/protocols_gen.go`（`RegisterPlayerProtocols`；`protocol/player_bind` 不变） |
    | `game/playeraccess/`（生成的 runtime_gen.go） | core 包 `github.com/tjbdwanghaibo/roost-core/infra/network/playeraccess` |
    | `game/lifecycle/<entity>_lifecycle.go`（`roost add lifecycle`） | `game/entities/<实体>/lifecycle_gen.go`（generate 生成，实现是 core 的 `wiring/entitylifecycle`） |
    | `game/lifecycle/world_singleton.go` | `game/entities/world/singleton.go`（`world.EnsureWorld` / `WorldUniqueID`） |
    | game-demo `game/lifecycle/scene_singleton.go` | `game/entities/scene/singleton.go`（`scene.EnsureWorldScene`） |

  - 对外可见的变化：lifecycle 的入口改为 `<实体包>.LifecycleFromRegistry(registry)` / `NewLifecycle(access)`（一个包里多个实体时带实体名，如 `PlayerLifecycleFromRegistry`），错误为 `ErrNotFound`（或 `Err<实体>NotFound`）；**`roost add lifecycle` 删除**，调用时报错并指出新入口；`roost add endpoint --lifecycle` 改为只要求实体存在；模块清单不再有 `access.lifecycle`、`files` 里不能带 `lifecycle_gen.go`；协议生成器的 `-handlers` 改为单个文件、`-handler-bootstrap` 删除；模块 `runtime.package` 可以在 `services/<服务>/` 下，此时必须写 `runtime.framework` 且服务对得上；login 与 enter 的联动改由 `internal/access/player/tcp` 的 `init` 调 `gamelogin.RegisterEnterChecks()` 登记、`Announce` 经 `RegisterEnterAnnounce` 注入（合包后 game/login 直接 import controllers 会成环）；profile 加 `HasRenamer` / `SwapRenamer`。doctor 的 entity-owner 检查增加一项：别的服务用了归属 kind 的 lifecycle 入口即报（原来由 `add lifecycle` 选服务时拒绝）。
  - 组件拆分：见上一条“game/view 与组件拆分”。
  - 回归：`roost generate` 后的 lifecycle、managers 登记点、`services/` 下的 runtime 包各有一条先红后绿的用例；doctor 的 lifecycle 归属检查一条（含两处变异自检）；recipe casual 的三处变异目标随文件移动改到 `game/components/enter/enter.go` 与 `game/entities/player/enter_component.go`。

- **modules：bag / wallet / attribute 改成多实体共用的组件**（2026-11-13，维护者要求）：组件逻辑移到共用包 `game/components/{bag,wallet,attribute}/`（包名 bag / wallet / attribute），经宿主接口 `bag.Owner`（`BagState()`）、`wallet.Owner`（`WalletState()` / `WalletLedger()`，可选 `WalletSpent`）、`attribute.Owner`（三层 `AttributeValues` + `AttributeLevel()`，可选 `CollectAttributeGear()`）拿宿主 DAO 里的状态，工厂 `NewComponent`；`game/entities/player/*_component.go` 只留组件号、类型别名、工厂登记与 Owner 方法，照 activity 的写法。对 Player 的协议、错误码、组件号、DAO 字段与 store 键、`WalletComp()` / `BagComp()` / `AttributeComp()` 的方法、`OnWalletSpent` / `OnAttributeGear` / 档案升级钩子不变；`WalletReceiptWindow`、`WalletKeyMaxLen`、`ErrWalletAmount`、`BagMaxKinds`、`BagMaxStack`、`Gear` 在 Player 包里再导出。变化：背包规则文件从 `game/entities/player/bag_items.go` 移到 `game/components/bag/items.go`（函数改名 `ItemRule`，Player 包保留 `bagItemRule` 给 gacha）；三个组件的 `Owner()` 返回宿主接口而不是 `*Player`；属性溢出日志的键由 `player_id` 改为 `entity_id` + `entity_kind`。每个模块新增 3 条场景（`Test{Wallet,Bag,Attribute}SecondHost*`），把同一个组件挂到测试里的第二个实体上验证加减 / 拒绝 / 回滚与两个宿主互不影响，修前三个模块各 3 条红（工厂拒绝非 `*Player` 宿主）；场景数 wallet 14→17、bag 17→20、attribute 17→20。README 的“复用方式”写明怎样挂到别的实体的“模块绑定具体的实体名”一条按此改写。只对新生成的工程生效。

- **DAO 字段默认值**（维护者 2026-11-13 确认）：`persist` 与 `sync` 分别默认开启；无 tag、空 tag、单写 `persist` / `sync` 或只写 `map=...` 都不会关闭另一项。仅 `nosync` / `nopersist` 关闭对应能力，矛盾开关与拼写错误仍拒绝。Go tag 与 `module.yaml` 的 `state[].dao` 共用解析器，清单不再用字符串包含 `persist` 猜意图。修前默认值回归在 8 种组合失败，修后解析与 DAO 生成器整包 race 通过；清单空值 / 负向标记 / 辅助选项和矛盾开关另有红绿回归；本次 tag 迁移前后 game-demo 的 39 份 DAO 生成物逐字节一致。最终生成器专项（模块清单 / 十模块 DAO / Timer / Saga / demo）、生成工程业务 handler 与分区链路 race、全仓 build / vet、根包门禁、生成物漂移及文档锚点检查通过；未跑本轮完整发版验证。仓内模块清单、game-demo、生成器注入的定时器 / Saga 字段和玩法夹具已显式保留原能力范围（并入 v1.47 时补上了当时漏掉的 `scripts/test-party-room-generated.sh` 四个字段与 roost-genre skill 的 `dao_add` 缺省，均改为 `nosync`）；旧工程升级前须把原来“只持久”的 `persist` 改为 `nosync`、“只同步”的 `sync` 改为 `nopersist`，内部账本不能因换生成器变为客户端可同步。规则见 [tag 手册](codegen/docs/TAGS.zh-CN.md#dao-字段-tag)，不保留旧 tag 解释模式。

- **CellWorld 固定分区能力**：共享 Redis CAS 写授权、App 租约过期不可复活、持久入场高水位；交接先冻结、锁外确认、返回 Nest 校验实例。新增 Buff / 冷却 Recovery、持久死亡事实与同事务奖励回执、稳定 NPC 出生目录 / 代次 / 重生；新增正式 `cellworld` 模块，game-demo 使用同一套 Runtime。内部 MessagePack 改为字段增量与共享 Witness 批次，静止内容版本不再每拍增加，Ghost 与 Mirror 独立续活；本地事实、控制网络、状态网络、销毁处理隔离，支持有界背压和可重试排空。内网格式 **v11**、game-demo PlayerDao **schema 5**，不透明兼容旧数据，先停旧进程并明确离线迁移 / 新数据准备。当前契约见 [CellWorld](gameplay/cellworld/README.md)，实测与剩余环境边界见 [容量与验收](docs/performance/CELLWORLD.md)，不把本机验证写成生产上线保证。

- **生成工程接缝修复**：属性最终值变化新增同事务 `OnAttributeChanged`，统一接通升级 / 装备 / 显式刷新到 Cell 战斗面板；回调失败一起回滚。Robot 增加正式 CellWorld 移动场景、PB 编解码、完整视野替换 / 删除与有界统计；真实故障演练覆盖死亡奖励去重、重生、面板更新。CellWorld 模块追加到原模块序列末尾，保持已有 ID 分配顺序；修复 `scene_sync_bytes_test` 写死 game 包名导致自定义服务名工程编译失败。

- **CellWorld 并入 v1.47 的适配**（2026-11-13）：`OnAttributeChanged` 在共用属性组件包 `game/components/attribute/changed.go`，钩子收 `attribute.Owner`（属性组件可挂在别的实体上，只关心 Player 的登记方自己判断），game-demo 的 Cell 面板钩子据此只处理 `*Player`；cellworld 模块的 `game/cellworldhost` 是装配库（不是 manager：Node 要在实体心跳装好之后、`Service.Init` 里启动，manager 的 Start 早于它），不需要 view 接口。DAO 缺省“持久且同步”之后补了 v1.47 一侧漏标的私有字段（party-room 夹具的 Matches / Initialized / State / WakeTimer、wallet README 第二宿主的 WalletLedger）。v1.47 起 Player / World 为 `dbscope=sid`，`scripts/test-seamless-demo.sh` 收尾按 `cwdemo` 前缀删全部库（原来会留下 `cwdemo_<sid>`）。

- **修复（gameplay/cellworld，2026-11-13 并入前审查）**：①死亡玩家在击杀方确认回执之前重新入场，现存 Real 认领被拒后直接销毁、不退役自己的授权，之后本进程对这个玩家的每次入场都被拒（要等 Cell 进程重启）——已持有授权的实例现在先按自己的 Grant 退役再销毁（写者规则 6）；②死亡玩家离开后马上重登，上一次 Leave 留下的 CloseEntry 被新入场沿用，认领成功即关闭新入场——新入场清掉它；③NPC 死亡已确认、owner 在退役前崩溃，出生槽永远停在 Waiting——出生巡检核实 owner 已死后以整记录 CAS 代为关闭，按绝对复活时间推进下一代；④确认后的尸体每 500ms 重跑死亡收尾（读共享记录、推进内容版本、重发伤害结论）——确认后静止。新增 `TestDeadPlayerReentryBeforeAckRetiresItsOwnGrant`、`TestDeadPlayerReloginDoesNotCloseTheNewEntry`、`TestSpawnSlotRespawnsAfterOwnerCrashBeforeRetire`、`TestSpawnSweepDoesNotCloseALiveOwnersAcknowledgedDeath`、`TestAcknowledgedCorpseIsStaticUntilClosed`，以及多进程的 `TestDuplicateDeathDeliverySettlesRewardOnce`（kindDeath 重复投递、确认延迟下奖励只提交一次）；修前红、修后绿，8 处变异均红，整包 race 通过。协议与存储格式不变。
- **修复（modules/cellworld）**：`Runtime.Start` 在 Node 未就绪、ctx 取消或登记入口失败时回到未启动，`StartSpawns` 不再能在已停的 Node 上起出生巡检。`Runtime.Stop` 超时的说明按 App 实际行为改写：`Node.Drain` 可以换 ctx 重试，App 不重试 `Service.Shutdown`。game-demo 删去分区改用 `SpawnID` 后已无调用的 `runtimeid.NewStartingAt`。
- **文档**：App 生命周期文档补“单实例锁有效窗口过期后不可复活”（对所有开了 singleton 的服务生效）与 `SingletonLease`；roost-genre skill 的无缝开放世界一行改为“固定分区可做，容量未达标”，compose 补 cellworld 模块入口与 DAO 新默认；残留的“只写 persist”说明改为 `nosync`。

## [v1.46.0] - 2026-11-13

- **组合 skill**（compose §4E，2026-11-13，维护者要求）：进程内全局逻辑的选法——能重建、不进事务的缓存 / 索引 / 注册表用 manager（`Managers()` 登记、`DependsOn()` 排序）；要和玩家修改一起提交回滚的全服状态挂在 World 上（不落盘的标 `nopersist`），不另建单例实体；很热的状态不放进单个实体。写明启动顺序：Mod（含 manager）先启动、`Service.Init` 才建 World，manager 的 Start 不能用 World；实体按访问加载，没有启动顺序（`LoadPriority` 未被读取、`EntityLifetimeResident` 只是声明）。

- **组合 skill**（compose §4D，2026-11-13，维护者要求）：多个实体需要同一份逻辑时做共用组件——共用包 + 宿主接口（可选接口区分宿主能力）、状态类型共用但每个实体在自己的 DAO 里各存一份、每个实体只写薄接线（自己的组件号、类型别名、注册同一个工厂）、跨实体协作仍走多实体 handler / Remote / Saga；样板是 activity 模块与 `gameplay/level`。

- **生成工程只带用到的托管框架服务**（codegen，2026-11-13，维护者要求“只先生成用到的 service”）：
  - `roost project new -template game` 缺省只有业务服务 game（nest、Player 与 World），**不再托管九个框架服务**，`uses` 为空；新工程 `project doctor` 退出 0（不再有 4 项 collaborators 拒绝桩 FAIL）。新参数 `-framework all`（九个全部）或 `-framework rank,chat`（列出几个）让它一开始就托管；只对 `-template game`（含 `-recipe`）有效，与 `game-demo` 或不带模板同用时报错。
  - `roost module plan / add`：模块 `needs.uses` 与 `runtime.framework` 用到、工程还没有的托管服务，在同一个安装事务里声明 `services.<name>.framework: <name>`、加进业务服务的 `uses`、给业务服务配置补上 ClientMod 要的段（match / activity 的 etcd），新服务的配置、部署、协作者文件随安装最后的 project sync 生成，端口块按“当前最大 + 1”分配；安装失败与 roost.yaml 一起撤销。`plan` 输出 `framework service <name>: will declare`（JSON `framework_services`）。入口在托管服务上的模块（portal）要的 web 直接写进这次新声明的 account（前置命令在事务之前执行，那时 account 还不存在）。同名的已经是业务服务时拒绝安装。模块接管的协作者桩（chat、login 的 account）在 plan 里照样标“replaces the untouched generated stub”。
  - 影响：配方只带模块用到的服务——casual 为 account、mail，turn-pvp 为 account、match、rank；`-template game` 加 `module add` 同理。`-template game-demo` 显式托管全部九个，生成物与改动前逐字一致，只有生成文档 `docs/ROOST_YAML.zh-CN.md` 里描述 `-template game` 的那一段改了。只对新生成的工程生效，已生成的工程不迁移。
  - 先红后绿：改动前的检出上，`-template game` 声明十个服务、`-framework` 未定义、没有模板的 nest 工程 `module plan leaderboard` 报 “service game does not use the rank framework service”；改后新增 `TestGameTemplateHostsNoFrameworkServiceByDefault`、`TestProjectNewGameTemplateHostsOnlyTheFrameworksAskedFor`、`TestModuleAddDeclaresTheFrameworkServicesItUses`（含回滚、etcd 段、同名业务服务拒绝、sync 不漂移），`TestModulePortalInstallsOnTheHostedAccountService` 改为验证 account 与 web 在同一次安装里声明。变异自检三处（关掉自动声明、跳过业务服务配置段、不把 web 写进新声明）各自变红。模块门禁脚本的 doctor 期望从 3 项 FAIL 改为 0，并核对 chat / mail / rank / account 由安装声明。
  - 验证：本地 `GOWORK=off go build ./...`、`go vet ./codegen/...`；全仓 `go test -count=1 -timeout 60m ./...` 只有两处失败——`TestProjectNewTemplateWiresFirstDeclaredService` 依赖旧缺省（改为显式 `-framework all`，单独重跑通过），`TestClientSDKAgainstGeneratedPlayerTCP` 里生成的 game-demo 用例 `TestTheGameScaleMainViewHoldsTheNearest128/over_the_session_limit_of_164` 在同机并行重负载下失败一次（单独重跑通过）；根包 `go test -count=1 .` 通过。模块门禁 `scripts/test-modules-generated.sh` 通过（第一次因脚本把 account 的声明期望放在 login 步骤而失败——harbor 里是 rehome 先用到 account，期望已改）。新生成的 game-demo：build / vet / `id check` / `generate --check` / `go test ./...`（62 个包 ok）/ `module verify` 通过。`test-mmorpg-scenes.sh` 与 16 个 `test-*-generated.sh`（turn-pvp、party-room、mmorpg、moba、slg、card-rpg、tower-defense、survival-extraction、merge-casual、idle-sim、auto-chess、heartbeat、level、sync-modes、coop-roguelike、social-sim）退出 0。`codegen/scripts/source-head-check.sh full`（与 framework-compat 的 full 场景一起改为 `-template game -framework all`）通过。新 `-template game` 工程只有 game，build / vet / `id check` / `generate --check` 通过、doctor 退出 0；再 `module add portal enter profile naming checkin task leaderboard mailbox chat` 自动声明 account / chat / mail / rank（块号 1～4），`module verify` 全部 ok，`project sync` 无变化，doctor 退出 0。`python3 scripts/check-doc-anchors.py` 0 broken。

- **组合 skill**（compose §5A，2026-11-13，维护者要求）：生成的工程根目录还要带 `AGENTS.md`（需求一律先用 roost-genre、记忆在 DEMO 两份文档、skill 只读、版本以 go.mod 为准、工程约定与验证命令）、只含 `@AGENTS.md` 的 `CLAUDE.md`，以及入口 skill 的副本（`.claude/skills/roost-genre/`，用 Codex 时再放 `.agents/skills/`），之后在该工程里提的需求自动走 skill；已有 `AGENTS.md` 时只补“需求怎么做”一节。入口版本 2026-11-13.3。

- **组合 skill**（compose §0D，2026-11-13，维护者指出战斗判断有误）：有战斗时先分五档再判断——回合 / 异步、MMO 级服务器权威实时战斗、帧同步对战都支持；动作 / 射击级不支持、大规模同屏状态同步暂缓，作为冲突提出。写明 `combat` 模块只是双人 PvP、`monster` 不战斗、`dungeon` 不判定击杀，MMO 级多人战斗与打怪按 MMORPG 参考与 `gameplay/skill` 手写；设计上用前摇、预警、锁定或范围判定吸收没有延迟补偿的影响。实时战斗本身不再算 §0C“不用 roost”的信号。

- **组合 skill 入口**（claude-skill/，2026-11-13，维护者要求）：每次使用先检查更新——入口文件与 GitHub main 上的比较，有新版就告诉用户并给更新办法（不自己改文件，用户同意后才执行项目写明的更新命令）；roost-core 有新发布版时，新工程直接用、已有工程读发布说明后问用户，同意后按 `roost project upgrade --dry-run` → 升级 → 重跑全部验收 → 记进 DEMO-HISTORY。入口文件加“入口版本”行。

- **新增**（claude-skill/）：在自己的项目里使用组合 skill 的入口。`claude-skill/roost-genre/SKILL.md` 放进项目的 `.claude/skills/`，运行时从 GitHub 取 roost-core 的指定发布版（已有工程跟 `go.mod`，新工程用最新版）：`go mod download` 得到只读的正文与模块说明，`go install …/codegen/cmd/roost@版本` 得到 CLI，工程直接依赖发布版、不用 replace。2026-11-13 在 v1.45.0 实测：取版本、取正文、装 CLI、`-template game` 新工程装 wallet / checkin、`module verify` 全部通过。SKILL.md §3.1 里“私有模块、未实测”的过期说法一并更正。

- **版本要求**（codegen）：**生成物要求的最低 core 抬到 v1.45.0**（manifest `minimumVersions` 与 framework-compat 的 minimum lane）。v1.45.0 的生成物用 `wiring/modulehost`、gateway 的 `GameDependencies.OnActivated` 与新签名的 `SessionActive(registry, principal)`、account 的进服票据与区服清单；按惯例在 tag 推上去之后单独一笔。

## [v1.45.0] - 2026-11-13

- **组合 skill**（2026-11-13，维护者要求）：拆需求之前先判断是否真的需要这套专用服务器框架（compose §0C：需要 / 不需要 / 只有一部分需要，结论告诉用户、由用户决定）；只在 Steam 上发行、人数少的联机房间建议 Steam Lobby + Netcode for GameObjects + Steam 传输层，通用方案见 `references/steam-lobby-ngo.md`（优先用原生 Steamworks SDK：Steamworks.NET 一对一绑定、`ISteamMatchmaking`、`ISteamNetworkingSockets`）。

- **修复**（scripts/testdata/mmorpg）：MMORPG 场景夹具仍调 game-demo 已移走的 `SetGold` / `SetExp`，v1.45.0 第二次 pretag 的 `test-mmorpg-scenes` 编译失败（未推送）；改为写 wallet 与 profile 模块的字段，私有字段检查改查 `wallet` / `profile_private` / `bag`。该脚本单独重跑通过。

- **组合 skill**（2026-11-13，维护者要求）：需求先分服务器与客户端，skill 只生成服务器逻辑；业余（默认）与专业两种模式，开始时问一次，专业模式的业务拆分请开发者确认、服务器 / 客户端边界由开发者把控；每个生成的工程带 `docs/DEMO.zh-CN.md`（模块、实体、服务、协议、客户端对接等当前状态）与只追加的 `docs/DEMO-HISTORY.zh-CN.md`；支持在已有工程上持续增改需求（compose §2A）；skill 对使用它的 agent 只读，记忆放在工程的这两份文档里。

- **发版脚本**：pretag 的 `go test` 上限从 30 分钟提到 60 分钟。42 个模块之后 `codegen/internal/roost` 整包在本机要 2024～2151s，v1.45.0 第一次 pretag 在 30 分钟处超时（没有失败的用例，未推送）。

- **修复**（modules，2026-11-13，组合 skill 试用发现）：task 的自带场景与联动场景（wallet / dungeon / bag / shop / checkin）改为装载自己的样例行，工程按 README 换掉 `task.csv`、道具表或商品表后不再变红（修前换表 25 条失败）；删除绑死样例表的 `TaskDailyCheckin` / `TaskDailySpend` / `TaskDailyDungeon` 常量；目录检查跳过 `Disabled` 行。checkin 的测试不再引用被测常量，改奖励规则只需改 README 点名的两条用例。gacha 组件新增不扣费的单抽 `DrawFree` 与结果字段 `Replayed`，回执新增 `Free`（`store:"8"`，免费与付费的请求键互不重放）；保底仍不能关，不要保底按 README 配到上限；场景 24→29。每处修前红、修后绿与变异自检均有记录；`TestModule`、模块门禁脚本、game-demo 生成检查通过。只对新生成的工程生效。

- **组合 skill 试用**（2026-11-13）：一个没有上下文的 agent 只按 `SKILL.md` 与 `compose.md` 做了一个八条需求的休闲服务端（登录建角、钱包、签到、每日任务、手写转盘复用 gacha、改名全服唯一），离线验收通过；“金币排行榜”“离线也能发好友申请”两条按规则 4 停下报告冲突、没有做。它指出的文档问题已改：链接基准的说法、冲突判据（模块场景离线不算冲突）、配方只能加不能减、速查表补上 leaderboard 只升不降与 friends 双边要求在线、doctor 装 login 后剩三项、内嵌 TCP 时 `portal.servers` 填什么、能力清单里过时的“好友 / 任务 / 商城 / 抽卡需手写”两行；`roost add endpoint` 生成的入口注释改成与 dispatch 的实际行为一致。

- **完整测试**（2026-11-13，修复分支 `633d5098` 并入主线之后，本机 macOS）：全仓 `go test ./...` 165 个包全部通过；`scripts/test-modules-generated.sh` 通过（42 个模块、47 组联动）；新生成的 game-demo build / vet / `roost id check` / `roost generate --check` 通过，自己的 `go test ./...` 62 个包通过，`roost module verify` 通过；codegen 的 `TestDemo|TestModule|TestRecipe` 通过、零 SKIP（1831s）；文档锚点 344 个文件无断链。

- **修复**（modules，2026-11-13）：Scene / Terrain 控制器在 Provide 阶段不再提前要求 Start 才发布的 runtime，改为请求时从 Registry 读取；不改变开图、持久化与退出生命周期。夹具按正式构造 / 启动顺序执行，修前双模块失败、修后 race 与新生成工程检查通过；真实依赖下 11 个服务启动、Portal / TCP 业务拒绝后同连接继续切图和地形查询通过，见验收 §7。

- **修复与补齐**（modules，2026-11-12）：收敛模块交接草稿，业务拒绝使用稳定错误码；修复 activity 进入实体号、联盟创建活动毫秒换算、装备同件换等级、地形恢复 ABA；补齐联盟管理协议、组队邀请查询/推送、战斗结束恢复与 Skillbook 联动；好友离线单边操作与双边归属边界、Notice 的 GM 审计、只读声明、独立客户端接线、场景数及文档同步整理。验收、原问题变异证据和未覆盖边界见本轮报告。不改核心框架执行契约。

- **整合与完整测试**（2026-11-12）：登录线（login / portal / servertime、enter 的“先新建再进入”、account 的票据与区服清单、独立 Gate 的接法、game-demo 与两个配方接入、组合 skill 重写、42 个模块的能力与边界说明）与主线的新模块（gm、purchase、rules、team、matchmaking、matchroom、alliance、activity 三个）合在一起。下面各条里写着“完整测试没有跑”的，是各自提交时的事实；合并之后统一跑过一轮，结果在这里。
  - **合并**：主线 `cb388ced` 并入登录线，20 个文件冲突按两边的并集解决（安装器、game-demo 的模块名单与登录端点、机器人、两个配方、门禁脚本、文档）。回合配方现在是“登录链路 + 匹配开房”；enter 与 profile 之间有两组互补的联动（`profile+enter` 设初始 1 级，`enter+profile` 把新建请求的名字写进档案）。
  - **完整测试（最终一轮，本机 macOS）**：全仓 `go test ./...` 165 个包全部通过；`scripts/test-modules-generated.sh` 通过（42 个模块、46 组联动，正序与反序各建一个工程同装）；新生成的 game-demo build / vet / `roost id check` / `roost generate --check` 通过，自己的 `go test ./...` 62 个包、零 SKIP，`roost module verify` 通过；文档锚点 341 个文件无断链。另有本机隔离环境与临时 NATS 上的 Gate 联合回归（C# 客户端）通过；C++ 客户端那条没有跑（本机没有 protobuf）。
  - **第一轮翻出并修掉的**（生成器包 17 条红 + 门禁脚本 1 处，其余 164 个包第一轮就通过）：
    - **缺陷**（codegen）：装了登录入口的工程，生成的生产示例配置过不了生产校验——`productionizeConfig` 把 `web.addr` 的主机也换成了待填的占位，而 web Mod 在生产环境只接受回环地址（或显式的 `web.allow_public_addr`）。生产示例里 `web.addr` 现在保持 `127.0.0.1:8080`。
    - **缺陷**（modules/rehome + enter）：联动只给 `EnterGame` 登记了写闸门豁免，新建请求 `EnterCreate` 同样先跑进入前检查；正在换服的玩家发它时连接先被闸门关掉，拿不到 `rehome_moving` / `rehome_elsewhere`。现在两条消息都豁免（先红后绿）。
    - **缺陷**（合并）：配方公共网络测试里一处变量名两边各改了一半；game-demo 的 enter controller 与模块新端点的字段对不上（见下面登录链路一条）。
    - **主线原有的红**（引入对应模块之后就没有再跑过）：game-demo 场景测试找的是 alliance 模块之前的同步字段名 `alliance_id`；门禁脚本的 ID 唯一性检查把按实体编号的定时器类型号当成全工程唯一（turn 与 activity 都是 2）；demo 自有配置键的期望还是 40（实际 37：队伍面板的两个键随 team 模块迁走、`guild.found_cost` 随 alliance 模块去掉）；一条 demo 测试读已经搬进模块联动的 `level_up_mail.go`；场景联动测试少算一组 `chat+enter`；purchase 模块替换的 platform 协作者丢了 Metrics 的关闭说明。
    - **期望值跟上合并**：主线新模块的测试里 enter 的场景数 14 → 29、多一组 `enter+profile`；account 多挂 web 与模块宿主两个 Mod，停机时长 23s / 28s → 29s / 34s；安装器可代办的 Mod 名单（主线加了 configdata、remote_entity、remote_mirror、saga，登录线加了 web）；生成工程里跑 go 一律带 `-mod=mod`（game-demo 的依赖解析留给外层）。
  - **没有验证的**（不因为这一轮而改变）：多个 Gate、account 多副本、跨机、Linux；各模块的验证范围见它们各自 README 的“验证范围”一节。四组文档整理时读代码发现的模块问题（scene 的业务拒绝按错误返回、terrain / monster / actor 没有业务错误码、activity 与 enter 联动的实体号等）没有修，列在 日志交接 的最后一节。
- **完善**（modules + game-demo）：补齐已有手写入口的玩家提交后 Info 日志、服务管理 Debug 与异常诊断；不打印票据、渠道凭据、兑换码，不增加高频成功日志。幂等确认保留业务键 / 版本，不按日志条数推导资产流水。模板不改事务、协议、生成器或场景数；直接 Sender、事务内定时推进等剩余边界与验收见日志报告。

- **完善**（codegen + 两个 recipes）：casual / turn-pvp 的 login / portal / servertime 接入收尾。保留模块认证器、先新建再进入、换服在途拒绝及 casual 首次发放链路；新增 turn-pvp 名字写入档案、空名字零提交、重复新建不改名的 TCP 断言。配方生成时读取业务服务 SID / TCP 端口，自动填写 account 的开发令牌与本机目录；生产配置与 Secret 示例不带开发值，`compose.md` 与登录模块未改。
  - **验收**：两个自定义 module/service 工程的 `go test ./...`、定向 race、build / vet、module verify、生成漂移均通过，配方场景分别 **7 / 6，零 SKIP**；7 条行为变异均被断言捕获、无存活。两份生成工程各自实际 `make dev-run`，使用 Mongo 副本集、Redis、NATS JetStream、etcd，经 curl 登录三步与 Robot TCP 完成先新建、首次进入和重连；turn-pvp 另验空名字拒绝。根包与文档检查结果见证据。
  - **边界**：只影响新生成的配方，已安装业务代码不自动迁移；未运行全仓测试、完整 Module/Demo 或玩法矩阵，没有验证 self_sync 解码、完整对局/购买的真实存储、跨机、恢复与压测，统一验收仍由登录线完成。

- **变更**（game-demo + modules/login + codegen；分支 `tmp/mod-portal`）：game-demo 接入登录链路，装 `login`、`portal`、`servertime` 三个模块（加在模块列表末尾，前面模块分到的号不变），不再带自己的认证器与 account collaborators。说明见 [demo 的登录一节](demo/WALKTHROUGH.md#登录入口--握手--先新建--进入)。
  - **握手与 account**：认证器、开发登录、玩家号计数器、名字规则、指标都是登录模块的；demo 只覆盖模块留给工程的渠道入口 `internal/service/account/login_channels.go`（demo 渠道，凭据 `demo:<open_id>`，机器人、演练脚本与 WALKTHROUGH 照旧可用）。与原认证器相比：多认 `enter:<进服票据>`；票据首尾带空白、玩家号不是规范十进制、account 返回的角色没有区服，现在是拒绝；account 给不出结论与票据被拒分开记日志；会话号改用 `gateway.NewBroadcastID()`；claims 的键与写法不变。
  - **accountctl**：模块的 `main.go` 多一个登记点 `registerCommand`（工程在另一个文件里加自己的子命令，用法与“不认识的命令”里都列出）；demo 的 `merge-server` / `unmerge-server` / `show-role` / `transfer-role` 改为经它登记（`cmd/accountctl/operator.go`），多了模块的 `list-servers`，连接旗标不变。
  - **先新建**：demo 的 `EnterGame` 对进服票据握手的会话只装载、不创建，没建成答 `enter_need_create`（判断只调 `gameenter.CreateFirst` 与模块的 `EnterExisting`）；`EnterCreate` 由 player controller 给出两个档操作（核对归属 → 驻留表 `Serve` → 建档 → 模块的新建事务），名字经 enter 与 profile 的联动进档案；写闸门对 `EnterCreate` 与 `EnterGame` 一样豁免。归属的静态比较提到任何检查之前，连错服仍答 `player_elsewhere` 并带 `owner_sid`。会话令牌握手的会话 `EnterGame` 仍是“加载或创建”。
  - **机器人**：`cmd/loadtest -login portal -portal http://127.0.0.1:8081` 经登录入口登录（HTTP 三步 → `enter:` 握手 → 等 `EnterStatus` → 需要时 `EnterCreate` → `EnterGame`）；缺省 `-login bus` 不变，现有脚本与性能基线的命令行不变。
  - **开发配置**：account 的开发配置末尾带 `login.dev_token: dev-local` 与 `portal.servers`（本机这台 game），生产示例与 k8s Secret 示例不带。
  - **生成**：demo 的模块那一步与配方一样把依赖解析留给 `project new` 的外层——portal 的接线用还没发布的 `wiring/modulehost`，安装器自己的 `go mod tidy` 会让 demo 生成不出来。发版之后要把最低 core 版本提到那一版。
  - **行为变化**：会话令牌握手的会话也会收到一帧 `EnterStatus`（`need_create=false`）；连错服的会话收到告知（`login_elsewhere`）后 300 毫秒被断开；`accountctl upsert-server` 的 `-sid` 必填、`-region` 缺省为空；demo 不再拒绝退役的计数键 `roost:demo:player_id`（改用模块的计数器，键与起点相同）。**升级要求**：只对新生成的工程有效，已生成的 game-demo 工程不迁移。
  - **场景**：整条链路落在 demo 登录流程上四条（`game/controllers/player/enter_login_scenario_test.go`：新号的整条路、建到一半的玩家不被 `EnterGame` 补完、连错服、会话令牌的老路）、demo 渠道三条、开发配置上的三步登录一条、机器人的入口凭据两条、accountctl 的登记命令一条、认证器与 `BoundServerID` 的对照四条、写闸门一条改写。变异自检 17 条（先新建五条、归属两条、新建请求三条、写闸门两条、demo 渠道五条）：16 条被用例杀死；存活的一条是等价变异（去掉“会话没有记承载服”的单独分支后，它落进“承载服不是本服”的分支，应答相同，只少一条 Error 日志）。
  - **跑了的**（定向）：新生成的 game-demo `go build` / `go vet` / 自己的 `go test ./...`、`roost module verify`；codegen 按名字的七条用例；根包门禁；文档锚点。**没跑的**：`scripts/test-modules-generated.sh`、完整的 `TestDemo|TestModule`、全仓 `go test ./...`、现有演练脚本（alliance-e2e、seamless、mmorpg crosssid）在新认证器下的整轮。两个配方（casual、turn-pvp）没有接，另行处理。边界。
  - **真实进程演练**（2026-11-12，单机，提交之后补做）：新生成的 game-demo 只把开发配置指到本机隔离的 NATS / Redis / Mongo / etcd，`sh deploy/dev/run.sh start`（即 `make dev-run`）起全部 11 个服务，脚本自动 `accountctl upsert-server` 登记了本机区服（这条路径第一次被真实执行）。curl 三步：`/portal/login`（`dev` 渠道 + `login.dev_token`）→ `/portal/servers`（推荐 1000，地址 `127.0.0.1:7000`，`role: null`）→ `/portal/enter` 拿到进服票据；`demo` 渠道凭据对的登录成功、凭据不对答 400 / 560102。机器人 `cmd/loadtest` 缺省场景 10 个机器人各跑三轮，全部 exit 0、零错误、阈值无违反：`-login portal`（新号：握手 → `EnterStatus` → `EnterCreate` → `EnterGame` → 整个场景，p95 6.85s）、同一批号再跑一次 `-login portal`（已有角色，不再新建）、缺省的总线登录（老路）。account 日志没有 WARN / ERROR；game 只有两条与本机 Mongo 参数有关的 saga 启动 WARN。没有跑：独立 Gate 下的 demo、多个 game 进程、换服与合服中的角色、上面列的三个演练脚本。
- **新增**（modules/portal + modules/login + modules/enter + service/account + wiring/modulehost + codegen）：客户端够得着的登录链路，按维护者 2026-11-12 的三条定型——“票据统一由 account 签发和校验；gate 通知 game 后，game 返回是否成功、是否需要新建，新建走新建逻辑，非新建走 enter 流程；account 映射的是账号 id 和角色 id，角色名的创建逻辑在 game 服”。
  - **链路**：`POST /portal/login`（渠道身份 → 账号票据）→ `POST /portal/servers`（凭票：区服清单、每个服的地址与负载、本账号在那里有没有角色、推荐的服）→ `POST /portal/enter`（握手票据 `enter:<进服票据>`、承载服与它的地址）→ 玩家 TCP 握手（认证器把进服票据交给 account：有映射返回玩家号，没有就新建映射）→ game 推 `EnterStatus{code, need_create}` → 要新建发 `EnterCreate{name}` → `EnterGame`。旧的 `/portal/create-role`、`/portal/select-role` 删除（没有部署过，不留兼容）。
  - **account**（`service/account`）：`ListServers()` 与它的区服索引（Servers 存储的保留键 0，`UpsertServer` / `MergeServer` 先写索引后写记录，至多 256 个）；账号票据 `IssueAccountTicket` / `ValidateAccountTicket`、进服票据 `IssueEnterTicket` / `EnterServer`，与角色会话令牌共用 `account.session_secret`、三个域互不相通，任何无效都答 `ErrSessionInvalid`，校验时再读账号（封号立即生效）；新配置键 `account.ticket_ttl`（缺省 10 分钟）；`EnterServer` 不带名字——建角判定表多一种“无名计划”（不走名字目录），`ServerEntry{Role, Created}`；`RoleOnServer`（第一种形态时已加）。带名字的 `CreateRole` / `SelectRole` 保留。
  - **入口在 account 进程上**（维护者：account 服务是全局的）：模块清单新字段 `runtime.framework: account`，入口在托管 account 服务的进程里启动（新包 `wiring/modulehost`：bootstrap 在 owner Mod 之后加一个 Mod，全部 Mod 启动之后、`Service.Init` 之前调入口，停机反序），`needs.mods` 的 web 由安装器加在 account 服务上，生成的开发配置里 `web.addr` 按端口块派生（8080 + 块号）；game 不因 portal 多出 HTTP 监听。portal 不持有任何密钥（`portal.ticket_secret` / `portal.ticket_ttl` 删除），不建角不选角；区服目录 `Directory`（静态配置 `portal.servers`、进程内带过期的 `Registry`、`Overlay`）与推荐规则（老号：最近登录的角色所在的服；新号：服号最大的 open 服）放在归工程所有的 `game/portal/portal_rules.go`。动态上报从哪里来没有接，只有机制与 README。
  - **game 的两条路**（modules/enter）：新建请求 `EnterCreate{name}`（建空档 → 一笔事务里名字、初始发放、建成标记；已建成答 `enter_created`、什么都不改）、推送 `EnterStatus`、业务码 `enter_need_create` / `enter_created` / `enter_name_long`、登记点 `RequireCreateFirst` / `OnCreating` / `OnCreatePrepare` / `player.OnCreate`、`PlayerDao.Enter.Fresh`（新建之后的第一次进入仍报 `first=true`）。“必须先新建”只对被登记的会话生效（login 的联动登记的是用进服票据握手的会话）；没有人登记的工程、用会话令牌握手的会话，`EnterGame` 与原来相同——原有 14 条场景、两个配方、game-demo 不变。联动 enter + profile：名字按档案的规则校验并写进档案，装了 naming 时经它的唯一命名入口。
  - **握手之后的告知**（modules/login + codegen）：握手不等 game，成功与否只由认证器向 account 验票据决定。生成的玩家 TCP 传输层认认证器的可选接口 `SessionObserver`（嵌入 TCP 接握手钩子的 AfterACK，独立 Gate 接 Game Ingress 的 OnActive；Game Ingress 的 Mod 也对 options 里的认证器调 `RegistryBound`），login 在其上提供登记点 `OnSessionActive`（后台、同时至多 256 条会话、超过丢弃），联动 login + enter 登记的告知复用进入前检查与玩家的档，推 `EnterStatus`；本服不该服务的会话推完断开。告知不是关口，权威判断在 `EnterGame` / `EnterCreate`。
  - **运维与提示**：login 带 `cmd/accountctl`（`upsert-server` / `show-server` / `list-servers`），清单字段 `next`（安装后提示，plan / add 打印成 `todo:` 行）。
  - **场景与变异**：enter 14 → 29、login 32、portal 12、login + enter 6、portal + enter 2、enter + profile 3；`service/account` 新增 18 条测试、`wiring/modulehost` 5 条、安装器 6 条单元测试加 `TestModulePortalInstallsOnTheHostedAccountService`、生成进工程的 `TestSessionObserverHearsEveryActivatedSession`。变异自检：account 区服索引 14 条、票据与凭票进服 41 条、modulehost 12 条、托管入口的安装器 11 条、portal 65 条、login（进服票据握手 17 条、告知 18 条）、enter 新建与告知 36 条、联动（login + enter 5 条、enter + profile 5 条）、生成的会话激活接线 13 条里 12 条被杀、1 条没有测试覆盖（把通知接到 Game Ingress 的 Mod 上的那一行，要真实 NATS 才走得到）、accountctl list-servers 4 条。除那一条没有覆盖的以外全部被杀；其中首轮存活、补了断言之后重跑被杀的有 7 条（account 2、认证器接线 2、list-servers 2、安装器 1，另有 enter 与 login 各有靠测试超时才发现的，已改成当场失败）。
  - 第一种形态的真实进程演练（2026-11-12，单机；当时入口在 game 进程上、三步是登录 / 建角 / 选角，票据由 portal 自己签）：全新 `-template game` 工程装 portal + enter，一个 account 进程加一个 game 进程，真实 NATS / Redis / Mongo / etcd。`accountctl upsert-server` → `/portal/login`（登记前清单里 `registered:false`，登记后 `status:open`）→ `/portal/create-role`（玩家号 100001）→ `/portal/select-role`（票据与 `tcp_addr 127.0.0.1:7000`）→ 真实 TCP 握手成功 → `EnterGame` 第一次 `first=true`、第二次 `first=false`；再登录清单里带回该角色。拒绝：伪造票据 400 / 100002，错凭据 400 / 560102，拿别人的角色并夹带 `account_id` 400 / 560110，伪造握手票据被断开，account 停掉时登录 500。没有跑：多进程共用密钥、独立 Gate、`make dev-run` 的自动登记、生产配置。 这一条描述的是已被取代的形态，最终形态见下一条。
  - **最终形态的真实进程演练**（2026-11-12，单机）：全新 `-template game` 工程装 portal + enter + profile，一个 account 进程（入口监听 `127.0.0.1:8081`）加一个 game 进程（嵌入 TCP `:7000`），真实 NATS / Redis / Mongo / etcd，两个进程日志里没有 WARN / ERROR。`/portal/login` 拿账号票据 → 区服登记前 `/portal/servers` 是空清单、`/portal/enter` 答 560104 → `accountctl upsert-server` 登记 1000（配了地址）与 1001（没配地址）→ `/portal/servers`：推荐 1000，1000 的地址来自目录、1001 `addr_source: none`，两个服 `role: null` → `/portal/enter` 给进服票据与 `127.0.0.1:7000`（再查清单仍是 `role: null`，签票不建映射）→ 真实 TCP 握手成功 → 收到推送 `EnterStatus need_create=true` → 不新建直接 `EnterGame` 被拒（`enter_need_create`）→ `EnterCreate` 空名字被拒（`profile_name_empty`）→ `EnterCreate{Alice}` 成功 → 再发一次 `EnterCreate{Bob}` 答 `enter_created` → `EnterGame first=true`；同一张票据重连：`EnterStatus need_create=false`、`EnterGame first=false`；清单里带回玩家号 100001。拒绝：伪造账号票据 400 / 560111，错凭据 400 / 560102，进服票据冒充账号票据 400 / 560111，没登记的服 400 / 560104；请求里夹带别人的 `account_id` 不起作用（拿到的是票据那个账号自己的清单）；握手时账号票据冒充进服票据、伪造的进服票据、把票据里的服号从 1000 改成 1001，连接都被断开。1001 的票据拿到 1000 的进程上握手：握手成功，推送与 `EnterGame` 都答 `login_elsewhere`。1000 改成 maintenance：没有角色的账号握手被断开，已有角色的照常进入；改回 open 后那个账号新建、进入成功。演练看到的一个行为：**票据是哪个服的，映射就建在哪个服**——1001 的票据在 1000 的进程上握手，account 照样在 1001 上建了映射（清单里那个账号在 1001 有了角色）。这一次没有跑：独立 Gate（见下一条）、account 多副本、`make dev-run` 的自动登记、动态注册表（`Announce`）、合服与换服中的角色、naming 组合、生产配置。
  - **独立 Gate 的真实进程演练，以及它发现的两处**（2026-11-12，单机）：同一个工程改成 account + game（`bootstrap.Options.GameIngress`，认证器用登录模块的 `NewAuthenticator()`，`player_access.tcp.enabled: false`）+ 工程自己装的 Gate 服务（`wiring/gate.NewGateMod`，缺省认证器）三个进程，真实 NATS / Redis / Mongo / etcd，三个进程日志里没有 WARN / ERROR。客户端连 Gate（`127.0.0.1:7100`，入口清单与 `/portal/enter` 给的就是它）：新号握手 → 推送 `EnterStatus need_create=true` → 不新建直接 `EnterGame` 被拒 → 空名字被拒 → `EnterCreate` 成功 → 重发答 `enter_created` → `EnterGame first=true`；同一张票据重连 `need_create=false`、`first=false`；账号票据冒充、伪造、改服号的进服票据握手被断开；maintenance 的服上没有角色的账号握手被断开、有角色的照常进入。与嵌入 TCP 的差异：别的服（1001）的票据在 Gate 上握手直接被断开（嵌入 TCP 是握手成功后答 `login_elsewhere`）；每次握手 `EnterServer` 执行两次。
    - **修复**（codegen）：生成工程的 game 以 `GameIngress.RegisterDiscovery = true` 启动时进程退出（`mod access.player.tcp start: etcd Discovery: service is already registered`）——生成的 bootstrap 固定用自动登记的 etcd Mod，与 Game Ingress 的登记抢同一个 Discovery。现在承载玩家 TCP 的服务经 `playerDiscovery(options, …)` 选 etcd Mod，`RegisterDiscovery` 为 true 时用 `WithoutServiceRegistration()`；`project sync` 之后已生成工程的 `internal/bootstrap/generated.go` 会变，不带这个选项时行为不变。红在真实进程上取得；`TestBootstrapLetsGameIngressOwnTheDiscoveryRegistration` 与生成工程里的 `TestGeneratedGateTransportSelection` 覆盖。
    - **新增**（wiring/gate）：缺省的 `AccountAuthenticator` 认进服票据 `enter:<票据>`（交给 `Accounts.EnterServer`；无效票据答 `ErrUnauthenticated`，不建映射），独立 Gate 不带认证器就能接登录入口发的票据。`TestAccountAuthenticatorAcceptsAnEnterTicket`（先红后绿）。
    - 没有跑：多个 Gate、Gate 或 Game 重启后的重连、跨机、业务服务不叫 `game` 的工程。激活回调不带 Principal 的旁路缓存（30 秒、4096 名）当时没有改，随后改了，见下一条。
    - **新增 / 行为变化**（infra/network/gateway + wiring/gate + codegen + modules/login；维护者 2026-11-12：“改”）：**独立 Gate 下会话激活的通知带上身份**。`gateway.GameDependencies` 与 `wiring/gate.Options` 多一个可选的 `OnActivated func(Binding, uint64, Principal)`：OnActive 成功之后在同一协程调用一次，拿到 Game Ingress 绑定这条会话时自己认证出来的 Principal（含 Claims）的副本；它没有返回值、不能拒绝绑定，自身 panic 被恢复并计入失败指标，仍先于同一绑定的 OnClosed。OnActive / OnClosed 的签名与行为不变，现有调用方不用改。生成的 `SessionObserver` 改为 `SessionActive(registry, principal)`（去掉 `complete`），独立 Gate 接在 `OnActivated` 上、不再包 `OnActive`；login 模块的 `Notifier` 删掉按玩家号记 claims 的缓存（`Remember`、30 秒、4096 名）——登录洪峰时不再有“超出的人收不到 `EnterStatus`”这一条，后台告知的上限（同时 256 条会话）不变。自己实现了 `SessionObserver` 的工程要跟着改签名（未上线，不留兼容）。
      验证：`infra/network/gateway` 新用例 `TestIngressActivationNotifiesThePrincipalItAuthenticated`（顺序、Claims、副本不回写、panic 不关绑定、OnActive 拒绝时不调；“不拷贝”的变异被它杀掉）与包内全部用例；`wiring/gate`、`wiring/physicsroom`；codegen 的 `TestPlayerTCP|TestModuleLogin|TestBootstrapLetsGameIngress|TestSelfSync`；全新 game 工程装 portal + enter + profile 的模块验收（login 32、login+enter 6，场景数不变）与工程自己的测试；新生成的 game-demo build / vet / 自己的测试 / 模块验收。**独立 Gate 真实进程复演练**（单机，account + 走 Game Ingress 的 game + Gate，真实 NATS / Redis / Mongo / etcd）：新号握手 → `EnterStatus need_create=true` → 新建 → 进入、重连 `need_create=false`、坏票据握手被断开、maintenance 的服上有无角色的两种账号，结果与改之前相同，三个进程日志没有 WARN / ERROR。完整测试（门禁脚本、`TestDemo`、`TestModule`、全仓）仍然没有跑。
    - **修复**（modules/enter + game-demo）：登录链路这一轮给 enter 模块加了 `enter_create.go` / `enter_status.go` 两个端点文件，它们用模块 controller 的 `registry`、`nestClient` 与 `find`；game-demo 用自己的 `controller.go` / `enter_game.go` 覆盖模块的同名文件，于是**新生成的 game-demo 编译不过**（`controller.registry undefined` 等 5 处，跑已有的 Gate 回归时发现；这一轮没有跑 `TestDemo`）。`find` 挪到 `enter_status.go`（不被覆盖的文件），game-demo 的 controller 补上那两个字段。修后新生成的 game-demo `go build ./...`、`go vet ./...` 与它自己的 `go test ./...`（51 个包，零 SKIP）通过；全新 game 工程装 portal + enter + profile 的模块验收通过（enter 29、login 32、portal 12、profile 20，联动 6 / 2 / 3）。门禁脚本、`TestDemo`、全仓测试仍然没有跑。
    - **修复**（codegen 测试夹具 + client/dotnet + client/cpp）：**已有的 Gate 联合回归在模块化之后一直是坏的**——`scripts/test-gate-client.sh` / `scripts/test-gate-real.sh`（`TestGateGeneratedBusinessConsumer`，没有私有 NATS 地址时跳过，所以平时的测试发现不了）。game-demo 的经验与等级搬进 profile 模块之后，回归写进生成工程的测试与两个演示客户端还在用搬走的符号。现在：`testdata/gate/load_test.go.txt` 用 `playerentity.ProfileExpPerLevel`，同步字段经 `clientsync.PlayerExp / PlayerLevel` 读（档案是 `profile` / `profile_private` 两个嵌套字段）；`testdata/gate/real_test.go.txt` 读 `Dao().GetProfilePrivate().GetExp()` 与 `Dao().GetProfile().GetLevel()`；C# 演示客户端读 `SyncPlayerDao.Profile.Value.Level`，C++ 的 `tests/gate.cpp` 读 `state.profile().value().level()`。只改测试与演示客户端，没有改产品代码。
      验证（2026-11-12，本机 macOS）：`bash scripts/test-gate-client.sh` 通过（生成工程三条用例、零 SKIP，`PASS C# Gate/PB/Nest/DAO/Sync full/delta/remove/reconnect`）；隔离环境下 `bash scripts/test-gate-real.sh` 通过（`PASS real Gate: Redis account reload, Mongo two-DAO transaction, WAL reopen, transaction replay and cold generated DAO hydration`）；压测分支 `ROOST_GATE_REAL=1 ROOST_GATE_LOAD_SECONDS=3` 跑了一次（290 条普通请求、30 次心跳，通过；只为确认改过的同步字段读取，不是性能数据）。**C++ 客户端那条没有跑**（本机没有 protobuf，`ROOST_GATE_CPP=1` 需要 `ROOST_PROTOBUF_PREFIX`），那两行是照同一个字段改名改的。
  - **本条提交时完整测试没有跑**（维护者 2026-11-12：最后统一跑；合并主线之后已统一跑过，见本节第一条）：只跑了模块验收（全部模块正序 / 反序同装）、`TestModule`、`service/account`、`wiring/account`、`wiring/modulehost`、根包门禁与文档锚点；`scripts/test-modules-generated.sh`（场景数与 portal 那一步的断言已按最终形态改）、`TestDemo`、重新生成 game-demo、全仓 `go test ./...` 留到最后。独立 Gate 部署没有经真实的 Gate / NATS 验证。
  - 边界“portal 的边界”“enter 模块的边界”。**升级要求**：`Accounts` 接口多了六个方法（`ListServers`、`RoleOnServer`、`IssueAccountTicket`、`ValidateAccountTicket`、`IssueEnterTicket`、`EnterServer`），自己逐个方法实现它的替身要补上；account 进程要先于调用它们的进程升级；有区服索引之前登记的服要重新 `UpsertServer` 一次才出现在 `ListServers` 里；已生成的工程 `roost project sync` 之后 `internal/access/player/tcp/server_gen.go` 会变（多了 `SessionObserver` 的接线，行为不变），带 web Mod 而端口块不是 0 的服务的开发配置 `web.addr` 不会被改写（只有新生成的配置按端口块派生）。
- **新增**（modules/login + codegen）：登录鉴权模块（第一种形态，握手只认角色会话令牌；进服票据的握手、会话激活后的告知见上一条）。玩家 TCP 握手校验 account 签发的会话令牌（`session:<player_id>:<token>`），把承载服、原服、角色创建时间、绑定代数与换服标记写进会话；接管生成的鉴权桩与 account 的 collaborators：开发令牌登录（渠道 `dev`，`login.dev_token` 必须以 `dev-` 开头、生产配置里非空即拒绝启动）、Redis 玩家号计数器，渠道入口 `login_channels.go` 缺省全拒。联动 login + enter：会话记的承载服不是本服时答 `login_elsewhere`，不加载也不创建 Player。安装器的 `replaces` 认识的生成桩做成一张表（`generatedStubKinds`），新增玩家 TCP 鉴权桩；桩由这次安装的前置命令生成时 plan 照样列出。场景 19 + 2 条，模块 42 条、安装器 6 条变异全部被杀。只有离线场景；客户端登录入口、渠道验签仍归工程。game-demo 与两个配方尚未换用。
- **新增**（modules/activity、activity_world、activity_alliance）：同一个 activity.Component 与阶段引擎适配 Player、全服/服务器组 Entity 与联盟权威 Entity。初始化→预热→开启→结算→结束，支持固定/日历循环、可信解锁、独立业务流程、异步完成与有界恢复；排行、邮件、跨服汇聚按需接入。空配置不运行活动。个人使用持久定时器，Remote 由权威服务分批扫描，不改 Nest/DataEngine/Sync 契约。33 条定向场景、9 个变异与两轮 race 通过；全矩阵与真实跨进程/存储仍待最终验收。
- **新增**（module 安装器）：已有服务可声明 `existing: true` 追加 Mod/RPC 与缺少的配置段，禁止接管实体；开发/生产/Secret 示例配置一并纳入回滚。代办 configdata，首个有状态定时模块可在计划阶段识别随后补建的主 DAO。

- **新增**（modules/alliance）：独立联盟服务、单写者路由 RPC、game Mirror、Player 展示组件与建盟/捐赠/领奖三个跨域 Saga；与 enter/rehome 联动，进入时按权威成员关系对账，HomeSID 按入盟批次与旧 SID 条件修正。HomeSID 仅用于尽力通知，联盟成员允许换服；普通联盟写不用 Saga。demo 删除重复联盟代码，统一 alliance 名字，未保留旧 guild API/字段兼容。
- **新增**（module 安装器）：模块可声明独占新服务、RPC、额外组件及 Saga；实体回执与生成失败一起回滚。自动代办 saga/Mirror，已有只读 Mirror 可提升为 Remote 写 Mod；新增服务开发 WAL 目录隔离。demo 的自有 PlayerOwners 在模块消费者启动前接入，启动与业务逻辑分开。
- **修复**（demo）：分区配置读取错误不再放行换服；模块迁移后真实依赖脚本、Robot 场景入口与监控指标来源一并更新。

- **新增**（modules/matchmaking、matchroom）：本服单排/完整队伍匹配，持久意图、未知结果保护、取消竞态与结果补查；MatchID 持久映射到唯一 RoomID，固定名单准入。turn-pvp 接入客户端匹配至回合链路；不使用 Saga，不改 Nest/DataEngine/Sync。
- **整理**（modules/team、demo）：Team 生命周期使用正式构造入口；队伍冻结与事务内 OnTeamChanged。demo 社交队伍迁入模块，分区视野保留，Player 引用改为 Team.TeamID，旧 PB/配置不兼容（先 TeamCreate，TeamResponse.Info，规则默认 8 人/60 秒）。真实跨进程验收仍待最终批次。

- 业务模块新增 team：共享 Remote 权威队伍，建队/入队/离队与 Player 引用在同一 Nest 事务中提交；邀请有界、队长交接、解散后惰性核对、rehome 双向互斥。安装器可代办 remote_entity Mod；未改三大核心模块。匹配与匹配房已在本轮 R7 补齐。
- 需求命名收敛：联盟新模块统一 `alliance`；activity 核心定义为通用时间阶段框架，排行与发奖按需联动（本轮 R9 已实现，边界见模块说明）。

- 业务模块：shop 商品目录使用配置表与道具引用校验；新增 rules 统一在 Player Nest 中读取体力/商店 PB 规则，进入或重连后推送，RulesGet 可补取。shop / stamina 自动依赖 rules / enter；不包含热更广播。

- 业务模块：wallet/shop/stamina/leaderboard 登记点及真实 task 消费者；task 配置表、事件索引、每日/每周/永久、前置链与道具奖励。去重回执不重复上报，跨服务排行通知明确为尽力推进。
- 新角色完成首次进入的建档事务后默认 1 级，不触发升级奖励；profile 依赖 enter，attribute 同事务按初始等级建立属性。购买不默认使用 Saga，普通购买/领奖继续使用 Player Nest 事务。

- **新增**（modules/mailbox + profile）：升级奖励邮件联动，零配置缺省不发奖；一次连升只产生一份工程定义的总奖励，附件在升级时冻结进同一 WAL effect。模块启动可靠消费者，Mongo inbox + EffectID 发件去重，App 排空订阅；demo 删除自有升级 effect/消费者，只保留奖励规则与热更点。旧 demo 的 player.level_up 不自动兼容，当前 topic 为 mailbox.profile_reward；非法热更奖励现在拒绝并回滚升级，消费时不再重新取奖励。联动 10 条、6 个变异和定向 race 通过；真实联合验收仍待最终批次。

- **新增**（modules/purchase）：付费发货模块，Redis 按玩家分配连续序号并保存不可变奖励，Player 游标与奖励同一笔严格事务；确认后删除待发记录，不保留随历史订单增长的 Player 回执表。默认金币、bag 道具和 enter 补发联动；平台终态且无在途投递才允许发货/清理，退款结清只推进游标。platform 新增可选 CallbackVerifier，强制 HMAC 之后、记单之前执行；模块的工程渠道缺省拒绝。demo 使用模块，Player schema 3 → 4，删除旧 PurchaseClaims 与独立 drain；不兼容旧生成工程/订单格式，不自动转换生产数据。验证及容量/恢复边界见 [模块说明](modules/purchase/README.md)。

- **新增**（modules/gm）：运维命令登记与审计，wallet / bag / profile / mailbox / rehome 按 `with/gm` 接入；复用 ops token，命令要求 operator 与 note，拒绝在 `result.data.code` 返回业务码。demo 的相应命令迁入模块，经验发放仍保留 Player + World 双实体事务。补偿邮件改为显式 `request_id` 与统一 `attachment`，旧平铺奖励参数不再接受。

- **新增**（modules/servertime）：服务器时间模块。协议 `ServertimeSync`（拉取，原样带回 `ClientTick`）与推送 `ServertimeNow`：业务时间、当前业务日、前后两个业务日、本业务日起点、下一次每日重置的时刻、业务时区的偏移与名字；纯函数 `servertime.At(nowUnixMilli)` / `Now()` 与 `clock.BusinessDay` 同一份日历。联动 servertime + enter：每次进入游戏推一次，推送不成只记日志。不挂实体、无状态；偏移与日历只在启动时读，不做“时间被拨动”的广播。场景 12 + 3 条，26 条变异全部被杀。checkin / task / stamina / shop 给客户端的注释改为指向它下发的业务日。只有离线场景，未验证真实 TCP 与独立 Gate。
- **修复**（scripts/test-modules-generated.sh）：两处“安装后的文件不带占位符”的检查写成 `! grep …`，在 `set -e` 下取反的命令不触发退出，这条检查从未生效；改成明确的 `if grep …; then exit 1; fi`，并只认安装器的占位符（Go 的复合字面量里也有 `{{`）。

- **修复**（modules/rehome）：**旧 Commit 的 stale 被误判为未提交，解除了已迁出玩家的源服保护**（`fix/core-game-server-review` 的续审 RV-20261111-BM-04，P1）。
  - 缺陷：换服 A 提交成功而应答丢失 → 角色在目标服又发起并中止了 B（account 的 `LastTransfer` 只剩 B）→ 源服重发 Commit A 得到 `ErrTransferStale` 与当前绑定（已在目标服、绑定代数已加 1）→ 驱动器当成“没提交”，`Settle(Aborted)` 撤掉交出屏障、删掉迁出记录、清掉意图，源服又能写这名玩家，带换服前 claims 的进入请求也被放行。中止一侧同理：重发的 Abort 对一个已被覆盖的 ID 会“成功”。
  - 根因：`conclude` 丢弃 Commit / Abort 带回的 `RoleBinding`，只按错误码推断这个换服 ID 的终态；而 account 按 ID 只认在途的与最近了结的那一次（[PLAYER-MIGRATION §7.5](docs/framework/PLAYER-MIGRATION.md)）。
  - 修复：account 一旦明确回答，结论由带回的**当前绑定**判定（`judge`：在途的是不是这个 ID、承载服是不是本服、绑定代数相对发起时走了几步）。归别的服 → 按已提交落定，屏障保持（没交出过的补交）、迁出表记他现在的服、意图不动；承载服是本服且代数没变 → 这一次没有成；代数至少 +2 → 换走又换回，撤旧屏障；对不上的组合不下结论、重问。没带回绑定时读一次。发起结果未知时的中止、发起被拒带回的绑定、进入时的意图对账（`Arrive`）用同一个判断。`Directory` 的契约注释同步改写。
  - 修前的红（真实 `account.Service` 内存存储，未修的驱动器）：`TestRehomeLostCommitReplyIsSettledByTheCurrentBinding`——`a later transfer is in flight: account says server 1001 (epoch 1); source has held=false tracked=false to=0 cancelled=true admit=<nil>`；`TestRehomeLostAbortReplyIsSettledByTheCurrentBinding`——`a later transfer was committed: account says server 1001 (epoch 1); source has held=false tracked=false …`；`TestRehomeReconcileOnEnterIsSettledByTheCurrentBinding`——`the intent of a player the account service binds to another server was reconciled away`。另有 `TestRehomeJudgeReadsOnlyTheCurrentBinding`、`TestRehomeBindingThatDoesNotAddUpIsAskedAgain`、`TestRehomeBeginThatFindsThePlayerMovedAwaySettlesAsDeparted` 钉住判定本身、对不上的绑定与发起时才发现已被换走。前三条用例覆盖应答丢失的是 Commit / Abort × 之后的换服在途 / 已中止 / 已提交 / 换回本服，各断言屏障、迁出表、意图与旧 claims 的进入结果。
  - **行为变化**：换服的日志结论从“committed / aborted”改为按绑定描述；“换走又换回”时驱动器直接撤旧屏障。**升级要求**：无（account 没有改）。
- **修复**（modules/rehome + game-demo）：**换服前的检查通过之后可以失效，demo 仍带着公会提交换服**（续审 RV-20261111-BM-05，P2，出处同上）。
  - 缺陷：demo 只在 Prepare 事务里查一次 `PlayerDao.GuildID`。之后客户端还连着，写闸门（`PlayerOwners.Admit`）不看迁出标记，`JoinGuild` 仍可发起，成员通知照常把公会写进档；后台离开与提交不再验证。队伍是同样的一次性检查。
  - 根因：检查是“申请那一刻”的事实，而从申请到交出实体之间没有东西挡住变化；模块又把离开钩子排在断开会话之前（偏离设计 §2），钩子即使去查也查不到稳定的事实；`GuildID` 还只是允许通知丢失 / 乱序的展示副本。
  - 修复（模块，通用的那一半）：`Reserve` 打上“离开中”标记起，这名玩家新的请求在接入边界的写闸门被拒——缺省迁出表第一次用到时把自己发布成写闸门（`rehome.AdmitMessage` 给有自己闸门的工程用，`ExemptFromGate` 豁免进入游戏那条消息）；`Residency` 多一步 `Quiesce`（断开会话，等这名玩家一条会话都不剩——读循环串行分发、会话在读循环退出后才摘掉，所以这就是“标记之前准入的请求都执行完了”）；受理之后的顺序改回设计的 **安静下来 → 复核事务内检查（`Profile.Recheck`）→ 离开钩子 → 交出实体 → 提交**，任何一步不成都中止。
  - 修复（demo）：驻留表在 `Admit` 里拒绝迁出表里的玩家并实现 `Quiesce`；离开钩子向联盟服务问权威的成员卡（`Membership`）——是成员、有入会预留在途、或者问不到，都中止；队伍由复核在事务里重查（入队与写档同一笔事务，排空之后档里的 `TeamID` 就是事实）。成员通知不经闸门，照常写档。
  - 修前的红（未修的 core 上重新生成 game-demo，正式驱动器 + 真实 Nest / Player / 驻留表 / account）：`TestRehomeIsAbortedWhenTheGuildCheckStopsHoldingAfterTheApplication`——`a JoinGuild request sent after the leaving mark was answered <nil> at the write gate, want rehome_moving`；`TestRehomeAsksTheAllianceServiceBeforeHandingThePlayerOff`——`the alliance service says he is a member: the player was moved out although the precondition no longer held`；`TestRehomeWaitsForARequestAdmittedBeforeTheMarkAndThenAsks`——`the move never waited for the request admitted before the mark`；`TestRehomeIsAbortedWhenThePlayerJoinedATeamAfterTheApplication`——`joined a team after the application: the player was moved out …`。模块一侧：`TestRehomeApplyWalksEveryStepInOrder` 在旧顺序上红（`got leave scene | close … | handoff … | commit …`）。
  - 仍然开着的窗口：入会请求已发出、比离开钩子的询问晚到联盟服务；别人替他改成员关系（GM 代加入、会长批准）发生在询问之后；推送失败时被提前摘掉的连接与独立 Gate 部署不在排空的保证里。
  - **接口变化**：`Residency` 新增 `Quiesce(ctx, move)`，`Profile` 新增 `Recheck(ctx, move)`；`RehomePrepare` 对同一个换服 ID 的重发改为重跑事务内检查。自己实现 `Residency` 的工程要补 `Quiesce`，并让自己的写闸门拒绝迁出表里的玩家。模块场景数 30 → 40（`modules/rehome/module.yaml`、`scripts/test-modules-generated.sh`、模块目录同步）。
  - 文档：换服方案“审查之后的修正”、[PLAYER-MIGRATION §7](docs/framework/PLAYER-MIGRATION.md#7-单个玩家换服account-一侧)、demo WALKTHROUGH。
- **新增**（modules）：场景线 actor / scene / monster / attribute / equipment / combat / dungeon / terrain，以及 naming / cdkey / notice / gacha / friends / idle；正式模块安装、独立协议与固定场景验收。scene 包含多地图/分线、区域与交互、按地图排空、附近聊天及显式公开视图；terrain 使用持久块/建筑与投影重建。模块的本地/跨服、持久化及外部依赖验证边界见 [目录](modules/README.md)，不把替身提交器场景视作生产验收。
- **接线**（codegen/wiring）：模块代办 heartbeat / directory Mod 与 attribute feature；支持附加 DAO 聚合声明和显式 Sync packer，拒绝覆盖业务视图。Nest 发布所属 EntitySync Manager 能力，模块复用同一个实例；`RequestMultiSettled` 供外部执行器等待真实多实体请求完成并排空，不改变业务加锁/提交语义。
- **整理**（game-demo）：属性、装备改用模块；移除重复组件/handler/协议，Robot 使用 EquipmentEquip；升级奖励钩子只发事件，属性成长由模块登记点负责。Player 持久 schema 升至 3，旧 schema 2 数据明确拒绝；使用新数据目录/数据库，不复用旧 WAL，本轮不提供旧格式兼容。
- **修复**（gameplay/skill/combatcomponent）：伤害、治疗、护盾及状态效果的成功结果补齐 `ExpectedFailureNone`，避免真实 Runtime 拒绝合法效果；包含无变化与免疫路径。保留 Runtime 的严格检查，红绿证据及原因见 RV-20261112-01。
- **修复**（codegen/nest）：生成包装器与 Sender 的导入恢复为源文件作用域，避免两个合法 handler 文件对不同业务包使用同一别名时，组合工程出现重复导入和错误类型。保留跨文件 Remote 请求元数据及其独立访问器生成；见 RV-20261112-02。
- **本批验证**：完整模块脚本通过，29 模块正序/反序两个工程各 598 PASS / 0 SKIP，build/vet/ID/漂移、全包测试和重复安装通过。新 game-demo 774 PASS / 14 条预期 SKIP；模块验收 229/0。全仓首轮两处失败已修复并在原入口补测，组合验收发现的导入作用域和聚合恢复夹具问题也已关闭；完整计数、红绿证据与未覆盖范围见本批验收。不包含真实存储、跨机或性能结论。

- **新增**（codegen/modules）：`roost project new -recipe casual|turn-pvp` 复用 game 底座、模块安装、自动联动、ID 与自身同步；支持自定义业务服务，失败不发布半个工程。生成正式 Account session 认证器与业务 `RECIPE.md`；平台身份/角色号分配、匹配/胜负保留明确接入边界。配方内层安装延后依赖解析，`--skip-deps` 不再提前执行 tidy，普通 module add 仍校验依赖。
- **新增**（modules/enter）：事务内 `OnFirstEnter` 登记点，先执行业务 firstEnter 再按名字执行钩子，最后写初始化事实；休闲配方用它发初始金币，提交失败整笔回滚，重复进入不重复发放。enter 验收 11 → 14；未改 Nest / DataEngine / Sync 底层。

- **验证**（本轮配方）：休闲 / 回合接线场景 9 / 7 条，普通与 race 通过；真实 TCP/Robot/PB/Nest 两条链路通过，Account/跨服务客户端与持久提交仍为替身。三项行为变异、301 条模块组合、新生成 game-demo 724 条场景通过；全仓 9,736 PASS / 99 条条件 SKIP / 0 FAIL，收尾依赖解析调整另作定向复验。范围与复跑说明见交接。

- **修复**（service/account）：**换服的迟到 Begin 留下无法自动收尾的目标占位**（`fix/core-game-server-review` 的审查 RV-20261111-BM-01，报告）。
  - 缺陷：Begin 写了 `Role.Transfer`、停在目标 slot 创建之前；Abort 记已中止，看到目标 slot 不存在就收尾并记 `Settled`；恢复的 Begin 依据旧的角色记录建了占位、不复核，返回成功与旧的“换服在途”。之后重发的 Abort、`SelectRole` 都因为 `Settled` 跳过清理，往同一个服的新 Begin 得到 `ErrTransferInProgress`、同服建角得到 `ErrRoleLimit`，名额被一次已中止的换服永久占住。
  - 根因：占位与角色记录不是一次原子写，而“占位写完”没有与角色当前的结论对账；`Settled` 被当成“以后也不会再有占位”。
  - 修复：Begin 占完位再读一次角色，不认这次换服了就撤掉占位，答 `ErrTransferStale`（已中止、已提交）或 `ErrTransferInProgress`（在途的已是另一次）并带回当前绑定。删占位收成一个入口 `releaseStrayHold`：先读 slot、再读角色，只有“slot 在角色的绑定服上”或“角色在途的换服就是它（ID、目标服、绑定代数都对）”才作数，其余按版本与身份条件删除；中止的收尾、迟到的 Begin / Commit、下一次 Begin（`admitTransfer` / `holdTarget`）、账号在那个服的 `CreateRole` 都走它，已中止的记录即使 `Settled` 也每次再看目标服。所以“占位刚写完进程就退出”由之后的入口收尾；已提交的正式 slot、新一次换服的占位不会被删。代价：最近一次了结是中止的角色，每次 `SelectRole` 多读一次目标服的 slot。新计数 `role_transfer.stray_hold_released`。
  - 修前的红（在修复之前的代码上跑新用例，Memory 与隔离 Redis 相同）：`TestABeginOvertakenByAnAbortLeavesNoHold`——`the overtaken Begin = {… Transfer:0x… LastTransfer:<nil>}, <nil>; want ErrTransferStale carrying t-1 as aborted`；`TestAHoldWrittenAfterItsAbortIsReleasedByTheNextEntry`——`the stranded hold is still on the target: {… TransferID:t-1 BindEpoch:1}`、`begin transfer t-2 …: account: another role transfer is in progress: role 1000001 is moving to server 2 (transfer t-1)`、`CreateRole on the target = …, account: role limit reached for this server: role transfer t-1 holds the slot …`；另有 `TestABeginOvertakenByACommitKeepsTheCommittedSlot`、`TestABeginOvertakenByAnotherTransferKeepsItsHold`、`TestACommitOvertakenByAnAbortReleasesTheHoldItRecreated/the_hold_reply_is_lost`、`TestAStrayHoldDoesNotDisplaceTheTransferInFlight`。交错用 channel 固定在占位写入之前 / 之后，不靠 sleep。
  - **行为变化**：被了结抢先的 Begin 现在答 `ErrTransferStale` / `ErrTransferInProgress`（修前答成功，或在已提交时答 `ErrRoleLimit`）。**升级要求**：无（没有新的必填存储字段）。
- **修复**（service/account + modules/rehome + game-demo）：**连续中止之后，旧的 Begin 原样重放会把已取消的换服重新发起**（审查 RV-20261111-BM-02，出处同上）。
  - 缺陷：`Begin A(epoch=0) → Abort A → Begin B(epoch=0) → Abort B → 重放 Begin A(epoch=0)`，最后一步成功，重新写入 `Transfer A` 与目标占位。模块 rehome 在“Begin 结果未知”与“意图对账”时靠 `AbortRoleTransfer(id)` 拿确定结论，这个结论跨不过下一次中止。
  - 根因：只保存最近一次了结的 `LastTransfer`，中止不推进任何代数；B 的中止盖掉 A 的记录之后 A 成了“没见过的 ID”，而它带的 `ExpectEpoch` 一直合法。
  - 修复：新增**换服尝试序号** `Role.TransferSeq`——每受理一次发起、每记下一次中止（含中止没发起过的 ID）加 1，只增不减；`RoleBinding.TransferSeq` 给出，`TransferRequest.ExpectSeq` 必须是当前值（0 不是“不检查”），在途 ID 的重发不看它。`BindEpoch` 不变（仍只在提交时加 1）：它是绑定的代数，会话 claim、slot、rehome 判断“换回来了”都按它，中止不改绑定所以不能动它。没有采用“多记几个最近的 ID”：淘汰之后仍然挡不住。
  - 调用方：模块 rehome 的驱动器发起时带 `ExpectSeq`（联动场景 `TestWithRehomeEnterClearsAnIntentWhoseTransferNeverHappened` 加“之后又有一次发起与中止，迟到的发起仍被拒”）；demo 的 `accountctl transfer-role begin` 带上读到的序号。**自己直接调 `BeginRoleTransfer` 的代码要先读 `RoleBinding` 并带上 `ExpectSeq`**：零值只对从没发起、中止过换服的角色成立；读绑定与发起之间有别的发起或中止落地时得到 `ErrTransferStale`，重读再发。
  - 修前的红：`TestAnAbortedTransferCannotBeRevivedAfterLaterAborts`——`round 0: replayed Begin old = {… Transfer:0x… LastTransfer:0x…}, <nil>; want ErrTransferStale with nothing in flight`；`TestAbortOfAnUnknownTransferFencesALateBeginAcrossLaterAborts`——`after two aborts of ids that never began: the late Begin lost-1 = {…}, <nil>; want ErrTransferStale`；rehome 联动场景——`a late begin of lost-1 after another transfer was aborted: binding = {… Transfer:0x…}, err = <nil>; want refused as stale`。
  - 仍然存在的边界：按 ID 只认得出在途与最近了结的那一次——调用方拿早已了结的 ID、带着当前的代数与序号重新发起会被受理；重发一个已被覆盖的 ID 的 Abort 会被当作“中止没发起过的 ID”再记一次。
  - **升级要求**：account 与调用它换服接口的 game 一起升级（旧 game 不带 `ExpectSeq`，角色一旦发起或中止过换服，它的 Begin 都会被拒）。旧的角色记录没有 `transfer_seq`，按 0 处理。
  - 文档：[PLAYER-MIGRATION §7](docs/framework/PLAYER-MIGRATION.md#7-单个玩家换服account-一侧)（模型、不变量 4、接口表、收尾与占位谁来撤、runbook）、换服方案 §3.1 末尾。验证：`go test -race ./service/account/... ./wiring/gate/...` 在 Memory 与本机隔离 Redis 上各一遍通过；12 处变异（去掉对账、去掉各入口的撤占位、不比较 / 不推进序号等）逐个变红。
- **修复**（modules/wallet）：**`WalletComponent.Add` 扣 `math.MinInt64` 绕过余额不足检查，写出负余额**（审查 RV-20261111-BM-03，出处同上）。
  - 缺陷与根因：不足的判断是 `delta < 0 && coins < -delta`，`delta == math.MinInt64` 时取负还是它自己，比较恒为假，随后把 `coins + delta` 写进余额；`Apply` 经它扣款，还留下一条成功回执。模块自带的消费协议先要求正的 `Amount`，走不到这里；受影响的是文档推荐给服务端别的功能用的 `Add` / `Apply`。
  - 修复：用加法判断（`coins + delta < 0`，`coins` 非负时不溢出），并且存着的余额已经是负数时任何扣款都按不足拒绝（负余额加 `MinInt64` 会回绕成很大的正数）。拒绝时余额与回执都不写。
  - 同类写法排查：`modules/*/files`、`modules/*/with` 里其余对 int64 取负的地方只有三处（`wallet_spend` 的 `-request.Amount`、stamina 与 shop 的 `Add(-cost)`），取负之前都已确认为正，没有同样的问题。
  - 修前的红（未修的 core 上重新生成工程）：`TestWalletDebitOfTheMinimumIntegerIsRefused`——`balance 0: Add(MinInt64) = -9223372036854775808, <nil>; want wallet_short`；`TestWalletRejectedCommitRollsBackAddAndApply`——`Add(MinInt64) after the rollback = -9223372036854775708, <nil>; want wallet_short`。
  - 场景数 9 → 14（`modules/wallet/module.yaml` 的 `verify.pass`、`scripts/test-modules-generated.sh`、模块目录同步）：新增的五条经只在测试里登记的 Nest handler 直接调 `Add` / `Apply`——扣 `MinInt64`、普通不足、加到 int64 上限与再多 1、提交被拒后回滚、负余额。**升级要求**：已经装进工程的 wallet 是业务代码，不随 core 升级：照这一条改 `game/entities/player/wallet_component.go` 的那一行。

- **新增**（modules + game-demo）：**业务模块 rehome——单个玩家换服（改绑 game sid）；enter 的进入前检查；game-demo 接上换服**（维护者 2026-11-11：“以模块方式，底层的放在框架内”；底层是下面两条：account 的换服接口与 DataEngine 的交出实体）。
  - 模块 `rehome`（30 条场景）：申请协议 `RehomeApply` 与服务端入口 `Move`；驱动器按“记意图 → account 发起 → 离开钩子、断开会话、交出实体 → account 提交 → 目标服首次进入时到达”走，每一步失败的去向与崩溃后的向前恢复见换服方案；`Directory`（缺省是 account）与 `Residency`（缺省是断开会话 + `HandOffEntity` + 进程内迁出表，工程可以换成自己的）两个接口；换服前检查、离开时、到达后三个登记点；给 saga 准入用的 `rehome.Binding`；规则（可去的服、冷却 7 天）在业务文件里。只有一个服的工程装上能用：换到不存在的服由 account 拒绝。
  - enter（场景数 6 → 11）：进入前检查 `OnEntering` / `RunEntering`（在加载 Player 之前执行，返回带码错误就否决这次进入）与进入骨架 `Enter`。联动 rehome + enter（5 条）：正在换服答 `rehome_moving`、绑定在别的服答 `rehome_elsewhere` 并给出目标服、源服重启后把停在半路的换服接着做完、首次进入目标服时到达、意图对账。
  - game-demo：生成时安装 rehome；`PlayerOwners` 实现驻留与迁出表；赠礼与公会 saga 的属主核对改为按**当前绑定**回答（换服中退回不带地址、绑定别处退回并给出新 sid），v1.44.0 留下的钩子 `playerMoving` / `notMoving` 与 TODO 删除；登录先过进入前检查；GM 命令 `gm.player.rehome`；demo 自己的换服前检查拦住在公会、在队伍、本服开着分区场景三种情况。
  - 验证：模块验收（只装 rehome、与全部模块一起装、两种安装顺序）与变异自检（96 条杀 95 条，存活的一条是 enter 的端点绕过骨架，没有用例）；生成工程里 `TestAStepForAMovingSenderIsBouncedBackToTheSender` 改用真实的 `account.Service` 与两张驻留表；合并主线（服务级接线点与 skillbook、模块自带实体与 room、turn 的持久定时器）之后统一跑了一次完整测试，全部通过：重新生成 game-demo，build / vet / id check / generate --check，`go test ./...` 49 个包、无 FAIL，`roost module verify` 十三项全对；`scripts/test-modules-generated.sh`（十五个模块、五组联动，脚本运行期间未改动）；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'`；全仓 `go test ./...` 164 个包。**只有离线验证**：真实的交出实体、两个 game 进程加 account 的演练、每个阶段后 kill -9 没有做；demo 接线没有做变异自检。边界。

- **新增（业务模块 A3）**：模块可用 `timer_types` 申请实体内持久定时器类型；复用已有组件或在安装事务内补齐，类型与归属有清单校验，回调登记与生成失败一起回滚。新增 `turn`（依赖 room）：固定名单的顺序回合、成功命令序号与最后一次重放、持久超时、不追帧、PB 接入；25 个离线场景。无默认胜负规则、自动广播或真实存储/网络容量结论。使用方式见 [turn](modules/turn/README.md)。

- **新增**（gateway）：独立 Gate 转给 game 的会话（`infra/network/gateway` 的 `gameSession`）也实现 `ConnectionID()`，与直连 TCP 的会话一致：它标识物理连接（Gate binding 里的连接 nonce），不是可跨重连复用的账号会话，只读。room 模块用它隔离旧连接迟到的进出请求。随“模块自带实体与 room”那一笔提交进来，当时没有单列。
- **新增**（modules / codegen）：模块清单 `entities` 支持自带 Entity、DAO、lifecycle 与实体号分配；安装事务包含服务 owner / handler / shutdown 接线，失败整体回退，重复安装保留业务修改。新增 `room` 基础模块：1～64 席、房主交接、进出、CAS 重连、服务端开房与断线入口，22 条离线场景。房间操作同时检查可信连接 nonce 与持久代际，Gate 代理 Session 补齐只读 `ConnectionID()`；旧连接迟到的 Join/View/Leave 或断线不能影响新连接。自动断线订阅、房间广播、匹配移交与回合超时不在本批。详见 [room](modules/room/README.md) 与交接。 验证：全仓 164 测试包通过；13 模块 + 4 联动 228 PASS / 0 SKIP；重新生成 game-demo 670 PASS / 14 预期 SKIP；Room/Gate 定向 race、三项变异自检、build/vet、ID 与生成物漂移检查通过。


- **新增**（业务模块 A1）：清单 `runtime` 声明服务级启动入口，安装记录保存 service、requires 与 runtime；生成 `modules_gen.go` 服务适配层，bootstrap 使用 `NewWithModules()`。保留业务 Service 文件及其可选接口；模块按依赖在业务 Init 前启动，业务先停、模块反向停，部分启动失败可清理、停机失败保留依赖供重试。生成过程与其他产物一起暂存提交，重复安装不变。接线契约见 [modules](modules/README.md#服务级启动与停机)。
- **新增 / 统一实现**（skillbook + game-demo）：技能目录模块提供启动编译与 `SkillCatalog` 查询，同一份目录经 Registry 发布；JSON 和编译环境归工程。demo 只覆盖技能 JSON，删除 controller 的第二份目录缓存，消息号改由模块分配；场景使用本服务自己的 Nest 同步观察器，兼容服务适配层。模块自带 8 条场景和供 doctor 使用的目录编译检查。升级不兼容旧生成工程，请重新生成；不含技能执行 Host 或热更新。
- **本批验证**：全仓 `go test -timeout 30m ./...` 164 个包通过；模块生成脚本 12 模块 + 4 联动共 206 PASS / 0 SKIP；新 game-demo 670 PASS / 14 显式开启项 SKIP、47 个有测试的包通过，build / vet、模块验收 135/0、ID / 生成漂移通过；独立 skill 自定义工程 177 个模块场景通过，新工程复验两项 doctor 问题已修。三项变异自检有效；根包和文档锚点通过。边界与复跑入口见 业务模块交接 §2.1；真实依赖验收未做。


- **新增**（dataengine）：**交出实体 `Runtime.HandOffEntity` / `EntityHandOff.Release`**（单个玩家换服的源服一侧，方案 §3.2；业务经 `wiring/dataengine` 的 `Mod.HandOffEntity`）。把一个实体的写权交给另一个进程之前，本进程先保证“写过的都在库里、不会再被重放”，并从此不再写它，直到显式 `Release` 或进程退出。只加入口：`UnloadEntity` 与投影、checkpoint 路径的行为不变（`reserve` 多一次空表判断）。
  - 与 `entity.unload` 的差别：实体不在内存里也立屏障；排空投影之后还要等 WAL checkpoint 盖过该实体的记录，再卸载；屏障返回后保持。保持期间写到该实体的事务（含冷加载之后的写入、新建与删除它的记录）在 WAL 准入处以新错误 `ErrEntityHandedOff` 拒绝并回滚（同时满足 `nest.ErrCommitRejected`）；它不是“稍后重试”，与 `ErrEntityUnloading` 互不满足 `errors.Is`。交出进行中、结论未定时拿到的仍是可重试的 `ErrEntityUnloading`。
  - 为什么等 checkpoint（先写用例证实）：单 mutation 快路记录不写事务标记，重放只靠文档上的 `_version` 与 `_last_tx`；“已投影、checkpoint 未确认”时另一个写者推进了文档，重放就是 fatal 的 `ErrProjectionConflict`——同一进程的下一轮回放 fail-stop，重启后启动恢复失败。刻画用例 `TestUnconfirmedProjectionReplayedAfterAnotherWriterAdvancedTheDocument`（替身）与 `TestRealMongoUnconfirmedProjectionReplayedAfterAnotherWriterAdvancedTheDocument`（真实副本集）在改动前的代码上通过；带事务标记的记录重放安全。
  - `Release(ctx) error`：交出不拦加载，期间被读回内存的实例只读且可能落后于库，所以 `Release` 先卸载此刻常驻的实例再撤屏障（卸载不掉返回 `ErrEntityUnloadBusy`、屏障保持）。调用方先断开会话、离场景、退订再交出；只在本进程（重新）拥有写权后 `Release`。重复交出幂等；旧返回值不会解除之后的另一次交出；`HandOffEntity` 与 `Release` 在业务 worker 上直接返回 `fctx.ErrBlockingInBusinessWorker`；失败是确定的“没有交出”（沿用 `ErrEntityUnloadBusy` / `ErrEntityUnloadTimeout` / `ErrEntityUnloadNotPersistent`），屏障撤销。不是完整 Entity ID、Remote 托管实体（`ErrEntityHandOffUnsupported`）拒绝。屏障只在内存里，不新增持久状态。
  - 指标与统计：`dataengine.entity_handoff.total{result}`、`dataengine.entity_handoff.admission_rejected.total`、`dataengine.entity_handoff.held`；`ProjectorStats.HandedOffEntities` / `HandOffAdmissionRejected`。
  - 文档：[guide/03 “交出实体”](docs/framework/guide/03-dataengine.md#交出实体handoffentity)（契约、调用约束、与卸载的区别、用法）、[impl/03 §2 第 13 条](docs/framework/impl/03-dataengine.md#2-必须保持的契约)（顺序、等 checkpoint 的做法、变异记录）、换服方案 §3.2 改记结论。
  - 验证（先红后绿，红在只有 `UnloadEntity` 行为的骨架上取得）：`go test -race ./framework/dataengine/... ./wiring/dataengine/...` 通过，`entity_unload_test.go` 未改；十条 `TestEntityHandOff*`（返回后写入仍被拒、未加载的实体、等 checkpoint 与超时 / fence、重复交出与两次 Release、各种拒绝、与运维卸载互斥、并发写入、停机、订阅者重载）；`wiring/dataengine` 的 `TestModHandsOffAnEntityUntilReleased`；真实副本集（本机隔离环境，`-tags integration`）两条。没有跑两个真实进程的换服演练。
  - **升级要求**：无。没有调用 `HandOffEntity` 的进程行为不变。

- **新增**（service/account + wiring/gate + game-demo）：**单个角色换服的底层（account 一侧）**（方案 §3.1，一期；游戏侧的停写、交出实体与业务模块还在实施，端到端尚不能用）。
  - 接口（`Accounts`，经总线）：`RoleBinding`（只读）、`BeginRoleTransfer`（登记换服并在目标服占位）、`CommitRoleTransfer`（改绑，`BindEpoch` 加 1）、`AbortRoleTransfer`（撤销，ID 记为已中止）。角色记录定结果（已提交的不能被中止、已中止的不能被提交），slot 先加后删，任何一步之后停下重发同一个请求补完，同一个 ID 幂等。新错误码 `ErrTransferStale`（560118）、`ErrTransferInProgress`（560119），两种拒绝都带回当前绑定。不上总线的 `Admin.CommitRoleTransferWithNote` 给人工提交用。
  - 数据：`Role` 加 `BindEpoch`、`Transfer`、`LastTransfer`；`Slot` 加 `TransferID`（占位标记）、`BindEpoch`；`Session` 加 `Transfer`。**`Role.ServerID` 的含义改为“当前绑定服”**（没换过服的角色不变）。目标服的占位对 `CreateRole` 一律 `ErrRoleLimit`、对 `ResolvePendingCreation` 是 `ErrNotResolvable`（建角判定表新增一类 slot）。
  - 认证器：Gate 的 `AccountAuthenticator` 与 game-demo 嵌入 TCP 的 `auth.go` 多写两个 claim——`BindEpochClaim`（总是写）、`TransferClaim`（换服在途时写，`account.TransferClaimValue` / `ParseTransferClaim`）；原有 claim 不变，在途的角色仍按源服路由。
  - 工具：game-demo 的 `cmd/accountctl` 加 `show-role -player`、`transfer-role begin|commit|abort`（`-note` 必填，写进角色记录）。人工提交的前提是源服已把玩家排空卸载，或源服进程已退出且 `sidmove wal-drained` 通过。
  - 文档：[PLAYER-MIGRATION §7](docs/framework/PLAYER-MIGRATION.md#7-单个玩家换服account-一侧)（契约、每个接口中途停下后的重跑、runbook）、[Service 篇 §4](docs/framework/guide/09-services.md#4-关键业务边界)；边界、与方案的出入、待维护者确认的四项。
  - **升级要求**：无。旧的角色与 slot 记录没有新字段，按代数 0、没有换服处理；account 与调用它换服接口的 game 一起升级（旧 account 没有这四个方法）。
  - 验证：`go test -race ./service/account/... ./wiring/gate/...` 通过（account 的用例在 Memory 与本机隔离 Redis 上各跑一遍）；`wiring/integration` 的 `TestAccountRoleTransferRunsOnRedis` 在真实 Redis 上通过；重新生成的 game-demo build / vet 与 `./cmd/accountctl`、`./internal/access/...` 测试通过。Redis Cluster 与真实进程演练没有跑。
- **修复 / API 变化**（gameplay/terrain + game-demo）：**地形副本的订阅超过接收端解码上限时不再发出、`Replicator.Want` 返回错误**（RV-20261110-01，P2）。缺陷：一路副本对同一个拥有者想要超过 32768 块时（地图每边至多 1024 块，合法配置可以超过），订阅永远建不起来，已有订阅扩张过线后旧订阅随租约过期；缺省 48 × 48 块的格不会触发。根因：`replica.go` 的 `subscribe` 把一个拥有者的整组块编成一条消息、不查条数，而 `decodeReplicaMsg` 按 `replicaMaxKeys = 1 << 15` 拒绝；续期每次都是同一条超长消息。修法（审查建议的两条里取发送侧校验：分片要带批次身份、完整性与乱序处理，`answer` 以每条订阅覆盖整份，不能简单拆包）：新增导出常量 `MaxSubscriptionChunks`（= 32768，解码上限引用它）与 `ErrSubscriptionTooLarge`；`Want` 在调用方的 goroutine 上去重、按拥有者分组并检查上限，超过时**整份拒绝并返回错误**（计 `ReplicaStats.WantsRejected`），之前接受的订阅照常续期，不发出接收端解不了的消息；上限按拥有者分别算，重复的、地图外的、没有拥有者的、本进程自己写的块不计。回归 `TestReplicaSubscriptionLimitPerOwner`（真实发送端 + 真实解码器；修前红：`a subscription sent to sid 1 cannot be decoded by the receiver: terrain: malformed replica message: 32769 keys`，32768 的对照通过），五处变异各自变红。
  - **API 变化**：`Replicator.Want(ch, keys)` 由无返回值改为返回 `error`；`ReplicatorConfig.OwnerOf` 现在也在 `Want` 的调用方 goroutine 上调用，必须能并发调用（只读的分区表）。线上格式不变。
  - game-demo：`newPartitionTerrain` 在构造时订上 Ghost 带，Ghost 带本身超限的配置拒绝启动；运行中玩家视野的订阅被拒时保留上一份订阅，只在被拒与恢复时各记一条日志（计数在 `gm.scene.partition` 的 `terrain.replicator.WantsRejected`）。业务工程重新生成；生成物用了 `Want` 的返回值与 `Meta.Clone()`，要求含本条的 core（下次发版后按惯例单独抬最低 core）。
  - 剩下的边界：没有分片订阅，对一个拥有者超过 32768 块的范围订不了；demo 里被拒的路径没有端到端用例。
- **修复 / API 变化**（gameplay/terrain + C# 客户端 + game-demo）：**地图参数向外一律是副本，改返回值不再改到视图里的区域水位**（RV-20261110-03，P2；出处同上）。缺陷：`copy := view.Meta()` 后改 `copy.WaterRegions[0].Level`，`view.Meta().WaterLevelOf` 跟着变，而查询用的按块水位表不变，同一个视图的参数与水域查询互相矛盾。根因：区域水位（P4）加进 `Meta` 之后 `View.Meta()` 仍按值直接返回，切片的底层数组与内部共享（`Pack.Meta()` 当时已复制）；game-demo 的 `Map.Meta()` 同样直接返回，`Open` 把 Map 留下的那份交给 `regionOf` 回调。修法：新增 `Meta.Clone()`，`Pack.Meta` / `View.Meta` / demo `Map.Meta` 返回副本，`regionOf` 拿到自己的一份；C# `TerrainMeta.WaterRegions` 原来把内部数组当 `IReadOnlyList` 交出（转回数组或 `IList` 就能写），改为只读视图。回归 `TestMetaIsACopyAtEveryPublicBoundary`（修前红：`View.Meta: writing to the returned water regions changed the next View.Meta to level 99999, want 45000`）、demo `TestTerrainMapMetaIsACopy`、C# `TestMetaRegionsAreReadOnly`（修前红：`water level of (1,0): meta 99999, pack 99999, view meta 99999, view table 45000, probe 45000`），变异各自变红。有区域水位时每次 `Meta()` 分配一份区域表，demo 订阅重算的循环改为先取一次。
- **修复 / API 变化**（gameplay/terrain + C# 客户端）：**水深按 64 位算，合法的水位配置下不再为负**（RV-20261110-04，P3；出处同上）。缺陷：`HeightBase = -10000`、地面原始值 0、`WaterLevel = math.MaxInt32` 通过 `Validate` 与读包，`WaterDepth` 返回 `-2147473649` 而该点是水；C# `TerrainGround.Depth` 同样。根因：`Ground.Depth()` 用 int32 算 `WaterLevel − Height`，`Meta.Validate` 只保证地面高度可表示、不约束水位与最低地面之差。修法（两条里取加宽返回类型：不新增地图参数的规则、已有地形包不受影响，与 `Walker` 判游泳已用的 int64 差值一致；另一条要在 Go `Validate`、C# 构造与读包三处同时加一条约束并可能拒绝已有的包）：Go `Ground.Depth()` / `View.WaterDepth` 返回 **int64**，C# `TerrainGround.Depth` / `TerrainView.WaterDepth` 返回 **long**。回归 Go `TestWaterDepthCoversTheWholeLevelRange` 与 C# `TestWaterDepthRange` 用同一组数（全局与区域水位、负的高度基准、“无水”哨兵、差值到 2³² − 1；修前红两端都是 `Depth -2147473649 ... want 2147493647`），变异各自变红。**升级要求**：把水深存进 int32 / int 的调用方要显式转换（编译期报错）。

- **版本要求**（codegen）：**生成物要求的最低 core 抬到 v1.44.0**（manifest `minimumVersions` 与 framework-compat 的 minimum lane）。v1.44.0 的生成物用 saga 路由步骤（`Step.Routed`、`StartRequest.Route`、`saga.SidRoute`、`kitsaga.WithSidRoute`），saga WireVersion 4；按惯例在 tag 推上去之后单独一笔。

- **新增**（codegen + modules）：**业务模块安装器 `roost module` 与首批两个模块**（维护者 2026-11-10：roost-core“既有底层框架也有业务模版”，要能按需求描述组合出服务逻辑；方案第 2 期，实施记录）。业务模块是提前写好并验收过的业务单元（状态结构体、组件、Nest handler、协议、错误码、场景测试），源码在 [modules](modules/README.md)，安装后归工程所有，不是生成器输出。
  - 命令：`roost module list` / `plan <name…>`（只预览）/ `add <name…>`（连同依赖安装并生成，重复执行无变化，失败时恢复）/ `verify`（模块自带场景的通过数与零跳过，加 build、vet、ID 检查、生成物漂移检查）；都支持 `--json`。说明见[命令参考“业务模块”](codegen/docs/CODEGEN_REFERENCE.zh-CN.md#业务模块roost-module)、`roost help module`。
  - 约定：模块状态是嵌套结构体，追加在所挂实体主 DAO 的末尾，同步与否按顶层字段决定；协议号、错误码、组件号从 `roost.yaml` 的 `ids` 段分配，归属记在新的 `roost.yaml` `modules` 段。没有卸载。
  - 模块：`wallet`（余额；`Add` 给自己判重的调用方、`Apply` 带业务键并在最近 128 次的去重窗口内只生效一次；消费协议；8 条场景）、`checkin`（每日签到，按业务日切分，依赖 wallet，奖励在同一笔事务里发放，6 条场景）、`chat`（世界频道与私聊的发送、向在线玩家推送、翻历史、系统公告，经托管的 chat 服务，替换它默认拒绝一切的 collaborators，8 条场景）。`enter`（进入游戏：建档、首次初始化入口，安装时打开玩家 TCP 接入与自身视图，3 条场景）。模块清单的 `replaces` 让模块接管一个没改过的生成桩（业务改过就拒绝安装），`access` 让安装器代办玩家接入的前置。
  - 文档：新增[能力清单](docs/framework/CAPABILITIES.md)（按需求条目查 core 的能力、接入方式与现成参考）；roost-genre skill 新增“按需求组合”流程（[compose.md](docs/agent-skills/roost-genre/references/compose.md)），由一个只凭文档的 agent 按一段需求实测过一轮，暴露的模块缺陷与文档缺口已修（实施记录 §17.5）。
  - 边界：模块还少（13 类玩法与 game-demo 的大部分业务尚未拆成模块），没有配方、运行期接线点、定时器类型分配与 Robot 步骤，验收只到 Nest 场景（替身提交器）。
  - **升级要求**：无。已有工程的 `roost.yaml` 不变；`modules` 段只在安装模块后出现。发版门禁多一条 `scripts/test-modules-generated.sh`。

- **本轮收口验证**（2026-11-11；demo 换用四个模块、合入 v1.44.0、task 改名、换服框架侧两块之后的同一棵树）：重新生成 game-demo，`go build` / `go vet` / `roost id check` / `roost generate --check` 通过，`go test ./...` 45 个包通过、无 FAIL，`roost module verify` 十项全对（bag 17、chat 8、chat+enter 2、enter 6、leaderboard 20、mailbox 32、mailbox+bag 9、mailbox+enter 5、profile 19、wallet 9）；`scripts/test-modules-generated.sh` 通过（十一个模块、四组联动，脚本运行期间未改动）；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'` 通过；排行榜的真实 Redis 用例在本机隔离环境通过。**没有跑**：真实依赖下的 `make dev-run` / `dev-smoke` 与压测机器人、`scripts/test-demo-generated.sh`、`scripts/test-mmorpg-cross-sid.sh`（它的客户端已按新协议改写，只编译过）、全仓 `go test ./...`（两个换服框架分支各自合入前跑过 164 个包，合在一起之后没有重跑）。

- **变更 / 协议变化**（game-demo + modules）：**game-demo 的邮件改用 mailbox 模块（连带 wallet）**。至此 demo 的进入游戏、聊天、排行榜、背包、档案、邮件六块都来自模块。
  - 模块 mailbox（场景数 28 → 32）：新增发件入口 `mailbox.SendTo(ctx, mailer, Letter)`（一名玩家一封、附件先按 `Encode` 的判断校验、幂等键必填、缺省保留 7 天）；补两条 demo 钉住而模块没钉的规则（40 天后才过期的邮件第 39 天重放仍不发；账本清理后晚到的旧预留被拒时的错误码）。
  - 联动 mailbox + enter（3 → 5 条）：画像规则认会话 claims 里 account 的角色创建时间、本服与合服前的原服范围，没有 claims 的工程与原来一样。enter 的进入钩子为此带上会话的 claims（`Entered.Claims`，可为 nil；enter 自己不解释，场景数不变）。
  - demo：生成时安装 mailbox，不覆盖 mailbox / wallet 的任何文件；自己的 `ListMail` / `ClaimMail` 协议与端点、handler `ClaimMailReward`、领取账本 `PlayerDao.MailClaims`、错误码 `mail_claim`、`game/rewards` 里的附件编码删除；升级奖励、GM 补偿、活动结算、送礼送达四个发件方改走 `SendTo`；登录拉全服邮件改由进入钩子执行。GM 的 `gm.mail.send` 多一个 `coins`（金币附件）。
  - 协议与数据：`MailboxList` / `MailboxClaim` 取代 `ListMail` / `ClaimMail`，多出 `WalletSpend`；附件线上格式由 `{"item_id","count"}` 改为 `{"type","id","amount"}`，旧格式的邮件领不了；`PlayerDao` 新增 `MailboxLedger`、`Wallet`、`WalletLedger`；消息号与错误码按最小空号重排（`ChatSend` 10016 → 10008 等）。领取规则的差异：解不出的附件答 `mailbox_attachment`（原来是 mail 服务的 `mail invalid`）；没有过期时刻的发放请求被拒（原来接受并永不清理）。
  - 跨服演练脚本的客户端（`scripts/testdata/mmorpg/crosssid`）与几份玩法手册里指向 demo 邮件文件的链接跟着改。
  - **升级要求**：已生成的工程不迁移（未上线）；重新生成。
  - 验证：见本轮收口。demo 原有邮件用例钉住的规则逐条对到了模块的场景上（每封至多到账一次、过期准入用执行时刻、清理后晚到的旧预留不再发、确认丢失后的重试、失败归还预留）。

- **变更**（modules）：**模块 quest 改名 task**（维护者 2026-11-11：“task 是一个比较核心的系统，很多业务需求可以加到 task 中去”）。目录 `modules/task/`；标识符、协议（`TaskClaim`）、handler（`TaskAdvance`）、错误码（`task_*`）、状态 `PlayerDao.Task`（存储键 `task`）、业务文件 `task_catalog.go`、联动 task + checkin 全部跟着改名，行为与场景数（18、联动 3）不变。本文件 `[Unreleased]` 里此前写作 quest 的条目已一并改为 task。扩成核心系统（按事件推进、每周与成就、奖励种类、任务表做成配置表）是下一步，见方案 §18。已装旧名模块的工程不迁移（未上线）。

- **变更 / 协议变化**（game-demo + modules）：**game-demo 的档案（名字、等级、经验）改用 profile 模块**。
  - 模块（场景数 16 → 19）：状态拆成两个同步的顶层字段——`PlayerDao.Profile`（名字、等级，别的玩家也可以看）与 `PlayerDao.ProfilePrivate`（经验，只给本人），工程的同步视图按顶层字段挑，所以“别人看不到经验”不用改框架；新增只检查不执行的 `CheckAddExp`、给服务端按玩家号读的名片 handler `ProfileCard`；经验被拒时带上数额与当时的经验、等级。模块自身的存储键随之变化（经验挪到 `profile_private`）。
  - demo：生成时安装 profile，只覆盖升级钩子 `profile_levelup.go`（属性随等级成长、发 `player.level_up`，与经验等级同一笔事务）；demo 自己的档案组件、`PlayerDao` 的 `Name / Level / Exp / Gold`、读等级的 handler `PlayerLevel`、错误码 `name_empty` 删除；公会归属与副本领奖账本挪到 demo 自己的两个文件（仍是 `ProfileComponent` 上的方法）。排位计分改读模块的 `ProfileCard`。
  - 协议与数据：新增对客户端开放的 `ProfileRename`；Player 这一半的经验拒绝码由 `exp_amount` 变为模块的 `profile_exp_invalid` / `profile_exp_overflow`（World 累计超限仍是 `exp_amount`）；存储键 `name / level / exp / gold` 改为 `profile` 与 `profile_private` 两个子文档；客户端按子结构读，名字与等级一起走（改名的增量带等级、升级的增量带名字），只涨经验没升级时别的玩家没有增量。字段级的可见性没变。
  - 与背包换用合在一起后：全部模块在同一步里安装（`enter, chat, leaderboard, bag, profile`），组件号与部分错误码号随之重排。
  - **升级要求**：已生成的工程不迁移（未上线）；重新生成，客户端重新生成同步代码。
  - 验证：见本轮收口。升级事件链（三条进经验的路都恰好带一条 `player.level_up`）与“模块的写入按生产接线照常复制、旁人拿不到经验”各有生成工程用例。

- **变更 / 协议变化**（game-demo + modules）：**game-demo 的背包改用 bag 模块；bag 模块自带道具表**（同下一条的方向：demo 比模块多的能力搬进模块，简单用法保持开箱可用）。
  - 模块（场景数 12 → 17）：自带配置表 `configs/schema/item.go`、`configs/table/item.csv`（三行样例）——道具必须在表里、每种道具各自的单种上限（0 表示不单独限制，再钳到硬上限 999999）；规则入口由 `bagItemValid(itemID) bool` 改为 `bagItemRule(itemID) (maxStack, ok)`，缺省读道具表；拒绝带日志上下文。新增场景：上限来自表、上限调小不扣已有、道具下架后能数能丢不能放、没装载配置时一律拒绝、工程自己的表可用。模块带配置表不需要安装器新能力（`roost generate` 从 schema 与 CSV 产出登记与访问器），`needs.features` 加 `config`。
  - shop 与 mailbox + bag 联动的测试夹具改为先装道具表（背包缺省读表之后，不装表一律 `bag_item_invalid`）。
  - demo：生成时安装 bag，只覆盖两个数据文件（道具表多 `attack` / `hp` 两列与 demo 的四行）；demo 自己的背包组件、`PlayerDao.Items`、四个错误码删除；领取邮件附件与充值订单的两本账本挪到 demo 自己的 `claim_ledgers.go`（仍是 `BagComponent` 上的方法）；建在背包组件上的 handler 不再有 `roost add handler` 骨架步骤（组件由模块稍后装进来），文件直接写出；全部模块在同一步里安装。
  - 协议与数据：`AddItem`（10000）字段不变；新增 `BagDiscard` 与服务端 handler `BagGrant`。错误码换成模块的（`bag_count_invalid` / `bag_item_invalid` / `bag_kinds_full` / `bag_short` / `bag_stack_full`，号在安装时分配，旧号有的换了含义）。DAO：`PlayerDao.Items map[int64]int32`（键 `items`）改为 `PlayerDao.Bag`（键 `bag`），在 DAO 末尾；客户端同步的字段号随之变化，客户端生成物要重新生成。规则差异：扣到 0 删键（原来留 0）、种类上限 200、每次变化同步整份背包（原来按键增量）。
  - **升级要求**：已生成的工程不迁移（未上线）；重新生成。
  - 验证：见本轮收口。背包变化经提交观察者同步给本人、旁人看不到，有生成工程用例（`bag_sync_test.go`，去掉观察者变红）。

- **变更 / 协议变化**（game-demo + modules）：**game-demo 的排行榜改用 leaderboard 模块，demo 不再带 `game/ranking` 与 `RankTop`**（维护者 2026-11-11：“做 demo 换用”；“demo 的功能多的话，可以拆到模版中去”“模版可以复杂，能兼容简单就可以”——demo 比模块多的能力搬进模块，缺省用法保持开箱可用）。
  - 模块（场景数 15 → 20）：榜的身份与规则拆成归工程所有的 `game/leaderboard/leaderboard_board.go`（榜名、范围、`CurrentSeason()`、分数范围、一屏多长；`CurrentSeason` 由常量改为函数，可按时钟算）；`LeaderboardTop` 回包带上自己的名次（`MyOnBoard / MyRank / MyScore`，原来 demo 的 `RankTop` 的做法）；`Submit` 不再收幂等键（快照加 UpdateMax 本身幂等；带请求号时分数没变也要抢一次去重环，见 `service/rank` 的 Redis 存储），新增分周期的 `SubmitSeason`；`TotalBoard()` 改为 `CurrentBoard()` / `Board(season)`。
  - demo：生成时安装 leaderboard，只覆盖 `leaderboard_board.go`（通关次数榜 `clears`、赛季 1、一屏 10 行）；副本结算在领奖事务之外调 `SubmitSeason`，通关数为 0 不提交；压测机器人改用 `LeaderboardTop`。副本通关计数（`DungeonClears`、领奖账本）是副本玩法，留在 demo。
  - 协议：`RankTop` 删除，改用 `LeaderboardTop` / `LeaderboardMe`（controller 域 `leaderboard`）；`Entries[].Value` → `Rows[].Score`。`RankTop` 空出的消息号 10016 被分配给 `ChatSend`（原 10040）。读自己名次失败时整条请求回失败码，不再回“没上榜”。
  - **升级要求**：已生成的工程不迁移（未上线）；重新生成。
  - 验证：重新生成的 demo build / vet / id check / generate --check 通过，`go test ./...` 42 个包通过（跳过的 14 条与换用前逐条相同），`roost module verify` leaderboard 20；`TestDungeonClearsBoardCountsEachRunOnceRealRedis` 在本机隔离 Redis 上通过；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'` 通过；全新工程单装与十一个模块一起装的验收通过。真实依赖下的 `make dev-run` 没有跑，压测机器人的 `leaderboard_top` 只到编译。

- **变更 / 协议变化**（modules）：**mailbox 的附件种类成为登记点，新增联动 mailbox + bag（道具附件）**。
  - 附件由“只有金币”改为（种类、号、数量）：金币的线上格式不变（`{"type":"coins","amount":100}`），道具是 `{"type":"item","id":1001,"amount":3}`。`game/mailbox` 的 `RegisterType` 登记一个种类的校验（纯函数），实体包的 `RegisterMailboxGrant` 登记怎么发、发完持有多少（与领取账本同一笔事务）；金币内置。没登记的种类、只登记了校验没有发放方式的种类都不可领：归还预留、答 `mailbox_attachment`、邮件保持未领。
  - 协议：`MailboxClaimResponse` 的 `Coins / Balance` 改为 `AttachmentType / AttachmentID / Amount / Held`；`MailboxEntry` 的 `Coins` 改为 `AttachmentType / AttachmentID / Amount`。Nest handler `MailboxClaimReward` 的参数跟着改。场景数 21 → 28（原 21 条规则都在）。
  - 联动 mailbox + bag（9 条场景）：装了 bag 时登记 `item` 种类，领取时道具进背包；背包拒绝（堆叠满、种类满）时整笔回滚、归还预留、原样答背包的码，邮件保持未领，腾位后还能领。只装 mailbox 时道具附件仍被拒绝（有用例钉住）。
  - **升级要求**：无兼容处理（没有工程在用旧字段；game-demo 的邮件是它自己的一套，不受影响）。
  - 验证：70 条变异全部被杀；只装 mailbox、先 mailbox 后 bag、先 bag 后 mailbox、全部一起四种安装下 `roost module verify` 分项全对。
  - 整批的收口验证（十一个模块、四组联动）：全新工程一次装完，`roost module verify` 十五项场景数全对加四项工程检查，重复安装无变化，`go test ./...` 通过；`scripts/test-modules-generated.sh` 通过（逐个叠加与全新工程换顺序两条路径）；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'` 通过。全部是离线场景（替身提交器、进程内 mail 服务），没有跑真实依赖。

- **新增**（modules）：**第三批业务模块 task、stamina、shop，以及 checkin 的签到钩子**（维护者 2026-11-11：按建议“先补模块间登记点并继续拆下一批”）。
  - `task`（18 条场景，依赖 wallet）：每日任务，按业务日惰性清零；服务端推进（`Advance` 与不对客户端开放的 `TaskAdvance`）；领奖协议 `TaskClaim`，金币在同一笔事务里到账；任务表是业务文件。
  - `stamina`（25 条，依赖 wallet）：体力随业务时间惰性恢复到上限（不用定时器）；组件入口 `Spend` / `Grant`（超硬顶截断）/ `Current`；花金币补满的协议 `StaminaRefill`（每业务日限次、逐次涨价）；服务端发放 handler；规则是业务文件。
  - `shop`（17 条，依赖 wallet 与 bag）：协议 `ShopBuy` 用金币买道具，扣钱、发货、记限购一笔事务；每业务日 / 终身限购；请求键在最近 64 次成功购买内防重发；商品目录是业务文件。
  - checkin：新增事务内登记点 `OnCheckinClaimed`（`checkin_hooks.go`）——签到成功后在同一笔事务里执行，钩子返回错误时这一次签到整笔回滚。场景数 6 → 8。
  - 联动 task + checkin：签到成功把每日任务“签到一次”推进一次（3 条场景）；任务表里没有这条任务时不影响签到。
  - 验证：全新工程一条命令装十一个模块（`shop stamina task mailbox leaderboard profile chat checkin enter`，连带 bag、wallet），三组联动写入，`roost module verify` 十四项场景数全对加四项工程检查，`go test ./...` 通过；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'` 通过。三个模块各自的变异自检：task 35 条杀 34（1 条等价）、stamina 58 条杀 57（免费补满那一条没有场景）、shop 65 条全杀。
  - 边界。

- **修复**（modules）：**wallet 的业务键不限长度与字符**（shop 模块的作者在对照时发现，先红后绿）。`WalletComponent.Apply` 的键会成为落库文档的字段名，之前只拒绝空键：带空字节的键到提交时才被拒（客户端拿到的不是业务码），带 `.` / `$` 的键在存储里有特殊含义，超长键能把只留 128 条的账本撑大。现在只收 1～64 字节的 ASCII 字母、数字与 `- _ :`，别的在写入之前答 `wallet_invalid`。新增场景 `TestWalletApplyRefusesKeysThatCannotBeStored`（修之前：65 字节的键被接受），场景数 8 → 9。
- **修复**（codegen 测试）：`TestModulesInstallOntoAGeneratedProjectAndVerify` 里写死的 checkin 场景数没有跟着签到钩子从 6 改成 8，“task 模块、checkin 的签到钩子”那个提交上这条用例是红的（当时只跑了模块目录用例）。已改，整套 `TestDemo|TestModule` 重跑通过。

- **新增**（codegen + modules）：**模块之间的联动文件（`with`）与 enter 的进入钩子**（第二批模块暴露的最大缺口：一个模块没法在另一个模块的入口里加一步；维护者 2026-11-11 同意先补这一项）。
  - 安装器：模块可以带 `with/<另一个模块>/` 下的联动文件，清单里用 `with.<另一个模块>` 声明（一句话说明、可选的场景数）。两个模块都装着时才写进工程，不论先装哪个，在第二个装上的那一次写；归属记在 `roost.yaml` 的 `modules.<name>.with`。`plan` / `add` 输出 `glue <模块> with <另一个模块>`（`--json` 的 `glue` 数组），`verify` 把联动的场景单独列为 `<模块>+<另一个模块>`。落点被业务文件占着时拒绝、工程不变；两个都早已装好的不补。模块库加载时另外检查：没有两处写同一个落点。
  - enter 模块：新增包 `game/enter`——进入钩子的登记点（`OnEntered` 在 `init` 里登记，`RunEntered` 由进入端点在首次初始化成功之后调用，按名字顺序执行，失败只记日志、不让登录失败）。首次初始化的结果由 `bool` 改为 `gameenter.InitResult{First, FirstAtUnixMilli}`：每次进入都带上首次进入的时间，可以当注册时间用。场景数 3 → 6。
  - 两组联动：chat + enter（进入游戏时加进世界频道的在线名单，2 条场景）；mailbox + enter（进入游戏时 `PullBroadcasts`，注册时间取首次进入的时间，画像规则在联动文件里改，3 条场景）。
  - game-demo：进入流程在首次初始化之后调 `gameenter.RunEntered`，不再自己往聊天的在线名单里加人（生成时 enter 与 chat 都装着，联动文件一起写进工程）；登录公告仍是 demo 自己发。
  - **升级要求**：无兼容处理（未上线）。已装着 enter 的工程不会自动得到新的登记点；重新生成或照模块文件手工改。
  - 验证：`go test ./codegen/internal/roost -run 'TestModuleWith|TestModuleGlue'`（清单规则 8 种拒绝；先装 chat 后装 enter 的全流程：占用落点拒绝、plan 列出、写入与归属、重复安装无变化、验收分项）；全新工程两种安装顺序 `module verify` 分项全对、`go test ./...` 通过；重新生成的 demo build / vet / id check / generate --check / `go test ./...`（离线 40 个包）通过。真实依赖下的 dev-run 没有跑。

- **新增**（modules）：**第二批业务模块 profile、bag、leaderboard、mailbox**（维护者 2026-11-11：“继续拆下一批”），照 game-demo 的做法拆成独立模块，只要求新生成的工程能直接用。
  - `profile`（16 条场景）：名字、等级、经验；改名协议、服务端发经验、升级钩子（业务文件）。
  - `bag`（12 条）：按道具号堆叠的背包；丢弃协议、服务端发放；道具合法性是业务文件。
  - `leaderboard`（15 条）：全服总分榜的前 N 名与自己的名次，经托管的 rank 服务；提交分数是给服务端调的函数。
  - `mailbox`（21 条，依赖 wallet）：邮件列表与领取金币附件，经托管的 mail 服务三步领取，Player 上的账本保证每封至多到账一次。
  - 门禁 `scripts/test-modules-generated.sh` 增加两步：在已有四个模块的工程上叠这四个；全新工程换顺序一次装完八个并重复安装。
  - 同一个脚本修了一条过时的断言：chat 模块自带 `access.transport: tcp` 之后，先装 chat 再装 enter 时 TCP 接入由 chat 那一步装好，脚本仍断言 enter 那一步执行 `roost add transport tcp`，从“demo 聊天改用 chat 模块”那个提交起这一条门禁是红的（当时只跑了 codegen 的用例，没有重跑这个脚本）。现在各步断言自己的前置。
  - 验证：全新工程一次装八个，`roost module verify` 八个模块场景数全对（8 / 6 / 8 / 3 / 16 / 12 / 15 / 21）加四项工程检查，`go test ./...` 通过，`project doctor` 只剩 account / platform / session 三个拒绝桩。
  - 边界：模块之间没有登记点、模块没有配置、game-demo 还没有换用这四个。

- **变更 / 协议变化**（game-demo + modules）：**game-demo 的聊天改用 chat 业务模块，demo 自己不再带一份**（维护者 2026-11-11：“把 chat 和 enter 和 demo 中的统一”）。`-template game-demo` 生成时安装 chat 模块（`demo.go` 的 `demoModuleSteps`，排在全部 demo 步骤之后，协议号从 `ids` 段分配）；demo 的 `game/chatroom`、`controllers/player` 下的三个聊天文件、三个聊天协议定义、`internal/service/<game>/presence.go` 与 chat 的 collaborators 模板删除，登录公告与在线名单改经 `Controller.Chat()`（模块的 controller）。
  - 协议：`SendChat` 改名 `ChatSend`，三条聊天协议的 controller 域由 `player` 改为 `chat`，消息号由写死的 10006 / 10007 / 10101 改为安装时分配；消息体形状不变。压测机器人已跟着改名。
  - 连接关闭后移出在线名单的订阅从服务的 `Init` 移到 chat 的 controller（第一次取推送面时挂上）；服务的 `Shutdown` 不再单独退订。
  - `roost module add` 新增 `--no-self-sync`：不替工程打开 `access.player.self_sync`（demo 自己装着场景的 entitysync Manager）。
  - **升级要求**：已生成的 game-demo 工程不迁移（未上线）；重新生成，客户端按新的协议名与消息号重新生成。
  - 验证：重新生成的 demo `go build` / `go vet` / `roost id check` / `roost generate --check` / `go test ./...`（离线）通过，`roost module verify` chat 8 条；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'` 通过。没有跑真实依赖下的 `make dev-run` / `dev-smoke`。

- **变更 / 协议变化**（game-demo + modules）：**game-demo 的进入游戏改用 enter 业务模块的协议、controller 域与首次初始化**（同上一条的要求）。`demoModuleSteps` 改为安装 `enter` 与 `chat`；`EnterGame` 的协议绑到 `enter` 域，消息号改为安装时分配（重新生成后仍是 10002）；demo 用自己的三个文件覆盖模块的同名文件——`protocol/def/enter_game.go`（字段更多）与 `game/controllers/enter/` 下的两个（把请求交给 player controller 上 demo 自己的进入流程）。
  - demo 的进入流程在 `GetOrCreate` 之后发一次模块的 `EnterInit`；`EnterGameResponse` 多一个字段 `First`（这一次进入是否做了首次初始化）。`PlayerDao` 末尾多一个只落库的 `Enter` 字段。
  - player controller 上的端点方法由 `HandleEnterGame` 改名 `EnterGame`（不再是协议绑定的入口）。
  - **升级要求**：已生成的 game-demo 工程不迁移（未上线）；重新生成。
  - 验证：重新生成的 demo `go build` / `go vet` / `roost id check` / `roost generate --check` / `go test ./...`（离线，39 个包）通过，`roost module verify` chat 8 条、enter 3 条；`go test ./codegen/internal/roost -run 'TestDemo|TestModule'` 通过（`TestDemoTemplateGeneratesABuildableWritePath` 新增三条断言：协议绑在 enter 域、端点交给 demo 的进入流程、进入流程发 `EnterInit`）。没有跑真实依赖下的 `make dev-run` / `dev-smoke`。

- **修复**（codegen/dao）：**嵌套类型的识别不再取决于定义文件的文件名顺序；DAO 超过 64 个顶层字段在生成期拒绝**。嵌套类型定义在排在 DAO 文件之前的文件里时识别不到，生成时报 `unsupported sync type`；现在全部定义文件解析完再认一遍，同时认得出跨文件互相引用的嵌套类型，已有工程的生成物不变。脏位与同步掩码是 `uint64`、每个顶层字段一位：第 65 个字段原先生成成功、生成物编译失败（`constant overflows uint64`），现在解析阶段拒绝并给出改法（收进嵌套结构体）。回归 `TestNestedTypesAreFoundWhateverFileDefinesThem`、`TestDaoWithMoreThan64FieldsIsRefused`（修前都失败）。

## [v1.44.0] - 2026-11-11

- **行为变化**（framework/saga）：**有路由步骤（`Step.Routed`）的 saga 启动必须带截止，Resume 不许清截止**（维护者 2026-11-11 方案 A；方案 §7）。退回不消耗尝试次数之后，截止是路由 saga 正向唯一的时间上限；缺截止的启动答 `ErrInvalidRecord`，带 `ClearDeadline` 的 Resume 答 `ErrInvalidRecord`。补偿方向仍等属主收下。**升级要求**：调用生成的 `EmitStart` / `Start` 时给路由 saga 传非零截止（demo 已如此）。

- **新增 / 行为变化 / 协议 / 格式**（framework/saga + wiring/saga + codegen + game-demo）：**saga 步骤按 sid 确切路由**（维护者 2026-11-11 定方案 ③：“理想情况是有确切的路由，而不是多个争抢”“改做3吧”；方案、[契约](docs/framework/SAGA.md)、证据）。此前同一服务的全部 game 进程共用一个 durable 消费原生步骤，非属主拒绝（nak）后结果要等原消息按 250ms 倍增的退避轮到属主，5 进程时每步约多 3.75s。
  - 框架：定义里 `Step.Routed`，启动时 `StartRequest.Route`（`saga.SidRoute(属主 sid)`；有路由步骤而没有 Route 的启动被拒绝，`ErrInvalidRecord`）。协调器把路由步骤的命令发到 `<prefix>.<k>.ev.to.<route>.<topic>`（仍在分区的 `<prefix>.<k>.>` 里，流的 subjects 不变），`Command.Route` 带地址；参与方 `kitsaga.WithSidRoute()`（框架层 `StepConsumerConfig.Route`）的 durable 是 `<group>-<step>-<sid>`、只过滤投给本 sid 的命令，非属主进程收不到。`Steps.Start` 核对本进程有 sid、同进程有协调器时与定义的路由一致（`Engine.RoutedTopic`），不一致拒绝启动。准入新增两种结论：`saga.BounceStep(route, reason)` 退回协调器（不执行、零写入、发回退回结果 `Completion.Bounced` 并可带新地址；**退回不算重试**，协调器按退回次数退避重派、不消耗尝试次数（`Record.Bounces`），正向受 saga 截止约束；指标 `saga.step.bounced_total`），`saga.RejectStep(reason)` 拒收（发回不可重试失败；`saga.step.rejected_total`）。删除 `Steps.RunHandedOver` 与 `ErrStepsNotStarted`。
  - codegen：`roost add saga ... -routed <step>`（定义 `Routed: true`，`EmitStart` / `Start` 多一个 `route` 参数，生成的登记加 `WithSidRoute`）。
  - game-demo：赠礼扣款 / 退款与公会玩家步骤（建盟、捐献的扣费，领奖的发放及各自的补偿）改为路由步骤，`StartGift` / `StartGuildOp` 写 Route；删除总线交接（`giftStepHandoff`、`guildStepHandoff`、`runHandoff`、`handOver`、`admitOwned`）；属主核对 `admitBound` 保留：不绑定本服 → 退回并指明绑定的 sid，载荷没有 sid → 拒收并记 ERROR，副本卸载中 → 在本服稍后重试。`gift_handoff_test.go` 换成 `gift_route_test.go`。
  - 回归 `TestARoutedStepIsDeliveredOnlyToTheOwnerSidsConsumer`（修前红：`non-owner sids [1000 1001] received the step; the result came after 750ms of nak backoff over 3 deliveries`），另有退回改投、多次退回不耗尝试且到截止才补偿、属主停机、没有 Route 拒绝的用例；五处框架变异与两处生成工程变异各自变红。
  - **JetStream 资源**：每个路由步骤（每个方向）的 durable 数从 1 变成部署的 sid 数（demo 每个 sid 每条 saga 流 8 个）。
  - **升级要求**（未部署，不兼容）：saga **WireVersion 3 → 4**（记录 / 命令 / 启动意图 / 退回结果多了 `Route`，记录多了 `Bounces`、结果多了 `Bounced`，摘要含二者）：先让全部 saga 到终态，**先停旧进程（协调器与步骤进程）再起新进程**，删 saga 流与快照 / 准入桶；改成路由的步骤留下的旧共享 durable（demo：`game-gift-debit`、`game-gift-debit-undo`、`game-alliance-*-debit` 等）要删掉。业务工程重新生成（定义多了 `Routed`、有路由步骤的 `EmitStart` / `Start` 签名变了）。没有路由 sid 的旧载荷直接拒绝，不迁移。
  - 剩下的边界：一笔 saga 只有一个路由地址；补偿方向的退回一直重派到属主收下（正向的截止由上一条“必须带截止”保证）；game-demo 的“换服中”只是钩子 `playerMoving`（缺省不在换服中，`TODO（维护者 2026-11-11）`）。
- **测试变化**（scripts）：**普通无缝演练最后一步的机器人阈值恢复 loadtest 缺省 p95 16s**（撤掉 v1.43.0 的 `-max-p95 40`）。saga 步骤按 sid 路由后不再有非属主进程拒绝、nak 退避重投的约 22s；本机私有真实依赖复跑 14 步 ok，最后一步 p95 5.00s（11-10 为 27.85s），阈值改回 16s 后再跑 5.45s，证据。

- **版本要求**（codegen）：**生成物要求的最低 core 抬到 v1.43.0**（manifest `minimumVersions` 与 framework-compat 的 minimum lane）。v1.43.0 的生成物用帧协议 2 / 信封 v3、`entitysync.Decoder` 与 `entity.MergeSyncViewPriorities`，旧 core 线格式不兼容、缺这些 API；生成器缺省本来就取最新版。没有在发版时用 `--min-core`：project sync 类测试会联网解析最低版本，tag 未推时 pretag 必然失败。

## [v1.43.0] - 2026-11-10

- **测试变化**（scripts）：**普通无缝演练最后一步的机器人阈值按 5 进程拓扑放宽到 p95 40s**（维护者 2026-11-10 定方案 A；证据）。5 个游戏进程共用 saga 步骤队列，步骤被非属主进程各拒一次、按 250ms 倍增重投，约多出 22s；缺省 16s 按一两个进程定，必然超。不是性能退化；产品侧的路由重投加速没做。复跑 14 步 ok，最后一步 p95 29.05s。

- **修复**（scripts/perf）：`sync-business.sh` 的业务夹具在当前 core 上跑不起来（Start 之后在引擎实例上注册处理器 panic；别人 `near` 视图上的空载荷增量被 `clientsync.DecodeFields` 按 Codec 0 / `sync_format` 0 拒绝），按帧协议 2 / 信封 v3 的契约重写：处理器在 `init()` 里包级注册；接收端用 `entitysync.Decoder`，按 subject 记生成的全量、增量经 `ApplySyncPlayerDao` 合并、空载荷增量跳过，合并后与本 tick 提交后的 DAO 核对。只改夹具与文档，生产代码不变。见证据。

- **行为变化 / 新码**（game-demo + scripts）：**分区场景里跨两个地图进程的地形笔刷直接拒绝，不再拆分转发**（维护者 2026-11-10：“跨格是指跨两个地图进程吗，如果是的话就直接拒绝”“玩家也不能刷地形，会在地形基础上设计这个限制”；方案 §30.10、证据）。笔刷覆盖的块归两个及以上的格时，`terrainmap.Map.RelayBrush` 在预扣配额与发号之前答 `ErrBrushCrossCell`，业务码新增 `terrain_cross_cell`（100070）：什么都没写、不扣配额、不占序号（同一个 `Seq` 可用在下一笔上）；规则与建筑占地的 `building_cross_cell` 相同。覆盖块都归一个格时照旧：本格直接执行，远端整份转发。删除只为多格服务的部分：按格拆分（`splitByOwner` → `ownerOfAll`）、并行转发、多份汇总与部分成功（`RelayResult.Parts` 改为单个 `RelayResult.Part`，`Err` / `Duplicate` 只看这一份）、多格的配额退还、格只执行自己那一部分（`Map.ownedPart`：格现在要求笔刷覆盖的块都归本格，否则答 `terrain_not_owned`）。保留单格转发、发号、格账本、逐块 `Outcome`、`terrain_pending`、重启对账；协议字段与 `terrain-edit` 线上格式不变。回归 `TestTerrainRelayRefusesABrushAcrossCells`（修前红：`a brush across two cells: <nil>, want ErrBrushCrossCell before anything is charged or issued`）；原“跨格两块都执行 / 部分成功”的两条用例改为新契约。`ROOST_SEAMLESS_TERRAIN=1` 演练的 (a) 步改为：跨格笔刷答 `terrain_cross_cell` 且两块与 `LastSeq` 不变，再由 B 发起整份落在 A 格的笔刷转发执行、改回（只编译与 vet，未运行）。
  - **升级要求**：客户端处理 `terrain_cross_cell`（把笔刷挪进一个格里再发）；分区场景答复的 `Chunks` 不再出现部分成功。业务工程重新生成（`RelayResult` 形状变了）。未部署，不做兼容。

- **新增 / 存储 / 协议 / 格式 / 行为变化**（gameplay/terrain + game-demo + scripts）：**可编辑地形 T08 / P5 跨格编辑、分区场景的建筑与游戏尺度的分区视野（代码部分）**（维护者 2026-11-10“未完成的代码先完成，验收后置”；方案 §30、证据）。
  - 跨格编辑：分区场景里玩家的笔刷 / 建筑操作由他的 Base 校验、按 `Brush.Footprint` 预扣配额、在面向客户端的账本（`TerrainEditor`）里发号（handler `TerrainEditIssue`），按写块的格拆分（`terrainmap.Map.RelayBrush` / `RelayPlace` / `RelayRemove` / `RelayParams`），经 cellworld 扩展消息（命名空间 `terrain-edit`，线上格式 v1）转发；格一笔 strict 事务执行自己那一份（`Map.Exec`，handler `TerrainBrushPart` / `BuildingPlacePart` / `BuildingRemovePart` / `BuildingParamsPart`），判重用玩家在本格的新账本 `TerrainCellEditor`（kind 14，集合 `terrain_cell_editors`，`db=main dbscope=sid`；逻辑库 main 因此是混合库，合服清单把它列为按 sid 分库，`sidmerge migrate` 搬格账本，其余 DAO 仍要求两侧同址，game-demo `cmd/sidmerge` 用例随之改断言；doctor `merge-readiness` 的摘要原先把按 sid 分库的逻辑库只列在 migrate、不列在“两侧同址”，混合库里不按 sid 的 DAO 的同址要求被漏掉，现在每个逻辑库都列进同址表，按 sid 的再列进 migrate）。结论 Applied / Duplicate / Refused / Unknown：部分格拒绝不回滚（D5）；期限（2s，每 250ms 重发）内没有结论答新码 `terrain_pending`（100068），客户端用同一序号重发；格缓存确定结论、账本去重，不双写；Base 按结论多退配额、Unknown 不退。不需要编辑日志压实（定长账本、整块副本）。
  - 分区场景的建筑：接建筑；占地在一个格里的放置 / 拆除 / 改参数转发给写它的格，跨两个格的拒绝（新码 `building_cross_cell` 100069）；块上的占地随地形副本推到邻格 Ghost 带（`ReplicatorConfig.Lots` / `ReplicaLotStore`），邻格的 `Walker` 看得见；启动时 Ghost 带的占地也按库里的记录装入；建筑数上限按格计。
  - 分区视野：开地形的分区场景，Base 的主视野改为 `TerrainView`（32m、最近 128 个）与 32m 的 AOI 块（§29.8 ⑦），`scene.partition.view_radius` 须 ≥ 6720（`settings.PartitionTerrainMaxBaseLeaveRadius`，加载时查），于是 `ghost_band` ≥ `view_radius` + `hysteresis`；不开地形的分区场景不变。`ROOST_SEAMLESS_TERRAIN=1` 演练改为 `view_radius` 6800、`hysteresis` 200、`ghost_band` 7000，(a) 步的“B 改 A 的块答 terrain_not_owned”改为 B 上的一笔跨格笔刷两块都执行（未运行）。
  - `gameplay/terrain`：`Brush.ApplyIn` / `Footprint`、`View.BrushChangesIn`；块副本**线上格式 v1 → v2**（订阅带“要占位”与持有的修订号，块状态带标志字节与可选的占位记录）。
  - 协议：`TerrainChunkVersion` 加 `Outcome`（键 4，分区场景逐块结论；普通场景为 0），普通场景的答复不变。
  - **升级要求**（未上线，不兼容）：副本 v1 与跨格编辑的旧进程不互通，**先停旧进程再起新进程**；新集合 `terrain_cell_editors`，原有集合不变；开地形的分区场景须把 `view_radius` / `ghost_band` 调到上面的范围，否则加载配置失败。业务工程重新生成（新实体、DAO、handler 与 Sender）。
  - 未覆盖：真实依赖与真实多进程演练；别的 Base 上的客户端看见建筑；跨格占地；游戏尺度分区视野的成本。七项取舍待维护者确认（§30.8）。

- **新增 / 行为变化**（game-demo + C# 客户端 `Roost.Client.Terrain`）：**可编辑地形的确认来源：地形视野里每一块都下发 TerrainChunk 对象，没改过的块是 Version 0 的就绪标记**（维护者 2026-11-10 对方案 §31.7 ③ 定 A；方案 §31.9、证据）。服务端：`terrain_chunk.Base`（同 ID / 命名空间 / 编码，全量只有 `BaseRevision` 与 `Version 0`），`startTerrainSync` 给本进程写的原始块登记标记，第一次改时同一 ID 以实体状态重新登记（Manager rebind，订阅者不收 remove、改收实体全量）；分区场景对客户端想要、本进程还没有说法的块订阅时 `Held` 报 −1，拥有者答原始块后登记标记。客户端：新 `TerrainChunkSync`（`Apply` / `Remove` / `BeginSession` / `SwitchTerrain`）把对象接到 `TerrainView` 与调度器的确认；`TerrainRebuildScheduler` 新增 `Unconfirm`。
  - **行为变化**：每会话的地形对象从“视野里改过的块”变为“视野里全部块”（普通场景约 29～37 个，地形上限 64 不变）；进场多约 30 个约 20 字节的标记全量，按地形快照预算分 8～10 次 Flush。玩家 / 怪 / 建筑不受影响。
  - **升级要求**：客户端把 Version 0 的 TerrainChunk 当“没改过、可确认”，不要再当“实体已建、还没提交”忽略；接 `TerrainRebuildScheduler` 时经 `TerrainChunkSync` 确认（见 client/README“地形”）。未部署，不做旧客户端兼容。
  - **测试夹具**：C# 建筑同步夹具的增量改用 `MarshalSyncDelta`（不带 entity_id），与 demo 建筑 packer 实际下发一致。

- **行为变化**（game-demo）：**场景里别的玩家只收到“他人可见”的视图，不再收到 exp / gold / items / 属性**（维护者 2026-11-10：“同步数据是同步视图的问题，业务层处理，处理 dao 的视图的问题”；证据）。视图在业务层声明一次：Player / Monster / Building 的 packer 按 DAO 字段名列出视图并导出 `SyncViews()`，场景主视野（`BandLayer`）给 `near`、队伍关系视野给新的 `team`（字段同 near、优先级更高）、本人经 self 仍是缺省视图（全部字段）；场景把三份视图集交给 Interest 的 `ViewSets`（构造时核对）、把优先级交给 Manager（`entity.MergeSyncViewPriorities`）。Player 的 `near` 加了 `cell_hp` / `cell_max_hp`。框架未改。字段 × 视图见 [demo/README“同步视图”](demo/README.md#同步视图谁看见哪些字段)。玩家进入别人视野 117 → 85 字节、128 个玩家进入视野 13.9 → 9.8 KB，走一步不变（30 字节）。回归 `TestEachObserverGetsOnlyItsViewOfAPlayer`（修前红：`a player nearby received the player's private "exp"`、`observer 9302 holds player … in view "default", want "near"`）；`TestSceneReplicatesOnePlayersChangeToAnother` 原断言“别的玩家收到 exp”即被改掉的泄露，改为断言不带 exp。
  - **升级要求**：客户端按（命名空间, 视图键, 编码, schema）注册解码器的（C# `EntityViews.RegisterDao`、C++ `register_dao`），要为 `player`、`monster`、`building` 各注册 `near` 与 `team`；线格式不变。

- **修复 / 新增**（framework/sync/entitysync）：**增量的 Codec 与会话持有的基线不同时不再发出接收端会错解的增量，改发全量**（收掉“同一视图的 packer 始终用同一个 Codec 只是前提”一条）。信封 v3 的增量不带 Codec，接收端按基线全量的 Codec 解；修前自定义 packer 在同一视图里换 Codec 时接收端静默错用（`TestADeltaInAnotherCodecThanTheBaselineGoesOutAsAFull` 修前原文 `session 1 read "delta@2" as codec 1`）。Manager 按（会话, subject）记基线 Codec（只随全量变，空载荷增量不改，与 `Decoder` 相同），不符就不发这份增量、订阅转回待快照，下一次 Flush 收全量（Reason = Resync）；基线已是新 Codec 的会话照常收增量。新增 `entitysync_codec_resyncs_total{namespace}`、`ManagerStats.CodecResyncs` / `ManagerCounters.CodecResyncs`、限频 Warn。同一 Codec 的 packer 帧逐字节不变（未超额金样照旧）。

- **新增**（C# 客户端 `Roost.Client.Terrain` + gameplay/terrain 测试金样）：**可编辑地形 T03 客户端岸线与 T04 重建调度（算法层）**（维护者 2026-11-10“未完成的代码先完成”，Unity 表现与验收后置；方案 §31、证据）。`TerrainShoreBuilder`：Marching Squares 提取双线性高度 = 水位 − 0.5cm 的等高线——整数厘米点上与服务端“取整高度 < 块水位”逐点等价，等于水位 / 整边等高无需特判、不会除零；交点按边的规范方向在世界采样坐标里算（相邻块逐位相同）；鞍点 asymptotic decider 用整数精确判定，恰好相等按不连通；有界细分在“切线平行于弦”的精确最大误差点二分（缺省 1cm / 4 层，`MaxDeviation` 如实报告）；输出岸线折线（水在左）、格分类与水面多边形、水位不同块边 / 地图边的侧壁、顶点 H − L（泡沫 / 湿润带）。`TerrainChunkBuilder` / `TerrainChunkBuild`：顶点、中心差分坡度、`TerrainLod`（级别 0～5，块边步长取两侧较大者，无 T 接缝）、岸线，依赖读取表（坡度读 8 个邻块）与公共边输出一致判定 `SeamMatches`。`TerrainRebuildScheduler`：视图变化按变化矩形只标读到它的块；依赖装齐且 `Confirm` 后才派发（基础包可读不等于覆盖块已确认）；发布前核对最新任务、会话 / 地形代际、LOD 与每个依赖块被读到的采样，与正在显示的邻块公共边对不上的结果暂存、整组一起发布；待重建按块去重、在途 ≤ `MaxInFlight`；`BeginSession`（重连）/ `SwitchTerrain`（换包、换水位）。新增 Go 生成的岸线金样 `client/spec/terrain-shore.pack` / `terrain-shore.json`（`gameplay/terrain` `TestClientShoreGolden`）。服务端行为、协议、存储不变；没有在 Unity / IL2CPP 上运行；“覆盖块已确认”的服务端信号等七项取舍待维护者确认（§31.7）。

- **协议变化 / API 变化**（framework/sync/frame + framework/sync/entitysync + codegen DAO + C# / C++ 客户端 + game-demo）：**实体同步的增量只带变化本身：一步移动从 140 字节降到 30 字节**（证据、[线格式](docs/framework/ENTITY_SYNC.md#线格式帧协议-2--信封-v3)、[实现 §2H](docs/framework/impl/04-sync.md)）。修前玩家走一步单帧 140 字节，位置只占 5 字节：32 字节定长帧头、9 + 9 字节定长对象 / 组件头、64 字节定长 subject 信封、每个增量都重复命名空间与视图键字符串，DAO 补丁再带一遍实体 ID。改为：
  - 帧协议 2（`frame.ProtocolVersion = 2`，魔数 `RF`）：整数一律最短 uvarint，增量帧写 `Tick−BaseTick`，Archetype 只在 create 上；`frame.MaxHeaderBytes` / `MaxObjectHeaderBytes` / `MaxComponentHeaderBytes` 是编码上限。
  - subject 信封 v3（`entitysync.WireVersion = 3`）：增量只带 BaseVersion、版本差值、可选 mask / reason 与载荷，身份（subject ID、Kind、命名空间、视图键、Codec、LOD、视图 schema）从同一对象引用的全量继承，BaseVersion 照旧逐对象核对；全量里视图键 `default` 写成空串。同一视图的 packer 必须始终用同一个 Codec。
  - DAO 增量补丁不带 `entity_id`：生成新方法 `MarshalSyncDelta(mask)`，`MarshalSyncChanges` 不带 ID；Go / C# 的 `ApplySync*` 在增量上把缺省的 0 当作沿用基线的 ID，不同的 ID 照旧拒绝。
  - 结果（生成的 game-demo，`TestScenePositionStepsCarryLittleBesidesThePosition`）：玩家 / 怪走一步 30 字节，同一帧每多一个对象 20 字节（修前 140 / 146、108）；玩家进入视野 205 → 117，三只怪 443 → 238。一群人同时斜走（`TestMainViewMeasureMovingCrowdBytes`，每对象一拍约 30 字节，修前约 118）：64 个每个观察者 9.5KB/s（修前 37.3），128 个 18.6KB/s（修前 73.5，超过 50KB/s 预算）。
  - **API**：删除 `entitysync.DecodeSubjectUpdate`（增量不能单独解码）；客户端、机器人、测试改用有状态的 `entitysync.NewDecoder(limits).Decode(frameBytes)`（每连接一个，内含 `frame.Receiver`，返回 `ReceivedFrame`；旧 epoch / 重复 tick 返回 `ErrStaleFrame`）。`entitysync.DecodeFrame` 只解外层帧。C# 为 `SubjectUpdate.Decode(data, baseline)`（`EntityViews` 自动传基线），C++ `roost::sync_receiver`。
  - **升级要求**：线格式不兼容旧版（线上尚未部署，不做兼容）：服务端、Go / C# / C++ 客户端、机器人与 loadtest 一起升级，先停旧进程再起新进程；业务工程执行 `roost generate` 重新生成 DAO（`MarshalSyncDelta`、新的 Apply），自定义 packer 的 `PackSubjectDelta` 改用 `MarshalSyncDelta`（仍用 `MarshalSync` 也能被应用，只是多带 ID），自己写的接收端从 `DecodeSubjectUpdate` 改到 `entitysync.Decoder`。
  - 未做：场景主视野仍用缺省视图 `"*"`（附近玩家收到别人的 exp / gold / items / attr_base，全量多约 40 字节）待产品决定；增量补丁的 `sync_format`（3 字节）、标量包装（每字段 2 字节）等候选；远处降频不在本轮。

- **行为变化**（game-demo）：**开地形的普通场景按游戏尺度：视野 32m、单进程 2048m 地图、同步 128 个对象**（维护者 2026-11-10 口径；方案 §29，证据，取代 §28 的 30m / 64 个 / 1024m）。`TerrainView` 改为进入 32m、离开 35.2m、客户端 16～64m（离开上限 67.2m、步长 3.2m）；主视野名额从服务端常量 `sceneMaxVisible` 移进场景配置 `gamescene.View.MaxVisible`（`DefaultView` 64、`TerrainView` 128），会话上限由名额推出（`sceneSessionObjects` = 名额 + 3 + 33：不开地形 / 分区场景仍是 100、`Limits` 保持零值，开地形的普通场景 164，会话引用表加地形 64 为 228；`sceneTerrainMaxObjects` 改为按视野计算的函数）；普通场景的地图上限从 1024m 见方的面积提高到 2048m 见方（32 × 32 块；更大的图仍在 `terrainRegion` 里拒绝、指向分区场景）。实测：2048m 平地 / 起伏地形整张装入约 10～17ms、视图约 12MiB（每块都改过约 30MiB）；2048m 地图 4000 人每次复制约 20ms；128 个同时动时一个观察者按修前的增量编码约 73.5KB/s、超过每观察者 50KB/s 的预算；与上一条（帧协议 2 / 信封 v3）合起来同一用例约 18.6KB/s，在预算内（方案 §29.6）。AOI 块边长 32m、demo 缺省地形包 16 × 16 块、不开地形的场景与分区场景都不变；协议、存储、C# 代码不变——显式设 `EntityViews` 容量的客户端不得小于 228，`SyncFrame.Decode` 缺省 100 收得下每帧 164 个对象。七项取舍待维护者确认（§29.8）。

- **修复 / 行为变化**（framework/entity + framework/sync/entitysync）：**on_change 冻结内容不再因“已有冻结 / 交付在途”升成全量，已有基线的观察者照常收增量**（证据）。修前 `SubjectSyncState.FreezeSyncViews` 在冻结槽里已有内容、或同一 subject 的捕获在途（Flush 已捕获、尚未提交版本）时，把这次冻结一律升成 `Full`（原因 Resync）发给全部观察者；在途捕获提交后，这份冻结也留在槽里不释放，下一次变化又因“已有冻结”升成全量。生成 game-demo 的 `TestBuildingsReachAnotherClientOverRealTCP` 偶发“第二次改参数以全量 132 字节发出”就是这条链路：判重、什么都不写的第二次 `SetParams` 恰好落在后台复制循环推送第一次改动的窗口里（方案 §27.3 记的“第一次改参数可能以全量发出”也是它，不是 `preserveDirty`，后者只用于周期类型）。现在冻结的就是此刻一次普通捕获会得到的内容（增量从当前版本起、带全部未确认的变化）；在途捕获提交后这份增量的基线过时，由已有的基线校验拒绝复用、在 Entity 锁内按新基线重新捕获（只带确认之后的变化，列表操作不重放），在途捕获被整轮重试作废时原样复用；在途捕获提交、内容已交付到同一代际时归还那份过时冻结占的字节。代价：交付在途时提交的变化，Flush 要多取一次 Entity 锁、多打包一次增量（以前是多发一份全量给每个观察者）。回归 `TestACommitDuringAnInFlightCaptureLeavesTheNextChangeADelta`、`TestAChangeCommittedDuringAnInFlightCaptureGoesOutAsADelta`、`TestTwoCommitsBeforeAFlushCoalesceIntoOneDelta`（entitysync，修前 4 处红：全量 / 冻结字节残留）与 `TestAFreezeDuringAnInFlightCaptureNeverReplaysTheCapturedOperations`（entity，去掉基线校验即红）；`TestFrozenContentCoalescesAndRetainsBudgetUntilSettlement` 按新契约改为“增量、多一次重新打包”。game-demo 的建筑用例改为两次改参数都必须是增量。[同步契约](docs/framework/ENTITY_SYNC.md) · [实现 §2A](docs/framework/impl/04-sync.md#2a-冻结发送和客户端权限实现走读)

- **行为变化**（game-demo）：**开地形的普通场景，主视野按游戏尺度放大**（维护者 2026-11-10 对方案 §27.10 A 按推荐，B / C / D 按推荐、不改 `policy.AOI`；方案 §28，证据）。主视野的尺度成了场景配置 `gamescene.Config.View`（`DefaultView` / `TerrainView`），`TerrainConfig` 给出进入 30m、离开 33m、客户端 15～60m（离开上限 63m、步长 3m）与 AOI 块边长 32m（`TerrainBlockSize`；1m 块在新视野下每个观察者 4624～16384 块，超过 `policy` 的观察者块预算 1024，构造被拒）；场景同步的主视野 Interest 读它，`scene.go` 的五个视野常量删除，分区场景的编译期断言改用 `gamescene.DefaultMaxLeaveRadius`。玩家、怪、建筑同一个视野、彼此 30m 以内可见（原来 1.2m），站在建筑旁边看得见四种建筑（keep 从外面看）。**不变**：不开地形的场景与分区场景的 Base 仍是 demo 尺度（1.2m / 1.5m / 0.6～2.7m，1m 块，逐字段断言）；“最近 64 个”、会话上限 100 + 地形 64、超额降级；普通场景的地图上限仍是 1024m 见方的面积；客户端与协议（服务端在 `SceneViewResponse` 答生效的视野）。实测（1024m 地图、1000 人、2000 怪、1024 座建筑，重负载机器、6 轮交替）：每次复制约 3.2ms（人人开最大视野约 12ms），场景常驻约 67MiB；每观察者下行常见约 7～9KB/s、上限约 35～46KB/s；缺省视野下镇子密度基本不挤，开到 60m 时 33m 外的玩家 / 怪被建筑挤掉。七项取舍待维护者确认（§28.8）。

- **行为变化**（game-demo）：**建筑的订阅跟随玩家与怪，可编辑地形里只有地形块是特殊实体**（维护者 2026-11-10：“建筑订阅跟随玩家和monster,后续只有terrainentity特使，别的entity都是普通的entity”；方案 §27.10，证据）。建筑与 Monster 完全相同地经场景 `ShowSubject` / `HideSubject` 进出场景主视野（位置是占地中心），与玩家、怪共享主视野的半径、“最近 64 个”与超额降级（D17）；删掉建筑自己的 Interest（200m / 128）、地形视点向建筑的转报、`ManagerConfig.Namespaces` 的 `building` 一类与 `TypeSchedules` 的建筑条目（会话引用表上限 292 → 164，C# `EntityViews` 显式容量下限随之是 164）；拆除现在退役 subject。`Scene.ShowSubject` 改用 `RegisterAfterRetirement`（与 `Join` 相同）：拆除的 remove 还没发出去就在同一锚点再放时，登记排在退役之后，先 remove 后 create（怪每次是新 ID，不受影响）。建筑提交后通知的修订号判定与 Show / Hide 改在同一把锁里，防止并发的两个通知倒序生效（结构性守卫，没有红用例）。TerrainEditor 本来就是普通实体（持久、不同步、无订阅），块上的 `Lots` 仍只是服务端串行化索引。**demo 尺度的影响**：主视野是给人的 1.2m（客户端最大 2.7m），站在建筑旁边看不见它（四种建筑在缺省视野里都看不见，最大视野只看得见 hut 与 tower），建筑至多占 4 个名额、视野满时会挤掉附近的玩家 / 怪；AOI 的上限是近似语义，静止的建筑被上限忽略后要等看的人移动才重新参选。主视野尺度、按类型名额、按占地范围、静止目标重新参选四项待维护者确认，本轮不改主视野参数。存储、协议、C# 客户端不变；只影响新生成的 game-demo。

- **新增 / 存储 / 协议变化**（game-demo + C# 客户端夹具）：**建筑是普通的同步实体：配置 ID + 修改参数值**（维护者 2026-11-10：“建筑是个entity, 这样呢，是不是就统一逻辑了，不用走特殊逻辑”；方案 §27，证据）。新增配置表 `building`（模型标识、占地宽高、`MaxRise` / `MaxCut` / `MustLevel`）与 `building_param`（参数槽：名字、最小、最大、缺省），原 `building.Catalog` 常量迁入（demo 四种：hut、hall、tower、必须整平的 keep）；跨行规则在启动与每次热更新时检查，热更新不许删已有配置 ID、不许改宽高。`BuildingDao` schema 2：`Kind`（键 3，弃用）改为 `ConfigID`（键 9），加 `Params []int32`（键 10）与锚点 `GX` / `GY`（键 11、12），状态、属主、配置、参数、朝向、锚点、地基同步；占地只由配置宽高与朝向决定，参数不改变占地。建筑与 Player / Monster 走同一条 entitysync 链路（`sync=true`，命名空间 `building`；订阅见上一条 §27.10，首版的建筑 Interest 200m / 128 与 `Namespaces` 的 `building` 一类已删，会话引用表上限仍是 164）：放置提交后进场景、拆除提交后撤出、改参数发增量，启动对账通过的建筑在场景启动后登记。协议 `Building`（10039）键 3 改名 `ConfigID`、加 `Params`（键 8）与 `op` 3 改参数（属主、判重与笔刷共用账本、不锁块），答复加 `ConfigID` / `Params`；新业务码 100066 `building_config`、100067 `building_params`。块上的 `Lots` 保留为服务端内部的串行化索引、不同步。启动对账新增 `Misconfigured`（配置 ID 没了或宽高变了：保留、不改）。C# `Roost.Client.Terrain.Tests` 加建筑同步夹具（`regen.sh` 从 `BuildingDao` 定义生成）。**升级须清空 `buildings` 与 `terrain_chunks`**（未上线，不迁移；旧 schema 记录拒绝），客户端按新协议发 `ConfigID`。分区场景的放置见上文 P5 一条（占地在一个格里的转发给写它的格，跨两个地图进程的直接拒绝）。

- 修复（gameplay/cellworld，原型）：**冻结报告晚于交接结论到达时，旧格区域表留下一条永久的 frozen 记录**（证据；收掉此前记为“尚未确认”的“旧格 frozen 超过 HandoffAbort 仍未消失”）。角色心跳里冻结、提交后先发 Offer、再把冻结报告交给出站队列攒批投给 Scene；交接结论（OfferReply 或新格 Ghost 的隐式确认）在锁 Scene + 角色的事务里直接删本地记录、留 owner = 新格的 Ghost。报告那一批晚到时 `applyReports` 找不到记录，就按报告新建了一条冻结记录并删掉刚留下的 Ghost：实体已销毁，没有任何东西再清掉它——旧格 `Inspect` 一直报 frozen、区域表把它当本地实体放进别的玩家的 witness（停在冻结点），新 owner 的 Ghost 更新每次都投一个找不到实体的隐式确认（计 `StaleDrops`）。整包 `-race` 加压时 `TestWorldStraightCrossing`、`TestWorldJitterAtBoundary`、`TestNATSWorldDiagonalThroughFourCellCorner` 等收尾超时的现场都是它（旧格 `accepted=1 aborted=0`、区域表 frozen）。现在本地记录只由装入建立，异步到达、找不到记录的非删除报告丢弃（计 `StaleDrops`）。回归 `TestLateFreezeReportDoesNotResurrectTheRecord`（把含冻结报告的那一批挡到旧格收到 OfferReply 之后；修前 `entity 1873 is frozen in (0,0) (want Real only in (1,0))`）。线上格式、存储不变。

- **行为 / 协议变化**（gameplay/cellworld + game-demo）：**积分按千分位整数累计零头，子步截断不再吃掉速度**（维护者 2026-11-10：“截断按照现在的浮点数*1000作为整型数处理”；证据，收掉）。修前 `integrate` 每个子步按 `VX·dt/1s` 向零截断：按 `Beat.Elapsed` 积分后拍长不是 `Period` 的整数倍，400/s 实测只走 389～391/s，每拍不足 1 单位的低速（10/s、50ms 一拍）一直不动（`TestIntegrationKeepsTheSubUnitRemainder` 修前红：`v (400, 0) for 3.106s moved (1225, 0), want (1242.400, 0.000) within 1 unit`、`v (0, -10) for 10s moved (0, 0), want (0.000, -100.000) within 1 unit`）。现在每子步的位移按千分位整数算（速度 × dt / 1ms，每子步只丢不到 1 千分位），不足 1 单位的零头存在 `ActorState.FracX` / `FracY`（范围 (-1000, 1000)，与位置一起随事务回滚），下一子步接着累加；位置字段、witness、Ghost、回写里的位置仍是整数单位。零头规则：与累计位移同号；世界边缘按真实位置判定（恰在边上而零头指向界外也算越界），停在边上、这条轴零头清零；被地面挡住停在上一个整数点、零头清零；新输入改速度、交接被拒不动零头；进场 / 生成为 0。减速格（游泳）由“每点 ⌈10⁶/s⌉ 的路程预算、用完丢余数”改为按速度千分比缩放位移，进入速度不同的地面格时从那一点起缩放剩下的位移（进入新格那一步仍按旧格速度算），游泳也不再丢余数；没有地面与处处速度 1000 的地面仍逐位相同。**线上格式 `WireVersion` 7 → 8**：交接 Offer 带零头（`fx` / `fy`），目标格接着累加，收到不在 (-1000, 1000) 里的当作 0；未上线不兼容，**升级须先停旧进程再起新进程**。game-demo：SceneActorDao / MonsterDao 新增不持久、不同步字段 `CellFracX` / `CellFracY`（store `cell_frac_x` / `cell_frac_y`），`game/partition` 的映射同步，已生成工程需重新生成或手动同步这两处。存储不变。

- **行为变化**（game-demo + gameplay/terrain）：**demo 的缺省地形改为平地**（维护者 2026-11-10，方案 §25.6）。`cmd/terrainpack` 缺省 `-shape flat`：整张图在水位之上 1m（缺省 401m，`-ground` 可改）、全是草、处处可走，挖下去超过 1m 即成水；原来的起伏地形改为 `-shape generated -seed N`（原缺省包在 45° 规则下向东一步只有 45.5% 的边走得通）。`-base-revision` 不给时按形状取：平地 2、起伏 1（D13：同一版本号只对应一份原始地形），用旧缺省包改过的块换上新缺省包时按 D13 丢弃。`gameplay/terrain` 新增 `Flat(meta, raw, material)`，`Generated` 逐位不变。缺省尺寸由 2 × 1 块改为 16 × 16 块（1024m 见方，正好是普通场景的上限：AOI 块表约 56MiB、每次 GC 多约 3ms）；分区示例改为 `cell_size: 51200`、`cols: 2`、`rows: 2`。

- **新增 / 格式 / 存储 / 协议变化**（gameplay/terrain + C# 客户端 + game-demo）：**可编辑地形 P4 水与建筑（T07 服务端）**（方案 §25、证据、[demo README](demo/README.md)）。区域水位线：`terrain.Meta.WaterRegions`（块对齐、互不重叠、至多 1024 个），一块一个水位，`IsWater` / `Probe` / `WaterDepth` / 行走 / 放置同一来源，C# 同步实现；`terrainpack -water-region`。普通场景的建筑：`Building` 实体（kind 13）、协议 `Building`（10039）放置 / 拆除、校验（地图内、块已装、不重叠、不在水下、坡度、每人上限 16）、可选同一事务整平地基、占位接入 `Map.Walker()`；重叠检查在块的锁里读块上的占地记录（串行化点），启动时对账，原始地形换版后建筑保留、整平过的地基按原世界高度重新整平。分区场景不接建筑（`building_disabled`）；建筑本轮不同步。§25.5 七项维护者 2026-11-10 确认按推荐。**不兼容**（未上线，不做迁移）：原始地形包格式版本 1 → 2（旧包拒绝，须用新 `terrainpack` 重新生成）；`TerrainChunkDao` schema 3 → 4（加 `Lots` / `LotRevision`）、`TerrainEditorDao` schema 1 → 2（加 `Buildings`），旧记录拒绝，升级须清空 `terrain_chunks` 与 `terrain_editors`；新集合 `buildings`；新业务码 100060～100065。

- **新增**（game-demo + scripts）：**开地形的分区场景真实多进程演练**（方案 §26、证据）。`scripts/test-seamless-demo.sh` 加 `ROOST_SEAMLESS_TERRAIN=1` 模式（4 × 2 块平地包、`cell_size` 12800、两个格进程 + 只做 Base 的进程；边界编辑到邻格 Ghost 带与各进程客户端、真实 SceneActor / Monster 被邻格的坎挡住与挖平后交接、kill -9 格进程后编辑仍在且副本对齐）与 `ROOST_SEAMLESS_PROJECT_HOOK`（变异用）；不设时原演练不变。生成 demo 新增只读 GM `gm.terrain.probe`（本进程地形视图里各块的归属、装入、版本与数据摘要，各点高度）。没有发现框架或 demo 缺陷；不改存储与协议。

- **新增**（gameplay/cellworld + game-demo）：**可编辑地形 P3 跨格移动按地形判定（T06 剩余）**（方案 §24、证据）。cellworld 新增可选地面钩子 `NodeConfig.Surface func() Surface`（`Surface` 与 `movement.Surface` 同形，`terrain.Walker` 实现）：角色每拍取一次地面，积分沿位移逐个整数点走、进入新地面格问 `Step`；被挡时停在上一个点，玩家速度清零、NPC 原路折回（同世界边缘的处理），减速格（游泳）按速度千分比折算路程，站立格没有定义（块没装入）一步不走、不猜平地；新增计数 `NodeStats.SurfaceBlocks`。钩子为 nil 或返回 nil 时积分逐位不变。game-demo 开地形的分区场景里托管格的进程装 `partitionSurface`（`Map.Walker()`，夹到分区世界；世界大于地形图时启动 Warn、图外不可走）：交接之前走出本格的那一段按本进程视图里邻格块的 Ghost 副本判定，交接之后按新格自己的视图。线上格式、存储与 DAO 不变；只做 Base、不开地形的进程不变。成本：全速玩家一拍约 1µs、慢 NPC 约 0.1µs，0 分配。限制：真实多进程演练未跑；分区场景的刷怪点 / 进场位置不按 `Standable` 检查；五项取舍待维护者确认（§24.5）。

- **行为变化**（game-demo）：**开了地形的普通场景，场景世界取地形图大小**（原为 `DefaultConfig` 1000 × 1000，即 10m 见方；方案 §23、证据）。新增 `gamescene.TerrainConfig(bounds)`：场景实体的地面、场景同步的 AOI 与 Walker 边界都是整张地形图，AOI 块边长 100、视野半径与出生点不变；服务 Init 改为先装地形再建场景，`lifecycle.EnsureWorldScene` 多一个 `gamescene.Config` 参数（场景单例经新的 `SceneLifecycle.GetOrCreateOn` 带建造参数创建，已存在于别的地图时报错）。测量（新增 `policy.BenchmarkAOIWorldSize`）：块边长不变时移动与批量重评的成本与世界大小无关，只有按块数预先分配的块表变大——demo 缺省 2 × 1 块多约 0.4MiB；块表上限 2^20 块即 1024m 见方（16 × 16 块）约 56MiB、构造 12ms、每次 GC 多约 3ms；1w 方图在块边长 100 下被块表拒绝，放大块边长则稀疏人群移动成本约 +150% 至 +160%。因此普通场景的地形图超过 1024m 见方的面积时，在打开地形包后、装入任何块前拒绝（进程启动失败，提示改用分区场景）；分区场景不受影响。不开地形、分区场景的场景实体与之前相同。原 P3 端到端用例里只横穿 10m 的墙 / 湖改为横穿整张图。只影响新生成的 game-demo；已生成工程不受影响，存储与协议不变。

- EntityTimer 增加每 Driver 的到期投递预算（`BatchLimit=128`、`BatchInterval=10ms`），准入失败（队列满、引擎停止中等）后停止本轮并退让 1s、一轮至多一条 Warn，新增积压指标 `entitytimer.overdue_ms{driver}`（单 Driver 上限 BatchLimit/BatchInterval，缺省每秒 12,800 条），未尝试任务保留原到期状态；取消后不再发起投递。沿用与 heartbeat 共用的 Nest 业务执行链，保留持久期限和周期心跳各自的调度、确认语义，见 [时间手册](docs/framework/guide/10-time.md)。

- **新增 / 协议变化**（gameplay/cellworld + gameplay/terrain + game-demo）：**可编辑地形 P3 Ghost 副本（T05）**（D19 维护者 2026-11-10 确认按推荐，方案 §21、证据）。cellworld 线上格式 v6 → v7：新增扩展消息（`NodeConfig.Ext` 按命名空间登记处理器、`Node.SendExt` 非阻塞排进出站队列，可在提交后回调里调；计数 `ExtOut` / `ExtIn` / `ExtDrops`），v6 及更早的消息按坏消息丢弃。`gameplay/terrain` 新增块副本 `Replicator`（与传输无关）：副本按拥有者分组订阅、每秒续期兼补齐（租约 3 秒），拥有者在块提交后推整块；版本只进不退，每条消息带原始地形包 `BaseRevision`、不同即整条丢弃，所以丢失 / 重复 / 乱序 / 任一边重启至多一个续期周期对齐，D13 重置后旧推送不能恢复覆盖。game-demo 开地形的分区场景：Ghost 带里邻格写的块随邻格提交更新（`terrainmap.Map.ApplyReplica`，Version 0 撤回到原始块），Base 进程按玩家的地形视点（cellworld witness 里玩家自己的位置）订阅附近别的进程写的块，改过的块作为只读 `terrain_chunk.Replica` 进同一个同步 Manager 与地形 Interest，客户端看到的对象、编码与按下标的增量与本格的块相同；`gm.scene.partition` 多一栏 `terrain`；跨格编辑仍拒绝（P5）。实测：边界编辑到邻格 Ghost 约 2～12ms、到别的进程的客户端约 7～48ms（新订阅即时全量，之后按 TerrainChunk 1 秒周期）；回环 / 真实 nats-server 上提交到副本 p50 182µs / 227µs，每块推送约 3.7KB（每个订阅进程一份）。限制：各进程原始地形包版本不同时不复制（换版须整组换包重启）；拥有者数据倒退不拉回副本；真实 Mongo / WAL 崩溃演练与 T09 规模未做。**升级须先停旧进程再起新进程**（线上格式 v7，未上线不兼容）；存储不变；新生成的 game-demo 多 `terrain_partition.go` 与 `terrain_chunk/replica.go`。

- **行为变化**（gameplay/cellworld）：**角色位置按心跳实际经过的时间积分，不再按回调次数**。修前 `integrate` 每拍固定按 `cfg.Period` 积分，驱动停顿后一次心跳覆盖 150ms 也只走 50ms（`TestActorIntegratesTheElapsedTimeNotTheBeatCount` 修前红：“moved the npc to x=2050, want x=2150”），与 [时间实现说明](docs/framework/impl/10-time.md) 的“业务按实际经过时间计算”不符。现在按 `Beat.Elapsed`（Heartbeat 已夹在 `[0, max(1s, period)]`）分成不超过 `Period` 的子步积分，每个子步之后照旧检查交接，冻结前越界不超过“交接带 + 一个子步”。**API 变化**：`cellworld.ActorBeat(a, now)` 改为 `ActorBeat(a, now, elapsed)`；新生成的 game-demo 传 `beat.Elapsed`，已生成工程升级 core 后要跟着改调用。

- 可编辑地形 P3 移动与寻路（单格）：`gameplay/terrain` 新增 `Walker` / `WalkRules`（1m 节点间坡度 45°、台阶 50 厘米、陡降 3 米、涉水 50 厘米、游泳 60% 且站在水面；地图外、块未装入、占位钩子不可进入）与高度场八方向加权 A*（距离 + 爬升代价，估价放大 1.5 倍、代价至多比最优多 50%，上限 4096，路线带所经块版本 `Route.Fresh`，不缓存）。`gameplay/movement` 新增可选 `MoveConfig.Surface`：每进一个地面节点判定、游泳减速，返回 nil 时逐位不变。game-demo 普通场景开地形后玩家/怪行走、`PathFind`、瞬移与落点（`scene.Terrain` 新增 `Surface` / `SetSurface` / `Standable`）走高度场；不开地形与分区场景不变。服务端位置不加 Z（`Walker.StandZ` 推出）。新增 1 秒同步窗口内挖前方/挖脚下/抬地的纠偏端到端测试。跨格（cellworld）未接，见方案 §22。

- **行为 / 协议 / 存储变化**（game-demo）：**地形编辑请求按（玩家 ID, 编辑序号）判重，修复 T01 / T02**（D18，方案 §20、证据）。修前：块上 `Applied` 只记最近 32 个编辑 ID，被挤出后旧请求重放会再执行一次（T01，修前红 Version 41 → 42，重启后同样）；编辑 ID 混合后截成 63 位，构造的不同请求（同一玩家两个请求、两个合法玩家）会被当成重复、不执行（T02）。现在每个玩家一份编辑账本 `TerrainEditor`（kind 12，集合 `terrain_editors`：已应用的最大序号 + 其下 64 位窗口，两个 int64 原样存 64 位），与覆盖到的块在同一笔 Nest 事务里锁住、一起提交或回滚；窗口内应用过的答 `Duplicate`，没应用过的照常执行（乱序），低于窗口的答新业务码 100059 `terrain_seq`（带 `LastSeq`，不执行、不写），比 `LastSeq` 大出 2^20 以上同样拒绝；同一（玩家, 序号）至多执行一次，不依赖窗口外的记录。**协议**：`TerrainEditRequest` 字段 1 `RequestID` 改名 `Seq`（仍是 `uint64`，取 1～2^63−1，按玩家单调递增；`Seq = 0` 是续号查询，只答 `LastSeq`、计 20 点配额），`TerrainEditResponse` 新增字段 5 `LastSeq`。**存储**：`TerrainChunkDao` schema 2 → 3，删掉 `Applied`（store 键 5 弃用）；新增 `TerrainEditorDao` schema 1。`terrainmap.EditID` 删除，`terrainmap.Open` 多一个账本 lifecycle 参数，新增 `Map.LastSeq` / `ErrStale` / `ErrSeqAhead` / `*SeqError`，`BrushResult` 多 `LastSeq`。过期、超前与重复一样只计 20 点配额。顺带改正 demo 里两处过时的同步注释（Player / TerrainChunk 的 `PublishSyncDirty`：已接 Nest 提交观察者，事务内的标记并入事务条目、回滚时一起丢掉）。**升级须清空 `terrain_chunks`**（schema 2 的记录按 `ErrSchemaMismatch` 拒绝；未上线，不迁移）；客户端须改用 `Seq` 并在会话开始先查 `LastSeq`。只影响新生成的 game-demo；地形同步视图与 C# 同步夹具不变。真实 Mongo 的账本重启重放 `TestTerrainEditLedgerRealMongo` 已挂入 `scripts/test-demo-generated.sh`。

- EntitySync 类型调度修复（2026-11-09 审查）：周期类型在窗口内只为本轮能拿到快照的订阅做即时快照。修前入场后尚未 Ready 的 Hold 会话订阅脏地形块时，每次 Flush（含其他类型的唤醒）都重打包一次全量、推进一次版本，老观察者到期时也被迫改收 Full（`TestTypeScheduleHeldSnapshotDoesNotRepackWhileWaiting`，修前 5 次 Flush 打包 5 次、版本 0→5）。

- game-demo 正式启用混合同步：服务在 Nest 构造前通过新增 `wiring/nest.NestSyncObserverProvider` 提供观察者，Init 后接 Scene；Player/Monster on_change、TerrainChunk 1 秒脏增量。观察者与 EntitySyncSetup/self_sync 或显式选项冲突时拒绝启动。新增真实 TCP 玩家/地形混合、即时新订阅、观察者捕获/唤醒/撤回测试；历史 periodic 测量夹具保留，新模式容量未测。

- EntitySync 新增 `ManagerConfig.TypeSchedules`：按 SubjectKind 覆盖同步节奏，周期类型跳过提交冻结、按首次变脏固定窗口合并；即时全量/remove 不等待周期，Drain/Stop 可强制处理。独立快照保留待发变化，下一次周期更新必要时回退 Full。配置/代价见 [类型调度](docs/framework/ENTITY_SYNC.md)；game-demo 生产者接线见上一条。

- Heartbeat 每次 ticker 通知只推进一格，驱动停顿后顺延、不集中补格；在途重投改按系统单调时间判断，在下一到期格检查。业务按实际经过时间计算，`Beat.Elapsed` 上限保持；见 [时间实现说明](docs/framework/impl/10-time.md)。

- game-demo 地形首批参数落地：编辑配额与桶容量从 300 改为 270 点/秒；`cmd/terrainpack` 默认 `HeightBase=-10000` 厘米（−100 米），水位独立、旧包不自动修改，换基准须换 BaseRevision。CLI 拒绝 int32 范围外的高度/尺寸，避免转换回绕；新增包默认值、覆盖与查询测试。按类型同步（已由上面两条实现）及圆滑岸线策略（尚未实现）见后续方案。

- **行为变化**（sync/entitysync + wiring/selfsync + game-demo）：**会话持有对象超过上限时超额降级——减少同步对象，不关会话、不断开**（维护者 2026-11-08 决定 D17“超额降级：减少同步对象，不断开”；[ENTITY_SYNC“超额降级”](docs/framework/ENTITY_SYNC.md#超额降级会话持有对象超过上限)、方案 §18、证据）。以前一类对象（`Limits.MaxObjects` 或 `Namespaces[...].MaxObjects`）超出时下一次 Flush 关闭整个会话（`object_limit`），会话 ID 是玩家 ID 时断开玩家、重连回同一人堆会反复断开；现在 Manager 暂缓放不下的新对象（钉住在前、Profile 优先级、实体 ID 排序，不截断），经新的 `SubscriptionSourceHooks.Deferred` 通知订阅来源（仍在暂缓里每秒再通知一次），有空位时按同一排序放回；Interest 收紧该玩家空间视野的可见上限、从最远的开始退订，最终留下最近的 N 个，拥挤散去后带滞回逐档放宽（冷却 1 秒起、失败加倍至 32 秒）；自身（SelfView、Interest 的 self）经新的 `SubscriptionSource.SubscribePinned` 钉住，永不暂缓，必要时挤掉同类最低优先级的未钉住对象；Group / Direct / GroupView 只暂缓、等空位；地形命名空间同样适用，一类满了只降级这一类。**`SessionLossObjectLimit` 删除**，`SessionLost` 与 `player.sync.session_lost_disconnect.total{reason}` 不再出现 `object_limit`（编码时的持有上限错误只可能来自内部不一致，归 `encode_failed`）。新增观测：`entitysync_over_limit_deferred_total{namespace,reason}`、`entitysync_over_limit_waiting{namespace}`、`entitysync_interest_over_limit_total{action}`、`entitysync_interest_limited_views`（后两个 Gauge 是进程内加总）、`ManagerStats.OverLimitWaiting / OverLimitDeferred / OverLimitEvicted`、有暂缓时 `CheckHealth` degraded、限频 Warn；新增 `AOI.SetObserverLimit`。未超额的会话帧逐字节不变（对照 b4699758 的 SHA-256）；客户端、帧格式、存储不变，不需要清数据。仍应用 `MaxVisible` 把持有量压在会话上限以内，超额降级只是兜底。同机前后基准（count 6，benchstat）：frames / packs / wire-B 与 allocs/op 全部相同；`SessionRecovery` B/op +1.3%（`sessionLifetime` 跨入 64 字节分配档）、`ExhaustedSnapshotWindow` +1.4%，每个订阅多 16 字节（`subscription` 96→112）；`AOIBatchRecompute` 的 4 worker 稀疏一档 +7～11%、原因尚未确认，其余无显著差异。game-demo 用例改为断言不断开（`TestACrowdOverflowingASessionShrinksTheViewInsteadOfDisconnecting`、`TestTerrainChunksOverTheirLimitShrinkTheView` 取代原先断言断开的两个）；新生成的工程随之改变。**升级要求**：已生成工程的 `internal/service/game/scene_test.go` 引用了删除的 `entitysync.SessionLossObjectLimit`，升级 core 后该测试文件编译不过，需重新生成（或删掉其中的 `TestACrowdOverflowingASessionDisconnectsThePlayers`）；业务代码里按 `object_limit` 分支的 `SessionLost` 处理同样要删。
- **行为变化**（game-demo + gameplay/terrain）：**玩家改地形的限流从“每人每秒 2 次”改为“每人每秒 300 个改动点”，材质整字段守卫从 1000 点降到 500 点**（维护者 2026-11-08 对方案 §16 两项待决定的答复，D16；方案 §17、实测）。`terrainmap.Policy.EditsPerSecond` 换成 `EditPointsPerSecond`（300）与 `MinEditPoints`（20）：一次编辑的点数是事务之前在视图上算出的会改变的高度点数 + 材质点数（共享边点只算一次，一个点两者都改算 2），至少 20；令牌桶容量 300，桶满时可以透支一次（r=16m 笔刷、整平 / 地基照样能做，做完等补满）；不够时整笔拒绝、零写入（业务码 100056 `terrain_rate` 不变，文案改为 `terrain edit point quota used up`）；重复请求与确定没改的拒绝只计 20 点。`gameplay/terrain` 新增 `View.BrushChanges`（只数不改、不复制块数据）。`terrain_chunk.MaterialsGuard` = 500：玩家 r≈13～16m 的改材质发整字段约 4.1～4.9KB（原逐点 5.3～6.4KB），持久化这类编辑写整字段。实测附近 20 人都按配额满速编辑时，每个观察者稳态 r=16m 档 47.9～49.4KB/s、r=5m 档 53.1～54.1KB/s（超 50KB/s 预算 6～8%，降到 270 点 / 秒或按块另计开销的选择交维护者）。按区域限流的兜底不做，记为 P5。存储与协议格式不变。
- 变更（game-demo + C# 客户端）：**地形块的材质改为 `[]uint16` 列表按下标增量**（D11 复议，方案 §16、实测）。维护者 2026-11-08 定客户端下行预算低于 50KB/s，材质整字段（每次 4.1KB）超预算。`TerrainChunkDao.Materials` 从 `[]byte` 改为 `[]uint16`（store 键 4 不变，`schema=2`），同步与持久化按下标增量，单块改动超过 1000 个材质时整字段（与高度守卫一样，两个字段各自计数）；`gameplay/terrain` 与原始地形包仍是每点 1 字节，换算在 `terrain_chunk` 组件边界，记录里材质 > 255 按损坏处理（不装入、拒绝编辑）。`SurfaceComponent.Data` / `Overlay` 与 `terrain_chunk.OverlayOf` 多了 error 返回值。生成的 `dao_sync.proto` 里 `SyncTerrainChunkDaoMaterialsField` 变为 `repeated uint32` + `delta` / `updates` / `length`。C#：`TerrainView.SetOverlay` 的 DAO 重载改为高度、材质都收 `IReadOnlyList<uint>`（材质 > 255 抛 `TerrainInvalidChunkException`），原 `(IReadOnlyList<uint>, ReadOnlySpan<byte>)` 重载删除。实测（真实 TCP，一个观察者）：改材质 r=5m 单块线上 0.73～0.82KB（原 4.26KB）；热点 20 人各 1 次/秒 r=5m，材质 0 / 50% / 100% 为 19.2 / 25.1 / 30.6 KB/s（原 19 / 76 / 133），跑图不变；玩家最大半径 r=16m 的热点 112.5 / 227.5 KB/s 超预算（可选措施待定）；持久整文档约 80KB（原约 44KB）；`Map.Brush` r=5m P50 约 +6µs。**升级须清空 `terrain_chunks`**：schema 1 的记录以 `ErrSchemaMismatch` 拒绝（未上线，不迁移）；新生成的 game-demo 才有这些变化，已生成的工程不受影响；C# 客户端要用新生成的 `dao_sync.proto` / `dao_sync_apply.cs`。
- 新增（sync/entitysync + game-demo）：**按命名空间单独计会话持有上限与快照预算**（维护者 2026-11-08 决定 D15：“地形的对象上限与快照预算不影响玩家和怪”；[ENTITY_SYNC“按命名空间分开计”](docs/framework/ENTITY_SYNC.md#按命名空间分开计namespaces)、方案 §15、基准对照）。`ManagerConfig.Namespaces map[string]NamespaceLimits{MaxObjects, SnapshotBudget}` 按 subject 的 `Namespace` 分类：每一类各自计一个会话可持有的对象数（没列出的那一类仍是 `Limits.MaxObjects`，不被放宽），各自一路快照预算（互不占额度，轮转、字节软上限与窗口在每一路内照旧）；任一类超出上限与既有契约相同——关闭整个会话（`object_limit`，错误点名命名空间），不截断。每帧对象数仍按 `Limits.MaxObjects` 切分，会话引用表上限是各类之和（≤ 65535），客户端帧解码上限不用改。不配置时逐字节不变，既有用例不改断言；Flush / 快照相关基准无显著变化（sec/op、allocs/op），B/op 稳定 tick +0.1%～0.4%。game-demo 开地形的场景改为：玩家 / 怪 / 场景沿用 100、不限快照，`terrain` 命名空间上限 64、每会话每 Flush 至多 4 个全量（取代 P2 的 Manager 级 `MaxObjects` 164 与 Manager 级 `SnapshotBudget`，后者让玩家 / 怪也被限流、上限也被放宽）；玩家 / 怪的帧与不开地形时逐字节相同。**行为变化**（只影响开地形的 game-demo）：玩家 / 怪进入视野不再按每会话每 Flush 4 个排队；玩家 / 怪超过 100、地形块超过 64 都关闭会话并断开。上面 P2 一条里“会话对象上限 164、每会话每 Flush 至多 4 个全量（对玩家、怪也生效）”“客户端须能解 164 个对象的帧”以本条为准。新生成的 game-demo 场景配置随之改变；已生成的工程不受影响。
- 新增（gameplay/terrain + game-demo）：**可编辑地形 P2 服务端（单格）**（方案 §14、[demo README](demo/README.md)、实测）。`gameplay/terrain` 新增纯整数笔刷 `Brush`（抬高 / 降低 / 整平 / 改材质，常数 / 线性 / 平滑衰减，夹在 `[Bedrock, Ceiling]`，按块输出改了值的点）与客户端金样 `client/spec/terrain-brush.json`；已有公开语义不变。game-demo（缺省关闭，配 `scene.terrain.pack` 才有）：玩家协议 `TerrainEdit`（msgid 10038，业务码 100052～100058）→ `terrainmap.Map.Brush`：半径 ≤ 16m、≤ 4 块、强度 ≤ 5m、每玩家每秒 2 次、领地 / 建筑占位钩子，拒绝时零写入；（玩家, 请求 ID）派生的编辑 ID 与改动同一事务记进每块 `Applied`，重复 / 乱序 / 重启后重放都只生效一次；覆盖到的块（至多 4 块）一笔 Nest strict 事务（handler `TerrainBrush`），提交后才装视图；单块改动超过 1000 个高度整字段写。`TerrainChunk` 改为同步实体（命名空间 `terrain`，`Applied` 不下发），场景另有地形 Interest（视野 200m、`MaxVisible` 64，只登记改过的块），开地形时会话对象上限 164、每会话每 Flush 至多 4 个全量（对玩家、怪也生效）；启动时本格改过的块装成实体登记。**行为变化**：原始地形换版（`BaseRevision` 变了）后，本格基于旧版本的块记录在启动时经一笔正式事务重置为空（Version 0）、改用新原始块（维护者 2026-11-08 决定丢弃旧编辑；失败时不装入、拒绝编辑；邻格的不动），P1 的“不装入、待决定”作废。实测（真实 TCP）：r=5m 单块增量 0.72KB、改材质 4.26KB；热点一个观察者 19 / 76 / 133 KB/s（材质 0 / 50% / 100%），跑图 6m/s 全改过 8KB/s。新生成的 game-demo 多一个协议、端点、错误码文件与地形同步；已生成的工程不受影响。客户端须能解 164 个对象的帧。
- 新增（C# 客户端）：**可编辑地形 P2 的 C# 客户端部分**（方案 §13、[客户端手册“地形”](client/README.md#地形可编辑地形客户端)）。`Roost.Client.Terrain`（随 `Roost.Client.dll`，`netstandard2.1`）：从字节或可随机读的 Stream 打开原始地形包（包头 + 索引整体 SHA-256、每块 SHA-256、raw DEFLATE 解码，坏包 / 坏块分类抛错）；`TerrainView` 装原始块与 `TerrainChunk` 覆盖块（版本单调、`BaseRevision` 不一致拒绝，规则同 Go `View.SetOverlay`），`Height` / `Material` / `IsWater` / `Probe` 与 Go 整数定点算法逐位一致，另有不抛异常的 `TryProbe`；mesh 钩子 `ChunkChanged`（带需要重建的块）与 65 × 65 顶点高度网格（共享边取右 / 上邻块，规则同查询）。新测试项目 `client/dotnet/Roost.Client.Terrain.Tests` 挂进 `scripts/test-client-dotnet.sh`：金样 246 个位置与 6 块校验和全部一致，Go 生成 DAO 写出的全量 / 按下标高度增量 / 材质整字段 / 高度整字段经 C# 生成 Apply 后与 Go `View` 的 520 次查询逐点一致（夹具由 `Fixtures/regen.sh` 用正式生成器生成，完整模式核对漂移）。未在 Unity Editor / IL2CPP / 移动设备上运行，未经过真实 entitysync 链路。
- 新增（game-demo）：**可编辑地形 P1 的实体接入，验收“改块重启后一致”**（方案 §12、[demo README](demo/README.md)）。缺省关闭：配 `scene.terrain.pack`（地形包路径，`cmd/terrainpack` 写 demo 用的小地图）才有地形，其余功能不变。被改过的 64m 块是持久实体 `TerrainChunk`（kind 11，World 档；DAO `BaseRevision` / `Version` / `Heights []uint16` / `Materials []byte` / `Applied []uint64`，store 键 `1`～`5`，`Applied` 只持久不同步；实体唯一号 = `ChunkKey.ID() + 1`，只经 `GetOrCreate` 建）。game `Init` 里按本进程的格（不分区：整张图；分区：本格写、本格外扩 `ghost_band` 只读装入）装块：用 DataEngine `Store.Load` 按 `_id ∈ 候选块` 分批读记录、`SetOverlay`，其余从包 `LoadBase`；记录基于另一版原始地形的块不装入、计数、报错日志、不动记录（换版后旧编辑怎么处理待维护者决定）。内部写入口 `terrainmap.Map.Edit`：一块一笔 strict 事务（handler `TerrainEdit`），提交后（`nest.AfterCommit`）才进地形视图。开地形的分区场景要求 `cell_size` 是 6400 的整数倍（加载配置时检查；demo 缺省 3000 不受影响，只是不能同时开地形）。回归：生成工程 `internal/service/<game>/terrain_test.go`（改块 / 回滚 / 重启后 179,574 个点与版本逐点一致 / 换版不装入 / 按格的范围），真实 Mongo 的 `TestTerrainRestartRealMongo`（`ROOST_TERRAIN_IT_MONGO_URI`，已挂入 `scripts/test-demo-generated.sh`）。新生成的 game-demo 多一个实体、组件、handler 与 DAO 集合 `terrain_chunks`；已生成的工程不受影响。
- 新增（gameplay/terrain）：**可编辑地形 P1 的框架部分**（方案 §11、[包说明](gameplay/terrain/README.md)）。64m 块 / 1m 采样 / 10cm 高度的块坐标（世界单位厘米，与 cellworld 一致）；原始地形包格式版本 1（包头与索引整体 SHA-256、每块 SHA-256、平面预测差分 + raw DEFLATE），`WritePack` / `WritePackFile`、RAW16 + RAW8 导入、确定性程序化生成器，`OpenPack` 只读索引、`ReadChunk` 按需并发读块、坏块返回 `ErrCorruptChunk`；`View` 装原始块与覆盖块（无锁查询，写入口串行），`Height`（双线性整数定点）/ `Material` / `IsWater` / `Probe`，邻块未装返回 `ErrNotLoaded`。客户端金样 `client/spec/terrain-golden.pack` + `terrain-queries.json`。1w × 1w 实测：包 66.8 MiB、打开约 0.5ms、单块加载 P50 约 39µs / P99 约 163µs、装满一个格（2304 块）8 路并行约 29ms、约 27MB（证据）。方案里 `cell_size` 3072 / `ghost_band` 500 是按米写的，已更正为厘米值 307200 / 50000。`TerrainChunk` 实体、持久化与重启一致未做。

## [v1.42.2] - 2026-11-07

- 测试（Lockstep）：**深缓冲链路子例的中转接收缓冲改为与直连慢客户端一致的 256 KiB，失败时打出 Gate 关连接计数与链路进度**。原 16 KiB 在 Linux 回环（MSS 约 64 KiB）上让这一跳进入持续定时器节流，链路从“慢”变成“停” 10 秒以上，Gate 写超时断开，偶发 `closed=true`。本机实验：均匀限速到 128 KiB/s 通过，整段停读 12 秒才失败。生产代码不变；Linux 未复跑。
- 修复（game-demo 联盟）：**联盟迁出时在迁移检查之后跑的宣战扫描会把它重新记成“已接手”，迁回后待确认的宣战被永久跳过**（RV-20261107-03，P2，上一条 RV-20261107-01 修复的遗漏）。扫描的“已接手”改为按所有权任期（`MarkerEpoch` / `RouteEpoch`）记，每次迁移都是新任期、一定重读；扫描先取任期再读标记，迁移夹在中间只会多读一次。每次扫描对每个拥有的联盟多一次 `GetRemoteOwnership`（稳定独占持有时答本地缓存）。回归 `TestWarScanDuringATransferOutDoesNotSkipTheReturn`。
- 修复（Saga）：**单写者下协调器偶发误判“被别的写者隔离”、整进程 fail-stop**。nats-server 在 apply 时先回 PubAck、后清“这个期望序号过滤正在处理”的标记，协调器收到上一轮 ack 立刻发下一轮可能收到 10164（这次没有写入）；旧实现读过滤最后一条发现不是这一块的就判 `ErrPartitionFenced`。现在最后一条序号仍等于期望序号时原样重发（计 `Stats.FenceBusy`），已前进且不是自己的才判隔离。v1.42.1 发版前 Saga 整轮压测 `mongo-forward` c128 一档因此失败；真实集群探针单写者 80 万次发布出现 2 次。回归 `TestPartitionPublishRetriesAFenceCheckRejectedWithoutAnotherWriter`、[SAGA 发布结果](docs/framework/SAGA.md)。

## [v1.42.1] - 2026-11-07

- 验证：发版前在 main `4b6e5212` 上跑了全仓 build / vet / test 与相关包 `-race`，私有 Mongo / NATS / Redis 下的 DataEngine、Remote（含 outbox 演练）集成、game-demo / Remote 生成工程、联盟真实进程端到端 7 条、无缝大世界多进程演练、13 类玩法、Sync 双模式、C# / C++ 客户端。压测：Nest 重档 15 分钟（嵌入 TCP + 场景 Sync，业务 / 心跳 9999.9 / 99998.9 每秒，服务端 P99 1.45 / 0.70ms，门槛全过）、Remote 80 TPS × 15 分钟（72000 笔、0 错误、全量核验通过，P99 198ms）、联盟短测（Info 3.9～5.4 万次/s，起服扫 1 万联盟 317ms）均与基线同量级或更好；Saga 整轮 15 档中 `mongo-forward` c128 一档偶发 fenced fail-stop（与本版改动无关，单独重跑 5 轮通过），尚未确认根因。
- 修复（Nest）：**创建失败的事务不再发布构建里 Emit 的 best_effort effect**（RV-20261106-01）。best_effort effect 存在独立的 `tx.bestEffort`，失败创建守卫的标记 `createdBuildMark` 只记录、比对 reliable 的 `tx.effects`；实体构建（builder / 组件 Init / OnInitFinish）里 Emit 了 best_effort 后失败、业务吞掉创建错误时，事务照常提交并发布一个不存在实体的“创建”事件。现在标记同时记录并比对 `tx.bestEffort` 长度，同 reliable 一样记 `ErrFailedCreateLeftEffects`、整条回滚、不发布。回归 `TestAFailedCreateDoesNotPublishItsEffects`（三个失败阶段 × strict / async / pipelined × reliable / best_effort，另有构建成功的对照；修前 9 个 best_effort 组合红：`request err=<nil> published=[{… Topic:failed_create.created … Delivery:best_effort}] records=1 entityVisible=false`）。
- 修复（wiring/dataengine）：**best_effort 消费者 `Workers` 为 1 时 Stop / Drain 不再在 handler 返回前关闭 `Closed`，Stop 之后到达的消息不再调 handler**（RV-20261107-02）。`Workers ≤ 1` 的回调在 nats.go 投递 goroutine 上就地处理、不记入在途，`Stop` / `Drain` 的等待立即返回；`Stop` 也没有关接纳，退订前已缓冲的消息仍以已取消的 ctx 调 handler（`Workers > 1` 时在 select 上随机进入）。现在每个回调在接纳锁下检查已停并记入在途，`Stop` 先关接纳再退订、取消、等在途，`Drain` 排空之后关接纳再等，`Closed` 只在全部已接纳回调返回后关闭。回归 `TestBestEffortSubscriptionClosesAfterAcceptedHandlers`（Stop / Drain × Workers 1 / 2；修前 `stop/workers_1`、`drain/workers_1` 红 `Closed signaled while an accepted handler was still running`，`stop/workers_2` 红 `handler ran 5 time(s) for messages delivered after Stop`）。
- 修复（cellworld，原型）：**迟到的旧 Leave 删掉同 ID 重新入场的新角色**（RV-20261106-03，P2）。`leaveReq` 只带角色 ID、`onLeave` 只检查 RoleReal，传输允许的重复 / 迟到让上一次入场的 Leave 结束了新的一次入场。现在 Base 每次 `Enter` 编一个入场序号 `BaseState.Entry`（Enter 时的系统时间，同进程内单调；不持久），Enter、Leave 与交接 Offer 都带它，SceneActor 存在 `ActorState.Entry`，Real 只接受 Entry 相同的 Leave（不同的计 `StaleDrops`）；目标格已有 Real 时幂等的 Enter 只把序号往大改。**线上格式 `WireVersion` 5 → 6**：未上线，不兼容旧进程，升级须先停旧进程。game-demo：SceneActorDao / MonsterDao / PlayerDao 新增不持久字段 `CellEntry`（store `cell_entry`），`game/partition` 的映射同步。回归 `TestLateLeaveDoesNotRemoveReenteredActor`（修前 `old Leave deleted the re-entered actor (old epoch 1, new epoch 2): present=false`）、`TestLateLeaveAfterHandoffKeepsTheNewEntry`（修前 `old Leave deleted the actor handed over to B: present=false`；去掉 Offer 带的 Entry 时当前 Leave 删不掉交接后的 Real）。
- 修复（cellworld，原型）：**`BaseState` 的 MsgPack 编码丢 X 与 VX**（RV-20261106-04，P3）。`X, Y` 共用标签 `x`、`VX, VY` 共用 `v`；现在分别是 `x` / `y` / `vx` / `vy`。直接用 MsgPack 保存旧格式 `BaseState` 的数据不迁移（未上线）。回归 `TestStateMsgpackRoundTrip`（`BaseState`、`ActorState` 逐字段往返；修前 `X:0`、`VX:0`，编码器报 `already has field=x` / `field=v`）。
- 测试（cellworld）：**`TestWorldJitterAtBoundary` 停下后等交接真正收尾再断言**（RV-20261106-02）。原来固定 sleep 3 拍，最后一次交接的旧格还在等 OfferReply / 隐式确认、区域表还没收到角色报告时就检查，完整包高负载下偶发 `frozen in (1,0)`。现在有期限地等（Base 的 owner 格上恰好一个同 epoch 的 Real、别处没有 Real / Frozen、最近 witness 来自 owner，5s，超时打印各格记录、交接计数与出站队列），并另加断言“没有交接靠放弃收尾”；连续性、owner、epoch、单 Real 断言不变。新增 `TestWorldJitterAtBoundarySlowHandoffConclusion`：最后一次交接的 OfferReply 与带玩家的 Ghost 晚 1s 到旧格，旧等待下三轮都复现与审查相同的失败（owner sid=101 epoch=13、`(1,0)` frozen）。
- 修复（game-demo 联盟）：**迁移检查之后、fence 之前提交的跨实例宣战随联盟迁走后没人补问**（RV-20261107-01、方案 §2.5B“宣战”）。`TransferOwnership` 读到 `WarAcks` 为空之后、`TransferRemoteOwnership` fence 旧 owner 之前，`DeclareWar` 仍能提交宣战与持久标记；迁移完成后旧 owner 的补发看到联盟已不归自己就退出，新 owner 的 `ScanWars` 只在起服跑，这条标记一直没人问，敌方不记这场战争。改为“谁拥有联盟，谁的扫描接手标记”：`ScanWars` 起服跑完之后每 `warScanInterval`（1 分钟）再跑一次，只读本进程还没接手的联盟（运行中迁入的、新建的；`TransferOwnership` 迁走前把联盟从“已接手”里去掉，迁回时重读），不依赖迁移检查与 fence 之间的先后；`Pending` 保留，只是让原 owner 先问完的顺序安排。代价：每分钟一次所有权列表查询（每 1 000 个联盟一页），加每个未接手联盟一次读；`alliance: war scan done` 只在本次扫描读了联盟时记。同时修掉扫描遇到空认领（建盟被拒留下的、权威里没有聚合）时读标记答“不存在”，使整次扫描失败、按退避一直重试、排在它后面的联盟扫不到（真实进程复现：`TestAllianceE2ERejectedFoundingAfterRestart` 重启后每次重试都失败在 `entity_not_found … entity aggregate not found`）：确定的拒绝当作没有标记。修前：新回归 `TestWarDeclaredDuringTransferIsAskedByTheNewOwner` 红在 `declared between the check and the fence: enemy's wars [2], waits [{war-between 1}]`，`TestWarScanPassesAnEmptyClaim` 红在 `war scan with an empty claim among the alliances: … entity_not_found`，e2e 新增检查红在 `the war scan after the restart goes through: not within 30s`。

## [v1.42.0] - 2026-11-06

- 变更（Remote）：**`Manager.GetRemoteOwnership` 在本进程稳定独占持有实体时答缓存的租约，不再每次读权威**（维护者 2026-11-06 选 A；契约见 [REMOTE_ENTITY“独占写准入”](docs/framework/REMOTE_ENTITY.md#独占写准入)“所有权查询”）。判据与独占写准入相同（`heldExclusively`：持久权威下缓存是本 sid 独占、托管实例就是在这份租约下对齐过的那份），另要求不阻塞地取到所有权读锁（认领 / 转移 / 进出共享不在途）、实例状态可写（`LocalOwned` 或对齐后未写过的 `Unknown`）；别的 sid、共享模式、只认领未对齐、实例未托管或已淘汰、`Draining` / `Fenced` / `Recovering` / `Quarantined`、非持久权威照旧读一次 `_remote_entity_meta`。不为查询新建 wrapper、不加载实例。**行为变化**：修改前它的契约是“每次读权威”；现在单 owner 前提（App 单实例与 fail-stop）被打破、还没有写发现时，原 owner 进程答的是本 sid——不会写坏数据，之后的写在投影元数据 CAS 上被拒、实例隔离卸载，此后查询回到读权威，业务按改投（game-demo `moved`、`RPCWriteAnswer`）收敛。受益的调用方：game-demo 联盟服务 `claimable` / `owned` / `moved`、`alliance.transfer` 的前置核对、owner 进程上的路由查找回退；`ServeRoutedRequest` 与只读进程的 `MongoOwnershipReader` 不变。同实例 16 并发 Leave / 已有玩家 Join 每次 Mongo 命令 13 → 12（见[基准页“所有权查询答缓存”](docs/performance/benchmarks/alliance-warscan-20261106/README.md)）Remote 第（5）条收掉。API 签名、存储格式与协议不变。回归 `TestExclusiveOwnerAnswersOwnershipQueriesFromItsCache`（修前 5 次查询 5 次 `FindOne`）、`TestOwnershipQueryReadsTheAuthorityUnlessHeldExclusively`、`TestOwnershipQueryFollowsTheAuthorityOnceABrokenPremiseIsCaught`。
- 变更（Remote）：**首写认领直接带回权威状态，认领之后不再读一次权威对齐，认领前也不再先读**（维护者 2026-11-06；契约见 [REMOTE_ENTITY“独占写准入”](docs/framework/REMOTE_ENTITY.md#独占写准入)“对齐时刻”第 2 条）。下一条“独占不取写许可”之后，新实体第一次写在 `_remote_entity_meta` 上是“读（没有记录）→ 读 → 插入 → 对齐读”；现在 `WriteAuthority.ClaimAuthorityState` 直接插入第一代记录（版本 0），插入成功就把它作为对齐状态，撞上已有记录（并发认领、记录早已存在）或结果未知才读回一次：owner 是别人照旧按 fence 拒绝 / 改投，是本 sid 且版本比本地实例新时照旧先卸载重载再执行。`MongoCommitter.ClaimOwnership` 改为调用它（也不再先读）。同实例 16 并发新玩家 `Join` 每次 Mongo 命令 19.0 → 17.0、元数据点读 5 → 3；Leave / 已有玩家 Join 不变（13.0），128 并发吞吐差别在负载噪声里，见[基准页“认领带回版本”](docs/performance/benchmarks/alliance-warscan-20261106/README.md)。同一页把 Leave / 已有玩家 Join 每次剩下的那条元数据点读定位到 game-demo 联盟服务 `claimable` / `owned` 的 `GetRemoteOwnership`，按维护者决定由上一条去掉。API：`remoteentity.WriteAuthority` 新增 `ClaimAuthorityState`，自定义实现须补上。存储格式与协议不变。回归 `TestExclusiveFirstWriteClaimNeedsNoAlignmentRead`（修前认领后多一次 `FindOne`）、`TestExclusiveClaimOfAnExistingNewerRecordReloadsBeforeWriting`。
- **行为变化**（Remote）：**独占实体稳定持有期间读写都不再取写许可，只在加载、取得归属、从共享退回独占时向权威对齐一次**（维护者 2026-11-06；契约见 [REMOTE_ENTITY“独占写准入”](docs/framework/REMOTE_ENTITY.md#独占写准入)，收掉）。前提：一个实体同一时刻只有一个 owner，由 App 单实例与 fail-stop 保证，不考虑旧进程与新进程同时以 owner 身份写。修改前独占实体每次写准入（Nest 每个以它为声明目标的请求，handler 不写也一样）都 `GrantWrite`——`_remote_entity_meta` 上一次多数派 `findAndModify`，并按 `marker_cache_ttl` 重读所有权记录。现在：所有权缓存是本 sid 独占、托管实例已在当前租约下对齐时不做任何 Mongo 读写；冷加载 / 淘汰后再访问、首写认领 / 转入 / 同 sid 重启接管 / 起服预加载与路由前置检查、退出共享之后的第一次准入读一次 `_remote_entity_meta`（只读）对齐版本，落后或 `Fenced` 的实例照旧卸载重载。handler 不改持久字段的请求不产生任何 Mongo 命令（仍占一个 `max_concurrent_writes` 名额、过实体写门，时长是 handler 本身；没有新增只读声明，理由见契约）。兜底：投影元数据 CAS 对独占提交只校验 `_ver == BaseVersion`、`_owner_epoch`、`_owner_route`，去掉 `_grant_fence` / `_grant_token`；前提被打破（例如同 sid 两个进程重叠）时后到的那笔被拒、权威不被覆盖——memory 写明确拒绝并隔离、卸载、下一次访问重新对齐，WAL 写使投影器 fatal、进程 fail-stop（与修改前许可被取代时相同）。共享模式不变（分布式锁、每次 `GrantWrite`、fence / token 校验）。确认（outbox / 回执）另要求实例正由这笔事务持有写门才推进它的版本（独占写不再带每次递增的 fence）。API：`remoteentity.WriteAuthority` 新增 `ReadAuthorityState`，`GrantWrite` 去掉 owner 参数、只接受共享实体。新指标 `remote_entity.exclusive_admission_total{path=held|aligned}`、`remote_entity.commit_conflict_total`（同时记 ERROR）。存储格式与协议不变，无需清库；自定义 `WriteAuthority` 实现须按新接口改。同机前后对照（1 万联盟起服宣战补发扫描 18 s → 1 s 以内，Info 16 并发吞吐约 30 倍、每次 1 条 `findAndModify` → 0 条命令）见 [基准页“独占不取写许可”](docs/performance/benchmarks/alliance-warscan-20261106/README.md)。

## [v1.41.0] - 2026-11-06

- **行为变化**（客户端运行库）：**C# 与 C++ 运行库的鉴权首包带连接代号**（维护者 2026-11-06，收掉）。修前 C# / C++ / Unity 发票据原文：客户端放弃 Gate A 上的握手、立即转连 Gate B，A 上的旧 Bind 迟到完成时 Game 让它胜出，B 上已在服务的新连接被断开。现在 C# `TcpSession.ConnectAsync` 每次连接取 `AuthPayload.NextConnectionGeneration()`，C++ `roost_connect` 每次连接取进程内新代号，首包写成信封 `0x00 'G' <8 字节大端代号> <票据>`，生成规则与 Go 相同：`max(上一个 + 1, 当前 UTC Unix 纳秒)`，进程内所有连接共用。`Connection` / `GameClient` 的首次连接与自动重连、Unity 的 native（`NativeGameClient` / `NativeReconnect`）与托管（`RoostConnection` / `RoostClientDriver`）两条路线、经 C ABI 的 Unreal 都经这两个入口，调用方 API 不变，没有新配置项。C ABI 版本仍是 2，托管绑定不变。新增公开 `Roost.Client.AuthPayload`（`Encode` / `Decode` / `NextConnectionGeneration`）。跨语言金样 `client/spec/packets.json` 新增 `auth_generation`（代号最高位为 1），Go / C# / C++ 逐字节核对。回归：C# 真实进程的 `TestAcrossGatesTheCSharpClientThatAbandonsAHandshakeKeepsItsNewerConnection`（`infra/network/gateway`，同进程两个 Gate + 一个 Game，进程内 NATS 替身，屏障控制先后；修前红：`the newer binding on gate B was retired by the abandoned handshake's Bind on gate A that finished after it`、`new-closed IOException: Session closed.`），由 `scripts/test-client-dotnet.sh` 构建 C# 后运行，pretag 的金样档也跑；C# 重连代号递增（修前红：`reconnect carries a larger connection generation: first 0, reconnect 0`）；C++ `native_client` 金样与两次连接代号递增，以及 Unity 托管绑定 `tests/managed` 经 `game.py` 的重连（修前红：服务端断言首包是票据原文 `ticket`）。**兼容性**：客户端线格式（RS v2）不变，服务端 2026-11-05 起已剥信封，新客户端连新服务端无需配置。混用时，同一会话的两次握手只要有一次没带代号（旧 DLL / 旧 native 插件 / 自建客户端），仍按后完成者胜出（同修前）。自建接入服务若直接把首包载荷当票据，需要先拆信封（Go `wire.DecodeAuth`，C# `AuthPayload.Decode`）。C# 票据上限由 8192 字节改为 8182：服务端缺省首包上限 8 KiB，其中 10 字节是信封。以 `0x00` 开头的票据在连接前抛 `ArgumentException`；C++ 对这种票据仍原样发出，由服务端拒绝。Unity 需重新执行 `scripts/client/build-unity.py` 打包才生效（该脚本的 native 源码指纹现在也计入 `client/cpp/src/*.hpp`）。边界：C++ 没有跨 Gate 端到端；Unity Editor / Player 与 Unreal 未实跑。见 [client/README](client/README.md#鉴权首包的连接代号)、[GATEWAY §3](docs/framework/GATEWAY.md#3-绑定与请求结果)。
- 变更（game-demo 联盟）：**起服宣战补发扫描（`ScanWars`）每页 8 个联盟并发读，扫完记一行 `alliance: war scan done`**（维护者 2026-11-06 要求测量，[基准页](docs/performance/benchmarks/alliance-warscan-20261106/README.md)）。扫描本来就在后台、不挡起服；但每读一个联盟都是一次 Remote 写准入、取一次写许可（一次 Mongo `findAndModify`），逐个读时 1 万个联盟约 2 分 50 s 才扫完（本机高负载），改后 26.5 s，5 万 2 分 4 s。只读 handler 也取写许可这一点留在等维护者决定。新增短测 `TestAllianceE2EWarScanStartup`（`ALLIANCE_E2E_PERF=1`）。
- 新增（game-demo 联盟）：**机器人场景 `guild_offline_join` 与运维命令 `gm.player.join_guild`**（维护者 2026-11-06，方案 §2.5B 决定 D 的机器人验收）。`gm.player.join_guild {player_id, guild_id, request_id}` 按玩家代发 alliance `Join`，本进程仍有该玩家会话时不入会、答 `joined=false` 与会话数；`cmd/loadtest` 新增 `login_as` / `disconnect` / `join_guild_offline` / `my_guild` 与 `-game-ops`、`-admin-token`（缺省 `127.0.0.1:9100`、`dev-gm-token`）；生成的 `make dev-smoke` 在原场景之后再跑一轮该场景（需要能连 game 的 ops）。真实进程用例 `TestAllianceE2ERobotOfflineJoin` 进 `scripts/test-alliance-e2e.sh` 的默认集。
- 修复（Remote / Entity）：**单实例 128 / 256 并发写偶发“全体同时约 3 s 超时”的两处发布侧原因**（[基准页](docs/performance/benchmarks/alliance-join-1000-20261105/README.md)）。① Remote outbox 后台发布循环一次发一页、等整页结束，一笔慢发布挡住之后全部提交；现在页里只剩慢项、100 ms 内没有任何一项结束时，在途发布转到后台继续（仍占 `outbox_publish_workers` 额度、停机等它们、失败照常置 Indeterminate 并退避重试），下一页跳过在途事务，同实体后继等它结束，发布顺序不变；显式 `RecoverOutbox`（启动恢复）仍等本次派发的全部结束。② `RemoteSnapshotCache` 的 publish 分片只取实体 ID 低 6 位（同一 kind 全部相同），同一 kind 的快照发布挤在一把锁上按 L2 往返串行；新增 `entity.EntityIDStripe`，publish 分片与快照客户端的兴趣条带锁改按整个 ID 打散。新指标 `remote_entity.outbox.detached_total`。无配置、无存储格式变化。剩下的全体超时来自 I/O 停顿（Mongo 多数派写关注、WAL fsync、投影器 checkpoint 落盘），未处理。 转到后台、仍在途的发布不再在之后每次扫描时重复计入 `remote_entity.outbox.takeover_total`（发版前真实进程演练发现，回归 `TestOutboxTakeoverIsCountedOnceWhileThePublicationIsInFlight`，修前 3 次扫描计 4）。
- 修复（Remote）：**跨实例写偶发 3 s 超时、同一实体随后约 30 s 的写全部超时**（维护者 2026-11-06 选 A）。每个进程的 outbox 协调者都会代发共享 outbox 里别的进程的 Applied 提交，代发后写者进程的 tracker 停在 Applied：strict 写等到请求期限超时，延迟收尾持写门到 `finalize_projection_timeout`。现在 `_remote_entity_transactions` 记录写者 sid（`writer_sid`，`entity.RemoteCommitStatus` 新增 `WriterSID` / `CreatedAt`），扫描只立即发布本进程写的提交；别的进程写的提交写入后超过 `remote_entity.outbox_takeover_grace`（新配置，零值与下限取 `finalize_projection_timeout`，更小的值 Init 报错）仍未发布才代发，同一实体上已有要发布的后继时立即代发；留存提交到期时协调者自行再扫。同 sid 重启的进程把旧进程留下的提交当作自己的立即发布。**行为变化**：写者崩溃留下的提交晚一个宽限期（缺省 30 s）才由别的进程发布。没有 `writer_sid` 的旧记录与不填写者的自定义 outbox 按写者未知立即发布（与修复前相同），无需清库。新指标 `remote_entity.outbox.takeover_total{reason}`、`remote_entity.finalize_projection_timeout_total`。两实例 64 并发跨实例 `Join` 3 轮 18～41 → 155～168 次/秒、失败与写门超时降到 0（[基准页](docs/performance/benchmarks/alliance-join-1000-20261105/README.md)），契约见 [REMOTE_ENTITY“outbox 发布归属”](docs/framework/REMOTE_ENTITY.md#outbox-发布归属)。
- 测试与文档（Remote）：**outbox 发布归属的真实进程演练与时钟同步要求**（维护者 2026-11-06原“③ 写者活着但超过宽限期被代发”“② 依赖时钟同步”两项未验证）。新增 `-tags integration` 用例 `TestRealOutbox*`（`ROOST_OUTBOX_DRILL=1` 才运行，约 2 分钟，已加入 `scripts/test-remote-matrix.sh`）：两个真实进程，写者到 NATS 的发布确认经 toxiproxy 变慢、时钟偏差经发布归属的时钟观察缝注入。结果与文档上界相符，没有行为变化：写者发布慢过宽限期时别的进程只代发一次，被抢先的 strict 写在期限内答“结果未知”，写门在代发后一次 strict 等待剩余（或一次收尾重试间隔）内释放；时钟偏差只改变实际宽限期（`宽限期 − Δ`），代发方快到接近宽限期时活着的写者退化为修复前的写门持有，任何偏差下都不重复提交、tracker 不卡住。部署要求各进程 NTP 校时、偏差 1 s 以内，见 [REMOTE_ENTITY“outbox 发布归属”](docs/framework/REMOTE_ENTITY.md#outbox-发布归属)。
- 新增（Nest / DataEngine）：**effect 的持久性 `reliable` / `best_effort` 与消费顺序 `entity` / `none`**（维护者 2026-11-05 方案一，契约见 [impl/03 effect 持久性](docs/framework/impl/03-dataengine.md)）。`nest.Effect.Delivery` 缺省 `EffectReliable`，行为逐字不变（WAL 记录 → outbox → 效果流 → 消费方 inbox，至少一次）；`EffectBestEffort` 不进 WAL 记录、没有 outbox / inbox，这次写到达持久点（strict fsync；带 Remote 写的是 Remote 持久结论，与答复同一时刻；pipelined 是票据持久）之后经 core NATS 发一次（`<subject_prefix>_best_effort.<topic>`），回滚 / 被拒 / 结果未知不发，至多一次（持久后发出前崩溃、发送队列满、断连、消费方出错都会丢）。**行为变化**：Emit 了 best_effort effect 的 `durability=async` 事务升为 strict；提交器不能发送 best_effort 时这次提交被拒（`nest.ErrBestEffortPublisherRequired`）。新配置 `dataengine.effects.best_effort_queue`（缺省 8192）、指标 `dataengine.effects.best_effort_total{result}`；`EffectConsumer.Delivery` / `Order`（`none` = 不按 Key 排队，只受 Workers 上限）。`roost add effect -delivery -order`，effect 文件多一个 `Delivery<Topic>` 常量（已有 effect 文件再加消费者时要求它存在）。
- 新增（Remote / 生成器）：**`//roost:entity remote=managed snapshots=none`——没有读方的 Remote 托管 kind 不写、不发布快照**（提交只写 DAO 文档；无 `_remote_entity_snapshots` 文档、L2 条目与广播）。指向它的 `//roost:mirror` 生成期被拒，运行期读它的 Mirror / RemoteViewRef 报 `entity.ErrRemoteSnapshotsDisabled`；owner 冷加载、接管、迁移、缩容不读快照，不受影响。
- **行为变化**（game-demo 联盟）：**alliance 服务不再有用于收尾的可靠 effect；守卫是名单的缓存，跨实例收尾丢了由下一个请求自愈**（维护者 2026-11-05，方案 §2.5A）。同实例 Join / Found / Leave 不再产生可靠 effect；跨实例两步成功后直接 `ResolveGuard` / `ClearGuard`；碰到守卫被占的 Join / Found / ReserveGuard / ClaimReward 先向持有它的联盟 `Settle`（RPC 多一个 `decide` 参数：成员关系或已过期限的预约才定论，期限内只问不写）再用条件守卫事务落下结论。`alliance.member_changed`（成员通知）与 `alliance.reservation_due`（预约期限）改为 best_effort，durable 改名 `alliance-member-notice` / `alliance-reservation-heal`，**旧 JetStream durable `alliance-member-changed` / `alliance-reservation-due` 不再使用（未部署，不做迁移；升级先停旧进程，旧 durable 可删）**。`alliance.war_declared` 仍是可靠 effect。`AllianceMember` 声明 `snapshots=none`，删除 `AllianceMemberMirror`；game 侧“在哪个公会”改为 Player 自己的 `PlayerDao.GuildID`（**由 nopersist 改为持久**，自己的写成功后、在线通知、登录时对照 `AllianceMirror` 名单维护），新增 `PlayerGuild` 读 handler。离线时被批准入会的显示缺口（同日晚已由登录查询补上，见下一条）。Mongo 命令数与吞吐前后见 [基准页](docs/performance/benchmarks/alliance-join-1000-20261105/README.md)。
- **行为变化**（game-demo 联盟）：**联盟全部不用 effect（reliable 与 best_effort 都不用）**（维护者 2026-11-05 晚，方案 §2.5B；框架的 effect 两种模式不变）。① 成员通知：写答复成功后由服务层直接按成员的原服 sid 发 `alliance.member_notice`（尽力而为，失败只记日志与 `alliance.member_notice_lost_total`，不在 handler / 快池里做 I/O）。② 预约期限：删除 `AllianceShard`（kind 8 及其持久定时器）；期限改为持有守卫的进程里的到期回调（预约成功时排、收尾时撤，到点向联盟 `Settle` 后自愈守卫），进程重启丢了就退回“下一个碰到守卫的请求自愈”；`ReserveGuard` / `ResolveGuard` 都只写守卫一个实体，跨实例入会不再在一个 shard 上排成一条线。③ 跨实例宣战：宣战方在自己的事务里记下持久的“等对方确认”（`AllianceDao.WarAcks`），答复后服务直接调对方 `AcknowledgeWar`（按请求号幂等），拿到最终答复才条件清掉；没拿到按 5s 起翻倍、上限 1 分钟重试，进程重启时启动扫描补发；有待确认的联盟 `alliance.transfer` 不转。同实例宣战仍是一笔事务。④ 新增只读路由 RPC `Membership`；登录时 `PlayerDao.GuildID` 为 0 就问一次（守卫被占先自愈再答），答出公会就在玩家事务里写回——离线时被批准入会的玩家下次登录看到公会；失败只记日志、不影响登录。删除 effect `alliance.member_changed` / `alliance.reservation_due` / `alliance.war_declared` 及其消费者、durable 与生成器登记。**升级：未部署，不做迁移；先停旧进程再起新进程，宣战的 JetStream durable `alliance-war-declared` 与 `alliance_shard` 集合不再使用，可删（两个 best_effort 消费者是 core NATS 订阅，随旧进程消失）；旧数据里正在途中的跨实例宣战不会补发确认（清空后起服）**。同机前后对照见 [基准页“联盟不用 effect”](docs/performance/benchmarks/alliance-join-1000-20261105/README.md)：同实例每次操作的 Mongo 命令数不变；跨实例 `Join` 每次少两次 shard 文档写，64 并发成功 9.3～11.2 → 29.0～32.8 次/秒、p50 4.1～4.7 s → 0.34～0.38 s。同时定位了跨实例写偶发 3 s 超时、同一实体随后约 30 s 写不进的原因（Remote outbox 代发不通知写者进程，框架问题；2026-11-06 已修复，见本段“修复（Remote）：跨实例写偶发 3 s 超时”一条）。
- **行为变化**（wiring/dataengine）：**effect 消费者在一个进程里按实体并发**（维护者 2026-11-05 决定 A，契约见 [impl/03 effect 消费者进程内并发](docs/framework/impl/03-dataengine.md)，数字见 [基准页](docs/performance/benchmarks/alliance-join-1000-20261105/README.md)）。`SubscribeEffects` 原来在 nats.go 单 goroutine 回调里逐条跑完 inbox 事务（本机约 50 条/秒）；现在 `EffectConsumer.Workers`（不写取新配置项 `dataengine.effect_consumer.workers`，缺省 16，`1` = 原来的逐条处理）个 handler 并发：**同一信封 `Key` 的 effect 仍按到达顺序逐条处理，不同 Key 并发，没有 Key 的不与任何 effect 排序；同一进程内不同实体的 effect 处理先后不再与流顺序一致**（共享 durable 的多实例之间本来就不一致）。已接纳未结算的 effect 不超过消费者的 `MaxAckPending`，满了回调背压（不确认、不 nak）；排队期间自动发 in-progress。inbox 去重、至少一次、计数与 Term 规则不变。仓内消费者（升级邮件、联盟成员变化 / 预留到期 / 宣战）逐个核对过，Key 都是实体、没有依赖跨实体顺序的。同机前后对照：联盟 `Join` 128 / 256 并发时消费 36～43 → 227～300 条/秒，JetStream 积压峰值 2～3 万条 → 不到 160 条。按键派发与 in-progress 心跳从总线抽成共用的 `worker.KeyedDispatcher` 与 `fnats.KeepInProgress`（总线行为不变）。`roost add effect` 骨架注释与 `roost help effect` 的顺序 / 容量说明同步。
- **行为变化**（DataEngine）：**`dataengine.outbox.workers` 缺省 2 → 8**（维护者 2026-11-05 决定 B，2026-11-06 定为正式缺省 8）。2 个在本机约 330 次/秒的写入下开始积压；生成配置的示例同步为 8，已生成工程的配置里写着 `workers: 2` 的照旧按 2 运行。
- **行为变化**（Nest / DataEngine / Remote 缺省值）：**三个并发缺省值调大，让它们不先于 Mongo 成为吞吐上限**（2026-11-05 联盟 `Join` 逐级加并发时定位，[benchmarks/alliance-join-1000-20261105](docs/performance/benchmarks/alliance-join-1000-20261105/README.md)）。① `nest.io.workers` 写 0 时取 max(256, 4×短池)，原 max(32, 4×短池)：strict / Remote 写从准备到持久确认都占一个 I/O worker，原缺省在 10 核机器上是 40，64 并发时 40 个 worker 全在等确认、128 并发起 I/O 队列满；新缺省不低于 `remote_entity.max_concurrent_writes` 的缺省 128，写入峰值由写准入答“可重试”（回归 `TestDefaultIOPoolCoversRemoteWriteAdmission`，修前 `default I/O workers = 32, below the default Remote write admission 128`）。② `dataengine.projection.workers` 缺省 8 → 32：带回执 / effect / Remote 写的记录每条一个 Mongo 事务，8 条通道在本机约 150 次/秒封顶。③ `remote_entity.outbox_publish_workers` 缺省 8 → 32（0 也取 32）：strict 写等发布完成才答复，8 个并发在约 330 次/秒时已忙约 86%。同机对照（一个 alliance 实例、每个 worker 一个联盟）：64 并发约 150～180 → 236～264 次/秒，128 并发从八成失败到 0 失败、约 340～377，256 并发（调用方重试）194 → 398；本机再往上是 Mongo 的上限（约 22～25 条命令 / 次，未到 1000/s）。显式写了这几个键的配置不受影响；想保持原值的部署把它们写回 `io.workers: 40`（或原来算出的值）、`projection.workers: 8`、`outbox_publish_workers: 8`。
- 修复（wiring/remoteentity）：**Nest 派发队列满时实体服务的写 RPC 答成 `CodeInternal`（“server error”）**。`RPCWriteAnswer` 没有认 `nest.ErrQueueFull`，I/O 池的 worker 全在等 strict 确认、队列（缺省 64）满时，调用方拿到的是“结果未知”而不是“确定没执行”。现在与写额度满（`ErrRemoteOverloaded`）一样答 `servicerpc.Retryable`：准入时拒绝、handler 没有开始；带 Remote 写批次的段不能 `Await`，所以 Remote 写拿到它只可能来自准入。回归：`TestRPCWriteAnswerRedirectsToTheDurableOwner` 新增“nest dispatch queue full”（修前 `outcome=unknown`）。
- 变更（DataEngine）：**effect outbox 一批的认领与确认各是常数次往返**（同上基准页）。原先 `MongoOutboxStore.Claim` 对每个候选一次 `FindOneAndUpdate`、worker 每条一次 `DeleteOne`，多个认领循环在同一批候选上逐条撞车，2 个与 8 个 worker 都只发约 40 条/s，持续写入时 outbox 一直积压。现在 `Claim` 固定三次往返（查候选 → 一次条件 `UpdateMany` 写租约、推进 token、打本次认领的随机标记 `lease_claim` → 按 `_id` 与标记读回），条件仍是“到期且无有效租约”、逐文档原子判定，租约语义不变；`OutboxWorker.RunOnce` 一批内仍按认领顺序逐条同步投递，存储实现新的可选接口 `OutboxBatchAcker`（`MongoOutboxStore.AckMany`：一次 `BulkWrite`，每条仍按 `_id` + owner + token 删除，租约不属于自己的那条不删并报 `ErrOutboxLeaseConflict`）时批尾一次确认。推迟确认只拉长“已投递、未删除”的窗口，其间崩溃的重投由代理按 effect ID 去重。outbox 文档多一个字段 `lease_claim`（旧进程忽略它）。同机联盟 `Join`：outbox 发布约 30～70 → 195～330 条/s。回归：`TestMongoOutboxStoreClaimsABatchInConstantRoundTrips`（修前 62 条 63 次往返）、`TestMongoOutboxStoreAckManyDeletesByLeaseInOneRoundTrip`、`TestOutboxWorkerAcknowledgesABatchInOneRoundTrip`（修前 16 次 `DeleteOne`），契约见 [impl/03 第 6A 条](docs/framework/impl/03-dataengine.md)。
- 新增（原型）：**无缝大世界原型合入 main**（分支 `feat/seamless-world-prototype`，维护者 2026-11-04“原型也合进 main”，方案 §7～§14）。下面六条是它带进 main 的框架契约、新包与 game-demo 变化；**升级须先停旧进程**（cellworld 线上格式、game-demo 的 kind / 消息号 / 错误码 / Player 存储形状都变了；项目未上线，不做旧进程与旧数据兼容）。
- 变更（Nest / Entity，E1）：**不持久的种类内存未命中答 nil，不问加载器**。`entity.ManagerAccess` 对登记了 builder 且 `NoPersist`（或一个 DAO 都没有）的种类，内存里没有时 `Get` 答 (nil, nil)、`GetMany` 留 nil 占位、`IsLoaded` 答 true（Nest 准入不再为它转 I/O 段），业务阶段同样答 nil 而不是 `ErrColdLoadInLogic`；持久种类与未登记 builder 的 kind 不变。Nest 派发对 nil 的单目标 / 多目标首目标回复新的 `nest.EntityNotFoundError()`（满足 `nest.ErrEntityNotFound`，客户端码 `entity_not_found` 不变），多目标其余位置把 nil 交给 handler；生成的分发包装原先把 nil 当类型不符（`ErrEntityTypeMismatch`，客户端看成内部错误），现在同样回 `EntityNotFoundError()`。受影响调用方的逐个结论见方案 §11.1；回归 `TestManagerAccessAnswersAbsentNonPersistentKindsWithoutTheLoader`、`TestAbsentNonPersistentTargetIsAnsweredWithoutTheLoader`、awaitflow `TestGeneratedDispatchAnswersANilTargetAsNotFound`。**生成物用了新 API `nest.EntityNotFoundError`：发版时 `scripts/release.sh` 须带 `--min-core`**（原因写进 `minimumVersions` 注释）。
- 变更（Sync，E2）：**Interest 的 self 跟着自身实体的 `Hide` / `Show` 走**：以某实体为 self 的玩家在它被 `Hide` 期间看不见自己，再次 `Show` / `Move` 进空间索引时自动恢复（客户端收到一次全量）；原先 Hide 不撤 self，自身实体注销又重新登记后玩家再也看不到自己。见 [impl/04 §2F](docs/framework/impl/04-sync.md)；回归 `TestSelfFollowsItsEntityThroughHideAndShow`。
- 新增（App / wiring/nest，E3）：**`app.ModService`：本次运行的 Service 在任何 Mod Init 之前登记**（阶段顺序不变）；**wiring/nest 的可选钩子 `NestHandlerInstaller.InstallNestHandlers(nest.HandlerRegistrar)`**：Nest Mod 在引擎 Start 之前调用一次，服务把只属于本引擎实例的 handler 注册上去，失败则 Nest Mod 启动失败。与生成的 `NewOwnedNestHandlersMod`（Provide 时注册归属 kind 的 handler）并存：一个给服务自己的实例 handler，一个给生成的归属 handler。见 [impl/01 第 4 条](docs/framework/impl/01-app-lifecycle.md)；回归 `TestModsSeeTheRunningServiceBeforeTheyStart`、`TestServiceInstallsInstanceHandlersBeforeTheEngineStarts`。
- 新增（Sync）：**`policy.Mirrors[T]`——远端只读对象**（权威在别的进程、本进程没有它的 Nest 实体，但本进程的客户端要看见它）：按 `MirrorVersion{Epoch, Seq}` 只接受更新的版本，TTL 过期删除、留墓碑；`MirrorItem.Hold` 按份覆盖保留时间（同一对象的保留时间跟着最近一次被接受的那份走）。新增类型与字段，不影响已有调用方。契约与“`Interest.Hide` 会清关系视野成员”的提醒见 [impl/04 §2F](docs/framework/impl/04-sync.md)。
- 新增（原型包）：**`gameplay/cellworld`**——分区 Scene 的 Cell / Base / Ghost 协议（交接、跨格攻击、面板命令、Base 之间的队伍快照与成员通知），线上格式 `WireVersion` 5（只认同版本，别的版本按坏消息丢弃）；`Node` 实现 `app.IngressCloser`，停机第一步关收件并等在途回调。原型：缺口与“上线前必须解决”的项（NATS 鉴权、攻击距离复核等）见方案 §6.3～§13.6、§14。
- 变更（game-demo，原型）：**分区场景**（`scene.partition.*` 32 个键，缺省关闭、普通场景行为不变）。新实体 `SceneActor`（kind 9，不持久）与 `Team`（kind 10，`remote=managed`、`service=game`、共享模式，集合 `team`、计数器集合 `_team_id_sequence`）；新协议 `MoveIntent` 10031、`AttackTarget` 10032、组队 `TeamInvite` / `TeamAccept` / `TeamLeave` / `TeamDisband` / `TeamInfo` 10033～10037、推送 `AttackResultPush` 10105；新错误码 `scene_partitioned` / `scene_not_partitioned` / `partition_not_entered` 100043～100045、`team_exists` / `team_missing` / `team_not_leader` / `team_not_invited` / `team_full` / `team_busy` 100046～100051（合入时与 main 已分配的号冲突，按 main 优先重排，见方案 §14）。`PlayerDao` 新增持久字段 `CellHP`、`CellSnapEpoch`、`CellSnapSeq`、`CellMaxHP`、`CellAttack`、`CellPower`、`CellPanelVer`、`CellPanelAcked`、`TeamID` 与 24 个不持久字段（路由、面板发送、队伍面板缓存）；分区场景里玩家自己的 Player 经场景桥 Manager 的 `self` 视图同步（E4，不开 `access.player.self_sync`）。**game 服务保留 `remote_entity`**（只为自己的 Team；联盟 kind 对它是 `ForeignKinds`，认领与写准入返回 `entity.ErrRemoteKindNotOwned`，读经同一个 Mod 的 Mirror），不装 `remote_mirror`——与联盟阶段 4 的“game 不装 remote_entity”不同，待维护者确认（方案 §14）。端到端 `scripts/test-seamless-demo.sh`（14 步）。

- **行为变化**（DataEngine）：**带 effect 的记录缺省按实体有序投影，全局 WAL 顺序改为可选 `dataengine.projection.effect_order: wal`**（维护者 2026-11-05，取代 10-28 / 10-29 的“保持 A、关闭 B”，v1.31.1 K1 原处已更正）。原先投影器把全部带 effect 的记录放进一个冲突类（`effectOrderKey`），彼此按 WAL 顺序逐条投影；现在缺省（`entity`）只靠实体 / 回执 / effect ID / 事务键串行：写同一实体、共享回执、同一 effect 的记录仍按 WAL 顺序，不相干实体的带 effect 记录在不同通道并行投影，**effect 进 outbox 的先后可能与 WAL 不同**（窗口内，≤ `batch_records × workers` 条）。`wal` 打开后与原行为逐字相同；`workers: 1` 时两者没有区别。配置在加载时按 `enum` 校验，`engine.ProjectorOptions.EffectOrder` 空值取 `entity`、未知值 `NewProjector` 报错。改缺省前逐个核对了仓内全部 effect 消费者与 outbox 路径，都不依赖跨实体顺序，生成配置都不打开 `wal`：saga 启动中继 `SubscribeNestStarts`、通用 `SubscribeEffects` 与 `roost add effect` 骨架、game-demo 升级邮件与活动阶段、alliance 的成员变化 / 预留到期 / 宣战三个消费者、game 侧联盟通知（总线消息、容忍乱序）；DataEngine effect outbox 没有序号或游标（每次认领从头按 `available_at, _id` 查、Ack 删除），Remote 提交 outbox 的游标只在一次扫描内用、下次从头，都不会因暂存乱序漏发或重发（逐条依据见 [impl/03 effect 顺序范围](docs/framework/impl/03-dataengine.md#effect-顺序范围)）。效果：一个 alliance 实例上 16 个联盟分散的 `Join` 从 23～26 次/秒到 92～108 次/秒、`Leave` 24～27 → 101～125、守卫已存在的 `Join` 25～27 → 119～138（同机各 3 轮，[alliance-join-20261105](docs/performance/benchmarks/alliance-join-20261105/README.md)）。回归：`TestEntityParallelEntityEffectOrderProjectsUnrelatedEffectRecordsConcurrently`（原行为下 `timed out waiting for unrelated entity's effect record projected while the first is blocked`）、`TestEntityParallelEntityEffectOrderKeepsSameEntityEffectsInWALOrder`、`TestPlanReplayWindowsGroupsRecordsByConflictKeys` 新增三例、`TestNewProjectorEffectOrder`、`TestDataEngineProjectionEffectOrderConfig`；原来编码全局顺序的 `TestEntityParallelEffectRecordsKeepWALOrderAcrossEntities` 与规划器用例改为在 `wal` 下断言原行为。**升级**：依赖“不同实体的 effect 按 WAL 顺序进 outbox”的业务进程须显式设 `effect_order: wal`。
- 修复（Entity）：**只给唯一号新建的实体全部共用 ID 0 的一把实体锁**（2026-11-05 定位联盟 `Join` 吞吐时发现，[benchmarks/alliance-join-20261105](docs/performance/benchmarks/alliance-join-20261105/README.md)）。`EntityManager.build` 在规范 ID 之前按 `param.Id` 向 `LockManager` 取锁；生成的 lifecycle `Create` / `GetOrCreate` 只给 `UniqueID`，`param.Id` 此时还是 0，`LockId` 校验两边都是 0 也放过，于是运行期新建的实体（本进程启动后新建、还没重新加载过的）共用一把锁：不同实体的 Nest 消息互相串行，同 ID 的加载与新建也不再经同一把锁互斥。现在 `build` 先 `NormalizeID` 再按完整 ID 取锁（`BuildEntity` 里再规范一次是幂等的）。冷加载与按完整 ID 新建原来就对。回归 `TestEntityManagerCreateByUniqueIDGetsItsOwnLock`（修前 `entity 103439 holds the lock of id 0`）。联盟 `Join` 的吞吐只修这一处不变（仍受投影器 effect 顺序类限制；之后维护者把 effect 缺省改为按实体有序，见上一条）；实验去掉 effect 顺序类时，加上这一修复从 55～63 次/秒提到 90～130 次/秒。这段取锁顺序可追溯到 `74e6d971`（2026-08-22）。
- 修复：**Remote“空认领”（有所有权记录、权威里没有数据）重启后预加载记 ERROR、路由 RPC 一直答“可重试”**（联盟服务阶段 5 发现，维护者 2026-11-04 按推荐 A）。首写认领发生在写准入（提交之前），认领它的事务被业务拒绝回滚、或提交前崩溃时认领不撤销（game-demo：建盟被拒时发出的联盟号）；同 sid 重启后 `Manager.routedOwnership` 冷加载拿到 DataEngine 的 `ErrEntityAggregateNotFound`（满足 `entity.ErrAuthorityEntityNotFound`）原样上抛：预加载对每个这样的号记一条 `remote_entity: preload failed`，`RPCRouteCheck` 把它折成 `remote.4: not executed; retry with the same request id`，永不收敛。现在框架统一把它当作“本实例拥有、业务上还不存在的实体”：`ServeRoutedRequest` 答由本实例服务（不加载、不登记路由），请求交给业务——创建类请求（`GetOrCreate`）在写准入里照常首写（同 ID 再建），其余请求由 Nest 冷加载答确定的 `entity_not_found`（game-demo 的 `Info`；重启前内存里还有业务新建的空实例，答业务码 100031）；预加载计入新的 `PreloadReport.Empty`，不算失败、不记 ERROR。同批修正 Nest：Remote 声明目标在写准入（`prepareRemoteWriteBatch`）里冷加载得到权威确认的“不存在 / 删过档”时，与本地声明目标同一条规则包装成 `entity_not_found` / `entity_deleted`（`entityStateError`）；原来原样返回，生成 RPC 答 `remote.1 server error`（被调用方当作结果未知）。删过档的实体（D10，`ErrAuthorityEntityDeleted`）与之区分：前置检查答 `errcode.ErrEntityDeleted`（业务拒绝；原来同样折成可重试），预加载计入 `PreloadReport.Deleted`。指标 `remote_entity.preload_total{result}` 多 `empty` / `deleted` 两个值，预加载完成日志多 `empty` / `deleted` 两个字段。没有采用“回滚时撤销认领”：提交前崩溃同样留下空认领，撤销本身是新的所有权 CAS（结果未知时照样留下），语义统一之后不需要它。
- 新增：**`Manager.ListOwnedRemoteEntities(ctx, kinds, after, limit)`（接口 `entity.RemoteOwnedEntityLister`）：按 owner 分页枚举本实例独占的 Remote 实体**，与起服预加载同一个查询（`_remote_entity_meta` 的 `{_owner_sid: 1}` 索引），一页至多 `OwnedListPageLimit`（1000）个；要 I/O，只能在 I/O 段调用。
- 变更（game-demo）：**`alliance.transfer {count}` 改为按 owner 枚举、按命令期限分批**。原来扫整个 `alliance` / `alliance_member` DAO 集合再逐个读所有权，约 2 万个实体时超过 `ops.admin_timeout`（10s）；现在经 `Deps.Owned`（Remote Manager 的 `ListOwnedRemoteEntities`）分页列出本实例持有的，离命令期限不足 2s 时不再开始新的转移、答复带 `more: true`（已转的照常生效），再调一次接着转。`Deps.Scan`、`Scan` 接口与 `mongoScan` 删除。
- 变更（game-demo）：**game 进程的 `remote_entity.cached_max_staleness` 生成为 5s**（原 30s，维护者 2026-11-04 同意阶段 5 的推荐）。game 经 Mirror 读公会，推送中断时最长 5s 回源一次；阶段 5 实测回源量 = 在读的不同 key 数 / 陈旧上限，与读频率无关，10 万在线约 2 万次/秒 Redis HGET。生成工程的 `TestA4GeneratedConfigsPassValidation` 改为要求它为正且不超过 `snapshot_cache_ttl`（原为相等）。
- 修复：**总线 RPC 在一个实例上按方法名串行，实体服务的吞吐不随实体数增长**（联盟服务阶段 5 短测发现；维护者 2026-11-04 同意的方向）。根因：`infra/network/bus` 的 `onRpcMessage` 按 `hashString(MsgName)` 选调度 worker，handler 在 worker 上同步跑完（等 Nest 事务），同一方法的请求全部落在一个 worker 上逐个处理；JetStream RPC 的 handler 在 consumer 回调里同步跑，每个 consumer 同样串行。改为按**顺序键**派发（新文件 `infra/network/bus/rpc_dispatch.go`，轻量 RPC 与 JetStream RPC 同一规则）：请求信封 `nats.NatsMsg` 新增 `OrderKey`，客户端经新入口 `bus.WithOrderKey(ctx, key)` 设置；接收实例上同一个键的请求按到达顺序逐个进 handler，不同键与不带键的请求并行（同一方法也并行）。`servicerpc.(*BusClient).CallRoutedChecked` 用目标实体 ID、`CallDiscoveredChecked` 在 `KeyAffinityPicker` 取到键时用 affinity 键自动设置，所以路由 RPC 同一实体、affinity 方法同一键保持到达顺序；不标 route / affinity 的方法（创建类 `Found`、mail 等）不再承诺顺序。没有采用“按键哈希到固定 worker”：handler 同步等 Nest、还会同步调别的实例（入会 `Join` 调守卫实例的 `ReserveGuard`），固定 worker 让无关的键共用 worker，一个卡住挡住别的键，两个实例互相调用时会跨实例互等到超时；按键排队时一个 handler 只挡住自己的键。RPC 不再占模块消息的派发 worker（goroutine 经同一个调度池的 `TryGo` 起，Bus 停止照旧排空）；本实例在跑与排队的 RPC 合计上限新增 `bus.Config.RPCMaxPending`（缺省 `WorkerNum` × `QueueCap`，即 `nats.worker_num` × 1024；没有新配置键），超出的轻量 RPC 答 `CodeRetryable`（确定没执行），JetStream RPC 交还 broker 重投。JetStream RPC 的 consumer 回调推迟结算（`JetStreamMsg.DeferSettle`）、交给派发后立即返回，handler 返回、应答发布之后才确认；排队期间照常发 in-progress，排队时过了调用方期限的请求确认、不执行。模块消息（`Bus.Handle`）不变，仍按目标模块派到固定 worker、同一模块按到达顺序。`WithdrawRpc` / `CloseIngress` 的准入与在途计数、Bus 停止的排空不变（排队等候的请求轮到时照旧按撤下答可重试）。核对过的调用方：仓内服务（session / global / rank / account / platform / mail / activity / match / chat / physicsroom，game-demo 的 alliance 与 game）同一方法本来就会在多个实例上并发执行，状态在存储 CAS 或自己的锁里，没有依赖“同一方法在一个实例上串行”。**行为变化**：不带顺序键的 RPC 在一个实例上并发执行；同一实例上，一个键的 handler 同步调用发往本实例、同一个键的 RPC 会排在自己后面，等到调用方超时。**升级**：信封多一个字段，msgpack 按字段名编码，新旧进程互相解码不报错（旧接收端忽略 `OrderKey`、按旧规则串行；旧调用方不带键，新接收端当作不带键的请求并行），生成代码不用改、不用重新生成；按未上线规则不承诺新旧混跑时的顺序，升级时整体换新。回归：`infra/network/servicerpc` 的 `TestRoutedCallsToDifferentEntitiesRunInParallelAndOneEntityInArrivalOrder`（真实 Bus 两端 + 进程内回环；修前 3s 内 16 个别的实体的请求 0 个完成）、`TestAffinityAndRoutedCallsCarryAnOrderKey`，`infra/network/bus` 的 `TestRPCWithoutOrderKeyRunsConcurrentlyWithinOneMethod`（修前同一方法第二个请求 3s 没有答复）、`TestJetStreamRPCDispatchesByOrderKeyAndSettlesAfterTheReply`；真实进程对照用例 `scripts/testdata/alliance-e2e` 的 `TestAllianceE2ERPCConcurrency`（`ALLIANCE_E2E_PERF=1`），前后数字见 [benchmarks/rpc-dispatch-20261104](docs/performance/benchmarks/rpc-dispatch-20261104/README.md)。
- 修复：**嵌入 TCP 接入里，同一 SessionID 的旧连接迟到完成的登录会把已经在服务的新连接关掉**。`TCPServer.registerSession` 原来总是让后完成登记的一方胜出：客户端放弃一次握手立即重连（Robot 的 `Reconnect`、玩家网络切换、认证慢于重连）时，旧连接的认证帧已到服务端、握手照常走完，它在新连接登记之后登记，把新连接关闭，玩家看到新连接被断开、旧连接随后读到 EOF 也离开，这个 SessionID 一条连接都不剩。现在同一 SessionID 的新旧按连接被接受的先后定（`acceptLoop` 给每条连接递增序号）：已登记的是更晚接受的连接时，迟到的旧登录在 ack 之后被拒登记并断开，新连接不受影响。这是 mmorpg 玩法生成工程 `TestMMORPGRobotBusiness` 偶发 `robot session: closed` 的根因（第 4 次 robot 的第 0 步就是 `Reconnect`）。回归 `TestALoginThatFinishesLateDoesNotDisplaceANewerConnectionOfTheSameSession`（修前红：`the old connection whose login finished late was registered and served a request`、`the newer connection was closed by an older connection's login that finished after it: EOF`）。**行为变化**：同一 SessionID 两条连接交错登录时，留下的是接受得更晚的那条（原来是登录完成得更晚的那条）。独立 Gate 模式的同类竞态见下一条。
- 修复：**独立 Gate 模式下，同一 SessionID 迟到完成的旧 Bind 会退役新连接的绑定，两条连接都不剩**。Game 绑定表 `bindingTable.finish` 原来总让后完成的 Bind 胜出：旧连接的 Bind 慢于新连接（Game 侧鉴权慢、客户端放弃握手立即重连）时，它退役已在服务的新绑定并通知 Gate 关掉新连接，而旧连接又被 Gate 本地 `TCPServer` 按接受先后拒登记，这个 SessionID 一条连接都不剩。现在 Gate 把连接的接受序号随 Bind 交给 Game，Game 对**同一 Gate 实例**（`Binding.Gate` 含进程代际）的同一 SessionID 按序号判新旧：迟到的旧 Bind 被拒、不退役任何绑定，Gate 收到拒绝后不发 ack、关掉旧连接；**跨 Gate 实例**没有可比较的先后，仍是后完成者胜出（随后由客户端连接代号收掉，见下一条）。接受序号改为本进程内统一递增（原来按监听计数），嵌入 TCP 的判定不变。回归 `TestALateBindOfAnOlderConnectionDoesNotRetireTheNewerBindingOfTheSameSession`（包内回环 NATS 串起 TCPServer → Gate → Game，旧连接的 Bind 停在 Game 鉴权里、新连接走完握手并答完一个请求后再放行；修前 30/30 红：`the newer binding was retired by an older connection's Bind that finished after it`、`the newer connection was closed by an older connection's Bind that finished after it: EOF`），另有另一方向交错、跨 Gate 与绑定表的用例。**升级（协议不兼容）**：Gate↔Game 内部协议 `InternalVersion` 1 → 2，`ControlRequest` 新增 `Admission`（Bind 必须非 0、其他控制请求必须为 0）；新旧版本互相拒绝全部内部消息，Gate 与 Game 需同版本部署（先停旧再起新）。`gateway.ConnectionSession` 接口新增 `Admission() uint64`，自行实现该接口的替身需补上。无生成文件改动。
- 修复：**跨 Gate 实例时，同一 SessionID 迟到完成的旧 Bind 仍会把新连接踢掉**（上一条剩下的边界，维护者 2026-11-05 同意“客户端带跨 Gate 可比较的单调连接代号”）。客户端在 Gate A 上放弃握手、立即连到 Gate B，A 上的旧 Bind 迟到完成时，两边的接受序号不可比较，Game 让后完成者胜出、退役 B 上已在服务的新连接。现在客户端可以在认证帧里带**连接代号**：首包载荷写成信封 `0x00 'G' <8 字节大端代号> <票据原文>`（`client/wire.EncodeAuth` / `DecodeAuth`），`TCPServer` 在鉴权前剥掉信封（`Authenticator` 与 Game 二次鉴权只看到票据原文，代号记在 `ConnectionSession.Generation()`），独立 Gate 随 Bind 交给 Game（`ControlRequest.Generation`）。Game 绑定表对**不同 Gate 实例**的同一 SessionID：两边都带代号、已绑定的那条代号更大、且这次 Bind 到达 Game 早于那条被确认时，拒绝迟到的 Bind（与同一 Gate 内同样收尾：不退役任何绑定，Gate 不发 ack、关掉旧连接）；任一条不成立仍是后完成者胜出。同一 Gate 实例内仍只比接受序号，嵌入 TCP 不变。“到达早于确认”让代号只裁决在 Game 上重叠的握手：确认之后到达的 Bind 无论代号多小都照常替换，一个异常大的代号锁不死会话。Go 客户端：`robot/transport.AuthPacket(token)` 每次调用取 `NextConnectionGeneration()`（`max(上一个 + 1, 当前 Unix 纳秒)`，进程内严格递增、重启后不靠持久状态仍更大），所有经 `AuthPacket` 的 robot、生成工程 loadtest 与 genre 夹具随之发送代号；C# / C++ 运行库仍发票据原文（行为同修前），接入方法见 [client/README](client/README.md#鉴权首包的连接代号)。契约与失败情形（时钟回拨、Gate 发 Bind 前就慢）见 [GATEWAY §3](docs/framework/GATEWAY.md#3-绑定与请求结果)。回归 `TestAcrossGatesALateBindWithAnOlderConnectionGenerationDoesNotRetireTheNewerBinding`（包内回环；把判定之外的链路接好、`finish` 不改时 10/10 红：`the newer binding on gate B was retired by an older connection's Bind on gate A that finished after it`、`the newer connection on gate B was closed by an older connection's Bind that finished after it: EOF`、`the old connection on gate A whose Bind finished late was acknowledged`）、真实 NATS 的 `TestRealAcrossGatesALateOlderBindDoesNotDisplaceTheNewerConnection`（`-tags integration`，去掉判定时 3/3 红）；原 `TestAcrossGatesTheLaterFinishedBindOfASessionWins` 改名 `TestAcrossGatesWithoutGenerationsTheLaterFinishedBindOfASessionWins`，断言不带代号时仍是后完成者胜出；另有绑定表各分支、信封编解码与 `TCPServer` 剥信封的用例。**升级（协议不兼容）**：Gate↔Game 内部协议 `InternalVersion` 2 → 3，`ControlRequest` 新增 `Generation`（只用于 Bind，0 为没带；其他控制请求必须为 0）；新旧版本互相拒绝，Gate 与 Game 需同版本部署（先停旧再起新）。客户端线格式（RS v2）不变；票据原文不能再以 `0x00` 开头，以 `0x00` 开头却不是完整信封的首包按坏帧拒绝。`gateway.ConnectionSession` 接口新增 `Generation() uint64`，自行实现该接口的替身需补上。**自建接入服务**若直接读 robot 发来的首包载荷当票据，需先用 `wire.DecodeAuth` 拆信封。无生成文件改动。
- 测试与文档：**`TestAllianceE2ERedisOutage` 偶发“Redis 恢复后一个 alliance 实例丢单实例锁”的根因查清，用例修正，单实例锁的断开容忍时长改写**（原“尚未确认原因”一条）。不是续期状态机的缺陷：用例的“短断开”把 info 轮、三次入会 / 退会与删键放在一次断开里，实测 8～9.4s、没有上限；而锁对任意节拍相位都扛得住的断开只有 (⌈(`ttl − guard`) / `renew_interval`⌉ − 1) × `renew_interval`（缺省 9s，原文档写的 `ttl − guard` 约 10s 不对），Redis 恢复后 go-redis 连接池的拨号失败状态还会让续期再失败约 1s。用例把锁参数写进配置、短断开的上限按它们算（断开期间的几步本机要 8～10s，缺省参数下上限只有 6s，所以这个用例用 `ttl` 30s，上限 21s），断开期间的步骤带截止时间并断言实际断开时长，恢复后等两个实例的锁重新续上；framework/app 新增 `TestSingletonSurvivesAStoreOutageOnlyUntilTheLastChanceBeat` 钉住“最后一拍”；契约见 [guide/01“单实例锁在后端短暂不可用时”](docs/framework/guide/01-app-lifecycle.md)。产品行为没有变化。
- 测试：`scripts/perf/sync-aoi` 的 `TestHeartbeatPatrolReachesClientsAndTheAOI` 不再要求零跳拍：宿主把进程挂起超过一个心跳档位时，驱动按设计跳过在途登记的拍（inflight），这是负载下的调度迟到，不是心跳或 AOI 的缺陷（进程冻结 200ms 可确定复现：修前 10/10 失败、投递 = 执行）。用例改为核对与调度无关的计数（投递的每一拍都执行或按原因丢弃，没有准入失败、卡住与动作失败），测量窗口按“每个移动者在窗口里写过两次位置”结束；零跳拍仍是正式压测 `verdict` 的门槛。
- 测试与门禁：**`codegen/internal/roost` 测试提速，pretag 的全量 `go test` 显式 `-timeout 30m`**。这个包单跑 377～784s（2026-11-04 本机，1 分钟负载 10～19），全量 `go test ./...` 在负载高时 `panic: test timed out after 10m0s`（没有用例失败），而 pretag 的全量测试不带 `-timeout`。量下来：① 串行阶段占 45%～65%（并行用例要等全部串行用例跑完才开始；第一个取 game-demo 夹具的串行用例独自等夹具真实生成，几条编译 / 运行生成工程的串行用例又各要 20～120s）；② 生成工程的耗时几乎全在文件系统调用上（单跑时 CPU 只占墙钟约 16%，本机建一个文件再改名约 20ms），`generatorRuns` 锁整包累计只持有约 80s，不是瓶颈。只改测试：其余与夹具无冲突、只读写自己 `t.TempDir` 的串行用例加 `t.Parallel()`（46 条；`TestSelfSyncGeneratedProjectOverRealTCP`、`TestEntityTimerGeneratedProjectEndToEnd` 原来的 `t.Setenv` 改为子进程 `cmd.Env`，进程内 `roost generate` 的 `go mod tidy` 本来就强制 `GOWORK=off`），仍串行的是设包级钩子 / `t.Setenv` / 发信号 / 观察子进程工作目录的用例；`TestDemoTemplateGeneratesABuildableWritePath` 改取 game-demo 夹具副本（参数与夹具逐字段相同，副本与新鲜生成逐字节相同由 `TestProjectFixtureCopiesMatchAFreshNewProject` 证明），省掉同参数的又一次整工程生成；夹具等价性用例的四个子用例并行。没有删用例、没有改断言。同机交替各两轮（单包测试二进制）：改前 495s（平均负载 10.4）/ 784s（19.1），改后 444s（24.7）/ 299s（17.6），串行阶段 244s / 516s → 28s / 20s；全量 `go test -timeout 30m ./...` 先后各一次：改后 363s（该包 354s，平均负载 15.7）、改前 480s（该包 472s，18.2），都没有用例失败。机器另有重 I/O 任务（Unity 资源导入、其他会话的 Mongo 与测试，负载 18～24）时，改到一半的版本单包到过约 815s，所以门禁靠的是超时上限，提速只是减小撞线概率。`scripts/pretag.sh`、README 与 visual-sync 指南里的全仓 `go test` 命令加 `-timeout 30m`。
- 测试：**联盟服务的真实进程端到端 `scripts/test-alliance-e2e.sh`**（联盟服务方案阶段 5，方案 §7）。生成当前检出的 game-demo，把 `scripts/testdata/alliance-e2e/*_test.go.txt` 复制进工程的 `e2e/` 后运行，用生成的二进制起 alliance 两个实例、game 两个进程与九个托管服务，测试进程只经路由 BusClient、玩家 TCP（account 真实登录）与运维 `/admin` 驱动，kill -9 / SIGSTOP / 断 toxiproxy 的 redis 代理造故障，不直接写 `_remote_entity_meta` 等内部格式：预加载完成前不接路由 RPC、kill -9 时在途请求按同 RequestID 收敛、登记 TTL 过期与同 sid 拉起后重新登记、`alliance.transfer` 后调用方缓存改投、缩容三步、一人一盟（守卫与联盟分属两个实例的并发入会 / 批准，kill -9 任一方后收尾）、Redis 断开期间路由回退所有权记录与恢复后重新登记、两个 game 进程上的玩家同一公会互相读到与跨进程成员通知、Saga 只扣一次只退一次（Player 扣款后 kill -9 game、公会一侧冻结后 kill -9）。需要 `scripts/mirror-local.sh` 起的私有环境与 etcd，约 7 分钟（本机实测 400s，含生成与编译），不进 pretag；`ALLIANCE_E2E_PERF=1` 加跑短测。原 2R / 阶段 3 的冒烟草稿已并入（改为经正式入口造状态）。同时登记两条新发现：建盟被拒留下只有所有权记录的联盟号，重启后预加载记 ERROR、对它的请求一直答可重试；实体服务的 RPC 在一个实例上按方法串行。
- 变更：**App 停机第一步关全部外部输入并排空；启动中收到停机信号按顺序停**（维护者 2026-11-04“同一个问题：App 的生命周期管理”，方案，收掉留下的四条边界）。① **停机顺序**：`service.stopping` hook 之后、`Service.Shutdown` 与任何 Mod 停止之前，App 并发调用已启动 Mod / Service 实现的新接口 `app.IngressCloser`（`CloseIngress(ctx) error`）与经 `app.AddIngress(registry, name, closer)` 登记的输入（`app.IngressFunc` 适配函数），在 `shutdown.total_timeout` 同一个窗口里等它们排空；任何一个没排空（ctx 到期、返回错误、panic）就不再调 `Service.Shutdown`、不停 Mod、保留单实例锁（与其他停机未完成相同）。不加配置键（D1）。② **总线**：`(*bus.Bus).CloseIngress(ctx)` 撤下全部已注册的 RPC 方法（`WithdrawRpc` 的三步）并排空模块消息的基础主题订阅、等已接收的消息处理完，之后到达的消息丢弃 / 死信（D5），之后 `HandleRpc` 返回错误；出向 `Send` / `Call` 与 JetStream RPC 应答照常到 nats Mod 停止。`wiring/nats.NatsMod` 实现 `IngressCloser` 转调它，所以 owner Mod、生成的独立进程 `Server`、框架内置服务 Mod（mail 等）注册的 handler 都在第一步统一撤，各自不再撤。③ **运维**：`ops.Server.CloseIngress` 之后 `/admin/execute` 答 503 `{"ok":false,"error":"service stopping; command not executed"}`（确定没执行），计 `admin.http_refused.total{reason="stopping"}`，并等正在执行的命令返回；只读接口照常。④ **effect 消费者与 Saga 步骤**：`wiring/dataengine.SubscribeEffects` 与 `wiring/saga.(*Steps).Start` 建好后登记为输入，第一步 `Drain` 并等订阅真正关闭（此前 `Drain()` 不等）。⑤ **调度池拒绝**：`refuseTask`（池满、调度器没在跑）答 `errcode.CodeRetryable`（此前 `errRPCNotAdmitted` 被 `errcode.ClientError` 折成 `CodeInternal`，调用方只能按结果未知处理）。⑥ **启动中收到信号**：此前 App 不停 Mod 直接退出，已注册 handler 上的在途请求超时；现在先关已启动部分的输入，在 `shutdown.total_timeout` 内等正在跑的那一步返回，再 `Service.Shutdown`（Init 已返回时）、按逆序停已 Provide 的 Mod、放锁。`startup.timeout` 到期只关输入、不等那一步，依赖与锁仍保留（D2）。启动失败的收尾也先关输入。**行为变化**：停机比此前多一步、`Service.Shutdown` 之后不再有请求进 handler；生成的 owner Mod 删掉 `StopWithContext`（D4，`roost add rpc` 与 game-demo alliance 模板）；玩家 TCP / 网关连接仍按依赖序停（D3）。**已生成的工程**：`mod.go` 里按上一版骨架加的 `bus` 字段、`Start` 里记下总线与 `StopWithContext` 可以删除（留着无害：撤下重复调用是空操作）；`Service.Shutdown` 里自己对 effect / Steps 的 `Drain()` 不再需要。业务在 `Service.Init` 里直接用 `IJetStream.Subscribe` 建的消费者不会自动登记，要在 `Shutdown` 里自己停或调 `app.AddIngress`。真实进程（私有三节点 NATS，game-demo 两个 alliance 实例与 mail 持续打请求时 SIGINT）修前修后对照见方案 §8。剩余边界。
- 变更：**game-demo 的公会迁到 alliance 服务**（联盟服务方案阶段 4，方案 §7）。game 不再装 `remote_entity`，改装只读 `remote_mirror`，`uses_rpcs: [alliance]`；入会 / 退会是一次路由 RPC（新增 `leave_guild` 10027），建盟（建盟费 `guild.found_cost`，缺省 100 金币，金币是新道具 9001）/ 捐献（`donate_guild` 10028）/ 领奖（`claim_guild_reward` 10029）各一个 Saga（`saga/alliance_found`、`alliance_donate`、`alliance_reward`：Player 一侧原生步骤 `GuildDebit` / `GuildCredit`，公会一侧 Mongo 步骤调 RPC、请求号取 `IdempotencyKey`），结果用 `guild_op_status`（10030）查；`guild_info` 读 `AllianceMemberMirror` → `AllianceMirror`（`//roost:mirror` DTO），带写答复的版本作 `MinVersion`；alliance 的成员变化通知（`alliance.member_notice`）由 game 接收、推 `GuildNoticePush`（10104）。alliance 新增路由方法 `ClaimReward` / `ReleaseReward`、错误码 `alliance_reward`（100042）、原型缺省的奖励配置 `alliance.reward_item_id` / `reward_count` / `reward_period`，运维命令 `alliance.stop_founding`（`LeaveRPCQueue("alliance.Found")`，缩容第一步），`deploy/dev/second-alliance.sh` 起第二个实例。删除 game 侧的 `Guild` 实体与 `GuildDao`、`join_guild` / `found_guild` / `guild_info` / `player_guild` handler、`guild_ids`（发号移到服务）、GM `gm.guild.info` / `gm.guild.join`（改用 alliance 的 `alliance.info` / `alliance.guard`），错误码 `guild_name` / `guild_exists` / `guild_full`（改答 `alliance_*`）；新增 `guild_moved`（100024）、`guild_pending`（100025）。**存储格式**：`PlayerDao.guild_id` 改为 `nopersist,sync` 显示字段（登录时从 Mirror 填），`guild` 集合不再使用；按未上线规则不迁移旧公会数据，**升级需清空公会数据**（`guild` 集合与 Player 文档里的 `guild_id` 不再读取）。真实依赖用例 `TestGuildIDsRealMongo*` 删除，`scripts/test-demo-generated.sh` 改跑 `TestStopFoundingSendsNewAlliancesToTheOtherInstances`。剩余边界。
- 修复（生成器）：**同一工程里不装 `remote_entity` 的服务，dataengine 也被打开 Remote 投影**，起服报 `dataengine mod: capability "remote_entity" not found`。bootstrap 按整个工程的 Mod 判断 `WithRemoteProjection(true)`，只读 Mirror 的服务（或不碰 Remote 的服务）与装了 remote_entity 的服务同在一个工程时必然起不来；改为按本服务自己的 Mod 判断（shared_mods 里的 dataengine 仍按全工程）。阶段 4 的 game 第一次真起进程时撞到；回归 `TestDataEngineRemoteProjectionFollowsTheServicesOwnRemoteEntity`。
- 修复（生成器）：**doctor 核对停机窗口时没有计入只读 Mirror 的 5s 预算**（阶段 2 引入 `remote_mirror` 时）。生成器的计划算了 `remote_entity.mirror.shutdown_timeout`，doctor 按配置复核时却把 Mirror 当作“声明了 0s”，比计划少 5s，差一秒盖不住的 `total_timeout` 被判 OK；现在按配置读这个键（缺省 5s，非正值报错）。回归 `TestDoctorCountsTheMirrorStopBudget`。
- 修复：**实体服务停机窗口里，路由 RPC 答成“结果未知”；同一服务两个实例同时起服时，一个在 `Service.Init` 建 effect 消费者超时退出**（联盟服务两实例冒烟的两条观察）。① 停机：生成的 owner Mod 的 `Stop` 是空操作，handler 一直挂到 nats Mod 停止；App 按依赖逆序先停 Nest、`remote_entity`，中间到达的请求进了已停的 Nest，`nest.ErrNestStopped` 原样答成 `CodeInternal`，调用方只能按结果未知处理。`infra/network/bus` 新增 `(*Bus).WithdrawRpc(ctx, methods...)`（经 `bus.RPCWithdrawer` 断言取得）：关准入（之后的请求答 `errcode.CodeRetryable`、不进 handler）→ 轻量 RPC 排空并退掉队列组与实例主题订阅（之后得到 no responders）、JetStream RPC 停掉服务级 consumer（实例 consumer 留到 Bus 停止，期间答 `CodeRetryable`）→ 在 ctx 内等已进 handler 的请求答复完，超时返回 ctx 错误、可重试；撤下后不能重新注册。驱动的核心订阅实现 `DrainContext`（`fnats.DrainSubscription`）。（本条原先让生成的 owner Mod 在 `StopWithContext` 里调它；已由本节最上面一条“App 停机第一步关外部输入”取代，生成模板里的这段已删除。）真实冒烟（私有 3 节点 NATS，SIGINT 一个 alliance 实例时持续发 Info / Found）：修前 8 次每次 216～5017 个请求答 internal，修后 22 次没有 internal；剩下的窗口（集群里退订兴趣传播完之前，经别的节点转来的请求会被丢、超时）。② 起服：同一个 durable 由多个实例同时建立时，JetStream 集群可能只回答其中一个，另一个等满 nats.go 的 API 缺省期限 5s 报 `context deadline exceeded`，而消费者其实已经建好。驱动 `JetStreamClient.Subscribe` 建消费者改为单次 2s、调用方 ctx 还没结束时用同一配置重发（`CreateOrUpdate` 幂等），最多 4 次，计 `nats.jetstream.consumer_create_retry.total` 并记 WARN；配置冲突等其他错误不重发。冒烟修前 8 次里 2 次 Init 失败，修后 22 次 0 次、其中多次日志里看到重发后成功。全部用 durable 的 JetStream 消费者（effect、服务级 RPC、saga 步骤）都走这条路径。
- 新增：game-demo 的联盟服务骨架（联盟服务方案阶段 3，方案 §7）。新业务服务 `alliance` 独占 `Alliance`（`preload=startup`：起服预加载并登记路由）、`AllianceMember`（按需冷加载）（Remote 托管、`service=alliance`）与每实例一个的 `AllianceShard`；写走 `internal/rpc/alliance`：对已有实体的写与权威读、实例之间的守卫与收尾调用都标 `//roost:rpc route`（路由键是完整 Entity ID `target`，由 `AllianceTarget` / `GuardTarget` 给出），建盟 `Found` 不标、走队列组随机路由，回执锚在发起者的 `AllianceMember` 上（“RequestID → 联盟 ID”），重发落到别的实例也不建第二个联盟；联盟 ID 由一个 Mongo 计数器发号，不编码实例。请求回执与改动同事务、业务拒绝也回放；一人一盟同实例一笔多实体事务，守卫不存在时由调用方实例本地新建、认领的原子 CAS 只留一个 owner，输的一方改走两步（预约 → 加成员 → effect 确认，期限到按联盟 `Settle` 收尾）；成员变化 effect 尽力通知原服；运维命令 `alliance.transfer`（实体 ID 列表或数量，逐个 `TransferRemoteOwnership`，有未决预约的守卫报 pending）；人数上限 `alliance.max_members` 缺省 100、硬上限 500，没有路由配置键。**现有公会与 game 行为不变**（game 不调用新服务），dev-run 多起一个 alliance 进程（共十一个，ops 9110，dev 配置用自己的 WAL 目录 `data/wal/alliance`）；生产 compose 按服务名编 sid，game 由 1003 变为 1004，活动组文件随之更新。
- 修复（生成器）：`deploy/dev/second-game.sh`、活动组文件与停机预算里的“游戏服务”改取 `access.player.service`，不再取名字最靠前的业务服务；拥有实体 kind 的服务，`shutdown.total_timeout` 刷新与 doctor 也计入归属 handler Mod。
- 修复：**`roost generate` 与 `go generate ./...` 互相改写工程 rpc 生成文件头**。`roost add rpc` 的接口文件写 `//go:generate … servicerpc -dir .`，`roost generate` 却以 `-dir ./internal/rpc/<name>` 运行并把它写进生成文件头，两条命令轮流改写 `<name>_rpc_gen.go` / `_rpc_assembly_gen.go`：跑过 `go generate ./...` 的工程 porcelain 不干净，之后 `roost generate --check` 报过期。现在 `roost generate` 在 rpc 包目录里以 `-dir .` 运行，与 `//go:generate` 相同。联盟服务阶段 2 在新生成工程上核对 porcelain 时发现。

- 新增：Remote 实体归属守卫（联盟服务方案阶段 1 ①）。`coreremote.Config.ForeignKinds` / `wiring/remoteentity.WithForeignKinds(kinds...)` 声明“归属于别的服务”的 Remote 托管 kind，本进程对它们的写准入（`PrepareRemoteWriteBatch`）与所有权操作（`ClaimRemoteOwnership`、进出共享模式、`TransferRemoteOwnership`）在读写任何所有权记录之前返回新哨兵 `entity.ErrRemoteKindNotOwned`（包裹 `ErrRemoteWriteCapabilityDisabled`，不可重试），计 `remote_entity.foreign_kind_rejected_total`；别的服务的进程先写一个新实体不再把它认领走。Mod Init 校验每个 kind 都是已注册的 Remote 托管 kind。读所有权与快照不受影响；不传时行为逐字不变。见 [REMOTE_ENTITY“实体归属守卫”](docs/framework/REMOTE_ENTITY.md#实体归属守卫)。
- 测试：Remote 实体 handler 里 `Emit` / `EmitStart` 的真实依赖端到端（联盟服务方案阶段 1 ④，`remoteflow` 的 `TestGeneratedRemoteHandlerEmitsEffectsWithTheRemoteWrite`，随 `scripts/test-remote-generated.sh` 运行）：effect 与 Remote 写在同一条提交记录里投影、各发布一次，声明 memory 的 handler 升到 strict 同样成立，handler 失败时两者都不提交。私有依赖（`scripts/mirror-local.sh`）上首跑即通过，没有发现缺陷；生产代码未改。见 [REMOTE_ENTITY“存储事务”](docs/framework/REMOTE_ENTITY.md#存储事务)。
- 新增：只读进程的 Nest 快照来源接到 Mirror（联盟服务方案阶段 1 ③）。wiring 的 Nest Mod 在没有 `remote_entity` 写 Manager、而装了只读 `RemoteMirrorMod`（`mods.ModRemoteMirror`）时，用新的 `nest.MirrorSnapshotResolver(reader)` 作 `RemoteViewRef` 预取的快照来源；此前只读进程里这类请求报 `Remote Entity snapshot reader is not configured`。读取规则与经 Manager 时共用一份（Monotonic 按 `MinVersion` 回源一次等）；装了写 Manager 的进程与业务自给 resolver 的行为不变。见 [guide/05“调度与失败边界”](docs/framework/guide/05-remote-mirror.md)。
- 新增：**路由 RPC 与 Redis 路由登记**（联盟服务方案阶段 1 ② 与 1R：实体服务多实例时，某个实体归哪个实例只由 Remote 的持久所有权记录决定，owner 在 Redis 登记带过期的路由提示，调用方按它找 owner、找错了由服务端改投）。`infra/network/servicerpc`：查找接口 `RouteResolver` 与 `(*BusClient).CallRoutedChecked(ctx, resolver, entityID, method, req, resp, fallback)`（路由键是完整 Entity ID；本客户端路由缓存 30s、LRU 65536 → 查找接口；服务端答复改投时改缓存并改投一次；no responders 后删缓存、重新查找一次，查到别的 sid 才再发；没有 owner 时答 `servicerpc.EntityNotFound`、不发请求；不做负缓存），服务端答复 `servicerpc.Redirect` / `servicerpc.Retryable`，四类答复判定 `servicerpc.Classify`（成功 / 业务拒绝 / 可重试未执行 / 结果未知），新框架码 `errcode.CodeRetryable = 4`、`errcode.CodeRedirect = 5`。`framework/remoteentity`：`Config.RouteKinds` 的独占实体在写准入、认领、前置检查冷加载与预加载之后登记 `<snapshot_l2_key_prefix>:remote_entity:route:<ID>` = `<sid>:<MarkerEpoch>`（TTL 30s，每 10s 按 1000 个一批 pipeline 续期），转移出去、失去所有权与正常停机时按值删除，kill -9 靠过期；登记 / 续期 / 删除三个 Lua 脚本按值比较（迟到的旧 owner 盖不掉、续不长、删不掉新 owner 的登记，续期不重建键）；Redis 失败只记指标、不影响写准入，查找回退读所有权记录（`RouteLookup`）。`Manager.ServeRoutedRequest` 是服务端前置检查（没有所有权记录答不存在、不认领；owner 是本 sid 就冷加载并登记；是别人返回它），`Manager.PreloadOwnedEntities` 是起服预加载（`_remote_entity_meta` 新增 `{_owner_sid: 1}` 索引，由 `EnsureRemoteStorage` 建；按 owner 与 kind 枚举，只加载、不写，枚举失败启动失败，单个失败跳过）。`wiring/remoteentity`：`WithRouteKinds` / `WithPreloadKinds`（ModOption，Init 校验一次，不是 YAML 键）、`RouteSource(registry)`（能力 `mods.ModRemoteRoute`，owner 进程由 `RemoteEntityMod`、只读进程由装了 mongo 的 `RemoteMirrorMod` 提供，Mirror 经新的只读 `coreremote.MongoOwnershipReader` 读所有权记录）、服务端前置检查 `RPCRouteCheck(ctx, owners, localSID, id)`、Remote 写错误到答复的映射 `RPCWriteAnswer`、预加载 Mod `NewRemotePreloadMod()`（`remote_entity.preload`，在 `remote_entity` / `nest` / 可选 `dataengine` 之后同步跑完；声明了预加载 kind 却没装它时配置检查报错）。`infra/network/bus`：缩容入口 `(*Bus).LeaveRPCQueue(method)`（经 `bus.RPCQueueLeaver` 断言取得）让本实例退出这个方法的服务级队列组，实例主题照常；只支持轻量 RPC（JetStream 返回 `bus.ErrRPCQueueLeaveUnsupported`）。`infra/storage/redis.IPipeline` 新增 `Eval`（返回 `*FutureAny`），自己实现 `IPipeline` 的替身要补这个方法。新指标 `remote_entity.route_{register,renew,delete,lookup,lookup_fallback}_total`、`remote_entity.preload_total`、`servicerpc_route_{lookup,redirect,relookup}_total`。没声明登记 / 预加载 kind 的工程行为不变。见 [guide/09“路由 RPC 与改投”](docs/framework/guide/09-services.md#2a-路由-rpc-与改投)、[REMOTE_ENTITY“路由登记”](docs/framework/REMOTE_ENTITY.md#路由登记)。
- 新增：**`//roost:rpc route` / `route=<param>`：发往实体 owner 的工程 rpc，与实体注解 `preload=startup`**（联盟服务方案 2026-11-04 路由决定，第 4 节 2R；维护者“按推荐”）。方法级标记，标在对已有实体的方法上；路由键缺省是名为 `target` 的 `int64` 参数，取完整 Entity ID（kind 在 ID 里），别的参数写 `route=<param>`。参数必须是 `int64`，同一个方法不能同时标 route 与 `affinity=`。路由是方法级策略：一个服务可以同时有 route、`affinity=` 与不标的方法，各走各的路径；标了 route 的方法要求拥有该 rpc 的服务托管至少一个 Remote 实体 kind（`//roost:entity remote=managed service=<owner>`），否则 `roost generate` 在跑生成器之前拒绝；不标 route 的 rpc（例如 mail）不受影响。创建类方法不标，照旧经 NATS 队列组随机路由。响应结构体带 `RedirectSid` 并实现 `RedirectSID()`，生成的 handler 把服务实现返回的 `servicerpc.Redirect` 的 owner 写进响应。生成的客户端经 `servicerpc.(*BusClient).CallRoutedChecked` 发往 owner（`NewBusClient` 多一个 `servicerpc.RouteResolver` 参数，只有带 route 方法的服务才有；有 `affinity=` 方法的再带 discovery），ClientMod 经 `wiring/remoteentity.RouteSource` 取它；包里新增 `RouteChecker`，`RegisterHandlers` 要求服务实现 `CheckRoute`，route 方法的 handler 先做服务端前置检查。调用 route 方法的服务要有 `remote_entity` 或 `remote_mirror`，否则 `roost generate` 拒绝。实体注解 `preload=startup` 声明归属服务起服预加载这个 kind，取值只有 `startup`，只能写在 `remote=managed` 且声明了 `service=` 的实体上，否则生成期报错；`internal/registry/ownership_gen.go` 新增 `RouteKinds(service)`（本服务拥有的 Remote 托管 kind，实体加载后登记路由）与 `PreloadKinds(service)`，bootstrap 给归属服务的 remote_entity 加 `WithRouteKinds` / `WithPreloadKinds`，有预加载 kind 的服务装 `NewRemotePreloadMod()`。`roost add rpc -entity-service`：骨架 `Apply` / `Result` 标 `route`（`target` 是完整 Entity ID），`Service.CheckRoute` 调 `RPCRouteCheck`，owner Mod 依赖 nats / nest / remote_entity 并经 `OptionalDependsOn` 排在起服预加载之后、Start 时把 Remote Manager 与 sid 交给服务；拥有者还没托管 Remote 实体 kind 时拒绝（**行为变化**：此前只要求带 Nest）。`shard=` 生成期报“已移除”（参数是编码槽位的业务号，不能原样改成 `route=`）；生成的 `callBySlot`、`NewBusClient` 的槽位表参数、ClientMod 的 `<service_type>.slots` / `.shards` 配置与 doctor 的 `rpc-slots:<rpc>` 一并删除。
- 修复：**`roost add rpc -entity-service` 生成的 `Result` 永远得不到答复**（阶段 2 第 4 项引入）。骨架把结果命名为 `code`，导出成响应字段 `Code`，与响应封套内嵌的 `Code` 同名：Go 能编译，msgpack 在第一次编解码时报 `rpcResultResponse already has field=Code`。骨架的结果改名 `outcome`；servicerpc 生成期拒绝导出后与封套字段（`Code` / `Reason`，route 方法还有 `RedirectSid`）同名的结果，以及导出后同名的两个参数或两个结果，报错写明改哪个名字。已经用旧骨架生成的工程重新生成时报这条错，把 `code` 改名即可。

- 新增：**`roost add rpc -entity-service`**（联盟服务方案阶段 2 第 4 项）：拥有者是独占实体的服务时，骨架写成写契约——写方法带 `requestID` 与调用者身份（`callerID`、`callerSID`），`Result(target, requestID)` 按 RequestID 查结局，`HandleBudget` 是接收端自己的处理预算；写的错误经 `wiring/remoteentity.RPCWriteAnswer` 转成框架答复（`errcode.CodeRetryable` / `CodeRedirect`，结果未知原样返回），调用方用 `servicerpc.Classify` 分四类，不再由工程分配额外错误码；owner Mod 依赖 `nest`，Nest（框架保证 DataEngine 恢复已完成）启动后才在总线上接请求。拥有者没有 Nest 时拒绝。请求回执的实体字段属于服务骨架（方案阶段 3），不由这个选项生成。见 [PROJECT_GENERATOR §6.x](codegen/docs/PROJECT_GENERATOR.zh-CN.md#6x-本工程自己的跨进程服务roost-add-rpc)。

- 新增：**生成器 Mod 目录加 `remote_mirror`**（联盟服务方案阶段 2 第 3 项）：只读进程装 `wiring/remoteentity.NewRemoteMirrorMod`，依赖 redis / mongo / syncbus 自动带上，配置段来自 Mirror Mod 自己的声明（`kitconfig_gen.go` 新增 `remote_mirror` 组），停机预算按 `remote_entity.mirror.shutdown_timeout`（生成 5s）计入 `shutdown.total_timeout`。与 `remote_entity` 装在同一个服务时 `roost.yaml` 校验拒绝。`remote-runtime` 检查不再把声明了 `service=` 的 kind 算进“没有 remote_entity 的服务写不了”的提示。带 Nest 的只读进程由 Nest Mod 自动接上 Mirror 快照来源（阶段 1），生成器不另外生成接线。

- 新增：**实体归属服务 `//roost:entity service=<name>`**（联盟服务方案阶段 2 第 1 项）。归属只在实体标记上声明一次，取值必须是 `roost.yaml` 声明的、带 Nest 的业务服务（`remote=managed` 时还要有 `remote_entity`），写错时 `roost generate` 报出实体与服务名。声明之后锁住这个 kind 的 handler 只在归属服务的 Nest 引擎上注册：生成的 handler 文件给出 `Register<File>NestHandlersOn(mgr)`，新生成物 `internal/registry/ownership_gen.go` 按服务列出它们并给出 `NewOwnedNestHandlersMod` / `ForeignKinds`，bootstrap 只给归属服务装这个 Mod；`roost add lifecycle` 缺省落到归属服务；doctor 新增 `entity-owner` 项，报告别的服务的代码构造了归属 kind 的 Sender。一个 handler 锁住两个服务的 kind、同一文件里归属不一致、同一实体包里两个服务时生成期拒绝。改了 `service=` 先 `roost project sync` 再 `roost generate`（不一致时 generate 拒绝并给出命令）。未声明的 kind 保持原行为。有 Remote 托管 kind 声明归属时，每个装 `remote_entity` 的服务的 RemoteEntityMod 带上 `kitremoteentity.WithForeignKinds(registry.ForeignKinds("<service>")...)`（阶段 1 的外来 kind 守卫，认领与写许可前以 `entity.ErrRemoteKindNotOwned` 拒绝）；`ForeignKinds` 只列 Remote 托管 kind，本地 kind 的 `service=` 只影响 handler 注册。见 [impl/12 §2G](docs/framework/impl/12-codegen.md#2g-实体归属服务service)。

- 新增：Interest 按 LOD 层换整套同步视图（`framework/sync/entitysync/policy`）。空间视野看见的目标按视野当前的 LOD 层与距离档取视图，`SetObserverView` / `SetSpatialView` / 重新 `Enter` 换层（半径不变也一样）后按新层的映射重给整个可见集，拉远后最近一圈也能整体换成战略视图（位置 / 阵营 / 图标），拉回恢复近景；同一目标的多来源沿用 `selectedProfile` 的优先级与字段包含选择。配了 `ViewSets` 时每层每档的视图都要声明，缺一个拒绝构造并指出层与档。`BlockLayer` 零值改为跟随视野当前层的 0 档。块预算与 `MaxVisible` 不分层（按 `MaxLeaveRadius` / 每个视野封顶），没有每层单独的 `MaxVisible`。缺省映射与只看档的映射行为不变：只配 `Bands` 或停在层 0 的工程帧逐字节相同，只换层不出帧。见 [guide/04-sync“视野参数”](docs/framework/guide/04-sync.md)。
- 变更：`InterestConfig.BandLayer` 由 `func(band int) entity.SyncProfile` 改为 `func(level, band int) entity.SyncProfile`，`DefaultBandProfile(band)` 改为 `DefaultBandProfile(level, band)`（忽略 level）。改法：原映射只看档的，签名加一个忽略的参数即可，`func(band int) …` → `func(_, band int) …`，`DefaultBandProfile(band)` → `DefaultBandProfile(level, band)`；要按层换视图的，按 `level` 分支返回。项目未上线，不保留旧签名。

- 文档一致性整理（只改文档）：修复指向已删除 DESIGN-TODO 小节的断链；十份玩法手册游戏接入表与 roost-genre skill 的场景数按脚本计数断言收进公共 Robot（例如派对房间 19 条 = 18 条业务 + 1 条 Robot），skill 命令序列补上 Robot 安装一步并修正 MOBA 的夹具位置；DAO 持久键说法跟上 v1.40.0 的必填 `store` 键收敛已由维护者决定、已修复或已在 2026-11-02 Linux 续报复跑的条目；已发布功能去掉“未发版”标注。

- 修复：**Remote 多个进程交替写同一实体时，落后的进程永久写不进去，或在 outbox 代发后覆盖别的进程的修改。** 写准入发现本地副本落后于权威时调 loader“从后端加载”，正式 loader（`ManagerAccess.LoadRemoteEntity` 即 `Get`）内存命中返回的仍是那份旧实例，重载是空操作，之后每一笔写都报 `state version conflict: … loaded version 1, authority 3`；独占模式下退出共享、所有权转走又转回后同样如此（转回且期间无人写时报 `writer fenced: state=fenced`）。另外每个进程的 outbox 协调者扫描共享 outbox 里的全部事务，代发别的进程的提交时把版本推进到本进程那份没有该修改的实例上，下一笔整文档写会丢掉别的进程的修改。现在写准入在取得写许可后，本地实例落后于权威或停在 `Fenced` 就先仅内存卸载（复用持久拒绝后的 `UnloadRemoteEntity` 路径，经业务池执行，卸载没完成返回可重试的 `entity.ErrRemoteEntityReloading`）再从权威加载；outbox 确认只落到这笔提交的写者实例上（LockFence 相同、版本是 Base / Next）。事务外独立删档持有实体锁，带新的 `entity.WithRemoteWriteTargetHeld`，遇到落后实例按版本冲突拒绝、不在删档中途换实例。新指标 `remote_entity.stale_reload_total`、`remote_entity.foreign_ack_skipped_total`；`entity.ErrRemoteEntityReloading` 的文本由 “rejected instance is being unloaded…” 改为 “local instance is being unloaded…”（哨兵与 `errors.Is` 不变）。无缝大世界原型端到端（Team 由 sid 1000 建立、sid 1004 写两次、sid 1000 再写）发现；长期没暴露是因为测试 loader 与正式实现一样返回内存实例，而现有用例没有“两个进程交替写同一共享实体并提交”的场景。见 [REMOTE_ENTITY“多写者：本地副本与权威”](docs/framework/REMOTE_ENTITY.md#多写者本地副本与权威)。

- 修复：**MMORPG 多地图 TCP 验收 `scripts/test-mmorpg-scenes.sh` 自 v1.35.0 起一直失败，现已恢复并纳入 pretag。** v1.35.0（`cfe682bb`）把 DAO 同步载荷从 BSON 换成有类型 PB 补丁，夹具客户端仍用 `bson.Unmarshal` 解，首个全量帧即报 `invalid document length`；现改为按对象保留快照，用生成的 `UnmarshalSyncPlayerDao` / `ApplySyncPlayerDao` 合并后读 `Values()`，并校验命名空间与编码号，切图、held 重试、旧 epoch、重连与字段隐私断言不变（把 near 视图换成完整视图时隐私断言照常变红）。没被发现是因为它不叫 `*-generated.sh`，既不在 pretag 列表里，也不在根包 `TestGeneratedScriptsAreInPretag` 的检查范围内；现在该检查同时覆盖玩法接入手册点名的 `scripts/test-*.sh`，需外部依赖的 `test-mmorpg-cross-sid.sh` 登记豁免。2026-11-04 复跑手册验收入口时发现；生产代码与协议未改。

## [v1.40.1] - 2026-11-02

- 修复真实验收夹具（RV-20261102-04～07）：NATS 关闭方法表补齐日志客户端；SLG 分阶段核对创建、初始化、奖励三笔 WAL；慢快照客户端发送真实心跳，空闲期限收紧为 2 秒；etcd 冻结先等待内核停止事件再执行超时验证。生产语义未改，修后 macOS 真实链路和 race 通过，Linux 原样本与未闭环边界保留，见复核记录。

## [v1.40.0] - 2026-11-02

- 生成 DAO 的标量/顶层完整替换使用事务 `FullMask`，仅嵌套子项维护持久路径树；保留父字段覆盖、revision、回滚与冻结语义。需配套本次 core（新增 `nest.MarkPersistField`）和生成器重新生成；WAL codec、Mongo 持久级别和 Sync PB 不变。
- DAO 与嵌套生成字段统一必填 `store` tag（如 `store:"1"`），定义不再接受 `bson`；支持数字短键与稳定字母键，不自动改已有物理键或 PB 字段号。生成前拒绝缺失/重复/非法键，重新生成按字段身份报告 tag 变化，包含同类型字段交换键、omitempty、嵌套与非持久字段。显式改已有键须提升业务 `schema=` 并离线处理数据；字符串字段选择/Values 字典键跟随存储名。见 [tag 手册](codegen/docs/TAGS.zh-CN.md)与[持久化对照](docs/performance/DATAENGINE-PERSIST-PATHS.md)。

- 补齐 39 组正式 Nest/WAL/Mongo 性能对照（216 万次业务事务），保留 strict 长尾与 pipelined 高压波动；尚未证明稳定的端到端 TPS 提升。新增可复跑脚本，升级步骤和验证边界见 v1.40.0 发布说明。

## [v1.39.0] - 2026-11-02

- 修复 RV-20261102-03：全 nopersist DAO 按字段形状生成持久路径局部变量，避免空分支生成物编译失败；正式心跳和 Sync 双模式生成验收通过，有持久字段的生成输出不变。

- 修正 RV-20261102-02：DataEngine 正式压测的初始版本期望统一使用创建＋初始化两笔提交的 `seededVersion`，补齐失败实际值；v1.38.0 与本轮源码均已复现旧断言失败，不涉及生产数据修复。

- 普通 Mongo DAO 持久化使用 setter 记录递归路径，支持嵌套 struct/map/list 的 BSON `$set`/`$unset`，事务内合并并冻结最终值；空容器、结构替换、密集修改及 4096 节点预算回退完整字段。已通过真实 Mongo 集合前后对照、三种持久策略各 10 万次多实体请求（约 1000 TPS、零拒绝/失败、最终排空与数据核对）。需配套 core 与生成器重生成；Remote 信封、WAL codec、Sync PB 不变。见[实现与验证](docs/framework/DATAENGINE-INCREMENTAL-PERSISTENCE.md)、[微基准](docs/performance/DATAENGINE-PERSIST-PATHS.md)。
- 修复 RV-20261102-01：Patch 在 WAL 准入前拒绝重复或父子重叠的 Set/Unset 路径，避免把 Mongo 无法应用的更新持久化。

## [v1.38.0] - 2026-11-02

- 默认生成 self_sync 改为 setter 记录变化路径：支持嵌套 struct/map/list 的类型化 PB 递归补丁，以及 list 按索引赋值；不再完整快照解码比较。变化随事务回滚、内容成功结算按版本确认，超出 4096 节点预算回退整体替换。Go/C#/native 配套原子 Apply。DAO `sync_format=3`，服务端/proto/客户端须重生成并重连，不兼容旧载荷；`.Values()` 返回 map 与 error。持久 BSON/WAL 不变。见[同步协议](docs/framework/DAO-SYNC-PROTOBUF.md)与[微基准](docs/performance/DAO-COLLECTION-SYNC.md)。

- 标准 Nest endpoint 分离为手写 Controller 入口与 `*_endpoint_gen.go` 自动转交；`//roost:endpoint nest=<Handler>` 是对应关系的唯一声明，generate / --changed / --check 均接入。保留手写校验与授权，拒绝覆盖无生成头的同名文件，只清理已撤销声明的生成文件；领域结果映射和 lifecycle 仍由业务维护。生成工程真实 TCP + Sync、手写授权、重生成无漂移与冲突/退役回归通过，存储为替身。

- `roost add endpoint` 支持按本工程协议类型转交 PB 请求指针、直接返回唯一 PB 响应指针，无需新增 tag 或手写逐字段转换。认证玩家目标、Nest 业务时间与统一错误映射保持不变；空响应返回内部错误，不代表事务回滚。既有手写 endpoint 不自动覆盖。用法与验收入口见 [命令参考](codegen/docs/CODEGEN_REFERENCE.zh-CN.md#pb-请求与响应直接接入-nest)。

- 新增 [Roost 标记与字段 tag 手册](codegen/docs/TAGS.zh-CN.md)，集中说明各生成器的声明位置、默认值与组合边界，区分 DAO / Entity 同名 tag、Remote 发布视图与请求预取、PB 与 RPC；补齐文档中的 Nest pipelined 选项。仅文档调整。

- DAO 字段支持 `remoteview:"public,member"`：同包生成只读 Snapshot、递归深拷贝投影、独立 scope/字段形状 schema 和 BSON codec；Remote Entity 自动注册解码器、按事务 mask 将相关投影纳入既有 commit/outbox，实体删除时失效全部视图。只支持持久 Mongo DAO 顶层字段，不自动授权或兼容旧快照。需使用本次 core 与生成器重新生成 DAO 和 Entity；客户端 EntitySync 的 PB 不变。声明、升级边界和验证入口见 [Remote 指南 §6](docs/framework/guide/05-remote-mirror.md)，SLG/MMORPG skill 同步更新。 已通过生成消费工程、旧 schema 拒绝、相关六包 race、全仓编译及两类玩法缺省生成验收；本轮没有真实存储/跨机验收。

- Nest Remote View 请求按 DTO 声明独立生成预取声明和访问器，可放在 `game/requests` 共用包，由 handler、异步 Sender、同步 Sender 共用；修复请求类型必须留在 handler 包而 Sender 无法引用的接线缺口。重生成会移除旧 handler 文件中的访问器，统一落在 `<source>_remote_nest_gen.go`；tag 表达式引用请求字段统一使用 `req`。运行时仍由 I/O 池预取、业务池读快照，不改变 Remote 写权限或持久语义。SLG / MMORPG 游戏 skill 与 [Remote 指南](docs/framework/guide/05-remote-mirror.md) 同步更新。 已通过生成器/Nest race、跨包生成消费工程实跑（race、count=2）和 SLG/MMORPG 缺省生成验收；Remote 快照使用 resolver 替身，未新增真实存储或性能验收。


## [v1.37.1] - 2026-11-01

- 修复 RV-20261101-09：DataEngine 获得回放执行权后复查 fatal，拒绝已经排队的 Flush 和直接 ReplayPass 在致命冲突后再次调用存储；当轮成功前缀确认与临时错误重试语义不变。

- 修复 RV-20261101-07：Sync 发送成功后内容批量结算失败，相关存活订阅恢复全量并保留线上帧时钟，避免健康实体下一帧使用失效增量基线。
- 修复 RV-20261101-08：Native C# 客户端的错误、请求、推送与校时回调统一遵守销毁边界；解析器或前一观察者 Dispose 后不再继续业务通知。两项红绿证据和验证范围见 核心执行边界审查。

- 修复 RV-20261101-06：GameClient 状态、重连、未处理推送及请求结果统一逐订阅者检查销毁状态；实体重置或解析回调中 Dispose 后不再继续业务通知，见 [客户端生命周期约束](client/README.md#gameclient-回调与销毁边界)。

- 修复 RV-20261101-04：C# 心跳使用独立单槽位，避免业务容量满导致健康连接断开；业务容量与真正心跳超时语义不变，见 [客户端说明](client/README.md)。
- 修复 RV-20261101-05：失败创建检查既有回执 payload 修改代次，包含同值和嵌套写入；外层吞错仍使事务回滚，见 [Nest 实现契约](docs/framework/impl/02-nest-entity.md)。

## [v1.37.0] - 2026-11-01

- 修复 RV-20261101-01：失败创建检测已有 DAO 再次登记，外部持久副作用使整个 Nest 事务回滚；新增红绿回归，记录见 Nest 实现篇。
- 修复 RV-20261101-02：Saga 终态等待绑定 Lifecycle，并补查登记间隙；换轮返回 ErrLifecycleChanged，不把旧高版本成功当作本轮结果。
- 修复 RV-20261101-03：Native 心跳选包与取号跟请求准入同锁，防止序号倒序被 Gate 断开；新增并发准入回环验证。
- FPS 表现链路：物理 viewer 接入正式自适应插值；C# / C++ 插值播放头限制在实际已显示样本范围，长暂停恢复后仍可插值，不被虚假的未来播放时间卡住。

- Gate 增加鉴权后的 RCN1 校时探针与可选有界 socket 写出诊断；C# / native / Unity 复用正式请求生命周期，默认不自动探测。
- 客户端增加单调网络时钟估计、可配置有界表现插值、输入预测历史与 Apply/Present 诊断；物理 viewer 接入正式预测历史，保留最新输入邮箱语义。
- EntitySync 增加默认关闭的逐连接状态发送软预算、独立发送优先级与等待公平性；完整 subject 发送，删除放行，被挡增量恢复当前 Full，不改变 handler 级 on_change 或持久化契约。接入及验证见 [网络体验](docs/framework/NETWORK-EXPERIENCE.md)。

## [v1.36.0] - 2026-11-01

- Unity 增加可构建 UPM 包、平台插件导入、主线程 Driver 与完整 PB/EntitySync/Lockstep 示例；实际验证 macOS ARM64 Editor、Mono 与 IL2CPP Player，提供客户端容量和 TCP 故障复跑入口。移动设备及其他引擎另行验收。
- 修复真实 Gate 验收记录器隐藏 MongoStore 批量投影能力造成的积压，保留能力回归与修前失败证据；同配置 100/s 两轮短测排空通过，未降低 WAL/Mongo 持久等级。

- Native 客户端补齐 Lockstep 输入/哈希/追帧/分块快照恢复与场景时间域；提供无异常 C ABI，Unity 绑定 native 状态机，消费线程执行模拟。
- Native 增加 PB/Lockstep 通知、取消和结构化请求结果、单请求期限、独立心跳超时、typed PB 路由及可选有界退避重连；新票据由业务提供，不重放请求。网络 ABI 升至 2，库/头文件/托管绑定必须一起更新。
- 新增可选 Protobuf 视图 C ABI 与 CMake 安装包；UE 等宿主可取得原子应用增量后的完整 PB。平台设备验证仍按 native 手册分别记录。

- Robot 增加有界 SyncProbe，按 Full/Delta/Remove 记录应用延迟、超时、取消、容量拒绝与最慢样本，接入 Runner 和控制面报告。
- 13 类玩法 Robot 补齐既有业务的对局/经营闭环与结算重试；测试 DAO 快照遵守实体锁，MMORPG 网络测试时钟改为原子推进。
- 新增真实账号/Gate/PB/心跳/strict WAL/Mongo 热点诊断脚本，保留欠载和一致性证据；不等同于生产容量或进程崩溃恢复。
- 修复旧 Sync 业务基准已删除的 Moved/缺失 CloseSessions 调用，并改用正式 PB 字段解码；移动事实经 Nest Guard 提交。默认 GOMAXPROCS 改为 0。

## [v1.35.0] - 2026-11-01

- 真实联合验收：正式 account Redis Stores/NATS RPC 签发并校验会话，C# 与 C++ 经 Gate/PB/Nest/双实体 WAL/Mongo/EntitySync 完成 full/delta/remove/reconnect；验证账号对象重建、WAL 重开、事务重复投影与生成 DAO 冷水合。身份签发器仍为测试 HMAC，未覆盖进程崩溃、第三方登录平台、跨机或容量。

- Robot 增加按运行隔离的逐消息请求结果、延迟分位数/最慢样本和 TCP socket 字节；业务可用 CallChecked 将拒绝与协议成功分开，生成 Robot 与控制面报告接入。历史报告深拷贝，调用方不能改写保留证据。
- 合作 Roguelike 新增双客户端三关/领奖/重连/授权视图整局；MOBA KCP 扩至终态、正式 Nest 幂等结算和客户端 PB 资产核对。13 类生成矩阵当前 181 条；真实账号、Gate、EntitySync、持久化与部署容量边界仍分别记录。

- 九类既有玩法新增独立业务 PB、公共 Robot 两步命令/重试/重连/拒绝路径与最终 DAO 检查；MOBA 的真实 KCP 追帧验收改用公共 LockstepBot，生成可复用 loadtest 接线。玩法 skill 与生成脚本同步，替身鉴权/存储不代表生产容量验收。

- 新生成工程最低 core 提升到 v1.35.0，CLI 与 runtime 配套使用；新增 PB DAO/Robot API 不能配到 v1.34.2 或更早运行库。
- Robot：arrival-rate 增加 MaxConcurrent（默认 1024）、调度丢拍/容量拒绝/身份分配失败统计与 drop_rate 门禁；启动部分失败先取消已启动机器人，Stop 等调度器和清理全部结束，Runner 明确一次性使用。
- Robot 报告保留小数毫秒，修复亚毫秒超标被截断通过；加入运行配置、构建环境与本进程 CPU/RSS/采样堆/goroutine。demo 压测入口开放 executor/rate/ramp/seed/report 参数。
- 业务 PB 同步生成 loadtest/protocol 注册表，直接复用公共 Robot codec；player-tcp 传输收敛到 robot/transport，生成 demo 委托公共实现。超时释放线序列映射，迟到回包不变成推送。
- 三类新玩法生成业务 PB、TCP→Sender 接线、cmd/robot 与重试/重连 smoke；新增 13 类独立生成工程矩阵。完整业务网络、容量与跨平台验收边界见 docs/framework/ROBOT.md，不代表全框架上线验收完成。

### 新增

- Native C++17 客户端：有界网络工作线程、RS/PB 请求与心跳、EntitySync 版本/代际及 Full/Delta/Remove、官方 PB DAO 原子字段补丁、C ABI、Unity 绑定和 UE 接线。macOS 主机与正式 Gate 联合链验证通过；Windows/Linux/Android/iOS 构建与设备验收尚未完成，Lockstep 状态机未移植。
- Nest 增加按 owner 去重的 AfterRollback 内存重建通知；State 全部 DAO 成功恢复后按差通知观察者（Change.Rollback），立即对齐状态门控。逆操作失败不通知成功恢复，已取消动作与外部副作用不自动补偿。
- maintenance TODO 按现行实现收敛为保持现状、需求触发与待测量项；Remote 保留已有独占 owner 移动/心跳能力，共享限制不变，清理过期性能与重复候选。

- 生成 bootstrap 增加 `NewWithOptions`，可用 GameIngress 替换本地 TCP 并保留 self_sync 接线。新增隔离 NATS + 生成 game-demo + C# GameClient 联合验证脚本，覆盖正式生成业务 PB/DAO PB、Nest 双实体 WAL、on_change、Remove 和重连 Full；默认入口使用测试投影器与票据；新增真实依赖入口验证 Redis 账号/NATS RPC 与 Mongo 投影。

- C# EntitySync 增加逐视图 Full / Delta / Remove 回调及独立连接清场通知，携带前后状态；整帧成功后通知，重复帧不重复通知。业务回调异常不再破坏同步基线或误触发断线。

- C# 标准 GameClient：引擎线程 PB 请求/推送回调、心跳、业务可选重连、票据更新、有界完成队列，以及 EntitySync 对象/版本/codec 管理；Unity 新增薄生命周期 Driver，可选 Google.Protobuf 适配库。
- 默认 DAO 同步改用有类型 PB 字段补丁，生成同步 proto、Go codec 和 C# 字段替换 Apply；持久化及 rollback 仍为 BSON。零值、空集合、nil 容器元素有明确存在性。默认编码号改为 2，服务端/客户端需配套重新生成，不兼容旧 BSON 同步。
- 生成游戏 skill 增加回合制 PvP、合作 Roguelike、异步社交经营，分别提供正式 DAO / Nest 多实体业务夹具与场景脚本（回合 9、合作 10、经营 9）；支持自定义 module，加入 pretag。三类共用有界重试与版本检查，奖励领取与 Player 金币同事务，明确替身存储及各玩法真实恢复/容量未验证的边界。

## [v1.34.2] - 2026-10-31

### 修复

- 发布相关 shell（release、release-lib、自检、pretag）的注释、提示、错误与提交信息统一为英文，保留完整发布检查和失败出口。
- 发布脚本修正变量紧邻中文标点的展开：macOS Bash 3.2 在 UTF-8 locale 下会将 `$version` 后的括号误作变量名，导致本地 release 提交后、pretag 前退出。变量边界改为显式花括号，实际执行 pretag 提示的回归覆盖 C / UTF-8 locale。修前失败 `version�: unbound variable`，修后通过；不改变版本流程或绕过 pretag。

### 文档

- 性能文档按负载收敛为最新有效基线，旧版本压测、废弃路线、原型诊断与被替代样本转为固定提交追溯；maintenance 只保留现行规则与开放事项。生成游戏的 `roost-genre`（含七份玩法 reference）纳入仓库，随 tag 发布，本机安装仅保留跳转入口。
- 收敛已完成或废弃的设计、review 和测试审计过程稿，历史证据固定到提交；现行规则统一指向 framework 的 guide / impl，保留未实施候选、性能样本和发布记录。目录与 Gate 文档改为当前职责和实现契约，修正物理房间发布状态及实体创建持久化说明。
- AGENTS 增加 roost-genre 游戏接入 skill 的位置、十种玩法入口、版本匹配和验收边界；生成游戏 skill 已纳入 `docs/agent-skills/roost-genre/`，本机仅保留入口。此次不改变运行时、协议、存储格式或生成物最低版本。

## [v1.34.1] - 2026-10-31

### 新增

- **派对房间：中途补位的业务层写法（手册与夹具，零框架改动）**（维护者 2026-10-31 选 FEATURE-2026-10-31 第 3 节方案 B）。[派对手册新增 §6A](docs/framework/PARTY-ROOM-INTEGRATION.md#6a-补位业务层写法)：开局后有人主动离开、仍在可补位阶段（本例第 1 回合）时，房间把空座挂成单独补位队列（`party-backfill`，弹性 2～8、不等待）里的一张房间票（排队身份 = 房间 ID + 补位轮次，下一轮只在本轮被消耗或撤回后才开）；匹配循环取一张房间票 + 若干玩家票弹性 `Commit`，成局经 Nest handler `PartyBackfill` 交给房间，按座位逐个接受，多出的人被拒并按 `requeue:<Match>:<玩家>` 重新排队，同一 Match 重投返回原结果；截止后匹配循环不再给过期房间票配人，宿主撤票，已被消耗的在途补位局进房时全部拒绝；补位的人进 session、连上房间时 `SyncGroup.Join` 并收到全量。局限写明：不超员靠进房 handler 拒绝而非存储保证、补位与普通成局的优先级由业务匹配循环决定、跨分区不支持；存储原生补位（方案 A）未提供。夹具新增 `scripts/testdata/party-room/backfill.go.txt`（纯规则）与 `backfill_match.go.txt`（宿主与匹配循环，生成工程的 `game/partymatch`），房间状态加 `Roster` / `Backfill`（开房重放改按 `Roster` 核对名单）；`scripts/test-party-room-generated.sh` 场景 13 → 18（新增规则 1 条与补位 4 条：离开后补位成功、并发两个补位成局只进一人、截止后撤票不再补、补位玩家收到全量），原 13 条不变通过。与 [guide/09 §4](docs/framework/guide/09-services.md#4-关键业务边界) 同步。

### 修复

- **`nest.AfterCommit` 不再对已结束的事务返回 true 却丢掉回调；事务不再随上下文快照跨 goroutine 泄漏**。包级 `AfterCommit` 原来只看“有没有当前事务”：当前事务已提交或回滚时仍返回 true，回调永远不执行，`if !nest.AfterCommit(fn) { fn() }` 的调用方（`wiring/selfsync.Groups` 的 Join / Leave / Disband、时间域发布、entitytimer 报告）就丢掉提交后动作；现在已结束的事务返回 false，调用方立即执行。能走到这一步的真实路径是同步 `Request` 的上下文快照：在 `RunDetachedTransaction` 里发起的同步请求把调用方事务带进被调 handler，被调方的提交后回调挂到调用方事务上，调用方超时后提交（回调被丢）或回滚（被调方已生效、回调随回滚消失）。`CurrentRollbackTx` 现在只在绑定事务的那个请求上下文里返回它，别处视为不在事务内。见 [impl/02 §2 第 7 条](docs/framework/impl/02-nest-entity.md#2-必须保持的契约)。

- **被拒绝的 Remote 提交不再偶发被兴趣管理当作已提交应用**：`SubjectSyncState.SyncCommitCondition` 先判“本提交被拒绝 → 丢弃”、再判就绪，而被拒绝的门在就绪判断里算已放行；两次读拒绝标记之间 `Reject` 落下时，条件报“就绪、未丢弃”，Interest 把被拒绝的移动应用进 AOI（`TestPureRemoteRejectDiscardsItsInterestFacts/async` 整包 `-race` 约每 90 次失败 1 次的原因）。改为先判就绪、后判丢弃（标记单调，结论一致）。见 [impl/02 §2 第 8 条](docs/framework/impl/02-nest-entity.md#2-必须保持的契约)。

## [v1.34.0] - 2026-10-31

### 新增

- **匹配：弹性人数成局**（派对房间纵切发现的缺口，维护者 2026-10-31“继续框架改进”）。`service/match` 的 `Queue` 新增 `MinSize` 与 `FillAfterSeconds`：`MinSize` 为 0 是固定人数队列（行为、键名、线格式与存储格式字节都不变）；非 0 时（`2 ≤ MinSize < GroupSize`，`GroupSize` 即上限）凑满 `GroupSize` 立即成局，凑不满时组里最早一张票按业务时钟等满 `FillAfterSeconds`（整秒，0 表示够 `MinSize` 就开）后 `MinSize..GroupSize-1` 人也可以成局。规则只在 `Queue.FormableSize` 实现一次：`FirstComeGrouping`（新增可选 `NowUnix`，弹性队列必须给）与 `ScoreWindowGrouping` 用它决定取几张，`Commit` / `CommitAcross` 在同一次比较并设置里按存储时钟校验，过早的不满员局报新错误码 `ErrGroupNotReady`（550110）且状态不变；重放判定在它之前（时钟回拨后重放仍返回原局），时钟回拨时等待按 0 计。同一票集合并发只成一局、同 requestID 幂等、分区容量建议不变。`MinSize` / `FillAfterSeconds` 是队列身份（进 `Queue.Key()`，逻辑队列人数段写 `2-8@20s`），`match.sweep_queues` 条目同一种写法（`party:2-8@20s:eu`）；`FillAfterSeconds` 不短于 `match.ticket_ttl` 时 Enqueue 与启动拒绝。新增 `Queue.Flexible` / `MinGroupSize` / `FormableSize`；game-demo 模板的匹配循环预判改用 `queue.MinGroupSize()`（固定队列行为不变）。弹性字段只有新版本服务端认识（旧服务端忽略它们、按固定队列处理），**先升级匹配服务再用弹性队列**。先红后绿：修前 `TestFlexibleQueueFormsASmallGroupOnlyAfterTheFillWait` 等 7 条红（如 `a two-player group 29s after the oldest ticket = match: ticket is invalid: 2 tickets for a group of 4, want ErrGroupNotReady`）；真实 Redis（私有实例）上 `TestMatchFlexibleGroupingOnRedis` 通过，把存储里的等待检查改成恒真时它与内存用例一起变红。派对房间夹具改用 2～8 人、20 秒开局的弹性队列，`scripts/test-party-room-generated.sh` 12 条场景通过。已开局房间的中途补位（backfill）未实施，方案 A / B 待维护者选择。[guide/09 §4](docs/framework/guide/09-services.md#4-关键业务边界) · 方案 · [PARTY §8](docs/framework/PARTY-ROOM-INTEGRATION.md#8-框架没有什么)

- **房间 / 组同步的正式入口，与 self_sync 共用 Manager 与玩家连接**（派对房间纵切发现的缺口，维护者 2026-10-31“继续框架改进”）。新增 `policy.GroupView`（成员看组实体的生命周期，与 `SelfView` 同一写法：成员关系是事实，政策阶段登记组实体、给会话已开的成员订阅，会话关闭 / 重开经 `Released` 回调在重开的那个周期全量重发，`Disband` 退订并注销）与 `wiring/selfsync.Groups`（`selfsync.Config.Groups` 装到自身视图的同一个 Manager；`Join / Leave / Disband` 在 Nest 事务里推迟到提交之后，回滚不发生）。生成器新增 `access.player.sync_groups: [<实体包名>]`（需要 self_sync）：`project sync` 在实体包里创建一次业务文件 `sync_group.go`（`SyncGroup`，视图键由业务定），bootstrap 交给 `PlayerSelfSync`；generate / doctor 检查实体存在、标记 `sync=true`、声明文件在。两路同步在同一条连接、同一个推送编号、同一个会话里，客户端按每个更新的命名空间 + 视图键分流（`wiring/selfsync` 真实 TCP 用例 `TestGroupsShareTheSelfSyncConnection`）。确认过程：`policy.Group` 直接挂在 self_sync 的 Manager 上时登录前 `Join` 被拒、重连后房间静默断供（探针：重连后第一帧只有 `player/self`）。派对房间夹具删掉自建 Manager，改用新入口（handler 里 `Join / Leave / Disband`，夹具走正式 `wiring/nest` Mod），新增场景 `SelfViewAndRoomShareOneConnection`，`scripts/test-party-room-generated.sh` 13 条场景通过；真实依赖模式改动后未重跑。限制：要求 self_sync；成员关系不持久；离线成员每政策阶段复查一次。[ENTITY_SYNC 按组同步](docs/framework/ENTITY_SYNC.md) · [guide/04](docs/framework/guide/04-sync.md) · 方案

### 修复

- **带 Entity Sync 的 Nest Mod 不再静默丢掉业务给的第二个观察者**：Nest 只有一个 `EntitySync` 观察者位置，`wiring/nest.NewModWithEntitySync`（例如 self_sync）的 `Provide` 把自己的 Manager 追加在业务选项之后，业务经 `NestOptionWithEntitySync` 给的观察者被覆盖——收不到提交捕获与回滚撤回，periodic 下毫无报错。现在 `Provide` 返回 `ErrEntitySyncObserverConflict`，政策应装到 Mod 的 Manager 上（`EntitySyncSetup.Attach`、`selfsync.Groups`）。修前 `TestEntitySyncModRefusesASecondEntitySyncObserver`：`Provide with a second EntitySync observer = <nil> (business observer bound: false)`。

## [v1.33.2] - 2026-10-31

### 新增

- **第十个玩法纵切：实时派对房间**（`roost-genre` 第二批的基础，维护者 2026-10-31 批准）。新增手册 [PARTY-ROOM-INTEGRATION](docs/framework/PARTY-ROOM-INTEGRATION.md)（学习 / 验收；第 8 节列出框架没有的部分：心跳最短 50ms、可变步长、玩家接入只有 TCP、房间无跨机接管、SyncBus 可丢、房间同步无生成器入口、匹配人数固定）、脚本 `scripts/test-party-room-generated.sh` 与业务夹具 `scripts/testdata/party-room/`：正式 CLI 生成 Player / PartyRoom DAO、PartyRoom 实体心跳（100ms）与持久定时器，业务只改 DAO 字段（房间 `Board` 是 `nopersist,sync`）与实体注解（World 锁档、`sync=true` + 业务 packer）；12 条 `-race` 场景覆盖 service/match 成局与开房幂等、房间码人满与开局后拒进、房主转移、心跳按业务时间推进回合与可变步长等价、`policy.Group` 把同一份记分板推给全体成员（正式 `frame.Receiver` 解码、视图只有 `board`）、并发抢星与输入去重、犯规淘汰与 undo、宽限内经 service/session 重连回原房间、宽限到期掉线与局内离开提前结算、多实体领奖一次与座位归还 / 关房 / 销毁、心跳停摆时持久期限强制结算。`ROOST_PARTY_ROOM_REAL=1`（隔离 Mongo）追加局内 SIGKILL → 冷加载、心跳按持久阶段重启并结算、发奖、DataEngine 删档 → 第三进程核对。缺省模式加入 `scripts/pretag.sh` 玩法段，真实模式登记根包 `integration_coverage_test.go`。业务时间按 D22-1 由 handler 的 `nowUnixMilli` 取 fctx，测试用 `clock.SetSource` 拨。只新增脚本、夹具与文档，框架运行时与生成器不变。游戏接入验收

### 变更

- **七个玩法夹具的业务时间改为从 fctx 取，调用方不再传时间**（D22-1 收尾，只改 `scripts/testdata` 与接入手册，框架与生成器不变）：auto-chess、card-rpg、idle-sim、merge-casual、mmorpg、survival-extraction、tower-defense 的 20 个 Nest handler 原来收调用方传入的 `now int64`，改成约定名参数 `nowUnixMilli`（生成的分发包装执行时填本条消息冻结的业务时间 `fctx.NowMilli()`，Sender 签名里没有它），与 SLG 夹具一致；手写分发里直接调 handler 的地方传 `fctx.NowMilli()`。测试与 REAL 恢复夹具一律用 `clock.SetSource` 把进程业务时钟与驱动 `SetClock` 接到同一个原子时钟，`t.Cleanup` 恢复；“冷却差 1 毫秒”“交易到期”“30 秒后重放”这类用例改成拨时钟，断言与场景数不变（九个脚本缺省模式：slg 6、mmorpg 13、moba 28、card-rpg 16、tower-defense 10、survival-extraction 12、merge-casual 15、idle-sim 12、auto-chess 12，全部通过）。mmorpg 两个 REAL 用例原来靠传旧时间让第二阶段在“离线一小时”后仍能完成 5 秒期限的交易，现在第二阶段在交易期限内起来、重放后再把业务时间推进一小时，Buff 期限随之是 T0 + 3 秒（第二击之后施加）。七个 REAL 恢复夹具的未投影记录数跟上 R15“新建实体本身就落库”（Nest 之外每个 `Create` 多一条 strict 隔离事务；v1.33.1 上六个 REAL 用例在屏障处失败，如 mmorpg `unacked=16 want 0 / 12`），七个 REAL 与 MOBA 的三条 Mongo 用例在共享隔离 Mongo 上实跑通过。七份接入手册的 Sender 示例去掉时间参数（在生成工程里 `go vet` 通过），MMORPG 手册“端点注入的业务时间”改为本条消息冻结的业务时间。[guide/10-time §1A](docs/framework/guide/10-time.md)
- **三个离线生成器专项纳入发版门禁**（维护者 2026-10-31 决定）：`scripts/test-heartbeat-generated.sh`、`test-level-generated.sh`、`test-sync-modes-generated.sh` 从 `TestGeneratedScriptsAreInPretag` 的豁免表移出，与九个玩法纵切同批在 `scripts/pretag.sh` 并行跑（同样清掉 `ROOST_*_REAL`，不改检出）。本机单跑约 25 / 4 / 4 秒；同机负载 4～6 时 pretag 的生成工程段从 50 秒到 63 秒（+13 秒）。豁免表剩 dataengine / remote / demo 三个需要真实依赖的脚本。
- **Saga 业务键复用定案**（文档，维护者 2026-10-31 决定 A）：业务键在终态保留期后可复用，前后两轮靠协调器生成的生命周期身份区分（RV-20261030-01 已实现）；不采用 B（禁止复用，需冷副本成为权威、Mongo 进判定路径）。写进 [SAGA.md 定义](docs/framework/SAGA.md#定义)、[guide/06 幂等键](docs/framework/guide/06-saga.md) 与Saga。

## [v1.33.1] - 2026-10-31

### 修复

- **失败的新建不再留下持久写：构建失败的实体，它的 DAO 不会随外层成功事务提交**（RV-20261031-01，P1）。v1.33.0 起 builder 之前就绑定 DAO 聚合，组件 Init / `OnInitFinish` 里的 setter 已在当前事务登记修改；随后构建失败（或构建成功、发布撞上同 ID）时 `Create` 返回错误、实体没有发布，但业务处理掉这个错误、handler 正常返回时，失败实体的 DAO 仍以 0→1 整文档写进提交——库里出现一个“创建失败却已有数据”的实体（冷加载得到半初始化状态，重试撞上已有文档）。现在 `CreateInScope` 在构建前向事务取撤销入口（`entity.CreatedEntityCapturer.BeginCreatedEntityBuild`，接口新增方法，自己实现捕获者的代码要补上，返回 nil 即“没有可撤销的登记”），交给事务捕获之前的每个失败出口（构建、取锁、发布）都撤销构建期间以这些 DAO 登记的修改并丢弃构建期间登记的提交后回调；业务可以照常处理创建错误继续执行，事务提交其余修改。构建失败前还写了自身 DAO 以外的持久内容（别的实体、`Emit`、`AddReceipt`、删除意图、构建中新建的其他实体）时不能逐项撤销，`Create` 的错误同时带新哨兵 `nest.ErrFailedCreateLeftEffects`，事务在 handler 结束时整条回滚，业务吞掉错误也一样。有 RollbackTx 的 memory 事务里处理掉的失败新建也不再让整笔被 `ErrMemoryTransactionPersistentWrite` 拒绝。事务外经 DataEngine 准入门的新建本来就上抛错误、整条回滚，行为不变。存储格式、wire 与生成代码不变。[设计 §新建](docs/framework/guide/02-nest-entity.md) · [实现 §2 第 12 条](docs/framework/impl/03-dataengine.md#2-必须保持的契约) · 已知限制
- **Lockstep TCP 快照用例不再依赖平台 socket 缓冲**（测试夹具，运行时代码不变）：`TestASnapshotOverEmbeddedTCPFollowsTheLinkAndKeepsOtherSessionsLive` 在 Linux 稳定失败（只准入对照不溢出、等写出的恢复最终 snapshot=false）。原因在夹具：Linux 回环发送缓冲一开始就有 MiB 级，4 MiB 对照快照被内核吞下；服务器“已写出”领先客户端“已收齐”几 MiB，16 KiB 接收缓冲又让交付退化到每秒百 KiB 级，5 秒收齐预算不够。现在快照大小按链路能吞下的上界推出（Linux 读 `tcp_wmem`），停读结束时直接断言追帧未完成，服务器写完与客户端收齐分开观察、按客户端是否仍在推进等待，并新增一条测试中转的“深缓冲链路”在 macOS 上复现了 Linux 的两项失败。没有发现框架丢快照；Linux 实机尚未复跑。已知限制
- **玩法纵切夹具 card-rpg / mmorpg / merge-casual 在 v1.33.0 上编译失败**：D22-1（`af0074fd`）把生成的 Tick Sender 改成 `Sync_Tick<X>Timer(ctx, id)`（业务时间取自 fctx），三个夹具仍传第三个时间参数，`scripts/test-{card-rpg,mmorpg,merge-casual}-generated.sh` 报 `too many arguments in call to …Sync_Tick…Timer`（card_rpg_test.go:547/554/561、mmo_gameplay_test.go:19/283、merge_casual_test.go:360/368/373）。按 SLG 夹具 `771ea259` 的改法：不传时间，夹具用 `clock.SetSource` 把进程业务时钟停在与驱动 `SetClock` 同一个时刻，用例结束恢复。九个玩法脚本缺省模式全部通过。只改 `scripts/testdata`，框架与生成器不变。
- **`roost help project` / 生成工程文档说 `-template game-demo` 只生成“一条写入链路”**：实际是完整 demo（登录、背包与经验、奖励邮件、匹配、聊天、副本、送礼 saga、地图同步、lockstep 战斗、GM 与压测）；改为如实描述，最小写入链路作为其中一项。
- **`roost add saga` 的容量提示与生成骨架注释仍写协调器原型的约 1200 sagas/s**：改为正式实现的验收数字（macOS 单机、三节点 JetStream R3、推荐配置下原生正向 128 并发约 1050 sagas/s；Linux、跨机未测），报告链接改为 [SAGA-JETSTREAM-AUTHORITY-20261029](docs/performance/SAGA-JETSTREAM-AUTHORITY-20261029.md)；`roost help saga` 与 [SAGA.md](docs/framework/SAGA.md) 的容量段同步。只改文案，生成代码只有注释变化。
- **Saga：终态剪掉后同一业务键再开的一笔是新的操作身份，不再被上一笔的回执与迟到结果串入（RV-20261030-01，存储格式变化）**：saga ID 由类型与业务键派生，旧实现里新一笔的操作键 `<saga>:<方向>:<步骤>` 与 `CommandID` 和上一笔完全相同——参与方实体里还留着的上一笔成功回执让新一笔的步骤只回放、不执行业务（修前探针：`kind=2 business=2->2`），上一笔迟到的成功还能把新一笔从第 0 步推到第 1 步（`step 0->1 version 2->4`）。现在协调器新建记录时生成随机的生命周期标识 `Record.Lifecycle`（随事件持久，重放、快照、冷副本原样恢复），编进操作键 `<saga>:<生命周期>:<方向>:<步骤>`，贯穿命令、结果、tombstone 与参与方回执；上一笔的结果按“分区里没有这笔”计 `saga.completion.unknown_saga_total`，不改新一笔。同一笔之内（重启重放、`Resume`、人工 `Compensate`）生命周期不变，成功回执照样去重。**存储格式变化 / 升级需清空**：`WireVersion` 2 → 3，旧版本的分区事件、快照、输入与启动 effect 一律拒绝；先让全部 saga 到终态、停旧进程、删 saga 流与快照 / 准入桶再起新版本（不支持新旧混跑）；冷副本文档多 `lifecycle` 字段，旧文档读回时校验失败，开冷副本的部署一并清空 `<saga.database>.sagas`。见 [SAGA.md 业务键与查询](docs/framework/SAGA.md)、[impl/06 §2 第 5 条](docs/framework/impl/06-saga.md)。
- **Saga：回执保留期必须盖住每步的重试窗口，不安全的配置在注册与配置检查时拒绝（RV-20261030-02）**：旧实现只检查 `terminal_retention ≤ receipt_retention`，`receipt_retention: 1m` 配 `10s × 10 次 + 10s 退避`（窗口 190s）被 `app.CheckConfig` 接受；第一次尝试生效、结果没送达，同实体另一操作在第 61s 剪掉回执，第 62s 的第四次尝试再执行一次业务（修前探针：`same operation took effect 2 times`）。现在 `saga.CheckReceiptRetention` 按补齐后的每步预算要求 `receipt_retention ≥ 2 × 重试窗口`（窗口 = 超时 × 次数 + 退避上限 ×（次数 − 1），`Step.RetryWindow`），`Engine.Register` 与 `wiring/saga` 的 Init、`--check-config` / doctor（`CheckConfigAcrossMods`）都用它，错误点名类型、步骤与窗口；配置检查同时开始按定义查 `saga.steps` 的名字与解析后的步骤超时（以前只在 Init）。缺省配置（168h、窗口 45s）不受影响。按计划时间算的保护覆盖不了超出“保留期 − 窗口”的停机或积压，边界。

### 变更

- **九个玩法纵切脚本纳入发版门禁**：`scripts/pretag.sh` 在 `go test ./...` 之后并行跑 `scripts/test-<玩法>-generated.sh` 的缺省模式（离线、替身提交器；并发数 `ROOST_PRETAG_GENRE_JOBS`，缺省 4，清掉调用者 shell 里的 `ROOST_*_REAL`），本机 macOS 10 核实测增量：单独跑 45～60 秒，完整 pretag 里（机器另有负载，load 7～8）125 秒，pretag 全程 660 秒；失败时打印该脚本日志路径并保留生成工程。八个带真实模式的脚本在缺省模式也把恢复夹具复制进生成工程并 `go vet`（只编译不运行），生成器签名变化同样在发版时暴露。根包新增 `TestGeneratedScriptsAreInPretag`：每个 `scripts/test-*-generated.sh` 都要在 pretag 里，或在豁免表里写明由谁跑（dataengine / remote / demo 需要真实依赖，heartbeat / level / sync-modes 是否纳入待定）；每份 `docs/framework/<玩法>-INTEGRATION.md` 的脚本不得豁免。修前（pretag 未引用）九条全红。

## [v1.33.0] - 2026-10-30

### 新增

- **发版改为一条命令 `scripts/release.sh vX.Y.Z`，当前版本只看 CHANGELOG，发版文档分级**（维护者 2026-10-30）。脚本做前置检查（main、干净、与 origin 一致、版本更新、tag 不存在、`[Unreleased]` 非空、功能版 NOTES 已写）→ 改 `framework-release.yaml` 与归档 CHANGELOG（功能版自动给 upgrade-compat 追加上一版，`--min-core` 同步生成物最低 core 与 framework-compat）→ 提交 → pretag（失败不推送并打印回退命令）→ 推 main 并独立核对 → 打 tag 并核对 → 用 tag 生成 game-demo build / vet；`--dry-run` 只预检与预览。文档里不再写死“当前版本”（guide / impl 30 篇与入口文档改为指向 CHANGELOG）。补丁版只靠 CHANGELOG，功能版只写一篇 NOTES，“说明 + 实现”双文档只在维护者要求的大轮次收尾写。
- **App 配置支持多文件叠加 `config.includes`**（维护者 2026-10-30 决定 R5 方案 A：由 roost App 原生支持，下游 ai-game-blackbox-server 从 cube 迁来时配置结构与部署不用改）。入口配置写 `config: {includes: [a.yaml, b.yaml]}` 时，App 启动、`--check-config` 与 `CheckServiceConfig` 读到的是叠加结果；规则与 cube 的 `app.LoadConfigFile` 对齐，只在新的 `internal/configfile` 实现一次，全部读服务配置的入口共用：相对路径相对**入口文件所在目录**，按列出顺序叠加、后者覆盖前者，入口自己的键覆盖全部 includes；子表深合并，标量与列表整体替换，`~` / `{}` 不清前一层的值；只支持一层（include 再写非空 includes 报错，因此没有循环）；include 缺失或格式错误时报错并点名该文件与列出它的入口（开发启动的缺省路径也不会因此退回缺省值）；命令行 `--sid` / `server_type` 照旧覆盖叠加结果；`*_env` 一类值是普通字符串照常叠加、不在加载时展开（roost 没有加载期展开，叠加不改变这一点）。与 cube 的差异：`config.includes` 不留在最终配置里（它是加载指令，留着会被 doctor 当成没声明的键）；值必须是路径字符串列表（cube 会把单个字符串按空白拆开，这里拒绝）。配置检查的错误补上键来自哪个文件（`(from <文件>)`）并列出叠加顺序；`--check-config` 输出 `config ok: <入口> (includes: …)`；启动日志带 `config_includes`。新增 `app.LoadConfigFile(path)`（给部署工具，返回叠加后的 viper 与 include 列表），`wiring/dataengine.LoadDatabaseMapFile` 经它读；`roost config check`、doctor 的 `config:` / `config-schema:` / `config-check:` / `config-across-services` / `time:logic_offset` / 停机预算 / player TCP 检查读叠加结果，没声明的键点名来源文件；doctor `config-sections:` 对叠加的入口不查并写明。没写 `config.includes` 的配置读法与此前完全相同。[设计 §1.1](docs/framework/guide/07-config.md#把配置拆成多个文件) · [实现 §2](docs/framework/impl/07-config.md#2-必须保持的契约)
- **mongo / redis / etcd / nats 的地址与凭据可以从环境变量读（`<键>_env`）**（维护者 2026-10-30 R11：下游 ai-game-blackbox-server 从 cube 迁来，配置里的 `mongo.uri_env` / `username_env` / `password_env` 以前被静默忽略）。四个连接 Mod 新增伴随键：`mongo.uri_env` / `username_env` / `password_env`（另新增 `mongo.username`、`mongo.password`、`mongo.auth_source`，账号可以不写在 URI 里）、`redis.addr_env` / `username_env` / `password_env`（另新增 ACL 用户名 `redis.username`）、`etcd.endpoints_env`（逗号分隔）/ `username_env` / `password_env`、`nats.url_env` / `username_env` / `password_env`（另新增 `nats.username`、`nats.password`，经 nats.go `UserInfo`）。规则与 cube 对齐、只在 `wiring/mods.EnvValues` 实现一次：`_env` 为空取配置值（叠加层可写 `""` 清掉）；写了变量名时变量的值（去两端空白）取代配置值，**两者都写时变量优先**（下游 eks 配置就是这样写的，不报冲突）；变量没设置或为空时 Mod Init 拒绝，错误点名键与变量名、不带值。账号规则：mongo / etcd / nats 用户名与口令同时写，redis 写了用户名就要有口令；mongo / nats 写了单独的用户名时 URI 不能再带 userinfo，`mongo.auth_source` 只跟 `mongo.username` 用；Mongo 单独的账号并进 URI 的认证选项（保留 `authMechanism`、`authSource`）。配置检查（App 启动前、`--check-config`、doctor）只查变量名形状、不要求变量已设置；生产环境 Redis 地址规则把 `redis.addr_env` 算作已写。单实例锁 `SingletonStore`、`wiring/nats.Connect`、新的 `wiring/mongo.Connection` / `wiring/nats.ServerURL` 与 `wiring/sidmerge` 走同一规则（sidmerge 不再自己声明 `mongo.uri` / `nats.url`，迁移连接带上配置的账号）。**脱敏**：NATS 连接失败的错误与 connected / reconnected 日志里的地址盖掉 userinfo（修前错误原样带 `nats://user:口令@…`），Mongo 日志照旧只记脱敏 URI，单独的口令不进日志与错误。`redis.cluster_addrs` 没有 `_env`（服务 Mod 按它判断 Cluster）；NATS 的 token / nkey / creds 文件、`cmd/mongocheck` 的单独账号变量不在本次范围。没写 `_env` 的配置行为不变。[设计 §2.1](docs/framework/guide/13-wiring.md#21-连接与凭据的环境变量_env) · [实现 §2](docs/framework/impl/13-wiring.md#2-必须保持的契约)

### 修复

- **新建实体本身就落库并写齐每个 DAO；冷加载把缺文档的 DAO 补空，重启后不再报聚合损坏**（下游 ai-game-blackbox-server 端到端冒烟发现：Player 有 5 个 DAO，建号事务只改了其中 4 个，重启后冷加载报 `entity aggregate is incomplete or corrupt: live=4 missing=1`，玩家再也加载不出来；维护者 2026-10-30 两条决定：没改持久字段的新建实体也要落库；上线后给已有 kind 新增 DAO 是常态，缺文档的 DAO 补空而不是判损坏）。Nest 一条规则：事务第一次登记某个实体的 DAO 时，把它版本 0（还没有持久文档）的 DAO 一并以整文档登记；`entity.BuildEntity` 在新建与冷加载时都把实体的全部 DAO 绑成 `entity.DaoAggregate` 交给各 DAO 的 tracker，全部 DAO 都有文档后检查只剩一次原子读。**新建**：Nest 捕获新实体时登记它的每个 DAO，创建它的事务没改任何字段也写齐（含 Remote 托管实体经批次认领）；handler 内（含 handler 里的 `RunDetachedTransaction` / `RunIsolatedTransaction`）由该事务捕获，回滚不落库、撤销发布；Nest 之外的 `Create` / `GetOrCreate`（登录建号、服务 Init 的 `EnsureWorld`）由 DataEngine 启动时注册的新建准入门（`entity.CreateAdmitter`）补一笔 strict 事务，提交被接受后才返回——会等 WAL，业务 worker 上调用报 `fctx.ErrBlockingInBusinessWorker`，之后的修改是第二笔提交（DAO 版本比以前多 1）；memory 快路径 handler（rollback=none、durability=memory）新建持久实体返回 `nest.ErrMemoryTransactionPersistentWrite` 并撤销，有 RollbackTx 的 memory 事务照现有规则在提交点整条拒绝；DataEngine 启动后在没有事务的 Guard 作用域上直接 `CreateInScope` 持久 kind 返回 `entity.ErrPersistentCreateOutsideTransaction`。**冷加载**：至少一个活文档、其余缺失（没有墓碑）时缺的 DAO 按初值补上，由这个实体的下一笔持久提交写出（读路径不写库），每次补空打 WARN（kind、实体 ID、集合名）并计 `dataengine.aggregate.dao_filled.total{kind,collection}`；没有活文档、只有墓碑与缺失仍是删过档（删档后才加的 DAO 不会让实体复活），活文档与墓碑混在一起仍是损坏，Remote 托管实体部分缺失时查 Remote 元数据墓碑、删过档的不补。影响已发布的 v1.12.2～v1.32.0 的多 DAO 实体（合仓前更早的版本未逐一核对）；已经写出半个聚合的存量实体升级后自动补空，**不再需要离线补齐缺失的 DAO 文档**（下游迁移工具可以去掉这一步）。边界：handler 之外的 `RunDetachedTransaction` 里新建独立提交，外层回滚不撤销；Remote 托管 kind 在 Nest 之外新建不经准入门，照旧在第一笔 Remote 批次提交时写齐；没有 DataEngine 时事务外新建只在内存。Remote 事务记录（`_remote_entity_transactions`）的变更掩码改为按位另存（`mutation_masks`，int64 位型）：整文档登记的掩码是 `dataengine.AllFields`（最高位为 1），原样存 uint64 时 BSON 报 `overflows int64`，而 WAL 记录已持久、投影永远失败——540f87b8 之后每个新建 Remote 实体的第一笔写都这样（`scripts/test-remote-generated.sh` 在 main 上 3 个用例 90s 超时，`remote projection: cannot marshal type remoteentity.mongoRemoteTransaction to a BSON Document: 18446744073709551615 overflows int64`）；读回按位还原，没有 `mutation_masks` 的旧记录原样读。业务里为绕开它手工 `MarkPersist(dao, AllFields)` 的代码可以删除，留着也无害。生成代码与 wire 格式不变。[设计 §4](docs/framework/guide/03-dataengine.md#4-冷加载与-schema) · [实现 §2 第 12 条](docs/framework/impl/03-dataengine.md#2-必须保持的契约)

## [v1.32.0] - 2026-10-30

功能版本（给下游 ai-game-blackbox-server 从 cube 迁到 roost-core）：DAO 字节切片字段的整体读取 `Get<Field>All()`，`//roost:web` 的 `headers=` 请求头绑定、`compress=gzip`、`errors=` 错误映射与 `status=` 成功状态，`RawRequest.Query`；修复 DAO map 的切片值与调用方共用内存。**行为收紧**：DAO 定义里取值方法会与调用方共用内存的其余引用形状，重新生成时报错（维护者决定 A）。**生成物最低 core 升到 v1.32.0**（`compress=gzip` / `status=response` 的路由调用本版新增的 webroute API）；存储、同步与 wire 格式不变，无数据迁移。

### 行为收紧

- **DAO 生成器：其余引用形状生成期拒绝（行为收紧：这些形状重新生成时报错）**（维护者 2026-10-30 决定 A）：生成的取值方法只给 `[]byte` 的 `Get<Field>All()` 与 map 的 `[]<基本类型>` 值收发副本，其余引用形状交出的值与 DAO 内部共用内存，调用方改它就绕过 setter（无脏位、不进 WAL 与同步、回滚覆盖不到）。现在 DAO 与嵌套 struct 里的这些形状在解析阶段报错：map 值是 map（`map[K]map[K2]V`）、指向非嵌套类型的指针（`map[K]*int64`、`*int64` 字段、`[]*int64`）、元素仍是引用的切片（`map[K][][]byte`、`map[K][]*T`、`[][]byte`、`[]map[K]V`）。报错点名类型、字段与 Go 类型，提示改用 `[]byte` / 基本类型切片 / 基本类型 / 嵌套类型指针（`*T`、`[]*T`、`map[K]*T`）。允许的形状生成代码不变；仓内全部 DAO 定义与下游迁移工程的定义都不受影响。已有这类定义的工程重新生成时报错，按提示改定义（线上未部署，不做兼容）。`//roost:redisdao` 不查。[命令与标记参考 §4](codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [实现 2F](docs/framework/impl/12-codegen.md#2f-dao-字节切片整体读取与-webroute-选项)

### 新增

- **DAO 生成器：字节切片字段生成整体读取 `Get<Field>All()`，返回副本**（给下游 ai-game-blackbox-server 从 cube 迁到 roost：`ResultJSON` / `RequestJSON` 这类整段存 JSON 的 `[]byte` 字段要整段 `json.Unmarshal`，原来只有按下标的 `Get<Field>(idx)` 与 `Range<Field>`）。`[]byte` / `[]uint8` 字段（DAO 与嵌套 struct）多一个 `Get<Field>All() []byte`，与整体写入 `Set<Field>All`（嵌套 struct 里是 `Set<Field>`）对称；返回 `append(nil, x...)` 副本，改返回值不改 DAO、绕不过脏标记与回滚，空值读 nil。已发布的 slice 方法不变；持久文档、提交记录、同步载荷里字段仍是 BSON binary（子类型 0），**存储与 sync 格式不变**，已有数据与 cube 迁移数据照常读。重新生成后已有工程只多出方法，无需改代码。[命令与标记参考 §4](codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [实现 2F](docs/framework/impl/12-codegen.md#2f-dao-字节切片整体读取与-webroute-选项)
- **webroute：`//roost:web` 的 `headers=` 请求头绑定、`compress=gzip`、`errors=` 错误映射与 `status=` 成功状态，`RawRequest` 带 `Query`**（同上，对齐下游 cube fork 的能力）：
  - `headers=Header-Name:Field,...`（只用于 `body=json`）：JSON 解码之后生成 `request.Field = r.Header.Get("Header-Name")`；头名生成期规范化、不区分大小写；请求头优先于 JSON 体的同名字段，头缺失为空串，多值取第一个；字段须是 string（可为嵌入提升字段），类型不对在生成文件赋值行编译失败；没有 / 多个冒号、空项、非法头名、字段不是单个标识符、重复头或字段、`body=raw` 在生成期拒绝。
  - `compress=gzip`：生成 `webroute.WriteCompressedResult`。成功响应经新的 `httpserver.JSONCompressed` 按 `Accept-Encoding` 协商（新的 `httpserver.AcceptsGzip`：`gzip` / `x-gzip` 看自身 `q`，未列出看 `*`，`q=0` 拒绝），编码后不少于 `webroute.CompressMinBytes`（1024）才压缩；不接受 gzip 的客户端照常拿明文；错误响应不压缩；全部带 `Vary: Accept-Encoding`。新增 `httpserver.AddVary`。
  - `webroute.RawRequest` 新增 `Query url.Values`（查询参数的独立副本，多值保留）。
  - `errors=<mapper>`：错误响应改用路由包里声明的 `webroute.ErrorMapper`（生成 `WriteResultWithMapper`，与 `compress=gzip` 同用时是新的 `WriteCompressedResultWithMapper`）；只认本包标识符，别的包的映射在路由包里 `var x = pkg.Mapper` 一行引用。`status=<2xx>|response`：固定成功状态，或由响应的 `HTTPSuccessStatus() int` 决定（新的 `webroute.SuccessStatus`，只认 200～299，否则 200；只在没有错误时调用）。下游用它保持旧客户端契约（D6：自带 StatusError 映射、排队中回 202）。
  - 不写新选项的路由生成物逐字不变、行为不变（响应类型即使有 `HTTPSuccessStatus` 方法，不写 `status=response` 也不看）。用了 `compress=gzip` / `status=response` / `compress=gzip` 加 `errors=` 的生成物调用新 API，发版时生成物最低 core 要升到本版本。[命令与标记参考 §11](codegen/docs/CODEGEN_REFERENCE.zh-CN.md#11-webroute) · [实现 2F](docs/framework/impl/12-codegen.md#2f-dao-字节切片整体读取与-webroute-选项)

### 修复

- **DAO 生成器：map 的切片值（`map[K][]byte` 等）原样交出与存下内部切片，调用方改它就绕过脏标记改了 DAO**：`Get<Field>(key)` 返回的切片、`Range<Field>` 回调拿到的值、`Set<Field>(key, val)` 之后调用方仍持有的入参，都与 DAO 内部共用底层数组；改它们不经 setter，没有脏位、不进 WAL 与同步、事务回滚覆盖不到，内存与已提交 / 已持久的内容从此不一致。`roost add saga -native` 生成的回执字段 `SagaReceipts map[string][]byte` 就是这种形状（框架经 `saga.StepReceipts` 只读，没有写入路径；业务直接调用生成的 `GetSagaReceipts` / `RangeSagaReceipts` 时不受保护）。现在 map 值是元素为基本类型的切片时（DAO 与嵌套 struct），`Get` / `Range` 交副本、`Set`（嵌套 struct 的整体 `Set<Field>(map)`）存副本，与 `Get<Field>All()` 同一规则；nil 与空切片的区别保留。方法签名、存储与 sync 格式不变，重新生成即可，不用改业务代码；代价是每次读 / 遍历一个值多一次分配。其余引用形状改为生成期拒绝，见下一条。[命令与标记参考 §4](codegen/docs/CODEGEN_REFERENCE.zh-CN.md) · [实现 2F](docs/framework/impl/12-codegen.md#2f-dao-字节切片整体读取与-webroute-选项)

## [v1.31.2] - 2026-10-30

补丁版：DataEngine 单条 Put 投影的 `$replaceWith` 包 `$literal`（以 `$` 开头的业务字符串原来会被当成字段路径 / 变量求值、静默改写，影响 v1.12.2～v1.31.1；**本版的主要原因，所有用 DataEngine 的工程都应升级**，已有数据的检查方法见下）、Mongo 部署只读检查工具 `cmd/mongocheck`、MongoDB 7.0.45 与 8.0.32 对照实测。配置、wire / 存储格式、生成器与模板不变，**无数据迁移，生成物最低 core 仍为 v1.31.0**。

### 新增

- **`cmd/mongocheck`：Mongo 部署只读检查工具**（维护者 2026-10-30 决定不在框架启动时强制版本检查，改为提供检查工具）：给运维在生产 / staging 上核对 [DataEngine 对 MongoDB 的最低要求](docs/framework/guide/03-dataengine.md)，逐项输出 PASS / WARN / FAIL、原因与修复建议：服务端版本（< 4.4 FAIL、4.4 WARN、≥ 5.0 PASS）、featureCompatibilityVersion、拓扑（单机 FAIL 并给出改单节点副本集的步骤；mongos 框架接受但未验证，WARN）、会话支持、`transactionLifetimeLimitSeconds`（= 20 PASS，> 20 FAIL，< 20 WARN）、存储引擎。只发 `hello` / `buildInfo` / `getParameter` / `serverStatus`，后两个缺 `clusterMonitor` 权限时 WARN 而不是 FAIL。连接串只从环境变量读（缺省 `ROOST_MONGO_URI`，`-uri-env` 改名），输出与错误不含连接串、主机名或账号。退出码 0 无 FAIL、1 有 FAIL、2 用法错误或连不上。Go 程序、零运行期依赖（不需要 mongosh），没有 Go 的机器上用交叉编译的二进制。单测覆盖判定边界、错误脱敏与“连接串不从命令行读”。
- **MongoDB 7.0 实测**（只是验证，不改框架代码）：7.0.45（官方 tarball，FCV 7.0）与 8.0.32（FCV 8.0）私有单节点副本集上跑同一组真实依赖用例（DataEngine / Mongo 驱动 / saga / wiring / remoteentity 的 `-tags integration -race` 用例与 `scripts/test-dataengine-generated.sh`），两边结果相同、没有失败，没有发现 7.0 不支持的特性；记入设计篇“最低要求”一节，数字见 v1.31.2 验收。

### 修复

- **DataEngine：单条 Put 投影把以 `$` 开头的业务字符串当成聚合表达式（v1.12.2～v1.31.1，自 2026-08-31 `c0251a04` 起）**：
  - **原因**：`MongoStore.applyPut`（单 mutation 快路，以及多 mutation 记录在事务内的 Put：新建实体的首个提交、整文档写回）写的是 `FindOneAndUpdate(…, [{$replaceWith: doc}], upsert)`，`doc` 没包 `$literal`，MongoDB 把它当表达式求值：`name: "$nickname"` 是字段路径（新建时字段消失，覆盖时取到旧文档的 `nickname`），`"$$ROOT"` 变成旧文档（新建时是 `{_id}`），嵌套 `{k: "$name"}` 变成 `{}` 或旧值，数组里的 `"$y"` 变成 `null` 或旧值；单独的 `"$"`、未定义变量 `"$$foo"` 让这条投影报错并一直重试。批量路径（`ProjectBatch`，`ReplaceOne`）存得正确，所以同一份数据存成什么取决于投影走了哪条路径。玩家名、宠物名等用户输入可能被静默改写。mongod 8.0 私有单节点副本集上复现。
  - **现在**：改为 `[{$replaceWith: {$literal: doc}}]`，文档按原样写入；upsert、返回新文档、版本条件与 `classifyNoMatch` 不变。内存替身 `mongotest` 的 `$replaceWith` 改为按服务器规则求值（原来把参数当字面量存，比服务器“更正确”，单元测试因此看不见这个缺陷）：字段路径、`$$ROOT` / `$$CURRENT`、`$literal`，其他表达式运算符报 `ErrUnsupported`。其余管道更新与聚合表达式已逐个核对：saga 冷副本的门控替换本来就包 `$literal`（补了以 `$` 开头的 `last_error` 往返断言），Patch、删档墓碑、outbox、Remote 提交与权限元数据都是普通更新文档，值按字面量写入。
  - **已有数据**：用上述版本、经单条路径写过以 `$` 开头的字符串值的文档可能已被改写（字段缺失、值被换成同文档其他字段的旧值或整份旧文档）。检测：WAL 里还保留着的记录（checkpoint 之后的段），先用 `cmd/walinspect -snapshot` 做隔离副本，再在副本上用 `nestwal.WAL.Replay` 逐条解出 Put 的 `Data`，与 Mongo 当前文档逐字段比较（框架没有现成的比较工具；已确认并清理的段不在 WAL 里）；或扫描业务集合，找应有字段缺失、字段值是嵌套文档（`$$ROOT` 的结果）或与另一字段相同的文档；投影器日志里反复出现 `'$' by itself is not a valid FieldPath` / `Use of undefined variable` 说明有记录卡在投影上，升级后会自动投影成功。线上尚未部署，不做迁移。
  - **测试**：`TestMongoStorePutStoresDollarStringsVerbatim`（替身）与 `TestRealMongoPutStoresDollarStringsVerbatim`（`-tags integration`，真实副本集）对字段路径、`$$ROOT`、单独的 `$`、未定义变量、嵌套文档、数组元素六种值，分别走单条新建 / 覆盖、事务内 Put、批量新建 / 覆盖，断言存储文档等于输入且单条与批量相同；`TestReplaceWithEvaluatesExpressionsLikeTheServer`（替身自身）。见 [DataEngine 实现篇 §2 第 10 条](docs/framework/impl/03-dataengine.md#2-必须保持的契约)。
  - **文档**：DataEngine 设计篇新增“DataEngine 对 MongoDB 的最低要求”（5.0 及以上、副本集、`transactionLifetimeLimitSeconds=20`、`mongo.require_replica_set` 保持 `true`，逐条写明依据）。

## [v1.31.1] - 2026-10-29

补丁版：JetStream 日志 `DurableAckFloors` 不再信消费者副本报的待投递数（saga 分区清理可能删掉还没被步骤消费者看到的命令、冷副本永远缺一条终态；本版的主要原因），物理房间 Go 分配两轮削减（机关 8 房间分别同机测量 81.57→31.15、30.90→23.46 MB/s，载荷字节不变）与 macOS ARM64 20 分钟长稳；v1.31.0 发布后的 Remote 故障矩阵、生成工程验收与 80TPS 负载回归。配置、wire / 存储格式、生成器与模板不变，**无数据迁移，生成物最低 core 仍为 v1.31.0**。**升级注意**：消费者不回答时 saga 分区清理停住并告警（冷副本 durable 所在节点回不来由运维删除，维护者 2026-10-29 选 A）；`service/physicsroom.Commit` 返回后不得修改 `Frame.States`。另含只改文档 / 重构的两项：effect 暂存顺序选项 B 关闭（`c8825078`，维护者“按推荐”）、`infra/base/index` 的 NaN 守卫抽成 `containsNaN`（`bb42ef9e`，行为不变）。发版时修正 Nest 提交序两个用例的竞争（经调用方 goroutine 转发回复再做非阻塞检查会误报，改为直接读 RetChan；只改测试，引擎不变）。

- **物理房间：Go 分配约降六成（2026-10-29，维护者批准）**：macOS ARM64 同机交替 3 轮，机关 8 房间 81.57→31.15 MB/s、520k→191k allocs/s，普通 8 房间 70.04→27.38 MB/s、451k→173k allocs/s，复制载荷逐帧字节不变（新增金样 `TestPlanFramesStayByteIdentical`、`TestRoomReplicationPipelineStaysByteIdentical`）。抓取校验改查已提交帧共享索引并删除每帧状态副本；`chunksync.Cursor` 组帧精确预算一次分配（去掉 `binary.Write` 装箱、分组 map、中间编码），基线未变时沿用旧副本，`Commit` 换下的基线 map 与临时变化表留给下一次 plan；成员视野 / 视图账本 ACK 后双缓冲，房间级 Poll 临时对象表复用；`physx.World.Step` 交换缓冲复用；量化快照载荷共用一块数组；输入命令一次预留。新增 API：`SpatialFrame.VisibleInto`、`ReplicationFrame.PlanInto`、`AppendMotionCommands`；原 `Visible` / `Plan` / `MotionCommands` 语义不变。`chunksync.Cursor` 不能按值复制后分别使用（之前也不应这样用，现在会共用复用的 map）。多房间负载测试输出新增 `MallocsPerSecond` / `AllocKBPerFrame` / `AllocsPerFrame`。见 [PHYSICS-ROOM-SERVICE §Go 分配 profile 与削减](docs/framework/PHYSICS-ROOM-SERVICE.md)。

- **物理房间：macOS ARM64 长稳与原生内存实测，每帧索引改切片再降约四分之一分配（2026-10-29）**：新增显式启用的 `TestPhysicsRoomSoak`（`ROOST_PHYSICS_SOAK_MINUTES`，缺省跳过；写 TSV 时间序列）与进程外 footprint / vmmap 采样脚本。机关 8 房间 × 20 客户端连续 20 分钟：footprint、Go 映射、goroutine、PhysX 原生堆（malloc 已分配约 9.6MiB，个数持平）稳定窗口斜率均在 0 附近，没有发现无界增长，物理 / 交付频率稳定；Linux 未测。`ReplicationFrame` 每帧状态索引由 map 改为按 ID 有序切片，新增 `ReplicationScene.AdoptFrame`（输入已有序时只读引用、不复制，从不修改调用方切片），房间提交路径用它；`SpatialFrame` 的位置 / Block 两张 map 改为切片，可见对象输出次序不变。同机交替 3 轮：机关 8 房间 30.90→23.46 MB/s，普通 27.29→19.87 MB/s，两份字节金样不变。**契约补充**：`service/physicsroom.Commit` 返回后不得再修改 `Frame.States`（房间直接用作本帧只读索引），需要保留的实现自行复制（`EntityHost` 经 `StateDAO.Accept` 本来就复制）。见 [PHYSICS-ROOM-SERVICE §长稳、RSS 与原生内存](docs/framework/PHYSICS-ROOM-SERVICE.md)。

- **Saga 压测夹具：余额核对分项、未观察终态补查、逐秒序列**（`TestRealSagaJSScanLevel`，[复现报告](docs/performance/SAGA-CLOUD-C128-REPRO-20261029.md)）：
  - 读失败 / 超时与 Nest、Mongo 不符分开计数，不再 `t.Fatal` 中断；发起方没观察到终态的笔在追平后补查，补到的计入预期。
  - 记实际加压时长与停止加压时的积压；`series` 逐秒记 WAL、投影器、积压与准入信号，脚本写 `<档>.series.tsv`。
  - 新增 `ROOST_SAGA_SCAN_DRAIN_SECONDS`（缺省 30）。只改测试与脚本，不改框架行为。
  - 原型第三轮云 c128 的积压异常已解释，余额 false 仍尚未确认。正式实现在云 Mongo 上 c128 追平 40～46s，超过 30s 门槛，已。

- **`scripts/perf/remote.sh` 缺省时长 30m → 15m**（脚本缺省，不改框架行为）：维护者规定每轮性能测量不超过 30 分钟，原缺省 30m 加环境恢复、生成工程编译、预热与全量核验整轮超过 30 分钟；15m 与近几轮实际用法一致（2026-10-20 / 10-22 夜间 Remote 80TPS × 15m，整轮约 16 分钟）。长稳照旧显式设 `ROOST_REMOTE_DURATION=24h`（`ROOST_REMOTE_TIMEOUT` 缺省 25h 不变）。
- **v1.31.0 发布后补跑 Remote 故障矩阵与生成工程验收**（只是验证，不改代码）：main `5c85223c`（Remote 链路与 tag 逐字相同）上 `scripts/test-remote-matrix.sh` 两次均 21/21、`scripts/test-remote-generated.sh` 通过，见 v1.31.0 验收补记。

### 修复

- **JetStream 日志：`DurableAckFloors` 不再信消费者副本报的待投递数（saga 分区清理守卫由“尚未确认”转为已确认并修复，设计 §16）**：
  - **原因**（nats-server 2.12.1 / 2.14.5 源码）：ConsumerInfo 由消费者 leader 回答，消费者 leader 在流的任一副本上（与流 leader 无关，R1 消费者在随机一个副本上），`NumPending` 按那台本机的流副本计数。副本追赶时它对流 leader 已有的命令报“没有待投递”，旧实现据此把 floor 抬到流末，分区清理可能删掉这条命令：步骤命令只能等协调器超时重发；**冷副本 durable 丢的是还没投影的终态，冷副本永远缺这条**。另外，没在 4s 内回答的消费者只进服务端列表的 `missing`，nats.go v1.53.1 的列表不看它、翻页错位：这个 durable 可能根本不在 floor 里（不守卫），或一直翻页到超时；R1 冷副本所在节点离线时它以零状态出现、被当成追上了。私有三节点 SIGSTOP 实测复现两种情况。
  - **现在**：先读流末，再自己翻 `$JS.API.CONSUMER.LIST`（带 `missing`），每个 durable 用 `AckFloor.Stream = a` 向流 leader 要过滤匹配、序号 > a 的第一条（`MSG.GET next_by_subj`）：有（序号 n）floor = max(a, n−1)，没有 floor = max(a, 流末)。没回答的消费者 floor 记 0（这一轮不清理）。空闲过滤 durable 照旧不挡清理；还没追上的 durable 的 floor 从 a 提到 n−1。代价：每次清理对每个 durable 的每个过滤多一次流 leader 的 `MSG.GET`。
  - **行为变化**：承载 R1 冷副本 durable 的节点停机或长时间不回答时，这条流的分区清理停住并点名告警（原来会按流末清理、丢掉还没投影的终态），节点不回来要由运维删掉这个 durable。接口与配置不变，无数据迁移。
  - **测试**：`infra/network/nats/driver` 单测 `TestDurableAckFloorsDoNotTrustTheConsumerReplicaView`、`TestDurableAckFloorsHoldUnansweredConsumersAtZero`、`TestDurableAckFloorsReadTheStreamEndFirst`；真实三节点 `TestRealLogAckFloorsDoNotTrustALaggingConsumerReplica`（`scripts/nats-cluster.sh test` 会跑，需要 `ROOST_NATS_CLUSTER_ROOT`）。

## [v1.31.0] - 2026-10-29

次版本（v1.30.0 没有单独发版，并入本版）：实体心跳、移动与行为控制，业务时间取自 ctx 与场景时间域，视野模型与 Interest 单写者，Lockstep 快照恢复，DAO 逻辑库名映射、单实体运维、别名合服与全服邮件；**Saga 协调器权威改为 JetStream 分区事件日志**（参与方回执在实体里，删除 Redis 权威、Store Service 与 DataEngine lease fence，可选 Mongo 冷副本，原生步骤推荐 pipelined + Nest 异步完成）；DataEngine 投影器按实体并行；Nest 异步完成按 handler 生效、同实体每笔事务按提交序对外可见；物理房间服务与通用 LevelComponent。**含大量不兼容变化**（线上尚未部署，不做旧进程 / 旧数据 / 旧工程兼容）；生成物最低 core 由 v1.29.0 升到 **v1.31.0**（钉 v1.29.0 时生成的 game-demo 引用的 `gameplay/heartbeat` / `movement` / `state` / `timedomain`、`wiring/sidmerge` 不存在）。

**升级必读**（细节在下面各小节，操作顺序见发布说明 §1）：

- **先停旧再起新**：用旧版本把全部 saga 跑到终态、正常停机排空 WAL，再停全部进程；删除旧的权威 Redis 数据与 `saga.*` Mongo 集合；配置删 `redis_authority` / `store_service` / `saga.redis` / `nest.pipelined.async` 等已删除的键，写 `saga.coordinators`；部署 NATS ≥ 2.12.1（生产三节点 R3 文件存储），Mongo 服务端 `transactionLifetimeLimitSeconds=20`。
- 钉 core v1.31.0，`roost project sync` + `roost generate`：Sender 去掉业务时间实参、DAO 包多 `gen_databases.go`、原生步骤改由 `saga.MustRegisterNativeStepHandler` 注册；Interest / 视野、actionflow、heartbeat、Sync `SessionLost` 等 API 按下文“不兼容变更”改。
- 配置：各服务写 `dataengine.databases`、`time.business_timezone` / `time.business_day_start`；`dataengine.projection.remote_workers` 改名 `workers`；`dataengine.startup_timeout` 缺省 60s；开发配置删 `dataengine.wal.dir`。
- 协议：Lockstep C9 v2 / CA 01、物理 Room RP2 与 native ABI 2、game-demo 10102 / 10025 / 10026，服务端与客户端一起升级。

- **Saga：原生步骤推荐 `durability=pipelined`，框架自动配好 Nest 白名单与异步完成（维护者 2026-10-29 决定，[SAGA §原生步骤的提交方式](docs/framework/SAGA.md)）**：
  - **为什么**：strict 原生步骤在锁内等 fsync，占住 Nest short 池 worker。本机 c128（正确性门槛全 0，f1bfc6ed）：strict、short=4（生产缺省）242 saga/s、short 池忙 100%、其他实体等 worker 105ms；pipelined + 异步完成、short=4 为 1350–1379 saga/s、忙 6–8%、约 70µs。只有 saga 原生步骤改用 pipelined + 异步完成；其他 handler 照旧（不写时 async），Nest 池缺省不变，不加 saga 池。
  - **生成器**：`roost add saga -native` 生成的 handler 改为 `//roost:nest rollback=undo durability=pipelined`；`roost generate` 对原生步骤 handler（参数带 `saga.NativeStep`）生成 `saga.MustRegisterNativeStepHandler(...)` 注册（其他 handler 照旧 `nest.MustRegisterHandlerWithMeta`）。新增 `framework/saga` 的 `RegisterNativeStepHandler` / `MustRegisterNativeStepHandler` / `PipelinedNativeStepHandlers` / `ResetNativeStepHandlersForTest`：运行期同样只接受 strict / pipelined。
  - **Nest 异步完成按 handler 生效**（维护者 2026-10-29 决定，不兼容）：`nest.NestOptionWithPipelinedAsyncCompletion(workers, queueCap, handlers ...string)` 只让点名的 pipelined handler 走完成泵；名单为空 = 不开异步完成（不建完成泵），没有“全部”通配。名单在引擎构造 / 实例注册 / 包级回退查找时解析成每个 handler 的标志，派发热路径不按名字查表。没被点名的 pipelined handler（业务自己声明的）保持 Phase 1：派发 worker 等票据，AfterCommit 在派发 goroutine 上、回复之前执行；有完成泵时它仍持锁在完成链上占位、AfterCommit 前等同实体前驱，所以同一实体上异步完成与 Phase 1 事务的 AfterCommit 与回复保持 LSN 序。`engine.PipelinedRuntimeConfig` 的 `Async bool` 换成 `AsyncHandlers []string`；`nest.NestOpts.PipelinedAsync` 换成 `PipelinedAsyncHandlers`。新增 / 扩展 `TestAsyncCompletionIsPerHandler`、`TestAsyncAndPhase1CompletionsKeepSameEntityLSNOrder`、`TestAsyncCompletionLeavesNonPipelinedHandlersUnchanged`（strict / async / 未点名的 pipelined 在有 / 没有完成泵的引擎上观察一致）。
  - **同实体上每笔事务对外可见的效果按提交序**（维护者 2026-10-29 决定 A，[NEST_PIPELINED_COMMIT §11](docs/framework/NEST_PIPELINED_COMMIT.md)）：之前异步完成事务（原生步骤）放锁后，同实体上紧接着提交的 strict / async / memory 事务可以先回复、先跑 AfterCommit，async 的回复还可能把原生步骤尚未持久的状态带出进程。现在完成泵按实体 ID 分片计数在途的异步完成；普通事务在仍持声明实体锁时读计数，为 0 走快路径（一次原子读，不加锁、不分配），否则在这些实体的完成链上占位，Guard 放锁之后、AfterCommit 与回复之前等前驱完成（不持锁等待；等待只指向链上更早的节点，不会死锁）。多实体按全部声明实体检查；异步完成事务仍只在主实体上占位。批量作业（心跳）遇到有在途异步完成的目标转成单目标作业，不在 worker 上等。**代价**：实体上有在途原生步骤时，该实体的普通请求最多多等一次组提交（一个 fsync），期间占一个 short 池 worker；其他实体不受影响。没有完成泵的引擎行为不变。新增 `TestOrdinaryCommitsWaitForEarlierAsyncCompletion`、`TestOrdinaryCommitOnOtherEntityIsNotDelayed`、`TestMultiEntityCommitWaitsForAsyncCompletionOnSecondaryEntity`、`TestTryBatchTargetBehindAsyncCompletionIsConverted`、基准 `BenchmarkNestHotPathCompletionPump`；`TestAsyncCompletionLeavesNonPipelinedHandlersUnchanged` 加“有在途异步完成”的第三种引擎。
  - **装配**：`wiring/dataengine` 的 Init 按本进程声明 pipelined 的原生步骤得出 Nest 的 pipelined 设置——`nest.pipelined.allowlist` 写了名单时补上这些 handler（没写 = 全部允许，不动）；Nest 异步完成名单**就是这些原生步骤**（没有就为空）。**删除配置 `nest.pipelined.async`**：异步完成的范围由原生步骤的登记决定，开关没有意义；`async_workers`（加了 help）/ `async_queue_capacity` 保留，没有 pipelined 原生步骤时不起作用。声明 strict 的原生步骤与没有原生步骤的进程不受影响。
  - **game-demo**：赠礼 saga 的 `GiftDebit` / `GiftRefund` 改为 `durability=pipelined`，配置不用改。
  - **压测**：`scripts/perf/saga-js-scan.sh` 的原生档缺省按生产推荐跑（pipelined + 异步完成，short 池 = GOMAXPROCS = 4），计划里保留 `native-forward:128@strict4` / `@strict64` 两个 strict 对照档，去掉单独的 `native-pipelined:128`；`summary.tsv` 加 durability / async / short 池 worker 数 / 忙占比 / 平均等 worker 列。`TestRealSagaJSScanLevel` 结果加 `durability`。`framework/saga` 真实用例的参与方**缺省就是生产方式**（pipelined + 异步完成点名步骤 handler），strict 改为显式选项：`ROOST_SAGA_PT_STRICT=1` 让整批真实用例（含 kill -9 子进程）改用 strict，`@strict<N>` 对照档用它；新增 `TestRealJetStreamParticipantKill9Strict` 固定用 strict，保留 strict 路径的真实崩溃重启覆盖。**删除 `ROOST_SAGA_SCAN_PIPELINED_ASYNC`**。只做过冒烟，整轮由维护者跑。
  - **心跳不再支持 pipelined**（维护者 2026-10-29，不兼容）：只有 saga 原生步骤真正需要 pipelined。`gameplay/heartbeat` 删除 `heartbeat.beat.pipelined` handler，`Register` 带 `WithDurability(nest.DurabilityPipelined)`（或任何不认识的级别）返回新的 `heartbeat.ErrUnsupportedDurability`；支持 memory / async / strict。仓库内没有生产调用方，也没有配置项能把心跳映射到 pipelined。心跳的 `TestPipelinedBeatDoesNotUseAsyncCompletionOfNativeSteps` 换成 `TestRegisterRejectsUnsupportedDurability`。Nest 本身仍允许其他 handler 声明 pipelined（维护者选择按 handler 自由）。升级：用了 `WithDurability(nest.DurabilityPipelined)` 的心跳改选 async 或 strict。
  - **升级（已有生成工程）**：项目未上线，不做兼容。重新 `roost generate` 后原生步骤改由 `saga.MustRegisterNativeStepHandler` 注册，行为不变（原来写 strict 的仍是 strict）。要采用推荐：把原生步骤 handler 文件（`game/handler/<saga>_<step>.go` 与 `_compensation.go`，业务文件、生成器不改写）的 `durability=strict` 改成 `pipelined`，并**删掉服务配置里的 `nest.pipelined.async`**（生成的 dev、prod 示例与 k8s Secret 示例各一处）——这个键已删除，运行期不再读它，`roost doctor` 的 config-schema 检查按“没有任何框架 Mod 声明的键”报 FAIL。写了 `nest.pipelined.allowlist` 名单的不用手工加原生步骤。

- **Redis：删除只被测试使用的 API（2026-10-29 测试审计跟进，维护者“按推荐”，不兼容）**：
  - **删除**：`infra/storage/redis` 的 `IScript`（没有实现也没有使用者）、`IDistLock` / `IDistLockFactory` / `ErrLockNotHeld`、`EvalCall` / `DurableEvaler` / `DurableBatchEvaler`；`redis/driver` 的 `DistLockFactory` / `NewDistLockFactory` / `AutoExtendLock` / `ErrDistLock*`、`Client.EvalDurable` / `EvalBatchDurable`（脚本 + 同连接 WAITAOF）与 `Assembly.Locks`。Redis 权威删除后它们没有生产调用方，`redis.lock` capability 早已不发布；只测它们的用例随之删除（`lock_test.go`、`lock_integration_test.go`、`lock_toxic_integration_test.go` 整个文件，`close_test.go` / `client_test.go` / `no_replay_test.go` / `write_lost_reply_integration_test.go` 里的锁与 WAITAOF 用例）。`EvalReplicated`（WAIT，L2 墓碑用）与 `IVersionedLock` 不变。
  - **升级**：项目未上线，不做兼容。进程 / sid 级单例用 App 单实例锁（`singleton.enabled`），需要隔离旧持有者的键级锁用 `IVersionedLock`；需要 WAITAOF 的从 Git 历史取回（`git show 1a439973:infra/storage/redis/driver/client.go`）。
  - **同批的测试与工具跟进**：`scripts/perf/jetstream-probe.sh` 删除静默空跑的 Saga 背景分支（它跑的 `TestRealSagaPerformance` 已在 saga 第 4 批删除），Mongo 事务成为唯一背景，每段核对用例确实运行，`ROOST_JS_PROBE_BACKGROUND=saga` 被拒绝；saga 压测入口是 `scripts/perf/saga-js-scan.sh`。新增 `codegen/scripts/awaitflow-runtime.sh`（awaitflow 生成链路：重新生成无漂移 + `go test -race` + glsvet），ci.yml generated-code job 无条件调用。`wiring/dataengine` 的 `TestRealSagaReceiptTransactionThroughput` 改名 `TestRealReceiptTransactionThroughputOnOneDocument`。

- **Saga：可选的 Mongo 冷副本；删除原型目录，正式压测入口就绪（设计 §13 第 6 批与第 7 批的清理部分）**
  - **冷副本（缺省关闭）**：新配置 `saga.cold_copy.{enabled,terminal_only,collection,batch_size,max_wait}`（缺省 false / true / `sagas` / 256 / 50ms，库是 `saga.database`）。开启后协调器进程（sid 在 `saga.coordinators` 里）在每条 saga 流上建 durable `<stream>_G<g>-cold-copy`（R1 内存），把终态事件（`terminal_only=false` 时全部事件）批量投影进 Mongo；每条写按“同一生版本更大 / 更晚的一生”门控，写成功后逐条 ack。`Get` / `GetByBusinessKey` 在所有者内存里没有这条记录时回落读它，`List` 补上内存里没有的 ID；冷副本**不参与唯一性与任何判定**（启动判定补查、`WaitTerminal` 只看内存），所有者不可用仍返回 `ErrPartitionUnavailable`。冷副本 durable 是分区清理守卫（找不到就不清理，投影器 5s 内重建）。开启冷副本的进程必须有 Mongo Mod（配置检查拒绝）。新指标 `saga.cold_copy.*`（OBSERVABILITY）。
  - **接口**：`fnats.JetStreamConsumerConfig` 加 `Replicas` / `MemoryStorage`（消费者状态的副本数与内存存储，0 / false 跟随流，原有消费者不变）；`saga.AssemblyConfig.ColdCopy`、`saga.Options.ColdCopy`、`saga.ColdCopy` / `ColdCopyProjector` / `ColdCopySettings` / `ColdCopyDurable`；分区列表查询加可选字段 `known` / `held`（WireVersion 不变；未上线，不考虑新旧协调器混跑，混跑时开了冷副本的 `List` 可能把旧进程持有的 ID 也从冷副本补一份）。
  - **运维**：关掉冷副本后要删掉每条流上的 `-cold-copy` durable，否则它一直挡住分区清理；冷副本写不进 Mongo 时清理也停住。
  - **清理（第 7 批代码部分）**：删除原型目录 `scripts/perf/saga-jslog-proto/`（历史报告与样本保留，取回用 `git checkout c565c81b -- scripts/perf/saga-jslog-proto`）；新压测入口 `scripts/perf/saga-js-scan.sh`（设计 §12：私有三节点 R3、私有 mongod、正式参与方路径、每档 30s、整轮 ≤ 30 分钟，`smoke` 模式一档 3s）与它逐档调用的 `TestRealSagaJSScanLevel`，**只做过冒烟、正式一轮尚未跑**；原型变异 `noadmit` 迁移为 `ROOST_SAGA_MUTATE=noadmit`。
  - **升级**：无数据迁移；不开冷副本时行为不变。

- **DataEngine：删除 lease fence 机制；`dataengine.startup_timeout` 缺省 60s（saga 设计 §13 第 5 批，不兼容，升级必读）**：
  - **删除**（选项 L-A）：saga 第 4 批之后没有生产路径再写 lease fence 回执（原生步骤回执在实体里），DataEngine 里的整套机制删除——`dataengine.LeaseFence` / `NewLeaseFenceReceipt` / `DecodeLeaseFenceReceipt` / `LeaseFenceReceiptNamespace` 与字段常量、`ErrFencedEntityPending`、`ErrInvalidLeaseFence`；`engine.FenceOutcomeProjectionStore`、`MongoStore.ProjectFenced`、`ErrRemoteLeaseFenceUnsupported`、`ErrRetiredRemoteLeaseFenceRecord`；`ProjectorStats.FencedEntities` / `FencedAdmissionRejected` / `StaleEvictions`；指标 `dataengine.fence.skipped.total`、`dataengine.fence.evictions.started.total`、`dataengine.fence.evictions.failed.total`（告警基线第 8 条随之作废）；事务标记不再写 `skipped`。自定义投影存储包装过 `ProjectFenced` 的，改为只包 `Project`。strict / async / pipelined、投影冲突 fail-stop、Remote 的行为不变。
  - **`dataengine.startup_timeout` 缺省 30s → 60s**（维护者 2026-10-29“按推荐”）：被 kill -9 的进程留下的 Mongo 事务最晚在 1.5 × `transactionLifetimeLimitSeconds`（部署要求 20s → 30s）才回收，30s 期限没有余量。启动排空的有界重试跟随这个期限；直接装配、没给期限的调用方仍是 2 分钟上限。生成器的部署启动等待随之变长：打开单实例锁的服务 install.sh / rollback.sh 的 `HEALTH_ATTEMPTS` 与 compose healthcheck 的 `start_period` 各加 30s（`roost project sync` 重新生成）。
  - **`saga.coordinators` 保持只写 sid**（维护者 2026-10-29“按推荐”）：部署规则“一个 sid 只能在一种服务类型里装 saga Mod”写进 [SAGA.md](docs/framework/SAGA.md) 与配置说明；违反时两种类型的同号进程认领同一组分区、一方被期望序号隔离并 fail-stop。没有启动期检查（原因见设计 §13.4）。
  - **升级**：项目未上线，不做兼容。旧版本 WAL 里带 lease fence 回执的记录不再识别（会被当普通回执投影、业务修改照常生效），**升级前用旧版本排空 WAL**（正常停机 `Shutdown` 即排空；第 4 批的“先停旧再起新”已要求所有 saga 到终态）。配置里显式写了 `dataengine.startup_timeout: 30s` 的按需改为 60s，并同步部署侧的启动等待。
  - **测试**：删除 / 改写的用例与覆盖它们的保留用例逐条记在设计 §13.4；新增 `TestCheckpointTerminalWakesWaitersOfOtherPendingRecords`、`TestEntityUnloadResyncsSubscribersFromMongo` / `TestEntityUnloadWithoutAuthorityRetractsSubscribers`、`TestStartupDrainDeadlineFollowsTheCallerAndCapsOnlyWithoutOne`、`TestDataEngineStartupTimeoutDefaultOutlastsALeftoverTransaction`；真实 Mongo 的 `TestRealMongoSpecialRecordsReplayExactlyOnceAfterLostCheckpoint` 改用不带 fence 的回执记录（`projector_replay_integration_test.go`）。

- **Saga：切到 JetStream 协调器，删除 Redis 权威、Store Service 与旧原生路径（设计 §13 第 4 批，不兼容，升级必读）**：协调器的权威是 JetStream 分区事件日志（每分区一个写者、期望序号隔离、快照 + 日志重放），参与方回执在被改的实体里（原生步骤）或 Mongo 收件箱（Mongo 步骤），结果直接发回命令所属分区。契约见 [SAGA.md](docs/framework/SAGA.md#协调器jetstream-分区事件日志)。
  - **删除**：`framework/storeservice`、`wiring/storeservice`、`wiring/redis` 的 `AuthorityMod`、`mods.ModRedisAuthority` / `ModStoreService`；saga 的 Redis 存储与 Lua、Mongo 协调器存储 / 冷副本、`DataEngineStepInbox`、操作状态文档、completion effect 与它的消费者、`BindCommand` / `EmitCompletion`、`Lease` / `OutboxRecord` / `NewID`；错误 `ErrConflict`、`ErrDurabilityUnconfirmed`、`ErrRedisAuthorityMismatch`；`infra/storage/redis` 的权威探针、`DurableScriptBatch`、流读取；脚本 `it-redis-aof.sh`、`saga-scan.sh` / `saga.sh` 与配套分析脚本，`mirror-local.sh` 不再起权威 Redis。配置 `redis_authority.*`、`store_service.*`、`saga.redis.*`、`saga.coordinator_workers`、`saga.lease_duration` 等旧键全部删除（写了会被未知键检查拒绝）。
  - **定名**：`JetStreamEngine` → `Engine`、`NewJetStreamEngine` → `NewEngine`、`JetStreamOptions` → `Options`、`SubscribeJetStreamMongoStep` → `SubscribeMongoStep`、`LogWireVersion` → `WireVersion`（= 2）；`StartRequest` 不再有 `ID`（ID 由类型与业务键派生）；`saga.Assemble(log, raw, jetStream, cfg, …)`；新增 `saga.InspectPartitions`（合服检查离线重放）、`OpenLoadBucket`、`Engine.FailureCause`。
  - **配置**：`saga.coordinators`（必填，跑协调器的 sid 列表，按 sid 静态分区）、`saga.partitions`（16）、`saga.stream_groups`（4，每流 ≤ 50 分区）、`saga.replicas`（生产必须 3）、`saga.terminal_retention`（1h）、`saga.receipt_retention`（168h）、`saga.publish_unknown_budget`（30s，≥ 21s）、`saga.admission.*` 等，规则见 `wiring/saga` 的声明；生产要求协调器进程 `singleton.enabled=true`，准入开启时 `dataengine.projection.max_unacked_records ≥ 4 × saga.admission.high_records`（生成器写 20000）。saga Mod 依赖 NATS，不再依赖 Mongo / Redis；Writer = `<sid>-<单实例锁 incarnation>`。
  - **行为**：`ErrBackpressure` = 这次没有建立，用同一请求重试（维护者选项 A）；启动结果未知 = `ErrStartUnconfirmed`（意图已持久，同一请求重试安全）。原生步骤成功的 `Completion.Data` = 这一步的命令载荷（维护者 2026-10-29 选 A）：迟到成功的补偿命令带上原载荷，demo 赠礼 saga 的迟到成功不再进 `ManualRequired`（修前单元用例三处补偿载荷为空）。终态在内存保留 `saga.terminal_retention` 后剪掉，业务键唯一性只在保留期内成立；冷副本在第 6 批。
  - **遗留 Mongo 事务（设计 T-A）**：参与方 `Steps.Start` 只读探测 Mongo `transactionLifetimeLimitSeconds`，长于缺省步骤预算窗口时 WARN 并计 `saga.step.mongo_txn_lifetime_exceeds_budget`（`fmongo.IMongo` 新增只读 `GetParameter`）；DataEngine 启动排空失败时在 `dataengine.startup_timeout` 内退避重试（`dataengine.startup_drain_retry_total`；调用方没给期限时上限 2 分钟）。
  - **生成器与 demo**：catalog 去掉 `redis_authority` / `store_service`；saga 依赖 mongo、nats；开发 compose 的 Redis 回到普通 everysec、NATS 用 `nats:2.12-alpine`；game-demo 的 Player DAO 加 `saga_receipts` 字段与 `saga_receipts.go`，赠礼查询改 `GetByBusinessKey`。
  - **合服**：`wiring/sidmerge` 的 saga 检查改为离线重放 `saga.stream` 的全部分区（协调器要先停），检查名 `saga:<stream>`。
  - **升级**：项目未上线，不做兼容。**先停旧再起新**：用旧版本把所有 saga 跑到终态，停全部进程；删掉旧的权威 Redis 数据与 `saga.*` Mongo 集合（新版本不读）；配置删除 `redis_authority` / `store_service` / `saga.redis` 段，写 `saga.coordinators`；部署 NATS ≥ 2.12.1（生产三节点 R3 文件存储）；Mongo 服务端 `transactionLifetimeLimitSeconds=20`；用新的生成器重新生成或手工补上实体回执字段。
  - **测试**：按设计 §11 迁移，删除的用例与覆盖它们的保留用例逐条记在设计 §13.3；新增分区定时不变量（`checkTimers`，只在测试里查）。

- **（第 4 批已接线、旧路径已删）Saga：参与方新路径第 3 批（设计 §13.2，回执放在实体里，与旧收件箱并存、未接线，Redis 版 saga 照常）**：`framework/saga` 新增 `StepReceipt` / `StepReceipts` / `StepReceiptHost`、`NativeStep.Begin`（旧路径上是空操作）、`RunNativeStep`、`SubscribeNativeStep`、`SubscribeJetStreamMongoStep`（暂名）、`MongoStepInbox`（按操作回执 + Mongo 写冲突串行）、`LoadPublisher`；`StepConsumerConfig` 加 `NativeWorkers` / `ReceiptRetention`；`framework/nest` 加只读 `CurrentDispatchHasRemoteWriteBatch`；新指标 `saga.admission.signal_failures_total`。生成器：`roost add saga -native` 给锁的实体主 DAO 加 `SagaReceipts map[string][]byte`（persist）并生成 `game/entities/<x>/saga_receipts.go`（只在缺失时创建）；Nest 生成器对带 `saga.NativeStep` 参数的 handler 在业务函数之前插入 `step.Begin(第一个锁目标)`，并要求 `durability=strict|pipelined`、单一锁目标（已有生成工程重新生成后多这一行，旧运行时下不改变行为）。两处修复：NATS 驱动 `DurableAckFloors` 对空闲的过滤 durable 报流末序号（原来停在 0，saga 分区永远清不掉日志）；JetStream 协调器按墙钟判定定时条目是否到期（原来与时间轮的墙钟不一致，参与方停机时重试定时器会丢、saga 卡在 waiting）。均是未接线的新代码，升级无动作。

- **（第 4 批已接线并定名 `Engine`）Saga：JetStream 协调器第 2 批（设计 §13.1，新 Engine 暂名 `NewJetStreamEngine`、未接线，Redis 版 saga 照常）**：判定逻辑抽成纯函数 `framework/saga/transition.go`（`planTransition`、`planDue`、`planResume`、`planCompensate`、`judgeCompletion`、`judgeHistory`、`applyCompletion` 等），Redis 引擎改为调用它们，现有 saga 测试零改动全过。新增分区单写者协调器（`log_layout` / `log_wire` / `partition` / `partition_replay` / `wheel` / `admission` / `query` / `terminal_watch` / `jetstream_engine`）：分区事件 fenced 发布、结果未知判定、10176 立即重发、流满与被隔离 fail-stop、快照 + 清理 + 重放（快照不兼容拒绝启动）、准入（LoadBucket 开 `LimitMarkerTTL`、本机时钟判过期、初始化 fail-closed）、`WaitTerminal`。`Layout.Validate` 要求每条流的分区数 ≤ 50（服务端同流在途原子批上限）。`Record` 加 `StartAttempt`、`Command` 加 `Partition`（零值不进旧线格式）；新错误 `ErrStartUnconfirmed`、`ErrStartIdentityReused`、`ErrPartitionUnavailable`、`ErrReceiptsExpired`、`ErrSnapshotIncompatible`、`ErrLayoutMismatch`、`ErrPartitionFenced`、`ErrPublishUnknown`、`ErrPartitionRejected`；新指标见 OBSERVABILITY（`saga.partition.*`、`saga.query.*`、`saga.completion.unknown_saga_total`、`saga.log.purge_blocked_seconds`、`saga.admission.hint_failures_total`）。NATS 驱动把 10158（同 MsgID 的前一次提交还在处理）归为 `ErrLogOutcomeUnknown`。`scripts/nats-cluster.sh test` 同时跑 saga 的真实用例。

- **NATS：JetStream 日志原语 `JetStreamLog`（Saga 协调器权威改为 JetStream 事件日志第 1 批，设计 §3.2，新能力暂无调用方，Redis 版 saga 照常）**：`infra/network/nats` 新增接口 `JetStreamLog`（`EnsureLogStream`、`PublishFenced`：单条或原子批量、首条带通配期望序号；`LastMsg`（流 leader 读）、`ReadRange`、`Follow`（有序消费者）、`Purge`、`DurableAckFloors`、`KeyValue`、`Objects`、`RequestMany`、`ServerVersion`），发布结果分“已持久 / `ErrLogOutcomeUnknown` 结果未知 / 确定没写入（`ErrLogWrongLastSequence` 10071·10164、`ErrLogDuplicateBatch` 10201、`ErrLogBatchIncomplete` 10176、`ErrLogBatchTooLarge` 10199 或超过 1000 条、`ErrLogRejected`）”；实现在 `driver.JetStreamLogClient`（`Assembly.Log`），Wiring 的 NatsMod 发布为能力 `nats.log`（`mods.ModNatsLog`）。`JetStreamPublishOptions` 增 `Headers`（以 `Nats-` 开头的键拒绝）。**需要 nats-server ≥ 2.12.1**（2.12.0 的原子批拒绝批内 MsgID），`EnsureLogStream` 强制。原子批上限按服务端源码与实测：每批 ≤ 1000 条、无总字节上限（单条 ≤ max_payload）、每条流同时打开的批 ≤ 50。真实三节点用例 `jetstream_log_real_integration_test.go`（`-tags integration`，含 leader kill -9：已确认的写不丢、结果未知经重发判定）与私有集群脚本 `scripts/nats-cluster.sh`（`test` 一键跑）。

- **DataEngine 投影器按实体分片并行投影（维护者 2026-10-27 方案 A，分支 `feat/projector-entity-parallel`，配置改名）**：投影器不再一次只有一个 Mongo 调用在途。一轮回放的记录按冲突键（文档 `_id`、回执 / lease fence 协调文档身份、effect ID、事务 ID）分成互不相干的组，分给至多 `dataengine.projection.workers` 条通道同时投影，通道内照常合批；有交集的记录保持 WAL 顺序，checkpoint 只确认连续成功前缀，前缀之后已投影的记录靠事务标记幂等重放（设计）。
  - **配置**：`dataengine.projection.remote_workers` 改名为 `dataengine.projection.workers`（`ProjectorOptions.RemoteProjectionWorkers` → `ProjectionWorkers`），范围 1～64，缺省 8，1 = 串行（含 Remote）。旧键不再读取（写了也被忽略），未上线不做兼容；Remote 记录并行并入同一调度器（删除 `remoteProjectionWindow` / `projectRemoteWindow`）。并行时一轮最多读 `batch_records × workers` 条（字节上限 `read_bytes` 不变）。
  - **语义**：effect 暂存顺序不变（带 effect 的记录之间仍按 WAL 顺序，所以 saga 原生步骤这类全部带 effect 的负载仍串行）；是否放宽为“按实体有序”待维护者决定。投影冲突 fail-stop、`OnFatal`、`Flush`、`ManualReplay`、关闭、原生步骤与运维卸载屏障不变。单 mutation 快路在并行窗口里只给“窗口内同键最后一条”，其余写事务标记。通道静态分配、不逐条补位（原 Remote 窗口的逐条补位随之取消），一个慢调用只拖住所在通道与本窗口的确认。
  - **接口**：新增 `engine.ParallelProjectionStore`（`MongoStore` 实现）、`ProjectorStats.ParallelWindows` / `ParallelLanes`、指标 `dataengine.projector.parallel_window.{total,lanes.total,records.total,truncated.total}`；`OnEffectsStaged` 可能被并发调用。
  - **测试与脚本**：`projector_parallel_test.go`（顺序、失败前缀与重启幂等、fatal、快路条件）、真实副本集 `TestRealMongoParallelProjectionReplaysSuccessfulSuffixAfterRestart` 与吞吐夹具 `TestRealMongoProjectorParallelThroughput`（`-tags integration`），`scripts/perf/projector-parallel.sh`（local / cloud，输出脱敏）。实测见 [性能报告](docs/performance/PROJECTOR-ENTITY-PARALLEL-20261027.md)。

- **（已被上面的第 4 批取代，Redis 权威从未发版）Saga 协调器存储迁到 Redis 权威（Redis 权威设计 v2 第 2 步 2a / 2b，分支 `feat/redis-authority-2ab`，不兼容，升级必读）**：协调器的记录、领取租约、命令 outbox、completion 回执、操作 tombstone 与迟到告警标记从 Mongo 迁到单主权威 Redis（`framework/saga.RedisStore`）。每次状态变化是一个先全部校验再写的 Lua 脚本，与同连接 `WAITAOF` 一次往返提交；WAITAOF 没确认返回 `ErrDurabilityUnconfirmed` 并 fail-stop。Mongo 降为冷副本（`MongoStore` 只读），由新的 Store Service（`framework/storeservice` + `wiring/storeservice`，Mod `store_service`）按分区并行、批量投影（每批不超过 3 次 BulkWrite，版本单调），并驱逐已投影、过了保留期的终态记录；冷记录要写时先装回。原生结果 / 启动 / 结果流消费者可并发（缺省 8 / 4 / 8）。契约见 [SAGA.md](docs/framework/SAGA.md)「协调器存储：Redis 权威」，实施结果与压测见 设计 v2 §13。
  - **新依赖与配置**：新 Mod `redis.authority`（`wiring/redis.NewAuthorityMod()`，配置 `redis_authority.addr` / `password` / `db` / `pool_size`（64）/ `min_idle_conns`（8））；实例必须单主、`appendonly yes`、`appendfsync always`、`no-appendfsync-on-rewrite no`、`maxmemory-policy noeviction`，启动探针强制（推荐独立实例；可与 `redis.addr` 相同，只要满足契约）。不支持 Sentinel / Cluster 自动切主。saga 新键：`saga.redis.key_prefix`（**必填**，凡读 saga 配置的进程都要写）、`saga.redis.partitions`（16）、`waitaof_timeout`（1s）、`terminal_retention`（15m）、`business_key_guard`（10m，不小于 10 × `saga.store_timeout`）、`max_projection_backlog`（20000）、`saga.result_workers`（8）、`saga.result_effect_workers`（8）、`saga.start_effect_workers`（4）；新键 `store_service.batch_size` / `lease_duration` / `block` / `max_partitions` / `owner`。删除 `saga.collections.outbox`。`redis_authority.pool_size` 必须不小于本进程 saga 并发与 Store Service 分区循环之和（配置检查强制）。
  - **API**：`saga.Assemble(mongo, authority, jetStream, cfg, …)` 加权威 Redis 参数；`AssemblyConfig.Redis` / `Failure`；`Assembly.Store` 改为 `*RedisStore`、新增 `Assembly.Copy *MongoStore`；`wiring/saga.Mod.Store()` 返回 `*RedisStore`、`Locations` 加 `Redis`；`MongoStore` 不再实现 `Store`；新错误 `ErrDurabilityUnconfirmed`、`ErrBackpressure`、`ErrRedisAuthorityMismatch`；`Store.AckOutbox` / `NackOutbox` 遇到已被关闭操作或新尝试删掉的命令返回 nil（原为 `ErrConflict`）；`NestCompletionConsumerConfig.Workers`、`NestStartConsumerConfig.Workers`。驱动 `fredis` 加 `DurableScriptBatcher`、`StreamReader`、`HashFieldsReader`、`ScriptLoader`、`ServerInspector`、`CheckAuthority`、`LuaScript`。
  - **生成器**：catalog 加 `redis_authority`、`store_service`（saga 依赖两者，与协调器同进程注册）；开发 compose 的 Redis 在项目有权威 Redis 时按 AOF always + noeviction 起；`roost.yaml` 文档的 Mod 表同步。game 服务多两个 Mod，生成的停机总预算相应加 6s。
  - **合服**：`wiring/sidmerge` 的“全部 saga 终态”改读权威 Redis，并要求所有投影分区积压为 0（合服前先停协调器与 Store Service）。
  - **升级**：项目未上线，不做兼容。升级前用旧版本把所有 saga 跑到终态（新版本的启动守卫拒绝“Mongo 有非终态、Redis 是空的”）；部署权威 Redis；配置 `redis_authority.*`、`saga.redis.key_prefix`；先停旧再起新。Mongo 里旧的终态 saga 文档留作冷副本、可以冷读；旧 `_saga_outbox` 集合废弃，确认为空后可删。
  - **性能（本机 macOS，未达 2a 门槛）**：协调器每笔 Mongo 操作降到 0（只剩启动的业务键守卫读），Mongo 步骤两步每笔前台 Mongo 命令 50 → 19；但权威 Redis 与 Mongo 同盘时，每次写的 `F_FULLFSYNC` 让 Saga 吞吐低于旧实现（Mongo 步骤饱和约 0.4～0.5 倍、原生约 0.8 倍）。生产上权威 Redis 应独占一块盘，Linux 上未测。
  - **测试与脚本**：`scripts/it-redis-aof.sh`（私有 AOF always Redis）；`scripts/mirror-local.sh` 起权威 Redis 并导出 `ROOST_SAGA_IT_REDIS_ADDR`；`saga-scan.sh` 加 `ROOST_SCAN_STORE=redis`、每笔 Mongo 往返与 Redis 脚本计数、终态复读与冷热核对；单元用例经 `redistest.AOFAddr` 用私有 `redis-server`（本机没有时跳过）。

- **物理验收宿主收敛为正式服务**（维护者 2026-10-26：viewer 应是一个 service，逻辑重合就不需要）：删除 `cmd/physics-viewer`，它的 room / physics-service / gate-room / crowd 场景与物理房间服务重合，且让根包 `TestCoreDependencyBoundary`、`TestCoreContractsDoNotLinkDrivers` 变红（core 层的 `cmd/` 引入 wiring 与 NATS driver，提交 ce49b3c3）。新增 `wiring/physicsroom.NewEntityHostMod`（按 `physicsroom.*` 配置建 EntityHost 与房间 Service 的 owner Mod）与 `PlayerIngress`（Game 侧首输入 Join、唯一 Relay、Submit、随连接释放，作为 Mod 接 `wiring/gate.NewGameIngressMod`）；`Relay` 的出站参数放宽为 `Pusher` 接口（`*gateway.GameIngress` 照常传入）。本机运行入口改为 `wiring/physicsroom/cmd/physicsroom-local` 的 physicsroom / game / gate 三个 App 服务，GoLand 用 Physics Service / Game / Gate / Stack；**本机调试除 NATS 外还需要 Redis（单实例锁）与 etcd（Gate 发现 Game）**，直连 TCP 的 room 场景（PR01 协议、`.run/Physics Room`）删除。原生与 Unity 数值对照保留为 `scripts/physics/comparison-host`，`run-viewer-server.sh` / `verify-viewer.sh` 改为构建 `artifacts/physics-comparison-host`；crowd 宿主及 `measure-crowd.py`、`verify-crowd.sh` 删除，Crowd.unity 不再有服务端。修复 `physicsroom.NewClientMod` 依赖写成能力名 `bus`、经 App 装配启动即报 unknown mod dependency（改为 NATS Mod）。见 [物理房间 service §本机三进程](docs/framework/PHYSICS-ROOM-SERVICE.md)。

### SLG 深化夹具选择性收录

- 维护者 2026-10-27 决定选择性收录学习分支 `fix/core-game-server-review` 的 SLG 深化夹具：只收 main 没有覆盖、且验证框架真实契约的部分，并入 `scripts/testdata/slg/alliance` 与 `scripts/test-slg-generated.sh`，不建第二套夹具。收录一项：普通 Bus RPC 的接收端期限——框架现行契约是 `dispatchRpc` 用接收端 Bus 的基础 context，调用方 `CallTo` 的 deadline 不传到接收端；业务自注册的 RPC 用 `receiverBudget`（`rpc_budget.go`，源自分支 `b6f9b524`）给整次处理自己的预算，预算到期或成功返回时已过期都不回复成功。新用例 `TestAllianceReceiverBudgetRejectsLateSuccess`（缺省模式）与 `TestSLGAllianceRPCReceiverBudget`（`ROOST_SLG_REAL=1`，真实 NATS 上核对调用方超时返回时接收端仍在运行），已登记根包门禁。其余深化内容与 main 夹具或框架测试重复、或只是业务接法，不收；逐项去向见 [SLG-INTEGRATION §7.7](docs/framework/SLG-INTEGRATION.md)。

### 通用 LevelComponent

- 新增 `gameplay/level`：固定版本定义、多活动 Stage、强类型 ECA 与作用域变量、宿主逻辑定时器、提交后动作请求及代际回执；配置和运行预算有界，事务草稿整体发布，支持瞬态／持久 DAO。
- UGC 闯关与 PvE 波次使用同一组件和两套 JSON；正式生成 Entity／Sender 消费者验证装配、回滚、到期和回执。使用与验证边界见 [Level 手册](docs/framework/LEVEL-COMPONENT.md)。不移植旧接口，不将能力测试替身写成实际物理重生或永久发奖。

### Room 共享索引与多房间测量

- 房间静态形状/轨迹索引在建房时固定，状态索引每个已提交帧构建一次供所有接收者共享，输入确认改为按 ID 查询；成员 ACK 基线仍独立。
- 新增输入所有权回归、重复构建/共享规划微基准及显式启用的 1/4/8 房间原生/Nest 负载，输出实际频率、载荷、阶段时延与 Go 分配/GC。
- 71 对象微基准中规划分配由 37,688 降至 19,064 B/op；完整链路和多房间短测边界见 [现行手册](docs/framework/PHYSICS-ROOM-SERVICE.md)。不改变网络/native ABI，不把逻辑客户端短测写成生产容量。

### Room 轮询调度修复

- Gate Relay（以及当时 viewer 的 direct Room，已随 main 删除）改为从 Poll 响应完成后安排下一次 50ms 轮询，避免固定 ticker 与服务端 50ms 限流叠加，在 RPC 抖动时产生空轮询和交付频率下降。
- 保留 pending/ACK 与出站失败清理契约，不放宽服务端频率限制。真实 Gate 回归注入交替 15ms 延迟，修前出现提前轮询，修后连续三轮通过；不承诺高 RTT 下仍达到 20Hz。

### Room 接收者分频与轨迹显示

- 默认按近/中/远分频，保护自己、抓取关联、大包围体和快速接近对象；远处裁剪速度，升档、跨区与重连立即恢复基线，ACK 才提交分频计划。
- 固定关卡运动学轨迹在远处按约 1Hz 校准，Unity 按对象采样时间插值及重建轨迹，停收帧后停止推进；动态约束对象仍使用权威状态。
- **升级需先停旧再起新**：Room 改 RP2（状态位显式标记省略字段/轨迹），完整对象仍 34 字节、native ABI 仍 2；同步 viewer 全部源码并重新连接，旧 RP1 明确拒绝，无持久数据迁移。
- 新增有界标签的载荷/字段/档位/ACK 指标及 Go/C# 轨迹金样。同帧 Crowd 载荷较上一轮再降约 26.1%；降频的状态延迟与量化误差分开记录，边界见 [Room 手册](docs/framework/PHYSICS-ROOM-SERVICE.md#按接收者分频字段裁剪与轨迹显示)。

### Room 同步带宽

- 输入采样确认改为接收成员私有 RP1 帧头；pending 重试保留同帧确认，其他玩家的序列/代际不再广播。
- 网络对象先量化再比较，完整对象 34 字节；通用 chunksync 新增 RC2 字段增量，首次可见/迁移/重连用完整字段，坏补丁原子拒绝。RC1 对照接口保留。
- Unity 配套量化解码与私有确认，Go/C# 共享金样；同一批 PhysX/AOI 帧的载荷降低约 51.7%，单轴位置误差约 5mm，非生产容量测量。
- **升级需先停旧再起新**：Room 与 Unity viewer 同步更新并重连；native ABI 保持 2，无持久数据迁移。协议与验证范围见 [物理房间手册](docs/framework/PHYSICS-ROOM-SERVICE.md)。

### UGC 物理闯关与 Unity 输入预测

- PhysX 增加 Static/Dynamic/Kinematic、运动学目标、动态 Box、Distance 与 Hinge 关节、有限马达；Room 按固定 tick 驱动关卡轨迹并验证抓取/释放和过期。跳跃使用独立期限，修复移动输入为旧跳跃续期的问题。
- Level JSON 以白名单、预算、版本和 SHA-256 固定房间内容；Gate 返回关卡及控制对象，Unity 按描述建场景，附可导出的升降台/转杆/马达锤/抓取示例。
- Unity 增加有界本地预测和权威纠偏；快照携带实际采样输入序列、有效标记与成员代际，防止用 RPC 接收确认代替模拟确认及重连序列混淆。
- **升级需先停旧再起新**：native ABI 2、物理身体载荷 53→70 字节；重建 native/Go 并同步 Unity 全部 viewer 源码，旧协议不混跑。无持久房间迁移。
- Linux 原生行为、受影响 race、真实 Gate/NATS/TCP/Nest 联合链和 C# 预测核心已验；新增 Unity 编辑器交互、WAN 和多房间容量未验。玩法/协议/命令/边界见 [现行手册](docs/framework/PHYSICS-ROOM-SERVICE.md)。
- 同步固定分支后修正已合并性能报告的旧链接。
- **合入 main（2026-10-27）**：随 main 的 `cmd/physics-viewer` 收敛（a5cae602），分支对 viewer 的改动移到正式装配——`grab_target` 解码与 `RoomInputAck`（成员代际）进 `wiring/physicsroom.PlayerIngress`，新增可选内容握手 `PlayerIngressConfig.ContentMessageID` / `Content`；关卡加载改为 `physicsroom-local game --level`、`export-level` 子命令；`TestRealGateUGCLevelAndInput` 与多房间负载测量移到 `wiring/physicsroom`；`measure-crowd.py` 随 crowd 宿主删除。分支原把 `cmd/physics-viewer` 归为 wiring 层的门禁放宽未合入（门禁规则不变）。

- Physics 本地调试：GoLand 分离 Gate 与 Physics Service 进程，Unity 默认经过正式 Gate/NATS/RPC 链路；增加 Protobuf 控制输入与可配置 Debug 日志。

- PhysicsRoom：接入可复用 RoomEntity / EntityHost，Nest Guard 提交和关闭回收；新增服务器落地跳跃与一次性输入语义。Unity Room 场景增加方向/跳跃按钮及键盘控制，保持 20Hz AOI Chunk 同步。需要重建 native 库。


- **物理房间 service**：新增 `service/physicsroom` 与 `wiring/physicsroom`，支持独立 owner 下的建房/成员/输入/Chunk 取帧确认/销毁、进程及房间代际、容量限制和停机排空；生成 Core NATS RPC、Nest 结果提交适配与 Gate 绑定转发。新增固定 SID 的 RPC 选项，禁止房间调用随机漂移；Nest 增加 `RequestSettled`，供资源执行器等待已准入 handler 真实完成，普通 Request 行为不变。macOS 定向、真实 NATS/Gate/TCP 验证通过；Linux 和多房间容量压测未执行。见 [使用与边界](docs/framework/PHYSICS-ROOM-SERVICE.md)。

- **物理多房间生命周期修复**：将共享 PxPhysics 的创建和释放纳入同一临界区，修复并发开关世界后 SDK 引用计数竞争导致后续世界创建失败；独立 Scene 模拟保持并发。增加多世界隔离、取消/失败隔离和 Chunk 截断原子性验证。

- **20 人立体物理场景**：Crowd 改为 20 个玩家球＋50 个胶囊＋1 个大球，20Hz 同步；增加共享 JSON 定义的平台、坡道、阶梯、桥梁和障碍，原生刚体支持旋转姿态，AOI 精筛改为 XYZ 距离。需同时重建原生动态库与 Go 宿主并同步 Unity 资源；旧 Crowd 人数/桥接 ABI 不兼容。见 [验证报告](docs/performance/benchmarks/chunk-physx-3d-20261025/README.md)。

- **物理 Crowd AOI**：控制客户端默认按自己小球的权威位置使用 12m 进入/14m 离开视野；每个已提交帧共享只读 10m Block 索引，保留 Chunk 基线、删除、重入与成功发送后结算。`-aoi-radius 0` 可复跑全场，Unity 旁观仍显示全场。

- **Crowd 历史负载验证**：曾以 50 条独立控制连接、50 个胶囊和 1 个大球进行验证（当前配置已收敛为上文的 20 人）；验证输入槽位所有权、过期和断线释放，Unity 增加权威状态旁观场景。两档 60 秒 CPU/带宽与逐客户端结果。

- **原生物理对照修正**：禁转胶囊以无限转动惯量参与接触求解，修复接地摩擦偏弱；补全 CCD 接触对检测，防止高速刚体穿薄墙。固定输入重复验收、Unity 同 Tick 偏差及服务器 CPU/流量测量。

- **Chunk 与原生物理接入**：新增可选 `-tags physx` CPU 后端、RC v1 区域对象基线/增量、可回滚的瞬态物理结果 DAO，以及本地 Unity 双视图工程创建入口。50Hz 固定物理步长，20/50Hz 发送选项；macOS arm64 已运行，Linux 未运行；独立模拟存在偏差，生产 Gate/UGC 持久化不在本轮实现范围。见 [设计与验收](docs/framework/CHUNK-PHYSICS.md)。

- **Saga性能诊断**：补充协调batch对照、JetStream解析器/交付拆分、独立吞吐与Mongo混合负载、macOS资源及journal/pwrite采样的复跑入口和结果；拒绝睡眠造成的时间线缺口，保留无效样本。维护者决定保留Mongo事务和majority+j:true，生产默认不变。

- **Saga Mongo 认领与消费容量**：到期 Saga / outbox 改为带排序的原子 `FindOneAndUpdate` 认领，避免并发 worker 扫到同一候选而空领；Mongo collection 增加 `FindOneAndUpdateOption.Sort`。Mongo 步骤与完成结果可分别配置 `MongoWorkers` / `Workers`，默认仍串行，通过现有延迟结算保证在途有界、Drain 等到真实完成。本机两消费 worker、30/s × 10 分钟 18,000 笔全部成功，业务核验通过，P99 576ms；不改变超时 / 重试次数。
- **Redis Cluster 重定向预算耗尽后安全重试**：MOVED / ASK 纳入既有有界的“确定未执行”重试；执行后丢响应仍不重放，WAIT 不变。永久重定向仍有总预算，历史八次实际路由未恢复。


维护者决定与逐项说明见 v1.31.0 说明，提交、强制点与回归用例见 实现篇，发布验收见 VALIDATION，剩余边界，发版前压测 与 [SAGA-JETSTREAM-AUTHORITY-20261029](docs/performance/SAGA-JETSTREAM-AUTHORITY-20261029.md)。线上尚未部署：存储、协议与 API 变化一律不做兼容。

- **内部整理**：`infra/base/fctx` 上下文快照的 map 复制改用 `maps.Clone`（泛型 `cloneMap`，`0faa25b1`），行为不变。

### 验收诊断修正

- **WAL 刷盘观测**：`nestwal.fsync.duration` 改在物理段刷盘入口计时，补齐 async 后台刷盘和 Ack 路径；持久化与加锁语义不变。Saga 压测在清理数据库前导出终态、操作与业务证据，另报预期终态 TPS，避免把失败终态当作成功吞吐。复测结果及尚未确认项。

### 不兼容变更（升级必读）

- **Interest / 视野（`framework/sync/entitysync/policy`）**：删除 `RelationSource`、`Source`、`SourceSpatial` / `SourceSelf` / `SourceBlock`、`InterestConfig.Session` / `Relations` / `SourceProfiles` / `Profile` / `ObserverOf`、`DefaultObserverOf`、`Interest.Relation`、`QueueRelation` / `QueueRelationDelta`、`MoveShown`。观察者按玩家 ID 编号：`Enter(playerID, entityID, at, view)`、`Leave(playerID, entityID)`、`Move(entityID, to)`；`AOI.AddObserver(playerID, self, at, view)`；`QueueMove(e, at)`、`QueueSpatial(e, at, blocks)`、`NewSpatialComponent(owner, interest, write)`；`Resubscribe` 不再返回 pair 数。直接调用的效果在下一次结算可见，不在业务 handler 里调 `Apply()`；在 Flush 之后断言排队结果的测试改用 `Drain`。缺省 `ApplySync` 下每玩家视野（含主视野与关系视野）显式超过 9 拒绝构造，按报错改 `ApplyMode: policy.ApplyAsync`。`SourceProfiles` / `Profile` 改为 `BandLayer` / `BlockLayer` / `SelfLayer`；`NewSyncViewSet` 拒绝含 `+`、`@` 的视图 Key；`ManagerCounters` 新增 `PolicyDuration`。
- **Sync 会话**：`ManagerConfig.SessionLost` 的原因总是 `*entitysync.SessionLoss`（`Unwrap` 保留原错误），比较原因相等的代码改用 `errors.Is` / `entitysync.LossReason`；同一个 `SubjectSyncState` 第二次登记到另一个 Manager 返回 `ErrSubjectRegisteredElsewhere`（以前静默换掉脏通知器）。
- **actionflow / state / skill / heartbeat**：`Action.Start(ctx) (done bool, result ActionResult, err error)`；`ActionRunner.Freeze(group, mode) error`（计数冻结）；`ActionList` 的 `Frozen` / `Recover` / `GetFrozen` 换成 `Freeze` / `Recover` / `Frozen` 并新增 `EndAction`；`Agent` 更名 `Behavior`（`NewBehavior` / `BehaviorConfig`）；JSON 树里 `event` 与 `set_stage` 成为保留节点名。`StateDao` 去掉 `CaptureRollbackState` / `RestoreRollbackState`（改为 `nest.RollbackParticipant`），rollback=state 下改状态要把它登记进 DaoManager。`combatcomponent.RuntimeBeatStats` 删除（用 `skill.StepperStats`）、`SyncBeat` 改名 `SyncBuffDriver`、`BuffBeat` 嵌入 `heartbeat.Beat` 与 `BuffStep`、`CurrentTick` 在没装驱动时 panic。`heartbeat.Reg.Start()` 返回 `error`。
- **业务时间（D22-1）**：Nest handler 的 `nowUnix` / `nowUnixMilli`（必须 `int64`）由生成的分发包装在执行时从 `fctx` 填，生成的 Sender（`Send_` / `Sync_` / `Delay_` / `Multi*` / `Broadcast_`）签名里不再有它；`roost add endpoint` 骨架不再取业务钟；`entitytimer.Host.Tick()` 无参数（新增 `TickAt`），Tick 消息不带时间，`roost add timer` 的 Tick handler 去掉时间参数。重新 `roost project sync` / `go generate`，调用 Sender 时去掉业务时间实参；进程装配里给心跳 / entitytimer 驱动 `SetClock(app.BusinessClock(r).Now)` 的删掉。
- **DataEngine / Remote**：DAO 标记的 `db=` 是逻辑库名（小写开头，含大写或 `-` 生成时拒绝），生成 `gen_databases.go`；物理库由 `dataengine.databases`（或 `WithDatabaseResolver`）给出。自建装配构造 `engine.MongoStore` 必须给 `MongoStoreConfig.Databases`，否则读写带库名的 DAO 文档返回 `dataengine.ErrDatabaseMapNotBound`；`remoteentity.ErrDatabaseMapNotBound` / `DatabaseMapBinder` 移到 `framework/dataengine`，`MongoBackendConfig.RequireDatabaseMap` 删除。WAL 目录多 `databases.json`，有未投影记录而映射变了拒绝启动（`ErrDatabaseMappingChanged`），引入前写下的 WAL 先用旧程序排空。
- **线格式**：Lockstep 恢复失败通知 C9 升 v2（v1 删除）、新增快照分块 CA 01，服务端、Go `robot` / `FrameAssembler` 与 C# SDK 一起升级。game-demo：10102 推送是 Lockstep 包本身、按连接寻址；新增 10025 `scene_view`、10026 `MoveTarget`；`PlayerDao.pos_x / pos_y / scene_id` 改 `nopersist,sync`，新增持久 `saved_scene_id / saved_pos_x / saved_pos_y / saved_facing`（旧文档的位置不再读；`saved_facing` 旧文档读作 0，加字段不提高 `schema=`）。
- **服务**：`Mail` 接口多 `PullBroadcasts` / `RevokeBroadcast`（自己实现 `Mail` 的替身要补）；account `ServerIDClaim` 的含义改为承载服、新增 `OriginServerIDClaim`，已有工程的 `auth.go` 改写 `ServingServerID`；account 与调用它的进程同版本部署（`GetServer` 是新方法）。
- **配置**：开发配置删掉 `dataengine.wal.dir: data/wal/dataengine`；各服务配置加 `time.business_timezone` / `time.business_day_start`（各服务相同），`main.go` 导入 `_ "time/tzdata"`；装了 heartbeat Mod 的服务 `heartbeat.delivery` 缺省 `batch`（已写死 `dispatch` 的配置不被改写）；嵌入 TCP 新键 `player_access.tcp.outbound.resident_bytes`，重新生成 `internal/access/player/tcp/`。
- **缺省值（维护者 2026-10-22 优化项）**：`movement.DefaultMovePeriod` 100ms → 200ms（不给 `Period` 的 `MoveTo` / `Follow` 改为 5Hz，每拍位移翻倍、走完一段的时间不变；要 10Hz 就显式给 `Period: 100 * time.Millisecond`）；`InterestConfig.MaxSpatialViews` 零值取 8192，原来定义超过 8192 个空间视野的业务要显式调大；sync-aoi `-move-period` 缺省 200ms，与之前的心跳模式结果对照显式加 `-move-period=100ms`。
- **已生成工程的 write-once 文件要手工照模板改**：game-demo `scene.go` 的 `MaxVisible` 与 `sessionLost` 里的 `selfsync.DisconnectLostPlayer`、loadtest 场景末尾的 `scene_alive`、`auth.go` 的 `ServingServerID`、`guild_ids_test.go` 的映射表绑定（`SetRemoteProjection` 之后可删）。

### 心跳与移动（DESIGN-TODO D20）

- **按实体的心跳 `gameplay/heartbeat` + `wiring/heartbeat`**：`Driver`（`NewDriver` / `Bind` / `Start` / `Stop` / `NewHost` / `Stats`）、`Host.Register(name, period, fn, opts...)`、`Reg`（`Start` / `Stop` / `SetPeriod` / `Close` / `Active`）、`Beat{Now, Elapsed, Period, Skipped, First}`、10 个固定档位（50ms～60s）、`WithDurability`、`WithTimeDomain`、`PeriodAtMost`。按档分环、10ms 一格、1 个驱动 goroutine、相位 = hash(实体 ID)；回调在实体自己的 worker、实体锁与事务内执行；每个登记至多一拍在途，在途或快池满就跳拍（计数 + 限频 Warn），不累积不补发、不追帧，`Elapsed` 夹到 `max(1s, 档位)`；事务内启停提交后生效、回滚作废；卸载重载用实例核对 + 令牌；卡住兜底 10s 起翻倍、80s 封顶；同一实体多个登记不合并。Remote 托管实体只在 `LocalOwned` 执行；共享模式下 `Register` / `Start` 返回 `ErrHeartbeatRemoteShared`，运行中进入共享的由下一拍停掉（`heartbeat.stopped_total{reason="remote_shared"}`），回到独占不自动恢复。`Reg.Close` 立即撤销登记、释放名字（换场景重建用），驱动发现实例已移除时撤销整个宿主。Mod 名 `heartbeat`，配置 `heartbeat.delivery`。指标 `heartbeat.delivered_total` / `executed_total` / `skipped_total{reason}` / `stalled_total` / `dropped_total{reason}` / `stopped_total{reason}` / `registered`。
- **心跳投递缺省走 Nest 批量作业**（维护者 2026-10-22 决定 B）：`heartbeat.delivery: batch`（缺省，`DefaultDelivery`）按 64 拍一批交给 `NestMgr.DispatchTryBatch`（见下文 Nest），`dispatch` 每拍一条单目标 `Dispatch`。Remote 托管实体总是单目标；批量方式要求客户端实现 `nest.TryBatchDispatcher`，不静默退回；准入后卸载、未重载的实例按 `dropped{not_loaded}` 丢弃、不冷加载。代价：同时段进程 CPU 比单目标少约 42%～73%，同一快池上普通业务消息 p99 在缺省组 4 / 时间片 100µs 下 0.095 → 0.104ms（同时段补测，[NEST-BATCH-HEARTBEAT §3G](docs/performance/NEST-BATCH-HEARTBEAT-20261021.md)；组 4 / 200µs 时 0.149ms）。
- **移动与动作 `gameplay/movement` + `actionflow.BeatRunner`**：`MapBasic`（场景 ID、位置、朝向，状态经 `Fields` 存业务 DAO；AOI 经 `Space` / `InterestSpace`：进场景 `Enter`、移动 `QueueMove`（走提交门）、离开 `Leave`，进出在提交之后；`SaveOnLeave` / `SaveEvery` 落库由业务选；朝向与位置同为 MapBasic 的数据，只调 `SetFacing` 也算变过、`Save` 会写，修改随事务回滚——维护者 2026-10-22 对审查建议 5 的决定，见 v1.31.0 说明 R5）与被动组件 `Move`（`MoveTo` / `Follow`、`Advance(token, elapsed) Result`、亚格累积、地形 0.5 格采样，AOI 排队满整拍作废）。`MoveTo` / `Follow` 是动作（`RegisterActions`，缺省 100ms），由 `BeatRunner` 驱动：每个组的当前动作挂这个组的心跳 `"actionflow/<组>"`，周期取动作的 `TickInterval`，组空闲时停；`ActionContext.Elapsed`；挂不上心跳（共享模式）时动作以失败结束，`Sync()` 重新挂上组与任务心跳。维护者决定：移动由 action 驱动、所有控制实体行为的都走 action、runner 不随事务回滚由业务保证（动作接口放在 handler 最后一步）。
- **技能与 Buff 的推进与驱动**：`gameplay/skill` 定义 `Driver{Wake() error; Sleep()}`（电平式通知，实现幂等）、`Stepper`（忙时逐 tick 推进、推进到空闲点停、输入跳到输入的 tick、追帧上限 `MaxCatchUp` 外一次跳过并计 `Jumps`、时刻倒退不动）、`TickClock`、`Runtime.CurrentTick` / `Pending`；`skill` 不依赖 nest / heartbeat / timedomain / fctx（根包守卫）。`combatcomponent.DriveBuffs` 是与驱动无关的 buff 推进（`StepBuffs` / `BuffsPending` / `NextBuffDue` / `SyncBuffDriver`），心跳驱动是薄包装 `NewRuntimeBeat` / `AttachBeat`（缺省 1Hz、按 `Granularity` 取档，有限时 buff 或 `Periodic` 时挂心跳、清空后停、启停随事务，加载后第一拍清掉停服期间到期的记录）；`CloseBuffDriver` / `RuntimeBeat.Close` 撤销，`CombatComponent.OnDestroy` 调它。`TickBuffs` 保留为导出原语，没有到期 buff 时直接返回。同一输入序列（每个输入落在同一 tick）在任何驱动节奏下逐 tick 相同。维护者 2026-10-21：心跳只是驱动方式之一、skill 只用接口。
- **Remote 共享模式切换**：经真实 `remoteentity.Manager`（进程内权威替身与真实 Redis + Mongo + NATS）验证独占 → 共享 → 独占、共享模式下迁移、卸载重载在两种投递方式下都无双推进、不自动恢复。`BeatRunner.Sync()` 同时重新挂上任务心跳；`ai.Controller.SetStrategy(当前策略)` 只重新对齐 AI 心跳（不问 `CanStopByNext`）。

### 心跳与移动：优化项（维护者 2026-10-22）

- **缺省移动频率 5Hz**：`movement.DefaultMovePeriod` 100ms → 200ms（MMO / SLG 的移动一般 2～5Hz）。game-demo 的玩家移动与怪物巡逻用缺省、随之 5Hz；生成器示例动作 `ExampleAction`、`actionflow.DefaultBeatPeriod` / `DefaultMissionPeriod` 不变（不是移动）；guide 档位建议改为移动 200ms。
- **guide/10-time §4B“逐拍移动适合谁”**：SLG 行军按“起点 + 速度 + 出发时刻”按需算位置、到达用 entitytimer，只有大地图 AOI 需要服务端位置时加 1～2Hz 心跳；心跳的 `Elapsed` 是可变步长，确定性玩法（MOBA / 帧同步）走 Lockstep。§4C：控制等级 / 韧性 / 递减由业务在 Buff 层做，框架不提供。

### 行为控制（DESIGN-TODO D21 调研一）

- **`actionflow.Behavior`**：action_list + mission + 接 AI 的默认装配（`NewBehavior(owner, BehaviorConfig{…})`，实现 `ActionList`）；动作结束先送任务再送观察者，任务回调里发起的动作归属任务；`Close(reason)` / `OnDestroy()`（卸载时结束在途动作与任务，`ErrOwnerDestroyed`）。`Replacer`（`ReplaceAllow` / `ReplaceKeep` / `ReplaceReject`）、`ActionRunnerConfig.Conflict`（`NoConflict` / `BlockIncoming` / `PreemptRunning`）、`EndAction`、`FreezePause` / `FreezeCancel` 计数冻结、Start 即完成。被抢占组的排队项在抢占方结束时推进一次。`MoveTo` / `Follow` 已在终点时 Start 即完成。动作指标 `BehaviorConfig.Metrics`（缺省关闭）：`actionflow.actions.started_total{kind}` / `ended_total{kind,status}` / `running`。
- **`gameplay/state`**：`Catalog` / `Def`、按来源（`Add` / `Remove` / `RemoveSource`）与派生（`Provide` / `Changed`）的状态位、`Watch` / `Refresh`；`StateDao` 随事务回滚（rollback=state 下没被本事务快照时返回 `ErrRollbackNotCaptured`、不改），`Persist` / `Sync` 按声明；`Gate` 在状态生效时对 actionflow 组计数冻结（每条规则至多一次）。不内建时长、没有一次性事件。
- **Buff → state**：`CombatComponent.BindStates(set, StateBinding{State, Tags}...)`（派生，不复制），每个改 buff 集合的方法都通知观察者；`HasBuffTag`。
- **任务与 AI 心跳**：`Behavior` 给需要 tick 的任务挂 `"<Name>/mission"` 心跳；`MissionStep.Timeout` / `Retry`、`MissionPlan.Period`（取消的步骤不重试）；`ai.NewBeatController(hooks, BeatConfig{…})` 独立 `"ai"` 心跳（周期由策略的 `TickInterval` 决定，缺省 500ms）、`FreezeFor(d, interrupt)`、`Close(reason)`。
- **AI 事件与分阶段**：`ai.Event` / `EventStrategy` / `Controller.OnEvent`（缓冲到下一拍，冻结、切换中、无策略时丢弃，超过 `MaxEvents` 丢最早的）；`NewStagedStrategy`、`SetStage`、JSON `stages` / `set_stage` / `event`；决策轨迹钩子 `Trace` / `Registry.TraceNodes`。

- **定身期间计划步骤的时限不计时**（维护者 2026-10-22）：步骤动作所在组被冻结（`Freeze`，含 `state.Gate`）期间 `MissionStep.Timeout` 暂停，解冻后按剩余时长继续，多次冻结累加，按 Behavior 的时钟算；`FreezeCancel` 照旧（取消、不重试、走 `OnFail`）。新增可选接口 `actionflow.FrozenTimer`（`Behavior.FrozenFor`），自己实现 `ActionList` 而不实现它的照常计时。

### 业务时间

- **业务时间一律取自 ctx（D22-1）**：`fctx.Now()` / `NowMilli()` 是 Nest 消息里业务时间的唯一入口，每条消息 / 每一拍在执行开始时冻结一次；`fctx.Frozen(key, compute)`、`fctx.Context.Refreeze`、`clock.SetSource`（测试）。心跳、entitytimer、`actionflow`、`ai`、`timer.Scheduler`、`Behavior` 的缺省时钟都是 `fctx.Now`。Nest 之外（服务 goroutine、admin / GM、启动阶段）照旧读 `app.BusinessClock(registry)`。glsvet 对业务目录里 Nest handler 读 `app.BusinessClock` / `clock.Now` / `clock.UnixMilli` 打 hint（`//glsvet:live-business-clock` 豁免）。全局不做变速（原 D22-2 取消）。
- **场景时间域 `gameplay/timedomain`**：`Domain`（锚点 + 倍率的分段线性映射，倍率 [0, 100]、0 时停，`SetRate` 以生效时刻为新锚点、连续），参数在场景实体 DAO（`Fields`，随事务回滚、可标 sync 下发），提交后原子发布给成员，成员读数单调。接入：`heartbeat.WithTimeDomain`（调度按真实时间，`Beat.Now` / `Elapsed` 用域时间，`Elapsed` 上限乘倍率）、`actionflow.BeatConfig.TimeDomain`、`ai.BeatConfig.TimeDomain`、技能 / Buff 驱动的 `TimeDomain`。entitytimer 不接时间域。C# `Roost.Client.SceneTimeDomain` 外推域时间。
- **业务时区与业务日（D18）**：`time.business_timezone`（缺省 UTC）/ `time.business_day_start`（缺省 00:00），加载时校验、`shared`（各服务相同），启动日志打印；`clock.Calendar` / `Day` / `BusinessDay` / `DayStart` / `NextDayStart`、`clock.NewBusinessIn` / `CalendarOf`、`app.BusinessCalendar`；生成的 `main.go` 内嵌 `time/tzdata`；glsvet 对业务包里的 `time.Local` / `time.LoadLocation` 打 hint。

### Sync 与 AOI

- **观察者是玩家、视野按观察者（D14）**：观察者按玩家 ID（= 会话 ID）编号，自排除比玩家自身实体；`AOIConfig.LODs` / `MinViewRadius` / `MaxLeaveRadius` / `ViewRadiusStep`；`Interest.SetObserverView(playerID, ObserverView{LOD, Radius})` 直接生效（层级必须已配置、视野夹取量化、`ViewChangeInterval` 限速、同值不重评；`ErrObserverView` / `ErrObserverViewRate`，`entitysync_interest_view_rejected_total{reason}`）；只看不被看的 `Watch` / `MoveView` / `Unwatch`；块预算按 `MaxLeaveRadius` 在构造时计算。
- **视野（D19）**：`policy.ViewID int64`（0 = 主视野 `MainView`），空间视野 `DefineSpatialView` / `MoveSpatialView` / `SetSpatialView` / `SetViewFollow`、关系视野 `DefineRelationView` / `SetViewMembers` / `AddViewMembers` / `RemoveViewMembers`、多对多 `AttachView` / `DetachView` / `RemoveView`，读 `ViewPlayers` / `ViewMembers` / `ViewVisible` / `Seen`；任一挂接视野持有就保持订阅；同一目标被多个层级看见时包含取多、否则并集（`entity.UnionSyncProfiles` / `SyncProfile.Layers`、`SyncViewSet.Lookup` / `Covers`，Manager 对并集取各层级最优优先级）；`MaxVisible` / `MaxObserverBlocks` 按视野计；上限 `MaxViewsPerPlayer`、`MaxPlayersPerView`（缺省 4096）、`MaxPlayerBlocks`，超出 `ErrViewLimit`（`entitysync_interest_view_limit_rejected_total{reason}`）。
- **Interest 单写者与两种应用模式**：全部写入口（`Enter` / `Watch` / `Leave` / `Unwatch` / `Show` / `Hide` / `Move` / `MoveView` / `SetObserverView` / `Resubscribe`、视野操作、`QueueMove` / `QueueSpatial` / `QueueObservedBlocks`）只在登记侧短锁内校验、改登记事实并追加一条有序日志，不做 AOI 计算、不等 AOI 批次；应用方按日志顺序执行，目标代际号作废被撤除 / 再放置越过的未确认事实。`InterestConfig.ApplyMode`：`ApplySync`（缺省，在 Manager Flush 的政策阶段执行，提交后的下一次 Flush 可见，`MaxViewsPerPlayer` ≤ `SyncApplyMaxViewsPerPlayer` = 9）与 `ApplyAsync`（每个 Interest 一个应用线程，Flush 只结算，多约一个同步周期，`MaxViewsPerPlayer` 缺省 64）；`ParseApplyMode`。ApplySync 一次政策阶段的执行 + 结算按同步周期的一半估计，预计超出就停、至少前进一个单位、剩下的顺延（维护者 2026-10-22 决定 A）；一步只在日志的前缀边界停——就绪事实不被越过、命令不被越过、提交不切开，部分就绪的提交整笔等，`BatchSize` / 预算只决定停在哪个边界（维护者 2026-10-22 决定 A）。只有提交后的事实生效、同实体按序、内容与它带来的进出视野同一帧、Drain 等到日志与已执行未结算的命令都结算、Close 释放全部屏障。新增 `InterestConfig.OnRefusal`；`Apply()` 只给测试 / 工具 / 离线驱动；诊断读先执行已登记的条目。指标 `entitysync_interest_fact_backlog`、`entitysync_interest_apply_duration`、`entitysync_interest_settle_delay`、`entitysync.interest.policy_duration`、`entitysync.interest.settle_duration`、`entitysync.interest.log_backlog`、`entitysync.interest.budget_stop.total`。方案与 15 条约束的用例对照见 REFACTOR-2026-10-21-interest-single-writer。
- **AOI 批次只评估移动过的目标**：写阶段只把移动的目标记到观察者上，读阶段在能证明与完整重评逐项相同时只评估这些目标，否则回到完整重评（16 视野时政策阶段 92～97 → 7～8ms，`BenchmarkAOIBatchDenseViews` −92%～−96%）。
- **同步会话因编码失败被丢时断开该玩家**（维护者 2026-10-22：编码失败就关闭连接）：`SessionLost` 的原因带分类（`entitysync.SessionLoss`、`SessionLossReason`：`push_refused` / `object_limit` / `too_large` / `encode_failed`，`entitysync.LossReason`）；`wiring/selfsync.DisconnectLostPlayer` 在原因不是推送拒收时关闭该玩家的全部连接（`ErrSyncSessionLost`），计 `player.sync.session_lost_disconnect.total{reason}`、打限频 Warn；自身视图经 `EntitySyncSetup` 自动接上，game-demo 场景调用同一个函数。会话 ID 就是玩家 ID 的 Manager 丢掉会话后不留下“连接活、同步会话死”的连接；原因持续时客户端反复重连，框架不做防风暴。
- **会话 Hold 后撤到一个订阅都不剩，Ready 后补发空 Full**：这一 lifetime 交付过帧的会话收到一个不含对象的 Full（新 epoch），接收端照常清空；Drain 把欠着的空 Full 算作未排空（诊断 `session` / `empty_full`）。空 Full 是线格式 v2 本来合法的帧。
- **一个 Player 一个 Manager、自身视图帧上限取接入层上限**：`SubjectSyncState.ClaimSyncOwner` / `ReleaseSyncOwner`、`ManagerConfig.Name` / `Manager.String()`；`wiring/selfsync` 一帧上限在 Manager 创建前取接入层上限（嵌入 TCP `player_access.tcp.max_payload_bytes`，独立 Gate `SelfSync.LimitFrameBytes(Config.MaxPayloadBytes)`），`selfsync.Config.MaxFrameBytes` 只能再收紧，`SelfSync.FrameLimit()`；单个玩家实体超限时在 Manager 内编码失败（随后按上条断开）。
- **嵌入 TCP 出站全进程驻留预算**：`player_access.tcp.outbound.resident_bytes`（缺省 256 MiB，范围 `[max_payload_bytes + 16, 1 TiB]`），放不下的一帧当场被拒（`gateway.ErrResidentBudgetExhausted`，`player_tcp_outbound_budget_exhausted_total`），不关连接、不等预算；`selfsync.PushPlayerFrame` 当整轮重试，Lockstep 实时帧按丢包、追帧页计一次追帧失败，PB 推送返回错误。读循环回包与心跳 ACK 计入但不拒。会话关闭事件在写协程退出、驻留预算归还之后发布。

- **每个 Interest 的空间视野总数上限**（维护者 2026-10-22）：`InterestConfig.MaxSpatialViews`（零值 `DefaultMaxSpatialViews` = 8192，负数拒绝构造）限制 `DefineSpatialView` 定义的空间视野总数（挂没挂接都算，不含主视野与关系视野），超出返回 `ErrSpatialViewLimit`、计 `entitysync_interest_view_limit_rejected_total{reason="spatial_views"}`，`RemoveView` 归还；只在登记侧计数。guide/04-sync 应用模式表改正 MOBA 一行：状态同步 MOBA 的阵营视野挂接数远超 9，选 ApplyAsync（或等“一个视野多个视点”），帧同步 MOBA 走 Lockstep。

### Lockstep

- **快照恢复（D1 方案 B）**：`MatchConfig.Recovery`（`RecoveryCatchup` / `RecoverySnapshot` / `RecoveryAuto`；零值在配了 `Snapshots.Provider` 时为 auto，否则 catchup——现有工程行为不变）与 `SnapshotConfig`（`AutoCatchupMaxFrames`、`MaxBytes` 4 MiB / 硬上限 64 MiB、`ChunkBytes` 16 KiB、`BytesPerTick` / `UnpacedBytesPerTick`、`FetchTimeout` 2s、`PinFrames`）；业务快照来源 `SnapshotProvider`（Match 自己的 goroutine 调用、`Tick` 不等、每局至多一次在途）；`Match.StartSnapshot` / `SpectatorSnapshot`；CA 01 分块（SHA-256 摘要 + 可选状态 hash）经可靠通道下发、之后续发历史页；恢复期间钉住历史；C9 v2 失败原因（history_trimmed / snapshot_unavailable / snapshot_too_large / recovery_expired）。`MatchConfig.CommittedFrame` 让“提交后才广播”的宿主不发未提交帧（MOBA 夹具 `RecoverRoomWithSnapshots`）。`nettransport.ReliablePacer` / `ReliablePayloadLimiter`。Go：`FrameAssembler.Receive` / `ResumeAfterSnapshot` / `NewFrameAssemblerLimits`、`robot.LockstepBotConfig.Restore`；C#：`LockstepAssembler.Receive`、`LockstepClient(..., restore, maxSnapshotBytes)`。校验失败一律终止、不自动重试。指标 `lockstep.snapshot.total{reason}` / `bytes.total` / `failed.total{reason}`（含恢复中被 Detach 的 `detached`）。独立 Gate 只准入、慢链路上大快照被断开循环。

### Nest

- **批量作业 `NestMgr.DispatchTryBatch(ctx, []TryBatchTarget, handBack)`**（D20 选项 C）：一个作业带一批单目标投递（按业务池分 short / long），每个目标在自己的 Guard 作用域与事务里执行、业务时间重新冻结（`fctx.Context.Refreeze`）；同 ID 有在途的目标当场转单目标作业排在冲突消息之后；只读已加载实体；Remote 托管目标不接受（`ErrTryBatchUnsupportedTarget`）；批内 `Await` 返回 `ErrAwaitContext`；批量作业与普通作业两条就绪链交替取、按组（`tryBatchGroup` = 4）认领、每组之后按时间片（`tryBatchSlice` = 100µs，同时段补测组 4 下业务 p99 0.104 对 200µs 的 0.149ms、进程 CPU 不变）让出。`TryBatchDispatcher`（不在 `Client` 里）、`MaxTryBatchTargets`、`MsgTypeTryBatch`、`DispatchLaneStats.TryBatchJobs` / `TryBatchConverted`；指标 `nest.dispatch.try_batch.cost` / `executed.total` / `failed.total` / `converted.total` / `handed_back.total`。批内目标不逐条记 `nest.dispatch.total` / `cost` 与慢派发 trace（失败仍打 `async handler failed`）。
- **对全部 Nest 消息生效**：worker 结束一项后在同一次持锁里取下一项（短 handler 几何平均 −7.7% sec/op）；Guard 作用域与当前派发消息两张按 goroutine 登记的表由 `sync.Map` 换成分片表 `goroutine.LocalMap`。
- **慢派发 trace 的参数样本**只打印按值装箱的标量与实现了 `fmt.GoStringer` 的参数，其余只给类型名（不再反射读 handler 可能正在改写的对象）。

### DataEngine、Remote 与运维

- **DAO 逻辑库名映射（D9 修订版 A）**：DataEngine Mod Init 时把 `dataengine.databases` 与可选回调 `kitdataengine.WithDatabaseResolver` 合成冻结的 `dataengine.DatabaseMap`（同一逻辑库只能有一个来源，冲突拒绝启动；两个逻辑库不得映射到同一物理库；没有映射的逻辑库物理名就是逻辑名并告警）；投影、冷加载、墓碑、Remote 写 DAO 文档都经它（唯一解析点 `MongoStore.physicalDatabase` / `MongoCommitter.dataDB`）；没有表时两边都拒绝带库名的 DAO 文档，`MongoStore.SetRemoteProjection` 把表自动绑给 Remote 存储；`NewMongoStore` 在进程有声明的逻辑库而没给表时构造即拒绝。WAL 只记逻辑名。业务与工具用 `kitdataengine.Databases` / `DAOCollection` / `LoadDatabaseMapFile`；根包守卫 `TestNoMongoDatabaseOpenedWithALogicalDAOName`。改映射步骤见 [PLAYER-MIGRATION §5](docs/framework/PLAYER-MIGRATION.md#5-改-dao-库名映射)。
- **单实体运维命令（D16）**：`entity.kick {player_id, reason?}`（关闭该玩家在本进程的全部会话，不封禁）与 `entity.unload {entity_id | player_id + kind?, timeout?, reason?}`（取实体锁 → 登记卸载屏障，写入以可重试的 `dataengine.ErrEntityUnloading` 在 WAL 前拒绝 → 等已准入记录投影完 → 卸载；失败都是确定的“没有卸载”：`ErrEntityUnloadBusy` / `Timeout` / `NotPersistent`），经 ops `/admin/execute`，现有鉴权与审计。`engine.Runtime.UnloadEntity`、`entity.EntityManager.WithLocked` / `ManagerAccess.WithLocked`、`wiring/gate.RegisterPlayerAdminCommands`；指标 `dataengine.entity_unload.total{result}`、`dataengine.entity_unload.admission_rejected.total`。改档 / 恢复不进框架。

### 服务

- **别名合服（D15）**：account `GameServer` 新增 `MergedInto` / `MergedFrom` / `MergedAtUnix` / `MergeNote`，`Role` / `Session` 的 `ServingServerID`（一跳解析、承载服缺失 `ErrServerInvalid`、第二跳 `ErrServerMergeCycle` 560117）；已并入的服 `CreateRole` 一律 `ErrServerClosed`；`Admin.MergeServer`（拍平、幂等、`DryRun`）/ `UnmergeServer`、只读 RPC `GetServer`。`wiring/gate.AccountAuthenticator` 按承载服填 `Principal.ServerID`、Claims 写承载服与原服。`wiring/account.ServingGuardMod` 启动自检（已并入拒绝启动，查不到 30 秒后 fail-closed）。`wiring/sidmerge`（前置检查、按 sid 独占数据的冲突扫描与拷贝、回退、清单）；game-demo `cmd/accountctl merge-server` / `unmerge-server` / `show-server`、`cmd/sidmerge`；doctor `merge-readiness`。runbook [PLAYER-MIGRATION §6](docs/framework/PLAYER-MIGRATION.md#6-合服把服-a-并入服-b)。
- **全服邮件 `mail.NewLazyBroadcast`（D17）**：存一份信封 + 广播账本（Redis `NewRedisBroadcastIndex` / 内存版，全局邮件 ID 在账本同一次 CAS 里单调分配）、每玩家水位 `Mailbox.BroadcastWatermark`；登录 `Mail.PullBroadcasts(ctx, playerID, BroadcastProfile)`、`List` / `Summary` 前再检查；内置“注册时间早于发送时间”（`svcaccount.RoleCreatedAtClaim`）与业务谓词 `Eligible`；范围 `""` / `ServerScope` / `GuildScope`；`Mail.RevokeBroadcast`；合并副本随全局邮件过期；账本至多 `MaxActive`（缺省 1000），超过 `ErrBroadcastFull`（590116）。生成骨架 `Broadcast()` 缺省仍为 nil，注释写明受众含离线与之后登录的玩家。
- **容量指引**（维护者 2026-10-21 批准）：Saga 原生步骤正向 8/s、全补偿 5/s 以内 P50 < 1s、P99 0.9～3.9s，部署时 WAL 放快盘；Mongo 步骤单进程上限在正向 20～30/s、全补偿 10～15/s 之间（guide/06 §5、生成的 `steps.go` 注释、`roost help saga`）；匹配队列每分区“每秒成局人数 × `match.retention`”持续上限约 4500 人（guide/09 §4）。

### 生成器

- **`roost add heartbeat --entity E` / `roost add behavior --entity E [--ai] [--state]` / `roost add timedomain --entity S`**：生成心跳宿主 `HeartbeatComponent`、工程唯一的驱动 `game/heartbeat.Driver`、`BehaviorComponent`（`--ai` 接 `ai.NewBeatController`，`OnDestroy` 收尾）、`state` 的 Catalog 声明、`TimeDomainComponent` 与三个 `nopersist,sync` 字段；业务文件（示例动作 / 策略 / handler / 倍率范围）只在缺失时创建。`roost.yaml` 新增 `heartbeats.<entity>`、`time_domains.<entity>`；catalog 新增 `heartbeat` Mod，**按需装配**（add 命令加进服务的 `mods`），生成配置写 `heartbeat.delivery: batch`。端到端 `scripts/test-heartbeat-generated.sh`（手工跑，不进 pretag）。
- **DAO**：`db=` 逻辑库名、`gen_databases.go`、生成配置写 `dataengine.databases: {main: <工程名派生的库>}`；`roost add dao` 骨架写 `db=main`。
- **业务时间参数**见上文“不兼容变更”；`roost add timer` 生成的 Tick handler 无时间参数。
- **业务时区**：每个服务的开发配置与生产示例写 `time:` 段，生成的 `main.go` 导入 `time/tzdata`。
- **合服与自身视图**：承载玩家且接了 account 的服务多装 `svcaccount.NewServingGuardMod()`（停机预算 +3s）；`IngressMod.WithSelfSync` 改用 `LimitFrameBytes`；嵌入 TCP Mod 的 `Provide` 注册 `entity.kick`；`player_access.tcp.outbound.resident_bytes` 进配置声明。
- **开发配置不再写 `dataengine.wal.dir`**：WAL 目录取运行期缺省 `data/wal/dataengine/<sid>`，同一工作目录起两个 sid 不再争同一把目录锁；生产示例与 k8s Secret 示例照旧写 `/var/lib/roost/wal`。`deploy/shell/install.sh` 的报错文案改为 `dataengine.wal.dir`。

### game-demo

- **实体心跳接入（D20 P3）**：客户端发目标（`MoveTarget`），服务端找一次路（预算用完走直线）、启动 `MoveTo` / `Follow`，玩家自己的移动组心跳推进；原 `Move`（10017）保留为瞬移。玩家位置与朝向 `nopersist,sync`，离开场景与在场景里每 10 秒落库到 `saved_*`（含 `saved_facing`，只转向也写），进场景时恢复保存的朝向。怪物 `ActorComponent`：`MapBasic` / `Move` / `Behavior` / AI 巡逻（`actor.Patrol`）/ `state.Gate`（`Rooted` 冻结移动组）/ `BindStates` / `AttachBeat`（Buff 由怪物 1Hz 心跳按场景时间到期）；GM `gm.scene.root`。场景实体 1Hz 心跳 `"scene.spawn"` 刷怪（替代 spawner 的 ticker）；场景时间域（`SceneDao`，GM `gm.scene.time_rate`），经关系视野下发、扇出上限 65536。心跳驱动在 `Service.Init` 手写 `Bind` + `Start`（不装 Mod，即缺省批量投递）。loadtest 新增 `move_target`、`move_arrive`。
- **视野**：`scene_view`（10025，LOD 层级 + 视野大小，错误码 100022 / 100023）；队伍改为每队一个关系视野；主视野 `MaxVisible` 64（`sceneMaxVisible`，会话另持有 3 个，`newSceneOn` 启动时核对不超过 `MaxObjects`）；场景桥不再调 `Apply`，拒绝经 `OnRefusal` 记日志；`sessionLost` 调 `selfsync.DisconnectLostPlayer`；loadtest 场景末尾 `scene_alive`（自己的改动 10 秒内没有作为帧回来就失败）。
- **战斗经 `lockstep.TCPSender`**：嵌入 TCP 下追帧页等写出、随链路放慢；帧按连接寻址，座位在第一条 `BattleInput` 到达的连接上加入，一条连接同时只打一场战斗。
- **合服、邮件、库名**：认证器写承载服 / 原服 / 角色创建时间三个 claim；`enter_game` 调 `PullBroadcasts`（合服角色另带原服范围）；公会号序列与送礼收件人检查经映射表；`cmd/sidmove players` / `cmd/schemamigrate` 新增 `-config`；调用方不再传业务时间。

### 学习手册与验收夹具

- 新增合作塔防、合作生存撤离、合成休闲、放置模拟、自走棋五份学习手册（第一部分学习、第二部分验收）与生成业务消费者（`scripts/test-{tower-defense,survival-extraction,merge-casual,idle-sim,auto-chess}-generated.sh`），各有 `ROOST_*_REAL=1` 的 SIGKILL 崩溃恢复（定时器经投递循环补触发）。
- MMORPG 真实依赖改由 entitytimer 投递循环投递，新增 `TestMMORPGRealCrashRecovery`。
- SLG 跨服联盟活动联合链路（`ROOST_SLG_REAL=1`：`TestSLGAllianceActivity`、`TestSLGAlliancePlayerDelivery`、`TestSLGAllianceRemoteDelivery`），手册新增 §7；联盟补报截止取协调器的 `ReservationTTL`（`TestAllianceReportWindowFollowsTheCoordinatorReservationTTL`）；学习分支 `fix/core-game-server-review` 的深化内容整理进 §7.1 / §7.7，深化夹具按能力选择性收录（见上“SLG 深化夹具选择性收录”）。
- MOBA 夹具接快照恢复（`Arena` 检查点、`RecoverRoomWithSnapshots`、十客户端 KCP 长断线恢复与 SIGKILL 后经已提交检查点恢复），场景 28 条。

### 修复

- **Interest**：已提交未应用的移动之后的 Leave→Enter、Hide→Show、再次 Enter 不再把实体或跟随视野拖回旧目标；Leave 后同一次结算里重新 Enter（会话重开）的 pair 重新说给 Manager；异步模式下已执行、未结算的命令计入 Drain 的 Pending；一步切开后同一提交的后续事实不再越过留下的命令（纯前缀切开）；Drain 超时诊断不再在登记侧锁外读事实计数（审查 RV-20261022-03，`-race` 报告与 `QueueMove` 竞争；应用方与诊断读跨锁只经锁内值快照，见单写者方案 §11.3 第 16 条）。
- **actionflow / state / heartbeat**：被跨组抢占的组的排队项在抢占方结束时推进（修前永远不推进）；`Behavior` 在实体卸载时结束在途动作（`actionflow.actions.running` 减回）；同一心跳宿主上 `BeatRunner` / `Behavior` / `ai.Controller` 可以 Close 后重建（修前 `ErrDuplicateName`）；`StateDao` 在 rollback=state 下未快照时 fail-fast（修前静默不回滚）；驱动摘除已移除实例；`BeatRunner.Sync` 恢复任务心跳；`SetStrategy(当前策略)` 恢复 AI 心跳。
- **Sync / 接入**：会话 Hold 后撤到一个订阅都不剩时接收端不再留着旧对象；第二个 Manager 登记同一实体不再静默抢走脏通知；自身视图帧上限大于接入层上限时不再反复断线重连；嵌入 TCP 关闭事件不再早于驻留预算归还（Lockstep 预算用例偶发失败的根因）。
- **Nest**：慢派发 trace 不再与 handler 并发读写参数（`-race` 报告）。
- **Nest 批量作业 / 广播（RV-20261022-01，P1，心跳缺省路径）**：一组里前一个目标 fence 了引擎（handler 主动 `Fence`，或提交结果未知）之后，同组还没开始的目标不再执行业务，交回 `ErrNestFenced`；修前只在准备一组时读一次 fence，同组后续 handler 照常执行。广播同样逐目标停止（修前只在作业开始时查一次）。新增统一的开始检查 `NestMgr.checkHandlerStart`（fence + 取消），普通派发、广播、批量作业每个目标开始前共用；同组先取锁失败、收尾时才转单目标的目标在 fence 后也直接交回 `ErrNestFenced`。见 v1.31.0 说明 H2。
- **heartbeat：卡住兜底的旧重投、旧交回不再被当成下一拍（RV-20261022-02）**。修前每拍的消息参数都是同一个 `*Reg`、执行侧只看一个在途布尔值：原拍执行后驱动投出下一拍，队列里晚到的旧重投会多执行一次回调并清掉下一拍的在途（下一拍随后被当成 `duplicate`，停止后重启时还冒充重启后的第一拍）；批量方式下旧重投的异步交回会清掉下一拍或正在执行这一拍的在途，让驱动多投一拍。现在每次投递分配一个代际、凭据随消息交给 Nest，重投沿用原代际，执行、准入被拒与交回都只结算自己那一代，其余按 `dropped{reason="duplicate"}` 丢弃（不新增指标标签，`duplicate` 的含义扩为“这一代已结算或正在执行”）。同包按职责分出 `delivery.go`、`observe.go`。每拍多一次 32 字节分配（投递凭据），微基准 `BenchmarkDriverDispatch`（驱动侧，假客户端在驱动 goroutine 上直接执行 handler）同机交替 10 轮：`allocs/op` 2 → 3、`B/op` 64 → 96；进程 CPU / 拍 dispatch 方式中位数 +26%～+45%（p<0.05），batch（缺省）方式无显著差异；机器有后台负载，单轮波动 ±30% 以上，各组最小值多出约 30～50ns / 拍。按 H2 的实测单目标 Nest 消息每拍约 6～8µs CPU，这几十纳秒约占 1% 以内（估算，没有在真实 Nest 下对照），原始数据在 。详见 v1.31.0 说明 R2。
- **movement：只改朝向后 `Save` 不调保存回调**（提交审查可读性与设计建议 5，维护者 2026-10-22 决定朝向作为 DAO 数据）。修前 `MapBasic` 的 dirty 只覆盖场景与位置，原地转向不触发 `Save` / `SaveOnLeave` / 周期落库。现在 `SetFacing` 与 `SetPos` 同一机制：`guard` 登记回滚、标 dirty、写 DAO 字段（逆操作回滚朝向值）、提交后发布；回滚的转向不留下新值也不留下“变过”。回归 `TestFacingIsSavedAndRolledBackLikeThePosition`；game-demo 新增持久 `saved_facing`。详见 v1.31.0 说明 R5。
- **生成器**：`collectUsedImports` 保留被指针 / 切片 / map 包装的外部类型 import（`TestCollectUsedImportsHandlesWrappedPackageTypes`）；开发配置的 WAL 目录按 sid 分开。
- **夹具与用例**：SLG 任务夹具按 D22-1 的签名不再传时间；`TestBusyShortPoolSkipsBeatsAndResumes`、`TestAStalledOldConnectionDoesNotResetTheLiveClient`、`TestDriverOpenLoop` 由按墙钟窗口改为按事件推进（用例口径问题，不是产品缺陷）；sync-aoi 的新订阅全量只按本 tick 改的值计时、Nest 模式压测线程不再调 `Apply`。
- **文档**：“超出 `MaxObjects` 由 Manager 拒绝”改正为“下一次 Flush 编码失败、关闭整个会话”；生成的 mail `Broadcast` 骨架注释写明完整受众。

### 性能与压测工具

- **压测工具**：nest-game `ROOST_NEST_GAME_EMBEDDED=1`（嵌入 TCPRuntime，`SYNC=1` 场景 Sync / `SELF_SYNC=1` 自身视图，输出 `Embedded`、`Minutes`）、`ROOST_NEST_GAME_HEARTBEAT_DRIVER=ticker|heartbeat`、`--check-heartbeat`；sync-aoi `-move-driver=loop|heartbeat`（`-move-period` / `-move-speed` / `-movers`）、`-apply-mode`、`-views-per-player`、`-alliance-size`、`-world` / `-block` / `-enter-radius` / `-leave-radius` / `-move-amplitude`；心跳投递对比夹具 `HB_MODE=x|y|z|c`、`BenchmarkDriverDispatch`、`TestDriverOpenLoop`（`HB_OPENLOOP=1`）。工具缺省仍是全局循环 / 帧回调（发版前对比后再定）。
- **已有的数字**：心跳调度结构与投递方式（[HB-STRUCTURES-20261021](docs/performance/HB-STRUCTURES-20261021.md)）、选项 C 与方案 D（[NEST-BATCH-HEARTBEAT-20261021](docs/performance/NEST-BATCH-HEARTBEAT-20261021.md)）、Interest 单写者前后（[INTEREST-SINGLE-WRITER-20261022](docs/performance/INTEREST-SINGLE-WRITER-20261022.md)）、2026-10-20 夜间补测、Lockstep 快照演练、生成工程 strict 吞吐。Flush 空 Full 改动前后 `BenchmarkManagerFlush` / `BenchmarkSessionRecovery` 无差异；Lockstep 已提交门没有恢复中会话时热路径无差异。
- **sync-aoi `-move-period` 缺省 200ms**（跟 `movement.DefaultMovePeriod`，2026-10-22）：[HB-DRIVEN-LOAD §4](docs/performance/HB-DRIVEN-LOAD-20261021.md) 的心跳驱动复跑命令显式加 `-move-period=100ms`，与之前的结果同口径；`MaxSpatialViews` 按 `玩家数 × -views-per-player` 放宽。
- **没有测量的**：心跳、移动、行为、技能 / Buff 的正式负载；ApplySync 预算与纯前缀切开之后的对比；选项 C 的组合参数；Linux。今晚清单。

## [v1.29.0] - 2026-10-19

次版本：wiring/web 的超时与请求体上限可配置、默认错误映射接 errcode、panic 日志带路由模板、路由级指标；`roost config check` 的 `--keys-only` / `--json` / 区分结论的退出码与跨服务一致性检查；各服务的 `etcd.advertise_addr` 互不相同；`roost.yaml` 的 `services.<name>.port_block` 端口块；卡牌 RPG 学习手册与验收脚本；Nest 生成器对找不到锁目标的 `//roost:nest` 报错。**含行为变化**（线上尚未部署，不做旧工程兼容）；生成物最低 core 由 v1.28.0 升到 **v1.29.0**（当前生成器写出的 `roost.yaml` 带 `port_block`，生成的 Makefile 按钉住的 core 跑 `cmd/roost`，钉 v1.28.0 时 `make id-check` 报 `field port_block not found in type roost.ServiceSpec`）。

**升级必读**（细节在下面各小节，操作顺序见发布说明 §1）：

- `roost.yaml` 的 `services.<name>.port_block` 必填：缺块号时除 `project sync` / `upgrade` 外的命令报错，先跑 `roost project sync`（或 `project upgrade`）自动分配；曾 `add service` 导致端口错位的旧工程，按 `config check --all` / doctor 的 WARN 改配置或改块号。
- 多服务共用 `etcd.advertise_addr`（如都写 `127.0.0.1:9000`）的旧工程，`roost config check --all` 退出码 4，按提示给各服务换端口（生成规则 `9000 + 块号`）。`deploy/dev/second-game.sh` 的第二个 game 端口改为 ops `9200+N`、advertise `8900+N`。
- `roost config check` 退出码：0 通过、1 命令没跑成、2 键错误、3 跨 Mod 规则错误、4 跨服务不一致、5 检查没跑全（修前工程编译不过时以 0 结束，任何失败都是 1）；按退出码或文本判断的脚本核对。
- wiring/web 默认错误响应：带 errcode 的错误 400 `{"ok":false,"code":<码>,"reason":"<message>"}`，没有码的错误 500 `{"ok":false,"code":1,"reason":"server error"}`；修前一律 400 `{"ok":false,"error":"<err.Error()>"}`，读 `error` 字段的客户端改读 `code` / `reason`。web Engine 改在 `Mod.Init` 建，Init 之前 `Register` 报错。
- Nest 生成器：标了 `//roost:nest` 却找不到锁目标的函数让 `roost generate` 失败（修前静默跳过并删除已生成的 Sender），按报错补 `target(s)` 或改参数类型名。

### Nest 生成器：`//roost:nest` 找不到锁目标时报错，不再静默跳过

- 标了 `//roost:nest` 的函数既没写 `target` / `targets`、参数类型名也不含 `Entity` 时，以前 `roost generate` 静默跳过、退出 0，还把此前生成的 Sender 当孤儿删除，业务只在编译时看到 `undefined: Register…NestHandlers`（卡牌 RPG 接入时遇到）。现在报 `nest: handler <名>: //roost:nest found no entity parameter: …` 并给出两种写法，generate 失败。
- 测试：`codegen/internal/nest` 的 `TestRoostMarkerWithoutAnEntityParameterIsRejected`（修前 `a //roost:nest handler with no entity parameter was silently skipped`）。文档：CODEGEN_REFERENCE §6、NEST_RUNTIME。升级影响：以前被静默忽略的这类函数现在让 generate 失败，按报错补 `target(s)` 或改类型名。

### 卡牌 RPG 接入：学习手册与业务消费者（scripts/test-card-rpg-generated.sh）

- 新增 [卡牌 RPG 框架学习与验收](docs/framework/CARD-RPG-INTEGRATION.md)（第一部分学习、第二部分验收）与 `scripts/test-card-rpg-generated.sh`：公共 CLI 生成 `game` 工程、Player / CardRun DAO、CardRun 实体定时器与 HeroStats 属性，业务规则只在 `scripts/testdata/card-rpg`（框架、生成器与 demo 不含这些规则）：配置按值捕获、抽卡保底与养成的序号账本、开局多实体事务、服务器权威回合与持久回合定时器、首通 / 扫荡 / 任务、视图裁剪。16 条场景全部 race、无 skip。
- 真实依赖：`ROOST_CARD_RPG_REAL=1`（需隔离 Mongo 副本集）追加 `TestCardRPGRealCrashRecovery`：strict WAL 有 5 条未投影记录时 SIGKILL 子进程，冷加载后核对资产与战斗、由驱动 `DeliverDue` 补触发一回合（离线只补一次）、续战领奖，第三个进程冷加载重试不重复扣费发奖；登记在根包 `integration_coverage_test.go`。
- 范围：教学夹具，一模板一张卡、每局至多 120 次动作、三个账本各 64 条后拒绝新写；没有生产容量、完整 Skill Host、客户端协议与跨服玩法的承诺。证明 / 不证明见手册第二部分与。

### roost config check：`--keys-only`、`--json` 与退出码、跨服务一致性（维护者 2026-10-19 批准，三项）

- **`--keys-only`**：只做键检查（YAML / sid / 生产禁用值与按框架声明查键），不编译工程、不跑跨 Mod 规则，每份文件以 `config keys ok, cross-mod rules not checked (--keys-only): <file>` 结束；可疑键不读业务声明复核，问题末尾注明。
- **`--json` 与退出码**：`--json` 在 stdout 输出一份报告（`files[]` 的 `keys` / `cross_mod` 为 `ok` / `failed` / `not_checked` 及错误列表与 `cross_mod_reason`，`cross_service`，`status`，`exit_code`）。退出码：**0** 全部通过；**1** 命令没跑成（参数、roost.yaml）；**2** 键错误；**3** 跨 Mod 规则错误；**4** 跨服务不一致；**5** 检查没跑全（工程编译不过、跨 Mod 没查，或文件名认不出服务）；同时出现取最小非零码。新增 `roost.ExitError`，`codegen/cmd/roost` 的 main 按 `ExitCode()` 退出、细节已打在 stdout 时 stderr 只给一行摘要。**行为变化**：修前工程编译不过时 `config check` 以 0 结束（只打印 “NOT checked”），现在是 5；修前任何失败都是 1。文本结论行 `config is valid` / `config ok` / `config keys are valid (cross-mod rules not checked)` 保留，键错误改为 `config invalid: <file>` 加逐条列表。
- **跨服务一致性**：`--all` 与 doctor 新增的 `config-across-services` 共用 `checkConfigAcrossServices`。规则写在配置声明上：`configschema.Key` 新增 `Shared` / `Follows` / `Listen`（tag `shared:"<资源名>"`、`follows:"<键>"`、`listen:"<开关键>"`，随 `kitconfig_gen.go` 快照与 `--print-config-schema` 输出）。标了 shared 的：`nats.prefix`、`syncbus.prefix`、`etcd.service_prefix`、`dataengine.effects.stream` / `subject_prefix`（`saga.start_effect_stream` / `start_effect_prefix` 同组并 follows 它们）、`saga.database` / `stream` / `subject_prefix`、`remote_entity.mongo.database` / `snapshot_l2_key_prefix`、`singleton.key_prefix`；标了 listen 的：`ops.addr`（`ops.enabled`）、`web.addr`（`web.enabled`）、生成的 `player_access.tcp.addr`（`player_access.tcp.enabled`）。另有 `Unique`（tag `unique:"<组名>"`）：开发配置集里各服务取值必须两两不同，当前标在 `etcd.advertise_addr` 上（维护者 2026-10-19 决定各服务不同）；生成器给每个带 etcd 的服务 `127.0.0.1:9000+N`（N 是下一条的端口块号；game-demo 的 game / activity / match 为 9000 / 9002 / 9006，修前都是 9000），生产示例保持 `CHANGE_ME:9000`，新建与 `add mod` 追加同一规则（`localizeDevConfig`），`deploy/dev/second-game.sh` 派生的第二个 game 用 `8900+N`（`SECOND_ADVERTISE_PORT`）。修前红：`generated etcd.advertise_addr: game "127.0.0.1:9000", gate "127.0.0.1:9000"; want two different addresses`、`two services advertising one address: config check --all = <nil> (exit 0); want exit 4 naming etcd.advertise_addr`（`TestEtcdAdvertiseAddrDiffersPerServiceAndIsChecked`）。已有工程的配置不改写：多服务共用 `127.0.0.1:9000` 的旧工程跑 `config check --all` 会得到退出码 4，按提示给各服务换端口。共享资源名按进程读到的值比较（写的 → 缺省 → follows）；开发配置集里打开的监听地址端口相同且主机重叠即冲突（含同一服务内）。doctor 对生产示例只比较共享资源名。生成的玩家 TCP 接入层声明多一个 `listen` tag（生成代码只差这一处 tag，旧 core 忽略它，不提高最低版本）。
- **端口块（维护者 2026-10-19 决定）**：按服务区分的开发端口不再按服务名排序现算（修前 `add service field` 让新服务排到最前、拿走 game 的 9100，run.sh 里 game / gate 后移到 9101 / 9102、与它们的配置不一致——`TestPortBlocksAreStableAcrossAddService` 修前红：`deploy/dev/run.sh: game on ops port 9101; want 127.0.0.1:9100 (the port in its config)`、`field: ops.addr "127.0.0.1:9100", etcd.advertise_addr "127.0.0.1:9000"; want 127.0.0.1:9102 / 127.0.0.1:9002`、`config check --all = ... exit 4 ... port 9100 is listened on twice on one host: field ops.addr ... and game ops.addr ...`）。`roost.yaml` 新增必填、由生成器管理的 `services.<name>.port_block`（0～99、各服务不同、一经分配不再改变）：新建工程按“业务服务在前、托管框架服务在后、各自按名字排序”分配 0、1、2……（game-demo 端口逐字节不变），之后新增的服务取当前最大块号 + 1，删除不回收；`roost.yaml` 缺块号时其他命令报错并给出下一个空闲块号，`roost project sync` 自动分配并写回。全部按服务端口只从块号派生（`port_blocks.go` 的 `portsFor`）：ops `9100+N`、`etcd.advertise_addr` `9000+N`、`second-game.sh` 的 ops `9200+N` 与 advertise `8900+N`（修前是“第一个 + 10”，第 11 个服务起会撞端口；game-demo 的 second-game 由 9110 / 9010 变为 9200 / 8900）。`config check --all` 与 doctor `config-across-services` 在开发配置的 `ops.addr` / `etcd.advertise_addr` 端口与块号派生值不一致时给 WARN（`cross_service.warnings`，不影响退出码）。回归 `TestPortBlocksAreStableAcrossAddService`、`TestPortBlockIsARequiredManagedManifestField`。**升级**：项目未上线，不做旧工程兼容、不从已有配置推断块号——没有 `port_block` 的 `roost.yaml` 加载即报错，运行 `roost project sync` 按上面的规则分配（多服务旧工程若曾 `add service` 导致端口错位，分配结果可能与已有配置不一致，按 WARN 改配置或改块号）。
- **测试（先红后绿）**：`TestConfigCheckAllComparesSharedNamesAndPortsAcrossServices`（修前：`nats prefix: config check --all = <nil>; want an error naming nats.prefix`、`ops port: config check --all = <nil>; want an error naming ops.addr`、`doctor has no config-across-services item`）、`TestConfigCheckKeysOnlyAndJSONReport`（新参数；修前 `flag provided but not defined: -keys-only`）；`TestConfigCheckRunsCrossModRulesThroughTheProcess` 补退出码 3 与新生成 game-demo（10 个服务）`--all --json` 全部通过、无误报；`TestConfigCheckAllValidatesEveryDeclaredService`、`TestConfigCheckRejectsMisspelledFrameworkKeys` 按退出码断言（编译不过的夹具改为期望 5 或用 `--keys-only`）。
- 文档：CODEGEN_REFERENCE §14（`--keys-only`、跨服务规则、`--json` 字段、退出码表）、PROJECT_GENERATOR doctor 项、BEGINNER_WORKBOOK、`roost help config`、guide/07-config §2、impl/12-codegen。

### wiring/web：超时与请求体上限可配置、错误映射接 errcode、panic 日志带路由模板、路由级指标（维护者 2026-10-19 批准，web P1 四项）

- **配置**：新增 `web.read_header_timeout`（缺省 5s，≥ 100ms）、`web.read_timeout`（15s，≥ 100ms）、`web.write_timeout`（15s，≥ 100ms）、`web.idle_timeout`（60s，≥ 1s）、`web.max_body_bytes`（1048576，1～67108864），经 `httpserver.WithTimeouts` / `WithMaxBodyBytes` 生效；缺省值就是新导出的 `httpserver.DefaultConfig()`（原 `defaultConfig`）。写 0 或负数被拒绝（httpserver 把非正值当取缺省）。`ValidateConfig` 新增跨键规则：`web.read_header_timeout` 不得大于 `web.read_timeout`（开发与生产都查，报错点名两个键）；生产非回环地址仍要 `web.allow_public_addr`。Engine 改为在 `Mod.Init` 按配置建（Init 之前 `Register` 报错）。生成工程新装 web Mod 时 `web:` 段多出这五个带注释的键（`kitconfig_gen.go` 已重新生成）；已有工程不改写，不写即取缺省。
- **错误映射**：`webroute.DefaultErrorMapper` 改用 `errcode.ClientError`：带码的错误回 **400** `{"ok":false,"code":<码>,"reason":"<message>"}`（被包装的原因不进响应体）；没有码 / `CodeInternal` 的错误回 **500** `{"ok":false,"code":1,"reason":"server error"}`，不再把 `err.Error()` 交给客户端。`WriteResultWithMapper` 对映射成 5xx 的错误记 Error 日志 `webroute: route failed with a server error`（`request_id`、原文 `err`）。**行为变化**：修前任何错误都是 400 `{"ok":false,"error":"<err.Error()>"}`；按 `error` 字段取错误文本的客户端改读 `code` / `reason`。传输层错误（JSON 解码 400、请求体超限 413、panic 500）的响应体不变。业务仍可用 `WriteResultWithMapper` 覆盖。生成的路由代码不变（仍调用 `WriteResult`）。
- **panic 恢复**：httpserver 已有恢复中间件（响应未开始时回 500，已开始时中止连接），不另加一层；日志 `http server panic` 新增 `route`（chi 路由模板，例如 `/items/{id}`；新导出 `httpserver.RoutePattern(r)`），原 `path` 保留。
- **路由级指标**：web Mod 在 Engine 上装 `observeRoutes`：`web.request.total{route,method,class}`（Counter）与 `web.request.duration{route,method}`（Histogram），`route` 取路由模板、未匹配记 `_unmatched`，非标准 method 记 `_other`，`class` 为 `1xx`～`5xx`；5xx 另记 Warn `web: request failed`（`route`、`method`、`status`、`request_id`、`duration`），与上面的错误日志按 `request_id` 对上。登记于 OBSERVABILITY“业务 HTTP 路由（wiring/web）”。
- **测试（先红后绿）**：`infra/network/webroute` 的 `TestWriteResultMapsErrcodeAndHidesInternalErrors`（修前：`coded error = 400 {"error":"gold_not_enough: gold not enough: balance 3 \u003c price 5","ok":false}`）；`wiring/web` 的 `TestWebModAppliesDeclaredTimeoutsAndBodyLimit`（修前：`web.read_header_timeout is not declared by the web mod` 等五条、`POST a 31-byte body with web.max_body_bytes=16 = 200 ...; want 413`）、`TestWebModRecoversPanickingRouteAndLogsTheTemplate`（修前：`panic log does not name the route template /items/{id}`，日志只有 `path=/items/42`）、`TestWebModRecordsPerRouteMetricsByTemplate`（修前：`web.request.total{GET /items/{id} 2xx} = 0, want 2` 等）；`TestWebModRefusesPublicAddrInProductionUnlessAllowed` 补请求头期限规则。均 `-race`。新手工程 `add webroute` 实走（私有 Mongo / NATS / Redis / etcd 进程）：正常 200、超限 413、业务错误码 400 `{"code":100901,...}`、内部错误 500 且不含原文、panic 500 且下一请求 200、`write_timeout: 1s` 下 2s 的路由客户端得到空回复，`/metrics` 按路由模板出数。
- 文档：CODEGEN_REFERENCE §11（配置表、错误响应、指标）、`roost help webroute`、BEGINNER_WORKBOOK、OBSERVABILITY、guide/14-foundation、impl/13-wiring。

## [v1.28.0] - 2026-10-19

次版本：Sync 慢消费者统一为“跟不上就断开”与自身视图（self_sync）、嵌入 TCP 每连接出站队列与 Lockstep 追帧背压、Saga 原生步骤 / effect 消费者进框架与性能优化、按实体的持久定时器（entitytimer）与 Scheduler 重构、DataEngine 删档后拒绝 GetOrCreate 重建与特殊记录合并 checkpoint、DAO 持久文档结构体与持久键告警、match 保留期与跨分区原子成局，以及七轮新用户试用带来的生成器修复。**含破坏性变化**（线上尚未部署，不做旧数据 / 旧进程兼容）；生成物最低 core 由 v1.26.0 升到 **v1.28.0**（生成物用到 `dataengine.NewStoredKeySet`、`saga.Engine.GetByBusinessKey`、`wiring/selfsync`、`framework/nest/entitytimer` 等新 API，钉 v1.27.0 编译失败）。

**升级必读**（细节在下面各小节，操作顺序见发布说明 §1）：

- match 队列键加 hash tag：先停旧匹配服务、清空 `<key_prefix>:queue:*`（等待中的票作废），再起新版本；`Matchmaker` / `Store` 的业务替身补 `CommitAcross`。
- Sync 慢消费者：推送在活着的连接上被拒即关闭该玩家全部连接（独立 Gate 下客户端会看到被服务端断开，按普通断线重连）；Manager 的线协议 epoch 改为单调递增，客户端不能假设首帧 epoch 为 1。
- 嵌入 TCP：`TCPRuntime.Push*` / `Session.Reply` 改为只入队（返回 nil 表示已准入），超过 1024 帧或字节上限、或一帧在 `write_timeout` 内写不出就关连接。
- API：`lockstep.NewTCPSender` 多一个参数（实时 / 追帧两个 push，都不能为 nil）；`entitysync.Manager.RegisterPolicy(apply, pending...)` 改为 `RegisterPolicy(entitysync.PolicyHooks{...})`；`timer.Scheduler.ChangeTimer` / `RemoveTimer` 在 Tick 期间对不存在的 ID 返回 false；`RecordExp`（demo）返回 error。
- Lockstep 历史默认只保留 3600 帧，越界追帧下发 C9 失败通知；客户端与服务端须同版本。
- errcode 新增框架段 1–999：`entity_not_found = 2`、`entity_deleted = 3`；`ids.errcode` 下界须 > 999。
- DAO 持久键：`bson:"x"` 就是持久键，没写时是字段名 snake_case；重新 `roost generate` 后 `gen_*_dao.go` 多出持久文档结构体；写了与 snake_case 不同 `bson` 名的字段键会变（生成期 WARN，需先迁移）；库里有、DAO 未声明的键加载时 WARN 但**不读入**，下一次整文档写回即删除——改名 / 删字段前保留原 `bson` 名或先离线迁移再提升 schema。
- 新生成工程的共享资源名（总线前缀、DataEngine / saga / Remote 库、effects / saga / sync 流、etcd 前缀、DAO 库名）按工程名派生；已有工程配置不改写，同一工程所有服务须一致。
- saga：`start_effect_*` 不写时取 `dataengine.effects`，与它不一致时拒绝启动；`definition.go` 不再生成 `Subscribe<Step>`；demo 收件箱集合改名。
- 删档后同 ID 经 GetOrCreate 返回 `entity_deleted`；修复前写进 WAL 的“删档后重建”记录仍会让投影 fatal，停旧进程并清空该 sid 的 WAL 目录与测试库。
- 指标：demo `scene_session_reopen_failed_total` → `scene_session_open_failed_total`；`configdata.reload.total` 新增 `result="unchanged"`。
- `roost config check` 的结果行改为 `config keys are valid (cross-mod rules not checked)` 等（工程编译不过时），按文本匹配的脚本注意。

### match：大队列按 Partition 分键；跨分区原子成局 `CommitAcross`；键名加 hash tag（维护者 2026-10-19 批准）

- **背景**：`service/match` 一个分区（`Queue.Partition`）的全部状态是一个整体读写的版本化值。按段位档 / 地区 / sid 组分区已能把大队列拆成多个键，但“放宽匹配”——一局票来自同一逻辑队列的几个分区——没有原子成局的办法，只能对各分区分别 Commit，任何一边失败都留下半局。
- **新增 `Store.CommitAcross(ctx, TicketRefs)`**（也在 `Matchmaker` RPC 上，按 `TicketRefs.LogicalKey()` 路由）：票来自 Mode + GroupSize 相同、只差 Partition 的分区（否则 `ErrQueueInvalid`），张数等于 GroupSize。一次多键比较并设置里校验每张票仍在自己的分区等待、主体不重复，在每个涉及的分区写入同一场比赛并标记票已匹配，所有分区同时生效或都不生效；保留期内同一票集合重放返回原 Match，超期报 `ErrTicketMissing`；全部票在一个分区时等同于 `Commit`。比赛在每个涉及的分区各存一份（新字段 `Match.TicketPartitions` 与 `TicketIDs` 一一对应），任一涉及分区都能 `Match` 读到；保留期清理按分区各自进行，每个分区里比赛与本分区的票同进同出。
- **多键原语**：`fredis.CompareAndSetAll`（一个 Lua 脚本先逐键比较、全部通过才逐键写）与 `versionstore.MultiUpdater.UpdateAll`（MemoryStore 与 RedisStore 都实现；Redis 版每个键带写令牌，回复丢失时按令牌判定，判断不出时返回 `*UnknownOutcomeError` 但不能交给 `Resume`，靠 mutate 自身幂等）。普通 Enqueue / Cancel / Commit / Sweep 仍只碰一个键。
- **键名改动**：`Queue.Key()` 由 `<Mode>:<GroupSize>:<Partition>` 改为 `{<Mode>:<GroupSize>}:<Partition>`，Redis 键 `<prefix>:queue:{<Mode>:<GroupSize>}:<Partition>`（`match.RedisKey`），花括号里的逻辑队列是 Redis Cluster 的 hash tag，同一逻辑队列的分区同槽，多键脚本才能执行；`escapeKeyField` 另转义 `{` `}`，hash tag 不会被 Mode 里的花括号截断。`key_prefix` 自带 hash tag 仍可用，第一对花括号为空时 `NewRedisStore` 拒绝。代价：一个逻辑队列的全部分区在同一个 Cluster 节点。
- **测试（先红后绿）**：`TestCommitAcrossFormsOneMatchVisibleFromEveryPartition`、`TestCommitAcrossIsAllOrNothing`、`TestCommitAcrossReplayFollowsRetention`、`TestCommitAcrossRefusesSetsOutsideOneLogicalQueue`、`TestCommitAcrossRacesSinglePartitionOperations`（-race）；按分区逐个 Update 的非原子写法下 `TestCommitAcrossIsAllOrNothing` 报 `cancelled ticket: partition gold moved from version 2 to 3`。`TestPartitionsOfOneLogicalQueueShareAHashTag`（旧键：`the partitions of one logical queue hash on 6 different tags`；不转义花括号：`mode "x}y": group sizes 5 and 10 hash on the same tag`）、`TestNewRedisStoreRefusesAPrefixThatBreaksTheHashTag`。versionstore `TestUpdateAll*`（逐键 CompareAndSet 的写法下 `a = {Value:{Name:a Total:2} Version:3} … want a at v2 total 1 (the lost attempt wrote nothing)`），fredis `TestCompareAndSetAll*`。真实 Redis：单机 `TestMatchCommitAcrossPartitionsOnRedis`、`TestUpdateAllRetriesAsAWholeOnRedisIntegration`、`TestCompareAndSetAllIsAllOrNothingIntegration`；私有 3 主 Redis Cluster `TestCrossPartitionCommitRunsOnRedisCluster`（`ROOST_REVIEW_CLUSTER`，service/match 已加入 `redis-cluster-suites.sh`；旧键：`the partitions of one logical queue are in slots map[5987:true 8295:true 15252:true 15534:true]`，跳过槽检查后 `CROSSSLOT Keys in request don't hash to the same slot`）。
- **升级**：键名加 hash tag，**旧键不迁移**（尚未上线）：升级前停掉旧的匹配服务并清空 `<key_prefix>:queue:*`，等待中的票随之作废，玩家重新排队；先停旧再起新，新旧进程不能共用一个 Redis 前缀。`match.sweep_queues` 的写法不变（每个分区单独一条 `mode:size:partition`）。实现了 `Matchmaker` / `Store` 的业务替身要补 `CommitAcross`。
- 文档：`service/match` 包注释、`Queue` / `Store.CommitAcross` / `NewRedisStore` 注释、guide/09-services §4（分区维度、每分区规模建议与实测、代价、跨分区成局何时用）、MOBA-INTEGRATION §2 / §3 表、§5.1（放宽匹配与可编译示例）/ §7行、wiring/SERVICES.md、wiring/scripts/integration/README.md。

### MOBA 接入：5v5 三路业务消费者与真实进程演练（2026-10-19）

- `scripts/test-moba-generated.sh` 在双英雄入门之外加 5v5 三路业务夹具（只在 `scripts/testdata/moba`，框架、生成器与 demo 不改）：准备 / ban-pick、三路参考模拟、BattleDirectory 固定 Match ID → Round ID、BattleRound 输入帧日志先 strict 提交再广播、battle host 业务 Epoch 与交接、Player 原服奖励回执。缺省场景由 12 条增至 25 条，全部 race、无 skip。
- 真实依赖：`ROOST_MOBA_REAL=1` 追加 `TestMOBARealActiveRoundCrashRecovery`（子进程提交到第 20 帧、WAL 未投影时被 SIGKILL，父进程从同一 WAL / Mongo 恢复并续到第 40 帧）；再加 `ROOST_MOBA_ROUTING=1`（需 `ROOST_DATAENGINE_IT_NATS_URL`）追加 `TestMOBARealCrossSIDHostRouting`（同机五进程 NATS：宿主交接、旧宿主 / 旧会话 / 错来源被拒、原服奖励半途 SIGKILL 后重投只计一次）。两条登记在根包 `integration_coverage_test.go`。
- 范围：教学夹具，单局日志上限 600 帧、目录与每名玩家回执各 64 局；没有 tick 预算、权威 HA、常驻奖励调度与端到端客户端链路的承诺。证明 / 不证明见 [MOBA-INTEGRATION](docs/framework/MOBA-INTEGRATION.md) 第二部分与。

### match：已结束的票、比赛与排队请求记录只保留固定时长（维护者 2026-10-19 方案 A）

- **问题**（MOBA 接入审查发现）：`service/match` 一个队列的全部状态（`queueState`）是一个版本化值，Redis 存储每次 Enqueue / Commit / Sweep 都整体读写它；其中 `Tickets`、`Matches`、`Requests` 只增不删，状态无界增长、每次操作越来越慢，同一票集合的 Commit 重放也因此“没有时间窗口”。
- **决定**：维护者 2026-10-19 选方案 A——已结束记录只保留固定时长。
- **改动**：新增 `match.retention`（`Config.Retention`，缺省 `DefaultRetention` = 10 分钟，不得小于 1s）。已成局 / 取消 / 过期的票、已提交的比赛与排队请求记录从结束起至少保留这么久，之后在下一次写入（Enqueue / Cancel / Commit 开头的同一处清理）或 Sweep 时、在同一次比较并设置里移除（`pruneResolvedLocked`）；比赛与它消耗的票同时移除，请求记录随票移除，等待中的票不论等了多久都不动；Sweep 的移除不受 `limit` 约束、不计入返回值。状态有界不依赖是否配置 `match.sweep_queues`。
- **缺省 10 分钟的理由**：读者都是短窗口——匹配器的 Commit 重试（调用超时 3s）、客户端同一 requestID 的排队重试（秒级）、玩家轮询自己的票与成局成员；10 分钟是票期限缺省值（5 分钟）的两倍。开局后的长期身份由业务保存（MOBA-INTEGRATION §5.1），匹配记录不是对局档案。实测每名成局玩家约 580 字节，每秒成局 1 人的队列 10 分钟约多 0.35 MB。
- **行为变化**：保留期内读票、读比赛、Enqueue 重放、Commit 重放都返回原结果；超期后 `Ticket` / `Match` 读到不存在，同一票集合的 `Commit` 报 `ErrTicketMissing`（被移除的票 ID 不会回到等待状态，不会成第二局；game-demo 匹配器已把它当作“这一组提交不了”跳过），同一 requestID 的 `Enqueue` 是一次新的排队。
- **测试（先红后绿）**：`TestResolvedRecordsArePrunedAfterRetention`（修前：`after retention the queue state still holds 400 tickets, 150 matches, 400 requests (207590 bytes, was 207590)`）、`TestCommitReplayAfterRetentionReportsTheTicketsMissing`（修前重放仍返回原 Match、err 为 nil）、`TestCommitReplayInsideRetentionReturnsTheOriginalMatch`（边界内返回原 Match、越过 1s 后 `ErrTicketMissing`）、`TestPruningNeverTouchesLiveOrRecentRecords`、`TestEnqueueRetryAfterRetentionQueuesAgain`、`TestConcurrentCommitsAndSweepsAgreeAcrossRetention`（-race）、`TestRetentionConfigIsValidated`、`wiring/match` 的 `TestRetentionConfigurationReachesTheStore`；真实 Redis `TestMatchRetentionShrinksTheQueueKeyOnRedis`（`wiring/integration`，`-tags integration` + `REDIS_ADDR`）。
- **升级**：存储格式不变（只是少了到期记录）；新键有缺省值，不改配置即可升级。生成工程的服务配置会多出带注释的 `retention: 10m`（配置快照 `codegen/internal/roost/kitconfig_gen.go` 已重新生成）。
- 文档：`service/match` 包注释与 `Store` 注释、guide/09-services §4、MOBA-INTEGRATION §5.1 / §7（MOBA 范围小节、“匹配队列状态”行）、wiring/SERVICES.md、demo WALKTHROUGH。

### 新用户试用第七轮的修复（2026-10-19）

登记。

- **DAO 持久键：显式持久名生效、改字段告警、旧键不再加载（第 1 项，DESIGN-TODO D13，维护者 2026-10-19 决定）**：DAO 定义里字段的 `bson:"x"` 就是持久键，没写时是 Go 字段名的 snake_case；键须字母开头、只含字母数字下划线、不以 `_` 开头、同一类型内不重复，`bson` 选项只认 `omitempty`（照抄进生成的标签），其余选项与 `bson:"-"` 生成期报错；9baf02a1 的“bson 被忽略”告警删除。生成的 `gen_<x>_dao.go` 新增持久文档结构体 `<dao>PersistDoc`（每个持久字段一行显式 `bson` 标签）、键集合 `<dao>StoredKeys` 与回滚快照 `<dao>RollbackDoc`，整文档写入、水合、回滚、增量补丁的键都来自它（整文档写入由 `bson.M` 改为结构体编码，顶层键按声明顺序）。**改字段告警、不拒绝**：`roost generate` 以上一次生成物为基线，持久键消失 / 新增 / 类型变化各打一条 `WARN: <Dao>: stored key "gold" (Gold int64) is no longer generated ... it will not be read, and the next full write of each document deletes it ...`（提示 `schema=` 是否提高）；生成的 `RestorePersisted` 对库里有、结构体没有的键打 `dataengine: stored document has a key the DAO does not declare; it is no longer read`（每进程每 DAO 每键一次，计数 `dataengine.dao.unknown_stored_key.total{dao}`），照常加载。**旧字段不加载**（维护者 2026-10-19 原话：“旧字段就不 load 了，给一个业务层的约束或者通知就可以了”）：这些键不读入、不在 DAO 内存里携带，下一次整文档写回（含 Remote data 信封替换）就把它们去掉，与 D13 之前的写入语义一致；单字段补丁不碰它们，它们留在库里但不再被读取。**业务层约束**：改名 / 删字段前要么保留原 `bson` 名，要么先离线迁移再提升 schema（SCHEMA-MIGRATION §1），否则旧数据不再加载、写回即丢失。`roost add dao` 骨架注释建议每个持久字段写 `bson` 名（改 Go 名时保留它即可保住数据）。**兼容与升级**：已生成工程重新 `roost generate`，`gen_*_dao.go` / `gen_*_nested.go` 多出上述结构体（预期变化）；`bson` 名与 snake_case 相同的字段（模板与示例都是）存储键不变、无需迁移；写了不同 `bson` 名的字段键会变成该名字（生成期会 WARN，原 snake_case 键下的旧值不再加载，需先迁移）；嵌套字段上的 `omitempty` 现在生效（demo `TimerNode.Payload` 为空时不再写出）。生成代码用到新 API（`dataengine.NewStoredKeySet`），发版时须把 `minimumVersions.Core` 升到本版本，否则 `codegen/scripts/dao-golden-runtime.sh` 对已发布最低版本编译失败（脚本新增 `ROOST_CORE_REPLACE=<checkout>` 用本地 roost-core 运行）。回归：`TestTheDeclaredBSONNameIsTheStoredKey`、`TestInvalidDeclaredStoredKeysFailGeneration`、`TestGenerateWarnsWhenAStoredKeyChangesAgainstThePreviousOutput`（修前改名后生成只输出 `generated:` 行）、`TestEveryKeyTheGeneratedDaoSpellsIsATagOfItsDocumentStructs`、`framework/dataengine` 的 `TestStoredKeySet*`，dao 运行时 `TestUnknownStoredKeysWarnOncePerKeyAndAreNotLoaded`、`TestThePersistDocumentHasOneShapeAndRoundTrips`，真实 Mongo 的 `TestOldStoredKeysAreNotLoadedAndTheNextFullWriteDropsThemRealMongo` / `TestRemoteEnvelopePayloadDropsOldStoredKeysRealMongo`（对 322a7c40 的实现——未发版、同日按维护者新决定调整——这两条红：`after a full write the old keys [old_gold pos.old_z equips.1.old_color] are still stored, want them dropped`、`remote payload carries old keys [old_gold pos.old_z equips.1.old_color], want them dropped`）。
- **发起方按业务键查 saga 结果（第 2 项）**：新增 `saga.Engine.GetByBusinessKey(ctx, sagaType, businessKey)`（`(Type, BusinessKey)` 本就唯一；还没启动时 `ErrNotFound`）；`roost add saga` 生成的 `definition.go` 带 `Lookup(ctx, engine, businessKey)`，`EmitStart` 注释与 help / next 提示写明业务键取能交还给客户端的值。`EmitStart` 签名不变；已生成的 `definition.go` 不改写。回归：`framework/saga` 的 `TestEngineFindsTheSagaAnInitiatorStartedByBusinessKey`（修前编译失败：`e.GetByBusinessKey undefined (type *Engine has no field or method GetByBusinessKey)`）、`TestAddSagaNativeGeneratesStepsHandlersAndSenders` 新断言（修前红：`definition.go has no Lookup by business key for the initiator`）。
- **webroute 链路修通（第 4 项）**：修前 `roost add webroute ShopPrice` 只写路由文件，`go build` 报 `service/web/shop_price.go:11:34: undefined: Service`，roost.yaml 不开 feature，生成的 `RegisterRoutes` 没有任何地方提供服务。新增 **`wiring/web`**（Mod 名 `web`，配置 `web.enabled`（缺省 true）、`web.addr`（缺省 `127.0.0.1:8080`）、`web.allow_public_addr`（生产绑非回环必须写 true））：Start 只 bind（端口占用即启动失败），路由只在 Service.Init 里经 `kitweb.RegisterRoutes(registry, modules...)` 登记，service.started 冻结路由表并开始 Serve、之后再登记报错，service.stopping 时 `http.Server.Shutdown`；不做鉴权。`add webroute <name> [-service svc]` 现在开启 `webroute` feature（`service/web/doc.go` 定义 `Service` 并注释用途）、给宿主服务装 web Mod 并补 `web:` 配置段、立即生成 `webroute_gen.go`，next 提示给出 Init 一行与 curl；doctor 新增只读 `webroute:serve`（有生成的路由但没有服务登记、或登记了但服务没装 web Mod 时 WARN）。生成器配置快照（`kitconfig_gen.go`）随之更新。回归：`TestAddWebRouteEnablesFeatureMountsWebModAndBuilds`（修前红：`add webroute did not enable the webroute feature`、`did not mount the web mod on game`、`did not write service/web/doc.go` 等）、`wiring/web` 的 `TestWebModServesRoutesRegisteredInServiceInit` 等三条（`-race`）。
- **`add endpoint` 接管协议生成的未改动占位（第 5 项）**：修前 `add protocol` → `roost generate` → `add endpoint` 报 `game/controllers/player/rename_player.go already exists`。现在占位（骨架标记、唯一函数 `Controller.Handle<Protocol>`、只返回 `fmt.Errorf("Handle<Protocol>: not implemented")`）未改动时直接替换；改过的占位报 `... it is the placeholder roost generate wrote for Handle<Protocol>, but it has been edited ... delete the file and run this command again`，其他文件报 `... is not the untouched protocol placeholder; delete or rename it ...`，均不覆盖。回归 `TestAddEndpointTakesOverTheUntouchedProtocolPlaceholder`。
- **属性生成器上手（第 3 项）**：新增 `roost add attribute <Profile>`（修前 `unsupported artifact kind "attribute"`）：写 `game/gameplay/attribute/<profile>.go` 骨架（带 `dirtyMask uint64`；第一个 profile 带示例字段与派生公式，之后的只留 TODO，`index=` 取已有范围之后），立即跑属性生成器，feature 未开启时开启并 project sync（写 `doc.go` 与受控 `runtime.go`）；失败回滚已写文件。`roost help attribute` 的目录修为 `./game/gameplay/attribute`（修前写 `./game/attribute`，generate 不读），示例补 `dirtyMask`（修前照抄被拒：`PlayerProfile must declare an unexported `dirtyMask uint64` field`）。feature 开着但没有 `runtime.go` 时 `roost generate` 报错指向 `roost project sync`（修前静默生成、编译时才因 `AttrID` 等未定义失败）。回归：`TestAddAttributeEnablesFeatureWritesProfileAndGenerates`、`TestAttributeHelpMatchesTheGenerator`、`TestGenerateAttributeWithoutRuntimeNamesProjectSync`。
- **`roost config check` 跑跨 Mod 规则（第 7 项）**：修前 `saga.start_effect_stream` 与 `dataengine.effects.stream` 不一致时它报 `config is valid`，而进程 `--check-config` 与 doctor 拒绝。现在键检查通过后，用与 doctor 同一个编译出的进程（`projectProcess.checkConfig`）运行 `--check-config`，跨键（`ValidateConfig`）与跨 Mod（`app.ModConfigCrossChecker`）规则只有进程里那一份；工程编译不过时打印 `cross-mod rules NOT checked ...`，结果行改为 `config keys are valid (cross-mod rules not checked)` / `config keys ok (cross-mod rules not checked)`（按文本匹配 `config is valid` / `config ok` 的脚本注意）。代价：`config check` 现在会编译一次工程。回归 `TestConfigCheckRunsCrossModRulesThroughTheProcess`（修前红：`config check = <nil> (stdout "config is valid: .../config.game.yaml")`）。
- **`add effect` 载荷骨架提示 `Owner().UniqueID()`（第 7 项）**：组件里 `Owner().ID()` 是编码后的 EntityID（实测 9423877 而不是 9203）；注释写明取玩家号用 `UniqueID()`。生成代码只差注释，已生成的 effect 文件是业务文件、不改写。
- **C# 客户端 SDK 测试进入自动检查（第 6 项）**：`client/dotnet/Roost.Client.Tests` 不带参数运行时修前直接崩溃（`System.IndexOutOfRangeException: Index was outside the bounds of the array. at Program.Main(String[] args) in .../Program.cs:line 17`），现在只接受 `<packets.json>` 或 `<packets.json> <host> <port>`，其他参数个数打印用法并以 2 退出。新增 `scripts/test-client-dotnet.sh`（金样 + SDK 自测 + `TestClientSDKAgainstGeneratedPlayerTCP`；缺 dotnet 打印 SKIP、以 0 退出，`ROOST_REQUIRE_DOTNET=1` 时失败，`ROOST_DOTNET_GOLDEN_ONLY=1` 只跑金样与自测）；`scripts/pretag.sh` 第 6 步跑金样与自测；CI 新增 `client-dotnet` job（`actions/setup-dotnet` v4.3.1 按 SHA 固定，.NET 10）；client/README 写明何时跑。

### 投影 checkpoint 缺省间隔保持 20 ms；原生步骤容量数字在生成器与文档里更新（2026-10-19）

- **决定**：维护者 2026-10-19 按推荐选 A——`dataengine.projection.checkpoint_interval` 缺省保持 20 ms。20 ms 下特殊记录（投影事务约 16 ms）积压时合并系数约 2；需要更高吞吐的部署可调大，代价是崩溃后重放窗口与未确认额度变长（重放仍幂等）。代码与配置缺省都不变。
- **生成器文案**（只改注释与提示字符串，不改行为）：生成的 `saga/<name>/steps.go` 容量注释、`roost add saga` 的 capacity 提示与 `roost help saga` 改为合并 checkpoint 后的实测——投影器约 20 条/s；单进程两步原生步骤 saga 正向约 8/s、全补偿约 5/s 以内 P50 在 1 秒内（P99 0.8 / 1.2 s），正向 10/s 0 笔终态不对但积压、P50 2.2 s，正向 12/s、全补偿 7/s 起崩溃（上限档各单样本）；保留“量大时按 sid 分片多进程、原生步骤加 `WithAdmit`”。报告链接由 SAGA-OPT 换成 。
- **升级**：已生成工程里的 `steps.go` 是业务文件，不改写；只有新 add 的 saga 带新注释。
- 文档：CONTRACT-2026-10-18-projector-checkpoint-merge、SAGA-CHECKPOINT §5、guide / impl 03-dataengine、guide/06 §5、MMORPG-INTEGRATION（缺省间隔已决定、生成器数字已更新）、codegen 的 CODEGEN_REFERENCE / PROJECT_GENERATOR / BEGINNER_WORKBOOK。

### DataEngine：带回执 / effect 的特殊记录与普通记录合并 checkpoint（2026-10-18）

- **决定**：维护者 2026-10-18 在 saga 原生步骤性能的第三档里选 A——特殊记录投影后不再每条立即 checkpoint，按 `CheckpointInterval` / `CheckpointRecords` 与普通记录合并；B（合批带回执 / effect 的记录）与 C（WAL 与 Mongo 分盘）不做。
- **改动**（`framework/dataengine/engine`）：`ReplayPass` 删掉特殊记录投影前的确认，投影后不再因“特殊”强制确认；仍逐单元立即确认的只有单 mutation 快路记录（不写事务标记、只靠 `_last_tx`）与只实现 `ProjectionStore` 的 Store。快路判定收成 `projectsOnFastPath`，投影器与 `MongoStore.ProjectFenced` 共用。`BatchProjectionStore` 文档契约补上“带 effect / 回执 / Remote 写的记录在后续版本写入后仍能重放”（仓内唯一实现 `MongoStore` 本已满足）。并行 Remote 窗口不变。
- **为什么安全**（方案）：checkpoint 只决定崩溃后从哪里重放，没有读者依赖它；特殊记录的投影事务先查事务标记再判 lease fence，标记与业务写、回执、outbox、Remote 提交同事务，重放返回首投结论，不重判 fence、不重复暂存。逐条确认是 `646ce63f` 引入合并时对特殊记录的保守沿用，没有专属理由。崩溃后多重放的已投影记录 ≤ `CheckpointRecords` 条，只来自约一个间隔加一个单元的窗口。
- **性能**（夹具 B 同机前后对照）：积压时每条特殊记录 0.56～0.75 次确认（修前 1 次），投影器约 15 → 20 条/s；正向 8/s 由崩溃变为 P50 517 ms / P99 793 ms，正向 10/s 由崩溃变为全部正确（积压、P50 2.2 s），全补偿 5/s P50 3.9 s → 688 ms；正向 12/s、全补偿 7/s 起仍崩溃（上限档各单样本）；持续档（正向 5/s、全补偿 3/s）没有积压，不变。真实 WAL 微基准 256 条全特殊记录 256 → 1 次 checkpoint、2.27 s → 10.2 ms。合并系数受缺省 20 ms 间隔限制，缺省值未改。
- **测试（先红后绿）**：`TestSpecialRecordsShareCheckpointThresholds`、`TestFastPathRecordStillConfirmsPrecedingSpecialRecords`、`TestSpecialRecordCheckpointLossReplaysTheWholeUnconfirmedPrefix`（修前 acks=8 want=1 等）；真实 Mongo 崩溃注入 `TestRealMongoSpecialRecordsReplayExactlyOnceAfterLostCheckpoint`（修前失败于 n=1；“重放时先判 fence”的变异会被它抓到）与 saga 级重启 `TestRealStepsRestartReplaysUnconfirmedProjectionsExactlyOnce`（守卫）。`TestMultiBatchCapabilityAndSpecialBoundaries` 期望改为合并后的序列，`TestProjectorStopsAfterSegmentAckFailure` 改用条数阈值触发确认失败。
- **升级**：WAL、checkpoint、Mongo 格式与配置键都不变，新旧进程可互换数据；只想保留逐单元确认可设 `dataengine.projection.checkpoint_records: 1`。
- 文档：impl/03 §2 第 7 条、guide/03 §3、guide/06 §5与新拆出的“投影 checkpoint 与 outbox 唤醒同盘”、性能报告与 README。生成器骨架里的容量数字仍是合并前的保守值，未改。

### game-demo World 定时器恢复手写（维护者 2026-10-18）

- **决定（维护者原话）**：game-demo 是手写的参考实现，不迁到生成器产物上；生成器只生成框架内容，不能生成 demo。D11（`5581deeb`）把 World 迁到了 `roost add timer` 的生成产物，现撤回；`roost add timer` 生成器本身不变，新手工程照常用。
- **World 现为手写、直接调用框架的 entitytimer 驱动**：`game/entities/world/timer_component.go`（组件类型号 2006 不变；`TimerComponent` 持有 `entitytimer.Host`，手写 `worldTimerStore` 把 `WorldDao.Timers` / `TimerSeed` 适配成 `entitytimer.Store`；`TimerDriver`、`TimerTickHandler`、活动阶段回调；组件只暴露 `ScheduleActivityPhase` / `PendingActivityPhase` / `Tick`）、`game/handler/tick_world_timers.go`（`handlerTickWorldTimers`，名字与驱动的对齐由 `tick_world_timers_test.go` 守）、game 服务 `activity.go` 的 `startWorldTimers`（`Service.Init` 在 `EnsureWorld` 之前手工 `SetClock`（业务时钟）/ `Bind`（Nest 客户端、只读实体查找）/ `Start`，`Shutdown` 停止）。取舍：不恢复 D11 之前的每秒 `Sync_TickWorldTimers` 循环与 nopersist `TimerNextDue`——驱动是框架能力，demo 手写接入框架能力是允许的，也展示了不用生成器时的接法。
- **清单与装配**：demo 生成步骤不再调用 `add timer`，`roost.yaml` 没有 `timers.world`，bootstrap 不装 `wiring/entitytimer` Mod；game 服务少一个 Mod，生成的 `shutdown.total_timeout` 少 3s：缺省 Mod 集的 game-demo 由 120s（26 个 Mod）回到 117s（25 个，宽限期 122s）；`-mods configdata,mongo,nats,dataengine,nest` 由 117s 回到 114s（`deploy/dev/second-game.sh` 等待 119s）。D11 条目写的“114s 变为 117s”是后一种的数字。
- **存储**：节点类型由生成的 `WorldTimerNode` 回到手写的 `db.TimerNode`，bson 键与字段完全相同（`type` / `priority` / `param1` / `param2` / `payload` / `end_unix_milli` / `delay_millis`，`timers` / `timer_seed`），已存文档不变；未上线不做兼容，这里无需迁移。
- **测试**：World 的 10 个定时器用例全部保留（最早期限读驱动的公开 `TimerDriver.DueOf`；优先级用例经组件内的 host，组件不为测试多暴露 API）；新增 `TestTheWorldTimersRunOnTheBusinessClock`（game 服务包：业务时钟快一天时，到期的关窗节点经 `startWorldTimers` 接上的驱动投给 `handlerTickWorldTimers`，带业务时间）与 `TestTheWorldTimerDriverDeliversToTheTickHandler`（handler 包）。`shutdown_test.go` / `singleton_test.go`（夹具 `-mods configdata,mongo,nats,dataengine,nest`）的 game 服务 Mod 数与预算回到 24 / 114s。
- **升级**：已按 D11 版本生成的 game-demo 工程是生成时写出的业务文件，不改写；要换回手写版本就按新 demo 重新生成，或删掉 `roost.yaml` 的 `timers.world`、生成的 `timer_component_gen.go` / `world_timer_node_gen.go` / `tick_world_timer_gen*.go` 与 `timer_handlers.go`，换上新 demo 的三个文件与 `startWorldTimers` 接线。
- 文档：DESIGN-TODO D11（D11 剩余限制）、impl/12-codegen §2C、guide/10-time §4、CODEGEN_REFERENCE / NEST_RUNTIME、demo WALKTHROUGH“World 的职责”。

### Saga 原生步骤性能优化：逐跳打点、投影后唤醒 outbox、去冗余读、等回执移出 durable 回调（2026-10-18）

- **决定**：维护者 2026-10-18 批准“按推荐处理”——先逐跳打点，再做第一档两项，然后做第二档第 3 项；第二档第 4 项（同 durable 按实体并发）与第三、四档本轮不做。
- **逐跳打点**：新增 `internal/hoptrace`（只给性能夹具用：未安装 Recorder 时每个计时点一次原子读、不读时钟、不分配）。协调器、saga outbox、步骤消费者、DataEngine（WAL 追加、投影、checkpoint、outbox）、结果消费者各跳加计时点；夹具在建连接前安装时 Mongo 连接带命令监视器（按命令名计往返）。夹具 B 以 `ROOST_STEPS_PERF_HOPS=1` 输出每跳分位与每笔次数 / 耗时，`ROOST_STEPS_PERF_PAIRS=1` 是热点实体档。
- **DataEngine：投影暂存 effect 后唤醒 outbox**。`ProjectorOptions.OnEffectsStaged`（一个单元的 effect 已随投影事务暂存、未被 fence 跳过时同步调用）由 `Assembly.Start` 接到新增的 `OutboxWorker.Kick`（容量 1 的唤醒，多次合并、空闲循环先醒、不丢）；`dataengine.outbox.poll_interval` 轮询保留为兜底。投影 / checkpoint 顺序与持久语义不变。实测 outbox“暂存 → 发布”P50 71 → 13 ms。
- **saga：`MongoStore.Apply` 关闭操作只读一次 tombstone**（同一事务里原来读两次）。`Engine.Complete` 事务外的 `store.Get` 是乐观并发的唯一读，保留并补注释。
- **nats：`JetStreamMsg.DeferSettle`**（显式选项，不调用时行为不变）：handler 推迟结算后返回 nil，回调立即处理下一条；`settle(nil)` ack、`settle(err)` 与返回 err 同规则 nak / term，幂等；推迟后 handler 仍返回错误或 panic 时按错误立即结算；订阅 `Closed` 在推迟的结算全部完成后才关闭（Drain 等后台 ack，Stop 取消 handler ctx）。
- **saga：原生步骤消费者把“等回执可见 → 结算状态文档 → ack”移出 durable 的串行回调**。回调只做 Reserve + 步骤体，等待在后台，同时等待数受新增的 `StepConsumerConfig.ReceiptWaiters`（缺省 min(32, MaxAckPending)，不得超过 MaxAckPending）约束、满了回压。恰好一次、租约 / fence、截止过期分支、毒消息、Drain 语义不变；投影停顿不再挡住同 durable 后续命令。**行为变化**：同 durable 上同一实体的前后命令、前一条还没投影时，后一条撞实体屏障（`ErrFencedEntityPending`，交还租约、退避 nak 重投），不再在 durable 上排队。
- **性能**（同机四阶段交替）：持续档 Server P50 正向 440 / 399 → 278 / 314 ms、全补偿 597 / 610 → 352 / 424 ms；吞吐上限未到正向 10/s（四阶段在正向 10/s、全补偿 10/s 都崩溃），正向 7～8/s、全补偿 5/s 从有终态不对变为全部正确、延迟秒级；新的第一瓶颈是投影器逐条处理带回执 / effect 的记录（checkpoint 负载下 50～55 ms）。生成器骨架（`steps.go` 注释、`roost help saga`、`add saga` next 提示、effect 消费者注释）与 codegen 文档的容量数字按新实测更新。
- **测试（先红后绿）**：`TestProjectedEffectWakesTheOutboxWithoutWaitingForThePoll`、`TestOutboxKickWakesALoopCoalescesAndStopsCleanly`、`TestMongoApplyClosingAnOperationReadsItsTombstoneOnce`、`TestRealNatsNativeStepWaitsForItsReceiptOffTheDurableCallback`、`TestNativeStepReceiptWaitersAreBounded`、driver 推迟结算三项与 `TestRealJetStreamDeferredSettleKeepsTheDurableFlowingAndAcksAfterDrain`、`TestUninstalledTracePointsDoNotAllocate`；`TestRealStepsRunNativeStepsUnderTheRealNestScheduler` 改按“未被实体屏障挡回的执行”计次数。
- **升级**：不改存储格式与线格式；`StepConsumerConfig` / `JetStreamMsg` / `ProjectorOptions` 只增字段，自定义 `IJetStream` 实现不设 `DeferSettle` 时原生步骤消费者退回在回调里等。先停旧再起新即可。
- 文档：性能报告、guide / impl 06-saga、guide / impl 03-dataengine、guide / impl 14-foundation、performance/README、DESIGN-TODO D12 注记、codegen 文档。

### `roost add saga -native` 与 `roost add effect`（DESIGN-TODO D12 方向 B）；原生步骤容量按 A 文档化

- **决定**：维护者 2026-10-18 批准 D12 方向 B（生成器）开工；“原生步骤单进程容量”按推荐的 A 处理——接受现状、写进文档与生成骨架、量大按 sid 分片多进程，不做消费者并发或投影合批。
- **`roost add saga <name> -steps a,b,c -native a,b [-entity E] -component C`**：`-native` 保序解析，必须是 `-steps` 的子集、不能重复；原生步骤的锁目标与 `add handler` 同一套解析，跑步骤的服务要有 nest Mod；目标文件已存在、与已有 Nest handler 同名、`-entity` / `-component` 没配 `-native` 等错误都在写盘前拒绝，工程不变。生成（业务文件，只建一次）：`saga/<name>/steps.go`（`StepsGroup = "<service>-<name>"`、`StepDeps`、`State` + `EncodeState` / `DecodeState`、每步正向与补偿步骤体、按主题常量与 `-steps` 顺序登记的 `RegisterSteps(steps, deps)`、`StartSteps(ctx, registry, deps)`）与每个原生步骤两个 Nest handler `game/handler/<name>_<step>.go` / `_compensation.go`（参数 `saga.NativeStep`，事务内 `step.Complete`）；同步里的 generate 生成它们的 Sender。骨架默认拒绝（`… is not implemented`），写完业务前 saga 不报告成功。不给 `-native` 时全部登记为 Mongo 步骤。
- **去掉 `definition.go` 的 `Subscribe<Step>` / `Subscribe<Step>Compensation`**：有了 `Steps` 之后是第二套写法。**不兼容**：线上尚未部署，不做兼容；已有工程里旧生成的辅助函数是业务文件、不会被改写，继续能编译，新 add 的 saga 不再有。
- **`roost add effect <topic> -consumer <svc>`**：`game/effects/<topic>.go`（载荷、`Topic<Topic>`、`Emit<Topic>(key, event)`，在 Nest 事务内发出 effect 的正式写法）与 `internal/service/<svc>/<topic>_consumer.go`（`start<Topic>EffectConsumer`：`kitdataengine.SubscribeEffects`，解不开 `PoisonEffect`，durable `<svc>-<topic>`；骨架默认返回错误，重投不丢）。主题点分、`saga.*` 保留；消费服务要有 dataengine Mod；effect 文件已存在时只建新消费服务的消费者。
- **归属**：服务 Init / Shutdown 归业务、不改写；next 提示与 `roost help saga` / 新的 `roost help effect` 给出要加的两行。**doctor**（只读 WARN）：`saga-steps:<name>`（steps.go 有 `StartSteps` / `RegisterSteps`，却没有服务导入并调用，或调用了但所在包没有 `Steps.Drain(ctx)`）、`effect-consumer:<service>/<func>`（消费者没有被调用）；文本判据、注释不算调用。
- **容量**：`steps.go` 注释、next 提示、`roost help saga` 与 guide/06 写明单进程每个 durable 约 14～18 条/s、原生步骤 saga 正向约 10/s、全补偿约 5/s 开始饱和、超过后重试放大、量大按 sid 分片并加 `WithAdmit`，链接 改为已决定。
- **game-demo**：赠礼 saga 保留手写接线（按 sid 准入与转交），生成的 `saga/gift_item/steps.go` 由 demo 模板换成指向 `gift_saga.go` 的说明；升级邮件已是 `SubscribeEffects` 写法，未改。
- **测试**：修前（`5afd19fc`）红：`add saga -native` 报 `flag provided but not defined: -native`，`add effect` 报 `flag provided but not defined: -consumer`，`definition.go` 仍有 `Subscribe*`，`roost help effect` 报 unknown capability。新增 `codegen/internal/roost/add_saga_test.go`（生成物与登记顺序、错误输入不改工程、重复 add、服务无 nest、无 `-native` 的 Mongo 登记、doctor 两项、生成工程 build / vet / doctor）、`add_effect_test.go`（生成物、第二消费者、错误输入），真实依赖 `TestGeneratedSagaNativeStepsAndEffectConsumer`（新手工程 add saga -native + add effect → 填最小业务〔`testdata/saga_native`〕→ 真实 Mongo / NATS / DataEngine / Nest 上一笔正向、一笔补偿、一条 effect 消费恰好一次；挂在 `scripts/test-demo-generated.sh`）。
- **升级**：生成器行为变化，不改存储格式与协议。已有工程的 saga 不受影响；想用新骨架时对新 saga 运行 `roost add saga … -native`。
- 文档：DESIGN-TODO D12（B 实施结果、容量决定）（第六轮登记项 2、容量条目）、guide/06-saga §2.1 / §5、impl/12-codegen、codegen 的 BEGINNER_WORKBOOK / CODEGEN_REFERENCE / PROJECT_GENERATOR、`roost help saga` / `effect` / `add`。

### 实体定时器：回调里读得到自己刚写的节点

- 修复 13b9d9e0 引入的回归：Tick 回调里的 `NewTimer` / `ChangeTimer` 共享当前调度器，新建与改期的节点要到最外层 Tick 收尾才写回 DAO，而 `Host.Timer` / `Timers`（生成组件的 `<C>(id)` / `<C>s()`）仍读 DAO。同一回调里先建再查返回 false、改期后读到旧期限、`Timers()` 少了新节点，“没有就建一个”会在一次 Tick 内重复登记。
- `timer.Scheduler` 新增只读 `Lookup(id)` 与 `LiveNodes()`（全部活节点，含触发中与等收尾入堆的，按 `(End, Priority, ID)`）；`Host` 在 Tick 调用栈内用它们读，回调之外仍读 DAO。正在触发的节点在自己回调里可读（原定期限，显式改期后为新期限），与 `ChangeTimer` / `RemoveTimer` 能操作它一致。不回到“每次操作从 DAO 重建调度器”。
- 测试：`TestHostCallbackOperationsShareTheCurrentTick/callback_reads_its_own_writes`；修前红：`firing timer read as {ID:0 …} present=false`、`created timer read as {ID:0 …} present=false`、`rescheduled timer read as {ID:2 … End:…16:00:01…} present=true, want deadline …17:00:01`、`Timers() = [2], want [1 4 2]`。两张组合表 `TestOperationsOnEveryNodeStateDuringTick` 与 `TestHookOperationsOnEveryNodeStateItCanSee` 都在每次操作前后核对读视图与返回值（`checkLiveView`；变异：读视图隐去等收尾节点，两表分别 42 / 2 组变红，隐去触发中节点分别 12 / 8 组变红）。堆的比较仍在 `timerHeap.Less`，`LiveNodes` 经 `firesBefore` 复用，堆路径不变。game-demo 手写的 World `TimerComponent` 不经 `Timer` / `Timers`（`PendingActivityPhase` 直接读 DAO，只在回调之外的活动排期里调用），不受影响。文档：[guide/10-time §4](docs/framework/guide/10-time.md)、[impl/10-time §2 第 7 条与 §2A 第 1 条](docs/framework/impl/10-time.md#2a-按实体的持久定时器驱动)、重构方案 §9.2。

### 实体定时器：回调内的组件操作共享当前 Tick

- 修复 `framework/nest/entitytimer.Host` 在 Tick 回调内每次从中间 DAO 重建另一份 Scheduler 的问题：回调登记的下一阶段节点已写入 DAO，最外层 Tick 却按旧堆报告期限（并以更大的序号覆盖内层报告），驱动索引丢掉它；回调取消 / 改期同轮已到期的另一节点返回成功，该节点仍按旧期限执行；回调显式改期自己返回 false。SLG 建造完成接行军、抵达后取消超时等合法组合受影响。
- Host 只在 Tick 调用栈内复用这次的调度器（`Host.active`），回调内操作按 `timer.Scheduler` 的 Tick 内规则生效、不报告中间索引，最外层落定后统一报告一次；正常返回、panic 和事务回滚都不跨事务保留调度器。回调内的 `Timer` / `Timers` 读同一视图（见上一条）。
- 测试：`TestHostCallbackOperationsShareTheCurrentTick`（登记下一阶段、取消同轮另一阶段、显式改期自己、改期同轮另一阶段、panic 清理、回滚后重试）；修前红：`next-stage timer persisted=1 but driver due=0001-01-01 00:00:00 +0000 UTC present=false`、`canceled stage still fired 1 times`、`current stage was not found`、`rescheduled stage fired 1 times at its old deadline`。未观察到显著时间差异，分配不变；不推导生产容量。文档：guide/10-time §4、impl/10-time §2A。

### Nest 生成器：Sender 的局部名称避让业务参数

- 修复合法的 `handlerCancel(target, id int64)` 生成 `Sync_Cancel(ctx, id int64, id int64)` 而无法编译（`id redeclared in this block`），以及参数名 ctx / client / err / ret / ok / ids / groupIDs、包名（nest / context / time / 类型包别名）、预声明标识符（int64 / any / error / bool / nil / len）或 `handlerName…` 遮住生成代码引用的名字而编不过的问题。只在 Sender 的元数据副本里给冲突名加 `Arg` 后缀并继续避让已有同名参数；handler 元数据、参数顺序、类型与线协议不变。
- 测试：`codegen/internal/nest` 的 `TestSenderNamesDoNotCollideWithBusinessArguments` 对生成的 sender / syncsender 做 go/types 类型检查（单实体、多实体、多返回值、导入别名）。文档：`codegen/docs/NEST_RUNTIME.zh-CN.md`。
- 补两处遗漏（2026-10-18 审查）：① 加后缀的结果本身可能正好是本文件另一个 handler 的常量——`handlerTradeArg(target, handlerNameTrade string)` 的参数改成 `handlerNameTradeArg` 后遮住 TradeArg 自己的常量，修前类型检查原文 `cannot use handlerNameTradeArg (variable of type string) as nest.HandlerName value in argument to client.Dispatch`；后缀候选现在避让本文件全部生成的 `handlerName<X>`。② 预声明标识符只列了方法体固定用到的六个，`Sync_` 还按返回类型做类型断言，`handlerLabel(target, string, float64 int64, …) (string, float64, error)` 修前原文 `string (parameter) is not a type`、`float64 (parameter) is not a type`；现在避让全部预声明标识符（`go/types` 的 `Universe`）。回归仍在同一测试。

### 慢连接测试：按实际消费和关闭状态制造背压

- Lockstep `TestALiveBroadcastOverEmbeddedTCPNeverWaitsForAStalledConnection` 不再假定 600 帧（约 4.8 MiB）一定超过停读连接的内核缓冲 + 出站队列（Linux 的 TCP 缓冲自动调优下装得下，原失败文本 `closed sessions map[], want only the stalled one (its outbound queue overflowed)`），改为最多 8192 帧、每 32 帧确认健康客户端读到、停读连接实际关闭即停；等待在 Tick 计时之外。Gateway `TestAConnectionThatCannotTakeAPushIsClosedAndTheOthersKeepIt` 每次推送后确认健康连接已收到，避免读协程还没被调度时把健康连接也塞满。
- 保留慢连接被关闭、健康连接完整接收、Tick 不等待写出（最慢 Tick < 100ms）的原断言，不修改生产队列、超时或发送行为。
- 证据（macOS，`-race`）：修前在 `-cpu 1` 下两条各 20/20 失败（`live session has frames up to 89 of 600 (err <nil>)`；`a push the live connection took was reported as failed: … outbound queue full`），缺省 GOMAXPROCS 下 10/10 通过——失败取决于健康读协程能否及时被调度与内核缓冲大小；修后 `-count=20 -cpu 1,2,4` 两条各 60/60 通过。

### SLG 接入验收：公共 CLI 生成的业务消费者（scripts/test-slg-generated.sh）

- 新增 `scripts/test-slg-generated.sh`：用当前 CLI 从 `game` 模板生成隔离工程，`add dao` / `add timer` / `add entity` 后只改 DAO 定义与业务文件（[`scripts/testdata/slg/`](scripts/testdata/slg/)），跑 6 条 race 场景：建造 → 行军链、重放与取消退款、建造失败回滚、离线收益补算、两玩家抢同一地块、研究与建造队列并行；最后 `roost id check` 与 `roost generate --check`。资源与数值规则只在业务夹具里，框架与生成器不变。不连外部存储（提交器替身 + DAO 序列化），真实存储仍走 `test-demo-generated.sh` / `test-dataengine-generated.sh` / `test-remote-generated.sh`。
- 手册 [docs/framework/SLG-INTEGRATION.md](docs/framework/SLG-INTEGRATION.md)：SLG 路径到框架接口的对照与业务 / 框架边界。

### MMORPG 接入验收：公共 CLI 生成的业务消费者（scripts/test-mmorpg-generated.sh）

- 新增 `scripts/test-mmorpg-generated.sh`：与 SLG 脚本同一结构，从 `game` 模板生成隔离工程，`add dao Player` / `add entity Scene` / `add dao Scene` 后只改 DAO 定义与业务文件（[`scripts/testdata/mmorpg/`](scripts/testdata/mmorpg/)），跑 4 条 race 场景：两人组队重放、8 个并发同身份交易只转一次（同序号改金额拒绝）、交易拒绝后两玩家资产与序号一起回滚再重试、带版本的切图（失败无半次切图、重放不重复计人数、返回后拒绝旧请求）；4 条必须实际通过、无 skip，最后 `roost id check` 与 `roost generate --check`；成功删除临时工程。队伍、交易、场景容量规则只在业务夹具里，框架与生成器不变；没有发现框架缺陷。
- 手册 [docs/framework/MMORPG-INTEGRATION.md](docs/framework/MMORPG-INTEGRATION.md)：组队、交易、切图的接法，AOI / 重连 / 玩家归属的验证边界与后续验收顺序；范围与不证明的部分。
- 扩充到 13 条场景：脚本另 `add entity` / `add dao` Trade、Monster 与 `add timer --entity Player`，夹具增加两人队伍解散（旧队伍迟到请求被拒）、Trade 实体托管交易（双方确认、取消、到期、确认与取消竞争）、战斗冷却与输入重放、掉落 / 任务领奖幂等、副本完成判定、Buff 刷新 / 回滚 / 离线到期、死亡与延迟复活；DAO 库名改为本次唯一。`ROOST_MMORPG_REAL=1` 时追加 `TestMMORPGRealPersistenceAcrossProcesses`：两个独立进程共用文件 WAL 与真实 Mongo，正常停机后冷加载续完交易、重放领奖，再手动投递一次 Tick 核对 Buff 节点经 WAL / Mongo 往返后按期到期（不经驱动自动投递；登记在根包 `integration_coverage_test.go`）。
- 新增 `scripts/test-mmorpg-scenes.sh`：生成 game-demo 后放入多地图接法（一个 Manager、每张地图一个 Interest），在 demo 玩家 TCP 与框架 `frame.Receiver` 上验证切图后新场景全量、旧场景删除、准入失败 held 重试、旧 epoch 隔离、重连恢复与空间视图字段隐私。
- 新增 `scripts/test-mmorpg-cross-sid.sh`：对已启动的双 sid game-demo 跑真实账号错服拒绝、双向赠礼 Saga、已领邮件逐封重领不加物品、无效收件人补偿与背包守恒；不起停服务、不改 Player sid（Player 仍静态绑定 sid）。
- SLG / MMORPG 两篇手册补学习路线：状态归属与框架模块对照、生成工程的阅读顺序、可编译的 Sender 调用示例、常见误解；框架、生成器与 demo 不变，没有发现框架缺陷。


### Saga 原生步骤与 effect 消费者的胶水进框架（DESIGN-TODO D12 方向 A，第六轮登记项 2）

- **决定**：维护者 2026-10-18 选方向 A——把 Saga 原生步骤与 effect 消费者里与业务无关的组装收进框架，game-demo 作为验收；B（生成器）待 A 落地后再评估，本轮不做。
- **`framework/saga`**：`NativeStep`（只由框架构造，`Command()`、`Complete(success, reason)`：在调用方的 Nest 事务里绑定命令回执与 lease fence 并发出 completion；零值返回 `ErrNoNativeStep`）、`NativeStepBody`；`DataEngineStepInbox.StepHandler(body)` 把步骤体接到 `SubscribeDataEngineStep`；`DataEngineStepInbox.RunHandedOver(ctx, command, body)` 在没有 JetStream 投递的转交路径上自己取执行权（与消费者互斥；截止已过 / 被接替 / 他人持有 / 已有结果返回 nil；`ErrFencedEntityPending` 交还租约，与消费者同一规则；不等投影、不发布）。契约（幂等键 = `IdempotencyKey`、步骤体返回错误 = 结果未知、补偿同路径、业务拒绝也提交）写在 `native_step.go`。收件箱判定、三副本发布确认、outbox、lease 等持久与恢复语义不变。
- **`wiring/saga`**：`Steps`——`NewSteps(registry, group)`，`Native` / `Mongo(name, topic, …, WithAdmit(...))` 按名字登记，`Start` 按 saga Mod 与 DataEngine Mod 的声明组装发布器、Mongo 步骤收件箱（saga 库 `_<group>_step_inbox`）、原生收件箱（`dataengine.database`，租约 `NativeLeaseDuration` = 2 分钟）、每步一个 durable `<group>-<name>`，登记错误在 Start 一并返回；`Drain(ctx)` 发起幂等、在 ctx 内等真实排空、超时保留消费者，`Stop` 兜底；`RunHandedOver(ctx, name, command, accept)` 先核对步骤名与命令主题（扣款信封包着退款命令在认领前拒绝），再由 `accept` 复核归属。新指标 `saga.step.run_total{consumer,result}`、`saga.step.run_duration{consumer}`、`saga.step.admit_refused_total{consumer}`。没有新配置键；不是 App Mod（步骤体要用服务 Init 里才发布的能力）。
- **`wiring/dataengine`**：`SubscribeEffects(ctx, registry, EffectConsumer{Durable, Topic}, handler)` 与 `PoisonEffect(err)`：流、前缀、回执库取 DataEngine Mod 的声明，回执集合缺省 `_effect_inbox_<durable>`；至少一次投递、按 EffectID 至多一次生效，普通错误退避重投（250ms..30s，MaxDeliver 25000），毒消息（`PoisonEffect`、信封解不开、同一 EffectID 内容不同）直接 Term 并计 `dataengine.effect_consumer.handled_total{result="poison"}`，handler 以 AckWait 为截止，回执 TTL 不长于 `dataengine.effects.max_age` 时拒绝订阅。删除不再有调用方的 `kitdataengine.EffectStreamRetention`。
- **按 sid 准入与转交**仍是业务（分片拓扑），demo 保留；框架给 `WithAdmit` 与 `RunHandedOver` 两个扩展点。
- **game-demo**：赠礼 saga 改用 `kitsaga.Steps`：`gift_saga.go` 660 → 526 行，`startGiftSaga` 123 → 49 行（框架组装约 12 行，其余是业务依赖查询与转交接线）；`gift.NativeStep` 删除，`handlerGiftDebit` / `handlerGiftRefund` 的参数改为 `saga.NativeStep`；Shutdown 改为 `Drain(ctx)`（修前的停止函数只发起 Drain 就返回）。升级邮件改用 `SubscribeEffects`（107 → 87 行），载荷解不开时标记毒消息，不再 nak 到 MaxDeliver（修前 20 次）。活动阶段消费者本轮未改。
- **配置检查（顺带）**：saga 完成回执 TTL 与效果流保留期的比较（`checkEffectRetention`）从 saga Mod 的 Init 搬进 `CheckConfigAcrossMods`（`app.ModConfigCrossChecker`），启动前、`--check-config` 与 doctor 的 `config-check:<service>` 都报；不看本进程是否注册了 DataEngine。修前红：`TestConfigCheckRefusesAnEffectStreamThatOutlivesTheCompletionReceipts` 报 `config check passed although dataengine.effects.max_age (800h) outlives saga.completion_receipt_ttl (720h)`，`TestConfigCheckComparesEffectRetentionOnlyAgainstTheStreamResultsAreReadFrom` 报 `renamed shared stream with 800h retention: <nil>; want the cross-Mod check to refuse`；doctor `TestDoctorChecksCrossModConfigRulesThroughTheProcess` 报 `effect stream outliving the completion receipts: config-check:game = ok ...; want a FAIL naming both keys`。
- **测试**：`framework/saga/native_step_test.go`（重复投递只执行一次、业务拒绝提交失败 completion、结果未知不被重投再执行、`ErrFencedEntityPending` 交还租约、无执行权不能提交、转交与消费者互斥）、`wiring/saga/steps_test.go`、`wiring/dataengine/effects_test.go`；真实依赖 `TestRealStepsRunNativeAndMongoStepsThroughTheMods`（正式 Mongo / NATS / DataEngine / saga Mod，三副本流，completed 与 compensated 两笔 saga，每个操作业务写恰好一份）与 `TestRealSubscribeEffectsDeliversEachEffectOnce`。新 API 的红是“测试先于实现”（修前编译不过：`undefined: NativeStep` 等）与旧胶水对照：demo 修前的升级邮件胶水对毒消息返回普通错误（`handler poison = level-up mail: decode effect effect-bad: invalid character 'o' ..., want a permanent error`）。
- **升级**：线上尚未部署，不做兼容，先停旧再起新。demo 的收件箱集合改名：赠礼 Mongo 步骤收件箱 `_game_gift_step_inbox` → `_game-gift_step_inbox`，升级邮件回执 `_game_effect_inbox` → `_effect_inbox_game-level-up-mail`（旧集合可删；新集合里没有旧回执，旧 durable 未 ack 的 effect 会再处理一次，mail 按 RequestID 去重不重复发信）；转交信封的退款阶段名 `refund` → `debit-undo`（与步骤名一致）。业务代码里的 `gift.NativeStep` 换成 `saga.NativeStep`。
- 文档：DESIGN-TODO D12第六轮登记项 2、guide/06-saga §2 / §2.1、impl/06-saga、guide/03-dataengine §3、guide / impl 13-wiring、wiring/README、OBSERVABILITY。

### D12 方向 A 的验证：两处修复、真实 Nest 与跨进程演练、性能对照（2026-10-18）

- **修复：转交的原生步骤与消费者互相 `ErrIdentityConflict`，消息 nak 到 MaxDeliver**。两个 game 进程的跨 sid 赠礼演练里，命令经 demo 的 bus（MessagePack）转交回来，时间字段是同一时刻、换成本地时区；命令身份摘要是 `sha256(json.Marshal(command))`，协调器写的是 UTC，JSON 文本不同。转交方先认领时，持有原消息的消费者读不到自己的回执，过截止后仍冲突，nak 到 MaxDeliver（缺省 25000，约 8.7 天），占住共享 durable 的 MaxAckPending：第一轮结束 5 分钟后 `game-gift-debit` 11 条、`debit-undo` 2 条仍在重投。业务值正确（重复执行被挡住），坏在投递收不了尾；只在主机时区不是 UTC 时出现。现在 `commandDigest` 摘要前把 `DeadlineAt` / `CreatedAt` 换成 UTC，`BindCommand` 写回执改用同一摘要（原先自己 `json.Marshal` 一份）。协调器产生的命令本来就是 UTC，已有摘要不变。修前红：`TestRunHandedOverSharesTheClaimWithTheConsumer/a_handoff_whose_times_came_back_in_another_zone` 报 `the consumer's delivery after a handoff that crossed the bus: saga: idempotency identity conflict`；修后演练三个阶段结束时四个步骤 durable 的 ack_pending 全为 0。
- **修复：建立 / 更新 JetStream 持久消费者失败时报错点名流与 durable，不可变字段冲突给处置命令**。nats-server 2.14.5 实测：`Subscribe`（`CreateOrUpdateConsumer`）对已存在 durable 原地更新 MaxDeliver、MaxAckPending、AckWait、FilterSubject，投递进度保留（D12 改的 `game-level-up-mail` 参数升级即生效，不会静默沿用旧值）；DeliverPolicy 等不可变字段不同则服务器拒绝（10012 `deliver policy can not be updated`），原报错不说是哪个流、哪个 durable。现在报 `nats jetstream: consumer "<durable>" on stream "<流>" already exists with a setting that cannot be changed in place; stop every process that uses it, delete it (nats consumer rm <流> <durable>) and start again — ... the old delivery position is lost`。修前红：`TestRealJetStreamSubscribeUpdatesAnExistingDurableInPlace` 报 `immutable conflict error "nats: API error: code=500 err_code=10012 description=deliver policy can not be updated" does not name "D12V_CONSUMER_…"`。
- **验证（无行为变化）**：`TestRealStepsRunNativeStepsUnderTheRealNestScheduler`——正式 Mongo / NATS / DataEngine / Nest / saga Mod 下原生步骤的正向、业务拒绝补偿、执行中与完成后的重复投递、结果未知、调用前失败、实体屏障交还租约、投影停到截止后跳过与驱逐，余额恰好一次；生成 game-demo 两个 game 进程的跨 sid 赠礼（转交、SIGTERM 时 `Drain` 约 2.1s、kill -9 重启）恰好一次。记录见 DESIGN-TODO D12“验证结果”。
- **性能**：`TestRealNativeStepsPerformance`（原生步骤经真实 Nest + DataEngine；glue 变体是 D12 之前的手写组装）与 framework/saga 旧路径对照，`79d15114` 对 `63b63fa8` 同机交替：旧路径代码相同、两版本都通过；原生步骤手写与 `Steps` 同档位无可测差异；**原生步骤单进程正向 10/s、全补偿 5/s 起饱和**（不是 D12 引入），登记待维护者决定。报告 。
- **B（生成器）评估**：A 的 API 不需要改形状；建议等原生步骤容量的决定后再做（DESIGN-TODO D12“B 评估”）。
- **升级**：线上尚未部署；两处修复不改存储格式，先停旧再起新即可。

### 新用户试用第六轮登记项（2026-10-18）

- **文档：托管框架服务、火球示例、业务指标（登记项 6）**。生成工程 `docs/ROOST_YAML.zh-CN.md` 的托管服务清单从“account、mail、match、chat 之一 / 这四个”改为生成器实际支持的九个（与 `framework_services.go` 一致，并注明 match、activity 另补 etcd）；新增 `roost help services`（别名 `uses`、`framework-services`），写清 `services.<name>.framework` / `uses`、已有工程接入一个服务（例如排行）的 roost.yaml 写法、`project sync` 与生成的 `framework_clients_gen.go` 访问器（已在新手工程上按这份写法实走：sync 生成 rank 服务，build 与 doctor 全部 OK）；GETTING-STARTED 写明技能火球在独立模块 `gameplay/skill/examples`，要先进入该目录再 `go run ./fireball`（仓库根运行报 `main module ... does not contain package`）；guide/11 §3 与 OBSERVABILITY 命名规范补业务代码加计数器 / 时延 / gauge 的写法（包级 `metrics.*` 就是 App 的注册表，ops `/metrics` 导出）。修前红：`TestHelpExplainsHostedFrameworkServices` 报 `roost help services: unknown help capability "services"`。BEGINNER_WORKBOOK §5 补 Saga / 技能 / 托管服务 / Remote 托管实体四块的入口。

- **技能目录在生成工程里有测试与 doctor 检查（登记项 5）**。`roost add skill` 只生成 JSON 与 `catalog.go`（`CompileAll`），工程里没有任何地方调用它，把 `"flow": "finish"` 改成不存在的流程后 `go build`、`go test ./game/skills/`（无测试文件）、doctor 全部通过。现在首次生成 `catalog.go` 时一并生成 `catalog_test.go`（已有目录缺测试时下一次 `add skill` 补上；两者归业务、只建一次），`TestSkillCatalogCompiles` 用框架正式加载路径 `CompileAll(skill.DefaultCompileEnvironment())`（`skill.Parse` / `skill.Compile`）编译全部定义；doctor 新增 `skills:catalog`：有目录时运行 `go test ./game/skills/`，坏定义 FAIL 并带编译器原话（例如 `unsupported flow "explode_everything"`），缺测试文件 WARN。服务 Init 归业务，不改写；`roost help skill` 与 add 的 next 提示写明在 Init 调一次 `CompileAll`。修前红：`TestAddSkillGeneratesACatalogTest` 报 `created paths = [game/skills/fireball.json game/skills/catalog.go], want game/skills/catalog_test.go`。文档：`roost help skill`、生成工程 `docs/SKILL.zh-CN.md`、CODEGEN_REFERENCE（add 表）、PROJECT_GENERATOR §13。

- **Remote 托管实体缺 Remote 运行时：generate / doctor 拒绝并给出命令，运行时报错点名修法（登记项 4）**。实体改成 `remote=managed` 而服务没有 `remote_entity` Mod 时，`roost generate`、`go build`、doctor 全部通过，运行时写入返回 `remote entity: write capability disabled`，不说缺什么。现在：`roost generate`（跑生成器之前）与 doctor 新的 `remote-runtime` 项在带 Nest 的服务全都没有 `remote_entity` 时拒绝，报 `entity Guild is remote=managed, but no service running Nest has the remote_entity Mod (game) ... run: roost add mod remote_entity -service game`；只有部分服务缺时 WARN（实体由哪个服务写静态上看不出）。运行时 Nest 派发与 DataEngine 删除在没有 Remote 运行时的进程里返回新的 `entity.ErrNoRemoteRuntime`（包裹 `ErrRemoteWriteCapabilityDisabled`，`errors.Is` 不变），文本点名 remote_entity Mod 与命令。同场景的两处：`add entity` 骨架注释写明 Remote 托管要一起改的三处（类别、`remote=managed`、嵌入 `*entity.RemoteEntityBase`）与要加的 Mod；生成器漏换嵌入时的报错点名 `in type Guild replace *entity.EntityBase with *entity.RemoteEntityBase`；还没有 DAO 的 Remote 实体生成的 wire 多 import 了 `framework/dataengine`、编译失败（`"github.com/tjbdwanghaibo/roost-core/framework/dataengine" imported and not used`），改为只在有 DAO 时 import。修前红：`TestGenerateRefusesRemoteManagedEntityWithoutRemoteRuntime` 报 `generate with a remote=managed entity and no remote_entity Mod = <nil>`；`TestRemoteManagedDispatchWithoutRemoteRuntimeNamesTheFix` 报 `error "remote entity: write capability disabled" does not mention "no Remote runtime"`（及 `"remote_entity"`）；`TestRemoteDeleteAdmissionRequiresRemoteWriteCapability` 报 `error "remote entity: write capability disabled" does not name the missing remote_entity Mod`；`TestRemoteManagedEntityWithoutDaosGeneratesCompilableWire` 报 `generated wire imports github.com/tjbdwanghaibo/roost-core/framework/dataengine but never uses it`；`TestGenerateRefusesManagedRemoteWithoutRemoteBase` 报 `refusal "entity Player: remote=managed requires embedding *entity.RemoteEntityBase" does not say which embedding to replace`。文档：guide/05-remote-mirror §1、CODEGEN_REFERENCE（add 段）、PROJECT_GENERATOR §13。

- **Saga 效果流只配一处：`saga.start_effect_*` 不写时取 `dataengine.effects`，不一致在配置检查时拒绝（登记项 3）**。Nest 发起的 start 与原生步骤结果都由 DataEngine 发布到 `dataengine.effects` 那条流，saga 却另有 `start_effect_stream` / `start_effect_prefix` 两个各写各的键（生成配置里写两遍），改了一边启动才报 `saga: subscribe Nest starts: nats: API error: code=404 err_code=10059 description=stream not found`，`--check-config` 与 doctor 都通过。现在：两个 saga 键去掉缺省值与生成示例，不写时取 `dataengine.effects.stream` / `subject_prefix`（`kitdataengine.LoadEffectsConfig`），结果效果流仍跟随 start；新增 `app.ModConfigCrossChecker`（App 在全部声明检查通过之后调用，启动前、`--check-config`、`CheckServiceConfig` 同一处），saga 实现它：同进程注册了 DataEngine 且显式写了不同值时报 `saga.start_effect_stream (...) differs from dataengine.effects.stream (...) ... delete saga.start_effect_stream so it follows dataengine.effects.stream, or set both to the same value`；只跑协调器、没有 DataEngine 的进程仍可显式指向别的流。doctor 新增 `config-check:<service>`：用已编译的进程对每个服务的开发配置跑 `--check-config`，跨键 / 跨 Mod 规则（以前只在进程里）也在 doctor 里报。修前红：`TestSagaFollowsTheDataEngineEffectStreamByDefault` 报 `saga start stream = "ROOST_EFFECTS", want dataengine.effects value "OTHER_EFFECTS"`（前缀、结果流同样）；`TestConfigCheckRefusesSagaEffectKeysThatDisagreeWithDataEngine` 报 `stream: config check passed although saga and dataengine.effects name different effect streams`（prefix 同）。**升级**：线上尚未部署；已有工程配置里两处写成相同值的照常通过，可删掉 saga 的两个键；写成不同值的现在拒绝启动并点名改法。文档：guide/06-saga §2、guide/07-config §2、PROJECT_GENERATOR §5 / §13。

- **生成器：`roost add saga -steps` 保留书写顺序，重复步骤名报错（登记项 1）**。`-steps` 原先与 `-mods` 共用 `splitList`（去重并按字母排序），`-steps debit,credit` 生成 `{credit, debit}`；Saga 按 `Definition.Steps` 下标推进、倒序补偿，顺序被改就是业务语义被改。现在步骤用保序解析（`splitOrderedList`），蛇形化后同名的步骤报 `duplicate saga step "<name>"`，不再静默合并。同类问题：`project new -services world,game -template game` 也先排序再取“第一个服务”，模板接到了 `game` 而不是写在第一位的 `world`，一并改为保序。修前红：`TestAddSagaKeepsDeclaredStepOrder` 报 `saga gift_gold Definition step order = [credit debit], want [debit credit]`；`TestAddSagaRejectsDuplicateSteps` 报 `duplicate -steps accepted or unclear error: <nil>`；`TestProjectNewTemplateWiresFirstDeclaredService` 报 `template wired uses world=[] game=[account activity chat global mail match platform rank session], want the first declared service (world)`。已生成的 Saga 定义是业务文件，不改写：用旧版本生成过多步 Saga 的工程请核对 `saga/<name>/definition.go` 的步骤顺序。文档：`roost help saga`、CODEGEN_REFERENCE（add 段）。

### configdata：框架自带重载 / 回滚 / 状态运维命令，重载结果说明哪些表变了（新用户试用第五轮登记项 2、3）

- **问题**：配置表重载没有框架入口，只有 game-demo 在 gm.go 手写 `gm.config.reload`；重载结果只有版本号，只改 CSV 忘了 `roost generate` 时报 ok 并递增版本，数据没变。
- **运维命令**：新增 `configdata.RegisterAdminCommands(reg, store)`，注册 `configdata.reload {reason?, dry_run?}`、`configdata.rollback {reason?}`、`configdata.status {}`；`wiring/configdata` 的 Mod 在 Provide 时自动挂到 App 的 admin 注册表（与 nats 挂 `bus.dlq.*` 一样，经 ops `/admin/execute`），所有带 configdata Mod 的工程都自带。game-demo 删除 `gm.config.reload`。修前回归：`admin registry lists [], want configdata.reload registered by the configdata Mod`。
- **变化摘要**：Snapshot 在 finalize 时按成员记下与 Hash 同源的内容摘要与表行数；新增 `configdata.Compare`、`Changes` / `MemberChange`、`Store.ReloadWithChanges` / `RollbackWithChanges`、`ReloadResult` 与 `ReloadOutcome.Changes`。reload 回答 `version`、`previous`、`hash`、`changed`、`changes`（新增 / 删除 / 变化的表及 `rows_before` / `rows_after`）；内容完全没变时 `changed=false`、message 写明 no table changed 并提示 CSV 要先 `roost generate`，日志为 Warn。
- **行为选择（维护者 2026-10-18 决定 B）**：内容没变的重载仍发布并递增版本号（监听者依赖每次重载都执行，例如开关表用重载恢复 `gm.flag.set` 的进程内改动；版本号不是内容版本，内容是否变化看 `changed` / `hash`），只是明确标出；指标 `configdata.reload.total` 新增 `result="unchanged"`，原 `ok` 只计内容有变化（或首次加载）的成功。看板若用 `result="ok"` 统计成功次数，需要把 `unchanged` 一起算。
- **测试**：`framework/configdata` 的 `TestReloadReportsWhichTablesChanged`、`TestAdminCommandsReloadReportChangesAndStatus`，`wiring/configdata` 的 `TestConfigDataModServesReloadCommandsOnTheAdminRegistry`；真实进程经 ops `/admin/execute` 实测第五轮。
- 文档：guide/07-config §5（运维重载）、impl/07-config、OBSERVABILITY、CFGGEN_META、PROJECT_GENERATOR、game-demo WALKTHROUGH 与 observability README。

### 根包门禁：文档里的提交号必须在 HEAD 历史里（新用户试用第五轮登记项 1）

- **问题**：分支经 rebase / cherry-pick 合入后，文档里“已修复（提交号）”仍指向 rebase 前的旧提交（main 上不存在）。
- **门禁**：`TestDocumentedCommitsAreReachableFromHEAD` 扫描跟踪的 `*.md`，反引号括起来、含数字与 a～f 的 7～40 位十六进制串必须是 HEAD 的祖先；自检要求扫描 `cac62833` 时报出当时里的旧提交号。浅克隆跳过。豁免清单为空，条目须写明分支与理由。
- **修正**：修前现状 10 个解析不了，均按补丁内容改成 main 上改动相同的提交（第四轮两项、CHANGELOG 定时器与 gapmap 两处、timer 重构记录三处、PERF-ROUND-20261015 两处、EXTERNAL-VERIFICATION 两处）。

### game-demo 副本排行：通关数快照随奖励一起准入，超过去重环后的重放不再重复计分

- **缺陷**：清关榜用 rank `UpdateAdd` + `clear:<runID>`，而 rank 只记每个玩家最近 8 个请求 ID；端点在奖励重放时也提交（为补崩溃漏掉的一分）。一局在领奖窗口内被后来 8 局挤出去重环后重放，再加一分。修前真实 Redis 回归：`ten clears then replaying the first gives 11 leaderboard points; want 10 (reward claims remain 10)`。
- **修复**：领奖事务在同一笔事务里给新持久字段 `PlayerDao.DungeonClears[赛季]` 加一（只在付款时），首次领取与重放都返回 `ClaimResult.Clears`；端点改用 `UpdateMax`、不带 requestID 提交通关数快照。排行与奖励同一个准入（执行时间判窗口），不新增第三本有期限的账本；重复、并发、乱序快照与排行失败后的补报都只计一次。`handlerClaimDungeon` 多一个 `season` 参数，`ranking.ClearRequestID` / `ClearScore` 换成 `ClearsScore(playerID, clears)`。
- **测试**：模板 `TestDungeonClearsBoardCountsEachRunOnceRealRedis`（挂入 `scripts/test-demo-generated.sh`）与 `TestTheClearCountMovesOnlyWhenARunIsPaid`；审查附的探针脚本 `scripts/review-dungeon-ranking.sh` 已由它们取代并删除。
- **升级**：线上尚未部署。旧 demo 的 `clears` 榜是累加值，升级时清空该榜；玩家通关数从 0 开始。
- **通关数按赛季计（维护者 2026-10-18 决定）**：与榜的 Season 身份一致，换季不带旧数；不做终身累计。
- **同类**：活动贡献跨窗口重放会再计一次，已按维护者决定修复，见下一节。

### game-demo 活动贡献：只在奖励首次付款时贡献，跨窗口重放不再重复计分（维护者 2026-10-18 决定方案 A）

- **缺陷**：`FinishDungeon` 在领取与重放时都调用 `ActivityRunner.Contribute`；Contribute 按调用时刻的业务时钟选窗口（300 秒一个），协调器按（窗口, 玩家, `clear:<runID>`）去重。同一局在 4 小时领奖窗口内跨过窗口边界后重放，落进新窗口、键不同，再加一分（一局最多 48 个窗口，影响按名次发的活动邮件）。修前模板回归原文：`first window race-1792292100 score=1; replay of the same run in window race-1792292400 score=1 activity="race-1792292400"; want 0 and no window (a replay contributes nothing)`。
- **修复**：端点只在 `ClaimResult.Claimed`（权威领奖事务里真正付款）时贡献，与通关数快照同一个事实驱动；重放不贡献，响应不带 `ActivityID`。排行仍在重放时提交（它是单调快照，重交无害）。
- **代价（已决定接受）**：付款之后、贡献之前崩溃或协调器调用失败，这一分永久丢失，重放不补；端点打 Warn 日志写明不会重试。活动本来是尽力而为，补报若落到后来的窗口也记错了窗口。
- **测试**：模板 `game/controllers/player/finish_dungeon_test.go` 新增 `TestAReplayContributesNothingToTheActivity`（无外部依赖，正式端点 + 生成 Sender + Nest + 正式 `svcactivity.Service`、内存版本存储与可拨时钟）：边界前一秒首次付款记 1 分、跨边界重放新窗口为 0、新窗口新一局照常记 1 分、付款时贡献失败后重放不补。
- **同类排查**：demo 里事务外的累计写入逐一核对——排行（`UpdateMax` 通关数快照）、活动结算榜（`ZADD GT` 协调器累计快照）是单调快照；World 经验、通关数在领奖事务内只随付款变化；邮件领取、购买发货、送礼、升级邮件、活动结算邮件都有账本或请求 ID。World 的 `PlayersEntered` 按每次成功的 EnterGame 计（含客户端丢回复后的重试），语义是登录次数，不随付款，不改。
- 文档：、game-demo WALKTHROUGH 排行榜一节、ActivityRunner.Contribute 与端点注释、loadtest 场景注释。

### game-demo 活动结算榜：乱序回复不回退累计分

- 两次合法贡献的协调器回复乱序时，旧回复的 `Score=1` 会在新回复的 `Score=2` 之后经无条件 ZADD 把结算榜覆盖成 1；协调器仍为 2。真实 Redis + 正式协调器（内存版本存储）的回归修前失败：`coordinator score is 2 but settlement board fell from 2 to 1 after the delayed score-1 reply`。
- demo 的 Contribute 只增加正积分，现用 Redis 原子 `ZADD GT` 写累计快照，较旧或重复快照不降分，首次贡献仍插入（`ZADD GT` 需要 Redis 6.2 及以上）。不改变 activity 框架接口、存储格式或业务奖励规则；网络写失败仍是日志告警的尽力索引，未增加对账保证。回归挂入 `scripts/test-demo-generated.sh`，用唯一前缀、结束清理。

### 按实体的持久定时器：`roost add timer --entity <Entity>`（DESIGN-TODO D11，维护者 2026-10-17 决定方案 B，新用户试用第四轮登记项 3）

- **问题**：到点要做的事（Buff 到期、建造完成、行军到达）没有可复用的接入：`Delay_` 不持久，唯一的现成实现是 game-demo World 手写的 `TimerComponent` 加服务里每秒一次的 `Sync_TickWorldTimers`；按玩家做要整套复制，并自己解决上万在线玩家怎么驱动，新手多半退回“存到期时刻、读时判断”，到点服务器什么也不做。
- **生成器**：`roost add timer --entity Player [--component Timer] [--service game] [--id N]`（Makefile `make new-timer ENTITY=Player`）。`roost.yaml` 新增 `timers.<entity>`（component、id、service、dao）。add 时在实体 DAO 定义加 `Timers map[int64]*<Entity>TimerNode` 与 `TimerSeed` 两个持久字段、实体加组件字段（之后归业务）；`project sync` 重写 `<component>_component_gen.go`（组件：`NewTimer` / `NewTimerWithPriority` / `NewTimerAt` / `ChangeTimer` / `RemoveTimer` / `Timer` / `Timers` / `Tick`，驱动变量 `TimerDriver`）、`db/def/<entity>_<component>_node_gen.go`、`game/handler/tick_<entity>_<component>_gen.go`（Tick handler 与名字对齐测试）与 bootstrap 里的 `kitentitytimer.NewMod`；业务回调 `game/entities/<entity>/<component>_handlers.go` 只在缺失时创建。Remote 托管（`remote=managed`）与 `noPersist` 实体、没有 DAO、组件重名、重复 add 在改文件前拒绝。`roost add handler --component <定时器组件>` 认生成的组件文件。
- **驱动（core）**：新包 `framework/nest/entitytimer`（`Driver`、`Host`、`Fire`、`Store`、`Handlers`）与 `wiring/entitytimer`（Mod，依赖 Nest，绑定 Nest 客户端、只读实体查找与 `app.BusinessClock`）。按“已加载实例的最早期限”维护进程内小堆，事务提交后（`nest.AfterCommit`）更新、回滚不改，报告带序号丢弃晚到的旧报告，实例卸载 / 删档 / 撤销新建时离开索引；只有最早期限到了才经 `nest.Client.Dispatch` 给那一个实体投递一次 Tick，不按在线人数轮询；投递前核对实例，不唤醒不在内存的实体；投递后无报告 10s 重投。新指标 `entitytimer.delivered_total` / `redelivered_total` / `deliver_failed_total` / `dropped_total` / `pending`（标签 `driver`）。
- **离线语义（维护者原话：框架不做追帧；离线期间到期的定时器在实体 load 起来后只触发一次，追帧由业务在回调里根据传入的参数自己处理）**：回调参数 `entitytimer.Fire` 带 `Deadline`（原定期限）、`Now`（实际触发时刻）、`LoadedAt`、`Overdue`（加载后补触发）与 `Interval`；返回正值为下次间隔（从 `Now` 起算），与 `timer.Scheduler` 一致。框架不计算错过次数、不循环补触发。离线实体到期不准点，只在下次加载时处理。
- **game-demo**（已撤回，见上文“game-demo World 定时器恢复手写”）：本条原把 World 的定时器改用同一生成器（`timers.world`）。现在的净变化：World 仍是手写组件，但改为直接调用 core 的 entitytimer 驱动，`ActivityRunner` 每秒 `Sync_TickWorldTimers` 的循环与 `WorldDao.TimerNextDue`（nopersist）删除；节点类型仍是手写 `TimerNode`；game 服务不因定时器多 Mod（不装 `wiring/entitytimer`）。
- **测试**：`framework/nest/entitytimer`（驱动 / 宿主 / 真实 Nest 引擎，`-race`）、`wiring/entitytimer`、`codegen/internal/roost/add_timer_test.go`（含生成工程端到端 `TestEntityTimerGeneratedProjectEndToEnd`）。修前：`roost add timer --entity Player` 报 `invalid timer name ""`。
- **升级**：线上尚未部署。已有工程给已存数据的实体加定时器时，新字段在旧文档里缺省为空，不需要迁移；game-demo 工程是生成时写出的业务文件，不改写——要换到新的手写版本就按新 demo 重新生成。
- 文档：[guide/10-time §4](docs/framework/guide/10-time.md#4-按实体的持久定时器)、[impl/10-time §2A](docs/framework/impl/10-time.md#2a-按实体的持久定时器驱动)、[impl/12-codegen §2C](docs/framework/impl/12-codegen.md#2c-roost-add-timer)、CODEGEN_REFERENCE / PROJECT_GENERATOR / BEGINNER_WORKBOOK / NEST_RUNTIME、OBSERVABILITY（剩余限制）。

### Timer：持久化钩子里重入 Tick 或操作出堆中的节点时，钩子视图与 ID 种子保持正确

- **缺陷**（`300d728a` 起，即 Scheduler 重构后）：最外层收尾先把等待节点全部入堆再依次 upsert。前一个 upsert 的钩子重入 Tick 时，排在后面、还没收到 upsert 的节点可能到期：Tick 内新建的一次性节点只收到删除，按 upsert 推进 ID 种子的宿主漏存它的 ID，重建后复用；触发中显式改期自己的节点收到一次钩子不持有的删除。另外，在到期出堆的删除通知里取消（`RemoveTimer` 返回 true）或改期该节点，回调仍会执行一次。生成工程的 World 钩子只写 DAO、不调用调度器，不受影响；钩子里调用调度器的宿主受影响。
- **修复**：取消与到期出堆共用同一规则——从未通知过的 ID 先补一次 upsert，钩子持有的才发删除；出堆通知里被取消或改期的节点本次不执行回调。公开接口与存储格式不变。最初由 `09846b5f` 报告并只修了第一种情况，本轮复核扩展为统一规则。
- **测试**：新增组合表 `TestHookOperationsOnEveryNodeStateItCanSee`（持久化钩子这一调用位置 × 钩子可见的过渡状态 × 改期 / 取消 / 重入 Tick / 不操作，28 组），修前 10 组红；原有 82 组组合表加上“每个分配过的 ID 都经过 upsert”检查。修前原文与基准，分析见重构方案 §9。

### 生成器：`roost add endpoint` 从服务器业务钟填业务时间参数（新用户试用第四轮登记项 2）

- **问题**：endpoint 骨架只能从请求字段取 handler 参数；handler 需要业务时间（`handlerUseDoubleCard(target, nowUnixMilli int64)`）时报 `protocol UseDoubleCardRequest has no field matching Nest parameter "nowUnixMilli"`，最省事的改法是往请求里加时间字段，于是客户端决定业务时间（可延长限时效果、提前领冷却奖励）。
- **修法（约定名，最小改动）**：handler 参数名 `nowUnix` / `nowUnixMilli`（必须 `int64`）不对应请求字段，骨架先取 `businessNow := app.BusinessClock(controller.Registry()).Now()`（真实时间 + `time.logic_offset`，与 game-demo `BusinessNow()` 同一来源）再传 `businessNow.Unix()` / `.UnixMilli()`；请求里有同名字段也不读；类型不是 `int64` 时 add 报错。其他请求里没有的参数照旧拒绝，报错改为写明“只有客户端决定的值才加进请求，服务器决定的值不放进请求；业务时间用 nowUnix / nowUnixMilli”。已有、没有 `Registry()` 的 controller 遇到业务时间参数时 add 报错并说明要补的方法（controller 归业务，不改写）。
- 修前红：`TestEndpointFillsBusinessTimeFromTheServer` 报 `add endpoint with a business-time parameter: protocol UseDoubleCardRequest has no field matching Nest parameter "nowUnixMilli"`。修后骨架含 `businessNow.UnixMilli()`、不含 `request.NowUnixMilli`，非时间参数的报错含 nowUnix / business clock / not from the request。
- 文档：CODEGEN_REFERENCE（endpoint 段）、BEGINNER_WORKBOOK §6、`roost help add endpoint`、生成工程的排错手册与首条业务文档。已生成的 endpoint 是业务文件，不改写。

### 生成器：共享资源的名字按工程名派生（新用户试用第四轮登记项 1）

- **问题**：生成配置里 `nats.prefix: roost`、`dataengine.database: game`、`dataengine.effects.subject_prefix: roost.effect` / `stream: ROOST_EFFECTS`，以及 `syncbus.prefix`、saga 的库 / 主题 / 流、`remote_entity.mongo.database`、`etcd.service_prefix` 是所有工程共用的固定值（DAO 库名已按 D9 用工程名）；两个工程共用开发用 Mongo / NATS 时，上一个工程没人 ack 的 outbox 让新工程 30 分钟后 `hard backlog limit exceeded` fail-stop，共用前缀时 RPC 被抢答。
- **修法**：这些键在各 Wiring Mod 配置声明里的 `example` 改为工程名占位符（`{project}`、`{PROJECT}`、`{project_db}`），生成器写配置时按工程名展开（`codegen/internal/roost/catalog.go` 的 `projectNameVars`），新建与之后 `add mod` / `add saga` / `add access` 追加的段同一规则。工程 planet 得到 `nats.prefix: planet`、`syncbus.prefix: planet.sync`、`dataengine.database: planet`（与 DAO 骨架 `db=` 同一规则）、`planet.effect` / `PLANET_EFFECTS`、`saga.database: planet_saga`、`planet.saga` / `PLANET_SAGA`、`remote_entity.mongo.database: planet_remote`、`etcd.service_prefix: /planet/services/`；saga 读的 effects 流与 Data Engine 写的一致。Mod 的运行期缺省值（不写键时）不变。game-demo 的 `cmd/loadtest -nats-prefix` 缺省改为工程名，demo README 的隔离环境步骤不再改前缀。
- 修前红：`TestGeneratedSharedResourceNamesFollowTheProject` 报 `alpha configs/service/config.game.yaml: nats.prefix = "roost", want "alpha"`、`dataengine.database = "game", want "alpha"`、`dataengine.effects.stream = "ROOST_EFFECTS", want "ALPHA_EFFECTS"` 等 12 个键 × 2 份配置 × 两种建法（新建带齐 / 后加 Mod）。
- **升级**：已有工程的配置归业务、不改写；旧工程仍是 `roost` / `game` / `ROOST_*`。之后再 `add mod` 追加的段会写按工程名的新值，与已有段不一致——同一工程的所有服务必须一致，要么把新段改回旧值，要么（线上尚未部署）把所有服务改成新值并清空旧库、删旧流（`ROOST_EFFECTS`、`ROOST_SAGA`、`ROOST_SYNC` 等）后重启。

### game-demo 经验发放：写前校验范围、有界计算

- **修复**：大额正数经验把 Player 剩余经验、World 累计或 int32 等级写成负数（修前在当前 main 生成的 game-demo 上：exp=1 再加 `MaxInt64` 返回成功、`player exp=-9223372036854775808 world exp=-9223372036854775808`；等级 `MaxInt32` 再升一级成功、`level=-2147483648`）；新玩家一次 `MaxInt64` 经验卡在逐级循环里（`profile_component.go:99`，Sender 5 秒超时、引擎关不掉）。
- **修法**：所有发经验的入口（`AddExp` 端点、GM `gm.player.add_exp`、副本结算 `FinishDungeon` → `ClaimDungeon`）都经 `handlerAddExp` / `handlerClaimDungeon`，两者在第一次 DAO 写入前调用只读校验 `checkExpGrant`（`ProfileComponent.CheckAddExp` + `StatsComponent.CheckRecordExp`）；超限沿用 `exp_amount`（100004），日志文案改为 `invalid exp amount`。`ClaimDungeon` 先判已领取、再校验、最后写账本，超限不留“已领取”记录。`AddExp` / `RecordExp`（现在返回 error）自身仍检查，只作兜底，不靠 `rollback=undo` 撤回已写字段。平坦曲线改为除余，属性随 int32 等级线性增长不会溢出 int64。
- **测试**：生成工程新增 `game/handler/add_exp_test.go`（已登记进 game-demo 生成步骤与 `TestDemoTemplateGeneratesABuildableWritePath`）：溢出拒绝、恰好到存储上限的大额奖励、等级溢出、World 超限时 Player / 属性 / 账本 / 提交记录不变；`TestExperienceOverflowIsRefusedBeforeAnyWrite` 在照常提交的事务里吞掉 handler 错误，钉住“写前拒绝”——只靠回滚兜底的写法会把升级提交出去（`want level 0, exp=0 level=1`）。
- **兼容**：DAO schema、协议字段与 Sender 参数不变；自己调用 `RecordExp` 的业务代码要接住返回的 error。

### 生成器：`access.player.self_sync` 的默认 packer 由生成器生成（维护者 2026-10-17 决定，第三轮新用户试用登记项 3）

- **只开开关 + 标 sync 字段即可**：`roost.yaml` 打开 `access.player.self_sync: true` 后，Player 的 `//roost:entity` 标记不用改、不用写 packer。entity 生成器带 `-self-sync Player` 运行：标记缺省按 `sync=true`（`syncNamespace` 缺省 `"player"`）；没写 `subjectPacker=` 时生成 `game/entities/player/player_sync_packer_gen.go`（生成器所有、带生成头，`roost generate` / `roost project sync` 会重写）——`NewPlayerSyncPacker`，视图集只有 `policy.SelfProfile`，包含 Player DAO 的全部 sync 字段（字段表运行期从 DAO 取，DAO 增删 sync 字段自动跟随），未知视图返回 `entity.ErrSyncViewUnknown`；wire 的 `PackerFactory` 指向它。
- **代价**：标了 sync 的字段默认全部对玩家本人可见。要裁剪字段或别的视图时自己写 packer 并在标记写 `subjectPacker=`（开关打开时不必再写 `sync=true`）：生成器不再生成、并删掉生成的那份；去掉 `subjectPacker=` 后它回来。业务自己的同名文件（没有生成头）不删、不覆盖，需要生成时拒绝并提示改名。
- **就绪检查（`project sync` / `generate` / `doctor` 的 `self-sync` 项）**：拒绝并给改法——Player 没有 DAO（`roost add dao Player --entity Player`）、多个 DAO 且没写 `subjectPacker=`、标记显式 `sync=false`；DAO 没有任何 sync 字段时不拒绝，doctor 给 warn、`roost generate` 打印 `warning:`（客户端收不到任何东西）。`subjectPacker` 与 `sync` 的一致性检查从解析阶段移到 self_sync 缺省之后，其余实体规则不变（仍拒绝写了 `subjectPacker=` 却没开 sync 的标记）。
- **兼容**：开关关闭的工程（新手工程、game-demo）生成物逐字节不变；已按旧文档写了 `sync=true … subjectPacker=NewPlayerSyncPacker` 与自己 packer 的工程行为不变（按业务 packer 处理，不生成）。打开开关的工程，生成的 `docs/PLAYER_ACCESS_TCP.zh-CN.md` 多一节 self_sync 说明。
- 修前红（`9e490150`）：`TestSelfSyncGeneratedProjectOverRealTCP` 只开开关、不写 packer 时 `roost project sync` 拒绝：`access.player.self_sync is on but the project is not ready for it: game/entities/player/entity.go: the //roost:entity marker must declare Entity Sync; append to it: sync=true syncNamespace="player" subjectPacker=NewPlayerSyncPacker then write NewPlayerSyncPacker (copy the packer from roost-core …)`；`TestSelfSyncDefaultPackerFollowsTheMarker`：`flag provided but not defined: -self-sync`。修后：生成工程不写 packer 跑真实 TCP `full gold=0 → delta gold=5`、重连 `full gold=5 → delta gold=7`，换业务 packer 结果相同。
- 文档：[PLAYER-ACCESS §7](docs/framework/PLAYER-ACCESS.md#7-玩家看自己的状态self_sync)（默认自动生成，保留自定义示例）、CODEGEN_REFERENCE、PROJECT_GENERATOR、BEGINNER_WORKBOOK、`roost help access`第三轮登记项 3。

### Sync 慢消费者：推送在活着的连接上被拒即断开连接，进程驻留预算耗尽整轮重试；删除自身视图在原连接上重开（维护者 2026-10-17 批准“A + A'”）

**这是对一条反复出缺陷的路径的方向调整。** “推送被拒 → Manager 关同步会话 → 网络连接还活着 → 政策层自己重开”已出 5 次缺陷：demo 场景快速重连打不开（RR-20260926-55，`12d4f7ca`，补有界退避）、放弃重开无痕迹（RR-20260927-19，`879b9094`，补指标）、D6 SelfView 初版朴素写法 5 组竞态（`fc0a8315`）、重开 epoch 不变被客户端静默丢弃与 on_change 紧循环耗尽 8 次（`00d35150`），以及同一次激活里偶发丢会话第 9 次后自身视图永久消失（重开计数只在新激活清零）。根因是慢消费者策略在两层不一致：Manager 推送被拒只关同步会话、不关连接；嵌入 TCP 出站队列满、独立 Gate 的 Gate 侧队列满 / 超 `max_age` 都关连接，唯独 Game Ingress 可靠队列背压只拒这一帧、绑定保留，制造了“连接活、同步会话死”。现在规则只在传输一处，这个状态不再存在。

- **`wiring/selfsync.PushPlayerFrame`（新增，自身视图与 game-demo 场景共用）**：ctx 结束原样交还；接入层未就绪 / 已关闭（`gateway.ErrTransportUnavailable`、`nettransport.ErrTransportClosed`）或玩家每条连接都因进程驻留预算耗尽而拒收 → `entitysync.ErrRetryLater`（整轮重试、保留脏状态，不断开）；全部是 `gateway.ErrSessionNotFound` → 原样交还；其余拒收（可靠队列满、绑定失效、帧超限，或只有部分连接因预算拒收）→ `PlayerRuntime.CloseSessions(player, ErrSyncPushRefused 包原错误)` 关闭该玩家**全部**连接，再交还错误让 Manager 关会话。关连接只取短锁、不等 I/O，在 Manager 的 Flush 协程上调用，不在快池。新增 `PlayerConnections` 接口、`ErrSyncPushRefused`。
- **`nettransport.ErrResidentBudgetExhausted`（新增）**：全局驻留字节预算拒收的独立哨兵，仍满足 `errors.Is(err, ErrReliableBackpressure)`，错误文本不变。`entitysync.AsyncTransport` 把它与 `ErrTransportClosed` 一样映射成 `ErrRetryLater`（此前关会话）。
- **`policy.SelfView`**：删除 `reopens` / `reopenAt` / `lostAt` / `now` 注入 / `selfMaxReopens` / `errSelfReopensExhausted` 与半周期间隔。`SessionLost` 之后等连接关闭（`Deactivate`）收尾；竞态下 `Deactivate` 之前有新连接激活，就按正常激活开新会话（新 epoch、全量）。Manager 的单调 epoch（`00d35150`）保留为防御，回归移到 entitysync（`TestAReopenedSessionStartsAboveEveryEpochItsReceiverHasSeen`）。新增 `SelfView.Stranded()` / `SelfSync.Stranded()`。
- **Game Ingress**：绑定在激活回调（`OnActive`）执行期间已可按玩家推送（`PushPlayer` / `PushSyncPlayer` / `ActiveSessions` / `CloseSessions` 都算上它；Gate 写出 AuthACK、准备好出站之后才发 Activate）。否则激活回调里唤醒的同步在回调返回前推送会得到 `ErrSessionNotFound`，删除重开之后视图永远打不开（新 SelfView + 旧 gateway 时真实 Gate 用例 3 秒内收不到首帧）。
- **指标**：Gauge `entitysync.self_view.stranded_players`（在线却超过 3 个同步周期没有打开的会话的玩家数，正常为 0）；Counter `player.sync.push_refused.total{outcome=closed|retried}`。见 [OBSERVABILITY](docs/framework/OBSERVABILITY.md)。
- **行为变化与升级**：独立 Gate 下，自身视图推送被 Game Ingress 可靠队列背压拒收时，客户端会看到连接被服务端关闭（此前连接保留、在同一连接上收到 epoch 更大的全量），客户端按普通断线重连即可。Game 进程驻留预算耗尽时不再丢会话、不断线。无存储 / 协议格式变化。
- 修前红（`00d35150`，真实 Gate + Game Ingress + NATS，`-tags integration`）：`round 9: one refused push and the player never got its state back: no frame on the live connection and the connection was not closed (sessions=0 lost=9 online=1)`；`flush with the resident budget exhausted = <nil>, want ErrRetryLater`。另有 `TestTransportClassifiesRefusedPushes` 7 个子用例、`TestAsyncTransportRetriesTheTickWhenTheResidentBudgetIsExhausted`、`TestAnIngressBindingIsPushableWhileItsActivationCallbackRuns`（`inside OnActive: push = player tcp: session not found, connections = 0`）修前红。
- **`PushPlayerFrame` 的“没有连接”只在此刻也数不到连接时成立**：拒收全是 `ErrSessionNotFound` 却仍数得到连接时，按活着的连接拒收处理、关闭连接，不留下没有同步会话的连接。
- **game-demo 场景（`demo/internal/service/game/scene.go.tmpl`）同一规则**：`sceneLane.Push` 改为调用 `selfsync.PushPlayerFrame`，`scenePusher` 增加 `CloseSessions`；`settle` 删除“丢会话后玩家仍连着就重开”的分支（`sessionDropped` 参数一并删除），还连着的只可能是之后的新登录，由它的 `Join` 打开会话。**保留** `Join` 打开会话时上一个会话还在关闭（`SessionOpenRetryable`）的有界退避重试，改名 `openLater` / `openLocked` / `sessionOpen*`；**指标改名** `scene_session_reopen_failed_total` → `scene_session_open_failed_total`（只计 Join 打开会话的放弃，标签不变），仪表盘面板、可观测性 README、WALKTHROUGH 同步。已生成工程不迁移（`roost project sync` 取新模板），按旧名查询的面板 / 告警请改名。修前红（旧 scene.go + 新用例）：`the player's connections were closed 0 times after a live connection refused a frame, want once`。
- 文档：[impl/04-sync §2C](docs/framework/impl/04-sync.md#2c-自身视图selfview的生命周期)、[guide/04-sync](docs/framework/guide/04-sync.md)、[PLAYER-ACCESS §7](docs/framework/PLAYER-ACCESS.md#7-玩家看自己的状态self_sync)、[GATEWAY §4](docs/framework/GATEWAY.md)（三种接入统一为“跟不上就断开”，Game 进程驻留预算例外）。

### Timer：Tick 期间对不存在的定时器改期 / 取消返回 false（维护者 2026-10-17 决定）

- **API 语义变化**：`Scheduler.ChangeTimer` / `RemoveTimer` 在 Tick 期间（含回调与重入 Tick）对已经不存在的 ID（本轮已触发结束、已取消、从未登记）原先返回 true（“已接受”），现在返回 false，与 Tick 外一致；操作本身仍无效果、不复活节点。重构后 `byID` 持有全部活节点，能当下准确判断不存在。仓内唯一调用方 game-demo World `TimerComponent` 不依赖返回值；依赖 Tick 内恒为 true 的业务代码需要改判断。

### Scheduler 重构：活节点始终可按 ID 找到，Tick 期间的操作直接改节点状态（维护者 2026-10-17 批准）

**这是针对一个反复出缺陷的机制的重构。** “Tick 期间的推迟操作”已三轮出缺陷：`23a10f42`（NC-140～147：Tick 期间的取消 / 改期 / 重入）、`50526a2c`（非法存量节点改由事务内 Tick 清理）、`a975c070`（触发中节点的显式改期丢失，加 `firing` 重入栈与 `firingChanges`）与 `1fa5ef08`（Tick 内新建的期限 / payload 被推迟捕获）。共同根因是节点在“触发中 / 新建未入堆 / 改期移出”时不在 `byID` 里，操作只能变成按 ID 推迟的闭包、收尾再查，每次修复都在加状态。

- **结构**：`byID` 持有全部活节点；节点带显式状态 `stateHeap` / `stateFiring` / `stateQueued` / `stateDetached`（取消即 detach）。`NewTimer*` / `ChangeTimer` / `RemoveTimer` / 回调返回值在调用当下改节点状态与期限（当时取 now、复制 payload）；最外层 Tick 收尾只把 `stateQueued` 节点入堆，再按入队顺序各发一次 upsert。删除 `deferred []func()`、`firing` 栈、`firingChanges` / `firingChange`、`addNode`。`scheduler.go` 非注释代码 424 → 417 行。
- **修复**：收尾时 `onChange` 钩子 panic，旧实现的推迟闭包与控制表不清空，同一 Scheduler 再 Tick 会重放——新建的子定时器被第二次压入堆、显式改期被重放一次 upsert、残留控制表让节点在显式期限触发后不按返回值重排。现在先落定状态（入堆、清 `running`、取走队列）再回调，钩子 panic 后没有可重放的残留；剩余变化不再回调，宿主应把这次 Tick 当失败（World 每次重建 Scheduler，不受影响；长期复用同一个 Scheduler 的宿主受影响）。修前红（基线 `1d55586f`，`TestOnChangePanicDuringSettlementDoesNotReplay` 三个子用例）：`an idle Tick replayed the failed settlement: events=[1:2@1h0m0s] nodes 1 -> 2`、`events=[1:1@1m0s] nodes 1 -> 1`、`after firing at the explicit deadline fired=2 next=1m0s nodes=1, want fired 2 and one node due 1m1s`。
- **语义不变**：公开 API、`Node` 持久字段、钩子最终状态、Tick 内操作返回值都不变。新增 `TestOperationsOnEveryNodeStateDuringTick`（改期 / 取消 / 不操作 × 在堆中 / 本轮到期 / 触发中 / 触发中已改期 / 新建待入堆 / 改期移出 / 已取消 / 本轮已结束 / 已按返回值重排 / 未知 ID × 返回 0 / 负 / 正 × 直接 / 经重入 Tick，82 组）在重构前的基线上同样全部通过。只有钩子的**中间序列**变化：同一 Tick 内多次改期只在收尾发一次 upsert；收尾按节点首次入队顺序回调；取消等待放回的节点时在取消调用里立即发删除（基线在收尾时先 upsert 再删除）；Tick 内新建即取消仍先 upsert 再删除（宿主据此推进持久 seed）。逐项对照见方案。
- **性能**（同机交替 10 轮，1 万常驻定时器、每 Tick 触发 100 个）：按返回值重排 −14.5%；回调显式改期自己 −20%、改期其他节点 −18%（分配 500 / 400 → 300 次/Tick）；回调内新建持平（分配 600 → 500）；World 式重建 + Tick 持平；Tick 外登记 + 取消一对 +3.1%（约 3ns，状态记账）。`Node` 大小不变（私有 `index` 改为 int32 与状态字段共占 8 字节）。
- 文档：[impl/10-time §2](docs/framework/impl/10-time.md#2-必须保持的契约)、[guide/10-time §3](docs/framework/guide/10-time.md#3-scheduler)。

### Scheduler：回调内显式改期不会被返回值丢掉或被重入 Tick 提前触发

- 基线 `00d35150` 下，到期节点先出堆并删除索引，回调内 `ChangeTimer` 虽返回 true，却只推迟一次按 ID 查找；回调返回 0 / 负值时再也找不到节点，SLG 行军或建造回调中确认的改期会丢失。返回正间隔时又会先按返回值入堆，后续重入 Tick 可在显式期限前再次触发。新增 `TestFiringTimerExplicitRescheduleOverridesReturn` 和 `TestFiringTimerOperationsComposeAcrossReentrantTicks` 修前共 9 个业务子用例失败。
- 显式改期覆盖所有返回间隔，收尾前不重新入堆；取消后不被返回值或后续改期复活。typed 节点的 ID、优先级、参数、载荷与新期限完整写回，闭包仍不持久化。已有待触发节点的改期规则不变，接口和存储格式不变。
- 回归覆盖 typed / 闭包、返回正/零/负间隔、同轮连续改期、先取消/后取消、其他回调操作外层节点、重入未来 Tick、panic 收尾和持久节点重建。复现：`go test ./infra/base/timer -run '^TestFiringTimer' -count=1`。旧版本临时接入方式是回调返回所需间隔、避免依赖回调内显式改期；规则见[时间与定时器](docs/framework/guide/10-time.md#3-scheduler)。

### Timer：回调内创建时固定登记快照

- 修复 Tick 回调内创建定时器时把取时钟和复制 payload 一并推迟的问题：后续回调耗时会把期限向后移动，调用方复用缓冲会改变持久化内容。现在 `NewTimer` / `NewClosureTimer` 在调用中构造节点快照，只延后入堆及通知；已有新建后取消/改期、重入 Tick 和本轮不触发新节点的规则保持不变。
- 新增可控时钟回归，覆盖 typed/closure timer 的原始期限与实际触发，以及 payload 在登记、持久化钩子和存量节点之间的一致性；不依赖 sleep。持久 Node 结构与公开 API 不变。
- **与上一节叠加（复核 2026-10-17）**：两项都按“调用那一刻”定期限——回调里新建子定时器与 `ChangeTimer(自己, 零值, d)` 都读调用时的注入时钟，之后的回调推进时钟不改变它们，持久化钩子最后看到的也是这两个期限。`TestHandlerThatArmsAChildAndReschedulesItselfUsesCallTime` 在 `8783ff5c` 上两处都错（自身改期丢失、子定时器期限后移 30s），只合入改期修复时仍报子定时器期限后移。只有 World 这类把时钟固定为本次 Tick 时间的宿主不受期限后移影响；payload 别名对所有宿主成立。

### AOICluster：同档移动也重新选择最近的容量内目标

- 基线 `00d35150` 下，区域 AOI 不限容量，目标在同一距离档内移动没有事件；Cluster 只随区域事件重算 `MaxVisible`，因此更近的目标仍被抑制、远离的旧目标继续占位，观察者移动也有同样问题。SLG 行军视图设置可见上限时会漏掉已靠近的部队。`TestClusterMaxVisibleReselectsOnSameBandMovement` 修前 10 个业务子用例失败（实际仍为 `[2]`，应换为 `[3]`），单区域和边界镜像均可复现。
- 现在目标移动通过旧、新位置的块反向索引标记观察者，观察者移动标记自身；先归并区域事件，再统一重排，保留跨区净变化与同距 ID 规则。覆盖重复 Add 的移动语义；不限容量时不增加距离重排。未改正式 Interest 的政策批次路径。
- **复核修正（2026-10-17）**：原修法对旧、新位置块上每个观察者都完整排序重排，容量生效的密集负载（新增 `BenchmarkClusterFlushRandomWalkCapped`：1000 目标、100 观察者、上限 16）每步 5.8ms → 62ms、分配 ×7.8。现在没收到区域事件的观察者先做 O(候选数) 的容量边界检查（`crossesCapacityLocked`），只在移动的目标跨过第 N 名时才重排，观察者 ID 直接从块索引追加到复用的暂存切片：同一基准 10.7ms、分配 13.1k → 14.5k；不设容量的基准无差异（修前低是因为同档移动不重选）。新增 `TestClusterCapacityStaysNearestAmongCandidates`（越过进入 / 离开半径、跨接缝的随机行走，对照候选内最近 N），逐一去掉边界检查的两个分支都会变红。容量层没有滞回，同负载 Enter 数 +15.6%。
- 回归：`go test ./framework/sync/entitysync/policy -run '^TestCluster' -count=1`；连续移动对照独立最近 N 排序，同时核对增量事件还原的可见集。接口与存储格式不变，临时规避是不用 Cluster 容量限制、在业务层自行选取目标；具体规则见 [Block AOI](docs/framework/INTEREST-BLOCK-AOI.md)。

### Entity Sync / 自身视图：连接还在时重开的会话不再被客户端静默丢弃，on_change 下丢会话不再紧循环耗尽重开次数

- **Manager 的线协议 epoch 改为本 Manager 内单调递增。** 修前每个新 lifetime 从 epoch 1 开始：SelfView 在推送被拒（如独立 Gate 的可靠队列背压，连接还在）后于同一条连接上重开会话，客户端接收端已停在 1/N，新全量 `Full@1/1` 与之后的增量被当成旧包丢弃，新 lifetime 的 `Delta@1/N+1` 恰好以 N 为基线被接受并叠到旧状态上，被拒那一帧的变化永远到不了客户端、也没有错误。现在 `OpenSession` 与 `HoldSession` 都取 Manager 的下一个 epoch，重开后的全量一定更大、被接受；客户端不能再假设首帧 epoch 为 1（[ENTITY_SYNC 线格式](docs/framework/ENTITY_SYNC.md#线格式帧协议-2--信封-v3)）。回归 `TestSelfViewReopenedSessionIsAcceptedByTheSameReceiver`。
- **（已被上一节取代，SelfView 不再重开）SelfView 丢会话后至少隔半个同步周期才重开。** 修前注释与文档写“下一个周期 tick 再开”，实际丢会话交付订阅释放通知会 `WakeSync`，on_change 模式（`OnChangeBatchWindow` 默认 0）下“重开 → 推送被拒 → 丢会话 → 唤醒”在毫秒内转满 8 次重开，传输恢复后也要等下一次登录。现在按丢会话时刻 + `Manager.Interval()/2` 判断：周期模式仍是下一个 tick，on_change 模式跳过丢会话引起的立即唤醒、最迟由兜底 tick 重开；新激活清零并立即打开（[impl/04-sync §2C](docs/framework/impl/04-sync.md#2c-自身视图selfview的生命周期)）。回归 `TestSelfViewDoesNotReopenInTheStagesWokenByTheLoss`。
-去掉原第③项。（PLAYER-ACCESS §7 里两种接入“收不下”的不同表现已由上一节统一为断开。）

### 生成器 / game-demo：新用户试用第三轮与 demo 两处缺陷

- **`roost add access player` / `roost add rpc` 带入的 Mod 补上服务配置段。** 修前 `add access` 给服务加 `nest`（随之解析出 `dataengine`、`mongo`、`nats`），`add rpc` 让拥有者挂上总线（`nats`），但都不写服务的配置文件：`configs/service/config.<service>.yaml` 与 prod 示例里没有这些段，进程按声明默认值连本机 27017 / 4222，新手看不到可改的键；`singleton.enabled` 也停在生成时的 `false`，而 bootstrap 已装单实例锁、dev compose 已带 Redis。现在两条路径与 `add mod` / `add saga` 走同一个 `appendModConfigSections`：只追加文件里还没有的顶层段（prod 示例与 k8s Secret 示例同样处理），带 DataEngine 的服务打开单实例锁并补锁用的 `redis:` 段——与 `project new` 直接选 nest 的工程一致，**之后启动这个服务需要 Redis**（`deploy/dev/docker-compose.yaml` 已含）。已生成的工程不自动补，由下一条的 doctor 检查报出。回归 `TestModsBroughtInByAddAccessAndAddRPCGetTheirConfigSections`；修前红：`configs/service/config.game.yaml has 0 "\nmongo:\n" blocks after add access, want 1`、`the rpc owner runs on the bus but its config has no nats: block`。
- **`roost project doctor` 新增只读检查 `config-sections:<service>`：报出服务实际注册的 Mod 在配置里缺的段（维护者 2026-10-17 决定 B）。** 服务配置只在 add 命令让服务多出 Mod 的那一刻追加配置段；在 add 之外手改 `roost.yaml` 加 Mod 后 `roost project sync` 不补（行为不变），修前 doctor 也全绿——`config-schema` 只查写了的键与必填键，看不出整段没写，Mod 按代码默认值运行（默认地址、8 GiB saga 流）。现在按服务实际注册的 Mod（共享 Mod 加 `effectiveServiceMods`，抽成 `serviceConfigMods` / `serviceConfigSections`，`renderServiceConfig` 与 doctor 共用，新工程配置逐字节不变）检查 dev 配置、prod 示例与 k8s Secret 示例的 `config.yaml`：缺的顶层段（带 DataEngine 的服务含 `redis:` / `singleton:`）与 DataEngine 服务的 `singleton.enabled` 不是 `true` 报 **WARN**（不让 doctor 失败），WARN 里给出可直接追加到该文件末尾的文本（生产示例与 Secret 已按生产改写、Secret 已缩进），判断“有没有”与 add 追加用同一个 `missingConfigBlocks`。不改写任何文件。业务有意删掉的段同样会报：可忽略，或留空段（如 `saga: {}`）消掉提示，没有另外的豁免开关。回归 `TestDoctorNamesTheConfigSectionsAManifestAddedModLacks`（手改 roost.yaml 加 nest → sync → doctor）、`TestFreshlyGeneratedConfigsHaveEveryModSection`（全部登记工程形状与覆盖全部带配置 Mod 的渲染结果不误报）；修前红：`roost.yaml gives game the nest mod but configs/service/config.game.yaml has no nest: / mongo: / nats: / dataengine: block; doctor does not say so`（`config-schema:game` 为 OK）。
- **`roost project next` / `doctor --workflow first-business` 的修复命令按工程现状填名字。** 修前固定为 `RenamePlayer` 与 `--handler player`：工程已有 `BuyItem`、`GrantGold` 两个 handler 时仍提示 `roost add protocol RenamePlayer --group game --handler player`，已有 `shop` 域时登录步骤仍提示 `--handler player`。现在 Component / handler 提示用已有的 Entity 与 Component；协议提示用第一个还没有同名协议的 Nest handler；endpoint 提示用第一个与 handler 同名、还没有 controller 文件的协议及其声明的域；登录提示沿用已有的 controller 域与 lifecycle；协议组取 `ids.protocol.groups`（有 `game` 用 `game`）。只有工程里还没有可用名字时才给示例名，并在命令后加 `# example name, use your own`（shell 注释，照抄仍可执行）。回归 `TestFirstBusinessFixesNameWhatTheProjectAlreadyHas`；修前红：`protocol fix = "roost add protocol RenamePlayer --group game --handler player", want the first handler that has no protocol`。
- **self_sync 的就绪检查与文档不再让业务手动标脏。** 修前报错与 [PLAYER-ACCESS §7](docs/framework/PLAYER-ACCESS.md#7-玩家看自己的状态self_sync) 第 3 步要求每次修改后调 `MarkSyncDirty(dao.DirtyTracker().TakeSyncDirty())`；实测这一步多余（Nest 提交时已自动收集 `TakeEntitySyncChanges`，加不加帧数一样），而 `TakeSyncDirty` 取走的是服务间同步的独立掩码。生成工程的真实 TCP 用例去掉手动标脏后仍收到每次修改的增量，钉住这条契约。回归 `TestSelfSyncCheckNamesTheFix`、`TestSelfSyncGeneratedProjectOverRealTCP`。
- **生成的 `Delay_` Sender 写明延时消息不持久。** 延时消息只在本进程内存里，停机丢弃（`TestShutdownDropsDelayedFireAndForgetQuietly`）、崩溃丢失、不写 WAL；修前生成的方法与文档都没有说明，新手容易拿它做“30 分钟后发奖”。现在 `Delay_` / `MultiDelay_` / `MultiGroupDelay_` 的生成注释与 [NEST_RUNTIME](codegen/docs/NEST_RUNTIME.zh-CN.md) 写明语义，必须发生的定时指向 DAO 期限 + handler 的写法（game-demo World `TimerComponent`）。只改注释与文档，行为不变。
- **`roost help access` 介绍 self_sync，就绪检查给出打得开的文档地址。** self_sync 只在 roost.yaml 里打开、没有 add 命令，修前内置帮助不提它；就绪检查让人去看 `docs/framework/PLAYER-ACCESS.md`，可那是 roost-core 仓库里的路径，生成工程里没有。现在帮助写明开关、前提与步骤，两处都给 GitHub 地址。回归 `TestHelpAccessExplainsSelfSync`、`TestSelfSyncCheckNamesTheFix`。
- **game-demo 公会名：不看状态就能判定无效的名字在任何持久动作之前拒绝，规则只有一处。** 修前 `HandleFoundGuild` 先读玩家状态、在持久计数器保留 ID（Mongo majority 写）、在本进程创建 Guild 实例，最后才由 `FoundGuild` 事务里的 `Found` 拒绝空名；事务回滚收不回已消耗的 ID，内存里还留一个从未落库的空 Guild 实例。现在 `guildentity.ValidateName` 是唯一规则，端点在第一步调用、`Found` 内部同样调用：空名、全空白、含控制字符（`unicode.IsControl`，含 C1 控制符）或非法 UTF-8 都回 `guild_name`（100016）；名字原样保存、不裁剪，重试按原名比对。**长度上限、敏感词与全服重名是业务逻辑，框架不处理**（维护者 2026-10-17 决定）：WALKTHROUGH、模板注释与 [Service 篇 §4](docs/framework/guide/09-services.md#4-关键业务边界) 写明需要全服唯一时用 `service/directory`（先 Reserve 再创建、成功 Commit、失败 Cancel，预约带过期），demo 不实现。回归（生成工程）`TestFoundGuildRefusesAnInvalidNameBeforeReadingOrReserving`、`TestFoundGuildWithAValidNameReachesTheExistingGuildCheck`；修前红（空名）：`invalid name reached dependencies: response=<nil> err=found_guild endpoint: player controller: guild lifecycle is unavailable next=8 reads=1`，只拒空名的中间版本对 `"   "` 同样红（`next=8 reads=1`）。
- **game-demo 赠礼：saga id 保留完整会话身份。** 修前 `gift.SagaID` 只取会话前 16 个字符（不安全字符替换成 `-`）。demo 会话是 `demo-<玩家ID>-<纳秒时间戳>`、玩家 ID 从 100001 起，前 16 个字符是 `demo-100001-1800` 这样的常量：重连后帧序号从头计数，新一次赠礼与上一个会话同帧号的赠礼得到同一个 saga id，`StartSaga` 按幂等当成同一次（数据相同时）或身份冲突（数据不同时），新赠礼不发生。现在 id 为 `gift-<发送方>-<完整会话 SHA-256 十六进制>-<帧序号>`，最长 100 字节（saga subject token 上限 128，派生的 operation key / command id 在 192 以内），同一请求的重放仍得到同一 id。回归（生成工程）`TestSagaIDDistinguishesDemoLogins` 等三条；修前红：`distinct logins share a gift identity: "gift-123456789-demo-123456789-1-2"`。**升级**：线上尚未部署，不做兼容——已持久化的旧 saga 按旧 id 照常推进与查询；跨升级重发的同一帧（旧进程按旧 id 开过 saga、新进程按新 id 再开）不会被认成同一请求，升级时先停旧进程、确认没有在途的 SendGift 重试再起新版本。
- 生成工程新增的两份测试模板（`game/controllers/player/guild_test.go`、`game/gift/gift_test.go`）都已登记进 `codegen/internal/roost/demo.go` 的生成步骤与 `TestDemoTemplateGeneratesABuildableWritePath`；只用内存替身，不需要真实依赖入口。
- **self_sync 的 packer 仍需业务照抄（约 40 行）**：是否由生成器生成默认 packer 属于 D6 范围的设计选择，登记在待维护者决定，本轮不改。

### 测试：Remote 生成验收里 strict 确认截止用例的偶发 `AfterCommit on a business worker 1/2 times`

- **是测试计数的读写竞争，不是生产违约。** `TestGeneratedRemoteStrictConfirmDeadlineDefersPostCommit` 以 `afterCommit` 达到 2 作为“两次 AfterCommit 都已执行完”，随即读 `afterCommitOnFast`；而回调先加总次数、再查执行位置并加 `afterCommitOnFast`，读方落在两次 `Add` 之间就看到 1/2。CPU 压力下 `-race` 连跑该用例：修前 main 10 个忙循环 4/1150、40 个忙循环 1/300（失败后 100ms 再读为 2/2，回调确实在业务 worker 上执行过）；D10 之前的基线 bdc9003a 10 个忙循环 0/550，但回调代码相同，两次 `Add` 之间插 20ms 时基线与 main 都 5/5 变红，与 D10 无关。现在回调先记执行位置、最后加总次数，读到 `afterCommit==N` 时前 N 次的位置都已记下；同样插 20ms 时 5/5 通过，压力下 0/400（10 个忙循环）、0/300（40 个）。断言不放宽：把延迟结论改成在 finalizer goroutine 上就地执行（不经 `NestMgr.RunLocal`）时修后用例仍稳定报 1/2。
- 只改 `codegen/internal/entity/testdata/remoteflow/reject_test.go` 的计数顺序与注释，生产代码不变。

### DataEngine / Nest / 生成器：删档后该 ID 不能经 GetOrCreate 重建，明确失败而不是停服（DESIGN-TODO D10，维护者 2026-10-17 决定 B，范围只守 GetOrCreate）

- **删过档是独立哨兵**：冷加载读到全部 DAO 都是墓碑时返回 `entity.ErrAuthorityEntityDeleted`（DataEngine `engine.ErrEntityAggregateDeleted`），**不再满足** `ErrAuthorityEntityNotFound` / `ErrEntityAggregateNotFound`，“不存在就创建”的代码（生成 GetOrCreate）因此不会去重建。修正：真实 Mongo 上 `MongoStore.Load` 一直过滤墓碑，删过档原先读作 `state=absent`；新增 `dataengine.LoadSpec.IncludeDeleted`，聚合仓库的单实体读据此看到墓碑。卸载后重载对两种状态都退回 remove。
- **Remote 托管实体**：Remote 删档物理删除数据文档、墓碑只在 Remote 元数据里，修前冷加载读作不存在，GetOrCreate 会在内存里重建、之后每次写都 `state version conflict`。现在聚合读对 Remote 托管 kind 经 `MongoStore.RemoteEntityDeleted` → `remoteentity.Backend` / `MongoCommitter.RemoteEntityDeleted` 查元数据墓碑，删过档同样返回 `ErrEntityAggregateDeleted`。
- **新框架码 `errcode.CodeEntityDeleted = 3`（`entity_deleted`）**：Nest 在声明目标的加载结果处包装（发往删过档 ID 的业务请求回复 3），生成 lifecycle 在 `Get` 处包装（`deleted<Entity>Error`，`GetOrCreate` 经它返回 3）。客户端收到 3 时不要重试或自动重新登录（EnterGame 同样返回 3），提示角色已删除。
- **约束（直接 Create 不受保护）**：handler 内或 lifecycle `Create` 不读存储，创建路径与代价同前（零额外读、零回滚重排）；必须使用 id-gen 发的新 ID，不要复用删过档的确定性 ID，违反时投影仍会 fatal fence，处置。生成 lifecycle 的 `Create` 注释与生成工程文档写明这条约束。
- **生成器**：已生成的 lifecycle 归业务、不改写：不重新生成也安全（删过档不再满足 not found，旧 `GetOrCreate` 不会重建，只是客户端拿到 `CodeInternal` 而不是 3），要稳定码时重新生成或手工加同样的包装。EnterGame endpoint 注释同步。
- **升级**：修复前已写进 WAL 的“删档后重建”记录仍会让启动投影恢复 fatal（不自动跳过）；未上线环境停旧进程、清空该 sid 的 WAL 目录与测试库后再起新版本。回归 `TestGeneratedDataEngineRecreateAfterDeleteSameID` 去掉 KNOWN_RED 跳过、改为断言 GetOrCreate 路径的新契约；新增 `TestGeneratedRemoteRecreateAfterDeleteIsRefused`、`TestColdTargetDeletedInAuthorityAnswersEntityDeletedCode`。

### Sync：玩家看自己的状态（DESIGN-TODO D6，维护者 2026-10-16 决定折中方案）

- **新增 `framework/sync/entitysync/policy.SelfView`**：每个在线玩家只看到自己的实体（`policy.Direct` 绑定 player→自己，视图固定 `policy.SelfProfile` = `self`）。`Activate` / `Deactivate`（一条连接激活 / 关闭）、`SessionLost`（接 `ManagerConfig.SessionLost`）、`EntityLoaded` 只记事实、不阻塞，可在业务池调用；Flush 的政策阶段按净事实开 / 重置 / 关会话、登记 / 注销玩家实体、绑定。断线重连与同一玩家的新连接从全量开始，旧连接关闭不带走新连接的视图；实体不在内存时等它出现；卸载撤回沿用 Direct 的重新提交；会话丢失后的处理见上面“Sync 慢消费者”一节（不再重开）。`policy.Direct` 增加同包内的绑定删除通知，公开行为不变。回归 `self_view_test.go`，修前用“回调里立即开 / 关会话”的写法跑同一组用例，5 组变红（顶号 `player 7 received nothing, want a full snapshot of itself`、并发登录断线 `sessions=0 subjects=0 subscriptions=0 online=0, want 8 each` 等）。
- **新增 `wiring/selfsync`**：把 `gateway.PlayerRuntime.PushSyncPlayer` 包成 `entitysync.Transport`（只准入不等写出；接入层未就绪时整轮重试），嵌入 TCP 用 `TCPHandshake.AfterACK` / `Closed`、独立 Gate 用 Game Ingress 的 `OnActive` / `OnClosed` 登记连接，`EntitySyncSetup()` 交给 `wiring/nest.NewModWithEntitySync`。首个全量排在鉴权 ACK 之后（`TestSelfSyncFirstSnapshotFollowsTheLoginACK` 把 Flush 挤进握手回调连跑 20 轮）。Go 客户端解码示例 `example_client_test.go`。
- **`wiring/nest.EntitySyncSetup` 新增可选 `Attach`、`EntityLoaded`**：Manager 创建后安装政策（detach 在 Manager 关闭后调用）、DataEngine 加载实体后通知；不设置时行为不变。
- **生成器：`roost.yaml` 的 `access.player.self_sync: true`（默认关）**。开启时 `internal/bootstrap/generated.go` 生成 `PlayerSelfSync` 并改用 `kitnest.NewModWithEntitySync(EntityAccess, PlayerSelfSync.EntitySyncSetup())`、`accessplayertcp.NewMod().WithSelfSync(PlayerSelfSync)`；`server_gen.go` 生成 `Mod.WithSelfSync` / `IngressMod.WithSelfSync`；缺失时创建业务文件 `protocol/def/self_sync.go`（推送 `SelfSync()`，id 取协议组上限）。需要 tcp 传输与 entity feature；Player 未声明 `sync=true` / `subjectPacker` 时 `project sync`、`generate` 与 doctor 的 `self-sync` 项逐条给出改法（packer 要认识视图 `self`、DAO 字段 `dao:"persist,sync"`、改完 `MarkSyncDirty`）。开关关闭时生成物与之前逐字节相同。用法见 [PLAYER-ACCESS §7](docs/framework/PLAYER-ACCESS.md#7-玩家看自己的状态self_sync)；C# 解码样例本轮不做。
- 限制：同一个 Player 不能同时被 self_sync 与自建 Manager（game-demo 场景）登记；self_sync 生成物需要下一个 core 发布；其余。

### game-demo 领奖账本：清理后晚到的旧请求不再重复发奖

- **邮件附件**：邮件服务只拒绝过期后的新预留，挡不住过期前取得、晚到 Nest 的旧请求；账本按 `ExpiresAtUnix` 清理之后，这种请求（典型是 `CommitClaim` 丢失后的重放）找不到记录，就发第二叠。修前在生成工程上 `TestAnInFlightMailClaimCannotReplayAfterItsLedgerWasPruned` 红为 `expired in-flight replay granted: {Claimed:true BagCount:3}; bag=3`。现在 `handlerClaimMailReward` 在持有 Player 锁后、任何 DAO 写入前按执行时间判过期（`executionNowUnix`：调用方时间与重新读的进程业务时钟取较大值；`rewards.ClaimWindowClosed`，与邮件服务同一边界 `now >= ExpiresAtUnix`）：已在账本里的只确认、不再发；不在账本里且已过期的拒绝，错误码与 `ReserveClaim` 拒绝过期邮件相同（`service/mail` 的 `ErrExpired`，590106）。
- **副本清关奖励同一缺陷**：`handlerClaimDungeon` 只信端点排队前读到的 `nowUnix`，记录被另一局清掉后，带旧时间的重放再付一次（修前生成工程上两局清关付出 300 exp）。现在同样按 `executionNowUnix` 判窗口。
- **清理比准入晚一个宽限**：两本账都改为过期 / 关窗后再等 `LedgerPruneGraceSeconds`（10 分钟）才清理（`rewards.LedgerMayForget`、`dungeon.LedgerMayForget`，由准入谓词平移得出）。宕机重启后 Player 可能换到业务时钟稍慢的进程（App 允许启动时比高水位慢 1 分钟），那里在途的旧请求还看得到窗口开着；修前（只加执行时准入时）`TestALedgerPrunedAheadStillStopsAReplayOnAClockBehind` 红为 `a replay on a clock 31s behind was paid again: {Claimed:true BagCount:3} bag=3`。
- 生成工程的领奖用例改为显式固定业务时钟（`pinBusinessClock`）：handler 自己读时钟后，写死 `now = 1_800_000_000` 而不固定时钟的用例会在真实时间越过 2027-01-15 后自己变红。新回归 `game/handler/claim_mail_expiry_test.go` 已登记进 `demoScaffoldSteps`。DAO schema 与 Sender 参数不变；已生成工程不迁移（`roost project sync` 取新模板）。

### 玩家接入

- **嵌入 TCP 推送改为每连接有界出站队列，停读客户端不再拖住整个场景同步。** 修前 `TCPRuntime.Push*` 持写锁同步写 socket，调用方 ctx 无截止时等满 `write_timeout`（默认 5s）；场景 Sync Flush、Lockstep Tick 都逐会话串行推送，一个停读的客户端让每次 Flush / Tick 卡 5s。现在每连接一条队列和唯一写协程按入队顺序写出推送、回包与心跳 ACK，`Push*` 只入队（返回 nil 表示已准入，不需要 `fctx.BlockingError` 守卫）；该连接排队加写协程在途超过 1024 帧或 `max(2 MiB, 2 × (max_payload_bytes + 16))` 字节、或一帧在 `write_timeout` 内写不出，就关闭该连接（新指标 `player_tcp_outbound_overflow_total`），与独立 Gate 的慢连接策略一致。服务推送序号仍在写出时分配；读循环的回包写出后才读下一个请求，handler 里先发的推送先于回包；业务可见的 `Session.Reply` 改为只入队。独立 Gate 路径不变。见 [GATEWAY §4](docs/framework/GATEWAY.md#嵌入-tcp-的出站)，回归 `TestAStalledConnectionDoesNotHoldPushesToOtherConnections`、`TestOutboundQueueKeepsPushReplyOrderAndPushSequences`。每连接 goroutine 由 1 变 2（独立 Gate 模式同样多一个通常空闲的写协程，心跳 ACK 也走这条队列）。
- **嵌入 TCP 出站帧数上限计入写协程在途的整批。** 上一条实现里 `enqueue` 只数 `len(queue)`，写协程取走、还卡在慢 socket 上的整批不计，停读连接要到第 2049 帧才被拒绝（文档写 1024）。现在帧数与字节同一口径：入队时计入、写出一帧后扣减，“排队 + 在途”不超过 1024 帧，第 1025 帧被拒并关闭连接。回归 `TestOutboundFrameLimitCountsTheBatchBeingWritten`；补充覆盖 `TestAWriteTimeoutInTheWriteLoopFailsTheReplyQueuedBehindIt`（写协程写超时关闭连接时，排在后面等写出的回包得到 `errConnectionBroken`、写协程退出）与 `TestClosingASessionDuringConcurrentPushesLeavesNoGoroutine`（Close 与并发推送 50 轮无死锁、无 goroutine 增长）。文档同步：`roost help transport` 不再写“同步写背压”；[GATEWAY §4](docs/framework/GATEWAY.md#嵌入-tcp-的出站) 与 [OBSERVABILITY](docs/framework/OBSERVABILITY.md#嵌入-tcp-出站) 写明 `player_tcp_outbound_overflow_total`（被拒次数）、`player_tcp_push_closed_total`、`player_tcp_write_error_total` 在关闭路径上的计数方式，指标索引里 `player_tcp_*` 的来源改为 `infra/network/gateway`。
- **Lockstep 经嵌入 TCP 追帧恢复链路背压；实时帧仍只准入。** 推送改为只准入后 `TCPSender.SendReliable` 立即返回，追帧每 Tick 固定一页灌进出站队列，慢链路上几 MiB 历史就把连接推过出站上限被关闭（真实回环 TCP 复现：约 8 MiB 历史、客户端先停读再慢读，连接被关闭；停读连接的追帧以 session not found 放弃、`CatchupSendTimeout` 从未触发）。维护者 2026-10-16 决定方向 A：`TCPSender` 两条通道分开，实时帧 `SendDatagram` 仍经 `PushLockstepSession` 只准入（Tick 不等任何连接写出），追帧页 `SendReliable` 改经新增的 `TCPRuntime.PushLockstepSessionWritten` 入队并等写出——追帧随链路速度放慢、属于追帧的积压只有在途一页，超过 `CatchupSendTimeout` 的页还在排队就撤回并计入 `CatchupMaxFailures`。等写出只在 Match 的 `launchSend` goroutine 上，不在 Tick 协程或业务 worker。**API 变化**：`lockstep.NewTCPSender` 多一个参数，第 4、5 个分别是实时与追帧的 push，生产接 `PushLockstepSession` 与 `PushLockstepSessionWritten`，两者都不能为 nil；自定义接线需改调用。独立 Gate 路径与生成 demo 的 `battleSender` 追帧仍只准入，登记在。说明见 [guide/04-sync §6](docs/framework/guide/04-sync.md)、[GATEWAY §4](docs/framework/GATEWAY.md#嵌入-tcp-的出站)。
- **嵌入 TCP 出站帧数上限保持 1024（维护者 2026-10-16 决定）。** 场景 Sync / Lockstep 每次每连接只推几帧，上千帧突发不现实；需要更大突发时再评估。

### 生成器：新用户试用发现的三处阻断

- **`roost generate` 报出的 `configs/table_template/*.csv` 现在真的写进工程。** 模板由 tablegen 按 schema 每次整份重写、不带生成头，而暂存提交只认领带头文件与 `isGeneratedData` 登记的目录（`configs/data/*.json`、`docs/generated/`），模板在暂存树里写出、路径也打印了，提交时却被丢掉。`isGeneratedData` 补上 `configs/table_template/*.csv`，`generate --check` 同时把它纳入比对。见 [代码生成实现 §2B](docs/framework/impl/12-codegen.md#2b-生成器共同实现)。
- **handler 签名引用 handler 包自身的类型时，nest 生成器直接报错并要求移走类型。** 原先 sender / syncsender 子包原样写出 `(BuyItemResult, error)`，编译报 `undefined: BuyItemResult`；子包又不能反向导入 handler 包（handler 调用 sender，导入成环），所以不做限定导入，而是点名类型、提示移到实体包等 handler 已导入的包（demo 一直这么放）。见 [生成器参考 · Nest](codegen/docs/CODEGEN_REFERENCE.zh-CN.md)。
- **带 Remote 请求 struct（`remote:"..."` 字段）的 handler 遇到 sender 时给出专门报错。** 上一条的检查对它也会建议“把类型移到别的包”，但这种 struct 必须留在 handler 包里才能生成访问器，照做反而更坏；现在直接说明这个组合还不支持并指向。修前修后这个组合都不能生成，本条只改报错与文档。
- **`roost add endpoint` 生成 demo 的边界写法。** handler 返回 `(T, error)` 时骨架原先只接 err，编译失败；业务错误原先 `return nil, err`，TCP 接入层（`gateway.TCPServer.dispatchRequest`）把 Dispatch 错误当坏帧断开连接。现在接住全部返回值（`result, err :=`，留 `_ = result` 提示填响应），handler 错误经 `errcode.ClientError` 变成 `(Code, Reason)` 响应、只给 `CodeInternal` 记日志；Response 缺 `Code` / `Reason` 字段时 add 阶段报错（`roost add protocol` 默认带上）。已生成的 endpoint 是业务文件，不会被改写，需要的话照 [PLAYER-ACCESS §3](docs/framework/PLAYER-ACCESS.md#3-controller把协议转换成业务调用) 手改。

### 新用户试用：维护者决定 D7 / D8 / D9（2026-10-16）

- **实体不存在给客户端稳定码 `entity_not_found`（D7 方案 C）。** 从未登录的玩家直接发业务请求时，Nest 冷加载得到 `dataengine repository: entity aggregate not found`，修前 `errcode.ClientError` 归为 `CodeInternal`（客户端 `code=1 server error`）、生成 endpoint 记 ERROR。现在 `infra/base/errcode` 有框架段 `1–999` 与 `CodeEntityNotFound = 2`（`ErrEntityNotFound`），Nest 在声明目标的加载结果确认“权威里不存在”时包装成它（`errors.Is` 原错误不变），客户端收到 `code=2 entity not found`，endpoint 不再记 ERROR。已删档原与从未创建同码（2026-10-17 起由 D10 改为独立的 `entity_deleted = 3`，见本节开头）。`roost.yaml ids.errcode` 下界 ≤ 999 时 manifest 校验失败。回归 `TestColdTargetMissingInAuthorityAnswersEntityNotFoundCode`、`TestFrameworkCodesAreExactlyAsAllocated`、`TestManifestRejectsIDsOutsideFrameworkEncoding`。
- **D7 端到端验证与已知缺陷（2026-10-16）。** 生成新手工程（first-business + EnterGame + 嵌入 TCP）连真实 Mongo / NATS 实测：从未登录的玩家直接发业务请求收到 `code=2 entity not found`、服务端无 ERROR，EnterGame 后同一请求成功并落库，重启后冷加载成功。**已知缺陷**：删档（`Destroy(deletePersisted=true)`）后同一 ID 经 `GetOrCreate` 重建，首个 `Put expected=0` 撞上墓碑，投影 `ErrProjectionConflict`，进程 fence 且冷重启起不来（strict / async 都复现）；修法涉及产品语义，待维护者在 DESIGN-TODO D10 决定，回归 `TestGeneratedDataEngineRecreateAfterDeleteSameID` 默认跳过、`ROOST_GENERATED_KNOWN_RED=1` 复现。**2026-10-17 已由 D10 修复（见本节开头）。**
- **first-business 增加登录步骤。** `roost add endpoint EnterGame --handler player --lifecycle Player` 生成登录 endpoint（对 `context.PlayerID` 调 lifecycle `GetOrCreate`，不走 Nest），`make new-endpoint ... LIFECYCLE=Player` 同义；新生成的 controller 带 `Registry()`（早先生成的 controller 归业务、不改写，缺少时 add 报错说明要补的方法）。`roost project doctor --workflow first-business` 新增 `workflow:login`，`roost project next` 在其余步骤完成后给出这两条命令。回归 `TestExplicitFirstBusinessWorkflowGeneratesAccessLifecycleAndEndpoint`。
- **新工程的服务包名改为小写（D8 方案 C）。** `internal/service/<name>/` 修前用 `package Game` / `package Account`；现在新工程是 `package game`（服务名去 `_` / `-` 后小写，Go 关键字加后缀 `service`），game-demo 模板同步。已有工程按目录里现有的包名生成（以业务文件为准），`roost project sync` 重写 `framework_clients_gen.go` 时不会换成另一个包名，业务文件不改写。回归 `TestServicePackageNamesAreLowercaseAndFollowAnExistingProject`。
- **DAO 骨架库名按工程名生成，`roost id entity` 换算 EntityID（D9 方案 B）。** `roost add dao` 修前写死 `//roost:dao coll=<x> db=game`，同一 Mongo 上的工程都写进 `game` 库；现在写 `db=<project.name>`（系统库 `admin` / `local` / `config` 加 `_data`，超过 52 字节截断），骨架注释写明 `db=` 是编译期常量、文档 `_id` 是完整 EntityID。game-demo 的 Player / Guild / World DAO 同一规则（工程 planet → `planet.player`）。**升级**：已有工程的 DAO 定义不改写；新生成的 game-demo 换了库名，旧 `game` 库里的数据不迁移（未上线），需要沿用旧数据时把 `db=` 手改回 `game`。`roost id entity <id>` 解码出唯一号 / kind（带工程里的 Entity 名）/ category 低两位 / remote，`roost id entity --unique 9001 --entity Player` 或 `--kind 1 --category 5 [--remote]` 反向编码。回归 `TestRoostIDEntityConvertsBothWays`、`TestRoostIDEntityLayoutMatchesTheFramework`、`TestDAOSkeletonDatabaseFollowsTheProjectName`。

### 新用户试用（第二轮）

- **服务进程运行期失败不再打印 CLI Usage。** 命令行解析成功后，配置、Mod 启动或 Serve 的错误只返回给调用方（生成的 main 用结构化日志记录一次）；修前 cobra 在 JSON 日志后面再追加一份 `Error:` 和整段 `Usage:` 帮助，像是命令写错了。未知 flag 等命令行错误照常打印 Usage。回归 `TestAppRuntimeFailurePrintsNoUsage`。
- **玩家 TCP 被每连接限流断开时留一条 Debug 日志。** 客户端只看到 EOF，修前服务端只有 `player_tcp_rate_limited_total` 计数，按玩家查不到原因；现在断开前记 `player tcp rate limit exceeded, closing connection`（`player_id`、`sequence`、`request_rate`、`request_burst`）。每条连接最多一行，与出站积压断开同为 Debug、不升到 Warn，客户端造成的断开不能刷日志（坏帧、认证失败仍只计数）。见 [OBSERVABILITY](docs/framework/OBSERVABILITY.md)，回归 `TestPerConnectionTokenBucketIncludesHeartbeats`。
- **`roost config check` 与 doctor 一样查出拼错的配置键。** 修前它只要求合法 YAML、sid 与生产禁用值，`mongo.urii` 这类拼错报 "config is valid"，进程启动时静默退回默认地址（运行时 `--check-config` 也不查未声明键，那由 doctor 负责）。现在 `--service`、`--file`（按 `config.<service>[.<变体>].yaml` 认出服务）、`--all` 都按该服务全部 Mod 的声明检查值与键；框架段里的可疑键先编译一次进程、按业务服务自己的声明复核，不误报。业务独有段的拼写仍只由 doctor 查。`roost.yaml` 读不出来时检查失败（声明检查需要它，不跳过后报通过）。见 [生成器参考 §14](codegen/docs/CODEGEN_REFERENCE.zh-CN.md)，回归 `TestConfigCheckRejectsMisspelledFrameworkKeys`、`TestConfigFileDeclarationsAcceptBusinessKeysInFrameworkSections`、`TestConfigCheckFailsWhenManifestDoesNotLoad`。
- **auth.go 骨架写明认证器读配置的正式写法。** 骨架把 `*viper.Viper` 交给 `newApplicationAuthenticator`、TODO 让人“从配置读”，照做直接 `cfg.GetBool` 会被 doctor 的 config-reads 拒绝。现在 TODO 与 [Player TCP 接入 §3](codegen/docs/PLAYER_ACCESS_TCP.zh-CN.md#3-鉴权) 说明：键放在带 `config` tag 的结构体上、由接入玩家的服务 `ConfigSchema` 声明、用 `app.LoadConfig` 读。只改新生成的骨架与文档，已生成的 auth.go 归业务、不改写。

### game-demo 背包数量与学习文档

- `BagComponent.AddItem` 在 int64 中计算新数量，检查 int32 存储范围和 `MaxStack` 后才写 DAO，防止正数请求溢出后写入负数道具。生成工程新增真实 Nest/Sender 回归，覆盖溢出拒绝、拒绝后状态与提交记录不变、恰好达到堆叠上限和超限拒绝。
- 修正邮件领奖说明中仍声称“未实现去重”的旧段落，以及固定账本保留期的过期描述，与事务内邮件 id 账本和按邮件自身过期时间清理的实现保持一致。

### CI 与构建

- nightly-gapmap 按目录前缀分四组（framework / infra / codegen / rest）matrix 并行，每组上限 90 分钟，merge job 用 `scripts/gapmap/merge.py` 把四份报告合成一份 `gapmap-report` 工件与步骤摘要（格式不变；缺组或某组报告不完整时写明并让 merge 变红）。原因：全量串行约 120 分钟（2026-10-14 dispatch 2h0m），离 180 分钟上限只剩三分之一余量。`scripts/gapmap.sh` 新增 `--group`，保留 prlimit 地址空间上限与 `packages` 输入；根包 `TestGapmapWorkflowGroupsMatchScript` 钉住脚本、matrix、merge 三处组名一致。分支 dispatch 实跑（run 38595382160，分支上与 main `822f2f9b` 改动相同的提交）：framework 36 分钟、codegen 29、infra 26、rest 24，墙钟 37 分钟，四组与 merge 全部成功，合并报告 116 个包小节、`Total: 384 / 1376`（串行版 2026-10-14 为 380 / 1374，差异来自其后新增的包与守卫）。main 上 9342d639（prlimit 上限）之后还没有定时运行（最后一次是修复前的 2026-10-13T23:21Z，失败）。
- upgrade-compat 新增 `player-access-project` lane：用 v1.26.1 生成器生成 game-demo（启用玩家接入），在接入目录里放一个业务文件，严格按 v1.27.0 发布说明 B1 的三步迁移后 `project sync` / `upgrade`、build / vet / test / glsvet、第二次升级 no-op，并核对与当前生成器新生成的 game-demo 除 go.mod / go.sum 外逐字节一致。本地实跑时发现 B1 第二步缺项：v1.26.x game-demo 的 import 带别名 `player_agent "…/game/player_agent"`，只改路径和 `player_agent.` 标识符编译报 `undefined: playeraccess`（目录内业务文件的 `package player_agent` 子句同理）；CHANGELOG `[v1.27.0]`、v1.27.0-NOTES B1 与 ACCESS-SYNC-FOLLOWUPS 改为“`.go` 文件里整词 `player_agent` 一律改为 `playeraccess`”并给出命令。
### 性能

- 2026-10-15 追加复测：长尾方案 B（`GOMAXPROCS=8`，其余同 v1.27.0 30 分钟重档）无效——P99 不变、各路径 >50ms 条数为基线 3～10 倍，不改默认与部署建议，剩余方向是独占机器 / Linux 复测。Saga 容量夹具按计划启动分钟输出分段分位，全补偿 10/s × 10m 复测 P99 0.64s、十段无增长趋势，首测 1.47s 未复现。
- `framework/nestwal` 记录编码去反射：`encodeRecord` 及其写 mutation / effect / receipt / Remote 提交的各段由 `binary.Write`（每个定长字段一次反射加接口装箱）改为 `binary.BigEndian.AppendUintXX` 追加到一次预分配的切片。落盘格式 codec7 不变、逐字节一致：新增 `codec_reference_test.go` 保留改造前的 `binary.Write` 实现作参照，2004 条随机与样例记录（Put / Patch / Delete、Remote 更新与删除、负数有符号字段、空与非空字段）逐字节对照并解码往返，超限字段的拒绝与错误文本也逐项对照；人为改错字节序、宽度或取值的四种变体都会让对照变红。编码在 `Enqueue` 同步完成，调用方此时持有实体锁。同机交替 10 轮 benchstat：编码矩阵 24 组全部显著变快（−8.8%～−63.0%），分配次数 −15%～−98%；WAL 追加与 Nest→WAL 端到端由 fsync 主导，耗时无显著变化、无退化（docs/performance/PERF-ROUND-20261015.md §2）。解码侧未改。

### 测试与工具

- 其余负载型压测同样把延迟拆成压测端（`Harness.*` / `harness.*`）与服务端（`Server.*` / `server.*`），原端到端字段与通过门槛不变，按入口的字段表：dataengine.sh 新增 `harness.admit_lag_*`（计划→writer 调用，只在 `ROOST_PERF_RATE>0` 时有值），`request_*` / `record_to_mongo_*` 归服务端；remote.sh（及 remote-capacity / remote-workers）新增 `Harness.AdmitLag` / `Harness.ClientQueue` / `Server.Completion`；saga.sh 不再只靠 50ms 轮询，测试给协调器 Store 包一层只记时刻的 `terminalClock`，取终态那次 `Store.Apply` 提交返回的时刻，新增 `Harness.AdmitLag` / `Harness.ObserveLag`（轮询间隔）/ `Server.Start` / `Server.Completion` 与分钟分段 `ServerP99MS`；sync-aoi.sh / sync-recovery.sh 在 server.json 新增 `harness.admit_lag_ms` / `harness.client_queue_ms` / `server.request_to_change_ms`，client.json 新增 `server.change_to_receive_ms` / `server.commit_to_receive_ms` / `harness.client_decode_ms`；sync-business.sh 按帧新增 `harness.admit_lag_ms` / `capture_ms` / `client_decode_ms` 与 `server.requests_ms` / `flush_to_receive_ms` / `completion_ms`。nest-msg.sh 的分位本来不含压测端等待，只在文档归类。顺带修两处夹具：DataEngine 压力夹具只包了 `Project` / `ProjectBatch`，Projector 单条段走的 `ProjectFenced` 绕过计时，`ROOST_PERF_RATE>0` 时稳定报 `projection samples=n-1 want=n`（main 上复现，默认闭环全是批量段所以没暴露），补上包装；sync-business 夹具仍实现旧的 `PushPlayer(value any)`，与 game-demo 场景当前的 `scenePusher.PushSyncPlayer(ctx, id, messageID, payload []byte)` 不符而编译失败，改为新接口。只改夹具与文档，生产代码不变。
- nest-game 负载夹具把延迟拆成压测端与服务端两部分：新增 `Harness.AdmitLag`（计划→ticker 投递，发生器 10ms 节拍）、`Harness.ClientQueue`（投递→模拟客户端写出）、`Server.QueueWait` / `Server.Completion`（客户端写出→handler 开始 / Entity 释放）；Gate 请求负载多带写出时刻（18→26 字节）。原 `Completion` / `QueueWait` 与 P99 门槛不变，便于和历史样本比较。tailtrace 分段增加 `client`，压测端排队单独归类为 `client-queue(harness)`。字段说明见 [performance README](docs/performance/README.md)。
- `framework/cache` 两个真实 Redis 用例改用唯一前缀：`TestRefHMapBoundaryContractsRealRedis`（`roost:boundary:<场景>:{record:1}`，开头还先 DEL 这些固定键）与 `TestRefHMapUnknownWrite`（`roost:unknownwrite:<场景>:{session:1}`）用固定键名，两轮并行会互删数据。照 CI `service-redis` 变量组连跑两轮、`MONITOR` 求键名交集：修前 35 个、修后 0。改用 `redistest.Prefix` 后整组在共享隔离环境的 Redis 上实跑（持锁、只带 CI 的 Redis 变量组）：44 个包与 race 组通过，前后键名清单不变。
- 生成工程里需要真实依赖的用例挂到 `dataengine-env.sh test`（nightly fault-matrix job）：`scripts/test-dataengine-generated.sh` 与 `scripts/test-remote-generated.sh` 此前只被性能脚本（固定压测用例）和故障矩阵（固定 `ROOST_REMOTE_FAULT`、只跑 NestFlow）调用，DataEngine 三进程恢复 / 收尾 / 嵌套事务与 Remote 持久拒绝 / 收尾 / Mirror 汇总等功能用例没人跑；game-demo 模板的 `TestGuildIDsRealMongo*`（`ROOST_GUILD_IT_MONGO_URI` 无人设置）、`TestPurchaseDeliveryDurableWinner`（`ROOST_REVIEW_REDIS`）与 `codegen/internal/roost` 的 `TestGateGeneratedBusinessConsumer`（`ROOST_DATAENGINE_IT_NATS_URL`）到处跳过。新增 `scripts/test-demo-generated.sh`（当前生成器 `--skip-deps` 生成 game-demo、replace 指回本仓，门变量对到隔离环境），`mirror-local.sh test-core` 带私有集群再调一次。根包 `TestGeneratedProjectRealDependencyTestsHaveAnEntry` 表驱动钉住：每条这类用例被某个挂在 `environment_test` 里的脚本以 `-run` 选中，或在表里写明专门入口（性能脚本、`mirror-local.sh test`）；去掉挂载行、改窄 `-run` 时实测变红。私有根上按入口实跑全部通过（EXTERNAL-VERIFICATION）。
- `infra/network/etcd/driver` 的 `TestDiscoveryReregistersAfterUnexpectedLeaseLoss` 偶发 `lease id = 101, want 102`（v1.27.0 main 推送 CI 失败一次）：用例在 `registerOnce` 回调里发出“已重注册”信号，产品代码在回调返回后才写回新租约。改为限时等待新租约生效再断言；只改测试。
- nest-game 负载夹具新增可选长尾采集（默认关闭，`ROOST_NEST_GAME_TAIL=metrics|trace`）：每秒记录 runtime/metrics（GC 周期、STW 与调度延迟直方图、互斥等待、CPU 分类）与进程 rusage；`trace` 模式另开 Go flight recorder，业务 / heartbeat / Sync / Gate 完成事件或调度 tick 间隔超过阈值时，以 `trace.Log`（类别 `roost.tail`，带各分段耗时）写入 trace 并延迟保存前后窗口，可按间隔保存对照窗口。新增独立模块 `scripts/perf/tailtrace`（依赖 `golang.org/x/exp/trace`，不进根模块）做事后关联：给出富集比、长尾簇及其墙钟分钟相位；`scripts/perf/tailtrace/burst` 对单个 trace 做簇内与簇前对照。`scripts/perf/nest-game.sh` 在开启采集时自动运行分析。只改夹具与脚本，生产代码不变；开启后有观测开销，结果不与无采集样本的延迟数字混用。

### Sync：Lockstep 历史保留（D1）与 Drain 诊断（D3）

- `framework/sync/lockstep`（DESIGN-TODO D1，维护者 2026-10-15 决定方案 C，`a6376934`）：`MatchConfig.HistoryRetainFrames` 默认按 `DefaultHistoryRetainFrames` = 3600 帧自动保留（60Hz 60 秒 / 30Hz 120 秒），`Tick` 在发出本次追帧页后裁历史，hash 报告按 64 帧步长跟随；`RetainFullHistory`（-1）关闭，正值须 ≥ `MinHistoryRetainFrames`（= `ReplayHorizon` = 64）。越界追帧：`StartCatchup` / `SpectatorCatchup` / `HandleCommand(OpCatchup)` 立即返回 `*CatchupUnservableError`（`errors.Is ErrCatchupUnservable`，带 `From` / `Start`；原先接受请求、下一 Tick 才放弃），追帧途中被窗口越过时 `Tick` 返回同一错误；两种情况都经可靠通道发 C9 v1 追帧失败通知并计 `lockstep.catchup.unservable.total`。客户端：`FrameAssembler.Ingest` 返回 `*CatchupUnservableError`，`robot.LockstepBot` 终止；C# `LockstepAssembler` / `LockstepClient` 抛 `LockstepCatchupUnservableException` 并终止实例；不自动重同步，由业务踢出或开新局。修复：起点 0 原先绕过越界检查，裁剪后从 0 追帧得到一段有洞的帧流而无错误。`client/spec/packets.json` 新增 `catchup_unservable` 金样。**升级（未上线，不做兼容）**：长局默认只保留最近 3600 帧，需要整局回放的宿主自行复制持久化或配置 `RetainFullHistory`；下行新增 C9 通知，旧客户端会把它当坏包终止，客户端与服务端须同版本。
- `framework/sync/entitysync`（DESIGN-TODO D3，维护者 2026-10-15 决定方案 A，`b86a1286`）：`Manager.Drain` 在 ctx 超时 / 取消时返回 `*DrainStalledError`（`errors.Is` ctx 错误不变），列出前 8 项卡住条目（来源、subject、会话、最后一次暂缓或拒绝的原因、连续等待时长、最后错误）与总数；新增 `entitysync_drain_timeout_total`、`entitysync_drain_remaining_entries`。Drain 行为不变、不放弃条目。API 变化：`Manager.RegisterPolicy(apply, pending...)` 改为 `RegisterPolicy(entitysync.PolicyHooks{Apply, Pending, Stalls})`，`Stalls` 可选；Interest 报告未确认提交的排队事实与上界内被拒的订阅。

### 设计事项落实（DESIGN-TODO D2 / D4 / D5，维护者 2026-10-15 决定按推荐 A）

- D2 SyncBus 兜底：定位为默认可丢广播；需要最终一致的状态由业务做“序号缺口 / 版本落后 / 投递耗尽 → 拉快照整体替换”闭环。guide/04-sync §5 写明推荐写法，`framework/sync/syncbus/example_test.go` 的 `Example_reconcileAfterLoss` 是随包测试运行、核对输出的模板。框架级对账为下一阶段候选。只改文档与示例，行为不变。
- D4 schema 离线迁移：新增 [业务 schema 变更操作手册](docs/framework/SCHEMA-MIGRATION.md)。game-demo 模板新增 `db/migrations`（Player schema 1→2）、离线执行器（plan 不写；apply 先完整 dry-run 再逐份写备份并按 `_id`+`_version`+`_schema` 条件改写，`_version` 加 1、`_last_tx` 记 `schema-migration:<步骤>`；verify；rollback 只恢复仍是迁移写的版本）与 `cmd/schemamigrate`。`TestPlayerMigrationRealMongo` 挂进 `scripts/test-demo-generated.sh`，根包覆盖表同步。CODEGEN_REFERENCE 删去已不存在的生成 `Migrate` 说法。生成器支持（`roost add migration`）为候选。
- D5 静态 Player 跨机迁移：新增 [参考流程](docs/framework/PLAYER-MIGRATION.md)（搬的是 sid：拒绝新准入 → 正常停机 → WAL 排空 → 单实例锁释放 → 路由切换 → 新进程空 WAL 接管 → 失败回退，每步指到现有 API 与检查点）。game-demo 模板新增检查工具 `cmd/sidmove`（`wal-drained` / `singleton` / `players`）。本机同 sid 两个 game 进程演练（含崩溃与投影未排空场景）记录在该篇 §4。框架级迁移命令上线后评估。
- 生成工程变化：game-demo 多出 `db/migrations`、`cmd/schemamigrate`、`cmd/sidmove` 三处文件；不改框架 API、不改生成器最低 core 版本。

## [v1.27.0] - 2026-10-14

次版本：生成工程玩家接入目录改名（破坏性，需手工迁移）与 Remote WAL 级 Rejected 处理精简（删除三个仅供测试注入的导出 API）。运行时正式链路行为、wire / 存储格式不变；生成物最低 core 仍为 v1.26.0。

### 破坏性变化与升级要求

- 生成工程的玩家接入目录 `game/player_agent` 改名为 `game/playeraccess`，包名随之由 `player_agent` 改为 `playeraccess`：生成器常量 `protocol.PlayerAgentImportSuffix` → `PlayerAccessImportSuffix`，协议绑定、Controller 骨架、`internal/access/player`、demo 模板与文档里的 `player_agent.Context` / `ProtocolRegistry` / `Response` / `Middleware` 等随包名变为 `playeraccess.*`。只改名，类型、方法与派发行为不变；同一份声明改名前后生成的 game-demo 与 game 模板工程，除目录 / 包名 / import / 注释与文档文字外逐字节一致。**升级（未上线，不做兼容）**：`roost project sync` 只生成新目录、不删除旧目录，业务代码（`game/controllers/player` 等）也不会被改写，所以先手工执行 `git mv game/player_agent game/playeraccess`（连同其中业务自己加的文件），把 `.go` 文件里作为完整单词出现的 `player_agent` 一律改为 `playeraccess`（`grep -rlw --include='*.go' player_agent . | xargs perl -pi -e 's/\bplayer_agent\b/playeraccess/g'`：import 路径、import 别名、`player_agent.` 标识符，以及随目录挪走的业务文件的 `package player_agent` 子句；v1.26.x 生成的 game-demo 写的是带别名的 `player_agent "<module>/game/player_agent"`，只改路径和标识符会报 `undefined: playeraccess`），再 `roost project sync` 并重新生成。漏改时编译报 `wrong type for method HandleXxx ... have (*player_agent.Context ...) want (*playeraccess.Context ...)`。未启用 player access 的工程只有生成文档的文字变化。

### 精简

- Remote WAL 级 Rejected 处理（维护者 2026-10-14 选“直接精简”，`38b710a2`）：2026-10-13 移除“Remote 写 + lease fence”历史记录投影后，Durability 1/2/3 的正式链路不再产生 Remote Rejected（投影器写权威冲突是 `ErrProjectionConflict` fatal），只供测试注入 WAL 级拒绝的导出 API 删除：`remoteentity.MongoCommitter.RejectRemoteCommitsInTransaction`、`remoteentity.Backend.RejectRemoteCommitsInTransaction`、`remoteentity.Manager.RejectRemoteTransaction`（调用方改用 Durability 0 的真实拒绝路径构造测试）。正式链路行为不变：Durability 0 的明确拒绝与 finalizer 持久拒绝（`RejectUnresolvedRemoteCommits`）及其回滚、隔离、仅内存卸载、重载、交付 false 照旧。仅在不可达路径上收紧一处：strict / pipelined 的 `Commit` 失败一律带 `entity.ErrRemotePersistenceIndeterminate`，不再把 tracker 的 Rejected 原样回成判别表第 4 行（`nest.ErrRemotePartRejected`），自带 remoteentity 只有 memory 会落在第 4 行。无存储格式与协议变化。

## [v1.26.1] - 2026-10-14

补丁版：安全修复（toolchain go1.27.2、x/net v0.60.0）、go.work 加载冲突、两个 game-demo 模板缺陷与 CI 修复；运行时契约与生成物最低 core（v1.26.0）不变。

### 修复

- game-demo 账号 allocator（RV-20261014-01，`1ffb644f` 引入）：`account.key_prefix=roost:demo` 时计数键 `roost:demo:player_id` 恰好是退役键，第一次分配创建它后，重启或新副本把这份部署自己的计数器当旧数据拒绝，报错还建议删除它（照做会重发已有玩家 ID）。现在 BindRegistry 在任何 Redis 调用前把这个前缀作为配置错误拒绝、要求换前缀；分配时遇到退役键的报错改为先确认它不是另一份部署的当前计数器、再迁移，不再引导删除。拒绝旧计数键兼容的决定不变。**升级**：已经用 `roost:demo` 前缀运行的部署先停写，把该前缀下全部键（计数器在内）迁到新前缀；重新生成 game-demo 的 `internal/service/account/collaborators.go`。默认生成前缀 `roost:<项目名>:account` 不受影响。
- game-demo 机器人 `scene_watch` 读不到场景帧（`ba0dd7c2` 引入，2026-10-07 起 framework-compat 三个 demo 格全部 `error_rate = 1`）：RS v2 改造后场景经 `PushSyncPlayer` 以 Sync 标志发送原始帧字节、不再包 `EntitySyncPush` PB，robot session 对 Sync 包不做 PB 解码，而 loadtest 的捕获只认 PB 值，每一帧都被静默跳过，`scene_expect` 10 秒后报 “0 frames”。现在 `scene_watch` 按 Sync 标志直接读包体，同消息号却无 Sync 标志的推送让 watch 失败而不是跳过；新增生成工程回归 `cmd/loadtest/scene_watch_test.go`（真实编码的 Full 帧），本地按 brew 依赖起全套服务跑 6 个机器人通过。**升级**：重新生成 game-demo 的 `cmd/loadtest/main.go` 并加入 `cmd/loadtest/scene_watch_test.go`。

### 测试整理与门禁

- 需要真实依赖、却没有任何入口设置门变量的用例挂到既有入口并在根包 `integration_coverage_test.go` 钉住：`ROOST_REDIS_TEST_ADDR` 准入的 `infra/storage/redis/...`、`infra/storage/versionstore`、`framework/cache` 进 CI `service-redis` job（skip 守卫改为整词匹配变量名，避免隔离环境变量 `ROOST_DATAENGINE_IT_REDIS_ADDR` 的跳过误报）；不带标签、`ROOST_REVIEW_CLUSTER` 准入的 `wiring/activity`、`wiring/platform`、`wiring/rank`、`service/activity`、`infra/storage/versionstore` 进 `redis-cluster-suites.sh`；DataEngine 大积压恢复（`ROOST_DATAENGINE_IT_BACKLOG`）与 versionstore 的 Cluster 写入令牌用例进 `scripts/mirror-local.sh test-core` 私有环境（不进共享隔离环境，避免大写入负载干扰其他会话）。新增门禁 `TestCIRedisJobRunsEveryRedisTestAddressPackage`、`TestOptInRealDependencySuitesHaveAnEntry`，`TestRedisClusterScriptNamesEveryClusterKeyedSuite` 计入不带标签的包。
- integration 标签用例在本机真实依赖上补跑（v1.26.0 发布后，2026-10-14）：21 个包 186 个用例中 158 个 PASS、24 个由 2026-10-13 故障矩阵覆盖、4 个子进程入口按设计跳过，共享隔离环境组另跑 `-race` 无 data race。`wiring/dataengine` 的 `TestRealDataEngineLargeBacklogRecovery`（只在 `ROOST_DATAENGINE_IT_BACKLOG=1` 时运行）沿用“先 Close 再 Flush”的旧夹具，在现行契约下失败；改用 `ManualReplay`，产品行为不变。
- 真实 Redis 用例结束时删掉自己写的键（维护者 2026-10-14 批准）：按 CI `service-redis` job 原样跑一轮后私有 Redis 上剩 2046 个键（整组 1237、race 组 809），来自 `service/mail`、`service/activity`、`service/account`、`service/platform`、`service/session`、`service/directory`、`service/chat` 与 `infra/storage/versionstore` 测试辅助只生成唯一前缀不清理（versionstore 那条删错了键名）。新增测试辅助包 `infra/storage/redis/redistest`（`Prefix` / `Cleanup`：按本测试唯一前缀 SCAN + DEL，Cluster 逐主节点，不 FLUSH，清理失败只记日志），上述辅助与原有四处手写清理（`service/mail`、`wiring/integration` 的 `deleteKeysUnder`，`service/chat`、`service/account` 的 revn06 前缀清理）改用它；修后同一组残留为 0。CI `service-redis` job 末尾新增“no Redis keys left behind”一步要求 Redis 为空，根包 `TestCIRedisJobRefusesKeysLeftBehind` 钉住它在全部 go test 步骤之后；`redis-cluster-suites.sh` 加入 `redistest` 包（Cluster 清理自测）。只改测试与测试辅助，产品代码不变。

### CI 与构建

- 安全：`go.mod` 增加 `toolchain go1.27.2`（go 指令仍为 1.27.0），`golang.org/x/net` 升到 v0.60.0。go1.27.0 标准库的 GO-2026-6599…6617 与 x/net v0.58.0 的 GO-2026-6617 等使 CI `govulncheck` 失败；`GOTOOLCHAIN=auto`（Go 与 setup-go 的默认）时自动使用 go1.27.2。生成工程的 go.mod 同样带 `toolchain go1.27.2`（生成工程自己的 CI 也跑 govulncheck），`TestGeneratedGoVersionMatchesTheGeneratorsOwn` 钉住两处一致。已有工程可手工加这一行。
- CI `windows-compatibility` 只验证编译与 CLI 兼容（维护者 2026-10-14）：`go build`、`go vet`、`go test -run '^$'`（编译全部测试不执行）与 roost CLI 生成工程冒烟，不再跑完整 `go test`；原因（文件锁、日志轮转、CRLF 使 gofmt / kitconfig 门禁失真）行。支持保证范围仍是 macOS / Linux。
- roost-core 放进任何 go.work 都报 `ambiguous import`（demo-publish 按源码 HEAD 生成 demo 时失败）：工作区模式加载完整模块图，kcp-go 依赖的 `github.com/tjfoc/gmsm` v1.4.1（go 1.14，不剪枝）经 grpc v1.31.0 把 2019 年拆分前的 `google.golang.org/genproto` 带进来，与 grpc / etcd 使用的 `genproto/googleapis/{api,rpc}` 同时提供同一个包。core 的 go.mod 现在要求拆分后的 genproto（与 googleapis/{api,rpc} 同一提交，由根包测试文件的空白 import 维持），新增门禁 `TestModuleLoadsInsideAWorkspace`；framework-compat source-head 与 `codegen/scripts/source-head-check.sh` 里替工作区 `go get google.golang.org/genproto@latest` 的绕法删除。go.sum 只增两行，构建所选版本除 genproto 外不变。
- CI `upgrade-compat`（v1.25.0 工程升级）按 v1.26.0 升级要求补齐手工步骤：除删 `versions.kit` 外，从 `features` 删 `event`、删遗留 `framework/event/` 与 `*_event_gen.go`，并检查 roost.yaml 不再留有退役条目；此前在 `validate upgraded manifest: unknown feature "event"` 失败。升级说明本身已含这些步骤，未改。默认 v1.25.0 工程不含其他退役写法；v1.25.0 game-demo 工程另需升级要求里“改代码”一类（Lockstep `Room` → `Match`、`NestOptionWithWorkerPools` 三池），已本地核对。
- CI `nightly-gapmap` 自 2026-10-06 起每晚 exit 143（“runner has received a shutdown signal”，失败在第 1～105 分钟不等，不是 180 分钟超时）：取样器中和 `gameplay/actionflow` 延后队列的 runaway / 步数上限守卫（`action_runner.go` 两处，10-05/06 引入）后，测试每秒涨约 350 MB，几十秒吃满 runner 内存，OOM 连带 runner。取样器现在用 `go test -exec 'prlimit --as=6GiB --'` 只给测试二进制设地址空间上限（`GAPMAP_TEST_AS_BYTES` 可调，0 关闭；无 prlimit 的 macOS 不设并提示），失控的那次以 out of memory 失败、记为 red；workflow 增加可选输入 `packages` 只取样指定包。

## [v1.26.0] - 2026-10-13

### 升级要求速查

未上线，以下变化都不做旧数据 / 旧进程兼容，细节在各分组的条目里：

- **先用旧程序落库并清理旧数据，再起新版本**：Remote 快照 checksum 旧形态、WAL 中“Remote 写 + lease fence”历史记录（须先排空 WAL）、account 旧账号 ID / 无建角计划的 slot / 无 `CreationID` 的角色、activity 无计划的开窗条目、rank 逗号分隔的 `:applied` 账本、mail 无窗口的已结算 claim、Remote 控制库事务集合的旧 TTL 索引（清空集合或先删旧索引）、game-demo 的旧计数键 `roost:demo:player_id`（迁到 `<account.key_prefix>:player_id` 后删除）。
- **先停旧进程再起新进程**：Remote 快照副本拒绝无版本删除与无发布时刻的更新；SyncBusMod 缺省前缀改为 `roost.sync`（JetStream 全新部署或显式配置旧名）。
- **手工改工程后 `roost project sync`**：roost.yaml 删 `versions.kit/skill/service/codegen`、`sync` / `room` → `syncbus`、`replication-*` → `nettransport-*`、从 `features` 删 `event` 并删掉遗留的 `framework/event/` 与 `*_event_gen.go`；源码 `//cube:` → `//roost:`；cfggen `objects:` → `globals:`；删除 v1 `_manifest.json`；shell 部署旧 release 需全新安装。
- **改代码并重新生成**：Nest 三池 API / 配置 / 监控改名（无别名，迁移表见 docs/framework/NEST-AWAIT.md）；Sync 命名 `RoomID` → `StreamID`、Lockstep `Room` → `Match`；删除的导出 API 的调用方改用现行入口；player_agent 模板修复需重新生成。
- **按文本匹配的工具同步**：`wiring mod` 错误文本、`actionflow:` 错误前缀、skill 求值上下文诊断说明、Client 准入错误文本。

### 新增与改进

- Nest 增加按 Entity Kind 选择的长业务池；长短业务与 I/O 共用 ID tails。新增 `Await(work, resume)` 和可选 `WithResumeTargets`，支持无回滚 memory handler 的锁外查询与匿名恢复。Cast 拒绝未声明目标；长短业务池禁止同步等待，I/O 禁止 Guard。新增 `nest.long` 配置和实体生成标记 `businessPool=long`，使用及迁移见 docs/framework/NEST-AWAIT.md。
- Nest 执行池统一为 short/long/io：配置、Stats、指标标签、fctx 身份和生成 Sender 同步迁移；唯一配置 option 为 `NestOptionWithWorkerPools(short, long, io)`，强制准备使用 `SendOptionIO`，不保留旧别名。补齐 statslog 与健康队列汇总遗漏的 long 池，调度和 ID tail 语义不变；迁移表见 docs/framework/NEST-AWAIT.md。
- Nest 消息热路径减少分组展开、上下文和锁/快照临时分配；相同前驱只登记一条依赖边，不改变 ID tail、三池及 Guard/事务契约。六项局部优化的同机矩阵与延期候选见 docs/performance/NEST-HOT-PATH-20261013.md。
- Nest Msg 按职责整理字段和中文契约，保留所有提交/重排状态；多目标入口接管标准化切片，分组目标共用有容量边界的连续存储。单目标和业务参数顺序不变，多组分配收益及单组耗时代价见 docs/framework/NEST-AWAIT.md。
- Nest保留ID tail调度，紧凑排列job字段并以队列单调原点偏移存储排队时刻；本机job由160降至120字节，实测每请求减少32 B/op，业务CPU档吞吐基本不变。
- Nest 慢请求自动诊断移除全进程抓栈，保留200ms慢请求检测、消息详情、耗时与5秒限频；避免诊断STW放大Gate超时。全栈由运维显式采集，证据见 docs/performance/REVIEW-20261012.md。
- 新增 Nest 单 ID 共享调度与固定 worker 分片的独立 benchmark，覆盖空 handler、1ms/200ms CPU/等待、慢任务混合及热点/碰撞；只增加测试和性能文档，不改生产调度策略。
- Sync OnChange 新增固定合批窗口 `OnChangeBatchWindow` / `sync.entity.on_change_batch_window`，默认 0 保持原行为；支持配置显式关闭和最终 Configure 覆盖，周期与停机仍可提前 Flush。
- Sync 新增 `Interest.QueueRelationDelta`，按变化成员提交关系增量，复用提交确认、回滚、同 ID 顺序和发布屏障；底层 `RelationSource.ApplyDelta` 原子维护正反索引。移除优先、退出事实改写与重建隔离已覆盖回归，接入方式见 docs/framework/guide/04-sync.md。
- Sync 命名按职责收敛：帧元数据 `RoomID` / C# `RoomId` 改为 `StreamID` / `StreamId`；Lockstep `Room`、`RoomConfig`、`NewRoom` 和对应错误改为 `Match` 系列；AOICluster 内部统一使用 area。源码 API 不保留旧别名，消费者须更新并重新生成；帧二进制格式、指标与业务行为不变。新增玩家协议处理教程，见 docs/framework/PLAYER-ACCESS.md。
- Sync Relation 为不超过 1024 个输入成员的重复 Set 复用有界候选表，关系变化时移交所有权，大集合保留锁外构表；补集合模型、并发生命周期和规模基准。重复 Set 分配降低，退出重加档约 5% 的实测耗时代价见 docs/framework/SYNC-OPTIMIZATION.md。
- Sync AOI 在候选排序前排除自身和半径外实体，满额且剩余候选无法替换时提前结束扫描；保留等距选择与事件顺序。修复合法负数 ID 无法被满额淘汰的问题，补优化前算法对照与同机基准，详见 docs/framework/SYNC-OPTIMIZATION.md。
- Sync 第二批优化：AOI 按空间/额外覆盖变化分类重算，并复用有上限的串行/worker 工作区；Flush 复用编码临时结构，发送字节仍独立。补齐批量移动、集中布局、覆盖切换基准和事件/载荷所有权回归。修正统计回归中两次采样跨时钟刻度的误报，详见 docs/framework/SYNC-OPTIMIZATION.md。
- Sync 减少 Flush 修订表分配、AOI 全观察者事件扫描和 Lockstep 每帧名单排序；Relation 增加退出反向索引。契约、内存代价与同机基准见 docs/framework/SYNC-OPTIMIZATION.md。
- Lockstep 历史裁剪清除旧引用后复用连续窗口，避免逐帧复制整段历史；修复超大 ReadRange 长度及 FrameID 上界裁剪溢出。补一小时逻辑帧、hash 裁剪和滚动追帧验证，结果及使用边界见 docs/framework/SYNC-OPTIMIZATION.md。
- player access 工程在生成协议时自动补齐 Controller 业务骨架，参数为 player_agent.Context 与 PB 请求；已有业务不覆盖，支持事务生成和缺失检查。说明主动回包与返回响应的使用边界。

### 移除旧兼容（行为变化与升级要求）

- **移除旧格式兼容**（维护者 2026-10-13："兼容代码一起删"；项目未上线，不兼容旧数据 / 旧进程）。旧形态现在被明确拒绝而不是被读取或升级；**升级要求：先用旧程序完成落库并清理旧数据，再起新版本**。各项：
  - Remote 快照 `checksum`：只读 8 字节 Binary 形态，旧版本写下的 BSON 数字形态（int32 / int64 / double）以及 null / undefined 报 `remote checksum has unexpected BSON type`（现行写入全部经 `MarshalBSONValue`，不会写出这些形态；缺字段解为 0，由信封校验按 checksum mismatch 拒绝）。
  - 历史 WAL 中“Remote 写 + lease fence”混合记录：不再投影为 Remote Rejected 并卸载重载（RR-20260926-19 的历史路径）。投影器遇到它以 `engine.ErrRetiredRemoteLeaseFenceRecord` fatal，不写库、不推进 checkpoint，WAL 原样保留；准入处的 `ErrRemoteLeaseFenceUnsupported` 与原生 saga 步骤的 lease fence 不变。**升级前须用旧版本排空 WAL。**
  - account：删除登录时回查未转义渠道的旧账号 ID（旧记录不再被沿用，登录得到转义后的 ID；同 ID 存量账号身份不符仍报 `ErrIdentityInvalid`）；缺建角计划的 slot（含有角色但无计划的“旧已发布”形态）统一归为 malformed，建角报 `ErrConflict`、`ResolvePendingCreation` 报 `ErrNotResolvable`；缺 `CreationID` 的角色不可选、不可校验会话、不可改资料（`ErrConflict`）。**升级前须清理旧账号 / slot / 角色数据。**
  - activity：没有计划（Intent）的开窗条目不再在 grace 后回收、同 key Open 也不再为它补计划——归为畸形条目（同 key Open 报 `ErrConflict`，sweep 跳过并上报、名额保留，`MalformedWindowEntries` 列出，运维移除）；超过 `MaxPendingActivities` 的窗口不再按 `ScanAfter` 游标轮转扫描，sweep 在任何读之前报 `ErrConflict`；`Window.ScanAfter` 字段与 `sweep.opening_legacy_reclaimed` 计数删除。**升级前须排空旧版本的开窗条目。**
  - rank：请求账本只读 `:applied_v2` 的 JSON 环；旧版本的逗号分隔 `:applied` 账本不再读取与升级，带着它的 owner 提交 / 查名次报错（"retired comma format"），不当成空账本。**升级前须清除旧 `:applied` 字段。** 同时删除弃用别名 `rank.ErrConflictSentinel`，调用方改用 `rank.ErrConflict`。
  - mail：现行信封必须有过期时间，已结算 claim 都带窗口；不再按条数淘汰无窗口的旧已结算 claim——它被保留，超出上限时投递以 `ErrClaimHistoryFull` 拒绝，交运维处理。“未读不可淘汰”与 RequestID 去重不变。**升级前须清理旧邮箱中无窗口的已结算 claim。**
  - game-demo 模板（account 的 player id 分配器）：不再从旧的固定计数键 `roost:demo:player_id` 接着数（原先新键 `<account.key_prefix>:player_id` 不存在时以 SETNX 取旧值作起点）。旧键仍存在时每次分配都明确拒绝（`retired counter key roost:demo:player_id is still present and no longer read`），不写任何键，也不会从 0 重数而重发旧 id。**升级要求**：已生成工程的 `internal/service/account/collaborators.go` 是应用自有文件，不会被 sync 覆盖，需要按当前模板手工更新；部署前若 `<account.key_prefix>:player_id` 不存在，先把它设为旧键的值，再删除旧键（或清掉该部署的 account 数据）。
  - Remote 快照副本：不带版本（`version <= 0`）的删除消息不再按"无版本删除"应用，与其他畸形消息一样被拒绝（`remote_entity: snapshot delete message has no version`，传输层记 handler 错误）；删除一律携带版本（7afc4c63）。**升级要求：先停旧进程再起新进程**，不让旧发布者与新副本混跑。
  - Remote 控制库事务集合：只建当前的 `expires_at_ttl` TTL 索引，不再识别并替换旧名 / 旧键的 TTL 索引（d71aa7ac）。**升级要求：清空 Remote 控制库的事务集合，或先手工删除旧的 `created_at_ttl` 索引**——它若建在 `expires_at` 上，新索引同键不同名，启动建索引报冲突；若是更早按 `created_at` 过期的形态，不会报错，但会删掉未发布的提交。
  - Remote 快照副本：不带发布时刻（`published_at`）的快照更新不再按"旧发布者"放行，与其他畸形消息一样被拒绝（`remote_entity: snapshot update message has no publish time`）——没有发布时刻就无法判断它是否是比共享 L2 担保窗口更老的重放。现行发布者的更新与删除都带发布时刻。**升级要求：先停旧进程再起新进程。**
- 移除旧兼容（生成器）（维护者 2026-10-13 批准清单"按推荐处理"；项目未上线，不兼容旧工程）。旧形态现在被明确拒绝或不再处理，而不是被读取或自动迁移：
  - roost.yaml 不再把改名前的 mod 名（`sync`、`room`）与 feature 名（`replication-quic` / `replication-kcp` / `replication-udp`）改写成新名，它们和其他未知名一样被 Validate 点名拒绝。`roost help replication`、生成器文档、release / framework-compat 工作流与 source-head-check 脚本同步改用新名。
  - 三仓合一迁移工具整套删除：`roost project upgrade --consolidate`、依赖解析前的自动 consolidation、`codegen/internal/roost/migration/consolidation_imports.yaml`，以及 `project new -roost-skill-version / -roost-service-version`、`project upgrade -skill / -service / --consolidate`（现在按未知 flag 报错）。合仓前的工程（仍 require roost-skill / roost-service / roost-kit / roost-codegen 或 import 旧包路径）不再能自动升级，按当前模板重新生成或人工迁移；upgrade-compat 工作流改为从已发布的 roost-core v1.25.0 生成器起步。
  - roost.yaml 的 `versions.kit`、`versions.skill`、`versions.service`、`versions.codegen` 不再解码，`VersionSpec` 只剩 `core`：出现即在加载时（普通加载与 `project upgrade` 一致）报 `versions.<key> (...) is retired and no longer read: ...; delete the line by hand`；`project upgrade` 不再自动删除 `versions.codegen`。`project new -roost-kit-version` 与 `project upgrade -kit` 删除；kit 下限 v1.14.8 和基于 kit 的两条检查（nettransport 要求 kit >= v1.1.0、saga 要求 core / kit >= v1.4.0）删除——它们只是最低版本，已被 `versions.core` 下限 v1.25.0 覆盖。生成的 roost.yaml、Makefile `project-upgrade`、依赖更新工作流与文档不再写 kit。
  - 生成的 shell 部署（`install.sh` / `rollback.sh`）不再兼容逐 release 记录 unit 之前装的 release：删除为它补记 unit 的 `record_unit` 与“未记录就沿用已安装 unit”的回退；当前 release 或回退目标在 `$APP_ROOT/units/` 下没有 unit 时，脚本在建 release、停服务、切 current 之前拒绝，并提示停服务、删除旧 `current` 与 `releases` 后全新安装。
  - `//cube:` 标记前缀不再读取：`roost generate` 发现生产源码仍用它时在运行任何生成器之前失败并列出文件，要求改为 `//roost:`；doctor 也不再把它当作标记。
  - cfggen meta 删除 `globals` 的旧别名 `objects`：严格解码按未知字段拒绝。
  - tablegen `_manifest.json` 只读 v2：v1（无归属记录）在转换与 `roost generate` 的 config-data 判断中报 `table manifest ... is version 1, which is no longer read`，并给出一次性清理办法；其它版本（含缺 version）报 unsupported。删除"v1 遇未认领 JSON 逐个报错、先移出再升级"的旧路径。
  - `project sync` 不再清理旧 Kubernetes base 位置（`deploy/k8s/` 顶层的旧 base 文件），它们按普通应用文件对待、保留不动。
  - 停机配置：不再识别 RR-20260926-66 之前的生成器写的 `shutdown:` 块和旧部署模板里的宽限期写法（install.sh 的 `TimeoutStopSec=`、run.sh 的旧等待循环）。这些块一律按手改处理，sync 不改写，doctor 不再从旧模板读宽限期；当前生成块随 Mod 刷新的维护不变。
  - 核实后不属于旧兼容、行为不变：不写 target 的 `//roost:nest` 按参数类型推断锁目标是现行便捷写法（仅改名为 isInferredGroup / isInferredEntity）；frameworkdeps 没有专门的 `/skillv2` 迁移代码，只删除了相关说明与回归。
  - **升级要求**：手工编辑 roost.yaml——删除 `versions.kit` / `versions.skill` / `versions.service` / `versions.codegen`，把 `sync` / `room` 改为 `syncbus`、`replication-*` 改为 `nettransport-*`；源码里的 `//cube:` 改为 `//roost:`；cfggen meta 的 `objects:` 改为 `globals:`；删除 v1 `configs/data/_manifest.json` 与旧生成器留下、meta 已不存在的 JSON（手写 JSON 保留）；然后运行 `roost project sync`。`deploy/k8s/` 顶层旧 base 文件与旧格式的停机块 / 部署模板请人工删除或按当前模板重新生成。shell 部署的实例若有 release 是旧 `install.sh` 装的（`$APP_ROOT/units/` 下没有它的 unit），先停服务、删除 `$APP_ROOT/current` 与 `$APP_ROOT/releases`，再用新 `install.sh` 全新安装。
  - 仓库：删除三仓合一的一次性搬迁脚本 `scripts/consolidation/`；ci / upgrade-compat / framework-compat / security 工作流的 push 触发分支只留 `main`（去掉不存在的 `master` 与已合入的 `consolidation-v3`）。
- 移除旧兼容（wiring / syncbus）：
  - SyncBusMod 未配置 `syncbus.prefix` 时的缺省由 room 时代的 `roost.room` 改为 `roost.sync`（与驱动缺省、生成配置一致）；删除 `roost.room → ROOST_SYNC` 的流名特例映射，JetStream 流名一律显式 `syncbus.stream` 优先、否则由 prefix 推出（`roost.sync` → `ROOST_SYNC`，`roost.room` → `ROOST_ROOM`）。配置声明 default 与 kitconfig 快照同步；生成的配置一直写 `prefix: roost.sync`，不受影响。**升级要求**：没写 `syncbus.prefix` 的部署主题从 `roost.room.*` 变为 `roost.sync.*`，新旧进程不能混跑——先停旧再起新；JetStream 部署需全新部署（清掉旧 `ROOST_SYNC` 流后再起），或显式配置旧名 `syncbus.prefix: roost.room` 加 `syncbus.stream: ROOST_SYNC` 沿用旧主题与 durable 游标。显式写了 `prefix: roost.room` 而没写 `stream` 的部署，新推出的 `ROOST_ROOM` 与旧 `ROOST_SYNC` 的 subjects 重叠，启动明确失败，需补 `syncbus.stream: ROOST_SYNC` 或全新部署。
  - 停机：删除 JetStream 总线不限时的 `Stop()`；`framework/sync/syncbus/driver` 新增 `Bus`（`ISyncBus` + `StopWithContext`），普通 NATS 总线补 `StopWithContext`（无可等待资源，返回 nil），两种驱动编译期断言实现它；SyncBusMod 的总线字段收紧为 `driver.Bus`，停机契约由编译期保证，不再运行期类型断言、也没有旧 `Stop()` 回退。直接调用 `Stop()` 的代码改用 `StopWithContext(ctx)`。无配置或数据变化。
  - NatsMod 停止直接调用 `*bus.Bus` 的 `StopWithContext`：删除对它的运行期接口断言和不可达的不限时 `Stop()` 回退，停机契约由具体类型在编译期保证，行为不变。

### 删除的功能与导出 API

- 删除从未生效的实体事件链（维护者 2026-10-13 批准"按推荐处理"）：`EntityBase` 的事件总线字段与 `EventBus()` / `SubEvent` / `PubEvent`、整个 `framework/event` 包（只为它存在）、eventgen 生成器（`codegen/cmd/eventgen`、`codegen/internal/eventgen`、`roost generate` 的 event 步骤、`roost add event`、`make new-event`、`roost help eventgen`）以及 roost.yaml 的 `event` feature（不再是默认 feature；写了按未知 feature 拒绝）。该功能从未生效：总线从未被设置（`SubEvent` 恒为空操作），全仓没有 `PubEvent` 调用。**升级要求**：从 roost.yaml 的 `features` 删掉 `event`；删掉业务工程里遗留的 `framework/event/`（含 `def/` 与 `event_def_gen.go` / `event_type_gen.go` / `event_type_impl_gen.go`）、各接收者的 `*_event_gen.go` 与 `DealEventXxx` / `SubEvent` 调用。
- 删除仓内无引用的导出 API（维护者 2026-10-13 批准"按推荐处理"；build、vet、`-tags integration` vet 均通过，外部调用方需改用现行入口），涉及包：`framework/nest`、`framework/nestwal`（`JetStreamEffectPublisher` 删除，`EffectEnvelope` 保留并移到 `effect_envelope.go`）、`framework/entity`（`ResetEntityRegistryForTest` 按维护者 09-27 决定保留为导出，未删除）、`framework/saga`（`SubscribeStep`）、`framework/cache`、`framework/configdata`、`framework/dataengine`（`Tracker.CommitSync` / `RollbackSync`）、`framework/sync/entitysync/policy`、`framework/sync/nettransport`、`infra/base/fctx`、`infra/base/goroutine`、`infra/base/safemap`、`infra/network/bus`、`infra/network/etcd`、`infra/network/servicerpc`、`infra/observe/admin`、`infra/observe/log`（`NewELog` 不再接受 option，`WithLevel` / `*f` 格式化方法删除）、`infra/storage/redis`；逐项清单见 5f719bef、d30f41fd、27313740、cd67e9d3。
- 删除 gameplay 里仓内无引用的导出符号（维护者 2026-10-13 批准"无引用导出符号删除"，按推荐）：skill 的 `InspectAbilityControls` / `InspectCombatSemantics` / `InspectEventPlans` / `InspectOwnedEntities` / `InspectStatusOperations` / `InspectTemporalProfiles` 及其仅为它们存在的结果类型（`AbilityControlView`、`CombatSemanticView`、`DamageSemanticView`、`EventPlanView`、`OwnedEntityView`、`StatusOperationView`、`TemporalProfileView`），`Runtime.RuntimeEventDropped`（计数仍见 `RetentionStats().RuntimeEventsDropped`），`Selection.ElementType` / `Positions`，`StateHandle.IsShared`，`SpawnTemplateView`，从不产生的 `DiagnosticVisualNotDeployed` 与 `ExpectedFailureResourceUnavailable`，已弃用的 `SpawnScopePhase` / `SpawnScopeCast`；combatcomponent `CombatComponent.HasBuffTag`；actionflow `ErrReentrantMutation`（任何 runner 都早已不再返回它）；ai `NowTicks`。仍引用它们的外部代码需改写（`NowTicks` 直接读 `ctx.NowTick`）。docs/skill 里作为公开能力介绍的 `DefaultCatalog`、`Metrics.Bounded`、`Runtime.CaptureExternalState`、`Coordinator.ReconcilePending`、`CombatComponent.SetAttributeBounds` 与 skillcompose 包文档推荐的 `DeriveContractPromptView` 保留。

### 修复

- 故障矩阵与 Remote / DataEngine / Saga 性能脚本改用包重组后的路径（`kit/scripts/integration` → `wiring/scripts/integration`，env 记录的源码清单改为 `framework/`、`infra/` 下的现行路径）；原脚本在 `set -euo pipefail` 下第一步就退出（8731576b）。`nest.unload_resync` 配置 help、`roost project new -mods` 说明与若干注释里指向已删除 USER_GUIDE / Kit 的文字改为现行文档。
- Nest：`completionPump.stop` 一次超时返回后，重试的 stop 仍等待完成队列排空与 worker 池停止（以前第二次调用直接返回，排空未完成就继续停机），与三步停机契约一致（f8af5afc）。
- 修复日志帧号恒为 0：删除从未推进的 Nest 包级帧计数 `nest.CurTick`；不在 Nest 请求上下文里的日志行改为取运行中 Nest Ticker 的帧号（App 经新能力 `app.ModLogFrame` 提供 `*app.LogFrame`，Nest Mod 在 Provide 时接上 `NestMgr.CurrentTick`）。请求内日志仍由 fctx 带帧号；进程里没有 Nest 时为 0。
- Nest：Client 准入错误只归一化一次，队列满等错误文本不再重复同一段（e161459b）。
- Entity：组件依赖拓扑排序在入度为 0 的候选里按组件类型排序，同一组注册得到确定的初始化顺序（以前随 map 遍历变化）（d610a1b6）。
- 修复 player_agent 将 typed nil 响应误当非空的问题：Controller 手动回包后返回 nil 不再触发额外的自动编码/响应；已有业务工程需同步生成模板后重新生成。
- Nest 的 Sync 合批窗口存在性改由 `app.LoadConfigWithPresence` 在声明解码时返回，保留缺省与显式 0 的区别，消除 Mod 直接读取 Viper；不改变配置格式或放宽声明检查。
- 修复 codegen 配置快照遗漏 `sync.entity.on_change_batch_window`：重新生成 `kitconfig_gen.go`，使配置一致性检查通过，doctor 不再把框架合批参数误计为业务字段。
- 修复调度 benchmark 的裸整数 ID 被三池路由识别为其他 Kind 的问题：使用正式短业务 EntityID，分片对照按 UniqueID 保持原负载分布，补完整 ID 周期的路由与分布回归；不改变生产准入策略。
- 修复on_change合批测试绕过Guard提交门导致的偶发无脏数据错误：测试通过正式加锁、冻结、确认与释放流程提交，保留帧数/版本/内容断言；生产同步逻辑不变。
- 生成器错误文本 `unknown kit mod %q` / `kit mod dependency cycle at %q` 改为 `unknown wiring mod %q` / `wiring mod dependency cycle at %q`（Mod 现在在 `wiring/` 下）；按旧文本匹配错误的脚本需同步。
- `entity.ErrColdLoadInLogic` 的文本改为指向 `SendOptionIO`，remote_entity 延后提交工作被拒的告警把 fast pool 改为 business pool；`errors.Is` 不受影响，按文本匹配的日志查询需同步。
- actionflow 的错误前缀由旧包名 `taskflow:` 改为 `actionflow:`（17 个导出错误值与全部格式化错误）；`errors.Is` 判断不受影响，按文本匹配的日志查询需同步。
- skill 求值上下文表的说明（编译诊断原样带出）去掉过程编号（RR-20261005-NC-220/224/280/281/282、O28、O33～O36），改为描述原因与替代写法；诊断码与诊断位置不变。按旧文本匹配诊断的工具需同步。

### 可读性整理

- 生成器模板、game-demo 模板与 wiring 配置 help 去掉过程代号、旧设计文档引用与 roost-kit / kit 旧路径，重新生成 `*_gen.go`、golden 与 kitconfig 快照；生成代码只差注释与 help / 消息文本。
- 整理近期同步热路径可读性：Relation复用正反关系更新中的重复操作，合批定时器和历史容量使用明确名称，补充视图、工作区及慢日志生命周期注释；不改锁边界、同步策略和协议。
- 将 dispatchQueue 的 short / io 通道（当时称快慢通道）并列数组聚合为一个 dispatchLane 数组，明确字段归属；共享锁、跨通道 ID 顺序、容量和生命周期保持原契约。

### 测试整理与门禁

- 全仓测试按有用价值整理（2026-10-13）：Git 跟踪的测试文件 1427 → 711、约 23.5 万 → 22.6 万行；零散 promises / RR / Bugfix 命名文件按功能主题合并，测试名与头注释改写为当前承诺（过程只留一行“历史”）。删除或并入约 60 个“同入口、同断言”的重复用例，每条都先把独有断言并入保留用例；并发、恢复、协议、状态机回归与结构守卫全部保留。各包语句覆盖率不变（个别计时分支的跑间波动除外），全仓 test / race / 门禁通过。
- 全仓按功能主题合并202份零散测试为80份，净减少122份；4687个测试/基准/示例/fuzz入口及全部测试声明语法保持一致，更新对应实现文档引用。
- Nest显式构造job目标存储，移除可变输出缓冲区接口；整理生成器签名/handler回归和Saga行为测试，删除历史符号扫描及内部组织门禁，改善生成handler局部命名与中文说明。
- 新增根包门禁 `TestTrackedGoFilesAreGofmtClean`：git 跟踪（及未忽略的新增）全部 `.go` 文件须 gofmt 无差异，失败时列出文件；全仓已先统一 gofmt 一次（dce4be5b）。

### 文档

- 整理根目录契约到docs/framework，性能报告与随仓样本归docs/performance；移除过时生产清单与历史评估的现行入口，保留固定提交追溯，合并重复gitignore规则。
- 文档按当前代码收敛（2026-10-13）：codegen 的 README / 命令与标记参考 / 项目生成器 / impl/12 按职责去重，去掉已删除的 event feature、旧 mod / feature 名与 kit 说法；回复错误判别表从已删除的 USER_GUIDE 按现行错误值重写进 docs/framework/guide/02-nest-entity.md §6；旧池名（快池 / 慢池）改为 short / long / io；docs/skill 章节标题去掉过程编号；demo/README.md 收为上手入口，功能说明拆到 demo/WALKTHROUGH.md；文档首页、模块目录与文档清单重写。只改文档与注释，不改代码行为。

## [v1.25.0] - 2026-10-09

- 按Framework/Infra/Gameplay/Service/Wiring收敛目录；移除旧kit路径与领域alias，消费者需要重新生成、修改导入并编译。
- 独立Gate/Game使用Core NATS与MessagePack；接入正式Nest、Sync、Lockstep和广播，补齐身份隔离、有界准入、停机重试与TCP关闭。
- Interest采用Block AOI，支持唯一物理位置、多块被观察、手写空间组件与提交发布屏障；Nest默认共享等待容量65536。
- 生成器最低core提升到v1.25.0。没有新增旧格式兼容或自动数据迁移。
- 常规15分钟负载通过；10Hz/5%重档在802.919秒Gate准入耗尽、随后Nest队列满，最终值校验失败。维护者明确接受此已知限制先发布，重档验收仍是失败，后续分析根因。
- 发布说明与验收记录。

## [v1.24.1] — 文档维护

- 整理 15 组模块设计 / 实现文档，补全源码和测试入口。
- 移除docs中的开发AI资料、轮次流水账和中间方案；历史证据使用固定Git提交访问。
- 对齐v1.24.0现行API、格式、服务归属和验收边界；运行时、协议和数据格式无变化。
- 详细清单与核对结果见[文档入口](docs/README.md)。

## [v1.24.0] - 2026-10-08

稳定版验收：Remote 80 TPS连续1h、Nest普通业务与heartbeat四组负载、on_change P99≤50ms均满足本轮业务指标；pretag与真实资源故障矩阵21/21通过。Sync偶发长尾及Saga全补偿20/s饱和如实保留，范围。

### 撤销 DAO 自动迁移与旧兴趣发布端兼容（2026-10-08）

- DAO 加载只接受当前 schema；删除 MigrationRunner、DAORegistry、生成 Migrate 与迁移投影特例。NewEntityRepository 移除 migration 参数，持久 DAO 必须声明 SchemaVersion。
- Remote 兴趣发布与接收要求非零代际与完整身份，无 payload Delete 明确拒绝；旧发布端不兼容。
- 正式生成工程需重生成；先停旧再起新，旧程序先落库不等于新程序可读取不同 schema。框架不自动清库或转换。详见说明与验收。

### 三大模块旧兼容清理（2026-10-08）

- Nest 只保留快慢池配置和统计，旧 worker/remote options 与配置键移除；生成 sender 统一 SendOptionSlow。
- Sync 内容捕获统一 PrepareViews（空列表无默认视图），生成 Entity 只接受 subjectPacker；旧 API/标记需更新。
- DataEngine 批量 Store 统一多 DAO 与持久幂等契约；Remote participant 必须按事务局部变更判断，删除 DAO dirty 兼容回退。
- 未改变 WAL/Mongo/Sync 数据格式；旧生成工程需重新生成和编译。详见说明与验收。

### WAL 单路径收敛（2026-10-08）

- WAL 仅支持 codec 7，移除 codec 5/6 兼容及 writer_version 配置；Mutation 删除旧身份/版本字段与转换 API。
- 移除 nestwal.Committer/OpenRuntime 及专属适配接口，业务统一使用 DataEngine Projector/Assembly；保留文件 WAL 与 JetStream effect 发布器。
- **升级需先停旧再起新**：旧生成工程重新生成并编译；需保留的写入先由旧版本完成落库，新程序使用新 WAL 目录。旧格式明确拒绝，旧目录的备份/清空由维护者安排，程序不会自动删除或跳过旧记录。静态 Player 跨机迁移只以已落库数据为准，不迁移 WAL。


### 已修复问题与验收

- 历史A1/A2/A8收口：增加停机WAL只读诊断及完整隔离副本工具`cmd/walinspect`；Go/C# Sync接收器校验基线，Unity正式连接在增量缺口或应用失败后关闭旧流；Destroy等待Entity锁可取消，持久删除已准入后仍完成收尾（RR-20261008-46）。
- RR-20261008-47：Remote唯一outbox协调者内部按全部Entity依赖有界并行；新增`remote_entity.outbox_publish_workers`（默认8，上限64）及扫描/发布/确认等待/释放计时。没有提前持久确认或归还写额度；本轮完整 1h/80 TPS 已通过，详见稳定版性能记录。

- Remote outbox 统一发布：投影只持久提交并唤醒，finalizer 只确认与释放，memory/strict/pipelined 仍等发布完成；正式 Backend 游标扫描跨过失败页。公开 ApplyRemoteCommits 成功只承诺持久回执，发布完成须 FlushRemoteTransaction。
- RR-20261008-42～44：Layered 准入元数据默认最多65536项、支持可选容量；outbox 失败页后仍有进度；SnapshotClient 读取不再等待兴趣广播，有界后台队列与停止排空保持责任。

- **macOS/Linux验收收口（RR-20261008-40/41）**：KCP E2E先排空机器人再取消网络；Remote用可控时间分别验证合法缓存命中与过期回源，保留原收敛和业务错误断言。生产语义不变。平台支持范围按维护者要求限定macOS/Linux。

- 新增正式生成 Nest 消息/Entity/heartbeat 性能入口及真实 Mongo/JetStream Saga 正向/补偿性能入口；稳定版完整性能与发布验收。

## [v1.23.1] - 2026-10-08

阶段tag：d367b893；pretag与私有Remote矩阵21/21通过，实际tag生成工程build/vet/test通过。验收边界。

- **SyncBus 有限投递生命周期收口（RR-20261008-25）**：保留MaxDeliver默认5，退订空窗不误ACK，旧consumer与回调全部结束前不重建；创建/退役中返回可重试ErrSubscriptionBusy。空窗重投使用1秒起的指数退避，到限保持终止；不改变RPC/Remote策略。真实NATS的1/2/5次、预算内恢复及ACK前断线验证通过。


- Lockstep客户端接线：RS v2类型2启用，新增输入/Hash/Catchup Command与会话绑定校验、TCP sender；生成注册表类型校验/Notify与启动注册扩展，C#有界有序消费与共享Notify发送。C7广播/历史格式保持原样；无旧客户端兼容，需core/生成TCP/C#一起升级。真实引擎、游戏确定性、UDP性能与快照恢复未验收。

- B8：统一三大模块和单仓文档，补基建包入口；最低框架与发布清单统一 v1.23.1。RR-20261008-39 修正 Remote 真实依赖验收的旧发布阻塞断言，并增加发布失败时后续事务落库的验证；生产行为不回退。

- B7 RR-20261008-29～38：管理命令关联审计和 HTTP 错误分类；Lua 裁剪计数、statsz 不消费日志窗口、DataEngine 积压 gauge、统一系统日志时间、生产可选 secret 校验；生成失败不发布半成品、生成文件识别与覆盖权限分离、新清单移除失效 skill/service 版本。RPC Gauge 更名为 bus_rpc_pending_requests，相关查询须同步；所有源码指标纳入文档守卫。

- B6 RR-20261008-22～24、26～28：接入 entitysync 健康检查、Group 重连恢复；缓存复制强制原子版本/删除水位 Store；TCP 心跳、默认令牌桶、panic 栈与配置预算继承。ReplicaSyncer 调用方须迁移到 ReplicaStore，旧通用 Store 启动拒绝；无线上数据兼容层。RR-25 的 JetStream 配置方向尚待确认，不计完成。

- B4 RR-20261008-15～21：配置表缺省 JSON 名与 runtime 对齐，拒绝错误主键/单例多行；closed/YAML 路径/数值边界和重复诊断修正；热更失败恢复实际开关视图；异步 Nest 每次准入固定最新运行时代际；运维回滚撤回计数。
- 业务服务缺省业务钟统一 clock.Now，account/chat 系统钟独立 time.Now；进程偏移保留 Duration 精度。非法持久 timer 加载只告警，NeedsCleanup 在正常 Tick 事务清理；World 已接线。新 timer 宿主需遵循此边界。


- B3 RR-20261008-09～14：versionstore 共享写预算和 Resume 指标；迁移/匹配重放；Session admission 恢复索引；RPC 类型与输出包校验；转服返回 owner_sid；game-demo 启动必需 WriteGate。
- **升级需清空** chat 频道、global route、Session run/claim/request/admission 状态及索引（chat/route/run codec v2）；**先停旧再起新**。重新生成 RPC 两端（ticket_ids/urls）和 EnterGame PB。服务进程可靠 RPC 使用 nats.rpc.transport=jetstream，生成器拒绝无效果的每方法 reliable 标记。


- B3 首批 RR-20261008-01～08：修复 session 认领竞态、亚秒配置、缺失邮件信封、服务身份校验、directory 预约释放、platform 后台重试开关、活动扫描隔离和创建竞争。活动新增 owner 内 Admin.ExhaustDispatch，记录人工原因、保留投递 token，支持后续 Reopen。
- **chat 不兼容升级**：频道状态 v2 保存请求发送者身份，拒绝旧版本；先停旧进程、清空旧频道状态再启动新版本。RetentionAge=0 关闭年龄裁剪，若需要原 72h 缺省效果须显式设置 DefaultRetentionAge；条数上限继续生效。

- B2 / RR-20261007-26～31：回避不再消耗暴击钩子，吸血只恢复存活来源的缺血量；属性聚合不回绕且可逆；buff 叠层/永久期限边界修复。战斗 Host 缺映射返回错误、资源读/扣费统一 base、验证 catalog；无变化不标 DAO 脏位。GridTerrain 寻路使用一致视图，访问预算排除重复展开。DAO 每字段首次修改才复制 undo，补正式多实体回滚回归与业务 tick/概率事实接入契约。


- B1 续批 RR-20261007-21～25：carry 解除失败进入待停止重试；Host 自检不再把乘法属性归零并回收探针，默认 MemoryHost catalog 与声明一致，付费探针只用句柄。删除无实际创建点的 scope 停止分支和空编译 pass。
- **不兼容升级**：Runtime `MaxAbilityOverlays` 默认 10000，满额设置拒绝、到期释放。checkpoint 版本 10 保存上限并校验恢复数量，拒绝所有旧版本。线上尚未部署，升级需先停旧进程、清空旧 checkpoint，再启动新版本。


### 修复（skillsync B1 首批）

- API 行为收紧：所有 observer 初次连接及重启重连必须先 `OpenObserver`，默认最多 4096 个；`RegisterProgram` 现在返回错误，默认最多 1024 个计划，冲突拒绝，新增 `UnregisterProgram`。key 是 Runtime 命名空间，不是 Program 过滤器。自定义持久 outbox 必须实现 `RecordOutboxStore`，缺失 CreatedAt 的记录拒绝；文件格式不变（RR-20261007-19～20）。

- RecordingHost / ReplayHost 补齐可选世界能力；nil Host 推進返回错误，checkpoint 保留缺能力错误身份，准入缓存有界；组合校验接受已授权的非伤害效果（RR-20261007-14～18）。

- 完整包时钟过滤、未知 mutation 拒绝、唯一发布计数；快照/恢复推进源游标，outbox 失败不重复入账（RR-20261007-07～10）。
- 空闲清理保留未 ACK 流，过龄不再阻止恢复、重发和 ACK；epoch 变化退休旧 outbox。同流失败不越序；关闭存在在飞发布时返回 `ErrApplyInProgress`，调用方必须重试（RR-20261007-11～13）。

- Nest 标记支持 `durability=pipelined`（RR-20261007-04）；删除无效 heartbeat worker 配置及 API 参数，现为 `NestOptionWithWorkerNumAndMsgCap(workers, capacity)`，调用方需同步升级。
- DataEngine 事务标记 TTL 按 Mongo 整秒精度必须大于 WAL 未确认年龄告警窗口（RR-20261007-05），默认不变，过短配置拒绝启动。
- App 统一启动期限 `startup.timeout`（默认 2m）与信号处理；未退出回调的依赖保留到进程退出（RR-20261007-06）。
- ActionRunner 外层 defer 清理执行标记与残留命令引用（F02-7 结构性加固）。

### 客户端协议（破坏性变更）

- **公共RS v2、PB/Sync分流与C#客户端首批**：新增`client/wire`与纯C# netstandard2.1运行库、Unity主线程适配源码；固定16字节大端头，flags bit0=推送、bits1..2为PB/Sync/Lockstep类型。Lockstep仅预留且当前拒绝；旧12字节robot与RS v1不兼容。正式生成player TCP/探针和demo loadtest共用wire，scene通过`PushSyncPlayer`推送原始frame，去除PB bytes外壳。可选protocol `-csharp`编号输出及归属/退役保护；PB类型仍用同源proto生成。`robot/transport.EncodePackets`改为`([]byte,error)`。应用需重生成托管传输并同步业务scene/client；未发版，真实引擎验证与状态应用/恢复后续实施。[接入](client/README.md)

### 行为收紧

- **配置检查把缺失的默认文件报告为成功已修复**（RR-20261007-01，F01-8）。
- **服务 Mod 可以与共享 Mod 重名已修复**（RR-20261007-02，F01-9）。
- **glsvet 漏查方法 handler 的异步执行已修复**（RR-20261007-03，F02-3）。

- **saga：`saga.max_payload_bytes` 是发起方与协调器共用的配置键，协调器在别的进程时 `EmitStart` 也在发起事务内按它拒绝**（RR-20261006-66，F06-S7 跨进程）。`kit/nest` 与 `kit/saga` 共用一份声明（`kit/mods.SagaPayloadConfig`，新增上界 4 MiB）；两类进程的配置要写同一个值，生成的配置段不再写这个键（取缺省）。新 API `saga.SetStartDataLimit`。
- **nest：手写 `HandlerMeta` 的 `Rollback` 不为 none 时必须显式写 `Durability`**（RR-20261006-60，F02-8）。之前 `Durability` 零值即 memory（`//roost:nest` 缺省却是 async），忘写的要到运行期第一次改持久字段才被 RR-20261006-41 拒绝；现在注册时就失败，错误满足 `errors.Is(err, nest.ErrDurabilityUnset)`，点名 handler 并列出可选值。`HandlerMeta{}` 仍是 rollback=none 的 memory 快路径，显式写 `DurabilityMemory` 的照常可用，生成的 handler 不受影响。API：`nest.DurabilityPolicy` 不再是 `dataengine.Durability` 的别名（零值表示未声明，常量名不变）；记录上下文改用 `dataengine.DurabilityX` 或 `nest.DurabilityX.Record()`，`uint8(nest.DurabilityX)` 数值会多 1，须改为 `.Record()`。WAL 字节与远端 outcome 数值不变。
- **codegen：标记键名拼错一律报错**（RR-20261006-56，F12 G1 / F09-R4）。`//roost:nest`、`dao`、`redisdao`、`attribute`、`proto` / `protocol` / `msg` / `view`、`table` / `object`、`rpc` 之前只取认识的键，拼错的键按“没写”取缺省（`durabilty=strict` 生成 async，`dbscop=sid` 写进全局库）。现在 15 种带选项的标记都经 `codegen/internal/marker` 的同一词表解析，未知键、重复键、多余的裸词让生成失败并点名键、文件、行。
- **codegen：生成器随 `versions.core` 运行，`versions.codegen` 废弃**（RR-20261006-57，F12 G2）。生成的 Makefile 改为 `go run …/codegen/cmd/roost@$(CORE_VERSION)`，取 `versions.core`；`roost.yaml` 里写了 `versions.codegen` 会被拒绝（`roost project upgrade` 删掉它），`-codegen-version` / `-codegen` 参数删除。发版时 core 下限须升到 v1.23.1。
- **servicerpc：带 affinity 的方法真正按键路由，缺 discovery 启动时拒绝**（RR-20261006-59，F09-R1）。生成的客户端之前一律走队列组，affinity 只是装饰；现在 affinity 方法经 etcd discovery + 按键 picker 落到固定实例，`NewBusClient` 必须传 discovery，`ClientMod` 依赖 etcd Mod。生成工程里托管或调用 match / activity 的进程自动带 etcd Mod。

### 修复（remote / bus）

- **remoteentity：兴趣续租的广播移出条带锁**（RR-20261006-68，F05-1）。之前在 `localInterestLocks[EntityID%64]` 里同步发布，总线慢时（最长 `syncbus.publish_timeout`）同条带其他 key 的读——含 L1 命中——都排队。代际仍在锁内分配，接收端按代际收敛；发布失败的回滚不变。
- **remoteentity / dataengine：Remote 发布失败不再让 owner 的 WAL 投影队头阻塞**（RR-20261006-69，F05-2）。提交已 Applied、只是发布（缓存 / 同步总线 / 标记已发布）失败时，`ApplyRemoteCommits` 的错误带新哨兵 `entity.ErrRemotePublicationPending`，投影器把这条记为已投影，后面的记录照常投影；Manager 的补发循环按 `finalize_retry_interval` 起步、最长 5s 退避重扫 outbox 直到发布成功，进程退出则由下次启动的 `RecoverOutbox` 补上。`RecoverOutbox` 一条失败不再挡同页其他提交。新指标 `dataengine.projector.remote_publication_deferred.total`、`remote_entity.remote.republish_total{result}`。
- **bus / nats：JetStream RPC 的 handler 跑得比 `nats.rpc.ack_wait` 久时不再被重复执行**（RR-20261006-70，F05-3）。执行期间每 AckWait/2 发一次 in-progress，只持续到请求期限；真实 NATS 上修前同一请求执行 3 次。`fnats.JetStreamMsg` 新增 `InProgress`。
- **remoteentity：`Assemble` 与 `NewSnapshotClient` 用同一套快照段校验**（RR-20261006-71，F05-4）。直接调 `Assemble` 且 `SnapshotInterestTTL` / `SnapshotL2TTL` 等为 0 的装配现在启动失败（kit 从 `DefaultConfig` 起步不受影响）。
- **bus：入站消息的指标标签与死信桶只取本进程注册过的名字**（RR-20261006-72，F05-5）。对端发来的未注册 `(module, msg)` 统一记为 `_unregistered`（`bus_dead_letter_total`、`bus_dispatch_drop_total`、死信列表键、重投 / 清除计数），死信条目保留原名字，重投按原名发回。`bus.ReliableStore.DeadLetter` 增加 `bucket` 参数。
- **nats：轻量 RPC 按调用方期限计时**（RR-20261006-73，F09-R2）。之前每次尝试固定截到 5s，`call_timeout` 大于 5s 不生效；超时 / 取消的错误现在同时 `errors.Is` 到 `fnats.ErrTimeout` / `ErrCancelled` 与 `context.DeadlineExceeded` / `context.Canceled`，期限到达后不再重试。
- **codegen / kit：生成的 ClientMod 按 `nats.rpc.transport` 选择传输**（RR-20261006-74，F09-R3）。之前总走轻量传输，服务端开 JetStream RPC 时每次调用都被请求流截获（`ErrRPCCapturedByJetStream`）；构造参数里显式的 `WithTransport` 仍优先。重新生成的工程自动获得。
- **文本与文档**（F05-6、F05-7）：`roost generate` 的 lifetime 错误不再把已废弃的 `mirror_cache` 列为合法值；`remote_entity.max_concurrent_writes` 的 help 改为“0 取 `async_finalize_capacity`”（生成配置同步）；T-207 键名改为 `op_timeout`；`REMOTE_ENTITY.md` 与 USER_GUIDE §6 按源码更正。

### 结构守卫（guards）

- **指标名一致性门禁**（F11 N3）。根包 `metric_names_gate_test.go` 从源码收集全部指标名、类型与标签键，核对 `OBSERVABILITY.md`、`observability/grafana-roost-overview.json`、生成工程的 demo 仪表盘与 README：写到的名字与标签必须存在，仪表盘与告警用到的指标必须在 `OBSERVABILITY.md` 里，`lockstep.*` / `saga.*` / `skill.*` 指标必须全部收录。`OBSERVABILITY.md` 新增 Saga、技能运行时、进程与配置表、NATS 四节。
- **三大块依赖方向守卫**（F00）。`TestCorePillarDependencyDirection` 把 nest / dataengine / sync 之间的跨块 import 固定为 00-overview §1.1 图里的 9 条边，新增反向依赖即红。
- **生成工程必须能编译**。codegen 测试生成一份 game-demo，replace 到当前检出后跑 `go build ./...` 与 `go vet ./...`（含测试文件）；RR-20261006-60 之后两份 demo 测试模板让 vet 失败、无人发现的那类问题由此拦住。
- **pretag 生成漂移检查**（F12 G7）。`scripts/pretag.sh` 在树干净之后跑 `go generate ./...`，树变脏即失败。

### 修复（observability）

- **总览仪表盘与 demo 仪表盘查询对齐源码**（RR-20261006-67，F11 N1、N2）。总览仪表盘的外化闸门推迟曲线改查 `entitysync_durability_gate_deferred_total`（原名不存在，曲线永远为空）；demo 仪表盘与 README 按 `reason`（`max_deliver` / `permanent`）而非不存在的 `subject` 聚合 `nats_jetstream_terminal_total`；README 的 `bus_rpc_*` 开关改为 `nats.rpc.transport: jetstream`。已导入的总览仪表盘重新导入；生成工程 `roost project sync` 刷新。

### 修复（lockstep）

- **lockstep 指标名恢复 `lockstep.` 前缀**（RR-20261006-61，F04-5）。合仓时丢了前缀，`OBSERVABILITY.md` 的 desync 告警一直查不到序列；现在名字是导出常量 `lockstep.Metric*`，守卫用例钉住名字集合并要求 `OBSERVABILITY.md` 列出。按裸名临时配过告警的改回 `lockstep.*`。
- **lockstep 广播预算按传输的载荷上限做满载校验**（RR-20261006-62，F04-6）。nettransport 新增 `DatagramPayloadLimiter`（KCP / QUIC 返回配置的 `MaxDatagramBytes`，UDP 返回包上限减 `UDPEnvelopeOverhead` 32 字节，`CompositeTransport` 转发），`NewRoom` 不写 `MaxDatagramBytes` 时取发送器声明值，写了超过声明值的拒绝；`DefaultMaxDatagramBytes` 1232 → 1200。**行为收紧**：最坏包落在 1201..1232 的配置之前满载时整房广播被拒，现在 `NewRoom` 即失败。
- **lockstep 慢的追帧客户端不再卡住 `Tick`**（RR-20261006-63，F04-7）。追帧页在房间 goroutine 之外发送，每会话至多一页在途、每页限时 `CatchupSendTimeout`（缺省 2s），`Tick` 对本 tick 发起的页最多共等 `CatchupSendWait`（缺省 5ms），之后由后续 tick 收取。自定义 `ReliableSender` 须并发安全。
- **lockstep 2 人房的 desync 能裁出来**（RR-20261006-64，F04-8）。全部座位已上报、有分歧且没有哈希达到 quorum 时裁为 `DesyncVerdict.NoMajority`，全部座位都是离群者（2 人房两人都报），触发 `OnDesync` 并计 `lockstep.desync.total`；业务应按整局分叉处理。
- **robot：`LockstepBot` 发现缺口即追帧**（RR-20261006-65，F04-9）。之前只在 256 帧乱序缓冲溢出时请求，缺口不够大时局卡住；请求被服务端放弃后也不重发。现在 `Gap()` 为真即请求，`Next` 停住超过 `CatchupRetryPackets`（缺省 64 个包）重发。
- 端到端门禁 `sync/lockstep/e2e_gate_test.go`：两个真实客户端 + 一个机器人经 KCP 回环连同一房间，满载 3 秒，注入 desync、丢包追帧与卡住的追帧，断言广播不被拒、desync 裁出且有指标、追帧成功不卡局、`Tick` 不被拖垮。

### 重构

- **saga：完成判定收敛为一条统一规则**（维护者选 A）。`Engine.Complete` 原先按记录状态逐条列举的五条接收规则（U-0280、B1、方向 ③④、RR-20261006-42）换成 `judgeCompletion` 一处：成功是操作的结论，只要这个操作开过、还没有带结果关闭就接收；拒绝是本生操作的结论、可重试失败是一次尝试的结论，只在协调器正等着时接收。行为不变，守卫 `saga/completion_rule_guard_test.go`。
- demo 测试模板（`enter_game_test` / `guild_ids_test`）写 `CommitRecord` 时改用 `coredata.DurabilityStrict`：RR-20261006-60 之后 `nest.DurabilityStrict` 不再是 `dataengine.Durability`，重新生成的 game-demo `go vet` 报类型不符。

### 修复（codegen）

- **`generate --changed` 在仓库子目录里的工程也能选中生成器**（RR-20261006-58，F12 G3）。git 路径按工程根换算、不再被引号挡住，rename 两侧都算改动。

- **skill：施放中的衍生物也逐 tick 推进**（RR-20261006-51，F08-R R1）。召唤后施法还在 `wait` / `repeat` / policy 等待时，已召出的衍生物之前停在启动那一步、移交后只补走一步，中间的 tick 永久丢失；现在施放中与已移交的衍生物由同一个入口 `advanceOwnedSpawns` 推进、到期与回收，移交与否只决定停止和表现记在谁名下。删掉只能从 checkpoint 解出的 `spawnStepTask`（checkpoint 里出现按 corrupt 拒绝），源码守卫钉住唯一推进入口；施放中 area 回调在之后的 tick `finish` 时结束施法。端到端用例 `skill/spawn_lifecycle_e2e_promises_test.go`。
- **skill：运动衍生物启动步被 Host 拒绝时停掉 Host 侧已登记的衍生物**（RR-20261006-52，F08-R R2）。记录先入表再跑启动步，失败经统一停止入口 `requestSpawnStop`（拒绝停止时转入待停止、由 Runtime 重试）。
- **skill：衍生物回调继承施法的事件链**（RR-20261006-53 / 54，F08-R R3 / R4）。回调事件与回调里的效果继承施法的 `RootEventID` / `ProcDepth`，每次结算一个新 `EventID`（`1<<63 | 序号`，随 checkpoint 保存）；`max_depth` 对“被动 → 召唤衍生物 → 回调伤害 → 被动”生效，`once_per_root` / `max_events_per_root` 按施法根统计整条链。proc 施放自己的事件 ID 改为 `castID<<32`，不再与第 0 号效果撞号。**checkpoint 版本 7 → 8**（线上未部署，不兼容 7）。
- **skill：被拒的被动候选不再卡住事件流，付费之后不再删施法**（RR-20261006-55，F08-H+ H1）。路由给出 Host 能力表覆盖不了的被动时，记 `passive_suppressed`（Result `host_capability`）、计 `skill.passive.dispatch_rejected.total{reason}`、写 Warn，事件照常前进；`drainHostEvents` 不再返回错误，`PayCosts` 成功之后没有能让施法失败的步骤。根事件表满仍按原约定原地重试（待维护者定）。
- **skill：根事件表满不再让事件流停住；`RootEventLimit` 必须大于施法 / 衍生物能同时引用的根数；施放中的衍生物被 `Shutdown` 停下也跑 cancel 回调**（RR-20261006-55 后续，维护者选 A）。`NewRuntime` / `RestoreRuntime` 校验 `RootEventLimit > MaxActiveCasts + MaxOwnedSpawns + MaxStopPendingSpawns`（默认 8192 > 4480），违反时 `NewRuntime` 以 `ErrRuntimeLimitsInvalid` panic、`RestoreRuntime` 返回错误（同时 `errors.Is` `ErrCheckpointCorrupt`），信息点出这几个选项。排程任务（未执行的被动激活、外部事件、能力覆盖到期）钉住的根没有配置上界，表仍满时跳过该事件的被动路由、计 `skill.root_event.capacity_dropped.total`、写 Error，事件照常前进（之前 `Advance` 每次返回 `ErrRuntimeCapacityExceeded`、停在这个事件上）。`Shutdown` 停施放中的 entity 衍生物时与 Cancel / Interrupt 一样跑一次 cancel 回调。
- **skill：排队任务有上限并计入根事件表上界，合法配置下根事件表不再被占满；`RemoveProgram` 停施放中的衍生物也跑 cancel 回调**（RR-20261006-55 后续二，F08-H+2）。新选项 `RuntimeOptions.MaxQueuedTasks`（默认 2048）限制未执行的被动激活与 `QueueExternalEvent` 排的外部事件，上界改为 `RootEventLimit > MaxActiveCasts + MaxOwnedSpawns + MaxStopPendingSpawns + MaxQueuedTasks`（默认 8192 > 6528），违反时 `NewRuntime` 仍 panic，信息写出五个选项与当前值。满了在入口拒绝：`QueueExternalEvent` / `ActivatePassive` 返回 `ErrQueuedTasksFull`（同时 `errors.Is` `ErrRuntimeCapacityExceeded`），路由的被动候选记 `passive_suppressed`（Result `queue_full`）、计 `skill.passive.dispatch_rejected.total{reason="queue_full"}`、写 Warn，事件照常前进。能力覆盖到期与已结束施法的残留任务不再钉住根（它们不走被动路由、不读写根账本）。`skill.root_event.capacity_dropped.total` 的兜底保留作防御，正常应为 0。checkpoint 版本 9（加 `max_queued_tasks`），版本 8 不再接受。

- **saga：重试退避期间送达的成功不再丢失**（RR-20261006-42，F06-S1）。同一代际、操作已派发过并在重试退避（`Pending` / `Compensating` 且 `Attempt≥1`）时送达的成功，协调器接收为该操作的结果（写回执、带结果关闭、前进一步）。之前按 `ErrNotWaiting` Term，指望下一次尝试回放；若截止、人工 `Compensate` 或定义缺失先关闭操作，这一步已生效却不在 `CompletedSteps` 里、不补偿、不告警。退避中的拒绝与可重试失败仍不接收。
- **saga：启动意图被确定性拒绝时 Term 并告警，`EmitStart` 在 Nest 事务里按协调器上限拒绝**（RR-20261006-43，F06-S7）。Nest 启动消费者对 `StartSaga` 的 `ErrInvalidRecord`（如 `Data` 超过 `saga.max_payload_bytes`）与 `ErrIdentityConflict` 不再 nak 到 `MaxDeliver`（约 8.7 天），改为 Term、计 `saga.start.rejected_total{saga_type,reason}`、记点名 saga 的 ERROR；`ErrDefinitionMissing` 仍可重试。`EmitStart` 按本进程为该类型注册的协调器的 `MaxPayloadBytes` 校验（之前 4 MiB），超过返回 `ErrInvalidRecord`、事务回滚。
- **saga：五个消费者对坏信封同一口径——Term、计数、ERROR**（RR-20261006-44，F06-S2）。原生步骤消费者对超长帧、损坏 JSON、未知版本、校验不过的命令不再 nak 到 `MaxDeliver`；新指标 `saga.consumer.rejected_total{consumer}`。
- **saga：一条坏记录不再拖累整批**（RR-20261006-45，F06-S3）。`MongoStore.ClaimDue` / `List` 跳过校验不过的记录，计 `saga.store.corrupt_record_total{op}`、记点名 `id` 的 ERROR，其余照常返回；坏记录不被改写。
- **saga：步骤 `Timeout` 必须短于步骤消费者的 `AckWait`，启动前校验**（RR-20261006-46，F06-C1）。`saga.step_defaults.timeout`、`saga.steps.*.*.timeout`（A4 ① `ValidateConfig`）与定义里写死的 `Timeout`（`Init`）不短于 `saga.DefaultStepAckWait`（30s）时启动失败并点名。
- **saga：`Completed` 的 saga 不能再人工 `Compensate`**（RR-20261006-47，F06-S5，维护者选 A）。返回新哨兵 `saga.ErrSagaCompleted`、记录不动；撤销已完成的业务走业务自己的冲正流程。
- saga 文档改正（F06-S4 / S6）：demo 注释写明原生步骤遇基础设施错误不立即重投（除 `ErrFencedEntityPending` 外不交还租约）；`SAGA.md` 的 `saga.ReservationFromContext`，`kit/README.md` 的收件箱、“至多一次生效”、操作状态文档说法。

- **`durability=memory` 的事务改持久字段不再静默丢失，而是整笔失败回滚**（RR-20261006-41，框架文档发现 F02-1 / F03-1，维护者选 A）。`rollback=state|undo` 加 `durability=memory`（生成器 `rollback=undo durability=memory` 即产出）的 handler 改了持久字段时，旧实现回复成功、committer 与 `PrepareMutation` 都不调用，内存是新值、库里是旧值，重载后回到旧值。现在提交点按事务本地的持久登记（O(被改实体)）检查：有持久改动（含 `AddMutation` 的本地 mutation、receipt；带 Remote 批次的 memory handler 改本地实体同样适用）就返回 `nest.ErrMemoryTransactionPersistentWrite`（同时带 `ErrCommitRejected`），错误点名 `collection/id` 与字段，按回滚策略撤销内存修改、Remote 批次 Abort；只改 nopersist 字段的照常成功，`rollback=none` 快路径的 setter panic 不变。生成 DAO 新增 `PersistFieldNames(mask)`（实现 `nest.PersistFieldNamer`，用来点名字段；生成代码不引用新类型，v1.23.0 core 仍可编译）。撞上的 handler 把 durability 改成 `async` / `strict`，或把字段声明为 nopersist。

### 修复（sync）

- **entitysync：排队兴趣事实被之后的 `Leave` / `Hide` 作废时不再卡死 Flush**（RR-20261006-48，F04-1）。`Leave` / `Hide` 按“先应用事实、再删除”的等价关系改写排队事实（位置事实作废被删掉的一半，关系事实的成员去掉该 id，Leave 丢掉该 id 作为观察者的关系事实），不丢仍然有效的变更；万一仍有事实应用失败，报告一次后丢弃。之前每次 Flush 报 `sync policy: policy: unknown interest id`，Manager 下所有 subject 停发，Stop / Drain / kit 停机一直报错。
- **entitysync：永远不会被接受的兴趣订阅不再让 `Drain` 永不结束**（RR-20261006-49，F04-2）。同一 pair 连续被拒 10 次（按 Flush 轮次）判定停滞：计 `entitysync_interest_retry_stalled_total`、Warn 一次，不再计入排队模式的待办；pair 仍照旧重试，会话重开后照常订阅。
- **syncstream：重启与恢复三处修正**（RR-20261006-50，F04-15）。(a) 首次 checkpoint 前第一条 WAL 只写了半截时按空日志打开（之前 `epoch is required`，History 永久打不开），打开时发现未确认半尾计 `syncstream.recovery.tail_truncated.total` / `.bytes` 并告警；(b) WAL 的 Append / ACK 记录带活动时间（`HistoryMutation.At`），回放恢复 LastActivity，重启后 `SweepIdle` 不再误删活跃流；(c) `Recover` 以 provider 包上的 SchemaVersion 为准，provider 未标时才用请求方的。

## [v1.23.0] - 2026-10-07

> 次版本（含破坏性变化）：维护者第十～十三轮决定的实施与发版前收口。决定项：saga 收件箱改为每个操作一份状态文档与方向 ③④（迟到生效的步骤由协调器补偿、终态可重开）、原“下个大版本”项本版完成（A2 ③ versionstore 一次性写令牌、A3 ② `ISyncBus` 退订本身排空、A4 ① 每个 Mod 声明配置、B3 ③ skill Host 能力表）、skill 衍生物生命周期七步（撤除重试、停止入口统一、分区存放、已放弃分区）与 Spawn / Summon 改名、nats 驱动自持已关闭状态、交给 review 前不留 WANTED、Windows 不保证正确；另有 Mirror 第 6 步观察（O-M6-1 / 3 / 5 / 6）、收尾第 1～4 批与第十二轮 B 类决定。线上未部署，**不做旧格式 / 旧进程兼容**。代码冻结点 `5e72ca4d`。说明与实现双文档：v1.23.0-GUIDE · v1.23.0-IMPLEMENTATION。

### 破坏性变化与升级清单（升级前必读）

完整总表（47 行：改了什么、谁受影响、要做什么、不做会怎样、对应条目）与推荐的升级顺序见 v1.23.0 说明总文档 §2。下面是精简版，括号里是条目编号。升级先停掉全部旧进程，不混跑。

- **存储格式**
  - saga 步骤收件箱改为每个操作一份状态文档（`_dataengine_step_operations`、`<收件箱集合>_operations`）：停旧步骤进程（原生步骤进程先排空 WAL），丢弃旧 `_dataengine_inbox_claims` / `<收件箱集合>_claims`（SAGA-14）。
  - saga 记录新增 `late_step` / `late_data`：自定义 Store 要原样保存并实现 `CompletionHistoryStore`（SAGA-16）。
  - versionstore 信封带一次性写令牌：清空各服务 versionstore 前缀下的键与索引有序集合（T-291），否则读旧信封报 `ErrMalformedRecord`（DRV-7）。
  - skill checkpoint 版本 7，旧版本拒绝恢复：升级前排空（SKILL-24～29）。
  - skill 环境（Host 能力表进 authority digest）与全部 digest 改变：重新编译、重签 skillcompose 契约、旧录制回放重录（SKILL-25 / 27 / 28 / 30）。
- **接口**
  - `ISyncBus`：`syncbus.Handler` 带 ctx，`Subscribe` / `SubscribeLive` 返回 `*syncbus.Subscription`，`Unsubscribe(ctx)` 本身排空；`PatchSyncer.Stop` / `cache.ReplicaSyncer.Stop` 改为 `Stop(ctx) error`；handler 里退订自己要传投递 ctx（REM-15）。
  - `skill.Host` 必须实现 `HostCapabilities()`，表外能力在编译 / 启动 / 注册时拒绝（SKILL-30）。
  - skill 改名不留别名：进程 → 衍生物 Spawn（`process` → `spawn`、`skill.process.*` → `skill.spawn.*`）；生成宿主单位的效果 → 召唤物 Summon（`summon` / `dismiss`，衍生物 kind `minion`）；新状态 `stop_pending` / `abandoned`，`Host.StopSpawn` 必须幂等（SKILL-24～27、29）。
  - 读配置改为“配置结构体 + tag”声明 + `app.LoadConfig`，`app.ConfigReader`、`kit/mods.Duration` / `RedisClusterAddrs` 等删除（CFG-14 / 15）；`activity.New` 必须带 `Config.Groups`（OWN-5）。
  - Close 统一口径：重复 Close 返回 nil；nats 关闭后的错误只 `errors.Is(fnats.ErrClosed)`，`Connected()` 关闭后为 false（DRV-5）。
- **配置**
  - 按 Mod 声明检查：写 0、负数、枚举外的值启动即拒绝；syncbus 不再回退读 `room.*` / `sync.*`；用 `<bin> <service> --check-config` 检查生产配置（CFG-14）；生成工程的业务键同样声明，doctor 新增 `config-reads`（CFG-15）。
  - activity 协调器 `activity.groups_file` 必填，开窗前按组文件核对（OWN-5）。
  - Ops `Authorization` 只认 `Bearer <token>`（或 `X-Admin-Token`）（OPS-4）。
  - 生产 Redis 校验认 `redis.cluster_addrs`；整体切 Cluster 按 USER_GUIDE“生成工程切到 Redis Cluster”清单（APP-14）。
- **指标与日志**：CAS 冲突改查 `versionstore_conflict_total{store}`，chat / rank 自报删除（OPS-5）；`skill.spawn.stop_pending_dropped.total` → `skill.spawn.abandoned.total`（SKILL-29）；`bus_rpc_*{method}` 新增 `_unregistered` / `_other`（OPS-2）；`dataengine.fence.skipped.total` 的 `resource` 变为 `_dataengine_step_operations`（SAGA-14）；saga 正向迟到成功日志由 ERROR 降为 WARN（SAGA-16，T-226）；停机 hook 超时错误点名 hook（APP-8）。
- **行为**：放弃之后迟到生效的正向 saga 步骤由协调器补偿，`Failed` / `Compensated` 可被重开回 `Compensating`（新指标 `saga.reopened_total`，T-292）；按终态做业务的一方按 saga id 幂等、读到终态记下 `Version`（SAGA-16 / 17）。
- **平台**：Windows 不保证正确，Windows 问题暂存；生产部署在 Linux（TOOL-8）。
- **生成器**：Core 下限提到 v1.23.0（新生成代码用 `app.LoadConfig` / `app.SchemaOf`、`activity.Config.Groups` 等）；已生成工程不迁移（CFG-14 / 15、OWN-5）。

### Changed

- **skill：能力表并入 `skill.Host` 接口，每个 Host 都必须声明；Runtime 的能力准入不再对“没实现 `HostCapabilityProvider`”的 Host 跳过（B3 ③ 收尾，RR-20261006-39）**（v1.23.0 发版前维护者要求“交给 review 前不留能绕过检查的分支”，2026-10-07；线上未部署，不做兼容）：之前 `RecordingHost` / `ReplayHost` 与漏写这个方法的业务 Host 绕过准入，Program 需要的召唤物等能力不在底层 Host 的表里也照样执行，到施法中途、扣费之后才失败。现在 `skill.Host` 嵌入 `HostCapabilityProvider`：业务 Host 必须有 `HostCapabilities() skill.HostCapabilityTable`（漏写编译不过；嵌入 `*skill.MemoryHost` 的自动得到），空表表示什么都不支持；`RecordingHost` 转发被包装 Host 的表并记录一条 `host_capabilities`，`ReplayHost` 回放它（旧录制需重录）。
- **配置：业务服务与 Mod 一样声明自己读的键；`roost project doctor` 编译工程读回进程的全部声明，新增 `config-reads`；生成工程同样守住“读配置只经声明”（A4 ① 收尾，RR-20261006-40）**（v1.23.0 发版前维护者要求“不留 WARN”，2026-10-07；线上未部署）：`RegisterServer` 注册的 Service 实现 `app.ModConfigSchema` 时，它的声明进 App 启动检查、`CheckServiceConfig`、`--print-config`（错误前缀 `service <名字>:`）；进程新增 `<bin> <service> --print-config-schema`（JSON 键表）。doctor 的 `config-schema:<service>` 在工程能编译时 `go build` 一次、读回每个服务的声明：业务键按声明检查值，业务声明了的框架段键不再报“本服务没有 Mod 读”，只属于业务的段里拼错的键为 FAIL；新检查 `config-reads` 扫工程源码，直接读 viper / 声明了没人读为 FAIL。生成的 game-demo 新增 `game/settings`（game 服务声明 activity.* / platform.* / sid），业务代码不再直接读 viper，新生成工程的 doctor 零 WARN；saga / dataengine 的键经新 `kitsaga.StreamSettings` / `kitdataengine.EffectSettings` 读。生成的 `game/lifecycle/world_singleton.go` 经 `app.LoadConfig` 读 sid。“读了没声明 / 声明了没读”的守卫实现移到 `internal/configschema/guard.go`，app 守卫、codegen 对生成工程的用例与 doctor 共用。
- **配置：每个 Mod 声明自己的配置键，App 启动检查、生成器的配置段、doctor 共用这一份声明（A4 ①）；写 0 或负数静默取默认的键改为按范围拒绝，`app.ConfigReader` 删除，不做旧格式兼容**（维护者第十三轮“原下个大版本项本版完成”，2026-10-07；线上未部署）：
  Mod 把读的键写在配置结构体的 tag 上（键名、类型、`default`、`min` / `max`、`enum`、`required`、`secret`、`example`、`help`），实现 `ConfigSchema() app.ConfigSchema`，Init 用 `app.LoadConfig(cfg, &dst)` 一次读完；App 在任何 Mod Init 之前合并本服务全部 Mod 的声明检查（`app.CheckConfig` / `App.CheckServiceConfig`），两个 Mod 对同一键声明不一致即报错；拼错的键名由 doctor 的 `config-schema` 检查报出。app 与 kit 全部 Mod、生成的 player TCP 接入层与 RPC 客户端 Mod 已迁移；`frameworkBoolKeys` / `frameworkDurationKeys` / `frameworkIntKeys` 三张清单与正则守卫删除，换成“读了没声明 / 声明了没读”的 AST 守卫。
  行为与文本变化：类型错误的文本不变（`config: x must be true or false…`、`… needs a unit …`、`… must be a whole number …`）；新增 `config: x must be positive / must not be negative / must be at least … / must be at most … / must be one of … / is required [(for example …)]`、`config: production requires non-dev x`。以前写 0 或负数取默认的键（`dataengine.outbox.*`、`dataengine.effects.*`、`saga.*` 的 worker / 批量 / 时长、`redis.pool_size` 等）现在按声明拒绝，不写这个键就是缺省；本来写着“0 取框架默认”的键（`nest.*`、`remote_entity.*` 的大部分数字、`dataengine.wal.*`）可以为 0。枚举在所有服务里检查：`nats.rpc.transport`、`syncbus.transport` / `storage`、`sync.entity.mode`、`persistence.engine`。字符串值去掉两端空白。
  syncbus 只读 `syncbus.*`（旧的 `room.*` / `sync.*` 同名回退与它的弃用告警删除）；etcd 删掉旧 gate 服务的地址回退（`gate.*`、`game.advertise_addr`）与注册元数据里的 gate 字段（无生成器写、无代码读）；`admin_gateway.*` 的生产检查删除（仓内无读取方，C1 同一原则）；生产环境的 Redis 地址要求改由 Redis 配置的声明检查（Redis Mod 与单实例锁），不再按服务类型；ops 端点公网绑定与 admin 令牌规则移到 ops 的声明；`mods.KeyPrefix` / `Secret` / `Duration` / `RequiredDuration` / `ServiceMetrics(cfg,…)` / `ResolvePersistenceEngine` / `RedisClusterAddrs` 与 `app.RedisClusterAddrs` 删除（换成各 Mod 的声明、`mods.CheckKeyPrefix`、`mods.ServiceMetricsConfig`、`mods.PersistenceConfig`、`kitredis.ClusterConfig`；业务代码读服务的键前缀用 `account.KeyPrefix` / `platform.KeyPrefix`）。
  生成器：服务配置里的框架段从 kit Mod 的声明渲染（标了 `example` 的键，`help` 写成注释；快照 `codegen/internal/roost/kitconfig_gen.go` 由 `kit/internal/configschemagen` 经 `go generate` 生成，codegen 测试核对），生成形状改变；生成的 `shutdown` 段不再写没有读取方的 `serve_wait_timeout`（RR-20261006-38）。`roost project doctor` 新增 `config-schema:<service>`；服务进程新增 `--check-config` / `--print-config`。生成代码用到 `app.LoadConfig` / `app.SchemaOf`：Core 下限随 v1.23.0 发版升到 v1.23.0。

- **skill：Host 取值能力表随编译环境下发，编译器 / Runtime / Host 共用（B3 ③）；环境格式与 authority digest 改变，不做旧格式兼容**（维护者第十三轮“原下个大版本项本版完成”，2026-10-07；线上未部署）：`CompileEnvironment` 新增 `Host`（`skill.HostCapabilityCatalog`：衍生物 kind、motion 步骤、只交给 Host 的衍生物数值字段、资源 / 属性修正 operation、召唤物），可读属性与资源两列取 Gameplay catalog（`AttributeCatalogEntry.Readable` 现在生效）；`MotionCapabilityCatalog.EnabledSlots` / `HostFeatures` 删除，并入 `motion_step` 列。**所有环境的 authority digest 都变了**（默认环境也是，revision 字符串不变），旧 digest 编出的 Program、checkpoint、skillcompose 契约需重新编译 / 重签；仓内没有固定的 digest 值需要更新。行为收紧：定义用到环境表外的取值编译报新诊断码 `HOST_CAPABILITY_MISSING`（点名缺项）；Runtime 在 Program 第一次启动 / 注册 / 入队被动 / checkpoint 恢复时按 Host 声明的表（`skill.HostCapabilityProvider`，收尾时并入 `skill.Host`，见上条）核对需求，缺了返回 `skill.ErrHostCapabilityMissing`（也是 `ErrHostContractViolation`），不再到施法中途、扣费之后才失败；配置了 catalog 的 `MemoryHost` 与 `combatcomponent.HostAdapter` 对表外属性 / 资源报错，不再返回 0。新 API：`HostCapabilityTableOf`、`FullHostCapabilityCatalog`、`CatalogHostCapabilities`、`MergeHostCapabilities`、`HostSupportsEnvironment`、`CheckHostCapabilities`、`MemoryHost.HostCapabilities`、`HostAdapter.HostCapabilities`。修 RR-20261006-37（关掉 steering / offsets 槽位的环境照样编译出运动衍生物，Runtime 每步仍发这两种步骤）。
- **syncbus：退订本身排空（A3 ②），`ISyncBus` 订阅接口破坏性替换，不留兼容期**（维护者第十三轮“原下个大版本项本版完成”，2026-10-07；线上未部署）：`syncbus.Handler` 改为 `func(ctx context.Context, msg *SyncMsg) error`；`ISubscriber.Subscribe` / `ILiveSubscriber.SubscribeLive` 返回 `*syncbus.Subscription`（原为 `func()`）。`Subscription.Unsubscribe(ctx)` 是三步停机：关准入并撤传输登记（幂等），在 ctx 内等这个订阅的在途回调，超时返回 ctx 错误、可重试，返回 nil 后既没有在途回调也不会再有新回调；handler 里退订自己要传入收到的投递 ctx（不死锁）。JetStream 与普通 NATS 驱动都改用它，自写传输与测试替身用 `syncbus.NewSubscription` + `Deliver`。随之：`mirror.Replicator` 删掉自己的准入门（排空交给传输）；`cache.ReplicaSyncer.Stop` 与 `syncbus.PatchSyncer.Stop` 改为 `Stop(ctx) error` 并等在途回调；`syncstream.Subscribe*` 返回 `*syncbus.Subscription`（RR-20261006-36：这三处修前停止不等回调）。wire、持久格式、durable 名、生成形状不变。
- **versionstore：写入带一次性令牌，回复丢失的写由 store 自己核对；持久格式改变，升级需清空 versionstore 的全部键**（A2 ③，维护者第十三轮“原下个大版本项本版完成”，2026-10-07；线上未部署，不做旧格式兼容）：`RedisStore` 的信封从 `<version>\n<payload>` 改为 `<version>|<令牌>|…\n<payload>`，令牌由 store 每次写生成，和值在同一条 SET 里，每键保留最近 `RedisConfig.WriteTokenHistory`（缺省 8）个；Lua 不变，Redis Cluster 不新增键。写命令回复丢失时，store 读一次当前值：认出自己的令牌就返回那次写的结果（修前调用方重试 `Update` 会生效两次、重试 `Create` 会被判“已占用”），键仍是原值就原样重发，别人先写了那个版本就当作比输了。证明不了的（键原本不存在而此刻仍不存在、`Delete` 后键不存在、令牌被挤出、后端不答）返回新的 `ErrOutcomeUnknown`（`*UnknownOutcomeError`，原传输错误仍可 `errors.Is`），调用方可用 `versionstore.Resume(ctx, err)` 让下一次调用先核对上一次的令牌；同一令牌用于不同的写返回 `ErrWriteTokenMismatch`。新指标 `versionstore.unknown_outcome.total{store,result=applied|lost|unresolved}`。`Store` 接口不变，调用方不用改代码。**升级**：清空各服务 versionstore 前缀下的键（含带索引 store 的索引有序集合），不支持新旧进程混跑；没清空时读到旧信封报 `ErrMalformedRecord: no write token`（T-291）。删除与“键不存在”仍无法核对，是否加墓碑等维护者决定。
- **saga：协调器只接收正在等的那次尝试的可重试失败；放弃之后才到的正向成功自动补偿那一步，`Failed` / `Compensated` 会被重开**（saga 方向 ③④，维护者第十三轮“本版完成”，2026-10-07；线上未部署）：
  ③ 同一生较早尝试晚到的可重试失败不再推进记录（之前会用后一次的尝试计数判用尽、放弃正在执行的最后一次尝试，O-S5-7），计 `Stats().StaleAttempt` /
  `saga.completion.stale_attempt_total{saga_type,phase}`；成功与本生的拒绝仍从任何一次尝试接收（下一次尝试回放的是较早那次的 completion）。
  ④（U-0280 的方向 C）放弃关闭之后才到的**正向**成功：同一事务记回执、tombstone 改带结果关闭、记录写新字段 `LateStep` / `LateData`（Mongo `late_step` / `late_data`），
  下一个补偿先补这一步（载荷是它的正向 Data，结果不进 Data 链），之后回到原倒序；在途的补偿不打断，`ManualRequired` 只记下、`Resume` 时先补。
  补偿方向的迟到成功仍只告警。`late_after_abandon_total` 计数不变，`phase="forward"` 的日志降为 WARN。断言被推翻的 4 条既有用例按决定改写。

- **skill：待停止条目到 `MaxStopPendingSpawns` 不再删记录，改为“已放弃”（`abandoned`）；指标 `skill.spawn.stop_pending_dropped.total` 改名 `skill.spawn.abandoned.total`；checkpoint 版本 6 → 7**（维护者第十三轮“待停止上限”选 B，2026-10-07；线上未部署）：之前超限时在别的循环进行中删掉最早的待停止记录——`Shutdown` / `RemoveProgram` 随后取回空记录（RR-20261006-34 靠判空才不崩），Runtime 不再记得宿主仍在运行的衍生物，客户端收到 `spawn_remove`。现在最早的那条挪进第五个分区“已放弃”：不再重试、不再推进、不钉住 cast、不占待停止与 owned 名额，`Shutdown` / `RemoveProgram` 不再停它；计 `skill.spawn.abandoned.total`、写一条点名 spawn / cast / owner 的 Error 日志（文案 `stop-pending spawn abandoned`）；客户端看到一次 `spawn_update` / `spawn_upsert`（status `abandoned`），不发 `spawn_remove`，presentation reset 不再带它。已放弃分区自有上限 `RuntimeOptions.MaxAbandonedSpawns`（默认 1024），只在 `Advance` 末尾清理最早的（计 `skill.spawn.abandoned_pruned.total`、Warn 日志，这时才发 `spawn_remove`）；删记录只剩三个登记点，源码守卫核对。告警规则要跟着改名；客户端按 status 分支的要认识 `abandoned`。新增 `SpawnAbandoned`、`RetentionStats().AbandonedSpawns`、`MetricSpawnAbandoned` / `MetricSpawnAbandonedPruned`，删除 `MetricSpawnStopPendingDropped`（未发版）。checkpoint 加 `abandoned` 状态与 `max_abandoned_spawns`，版本 6 不再恢复。
- **skill：衍生物记录按字段分区存放，删掉重复的 owned 表；checkpoint 只存一份记录，版本 5 → 6**（维护者第十三轮“skill 衍生物两张表”，2026-10-07；线上未部署）：之前 `Runtime` 用 `spawns` 存全部衍生物、`ownedSpawns` 另存“已移交、仍在运行”的那部分（同一批记录的重复索引），checkpoint 也写两份、恢复时逐条比对。现在“移交给谁”只由记录字段（`Owner`、`handedOff`）表达，记录按 `Status` / `handedOff` 分进施放中、已移交、待停止、已停止四个分区，每条恰好在一个分区；只有一个函数改这两个字段并挪分区，go/types 源码守卫禁止别处写分区 map 或另起索引。`OwnedSpawns` 与移交后的逐 tick 推进只扫已移交分区，重试只扫待停止分区。checkpoint 删掉 `owned_spawns`，恢复按字段重新分区，并拒绝未知 `status` 与非 entity 衍生物上的 `handed_off`；版本 5 及更早得到 `ErrCheckpointUnsupported`（排空后再升级）。行为不变。
- **skill：破坏性改名，生成宿主单位的那一套改叫召唤物（Summon），衍生物的 `kind: "summon"` 改为 `kind: "minion"`；不保留旧名、不做兼容别名**（维护者第十三轮“skill 生成宿主实体改名”，2026-10-07；线上未部署）：上一次 process → Spawn 改名后，“用单位模板在场景里生成真实单位”的效果与“技能逐 tick 驱动的衍生物”都叫 spawn。现在前者叫召唤物（Summon），后者仍是衍生物（Spawn）；衍生物里只跟着召唤物活的那种 kind 改叫 minion。行为不变；checkpoint 版本 4 → 5（cast 值里召唤效果结果的类型 `spawn_result` 改为 `summon_result`），默认编译环境与全部定义的 gameplay / presentation digest 改变，skillcompose 契约要重签。

  | 旧名 | 新名 |
  | --- | --- |
  | 效果 `{"type":"spawn","template":…}`；`{"type":"despawn","target":…}` | `{"type":"summon","template":…}`；`{"type":"dismiss","target":…}` |
  | `issue_entity_command` 指令与单位模板 `Commands` 的 `despawn`；单位模板生命周期策略（`OwnerDeathPolicy` / `SkillRemovedPolicy` / `MatchEndPolicy`）的 `despawn` | `dismiss` |
  | owned 选择过滤器 `spawned_before` / `spawned_after`；排序 `spawn_tick` / `spawn_sequence`；effect result 类型 `spawn_result`；操作名（`Inspect` / skillcompose）`spawn` | `summoned_before` / `summoned_after`；`summon_tick` / `summon_sequence`；`summon_result`；`summon` |
  | 衍生物 `"spawn":{"kind":"summon"}` | `"spawn":{"kind":"minion"}` |
  | Host `OwnedEntityRuntimeHost.PreviewOwnedSpawn(SpawnCommand) (OwnedSpawnPreview, error)`、`CommitOwnedSpawn` / `RollbackOwnedSpawn(OwnedSpawnTransactionID)` | `PreviewOwnedSummon(SummonCommand) (OwnedSummonPreview, error)`、`CommitOwnedSummon` / `RollbackOwnedSummon(OwnedSummonTransactionID)` |
  | `SpawnCommand`、`SpawnAttributeOverride`、`SpawnParameterBinding`、`SpawnEffectResult`、`SpawnEffectDefinition`、`DespawnEffectDefinition`、`OwnedSpawnTickFilter`、`OwnedSpawnTickFilterDefinition` | `SummonCommand`、`SummonAttributeOverride`、`SummonParameterBinding`、`SummonEffectResult`、`SummonEffectDefinition`、`DismissEffectDefinition`、`OwnedSummonTickFilter`、`OwnedSummonTickFilterDefinition` |
  | `OwnedEntityMetadata.SpawnTick` / `SpawnSequence`；`SelectOrderSpawnTick` / `SelectOrderSpawnSequence`；`UnitTemplateCatalogEntry.MaximumSpawnCount` | `SummonTick` / `SummonSequence`；`SelectOrderSummonTick` / `SelectOrderSummonSequence`；`MaximumSummonCount` |
  | MemoryHost 事件 `owned_entity_spawned` / `owned_entity_spawn_rolled_back` / `owned_entity_despawned` | `owned_entity_summoned` / `owned_entity_summon_rolled_back` / `owned_entity_dismissed` |
  | 诊断 `spawn count …` / `spawn lifetime …` / `spawn tick filter …` / `only a spawn effect starts a spawn` / `summon spawns …` | `summon count …` / `summon lifetime …` / `summon tick filter …` / `only a summon effect starts a spawn` / `minion spawns …` |
  | checkpoint 版本 4 | 版本 5，旧版本拒绝恢复 |

  衍生物（Spawn）的名字全部不变：`SpawnCommandMeta`、`OwnedSpawns` / `OwnedSpawnSnapshot`（移交给实体的衍生物）、`MaxOwnedSpawns*`、`StepSpawn` / `StopSpawn` 等。逐个判定依据、未导出标识符与改名的 2 个文件；术语。本条之前的 CHANGELOG 条目保留当时的名字。T-289
- **skill：衍生物的全部停止入口统一走一套“停止 / 待停止”状态机；`Shutdown` / `RemoveProgram` 停不下的衍生物由 Runtime 继续重试**（维护者 2026-10-07“停止入口统一”，RR-20261006-21 后续二；RR-20261006-32）：施法失败与施法里的停止、衍生物启动失败清理、移交、tick 回收、`RemoveProgram`、`Shutdown` 只调一个停止函数，宿主拒绝 `StopSpawn` 后统一转 `stop_pending`（不在 `OwnedSpawns` 里、Runtime 不再推进），之后按 `SpawnStopRetryBackoff` 退避重试，上限、告警、内存上限、checkpoint 不变。以前 `Shutdown` / `RemoveProgram` 停不下时衍生物留成 running、等调用方重试，Runtime 不再处理；现在照样进 checkpoint，继续 `Advance` 或恢复后都会接着停，调用方仍收到第一个错误，再调一次会立即再请求一次。施法里的停止被拒时 cancel 回调不再跑第二遍，启动失败清理不再跑 cancel 回调。新增停止入口须登记进 `skill/spawn_stop_entries_promises_test.go` 的登记表。
- **skill：破坏性改名，“进程”（process）全部改叫衍生物（Spawn），不保留旧名、不做兼容别名**（维护者第十三轮决定，2026-10-06；线上未部署）：飞行物、法术场 / 光环、召唤物、光束、位移这些施放时生成、之后每个 tick 由技能驱动的东西统一叫 Spawn。技能 JSON、Go API、同步协议、checkpoint、指标一起改，行为不变；checkpoint 版本 3 → 4（旧版本得到 `ErrCheckpointUnsupported`，排空后再升级）。digest 的输入里有这些字段名，所以**全部定义的 gameplay / presentation digest 都会变**：skillcompose 契约按新 digest 重签，旧回放记录不再适用。`proc`（被动触发、`ProcLedger`、`proc_policy`）不是 process，不改。升级时按下表改写技能 JSON、编译环境、Host 实现、客户端对 mutation / 表现的解析和告警规则：

  | 旧名 | 新名 |
  | --- | --- |
  | effect flow `"process": {…}`；`{"type":"modify_process","process":"$process",…}`；引用 `$process` | `"spawn": {…}`；`{"type":"modify_spawn","spawn":"$spawn",…}`；`$spawn` |
  | 快照点 / 求值上下文 `process_start`、`process_step`、`process_callback` | `spawn_start`、`spawn_step`、`spawn_callback` |
  | 编译环境 `process_properties`、`process_kinds`、`motion.process_trajectory_pairs`；`$environment.process_properties` | `spawn_properties`、`spawn_kinds`、`motion.spawn_trajectory_pairs`；`$environment.spawn_properties` |
  | skillcompose 特性 `motion.process`、预算 `processes` | `motion.spawn`、`spawns` |
  | state mutation `process_upsert` / `process_remove`；字段 `process_id`、`process`、`processes` | `spawn_upsert` / `spawn_remove`；`spawn_id`、`spawn`、`spawns` |
  | presentation `process_start` / `process_update` / `process_signal` / `process_stop`；字段 `process_id`、`process_template`、`process_status` | `spawn_start` / `spawn_update` / `spawn_signal` / `spawn_stop`；`spawn_id`、`spawn_template`、`spawn_status` |
  | skillsync 可见性字段 `processes`、`process_spatial` | `spawns`、`spawn_spatial` |
  | Runtime 事件 `owned_process_callback_*`；MemoryHost 事件 `process_stepped` / `process_stopped`；回放记录 `step_process` / `stop_process` | `owned_spawn_callback_*`；`spawn_stepped` / `spawn_stopped`；`step_spawn` / `stop_spawn` |
  | Host `StepProcess(ProcessStepCommand, ProcessHostState)` / `StopProcess(ProcessStopCommand, ProcessHostState)`；`ProcessID`、`ProcessSignal*`、`ProcessStatus`、`ProcessRunning` / `ProcessStopPending` 等 | `StepSpawn(SpawnStepCommand, SpawnHostState)` / `StopSpawn(SpawnStopCommand, SpawnHostState)`；`SpawnID`、`SpawnSignal*`、`SpawnStatus`、`SpawnRunning` / `SpawnStopPending` 等 |
  | `RuntimeOptions.ProcessStopRetryBackoff` / `ProcessStopRetryLimit` / `MaxStopPendingProcesses` / `MaxOwnedProcesses*`；`RuntimeRetentionStats.StopPendingProcesses` / `StopRetryExhaustedProcesses`；`CompileLimits.MaxProcesses` | `SpawnStopRetryBackoff` / `SpawnStopRetryLimit` / `MaxStopPendingSpawns` / `MaxOwnedSpawns*`；`StopPendingSpawns` / `StopRetryExhaustedSpawns`；`MaxSpawns` |
  | 指标 `skill.process.stop_retry_exhausted.total`、`skill.process.stop_pending_dropped.total` | `skill.spawn.stop_retry_exhausted.total`、`skill.spawn.stop_pending_dropped.total` |
  | checkpoint 字段 `processes`、`owned_processes`、`next_process_id`、`process_stop_retry_*`、`max_stop_pending_processes` | `spawns`、`owned_spawns`、`next_spawn_id`、`spawn_stop_retry_*`、`max_stop_pending_spawns` |

  全部导出 / 未导出标识符与改名的 16 个文件；术语。本条之前的 CHANGELOG 条目保留当时的名字。T-288
- **skill：宿主停不下的进程由 Runtime 负责收尾；checkpoint 格式版本 3**（RR-20261006-21 后续，维护者 2026-10-06；RR-20261006-30 / -31）：施法失败时宿主 `StopProcess` 出错，以前 Runtime 把错误还给调用方后就不再管，召唤物 / 区域 / 飞行物一直留在场景里。现在进程标成新状态 `stop_pending`（钉住 cast、ID 不复用、不再步进或跑回调），之后的 tick 按退避重试（`RuntimeOptions.ProcessStopRetryBackoff` 默认 4 tick 起翻倍、`ProcessStopRetryLimit` 默认 10 次），成功后按 `CompletedCastLimit` 回收；到上限计 `skill.process.stop_retry_exhausted.total` 并写 Warn 日志、记录保留；`MaxStopPendingProcesses`（默认 256）封顶，超限丢最早的已告警条目并计 `skill.process.stop_pending_dropped.total`。移交后的进程到期 / 失效时宿主拒绝停止也一样处理，那一次 `Advance` 返回错误、之后照常前进（以前 tick 停在原地，整个 Runtime 冻住，RR-31）。`Host.StopProcess` 必须幂等。客户端会在 state mutation 与 presentation 里看到 `stop_pending`。checkpoint 进程记录与 payload 加字段，版本 2 不再恢复；被钉住的 cast 多于 `CompletedCastLimit` 时也能恢复（RR-30）。
- **nats 驱动自己持有唯一的“已关闭”状态，不再看 nats.go 的连接状态（重构，契约不变）**（维护者方向决定 A，2026-10-06）：nats/driver 的 Close 修过三次（RR-20261004-08、RR-20261006-10、RR-20261006-24 / -26），每次都是把 nats.go 的状态和错误透传、逐个出口补翻译。现在 `Client` 上一个原子标记是唯一判据：Close 一开始就置位，Client / Assembly / JetStream / RPC / 订阅句柄的公开方法入口先查它，已关闭直接返回 `fnats.ErrClosed`；过了入口、在 nats.go 里失败时同样先看它，所以与 Close 并发的调用要么先完成、要么 `fnats.ErrClosed`；`Connected()` 已关闭时为 false。删掉 `closedError` / `connectionClosedError`、`closing` 标记与 `Assembly.closed`。新守卫按源码列出全部导出方法、Close 后逐个断言（新方法不登记就红），在旧实现上找出 `Drain` / `DrainWithContext` / 订阅 `Unsubscribe` 三个同类漏口，一并覆盖。契约内的差别：关闭后的错误不再同时 `errors.Is` 到 nats.go 的 `ErrConnectionClosed`（文本不变）；RPC 停止时在途的 CallAsync 也回同时 `errors.Is` 到 `ErrCancelled` 与 `ErrClosed` 的错误；直接 `Client.Close` 过的 `Assembly.Close` 返回 nil。 · [nats/driver README §5](infra/network/nats/driver/README.md)
- **skill：起过进程的失败启动不再留下进程记录，起过进程的 cast 按 CompletedCastLimit 回收**（RR-20261006-21 / -23，SKILL-1 补测）：enter 里先起 summon / area 进程、之后在提交前失败的施法，以前删了 cast、还了 ID，已停进程的记录却留在被复用的 ID 名下，之后每次 `Checkpoint` 报 corrupt；现在随 cast 一起删除。宿主停不下进程（`StopProcess` 出错）时 cast 保留为 failed、不还 ID，`Start` 返回它的 ID 与原错误（以前返回 0、运行中的记录被下一个 cast 接走）。起过进程的 cast 以前在进程结束后也永不回收（已停的记录被当作引用），超过 `CompletedCastLimit` 后 checkpoint 恢复判 corrupt；现在只有运行中的进程（含移交后仍在运行的）钉住 cast，回收 cast 时它已停的进程记录一并删除。
- **skillsync：presentation reset 的进程条目按增量的 PrimaryTarget 过滤**（RR-20261006-22，SKILL-3 补测）：仍归施法的进程，增量事件的 `PrimaryTarget` 是施法目标，reset 以前把 lifecycle 实体交给 `FilterPresentation`，按 `PrimaryTarget` 决定去留的自定义策略会在 reset 里放出增量里挡住的表现。`skill.ActivePresentation` 新增不序列化的 `PrimaryTarget` 字段，wire 不变；默认 `EntityVisibilityPolicy` 结果不变。
- **activity 协调器按活动组文件核对开窗；`activity.groups_file` 改为必填（行为收紧，破坏性）**（RR-20261006-17，C4 方案的“未做”）：协调器的 `OpenActivity` 在写入任何东西之前要求 Key 的组在文件里、expected 集合里每个 sid 都是该组成员（子集正常——只有活着的服进 expected），否则返回 `ErrInvalid` 并点名文件、组与 sid（以及它实际所属的组）。Mod 把启动时已加载的组经新字段 `activity.Config.Groups` 交给 Service，不需要新配置；生成的协调器配置本来就写了 `groups_file`。后续（维护者 2026-10-06：线上未部署、不做旧版兼容、配置要简单）：`activity.groups_file` 改为协调器必填，缺失或为空时 activity Mod 的 `Init` 拒绝启动，错误点名键名与生成器的默认路径 `configs/activity_groups.yaml`；原先“未设置就不核对”的分支删除。C4 之前生成、没有这个键的工程要补上该键和组文件才能启动协调器。同样不留绕过：`activity.New` 在 `Config.Groups` 为 nil 时拒绝构造（错误点名 `Groups` 与 `activity.groups_file`），`OpenActivity` 的 nil 不核对分支删除；手工装配 `activity.New` 的调用方要传 `Groups`（`LoadGroupsFile` / `ParseGroups`），生成的 game 测试改为读组文件构造内存协调器。
- **nest 派发器停止后删除自己的 `nest.dispatch.*{dispatcher}` 序列**（RR-20261006-18，第十二轮 O3）：派发器 `OnInit` 时按名字登记，`OnDestroyWithContext` 排空返回 nil 之后撤销，同名的最后一个撤销时删掉 `queue_len` / `worker_num` / `fast_continuations` / `delayed_messages` / `slow_reroute.total` 里带它名字的序列；停机超时不删、重试排空后再删；上报与删除互斥，不会删完又被建回来。生产 NestMgr（都叫 `nest`）运行期间不变。
- **可靠 RPC 的 `method` 指标标签有界**（RR-20261006-19，第十二轮 O3）：method 没有注销，所以不删除而是限界。被调方的 `bus_rpc_request_total` / `bus_rpc_consumer_delivery` 只用本进程 `HandleRpc` 注册过的方法作标签，envelope 里的其他名字记 `method="_unregistered"`（日志仍是原名）；调用方的 `bus_rpc_pending` / `bus_rpc_call_total` 每个 Bus 至多 256 个不同方法有自己的标签，之后的新方法记 `method="_other"` 并 Warn 一次，调用本身不受影响。框架生成的客户端全仓 57 个方法，不会触发。
- **saga 步骤收件箱改为每个操作一份状态文档；存储形状改变，不兼容 v1.22.0 及以前的收件箱数据**（维护者决定“直接改成一份状态文档”，2026-10-06）：原生（`DataEngineStepInbox`）与 Mongo 步骤（`MongoCommandInbox`）共用的收件箱不再每次尝试写一份 claim、再按操作查询筛选，而是每个操作实例（`IdempotencyKey`）只有一份状态文档：当前尝试的租约（持有者、token、到期、代际、结论）、最近两生的拒绝、最近 16 个被接替的尝试，Reserve 只读这一份、以 `version` 做 CAS 写回；原生投影的 lease fence 直接匹配它的顶层字段，Mongo 步骤的生效点是对它的条件写。**行为不变**：至多一次、在途等待、截止后接替与 fence、截止前生效、按代际回放拒绝、Reserve 事务 + 执行事务都照旧（全部既有回归不改断言通过，跨进程强杀每个操作恰好一次提交）；尝试次数与 Resume 次数不再进入判定，RR-20261006-15 / -16 的上限（`maxDecisiveOperationClaims` 4096、`maxLegacyOperationClaims` 8192）、`outcome` 字段与索引 `by_operation_decision` 一并删除。**存储**：新集合 `_dataengine_step_operations` 与 `<收件箱集合>_operations`（只有 TTL 索引），旧的 `_dataengine_inbox_claims` / `<收件箱集合>_claims` 不再读写；回执、协调器记录、tombstone、wire 不变。**升级要求**：不支持与旧步骤进程混跑（维护者决定，线上未部署）——步骤服务先停旧再起新，原生步骤进程先排空 WAL，清空或丢弃旧 claims 集合。指标 `dataengine.fence.skipped.total` 的 `resource` 标签随之变为 `_dataengine_step_operations`。（已随 saga 第 4 批删除，链接指向删除前的固定提交）。
- **glsvet：组件字段写提示（A1 盲区）**（维护者第十三轮决定 A）：组件把事务会改的状态放在普通字段里、也不登记 undo 时，handler 失败或提交被拒后这些字段静默不回滚，以前 glsvet 只看 undo 登记、对此不报。现在组件方法（`OnInitFinish` / `OnDestroy` 除外，跟进一层同包 helper）给组件自身字段赋值或改字段里的 map / slice 元素时打印 `hint:`；DAO 句柄（类型名以 `Dao` / `DAO` 结尾）与函数类型字段不提示，确属缓存的字段在声明上一行或行尾写 `//roost:cache` 豁免。只提示、不计入失败、退出码不变；全仓、示例与生成的 game-demo 均 0 条。glsvet 改为带注释解析，`//roost:nest` 文档标注从此对名字不以 `handler` 开头的函数也生效（本仓与 game-demo 无新违例）。
- **平台支持写明：Windows 不保证正确。** 正确性只在 Linux（生产）与 macOS（开发）上保证和验证；Windows 保留编译、CLI 制品与 CI 兼容性 job，但信号 / 进程树、`project sync` 暂存目录、autocrlf、hotcode 插件等未在真实 Windows 上验证，已知问题（W-2026-10-04-05、外部验证 E25 / E27 的 Windows 部分）暂存不修。见 README“平台支持”与 DEPLOYMENT 开头（维护者 2026-10-06）。

- **Ops：`Authorization` 必须带 `Bearer ` 才算 admin token**（维护者第十二轮决定，N01b 观察 O-P1）：以前 `Authorization: <token>`（不带 scheme）也能通过 `/admin/*`。现在 Authorization 只认 `Bearer <token>`（scheme 大小写不敏感，RFC 7235），不带 scheme 或别的 scheme 一律 401；`X-Admin-Token: <token>` 不变。**行为收紧**：用裸 token 调 admin 的脚本改成 `Authorization: Bearer <token>` 或 `X-Admin-Token`（T-279）。
- **`/readyz` 每个 checker 有短期限，卡住的报 Fail**（维护者第十二轮决定，N01b 观察 O-H1）：`health.Registry.Snapshot` 改为并发调用全部 checker，每个最多等 `health.DefaultCheckTimeout`（1.5s，`SetCheckTimeout` 可改），到期未返回记 Fail，`error` 写明期限与已跑时长。以前串行用请求 ctx，一个不返回的 checker 让 `/readyz` 一直挂着、每次探针多留一个卡住的 handler。同一个 checker 同一时刻只有一次调用，后来的探针等同一次调用。Redis / Mongo / etcd checker 自带的 2s ping 超时被截到 1.5s（T-280）。
- **saga Mod 启动时校验效果流保留期与完成回执 TTL**（O-S5-2，维护者第十二轮决定）：结果效果流就是 DataEngine 的效果流（同名，缺省 `ROOST_EFFECTS`）时要求 `saga.completion_receipt_ttl > dataengine.effects.max_age`，否则 Init 报错并点名两个键与取值。缺省 720h > 168h 不受影响；回执比流里的结果先过期时，迟到的重投只能 Term（T-281）。
- **启动期建索引遇到 Mongo 选举做有界重试**（O-M6-5，维护者第十二轮决定）：`EnsureIndexes`（DataEngine、Remote owner、saga、效果收件箱的启动 DDL）遇到 `InterruptedDueToReplStateChange` / `NotWritablePrimary` 等换主错误码时，每个索引各自最多 10 次、间隔 1s 重试（预算按索引计，不是整次调用：一次建 N 个索引且每个都撞上选举时最坏约 N×10s，实际受调用方的启动期限约束，期限先到以期限为准），计 `mongo.ensure_index.election_retries.total`；用完或 ctx 先到期返回 `mongo: replica set primary election did not settle …`（原错误在链里）。以前 owner 启动撞上选举直接失败。私有副本集 stepDown 实测：修前第 9 次初始化报 `InterruptedDueToReplStateChange`，修后 6 轮选举期间全部成功（每轮重试 1 次）（T-282）。
- **CAS 冲突率在 versionstore 统一计数**（维护者第十二轮决定，N06 观察 2）：`versionstore.RedisStore.Update` 每次 compare-and-set 计 `versionstore.cas.total{store,result=applied|lost}`，预算用尽计 `versionstore.conflict.total{store}`（store 是键前缀）；rank 自己的 CAS 循环经 `versionstore.CountCompareAndSet` / `CountConflict` 计到同一处。chat 不再对 `ErrConflict` 报 `conflict:append` / `conflict:prune`，rank 不再报 `conflict:submit`（`servicemetrics.Conflict` 只留给业务冲突）。按这几个 op 做的看板 / 告警改查 `versionstore_conflict_total`（T-283）。
- **loadtest 运行的指标序列随运行记录删除**（维护者第十二轮决定“metrics 按标签删除”，N12 观察 O2）：新增 `metrics.Registry.DeleteSeries(name, labels)` / `metrics.DeleteSeries`，按标签删除序列并归还每指标名额（空标签不删任何东西），`SeriesCount()` 返回序列数。loadtest Manager 在运行被挤出历史（`HistoryLimit`，缺省 20）时删掉带它 `run` 标签的全部 `robot.runner.*` 序列；长期运行的控制面序列数不再随运行次数增长。
- **生成配置写出 `remote_entity` 的新键**（收尾第 2 批 A8）：新生成工程的开发配置、生产示例与 k8s Secret 示例带上 `cached_max_staleness`（30s，等于 `snapshot_cache_ttl`）、`snapshot_interest_per_consumer`（0 = subs / 16）、`snapshot_l2_tombstone_wait_replicas` / `_timeout`（1 / 50ms）与 `mirror.shutdown_timeout`（5s，只有只读的 `RemoteMirrorMod` 读），取值按 core `DefaultConfig` 与 kit 缺省核对、附中文注释。生产化只把独占一行的 `replicas: 1` 改成 3，墓碑 `WAIT` 的副本数不再被一起改掉。已有工程的配置不回写。
- **生成 TCP 的配置上限逐条点名报错**（收尾第 2 批 A9）：`validateConfig` 不再只回一句 “addr, limits and timeouts are outside safe bounds”，而是一次报全每个越界的 `player_access.tcp.<键>`、当前值与范围；`max_connections_per_ip` / `max_handshakes` 超过 `max_connections`、`login_timeout` 超过 `dispatch_timeout` 时同时点出被约束的键与理由。接受 / 拒绝的边界不变。生成用例 `TestAnOutOfBoundsSettingIsRefusedByName`；同批新增只加测试的 `TestADispatchTimeoutBoundsTheWaitNotAnUncooperativeHandler`（A15：handler 不配合 ctx 时预算只界定等待、不界定工作，名额在 handler 返回且连接结束后才归还）。
- **skill：summon 进程不再接受 `duration_ticks` 与 area 成员字段**（O22，维护者第十二轮决定）：summon 的寿命一直是 spawn 效果的 `duration_ticks`，进程自己的 `duration_ticks` 从不被读（负数也能编译）；写了 `area` 的 summon 编译通过、启动即 `ErrProgramInvariant`。现在这几个字段编译期报 `MOTION_INVALID`，删掉即可，行为不变。
- **skill：同一状态的 checkpoint 字节确定**（O7）：`ActivePolicies`、`ProcLedger`、`RootEventCounts`、`AbilityByProgram` 改为按键排序写出（以前按 map 顺序，两次 Checkpoint 的字节与 Checksum 不同）。格式与版本不变，恢复与列表顺序无关，新旧版本写出的 checkpoint 双向可读。
- **skill：result 分支 / status 实例消费流程的诊断文案改为“不能挂起或启动带 on 回调的进程”**（O29，只改文案）：spawn 加不带回调的进程一直可以编译并照常启动。O15～O17、O27、O28 保持行为，写进[作者文档](docs/skill/skill-casting-and-combat.md)“进程、运动与 temporal 的既定语义”。
- **cfggen：globals 支持 `required` / `min` / `enum`**（维护者第十二轮决定）：生成为 `ObjectDef.Rules`，configdata 每次 Load / Reload 用与 tables 相同的 `configdata/rules` 检查，违反时启动失败、reload 被拒且旧快照不动；生成期用同一个 `rules.Rule.Validate` 检查规则声明。`unique` / `ref` / `index` 在 globals 上仍报错；已有 meta 的输出逐字不变。
- **owner 同 sid 重启后第一笔写立即接管上一代的 Remote 实体锁**（O-M6-6，维护者第十一轮决定）：以前 owner 被强杀后同 sid 重启，第一笔写要等旧进程持有的共享锁过 `remote_entity.lock_ttl`，期间锁的重试预算用完报 `versioned lock not acquired`，Request 先到截止则是结果未知、朴素重试会多写一笔。现在 App 单实例锁启用时登记 `app.ModSingletonIncarnation`（锁键、sid、本次启动的 token），`RemoteEntityMod` 交给 Remote（`AssemblyDeps.Incarnation`），取锁 token 带上 sid 与进程代际；取锁脚本见到同一单实例锁持有者上一代留下的 owner 就当场接管（与过期后取锁同一分支：fence 递增，随后 Mongo 许可换代，上一代的许可 / 续期 / 释放失效）。别的 sid、旧格式 token、`singleton.enabled=false` 一律不接管，照旧按 TTL。私有环境 S1：修前重启后的写 2408ms（等旧租约），修后 33ms、无多写。计数 `remote_entity.lock_takeover_total`（T-207 补充）。
- **owner 同 sid 重启后推送立即恢复**（O-M6-1，维护者第十轮决定）：重启的 owner 兴趣表是空的，以前要等只读方的下一次续租（缺省最长约 15s），期间读取只靠陈旧上限回源。现在 `Assembly.Start` 订阅确认后在新主题 `remote_entity_interest_refresh` 广播一条“请重新续租”，只读方（`SnapshotClient`，推送开着时订阅）把本机仍有效的兴趣经同一续租入口（代际、O4 配额、撤销水位都不绕过）立即续租一次；请求合并、两次遍历间隔不小于 1s，已 release 的 key 不复活。wire 只新增主题：旧只读方不订阅、按原周期收敛，旧 owner 不发、新只读方不变。指标 `remote_entity.remote.interest_refresh_*`（T-278）。
- **L2 墓碑写入后 `WAIT` 副本确认**（O-M6-3，维护者第十轮决定）：带版本删除（墓碑脚本）成功后，在同一连接上对该键所在的主节点发 `WAIT`（新键 `remote_entity.snapshot_l2_tombstone_wait_replicas` 缺省 1、`remote_entity.snapshot_l2_tombstone_wait_timeout` 缺省 50ms、上限 1s，0 个副本关闭）；主节点没有副本时自动不等。确认不足或出错不回滚、不报错，只计 `remote_entity.snapshot_l2_tombstone_wait_total{result}` 并限频 Warn（T-277）。普通快照写入不变。私有环境确定性复现：复制滞后时写墓碑后立刻提升副本，修前新只读方读到已删除实体，修后墓碑仍在。新驱动能力 `fredis.ReplicatedEvaler` / `driver.Client.EvalReplicated`（WAIT 不重放、出错归“复制结果未知”，见 `redis/driver/README.md`）；core 新构造 `NewSnapshotL2StoreFromConfig`（`Assemble` 与 `RemoteMirrorMod` 使用；旧构造不等副本）。

### Fixed

- **带索引的 compare-and-set 在索引分数为 NaN 时发出前拒绝，不再“值写入、索引没动、返回错误”**（RR-20261006-35）：`compareAndSetIndexedScript` 先 SET 后 ZADD，Redis 的 ZADD 拒绝 NaN 时 SET 已执行且脚本不回滚，破坏“索引当且仅当值写入时移动”。`redis.CompareAndSet` 现在对非删除的 NaN 分数返回 `ErrCASInvalidCommand`、什么都不发；`±Inf` 照常。
- **skill：源文档 digest 改为逐字段的规范表示，全部定义的 `SourceDocumentDigest` 会变化**（RR-20261006-33）：之前是 `json.Marshal(Definition)` 的摘要，接口值（效果、策略、输入、形状、过滤器……）不带具体类型、`json:"-"` 字段（消耗数量、cast window 的 windup / recovery 表达式）被跳过，只把 `set_memory` 改成 `add_memory`、只改消耗数量，源文档 digest 都不变。现在接口值先写具体类型名，结构体写全部字段，不看 json tag。**升级后全部定义的 `InspectIdentity(...).SourceDocumentDigest` 改变**（例 `owned_trap.json` `755f1b5c…` → `ae66782e…`）；gameplay / presentation digest 不经过它、不变，checkpoint、Program 查找、skillsync / skillcompose 契约不受影响。保存了旧值做比对的调用方第一次比对会认为全部源文档变了。
- **skill：`Shutdown` / `RemoveProgram` 在宿主拒绝停止、待停止条目到达上限时不再空指针 panic**（RR-20261006-34，`3fad5b6e` 停止入口统一引入，未发版）：前一个衍生物被拒、转入待停止时，`MaxStopPendingSpawns` 删掉的可能正是同一轮列表里后面的记录，循环取回 nil 后直接读字段。现在跳过被删的记录（Runtime 已告警、不再负责它），入口照常返回宿主的错误。
- **loadtest 的分位数不再取桶上界；阈值失败点名哪条阈值、实际值多少**（RR-20261006-27，真实进程演练 ⑤）：`metrics` 直方图记最小 / 最大观测值，`HistogramQuantile` 的插值区间收在观测范围内——以前排名落在桶内最后一个样本时估计就是桶上界（最多两倍），10 个机器人的 p95 = 最慢机器人所在桶的上界，两个 game 同机时整次运行 9.6s、p95 却报 16.384s，超过缺省 `-max-p95 16`、全部成功仍退出码 1；落进溢出的排名以前返回 65.536s，现在插到最大观测值。`ThresholdResult` 多 `samples`，阈值失败时 `RunSnapshot.Error` 是 `threshold violated: p95 = 17.2s > max 16s (10 samples)`，生成的 loadtest 退出行带上它。
- **生成工程可以整体切到 Redis Cluster**（RR-20261006-28，真实进程演练 ⑥）：`env: production` 的 Redis 要求改为 `redis.addr` 或 `redis.cluster_addrs`（以前只配 Cluster 的生产配置启动失败）；`cluster_addrs` 的解析收到 `app.RedisClusterAddrs`，`kit/mods.RedisClusterAddrs` 转调它。生成的 `cmd/accountctl` 加 `-redis-cluster`（以前只有单机客户端，对着 Cluster 只有槽恰好在所连节点上的键写得进，其余 `MOVED`），`deploy/dev/run.sh` 读到 `cluster_addrs` 时用它。切换清单（hash tag、`lock_key`、game 配置里的同名前缀）见 USER_GUIDE“生成工程切到 Redis Cluster”。
- **game-demo：活动窗口开头几秒的通关也计入活动**（RR-20261006-29）：窗口由 game 的循环每 5s 开一次，边界后最多 5s 里通关得到 `activity: not found`、贡献丢掉、`finish_dungeon` 回不出窗口 id，机器人判失败。`Contribute` 现在遇到窗口不存在时用同一个幂等的 `OpenActivity` 开窗再记（Activity 开关关着时不开）。
- **nats：关闭之后的订阅、JetStream 与 RPC CallAsync 也返回 `fnats.ErrClosed`；排空被硬关后 `Connected()` 不再报已连接**（RR-20261006-24、RR-20261006-26，真实进程演练第 4 项在真实 NATS 上发现）：RR-20261006-10 只映射了 Publish，`Subscribe` / `QueueSubscribe`、`JetStreamClient` 的 `EnsureStream` / `Publish` / `Subscribe` 与 `CallAsync` 的收件箱错误原样返回 nats.go 的 `ErrConnectionClosed`，RPC 停止后的 `CallAsync` 只回 `ErrCancelled`。现在都同时 `errors.Is` 到 `fnats.ErrClosed` 与原错误（`CallAsync` 仍 Is `ErrCancelled`），关闭后的 Publish 错误文本不再重复 `nats: connection closed`。nats.go 的排空协程在硬关后还会把状态翻回 `DRAINING_PUBS` 最长约 5s，驱动的 `Connected()` 改为 Close 之后一直为 false。
- **app：停机 hook 超时的错误点名卡住的 hook**（RR-20261006-25，NC-231 真实进程演练）：错误由 `lifecycle service.stopping hooks did not return …` 改为 `lifecycle service.stopping hook "<名字>" did not return …`，随 `app run failed` 写进文件日志；`lifecycle.Registry` 新增 `EmitAllWatched`。
- **goroutine：`TaskPool.GetStats` 不再瞬间读到结束数大于提交数**（RR-20261006-20，维护者决定 NONCORE-46 选 A）：`Submit` 以前入队后才加 total，任务可能在两步之间执行完；`GetStats` 以前先读 total 再读结束数。现在先计提交再入队（入队被拒时撤回），读时先读 completed / failed 再读 total，保证 `completed + failed ≤ total`；不加锁。
- **saga：升级前就卡住的步骤升级后能执行；按操作的 claim 查询在服务端也有界**（RR-20261006-16；RR-20261006-15 复核补修）：RR-15 让不带 `outcome` 的旧 claim 全部读出、与新 claim 共用 4096 上限，而修前进程看到 4096 份时还会再写一份，升级前卡住的操作有 4097 份旧 claim，升级后照样 `ErrConflict`；混跑中旧进程把操作写到 4097 份后新进程也卡住。现在旧 claim 单独计数、上限 8192。另外实测 RR-15 的查询在服务端仍检查这个操作的全部 claim（10000 份时 Reserve p50 15.7ms），claims 集合加索引 `by_operation_decision (namespace, operation_key, status, outcome, incarnation)` 后只碰有影响的 claim（1000～10000 份都约 9.5ms），`Handle` 基准无可见写入代价。**滚动升级**：修前进程实跑混跑验证，新旧步骤进程可以同时处理同一操作，至多生效一次；旧进程在累积超过 4096 份的操作上仍报 `ErrConflict`（不写任何东西，重投由新进程处理），步骤进程尽快全部升级，claims 集合很大时可在发布前手工建好新索引。
- **saga：同一步骤的尝试跨 Resume 累积后不再永远 Reserve 不了**（RR-20261006-15）：步骤收件箱按操作查询以前取全部 claim、超过 4096 份就报 `ErrConflict`；每生最多 1000 次尝试、Resume 不限次数、claim 保留 `receiptTTL`（缺省 30 天），几次 Resume 之后这一步修好原因也执行不了。现在 claim 标记 completed 时写 `outcome`（`success` / `refused` / `retryable`），查询只取 pending、任何一生的成功、本生的拒绝与没有 `outcome` 的旧 claim，结果集与尝试、Resume 次数无关；`operationSuccess` 改用同一查询、超限报错而不是截断。持久格式只增，旧进程忽略新字段。
- **saga：协调器写记录的守卫改为结构性约束**（RR-20261006-14）：原守卫按语法只查 Engine 方法，包级 helper 清空请求的 `CloseOperation` 后自己调 `Store.Apply` 也能通过。`stepTransition` 改为 Engine 方法、自己调 `Store.Apply` 并按 before 与原因重写代际，出口拿不到可改写的请求；守卫改用 `go/types` 检查全包非测试代码（请求只能在 `stepTransition` 里产生、任何地方不能改写、`Store.Apply` 只在那里调用）。无行为变化。
- **nest 派发取锁只用 Guard 作用域里的 Guard，取锁与组迁移重试不再归还 Guard**（RR-20261006-12，来源 W-2026-10-06-01）：没有 Guard 作用域时，`releaseDispatchLocks` 会把调用方的 Guard 整个放回池，组迁移重试先归还一次、成功后再归还一次，池里同一个 Guard 两份，之后两个快 worker 共用它、互相解对方的实体锁（收尾第 4 批 A2 的 `-shuffle` 失败）。现在派发取锁要求当前 goroutine 的 Guard 作用域（生产入口都在 `runNestLogic` 的作用域里，行为不变），没有时取锁前返回错误；释放只放本次取得的实体锁，Guard 只由作用域归还一次。
- **glsvet A1 提示跟进一层同包 helper**（RR-20261006-13）：组件方法调用同包里直接登记 undo（`RecordUndo` / `RecordUndoToken` / `DeferRollback`）的包级函数时也打印 `hint:`，与停止类函数提示的做法一致；不跟方法调用（避免把组件调 DAO setter 误报），只跟一层。全仓与 codegen testdata 修前修后都是 0 条 A1 提示。
- **RR-20261006-11 / RR-20261005-01 的未验证项闭环**（无行为变化）：兴趣表经未导出时钟字段补溢出水位到期用例；真实 NATS 上核对兴趣复制 handler 出错时 JetStream 是 Ack（不重投、不 Term），与设计一致，写进 ；RR-20261005-01 的回归在 C4 后由活动组文件用例兑现，新增“组上限不超过一次 Live 上限”守卫。
- **兴趣表满时 release 仍挡住迟到的旧续租**（RR-20261006-11，P3）：带代际的 release 撤销一个还不存在的条目（续租还在路上或曾被拒）而兴趣表已满时，以前只撤销、不留撤销水位，表里随后空出一格，撤销之前发出的续租就复活 consumer 已撤销的租约（owner 继续推送、占配额与容量，最长一个 `snapshot_interest_ttl`；推送内容仍经 L2 版本准入）。现在改记每个 consumer 一个的溢出水位（代际上限 + key 指纹位图，存活一个兴趣 TTL，不占表容量）。同批：B2 写入点封闭清单加 AST 守卫，`RemoteSnapshotRead.After` 注释与 MIRROR-M6 / USER_GUIDE / B2 文档按源码更正。
- **驱动与 Mod 的 Close 统一口径：重复 Close 幂等返回 nil，Close 之后的调用返回已关闭错误**（RR-20261006-10，来源 W-2026-10-06-02）：**行为变化：单机 redis 重复 Close 不再返回 `ErrClosed`**（与 Cluster 一致返回 nil），第一次的错误只报给第一次调用；etcd Client 与 kit 单实例锁 store 第一次 Close 出错后再调返回 nil（原来粘滞返回同一个错误）；nats `Assembly.Close` 的终态 `ErrClosedUndrained` 只报一次、之后 nil。并发 Close 的后到者等第一个做完（mongo / nats / Mod 在自己的 ctx 内等）；kit Redis / Mongo / Nats Mod 的停止入口串行化，修掉并发调用的数据竞争。Close 之后：etcd Client 的调用立即返回 `fetcd.ErrClosed`（原来阻塞到截止时间）；nats `Publish` 立即返回、可 `errors.Is` 到 `fnats.ErrClosed`；redis 锁遇 `ErrClosed` 不再记成结果未知（原来第二次 Acquire 起返回 `ErrDistLockStateUncertain`）。契约表见 [redis/driver README“关闭客户端”](infra/storage/redis/driver/README.md)。
- **示例可运行性与发版前验证跟进**（2026-10-06 v1.23.0 发版前验证）：`examples/` 模块 go.sum 补上 robot / nettransport 新依赖的条目（之前 `GOWORK=off` 下 `go run ./robotdemo` 编译不过）；saga `TestAssemblyConsumesNativeNestCompletionEffects` 的偶发失败是用例假设“收下结果后记录不再 waiting”，而协调器会立即派发下一步（`-cpu 1` 加压 8/480），断言改为第 0 步已收下、回执已写；`scripts/mirror-local.sh` 的 Cluster 就绪判定加上“每个主节点有 online 副本”，之前副本还在全量同步时墓碑 WAIT 被跳过。
- **robot：Stage 先缩后扩不再复用刚停掉的机器人的序号与 PlayerID**（RR-20261006-09，N12 O9，维护者第十二轮决定）：序号只增不回收；有过缩扩的 staged 运行会用到超过 `Count` 的序号，自定义 `IdentityProvider` 要覆盖到。
- **global：`Bind` 结果未知后用同样参数重试按幂等成功**（RR-20261006-05，收尾 A7）：以前 `Create` 没建成就报 `ErrConflict "already bound"`，写已落库、回复丢失后重试同一个 `Bind` 会被告知“已绑定”。现在读回已存绑定，group 与 globalSID 都一致时返回它（计 `replayed:bind`），不一致才报冲突，错误里带上已存的 group / sid。
- **saga：步骤预算遇到只差大小写的类型 / 步骤名报歧义错误**（RR-20261006-06，收尾 A12）：viper 把 `saga.steps` 的键折成小写，以前已知表也按小写建，`gift_item` 与 `Gift_Item` 这类名字后注册的静默覆盖先注册的。现在 `StepBudgetsFromConfig` / `SagaMod.Init` 直接报错（与 configdata 大小写敏感一致），同名重复不算冲突。
- **app：关闭文件日志之前写出最终错误**（RR-20261006-07，收尾 A13）：生成的 main 在 `run` 返回、文件日志已关之后才打印 `server exit`，启动阶段失败（Mod Init / Provide / Start、单实例锁、业务时间检查）在日志文件里没有退出原因。现在 `run` 出错时先 `slog.Error("app run failed", "err", …)` 再关闭文件日志，带上停机期间并入的 RuntimeFailure。
- **mongotest：`$in` 接受具名切片与整型切片**（RR-20261006-08，收尾 A14，O-S5-6）：替身以前只认 `bson.A` / `[]any` / `[]string`，`saga.MongoStore.ClaimDue` 的 `$in []Status` 在替身上报 ErrUnsupported。现在按 reflect 展开切片 / 数组、元素按底层类型比较（与驱动编码一致），元素恰为 `byte` 的仍按二进制拒绝；saga 用例去掉绕行、改走完整的 `ClaimDue`。
- **nest 用例在 `-shuffle` 下互相污染**（收尾 A2 / A3）：`group_lock_test` 在没有 Guard 作用域的 goroutine 里取锁，组迁移重试把同一个 `EntityGuard` 两次放回池，之后两个快 worker 共用一个 Guard、互相解锁，排在后面的 `TestSymmetricCrossCreatePairsResolveWithinRequeueBudget` 失败或挂死。用例改为先建作用域（glsvet `-tests ./framework/nest` 也不再报）；目标用例失败时放行闸门、停机有上限，不再挂到包超时。生产调用方都在作用域里，不受影响。
- **skill：默认值为 null 的实体持久状态可以 `modify_state set`**（RR-20261006-02）：以前 Runtime 把 null 默认值按 null 类型交给 Host，MemoryHost 的 `set` 比较前后类型，第一次写入每次报 `ErrRuntimeTypeMismatch`。现在状态默认值缺省时按 state 声明的类型交出（shared 状态同样），Program 与摘要不变；状态事件里缺省的 Before 改为声明类型。
- **skill：checkpoint 恢复拒绝 `phase_timeout` 任务**（RR-20261006-03，O20）：phase 计时保持编译期拒绝（B3④），Runtime 从不调度这类任务，恢复时出现即 `ErrCheckpointCorrupt`；删除内部的 `phaseTimeoutTask`。checkpoint 版本不变，已发布版本产生的 checkpoint 不含该任务。
- **skillsync：文件 outbox 打开时清理崩溃遗留的临时文件**（RR-20261006-04，O6）：写入中途崩溃留下的 `outbox-<数字>.tmp` 以前永不回收；现在 `NewFileOutboxStore(WithOptions)` 删除名字精确匹配的普通文件（目录、符号链接、其他名字不动）。同一目录不能有两个在写的 store。

### Added

- **saga：重开可观测，新增 `saga.reopened_total{saga_type,from_status,reason}` 与 `Stats().Reopened`，每次重开记 WARN**（维护者第十三轮“saga 迟到成功重开终态”选 A，2026-10-07）：saga 方向 ④ 让 `Failed` / `Compensated` 因放弃后迟到的正向成功被重开补偿（`reason=late_success`，`from_status` 为原终态）；`ManualRequired` 期间记下的迟到步骤在 `Resume` / 人工 `Compensate` 时先补，同样计一次（`reason=resume` / `compensate`，`from_status=manual_required`）。WARN `saga: reopened to compensate a step that took effect after the coordinator abandoned it` 带 saga id、类型、原终态、迟到步骤、原因；那一步补完记 INFO。saga 没有终态推送机制，SAGA.md 新增「运维观察」写明业务怎样识别重开（读到终态时记下 `Version`，变大就按新状态重做），T-292。kit saga Mod 健康消息多 `reopened=`。
- **根包文档相对链接门禁 `TestTrackedMarkdownRelativeLinksResolve`**（RR-20261006-10 同批）：扫全部跟踪的 `*.md`，相对链接必须指向跟踪的文件或目录；显式豁免 `artifacts/` 目标与 `docs/history/`。起因是合仓后 `skill/README.md` 52 个链接仍按旧仓布局写、全部落空，已改对，另修 6 处旧路径。
- **示例实跑门禁 `TestExamplesRun`**（根包）：穷尽发现所有 `examples/` 下的 `main` 包，`GOWORK=off` 在各自模块里编译并运行，要求退出码 0、带超时；新示例须登记，只有需要外部依赖的才允许写明理由跳过。起因是 A1 之后 `skill/examples/statusbridge` 一运行就 panic 而 build / vet / 测试全绿。另补三条真实依赖用例：global `Bind` 同参数重试（RR-20261006-05）在真实 Redis 上、saga 结果消费者在真实 NATS 上的 nak 退避与 MaxDeliver、Redis Cluster 槽位迁移（ASK / MOVED）中的 Remote 快照 L2 读写与墓碑 WAIT。
- 文档（收尾第 1 批）：`docs/DEPLOYMENT.md` §7.1 写明从 v1.20.0 之前升级后手工删除旧 `<global.key_prefix>:lease:*` 键（无 TTL，不再读写）；`redis/driver`、`mongo/driver` README §5 写明 Close 的重复调用 / 出错后再调用行为（实测，单机与 Cluster 不一致登记 WANTED W-2026-10-06-02，代码未改）；`bus.ReliableStore` 注释写明 inbox 去重契约；USER_GUIDE 写明 L2 落后于权威时读者看到旧值的上界（缺省约 5m30s）。新增外部验证清单。
- `app.business_time.advance_failed.total`：运行中推进业务时间高水位失败的次数（维护者第十二轮决定），之前只有 Warn 日志（T-284）。
- game-demo 仪表盘“事件链与配置”行新增“配置撤回”面板，按 `trigger` 显示 `configdata_rollback_total` 5 分钟内的次数（可观测性 README 已列出该指标，此前没有面板，维护者第十二轮决定）；demo 测试断言面板存在且 kit/configdata 仍以这个名字计数。
- game-demo 仪表盘新增“场景复制会话”面板，按 `reason` 显示 `scene_session_reopen_failed_total` 5 分钟内的次数（收尾第 2 批 A17，RR-20260927-19 的指标此前只在可观测性 README 里列出）。导出名与面板查询已在生成工程里核对。
- `codegen/scripts/full-scenario-adds.sh`：framework-compat full 场景的 add 序列只定义这一处，CI 与本地 `codegen/scripts/source-head-check.sh` 共用；本地脚本去掉吞掉失败的 `|| true`，并补齐了此前缺的 component / dao / handler / protocol / endpoint / rpc / `project sync` 步骤（收尾第 2 批 A11，根包门禁 `TestFullScenarioAddSequenceIsDefinedOnceAndNotSwallowed`）。
- **combatcomponent：属性投影入口 `CombatComponent.ProjectAttributes`**（N09 O2，维护者第十二轮决定“组件给投影入口，投影交业务”）：以前 buff / 属性修饰只改 AttributeSet，伤害管线读的 `Combatant.Armor` 等字段不变，buff 对伤害没有效果。业务给一个纯函数（哪个属性写到哪个伤害字段），组件在装上时、`OnInitFinish`、以及每个改属性 base 或 buff 的 mutator 末尾同一事务里把投影写进 DAO 的 vitals，回滚随 DAO（A1）。示例 `skill/examples/statusbridge` 改用它（并修掉 A1 之后在事务外调用即 panic 的问题）。
- `scripts/mirror-local.sh test-core`（remoteentity 的私有环境集成用例）、`fault redis-cluster-stop-replica` / `redis-cluster-cont`；`ROOST_MIRROR_LOCAL_ONLY` 支持逗号分隔多个场景（例如 `S1,S7`）。

## [v1.22.0] - 2026-10-06

> 版本说明：下一轮规划（`docs/review/NEXT-ROUND-PLAN-2026-10-06.md`）三项落地。**业务时间只许前进**：App 在 Redis 持久化业务时间高水位，非生产偏移回调超过 1 分钟拒绝启动，并删除只为“偏移回调”存在的拆分（activity / mail 的 `SystemNow`、`mail.RedisConfig.StorageGrace`，均为 v1.21.0 新加；`DefaultEnvelopeStorageGrace` 更名 `EnvelopeStorageGrace`）。**configdata 键大小写敏感**：只差大小写的键在 Load / Reload / DryRun 整次拒绝，tablegen CSV 表头同样精确。**Mirror 第 6 步本机替代**：`scripts/mirror-local.sh` 私有依赖故障矩阵与同机性能对照，并修复 RR-20261006-01（删除 Managed Remote 实体报“结果未知”且不发布墓碑）。**破坏性变更**：上述 v1.21.0 字段删除（手工装配者删掉对应行即可）；大小写不一致的配置数据启动 / 热更失败。生成器 Core 下限不变（v1.21.0）；已生成工程不迁移。

- **configdata 键大小写敏感**（维护者 2026-10-06，行为收紧）：数据文件里的键必须与字段的 json 名逐字一致（嵌套对象同样）。只差大小写的键（`Level` 对 `level`）或一行里同一字段的几种拼写，在 Load / Reload / DryRun 整次拒绝、旧快照保持，错误是 `*configdata.RuleError`（`Rule` 为 `case`）：`table monster row 1 (key 1) field level: case: key "Level" must be spelled "level"`——以前 encoding/json 大小写不敏感地接受，几种拼写按文档顺序取最后一个。`FieldRule.Field` 也要逐字是 json 名，否则注册失败。未声明的键维持原样（宽松忽略、严格模式拒绝）。`configdata/rules` 删除 v1.21.0 的大小写变体选择逻辑（`Rows` 不再预处理，`Lookup` 逐字匹配），新增唯一的拼写规则 `MisspelledKey`（及 `CheckKeys` / `CheckObjectKeys` / `CaseError`）。tablegen 的 `-check` 用同一条规则；CSV 转换与生成的 `Convert<Type>CSV` 拒绝只差大小写的表头（以前被当成未知列跳过、值丢成零值）。以前能加载的、键只差大小写的配置数据现在启动 / reload 失败，改成声明的拼写即可。
- **业务时间只许前进（偏移不得回调）**：同一套部署的业务时间（真实时间 + `time.logic_offset`）不能回到它已经到过的时刻。App 在单实例锁之后、任何 Mod Init 之前读协调存储里的部署级高水位（`<singleton.key_prefix>:business_time`，不过期），按新偏移算出的业务时间低于“高水位 − 1 分钟”就拒绝启动（`app.ErrBusinessTimeMovedBack`，点名偏移与高水位），运行中每 10s 推进；只在非生产检查，生产行为不变；配了非 0 偏移却没有协调存储的进程拒绝启动（`app.ErrBusinessTimeGuardMissing`）。测试环境回到过去只能清库重建。随之删掉只为“偏移往回调”存在的拆分：activity 派发退避与进度凭证、mail 领取租约回到业务时钟。**破坏性变更**（只影响手工装配）：删除 `activity.Config.SystemNow`、`mail.Config.SystemNow`、`mail.RedisConfig.StorageGrace`，`mail.DefaultEnvelopeStorageGrace` 改名 `EnvelopeStorageGrace`（仍是 24h）。

### Fixed

- **删除 Managed Remote 实体不再报“结果未知”、删除会发布**（RR-20261006-01）：strict 下删除已提交到 Mongo，确认却交给被同一事务清空的实例，生成代码按身份拒绝（`remote acknowledgement identity mismatch`），L2 墓碑与推送删除都没有发出，只读方（Mirror）在 L2 TTL 内读到已删除实体。`acknowledgeRemoteCommit` 遇到身份已不是该实体的实例时摘掉并视为确认完成，照常发布。 · T-276

### Added

- `scripts/mirror-local.sh`：Mirror 第 6 步的本机替代——自起私有依赖进程（NATS 三节点、Mongo 副本集、Redis 单机 + 副本与 Cluster、toxiproxy），跑生成工程两进程故障场景（`test`）与 v1.20.2 对照基准（`bench`），结束清理；默认不在 CI 跑。

## [v1.21.0] - 2026-10-06

> 次版本：维护者第四至第九轮决定的实施、非核心 review 单元留项的修复与发版前审查跟进。决定项：B4 skill Runtime 不进事务、B6 CLI 入口统一接管信号、B9 activity 窗口条目统一入口与 account 建角判定表、B10 配置规则由运行时加载层强制、C2 热更失败与回滚可见、C5 `SingletonLiveness.Live` 停机契约、C9 codegen 联网用例门、D1 `/readyz` Degraded 算就绪、MissionRunner 回调变更进延后队列、EndAll 清场顺序写进文档、skill 求值上下文表、O33～O37（O33 漂移格子编译期拒绝，O34～O36 写进作者文档，O37 换名释放无人持有的计划）、D-L1 / D-L2 定时器同期限顺序与未注册类型告警、D-L3 业务时钟与系统时钟分开（含第八轮留项：match / chat 展示 / account 走业务时钟、doctor 偏移一致检查）、D-L4 `goroutine.Parallel*` 回调 panic 保持现状（不改代码）、saga 方向 ①（`stepTransition`）与 ②（Mongo 步骤收件箱）、Remote Mirror 第 1～5 步（只读契约与唯一读出口、可确认订阅与首载缓冲、kit `RemoteMirrorMod` 与 codegen 只读 DTO）、O4 兴趣容量按 consumer 计。单元留项：N01（NC-230～234）、N06 S3（B9 复核补修）/ S5（NC-250）、N08（O1～O3、O6，随 B6 / C9）、N09 第五批（NC-220～224）与第六批（NC-280～283）、N10 第二批（NC-240～247）、N11～N13（NC-260～270），以及 Mongo / Redis Mod 停止收敛（Close 幂等）。发版前审查与跟进：`207163f9`（nest `allow_stale` 回归）、`42419890`（`stepTransition` 守卫补强）、`5a3c4a60`（activity 派发排期走系统时钟、saga 结果先于定义时 nak、configdata 大小写拼写）。**行为变化**：业务时间读业务时钟、生产环境偏移须为 0；configdata 规则在每次 Load / Reload 检查；`/readyz` 降级时返回 200；MissionRunner 与 ai 回调里的变更延后执行；skill 编译按求值上下文收紧；saga Mongo 步骤每次多一个 Reserve 事务；Remote 快照推送只在 JetStream 上开启；兴趣容量按 consumer 计；admin 命令有期限。**破坏性变更**：以前能编译的 skill 定义与能加载的配置数据现在启动失败；`//roost:entity remote=mirror` / `lifetime=mirror_cache` 报迁移错误；configdata 热更指标的标签变化；生成器 Core 下限升到 v1.21.0。已生成工程不提供迁移（维护者决定）。

### 行为变化与破坏性变更（升级前必读）

- **业务时钟**（D-L3）：业务时间 = 真实时间 + `time.logic_offset`，经 `app.BusinessClock(registry)` 读取；**`env: production` 时偏移必须为 0，否则拒绝启动**。kit activity / mail / rank / session / match / chat / account 的业务时间读业务时钟，租约、重试排期、会话 token、存储保留期等仍走系统时钟；mail 信封 Redis TTL 多出 `StorageGrace`（缺省 24h，只兜住往回拨不超过它的偏移）；chat 消息新增 `SentAtUnix`（旧消息读出时用 `StoredAtUnix` 兜底）；`roost project doctor` 要求同一套配置里所有服务的偏移一致。偏移为 0 时除信封 TTL 外行为不变。
- **configdata 规则在运行时检查**（B10）：新生成的 loader 与 auto 表 `cfg` 标签里的 required / unique / min / enum / ref 在每次 Load / Reload 对原始 JSON 检查，违反即整次拒绝、旧快照保持——以前直接改 `configs/data` 再 reload 能绕过的数据，现在启动 / reload 失败；cfggen 的 `required` 不再要求 `ref`；同一列只差大小写的几种拼写按 encoding/json 取最后一个。热更指标（C2）：`configdata.reload.total` 去掉 `reason` 标签、`result` 不再有 `rollback`，回滚改计 `configdata.rollback.total{trigger}`，依赖旧标签的看板需要调整。
- **`/readyz` Degraded 视为就绪**（D1）：只有 fail 返回 503，degraded 返回 200、`ok: true` 并列出 `degraded_dependencies`；`health.Snapshot.OK` 的含义变为“没有 Fail”。单实例锁续期结果未知、entitysync 容量告警、remoteentity 写许可用满、DataEngine 积压告警不再摘掉 endpoint。
- **actionflow / MissionRunner 回调语义**（破坏性）：MissionRunner 回调里的 StartMission / CancelMission / EndCurMission / Tick / OnActionEnd 延后到最外层调用返回前执行，回调里返回 nil，执行错误经 OnError 报告；任何 runner 都不再返回 `ErrReentrantMutation`；新增延后队列上限。ai Controller 策略回调里的 SetStrategy / Shutdown 同样延后（NC-241）；`EndAll` 期间回调发起的动作在它返回后启动（要全停先 `EndCurMission`）。
- **skill 编译收紧**（O33、求值上下文表、NC-220～224）：进程每一步重新求值的字段与状态默认值里的施法引用、memory 默认值读另一个 memory、状态默认值读 `$input` / `$memory`、cast_start / phase_start 读可缺省实体或局部变量等现在编译期报错；诊断码 `REFERENCE_UNKNOWN` → `INPUT_UNAVAILABLE`，Runtime 表外引用返回 `skill.ErrReferenceOutOfContext`。以前能编译的这类定义现在启动失败，按作者文档的改写对照改写；既有定义 digest 不变。
- **saga Mongo 步骤收件箱**（saga 方向 ②）：同一操作最多生效一次，代价是每次执行多一个 Reserve 事务（真实三节点副本集单次延迟 9.0 → 17.4 ms）；新增集合 `<收件箱集合>_claims`；跨尝试保证要全部 Mongo 步骤进程升级后成立。结果流的终态分类统一（O-S5-1），结果先于定义到达时 nak 退避而不是 Term。
- **Mirror 推送需要 JetStream**（Mirror 第 4 步）：快照推送只在能确认订阅的总线上开启，普通 NATS 上退化为按需读取（Warn、`PushEnabled=false`）。另：`Monotonic` 未命中只回源一次、`Cached` 带最低版本时可能返回 `ErrRemoteSnapshotStale`、`Linearizable` 只在 loader 声明能力时开放、`Stop` 之后读返回 `ErrSnapshotClientStopped`。
- **interest 按 consumer 计配额**（O4）：新键 `remote_entity.snapshot_interest_per_consumer`（0 = `snapshot_interest_subs / 16`），`snapshot_interest_subs` 只作每节点条目上限；超额返回 `ErrInterestQuotaExceeded` / `ErrInterestRegistryFull`（都是 `ErrRemoteOverloaded`），consumer 对该 key 改按需读取。
- **`remote=mirror` 改为迁移诊断**：`//roost:entity remote=mirror` 与 `lifetime=mirror_cache` 生成时报迁移错误（之前生成名不副实的可写 Entity），改用普通 struct 上的 `//roost:mirror entityKind=… coll=…` 与 kit `RemoteMirrorMod`。
- **ops admin 超时**：`/admin/execute` 的 ctx 带 `ops.admin_timeout`（缺省 10s）期限，到期回 504、结果未知；原来超过 10s 的命令需调大该值。同批：ops 端口 bind 失败即启动失败（NC-230，同机多实例须各配 `ops.addr`）、停机 hook 受 `shutdown.total_timeout` 约束（NC-231）、停机期间的 fail-stop 非零退出（NC-232）。
- **Close 幂等**：Mongo `Client.Close` 对已断开的客户端返回 nil（NC-260），Redis Mod 第一次 Close 后交出连接池、错误只报告一次、之后的 Stop 返回 nil（NC-233）；依赖第二次关闭报错的调用方现在看到 nil。robot `Coalescer.Close` 等最后一次 flush（NC-265），TaskPool 一次性（NC-269）。
- **生成器 Core 下限 v1.21.0**：新生成的工程用到 `configdata.FieldRule`、`entity.RemoteMirrorReader` / `RemoteSnapshotReadOnly` / `RemoteMirrorSpec`、`app.BusinessClock`、`timer.Scheduler.ReportUnhandledTypes` 等 v1.20.2 没有的接口；framework-compat 的 minimum 格随之改为 v1.21.0。
- **已生成工程不迁移**：模板侧变化（B10 loader 规则、D-L3 业务时钟、D-L1 `TimerNode.priority` 与 `ReportUnhandledTypes`、Mirror 只读 DTO 与公会摘要样例、`remote=mirror` 迁移诊断）只对新生成、`roost generate` 或 `roost project sync` 后的工程生效；旧 loader 在新 core 上照常工作（不查 required）。
- 其他行为变化：core `timer` 同期限按 priority、再按登记顺序触发（D-L1）；account 换名建角也释放未 admitted 且名字无人持有 / 只被他人 reserved 的计划（B9 判定表、O37）；roost CLI 中断时回滚后以同一信号结束（B6）；codegen 联网用例需 `ROOST_NETWORK_TESTS=1`（C9）；activity 派发重试排期与进度凭证有效期走系统时钟；nest `allow_stale` 的 Cached 访问照旧接受低于 `min_version` 的快照（`207163f9`）。

### Changed

- **Remote 快照只读服务：kit `RemoteMirrorMod`、codegen 只读 DTO、公会摘要样例**（PLAN-REMOTE-POLICY-MIRROR 第 5 步）：新增 `kit/remoteentity.RemoteMirrorMod`（只装 `SnapshotClient`：共享 L2、kit 同步总线、只读 Mongo loader `remoteentity.NewMongoSnapshotLoader`；不要求原子 backend / 锁 / finalizer；能力 `mods.ModRemoteMirror` 只是 `entity.RemoteSnapshotReadOnly`；健康项 `remote_mirror` 带 `snapshot_push` / `interest_refused`；三步停机、停止取消在途读取；`StopBudget` 声明新键 `remote_entity.mirror.shutdown_timeout`，A4 严格读取并登记）与 `kitremote.MirrorSource(registry)`；`RemoteEntityMod` 在 owner 进程把 `Manager.SnapshotClient()` 登记为同一能力（两者同进程启动即冲突）。codegen：新标记 `//roost:mirror entityKind=… coll=…` 在普通 struct 上生成 `<DTO>MirrorSpec` / `Decode<DTO>` / `New<DTO>Reader`，不生成注册、DAO 或提交能力；**`//roost:entity remote=mirror` 与 `lifetime=mirror_cache` 改为报迁移错误**（之前生成一个名不副实的可写 Entity；core 的 `entity.RemotePolicyMirror` 保留）。生成工程样例（`testdata/remoteflow`）：owner 进程 Managed Guild 提交，只读子进程经生成 reader 读公会摘要，真实 JetStream 上经推送、普通 NATS 上按需读到新版本。生成的只读产物需要 core ≥ v1.21.0。 · T-274
- **activity 协调器：派发的重试排期与进度凭证有效期改走系统时钟**（D-L3 更正，发版前审查观察）：新增 `activity.Config.SystemNow`（nil 时沿用 `Now`，Mod 注入 `time.Now`）。派发的 `NextAttemptAtUnix`（创建、每次尝试后的退避、`ReopenDispatch` 重开）、`DueDispatches` / `AttemptDispatch` / `OwedDispatches` 的到期判断与 owed 索引查询、`ProgressReservation.ExpiresAtUnix` 读它；活动窗口、宽限、开关窗与记录上的事件时间戳仍是业务时钟。之前测试环境把 `time.logic_offset` 往回拨 D，欠下的派发要多挂 D 才交得出去。重开的派发 `NextAttemptAtUnix` 由 0 改为系统时钟当前时间（仍立即可取）。偏移为 0 时行为不变，持久格式不变。另在 USER_GUIDE / T-270 写明 mail 信封存储宽限（24h）只覆盖往回拨不超过它的偏移、怎样调大。
- **Remote 快照推送依赖可确认订阅；首载缓冲；兴趣代际**（PLAN-REMOTE-POLICY-MIRROR 第 4 步，维护者第九轮决定，行为变化）：新增 `fsyncbus.ILiveSubscriber`（JetStream `SubscribeLive` = DeliverNew durable，与普通订阅的 durable 分开）与 `mirror.NewLive`；`SnapshotClient.Start` / `Assembly.Start` 只在能确认订阅的总线上订阅快照推送，普通 NATS 上显式退化为按需读取（Warn、`Stats().PushEnabled=false`、`remote_entity.snapshot_push_enabled`）。快照缓存新增 `ApplyReplica`：权威加载在途时复制消息进有界缓冲（缺省 64），加载装入后经同一准入重放，溢出时丢弃缓冲并再回源一次——加载期间到达的增量不再因缺基让权威读两次并丢失。兴趣 renew / release 的代际在条带锁内分配，release 留撤销水位，迟到的旧续租不再复活租约。
- **兴趣容量按 consumer 计**（N05 O4，维护者第九轮决定，行为变化）：新配置 `remote_entity.snapshot_interest_per_consumer`（0 = `snapshot_interest_subs / 16`，不能超过它；A4 严格读取并登记），`snapshot_interest_subs` 只作每节点条目上限，不再有全表 key 数上限；拒绝返回 `remoteentity.ErrInterestQuotaExceeded` / `ErrInterestRegistryFull`（都是 `ErrRemoteOverloaded`），按原因计数、限频记日志，consumer 本地即可感知并对该 key 按需读取（`Stats().InterestRejected`、健康信息 `interest_refused`）。之前一个 consumer 占满全表会让别的 consumer 的兴趣在 owner 处被静默拒绝。
- **match 票据、chat 展示时间、account 创建 / 登录时间改走业务时钟；doctor 检查偏移一致**（维护者决定 D-L3 第八轮，行为变化）：match Mod 给票据存储注入业务时钟（票据创建 / 过期 / 结束时间与超时判断），game-demo 的 `matchmaking.Pools` 等待放宽同钟、去掉 `//glsvet:system-clock`；偏移只在启动生效，等待时长仍是真实时长。chat `Message` 新增 `SentAtUnix`（展示给玩家，业务时钟），`StoredAtUnix` 与 `Prune` 保留期改读新增的 `Config.SystemNow`（系统时钟）；持久格式只加字段，旧消息读出时 `SentAtUnix` 用 `StoredAtUnix` 兜底，不改写存量。account 的账号 / 角色创建、登录、登出时间读业务时钟，会话 token 签发与有效期、服务器行与运维记录时间读新增的 `Config.SystemNow`；两处 `SystemNow` 为 nil 时沿用 `Now`。`roost project doctor` 新增 `time:logic_offset`：dev / prod example / k8s secret example 三套配置各自要求所有服务同一个值，不一致或格式错时 FAIL 并点名服务、文件与值。偏移为 0 时行为不变。 · T-270
- **业务时钟与系统时钟分开**（维护者决定 D-L3，行为变化）：业务时钟 = 真实时间 + `time.logic_offset`，从 `app.BusinessClock(registry)`（新增 `clock.Business` / `clock.NewBusiness` / `clock.Process`、能力名 `app.ModBusinessClock`）拿；系统时钟仍是 `time` 包。kit 的 activity 协调器、mail、rank、session Mod 注入业务时钟，game-demo 的活动窗口、World 定时器每一拍、GM 关窗、怪物重生与各 handler 的 `nowUnix` 改读业务时钟；`timer.Scheduler`、`ai`、`actionflow` 未注入时缺省读进程级业务时钟。mail 领取租约改按系统时钟（`Config.SystemNow`，为 nil 时沿用 `Now`），信封 Redis TTL = 业务剩余时长 + `RedisConfig.StorageGrace`（缺省 24h，存储只兜底回收）。`env: production` 时 `time.logic_offset` 非 0 拒绝启动。`glsvet` 对 `game` 目录下的包直接读 `time.Now` / `Since` / `Until` 打印 `hint:`（`//glsvet:system-clock <理由>` 豁免，`-clockhints=false` / `-businessdirs` 可调），不计入失败。偏移为 0 时除信封 TTL 多出宽限外行为不变；Nest / DataEngine / Sync 未改动。已生成工程不迁移（`roost project sync` 取新模板）。 · T-270
- **skill：进程字段与状态默认值里的施法引用改为编译期拒绝（新拒绝）**（维护者第七轮决定 O33）：spawn 进程每一步重新求值的字段（area 选择、follow / tracking / carry 目标、path 点、orbit 锚点、parabola 目的地、未绑定数值属性的数值字段）与持久状态默认值里的 `$primary_target`、`$ability.self`、`$cast.*`（`$cast.mode` 除外）、`cast_start` / `phase_start` 读取，以及 memory 默认值里的 `phase_start` 读取，此前能编译，但值会随进程移交或读写位置变掉（主目标变成 lifecycle 实体、施法状态变零值、快照退化为 current）；现在编译期报 `INPUT_UNAVAILABLE` / `ATTRIBUTE_SNAPSHOT_INVALID`，诊断点名上下文、表项并给出替代写法（numeric track 初值、回调里的 `$lifecycle_entity` / `process_start`、施法流程里 `modify_state` 写入、`cast_start` 等）。升级前按[作者文档的改写对照](docs/skill/skill-casting-and-combat.md#引用在哪里能读求值上下文)改写；接受集合其余部分与 gameplay digest 不变。同时写明保持现状的三处语义：costs / windup 里的 `phase_start` 取求值那一刻的值（O34）、进程回调里 `self_ability` 过滤比较 handle 0（O35）、进程回调里 `$caster` 编译期拒绝（O36）。快照诊断消息多了 `row <point>`。T-271
- **account 换名建角也释放名字已无人持有的未 admitted 计划**（维护者第七轮决定 O37，B9 判定表）：计划还没 admitted、它的名字预约已过期（无人持有）时，换名请求释放旧 slot 并按新名字建角，与“名字被他人 reserved”那一格一致；此前答 `ErrRoleLimit`，玩家要先用旧名字重试一次。已 admitted 的计划不变。
- **saga：Mongo 步骤与原生步骤同一套“同一操作最多生效一次”的收件箱契约**（saga 方向 ②，维护者第六轮决定）：`MongoCommandInbox` 与 `DataEngineStepInbox` 共用 claim / 守卫 / 判定代码，新尝试先回放同一操作已有的成功或本生拒绝，另一次尝试在途且租约有效时 nak 等待，租约过期时接替；handler 的 Mongo 事务提交前对自己的 claim 做条件写（租约封顶到命令截止），截止已过或被接替就整笔中止。修前真实 Mongo 上“尝试 k 已提交、k+1 又执行”与“k 拖过截止后提交”都是两份业务写，修后一份；跨进程强杀实跑 120 个操作 0 个重复提交。业务写在 handler 事务里时，按 `IdempotencyKey` 的业务幂等降为可选的纵深防御；事务外的调用（gift deliver 发邮件）仍须幂等。持久格式只增：新集合 `<收件箱集合>_claims`；`CommandInboxOptions` 增 `Owner`、`LeaseDuration`。代价：每次执行多一个 Reserve 事务，真实三节点副本集单次延迟 9.0 → 17.4 ms。跨尝试保证要全部 Mongo 步骤进程升级后成立。
- **saga：两个结果消费者的终态错误分类统一**（O-S5-1）：普通结果流（`SubscribeCompletions`）对 `ErrNotWaiting` / `ErrNotFound` / `ErrIdentityConflict` / `ErrDefinitionMissing` / `ErrInvalidRecord` 与原生 effect 流一样 Term（更正注，2026-10-06：同一版本的发版前审查 `5a3c4a60` 已把 `ErrDefinitionMissing` 移出终态，见本段 Fixed 的“结果先于定义到达时 nak 退避”；v1.21.0 实际 Term 的是其余 4 种，`saga/nest_completion_consumer.go` `isTerminalCompletionError`），不再 nak 到 `MaxDeliver`；原生流也把 `ErrIdentityConflict` 视为终态。退避中被丢弃的成功由下一次尝试回放或过期投递重发。
- **saga：协调器写记录收成一个转移 `stepTransition`**（saga 方向 ①，纯重构）：截止、人工 Compensate、定义缺失、超时、接收结果、Resume、派发都经它决定关闭哪个操作、是否开新一生；守卫测试禁止新出口绕过。行为不变（唯一差异在正常不可达的“步骤下标越界且已派发”）。发版前复审补强守卫（`42419890`）：改 `stepTransition` 结果的字段、对结果取地址、`var` / `new(ApplyRequest)` 逐字段拼请求、经 `e.store` 以外的变量调用 `Apply` 都报出，负对照固定在 `saga/testdata/stepguard`；生产代码未改。
- **文档：被 kill -9 的进程遗留的 Mongo 事务锁**（O-S5-3）：SAGA.md / USER_GUIDE 建议把服务端 `transactionLifetimeLimitSeconds` 调到 20，或按步骤调大 Mongo 步骤预算；默认步骤预算不变。
- **Remote 快照：只读契约、唯一读出口、共享 `SnapshotClient`**（PLAN-REMOTE-POLICY-MIRROR 第 1～3 步，维护者第四轮决定）：新增 `entity.RemoteSnapshotReadOnly`、观察 token `entity.RemoteObservation`、DTO reader `entity.RemoteMirrorReader[T]`（解码独立副本，不注册 kind / 解码器，同进程 owner 与 consumer 不冲突）；`remoteentity.SnapshotClient` 拥有快照读、兴趣、复制接收、回填与生命周期，Manager 组合并委托它，只读服务不需要写 backend；`Stop` 按三步停机等在途复制与 L2 / 权威调用。**行为收紧**：`Monotonic` 未命中只回源一次（之前两次，第二次不合并）；`Cached` 带最低版本时缓存只有更低版本返回 `ErrRemoteSnapshotStale`；`Linearizable` 只在 loader 声明线性化能力时开放（Manager 照旧）；`Assembly.Stop` 返回 nil 后快照读返回 `ErrSnapshotClientStopped`。wire、L2 键与生成形状不变。
- **skill 求值上下文表：编译期与 Runtime 共用“每个上下文能读哪些引用”**（维护者第五轮决定；RR-20261005-NC-280～283）：`skill/eval_contexts.go` 列出 8 个求值上下文（施法流程、memory 默认值、cast_start / phase_start / process_start 采样、进程每一步、进程回调、状态默认值）× 24 类引用；类型检查的作用域由表生成，Runtime 求值查同一张表，表外引用返回新的 `skill.ErrReferenceOutOfContext`（点名上下文与表项），不再落到 `ErrProgramInvariant`。新拒绝：memory 默认值读另一个 memory（此前编译结果随 map 顺序）、状态默认值读 `$input` / `$memory`、cast_start / phase_start 读取可缺省的实体；新放行：`$primary_target.position`、`$event.*.position`、`$input.target.position` 等投射（此前每次求值失败）。进程回调里施法引用的诊断码由 `REFERENCE_UNKNOWN` 改为 `INPUT_UNAVAILABLE`。既有定义 digest 不变。
- **account 换名建角也释放未 admitted 的计划**（维护者第五轮决定，B9 判定表）：计划还没 admitted、名字只被他人 reserved 时，换名请求释放旧 slot 并按新名字建角，与同名重试一致；此前答 `ErrRoleLimit`，玩家要等那个预约过期或先同名重试一次。已 admitted 的计划不变（仍 `ErrRoleLimit`）。
- **core `timer`：同期限按 priority、再按登记顺序触发；未注册类型的节点删除时可见**（维护者决定 D-L1 / D-L2，行为变化）：堆按 (End, `Node.Priority`, ID) 排序，priority 数值小的先触发、缺省 0，新增 `Scheduler.NewTimerWithPriority`；之前同期限顺序由堆形状决定（登记 1..6 按 1、6、5、4、3、2 触发）。到期节点的类型没有 handler 时照旧删除，另打 Warn 并计 `timer.unhandled_dropped_total{kind}`；新增 `Scheduler.ReportUnhandledTypes()` 供宿主加载时每种类型告警一次。game-demo 模板：`TimerNode` 加 `priority`（旧节点按 0，不迁移），World `OnInitFinish` 调 `ReportUnhandledTypes`；已生成工程 `roost project sync` 后生效。T-268
- **`/readyz`：Degraded 算就绪**（维护者决定 D1，行为变化）：只有 checker 为 fail（或就绪位为假）才返回 503；有 degraded 时返回 200、`ok: true`，响应体新增 `degraded` 与 `degraded_dependencies`（降级项的 name / status / message / error）。`health.Snapshot.OK` 的含义随之变为“没有 Fail”，新增 `Snapshot.Degraded` / `DegradedResults()`。单实例锁续期结果未知、entitysync ≥ 80% 容量、remoteentity 写许可用满、DataEngine 积压告警不再让 k8s 摘掉单副本服务的 endpoint；生成的探针只看状态码，模板不变。`/healthz` 不变。T-267
- **actionflow `MissionRunner` 回调里的变更进延后队列**（维护者第五轮决定，与 B7 一致，破坏性）：任务的 Start / Tick / OnActionEnd / End 与 OnState / OnChanged / OnEnded / ClearActions 等钩子里对 MissionRunner 的 StartMission、CancelMission、EndCurMission、Tick、OnActionEnd 不再立即执行（之前启动 / 结束途中的 StartMission 返回 `ErrReentrantMutation`，Tick / OnActionEnd 里的则嵌套执行），最外层调用返回前按发起顺序执行；回调里返回 nil，执行时的错误经 OnError 报告（`taskflow: deferred start mission: …`）。新增 `MissionRunner.Deferring()`、`MissionRunnerConfig.MaxDeferredCommands` / `MaxDeferredSteps`（`ErrDeferredQueueFull` / `ErrDeferredRunaway`）。`ErrReentrantMutation` 不再由任何 runner 返回（保留导出）。ai 无代码改动：`OnMissionEnd` 里的 SetMission 现在返回 nil 并在结束做完后启动。
- **actionflow EndAll 清场顺序写明**（维护者第五轮决定：保持现状）：`EndAll` / `EndAllAction` 期间回调发起的动作（如任务按 OnFail 推进的下一步）在它返回后启动；要什么都不再运行，先 `EndCurMission` 再 `EndAll`。写进 actionflow 包注释、接线说明与 kit/README，用例钉住。
- **根包门禁：跟踪文件不得带合并冲突标记**（revleft 小防护 A）：`TestNoMergeConflictMarkersInTrackedFiles` 用 `git grep` 扫 `<<<<<<<` / `>>>>>>>`（单独的 `=======` 是 Markdown 标题线，不报），并自检能抓到 `0aa2e1b9` 那次进 main 的冲突。
- **`ops.admin_timeout`：admin 命令有期限，到期回 504**（N02 观察 O1）：`/admin/execute` 交给命令的 ctx 带 `ops.admin_timeout`（缺省 10s）的期限，Ops 写超时 = max(15s, admin_timeout + 5s)；配合 ctx 的命令到期回 504 并写明结果未知。不配合 ctx 的命令仍可能以传输错误结束，同样是结果未知。原来超过 10s 的配合 ctx 的命令需要调大该值。
- **skill Runtime 不进事务写成明确约束**（维护者决定 B4）：handler 失败或提交被拒回滚后，Runtime 的冷却、ammo、cast、proc 账本、state mutation 流与 revision 不回退；接入方先校验、后推进 Runtime，扣费交给 Runtime 的 commit 路径，失败用 Runtime 自己的终态表达。roost-coding A1 条写明这一例外；glsvet 的 A1 提示不命中 skill，无需豁免。[说明](docs/skill/skill-casting-and-combat.md)
- **activity 读已存窗口条目只走一个入口，运维可清除坏条目**（维护者决定 B9，RR-20261005-NC-51 复核补修）：`PendingActivities`、`DeliveringActivities`、`RetireDelivered` 与后台 sweep 都经 `readWindowEntries` 读窗口，别的组的键或不合法的键在任何列表里都跳过、保留、计数（新增 `sweep.delivering_key_malformed`）；此前 Delivering 里的这种键会让本组 sweep 去写别的组的窗口、自己永远留着，`PendingActivities` 会把它交给 game。`RetireDelivered` 只在本次确实移走时返回 true。新增持有方专用的 `Admin.MalformedWindowEntries` / `RemoveMalformedWindowEntry`（note 必填，只删确实坏的条目）。窗口记录多两个可选字段 `admin_note` / `admin_action_at_unix`。
- **account 建角判定写成一张表**（维护者决定 B9）：create_role 的同名 / 换名、同名被拒后的释放与 `Admin.ResolvePendingCreation` 都查“名额状态 × 入口 × 名字状态 → 动作”的 `decideCreation`，共用同一份归类；对外行为不变。两个换名请求并发释放同一个死计划时 `create_role.plan_released` 不再计两次（RR-20261005-NC-50 复核补修）。
- **`app.SingletonLiveness.Live` 契约写明：停机中的进程仍算活**（维护者决定 C5）：直到 Release 删键为止都算；activity 开窗时可能把正在停机的服算进 expected，那个窗口要等到宽限期。行为不变，用例钉住。
- **roost CLI 由入口统一接管 SIGINT / SIGTERM / SIGHUP，中断走正常回滚后再死于该信号**（维护者决定 B6，含 N08 留项 O2 / O3 / O6）：第一次信号只取消命令的 ctx；`project deps / sync / upgrade / new`、`generate`、`doctor` 在复制、生成器、go 命令或提交点前停下，杀掉 go 进程树、回滚 go.mod / manifest、删除工程旁的 `.roost-*` 暂存树，已开始的提交做完（不再留半份提交），然后 stderr 打印一行 `roost: interrupted by <sig>: …` 并以同一信号结束（退出码不变）；回滚期间再按一次 Ctrl-C 立即退出。`runCommandTree` 里的信号接管、重发等待与 NC-70 的暂存树登记表删除。另外：upgrade / sync 依赖解析失败的错误提示 `roost project deps --root <dir>`（O2）；生成器在暂存树里报的错误改指工程路径（O3）。Windows 不接管信号，行为不变。
- **codegen 联网用例改由 `ROOST_NETWORK_TESTS=1` 打开，并在 framework-compat 的 `codegen-network` job 里跑**（维护者决定 C9，N08 O1）：过时常量 `publishedDataEngineGeneratorDependencies = false` 让事务 generate + strict doctor 的首个业务流程、player TCP doctor 两条用例永远不跑；默认 `go test` 仍不联网，根包门禁钉住该 job。
- **配置规则由运行时加载层强制**（B10，NC-75 留项）：新增 `configdata.FieldRule`（`TableDef.Rules` / `ObjectDef.Rules`）与 `*configdata.RuleError`，required / unique / min / enum 在每次 Load / Reload 时对原始 JSON 检查（缺列与零值分得清），ref 在全部表加载后检查；违反即整次拒绝、旧快照保持，错误点名表 / 行 / 字段 / 规则。规则的表示与检查只有一份（新叶子包 `configdata/rules`，codegen 唯一允许 import 的 core 包）：tablegen 把 schema 标签翻译成同一组规则，写进生成的 loader（取代逐表手写的 ref 循环），CSV 转换与 `-json -check` 用同一个检查器；auto 表的 `cfg` 标签（cfggen 输出）解析成同一组规则。tablegen 新增 `enum:"a|b"` 标签与每表一个 `<Type>Table()`；cfggen 新增 `unique` / `min` / `enum`，`required` 不再要求 `ref`（含义统一为“键出现且不为 null”，配 ref 时零值也要是目标主键）。以前直接改 `configs/data` 再 reload 能绕过的数据，现在启动 / reload 被拒（T-261）。
- **热更失败与回滚可见**（C2，N07 C-O5 / C-O6 / C-O7）：契约不变——新的一代在 AfterApply 之前已发布，撤回 / 回滚前准入的请求读被撤回的那一代（写进 configdata 包注释与 USER_GUIDE §10）。Store 新增 `OnReloadOutcome`，每次 Load / Reload / Rollback 恰好报告一次（含 build 阶段的失败）并写日志：失败 Warn `config reload failed`、撤回 Warn `config reload reverted`、成功 Info。kit configdata Mod 改为据此计 `configdata.reload.total{result=ok|failed}` 与新的 `configdata.rollback.total{trigger=apply_failed|operator}`：去掉运维自由填写的 `reason` 标签，`result` 不再有 `rollback` 取值，被撤回的 reload 不再同时记一次 ok。observability README 改正“热更后版本 +1”。
- **生成器 Core 下限升到 v1.21.0**：`codegen/internal/roost/manifest.go` 的 `minimumVersions.Core`、`.github/workflows/framework-compat.yml` 的 minimum 格与 `codegen/ci/framework-release.yaml` 的 `release:` 同步改为 v1.21.0。原因：新生成的 config loader 用 `[]configdata.FieldRule` 声明规则（B10）；`//roost:mirror` 生成的只读 DTO 代码用 `entity.RemoteMirrorSpec`、`entity.RemoteSnapshotReadOnly`、`entity.RemoteMirrorReader` / `NewRemoteMirrorReader`，工程经 kit `NewRemoteMirrorMod` / `MirrorSource` 绑定（Mirror 第 5 步）；game-demo 读 `app.BusinessClock`（D-L3）并调用 `timer.Scheduler.ReportUnhandledTypes`（D-L2）——这些 v1.20.2 都没有。打 tag 之前按 pin 跑的 `tablegen-runtime.sh` / `cfggen-golden-runtime.sh`（`ROOST_CORE_REPLACE` 可指向本地 core）与 framework-compat 最低版本格编译失败属于预期。已生成的工程不迁移，旧 loader 在新 core 上照常工作（不查 required），重新 `roost generate` 后获得运行时规则。

### Fixed

- **saga：结果先于定义到达时 nak 退避，不再 Term**（发版前审查观察，行为变化）：`ErrDefinitionMissing` 移出两条结果流共用的终态分类（O-S5-1 的共用不拆）。滚动发布时结果可能先被还没升级的协调器消费，之前消息被 Term、记录只能等步骤超时重派或被 fence 到 `ManualRequired`；现在 nak 退避，新定义上线后重投被接收，定义一直不来时由协调器自己的定义缺失 fence（NC-250）收尾、之后的重投按迟到成功 ack。另：`MongoCommandInbox.Handle` 撞回执唯一键回放时不交还 claim 经核对无可观察后果，列为观察。
- **configdata 规则：同一列的几种大小写拼写按 encoding/json 取值**（发版前审查观察）：`rules.Rows` 对一行里只差大小写的键按原文顺序只保留最后一个——encoding/json 解进行结构体时就是它生效，精确拼写并不优先；之前 `Lookup` 先取精确键、否则按 map 遍历顺序取变体，规则可能对着与加载值不同的值判断，且结果不确定。没有这种行的数据不受影响（不多解析）；手拼 map 上的 `Lookup` 也改为确定选择（字节序最小的键）。tablegen `-check` 与 CSV 转换同样生效。
- **nest：`allow_stale` 的 Cached Remote 访问照旧接受低于 `min_version` 的快照**（发版前复审，Mirror 第 2 步回归）：Cached 读出口对低于最低版本的 L1 改为返回 `ErrRemoteSnapshotStale` 之后，带 `AllowStale` 的 `RemoteAcquireCache` 访问在 `Accepts` 之前就失败，`required` 的访问整笔被拒。nest 对这种访问不再把下限交给读出口，由 `RemoteSnapshot.Accepts` 判定；不带 `AllowStale` 的访问照旧被拒绝。
- **Mongo Mod 停止收敛**（RR-20261005-NC-260，NC-173 / NC-233 同类）：`mongo/driver` 的 `Client.Close` 对已经断开的客户端返回 nil，Mod 不再因 mongo-driver 的“client is disconnected”永远停不下。
- **robot 会话：Call 发送受 ctx 约束，迟到应答不当推送**（RR-20261005-NC-261 / NC-262）：服务端不读时 Call 按调用方 ctx 返回（之前等到会话关闭）；seq 非 0 而无人等待的包丢弃并计 `robot.session.late_response{msg}`，不再交给同 msg id 的 `WaitPush` / 推送 handler。
- **日志 sink 出错不再连带丢行，且可数**（RR-20261005-NC-263）：轮转打不开新分片时继续写上一分片、每秒重试一次（计 `log.rotate_failures`）；控制台与文件逐个写，一个出错不影响另一个（计 `log.write_errors{sink}`）。
- **Prometheus 标签值按 exposition 格式转义**（RR-20261005-NC-264）：只转义 `\\`、`\"`、换行，非法 UTF-8 换成 U+FFFD；之前 `strconv.Quote` 产生的 `\t` / `\u` / `\x` 会让抓取整页失败。
- **robot Coalescer.Close 等最后一次 flush；loadtest Duration 到期记 `stop_reason=duration`**（RR-20261005-NC-265 / NC-266）：之前 Close 立即返回、Duration 截断记成 completed。
- **container / goroutine 零调用方 API 三处修正**（RR-20261005-NC-267～269）：ObjectPool 重复 Put 不再让两次 Get 拿到同一对象；TopologicalSortCache 复制依赖切片；TaskPool 一次性——先 Shutdown 再 Start 之后仍能停下，Shutdown 后 Start 无效。
- **game-demo 场景寻路系统停止不再清空共享指针**（RR-20261005-NC-270，生成形状）：`PathFindSystem.Stop` 只置原子标志，与不持 Scene 锁的并发寻路不再数据竞争。
- **saga：定义缺失 fence 时，退避中的步骤同样记为放弃，之后生效的成功告警**（RR-20261005-NC-250）：协调器因缺少定义版本把记录 fence 到 `ManualRequired` 时，若当前步骤正在重试退避，写放弃关闭的 tombstone、删掉它仍排队的命令；之前只在等结果时关闭，退避中较早尝试晚到的成功以 `ErrNotWaiting` 丢弃、不计入 `saga.completion.late_after_abandon_total`。截止、人工 Compensate、定义缺失三个出口现在共用一个判断。SAGA.md 补充：被 kill -9 的进程遗留的 Mongo 事务持锁到 `transactionLifetimeLimitSeconds`，Mongo 步骤预算应长于它。
- **ai Controller：策略回调里的 SetStrategy / Shutdown 延后到回调返回后执行**（RR-20261005-NC-241，与 B7 同向）：之前立即切换，旧行为树在 Stop 之后接着跑、发起的动作没被切换结束，成为孤儿。回调里调用返回 nil，切换出错经 OnError 报告，回调返回前 `Strategy()` 仍是旧策略。
- **ai Parallel 结果确定即停止本次 Tick**（RR-20261005-NC-240）：RequireAll 出现失败 / RequireOne 出现成功后不再 Tick 后面的子节点，此前会先发起没人要的动作再打断。
- **actionflow 两处 B7 panic 路径收敛**（RR-20261005-NC-242 / NC-243）：`Update` 的 fn panic 恢复成错误，不再让 runner 永远处在“回调中”；替换动作时旧动作 Cancel panic 只经 OnError 报告，新动作照常启动——回调里交出的 ID 一定有结论，直接 Start 返回 (ID, nil)。
- **hotcode 插件加载修正并可回滚**（RR-20261005-NC-244 / NC-245）：以 `hotcode.Bundle` 接口变量导出的 PatchBundle 之前因变量遮蔽一律被拒；新增 `Registry.ApplyBundle`，Apply 失败或 panic 时把已替换的点恢复成加载前那一代（不是原函数），LoadPlugin 改走它，admin revert 与插件加载串行。新增真实 .so 测试包 `hotcode/plugintest`。
- **hotcode.list 如实报告补丁**（RR-20261005-NC-246 / NC-247）：`Patched` 由 Replace / Revert 记录（同一工厂产生的闭包补丁不再误报未打补丁）；`Resolve[T]` 在签名相同只差命名时转换后返回补丁，签名不符时仍回落 fallback 并计入新字段 `PointInfo.ResolveMismatches`。
- **ops 端口 bind 失败时进程启动失败**（RR-20261005-NC-230）：`OpsMod.Start` 在 Start 里同步 `net.Listen`，端口被占用返回 `ops: listen on ops.addr …`，按启动失败收尾；之前 bind 在后台 goroutine 里失败只记日志，进程在没有 `/healthz`、`/readyz` 的情况下继续跑，同机部署的健康检查可能探到占着端口的另一个进程。同机多实例须各配各的 `ops.addr`。
- **停机阶段的 lifecycle hook 受 `shutdown.total_timeout` 约束**（RR-20261005-NC-231）：service.stopping / service.stopped 的 hook 在停机预算内等，不配合 ctx 时 `run` 按预算返回错误；service.stopping 卡住时与 Service.Shutdown 不完整相同，不停 Service / Mod、不释放单实例锁。之前一个忽略 ctx 的 hook 让停机永远不返回。
- **停机期间发生的 fail-stop 让进程非零退出**（RR-20261005-NC-232）：信号之后才发生的 RuntimeFailure（DataEngine / Remote fatal、失锁）在 `run` 返回时并入错误；之前只写 Error 日志、以 0 退出。安全动作（围栏、失锁不 Release）不变。
- **Redis Mod / remote_entity Mod 的停止收尾**（RR-20261005-NC-233、NC-234）：Redis Mod 第一次 Close 之后不论结果都交出连接池，错误只报告一次、之后的 Stop 返回 nil（之前每次重试都得到 `client is closed`）；remote_entity Mod 停止失败记 Warn `stop incomplete`，停完才记 `stopped`。
- **skill 编译器按求值上下文收紧，修复 B3 回归**（RR-20261005-NC-220～224）：以局部变量为实体的 `read_attribute`（current / each_tick / on_hit / on_event）在 v1.20.2 编译失败（`LOWER_UNRESOLVED at $`），现在恢复可编译、既有定义的 digest 不变（NC-223）。行为收紧：cast_start / phase_start / process_start 的实体不能是局部变量、process_start 只能写在 spawn 进程回调里（NC-220）；被动的 `proc_policy.max_depth` 至少 1、`input_schema` 只能是 none / entity（NC-221）；`process` / `on` 只能写在 spawn 上（NC-222）；spawn 进程每一步重新求值的字段（area 选择、follow / tracking / carry 目标、path 点、orbit 锚点、parabola 目的地）不能读 `$input` / `$memory` / `$local`（NC-224）。这些定义原来要么每次施法 / 每个 tick ErrProgramInvariant，要么静默不执行。

## [v1.20.2] - 2026-10-06

> 补丁版本：维护者 10-05 第二、三轮决定的实施与 v1.20.1 之后非核心 review 的收敛。决定项：A1 回滚统一走 DAO、A2 Redis / Mongo 驱动不重放写、A3 停机对象共用 `operation.Lifetime` 与契约骨架、A4 框架配置一律严格读取（含 kit/redis 与生成代码两项留项）、A5 隔离环境共享使用、C1 生产校验只查有读取方的设置、B1 saga completion 核对代际、B2 Remote 快照以 L2 为水位权威、B3 skill lower 查找失败 fail-fast、B7 actionflow 回调变更进延后队列、C4 活动组文件、C6 服务指标默认开启、C7 遍历回调契约。非核心 review：N05（NC-130 / 131）、N09 第三批（NC-150～154）与第四批（NC-210～216）、N12（NC-160～165）、停机三步（NC-170～174）、N13（NC-180～185，含 NC-180 / 181 复审补修）、N14（NC-190～194）、N15（NC-200～208，含 NC-208 补修），以及 NC-173 复核补修。**行为变化**：框架与生成代码的布尔 / 时长 / 整数配置严格读取，写错类型启动即点名报错；`env: production` 只校验有读取方的设置；Redis 写命令回复丢失不再重放、返回结果未知；服务指标默认写进 metrics 注册表；actionflow 回调里的变更延后到回调返回后执行；skill 编译按 Runtime 实际执行范围收紧。**破坏性变更**：game 配置键 `activity.game_sids` 删除，改用活动组文件；`ActionRunner` 不再返回 `ErrReentrantMutation`；服务指标的名字与 `Recorder` 事件名变化；以前被接受的配置写法与 skill 定义现在启动失败；生成器 Core 下限升到 v1.20.2。已生成工程不提供迁移（维护者决定）。

### 行为变化与破坏性变更（升级前必读）

- **严格配置读取**（A4）：`on` / `yes`、不带单位的时长（`15` 不再是 15ns）、`8k` / `1.5` / `10s` 这样的整数，在 `ValidateServiceConfig`（任何 Mod Init 之前）与各 Mod Init 点名报错；以前静默读成 false / 纳秒 / 0（取默认）。覆盖 app、kit 全部 Mod、kit/redis 三个整数键、生成的 player TCP 接入层与 RPC 客户端 Mod。升级前请用新版本启动一次检查配置。
- **生产校验变化**（C1，NC-192）：`env: production` 不再要求 `player.login_auth_required`、`player_protocol.rate_limit.enabled`、`save_load.wal.*`、`instance.*`、`account.ops_token`、`*.redis_required` 等没有读取方的键；保留 ops 端点暴露、各服务真正读取的密钥、依赖 Redis 的服务的 `redis.addr`、admin_gateway 令牌。生成的生产示例与 k8s Secret 示例打开 `env: production` 可以启动。
- **活动组文件替代 `activity.game_sids`**（C4，破坏性）：协调器与 game-demo 的 game 经 `activity.groups_file` 读 `configs/activity_groups.yaml`，每组至多 64 个 game，违例启动即点名文件报错；game 配置键 `activity.game_sids` 删除。旧工程的 game 代码仍读旧键、不受影响，不迁移。
- **Redis 写不重放**（A2）：写命令、含写的 pipeline、`EvalBatchDurable` 与 DistLock 命令回复丢失时以传输错误返回（结果未知），不再由 go-redis 重放；只有能证明未执行的错误（`driver.IsDefinitelyNotExecuted`）才重发。Mongo 提交发出后失败包上 `mongo.ErrCommitResultUnknown`。依赖驱动“救回”写的调用方现在会看到错误。
- **metrics 默认开启**（C6）：生成工程的 `Metrics()` 默认返回 `servicemetrics.NewMetricsReporter`，六个固定名指标经 ops `/metrics` 导出；`service_metrics.enabled: false` 或返回 nil 关闭。match 队列深度 / rank 看板大小改为固定名加 `key` 标签，`Recorder` 事件名变成 `depth:queue{<key>}` / `depth:board{<id>}`，session 清扫数从 gauge `session.swept` 改为计数——依赖旧名字的看板与告警需要调整。
- **actionflow 回调语义**（B7，破坏性）：Start / Tick / Cancel 与 OnQueued / OnTransition / OnEnded 里对 `ActionRunner` 的变更延后到回调返回后按发起顺序执行，回调里的 Start / Enqueue 返回已分配 ID 与 nil；`ActionRunner` 不再返回 `ErrReentrantMutation`（`MissionRunner` 照旧）；新增延后队列上限 `MaxDeferredCommands` / `MaxDeferredSteps`。
- **skill 编译收紧**（NC-150～152、NC-210～215、B3）：字段名逐字匹配；phase `on.recast` / `on.timeout`、未声明的 memory、catalog 外的 status / attribute / resource 名、Host 不执行的 chain / modifier 参数等在启动期 CompileAll 报错；lower 查找失败返回 `LOWER_UNRESOLVED`。以前能编译的这类定义现在启动失败。
- **生成器 Core 下限 v1.20.2**：新生成的工程调用 `activity.LoadGroupsFile`、`servicemetrics.NewMetricsReporter`、`app.ConfigReader` 等 v1.20.1 没有的接口；framework-compat 的 minimum 格随之改为 v1.20.2。
- **已生成工程不迁移**：模板侧变化（A1 DAO 回滚、C4 组文件、C6 默认 metrics、A4 生成代码严格读取、NC-206 `.gitignore`）只对新生成或 `roost project sync` 后的工程生效；旧工程在新 core 上仍由启动校验兜住配置类型。
- 其他收紧：saga completion 核对代际（B1）、Remote Cached 读有最大陈旧时间 `remote_entity.cached_max_staleness`（B2）、停机入口超时返回 ctx 错误并保留对象（NC-170～174、A3）、failurelog 脚本结果未知不再降级（NC-160）、loadtest 无样本判失败（NC-161）、glsvet 对没检查到的输入退出 2（NC-204）、隔离环境全局命令运行期间持有验收锁（A5、NC-203）。

### Changed

- **生成器 Core 下限升到 v1.20.2**：`codegen/internal/roost/manifest.go` 的 `minimumVersions.Core`、`.github/workflows/framework-compat.yml` 的 minimum 格与 `codegen/ci/framework-release.yaml` 的 `release:` 同步改为 v1.20.2。原因：生成工程调用了 `activity.LoadGroupsFile`（C4）、`servicemetrics.NewMetricsReporter`（C6）、`app.ConfigReader` / `app.ConfigDuration`（A4 生成代码留项）等 v1.20.1 没有的接口。
- **生成的 player TCP 接入层与 RPC 客户端 Mod 严格读取配置**（维护者决定 A4 的留项，行为收紧）：生成的 `internal/access/player/tcp/server_gen.go` 用 `app.ConfigReader` 读 `player_access.tcp.*` 与 `nest.request_timeout`，RPC 客户端 Mod 模板（kit/service 的 `*_rpc_assembly_gen.go` 与工程 `add rpc` 的产物）用 `app.ConfigDuration` 读 `<service>.call_timeout`。`enabled: on`、`max_payload_bytes: 8k`、`max_handshake_bytes: -1`、`idle_timeout: 90`、`call_timeout: 5` 这类写法在 Mod Init 点名报错，不再读成 false / 默认值 / 纳秒；守卫测试把两份模板纳入扫描，生成文件不再放行。经 App 启动的进程此前已由启动校验拒绝，行为不变；变化在直接调用 Mod Init 的路径。新生成的代码需要 core ≥ v1.20.2，已生成工程不迁移。
- **kit/redis 的三个整数键严格读取**（维护者决定 A4 的留项）：`redis.db` / `redis.pool_size` / `redis.min_idle_conns` 由 Redis Mod 与单实例锁的 `SingletonStore` 用 `app.ConfigReader` 读，`8k`、`1.5`、`10s` 在 Init 时点名报错，不再被读成 0；守卫测试删掉这三项放行。经 App 启动的进程此前已由启动校验拒绝，行为不变。
- **服务指标默认落到 metrics 注册表，名字里不再带 ID**（维护者决定 C6，接 N06 观察 1 / N12 O1）：新增生产 Reporter `servicemetrics.NewMetricsReporter(service)`（kit 别名同名），把 Accepted / Refused / Replayed / Dropped / Conflict / Depth 写成 `service.accepted.total` 等六个固定名的指标，服务、操作、原因、对象都在标签里，经 ops `/metrics` 导出；每次上报解析当时的默认注册表，所以先建 Reporter、后起 App 也落在 App 导出的那个。生成工程的 `Metrics()` 默认返回它（以前返回 nil，事件无处落地）；`service_metrics.enabled: false`（kit 各服务 Mod 经 `mods.ServiceMetrics` 处理）或返回 nil 可以关闭。match 队列深度与 rank 看板大小改为固定名加 `key` 标签（新增可选接口 `servicemetrics.KeyedReporter` 与 `Sink.DepthOf`；不实现它的项目 Reporter 仍收到旧形状 `queue.<key>`），`Recorder` 的事件名随之变成 `depth:queue{<key>}` / `depth:board{<id>}`；session 清扫数从 gauge `session.swept` 改为计数 `Dropped("run.swept", n)`。已生成工程不迁移。新生成的工程用到新 API，需要 core ≥ v1.20.2。
- **活动组由一个配置文件定义，每组至多 64 个 game**（维护者决定 C4）：托管 activity 协调器的工程生成 `configs/activity_groups.yaml`（`groups: [{id, game_sids}]`，只创建一次，之后归项目），协调器与 game-demo 的 game 都经 `activity.groups_file` 读它，校验只有一份 `kit/service/global/activity.LoadGroupsFile`：每组成员数上限就是协调器单窗口 expected 集合的上限 `MaxExpectedGames`（64），组内重复、一个 sid 属于两个组、非正数或超出 int32、未知字段、game 的 sid 不在任何组里，都在启动时点名文件报错——之前 65～200 个候选能启动，同时活着超过 64 个时每个窗口被协调器拒绝。协调器新增可选键 `activity.groups_file`：设置后启动时校验，`sweep_groups` 为空时后台 sweep 扫文件里的全部组（之前生成的 `sweep_groups: []` 让 demo 的宽限窗口没有进程兜底）。game-demo：组 id 来自文件（不再是常量 `GroupID`，`gameactivity.Key` 多一个组参数），贡献榜键加组（`<prefix>:board:<组>:<窗口>`），`second-game.sh` 启动前检查 sid 在组文件里；Dockerfile 把文件拷进镜像，shell `install.sh` 装进 release。**game 配置键 `activity.game_sids` 已删除；维护者决定不迁移已生成的工程**——旧工程的 game 代码仍读旧键、不受影响，想用组文件请按新模板重新生成或手工移植。
- **saga 协调器接收 completion 时核对代际**（维护者决定 B1，接 U-0280，行为收紧）：completion 的代际从 `CommandID`（`<key>:rN:<attempt>`）解析，与记录的 `Incarnation` 比较。Resume 之后旧一生晚到的拒绝 / 失败不再被新一生接收（以前会让新一生失败或消耗重试，而新一生的尝试照常执行生效），只计 `Stats().StaleIncarnation` 与 `saga.completion.stale_incarnation_total{saga_type,phase}`；旧一生的成功在记录停在该操作上时（含 Resume 之后、派发之前）直接接收为结果，不再先告警再计入。放弃后迟到的成功按（操作，代际）只告警一次（tombstone 新增 `late_alarms` 子文档，可选接口 `LateSuccessAlarmStore`），重复送达计 `Duplicates`。补偿方向 `ManualRequired` 上的人工 `Compensate` 与 `Resume` 一样进入新一生，补偿真正重新执行（以前复用上一轮的 `CommandID`，原生收件箱报身份冲突一直 nak）。持久格式只增；Mongo 步骤的跨尝试幂等仍不在框架契约内。
- **skill lower 查找失败一律报编译错误；phase 事件派发表单一来源**（维护者决定 B3 ①②）：lower 里每个名字到槽位 / handle 的查找（status / attribute / resource / tag / collision / unit template、damage 语义、snapshot / state / temporal / process property、memory、goto 与初始 phase、`$memory.` / `$local.` / `$input.` 引用）查不到时返回新诊断码 `LOWER_UNRESOLVED`、不交出 Program，不再用零值兜底或 panic——类型检查之外的第二道防线，正常定义的输出与 digest 不变。phase 事件名与“Runtime 是否派发”只在 `phaseEventTable` 写一次，lower 导出、编译期拒绝与 Runtime 派发点共用。
- **Remote 快照缓存以共享 L2 为水位权威，Cached 读有成文的最大陈旧时间**（维护者决定 B2，行为收紧）：一个 key 的全部 L1 写入（发布、复制、权威加载、L2 回填、删除）先在 L2 上以版本 CAS / 带版本删除落地，L1 只记 L2 确认过的值并带确认时刻；L2 断网或结果未知时 L1 照记但未确认。新增 `remote_entity.cached_max_staleness`（`Config.CachedMaxStaleness`，缺省 = `snapshot_cache_ttl`）：Cached / Monotonic 只交出上限内已确认的条目，其余先重新确认（读 L2、补写丢失的 L2 写 / 删除、回源权威），确认不了返回错误。复制 wire 增加 `published_at`，早于 `snapshot_l2_ttl / 2` 的快照更新不再被接受（N05 O5：DeliverAll 重放在 L2 过期后复活旧版本）。L2 `DeleteAtVersion` 被更新快照拒绝时返回 `cache.ErrStaleWrite`。删掉本机墓碑侧表、`Superseded` 钩子用法、`ReadThroughStore` / `FatalRemoteError` 分类与 L1 冷时的 L2 预查；L2 键格式与脚本不变。冷节点复制写入少一次 HGET（−38%），读命中无退化。
- **actionflow 回调里的变更进延后队列，判定集中一处**（维护者决定 B7，方向 b）：动作的 Start / Tick / Cancel 与 OnQueued / OnTransition / OnEnded 钩子里对 `ActionRunner` 的 Start、Enqueue、Tick、End、EndAll、ClearQueue、ClearMission、Recover 不再立即执行，回调返回后由最外层调用按发起顺序执行；删掉 U-0100 / NC-122 那组事后比对当前位的分支，`ActionRunner` 不再返回 `ErrReentrantMutation`（`MissionRunner` 照旧）。回调里的 Start / Enqueue 返回已分配的 ID 与 nil（新增 `Deferring()`），拿到 ID 的动作一定收到 OnEnded；直接 Start 失败也发一次 OnEnded（O-A2）；Cancel 重入不再让同一动作被取消两次（O-A3）。新增 `ActionRunnerConfig.MaxDeferredCommands`（默认 64，超出 `ErrDeferredQueueFull`）与 `MaxDeferredSteps`（默认 1024，回调互相触发时截停并返回 `ErrDeferredRunaway`）。`ai` 只补注释。
- **框架配置一律严格读取，启动校验覆盖全部类型化的键**（维护者决定 A4，接 RR-20261005-NC-190，行为收紧）：新增 `app.ConfigInt` / `ConfigInt64` 与汇总错误的 `app.ConfigReader`；kit 的 dataengine、remoteentity、saga、nats、nest、syncbus、mongo、ops、etcd、statslog、platform / activity 服务与 app 自身不再用 viper 的宽松 getter，`ValidateServiceConfig` 在任何 Mod Init 之前按 `frameworkBoolKeys` / `frameworkDurationKeys` / `frameworkIntKeys`（含 syncbus 三段与 `<service>.call_timeout`）检查。`on` / `yes`、不带单位的时长、`8k` / `1.5` / `10s` 这样的整数启动即报错并点名键，而不是读成 false / 纳秒 / 0（取默认）。守卫测试扫描源码，新增宽松读取或漏登记的键变红。kit/redis 三个整数键（A2 之后）与生成的 player TCP / RPC 客户端代码（生成器 Core 下限升到 v1.20.2 时）随后也改为严格读取，见上两条。
- **`env: production` 只校验有读取方的设置**（RR-20261005-NC-192，维护者决定 C1 方案 1）：删去 `player.login_auth_required`、`player.login_secret`、`player_protocol.rate_limit.enabled`、`save_load.wal.*`、`instance.*`、`account.ops_token`、`account.redis_required`、`global` / `match_group.redis_required` 这组没有任何代码读取的要求；保留 ops 端点暴露、各服务真正读取的密钥、依赖 Redis 的服务的 `redis.addr`、admin_gateway 令牌。生成的生产示例与 k8s Secret 示例打开 `env: production` 现在可以启动。USER_GUIDE §10 写明校验范围。
- **隔离测试环境按共享模式使用，全局运维命令运行期间持有验收锁**（维护者决定 A5，RR-20261005-NC-203 复核补修）：`dataengine-env.sh` 的 up / down / heal / reset / fault、`scripts/remote-fault.sh`、带 `ROOST_REMOTE_FAULT` 的 `scripts/test-remote-generated.sh`、`kit/dataengine` 的三个 failover 用例从“检查锁空闲”改为运行期间持有 `remote-acceptance.lock`（持锁者的子进程沿用）。规则写进 `kit/scripts/integration/README.md` 与 roost-bugfix lessons：并行会话各跑 `-run` 选定的用例，故障一律自建代理 / 进程。
- **停机对象共用“准入 + 在途计数 + 等待”与停机契约测试骨架**（维护者决定 A3）：bus JetStream RPC、syncbus JetStream、mirror Replicator 三份手写准入门改用 `internal/operation.Lifetime`（新增 `Wait(ctx)`：幂等关准入、在 ctx 内等排空、已排空时任何 ctx 都返回 nil），错误值与停止顺序不变；唯一可观察差异是“已排空且 ctx 已结束”时不再随机返回 ctx 错误。新增测试骨架 `internal/stopcontract.Check`，已套 manager、kit/nest、syncbus、etcd、mirror、remoteentity、bus 与生成 TCP 的停止入口。`glsvet` 默认对带 ctx 的停止类函数里不受 ctx 约束的通道接收打印 `hint:`（`-stophints=false` 关闭），提示不计入违例、不改退出码。
- **回滚统一走 DAO**（维护者决定 A1）：事务内会改的状态一律放进 DAO，Nest 的 DAO 回滚（undo 逆操作 / state 快照）是唯一的回滚，组件不再自己登记 undo。生成 DAO 的 `dao:"nopersist,nosync"` 字段现在有 mutator（以前只有 getter，map 连 getter 都没有）：参与回滚、不落库、不进 WAL、不同步；只新增方法。game-demo 模板的属性三层（新增 `attr_gear`）与 World 定时器（新增 `timer_next_due`）改为全在 DAO、组件无状态，删掉 NC-61 / NC-140 的 `captureRollback`；`skill/combatcomponent` 的逆操作登记移进 `CombatDao`。`cmd/glsvet` 对组件方法里的 `RecordUndo` / `DeferRollback` 打印 `hint:`（不计入失败）。持久格式不变；已生成工程不迁移（`roost project sync` 可取新模板）。skill Runtime 状态未纳入，列为后续。

### Fixed

- **遍历回调定为仓库级契约，补两处残余**（维护者决定 C7；RR-20261005-NC-180 / NC-181 复核后的补修）：凡框架交给业务的 `Range` 回调里可以读写同一个容器、返回 false 立即停止，写进 roost-coding、根 README §16 与 `safemap` 包注释；新增共用回归辅助 `internal/rangecontract`，已套 container、safemap、entity 与生成 DAO 三种 map 的 `RangeX`。`BucketHolder.RangeWithCursorCnt` 回调里再做游标遍历不再让外层重走同一个桶（同一条目交出两次）；`EntityManager.RangeGroupEntities` 先持引用再交出，回调里销毁同组实体后不再以 ID 0 交出已清零的实体。
- **etcd `Assembly.Close` / `EtcdMod.Stop*` 停完后再调用返回 nil**（RR-20261005-NC-173 复核补修，A3 契约骨架发现）：`clientv3.Client.Close` 不幂等，第二次关闭返回 `context canceled`；`driver.Client.Close` 现在只关一次、之后返回第一次的结果。
- **Redis 驱动默认不再重放写命令；Mongo 提交结果未知时带专用哨兵**（A2，NC-21 / NC-52 / NC-100 / NC-101 / NC-160 同一类问题，行为收紧）：写命令（SET、SETNX、DEL、INCR*、HSET / HDEL、L/RPUSH、L/RPOP、LTRIM / LREM、ZADD / ZREM、SADD / SREM、PUBLISH、EVAL / EVALSHA）、含写的 pipeline、`EvalBatchDurable` 以及 DistLock 的三条命令，全部不经 go-redis 重放。回复丢失时以传输错误返回，属于结果未知；修前会被重放成 INCR 加两次、RPUSH 追加两次、SETNX 把自己的键报成“已被占用”。只有错误证明命令没执行时（拨号失败、池超时、LOADING / MASTERDOWN / TRYAGAIN / CLUSTERDOWN / max clients / READONLY / NOREPLICAS）才重发，脚本也一样（补回 NC-100 之后丢掉的可用性）。读命令照常重试。新增 `driver.IsDefinitelyNotExecuted(err)`；`ISession.WithTransaction` 在提交发出之后失败时包上 `mongo.ErrCommitResultUnknown`，`errors.Is(err, context.DeadlineExceeded)` 仍然成立。cache 的 Redis hash / 有序集合在写结果未知时仍补发 EXPIRE。契约表见 [redis/driver](infra/storage/redis/driver/README.md) 和 [mongo/driver](infra/storage/mongo/driver/README.md)
- **skill 编译器按 Runtime / Host 实际能执行的范围收紧**（RR-20261005-NC-210 / NC-212～NC-215，行为收紧）：set / add / clear_memory 的名字必须已声明、add_memory 只用于 int memory（此前未声明的名字落到槽位 0，静默改写别的 memory 或运行期 ErrProgramInvariant）；effect、filter、cost 里的 status / attribute / resource 名字必须在 catalog 里（此前兜底成 handle 0）；CompileEnvironment 的九类 catalog key 必须非空唯一；chain 的 `allow_repeat` / `hop_interval_ticks` 与 attribute_modifier 的 `stack_policy` / `max_stacks` 只接受默认值（它们从不传给 Host）；attribute_modifier 的 operation 须为 add / mul_bp 且在属性 catalog 的 `ModifierOperations` 里、时长为正，add_status 时长不能为 0，resource operation 限 set / add / spend / sub，cost 字面量非负，attribute_compare 的 op 须为比较运算。受影响的定义在启动期 CompileAll 失败并指向字段。
- **移交后的 area 回调 `finish` 不再让 Runtime.Advance 返回 ErrProgramInvariant**（RR-20261005-NC-211）：施法先结束、spawn 出的 area 进程已移交时，回调里的 finish 只停止本 area 进程；施法存活时仍结束施法。
- **skillsync.NegotiateSchema 拒绝空区间**（RR-20261005-NC-216）：任一边 `Min` 为 0 或 `Min > Max` 时返回 `ErrSchemaNegotiationFailed`，协商结果必须同时被两边 `Contains`。
- **布尔开关与时长严格读取**（RR-20261005-NC-190，行为收紧）：`singleton.enabled: on` / `yes`（以及 `nats.reliable.enabled`、`mongo.require_replica_set`、`ops.*`、`log.*` 等框架开关的非布尔写法）启动校验报错，不再被读成 false——单实例锁曾因此静默关闭；`singleton.*` 时长、`ValidateServiceConfig` 列出的时长键、`saga.step_defaults` / `saga.steps` 与服务 Mod 的 `mods.Duration` / `RequiredDuration` 拒绝不带单位的数字（以前读成纳秒并通过校验）。新增 `app.ConfigBool` / `app.ConfigDuration`、`mods.RedisClusterAddrs`；`redis.cluster_addrs` 接受逗号串或 YAML 列表（以前列表读成空串、Redis Mod 退回 localhost）。
- **Mongo Mod 连接日志不再含口令**（RR-20261005-NC-191）：`mongo mod: connected` 的 `uri` 把 userinfo 口令换成 `***`。
- **启动失败先收回 Service 已启动的部分**（RR-20261005-NC-193，契约补充）：`Service.Init` 返回错误时 App 同样调用 `Shutdown`（限时 5s），再停 Mod、释放单实例锁；Shutdown 没在时限内结束（含不配合 ctx、panic）时不停 Mod、不释放锁，与正常停机一致。以前 Init 失败直接拆依赖，Init 之后的收尾不配合 ctx 会让进程挂住。`Shutdown` 须容忍部分初始化。
- **saga 步骤覆盖按小写回退**（RR-20261005-NC-194）：`kitsaga.NewMod()` 不带定义时，`saga.steps.GiftItem.Debit` 这类大小写混写的覆盖不再静默失效。
- **隔离环境入口尊重 Remote 验收锁**（RR-20261005-NC-203，行为收紧）：`<根>/remote-acceptance.lock` 被别的运行持有时，`dataengine-env.sh` 的 up / down / reset / fault / heal / test 与 `scripts/remote-fault.sh` 以 2 拒绝（status 照常）；`test` 运行期间自己持锁；矩阵与 `scripts/perf/remote.sh` 取得锁后导出 `ROOST_REMOTE_ACCEPTANCE_LOCK_HELD`，自己调起的 heal / remote-fault 照常执行。之前 reset 能在矩阵运行中删掉整个根（含锁）。
- **toxiproxy pid 按所有权认领、toxic 用例不再 /reset 共享 toxiproxy**（RR-20261005-NC-202 / NC-208）：pid 文件指向的进程须是 `toxiproxy-server -port <本环境 API 端口>`，否则 down / reset 拒绝而不是杀掉复用该 pid 的进程；`redis/driver`、`kit/nats` 的 toxic 用例改为自建随机端口代理、只删自己的毒；补修：`kit/dataengine` 的三条 `TestToxicNATS*` 同样改为自建代理、只删自己的毒（DataEngine fixture 凡经代理即忽略 gossip 发现的节点），不再需要独占环境。
- **redis-cluster-suites.sh 不再把全环境故障套件跑到共享环境**（RR-20261005-NC-201）：脚本清掉 `ROOST_DATAENGINE_IT` / `REDIS_ADDR`，只跑 Cluster 准入的用例。
- **glsvet 对没检查到的输入以 2 退出**（RR-20261005-NC-204，行为收紧）：参数目录不存在、`<dir>/...` 的根不存在或文件解析失败时报错退出 2；之前按 0 个违例放行，路径拼错的 CI 门禁永远是绿的。
- **pretag / 故障矩阵 / gapmap 不再对没核对的东西报通过**（RR-20261005-NC-205 / 207 / 200）：pretag 在 origin 不可达时失败（之前跳过远端同名 tag 检查）；矩阵格日志含 `no tests to run` / `[no test files]` 记 FAIL；`scripts/gapmap.sh` 在跟踪文件有未提交修改时拒绝启动（之前收尾 `git checkout -- .` 会把它们一起丢掉）。
- **生成的 .gitignore 忽略 `/data/wal/`**（RR-20261005-NC-206）：DataEngine 默认 WAL 目录不再被 `git add -A` 提交。.gitignore 归工程所有、sync 不覆盖，**已有工程请手工补 `/data/wal/` 一行**，已提交的 WAL 段自行 `git rm --cached`。
- **BucketHolder / EntityManager 的遍历回调可以改同一容器，返回 false 立即停止**（RR-20261005-NC-180 / NC-181）：`Bucket.Range` 改为读锁内复制、锁外调用回调——之前回调里 `Del` / `Add` / 未命中 `Get` 当场自锁，`EntityManager.Range` 回调里 `Destroy` 会卡死全进程的 Add / Destroy；`RangeAll` / `RangeWithCursorCnt` 见 false 跨桶停止，`EntityManager.Range` / `RangeByCategory` 写明的提前停止此前不成立。回调看到的是快照：`BucketHolder` 期间删除的条目仍可能交出；`EntityManager.Range` / `RangeByCategory` / `CountByCategory` 对每个实体先持引用（`Touch`）再回调，到达前已摘除的实体不交出，回调期间被销毁的实体推迟到引用归还才清理（复审补修，之前会交出 ID / 分类已清零的实体，`-race` 下与 `doClear` 数据竞争）；要改实体照例拿锁后复核 `IsRemoved`。
- **FastMap（DAO `map=fast`）遍历回调里改 map 不再交出不存在的键**（RR-20261005-NC-182）：`Set` 改已有键不再触发扩容重排；`Range` 识别表被换掉后到当前表里查剩余键；`Clear` 不清零旧数组。之前 `RangeItems(func(k, v) { SetItems(k, v*10) })` 在装载率到阈值时交出零值键、漏改原有键，并把 `items.0` 写进提交。
- **TaskPool / TopologicalSortCache / KeyMap 三处公开 API 的缺陷**（RR-20261005-NC-183～185，仓内零调用方）：`TaskPool.Submit` 与 `Shutdown` 并发不再 panic “send on closed channel”；拓扑排序遇到未单独注册的依赖不再误报环，也不再让未注册节点掩盖真正的环；`KeyMap.Range` 回调删除当前键不再漏键、交出零值键。
- **停机入口超预算时如实返回 ctx 错误并保留对象，重试继续等到真实排空**（RR-20261005-NC-170～174，行为收紧）：`manager.Engine` / `kit/manager` 不再在第一次超时后清空列表（重试曾报成功），也不在过期 ctx 下继续停依赖；kit Nest Mod 的卸载后重载停止句柄保留到 worker 退出、entitysync 排空后才关闭；JetStream 同步总线新增 `StopWithContext`（`Stop` 现在等在途 handler 返回），停止后的投递 NAK 交还 broker、停止后拒绝 `Subscribe`；etcd `Discovery.Deregister` 在 ctx 内等注册循环，`Assembly.Close` 只在注销成功后关闭 client；`mirror.Replicator` 新增 `StopWithContext`，remoteentity `Assembly.Stop` 等已进入 ApplyReplica 的 handler。
- **failurelog 在脚本结果未知时不再走非原子降级**（RR-20261005-NC-160，行为收紧）：`AppendRaw` / `DeleteRaw` / `Purge` 的 Lua 脚本报错（连接断开、读超时、ctx 到期）时原样返回错误，不再补做 RPUSH / LREM / LLEN+DEL——那会让同一条死信写两份、多删一条同值记录、把清空之后新到的死信删掉。降级只留给 Eval 返回 `(nil, nil)` 的无 Lua 适配器。bus 侧表现为 `bus: write dead letter failed`。
- **robot loadtest 阈值没有样本时判失败**（RR-20261005-NC-161，行为收紧）：没有完成的场景时 `error_rate`、没有成功场景或耗时直方图序列缺失时分位数阈值判违反，`ThresholdResult.reason` 写 `no_samples`；此前按 0 通过（`-duration` 短于场景耗时的运行退出码 0）。新增 `metrics.HistogramCount` 与可选 `loadtest.Config.SampleCount`。
- **robot 重连后再次 `EnsurePushCapture` 在新会话上注册**（RR-20261005-NC-162）：之前标记残留让安装变成空操作，重连后的推送被丢弃。
- **robot websocket 拨号服从 ctx 与 `DialTimeout`**（RR-20261005-NC-163）：超时覆盖建连与升级握手，之前握手不回时永久阻塞。
- **statslog 的 `entity.count_by_kind` / `entity.count_by_category` 在实体清空后归零**（RR-20261005-NC-164）。
- **`log.Close` 之后的日志不再丢失**（RR-20261005-NC-165）：关闭文件 sink 后默认 logger 改写控制台输出，只配文件时写 stderr；进程退出原因（main 的 `server exit`）在 `log.stdout: false` 时也有去处。
- **skill 的编译器只接受 Runtime 真正会执行的形状**（RR-20261005-NC-150 / NC-151 / NC-152，行为收紧）：`Parse` 要求字段名逐字匹配（此前 `encoding/json` 的大小写不敏感匹配让 `"id"` 与 `"ID"` 同时被接受、后者生效，`"Cooldown_Ticks"` 被当作 `cooldown_ticks`）；phase 的 `on.recast` / `on.timeout` 编译期拒绝（Runtime 从不派发它们），enter 落空不再以 `timeout_ticks` 豁免（Runtime 没有 phase 计时，此前这类 tap 技能每次施法 `ErrProgramInvariant`），非零 `timeout_ticks` 给 warning；`cooldown_ticks`、phase `timeout_ticks`、wait、repeat `interval_ticks`、chain `hop_interval_ticks`、add_status `duration_ticks` 为负时按字段报错。带这些形状的定义在游戏服启动期 CompileAll 失败（错误带 JSON 路径）；删除了从未执行 recast 分支的 `recast_combo.json` fixture。
- **VisualPlanCache 的共享加载不再把第一个调用者的取消传给其他等待者**（RR-20261005-NC-153）：创建者取消后，ctx 仍有效的等待者重新加载（plan 层与资产层），之前它们也拿到 `context.Canceled`。
- **skillcompose.ValidateCandidate 对空 / 重复 source 给出 `PROVENANCE_MISMATCH` 诊断**（RR-20261005-NC-154）：之前报告 `Valid=false` 却没有诊断。
- **Remote 快照共享 L2 的旧写与删除水位对所有节点生效**（RR-20261005-NC-130、RR-20260913-01 残余补修，行为收紧，L2 键格式增加字段）：`remoteSnapshotL2Store.Set` 在 CAS 落败（L2 已有更新版本 / 更新 epoch）时返回 `cache.ErrStaleWrite`（之前是 nil），`RemoteSnapshotCache.Publish` 不再把这份旧快照装进 L1，改取 L2 的较新值——L1 冷的节点收到迟到复制消息或权威加载输给新提交时不再读到比 L2 旧的版本。版本化删除在 L2 留下只含 `deleted_version`、与 `snapshot_l2_ttl` 同 TTL 的墓碑，任何节点写入不新于它的快照都被拒绝，更新的写（重建）清墓碑；之前另一节点的在途加载或迟到消息会把已删除实体写回 L2，冷节点读到它直到 L2 TTL。滚动升级期间旧节点仍可能写回（修复前行为），新节点的下一次删除会收敛。
- **Remote Mod 健康检查不再被过期兴趣钉在 Fail**（RR-20261005-NC-131）：本机兴趣表满时 `Manager.Stats` 先清理过期条目再计数；之前一阵读取把 `snapshot_interest_keys` 读满后，空闲进程的健康一直报 `capacity exhausted`。

## [v1.20.1] - 2026-10-05

> 补丁版本：v1.20.0 整体验证与后续 review 收敛。saga 原生步骤按操作实例最多生效一次（U-0280，含复审两处补修）、过期无回执命令不再无限 nak（U-0281）、Nest 暂时性冲突重排加抖动（U-0279）；驱动层 Redis 脚本不再被驱动重放（NC-100，P1）、Mongo 事务窗口覆盖提交与 EndSession（NC-101）；非核心 review NC-50～52、NC-60～65、NC-70～75、NC-80～83、NC-90～93、NC-100～102、NC-110～117、NC-120～123、NC-140～147 与 RR-20261005-01。**行为变化**：saga 步骤预算改由配置提供（`saga.step_defaults` / `saga.steps`）、原生步骤租约封顶到命令截止；Redis 脚本回复丢失返回结果未知；限流器每 owner 默认 256 key；生成器 Core 下限升到 v1.20.1。已生成工程不提供迁移（维护者决定）。

### Fixed

- **World 定时器堆随 Nest 事务回滚；timer Tick 期间的取消 / 改期 / 重入按承诺生效**（RR-20261005-NC-140～147）：game-demo `TimerComponent` 在武装和到期 Tick 前向当前可回滚事务登记逆操作，事务失败或提交被拒时堆与 DAO 一起恢复（此前撤回的武装留在内存、撤回的触发从堆里消失，截止时间丢到重启）；已过期的截止时间武装为下一次 Tick 触发，不再报告已武装却没有节点。`timer.Scheduler` 在 Tick 期间对仍在堆里的定时器取消 / 改期立即生效（此前它仍按旧期限触发一次），重入 Tick 只由最外层收尾。另修 `spatial.BlockIndex.BlockRect` 在 int64 上界的溢出，`index` 在 NaN 值、混合动态类型接口键、零值 `OrderedIndex` 上的 panic / 丢写。模板改动需 `roost project sync`。
- **tablegen 的 `ref:"<table>"` 由生成的 loader 在每次加载 / reload 时检查**（RR-20261005-NC-75，行为收紧）：此前 ref 只被写进 CSV 规则行、在哪里都不检查，悬空引用的配置能加载上线。现在非零值必须是目标表主键，目标须是同一 schema 的表、字段类型等于其主键类型，否则 `roost generate` 失败；`tablegen -json <dir> -check` 也按 schema 的 required / unique / min 校验 JSON（此前只验语法），直接改 `configs/data` 后 reload 前可用它把关。运行时仍不检查 required 列是否出现（待决定）。
- **`make dev-run` 运行期间 `roost generate` / `project sync` 不再报 inputs changed**（RR-20261005-NC-74）：`.dev/`（dev-run 日志）与默认 WAL 目录 `data/wal` 不再算应用输入、不再复制进暂存树；复制、输入快照与提交计划共用同一条工程边界。
- **ai Controller 冻结期间不再丢弃结束通知**（RR-20261005-NC-120）：`Freeze` 只暂停 Tick；动作 / 任务结束照常交给策略。此前通知被丢，BehaviorStrategy 里等该动作的 TaskflowAction 叶子在 Recover 后永远 Running。
- **actionflow 丢弃排队动作时发 OnEnded，启动失败的 Cancel 重入不再留下孤儿**（RR-20261005-NC-121 / NC-122）：`ClearQueue` / `EndAll` / `ClearMission` 为每个被丢弃的排队项发一次取消状态的 OnEnded（不调 Cancel、不发切换）；启动失败后 Cancel 里重入装上的动作留在当前位，外层返回 `ErrReentrantMutation`。
- **hotcode 补丁点状态整体发布**（RR-20261005-NC-123）：当前函数、Meta、代数合成一个不可变状态原子替换，写者按点串行。此前并发 Replace / Revert 可永久留下 Patched 与 Meta 互相矛盾的点，`hotcode.list` 误报。
- **skillsync presentation reset 按 observer 可见性过滤**（RR-20261005-NC-114）：presentation 游标过期的 Flush 与 Recover 生成的 reset 现在把每条持续表现交给 observer 的 `VisibilityPolicy.FilterPresentation`（复用现有方法，自定义策略无需改动）；此前 reset 原样投影 `Runtime.PresentationSnapshot()`，不可见施法者的持续表现、目标与坐标发给所有 observer。
- **skillsync state 快照与增量的可见性一致**（RR-20261005-NC-115）：ability 快照与增量一样按具体 handle 问 `FieldVisible`；cast / process remove mutation 带上归属实体（追加 `caster` / `owner` 字段），persistent remove 按 `Binding` 判断，不可见实体的 remove 不再下发。行为收紧：observer 可见性在 upsert 与 remove 之间变化时，以 remove 时的可见性为准，业务应在可见性变化时重发快照。
- **skillsync Applier 不再被一个畸形 full 包卡死**（RR-20261005-NC-116）：开新 epoch 的状态只在准入成功时置位；此前 BaseSequence 非零的 full 包被拒绝后，Applier 对之后每个包（包括合法的恢复 full）都返回 `ErrApplyInProgress`。
- **skill 提交前失败的 cast 按 CompletedCastLimit 回收**（RR-20261005-NC-117）：commit 时付费不足、Cancel / Release 回调失败等提交前失败的 cast 与其他终态 cast 一样进入完成队列；此前它们永不回收，累计超过上限（默认 2048）后 checkpoint 恢复判 corrupt。
- **Redis 驱动不再自动重放回复丢失的 Lua 脚本**（RR-20261005-NC-100）：`MaxRetries`（缺省 3）此前在 EOF / 读超时后把 EVAL 换连接重发，脚本可能执行两次；versionstore 的 compare-and-set 第二次执行看到自己的写，`Update` 于是把 mutate 再叠一次并返回成功（真实 Redis 上一次 Update 写入两条相同消息）。`redis/driver` 的 `Eval` / `EvalSha` / `EvalBatchDurable` 改为不可重放命令，回复丢失时返回传输错误；普通读写命令的重试不变。依赖驱动“救回”脚本调用的代码现在会看到该错误。
- **`mongo.transaction_timeout` 现在也约束事务提交**（RR-20261005-NC-101）：此前驱动便捷 API 用 background ctx 提交，网络在回调之后黑洞时事务阻塞到网络恢复（3s 窗口实测 40s / 150s）。`mongo/driver` 的 session 以相同重试规则自实现循环，提交使用带截止的 ctx；到时返回的错误可能已提交，按结果未知处理。复审补修：提交因截止失败后，调用方 `EndSession` 里驱动补发的 abort 也有 5s 上限，此前它用调用方的 ctx（投影器无截止）在网络黑洞时同样阻塞到恢复；窗口在 TransientTransactionError 重跑的退避里到期时，返回的错误保留最后一次回调 / 提交错误的链与标签（与驱动便捷 API 相同），此前只有 `context.DeadlineExceeded`。
- **mongotest 唯一索引路径上遇到数组时返回 `ErrUnsupported`**（RR-20261005-NC-102）：此前把数组当一个值比较，放过真实 Mongo 会拒绝的重复、又误报真实 Mongo 接受的写入。
- **roost 被 Ctrl-C / SIGTERM / SIGHUP 打断 go 命令时不再把暂存树留在工程旁**（RR-20261005-NC-70）：`project deps / sync / upgrade / new` 与 `generate` 在 `.roost-deps-*` / `.roost-generate-*` 里跑 `go get` / `go mod tidy` 时被中断，roost 照旧杀掉 go 进程树并死于该信号，但此前进程死于信号不跑 defer，整份工程副本留在父目录。现在 `runCommandTree` 在重发信号前删掉本次命令所在、已登记的那一棵暂存树。
- **`roost project diff` 与 `project upgrade --dry-run` 列出 sync 将刷新的应用自有配置**（RR-20261005-NC-71）：预览先对 `config.<svc>.yaml`、`config.<svc>.prod.example.yaml`、`secret.<svc>.example.yaml` 的副本做与 sync 相同的 shutdown 块刷新，再按刷新后的值渲染模板；此前 Mod 变化或旧工程升级时这三份文件不出现在预览里。生成工程文档与 `roost help project` 同步写明 sync / upgrade 会刷新未手改的生成 shutdown 块。
- **`roost id next / check` 与 `roost add errcode` 按生成器的口径识别错误码**（RR-20261005-NC-73，RR-20261005-NC-63 残余）：此前用正则，别名导入的 `ec.Define(…)` 不算占用（分配到已占用的码，直到 `roost generate` 才报 duplicate），注释 / 字符串里的文字却算占用（`roost id check` 误报重复）。现在复用 errcode 生成器导出的 AST 扫描 `ScanDefinitions`；与生成器一致，`_test.go` 里的定义不再计入，非字面量 `Define` 会让 ID 工具报同一条错误。
- **`roost help cfggen` 改用 `-out ./configs/cfg -pkg cfg`**（RR-20261005-NC-72）：旧帮助指向 tablegen 的输出目录 `configs/generated`，默认工程里照做会重复声明 `RegisterConfigData`，`roost generate` 报 marked twice。
- **Bus 停止排空在途的 JetStream RPC handler，回包不随停止取消**（RR-20261005-NC-90）：JetStream handler 在 nats.go consume 回调里执行，之前停止只排空 pool、Stop 立即返回 nil、NatsMod 随即关连接，回包用随停止取消的 ctx 发布——每次停机在途的可靠 RPC 都丢回包并在 AckWait 后重投再执行。现在停止先关 JetStream 请求准入、再等在途 handler（超预算返回 ctx 错误并保留，重试继续等），回包预算为调用方期限；因停止被取消而中断的 handler 交还 broker 重投。
- **派发池拒绝的轻量 RPC 立即收到失败回包**（RR-20261005-NC-91）：队列满 / 派发器未运行时之前不回包、调用方等满超时（结果未知），开可靠总线时还把 RPC 请求写进死信。现在回失败 envelope（`remote.1`），死信只收异步消息。
- **被 JetStream 请求流截获的轻量 RPC 不再执行，调用方得到 `bus.ErrRPCCapturedByJetStream`**（RR-20261005-NC-92）：目标服务在 JetStream 模式时，轻量 `Call` / `CallTo` 落进 `<prefix>.rpc.>` 请求流，调用方报 `unsupported rpc response version 0`，请求却被无期限执行。现在服务端拒绝没有 reply subject 的 JetStream RPC 请求，调用端识别 PubAck。两端 `nats.rpc.transport` 须一致。
- **选主 `Resign(ctx)` 按调用方期限返回**（RR-20261005-NC-93）：之前 SDK `Session.Close` 用 session TTL（默认 60s）发 Revoke，etcd 无响应时 Resign 阻塞到 TTL。现在 lease 撤销由 election 持有、自带 5s 截止，期限先到返回 ctx 错误。
- **game-demo 玩家加载时按穿戴重建 Gear 层并写 `attr_final`**（RR-20261005-NC-65）：之前 `OnInitFinish` 装一个空 Gear 层且不写 `attr_final`，穿着装备的玩家重启或冷卸载后重新加载，Final 掉回 Base，复制给客户端的 `attr_final` 为空，直到下一次换装 / 升级。现在加载与新建都按 `EquipmentComp` 的穿戴求 Gear、重组后写 `attr_final`（nopersist，只标同步脏）。不改存储格式；已有工程 `roost project sync` 取模板。
- **game-demo 开关热更说明改成 reload 实际读取的文件**（RR-20261005-NC-64）：`gm.config.reload` / `gm.flag.set` 的说明与 flags 注释原来让运维改 `configs/table/featureflag.csv`（文件名也不对）再 reload；reload 只读 `configs/data` 下的 JSON，照做会得到 `ok` 而开关不变。现在写明改 `configs/data/feature_flag.json`，或改 CSV 后先 `roost generate`。
- **原生 saga 步骤同一操作最多生效一次，kill -9 / 投影积压后不再以新尝试再执行一次，放弃后迟到的成功不再静默**（U-0280，维护者 10-05 决定按推荐 A + B + C'）：协调器按超时发出的新尝试（新 `CommandID`、同一 `IdempotencyKey`）以前看不到旧尝试的 claim / 回执，已写进 WAL 的旧尝试又能在 2 分钟 claim 租约内重放生效，于是重复扣款 / 重复退款，或已扣款却 Failed（drill6）。现在 `DataEngineStepInbox.Reserve` 以操作实例为单位：同一操作已有成功（任何一生）或本生的拒绝就不执行、把那次的 completion 经 saga 结果流重发给协调器；旧尝试仍持有效租约时返回可重试错误；租约过期时接替它（`status=superseded`、`lease_token+1`），它未投影的记录随后被 fence 跳过；同一操作的并发 Reserve 由守卫文档串行化。claim 租约封顶到命令截止（见 Changed），截止后重放的记录被跳过、不留回执。协调器在重试用尽 / saga 截止（含退避中）/ 人工 `Compensate` 时把操作记为“放弃关闭”，之后才到的成功记 ERROR、`Stats().LateAfterAbandon` 与 `saga.completion.late_after_abandon_total{saga_type,phase}`，不重开终态、不自动补偿；带结果关闭的旧结果仍按重复处理，U-0280 之前写的 tombstone 不告警。另修：原生 handler 返回零值 `Completion`（生成模板的写法）不再让每次成功执行多一次 nak 与重投。契约见 [SAGA.md「原生步骤执行契约」](docs/framework/SAGA.md)、T-226。
- **skill 施法失败只走一个终态入口**（RR-20261005-NC-110 / NC-111 / NC-112）：启动失败的 cast 被删除、ID 复用前先撤掉它的全部排程任务（此前旧任务会落到下一个拿到同一 ID 的 cast 上，失败启动后的 checkpoint 也恢复不了）；Cancel / Interrupt / Release 在改动 cast 后出错时 cast 进入 failed 终态（此前停在半终止，施法者永久 `ErrCasterBusy`）；排程失败的 toggle / hold / charge 释放 policy 槽位，对 failed cast 的 Cancel / Interrupt / Release 返回 `ErrCastInputRejected`（此前下一次激活会对失败 cast 执行 toggle-off）。行为收紧：手动 Release 付费失败后不能再重试，与 auto release 一致。
- **combatcomponent Combatant 副本不再共享 map**（RR-20261005-NC-113）：`Combatant()` 返回、`InitCombatant` 存入的 `ElementMultipliersBP` 都是拷贝；此前改副本或改共用的配置模板会在事务、逆操作与脏标记之外改掉权威战斗状态。
- **versionstore RedisStore 输掉 compare-and-set 后退避再重读**（RR-20261005-NC-52）：此前退避后仍用退避前 CompareAndSet 带回的值重试，竞争写落在退避窗口里时每次重试必输，同键并发（如 chat 世界频道）出现伪 `ErrConflict`。现在只在输掉 CAS 后多一次 GET，尝试次数与退避策略不变。
- **activity sweep 对已确认窗口键先验证合法与归属**（RR-20261005-NC-51）：与 Opening 共用 `windowKeyProblem`；坏条目跳过、保留给运维、计 `sweep.window_key_malformed`，不再结算别的组的活动或把跨组键并入本组 Delivering。
- **account 换名建角也释放名字已被他人提交的死计划**（RR-20261001-06 残余）：此前只有同名重试会释放，玩家直接换名永远得到 `ErrRoleLimit`；补偿失败重新计 `rollback.failed`（RR-20261005-NC-50）。
- **game-demo activity 启动时拒绝注定开不出窗口的 `activity.game_sids`**（RR-20261005-01）：列表里重复的 sid（两个都活时协调器拒绝带重复项的 expected 集合）、超出 int32 的值（会被截成另一个服的 sid）、本服加配置超过 `app.SingletonLiveMaxSIDs`（每次 `Live` 都报错）三种情形，修复前进程照常启动、此后每个窗口都开不出来、只有 Warn；现在 `startActivity` 在任何远端调用之前按键名报错，`Service.Init` 失败。本服 sid 与非正数照旧跳过；生成值 `[1000]` 不受影响。顺带更正 kit `global.Service.Bind` 注释里不存在的 `Rebind`。
- **HTTP JSON 响应先编码后写状态**（RR-20261005-NC-80）：`httpserver.JSON` 编码失败（NaN/Inf、不可编码类型、MarshalJSON 错误）时回 500 固定错误体并记日志，不再发出 2xx 空体；生成 Webroute 与 Ops `/admin/execute` 的调用方不再把已执行但无结果的请求当成功。成功输出就是 `json.Encoder` 的原字节，且不为每个响应另复制一份响应体（状态码推迟到 Encoder 唯一一次 Write）。
- **Engine recover 尊重已开始的响应**（RR-20261005-NC-81）：响应开始（写头/写体/Flush/Hijack）后 panic 以 `http.ErrAbortHandler` 中止连接，handler 自己的 `ErrAbortHandler` 原样传播；响应前 panic 仍回 500 JSON。包装 writer 保留 Flusher（含 FlushError，`http.ResponseController.Flush` 的 `ErrNotSupported` / 写失败照常返回）/ReaderFrom/Unwrap，原 writer 支持时才暴露 Hijacker。
- **RateLimiter 每主体 key 上限，满表不再全表扫描**（RR-20261005-NC-82，行为变化）：`security.RateLimitConfig.MaxKeysPerOwner`（默认 256，不超过 MaxKeys）——一个主体变化 Action（`gateway.RateLimit` 下即 MessageID）只耗尽自己的名额，不再让其他玩家被限流；满表时陌生 key O(1) 拒绝，闲置 key 由每 SweepInterval 至多一次的周期清扫回收（满表时最多晚一个间隔腾出名额）。`RateLimitStats` 新增 `MaxKeysPerOwner`、`OwnerCapacityRejected`。
- **生成的 player TCP 接入停机可重试**（RR-20261005-NC-83，生成器）：`Server.Stop`/`Mod.StopWithContext` 超时后保留 server，用新 context 重试会等到连接 goroutine 真实返回；会话关闭订阅者的等待受 ctx 约束。已生成工程需重新生成 `internal/access/player/tcp/server_gen*.go`。
- **attribute.Container.Snapshot 在读锁内复制**（RR-20261005-NC-60）：之前先释放读锁再 CloneProfile，并发 Apply / ClearDirty 能改写正在复制的 profile，快照撕裂、-race 报竞争。现在复制期间持读锁；CloneProfile 不得回调同一容器。
- **game-demo 属性层随事务回滚**（RR-20261005-NC-61）：升级 / 换装改的是组件内存里的属性层，Nest 只撤回 DAO；失败或提交被拒绝后容器保留新值，下一次成功提交把虚高的 Base 持久化。模板 AttributeComponent 改层前用 `RecordUndo` 登记层的副本。已生成工程需 `roost project sync`；已污染的存量不自动修正。
- **attribute 生成器拒绝无法表示的声明**（RR-20261005-NC-62）：float / bool / string 字段、`max` 超过 64、`index+max-1` 超过 AttrID 在生成期报错；此前 float 被静默截断（0.15 导出为 0），超限声明到编译期才失败。
- **errcode 扫描不再静默跳过**（RR-20261005-NC-63）：按导入名识别 `Define`（含别名 / 点导入），编号、名字、消息不是字面量时报 `file:line`，并检查重复 name；此前这些定义不进导出表、逃过重复检查。用常量编号的业务工程需改为字面量。
- **Saga outbox领取遵守并发更新的重试期限**（RR-20261005-NC-41）：原子领取复查next_attempt_at与lease，陈旧候选不能绕过另一发布者Nack退避；到期恢复及旧token围栏保持。
- **Activity恢复前验证持久计划**（RR-20261005-NC-42、RR-20261001-09残余）：公开Open在Create前拒绝异键/非pending/非法expected计划；sweep在访问Activities前跳过非法键/跨组opening，保留名额且正常组继续。诊断按所属窗口清理，不自动修坏存量，API/格式不变。
- **原生 saga 步骤的过期命令不再无限重投**（U-0281）：`SubscribeDataEngineStep` 收到已过 `DeadlineAt` 且没有回执的命令时 ack（计数 `saga.step.expired_unexecuted_total`，Info 日志），不再返回 `context.DeadlineExceeded` 按退避 nak 到 MaxDeliver（默认约 8.7 天）、长期占住共享 durable 的 MaxAckPending。协调器本来就按超时自行重试或补偿；尝试的结果经 WAL 投影与 completion effect 送达，不依赖这条消息，所以 ack 不会丢掉已提交未投影的尝试。读回执出错仍重投；不执行业务、不调用 Admit。

- **Saga启动幂等身份独立持久化**（RR-20261005-NC-39）：`StartDigest` / `start_digest,omitempty` 保存规范化原始意图，步骤Data与Resume截止时间变化不再改变启动身份；原请求返回当前进度，异意图明确冲突。旧已推进缺摘要记录不能证明原始身份，重投收紧为冲突，不自动迁移；自定义Store/协调writer须保存新增字段。
- **原生Saga完成路由绑定**（RR-20261005-NC-40）：解码后精确匹配Topic与payload SagaID，在Complete和回执副作用前Permanent拒绝异键。合法发送与wire不变，复用既有NATS settle；不提供发布鉴权或自动改路由。

- **Nest 暂时性冲突的重新准入加抖动，对称的交叉创建不再靠调度噪声解开**（U-0279，OPEN-ITEMS C09 预案）：锁超时 / 组变化 / 组迁移待定的消息重排延迟从固定 5ms 改为 5ms 下限加 `
- **Saga三消费者健康检查**（RR-20261005-NC-37）：`ConsumersClosed` 纳入原生Nest完成消费者，任意必需订阅缺失/退出均使Kit健康项fail；修正过时的两消费者注释。正式装配与停止后重启恢复已验证。
- **Saga Resume持久代际**（RR-20261005-NC-38）：Mongo记录增补兼容字段`incarnation,omitempty`并双向保存，重载后派发不复用旧命令/回执ID；旧缺字段为0。参与写入的协调器需统一升级，旧writer完整Replace会丢新字段；不自动修复历史waiting/回执。
- **Ctrl-C 打断 roost 跑的 go 命令后，roost 照旧死于该信号**（RR-20261004-13 补修）：杀掉 go 的进程树后重发给自己的信号是异步生效的，满载时调用方会先跑下去（回滚、打印错误、以自己的退出码结束）；现在重发后等信号生效再说。同时修掉 doctor / 依赖命令进程树用例在满载下的偶发红（计时器与替身 exec 赛跑），改为等替身报告孙进程后再触发超时或取消。

### Changed

- **步骤超时与重试次数改由配置提供**（U-0280，维护者“重试次数可以是一个配置，一次操作可以有多次尝试”）：`saga.Step` 的 `Timeout` / `MaxAttempts` / `BackoffMin` / `BackoffMax` 留空时由 `Engine.Register` 按 `Options.StepBudgets` 补齐（按步骤覆盖 > 定义 > 配置默认 > 框架默认 5s / 5 次 / 100ms..5s）；kit saga Mod 读 `saga.step_defaults.*` 与 `saga.steps.<type>.<step>.*`，写错类型 / 步骤 / 字段时 `Init` 失败；`kitsaga.StepBudgetsFromConfig` 供生成工程测试使用。codegen `add saga` 生成的定义不再写预算，saga Mod 的生成配置带 `step_defaults` 与 `steps: {}`；game-demo 的 debit 预算从“生成后改 definition.go 为 MaxAttempts 15”（`ac5acfbe`）改为 game 服务三份配置里的 `saga.steps.gift_item.debit.max_attempts: 15`，`gift_saga_budget_test.go` 读配置核对。已生成工程不迁移：旧 definition.go 里写死的值照旧生效，配置的按步骤覆盖优先于它。
- **原生步骤 claim 租约封顶到命令截止时间**（U-0280 B）：`lease_until = min(now + LeaseDuration, Command.DeadlineAt)`，新建与接管都一样，`LeaseDuration` 只是上限；已过截止的命令 `Reserve` 返回 `saga.ErrCommandExpired`。代价：Mongo 投影积压超过步骤 `Timeout` 时步骤停住（每次尝试都在截止后才投影、被跳过），积压消退后才成功，而不是重复执行；依赖进程间时钟偏差远小于 `Timeout`。
- **持久格式增量**（U-0280）：`_dataengine_inbox_claims` 的 claim 多 `operation_key` / `incarnation` / `superseded_by` 字段、`superseded` 状态与新索引 `by_operation`，并存放操作守卫文档（`namespace=saga-step-op`）；`_saga_operations` tombstone 多 `closure`（`result` / `abandoned`）。新增可选接口 `saga.CompletionHistoryStore`（`MongoStore` 实现），`Store` 接口不变。契约只在全部步骤进程与协调器升级后成立：旧进程的 claim 不参与跨尝试判断、租约不封顶，旧 tombstone 不告警。

## [v1.20.0] - 2026-10-05

> 功能版本：App 层同一服务类型 + sid 单实例锁（`app.Singleton`、`RuntimeFailure.OnFail`、`SingletonLiveness.Live`），只覆盖崩溃重启短暂并存，失锁由 App 统一 fail-stop；game-demo 玩家所有权改为按角色 `server_id` 静态绑定（删除按玩家 Redis 租约 `playerroute`），activity 改用 App 的 `Live`，赠礼按发送方 sid 路由。**破坏性变更**：删除 kit `service/global` 的租约 API（错误码 570105～570109 退役）、停止发布 `ModEtcdElection` / `ModRedisLock` capability；RemoteEntity fatal 现在也围栏 Nest；生成器 Core 下限升到 v1.20.0。已生成工程不提供迁移（维护者决定）。另含 RR-20261004-10～14、DAO `//roost:dao nocoll` 等自 v1.19.2 以来的修复。

### Added

- **App 单实例锁：同一服务类型 + sid 只跑一个进程**（ 第 1 笔，维护者 10-05 决定 D-A / D-B）：`singleton.enabled=true` 时 App 在 `NewRegistry` 之后、第一个 Mod `Init` 之前用后端单键 CAS 获取 `<singleton.key_prefix>:<server_type>:<sid>`（值 `token|hostname|pid|started_unix_ms`）；键被别人持有就等待（每 `renew_interval` 重试，最多 `startup_wait`，到上限返回 `app.ErrSingletonHeld`，最后一次是报错则 `app.ErrSingletonStoreUnavailable`，不抢锁），丢回复后键是自己的值则认领。持有期间一个 goroutine 按固定节拍续期，窗口从请求发出时刻起算，迟到的 Applied 不作数；续期答“不是我的”或续期失败已到 `validUntil − guard` 即 `RuntimeFailure.Fail(app.ErrSingletonLost …)` fail-stop（Redis 连续不可用约 10s 以上进程会退出重启）。全部 Mod 停完才释放（Mod 停机截止时间为此提前至多 3s）；`Service.Shutdown` 超时、Mod 停机不完整、失锁三条路径不释放、键在 TTL 内过期；进入停机时已失锁则不为 Release 预留时间，停机不完整时后端连接留到进程退出（仍在跑的组件调 `Live` 不报 client closed）。配置 `singleton.{enabled,key_prefix,ttl,renew_interval,guard,startup_wait}`（默认 15s / 3s / 5s / 2×ttl），`ValidateServiceConfig` 钉住 `renew_interval ≤ guard`、`2×renew_interval ≤ ttl − guard`、`startup_wait ≥ ttl + 2×renew_interval`；启用而 bootstrap 没调 `App.Singleton` 时启动失败（`app.ErrSingletonOpenerMissing`）。后端 `app.SingletonStore` / `app.SingletonOpener`，Redis 实现 `kitredis.SingletonStore`（从同一份 `redis.*` 建两个独立小客户端，CAS 与 `Live` 各一，Redis 变慢时并发的 `Live` 占满连接也不拖住续期；`Close` 幂等；缺 `redis.addr` / `redis.cluster_addrs` 报错，不用 localhost 兜底）。`/readyz` 多一项 `singleton` 健康检查。codegen 生成装配与配置在第 2 笔，本版需要手工在 bootstrap 调用 `Singleton(kitredis.SingletonStore)` 并写配置。[使用说明](docs/framework/README.md)、T-212 / T-213
- **`RuntimeFailure.OnFail(hook)`**：登记首次失败时调用的回调（恰好一次、按登记顺序、在调用 `Fail` 的 goroutine 上同步执行，全部执行完才投递 `Done`；失败后登记立即调用；回调 panic 被 recover 并并入 `Err`，回调里再调 `Fail` 不死锁）。`run` 现在也在启动各阶段之间检查 `RuntimeFailure.Err()`：启动期间发生的 fail-stop 不再继续启动后面的 Mod，而是按启动失败路径停掉已启动的 Mod。
- **单实例锁的只读活性查询 `app.SingletonLiveness.Live`**：能力名 `app.ModSingleton`（kit 别名 `mods.ModSingleton`），`Live(ctx, serverType, sids)` 按 `<key_prefix>:<serverType>:<sid>` 逐键读、值非空即活，按入参顺序返回，一次最多 `app.SingletonLiveMaxSIDs`（200）个；Redis 实现逐键 GET（pipeline），Redis Cluster 下跨槽不报 `CROSSSLOT`。`singleton.enabled=false` 时不登记。
- **codegen：生成 App 单实例锁的装配与配置**（ 第 2 笔，§6.3）：项目里有 `redis` Mod 或带 `dataengine` 的服务时，bootstrap 生成 `a.Singleton(kitredis.SingletonStore)`；带 `dataengine` 的服务配置默认 `singleton.enabled: true`（`key_prefix: roost:<project>:singleton`、15s / 3s / 5s / 30s，缺 `redis:` 段时只补配置段、开发 compose 带上 redis），其他服务写同一段的 `enabled: false`（D-B）；`add mod` 之后才带上 dataengine 的服务把未改过的 `enabled: false` 段翻成 `true`。启用的服务 `shutdown.total_timeout` 计入 Release 的 3s（game-demo game 服务 `-mods configdata,mongo,nats,dataengine,nest` 时 108s / 113s → 111s / 116s，缺省 Mod 集 114s / 119s → 117s / 122s），`roost project doctor` 对 `singleton.enabled: true` 的配置同样计入；k8s `startupProbe` 注明覆盖 `startup_wait + 30s`（默认仍 60s），shell 部署 `HEALTH_ATTEMPTS` 改为按 Service 默认（启用的服务 60 次、其他 30 次），compose `start_period` 启用的服务 60s。已生成工程：配置归应用所有，不自动加 `singleton` 段；未改过的 `shutdown:` 段由 `roost project sync` 随新公式刷新。
- **codegen：`//roost:dao nocoll` 声明无集合的内存 DAO**（W-2026-09-18-09，维护者 10-04 选 A）：全部字段须 `nopersist`；生成物保留读写、undo、回滚快照与 `MarshalSync` / `ApplySync`，不生成集合 / 库名常量和任何 Mongo 读写、迁移、加载路径，以 `<Dao>RegistryKey` 在 DaoManager 登记。与 `coll=` / `db=` 同时出现、`nocoll=<值>`、含持久字段，以及持久实体或 `remote=managed` 实体使用它时，都在生成期报错并点名。game-demo 的 `MonsterDao` 已改用该声明，不再编造 `monsters` 集合；已生成工程把 marker 改成 `nocoll` 后 `roost generate` 即可原地迁移。

### Changed

- **Remote Entity fatal 现在也会围栏 Nest**（行为变化，App 单实例锁方案 §5）：kit Nest Mod 在 `Provide` 里把 `NestMgr.Fence` 登记进 `RuntimeFailure.OnFail`，任何 fail-stop（单实例锁丢失、DataEngine fatal、Remote Entity 释放失败 fatal）都在唤醒停机之前立即拒绝新的和排队中的 Nest 派发（`nest.ErrNestFenced`）。此前 Remote Entity fatal 只调 `Fail`、Nest 在优雅停机开始前仍接受派发。DataEngine `onFatal` 里显式的 `Fence` 保持不变（幂等）。
- **game-demo 玩家所有权改为静态绑定**（行为变化 第 3 笔）：玩家建角时由 account 绑定到一个 game sid（`Role.ServerID`）、之后不迁移，同一 sid 只有一个进程由 App 单实例锁保证，所以 `PlayerOwners` 不再维护按玩家的 Redis 租约，只剩一张本地驻留表：登录 `Serve(ctx, playerID, boundSID)` 用认证器写进 `Principal.Claims["server_id"]` 的角色 sid 判定（不是本服 → `player_elsewhere`；Claims 里没有 `server_id` → fail-closed，同样拒绝、`owner_sid=0`，记 Error 日志）；后台准入 `AdmitBound`、只读 `Resident`、WriteGate `Admit` 只看驻留记录与卸载状态（拒绝错误改名 `ErrNotServedHere`）；闲置卸载（无连接且 `IdleUnload` = 5 分钟未被使用，每 30s 扫一次）只是本地内存管理，卸载进行中拒绝准入、登录等它结束（单航班，等待上限 `evictBudget`）。`Service.Shutdown` 第一步断开本进程服务中的全部玩家连接（fail-stop 时客户端重连到接替的进程）。删除：`game/playerroute` 整包、按玩家的租约 / 续租 / 重新认领 / 跨间断撤离 / 归还与投影等待、公开 `Claim` / `Owns` / `OwnedHere` / `OwnerSID` / `Routes` / `Release`，以及 game 配置里的 `game_route` 段（`singleton.key_prefix` 由第 2 笔生成）。过渡：赠礼步骤暂时只准入在本进程驻留的发送方、不转交（命令携带发送方 sid 并按它路由是第 4 笔）；matchmaker 改用 `Resident`。已生成工程不迁移（维护者决定）。
- **game-demo activity 不再持有自己的全局租约，改用 App 单实例锁的 `Live` 查询**（App 单实例锁方案 §7.2）：协调器的 expected 集合是 `app.SingletonLiveness.Live(ctx, <本进程 server_type>, activity.game_sids 加上自己)` 返回的活 sid，为空时只等自己，查询失败本拍不开窗；取不到 `app.ModSingleton`（`singleton.enabled=false`）时 activity 启动失败。删除 `incarnation`、`AcquireLease` / `RenewLease` / `ReleaseLease` 的调用与 standby / retake 逻辑（`routing.Bind` 的组绑定保留），崩溃重启时“30s activity 租约 vs 15s App 锁”的启动冲突随之消失。kit `service/global` 的租约 API 本身在第 3b 笔删除。
- **`player_elsewhere`（100015）含义收窄**：从“玩家驻留在另一个进程（等租约过期或改连持有者）”改为“玩家绑定在另一个服，不要在本服重试”：改连 `owner_sid` 对应服的网关，`owner_sid=0` 时重新 `SelectRole`、按返回的 `Session.ServerID` 连接。message 改为 `player is bound to another server; reconnect to that server`。
- **game-demo 赠礼按发送方绑定的 `server_id` 路由**（行为变化 §3.3 第 4 笔，取代第 3 笔的赠礼过渡形态）：`gift.State` 增加 `FromSID`（json `from_sid`），`start_gift`（`handlerStartGift`，`//roost:nest`）多一个参数 `fromSID int32`，`send_gift` 传本进程 sid（控制器的 `playerOwners` 接口加 `SID()`），`gift.Encode` 拒绝没有 sid 的赠礼。debit / refund 的准入与转交接收方改为 `PlayerOwners.AdmitBound(From, FromSID)`：是本服就接入并执行——离线、没有副本的发送方也在其绑定 sid 上 debit / refund，不再等他重新登录或到 saga 截止；不是本服就经 bus 转交给 `FromSID` 后拒绝（nak），本进程不建驻留记录；本服但副本正在卸载则拒绝、不转交；`FromSID == 0` 视为非法载荷，拒绝并记 Error，不兜底。生产装配装上转交的发送半边（`ownerroute.Router` 按 sid 键、静态解析器 `GetRoute(sid) = (sid, sid > 0)`；core `ownerroute` 不变），转交接收方另核对信封与载荷的玩家 / sid 一致。已生成工程不迁移（维护者决定），进行中的旧赠礼（载荷无 `from_sid`）不会被执行。
- **kit/redis 的 Redis 集成套件进入 CI Redis job**：`kit/redis` 新增以 `REDIS_ADDR` 准入的 integration 用例（单实例锁 store），ci.yml 的 `service-redis` 与 `kit/scripts/integration/redis-cluster-suites.sh` 都列入 `./wiring/redis`。
- **game-demo 赠礼退款的重试预算覆盖发送方 sid 的一次崩溃重启**（行为变化，App 单实例锁方案第 3 / 3b / 4 笔审查观察）：生成的 `saga/gift_item/definition.go` 里 debit 步骤（它的补偿就是退款）`MaxAttempts` 5 → 15，Timeout 5s、退避 100ms..5s 不变；判为用尽之前的重试窗口从至少约 26s 变为至少约 98s（至多约 121s），不小于 `singleton.startup_wait`（30s）+ `singleton.ttl`（15s）+ 拉起与 Init 余量 45s = 90s。此前发送方绑定的 sid 崩溃重启期间，每次退款尝试都只能超时，约 26s 后补偿用尽、直接转为 `manual_required`。`saga.Step` 的预算正反两个方向共用，debit 正向也是 15 次（扣款失败时什么都没扣，只是更晚判赠礼失败，仍受 `gift.Deadline` 约束）；deliver 不变。新增生成工程测试 `gift_saga_budget_test.go` 按生成的 singleton 配置钉住这个关系。已生成工程不迁移，需要时手工改 `definition.go`。

### Removed

- **破坏性变更：kit 不再发布 `redis.lock` 与 `etcd.election` capability**（ 第 2b 笔，§12）：`kitredis.RedisMod` 不再登记 `mods.ModRedisLock`（`redis.IDistLockFactory`），`kitetcd.EtcdMod` 不再登记 `mods.ModEtcdElection`（`etcd.IElectionFactory`），两个常量从 `kit/mods` 删除。仓库内（core、kit、codegen、demo 模板）没有使用者；“同一服务类型 + sid 只跑一个进程”由 App 单实例锁（`app.Singleton`）统一提供。core 原语保留：`redis.IDistLock` / `IDistLockFactory`、`etcd.IElection` / `IFencedElection` / `IElectionFactory` 及 `redis/driver`、`etcd/driver` 的实现不变，注释写明进程 / sid 级单例改用 App 单实例锁。迁移：仍需要键级锁 / 选主的应用用 `redisdriver.Assemble(cfg).Locks`、`etcddriver.Assemble(cfg).Election` 自行装配，进程级单例改为配置 `singleton.enabled: true` 并在 bootstrap 调用 `App.Singleton(kitredis.SingletonStore)`。

- **破坏性变更：kit `service/global` 删除游戏服租约 API**（ 第 3b 笔，§12）：`Routing` 接口与 `Service` 删除 `AcquireLease` / `RenewLease` / `ReleaseLease` / `Lease` / `LiveGames`（RPC 方法 `global.AcquireLease` 等五个随之从生成的传输层删除，`Methods` 只剩路由五个），删除类型 `GameLease` / `LeaseState`（`LeaseActive` / `LeaseReleased` / `LeaseLapsed`）、`Config.Leases` / `Config.LeaseTTL` / `Config.NewIncarnation`、`DefaultLeaseTTL`、`MaxPageSize` / `MaxLoadEntries`、`RedisStores.Leases`；错误码 570105～570108（`ErrLeaseInvalid` / `ErrLeaseMissing` / `ErrLeaseNotHolder` / `ErrLeaseExpired`）与只由 `LiveGames` 产生的 570109（`ErrRangeInvalid`）退役、不复用。`global.lease_ttl` 不再读取（旧配置里留着也不报错），codegen 生成的 `global:` 段不再写它。路由 `Bind` / `Resolve` / `BeginMigration` / `CompleteMigration` / `AbortMigration` 与错误码 570101～570104、570110、570125 不变。仓库内最后一个调用方（game-demo activity）已在第 3 笔改用 App 的 `Live`。迁移：进程存活改用 App 单实例锁——被查的服务配置 `singleton.enabled: true`（bootstrap 调 `App.Singleton(kitredis.SingletonStore)`），查询方 `app.Lookup[app.SingletonLiveness](registry, app.ModSingleton)` 后调 `Live(ctx, serverType, sids)`，返回持有锁的 sid；原 `AcquireLease` + 心跳 + `ReleaseLease` 的生命周期由 App 锁的获取 / 续期 / 释放代替，不需要应用代码。`Live` 不按 global 组与路由世代过滤、不带负载快照，需要时由应用自己维护。旧部署 Redis 里 `<global.key_prefix>:lease:*` 的键不再被读写，可以删除。

### Fixed


- **codegen：生成的 `etcd.service_prefix` 带结尾 `/`**（2026-10-05 App 单实例锁第 5 笔真实进程演练发现）：etcd Discovery 的键是 `service_prefix + server_type + "/" + sid`，自己不补分隔符（core 缺省 `/service/`），生成值 `/roost/services` 让 game 1300 注册成 `/roost/servicesgame/1300`。新工程改为 `/roost/services/`；已生成工程的配置归应用所有，不自动改写——需要时手工补上 `/`（同一部署的所有进程一起改，注册与查询用同一个前缀，混跑期间互相看不见）。回归 `TestGeneratedEtcdServicePrefixSeparatesTheServerType`。
- **权威快照加载在写缓存前绑定完整请求键**（RR-20261005-NC-35，P2）：异键结果明确拒绝，不写其他视图，合法加载可恢复；API/wire不变。
- **权威读取重新检查最终L1最低版本**（RR-20261005-NC-36，P2）：旧epoch结果被缓存准入拒绝后，实际L1版本不足返回ErrRemoteSnapshotStale；保留epoch防护、不新增重试。
- **快照有效期残余补修**（RR-20260913-08）：L2发布期间跨过ExpiresAt时，以返回前当前时间判过期并返回miss，避免用发布前时间服务过期值；不新编号。

- **etcd Discovery：租约已过期时停机注销不再算失败**（2026-10-05 App 单实例锁第 5 笔真实进程演练偏差 3）：进程暂停超过 `etcd.lease_ttl` 后恢复、重注册尚未成功就停机时，`Deregister` 对已过期的租约 Revoke 得到 `etcdserver: requested lease not found`，此前记为 `mod etcd stop` 失败并入 `run` 的返回值，正常停机（SIGTERM）的退出码因此非零。现在“租约已不存在”（`rpctypes.ErrLeaseNotFound`，或未转换 / 被包裹的 gRPC NotFound 同描述）视为注销已达成（键已随租约删除），记 Info；其他 Revoke 错误照旧报告并保留登记以便重试。同时 `Deregister` 在注册循环退出后再取消一次 keepalive：停机期间才完成的重注册不再留下一个续期中的 keepalive。核实：这个错误不影响单实例锁——Mod 停机返回普通错误算已停完，锁照常 Release，下一个进程不用多等一个 TTL（只有超时 / 取消算停机不完整）。kit `EtcdMod` 停机的错误只来自 `Assembly.Close`，无需另改。回归 `TestDiscoveryDeregisterTreatsLeaseNotFoundAsDeregistered`、`TestAssemblyCloseTreatsLeaseNotFoundAsDeregistered`、`TestDiscoveryDeregisterStopsRegistrationThatCompletedDuringShutdown`、`TestSingletonIsReleasedWhenAModStopReturnsAnOrdinaryError`，真机 `TestRealEtcdCloseAfterLeaseVanishedIsClean`（`-tags integration`）。

- **game-demo 赠礼转交接收方核对信封的 phase 与命令的 topic**（第 4 笔审查，`c493a791`）：接收方此前原样信任信封的 Phase，而它决定执行哪笔事务：debit 信封包着 refund 的命令时，会用 refund 命令的预留执行一次 debit（再扣一次物品，并在 refund 的回执下写入，协调器把它当作“已退还”）。现在 `runHandoff` 在信封玩家 / sid 核对之后、`AdmitBound` 与认领之前要求命令的 Topic 等于该 phase 的消费者订阅的 topic（debit → `TopicDebit`，refund → `TopicDebitCompensation`），未知 phase 的拒绝也前移到这里（不再先建驻留记录）。正常转交不受影响。已生成工程须手工合并 `gift_saga.go`。

- **缓存副本写入前绑定业务key/version**（RR-20261005-NC-33，P2）：配置的提取器与信封不一致时明确拒绝、Store不变；含身份null更新在回调前拒绝。无VersionOf与普通Delete兼容保持，不增加版本墓碑。

- **Remote interest写注册表前绑定完整消息身份**（RR-20261005-NC-34，P2）：校验完整snapshot key/SID哈希、ExpiresAt及Upsert操作，避免信封A操作订阅B。合法Generation=0和旧release代际保护保持；不增加发布权限认证。

- **生成 DAO 恢复后深层嵌套修改进入持久提交**（RR-20261005-NC-32，P2）：wire 转换先恢复未绑定数据，父对象到最终位置后再递归接线，避免子通知指向按值返回前的临时副本。唯一父归属保护和BSON/版本格式保持；应用须重生成关联DAO/nested代码，历史漏写不自动补回。

- **迁移输出在WAL准入前验证目标装载与身份**（RR-20261004-NC-31，P2）：复用 Mongo BSON/ID 和目标 RestorePersisted；坏 BSON、字段类型或身份不再先持久提交。手写候选须提供 loader / Id，预校验使用目标 schema、旧 version；正常 CAS/投影等待/整聚合重读与 int32 ID 兼容保持。已有坏 WAL 不自动跳过或删除。

- **game-demo 玩家租约的本地准入窗口不再越过 Redis 键**（RR-20261004-14，P3，W-2026-10-04-07）：确认改为从 SetNX / Refresh 发出的时刻起算 Lease，跨间断认领的撤离等待和慢 Refresh 不再吃掉 AdmissionGuard；跨间断认领 Redis 没答复（SetNX 可能已落地）时玩家记为 interrupted，下一轮续租答 Held 也会先重新认领、扔掉间断前的副本再放行。已生成工程须手工合并 `playerowner.go`。
- **roost 替用户跑的 go 命令超时 / 取消时连同子进程一起结束**（RR-20261004-13，P3，来源 W-2026-10-04-06）：doctor 的 `go mod verify` / `go list` / `go test` 与 project deps / generate 的 `go get` / `go mod tidy` 原先超时只杀 go，它起的 compile / link / git 进程继续以 `.roost-deps-*` / `.roost-generate-*` 暂存树为工作目录（Windows 上删不掉），输出被缓冲时调用还要等它们结束，超时不起作用。现在按进程树取消（Unix 进程组，Windows `taskkill /T`），Wait 最多再等 5 秒；Unix 上 go 在独立进程组运行，roost 接住 Ctrl-C 后先杀树再按原样退出。
- **game-demo 玩家副本撤离进行中拒绝准入**（RR-20261004-11，P3，W-2026-10-04-04）：归还撤离超时后租约回到服务、撤离在后台继续时，`Admit` 现在拒绝该玩家直到撤离结束，登录的 Claim 因此加入撤离而不是在将被销毁的实体上进场。已生成工程须手工合并 `playerowner.go`。
- **game-demo 刷新回合的重新认领有了时间预算，续租确认不再排在等待之后**（RR-20261004-10，P2，W-2026-10-04-03）：`renew` 先处理全部续租结果，再在 `handBackPassBudget`（15s）内先重新认领丢失租约、后归还闲置租约；超出的丢失租约保持被拒、下一轮再取。此前一批租约同时丢失可把刷新循环占住 N×5s，且排在后面的租约本地窗口越过 Redis 键 TTL（别的进程可合法接手，形成双写窗口）。已生成工程须手工合并 `playerowner.go`。
- **`roost generate` / `project sync` 不再改变进程工作目录**（RR-20261004-12，P3，来源 W-2026-10-04-05）：生成器原先在运行期间 `os.Chdir` 进被生成的工程（常是 `.roost-sync-*` 暂存树），同进程其他 goroutine 此时不设 `Dir` 启动的子进程会继承它；Windows 上这会让暂存目录删不掉而残留。生成器现在拿工程根下的绝对路径，生成物逐字节不变；两行生成器提示从相对路径变为绝对路径。Windows CI 上的两次清理失败是否全由此引起未在 Windows 上证实。

## [v1.19.2] - 2026-10-04

> 补丁版本：v1.19.1 回归 RR-20261004-09（RefHMap 注册表 guard 误报）、NC-30 复审发现的 RR-20261004-08、历史遗留核实仍存在的 RR-20260921-03（P1）/ 04 / 05。无源码不兼容的 API 变化；`natsdriver.Assembly.Close` 在 drain 失败时返回包裹原错误的 `ErrClosedUndrained`（`errors.Is` 原错误仍成立）；game-demo 已生成工程须手工合并 `playerowner.go`（RR-20260921-03 / 04）。

### Fixed

- **game-demo 一次闲置归还回合不再把刷新循环占住超过租约**（RR-20260921-04，P2）：新增回合时间预算 `handBackPassBudget`（Lease − RefreshInterval − AdmissionGuard = 15s），撤离与投影等待都在预算内，没轮到的玩家留在服务、下一轮再归还；此前最坏 8×5s + 5s = 45s > Lease 30s，本进程其余租约会全部过期。已生成工程须手工合并 `playerowner.go`。
- **game-demo 归还租约途中到来的登录不再拿到一个共享表里无主的“是你的”**（RR-20260921-03，P1，09-21 登记、10-04 核实仍存在）：Claim 发现该玩家正在归还就等这次归还结束（受 `login_timeout` 约束，超时回 `login_timeout`），归还不挑有在途认领的玩家；归还的标记只由它自己清除，Release 前复核、释放完才解除。此前确认先于 / 后于 Release 两种交错都让 Claim 回答 `mine=true` 而 Redis 无主，另一进程可装载第二份副本。已生成工程须手工合并 `playerowner.go`。
- **RefHMap 同布局并发不再误报 `ErrRefHMapRegistryChanged`；Cached DAO 的 Delete 失败不再留 L1**（RR-20261004-09，P2，修 v1.19.1 回归，NC-30 复审发现）：Set / Delete 的 Lua guard 由逐字节比较改为“当前注册表的每个键都在本次清理清单里就放行”，并发首次创建、并发删除、Set 与 Delete 交错、记录到期恢复成功；另一布局登记了新键的 schema 竞争仍拒绝。`LayeredStore.Delete` 在远端删除报错时也删除 L1，再返回错误。v1.19.1 旧进程与新进程混跑时旧进程仍会误报。
- **NatsMod 连接 drain 超预算或连接已关闭后，停止能够收敛**（RR-20261004-08，P3，来源 W-2026-10-04-02）：之前 `Assembly.Close` 硬关闭连接后只返回 ctx 错误，NatsMod 保留引用，重试永远拿到 `ErrConnectionClosed`。现在 `Assembly.Close` 返回包裹原错误的终态 `natsdriver.ErrClosedUndrained`（`errors.Is` 原错误仍成立，错误文本多一个前缀），NatsMod 报告该错误并释放引用，之后的 Stop 返回 nil；RPC 回调等待超预算时仍保留并可重试。
- **CI 现在校验本仓的生成物，并运行 codegen 运行期守卫**（RR-20260921-05，P2，09-21 登记、10-04 核实仍存在）：ci.yml 新 job `generated-code`——`go generate ./...` 后工作树有变化（含未提交的新产物）即失败；随后跑 `codegen/scripts` 的 dao-golden / attribute / entity-sync / cfggen-golden 四个运行期守卫。守卫的 roost-core pin 改由 `codegen/scripts/core-pin.sh` 从 `minimumVersions.Core` 读取（此前读的那一行在合仓时被删，四个脚本默认 exit 2）；`attribute-runtime.sh` 的本地 core 目录缺省改为模块根。

## [v1.19.1] - 2026-10-04

> 补丁版本：对 v1.19.0 中 B 线 NC 修复的独立复审确认的 6 个缺陷——其中 RR-20261004-02 / 03 / 06 是 v1.19.0 带出的回归——以及 B 线 RR-20261004-NC-30。无源码不兼容的 API 变化；行为变化见 RR-20261004-07（`Bus.Stop()` / `RPCClient.Stop()` 在停止已发起后立即返回）与 NC-30（RefHMap Set / Delete 在注册表变化时返回新错误 `ErrRefHMapRegistryChanged`，Delete 现在要求 adapter 支持 Eval；**已知回归**：无 schema 变化的并发首次创建 / 删除也会误报，见 RR-20261004-09，下一版修复）。

### Fixed

- **Bus 停止超预算后可再次排空，NatsMod 重试最终关闭 Assembly**（RR-20261004-07，P3，NC 复审发现，NC-09 引入）：`Bus.StopWithContext` 超预算只返回 ctx 错误并保留 worker pool，之后的调用继续等同一次排空；NatsMod 只在 ctx 错误时保留 Bus / Assembly，退订失败等终态错误照常关闭连接。**行为变化**：`Bus.Stop()` / `RPCClient.Stop()` 在停止已发起后立即返回、不再等待（回调内再调 `Stop()` 不再自锁），要等待同一次排空请用 `StopWithContext`；RPC 停止排空不再漏掉 reply / timeout 刚领取的终态 callback。
- **etcd 竞选失败或取消后即时撤销 lease**（RR-20261004-06，P2，NC 复审发现，NC-11 回退）：v1.19.0 的失败清理先取消 session context 再 Close，SDK 的 Revoke 因此立即失败，候选 / 领导键留到 TTL（缺省 60s），其他候选选不上。现在由 election 用 client context 派生、5s 截止的独立 Revoke 撤销（caller 在等时等它，已取消时立即返回，下一次 Campaign 等它结束）；正常 Resign 与“setup 取消与长期 session 分离”不变。T-208
- **Layered / ReadThrough 准入拒绝不再否决权威或让读取失败**（RR-20261004-02 P2、RR-20261004-04 P3，NC 复审发现）：`LayeredStore` 的 L1 副本只在 TTL 窗口内能以 stale 拒绝回填，窗口外（含 ttl≤0）删掉旧副本、交付并回填权威值；`Set` 在远端已生效时不再因 L1 拒绝返回 `ErrStaleWrite`（生成的带版本 Cached Redis DAO 受益）。`ReadThroughStore` 的 loader 回填被 L1 拒绝时交付 L1 已准入值或 miss（conflict 无值仍拒绝），loader 结果回写 L2 的 stale 不再让 `Get` 失败。
- **RefHMap Patch 不再让同一条记录的 hash 分开过期**（RR-20261004-03，P2，NC 复审发现）：Patch 原先只续期根到叶路径上的 hash，兄弟 hash 先过期后 `Get` 报 `ok=true` 返回部分记录（写入的值读回零值），NC-18 把它扩大到所有嵌套路径。现在 Patch 续期整条记录的全部布局 hash，并把它们并入 `__keys`（顺带修复旧数据 Patch 后 Delete 漏删）；`Get` 遇到被引用、按布局必然非空却已缺失的子 hash 时整条报 miss，修复前写入的这类数据会按缺失重载。存储格式不变。
- **mongotest 唯一索引的 null / sparse 语义**（RR-20261004-05，P3，NC 复审发现）：替身以前缺任一唯一字段就跳过检查、也不看 `Sparse`，比真实 Mongo 宽松。现在非 sparse 唯一索引把缺字段（含穿过标量父字段的点路径）当 BSON null、与显式 null 相等，建索引与写入报 `ErrDuplicateKey`；sparse 只在全部索引字段都缺时跳过。仅测试替身行为收紧，需要允许缺字段的测试应设 `Sparse: true`（真实部署同样需要）。
- **RefHMap schema清理竞争（RR-20261004-NC-30）**：Set/Delete的Lua在副作用前比对root registry快照，变化返回新增ErrRefHMapRegistryChanged，防止遗漏并发发布的子hash。Delete复用Eval、未知结果不自动重放，存储格式保持；不是值CAS，不清理历史孤儿。

## [v1.19.0] - 2026-10-04

> v1.18.0 之后两条工作线的修复：A 线——B27 端到端补测暴露的 RR-20260930-20～24、维护者拍板的 N20～N32（RR-20260930-12～19）、对 B 线修复的独立复审发现的 RR-20261001-01～09、RR-20261004-01（取锁结果未知），以及 C01 长稳通过（1 小时 0 错误、全量核验通过、内存平台）与 B29 性能对照（无新退化）；B 线——非核心模块审查 RR-20261003/04-NC-01～29（runtime / request / RPC / etcd / cache / Mongo 测试替身）与 codegen CG-12～14。**次版本而非补丁**：`entity.IThreadSafeRemoteEntity.SetEntityVersion` 改为返回 `error`（RR-20260930-13），`activity.Admin` 增加 `ReconcileProgress`（RR-20261001-05），新增 `account.Admin`；另外 B 线下列行为收紧升级前要核对：`manager.Engine` 只能 Start 一次（新错误 `ErrStartState`，RR-20261004-NC-02）、运行中的 Ops 再次 Start 报错（NC-04）、`BindJSON` 拒绝合法首值后的尾随内容（RR-20261003-NC-04）、单 Mod 应用缺依赖 / 自循环即启动失败（RR-20261003-NC-01）、`httpclient` 部分错误改为 `errors.Join`（NC-03，`errors.Is` 仍成立）、RefHMap Eval 失败不再降级为非原子写且 `cache.refhmap.write_degraded_total` 指标移除（NC-21）；新增 `webroute.ValidatePath`。生成的 game-demo 仍能对 v1.18.0 编译，生成器 Core 下限不变。

- **Mongo测试替身边界（RR-20261004-NC-26～29）**：D嵌套路径保留同级字段，unique索引验证存量后逐个发布，BulkWrite先验证全部模型Type；事务使用私有快照，abort不擦除并发提交，集合revision冲突按既有限制重试。事务内索引明确unsupported，新增ErrTransactionConflict；集合粒度比真实Mongo保守。28正式回归及受影响消费者通过，生产Mongo/DataEngine未改。

- **RefHMap未知写与Mongo替身契约（RR-20261004-NC-21～25）**：Eval失败保留原始原因，停止无条件DEL重放；已应用写不自动回滚，旧降级告警/计数移除，依赖fallback的adapter需支持现有Lua。替身深复制BSON容器、稳定去重_id候选、精确比较整数/有限float并按目标身份返回post-image；非有限float明确unsupported。40新增正式叶子、真实Redis及生成DAO验证通过。

- **RefHMap与替身分页（RR-20261004-NC-16～20）**：保留根指针类型、nil根写前拒绝、指针文本codec用地址副本；Patch同槽维护nil父引用/登记键/路径TTL，缺root或Eval失败明确返错。布局名称碰撞/重复/分隔符在I/O前拒绝；mongotest分页统一skip→limit。合法存储格式保持，旧非法布局/错误字节不自动迁移。

- **缓存准入与拒写结果（RR-20261004-NC-13～15）**：ReadThrough的Get/Delete保留fatal裁决，Layered不交付L1拒绝的回填、不续拒绝TTL；Local/Grouped/RawJSON/JSONHash旧写现在返回ErrStaleWrite，容忍晚到写的调用方需显式errors.Is。普通故障策略、公开签名与存储格式保持；Redis读前比较仍非CAS。

- **etcd setup与关闭预算（RR-20261004-NC-11/12）**：Campaign取消连接覆盖session创建，成功前解除以保留长期领导权，deadline保留caller与SDK原因；WatchCallback使用唯一底层关闭任务，Done等handler/watcher真实退出，取消只结束等待。完成关闭现在返回过去被吞掉的底层Close错误，公开签名/存储格式不变；正常Resign的TTL级Revoke及真实集群恢复尚未验证。

- **RPC协议与预算（RR-20261004-NC-08/09/10）**：JetStream无handler拒绝复用版本envelope；RPCClient.StopWithContext以每实例唯一扫尾保留回调责任，Assembly/Kit取消后保留资源供再次排空；ServiceRPC组合调用从发现开始共用deadline，不向过期候选发业务。
- **请求准入与异常边界（RR-20261004-NC-05/06）**：超 burst 需求不占限流 key、不续 idle 活性；Recover 保持固定错误，上报与失败日志 panic 独立隔离，不引入异步重试。
- **生成路由模式校验（RR-20261004-NC-07）**：新增 webroute.ValidatePath 复用 chi 解析，生成扫描和运行期共同拒绝非法模式；安装成功才写 seen，installer panic 转 error。正常生成形状与原基础路径错误文本不变，自定义 router 半安装仍须重建。
- **Manager 生命周期错误与启动权（RR-20261004-NC-01/02）**：逐对象 Stop panic 转 error，清理/rollback 继续并保留原因；Engine 在 Provide 后只允许一次启动尝试，再次/停止后的 Start 返回 ErrStartState（Kit ErrManagerStartState 同值），缺 Provide 拒绝不消耗启动权。
- **Admin JSON schema 隔离（RR-20261004-NC-03）**：非 nil 空 map 与嵌套数组内 JSON 容器递归复制，Register/Get/List 的副本互不改写；nil/空保持，非 JSON 扩展值需不可变。
- **Ops 关闭后再释放 server（RR-20261004-NC-04）**：取消/超时保留同一 server，成功排空才释放；Start 拒绝未关闭实例、监听 goroutine 捕获实例，状态短锁与各 caller 的 Shutdown context 分离。

- **App 单 Mod 也做完整依赖校验（RR-20261003-NC-01）**：仅空集合快速返回，单 Mod 拒绝 nil/空名、缺失硬依赖和自循环，错误图不进入 Init。合法外部共享/optional 行为不变。
- **HTTP Clone 超时和错误分类（RR-20261003-NC-02/03）**：库拥有 client 的 Clone timeout 修改作用于副本，父实例和连接池保持；自定义 client 自己的 Timeout 优先。非 2xx 坏/异型或读取失败的 body 仍可 errors.As 提取 StatusError，并保留解码/读取原因。
- **JSON 请求必须为完整单值（RR-20261003-NC-04）**：BindJSON 拒绝合法首值后的垃圾/第二值，返回 400 且不调用业务；合法尾随空白、现有空 body 与限长行为保持。

> 维护者 2026-09-30 对  的 13 条待决定项拍板：N21 / N23 / N24 / N25 / N26 / N28 / N31 / N32 做，N20 / N22 / N27 / N29 写进契约（N29 另加入口校验），N30 写部署文档。

### Changed（行为收紧 / API 变化）

- **chat 最新页不再因普通容量淘汰报 `Gap`**（RR-20261001-08，P3，复审 B 线发现）：RR-20260929-27 把“本页到达 ring 头部且头部序号 > 1”也当作洞，任何溢出过的频道无游标取最新页、或 `BeforeSeq` 翻到保留边缘都 `Gap=true` 并每次计 `history.gap.<kind>`。现在 `Gap` 只在页内序号不连续、游标点名的消息已不在（`AfterSeq+1` / `BeforeSeq-1` 已淘汰）、尾部缺失时为真，指标只计这些情形；`HasMore` / 游标 / `OldestSeq` 不变，靠 `Gap` 判断“曾淘汰过”的客户端改看 `OldestSeq > 1` 或 `Stats.Evicted`。
- **account 建角 slot 不再因名字被他人拿走而永久 pending**（RR-20261001-06，P2，复审 B 线发现）：同名重试发现名字已被别的账号 committed 时释放 slot（该计划已不可能 Commit 名字 / 发布角色），仍回 `ErrNameTaken`，之后换名建角成功，指标 `create_role.plan_released`；名字只被别人 reserved 时仍保留计划。新增 owner-only `account.Admin.ResolvePendingCreation(accountID, serverID, note)`（不上 bus）放弃一个 pending 计划：备注必填写到 `Account.admin_note` / `admin_action_at_unix`，返回被放弃的 `RoleCreation`（其 `PlayerID` 指向要留档的未发布角色记录），名字仍被本计划 reserved / committed、已发布、legacy 空 slot 拒绝 `ErrNotResolvable`（新码 560115；560116 `ErrAdminNoteRequired`）。RR-20260929-19 “名字被新 owner 占用后保留证明”收窄为“被 reserved 时保留”。T-182
- **activity 参与者不再因过期的 pending 证明永久被拒**（RR-20261001-05，P2，复审 B 线发现）：`applyProgress` 把 ledger 条目已被 `reservation_ttl` 删除的 pending 证明回收（条目消失即越过客户端重试地平线，ledger 本就把之后的重放当新请求），指标 `apply_progress.proof_expired`；pending 满 32 改报 `activity.ErrProgressBacklog`（新码 620119）而不是 `versionstore.ErrConflict`，调用方可区分背压与 CAS 争用。新增 owner-only `activity.Admin.ReconcileProgress(key, participantID, note)`，把每个 pending 证明缺的 ledger mark 补上再释放（补后同 requestID 重放是 no-op），`Participant` 新增 `admin_note` / `admin_action_at_unix`；`activity.Admin` 接口多一方法（仓外自实现需补）。T-180
- **Go API 签名变化（源码不兼容）**：`entity.IThreadSafeRemoteEntity.SetEntityVersion(int64)` → `SetEntityVersion(int64) error`（RR-20260930-13，N26）。同一 fence 下写更小的 StateVersion 现在返回 `ErrRemoteVersionConflict` 且不写入；生成实体经嵌入 `RemoteEntityBase` 获得该方法、不受影响，仓外自行实现该接口的类型需改签名。
- **fence 之后拒绝 Durability 0 的 Remote 直写（RR-20260930-12，P2，N21）**：带 Remote 批次、没有 effect 的 memory handler 在引擎 fence 后回复 `nest.ErrNestFenced` + `ErrCommitRejected`（判别表第 12 行）、Remote 批次 Abort，权威不再被写；此前成功并写权威。
- **广播每个目标自己的锁作用域（RR-20260930-14，N28）**：`broadcastDispatch` 在目标结束时释放它取得的全部锁（含 Destroy 后同 ID 重建的实例、Cast 取得的实体）与 Sync post-release 回调，不再跨后续目标持有。每目标多一次 Guard 池取还，未做基准。
- **实体实现必须是指针（RR-20260930-15，N29）**：`BuildEntity` 与 `EntityManager.Add` / `TryAdd` 拒绝值类型实现，新增 `entity.ErrEntityNotPointer`（错误点名类型）；生成实体都是指针。
- 契约文字（无行为变化）：USER_GUIDE §4 判别表外补 N20（`refuseCommitAfterFence` 是交给 committer 前的一次性检查，跨 goroutine 的窗口由 WAL terminal 兜底）、N22（业务吞掉嵌套事务结果未知得到的成功回复不加哨兵）、N27（Guard 锁账本按 ID，一个 handler 不跨 Manager 持有同 ID 实体）；B40 回归 `state_strict` 断言加强为每个 follower 各至少一次（N32）。

### Added

- **生成工程自带 compose 结构检查 `deploy/docker/compose_check_test.go`，CI 与 `make compose-check` 跑它**（RR-20260930-17，N24）：读 `docker compose config --format json` 的解析结果，断言每个 Service 的 tmpfs 恰好一条绝对路径挂载、read_only / user / cap_drop / security_opt、stop_grace_period、healthcheck、config bind 与命名卷；只在 `ROOST_COMPOSE_CHECK` 设置时执行（CI generated-and-deployment 作业与 Makefile 设置），没设置时跳过。已有工程 `project sync` 新建该文件并更新 Makefile / ci.yml。
- **部署文档：stats_log 统计文件不轮转，给出 `copytruncate` 的 logrotate 示例**（REMAINING N30）：`docs/DEPLOYMENT.md` §4 / §5 与生成的 `deploy/shell|docker/README.md`；文件以 `O_APPEND` 打开且进程不重开，`create` / 改名式轮转无效。
- **Remote 非 authority 兼容装配的所有权标记键可加部署前缀**（RR-20260930-19，REMAINING N25，维护者 09-30 拍板）：新增 `remoteentity.NewRedisMarkerWithKeyPrefix(redis, prefix)` 与 `ValidateMarkerKeyPrefix`，非空时键为 `<prefix>:remote_entity:marks`，与 L2 快照前缀同形；空值键逐字不变，与 `NewRedisMarker(redis, "")` 互读。正式 kit 装配不写这把键（所有权存储是 Mongo 权威），kit 配置面不变；USER_GUIDE §6 新增 Remote 三类 Redis 键清单，写明 `remote_entity.lock_key` 缺省 `e` 不隔离、共用 Redis 的部署须各配不同值。记录。

### Fixed

- **CI 恢复绿色**：main 的 ci / nightly 自 10-01 起红——RR-20261001-01 改宽守卫正则后既有测试按旧字面查找（已改为按形状匹配），10-04 起 `codegen/internal/webroute` 为复用 `ValidatePath` import 了 core 运行时包、违反生成器边界（改为直接调用 chi），以及 grpc 由间接依赖变为直接依赖未 tidy。 的“复核后的补修”。
- **Remote 锁取锁没有拿到 Redis 答复后不再卡到 LockTTL**（RR-20261004-01，P2）：取锁脚本 Eval 因 ctx 截止 / 网络错误返回错误而脚本已在 Redis 执行时，旧版本之后每次写都回 `versioned lock not acquired`，直到 `lock_ttl`（缺省 24h）。现在 token 按锁对象分代（随机前缀 + 递增序号），下一次 TryLock 由 Lua 判定：owner 是本锁对象更早一代就换成新 token、新 fence 取回，别人持有照旧 NotAcquired，迟到的旧代脚本挤不掉新代际；RR-20260930-21 的释放未知路径并入同一判定。token 格式变为 `<base32>.<seq>`，TryLock 脚本多一个 ARGV（KEYS 不变），新旧二进制混跑时互相视为“别人持有”。T-207
- **Remote 负载 harness 有错误时仍做区间一致性核验**（测试 harness，不是 RR）：失败请求按 USER_GUIDE §4 判别表用 `errors.Is` 分成“确定未生效”和“结果未知”两类，每个实体按 `[成功回复数, 成功回复数 + 结果未知数]` 区间核验 Mongo / NATS / outbox，无错误时与原来的精确核验逐字相同。`result.json` 新增 `ErrorsNotApplied` / `ErrorsUncertain` / `ErrorClasses` / `ErrorClassFirst`；`.verified` 先写出，之后再以负载错误让测试失败；`scripts/perf/remote.sh` 在核验通过但有错误时输出 `consistency verified; load errors=…` 并退出 3。新增 `ROOST_REMOTE_REQUEST_TIMEOUT`（缺省 30s，仅用于构造结果未知）。C01-RUNBOOK §5。
- **隔离集成环境的 mongod 有了 WiredTiger 缓存上限**（`ROOST_IT_MONGO_CACHE_GB`，缺省 1）：三个副本同机，缺省缓存（物理内存的一半）合计超过内存，24 小时长跑中宿主机换页、被测进程停顿数秒，C01 第 3、4 次的写许可拒绝都来自这里。已在跑的环境要 `down` 再 `up` 才生效。见 `kit/scripts/integration/README.md`。
- **cfggen 显式 `index: false` 生成可编译绑定（RR-20260930-CG-12）**：strconv 导入复用索引 enabled 判断；数字/bool 禁用不再留下无用导入，真索引转换保持。重生成绑定即可，无持久格式变化。
- **cfggen 写入前拒绝生成名称冲突（RR-20260930-CG-13）**：保留默认注册 wrapper、configdata import 与实际需要的 strconv 名；已冲突 schema 必须改 bean 名和引用，拒绝时保留旧输出，不静默改公开 API。
- **依赖事务同时提交明确的合仓迁移（RR-20260930-CG-14）**：在 resolver 前冻结框架迁移的 Go/manifest 变化，与最终模块文件共同验证/提交；依赖命令的任意业务改写仍隔离。普通 deps 仍只更新模块文件，映射外业务 API 手工处理。
- **game-demo 赠礼 deliver 的收件人检查改读 Player DAO 自己的库与集合**（RR-20260930-22，P2，B27 第 3 批真实环境暴露）：此前读 `dataengine.database`，与 DAO 标记的 `db=game` 只在缺省时同库，改 `dataengine.database` 后所有赠礼以“收件人从未进过游戏”补偿；现在用 `db.PlayerDaoDBName` / `db.PlayerDaoCollection`。已有工程 `project sync` 或手改 `gift_saga.go` 一处。
- **续租中断后重取租约时不再把在线玩家留在“连接活着却脱离场景”的状态**（RR-20260930-23，P2，B27 第 3 批真实环境暴露）：game-demo `PlayerOwners.renew` 取回失效租约（没人接手）后对仍连着的玩家像围栏一样关闭连接，日志 `lease had lapsed and was retaken; the stale copy was dropped` 新增 `sessions_closed`；副本在预算内扔不掉时同样关连接。客户端重连走正常登录从 Mongo 冷加载并进场；之前连接保留但收不到帧、别人也看不到他。只改 demo 模板，已生成工程须手工合并 `internal/service/game/playerowner.go`。T-179
- **game-demo 活动租约丢失后重新 acquire 而不是每 5s 告警到停机**（RR-20260930-24，P3）：续租错误按 `errors.Is` 分类——过期 / 不持有 / 无记录立刻 `AcquireLease`，拿不到进 standby 每心跳重试，瞬时错误下周期再续；日志只在状态变化时打。`kill -9` 后 30s 内启动的 acquire conflict 维持 Init 失败（理由见记录）。
- **activity 后台 sweep 不再被一条坏 Opening 条目卡死，legacy Opening 不再永久占名额**（RR-20261001-09，P3，复审 B 线发现）：无 Intent 的旧 Opening 条目过 `OpeningGrace` 且活动不存在时回收名额（同 key Open 补上计划的不动）；Intent 畸形的条目跳过并计 `sweep.opening_intent_malformed`、日志只在出现 / 恢复时各打一次、名额保留待运维修正；单条 Create 失败在同组其他到期活动完成之后再上报。此前 v1.18.0 的 `AdvanceExpired` 在该条目上直接返回，整组每 tick 都失败。
- **game-demo 取回租约但 stale 副本扔不掉的玩家不再被下一次心跳续回服务**（RR-20261001-07，P3）：`Claim` 在 `dropResident` 失败后忘掉该玩家的本地租约状态，刷新循环不再续它、`Admit` 持续拒绝，Redis 租约按“进程死掉”的结局自然过期；之后的 `Claim` 等清除完成再确认。此前下一轮 `Refresh` 用自己的 token 续成功会清掉 `interrupted` 并延长窗口。已生成工程须手工合并 `playerowner.go`。
- **schema 已写但 `configs/table` 还没有 CSV 的工程 `roost generate` 不再失败**（RR-20261001-03，P2，v1.18.0 回归，复审 B 线发现）：config-data 步骤在 CSV 目录为空时只有 `_manifest.json` 仍登记着生成文件才运行 tablegen（有东西可退役），否则跳过——恢复 v1.17.2 语义，RR-20260930-09 的退役能力不变。保留 schema 但删掉其 CSV 且上一轮 JSON 仍登记时仍报 `open configs/table/<file>.csv`，见参考文档 §9.1。
- **v1 manifest 遇未认领 JSON 的错误文本给出恢复步骤**（RR-20261001-04，P3）：`untracked table JSON … from legacy manifest (v1 recorded no ownership): delete it if an earlier generation produced it; if it is hand-maintained, move it out of …, run generate once to upgrade _manifest.json to v2, then move it back`；`codegen/docs/CODEGEN_REFERENCE.zh-CN.md` 新增 §9.1（manifest v2、退役规则、v1 升级三步）。失败设计不变。
- **mail 同 RequestID 恢复不再因 nil / 空切片差异卡死**（RR-20261001-02，P3，复审 B 线发现）：`sameSendIntent` 由 `reflect.DeepEqual` 改为逐字段比较，`Recipients` / `Attachment` 用 `slices.Equal` / `bytes.Equal`。自定义 `EnvelopeStore` 把缺失切片还原成空切片时，RR-20260929-16 的恢复此前每次重试都返回 `ErrConflict: reserved envelope differs or is missing`；ID、期限、正文、受众等任何真实差异仍然拒绝。内置 Redis 存储行为不变。
- **CI：Redis job 导出 service 测试实际读取的全部 Redis 门变量**（RR-20261001-01，P2）：09-29 的 service 修复把 Redis 变体挂在 `ROOST_REVIEW_REDIS` / `ROOST_REDIS_TEST_ADDR` / `ROOST_REVIEW3_BACKEND` / `ROOST_REVIEW4_BACKEND` 上，job 只设 `REDIS_ADDR`，9 个测试文件的变体静默 SKIP 或落回 Memory；现在 job 全部导出，守卫正则覆盖它们，根包测试把测试文件里的门变量钉到 ci.yml。本地跑这些变体也要导出这五个变量。
- **释放 Redis 锁失败后同一实体不再在本进程内永久不可写**（RR-20260930-21，P2，B27 第 2 批端到端暴露）：`versionedLock.UnlockWithRetry` 在 Redis 错误用尽重试或 ctx 到期时本地不再算持有、保留上一代 token，下一次 `TryLock` 把它交给 Lua 以 Redis 为准（租约仍是自己的就换新 token / 新 fence 重新取得，被别人持有走既有 NotAcquired 重试）；此前本地 `acquired` 不清，每次写都回 `versioned lock already acquired` 直到重启。释放失败仍计 `release_failure_total` 并回复 `ErrRemoteReleaseIncomplete`。TryLock 脚本多一个 `ARGV[3]`（KEYS 不变）。T-178
- **回滚后 release hook panic 的回复保留业务错误**（RR-20260930-20，P2，B27 第 2 批端到端暴露）：handler 返回业务错误、事务回滚后 `OnEntityRelease` 钩子 panic，回复现在是 `errors.Join(业务错误, hook 错误)`，`errors.Is` 对两者都成立，且不带 `ErrAfterCommitFailed`；之前回复只剩 hook 错误。已提交路径（handler 成功、提交后 hook 失败）的 `ErrAfterCommitFailed` 回复逐字不变。记录。
- **`roost add mod` / `add saga` 给 CRLF 检出的服务配置追加 Mod 段时沿用原行尾**（RR-20260930-16，N23）：开发配置与生产示例之前一律按 LF 追加，一份文件行尾混用；现在与 Secret 示例同一条路径（`lfText` / `restoreLineEndings`），LF 与空文件保持 LF。
- **game-demo：`Service.Shutdown` 把 App 的停机 ctx 传给 `Scene.Close`**（RR-20260930-18，N31）：停止“卸载后重载”与 replication manager 排空受 `shutdown.total_timeout` 约束，不再用 `context.Background()` 等到部署侧 SIGKILL。demo 文件应用所有，已有工程手改两处。

## [v1.18.0] - 2026-09-30

> 本版合并两条工作线：A 线（core cache、生成链路测试、CI 门禁：RR-20260928-15、RR-20260930-03/11）与 B 线（Service 十域、Redis driver、Codegen 退役旧产物：RR-20260929-01～34、RR-20260930-01/02/04～10）。B 线有源码不兼容的 Go API 变化（`Mail.CancelClaim`、`session.ClaimStore`、`platform.Admin`），所以是次版本而非补丁；生成器 Core 下限与 framework-compat 的 minimum 同步升到 v1.18.0。两条线的逐编号状态。发版前验证：`scripts/pretag.sh` 通过（干净 worktree）；Remote 故障矩阵 21/21 PASS（`artifacts/perf/remote/matrix-v1180-30085d62`，本地）。tag → `4b277176`。
> B 线（Service / Redis driver / Codegen review→bugfix 循环，2026-09-29～09-30）：Service 十域主链审查 RR-20260929-01～34 全部修复（另补三条旧 RR 残余），Redis driver 一项，Codegen 生成物退役 RR-20260930-01/02/04～10 九项。总 与第三～九批 ，阶段。**这批修复只改代码与生成模板，没有自动迁移任何存量数据**：Rank 去重账本、Activity pending proof、Platform 待办、Account 建角计划等都要求相关 owner 停写后一起升级，不支持新旧写者混跑；各条的旧数据对账边界见对应记录。

### 行为与 API 变化（升级前必读）

**Go API 签名变化（源码不兼容，调用方必须改）**

- **`service/mail.Mail.CancelClaim` 增加 `attempts int32` 参数（RR-20260929-20）**：旧 `CancelClaim(ctx, playerID, mailID, token)` → 新 `CancelClaim(ctx, playerID, mailID, token, attempts)`；`Service` / `BusClient` / `capability` 三个实现与 `kit/service/mail` 别名同步。调用方传 `claim.Attempts`（`ReserveClaim` 返回的 Claim 上已有），`attempts <= 0` 或 RPC JSON 缺 `attempts` 字段返回 `CodeRequestInvalid`，不能降级为 token-only。仓内 `kit/service/examples/split/consumer.go` 与 demo 模板 `demo/game/controllers/player/claim_mail.go.tmpl` 已改；**已生成工程的 `claim_mail.go` 是业务文件，`roost project sync` 不会更新，需手工补参数**。滚动顺序：先升级全部 mail owner，再升级调用方（旧 owner 忽略 attempts，新客户端连旧 owner 仍不安全）。
- **`service/session.ClaimStore` 由类型别名改为接口（RR-20260909-02 残余）**：旧 `type ClaimStore = versionstore.Store[int64, Claim]` → 新 `interface { versionstore.Store[int64, Claim]; versionstore.ConditionalDeleter[int64, Claim] }`。自定义 ClaimStore / 包装器必须实现并转发 `DeleteIf`，不提供“先 Get 再 Delete”的回退；内置 Memory / Redis store 已实现。
- **`kit/service/directory.New` 与 `kit/service/account.New` 要求 store 支持 `versionstore.ConditionalDeleter`（RR-20260929-21 / 19）**：Directory 的 state store、Account 的 `Slots` 不满足时构造返回错误（`directory: state store must support atomic identity-checked DeleteIf` / `Slots (atomic identity-checked DeleteIf is required)`）。计数 / 故障注入等包装器要显式转发该能力。
- **`service/mail.NewRedisEnvelopes` 的客户端窄接口由 `MGet` 改为 `Pipeline() redis.IPipeline`（RR-20260929-33）**：只实现 `SetNX/Get/MGet` 的自定义客户端需补 `Pipeline` 或改接正式 `IRedis`；传正式 driver 的调用方不受影响。自定义 `EnvelopeStore` 不受影响。
- **`kit/service/platform.Admin` 接口新增方法 `ResolvePendingAttempts(ctx, orderID, note string) (Order, error)`（RR-20260929-01）**：`Service` 已实现；仓外若有自己实现 `Admin` 的类型需补该方法。owner-only，不暴露到 bus。
- **`kit/service/global/activity.OpeningEntry` 新增 `Intent *Activity`、`Window` 新增 `ScanAfter *Key`（RR-20260914-02 残余）**：使用位置复合字面量构造这两个结构的仓外代码需改为命名字段。JSON 均 `omitempty`。

**新增导出（向后兼容）**

- `kit/service/platform.ErrDeliveryNotApplied`（RR-20260929-23）：collaborator 侧“确定没有外部效果”的哨兵，`Deliverer.Deliver` 返回时 wrap 它才会移除当前 pending attempt 并按原预算重试；其他错误一律保留 pending 进入 `exhausted` 等人工对账。`Deliverer` 接口签名不变。
- `versionstore.ConditionalDeleter[K, T]` 接口（`DeleteIf(ctx, key, expect, match func(T) bool) error`），`MemoryStore.DeleteIf`、`RedisStore.DeleteIf`（Lua 内比对完整原始字节后删值与索引）；`RedisStore.IndexRemoveIfAbsent(ctx, key) (bool, error)`（值 key EXISTS 才不删固定索引成员，RR-20260929-28）。原 `Delete` / `IndexRemove` 语义不变。
- `service/session`：`Config.Owners OwnerSource`、`OwnerSource` 接口（`SweepOwners(ctx, limit) ([]int64, error)`）、`OwnerSourceFunc`、`Service.SweepPending(ctx, limit)`、`Service.BackgroundSweepEnabled()`；`kit/service/session`：`ModOption`、`WithSweepOwners(source)`，`NewMod(release, reporter, options ...ModOption)`（变参追加，旧两参调用不变），别名 `OwnerSource` / `OwnerSourceFunc`（RR-20260929-09）。未配置 source 时后台 sweep 明确禁用，保留 lazy 清理。
- `kit/mods.ValidateClusterKeyPrefix(cfg, service, prefix) error`（RR-20260929-29 / 30 / 31）。
- `kit/service/account.RoleCreation` 类型，`Role.CreationID`、`Slot.Creation` 字段（RR-20260929-19）；`kit/service/platform.Order.AttemptSequence` / `PendingAttempts`（RR-20260929-01）；`activity.Participant.PendingRequestIDs` / `ProgressProofVersion`（RR-20260929-02）；`service/mail.Entry.EnvelopeExpiresAtUnix`（RR-20260929-04）、`SentRecord.Intent`（RR-20260929-16）、`SettledClaim.Deleted`（RR-20260910-02 残余）。均为 JSON `omitempty` 新字段，旧记录零值按旧语义读取、不猜测。

**配置与启动行为**

- **Rank / Platform / Activity 在 Redis Cluster 下拒绝无有效 hash tag 的前缀（RR-20260929-29 / 30 / 31）**：`redis.cluster_addrs` 非空时，`rank.key_prefix` / `platform.key_prefix` / `activity.key_prefix` 必须有非空、闭合的**第一个** `{...}`（空首对不能被后面的 tag 挽救），否则 `Mod.Init` 失败并点名配置键。单机前缀不变；此前被错误接受的配置现在启动失败，改配置前要按旧 key 空间做迁移计划，直接加 tag 不等于旧数据已迁移。
- **session Attach 拒绝携带释放态的资源（RR-20260929-14）**：`Resource.ReleasedAtUnix != 0` 或 `ForcedRelease` 返回 `ErrRunInvalid`；客户端回传服务端快照前须清掉管理字段。
- **account 已验证身份键编码（RR-20260929-11）**：`Identity.AccountID()` 对规范化 channel 中的 `%` / `:` 转义；普通 channel 的账号 ID 不变，含这两个字符的 channel 派生 ID 变化，读旧 ID 只有 Channel / OpenID 与 verifier 结果一致才复用。
- **chat 自定义频道键编码（RR-20260929-07）**：Kind 中的 `%` / `:` 可逆转义；含这两个字符的旧自定义频道需停写后按明确类型复制到新键，不读歧义旧键。`Page.Gap` 语义扩大为“本页跨越的任何缺口”（含页内 / 尾部洞），`HasMore=false` 不再等于从未丢消息（RR-20260929-27）。
- **rank Redis 去重账本字段 `applied` → `applied_v2`（JSON 数组，RR-20260929-05）**：读时兼容旧格式，下一次写入升级，损坏账本拒绝更新；新旧节点不能并发写同一榜键。
- **`redis.IPipeline.Exec` 契约（RR-20260929-34）**：签名不变，但现在 aggregate 为 nil / `redis.Nil` 时逐命令返回首个非 Nil 错误——没有 future 的写命令（HSet / RPush / ZAdd…）失败时 `Exec` 不再返回 nil。以前把 nil 当写成功的调用方会开始收到真实错误；已执行的命令不回滚。
- **`ReserveClaim` 对 `ClaimAttempts < 0` 或 `== MaxInt32` 的条目拒绝（RR-20260929-20）**，防止代次回绕重用。

**生成物形状变化（Codegen，需 `roost generate` / 手工合并）**

- **各生成器删除最后一个输入 / 标记后退役旧产物（RR-20260930-01/02/04～09）**：servicerpc `-check` 把不在预期集合、带自身生成头且记录同一 regenerate 命令的 `_rpc_gen.go` / `_rpc_assembly_gen.go` 报为 `STALE: x (orphan)` 并失败，普通运行删除；protocol 定义清空时退役 proto / PB / msgid / JSON manifest / bind / robot / handler；entity 退役 `_gen_wire.go` / `_gen_wire_test.go`（同包首实体退休时剩余实体接管 `RegisterEntity`）；nest 退役 wrapper / 两个 sender / guard test（`-sender=false` 退役 sender 半边）；attribute 退役 `gen_*_attribute.go`；eventgen 退役三份 `event_*_gen.go` 与孤儿 `_event_gen.go`（handler 仍引用退役事件时报错不删）；webroute 退役无路由的 `webroute_gen.go`。只删带各自生成头的文件，手写同名文件与改过生成头的文件保留。`roost generate` 的暂存快照 / `--check` 漂移把无 `Code generated` 注释的默认 `protocol.proto` / manifest 也纳入（`protocol.IsGeneratedArtifact`，internal 包）。
- **attribute `-output` 只允许单个 profile（RR-20260930-06）**：多个 profile 共用一个 `-output` 现在报错（此前后写覆盖前写）。
- **tablegen `_manifest.json` 升到 v2（RR-20260930-09）**：`{"version":2,"generated_at":…,"tables":{"<name>.json":"<sha256>"}}`，据此退役未改动的孤儿 JSON，已改动的报错要求人工处理，手写未登记的 JSON 保留。**旧 v1 manifest 目录若有当前 meta 未认领的 JSON 会明确失败**（v1 没有归属记录，不能判断是旧生成物还是手工数据）：v1 工程先在 meta 齐全时跑一次生成升级 manifest。新脚手架直接写 v2 空 manifest；`roost` 在 CSV 目录为空但 manifest 存在时不再跳过 config-data 步骤。
- **errcode 改为 Go AST 提取（RR-20260930-10）**：注释 / 字符串里的 `errcode.Define(...)` 示例不再入表；含候选文本但语法错误的文件现在报解析错误。
- **game-demo 平台模板（RR-20260929-23 / 32，write-once，`roost project sync` 不更新，已生成工程需手工合并）**：`internal/service/platform/collaborators.go` 的 `grantStore` 接口由 `HSet` 改为 `HGet` + `Eval`，首次 durable grant 单键 Lua 原子首写并核验身份，未绑定 / 未知商品 / 编码失败 wrap `platform.ErrDeliveryNotApplied`；新增脚手架步骤 `internal/service/platform/purchase_delivery_test.go`。混合旧 producer 仍会无条件覆盖字段，需升级全部投递 owner。

### Fixed — Core、生成链路与 CI（A 线）

- **integration 覆盖门禁识别 Redis Cluster 套件**：`kit/service/mail/batch_cluster_integration_test.go`（RR-20260929-33）以 `ROOST_REVIEW_CLUSTER` 准入，此前被门禁归为全环境套件、要求故障矩阵运行它，main 的 `ci` / `nightly` 因 `TestFaultMatrixScriptNamesEveryFullEnvironmentSuite` 一直红。现在门禁分三类：`REDIS_ADDR` → ci.yml Redis job，`ROOST_DATAENGINE_IT` → `dataengine-env.sh test`，`ROOST_REVIEW_CLUSTER` → 新增的手动入口 `kit/scripts/integration/redis-cluster-suites.sh`（CI 无集群，这些用例在 CI 里一律 skip，由 `TestRedisClusterScriptNamesEveryClusterKeyedSuite` 钉住包清单）。
- **`cache.AtomicLocalStore` 时钟记录随存活键数有界（RR-20260930-03，P2）**：此前覆盖写、Delete、过期都不回收时钟记录，键数远低于上限、永不淘汰的 Remote 快照 L1 缓存随写入次数线性增长（C01 24 小时堆涨到 4.7GB，v1.10.0 起即有）；现在超过 `2 × 存活键数 + 1024` 时就地压缩，准入规则与淘汰顺序不变。覆盖写约多 11ns、0 B/op。remoteflow 负载 harness 新增 `ROOST_REMOTE_HEAP_PROFILE_MINUTES`（默认关闭）。

- **生成的 player TCP 与 game-demo 场景连接测试先等会话登记（RR-20260928-15）**：生成的服务器先写认证 ack、再登记会话，`server_gen_test.go` 的 6 个用例与 `scene_connections_test.go` 的两个用例原来拨号后直接断言，高负载下偶发 `active sessions = 1, want 2`（framework-compat source-head lane）。只改测试；已生成工程 sync 更新 `server_gen_test.go`，`scene_connections_test.go` 是业务文件需手工补。
- **测试**：remoteflow 生成链路补 Remote 持久拒绝与收尾的端到端用例（REMAINING C34、B27 第 1 批）——装配改用正式 `ManagerAccess` 作 Remote loader 并接 entitysync，覆盖 Durability 0～3 持久拒绝后的卸载、重载全量与重载后可写，strict 确认截止后的延迟回调，结果未知后停机 / fence，嵌套 / 收尾阶段独立事务的拒绝，快 worker 删除 Remote 实体；`scripts/test-remote-generated.sh` 默认一起运行，新增 `ROOST_REMOTE_COUNT` / `ROOST_REMOTE_RUN`。

### Fixed — Service

#### account

- **建角补偿不再误删别人已提交的名字（RR-20260929-03，P2）**：名字 owner 只用 accountID，跨服同账号复用已提交名字，失败后释放的是他人角色的名字；现在 nameOwner 用 account/server slotKey，任何已提交的同 owner claim 都拒绝复用，失败只清理自身暂占 slot。旧 bare-account owner 名字保持原状。
- **已验证身份键碰撞（RR-20260929-11，P2）**：channel/openID 的冒号边界未编码，两个不同身份可映射同一账号；现在转义 channel 中的 `%` / `:`，读旧 ID 只有 Channel/OpenID 与 verifier 结果一致才复用，不匹配拒绝而不合并。既有歧义碰撞需人工拆分。
- **slot 写后响应丢失不再补偿删角色（RR-20260929-12，P2）**：`Update` 返回 error 被当作未落盘，角色 / 名字先删再用旧版本删 v2 的 slot；现在失败先 Get 核对 PlayerID/account/server，已应用返回成功，读失败返回角色与 unknown 错误保留数据，确认未提交才补偿。
- **建角未知结果向前恢复（RR-20260929-19，P2）**：初始 Slots.Create / Roles.Create / Names.Commit 的错误都可能发生在写入后，旧流程留下空 slot、孤儿角色或无角色的 committed 名字。现在 slot 持久保存 `RoleCreation` 计划（随机 ID、预分配 PlayerID、名字、Claim、Admitted），同名重试共享计划与 PlayerID、幂等返回原角色；一旦 Admitted 不再删除可能已提交的角色，只有确定的建角前名字冲突或 foreign allocator ID 才补偿；未发布角色被 SelectRole / ValidateSession / UpdateProfile 拒绝。旧空 slot 无 CreationID 返回 ErrConflict 等对账，无后台扫描器。
- **Profile 返回值不再别名 MemoryStore（RR-20260929-22，P3）**：UpdateProfile / ValidateSession / CreateRole 重放返回私有 clone，修改返回值不再绕过 CAS 改存储。

#### mail

- **过期不可见条目不再占满邮箱（RR-20260929-04，P2）**：条目没有正文到期信息，列表隐藏正文但不回收 unread 与容量；新增 `Entry.EnvelopeExpiresAtUnix`，List / Deliver 的 CAS 内按已知期限回收条目、unread 并写 evicted 墓碑，在途未结算 claim 保留。旧条目期限 0 不推测过期。
- **正文写入瞬时失败后同 RequestID 可恢复（RR-20260929-16，P2）**：send ledger 先提交但未保存意图，重试只看到缺失 ID；现在 `SentRecord.Intent` 保存独立克隆的 Envelope，同 RequestID 恢复固定 MailID / 正文 / 原期限并读回确认后投递。旧 ledger 无 Intent 且缺正文仍 ErrConflict。
- **取消预约按代次校验（RR-20260929-20，P2）**：稳定 Token 表示同一奖励，旧 `CancelClaim` 仅按 Token 清 Deadline，迟到的旧取消会解除新一次预约；现在 CAS 内同时匹配 Token 与 ClaimAttempts，旧代次取消返回 false、重复取消 no-op，`CommitClaim` 仍按稳定 Token 确认。Go API 变化见上节。
- **未领取直接删除的邮件不再被重投复活（旧 RR-20260910-02 残余，P2）**：复用 SettledClaims 墓碑加 `deleted` 标记，淘汰 Entry 时保留删除身份与 envelope expiry；Deliver 不复活、Reserve/Commit 维持 Missing，容量不足拒绝新投递，已到期证明可回收。所有 mailbox owner 一起升级，旧节点会按 legacy 策略丢掉新删除证明。
- **Cluster 下多封分页不再 CROSSSLOT（RR-20260929-33，P2）**：普通 prefix 下单 key CAS 都能成功，信封页的多 key `MGET` 却要求同槽；`GetMany` 改为经既有 `IPipeline` 排队单 key GET、一次 Exec、逐 future 取结果，`ErrNil` 才是缺失，空字节 / 坏 JSON / WRONGTYPE 明确报错。键、JSON、TTL、`EnvelopeStore` / RPC 不变；不强制共同 tag。

#### platform

- **迟到发货与人工结算按 attempt 身份归档（RR-20260929-01，P1）**：计时 backoff 耗尽不等于外部调用已停止，旧成功回包无条件写 delivered；现在 Order 持久化单调 `AttemptSequence` 与 `PendingAttempts`，结算 / 重开拒绝未知在途结果，回包按 attempt 归档；新增 owner-only `ResolvePendingAttempts`，人工确认全部外部请求已停止并对账后才清理。旧订单没有 PendingAttempts，不能凭零值证明无在途请求。
- **外部发货未知错误不再清除 pending 允许再发货（RR-20260929-23，P1）**：新增 `ErrDeliveryNotApplied`，只有 collaborator 明确证明无外部效果才移除当前 pending 并按原预算重试；其他错误保留 PendingAttempts 进入 exhausted 停止自动重试，退避到期但仍有在途证明时同样转人工，迟到成功仍能完成原 generation。`DeliveryExhausted` 现在也表示结果待对账，Attempts 可能小于 MaxAttempts。
- **重复 HandleCallback 的 receipt 不再共享切片（RR-20260929-24，P3）**：构造 receipt 时 clone Order（含错误分支），修改 PendingAttempts 不再绕过 MemoryStore CAS。
- **缺失订单索引原子退休（RR-20260929-28，P1）**：迟到 ghost 退休的无条件 ZREM 会删掉新 paid 订单的 pending 入口；`RetirePending` 改用 `versionstore.RedisStore.IndexRemoveIfAbsent`，值 key EXISTS 才决定是否移除，同一段 Lua。原无条件 API 保留；旧丢索引订单不自动修复。
- **Cluster 有效 tag 准入（RR-20260929-30，P2）**：原“包含左括号”判断替换为 `mods.ValidateClusterKeyPrefix`，空 / 未闭合首 tag 启动失败。
- **game-demo 购买首次 durable grant 保留（RR-20260929-32，P2）**：稳定 OrderID 不能使可变 grant 内容幂等，catalog 升级后重试把 Count10 覆盖为 3；`grantDeliverer.Deliver` 先 HGet 已有字段核对身份恢复，只有 ErrNil 才查商品并经单键 Lua 原子首写，始终返回 durable winner 并检查身份；读取错误 / 写后回复丢失 / 坏内容一律不带 `ErrDeliveryNotApplied`。只改 demo 模板与生成测试，不改 Platform RPC / 订单 JSON。

#### activity（kit/service/global/activity）

- **未确认进度不再被 ring 淘汰重复计入（RR-20260929-02，P1）**：最近 32 次 ring 会淘汰已应用但 ledger 尚未确认的请求；现在单独保存最多 32 个 `PendingRequestIDs`，未确认不淘汰、满则背压，Applies 快照 CAS 拦住迟到的 reserved 读者。旧 ring 升级保守转 pending；不能与旧写者混跑。
- **最后一次 ACK 窗口不再被重试提前关闭（RR-20260929-08，P2）**：`AttemptDispatch` 先判断 NextAttemptAt 是否到期，最后一个 token 的 ACK 期限内返回 `ErrDispatchNotDue`，期限过后再耗尽预算。
- **非负累加不再回绕为负（RR-20260929-15，P2）**：participant CAS 内检查 Score/Progress > MaxInt64-delta 或 Applies==MaxUint64，拒绝 `ErrRequestInvalid` 并保留旧状态。
- **Opening 名额持久恢复、不再按超时回收（旧 RR-20260914-02 残余，P2）**：两个独立 CAS 无法证明已开始的 Create 在 grace 后不会落库；`OpeningEntry.Intent` 保存完整创建计划，Create 错误 / 超时不释放已承诺名额，超过 OpeningGrace 的 sweep 帮助同计划创建与确认，第 257 次准入被拒；旧超容量 Window 用持久 `ScanAfter` 有界轮转（每批 ≤256）。全部 owner 升级并排空旧调用后再启用；不猜测无 Intent 的 legacy 意图。
- **Cluster 前缀准入（RR-20260929-31，P2）**：`Mod.Init` 调用 `mods.ValidateClusterKeyPrefix`，无 tag / 空 tag / 未闭合 / 空首对配置启动拒绝并点名 `activity.key_prefix`；多 key dispatch / owed 原子写需要同槽。不迁移历史错误前缀。

#### rank

- **带逗号的 requestID 可去重（RR-20260929-05，P2）**：逗号连接的字符串无法表示含分隔符的请求；新 `applied_v2` 字段存 JSON 数组，读取兼容 legacy，下一次写入升级，损坏账本 fail-closed。
- **并发 no-op 不再覆盖幂等记录（RR-20260929-06，P2）**：只 CAS member 时分数不变检测不到去重 ring 的并发变动；Lua 同时比较 member 与完整 tagged ring，no-op CAS 失败也退避重读，Remove 同时删两个格式字段。高竞争可返回 ErrConflict。
- **Around 最大半径不再被页上限拒绝（RR-20260929-10，P3）**：radius=100 被接受但内部 Page limit=201 被拒；Around 委托 Page 时限制到 MaxPageSize=200，极限结果窗口远端少一条。
- **加法溢出拒绝落库（RR-20260929-26，P2）**：nextScore 在 int64 加法溢出时返回 `ErrScoreInvalid`，发生在 Lua CAS 与 ring 写入前，不消耗幂等键；已溢出的历史分数不自动推导。
- **Cluster 前缀准入（RR-20260929-29，P2）**：`Mod.Init` 使用 `mods.ValidateClusterKeyPrefix`，不改键格式或迁移旧榜；直接构造器调用者自行保证同槽。

#### match

- **Grouping 非法 Queue 不再 panic / 伪成功（RR-20260929-25，P2）**：FIFO / ScoreWindow 的公开 Group 先 `Queue.Validate()`，非法模式 / 大小返回既有 `ErrQueueInvalid`。

#### session

- **后台 sweep 有了公开 owner 接线（RR-20260929-09，P2）**：私有 `sweepOwners` 始终 nil，部署无法提供清理 owner 集合；新增 `Config.Owners` / `OwnerSource` / `SweepPending`，kit `NewMod` 接受 `WithSweepOwners`，Server 每 tick 调用。未配置时 `BackgroundSweepEnabled=false`，不扫描全 keyspace。
- **Attach 拒绝伪造的释放字段（RR-20260929-14，P2）**：调用者填 `ReleasedAtUnix` / `ForcedRelease` 可让 Finish 跳过 Releaser；现在任何非零值返回 `ErrRunInvalid`，管理字段只由释放流程写入。
- **Finish 重试成功后释放 claim（RR-20260929-18，P3）**：终态分支 `releasePending` 后直接返回不执行 `releaseClaim`；现在资源全部释放成功才调用身份校验的 releaseClaim，失败继续保留 claim 供恢复。
- **正常 Finish 的 claim 删除按逻辑身份原子校验（旧 RR-20260909-02 残余）**：run 置 terminal 后，旧 releaseClaim 的 Get/RunID 校验与普通 Delete 之间仍可被另一个 Enter 删除重建为同版本新 claim（v1 ABA）；新增 `versionstore.ConditionalDeleter.DeleteIf`（Memory 锁内校验，Redis Lua 比对完整原始字节后删值与索引），`ClaimStore` 显式要求该能力，RunID/OwnerID 校验落入删除原子边界。

#### chat

- **自定义频道键不再碰撞私聊（RR-20260929-07，P2）**：Kind 原样拼接冒号，shared 类型可产生 private pair 的同一存储键；现在对 Kind 的 `%` / `:` 做可逆转义，默认频道键不变。已发生的泄露不能靠新代码撤销。
- **时钟偏移不再漏清理、Gap 报告页内洞（RR-20260929-27，P3）**：Prune 遍历有界 Ring 按每条 StoredAtUnix 清理、最多 limit；pageOf 同时报告页内 / 游标边界及清空尾部缺失，Next/PrevCursor/HasMore 含义不变。所有历史读取 owner 一起升级。

#### directory

- **Cancel / Release 原子校验身份（RR-20260929-21，P2）**：外层 Token/Owner 检查与普通版本 Delete 分离，删除重建后版本重复，旧删除会移除新条目；改用 `ConditionalDeleter.DeleteIf`，Cancel 原子匹配 Token / Owner / reserved，Release 原子匹配 Owner / Token / State；`New` 拒绝不支持身份删除的 store。

#### global（kit/service/global）

- **迁移后旧路由 lease 不可续期（RR-20260929-13，P2）**：续期只检查 incarnation，不核对当前 route 的 epoch/global/group；Acquire/Renew 依据 route 快照 CAS 并写后再核验，Lease/LiveGames 同样核验当前绑定。跨模块消息仍须携带 epoch fencing。
- **lease 返回的 Load map 不再污染 MemoryStore（RR-20260929-17，P3）**：Renew/Lease/LiveGames 返回 cloneLease，Load map 独立。

### Fixed — Redis driver

- **Pipeline 缺失回复不再掩盖写错误（RR-20260929-34，P2）**：GET 缺失 key 在前、HSET 在后时 go-redis aggregate error 是 `redis.Nil`，wrapper 忽略后不再检查后续命令，`Exec` 返回 nil 而 HSET 实际被 WRONGTYPE 拒绝；现在 `redis/driver/pipeline.go` 先完成全部 future 赋值、保留真实 aggregate / 传输错误，aggregate 为 nil 或 Nil 时逐命令返回首个非 Nil 错误。仅缺失读取仍允许 Exec 为 nil，由对应 future 返回 `ErrNil`；部分执行不回滚。更新二进制即可，无数据迁移。

### Fixed — Codegen

- **servicerpc 删除接口标记后 `-check` 不再假通过、孤儿传输文件退役（RR-20260930-01，P2）**：零接口时直接返回、只比较当前所需文件；现在先生成预期集合再扫描输出目录，只认带自身生成头且记录同一 regenerate 命令的 `_rpc_gen.go` / `_rpc_assembly_gen.go`，`-check` 报 `(orphan)` 并失败，普通运行删除。跨包 `-emit assembly -out` 只清装配半边。
- **protocol 清空定义后旧产物退役、`roost generate` 真正提交删除（RR-20260930-02，P2）**：定义集合为空时退役可识别的 proto / PB / msgid / JSON manifest / bind / robot / handler 文件（配置了 player bootstrap 则先验证再写不引用旧 handler 的 bootstrap），定义非空时也按当前 handler 域集合清理消失的域；`codegen/internal/roost` 的暂存快照与 `--check` 通过 `IsGeneratedArtifact` 纳入无 `Code generated` 注释的默认 `protocol.proto` / manifest。
- **entity 删除最后一个 `//roost:entity` 后退役 wire 与 guard test（RR-20260930-04，P2）**：原来只扫描当前含标记的目录；现在带 `tool/entity` 生成头的旧 wire / companion test 也使其目录进入对账，同包首实体退休时剩余实体接管 `RegisterEntity`，显式 `-output` 只退役指定文件。
- **nest 删除最后一个 `//roost:nest` 后退役四类产物（RR-20260930-05，P2）**：wrapper、异步 / 同步 sender、sender guard test 按本次预期集合对账，`-sender=false` 退役 sender 两半；清理在扫描与 bootstrap 成功后进行。
- **attribute 删最后一个 profile 后退役旧实现（RR-20260930-06，P2）**：生成成功后扫描同目录 `gen_*_attribute.go`，只删带 `tool/attribute` 生成头且不在当前集合的文件；多个 profile 共用一个 `-output` 现在报错。
- **eventgen 删除最后定义 / handler 后退役旧类型与派发（RR-20260930-07，P2）**：零定义时先验证 `-game` 范围内 handler 仍引用退役事件则报错不删，通过后删三份固定文件；`handler.go` 对当前 receiver 集合与 `_event_gen.go` 对账删除孤儿。
- **webroute 删除最后标记后退役 `webroute_gen.go`（RR-20260930-08，P2）**：只删带 `roost webroute` 生成头、当前包已无路由的文件；扫描根目录不再因名称以点开头被跳过。
- **tablegen 元数据清空后旧 JSON 退役并记录所有权（RR-20260930-09，P2）**：`_manifest.json` 升至 v2 记录输出文件名与 SHA-256，未改动的孤儿才删，手写未登记的保留，已改动的报错；JSON 文件名限制为输出目录直接子文件。旧 v1 manifest 遇未认领 JSON 明确失败要求人工确认。
- **errcode 只提取真实 `errcode.Define` 调用（RR-20260930-10，P3）**：改用 Go AST，注释 / 字符串内的示例不再入 CSV；含候选文本但语法错误的文件明确报解析错误。

### 其他

- `AGENTS.md` 新增一段：用户明确请求修复 review/bug 时使用  skill；普通 roost-review 仍只审查记录（提交 `83c04243`）。
- 正式回归全部进包（`rr_20260929_round{1,2,3}_test.go`、`bugfix_*_test.go`、`retirement_test.go` 等），最终 service+driver integration/race 19 包 1035 pass 事件（3 个 Toxiproxy 用例因环境缺失 skip），见各批记录。未做真实 Broker 发奖 / Redis HA / 多进程强杀 / 生产迁移验证。

## [v1.17.2] - 2026-09-28

> v1.17.1 之后按  逐条处理的修复（RR-20260927-01～35，08 未使用；RR-20260928-01～14）与补测。**v1.17.1 生成的生产 compose 与镜像无法启动（RR-20260927-33 / 34），用这两者部署的工程升级后执行 `roost project sync`。** 生成器输出要求 roost-core ≥ v1.17.2（生成的 syncbus 测试用到 `kit/syncbus.JetStreamStreamFromConfig`）。
> 第五、六轮独立审计。

### Changed（行为收紧 / 需要注意）

- **Nest fence 之后拒绝外层提交（RR-20260927-06）**：引擎已 fence 时，仍在执行的消息自己的事务在交给 committer 之前返回 `nest.ErrNestFenced` 并回滚（此前结果未知来自 `AcceptMutation` 失败时 WAL 未 terminal，外层记录照常写入）。别的消息 fence 了引擎时，在途消息的提交同样被拒。
- **嵌套独立事务的裸 mutation 同样受 RR-74 约束（RR-20260927-07）**：外层 state / undo 事务中，`RunIsolatedTransaction` 里用 `AddMutation` 直写、按实体 ID 命中外层已快照实体的写入返回 `ErrNestedTransactionRollbackConflict`，什么都不提交。
- **handler 内新建的两处收紧（RR-20260927-11 / 21）**：`CreateInScope` 捕获失败时整条事务失败（业务吞掉错误也回滚、不重排）；同一 handler 里再建本 handler 自己撤销的同 ID 为确定失败（`errors.Is(entity.ErrEntityRemoved)`、不重排，此前可回滚事务空转到重排上限）。USER_GUIDE §4 判别表新增第 12 行。
- **Remote 托管实体 + sid 作用域 DAO 在提交路径拒绝（RR-20260927-09）**：`ValidateEntityRegistry` 与 Remote 事务进 WAL 前（`FinalizeLocked`）都拒绝该组合，错误满足 `errors.Is(entity.ErrRemoteManagedServerScopedDAO)`（`remoteentity` 同名哨兵为同一个值）。
- **同 fence 下拒绝 Remote 版本向量回退（RR-20260927-15）**：`SetRemoteVersionVector` 遇同 fence、更小 StateVersion 返回 `ErrRemoteVersionConflict`；只影响非 authority 兼容装配，迟到重放按过期处理。
- **strict 等 Remote 确认截止的回复同时满足 `ErrRemotePersistenceIndeterminate`（RR-20260927-24）**：兑现 RR-37 承诺；`ErrRemoteCommitTimeout` 与 `context.DeadlineExceeded` 保留，只增加 `errors.Is` 命中。
- **`RegisterEntityKindDefs` / `RegisterEntityKindCategories` 整批校验后再写入（RR-20260927-10）**：出错不留半批。
- **撤销新建实体改用 `entity.DestroyReasonCreateRevoked`（RR-20260927-12）**：此前为 `DestroyReasonCommon`；按原因分支的业务销毁回调需识别新值。
- **`ReleaseCast` 按实例释放（RR-20260927-26）**：handler 内 Destroy 后同 ID 重建时，`ReleaseCast(旧实例)` 不再放掉新实例的锁；新增 `EntityGuard.ReleaseEntityInstance`，`ReleaseEntity(id)` 语义不变。
- **非 Nest 持锁领头方冷加载时发布交回领头方 goroutine（RR-20260927-27）**：loader 发布要锁领头方已持有的实体时不再永久死锁，领头方按自己的 ctx 离开恢复成立。
- **entitysync 注销按当前登记 / 按实例（RR-20260927-22 / 28）**：`Unregister` 取锁后确认表项，旧 subject 已被 forget 时注销同 ID 的当前登记；`RetractSyncSubject` 在 `subj.mu` 内比对状态、只撤回传入的那个状态。
- **生成的 player TCP Mod 声明停机预算（RR-20260927-05，需 `roost project sync`）**：`StopBudget = player_access.tcp.shutdown_timeout`，托管 TCP 的服务 `shutdown.total_timeout` 与宽限期 +7s（game-demo 缺省 Mod 集 game 107s / 112s → 114s / 119s）；未手改的 `shutdown:` 段经 sync 自动更新，手改的看 doctor 提示。
- **game-demo 玩家 id 计数键移到 `<account.key_prefix>:player_id`（RR-20260927-03）**：首次分配时以旧键 `roost:demo:player_id` 的值为起点（旧键只读不删）；升级时先停掉全部 account 进程，回滚前要把旧键手工设为新键的值（见 demo/README）；已生成的 `collaborators.go` 需重新生成或手工合并。
- **game-demo 场景接卸载后重载与 `OnEntityLoaded → Rebind`（RR-20260927-18 / 23）**：玩家被仅内存卸载（原生步骤投影被 lease fence 跳过）后观察者收到权威全量；无人观看时卸载、之后被业务重载的玩家绑回场景；`NewScene` 在缺少实体运行时或 DataEngine `OnEntityLoaded` 时返回错误。场景文件 `internal/service/game/scene.go` / `scene_test.go` 是 demo 脚手架只写一次的应用文件，**`roost project sync` 不会更新**：已生成工程要按新模板手工合并（RR-20260927-19 的计数同理）。

- **生成的生产部署物可以启动了（RR-20260927-33 / 34，RR-20260928-04 / 05，需 `roost project sync`）**：compose 的 `tmpfs` 改为单条挂载（此前被 YAML 拆成 4 项，所有服务起不来）；生产镜像自带 `configs/data`（此前容器启动即 `stat dir configs/data` 失败并反复重启）；
  镜像 / compose / k8s / systemd 给相对的 `stats_log.dir` 一个可写位置，stats_log 写失败记 WARN 与 `stats_log.write_failures`（此前静默不落盘）；shell / systemd 安装把 `configs/data` 装进 release，**unit 的 `WorkingDirectory` 改为 `$APP_ROOT/current`**（数据随 rollback 回退），缺数据时在创建 release 之前拒绝，新增可选环境变量 `CONFIG_DATA`。
- **game-demo 生产示例与 k8s Secret 示例补齐（RR-20260928-06 / 07，需手工合并）**：prod 示例与 Secret 示例写出 `game_route` / `activity` / `platform`（`payment_secret: CHANGE_ME`）；Secret 示例与 prod 示例同源，`add mod` / `add saga` / `add transport tcp` 事后追加的段也进 Secret（此前按 Secret 部署缺 `saga:`，saga 按 8 GiB 默认建流失败）。这两份是脚手架，sync 不更新，已生成工程与仓库外的真实配置须手工补齐。
- **新增 `nest.ErrRemotePartRejected`，判别表改号（RR-20260928-03）**：带 Remote 批次的消息本地已提交、Remote 部分被明确拒绝时回复带该哨兵（部分已提交、不得整笔重试）；USER_GUIDE §4 判别表插为第 4 行（原 4～12 顺延为 5～13），新增第 14 行（`ErrNestCanceled` / `ErrNestTimeout`：调用方等待截止，结果未知）与第 15 行兜底（未提交）。
- **提交前的明确拒绝统一带 `nest.ErrCommitRejected`（RR-20260927-32）**：Remote 批次定稿拒绝、fence 后拒绝、嵌套写快照拒绝、准备提交记录失败等；只增加 `errors.Is` 命中，回复文本多一行前缀。
- **Cast 捕获失败强制整条事务失败（RR-20260927-31）**：与 RR-20260927-11 同一机制，业务吞掉错误也回滚、不重排。

- **pipelined 回退到 strict 路径时等 fsync（RR-20260928-11，行为变化）**：broadcast 与带 Remote 批次的 pipelined handler 回退到 strict 提交、经 `WAL.Append` 写入，此前 `Append` 只对 strict 等 fsync，这些记录实际是 async 语义（锁释放、Sync Confirm、AfterCommit、回复可能先于持久）；
  现在与 strict 相同，在锁内等一次组提交 fsync。同机对照 broadcast pipelined 吞吐 −21%、p50 +28%，与 broadcast strict 持平；快路径（`Enqueue`）不变。
- **pipelined + Remote 明确拒绝与 strict 一致（RR-20260928-09）**：带 Remote 批次的 pipelined handler 被持久明确拒绝时交 finalizer 回滚、隔离、仅内存卸载并从权威重载，Sync 门放行（此前实例一直隔离、重启前不可写，Sync 门永久冻结）。
- **strict / pipelined 的 Remote 等待失败除明确拒绝外都带 `ErrRemotePersistenceIndeterminate`（RR-20260928-08）**：tracker 被淘汰后重新登记报 `ErrRemoteOverloaded` 的回复不再误标 `ErrRemotePartRejected`（判别表第 4 行），改落第 2 行；本地已提交且嵌套事务也已提交时外层文案为 `nest: a nested isolated transaction also committed`（`errors.Is` 不变）。
- **shell / systemd 回滚连同 unit 一起回退（RR-20260928-10，需 `roost project sync`）**：每个 release 的 unit 记在 `$APP_ROOT/units/<version>.service`，install.sh 的自动回滚与 `rollback.sh` 装回目标 release 的 unit 并 `daemon-reload`（此前从 RR-20260928-05 之前安装的 release 升级失败时回滚报 `rollback also failed readiness`）。

- **shell / systemd 切换 release 先按当前 unit 停机（RR-20260928-12，需 `roost project sync`）**：install.sh 与 rollback.sh 先 stop（当前 unit）→ 切 current → 装入目标 unit → start，正在运行的版本按它自己的 TimeoutStopSec 停机；目标 unit 装不上时恢复 current 与 unit 并非零退出；rollback.sh 拒绝版本号 `.` / `..`。
- **CRLF 的 k8s Secret 示例与 LF 同样编辑（RR-20260928-13，行为变化）**：`add mod` / `add saga` / `add transport tcp` 按原行尾写回，sync 的停机块刷新支持 CRLF；认不出 Secret 结构时各命令统一在 stderr 打印 WARN 并照常完成——`add transport tcp` 遇到合并不了的 Secret 不再整体失败。

### Added

- 配置：`nest.entity_load_timeout`、`nest.unload_resync.{workers,attempts,queue_capacity}`（RR-20260927-13，缺省不变，负值拒绝启动）；`remote_entity.snapshot_l2_key_prefix`（RR-20260927-17，缺省空时键不变，设置或修改需整体重启）。
- API：`remoteentity.NewSnapshotL2StoreWithKeyPrefix`、`ValidateSnapshotL2KeyPrefix`、`Config.SnapshotL2KeyPrefix`；`entity.ValidateRemoteManagedDaoScopes`、`entity.ErrRemoteManagedServerScopedDAO`、`entity.DestroyReasonCreateRevoked`、`EntityGuard.ReleaseEntityInstance`、`UnloadResyncStats.Backlog`。
- API：`nest.ErrRemotePartRejected`（RR-20260928-03）、`kit/syncbus.JetStreamStreamFromConfig`（RR-20260927-35）。
- 指标：`stats_log.write_failures`（RR-20260928-04）；`entity.unload_resync.backlog`（RR-20260927-14，RR-20260928-01 起为进程内全部 ManagerAccess 之和）、`saga.step_inbox.mark_completed_error_total`（RR-20260927-16）、game-demo `scene_session_reopen_failed_total{reason}`（RR-20260927-19）。

### Fixed

- **生成器 / doctor**：Windows CI 上 RR-80 写失败用例（RR-20260927-01）；生成的 `Runtime.CloseSessions` 返回实际关闭数（RR-20260927-02，需重新生成）；`deploy/dev/run.sh` 登记游戏服传 `redis.db` / `redis.password`（RR-20260927-03）；
  doctor 对 0 或负的 `total_timeout` / `dataengine.shutdown_timeout` 按运行时 30s 判定，“Set it to”按配置的 dataengine 预算、各份不同时逐文件给出（RR-20260927-04）。
- **其他**：不可比较的自定义 `lock.Mutex` 不再 panic（RR-20260927-25 / 30）；共享冷加载领头方以任何方式离开都登记离开，迟到 `RunLocal` 不再永久阻塞（RR-20260927-29）；Guard 撤销记录按（EntityManager, ID）判定（RR-20260928-02）；demo 模板测试流名解析（RR-20260927-35）；saga 收件箱 claim 标记失败记 Warn 与计数（RR-20260927-16）；卸载后重载最坏延迟写成真实上界，默认约 43 小时（RR-20260927-14）。
- **测试与卫生**：`codegen/internal/roost` 包测试按参数缓存生成工程、慢用例并行，本机 265s→73s，修复 Windows CI 超时（RR-20260928-14）；nest 单用例可 `-count>1` 重跑（RR-20260927-20）；B40 同 ID 新建用例时序修正；仓库根不再跟踪 `glsvet` 二进制；32 个文件 gofmt（全仓 `gofmt -l` 为空）；`entity.ResetEntityRegistryForTest` 标 Deprecated；
  补测收为回归：B02 / B04 / B08～B10 / B13～B19 / B21 / B22 / B24 / B26 / B37，均见清单。
- **文档**：USER_GUIDE §4 判别表补 `ErrRemoteCommitTimeout` 并更正收尾阶段表述；`ErrNestedTransactionInRemoteMessage` 的 `PrepareRemoteWriteBatch` 窗口；RR-54 包装 Getter 契约；kit/README 的 `roost.room` / `roost.sync` 共用 `ROOST_SYNC`；多份修复记录追加更正与关闭说明。

## [v1.17.1] - 2026-09-27

> v1.17.0 之后的全部修复（RR-20260926-30、33～85）。生成器输出要求 roost-core ≥ v1.17.1（生成的 scene 桥接用到本版新增的 entitysync / policy API）。三轮独立审计的、
> 。升级前先读下面“Changed”。

### Changed（破坏性 / 行为收紧）

- **syncbus JetStream 流名随 prefix 派生（RR-20260926-56，需迁移）**：默认 prefix（`roost.sync` / 未写 prefix 的 `roost.room`）与显式写了 `syncbus.stream` 的部署，流名和 durable 游标都不变。
  写了非默认 prefix、没写 `stream` 的部署升级后改用派生流名；若旧 `ROOST_SYNC` 仍持有该 prefix 的 subjects，启动时报 subjects overlap 并失败（不会静默）。
  迁移：同一 prefix 的多个实例**不能滚动升级**——要么先给全部实例配 `stream: ROOST_SYNC` 沿用旧流，要么全停后升级；共用 NATS 时不要删 `ROOST_SYNC`，只从中移除本 prefix 的 subjects；
  清理旧流上本部署留下的孤儿 durable consumer。kit/README 中“不同 prefix 即各有各的流”对兼容映射的 `roost.room` / `roost.sync` 不成立。
- **生成 TCP 传输：写失败即断开该连接（RR-20260926-52/68，需重新生成）**：一次推送写失败的连接由服务端关闭，客户端表现为断线重连；`write_timeout`（默认 5s）也是“慢到这个程度就断开”的阈值。
  `PushPlayer` 部分连接失败、其余收到时返回 `nil`。调用方截止在第一个字节写出前到期的推送按“写前拒绝”处理，不关闭健康连接（RR-68）。
  已生成工程执行 `roost generate` 覆盖 `internal/access/player/tcp/server_gen.go`。
- **停机总时长与部署宽限期按服务实际 Mod 生成（RR-20260926-42/51/66）**：Mod 可声明停机预算（dataengine 声明 `dataengine.shutdown_timeout`），App 在 `shutdown.total_timeout` 内先按声明值分配，未声明的 Mod 各保底 3s。
  生成器按每个服务注册的 Mod 计算 `total_timeout`（game-demo 缺省 Mod 集：game 107s，框架服务 23s），k8s / compose / systemd / dev 脚本的宽限期取 `max(公式值, 配置里实际生效的 total) + 5s`，
  不会低于配置；`roost project doctor` 在模板宽限期低于配置 total + 5s 时 FAIL。RR-66 之前生成、仍为统一 60s 的工程重新 sync 后宽限期保持 65s，Mod 多的服务应按 doctor 提示调大 total。见 DEPLOYMENT §8。
- **注册期拒绝矛盾的 Remote 策略（RR-20260926-45/60/71）**：`remote=managed` 实体不能使用 `dbscope=sid` 的 DAO（生成期与装配期双重校验）；冷加载与构建按 kind 在注册表里的实际 Remote 策略判定；
  手写 builder 先按 none 注册、kind 定义后声明 managed / mirror 且生命周期矛盾时，`RegisterEntityKindDefs` 返回错误、`MustRegisterEntityKindDefs` 在启动期 panic（此前静默接受）。生成工程不受影响。
- **Nest 不再重排可能已提交或不可回滚的消息（RR-20260926-49/64/65）**：越过提交点的事务、handler 内嵌套独立事务已提交（或结果未知）的消息、不可回滚 handler 内新建实体遇锁冲突的消息，
  都不再自动重新准入，回复分别带 `ErrAfterCommitFailed` / `nest.ErrNestedTransactionCommitted` / `nest.ErrCreatedEntityLockConflict`。带任一“可能已提交”哨兵的回复不得重试整笔业务。
  事务内新建实体按 Cast 锁序取锁，可回滚事务冲突时整条回滚后重排（RR-48）。纯本地 strict 已提交后的释放 / 回调错误同样带 `ErrAfterCommitFailed`（RR-53）。
- **Remote 结果未知与拒绝（RR-20260926-37/39/58/61/62）**：确认无结论时 Sync Confirm 与 AfterCommit 交给 finalizer，拿到持久结论后执行一次；持久结论到达时 Nest 已停机 / 已 fence、快池拒绝投递，
  则该事务的 AfterCommit **不执行**（计数 `remote_entity.deferred_outcome_not_run_total` 并告警），需要可靠副作用的业务应改用持久记录 / outbox。
  持久拒绝后框架自动仅内存卸载被拒绝的实例，下一次访问从权威重载，重载窗口内返回可重试的 `entity.ErrRemoteEntityReloading`（包裹 `ErrRemoteFenced`）；
  混合事务 Remote 部分被拒绝时只丢弃 Remote 实体的 Sync 内容，已提交的本地实体照常生效。
- **本地 lease fence 跳过（RR-20260926-30）**：saga 原生步骤因 lease fence 过期被跳过时，投影对同实体后续记录设屏障，跳过后驱逐该实体、从持久层重载，Sync 对原订阅者强制全量；不再 fatal、不再重启起不来。
- **卸载后重同步（RR-20260926-59/69/70/72）**：实体被仅内存卸载后仍有订阅者时，框架在快池之外从权威重载并 Rebind 全量，重载不了才对订阅者发 remove；政策（Interest / AOI / Group / Direct）撤销的订阅在实体重新登记后自动重新提交。
- **WAL**：fsync 失败后 terminal 粘滞，Ack / ticker / Sync 不再刷段、不推进 checkpoint 与 DurableLSN，票据错误包 `ErrCommitIndeterminate`（RR-20260926-33）；
  最后一段的零填充尾部按四条件判据截断（指标 `nestwal.recovery.tail_truncated.total`），其余仍 `ErrCorrupt`（RR-41）。

- **不能回滚的 handler 开始执行后不再自动重排（RR-20260926-73）**：memory handler（含带 Remote 批次的）开始执行后遇到锁超时 / 组迁移类错误只执行一次，回复带 `nest.ErrNonRollbackNotRequeued`（原因链保留）；准入阶段的失败照常重排。
- **嵌套独立事务的三条收紧（RR-20260926-74/75/76）**：`RunIsolatedTransaction` 要持久写外层可回滚事务已快照的实体时，在写任何持久记录前返回 `nest.ErrNestedTransactionRollbackConflict` 并自身回滚；
  消息带 Remote 批次时直接返回 `nest.ErrNestedTransactionInRemoteMessage`，函数体不执行，Remote 批次只随消息自己的事务收尾；嵌套事务提交结果未知时，框架在返回业务之前 fence 引擎（与消息自身事务同一入口），不依赖业务是否传回错误。
  判别规则：回复带任一“可能已提交”哨兵即不得重试整笔业务，只看 `ErrAfterCommitFailed` 不够，见 USER_GUIDE §4 判别表（RR-77）。
- **`dataengine.shutdown_timeout` 不参与生成（RR-20260926-77 更正文档）**：生成公式按 30s 计，只调大它不会改变生成的 `total_timeout` 与宽限期，须同时手动调大 `shutdown.total_timeout` 再 sync。

- **收尾阶段的独立事务不再认领消息（RR-20260926-84）**：独立事务是否属于消息改按入口判定。带 Remote 批次的消息在 post-release / 解锁后回调里调用 `RunIsolatedTransaction` 返回 `ErrNestedTransactionInRemoteMessage`；
  纯本地消息按嵌套独立事务处理（外层失败回复带 `ErrNestedTransactionCommitted` 而非 `ErrAfterCommitFailed`，结果未知时 fence）。handler 内（包括 memory handler 内经 `RunDetachedTransaction`，如 `skill/combatcomponent`）的调用修前就按嵌套处理，行为不变；变化只在收尾阶段（更正：本条发布时曾误写 memory handler 内行为也变了 N2）。
- **`entitysync.ReleasedSubscription` 新增 `Stamp` 字段（RR-20260926-85）**：用位置式字面量构造它的仓外代码需改为带字段名；自建政策判定释放应比较戳（`SubscriptionSource.SubscribeStamped`），不再用 `Holds`。

### Added

- 哨兵：`nest.ErrNonRollbackNotRequeued`、`nest.ErrNestedTransactionRollbackConflict`、`nest.ErrNestedTransactionInRemoteMessage`、`nest.ErrNestedTransactionCommitted`、`nest.ErrCreatedEntityLockConflict`、`entity.ErrRemoteEntityReloading`、`entity.ErrEntityLoadTimeout`、`entity.ErrEntityLoaderStopped`、
  `entitysync.ErrRegistrationCancelled`、`entity.ErrRemoteUnloadUnsupported`、`engine.ErrEntityAggregateCorrupt`。
- API：`entity.ManagerAccess` 的 `IsLoaded` / `Unload` / `UnloadRemoteEntity` / `ConfigureLoadTimeout` / `ConfigureUnloadResync` / `BindLocalExecutor`；`entitysync.Manager` 的 `Rebind` / `RetractSyncSubject` /
  `RetractUnloadedSubject` / `SubjectAwaitsReload` / `RegisterAfterRetirement` / `NewSubscriptionSourceWithResubmit`；`NestMgr.RunLocal` / `DurableWatermark`；`entitysync.Manager.NewSubscriptionSourceWithHooks`、`SubscriptionSourceHooks`、`ReleasedSubscription`、`SubscriptionSource.Holds`（RR-79）、`SubscriptionStamp`、`ReleasedSubscription.Stamp`、`SubscriptionSource.SubscribeStamped`（RR-85）；`kit/dataengine.Mod.OnEntityLoaded` / `StopBudget`；
  `nestwal.WAL.Terminated`；`driver.JetStreamSyncStream`；`entitysync.SessionOpenRetryable`。
- 配置：`player_access.tcp.dispatch_timeout` / `login_timeout`（RR-36）、`remote_entity.finalize_projection_timeout`（RR-38）。
- 指标：`dataengine.fence.evictions.{started,failed}.total`、`nest.remote.deferred_after_commit_error_total`、`nest.remote.post_commit_without_outcome_total`、`remote_entity.rejected_unload{,_error,_unsupported}_total`、
  `remote_entity.finalize_retry_total`、`remote_entity.finalize_status_read_total`、`remote_entity.quarantine_error_total`、`remote_entity.deferred_outcome_{error,not_run}_total`。

### Fixed

- **RR-20260926-33～47**（v1.17.0 疑点核实）：WAL fsync 粘滞、投影 Mongo 事务撞键卡死、handler 内 CreateInScope 进入提交边界且 kit 自动接 pipelined 水位、冷登录等待投影有截止、
  Remote strict 确认超时后 Sync 冻结、finalizer 与投影器并发发布、被拒绝隔离的 Remote 实体可重载、demo 重连不再移出新连接玩家、零填充尾部、`dataengine.shutdown_timeout` 生效、
  versionedLock 续期按代际绑定、Prepare 失败 Abort 不占快池续行、sid 作用域 DAO 校验、已提交回复带哨兵、准入冷目标判定不调 Getter。
- **RR-20260926-48～63**（修复合并后审计）：事务内新建实体交叉创建死锁、已提交事务被重排、WAL terminal 后重复驱逐、停机预算缩放反例、旧连接重同步循环、共享加载与调用方 ctx 解耦、
  快速重连 `ErrSubjectRetiring`、syncbus 流名隔离、GetOrCreate 瞬时 `ErrEntityRemoved` 有界重试、混合事务 Remote 拒绝、卸载后订阅者重载、装配校验、快池拒绝不就地执行回调、重载窗口可区分、测试与契约收尾。
- **RR-20260926-64～72**（第二轮审计）：memory handler 新建冲突不重排、嵌套独立事务已提交不重排、按 Mod 生成停机时长、handler 内 Destroy 后重建同 ID 实例取锁、临近截止推送不关健康连接、
  forget 不清新 subject 的通知器、政策订阅自动重新提交、按 kind 实际 Remote 策略判定、`RegisterAfterRetirement` 退役中返回值。
- **RR-20260926-73～80**（第三轮审计）：Cast 等锁期间目标被摘除返回 `ErrEntityNotFound`；政策重新提交交付前再次撤销时记录回到撤销表（Group / Direct 不再永久丢订阅）；
  会话关闭 / 业务注销时通知政策，`policy.Direct` 绑定表不再单调增长；doctor 逐份判定三份仓内配置并显示磁盘模板的实际宽限期，减少 Mod 后一次 `roost project sync` 即收敛，
  配置刷新与模板同一批提交、同受回滚与并发输入检查保护；USER_GUIDE §4 新增“是否已提交 / 能否重试”判别表。
- **RR-20260926-81**：handler 内新建撞上同 ID 撤销 / 销毁收尾中的实例（锁已释放、removing 标记未清）时，不再返回不重排的 `ErrEntityRemoved`，改为 `nest.ErrCreatedEntityLockConflict`：可回滚事务整条回滚后重新准入，不能回滚的 handler 不重排；Nest 之外行为不变。修复 RR-48 回归的偶发失败。
- **RR-20260926-82**：dataengine/engine 包测试可重复运行（只改测试）。
- **RR-20260926-83～85 与复核补修**：entity 包测试可重复运行（只改测试）；收尾阶段独立事务不认领消息；Direct 释放通知不再删掉会话重开 / 重新登记后新做、随即被撤销的绑定（Group / Direct 恢复语义与 RR-70 一致）；
  Cast 摘除错误带目标 ID（RR-73）；doctor 对读不懂的示例配置只指明文件与键，不再给误导性的建议值（RR-80）。
- `kit/scripts/integration/dataengine-env.sh test` 纳入 `./framework/dataengine/engine` 的真实 Mongo 集成测试（RR-30 新增）。

## [v1.17.0] - 2026-09-26

> **v1.17.0**。相对 v1.16.1 **含大量破坏性变化**：严格按语义化版本应升大版本，但模块路径保持 v1（v2 需 `/v2` 路径并重写全部 import），
> 沿用 v1.16.0 合仓时“破坏性变化发小版本”的惯例，**本版不遵守 SemVer 的大版本规则**。升级先读下方“Changed（破坏性）”，再执行 `roost project upgrade --consolidate`。

### Changed（破坏性，v1.16.1 → v1.17.0 补充）

以下为下文各节之外、此前漏记或本轮新增的破坏性 / 行为收紧：

- **Nest 快阶段执行约束**：handler、Guard 与本地回滚只在快池；快 worker 上不做 I/O 等待。快阶段访问未加载实体返回 `entity.ErrColdLoadInLogic`（不再冷加载，快 worker 上同时包裹 `fctx.ErrBlockingInFastWorker`）；
  声明目标未加载时统一准入**自动**走慢阶段预加载，生成 sender 与业务代码无需改动，`nest.SendOptionSlow()` 仍可显式使用；自定义 Getter 必须遵守 `entity.LoadedEntitiesOnly`。
  框架自带的等待入口（Repository 冷加载、投影等待、Remote 准备/提交/等待、快续行）在快 worker 上被调用时 panic `ErrBlockingInFastWorker`（RR-20260926-02/03/06/25/26）。
- **DataEngine**：自定义 `RecoveryGate` 需提供 `WaitEntityProjection`（重载前等待本实体投影，RR-10）；`Projector.Close` 后 `Flush` / `ReplayPass` 返回 `ErrRuntimeStopped`（RR-17）；
  `ProjectorOptions.OnFatal` 改为异步调用一次，回调内可同步 Close；fatal 后 `WaitEntityProjection` 与 `CommitSystem` 票据立即以 fatal 结束，关闭后返回 `ErrRuntimeStopped`（RR-10/17 复核）；
  Remote 写与 lease-fence receipt 同事务在 WAL 准入前拒绝 `engine.ErrRemoteLeaseFenceUnsupported`，saga 原生步骤不能写 Remote 实体（RR-19，见 SAGA.md）；
  自定义 remoteStore 回放历史混合记录需实现 `RejectRemoteCommitsInTransaction`（RR-19）。
- **Remote**：Durability 0 提交结果未知时交 finalizer，从未到达 Mongo 的事务由 finalizer 以同一事务 `_id` 写持久 Rejected 收敛（RR-28）；
  持久拒绝后实体**保持隔离直到重新加载**，不再解冻为可写（此前 Durability 1 首轮即读到 Rejected 的实体可继续写并把被拒绝的内存修改写出，已堵上）；
  tracker 中 Committed / Rejected 终态不再被重放失败覆盖（RR-11 复核）；Remote 批次按显式“已持久提交”状态决定 Commit / Abort，提交后错误（release hook panic 等）不再 Abort（RR-14/32）。
- **Sync**：`OpenSession` 在传输确认前会话不可见；确认期间同 ID 并发 Open 返回 `entitysync.ErrSessionOpening`，旧队列未退出时返回 `ErrSessionClosing`（包裹 `nettransport.ErrSessionAlreadyExists`），
  均表示未创建、可重试；确认期间 Subscribe 返回 `ErrSessionUnknown`（RR-15 复核）。字节软预算下被挡的冷创建不再每窗口重复打包，RetryLater 后游标不越过未尝试会话（RR-04/05 复核）。
- **kit/syncbus**：配置以 `syncbus:` 段为准，兼容读取 `room:` / `sync:` 并告警弃用；未知键告警；无效 `transport` 使 Init 失败（此前静默退回普通 NATS，RR-12）。
- **codegen `upgrade --consolidate`**：遇到无法自动映射的已删除 / 换包符号时逐条列出 `文件:行` 与指引并**非零退出**；kit 保留路径包名变化时补别名（RR-24）；旧 Entity 标记 `syncTopic` 须先手动改为 `syncNamespace`。
- 此前漏记：`entity.SubjectSyncState.CaptureSnapshot` 删除（M-13 收尾）；`remoteentity.NewVersionedLockFactory` 新增可变参数 `...WriteAuthority`；robot 使用的 lockstep 类型随 `sync/lockstep` 迁移。

### Added（2026-09-26）

- `engine.ProjectorOptions.ManualReplay`（外部测试夹具手动回放，生产装配不设置）、`kit/dataengine.Mod.WaitEntityProjection`、
  `remoteentity.MongoCommitter/Backend.RejectUnresolvedRemoteCommits`、`fctx.InFastWorker/WithFastWorker/BlockingError/AssertBlockingAllowed/ErrBlockingInFastWorker`、
  `entitysync.ErrSessionOpening/ErrSessionClosing`；指标 `nest.dispatch.slow_reroute.total`、`remote_entity.unresolved_reject_error_total`、`remote_entity.unresolved_resolved_total`、
  `remote_entity_transaction_final_overwrite_ignored_total`。

### Fixed（2026-09-26 复审与复验）

- **RR-20260926-01～09**：Sync policy 失败保留 LastError；Nest 快阶段禁冷加载；Slow 快阶段 RunLocal 自等死锁；字节软预算大对象饥饿；快照额度 Push 前预扣；快池阻塞入口 fail-fast；
  WAL 回放边界漏计；续行占用时队列容量口径；Remote 并行投影错误带失败事务 ID。
- **RR-20260926-10～24**：实体卸载后投影前重载（P1）、Remote 重放被新 fence 拒绝致投影卡死（P1）、syncbus 配置段失效（P1）及 12 条 P2。
- **RR-20260926-25～29、31、32（复验发现的回归与既有缺陷）**：冷声明目标自动慢阶段预加载（P1，离线玩家 saga 补偿 / GM 发放）；快阶段冷缺失不再 panic；快 worker 删除 Remote 实体确定拒绝不 fence；
  Durability 0 未提交结果持久拒绝收敛；kit/dataengine 集成夹具恢复；demo 闲置交还等待投影再释放租约；Remote 批次按显式持久提交状态收尾。
  复核补修：RR-04/05/07/10/11/12/15/17/19/22/24。**RR-20260926-30 未修复，需维护者拍板契约**。
- **已知风险（未修复）**：——saga 原生步骤写本地实体时，若投影积压超过租约期（demo 为 2 分钟），该记录被跳过而内存保留修改，之后同实体投影冲突、进程 fence 且重启无法自动恢复。缓解：避免投影长期积压（监控 WAL 积压 / BacklogWarning），必要时调大原生步骤 `LeaseDuration`。
- 修前负对照证据收入仓库。

### 2026-09-26 九项优化与快照调度（8ce21a5、a22c5a5）

- Sync：待快照请求增量索引、轻量 `Stats` 与显式 `AuditStats`；新入场 / 恢复分类公平调度共用预算并可借用空闲额度；冷创建与已有对象全量更新预算分开；恢复诊断与窗口边界修复。
- DataEngine：`projection.read_bytes`（ReplayReadBytes）独立限制回放读取保留量；Remote 有界滑动窗口并发投影（`RemoteProjectionWorkers`），只 ack 连续成功前缀。
- Nest：队列区分前驱等待与 worker 等待、峰值 / 年龄 / 拒绝 / 续行观测；指标 key 与单 ID 路径减分配。验收与已接受的性能边界见 交接文档 §4。

### 2026-09-25 Nest 双池复核

- 修复小等待队列在 worker 尚有额度时提前拒绝请求；1024 并发 / 16 等待位已完成调度回归。
- 修复 Remote 回滚 hook panic 遗留 Entity 本地锁。

### 2026-09-25 Nest 快慢双池

- 统一全部显式目标 ID 准入顺序；main/hb/cost/remote 收敛 Fast/Slow，共享慢队列。
- 所有 Nest handler/Guard 在快池，慢阶段的加载初始化与失败本地回滚同步交回快池；增加独立并发/整池等待容量配置。
- 。

### 2026-09-26 复审修复

- RR-10～24：实体重载投影屏障、Remote 提交/收尾分离、WAL 持久确认与关闭排空、syncbus 配置、Backend 并行能力及公会 ID。
- 新的 Remote 写 + lease-fence receipt 同事务在 WAL 前拒绝；旧 WAL skipped 记录补持久拒绝结论。
- `upgrade --consolidate` 补齐 `room`、`kit/room` 包迁移和 `RoomMod` / `NewRoomMod` 改名。旧 Entity 标记 `syncTopic` **必须先手动改成 `syncNamespace` 再重跑 upgrade**；demo 业务文件仍需按既有迁移指南重新生成或人工合并。


### 2026-09-25 资源预算与会话恢复

- Remote 完整写生命周期独立预算 `MaxConcurrentWrites`，默认 128；与 Nest 慢池并发、DataEngine WAL 上限分别配置，公开在途/上限/拒绝指标。
- Sync Hold/Ready/Close 按实际订阅遍历；修复同 ID 重开会话继承旧订阅（RR-10），补齐通用故障矩阵 Remote 入口（RR-11）。
- 1024 慢 worker 配 128 写预算短测 79.74 TPS 零错误；Sync 1% 变化本轮 50ms 门禁通过，5% 仍有少量长尾。配置迁移及实际验收边界。

### Fixed（Remote）

- **Nest 慢操作隔离**：Remote 获取、确认和释放使用独立有界慢池，业务和 Guard 在 cost 逻辑池执行；增加 `nest.remote_workers` 和启动 option，停机按依赖顺序排空，取消/过载仍清理批次。80 TPS × 10 分钟全量验收、race/vet 与 21/21 故障矩阵通过。

- **投影排队与超时**：独立 Entity 的纯 Remote 事务默认 8 路有界并行，保留同实体顺序和 WAL 连续前缀确认；提供 `dataengine.projection.remote_workers`。默认 5 秒请求等待不变，30 分钟实测 59.997 TPS、108000 笔零错误，全量一致性与 21/21 故障回归通过。

- **持久写权限与批量投影**：正式装配将 ownership/grant 迁入 Mongo majority，原子提交校验最新许可，修复 Redis 未复制写丢失后的 fence 复用；同一事务按集合合并 DAO/快照写入。当前未部署，默认统一严格许可校验并移除旧协议迁移入口。
- **Remote 回执重放快路**：DataEngine 已落库后的发布阶段直接读取并校验持久回执，省去重复 Mongo 事务；首次写入和并发重放仍保留事务内检查。
- **Remote 准入与诊断收敛**：删除默认弱校验分支，共享写复用持久 grant 的 ownership，Nest 全进程慢堆栈每 5 秒至多采样一次。
- **故障测试资源清理**：关闭集成夹具时删除本次独有的 JetStream 流，避免重复运行耗尽预留容量。

- **集群故障恢复**：Redis Cluster 连接错误后合并异步刷新拓扑，不重放不确定写操作；Kit 拒绝无有效 hash tag 的 Remote Cluster 锁配置。新增 。

- **准入预算**：冷 wrapper 构造不再执行脱离请求 context 的权威读取；多实体准入共享预算，调用方长 deadline 不覆盖 `OpTimeout`。补齐多进程故障与正式生成 Nest → Mongo/WAL → NATS 链路验收。

- **启停与锁代际**：启动幂等、失败可重试、停机超时保留清理责任；迟到解锁只更新同代状态；Redis Lua 精确保留 int64 版本/fence，分配失败不遗留 owner。

- **事务等待与准入**：FlushAll 保留调用时 tracker，避免终态淘汰导致错误等待；无效提交不再侵占 pending 容量。
- **Redis 快照写入**：RemoteChecksum 在驱动边界编码为精确十进制参数，修复本机可读而 L2 未写入。
- **事务缓存热点**：按首次完成顺序回收、常数时间计数；同包拆出事务跟踪，补真实 Mongo/Redis/WAL 恢复验收。

### Fixed（DataEngine）

- **投影身份与确定冲突**：事务内 Put 重复键不再查询已中止的 Mongo session；同批重复 ID 在 marker 查询前比较 digest，拒绝不同内容。

- **慢 Broker 退避**：Outbox 重试时间从当前发布失败时计算，避免整批旧时刻耗尽重试窗口；1/2/4/4 秒受控时钟回归通过。

- **启停与失败清理**：重复启动幂等、并发启停等待可取消、失败回收保留所有权，Runtime 明确关闭自己的 WAL。
- **Remote 永久冲突**：新建 meta 的重复 ID 归为明确版本冲突，触发 Projector 熔断并保留未 ack WAL。
- **重放内存分配**：读到可投影记录后才申请批次空间，删除中间事务 ID 切片；空闲/held 微基准 B/op 下降约 96%/94%，ack 顺序不变。

- **历史 Remote 创建 ID 冲突**（2026-09-24）：生成公会改用 Mongo 持久化发号，避免同 SID 重启复用 runtimeid；真实 WAL 证据与三轮 Mongo/WAL 恢复验证完成。历史冲突记录不自动丢弃。
- **Outbox 启停竞争**（2026-09-24）：统一启动/关闭状态，修复关闭后启动导致的重复 close panic；并发 race 回归通过。

- **投影与停机等待可取消**（2026-09-24）：Projector Flush/ReplayPass 和 Runtime 并发 Shutdown 等待操作所有权时遵守 context；保留单一投影、ack 与停机重试状态。

### Added

- **DataEngine 多 DAO 批量与积压治理**：支持有界本地多 DAO Mongo 批量事务、可安全重放路径的 checkpoint 合并、未 ack 事务准入上限和健康预警。36 样本复测中 pair/pipelined 最终落库约 48.6 → 2845.6 事务/s，保持 WAL/Mongo 持久化配置。

- **DataEngine 正式压力工具**：生成 DAO → Nest → 文件 WAL → 真实 Mongo，覆盖单/双/四 DAO、热点争用和固定速率输入；分别统计请求返回、最终落库、投影延迟、积压与 ack 成本。

- **DataEngine 恢复夹具**：100k WAL 跨段/慢存储取消/真实 Mongo 恢复；正式生成 DAO + Nest 的三次独立进程验证，覆盖 async/strict/pipelined、共享实体四文档交易、错误/panic 回滚、ack 丢失幂等重放与末文档冲突原子回滚。

- **Nest 消息吞吐夹具**（2026-09-24）：正式 Client、EntityManager 与 Guard 的热点/分散 Dispatch/Request 压测，统计实际完成吞吐、采样延迟、分配和错误，附独立进程复跑脚本。

- **正式 Entity Sync 双模式**（2026-09-24）：周期默认，变化触发可选；Nest 准入/解锁/确认边界、独立 DAO 客户端 dirty、生成器自动收集、有界冻结槽、提交关联的 Interest 事实、共享窗口预算及 Kit 启停接入。共用现有 Profile、版本与完整实体包线协议，不依赖示例游戏。

### Fixed（Nest）

- **Nest 截止复核**（2026-09-24）：pipelined 准入后 release hook 异常仍完成 WAL 责任并回复，新增 `ErrEntityReleaseFailed`；inline / 队列满降级的 AfterCommit 失败不再返回成功。

- **Nest 异步完成与 Ticker 竞争**（2026-09-24）：完成池等待 Guard 解锁后执行回调和回复；Ticker 的 Start/Stop 统一生命周期临界区，避免 Stop 返回后仍启动。

- **Nest 提交与释放边界**（2026-09-24）：pipelined 的 AfterAdmission 在写入 CommitLSN 后、解锁及异步交接前执行；release hook panic 不再泄漏组锁与 scope，覆盖部分加锁失败回退。后续正式双模式已接入，见上方实施记录；原始保留。

### Changed

- **Nest N1～N4 收尾**（2026-09-24）：同包职责整理、普通路由统一收尾、显式事务准入/释放/完成流程、可选分阶段指标、慢请求计时器安全复用与 tick 回调注册时复制；保持正式 Sync 双模式契约。新增可复跑微基准和 profile 脚本。

- **Sync 六项收尾优化**（2026-09-24）：按完整实体包组帧并遵守传输上限；可选 profile 装配校验与优先级冲突检查；快照对象/字节预算及会话轮转；Flush/编码/AOI 工作区复用；可靠队列全局驻留预算、准入起算的年龄限制与无需遍历的 Counters。原有预算默认关闭，线协议不变，大包可能产生更多完整帧。

- **Sync 低变化率优化与 profile 配置**（2026-09-23）：AOI 直接选择最远对象、合并观察者查询，Flush 聚合临时数据，会话引用表首次写入才复制；字段视图支持生成 DAO 字段名、显式优先级和 Interest 来源映射，同次 full-dirty/新订阅复用 snapshot 打包。新增 Flush/队列指标、可选队列字节预算和异步负载模式。1%/5% 目标负载分配约下降 58%/47%。

- **本 tick 共享组件编码**（M-20）：相同捕获结果由各会话共用，full/delta/profile 分开，缓存不跨 tick；会话外层帧和线格式保持。新增 EntitySync / frame 基准与 `scripts/perf/sync.sh`，支持固定参数、重复采样和 pprof。

- **Sync 可读性整理**（2026-09-23）：Manager 在原包内按生命周期、会话订阅、Flush 分为三个职责文件；提取重试基线恢复与订阅结算步骤，补充中文契约注释。数值与多字段排序改用 `slices` / `cmp`，保留事件稳定顺序；会话 map 拷贝使用 `maps.Clone`。删除仅旧内部测试使用的 `AsyncTransport.session`，同步 Group/AOI 命名与当前文档。包路径、公开 API 和线格式保持不变。

### Changed（破坏性）

- **Profile 来源选择与 demo 白名单**：Interest 统一按来源映射后的 profile 优先级选优，非单调的自定义 band→profile 映射可能与旧 min-band 结果不同；默认映射保持。Player/Monster demo packer 从忽略 profile 改为接受已声明的 default/near/far，自定义 profile 需加入声明。SyncProfile 线格式与已有用户自定义 packer 接口不变。

- **订阅所有权明确为来源**（M-19）：Group / Interest / Direct 各实例独立持有 profile，重复订阅幂等，最优视图改变时补全量。`Manager.NewSubscriptionSource` 新增来源入口；原 Subscribe / Unsubscribe 签名保留，作用于默认来源。Group.RemoveSubject / Close 只释放本组订阅，实体销毁需显式 Manager.Unregister；Interest.Close 释放本来源订阅。

- **`nettransport.AsyncTransport` 只留 reliable**（M-18，2026-09-23，关闭 W-2026-09-23-01）。删掉 latest-only datagram lane（`SendDatagram / SendDatagramBatch`）、`AdmitBatch / OutboundFrame / AtomicBatchTransport / AdmissionError`、42 字节分片头（`DatagramHeader / FragmentDatagrams / InspectDatagram`）与配置 `MaxDatagramsPerFrame / MaxDatagramBytes / AllowOpaqueDatagrams`、统计 `Datagram*`；`NewAsyncTransport` 的下游参数收窄为 `ReliableSender`；`SendError` 去掉 `Channel`。UDP / KCP / QUIC 的裸 `SendDatagram` 保留（lockstep 用）。
- **同步块收进 `sync/`**（ARCH-12 S3 / S4，M-17，2026-09-23）。`entitysync` → `sync/entitysync`、`entitysync/policy` → `sync/entitysync/policy`、`statesync` → `sync/frame`（包名 `frame`，`EncodeFrame / DecodeFrame / DeltaFrame / FrameFull / FrameDelta` → `Encode / Decode / Frame / Full / Delta`）、`nettransport` → `sync/nettransport`、`lockstep` → `sync/lockstep`、`syncbus` → `sync/syncbus`、`mirror` → `sync/syncbus/mirror`。`sync/` 本身没有 Go 文件。`spatial` 只留纯几何：`InterestManager / InterestCluster / InterestConfig` 搬进 `policy` 改名 `AOI / AOICluster / AOIConfig`（`InterestEvent` 一族随行，`RoomID / AddRoom` → `AreaID / AddArea`），`policy.InterestConfig.Spatial` 字段改名 `AOI`；`spatial` 导出 `SaturatingAdd / SaturatingSub / DivideCeil / SafeSpan`。迁移表新增第三阶段 `layout:`，`roost project upgrade --consolidate` 改写业务工程的 import（T-175）。kit 的 `kit/syncbus`、`kit/remoteentity` 路径不变。
- **传输契约归位 `nettransport`**（ARCH-12 S2，M-16，2026-09-23）。`SessionID / SessionInfo`、`Transport / SessionTransport / DatagramBatchTransport / TransportFunc` 与 datagram 分片头从 `statesync` 移到 `nettransport`；`FragmentFrame` 改为与帧无关的 `FragmentDatagrams(DatagramMeta, encoded, maxDatagram, maxFragments)`，`InspectDatagram` 改为接受两个上限；`statesync.Limits` 去掉 `MaxDatagramBytes / MaxFragments`。`entitysync.SessionID`、`lockstep.Room` 的会话类型改为 `nettransport.SessionID`。
- **`statesync` 只剩帧格式**（ARCH-12 S1，M-15，2026-09-23）。删掉 ARCH-10 之后没有调用者的老 `Replicator`、`SessionState`、`LODProjector`、`BuildDelta / ApplyDelta`、`ShadowStore`、`SnapshotRing`、`SchemaRegistry`、控制消息、`Reassembler`，以及 `nettransport.ControlPlane`；`Limits` 去掉 `MaxInflightFrames{,PerSession}`。业务代码只用到的 `EncodeFrame / DecodeFrame`、帧类型、`Limits`、`SessionID`、传输契约全部保留。
- **`room/` 包退场，`policy.Room` 改名 `Group`**（ARCH-10 命名收尾，2026-09-23）。ISyncBus 的 NATS / JetStream 实现从 `room/` 移到 `syncbus/driver`（契约仍在 `syncbus`）；
  kit 的 `room.RoomMod` 改为 `syncbus.SyncBusMod`，`mods.ModRoom` 改为 `mods.ModSyncBus`（值 `"syncbus"`，配置段 `syncbus:`，codegen 的 `-mods room` 与 roost.yaml 里的 `room` / `sync` 都映射到 `syncbus`）。
  `entitysync/policy.Room` 改名 `Group`：它是"成员全互见的集合"，与 `lockstep.Room`（战斗房间）不是一回事。
- **ARCH-10 收尾：held/ready 会话、`syncTopic` → `syncNamespace`、新包 `entitysync/policy`**（M-14）。`Manager.OpenHeldSession / HoldSession / ReadySession`：
  held 的会话可订阅不出帧，Ready 后首帧是新 epoch 的 FrameFull；demo 新增客户端消息 `scene_ready`（10024），`enter_game` 以 held 开会话，机器人在 `scene_watch` 后发它——
  首帧竞态消失。`EntitySyncBuilderParam.Topic` 改名 `Namespace`，codegen 标记 `syncTopic=` 改名 `syncNamespace=`（旧键报"已改名"）。
  demo 模板的 `InterestSystem` / `RelationSource` 搬进 core 成为 `policy.Interest`（直接驱动 Manager，`Apply() []Refusal`），新增 `policy.Room`、`policy.Direct`；
  demo 删除 `game/scene/runtime/{interest,relations,interest_test}.go`，`scene` 契约去掉 Source / Relations / SubscriptionChange / Interest。
  记录：`docs/bugfix/M-14-sync-policy-and-ready.md`。
- **实体同步统一为 `entitysync.Manager`，room 广播器整条退场**（M-13，ARCH-10）。`entitysync.SubscriptionCoordinator`、`room.RoomBroadcaster` /
  `RoomEnvelopeSink` / `RoomTransportSink` / `RoomManager` 全部删除；`room/` 只剩 ISyncBus。新形状：subject 自己持有订阅者表（`session → {profile, kind, baseVersion}`），
  进程一个 `Manager`（`Register/Unregister`、`OpenSession/CloseSession`、`Subscribe/Unsubscribe`、`Flush/Start/Stop`、`Stats/CheckHealth`、`SessionLost` 钩子），
  每 tick 给每个会话**一帧**；传输层只有两种失败——`ErrRetryLater`（整体不可用，tick 作废重来）和其他（该会话关闭）。
  `entity.SubjectSyncState.PrepareTick` 一次锁内同时捕获 delta 与新订阅者的快照。**线格式 v2**：去掉外层 room 帧头，帧就是 statesync 帧，
  `Epoch/Tick` 是会话时钟，`RoomID` 恒为 1；datagram 分片通道不再用于实体同步；demo 协议 `EntitySyncPush` 删掉 `Datagram` 字段。
  生成工程需重生成 `scene.go` / `scene_test.go` / `cmd/loadtest` / `protocol/def/entity_sync.go`；迁移对照见 `docs/bugfix/M-13-entitysync-manager.md`。
  承诺：`entitysync/manager_promises_test.go` 8 条 + demo `scene_test.go.tmpl`。

### Fixed

- **Sync 收尾**（RR-20260923-04～07）：旧 Push 不再覆盖 Hold/重开/新的订阅意图；首次 create 在途退出仍补 remove。Stop/Close 等待可取消，周期 Push 跟随 context，退出前拒绝重启。Group.AddSubject 部分失败回滚本组订阅并支持重试；跨政策释放不再撤销其他来源。

- **实体同步退订残留**（RR-20260923-01）：换 profile 或撤回退订后等待快照，退订/退役仍按会话已交付引用表发送 ObjectRemove。
- **实体同步部分交付重试**（RR-20260923-02）：逐帧采纳已准入的时钟与引用；后续 ErrRetryLater 保留已交付前缀，受影响订阅以全量恢复内容基线，准入统计包含部分成功帧。
- **实体同步满容量替换**（RR-20260923-03）：同 tick 先释放旧对象再分配新对象，合法替换不再因 subject ID 顺序误触容量上限并关闭会话。

- **场景 lane 不再让一个推不到的会话拖累同批其他人**（U-0278，C8，W-2026-09-22-03，T-173；codegen 模板）。生成工程的 `sceneLane.AdmitBatch` 此前逐个 `PushPlayer`、第一个失败就 `dropAsync` 并整批返回错误：排在前面的已经推出去（下一 tick 再收一遍），排在后面的一帧没推；接入层整体不可用时也把玩家踢出场景。现在按失败种类分流：`ErrTransportUnavailable` 整批报错让房间重试、不踢人；单个玩家推不到则它自己离开（一条 Info），其余人这一帧照常。`Leave` 不再为"已注销"记日志；生成的接入层对"无会话"的推送计 `player_tcp_push_no_session_total`。`TestAnUnreachablePlayerDoesNotStarveTheOthers`、`TestAnUnavailableTransportKeepsTheBatchAndThePlayers`（`scene_test.go.tmpl`）。记录：`docs/bugfix/U-0278-scene-lane-per-session-push.md`。
- **一个断线的观察者不再让整个房间的下发停摆**（U-0277，C3，RR-20260922-01，T-172）。`entitysync.Unsubscribe` 与 room 的退役此前以"Leave 信封投递给被撤观察者成功"为前提，投不到就恢复 Active；会话已经不在的观察者因此永远撤不掉，room 每次 flush 都为它生成帧，生成工程的原子传输在它那里整批拒绝，按 id 排在它之后的所有观察者从此收不到任何帧（16 机器人实跑 3–6 个 `pos_x` 永不到达，服务端零告警）。现在撤订阅无条件完成，Leave 尽力投递，投不到用新哨兵 `ErrLeaveNotDelivered`（wrap `ErrEnvelopeAdmission` 与原因）报给调用方；退役照样注销 subject 并把未投递的 Leave 报一次。**行为变化**：`RetireSubject` 不再无限重试、`Stop` 不再因此返回错误。`TestUnsubscribeRemovesTheSubscriptionEvenWhenTheLeaveCannotBeDelivered`、`TestFlushStillReachesTheOthersAfterAnUnreachableObserverIsUnsubscribed`、`TestRetireSubjectCompletesWhenASubscriberIsUnreachable`。记录：`docs/bugfix/RR-20260922-01.md`。
- **故障矩阵重新有了家，并且跑的是真实列表**（U-0276，C2，RR-20260922-02，T-171）。合仓把 kit 的代码与脚本搬进来了，
  没搬 kit 的 `.github/`，于是 `dataengine-env.sh test` 一天里没有任何 workflow 调用；脚本自己还在跑两个已经没有测试文件的目录
  （报绿）、并在一个不存在的 `../roost-core` 里找 core 的四个套件（打一行 NOT run 后退出 0）。现在脚本从模块根跑
  `./wiring/dataengine ./wiring/nats ./infra/storage/redis/... ./infra/network/etcd/driver ./infra/storage/mongo/driver`，nightly 加回 `fault-matrix` job，
  `TestFaultMatrixScriptNamesEveryFullEnvironmentSuite` / `TestSomeWorkflowRunsTheFaultMatrix` 把列表钉到带
  `//go:build integration` 的文件上。修好后第一次完整实跑就报出 `redis/driver` 的一格真红（W-2026-09-22-01）。
  记录：`docs/bugfix/RR-20260922-02.md`。
- **`service/mail` 的 Redis 集成用例终于有人跑**（U-0275，C2，RR-20260922-03，T-170）。M-11 把 mail 的传输半边下沉到
  `service/` 之后，`ci.yml` 的 `service-redis` job 仍只跑 `./wiring/service/...`，五个 `TestIntegration*` 两周里在 CI 上一次都没跑过，
  而"no Redis test was skipped"守卫只看它跑过的包。两条命令加 `./service/...`；`TestCIRedisJobRunsEveryRedisIntegrationSuite`
  要求 job 的参数并集覆盖每个读 `REDIS_ADDR` 的包。记录：`docs/bugfix/RR-20260922-03.md`。

## [v1.16.1] - 2026-09-21

### Fixed

- **game-demo：一次贡献现在会说出它落进了哪个活动窗口**（U-0273，C5，RR-20260921-01，T-168）。窗口每 300 秒滚一次，而 `Contribute` 与 `Standing` 各自按调用那一刻的时钟算窗口 id——所以"12:14:59 通关、12:15:01 看榜"问的是两个窗口。在此之前调用方无法把这种情况与"这一点没算上"区分开：`Contribute` 算出了窗口 id 却只返回不含它的 `Participant`，端点连那个返回值也丢掉，`FinishDungeonResponse` 里没有任何线索。CI 的机器人因此在整 300 秒边界上偶发红，**而错误信息说的是"计数不对"**。
  `ActivityRunner` 加时钟缝（没有它，边界只能等真实时钟，根本测不了），`Contribute` 返回窗口 id（失败时也返回——日志里"哪个窗口拒绝了它"值钱），`FinishDungeonResponse.ActivityID` 带上它。机器人按窗口分支：同窗口维持精确 1/1 的强断言，换了窗口则断言**新窗口不得继承那一点**——原来抖动的那条路径现在也在检查一个真实不变量。
  **未改**：窗口未开时贡献被拒仍然只记日志（`finish_dungeon` 的注释明说"一个窗口少了一点不是失败的副本"），只是日志里现在带上了窗口。
- **demo-publish 现在有可能发布成功**（U-0274，C5，RR-20260921-02，T-169）。它**从未成功过**（最近 30 次 0 成功）：生成工程自带 `.github/workflows/`，而 Actions 的 token 不被允许创建或修改 workflow 文件，推送被远端拒绝——而 `demo-generated` 分支一直被当作"最新 demo"。三仓合一仓修好了它前面的所有步骤，反而让这最后一段露出来。推送前把该目录挪成 `generated-github/workflows/`（不删：那些 workflow 是读者想看的东西），GENERATED.md 写明原因与恢复方法。

## [v1.16.0] - 2026-09-20

### Changed

- **三仓合一仓：roost-kit 与 roost-codegen 并入 roost-core**。框架从此是一个仓库、一个 Go 模块、一个 tag。业务工程只依赖 `github.com/tjbdwanghaibo/roost-core`。
  - **布局**：`kit/`（装配层 + `kit/service/` 的 12 个通用服务）、`codegen/`（生成器，CLI 在 `codegen/cmd/roost`）、`demo/`（game-demo 模板）各是 core 根目录下的一个顶层目录，带完整历史搬入。core 自己的包一个没动。
  - **升级方式（破坏性）**：`roost project upgrade --consolidate`（先 `--dry-run` 预览）。它两段一起做：先按包表把上一轮五仓合三仓留下的旧路径搬到 core 本体，再把仍在 kit 的那部分前缀改成 `roost-core/kit/`，并从 go.mod 删掉 `roost-kit` / `roost-codegen` 的 require。**顺序不能反**——`roost-kit/dataengine` 属于第一段（它在 core 本体），前缀先跑会把它送进 `roost-core/kit/dataengine`，那里没有这个包。
  - **旧 tag 仍可 pin**：没升级的工程不受影响。roost-kit / roost-codegen 两个仓库发最后一个版本后归档。
  - **依赖方向**：core 的包不得 import `kit/`、`codegen/`、`demo/`；kit 可以用 core；codegen 独立于它生成的那个运行时。合仓前这条由 Go 模块边界免费保证，现在由 `dependency_boundary_test.go` 的目录前缀规则钉住，并且是在搬动任何代码**之前**就位的。
  - **合仓不新增任何直接依赖**：codegen 只依赖 `gopkg.in/yaml.v3`，kit 的四个直接依赖 core 原本就有。
  - **生成器下限抬到 v1.16.0**：它产出的每个 import 都在这个版本之后才存在。
  - **CLI 安装路径变了**：`go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest`。
  - **新增 `--skip-deps`**（`project new` / `sync` / `upgrade`）：边界迁移有一段窗口——改写出来的 import 已经正确，而没有任何 proxy 能解析它们。这个开关把"改写文件"和"解析依赖"分开。
  - **发布清单收拢成 schema 3**：一个模块一个版本（`release:` 一行）。schema 2 的三个版本号里，codegen 那一行曾经漂了十个版本并把受保护的发布闸一起带红（U-0270）；漂移检查随发布一起搬进 `scripts/pretag.sh`。
  - CI：测试按 `go list` 分片成四格（不写包名清单，手写清单是第二个要记住每个新包的地方）；kit 的 Redis 集成 job 与 codegen 的四个门禁都搬了过来。
  - 方案、逐阶段门禁与三处"路径即数据"的教训。

## [v1.15.18] - 2026-09-20

### Fixed

- **`SmallSafeMap` 不再被写成空文档**（U-0265，C2；RR-20260920-07，T-159）。`MarshalBSONValue` 的签名是 `(bson.Type, []byte, error)`，而驱动的 `ValueMarshaler` 要 `(byte, []byte, error)`；`bson.Type` 是 `type Type byte`——**定义类型，不是别名**，所以接口从未被实现、方法被静默忽略，类型退回默认结构体编码器，而它的字段全是未导出的。
  修复的**主体是两条编译期断言**（`var _ bson.ValueMarshaler / ValueUnmarshaler = …`），不只是改签名：同样的坑 U-0261 刚踩过一次，两次都靠人眼发现。存量数据不受影响——这个类型从来没成功写进过 Mongo。
- **远端写的预算现在覆盖排队**（U-0266，C8；RR-20260920-08，T-160）。`beginWrite` 先在每实体一格的写闸上 `select`（只看调用方 ctx），拿到闸之后才套 `OpTimeout`；排队因此没有上界（调用方无 deadline 时是**无限**等待），配置 3 秒的 `op_timeout` 与一次 79 秒的 dispatch 可以同时为真。
  同包的加锁路径已经是“先设 deadline 再排队”，所以这是一处遗漏而不是取舍。**契约写死**：`OpTimeout` 是一次远端写的**总**预算，包含本地排队；超出返回 `context.DeadlineExceeded`（可重试）。新增计数器 `remote_entity_write_gate_timeout_total`。

## [v1.15.17] - 2026-09-20

### Added

- **`versionstore.IndexDefer` / `IndexDeferIn`**：把已有的索引条目挪到后面，不碰值。它为一个基于值的更新做不到的场景存在：一条**解不开**的记录仍然有索引条目，而那条条目会排在每一页的最前面；删了它等于藏掉一条需要人看的真记录，重写值又做不到。`ZADD XX` 语义：**defer 一个不存在的条目不会把它凭空造出来**。
  测试跑真 Redis（`ROOST_REDIS_TEST_ADDR`），因为索引操作是 Lua。

## [v1.15.16] - 2026-09-20

### Added

- **`versionstore.ErrMalformedRecord`**：把“这条记录读不回来”和“基础设施出问题了”分开（RR-20260920-05 的使能件）。两者要的反应正相反：超时值得立刻重试，而字节解不开的记录会永远以同样的方式失败。分不开的重试循环只有两个结局——对瞬时错误放弃，或者让一条坏记录永久占住队头。
  四条解码失败路径（无分隔符 / 版本非数字 / 版本为零 / 载荷解不开）都带上这个标记，codec 自己的错误保留为 cause；传输错误不带。测试 `versionstore/malformed_promises_test.go`（含反面例）。

## [v1.15.15] - 2026-09-20

### Fixed

- **BSON 装不下的那一半散列空间**（U-0261，C8；RR-20260920-01，T-155，**P1**）。snapshot 的 `Checksum uint64` 原样进 BSON，而 BSON 没有无符号 64 位整数：CRC64 高位为 1 的那一半载荷写不进去（`… overflows int64`），而这条 WAL 记录会在**每次启动恢复**时同样失败一次——进程从此起不来。
  按字段语义分开定编码：
  - `checksum` 只做相等比较 → 新类型 `entity.RemoteChecksum`，存**定长 8 字节**，保住全 64 位域；读取兼容历史的 int64 / int32 / double / 缺失。
  - `version` / `epoch` / `fence` 要参与 Mongo 比较（快照读 `$gte`、版本 CAS）→ 保持数字，域截到 `MaxInt64`，超出者在**写入任何东西之前**被拒绝（`ErrRemoteRejected`）。
  **API 变化**：`RemoteSnapshotChecksum` 返回 `entity.RemoteChecksum`，`RemoteSnapshotRecord` / `RemoteSnapshotEnvelope` / `RemoteSnapshot` 的 `Checksum` 字段随之改型（底层仍是 `uint64`）。
  **未做**：已经存在的毒丸 WAL 记录没有隔离流程，仍需删 WAL。
  测试：`remoteentity/snapshot_encoding_promises_test.go`（含“上下半区各一个普通载荷”的行为用例与旧格式兼容）。
  记录：`docs/bugfix/RR-20260920-01.md`。这条修完第十八批（Guild，远端托管实体）的阻塞解除。

## [v1.15.14] - 2026-09-20

### Fixed

- **普通 room delta 不再走会被覆盖的 latest-only 通道**（U-0260，C8；RR-20260920-02，T-154，**P1**）。一次 delta 是“相对上一帧的改动”，不是“最新的完整状态”；`RoomBroadcaster.flushStateBatch` 在入队成功后就提交了这一批、清掉 dirty，而 `AsyncTransport` 同 stream 只留最后一帧。第二帧不是第一帧的超集，于是第一帧独有的字段对那个客户端**永久**消失，服务端全程无错误。实跑：16 个客户端同场景时每轮 2~6 个永远收不到自己的 `pos_x` / `equipment`，40 秒后仍未到达。
  普通 delta 改走**可靠通道**：队列上限和 slow-consumer 驱逐把背压**说出来**，而不是安静地少发一个字段。
  新增 `RoomTransportSinkConfig.LatestOnlyDeltas`（默认 false）保留 datagram 路径：打开它是一个**声明**——那些帧必须是自包含的最新状态，或者被下一帧替掉不会丢任何东西。
  **行为变化**：默认部署的 delta 从 datagram 改为 reliable；慢消费者从“静默丢帧”变成`ErrReliableBackpressure` + 房间保留 dirty 重试（或按策略驱逐）。客户端无需改动，两条通道本来就都要处理。
  测试：`room/delta_durability_promises_test.go`（含一条行为级：连续两帧 delta 的内容都要到达下游）；`TestRoomTransportSinkRoutesLifecycleAndState` 编码的是被推翻的旧契约，改成断言新不变量。

## [v1.15.13] - 2026-09-20

### Added

- **`redis.CompareAndDelete`**：只在 key 仍然持有调用方上次看到的值时删除它（RR-20260920-03 的使能件）。
  没有它，"放弃我自己的那把租约"只能写成 `GET` 确认 + `DEL`，而两条命令之间租约可以过期并被另一个
  进程取得——这次 `DEL` 删掉的就是**别人的** key。`Applied` 报告是否删成，`Current` 在没删成时给出
  当时真正的值（key 不存在时为 nil），调用方据此区分"现在是别人的"和"本来就没了"。
  `Expected` 必须非 nil：不比较就删等于 `DEL`，从这个名字进来会读出一个它并不提供的保证。
  测试跑真 Redis（`ROOST_REDIS_TEST_ADDR`），因为要验证的是 Lua 本身。

## [v1.15.12] - 2026-09-19

### Added

- **步骤消费者可以在认领之前拒绝一条命令**（`saga.StepConsumerConfig.Admit`）。一个 durable 被
  一个服务的所有进程共享，命令因此投给"闲着的"进程而不是"持有这个对象的"进程；而两个步骤消费者都是
  **先 `Reserve` 再调 handler**，所以"这台机器不该执行"写在 handler 里已经太晚——错误的进程先拿走了
  租约，真正的持有者反而执行不了，消息在消费者之间空转。game-demo 的两进程实跑里 16 个礼物 saga 产生了
  248 次投递、24 条卡住（GAME_DEMO_TEMPLATE §9.11.3）。`Admit` 排在 `SubscribeDataEngineStep` 的
  `Reserve` 和 `SubscribeMongoStep` 的 `Handle` 之前，返回错误就原样 nak、不留任何痕迹，消息再次投给
  durable 的任意消费者。**约束**：它必须便宜、无副作用，而且不能在所有进程上都拒绝——没有进程接受的
  命令会一直重投到 `MaxDeliver`。nil 接受一切，单进程部署无需改动。
  测试 `saga/step_admission_promises_test.go`。

## [v1.15.11] - 2026-09-19

### Added

- **二级索引可以按所有者分组**（随 U-0257；RR-20260919-10）。`versionstore.RedisIndex` 多一个
  `KeyOf func(T) string`：索引集合由值算出来，于是"欠 3 号游戏服的有哪些"是一次有界读，
  而不是"欠所有人的里面筛出我的"。`Key` 与 `KeyOf` 恰好设一个，构造时校验。
  新增 `IndexDueIn` / `IndexRemoveIn` 读写具名集合。
  **约束**：索引键只能取值里不会变的部分——一次写只碰它当时算出来的那个键，键变了旧条目就成孤儿。


## [v1.15.10] - 2026-09-19

### Fixed

- **一次 loader panic 不再让这个实体永远加载不了**（U-0254，C7；RR-20260919-08，T-148，**P1**）。
  `entity.ManagerAccess` 与 `dataengine/engine.EntityRepository` 的共享加载都把"删 flight +
  `close(done)`"写在加载之后、没有 defer；loader / store / builder / 解码 / `OnInitFinish` 里的一次
  panic 会跳过这两步，留下一个永不关闭的 flight。进程还活着（Nest 顶层会 recover），但这个 fullID
  从此不可用——后来的每个请求都等到自己的 ctx 超时，而且**重试永远进不了 loader**。
  两层都改成 defer 收尾（写入稳定结果 → 删 flight → close(done)）；panic 变成带原因的稳定错误交给
  waiter（他们在别的 goroutine 上，在那里重新 panic 等于让他们替别人把进程带走），leader 继续 panic。
- **缺失实体在 single / broadcast 分派处不再被解引用**（U-0255，C8；RR-20260919-09，T-149）。
  生产 getter 对缺失返回 `(nil,nil)`；single 因此返回 runtime nil pointer 而不是 `ErrEntityNotFound`，
  broadcast 的逐实体 recovery 在 `Touch` 之后，一个缺失 id 会**中止排在它后面的所有实体**。
  同包的 multi / multiGroup 早就是 `e != nil && e.Touch()`。测试用生产形状的替身——现有 mock 对缺失
  返回 error，恰好掩盖了这件事。
- **索引里没有记录的成员可以退休**（U-0256，C5；RR-20260919-07，T-150，**P1**）。
  新增 `(*RedisStore).IndexRemove(key)`：只动索引、不动值，给"条目指向的值不在了"这一种情形
  （删除的两步之间崩过一次）。这样的成员 score 最老、永远排在页首，会被每一页读到、每次被拒、
  然后继续留着——`limit` 越小占比越大。kit 的 platform 用它在 `ErrOrderInvalid` 分支退休条目。


## [v1.15.9] - 2026-09-19

### Added

- **版本化存储可以自带一个二级索引，索引和值是同一次写**（U-0253，C4；RR-20260919-04，T-147，**P1**）。
  `redis.CompareAndSetCommand.Index`（member / score / remove）走一个双 key 脚本：**compare 通过之后**
  才 `ZADD` / `ZREM`，没通过就一个字节都不动；score 以十进制字符串传给 Lua，不让它去解析 Go 的浮点序列化。
  `versionstore.RedisConfig.Index`（`Key` + `Entry(T) (score, include)`）让 `Create` / `Update` / `Delete`
  自动维护它，新增 `(*RedisStore).IndexDue(maxScore, limit)` 按分数从低到高读一页。
  `include` 是关键：索引是**待办清单**而不是键空间的副本——值变成终态的那一次写就把条目退休掉。
  存在的理由：调用方在存储外面维护这样一个索引，必然是两次写，中间崩一次就留下一条谁也枚举不到的记录
  （对 platform 来说是一笔后台永远找不到的已付款订单）。语义对着**真 Redis** 验证
  （`redis/cas_index_promises_test.go`，`ROOST_REDIS_TEST_ADDR`），因为 Go 替身里的"同一次写"是假的。
  **多 key 脚本要求两个 key 同槽**：Redis Cluster 部署需要在前缀里放 hash tag，调用方选键布局、调用方负责。

## [v1.15.8] - 2026-09-18


### Fixed

- **`mail.Claim` 交出信封的过期时刻**（U-0241，C4，RR-20260918-05，T-135，**P1**）。领取的预留此前只带租约
  `DeadlineUnix`，而一个按 Token 去重的发放侧必须知道这个身份要活到什么时候——它自己算不出来：发送方的 TTL 是
  另一个服务的**配置**，把资产正确性绑在配置上，意味着一次合法的配置改动就重新打开一次重复发奖，且没有测试会红
  （game-demo 的账本固定留 31 天并论证"长于 `send_ttl` 720h"，而 `send_ttl` 只要求为正数）。
  `Claim.ExpiresAtUnix` 取自信封，是"这封邮件彻底不可领"的那一刻——去重记录可以在此之后遗忘，一刻都不能更早。
  测试：`service/mail/claim_expiry_promises_test.go`。记录：`docs/bugfix/RR-20260918-05.md`。
- **`spatial.InterestConfig` 增加单观察者订阅预算**（U-0240，C6，RR-20260918-08，T-134，**行为变化**）。
  此前只校验半径与分带，而 `BlockIndex` 拦的是**整图**格数——两道闸防的不是同一件事。一个观察者订阅的格数是
  `(⌈2·LeaveRadius/BlockSize⌉+1)²`，`Bounds 10000×10000 / BlockSize 10 / LeaveRadius 1000` 是合法配置、
  构造成功、实际登记 **40,401 个 block**，而那是每次观察者移动都要差分的集合：配错了不报错，只是慢慢变慢。
  现在 `MaxObserverBlocks`（默认 `DefaultMaxObserverBlocks = 1024`）在**构造时**按算出来的最坏情况拒绝
  （饱和加法，且被地图裁剪），新错误 `ErrInterestBudget`——采样式的检查会通过所有启动检查然后在生产里拒绝。
  格边长≈视野半径的经典形状（9~16 格）不受影响。测试：`spatial/observer_budget_promises_test.go` 四条。
  记录：`docs/bugfix/RR-20260918-08.md`。
- **room：房间可以接入 pipelined 提交的持久化水位了**（U-0233，C4；RR-20260918-02，T-127）。`EntityBase.LastCommitLSN` 的契约是尚未达到 durable 水位的内容不外发，`SubscriptionCoordinator.SetDurableWatermark` 早就在，但 `RoomBroadcaster` 自建并私有持有 coordinator，而房间与管理器的配置都没有水位源字段、内部也不安装——走默认房间链的 pipelined 部署因此拿不到这道屏障，首次订阅快照、单体 flush、批量 flush 三条路径都会把尚未持久的内容发出去。新增 `RoomBroadcasterConfig.DurableWatermark` 与 `RoomManagerConfig.DurableWatermark`（部署写一次，管理器传给它创建的每个房间），在房间可被订阅、可启动 worker **之前**装进内部 coordinator；nil 仍是无门，正是同步持久提交的情形。没有暴露 coordinator 本身——那是把可变裸指针交出去。测试 `room/durable_watermark_promises_test.go`（受控水位模型 + 记录型 sink，非真实 WAL group-commit）。记录 `docs/bugfix/RR-20260918-02.md`。
- **saga：原生 Nest 步骤的完成效果现在有人消费**（U-0231，C4；RR-20260917-07，Wanted-04 转入，T-125）。`EmitCompletion` 把完成结果作为 Nest effect 提交，所以它经 Data Engine 的 outbox 到达**效果流**的 `<effect_prefix>.saga.result.<sagaID>`，而 `Assembly.Start` 只订了 `<saga_prefix>.result.>` 与 `<effect_prefix>.saga.start`——原生完成不匹配任何默认消费者，saga 停在 waiting 直到 deadline 补偿。新增对称的 `SubscribeNestCompletions` 与 `AssemblyConfig.NestResults`（留空时从 `Starts` 派生，durable 默认 `<start durable>-result`：共用 durable 就是共用游标）；第三条订阅失败会 Drain 掉前两条，`Stop` 一并排空。`ErrNotWaiting` / `ErrNotFound` / `ErrInvalidRecord` / `ErrDefinitionMissing` 判为 Permanent——`Complete` 对已记录的回执幂等，一条陈旧消息不该堵住消费者。测试 `saga/nest_completion_promises_test.go`（记录型 JetStream 替身，非真实 broker）。记录 `docs/bugfix/RR-20260917-07.md`。

### Added

- **`dataengine.SyncFieldMeta`：生成的同步字段词汇表**（M-12 / ARCH-06，承接 W-2026-09-18-02）。
  每字段的掩码常量是 DAO 包私有的，所以一个写在别处的 packer 能把掩码交给 `MarshalSync` 却看不进去——
  这对默认 packer 没有缺陷（掩码不透明地进出），对要打自己客户端协议的项目则是缺一份词汇表。
  类型与 `SyncFieldByName` / `SyncFieldsOf` 两个只读助手在框架侧，表由 codegen 生成在掩码旁边，两者不会漂。
  **bit 只在同一份生成产物内稳定**，跨越构建的东西按 Name / WireName 键——注释里写明了，因为导出内部常量
  等于承诺一个跨版本 ABI。记录：`docs/bugfix/ARCH-06-sync-field-vocabulary.md`。
- **新增 `attribute` 包：属性系统的框架半**（U-0230，C4；RR-20260917-06，T-124）。`AttrID` / `AttrValue` / `Meta` / `Profile`（生成的 profile 实现的接口）/ `Selector`（层）/ `Snapshot`（Profile 是副本，读者改不动容器里的那份）/ `Container`（Install / Live / Snapshot / Apply / Dirty / ClearDirty / Remove / Layers，并发安全）。roost-codegen 的 attribute 生成器此前引用这七个名字而三仓都不提供，整条 feature 生成出来就编译不过；生成器同时改成产出包级访问器，所以工程侧这些名字可以直接是本包类型的别名。`Container` 只负责按层存放与快照，**不做层间合成**——合成规则各游戏不同。测试 `attribute/container_promises_test.go`。记录 `docs/bugfix/RR-20260917-06.md`。

### Removed

- **`RemotePolicyCapable`、`GetEntityGroupFunc`、`EntityGroupRemote` / `Player` / `Alliance` / `Other` / `Cnt` 删除**(M-04,**破坏性**;前置 M-01～M-03)。Capable 的全部作用是把 kind 放进第一个锁档,而锁档现在就是 kind 的 category,所以它说不出 category 说不了的事;`GetEntityGroupFunc` 是把 category 映射成锁档的应用钩子,值即锁档之后不需要映射,顺带去掉一个消费方在管理器启停时反复赋值与置 nil 的包级可写变量;`EntityGroup*` 那套 0 到 3 的标度没有对应物,`EntityGroupCnt` 本就无人使用。
  `RemotePolicy` 只剩 None / Managed / Mirror,`RemoteCapable()` 变成 `Managed || Mirror`。`GetEntityGroup` 只剩一条路径:从 ID 取 kind、一次原子载入取档;未知 kind 带 remote 位归 remote 档,否则归新增的保留值 `EntityCategoryUnknown`(255,排最后,保守答案)。M-03 的"声明才走新路径"双路径消失,声明 category 只影响命名与校验。
  **消费方须同版本升级 core 与 codegen 并重新生成实体接线**;标记里的 `remote=capable` / `remote=true` 要改掉并为该 kind 选一个 category;对 `GetEntityGroupFunc` 的赋值要改写成 category 取值;`EntityCategoryRemote` 占用值 1,旧工程里用 1 的非远程 kind 要挪走。详见 `docs/bugfix/M-04-drop-capable-and-the-group-hook.md`。

### Added

- **`service/mail` / `service/session` / `service/match` 现在持有 RPC 接口与传输半**（M-11，ARCH-01 / ARCH-04 收尾）。`Mail` / `Session` / `Matchmaker` 接口（`//roost:rpc`）与 `servicerpc -emit transport` 生成的 `*_rpc_gen.go`（方法常量、wire 类型、`RegisterHandlers`、`BusClient`、`Capability` 包装、`CapabilityName` / `LocalCapabilityName`）从 roost-kit 搬入，只依赖 core；`Server` / `ClientMod` / `OwnerCapabilities` 的装配半留在 kit 并从 core 的接口生成。subject、方法名、wire 字段、capability 名不变。传输测试（两种实现行为一致、错误码穿透、身份参数）随迁。记录：`docs/bugfix/M-11-rpc-interfaces-into-core.md`。

- **`manager`：manager 生命周期引擎从 roost-kit 下沉 core**（M-09，ARCH-02；来源 `docs/bug/REVIEW-2026-09-16-04.md` §7）。`Order` 给出按 `DependsOn` 的稳定拓扑序（无依赖关系者保持注册序，环 / 缺失依赖 / 重名 / 空名 / nil 按名报错）；`Engine`（`NewEngine` / `Register` / `Provide` / `Start` / `Stop(ctx)`）按序启动、逆序停止，Start 失败只回滚已成功者并把回滚失败一起 `errors.Join`，Start 途中收到关停即中止余下管理器，Stop 优先 `IManagerStopperWithContext`、逐个报错、幂等；`ErrRegisterAfterStart`。指标名与可断言的错误片段不变。kit 的 `ManagerMod`（Mod 名、capability 登记）在 core v1.15.4 发版后改为包装引擎，步骤见 `docs/bugfix/M-09-manager-engine-into-core.md`。

- **`service/mail` 与 `service/session`：mail、session 领域实现从 roost-kit 下沉 core**（M-07 / M-08，ARCH-01 第二、三批；来源 `docs/bug/REVIEW-2026-09-16-04.md` §7）。mail：`Envelope` / `Entry` / `Mailbox` / `Claim` 等类型、邮箱状态机（已读 / 删除 / 三段式领取 / 淘汰）、`EnvelopeStore` / `MailboxStore` / `SendLedger` 接口、`Service` 与 `New`、`NewRedisStores` / `NewRedisEnvelopes`、errcode 段与 `Error()`；session：`Run` / `State` / `Claim` / `LedgerEntry` 等类型、`Service` 与 `New`（幂等 Enter、每 owner 一个活 run、资源恰好释放一次）、`Admin` 操作面、`NewRedisStores`、errcode 段与 `Error()`。行为、Redis key、JSON 字段、错误码、RPC 方法名全部不变；领域测试随迁；核心不引用 kit（`dependency_boundary_test`）。`Mail` / `Session` RPC 接口、生成传输、Mod 留在 kit；kit 侧改别名包并删重复实现等 core v1.15.4 发版后做，步骤见 `docs/bugfix/M-07-mail-domain-into-core.md`、`M-08-session-domain-into-core.md`。

- **`service/match` 与 `servicemetrics`：match 领域实现与服务计数契约从 roost-kit 下沉 core**（M-06，ARCH-01 第一批；来源 `docs/bug/REVIEW-2026-09-16-04.md` §7）。`Queue` / `Subject` / `Ticket` / `Match`、errcode 段 550101–550199 与 `Error()`、`Store` 接口、票据状态机 `NewStore`、`NewRedisStore`、`Grouping` / `FirstComeGrouping` / `ScoreWindowGrouping`、`Config` 原样迁入，新增 `NewMemoryStore(cfg)`；`servicemetrics.Reporter` / `Sink` / `Wrap` / `Recorder` 迁入。行为、持久化 key、JSON 字段、错误码、RPC 方法名全部不变；核心不引用 kit（`dependency_boundary_test`）。kit 侧的 `service/match` / `service/servicemetrics` 在 core v1.15.3 发版后改为别名包并删掉重复实现，步骤见 `docs/bugfix/M-06-match-domain-into-core.md`。

- **推荐的 entity category 分类常量**(M-04)。`EntityCategoryWorld` / `PlayerScoped` / `Player` / `Other` 接在 `EntityCategoryRemote` 之后,值即锁序;`EntityCategoryUnknown`(255)保留给本进程不认识的 kind,任何 kind 都不得注册进去。它们是常量不是要求 —— category 现在是完整 uint8,项目可以插值或在 Other 之后继续;唯一的要求是远程托管的 kind 必须在 `EntityCategoryRemote`,由 `ValidateEntityRegistry` 校验。`EntityCategoryName` 对这几个值内置了名字,不声明也能打出可读日志。
- **entity category 的声明式锁序**(M-03,重构;前置 M-01 / M-02)。新增 `EntityCategoryRemote`、`EntityCategoryDef`、`RegisterEntityCategories` / `MustRegisterEntityCategories`、`EntityCategoryName`、`ValidateEntityRegistry`。应用声明 category 之后,**category 的值就是锁序**,低的先锁,没有单独的 order 字段;`EntityCategoryRemote` 固定最低,因为"远程托管实体最先加锁"是唯一有物理依据的排序约束,持着本地互斥去等分布式锁会把那把锁挡过一次网络往返。
  锁序在注册期派生进 `[256]atomic.Uint32`,`GetEntityGroup` 一次原子载入即可;managed 的 kind 即便被声明在别的 category 也强制按 remote 档排,同时 `ValidateEntityRegistry` 把这个声明报成错误。未声明 category 的应用完全走原路径,行为一字不变。`ValidateEntityRegistry` 目前只校验不封表,封表那一半留给生成器接管注册的那一步。实施记录与采用前提见 `docs/bugfix/M-03-category-lock-order.md`。
- **P3b：装配下沉——六个包新增 `Assemble*`**，kit Mod 只剩配置解析、能力注册与生命周期转交。
  `redis/driver.Assemble`（客户端 + 同连接池的锁工厂）、`etcd/driver.Assemble`（客户端 + 发现 + 选举，`Ping` / `Start` / `Close` 取代 Mod 里的 `Raw().Status`）、
  `nats/driver.Assemble`（连接 + JetStream + RPC，`Close` 停 RPC 并限时 drain）、`dataengine/engine.Assemble`（Mongo 存储与远端投影绑定；`Start` 内含 WAL → projector → outbox → runtime 的构造与链式回滚）、
  `saga.Assemble`（存储 / 传输 / 引擎 + 定义注册；`Start` / `Stop` 内含两个 durable 消费者与引擎循环的 drain-then-stop）、`remoteentity.Assemble`（锁工厂 / Manager / 后端 / 归属存储；`Start(ctx, bus)` 内含 Validate → BindSync → Seal → EnsureRemoteStorage → RecoverOutbox → StartFinalizer 与回滚）。
  全部为新增导出，既有 API 不变。`scripts/perf/dataengine.sh` 从 kit 搬来并改到 core 包路径。
- M-01：新增 Core 依赖边界测试，扫描根模块全部 Go import（含测试和非当前 build tag 文件），拒绝 Kit/Skill/Service/Codegen 反向依赖与其他框架模块身份；嵌套模块作为独立消费者验收。

### Changed

- **category 离开 EntityID,注册表成为唯一权威**(M-02,重构;前置 M-01)。`ResolveEntityID` 与 `GetEntityGroup` 改为"从 ID 取 kind、再查注册表"拿 category,只有本进程不认识的 kind 才回落去读 ID 的低两位;注册表不再拒绝超出该字段宽度的 category。动因是目标形态要"category 的值就是锁序"、需要五档,而那两位加上 `EntityCategoryNone` 只剩三个可用值。
  **无数据迁移**:`makeEntityID` 仍然写 `category & EntityCategoryMask`,那两位降为无人读取的历史填充,只为让改动前后铸出的 ID 位级一致。`NormalizeFullID` 删掉一处自证的 category 对账(`meta.Category` 现在就来自注册表,只可能相等),`GetEntityCategoryFromID` 标记 Deprecated。没有删除任何导出符号,v1 消费方完全兼容。`category_taxonomy_promises_test.go` 修前红。实施记录见 `docs/bugfix/M-02-category-leaves-the-id.md`。
- **entity kind 注册表改为按 kind 的无锁定长表**(M-01,重构)。`factoryByKind` / `kindCategoryByKind` / `kindPolicyByKind` 三张 map 合成一条发布后不可变的 `entityKindEntry`,存在 `[256]atomic.Pointer` 里;`EntityKind` 是 uint8,所以读取是一次原子载入,不再取锁。动因是锁序热路径 `GetEntityGroup` 会在**已持有实体互斥**时查这张表(排序比较器每次比较两次、`maxLockedGroup` 每个已持有锁一次、广播分桶每个 id 一次),旧实现在那里取读写锁,既有每次查询的开销,也形成"先持实体互斥再取注册表锁"的获取边,让注册期的写锁能挡住锁序判断。
  写入语义逐条保留,含 category 冲突报错、policy 从 none 升级、反向部分声明被忽略、重复 builder panic;`GetEntityKindRemotePolicy` 里那条永远不可能触发的 builder 回落随结构消失;`factoryMu` 更名 `registryMu` 并降为只串行化写入的 `Mutex`。公开 API 的答案不变。`kind_registry_promises_test.go` 的无锁承诺修前红。实施记录与后续三步方案见 `docs/bugfix/M-01-entity-kind-registry.md`。
- **nest cast 的远程实体门禁改名为 `refuseUndeclaredRemoteTargets` 并删掉从未走通的 release 通道**。原 `prepareCastRemoteEntities` 声明返回 `entity.RemoteEntityRelease`，但对任何未声明的远程托管目标都只会报错、从不产生 release；`CastMulti` 里的 `prepared` / defer release / `addRemoteRelease`，`Msg.RemoteReleases` 字段及其 Clone、requeue 清零、dispatch 收尾的 `releaseRemoteEntities`，都是为这个不可能出现的值服务的死链，一并删除。门禁语义不变：远程托管实体必须在 dispatch 前以 RemoteAccess 声明并被预锁，cast 只复用已持有的锁，未声明即 `ErrRemoteWriteCapabilityDisabled`；函数注释写明了三种出口与为什么不在 handler 中途拿分布式锁。新增 `TestCastReusesARemoteManagedEntityDeclaredBeforeDispatch` 钉住"已声明即复用"这条唯一通路。
- **entity guard 的两处锁序校验共用一个实现**：`CheckContainAllLock` / `CheckContainAllIDs` 只差输入形态（实体 / ID），各自重复着"算最大已锁分组 + 逐个判分组"的逻辑；抽成 `maxLockedGroup` 与 `mayLock`，两个公开方法只剩输入遍历。行为不变，entity / nest 测试绿。
- **`security.RateLimiter` 的令牌桶改用 `golang.org/x/time/rate`**。公开 API 不变（`RateLimitConfig` / `Allow` / `AllowN` / `Stats` / `GC`），
  变的是桶的算术：补充从"每个 Interval 一次性加 Refill 个"变为连续补充（Refill/Interval 匀速，突发上限 Capacity），与 x/time/rate 一致；
  `n > Capacity` 的请求仍然直接拒绝且不消耗。保留的是 x/time/rate 没有的部分：按 key 分桶、MaxKeys 上限、空闲驱逐与 Stats。
  新增依赖 `golang.org/x/time`（kit 已间接依赖同版本）。测试新增连续补充与超额请求两条（在旧实现上确认变红）。

### Fixed

- **saga：步骤拒绝 / 重试用尽后的补偿在 Mongo 存储上落不下去**（U-0225，C2；game-demo 实跑发现，无 RR，T-119）。`applyCompletion` / `retryOrCompensate` 先给记录版本 +1，再交给 `beginCompensation`，后者又 +1；`MongoStore.Apply` 只接受 expected+1，于是每一个不可重试的步骤失败、每一次重试用尽都被拒为 `saga: invalid record`，saga 卡在 waiting、步骤按超时反复重发同一个拒绝。内存 store 只比对当前版本，单测一直绿。现在"加一次版本"与"填状态"拆开（`compensationState` / `retryState`），已加版的调用方直接填状态。显式 `Compensate` 与 deadline 路径本来就只加一次，不受影响。测试 `saga/compensation_version_promises_test.go`（Mongo 存储版引擎 + 两条纯函数版本步长）。记录 `docs/bugfix/U-0225-saga-compensation-version.md`。
- **manager：Start 成功后的交接在状态锁下判定，Stop 与最后一个 Start 交错不再漏清理**（U-0219，C2；RR-20260916-06，T-113）。旧引擎只在下一轮循环顶部检查关停，Stop 取走空的 started 后 Start 把刚成功的管理器追加并返回 nil。现在 stopping 已置时 Start 路径自己 `stopOne` 并返回 `start aborted by shutdown`（回滚失败一起 Join）。测试 `stop_during_last_start_promises_test.go`。记录 `docs/bugfix/RR-20260916-06.md`。
- **manager：Start 取快照即关闭 Register**（U-0220，C2；RR-20260916-07，T-114）。旧判据 `started != nil` 在首个管理器慢 Start 期间为假，晚到者被接纳却永不启动 / 停止；新增 `starting` 状态，Register 按它返回 `ErrRegisterAfterStart`。测试 `register_during_start_promises_test.go`。记录 `docs/bugfix/RR-20260916-07.md`。
- **service/match：`Queue.Key` 单射**（U-0221，C2；RR-20260917-01，T-115）。Mode / Partition 里的 `%`、`:` 转义（先 `%`），不含它们的键逐字节不变、零迁移；Candidates 跳过、Commit 拒绝 `ticket.Queue != queue` 的票。曾含 `%` 的 Mode / Partition 键会变。测试 `queue_key_collision_promises_test.go`。记录 `docs/bugfix/RR-20260917-01.md`。
- **service/match：ScoreWindow 距离与窗口无溢出**（U-0222，C2；RR-20260917-02，T-116）。`scoreDistance` 用无符号差，窗口 uint64 饱和乘加后 cap；**行为变化**：`InitialWindow` / `WidenPerSecond` / `MaxWindow` 为负返回 `ErrQueueInvalid`。测试 `score_window_overflow_promises_test.go`。记录 `docs/bugfix/RR-20260917-02.md`。
- **service/match：内存 Store 在边界深复制**（U-0223，C2；RR-20260917-03，T-117）。Enqueue 的输入 Subject 与 Ticket / Candidates / Commit / Match 的返回值不再与存储共享 Payload / Members / TicketIDs。测试 `result_ownership_promises_test.go`。记录 `docs/bugfix/RR-20260917-03.md`。
- **service/{mail,session,match} 的 transport 生成文件头改为稳定的 `-dir . -emit transport`**（审查 09-16 第五轮观察项）：M-11 首次生成时写入了实施机器的绝对路径，按包内 directive `-check` 会失败；已从各包目录重生成，正文不变。

- **syncstream Recover 的一致性判据从"位置"换成"修改代数"**(U-0216,C8;RR-20260916-04,T-110)。U-0214 在 provider 前后比较 epoch / 流是否存在 / latest,但 Append 后 DeleteStream、同 epoch 同 latest 的 Import 都能让位置回到原值而内容已变,旧捕获照样以更高序号提交。现在 `History` 维护进程内单调的 `revision`,每个成功改变流集合 / 链 / ACK / epoch / 序号地板的写锁路径推进它,`Recover` 前后只比这个代数;不持久化、不从快照带入。全局代数会因无关流的并发修改保守返回 `ErrRecoverStale`,代价是一次重试。`recover_replacement_promises_test.go`;记录 `docs/bugfix/RR-20260916-04.md`。
- **syncstream WAL 半尾截断在 Windows 上被拒(U-0211 复核补修,RR-20260915-07)**。补修原来在 `O_APPEND` 句柄上 `Truncate`,Windows 的 `FILE_APPEND_DATA` 句柄不能 `SetEndOfFile`,CI `windows-compatibility` 红。截断改为打开追加句柄之前按路径 `os.Truncate`,文件不存在时只重置标记;追加前仍先 fsync。Linux / macOS 行为不变。

- **JetStream 同步总线:同 topic 本地扇出,持久消费者身份含 Prefix**(U-0209、U-0210,C8;RR-20260916-03/02;T-103、T-104)。同一总线对同一 topic 的多次 Subscribe 曾各自用同名持久消费者 Consume,服务端按工作队列分摊、分片流无法重组;现在一个 topic 一个底层订阅 + 本地 handler 注册表(各自消息副本、panic 隔离、最后一位退订才停底层)。`durableSyncName` 对非默认 Prefix 把完整 subject 散列进身份,默认 Prefix 的名字逐字不变(已部署消费者游标不受影响);不同 Prefix 共用 Stream 的 Subjects 所有权仍未解决,部署上请各用一个 Stream。测试 `jetstream_fanout_promises_test.go`、`jetstream_durable_identity_promises_test.go`;记录 `docs/bugfix/RR-20260916-03.md`、`RR-20260916-02.md`。
- **syncstream History / journal 五处一致性修复**(U-0211～U-0215;C5 / C5 / C8 / C8 / C8;RR-20260915-06～09、RR-20260916-01;T-105～T-109)。
  WAL 恢复时忽略的半条尾部在首次续写前截断并 fsync;journal 的 Write / Sync / 发布出错即 fail-stop(新 `ErrHistoryJournalFailed`,重开 journal 恢复),副作用之前的失败仍可重试;绑定 journal 的 `Import` / `Restore` 先经 `Checkpoint` 发布再切换内存;`Recover` 在调用 provider 前观察、提交前核对,过期捕获返回新 `ErrRecoverStale`。
  **行为变化**:epoch 内新建(含清理后重建)的流从本 epoch 已分配的最大序号 +1 开始(`HistorySnapshot` 新增 `SequenceFloor`),不再固定为 1——同一身份清理后重建不会复用序号,旧 ACK / Resync 不再吞掉新内容;每流内部仍连续。每条流的第一个包是链起点,`BaseSequence` 为 0。**消费方若用"首包序号 == 1"判断链起点,必须改成判断 `BaseSequence == 0`**——core 内的 `skill/skillsync` applier 已随本轮一并修改(`publisher` 的 Sequence→Version 映射允许间隙,不受影响)。测试 `wal_tail_truncate_promises_test.go`、`journal_failstop_promises_test.go`、`import_durability_promises_test.go`、`recover_validation_promises_test.go`、`history_identity_promises_test.go`;记录 `docs/bugfix/RR-20260915-06.md`～`09.md`、`RR-20260916-01.md`。
- **room `SetDownstream` 是一次生命周期交接**(U-0208,C8;RR-20260915-05;T-102)。此前只替换 `envelopeSink.downstream`,而 room 的慢消费者回调在构造时注册在初始 sink 上:替换后新 sink 正常剔除、跑完自己的 `OnSlowConsumer`,room 的订阅和名额却不释放,旧 sink 的回调残留到 `Close`。现在同一实例直接返回;新 sink 先注册回调(失败则保留旧 sink 与旧回调并返回错误),成功后切换 downstream、解除旧注册、接管 unregister 所有权。测试 `downstream_handover_promises_test.go`;记录 `docs/bugfix/RR-20260915-05.md`。
- **room 慢连接剔除通知与批次结果分别交接**(U-0207,C8;RR-20260915-04;T-101)。剔除(删传输基线、标记 dead、`RemoveSession`)是不可撤销的副作用,此前它的通知只在整批成功时派发:剔除后剩余路由再遇临时错误 / 取消,`admitWithSlowConsumerPolicy` 把已累积的通知随错误丢弃,之后的重试跳过 dead 路由再也生成不出来,room 保留失效订阅与名额。现在错误出口带回已累积的通知,`AdmitRoomFrames` 失败批次仍不提交 plans / dirty,但两条出口都在释放 room 锁后派发;沿用 `pendingCallbacks` 的按 (room, session) 合并与 Close 丢弃策略。测试 `eviction_notice_promises_test.go`;记录 `docs/bugfix/RR-20260915-04.md`。
- **entitysync 持久化水位门槛覆盖所有出口,并跟着被捕获的内容走**(U-0206,C8;RR-20260915-03;T-100)。此前只有 `FlushSubject` 查 `LastCommitLSN > durableWatermark`,`Subscribe`(含 profile 切换)与 `Prepare → Distribute` 直接把未落盘的状态送出,而且前置检查与捕获之间还能落进新提交。现在 `entity.SubjectSyncUpdate` 新增 `CommitLSN`,在实体锁内随内容一起捕获(与 nest 锁内盖 LSN 同一把锁);协调器按 update 的 LSN 判门槛:`Subscribe` 推迟时保留原订阅并返回新的 `ErrDurabilityDeferred`,`DistributeBatch` 任一条推迟即整批 abort、状态保持 dirty,`FlushSubject` 契约不变。新计数 `entitysync_durability_gate_deferred_total{entry}`。测试 `durability_gate_promises_test.go`;记录 `docs/bugfix/RR-20260915-03.md`。
- **statesync 同 tick 的视图在第一次投影时就钉住**(U-0205,C8;RR-20260915-02;T-99)。U-0200 在提交时冻结视图,留下"两次准备之间、第一次提交之前"的窗口:不同视图的第二帧可能已被运输交付,Commit 被拒后 ACK 仍绑第一份,下一 tick 若回到第一份视图则 delta 零变化,客户端永远多 / 少一个对象且不会触发 resync。现在 `prepareLatest` 投影后钉住该 tick 的视图,同 tick 的所有准备复用它(兴趣 / 质量档变化顺延到下一 tick,`SetQualityTier` 注释同步);`commitPrepared` 拒绝分叉视图时同时进入全量恢复(forceFull + generation++)作为兜底。测试 `pinned_view_promises_test.go`;记录 `docs/bugfix/RR-20260915-02.md`,并更正 `RR-20260914-10.md` 里的"幂等收敛"说法。
- **statesync `ApplyDelta` 的上限只约束最终集合**(U-0204,C8;RR-20260915-01;T-98)。此前每一步操作后就用 `MaxObjects` / `MaxComponentsPerObject` 检查暂存集合,满容量替换(先 Create 新标识、后 Remove 旧标识)被误拒,成败取决于标识排序;而 `NewSnapshot` 校验的是最终集合、解码侧允许每帧 2× 操作数。现在循环内改为 2× 过程上界(最终合法的帧暂存至多 base + creates ≤ 2×Max),循环后再对最终集合按上限拒绝;对象与组件两层同形。测试 `replacement_capacity_promises_test.go`;记录 `docs/bugfix/RR-20260915-01.md`。
- **statesync:一个 tick 一个视图、ForceFull 不被旧 ACK 取消、单片重组守 MaxFrameBytes、LOD 刷新与发送相位无关**(U-0200～U-0203,C8;RR-20260914-10～13;T-94～T-97)。
  `prepare` 发现该 tick 已对本会话提交过就复用已发送的视图(同 tick 的兴趣变化延到下一 tick),`commitPrepared` 对同 tick 的不同视图按 `ErrPreparedFrameStale` 拒绝——迟到的 ACK 不再绑到被覆盖的基线;`prepare` 的 8 值返回改为 `prepareResult`。
  两个 ACK 入口不再清 `forceFull`,恢复意图只由当前 generation 的全量帧提交释放。`Reassembler` 单片快路径加同一个 `MaxFrameBytes` 比较。`LODProjector.refreshDue` 改为"本次发送与上次已提交发送是否跨过采样点",每区间至多一次、逐 tick 发送时与旧规则逐点等价。
  测试 `baseline_identity_promises_test.go`、`recovery_intent_promises_test.go`、`reassembly_limit_promises_test.go`、`lod_phase_promises_test.go`;记录 `docs/bugfix/RR-20260914-10.md`～`13.md`。
- **lockstep `SubmitInput` 先校验再去重**(U-0199,C8;T-93;用户复审提出,无 RR)。身份环是按客户端给的 `uint32` 帧号寻址的,而寻址排在窗口检查之前:一个必然被 `ErrFrameTooEarly` 拒绝的极大帧号照样给该座位分配了 129 槽的环;更要紧的是 `int(original) % replayWindowSize` 在 `int` 为 32 位的平台(GOARCH=386/arm)上溢出成负下标(`int32(4e9)%129 = -24`),索引即 panic,而 Room 是单 goroutine 驱动的。
  现在折叠与窗口检查前移、身份查找后移(等价:任何被记住的 original 恒满足 `original <= next+window`,`next` 只增而 `window` 构造后固定,所以越窗的 original 不可能有身份记录),新增 `replaySlotIndex` 在 `FrameID` 域取模,对任意 uint32 都落在环内。测试 `submit_validation_promises_test.go`;记录 `docs/bugfix/U-0199-submit-input-validation-order.md`。
- **LockstepBot 区分"已收到"与"已应用",回调失败不再丢批次尾帧**(U-0198,C8;RR-20260914-09;T-92)。Assembler 一次释放整个连续批次、游标立刻前移,而 `apply` 中途失败时既不保留剩余帧也不停用 Bot:重传被去重丢弃,后续新帧照常返回成功,模拟却少了尾帧。
  现在按失败点分开——`Simulate` 失败无法判断模拟推进了多少,Bot 进入 terminal(新 `ErrLockstepBotTerminal`、`Terminal()`),此后所有入口拒绝,由宿主重建;`SubmitInput` / `ReportHash` 失败只保留该帧与它未完成的那一步(连同已产出的 payload / hash),下次调用从那一步续做,不重跑已成功的 `Simulate`、不重新调用生产者。
  保留量由新配置 `MaxPendingApply`(默认 256)收界,超出转 terminal;跨调用保留的帧会复制 payload,不再别名 `HandleFrames` 调用方的缓冲区。新增 `PendingApply()`。测试 `lockstep_apply_promises_test.go`;记录 `docs/bugfix/RR-20260914-09.md`。
- **lockstep 去重身份表准入即有界**(U-0197,C8;RR-20260914-08;T-91)。U-0193 的 `accepted` 对所有过去的原帧号照单全收、只靠 `Advance` 按期限清理,两次 tick 之间灌入大量不同旧帧号会让它线性增长(实测 4096 条),下一次 Advance 还要遍历回收。
  改为每座位一个 `ReplayHorizon + MaxSubmitWindow + 1`(129)槽的固定环,按原帧号取模定位——任一时刻的合法原帧号两两不撞槽;超期限的原帧号既不查也不记(不记同时挡住"用很旧的帧号挤掉有效身份"),`Advance` 不再做清理遍历。超期限重传仍按首次折入,与 U-0193 一致。
  同机基准 `BenchmarkRoomTickTenPlayers` 从 7.0–12.7µs/op 降到 2.6–3.2µs/op(本机快照,不推算生产吞吐)。测试 `replay_window_promises_test.go`;记录 `docs/bugfix/RR-20260914-08.md`。
- **lockstep:输入重传幂等、追帧配置必须收敛、座位号非负且对齐 wire 条数上限**(U-0193～U-0196;C8 / C8 / C8 / C4;RR-20260914-04～07;T-87～T-90)。
  `Sequencer` 记每玩家 `ReplayHorizon`(64 帧)内的原始帧号身份,已入帧输入的迟到重传返回当初折入的帧号、不再入帧(此前折进下一帧,一次性操作执行两次);乱序未来帧与"显式输入覆盖迟到占位"不变。
  `NewRoom` 拒绝 `CatchupBatchFrames=1`(每 tick 产一帧,净补帧速度必须为正,否则永不切回 live)。`NewSequencer` 拒绝负座位(-1 是旁观者哨兵)和多于 `MaxFrameInputs` 的座位(否则生成自己的解码器拒绝的帧)。
  测试 `input_replay_promises_test.go`、`catchup_rate_promises_test.go`、`seat_identity_promises_test.go`;记录 `docs/bugfix/RR-20260914-04.md`～`07.md`。
- **`WAL.Sync` 在关闭进行中不再提前成功**(U-0190;C8;RR-20260914-01;T-84)。U-0185 的屏障把 `closed`(Close 已发起)当成 `doneCh`(writer 已排空):writer 持有未写批次时发起 Close,Sync 返回 nil 而 ticket 未完成。现在关闭进行中的 Sync 照常送屏障、按 ctx 等 writer 排空,排空后返回 WAL 的终止状态;干净关闭后仍是幂等 nil。测试 `sync_closing_promises_test.go`;记录 `docs/bugfix/RR-20260914-01.md`。
- **EnterShared / LeaveShared 的不确定结果与 Transfer 共用一套收尾**(U-0189;C8;RR-20260913-12;T-83)。
  `EnterSharedExpected` / `LeaveSharedExpected` 出错后不再一律恢复旧模式:失效本地 marker,用独立有界 ctx 重查权威;权威未变才恢复,权威已切到目标模式按成功同步 live 与 lease 并返回 nil,权威仍是我们但另一种 lease 则同步到权威所示模式并报错,查不到则经 Fenced 进 `Recovering` 冻结直到下一次权威读成功。
  `settleIndeterminateTransfer` 泛化为 `settleIndeterminateOwnership`。同一修复覆盖 RR-20260913-13(Leave 恢复后普通写重试卡在 `shared -> local_owned` 非法迁移),测试补连续三次准入。测试 `ownership_mode_indeterminate_promises_test.go`;记录 `docs/bugfix/RR-20260913-12.md`。
- **第七轮复核残余补修:删除水位覆盖全部 L1 写入口、L2 按版本删除、L2 冲突不降级、代际播种进程级单调**(归 U-0187 / U-0180 / U-0184;RR-20260913-01/05/02;T-74、T-81 更新)。
  `cache.StoreConfig.Superseded`(键不存在也判、与 Stale/Conflict 同锁)让 publish / loader fill / L2 回填共用删除水位,`ReadThrough.loadOne` 回填被拒时返回 L1 现值或 miss;
  `cache.ReadThroughOptions.FatalRemoteError` 分类出 IgnoreRemoteError 不得吞的错误,entity 配置为版本冲突;
  新增 `entity.RemoteSnapshotVersionedDeleter`,`remoteSnapshotL2Store.DeleteAtVersion` 用共享的精确十进制比较脚本只删不比自己新的;
  interest 代际播种取 `max(now, 本进程已发出+1)`。
  测试:`snapshot_delete_l2_promises_test.go`、`snapshot_l2_delete_promises_test.go`、`interest_generation_seed_promises_test.go`;记录见各 RR 文件末尾的"复核后的补修"。
- **WAL Sync 写屏障、Committer 可取消的停机等待、快照版本化删除与所有权转移的不确定态**(U-0185～U-0188;RR-20260912-01/02、RR-20260913-01/09;T-79～T-82)。
  `WAL.Sync` 先往写队列放一个屏障请求、收到答复再 fsync,返回 nil 即覆盖调用前所有已 Enqueue 的 ticket(此前只 fsync 文件,BatchDelay 窗口内的记录不在其中)。
  `Committer` 的 `flushMu` / `replayMu` 换成一格信号量,`Flush` / `Shutdown` 等待 replay 所有权时随调用方 ctx 取消。
  `RemoteSnapshotCache.DeleteAtVersion` 与 `Publish` 共用分片锁,比缓存新的删除不动、否则留 `TombstoneTTL`(默认 = 缓存 TTL)内的墓碑挡住更旧的快照;复制接收与提交后失效都按版本删。
  `TransferRemoteOwnership` 在 `TransferExpected` 出错后失效本地 marker 并用独立有界 ctx 重查权威:未变才恢复,已转移按成功 fence,查不到则 live 进 `Recovering` 冻结,直到下一次权威读成功才解冻。
  测试:`sync_barrier_promises_test.go`、`shutdown_deadline_promises_test.go`、`snapshot_delete_order_promises_test.go`、`snapshot_delete_version_promises_test.go`、`ownership_transfer_indeterminate_promises_test.go`;
  记录:`docs/bugfix/RR-20260912-02.md`、`RR-20260912-01.md`、`RR-20260913-01.md`、`RR-20260913-09.md`。
- **远程快照一致性、兴趣订阅代际与提交回调的异常控制流**(U-0180～U-0181、U-0183～U-0184;RR-20260913-02/05/06、RR-20260911-06;T-74/75/77/78)。`entity` 冷 L1 发布时先有界地问 L2 一次,同版本不同内容即 `ErrRemoteVersionConflict` 且不落写,L2 读失败仍按故障降级(此前 `IgnoreRemoteError` 把一致性错误当可用性错误吞掉,L1=B/L2=A 而发布方收到成功)。`cache` 新增 `StoreConfig.Conflict` 钩子与 `ErrConflictingWrite`,在 `AtomicLocalStore` 分片锁下与 `Stale` 一并判,L2 回填遇冲突不再覆盖已发布的同版本值。`remoteentity` 的兴趣 renew / release 带只增 `Generation`(计数器从时钟播种,重启复用 SID 不倒退),release 只删不落后的 lease,迟到的旧 release 不再取消新 renewal。`nest` 的 `Commit()` 改为返回 `error`,每个 AfterCommit 回调各自 recover、panic 记为 `ErrAfterCommitFailed` 但后续回调(含 TransactionReleased)继续执行;异步完成按该错误回复并计 `async_total{result="completion_failed"}`,饱和内联回退包进 `goroutine.SafeFunc`,不再让业务 panic 逃出泵 goroutine 带走进程。
  另补 U-0175(RR-20260913-08)的复核残留:`LoadAuthoritative` 的权威原值与 Publish 后的 L1 值各判一次 `Expired`,过期即 miss 且不进缓存;同版本相同内容但更晚的 `ExpiresAt` 允许前移。各条记录见 `docs/bugfix/`;仍未修的四项与原因见 `docs/bugfix/README.md` 末尾。
- **远程快照与所有权协议的六处边界**(U-0174～U-0179;RR-20260913-03/04/07/08/10/11,T-68～T-73)。`entity`:合并加载的等待名额在跟随者取消后归还(与 `cache` 的 U-0155 同一个错误,entity 自建了第二份合并逻辑);信封自己的 `ExpiresAt` 参与读取准入,过期即视为未命中,Monotonic 按契约回权威。`remoteentity`:L2 的同版本冲突比较纳入 schema 与 codec(checksum 只覆盖 payload 字节,换个 schema 就能改掉同一份字节的解释方式);L2 的 marker / route / version 改为精确十进制比较并逐字存储(Lua 数值是 float64,超过 2^53 相邻 uint64 会塌成同一个值,旧版本被接受、版本回退);marker lease 的 epoch 由脚本按十进制逐位加一并在写前校验可表示范围(原来拼接 Lua 数值,10^14 被 `%.14g` 渲染成 `1e+14` 并已落盘,此后不可解析);接收侧交叉校验 payload 身份与信封(只改 payload 里的 Scope 就能写进另一个 scope 的缓存)。
  两处红测试是先把测试替身改**忠实**才出现的:`snapshotRedisFake` 原来用 `ParseUint` 精确比较、比 Lua 脚本更"正确",`markerEvalStub` 原来用 Go 的精确格式化 —— 一个比被测实现更正确的替身会把缺陷藏起来。各条的方案取舍与边界见 `docs/bugfix/RR-20260913-*.md`;同一批登记里还有六项未修,原因列在 `docs/bugfix/README.md` 末尾。
- **finalizer 停止后晚到的 Close 不再被接受**(U-0173,C8;RR-20260911-03,T-67)。`deferRemoteClose` 靠 select 分支退出,而"队列还写得进去"和"ctx 已关闭"同时就绪时 Go 随机选,于是停止完成之后它仍可能交接成功并返回 nil;`batch.Close` 据此不再自清,entries、writeGate、ownership 读锁与 finalize slot 全留下,`finalizeOnce` 又不让重启来收拾。现在接入重试路径已有的同一道准入屏障:`retryMu` 下判 `stopping`,未停止才 `retryWG.Add(1)` 再发送,而最终 drain 在 `retryWG.Wait()` 之后 —— 被接纳的一定被排空,被拒绝的由调用方同步清理,每份 entries 和 slot 恰好一个清理者。`finalizer_stop_handoff_promises_test.go` 修前红(64 次里 33 次被接受)。修复记录见 `docs/bugfix/RR-20260911-03.md`。
- **Nest 停机会回答已接受的延迟同步请求**(U-0172,C5;RR-20260911-04,T-66)。带 delay 的 Request 进了延迟队列还没到期时 Shutdown,`OnDestroyWithContext` 取走队列后直接 `recycleMsg`,不向 `RetChan` 发任何东西:Shutdown 返回成功,调用方却在等自己的超时,停机被报成取消。入场被拒的路径一直答 `ErrNestStopped`,现在回收前给出同一个答案。队列是在 `m.mu` 下整体取走的,与延迟泵的弹出互斥,所以最多回复一次;通道容量是 1,发送不会阻塞。`delayed_shutdown_promises_test.go` 修前红。修复记录见 `docs/bugfix/RR-20260911-04.md`。
- **完成事务的等待者不再因缓存淘汰而崩溃**(U-0168,C8;RR-20260910-03,T-62)。等待者唤醒后重新查 `m.remote.txs[id]` 取终态,而准入的容量淘汰恰好挑"最旧的已关闭"记录 —— 正是刚把它唤醒的那一条;对 nil 指针取字段发生在 `txMu` 临界区,后面的 Unlock 不执行,调用方即使 recover,之后所有事务跟踪都被这把锁挡死。现在新增 `trackedRemoteTransaction` 返回 tracker,等待者全程用已持有的指针读:Go 的对象生命周期由引用决定,淘汰只是移出索引,于是淘汰重新只影响后续的历史查询。`transaction_wait_eviction_promises_test.go` 用"select 阻塞前会求值所有 channel 操作数"这一性质把等待者钉在"已取得 done、未读终态"的时刻,修前红。修复记录见 `docs/bugfix/RR-20260910-03.md`。
- **技能快照保存完成顺序,恢复不再按 ID 重排**(U-0169,C8;RR-20260910-04,T-63,P3)。`completedCastOrder` 是按完成顺序的队列、淘汰从队头走,而快照把 casts 按 ID 序列化、恢复又按这个顺序重建队列,于是"最旧的完成"被换成"最小的 ID",恢复前后同一批后续输入淘汰掉的是不同的 cast。现在 payload 增 `CompletedCastOrder` 并拷贝一份(不引用运行时切片),恢复抽成纯函数 `restoreCompletedCastOrder`:记录的顺序优先且过滤到确实恢复成终态的 cast,记录漏掉的按 ID 追加 —— 后者同时是旧快照的兼容路径,退化为它一直以来的行为。`completed_order_checkpoint_promises_test.go` 三组,回退验证已做。修复记录见 `docs/bugfix/RR-20260910-04.md`。
- **room 的默认扫描周期不再被极短 IdleTTL 推成零**(U-0163,C2;RR-20260910-01,T-57)。`SweepInterval` 留零时按 `min(IdleTTL/2, 30s)` 推导,而 `IdleTTL` 是整数纳秒:任何小于 2ns 的有效正值除以 2 都得 0,构造器却接受了这个 TTL,`Start` 里的 `time.NewTicker(0)` 随后在后台 goroutine panic —— 一个构造成功、启动也成功、然后把进程带走的配置。现在派生值取下限 `time.Nanosecond`;TTL 本身合法,只是"一半"在这个量级上无法表示,所以是给派生结果收界而不是拒绝输入,显式给的正 `SweepInterval` 一字不改。`sweep_interval_promises_test.go` 修前红。修复记录见 `docs/bugfix/RR-20260910-01.md`。
- **dataengine Assembly 停机没完成不再忘掉 Runtime**（U-0159，C8；RR-20260909-03，T-54）。`Shutdown` 的 context 先到期、outbox worker 还在退出时，此前无论结果都把 runtime 置 nil，重试看到 nil 直接答成功。现在只有 `Runtime.Shutdown` 返回 nil 才释放引用；`Runtime.Shutdown` 记住已停下的组件（projector / outbox 各一位），重试只等还没停的，projector 的 flush 只尝试一次（关掉之后没有可 flush 的，记录留在 WAL 下次启动重放）。`assembly_shutdown_promises_test.go` 修前红。修复记录见 `docs/bugfix/RR-20260909-03.md`。
- **接入文档版本快照与三仓措辞收尾**（U-0161；RR-20260909-01 残留）。Quickstart / README 的当前组合改为 core v1.15.2 / kit v1.14.3 / codegen v1.15.4，DEVELOPMENT_WORKSPACE 的"五个仓库 / 四仓"改为三仓，STATIC_REGISTRATION 的 once 守卫命名跟随 codegen v1.15.5 的生成形状。
- **cache 读穿透的等待名额在跟随者取消后归还**（U-0155，C2；RR-20260908-02，T-51）。`MaxWaitersPerKey` 此前计的是本次 load 期间累计进过门的次数：跟随者因取消 / 超时离开时 `waiters` 不减，慢后端叠加短超时重试会在首个 load 结束前一直以 `ErrLoadWaitersExceeded` 拒绝健康请求。现在取消路径在同一把锁下减回，且只对仍是当前 load 的 call 减（新一轮 load 不被误扣）。`read_through_waiters_promises_test.go` 修前红，真满额仍拒绝。修复记录见 `docs/bugfix/RR-20260908-02.md`。
- **接入文档与三仓发布组合一致**（U-0157；RR-20260909-01）。Quickstart 从固定 codegen v1.7.0 改为引用发布清单（当前 v1.15.3），`project new` 示例补上必填的 `-module`；`docs/README.md` 版本基线与 `DEVELOPMENT_WORKSPACE.md` 发布顺序改为三仓。
- **dataengine 流水线提交落盘后立刻唤醒投影，不再等 IdlePoll**（U-0146，C8；T-49）。`Projector.Commit`（严格）在同步落盘后 `signal()`，而 `Enqueue`（流水线）拿到票就返回、票完成时无人唤醒；事务释放触发的那次 ReplayPass 通常早于 fsync、什么也没看到，于是一批流水线提交的尾巴要等到 `IdlePoll`（默认 1 秒）才落 Mongo。
  现在 `Enqueue` 在票完成时 `signal()`。`pipelined_projection_promises_test.go` 两条：落盘后 500ms 内必须投影（BatchDelay 200ms 保证释放早于落盘，修前红）；两条路径对超大记录同样拒绝且不留下准入 / 不计提交。
- **saga / bus 的身份摘要不再丢弃 `json.Marshal` 错误**（U-0107，C5，B-14；T-44）。`commandDigest` / `completionDigest` / `DeadLetterEntry.requeueMsgID`
  改为返回错误：无法序列化的命令 / 回执 / 死信条目此前全部退化成 sha256(nil) 这一个摘要，同一个 ID 带不同载荷再来时被当成重投递、返回别人的完成结果。
  这不是理论风险——`Command` 含 `time.Time`，年份超出 [0,9999] 时 Marshal 报错而 `Validate` 只要求非零，红测试对着 mongotest 替身不需要放宽任何生产入参。
  现在 `MongoCommandInbox.Handle / Replay`、`DataEngineStepInbox.Bind / Reserve / Replay` 以 `ErrInvalidRecord` 拒绝，`MongoStore.Apply / CompletionRecorded` 在开事务前拒绝，
  `Bus.RequeueDeadLetters` 不发布该条目。`digest_promises_test.go` 三条（两条在修复前变红）、bus 一条护栏。不改 `Validate`。
- **nest 组迁移承诺测试去抖**（U-0047 的测试）：CI 的 `-race` 下工作线程会在第二个请求发出前完成第一个 join，"pending 时拒绝第二个请求"偶发失败。
  测试现在先持有实体锁再发第一个请求，让 pending 成为确定状态；不改运行时代码。
- **`scripts/gapmap.sh` 收尾不再 `git clean`**：采样后只还原被改动的**已跟踪**文件；未跟踪文件（比如正在写的测试）原样保留并提示。
  之前的版本把采样期间新建的一个测试文件删掉了（codegen U-0087 首版）。

### Changed（测试质量）

- **etcd / mongo 驱动的真机守卫测试**（U-0153，C2，`-tags integration`）。etcd/driver 自起单节点 etcd（PATH 上无 etcd 时明确 skip）：Get 不存在的键是 `ErrKeyNotFound`；mongo/driver 对集成环境的副本集验证部署校验放行、同名索引定义冲突在无迁移策略时原样上抛、有策略时丢弃重建，并自起单机 mongod 验证 production 模式拒绝单机。
  单机 mongod 8.0 也报告 `logicalSessionTimeoutMinutes`，所以 `client.go:93` 对受支持的服务端不可达，测试只记录探测结果。随 roost-kit `scripts/integration/dataengine-env.sh test` 的 core 段运行。
- **nil / 参数守卫收尾第三批：ownerroute、hotcode、migration、versionstore、mirror、spatial、robot/scenario、log、configdata、httpclient、nats、webroute**（U-0149，C2）。十二个包各一条 `*_promises_test.go`，共 107 条守卫回退 103 红；
  `hotcode/plugin.go:46` 需要真的 .so 插件（不可测）、`versionstore/redis_store.go:234` 只在读与 CAS 之间被改写时可达（竞态防御）、spatial 212 / 223 互为双份。configdata 的 json 名打平检查有两条镜像分支，要让带 cfg 标签的嵌入字段分别先到 / 后到各一例。
  actionflow 余三条沿用 U-0125 结论（冗余 / 不可达），`redis/driver/client.go:339`（单条 EvalBatchDurable 返回非 1 个结果）为防御性守卫，均保留。
- **nil / 参数守卫收尾第二批：robot/loadtest、ai、dataengine、mongo/driver、entity、saga、skill/skillsync**（U-0148，C2）。七个包各一条 `*_promises_test.go`，共 62 条守卫回退 55 红；
  3 处留真机（mongo/driver 的副本集 / 逻辑会话 / 索引冲突需要真实 hello 与索引响应），1 处防御（saga 同事务内回执消失），3 处与下游同哨兵记冗余（ai 谓词深度与 parseNode 同文本、dataengine 围栏回执与 `LeaseFence.Validate` 同哨兵、entity `NormalizeID` 的 none 检查与 `ResolveEntityKindCategory` 同文本）。saga 的异版本信封守卫要装一条合法命令才能钉住（零命令会被 `Validate` 以同哨兵接住）。
- **nil / 参数守卫收尾第一批：failurelog、robot、syncbus、servicerpc、lifecycle、admin、etcd、worker、goroutine**（U-0147，C2）。九个小包各一条 `*_promises_test.go`，共 40 条守卫回退 37 红；
  `servicerpc/client.go:189` 由两个选择器自身的空表守卫接住、`etcd/local_mirror.go:151` 与其后的类型断言同哨兵（均记冗余），`worker/pool.go:140` 在 workerNum == len(workers) 下不可达。亲和选择器的空表守卫要用带 Key 的选择器才能钉住（零值回落到轮询选择器的同一条守卫；失效后是取模除零）。
- **statesync 帧编解码的计数 / 大小上限守卫钉住**（U-0139，C2）。nightly gap map core `statesync` 20 条 7 条无覆盖。
  编码侧：65536 个对象拒绝而不是 uint16 回绕成"空帧"、帧大小上限在组件级也生效、`MaxObjects*2` 在编码侧拒绝；解码侧：头部声称的对象数 / 组件数 / 载荷长度在分配与读取之前按上限拒绝，答案是"超限"而不是"截断"。
  `codec_limits_promises_test.go` 两条；回退 7 处 6 红，`codec.go:44`（单对象 65536 个组件）因组件 TypeID 非零且唯一最多 65535 个、校验器先以重复拒绝，从编码路径到不了，记不可达保留。
- **cache 分层读 / 读穿透的失败与未命中传播、Redis 存储键校验、ref-hmap 旧版本拒绝的守卫钉住**（U-0138，C2）。nightly gap map core `cache` 20 条 8 条无覆盖。
  分层读把远端错误原样上抛、远端未命中不回填零值；读穿透在 L1 出错时不去 load，loader 未命中 / 出错时不写 L2 / L1，`Set` 在 L2 失败且未设 `IgnoreRemoteError` 时报错且不写 L1（宽松模式写入）；
  Redis hash / raw 存储无 key 函数拒绝写、hash 键或字段为空报 `ErrInvalidKey`（均不触达 Redis）；ref-hmap 的 Stale 判定拒绝旧版本且不改写已存值。
  `guards_promises_test.go` 四条；回退 8 处全红，采样 20 条无一无覆盖。
- **lockstep 房间 / 序列器配置、旁观者会话互斥与关闭后拒绝的守卫钉住**（U-0137，C2）。nightly gap map core `lockstep` 20 条 8 条无覆盖。
  无数据报发送器不能建房，序列器拒绝空座位表与重复座位；座位占用的会话不能再挂为旁观者（旁观者重复挂接幂等）、未挂接的旁观者不能追帧；关闭后拒绝挂接旁观者与哈希上报。
  `guards_promises_test.go` 三条；回退 8 处 7 红，`startCatchup` 的 closed 检查在 `Close` 清空全部表后从两个调用方都到不了（先撞 `ErrPlayerDetached`），记不可达保留。
- **app 反向停机 / 生命周期事件 / Mod 排序 / 能力批量注册的守卫钉住**（U-0136，C2）。nightly gap map core `app` 12 条 9 条无覆盖。
  停机上下文已结束时立刻带 ctx 错误返回、不再进入任何 Mod 的 Stop；`emitLifecycle` 对 nil app / 无 registry / lifecycle 能力缺失或类型不对报错；`sortMods` 拒绝 nil 条目、空名、重名；`ValidateServiceConfig(nil)` 拒绝；`RegisterBatch` 对空名与批内重名整批拒绝且不发布任何一项。
  `guards_promises_test.go` 四条；回退 9 处全红（停机那条因 Stop 跑在 goroutine 里，用"返回后 50ms 内未进入"钉住）。
- **nats/driver 请求上下文翻译、RPC 重试判定与 JetStream 客户端入口的守卫钉住**（U-0135，C2）。nightly gap map core `nats/driver` 18 条 9 条无覆盖。
  已到期 / 已取消的上下文分别翻译成 `ErrTimeout` / `ErrCancelled`；`QueueSubscribe` 缺队列名在触达连接前拒绝；`Call` 对不可重试错误立刻返回、不做退避（可重试的超时确实进入下一轮）；JetStream 客户端对 nil 客户端 / 未初始化 / nil 处理器各报其错。
  `guards_promises_test.go` 三条；回退 9 处全红，包内 18 条守卫无一无覆盖。
- **skill 执行器流程控制与内存宿主读取 / 伤害目录的守卫钉住**（U-0134，C2）。nightly gap map core `skill` 20 条 9 条无覆盖。
  分支条件求出非布尔值报 `ErrRuntimeTypeMismatch`；重复体出错或提前 finish 终止循环并原样交回（同步循环与调度回来的单次迭代各一份，后者不再排下一轮）；查询指向表外选择器、迭代任务局部槽 / 迭代数越界报 `ErrProgramInvariant`；
  内存宿主资源 / 位置 / 属性读取对未知实体报 `ErrEntityNotFound`，伤害命令在目录声明了别的公式策略时报 `ErrCombatPolicyUnsupported`、伤害类型未声明时报 `ErrCombatHandleInvalid` 且血量不变。
  `executor_flow_promises_test.go` 三条；回退 9 处全红。
- **skillcompose `BuildContract` 九处前置检查复核为冗余**（U-0133，C2 复核）。nightly gap map core `skill/skillcompose` 20 条 9 条无覆盖，全部是 `BuildContract` 里对空权威 / 空策略 / 空来源 / 重复来源 / 空特性 / 预算溢出 / 生命期溢出的早退；
  U-0063 已对每条输入有测试，守卫失效后末尾 `ValidateContract` 的同一规则仍以 `ErrContractInvalid` 拒绝——是双份而非缺口。保留早退（避免对无效输入算规范摘要），不另加测试。
- **bus 死信重投前置条件与管理命令 / nil 总线入口的守卫钉住**（U-0132，C2）。nightly gap map core `bus` 20 条 10 条无覆盖。
  无 NATS 客户端时 `RequeueDeadLetters` 报"客户端为空"且不动死信；存储只会整桶清除时，带 Limit 的部分重投在发布选中项后、清桶前停下并报"不支持部分删除"（未选中的死信保住），整桶重投照常；
  `RegisterAdminCommands` 缺注册表 / 缺总线各报其错且不留半注册；nil 总线的 `Handle` / `HandleRpc` / `EnableJetStreamRPC`（传真 JetStream 替身）报错不 panic。
  `dead_letter_admission_promises_test.go` 两条；回退 10 处 7 红，3 处冗余保留：`HandleRpc` 入口与订阅处各一份 stopping 检查互掩，`EnableJetStreamRPC` 的 nil js 检查与 `ensureJetStreamRPCStreams` 同哨兵。
- **nettransport 会话状态准入与控制面的守卫钉住**（U-0131，C2）。nightly gap map core `nettransport` 20 条 10 条无覆盖。
  `AdmitBatch` 对未注册、排空中（RemoveSession 后下游仍在发）、已失败（可靠通道出错）的会话分别报 `ErrSessionNotRegistered` / `AdmissionError{ErrSessionNotRegistered}` / `ErrSessionFailed`（带下游原因）且不入队；nil 传输报 `ErrTransportClosed`；
  控制面：无目标不能构造，nil 面 / 零会话拒绝，业务载荷在 UDP 处理器里是 `ErrInvalidControl`、在 `TryHandle` 里是 (false, nil)，`ServeUDP` 缺任一方拒绝。
  `session_state_promises_test.go` 两条；回退 10 处 9 红，`inspectDatagramBatch` 的批量上限被 `validateAndCopyDatagramBatch` 同一条件先挡住，记冗余保留；无调用方的 `validateDatagramBatch` 删除。
- **combatcomponent 宿主适配器 / 状态桥 / 持久化 DAO 的守卫钉住**（U-0130，C2）。nightly gap map core `skill/combatcomponent` 20 条 11 条无覆盖。
  事务外自开的分离事务开不起来（无 Committer）时 Apply / PayCosts / StatusBridge.Apply 交回错误而不是对 nil 结果做类型断言，且状态与修订号不变；读请求 / 费用支付对无战斗组件的实体与无属性映射的资源报具体错误且不动底值；
  `RestorePersisted` 拒绝落盘 id 与 DAO id 不符的文档、`Migrate` 只认 1 → 2（legacy JSON 可装入）、已有版本的 DAO 对掩码无字段的补丁拒绝而非生成空 `$set`；修改目录里查不到策略的 buff 实例报错。
  `guards_promises_test.go` 四条；回退 11 处全红。
- **etcd/driver 选举与本地镜像的入口守卫钉住**（U-0129，C2）。nightly gap map core `etcd/driver` 20 条 12 条无覆盖。
  未参选 / 会话已丢时 `Resign` 报 `ErrNotLeader`，无选举对象或后端无 leader 键时 `Leader` 报 `ErrElectionNoLeader`（有键时返回其值，主动 Resign 放弃领导权）；
  `NewLocalMirror` 拒绝 nil 客户端与不支持带修订号前缀快照的客户端；负 lease id、负期望修订号、nil 发布上下文在触达 etcd 前拒绝且不留下 Put / Txn；事务 nil 响应报错而非当失败；watch 关闭以 "watch closed" 记入 LastError。
  `guards_promises_test.go` 四条；回退 12 处 11 红，`client.go:46`（Get 无键 → ErrKeyNotFound）包着 `*clientv3.Client` 无法替身，留给真机集成。
- **remoteentity `Assemble` 依赖校验与写批次准入的守卫钉住**（U-0128，C2）。nightly gap map core `remoteentity` 20 条 12 条无覆盖。
  `Assemble` 五种缺失依赖（无 Redis、sid 为零、按 Loader 建后端却无 Mongo、既无 Loader 也无 Backend、Backend 不支持调用方持有的原子事务）各报明确错误，`Start` 拒绝未装配 / 无总线；
  `PrepareRemoteWriteBatch` 对 nil / 无配置管理器、未设后端（且不留下包装器）报 `ErrRemoteWriteCapabilityDisabled`，finalize 槽位耗尽报 `ErrRemoteOverloaded` 且批次 Close 后归还；nil 包装器 / nil 批次的 beginWrite / Commit 不 panic。
  `assemble_admission_promises_test.go` 两条；回退 12 处全红。守卫失效时准入会卡在写门 / nil 通道上，测试全部用带期限的 ctx，避免采样器每条等满 10 分钟。
- **syncstream `Import` 自洽校验簇与其余入口守卫钉住**（U-0127，C2）。U-0126 全包采样余下 22 条无覆盖。
  `Import` 十六种不自洽快照（版本、无 epoch、超 MaxStreams、无 topic、重复流、acked 越过 latest、有 latest 无包未全确认、包身份 / epoch / schema 不符、载荷超限、首个 delta 基线错、schema 跃迁无 full、full 带基线、latest 与包不符、无 schema）各报对应哨兵且被拒后 History 不变；
  `Save` / `Restore` 无存储、`Append` 无 topic 不建流、异 epoch 确认不落账、需要全量而无提供者、`BufferedPublisher` nil / 关闭后不再转发、适配器拒绝拖尾 JSON。
  `import_guards_promises_test.go` 四条；回退 22 处全红，包内 56 条守卫无一无覆盖。
- **syncstream WAL 回放与入口依赖的守卫钉住**（U-0126，C2）。nightly gap map core `syncstream` 20 条 12 条无覆盖。
  检查点之后的 WAL 行必须与检查点相接：异代格式、另一 epoch、追加跳号 / 重号、确认未知流 / 越过 latest、未知种类七种都以 `ErrInvalidSnapshot` 拒绝整次 `Load`，相接的续写被回放；
  `NewFileHistoryJournal` 空目录、nil 日志的 Record / Load / Checkpoint、`NewHistoryWithJournal(nil)`、无日志或 nil History 的 `Checkpoint`、nil 总线的 Publisher / Subscribe、nil handler 各报对应哨兵，被拒的 Subscribe 不装 handler。
  `wal_replay_promises_test.go` 两条；回退 12 处守卫全红。全包采样另见 22 条无覆盖（`Import` 快照自洽校验一簇 12 条），转 U-0127。
- **actionflow 任务计划归一化与运行器钩子重入的守卫钉住**（U-0125，C2）。classscan 后本地采样 `actionflow` 25 条 9 条无覆盖。
  `NormalizePlan` 拒绝无步骤、起点越界、动作为 none、后继越界，`PlanFrom` 拒绝 nil 指针与非计划参数；`startStep` 越界索引；
  `OnChanged` 钩子在启动途中结束任务时 `StartMission` 报 `ErrReentrantMutation` 且当前任务为空；构建器交出 nil 动作 → `ErrBuilderNil`。
  `plan_guards_promises_test.go` 四条；回退 9 处守卫 6 红，3 处不红且**保留**：`action_runner` 96 与 `finish` 内的同一重入判定重复、293 与 `registry.BuildAction` 的 nil 检查重复、`mission_runner` 81 在 ending 标志下不可达。
- **删掉 entity 里四处不可达的 kind 掩码守卫**（U-0123，死代码清理）。`EntityKind` 是 uint8、`EntityKindBits` 是 8，`uint64(kind) > EntityKindMask` 永远为假
  （`ResolveEntityKindCategory`、`registerEntityKindDefinitionLocked`、`BuildEntityID`、`makeEntityID`）。`ErrInvalidEntityKind` 保留为导出符号。
  U-0100 记的 actionflow 四处"防御性重复"复核后**保留**：三处是 finish / EndCurMission / 状态钩子之后的重入检查（钩子可达，只是没测到），一处是 start 的 nil 构建器守卫（注册表返回 nil 动作时可达）——它们是 C2 缺口，不是死代码。
- **skillsync Outbox 的 Put 与 PutBatch 准入判决一致性钉住**（U-0117，C8，classscan 观察 O-4）。两条路径各自实现总量 / 每流上限 / 重复判断；
  表驱动：同一批数据包顺序 Put 与一次 PutBatch 要么都接受且待发数量与字节数相同，要么以同一个哨兵拒绝且被拒的批不留半批（含"恰好到上限"与"批内重复"）。
  `outbox_batch_consistency_promises_test.go` 一条；把 PutBatch 的总量或每流边界各挪一位，测试即红。
- **gap map 新增 `classscan.py`**（三仓同一份拷贝）：给账本 C3 / C4 / C5 / C6 / C7 / C8 各一条可重复的启发式扫描，只列候选不下结论。首轮扫掉 117 个"未审"格（service 10 包、skill 5 包、codegen 16 包），
  无真洞，记四条观察（codegen 生成器默认路径与编排层重复字面量、account / platform 各自实现会话校验、render 依赖"渲染前已校验"、skillsync Put / PutBatch 双实现）。记录见账本 §9。
- **mongotest 替身的契约拒绝钉住**（U-0112，C2）。nightly gap map `mongo/mongotest` 20 条采样 13 条无覆盖。
  find-and-modify 未命中要求 after 镜像仍是 `ErrNotFound`、upsert 要求 before 镜像时插入但报 `ErrNotFound`；upsert / 替换 upsert（BulkWrite ReplaceOne）落到已有 `_id` → `ErrDuplicateKey` 且不覆盖；
  替换改 `_id`、nil 文档、无 `_id` 文档 → `ErrUnsupported`；`$and` 假分支不匹配无错、错分支上抛；`$exists` 非布尔、数字与字符串比大小（过滤与排序）、非 `$replaceWith` 的管道阶段都大声失败。
  `guards_promises_test.go` 三条；回退 13 处守卫 12 红，1 处不红：FindOneAndUpdate 未命中不 upsert 的早退与随后 "无 before 镜像" 的拒绝同为 `ErrNotFound`（冗余）。
- **robot/action 注册表、内建动作与 RegisterCall 的守卫钉住**（U-0111，C2）。nightly gap map `robot/action` 20 条采样 15 条无覆盖。
  nil 注册表的 Register / Run、未注册动作点名（含已注册列表）、已带 `robot action ` 前缀的错误不再包一层；`wait_push` 缺 `msg` 参数；`RegisterCall` 缺协议注册表、请求类型不是结构体、
  未连接时 "session not connected"、与别的动作共用 msg id 但声明了别的响应类型时 "unexpected response type"、参数转不成 int / uint（负数）/ float / bool 各自点名字段。
  `guards_promises_test.go` 三条；回退 15 处守卫 13 红，2 处不红：`wait_push` 的 `s == nil` 与 `Session.WaitPush` 的 nil 接收者同为 `ErrClosed`（冗余）；`assignScalar` 的 `!CanSet` 对只挑导出字段的 `callFieldsOf` 不可达。
- **nest Cast 辅助与 DispatchBroadcast 的守卫钉住**（U-0110，C2）。nightly gap map `nest` 20 条采样 13 条无覆盖。
  CastMulti：有派发消息无守卫作用域、有作用域无派发消息（各自隔离，此前一条测试同时缺两者）、消息无 getter、目标 id 为 0（门口文案 `index=0 id=0`，不是归一化错误）、
  getter 找不到实体（点名 index）、getter 返回的实体 id 与请求不一致导致锁序反转（`ErrCastDeadlockRisk`，用替换实体的 getter 构造）；CastTwo / CastThree 第二、三位类型不匹配各报 `ErrCastTypeMismatch`；
  `DispatchBroadcast` 空 id 列表 → `ErrInvalidMessage`。`cast_promises_test.go` 三条；回退 13 处守卫 9 红，4 处不红：CastTargetOne / CastTwo / CastThree 的 `len(es) != N || es[i] == nil` 三处被 CastMulti 的
  数量与 nil 检查前置（冗余），`prepareCastRemoteEntities` 的 "requires an active Nest dispatch" 在 CastMulti 已检查消息后不可达。
- **dataengine/engine 装配、删除准入与迁移收敛守卫钉住**（U-0109，C2）。nightly gap map `dataengine/engine` 20 条采样 14 条无覆盖（7 条在 P3b 新增的 `Assemble`）。
  `Assemble` 对缺 access / mongo / jetstream、远端投影只给一半、manager 不能应用远端提交各自点名拒绝，`Start` 拒绝未装配对象；outbox 发布器拒绝无 id / 无 topic / 无客户端的效果且不发到 JetStream；
  删除准入：运行时未配置、事务内无生成准备器或远端目标未声明、事务外无准备器、远端写能力缺失 / 批次为空 / 批次拒绝——全部 Immediate + 错误、不提交任何记录；
  装载迁移三次仍不收敛以 `ErrMigrationConflict` 放弃（用"提交即投影完成但什么都不写"的 SystemCommitter 替身，U-0101 留下的那条）。
  `assembly_promises_test.go` 两条、`entity_delete_promises_test.go` 四条、`entity_repository_migration_promises_test.go` 一条；回退 14 处守卫 13 红，
  1 处不红：`admitLocalEntityDelete` 事务体内 `tx == nil` 在 `RunIsolatedTransaction` 下不可达。
- **nestwal 编解码的版本守卫、条目上限与截断处理钉住**（U-0108，C2）。nightly gap map `nestwal` 20 条采样 14 条无覆盖。
  v1 写法拒绝回执、延迟生效效果、无远端提交的非 put 变更（三条各自独立触达，同一记录 v2 可写）；unset 路径与效果头超过 `maxEntryCount` 报错；
  v1 / v2 记录在每一个截断点解码都必须报错且不 panic（读侧 9 处字段错误分支）。`codec_promises_test.go` 三条；回退 14 处守卫各红。
- **redis 驱动与契约包的守卫钉住**（U-0105 / U-0106，C2，B-19）。gap map `redis/driver` 24 条采样 19 条、`redis` 2 条采样 2 条无覆盖。
  驱动：七个读接口（Get / HGet / LPop / RPop / ZScore / ZRank / ZRevRank）把 go-redis 的 `redis.Nil` 映射为契约 `ErrNil`、传输错误原样透传；
  `EvalDurable` 对形状不对的 WAITAOF 回复报错（用一个照本宣科的 RESP 假服务端对着真实 go-redis 连接跑）；`redisInteger` 拒绝超出 int64 的无符号值；
  pipeline `Exec` 容忍 `redis.Nil`、上抛真正的错误；分布式锁未持有时 Release / Extend 在发出脚本之前以 `ErrLockNotHeld` 拒绝（不多打往返、不翻成 uncertain）、
  nil 客户端 / 低于 1ms 的 TTL 以 `ErrDistLockConfig` 拒绝；`AutoExtendLock` 在 Acquire 失败时不启动看门狗、nil 接收者报错。
  契约：`CompareAndSet` 对 nil 客户端 / 空 key / nil Next 在发脚本之前拒绝，对非二元组回复报错。
  `client_promises_test.go` 四条、`lock_promises_test.go` 四条、`cas_promises_test.go` 两条；回退 21 处守卫 20 红，
  1 处不红：`EvalDurable` 的 `len(results) != 1` 是对 `EvalBatchDurable` 的断言（成功时结果数恒等于调用数），不可达。不改运行时代码。
- **entitysync 订阅协调器的入口守卫钉住**（U-0104，C2，B-18）。gap map `entitysync` 9 条采样 7 条无覆盖。
  Subscribe / Unsubscribe：nil 协调器、空 SubscriberRef、只有种类没有身份 → `ErrSubscriberInvalid`；nil 状态、主体 0 → `ErrSubscriptionSubject`，
  被拒绝的调用不留下任何成员、不碰已有订阅；FlushSubject 的同一组主体守卫；nil `ReliableEnvelopeSinkFunc` 与 `admitEnvelopes` 的 nil 汇
  → `ErrEnvelopeSinkRequired` 而不是调用 nil（后者从公开 API 不可达——三处前门已各自检查 sink——直接钉包内函数）。
  `subscription_promises_test.go` 四条；回退七处守卫各红。不改运行时代码。
- **gap map 采样器跳过 `*_gen.go`**（B-25）：生成文件是同一模板在每个包的实例，其守卫在模板所在处钉一次即可；采样器现在只统计不采样，并在包级与总计里报告跳过的守卫数。
- **cache ref_hmap 补丁路径解析与 JSON 存储的写规则钉住**（U-0102，C2，B-24 第四项）。nightly gap map 里 `cache` 20 条采样 15 条无覆盖。
  补丁路径：空段、未知字段、末段非标量、中途穿过非结构体字段、空计划——各自以 `ErrRefHMapUnsupported` 拒绝并点名路径，`Patch` 走同一
  解析器故坏路径不落一笔；嵌套深度超过 `MaxDepth` 在建布局时以 `ErrRefHMapMaxDepth` 拒绝；`RedisJSONStore` 的过期写 `ErrStaleWrite`
  与 key 函数缺失。`ref_hmap_patch_promises_test.go` 三条；回退八处守卫各红。
- **entity 种类 / 类别注册与创建参数归一化规则钉住**（U-0099，C2，B-24 首项）。nightly gap map 里 `entity` 20 条采样 19 条无覆盖。
  注册：kind 为 none、category 为 none / 超掩码（`ErrInvalidCategory`）、同 kind 改 category（拒绝且不改动已注册值）、同对幂等；
  解析：未注册 kind → `ErrInvalidEntityID`；`NormalizeID`：nil 参数、kind 与构建器不一致、category 与注册不一致、load 无 id、
  create 无 id → `ErrIDGeneratorRequired`、UniqueID 归一成完整 id；`resolveEntityBuilder` 的三条。`kind_registration_promises_test.go`
  四条；回退 16 处守卫 13 红，3 处不红：`uint64(kind) > EntityKindMask` 两处对 uint8 的 kind 不可达（掩码就是 255），
  `NormalizeID` 的"kind 为 none"与下游 `ResolveEntityKindCategory` 同文案冗余。
- **webroute 注册器的五种拒绝按文本钉住**（U-0075，C2）：无 handler、空 / 相对路径、PUT 与未知方法、重复路由、nil 注册器；
  方法与路径先归一化再校验。原测试只断言"有错"。`promises_test.go` 一条；回退三处守卫各红。
- **cache 读穿透的远端失败策略钉住**（U-0076，C2 / C8）。`IgnoreRemoteError` 是"L2 故障是否也是读者的故障"的唯一开关：默认
  远端 Get / 写回失败即调用方的错误且**不问 loader**；打开后降级到 L1 + loader，失败只计数。两个开关 × 两次 L2 调用四条
  路径此前无测试。`read_through_promises_test.go` 一条；回退两处守卫各红。
- **syncstream 文件日志的完整性守卫钉住**（U-0074，C2）。检查点正文声称另一个代数、最新代数的 WAL 文件丢失、WAL 行解不开——
  三种情况 `Load` 各自失败关闭而不是回放一份错的或残缺的历史；关闭后的 `Record` / `Load` / `Checkpoint` 与异版本的变更记录
  拒绝。`file_journal_promises_test.go` 两条；回退三处守卫各红，`Record` 入口的关闭检查与批锁内的同名检查互掩（冗余保留）。
- **robot 的 action / scenario 注册表与 spec 文档规则按文本钉住**（U-0073，C2，B-22 收尾）。nil / 空名 / 归一化后重名的 action
  与 scenario 各自拒绝；spec 的六种坏文档（原 `TestSpecRejectsBrokenDocuments` 只断言"有错"）现在各对应一条错误文本。
  两个 `promises_test.go`；回退六处守卫各红。
- **migration 的路径规划规则钉住**（U-0069，C2，B-22）。本地 gap map `migration` 20/20 无覆盖。实体与 DAO 两套注册表：
  版本区间非法（负数、不前进）、apply 为空、同一起点重复注册、**降级拒绝**、**跨过目标的步骤拒绝**（并断言拒绝时版本停在最后
  一个完整步骤之后）、路径缺失、DAO 集合为空。一次被静默接受的降级或跨越会改写文档版本号而不跑对应代码。
  `promises_test.go` 两条；回退五处守卫各红。
- **admin / hotcode / ownerroute 的入口守卫钉住**（U-0070 / U-0071 / U-0072，C2，B-22）：admin 无名定义 / 无 handler /
  无名命令 / 无名元数据；hotcode 空名、非函数、重复补丁点、Replace 的同样两条；ownerroute 非法键、nil 命令、路由无属主、
  路由不存在——且被拒绝的命令不到达本地执行器。三个 `promises_test.go`；回退七处守卫各红。
- **security 会话令牌的每一种伪造与畸形形态钉住**（U-0068，C2，B-22）。nightly gap map 里 `security` 5/5 无覆盖；此前只有
  往返、错玩家、过期三条。签发：玩家 0 / 空密钥拒绝；校验：空密钥、分段数不对、payload / 签名不是 base64、**用别的密钥签名**、
  **签名后改 payload**、payload 字段数不对、玩家 id 非数字 / 为零、过期时间非数字 / 非正、空 nonce、已过期、他人令牌。
  夹具用包内 `sign` 造"签名正确但 payload 违规"的令牌，让 payload 规则成为唯一拒绝理由；玩家 id 规则要用 `expectPlayerID=0`
  校验，否则被"期望玩家不符"掩盖。`session_token_promises_test.go` 一条（15 变异）；回退六处守卫各红。
- **statesync 增量帧编解码的结构规则与尺寸上限逐条钉住**（U-0067，C2，B-22）。nightly gap map 里 `statesync` 5/5 无覆盖，
  此前只有往返测试。`validateDeltaFrame` 十八条：元数据为零、未知帧类型、全量帧带基线、增量帧无基线 / 基线不早于 tick、
  无效对象引用、非法对象操作、重复对象、全量帧含非 create、create 无原型、remove 带组件、组件无类型 / 非法操作 / 重复、
  create 里删组件、set 无 schema、remove 带载荷；编解码两侧的 `MaxFrameBytes`、解码侧空数据 / `MaxComponentBytes` / 截断 /
  尾随字节 / 魔数 / 协议版本 / 保留位。`codec_promises_test.go` 两条；回退九处守卫各红（两处带初始化语句的守卫需要
  `if init; (cond) && false` 形式，首轮的中和方式编译不过、误记为绿）。
- **entity 的 `RemoteCommit.Validate` 二十五条规则逐条钉住**（U-0065，C2，B-22 首项）。首份 nightly gap map 里 `entity` 5/5
  无覆盖。远端提交是不变量①～④的宿主：身份三要素、版本连续、两个所有权 epoch、更新 / 删除的互斥形状、每条数据变更与
  提交头的实体 / 版本一致、重复变更 / 删除、快照的键 / 版本 / epoch / schema / 数据 / 校验和 / 重复、失效键的归属与重复。
  夹具用注册过的 kind 与 `BuildEntityID` 构造（快照键的有效性要求实体 id 编码了 kind）。`remote_commit_promises_test.go`
  一条（25 个变异）；回退七处守卫各红。
- **nest 锁组迁移请求的守卫钉住**（U-0062，C2，B-20 收尾）：加入 / 移动到组 0、getter 不认识的实体、一次迁移在途时的第二次
  请求（移动或离开）各自拒绝，且被拒绝的请求不在实体上留下 pending 标记。`group_transition_promises_test.go` 一条；
  回退三处守卫各红。
- **gap map 工具入库**：`scripts/gapmap/revertsample.py`（承诺回退采样器，带括号中和、按行号改、超时记 HANG）、
  `scripts/gapmap.sh`（对每个有测试的包采样并写 `gapmap-report.md`）、`nightly-gapmap` 工作流（每日 03:30 Asia/Shanghai，
  报告进 job summary 与 artifact，**从不阻塞**）。kit / service 携带同一份拷贝。
- **saga 引擎的状态机边界钉住**（U-0052，C2，B-20 第一项）。复测后剩余的十二条实质规则：重复注册定义、启动未知定义版本、
  启动请求的业务键 / 载荷上限、`List` 上限 1000、`Resume` 的 id 形状与"清除截止期又给截止期"互斥、截止期已过、只有
  Failed / ManualRequired 可恢复（Pending / Completed 报 `status N cannot resume`）、定义已卸载、恢复后新化身进入补偿；
  `Compensate` 在步骤结果在途时拒绝、无已完成步骤拒绝、已在补偿时幂等返回；`Complete` 的载荷上限与校验。夹具是**不跑
  协调循环的引擎**加直接落库的记录，让拒绝成为唯一可能发生的事。`engine_promises_test.go` 三条；回退十一处守卫各红。
- **saga 的引擎选项预算、Command / Completion 校验与 start / completion 效果编解码逐条钉住**（U-0050，C2）。回退采样 40 条
  守卫 34 条全绿。`NewEngine` 十一条跨参数规则各自按报错里的字段名断言（原先只有 publisher batch 一条且只看 `err != nil`）；
  `Command.Validate` 的十七个子句、`Completion.Validate` 的八个子句各用单字段变异钉住——一条巨型 `||` 条件里任一子句丢失只
  让对应用例变红；`NewStartEffect` / `DecodeStartEffect` / `DecodeCompletionEffect` 对空载荷、未来版本、六种坏请求、失败校验
  的拒绝。`promises_test.go` 四条；回退六处（含两处子句级）各红。
- **nest 的 Cast 类型契约、getter 数量契约、引擎单次生命周期与回滚事务的关闭 / 可比较性守卫钉住**（U-0047，C2）。回退采样
  45 条守卫 44 条全绿。`CastTargetOne/Two/Three` 要错类型时返回 `ErrCastTypeMismatch` 并带 id 与实际类型（此前断言失败会
  把零值实体交给处理器）；getter 返回数量与目标数不等是契约破坏而非"缺几个"；空目标、零 id 定位到下标；`NewEngine` 无
  getter 拒绝启动、`Shutdown` 后 `Start` 返回 `ErrNestStopped`；`RollbackTx` 提交后拒绝 undo / participant / mutation，
  undo owner / token / participant 必须可比较，participant 去重，混用新旧身份字段拒绝。`promises_test.go` 四条；回退五处
  守卫各红。
- **mirror 的信封线协议规则逐条钉住**（U-0045，C2）。回退采样 14 条守卫 13 条全绿。订阅侧：nil 消息、零 key、外层 / 内层
  topic 不一致、内层版本不一致、未知 op、载荷解不开——每条按错误文本断言且 store 收不到任何东西；旧发布者的省略形态
  （内层不带 topic / key / version / op、空载荷即删除）由外层消息补齐；发布侧：异 topic、零 key、未知 op、未初始化。
  `promises_test.go` 三条；回退四处守卫各红。
- **configdata 的定义校验与 auto 表标签规则逐条钉住**（U-0046，C2）。回退采样 45 条守卫 34 条全绿。表加载遇重复 key 必须
  报表名与 key（与 T-35 同类风险）；表 / 对象 / 自定义定义缺名、缺文件、缺 key 函数、类型不匹配、注册 nil 定义；auto 表
  十四条标签规则——嵌入字段带 cfg、带 json 名的嵌入藏 cfg、指针嵌入、被遮蔽 / 并列丢弃的 cfg 字段、非结构体值、非标量
  key、未导出字段、空 ref / 空 index 名、重复 ref、切片 ref、两种回调签名不匹配——原测试只断言"有错"，任一规则消失
  都不会红。`promises_test.go` 三条；回退五处守卫各红。
- **bus 的 RPC 响应信封解码、生命周期拒绝与死信能力拒绝补上测试**（U-0043，C2）。脚本化承诺回退对 `bus` 抽了 32 条守卫，
  其中未被任何测试钉住的：`decodeRPCResponse` 的"版本不支持 / 失败无错误体 / 成功无载荷"三条线协议规则、`Handle` 的
  module / name 必填、停止后 `HandleRpc` 拒绝、无 rpc / 无 JetStream 传输时的调用拒绝、无死信存储时三个死信操作的拒绝。
  `promises_test.go` 五条按错误文本钉住；回退版本检查与必填检查各自变红。
- **dataengine 的准入校验逐条钉住**（U-0044，C2）。`ValidateMutation` 的十二条形状规则（混用旧字段、文档键、put / patch /
  delete 各自的载荷约束、未知 kind）、远端提交与头部的交叉校验（实体 id、版本、delete 标志、本地数据混入）、
  `ValidateCommitRecord` 的效果 / 回执 / 租约围栏回执定位、`LeaseFence.Validate` 六个字段——此前只有"版本必须连续"和
  "patch 不回落全量"两条测试。这是 WAL 回放与投影之前的最后一道门，`validate_promises_test.go` 四条；回退五处守卫
  各自变红。**方法教训**：用 `&& false` 中和 `A || B` 形式的条件只中和最后一个析取项——必须加括号，否则回退法对
  "或"条件给出假阴性（首轮把 `bus` 的重启拒绝误判为无覆盖）。

### Added

- **`syncbus.DeliveryIDs`**：SyncMsg 投递身份的唯一生成器——进程唯一的随机前缀 + 单调序号，
  `"<kind>:<random>:<n>"`。此前只有 `PatchSyncer` 自己拼这个格式；`mirror.Replicator` 与
  roost-kit 的 `syncstream.Publisher` 根本不填 `MessageID`，JetStream 传输于是退回到
  `(topic, key, version, sid, part)` 元组当去重键。元组不是身份：同 key 同 version 的 upsert 与
  delete 共享一个键、不设 sid 的发布者根本没有键、重启后重发同一序号的发布者与"过去的自己"撞键——
  第二条在 broker 去重窗口内被静默丢弃。这正是 FEATURE_LOGIC M1 第 1–3 条要求的东西。现在三条
  发布路径共用一个规则；`PatchSyncer` 改为委托给它，格式不变。收敛单元 U-0009。
- **`docs/history/ledger.md` 收敛覆盖账本**：bug 收敛的工作单元协议（一次会话、一个包、
  一个缺陷类、四件固定产出、回退验证）、包 × 八类缺陷的覆盖矩阵、待开单元与单元日志。
  八个缺陷类来自 2026-09-02 审计的实际产出率。
- **`docs/TROUBLESHOOTING.md` 问题快速定位**：按症状索引，每行给出原因、看哪里、怎么处理。
  与收敛循环绑定：每个工作单元必须为它加一行。
- `docs/ROADMAP.md` 增加 FEATURE_LOGIC M1–M9 修改包的状态表（按代码检索判定，非测试证据）：
  M1 部分、M4 未开始、其余已实现但欠回退验证。

### Fixed

- **`mirror.Replicator` 发布的消息没有投递身份**。`Publish` 与 `PublishDelete` 都不填
  `MessageID`，也不填 `FromSid`，所以在 JetStream 上没有任何去重键；若某天填了 sid，同 key 同
  version 的 upsert 与 delete 又会共享一个键。现在每次发布经 `syncbus.DeliveryIDs` 取独立身份，
  新增测试断言四次发布（含同内容重发与"另一个进程"的发布者）身份两两不同。收敛单元 U-0009。

### Changed

- **发布链加入 roost-service**：`core → kit → skill → service → codegen`。
  `DEVELOPMENT_WORKSPACE.md`、`ROADMAP.md`、`docs/README.md` 同步；`docs/README.md`
  的版本基线更新为当前正式 tag（此前仍写 v1.10.0，且运行时组成漏掉 service）。
- **go 指令 1.25.0 → 1.27.0**，与 roost-kit / roost-codegen / roost-service 和
  `go.work` 统一。取 1.27.0 而不是最新的 1.27.1：一个补丁级的 go 指令什么都买不到，
  还会让停在 1.27.0 的工具链去下载一个新工具链。

  **代价写在明处**：这是每个消费方都要满足的工具链下限。roost-codegen 的
  `ci/framework-release.yaml` 里声明的 consumer lane 因此从 `[1.25.x, 1.26.x]` 变成
  `[1.27.x]` —— Go 1.25/1.26 的工具链构建不了本仓，那两条 lane 不是"没测"而是
  "不可能通过"。

### Added（`IRedis` 新增方法：对接口的实现者是破坏性变更）

- **`redis.IRedis` 增加 `MGet(ctx, keys ...string) ([][]byte, error)`**：一次往返读多个
  key。此前接口里没有它，于是需要批量读的调用方只能把 `MGET` 包进一行 Lua 脚本走
  `Eval`——`roost-service/mail` 的信封批量读原本就是这么写的。代价不是难看，是**测试
  盲区**：Go 的测试替身无法求值脚本，所以脚本文本里的缺陷对整个单测套件不可见。方法
  上了接口，脚本就没了。

  契约里有两条写进了文档并由测试钉住：

  - **结果是按位置的**：`len(result)` 恒等于 `len(keys)`，缺失的 key 对应 `nil` 元素。
    是切片而不是 map，因为 map 会把缺失的 key 直接省掉，那样"回复因别的原因变短"就
    和"这些 key 本来就不在"无法区分了——能比较长度的调用方可以发现截断,拿到 map 的
    不能。
  - **零个 key 不发往服务端**：`MGET` 不带参数在 Redis 里是错误，因此若把空列表透传
    过去，一个再普通不过的空页都会失败。

  **这是对接口实现者的破坏性变更。** 本仓内的三个求值型测试替身
  （`cache`/`failurelog`/`bus`）已补上实现，生产实现在 `roost-kit/redis`，
  另需 kit 同步发布。仓外的实现者需要补一个方法。

- `scripts/pretag.sh`（四仓各一份）：打 tag **之前**的发布预检。由 tag push 触发的
  CI 运行在 tag 已存在于远端之后，能报告问题但阻止不了——core 因此出现过一个已推送的
  `v2.0.0`，而 module 路径没有 `/v2` 后缀，任何消费者都选不到它。脚本检查 tag major
  与 module 路径后缀一致、tag 未存在（本地与远端）、`go.mod` 无 replace、工作区干净、
  以及 `GOWORK=off` 下 build/vet/test 通过。

### Fixed（破坏性：`cache` 的陈旧写与分层 TTL 语义）

两条都是"静默降级"类缺陷：框架把一个未发生的写、和一个未配置的选项，都当成了成功。

- **`cache`：被判定陈旧的 `Set` 现在返回 `ErrStaleWrite`，不再静默返回 `nil`。**
  三处写入点（`AtomicLocalStore`、`RedisJSONStore`、`RefHMapStore`）此前在
  `StaleFunc` 判定新值更旧时丢弃写入并**报告成功**，调用方无法区分"已写入"和
  "被丢弃"。这正是"取消操作返回 OK、而存储里仍是旧状态"这类 bug 的框架级源头。
  **升级影响**：把陈旧丢弃视为正常结果的调用方需要显式
  `errors.Is(err, cache.ErrStaleWrite)` 容忍它——core 内唯一这样的调用方
  `RemoteSnapshotCache.Publish` 已按此改写（输给更新的快照本就是单点发布的期望结果，
  且 `notify` 只唤醒目标 ≤ 本版本的等待者，更新的存储值同样满足它们）。
  同时把 `StaleFunc` 的并发语义写进文档：`AtomicLocalStore` 在分片锁内求值，比较与
  写入是原子的；而 `RedisJSONStore`/`RefHMapStore` 的读与写是两次独立往返，谓词
  **仅供参考**——等版本的两个写入方都会通过它。需要"败者必须被拒绝"时用
  `redis.CompareAndSet`。
- **`cache`：`LayeredStore` 的 `ttl <= 0` 从"永不过期"改为"不从 L1 供读"。**
  原语义把"没配 TTL"变成了一个**永不回源的一级缓存**——而 `viper.GetDuration` 对
  缺失的配置键正好返回 0，于是漏配一个选项就让每个副本读自己私有的、永久陈旧的视图。
  新语义退化为"不做 L1 缓存"，是安全的那一侧；`Get` 在无 remote 时本就短路使用
  local，因此只有 local 的 store 不受影响。**升级影响**：依赖 `ttl=0` 表示
  "local 即权威、永不过期"的调用方需要显式传一个足够大的 TTL。
- `cache`：`LayeredStore` 回填 L1 失败不再被完全丢弃，改计
  `cache.layered.backfill_failed.total`（`ErrStaleWrite` 不计入——它意味着已缓存了
  更新的值，是期望结果）。此前一个永不接受回填的 local store 会让每次读都回源，
  且没有任何信号。

以上三处此前**没有任何测试覆盖**（改完行为后全量测试仍然全绿）。已补 6 条回归测试，
并逐条做过变异验证：恢复静默 `return nil`、恢复 `ttl<=0` 即永久有效、以及把 L1 整个
关掉，三种变异都精确打红对应断言。

### Changed（破坏性：Go 模块路径改为 roost-core）

模块路径从 `github.com/tjbdwanghaibo/cube-core` 改为 `github.com/tjbdwanghaibo/roost-core`，
版本号延续（本版 v1.10.0）。GitHub 仓库早已改名为 roost-core，旧模块路径一直靠 301 重定向
存活——模块名与仓库名不一致本身就是最大的历史包袱。升级只需全局替换 import 路径。
新路径下没有旧 tag：`go.work` 联调需要**指定版本**的 replace，见
`docs/DEVELOPMENT_WORKSPACE.md`。

- 进程级默认名 `"cube"` → `"roost"`：`bus` 主题前缀、日志文件基名。
- JetStream RPC 默认流名 `CUBE_RPC_REQUESTS/RESPONSES` → `ROOST_RPC_REQUESTS/RESPONSES`。
  流名是 broker 侧持久状态：默认配置的部署升级后会在新流上继续，旧流中的消息不会被读到；
  滚动升级前请显式配置流名与前缀，或接受切换到新流。
- Redis key 前缀默认值 `cube:redisdao`（`cache` ref-hmap 快照缓存）、`cube:bus`（`bus` 可靠消费 inbox 去重）
  → `roost:redisdao`、`roost:bus`。**不做兼容读取**：升级后的进程不会读旧前缀下的 key。缓存条目会
  自然重建；inbox 去重状态在升级窗口内失效，期间已消费过的消息可能再投递一次——需要零重复的部署
  请在升级前显式配置前缀沿用旧值，或在升级窗口停写。
- 文档全部改为 roost 命名并以最新实现为准；过期的"已发布基线 v1.8.0"段落改为 v1.10.0。

### Changed（破坏性：包与标识符重命名，无行为变化）

一批只描述"机制"的包名换成描述"职责"的名字。旧名字里 `sync` / `replication` /
`replica` 三个词互相混淆——它们分别指模块间同步总线、房间状态复制和跨服实体本地
镜像，读代码时无法从名字区分；`ctx` 与标准库 `context` 的惯用别名冲突；`obs` 包里
只有指标，没有 tracing 也没有 logging。升级只需替换 import 路径与包限定名。

| 旧包 | 新包 | 为什么改 |
| --- | --- | --- |
| `sync` | `syncbus` | 与标准库 `sync` 同名，且它是一条总线，不是同步原语 |
| `replication` | `statesync` | 它做的是房间状态同步（delta+LOD），不是数据库复制 |
| `replica` | `mirror` | 它是订阅-应用回环的本地镜像，与 `replication` 无关 |
| `ctx` | `fctx` | 与标准库 `context` 的惯用别名 `ctx` 冲突 |
| `obs` | `metrics` | 包里只有指标，`obs` 名不副实 |
| `query` | `index` | 它是二级索引，不是查询语言 |
| `taskflow` | `actionflow` | 与 `Action`/`ActionGroup` 的实际类型名对齐 |
| `misc` | `goroutine` + `container` + `misc` | 按职责三分 |

`misc` 的三分：`goroutine` 收协程原语（`GoID`、`SafeFunc*`、`MPSCQueue`、`TaskPool`、
`ParallelSlice/Map`），`container` 收通用容器（`BucketHolder`、`KeyMap`、`ObjectPool`、
`TopologicalSortCache`），`misc` 只留真正跨包的小工具（`Hash64` 用于 worker/nest 分片、
`Integer` 泛型约束）——`container` 依赖 `misc` 的这两样。

capability 常量：`ModObs` → `ModMetrics`（值 `"obs"` → `"metrics"`）。

文件级重命名（名字不指示内容的）：`dataengine/model.go` → `mutation_types.go`、
`statesync/types.go` → `frame_limits.go`、`actionflow/types.go` → `action_types.go`、
`entity/types.go` → `entity_kind.go`、`saga/model.go` → `record.go`、
`mirror/replica.go` → `envelope.go`、`cache/replica.go` → `cache/mirror.go`。


### Changed（测试质量：997 个 Test 函数的机器普查，两类形态清零）
- **零断言测试 6 条重写**（另 3 条经核实是对带断言 helper 的合理委托）。其中
  `container.TestObjectPool` 带着一个**空的 `if` 体**和"我不确定语义"的注释，
  `lock.TestReentrantMutex_Basic` 只证明"Lock 两次不死锁"（换成 no-op 也能过），
  `nest` 的 ticker 测试名字承诺 panic 安全而唯一"断言"是进程没崩。重写后钉住的是
  真实设计属性：ObjectPool 的 freelist **不 reset**、`Put` 在两列表间移动、`Clear`
  丢弃而 `Release` 归还；ReentrantMutex 的**内层 Unlock 不释放锁**、`TryLock` 只对
  owner 可重入、非 owner Unlock panic；ticker 的 `SafeFunc` 是**每回调**而非每 tick，
  且被 Stop 过的 ticker 不能再 Start。每条都用变异测试验证过（破坏实现 → 断言精确打红）。
- **以 `go test` 超时当失败信号的 21 处消除**。测试主体顶层的裸通道接收会让属性
  破坏表现为挂 10 分钟后一份堆栈，而不是一句话——这正是本轮 F9/F11 认定的坏信号
  形态。改为每包一份泛型 `awaitChan(t, ch, what)`：5 秒上界，失败时说明在等什么。
- `container.ObjectPool` 补上未声明的并发约束：它内嵌 `sync.Pool`（并发安全）
  但 `workList`/`freeList` 是裸 slice，跨 goroutine 共享会 race。名字和内嵌的
  `sync.Pool` 都在诱导相反的假设，故写进包注释。

### Fixed（独立复审 F5/F6/F7/F9/F11/F12/F13/F15/F16，均带"无修复即红"验证过的回归测试）
- **`bus`：Start 失败的清理不再持生命周期锁排空**。`StopWithContext` 早已为此重构过（锁内取走资源、解锁后拆卸），因为一个 worker 的业务 handler 可能回调 `Handle`/`HandleRpc`/`Stop`——这些都取 `lifeMu`，持锁等待它们排空会**无上界死锁**；但 Start 的失败清理路径没跟上，仍在锁内以 `context.Background()` 等待 pool 排空。现 `Start` 拆为薄壳 + `startLocked`，失败时返回拆卸闭包由外层在解锁后执行，且与 Stop 共用同一条 `stopResources` 实现，两条路径不会再各自漂移。
- **`nest`：pipelined 完成链的释放从"调用方义务"变为"defer 保障"**。链节在 pump 决定归属**之前**就已占好（必须在实体锁内 link 才能保证链序 == 提交序），但 pump 满时的降级路径把释放义务转交调用方，而调用方的 `releaseLocks() → <-ticket.Done() → runInline(...)` 之间没有兜底：中途展开会让 `order.mine` 永不 close，该实体**后续每次 pipelined 完成都永久阻塞**在 `await()`（无超时、无指标、map 项也不回收）。现 `release()` 用 `sync.Once` 幂等、降级分支返回释放闭包、调用方立即 `defer`。
- **`app`：生产配置校验新增 `ops.addr` 暴露面检查**。生产校验此前覆盖 admin token、密钥、限流、WAL durable，却不约束运维端点的绑定地址——README 的"默认只监听 127.0.0.1"是默认值而非强制，所以生产可以把带 admin 的端点绑到 `0.0.0.0` 而校验器不反对。现要求回环，或显式 `ops.allow_public_addr=true`（沿用 `allow_dev_token` 的声明式形态）。
- **`cache/ref_hmap`：反射类型树改为每 store 构建一次**。`plan()` 原先在**每次** Get/Set/Delete/Patch 都重走整棵嵌套 struct 的类型树——而 `V` 是 store 的类型参数、`Name`/`Prefix`/`MaxDepth` 是 store 配置，整个结构在 store 生命周期内恒定，每次真正变化的只有实体 key。关键观察是节点里存的 key 实为"前缀（含实体 key）+ 由类型唯一决定的后缀"，故拆为 `refHMapNode.suffix` 与 `refHMapPlan.base`，类型树经 `sync.Once` 缓存（错误一并缓存，不支持的类型每次调用照样报错）。实测 4 字段 / 3 层嵌套：`plan()` 2874ns/31 allocs → **136.5ns/4 allocs**，完整 `Get` 4615ns/59 allocs → **2819ns/38 allocs**。**Redis key 格式逐字节不变**，并由回归测试钉住（挪一个字节就会让既有缓存实体全部失联）。
- **`entity`：`EntityGuard.Entities()` 不再交出锁作用域账本本体**。`eMap` 驱动 nest 的锁序与重入判定，业务代码一次 `delete` 即可静默破坏死锁预防。新增零分配访问器 `Guarded(id)`/`GuardedCount()` 并迁移全部 6 处框架内调用（含 `nest_dispatch` 热路径的 `useTryLock`），`Entities()` 改为返回快照——安全与性能同时改善：账本不可被外部改坏，而热路径本就只问"在不在/有几个"，现在一次分配都不做。
- **`dataengine`：非 strict 载入模板不再静默吞错**。`Strict=false` 的语义是"容忍一行坏数据"，不是"整表加载零条却不告诉任何人"；字段改名之类的系统性失败此前无日志无计数。现计 `dataengine.load.skipped.total{resource}` 并记 Warn。
- **`cache`/`entity`：L2 写不再无上界，发布分片锁不会被无响应的 Redis 钉住**。`ReadThroughStore` 的读路径本就有界（`loadOne` 整体跑在 `LoadTimeout` 下），但公开的 `Set`/`Delete` 把调用方 ctx 原样交给远端——而 `RemoteSnapshotCache.Publish` 正是**持发布分片锁**跨越这次 L2 写（单点发布是版本 CAS 成立的前提，持锁本身是对的）。于是一个"不拒绝、只是永不作答"的 Redis 会让该分片上的所有远端快照发布无限期阻塞，而这是跨服实体的写路径。新增 `ReadThroughOptions.RemoteTimeout`（零值回退 `LoadTimeout`），`Set`/`Delete` 的远端调用套上它并把远端失败计入 `remoteError`（此前这两条路径的远端错误连计数都没有）。`RemoteSnapshotCache` 显式传入；`IgnoreRemoteError: true` 已经让降级结果是想要的那个——跳过 L2、保留 L1。
- **`dataengine`：lease fence 的 schema 不再被两个包各自拼写**。新增 `LeaseFence.Predicate(now)` 与 `LeaseFenceField*`/`LeaseFenceStatusPending` 常量：fence 自己给出"必须仍然存在的那份文档"，投影方不再手拼 filter。原先字段名与 `"pending"` 在 kit 的 `dataengine` 与 `saga` 两侧各写一遍且无任何编译期耦合，而失效形态是最糟的一种——谓词不可满足与"租约确实过期了"从内部无法区分，两者都被当作 skipped no-op 正常提交，无错误、无指标、无失败测试。
- `featureflag`、`entity`：两个测试名承诺了属性却零断言（前者丢弃 `Enabled()`/`Version()` 两个返回值，后者吞掉 `Prepare` 的 error 且唯一失败形态是挂到 `go test` 超时），已重写为有界的显式断言。

### Added
- `dataengine.load.skipped.total{resource}`：非 strict 载入模板跳过的行数。
- `dataengine.fence.skipped.total{resource}`：fence 未命中计数。陈旧租约是这里的正常结果，但 schema 漂移长得一模一样——有了它，漂移表现为"所有被 fence 的事务同时开始跳过"，而不是一片安静。

### Fixed
- Entity 持久删除改为唯一的 durable admission 状态机：明确区分 immediate、随当前事务 deferred 和 indeterminate 结果；deferred 只在 WAL admission 后完成内存生命周期，rollback 保持实体存活，indeterminate 则停止继续服务可能已删除的状态。Remote transaction outcome 携带显式 delete intent，不再借用 `IsRemoved()` 猜测持久化意图。
- Native Saga step 新增 WAL v2 lease-fence 控制 receipt；reservation 的 owner/token/claim 位置进入业务 CommitRecord，使存储投影可在同一事务内拒绝过期 worker，而不把框架控制记录泄漏为业务 receipt。
- App 不再吞掉 `service.stopping` lifecycle hook 的错误；所有停止 hook 仍会执行，失败会与 Service/Mod shutdown 结果一起返回。Mongo 索引契约显式区分相对 TTL 与绝对日期到点过期，避免上层把 `expires_at` 再延长一轮 TTL。
- `worker` 为队列任务和 `Pool.Go/TryGo` 的每次执行建立并释放全新 `fctx.Context`，不再隐式继承父请求或跨任务泄漏；生命周期外的 `Pool.Go` 不再启动无人追踪的 goroutine。Nest 异步 Dispatch 只保留配置代际、Trace 与 Player/Msg/Seq 框架信封，KV/Base/SyncWait/Frame/事务不再跨异步边界传播，业务数据必须显式放入 Params。
- `cmd/glsvet` 将 Handler 并发约束升级为机器门禁：拒绝裸 `go`、同文件命名 wrapper、非 core worker 的 `.Go`、worker callback 外层捕获和裸忽略 Dispatch/Publish/Submit admission；保留框架既有 `AfterCommit` 合法语义。`app` 对显式 `--config` 以及默认配置的解析/权限错误 fail-closed，仅允许缺失的默认开发配置使用 defaults。
- App 对每个 Mod 分配 shutdown 子预算并隔离 Stop panic；普通错误或 panic 后继续反序停止其他模块，但任一 Mod 超时/取消后立即停止拆除其下游依赖，避免上层仍在运行时关闭底层连接。Provide 失败会回收失败 Mod 自身及此前已装配模块；Registry 批量注册先全量预检再一次提交，避免 capability 半注册。
- 轻量与 JetStream RPC 统一使用带版本、路由身份和业务成败字段的信封；服务端业务错误不再伪装成成功字节。轻量 RPC 默认仅发送一次，调用方取消会中断正在等待的 NATS 请求；RPC handler 的空值和重复注册在启动期显式报错。
- Bus 停止流程不再持有生命周期锁等待订阅/worker 退出，消除正在执行的 handler 回调注册路径与 Stop 互锁；实体引用计数增加溢出/下溢 fail-fast；DLQ 重放使用稳定消息 ID，并在后端支持时逐条删除，发布成功而删除失败后的重试不再制造新业务消息。
- 内存限流器增加默认 10 万 key 硬上限、空闲 TTL 与机会式回收；未知 key 在容量耗尽且无空闲项可回收时 fail-closed，并通过 `Stats` 暴露当前基数、容量拒绝和回收计数，阻断随机身份造成的无界内存增长。
- Nest ticker 测试清理全局 callback 注册，使 `go test -count=N` 可重复执行。

### Added — Data Engine
- `dataengine` 统一持久化契约：事务内 `PersistChange` 生成 Put/Patch/Delete，WAL record 原子携带 receipt/effect，并定义聚合 load、schema migration、tombstone 与 system transaction 接口；迁移和运维边界见 `docs/DATA_ENGINE_MIGRATION.md`。
- Native Saga step 可把 Entity mutation、Command receipt 与 completion effect 绑定到同一 CommitRecord；Remote Entity commit 也改为消费同一事务变更源，并保留 lease/fence/version 语义。

### Changed — Data Engine
- Data Engine tracker 只保留已接受持久化版本和 sync dirty；持久化 dirty 不再写回 DAO。`DurabilityPipelined` 在 WAL Enqueue 接受后、Entity 解锁前推进普通 DAO version。
- Legacy Checkpoint write runtime、dirty contract 与独立包已删除，运行时只保留 Data Engine 单一持久化路径，避免 WAL 与 snapshot 重复落地。
- 并发容器包由含义模糊的 `map` 改名为 `safemap`；类型名保持不变，业务可继续使用 `fmap` import alias。AI/Taskflow 的定义文件改按职责命名为 `strategy.go`/`runtime.go`，不再使用无业务指向的 `contracts.go`。

### Added
- `worker.Pool.TryGo`：返回异步任务 admission error；已接纳任务全部纳入 `StopWithContext`。
- `app.ModOptionalDependencyProvider`：声明“安装时需要排在当前 Mod 前、未安装时忽略”的可选依赖；与硬依赖共同拓扑排序并检测依赖环，消除可选集成对业务 Mod 书写顺序的隐式依赖。
- 新增三级文档中心：新手快速开始、熟练开发者完整说明、框架实现原理、生产部署手册和分级路线图。
- `syncstream.FileHistoryJournal` 新增幂等 `Close`，等待已接纳 group commit 后关闭常驻 WAL handle；关闭后持久操作 fail-closed。`History.Close` 将资源释放纳入运行时生命周期，修复重复启停的文件句柄泄漏。
- **`robot` 机器人框架**（从 cube 的 robot 服务拣入并重构，cube 仓库零改动）：模拟客户端逻辑 + 压测双用途。分层：`robot/transport`（统一包协议 `[4B body_len][4B msg_id][4B seq]` 小端、TCP/WebSocket 内置、`RegisterDialer` 扩展点——KCP/QUIC 客户端拨号在 cube-kit `robot` 包）；`robot/protocol`（编解码注册表，`Codec` 注入 + `EnsureEncoder`/`EnsureDecoder` 按方向幂等安装——请求响应共用 msgID 不冲突）；`robot/session`（seq 匹配请求响应、push 分发、幂等关闭，每次 Call 埋 `robot.session.call{msg,result}` 直方图）；`robot`（Context 黑板 + `TypedKey[T]` 类型化访问器、LIFO 关闭钩子、`EnsurePushCapture`、`Coalescer`（去重合帧确认）、`BoundedQueue`（drop-oldest））；`robot/action`（动作注册表 + 内置 connect/wait/wait_push；**`RegisterCall[Req,Resp]` 泛型一行注册调用动作**——请求字段按 json tag/snake_case 从参数与黑板自动填充、`GetCode()` 约定判错、业务只写 `OnResp` 闭包）；`robot/scenario`（行为树组合子 Sequence/Selector/Parallel/Retry/Timeout/加权 Random（按 Seed 确定性），可选 YAML spec 解释器，解析期全量校验）；`robot/runner`（k6 式三执行器 pool/looping（含 `Stages` 分段升降）/arrival-rate，账目不变量 `Started == Success+Failure+Canceled`，10k bot 基准 ~2s/60MB）；`robot/loadtest`（单活跃 run 状态机、`Threshold` SLO 裁决（error_rate/p50–p99，违约即 `StateFailed`+`StopReasonThreshold`）、环形历史、6 条 admin 命令、Markdown 报告；默认指标带 `run` label——同 profile 连跑分布互不污染）。端到端示例 `examples/robotdemo`。
- `metrics`：新增 **Histogram** 指标类型——17 个固定指数桶（1ms 起逐桶翻倍），`ObserveHistogram`/`HistogramQuantile`（桶内线性插值）/`HistogramBounds`；Prometheus 导出累积 `_bucket{le}` + `_sum_nanos` + `_count`，可直接喂 `histogram_quantile()`。
- `lockstep`：新增 **`FrameAssembler`**——客户端半场的帧装配器：冗余广播/追帧页去重、严格顺序释放、等待帧到达即时释放并排空连续段（追帧补洞永不被缓冲上限误拒）、缓冲越界返回"该追帧了"错误（`ErrHistoryUnknown` 链）。回归：3 客户端 × 600 帧 × 30% 丢包经冗余愈合零丢帧。

### Removed

- `entity.RemoteEntityRelease`：只被 nest 内部的死链引用，随该链删除；kit / cube 无使用。


## [1.8.0] - 2026-08

### Fixed（v1.7.1 发布后复审：lockstep 首审 + configdata 修复波自查，共 46 项全部实施，均带回归测试）
- `lockstep`（核心层）：`SubmitWindow` 硬上限 64 + 溢出配置注册期拒绝；`SequencerConfig.MaxInputBytes` 每局可收紧的输入上限（kit Room 据此做传输预算校验）；显式当前帧输入覆盖迟到折入的过期 payload（原先真实操作被静默丢弃）；帧号耗尽显式 panic（一局一 Sequencer）；`RedundantEncoder` 定长环 + `NormalizeRedundancyDepth`（按解码端上限收口）；解码补 `MaxFrameInputs` 与包内帧号严格递增（关闭 ~16× 内存放大）；`History.TrimBefore/FirstID`（长局内存收口）+ 单所有者/最坏内存文档；`DesyncDetector` quorum 改为"同意组大小"语义（少数抢先上报无法定罪）+ Trim 墓碑化（迟到补报不能重建报告集）。房间层修复见 cube-kit CHANGELOG。
- `configdata`（上一轮修复的自查，31 项）：`required`/`ref` 改逐指令解析（原先子串匹配会误拒 `index=required_level` 这类合法 tag、误报合法零值）；嵌入字段实现 encoding/json 的深度遮蔽规则（同名外层胜出、平局丢弃，被遮蔽字段带 cfg tag 报错——原先 key 可能静默取到恒零的内层字段；带 json 名的匿名字段不再被错误提升）；readJSON 包装文档改显式探测（对象目标的包装文档在宽松模式不再静默归零、strict/宽松语义一致；rows 为 null 拒绝；strict 模式补尾部垃圾检测）；listener 的 `Name()` 在 recover 保护内求值（typed-nil 监听器不再逃逸 panic）；版本号改单调分配永不回退（失败/回滚烧号，向监听者暴露过的号永不复用于不同内容）；Rollback 消费 previous 槽（连按两次不再回到坏配置）+ 事件带 `from_version`；全局槽位（defaultStore/fctx）改保存/恢复并加包级锁（跨 Store 并发不再互相抹除、首载失败不再清掉别人的运行时配置）；`ValidateReload` 在 Reload 与 DryRun 间保持单线程（`valMu`，只锁校验阶段——DryRun 的长 build 仍不阻塞紧急 Rollback）；panic 错误保留 `errors.Is` 链并附堆栈，`Must*` panic 改为包装 error；外部聚合指纹改顺序无关（按文件名排序折叠 per-file 摘要，并发读安全）+ 零读取报错（绕过注入 reader 即失败）+ 符号链接解析校验 + `WithExternalValidate` 选项；`finalize` 对全非导出字段的 custom/object 拒绝静默空对象哈希、未消费的指纹名报错、载荷流式写入；`SetFingerprint` 在快照定稿后封印；auto 表 ref 校验整体移入表级 `ValidateTable`（目标解析每 build 一次）+ `WithAutoValidateTable` 选项；回调契约文档化（不得 Goexit）。**行为说明：hash 值再次变化；重复注册与部分宽松解析路径现在报错。**

## [1.7.1] - 2026-08

### Fixed（configdata 三路对抗性复审，39 项发现全部实施，均带回归测试）
- **发布路径重构为单一提交点**（`configdata.Store.commit`）：current/version/defaultStore/fctx 四个状态在锁内一次性推进与回退（此前分五步推进，中途失败留下混合世代——Version 重号、Rollback 跳代、defaultStore 被劫持、typed-nil 进 fctx 槽）。所有 listener 回调、lifecycle emit、def 的 load/build/validate **全部 panic 容器化**（对齐全仓惯例；此前 listener panic 会让 Store 永久失去一致性）。
- **回滚配对语义修正**：`RollbackReload` 与 `BeforeApplyReload` 配对——只对 prepare 成功的监听者按逆序回调（此前 BeforeApply 失败不触发任何回滚、AfterApply 失败却回调从未执行过的监听者）；**`Old == nil`（首次加载失败）跳过全部回滚回调**——监听者永远不会把"没有上一代"误读成"回退到默认配置"。
- **Hash 修复三连**：`finalize` 的 `json.Marshal` 错误不再被吞（含循环引用等不可序列化值时 build 失败并提示 `SetFingerprint`，此前 hash 静默退化为常量）；新增 `Snapshot.SetFingerprint` 显式内容摘要；**`RegisterExternalTables` 对回调实际读到的字节做增量 sha256 作为该聚合的 hash 贡献**（Luban Tables 内部状态非导出，`json.Marshal` 恒为 `{}`，外部表内容漂移此前对 hash 完全不可见）。hash 算法同时改为长度前缀增量计算（消除大字符串物化与定界符歧义）。**升级后 Hash 值会变化。**
- **`RegisterExternalTables` 加固**：build 回调 panic 转为构建错误（Luban 生成的 loader 遇畸形数据习惯 panic，此前 bootstrap 期直接崩进程）；read 闭包在 build 返回后失效（惰性加载会绕过指纹与 fail-fast）；路径检查改用 `filepath.IsLocal`；目录在 build 开始时一次性捕获。
- **auto 表注册期校验补齐到文档承诺**：嵌入（非指针）字段按 encoding/json 语义提升（此前 base 里的 ref/index tag 被静默忽略）；ref/key 字段类型白名单（整数/字符串，bool/float/切片/指针注册期拒绝）；ref 类型兼容性收紧为同 Kind（int64→int32 截断、int→string rune 转换此前会放过悬空引用）；**ref 目标表存在性与类型兼容改为表级前置校验**（`TableDef.ValidateTable` 新 API，空表/全零列不再隐藏拼写错误）；index 重名注册期拒绝（此前两列静默并入同一索引）；新增 `required`（零值即错，抓字段改名导致的整列归零）与 `skipempty`（零值不进索引）指令；错误信息用完整类型名。
- **`Registry` 同名同 kind 注册从静默幂等改为报错**——此前第二个同名定义被静默丢弃、整张表不加载（自动名字推导下极易撞名）。**行为变更：依赖重复注册幂等的装配代码需要清理。**
- **`readJSON` 收紧**：`null`/空文档拒绝（此前静默变成空表）；`rows`/`records`/`data` 多包装键并存拒绝（此前静默取优先者）；新增 `Store.SetStrictJSON`（opt-in 拒绝未知字段——字段改名此前静默整列归零，且被 ref 零值跳过掩护）。
- 其它：`SetDir` 加锁（与 build 的数据竞争）、build 目录单次捕获（三次读取不一致绕过目录校验）、custom 构建移到表/对象校验**之后**（悬空引用报精确校验错误而非 builder 崩溃）、validate 循环响应 ctx 取消、`DryRun` 不再持store 锁（大配置 dry-run 不阻塞紧急 Rollback）、`MustGet` nil 接收者不再裸解引用、`Rollback` 的 lifecycle 事件带 `from_version`。
- kit `configdata` Mod：Rollback 回调把 `configdata.version` gauge 复位到 `Old.Version`（此前失败的 reload 让 gauge 永久停在已回滚的版本上，监控误报成功）。

### Fixed（全量能力审计发现，均带回归测试）
- `hotcode`：`RegisterAdminCommands` 改为注册到调用方传入的 admin **实例**注册表（对齐 bus 的模式，返回聚合错误）——原先注册到包级 default，而装配路径（kit ops HTTP）只读实例注册表，`hotcode.list/revert/load_plugin` 三条命令在生产运维端点不可达。
- `configdata`：`Table` 增加 `MarshalJSON`（表名 + 行数据，文件序）——原先 Table 字段全不可导出，`json.Marshal` 恒为 `{}`，快照 `Hash` 只反映表名集合、改任意行数据 hash 不变，无法用于配置一致性校验。**注意：升级后同一份配置的 Hash 值会变化**（首次真实覆盖内容）。
- `index`：`OrderedIndex` 默认比较器改为类型感知（整数/无符号/浮点/字符串按自然序，其余回退格式化串）——原先统一 `fmt.Sprint` 字典序，整数 key `[9,10]` 排成 `[10,9]`。显式传入 `less` 的行为不变。
- `metrics`：指标基数打满不再全静默——首次打满每 metric 记一条 Warn，丢弃数以 `metrics.series.dropped{metric}` counter 随 Snapshot/Prometheus 导出（序列数以打满的 metric 名数为界）；`Reset` 同步清零。
- `failurelog`：① 原子 Lua 失败降级为非原子回退时记 `failurelog_degraded_total{namespace,op}` + Warn（对齐 `cache.refhmap` 的"降级必须可见"规范）；② trim/delete 回退优先走新的 `fredis.ListTrimmer`/`ListRemover`（LTRIM/LREM 就地操作）——原先 DEL+RPUSH 两步间崩溃会丢整个列表，无该能力的客户端保留旧回退；③ `failurelog_trim_total` 补上 namespace label。
- `timer`：`Scheduler` 新增 `SetClock` 注入时间源（默认 `time.Now` 行为不变）——原先 `NewTimer` 的 End 用裸墙钟而 Tick 用调用方时钟，`time.logic_offset` 非 0 时所有新建 timer 整体偏移一个 offset；宿主用偏移时钟驱动 Tick 时必须同源注入。
- `misc`：`SafeFuncWithTryCount` 补上与同族 `Safe*` 一致的 panic 恢复、返回包装后的真实末次错误（原先吞掉所有 error 只返回 "try count exceeded"）、`tryCount<=0` 至少执行一次（原先一次都不调用就报错）；`TaskPool` 对非 nil 配置做归一化（`WorkerCount==0` 原先构造空 worker 切片致 `Submit` 除零 panic），哈希取模改在 uint32 空间（32 位平台负索引 panic）。
- `featureflag`：`Replace` 的版本号递增移入临界区（原先先换 map 再递增，读者可能观察到"新数据 + 旧版本号"，基于版本的缓存失效判定会漏）；`Snapshot` 按 Name 排序输出（对齐全仓 List 类方法）。

### Changed
- README 按全量能力审计扩充：能力总览修正分类（taskflow/ai 独立成"实体行为契约"行并指明 runner 在 kit、ownerroute 的"路由 epoch"归位到 entity、`cache`/`httpclient`/`httpserver` 从"接口抽象"改为完整实现三档分类）；实现细节新增第 12–16 条（平台注册表实例优先、缓存分层选型、bus 四条易踩契约、`CaptureSnapshot` 跨 goroutine 正向出路、单所有者组件清单）；"补充契约"新增分布式 fence 三化身、configdata 热更一致性、`errcode.ClientError` 信息隐藏边界；修正第 7 条"时长分布"措辞（obs timer 无分位数）；学习路径补第 11–12 条测试即规格清单。

### Added（v1.7.1）
- `configdata` 配置管线打磨（映射零手写）：① `RegisterAutoTable`——`cfg` struct tag（`key`/`index[=名]`/`ref=表名`）推导全部映射，`ref` 为 Luban 式悬空引用校验（每次 load/reload 进程内执行，零值=无引用），tag 错误一律注册期 fail-fast，读取路径零反射；② `RegisterExternalTables`/`ExternalTablesFrom`——外部生成的表聚合（如 Luban code_go_json 的 Tables）作为快照成员接入，原子热更/回滚/hash/请求一致性全部继承，文件读取限制在数据目录内（拒绝路径逃逸）；③ 新增 `examples/` 模块：`configgen`（cfggen meta→生成→热更/ref 拦截端到端）与 `lubanreal`（**真实 Luban 接入**：gen/ 与导出数据由官方 luban CLI v4.11.0 生成，XML schema + JSON 数据源，`RegisterExternalTables` 接线后热更/回滚全继承，重生成脚本 gen.sh）。配套的 schema 生成器 `cfggen` 在 roost-codegen。

## [1.7.0] - 2026-08

### Added
- `lockstep` 包：帧同步（输入帧）核心，与状态同步（entitysync / kit sync）并列的第三条同步通道。`Sequencer` 乐观帧锁定（到点切帧永不等待、缺席即空输入、迟到折入下一未切帧、提交窗口防未来帧滥用、重复提交幂等）；`RedundantEncoder`/`EncodeBroadcast`/`DecodeBroadcast` 帧冗余广播编码（每报文携带最近 N 帧，丢包靠冗余修复而非重传；解码严格 fail-fast，坏包永不变成静默错帧）；`History` 全量帧历史（追帧分页 + 回放产物）；`DesyncDetector` 关键帧哈希多数派裁决（首报不可改口、法定人数后出裁决）。单帧封包基准 ~0.84µs（验收线 50µs）；30% 丢包仿真零帧缺失。房间与传输接线在 cube-kit 的 `lockstep` 包。
- 可观测性统一：`OBSERVABILITY.md`（命名规范、全仓指标清单、告警基线、Prometheus 导出接线）与 `observability/grafana-roost-overview.json` 总览面板（调度/durability/缓存总线/跨服实体四组）。

## [1.6.3 – 1.6.5] - 2026-08

### Fixed
- `cache/ref_hmap`：Redis Lua 写失败降级为非原子回退时不再静默——记录 `slog.Warn` 并递增 `cache.refhmap.write_degraded_total` 指标（降级行为本身保留，可用性优先）。
- `entity/ManagerAccess`：冷缓存加载增加 single-flight 合并——并发请求同一实体只发出一次 `LoadEntity`，消除热实体冷启动对数据库的惊群；失败航班共享错误且立即移除（重试触发全新加载），等待者可被自身 context 取消。

### Added
- CI 增加 `release-hygiene` 门禁：module 路径必须能被 `git ls-remote` 解析、版本 tag 必须与 module major 后缀匹配。
- `nest`：每 handler 锁内耗时指标 `nest.handler.lock_hold`（pipelined 提前放锁按提前点计），超阈值（`NestOptionWithSlowLockThreshold`，默认 100ms）计 `nest.handler.lock_hold.slow.total` 并告警——`DurabilityPipelined` 灰度对象的选择依据。
- `cmd/glsvet`：静态检查器，扫描 `go` 语句内对 goroutine 绑定 API（RecordUndo/CurrentRollbackTx/fctx.CurrentContext 等）的调用；已接入本仓库 CI。
- `NEST_PIPELINED_COMMIT.md` §12：pipelined 灰度扩大到默认提交档的四步路线（含量化门槛与回退开关）。
- `nest`：实例作用域 handler 注册 `(*NestMgr).RegisterHandlerWithMeta`/`MustRegisterHandlerWithMeta`（Start 前有效；实例优先、全局注册表兜底）——测试与多引擎进程不再共享包级 handler 表。
- `saga`：`NewEngine` 的配置拒绝逐条给出具体字段、实际值与被违反的预算计算式（原先 8 类错误共用一句 "unsafe engine limits"）。

### Fixed
- `nest/ticker`：tick 回调改为每 tick 读取实时注册表（按注册顺序执行）——原先 `NewTicker` 做构造期快照，引擎启动后注册的回调**静默不执行**，且执行顺序来自 map 迭代（跨进程不定）。
- `syncstream/file_journal`：`Record` 从"每条 open+fsync+close"改为常驻句柄 + leader 合批组提交——"返回即持久"语义不变，fsync 次数从每条降为每批；generation 轮转时释放句柄。

## [1.6.2] - 2026-08

- 修复 pipelined 完成泵：降级路径改为按实体完成链（链序 = LSN 序），三条路径统一等待前驱——降级只牺牲延迟不牺牲同实体完成顺序；submit/stop TOCTOU 加固；stop 超时不再泄漏池。
- v1.5.0–v1.6.x 主线：实体锁由自旋改停车信号量、`DurabilityPipelined` 两阶段提交（锁内仅 append、fsync 锁外、外化闸门）、checkpoint FlushAll 唤醒修复、saga Incarnation 折入 CommandID、bus/worker/sync 竞态修复等，详见 `NEST_PIPELINED_COMMIT.md` 与 git 历史。
