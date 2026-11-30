# 处理玩家协议

这篇讲业务层怎么接住一条客户端请求：定义协议，在 Controller 里取出玩家身份，经 Nest 修改玩家实体，再把结果回给客户端。后半篇讲怎么让玩家自动收到自己 Player 的状态变化（self_sync）。给游戏加一个客户端请求，或者想让客户端看到金币、道具变化时读它。

玩家接入层由生成器提供，你不需要再写一个 Session 服务。全文以 demo 用的 equipment 模块“穿戴装备”为例：客户端只提交物品 ID，服务器从已认证的连接取得玩家 ID，经 Nest 修改背包和装备，然后返回响应。

最短路径：

1. 在 `protocol/def` 下写协议定义（见第 2 节）。
2. 在生成工程里执行 `go generate ./...`。
3. 在 `game/controllers/<分组>.go` 里补全生成的 `HandleXxx` 方法，调用 Nest Sender（见第 3 节）。
4. 写对应的 Nest handler（见第 4 节）。

## 1. 请求经过哪些层

```text
客户端 PB 请求
  → Gate / Game TCP（连接与认证）
  → playeraccess.ProtocolRegistry（协议校验、解码、请求上下文）
  → controllers.Controller.HandleEquipmentEquip（业务入口，`game/controllers/equipment.go`）
  → syncsender.EquipmentEquipSender（生成的 Nest 调用）
  → handlerEquipmentEquip（Entity 保护下的业务和事务）
  → Controller 返回 PB 响应 → 接入层编码、回包
```

独立 Gate 部署时，Gate 和协议派发之间还隔着 NATS 和 GameIngress。嵌入式部署直接用本地 TCP 接入。两种部署下 Controller 的写法相同。

`playeraccess.Context.Session` 的类型是 `gateway.Session`，代表当前这条连接。它和管理副本运行的 `service/session` 是两回事。

## 2. 定义协议

下面是 demo 里已有的定义，源码在 [equipment_equip.go.tmpl](../../modules/equipment/files/protocol/def/equipment_equip.go.tmpl)。模块模板里的消息号在安装模块时分配，这里写成具体值。已有工程不要重复添加相同的消息号。

```go
//go:build protocoldef

package protocoldef

type EquipmentEquipRequest struct {
    ItemID int64 `pb:"1"`
}

type EquipmentEquipResponse struct {
    Code     int32  `pb:"1"`
    Reason   string `pb:"2"`
    Slot     int32  `pb:"3"`
    Replaced int64  `pb:"4"`
}

//roost:protocol group=game handler=equipment
type EquipmentEquipProtocol interface {
    //roost:msg id=10018
    EquipmentEquip(EquipmentEquipRequest) EquipmentEquipResponse
}
```

在生成工程里执行 `go generate ./...`，生成 PB 类型、编解码、消息号和注册代码。

注册由生成的 `internal/access/player/protocols_gen.go` 完成。接入层 Mod 在 Provide 阶段调用其中的 `RegisterPlayerProtocols`：它用 `FromRegistry` 构造一次 Controller，跑各模块的启动检查，按分组注册协议（例如 `RegisterEquipmentPlayerProtocolsWith`），再登记推送编码器。之后注册表被封存。

框架负责解码和回包。Controller 不要再自己写 socket，否则可能重复响应。

协议相关的代码分布在这几处：

| 位置 | 内容 | 谁维护 |
| --- | --- | --- |
| `infra/network/playeraccess`（core 框架包） | 协议派发：校验、解码、请求上下文、回包 | 框架 |
| `internal/access/player/protocols_gen.go` | 协议登记：各分组的 Controller 接口、注册函数、总入口、推送编码器 | 生成器，每次覆盖 |
| `game/controllers/controller.go` | `Controller`、`FromRegistry`、`NestClient()`、`Registry()`、推送辅助 | 生成器，每次覆盖 |
| `game/controllers/<分组>.go` | 各协议的 `HandleXxx` 方法 | 业务；生成器只在末尾追加缺少的方法 |

生成文件不要手改，下次生成会覆盖。要改就改生成器或 demo 模板。

## 3. Controller：把协议转换成业务调用

### 生成的骨架

启用 player access 后，生成器会做两件事：

