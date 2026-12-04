# 配置、数据表与代码热更

Roost 把运行时依赖的外部输入和在线变更拆成三条独立链路，各自的生效方式和边界完全不同：

| 类型 | 典型内容 | 加载与更新方式 |
| --- | --- | --- |
| **进程配置** | 监听地址、连接串、超时、容量、开关 | YAML 声明与多文件叠加，启动时校验并读入一次，修改需重启 |
| **数据表（`configdata`）** | 数值、掉落、商店价格、玩法规则表 | 由 JSON 构建不可变快照，运行中整体热重载与单级回滚 |
| **代码热更（`hotcode`）** | 紧急逻辑修复、公式替换 | 基于预注册补丁点与 Go `.so` 插件原子切换，仅限支持的 Unix 平台 |

想改连接池或网络端口，改进程配置并重启；想改数值或活动参数，改表生成 JSON 后热重载；需要线上紧急修逻辑，通过预埋的补丁点打热更。名词说明见[入门与术语](../getting-started/quickstart.md)，底层源码索引与回归测试见[配置与热更实现](../internals/07-config.md)。

## 1. 进程配置

### 声明即校验

每个 Mod 或 Service 用带 tag 的结构体声明配置键（路径、类型、默认值、是否必填、是否敏感及示例）。运行时解码、`--check-config` 启动检查、默认配置生成和 `roost doctor` 共用同一份声明，错误在启动阶段即拦截，不会静默落为零值：

- 未声明的多余键、类型或范围越界、缺少必填键，启动直接失败。
- 跨字段条件规则（例如“启用某开关时才必填某字段”）通过 `Validator` 表达。
- 跨 Mod 一致性校验（例如要求 saga 效果流与同进程 DataEngine 一致）通过实现 `app.ModConfigCrossChecker` 完成，App 在本服务全部声明校验通过后统一调用一次。

### 跨服务一致性与敏感值

单进程无法发现的工程级约束写在声明 tag 上，由 `roost config check --all` 和 `roost doctor` 跨服务核对：

| tag | 含义 |
| --- | --- |
| `shared:"<资源名>"` | 工程内各服务必须取同一值（如总线前缀、效果流、业务时区、saga 库） |
| `follows:"<键>"` | 未显式填写时继承目标键的值 |
| `listen:"<开关键>"` | 标记监听地址，校验开发环境内各服务端口不冲突 |

对于敏感配置：
- `secret:true` 在生产环境必填，且拒绝以 `dev-` 开头的开发凭据。
- `secret:optional` 允许留空，但填写后同样拦截 `dev-` 凭据。
- 日志与报错均脱敏处理，不输出敏感值；含凭据的文件不要提交进 Git。

### 多文件叠加（`config.includes`）

入口文件由 `--config` 指定（默认 `configs/service/config.<service>.yaml`），可通过 `config.includes` 按环境分层拆分：

```yaml
config:
  includes:
    - ../service/config.game.defaults.yaml   # 发布默认
    - config.game.local.yaml                 # 环境覆盖
    - config.game.instance.yaml              # 实例专属
```

叠加遵循统一实现（`internal/configfile`）：

