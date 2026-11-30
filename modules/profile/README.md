# profile

给玩家加一份档案：显示名、等级、等级内的经验。它带一条改名协议、服务端发经验的入口、升级时的钩子和事件，以及按玩家号读名字与等级的入口。

```sh
roost module add profile
```

依赖 enter，安装时会一起装上。业务服务要有 `nest` Mod。naming、attribute、dungeon 依赖它，装这些模块时会把它一起装上。

## 用法

档案是挂在 Player 上的一个组件。在已经锁住 Player 的 handler 里，通过 `Profile()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `AddExp(amount int64) (int32, error)` | 发经验，够就升级，一次可以连升多级。返回升了几级。不判重，调一次加一次 |
| `CheckAddExp(amount int64) error` | 只检查不执行。回答的业务码和 `AddExp` 相同，不写任何字段 |
| `Rename(name string) (string, error)` | 在事务内写名字。做名字校验，不查重。返回存下的名字 |
| `Card() ProfileCard` | 读名片 `ProfileCard{Name, Level}` |
| `DisplayName() string` | 读名字 |
| `Level() int32` | 读等级 |
| `Exp() int64` | 读当前等级内的经验 |

组件包 `game/components/profile` 里还有几个包级函数：

| 函数 | 作用 |
| --- | --- |
| `NormalizeProfileName(name string) (string, error)` | 只校验名字，返回去掉首尾空白的名字，不写实体。别的功能要按同一套规则校验名字时用它 |
| `Rename(ctx, registry, playerID, name) (name string, handled bool, err error)` | 事务之外的改名入口。没有人登记改名器时 `handled` 为 false，什么都没做。装了 naming 时转给它 |
| `RegisterRenamer(fn Renamer)` | 登记事务之外的正式改名入口。全进程只能登记一个，重复登记或传 nil 会 panic |
| `HasRenamer() bool` | 有没有登记改名入口 |
| `SwapRenamer(fn Renamer) Renamer` | 换掉已登记的改名入口并返回原来的。给场景测试用 |
| `ExpPerLevel() int64` | 读每升一级需要的经验 |
| `UseConfig(value Config)`、`CurrentConfig() Config` | 换上、读出当前配置。进程启动时由 bootstrap 调一次 `UseConfig` |

`Renamer` 的类型是 `func(context.Context, *app.Registry, int64, string) (string, error)`。

### 在玩家自己的 handler 里发经验

把 handler 的目标参数声明成 `view.IProfileEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
if err := target.Profile().CheckAddExp(amount); err != nil {
	return err // 什么都还没写
}
gained, err := target.Profile().AddExp(amount)
if err != nil {
	return err // 错误要原样返回，让整笔事务回滚
}
```

一笔事务里还要写别的字段或别的实体时，先用 `CheckAddExp` 把每一方都问一遍，都通过了再开始写。这样超出范围的发放在任何写入之前就被拒绝。

`AddExp` 不判重。请求可能重试时，在自己的状态里记下“这一次发过”，并让这个记录和经验在同一笔事务里提交。

### 从别处给玩家发经验

任务结算、关卡、后台任务这些不在该玩家事务里的地方，用生成的 Sender：

```go
gained, err := syncsender.NewProfileAddExpSender(client).Sync_ProfileAddExp(ctx, playerEntityID, amount)
```

返回这一次升了几级。它对应 handler `ProfileAddExp(amount)`，只给服务端用，没有协议和端点，客户端调不到。

### 读别的玩家的名字和等级

匹配按等级计分、榜单和好友列表显示名字时，按玩家的 Entity ID 读名片：

```go
card, err := syncsender.NewProfileCardSender(client).Sync_ProfileCard(ctx, playerEntityID)
```

返回 `view.ProfileCard{Name, Level}`，组件包里有同名别名 `profile.ProfileCard`。它是值，离开实体锁之后可以继续用。对应的 handler `ProfileCard` 只读，不产生提交，同样只给服务端用。

已经锁住同一个 Player 时，直接读 `owner.Profile().Level()`。

### 让客户端改名

模块自带协议 `ProfileRename`。改的是发请求的玩家自己的名字，玩家身份取自登录会话。应答里的 `Name` 是存下的名字，已经去掉首尾空白，客户端以它为准显示。

改名 handler 在写名字之前，会在 Player 上发布拦截事件 `event.ProfileRenaming{Name}`。监听返回错误，这次改名就被拒绝，什么都不写。拦截监听只做检查，不改状态。

装了 naming 时，这个协议自动改走全服唯一的改名流程。

### 发升级奖励

升级奖励写在 `game/components/profile/levelup.go` 的 `onLevelUp(from, to int32) error` 里。这个文件归工程所有，`AddExp` 让玩家升级之后会调它一次。例如装了 wallet 时每升一级送 50 金币：

```go
func (component *Component) onLevelUp(from, to int32) error {
	if _, err := component.owner.Wallet().Add(int64(to-from) * 50); err != nil {
		return err
	}
	return nil
}
```

钩子和经验、等级在同一笔事务里，返回错误时整笔回滚。升级之后要通知事务之外的功能（发邮件、推送、统计）时，在钩子里发 effect（`roost add effect <topic> -consumer <service>`）。effect 在提交之后才送出，回滚则不送。

### 在升级时做别的事

工程钩子成功之后，组件在 Player 上发布实体事件 `event.ProfileLevelUp{From, To}`。别的模块在自己的组件或 Player 的方法上写一个监听，不用改 profile 的文件：

```go
//roost:listen priority=10
func (c *Component) OnProfileLevelUp(ev event.ProfileLevelUp) error {
	// 和发经验在同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

模块自己的监听放在本模块的 `with/profile/` 里。写完运行 `roost generate`，它按优先级排好登记顺序：`priority` 大的先执行；同优先级时实体自己的监听先，再按组件类型号。不写 `priority` 时是 0。`//roost:listen` 的写法见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)的“实体事件”一节。