- 写 `game/controllers/controller.go`，每次生成都覆盖。
- 按 `handler=equipment`，把缺少的 `HandleXxx` 方法追加到 `game/controllers/equipment.go` 末尾。文件不存在就新建。

`game/controllers` 是一个包，不按分组建子目录。

方法的参数是 `*playeraccess.Context` 和对应的 PB 请求。有响应的协议返回 `(*pb.XxxResponse, error)`，单向请求只返回 `error`。

新追加的方法先返回 “not implemented” 错误。这个错误走接入层的错误处理，客户端拿不到成功响应。你要补上业务，这个协议才能用。

### 骨架归业务所有

骨架生成后就是业务代码：

- 重复生成、`--force`、项目同步都不会覆盖或删除已有实现，只在 `<分组>.go` 末尾追加缺少的方法。
- 方法可以挪到同包的其他 Go 文件。生成器按 Controller 的方法声明在整个包里查重。
- `Controller` 和 `FromRegistry` 只能由生成的 `controller.go` 声明。业务文件再声明一次会报错。
- 协议删除或签名变化后，业务方法由你自己调整。类型对不上时编译会报错。
- `roost generate --check` 会报告缺失的骨架。

### 调用 Nest

生成骨架时不要求先写 Nest handler，也不会替你调用 Nest。生成的 Controller 提供 `NestClient()`，你用它调用 Sender。

equipment 模块的 [Controller](../../modules/equipment/files/game/controllers/equipment.go.tmpl) 只声明正式端点：

```go
//roost:endpoint nest=EquipmentEquip
func (c *Controller) HandleEquipmentEquip(
    ctx *playeraccess.Context, req *pb.EquipmentEquipRequest,
) (*pb.EquipmentEquipResponse, error) {
    return c.dispatchEquipmentEquip(ctx, req)
}
```

生成的 dispatch 做四件事：从认证上下文取 PlayerID，构造实体号，调用 Nest Sender，把业务错误转换成 `Code` / `Reason`。

Controller 在 Nest 业务池之外，可以等待回复。依赖可变实体状态的校验仍然放在 handler 里。

### 用 roost add endpoint 生成连到 handler 的方法

`roost add endpoint` 显式生成一个连到 Nest handler 的方法，写法和上面一样：

- 接住 handler 的全部返回值。
- 业务错误经 `errcode.ClientError` 变成带 `Code` / `Reason` 的响应。
- 只有 `CodeInternal` 记日志。

它要求 Response 带 `Code` / `Reason` 字段。如果骨架已经自动生成，直接编辑那个方法就行。

### 登录入口：先创建玩家实体

生成的 Controller 还提供 `Registry()`。登录入口这样生成：

```sh
roost add endpoint EnterGame --handler player --lifecycle Player
```

它对 `context.PlayerID` 调 lifecycle 的 `GetOrCreate`，保证之后的 Nest 请求打到的 Entity 已经存在。

玩家实体不存在或已删档时，客户端收到下面的稳定错误码：

| 情况 | 错误码 | 客户端该怎么做 |
| --- | --- | --- |
| 没经过 EnterGame，Nest 冷加载时玩家不存在 | `errcode.CodeEntityNotFound`（`entity_not_found`） | 先走登录入口 |
| 玩家已删档，该 ID 不能再用。业务请求和 EnterGame 都回这个码 | `errcode.CodeEntityDeleted`（`entity_deleted`） | 不要重试，也不要自动重新登录 |

这两种情况都不会回 `CodeInternal`。

## 4. Nest handler：在实体保护下执行

[装备 handler](../../modules/equipment/files/game/handler/equipment_equip.go.tmpl) 调用模块组件：

```go
//roost:nest rollback=undo
func handlerEquipmentEquip(
    target view.IEquipmentEntity, request *pb.EquipmentEquipRequest,
) (*pb.EquipmentEquipResponse, error) {
    if request == nil {
        return nil, apperrors.ErrEquipmentItemInvalid
    }
    slot, replaced, err := target.Equipment().Equip(request.ItemID, 1)
    if err != nil {
        return nil, err
    }
    return &pb.EquipmentEquipResponse{Slot: slot, Replaced: replaced}, nil
}
```

