# CellWorld

CellWorld 把一张大地图切成固定网格，每个格（**Cell**）交给一个进程执行。玩家和 NPC 走到哪一格，就由那一格的进程推进。跨过格边界时写权限交接给新格，客户端不用切场景。一张地图大到单个进程承载不了时用它。

它是 Scene 的一种运行模式。业务修改照常经过 Nest 和 DAO，客户端同步照常走 EntitySync 和 Interest。

这个包只有算法和协议。进程装配在 [cellworld 模块](../../modules/cellworld/README.md)，完整的 Entity、DAO 和业务接线在 [game-demo](../../demo/README.md)。接入时复用它们，不要另写一套授权、迁移、恢复或客户端协议。

## 接入

给已有工程装模块：

```sh
roost module add cellworld
```

新工程可以直接生成一个带标准登录、一个 Base 和两个 Cell 的最小工程：

```sh
roost project new explorer -module example.com/explorer -template game -recipe cellworld
```

装配步骤和 PlayerDao 要声明的字段见[模块 README](../../modules/cellworld/README.md)。以 game-demo 为例，分区相关的代码在工程里的位置如下，“来源”一列说明它是模块装进来的，还是 game-demo 自己写的：

| 路径 | 来源 | 职责 |
| --- | --- | --- |
| `game/modules/cellworldhost` | 模块 | 通用 Runtime，App、Redis、NATS 的装配，稳定出生 ID，Node 安装点，DAO 与 Actor / Base 状态的映射，格心跳登记，死亡回执 |
| `game/entities/cell_player`、`db/def/cell_player.go`、`db/def/cellworld.go` | 模块 | 玩家在格上的 CellPlayer 实体与 DAO，分区状态的嵌套类型，Player 上的 `CellworldBase`（恢复快照与死亡回执） |
| `game/managers/cellworld_host.go` | 模块 | 托管 Node 协程的 manager。它发布 Host，服务把心跳装好后经 `Runtime.Start` 把 Runtime 交给它，停机时兜底排空 |
| `game/entities/player/cell_base.go` | demo | Player 的 BasePlayer 实现、战斗面板（从属性取值）和队伍副本 |
| `internal/service/game/partition.go` | demo | 心跳、镜像、Scene 与服务生命周期 |
| `cmd/loadtest` | demo | Robot：正式登录、PB 移动请求、EntitySync 解码与统计 |

## 对象和归属

三个术语贯穿全文：

- **Base**：Player 实体所在的 game 进程。Player 不迁移，Base 把输入和攻击转发给玩家当前所在的格，再把格发回的视野交给客户端。
- **Real**：实体在所属格里的那一份，是唯一能写的。
- **Ghost**：Real 靠近边界时留在邻格的只读副本。

一个进程可以同时是 Base 和一个 Cell。

| 对象 | 谁说了算，怎么保存 |
| --- | --- |
| Player | 静态归属的 Base 上的持久 Entity。保存养成、入场计数、回写快照、死亡奖励回执 |
| CellPlayer / Monster | 当前 Cell 上的临时 Entity。状态写 DAO，参与回滚。位置、速度、HP、面板、Recovery 随交接（Offer）带到新格 |
| Scene.Region | 当前 Cell 的区域索引，只在 Scene 的 Nest 锁内读写 |
| OwnerRecord | 共享 Redis 上的 CAS 记录，是写权限的权威。记录唯一写者的 Grant、单调递增的 Epoch、入场高水位、死亡与出生状态，不设 TTL |
| Ghost / Sync mirror | 可以重建的只读副本。不执行战斗，不授予写权限，不覆盖权威数据 |

事务边界按下面的规则走：

- Actor 的心跳只锁自己。提交后产生的 ActorReport 交给 Scene 的 handler 汇总。
- 多实体请求按 Nest 的锁序，Scene 在前，Actor 在后。
- 报告只能更新已有的区域记录。晚到的报告不会让已经退出的对象复活。
- Mirror、Interest、外发消息和观察 Hook 都在事务提交后生效，回滚时不发布。

DAO 字段的 `persist` 和 `sync` 各自默认开启。Player 上的授权、回执、Recovery 这类私有字段要显式写 `nosync`，Actor 的临时内部字段写 `nopersist,nosync`。写法见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)。

## 写权限和跨格迁移

Cell 进程要绑定 App singleton 本次启动的 incarnation 和 `SingletonLease.Check`。OwnerRecord 里的 **Grant**（一次写授权）带着实体 ID、Epoch、SID 和 incarnation。只有确认拿到当前 Grant 的实例才能成为 Real。

