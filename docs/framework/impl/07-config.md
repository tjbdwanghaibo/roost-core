# 配置、数据表与热更：实现

这篇写给要改配置相关代码的人。它说明进程配置、配置文件叠加、数据表重载、功能开关和代码热更分别在哪里实现，以及改动时必须守住的约束。

服务器地址、连接超时是进程配置。怪物血量、掉落表是游戏数据。两者的加载和更新规则不同。第一次接入先读[使用篇](../guide/07-config.md)。准备改代码时，先读第 2、3 节的约束，再按第 4 节找源码。第 5 节的测试目录用来找已有用例，不用从头读完。

## 1. 涉及的包

| 包 | 负责 |
| --- | --- |
| `framework/configdata` | 数据表的不可变快照，加载、校验、重载、回滚，以及运维命令 |
| `framework/configdata/rules` | 表规则的声明和检查器，加载层与 tablegen 共用 |
| `infra/base/featureflag` | 功能开关 |
| `framework/hotcode` | 代码热更：替换点注册与插件加载 |
| `internal/configschema` | 服务配置的声明、检查、严格类型解析和配置文件生成 |
| `internal/configfile` | 服务配置文件的多文件叠加 |

## 2. 必须保持的契约

1. 配置的声明、运行时读取、生成和 doctor 用同一份来源。
2. 异步准入时捕获快照。同步调用链保持同一代数据。
3. 热更失败时恢复到此前真实生效的视图。敏感值不泄露。
4. 每次重载都说明各成员的变化，见下面“重载结果”。
5. 配置文件的多文件叠加只有一处实现，见下面“配置文件叠加”。
6. 运维命令只注册一处，见下面“运维命令”。

### 重载结果

`Snapshot` 在 finalize 时按成员记下内容摘要和表行数。摘要与 `Hash` 同源。`Compare` 比较两代快照。`ReloadWithChanges`、`RollbackWithChanges` 和 `ReloadOutcome.Changes` 都带着这份变化。

内容完全没变的重载**仍然发布新版本号**。监听者依赖每次重载都跑一遍，例如 featureflag 用重载恢复 GM 在进程内的临时覆盖。这种情况下：

- 日志以 Warn 级别写“no table changed”。
- configdata Mod 计一次 `configdata.reload.total{result="unchanged"}`。

### 配置文件叠加

`config.includes` 的叠加只在 `internal/configfile` 实现。规则见使用篇的“把配置拆成多个文件”一节。读服务配置文件的入口有三条，都经过这个包：

| 入口 | 调用 | 行为 |
| --- | --- | --- |
| App 的 `loadServiceConfig` | `configfile.Read` | 叠加结果放进 App 的 viper 文件层。缺省值和 `server_type` / `--sid` 的 `Set` 不受影响。入口文件缺失时返回 viper 的原始错误，开发启动照旧退回缺省值 |
| `app.LoadConfigFile`、`wiring/dataengine.LoadDatabaseMapFile` | `configfile.Load` | 规则与 App 启动时相同，读进一个新的 viper |
| codegen 的 `roost config check` 和 doctor，经 `readServiceConfig` | `configfile.ReadYAML` | 叠加结果渲染成 YAML。k8s Secret 示例原样读 |

实现要点：

- 入口没写 `config.includes` 时，三条路径的结果和没有叠加功能时逐字节相同。`Read` 直接调用 `ReadInConfig`，`ReadYAML` 返回文件原文。
- 叠加经过 viper 的 `AllSettings`，与 cube 相同。
- `Layers.Origins` 记录每个叶子键最后取值的文件。`Annotate` 给 App 的检查错误补来源，`Describe` 给 doctor 和 config check 的问题文本补来源。两者都按错误里的 `config: <键>` 查找。
- 新增读服务配置文件的入口，必须经过 `Read`、`Load`、`ReadYAML` 之一，不要另写叠加。

codegen 层因此会 import `internal/configfile`。根包的依赖边界测试把它列为共享例外，与 `internal/configschema`、`configdata/rules` 并列。`TestSharedConfigRulesStayALeaf` 保证它只依赖标准库和 viper / yaml.v3，不 import 本模块的任何包。

### 运维命令

wiring/configdata 的 Mod 在 Provide 时调用 `RegisterAdminCommands`，把命令挂到 App 的 admin 注册表。缺少 admin 能力时 Provide 失败。业务工程不用再手写重载命令。

| 命令 | 参数 | 作用 |
| --- | --- | --- |
| `configdata.reload` | `reason?`、`dry_run?` | 重新读取 `config_data.dir` 下的数据并发布。回答 `version`、`previous`、`hash`、`changed` 和 `changes`。`dry_run` 只构建和校验，不发布 |
| `configdata.rollback` | `reason?` | 回到上一代，回答同样的字段。只保留一级 |
| `configdata.status` | 无 | 当前版本、hash、加载时间、数据目录与各表行数 |

`reason` 写进日志，不进指标标签，空时为 `admin`。

## 3. 修改并发、失败与恢复逻辑