handler 经生成的窄接口 `view.IEquipmentEntity` 的访问器 `Equipment()` 调用装备组件的 `Equip`。`Equip` 负责扣新物品、换槽、退旧物品，然后发布实体事件 `event.EquipmentChanged`。attribute 组件监听这个事件，在同一个事务里重算属性。调用方不要再扣一次背包。

写 handler 时注意：

- 不要手动取 Entity 锁。
- 错误直接返回，由 Nest 统一回滚。
- 标记不写 durability 时缺省是 async。回复发出时，改动已写进本进程 WAL，但还没 fsync，Mongo 投影也可能还没完成。模块不用 strict，见 [modules 约定](../../modules/README.md)里“必须遵守的约定”下的“持久级别”。

多实体的例子见 [AddExp Controller](../../demo/game/controllers/player_add_exp.go.tmpl) 和 [handler](../../demo/game/handler/add_exp.go.tmpl)。

## 5. 手动回包

常规写法是在 Controller 里返回 `&pb.EquipmentEquipResponse{...}, nil`。生成的注册链负责编码，带上原请求的序号回给当前连接。`playeraccess.Context` 本身没有接收任意 PB 对象的 `SendResponse` 方法。

需要自己回包时，用 `ctx.Session.Reply`。它接收的是编码好的 `playeraccess.Response`，不接收 PB 对象。例如在 `HandleEquipmentEquip` 里：

```go
payload, err := pb.MarshalEquipmentEquipResponse(&pb.EquipmentEquipResponse{Slot: 1})
if err != nil {
    return nil, err
}
err = ctx.Session.Reply(ctx.Context(), &playeraccess.Response{
    MessageID: msgid.MsgEquipmentEquip,
    Sequence:  ctx.Seq,
    Payload:   payload,
})
return nil, err // 已手动回包，不能再返回一个响应对象。
```

`msgid` 是业务工程的 `protocol/msgid` 包。

响应沿原连接发送，连接关闭后可能失败。它只回给这一条连接，不是发给该玩家所有连接的 Push。在异步任务里回包时，上下文取消、连接生命周期和“只响应一次”都要你自己管。框架不会替你开协程，也不会自动去重。

## 6. 并发与慢操作边界

Controller 可能并发执行，没有“每个玩家一个 Actor”。不要在 Controller 字段里不加保护地存可变的玩家状态。

Nest handler 按声明的目标实体保护业务执行。长、短业务池里都不能同步等待另一条业务消息，也不能等 I/O。

符合条件的无回滚 memory handler 可以用 [Await](NEST-AWAIT.md) 把锁外查询和恢复拆开。本篇用的是 undo 事务 handler，不能直接套用 Await。

## 7. 玩家看自己的状态（self_sync）

DAO 字段标了 `sync`，想让客户端收到“自己的金币、道具变化”时，打开 self_sync 就行。你不需要自建 `entitysync.Manager`：生成器写出全部接线，生命周期由 core 管。

self_sync 只管玩家看自己。附近的人、队友这类多人视图用 [Interest / AOI 政策](guide/04-sync.md)，就是 game-demo 场景的做法。

### 打开开关

在 `roost.yaml` 里打开：

```yaml
access:
    player:
        service: game
        transports:
            - tcp
        self_sync: true   # 默认关
```

`transports: [tcp]` 由 `roost add transport tcp` 写入，它同时生成 TCP 接入和 `auth.go`，不要手工添加。`self_sync: true` 手工加在它下面。

### 标记要给客户端看的字段

打开开关后只需要一步：给客户端要看的 DAO 字段写 `dao:"persist,sync"`，只在 Nest handler 里经生成的 setter 修改它，然后执行 `roost project sync`（或 `roost generate`）。

不需要手动标脏。handler 提交时，Nest 自动取走生成实体记下的客户端同步变化（`TakeEntitySyncChanges`），一次提交一帧增量。

**不要照 game-demo 场景的写法调 `MarkSyncDirty(dao.DirtyTracker().TakeSyncDirty())`。** 那是自建 Manager 才需要的。`TakeSyncDirty` 取走的是服务间同步那一侧的独立掩码，会抢走那一侧读者的变化。对客户端来说只是多标一次，帧数不变。

### 默认 packer 和可见范围

Player 的 `//roost:entity` 标记不用改，也不用写 packer：

