# Game 侧的可信开局后端

`roomrun` 是可选接线，不改普通业务房间的默认玩法。一个配置键只对应一个后端；玩家不能选择 owner、地址、场景文件、玩法工厂、刚体或 Relay 账号。`MinPlayers` 在只读 `Plan` 阶段校验，0 等同于 1；不要求坐满。Host 必须在冻结名单里。未知 mode、负数/重复席号、缺少座位映射、重复或缺失账号都拒绝，不降级到另一后端。

## Gate 直达 FPS owner（可选）

`Config.FPS` 接受 `[]FPSDeployment`。为每个 mode 配置固定 owner 进程、`FPSConfig.SlotSeats`、组摘要及期限，把 `node.Owner(ownerID)` 和 `node.Gates()` 注入 Game。已提交的 `RoomAccess` 只从当前 GameIngress 读 Binding；未知结果重试原 Grant，Disconnected/Reconnect 精确回收前一席位代际。End 先冻结 owner，再从清单撤销所有 Gate 安装（含回执未知），并非只删 Game 本地缓存。可在同一绑定跨多局，不改变旧 PhysX/Jolt 的输入契约。详见[实际可执行的装配](fps_test.go)和[接入验收记录](../../wiring/fpsroute/state_push_integration_test.go)。

要让开房受节点容量保护，在上述服务间适配器中选择 [`reserved` 并检查全部参与节点](../../wiring/fpsroute/capacity.go)。无需替换 `roomrun.FPS`；`roomrun.ErrNodeCapacity` 是可映射的容量拒绝，不等于开房 RPC 超时，后者只能按原轮次重试/End。

## 在业务 Game 注册

在业务 Mod 的 `Provide(r *app.Registry)` 中构造下列配置并注册。`physicsroom` 在此指 `service/physicsroom`，`lobby` 指 `service/lobby`。配置来自**服务端**，可在部署启动时从受限模式表读取；无需把路径、服务参数或计划字段加入客户端 PB。下面假设业务已取得三个依赖：

- `b` 是 `app.Lookup[bus.IBus](r, mods.ModBus)` 得到的 NATS 总线，Mod 依赖名是 `mods.ModNats`，不是总线能力名。
- `managed` 是 `roomrun.ManagedLobby`：例如 `app.Lookup[*lobbywiring.Lobby](r, lobbywiring.CapabilityName)` 返回值的 `Service`，它必须与运营中的 Lobby/Relay 使用相同的房间目录、发现、命令主题、签名密钥和游戏规则；至少一个 Relay 须设置 `relay.managed_rooms: true`；配套 Lobby Server 负责验票与报告，命令/回执 NATS 主题只向可信服务开放。托管模式支持普通 TCP/WebSocket，不会把要求 DL1 的模式降级为普通房。也可以注入业务已提供的可信远程代理；本包**没有**把管理 API 暴露到玩家 HTTP，也没有自动建立远程 Lobby 管理 RPC。只有物理模式时后二项依赖可传 nil。
- `resolve` 是 `roomrun.AccountResolver`。有身份侧读权限时用 `roomrun.RoleAccounts(roleReader, accountReader, accountsRPC)`，其中前两个是 account **已有的** `Roles`、`Accounts` 只读存储（例如 account RedisStores），后一个是已发布角色的 `RoleOnServer` 能力。它交叉核对 PlayerID、所属账号、游戏和已发布的服务端角色。Game 不应为此得到身份库写权限；也可对接已有的可信身份读服务，或读取服务端从已认证角色建立的映射。没有这些事实时应拒绝，不使用 PlayerID 的字符串、客户端账号、Token 或 SessionID 猜测。

```go
cfg := roomrun.Config{
    Physics: []roomrun.PhysicsConfig{
        {Mode: "phys-arena-v1", OwnerSID: 7801, MinPlayers: 2,
            Timeout: 2*time.Second, OpenWindow: 30*time.Second, Lifetime: 10*time.Minute,
            Scene: arenaSpec, SlotBodies: map[int32]uint64{1: 41, 2: 72, 3: 91}},
        {Mode: "dragon-v1", OwnerSID: 7801, MinPlayers: 1,
            Timeout: 2*time.Second, OpenWindow: 30*time.Second, Lifetime: 10*time.Minute,
            Scene: physicsroom.Spec{Play: "jolt-dragon"},
            SlotBodies: map[int32]uint64{1: 1, 2: 2, 3: 3, 4: 4, 5: 5}},
    },
    Relay: []roomrun.RelayConfig{{Mode: "party-v1", Game: "party", LobbyMode: "duos",
        MinPlayers: 2, Transport: lobby.TransportTCP, Timeout: 3*time.Second, Lifetime: 10*time.Minute}},
}
backends, err := cfg.Build(b, managed, resolve)
if err != nil { return err }
return backends.Register(r)
```

