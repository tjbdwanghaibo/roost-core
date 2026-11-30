# alliance

给游戏加联盟：建盟、申请与审批、加入、退出、踢人、转让盟主、捐赠和周期奖励。联盟数据放在一个独立的 `alliance` 服务里，不同 game 进程上的玩家可以进同一个联盟。game 进程只转交请求和读只读镜像。

```sh
roost module add alliance
```

依赖 [bag](../bag/README.md)，安装时会一起装上。[activity_alliance](../activity_alliance/README.md) 和 [quota_alliance](../quota_alliance/README.md) 依赖它。

装完不用手写接线就能生成、编译和跑自带用例。运行需要 Mongo、Redis、NATS 和 etcd。鉴权、连接监听和实际部署由工程自己配置。

只想要一个进程内的小公会（几十人、不跨服、不要求高可用）时，这套独立服务偏重，可以只借鉴它的划分：名单是唯一权威，守卫只管一人一盟，每个写带请求号和回执，跨提交域才用 Saga。

## 安装内容

| 内容 | 说明 |
| --- | --- |
| 独立服务 `alliance` | 带 `dataengine`、`etcd`、`mongo`、`nats`、`nest`、`redis`、`remote_entity`。拥有 `Alliance` 和 `AllianceMember` 两种实体，提供 RPC `alliance` |
| game 侧代码 | 13 个请求协议和 1 个推送、对应端点、联盟只读镜像、`Player` 上的展示组件、运行期入口 |
| 三个 Saga | `alliance_found`、`alliance_donate`、`alliance_reward`，并给 `Player` 加上 Saga 原生步骤的回执 |
| game 需要的能力 | `nest`、`saga`、`remote_mirror` 三个 Mod，玩家 TCP 接入和自身视图。缺的由安装器补上 |

安装器在一次写入里新增 `services.alliance`、`uses_rpcs`、实体生命周期、Saga 定义和 `Player` 的原生回执。生成失败时这些文件会恢复原样，重复安装不改工程。已有的只读 `remote_mirror` 升级为 `remote_entity` 时会去掉重复的 Mod，其他服务的读能力保留。

工程里已有同名的 `alliance` 服务或同名 Saga 时，安装会被拒绝。

联盟服务的开发配置不写 WAL 目录，运行时缺省用 `data/wal/alliance/<sid>`，和同 sid 的 game 分开。同一台机器上起第二个联盟实例时，要给它独占的 SID 和端口，WAL 目录会随 sid 自动分开。

协议号在安装时分配。客户端以生成的消息号和 PB 为准。

## 数据归属和调用路径

每个联盟是一个 `Alliance` 实体，保存名单。每名玩家有一个**成员守卫** `AllianceMember`，保证一名玩家同时只在一个联盟。两种实体都是归 `alliance` 服务的 Remote 托管实体，只有拥有它的那个联盟服务实例能写。game 进程不能认领它们，即使 game 因为 [team](../team/README.md) 模块装了 `remote_entity` 也一样。

game 进程通过三条路和联盟服务打交道：

| 操作 | 路径 |
| --- | --- |
| 加入、退出、申请、批准、拒绝、踢人、转让 | 一次路由 RPC，应答带联盟的新状态和版本 |
| 建盟、捐赠、领奖 | Saga。这三个操作同时改玩家背包和联盟，跨两个提交域 |
| 读联盟信息和名单 | 读 game 侧的只读镜像 `AllianceMirror` |

玩家自己在哪个联盟，game 侧存一份**展示副本** `PlayerDao.Alliance.ID`，下发给本人。它只用来展示和预检，可能短暂过时。所有决定以联盟服务的名单为准。

路由 RPC 和 Saga 的框架说明见 [服务与 RPC](../../docs/framework/guide/09-services.md) 和 [Saga](../../docs/framework/guide/06-saga.md)。

## 客户端最短流程

1. 发 `FoundAlliance{Name, OpenJoin}`。应答只带 `SagaKey`，表示已受理。
2. 发 `AllianceOpStatus{Op: "found", SagaKey}` 查进展。`Status` 是 `completed` 时，应答里的 `AllianceID` 就是新联盟。
3. 别的玩家发 `JoinAlliance{AllianceID}` 加入开放的联盟，或者发 `ApplyAlliance{AllianceID}` 等盟主批准。
4. 写操作应答里的 `Version` 填进 `AllianceInfo` 或 `AllianceRoster` 的 `MinVersion`，读到的就不会比那次写更旧。

## 客户端协议

协议定义在 `protocol/def/alliance.go`、`alliance_manage.go`、`alliance_notice.go`，端点在 `game/controllers/alliance.go`。调用者身份取自登录会话，请求里不带自己的玩家号。

### 成员操作

| 协议 | 请求字段 | 行为 |
| --- | --- | --- |
| `JoinAlliance` | `AllianceID` | 加入一个开放加入的联盟。一次 RPC，应答带加入后的联盟信息。联盟不开放时答 `alliance_denied`，改用 `ApplyAlliance` |
| `ApplyAlliance` | `AllianceID` | 向一个不开放加入的联盟提交申请，等盟主处理。同一联盟已有待批申请时答 `alliance_application`。申请不占用玩家的守卫，展示副本不变 |
| `LeaveAlliance` | 无 | 退出当前所在的联盟。一次 RPC。盟内还有别的成员时，盟主要先转让才能退，否则答 `alliance_leader`。盟主是最后一名成员时可以直接退出，联盟随之解散 |

