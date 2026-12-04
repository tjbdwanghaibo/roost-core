# naming

让玩家的显示名在共用同一 **Directory**（基于 Redis 的共享占名目录）的所有 game 服务间全服唯一，判重不区分大小写。改名按持久化状态机分步推进，中途超时或崩溃时用同一请求键重发即可续做完成。

```sh
roost module add naming
```

依赖 [profile](../profile/README.md)（及其依赖 [enter](../enter/README.md)），安装时会一并装上。业务服务需要 `nest` 和 `directory` 两个 Mod（安装器会自动补上 directory 与 Redis 依赖，并在配置写入工程隔离前缀与 60 秒预留期）。启动时会校验 `directory` 与 `nest` 能力，缺失则无法启动。

安装后，profile 的 `ProfileRename` 协议与新建角色起名自动改走本模块的全服唯一流程。

## 用法

### 让客户端改名

客户端发 `NamingRename` 协议（`protocol/def/naming_rename.go`），身份取自登录会话：

| 消息 | 字段 | 说明 |
| --- | --- | --- |
| `NamingRenameRequest` | `RequestKey`、`Name` | `RequestKey` 为 1 到 64 字节且无首尾空白；`Name` 遵循 profile 规则（合法 UTF-8，去空白后 1 到 16 字符） |
| `NamingRenameResponse` | `Code`、`Reason`、`Name` | `Code == 0` 表示新名已写入档案且旧名已释放；`Name` 为存下的名字 |

客户端须保留 `RequestKey` 与目标名字直到收到 `Code == 0`。超时或结果未知时用同一个 `RequestKey` 和 `Name` 重发即可续做；改名在途时换新键会返回 `naming_busy`。若新名字与当前显示名完全相同且已在目录登记，新请求键直接视为完成。

原有的 `ProfileRename{Name}` 协议仍可用，服务端以目标名字的 SHA-256 作为请求键（相同目标名重发会恢复同一笔改名）。

### 在服务端改名与读名字

在 Nest 事务之外调用 profile 的统一入口（`game/components/profile/rename.go`，新建角色起名走此入口）：

```go
stored, handled, err := profile.Rename(ctx, registry, playerID, name)
```

需要自定义请求键时，在 `game/controllers` 包内通过协调器调用：

```go
renamer, err := newNamingRenamer(controller.Registry())
if err != nil {
	return err
}
stored, err := renamer.Rename(ctx, playerID, requestKey, name)
```

显示名仍存于 `PlayerDao.Profile.Name`，读取继续使用 `Profile().DisplayName()` 或 `ProfileCard`。

## 改名状态机

目录操作全部在 controller（Nest 事务外）执行，每次状态推进是 Player 上的一笔独立 Nest 事务：

1. `NamingBegin`：校验并持久化改名意图（`Phase: 0 → 1`）。
2. 目录 `Reserve`：临时占用 `player-name/<名字>`（有效期 1 分钟，目录自动转小写）。
3. `NamingStep(action=1)`：将目录返回的 `ClaimKey` 与 `ClaimToken` 落库（`Phase: 1 → 2`）。
4. 目录 `Commit`：将临时占名转为永久占有。
5. `NamingStep(action=2)`：调用 `Profile().Rename` 写入档案，更新 `CurrentKey`/`CurrentOwner`（`Phase: 2 → 3`）。
6. 目录 `Release` 旧名（按 `OldOwner` 比较并删除），再调 `NamingStep(action=3)` 清空在途状态（`Phase: 3 → 0`）。

| `Phase` | 状态含义 | 动作与异常恢复 |
| --- | --- | --- |
| 0 | 无在途改名（保留最近一笔回执） | 受理新请求键 |
| 1 | 意图已提交，旧名仍有效 | `Reserve` 被明确拒（`ErrKeyTaken`）时执行 `action=4` 撤回至 0 |
| 2 | 凭据已落库，档案仍为旧名 | `Commit` 明确报凭据失效（`ErrClaimNotFound`/`ErrClaimStale`）时执行 `action=5` 退回 1，下次重发重新占名 |
| 3 | 档案已是新名，新名已永久占有 | `Release` 报 `ErrOwnerMismatch` 说明旧名已不在名下，照常 `action=3` 完成 |

超时、回包丢失或提交结果未知时，流程停在原阶段，绝不撤销或释放新名；用同一请求键重发（含进程重启后）会从持久化阶段续做。属主格式为 `naming:<Player完整EntityID>:<Seq>`，单调递增的代际 `Seq` 确保迟到的旧名清理不会误删新名字。

## 内部接口与扩展点

常规业务只需使用 `NamingRename` 和 `profile.Rename`。扩展时涉及的内部入口：