现有监听的优先级：

| 模块 | 优先级 | 做什么 |
| --- | --- | --- |
| activity | 40 | 重算活动条件 |
| attribute | 30 | 按升的级数成长属性 |
| mailbox | 20 | 按工程规则发升级奖励邮件 |
| task | 10 | 推进任务事件 `profile.level_up` |

任何一个监听返回错误，经验、等级和全部监听的写入一起回滚。

### 改规则

模块装进工程后就是业务代码，直接改：

| 想做的事 | 改哪里 |
| --- | --- |
| 改每级需要的经验 | 配置 `profile.exp_per_level` |
| 换经验曲线、加等级上限 | `game/components/profile/profile.go` 的 `planExp`。保持“不按升级数逐级循环” |
| 改名字规则 | `NormalizeProfileName`。naming 和新建角色的名字检查都经过它 |
| 加档案字段 | 别人能看的加在 `ProfileState`，只给本人的加在 `ProfilePrivateState` |

多角色、转职、多条经验线不适合直接用这个模块。可以借鉴两点：把档案按“别人可见”和“只给本人”拆成两个顶层字段，以及 `CheckAddExp` 这种“先全部检查、再全部写”的写法。

## 协议

| 协议 | 请求 | 应答 | 说明 |
| --- | --- | --- | --- |
| `ProfileRename` | `ProfileRenameRequest{Name}` | `ProfileRenameResponse{Code, Reason, Name}` | 改自己的名字 |

没有“读档案”的请求协议。档案随玩家自身视图同步下发。

## 数据

两个字段都挂在 `PlayerDao` 上，都落库并同步。

| 字段 | 内容 | 谁能看 |
| --- | --- | --- |
| `PlayerDao.Profile`（`ProfileState{Name, Level}`） | 名字、等级 | 别的玩家也可以看。给别的玩家做视图时，字段白名单里列它 |
| `PlayerDao.ProfilePrivate`（`ProfilePrivateState{Exp}`） | 当前等级内的经验 | 只给本人。给别的玩家的视图不要列它 |

