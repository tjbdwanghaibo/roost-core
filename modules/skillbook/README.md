# skillbook

服务启动时将 `game/modules/skills/` 下的技能 JSON 编译为进程内只读的**技能目录**，供客户端查询技能列表、供业务或战斗运行时获取编译后的 `skill.Program` 与 checkpoint 解析器。本模块只管目录的编译、发布与查询，不负责施法执行。

```sh
roost module add skillbook
```

无模块依赖，工程只需启用 `protocol` 特性。[combat](../combat/README.md) 依赖本模块。技能 JSON 格式见 [gameplay/skill](../../gameplay/skill/README.md)。

## 用法

### 管理技能定义

在 `game/modules/skills/` 下维护 `*.json`（一文件一技能，ID 不可重复）。自带样例 `fireball.json`（ID 为 `skill.<工程名>.fireball`），添加自有技能后可直接删掉。

JSON 文件通过 `go:embed` 编进二进制。修改后可先运行本地编译检查，再重新构建服务：

```sh
GOWORK=off go test ./game/modules/skills/
```

`roost doctor` 的 `skills:catalog` 检查使用同一套编译环境。

### 扩展编译环境

若技能定义需要用到自定义 Host 能力或状态，可在 `game/modules/skillbook` 包内新增文件并通过 `OnCompileEnvironment` 在 `init` 中登记（或直接改 `skillbook_rules.go`）：

```go
package skillbook

import "github.com/tjbdwanghaibo/roost-core/gameplay/skill"

func init() {
	OnCompileEnvironment("mygame", func(e *skill.CompileEnvironment) {
		// 例如往 e.Gameplay.Statuses.Entries 追加自定义状态
	})
}
```

登记函数仅限 `init` 调用（空名、nil 或重名会 panic）。每次生成编译环境都会基于框架默认环境按名称排序执行全部钩子，最后统一计算权威摘要。

### 读取 Program 与恢复施法

在业务代码或战斗模块中通过 `game/modules/skillbook` 访问已编译目录：

```go
program, err := skillbook.LookupProgram(registry, id)
resolver, err := skillbook.Resolver(registry)
```

`Resolver` 返回的 `skill.ProgramResolver` 在恢复持久化 checkpoint 时会同时核对技能 ID 与 `GameplayDigest`。规则变更后旧施法无法继续挂载，返回包装 `skill.ErrCheckpointProgram` 的错误。离线检查或计算摘要可用 `skillbook.CompileEnvironment()`。

### 客户端查询目录

客户端发 `SkillCatalog` 协议（`protocol/def/skillbook_catalog.go`，协议组 `game`），由 `Controller.HandleSkillCatalog` 直接读取内存目录，不经过 Nest：

| 消息 | 字段 | 说明 |
| --- | --- | --- |
| `SkillCatalogRequest` | 无 | 查询本服务编译的技能目录 |
| `SkillCatalogResponse` | `Code`、`Reason`、`Skills`、`Warnings` | `Skills` 为排序后的技能 ID 列表，`Warnings` 为编译告警总数（发布检查可据此拦截非零告警） |

## 服务端接口与生命周期

包 `game/modules/skillbook`：

| 函数 | 作用 |
| --- | --- |
| `Start(registry) (func(context.Context) error, error)` | 启动入口：编译全部技能并注册能力 `skillbook.catalog`，返回停止函数 |
| `Read(registry) ([]string, int32, error)` | 返回技能 ID 列表副本和告警总数 |
| `LookupProgram(registry, id) (*skill.Program, error)` | 按 ID 获取启动时编译的只读 Program |
| `Resolver(registry) (skill.ProgramResolver, error)` | 获取用于恢复 checkpoint 的解析器 |
| `CompileEnvironment() skill.CompileEnvironment` | 构建工程统一的技能编译环境 |
| `OnCompileEnvironment(name, apply)` | 在 `init` 中注册编译环境扩展钩子 |

包 `game/modules/skills` 提供 `CompileAll(environment) (*Catalog, error)`，解析并编译全部内嵌 JSON。

`Start` 由生成的 bootstrap 在框架 Mod 启动后、业务 Init 前自动调用：任何解析失败、错误级编译诊断或重复技能 ID 都会阻止服务启动（告警仅计数并记 Info 日志 `skill catalog compiled`）。目录发布后只读；停机时业务先停，随后停止函数将目录标记为已停止，之后所有查询返回错误。

## 数据与错误码

模块不持有玩家状态，也无配置表。无独立业务错误码，目录不可用时向客户端返回通用内部错误码 `errcode.CodeInternal`。

修改 `game/modules/skills/*.json` 或 `game/modules/skillbook/skillbook_rules.go` 来定制内容，不要破坏 `skillbook.go` 中“全部编译成功后再发布”的顺序。

## 和其他模块配合

- [combat](../combat/README.md)：通过 `combat/with/skillbook` 生成 `game/modules/skillbook/combat_environment.go`，登记 `OnCompileEnvironment("combat", …)` 向编译环境注入 `stun` 和 `silence` 两种状态；combat 启动时复用 `LookupProgram`、`Resolver` 和 `CompileEnvironment`。

## 测试

```sh
roost module verify skillbook
```

自带用例在进程内运行，不经过真实网络；`SkillCatalog` 的 TCP 链路需在业务环境中验证。

## 限制

- 不包含技能执行、冷却、目标选择和玩家已学技能状态（施法与运行时见 combat 或自建玩法）。
- 技能定义通过 `go:embed` 内嵌，不支持热更新，修改后必须重新构建并重启服务。
- 客户端只能获取技能 ID 列表与告警数，拿不到技能定义内容；所有玩家共享同一份服务级目录，不支持按玩家或按服差异化下发。
- 每个业务进程各自编译一份只读目录，进程间不共享。
- 目录在单进程生命周期内只能启动一次，停止后不能重启；`Start` 在业务 Init 之前运行，不能依赖业务 Init 发布的能力。
- 自动接线依赖生成的 bootstrap，手动构造服务时需使用 `NewWithModules()`。