### 盟主操作

四个操作都作用在调用者自己所在的联盟上，目标联盟取自展示副本。game 端点只转交。调用者是不是盟主、对方在不在名单里、有没有待批申请，由联盟服务按名单裁决。拒绝码是 `alliance_denied`、`alliance_missing`、`alliance_application`、`alliance_membership`、`alliance_full`、`alliance_leader`。

| 协议 | 请求字段 | 行为 |
| --- | --- | --- |
| `ApproveAllianceApply` | `PlayerID` | 批准一份申请，申请人入盟。申请人在线时收到 `AllianceNotice`（`joined`） |
| `RejectAllianceApply` | `PlayerID` | 拒绝一份申请。申请人不会收到通知，可以再申请 |
| `KickAllianceMember` | `PlayerID` | 把一名成员移出联盟。被踢者在线时收到 `AllianceNotice`（`kicked`） |
| `TransferAllianceLeader` | `PlayerID` | 把盟主交给另一名成员。原盟主留在盟内成为普通成员，之后可以退出 |

### 读联盟

两个读协议都读镜像。`AllianceID` 填 0 表示读自己所在的联盟。`MinVersion` 填上一次写操作应答的 `Version`，读到的不会比那次写更旧。

| 协议 | 请求字段 | 应答 |
| --- | --- | --- |
| `AllianceInfo` | `AllianceID`、`MinVersion` | `AllianceResponse` |
| `AllianceRoster` | `AllianceID`、`MinVersion` | `AllianceRosterResponse` |

### 走 Saga 的操作

三个操作的应答只带 `SagaKey`，表示已受理。结果用 `AllianceOpStatus` 查。

| 协议 | 请求字段 | 行为 |
| --- | --- | --- |
| `FoundAlliance` | `Name`、`OpenJoin` | 建盟。启动 `alliance_found`：先扣建盟费，再让联盟服务建盟。被拒则退费 |
| `DonateAlliance` | `Amount` | 捐赠。启动 `alliance_donate`：先扣道具，再记入联盟资金和个人贡献。被拒则退还 |
| `ClaimAllianceReward` | 无 | 领取本周期的联盟奖励。启动 `alliance_reward`：联盟服务先标记已领，再由 game 发道具。背包放不下则撤销标记 |
| `AllianceOpStatus` | `Op`、`SagaKey` | 查上面三个 Saga 的进展。`Op` 是 `found`、`donate` 或 `reward`。只能查自己发起的 |

`AllianceOpStatus` 查不到记录时 `Status` 是 `unknown`：Saga 的启动还没被消费、`Op` 或 `SagaKey` 不对、或者这个键是别人的。查到之后是协调器的状态，取值 `pending`、`waiting`、`compensating`、`completed`、`compensated`、`failed`、`manual_required`。

### 推送

| 协议 | 消息 | 时机 |
| --- | --- | --- |
| `AllianceNotice` | `AllianceNoticePush{AllianceID, Change, Version}` | 在线成员的成员关系变化时。`Change` 是 `joined`、`left` 或 `kicked` |

### 应答字段

`AllianceResponse`，成员操作、盟主操作、`AllianceInfo` 和三个 Saga 操作都用它：

| 字段 | 内容 |
| --- | --- |
| `Code`、`Reason` | 错误码和原因，成功时为 0 和空 |
| `AllianceID`、`Name` | 联盟号和名称 |
| `Members` | 成员人数 |
| `ServedBySID` | 应答这次加入或退出的联盟服务实例。镜像读时为 0 |
| `LeaderID` | 盟主的玩家号 |
| `Funds` | 联盟资金 |
| `Version` | 联盟的状态版本。写操作的应答带它产生的版本 |
| `SagaKey` | 启动了 Saga 时才有 |

`AllianceRosterResponse`：

| 字段 | 内容 |
| --- | --- |
| `Code`、`Reason` | 错误码和原因 |
| `AllianceID`、`LeaderID`、`OpenJoin`、`Version` | 联盟号、盟主、是否开放加入、状态版本 |
| `Members` | 成员列表，按玩家号排序。每项 `AllianceMemberInfo{PlayerID, Role, Contribution}`，`Role` 1 是成员，2 是盟主 |
| `Applicants` | 待批的申请人。只下发给镜像里的盟主本人 |

`AllianceOpStatusResponse`：

| 字段 | 内容 |
| --- | --- |
| `Code`、`Reason` | 错误码和原因 |
| `Status` | 见上面的取值 |
| `Step` | Saga 当前步骤 |
| `LastError` | 最近一次错误 |
| `AllianceID` | 建成的、捐赠到的或领奖所在的联盟，知道之后才有 |

### 重发

客户端请求的幂等键是“操作 + 玩家号 + 会话号 + 帧序号”。同一帧重发会折叠成同一次操作。重连后在新会话里重发是新的一次操作。