`Name` 存的是去掉首尾空白之后的名字，没改过名时为空。`Exp` 在升级时会扣掉升级所需的部分。

同步按 DAO 的顶层字段决定给谁，所以档案拆成了两个字段。没升级的发放只改 `ProfilePrivate`，别的玩家的视图不会为它收到增量。

## 配置

安装器把配置写进业务服务配置的 `profile:` 段。

| 键 | 缺省 | 范围 | 含义 |
| --- | --- | --- | --- |
| `profile.exp_per_level` | 100 | 至少 1 | 每升一级需要的经验。每一级都要这么多 |

`--check-config` 和 `roost config check` 会按声明检查这个键。进程启动时装载一次。没有装载过配置的进程读到的是缺省值，模块自带的测试就是这样。

名字长度上限是代码常量 `ProfileNameMaxRunes = 16`，不在配置里。

## 事件

| 事件 | 什么时候发布 | 监听返回错误时 |
| --- | --- | --- |
| `event.ProfileLevelUp{From, To}` | `AddExp` 升了级，并且 `onLevelUp` 成功之后 | 发经验的整笔事务回滚 |
| `event.ProfileRenaming{Name}` | 改名 handler 写名字之前 | 这次改名被拒绝，什么都不写 |

一次发放连升多级，`onLevelUp` 只调一次，`ProfileLevelUp` 也只发布一次，参数是起止等级。

## 错误码

| 码 | 含义 |
| --- | --- |
| `profile_name_empty` | 名字去掉首尾空白后为空 |
| `profile_name_long` | 名字超过 16 个字符 |
| `profile_name_invalid` | 名字不是合法 UTF-8 |
| `profile_exp_invalid` | 经验数额不是正数 |
| `profile_exp_overflow` | 经验或等级超出存储范围，或者存档里的值已经坏了 |

被拒绝时不写任何字段。

## 文件

| 文件 | 内容 |
| --- | --- |
| `game/components/profile/profile.go` | 组件、类型号 `profile.CompTypeProfile`、工厂登记、`NormalizeProfileName`、`planExp` |
| `game/components/profile/levelup.go` | 升级钩子 `onLevelUp`，归工程所有 |
| `game/components/profile/rename.go` | 事务之外的改名入口和 `RegisterRenamer` |
| `game/components/profile/profile_config.go` | 配置声明 |
| `game/view/component_profile.go` | 组件对外的接口和 `ProfileCard` |
| `game/handler/profile_rename.go`、`profile_add_exp.go`、`profile_card.go` | 三个 Nest handler。改名和发经验是 `rollback=undo`，持久级别用缺省的 async |
| `game/controllers/profile.go` | 改名协议的端点 |
| `game/event/profile.go` | 两个事件 |
| `db/def/profile.go` | 状态定义 |
| `protocol/def/profile_rename.go` | 改名协议 |
| `internal/errors/profile.go` | 错误码 |

## 日志

- 改名成功记一条 Info，带玩家号和新名。装了 naming 时改名日志由它来记，带旧名、新名和请求键。
- GM 发经验只在升级时记一条，带 `levels_gained`。升级奖励邮件另外记 from 和 to。

## 和其他模块配合

naming、attribute、dungeon 直接依赖本模块。其余几行是联动：两个模块都装着时，安装器会写入对应的联动文件。

