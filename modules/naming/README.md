# naming

让玩家的显示名全服唯一。所有共用同一个 **Directory** 的 game 服之间，名字不会重复，判重不区分大小写。Directory 是框架的共享占名目录，数据在 Redis。

改名分几步完成，每一步都记在玩家档里。中途超时或进程崩溃时，用同一个请求键重发就能接着做完。

```sh
roost module add naming
```

依赖 profile，profile 又依赖 enter，安装时会一起装上。没有模块依赖 naming。

业务服务需要 nest 和 directory 两个 Mod，directory 用 Redis。工程里还没有 directory Mod 时，安装器会补上它和 Redis 依赖，并在配置里写入按工程隔离的目录前缀和 60 秒的预留期。进程启动时会检查 directory 和 nest，取不到就起不来。

装上之后，profile 的改名协议 `ProfileRename` 和新建角色时的起名都会自动改走这里的流程。

## 用法

### 让客户端改名

客户端发 `NamingRename`，带一个自己生成的请求键。协议定义在 `protocol/def/naming_rename.go`。

| 消息 | 字段 |
| --- | --- |
| `NamingRenameRequest` | `RequestKey`、`Name` |
| `NamingRenameResponse` | `Code`、`Reason`、`Name` |

改的是发请求的玩家自己的名字，玩家身份取自登录会话。`Code` 为 0 表示新名字已经写进档案，旧名字也已经释放。应答的 `Name` 是存下的名字。

名字规则来自 profile：合法 UTF-8，去掉首尾空白后 1 到 16 个字符。请求键长度 1 到 64 字节，不能带首尾空白。

客户端要把请求键和目标名字存下来，直到收到 `Code` 为 0 的应答。失败可能只是结果未知，这时用同一个 `RequestKey` 和同一个 `Name` 重发，服务端会从上次停下的地方接着做。改名还在途时换一个请求键重试，会得到 `naming_busy`。

新名字和当前显示名完全相同，并且当前名字已经在目录里登记时，用新请求键来会直接当作已完成，不重新占名。

`ProfileRename{Name}` 仍然可用。它没有请求键，服务端用目标名字的 SHA-256 作请求键，所以同一个名字重发会恢复同一笔改名。

### 在服务端改名

别的包调 profile 的入口，它在 `game/components/profile/rename.go`：

```go
stored, handled, err := profile.Rename(ctx, registry, playerID, name)
```

装了 naming 时 `handled` 为 true，调用会转到这里的协调器，请求键是目标名字的 SHA-256。新建角色时的占名走的就是这个入口。

要自带请求键时，在 `game/controllers` 包里直接用协调器：

```go
renamer, err := newNamingRenamer(controller.Registry())
if err != nil {
	return err
}
stored, err := renamer.Rename(ctx, playerID, requestKey, name)
```

这两个入口都只能在 Nest 事务之外调用，它们会等待目录和 Nest。

### 读名字

显示名仍然存在 profile 的 `PlayerDao.Profile.Name` 里。读它用 `Profile().DisplayName()`，或者 profile 的 handler `ProfileCard`。

## 改名流程

一次改名按固定顺序走六步。目录调用都在 controller 里，不在 Nest 事务里。

1. 在 Player 上记下改名意图（`NamingBegin`）。
2. 在目录里临时占住新名（`Reserve`），有效期 1 分钟。
3. 把目录给的凭据写进 Player（`NamingStep` 动作 1）。
4. 在目录里提交，新名变成永久占有（`Commit`）。
5. 把名字写进档案，同时记下当前名字的目录键和属主（`NamingStep` 动作 2）。
6. 按旧属主释放旧名（`Release`），再清掉在途状态（`NamingStep` 动作 3）。

走到哪一步记在 `PlayerDao.Naming.Phase` 里：

