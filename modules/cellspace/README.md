# cellspace

两格分区世界的最小玩家接入。它在 cellworld 上加了一个两格的区域、玩家的移动协议 `CellMove`，以及断线重连的处理。想让玩家登录后能在两个进程各管一格的世界里走动、跨格、掉线再回来，又不想照搬 game-demo 的整套场景时，用它起步。

新工程直接用配方，一条命令得到完整的工程：

```sh
roost project new explorer -module example.com/explorer -template game -recipe cellworld
```

配方会装上 enter、login、portal、cellspace 和它依赖的 cellworld，并写好 Player 的分区字段、服务的启动和关闭、登录后的进场。生成工程根目录的 `RECIPE.md` 有同样的说明。

已有工程单独安装：

```sh
roost module add cellspace
```

依赖 cellworld，安装时会一起装上，heartbeat 也由安装器代办。没有别的模块依赖它。单独安装只带来模块自己的文件，Player 和服务要你自己接，见[装到已有工程](#装到已有工程)。

## 各部分的分工

| 来源 | 提供什么 | 什么时候直接用它 |
| --- | --- | --- |
| [cellworld](../cellworld/README.md) | 底层分区装配：`CellPlayer`、稳定身份转换、玩家工厂、授权、交接、重建与状态映射，不绑定网格拓扑和移动协议 | 需要自定义网格尺寸、多格布局、怪物、战斗或自带 Scene 架构时直接装 `cellworld` |
| `cellspace`（本模块） | 在 `cellworld` 之上提供开箱即用的 2×1 两格区域实体 `CellRegion`、玩家 Base 心跳组件、`CellMove` 速度协议与断线宽限管理 | 想快速跑通两格跨进程移动与断线重连，不想手写分区骨架时装它 |
| `cellworld` 配方 | 组合标准登录、建角、自身同步、`cellspace` 及进程启动/停机排空接线 | 新工程一键起步时使用 `roost project new ... -recipe cellworld` |

单进程多图玩法请改用 [scene](../scene/README.md)，不要同时混装两套空间调度。

文中有三个词反复出现。**Base** 是持有 Player 的进程，玩家的长期身份和存档在这里。**Cell** 是负责一格的进程，玩家在格里的化身 `CellPlayer` 由它推进。**Entry** 是一次进场的序号，彻底离场后再进场会换一个新的。

## 开启分区

默认 `cellspace.enabled` 是 `false`。这时不创建区域，也不创建格内玩家，工程和普通 game 工程一样登录。

要跑分区，在每个 game 进程的配置里打开它：

```yaml
cellspace:
  enabled: true
```

然后启动三个 game 进程。它们要有各自的端口和 sid，同一份配置不能直接并排启动三次。

| 进程 | sid | 负责什么 |
| --- | --- | --- |
| Base | 两个格之外的 sid，例如 1000 | 玩家登录到这里，持有 Player |
| 左格 Cell | `cellspace.left_sid`，默认 1001 | x 在 0 到 1000 之间的格 |
| 右格 Cell | `cellspace.right_sid`，默认 1002 | x 在 1000 到 2000 之间的格 |

运行前要满足这些条件：

- 三个进程在同一个环境里，`cellspace.world`、`cellspace.left_sid`、`cellspace.right_sid` 完全相同。
- 两个 Cell 进程开启 `singleton.enabled`。
- Redis 里的授权数据要持久化，并且不能被淘汰。
- 工程生成的 account 和 portal 已经在运行，NATS、MongoDB、Redis、etcd 可用。

## 进场和移动

客户端登录后发 `EnterGame`。进场成功，这条连接才能发 `CellMove`。第一次进场的出生点是 `(500,500)`，在左格。

移动用 `CellMove(VX, VY)` 发一个速度，`(0,0)` 是停下。两个分量都要在 -1000 到 1000 之间。

成功的应答只说明 Base 接纳了这条速度意图。人走到了哪里，以自身同步里的位置 `PosX`、`PosY` 为准。

玩家的长期身份在 Base，实时位置在当前所在的格。`CellPlayer` 跨格不换 ID。

## 断线和重连

服务端用三样东西认一条连接：已认证的 SessionID、物理连接的 nonce、服务端按接入顺序发的序号。客户端不用发连接号，请求格式和普通工程一样。

| 情况 | 结果 |
| --- | --- |
| 当前连接断开 | Base 立即向 Cell 投递零速度，化身留在格里，开始计宽限时间 |
| 同一连接重复进场，或宽限内重连、新连接接替 | 保留同一个化身和同一个 Entry。接替的连接不继承旧速度 |
| 被接替的旧连接再发 `CellMove` | 返回 `cellspace_stale_session` |
| 宽限到期还没回来 | Base 心跳执行正常离场。下次进场分配新 Entry |

宽限时间是 `cellspace.reconnect_grace`，默认 `30s`。设成 `0s` 表示断开后立即离场。

连接关闭的通知即使丢了，Base 心跳也会对照本地连接表补上，不需要你处理。

## 装到已有工程

`roost module add cellspace` 带来这些文件：

| 内容 | 位置 |
| --- | --- |
| `CellRegion` 实体。没有集合，不落库，随进程创建和销毁 | `game/entities/cell_region`、`db/def/cell_region.go` |
| Player 上的 `Cellspace` 组件，负责 Base 心跳 | `game/components/cellspace` |
| 运行时：配置、`Start`、`Enter`、`Move`、`Stop` | `game/modules/cellspace` |
| `CellMove` 协议和它的处理函数 | `protocol/def/cell_move.go`、`game/controllers/cellspace.go` |
| 四个错误码 | `internal/errors/cellspace.go` |
| view 接口 `Cellspace`、`CellspaceHolder` | `game/view/component_cellspace.go` |

安装器不会替你写 Player 的分区字段、`BasePlayer` 实现和服务的启动代码。这三处照下面的步骤接。

1. 在 `PlayerDao` 里声明分区字段。先按 [cellworld 模块说明](../cellworld/README.md) 里的 PlayerDao 字段表声明，再加上记录连接身份的四个字段：

   | 字段 | 类型 | 选项 |
   | --- | --- | --- |
   | `CellSessionID` `CellConnectionID` | string | `nopersist,nosync` |
   | `CellAdmission` | uint64 | `nopersist,nosync` |
   | `CellOfflineAt` | int64 | `nopersist,nosync` |

2. 让 Player 实现 `cellworld.BasePlayer`。`BaseState` 和 `SetBaseState` 调 `cellworldhost.ReadSessionBase` 和 `cellworldhost.WriteSessionBase`，`StartBase` 和 `StopBase` 调 `Cellspace` 组件的 `Start` 和 `Stop`。`CellPanel` 和两个死亡回执方法照 [cellworld 模块说明](../cellworld/README.md) 里“让 Player 实现 BasePlayer”一节写。

3. 在服务里启动运行时，并把进场接到登录流程上：

   ```go
   s.partition, err = cellspace.Start(ctx, r, s.handlers)
   if err != nil || s.partition == nil {
   	return err
   }
   err = gamelogin.InstallSessionPlacement(r, func(ctx context.Context, e gamelogin.Entered) error {
   	_, err := s.partition.Enter(ctx, e.PlayerID, e.Session)
   	return err
   })
   ```

   `s.handlers` 是 `cellworld.NewHandlers()` 的返回值，要在服务的 `InstallNestHandlers` 里用 `s.handlers.Register(engine)` 登记。`gamelogin` 是 enter 模块装下的 `game/modules/login` 包。服务的 `ConfigSchema` 要带上 `cellspace.Config{}`，`Shutdown` 里调 `s.partition.Stop(ctx)`。

三处的完整写法可以直接对照配方模板：[player.go](../recipes/cellworld/db/def/player.go.tmpl)、[cell_base.go](../recipes/cellworld/game/entities/player/cell_base.go.tmpl)、[service.go](../recipes/cellworld/internal/service/game/service.go.tmpl)。

工程里装的是旧版 cellworld（玩家化身还叫 `SceneActor`）时，加装 cellspace 会在计划阶段被拒绝。先按 [cellworld 模块说明](../cellworld/README.md) 里从 `SceneActor` 升级的步骤，在离线副本上迁移。不要同时创建两类化身。

## 配置

| 键 | 默认值 | 说明 |
| --- | --- | --- |
| `cellspace.enabled` | `false` | 是否开启分区 |
| `cellspace.world` | `overworld` | 世界名，所有进程必须相同 |
| `cellspace.left_sid` | `1001` | 负责左格的进程 sid，最小 1 |
| `cellspace.right_sid` | `1002` | 负责右格的进程 sid，最小 1 |
| `cellspace.reconnect_grace` | `30s` | 当前连接断开后保留化身的时间，最小 `0s`。`0s` 表示立即离场 |

网格本身写在 `game/modules/cellspace/config.go` 里，不是配置项：

| 参数 | 值 |
| --- | --- |
| 网格 | 2 列 1 行，每格边长 1000 |
| 边界带宽度（GhostBand） | 300 |
| 交接迟滞（Hysteresis） | 30 |
| 视野半径（ViewRadius） | 150 |
| 出生点 | `(500,500)` |
| 进场 HP | 100 |

## Go 接口

`game/modules/cellspace` 包：

| 函数 | 作用 |
| --- | --- |
| `Start(ctx context.Context, registry *app.Registry, handlers *cellworld.Handlers) (*Runtime, error)` | 读配置并装配本进程的 Node。`cellspace.enabled` 为 `false` 时返回 `nil, nil`。本进程的 sid 负责某一格时创建 `CellRegion`，否则只当 Base |
| `(*Runtime).Enter(ctx context.Context, unique int64, s gateway.Session) (cellworld.BaseState, error)` | 把玩家放进世界，并绑定当前连接。等待超时不算成功，可以用同一条连接重试 |
| `Move(ctx context.Context, unique int64, s gateway.Session, vx, vy int64) error` | 提交速度意图。`CellMove` 的处理函数调的就是它 |
| `(*Runtime).Stop(ctx context.Context) error` | 停 Node，销毁区域。对 `nil` 调用什么都不做 |

`Start` 需要进程里已经有实体运行时、heartbeat 和玩家 TCP 接入，缺一样就返回错误。一个进程只装一份运行时。

Player 上的 `Cellspace` 组件：

| 方法 | 作用 |
| --- | --- |
| `Start(cellworld.BasePlayer) error` | 登记并启动这个玩家的 Base 心跳。只在进场时调用，加载旧存档不会触发 |
| `Stop()` | 停掉 Base 心跳。离场时调用，重新进场会复用原来的登记 |

两个方法都在 Player 的事务里执行，随事务一起提交。

## 协议

`CellMove` 属于 `game` 协议组，协议号由安装器分配，记在工程的 `roost.yaml` 里。

| 消息 | 字段 | 说明 |
| --- | --- | --- |
| `CellMoveRequest` | `VX int64`、`VY int64` | 速度的两个分量，各自在 -1000 到 1000 之间。`(0,0)` 表示停下 |
| `CellMoveResponse` | `Code int32`、`Reason string` | Base 的准入结果。`Code` 为 0 表示已接纳 |

## 错误码

数字由安装器分配，记在工程 `roost.yaml` 的 `ids.errcode` 里，定义在 `internal/errors/cellspace.go`。

| 码 | 含义 |
| --- | --- |
| `cellspace_disabled` | 这个进程没有开启分区 |
| `cellspace_not_entered` | 玩家还没有进场 |
| `cellspace_invalid_velocity` | `VX` 或 `VY` 不在 -1000 到 1000 之间 |
| `cellspace_stale_session` | 这条连接不是玩家当前的连接 |

超时这类内部错误会返回通用的内部错误码，不会报成成功。

## 测试

```sh
roost module verify cellworld cellspace
```

这条命令跑两个模块自带的用例。cellspace 的用例覆盖配置、连接身份和错误码映射，不启动真实进程。

要看真实进程下的表现，在框架源码根目录运行：

```sh
python3 scripts/test-cellspace.py --out <一个还不存在的目录>
```

脚本会生成一个全新的配方工程，启动私有的 Redis、MongoDB、NATS、etcd、account、一个 Base 和两个 Cell，再用真实的 TCP 客户端走一遍移动、跨格、Base 重启、断线重连和宽限到期。生成的工程和各进程的日志留在 `--out` 目录里。

运行它需要 PATH 里有 `go`、`redis-server`、`redis-cli`、`mongod`、`mongosh`、`nats-server`、`etcd`。所有端口都是本机回环地址上的临时端口，不会用到机器上已经在跑的服务。`--grace-seconds` 设置演练用的宽限秒数，可取 8 到 20 或 30，默认 8。

## 限制

- 网格固定为 2×1 两格、单进程管一格；需要自定义拓扑请直接使用 [cellworld](../cellworld/README.md) 装配。
- 不含怪物、战斗、掉落、地形以及附近其他角色的镜像下发，客户端只能从自身同步看到自己。完整多人分区参考 [game-demo](../../demo/README.md)。
- 断线后 Base 投递零速度并非瞬间生效，需等 Cell 回写位置后才确认停步。
- 连接绑定与在场状态不落库，Base 重启后宽限计时丢失，玩家重新进场会拿到新 Entry，位置按最近一次回写恢复。
- 被接替的旧连接若未断开仍可能收到自身同步帧，但它发出的 `CellMove` 会答 `cellspace_stale_session`，客户端收到该错误码时应主动关闭旧连接，不要以“能否收到帧”判断连接是否有效。
- 连接接替依赖嵌入式 TCP 的进程内接入序号，不适用于独立 Gate 的会话迁移。
- 通过 `Runtime.Enter` 携带连接身份进场、重试和重入。只要 Base 仍保留会话准入水位，不带身份的 `Node.Enter` / `Node.EnsureEntered` 都返回 `cellworld.ErrSessionRequired`，即使同一化身已在场也不例外。只读状态用 `Node.BaseStateOf`。同一角色也只能挂一套移动调度。
- Redis 授权键按世界名隔离，多套环境共用同一个 Redis 时 `cellspace.world` 不能重名。
- 授权、交接与故障恢复等底层限制见 [cellworld 模块说明](../cellworld/README.md) 和 [CellWorld 包说明](../../gameplay/cellworld/README.md)。