| 另一个模块 | 效果 |
| --- | --- |
| enter | 新玩家首次建档的那笔事务里把等级设为 1，和“已建档”标记一起提交。重进和冷加载不重置 |
| enter | 新建角色（`EnterCreate`）的名字按 `NormalizeProfileName` 校验，不合规在建档之前被拒。没装 naming 时名字在新建事务里写进档案，装了时经唯一改名入口占名 |
| gm | 多一条 GM 命令 `gm.player.add_exp`，参数 `{player_id, amount, note}`，经 `ProfileAddExp` 的 Sender 发经验。应答带 `player_id`、`entity_id`、`levels_gained` |
| naming | 接管改名：登记改名器，并监听 `ProfileRenaming` 拒绝本地改名 |
| attribute | 按等级算基础属性，升级时重算 |
| dungeon | 通关发经验，先 `CheckAddExp` 再 `AddExp` |
| task | 升级时把任务事件 `profile.level_up` 推进升的级数，和升级在同一笔事务里 |
| activity | 升级时在同一笔事务里重算活动条件 |
| mailbox | 升级时冻结奖励并发出 effect，消费者发一封奖励邮件。规则在归工程所有的 `MailboxProfileReward`，缺省不发 |
| scene | 把 `Profile` 登记为场景里旁人可见的字段 |
| itemuse | 多一种道具效果 `profile.exp`，使用道具时在同一笔事务里调 `AddExp` |
| unlock | 功能解锁读玩家当前等级。它不监听升级，也不自动追溯 |

初始等级不是一次升级，不调 `onLevelUp`，也不发布升级事件。建档之前已经被设成正等级的档保留原值。建档失败时初始等级和标记一起回滚，下次进入重试。

## 测试

```sh
roost module verify profile
```

模块自带的用例使用真实的 Nest 引擎和生成的 Sender，提交器是替身，可以注入提交失败。

## 限制

- 名字不查重、不查敏感词，改名不收费也不限次数。要全服唯一请装 naming，其余规则自己加在受理逻辑里。
- 名字最多 16 个字符，按字符数算，一个汉字算一个。上限是代码常量，要改就改 `ProfileNameMaxRunes`。
- 没有等级上限，经验曲线是平的。要上限或按等级查表，改 `planExp`。
- 改了 `profile.exp_per_level`，进程装载新值后对所有玩家生效，已存的等级内经验不会迁移。
- 只存等级内的经验，不记累计经验。要累计值请自己加字段。
- 没有头像、签名、称号这些字段，也没有客户端查别人档案的协议。服务端读别人的档案用 `ProfileCard`，给旁人看用视图的字段白名单。
- `AddExp` 不判重，同一次发放调两次就加两次。调用方要自己记下“发过了”，并和经验放在同一笔事务里。
- `AddExp` 返回错误时不要吞掉继续提交。升级钩子或监听失败时等级已经在事务里改过，吞掉错误会让等级升了、奖励没发。
- `CheckAddExp` 只回答经验和等级放不放得下，不预演升级钩子和监听会不会失败。
- 升级钩子和监听只能改同一个 Player，不能做外部 I/O。要通知别的服务就发 effect。
- 一次大额发放可以连升很多级，钩子和监听只调一次。按 `to-from` 算总数，不要逐级循环做重活。
- `BuildEntity` 出来的档等级是 0，还不是可进入游戏的角色。初始 1 级由 enter 的建档事务写入，构造实体的代码不要绕过 Nest 直接写持久字段。
- 在 `EnterGame` 里直接建成的玩家不经过新建角色的名字检查，名字是空的，要用改名协议起名。
- 档案靠玩家自身视图同步，客户端要打开自身视图才收得到。装 enter 时安装器会代办。
- 所有入口只在持有这名 Player 的 game 进程里有效。
- GM 命令 `gm.player.add_exp` 不判重、不自动重试。超时不等于没生效，重发前先核对等级。
- 成功日志在提交返回之后才写，重试时可能重复，不能当流水账。
- 用 game-demo 模板的工程里，模块的 `ProfileAddExp` 只改 Player，不记 World 上的全服累计经验。要记累计时用 demo 自己的 `AddExp` handler。
- 模块自带的测试不经过真实的数据库和网络，上线前要在真实环境里自己验一遍。