| 入口 | 位置 | 说明 |
| --- | --- | --- |
| `Controller.HandleNamingRename` / `newNamingRenamer` / `Rename` | `game/controllers/naming.go` | 协议端点与改名协调器 |
| `handlerNamingBegin` / `handlerNamingStep` | `game/handler/naming_begin.go`、`naming_step.go` | `rollback=undo`（默认 `async`），操作 `view.INamingEntity` |
| `Naming().Begin` / `Step` / `Ticket` | `game/components/naming/naming.go` | 组件方法（`naming.CompTypeNaming`），返回可锁外持有的快照 `view.NamingTicket` |
| `Player.OnProfileRenaming` | `game/entities/player/naming.go` | 拦截并拒绝绕过目录的本地改名协议，返回 `naming_required` |

扩展建议：

- 增加敏感词、次数或冷却检查：加在 `HandleNamingRename`（或对 `ProfileRename` 与建角同时生效则加在组件 `Begin` 中做只读校验）。
- 扣费需与改名写档案同事务：加在 `Step` 的 `action=2` 分支内。
- 修改名字格式规则：改 profile 的 `NormalizeProfileName`。

## 配置与数据

本模块无自有配置键，依赖 `directory` Mod 两个必填键：

| 键 | 说明 |
| --- | --- |
| `directory.key_prefix` | Redis 键前缀，必填无缺省 |
| `directory.reservation_ttl` | 预留期，必填且为正（安装器默认写 60s） |

数据存储：

- `PlayerDao.Naming`（`NamingState`，store 键 `naming`，只落库不下发）：保存 `Seq`、`Operation`、`Target`、`Phase`、`ClaimKey`、`ClaimToken`、`CurrentKey`、`CurrentOwner`、`OldKey`、`OldOwner`。
- Directory（共享 Redis）：键 `player-name/<小写名>`，初始空名字不占名。

## 错误码与日志

模块错误码定义在 `internal/errors/naming.go`：

| 码 | 含义 |
| --- | --- |
| `naming_busy` | 已有另一笔改名在途，或步骤的代际/请求键不匹配 |
| `naming_invalid` | 请求键非法、同键换了目标名或未知步骤动作 |
| `naming_required` | 绕过协调器直接调用本地改名 handler 时被拒绝 |

同时原样透出 profile 名字错误码（`profile_name_empty`、`profile_name_long`、`profile_name_invalid`）及 Directory 错误码：`530101`（`ErrKeyTaken`，名字已被占）、`530102`（`ErrClaimNotFound`）、`530103`（`ErrClaimStale`）。

日志均在 `game/controllers/naming.go`（不打印目录凭据）：

| 级别 | 消息 | 时机 |
| --- | --- | --- |
| Info | `naming: rename completed` | 改名完成（带请求键、旧名、新名；重放时旧名可能为空） |
| Warn | `naming: rename unresolved` | 结果未知或内部失败（不含已被占、`naming_busy`、`naming_invalid`） |
| Error | `naming: request failed` | `NamingRename` 端点返回内部错误 |

## 和其他模块配合

本模块无 `with/` 目录，但通过初始化注册和事件监听接管以下路径：

- [profile](../profile/README.md)：在 `init` 中调用 `profile.RegisterRenamer`，并监听 `event.ProfileRenaming` 拦截绕过目录的本地改名。
- [enter](../enter/README.md) + profile：`EnterCreate` 新建角色时先经改名入口占名，重名则拒绝建角。

## 测试

```sh
roost module verify naming
```

自带用例在 `game/controllers`，使用真实 Directory 逻辑配内存存储、真实 Nest 引擎配内存提交器，不经过真实 Redis、MongoDB、WAL 和 TCP。真实依赖端到端测试见 `scripts/test-demo-login.sh`（设置 `DEMO_LOGIN_MODULES_ONLY=1` 可单独运行含 naming 的模块阶段）。

## 限制

- 不包含敏感词过滤、改名收费、次数或冷却限制；只改大小写仍按普通改名走占名流程。
- 不自动迁移安装本模块前已写入档案的旧名字，需工程自行导入目录。
- 不提供查询在途改名协议，也无全服扫描或后台自动清理任务；中断的改名需等待同一请求键重发推进。
- 仅保留最近 1 笔回执，后续新改名会覆盖它。
- Player 存档与 Directory 跨两个存储，故障恢复期间同一玩家可能短暂同时占用新旧两个名字。
- Player 事务使用默认 `async` 持久级别。整机掉电可能导致已回复的阶段转换丢失而目录已推进；用原请求键重发可继续完成，但若掉电后客户端换了请求键且原笔已在目录提交，旧属主名下的名字不会自动释放，需人工同时核对 Player 与 Directory 后处理（切勿只删单边）。
- `Profile().Rename` 与 DAO setter 仍是事务内底层原语，业务改名须走 `NamingRename` 或 `profile.Rename`（且只能在 Nest 事务外调用）。
- 同一游戏的所有 game 实例必须共用同一个 Redis 和相同的 `directory.key_prefix`，不同游戏不可共用前缀。
- 切勿改动 `resume` 的步骤顺序或在超时分支里撤销/释放新名。
- 成功日志在提交返回后写入，重试可能重复，不能当资产流水。
- 状态机绑定在 Player 上，公会名等其他唯一命名需另行实现。
- 真实 Redis 故障、各中间阶段崩溃恢复与跨机部署需在业务环境中自行演练。