收到 `alliance_busy`、`alliance_moved`、`alliance_pending` 时原样重发同一帧，见[错误码](#错误码)。

## 在服务端代码里使用

### 读玩家在哪个联盟

只用于展示或预检时，读展示副本。持有 `Player` 锁的 handler 把目标参数声明成 `view.IAllianceEntity`：

```go
allianceID := target.Alliance().AllianceID()
```

没有持锁时用生成的 Sender，实体号要传完整实体号：

```go
allianceID, err := syncsender.NewPlayerAllianceSender(client).Sync_PlayerAlliance(ctx, playerEntityID)
```

### 取权威答案

发联盟奖励前核对成员资格这类场景，要问联盟服务：

```go
alliances, ok := app.Lookup[rpcalliance.Alliance](registry, rpcalliance.CapabilityName)
guard, err := rpcalliance.GuardTarget(playerID)
reply, err := alliances.Membership(ctx, guard)
// reply.State.AllianceID 是玩家所在的联盟，0 表示不在任何联盟
```

玩家从来没有过守卫时，`Membership` 返回的错误满足 `errors.Is(err, errcode.ErrEntityNotFound)`，同样表示不在任何联盟。要读一个联盟的权威状态，调 `Info(ctx, target)`，`target` 用 `rpcalliance.AllianceTarget(allianceID)` 构造。

### 读联盟展示信息

用镜像读，写法照 `Controller` 的 `allianceMirror`：

```go
source, err := kitremote.MirrorSource(registry) // wiring/remoteentity
mirrors, err := allianceentity.NewAllianceMirrorReader(source)
value, found, err := mirrors.Read(ctx, target, entity.RemoteReadMonotonic, entity.RemoteObservation{})
// found 为真且 value.Value.Founded() 时，value.Value 就是 AllianceMirror
```

要读到不旧于某次写的状态，把那次写应答的版本填进 `entity.RemoteObservation` 的 `StateVersion`。

### 进入后对账

自定义进入流程时，在进入成功后调一次：

```go
err := controller.RefreshMembership(ctx, playerID)
```

`controller` 用生成的 `controllers.FromRegistry(registry)` 取得。装了 [enter](../enter/README.md) 模块时这一步已经接好，见[和其他模块配合](#和其他模块配合)。

### 接自己的玩家驻留表

工程有自己的玩家驻留表时，实现 `PlayerBinding`，在联盟消费者启动之前发布 `PlayerBindingCapability`，替换缺省的静态归属判断：

```go
type PlayerBinding interface {
	Binding(context.Context, int64, int32) (int32, bool, error) // 入参 playerID、sid，返回 sid、是否迁移中、错误
}
```

game-demo 是这样接的，代码在它的 `internal/service/game/alliance.go`：

```go
if err := registry.Register(alliance.PlayerBindingCapability, myBinding); err != nil {
	return nil, err
}
return allianceruntime.Start(registry)
```

模块的运行期入口 `Start` 缺省由工程自动启动。game-demo 在工程清单里关掉了这个模块的自动启动，改成上面这样先发布适配、再手动启动，避免起两份消费者。

## 联盟服务 RPC

接口 `Alliance` 在 `internal/rpc/alliance/alliance.go`，能力名 `rpc.alliance`。除 `ReleaseReward` 和 `RefreshHome` 外，写方法的第一个业务参数都是 `requestID`：调用方为一次用户操作生成一个，重试时保持不变。`callerID` 和 `callerSID` 取自调用方已认证的会话。`target` 是完整实体号，用 `AllianceTarget(allianceID)` 或 `GuardTarget(playerID)` 构造，两个函数在 `internal/rpc/alliance/service.go`。

下表省略每个方法开头的 `ctx context.Context` 和返回值里的 `error`。

### game 调用的写方法

| 方法 | 参数 | 应答 | 作用 |
| --- | --- | --- | --- |
| `Found` | `requestID, callerID, callerSID, name, openJoin` | `Reply` | 建盟。不带路由，任意实例都能接，联盟建在接到请求的实例上 |
| `Apply` | `requestID, callerID, callerSID, target` | `Reply` | 申请加入 |
| `Approve` | `requestID, callerID, callerSID, target, applicantID` | `Reply` | 盟主批准 |
| `Reject` | `requestID, callerID, callerSID, target, applicantID` | `Reply` | 盟主拒绝 |
| `Join` | `requestID, callerID, callerSID, target` | `Reply` | 加入开放的联盟 |
| `Leave` | `requestID, callerID, callerSID, target` | `Reply` | 退出。最后一名成员是盟主时即解散 |
| `Kick` | `requestID, callerID, callerSID, target, memberID` | `Reply` | 盟主踢人 |
| `Transfer` | `requestID, callerID, callerSID, target, newLeaderID` | `Reply` | 转让盟主 |
| `Donate` | `requestID, callerID, callerSID, target, amount` | `Reply` | 记入联盟资金。捐赠 Saga 在扣完道具之后调它 |
| `DeclareWar` | `requestID, callerID, callerSID, target, enemyID` | `Reply` | 盟主宣战。没有客户端入口 |
| `ClaimReward` | `requestID, callerID, callerSID, target` | `RewardReply` | 标记本周期奖励已领。`target` 是调用者的守卫 |
| `ReleaseReward` | `target, claimRequestID` | `GuardReply` | 撤销 `claimRequestID` 做的那次领奖标记 |
| `RefreshHome` | `target, playerID, joinRequestID, expectedSID, nextSID` | `HomeReply` | 修正成员的通知地址。只更新指定入盟批次、仍等于 `expectedSID` 的记录 |

### 读方法

| 方法 | 参数 | 应答 | 作用 |
| --- | --- | --- | --- |
| `Info` | `target` | `Reply` | 权威读一个联盟 |
| `Guard` | `target` | `GuardReply` | 读守卫原样，不做校正 |
| `Membership` | `target` | `GuardReply` | 按名单校正守卫后，回答玩家在哪个联盟 |
| `Result` | `target, requestID` | `ResultReply` | 查某个 `requestID` 的结果。`Found=false` 表示从没裁决过，重发是安全的 |

### 联盟服务实例之间的方法

game 进程不需要调这些：`Establish`、`ReserveGuard`、`ResolveGuard`、`ClearGuard`、`AcknowledgeWar`、`Settle`。

### 一次调用的四种结果

| 结果 | 含义 | 调用方该做的 |
| --- | --- | --- |
| 成功 | 带联盟的新状态和版本 | 用应答展示 |
| 业务拒绝 | `alliance_*` 拒绝码，或实体不存在。对这个请求号是最终结果 | 不要重试 |
| 没有执行 | 没有实例应答、可重试、或改投后仍没到属主 | 用同一个请求号重发 |
| 结果未知 | 超时或内部错误 | 调 `Result`，或者用同一个请求号重发，直到得到成功或拒绝 |

`game/modules/alliance` 的 `Answer(err)` 把这四种结果映射成客户端码，见[错误码](#错误码)。

## game 侧的代码

### Controller

`game/controllers/alliance.go`，经生成的 `controllers.FromRegistry` 取得。

| 成员 | 作用 |
| --- | --- |
| 13 个 `Handle…` 端点 | 对应 13 个请求协议 |
| `RefreshMembership(ctx, playerID) error` | 进入或重连后对账玩家的展示副本和通知地址 |

### 组件

| 实体 | 组件类型号 | 取得方式 | handler 的目标参数 |
| --- | --- | --- | --- |
| `Player` | `alliance.CompTypeAlliance` | `Alliance()`，方法 `AllianceID()`、`SetAlliance(id)` | `view.IAllianceEntity` |
| `Alliance` | `allianceroster.CompTypeAllianceRoster` | `AllianceRoster()` | `view.IAllianceRosterEntity` |
| `AllianceMember` | `allianceguard.CompTypeAllianceGuard` | `AllianceGuard()` | `view.IAllianceGuardEntity` |

类型号和工厂登记都在各自的组件包里：`game/components/alliance`、`game/components/allianceroster`、`game/components/allianceguard`。

### game 侧的 Nest handler

都在 `game/handler/`。

| handler | 作用 |
| --- | --- |
| `handlerPlayerAlliance` | 读展示副本 |
| `handlerShowAlliance` | 改展示副本。`replaces` 非零时只替换指定的旧联盟 |
| `handlerStartAllianceOp` | 在 `Player` 事务里启动 Saga |
| `handlerAllianceDebit` | Saga 的背包扣除步骤 |
| `handlerAllianceCredit` | Saga 的背包放入步骤 |

### `game/modules/alliance` 包

| 名字 | 作用 |
| --- | --- |
| `Answer(err)` | 把 RPC 错误映射成客户端码 |
| `Binding(ctx, registry, playerID, sid)` | 查玩家当前归属的 game 实例 |
| `BusinessKey`、`RequestID` | 幂等键的格式 |
| `State`、`Encode`、`Decode` | Saga 载荷 |
| `Deadline` | Saga 期限，10 分钟 |
| `PlayerBinding`、`PlayerBindingCapability` | 自有驻留表的接入点，在 `binding.go` |
| `CoinItemID` | 建盟和捐赠用的背包道具号，在 `rules.go` |

### `game/modules/alliance/runtime` 包

| 名字 | 作用 |
| --- | --- |
| `Start(registry)` | 运行期入口。启动 Saga 步骤消费者和成员通知处理，返回停止函数 |
| `AdmitPlayerStep` | Saga 原生步骤进 Nest 之前的归属准入。自定义消费者可以复用 |

模块没有“入盟后”“退盟后”的业务回调登记点。

## 运维命令

命令登记在联盟服务进程的 ops `/admin` 上，代码在 `internal/service/alliance/admin.go`。

| 命令 | 参数 | 作用 |
| --- | --- | --- |
| `alliance.info` | `{alliance_id}` | 权威读一个联盟 |
| `alliance.guard` | `{player_id}` | 读一名玩家的守卫 |
| `alliance.transfer` | `{ids, to_sid}` 或 `{count, to_sid}` | 把本实例拥有的联盟和守卫迁给另一个实例。`ids` 是完整实体号。在交出的那个实例上执行 |
| `alliance.stop_founding` | 无 | 本实例不再接新的建盟请求。它已拥有的联盟照常服务 |

`alliance.transfer` 的结果里，`pending` 是还有未结预约的守卫，等它们结清后再执行一次。`more=true` 表示命令在期限前停下了，再执行一次。

缩容一个实例分三步：先 `alliance.stop_founding`，再反复 `alliance.transfer {count, to_sid}` 直到它什么都不拥有，最后停掉它。

## 数据

| 数据 | 位置 | 内容 |
| --- | --- | --- |
| `PlayerDao.Alliance` | `AllianceState{ID}`，`db/def/player_alliance.go`，`persist,sync` | 玩家所在联盟号的展示副本，下发给本人 |
| `PlayerDao.SagaReceipts` | 清单的 `sagas[].receipts` | Saga 原生步骤的回执，和背包变化在同一笔事务里 |
| `AllianceDao` | 集合 `alliance`，`db/def/alliance.go` | 见下表 |
| `AllianceMemberDao` | 集合 `alliance_member`，`db/def/alliance_member.go` | 玩家的守卫：所在联盟、入盟请求号、待定预约、上次退盟时间、已领奖励的周期、请求回执。不生成镜像快照 |
| `AllianceMirror` | `game/entities/alliance/mirror.go` | game 侧只读镜像：名称、盟主、是否开放、资金、成员、申请人、交战列表 |

`AllianceDao` 的字段：

| 字段 | 内容 |
| --- | --- |
| `Name` | 联盟名 |
| `LeaderID` | 盟主。0 表示没建成或已解散 |
| `OpenJoin` | 是否开放加入 |
| `Funds` | 资金 |
| `CreatedAtUnix` | 建盟时间，秒。解散后保留，标记这个号用过 |
| `Members` | 玩家号到席位：角色、加入时间、`HomeSID`、贡献、入盟请求号 |
| `Applications` | 待批申请 |
| `Wars`、`WarAcks` | 交战记录，以及跨实例宣战里还在等对方确认的记录 |
| `Requests` | 请求回执 |

## 配置

联盟服务的配置段 `alliance.*`，写在 `configs/service/config.alliance.yaml`，声明在 `internal/rpc/alliance/settings.go` 的 `Settings`。

| 键 | 缺省 | 范围 | 含义 |
| --- | --- | --- | --- |
| `max_members` | 100 | 1 到 500 | 每个联盟的成员上限。500 是硬上限 |
| `reservation_ttl` | 30s | 至少 1s | 跨实例入盟时守卫预约的期限。到期后守卫去问联盟结果 |
| `receipt_retention` | 168h | 至少 1h | 请求回执保留多久 |
| `rejoin_cooldown` | 0s | 至少 0s | 退盟或被移出后多久不能再入盟。0 表示关闭 |
| `reward_item_id` | 1002 | 至少 1 | 领奖发的道具号，是 game 道具表里的号 |
| `reward_count` | 5 | 1 到 9999 | 一次领奖发多少个 |
| `reward_period` | 24h | 至少 1m | 成员每个周期能领一次。周期从 Unix 纪元起按业务时钟划分 |

联盟服务不读 game 的道具表。`reward_item_id` 填了 game 不认识的道具时，发奖步骤会拒绝，Saga 随后撤销领奖标记。

写在代码里、留给工程改的常量：

| 常量 | 位置 | 缺省 | 含义 |
| --- | --- | --- | --- |
| `CoinItemID` | `game/modules/alliance/rules.go` | 1003 | 建盟和捐赠用的背包道具号 |
| `allianceFoundCost` | `game/controllers/alliance.go` | 100 | 建盟费 |
| `MaxNameBytes` | `game/modules/alliancerule/alliancerule.go` | 48 | 联盟名最大字节数 |
| `MaxWars` | 同上 | 8 | 同时交战的联盟数上限 |
| `RoleMember`、`RoleLeader` | 同上 | 1、2 | 角色 |

## 错误码

业务拒绝定义在 `internal/errors/alliance.go`。同一个 `requestID` 重发会得到相同的拒绝，重试没有用。

| 码 | 含义 |
| --- | --- |
| `alliance_name` | 名字为空白、超过 48 字节、含控制字符或非法 UTF-8 |
| `alliance_missing` | 联盟不存在，或玩家不在这个联盟里 |
| `alliance_full` | 成员数到了 `alliance.max_members` |
| `alliance_denied` | 调用者的角色不允许这个操作 |
| `alliance_membership` | 玩家已在某个联盟，或正被另一个联盟接收 |
| `alliance_application` | 没有这份申请，或者已经申请过 |
| `alliance_leader` | 盟主要先转让才能退出或被移出 |
| `alliance_amount` | 捐赠数量不是正数或溢出 |
| `alliance_cooldown` | 离开联盟的时间太近 |
| `alliance_war` | 已和对方交战、交战数到上限，或向自己宣战 |
| `alliance_expired` | 入盟请求随守卫预约到期而作废，不会再生效 |
| `alliance_reward` | 本周期的联盟奖励已经领过 |

给客户端的四个状态码，各自一个文件：

| 码 | 含义 | 客户端该做的 |
| --- | --- | --- |
| `alliance_busy` | 请求没有执行。常见原因是联盟实例正在启动或恢复 | 原样重发 |
| `alliance_moved` | 联盟或玩家正在迁移，请求没有执行 | 原样重发 |
| `alliance_pending` | 结果未知，可能已经生效 | 显示“处理中”，原样重发同一帧会从回执得到答案 |
| `alliance_view_missing` | 联盟不存在，或玩家不在任何联盟 | 不要重试 |

其他：

| 码 | 含义 |
| --- | --- |
| `alliance_request_invalid` | RPC 请求无法解码、缺请求号，或目标种类不对。定义为 `internal/rpc/alliance/alliance.go` 的 `ErrRequestInvalid` |
| `bag_short` | 背包道具不足。这是 `bag` 模块的码，直接返回 |

## 一致性

### 请求号和回执

联盟服务的每个写都带请求号。回执和变更在同一笔事务里提交，同一个请求号重发得到相同结果，拒绝也一样。回执保留 `receipt_retention`。

### 三个 Saga

| Saga | 步骤 | 被拒时的补偿 |
| --- | --- | --- |
| `alliance_found` | `debit` 扣建盟费，`found` 建盟 | 退费 |
| `alliance_donate` | `debit` 扣道具，`donate` 记入资金和贡献 | 退还道具 |
| `alliance_reward` | `claim` 标记已领，`grant` 发道具 | 撤销标记 |

Saga 不是一笔事务。扣费和建盟或捐赠之间、标记领奖和发奖之间有中间状态，靠补偿收敛。`Player` 侧的步骤按 sid 路由，回执和背包变化在同一条持久记录里，重投不会多扣或多发。联盟侧的步骤靠 RPC 请求号去重。

Saga 期限 10 分钟。超时后失败，已完成的步骤会被补偿。

启动 Saga 时对道具数量的检查只是预检，真正的扣除在后面的步骤里。这期间道具被花掉，Saga 会失败，不需要补偿。

### 持久级别

| 写 | 级别 | 效果 |
| --- | --- | --- |
| game 侧原生步骤 `AllianceDebit`、`AllianceCredit` | `durability=pipelined` | 结论先持久，再交给协调器 |
| 建盟 `AllianceFound`、`AllianceEstablish`，守卫预约 `GuardReserve` | `durability=pipelined` | 同上 |
| 捐赠 `AllianceDonate` | `durability=pipelined` | 同上 |
| 领奖和撤销 `GuardClaimReward`、`GuardReleaseReward` | `durability=pipelined` | 同上 |
| 加入、申请、审批、踢人、转让、宣战、守卫确认与清理、名单裁决、通知地址、展示副本、`StartAllianceOp` | 缺省 async | 进程崩溃不丢已回复的修改 |
| 只读 `AllianceInfo`、`AllianceReceipt`、`GuardInfo`、`GuardReceipt` | `durability=memory` | 仍在 Nest 实体锁内执行，不取回滚快照，不写 WAL |

联盟和守卫是 Remote 托管实体，它们的 pipelined 写走 strict 路径：回复在 WAL fsync 和 Remote 持久结论之后。

`StartAllianceOp` 不改 `Player`，启动意图随这笔记录经 outbox 送出。

新增 handler 时注意：裸 `//roost:nest` 的缺省是 `rollback=state`、`durability=async`，和 `memory` 不是一回事。带状态推进、回执写入或引用校正的入口要保持写事务声明，不要标成 `memory`。

### 跨实例入盟和宣战

一名玩家的守卫和他要加入的联盟可能在不同的联盟服务实例上。入盟先预约守卫，再由联盟名单裁决，最后确认守卫。中途失败由预约期限或下一次请求修复，守卫不会只凭时钟单方面释放。

同一个实例上的多实体写仍在同一笔 Nest 事务里。跨实例宣战先记本方，对方一侧最终补上。

### 展示副本、通知和镜像

展示副本靠三件事更新：玩家自己的操作、成员通知、进入时的对账。成员通知只发给在线玩家，至多发一次。镜像读是最终一致的，写后带 `MinVersion` 可以读到不旧于那次写的状态。成员守卫不生成镜像。

### 进入时的对账

`Controller.RefreshMembership` 的全部查询共用 1 秒预算。它先查玩家当前归属和权威的 `Membership`，再经 Nest 更新 `Player` 的展示副本。只有确定守卫实体不存在时才清空展示。超时或服务不可用时保留展示，把错误交给调用方记录，不阻塞登录。

联盟成员可以换服。对账拿到相同入盟批次的镜像后，经 `RefreshHome` 比较入盟请求号和旧的 `HomeSID`，再更新通知地址。退盟重入、旧 SID 已被替换这两种情况不会被迟到的请求改写。`HomeSID` 只是通知的投递提示，不参与写权限。

## 改规则

| 想改什么 | 改哪里 |
| --- | --- |
| 建盟费、货币道具 | `game/controllers/alliance.go` 的 `allianceFoundCost`，`game/modules/alliance/rules.go` 的 `CoinItemID` |
| 成员上限、奖励、冷却 | 联盟服务配置的 `alliance.*` 键，不用改代码 |
| 谁能看申请人列表 | `HandleAllianceRoster` 里那一处筛选。缺省只给镜像里的盟主 |
| 盟主什么时候能退 | `game/components/allianceroster/allianceroster.go` 的 `CheckRemoval` 和 `Remove`。缺省是还有别的成员时拒绝，只剩自己时退出即解散 |
| 名字规则 | `game/modules/alliancerule/alliancerule.go` 的 `ValidateName`。端点和联盟服务用同一个函数 |
| 玩家归属判断 | 实现 `PlayerBinding` 并发布 `PlayerBindingCapability` |

要再加一个只改联盟的客户端入口，新增协议和端点，照 `game/controllers/alliance.go` 的 `manageAlliance` 写：

1. 用 `alliance.RequestID` 生成请求号。
2. 用 `controller.allianceBoundSID` 核对归属。
3. 用 `controller.allianceRPC()` 取客户端，调对应的 RPC 方法。
4. 用 `allianceRefusal` 和 `allianceReply` 组应答。

权限判断留在联盟服务的 handler 里，端点不要读镜像判断角色。

下面这些不建议改：`internal/rpc/alliance/` 下的守卫预约与对账（`guard.go`、`membership.go`）、所有权迁移（`transfer.go`），以及请求回执 `alliancerule.Execute`。

## 和其他模块配合

- 装了 [enter](../enter/README.md)：`with/enter/game/controllers/alliance_enter.go` 经 `gamelogin.OnEntered("alliance", …)` 在每次进入或重连后调 `RefreshMembership`。失败只记日志，留到下次进入再试。
- 装了 [rehome](../rehome/README.md)：`with/rehome/game/modules/alliance/rehome.go` 把归属查询换成 `rehome.Binding`。Saga 的 `Player` 步骤进 Nest 之前先核对玩家当前在哪个 game 实例：换服中就退回等待，已换服就改投到当前 sid，结果未知时重投、不放行。没装 rehome 的工程用可信会话或持久载荷里的静态 sid。
- [activity_alliance](../activity_alliance/README.md) 依赖它，在 `Alliance` 实体上追加活动状态和组件。
- [quota_alliance](../quota_alliance/README.md) 依赖它，在联盟服务里给每个联盟加一份全体成员共享的消费次数额度。
- 别的模块没有 `with/alliance`。
- game-demo 把货币道具换成它已有的道具 9001，并在 `internal/service/game/alliance.go` 里先发布自己的归属适配，再手动启动模块的运行期入口。

## 日志

联盟服务在这些操作成功后写日志：建盟、申请、审批、入盟、退盟、踢人、转让、捐赠、领奖、宣战确认，以及实际的成员变更。记录业务键、玩家、联盟、数量、版本或重放标记。代码在 `internal/rpc/alliance/` 的 `guard.go`、`membership.go`、`service.go`、`war.go`。

玩家的成功操作用 `slog.InfoContext`，没有 ctx 时用 `Info`。低频的运维和生命周期事件用 `Debug`。

成功日志在提交返回之后才写。请求重放时同一条确认可能再写一次，所以不要拿它当资产流水。

## 测试

```sh
roost module verify alliance
```

自带用例是离线的。每个实例的 Nest 引擎、生成的 Sender 与分发、handler 与实体规则、生成的路由 RPC 客户端和服务端处理是真实的。总线是进程内的测试总线，Remote 所有权表和提交器是内存替身。Saga 用例里没有真实的协调器，用例按协调器的顺序逐步调用步骤函数，联盟服务一侧是桩。

`internal/service/alliance` 的 `TestAllianceStopFoundingSendsNewAlliancesToTheOtherInstances` 有两种跑法。设了 `ROOST_DATAENGINE_IT_NATS_URL` 时在真实 NATS 上跑，入口是 `scripts/test-demo-generated.sh`。没设时跑在进程内的队列组替身上，`roost module verify` 走的是这一种，这时队列组本身的行为是替身的。

真实进程的端到端用例用仓库里的脚本跑。它们需要 `scripts/mirror-local.sh` 起的私有依赖环境，带 toxiproxy。不要指向共享环境，用例会断开 Redis 代理。

```sh
scripts/test-alliance-e2e.sh    # 缺省集合，包含换服用例 TestAllianceE2ESocialRehome
scripts/test-social-real.sh     # 只跑队伍、组队邀请、匹配和换服这四条
```

## 限制

### 功能范围

- 宣战没有客户端入口。联盟服务有 `DeclareWar`，但没有结束战争的方法，一条宣战记录会永久占用双方各自 8 个交战名额中的一个。要用的话，先在联盟服务补上结束战争，再照 `HandleKickAllianceMember` 加端点。
- “交战”只是一条记录，模块不赋予它任何效果。
- 解散只有一条路：盟主作为最后一名成员退出。没有“一键解散”，盟主要先把别的成员踢出，或者等他们退出。
- 解散后的联盟没有盟主。`Info`、申请、加入、捐赠一律答 `alliance_missing`，镜像读答 `alliance_view_missing`。待批申请随解散清空，不通知申请人。
- 解散时资金不退还、不结算。交战记录留在双方的记录里，对方仍占一个交战名额。
- 解散的联盟记录不删除，它的号不会再被建成另一个联盟。它仍是联盟服务启动时预加载的一个实体，量大时计入预加载耗时。
- 申请不占用守卫。玩家可以同时向多个联盟申请，也可以在申请期间加入或创建别的联盟。之后的批准会被拒（`alliance_membership`），那份申请留在原处等盟主拒绝。
- 申请人不能撤回申请，被拒绝时没有通知。待批申请数没有单独的上限，每名玩家在一个联盟至多一份。
- `AllianceRoster` 的申请人列表按镜像里的盟主下发。镜像滞后时，刚接任的新盟主可能要过一会儿才看得到。
- 没有这些功能：联盟列表与搜索、联盟聊天、职位体系、联盟等级与科技、改名、改“是否开放加入”。`AllianceID` 从哪里来要工程自己提供。角色只有盟主和成员两种。
- 联盟名不查重、不查敏感词，只拒绝空白、超过 48 字节、含控制字符或非法 UTF-8 的名字。需要的话改 `ValidateName`。
- 联盟资金只增不减，没有花费入口。
- 数量上限：成员数受 `alliance.max_members` 限制，硬上限 500，因为整份名单是一个文档整体写入。同时交战至多 8 个联盟。领奖每个 `reward_period` 一次。每次捐赠数量是正的 `int32`。
- 改 `reward_period` 会让周期号跳变。改长之后，领过的成员要等新周期号超过原来的值才能再领。

### 一致性

- 回执过了 `receipt_retention` 之后，同一个请求号会被当作新请求执行。调用方的重试窗口要短于它。
- 有两种补偿失败要人工处理。一是退费或退还捐赠时背包放不下，协调器会把 Saga 标成需人工。二是联盟步骤在 Saga 已经放弃之后才成功：结果保留，道具已退，只记一条警告日志，玩家可能白得一个联盟或一笔贡献。
- 成员通知可能丢。在线玩家没收到时，展示副本要等下一条通知、他自己的联盟操作或下次进入时的对账才更新。
- `HomeSID` 的查询和修正不是一笔事务。玩家快速往返换服后可能暂时留下旧的通知地址，由后面进入时的对账继续修正。
- 整机掉电时，async 的写可能丢掉最后一个组提交间隔里已经回复的修改，靠请求号回执和守卫的惰性校正收敛。守卫预约是 pipelined 的，所以守卫只会多占、不会少占。其余跨实例写在掉电中丢失时，按代码推断也只会让守卫多占、由校正修复，但这一点没有用掉电场景验证过。
- 启动 Saga 的那笔记录在掉电中丢了的话，客户端拿到的 `SagaKey` 会一直查不到进展。重发同一帧即可。

### 容量和运维

- 同一个联盟的请求逐个处理，热点联盟的吞吐就是单个请求耗时的倒数。量级参考：`Info` 约每秒 100 次，`Join` 约每秒 10 到 12 次。要更高只能缩短单个事务。
- 请求的先后顺序只在一个接收实例上成立。改投、缩容迁移和调用方并发发出的请求不保证顺序。
- 不要在联盟或守卫的 handler 里同步调用发往同一个实体的 RPC。它会排在自己后面，一直等到超时。
- 联盟和守卫没有空闲卸载。守卫按玩家增长，每个已加载的实体每 10 秒续期一次路由登记，长时间运行后续期量会一直涨。
- Redis 不可用时路由查找回退到所有权记录，每次缓存未命中多一次 Mongo 点读。请求会变慢，但仍能完成。
- 一个联盟实例死掉又没有用同一个 sid 拉起时，它拥有的联盟和守卫会一直答 `alliance_busy`，也没法用 `alliance.transfer` 迁走。把同 sid 的实例拉起来。
- 联盟在启动时预加载，预加载完成前路由请求得到 `alliance_busy`。起服时间和内存随本实例拥有的联盟数线性增长。按只有几个成员的小联盟算，量级约 1.4 毫秒一个。成员多的大联盟文档更大，起服耗时和内存要按自己的数据量实测。
- `alliance.stop_founding` 不能撤销，重启进程才恢复接建盟请求。

### 测试没有覆盖的

- `roost module verify` 的用例是离线的，真实进程用例只在单机上跑，见[测试](#测试)。跨机部署和独立 Gate 接入没有覆盖，上线前要自己压测和演练。
- 换服交出之后源服被强杀，恢复要靠玩家再从源服登录一次来触发，不会无人介入自动完成。
- 换服在 account 提交之后、源服删档之前被强杀：account 归属和玩家入口仍然唯一，但源服留下的旧档不保证因为玩家登录而自动清掉，旧副本上的定时器和其他写入是否都被隔开也没有验证。这段窗口的处理看 [rehome](../rehome/README.md) 模块的“源服重启之后的恢复”一节。
