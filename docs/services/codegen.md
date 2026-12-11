# Codegen 与工程工具

Codegen 根据业务代码中的声明标记生成 DAO、Entity、Nest、Protocol、ServiceRPC、配置表、WebRoute、错误码和工程装配代码。开发时只修改手写定义与业务实现，生成物（带 `_gen` 后缀及受控文件）每次重新生成会覆盖，不要手工编辑。

每个命令的完整参数与标记语法见[命令与标记参考](../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)，`roost.yaml` 字段说明见[项目生成器](../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)，安装与上手见 [codegen README](../../codegen/README.md)，内部实现见[实现篇](../internals/12-codegen.md)。

## 最短用法

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost project new planet -module github.com/your-account/planet
# 进入输出里 "project ready:" 后面的目录
roost project next        # 按当前进度提示下一步
roost generate            # 改完定义后重新生成
roost project doctor
```

## 1. CLI、模板与业务配方

`codegen/cmd/roost` 是统一 CLI（工具输出里偶尔出现的 `roost-codegen` 指代同一工具，生成器已收拢在 `roost-core` 仓库内）。生成器只产出适配与接线代码，运行时的锁、持久化和鉴权仍由框架承担。

### 1.1 三个起始模板（`-template`）

`roost project new` 提供三种工程起点：

| 模板 | 包含内容 | 适用场景 |
| --- | --- | --- |
| `game`（默认） | 首个业务服务、Nest 运行时与 Player / World 实体；框架服务仅在 `-framework` 指定或模块需要时加入 | 按需组装的标准游戏服务端 |
| `game-demo` | `game` 加上全部 9 个总线框架服务及可运行的 Player 写路径（Profile/Bag 组件、DAO、Nest 事务与 TCP 端点），源码直接嵌入自仓库 [demo](../../demo/README.md) | 完整链路参考与本机联调 |
| `lobby` | 不建 game 业务服务；托管 `account`、`lobby`、`relay`、`rank`，只有 Lobby 业务调用内部排行 RPC | 房主即 Host 的开房间联机游戏 |

### 1.2 三个业务配方（`-recipe`）

配方在 `game` 模板之上一次性安装成套业务模块并写入初始玩法规则（配方定义在 `modules/recipes/catalog.yaml`），安装后业务文件归工程所有，后续 `project sync` 不覆盖：

| 配方 | 预装模块 | 适用场景 |
| --- | --- | --- |
| `casual` | `enter`、`wallet`、`checkin`、`task`、`stamina`、`shop`、`bag`、`mailbox`、`login`、`portal`、`servertime` | 休闲养成类游戏 |
| `turn-pvp` | `enter`、`profile`、`room`、`turn`、`leaderboard`、`matchmaking`、`login`、`portal`、`servertime` | 回合制房间对战 |
| `cellworld` | `enter`、`login`、`portal`、`cellspace` | 固定两格大世界的最小入场、跨格与重连骨架 |

## 2. 版本策略与依赖更新

`roost.yaml` 仅保留 `versions.core` 一个版本策略字段，默认值为 `latest`。

- **双文件分工**：`roost.yaml` 记录更新策略（如 `latest` 或指定版本 `vX.Y.Z`），`go.mod` 记录本次解析出的确定版本。执行 `roost project new` / `sync` / `deps` / `upgrade` 时，`latest` 会转换为 `go get @upgrade`（只升不降，绝不因代理缓存把版本往回拉），并在临时目录完成 `go mod tidy` 后一次性写回 `go.mod` / `go.sum`。
- **CI 确定性**：生成的 `.github/workflows/ci.yml` 在常规 PR 中只使用已提交的 `go.mod` / `go.sum`，不动态解析 `latest`。
- **最低版本下限**：生成物要求的最低 `roost-core` 版本集中在 `codegen/internal/roost/manifest.go` 的 `minimumVersions.Core`。`roost.yaml` 指定低于下限的版本会在生成前被拒绝，`latest` 始终允许。

## 3. 生成器、业务模块与验收命令

工程内的代码按所有权分为三类：

| 类别 | 来源 | 归属与更新规则 |
| --- | --- | --- |
| 生成器输出 | `roost generate`、`roost add` | 带 `_gen` 文件每次覆盖；`roost add` 建的业务骨架只建一次，之后归工程 |
| 业务模块 | `roost module add`（源码见 [modules](../../modules/README.md)） | 安装时写入工程，之后归工程所有；生成器和 `project sync` / `upgrade` 不覆盖 |
| 业务代码 | 工程手写与安装后的模块代码 | 工程自行维护 |

模块状态以嵌套结构体追加在所挂实体的主 DAO 末尾，所需编号从 `roost.yaml` 的 `ids` 段分配，归属、已装文件及验收口径记录在 `roost.yaml` 的 `modules` 段。

### 3.1 `roost module verify` 与双模块联动

安装模块时，安装器会把当前清单里的验收口径记入 `roost.yaml` 的 `verify` 字段；若同时安装了存在联动关系的两个模块（清单的 `with` 声明），安装器会自动补写双模块联动文件，并将联动验收口径记入 `with_verify`。

运行 `roost module verify` 时：

1. **按已装版本口径核对**：优先使用 `roost.yaml` 中记录的 `verify` / `with_verify` 场景数，确保未升级旧模块的工程仍按其安装时的版本口径验收；若旧工程缺少记录且版本一致则使用当前清单口径，否则运行已装测试文件中的所有测试并跳过场景数比对。
2. **严格零跳过**：执行 `go test -race -count=1 -v`，要求实际通过的场景数与预期完全一致且零跳过，同时核对联动文件与登记未被遗漏。
3. **工程级复核**：串行执行 `go build`、`go vet`、`roost id check` 和 `roost generate --check`。

## 4. 生成器核心契约与近期能力

### 4.1 基础生成器契约

| 生成器 | 契约 |
| --- | --- |
| DAO | setter 将改动登记到当前事务；`RestorePersisted` 先比对 schema 版本，不匹配返回 `dataengine.ErrSchemaMismatch`；存储中存在未声明键时每个键告警一次、不读入并在下次整文档写入时丢弃。字节切片字段提供 `Get<Field>All()` 返回副本，读方法绝不交出内部可变切片 |
| Entity | 生成 `subjectPacker` / `PrepareViews` 所需能力、实体注册代码与 `lifecycle_gen.go` |
| Nest | `//roost:nest` 支持显式指定持久与回滚策略 |
| Protocol | `ProtocolRegistry` 区分 PB、Sync、Lockstep 三类载荷并按路由校验；Controller 骨架自动补齐缺失方法且不覆盖手写实现（见[处理玩家协议](../networking/player-access.md)） |
| ServiceRPC | 传输协议代码（接口包）与 Mod 装配代码（`wiring`）分离生成 |

