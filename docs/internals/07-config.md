# 07 配置、数据表与热更

本篇覆盖两类生命周期截然不同的配置体系：**进程配置**（服务地址、超时、密钥等，启动期校验并冻结）与**业务数据/运行时热更**（策划数据表不可变快照 `configdata`、功能开关 `featureflag` 与 Go plugin 代码热补丁 `hotcode`）。日常接入见 [配置与热更使用指南](../core/config.md)。

## 1. 内部架构与边界划分

```mermaid
flowchart LR
  subgraph Startup["进程配置（启动期冻结）"]
    YAML["服务配置 YAML\n+ config.includes 叠加"] --> CF["internal/configfile\nRead / Load / ReadYAML"]
    CF --> CS["internal/configschema\n单一声明 + 严格解析 + 生产门禁"]
    CS --> App["App 启动校验\n& roost config check / doctor"]
  end

  subgraph Runtime["业务数据与热更（运行期原子切换）"]
    JSON["config_data.dir/*.json"] --> Rules["framework/configdata/rules\n列级规则（加载层与 tablegen 共用）"]
    Rules --> CD["framework/configdata.Store\n不可变 Snapshot + 两阶段重载/一级回滚"]
    CD -- "准入捕获快照\n同步链代际一致" --> Handler[业务 Handler / fctx]
    CD -. "重载触发监听" .-> FF["infra/base/featureflag\n版本化开关快照"]
    SO["Go Plugin (.so)\nPatchBundle"] --> HC["framework/hotcode.Registry\n原子 pointState 替换/回退"]
  end

  Admin["App Admin 注册表"] --> CD
  Admin --> HC
```

## 2. 关键设计不变量与并发/回滚约束

### 进程配置：单一真相源、多文件叠加与叶子包约束

1. **配置声明与读取同源**：各 Mod 通过 `internal/configschema` 声明配置键，App 运行时检查、`roost config check`、YAML 模板生成和 `doctor` 共用同一份声明，由 `guard.go`（`UndeclaredReads` / `UnreadFields`）防止代码读取未声明键，并拒绝生产环境弱密钥/明文泄露。
2. **多文件叠加唯一实现**：`config.includes` 的叠加只存在于 [internal/configfile/configfile.go](../../internal/configfile/configfile.go)，所有读取服务配置文件的入口都必须经过它：

| 读取入口 | 调用函数 | 行为与边界 |
| --- | --- | --- |
| App 启动 `loadServiceConfig` | `configfile.Read` | 叠加结果写入 App 的 viper 文件层，不破坏缺省值与 `server_type` / `--sid` 的 `Set`；入口缺失时原样返回 viper 错 |
| `app.LoadConfigFile` / `wiring/dataengine.LoadDatabaseMapFile` | `configfile.Load` | 读入新 viper，规则与 App 启动一致 |
| `roost config check` / `doctor` | `configfile.ReadYAML` | 叠加结果渲染为 YAML；无 `config.includes` 时返回原文逐字节一致 |

- **叠加限制**：拒绝嵌套 `config.includes`；`Layers.Origins` 记录每个叶子键来源文件以给检查错误补齐文件名；因经 viper `AllSettings` 合并，在子文件里写 `~` 或 `{}` **不能删除**前层文件已设置的键。
- **叶子包依赖门禁**：`codegen/` 仅被特许 import 三个叶子包：`framework/configdata/rules`、`internal/configschema`（纯标准库）和 `internal/configfile`（仅加 `viper` 与 `yaml.v3`），由根包 `TestSharedConfigRulesStayALeaf` 强制守卫。

### 业务数据表（`configdata`）：不可变快照与原子热更

- **调用链代际一致**：请求与异步任务在准入时捕获当前 `*Snapshot` 绑定到 `fctx`，同步调用链全程读取同一代不可变快照，不受并发热更干扰。
- **两阶段重载与逆序回滚**：`Store` 重载先完成解析、列规则校验、引用校验和键名大小写拼写核对（`dry_run` 在此返回）；发布时依次跑 `BeforeApply` → 原子切换活跃快照 → 跑 `AfterApply`。任一阶段返回错误或发生 panic，仅对已准备监听者逆序回滚并保持旧快照生效（首次加载失败不调回滚）。回滚仅保留上一代（一级回滚）。
- **无变化仍递增版本**：`Snapshot` 在 finalize 时记录各成员摘要与行数，`Compare` 输出 `Changes`。内容完全未变的重载**仍发布新版本号**（打 Warn 日志并计 `configdata.reload.total{result="unchanged"}`），确保监听者（如 `featureflag` 恢复 GM 进程内临时覆盖）每次重载都会执行。判断数据是否变化必须看 `Changes` / `Snapshot.Hash`，切勿只看版本号。
- **运维命令单一注册**：`wiring/configdata` 在 Mod `Provide` 时调用 `RegisterAdminCommands` 向 App admin 表注册以下三条命令（缺 admin 能力时 Provide 失败；只读 `config_data.dir` 下 JSON，改 CSV 须先 `roost generate`）：

