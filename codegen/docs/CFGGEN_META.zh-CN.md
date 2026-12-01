# cfggen meta 文件参考

`cfggen` 是一条“meta 文件先行”的配置管线，可以看成简化版的 Luban。你只手写一个 YAML 文件来定义配置，Go 侧的行 struct、注册函数和类型化访问器都由它生成。运行时的原子热更、回滚、内容 hash 和请求内一致性由 roost-core 的 `configdata` 负责。

新增或修改配置表的结构时读这篇。只改数据时看“数据文件格式”和“修改配置”两节即可，不需要重新生成。

## 最短用法

先写 meta 文件：

```yaml
# configs/schema/cfg.yaml
package: cfg
beans:
  - name: DropItem
    fields:
      - { name: item_id, type: int32 }
      - { name: weight,  type: int32 }
tables:
  - name: monster
    key: id
    comment: 怪物表
    fields:
      - { name: id,       type: int32 }
      - { name: name,     type: string }
      - { name: scene_id, type: int32, index: true }
      - { name: drop_id,  type: int32, ref: drop, required: true }
      - { name: rewards,  type: "[]DropItem" }
  - name: drop
    key: id
    fields:
      - { name: id,    type: int32 }
      - { name: items, type: "[]DropItem" }
globals:
  - name: world
    fields:
      - { name: width,  type: int32 }
      - { name: height, type: int32 }
```

再生成代码：

```bash
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/cfggen \
  -meta ./configs/schema/cfg.yaml -out ./cfg [-pkg cfg] [-groups s]
```

最后在业务里接线并读取。接线只要一行，读取全部是强类型的：

```go
cfg.MustRegisterGeneratedConfigData(configdata.DefaultRegistry()) // 装配期调用一次

snap := configdata.ActiveSnapshot()          // handler 内：同一请求始终读同一个快照
monsters, _ := cfg.MonsterTableFrom(snap)    // 主键表
wolf, ok := monsters.Get(1)
pack := cfg.MonsterBySceneID(snap, 7)        // 二级索引
world, _ := cfg.WorldFrom(snap)              // 全局单例
```

可以运行的端到端示例在 [examples/configgen](../../examples/configgen)。

## 生成命令的参数

产物固定是 `<out>/cfg_gen.go` 一个文件。

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-meta` | `./configs/schema/cfg.yaml` | meta 文件路径 |
| `-out` | `./cfg` | 生成代码的输出目录 |
| `-pkg` | 空 | 生成的包名。不写时取 meta 的 `package`，两者都没有就取输出目录名 |
| `-groups` | 空 | 逗号分隔的导出组。不写时取 meta 的 `groups.target`，再没有就导出全部 |

## 编写 meta 文件

### 顶层结构

| 键 | 必填 | 说明 |
| --- | --- | --- |
| `package` | 否 | 生成的包名。`-pkg` 参数优先；两者都没写时取输出目录名 |
| `groups` | 否 | 导出分组声明：`names` 是允许出现的组名，`target` 是本次生成导出的组（`-groups` 参数优先）。见“按组导出客户端和服务器配置” |
| `beans` | 否 | 嵌套结构定义。表和全局的字段可以用 bean 或 `[]bean` |
| `tables` | 否 | 主键表。数据文件是**行数组**，按 `key` 建映射 |
| `globals` | 否 | **全局单例配置**，没有主键。数据文件是**单个 JSON 对象**，整个快照只有一份，适合世界尺寸、全局开关、公式常数 |

### 表和全局条目

| 键 | 适用 | 说明 |
| --- | --- | --- |
| `name` | 都 | snake_case，字符必须是合法 Go 标识符字符。决定表名、生成的类型名和数据文件默认名 |
| `key` | 仅 tables | 主键字段名，字段类型必须是整数或字符串。globals 写 `key` 会报错 |
| `file` | 都 | 数据文件名，默认 `<name>.json`。不接受绝对路径和 `..` |
| `comment` | 都 | 生成为类型注释。多行会折叠成一行 |
| `fields` | 都 | 字段列表。顺序就是 struct 字段的顺序 |
| `group` | 都 | 整个条目只属于这些组，可以写一个名字或一个列表。不在目标组里的表或全局不生成、不注册、没有访问器。不写表示属于所有组 |

### 字段

| 键 | 说明 |
| --- | --- |
| `name` | snake_case，字符必须是合法 Go 标识符字符。它也是 JSON 数据里的键名，数据里必须逐字照写，大小写敏感：写成 `Level` 而 meta 里是 `level`，加载和 reload 都会报 `case` 规则错误 |
| `type` | 见“类型” |
| `index` | 写 `true` 时建一个以字段名命名的二级索引。写字符串时用这个字符串作索引名，必须是合法标识符。写 `false` 或不写就不建索引。其他类型的值报错 |
| `skipempty` | 配合 `index` 使用：零值的行不进索引。比如 `scene_id=0` 表示“不限场景”时，可以避免零值桶过大 |
| `ref` | 引用另一张表的主键。字段类型必须和目标表 key 的类型完全一致，目标表必须在同一个 meta 里声明。每次 load 和 reload 都会检查非零值在目标表里存在；零值表示没有引用 |
| `required` | JSON 里必须有这个键，且不能是 null。它用来发现数据侧删了列或改了列名、导致整列悄悄变成零值的事故。可以单独使用；和 `ref` 一起用时，零值也必须是目标表的主键 |
| `unique` | 任意两行的值都不相同。缺这个键或值为 null 的行不参与比较 |
| `min` | 数值字段的下限，包含该值 |
| `enum` | 允许的取值列表，例如 `enum: [melee, ranged]`。适用于字符串、整数和 bool 字段。取值不能为空，不能含 `,` `|` `"` 和反引号 |
| `comment` | 生成为字段的行注释。多行会折叠 |
| `group` | 字段只属于这些组，例如 `group: c` 或 `group: [c, s]`。不在目标组里的字段从 struct 里去掉，它的索引访问器也一起去掉。不写表示属于所有组 |