1. 入场先创建 Pending。它占容量，但不参与模拟。授权 I/O 在有界的 worker 队列里执行，返回后回到 Nest 核对请求和实例身份，通过了才激活成 Real。
2. 实体越过本格的迟滞带后，旧 Actor 在 Nest 里冻结（Frozen）。随后在锁外用 CAS 冻结共享 Grant，再向目标格发 Offer。目标格确认共享授权和旧 incarnation 还活着，用 CAS 接手并激活。
3. 旧格按确认结论退役旧 Grant。迟到的接受、拒绝、退出或 I/O 回调改不了新 Grant。冻结超时后旧格不会自行恢复写权。
4. 存储或存活查询的结果未知时，实体保持 Pending / Frozen / Dying，不会因为超时就推断另一个写者已死。心跳按有限间隔继续办理。队列满时返回背压并计数。
5. 共享记录显示另一个 Grant 已经接手时，本地旧实例退出。死亡记录冲突时只清理与旧 Grant 匹配的实例，不会卸载新建的实例。
6. 已持有授权的实例认领被拒时（例如同进程现存的 Real 被新的 Entry 接管），先按自己的 Grant 退役，再销毁。这样共享记录不会指向一个不存在的写者。

### 租约失效

租约守卫在业务入口、准备、提交和外发四处检查。本地安全窗口一过期，Node 就报告失锁，并且不可恢复：迟到的续租成功不能让旧进程复活，长暂停恢复后同样拒绝工作。

这项保护依赖两个前提：Redis 上的权威记录不丢，singleton 和业务用的是同一个身份。

### 入场计数

Player 每次入场，先在一笔独立的 strict 事务里把入场计数加一并持久到 WAL，然后才发 Enter。计数不取自墙钟。看门狗重试时复用同一个计数。

格只接受与当前 Base 和 Entry 相符的 Input、Attack、Leave。移动和续租不走 strict，不增加 fsync。

当玩家在节点保留会话准入水位（`BaseState.Session.Admission != 0`，包括仍在场且化身相同以及正式离场后保留高水位）时，不带连接身份的 `Node.Enter` / `Node.EnsureEntered` 均返回 `cellworld.ErrSessionRequired`。带连接进场、重入或重试须调用 `Node.AdmitSession` 携带连接身份（`BaseSession`），仅查询路由状态使用 `Node.BaseStateOf`。配合 `entitysync.EpochTransport` / `PushEpoch` 按 epoch 校验当前连接归属，新场景同步帧只投递给当前进场的连接，保留旧连接上的其他业务不受影响。

## 心跳、移动和视野

`Period` 缺省 50ms（20Hz）。心跳迟到时不会集中补跑。Actor 按这一拍实际经过的时间 `Beat.Elapsed`（受驱动上限约束）积分，并按 Period 分步检查地面和交接。

位置带一个千分位的整数余量，低速移动不会丢位移。速度变化、心跳换档和交接时保留余量，碰撞或撞到世界边缘时清掉相应的余量。新入场从整数位置开始。

### 内容版本

静止的对象不会因为心跳推进内容版本。移动、伤害、面板变化和显式的 Recovery 修改才推进 `(Epoch, Seq)`。

Ghost 按心跳频率发送独立的续活脉冲，静止时是一条空字段增量。Base 接受新视野的 Tick 后，对版本没变的对象调用 `Mirrors.Touch`，不重新打包客户端内容。旧版本、已删除或已关闭的对象不能靠 Touch 复活。

### 半径约束

设 GhostBand 为 G，交接迟滞为 H，视野半径为 R，NPC 唤醒半径为 W。配置必须满足：

- `R + H ≤ G`
- `W + H ≤ G`
- R 要覆盖 Base AOI 的最大离开半径

Ghost 只覆盖邻格的边界带。客户端最终看见什么，由 Base 的 Interest 决定。

### NPC 降档

配置 `IdlePeriod` 后，附近没有玩家并持续 `IdleAfter` 的 NPC 降到慢档心跳，有玩家靠近时立即升回快档。Frozen 的实体用快档走完协议。慢档 NPC 的 Ghost 过期时间会加上 IdlePeriod。

### 地面规则

`Surface` 钩子提供地面高度、阻挡和减速规则，用法见[地形说明](../terrain/README.md)。

## 保存和恢复战斗状态

