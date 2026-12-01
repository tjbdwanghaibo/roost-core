# Roost Codegen 新手逐步手册

这份手册带你不用 preset、不先理解框架全貌，一步步搭出第一条能跑的业务链。做法是反复问工具 `roost project next`：它每次只给一个安全的动作，你做完再问下一步。第一次用 roost 生成工程时读它。

新项目里还会生成一份同名的 `docs/BEGINNER_WORKBOOK.zh-CN.md`，里面的项目名和 Service 名都是你自己工程的，示例可以直接复制。

最短路径：

```bash
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost project new planet -module github.com/your-name/planet -mods configdata
cd planet
roost project next
```

## 1. 安装与自检

```bash
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost version
roost env doctor
roost help
roost help beginner
```

找不到 `roost` 命令时，先运行 `go env GOBIN GOPATH`。`GOBIN` 不为空就把它加进 PATH，为空就把 `GOPATH/bin` 加进 PATH。然后重新打开终端，再运行 `roost help`。

在 Linux 上做生产开发的机器还要装 Git、GNU Make 和 Docker。

## 2. 创建学习项目

```bash
roost project new planet \
  -module github.com/your-name/planet \
  -mods configdata
cd planet
roost project next
```

这是最轻量的学习项目：`-mods configdata` 只选了配置表这一个 Mod。

`project new` 要访问 Go Proxy 和 GitHub，从正式发布的模块里解析 roost-core 的最新版本。wiring、skill 和生成器都是这个模块里的包。遇到网络错误先解决 GOPROXY 或 DNS，不要在 go.mod 里提交指向本地绝对路径的 `replace`。

`project next` 输出六行左右：

- 当前 workflow
- 进度
- 唯一的下一条命令
- 为什么做这一步
- 做完后用来复查的命令
- 详细文档

下一条命令里的名字按工程现状填，比如已有的 Entity、Component、handler 和 controller 域。工程里还没有对应的东西时，它给一个示例名，并在命令后面标 `# example name, use your own`。把它换成你自己业务的名字再执行。

执行完再运行一次 `project next`。阶段没完成时它也返回成功，所以可以放心反复调用。

## 3. 写第一条业务链

完整顺序如下。不要一口气全部执行，中间的字段编辑必须先做完：

```bash
roost add access player --service game
roost add entity Player
roost add component Profile --entity Player
roost add dao Player --entity Player
roost add handler RenamePlayer --entity Player --component Profile
roost add protocol RenamePlayer --group game --handler player
# 编辑 DAO、Component、handler 与 Request 后
roost add endpoint RenamePlayer --handler player
# 登录边界：客户端第一条请求先 EnterGame，保证玩家 Entity 已存在
roost add protocol EnterGame --group game --handler player
roost add endpoint EnterGame --handler player --lifecycle Player
roost generate
roost project doctor --workflow first-business
go test ./...
```

### 改基础设施地址

`add access player` 会往 game 的 `configs/service/config.game.yaml` 和生产示例里补上 Nest 依赖的 `nest`、`dataengine`、`mongo`、`nats` 配置段。它还会打开单实例锁：`singleton.enabled: true`。锁存在 etcd 里，配置里没有 `etcd:` 段时一起补上。

启动 game 之前，把这些地址改成你自己的 Mongo 副本集、NATS 和 etcd。`deploy/dev/docker-compose.yaml` 里这三样都有。

配置段里决定“和谁共享”的名字按工程名生成，规则和 DAO 的 `db=` 一样。比如工程叫 r4，就会得到 `nats.prefix: r4`、`dataengine.database: r4` 和 effects 流 `R4_EFFECTS`。所以两个工程共用一套开发用的 Mongo 和 NATS 时，不用改名也不会撞库、撞流。同一个工程的所有服务必须保持一致，规则见 [PROJECT_GENERATOR](PROJECT_GENERATOR.zh-CN.md) 的“Wiring Mod 自动装配”一节。

这些配置段只在执行 add 命令的那一刻追加。如果你手改 `roost.yaml` 加了 Mod，`roost project sync` 不会补配置段。这时 `roost project doctor` 的 `config-sections:game` 项会以 WARN 列出缺的段，并给出可以直接追加到文件末尾的文本。你有意删掉的段同样会报。不需要的话忽略它，或者留一个空段（如 `saga: {}`）表示用代码默认值。

### 先 EnterGame 再发业务请求

Nest handler 只处理已经存在的 Entity。一个从没登录过的玩家直接发 RenamePlayer，Nest 冷加载时在 Data Engine 里找不到他，客户端会收到稳定码 `entity_not_found`。服务端不记 ERROR。

