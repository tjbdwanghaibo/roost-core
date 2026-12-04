# profile

给玩家加一份基础档案：显示名、等级和等级内经验。提供客户端改名协议、服务端发经验入口、升级钩子与事件，以及跨系统读取名片（名字与等级）的只读入口。

```sh
roost module add profile
```

依赖 [enter](../enter/README.md)，安装时会一起装上。业务服务需要 `nest` Mod。[naming](../naming/README.md)、[attribute](../attribute/README.md)、[dungeon](../dungeon/README.md) 依赖本模块。

## 用法

### 在服务端读写档案与发经验

档案组件挂在 Player 上（`profile.CompTypeProfile`，接口在 `game/view/component_profile.go`）。在持有 Player 锁的 handler 中（目标声明为 `view.IProfileEntity` 或 `view.PlayerEntity`）通过 `Profile()` 调用：

| 方法 | 作用 |
| --- | --- |
| `AddExp(amount int64) (int32, error)` | 发经验并在满足条件时连升多级，返回升了多少级；不判重 |
| `CheckAddExp(amount int64) error` | 只检查经验与等级是否溢出，不写任何字段 |
| `Rename(name string) (string, error)` | 事务内校验并写入显示名（不查重），返回去掉首尾空白后的名字 |
| `Card() ProfileCard` | 读取名片 `ProfileCard{Name, Level}` |
| `DisplayName() string`、`Level() int32`、`Exp() int64` | 分别读取名字、等级和当前等级内经验 |

包 `game/components/profile` 还提供以下包级函数：

| 函数 | 作用 |
| --- | --- |
| `NormalizeProfileName(name string) (string, error)` | 校验名字并返回去掉首尾空白后的结果，不写实体 |
| `Rename(ctx, registry, playerID, name) (string, bool, error)` | 事务外的改名入口；未注册外部改名器时 `handled` 为 `false`，装了 naming 时自动转交它 |
| `RegisterRenamer(fn Renamer)`、`HasRenamer()`、`SwapRenamer(fn)` | 注册/查询/测试替换事务外改名器（`Renamer` 签名为 `func(context.Context, *app.Registry, int64, string) (string, error)`）；重复注册或传 nil 会 panic |
| `ExpPerLevel() int64`、`UseConfig(Config)`、`CurrentConfig() Config` | 读取或切换模块配置（进程启动时由 bootstrap 调用 `UseConfig`） |

多方写入的事务中，建议先调 `CheckAddExp` 预检再写状态：

```go
if err := target.Profile().CheckAddExp(amount); err != nil {
	return err
}
gained, err := target.Profile().AddExp(amount)
if err != nil {
	return err // 原样返回，让 Nest 回滚整笔事务
}
```

**不要吞掉 `AddExp` 的错误。** 升级钩子或监听失败时等级已在事务里修改，必须交还 Nest 回滚。

不在该玩家事务里时，用生成的同步 Sender 发经验或读名片（两者仅限服务端调用，无客户端协议）：

```go
gained, err := syncsender.NewProfileAddExpSender(client).Sync_ProfileAddExp(ctx, playerEntityID, amount)
card, err := syncsender.NewProfileCardSender(client).Sync_ProfileCard(ctx, playerEntityID)
```

`ProfileCard` handler 为只读操作，不产生持久提交。

### 让客户端改名

客户端发 `ProfileRename` 协议（`protocol/def/profile_rename.go`），身份取自登录会话：

| 协议 | 请求 | 应答 |
| --- | --- | --- |
| `ProfileRename` | `ProfileRenameRequest{Name}` | `ProfileRenameResponse{Code, Reason, Name}`（`Name` 为去空白后存下的名字） |

写名字之前，handler 会在 Player 上发布拦截事件 `event.ProfileRenaming{Name}`；任一监听返回错误都会拒绝此次改名且不写字段。安装了 [naming](../naming/README.md) 后，`ProfileRename` 端点自动转走全服唯一改名流程。

没有单独的“读档案”协议，档案随玩家自身视图同步下发。

### 升级钩子与升级事件

一次 `AddExp` 触发升级（即使连升多级）只执行一次以下流程，全部在发经验的同一笔事务中：

1. 调用工程文件 `game/components/profile/levelup.go` 中的 `onLevelUp(from, to int32) error`，适合直接发同实体升级奖励（如 `owner.Wallet().Add(int64(to-from) * 50)`）；需通知外部服务（邮件、推送、统计）时在此发 effect（`roost add effect <topic> -consumer <service>`）。
2. 发布实体事件 `event.ProfileLevelUp{From, To}`，由其他模块用 `//roost:listen` 订阅（写法见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)的“实体事件”一节）：