### 4.2 DAO 声明伴生实体（`entity:"companion"`）

在主实体的 DAO 中，可通过 `entity:"companion"` 标记声明归属于该主实体的伴生实体，生成器会将其投影为标准实体定义（`game/entities/<pkg>/entity_declared.go`），复用后续的 entity、nest 与 registry 生成链路：

- **实体身份登记（`db/companion_manifest.json`）**：一个 EntityID 里随类型定的有 Kind、分类的低两位、Remote 位，三样都是存储身份，工程里全部实体的这三样都登记在这个文件里：`kinds` 是伴生的分配，`entities` 是手写实体，`retired` 是换号让出的旧号和让出它的类型。号的归属只看这个文件，一个号只有一个主。分类或托管方式（`remote=managed`）登记后改了，`roost generate` 与 `roost id check` 同样停下；生成的 registry 在启动注册完成后再用运行时建出的 EntityID 对照一遍。建实体时用 `roost add entity <Name> -category <c>` / `-remote managed` 定下这两样。声明移除后登记保留，这些号都不再给别的类型，防止新加类型误读旧数据。
- **登记后只核对、不改写**：新出现的伴生自动分到空闲 Kind，新出现的手写实体按标记上的 `id=` 登记。之后 `roost generate` 与 `roost id check` 拿标记对照登记：手写实体的 `id=` 变了、占了登记给别的类型或已让出的号，或伴生与别的声明撞号，生成都停下说明，清单和生成定义不改。号在源码里只写标记这一处，实体包里的常量 `EntityKind<类型>` 由生成器按它声明，手写代码不声明。清单不手改：改名用 `roost id rename`，放出没人用的号用 `roost id release`，这两件事生成器检测不了，只能由人明确执行。换号是显式操作：`roost id reassign <伴生 DAO 名或实体名> [--kind <n>]`，让出的旧号一律退役，用旧号建出的 EntityID 不再指向这个类型，旧号下的数据不迁移（见[标签手册第 4 节](../../codegen/docs/TAGS.zh-CN.md#4-entity装配与执行策略)与 [DAO 声明的伴生](../core/dao-entity-relations.md)）。
- **约束**：声明伴生实体需要工程启用 `dao`、`entity` 与 `nest` 特性；主实体必须是持久化、非共享且自身非伴生的实体；若主实体为 `managed`（Remote 托管），伴生实体也必须声明 `remote=managed` 以跟随同一所有权。

### 4.3 `roost generate --check`（含服务 YAML 校验）

`roost generate` 先在临时目录跑完全部阶段，全部成功后才一次性写回目标目录，重复执行无漂移。

CI 使用 `roost generate --check` 校验生成物是否已提交且最新。除了受控生成文件与 `db/companion_manifest.json` 外，`--check` **同时校验服务 YAML 配置文件**：因为 DAO 声明装配等步骤会在普通生成时为服务配置补齐缺失配置段，纳入比对可避免 `--check` 误报最新、普通 `roost generate` 却仍修改配置文件的情况。

### 4.4 客户端同步（`roost client sync`）

`roost client sync` 把服务端导出的协议与配置表产物安全同步到客户端仓库：

```sh
roost client sync --from <服务端工程> \
  [--lang csharp|ts] [--to <客户端协议目录>] \
  [--config-code-to <客户端配置代码目录> --config-data-to <客户端配置数据目录>] \
  [--dry-run]
```

- **协议同步（`--to`）**：按 `--lang`（`csharp` 或 `ts`；服务端仅声明一种语言时可省略）平铺拷贝协议文件，另存服务端 `manifest.json`，并对比输出消息号与错误码变化。
- **配置表同步（`--config-code-to` / `--config-data-to`）**：两个参数必须成对提供（生成的 C# 代码强校验对应数据版本），分别将 `csharp/` 拷入代码目录、`data/` 拷入数据目录，并在代码目录另存 `config-manifest.json`，输出表、字段、行数与数据版本变更。当前配置表导出仅支持 C#，传入 `--lang ts` 时会明确拒绝。
- **安全保护**：同步前先校验服务端导出目录哈希，拒绝不完整或被手改的导出目录；自动删除上次同步清单记录过、本次已移除的旧文件；目录内存在同名但非同步产生的文件时拒绝覆盖；上次同步后被客户端手改的文件会覆盖并打印提示。全部校验通过后才实际写入。

### 4.5 DAO 同步协议兼容性检查（`roost framework verify-dao-sync`）

在发版前核对新旧两个 `dao_sync.proto` 的线格式兼容性：

```sh
roost framework verify-dao-sync \
  --previous <上一已发布版本的 dao_sync.proto> \
  --current  <当前候选版本的 dao_sync.proto>
```

命令调用本机 `protoc`（可通过 `ROOST_PROTOC` 指定路径）解析独立 proto3 `roost.dao.sync` 描述符，要求保留根消息的 `entity_id = 1` 与 `sync_format = 2047`，并逐条拦截破坏兼容性的改动：删除已发布消息或字段、改名或复号、修改字段类型/形态、以及在已有最大字段号之前插入新字段（仅允许尾部追加字段或新增消息）。

### 4.6 WebRoute 可选项

`//roost:web` 必填 `method`、`path`、`body`，另支持四个可选项（全不写时生成代码与默认逐字一致）：

| 选项 | 作用 |
| --- | --- |
| `headers=Header-Name:Field,...` | 仅用于 `body=json`。JSON 解码后将请求头写入请求结构体的 `string` 字段（请求头优先，缺失为空串，多值取第一个），语法错误在生成期拒绝 |
| `compress=gzip` | 成功响应按 `Accept-Encoding` 协商 gzip，响应体 ≥ 1 KiB 时压缩；错误响应不压缩；统一带 `Vary: Accept-Encoding` |
| `errors=<本包 ErrorMapper>` | 使用自定义错误映射器，生成代码调用 `WriteResultWithMapper` |
| `status=<2xx>\|response` | 指定固定 2xx 状态码，或由响应的 `HTTPSuccessStatus()` 决定（非 2xx 时回退 200） |

raw 路由的 `webroute.RawRequest` 带 `Query` 字段。完整语法见命令与标记参考第 11 节。

### 4.7 拒绝的旧写法

生成器不迁移旧写法，遇到以下内容直接报错并说明修改方式：

- `//cube:` 标记（只认 `//roost:`）
- `roost.yaml` 中的 `versions.kit` / `skill` / `service` / `codegen`
- 旧 mod 名 `sync`、`room`，以及旧 feature 名 `replication-*`、`event`
- cfggen `meta`（全局单例统一用 `globals`）及 tablegen 非 v2 `_manifest.json`

旧格式停机块和 `deploy/k8s/` 顶层旧 base 按应用文件保留，`project sync` 不覆盖也不删除。

## 5. 发版前检查、robot 与 glsvet

框架自身发版前运行 `scripts/pretag.sh <版本 tag>`，在打 tag 之前依次检查：本地与远端尚无该 tag、major 版本与模块路径后缀一致、`go.mod` 无 `replace`、工作树干净、`codegen/ci/framework-release.yaml` 的 `release` 字段匹配目标 tag、`go generate ./...` 无漂移，以及完整的 build / vet / `go mod tidy` / test。

- **robot**：按真实协议执行会话、动作、场景与负载测试，分别统计错误数、拒绝数、重连次数与成功吞吐，用法见 [Robot](../genres/robot.md)。
- **glsvet**：静态检查器，拦截 Nest 业务池内的违规阻塞等待、错误上下文传递与部分违规时钟调用。

## 限制

- `glsvet` 仅做静态分析，无法替代运行期并发测试（如 `go test -race`）。
- `minimum` / `released` 两条版本兼容测试线及部分依赖解析脚本需联网访问模块代理，离线单测不能替代真实模块下载验证。
- `roost client sync` 当前仅支持同步 C# 配置表导出（`--config-code-to` / `--config-data-to`），TypeScript 配置表同步尚未支持，且同步过程不生成 Unity `.meta` 文件。
- CLI 生成的工程保证接线正确，不代表满足目标业务的吞吐与容量要求，上线前仍需按实际场景压测。