改之前，沿正式调用入口确认这几件事：

- 谁拥有这份状态。
- 锁或事务的作用域。
- 准入点和释放点。

明确拒绝、已经接纳、结果未知、持久确认、投影完成，这几种结果要分别给出错误和收尾责任。

改了公开类型、配置或线格式，要同时更新生成器、调用方和使用篇。否则同一个 tag 的实现和文档会出现两套契约。

修并发问题时，用可控的 barrier 或时钟构造出修复前的失败。不要靠 sleep 让测试碰巧通过。停机测试要检查在途回调和依赖释放。持久化测试要检查恢复后的数据和重复输入。

## 4. 源码定位

<details>
<summary>展开源码文件与类型目录</summary>

### configdata

| 源码 | 导出类型与内容 |
| --- | --- |
| [admin.go](../../../framework/configdata/admin.go) | `ReloadCommand`；`RegisterAdminCommands`（`configdata.reload` / `rollback` / `status`） |
| [auto.go](../../../framework/configdata/auto.go) | `AutoOption` |
| [changes.go](../../../framework/configdata/changes.go) | `MemberChange`、`Changes`；`Compare` |
| [configdata.go](../../../framework/configdata/configdata.go) | `Name`、`Snapshot`、`Table`、`BuildContext`、`IndexDef`、`TableDef`、`ObjectDef`、`CustomDef`、`Registry`、`ReloadEvent`、`ReloadListener`、`ReloadHook`、`Store`、`ReloadStage`、`ReloadOutcome`、`ReloadResult` |
| [doc.go](../../../framework/configdata/doc.go) | 包说明 |
| [external.go](../../../framework/configdata/external.go) | `ExternalOption` |
| [fieldrules.go](../../../framework/configdata/fieldrules.go) | `FieldRule`、`RuleError` |
| [keyspelling.go](../../../framework/configdata/keyspelling.go) | 数据文件键名的大小写拼写核对，没有导出类型 |

### configdata/rules

| 源码 | 导出类型 |
| --- | --- |
| [rules.go](../../../framework/configdata/rules/rules.go) | `Rule`、`Error` |

### featureflag

| 源码 | 导出类型 |
| --- | --- |
| [flags.go](../../../infra/base/featureflag/flags.go) | `Flag`、`Store` |

### hotcode

| 源码 | 导出类型 |
| --- | --- |
| [admin.go](../../../framework/hotcode/admin.go) | `RevertCommand`、`LoadPluginCommand` |
| [plugin.go](../../../framework/hotcode/plugin.go) | `Bundle` |
| [plugin_stub.go](../../../framework/hotcode/plugin_stub.go) | `Bundle` |
| [registry.go](../../../framework/hotcode/registry.go) | `Meta`、`PointInfo`、`Registry` |

### internal/configschema

| 源码 | 导出类型与内容 |
| --- | --- |
| [check.go](../../../internal/configschema/check.go) | `Source` |
| [guard.go](../../../internal/configschema/guard.go) | 声明与读取一致的源码守卫：`GoPackages`、`UndeclaredReads`、`UnreadFields` |
| [parse.go](../../../internal/configschema/parse.go) | 严格类型解析：`ParseBool`、`ParseDuration`、`ParseInt`、`ParseFloat`、`ParseString`、`ParseStrings` |
| [schema.go](../../../internal/configschema/schema.go) | `Kind`、`Key`、`Schema`、`Validator` |
| [yaml.go](../../../internal/configschema/yaml.go) | 生成配置文件：`Schema.StarterYAML`、`Schema.ReferenceYAML` |

### internal/configfile

| 源码 | 导出类型 |
| --- | --- |
| [configfile.go](../../../internal/configfile/configfile.go) | `Layers`；`Read`、`Load`、`ReadYAML`、`IncludesKey` |

</details>

## 5. 回归测试

下面列出各测试文件和其中的代表用例，方便你找到已有的回归入口。常用的 `-run` 筛选方向：`Test.*Config`、`Test.*Reload`、`Test.*Rollback`、`Test.*Secret`。结果以 go test 实际输出的 PASS / FAIL / SKIP 为准。需要真实资源、默认不启用的测试，跳过时不算通过。

<details>
<summary>展开测试目录</summary>

### configdata

- [auto_test.go](../../../framework/configdata/auto_test.go)：`TestRegisterAutoTableDerivesMappingFromTags`、`TestRegisterAutoTableRefValidation`、`TestRegisterAutoTableUserValidateRunsAfterRefs`、`TestRegisterAutoTableTagMistakesFailAtRegistration`、`TestInferTableName`，以及文件里的其他用例
- [admin_test.go](../../../framework/configdata/admin_test.go)：`TestAdminCommandsReloadReportChangesAndStatus`
- [configdata_test.go](../../../framework/configdata/configdata_test.go)：`TestReloadReportsWhichTablesChanged`、`TestStoreLoadReloadAndActiveSnapshot`、`TestReloadFailureKeepsOldSnapshot`、`TestDryRunBuildsSnapshotWithoutPublishing`、`TestRollbackRestoresPreviousPublishedSnapshot`、`TestReloadListenerRollbackKeepsOldSnapshot`，以及文件里的其他用例
- [reload_commit_test.go](../../../framework/configdata/reload_commit_test.go)：`TestFailedCommitDoesNotRollBackAnotherStorePublication`、`TestListenerPanicFailsReloadAndKeepsStateConsistent`、`TestBeforeApplyFailureRollsBackOnlyPreparedListeners`、`TestAfterApplyFailureRollsBackAllPreparedInReverse`、`TestFirstLoadFailureSkipsRollbackCallbacks`，以及文件里的其他用例