`--lifecycle Player` 生成的 endpoint 会对 `context.PlayerID` 调用 `player.LifecycleFromRegistry(...).GetOrCreate`。这个方法在实体包生成的 `lifecycle_gen.go` 里。它只在权威存储里确认玩家不存在时才创建。数据库、解码和超时错误照常返回，不会被当成“不存在”。

删过档的玩家（DAO 文档只剩墓碑），这个 ID 就不能再用了。玩法请求和 EnterGame 都会收到 `entity_deleted`，GetOrCreate 也不会重建。

客户端收到这两个码时的处理：

| 码 | 常量 | 含义 | 客户端怎么做 |
| --- | --- | --- | --- |
| `entity_not_found` | `errcode.CodeEntityNotFound = 2` | 玩家还没有 Entity | 重新走 EnterGame，再重试原请求 |
| `entity_deleted` | `errcode.CodeEntityDeleted = 3` | 玩家删过档，ID 不可再用 | 不要重试，提示角色已删除 |

`roost project doctor --workflow first-business` 的 `workflow:login` 项检查 EnterGame 是否接好。

### 每层写什么

| 层 | 写什么 | 不要做什么 |
| --- | --- | --- |
| Protocol | 客户端 Request/Response | 玩法和数据库访问 |
| Endpoint | Request 到生成 Sender 的参数映射 | 直接拿 EntityManager |
| Nest handler | 一次业务命令和 durability | 自己给 Entity 再加 mutex |
| Component | 校验与玩法方法 | socket/PB/数据库驱动细节 |
| DAO | 持久化/同步字段声明 | 绕过生成 mutator 直接改字段 |
| Lifecycle | 登录加载、首次创建、销毁 | 每个普通请求都 GetOrCreate |

业务代码进入 handler 之前，Nest 已经持有这个 Entity 的 mutex。

DAO 的 `SetXxx`、`UpdateXxx`、`RemoveXxx` 会同时维护 dirty、undo、patch 和 sync。字段已经私有化，读取用 `GetXxx`。

### 写 handler 和组件方法

生成项目里的 workbook 有可以直接复制的 RenamePlayer 字段、Component 方法、handler 和 Request 示例。

handler 的参数是生成的窄接口 `view.IProfileEntity`，通过 `target.Profile().<方法>()` 调用组件。所以 handler 要调用的 Component 方法，也要列进 `game/view/component_profile.go` 里的 `view.Profile` 接口。

协议入口在 `game/controllers/player.go`。`game/controllers` 是一个包，每个分组一个文件。

想在别的功能完成某件事时跟着做点什么，比如升级后送奖励、扣款后计数，就在组件上写 `//roost:listen` 方法，监听 `game/event/` 里的实体事件。写法见 [tag 手册](TAGS.zh-CN.md) 的“实体事件：`//roost:listen`”一节。

### 3.1 到点触发：持久定时器

到点必须发生的事，比如双倍金币卡 30 分钟后失效、建造完成、行军到达，用持久定时器：

```bash
roost add timer --entity Player
roost generate
```

不要只存一个到期时刻、等读的时候再判断，那样到点时服务器什么也不会做。也不要用 `Delay_` Sender，它不持久，重启就丢。

命令生成和修改的内容：

| 位置 | 内容 | 归属 |
| --- | --- | --- |
| `db/def/player.go` 的 `PlayerDao` | 加 `Timers`、`TimerSeed` 两个字段 | add 时加，之后归业务 |
| `game/entities/player/timer_component_gen.go` | `TimerComponent` | 生成物 |
| `game/handler/tick_player_timer_gen.go` | 到期 Tick 的 Nest handler | 生成物 |
| bootstrap | 定时器驱动的接线 | 生成物 |
| `game/entities/player/timer_handlers.go` | 定时器类型号与回调（`registerTimerHandlers`） | 你来写 |

回调只有一句：把到期节点交给业务组件的导出方法，例如 `component.Owner().DoubleGold().OnExpire(fire)`。规则写在组件包 `game/components/<功能>/` 里。

组件要新建节点时，调用实体上的宿主方法。宿主方法写在实体包 `game/entities/player/<功能>.go` 里，例如 `e.TimerComp().NewTimer(30*time.Minute, TimerTypeBuffExpire, 0, 0, nil)`，并列进 view 的 Holder。

handler 要直接拿定时器组件时，参数收 `view.PlayerEntity`，再用 `player.TimerOf(target)` 取回。