tables 上的这些规则会生成到 `cfg` 标签里。configdata 把标签解析成 `configdata.FieldRule`，和 tablegen 用的是同一种规则，加载时由同一个检查器执行。

### 给全局配置加规则

globals 支持 `required`、`min` 和 `enum`：

```yaml
globals:
  - name: world
    fields:
      - { name: width, type: int32, required: true, min: 1 }
      - { name: mode,  type: string, enum: [pve, pvp] }
```

全局的规则不走 `cfg` 标签。对象注册路径不读这个标签，所以全局的 struct 不带规则标签。规则会生成为 `RegisterObject` 里 `ObjectDef.Rules` 的字面量。

检查分两次：

- 生成时，用 `rules.Rule.Validate` 检查规则声明本身，例如 `min` 必须是数字，`enum` 不能为空、不能重复。
- 每次 load 和 reload 时，configdata 用同一个检查器（`configdata/rules`）检查真实数据。

数据违反规则时，启动失败；reload 会被拒绝，旧快照继续生效。错误信息会写明配置名、字段和规则，例如 `table world field width: min: value 0 is below min=1`。

globals 上写 `unique`、`ref` 或 `index` 会直接报错。`unique` 不适用，是因为单个对象没有可以比较的行。bean 字段上写规则、`index` 或 `ref` 也会报错，不会被悄悄忽略。

## 按组导出客户端和服务器配置

一份 meta 可以同时描述客户端和服务器要的字段，服务器的 Go 绑定只生成自己那部分。用法和 Luban 的 `group` 属性、target 的 `groups` 一致。

```yaml
groups:
  names: [c, s]       # 允许出现的组名，拼错直接报错
  target: [s]         # 这份 Go 绑定默认导出的组；-groups c,s 可以覆盖
tables:
  - name: monster
    key: id
    fields:
      - { name: id,       type: int32 }                     # 没写 group，属于每个组
      - { name: hp,       type: int32,  group: s }          # 只给服务器
      - { name: model,    type: string, group: c }          # 只给客户端，服务器绑定里没有这个字段
      - { name: skin_id,  type: int32,  group: c, index: true }  # 索引访问器一起省掉
  - name: ui_layout
    key: id
    group: c                                                # 整张表不进服务器
    fields: [ { name: id, type: int32 }, { name: path, type: string } ]
```

规则如下：

