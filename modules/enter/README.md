# enter

客户端握手成功后要先“进入游戏”，游戏服才有这名玩家的 Player 实体来收玩法请求。enter 提供进入的协议与端点、只做一次的首次初始化，以及别的功能接进来的登记点。它不做鉴权，玩家是谁由握手的认证器决定，见 [login](../login/README.md)。

```sh
roost module add enter
```

没有依赖。安装时会一并执行 `roost add transport tcp`，并打开 `access.player.self_sync: true`。profile 和 rules 依赖它，装它们时会把它一起装上。

单装 enter 时真实客户端还连不上：生成的 `internal/access/player/tcp/auth.go` 是一律拒绝的桩，监听也没有打开。还要做两件事：

1. 装 login，或者自己实现 `auth.go`。
2. 打开监听：

   ```sh
   roost config enable player-tcp
   ```

没有配置表，也没有配置键。留给工程改的业务文件只有 `game/modules/login/enter_first.go`，缺省什么都不发。

## 客户端怎么进入

进入有两条路。一条会话走哪条，由它的 **claims** 决定。claims 是认证器在握手时写进会话的键值。判断只有一处：`game/modules/login/enter_create.go` 的 `CreateFirst(claims)`。

| 路 | 什么时候走 | `EnterGame` 做什么 | 新玩家的档在哪里建成 |
| --- | --- | --- | --- |
| 加载或创建（缺省） | 没有人调过 `RequireCreateFirst`，或者登记的规则对这条会话答 false | 加载 Player，没有就创建，然后提交首次初始化 | 第一次 `EnterGame` 里。玩家没有名字 |
| 先新建、再进入 | 登记的规则对这条会话答 true。login 的联动登记的是“用进服票据握手的会话” | 只进入已经建成的玩家。没建成答 `enter_need_create`，不创建档，不写任何字段 | 客户端先发 `EnterCreate{Name}`，一笔事务里起名、初始发放、建成 |

**建成**只有一个事实：档里的 `PlayerDao.Enter.Initialized`。有档而这个标记没置位，和没有档是一回事，都要新建。

客户端的顺序：

1. 握手成功。
2. 收到 `EnterStatus` 推送时照它做：`NeedCreate` 为 true 先发 `EnterCreate`，否则直接发 `EnterGame`。`Code` 非 0 通常表示本服此刻不服务这名玩家，比如 `login_elsewhere`、`rehome_moving`。这时服务器随后断开连接，客户端回到选服。
3. 等一两秒没收到推送，就直接发 `EnterGame`。得到 `enter_need_create` 再发 `EnterCreate`，然后重发 `EnterGame`。

### 协议

定义在 `protocol/def/enter_game.go`、`enter_create.go`、`enter_status.go`。

| 协议 | 类型 | 消息 | 说明 |
| --- | --- | --- | --- |
| `EnterGame` | 请求 / 应答 | `EnterGameRequest{}`，`EnterGameResponse{Code, Reason, First}` | 登录后的第一条请求。请求体为空，玩家是谁取自已认证的连接。`First` 为 true 表示这是新玩家的第一次进入 |
| `EnterCreate` | 请求 / 应答 | `EnterCreateRequest{Name}`，`EnterCreateResponse{Code, Reason}` | 新建请求。`Code` 为 0 表示建成了。`enter_created` 表示早就建成了，什么都没改。两种情况客户端都接着发 `EnterGame`。哪条会话都可以发它 |
| `EnterStatus` | 推送 | `EnterStatusPush{Code, Reason, NeedCreate}` | 会话激活后，服务器告诉客户端本服能不能进、要不要先新建。只有有人在会话激活时调了 `Announce` 才会推。login 与 enter 都装着时，由 login 的联动接上 |

## 用法

下面的 `gamelogin` 是 `<你的模块路径>/game/modules/login` 的导入别名。登记点都只能在 `init` 里调用。空名、nil、重名会直接 panic。执行时按登记名排序。

### 给新玩家发初始资源

改 `game/modules/login/enter_first.go` 的 `firstEnter`，直接调同一个实体上别的组件：

```go
func firstEnter(host view.PlayerEntity, nowUnixMilli int64) error {
	if _, err := host.Wallet().Add(100); err != nil { // 装了 wallet 时：送 100 金币
		return err
	}
	return nil
}
```

