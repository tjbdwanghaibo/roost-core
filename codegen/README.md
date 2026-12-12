# roost-codegen

roost-codegen 是 roost-core 的项目脚手架和代码生成工具，命令行入口叫 `roost`。它读源码里的标记注释（`//roost:dao`、`//roost:nest` 等），生成持久化、同步、协议、配置表这些写错就会丢数据的样板代码。生成的代码可以重复生成，也能在 CI 里校验是否最新。

第一次建工程、加业务、跑生成时读这篇。

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost project new planet -module github.com/your-account/planet -mods configdata
cd planet
roost project next
```

模块路径是 `github.com/tjbdwanghaibo/roost-core/codegen/…`。生成器和 roost-core 用同一个 tag 发布，版本变化看根目录的 [CHANGELOG](../CHANGELOG.md)。生成的代码在运行时依赖 roost-core 的 `dataengine`、`entity`、`nest`、`safemap` 等包。生成器运行前会检查工程要求的框架版本是否满足兼容下限。game-demo 模板在 [demo](../demo/README.md)。

## 安装 roost CLI

不想装到本机，可以直接用最新版本运行。这样也不用把 codegen 加进业务 module：

    go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest help

装成本地命令：

    go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
    roost version
    roost env doctor
    roost help beginner

`roost help` 列出全部能力。`roost help <能力>` 给出这个能力的用途、命令、配置或标记，以及最小示例，不用打开仓库文档。专题清单见[命令与标记参考](docs/CODEGEN_REFERENCE.zh-CN.md)的“内置帮助”一节。查看生成工程自带的 Makefile 快捷目标列表可以运行 `roost help-make`。Windows 的安装和 PATH 设置见[项目生成器](docs/PROJECT_GENERATOR.zh-CN.md)的“Windows 安装与 PATH”一节。

## 创建项目

按需组合服务和 Mod：

```sh
roost project new planet -module github.com/your-account/planet -services game,lobby \
  -mods configdata,etcd,redis,mongo,nats,syncbus,remote_entity
```

`-services` 声明普通业务服务。这里是 `game` 和 `lobby` 两个进程。

也可以直接选用起步形态（`-template`）或玩法配方（`-recipe`）：

```sh
# 起步形态：game（单业务服务 + Nest + Player/World，可用 -framework 按需加托管框架服务）、
# game-demo（完整演示工程 + 全部九个框架服务）、lobby（不带 game，托管 account/lobby/relay/rank；Rank 只供大厅内部调用）
roost project new planet -module github.com/your-account/planet -template game -framework rank,chat
roost project new party  -module github.com/your-account/party  -template lobby

# 在 game 形态上叠加业务配方：casual（休闲养成）、turn-pvp（回合制房间）、cellworld（固定两格大世界）
roost project new mygame -module github.com/your-account/mygame -recipe casual
roost project new arena  -module github.com/your-account/arena  -recipe turn-pvp
roost project new world  -module github.com/your-account/world  -recipe cellworld
```

第一次上手建议用 `-mods configdata` 建一个轻量项目，不用先搭 MongoDB、Redis、NATS、Nest WAL 和跨服依赖。

进入项目后，先跑 `roost project next`（或 `make next`）。它会根据当前工程状态，给出下一步最合适的动作和理由。

`-features`、`-mods`、`-template` 和 `-recipe` 的完整清单，`roost.yaml` 字段，以及 CI/CD 和部署模板，见[项目生成器](docs/PROJECT_GENERATOR.zh-CN.md)。

### 让玩家经独立 Gate 接入

先让工程有玩家 TCP 和 account：

    roost module add login

再用一条命令加上 Gate 服务、Game Ingress 和两端的配置：

    roost add gate

细节看 `roost help gate`。

### 在本机启动全部服务

| 命令 | 做什么 |
| --- | --- |
| `make dev-up` | 用 compose 起基础设施 |
| `make dev-run` | 先托管服务、后业务服务，依次编译启动，并等每个进程的 `/readyz` |
| `make dev-smoke` | 只用于 game-demo 工程：两个机器人走完整条链 |
| `make dev-status` | 查看服务状态 |
| `make dev-stop` | 停止服务 |

## 写第一条业务

第一条业务不需要手写协议 Registry、Entity 工厂、Manager、import、字段 tag 或 Sender 接线：

```sh
roost add access player --service game
roost add transport tcp
roost add entity Player
roost add component Profile --entity Player
roost add dao Player --entity Player
roost add handler RenamePlayer --entity Player --component Profile
roost add protocol RenamePlayer --group game --handler player
# 编辑 Request 字段和 handler 参数后
roost add endpoint RenamePlayer --handler player
roost add protocol EnterGame --group game --handler player
roost add endpoint EnterGame --handler player --lifecycle Player   # 登录时调 GetOrCreate
roost generate
roost project doctor --workflow first-business
```

每个实体包都会由 `roost generate` 自动生成 `lifecycle_gen.go`（封装 `wiring/entitylifecycle`），无需再单独运行 `roost add lifecycle`（该子命令已于 v1.47.0 移除），登录或建档边界直接调用 `<entity>.LifecycleFromRegistry(registry)` 即可。

Component 和 DAO 会自动挂到目标 Entity 上。每个组件写在自己的包 `game/components/<包>/` 里，对外接口在 `game/view/component_<包>.go`，实体结构体只声明挂载字段。

玩法逻辑写在组件里。handler 接收生成的窄接口 `view.I<X>Entity`，经访问器调用组件方法，再通过 DAO 生成的 mutator 修改状态。

生成项目里的 `docs/FIRST_BUSINESS.zh-CN.md` 有完整的、可以照抄的例子。

## 定义 DAO 并生成

在 `db/def/hero.go` 中定义：

```go
package def