`RecoveryState` 保存 Buff 和冷却，最多 128 条（`MaxRecoveryEntries`）。每条用业务 Key 标识，到期时间是绝对的 UTC UnixMilli。

在 Actor 的 handler 里调用 `Node.SetRecovery` 写入。它会验证、复制并写进 DAO。交接和回写都带着这份快照。重新加载时按当前时间剔除过期项，停机期间时间照常流逝，不会把停机时长补回剩余时长。Buff 的叠加和属性计算由业务自己做。

位置、HP 和 Recovery 定时回写 Player，缺省每 5s 一次（`WritebackEvery`）。

### 更新战斗面板

养成数据留在 Base。Base 调用 `UpdatePanel` 把带版本的战斗面板发给 Real，没收到确认时按同一序号重发。最大 HP 变大不会自动回血，变小时当前 HP 被夹到新上限。

### 队伍视野

跨 Base 的队伍视野通过 `GroupView` 和成员快照实现。成员表仍由业务的 Team 管理。Base 会周期回源重读成员表，兜住丢失的变化通知。失联成员超过三个快照周期后从面板移除。

## 攻击和死亡结算

### 跨格攻击

伤害数值由攻击者所在的 Cell 定下，再转发给目标当前的 owner。随机生成的 HitID 在重传中保持不变。业务 PB 里的 AttackID 用来关联异步结果。重新调用一次 Attack 就是一次新的攻击。

目标身上有一张临时去重表，有时间窗口和容量上限。交接时 Offer 带的是去重记录的剩余时长，接收方按自己的系统时钟重建期限，机器之间的时钟差不会造成重复伤害。

客户端带请求号重试攻击的规则见 [ATTACK-REQUESTS.md](ATTACK-REQUESTS.md)。

### 死亡结算

致死的一击让目标先进入 Dying，然后按下面的顺序结算：

1. 把 DeathIntent 写进可扫描的索引，再用 CAS 把死亡事实写进目标的 OwnerRecord。这一步确认之前不报告结算成功。
2. 任何一个 Cell 都可以扫描待结算的事实并重投。获奖 Player 在一笔 strict 事务里同时执行 `SettleDeath` 和写入目标 Life 高水位回执。回滚时两者一起撤销，重复的事实不会重复发奖。
3. 只有回执已提交的确认，才允许 NPC 的出生槽进入复活流程。确认丢了可以重试。业务回调报错时保持待结算。
4. 回执确认后，尸体是一个静止对象。它不再周期读共享记录，不推进内容版本，也不重发伤害结论。攻击方丢了结论时，按同一个 HitID 重发会得到重复的 Applied。之后的 Leave 或租约到期只做一次收尾并退役。

在 `NodeConfig.SettleDeath` 里发奖：调用钱包、背包这类组件，修改同一个 Player 的 DAO。回调里不能做网络 I/O，不能另开事务。不要在观察 Hook 里发奖。`SettleDeath` 为 nil 时只记录幂等回执，不发任何资产。

game-demo 在这个回调里给击杀 NPC 的玩家加 1 金币，和回执在同一笔 strict 事务里。它只是示例，不规定掉落表。

### 玩家死亡

回执确认之前，格不接受这个玩家的新 Entry。现存的 Real 退役授权，Base 收到拒绝后由看门狗重试。确认之后的入场以 HP 0 装入。死亡玩家 Leave 留下的关闭标记只属于那一次 Entry，新 Entry 接管时清除。

## NPC 出生

`SpawnBook.Reserve` 按 home SID 和稳定的出生 Key 分配持久序号。模块的 `cellworldhost.SpawnID` 把序号映射到业务保留的静态 ID 段：

```text
Static | home<<34 | 1<<33 | seq
```

第 33 位是出生号标记。同一个 sid 下按 `sid<<34` 编码的运行期号只能用第 0～32 位。

数量、规格、Generation、LastDeath、RespawnAt 都能恢复，不依赖进程内的随机号或启动时间。

出生槽只管数量配额。NPC 走到别的格，原格不会补刷。原格的巡检会查共享授权，再决定怎么办：

| 共享授权的状态 | 巡检的动作 |
| --- | --- |
| 实体在别的 Cell 上还活着 | 等待 |
| 持有者是否存活未知 | 拒绝 |
| 死亡事实已确认，并且到了绝对复活时间 | 推进下一代 Life |

