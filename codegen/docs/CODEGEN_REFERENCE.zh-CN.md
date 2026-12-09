# roost-codegen 命令与标记参考

这份参考列出 `roost` 命令、每个生成器的标记、tag 和参数，以及它们会怎样拒绝错误输入。业务项目平时由 Makefile 和 CI 调用 `@latest` 的 `roost`。单独运行某个生成器，主要用于调试，或者用在只采用部分框架能力的仓库里。

先装好命令，看一眼能力目录：

```bash
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost help
```

同组还有几篇文档：

| 文档 | 内容 |
| --- | --- |
| [README](../README.md) | 入口和快速上手 |
| [标记与字段 tag 手册](TAGS.zh-CN.md) | 只查标记写法时先看它。DAO、Entity、Nest、PB 有同名 tag，按声明位置区分 |
| [项目生成器](PROJECT_GENERATOR.zh-CN.md) | 工程生成、`roost.yaml`、Mod 装配、升级和部署生成物 |
| [实现与维护](../../docs/internals/12-codegen.md) | 生成器的实现和必须保持的不变量 |

所有生成器都遵守同一套规则：

- 输入是唯一的事实来源。
- 生成文件带 `Code generated` 标识，不要手改。
- 内容没变时不改文件的 mtime。
- 标记、ID、签名或 tag 不合法时立即报错退出。

框架的更新策略默认是 `latest`。`go.mod` 和 `go.sum` 里始终记的是某次解析得到的具体版本，根 `go.mod` 不保留 `replace`。`latest` 只往上升：有比当前要求更新的版本就升到最新，没有就保持不动，不会因为代理还没收录新 tag 或本地用 `replace` 联调而把版本降下去。

## 0. 内置帮助

```bash
roost help                  # 能力目录
roost help <capability>     # 某个能力的配置和例子
roost help all              # 全部专题
roost help-make             # 打印生成工程 Makefile 的快捷目标与脚手架入口
roost <command> --help      # 某条命令的帮助
```

每个专题都会给出用途、命令、配置或标记，以及一段能直接复制的最小示例。可以查的 capability 有：

`environment`、`beginner`、`project`、`versions`、`framework-release`、`generate`、`add`、`module`、`access`、`transport`、`gate`、`lifecycle`、`endpoint`、`timer`、`heartbeat`、`behavior`、`timedomain`、`skill`、`mods`、`lobby`、`services`、`dao`、`entity`、`companion`、`remoteview`、`nest`、`protocol`、`client`、`cfggen`、`tablegen`、`attribute`、`webroute`、`errcode`、`saga`、`effect`、`replication`、`config`、`id`、`format`、`deploy`。

几个常用的例子：

```bash
roost help dao
roost help replication
roost help transport
roost env doctor
roost project deps --help
roost add saga --help
```

生成项目的 Makefile 里有 `project-upgrade`、`deps-update`、`roost-up`、`codegen-up` 几个更新入口。它们和版本策略的说明在[项目生成器](PROJECT_GENERATOR.zh-CN.md)的“安装和运行”一节。

### 校验框架发布清单与 DAO 同步兼容性

发布框架时用 `roost framework verify`。它校验 `ci/framework-release.yaml` 里的精确版本集合，并生成 `framework-lock.json`：

```bash
roost framework verify [--manifest path] [--expected-release version] [--lock path] [--github-output path]
```

`--manifest` 缺省是 `ci/framework-release.yaml`，`--lock` 缺省是 `framework-lock.json`。清单里出现 `latest`、replace 或框架内部的伪版本依赖时，命令会拒绝。发布顺序和 GitHub Environment 的配置见 [CI/CD 实现](CI_CD_IMPLEMENTATION.zh-CN.md)。

发版前检查客户端 DAO 同步 schema 是否破坏向后兼容，用 `roost framework verify-dao-sync`：

```bash
roost framework verify-dao-sync --previous <上一发布版 dao_sync.proto> --current <候选 dao_sync.proto>
```

命令调用 `protoc`（优先读环境变量 `ROOST_PROTOC`，否则从 `PATH` 查找）把两份独立的 `proto3`（`package roost.dao.sync`）编译为描述符后逐项比对：拒绝删消息、删字段、重排字段号、字段号被其他字段复用、改变字段形状（类型 / repeated / map）、在旧尾号之内插号，以及移除已声明的 `reserved` 名称或编号区间；只允许在已有消息末尾追加新编号字段或新增消息。业务项目需自行保管上一发布版的 `dao_sync.proto` 作为基线。

## 1. 项目生成器：roost project

### 1.1 创建项目

```bash
roost project new planet \
  -module example.com/planet \
  -out ./planet \
  -services game,lobby \
  -mods configdata,etcd,redis,mongo,nats,syncbus,remote_entity,dataengine,nest \
  -features protocol,config,entity,nest,dao,errcode
```

`-services` 只声明普通业务服务。独立的 Gate 用 `roost add gate` 加，见第 3 节的命令表。

Data Engine 是唯一的持久化引擎。只要 `-mods` 里有 `nest` 或 `saga`，生成器就会自动补上 `dataengine`、`mongo` 和 `nats`。bootstrap 里会写入 `WithEntityAccess`；开了 Remote 时再加上 `WithRemoteProjection`。`checkpoint` 和 `nestwal` 不是 Mod，不要写进 `-mods`。

生成的东西有：

- `roost.yaml`
- main、bootstrap 和 Service
- 服务配置、Makefile、CI、开发用 compose
- Shell、Docker、Kubernetes 生产部署模板

Secret 示例和业务文件归应用所有，之后的 sync 不会覆盖。带生成标识的装配文件由生成器管理。新项目附带哪些使用文档，见[项目生成器](PROJECT_GENERATOR.zh-CN.md)的“生成项目里的文档”一节。

第一次只想跑通生成流程，可以建一个轻一点的项目：

```bash
roost project new hello_roost -module example.com/hello_roost \
  -mods configdata \
  -features protocol,config,entity,nest,dao,errcode
```

#### 从配方创建项目

配方会自动采用 `game` 底座：

```bash
roost project new mygame -module example.com/mygame -recipe casual
roost project new arena  -module example.com/arena  -recipe turn-pvp
roost project new world  -module example.com/world  -recipe cellworld
```

| 配方 | 组合 |
| --- | --- |
| `casual` | 休闲养成：登录入口、首次发放、签到、任务、体力、商店、背包与邮件 |
| `turn-pvp` | 回合制房间：登录入口、进入、档案、成员席位、回合推进与排行榜查询 |
| `cellworld` | 固定两格大世界的最小玩家配方：Base、Cell、入场、跨格、重连（不含战斗、怪物、场景玩法） |

配方可以和 `-services` 一起用。它复用模块的安装和同步逻辑，自带完整的 Account session 鉴权，并在工程里放一份 `RECIPE.md`。规则、验证方式和边界见[业务模块](../../modules/README.md)的“从配方创建工程”一节。

### 1.2 同步、预览和诊断

```bash
roost project diff                 # 预览 sync 将改写的模板与配置 shutdown: 块（不含生成器输出）
roost project sync                 # 按 roost.yaml 更新生成文件
roost project doctor               # 含生成物新鲜度检查
roost project doctor -strict=false # 只检查结构、版本和配置
roost project doctor -json         # 给 CI 或平台读的 JSON
roost project doctor --workflow first-business # 检查首条业务链是否完整，并给出修复命令
roost project next                 # 按实际进度只显示当前该做的一件事
roost project next --workflow player-tcp
```

只更新依赖：

```bash
roost project deps
```

sync 和 deps 先在同级临时目录里完成全部改动，再逐个文件原子替换，出错会回滚。如果有人同时改了同一个文件，它们拒绝覆盖。依赖只解析 roost-core 这一个模块。细节见[项目生成器](PROJECT_GENERATOR.zh-CN.md)的“Doctor、Diff 和升级”一节。

#### 服务配置里的顶层段

服务配置在建工程时生成一次，之后归应用所有。`add mod`、`add saga`、`add access`、`add rpc` 给服务加了 Mod 时，会顺手往配置里追加缺少的顶层段。

doctor 的 `config-sections:<service>` 检查会读三份配置：dev、prod 示例、k8s Secret 示例。它只读不写，看这三份里是否缺了服务实际注册的 Mod 对应的段。带 DataEngine 的服务还要有 `etcd:`、`singleton:` 和 `singleton.enabled: true`。缺了会报 WARN，并给出能直接追加的文本。完整检查项见[项目生成器](PROJECT_GENERATOR.zh-CN.md)的“Doctor、Diff 和升级”一节。

### 1.3 升级项目模板

```bash
roost project upgrade --root . --dry-run -core latest   # 只预览受控文件差异
roost project upgrade --root . -core latest             # 更新 roost.yaml 版本策略、受控模板和框架依赖
roost project upgrade -core vX.Y.Z                      # 提高 Core 下限（不得低于生成器兼容下限）
```

升级可以重复执行，不会覆盖业务文件。没有生成标识的自定义 Makefile 会直接报冲突。

`roost.yaml` 里的 `versions.kit`、`versions.skill`、`versions.service`、`versions.codegen` 已经退役，加载时会点名报错，需要手工删掉。完整清单见[项目生成器](PROJECT_GENERATOR.zh-CN.md)的“roost.yaml”一节。

## 2. 统一生成流水线：roost generate

```bash
roost generate                  # 全量增量生成
roost generate --changed        # 只运行受 git 变更影响的生成器
roost generate --dry-run        # 打印计划，不写文件
roost generate --check          # 在临时副本生成并检查仓库是否最新
roost generate --force          # 强制重写生成物
```

生成器按这个顺序运行，保证后一个读到的是前一个的新产物：

DAO → Errcode → Protocol → Entity → Nest → Attribute → Config（template → data → go）→ WebRoute → ServiceRPC

`--check` 比较生成物和服务配置文件（`configs/service/*.yaml`）：服务配置归应用维护，但 DAO 声明装配会在生成时给它补缺失的段，漏了这些段也算没有收敛。

