# skillbook

服务启动时，把 `game/modules/skills/` 下的技能定义编译成一份只读的**技能目录**。客户端从它查技能 ID，别的功能从它取编译好的 `skill.Program`。它只管目录的编译、发布和查询，不执行技能。

```sh
roost module add skillbook
```

没有模块依赖，工程要有协议功能。combat 依赖它，装 combat 时会把它一起装上。

技能定义是 JSON 文件，格式见 [gameplay/skill](../../gameplay/skill/README.md)。

## 用法

### 加技能、改技能

在 `game/modules/skills/` 下增改 `*.json`。一个文件一个技能，ID 不能重复。模块自带一个样例 `fireball.json`，ID 是 `skill.<工程名>.fireball`，有了自己的技能后把它删掉。

定义通过 `go:embed` 编进二进制，所以改完要重新构建并重启服务。

写坏的定义会让服务起不来。改完可以先跑一遍编译检查：

```sh
GOWORK=off go test ./game/modules/skills/
```

`roost doctor` 的 `skills:catalog` 项跑的是同一条测试，用的编译环境和服务启动时相同。

### 往编译环境里加业务能力

技能定义要用到业务自己的 Host 能力或状态时，在包 `game/modules/skillbook` 里加一个文件，在 `init` 里登记：

```go
package skillbook

import "github.com/tjbdwanghaibo/roost-core/gameplay/skill"

func init() {
	OnCompileEnvironment("mygame", func(e *skill.CompileEnvironment) {
		// 在这里改 e，例如往 e.Gameplay.Statuses.Entries 里追加状态
	})
}
```

也可以直接改 `skillbook_rules.go`。

登记只能放在包的 `init` 里，服务跑起来之后不能再换。名字为空、函数为 nil 或者名字重复都会 panic。

每次取编译环境都从一份新的框架缺省环境出发，按名字顺序调用所有登记的函数，全部调用完再统一计算摘要。

### 施法时取 Program

```go
program, err := skillbook.LookupProgram(registry, id)
```

拿到的是启动时编译好的那一份，只读。不要在请求路径上重新编译。

### 恢复持久化的施法

```go
resolver, err := skillbook.Resolver(registry)
```

把 `resolver` 交给技能运行时，用来恢复 checkpoint。它的 `ResolveProgram(id, digest)` 会同时核对游戏逻辑摘要。技能改过规则之后，即使 ID 没变，旧的施法也接不上去，返回的错误包着 `skill.ErrCheckpointProgram`。

### 用同一份编译环境做别的事

离线检查、计算摘要这类需要和目录保持一致的地方，用 `skillbook.CompileEnvironment()`。

### 让客户端查目录

客户端发 `SkillCatalog`，拿到本服务启动时编译出的全部技能 ID 和告警总数。发布检查可以据此拒绝告警数不为 0 的版本。

## 协议

定义在 `protocol/def/skillbook_catalog.go`，协议组 `game`。

| 消息 | 字段 | 说明 |
| --- | --- | --- |
| `SkillCatalogRequest` | 无 | 查询本服务的技能目录 |
| `SkillCatalogResponse` | `Code`、`Reason`、`Skills`、`Warnings` | `Skills` 是排好序的技能 ID，`Warnings` 是编译告警的总数。目录没在运行时只填 `Code` 和 `Reason` |

端点是 `game/controllers/skillbook.go` 里的 `Controller.HandleSkillCatalog`。它直接读目录，不经过 Nest。

## 服务端接口

包 `game/modules/skillbook`：

| 函数 | 作用 |
| --- | --- |
| `Start(registry) (func(context.Context) error, error)` | 模块的启动入口。编译全部定义，把目录发布成能力 `skillbook.catalog`，返回停止函数 |
| `Read(registry) ([]string, int32, error)` | 技能 ID 列表和告警数。列表是复制出来的，改它不影响目录 |
| `LookupProgram(registry, id) (*skill.Program, error)` | 按 ID 取启动时编译好的 Program |
| `Resolver(registry) (skill.ProgramResolver, error)` | 给技能运行时恢复 checkpoint 用的解析器 |
| `CompileEnvironment() skill.CompileEnvironment` | 工程的技能编译环境。启动、doctor 和别的功能用的是同一份 |
| `OnCompileEnvironment(name string, apply func(*skill.CompileEnvironment))` | 登记一个修改编译环境的函数 |

包 `game/modules/skills`：

| 函数 | 作用 |
| --- | --- |
| `CompileAll(environment) (*Catalog, error)` | 把内嵌的 `*.json` 全部解析、编译。`Catalog` 里是 `Programs` 和 `Diagnostics` |

## 启动和停止

`Start` 由生成的 bootstrap 调用，时机在框架 Mod 启动之后、业务 Init 之前。所以业务 Init 里就可以读目录。

启动时一次编译完所有定义。下面任何一种情况都会让 `Start` 返回错误，目录不会发布，服务起不来：

- 某个定义解析失败。
- 编译出了错误级的诊断。
- 两个定义的 ID 相同。

告警不阻止启动，只计数。

目录发布之后不再修改。停机时业务先停，然后调用停止函数把目录标成已停止。此后 `Read`、`LookupProgram`、`Resolver` 都返回错误。停止函数可以重复调用。

## 数据

没有玩家状态，也没有配置表。目录是服务级的内存对象，启动后只读。

留给工程修改的文件：

| 文件 | 内容 |
| --- | --- |
| `game/modules/skills/*.json` | 技能定义 |
| `game/modules/skillbook/skillbook_rules.go` | 编译环境和登记点 |

`skillbook.go` 里是“先全部编译成功，再发布”的次序，不要改它。

## 错误码

模块没有自己的业务码。目录不可用时返回的错误不带码，客户端收到的是通用的内部错误码 `errcode.CodeInternal`。

## 和其他模块配合

- 装了 [combat](../combat/README.md)：多一个文件 `game/modules/skillbook/combat_environment.go`，登记 `OnCompileEnvironment("combat", …)`，往编译环境的状态目录里加 `stun` 和 `silence` 两条战斗状态。
- combat 在自己的启动入口里调用 `skillbook.Resolver`、`skillbook.LookupProgram` 和 `skillbook.CompileEnvironment()`。

## 限制

- 只有目录，不执行技能。施法协议、技能 Runtime、Host、冷却和目标选择在 combat 模块或你自己的玩法里。
- 不记录玩家学会了哪些技能。这份状态要自己加。
- 不支持热更新。改定义要重新构建并重启。
- 客户端只能拿到技能 ID 和告警数，拿不到技能的具体内容。客户端侧的技能逻辑也不在这里。
- 所有玩家看到同一份目录，不能按玩家或按服下发不同的技能集。有这类需求要自己写，可以沿用“启动时编译、失败拒绝起服、发布后只读”和“用摘要防止新定义接到旧存档上”这两个做法。
- 每个业务进程各自编译一份目录，进程之间不共享。
- 目录只能启动一次。重复调用 `Start` 会因为能力已经登记而失败，已经在运行的目录不受影响。停止之后也不能再启动，要重启进程。
- `Start` 在业务 Init 之前运行，不能依赖业务 Init 里才发布的能力。
- 自动接线只在生成的 bootstrap 里生效。手动构造服务时要用 `NewWithModules()`，否则目录不会启动。

## 测试

```sh
roost module verify skillbook
```

模块自带的用例都在进程内运行，不经过网络。`SkillCatalog` 走真实 TCP 的路径没有覆盖。