owner 可能在死亡确认之后、退役之前崩溃。这时巡检先核实旧进程已死，再代为关闭记录。owner 还活着或存活未知时，巡检不动这条记录。

核实旧进程是否已死的做法和认领相同：存活查询在 CAS 之外做，CAS 里核对整份记录没有变。每一步 CAS 都核对上一代，多个巡检者不会重复占同一个槽。

## 内部复制与出站

进程之间的内部协议是 MessagePack，当前版本 13（`WireVersion`），和客户端的 PB / EntitySync 是两套。

### 增量复制

Ghost 和 Witness（格算出来、发给 Base 的每个观察者的视野）传全量或带字段 mask 的增量，零值变化也能表达。接收方严格匹配 BaseVersion。

- Witness 的成员表传 add / remove。发往同一个 Base 的观察者共享实体编码，缺省最多 16 个观察者一批（`WitnessBatch`）。
- Cell 按观察者所在的刷新区块排序后合批，区块边长是 2R，相邻的观察者进同一条消息。
- 每个观察者的成员表至少每 `ReplicaRefresh` 发一次全量，并连带成员状态的全量。同一区块的观察者按区块相位对齐刷新。被强制全量的对象在一条消息里只编码一次。
- 消息按完整的观察者或实体拆分，不会在任意字节处切断。

出现缺口时只拒绝解不出来的部分：

- 增量对不上的对象从接收缓存里删掉。引用它的视野不交付，但成员表照常推进。
- 成员表对不上的观察者不交付。
- 接收方只请求发送方忘掉这些对象和观察者的基线（`replicaReset`）。同一个对象或观察者每个刷新窗口最多请求一次。一次丢包不会让整个对端退回全量。

接收缓存有上限，可以丢弃，不是权威数据。

### 收件主题

| 发件进程 | 主题 | 函数 |
| --- | --- | --- |
| 托管格的进程 | `roost.cellworld.<world>.<to>.c.<from>` | `SubjectFromCell` |
| 只托管玩家的进程 | `roost.cellworld.<world>.<to>.b` | `SubjectFromBase` |

每个进程对 Grid 里的每个格各订一个来源主题，再订一个共用主题。订阅在 Run 开始时一次订齐，`CloseIngress` 或 Run 结束时全部退掉。固定分区下格的集合不变。格换了进程（同 sid、新 incarnation）主题也不变，不用重订。

同一个订阅的回调按序串行，不同订阅之间并发。结果是：

- 同一来源格的消息按发布顺序解码，增量不会因为并行乱序变成缺口。
- 不同来源格的 Ghost / Witness 解码和按观察者展开是并行的，一个慢来源不会挡住别的来源。
- 同一来源格发给同一 Base 的消息仍在一个回调里串行，单个热点格的展开上限不变。

展开时读写的共享状态只有接收复制缓存。它按来源格分片，每片一把锁，总量上限是全部来源合计。来源主题上 From 不是那一格的消息、共用主题上 From 冒充格的消息，都按坏消息丢弃。

### 出站队列

出站分成本地调度、控制网络、状态网络和销毁处理四路。慢网络或慢销毁不会卡住本地事实的提交。

- 控制消息有界重试，缺省最多 3 次。次数用完后计数，剩下的交给业务协议自己的重试和超时状态机。
- 状态队列保存完整对象，按目标、种类和对象合并，真正发送时才计算增量。同版本的删除优先。更新不改变排队位置。

### 借用通道发自己的消息

别的模块可以用 `Node.SendExt` 复用这条内网通道，收件方在 `NodeConfig.Ext` 里按命名空间登记处理器。队列满时 `SendExt` 返回 false。丢包、重复和乱序由扩展协议自己处理。传输回调必须快速返回。

## 停机

按这个顺序停：

1. 关闭业务准入。
2. 停出生巡检。
3. 调用 `Node.Drain(ctx)`，等事务、授权 I/O、销毁和出站全部完成。
4. 停 Node。
5. 释放实体和 Mods。

`Drain` 超时后，依赖和待办的责任都还在。换一个新的 ctx 再调一次，直到成功。调用过一次 Stop 不等于已经停好。

## 配置

下面是 `NodeConfig` 里和容量有关的字段，零值取缺省值。其余字段和缺省值见 `node.go` 里 `NodeConfig` 的注释。