| 监听模块 | 优先级 | 动作 |
| --- | --- | --- |
| activity | 40 | 重算活动条件 |
| attribute | 30 | 按升级数成长属性 |
| mailbox | 20 | 按工程规则发升级奖励邮件 |
| task | 10 | 推进任务事件 `profile.level_up` |

钩子或任一监听返回错误，经验、等级及所有监听写入整笔回滚。

### 自定义规则

- 调整每级固定经验：修改配置 `profile.exp_per_level`。
- 更换经验曲线或增加等级上限：改 `game/components/profile/profile.go` 中的 `planExp`（保持 O(1) 计算，不要按级数循环）。
- 调整名字规则：改 `NormalizeProfileName`（naming 和新建角色均复用它）。
- 扩展档案字段：别人可见的放 `ProfileState`，仅本人可见的放 `ProfilePrivateState`。

## 配置与数据

配置定义在 `game/components/profile/profile_config.go`，安装时写入业务服务配置的 `profile:` 段，支持 `--check-config` 和 `roost config check` 校验：

| 键 | 缺省 | 范围 | 含义 |
| --- | --- | --- | --- |
| `profile.exp_per_level` | `100` | 至少 1 | 每升一级所需经验（平曲线） |

名字最大长度由常量 `ProfileNameMaxRunes = 16` 控制（按 Unicode 字符数计算，一个汉字算 1）。

数据定义在 `db/def/profile.go`，拆成两个顶层字段以隔离同步可见范围（未升级的经验变动只写 `ProfilePrivate`，不触发他人的视图增量）：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.Profile`（`ProfileState{Name, Level}`） | 显示名、等级 | `profile` | 是 | 是，可加入他人视图白名单 |
| `PlayerDao.ProfilePrivate`（`ProfilePrivateState{Exp}`） | 当前等级内经验 | `profile_private` | 是 | 是，仅本人可见 |

## 错误码与日志

错误码定义在 `internal/errors/profile.go`（被拒绝时不写任何字段）：

| 码 | 含义 |
| --- | --- |
| `profile_name_empty` | 去首尾空白后名字为空 |
| `profile_name_long` | 名字超过 16 个字符 |
| `profile_name_invalid` | 不是合法 UTF-8 |
| `profile_exp_invalid` | 经验数额不是正数 |
| `profile_exp_overflow` | 经验或等级溢出，或存档已有负值 |

日志：本地改名成功记录 Info `profile: rename completed`（安装 naming 后改由 naming 记日志）；GM 发经验升级时记录 Info `profile: level gain confirmed`。

## 和其他模块配合

- enter（`profile/with/enter`）：以 `priority=20` 监听 `event.EnterFirst`，首次建档时将等级设为 1（不触发升级钩子与事件，重进或已有正等级时不重置）；`EnterCreate` 名字校验复用 `NormalizeProfileName`。
- gm（`profile/with/gm`）：注册 GM 命令 `gm.player.add_exp`，参数 `{player_id, amount, note}`，返回 `player_id`、`entity_id`、`levels_gained`。
- naming：通过 `RegisterRenamer` 与监听 `event.ProfileRenaming` 接管改名，强制走全服唯一目录。
- attribute / dungeon / task / activity / mailbox / scene / itemuse / unlock：分别接入升级成长、通关发经验、升级任务/活动/邮件、场景公开 `Profile`、经验书效果与等级解锁。

## 测试

```sh
roost module verify profile
```

自带用例使用真实 Nest 引擎、生成 Sender 与内存提交器，不经过真实数据库和网络。

## 限制

- 名字不查重、不查敏感词，改名不收费、不限次数；全服唯一需装 [naming](../naming/README.md)，其余受理规则自行补充。
- 无等级上限、仅支持平经验曲线且只存等级内经验（不记累计经验）；调整 `profile.exp_per_level` 后对所有玩家立即生效，不自动迁移已有等级内经验。
- 不含头像、签名、称号或客户端查他人档案协议；服务端读他人信息用 `ProfileCard`。
- `AddExp` 与 GM 命令 `gm.player.add_exp` 均不判重；需防重发时调用方须在同事务自建去重状态，GM 超时前先核对等级。
- `CheckAddExp` 只检查数值溢出，不预演升级钩子与监听是否失败；升级钩子和监听仅能改同实体且不能做外部 I/O，连升多级应按 `to - from` 批量计算。
- 直接 `BuildEntity` 创建的空实体等级为 0，初始 1 级由 enter 建档事务写入；通过 `EnterGame` 直接建成的玩家不经新建角色名字校验，初始名字为空。
- 成功日志在提交返回后写入，重试可能重复，不能当资产流水。
- 所有入口仅在持有该 Player 的 game 进程内有效；在 `game-demo` 工程中，若需同步累计 World 全服经验请用 demo 自带的 `AddExp` handler。