| `Phase` | 已确认的事实 | 下一步 |
| --- | --- | --- |
| 0 | 没有在途的改名。保留最近的请求键与目标作为回执 | 接收新的请求键 |
| 1 | 改名意图已提交，旧名仍有效 | 在目录里临时占新名，把凭据写进 Player |
| 2 | 凭据已写进 Player，档案里仍是旧名 | 提交目录，再在一笔事务里写档案并记下当前凭据的属主，进入 3 |
| 3 | 档案已是新名，目录里新名已永久占有 | 按旧属主释放旧名，再清在途阶段 |

每一次阶段转换都是 Player 上的一笔事务。同一名玩家同时只有一笔改名在途。

### 出错时的处理

超时、目录应答丢失、Nest 提交结果未知、旧名释放失败时，流程停在原地。新名字不会被撤销，也不会被释放。同一个请求键重发会从存下来的阶段继续，进程重启之后也一样。

只有两种明确的回答会让流程回退：

- 占名时目录明确回答“已被占”。还没拿到凭据的意图会被撤掉，本次返回 Directory 的错误码。
- 提交时目录明确回答凭据不存在或已过期。凭据被清掉，阶段退回 1，本次仍然返回错误。下一次重发会重新占名。

释放旧名时带着旧属主做比较并删除。属主里有改名代际 `Seq`，所以迟到的旧清理删不掉这名玩家后来重新取得的名字，也删不掉别人的名字。释放时目录回答属主不符，说明旧名已经不在这名玩家名下，流程照常完成。

## 接口

平时只需要 `NamingRename` 协议和 `profile.Rename`。下面这些在扩展模块时会用到。

| 入口 | 位置 | 说明 |
| --- | --- | --- |
| `Controller.HandleNamingRename` | `game/controllers/naming.go` | 协议 `NamingRename` 的端点 |
| `newNamingRenamer(registry)` | `game/controllers/naming.go` | 取出目录和 Nest 客户端，建一个协调器。包内私有，每个请求新建一个即可 |
| `Rename(ctx, playerID, requestKey, name) (string, error)` | `game/controllers/naming.go` | 协调器的改名入口，返回存下的名字 |
| `handlerNamingBegin(target view.INamingEntity, operation string, name string)` | `game/handler/naming_begin.go` | Nest handler，`rollback=undo`，持久级别是缺省的 async。校验名字与请求键，记下意图 |
| `handlerNamingStep(target view.INamingEntity, seq int64, operation string, action int32, key string, token string)` | `game/handler/naming_step.go` | 同上。把流程推进一步 |
| `Naming().Begin(operation, name string)` | `game/components/naming/naming.go` | 组件方法，`NamingBegin` 的实现 |
| `Naming().Step(seq int64, operation string, action int32, key, token string)` | `game/components/naming/naming.go` | 组件方法，`NamingStep` 的实现 |
| `Naming().Ticket()` | `game/components/naming/naming.go` | 组件方法，读当前的票据 |
| `Player.OnProfileRenaming(ev event.ProfileRenaming) error` | `game/entities/player/naming.go` | `//roost:listen` 监听，拒绝 profile 的本地改名 |

两个 handler 和三个组件方法都返回 `view.NamingTicket`，handler 和 `Begin`、`Step` 另带一个 `error`。两个 handler 由 `Rename` 经生成的 Sender 调用，一般不用直接调：

```go
ticket, err := syncsender.NewNamingBeginSender(client).Sync_NamingBegin(ctx, entityID, operation, name)
ticket, err = syncsender.NewNamingStepSender(client).Sync_NamingStep(ctx, entityID, seq, operation, action, key, token)
```

这里的 `entityID` 是 Player 的完整 Entity ID，不是玩家号。

组件挂在 Player 上，类型号是 `naming.CompTypeNaming`。组件的对外接口 `view.Naming` 和票据结构体 `view.NamingTicket` 在 `game/view/component_naming.go`。票据是可以带到锁外的快照，字段是 `Seq`、`Operation`、`Target`、`Phase`、`ClaimKey`、`ClaimToken`、`Owner`、`OldKey`、`OldOwner`。

模块没有给别的功能用的登记点。