| 字段 | 缺省 | 含义 |
| --- | --- | --- |
| `Period` | 50ms | 角色与区域心跳的周期 |
| `IdlePeriod` | 不降档 | 附近没有玩家的 NPC 的心跳档位 |
| `IdleAfter` | 2s | NPC 附近连续多久没有玩家才降档 |
| `WritebackEvery` | 5s | CellPlayer 定时回写 Player 的间隔 |
| `OwnershipWorkers` | 8 | 授权存储 I/O 的 worker 数。这个池只做授权 I/O，不执行 Entity 业务 |
| `OwnershipQueue` | 1024 | 授权 I/O 队列长度 |
| `OwnershipTimeout` | 2s | 单次授权 I/O 的超时 |
| `ControlQueue` | 4096 | 控制消息队列长度 |
| `PublishAttempts` | 3 | 传输报错时的最多尝试次数。用完后由协议负责最终收尾 |
| `DestroyWorkers` | 4 | 销毁 worker 数，销毁和网络互不阻塞 |
| `DestroyQueue` | 1024 | 销毁队列长度 |
| `ReplicaCacheSize` | 131072 | 增量复制缓存的容量。接收端是全部来源格合计 |
| `WitnessBatch` | 16 | 发往同一个 Base 的一条消息里最多合并的观察者数 |
| `ReplicaRefresh` | 250ms | 自包含全量的发送间隔，用来修复缺口 |
| `MaxWireBytes` | 512KiB | 单条消息的硬上限，超过就拒绝 |
| `MaxDeathReceipts` | 20000 | 每个 Player 保存的死亡回执目标数。满了拒绝新目标，不会静默丢弃 |
| `MaxViewEntities` | 256 | 一个观察者的视野里最多的对象数，超过就截断 |
| `MaxReals` | 50000 | 单个 Cell 的准入上限。它是保护阈值，不是实测能承载的数量 |

## 诊断

`Node.Stats()` 返回计数快照，可以并发读取。game-demo 的 GM 命令 `gm.cellworld.stats` 返回 Node 计数、mirror、角色数和区域快照。

先看这几组计数：

| 计数 | 关注什么 |
| --- | --- |
| `OwnershipErrors` / `OwnershipQueueFull` | 授权存储出错或结果未知，授权队列满 |
| `ReplicaGaps` / `DecodeErrors` | 增量复制的缺口和解码失败 |
| `OutboxDrops` / `ControlExhausted` | 出站队列满而丢弃，控制消息重试次数用完 |
| `QueueAgeMaxNS` / `OutboundPending` | 出站最大排队时间和当前待发数量 |
| `Reenters` / `LeaseExpired` | Base 重新入场，CellPlayer 租约到期离场 |
| `DeathErrors` / `SpawnErrors` | 死亡结算和出生巡检出错 |

这些是累计的诊断计数。判断当前有没有故障，要看一段时间窗口里的增量，再结合当前的队列长度。累计值不是零不说明现在有问题。它们也不是资产流水。

排查时按下面的做法：

- 存储断连时，实体会停在 Pending / Frozen / Dying。先恢复权威存储和本次进程身份。
- 遇到慢消费者，先分清是 Cell 计算、Base 解码与 AOI、网络，还是接收端积压。直接加大队列只会把问题盖住。

## 测试

跑包内测试：

```sh
GOWORK=off go test -race -count=1 -timeout 10m ./framework/app ./framework/sync/entitysync/policy ./gameplay/cellworld
```

容量测量在本机起多个进程，用真实的 App、Redis、NATS，客户端传输和持久提交用替身：

```sh
ROOST_CELLWORLD_PERF=1 ROOST_CELLWORLD_PERF_COUNT=1000 ROOST_CELLWORLD_PERF_NPCS=2250 \
  ROOST_CELLWORLD_PERF_ACTIVE=5 ROOST_CELLWORLD_PERF_SECONDS=60 \
  GOWORK=off go test ./gameplay/cellworld -run '^TestCellWorldMeasure$' -count=1 -timeout 5m -v
```

| 变量 | 含义 |
| --- | --- |
| `ROOST_CELLWORLD_PERF_COUNT` | 玩家数，缺省 1000 |
| `ROOST_CELLWORLD_PERF_NPCS` | 每个 Cell 的 NPC 数，一共 4 个 Cell |
| `ROOST_CELLWORLD_PERF_ACTIVE` | 运动实体的百分比，1 到 100 |
| `ROOST_CELLWORLD_PERF_PLAYERS` | `cell` 测热点，`spread` 是分散，缺省 `spread` |
| `ROOST_CELLWORLD_PERF_SECONDS` | 测量时长，秒 |