每一步只在 `roost.yaml` 启用了对应 feature 时才运行。声明了 `client_export` 的工程，最后再写前后端公共协议目录（[§2.1](#21-前后端公共协议目录client_export)）和配置表导出目录（[§2.2](#22-配置表导出给客户端client_exportconfig)）。

所有生成器和 `GOWORK=off go mod tidy` 都先在一个同级临时项目里跑完。tidy 会补齐新生成的 import 需要的依赖和 checksum。全部成功后，生成物和 `go.mod`、`go.sum` 作为一个可回滚的批次一起提交。中途任何一步失败，都不会留下生成了一半的工程。`roost generate` 不执行 `go get -u`，不会顺带升级框架。

### 2.1 前后端公共协议目录（client_export）

客户端和服务端分在两个仓库时，服务端在 `roost.yaml` 里声明一个导出目录，把协议和错误码导给客户端。这个功能默认关闭，没声明的工程生成结果一个字节都不变。

```yaml
client_export:
  dir: shared/protocol          # 可选，缺省 shared/protocol；相对工程根，产物提交进仓库
  languages: [csharp, ts]       # csharp、ts 可任选；不写时只导出 proto 副本与 manifest.json
  protoc: tools/protoc/bin/protoc   # 可选；相对路径按工程根，csharp 和 ts 共用
  csharp:
    namespace: Game.Protocol    # 可选
  ts:
    protoc_gen_es: web/node_modules/.bin/protoc-gen-es   # 可选；相对路径按工程根
```

`csharp:` 只能在 `languages` 列了 `csharp` 时写，`ts:` 同理。

#### 导出的文件

`roost generate` 在所有生成器之后整份写出导出目录。同样的输入，输出逐字节相同。

| 文件 | 来源 |
| --- | --- |
| `proto/protocol.proto` | `protocol/proto/protocol.proto` 的副本；配了 namespace 时多一行 `option csharp_namespace` |
| `proto/dao_sync.proto` | `db/dao_sync.proto` 的副本（同上，namespace 为 `<namespace>.DaoSync`）；没有同步字段时不写 |
| `csharp/Protocol.cs`、`csharp/DaoSync.cs` | protoc `--csharp_out`，输入是上面两份副本 |
| `csharp/DaoSyncApply.cs` | `db/dao_sync_apply.cs`（配了 namespace 时换掉命名空间行） |
| `csharp/MessageIds.cs` | 与 `codegen/cmd/protocol -csharp` 同一个生成函数 |
| `ts/protocol_pb.ts`、`ts/dao_sync_pb.ts` | protoc + protoc-gen-es（`--es_opt=target=ts,import_extension=js`），输入是上面两份副本；64 位整数是 `bigint`，以 int64 为键的 map 键是字符串 |
| `ts/message_ids.ts` | `MessageIds` 常量对象（`as const`）：`Request<名字>`、`Response<名字>`、`Push<名字>`，与 `MessageIds.cs` 同一份数据 |
| `ts/error_codes.ts` | `ErrorCodes` 常量对象（名字 PascalCase，说明写在 JSDoc；TS 里没有与类成员撞名的问题，不加后缀）与 `errorCodeName(code)`、`errorCodeMessage(code)` |
| `csharp/ErrorCodes.cs` | 工程里全部 `errcode.Define`：PascalCase 常量、`Name(code)`、`Message(code)`；常量撞上类里已有的名字（`ErrorCodes`、`Name`、`Message` 与 object 继承的 `Equals` / `GetHashCode` / `ToString` / `GetType` / `ReferenceEquals` / `MemberwiseClone`）时加后缀 `_`（`name` → `Name_`），`Name(code)` 仍答原名 |
| `manifest.json` | 见下表 |

目录里归生成器所有的只有上表这些文件名。这一次没产出的文件会被删掉，例如去掉 `csharp` 之后的 `.cs`。目录里别的文件不动。

导出目录不能放在服务端源码和生成物的目录下：`protocol/`、`db/`、`game/`、`internal/`、`service/`、`configs/`、`cmd/`、`deploy/`。路径里也不能有生成时会跳过的目录名，例如 `bin`、`dist`、`log`、`.roost-*`。

`manifest.json` 的字段：

| 字段 | 内容 |
| --- | --- |
| `kind` | `roost-client-export` |
| `schema` | `1` |
| `core` | go.mod 里 require 的 roost-core 版本 |
| `generator` | 与 `roost version` 相同 |
| `protoc`、`google_protobuf` | 声明了 csharp 时才有 |
| `protoc_gen_es`、`protobuf_es` | 声明了 ts 时才有 |
| `csharp_namespaces` | 实际使用的 C# 命名空间 |
| `sources.protocol_def` | `protocol/def` 下全部 `.go` 文件的 sha256，路径和内容一起算 |
| `sources.dao_sync` | 同步字段：`db/def` 生成的 `dao_sync.proto` 的 sha256 |
| `files` | 每个导出文件按 LF 换行算的 sha256 |
| `messages` | 名字、方向（request / response / push）、号、proto 消息名，按号排序 |
| `error_codes` | 码、名字、说明，按码排序 |

生成器版本写在清单里。换了生成器版本后，`--check` 会因为 `manifest.json` 变了而报过期，重新生成即可。

#### protoc 和 protoc-gen-es 的版本

导出里的 protobuf 消息代码（`Protocol.cs`、`DaoSync.cs`、`*_pb.ts`）由 protoc 产出。生成器会核对工具的版本，但不会自动下载。

| 语言 | 工具 | 要求的版本 | 查找顺序 |
| --- | --- | --- | --- |
| C#、TS | `protoc` | 31.1，与 C# SDK（`client/dotnet/Roost.Client.Codecs`）锁定的 Google.Protobuf 3.31.1 对应 | `client_export.protoc` → 环境变量 `ROOST_PROTOC` → PATH |
| TS | `protoc-gen-es` | 等于 TS SDK（`client/ts`）锁定的 `@bufbuild/protobuf`，现为 2.17.0 | `client_export.ts.protoc_gen_es` → 环境变量 `ROOST_PROTOC_GEN_ES` → PATH |

版本不对或找不到时，会在运行任何生成器之前报错，写明需要的版本和下载地址。

TS 用的是 protobuf-es v2。导出的 `*_pb.ts` 要求使用方工程装同一版本的运行库。protoc-gen-es 是 npm 包 `@bufbuild/protoc-gen-es`，需要 node 22 以上，所以声明了 `ts` 的服务端开发机要装 node。生成器不负责安装它。

`MessageIds.cs`、`ErrorCodes.cs`、`DaoSyncApply.cs`、`message_ids.ts`、`error_codes.ts` 由 Go 直接生成，不依赖 protoc。

#### C# 命名空间

| 内容 | 不配 `csharp.namespace` | 配了 `csharp.namespace` |
| --- | --- | --- |
| 协议 | `Roost.Protocol`（沿用 proto package） | `<namespace>` |
| DAO 同步 | `Roost.Dao.Sync`（沿用 proto package） | `<namespace>.DaoSync` |
| 消息号、错误码 | `Roost.Generated`（与 `-csharp` 相同） | `<namespace>` |

#### 检查导出是否最新

`roost generate --check` 会连导出目录一起检查，需要装 protoc。

`roost project doctor` 的 `client-export:fresh` 检查只在声明了 `client_export` 时出现，不跑 protoc。它核对这些内容，任何一项不符都是 FAIL，提示你重新生成并提交：

- 每个导出文件的哈希与 `manifest.json` 一致。
- `protocol/def` 的哈希一致。
- 同步字段的哈希一致。工程开了 dao 时，doctor 把 `db/def` 生成到临时目录取同步 schema，不读可能过期的 `db/dao_sync.proto`。
- 重新扫出来的错误码一致。
- `languages` 与 `roost.yaml` 一致。

#### 同步到客户端

```bash
roost client sync --from <服务端工程> [--lang csharp|ts] --to <客户端目录> [--dry-run]
```

一个客户端仓库只用一种语言。服务端只声明了一种语言时可以省略 `--lang`，两种都声明了就必须写。

同步时依次做这些事：

1. 核对服务端导出目录的哈希。有人手改过或只拷了一半，就拒绝同步。
2. 把 `csharp/` 或 `ts/` 下的文件平铺拷进客户端目录，另存一份服务端的 `manifest.json`。
3. 与上次同步留下的 `manifest.json` 对比，打印版本变化，以及新增、变化、删除的消息号（按方向加名字对比）和错误码（按名字对比）。

文件的处理规则：

| 情况 | 处理 |
| --- | --- |
| 上次同步写过、这次没有 | 删除 |
| 目录里有同名文件，但不是上次同步写的 | 拒绝覆盖 |
| 上次同步写过，之后被手改 | 照样覆盖，并提示 |

`--lang ts` 的报告还会打印需要安装的 `@bufbuild/protobuf` 精确版本。

#### 在客户端接入

- Unity 默认走托管路线（`GameClient` + `RoostClientDriver`），直接编译导出的 `csharp/`，见 [Unity 手册](../../client/unity/README.md)。
- 网页用 `@roost/client` 的 `gate` 和 `protobuf` 子路径，直接编译导出的 `ts/`，见 [client/ts](../../client/ts/README.md)。

### 2.2 配置表导出给客户端（client_export.config）

服务端工程是配置的唯一源头。同一份 `configs/schema` 和 `configs/table`，`roost generate` 既产出服务端的 JSON 和 Go 绑定，也产出客户端的 JSON 和 C# 读取代码。不写 `config` 就不导出配置，没声明的工程生成结果不变。这项导出需要 `config` feature，不需要 protoc。

```yaml
client_export:
  protocol: false               # 可选；只要配置、不要协议时写，不写照常导出协议
  config:
    dir: shared/config          # 可选，缺省 shared/config；相对工程根，产物提交进仓库
    tables: [item, monster]     # 可选；空表示全部带客户端字段的表
    csharp:
      namespace: Game.Config    # 可选，缺省 Roost.Config
```

#### 只导出配置，不导出协议

协议导出只看 `client_export.protocol` 这一个开关。不写或写 `true` 时，协议照常导出。所以 `client_export` 下只写了 `config` 时，协议也会用缺省值导出，已有工程加上 `config` 不会让协议导出停下。

只要配置的工程写 `protocol: false`。这时不导出协议、不找 protoc，doctor 也没有 `client-export:fresh` 检查。

读 `roost.yaml` 时，下面两种写法会报错：

- `protocol: false` 和 `dir`、`languages`、`protoc`、`csharp`、`ts` 中任何一个同时出现。
- 写了 `protocol: false`，却没有 `config`。

#### 写法校验

读 `roost.yaml` 时检查：

- `config.dir` 相对工程根，并且在工程内。
- `config.dir` 不在 `configs/`、`game/`、`protocol/`、`db/`、`internal/`、`service/`、`cmd/`、`deploy/` 下，也不用生成时跳过的目录名。
- `config.dir` 不能和协议导出目录相同，也不能互相包含，因为两边都写 `manifest.json`。
- `tables` 里不能有空名或重复的名字。
- `namespace` 是点分隔的 C# 标识符。

生成和 doctor 时再检查：

- `tables` 里的表存在，并且带客户端字段。`side=s` 的表、字段全是 `side:"s"` 的表都不行。
- 被导出的表 `ref` 到的表也在导出范围里。

#### 选哪些表

导出的是 tablegen 的客户端投影，再按 `tables` 过滤。`side=s` 的表和 `side:"s"` 的字段不在投影里（见 §9.2），所以只给服务端的字段和表不会出现在导出目录中。

#### 导出的文件

同样的输入，导出目录逐字节相同。

| 文件 | 内容 |
| --- | --- |
| `data/<表>.json` | 导出模型里的数据，只含客户端字段：普通表 `{"rows":[...]}`，object / kv 单个对象；键是 schema 里的 JSON 名 |
| `csharp/ConfigTables.cs` | 读取入口 `ConfigTables.Load(Func<string,string> readText)`、常量 `DataVersion` / `ShortDataVersion`、`DataFiles()`、`ConfigLoadException` |
| `csharp/ConfigJson.cs` | 运行部分：最小 JSON 解析器、按字段强类型读取、规则检查、数据哈希核对（全部 `internal`） |
| `csharp/ConfigTables.<类型>.cs` | 每张表一个文件。普通表：`[Serializable]` 行类型 `<类型>`（public 字段，名字与 JSON 键一致，C# 关键字写成 `@名字`）与表类型 `<类型>Table`（`Get(key)`、`TryGet`、`All`、`Count`，每个 index 一个 `By<index>(value)`，返回列表）；object / kv：单例类型 `<类型>`，kv 的 note 写成 XML 文档注释（别的表用 title） |
| `manifest.json` | `kind: roost-config-export`、`schema: 1`、`core`、`generator`、`data_version`（完整值）与 `data_version_short`（12 位）、`csharp_namespace`、`omitted`（排除的表数 / 字段数）、`tables`（名字、类型、种类、主键、文件、行数、`schema_hash`、`data_hash`、字段名与类型）、`files`（每个导出文件按 LF 的 sha256） |

`data/` 下的 `.json`、`csharp/` 下的 `.cs` 和 `manifest.json` 归生成器所有。这一次没产出的会被删掉，例如去掉了一张表。目录里别的文件不动。按表拆文件，单个文件不会随表的数量变大。

生成时 `roost generate` 会打印两行：

```text
client config export: N tables, omitted N tables / M fields
client config data version: <12 位> (<完整值>)
```

#### C# 类型对应

生成的是 netstandard2.1 纯 C#，在 Unity IL2CPP 下裁剪安全，不需要 `link.xml`。

| schema 里的类型 | C# 类型 |
| --- | --- |
| `string`、`bool` | `string`、`bool` |
| `int8`、`int16`、`int32`、`int64`、`int` | `sbyte`、`short`、`int`、`long`、`long` |
| `uint8`、`uint16`、`uint32`、`uint64`、`uint` | `byte`、`ushort`、`uint`、`ulong`、`ulong` |
| `float32`、`float64` | `float`、`double` |
| 指向上述标量的指针 | 可空类型，例如 `*string` 是可为 null 的 `string` |
| 切片 | 数组（`[]byte` 除外） |
| `map[string]T` | `Dictionary<string, T>`，可以嵌套 |
| 带 `parser` 的字段 | `string` |
| schema 包里声明、底层是内建标量的具名类型 | 按底层类型导出 |

几个细节：

- 指针字段：CSV 里的空单元格导出为零值，读成 `0` 或 `""`，而不是 null。CSV 没有这一列、或 kv 表没有这个 key 时才是 null。这与服务端一致，见 §9.2。
- 缺省值或 null 读成零值：字符串是 `""`，数组和字典为空，可空类型为 null。
- **带 `parser` 的字段，客户端拿到的是 CSV 原文字符串，由游戏自己解析。**
- 具名类型按底层类型导出。`type Rank int32` 的字段在 C# 里是 `int`，不生成 `enum`；`[]Rank` 是 `int[]`。`manifest.json` 和导出模型里的字段类型也写底层类型。规则见 [§9.2 具名类型](#92-按端分组竖排键值表index-与注释行)。

下面这些类型会在生成时报错。报错写明表、字段和原因，并提示改成 parser 或 `side:"s"`：

- 别的包里的具名类型，例如 `time.Duration`、`foo.Kind`。生成器只读 schema 包自己的声明，看不到它们的底层类型。
- 底层不是内建标量的具名类型，例如结构体。
- `[]byte`。encoding/json 会把它写成 base64。
- 键不是 string 的 map。

#### 读取配置

```csharp
var tables = ConfigTables.Load(name => ...);
```

`readText` 收到的是数据文件名，例如 `"monster.json"`。`DataFiles()` 列出全部文件名。用 Resources、Addressables 还是 StreamingAssets 读文件，由你决定。

`Load` 返回一个实例，由调用方持有。生成的代码没有可变的静态状态，两次 `Load` 得到两个互不相干的实例。

#### 加载时的核对

`Load` 先核对数据文件的哈希，再检查规则：

1. 每个数据文件的哈希必须与生成时内置的清单一致。CRLF 先统一成 LF 再算 sha256。不一致时抛出 `ConfigLoadException`，消息以 `table <表名>: hash:` 开头。
2. 按服务端声明的规则检查 `required`、`unique`、`min`、`enum`，语义与 `framework/configdata/rules` 相同。
3. 全部表读完后检查 `ref`。零值表示没有引用；字段是 `required` 时，零值也要查。

`unique` 和 `enum` 按值的规范字符串比较。数字的规范写法与服务端 `rules.Canonical` 逐条一致，规则写在 `rules.Canonical` 的注释里，两端共用样例表 `framework/configdata/rules/testdata/canonical_numbers.json`。例如 `1e21` 两端都写成 `1e+21`，`1234567.5` 写成 `1.2345675e+06`。

违反规则时，报错写明表、行、主键和字段，例如：

```text
table monster row 2 (key 11) field scene_id: ref: references missing scene key 9
```

类型不对、整数越界也会报出同样的位置。

`ConfigTables.DataVersion` 与 `manifest.json` 的 `data_version` 相同，客户端可以拿来显示或上报。

#### 检查与同步

`roost generate --check` 会连导出目录一起检查，不需要 protoc。

`roost project doctor` 的 `config-export:fresh` 检查只在声明了 `config` 时出现，不重新生成。它做这些事：

- 核对每个导出文件的哈希与 `manifest.json` 一致。
- 按 `configs/schema` 和 `configs/table` 现在的内容算出客户端投影，核对表的集合、每张表的 schema 哈希和数据哈希、数据版本、C# 命名空间都与清单一致。
- 打印数据版本。

只改了只给服务端的列，不算过期。C# 模板和生成器版本是否最新，由 `--check` 负责。

同步到客户端：

```bash
roost client sync --from <服务端工程> --config-code-to <代码目录> --config-data-to <数据目录> [--dry-run]
```

`--config-code-to` 和 `--config-data-to` 必须一起给，可以和 `--to` 同时用。同步时：

1. 核对服务端导出目录的哈希。
2. `csharp/` 平铺拷进代码目录，`data/` 平铺拷进数据目录。
3. 服务端清单另存为代码目录里的 `config-manifest.json`，作为同步记录，里面有数据版本。
4. 与上次的记录对比，打印 `config data version: <旧> -> <新>`、表的增删、字段的增删和改类型、行数变化。

文件的处理规则和协议同步相同：上次同步写过、这次没有的删掉；不是上次同步写的同名文件拒绝覆盖；上次写过、之后被手改的照样覆盖并提示。所有检查都通过后才开始写文件。

### 2.3 CI 里的检查

建议 CI 跑这几步：

```bash
roost generate --check
roost config check --service game --production \
  --file configs/service/config.game.prod.yaml
roost id check
roost format check
go test ./...
```

## 3. 业务骨架：roost add

`roost add <类型> <名字> [参数]` 往工程里加一块业务骨架。支持的类型：

`service|mod|access|transport|gate|lobby|relay|protocol|entity|component|handler|endpoint|skill|table|dao|webroute|errcode|saga|effect|rpc|timer|heartbeat|behavior|timedomain|attribute`

常用写法：

```bash
roost add service world -mods etcd,redis,mongo,nats,dataengine,nest
roost add mod saga -service game
roost add access player --service game
roost add transport tcp
roost add protocol use_item -group game --handler inventory
roost add entity player
roost add component inventory --entity player
roost add mod nest -service game
roost add handler use_item --entity player --component inventory
roost add endpoint use_item --handler inventory
roost add endpoint enter_game --handler player --lifecycle player
roost add skill fireball
roost add table monster
roost add dao player --entity player
roost add webroute gm_query
roost add errcode item_not_found
roost add saga cross_server_trade -service game -steps reserve,deduct,deliver
roost add saga gift -service game -steps debit,credit,audit -native debit,credit -entity player -component wallet
roost add effect player.level_up -consumer game
roost add rpc guild -service game
```

### 编号、Component 与 DAO 的自动接线

需要编号的类型默认从 `roost.yaml` 的 ID 空间分配。`-id` 显式指定编号，`-group` 选择协议分组。

Component 带 `--entity` 时，命令在所属 Entity 包里生成工厂和窄 Entity 接口，并自动加上 ComponentManager 与字段 tag。DAO 带 `--entity` 时，自动加 import、DaoManager 和 dao tag。工程只有一个 Entity 时可以不写 `--entity`，由命令推断。

Entity 的 wire 统一生成 Component 和 DAO 的 getter。业务只需要补领域字段、Component 方法和 Saga / Nest handler。

### 首层业务命令

下面这些命令不是 preset，可以各自独立组合。

| 命令 | 必需参数 | 生成 / 修改 | 下一步 |
| --- | --- | --- | --- |
| `add access player` | 多 Service 时 `--service` | roost.yaml、access Mod（`internal/access/player`，派发层用 core 的 `infra/network/playeraccess`）、bootstrap；给 Service 的两份配置（及 k8s Secret 示例）补上 nest 带入的 nest / dataengine / mongo / nats 段，打开单实例锁并补 etcd 段（与 add mod 同一规则，只加缺失的顶层段） | 添加协议；需要真实 TCP 时 add transport；启动前把这些段里的地址改成自己的环境 |
| `add transport tcp` | 已存在 access.player | TCP server / Session / 主动发布 / test、应用 `auth.go`、自动合并 disabled 配置、bootstrap | 实现鉴权、在配置里 enable、跑 player-tcp doctor |
| `add gate [<name>]` | 已有玩家 TCP、托管 account，且玩家服务 uses 它（`roost module add login` 一并做好） | roost.yaml 的 Gate 服务（缺省名 gate；mods 为 etcd、nats，uses account）与 `access.player.gate`，玩家服务补 etcd；Gate 服务的 bootstrap（不自动登记的 etcd 加 `accessplayertcp.NewGateMod()`）、配置（`player_access.gate` 的 namespace / addr / advertise_addr，singleton 打开）、部署模板；玩家服务的 `bootstrap.New()` 走 Game Ingress，配置关掉嵌入 TCP、加 `player_access.gate`，装了登录模块时写 `login.presence.addr` | 看 `roost project doctor` 的 gate:* 项；生产示例里填两端的 advertise_addr（`roost help gate`） |
| （生成）实体 lifecycle | 无 | `game/entities/<entity>/lifecycle_gen.go`，由 `roost generate` 生成；`roost add lifecycle` 已移除，执行会报错并提示改调 `<entity>.LifecycleFromRegistry(registry)` | 登录 / 创角边界从 Registry 构造（`<entity>.LifecycleFromRegistry`） |
| `add endpoint <name>` | `--handler <controller-domain>` | controller 与 endpoint | `roost generate` 生成 typed binding |
| `add endpoint <name> --lifecycle <entity>` | `--handler`、已有同名 protocol 与该实体 | 登录 endpoint（调 lifecycle 的 `GetOrCreate`，不走 Nest） | 客户端首条请求先发它 |
| `add skill <name>` | 无 | 中性 JSON；首次生成 CompileAll catalog 与 `catalog_test.go`（`go test ./game/modules/skills/` 编译全部定义，doctor 的 `skills:catalog` 运行它） | 配置 CompileEnvironment 与 Host；服务 Init 调 CompileAll |
| `add timer --entity <entity>` | 实体已有 DAO、工程有 nest；多 Nest 服务时 `--service` | roost.yaml `timers`、DAO 定义加两个字段、实体加组件字段；生成组件 / 节点类型 / Tick handler / bootstrap 驱动；业务回调文件 | 在 `<component>_handlers.go` 写类型与回调，在 handler 里 `NewTimer` |

### 把实体改成 Remote 托管

`add entity` 生成的骨架默认是本地实体。改成 Remote 托管要同时改三处，骨架注释里也写了：

1. 标记里写 `category=entity.EntityCategoryRemote`。
2. 标记加 `remote=managed`。
3. 嵌入字段改为 `*entity.RemoteEntityBase`。

写这个实体的 Nest 服务还要装 `remote_entity` Mod：

```bash
roost add mod remote_entity -service <service>
```

缺这个 Mod 时，`generate` 和 doctor 会拒绝，并给出上面这条命令。

### 生成 saga：roost add saga

`-steps` 按执行顺序书写。生成的 `Definition()` 原样保留这个顺序：Saga 按下标推进，按下标倒序补偿。步骤名重复时直接报错，只差大小写、蛇形化后相同的名字也算重复。

只有 `-mods`、`-features` 这类集合参数才会去重排序。`project new -services` 同样保留书写顺序，`-template` 把第一个写出的服务接到托管框架服务上。

#### 生成的文件

生成物都是业务文件，只建一次。再次 add 同名 saga 会报 already exists。任何校验失败都不写文件。

| 文件 | 内容 |
| --- | --- |
| `saga/<name>/definition.go` | `Type` / `Version`；步骤主题常量 `Topic<Step>` / `Topic<Step>Compensation`；`Definition()` / `Definitions()`；`Register(engine)`；`EmitStart`；`Start`；`Lookup(ctx, engine, businessKey)`。步骤消费者只有 `steps.go` 一种写法，这里不生成 `Subscribe<Step>` 辅助函数 |
| `saga/<name>/steps.go` | `StepsGroup = "<service>-<name>"`（durable 前缀，上线后不要改名）；`StepDeps`；`State` 与 `EncodeState` / `DecodeState`；每步正向与补偿的步骤体；`RegisterSteps(steps, deps)`；`StartSteps(ctx, registry, deps)`；注释写明单进程容量 |
| `game/handler/<name>_<step>.go`、`<name>_<step>_compensation.go` | 每个 `-native` 步骤两个 Nest handler，正向一个、补偿一个 |

`Lookup` 供发起方查结果，用的是它自己交给 `EmitStart` 的业务键。返回 `saga.ErrNotFound` 表示还没开始，或结束已超过 `saga.terminal_retention`（缺省 1h）。业务键要取能交还给客户端的值，例如请求号。

`RegisterSteps` 按 `-steps` 的顺序和主题常量登记步骤：`-native` 列出的步骤用 `Steps.Native`，其余用 `Steps.Mongo`。`WithAdmit` 留空，注释里写明多进程分片时要补。

#### 原生步骤的 handler

原生步骤 handler 的签名是：

```go
func handler<Name><Step>(target view.I<Component>Entity, step saga.NativeStep) error
```

- 组件挂在几种实体上时，`//roost:nest` 带 `target=<实体>`。
- 生成在实体包里的定时器等基础设施组件没有 Holder，参数类型是 `view.<Entity>Entity`。
- 标记是 `//roost:nest rollback=undo durability=pipelined`。
- 在事务里调用 `step.Complete`。业务拒绝也要提交。

生成的注册走 `saga.MustRegisterNativeStepHandler`。框架启动时会做两件事，不用写配置：

- 写了 `nest.pipelined.allowlist` 名单时，自动把原生步骤 handler 补进去。
- 只为这些 handler 打开 Nest 异步完成。它按 handler 生效，没有开关配置。

原生步骤保持 `durability=pipelined`，这是推荐写法。原因见 [SAGA](../../docs/core/saga-reference.md) 的“原生步骤的提交方式”一节。

#### -native 与 -routed 的规则

- `-native` 保序解析，必须是 `-steps` 的子集，不能重复。
- 锁目标 `-entity` / `-component` 与 `add handler` 相同。工程只有一个 Entity 时 `-entity` 可省。
- 跑步骤的服务要有 nest Mod。
- 原生步骤 handler 与已有 Nest handler 同名时拒绝。
- `-routed` 列出只投给实体属主 sid 的步骤，同样必须是 `-steps` 的子集，不能重复。有路由步骤时，生成的 `EmitStart` / `Start` 多一个 `route` 参数。

骨架默认拒绝，返回 `... is not implemented`。业务写完之前，这个 saga 不会报告成功。

#### 接进服务

命令不改写服务的 `Init` / `Shutdown`。next 提示给出要加的两行：

```go
// Init
steps, err := <name>.StartSteps(context.Background(), registry, <name>.StepDeps{})
// Shutdown
if err := steps.Drain(ctx); err != nil { steps.Stop() }
```

没有服务调用 `StartSteps` / `RegisterSteps`，或所在包没有 `Steps.Drain(ctx)` 时，doctor 的 `saga-steps:<name>` 项给 WARN。

#### 容量

生成的 `steps.go` 注释写明了单进程容量：

- 原生步骤的 Nest 事务一落盘，结果就回给协调器。原生步骤生成为 `durability=pipelined`：锁在 WAL fsync 之前释放，Nest 异步完成腾出 short 池 worker。部署时把 WAL 放在快盘上。
- 参与方的投影积压超过 `saga.admission.high_records` 时，新的 saga 被拒绝，返回 `saga.ErrBackpressure`。启动 effect 会重试。
- 在一台 macOS 机器上（三节点 JetStream R3，推荐配置），原生正向步骤 128 并发约 1050 笔/秒。Linux 和跨机器没有测过。

数据见 [Saga JetStream 协调器性能验收](../../docs/performance/demo-world-saga.md)。

量大时按 sid 分片成多进程：改变实体的步骤用 `-routed` 只投给属主 sid，并给原生步骤加 `kitsaga.WithAdmit` 准入。

### 生成 effect：roost add effect

```bash
roost add effect <topic> -consumer <service>
```

`<topic>` 用点分写法，例如 `player.level_up`。`saga.*` 是保留前缀。

命令生成两个文件：

| 文件 | 内容 |
| --- | --- |
| `game/modules/effects/<topic>.go`（点换成下划线） | 载荷 struct、`Topic<Topic>`、`Emit<Topic>(key, event)`。`Emit<Topic>` 只能在 Nest handler 里调用 |
| `internal/service/<service>/<topic>_consumer.go`（点换成下划线） | `start<Topic>EffectConsumer(ctx, registry)`，内部调 `kitdataengine.SubscribeEffects`，durable 是 `<service>-<topic>`（点换成 `-`）。载荷解不开时返回 `PoisonEffect`；骨架默认返回错误，让 effect 重投 |

两个可选参数决定投递方式：

| 参数 | 取值 | 缺省 | 说明 |
| --- | --- | --- | --- |
| `-delivery` | `reliable` / `best_effort` | `reliable` | 写进 effect 文件的 `Delivery<Topic>`，消费者引用同一个值。`reliable` 走事务 outbox，消费端有 Mongo 收件箱，每个 effect 至多生效一次；`best_effort` 不写 WAL、outbox 和收件箱，只发一次，可能丢。effect 文件已存在时不能再写 `-delivery` |
| `-order` | `entity` / `none` | `entity` | `entity`：同一个 key 的 effect 按到达顺序逐个处理，不同 key 并发；`none`：不排队，任意顺序 |

载荷里的玩家号在组件里用 `Owner().UniqueID()` 取。`Owner().ID()` 是编码后的 EntityID，带实体类型位，不是玩家号。骨架注释里也写了这一点。

消费服务要有 dataengine Mod。effect 文件已存在时，命令只给新的消费服务建消费者。

命令同样不改写服务的 `Init` / `Shutdown`，要自己加两行：

```go
// Init
subscription, err := start<Topic>EffectConsumer(context.Background(), registry)
// Shutdown
subscription.Drain()
```

没人调用消费者函数时，doctor 的 `effect-consumer:<service>/<func>` 项给 WARN。

### 接 account 的玩家鉴权

应用的 `auth.go` 骨架默认拒绝。注释里写了接 account 时的写法：

1. 经 `svcaccount.Accounts.ValidateSession` 校验票据。
2. 用返回的 `role.ServingServerID` 填 `svcaccount.ServerIDClaim`。它是承载服：角色自己的服，或它已并入的那个服。
3. 用 `role.ServerID` 填 `svcaccount.OriginServerIDClaim`。它是原服，供显示用。
4. 用到单个角色换服时，把 `role.BindEpoch` 填进 `svcaccount.BindEpochClaim`。换服在途时，把 `svcaccount.TransferClaimValue(*role.Transfer)` 填进 `svcaccount.TransferClaim`。

**按 `role.ServerID` 路由会出错**：合服后原服的每个角色都会被拒绝成 `player_elsewhere`。完整示例是 game-demo 的 `internal/access/player/tcp/auth.go`。

#### 已并入的服拒绝启动

`access.player` 指向、且 `uses: account` 的服务，生成的 bootstrap 会在 account 的 ClientMod 之后多装一个 `svcaccount.NewServingGuardMod()`。

进程启动时，它问 account 本服是否已并入另一服。已并入就拒绝启动。DataEngine Mod 排在它之后，所以这时 WAL 和 outbox 都还没打开。它计入生成的 `shutdown.total_timeout`，多一个 3s 保底。

#### 合服准备检查

工程带 `cmd/sidmerge`（game-demo）时，`roost project doctor` 多一项只读的 `merge-readiness`。它只给 OK 或 WARN，不会让 doctor 失败。

这一项运行 `go run ./cmd/sidmerge checklist`，概括出：

- 按 sid 分库的逻辑库。合服时要搬。
- 两侧部署必须放在同一位置的逻辑库。每个逻辑库都在内：按 sid 分库的库里，不按 sid 的 DAO 同样要同址。
- 按 sid 寻址的持久总线用法。
- 需要业务语义的合并项数。

WAL、outbox、saga 和冲突只能在停服窗口里用 `sidmerge migrate -dry-run` 检查。步骤见 [玩家迁移](../../docs/operations/player-migration.md) 的“合服：把服 A 并入服 B”一节。

### 认证器的两个可选接口

两个接口定义在生成的 `internal/access/player/tcp/server_gen.go` 里：

| 接口 | 方法 | 何时调用 | 用途与约束 |
| --- | --- | --- | --- |
| `RegistryBound` | `BindRegistry(registry)` | 传输 Mod 在 `Provide` 里、监听开始之前调。独立 Gate 部署下，Game Ingress 的 Mod 对 `options.Authenticator` 同样调 | 认证器在这里取 account 的客户端 |
| `SessionObserver` | `SessionActive(registry, principal)` | 它认证过的会话激活之后通知一次。嵌入 TCP：鉴权 ACK 写出、会话登记、自身视图登记之后，`principal` 是握手时那一个（带 claims）。独立 Gate：接在 Game Ingress 的 `OnActivated` 上，在 `OnActive`（`options` 原有的回调与自身视图）成功之后；`principal` 是 Game Ingress 绑定这条会话时用同一个认证器认证出来的那一个（带 claims，会话号是绑定的） | 在握手协程或 Ingress 控制协程里执行。只记事实，立即返回，不能否决会话。panic 会被拦住 |

没实现这两个接口的认证器，接线和没有这两个接口时一样。登录模块用 `SessionObserver` 在握手之后告诉客户端要不要先新建角色，见 [modules/login](../../modules/login/README.md)。

生成的工程里带测试 `TestSessionObserverHearsEveryActivatedSession`。它用真实 TCP 监听，并在进程内驱动 Ingress 的回调。

### 生成 endpoint：roost add endpoint

#### 协议与 handler 的对应

endpoint 默认把同名 protocol 接到同名 Nest handler。名字不同时，用 `--protocol` 和 `--nest-handler` 指定。

`add protocol --handler <域>` 之后跑过 `roost generate`，协议生成器会先写一个“未实现”占位：`Handle<Protocol>` 只返回 `fmt.Errorf("Handle<Protocol>: not implemented")`。add endpoint 认得出仍未改动的占位，并在同一次提交里替换它。

`game/controllers` 里的同名 Controller 方法只要不是未改动的占位，比如多了语句、换了返回值，命令就不覆盖它。这时报错会写明：把要留的代码挪走，删掉这个方法后重跑。

#### 参数映射

- 第一个 Nest 参数必须是 Entity 接口。
- 其余命名参数按 snake_case 对应 Request 字段。找不到字段时在 add 阶段报错，不会生成半成品。

第一个参数是 `game/view` 的组件窄接口 `view.I<X>Entity` 时，endpoint 找挂了组件 X 的实体，用 `context.PlayerID` 拼出它的实体 ID。

组件挂在多个实体上时，要指定是哪一个：

```bash
roost add endpoint <名> --target <实体>
```

它写进标记，成为 `//roost:endpoint nest=<Handler> target=<实体>`。实体可以写结构体名或实体包名，与 `//roost:nest target=` 同一认法。

- 没写 `target=` 时生成失败，并提示写上。
- 指定的实体没挂这个组件，报错。
- Nest handler 自己写了 `//roost:nest target=<实体>` 且对得上实体时，endpoint 同样采用。两处写成不同实体时报错。

#### 业务时间由服务器决定

参数名 `nowUnix` / `nowUnixMilli`（`int64`）不对应 Request 字段，也不在 `Sync_` 的参数里。

Nest 生成器的分发包装在 handler 执行时填入这条消息冻结的业务时间：`fctx.Now().Unix()` / `fctx.NowMilli()`，即真实时间加 `time.logic_offset`。排队、冷加载、重试的耽搁不算进去。handler 里再读 `fctx.Now()`，得到的是同一时刻。

请求里有同名字段也不读，endpoint 骨架也不取时间。报错文案写明了原因：服务器决定的值不放进请求，放进去等于让客户端延长限时效果、提前领冷却奖励。

其他由服务器决定的值，比如玩家自己的状态、配置，在 handler 里读，不做参数。单测里仍可以直接给 handler 传这个参数。

#### 返回值

handler 有返回值时，比如 `(player.BuyResult, error)`，骨架用 `result, err := sender.Sync_Xxx(...)` 接住全部返回值，并留一行 `_ = result`，提示你把结果填进响应。

#### 错误处理

骨架按 demo 的边界写法处理错误。接入层把 Controller 返回的 error 当坏帧，直接断开连接。所以：

- handler 的错误经 `errcode.ClientError` 变成 `&pb.XxxResponse{Code: code, Reason: reason}, nil`。
- 只有 `errcode.CodeInternal`（没有业务码的错误）记 `slog.Error`。
- 只有缺 context / request，或构造 Entity ID 失败时，才返回 error。

因此 Response 必须有 `Code int32` 和 `Reason string`。`roost add protocol` 默认会带上。缺少时 add 阶段报错。

### 登录 endpoint：--lifecycle

`--lifecycle <entity>` 生成登录边界。endpoint 经 `<entity>.LifecycleFromRegistry(controller.Registry())` 对 `context.PlayerID` 调 `GetOrCreate`，保证之后的玩法请求打到的 Entity 已经存在。

| 情况 | 结果 |
| --- | --- |
| 从未登录的玩家直接发玩法请求 | Nest 冷加载在 Data Engine 里找不到 Entity，回复稳定码 `errcode.CodeEntityNotFound = 2`（`entity_not_found`）。客户端据此先 EnterGame 再重试，服务端不按 ERROR 记录 |
| 删过档的玩家（DAO 只剩墓碑） | 这个 ID 不可再用。玩法请求和 EnterGame 都回复 `errcode.CodeEntityDeleted = 3`（`entity_deleted`），`GetOrCreate` 不重建 |

生成的 lifecycle 的 `Create` 不读存储，只给 id-gen 发的新 ID 用。

controller 需要 `Registry()` 方法。新生成的 controller 都带，包括 `add endpoint` 和协议生成器两处骨架。早先生成的 controller 归业务所有，命令不改写；缺这个方法时 add 报错，并说明要补的方法。

`roost project doctor --workflow first-business` 的 `workflow:login` 项检查：是否有 controller 导入实体包 `game/entities/<e>`（`lifecycle_gen.go` 在那里），并调用 `GetOrCreate`。

生成的项目里还有三份相关文档：

- `docs/FIRST_BUSINESS.zh-CN.md`：完整顺序与编辑点。
- `docs/PROTOCOL_TO_NEST.zh-CN.md`：边界契约。
- `docs/PLAYER_ACCESS_TCP.zh-CN.md`：可运行的 TCP 接入与帧协议。

### 玩家看自己的状态：access.player.self_sync

这项没有 add 命令。在 roost.yaml 的 `access.player` 下写 `self_sync: true`，再跑 `roost project sync` 和 `roost generate`。

#### 生成器改写的文件

生成器只改写它自己所有的文件：

| 文件 | 所有者 | 内容 |
| --- | --- | --- |
| `internal/bootstrap/generated.go` | 生成器 | `PlayerSelfSync` 变量、`kitnest.NewModWithEntitySync(EntityAccess, PlayerSelfSync.EntitySyncSetup())`、`accessplayertcp.NewMod().WithSelfSync(PlayerSelfSync)` |
| `internal/access/player/tcp/server_gen.go` | 生成器 | `Mod.WithSelfSync` / `IngressMod.WithSelfSync` |
| `protocol/def/self_sync.go` | 业务，只在缺失时创建 | 推送编号 `SelfSync()`，取所在协议组上限的 id |
| `game/entities/player/player_sync_packer_gen.go` | 生成器，没写 `subjectPacker=` 时才有 | 默认 packer `New<Name>SyncPacker` |

#### 前置条件

`project sync`、`generate` 和 doctor 的 `self-sync` 项都要求：

- access.player 有 tcp 传输。
- features 含 entity。
- `game/entities/player/entity.go` 存在。
- 推送编号文件存在。

#### Player 标记与默认 packer

Player 的 `//roost:entity` 标记不用改。开关打开时，entity 生成器（`-self-sync Player`）按 `sync=true`、`syncNamespace="player"` 生成，wire 的 `PackerFactory` 指向默认 packer。

默认 packer 的视图集只有 `policy.SelfProfile`，包含 Player 唯一 DAO 的全部 sync 字段。字段表在运行期从 DAO 取。未知视图返回 `entity.ErrSyncViewUnknown`。

代价是标了 sync 的字段默认全部对玩家本人可见。

#### 换成自己的 packer

要裁剪字段，或者要别的视图（AOI 他人视图、按字段权限），自己写 packer，并在标记里写 `subjectPacker=`。

- 写了 `subjectPacker=` 后，生成器不再生成默认 packer，并删掉以前生成的那份。
- 同名业务文件没有生成头，生成器不动它，也不覆盖。
- 去掉 `subjectPacker=` 后，默认 packer 回来。

#### 拒绝与告警

| 情况 | 结果 |
| --- | --- |
| 没有 DAO | 拒绝，给出改法 `roost add dao Player --entity Player` |
| 多个 DAO 且没写 `subjectPacker=` | 拒绝，给出改法 |
| 显式 `sync=false` | 拒绝，给出改法 |
| DAO 没有 sync 字段 | doctor 给 warn，`roost generate` 打印 `warning:`；工程照常编译，客户端收不到任何字段 |

字段只经生成的 setter 在 Nest handler 里改。提交时由 Nest 自动收集，不用手动标脏。

关闭开关后再跑 sync，生成文件恢复原样，默认 packer 被删除，工程不再引用 `wiring/selfsync`。

运行时契约与客户端解码见 [处理玩家协议](../../docs/networking/player-access.md) 的“玩家看自己的状态（self_sync）”一节。

### 按组推送的实体：access.player.sync_groups

房间、队伍这类实体的同步视图要推给组里的成员。在 `access.player.sync_groups` 列出实体包名，例如 `[party_room]`。这项需要先打开 self_sync。名单里不能重复，也不能写 player 实体本身，它已经由 self_sync 推给自己的玩家。

组视图与自身视图共用同一个 Manager、同一条连接和同一个推送编号。

- `roost project sync` 在 `game/entities/<名>/sync_group.go` 创建一次业务文件：`SyncGroup = selfsync.MustNewGroups(...)`。视图键缺省是实体包名，改成 packer 认识的那个。
- bootstrap 把它交给 `PlayerSelfSync` 的 `Config.Groups`。
- 实体标记要写 `sync=true`。generate 和 doctor 会检查实体存在、标记和声明文件。
- 成员关系由业务 handler 调 `SyncGroup.Join / Leave / Disband` 维护，事务内调用，提交后生效。生成器不提供成员规则。

运行时契约见 [Entity Sync](../../docs/core/entity-sync.md) 的“把组实体推给成员（Groups）”一节。

### PB 请求与响应直接接入 Nest

单玩家协议的 handler 可以直接收 PB 请求指针、返回 PB 响应指针。这样不用逐字段拆请求，也不用在 Controller 里再复制一遍响应。

PB 转交按类型识别。`roost add endpoint` 按本工程的 PB import 路径和当前协议类型来认，import 起什么别名都可以。

```go
// game/handler/add_gold.go（view、pb 分别导入本工程的 game/view 和协议包）
//roost:nest rollback=undo
func handlerAddGold(target view.IWalletEntity, request *pb.AddGoldRequest) (*pb.AddGoldResponse, error) {
    if err := target.Wallet().AddGold(request.Amount); err != nil {
        return nil, err
    }
    return &pb.AddGoldResponse{Gold: target.Wallet().Gold()}, nil
}
```

接入步骤：

1. 运行 `roost add protocol AddGold --group game --handler player` 建协议。在 Request 里声明 Amount；Response 保留 Code / Reason，再加上 Gold。
2. 运行 `roost add handler AddGold --entity Player --component Wallet` 建 handler，把它改成上面的签名。
3. 生成 endpoint：

```sh
roost add endpoint AddGold --handler player
roost generate
```

组件的 AddGold / Gold 是业务方法，由你实现，并且要列进 `game/view/component_wallet.go` 的 `view.Wallet` 接口。handler 通过窄接口 `view.IWalletEntity` 的访问器 `Wallet()` 调用它们。DAO setter、提交和 EntitySync 收集的方式都不变。

生成的 endpoint 依次做这几件事：用认证的 `context.PlayerID` 构造目标 ID，调用同步 Sender，映射错误，返回 handler 给出的 PB 响应。转换代码不用自己写。以后给 PB 加业务字段，这一层也不用改。

使用时注意：

- 只认本工程当前协议的 `*pb.<Protocol>Request` / `*pb.<Protocol>Response`。不按同名类型猜，也不按值复制。
- 直接返回响应时，它必须是唯一的非 error 结果。其他形式的结果仍由业务自己映射。
- 原来按请求字段名映射普通参数的写法照样能用。`nowUnix` / `nowUnixMilli` 仍由 Nest 注入，endpoint 不读客户端时间。
- 多实体目标、非认证玩家的目标和自定义授权，仍然手写边界。
- PB 数据全部是不可信输入。把整个请求传进来，请求里的 PlayerID 也不是认证身份，不能拿它绕过权限校验或替换锁目标。
- handler 返回 error 时走统一错误响应。即使同时返回了 PB 结果，也不会发送。
- handler 返回 `nil, nil` 时，会记录日志并回答内部错误，不关闭连接。这发生在 Nest 完成之后，**提交不会撤销**，调用方不能盲目重试。
- 请求只在这次处理期间读取，不存进 Entity，也不交给后台任务。响应是新建的，由回复链路持有，不暴露 DAO 内部可变的 map / slice。
- 希望领域层不依赖 PB，就继续用普通参数或领域 DTO 的写法。
- handler 没有业务返回值，或者只返回唯一的 PB 响应时，endpoint 分成手写入口和持续生成的转交文件，见下一节。
- handler 返回自定义领域结果时，生成器只创建一次业务骨架，映射由业务补上，不生成受管转交。
- 已有的手写 endpoint 不会被自动改写。只有协议生成器留下、没改过的占位方法可以由 `add endpoint` 接管。

跑相关测试：

```sh
go test ./codegen/internal/roost -run 'TestEndpoint|TestAddEndpoint|TestSelfSyncGeneratedProjectOverRealTCP' -count=1
```

其中的真实 TCP 端到端测试覆盖请求 / 响应、错误与空响应、认证目标、DAO 写入、Sync 增量和重连全量；测试里用内存模拟提交器，不连真实数据库。

### Controller 的手写入口与自动转交

标准 Nest endpoint 都放在 `game/controllers` 这一个包里，不加 manager 或 interface 层：

```text
game/controllers/
├── controller.go              # 生成器所有：Controller、FromRegistry、推送辅助，每次覆盖
├── player.go                  # 业务所有：handler=player 分组的接入校验、授权、调用转交（追加在末尾）
└── add_gold_endpoint_gen.go   # 生成器所有：Nest Sender、响应和错误映射
```

`roost add endpoint AddGold --handler player` 创建的手写入口：

```go
//roost:endpoint nest=AddGold
func (controller *Controller) HandleAddGold(ctx *playeraccess.Context, req *pb.AddGoldRequest) (*pb.AddGoldResponse, error) {
    // 可以在这里添加会话级校验和授权；业务拒绝返回带 Code/Reason 的响应。
    return controller.dispatchAddGold(ctx, req)
}
```

各部分的含义：

- 协议名从方法名 `HandleAddGold` 推导。
- `--handler` 决定方法追加到哪个 `<分组>.go`。
- `nest=AddGold` 是对应 Nest handler 的唯一声明。指定 `--nest-handler` 时写指定的名字。指定 `--target <实体>` 时再追加 `target=<实体>`。
- `roost generate`（包括 `--changed`）扫描这些标记，按当前 handler 的签名更新 `dispatchAddGold`。
- 手写入口可以改文件名，也可以合并进同包的其他文件。生成器不改它的方法体。

自动部分负责构造认证 PlayerID、转交参数、调用 Nest、映射错误码和检查空响应。手写层可以在它前后处理业务。提交之后的响应处理失败了，也不会回滚。

Entity 当前状态的校验仍然要在 Nest handler 的锁里做。不要在 Controller 里直接拿 Entity 的 local 锁，也不要绕过 Nest 改 DAO。

文件归属和改动规则：

- endpoint 生成器不覆盖、不删除 `controller.go`、手写入口所在的文件和 handler 文件 `add_gold.go`。`add endpoint` 只在 `controller.go` 不存在时写一份。
- 同名的 `*_endpoint_gen.go` 如果没有生成头，生成器会报冲突，不覆盖。
- 删掉 `//roost:endpoint` 标记后，生成器只删除自己的转交文件。手写入口要你自己改成新的实现。它如果还调用已删除的 dispatch，会编译失败，不会悄悄变成成功。
- 受管转交只支持 handler 没有业务结果，或者只返回唯一的 `*pb.<Protocol>Response`。改成领域结果后生成会报错拒绝，这时要手写转换并删掉标记。
- `--lifecycle` 登录入口是独立的业务骨架，不走 Nest 转交。
- 已有的业务 endpoint 不会自动拆分。要接入时，在同包的 `Handle<Protocol>` 方法上加标记，把转交代码换成 `dispatch<Protocol>` 调用，保留自己的授权逻辑，再运行 generate。

`TestEndpointRegenerationPreservesApplication` 测重生成、文件移动、冲突和退役。`TestSelfSyncGeneratedProjectOverRealTCP` 测手写拒绝实际生效、自动转交、PB 响应、Sync 和重连，并执行 `generate --check`。这两个测试使用内存模拟存储。

### 给实体加持久定时器：roost add timer

```sh
roost add timer --entity <Entity> [--component Timer] [--service <service>] [--id <component-id>]
```

也可以写成 `roost add timer <Entity>`。

这条命令给一个本地持久实体加**持久定时器**。到点要做的事有一个期限，比如 Buff 到期、建造完成、行军到达。期限存在实体自己的 DAO 里。到点时驱动投递一次 Tick，在实体的 Nest 锁和事务里触发。

运行期代码在 core：`framework/nest/entitytimer` 负责索引、投递和离线语义，`wiring/entitytimer` 负责 App 装配。

#### 生成和改动的文件

| 文件 | 归属 | 内容 |
| --- | --- | --- |
| `roost.yaml` `timers.<entity>` | 声明 | `component`（缺省 timer）、`id`（组件类型号，ids.component 段内分配）、`service`（运行该实体 Nest 的服务）、`dao`（节点所在 DAO） |
| `db/def/<entity>.go`（实体 DAO 定义） | 业务（add 时加字段） | `<Component>s map[int64]*<Entity><Component>Node`（`nosync,map=fast`）与 `<Component>Seed int64`（`nosync`），只落库不同步；同名同类型已存在时不改 |
| `game/entities/<entity>/entity.go` | 业务（add 时加字段） | 组件字段 `<component> *<Component>Component`（tag `comp:"CompType<Component>"`）；已有时不改 |
| `db/def/<entity>_<component>_node_gen.go` | 生成（sync 重写） | 节点类型（期限按毫秒） |
| `game/entities/<entity>/<component>_component_gen.go` | 生成（sync 重写） | `//roost:component`、`<Component>Component`（`New<Component>` / `New<Component>WithPriority` / `New<Component>At` / `Change<Component>` / `Remove<Component>` / `<Component>(id)` / `<Component>s()` / `Tick`）、`<Component>Of(target view.<Entity>Entity)`（handler 收实体总接口时用它取回组件）、DAO 适配、`<Component>Driver` 与 `<Component>TickHandler`。定时器组件是实体的基础设施，留在实体包。`I<Component>Entity` 是兼容别名（`= view.<Entity>Entity`），新代码不要用，以后会删除 |
| `game/handler/tick_<entity>_<component>_gen.go`（+`_test.go`） | 生成（sync 重写） | `//roost:nest rollback=undo`（缺省 async）的 `handlerTick<Entity><Component>(target view.<Entity>Entity) (int32, error)`，调用 `<entity>.<Component>Of(target).Tick()`。Tick 消息不带时间，按这条消息冻结的业务时间触发。测试确认驱动投递的名字就是 Nest 生成器得出的名字 |
| `internal/bootstrap/generated.go` | 生成（sync 重写） | 给该服务追加 `kitentitytimer.NewMod(EntityAccess, <entity>.<Component>Driver, ...)` |
| `game/entities/<entity>/<component>_handlers.go` | 业务（只在缺失时创建） | 定时器类型号常量与 `register<Component>Handlers`（`handlers.Register(type, callback)`），回调签名 `func(entitytimer.Fire) time.Duration`。回调只写一句：把到期节点交给业务组件的导出方法（`component.Owner().<组件>().OnDeadline(fire)`），规则写在组件包里。组件要建 / 删节点时，在实体包写宿主方法（只建 / 删节点），并列进 view 的 Holder，写法见 [compose](../../docs/agent-skills/roost-genre/references/compose.md) 附录 A2 |

#### 驱动怎么投递

驱动在进程内维护一个小堆，按“已加载实例的最早期限”排序。

- 实例加载时（组件 `OnInitFinish`），报告存量节点里的最早期限。
- 事务里增删改了节点，提交后（`nest.AfterCommit`）报告新的最早期限。回滚的事务不改索引。
- 同一实例的报告带单调序号，晚到的旧报告直接丢弃。
- 实例卸载、删档或撤销新建（`OnDestroy`）之后，永久离开索引。

只有最早期限到了，驱动才通过 `nest.Client.Dispatch` 给那一个实体投递 Tick。这走的是标准准入流程，不按在线人数轮询。投递前先核对实例：已经移除，或者已被同 ID 的新实例取代，就丢弃这次投递。驱动不会唤醒不在内存里的实体。

投递后如果没收到该实例的报告（handler 报错、回滚、提交被拒），按 `entitytimer.DefaultRedeliver`（10s）重投。准入失败时 1s 后重试。

时间取 `fctx.Now`，按毫秒：

- 在 Nest 消息里，它是这条消息冻结的业务时间。Tick 的触发时刻、handler 里增删改的起点都是它。
- 驱动自己的循环现读进程业务时钟。这个时钟包含 `time.logic_offset`，在 App 启动时设定。

指标前缀是 `entitytimer.*`，说明见 [可观测性](../../docs/operations/observability.md) 的“实体定时器”一节。

#### 离线期间的到期

框架不追帧。实体不在内存时到期的节点，在实体加载后只触发一次，不管错过了多少个周期。

回调收到的 `entitytimer.Fire` 带这些字段：

| 字段 | 含义 |
| --- | --- |
| `Deadline` | 原定期限 |
| `Now` | 实际触发时刻 |
| `LoadedAt` | 本实例的加载时刻 |
| `Overdue` | 原定期限不晚于加载时刻，即加载后的补触发 |
| `Interval` | 最近一次登记或续期用的间隔 |

错过的周期由业务在回调里补算，例如 `fire.Now.Sub(fire.Deadline) / fire.Interval`。

回调返回正值，表示下次间隔，从 `Now` 起算。返回 0 或负值，定时器结束。这和 `timer.Scheduler` 的约定一致。

#### 持久与恢复

节点只存在 DAO 里，走 DataEngine 的标准持久化路径，不另建存储。种子随 upsert 推进并持久化，重建时不复用 ID。Scheduler 保证每个分配过的 ID 至少经过一次 upsert。

#### 拒绝的情况

下面这些情况，命令在改任何文件之前就报错：

| 情况 | 原因或处理 |
| --- | --- |
| 实体没有 DAO | 先运行 `roost add dao <Entity> --entity <Entity>` |
| 实体有多个 DAO 但没有主 DAO（字段 `dao`） | 节点需要存进一个确定的 DAO |
| `remote=managed` | 所有权在进程间迁移，驱动索引只覆盖本进程加载的实例，迁移中的到期语义未定义 |
| `noPersist=true` | 不落库，就没有可以补触发的期限 |
| 实体已有定时器组件 | 一个组件承载全部定时器类型，在 `<component>_handlers.go` 里加类型 |
| 组件名已被别的组件占用 | 用 `--component` 换一个名字 |
| 服务没有 nest | 定时器通过 Nest 投递 |

#### 跑测试

生成器的测试在 `codegen/internal/roost/add_timer_test.go`。它测生成物的形状与归属、改名与显式 ID、拒绝的输入和清单校验。

其中 `TestEntityTimerGeneratedProjectEndToEnd` 按新手流程生成工程，接入 Nest 与 `wiring/entitytimer`，在 `-race` 下跑这些场景：在线到期、周期续期、离线错过多个周期后加载只触发一次、卸载后不投递、重载后 ID 不复用、多个定时器取最早期限、删档后不触发。

core 侧的测试在 `framework/nest/entitytimer`。

#### 不用生成器接入

game-demo 的 World 没有用这个生成器。demo 是手写的参考实现，不依赖生成器产物，它手写了同一套接入：

- `game/entities/world/timer_component.go`：组件与 Store 适配。
- `game/handler/tick_world_timers.go`：Tick handler。
- game 服务 `activity.go` 里的 `startWorldTimers`：绑定业务时钟与 Nest，启动驱动，停机时停止。

### 实体心跳、行为与时间域：roost add heartbeat / behavior / timedomain

三个命令都可以写成 `roost add <kind> <Entity>`，也可以用 `--entity <Entity>`：

```bash
roost add heartbeat  --entity <Entity> [--service <service>] [--id <component-id>]
roost add behavior   --entity <Entity> [--ai] [--state] [--service <service>] [--id <component-id>]
roost add timedomain --entity <Scene> [--id <component-id>]
```

| 命令 | 加上什么 |
| --- | --- |
| `heartbeat` | 实体的心跳宿主（`gameplay/heartbeat.Host`），在线时周期推进，比如回复、冷却、场景逻辑帧 |
| `behavior` | 行为组件 `actionflow.Behavior`，挂在心跳宿主上，实体还没有宿主时一并加上。`--ai` 同时构造 `ai.NewBeatController`（独立的 `"ai"` 心跳）并生成示例策略；`--state` 生成 `gameplay/state` 的 Catalog 声明 |
| `timedomain` | 场景实体的时间域 `gameplay/timedomain.Domain`，用于倍速、慢放、时停 |

#### 生成和改动的文件

下表里没写目录的业务文件都在 `game/entities/<entity>/` 下。

| 文件 | 归属 | 内容 |
| --- | --- | --- |
| `roost.yaml` `heartbeats.<entity>` / `time_domains.<entity>` | 声明 | `id`（组件类型号）、`service`、`behavior.{id, ai, state}`；`time_domains` 是 `id` 与 `dao` |
| `roost.yaml` `services.<service>.mods` | add 时加 `heartbeat` | catalog Mod `heartbeat`（`wiring/heartbeat`，依赖 nest）；也可以用 `roost add mod heartbeat -service <s>` 单独装 |
| `game/entities/<entity>/entity.go` | 业务（add 时加字段） | `heartbeat *HeartbeatComponent`、`behavior *BehaviorComponent`、`timeDomain *TimeDomainComponent` |
| `db/def/<entity>.go`（timedomain） | 业务（add 时加字段） | `TimeAnchorBusiness int64`、`TimeAnchorDomain int64`、`TimeRate float64`，`dao:"nopersist,sync"`；三个都已按同类型存在时不改，只有一部分时拒绝 |
| `game/modules/heartbeat/driver_gen.go` | 生成（sync 重写） | 工程唯一的 `Driver = heartbeat.NewDriver(...)`。一个 Nest 引擎一个驱动，每个进程只跑一个服务 |
| `game/entities/<entity>/heartbeat_component_gen.go` | 生成 | `HeartbeatComponent`：构造时 `Driver.NewHost`；`Host()`、`Register(name, period, fn, opts...)` / `Beat(name)`；`OnInitFinish` 调业务的 `onHeartbeatInit`，`OnDestroy` 让实例离开驱动 |
| `game/entities/<entity>/behavior_component_gen.go` | 生成 | `BehaviorComponent`：`OnInitFinish` 用实体的宿主和业务的 `timeDomain()` 构造 `Behavior`（以及 `--ai` 的 Controller，作为 Observer），再调业务的 `onBehaviorReady`；`OnDestroy` 先 `AI().Close`，再 `Behavior.OnDestroy`，在途的动作与任务以 `actionflow.ErrOwnerDestroyed` 结束，动作指标减回；`Behavior()` / `AI()` |
| `game/entities/<entity>/timedomain_component_gen.go` | 生成 | `TimeDomainComponent`：加载时 `timedomain.New(DAO 适配, timeDomainConfig())`；`Domain()` |
| `internal/bootstrap/generated.go` | 生成 | 给服务追加 `kitheartbeat.NewMod(EntityAccess, gameheartbeat.Driver)`，在 Nest 之后启动、之前停止 |
| `heartbeat_beats.go` | 业务（只在缺失时创建） | `onHeartbeatInit`：示例登记 `"example"`（1s，停止状态，不占调度）；共享模式的 Remote 实体跳过 |
| `behavior_actions.go` | 业务 | 动作种类 / 组、`behaviorRegistry`、`behaviorGroupForKind`、`behaviorConflict`、`timeDomain()`、`onBehaviorReady`、`onBehaviorError`、示例 `ExampleAction`（按 `ctx.Elapsed` 累计，满 `Duration` 成功，100ms 档） |
| `behavior_strategy.go`（`--ai`） | 业务 | 示例 `ExampleStrategy`：500ms 决策一次，主组空闲时发起示例动作 |
| `states.go`（`--state`） | 业务 | `stateCatalog`（`state.NewCatalog`）；Set / Gate 的接线由业务写，持久状态要把 StateDao 登记进 DaoManager |
| `game/handler/<entity>_behavior.go` | 业务 | `handlerStartExample<Entity>Action(target, millis)`；带 `--ai` 时再加 `handlerStartExample<Entity>Strategy(target)` |
| `timedomain_config.go` | 业务 | `timeDomainConfig()`：倍率范围，缺省 `[0, 4]` |

#### 装配

心跳 Mod 按需装配，不是缺省带上的。

实体侧本来就没有开销：没有登记、或者登记都停着的实例不占调度，示例登记也是停止状态，AI 没有策略就不跳。但驱动 goroutine 空转时也每 10ms 走一格，而且每多一个 Mod，`shutdown.total_timeout` 就多 3s 保底。所以和 `wiring/entitytimer` 一样，只在有心跳实体的服务上装。add 命令会自动把它加进 `mods`。

`heartbeat.*` 配置段按 `wiring/heartbeat` Mod 的配置声明写，生成器在 `kitconfig_gen.go` 里存了这份声明的快照。目前只有 `heartbeat.delivery` 一个键：

| 值 | 含义 |
| --- | --- |
| `batch`（缺省） | 走 Nest 批量心跳作业 |
| `dispatch` | 每拍一条单目标消息 |

doctor 和 `--check-config` 用的是同一份声明。服务的 Init / Shutdown 不用改。

#### 接技能与 Buff

生成器不生成战斗组件的骨架。战斗单位要让 Buff 到期、场景要推进技能 Runtime 时，用 `HeartbeatComponent.Host()` 接这两样，它们共用 `skill.TickClock`：

- `combatcomponent.CombatComponent.AttachBeat`：Buff 心跳。
- `combatcomponent.NewRuntimeBeat`：技能心跳。

详见 [时间与定时器](../../docs/core/time-and-timers.md) 的“技能与 Buff：推进与驱动”一节。

心跳只是驱动方式之一。推进规则在 `skill.Stepper` 和 `CombatComponent.DriveBuffs` 里。不在快池上的定步长循环（比如 Lockstep 房间）直接用它们，按帧调用 `StepToTick` / `StepBuffsToTick`。

#### 拒绝的情况

下面这些情况，命令在改任何文件之前就报错：

- 实体不存在，或者 `--entity` 和名字参数不一致。
- `heartbeat` 带了 `--ai` / `--state`。
- 实体已经有心跳宿主、行为组件或时间域。
- 组件名已被占用，或者示例 handler 重名。
- 服务不存在，或者服务没有 nest。
- `--id` 越界或已被占用。
- 对 timedomain：实体没有 DAO，或者 DAO 里这三个字段只有一部分、类型不同。

Remote 托管实体和 noPersist 实体都可以装。Remote 托管实体的心跳只在当前拥有方跳。实体处于 Remote 共享模式时不允许挂载心跳，见 [时间与定时器](../../docs/core/time-and-timers.md) 的“实体心跳”一节。

#### 跑测试

生成器的测试在 `codegen/internal/roost/add_heartbeat_test.go`。它测生成物的形状与归属、sync 重写与业务文件的保留 / 重建、先 heartbeat 后 behavior、显式 ID、timedomain 字段、拒绝时输入逐字节不变、清单校验，以及 `roost add mod heartbeat`。

生成工程的端到端测试是 `scripts/test-heartbeat-generated.sh`。它用 `roost project new --skip-deps` 加本地 replace 建工程，跑完三个 add 命令后执行 build、vet、`test -race`。其中 `TestGeneratedHeartbeatBehaviorEndToEnd` 覆盖：示例动作被主组心跳推进到结束、组空闲后心跳停止、示例策略经 AI 心跳反复发起动作、场景示例心跳执行、时间域改倍率后发布以及越界拒绝。

### 业务模块：roost module

`roost add` 生成的是空骨架。**业务模块**是另一回事：它是一个提前写好、验收过的业务单元，包括状态结构体、组件、Nest handler、协议、错误码和场景测试。源码在仓库的 [modules](../../modules/README.md) 目录，由 `roost module add` 写进工程。

写进工程之后，模块代码就归工程所有。`project sync` / `upgrade` 不会改写它。它不是生成器的输出，只是省得你从头写。

```bash
roost module list                 # 内置模块；在工程里执行时标出已安装的（*）
roost module plan checkin         # 只预览，不改动工程
roost module add checkin          # 安装（连同依赖 wallet）并运行生成器
roost module verify               # 模块自带场景 + build / vet / id check / generate --check
```

四个命令都支持 `--json`（给 agent 用）和 `--root <dir>`。`plan`、`add` 还有 `--service <service>`：工程里有多个运行 Nest 的业务服务时，用它指定装进哪一个。

| 命令 | 做什么 | 不做什么 |
| --- | --- | --- |
| `list` | 列出模块、依赖与它追加的状态字段 | 不需要在工程里执行 |
| `plan <name…>` | 算出安装顺序（依赖在前）、会先执行的 `roost add`、会新声明的托管框架服务（`framework_services`）、追加的 DAO 字段、分配的号、写入的文件 | 不改动工程 |
| `add <name…>` | 按同一份计划安装，运行全部生成器 | 已安装的模块不再处理；不覆盖业务文件 |
| `verify [name…]` | 按各模块安装时的版本口径运行自带场景：优先按安装时记在 `roost.yaml` 的 `verify` / `with_verify` 核对顶层场景通过数（子测试不另算）且任何一层零跳过；未记口径但与当前目录版本（digest）一致时用当前目录口径；来自更早未记口径版本的模块则跑完它装进工程的全部顶层测试并要求零跳过（不核对条数）。联动按同版本目录推导缺失即报错，跨版本缺失只提示不失败。用例名只取模块装进工程的测试文件与清单 `run` 的交集，拼成精确的 `-run '^(A|B|…)$'`，避免误计工程自己的同前缀测试。最后运行 `go build`、`go vet`、`roost id check`、`roost generate --check` | 场景使用内存模拟提交器，不连真实数据库或消息队列。场景之前先按 game 进程启动时的常规方式装载工程的 `configs/data`（安装器写的 `roost_config_data_test.go`，见下面第 3 步） |

需要回合与超时的工程可以用 `roost module add turn`，它会自动装 room。模块清单的 `timer_types` 按 Entity 分配持久定时器类型号，复用实体已有的定时器。安装失败时，类型号、回调登记和生成的接线一起回滚。`module plan --json` 的 `timer` 列出实际用的组件和分配结果，边界见 [turn](../../modules/turn/README.md)。

模块可以自带实体，在清单里写 `entities: [Room]`。模板提供 Entity / DAO，`{{ID:entity:Room}}` 分配实体号，安装器补上 lifecycle，并在同一个暂存区刷新 owner / handler 接线。失败时整体回退，它不算会保留下来的前置步骤。细节见 [modules/README](../../modules/README.md) 的“自带实体”一节。

#### 安装的步骤

1. 前置骨架：安装器按需先执行这些命令。
   - 实体没有主 DAO 时，执行 `roost add dao <Entity> --entity <Entity>`。
   - 模块有协议而工程没有玩家接入时，执行 `roost add access player --service <service>`。
   - 清单的 `access` 还可以要求 `roost add transport tcp`。heartbeat / directory / web 也可以由安装器代办。
   - 实体的 lifecycle 由 `roost generate` 生成，清单里没有 `lifecycle` 字段。

   这些前置命令各自留下完整的工程状态，后面的步骤失败时不回退。`plan` 会逐条列出它们。清单的 `next` 是安装后的提示，`plan` / `add` 逐条列为 `todo:`，安装器不执行。`access.player.self_sync` 要等模块文件全部就位后才开启，随模块安装一起回滚，这样中间状态还没有显式 packer 时，不会错误地校验附加 DAO。
   - 托管框架服务：模块的 `needs.uses` 和 `runtime.framework` 用到、而工程还没有的托管服务，会在模块事务里声明。`-template game` 缺省一个托管服务都不带。安装器写 `services.<name>.framework: <name>`，并把它加进业务服务的 `uses`。如果 `runtime.framework` 的托管服务是这次才声明的，清单 `needs.mods` 里可以代办的 Mod 直接写进它的 `mods`。业务服务的配置会补上 ClientMod 需要的段，比如 match、activity 要 etcd。新服务的配置、部署和协作者文件由第 6 步的 project sync 生成。这些改动随 `roost.yaml` 一起回滚。同名的服务已经是业务服务时，拒绝安装。`plan` / `add` 输出 `framework service <name>: will declare` / `declared`。
2. 状态：模块的状态字段追加到实体主 DAO 的**末尾**，类型是模块自带的嵌套结构体。追加在末尾，是因为同步用的 PB 字段号按定义顺序排。同名字段已经按同样的类型和标签存在时跳过。类型或标签不同、或者存储键已被占用时，拒绝安装。
3. 组件与文件：模板先渲染进工程，再追加状态、接组件。`daos` 追加独立的 DAO 聚合声明。`sync_packer` 接明确的同步工厂，已有业务工厂时拒绝覆盖。自带实体最后补 lifecycle。
   - 落点已有内容不同的文件时拒绝安装，报 `already exists and is not this module's file`，不覆盖。
   - 唯一的例外是清单 `replaces` 列出的生成桩，目前是托管服务里默认拒绝一切的 `services/<name>/collaborators.go`。它和生成器写出的内容逐字节相同时会被替换，`plan` 里会标明。改过一个字符就拒绝，报 `has been edited since it was generated`。
   - 模块场景的配置加载辅助：每个放了模块测试文件（包括联动的测试文件）的包里，安装器写一份 `roost_config_data_test.go`。已经有就不动。之后它归工程所有，不记在任何模块名下。它的 `init` 按 game 进程启动时的常规方式装载工程的 `configs/data`：生成的 `RegisterGeneratedConfigData` 把全部表登记进一个新建的 Registry（不碰缺省 Registry），从 `configs/data` 装载一次，发布成进程当前配置。这样工程挂在模块流程上的业务（比如 `EnterFirst` 监听里发道具表里的道具）在模块场景里也能读到工程的表。它和模块文件在同一个回滚边界里。
   - 联动文件：模块可以带与另一个模块的联动，放在 `modules/<name>/with/<另一个模块>/`。这次装的模块和已装的、或同一次装的模块凑成一对，而这一对有联动时，安装器在全部模块写完之后把联动文件写进工程。归属记在拥有它的模块的 `modules.<name>.with.<另一个模块>` 下。`plan` / `add` 输出 `glue <模块> with <另一个模块>`，`--json` 里是 `glue` 数组。落点已有内容不同的文件时拒绝，报 `already exists and is not this glue file`。两个模块都早已装好时不补。`verify` 把联动自带的场景单独列一项 `<模块>+<另一个模块>`。
4. 分配号：实体号、协议号、错误码、组件号都从 `roost.yaml` 的 `ids` 段分配。一次装多个模块时不会相撞。已装模块记录里的号，即使对应文件被删了，也不会再发出。
5. 记录：`roost.yaml` 的 `modules.<name>` 记下摘要、号、状态字段、文件、目标 service、requires，以及可选的 runtime 和 config。
   - 模块的配置：清单写 `config: {package, type, use}`。
     - `package` 是本模块 files/ 里放配置结构体的包：`game/components/<包>`、`game/modules/<包>`，入口在托管服务上时是 `services/<那个服务>/<包>`。
     - `type` 是带 `config` tag 的结构体，写法同 Mod 的配置声明。跨键规则写在它的 `ValidateConfig` 里。
     - `use` 是同包的 `func(<type>)`，进程启动时接收装载好的值。不写时只声明，模块在入口里自己调用 `app.LoadConfig`。

     清单加载时从模板读出结构体的 tag，不需要编译，所以写错的 `config:` 在 `module list / plan / add / verify` 时就会报出来。`plan` 列出声明的键（JSON 里是 `config_keys`）。

     安装时，标了 `example` 的键会写进模块所在进程的开发配置、生产示例和 k8s Secret 示例。入口在托管服务上时是那个服务，否则是业务服务。已经有同名顶层段的文件不动。这些改动随安装回滚。

     第 6 步的 bootstrap 把声明接进 App：
     - 托管服务上，随入口装 `kitmodulehost.Module{…, Config: kitmodulehost.ConfigOf[<包>.<type>](<use 或 nil>)}`。
     - 业务服务上，加一个只带配置的 `kitmodulehost.NewMod("<服务>", "", …)`。停机预算因此多算一份 Mod 保底，安装时刷新。

     `--print-config`、`--print-config-schema`、`--check-config`、`roost config check` 和 doctor 都能看到这些键。`roost config check` 对模块键和业务服务自己声明的键一样，交给编译出的进程判断，出错时退出码 3。进程启动时，这个 Mod 在 Init 阶段（本服务任何 Mod Start 之前）按声明装载一次，交给模块。没有装载过配置的进程（比如模块场景测试）读到的是声明的缺省值。写法和现有使用者见 [modules/README](../../modules/README.md) 的“模块的配置：config”一节。
6. 生成：运行全部生成器，在暂存区里生成，成功才提交。
   - 有 runtime 的模块会生成 `internal/service/<service>/modules_gen.go`，bootstrap 改用 `NewWithModules()`。业务的 Service.Init/Shutdown 不会被覆盖。
   - 清单写了 `runtime.framework: <框架服务种类>` 时，入口改在**托管那个框架服务的进程**里启动。登录入口 portal 写的是 `account`。这时不生成业务服务的 `modules_gen.go`，bootstrap 在那个托管服务的 Mod 列表末尾加 `kitmodulehost.NewMod("<服务>", <owner 能力名>, kitmodulehost.Module{Name, Start}…)`。`wiring/modulehost` 在全部 Mod 启动之后、`Service.Init` 之前按依赖顺序调用入口，停机时反序。清单的 `needs.mods` 这时是对那个托管服务的要求，比如 `roost add mod web -service account`。`plan` 的 `runtime:` 行写明入口在哪个进程。工程里没有、或者不止一个服务托管那个框架服务时，拒绝安装。
   - 模块按依赖顺序先启动。停机时业务先停，再反向停模块。启动失败同样会清理，停机失败时保留依赖。声明和边界见 [modules/README](../../modules/README.md) 的“服务级启动与停机”一节。

第 2～6 步任何一步失败，模块写过的业务文件和 `roost.yaml` 都恢复到第 2 步之前的样子。重复执行 `add` 不会产生变化。

#### 没有业务服务的工程

`roost project new <名> -template lobby` 建的工程托管 account、lobby、relay、独立 rank，没有运行 Nest 的业务服务。这种工程里只能装不需要业务服务的模块，也就是 `ModuleSpec.needsBusinessService` 为假的模块：

- 不带实体、状态、组件、协议、manager、saga、新服务和玩家接入。
- 没有 `game/`、`internal/service/`、`internal/access/` 下的文件。
- 如果有入口，必须写 `runtime.framework`。

目前符合条件的是 `account_auth`（account 的登录协作者）和 `portal`（HTTP 登录入口）。

这时计划里的 `service` 为空，`plan` 打印 `service: none`。`needs.uses` 不会声明新的托管服务，只要求工程已经托管它。`needs.mods` 照旧由前置命令加在托管服务上，比如 portal 的 `roost add mod web -service account`。记录里的 `service` 也为空，这样的记录不属于任何业务服务。工程以后有了业务服务、又装了依赖它的模块（login 依赖 account_auth），这条记录照样成立。

需要业务服务的模块在这种工程里会拒绝安装，错误信息写明原因。

#### 三方联动

联动清单可以写 `with.<对方>.requires: [<第三个模块>]`。三个模块都在场时才写入联动文件，在其中最后一个装上时写。记录仍然按对方的名字记。例如 portal 的 `with.enter` 还需要 login 的认证器。

#### 为什么状态是主 DAO 下的嵌套结构体

模块的状态放在主 DAO 下的嵌套结构体里，而不是独立 DAO。嵌套结构体的子字段变化已经按路径增量同步和落库，默认的自身视图打包照常工作，玩家仍然是一份文档。改用独立 DAO，同步上就要改生成器和客户端。

同步与否按顶层字段决定。所以一个模块如果既有客户端可见的状态，又有服务端账本，就写两个字段。

一个 DAO 最多 64 个顶层字段，因为脏位和同步掩码是 `uint64`。第 65 个字段在生成期就会被拒绝。每个模块只占一到两个。

#### 写模块和跑测试

怎么写一个模块、清单有哪些字段、模板占位怎么写，见 [modules/README](../../modules/README.md)。

跑相关测试：

```sh
go test ./codegen/internal/roost -run 'TestModule|TestAppendDaoFields|TestTenModuleStructs'
scripts/test-modules-generated.sh
```

## 4. DAO 生成器

DAO 生成器读 `db/def` 下的 DAO 定义，生成带 dirty、回滚、持久化和同步语义的存储类型。`roost generate` 的 dao 步骤做的就是这件事。新建一个 DAO 的初始骨架用 `roost add dao <name> --entity <entity>`。

单独运行：

```bash
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/dao@latest \
  -def ./db/def -out ./db -pkg db
```

输出目录里已有至少一个非生成的 `.go` 文件时，生成器能从中推断包名，否则要用 `-pkg` 指定。生成内容没变时不写文件，输出 `unchanged: ...`，文件的 mtime 不动。

定义示例：

```go
package dbdef

//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name      string `store:"name"`                              // 无 tag：persist + sync 全开
    Level     int32 `store:"level"`
    LastLogin int64             `dao:"nosync" store:"last_login"`        // 只持久化，不同步给客户端
    Session   string            `dao:"nopersist,sync" store:"session"` // 只同步，不落库
    Runtime   int64             `dao:"-"`              // 完全排除
    Items     map[int64]int32   `dao:"persist,sync,map=fast" store:"items"`
    Tags      map[string]string `dao:"nosync,map=sharded" store:"tags"`
    Equips    map[int64]*EquipInfo `store:"equips"`                // 嵌套 struct 自动递归生成
}

type EquipInfo struct {
    Level int32 `store:"level"`
    Star  int32 `store:"star"`
}
```

### struct 级标记

    //roost:dao coll=<collection> db=<logical database> [dbscope=global|sid]
    //roost:dao nocoll                       # 无集合 DAO，见 §4.1
    //roost:redisdao key=<字段路径> prefix=<键前缀> [mode=ref-hmap|raw] [key_type=...] [version=...] [ttl=<Go duration>] [name=...]

- `coll=` 和 `db=` 必填。
- `dbscope` 默认 `global`。写 `sid` 表示按服分库（`dataengine.DatabaseServer`）。
- 标记必须紧邻 struct（相邻 1–2 行），或者写在该 struct 的 doc 注释组里。标记和 struct 之间可以有普通文档注释。
- `//roost:redisdao` 生成类型化的 Get/Set/Delete 包装。`key=` 和 `prefix=` 必填，`mode` 默认 `ref-hmap`。`key_type` 不写时，按字段路径从 struct 定义推断。

### 逻辑库名与物理库名

`db=` 写的是**逻辑库名**。它以小写字母开头，只含小写字母、数字和下划线，解析时校验。`roost add dao`（包括带 `--entity` 时）生成的骨架写 `db=main`。

生成器扫描全部持久 DAO 的 `db=`，在 DAO 包里生成 `gen_databases.go`：

- 每个逻辑库一个常量，例如 `main` 对应 `DatabaseMain`。常量名撞车时生成失败。
- `init` 里调用 `dataengine.DeclareDatabases` 登记这些库，同时登记是否有 DAO 按 sid 分库。
- 各 DAO 的 `<Type>DBName` 引用这个常量。

没有持久 DAO 时不生成这个文件，旧文件按孤儿删除。

物理 Mongo 库名是部署配置，有两种写法：

- 服务配置 `dataengine.databases`，逻辑名映射到物理名。
- 启动装配时传 `kitdataengine.WithDatabaseResolver`。

DataEngine Mod 启动时把映射合成一张冻结的表。投影、冷加载、墓碑、Remote 存储和工具都经这张表换算。规则与校验见 [DataEngine 指南](../../docs/core/dataengine.md)“投影与幂等”一节下的“逻辑库名与物理库名”。

生成的配置写 `databases: {main: game}`。`dataengine.database` 是 Data Engine 自己的集合（receipts / transactions / outbox）所在的库，也写 `game`。这些库名都不带前缀。

工程名只写在 `mongo.database_prefix` 里。Mongo Mod 交出的客户端打开库时统一加 `<前缀>_`。所以工程 planet 的 DAO 文档在 `planet_game`，按 sid 分库时在 `planet_game_<sid>`。前缀写空串时库名就是 `game`。生成的前缀按下面的规则从工程名得出：

- 工程名与 Mongo 系统库同名时加后缀 `-data`。连字符不会出现在合法工程名里，所以不会和 `local_data` 这类工程名重合。
- 超过 40 字节时，取前 15 字节、一个 `-`，再接完整工程名 SHA-256 的前 24 个十六进制字符。

业务代码要直接读写 DAO 文档时，用 `kitdataengine.DAOCollection(mongo, databases, db.NewPlayerDao(), sid)` 拿集合。不要把 `db.<Type>DBName` 当库名用，它是逻辑名。

改映射要先停写、排空 WAL、迁移数据，步骤见 [静态 Player 迁移](../../docs/operations/player-migration.md)的“改 DAO 库名映射”一节。

### WAL 目录

生成的开发配置不写 `dataengine.wal.dir`。不写时运行期取 `data/wal/<服务>/<sid>`，服务就是 `server_type`，路径相对进程工作目录。这样同一份配置用 `--sid` 起的几个进程，以及 `deploy/dev/run.sh` 用同一个 SID 起的不同服务，各用各的目录。

生产示例和 k8s Secret 示例写 `dir: /var/lib/roost/wal`，这是每个实例独占的持久卷。

显式写的目录只能给一个进程用。WAL 对目录加独占锁，第二个进程启动时报 `nestwal: directory is already locked`。

### 文档 `_id` 与 EntityID

文档 `_id` 是完整的 EntityID，不是玩家 ID。位布局是 `[remote(1)][unique(52)][kind(8)][category 低 2 位]`。例如 kind 1、category Other(5) 的玩家 9001 存成 `9001<<10 | 1<<2 | 5&3 = 9217029`。Kind、分类的低两位和 Remote 位都是 `_id` 的一部分，登记后不能改，规则见[标签手册第 4 节](TAGS.zh-CN.md#4-entity装配与执行策略)。

用 `roost id entity` 换算：

    roost id entity 9217029                          # → unique_id: 9001、kind: 1 (Player)、category_bits: 1、remote
    roost id entity --unique 9001 --entity Player    # → entity_id: 9217029（kind 取 Kind 常量的值，category / remote 取自 //roost:entity）
    roost id entity --unique 9001 --kind 1 --category 5 [--remote]

按名字换算用的 kind 与运行时注册的一致：标记写了 `entityKind=<常量>` 时取常量的值，标记上的 `id=` 与它不同时以常量为准。常量在各构建目标上取值不同，或有目标读不出时，命令报错并列出各目标的值，这时用 `--kind` 指明要算哪一个。

### 字段级 `dao:"..."` tag

| 写法 | 持久化 | 客户端同步 | 说明 |
| --- | --- | --- | --- |
| 无 tag / 空 tag | 是 | 是 | 两项分别默认开启 |
| `persist` / `sync` / `persist,sync` | 是 | 是 | 正向标记不关闭另一项 |
| `nosync` | 是 | 否 | 只持久；内部账本与私有字段须显式声明 |
| `nopersist` / `nopersist,sync` | 否 | 是 | 临时但需同步 |
| `nopersist,nosync` | 否 | 否 | 只参与事务：生成同形 mutator（undo 登记逆操作、state 快照覆盖），不落库、不进 WAL、不同步；组件里事务会改又不该存的状态（派生层、调度索引）放这里 |
| `-` | 否 | 否 | 完全排除 |
| `map=small\|fast\|sharded` | 默认是 | 默认是 | 辅助选项不改变默认能力；`small`（默认，`fmap.SmallSafeMap`）、`fast`（`fmap.FastMap`）、`sharded`（`fmap.ShardedSafeMap`）；`fast` / `sharded` 只支持 string 或整数 key |

只有负向标记会关闭能力：`nosync` 关闭客户端同步，`nopersist` 关闭持久化。`map=...` 可以单独写。

这些开关只看 DAO 的顶层字段。嵌套类型的字段随所在的顶层字段整体落库和同步。在嵌套字段上写 `persist` / `nopersist` / `sync` / `nosync` 会在生成期报错。某一部分不想同步，就把它拆进另一个顶层字段。嵌套字段上的 `map=...` 和 `dao:"-"` 照常可用。

升级旧的生成工程时，按 [tag 手册](TAGS.zh-CN.md)的“DAO 字段 tag”一节复核私有字段和临时字段。

支持的字段类型：基础类型、slice、map、嵌套 struct（值或指针）。固定长度数组、`chan`、`*map[...]...`、指向非本地命名类型的指针在生成期被拒绝，报错会提示用 `dao:"-"` 排除。

map 容器来自 `github.com/tjbdwanghaibo/roost-core/infra/base/safemap`，生成代码里的别名是 `fmap`。

### 稳定字段键 `store:"..."`

DAO 和它的生成嵌套类型里，每个生成字段都必须声明 `store:"x"`。nocoll DAO 和 nopersist 字段也一样，只有 `dao:"-"` 排除的字段例外。

`x` 同时用作持久键、Sync WireName 和回滚快照键。推荐用数字短键，也可以用字母开头的标识符。下面这些会被拒绝：

- 前导零的数字。
- 含 `.` 或 `$`。
- 以保留的 `_` 开头。
- 同一类型里重复的键。
- 缺失或为空的 tag。
- 业务定义里写 `bson` tag。

选项只支持 `omitempty`。生成器不会自动编号，也不会退回 snake_case。DAO 字段不能叫 `SchemaVersion` 或 `PersistDoc`。

每个 Mongo DAO 的 `gen_<x>_dao.go` 里有三个类型：

| 类型 | 用途 |
| --- | --- |
| `<dao>PersistDoc` | 库里的文档形状。`ID` 标 `bson:"_id"`，`SchemaVersion` 标 `bson:"_schema"`，每个持久字段一行显式 `bson` 标签。整文档写入（`marshalCommitState` / `MarshalPersist`）和水合（`Unmarshal` / `RestorePersisted`）都经过它。增量补丁、`PersistFieldNames`、`SyncFields`、`MarshalSync` / `ApplySync` 用的键和它的标签取自同一个值 |
| `<dao>StoredKeys` | `dataengine.NewStoredKeySet[<dao>PersistDoc]`，加载期检查未知键用 |
| `<dao>RollbackDoc` | 内存回滚快照，不落库。持久文档作为 `_persisted` 子文档，再加上非持久字段 |

想知道一个字段存成什么键，看 `<dao>PersistDoc` 就行。嵌套类型的 wire 文档 `<type>BSONDoc` 同样带显式标签。

### 改字段名、删字段与旧键

改 Go 字段名又想保住数据，就保留原来的 `store` 键，例如 ``Coins int64 `store:"gold"` ``。键没变，就不需要迁移，也不会告警。

改了键的情况包括：改名时没留原 `store` 键、删字段、`persist` 改成 `nopersist`、改类型。这时会发生三件事：

1. `roost generate` 先检查 `store tag changed "旧值" -> "新值"`，覆盖交换键、omitempty、嵌套字段和非持久字段。然后检查新增、删除和类型变化。它以工作树里上一次的生成物为基线，打印 `WARN: <Dao>: stored key "gold" (Gold int64) is no longer generated ...`、`new stored key ...` 或 `stored key "level" changes type int32 -> string ...`，并提示是否要提高 `schema=`。告警不阻断生成，再生成一次就不再出现。
2. 运行时，生成的 `RestorePersisted` 遇到库里有、结构体里没有的键，会打印 `dataengine: stored document has a key the DAO does not declare`，带 `dao`、`key`、`first_id` 字段。每个进程、每个 DAO、每个键只打一次。同时计数 `dataengine.dao.unknown_stored_key.total{dao}`。文档照常加载，但这个键的值不会读入。
3. 这些旧键不再加载，下一次整文档写回时被删掉。单字段补丁不碰它们，但它们也不再被读取。

**警告**：改名或删字段之前，要么保留原 `store` 键，要么先离线迁移再提高 `schema=`。否则旧数据不再加载，一写回就丢失。迁移步骤见 [schema 变更](../../docs/operations/schema-migration.md)。

### 读写 DAO 字段

生成的存储字段全部是私有的。业务只能经生成的方法读写，所以绕不过 dirty、回滚和同步语义：

```go
dao := db.NewPlayerDao()
dao.SetName("alice")
name := dao.GetName()
dao.SetItems(10001, 3)
count, ok := dao.GetItems(10001)
dao.RangeItems(func(itemID int64, count int32) bool { return true })
dao.DelItems(10001)
```

| 字段形状 | 生成的方法 |
| --- | --- |
| 标量、嵌套对象 | `Get<Field>()` |
| slice | `Get<Field>(idx)` / `Add<Field>` / `Set<Field>All` / `Range<Field>` / `<Field>Len` |
| map | `Get<Field>(key)` / `Set<Field>(key, val)` / `Del<Field>(key)` / `Range<Field>` / `<Field>Len` |

### 字节切片与切片值的复制

字节切片（`[]byte` / `[]uint8`）常用来整段存一份序列化好的 JSON。它在上面的 slice 方法之外，多一个整体读取方法 `Get<Field>All() []byte`。在嵌套 struct 里方法同名，和整体写入 `Set<Field>(v)` 对称。

`Get<Field>All()` 返回的是副本，空值返回 nil。改返回值不会改到 DAO。修改只能经 setter，这样才会点亮持久和同步脏位，并随事务回滚。存储和同步仍按普通切片编码（BSON binary 子类型 0），格式不变。

```go
//roost:dao coll=tasks db=main
type TaskDao struct {
    ResultJSON []byte `store:"result_json"`
}

dao.SetResultJSONAll(raw)                         // 复制入参
var result Result
err := json.Unmarshal(dao.GetResultJSONAll(), &result) // 拿到副本
```

map 的值是元素为基本类型的切片时，规则相同。这类 map 包括 `map[K][]byte`、`map[K][]int64` 等，`roost add saga -native` 加的回执字段 `SagaReceipts map[string][]byte` 就是一例：

- `Get<Field>(key)` 返回值的副本。
- `Range<Field>` 交给回调的每个值都是副本。
- `Set<Field>(key, val)` 存入参的副本。嵌套 struct 的 `Set<Field>(map)` 存每个值的副本。

调用方改自己手里的切片，不会改到 DAO。副本保留 nil 与空切片的区别：`nil` 读回 `nil`，`[]byte{}` 读回非 nil 的空切片。

值是基本类型的 map 不复制。值是嵌套类型指针的 map（如 `map[K]*Gem`）也不复制，它的改动经嵌套类型自己的 setter 标脏。

### 允许的字段形状

DAO 和嵌套 struct 允许的形状相同。`//roost:redisdao` 整值读写，不受这条限制。

- 基本类型。
- 嵌套 struct 与嵌套类型指针：`*T`、`[]*T`、`map[K]*T`，其中 `T` 是定义里能生成嵌套代码的 struct。
- 元素是基本类型的 slice：`[]byte`、`[]int64`、`[]string`。
- 值是基本类型、或值是元素为基本类型的 slice 的 map：`map[K]int64`、`map[K][]byte`。

其余引用形状生成的取值方法会把 DAO 内部的内存交给调用方，调用方一改就绕过了 setter，所以生成期直接拒绝。报错点名类型、字段和写法，并提示改用 `[]byte`、基本类型切片、基本类型或嵌套类型指针：

| 被拒形状 | 例 | 改法举例 |
| --- | --- | --- |
| map 的值是 map | `map[K]map[K2]V` | 合成复合键的 `map[K]V`，或值改成嵌套类型指针 `map[K]*T`（`T` 里放内层 map） |
| map 的值是指向非嵌套类型的指针 | `map[K]*int64`、`map[K]*[]byte` | 存值本身 `map[K]int64` |
| map 的值是元素仍为引用的 slice | `map[K][][]byte`、`map[K][]*T` | `map[K][]byte`（整段编码）或 `map[K]*T` |
| slice 字段的元素是引用 | `[][]byte`、`[]map[K]V`、`[]*int64` | `[]byte`、`[]<基本类型>` 或 `[]*T` |
| 基本类型 / 非嵌套类型的指针字段 | `*int64`、`*Rank`（`type Rank int64`） | `int64` |

判定按定义里写出的语法进行，所以底层是 slice / map 的命名类型认不出，要直接写出 slice / map 语法。

### dirty、undo 与 patch

生成器还产出这些东西：字段 mask、undo、事务内 `PersistChange`、字段级 Patch、BSON marshal/unmarshal、`MutationParticipant`、`RestorePersisted` 和 `DirtyTracker()`。

`RestorePersisted` 只接受 `schema=` 声明的当前版本，不做迁移。改形状要按 [schema 变更](../../docs/operations/schema-migration.md)离线转换。

三个机制要了解：

- **dirty**：每个字段一个掩码位。setter 先比较再标记。持久化变化经 `nest.MarkPersist*` 进入当前 Nest 事务。同步变化留在 DAO tracker 里。`DirtyTracker()` 返回 `*dataengine.Tracker`，它只保存已接受的持久化版本和 sync dirty。
- **undo**：在 `rollback=undo` 的事务里，mutator 先登记逆操作再改值，回滚时逐字段撤销。`rollback=state` 用快照。登记失败直接 panic，因为逃出回滚范围的修改会悄悄破坏事务保证。
- **patch**：map 的键级修改记录为 MongoDB 路径级的 `$set` / `$unset`。键不能安全编码成路径时，退回整字段。`PrepareMutation(change)` 把新建、replace 和全字段修改编码为 Put，普通修改编码为字段级 Patch，删除编码为带版本的 tombstone。Patch 不带整文档 fallback。嵌套 struct 生成到 `gen_<name>_nested.go`，内嵌 `dataengine.DirtyHook`，深层修改照样进入事务 patch。

### 事务外写与内存 handler

持久化 setter 和 map mutator 不能在事务外调用。`durability=memory` 的 handler 也不能修改 persistent 字段：

- `rollback=none` 时 setter 直接 panic。
- `rollback=state|undo` 时，事务在提交点以 `nest.ErrMemoryTransactionPersistentWrite` 整笔失败回滚，并点名实体和字段。生成的 DAO 为此带 `PersistFieldNames(mask)`。

`MarshalPersist` / `MarshalSync` 内部的 `bson.Marshal` 失败时同样 panic。这两个接口没有错误返回值，返回 nil 就等于悄悄丢数据。

### 回滚统一走 DAO

生成 DAO 的 undo 和快照是唯一的回滚机制。事务里会改的状态一律放进 DAO，不该落库的用 `nopersist`。组件不持有这类内存状态，也不自己调 `RecordUndo` / `DeferRollback`。

`cmd/glsvet` 会对下面两种写法打印 `hint:`，不计入失败：

- 组件方法里调用 `RecordUndo` / `DeferRollback`。
- 组件方法给组件的普通字段赋值，或修改其中 map / slice 的元素。`OnInitFinish` 和 `OnDestroy` 除外。

DAO 句柄和函数类型的字段不提示。某个字段确实是缓存、允许暂时和 DAO 不一致时，在它声明的上一行或行尾写 `//roost:cache`。

### 生成期报错

生成器对“看起来能过、实际埋雷”的写法一律报错，不会悄悄跳过：

| 写法 | 报错要点 |
| --- | --- |
| 矛盾标记 `dao:"persist,nopersist"` / `dao:"sync,nosync"` | 拒绝，不按顺序选择其中一项 |
| 选项拼写错误 `dao:"persits,sync"` | `dao tag has unknown option "persits"`，并列出合法选项 |
| 标记与 struct 之间隔了别的声明 | `//roost:dao marker is not attached to a struct` |
| 分组 `type (...)` 只放一个标记 | `marker binds to multiple structs`；每个 struct 上方各放一个标记 |
| 缺 `coll=` / `db=` | `//roost:dao on HeroDao requires coll= and db=` |

其余硬错误：

- `//roost:dao` 后面没有任何参数。
- `persist` 与 `nopersist` 同写。
- 未知的 `map=` 值。
- `map=fast|sharded` 配了非 string、非整数的 key。
- 字段的私有存储名和框架保留名（`id` / `tracker` / `persistPatch*`）冲突。

### 孤儿生成文件清理

定义被删除或改名后，下一次生成会移除对应的旧生成文件，输出 `removed orphan: db/gen_hero_dao.go`。删光所有定义时也会清理。

只有同时满足下面两个条件的文件才会被删，手写文件不会被删：

- 文件名匹配 `gen_*_dao.go` 或 `gen_*_nested.go`。
- 文件以 `// Code generated by tool/dao. DO NOT EDIT.` 开头。

### 4.1 无集合 DAO：`//roost:dao nocoll`

无集合 DAO 是只给 `noPersist=true` 实体（例如刷出来的怪）用的内存 DAO。位置等状态仍然住在 DAO 里，经组件读写，随事务回滚，经 `MarshalSync(mask)` 复制。它不存储，所以不需要编一个集合名：

```go
//roost:dao nocoll
type MonsterDao struct {
    PosX int64 `store:"pos_x" dao:"nopersist,sync"`
    PosY int64 `store:"pos_y" dao:"nopersist,sync"`
    HP   int64 `store:"hp" dao:"nopersist,sync"`
}
```

规则：

- `nocoll` 是裸标志。不能写成 `nocoll=true`，也不能和 `coll=`、`db=`、`dbscope=`、`schema=` 同时出现，否则生成期报错并点名冲突的键。
- 除 `dao:"-"` 外，全部字段都必须 `nopersist`。没写 dao tag 的字段默认 `persist,sync`，同样算持久字段。违反时报错，并点名每个持久字段。

生成物：

| 生成 | 不生成 |
| --- | --- |
| 字段 mask、getter/mutator、undo、`CaptureRollbackState` / `RestoreRollbackState`、`<Dao>SyncFields`、`MarshalSync` / `ApplySync` | `<Dao>DBName` / `<Dao>Collection` / `<Dao>SchemaVersion`、`DbScope`、`PrepareMutation` / `AcceptMutation`、`Marshal*`、`Unmarshal`、`RestorePersisted` |

它仍然满足 `entity.DaoInterface`：`DbName()` 返回 `""`，`CollName()` 返回 `<Dao>RegistryKey`。这个常量的值是类型名，只用作实体 DaoManager 的登记键，不是集合名。

Entity 生成器读 DAO 包的生成源码，靠 `<Dao>RegistryKey` 常量认出无集合 DAO，接线改用这个常量。持久实体或 `remote=managed` 实体用了它，生成期报错。

把有集合的 DAO 改成无集合：

1. 改 marker 为 `//roost:dao nocoll`。
2. 确认字段全部是 `nopersist`。
3. 确认实体是 `noPersist=true`。
4. 运行 `roost generate`，它会原地重写 `gen_<name>_dao.go` 和实体接线。

业务代码里对 `XxxDaoCollection` 等常量或持久化方法的引用，会在编译期暴露出来。

## 5. Entity 生成器

新项目用高层命令，不要手工复制下面的底层接线：

```bash
roost add entity Player
roost add component Profile --entity Player
roost add dao Player --entity Player
roost add mod nest -service game
roost add handler RenamePlayer --entity Player --component Profile
roost generate
roost project doctor
```

### 添加组件

`roost add component <X> --entity <E>` 按组件包写法生成，和模块模板、game-demo 的写法一致：

| 文件 | 所有权 | 内容 |
| --- | --- | --- |
| `game/components/<包>/<包>.go` | 业务（只建一次） | `//roost:component type=<号>` 与 `const CompType<X> entity.ComponentType`、`init()` 里 `entity.RegisterComponentFactory(CompType<X>, NewComponent)`、宿主接口 `Owner`（缺省 `= view.<E>Entity`）、`Component`、`NewComponent(value any, *entity.EntityCreateParam)`；包名是蛇形名去掉下划线（DailyQuest → `dailyquest`） |
| `game/view/component_<包>.go` | 业务（view 里已有 `<X>Holder` 时不写） | 组件接口 `<X>`（handler 与别的组件要调的方法）与 `<X>Holder`（访问器 `<X>()` 与宿主方法） |
| `game/entities/<E>/entity.go` | 业务（add 时加字段） | `<x> *<包>.Component` 与 `comp:"<包>.CompType<X>"`，并 import 组件包 |

实体包里不写 `<x>_component.go`、类型别名和 `I<X>Entity`。

组件包已经存在时，比如把同一个组件挂到第二个实体上，命令只挂字段。如果组件的 `Owner` 是别的实体的 `view.<实体>Entity`，命令会打印提示。这时把 `Owner` 改成最小接口：`entity.IThreadSafeEntity` 加 `view.<X>Holder`。组件需要实体提供的东西，写成 Holder 里的宿主方法。实体漏写宿主方法时，`roost generate` 写的编译期断言会报错。

`roost generate` 生成访问器 `<X>()`、`view.<E>Entity` 和窄接口 `view.I<X>Entity`。之后 `roost add handler --component <X>` 生成收 `view.I<X>Entity` 的 handler。组件挂在几种实体上时，`//roost:nest` 带 `target=<E>`。

`roost add entity` 的骨架不声明 `I<E>Entity`。handler 收生成的 `view.<E>Entity` 或组件窄接口。生成的 handler 骨架不写 `durability`，即缺省的 async。

生成项目里的 `docs/ENTITY_COMPONENT.zh-CN.md` 说明业务代码放在哪里、DAO 的方法式读写和 Nest 的锁边界。

handler 会同时检查 nest feature，以及至少一个 Service 装了 nest 运行时 Mod。缺失时，错误信息会给出修复命令 `roost add mod nest -service <service>`。

### 单独运行与定义

```bash
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/entity@latest \
  -dir ./game/entities/player
```

定义示例：

```go
package player

import "github.com/tjbdwanghaibo/roost-core/framework/entity"

const (
    EntityCategoryPlayer entity.EntityCategory = 1
    EntityKindPlayer     entity.EntityKind = 1
    CompTypeBag          entity.ComponentType = 2000
)

var _ = func() struct{} {
    entity.MustRegisterEntityKindCategory(EntityKindPlayer, EntityCategoryPlayer)
    return struct{}{}
}()

//roost:entity id=1 entityKind=EntityKindPlayer
type Player struct {
    *entity.EntityBase
    entity.ComponentManager
    entity.DaoManager

    bag *BagComponent `comp:"CompTypeBag"`
    dao *PlayerDao    `dao:"players"`
}
```

### 业务池

`businessPool=short|long` 给 Entity Kind 指定业务池，默认 short。生成的 Builder 会注册这个元数据。多实体消息里只要有一个 long 目标，整条消息就进入长业务池。

先调用生成的 RegisterEntity，再创建 Nest。策略不能在运行中修改。

### 生成物

产物是 `<entity>_gen_wire.go`，包含 factory、Base/Component/DAO getter、组件和 DAO 的装配、事务化的 PrepareDelete 和生命周期 hook。普通 Entity 不生成 Snapshot/RemoveSnapshot 写路径。

`remote=managed` 时，还生成 Remote Entity commit participant。它从同一个 Nest transaction 读取 DAO 变更和显式的 delete intent，在 ownership marker、lock fence 和 route epoch 下冻结完整的远端 commit，并且只在权威提交确认后推进版本。删除意图不从 `IsRemoved()` 反推，所以 rollback 不会提前污染内存里的生命周期。

### 实体同步

`sync=true` 时还可以声明 `syncNamespace` 和一个 packer 工厂。packer 工厂只接受 `subjectPacker`，对应 Core 的 `entity.EntitySyncBuilderParam.PackerFactory`，签名是 `func(entity.IThreadSafeEntity) entity.SubjectSyncPacker`。

- 写旧的 `syncPacker` 标记会报错。
- 没写 `sync=true` 却写了 packer，同样报错。

生成物只写 Core 实际存在的三个字段：`Enabled`、`Topic`、`PackerFactory`。

### DAO 要求

DAO 必须实现 codegen 生成的标准方法，尤其是 `PrepareMutation(nest.PersistChange)`、`AcceptMutation(dataengine.Mutation)` 和 `DirtyTracker() *dataengine.Tracker`。Entity 不直接访问 `dao.tracker` 字段。

不要为普通 Entity 手写 Snapshot、RemoveSnapshot，也不要在 release hook 里落库。历史数据迁移用 Data Engine 的 migration/import 工具完成。

### 伴生实体

伴生有两种声明方式。

DAO 已经表达了从属关系时，在父 DAO 的字段上写 `entity:"companion"` 或 `entity:"companion,remote=managed"`，字段类型指向另一个有独立集合的 `//roost:dao`。`roost generate` 会：

- 为每个被引用的 DAO 生成一个伴生 Entity：`game/entities/<包>/entity_declared.go` 是生成的骨架，业务方法写在同包的 `business.go` 里。
- 从工程的 `ids.entity` 范围分配 Kind，记在 `db/companion_manifest.json`（手写实体的 Kind 也登记在这个文件里）。这个文件要提交，删掉声明也保留占号。清单里一个号只有一个主，已有的号生成时不改，撞号时停下说明；换号用 `roost id reassign <伴生 DAO 名> [--kind <n>]`，让出的旧号留在 `retired` 里，不再给任何类型。
- 登记关系和生命周期，并按声明给服务推导需要的 Remote / Mirror 模块。

关系字段不写 `store`、`dao`、`bson` 或 `remoteview`。普通伴生随主实体创建、恢复和挂接，managed 伴生在进入 Nest handler 之前由 I/O 阶段准备，业务不调用 Create / Attach。`--dry-run` 在临时副本里检查声明带来的变化，`--check` 检查是否已经收敛。

手写的实体用 `//roost:entity ... companionOf=<主实体>`。生成器在总 registry 的 `post` 阶段登记这对类型，并生成 `Create<子>ForPrincipal(access, principal.ID())`。任一端是 `remote=managed` 时，创建后还要在已拿到写许可的 Nest handler 里调用 `entity.AttachCompanion(child.ID())`。

两种方式在 handler 里都用 `entity.GetCompanion[*<包>.<类型>]()` 取已挂接的伴生。tag 写法和约束见 [tag 手册](TAGS.zh-CN.md)的“DAO 声明的伴生”和“手写实体之间的显式伴生”两节，生命周期见 [DAO 声明的伴生、managed 与 Mirror](../../docs/core/dao-entity-relations.md)。

## 6. Nest handler 生成器

```bash
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/nest@latest \
  -dir ./game -sender=true
```

```go
//roost:nest rollback=undo
func handlerTransfer(from view.IBagEntity, to view.IBagEntity, itemID int64, count int32) error {
    // 进入前两个 Entity 已按全局顺序加锁
    return nil
}

//roost:nest sync rollback=state
func handlerQuery(player view.PlayerEntity) (PlayerView, error) { return PlayerView{}, nil }
```

### 标记选项

| 选项 | 值 | 含义 |
| --- | --- | --- |
| `target` / `targets` | 实体名 / 逗号分隔的实体名 | 锁目标，按个数取开头的参数；不写时把类型名含 `Entity` 的参数（及其切片）推断为锁目标 |
| `rollback` | `state`、`undo` | 全状态快照或生成 setter 的逆操作；热路径推荐 `undo` |
| `durability` | `memory`、`async`、`strict`、`pipelined` | 内存、WAL admission、严格提交、流水线持久确认（受运行时准入约束） |
| `completion` | `async` | 只能配 `durability=pipelined`：异步完成（`HandlerMeta.AsyncCompletion`）。Enqueue 之后作业结束，同一实体的下一条消息不等这条持久，回复与 AfterCommit 在持久后按提交序由完成池执行；AfterCommit 不带请求上下文、不持实体锁、不能同步等同一实体的 Nest 请求。热点单例实体上的同步写用它，见 [Nest Pipelined 提交](../../docs/core/nest-pipelined-commit.md)的“选择持久级别”一节 |
| `sync` | flag | 生成同步 Sender |

不写时默认 `rollback=state durability=async`，业务修改先进入 Nest WAL。生成器写出的骨架和示例都用缺省的 async，不写 `durability`。`strict` 仍是运行时支持的取值，它在返回前确认 WAL fsync。只有明确不持久化的 handler 才显式写 `durability=memory`。

### 锁目标

第一个或开头几个 Entity 接口参数是锁目标。`[]IEntity` 表示实体组。

既没写 `target(s)`、参数类型名里也不含 `Entity` 时，找不到锁目标。`roost generate` 会报 `//roost:nest found no entity parameter` 并点名这个 handler。

进入 handler 之前，目标已按全局顺序加锁。业务层不要重复加锁。

### 生成物与 Sender

生成器产出 `<source>_nest_gen.go`、sender / syncsender 和 bootstrap 注册代码。

生成的 `sender` / `syncsender` 包是可注入的 `*Sender` 类型。接入层用 `NewXxxSender(nestClient)` 构造。方法带 `context.Context`，可以返回入队错误。生成器不生成包级的 Send/Sync，也不读取全局 Nest。

sender / syncsender 是 handler 包的子包，签名里的参数和结果类型原样搬进去。所以这些类型不能声明在 handler 包里：子包看不见它，又不能反向导入 handler 包，因为 handler 会调用 sender，导入会成环。生成器遇到这种类型直接报错 `type X is declared in package handler ... move X to a package the handler imports`。把类型移到实体包，或者别的 handler 已导入的包就行。demo 的结果类型都放在实体包里。

执行池（short / long / io）、`businessPool` 和 `SendOptionIO` 见 [Nest 业务执行模型](NEST_RUNTIME.zh-CN.md)和 [Nest 三池](../../docs/core/nest-await.md)。

### Remote View 字段

DAO 顶层字段可以声明 `remoteview:"public,member"`。DAO 生成器据此在 `db/gen_remote_views.go` 生成独立的值类型（如 `AlliancePublicSnapshot`、`AllianceMemberSnapshot`）、深拷贝投影、scope/schema 和 BSON 解码器。

managed Entity 的视图纳入同一个 Remote 提交和 outbox。普通本地 Entity 和普通伴生的视图随 DataEngine 的 WAL 和 outbox 发布。相关字段变化时才更新视图，实体删除时视图全部失效。它们不替代默认的权威 DAO 快照。

- 只允许持久字段。
- 没标的字段不进入视图。
- 嵌套投影包含其中的持久字段。

完整的类型范围、升级和版本水位边界见 [Remote 指南](../../docs/core/remote-mirror.md)的“写普通 Entity，读 Remote View”一节。

### Remote read 请求

Remote read 写在 `game/requests` 这类共用包的请求 struct 里，handler 和 Sender 都引用它：

```go
type QueryRequest struct {
    TargetPlayerViewRef entity.RemoteViewRef `remote:"view.PlayerViewMapSnapshot,consistency=monotonic,required"`
}
```

在请求源文件里导入 `entity` 和 `view`。tag 不算 Go 的 import 使用，所以还要声明 `var _ view.PlayerViewMapSnapshot`。

生成器按请求声明所在的文件生成 `<source>_remote_nest_gen.go`，不要求同包里有 handler 标记。生成的方法有 `RemoteAccess()`、`TargetPlayer()` / `MustTargetPlayer()`。多个 handler 共用同一个类型时不重复生成。

请求要放在扫描范围内，生成工程默认扫 `game`。不要放进 handler 包，否则 Sender 会循环依赖。

tag 支持 `consistency=cached|monotonic|strong`、`tenant`、`policy`、`allow_stale`、`min_version`、`ttl_ms`。scope 来自视图的 `RemoteScope()`。没指定最低版本时，使用引用里的 Version。表达式里的请求接收者统一叫 `req`。

Nest 自动在 I/O 池预取，业务池里的访问器只读取已经准备好的快照。业务不直接调用 Mirror 回源。使用示例、装配和一致性边界见 [Remote 指南](../../docs/core/remote-mirror.md)的“写普通 Entity，读 Remote View”一节。

## 7. Protocol 生成器

```bash
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/protocol@latest \
  -def ./protocol/def \
  -proto ./protocol/proto -pb ./protocol/pb \
  -msgid ./protocol/msgid -bind ./protocol/player_bind \
  -handlers ./internal/access/player/protocols_gen.go \
  -manifest ./protocol/protocol_manifest.json
```

定义：

```go
//go:build protocoldef

package protocoldef

//roost:proto package=planet.protocol go_package=example.com/planet/protocol/pb;pb

type PingRequest struct { ClientTime int64 `pb:"1"` }
type PingResponse struct { ServerTime int64 `pb:"1"` }
type Notice struct { Text string `pb:"1"` }

//roost:protocol group=game handler=player
type GameProtocol interface {
    //roost:msg id=10001 tags=local
    Ping(PingRequest) PingResponse       // request/response
    //roost:msg id=10002
    Upload(PingRequest)                  // client push
    //roost:msg id=10003
    Notify() Notice                      // server notify
}
```

产物包括 `.proto`、pb Go、msgid、player binding、handler、robot registry 和协议 manifest。消息 ID 全局查重，字段的 `pb:"N"` 不能复用。

从已有的 `.proto` 反向生成定义：

```bash
go run .../cmd/protocol@latest \
  -reverse-proto ./third_party/game.proto \
  -reverse-out ./protocol/def/imported -reverse-package imported
```

## 8. cfggen：YAML schema 先行配置

### 选择配置管线

配置有两条生成管线：tablegen（§9）和 cfggen。两条管线的规则底层是同一套 `configdata/rules`，configdata 在每次加载和 reload 时用同一个检查器执行。

| | tablegen | cfggen |
| --- | --- | --- |
| 手写什么 | `configs/schema` 下的 Go 结构体，`//roost:table` / `//roost:object` 标记，字段带 `csv` / `json` / `title` 与规则标签 | 一个 YAML 描述 `configs/schema/cfg.yaml`（tables / globals / beans，写法类似简化版 Luban），不写 Go 结构体 |
| 数据 | 策划编辑的 CSV（`configs/table`），转换成 `configs/data/*.json`；同时按 schema 生成表头 CSV 模板 `configs/table_template/*.csv`（每次整份重写，归生成器所有，复制到 `configs/table` 再填数据） | 直接维护 JSON |
| 单例配置 | `//roost:object` | `globals` |
| 怎么跑 | `roost generate` 默认执行（Config 步骤，Go 访问代码写到 `configs/generated`） | 不在 `roost generate` 里，单独执行 `cmd/cfggen`；输出不能和 tablegen 共用 `configs/generated` |
| 适合 | 策划用表格填数、以 CSV 为交付物的流程 | 程序维护的配置、需要 bean（嵌套结构）或二级索引、不想手写 Go 结构体 |

接入真正的 Luban，参考 `examples/lubanreal`。这是用官方 luban CLI 实际生成的端到端示例。

### 运行 cfggen

```bash
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/cfggen@latest \
  -meta ./configs/schema/cfg.yaml -out ./configs/cfg -pkg cfg
```

`configs/generated` 是 tablegen（`roost generate` 的 config 步骤）的输出目录。cfggen 也输出到那里会重复声明 `RegisterConfigData`，所以 cfggen 输出到独立的 `configs/cfg`。

- 业务接线只有一行 `MustRegisterGeneratedConfigData(reg)`。
- 二级索引生成强类型访问器。参数类型来自字段，不用传索引名和字符串值。
- 悬空引用校验、原子热更和回滚由 configdata 负责。

```yaml
package: cfg
beans:
  - name: DropItem
    fields:
      - {name: item_id, type: int32}
      - {name: count, type: int32}
tables:
  - name: monster
    key: id
    fields:
      - {name: id, type: int32}
      - {name: scene_id, type: int32, index: true}
      - {name: drop_id, type: int32, ref: drop, required: true}
globals:
  - name: world
    fields:
      - {name: width, type: int32}
```

```go
cfg.MustRegisterGeneratedConfigData(configdata.DefaultRegistry())
snap := configdata.ActiveSnapshot()
table, _ := cfg.MonsterTableFrom(snap)
monster, ok := table.Get(1001)
sameScene := cfg.MonsterBySceneID(snap, 7)
world, _ := cfg.WorldFrom(snap)
```

完整的类型系统、bean、index/skipempty 和规则（required / unique / min / enum / ref）见 [CFGGEN_META.zh-CN.md](CFGGEN_META.zh-CN.md)。规则由 configdata 在每次加载和 reload 时检查，和 tablegen 的标签走同一个检查器（§9）。

## 9. tablegen：Go metadata + CSV

tablegen 从 Go 结构体上的标记生成配置表的 Go 绑定和 CSV 模板，并把 CSV 转成运行时加载的 JSON。它和 cfggen 怎么选，见 [§8 选择配置管线](#选择配置管线)。

### 声明表结构

```go
//roost:table name=monster file=monster.csv json=monster.json key=ID
type Monster struct {
    ID      int32  `csv:"id" json:"id" title:"ID" required:"true" unique:"true"`
    Name    string `csv:"name" json:"name" title:"名称" required:"true"`
    SceneID int32  `csv:"scene_id" json:"scene_id" ref:"scene"`
}

//roost:object name=world file=world.csv json=world.json
type World struct { Width int32 `csv:"width" json:"width"` }
```

`//roost:table` 声明多行表，`//roost:object` 声明单例 object。

- JSON 键以显式的 `json` 标签为准。省略标签时沿用 Go 字段名，和 encoding/json 以及运行时规则一致。
- CSV 的列名默认是 snake_case。
- `key=` 必须指向实际导出的字段。
- 单例 object 只能有 0 或 1 行数据，多行会被拒绝。

### 运行生成器

```bash
# 生成 Go 绑定和 CSV 模板
go run .../cmd/tablegen@latest \
  -meta ./configs/schema \
  -out ./configs/generated -pkg generated \
  -csv-template ./configs/template

# 把 CSV 转成 JSON
go run .../cmd/tablegen@latest \
  -meta ./configs/schema -csv ./configs/csv -json ./configs/data

# 按当前 metadata 检查 JSON
go run .../cmd/tablegen@latest \
  -meta ./configs/schema -json ./configs/data -check
```

### CSV 格式与生成的访问器

CSV 的前四行依次是字段名、标题、类型和规则。字段名一行必须有，后面三行可选。以 `#` 开头的行是注释，见 [9.2](#92-按端分组竖排键值表index-与注释行) 的“注释行”。

转换时会校验规则、数字格式等，并生成 `_manifest.json`。空的 required 单元格按 null 处理，报 required。

每张表另外生成两个访问器：

- `<Type>Table()`：当前请求钉住的快照里的这张表。表还没加载时返回 nil，读它是安全的。
- `<Type>By<Key>(id)`：按主键取一行。

### 字段规则

规则写在字段标签上：

| 标签 | 含义 |
| --- | --- |
| `required:"true"` | 键必须出现，且不为 null |
| `unique:"true"` | 值不能重复。主键隐含这一条 |
| `min:"<n>"` | 最小值 |
| `enum:"a\|b\|c"` | 只能取列出的值 |
| `ref:"<table>"` | 非零值必须是目标表的主键。同时写了 `required` 时，零值也必须是 |

规则只有一份，由运行时加载层强制。这些标签被翻译成一组 `configdata.FieldRule`，写进生成的 loader（`TableDef.Rules` / `ObjectDef.Rules`）。configdata 在每次加载和 reload 时都对 JSON 原样检查，所以直接改 `configs/data` 再 reload 也绕不过去。

违反规则时，整次加载被拒绝，旧快照保持不变。错误形如：

```text
configdata: table spawn row 1 (key 1) field template: required: missing or null
```

CSV 转 JSON 和 `-check` 用同一组规则、同一个检查器（`configdata/rules`），在生成阶段就把问题报出来。改一个标签，`roost generate` 之后两处一起变。

`ref` 的目标必须是同一个 schema 里的表，字段类型必须等于目标表的主键类型，否则生成失败。ref 的数据只在加载时检查，因为检查要用到全部表。

### 键与表头区分大小写

- JSON 的键必须逐字是字段的 json 名。只差大小写的键会在每次加载和 reload 时被 configdata 拒绝，报 `field level: case: key "Level" must be spelled "level"`。`-check` 用同一条规则（`configdata/rules.MisspelledKey`）提前报出来。
- CSV 表头必须逐字是字段的 csv 名。只差大小写的表头在 CSV 转换和生成的 `Convert<Type>CSV` 里报 `header "Level" must be spelled "level"`。
- 和任何声明名都不是只差大小写的列，算未声明的列，转换时跳过。未声明的 JSON 键也不归这条规则管：加载层宽松模式忽略它，严格模式由解码拒绝。

### 9.1 `_manifest.json` 与 JSON 退役

`-csv … -json …` 每次运行都在 JSON 目录写一份 v2 格式的 `_manifest.json`：

```text
{"version":2,"generated_at":…,"tables":{"<name>.json":"<sha256>"}}
```

`tables` 记录这次生成的文件名和内容哈希。`generated_at` 是保留字段，当前不填充，不能拿来当生成时间。

下一次运行时，manifest 里登记过、但已经没有对应 meta 的文件会被退役：

- 内容没改过的，删除。
- 内容改过的，报 `retired table JSON … was modified; resolve it explicitly`。文件不删，manifest 也不改。
- 目录里没有登记的 JSON 视为手写数据，始终保留。

#### roost generate 什么时候跑转换

`roost generate` 的 config-data 步骤这样决定：

- `configs/table` 里已经有 CSV：运行转换。
- `configs/table` 里还没有 CSV：只有 `_manifest.json` 还登记着文件，也就是有东西要退役时，才运行；否则跳过。

所以写好了 schema、还没放 CSV 的工程，可以照常 `generate`、`--check` 和 `project sync`。

如果保留了 schema 却删掉它的 CSV，而上一次的 JSON 还登记在 manifest 里，转换会报 `open configs/table/<file>.csv: no such file`。要么补回 CSV，要么把 schema 一起删掉，让 JSON 退役。

#### manifest 版本

`_manifest.json` 存在时，版本必须是 2：

| 版本 | 结果 |
| --- | --- |
| 2 | 正常读取 |
| 1 | 不再读取。v1 由 v1.17.2 及更早的生成器写出，`tables` 恒为空，没有归属记录。转换和 `roost generate` 的 config-data 判断都报 `table manifest … is version 1, which is no longer read` |
| 其它 | 报 `unsupported table manifest version N` |

遇到 v1 manifest，做一次清理：

1. 删掉 v1 的 `_manifest.json`。
2. 删掉目录里由旧生成器写出、meta 已经不存在的 JSON。手写的 JSON 保留。
3. 再运行一次生成。

新 manifest 只登记这次的输出。留下的未登记文件按手写数据永久保留。

### 9.2 按端分组、竖排键值表、index 与注释行

这一节的写法主要用于把配置表导出给客户端，导出本身见 [§2.2](#22-配置表导出给客户端client_exportconfig)。

```go
//roost:table name=monster key=ID
type Monster struct {
    ID       int32  `csv:"id" json:"id" required:"true"`
    SceneID  int32  `csv:"scene_id" json:"scene_id" ref:"scene" index:"true"` // 二级索引
    DropSeed int64  `csv:"drop_seed" json:"drop_seed" side:"s"`                 // 只给服务端
    Model    string `csv:"model" json:"model" side:"c"`                         // 只给客户端
}

//roost:table name=tip side=c   // 整张表只给客户端，服务端不登记
type Tip struct { ID int32 `csv:"id" json:"id"` }

//roost:object name=balance layout=kv   // 竖排键值：key,value,note
type Balance struct {
    MaxLevel int32 `csv:"max_level" json:"max_level" required:"true" min:"1"`
}
```

#### 按端分组

- 字段 tag `side:"c"` 表示只给客户端，`side:"s"` 表示只给服务端，不写表示两端都要。
- 整张表在 `//roost:table` 或 `//roost:object` 标记里写 `side=c` / `side=s`。

规则沿用 cfggen 的 group。每次生成都会对两端各核对一次，不管有没有开客户端导出。下面这些情况会报错：

| 情况 | 报错 |
| --- | --- |
| 主键带 side。主键在两端都标识一行 | `key field ID is side:"c", but the key identifies a row on both sides` |
| `ref` 指向的表不在这一端 | `ref target "scene" is not on the server side`（或 client side） |
| 一张表的字段在某一端全被排除 | 报错，提示改成整表的 `side=` |
| 字段的 side 与整表的 side 相反，这个字段哪一端都不导出 | 报错 |
| side 写了 `c` / `s` 以外的值 | 报错 |

服务端产物只含服务端投影。服务端产物指 `configs/data/*.json`、`_manifest.json` 和 `configs/generated` 的 Go 绑定。

- `side=c` 的表不转换、不登记、不进 manifest。以前登记过的，按 [9.1](#91-_manifestjson-与-json-退役) 退役。
- 只给客户端的字段不进 JSON，也不进规则。
- 有排除时，生成会打印 `tablegen: server side omitted N tables / M fields (client only)`。

schema 结构体不会另生成一份。只给客户端的字段在服务端仍是结构体的字段，值是零值。生成的 `<Type>Cfg` 别名的注释里会列出这些字段。

CSV 里只给客户端的列照常写。服务端转换和生成的 `Convert<Type>CSV` 都跳过它，但表头的大小写核对仍然覆盖它。CSV 模板（`-csv-template`）包含两端的全部列和 `side=c` 的表，规则行写出 `side=c` / `index=<名字>`。

#### 竖排键值表

`//roost:object layout=kv` 把 object 写成竖排的键值表。它只能用于 object。

- CSV 第一条非空记录是表头 `key,value,note`，note 列可以省略。
- 之后一行一个字段：`key` 是字段的 csv 名，`value` 按字段类型解析，`note` 是说明。
- note 写进生成的 `<Type>Cfg` 注释，只写服务端字段的。为此 `roost generate` 的 config-go 步骤带 `-csv configs/table`。kv 表的 CSV 还没有时，不写 note。
- 生成的 JSON 和普通 object 相同，是单个对象，规则照常检查。
- 另一端字段的行是合法的 key，只是不进本端 JSON。
- CSV 模板是竖排的：每个字段一行，note 预填 title。

报错会写明文件、行和 key：

| 情况 | 报错 |
| --- | --- |
| 未知 key | `unknown key "…"`。只差大小写时报 `key "…" must be spelled "…"`，提示正确拼写 |
| 重复 key | `balance.csv:4: duplicate key "max_level" (first at line 2)` |
| 必填字段没有对应的行 | `required key "max_level" is missing`。按两端的全部字段核对 |

生成的 `Convert<Type>CSV` 读同样的格式，错误里同样写行号和 key。

#### index

在 `//roost:table` 的字段上写 `index:"true"` 或 `index:"<名字>"` 建二级索引。`index:"true"` 时索引名取 Go 字段名，`index:"false"` 等于不写。语义和 cfggen 的 index 相同：索引**不唯一**。

- 服务端生成 `<Type>By<Index>(v)`。`index:"true"` 时是 `<Type>By<字段名>`，例如 `MonsterBySceneID(v int32) []MonsterCfg`。
- 它和 `<Type>By<Key>` 一样读当前请求钉住的快照，按文件顺序返回全部匹配行，没有匹配时为空。
- 索引登记在 `TableDef.Indexes`，键是值的字符串形式：整数用十进制，bool 写 true / false。

可以建索引的字段是 string、整数和 bool，按底层类型判断。schema 包里的 `type Rank int32` 也可以，访问器参数是具名类型本身：`HeroByRank(v Rank)`，生成代码里写成 `meta0.Rank`。

下面这些会被拒绝：

- 浮点，包括底层是浮点的具名类型，报 `got Rate (float64)`
- 指针
- 别的包里的具名类型
- 底层不是内建标量的具名类型，报错会说明原因
- 带 `parser` 的字段
- 主键，它已经有 `By<Key>`
- object 上的字段
- 同一张表里重复的索引名
- 和主键访问器同名的索引访问器

只给客户端的字段上的 index 只进导出模型。

#### 注释行

- CSV 里以 `#` 开头的行是注释。横排表和竖排表的生成步骤读取时都忽略它。
- `#` 必须是行首第一个字符。值本身要以 `#` 开头时，写成带引号的单元格：`"#red"`。
- 转换报错里的 `row=` 是文件里的行号，注释行也计数。

生成的 `Convert<Type>CSV`（横排和 layout=kv）同样忽略 `#` 行，报错同样用文件行号。横排转换用共用的 `tablegenReadCSV` 逐条读记录，用 `encoding/csv` 的 `FieldPos` 记下每条记录开始的行，`row=` 就是这一行。带引号的单元格跨多行时，报的是记录开始的那一行，而不是出错单元格所在的行。

#### 具名类型

生成器读 schema 时，会顺带收集同一目录（同一个 Go 包）里全部非测试 `.go` 文件的类型声明。

底层是内建标量（string、bool、各种整数、float32/64）的具名类型，按底层类型处理。这包括 `type Rank int32`、具名类型的具名类型 `type Tier Rank`，以及别名 `type Power = int64`。`[]Rank`、`map[string]Rank` 会逐层展开。下面这些地方看底层类型：

- CSV 转 JSON：`type Element string` 字段里的 `42` 写成字符串 `"42"`。
- index 能不能建，以及索引的键。
- 客户端导出：C# 生成底层类型，不生成 `enum`。

服务端生成的 Go 照常用具名类型本身。主键、`<Type>By<Index>` 的参数、`Convert<Type>CSV` 的解析都写成带导入别名的 `meta0.Rank`。`ref` 字段的类型必须和目标主键是同一个类型，也就是同包同名。

别的包里的具名类型，以及底层不是内建标量的具名类型，不按底层处理。它们在 index 和客户端导出时报错并说明原因。服务端 JSON 转换对它们照旧按 JSON 原文解析。

#### 指针字段

指向标量的指针字段，例如 `*int32`、`*string`、`*Rank`、`*time.Duration`，在没有 `parser` 时，生成的 `Convert<Type>CSV`（横排和 layout=kv）取地址赋值。

空值的语义以生成步骤写出的 JSON 为准：

| CSV 里的情况 | JSON | Go 字段 |
| --- | --- | --- |
| 单元格为空 | 零值，例如 `"bonus": 0`，不是 null | 指向零值的指针 |
| 没有这一列，或 kv 表里没有这个 key | 没有这个键 | nil |

客户端导出用同一份 JSON，C# 的可空类型同样读成 `0` / null。同一份 CSV 经运行时转换和经 JSON 加载，得到逐字段相同的结果。

指向复合类型的指针（如 `*[]int32`）照旧按 JSON 原文解析，空单元格是 nil。

#### 客户端导出模型

`tablegen.ClientExport(metaDir, csvDir)` 返回客户端投影，`side=s` 的表和 `side:"s"` 的字段都不在里面。每张表包含：

| 内容 | 说明 |
| --- | --- |
| 名字 | 表名 |
| 种类 | table / object / kv |
| 字段 | Go 名、JSON 名、csv 名、类型、主键、title、kv 的 note、index、parser。类型里 schema 包的具名标量写成底层类型。带 parser 的字段在 JSON 里是 CSV 原文字符串 |
| 索引 | 这张表的索引 |
| 规则 | 和服务端 loader 同一份翻译 |
| JSON | 只含客户端字段。普通表是 `{"rows":[...]}`，object / kv 是单个对象 |
| 数据哈希 | 把 CRLF 统一成 LF 后的 sha256 |
| schema 哈希 | schema 的哈希 |
| 行数 | 数据行数 |

模型还有一个 `DataVersion`：表按表名排序，每张表写成 `表名 + "\x00" + 数据哈希 + "\n"`，拼接后取 sha256。表改名，版本号也会变。`ShortDataVersion()` 取前 12 位，`tablegen.DataVersion(tables)` 是同一个算法。

- 只改只给服务端的字段，导出内容和数据版本都不变。
- 同样的输入，模型逐字节相同。

导出目录、manifest、C# 代码和同步由 `client_export.config` 负责，见 [§2.2](#22-配置表导出给客户端client_exportconfig)。

## 10. attribute

attribute 生成器把一个 profile 结构体变成类型化的属性代码：属性 ID、setter、dirty mask 和派生属性公式。

```bash
roost add attribute Combat     # 开启 feature（project sync 写 doc.go 与 runtime.go）、写 profile 骨架并立即生成
roost generate                 # 改字段 / 公式之后
```

### 添加 profile

`roost add attribute <Profile>` 写 `game/modules/gameplay/attribute/<profile>.go`。这是业务文件，只建一次。

- 第一个 profile 带示例字段和 `_Power` 公式。
- 包里已经有 profile 时，新文件只留 `dirtyMask` 和 TODO，`index=` 取已有 profile 范围之后的值。
- 生成的 `Attr<Field>` 常量按字段名命名，所以同一个包里不同 profile 的字段不能同名。
- 同名 profile 再 add 会被拒绝。

如果是手改 `roost.yaml` 的 `features` 开启的 attribute，先运行 `roost project sync`。没有 `runtime.go` 时，`roost generate` 会报错并指出这一步。

### 声明 profile

```go
//roost:attribute index=1 max=64
type Combat struct {
    HP     int64 `attr:"hp"`
    Attack int64 `attr:"attack"`
    Power  int64 `attr:"power"`

    // 必须自带：每个生成的 setter 往这里 OR 自己的位。漏了会在生成期报错。
    dirtyMask uint64
}

// 下划线方法表示派生属性公式；参数名对应输入字段。
func (p *Combat) _Power(Attack int64, HP int64) int64 {
    return Attack*2 + HP/10
}
```

单独运行生成器时，目录和 `roost generate` 读的一致：

```bash
go run .../cmd/attribute@latest -dir ./game/modules/gameplay/attribute
```

属性统一以 `AttrValue`（int64）进出框架，所以字段只能是整数类型。`float32/float64`、`bool`、`string` 在生成期报错，因为 float 会被静默截断。小数用缩放整数表示，比如万分比。

其它约定：

- `max` 不超过 64，这是 dirty mask 的位数。
- `index+max-1` 不超过 65535，这是 AttrID 的范围。
- profile 结构体必须自带 `dirtyMask uint64`，漏了在生成期报错。
- 派生属性只能由公式写，`SetDirectAttr` 拒绝写它们。
- 派生公式出现环、未知字段或重复输出时，生成失败。

### 生成物与框架类型

生成器产出属性 ID/mask、metadata、类型化 setter、dirty mask、派生属性 Update、clone，以及包级访问器 `<Name>Of(Snapshot)` / `<Name>In(*Container, Selector)` / `<Name>Live(*Container, Selector)`。

框架部分在 `roost-core/gameplay/attribute`：`AttrID`、`AttrValue`、`Meta`、`Profile` 接口、`Selector`、`Snapshot`、`Container`。

启用 `attribute` feature 的工程会拿到一份由 codegen 管理的 `game/modules/gameplay/attribute/runtime.go`。它用别名把框架类型再导出成生成物使用的名字：`AttributeMeta`、`AttributeProfile`、`Snapshot`、`Container`、`Selector`。所以声明一个 profile 之后直接就能编译。

访问器是包级函数，而不是 `Snapshot` / `Container` 的方法。Go 不允许给外包类型定义方法，做成函数才能配合别名使用。

### 测试 runtime

`codegen/scripts/attribute-runtime.sh` 把脚手架的 runtime、真实 profile 和生成物放进一个临时模块，对着钉住的 core 编译并跑一遍。覆盖类型化 setter、dirty、公式、元数据、导入导出和快照隔离。

## 11. webroute

webroute 从函数上的 `//roost:web` 标记生成 HTTP 路由的注册代码，由 `web` Mod 监听。

### 从生成到 curl

```bash
roost add webroute ShopPrice          # 多个业务服务时加 -service <svc>
# 按 next 提示在服务 Init 里加一行：
#   if err := kitweb.RegisterRoutes(registry, &web.Service{}); err != nil { return err }
go run . game                          # 或 make run SERVICE=game
curl http://127.0.0.1:8080/shop_price  # web.addr，见 configs/service/config.game.yaml
```

### roost add webroute 做了什么

`roost add webroute <name>` 会：

- 写 `service/web/<name>.go`。这是业务文件，只建一次，内容是 `GET /<name>`、`body=raw`。
- 开启 `webroute` feature。`project sync` 写 `service/web/doc.go`，里面是路由收到的 `type Service struct{}`。依赖放在这个结构体里，在服务 Init 里构造。
- 给宿主服务装上 `web` Mod（`wiring/web`），并补上 `web:` 配置段。
- 立即生成 `webroute_gen.go`。

宿主服务按下面的顺序选：

1. `-service` 显式给出的服务。
2. 已经装了 `web` Mod 的服务。
3. 工程只有一个业务服务时，用这个服务。

框架托管服务不能挂业务路由。

服务 Init 归业务，生成器不改写它。没有服务调用 `RegisterRoutes`，或者调用了但服务没装 `web` Mod 时，doctor 的 `webroute:serve` 报 WARN。

也可以不用 `add webroute`，直接运行 `roost add mod web -service <svc>`。

### 配置 web Mod

缺省值就是 `httpserver.DefaultConfig`：

| 键 | 缺省 | 约束 / 说明 |
| --- | --- | --- |
| `web.enabled` | `true` | false 时路由照常登记，但不监听 |
| `web.addr` | `127.0.0.1:8080` | 监听地址。生产环境绑非回环地址时，必须同时写 `web.allow_public_addr: true`，和 ops 相同 |
| `web.allow_public_addr` | `false` | 生产环境允许 `web.addr` 不是回环地址。只在路由放在鉴权代理之后时写 true |
| `web.read_header_timeout` | `5s` | ≥ 100ms，且不能大于 `web.read_timeout`，否则它永远不会先到期 |
| `web.read_timeout` | `15s` | ≥ 100ms。读完整个请求的期限 |
| `web.write_timeout` | `15s` | ≥ 100ms。从读完请求头到写完响应的期限，包含业务处理时间 |
| `web.idle_timeout` | `60s` | ≥ 1s。keep-alive 连接的空闲期限 |
| `web.max_body_bytes` | `1048576` | 1～67108864（64 MiB）。请求体整段读进内存，超过回 413 |

写 0 或负数会被拒绝。httpserver 把非正值当作“取缺省”，这里拒绝，是为了不让 0 静默变成缺省值。

生成的开发配置里，`web.addr` 的端口按端口块派生：`8080 + services.<name>.port_block`。能带 web Mod 的服务不止一个，业务服务的 webroute 和托管 account 上的登录入口都会用到。新建工程里，game 模板的 account 是 8081。doctor 的端口块告警不查这个键。两个服务真的撞了端口时，由监听冲突检查报出来。

### 错误响应

路由返回的错误经 `webroute.WriteResult` 的缺省映射，按框架错误码（`errcode.ClientError`）回给客户端：

| 错误 | 状态码 | 响应体 |
| --- | --- | --- |
| 带码的错误：`errcode.Define` / `Wrap`，或下游服务经 `errcode.Remote` 带回的码 | 400 | `{"ok":false,"code":<码>,"reason":"<定义里的 message>"}`。被包装的原因不进响应体 |
| 没有码的错误 | 500 | `{"ok":false,"code":1,"reason":"server error"}`。原文只进服务端日志 `webroute: route failed with a server error`，带 `request_id` |

要别的错误映射用 `errors=`，要别的成功状态用 `status=`，见下面的“写路由”。

传输层错误不经映射：

| 情况 | 状态码 | 响应体 |
| --- | --- | --- |
| JSON 解码失败 | 400 | `{"ok":false,"error":"decode request"}` |
| 请求体超限 | 413 | `{"ok":false,"error":"request body too large"}` |
| handler panic | 500 | `{"ok":false,"error":"internal server error"}`。日志 `http server panic` 带 `route` 路由模板和原始 `path`，进程不受影响 |

路由级指标 `web.request.total{route,method,class}` 和 `web.request.duration{route,method}` 按路由模板计，见 [OBSERVABILITY](../../docs/operations/observability.md) 的“业务 HTTP 路由（wiring/web）”一节。5xx 另有一条带路由模板的 `web: request failed` Warn，可以和上面的错误日志按 `request_id` 对上。

### 生命周期与鉴权

- Start 只 bind。端口被占用时启动失败。
- 路由只能在 Service.Init 里登记。`service.started` 时冻结路由表并开始 Serve，之后再登记会报错。
- `service.stopping` 时调用 `http.Server.Shutdown`。Service.Shutdown 之后不会再有业务请求。

**web Mod 不做鉴权。** JSON 路由经 `headers=` 拿到声明的请求头，raw 路由可以自己读 `RawRequest.Header`，校验由业务做。对外暴露时，放在鉴权代理之后。

### 写路由

```go
//roost:web method=POST path=/gm/player body=json
func queryPlayer(ctx context.Context, svc *Service, req QueryRequest) (QueryResponse, error) {
    return QueryResponse{}, nil
}

//roost:web method=POST path=/webhook body=raw
func webhook(ctx context.Context, svc *Service, req webroute.RawRequest) (Ack, error) {
    return Ack{}, nil
}
```

标记语法：

```text
//roost:web method=GET|POST path=/<chi 模式> body=json|raw [headers=Header-Name:Field,...] [compress=gzip] [errors=<mapper>] [status=<2xx>|response]
```

| 选项 | 必填 | 含义 |
| --- | --- | --- |
| `method` | 是 | 只支持 `GET` / `POST` |
| `path` | 是 | 以 `/` 开头，chi 路由语法，生成期按 chi 校验 |
| `body` | 是 | `json`：解码一个 JSON 文档到请求类型；`raw`：请求参数必须是 `webroute.RawRequest`。`GET` 只能用 `raw` |
| `headers` | 否 | 只用于 `body=json`：把请求头绑定到请求结构的字段，见下 |
| `compress` | 否 | 只有 `gzip`：成功响应按客户端 `Accept-Encoding` 协商 gzip，见下 |
| `errors` | 否 | 路由包里一个 `webroute.ErrorMapper` 的名字：错误响应按它写，见下 |
| `status` | 否 | 成功状态：`2xx` 整数是固定值，`response` 由响应的 `HTTPSuccessStatus()` 决定，见下 |

#### headers=

`headers=` 是逗号分隔的 `头名:字段`，例如 `headers=X-Game-Sid:GameSID,X-Player-Id:PlayerID,Authorization:Token`。生成代码在 JSON 解码**之后**，按声明顺序写 `request.Field = r.Header.Get("Header-Name")`。所以：

- 头名不区分大小写。生成期按 `http.CanonicalHeaderKey` 规范化，`x-game-sid` 和 `X-Game-Sid` 是同一个头。
- 请求头优先，JSON 体里同名字段的值会被覆盖。头缺失时字段是空串。客户端没法经 JSON 体填这个字段，给字段写 `json:"-"` 更清楚。
- 同名头有多个值时取第一个（`Header.Get`）。值原样交给业务，不去空白，也不解析。
- 字段是请求结构上的一个 Go 标识符，可以是嵌入结构提升上来的字段。字段必须是 `string`。生成器不做类型检查，类型不对时，生成的 `webroute_gen.go` 在赋值那一行编译失败。

生成期拒绝这些写法：

- 没有冒号，或有多个冒号
- 空项
- 头名不是 RFC 9110 token
- 字段不是单个标识符，比如 `Session.Token`
- 同一个头写两次，包括大小写不同的写法
- 同一个字段写两次
- 用在 `body=raw` 上。raw 路由自己读 `request.Header`

#### compress=gzip

写了 `compress=gzip` 时，生成代码用 `webroute.WriteCompressedResult` 代替 `WriteResult`。

- 成功响应先完整编码成 JSON，和普通路由用同一个编码器。
- 客户端接受 gzip，且编码后不少于 `webroute.CompressMinBytes`（1024 字节）时，回 `Content-Encoding: gzip` 的压缩体；否则回明文。
- 错误响应（errcode 映射的 400 / 500）不压缩。
- 两种情况都带 `Vary: Accept-Encoding`。

“接受 gzip”按 RFC 9110 判定（`httpserver.AcceptsGzip`）：

- `gzip` / `x-gzip` 明确列出时，看它的 `q`。`q=0` 表示拒绝。
- 没列出时，看通配 `*` 的 `q`。
- 都没有，包括没带这个头时，回明文。
- `q` 写错按 0 处理。

不写 `compress=` 的路由行为不变，也不加 `Vary`。

#### errors=

`errors=<mapper>` 让错误响应不用框架的缺省映射（errcode → 400 / 500 加 `{"ok","code","reason"}`），改用路由包里声明的 `webroute.ErrorMapper`，可以是函数或变量。生成代码调用 `webroute.WriteResultWithMapper(…, <mapper>)`。和 `compress=gzip` 一起用时调用 `WriteCompressedResultWithMapper`，错误仍然不压缩，并带 `Vary`。

- 映射成 5xx 的错误，原文照样记进服务端日志。
- 值只能是本包的标识符，因为生成文件只 import `net/http` 和 webroute。要用别的包里的映射，在路由包里声明一行 `var routeErrors = otherpkg.DefaultErrorMapper`，再写 `errors=routeErrors`。
- 带点的名字、非标识符在生成期拒绝。类型不对时，生成文件编译失败。

它的用途是保持已有客户端的错误契约。

#### status=

- 不写时成功响应是 200。这时不看响应类型有没有 `HTTPSuccessStatus` 方法。
- `status=201` 这样的 2xx 整数是固定的成功状态。
- `status=response` 在 handler 没返回错误时调用 `webroute.SuccessStatus(200, response)`：响应实现了 `HTTPSuccessStatus() int` 且返回 200～299 时用它的返回值，例如排队中回 202；否则回 200。
- 非 2xx 整数和其它单词在生成期拒绝。

错误响应的状态只由错误映射决定。

```go
var routeErrors = otherpkg.DefaultErrorMapper // 已有的错误契约

//roost:web method=POST path=/ai-fusion/pets/combine body=json headers=X-Player-Id:PlayerID errors=routeErrors status=response
func combine(ctx context.Context, svc *Service, req CombineRequest) (CombineResponse, error) { ... }

func (r CombineResponse) HTTPSuccessStatus() int {
    if r.Pending {
        return http.StatusAccepted
    }
    return http.StatusOK
}
```

#### RawRequest

| 字段 | 说明 |
| --- | --- |
| `Path` | 请求路径 |
| `Method` | 请求方法 |
| `RemoteAddr` | 客户端地址 |
| `Header` | 请求头的副本 |
| `Query` | `url.Values`，是 `r.URL.Query()` 解析出的独立副本。同名多值按出现顺序保留，格式错误的键值对按标准库规则丢弃。没有查询串时是空 map |
| `Body` | 请求体的副本 |

更多例子：

```go
//roost:web method=POST path=/player/keepalive body=json headers=X-Game-Sid:GameSID,Authorization:Token
func keepAlive(ctx context.Context, svc *Service, req KeepAliveRequest) (KeepAliveResponse, error) { ... }

//roost:web method=GET path=/rank/info body=raw compress=gzip
func rankInfo(ctx context.Context, svc *Service, req webroute.RawRequest) (RankInfo, error) {
    season := req.Query.Get("season")
    ...
}
```

### 单独运行生成器

```bash
go run .../cmd/webroute@latest -dir ./service/web
```

生成 `(*Service).RegisterRoutes` 和包级的 `RegisterRoutes(reg, svc)`。`kitweb.RegisterRoutes` 按 `webroute.Module` 调用前者。

- JSON 模式只接受一个完整的 JSON 文档，解码失败统一返回 400，之后再绑定 `headers=`。
- raw 模式保留原始 body。
- 是否拒绝未知 JSON 字段，由 webroute 运行时包的 `DecodeJSON` 决定。
- 重复的 method/path、非法的 body mode 或 handler 签名，直接让生成失败。

## 12. errcode

定义错误码：

```go
var ErrItemNotFound = errcode.Define(100001, "item_not_found", "item not found")
```

导出错误码表：

```bash
go run .../cmd/errcode@latest -root . -out docs/generated/errcode.csv
```

生成器扫描整个仓库，导出编号、名称和消息。重复的 code / name，或者非常量的调用，会让生成失败。

### 码段

码段登记在 `infra/base/errcode/errcode.go` 的包注释里：

| 码段 | 归属 |
| --- | --- |
| `0` | OK |
| `1–999` | 框架段，只由 errcode 包分配。`1` 是 CodeInternal。`2` 是 CodeEntityNotFound：目标实体在权威里不存在，客户端应先登录 / 创角 |
| `100000–199999` | `roost.yaml ids.errcode` 的默认业务段。可以改，但下界必须大于 999，manifest 校验会拒绝重叠 |
| `5x0101–5x0199` | 内置 service 各占一段：directory 53、rank 54、match 55、account 56、global 57、chat 58、mail 59、platform 60、session 61、activity 62 |

### 分配 ID

```bash
roost id next errcode
roost id next -group game protocol
roost id check
roost id entity 9217029                          # 完整 EntityID ↔ 唯一号 / kind / category，见 §4
roost id reassign PlayerInventory                # 改清单里登记的伴生或手写实体的身份（Kind、分类位、Remote 位）；旧身份下的数据不迁移
```

## 13. servicerpc：接口先行的跨进程服务

servicerpc 从一个手写的 Go 接口生成跨进程调用的全部代码。调用方只依赖这个接口，本地实现和远端客户端都满足它。

```go
// mail/mail.go —— 唯一手写的跨进程契约
//
//go:generate go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/servicerpc -dir .
//
//roost:rpc service_type=mail capability=service.mail
type Mail interface {
	Send(ctx context.Context, req SendRequest) (envelope Envelope, err error)
	//roost:rpc affinity=queue.Key()
	List(ctx context.Context, playerID int64, cursor string, limit int) (page Page, err error)
}
```

### 标记与生成物

`//roost:rpc service_type=... capability=...` 打在手写的服务接口上。方法上可以另写 `//roost:rpc affinity=...` 或 `//roost:rpc route`。

生成器产出两个文件：

| 文件 | 内容 | 依赖 |
| --- | --- | --- |
| `<接口名小写>_rpc_gen.go` | 线上类型、handler 注册、类型化 `BusClient`、capability 包装与名字 | 只依赖框架运行时包 |
| `<接口名小写>_rpc_assembly_gen.go` | `Server`、`OwnerCapabilities`、`ClientMod` | 依赖 `wiring/` 的装配 |

- `-emit transport|assembly|all` 和 `-out` 让两半分开生成。
- `-dir` 可以是 import path。接口住在 `service/<领域>`、装配住在 `wiring/<领域>` 时用它。

调用方只查接口（`app.Lookup[mail.Mail]`），本地实现和远端客户端都满足它。传输层从接口本身生成，所以接口和传输层不会漂移。

### 拥有者与调用方

- 拥有者进程：`mods.RegisterAll(r, OwnerCapabilities(service)...)`，再加一个手写的 `func (s *Server) run(ctx context.Context) error`。
- 调用方进程：`mail.NewClientMod()`。

两者发布同一个 capability 名，所以同一个进程里放不下两份，registry 会拒绝第二个。这是有意的行为。

工程内的跨进程服务用 `roost add rpc`，见 [项目生成器](PROJECT_GENERATOR.zh-CN.md) 的“日常业务脚手架”一节。

### 托管框架服务的协作者骨架

托管框架服务的协作者骨架在 `services/<服务>/collaborators.go`。它只生成一次，缺省拒绝所有请求。

以 mail 为例，`Broadcast()` 缺省返回 `nil`，即拒绝 `AudienceBroadcast`。骨架的注释给出内置的“存一份 + 拉取合并”接法：

1. `Broadcast()` 返回 `mail.NewLazyBroadcast(mail.LazyBroadcastConfig{})`。owner Mod 会给它 `<mail.key_prefix>:bcast:` 下的 Redis 账本。
2. 登录端点调用一次 `Mail.PullBroadcasts(ctx, playerID, mail.BroadcastProfile{Scopes: …, RegisteredAtUnix: Role.CreatedAtUnix})`，公会变化时再调一次。
3. 业务条件写在 `LazyBroadcastConfig.Eligible`。
4. 撤回用 `Mail.RevokeBroadcast`。

game-demo 在进入游戏时这样调用，代码在 mailbox 与 enter 模块的联动 `game/controllers/mailbox_enter.go` 里。`Broadcast()` 仍返回 `nil` 时，这一步什么都不合并。语义见 [Service 指南](../../docs/services/domain-services.md) 的“Mail：发全服邮件”一节。

### 在 CI 里检查

`-check` 先跑全部拒绝规则，再生成并逐字节比对磁盘上的文件，有任何差异就非零退出。它会区分两种情况：

- 缺失：没人跑过生成器。
- 不一致：文件被改过，或者由另一个版本的生成器产出。

`-check` 不写文件。

### 拒绝规则

| 拒绝 | 为什么 |
| --- | --- |
| 未命名的参数 / 返回值 | 线上类型没有字段名可用 |
| `time.Duration` / `time.Time` | 纳秒整数抓包读不懂，非 Go 调用方造不出；校验递归进包内结构体 |
| 未导出字段 | 任何 codec 都会静默丢掉它，对面拿到不完整的值而不是报错 |
| 未导出类型、`any`、chan、func、嵌套超过 8 层 | 同上，或根本无法编码 |
| 首参不是 `context.Context` | 不接 ctx 的方法不做 I/O，没有理由是一次往返 |
| 包里没有 `ErrRequestInvalid` | 生成的 handler 需要一个带码的错误回答"这一帧读不懂"；用 `CodeInternal` 会把调用方的畸形请求报成服务端故障 |
| 结果导出后叫 `Code` / `Reason`（route 方法还有 `RedirectSid`），或两个参数 / 两个结果导出后同名（`id` / `Id`） | 响应结构体内嵌封套 `Code` / `Reason`，同名时 Go 能编译（外层遮住内嵌），但 msgpack 第一次编解码就报 `already has field=Code`，请求得不到答复 |
| `affinity=` 指向不存在的参数，或裸 key 不是 string | 亲和 key 在调用时从实参读；派生形式写 `affinity=x.Key()` |
| `route` / `route=<param>` 指向不存在的参数（只写 `route` 时找名为 `target` 的参数）、参数不是 `int64`，或与 `affinity=` 同时写 | 路由键是方法作用的已有实体的完整 Entity ID，kind 在 ID 里；按 owner 与按 key 哈希是两种互斥的选实例方式 |
| `shard=` | 槽位表已移除，报“已移除”并给出 `route` 写法；`shard=` 的参数是编码槽位的业务号，不能原样改成 `route=` |
| 工程 rpc 的某个方法标了 route，拥有它的服务却不托管任何 Remote 实体 kind（`roost generate` 检查；不标 route 的 rpc 不查） | 路由查找按 Redis 路由登记与持久所有权记录找 owner，只有 `//roost:entity remote=managed service=<owner>` 的 kind 有这两样 |
| 生成名与包内已有声明撞名 | 生成的那边不能动（`pkg.Server` 在每个服务里读法一致）；撞名的若是函数或常量，会在编译失败前先改掉整个包的含义 |
| 一个包里两个被标记的接口 | 生成文件在包级声明十几个固定名字；`app.Service` 每进程一个，两个被标记的接口应是两个包 |

### route 方法

`//roost:rpc route` 标在作用于已有实体的方法上。创建类的方法不标 route，照旧经队列组随机路由。

生成的客户端这样发送 route 方法：

1. 经框架的路由查找找到 owner：本进程缓存 → Redis 路由登记 → 持久所有权记录。都没有时答“实体不存在”。
2. 遇到“改投”（`errcode.CodeRedirect`，响应里的 `RedirectSid`）时改投一次。
3. 遇到 no responders 后重新查找一次。

生成的 handler 把服务实现返回的 `servicerpc.Redirect` 里的 owner 写进响应。

路由是方法级的策略。一个服务可以同时有 route 方法、`affinity=` 方法和不标的方法，各走各的路径。调用方用 `servicerpc.Classify` 把结果分成 OK / Rejected / Retryable / Unknown。

生成的代码形状：

- `BusClient` 多一个 `routes servicerpc.RouteResolver` 字段。
- 构造函数是 `NewBusClient(b, [discovery,] routes, serviceType, timeout, opts...)`。只有存在 `affinity=` 方法时才有 discovery 参数。
- route 方法经 `callRouted` → `CallRoutedChecked` 发送。
- 包里多出 `RouteMethods` 常量和 `RouteChecker` 接口。`RegisterHandlers` 要求服务实现 `CheckRoute`。route 方法的 handler 先调它，返回非 nil 时把答复和 `RedirectSid` 写进响应，不再调用实现。
- ClientMod 经 `wiring/remoteentity.RouteSource` 取路由查找，并 `OptionalDependsOn` remote_entity / remote_mirror。

## 14. 检查配置和格式

```bash
roost config check --service game
roost config check --all                      # 另外比较各服务之间（共享资源名、开发配置的监听端口）
roost config check --all --keys-only --json   # 只查键、不编译；机器可读输出
roost config enable player-tcp --service game
roost config disable player-tcp --service game
roost config check --service game --production \
  --file configs/service/config.game.prod.yaml
roost format check
```

### 打开和关闭玩家 TCP

`add transport tcp` 会把 `player_access.tcp` 的默认项补进开发配置和生产示例，其他 YAML 文本保持原样。

`enable` 只改 `enabled` 这一个值。鉴权还是默认拒绝的骨架时，它直接失败。

`disable` 随时可以用，用来安全停流。

### `config check` 检查什么

`check` 对每份配置文件依次做三件事：

1. 解析 YAML，要求有 `sid`。
2. 按声明检查键和值。用的声明和 doctor 的 `config-schema` 是同一份。框架段里出现没有任何声明的键会报错，这多半是拼错了，例如 `mongo.urii`。静态检查发现可疑键时，会编译一次工程，用业务服务自己的声明再复核一遍。
3. 键检查通过后，交给同一个编译出的进程跑 `--check-config`。这一步查跨键规则（`ValidateConfig`）和跨 Mod 规则（`app.ModConfigCrossChecker`），例如 `saga.start_effect_stream` 必须等于 `dataengine.effects.stream`。

第 3 步和 doctor 的 `config-check:<service>`、进程启动前的检查是同一处规则，三处结论相同。

工程编译不过时，第 3 步跑不了。命令会打印 `cross-mod rules NOT checked`，最后一行是 `config keys are valid (cross-mod rules not checked)`，加了 `--all` 时是 `config keys ok (cross-mod rules not checked)`，退出码 5。这时不会输出 `config is valid`。

`--file` 按文件名 `config.<service>[.<变体>].yaml` 认出是哪个服务。认不出时加 `--service`。

`roost.yaml` 读不出来时，检查直接失败。

### 检查生产配置

加 `--production` 后，值里含有 `CHANGE_ME`、`localhost`、`127.0.0.1` 或 `dev-` 的字符串会被拒绝，不分大小写。`ops.addr` 允许写回环地址。

### 设置业务时区

每个服务的开发配置和生产示例里都有 `time:` 段：

```yaml
time:
  business_timezone: UTC     # IANA 名，例如 Asia/Shanghai；缺省 UTC
  business_day_start: 00:00  # 每日重置时刻，业务时区的墙上时间 HH:MM；缺省 00:00
```

业务日、每日和每周重置、按日历划分的活动窗口都按这两个键计算。对应的 API 是 `app.BusinessCalendar(registry)` 和 `clock.BusinessDay` / `DayStart` / `NextDayStart`。它们不读机器的 `TZ` 或 `time.Local`。存储和协议里的时间仍然是绝对时刻。

生产上写游戏运营所在的时区，例如 `Asia/Shanghai`。

下面几种写法会被进程的 `--check-config` 拒绝，报错里会点出是哪个键。所以 `config check`、doctor 的 `config-check:<service>` 和启动前检查都会拒绝它们：

- 拼错的时区名。
- `Local`。
- 不是两位 `HH:MM` 格式的重置时刻。

两个键都标了 shared，`config check --all` 和 doctor 的 `config-across-services` 要求各服务取值相同。

生成的 `main.go` 导入了 `time/tzdata`，体积约 450 KB。这样在没有 zoneinfo 的 distroless 运行镜像里也能加载时区。`main.go` 归应用所有，sync 不会改它。手写的或旧工程的 `main.go` 要在这类镜像里运行，需要自己加上 `_ "time/tzdata"`，否则启动检查会报 `is not a time zone this process can load`。

### 只检查键

`--keys-only` 只做键检查，不编译工程，也不跑跨 Mod 规则。每份文件的结论行是 `config keys ok, cross-mod rules not checked (--keys-only): <file>`。

没有 Go 工具链的 CI 步骤，或者只改了键的场合，适合用它。

键检查发现可疑键时，`--keys-only` 也不会读业务声明来复核，问题列表末尾会注明这一点。

### 比较各服务的配置

`--all` 在逐个检查完文件之后，再比较各服务之间的配置。doctor 的 `config-across-services` 用的是同一个实现。比较规则来自配置声明上的 tag，生成器里没有另列一份。

| tag | 规则 | 当前带这个 tag 的键 |
| --- | --- | --- |
| `shared:"<资源名>"` | 同一资源名的键在全部服务里取值必须相同 | `nats.prefix`、`syncbus.prefix`、`etcd.service_prefix`、`dataengine.effects.stream` / `subject_prefix`（与 `saga.start_effect_stream` / `start_effect_prefix` 同组）、`saga.database` / `stream` / `subject_prefix`、`remote_entity.mongo.database` / `snapshot_l2_key_prefix`、`singleton.key_prefix`、业务时区 `time.business_timezone` / `time.business_day_start` |
| `unique:"<组名>"` | 开发配置集里各服务的取值必须两两不同 | `etcd.advertise_addr` |
| `listen:"<开关键>"` | 开关打开时，开发配置集里的监听地址不能冲突 | `ops.addr`（`ops.enabled`）、`web.addr`（`web.enabled`）、`player_access.tcp.addr`（`player_access.tcp.enabled`） |

`shared` 比较的是进程实际读到的值。写了就取写的值；没写取声明的缺省值；再没有，按 `follows` 取另一个键的值。例如 `saga.start_effect_stream` 不写时取 `dataengine.effects.stream`。比较按原样进行，只去掉首尾空白。

`etcd.advertise_addr` 不是监听地址。它写进服务注册，别的进程靠它连接本服务。两个服务写成同一个，请求会被送错地方。生成器按端口块号给它分配 `127.0.0.1:9000+N`，见[项目生成器](PROJECT_GENERATOR.zh-CN.md)里的“端口块”一节。没写也没有缺省值的不比较，生产示例也不比较。

`listen` 的比较规则：

- 开发配置集 `configs/service/config.<service>.yaml` 里的服务在同一台机器上运行。
- 两个监听地址端口相同、主机重叠，就算冲突。主机重叠是指主机相同，或者任一方是 `0.0.0.0` / `::`。
- 同一个服务内的两个地址也互相比较。
- 端口 0 不比较。
- Gate（`player_access.gate.addr`）、lobby（`lobby.listen`）、relay（`relay.listen`、`relay.ws_listen`）的监听地址标的是 `listen:"always"`，没有开关，总是参与比较。
- 生产示例每个服务一个容器，doctor 只比较它们的共享资源名。

开发配置里 `ops.addr` 或 `etcd.advertise_addr` 的端口和 `roost.yaml` 里 `services.<name>.port_block` 派生的 `9100+N` / `9000+N` 不一致时，命令只给警告，不影响退出码。警告列在 JSON 的 `cross_service.warnings` 里，文本输出在 `cross-service warnings` 下面。配置归应用所有，可以有意换端口。但 `deploy/dev/run.sh` 和 `second-game.sh` 是按块号找端口的。

### 读取 JSON 报告

`--json` 在 stdout 输出一份报告：

| 字段 | 含义 |
| --- | --- |
| `files[]` | 每份文件一项 |
| `files[].path` | 文件路径 |
| `files[].service` | 认出的服务名 |
| `files[].keys` | 键检查结论：`ok` / `failed` / `not_checked` |
| `files[].key_errors` | 键检查的问题列表 |
| `files[].keys_reason` | 键没按声明检查的原因 |
| `files[].cross_mod` | 跨 Mod 规则结论：`ok` / `failed` / `not_checked` |
| `files[].cross_mod_errors` | 进程 `--check-config` 报出的问题 |
| `files[].cross_mod_reason` | 跨 Mod 规则没查的原因：`keys_only` / `key_errors` / `not_a_service_config` / `project_does_not_compile: …` |
| `cross_service.checked` | 是否做了跨服务比较 |
| `cross_service.reason` | 没比较的原因 |
| `cross_service.services` | 参与比较的服务数 |
| `cross_service.errors` | 跨服务不一致的问题 |
| `cross_service.warnings` | 端口和端口块不一致的警告，不影响退出码 |
| `status` | `ok` / `key_errors` / `cross_mod_errors` / `cross_service_errors` / `not_fully_checked` |
| `exit_code` | 退出码 |

文本输出每份文件一行结论，有问题时逐条列出。退出码非零时，stderr 另有一行摘要。

### 退出码

| 退出码 | 含义 |
| --- | --- |
| 0 | 全部检查都跑了并通过。加 `--keys-only` 时：键检查和 `--all` 的跨服务检查通过，跨 Mod 规则按要求没查 |
| 1 | 命令本身没跑成：参数错误、`roost.yaml` 读不出来。和其他 roost 命令相同 |
| 2 | 键错误：YAML、sid、生产禁用值、值不符合声明、没有任何声明的键 |
| 3 | 跨 Mod 规则错误：编译出的进程 `--check-config` 拒绝 |
| 4 | 跨服务不一致，只在 `--all` 时比较 |
| 5 | 检查没有跑全，已跑的都通过：工程编译不过所以跨 Mod 规则没查，或者文件名认不出服务、键没按声明查 |

几类问题同时出现时，取最小的非零码。键错了，后面的结论就没有意义。

脚本请按退出码分支，不要匹配文本。结论行 `config is valid` 和 `config ok`（`--all` 时）会一直保留。

## 15. 独立生成器参数

| 命令 | 输入参数 | 输出参数 | 其它参数 |
| --- | --- | --- | --- |
| `dao` | `-def`（默认 `./db/def`） | `-out`（默认 `./db`）、`-pkg` | `-force` |
| `entity` | `-dir`（默认当前目录或 `GOFILE` 所在目录） | `-output`（默认每个 Entity 一个 wire 文件） | `-self-sync`、`-force` |
| `nest` | `-dir`（默认 `.`） | 按源文件生成 | `-sender`、`-force` |
| `protocol` | `-def`（默认 `./protocol/def`） | `-proto`、`-pb`、`-msgid`、`-bind`、`-handlers`、`-controllers`、`-csharp`、`-robot-protocol`、`-manifest` | `-reverse-proto`、`-reverse-out`、`-reverse-package`、`-force` |
| `cfggen` | `-meta`（默认 `./configs/schema/cfg.yaml`） | `-out`（默认 `./cfg`）、`-pkg` | `-groups` |
| `tablegen` | `-meta`（默认 `./configs/schema`） | `-out`、`-pkg`、`-csv-template`、`-json` | `-csv`、`-check`、`-force` |
| `attribute` | `-dir`（默认 `.`） | `-output` | `-force` |
| `webroute` | `-dir`（默认 `.`） | 按源目录生成 | `-force` |
| `errcode` | `-root`（默认 `.`） | `-out`（默认 `docs/generated/errcode.csv`） | 无 |
| `servicerpc` | `-dir`（目录或 import path，默认 `.`） | `-out`（默认 `-dir`） | `-emit`、`-runtime`、`-check` |

每个独立命令都可以加 `-h` 查看当前版本的默认值。

生产工程最好把这些参数写进 `roost.yaml`，然后用 `roost generate`。这样开发机和 CI 跑的是同一套参数。

## 16. 常见问题

| 现象 | 原因和处理 |
| --- | --- |
| entity 生成的代码访问 `dao.Tracker`，编译失败 | DAO 和 Entity 不是同一版生成器产出的。两者一起重新生成，当前模板调用的是 `DirtyTracker()` |
| `go mod tidy` 删掉了 skill | 新项目的 `internal/frameworkdeps/generated.go` 用类型别名把 skill module 固定在依赖里 |
| 生成后 CI 有 diff | 先运行 `roost generate`，确认没有手改生成文件。CI 里用 `--check` |
| 输出目录确定不了 package | 先在目录里放一个非生成的 `.go` 文件，或者用 `-pkg` |
| 标记没有生效 | 标记必须紧挨着目标声明，孤立的标记会报错。不要把标记放在生成文件里 |
| 直接改 DAO 字段编译不过 | 这是有意的保护。改用生成的 getter / mutator，不要为了兼容把存储字段重新导出 |
| 跨平台 golden 比较误报 | 比较前只统一 CRLF / LF，模板的其他内容完整比较 |

## 17. 日常开发流程

```bash
roost add entity player
roost add component profile --entity player
roost add dao player --entity player
roost add mod nest -service game
roost add handler rename_player --entity player --component profile
# 补全 DAO 字段、Component 方法和 Nest handler 的业务参数
roost generate
roost project doctor
make ci
git diff --check
```

代码生成只消除那些需要保持一致的样板代码，不代替领域建模。Entity 边界、事务 durability、Remote read level、Saga 补偿和协议兼容，仍然要由业务自己明确决定，并经过评审。

## 限制

### 项目生成与客户端导出

- `-services` 里写一个叫 gate 的服务不会得到 Gate 接线；要独立 Gate，用 `roost add gate`。
- `-recipe` 不能和 `game-demo` 模板一起用；配方不包含平台验证、角色号分配、匹配和胜负判定，这些要业务自己写。
- 手改 `roost.yaml` 增加 Mod 后，`roost project sync` 不会往服务配置里追加对应的顶层段；照 doctor `config-sections:<service>` 给出的文本手工追加。
- 有意删掉的配置段也会被 `config-sections:<service>` 报 WARN；可以忽略，或者留一个空段（如 `saga: {}`）消掉提示。
- 仍 require roost-skill、roost-service、roost-kit、roost-codegen 或 import 这些旧包路径的工程不能用 `roost project upgrade` 自动升级；按当前模板重新生成，或者手工迁移。
- 写在 `client_export.csharp.protoc` 的 protoc 路径会在读 `roost.yaml` 时报错；把它挪到 `client_export` 下的 `protoc`。
- 生成器不下载 protoc，也不安装 protoc-gen-es；导出 C# 或 TS 前，自己装好 protoc 31.1，导出 TS 还要装 node 22 以上和对应版本的 protoc-gen-es。
- 配置表导出只有 C#；`roost client sync --lang ts` 不能和 `--config-code-to` / `--config-data-to` 一起用。
- `roost client sync` 不生成 Unity 的 `.meta` 文件。
- 配置的数据版本没有运行时核对：登录时不核对，SDK 不比较，热更也不提示过期；需要的话由游戏自己比较 `ConfigTables.DataVersion`。

### 业务骨架

- `saga/<name>/steps.go` 里的 `StepsGroup` 是步骤 durable 的前缀，上线后改名会让留在旧 durable 上的命令没人处理；上线前定好名字。
- `-delivery reliable`（缺省）的 effect 消费者，durable（`<service>-<topic>`）上线后改名，新 durable 会从效果流开头读且没有回执，流上还在的 effect 会被再处理一遍；上线前定好名字。
- 生成 lifecycle 的 `Create` 不读存储，复用删过档的 ID 会在投影时版本冲突、进程 fail-stop；新实体只用 id-gen 发的 ID。
- self_sync 打开后，标了 sync 的字段默认全部对玩家本人可见；要裁剪字段时写自己的 packer 并在标记写 `subjectPacker=`。
- self_sync 下 DAO 没有 sync 字段时工程照常编译，但客户端收不到任何字段；看到 doctor 的 warn 或 generate 的 `warning:` 时给要推的字段加 sync。
- 生成进工程的 `TestSessionObserverHearsEveryActivatedSession` 不经过真实的 Gate 和 NATS；独立 Gate 部署下的 `SessionObserver` 行为要在真实部署里自己验证。
- Saga 容量数据只在单台 macOS 机器上测过，Linux 和跨机器部署要自己压测。
- PB 直连的 handler 返回 `nil, nil` 时，提交已经完成且不会撤销，客户端只收到内部错误，调用方不能盲目重试，handler 要保证总是返回响应或 error。
- Controller 手写层在提交之后处理响应失败不会回滚 Nest 的提交，需要回滚语义的校验要放进 Nest handler 的锁里做。
- endpoint 的端到端测试用的是内存模拟提交器，真实数据库下的行为要在你自己的环境里验收。

### 定时器与心跳

- 持久定时器不支持 `remote=managed` 的实体：驱动只索引本进程加载的实例，所有权迁移中的到期语义未定义。
- 持久定时器不支持 `noPersist=true` 的实体：期限不落库，加载后没有可以补触发的期限。
- 持久定时器不追帧，离线期间错过多个周期，加载后只触发一次，错过的周期要在回调里按 `Fire` 的字段自己补算。
- 每装一个心跳 Mod，驱动空转也会每 10ms 走一格，`shutdown.total_timeout` 多 3s 保底，只在有心跳实体的服务上装。
- 处于 Remote 共享模式的实体不能挂心跳，这类实体的周期逻辑要由业务自己驱动；Remote 托管实体的心跳只在当前拥有方跳。

### 业务模块

- `roost module` 没有卸载命令，模块装上后不能用命令移除。
- 模块安装时先执行的前置骨架命令（如 `roost add dao`、`roost add access player`）在后续步骤失败时不回退，重试前可以按 `plan` 的列表检查工程。
- 一个 DAO 最多 64 个顶层字段，第 65 个在生成期拒绝，装模块前留意主 DAO 剩余的字段数。
- `roost module verify` 的场景用内存模拟提交器，不连真实依赖，真实依赖下的行为要另外验证。

### DAO

- DAO 改名、删字段、改类型或 `persist` 改 `nopersist` 后，库里的旧键不再加载，下一次整文档写回就被删掉；改之前要么保留原 `store` 键，要么先离线迁移再提高 `schema=`。
- 生成的 `RestorePersisted` 只接受 `schema=` 声明的当前版本，不做在线迁移；改文档形状要先离线转换。
- 改 `dataengine.databases` 映射前要先停写、排空 WAL、迁移数据；WAL 里还有未投影记录时映射变了，进程会拒绝启动。
- 显式写的 `dataengine.wal.dir` 只能给一个进程用，第二个进程启动时报 `nestwal: directory is already locked`；同一份配置用 `--sid` 起多个进程时不要写它。
- DAO 字段形状按定义里写出的语法判定，底层是 slice / map 的命名类型（如 `type Tags []string` 再写 `map[K]Tags`）认不出，不受支持，要直接写出 slice / map 语法。
- 字节切片和切片值 map 的读取与遍历每次返回副本，每读或遍历一个值多一次分配；热路径上要注意这个开销。
- 无集合 DAO 定义在实体所在模块之外时，生成期判定不了，实体接线仍引用 `<Dao>Collection`，会在编译期失败；把 DAO 放进实体所在模块。

### 配置表与 attribute

- cfggen 不在 `roost generate` 里，要单独运行，而且输出目录不能和 tablegen 的 `configs/generated` 相同。
- tablegen 的 `ref` 数据只在运行时加载全部表时检查，CSV 转换和 `-check` 不查；引用错误要到加载或 reload 时才会被拒绝。
- 只给客户端的字段在服务端结构体里仍然存在，值恒为零值；服务端代码不要读它们。
- attribute 的字段只能是整数，小数要换成缩放整数（如万分比）。

### webroute

- web Mod 不做鉴权；对外暴露业务路由时，放在鉴权代理之后，由业务校验 `headers=` 或 `RawRequest.Header`。
- web 路由的请求体整段读进内存，上限 `web.max_body_bytes` 同时是每个在途请求的内存上限，最大 64 MiB；更大的上传不要走这里。
- `headers=` 绑定的字段生成器不做类型检查，字段不是 `string` 时生成的 `webroute_gen.go` 编译失败。

### 配置检查

- `config check` 不检查业务独有配置段的拼写，这部分要用 `roost project doctor` 查。
- 工程编译不过时，`config check` 跑不了跨 Mod 规则，退出码是 5；先让 `go build` 通过再重跑。
- `--keys-only` 不读业务服务自己的声明复核，业务自己声明的键可能被当成键错误报出来，退出码 2；需要准确结论时去掉 `--keys-only` 再跑。
- `--production` 只拦截占位值、本机地址和带 `dev-` 的开发值，代替不了基础设施拓扑探测和故障演练。
- 生产示例只比较共享资源名，各服务的 `etcd.advertise_addr` 写重了不会被查出来；部署时自己确认每个服务的地址不同。