- **覆盖顺序**：按 `includes` 顺序依次叠加，后者覆盖前者；入口文件自身优先级最高，命令行的 `server_type` 与 `--sid` 最终覆盖文件结果。
- **合并语义**：map 子表逐键深度合并；标量和列表整体替换，列表不拼接。由于叠加经过 viper 的 `AllSettings`，后层写 `~` 或 `{}` 无法删除前层已存在的键。
- **路径与层级**：相对路径相对于入口文件所在目录，与进程工作目录无关；仅支持一层引入，禁止嵌套 `includes`。
- **容错与环境变量**：键名不区分大小写；任一被引入文件缺失或格式非法即中止启动，并标出问题键源自哪个文件。`*_env` 键在叠加时视为普通字符串，由读取它的 Mod 在初始化时解析（见[Wiring 环境变量](../services/wiring.md#3-连接与凭据的环境变量_env)）。

启动前校验叠加视图（`roost add` 等修改配置的命令只写入入口文件）：

```sh
<服务二进制> --check-config     # 输出 config ok: <入口> (includes: …)
roost config check
```

启动日志中的 `config_includes` 会记录实际生效的文件链。

## 2. 数据表与在线热重载

### 注册来源与不可变快照

数据表由 `framework/configdata` 管理，单张表支持三种来源：手写 `TableDef`、带 `cfg` tag 的自动生成表、外部工具生成的表（一张表只能选一种，禁止重复注册）；非表结构可用 `ObjectDef` 或 `CustomDef`。

所有表在加载后组成一份不可变 `Snapshot`，包含版本号 `Version`、加载时间 `LoadedAt`、基于全部成员序列化字节计算的 SHA-256 `Hash` 以及逐成员摘要与行数。若自定义构建回调产出的对象全为未导出字段或无法直接 JSON 序列化，必须在构建回调中调用 `Snapshot.SetFingerprint(name, digest)` 显式提供摘要，否则校验阶段会直接拒绝，避免内容漂移被哈希漏检。

### 请求级版本隔离

运行中的请求绝不会看到“半新半旧”的配置：
- **异步消息**：在进入队列（准入）时即捕获并绑定当时的 `Snapshot`，排队期间发生重载不影响该消息执行。
- **同步调用**：整条调用链沿用发起请求绑定的快照版本。
- 只有重载完成之后新准入的请求才会读取新一代快照。

### 四阶段重载与回滚流程

无论是启动加载、在线重载还是回滚，`Store` 都按固定协议提交，任何阶段出错或监听者 panic（框架统一捕获转错）都会阻止坏数据上线：

```mermaid
flowchart LR
    B[1. Build<br/>读 config_data.dir 下 JSON<br/>解码、校验表规则与跨表引用<br/>生成快照与成员摘要] --> V[2. Validate<br/>串行调用 ReloadListener.Validate<br/>失败则直接中止]
    V --> P[3. BeforeApply<br/>依次准备监听者<br/>失败则逆序回滚已准备者]
    P --> A[4. 原子发布与 AfterApply<br/>切换 Store.current 与 fctx<br/>派发 lifecycle.PhaseConfigReload<br/>执行 AfterApply]
    A -->|成功| Done([更新 previous 为旧代<br/>记录观测指标])
    A -->|Emit 或 AfterApply 失败| Rev[切回旧快照<br/>逆序触发 RollbackReload]
```

关键细节：
- **表规则整体校验**：必填、唯一、范围、枚举、跨表引用在 Build 阶段检查，任一行违规即整体拒绝，错误精准指明表名、行号、字段与规则，旧快照继续服务。
- **监听者回滚语义**：`RollbackReload` 与 `BeforeApplyReload` 严格配对，仅对已成功通过 `BeforeApply` 的监听者按逆序触发；首次启动加载（无旧代）失败时不会触发回滚回调。带外部副作用的监听者需自行实现补偿。
- **`DryRun` 不阻塞紧急回滚**：试跑只构建候选快照并跑完 `Validate`，不持 `Store` 互斥锁，因此大表试跑不会卡住并发的紧急 `Rollback`（但会消耗一个候选版本号以防与已发布代撞号）。
- **单级回滚槽**：`Store` 仅保留最近一代作为 `previous`；执行一次回滚后 `previous` 会被清空，防止误操作二次回滚重新发布刚撤下的坏版本。
- **空重载仍递增版本号**：即便新旧内容完全一致，成功重载依然会分配新版本号，以保证依赖“每次重载都执行”的监听者（例如 `infra/base/featureflag` 借重载把 GM 临时改写恢复为表内值）正常工作。此时响应里 `changed` 为 `false`，日志打印 Warn（`no table changed`），指标记录 `unchanged`。判断内容是否变化应看 `changed`、`changes` 或 `hash`，不要比较版本号。

### 运维命令与观测指标

`wiring/configdata` Mod（配置键 `config_data.dir`，缺省 `configs/data`）在 `Provide` 阶段自动把三条命令注册到 App 的 `admin.Registry`，通过 ops 的 `/admin/execute` 调用（需开启 `ops.admin_enabled` 并携带 `X-Admin-Token`）：

| 命令 | 参数 | 作用 |
| --- | --- | --- |
| `configdata.reload` | `reason`、`dry_run`（可选） | 从 `config_data.dir` 重新加载并发布；`dry_run: true` 只校验并报告变化，不发布 |
| `configdata.rollback` | `reason`（可选） | 回退到上一代（仅保留一级） |
| `configdata.status` | 无 | 返回当前 `version`、`hash`、`loaded_at`、`dir` 及各表行数 |

调用示例：

```sh
# 1. 先试跑核对变化
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"configdata.reload","payload":{"reason":"shop price 25->99","dry_run":true}}'

# 2. 确认无误后正式发布
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"configdata.reload","payload":{"reason":"shop price 25->99"}}'
```

重载与回滚应答统一包含 `version`、`previous`、`hash`、`changed`、`changes`（新增、删除、变更表及前后行数）和 `reason`（缺省 `"admin"`，仅写日志不进指标标签）。

配套观测指标（详见[指标清单](../operations/observability.md#进程与配置表frameworkstatslogwiringconfigdata)）：
- `configdata.reload.total{result="ok|unchanged|failed"}`
- `configdata.rollback.total{trigger="operator|apply_failed"}`
- `configdata.version`（当前线上实际服务的版本号）

**高频注意点**：
- **改 CSV 后必须先生成 JSON**：重载只读 `config_data.dir` 下的 JSON 文件。改完 `configs/table` 里的 CSV 忘了跑 `roost generate` 时，重载仍会返回成功，但 `changed=false` 且 `message` 会提示先生成 JSON。
- **回滚功能开关的语义**：回滚恢复的是发布前实际生效的状态（包含 GM 在进程内临时改过的值），而非表内默认值。
- 表清单里的 `generated_at` 字段当前不填充，不要拿它判断数据更新时间。

## 3. 代码热更（`framework/hotcode`）

代码热更用于在不停服的前提下替换预埋的业务函数，适合紧急止损或公式热修，不用于日常功能发布。

### 补丁点与调用方式

1. **注册补丁点**：在启动初始化阶段向进程级注册表 `hotcode.Default` 注册具名函数，原始函数会被保留用于回退。

```go
hotcode.MustRegister("combat.damage_formula", defaultDamageFormula)
```

2. **解析调用**：业务代码通过泛型 `hotcode.Resolve[T](name, fallback)` 读取当前生效的实现。底层基于 `atomic.Pointer` 整代发布函数指针、`Meta` 与代际号，读路径无锁：

```go
fn := hotcode.Resolve("combat.damage_formula", defaultDamageFormula)
dmg := fn(attacker, defender)
```

如果注册时的函数签名与 `T` 仅差自定义类型名（如 `func(int) int` 与 `type F func(int) int`），`Resolve` 会自动转换；若签名确实不兼容，会回落到 `fallback` 并递增该点的 `ResolveMismatches` 计数（可在 `hotcode.list` 中排查）。

### 插件包规范与失败自动恢复

通过 Go 插件（`.so`）分发热更时，插件包必须导出符号 `PatchBundle`，并实现 `hotcode.Bundle` 接口（直接导出实现值或 `*hotcode.Bundle` 接口变量均可）：

```go
type Bundle interface {
    Meta() Meta
    Apply(*Registry) error
    Revert(*Registry) error
}
```

`hotcode.LoadPlugin(path)` 会检查路径非空且后缀为 `.so`，查找 `PatchBundle` 后经 `Default.ApplyBundle` 串行执行：
- 若 `Apply` 返回错误或发生 panic，`ApplyBundle` 会自动把本次调用期间已被改动的补丁点恢复为**加载前的那一代**（含函数指针、`Meta` 与 `Patched` 标记），不会错误地把此前已生效的旧补丁一起清空。
- 进程级 `ApplyBundle` 与 `hotcode.revert` 通过同一把互斥锁串行，防止并发回滚与插件加载交错破坏恢复快照。

### 运维命令与平台边界

`framework/hotcode` 不包含独立的 wiring Mod。需要通过 ops 运维入口操作热更的服务，应在启动装配时显式将命令注册到 App 的 `admin.Registry`（必须传入 `app.Lookup[*admin.Registry](r, mods.ModAdmin)`，不要使用包级默认注册表）：

```go
if err := hotcode.RegisterAdminCommands(adminReg); err != nil {
    return err
}
```

注册后可通过 `/admin/execute` 调用三条命令：

| 命令 | 参数 | 作用 |
| --- | --- | --- |
| `hotcode.list` | 无 | 列出全部补丁点（`Name`、`Type`、`Generation`、`Patched`、`Meta`、`ResolveMismatches`） |
| `hotcode.revert` | `{"name": "<补丁点名>"}` | 将指定补丁点回退到最初注册的原始函数 |
| `hotcode.load_plugin` | `{"path": "/abs/path/patch.so"}` | 打开并应用 `.so` 插件包，返回路径与 `meta` |

```sh
# 查看当前补丁点与是否生效
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"hotcode.list","payload":{}}'

# 加载热更插件
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"hotcode.load_plugin","payload":{"path":"/opt/roost/patches/damage_v2.so"}}'

# 回退单个补丁点
curl -s -H 'X-Admin-Token: <token>' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"hotcode.revert","payload":{"name":"combat.damage_formula"}}'
```

**平台与运行时边界**：
- **支持平台**：插件加载（`plugin.go`）构建标签为 `darwin || linux || freebsd`，仅这三个平台支持 `LoadPlugin`；Windows 等其他平台编译 `plugin_stub.go`，调用 `LoadPlugin` 会直接返回平台不支持错误（进程内代码直接调用 `Register`/`Replace`/`Revert`/`Resolve` 不受影响）。
- **编译一致性**：Go `plugin` 要求 `.so` 与宿主进程由完全相同的 Go 工具链版本、构建参数（含 `CGO_ENABLED=1`）及共同依赖版本编译，否则 `plugin.Open` 会在运行期拒绝加载。
- **无法卸载 `.so`**：Go 运行时不会从进程地址空间卸载已打开的插件。取消热更效果只能通过 `hotcode.revert` 或插件自身的 `Revert` 切回旧函数指针；彻底释放内存需重启进程。