`arenaSpec` 是部署已审核的 `physicsroom.Spec`，含 `Bodies/Players` 和关卡所用的 `Rigs/Motions/Joints/Regions/Spawns/DefaultSpawn/Flow`；可从 `gameplay/physics.DecodeLevel` 解出的对应字段复制。`SlotBodies` 不按名单顺序猜，也不要求连号。PhysX 映射必须是 `Players` 中的动态刚体；组内只允许控制根体。Jolt 只给已在该 owner 登记的 `Play`，房主侧按固化的 `PlayerID → 玩法席位` 验证 Join。两个模式可同 SID，前提是该 owner 同时支持所选的引擎/场景和绝对期限围栏。不要将普通房间 API 直接开放给玩家。

应用的 `RegisterServer(..., businessProviderMod, ...)` 安装这个 provider；消费方用 `app.Lookup[*roomrun.Registry](r, roomrun.Capability)`，能力名为 `roomrun.backends`。也可用 `NewRegistry(map[string]Backend{...})` 装配自有后端。登记**只对这个 App 实例**有效，不覆盖其他 Game，不会自动注册任何默认模式。

## 业务调用和玩家入口

1. 业务先核对开局权限，取席号从 1 起的当前名单；`Request.Key` 必须是从不复用的**局**标识，而非可复用房号。`Lookup(mode)` 不成功就拒绝。可并发做只读 `Plan`，但只有事务中胜出的那份计划允许用于 `Open`。重试从私有 DAO 读原字节，不重新 Plan，不重新分配 Key。
2. `Open(ctx, plan)` 成功后将 receipt 与该次 Starting 做 CAS，再置为 Running。只能将 `Access(ctx, plan, receipt, 已认证PlayerID)` 的结果单独回给该玩家；业务每次都有当前局、轮次、成员/连接/代际检查。**不要同步、广播或记录日志**中的 plan/receipt/Relay ticket。Jolt/PhysX 的 Access 返回展示信息 `mode, slot, body`（十进制字符串）和可选 `play`，不是 Rooms.Member。Relay 的 Access 返回当前实际账号的 `lobby.Ticket`，每次重新核实身份并向 Lobby 取票；拿到票不表示已建立连接。
3. 对于生成的 `room` 模块，Game 的 `PlayerIngressConfig.Seat` 可以这样接：

   ```go
   seat := backends.PhysicsSeat(ownerSID, room.ActivePhysicsRun(r))
   players, err := physicswiring.NewPlayerIngress(physicswiring.PlayerIngressConfig{
       Seat: seat, InputMessageID: physInput, FrameMessageID: physFrame,
       PlayInputMessageID: playInput, PlayFrameMessageID: playFrame,
   })
   if err != nil { return err }
   rooms, err := physicsroom.NewOwnerClient(b, ownerSID, rpcTimeout)
   if err != nil { return err }
   if err = players.Attach(rooms, gameIngress); err != nil { return err }
   ```

   这里 `room` 是**业务工程的** `game/modules/room`，不是物理服务。`gameIngress` 是此 Game 的 `*gateway.GameIngress`。沿用正式入口的 `Ready/OnActive/OnClosed` 以及业务 `Dispatch` 分流，只把分配的物理/玩法消息号转给 `players.Dispatch`；停止时先 `players.Close(ctx)` 排空再停总线。`ActiveRun` 接收完整认证 `gateway.Binding`，须查**当前且唯一的 Running 局及在席连接**；helper 再核对冻结成员、mode、SID、配置和 Ref。`PlayerIngress` 的 Join/Submit/Poll/Leave 必须使用同一固定 owner 客户端。不能让已有连接按消息号或客户端传来的房号切换 owner；若玩法部署在不同 SID，把 `Seat: seat` 改为 `Route: backends.PhysicsRoute(room.ActivePhysicsRun(r))`，手动装配改为 `players.Attach(nil, gameIngress)`，无需另建固定 `rooms`。也可作为 Mod 使用，`RouteDependencies` 列出提供后端目录等能力的部署 Mod。第一次解析成功就把 owner client 与 Ref/刚体绑定到该连接；后续 Submit、Poll、Leave 不会重新选主。每条连接只在首次输入 Join，结束/换局时需结束旧输入通路并重连。`Member.Token` 不出 Game。