### configdata/rules

- [rules_test.go](../../../framework/configdata/rules/rules_test.go)：`TestCheckNamesTableRowKeyFieldAndRule`、`TestCheckObjectHasNoRowNumber`、`TestDocumentRefusesVanishingAndAmbiguousData`、`TestRuleValidateRejectsBadDeclarations`、`TestCheckKeysRejectsCaseVariants`，以及文件里的其他用例

### featureflag

- [flags_test.go](../../../infra/base/featureflag/flags_test.go)：`TestReplaceBumpsVersionWithData`、`TestReplaceVersionIsConsistentUnderConcurrentReads`、`TestSetAdvancesVersionAndSnapshotIsSorted`、`TestNilStoreAndDefaultStoreAreSafe`

### hotcode

- [admin_test.go](../../../framework/hotcode/admin_test.go)：`TestRegisterAdminCommandsTargetsInstanceRegistry`
- [plugin_guards_test.go](../../../framework/hotcode/plugin_guards_test.go)：`TestLoadPluginRefusesEmptyAndNonSharedObjectPaths`
- [plugin_stub_guards_test.go](../../../framework/hotcode/plugin_stub_guards_test.go)：`TestLoadPluginReportsUnsupportedPlatforms`
- [registry_test.go](../../../framework/hotcode/registry_test.go)：`TestRegistryReplaceResolveAndRevert`、`TestRegistryRejectsSignatureMismatch`、`TestRegistryRefusesNamelessNonFunctionAndDuplicatePoints`、`TestHotcodeEntryPointsRefuseMissingRegistryPathsAndPoints`、`TestConcurrentReplaceAndRevertLeaveAConsistentPoint`，以及文件里的其他用例

### hotcode/plugintest

- [plugin_load_test.go](../../../framework/hotcode/plugintest/plugin_load_test.go)：`TestMain`、`TestLoadPluginAcceptsABundleExportedAsAnInterfaceVariable`、`TestLoadPluginRollsBackAPartiallyAppliedBundle`
- [race_off_test.go](../../../framework/hotcode/plugintest/race_off_test.go)
- [race_on_test.go](../../../framework/hotcode/plugintest/race_on_test.go)

### internal/configschema

- [schema_test.go](../../../internal/configschema/schema_test.go)：`TestDecodeAppliesDefaultsAndReadsValues`、`TestDecodeReportsEveryBadKeyByName`、`TestDecodeRunsValidateConfigOnlyAfterDeclarationsPass`、`TestProductionSecrets`、`TestDataSchemaChecksLikeTheStruct`，以及文件里的其他用例

### internal/configfile

- [configfile_test.go](../../../internal/configfile/configfile_test.go)：`TestIncludesLayerInListedOrderAndTheEntryWins`、`TestIncludePathsResolveAgainstTheEntryDirectory`、`TestMapsMergeDeeplyListsAndScalarsReplace`、`TestNestedIncludesAreRejected`、`TestMissingOrMalformedIncludeNamesTheFileAndTheEntry`、`TestIncludesKeyIsNotInTheResult`，以及文件里的其他用例
- App 侧：[config_contract_test.go](../../../framework/app/config_contract_test.go) 的 `TestCheckConfigLayersTheEntryFilesIncludes`、`TestCheckConfigNamesTheIncludeAWrongValueCameFrom`、`TestConfigIncludesMissingFileFailsAndSidFlagStillWins`
- 工具侧：`wiring/dataengine` 的 `TestToolsReadTheSameDatabaseMapping`，codegen 的 `TestConfigCheckReadsTheEntryFilesIncludes`

</details>

## 6. 改完之后

- 跑受影响包的测试。
- 跨包的行为变化跑全仓测试。
- 涉及并发的，加跑 race。
- 涉及生成器的，确认重新生成没有漂移，并在正式的消费工程里验证。

没有新的测量，不要改容量承诺。性能结论以[性能报告](../../performance/README.md)为准。

## 7. 限制

- 内容完全没变的重载也会分配新版本号。要判断内容是否变化，看 `Changes` 和 `Snapshot.Hash`，不要看版本号。
- 重载读的是 `config_data.dir` 下的 JSON。只改了 CSV 时重载会报告“no table changed”，先运行 `roost generate` 再重载。
- `config.includes` 叠加里把值写成 `~` 或 `{}` 不起作用，删不掉前面文件里的键。原因是叠加经过 viper 的 `AllSettings`。