运行规则：

- 驱动只按已加载玩家里最早的期限，给到期的那一个投递 Tick，不按在线人数轮询。
- 时间取 App 的业务时钟，包含 `time.logic_offset`。
- 回调在玩家的 Nest 锁和事务里执行。只改 DAO、记 effect，不做 I/O。
- 回调返回正值表示下次间隔，从 `fire.Now` 起算。返回 0 表示结束。
- 玩家不在内存期间到期的定时器，下次加载后只触发一次。这时 `fire.Overdue` 为 true，`fire.Deadline` 是原定期限，`fire.Now` 是实际触发时刻。

生成项目里 workbook 的第 3.6 节有完整的可复制示例。规则见 [CODEGEN_REFERENCE](CODEGEN_REFERENCE.zh-CN.md) 的“给实体加持久定时器：roost add timer”一节。

### 3.2 在线持续推进：心跳、行为与时间域

回血、冷却、怪物移动和 AI 决策这类在线时一直推进的事，用实体自己的心跳。不要写“服务 goroutine 每 N 秒给实体发一条消息”的循环。

```bash
roost add behavior --entity Monster --ai --state   # 心跳宿主 + 行为组件 + AI 心跳 + 状态目录
roost add heartbeat --entity Scene                 # 只要周期逻辑（场景逻辑帧）
roost add timedomain --entity Scene                # 场景倍速 / 慢放 / 时停
roost generate
```

生成器负责胶水代码，服务的 `mods` 会自动加上 `heartbeat`。服务的 Init 和 Shutdown 不用改。

| 文件 | 内容 |
| --- | --- |
| `game/entities/<entity>/heartbeat_component_gen.go` | `HeartbeatComponent`，心跳宿主 |
| `game/entities/<entity>/behavior_component_gen.go` | `BehaviorComponent` |
| `game/entities/<entity>/timedomain_component_gen.go` | `TimeDomainComponent` |
| `game/modules/heartbeat/driver_gen.go` | 工程唯一的心跳驱动 |
| bootstrap | 装配驱动的 `wiring/heartbeat` |

下面这些是业务文件，只在缺失时创建一次，之后归你改：

| 文件 | 内容 |
| --- | --- |
| `game/entities/<entity>/behavior_actions.go` | 动作种类、组、示例动作 |
| `game/entities/<entity>/behavior_strategy.go` | 示例 AI 策略（`--ai`） |
| `game/entities/<entity>/states.go` | 状态目录（`--state`） |
| `game/entities/<entity>/heartbeat_beats.go` | 实体自己的心跳登记 |
| `game/entities/<entity>/timedomain_config.go` | 时间域的倍率范围 |
| `game/handler/<entity>_behavior.go` | 发起示例动作的 Nest handler |

使用规则：

- 动作放在 handler 的最后一步发起，因为 runner 不随事务回滚。
- 动作由动作组的心跳推进，按 `ctx.Elapsed` 计算。
- 心跳不持久。实体加载后按 DAO 状态重新登记心跳、重新发起动作。

生成项目里 workbook 的第 3.7 节有示例。规则见 [CODEGEN_REFERENCE](CODEGEN_REFERENCE.zh-CN.md) 的“实体心跳、行为与时间域：roost add heartbeat / behavior / timedomain”一节。

## 4. 接入 TCP

第一条业务完成后，如果你不用独立网关，就让 game 直接接玩家 TCP：

```bash
roost add transport tcp
roost project next --workflow player-tcp
```

TCP 配置会以 `enabled: false` 自动加进 Service 配置和生产示例，不用自己复制 YAML。

生成的 `internal/access/player/tcp/auth.go` 归业务所有，默认拒绝所有连接。你要在里面验证服务端签名、有效期、登录代次、设备和重放信息，然后返回非零的 PlayerID 和非空的 SessionID。

> **警告**：固定 PlayerID 或者放行所有连接的写法都不能用于生产。

鉴权写完后打开 TCP：

```bash
roost config enable player-tcp
roost project doctor --workflow player-tcp
go test -race ./...
```

`enable` 会先检查 auth.go，还是默认骨架时拒绝执行。它只修改 `enabled` 这一个标量。

停止接流：

```bash
roost config disable player-tcp
```

帧格式、超时和连接硬上限、主动推送 `PushPlayer/PushSession`、监控和压测项，见 [Player TCP 接入](PLAYER_ACCESS_TCP.zh-CN.md)。

### 让玩家看到自己的状态