4. Finish 先持久化 Ending，禁止新 Access，再 `End(ctx, plan, receipt)`。Starting 回包丢失时 receipt 传空串。**只有 End 成功**可确认已结束；服务不可达或超时不算成功。并发的旧 Open 返回不得覆盖 Ending/Ended。网络调用应在 I/O 段，不能占着实体事务/锁等远端。

### 在生成 Game 的协议表登记玩法输入

使用同一个 Gate 连接处理登录、Room RPC 和局内输入时，不要把整个 dispatcher 换成 `players.Dispatch`。自有 Game 启动装配可用生成工程的 `internal/access/player.NewMod` 登记下列回调（`players` 是上面**同一个** `*physicswiring.PlayerIngress`）：

```go
access := accessplayer.NewMod(func(protocols *playeraccess.ProtocolRegistry, _ *app.Registry) error {
    return players.RegisterInputs(protocols)
})
```

这里的 `accessplayer` 是该工程的 `internal/access/player`，`playeraccess` 是 core 的 `infra/network/playeraccess`。把 `access` 用作这个 Game **唯一**的 `access.player` Mod，不与默认 `NewMod()` 并装。它会先登记生成的协议，再运行这个回调，最后封存注册表；重复请求号会中止启动。该方法只登记请求，不改变登录、Gate 的身份认证或部署已有的写闸门（判断角色是否允许在此 Game 发请求）。推送号也必须由部署分配并与整个客户端协议核对，不从示例抄号。

这不是自动部署：还需要在该 Game 装配后端目录，接好同一 `players` 的 `Ready`、`OnActive`、`OnClosed` 和关闭排空。保留既有登录激活通知和其他生命周期回调。没有暴露额外 registrar 的默认 `bootstrap.NewWithOptions` 不会自行增加这些路由；在业务维护的启动装配处传入，不手改生成的 `*_gen.go`。

## 超时、换代与部署边界

- 物理 Plan 固定 SID、`Describe` 实例和配置摘要；旧 owner 不识别绝对时间，Plan 拒绝。先升级 owner，再部署 Game。Owner 从同一个 spec 得到 `CreateBeforeUnixMilli`、`UntilUnixMilli`；两者零值仍是旧 JSON/MessagePack 以及相对寿命。过创建窗后，同一 spec 只可取回仍在世的原 Ref。分配前、世界发布前都由 owner 在准入锁内检查；模拟最迟到绝对结束点取消，已在途的回调仍需排空。
- 无回执的 End 可在窗口内取得/占住同一 Ref 再 Destroy；之后墓碑覆盖剩余创建窗。窗口后只能取回并销毁同一 Ref，或由原 owner 明确证明房间已无且不能再创建。即使 RPC 在队列里延迟超过墓碑寿命，也不能再建。进程重启由同一固定 SID 的 `Describe` 明确证明；不变更代际重开，不靠本地超时猜房间已死。需要单一 owner SID 所有权、同步的系统时钟；owner/总线长期不可达或玩法不退出时，Ending 会保持可重试，不虚报清理成功。
- Relay 的绝对 `UntilUnix`、可入场账号清单、初始 host、游戏、玩法和协议都来自同一计划；选 Relay、重放、按原实例验票和确认销房由 ManagedLobby 负责。客户端用本人的票直接连接票中地址，初始 Host 先入席；重连向业务 Game 重新领票。普通公开大厅的 `CreateRoom`/`JoinRoom` 不被用作兜底。正常提前结算先封住新入席，再等原 Relay 封房并断开活动 socket 的回执；达到计划的绝对期限后，Relay 也独立执行过期，目录按同一期限拒绝验票。各服要校时。
- 配置有内容指纹：不能把一局进行中的 `phys-arena-v1` 静默改成另一场景/SID、名单映射或策略。发布新配置时新增模式键（例如 `v2`），保留旧条目与原依赖直至旧局全部收尾。所有提供同一 mode 的 Game 要使用一致的部署配置。业务服务不可把客户端数据当作 plan/receipt；SHA 绑定是防串记录，不是签名或可公开使用的授权码。