| 运维命令 | 参数 | 行为 |
| --- | --- | --- |
| `configdata.reload` | `reason?`、`dry_run?` | 读取目录构建并发布（`dry_run` 只校验不发布），返回 `version`/`previous`/`hash`/`changed`/`changes` |
| `configdata.rollback` | `reason?` | 回退到上一代快照（仅一级），返回相同结构 |
| `configdata.status` | 无 | 返回当前版本、hash、加载时间、数据目录与各表行数 |

### 代码热更（`hotcode`）与功能开关（`featureflag`）

- **原子代际发布**：[framework/hotcode/registry.go](../../framework/hotcode/registry.go) 为每个补丁点维护不可变 `pointState`（函数指针、`Meta`、`Patched`、`Generation`），读路径一次原子 `Load` 取得同代完整视图，不与 `Replace`/`Revert` 撕裂。`Resolve[T]` 遇到签名不符回落原函数并递增 `ResolveMismatches` 告警。
- **Go Plugin 加载与部分失败回滚**：[framework/hotcode/plugin.go](../../framework/hotcode/plugin.go) 仅在 `darwin || linux || freebsd` 生效（其余平台由 [plugin_stub.go](../../framework/hotcode/plugin_stub.go) 明确报错）。只接受 `.so` 文件并查找 `PatchBundle` 符号（兼容值导出与 `Bundle` 接口变量 `*Bundle` 指针导出）。Go 运行时无法卸载 `.so`；`Bundle.Apply` 中途报错或 panic 时，`Registry.ApplyBundle` 会自动把已替换补丁点回退到加载前代际。
- **实例级 Admin 注册**：[framework/hotcode/admin.go](../../framework/hotcode/admin.go) 的 `RegisterAdminCommands`（`hotcode.list`、`hotcode.revert`、`hotcode.load_plugin`）必须注册到 `app.Lookup` 取得的实例 `*admin.Registry`，禁止误挂到包级默认表。
- **功能开关一致性**：[infra/base/featureflag/flags.go](../../infra/base/featureflag/flags.go) 维护原子递增版本号与有序快照，nil Store 安全退化，并发读写无竞态。

## 3. 核心源码地图

| 职责分组 | 关键包与入口文件 | 修改什么去这里 |
| --- | --- | --- |
| **数据表快照与热更** | [framework/configdata/configdata.go](../../framework/configdata/configdata.go)、[auto.go](../../framework/configdata/auto.go)、[changes.go](../../framework/configdata/changes.go)、[fieldrules.go](../../framework/configdata/fieldrules.go)、[keyspelling.go](../../framework/configdata/keyspelling.go)、[admin.go](../../framework/configdata/admin.go) | `Store`/`Snapshot` 不可变切换与监听回滚、标签推导与引用检查、变更摘要、键拼写校验与运维命令 |
| **共用表规则** | [framework/configdata/rules/rules.go](../../framework/configdata/rules/rules.go) | 列级/对象级校验规则（加载层与 `tablegen` 共用，仅依赖标准库） |
| **代码热更** | [framework/hotcode/registry.go](../../framework/hotcode/registry.go)、[plugin.go](../../framework/hotcode/plugin.go)、[plugin_stub.go](../../framework/hotcode/plugin_stub.go)、[admin.go](../../framework/hotcode/admin.go) | 补丁点注册/原子替换/回退、Go plugin 加载与 `Bundle` 失败回滚、运维命令 |
| **进程配置声明与叠加** | [internal/configschema/schema.go](../../internal/configschema/schema.go)、[parse.go](../../internal/configschema/parse.go)、[guard.go](../../internal/configschema/guard.go)、[yaml.go](../../internal/configschema/yaml.go)、[internal/configfile/configfile.go](../../internal/configfile/configfile.go) | 配置 schema 解析、生产密钥门禁、源码读键守卫、`config.includes` 多文件叠加 |
| **功能开关与装配** | [infra/base/featureflag/flags.go](../../infra/base/featureflag/flags.go)、[wiring/configdata/configdata.go](../../wiring/configdata/configdata.go) | 开关快照存储、ConfigData Mod 装配与指标/运维命令接线 |

## 4. 验证与回归测试入口

```bash
# 全量单测 + 竞态检测（覆盖快照热更/回滚、表规则、hotcode、功能开关、配置 schema 与 includes 叠加）
GOWORK=off go test -race -count=1 ./framework/configdata/... ./framework/hotcode/... ./infra/base/featureflag/... ./internal/configschema/... ./internal/configfile/... ./wiring/configdata/...

# 叶子包依赖边界守卫（确保 rules / configschema / configfile 不引入运行时依赖）
GOWORK=off go test -count=1 -run TestSharedConfigRulesStayALeaf .

# 跨 App 配置叠加与错误来源标注回归
GOWORK=off go test -race -count=1 -run 'Test.*Config' ./framework/app/
```

> `framework/hotcode/plugintest` 会编译真实 `.so` 测试 `Bundle` 加载与部分失败回滚，`-race` 下会自动按对应构建标签执行。
