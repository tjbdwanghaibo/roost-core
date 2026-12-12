# Changelog

本文件记录已发行版本基线和待发布版本的变更；完整提交历史请查阅 Git。

## [Unreleased]

- **生成物要求的最低 core 提到 v1.65.0**（2026-12-13）：生成器与生成物没有新要求，随发版提高，避免下限落后于最新版时装完模块再 sync 升 go.mod。`framework-compat` 的 minimum 组合同步钉到 v1.65.0。

## [v1.65.0] - 2026-12-13

- **FC1 全房下行额度占满时断开积压最多的成员**（2026-12-12）：之前碰上额度的连接直接按慢消费者断开，它自己的队列可能是空的，几个卡住的成员能让健康成员一起掉线。现在先让同房里还没写出的积压比它多的最大持有者让位，普通会话断开并丢掉积压，DL1 `session` 会话停掉 FC 流后按慢消费者断开；腾出额度后这一帧照常入队，没人比它积压得多时才断开它自己。见 [可选 Relay 房间时钟 FC1](docs/networking/relay-optional-frame-sync.md)。
- **`ForInbox` 回信订阅溢出后可以重建**（2026-12-12）：回信订阅积压超过 4096 条或 16 MiB 后句柄永久失败，以前之后同一前缀的请求一直报错，account 的 `live` 在线数到重启前都是未知。现在再按同一前缀调用 `ForInbox` 会退订旧订阅并重建，`live` 在线数从下一次查询起恢复；Gate 在装配时取一次句柄，仍按 fail-stop 处理。见 [Gateway 实现](docs/networking/gateway-implementation.md#74-共享-nats-的回信订阅)。
- **战报分页回放 `gameplay/battlereport`，自走棋与卡牌 RPG 夹具产出终局战报**（2026-12-12）：`battlereport.New` 校验不可变报告，按报告 ID + 内容摘要辨认版本，`Page` / `Snapshot` 只在完整逻辑步边界分页和设检查点，可见事件上限由服务端传入。自走棋对阵演算和卡牌 RPG 自动推进的生成夹具输出战报，场景数分别为 15 和 19。`examples/genrecheck` 新增网页回放、MMORPG 范围团战和 MOBA DS 十席基线，`scripts/test-genre-priorities.sh` 一键复跑。见 [两类玩法基线](examples/genrecheck/README.md)。
- **Jolt 龙场可以作为 `physicsroom` 玩法联机运行**（2026-12-12）：`scripts/jolt/dungeon-host physicsroom` 把基础龙场登记为 `jolt-dragon`，复用 Rooms RPC、固定 owner、冻结名单席位和 Game 回推，HTTP 试玩不变。`scripts/test-jolt-room-recovery.sh` 在私有 Mongo、NATS、etcd 上验证业务 Room 冷恢复后找回原房主、席位和 Jolt 世界。手动练习改用 `encounter.play.json`，单人结束后按 R 重开。见 [Jolt 接入同一套 Rooms](docs/services/jolt-rooms.md)。
- **生成物要求的最低 core 提到 v1.64.0**（2026-12-12）：声明会话路由的协议生成代码 import v1.64.0 新增的 `client/wire/sessroute`，实体标记的新写法（`id=` 必写、Kind 常量由生成器写）v1.63.0 的 CLI 不认。`framework-compat` 的 minimum 组合同步钉到 v1.64.0。

## [v1.64.0] - 2026-12-12

- **区服目录改存 etcd，动态入口随实例租约（新部署）**：区服卡、清单索引、合服别名与运营标签写入 etcd 无租约键；Game 上报的 TCP / WS 入口写入带租约的键并带每次启动独有的 owner，正常停机按 owner 撤销，旧实例迟到的撤销摘不掉新入口。account owner 现在必须同时有 redis、etcd、nats。**不导入旧 Redis 区服与心跳数据，新旧版本不能共用 `account.key_prefix`。** 见 [区服状态运维手册](docs/operations/server-state-storage.md)。
- **人数统计与按人数导量**：`Accounts.QueryPopulation` 给出游戏注册数、绑定服已建角数、承载服在线数，每项单独标明是否已知。`portal.population_mode` 选 `periodic`（缺省）或 `live`，`portal.recommendation` 选 `newest`（缺省）/ `least_online` / `fewest_registered_roles`，`portal.crowded_online_threshold` 为正时派生 `crowded` 标签；周期快照按 `account.population_refresh_interval`（缺省 30s）刷新，超过 3 倍间隔视为未知。`portal_rules.go` 归工程所有，已生成的工程要自己补 `recommendBy`。见 [portal 模块](modules/portal/README.md)。
- **在线人数按承载服去重 PlayerID，区分 0 与未知**：上报的 `load` 改为已激活连接的去重 PlayerID 数，新增 `load_known`；没有计数能力或没有样本时为未知，地址和标签照常返回。见 [login 模块](modules/login/README.md)。
- **accountctl：`-config`、etcd 连接、运营标签、开服日与人数命令**：推荐 `-config configs/service/config.account.yaml`，与 account 共用连接和 `_env` 凭据；新增 `-etcd-endpoints` / `-etcd-username` / `-etcd-password` / `-redis-username` / `-timeout`、`upsert-server -tags` 与 `-first-opened-at`，以及 `population`、`refresh-population`、`rebuild-population -writers-stopped`。首次开服日按 `time.business_timezone` 归到当天零点存为 `first_opened_at_unix`，同日可重放、跨日拒绝；目前只能经 accountctl 和 Accounts 的 `GetServer` / `ListServers` 读到。`population -mode live` 在 NATS 不可达时在线数报未知，其余照常，命令在 `-timeout` 内结束。见 [login 模块](modules/login/README.md)、[区服状态运维手册](docs/operations/server-state-storage.md)。
- **NATS 首次连接在 30 秒内重试**：首连遇网络错误、无可用节点或对端在握手完成前关闭连接时每 500ms 重试，窗口 30s；鉴权与协议错误仍立即返回。服务启动与离线工具在 NATS 不可达时最多等约 30s。有界订阅丢消息时，`PendingLimits.OnError` 收到的错误同时满足 `errors.Is(err, nats.ErrSubscriptionDropped)` 与驱动原始错误。见 [NATS 驱动](infra/network/nats/driver/README.md)。
- **Relay 普通房可选定向短头 SH1**：服务端 `relay.short_header: true` 且客户端显式开启后，同一连接在 Welcome 后用控制帧 88 / 73 协商，非零槽位的定向小帧改用 4–14 B 短头（64 B 正文 80→68 B）。按连接、按方向各自决定，未开启的客户端可同房；控制帧、广播和 DL1 仍用 RS 头。Go、C#、TS 都支持。见 [房主中转与成员定向中继](docs/networking/relay-routing-modes.md)。
- **Relay 房间数改为按 etcd 租约隔离的 Redis 样本（升级须知）**：Relay 每秒把房间数写入 TTL 3s 的 Redis 键，etcd 广播不再带 `rooms`；Lobby 建房时在合格实例里取样本最少者，缺样本不撤资格。**relay 进程新增 Redis 依赖**，须与 Lobby 同库、同发现前缀；`roost add relay` 已为 Relay 装配 Redis，doctor 新增 `lobby-relay:load-store`，手写装配要自己补 Redis Mod。见 [Lobby §5.1](docs/networking/lobby.md)、[Relay](docs/networking/relay.md)。
- **可选 Relay 房间时钟 FC1**：`relay.frame_policies` 登记 30 / 60 Hz 与输入、latest 消息号，`lobby.games.<游戏>.modes.<玩法>.frame_policy` 按玩法启用；Relay 到点封帧，不等齐人。可用于普通房或 DL1 `session` 房，不支持 `recoverable`；目前只有 Go 与 TS SDK。见 [可选房间时钟 FC1](docs/networking/relay-optional-frame-sync.md)、[Lobby 手册](docs/networking/lobby.md)。
- **可信 Game 经 Lobby 开固定名单托管房**：`*Lobby.Service` 的 `OpenManaged / ManagedTicket / EndManaged` 按服务端计划开房、给名单里的人发票、结束时等原 Relay 回执；房间不进公共列表，到绝对期限由 Relay 关房。需至少一个 Relay 设 `relay.managed_rooms: true`；只有同进程 Go 入口，不支持 DL1 与 FC1 玩法。见 [Lobby 手册 §7](docs/networking/lobby.md#7-托管房可信服务开的固定名单房间)。
- **独立 Gate 的 Game 下行改为单向有序投递**：新 Gate 在 Bind 时提议，新 Game 接受后单向发布、不再逐包等准入回执；Gate 按连续序号和续期带回的发布水位检测缺口与丢尾，超过 `outbound.max_age` 仍未补齐就断开。任一端是旧版时保持逐包回执，内部协议版本仍为 3。outbound 订阅丢消息不再摘掉整个 Gate，只计 `outbound_slow_consumer`。见 [独立 Gate 实现契约](docs/networking/gateway-implementation.md#46-单向下行与丢尾检测)。
- **Gate 会话路由与协议声明**：`//roost:protocol session_route=<组>/vN owner=<角色> first_frame=full` 加 `//roost:msg phase= format= min_body= max_body=` 声明玩家连接与受信进程之间的路由帧；生成 `msgid.FreezeSessionRoutes()`，manifest 带 `session_route`，C# / TS 输出摘要常量，升级时不许改已分配的号。Gate 侧 `InstallRoute / RevokeRoute / DeliverRoute` 经 `wiring/gate.Options.Routes` 手工装配，`roost add gate` 生成的 Gate 不带。见 [会话路由协议](codegen/docs/TAGS.zh-CN.md#会话路由协议)、[会话路由](docs/networking/gateway-implementation.md#11-会话路由)。
- **room 模块支持邀请、踢人、准备与原房多局**：新增 `RoomInvite` / `RoomInvites` / `RoomAccept` / `RoomKick` / `RoomReady` / `RoomStart` / `RoomAccess` 和按玩家的收件箱实体 `RoomInbox`；房主在全员在线且已准备后开局，结束后回原房、保留房主与席位。一局的后端经 `wiring/roomrun` 接到 Relay、PhysX / Jolt 或 FPS，要在 Game 的 Mod 里用 `roomrun.Config.Build(...).Register(...)` 手工注册，未注册时 `RoomStart` 报错。已装旧版 room 的工程不会被自动改写。见 [room 模块](modules/room/README.md)、[roomrun](wiring/roomrun/README.md)。
- **物理房间支持登记玩法世界与绝对期限**：`physicsroom.Config.OpenPlay` 按 `Spec.Play` 打开 owner 本机登记的 `PlayWorld`，`Spec.Seats` 在建房时冻结，`CreateBeforeUnixMilli` / `UntilUnixMilli` 让过期重放只能取回原房；`PlayerIngress` 新增按绑定选 owner 的 `Route`、玩法输入 / 帧消息号和 `RegisterInputs`。原 PhysX 协议不变。见 [物理房间手册](docs/services/physics-room.md#玩法房间与开局期限)。
- **单区权威 FPS 房与 FPSR v1 按席复制**：`service/fpsroom` 以 60 Hz 单写者推进 `gameplay/fpsarena` 世界，即时命中最多回看 12 步，飞行弹体逐步扫掠；`gameplay/fpsrep` 每两步按席发布，可选全图全量、AOI 全量、AOI 字段增量、AOI 分档增量。支持导入关卡与导航走面，`service/fpsroom/managed` 在一个进程内托管多局（局数、记录数、授权数有上限）。只用于可靠有序连接，无持久化，进程重启不恢复世界。`infra/base/fixedstep` 是它用的固定步长时钟。见 [fpsroom](service/fpsroom/README.md)、[FPSR v1](gameplay/fpsrep/README.md)、[80 席对照](docs/performance/fps-authority-60-30.md)。
- **`wiring/fpsroute`：Game、Gate、FPS owner 之间的受信 NATS 适配**：控制走 RPC，状态帧默认单向有序发布；Gate 发现缺帧后关闭该流，要重新授权并收新基线。可选 reserved 容量档让开房先在 Gate 与 owner 预留预算；正式 `wiring/gate.GateMod` 现在把玩家 TCPServer 登记为 `access.gate.player_tcp`，可以直接交给 `fpsroute.Handlers.PlayerTCP`。本包是库，没有服务进程入口和配置键，要在业务里手工装配；`New` 拒绝连接时错误会写明是哪项要求没满足。见 [FPS 进程传输](wiring/fpsroute/README.md)。
- **地面导航：静态资产、运行时寻路与分块重烘**：`gameplay/navasset` 严格校验并加载 `roost.navmesh` v1，`Route` 返回走廊、门和贴地路点，`WalkPoint` / `WalkSegment` 供每 tick 校验；`gameplay/navmanager` 按帧固定快照，寻路与重烘各走一条有界队列，满则 `ErrBusy`；`gameplay/navbake` 经子进程调用独立构建的 `roost-navbake`（`tools/navrecast`，附 Recast/Detour v1.6.0 精简源码，zlib 许可），只重烘受影响的瓦片。`cmd/navtool` 提供 inspect / route / edit，`tools/unitynav` 是 Unity 6000.3+ 的导出包。见 [navasset](gameplay/navasset/README.md)、[navbake](gameplay/navbake/README.md)、[roost-navbake](tools/navrecast/README.md)、[unitynav](tools/unitynav/README.md)。
- **Jolt 世界与 `service/dungeon` 支持运行期删除刚体**：`RemoveBodies` 销毁一组刚体及其关联约束，其余刚体和世界时钟不变；整批先校验，任一 ID 不存在或重复就不改动。只能在两次 Tick 之间调用；校验通过后原生删除仍失败时副本按 tick 失败停机。需 `-tags jolt`。见 [Jolt 权威副本](docs/services/jolt-dungeon.md)、[service/dungeon](service/dungeon/README.md)。
- **Recast 源码移出 `vendor` 目录**：Go 打模块包时会剔除任何 `vendor/` 子目录，经 `go get` 拿到的框架里没有 Recast 源码和许可证，构建 `roost-navbake` 会缺文件。目录改名为 `tools/navrecast/third_party`，根包新增门禁禁止模块里出现 `vendor` 目录。
- **实体的 Kind 只写在标记的 `id=` 上，常量 `EntityKind<类型>` 由生成器产出**：以前一个实体的号写两处，标记上的 `id=` 和实体包里手写的常量（标记再用 `entityKind=` 指过去），生成器要读懂常量才知道号是几，两处还可能不一致。现在源码里只有标记这一处：`//roost:entity id=3 category=...`，`roost generate` 按它在 `<实体>_gen_wire.go` 里声明 `const EntityKind<类型> entity.EntityKind = 3`。
  - **不兼容**：`//roost:entity` 上的 `entityKind=` 已移除，`id=` 必须写（1～255）。已有工程升级时，每个实体删掉标记上的 `entityKind=` 和手写的 Kind 常量；常量原来不叫 `EntityKind<类型>` 的，把引用处改成这个名字。标记还带着 `entityKind=` 时生成停下并说明怎么改，手写常量没删时编译报重复声明。`//roost:mirror entityKind=...` 不变，它引用的就是生成的常量。
  - 自己定的分类在标记上直接写数字（`category=7`，生成代码里是 `entity.EntityCategory(7)`）；框架的分类常量照旧。实体包或别的包里声明的分类常量不再接受。
  - `roost id reassign <实体名> --kind <n>` 对手写实体和伴生一样用：改清单，并把标记上的 `id=` 改成新号，常量由随后的 `roost generate` 重新生成。只改分类或托管方式时先改标记，再不带 `--kind` 运行。
  - `roost id entity --entity <Name>` 按名字换算取标记上的 `id=`，与运行时注册的是同一个数。
  - `roost generate` 不再按构建目标读常量的值，“各构建目标上的 Kind 不同”“常量读不出”这两类报错随之消失。**升级后第一次 `roost generate` 会改写各实体的 `_gen_wire.go`、伴生的 `entity_declared.go` 和 `internal/registry/generated.go`，请一起提交。**见[标签手册第 4 节](codegen/docs/TAGS.zh-CN.md#4-entity装配与执行策略)。

- **新命令 `roost id rename` 与 `roost id release`，实体身份清单不再靠手改维护**：实体改名、放出一个号这两件事生成器检测不了（改了名的类型和“删一个、加一个”在源码里一样，号下面有没有数据只有人知道），所以不做检测，由人明确执行命令。
  - `roost id rename <旧名> <新名>`：实体或伴生 DAO 在源码里改名之后，把登记挪到新名字下，号不动；主实体改名时它名下伴生记着的主实体名一起改，伴生 DAO 改名时删掉旧的生成定义。以前伴生 DAO 改名会被当成新类型另分一个号，旧数据读不到且没有报错。
  - `roost id release <kind>`：放出一个没有类型在用的号，换号让出的，或登记给已经删掉的实体 / 伴生的。还有类型声明着的号不放。
  - `db/companion_manifest.json` 开头多一个 `notice` 字段，写明不要手改；`roost add entity` 的骨架注释、报错文本里原来“手工改清单”的说法都换成了这两条命令。规则汇总在[标签手册第 4 节的硬性规则](codegen/docs/TAGS.zh-CN.md#实体身份的硬性规则)。**升级后第一次 `roost generate` 会给清单加上 `notice`，请提交。**

- **实体 Kind 的归属只看清单**：`db/companion_manifest.json` 里一个号只有一个主，登记给伴生、登记给手写实体，或者是某个类型让出的；同一个号出现两次的清单不再读取。
  - `roost id reassign` 让出的旧号一律进 `retired`，并记下是谁让出的（`{"kind": 1, "owner": "BagDao"}`，只记了号的旧清单照常读）。以前源码里别处的标记写着这个号时不退役，一个过时的 `id=` 就能让旧号空出来，分给下一个新类型。
  - 换号先确认标记所在的文件写得了，再原子替换清单，最后改标记。文件写不了时什么都不改；清单写完而标记没写完时，`roost generate` 和 `roost id check` 会指出来，再跑同一条命令补完。换了号还没重新生成时，`roost id check` 与 `roost project doctor` 指出接线文件里的常量还是旧号。
  - 身份登记的范围从 `game/entities/<包>` 扩到 `game` 下全部 `//roost:entity`，与生成注册的范围一致；没登记的实体、标记上的号与登记不同的实体不生成接线。见 [DAO 声明的伴生](docs/core/dao-entity-relations.md)。

- **`-template game` 的 Player 放进 Player 档，World 放进 World 档**：以前两个骨架都是 Other。分类是 EntityID 的低两位，登记后要改只能跑 `roost id reassign`，所以模板一开始就按用途定：World 先于 Player 取锁，伴生实体和其余 Other 档的实体排在 Player 之后。新建工程里 Player 的 EntityID 低两位从 1 变成 0，World 从 1 变成 2；已有工程不受影响，它们的登记保持原样。按 Other 档取 Player 的代码（例如 `access.Get(ctx, id, entity.EntityCategoryOther)`）在新工程里要写 `entity.EntityCategoryPlayer`。标记写法见 [TAGS §4](codegen/docs/TAGS.zh-CN.md)。

- **实体的分类和托管方式登记后不能改，建实体时用 `roost add entity -category` / `-remote` 定下**：EntityID 的低两位是类型的分类（`category & 3`），最高一位是 Remote 位（`remote=managed`）。`roost generate` 把这两样和 Kind 一起登记进 `db/companion_manifest.json`（`category_bits`、`remote`），之后标记上的分类换成低两位不同的、加上或去掉 `remote=managed`、DAO 声明的伴生在 `companion` 与 `companion,remote=managed` 之间切换，`roost generate` 与 `roost id check` 都停下。分类写框架的分类常量，自己定的分类写数字；标记上不写 `category=` 的实体不再接受。生成的 registry 在启动注册完成后，再对每个登记的实体用运行时建一个 EntityID 对照，不一致不启动。`roost add entity` 新增 `-category world|player_scoped|player|other|remote` 与 `-remote managed`，骨架直接写成最终的分类；确实要改时改标记后运行 `roost id reassign <实体名>`，数据不迁移。**已有工程里建完实体又改过分类的，升级后第一次 `roost generate` 按当前声明登记，不受影响。**见[标签手册第 4 节](codegen/docs/TAGS.zh-CN.md#4-entity装配与执行策略)。
- **实体 Kind 登记后不能改**：Kind 写进每个 EntityID，是存储身份。`roost generate` 现在把工程里全部实体的 Kind 登记进 `db/companion_manifest.json`（手写实体在 `entities`，DAO 声明的伴生在 `kinds`），之后只核对、不改写。手写实体标记上的 `id=` 变了就停下，改到没人用的号上也一样；删掉的实体号不再给别的类型。**升级后第一次 `roost generate` 会改写这个文件，请提交它。**见[标签手册第 4 节](codegen/docs/TAGS.zh-CN.md#4-entity装配与执行策略)。
- **伴生的 Kind 不再被 `roost generate` 改写，换号用 `roost id reassign`**：以前伴生与主实体同号时生成器会给伴生改分一个号；主实体若是后来才改到这个号上的，旧 EntityID 就指到了主实体的类型上，新版本照常编译和启动。现在已有的号撞了就停下说明依据，清单和生成定义都不动。换号用新命令 `roost id reassign <伴生 DAO 名或实体名> [--kind <n>]`：让出的旧号记进清单的 `retired`，以后不给别的类型；用旧号建出的 EntityID 不再指向这个类型，数据不迁移。见 [DAO 声明的伴生](docs/core/dao-entity-relations.md)。
- **副本查看器（Unity）支持 64 位席位 ID**：宿主一直按 `int64` 收发角色 ID，查看器的回执、帧成员和校验原先用 32 位整数，大于 2,147,483,647 的合法 ID 读不出来。现在全部用 `long`。只在 .NET 下核对了类型和 JSON 读取，没有在 Unity Editor 里跑。
- **查看器工程重复准备**：`viewer.sh` 这一次不带资产（如 `DUNGEON_NO_ASSET=1`）时，会清掉上一次拷进工程的模型、战斗包、动作和贴图，无资产对照不再读到旧的龙。
- **离线资产工具接受相对的 Blender 路径**：`--blender ./path/to/blender` 和相对的 `BLENDER_BIN` 原先报找不到文件，因为工具先切到临时目录再启动 Blender。
- **两个传输测试不再因时序误报**：C++ 的对端关闭用例和 Go 的 Accept 队列用例改为等到可观察的条件再断言。只改测试，运行时代码不变。

## [v1.63.0] - 2026-12-07

**本版生成器的最低 core 为 `v1.63.0`。** 新工具不支持继续钉旧 core 生成玩家接入和 WorldTBS 等新模板；保留旧工程请同时固定 `v1.62.0` CLI、core 和配套 SDK。主动升级时先复制工程、备份数据，确认目标正式版本可从使用的代理取得后再执行。

- **Saga 回执过窗不重做**：若一笔操作可能已生效，但已有记录不能证明它仍在去重保护期内，协调器停在可查询的 `ManualRequired`，不重签、不自动冲正。参与方仍可回放有效旧回执；已签发而没有历史窗口的旧命令无回执时不再执行。先停旧派发、排清在途，统一升级消费者、核对 TTL 索引后再启用新协调器；不能把新旧执行者混跑当作安全迁移。见 [Saga 失败与人工处理](docs/core/saga-reference.md#失败人工处理重开与强杀恢复)。

- **分区场景的连接接替**：玩家有历史准入水位后，无连接 `Enter` / `EnsureEntered` 返回 `cellworld.ErrSessionRequired`；用 `AdmitSession` 带连接重入，查状态用 `BaseStateOf`。新生成的 game-demo 只向当前进场的连接发新场景帧，接替前已入队的帧不能撤回。旧连接可继续其他业务；不改变 Gate 原有的同一登录 SessionID 替换规则。已有工程须同步更新框架与对应场景接线，仅升级依赖不会改写已生成的业务文件。

- **历史锁步账本验收**：`inspect_ls5.py --check` 分开报告玩家实际应用的帧和连接到采集截止的健康状态。已确认失败、证据不足不再能通过自动验收；不带此选项仍是诊断模式。这不是对现行传输的新一轮百人压测。
- **查询与运维工具**：Saga 列表在翻页间清理或更新记录时，同一 ID 不会重复占位；不是跨页快照。生成的 `sidmove players` 核对前后完整玩家集合，并拒绝用输出覆盖待比较的基线。
- **配置与生成实体**：托管 account 的预检会检查启动同样要求的游戏目录，以及实际选择声明配置的协作者；不改变登录政策和 `--keys-only` 的范围。新生成的实体在组件初始化失败时标记该未发布实例，让定时器在到期检查时将它淘汰，避免反复投递。旧工程需要重新生成对应构造代码才能取得该修复。
- **移动与锁步观测**：普通网格 Terrain 检查斜向线段实际穿过的格，阻挡停点与 Surface 的移动预算不变。手动剪历史使取回的恢复快照失效时，失败指标按一次取回记录，不改变恢复或下载行为。

**升级是整套部署的主动选择。** 旧代码、旧存档或插件不能升级时，保留原源码、依赖、工具链、数据库/日志目录及备份，由项目方自行维护。本版不自动转换旧格式，不要求旧客户端连接新版服务。新旧服务分池、存储与消息命名空间隔离；新版开始写入后，不要让旧服务直接回读新数据。

**继续使用 v1.62.0 不需要升级。** 已部署的旧服和 SDK 可保留原组合。要让下次生成和构建也停留在旧版，将 `roost.yaml` 的 `versions.core`、生成 Makefile 的 `CORE_VERSION` 和 CI 中实际调用的 `roost` 固定为 `v1.62.0`，保留原 `go.mod` / `go.sum` 并核对构建最终选择的 core。不要在留版 CI 中调用 `cmd/roost@latest` 或自动合并依赖升级 PR；SDK、Unity 绑定及 Native 插件也使用同一发行版的工件。不承诺跨版本混部。

**主动升级普通生成工程：** 在独立副本备份并记录原 `roost.yaml`、业务文件、`go.mod/go.sum`、SDK/插件与数据快照。目标版本实际发布后，用该版本的 CLI（不是旧 CLI，也不是 `@latest`）先执行 `project upgrade --root . --dry-run -core <目标版本>`，审阅变更后再去掉 `--dry-run`。核对业务文件、数据目录和实际选中的 core，完成构建与业务验收后再切流量。正式升级不靠本地 `go.work` 隐式替换已发布依赖。如果依赖解析失败或项目依赖下列不支持的旧接口，不要用半升级的副本上线；保留原部署。不承诺新库的写入可以无损倒灌回旧库。

**保留已发布入口：** C++ `roost::client::connect(address, port, ticket)` 仍是唯一的三参 TCP 成员函数；新 Dual 用 `connect_dual`。Go `lockstep.NewTCPSender` 保留五参，用于原有的同一条有序 TCP/WebSocket 流。使用分开的实时/恢复通道（包括 Dual）必须选择 `NewTCPSenderWithFlush` 并接入真实可靠写屏障，让恢复尾帧先到再接实时帧。新生成的 battle 已这样接线；不要把旧工程切到分通道却仍沿用单流假设。

**生成器的版本错误：** 正常 `project upgrade` 在暂存副本中核对 Go 实际选中的 core，再一并提交生成文件和依赖。代理落后、拿不到最低版本时退出且不改变原工程。`--skip-deps` 不解析依赖，不构成已发布版本验收；普通 `project sync` 不等于事务升级，其依赖阶段失败前模板可能已经同步。

**定制 Go 代码的编译检查：** 如果曾按字段位置构造 `gateway.TCPConfig`、`client/relay.Options` 等公开结构体，改写成带字段名的字面量；新字段改变了按位置构造所需的参数。`lobby.GameRule`、`lobby.RedisRooms`、`lobby.Relay` 和 `wiring/relay.Advertisement` 的值现在不能作 map 键或直接用 `==` 比较。用业务已有的稳定 ID 作键，并按业务语义比较所需字段；不能修改的项目继续整套留版。

**配置文件发现：** 间接依赖 `locafero` 升到 `v0.12.0`，根模块不再需要原 `conc` 伪版本。框架按明确路径读配置，多个成功匹配项的顺序不变。业务自定义 Viper Finder 若并发依赖多处文件错误的返回顺序，需要注意：新版顺序查找，遇到第一个失败即返回。

- **新生成工程的 `roost doctor` 不再误报 Dual 保留段**：嵌入 TCP 用一个空的 `closed` 段封住 `player_access.tcp.dual`，`config-reads` 检查把它当成“声明了没人读”，新工程一生成就 FAIL。保留段没有值、段下的键一律被拒绝，现在不要求被读；不带 `closed` 的空段和有字段的段照旧检查。见[工程生成器](codegen/docs/PROJECT_GENERATOR.zh-CN.md)的 doctor 检查表。
- **实体 Kind 重复在编译期报出**：生成的 `internal/registry/generated.go` 把每个实体的 Kind 常量列进一个 `switch`，两个实体取值相同时工程编译失败（`duplicate case …`），不再等到启动注册 panic `duplicate entity builder`。取值由编译器按构建目标计算，覆盖 ID 扫描求不出值的写法（前向引用、按平台声明的常量）。不改标记写法，也不新增必填项；DAO 声明的伴生撞了主实体时，给主实体标记写 `id=` 后重新生成即改号。见 [DAO 声明的伴生](docs/core/dao-entity-relations.md)。
- **开房间（Lobby / Relay）**：新建大厅工程独立部署 Rank，只有大厅业务通过内部 RPC 使用，不新增玩家榜单接口。另补[游戏层发送规则](docs/networking/relay.md#4b-游戏层发送准则)，区分可覆盖状态和不能跳过的事件，不改 Relay 协议或 SDK。
- **普通房主制 Relay：成员重连与换主尽力恢复**。成员重入，由房主单发该席可见的当前玩法快照；房主断线后，候选加载 Relay 实际留存的最近快照，最多补上自己收到的、同一玩法历史与来源任期内的连续关键结果，遇缺号即停。Go 提供可选的 `besteffort.Tail`；快照生成、校验、应用及是否继续由游戏决定。不改普通房线协议，不保证零丢失，也不替代 DL1 或跨 Relay 进程持久接管。见[普通房主恢复接法与示例](docs/networking/relay-hosted-recovery.md)。
- **开房间的可靠交付（DL1）修复**：Relay、Lobby 和 Go / TypeScript / C# 三个 SDK 一起改，升级时服务端和客户端一起换。线上格式没有新字段；说明见 [线上格式](docs/networking/relay-delivery-wire.md) 和 [大厅](docs/networking/lobby.md)。
  - 换主后成员不再停在追赶状态：SDK 确认新任期后重新发现各条流，从本地游标续读，并补发 relay 还没确认的 Applied。重复的 Applied 按累计确认回答；被移出组的流回 `reset` 边界。
  - 候选恢复的权威尾部按连接的发送进度分页下发，上次检查点之后提交得再多也不会把候选当慢连接断开。候选可以在 `authority` 流上 Resume；恢复流上的 `gap` 不作废已经给出的追平边界。
  - 上行按 relay 的单帧上限分片（缺省 64 KiB）。Go 新增 `Options.DeliveryFrameBytes`，TypeScript 新增 `delivery.maxFrameBytes`，relay 改过 `max_payload_bytes` 时客户端要配成同一个值。基线上限的缺省值与 relay 的组装预算对齐。分片上行超过 5 秒只作废这一笔并回 `timeout`，连接保留。
  - 状态的 `After` 只能配具名的流和单席 Target，广播或组发布带 `After` 在 relay 和三个 SDK 本地都被拒绝。
  - 成员来源的账本额度按账号分份，一个成员用完自己的份额不再让全房提交失败；踢人会释放它的去重表份额，`capacity` 回执带上卡住的席位。超过一秒额度的发布回 `too_big`，不再是一直 `busy`。
  - 可接管房在新 relay 上恢复后，候选掉线或没按时 Ready 时等后来的席位，到 `empty_room_timeout` 才结束。扩展房还没有检查点时，主动转交在入口被拒，房主收到 `need_checkpoint`。
  - Lobby：会话房的 relay 一次没在发现里读到时不再关房，这次加入返回 `no_relay`（503，可重试）；验权遇到同样情形回可重试的 `unavailable`。`modes` 的玩法名不分大小写匹配，策略名只接受小写并在加载配置时检查。
  - 三个 SDK 的本地校验与 relay 的[上行准入](docs/networking/relay-delivery-wire.md#上行准入)是同一份规则，共用一份跨语言样例。缺 `msg`、事件缺 `stream`、Delta 的 `base` 为 0、同时给 `target` 和 `group`、名字超过 128 字节或带控制字符、用保留流 `authority` 发布、TTL 超过 60000 毫秒、带了这类消息不该带的字段：这些发布原先写出去再等 relay 回 `rejected`，现在发送和入队时就报错，不写 socket。靠 `rejected` 回执发现这类错误的业务代码，改为处理发送时的错误。
  - SDK：Outbox 会提前拒绝部分可在本地判定的无效发布。入队不等于实际写出或服务端接受；C# 的部分角色、失效句柄仍到 Flush 才拒绝。TypeScript 接收队列合并同键的 Latest，放不下时按断线重连。TypeScript 和 C# 在换主、断线前已收到的帧按到达顺序交付完。C# 在可接管房收到 relay 停机后按重连策略回去。重连票据与房间身份不符时不再重试。
  - 账本镜像的格式标记改为 `DLJ2`，旧镜像不再读取：升级前已存在的可接管房不能在新版本上恢复。
- **玩家 Gate：保留普通 TCP / WebSocket，可选 KCP Hybrid**：
  - 新生成的独立 Gate 可用 `player_access.gate.dual` 开独立端口；嵌入式模板的 `player_access.tcp.dual` 是空保留段，不能照抄监听配置。Hybrid 的实时数据优先走 KCP/UDP，UDP 失效可由备用 TCP 接管。RH04 协商 RD05（兼容 RD04）；双方协商 RM01 后，换网可在期限内接回同一 Gate 上仍存活的会话，保留鉴权与 Binding，不支持跨 Gate 或进程重启迁移。本版没有玩家 Gate QUIC；底层和房间的 `nettransport.QUICTransport` 保留，与玩家 Gate 不能互拨。见 [Gate 接入与部署](docs/networking/gateway-dual-transport.md)。
  - Go Robot 的 KCP 接入选 `player-dual`。C++、.NET 和 Unity 的 Dual 均使用配套原生库；ABI 仍为 2，旧插件可能缺新增符号，绑定与插件须一起更新。普通托管 TCP/WebSocket 不依赖此插件，WebGL 继续走浏览器 WebSocket。见[原生客户端](client/cpp/README.md#连接)。
  - **备用 TCP 接管测试夹具**修正了故障触发条件：能识别与多个 KCP ACK 合并的小请求，不会把纯 ACK 记录当作该请求；若目标请求未被拦截即到达 Gate，测试会报错。此项只修测试，不改变生产接管阈值或协议，也不构成新的弱网性能成绩。
  - RD05 不发保护副本、不捎带旧 KCP 段、不额外提前刷 ACK；原生 KCP 的 ACK/UNA、快重传与超时重传仍在。删除开发版 KCP 调参调用和 `kcp_tuning` 配置后重新构建。Room 须验双向输入与逐席应用状态，Lockstep 须验逐席连续权威帧、操作内容并单查上行；传输 ACK 不能代替业务交付。见[迁移与分玩法验收](docs/networking/kcp-native-room-lockstep.md)。
- **WorldTBS（不跨重启续战 + 技能战役 + 可选持久 owner）**：
  - 新版不提供 `FileStore` / `OpenFileStore` / `PendingPlans` 和旧文件账本续战，`SnapshotStore` 的新版契约还要求 `Finish`。依赖这些接口或仍有旧战局的项目，不要只升级 `go.mod` 或把旧账本目录交给新服；保留整套旧实现、原数据与备份，由项目方维护。不提供自动迁移器。`worldtbs.FreshBattleUnits` 只从已确认的实体状态**开一场新战斗**，不重放旧战局。
  - 新增 `SkillCombatV1` / `SkillCombatV2`、`gameplay/worldtbs/skillbattle`、`gameplay/worldtbs/skillcast`、可选持久模块 `worldtbs_owner`（内置业务模块现共 56 个）与显式 C3 内存候选入口（详见 [WorldTBS 手册](docs/gameplay/world-tbs.md)）。
  - `framework/app` 新增 `ErrDrainIncomplete` 停机排空约束，用于显式表达输入关闭但排空未完成。
- **文档中心**：按读者动线重组，完整入口见 [docs/README.md](docs/README.md)。
- **可选 Jolt 战斗实例**：`service/dungeon` 创建独立的固定步长 Jolt 世界（`-tags jolt` + CGO）；`tools/battleasset` 可离线读取现有 FBX/GLB 的骨架与动作，生成服务端部位轨迹包。附四足双翼龙原装扫尾的挡柱验证及本地 Unity 权威服示例。无需迁移原有 PhysX 房间或修改美术源文件；不改变默认原生依赖。见 [Jolt Dungeon 接入与复跑](docs/services/jolt-dungeon.md)。
- **单实例锁（etcd 后端）：断线后约每秒重拨一次。** 锁客户端原先用 gRPC 缺省的连接退避（1s 起、每次乘 1.6），etcd 中断几秒再恢复时，下一次重拨可能排到恢复后数秒，续期在这之前一直失败：6s 的中断在不利的续期相位上就会丢锁退出。现在退避 0.25s 起、1s 封顶，etcd 恢复后最多约 1.2s 连上。互斥和丢锁的时间界不变，说明见 [App 生命周期](docs/core/app-lifecycle.md)的“续期节拍与容灾窗口”。
- **TypeScript relay SDK：`EventRequest.stream` 改为必填。** relay 不受理不带流名的事件，原先类型上可以不写、运行到发送时才抛错。升级后没写 `stream` 的 `commitEvent` 调用编译不过，补上流名即可；运行期行为不变。
- **配置检查：封闭段拒绝未知键的报错带上段的说明。** 报错原来只列出这个段接受的子键；现在一个键也不接受的保留段写成 `takes no keys`，段声明了说明时附在括号里，例如嵌入式玩家 TCP 的 `player_access.tcp.dual` 会提示 Dual 要配在独立 Gate 的 `player_access.gate.dual` 下。只是报错文字变了，哪些配置被拒绝不变。
- **game-demo 分区场景的配置键从 `scene.partition.*` 改为顶层的 `cellworld.*`。** 子键的名字、缺省值和校验规则不变，`scene` 段只剩普通场景和地形的键。旧键不再读、没有别名：`scene.partition` 下还留着键时，进程启动和 `--check-config` 报 `scene.partition.<键> is not a known key; scene.partition takes no keys (moved: write the partitioned scene's keys under the top-level cellworld section)` 并拒绝启动，`roost project doctor` 同样报失败；把这些键原样挪到顶层的 `cellworld` 段即可。已生成的 demo 工程重新生成或手工合入新模板时，要把配置里的 `scene.partition` 段改成顶层的 `cellworld` 段，见 [打开分区](demo/README.md#打开分区)。GM 命令 `gm.scene.partition` 同时改名为 `gm.cellworld.stats`，能力名改为 `<game>.cellworld`。

## [v1.62.0]

此节以已发行的 `v1.62.0` 标签为准。该版使用 Go `1.27.0`；标签中生成器声明的最低 core 为 `v1.61.1`，个别功能要求更高版本。`v1.61.0` 已在 `go.mod` 中 `retract`。

- **核心与能力**：App 生命周期、Nest 三池调度与 Await、DataEngine 递归增量持久化与分级 WAL、EntitySync / Lockstep / 原生物理房（RP4 / Level schema 3 / ABI 4）、Remote Entity / Mirror、JetStream Saga、玩家 Gate（TCP / WebSocket；Dual 属于后续开发）、13 个领域服务、55 个业务模块（v1.63.0 候选版本新增 `worldtbs_owner` 后共 56 个）与 3 套配方、Go / C# / Unity / TS / C++ 客户端 SDK 及 `roost` 代码生成器。详情见 [README](README.md) 与 [全量能力清单](docs/reference/capabilities.md)。
- **升级注意**：
  - 当前生成器产出的 DAO 声明伴生代码依赖 `roost-core >= v1.62.0`。
  - 物理房间升级至 RP4 / ABI 4 时须同步重建原生 PhysX 库、关卡文件与客户端。
  - `lockstep.snapshot.bytes.total` 与 `lockstep.snapshot.failed.total` 新增 `transfer` 标签（`recovery` / `download`）。
  - 新生成工程默认启用 `mongo.database_prefix`；已有线上工程升级时保持 `""` 或先停写排空 WAL 后再迁移。