- `groups.target` 为空、也没传 `-groups` 时导出全部，所以没有用分组的 meta 生成结果不受影响。
- 组名必须先在 `groups.names` 里声明。条目和字段的 `group`、`target`、`-groups` 里出现未声明的名字都会报错。
- 主键字段不能被排除。
- `ref` 指向的表也必须在目标组里。否则绑定会引用一张运行时永远不注册的表，每次加载都会失败。
- 一个 bean 或全局的字段全部被排除时报错。
- 有内容被排除时，生成结束会打印 `omitted N entries and M fields`，方便你确认少掉的字段是预期的。

服务器加载的数据文件里仍然会有客户端字段。默认的非 strict 模式会忽略未知键，没有问题。如果开了 `store.SetStrictJSON(true)`，导出数据的一侧也要按组过滤。Luban 的数据导出本来就按 target 过滤；自己写的导出脚本要照着做。

## 类型

- 标量：`int32` `int64` `uint32` `uint64` `float32` `float64` `string` `bool`
- 标量数组：`"[]int32"`、`"[]string"` 等，YAML 里要加引号
- bean：直接写 bean 名（如 `DropItem`），或写 `"[]DropItem"`

各个位置能用的类型：

| 位置 | 允许的类型 |
| --- | --- |
| `key` | 整数或字符串 |
| `index` | 字符串、整数或 bool。float 会被拒绝 |
| `ref` | 整数或字符串标量 |

bean 内部只能用标量、数组和其他 bean，不能带 `index` 或 `ref`。bean 沿非切片字段形成环会被拒绝；像 `children: "[]Node"` 这样通过切片自引用是允许的。

## 命名映射

| meta | 生成 |
| --- | --- |
| 表或全局 `monster` | 行类型 `MonsterCfg`，访问器 `MonsterTableFrom`（表）或 `WorldFrom` 这样的 `XxxFrom`（全局） |
| 字段 `scene_id` | struct 字段 `SceneID`。`id` 这个词固定大写为 `ID`。json tag 保持原名 |
| 索引 `scene_id`，或 `index: camp` | 访问器 `MonsterBySceneID(snap, sceneID int32) []MonsterCfg`，或 `MonsterByCamp(...)` |
| 字段名撞上 Go 关键字或保留名（`type`、`range`、`table`、`snap` 等） | 访问器参数名自动加后缀，如 `typeArg`。字段名本身照常可用 |
| bean 名 | 原样作为 Go 类型名。建议大写开头，方便别的包使用。必须是合法 Go 标识符，不能是关键字，不能遮蔽预声明标识符或生成用的保留名 |

所有生成的顶层标识符都会在生成时做全量冲突检查，包括类型名、访问器名和固定函数名。例如 `my_table` 和 `myTable`、表 `item` 和全局 `item_table`（派生出的名字都是 `ItemTableFrom`）、bean 和行类型重名，都会在生成时报错。

固定的保留名有 `RegisterGeneratedConfigData`、`MustRegisterGeneratedConfigData`、`RegisterConfigData` 和导入名 `configdata`。完整 schema 里有启用的非 string 索引时，`strconv` 也是保留名。`index: false` 不启用索引，不会因此引入 `strconv`。

发生冲突时，cfggen 在写文件之前返回错误，已有的生成文件不会被改动。修正 schema 后重新生成即可。

## 生成产物

`cfg_gen.go` 带 `// Code generated ... DO NOT EDIT.` 头，包含三部分：

1. **行、bean 和全局的 struct**，带 `json` tag。表的 struct 另带 `cfg` tag，可能的指令有 `key`、`index[=名][,skipempty]`、`ref=表`、`required`、`unique`、`min=n`、`enum=a|b`。表的运行时校验由这个 tag 驱动。
2. **注册函数** `RegisterGeneratedConfigData(r *configdata.Registry) error` 和它的 Must 变体。它对每张表调用 `RegisterAutoTable`，对每个全局调用 `RegisterObject`；有规则的全局带 `Rules: []configdata.FieldRule{...}`。另有一个无参的 `RegisterConfigData()`，注册到默认 registry。
3. **类型化访问器**：`XxxTableFrom(snap)`、`XxxFrom(snap)`，以及每个索引一个 `XxxByYyy(snap, 值)`。访问器把值转成字符串的规则和运行时索引完全一致。

## 校验在什么时候发生