GOMAXPROCS 沿用环境，不强制限制。测量时不要同时跑 race 测试、编译这类重负载。测量范围和结果见[容量与验收](../../docs/performance/cellworld.md)。

真实账号、TCP、存储和进程重启用 `scripts/test-seamless-demo.sh`。它只使用调用方给的私有依赖实例，参数说明在脚本开头。和容量有关的开关：

| 变量 | 作用 |
| --- | --- |
| `ROOST_SEAMLESS_ROBOTS=1000` | 故障演练后追加的 Robot 数量 |
| `ROOST_SEAMLESS_ROBOT_ONLY=1` | 跳过故障演练，只跑 Robot |
| `ROOST_SEAMLESS_CAPACITY=1` | 创建 9000 个 NPC，Robot 先用 30s 的正式移动预热、把位置分散开。必须和 `ROOST_SEAMLESS_ROBOT_ONLY=1` 一起用，不能和 `ROOST_SEAMLESS_TERRAIN=1` 一起用 |

`ROOST_SEAMLESS_CAPACITY=1` 加 1000 个 Robot，总共是 10000 个 Actor。普通故障演练不开这个配置。

生成工程里的 Robot（`cmd/loadtest`）跑分区场景用这些参数：

```text
-scenario cellworld -count 1000 -cellworld-duration 15m -cellworld-active 5 -max-p95 1020
```

Robot 输出 PB 请求 ACK 的 P99、实际请求数、错误数、Sync 帧数与字节数、可见对象数。

生成工程的 `TestCellDeathRewardAndRecoverySurviveFileWAL` 覆盖 strict 回执、钱包和 Recovery 在文件 WAL 重开后的恢复。

## 限制

- 网格是固定的，一个进程最多托管一个 Cell。不能动态拆格，刷怪规则也不能在运行中改。
- 跨多个目标的伤害和奖励不是一笔跨 Cell 的原子事务，每个目标的死亡各自结算。
- 包里没有玩家复活和掉落规则。玩家死亡后重新登录不会自动复活，新的 Entry 也不会恢复 HP，复活要由业务自己写。
- 这里的测试没有覆盖 Linux、跨机部署和生产 Redis HA。上线前要在目标环境自己跑。
- 文件 WAL 的恢复测试不包含 Mongo 投影。Mongo 这一段要单独验证。
- 定时回写的 5s 是发送周期，不是数据丢失的上限。网络、队列、WAL 和异步的 Mongo 投影都会拉长恢复距离。需要更强保证的业务动作，要自己定义持久提交的边界。
- 写权限依赖 Redis 上的 OwnerRecord。不要手动删除授权键来让旧写者继续运行。Redis 数据丢失后不能按普通重启处理，要停写，再按完整备份和业务恢复方案处理。
- 租约守卫保证不了网络 Publish 和进程物理暂停之间的原子性。
- 静态 Player 跨机迁移以已落库的数据为准。旧 checkpoint 或丢失了 WAL 的数据不能越过共享的入场高水位。
- 视野里的对象超过 `MaxViewEntities` 时，按距离取最近的并标记 `Truncated`。这时客户端拿到的不是范围内的全部对象。
- NPC 降档只改变移动心跳，不负责 AI 调度。
- 同一目标的非致死攻击去重表有窗口和容量上限。表满时拒绝新伤害，不会淘汰仍然有效的记录。它不支持无限期的历史重放。
- Base 发出的攻击请求在目标首次解析之前还没有绑定 Life，不能把它当作永久的资产命令。
- 死亡索引没有 TTL，按桶有容量上限。满了会拒绝新的写入，已有的资产事实不会被丢掉。Player 的死亡回执超过 `MaxDeathReceipts` 也会拒绝新目标。回执不能直接清空，要先设计好业务生命周期或归档。
- 重启时必须提供相同的出生目录。删除、改名或修改已有槽的规格会被拒绝，要先离线处理旧槽。
- 内部协议不兼容旧版本，新旧节点不能混跑。升级时先停旧节点。PlayerDao 的 schema 变了，同样要按当前 schema 重建或离线迁移。
- `Ext` 处理器和 `PlayerEntity` 会被不同来源的订阅并发调用，必须并发安全。
- 主题名只是路由，不是身份认证。NATS 的 Subject 级 ACL 和部署网络隔离由运维配置。
- Robot 报告的 ACK 延迟是请求应答的延迟，不是客户端收到状态的延迟。