想让玩家收到自己的金币、道具变化：

1. 在 `roost.yaml` 的 `access.player` 下写 `self_sync: true`。
2. 给客户端要看的 DAO 字段写 `dao:"persist,sync"`。
3. 运行 `roost project sync`。

Player 的 `//roost:entity` 标记不用改，也不用写 packer。生成器会写 `game/entities/player/player_sync_packer_gen.go`，视图 `self` 包含 DAO 的全部 sync 字段。也就是说，标了 sync 的字段默认全部对玩家本人可见。

要裁剪字段或者做别的视图，就自己写 packer，在标记里写 `subjectPacker=`。

`roost project doctor` 的 `self-sync` 项检查是否就绪。DAO 没有 sync 字段时它给 warn。用法和客户端解码见 [PLAYER-ACCESS](../../docs/framework/PLAYER-ACCESS.md) 的“玩家看自己的状态（self_sync）”一节。

## 5. 日常命令

生成的 Makefile 提供这些快捷入口：

| 命令 | 作用 |
| --- | --- |
| `make next` | 自动选择当前工作流，给出下一步 |
| `make next NEXT_WORKFLOW=player-tcp` | 指定 TCP 工作流 |
| `make new-entity NAME=Player` | 加 Entity |
| `make new-component NAME=Profile ENTITY=Player` | 加 Component |
| `make new-dao NAME=Player ENTITY=Player` | 加 DAO |
| `make player-tcp-enable SERVICE=game` | 打开指定服务的玩家 TCP |
| `make generate` | 运行 `roost generate` |
| `make doctor` | 运行 `roost project doctor` |
| `make test` | 运行 `go test ./...` |
| `make ci` | 格式、vet、glsvet、测试、race 测试、生成物检查、全部配置检查、ID 检查 |

记不住命令时：

- `roost help` 看能力目录。
- `roost help <能力>` 看参数和例子。
- `make help` 看项目的快捷入口。

## 6. 第一条业务链之后常接的能力

每一项都可以用 `roost help <能力>` 查完整参数。

### Saga

用于跨多个实体或服务、需要补偿的流程。参数见 `roost help saga`。

```bash
roost add saga gift -service game -steps debit,credit -native debit,credit -component Profile
```

- `-steps` 按执行顺序写步骤名，步骤名不能重复。生成的定义原样保留，补偿按倒序执行。
- `-native` 选出业务上是一笔 Nest 事务的步骤，比如改玩家金币。其余步骤是 Mongo 步骤。
- 每个原生步骤生成正向和补偿两个 Nest handler，例如 `game/handler/gift_debit.go`。handler 参数带 `saga.NativeStep`，在事务里调用 `step.Complete`。

步骤体和登记在 `saga/gift/steps.go`。在这里填 `State` 字段，并把 handler 需要的参数从步骤体传过去。

生成器不改写服务代码，需要你自己在服务里加两行：

- `Init` 里：`steps, err := gift.StartSteps(context.Background(), registry, gift.StepDeps{})`
- `Shutdown` 里：`steps.Drain(ctx)`

忘了加时，`make doctor` 的 `saga-steps:gift` 项会给 WARN。

发起 saga：在 Nest handler 里先 `gift.EncodeState(...)`，再 `gift.EmitStart(businessKey, ...)`。业务键取一个能交还给客户端的值，比如请求号。

查结果：在跑协调器的进程里调用 `gift.Lookup(ctx, engine, businessKey)`。返回 `saga.ErrNotFound` 表示还没开始。

Saga 订阅的效果流取 `dataengine.effects`，不用在 saga 段里再写一遍。

### 事务性 effect

用于“实体改完之后，可靠地通知别的地方”。参数见 `roost help effect`。

```bash
roost add effect player.level_up -consumer game
```

它生成两个文件：

| 文件 | 内容 |
| --- | --- |
| `game/modules/effects/player_level_up.go` | 载荷定义，字段自己填。在 Nest handler 里调用 `effects.EmitPlayerLevelUp(key, ...)`，和实体修改同一次提交 |
| `internal/service/game/player_level_up_consumer.go` | 消费者。通过它的 ctx 写 Mongo，和回执一起提交。调用别的服务时按 `envelope.EffectID` 做幂等 |

服务 `Init` 里加 `subscription, err := startPlayerLevelUpEffectConsumer(context.Background(), registry)`，`Shutdown` 里调用 `subscription.Drain()`。

### 技能

参数见 `roost help skill`。

```bash
roost add skill Fireball
```