`firstEnter` 和“做过了”的标记在同一笔事务里，所以只发一次。用不留回执的入口就够了，比如 wallet 的 `Add`。返回错误时整笔回滚，玩家下次进入会再执行一遍。这里只能改当前玩家，不要发消息、调别的服务。

模块之间的联动不改这个文件。在自己的组件或 Player 上监听实体事件 `event.EnterFirst`，文件放在自己模块的 `with/enter/` 里：

```go
//roost:listen priority=5
func (c *Component) OnEnterFirst(ev event.EnterFirst) error {
	// 和首次初始化在同一笔事务里，只能改同一个 Player
	return nil
}
```

`priority` 大的先执行，缺省 0。同优先级时实体自己的监听在前，再按组件类型号。`roost generate` 会按这个顺序排好登记。现有的监听是 activity 40、casual 配方 30（写在 Player 上）、profile 20、attribute 10。

### 在玩家进入后顺带做事

上线登记、拉离线数据、推一帧，都属于这一类。在自己的包里登记一个**进入钩子**：

```go
func init() {
	gamelogin.OnEntered("名字", func(ctx context.Context, registry *app.Registry, entered gamelogin.Entered) error {
		return nil
	})
}
```

钩子在首次初始化提交之后、事务之外执行，每次进入都会调。失败只记一条 Warn，不让登录失败，下一次进入再调。

`Entered` 带 `PlayerID`、`Session`、`Claims`、`First` 和 `FirstAtUnixMilli`。`FirstAtUnixMilli` 是首次初始化提交时的业务时间，之后每次进入都是同一个值，可以当注册时间用。

### 在进入之前挡住某些玩家

封停、维护白名单、不归本服，都属于这一类。登记一条**进入前检查**：

```go
func init() {
	gamelogin.OnEntering("名字", func(ctx context.Context, registry *app.Registry, entering gamelogin.Entering) error {
		return nil // 放行。拒绝时返回 errcode.Define 出来的带码错误
	})
}
```

检查在加载或创建 Player 之前执行，只读。第一个拒绝就停下，端点把它的码答给客户端，不加载、不创建、不跑钩子。返回的错误不带码时，客户端只看到“服务器错误”。`EnterGame`、`EnterCreate`、`Announce` 用的是同一组检查。

### 让某类会话先起名再进入

1. 登记哪些会话必须先新建。全工程只能登记一条。装了 login 时它已经登记，不能再登记。

   ```go
   gamelogin.RequireCreateFirst("名字", func(claims map[string]string) bool { return false })
   ```

2. 名字的格式规则用 `gamelogin.OnCreating` 登记。它在建档之前执行，拒绝时什么都没写。
3. 要先有档才能做的事务外步骤用 `gamelogin.OnCreatePrepare` 登记，比如全服唯一占名。它必须可以重复执行。
4. 把名字写进档，在自己的组件上监听实体事件 `event.EnterCreate`。监听只能改同一个 Player。