- 开关打开时，生成器把 Player 当作 `sync=true`。没写 `syncNamespace=` 时命名空间取 `"player"`。标记里显式写 `sync=false` 和开关矛盾，会被拒绝。
- 标记没写 `subjectPacker=` 时，生成器写 `game/entities/player/player_sync_packer_gen.go`，其中是 `NewPlayerSyncPacker`。这个文件归生成器所有，`roost generate` 和 `roost project sync` 会重写它。wire 文件的 `PackerFactory` 指向它。
- 默认 packer 只有一个视图 `self`（`policy.SelfProfile`），包含 Player DAO 的全部 sync 字段。字段表在运行期从 DAO 取，DAO 增删 sync 字段时自动跟随。遇到未知视图返回 `entity.ErrSyncViewUnknown`。

**标了 sync 的字段默认全部对玩家本人可见。** 某个字段因为别的同步链路要标 `sync`，却不想给玩家本人看时，写自己的 packer 把它裁掉。

### 就绪检查

`roost project sync`、`roost generate` 和 `roost doctor` 的 `self-sync` 项会检查下面这些情况。被拒绝时，报错里会写明改法：

| 情况 | 结果 | 改法 |
| --- | --- | --- |
| Player 实体不存在 | 拒绝 | `roost add entity Player` |
| Player 没有 DAO | 拒绝 | `roost add dao Player --entity Player` |
| Player 有多个 DAO，标记没写 `subjectPacker=` | 拒绝 | 默认 packer 只发一个 DAO，要自己写 packer 并在标记写 `subjectPacker=` |
| 标记显式写了 `sync=false` | 拒绝 | 和开关矛盾。去掉 `sync=false`，或在 `roost.yaml` 里关掉 self_sync |
| 缺推送编号文件 `protocol/def/self_sync.go` | 拒绝 | `roost project sync`，它会创建一次 |
| Player DAO 没有任何 sync 字段 | doctor 给 warn，`roost generate` 打印 `warning:` | 工程照常编译，但客户端收不到任何东西 |

### 写自己的 packer

需要自定义视图时自己写 packer，例如 AOI 里别人看到的视图、按字段权限裁剪、多个 DAO。视图集必须认识 `self`。然后在标记上写 `subjectPacker=NewPlayerSyncPacker`。开关打开时不必再写 `sync=true`，写上也行。

写了 `subjectPacker=` 之后，生成器不再生成默认 packer，并删掉以前生成的那份。去掉 `subjectPacker=` 后它会回来。业务自己的文件即使叫 `player_sync_packer_gen.go`，只要没有生成头，就不会被删除或覆盖。这时如果需要生成默认 packer，生成器会拒绝并提示你改名。

示例：玩家本人只看金币和等级，其余 sync 字段不给本人：

```go
var playerViews, playerViewsErr = dataengine.NewSyncViewSet(db.PlayerDaoSyncFields(),
	entity.NamedSyncView{Profile: policy.SelfProfile, Fields: []string{"gold", "level"}},
)

func NewPlayerSyncPacker(value entity.IThreadSafeEntity) entity.SubjectSyncPacker {
	owner, _ := value.(*Player)
	return playerSyncPacker{player: owner}
}

type playerSyncPacker struct{ player *Player }

func (p playerSyncPacker) PackSubjectSnapshot(profile entity.SyncProfile) (entity.FrozenSyncPayload, error) {
	return p.pack(profile, dataengine.AllFields)
}
func (p playerSyncPacker) PackSubjectDelta(profile entity.SyncProfile, mask uint64) (entity.FrozenSyncPayload, error) {
	return p.pack(profile, mask)
}
func (p playerSyncPacker) pack(profile entity.SyncProfile, mask uint64) (entity.FrozenSyncPayload, error) {
	if p.player == nil || playerViewsErr != nil {
		return entity.FrozenSyncPayload{}, fmt.Errorf("player sync packer: %v", playerViewsErr)
	}
	view, ok := playerViews.Lookup(profile)
	if !ok {
		return entity.FrozenSyncPayload{}, fmt.Errorf("%w: %+v", entity.ErrSyncViewUnknown, profile)
	}
	if mask &= view.Fields; mask == 0 {
		return entity.FrozenSyncPayload{}, nil
	}
	raw := p.player.Dao().MarshalSync(mask)
	if len(raw) == 0 {
		return entity.FrozenSyncPayload{}, nil
	}
	return entity.TakeFrozenSyncPayload(1, raw), nil
}
```