它同时生成 `game/modules/skills/catalog_test.go`。`go test ./game/modules/skills/` 和 `make doctor` 的 `skills:catalog` 项会拦住写坏的 JSON。

### 托管框架服务

排行、邮件、聊天等九个现成服务。参数见 `roost help services`。

1. 在 `roost.yaml` 里加 `services.<name>.framework`。
2. 在业务服务的 `uses` 里列出它。
3. 运行 `make sync`。

用业务模块（`roost module add chat` 等）时，安装器会自己声明模块用到的那几个服务。

### HTTP 路由

参数见 `roost help webroute`。

```bash
roost add webroute ShopPrice
```

这条命令会：

- 生成 `service/web/shop_price.go`，路由是 `GET /shop_price`。
- 打开 webroute feature。
- 给服务装上 `web` Mod。监听地址是 `web.addr`，默认 `127.0.0.1:8080`。

然后在服务 `Init` 里加一行：

```go
if err := kitweb.RegisterRoutes(registry, &web.Service{}); err != nil { return err }
```

忘了加时，`make doctor` 的 `webroute:serve` 项会给 WARN。

验证：

```bash
go run . game
curl http://127.0.0.1:8080/shop_price
```

> **警告**：`web` Mod 不做鉴权。只绑回环地址，或者放在鉴权代理后面。生产配置里 `web.addr` 不是回环地址时，要同时写 `web.allow_public_addr: true`，否则配置检查不通过。

错误响应：

| 路由返回 | 客户端收到 |
| --- | --- |
| `errcode.Define` 定义的错误 | 400 `{"ok":false,"code":<码>,"reason":"…"}` |
| 其他错误 | 500 `{"ok":false,"code":1,"reason":"server error"}`，原始错误只写在服务日志里 |

超时和请求体上限：

| 配置键 | 默认值 |
| --- | --- |
| `web.read_header_timeout` | 5s |
| `web.read_timeout` | 15s |
| `web.write_timeout` | 15s |
| `web.idle_timeout` | 60s |
| `web.max_body_bytes` | 1 MiB，超过回 413 |

详见 [CODEGEN_REFERENCE](CODEGEN_REFERENCE.zh-CN.md) 的“11. webroute”一节。

### 属性

参数见 `roost help attribute`。

```bash
roost add attribute PlayerProfile
```

它打开 attribute feature，生成带 `dirtyMask` 的 profile 骨架，并立即生成访问器。之后改字段和 `_<Field>` 公式，再运行 `roost generate`。

### 给 DAO 字段改名

字段上的 `store:"x"` 就是数据库里的键。每个生成字段都必须写 `store` 键，缺了生成会失败。

改 Go 字段名时，把原来的 `store` 键原样留着，就不用迁移数据：

```go
Coins int64 `store:"gold"`
```

键真的变了，比如改名时没留 `store` 键、删了字段、改了 `nopersist`，`roost generate` 和启动加载都会打 WARN。

> **警告**：键变了以后，老值不再加载，下一次整文档写回时就会被删掉。

所以改名或删字段之前，要么保留原来的 `store` 键，要么先按 [schema 变更手册](../../docs/framework/SCHEMA-MIGRATION.md) 做离线迁移，再提升 `schema=`。

生成的 `gen_<x>_dao.go` 里有 `<dao>PersistDoc`，从这里能一眼看出每个字段存成什么键。

### Remote 托管实体

用于公会这类要跨进程写的实体：

1. 标记写 `category=entity.EntityCategoryRemote remote=managed`。
2. 嵌入 `*entity.RemoteEntityBase`。
3. 运行 `roost add mod remote_entity -service game`。

缺这个 Mod 时，`roost generate` 和 doctor 的 `remote-runtime` 项会给出这条命令。

## 7. 排查报错

按这个顺序跑：

```bash
roost project next
roost project doctor --workflow first-business
roost generate --check
go test ./...
go test -race ./...
go vet ./...
```

常见问题：