装了 profile 时，第 2 到第 4 步已经由联动做好，见[和其他模块配合](#和其他模块配合)。

### 用自己的认证器时推送 EnterStatus

在自己的会话激活回调里，后台调 `game/controllers` 包的 `Announce`：

```go
Announce(ctx, registry, gamelogin.Entering{PlayerID: playerID, Claims: claims}, sessionID)
```

`Announce` 要读档，不能放在握手协程里。调用方自己限制同时在跑的数量，并给 `ctx` 带上期限。

它按情况推送：

- 进入前检查拒绝：推那个码，等 `StatusCloseDelay`（300 毫秒），再断开这名玩家在本进程的全部会话。
- 放行：推 `NeedCreate`。只有“先新建”的会话且玩家没建成时为 true。
- “先新建”的会话读档得到带码错误，比如删过档的 `entity_deleted`：推那个码，不断开。
- 判断不了：什么都不推，记一条 Warn。检查问不到权威、读档出错都属于这种情况。

### 改写进入端点

工程有自己的进入协议或进场步骤时，把加载和初始化包成 `load` 交给模块的骨架，不要复制检查、选路和通知。

- 只换加载方式：调 `Enter(ctx, registry, entering, load)`。顺序是进入前检查、`load`、进入钩子。
- 保留两条路：调 `EnterSession(ctx, registry, entering, Loads{LoadOrCreate, Existing})`。它按 `CreateFirst` 选一种 `load`。
- 进入后还要落位：调 `EnterSessionWithPlacement(ctx, registry, entering, loads, place)`。`place(ctx, entered)` 在初始化已提交、进入钩子还没跑时执行，拿到原请求的上下文和同一份 claims。只想记日志的进场错误在 `place` 里处理掉，返回 nil。
- 不想为落位复制控制器：服务启动时调 `InstallSessionPlacement(registry, place)`。它给这个服务实例的标准 `EnterSession` 登记一个落位动作，重复登记返回错误。自己传回调的 `EnterSessionWithPlacement` 不叠加这个动作。
- 新建同理：调 `Create(ctx, registry, creating, CreateSteps{Ensure, Commit})`。

game-demo 就是这样接的。它保留自己的请求、回包字段与消息号，把两种加载方式和进场步骤交给 `EnterSessionWithPlacement`。新号的出生点写在 `enter_first.go` 的首次初始化事务里。

这几个文件不要改：`game/modules/login/enter.go`、`game/modules/login/enter_create.go`，以及 `game/components/enter/enter.go` 里标记与发放同一笔事务的写法。执行顺序和“被拒绝的进入什么都没碰”靠它们保证。

### 在测试里隔离别的模块的登记

登记表是进程级的。各模块的 controller 与测试同在 `game/controllers` 一个包，同装的模块在 `init` 里登记的检查与钩子都在同一个测试二进制里。比如 rehome 的进入前检查在没有 Registry 时不放行，会让别的模块的进入场景被拒。

场景测试开头写一行，把登记表临时收窄到自己的登记名，用例结束时换回：

```go
t.Cleanup(gamelogin.KeepOnlyRegistrationsForTest("自己的登记名"))
```

它收窄五张表：进入前检查、进入钩子、新建前检查、新建步骤、`RequireCreateFirst` 的规则。名字没登记过会直接 panic。它只给测试用，用它的测试不能 `t.Parallel`。

## 参考

### 服务端函数

| 函数 | 文件 | 作用 |
| --- | --- | --- |
| `HandleEnterGame`、`HandleEnterCreate` | `game/controllers/enter.go` | 两个协议的端点 |
| `Announce(ctx, registry, entering, sessionID)` | `game/controllers/enter.go` | 调 `Assess`，把结果作为 `EnterStatus` 推给这条会话。进入前检查拒绝时推完再断开 |
| `Enter(ctx, registry, entering, load)` | `game/modules/login/enter.go` | 一次进入的骨架：进入前检查、`load`、进入钩子 |
| `EnterSession(ctx, registry, entering, Loads{LoadOrCreate, Existing})` | `game/modules/login/enter_create.go` | 普通端点的入口。按 `CreateFirst` 选一种 `load`，检查放行后执行，成功后跑钩子 |
| `EnterSessionWithPlacement(ctx, registry, entering, loads, place)` | `game/modules/login/enter_create.go` | 同一流程，多一个本次请求的落位步骤 |
| `InstallSessionPlacement(registry, place)` | `game/modules/login/enter_create.go` | 给本服务实例的 `EnterSession` 登记一个落位动作 |
| `Create(ctx, registry, creating, CreateSteps{Ensure, Commit})` | `game/modules/login/enter_create.go` | 一次新建的骨架，步骤见[一致性与重试](#一致性与重试) |
| `Assess(ctx, registry, entering, built)` | `game/modules/login/enter_create.go` | 算出该告诉客户端什么，返回 `Status{Code, Reason, NeedCreate}`。不推送，不断开 |
| `CreateFirst(claims)` | `game/modules/login/enter_create.go` | 这条会话是不是必须先新建。没有登记规则时总是 false |
| `RunEntering`、`RunEntered`、`RunCreating`、`RunCreatePrepare` | `game/modules/login` | 不经 `Enter` 和 `Create` 的工程自己调，分别执行四张登记表 |
| `KeepOnlyRegistrationsForTest(names...)` | `game/modules/login/enter.go` | 只给测试用，临时收窄登记表 |

### 登记点

这些都在事务之外执行。

| 登记点 | 文件 | 什么时候被调 | 失败的后果 |
| --- | --- | --- | --- |
| `OnEntering(name, Check)` 进入前检查 | `game/modules/login/enter.go` | 加载或创建 Player 之前。只读 | 第一个拒绝就停下，端点把它的码答给客户端。不加载、不创建、不跑钩子 |
| `OnEntered(name, Hook)` 进入钩子 | `game/modules/login/enter.go` | 首次初始化提交之后，每次进入都调 | 只记一条 Warn，不让登录失败，下一次进入再调 |
| `RequireCreateFirst(name, rule)` | `game/modules/login/enter_create.go` | 每次判断会话走哪条路 | 全工程只能登记一条，第二次登记 panic |
| `OnCreating(name, CreateCheck)` 新建前检查 | `game/modules/login/enter_create.go` | `EnterCreate` 里，进入前检查之后、建档之前。只读 | 带码拒绝，什么都没写。名字的格式规则放这里 |
| `OnCreatePrepare(name, CreateStep)` 新建步骤 | `game/modules/login/enter_create.go` | 空档建好之后、新建事务之前 | 这一次新建到此为止，玩家仍是没建成。必须可以重复执行。全服唯一占名放这里 |

检查与钩子拿到的 `Entering.Claims`、`Entered.Claims`、`Creating.Claims` 是会话的 claims。

### 事务内的扩展点

这些都在新玩家建成的那一笔 Player 事务里执行，持有同一把 Player 锁。它们只能改当前玩家的 DAO，不能调服务、发消息。返回错误时整笔回滚。

| 扩展点 | 定义或发布的位置 | 什么时候执行 | 用途 |
| --- | --- | --- | --- |
| `firstEnter(host, nowUnixMilli)` | `game/modules/login/enter_first.go`，归工程所有 | 两条路上建成时都执行，排在 `EnterFirst` 的监听之前 | 工程的初始发放 |
| 实体事件 `event.EnterFirst{NowUnixMilli}` | 定义在 `game/event/enter.go`，由 `game/modules/login/enter_first.go` 的 `GrantFirstEnter` 发布 | 两条路上建成时都发布一次，排在 `firstEnter` 之后 | 别的模块的首次初始化。失败时整笔回滚，下次再做 |
| 实体事件 `event.EnterCreate{Name, NowUnixMilli}` | 定义在 `game/event/enter.go`，由 `game/components/enter/enter.go` 的 `Create` 发布 | 只在 `EnterCreate` 那条路的新建事务里，排在首次初始化之前 | 把名字写进档案。失败时整笔新建回滚 |

`NowUnixMilli` 是这条 Nest 消息冻结的业务时间。

### Nest handler 与 Sender

handler 在 `game/handler/enter_*.go`，都不对客户端开放，目标参数是生成的 `view.IEnterEntity`。Sender 在 `game/handler/syncsender`。

| handler | Sender 调用 | 回滚 | 作用 |
| --- | --- | --- | --- |
| `handlerEnterInit` | `NewEnterInitSender(client).Sync_EnterInit(ctx, entityID)` | `rollback=undo` | 加载或创建那条路的首次初始化。返回 `view.EnterInitResult` |
| `handlerEnterExisting` | `NewEnterExistingSender(client).Sync_EnterExisting(ctx, entityID)` | `rollback=undo` | 只进入已建成的玩家。返回 `view.EnterInitResult` |
| `handlerEnterCreate` | `NewEnterCreateSender(client).Sync_EnterCreate(ctx, entityID, name)` | `rollback=undo` | 新建事务 |
| `handlerEnterBuilt` | `NewEnterBuiltSender(client).Sync_EnterBuilt(ctx, entityID)` | 只读 | 问“建成了没有” |

前三个的持久级别取缺省的 async。

### 组件

组件通过 `Enter()` 拿到，只能在持有 Player 锁的 Nest 事务里调。对外接口 `view.Enter` 在 `game/view/component_enter.go`。逻辑、类型号 `enter.CompTypeEnter` 与工厂登记在 `game/components/enter/enter.go`。

| 方法 | 作用 |
| --- | --- |
| `Init(nowUnixMilli int64) (EnterInitResult, error)` | 没做过首次初始化就执行并记下来，`First` 为 true。做过了就是一次普通进入 |
| `Existing() (EnterInitResult, error)` | 只进入已建成的玩家。没建成返回 `enter_need_create`，不写任何字段 |
| `Create(name string, nowUnixMilli int64) error` | 把玩家建成。已经建成返回 `enter_created`，不写任何字段 |
| `Built() bool` | 建成了没有。只读 |

宿主实现 `view.EnterHolder` 的两个方法：

| 宿主方法 | 来源 |
| --- | --- |
| `EnterState() *db.EnterState` | 生成器写，交接 `PlayerDao.Enter` |
| `GrantFirstEnter(nowUnixMilli int64) error` | 手写在 `game/entities/player/enter.go`，调 `gamelogin.GrantFirstEnter` |

### 数据

`PlayerDao.Enter`，类型 `EnterState`，定义在 `db/def/enter.go`。只落库，不下发给客户端。

| 字段 | 内容 |
| --- | --- |
| `Initialized` | 首次初始化提交过 |
| `FirstAt` | 首次初始化提交时的业务时间，Unix 毫秒 |
| `Fresh` | 经 `EnterCreate` 建成之后还没进入过。下一次进入报 `First=true` 并清掉它 |

### 错误码

定义在 `internal/errors/enter.go`。

| 码 | 含义 |
| --- | --- |
| `enter_need_create` | “先新建”的会话发 `EnterGame`，而玩家在本服没建成。什么都没写 |
| `enter_created` | 已经建成的玩家再发 `EnterCreate`。什么都没改，名字也不改 |
| `enter_name_long` | `EnterCreate` 的名字超过 `MaxCreateNameBytes`（256 字节），在一切检查之前被拒 |

删过档的玩家在两条路上都得到框架的 `entity_deleted`，重试或重新登录都不会变。进入前检查与名字规则的拒绝，原样透出登记方的码。

### 日志

端点在 `game/controllers/enter.go` 里记三条 Info：新建提交（玩家、名字）、首次进入确认（玩家）、每次进入（玩家、`first`）。日志在提交返回之后才写。

## 一致性与重试

加载或创建那条路：

- `GetOrCreate` 与首次初始化是两步。建档之后、初始化之前崩溃，下一次进入会补上。
- 初始发放与 `Initialized` 在同一笔事务里，恰好生效一次。
- 同一名新玩家并发登录，最后是同一个实体。

新建（`Create`）按下面的顺序执行。任何一步失败，玩家仍是“没建成”，可以重试。

1. 名字超过 256 字节，拒绝。
2. 进入前检查。
3. 新建前检查。到这一步为止什么都没写。
4. `Ensure` 建一份空档，已经有就不动。
5. 新建步骤，在事务之外。
6. `Commit` 一笔事务。`event.EnterCreate` 的监听、初始发放、`Initialized`、`FirstAt`、`Fresh` 一起提交或一起回滚。

其他情况：

- 名字被拒或提交失败时，空档会留着，下一次新建接着用。
- 同一名玩家两条连接同时新建，两边的事务在实体锁上排队。先到的建成，后到的得到 `enter_created`。
- 经 `EnterCreate` 建成之后的第一次 `EnterGame` 报 `First=true`。
- 装了 naming 时，名字先于“建成了”落定。占了名而新建事务没成的玩家，下一次换名字时由 naming 释放旧名。

## 和其他模块配合

enter 自带一个联动，装了 profile 就有：

| 另一个模块 | 做什么 |
| --- | --- |
| profile | `EnterCreate` 的名字按 profile 的 `NormalizeProfileName` 校验，不合规在建档之前被拒（`OnCreating`），所以新建必须带名字。没装 naming 时，名字在新建事务里写进档案，由 profile 组件监听 `event.EnterCreate`，文件是 `game/components/profile/enter_profile.go`。装了 naming 时，经它的唯一命名入口占名（`OnCreatePrepare`） |

别的模块接到 enter 上的联动：

| 模块 | 做什么 |
| --- | --- |
| [login](../login/README.md) | 进入前检查：承载服不是本服答 `login_elsewhere`。把进服票据握手的会话登记为“先新建”。会话激活后调 `Announce` 推 `EnterStatus` |
| [rehome](../rehome/README.md) | 进入前检查：正在换服答 `rehome_moving`，绑定在别的服答 `rehome_elsewhere`。进入之后做到达与意图对账 |
| [mailbox](../mailbox/README.md) | 进入时把属于这名玩家的全服邮件合并进邮箱 |
| [chat](../chat/README.md) | 进入时把玩家加进世界频道的在线名单 |
| [servertime](../servertime/README.md) | 每次进入把服务器的业务时间推给客户端 |
| [purchase](../purchase/README.md) | 进入后有界拉取待发订单 |
| [alliance](../alliance/README.md) | 进入和重连后对账成员展示与 HomeSID |
| [activity](../activity/README.md) | 首次建档记相对锚点，由活动组件监听 `event.EnterFirst`，priority 40。每次进入惰性对账 |
| [profile](../profile/README.md) | 首次建档事务里设初始 1 级，由 profile 组件监听 `event.EnterFirst`，priority 20 |
| [attribute](../attribute/README.md) | 首次建档事务里建立基础与最终属性，由 attribute 组件监听 `event.EnterFirst`，priority 10 |
| [portal](../portal/README.md) | 只有测试：一条从 HTTP 登录到进入游戏的整链路场景 |
| [rules](../rules/README.md) | 直接依赖 enter，登记了进入钩子 `OnEntered("rules", …)` |

## 限制

- 模块不做鉴权。握手票据怎么验、玩家号从哪来，由 login 或你自己的 `auth.go` 负责。
- 模块不管名字规则。没有功能登记 `OnCreating`，也没有 `event.EnterCreate` 的监听时，`EnterCreate` 的名字没人看，可以为空，只受 256 字节的请求边界限制。要名字规则就装 profile，或者自己登记。
- 在 `EnterGame` 里直接建成的玩家没有名字。装了 profile 时用改名协议 `ProfileRename` 起名。
- 没有人调 `RequireCreateFirst` 时，所有会话都走加载或创建。这时 `EnterGame` 不会答 `enter_need_create`，`EnterStatus` 的 `NeedCreate` 总是 false。
- 进入钩子不在事务里，失败只记日志，重连和重发登录帧都会再调。必须成立的事写进 `enter_first.go`，或者写成 `event.EnterFirst` 的监听。
- `EnterStatus` 只是告知，可能丢，也可能过时。客户端以 `EnterGame` 和 `EnterCreate` 的应答为准，一两秒没收到推送就直接发 `EnterGame`。
- 拒绝后断开的是这名玩家在本进程的全部会话，因为传输没有只断一条会话的入口。慢的连接可能没收到那一帧就被断开。客户端没收到时照常发 `EnterGame`，得到的是同一个码。
- 装了 login 后，每条会话激活时都会多收一帧 `EnterStatus`，不需要先新建的会话也一样。客户端要按消息号或关联号取应答，不要假定握手后的第一帧是 `EnterGame` 的应答。
- `Announce` 读档时装载的 Player 内存副本不经工程自己的驻留表。工程像 game-demo 那样自己维护驻留表时，握手之后不进入就断开的已有玩家，这份副本到进程重启才释放。
- `Announce` 每次调用都经 `FromRegistry` 新建一个 Controller。不要把每进程状态（名单、缓存）挂在 Controller 的字段上，改用进程级对象。
- 经 `Enter`、`EnterSession`、`EnterSessionWithPlacement` 的端点不要再手动运行检查或钩子，否则会跑两遍。绕开这套骨架的工程要自己保证顺序与次数。
- `place` 返回错误时，本次不跑钩子、不答成功，但已经提交的首次初始化不会撤销。`place` 必须可以安全重试。
- `First=true` 的应答丢了、客户端重发时，`First` 已经是 false。不要让客户端靠 `First` 做必须发生一次的事。
- claims 可以为 nil，并且与会话共用同一个 map。检查与钩子只读它，把“没有这个键”当成正常情况处理。
- 进入前检查占用登录请求的时间预算。要问别的进程时用传进来的 `ctx`。
- 成功日志在幂等重试时可能重复，不能当资产流水。
- 模块需要 nest Mod、实体 `Player` 与它的 lifecycle，并且只在承载这名玩家的 game 进程内有效。

## 测试

```sh
roost module verify enter
```

模块自带的用例都是离线的。新建与进入的事务用真实的 Nest 加替身提交器，不落盘。`EnterStatus` 用玩家传输的替身。它们不经过真实的 TCP、Redis 和 MongoDB。

要跑真实进程的整条登录链路，用 roost-core 仓库的 `scripts/test-demo-login.sh`，需要的环境变量见脚本开头。