`db.PlayerDaoSyncFields` 只在 DAO 有 sync 字段时生成。视图里的字段名用 DAO 的字段名或 `store` 键。写了不存在的名字时 `NewSyncViewSet` 报错，packer 每次打包都会返回这个错误。

AOI 里别人看到的视图属于 Interest / AOI 政策的 Manager。同一个 Player 只能登记在一个 Manager 上，见下文“一个 Player 一个 Manager”。

### 生成的文件

除推送编号外，下面的文件都会被 `roost project sync` 重写。关掉开关再同步，生成物恢复原样。

| 文件 | 内容 |
| --- | --- |
| `internal/bootstrap/generated.go` | `PlayerSelfSync = selfsync.MustNew(...)`；Nest 改为 `kitnest.NewModWithEntitySync(EntityAccess, PlayerSelfSync.EntitySyncSetup())`；`accessplayertcp.NewMod().WithSelfSync(PlayerSelfSync)` |
| `internal/access/player/tcp/server_gen.go` | `Mod.WithSelfSync`：Provide 时交出推送能力，Start 时装握手钩子；`IngressMod.WithSelfSync`：独立 Gate 部署下把 OnActive / OnClosed 接到 Game Ingress，并把 Game Ingress 的载荷上限交给自身视图（`LimitFrameBytes`） |
| `protocol/def/self_sync.go` | 推送编号 `SelfSync()`。业务文件，只在缺失时创建；取所在协议组的上限，编号冲突时改这里的 id |
| `game/entities/player/player_sync_packer_gen.go` | 标记没写 `subjectPacker=` 时的默认 packer，由 entity 生成器写出；写了 `subjectPacker=` 或关掉开关时删除 |

### 运行时行为

实现见 [impl/04-sync](impl/04-sync.md) 里的 `policy.SelfView` 和 `wiring/selfsync`。

- 鉴权 ACK 写出之后登记连接。下一个同步 tick 打开会话，把玩家绑定到自己的 Player（视图 `self`）。第一帧是全量，之后每次提交的变化是增量。首个全量总在 ACK 之后。
- 实体不在内存时会话照样打开，实体一出现就送全量。例如首次登录还没 `GetOrCreate`，或者还没有请求把它加载进来。登录 endpoint 里调 `lifecycle.GetOrCreate` 是常见写法。
- 断线重连、同一玩家的新连接（顶号或多端）都从全量开始。旧连接关闭不会带走新连接的视图。全部连接断开后，会话关闭，subject 注销。
- 推送只进出站队列，不等写出。

### 跟不上就断开

一帧被还活着的连接拒收时，框架关闭这名玩家的全部连接，Manager 关掉同步会话。拒收的情况包括：嵌入 TCP 的出站队列满，独立 Gate 下 Game Ingress 的可靠队列满或绑定失效。客户端照常重连，新连接从全量开始。所以不会出现“连接还在，却再也收不到自己的状态”。

例外是整个进程的出站驻留预算用尽：独立 Gate 下是 Game Ingress 的 `outbound.resident_bytes`，嵌入 TCP 是 `player_access.tcp.outbound.resident_bytes`。这不是某个玩家慢，所以这一轮整体重试，连接和会话都不动。预算恢复后照常收增量。

这条规则在 `wiring/selfsync.PushPlayerFrame`，game-demo 场景也用它。

### 帧大小上限

自身视图一帧的上限自动取接入层的上限，不用手工对齐。上限在 Nest Mod Init、Manager 创建之前定下：

| 部署方式 | 上限来源 |
| --- | --- |
| 嵌入 TCP | `player_access.tcp.max_payload_bytes`。Nest Mod 经 `EntitySyncSetup.LoadConfig` 读同一个键，声明和生成的 TCP Mod 逐字相同，App 启动前和 `--check-config` 一起检查 |
| 独立 Gate | Game Ingress 的 `Config.MaxPayloadBytes`，由生成的 `IngressMod.WithSelfSync` 交给自身视图 |

`selfsync.Config.MaxFrameBytes` 只能在这个上限之下再收紧。