| 现象 | 处理 |
| --- | --- |
| generated stale | 运行 `roost generate`，不要手改生成物 |
| Nest 缺失 | 按报错给的命令执行 `roost add mod nest --service ...` |
| endpoint 参数找不到 | 客户端决定的值：让 Request 字段名和 handler 里除 Entity 以外的参数名一致 |
| handler 需要业务时间 | 限时 Buff 到期、冷却这类业务时间不要放进请求。handler 参数写 `nowUnix` 或 `nowUnixMilli`（int64），生成的 Nest 分发包装会在 handler 执行时自动填入这条消息的业务时间 |
| 客户端收到 `entity_not_found`（code 2） | 玩家还没有 Entity。先调 EnterGame（`roost add endpoint EnterGame --handler player --lifecycle Player`） |
| 客户端收到 `entity_deleted`（code 3） | 这个玩家删过档，ID 不可再用，EnterGame 也不会重建 |
| DAO 字段不可读 | 用生成的 getter |
| player TCP 无法 enable | 先写完 auth.go，不要绕过检查 |
| 生产配置检查失败 | 替换 CHANGE_ME、localhost、dev 这些默认值。Secret 不要进 Git |

## 8. 发布前检查

```bash
make deps-update
make ci
roost config check --production --file <实际生产配置>
```

`roost config check` 先按声明检查键，然后交给编译出的进程，跑和启动前相同的跨键、跨 Mod 检查。结论和 doctor 的 `config-check` 项一致。工程编译不过时，它会明确说跨 Mod 规则没有检查。

常用参数：

| 参数 | 作用 |
| --- | --- |
| `--production` | 另外拒绝危险的默认值 |
| `--file` | 指定要检查的配置文件。按 `config.<service>[.<变体>].yaml` 认出服务，认不出时加 `--service` |
| `--all` | 检查 `roost.yaml` 里每个服务的配置，并在服务之间比较：`nats.prefix` 这类共享资源名必须相同，本机一起跑的服务的监听端口（ops、web、玩家 TCP）不能冲突 |
| `--keys-only` | 只查键，不编译工程，也不跑跨 Mod 规则 |
| `--json` | 输出 JSON，适合 CI |

在 CI 里加 `--json`，按退出码分支：

| 退出码 | 含义 |
| --- | --- |
| 0 | 通过 |
| 1 | 命令本身没跑成，比如参数错误、`roost.yaml` 读不出来 |
| 2 | 键错误 |
| 3 | 跨 Mod 规则错误 |
| 4 | 跨服务不一致 |
| 5 | 没有查全，已经查的都通过。比如工程编译不过所以跨 Mod 规则没查，或文件名认不出服务 |

几类问题同时出现时，取最小的非零码。详见 [CODEGEN_REFERENCE](CODEGEN_REFERENCE.zh-CN.md) 的“14. 检查配置和格式”一节。

配置检查通过后，还要做完这些：真实基础设施、数据库恢复、WAL 和 PVC、TLS 和 LB、FD 与连接数限制、SIGTERM 处理、灰度和回滚演练。具体步骤见生成项目里的 `docs/DEPLOYMENT.zh-CN.md`。

## 限制

- 服务能启动不等于可以上线。上线前按生成项目的 `docs/DEPLOYMENT.zh-CN.md` 做完整的部署检查和演练。
- `add access`、`add transport` 这类命令只在执行那一刻追加配置段。手改 `roost.yaml` 加 Mod 后，按 `roost project doctor` 的 `config-sections:<service>` 提示自己补。
- `Delay_` Sender 不持久，进程重启就丢。到点必须发生的事用 `roost add timer`。
- 持久定时器不支持 Remote 托管（`remote=managed`）和 `noPersist` 的实体，`roost add timer` 会拒绝。
- 玩家离线期间错过的定时器周期，框架不补，加载后只触发一次。要补就自己算：`(fire.Now - fire.Deadline) / fire.Interval`。
- 心跳不持久。离线也要准点的事用持久定时器。
- 心跳动作的 runner 不随 Nest 事务回滚，所以动作要放在 handler 的最后一步发起。
- `web` Mod 不做鉴权。业务 HTTP 路由只绑回环地址，或者放在鉴权代理后面并写 `web.allow_public_addr: true`。
- DAO 字段的 `store` 键一旦变了，老值不再加载，下次整文档写回时会被删掉。改名时保留原键，或者先做离线迁移。
- 删过档的玩家 ID 不能复用，GetOrCreate 不会重建。要重新建实体，用 id-gen 分配一个新 ID。
- Saga 的原生步骤在 Nest 事务落盘（WAL fsync）后才把结果发回协调器，WAL 要放在快盘上。参与方的投影积压超过 `saga.admission.high_records` 时，新 saga 会被拒（`saga.ErrBackpressure`，经 `EmitStart` 发起的会自动重试）。在 macOS 单机、三节点 JetStream R3、原生步骤 pipelined 的配置下，原生正向 128 并发约 1050 saga/s；Linux 和跨机没有测过。量再大就按 sid 分片成多个进程，详见 `roost help saga`。