### NamingStep 的动作

| `action` | 含义 | `Phase` 变化 |
| --- | --- | --- |
| 1 | 记下目录凭据 | 1 → 2 |
| 2 | 目录已提交，把名字写进档案 | 2 → 3 |
| 3 | 旧名已释放，完成 | 3 → 0 |
| 4 | 占名被明确拒绝，撤掉意图 | 1 → 0 |
| 5 | 凭据被明确判为失效，退回重新占名 | 2 → 1 |

`seq` 或 `operation` 和 Player 上记的对不上时，返回 `naming_busy`。其他 `action` 值返回 `naming_invalid`。动作 4 和 5 只能在目录给出明确回答之后用，结果未知时不能用。

## 数据

| 位置 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Naming`（`NamingState`，`db/def/naming.go`） | 至多一笔在途的改名，加一笔最近的回执 | 是 | 否 |
| Directory（共享 Redis） | 名字的占用记录 | 是 | 否 |

显示名本身不在这里，它仍然是 profile 的 `PlayerDao.Profile.Name`。

`NamingState` 的字段：

| 字段 | 内容 |
| --- | --- |
| `Seq` | 改名代际，只增 |
| `Operation` | 在途或最近一次完成的请求键 |
| `Target` | 经 profile 校验后的目标名字 |
| `Phase` | 0 无在途，1 已受理，2 已记凭据，3 已写档案待清旧名 |
| `ClaimKey`、`ClaimToken` | 目录凭据。键是目录返回的规范化键 |
| `CurrentKey`、`CurrentOwner` | 当前名字在目录里的键与属主 |
| `OldKey`、`OldOwner` | 这笔改名完成后要释放的旧名，以及它原来的属主 |

目录里的记录：

| 项 | 值 |
| --- | --- |
| 键 | `player-name/<名字>`，经目录规范化成小写 |
| 属主 | `naming:<Player 的完整 Entity ID>:<Seq>` |
| 临时占名的有效期 | 1 分钟，写在 `game/controllers/naming.go` 的 `Reserve` 调用里 |

初始的空名字不占名。

## 配置

模块没有自己的配置键。它要求 directory Mod 的两个键已经配好：

| 键 | 说明 |
| --- | --- |
| `directory.key_prefix` | Redis 键前缀，必填，没有缺省 |
| `directory.reservation_ttl` | 预留期，必填，必须为正。安装器给新工程写的是 60 秒 |

## 错误码

模块自己的码定义在 `internal/errors/naming.go`。

| 码 | 含义 |
| --- | --- |
| `naming_busy` | 这名玩家有另一笔改名在途，换请求键重发时会得到它。步骤的代际或请求键对不上时也是它 |
| `naming_invalid` | 请求键不合规，或同一个请求键换了目标名字 |
| `naming_required` | 改名必须走本模块。profile 的本地改名 handler 被拒绝时返回 |
| `profile_name_empty`、`profile_name_long`、`profile_name_invalid` | 名字不合规，是 profile 的码 |
| 530101（`directory: key is taken`） | 名字已被占，是 Directory 的码，原样带回 |
| 530102、530103 | 目录凭据失效，是 Directory 的码。用同一个请求键重发会重新占名 |

## 日志

日志都在 `game/controllers/naming.go` 里。

| 级别 | 消息 | 时机 |
| --- | --- | --- |
| Info | `naming: rename completed` | 改名完成。带请求键、旧名和新名 |
| Warn | `naming: rename unresolved` | 改名失败，包括结果未知和内部错误。带请求键、开始时的阶段和错误码。名字被占、`naming_busy`、`naming_invalid` 不记 |
| Error | `naming: request failed` | `NamingRename` 端点答了内部错误 |

旧名取自目录键，重放时可能为空。日志不打印目录凭据。

## 扩展

- 加敏感词、花费、次数或冷却：在 `HandleNamingRename` 里、调 `Rename` 之前检查。`ProfileRename` 和新建角色不经过这个端点，要对它们也生效，就在 naming 组件的 `Begin` 里加只读检查，它在受理的那笔事务里。
- 扣费要和“名字写进档案”在同一笔事务里时，加在 `Step` 的动作 2 里。
- 改名字规则：改 profile 的 `NormalizeProfileName`。

公会名、队伍名这类别的全服唯一名字，不能直接用这个模块，因为状态机挂在 Player 上。可以沿用这里的顺序：意图先落库，临时占名，凭据落库，提交，写业务字段，最后释放旧值。属主里带上代际，迟到的清理就不会误删。

## 和其他模块配合

naming 自己不带联动文件，但它会改变下面两处的行为：

| 模块 | 变化 |
| --- | --- |
| [profile](../profile/README.md) | `ProfileRename` 端点改走本模块的流程。naming 在 `init` 里调 `profile.RegisterRenamer` 登记改名器。profile 的本地改名 handler 在写名字之前发布 `event.ProfileRenaming`，naming 的监听一律拒绝并答 `naming_required`，所以旧的本地 Sender 绕不过目录 |
| [enter](../enter/README.md) + profile | 新建角色（`EnterCreate`）的名字在建档之后、新建事务之前经改名入口占名。名字被占时这一次新建不成，换名字再发 |

## 限制

- 没有敏感词过滤，没有改名花费、次数或冷却限制。需要的话按“扩展”一节自己加。
- 没有“只改大小写”的专门路径，只改大小写也按普通改名重新占名。
- 不导入旧数据。装它之前直接写进档案的名字不会自动登记到目录，需要你自己迁移。
- 没有按玩家查询在途改名的协议，也没有全服扫描、自动清扫和后台任务。停在半路的改名要等同一个请求键再来一次才会继续。
- 只保留最近一笔回执。完成之后再做别的改名，旧回执就被替换。需要长期幂等的调用方要自己记账。
- 玩家档和目录是两个存储，不在一笔事务里。出故障期间，一名玩家可能暂时同时占着新旧两个名字。
- Player 事务用缺省的 async 持久级别。进程崩溃不会丢已回复的阶段转换。整机掉电时，最后一小段已经回复的转换可能丢失，档案退回更早的阶段，而目录可能已经走到后面。用同一个请求键重发，目录属主和凭据都对得上，会从档案的阶段接着做完。
- 整机掉电之后客户端换了请求键，而丢掉的那一笔已经在目录里提交了新名字时，那个名字会留在旧属主名下，不会自动释放。这种情形没有测试覆盖，遇到时需要人工处理。
- 人工处理在途记录时，要同时核对 Player 和 Directory，不能只删一边。
- `Profile().Rename` 和 DAO 的 setter 仍然可以直接写名字，它们是事务内的字段写入，不保证唯一。装了本模块的工程里，业务改名一律走“在服务端改名”里的入口。
- 所有 game sid 必须共用同一套 `directory.key_prefix` 和同一个 Redis，否则唯一性不成立。不同游戏不能共用前缀。
- `Rename` 和 `profile.Rename` 只能在 Nest 事务之外调用。
- 不要改 `resume` 里的步骤顺序，也不要在超时分支里加撤销或释放。结果未知时撤销，可能把已经提交的名字丢掉。
- 成功日志在提交返回之后才写，重试时可能重复，不能当资产流水。
- 模块自带的用例是离线的。真实 Redis 故障、改名停在各个中间阶段时进程崩溃的恢复、跨机部署和长期运行都没有测试覆盖，上线前请在自己的环境里演练。

## 测试

```sh
roost module verify naming
```

模块自带的用例都在 `game/controllers`。Directory 用框架的真实实现加内存存储，Nest 用真实引擎加替身提交器，不经过真实的 Redis、MongoDB、WAL 和 TCP。

要在真实依赖上跑一遍，用框架仓库的 `scripts/test-demo-login.sh`。它有一个 casual + naming 的阶段，设 `DEMO_LOGIN_MODULES_ONLY=1` 可以只跑这一段。