单个玩家实体的帧超过上限时，在 Manager 里编码就失败，不会推出一个会被接入层拒收的帧。随后框架断开这名玩家（`selfsync.DisconnectLostPlayer`），并计入 `player.sync.session_lost_disconnect.total{reason="too_large"}`。

### 客户端重连和监控

客户端要把“连接被服务端关闭”当成普通断线处理：重连，重新登录，等第一份全量。

监控看这几个指标：

| 指标 | 含义 | 正常值 |
| --- | --- | --- |
| `player.sync.push_refused.total{outcome}` | `outcome="closed"`：因拒收而断开的次数；`outcome="retried"`：驻留预算耗尽、交还 `ErrRetryLater` 重试的次数 | — |
| `player.sync.session_lost_disconnect.total{reason}` | 同步会话因编码失败被丢弃而断开的次数 | 0 |
| `entitysync.self_view.stranded_players` | 在线却超过 3 个同步周期没有会话的玩家数 | 0 |

### 客户端解码

包头载荷类型是 Sync、消息编号是 `msgid.MsgSelfSync` 的推送，交给 `entitysync.Decoder` 解码。每条连接一个 Decoder，因为增量信封从基线继承身份，不能单独解码。Decoder 返回每个对象的 subject 更新，载荷交给 DAO 的 `ApplySync`。

连接上第一份全量之前收到的增量会被拒（`frame.ErrBaselineMismatch`），跳过它等全量即可。

Go 写法见 `wiring/selfsync/example_client_test.go`，它随测试一起运行。

C# 用 `Roost.Client.SyncReceiver` 收帧，subject 信封用 `SubjectUpdate.Decode(data, baseline)`（或 `EntityViews`）解开。载荷怎么应用要业务自己写。

### 按组推送

房间、队伍这类按组推送的实体，用 `access.player.sync_groups` 装到同一个 Manager 上，经同一条连接、同一个推送编号推送。客户端按更新的命名空间区分。见 [ENTITY_SYNC](ENTITY_SYNC.md) 的“把组实体推给成员（Groups）”一节。

### 一个 Player 一个 Manager

同一个 Player 的同步状态（`SubjectSyncState`）只能登记在一个 Manager 上。脏通知器、冻结内容和在途捕获在这个状态上都只有一份。

第二个 Manager 登记它时会被拒绝，返回 `entitysync.ErrSubjectRegisteredElsewhere`。错误信息点名实体、命名空间和已经登记它的 Manager。Manager 按 `ManagerConfig.Name` 点名：

| Manager | 名字 |
| --- | --- |
| 自身视图 | `self_sync` |
| Nest Mod 缺省 | `nest` |
| game-demo 场景 | `scene` |

原来那个 Manager 注销、退役完成之后，Player 可以登记到别的 Manager。退役完成指 remove 已交付，或订阅者会话已关闭。同一个 Manager 重复登记同一个状态是空操作。

## 限制

- 标了 `sync` 的字段默认全部对玩家本人可见。不想给本人看的字段，写自己的 packer 裁掉。
- Player DAO 没有任何 sync 字段时，工程照常编译，客户端收不到任何东西。留意 doctor 的 warn 和 `roost generate` 的 `warning:`。
- 单个玩家实体的同步帧一直超过帧上限时，这名玩家会反复断线重连。要让这名玩家的同步数据小于接入层上限。
- 工程里另有自建 Manager 也登记 Player 时（例如 game-demo 的场景），不能打开 self_sync。game-demo 打开后，启动时在 `service game init` 失败，场景接卸载后重载时报 `unload resync is already configured for entity sync manager "self_sync"`。
- 不经上面那条接线的自建 Manager，在登记 Player 时被拒，返回 `entitysync.ErrSubjectRegisteredElsewhere`。如果被拒的是自身视图，会记一条 Warn，并计入 `entitysync.self_view.stranded_players`。
- C# 客户端没有自身视图的解码样例，载荷的应用要业务自己写。
- 手动回包没有自动去重，也不会替你开协程。异步任务里回包时，上下文取消、连接生命周期和只响应一次都要自己保证。
- undo 事务 handler 不能直接用 Await 拆分锁外查询。
- 删档玩家的 ID 不能再用，客户端收到 `entity_deleted` 后不要重试或自动重新登录。