校验分两层。

**生成时**，cfggen 当场拒绝 schema 错误：

- 未知的 YAML 键，通常是拼写错误
- 名字字符不合法、重名、转成 PascalCase 后冲突
- `key` 没有声明，或类型不合法
- `ref` 的目标表不存在，或类型和目标表的 key 不一致
- `index` 或 `ref` 用在不允许的类型上
- globals 带了 `key`、`index`、`ref` 或 `unique`
- 规则声明本身不合法，检查方法和运行时一样，都是 `rules.Rule.Validate`
- bean 沿非切片字段递归
- `file` 路径跳出数据目录

**加载时**，configdata 在每次 load 和 reload 时检查真实数据：

- `required` 的键缺失或为 null。这一项在原始 JSON 上检查，所以能区分“缺列”和“值为零”
- `unique`、`min`、`enum`
- `ref` 目标表存在且类型兼容。这是表级的前置检查，目标表为空也会拦下
- 每一行非零 `ref` 值都在目标表里；加了 `required` 时零值也检查
- JSON 是 `null` 或空文档时拒绝
- `rows`、`records`、`data` 几个包装键同时出现时拒绝

加载时的错误是 `*configdata.RuleError`，写明表、行、字段和规则。还可以用 `store.SetStrictJSON(true)` 拒绝数据里的未知字段，防止字段改名后悄悄变成零值。

任何一项校验失败，整次 reload 都会被拒绝，**旧快照继续生效**。

## 数据文件格式

- tables：行数组 `[{...},{...}]`，或包装形式 `{"rows":[...]}`。包装键也可以是 `records` 或 `data`，但只能出现一个。
- globals：单个 JSON 对象 `{...}`。
- 文件放在 configdata Store 的数据目录里，也就是 `wiring/configdata` Mod 的 `config_data.dir`，默认 `configs/data`。

## 修改配置

只改数据：

1. 改 JSON。
2. 热更。可以用运维命令 `configdata.reload`（经 ops 的 `/admin/execute` 调用），也可以调用 `Store.Reload`。

不需要重新生成。返回结果里的 `changed` 和 `changes` 说明哪些表真的变了。

改结构，比如加字段、加表、改索引：

1. 改 meta。
2. 跑 cfggen。
3. 提交 `cfg_gen.go`。
4. 改数据。
5. 热更。

建议在 CI 里重跑 cfggen，然后执行 `git diff --exit-code <out>/cfg_gen.go`，防止 meta 和生成产物对不上。

## 改用 Luban

cfggen 适合“JSON 数据 + 轻量 schema”的场景。`groups` 和 `group` 对应 Luban 的 `groups` 声明以及字段、表上的 `group` 属性，语义相同：不写表示属于所有组，target 决定导出哪些。迁到 Luban 时可以原样搬过去。

需要 Excel 一类的数据源、bean 继承和多态、path 或 range 校验时，直接用 Luban。Luban 负责定义、校验、导出和代码生成；它生成的 `Tables` 聚合通过 `configdata.RegisterExternalTables` 装进同一套运行时，热更、回滚和 hash 都照常可用，内容通过字节指纹计入 hash。真实的接入示例在 [examples/lubanreal](../../examples/lubanreal)。

## 限制

- JSON 数据里的键必须和 meta 的字段名大小写完全一致。写错大小写，加载和 reload 都会失败，要按 meta 里的写法改数据。
- 开了 `store.SetStrictJSON(true)` 时，数据文件里出现当前导出组没有的字段会被拒绝。导出数据时要按组过滤。
- 引用可选时只写 `ref`，零值表示没有引用。引用必填时再加 `required`；这时键缺失、值为 null、值为零且目标表里没有主键 0，都会被拒绝。
- 零值有业务含义的索引字段（如 `scene_id=0` 表示不限场景）不加 `skipempty` 时，所有零值行都会挤进 `"0"` 这个桶。
- 表名和全局名会各自派生类型名和访问器名。起名时避开 `xxx_table`、`xxx_from` 这类形态，否则会和派生名冲突，生成时报错。
- fan-out 出去的子 goroutine 不继承请求的快照。在 handler 里取一次快照（`snap := configdata.ActiveSnapshot()`），然后把 `snap` 显式传下去。