//roost:dao coll=heroes db=main dbscope=sid
type HeroDao struct {
	Name  string          `store:"1"`                // 默认持久并同步
	Level int32           `store:"2"`
	Exp   int64           `store:"3" dao:"nosync"`    // 只持久化，不同步给客户端
	Cache int64           `store:"4" dao:"nopersist"` // 只同步，不落库
	Tmp   int             `dao:"-"`                  // 完全排除
	Items map[int64]int32  `store:"5" dao:"map=fast"`  // 辅助选项不改变默认双开
}
```

在项目里运行（项目根目录要有 `roost.yaml`）：

    roost generate

输出是 `generated: db/gen_hero_dao.go`。再跑一次时如果内容没变，就不写文件，只输出 `unchanged: ...`，文件的 mtime 也不变。

生成的 DAO 用私有字段存数据。业务只能经生成的 getter 和 mutator 读写，所以 dirty 追踪、回滚和同步都不会被绕过。tag 语法、生成物和解析错误见[命令与标记参考](docs/CODEGEN_REFERENCE.zh-CN.md)的“DAO 生成器”一节。

在 CI 里用 `roost generate --check` 确认生成物已经提交，而且是最新的。

## 生成器一览

| 生成器 | 输入标记 / 约定 | 产出 | 解决什么问题 |
| --- | --- | --- | --- |
| `dao` | `//roost:dao`、`//roost:redisdao` + 字段 `dao:"..."` tag | `gen_<name>_dao.go`、`gen_<name>_nested.go`、`gen_<name>_redis_dao.go` | 持久化 / 同步字段的 dirty 追踪、字段级 patch、事务回滚，全部经生成的 mutator 收口 |
| `protocol` | `protocol/def` 下的 `//roost:proto` `//roost:protocol` `//roost:msg` 标记 | `.proto`、pb Go 代码、msgid、player_bind、协议 handler、robot 注册表、协议 manifest | 用 Go struct 单一来源维护协议，也支持从 `.proto` 反向生成；Gate 会话路由协议的写法见[标记手册](docs/TAGS.zh-CN.md#会话路由协议) |
| `entity` | `//roost:entity id=...` | `<entity>_gen_wire.go` | Entity 工厂、组件 / DAO 装配、hook 接线 |
| `nest` | `//roost:nest [target=...] [sync] [rollback=state\|undo] [durability=memory\|async\|strict\|pipelined]` | `<source>_nest_gen.go`、`sender/`、`syncsender/`、`game/bootstrap/nest.go` | handler 的 invoke 包装、显式注册与可注入的类型化 Sender |
| `tablegen` | `configs/schema` 下 `//roost:table`、`//roost:object` | Go 访问代码、CSV 模板、CSV→JSON 数据 | 配置表 schema、策划填表模板与运行时数据的一致性 |
| `cfggen` | 一个 YAML schema 文件（tables / globals / beans） | 单文件 Go 绑定与类型化访问器 | 配置定义零手写 Go |
| `attribute` | `//roost:attribute` | `gen_<profile>_attribute.go` | 属性 profile 的计算 / 聚合代码 |
| `webroute` | `//roost:web` | 路由注册代码 | HTTP 路由注册不再手写 |
| `errcode` | `errcode.Define(code, name, msg)` 调用 | `docs/generated/errcode.csv` | 错误码清单导出与查重 |
| `servicerpc` | 手写服务接口上的 `//roost:rpc` | `<iface>_rpc_gen.go`（传输）与 `<iface>_rpc_assembly_gen.go`（装配） | 服务拆成独立进程后调用方只查接口，传输层从接口生成 |
| `roost id` | 各类标记中的 `id=/kind=/type=/code=` | —（校验命令） | 按 `roost.yaml` 的 ID 空间查冲突、分配下一个可用 ID |

每个生成器都能单独运行（`cmd/<name>`），也可以由 `roost generate` 按依赖顺序统一编排。每个生成器的写法、参数和拒绝规则见[命令与标记参考](docs/CODEGEN_REFERENCE.zh-CN.md)。

## 常用 CLI 命令

除 `roost project`、`roost generate` 和 `roost add` 外，日常开发与发布还会用到以下顶层子命令：

| 命令 | 做什么 |
| --- | --- |
| `roost module <list\|plan\|add\|verify>` | 查看、规划、安装和验收内置业务模块 |
| `roost client sync --from <srv> [--lang csharp\|ts] [--to <dir>] [--config-code-to <dir> --config-data-to <dir>] [--dry-run]` | 把服务端导出的协议（C# / TS）和配置表（C# 代码与 JSON 数据）同步到客户端仓库，并打印消息号、错误码、表结构与数据版本差异 |
| `roost config check [--service <svc> \| --all] [--file <path>] [--production] [--keys-only] [--json]` | 按 Mod 与业务配置声明检查配置键、跨 Mod 规则及多服务一致性 |
| `roost config enable\|disable player-tcp [--service <svc>] [--file <path>]` | 安全开关玩家 TCP 监听；开启前会确认 `auth.go` 已替换默认的拒绝骨架 |
| `roost id next <kind> [--group <g>]` / `roost id check` | 从 `roost.yaml` 的 ID 空间分配下一个空闲编号，或校验编号冲突与越界 |
| `roost id entity <entity-id>` / `--unique <id> (--entity <Name> \| --kind <n> --category <n> [--remote])` | 在完整 `EntityID`（Mongo 文档 `_id`、日志里的 `entity=`）与原始唯一 ID / kind / category 之间双向换算；按名字换算取实体标记上的 `id=`、`category=` 与 `remote=managed` |
| `roost id reassign <CompanionDao\|Entity> [--kind <n>]` | 改 `db/companion_manifest.json` 里登记的实体身份（Kind、分类位、Remote 位），是改已登记身份的唯一入口。换 Kind 用 `--kind <n>`（伴生不写时取下一个空闲号），清单和标记上的 `id=` 一起改，常量由随后的 `roost generate` 重新生成；手写实体改分类或托管方式时先改标记，再不带 `--kind` 运行，Kind 不动。让出的旧号连同让出它的类型记进 `retired`，不再给任何类型。换号以写清单为准，标记所在的文件写不了时什么都不改，没写完时再跑同一条命令补完。用旧号建出的 EntityID 不再指向它，数据不迁移；`roost generate` 自己从不改已登记的号 |
| `roost id rename <旧名> <新名>` | 实体或伴生 DAO 在源码里改名之后，把清单里的登记挪到新名字下，Kind、分类位、Remote 位都不动。清单按名字登记，不执行它时改了名的伴生会被当成新类型另分一个号，旧数据读不到且没有报错 |
| `roost id release <kind>` | 放出清单里一个没有类型在用的号：换号让出的，或登记给已经删掉的实体 / 伴生的。还有类型声明着的号不放。号下有没有数据框架不知道，由执行的人确认 |
| `roost framework verify` | 校验框架发布清单 `ci/framework-release.yaml` 并产出 `framework-lock.json` |
| `roost framework verify-dao-sync --previous <old> --current <new>` | 调用 `protoc` 校验候选 `dao_sync.proto` 相对上一发布版的前向兼容性（拒绝删字段、改号、改类型或破坏 `reserved`） |
| `roost format check` | 检查工程内 Go 源码是否符合 `gofmt` 格式 |
| `roost help-make` | 打印生成工程 Makefile 提供的常用目标与脚手架快捷入口 |
| `roost version` / `roost env doctor` | 查看生成器版本，检查本机 `go`、`git`、`make`、`docker` 与 Go 环境配置 |

## 其他文档

| 文档 | 写什么 |
| --- | --- |
| [小白逐步操作手册](docs/BEGINNER_WORKBOOK.zh-CN.md) | 第一次使用，配合 `roost project next` 一步一步走 |
| [标记与字段 tag 手册](docs/TAGS.zh-CN.md) | 按声明位置查 tag：作用、默认值、组合限制、Remote Snapshot 与请求示例 |
| [命令与标记参考](docs/CODEGEN_REFERENCE.zh-CN.md) | 每个命令、生成器的标记 / tag / 参数、产物与拒绝规则 |
| [项目生成器](docs/PROJECT_GENERATOR.zh-CN.md) | 工程生成、`roost.yaml`、Mod 装配、ID、升级与部署生成物 |
| [Nest 业务执行模型](docs/NEST_RUNTIME.zh-CN.md) | 生成的 Sender 与 handler 在 Nest 里怎样执行 |
| [Player TCP 接入](docs/PLAYER_ACCESS_TCP.zh-CN.md) | 玩家 TCP listener、鉴权、主动推送与上线验收 |
| [CFGGEN_META](docs/CFGGEN_META.zh-CN.md) | cfggen schema 的字段级参考 |
| [数据流：六条路径](docs/DATA_FLOW.zh-CN.md) | 生成工程里一次请求的字节往哪走、每层守什么、失败在哪层处理 |
| [CI/CD 实施方案](docs/CI_CD_IMPLEMENTATION.zh-CN.md) | 框架发布列车与生成工程的质量门禁、兼容矩阵、交付方式 |
| [Codegen 实现与维护](../docs/internals/12-codegen.md) | 生成器实现、必须保持的不变量、源码与回归入口 |

## 读生成器源码

生成器只在生成期运行，业务代码不依赖它。升级 roost-core 后重新生成，产物就会对齐新接口。

建议按这个顺序读：

1. 先读生成物。`internal/dao/testdata/def/` 是最全的输入样例，`internal/dao/testdata/golden/` 是对应的完整产物。两边对照读，比读模板快。
2. 再读实现。每个生成器结构相同：`parse.go` 把标记和 AST 转成中间定义；`gen.go` 和 `template_*.go` 用 text/template 渲染，经 `format.Source` 格式化，再用 `WriteIfChanged` 写出；`main.go` 处理 flag 和文件编排。从 `internal/dao` 读起，其余生成器同构。
3. 最后读编排层，都在 `internal/roost/` 下：

| 文件 | 内容 |
| --- | --- |
| `generate.go` | 生成顺序，`--changed`、`--check`、`--force` |
| `manifest.go` | `roost.yaml` 校验 |
| `add.go` | 脚手架 |
| `id.go` | ID 空间扫描 |

各生成器共同的实现约定，包括语法级 AST 解析、内容哈希幂等、`--check` 隔离、`-force` 语义和 golden 测试，以及必须保持的不变量，见 [Codegen 实现与维护](../docs/internals/12-codegen.md)。

## 限制

- `roost generate` 要求项目根目录有 `roost.yaml`。它从当前目录往上找，找不到就报 `roost.yaml not found`。
- 玩家要经独立 Gate 接入时，不要在 `-services` 里写一个叫 gate 的服务。那只会生成一个空的业务服务。按“让玩家经独立 Gate 接入”一节用 `roost add gate`。
- `make dev-smoke` 依赖 game-demo 模板的 `cmd/loadtest`。别的工程会直接报错退出，需要用自己的客户端去连 `make dev-run` 起来的服务。
- Nest handler 进入前已经持有 Entity 锁。不要在业务层再加一次锁。
