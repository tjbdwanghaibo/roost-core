# Codegen 与工程工具：实现与维护

Codegen 根据业务定义生成重复的连接代码，让你少写 DAO、消息调用和协议注册这类样板。这一篇写给要修改生成器、项目模板或发版脚本的人：先讲必须守住的契约，再按生成器讲实现和对应的测试。

只想用生成器的话，读[设计与使用](../guide/12-codegen.md)。用户文档有[入口](../../../codegen/README.md)、[命令与标记参考](../../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)和[项目生成器](../../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)。后面的测试清单用来找已有用例，不需要从头读完。

## 1. 实现范围

本篇覆盖四个目录：`codegen`、`demo`、`robot`、`cmd/glsvet`。后面列出的文件和测试名都取自源码和测试声明，不含 testdata。列表里出现某个名字，只说明它在那里，不说明对应行为有测试覆盖。

## 2. 必须保持的契约

1. 生成物依赖的最低 core 版本是 `minimumVersions.Core`，值只写在这一处，每次提高的理由写在它的注释里。`.github/workflows/framework-compat.yml` 的 minimum lane 是它唯一的副本，`deploy_compose_test.go` 逐字比对两者。发布 manifest 必须和 tag 一致。
2. 所有阶段都成功后才发布到目标目录。文件带生成标记不等于生成器有权覆盖它。
3. 重复生成没有漂移。用真实 tag 消费时不使用本地 replace。

## 2A. 正式工程生成链路

[manifest.go](../../../codegen/internal/roost/manifest.go) 定义 `Manifest`、默认策略和 `minimumVersions`。运行时最低 Core 固定为 v1.26.0。`VersionSpec` 只有 `Core` 一个键；`kit`、`skill`、`service`、`codegen` 这几个已退役的键在解码前就按名字拒绝，报错里写明为什么退役。

[render.go](../../../codegen/internal/roost/render.go) 里的 `renderProject` 构建 `plannedFile` 集合。`renderBootstrap`、服务的 Mod 构造、配置段、Makefile 等都从同一份清单导出。render 只产出候选字节，不直接写进用户的目标目录。写入权限和“全部阶段成功后才发布”由项目事务流程控制。

DAO、Entity、Nest、Protocol、ServiceRPC 各有独立的解析和 golden 测试。模板里出现一段 Go 函数文本，不表示它是生成器运行时的函数。修改生成形状时，要验证生成物的行为，只断言某段字符串出现是不够的。

### 发版脚本

[pretag.sh](../../../scripts/pretag.sh) 按这个顺序检查：

1. 版本号格式，以及本地和远端都还没有这个 tag。
2. `go.mod` 没有 replace，工作树干净。
3. 跑 `go generate ./...` 后工作树仍然干净。
4. release manifest（`codegen/ci/framework-release.yaml`）写的是本次版本。
5. build、vet、tidy 检查和测试。

远端查询失败时脚本直接失败，不会当成“tag 不存在”继续。

[release.sh](../../../scripts/release.sh) 把发版串起来：写 release manifest、归档 CHANGELOG、调用 pretag，然后 push、打 tag，再做 tag 之后的消费验证。

最低版本和发布版本分开更新。只有加 `--min-core` 时，最低版本才随发布版本一起提高，脚本会同时改 `manifest.go` 和 minimum lane。只改文档的补丁版不要提高最低版本。`manifest.go` 的注释另有一条要求：提高最低版本要等那一版 tag 推上远端之后单独提交，因为 project sync 类测试会联网取最低版本，tag 还没推时 pretag 必然失败。

## 2B. 生成器共同实现

### 语法级解析

解析器基于 `go/ast`（`parser.ParseComments`），不引入 `go/types`。所以目标项目不必能编译，也不必下载依赖。

代价是拿不到跨包的类型信息：

- 嵌套 struct 只在同一个 def 目录里按名字递归发现，见 `internal/dao/parse.go` 的第三遍扫描。
- 字段分类靠语法形状，见 `classifyField`。

模板生成不了正确代码的形状（固定长度数组、`chan`、`*map[...]...`）在生成期就拒绝，不能留到下游变成编译错误。`format.Source` 只保证语法合法。

### 内容哈希幂等

所有生成器写文件都走 `internal/genutil.WriteIfChanged`。内容一致就不写，mtime 不变。

### 隔离提交

`roost generate`、`project sync` 和 `deps` 先把项目复制到同级的临时目录，跳过 `.git`、`bin`、`dist`、`log` 和生成器自己的临时目录。所有步骤和 `GOWORK=off go mod tidy` 都完成后，再一次性提交回项目。

提交计划会去重，并保存旧内容用于回滚。提交期间如果业务输入或目标文件被另一个进程改了，拒绝覆盖。

提交只认领生成器拥有的文件，规则在 `project.go` 的 `planStagedProjectCommit`：

- 带 `Code generated` 头的文件。
- 按目录归属、不带头的输出，由 `generate.go` 的 `isGeneratedData` 判断：`configs/data/*.json`、`configs/table_template/*.csv`、`docs/generated/`。
- 协议生成物。
- 第一次出现的 Controller 骨架。

**新增一种不带头的生成输出时，必须同时登记到 `isGeneratedData`。** 否则它在暂存树里写出来了，日志里也打印了路径，提交时却被丢掉。`configs/table_template` 就出过这个问题。

### --check 与 -force

| 选项 | 行为 |
| --- | --- |
| `--check` | 用同一套隔离机制跑全部生成器，然后对生成器拥有的文件做 SHA-256 快照比对：带 `Code generated` 头的文件，`configs/data/*.json`、`configs/table_template/*.csv`、`docs/generated/`，以及协议生成物、Controller 骨架和客户端导出。有差异时报 `generated files are stale: ...`。工作区不会被修改。比较前只把 CRLF 规范成 LF。 |
| `-force` | 单个生成器的 `-force` 跳过内容比较，无条件重写。`roost generate --force` 把它转发给每个支持它的生成器。 |

tablegen 是例外。它的输出规则是“已存在就拒绝覆盖”，所以编排层调 tablegen 时总是传 `-force`。`--check` 内部不传 force。

### golden 测试

`internal/genutil.AssertGolden` 加上各生成器的 `testdata/golden/`，把完整生成物锁成字节级基线。片段断言看不到的模板漂移，golden diff 一定看得到。

有意修改模板后，用 `-update` 刷新基线：

```sh
go test ./codegen/internal/dao -run TestGoldenGeneratedOutput -update
```

### 配置声明快照

生成器不导入运行时。Wiring Mod 的配置声明由 `wiring/internal/configschemagen` 快照成 [kitconfig_gen.go](../../../codegen/internal/roost/kitconfig_gen.go)。

修改 Wiring 的配置声明后：

1. 运行 `go generate ./codegen/internal/roost`。
2. 跑 `TestKitConfigSchemasMatchKitDeclarations` 和 `TestDoctorReadsBusinessDeclarationsFromTheProcess`。

漏了快照，配置检查就和运行时声明对不上，doctor 还会把新增的框架字段误算成业务字段。只测 Wiring 包，或者改业务字段数量的断言，都只会把漂移盖住。

### 跨服务配置规则

跨服务的规则写在配置声明上，不在生成器里另列键名。[config_across_services.go](../../../codegen/internal/roost/config_across_services.go) 的 `checkConfigAcrossServices` 按 `configschema.Key` 的 `Shared`、`Follows`、`Listen` 比较各服务的配置。它们对应声明 tag `shared`、`follows`、`listen`，随快照进入 `kitconfig_gen.go`。

`roost config check --all`（[config_check.go](../../../codegen/internal/roost/config_check.go)）和 doctor 的 `config-across-services` 共用这个检查。`config check` 支持 `--json` 报告，退出码如下：

| 退出码 | 含义 |
| --- | --- |
| 0 | 全部通过 |
| 1 | 命令没跑成（参数或 `roost.yaml` 有问题） |
| 2 | 键错误 |
| 3 | 跨 Mod 规则错误 |
| 4 | 跨服务不一致 |
| 5 | 检查没跑全，已跑的都通过：工程编译不过，所以跨 Mod 规则没查；或文件名不是 `config.<service>[.<变体>].yaml`，键没按声明查 |

几种情况同时出现时，取最小的非零码。

### 服务配置段

服务实际注册哪些 Mod、配置里该有哪些段，各只有一处规则：

| 问题 | 唯一出处 |
| --- | --- |
| 服务实际注册的 Mod | [render.go](../../../codegen/internal/roost/render.go) 的 `serviceConfigMods`：共享 Mod 加 `effectiveServiceMods`，按依赖解析 |
| 这些 Mod 写进配置的段 | `serviceConfigSections` |
| 文件里有没有某一段 | `missingConfigBlocks`，看行首的 `<key>:` |
| Secret 示例里内嵌配置的位置 | `kubernetesSecretEmbeddedConfig` |

`renderServiceConfig`（新工程）、`appendModConfigSections`（`add` 让服务多出 Mod 时）和 doctor 的只读检查 `config-sections:<service>`（[config_schema_doctor.go](../../../codegen/internal/roost/config_schema_doctor.go) 的 `checkConfigSections`）都用这几处。要新增“生成器给某类服务写某段”的规则，改这里，不要在 doctor 里另写一份。

相关测试：`TestDoctorNamesTheConfigSectionsAManifestAddedModLacks`、`TestFreshlyGeneratedConfigsHaveEveryModSection`。

### 服务包名

`internal/service/<name>/` 里的业务文件（`service.go`、`managers.go`、`collaborators.go`）和生成文件（`framework_clients_gen.go`）必须用同一个包名。

[service_package.go](../../../codegen/internal/roost/service_package.go) 的 `withServicePackages(root)` 在每次 render 之前（sync、diff、generate 的提交计划）读出目录里现有的包名，优先取不带生成头的业务文件。目录还不存在时用 `defaultServicePackage`：去掉 `_` 和 `-`，转成全小写，碰上 Go 关键字就加后缀 `service`。

所以新工程是 `package game`。老工程的 `package Game` 保持原样、不会被改写，也不会出现两个包名。

相关测试：`TestServicePackageNamesAreLowercaseAndFollowAnExistingProject`。

### 生成工程的目录

下面这些目录规则只对新生成的工程生效。

- 托管框架服务的手写文件放在 `services/<服务>/`（`Manifest.serviceDir`），bootstrap 按这个路径 import。模块的 `runtime.package` 在 `services/<服务>/` 下时，必须写 `runtime.framework`，而且服务要对得上。
- game 服务是玩家接入所在、或唯一跑 Nest 的业务服务（`gameManagersService`）。它的 manager 登记点是 `game/managers/managers.go`。如果服务目录里已经有 `managers.go`，沿用旧位置。
- 业务模块清单里的 `managers: [<构造函数>]` 是不在 `runtime:` 里的后台循环。安装器把它们加到 `game/managers/managers.go` 里 `Managers()` 返回的列表末尾，实现在 [module_managers.go](../../../codegen/internal/roost/module_managers.go) 的 `appendManagerRegistrations`：只认 `return []app.IManager{...}` 这一种写法，认不出时拒绝安装，并说明要手工加哪一行。已有同名调用就不再加，只改这一个列表。登记点不在 `game/managers` 的旧工程，安装带 `managers` 的模块会被拒绝。相关测试：`TestModuleManagersAreAppendedToTheManagerList`。
- 有的后台循环必须跑在模块声明的另一个业务服务里，比如 activity_world、activity_alliance 的恢复扫描。这时写 `services.<服务>.managers`。代码同样放在 `game/managers`，安装器把 `gamemanagers.<名字>()` 加进那个服务的 `internal/service/<服务>/managers.go` 并补上 import。文件还不存在时，先按 `renderServiceManagers` 建出来，这一步也在模块安装的回滚范围内。`roost.yaml` 里记为 `service_managers`。那个服务的 Mods 必须带 manager。相关测试：`TestServiceManagersAreQualifiedAndImported`、`TestModuleActivityGenerated`。
- 协议登记在接入层的 `internal/access/player/protocols_gen.go`，由协议生成器的 `-handlers <文件>` 写出。派发层是 core 的 `infra/network/playeraccess`。
- 实体生成器给每个实体包写 `lifecycle_gen.go`，它是 core 泛型 `wiring/entitylifecycle` 的具名入口。包里只有一个实体时用短名 `LifecycleFromRegistry`。`roost add lifecycle` 已经去掉。

### 功能包放在 game/modules/

这条规则只对新生成的工程生效。工程的 `game/` 下只有七个固定的框架层和 `game/modules/`：

`components`、`controllers`、`entities`、`event`、`handler`、`managers`、`view`

模块自带的包，以及生成器的功能目录（`add_skill.go`、`add_effect.go`、`add_heartbeat.go` 的 `heartbeatDriverDir`、`add_attribute.go` 的 `attributeDir`），都放在 `game/modules/<包>/`。包名不变，只是路径多了一层，import 关系不变。

规则在 [module_spec.go](../../../codegen/internal/roost/module_spec.go) 的 `validateModuleGamePath` 里声明一次。加载清单时检查每个模板和联动文件的落点，这些情况会被拒绝：

- 直接放在 `game/` 或 `game/modules/` 下。
- 既不在框架层，也不在 `game/modules/<包>/` 下。

`runtime.package` 必须在 `game/modules/` 或 `services/<服务>/` 下。模块门禁 `scripts/test-modules-generated.sh` 在装了全部模块的工程上再查一遍目录。

### game/controllers 与 game/event

这两条规则只对新生成的工程生效。

`game/controllers/` 是一个包，不按分组建子目录。协议生成器（[protocol/controllers.go](../../../codegen/internal/protocol/controllers.go)）的行为：

- 每次整份覆盖生成 `controller.go`。它包含 `Controller{registry, nestClient}`、`FromRegistry`、`NestClient()`、`Registry()`，推送辅助 `PlayerTCPCapability`、`PlayerPusher`、`LookupPlayerTransport`、`PushToPlayer`，以及按模块名懒建状态的 `moduleState`。现有的 `controller.go` 不是生成的，就拒绝。
- `handler=<分组>` 缺少的 `Handle*` 存根追加到 `<分组>.go` 末尾，由 `AppendGoDecls` 完成：原有字节不动，缺的 import 作为一个新块插在最后一个 import 之后。文件不存在就新建，带骨架标记。方法在包里任何一个文件中出现都算已有。
- 全包检查只做一次（`scanControllersPackage`）：包名一致，`Controller` 和 `FromRegistry` 只在 `controller.go` 声明，方法不重复，没有子目录。
- 协议登记 `protocols_gen.go` 在 `RegisterPlayerProtocols` 里只构造一次 `controllers.FromRegistry`，各分组的 `Register<分组>PlayerProtocolsWith` 收同一个 Controller。

模块原来在 `FromRegistry` 里做的启动期依赖检查，现在在 `init` 里经 `requireAtStart` 登记。生成的 `RegisterPlayerProtocols` 在 `FromRegistry` 之后调用 `Controller.CheckAtStart` 执行这些检查，缺依赖时进程起不来。

`roost add endpoint`（[add_workflow.go](../../../codegen/internal/roost/add_workflow.go)）用同一套规则：

- 手写入口追加到 `<--handler>.go`。
- 协议占位就地替换（`ReplaceControllerMethod`），只给占位用的 `fmt` import 一起去掉。
- 自动转交写在 `game/controllers/<协议>_endpoint_gen.go`。

`roost add module` 已删除。分组文件由协议存根和 endpoint 按需新建，单独建空分组文件没有用处，还容易和安装业务模块的 `roost module add` 混淆。输入它会报错，并指向这两条路。

project sync 的暂存提交对业务文件只多认一种改动：恰好是协议生成器追加存根的结果（`IsControllerStubAppend`）。别的业务文件改动照旧不带回。

安装器（`validateModuleGamePath`）对这两层的限制：

- 模块在 `game/controllers/` 下只能放 `<模块>.go`、联动文件 `<模块>_<对方模块>.go`，以及它们各自的 `_test.go` 和 `<模块>_integration_test.go`。子目录拒绝。
- `game/event/` 下只能放模块自己的 `game/event/<模块>.go`，联动文件不能放。它只能 import 标准库和 `{{MODULE}}/db`（`validateModuleEventImports`）。

相关测试：`TestControllerStubsAppendToTheGroupFile`、`TestControllerPackageChecksRunOnceForTheWholePackage`、`TestReplaceControllerMethodTakesOverOnlyThePlaceholder`、`TestStagedCommitCarriesControllerStubAppendsOnly`、`TestModuleSpecControllersAndEventLayout`、`TestEndpointGenerationRefusesPerGroupSubdirectories`。

### game/view

实体生成器（`codegen/internal/entity/view.go`）处理 `<模块>/game/entities/` 下的实体：

1. 读 `game/view/*.go` 里的 `<X>Holder`，取其中的访问器：方法名等于 `X`、不带参数、返回 view 里的类型。
2. 实体挂载的每个非冷组件 X，在 wire 里生成一个返回 view 接口的访问器。
3. 写 `game/view/entity_<snake>.go`，定义 `<E>Entity`：嵌入 `entity.IThreadSafeEntity`、DAO getter 和这些 Holder。

只有扫描范围是整个 `game/` 或 `game/entities/` 时，才删除不再对应实体的生成文件。组件接口文件 `component_<功能>.go` 由模块带来，不由生成器生成。

### view 窄接口、宿主方法与组件包

`<X>Holder` 里方法名等于 `X`、返回 view 类型的是访问器，其余方法是**宿主方法**，即组件要求实体提供的东西。生成器（[view_host.go](../../../codegen/internal/entity/view_host.go)）做三件事：

- 在 `game/view/holder_entities_gen.go` 里给每个 Holder 写一个窄接口 `I<X>Entity{ IThreadSafeEntity; <X>Holder }`。和手写类型重名时报错。
- 能纯 DAO 交接的宿主方法写进 `<实体>_gen_wire.go`。字段的匹配顺序：同类型字段先认同名；结构体再认“组件名 + 字段名”，再按类型找唯一字段；基础类型只认完全同名。有歧义或找不到的留给手写。
- 接线末尾生成 `var _ view.<E>Entity = (*E)(nil)`，上方注释列出要手写的方法。实体漏写宿主方法时编译失败。

`comp` 标签可以带包名，比如 `comp:"bag.CompTypeBag"`。生成器据此解析出组件包和类型的导入路径，`<X>Comp()` 一律返回字段的具体类型。

模块清单的 `component_package`（[module_spec.go](../../../codegen/internal/roost/module_spec.go)）让安装器按这种写法挂字段。组件包在本模块里时，本模块分配类型号。挂 `requires` 里别的模块的组件包时不分配，同一组件始终是同一个号。

Nest 生成器（`codegen/internal/nest/owner.go`）按 view 类型解析 handler 的归属：

- `view.<E>Entity` 对应实体 E。
- `view.I<X>Entity` 按嵌入了这个 Holder 的全部 `<E>Entity` 解析。归属不一致时要求写 `target=<实体>`。

endpoint 用同一规则。`add handler` 和 `add saga -native` 生成的骨架，在 view 里有对应 Holder 时收 `view.I<X>Entity`。

### roost add component

[add_entity.go](../../../codegen/internal/roost/add_entity.go) 的 `addEntityComponent` 按组件包写法生成：

- `game/components/<包>/<包>.go`，由 `renderComponentPackage` 渲染：`//roost:component` 和 `CompType<X>`，`init` 里的 `RegisterComponentFactory(CompType<X>, NewComponent)`，`Owner = view.<E>Entity`，`Component`，`NewComponent`。包名是蛇形名去掉下划线。
- `game/view/component_<包>.go`，只在 view 里还没有 `<X>Holder` 时写。
- 实体上的字段由 `wireComponentPackageField` 挂上，和模块安装器是同一个函数。

组件包已经存在（挂到第二个实体）时只挂字段。`Owner` 是别的实体的 `view.<实体>Entity` 时打印提示。实体包里已有同名的旧写法 `<x>_component.go` 时拒绝。

`add handler` 和 `add saga -native` 判断组件是否挂在实体上，看实体结构体的 `comp:` 标签（`entitiesMountingComponent`，和 endpoint 的 `viewEndpointEntity` 共用）。组件挂在几种实体上时，骨架的 `//roost:nest` 带 `target=<实体>`。

没有 view Holder 的组件，比如生成在实体包里的定时器、心跳、行为、时间域组件，骨架收 `view.<E>Entity`，再经实体包生成的 `<X>Of(target)` 取组件。

其他约定：

- `roost add entity` 的骨架不再声明 `I<E>Entity`。
- 生成器写出的 handler 骨架（add handler、定时器 Tick、行为示例）都不写 durability，即缺省 async。saga 原生步骤保持 `durability=pipelined`。
- 老工程实体包里的旧组件不迁移。

相关测试：`TestGeneratedComponentFollowsTheComponentPackageRule`（`add_test.go`）。它新建一个 `-template game` 工程，依次跑 add entity、dao、component、handler、timer、behavior 和 generate，检查组件包、view、实体包、handler 参数、没有 strict，最后 build 和 vet。

### 实体事件登记

实现在 [event.go](../../../codegen/internal/entity/event.go)。生成器扫描三处方法上的 `//roost:listen [priority=N]`：实体自己的方法、实体包里的组件、实体挂载的组件包。priority 缺省 0，取值 -1000 到 1000。

每个有监听的实体生成一个 `<实体>_event_gen.go`：

- `init` 里按执行顺序调用 `entity.RegisterEventListener`，每条前面注一行 `// priority=N`。顺序是：priority 大的先；同优先级时实体自己的方法先；再按组件类型号升序；同一接收者按方法名。
- 工厂里注入 `SetEventDispatch`，转到 `DispatchEvent`。

生成失败的情况：签名不对、位置不对、接收者不对、重复、priority 越界、未知选项。组件包里带监听的组件，如果某个实体按旧写法挂载（实体包里的别名，加不带包名的 `comp`），也生成失败。

只打印提示的情况：组件没有被任何实体挂载、事件没有监听。监听方法体里用 `Publish(event.X{...})` 再发布事件，构成“事件 → 监听 → 再发布”的环时，打印 `hint: event cycle …`。

marker 词表里有 `listen`。core 一侧的契约见[Nest 调度与实体的设计与使用](../guide/02-nest-entity.md)的“实体事件”一节。

### DAO 逻辑库名与 EntityID 换算

`roost add dao` 的骨架写逻辑库 `db=main`（[add_entity.go](../../../codegen/internal/roost/add_entity.go) 的 `defaultDAODatabase`）。game-demo 的 Player、Guild、World 同样写 `db=main`。

物理库名属于部署配置。生成的配置固定是 `dataengine.databases: {main: game}`，工程名只在 `mongo.database_prefix` 处经 `daoDatabaseName(project.name)` 派生：

- 碰上系统库名（`admin`、`local`、`config`）时加 `-data`。
- 超过 40 字节时，取前 15 字节，加 `-`，再加全名 SHA-256 的前 24 个十六进制字符。

DAO 生成器（[codegen/internal/dao/databases.go](../../../codegen/internal/dao/databases.go)）在解析时校验 `db=`。规则和运行期的 `dataengine.ValidLogicalDatabaseName` 相同。生成器不能 import 运行时，所以这里有一份副本；两边不一致时，生成物 `init` 里的 `DeclareDatabases` 会 panic。

去重后生成 `gen_databases.go`：每个逻辑库一个 `Database<Name>` 常量，`init` 里调用 `DeclareDatabases`。`<Type>DBName` 引用这个常量。没有持久 DAO 时，这个文件按孤儿文件删除。

`roost id entity`（[id_entity.go](../../../codegen/internal/roost/id_entity.go)）持有 `framework/entity/idgen.go` 位布局的副本。`TestRoostIDEntityLayoutMatchesTheFramework` 读那份源码的常量来比对。category 只存低两位，解码时给出这两位，以及工程标记里声明的分类。

相关测试：`TestRoostIDEntityConvertsBothWays`、`TestDAOSkeletonDatabaseFollowsTheProjectName`（骨架的 `db=main` 和生成配置的映射）、dao golden 里的 `gen_databases.go`。

### 已退役写法

项目还没有上线，生成器对已退役的写法只点名拒绝，并给出手工改法。它不读取、不自动迁移，也不静默忽略。退役写法的清单见[项目生成器](../../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)的“roost.yaml”一节。

## 2C. roost add timer

[add_timer.go](../../../codegen/internal/roost/add_timer.go) 在一处实现 add、清单校验和渲染。运行期在 core 的 `framework/nest/entitytimer`，见[时间与定时器的实现](10-time.md)的“按实体的持久定时器驱动”一节。

### 清单

清单是唯一的声明：`timers.<entity>`，类型 `TimerSpec`，字段有 `component`、`id`、`service`、`dao`。

- `renderProject` 调 `renderTimerFiles` 渲染两类文件。生成部分（节点类型、组件、Tick handler 和它的测试）带生成头，每次 sync 重写。业务回调文件 `<component>_handlers.go` 是 `Owned=false`，只在缺失时创建。
- `serviceModConstructors` 给 `spec.Service` 追加 `kitentitytimer.NewMod(EntityAccess, <entity>.<Component>Driver...)`。实体包的 import 别名和 self_sync 相同，都是实体的 snake 名。
- 所有名字只由 `newTimerNames` 从清单推出，渲染和 add 共用。

### add 时改的业务文件

两处业务文件只在 add 时改一次：

- DAO 定义里加节点 map 和种子字段。文本插在结构体右括号之前，保留业务注释。同名同类型的字段已存在时不改，类型不同时拒绝。
- `entity.go` 加组件字段。已有同一组件的字段时不改。

Go 结构体不能跨文件拆分，所以 DAO 字段不能放进 `_gen.go`。节点类型可以，放在 `db/def/<entity>_<component>_node_gen.go`。

顺序是先改这两处，再写清单并 sync（`commitManifestSync`）。sync 失败时两处一起还原（`restoreFilesIfCurrent`）。

### 拒绝条件

所有拒绝都发生在改文件之前。实体的事实由 `entity.InspectTimerHost`（`codegen/internal/entity`）读取。

| 情况 | 处理 |
| --- | --- |
| 实体是 `remote=managed` 或 `noPersist=true` | 拒绝，并说明原因 |
| DAO 选择 | 实体只有一个 DAO 时用它；有几个时用实体结构体里字段名为 `dao` 的主 DAO。实体没有 DAO，或有几个却没有 `dao` 字段，拒绝 |
| 组件名被别的组件占用：包里已声明 `CompType<Component>` 常量，或字段类型不是 `*<Component>Component` | 拒绝 |
| 服务选择 | 取 `--service`，它必须装了 nest；不给时取唯一装了 nest 的业务服务。有几个服务都装了 nest 时要求用 `--service` 指定 |
| 重复 add | 按清单拒绝 |

### handler 名对齐

驱动投递时用的名字是常量 `<Component>TickHandler = "handlerTick<Entity><Component>"`。Nest 生成器按函数名得出同一个名字。生成的 `tick_<entity>_<component>_gen_test.go` 在生成工程里比较两者，`handlerName…` 由 Nest 生成器写出。任何一边改名，工程测试都会失败。

`roost add handler --component <timer 组件>` 按实体结构体上的 `comp:"CompType<Component>"` 认组件。骨架收 `view.<Entity>Entity`，调用 `<entity>.<Component>Of(target)`。

### handler 参数

Tick handler 收 `view.<Entity>Entity`，经组件文件里生成的 `<Component>Of(target)` 取回组件。定时器组件是实体的基础设施，留在实体包里，没有 view Holder。生成的 handler 不写 durability，即缺省 async。

组件文件里的 `I<Component>Entity` 只剩一个兼容别名 `= view.<Entity>Entity`。模块 activity 的测试模板还按这个名字断言实体，模块改完后会删掉这个别名。

业务回调文件 `<component>_handlers.go` 的注释引导你：回调只写一句，交给组件的导出方法；建、删节点写成实体上的宿主方法。

### game-demo 的定时器是手写的

game-demo 是手写的参考实现，不迁到生成器产物上；生成器只生成框架内容。所以 demo 的 World 定时器不用这个生成器：

- demo 步骤写 `game/entities/world/timer_component.go`（组件、Store 适配、`TimerDriver`、回调）和 `game/handler/tick_world_timers.go`（`add handler TickWorldTimers` 之后覆盖）。
- 驱动由 game 服务 `activity.go` 的 `startWorldTimers` 手工接上：在 `Service.Init` 加载 World 之前绑定业务时钟和 Nest 并启动，在 `Shutdown` 里停止。
- 不经过 `wiring/entitytimer` Mod，清单里也没有 `timers.world`。
- handler 名对齐由 demo 的 `tick_world_timers_test.go` 检查。

### 测试

[add_timer_test.go](../../../codegen/internal/roost/add_timer_test.go)：`TestAddTimerGeneratesOwnedPartsAndBusinessCallbacks`、`TestAddTimerComponentNameAndExplicitID`、`TestAddTimerRefusesWhatItCannotSupport`、`TestManifestRejectsAnInconsistentTimerEntry`、`TestEntityTimerGeneratedProjectEndToEnd`。

## 2D. roost add saga -native 与 roost add effect

运行期是 `wiring/saga.Steps`、`framework/saga.NativeStep` 和 `wiring/dataengine.SubscribeEffects`，见 [Saga 的设计与使用](../guide/06-saga.md)的“业务怎样写步骤”一节。这两个生成器只写业务文件，不加清单字段。

### add saga -native

实现在 [add_saga.go](../../../codegen/internal/roost/add_saga.go)。

1. `parseSagaSteps` 保序解析 `-steps` 和 `-native`。步骤重复、`-native` 里的步骤不在 `-steps` 里，都报错。
2. `planSaga` 在写盘之前算出全部文件内容并校验：
   - 原生步骤的锁目标走 `resolveNestHandlerTarget`，和 `add handler` 是同一个函数。
   - 跑步骤的服务按 `resolveMods(effectiveServiceMods)` 必须有 nest。
   - `rejectExistingHandlers` 按 `func handler<Name>(` 扫描 `game/handler`，重名就拒绝。
   - 任何目标文件已存在都拒绝。
3. `addSaga` 用 `commitSyncChanges` 写入，把 saga Mod 接到服务上，再 `commitManifestSync`。同步里的 generate 为新 handler 生成 Sender。同步失败时用 `restoreFilesIfCurrent` 撤回。

生成物：

- `definition.go`，不再有 `Subscribe*`。
- `steps.go`，由 `renderSagaSteps` 渲染：`StepsGroup`、`StepDeps`、`State` 的编解码、步骤体、`RegisterSteps`、`StartSteps`。容量说明写在文件注释里。
- 每个原生步骤两个 handler，由 `renderSagaNativeHandler` 渲染。

步骤和 handler 的骨架在业务写好之前默认拒绝执行，报 `<saga>.<步骤> is not implemented`。

### add effect

实现在 [add_effect.go](../../../codegen/internal/roost/add_effect.go)。

- `parseEffectTopic` 要求 topic 是点分形式，`saga.*` 是保留前缀。
- 消费服务按 `resolveMods` 必须有 dataengine。
- `parseEffectModes` 校验两个选项：

| 选项 | 取值 | 缺省 | 写到哪里 |
| --- | --- | --- | --- |
| `-delivery` | `reliable`、`best_effort` | `reliable` | effect 文件里的 `Delivery<Topic>` 常量，`Emit<Topic>` 带上它 |
| `-order` | `entity`、`none` | `entity` | 消费者骨架的 `EffectConsumer.Order` |

消费者骨架的 `Delivery` 引用生产方的常量。effect 文件已存在，并且声明了 `Topic<Topic>`、`Delivery<Topic>` 和载荷类型时，只建消费者。这时再给 `-delivery` 会报错，因为持久性只在生产方声明一次。

相关测试：`TestAddEffectChoosesDeliveryAndOrder`、`TestAddEffectRejectsBadInputWithoutTouchingTheProject`。

### 文件归属

两类生成物都是业务文件，只建一次。服务的 Init 和 Shutdown 不会被改写，`printSagaNext` 和 `printEffectNext` 打印两行接线提示。

### doctor 检查

[saga_effect_doctor.go](../../../codegen/internal/roost/saga_effect_doctor.go) 的 `checkStepAndEffectWiring` 是只读的文本检查。源码先经 `stripGoComments` 去掉注释，骨架注释里写的用法不算调用。

| 检查项 | 判据 |
| --- | --- |
| `saga-steps:<name>` | `steps.go` 里有 `StartSteps` 或 `RegisterSteps` 时，找导入该 saga 包并调用 `.StartSteps(` 或 `.RegisterSteps(` 的非测试文件，再看它所在的包有没有带参数的 `.Drain(` |
| `effect-consumer:<service>/<func>` | `start<Topic>EffectConsumer` 在服务包里出现的次数多于声明的次数 |

game-demo 的 `steps.go` 没有这两个函数，所以不报。

### game-demo

送礼 saga 保留手写接线。demo 模板的 `saga/gift_item/steps.go` 覆盖生成的骨架，只留说明。它是 demo 步骤表里紧跟在 `add saga GiftItem` 之后的那条 `write`。

### 测试

- [add_saga_test.go](../../../codegen/internal/roost/add_saga_test.go)：生成物和登记顺序；错误输入时工程逐字节不变；服务没有 nest；不带 `-native` 时的 Mongo 登记；doctor 的两项检查；生成工程的 build、vet、doctor。
- 真实依赖用例 `TestGeneratedSagaNativeStepsAndEffectConsumer`：用 `testdata/saga_native` 补上最小业务，生成工程里的 `TestSagaNativeStepsAndEffectRealDependencies` 在真实的 Mongo、NATS、DataEngine、Nest 上核对一笔正向、一笔补偿、一条 effect 恰好一次。入口是 `scripts/test-demo-generated.sh`。
- [add_effect_test.go](../../../codegen/internal/roost/add_effect_test.go)。

## 2E. roost add heartbeat / behavior / timedomain

[add_heartbeat.go](../../../codegen/internal/roost/add_heartbeat.go) 实现 add、清单校验和渲染，模板在 [add_heartbeat_render.go](../../../codegen/internal/roost/add_heartbeat_render.go)。运行期在 core 的 `gameplay/heartbeat`、`gameplay/actionflow`、`gameplay/ai`、`gameplay/state`、`gameplay/timedomain`，见[时间与定时器的实现](10-time.md)里从“实体心跳”到“场景时间域”的几节。

### 清单

清单是唯一的声明：

| 键 | 类型 | 字段 |
| --- | --- | --- |
| `heartbeats.<entity>` | `HeartbeatSpec` | `id`、`service`、`behavior.{id, ai, state}` |
| `time_domains.<entity>` | `TimeDomainSpec` | `id`、`dao` |

`renderHeartbeatFiles` 按清单渲染生成部分（`heartbeat_component_gen.go`、`behavior_component_gen.go`、`timedomain_component_gen.go`）和业务文件。业务文件是 `Owned=false`，只在缺失时创建。所有名字由 `newHeartbeatNames` 从实体名推出。

### 驱动是 catalog Mod

心跳驱动是 `modCatalog["heartbeat"]`，即 `wiring/heartbeat`，`Depends: nest`。只要工程里有服务装了它，就渲染 `game/modules/heartbeat/driver_gen.go`，里面是工程唯一的 `Driver`。每个进程只跑一个服务，所以一个变量对应一个 Nest 引擎。`renderModConstructor` 写出 `kitheartbeat.NewMod(EntityAccess, gameheartbeat.Driver)`。

它走 catalog，而不是像 entitytimer 那样按清单条目隐式装配。这样配置段（`modConfigSection`，按 `kitconfig_gen.go` 里该 Mod 的声明）、doctor 的配置检查（`serviceConfigSchema`）、停机预算（`serviceModConstructors` 计数）和 `roost add mod heartbeat` 都沿用 Mod 的现成路径，不加特例。

`validateHeartbeat` 要求 `heartbeats.<e>.service` 的 Mod 里有 heartbeat。

### 按需装配

add 命令发现实体所在的服务没有 heartbeat Mod 时，把它加进 `services.<s>.mods`（`uniqueSorted`，和 `add mod` 相同），并按 `appendModConfigSections` 给已有的服务配置补上配置段。

heartbeat 不进新工程的缺省 Mod 集。实体侧没有开销：没有登记，或者登记都停着时不占调度。但驱动 goroutine 空转时也每 10ms 走一格，而且多一个 Mod 会让 `shutdown.total_timeout` 多出 3s 保底。

### 组件之间的初始化

- 宿主在 `HeartbeatComponent` 的工厂里调用 `Driver.NewHost`，所以不管初始化顺序如何，行为组件在 `OnInitFinish` 里都拿得到宿主。
- 自动分配号时宿主取小号。组件按类型号初始化，所以业务的 `onHeartbeatInit` 先于 `onBehaviorReady`。
- 行为组件在 `OnInitFinish` 里构造 `actionflow.Behavior`：`Beat` 接宿主，`TimeDomain` 取业务的 `timeDomain()`。
- 带 `--ai` 时，先构造 `ai.NewBeatController`（`Context` 钩子给出 `ActionList = Behavior`，`EndActions` 结束全部动作），再把它作为 `Observer`。

### handler 参数

三个组件文件分别生成 `HeartbeatOf`、`BehaviorOf`、`TimeDomainOf(target view.<Entity>Entity)`。实体包里不再声明 `IHeartbeatEntity`、`IBehaviorEntity`、`ITimeDomainEntity`。示例 handler `game/handler/<entity>_behavior.go` 收 `view.<Entity>Entity`。

`heartbeat_beats.go` 和 `behavior_actions.go` 的注释引导你：回调把这一拍或这个动作交给业务组件的导出方法。

### 业务文件里的钩子

生成部分只引用下面这些名字，业务改实现不影响 sync：

`behaviorRegistry`、`behaviorGroupForKind`、`behaviorConflict`、`timeDomain()`、`onBehaviorReady(isCreate)`、`onBehaviorError(err)`、`onHeartbeatInit(isCreate)`、`timeDomainConfig()`

### add 时改的业务文件

两处业务文件只在 add 时改一次：

- `entity.go` 加组件字段（`wireComponentField`）。
- timedomain 在主 DAO 定义里加三个 `nopersist,sync` 字段（`addTimeDomainDaoFields`）。三个字段都以相同类型存在时不改；只有一部分存在，或类型不同时拒绝。

顺序是先改这些，再写清单并 sync。sync 失败时一起还原（`restoreFilesIfCurrent`）。

### 拒绝条件

所有拒绝都发生在改文件之前。实体的事实由 `entity.InspectComponentHost` 读取。心跳支持全部实体，所以不拒绝 Remote 托管或 noPersist 的实体。以下情况拒绝：

- 组件名已被占用：`packageDeclaresConst`，或已有同名字段。
- 示例 handler 重名：扫描 `game/handler` 的函数声明。
- 目标文件已存在。
- `--id` 越界或已被占用：`allocateComponentIDs` 合并 `ScanIDs` 和清单里已登记的号。

### 测试

[add_heartbeat_test.go](../../../codegen/internal/roost/add_heartbeat_test.go)。生成工程的端到端测试是 [test-heartbeat-generated.sh](../../../scripts/test-heartbeat-generated.sh)，夹具在 `scripts/testdata/heartbeat`。

## 2F. DAO 字节切片整体读取与 webroute 选项

这一节讲两项生成器能力：DAO 上引用类型字段的收发规则，以及 `//roost:web` 的四个可选键。

### 字节切片字段的整体读取 `Get<Field>All()`

字段是 `[]byte` 或 `[]uint8` 时，DAO 在按下标的切片 API 之外多生成一个 `Get<Field>All()`，返回整段内容的副本。

是否生成由 [parse.go](../../../codegen/internal/dao/parse.go) 的 `FieldDef.IsBytes` 决定：`KindSlice`、非指针、元素是 `byte` 或 `uint8`。模板里有两处：[template_dao.go](../../../codegen/internal/dao/template_dao.go) 的 Accessors 段和 [template_nested.go](../../../codegen/internal/dao/template_nested.go) 的 slice 段。函数体是 `append(<TypeStr>(nil), x...)`。

修改时要守住这几条：

- 返回值和 DAO 内部的底层数组不共享。改字段只能经 setter，这样才登记 undo、点亮脏位。
- 持久文档、提交记录、同步载荷里字段类型仍是 `[]byte`，存成 BSON binary 子类型 0。解码时驱动会另行复制。
- 已有的 `Get<Field>(idx)`、`Add<Field>`、`Set<Field>All`、`Range<Field>`、`<Field>Len` 不变。
- 名字用 `Get<Field>All()` 而不是 `Get<Field>() []byte`，因为 `Get<Field>(idx int)` 已经被 slice 访问器占用，改签名会破坏已有 API。
- 其他元素类型的切片不生成这个方法。指针元素的浅拷贝照样会漏出内部状态。

### map 的切片值收发副本

map 字段的值是“元素为基本类型的切片”时（如 `map[string][]byte`），取值、遍历、写入都复制这一层切片。规则和 `Get<Field>All()` 相同：DAO 和调用方在这类值上从不共用底层数组。

是否复制由 `FieldDef.CopiesMapValue` 决定：`KindMap`、值非指针、`MapVal` 是 `[]<基本类型>`。复制发生在这些地方：

| 模板 | 方法 |
| --- | --- |
| [template_dao.go](../../../codegen/internal/dao/template_dao.go) 的 map 段 | `Get<Field>`、`Set<Field>`、`Range<Field>` |
| [template_nested.go](../../../codegen/internal/dao/template_nested.go) 的 map 段 | `Get<Field>`、`Range<Field>`、整体 `Set<Field>(map)` |

副本表达式统一是 `append(val[:0:0], val...)`。nil 复制后仍是 nil，空切片复制后仍是非 nil 的空切片，存下的值不变。

不复制会出什么问题：调用方改了 `Get` / `Range` 交出的切片，或改了 `Set` 之后仍持有的入参，就是绕过 setter 改了 DAO。没有脏位，不进事务补丁（WAL）和同步，回滚也覆盖不到，内存和已提交记录、持久文档就不一致了。

几点细节：

- `Set` 先复制，再登记 undo 和 `MarkPersistSet`，补丁里的值就是 DAO 存下的那份。
- `Range` 也复制。遍历契约只约定回调可以读写容器，没有承诺值是只读的。代价是每个值一次分配。saga 回执剪枝在稳态会遍历全部回执并逐条 JSON 解码，复制相对解码很小。
- 仓库里现有的这种生成形状只有 `roost add saga -native` 生成的 `SagaReceipts map[string][]byte`。框架自己经 `saga.StepReceipts` 只读它，接口文档写明返回的切片不能修改；但 DAO 公开的 `GetSagaReceipts` / `RangeSagaReceipts` 没有这条约束，所以要靠复制。
- 其余引用形状在生成期拒绝，见下一小节。

### 引用形状在生成期拒绝

DAO 和嵌套 struct 的字段如果是会让取值方法与调用方共用内存的形状，生成直接报错，不生成深拷贝。

检查由 [parse.go](../../../codegen/internal/dao/parse.go) 的 `validateReferenceShapes` 做。它在 `parseDefDir` 解析完全部定义文件之后运行，所以“是不是嵌套类型”以最终的 `Definitions.Nested` 为准，和生成时的 `isNestedType` 一致。检查范围是 Mongo DAO（含 `nocoll`）和嵌套 struct 的字段。`//roost:redisdao` 按整值读写，没有字段 setter，不检查。

`referenceShapeProblem` 给出拒绝原因：

| 拒绝的形状 | 例子 |
| --- | --- |
| 基本类型的指针字段 | `*int64` |
| 指向非嵌套类型的指针（字段、slice 元素、map 值） | `*Foo`、`[]*Foo`、`map[K]*Foo`（`Foo` 不是本组定义里的嵌套 struct） |
| slice 元素以 `[]`、`map[`、`*` 开头 | `[][]int32`、`[]map[string]int` |
| map 值是 map | `map[string]map[string]int` |
| map 值是 slice，但不满足 `CopiesMapValue`（元素不是基本类型） | `map[string][]Foo` |

报错格式：

```text
dao|nested struct <类型> field <字段> (<Go 类型>): <原因>; use []byte, a slice of a basic type, a basic type, or a pointer to a nested struct (*T, []*T, map[K]*T); …
```

经 `Run` 包成 `parse definitions: …`。

检查保证的不变量：生成出来的 DAO 和嵌套类型里，取值方法交出的值要么按值传递，要么是副本（`IsBytes` 的 `Get<Field>All`、`CopiesMapValue`），要么是嵌套类型指针（改动经嵌套类型自己的 setter 标脏）。调用方手里没有能绕过 setter 改 DAO 的引用。

判定按语法做：底层类型是 slice 或 map 的命名类型认不出来。非指针嵌套 struct 的值，以及 `[]T` / `map[K]T` 里的嵌套值，不在这条规则的范围内。

### webroute 的 `headers=`、`compress=`、`errors=`、`status=`

`//roost:web` 必填 `method`、`path`、`body`，另有四个可选键：

| 键 | 写法 | 生成的代码 |
| --- | --- | --- |
| `headers=` | `Name:Field,Name:Field`，只用于 `body=json` | `DecodeJSON` 之后按声明顺序逐条 `request.F = r.Header.Get("N")` |
| `compress=` | 只有 `gzip` | 结果经 `WriteCompressedResult` / `WriteCompressedResultWithMapper` 按 `Accept-Encoding` 协商压缩 |
| `errors=` | 本包里一个 `webroute.ErrorMapper` 的名字（函数或变量） | 结果经 `WriteResultWithMapper` / `WriteCompressedResultWithMapper` 写，错误按它映射 |
| `status=` | 2xx 整数，或 `response` | 成功状态码。不写时是 `http.StatusOK`；2xx 整数原样写进生成代码；`response` 表示由响应的 `HTTPSuccessStatus() int` 决定，见下文 |

键表在 [marker/options.go](../../../codegen/internal/marker/options.go) 的 `Web`。必填键由 [parse.go](../../../codegen/internal/webroute/parse.go) 的 `requiredMarkerKeys` 检查。

`parseHeaderBindings` 解析 `headers=`：每项恰好一个冒号；头名必须是合法的 HTTP 头名，生成期按 `http.CanonicalHeaderKey` 规范化，大小写不同的同名头算重复；字段必须是一个 Go 标识符，同一个字段也不能绑两次。生成器只做语法检查（见 2B），字段不是 `string` 时，生成文件的赋值行编译失败。`body=raw` 的路由不支持 `headers=`，handler 自己读 `RawRequest.Header`。

结果写出集中在 [gen.go](../../../codegen/internal/webroute/gen.go) 的 `writeResult`。`compress=` 和 `errors=` 组合出四个写出函数：

| `compress=gzip` | `errors=` | 调用 |
| --- | --- | --- |
| 否 | 否 | `WriteResult` |
| 否 | 是 | `WriteResultWithMapper` |
| 是 | 否 | `WriteCompressedResult` |
| 是 | 是 | `WriteCompressedResultWithMapper` |

`status=response` 时先生成：

```go
status := http.StatusOK
if err == nil {
	status = webroute.SuccessStatus(status, response)
}
```

出错时不调用响应的方法，因为这时响应通常是零值。四个键都不写时，输出和加这些键之前逐字相同。

运行期的支撑代码：

| 位置 | 内容 |
| --- | --- |
| [httpserver/server.go](../../../infra/network/httpserver/server.go) | `JSONCompressed`：先完整编码，再按 `AcceptsGzip` 和 `minBytes` 决定压缩。编码失败和 `JSON` 共用 `writeEncodeFailure`，回 500。`gzip.Writer` 池化复用 |
| 同上 | `AcceptsGzip`、`AddVary` |
| [webroute/route.go](../../../infra/network/webroute/route.go) | `WriteCompressedResult`：错误响应走 `WriteResult`，不压缩；成功和错误两路都加 `Vary: Accept-Encoding` |
| 同上 | `WriteCompressedResultWithMapper` |
| 同上 | `SuccessStatus`：只认 200～299，否则用 fallback |
| 同上 | `CompressMinBytes = 1024`：编码后的 JSON 少于它时回明文 |
| 同上 | `RawRequest.Query`：取自 `r.URL.Query()`，每次解析出新 map，本身就是副本 |

生成物用到了 `WriteCompressedResult`，所以 `minimumVersions.Core` 必须不低于包含它的 core 版本。

### 回归用例

| 用例 | 覆盖 |
| --- | --- |
| [fields_test.go](../../../codegen/internal/dao/fields_test.go) `TestAByteSliceFieldHasAWholeValueGetterThatReturnsACopy` | `Get<Field>All()` 的生成 |
| [fields_test.go](../../../codegen/internal/dao/fields_test.go) `TestAMapOfSlicesHandsOutAndStoresCopies` | map 切片值在各处收发副本 |
| golden 的 `VarietyDao.ResultJSON`、`GemInfo.Sig` | 字节切片字段的生成形状 |
| golden 的 `VarietyDao.Blobs map[string][]byte`、嵌套 `Envelope.Marks map[int32][]byte`（`gen_envelope_nested.go`） | map 切片值的生成形状 |
| [roundtrip_test.go](../../../codegen/internal/dao/testdata/runtime/roundtrip_test.go) `TestAByteSliceFieldReadsAsACopyAndRoundTripsAsBinary` | 生成物行为：副本、脏位、提交记录与存储 / 同步往返都是 binary、回滚 |
| [roundtrip_test.go](../../../codegen/internal/dao/testdata/runtime/roundtrip_test.go) `TestAMapOfByteSlicesNeverSharesItsBytesWithTheCaller` | 生成物行为：改 `SetBlobs` 入参、`GetBlobs` 返回值、`RangeBlobs` 回调值以及嵌套的三处，提交记录不变；nil 与空值存下后不变 |
| [failfast_test.go](../../../codegen/internal/dao/failfast_test.go) `TestGenerationRejectsReferenceShapesTheAccessorsWouldShare` | 各种引用形状经完整 `Run` 被拒 |
| [failfast_test.go](../../../codegen/internal/dao/failfast_test.go) `TestGenerationAcceptsTheShapesTheAccessorsCopyOrOwn` | 允许的形状在 DAO 和两层嵌套里照常生成 |
| `TestParseReadsHeaderBindingsAndCompression`、`TestParseRefusesEachBadHeaderOrCompressionOption` | `headers=`、`compress=` 的解析与拒绝 |
| `TestParseReadsErrorMapperAndSuccessStatus`、`TestParseRefusesEachBadErrorMapperOrSuccessStatus` | `errors=`、`status=` 的解析与拒绝 |
| `TestGoldenRoutes` | [testdata/routes](../../../codegen/internal/webroute/testdata/routes/handlers.go) → [golden](../../../codegen/internal/webroute/testdata/golden/webroute_gen.go) |
| `TestGeneratedRoutesRunAgainstTheRuntime` | fixture、生成物和 [testdata/runtime/routes_test.go](../../../codegen/internal/webroute/testdata/runtime/routes_test.go) 放进替换为当前检出的一次性模块，用 httptest 端到端跑 |
| `TestACompressedRouteNegotiatesGzipWithTheClient`、`TestAcceptsGzipFollowsTheAcceptEncodingQualities` | gzip 协商 |
| `TestJSONCompressedReportsAnEncodeFailureUncompressed` | 编码失败回 500 且不压缩 |
| `TestWriteCompressedResultWithMapperMapsErrorsThroughTheMapper` | 压缩路由的错误映射 |
| `TestSuccessStatusTakesOnlyA2xxFromTheResponse` | `SuccessStatus` 只认 2xx |
| `TestReadRawCarriesTheQueryValues` | `RawRequest.Query` |

DAO 的 `testdata/runtime` 用例经 `codegen/scripts/dao-golden-runtime.sh` 运行。

## 2G. 实体归属服务（service=）

`//roost:entity service=<name>` 把一个实体 kind 声明为归某个服务所有。这个 kind 的 Nest handler 只在归属服务里注册。没有声明 `service=` 的 kind 保持原来的行为。

### 扫描归属

[entityowner/owner.go](../../../codegen/internal/entityowner/owner.go) 的 `Scan` 读 `game/entities/*/*.go` 里的 `//roost:entity`。键表是 `marker.Entity`，`service` 是其中一个键。`Scan` 返回声明了 `service=` 的实体，每条带结构体名、kind 常量、服务、是否 `remote=managed`、包目录和位置。

`DirOwners` 按包目录给出归属。同一个包里出现两个服务时拒绝，因为 handler 的目标是按包解析的。

nest 生成器和 roost 命令共用这一次扫描。

### 拆分 handler 注册

[nest/owner.go](../../../codegen/internal/nest/owner.go) 的 `fileOwner` 根据目标参数类型的包限定符，经源文件的 import 找到包目录，再查归属。以下情况拒绝：

- 一个 handler 锁住两个服务的 kind。
- 同一个文件里的 handler 归属不一致。
- 方法 handler 指向归属 kind。
- saga 原生步骤锁住归属 kind。

有归属的 handler 文件由 `generateOwnedHandlers` 生成：

```go
func Register<File>NestHandlersOn(mgr *nest.NestMgr) error
```

它用实例级的 `RegisterHandlerWithMeta` 注册，不经 `sync.Once`，不进包级表，也不登记 hotcode。这些文件不进 `internal/registry/nest_gen.go` 的 `RegisterNestHandlers`。

`generateOwnership` 写 `internal/registry/ownership_gen.go`：

| 生成项 | 内容 |
| --- | --- |
| `entityOwners` | kind → 服务 |
| `ownedNestHandlers` | 服务 → 注册函数 |
| `ForeignKinds(service)` | 别的服务拥有的 Remote 托管 kind，见下文 |
| `NewOwnedNestHandlersMod(service)` | `DependsOn` nest；Provide 时从 `mods.ModNest` 取引擎注册 handler |

全部 Mod 的 Provide 都在任何 Start 之前，所以 handler 在引擎启动前就注册好了。工程里没有任何 `service=` 声明时，这个文件会被删除，工程回到原来的生成形状。

### 工程层校验与装配

工程层代码在 [roost/entity_owner.go](../../../codegen/internal/roost/entity_owner.go)：

| 函数 | 作用 |
| --- | --- |
| `validateEntityOwners` | 归属服务在 `roost.yaml` 里存在、不承载框架服务、装了 nest；`remote=managed` 时还要装 remote_entity |
| `withEntityOwners` | 让 `renderProject` 知道哪些服务拥有 kind |
| `serviceModConstructors` | 给这些服务追加 `registry.NewOwnedNestHandlersMod("<service>")`；停机预算按同一份列表多计一个 Mod |
| `checkEntityOwnersBeforeGenerate` | 在 `runGenerators` 之前校验；bootstrap 和归属不一致时要求先跑 `roost project sync` |
| `addEntityLifecycle` | 缺省取归属服务，指定别的服务时拒绝 |
| `checkEntityOwnerUse` | doctor 的 `entity-owner` 检查，见下文 |

doctor 的 `entity-owner` 按源码文本检查：归属 handler 的 `New<X>Sender`，以及归属实体包的 lifecycle 入口，有没有出现在别的服务的代码里。代码按目录归到服务：

- `internal/service/<name>/` 和 `services/<name>/` 归 `<name>`。
- 服务拥有的 `internal/rpc/<rpc>/` 归该服务。
- `internal/access/player/` 和 `game/controllers/` 归 `access.player.service`。
- `game/` 下的共用代码看不出调用方，不检查。

### 运行期守卫

别的服务的进程如果先写到一个新实体，会把它认领走。框架里 Remote Manager 的外来 kind 守卫拒绝这种写，返回 `entity.ErrRemoteKindNotOwned`。生成器只负责交出 kind 列表：

- `ForeignKinds` 只含 `remote=managed` 的归属 kind（生成文件里的 `remoteKindOwners`）。RemoteEntityMod 的 Init 要求它们都是已注册的 Remote 托管 kind。
- `withEntityOwners` 记下 `ownedRemote`。
- `renderModConstructor` 给每个服务自己的 `remote_entity` 加 `kitremoteentity.WithForeignKinds(registry.ForeignKinds("<service>")...)`。`shared_mods` 里的 remote_entity 不知道自己属于哪个服务，不加。
- `checkEntityOwnersBeforeGenerate` 按同一规则核对 bootstrap。

### 回归用例

| 用例 | 覆盖 |
| --- | --- |
| [nest/owner_test.go](../../../codegen/internal/nest/owner_test.go) `TestOwnedKindHandlersRegisterOnlyOnTheOwningService` | 归属 handler 不进汇总的 `RegisterNestHandlers` |
| [nest/owner_test.go](../../../codegen/internal/nest/owner_test.go) `TestHandlerAcrossTwoOwningServicesIsRejected` | 一个 handler 跨两个服务时拒绝 |
| [roost/entity_owner_test.go](../../../codegen/internal/roost/entity_owner_test.go) `TestGenerateRejectsAnEntityOwnedByAnUndeclaredService` | `service=` 写了不存在的服务时拒绝 |
| [roost/entity_owner_test.go](../../../codegen/internal/roost/entity_owner_test.go) `TestEntityOwnerScopesHandlersLifecycleAndDoctor` | handler、lifecycle 和 doctor 的归属范围；bootstrap 过期时要求 `project sync`；对生成工程跑 build / vet |

## 2G1. Remote 托管 kind 不发布快照（snapshots=none）

`//roost:entity` 的 `snapshots` 键让一个 Remote 托管 kind 不发布快照。

| 键 | 取值 | 限制 |
| --- | --- | --- |
| `snapshots` | `published`（缺省）、`none` | `none` 只能写在 `remote=managed` 上 |

取值由 [parse.go](../../../codegen/internal/entity/parse.go) 的 `validateMarkerValues` 检查。`EntityDef.NoSnapshots` 对生成物的影响：

- [gen.go](../../../codegen/internal/entity/gen.go) 的 `BuildRemoteCommitLocked` 不附 DAO 视图和完整快照，删除时不附失效。
- 注册时调用 `entity.DisableRemoteSnapshots(kind)`，不登记快照解码器。

[main.go](../../../codegen/internal/entity/main.go) 的 `rejectMirrorsOfSnapshotlessKinds` 在一次扫描的全部目录里，按常量名（`pkg.EntityKindX` 取 `EntityKindX`）拒绝指向这种 kind 的 `//roost:mirror`。

运行期：在登记过这个 kind 的进程里，`NewRemoteMirrorReader` 和 Nest 的 RemoteViewRef 预取都返回 `entity.ErrRemoteSnapshotsDisabled`。

回归用例：

| 用例 | 覆盖 |
| --- | --- |
| [remote_contract_test.go](../../../codegen/internal/entity/remote_contract_test.go) `TestSnapshotsNoneDropsTheRemoteSnapshots` | 生成物不带快照 |
| [remote_contract_test.go](../../../codegen/internal/entity/remote_contract_test.go) `TestMirrorOfASnapshotlessKindIsRefused` | 拒绝指向它的 mirror |
| [remote_mirror_test.go](../../../framework/entity/remote_mirror_test.go) `TestMirrorReaderRefusesAKindThatPublishesNoSnapshots` | 运行期拒绝 mirror 读取 |

## 2G2. Remote 托管 kind 生来共享（ownership=shared）

`//roost:entity` 的 `ownership` 键让一个 Remote 托管 kind 从第一次写起就是共享的。

| 键 | 取值 | 限制 |
| --- | --- | --- |
| `ownership` | `exclusive`（缺省）、`shared` | `shared` 只能写在 `remote=managed` 上 |

取值由 [parse.go](../../../codegen/internal/entity/parse.go) 的 `validateMarkerValues` 检查。`EntityDef.SharedOwnership` 让 [gen.go](../../../codegen/internal/entity/gen.go) 在 `register<Entity>Entity` 的同一个 once 里调用 `entity.DeclareRemoteSharedKind(kind)`。它和 `DisableRemoteSnapshots` 在同一处，两者可以同时写。

运行期契约见 [REMOTE_ENTITY](../REMOTE_ENTITY.md) 的“共享 kind”一节：首写认领时插入的就是共享记录；并发首写读回共享记录后照常准入；共享 kind 不能退出共享。

回归用例：

| 用例 | 覆盖 |
| --- | --- |
| [remote_contract_test.go](../../../codegen/internal/entity/remote_contract_test.go) `TestOwnershipSharedDeclaresASharedKind` | 解析、生成和被拒的写法 |
| 生成工程里 facebook 模块的 `TestFacebookIsASharedKind` | `codegen/internal/roost/module_team_test.go` 对生成的声明做变异 |

## 2H. 只读 Mirror Mod 与 add rpc -entity-service

这一节讲 Remote 实体的读方和写方怎么装配：只读进程装 `remote_mirror`，写入经拥有者服务的 rpc，按实体路由到 owner。

### `remote_mirror` Mod

`remote_mirror` 是 [catalog.go](../../../codegen/internal/roost/catalog.go) 里的 catalog Mod，构造是 `kitremoteentity.NewRemoteMirrorMod(0)`，`Depends: redis, mongo, syncbus`。它的配置段来自 [configschemagen](../../../wiring/internal/configschemagen/main.go) 的 `remote_mirror` 组，只含 Mirror Mod 的声明。

装配规则：

- `Manifest.Validate` 拒绝同一个服务同时装 `remote_mirror` 和 `remote_entity`。owner 的 RemoteEntityMod 自己就发布同一个只读能力。
- 停机预算：`serviceShutdownPlan` 按 `generatedMirrorShutdownTimeout`（5s，和生成配置的 `remote_entity.mirror.shutdown_timeout` 相同）计入声明预算。
- `remoteRuntimeHosts` 不把声明了 `service=` 的 kind 算进“带 Nest 却没有 remote_entity”的提示。归属服务由 `validateEntityOwners` 检查。
- 带 Nest 的只读进程由 Nest Mod 自动接上 Mirror 快照来源（`RemoteViewRef` 预取），生成器不另外生成代码。

### `roost add rpc -entity-service`

`-entity-service` 生成一个写实体的 rpc 骨架。[add_rpc.go](../../../codegen/internal/roost/add_rpc.go) 校验拥有者的 `resolveMods(effectiveServiceMods)` 含 nest，并且拥有者至少拥有一个 Remote 托管 kind，否则拒绝。

模板在 [add_rpc_entity.go](../../../codegen/internal/roost/add_rpc_entity.go)：

| 函数 | 生成内容 |
| --- | --- |
| `renderEntityRPCInterface` | 接口：占位写方法 `Apply(requestID, callerID, callerSID, target) (version)` 和 `Result(target, requestID) (found, outcome, version)`，两者都标 `route`；只分配一个错误码 `ErrRequestInvalid` |
| `renderEntityRPCService` | 实现：`HandleBudget`；`answer` 调 `kitremoteentity.RPCWriteAnswer`，答复码用框架的 `CodeRetryable` / `CodeRedirect`；`Service.CheckRoute` 调 `RPCRouteCheck` |
| `renderEntityRPCMod` | owner Mod：`DependsOn` nats、nest、remote_entity；`OptionalDependsOn` `ModRemoteEntityPreload`；Start 时 `SetOwnership` |

`Result` 的结果不叫 `code`：响应封套里已经有 `Code`，servicerpc 在生成期拒绝同名字段。

这三个文件都是业务文件，只创建一次，之后归你。`-entity-service` 只决定骨架形状，不写进 `roost.yaml`，所以工程层按拥有者的实体来判断。

### `//roost:rpc route`

`route` 标在一个作用于已有实体的方法上，调用发往这个实体的 owner。

`marker.RPC` 里 `route` 既是标志也是键。`shard` 已移除：写了会报“已移除”并给出 `route` 的写法，不会按改名自动换过去，因为两者的参数不是同一个值。

servicerpc 生成器里的实现：

| 位置 | 内容 |
| --- | --- |
| [validate.go](../../../codegen/internal/servicerpc/validate.go) `buildMethod` | 只写 `route` 时路由键是参数 `target`；`route=<param>` 指定别的 `int64` 参数 |
| 同上 `buildService` | 路由键必须是方法的 `int64` 参数；同一个方法不能同时写 `route` 和 `affinity=`。路由是方法级策略，一个服务里可以同时有 route、affinity 和不标的方法 |
| [gen.go](../../../codegen/internal/servicerpc/gen.go) | `AnyRoute`；响应字段 `RedirectSid` |
| [template.go](../../../codegen/internal/servicerpc/template.go) | `RedirectSID()`、`redirectSID(err)`（handler 写回“改投 owner”） |

服务里有 route 方法时，模板还生成：

- `RouteMethods`、`RouteChecker`。
- 带 `routes servicerpc.RouteResolver` 的 `BusClient` 和 `NewBusClient`。构造参数按服务用到的策略决定：有 affinity 才要 discovery，有 route 才要 routes。
- `callRouted`，内部调 `CallRoutedChecked`。
- `RegisterHandlers` 要求服务实现 `RouteChecker`，route handler 先调 `CheckRoute`。
- ClientMod 的 `OptionalDependsOn` 是 remote_entity 和 remote_mirror，Provide 时从注册表取 `kitremoteentity.RouteSource`。

工程层由 [entity_owner.go](../../../codegen/internal/roost/entity_owner.go) 的 `checkRouteRPCOwners` 检查。它在 `checkEntityOwnersBeforeGenerate` 里、所有生成器之前运行，只看标了 `route` 的方法，不标 route 的 rpc（例如 mail）不受影响：

- route 方法所在 rpc 的拥有者必须托管 Remote 实体 kind（`routeAndPreloadServices`）。
- route 方法的调用方（`uses_rpcs`）必须装了 remote_entity 或 remote_mirror。
- 拥有者有预加载 kind 时，owner Mod 的 `mod.go` 里必须出现 `ModRemoteEntityPreload`（按源码文本查）。

旧的槽位表生成物已经删除，包括 `callBySlot`、带 `*servicerpc.SlotTable` 的 `NewBusClient`、ClientMod 嵌入的 `SlotTableConfig`、doctor 的 `rpc-slots:<rpc>` 和 `slot_tables.go`。

### `preload=startup` 与路由 kind

`marker.Entity` 有 `preload` 键。[entityowner/owner.go](../../../codegen/internal/entityowner/owner.go) 的 `scanFile` 在扫描时校验：

- 取值只有 `startup`。
- `remote=managed` 的实体写 `preload=` 必须同时声明 `service=`。没有 `service=` 的标记也会被检查。
- 本地实体也可以写，规则见 [2H1](#2h1-本地实体起服预加载与-dao-缺省-dbscopesid)。

`Owned.Preload` 记下声明。[nest/owner.go](../../../codegen/internal/nest/owner.go) 的 `ownershipTemplate` 在 `ownership_gen.go` 里多生成：

| 生成项 | 内容 |
| --- | --- |
| `startupPreloadKinds` | 声明了 `preload=startup` 的归属 Remote kind |
| `RouteKinds(service)` | 本服务拥有的 Remote 托管 kind |
| `PreloadKinds(service)` | `RouteKinds` 里声明了预加载的 |

工程层装配：

- `withEntityOwners` 记下 `routeServices` 和 `preloadServices`。
- `renderModConstructor` 给归属服务的 remote_entity 加 `WithRouteKinds` / `WithPreloadKinds`。
- `serviceModConstructors` 给有预加载 kind 的服务装 `kitremoteentity.NewRemotePreloadMod()`。
- `checkEntityOwnersBeforeGenerate` 按同一规则核对 bootstrap。

### 回归用例

| 用例 | 覆盖 |
| --- | --- |
| [servicerpc/parse_test.go](../../../codegen/internal/servicerpc/parse_test.go) `TestARouteKeyIsParsed`、`TestARouteKeyIsValidated` | `route` 的解析与校验；`shard=` 报已移除 |
| 同上 `TestRouteAndAffinityMethodsCoexistInOneService` | 一个服务里 route 和 affinity 方法可以共存 |
| 同上 `TestRouteAffinityAndUnmarkedMethodsEachTakeTheirOwnPath` | 编译生成的包，对着记录型总线跑：不标的方法走队列组；affinity 按 key 发往发现到的实例；route 经路由查找发往 owner 并改投一次，查不到不发；构造参数按用到的策略；route handler 先 `CheckRoute`；没实现 `RouteChecker` 的服务注册被拒；ClientMod 从注册表取路由查找 |
| 同上 `TestAFieldNameThatCollidesOnTheWireIsRefused` | 结果导出后与封套的 `Code` / `Reason` 或 route 的 `RedirectSid` 同名、两个参数或结果导出后同名时拒绝 |
| [nest/owner_test.go](../../../codegen/internal/nest/owner_test.go) `TestRouteAndPreloadKindsComeFromTheOwnershipScan` | `RouteKinds` / `PreloadKinds` 来自归属扫描 |
| 同上 `TestPreloadMarkerRules` | `preload=` 的标记规则表（含本地实体） |
| [add_test.go](../../../codegen/internal/roost/add_test.go) `TestARouteRPCNeedsAnOwnerThatOwnsARemoteKind` | route rpc 的拥有者没有 Remote kind 时拒绝，并点名 rpc 和拥有者 |
| 同上 `TestRouteRPCWiringInTheGeneratedProject` | bootstrap 的 `WithRouteKinds` / `WithPreloadKinds` / `NewRemotePreloadMod`；调用方缺 remote_mirror、owner Mod 不排在预加载之后、改了 `preload=` 没 sync 时拒绝；生成工程 build / vet |
| 同上 `TestAddRPCEntityServiceScaffoldsTheWriteContract` | `-entity-service` 骨架；拥有者没有 Nest 或没有 Remote 托管 kind 时拒绝；生成工程 build / vet |
| [entity_owner_test.go](../../../codegen/internal/roost/entity_owner_test.go) `TestOwnedRemoteKindIsForeignToEveryOtherRemoteEntityService` | 其他服务的 bootstrap 带 `WithForeignKinds`；Guild 带 `preload=startup` 时在生成工程里断言 `RouteKinds` / `PreloadKinds`；build / vet |
| [remote_mirror_test.go](../../../codegen/internal/roost/remote_mirror_test.go) `TestRemoteMirrorModIsACatalogModExclusiveWithRemoteEntity` | `remote_mirror` 是 catalog Mod，且和 remote_entity 互斥；生成工程 build / vet |
| [config_contract_test.go](../../../codegen/internal/roost/config_contract_test.go) 的 `fullConfigManifest` | 把 `remote_mirror` 放在单独的 reader 服务里做配置契约检查 |

## 2H1. 本地实体起服预加载与 DAO 缺省 dbscope=sid

本地实体（非 `remote=managed`）可以声明起服预加载，由所在服务启动时从本服库载入内存。使用方法见[使用篇](../guide/02-nest-entity.md)的“起服预加载与按服分库”一节。

### 标记规则

| 标记 | 规则 |
| --- | --- |
| `preload=startup` | 本地实体可以写；不能用在 `nopersist` 或 lifetime 为 ephemeral / runtime_rebuild 的实体上 |
| `preload_order=<N>` | 必须同时写 `preload=startup`；取值 0～1000 的整数（`MaxPreloadOrder = 1000`），小的先载入，相同的一起载入；不能写在 `remote=managed` 上 |
| `lifetime=resident` | 隐含 `preload=startup`；不能和 `remote=managed` 或 `noPersist=true` 同写 |
| `service=<name>` | 指定载入它的服务；不写时自动选，见“装配到服务” |

扫描和校验在 [entityowner/owner.go](../../../codegen/internal/entityowner/owner.go) 的 `scanFile`。`Owned` 上有 `Order` 和 `NoPersist`。`Scan` 只返回声明了 `service=` 的实体，归属表和以前一样。`LocalPreloads(gameDir)` 返回全部本地预加载实体，包括没写 `service=` 的。

实体生成器 [parse.go](../../../codegen/internal/entity/parse.go) 把 `Preload` / `PreloadOrder` 读进 `EntityDef`。[gen.go](../../../codegen/internal/entity/gen.go) 在 `PreloadOrder` 非零时生成 `LoadPriority: N`。

[remote_dao_scope.go](../../../codegen/internal/entity/remote_dao_scope.go) 的 `validateLocalPreloadDaoScopes` 要求预加载实体的每个 DAO 文件声明 `dbscope=sid`。`declaredDaoScope` 读注解或 `DbScope()` 的返回值，`serverScopedDaoFile` 是它的包装。

### 生成物

[nest/preload.go](../../../codegen/internal/nest/preload.go) 生成 `internal/registry/preload_gen.go`：

| 生成项 | 内容 |
| --- | --- |
| `localPreloadOwners` | kind → 服务；没写 `service=` 的为空串 |
| `LocalPreloadKinds(service)` | 本服务拥有的预加载 kind，加上没有归属的 |

没有本地预加载实体时，这个文件会被删除。

### 装配到服务

[entity_owner.go](../../../codegen/internal/roost/entity_owner.go) 的 `localPreloadServices` 决定哪个服务载入，结果记在 [manifest.go](../../../codegen/internal/roost/manifest.go) 的 `localPreloadServices` 字段：

- 写了 `service=` 的，该服务必须装了 nest 和 dataengine。
- 没写的，装了 nest 和 dataengine 的业务服务必须恰好一个。有多个时报 “several services could load it … declare service=”。不同类型的服务可能共用一个 sid，也就共用同一个 `<db>_<sid>` 库，所以必须指定。

[render.go](../../../codegen/internal/roost/render.go) 给这些服务追加 `kitdataengine.NewLocalPreloadMod(registry.LocalPreloadKinds("<服务>")...)`。`checkEntityOwnersBeforeGenerate` 核对 bootstrap；改了注解但没有 sync 时报 “local preload entities … run: roost project sync”。

### 运行期

[wiring/dataengine/local_preload.go](../../../wiring/dataengine/local_preload.go) 是 Mod `dataengine.preload`：

- 依赖 DataEngine 和 Nest。
- Init 读预算并调用 `ValidateLocalPreloadKinds`。
- Start 调 `Runtime().PreloadLocalEntitiesAdmitting(ctx, kinds, limits, admit)`。`PreloadLocalEntities(ctx, kinds, limits)` 是不带准入检查的同一流程。
- 某个 kind 按 `PreloadAdmitCapability(kind)` 发布了 `PreloadAdmitter` 时，枚举到的每页 ID 先经它准入，只加载它返回的 ID，其余计入 Skipped；它出错时起服失败。准入检查要在 Provide 阶段发布。没发布的 kind 全部加载。
- 超出预算返回 `ErrLocalPreloadBudget`，起服失败。

预算键并入 configschemagen 的 dataengine 段：

| 键 | 缺省 | 含义 |
| --- | --- | --- |
| `dataengine.preload.timeout` | `10m` | 整次预加载的期限 |
| `dataengine.preload.max_entities` | `1000000` | 全部 kind 合计最多载入的实体数 |

框架侧在 [local_preload.go](../../../framework/dataengine/engine/local_preload.go)。`MongoStore.ListEntityIDs` 按 `_id` 分页，只投影 `_id`；`mongo.FindOption.Projection` 就是为它加的。

### DAO 缺省 dbscope=sid

[add_entity.go](../../../codegen/internal/roost/add_entity.go) 的 `renderDAODefinition(collection, typeName, serverScoped)` 生成 DAO 定义：

- `add dao --entity <E>`：实体不是 `remote=managed` 时写 `dbscope=sid`，由 `remoteManagedEntitySource` 判断。
- 独立的 `add dao`（[add.go](../../../codegen/internal/roost/add.go)）不写。

demo 和模块也按这个规则：

| 范围 | 实体 |
| --- | --- |
| `dbscope=sid` | demo 的 Player / World 模板；room、monster、dungeon、terrain_building、terrain_chunk 模块的本地实体 |
| `dbscope=global` | Remote 托管的 alliance、alliance_member、team、activity_world |
| `dbscope=boot` | demo 自己的地形 DAO：terrain_chunks、buildings、terrain_editors（按地图归属） |

[merge_readiness_doctor.go](../../../codegen/internal/roost/merge_readiness_doctor.go) 里的说明也按此写。

### dbscope=boot

`dbscope=boot` 的 DAO 在不同进程里可以按服分库，也可以各服共用，由起服装配决定。

- [gen.go](../../../codegen/internal/dao/gen.go) 的 `databaseScopeExpr` 对 `boot` 生成 `<dao>DbScope()`。
- [template_dao.go](../../../codegen/internal/dao/template_dao.go) 为它生成包级 `atomic.Bool` 和 `Set<Dao>DbScope(scope)`。缺省按服分库，传 `DatabaseGlobal` 改为共用。
- `DbScope()` 和提交记录的 `Key.Scope` 都读这个值，所以 WAL、投影、冷加载、`ResolveDatabaseScope` 都不用改。
- 逻辑库声明（[databases.go](../../../codegen/internal/dao/databases.go) 的 `ServerScoped`）把 boot 当按服分库来算库名长度。
- 生成期的 remote / 预加载范围检查读不到运行期的值，交给运行期装配校验。

`Set<Dao>DbScope` 要在本进程第一次读写这个 DAO 之前调用。

golden 夹具是 `codegen/internal/dao/testdata/def/realm.go`，运行档是 `codegen/internal/dao/testdata/runtime/boot_scope_test.go`，经 `codegen/scripts/dao-golden-runtime.sh` 运行。

### 常驻实体 `lifetime=resident`

`lifetime=resident` 隐含 `preload=startup`，不需要另加标记。

- [entityowner/owner.go](../../../codegen/internal/entityowner/owner.go) 的 `scanFile` 在 `lifetime=resident` 且没写 `preload=` 时按 `preload=startup` 处理。所以它进 `LocalPreloads`、`preload_gen.go` 和 bootstrap 的预加载 Mod，`preload_order` 照常可用。和 `remote=managed` / `noPersist=true` 同写时拒绝。
- 实体生成器 [parse.go](../../../codegen/internal/entity/parse.go) 同样把它当作 `Preload`，走 `validateLocalPreloadDaoScopes`，报错前缀是 `lifetime=resident implies preload=startup`。`validateMarkerValues` 拒绝同一组冲突。生成 `Lifetime: entity.EntityLifetimeResident`。
- 工程层的服务选择和 bootstrap 核对不变，提示文字写成 “preload=startup or lifetime=resident”。

运行期语义见[使用篇](../guide/02-nest-entity.md)的“常驻实体”和 [DataEngine 实现篇](03-dataengine.md)里常驻实体一条。

### 换服搬档

rehome 模块的驱动在交出实体之后调用 `CopyHandedOffEntity` / `DropEntityCopy`。实现在 [entity_copy.go](../../../framework/dataengine/engine/entity_copy.go)，wiring 的 `Mod` 上有同名方法。用法见模块 [README](../../../modules/rehome/README.md)。

### 回归用例

| 用例 | 覆盖 |
| --- | --- |
| [nest/owner_test.go](../../../codegen/internal/nest/owner_test.go) `TestPreloadMarkerRules` | 标记规则，含 resident 与 remote / noPersist 的冲突 |
| 同上 `TestLocalPreloadKindsAreGenerated` | `preload_gen.go` |
| 同上 `TestResidentLifetimeImpliesStartupPreload` | resident 隐含预加载 |
| [entity/remote_contract_test.go](../../../codegen/internal/entity/remote_contract_test.go) `TestResidentLifetimeMarkerConflicts` | 实体生成器拒绝的冲突 |
| 同上 `TestLocalPreloadNeedsServerScopedDaos` | 预加载实体的 DAO 必须 `dbscope=sid` |
| [roost/entity_owner_test.go](../../../codegen/internal/roost/entity_owner_test.go) `TestLocalPreloadAssemblesThePreloadModInTheHostingService` | 装配预加载 Mod、bootstrap 核对、多候选服务拒绝 |
| [id_tools_test.go](../../../codegen/internal/roost/id_tools_test.go) | DAO 骨架的 `dbscope` |
| [local_preload_test.go](../../../framework/dataengine/engine/local_preload_test.go) | 分批顺序、坏文档只计失败、枚举失败、分页、只载本服库、条件拒绝、`TestCopyHandedOffEntity` |
| [local_preload_integration_test.go](../../../framework/dataengine/engine/local_preload_integration_test.go) | 真实 Mongo，需 `-tags integration` |
| [wiring/dataengine/local_preload_test.go](../../../wiring/dataengine/local_preload_test.go) | 预加载 Mod |

## 3. 并发、失败与恢复的修改检查

改代码之前，沿正式调用入口确认四件事：谁是拥有者，锁和事务的作用域，准入点在哪里，释放点在哪里。

下面几种结果要分别给出错误和收尾责任：明确拒绝、已经接纳、结果未知、持久确认、投影完成。

改公开类型、配置或线格式时，同时改生成器、调用方和使用篇。否则同一个 tag 的实现和文档会有两套契约。

修并发问题时，用可控的 barrier 或时钟构造修前的失败。不要靠 sleep 碰运气让测试通过，那证明不了因果。

停机测试要检查在途回调和依赖的释放。持久化测试要检查恢复后的数据，以及重复输入的处理。依赖外部系统真实故障的测试单独列出。

## 4. 源码文件索引

要改生成器、`roost` CLI 或机器人压测代码时，用这一节找文件。表里列的是各包的主要文件。

“类型”一栏列的是文件里的类型和函数名，方便搜索。生成器的不少类型写在模板字符串里，生成到业务工程中，并不是生成器包自己的导出类型；这些名字单独标成“模板”。没有可列名字的文件写“—”。

<details>
<summary>展开源码文件与类型目录</summary>

### 命令入口

每个生成器有一个独立的命令入口，`main.go` 只解析参数，逻辑在 `codegen/internal` 下对应的包里。

| 入口 | 逻辑所在包 |
| --- | --- |
| [codegen/cmd/attribute/main.go](../../../codegen/cmd/attribute/main.go) | `codegen/internal/attribute` |
| [codegen/cmd/cfggen/main.go](../../../codegen/cmd/cfggen/main.go) | `codegen/internal/cfggen` |
| [codegen/cmd/dao/main.go](../../../codegen/cmd/dao/main.go) | `codegen/internal/dao` |
| [codegen/cmd/entity/main.go](../../../codegen/cmd/entity/main.go) | `codegen/internal/entity` |
| [codegen/cmd/errcode/main.go](../../../codegen/cmd/errcode/main.go) | `codegen/internal/errcode` |
| [codegen/cmd/nest/main.go](../../../codegen/cmd/nest/main.go) | `codegen/internal/nest` |
| [codegen/cmd/project/main.go](../../../codegen/cmd/project/main.go) | `codegen/internal/roost` |
| [codegen/cmd/protocol/main.go](../../../codegen/cmd/protocol/main.go) | `codegen/internal/protocol` |
| [codegen/cmd/roost/main.go](../../../codegen/cmd/roost/main.go) | `codegen/internal/roost` |
| [codegen/cmd/servicerpc/main.go](../../../codegen/cmd/servicerpc/main.go) | `codegen/internal/servicerpc` |
| [codegen/cmd/tablegen/main.go](../../../codegen/cmd/tablegen/main.go) | `codegen/internal/tablegen` |
| [codegen/cmd/webroute/main.go](../../../codegen/cmd/webroute/main.go) | `codegen/internal/webroute` |
| [codegen/internal/roost/cmd/attributeruntime/main.go](../../../codegen/internal/roost/cmd/attributeruntime/main.go) | `codegen/internal/roost`。按包名打印 attribute 功能的运行时文件，`codegen/scripts/attribute-runtime.sh` 用它编译脚手架实际写出的那一份 |

### cmd/glsvet

glsvet 检查 Nest handler 的并发边界：handler 可以把业务 DTO 交给 Nest effect 或 `roost-core/worker`，但不能自己创建或包装 goroutine。运行方式：

```bash
go run github.com/tjbdwanghaibo/roost-core/cmd/glsvet ./...
```

有发现时退出码是 1，参数无法检查（没给参数、目录不存在或文件解析失败）时是 2。测试文件默认跳过，加 `-tests` 一起检查。提示（hint）只打印，不算发现，也不改退出码。

| 源码 | 内容 |
| --- | --- |
| [main.go](../../../cmd/glsvet/main.go) | 入口和 handler 并发检查：裸 `go` 语句、常见异步包装的 `.Go` 调用，以及在 `go` 语句里调用绑定当前 goroutine 的框架 API（如 `RecordUndo`、`CurrentContext`）。组件方法自己登记 undo 的提示也在这里 |
| [business_waits.go](../../../cmd/glsvet/business_waits.go) | 业务 handler 里的同步等待，算发现：可达的 `.Request`、`.RequestMulti`、`.RequestMultiGroup`、`.RunLocal`、`.Wait`、`.Sleep`，应改用 `nest.Await(work, resume)`。`Await` 的 work 段可以等 I/O |
| [stophints.go](../../../cmd/glsvet/stophints.go) | Stop / Close 提示（`-stophints`，默认开）：带 ctx 参数的停止函数在 select 外从 channel 接收 |
| [clockhints.go](../../../cmd/glsvet/clockhints.go) | 业务时钟提示（`-clockhints`，默认开）：业务目录（`-businessdirs`，默认 `game`）直接读 `time.Now` / `Since` / `Until` |
| [componentfields.go](../../../cmd/glsvet/componentfields.go) | 组件字段提示：组件方法写了既不是 DAO 句柄、也不是函数类型、也没标 `//roost:cache` 的字段 |

### 生成器

#### codegen/internal/attribute

| 源码 | 类型 |
| --- | --- |
| [gen.go](../../../codegen/internal/attribute/gen.go) | — |
| [main.go](../../../codegen/internal/attribute/main.go) | — |
| [parse.go](../../../codegen/internal/attribute/parse.go) | — |
| [types.go](../../../codegen/internal/attribute/types.go) | `ProfileDef`、`AttributeField`、`FormulaDef` |
| [util.go](../../../codegen/internal/attribute/util.go) | — |

#### codegen/internal/cfggen

| 源码 | 类型 |
| --- | --- |
| [main.go](../../../codegen/internal/cfggen/main.go) | `Meta`、`GroupsMeta`、`GroupList`、`BeanMeta`、`TableMeta`、`FieldMeta` |

#### codegen/internal/dao

| 源码 | 类型 |
| --- | --- |
| [gen.go](../../../codegen/internal/dao/gen.go) | — |
| [main.go](../../../codegen/internal/dao/main.go) | — |
| [parse.go](../../../codegen/internal/dao/parse.go) | `Definitions`、`DaoDef`、`RedisDaoDef`、`NestedDef`、`FieldDef`、`FieldKind`、`DaoTag` |
| [template_dao.go](../../../codegen/internal/dao/template_dao.go) | — |
| [template_helpers.go](../../../codegen/internal/dao/template_helpers.go) | — |
| [template_nested.go](../../../codegen/internal/dao/template_nested.go) | — |
| [template_redis.go](../../../codegen/internal/dao/template_redis.go) | — |
| [util.go](../../../codegen/internal/dao/util.go) | — |

#### codegen/internal/entity

| 源码 | 类型与内容 |
| --- | --- |
| [gen.go](../../../codegen/internal/entity/gen.go) | — |
| [main.go](../../../codegen/internal/entity/main.go) | — |
| [mirror.go](../../../codegen/internal/entity/mirror.go) | `MirrorDef` |
| [nocoll_dao.go](../../../codegen/internal/entity/nocoll_dao.go) | — |
| [parse.go](../../../codegen/internal/entity/parse.go) | `EntityDef`、`ImportDef`、`ComponentField`、`DaoField` |
| [remote_dao_scope.go](../../../codegen/internal/entity/remote_dao_scope.go) | — |
| [run.go](../../../codegen/internal/entity/run.go) | — |
| [self_sync_packer.go](../../../codegen/internal/entity/self_sync_packer.go) | `SelfSyncPlan`、`InspectSelfSync`。处理 `-self-sync`（对应 `access.player.self_sync`）：补实体标记的缺省值，生成或删除默认 packer `<snake>_sync_packer_gen.go` |
| [sync_group.go](../../../codegen/internal/entity/sync_group.go) | `InspectSyncGroup`。`access.player.sync_groups` 的前置检查：实体存在，并且标记了 `sync=true` |
| [util.go](../../../codegen/internal/entity/util.go) | — |

#### codegen/internal/entityowner

测试放在 nest 和 roost 包里，见 §2G。

| 源码 | 类型 |
| --- | --- |
| [owner.go](../../../codegen/internal/entityowner/owner.go) | `Owned`、`Scan`、`DirOwners`、`Services`、`ServiceOf` |

#### codegen/internal/errcode

| 源码 | 类型 |
| --- | --- |
| [main.go](../../../codegen/internal/errcode/main.go) | `Definition` |

#### codegen/internal/genutil

| 源码 | 类型 |
| --- | --- |
| [golden.go](../../../codegen/internal/genutil/golden.go) | — |
| [write.go](../../../codegen/internal/genutil/write.go) | — |

#### codegen/internal/marker

| 源码 | 类型 |
| --- | --- |
| [marker.go](../../../codegen/internal/marker/marker.go) | — |
| [options.go](../../../codegen/internal/marker/options.go) | `Spec` |

#### codegen/internal/nest

| 源码 | 类型与内容 |
| --- | --- |
| [bootstrap.go](../../../codegen/internal/nest/bootstrap.go) | — |
| [gen.go](../../../codegen/internal/nest/gen.go) | — |
| [main.go](../../../codegen/internal/nest/main.go) | — |
| [owner.go](../../../codegen/internal/nest/owner.go) | 按实体归属服务拆分 handler，生成 `ownership_gen.go`，见 §2G |
| [parse.go](../../../codegen/internal/nest/parse.go) | `FuncInfo`、`RemoteAccessInfo`、`EntityParam`、`NonEntityParam`、`RetParam`、`ErrorRetParam`、`ParseResult`、`ImportInfo` |
| [run.go](../../../codegen/internal/nest/run.go) | — |

#### codegen/internal/project

| 源码 | 类型 |
| --- | --- |
| [module.go](../../../codegen/internal/project/module.go) | `Info` |

#### codegen/internal/protocol

| 源码 | 类型 |
| --- | --- |
| [classify.go](../../../codegen/internal/protocol/classify.go) | — |
| [csharp.go](../../../codegen/internal/protocol/csharp.go) | — |
| [gen.go](../../../codegen/internal/protocol/gen.go) | — |
| [parse.go](../../../codegen/internal/protocol/parse.go) | — |
| [retire.go](../../../codegen/internal/protocol/retire.go) | — |
| [reverse.go](../../../codegen/internal/protocol/reverse.go) | — |
| [run.go](../../../codegen/internal/protocol/run.go) | — |
| [types.go](../../../codegen/internal/protocol/types.go) | `Definitions`、`EnumDef`、`EnumValueDef`、`StructDef`、`MsgDef`、`PushDef`、`FieldDef`、`FieldKind`、`ScalarKind` |
| [util.go](../../../codegen/internal/protocol/util.go) | — |

#### codegen/internal/registry

| 源码 | 类型 |
| --- | --- |
| [gen.go](../../../codegen/internal/registry/gen.go) | — |
| [parse.go](../../../codegen/internal/registry/parse.go) | `Registration` |
| [run.go](../../../codegen/internal/registry/run.go) | — |

#### codegen/internal/roost

这是 `roost` CLI 的实现：project、add、generate、doctor 等子命令都在这里。

| 源码 | 类型与内容 |
| --- | --- |
| [activity_groups.go](../../../codegen/internal/roost/activity_groups.go) | — |
| [add.go](../../../codegen/internal/roost/add.go) | `AddOptions` |
| [add_effect.go](../../../codegen/internal/roost/add_effect.go) | `roost add effect`，见 §2D |
| [add_entity.go](../../../codegen/internal/roost/add_entity.go) | 模板：`Owner`、`Component` |
| [add_rpc.go](../../../codegen/internal/roost/add_rpc.go) | 模板：`Service`、`Mod` |
| [add_saga.go](../../../codegen/internal/roost/add_saga.go) | `roost add saga` 和 `-native`，见 §2D |
| [add_skill.go](../../../codegen/internal/roost/add_skill.go) | 模板：`Catalog` |
| [add_workflow.go](../../../codegen/internal/roost/add_workflow.go) | 模板：`Controller` 上的 `Handle<协议>` 方法 |
| [attribute_runtime.go](../../../codegen/internal/roost/attribute_runtime.go) | — |
| [catalog.go](../../../codegen/internal/roost/catalog.go) | — |
| [cli.go](../../../codegen/internal/roost/cli.go) | — |
| [command_tree.go](../../../codegen/internal/roost/command_tree.go) | — |
| [command_tree_other.go](../../../codegen/internal/roost/command_tree_other.go) | — |
| [command_tree_unix.go](../../../codegen/internal/roost/command_tree_unix.go) | — |
| [command_tree_windows.go](../../../codegen/internal/roost/command_tree_windows.go) | — |
| [config_schema_doctor.go](../../../codegen/internal/roost/config_schema_doctor.go) | — |
| [demo.go](../../../codegen/internal/roost/demo.go) | — |
| [dependencies.go](../../../codegen/internal/roost/dependencies.go) | — |
| [doctor.go](../../../codegen/internal/roost/doctor.go) | `CheckStatus`、`CheckItem`、`DoctorReport`、`DoctorOptions` |
| [format.go](../../../codegen/internal/roost/format.go) | — |
| [framework_release.go](../../../codegen/internal/roost/framework_release.go) | `FrameworkReleaseManifest`、`FrameworkModuleLock`、`FrameworkReleaseLock` |
| [framework_services.go](../../../codegen/internal/roost/framework_services.go) | 模板：`Service` |
| [generate.go](../../../codegen/internal/roost/generate.go) | `GenerateOptions` |
| [generated_header.go](../../../codegen/internal/roost/generated_header.go) | — |
| [help.go](../../../codegen/internal/roost/help.go) | 帮助示例里的类型：`PlayerDao`、`Player`、`GameProtocol`、`Monster`、`PlayerProfile` |
| [id.go](../../../codegen/internal/roost/id.go) | `IDUse` |
| [interrupt.go](../../../codegen/internal/roost/interrupt.go) | — |
| [kitconfig_gen.go](../../../codegen/internal/roost/kitconfig_gen.go) | — |
| [logic_offset_doctor.go](../../../codegen/internal/roost/logic_offset_doctor.go) | — |
| [manifest.go](../../../codegen/internal/roost/manifest.go) | `Manifest`、`ProjectSpec`、`VersionSpec`、`CICDSpec`、`ServiceSpec`、`AccessSpec`、`IDSpace`、`IDRange` |
| [next_optional.go](../../../codegen/internal/roost/next_optional.go) | — |
| [player_tcp_config.go](../../../codegen/internal/roost/player_tcp_config.go) | — |
| [project.go](../../../codegen/internal/roost/project.go) | `NewOptions`、`SyncResult` |
| [render.go](../../../codegen/internal/roost/render.go) | 模板：`SkillProgram`、`ServiceMetrics`、`Service` |
| [render_access.go](../../../codegen/internal/roost/render_access.go) | 模板：`WriteGate`、`Runtime`、`ProtocolRegistrar`、`Mod` |
| [render_cicd.go](../../../codegen/internal/roost/render_cicd.go) | — |
| [render_deploy.go](../../../codegen/internal/roost/render_deploy.go) | — |
| [render_dev_run.go](../../../codegen/internal/roost/render_dev_run.go) | — |
| [render_docs.go](../../../codegen/internal/roost/render_docs.go) | — |
| [render_player_tcp.go](../../../codegen/internal/roost/render_player_tcp.go) | 模板：`Authenticator`、`RegistryBound`、`SessionObserver`、`AuthenticatorFunc`、`Mod`、`Runtime`、`IngressMod` |
| [render_workflow_docs.go](../../../codegen/internal/roost/render_workflow_docs.go) | — |
| [saga_effect_doctor.go](../../../codegen/internal/roost/saga_effect_doctor.go) | doctor 的 `saga-steps:` 和 `effect-consumer:` 检查，见 §2D |
| [self_sync.go](../../../codegen/internal/roost/self_sync.go) | 模板：`SelfSyncPush`、`SelfSyncProtocol`。`access.player.self_sync` 的接线渲染，以及 generate / doctor 的前置检查。默认 packer 由 entity 生成器的 `-self-sync Player` 写出 |
| [shutdown_budget.go](../../../codegen/internal/roost/shutdown_budget.go) | — |

#### codegen/internal/servicerpc

| 源码 | 类型 |
| --- | --- |
| [gen.go](../../../codegen/internal/servicerpc/gen.go) | `File`、`Half`、`Options` |
| [parse.go](../../../codegen/internal/servicerpc/parse.go) | `Service`、`Method`、`Field` |
| [run.go](../../../codegen/internal/servicerpc/run.go) | — |
| [template.go](../../../codegen/internal/servicerpc/template.go) | 模板：`BusClient`、`Server`、`ClientMod` |
| [validate.go](../../../codegen/internal/servicerpc/validate.go) | — |
| [wiresafe.go](../../../codegen/internal/servicerpc/wiresafe.go) | — |

#### codegen/internal/tablegen

| 源码 | 类型 |
| --- | --- |
| [main.go](../../../codegen/internal/tablegen/main.go) | `TableKind`、`Meta`、`Field` |

#### codegen/internal/webroute

路由 fixture 在 `testdata/routes`，生成物基线在 `testdata/golden`，端到端测试源在 `testdata/runtime`，见 §2F。

| 源码 | 类型 |
| --- | --- |
| [gen.go](../../../codegen/internal/webroute/gen.go) | — |
| [main.go](../../../codegen/internal/webroute/main.go) | — |
| [parse.go](../../../codegen/internal/webroute/parse.go) | `Route`、`HeaderBinding` |

### demo 模板

`roost project new … -template game-demo` 用的源码以真实文件放在 `demo/` 下，目录结构和生成工程里一致。

| 源码 | 类型 |
| --- | --- |
| [embed.go](../../../demo/embed.go) | — |

### 机器人与压测

#### robot

| 源码 | 类型 |
| --- | --- |
| [blackboard.go](../../../robot/blackboard.go) | `Blackboard` |
| [dialers.go](../../../robot/dialers.go) | `KCPDialerConfig`、`QUICDialerConfig` |
| [lockstep.go](../../../robot/lockstep.go) | `LockstepSink`、`LockstepBotConfig`、`LockstepBotStats`、`LockstepBot`、`FrameHasher` |
| [robot.go](../../../robot/robot.go) | `ActionRunner`、`AuthProvider`、`Config`、`Context`、`TypedKey`、`Coalescer`、`BoundedQueue` |

#### robot/action

| 源码 | 类型 |
| --- | --- |
| [action.go](../../../robot/action/action.go) | `Action`、`Func`、`Registry` |
| [builtin.go](../../../robot/action/builtin.go) | — |
| [call.go](../../../robot/action/call.go) | `CallOption` |
| [params.go](../../../robot/action/params.go) | `Params` |

#### robot/loadtest

| 源码 | 类型 |
| --- | --- |
| [admin.go](../../../robot/loadtest/admin.go) | — |
| [manager.go](../../../robot/loadtest/manager.go) | `RunState`、`StopReason`、`Runner`、`RunnerFactory`、`Threshold`、`Profile`、`Config`、`StartRequest`、`StopRequest`、`StatusRequest`、`HistoryRequest`、`ReportRequest`、`ProfilesResult`、`ProfileSummary`、`StatusResult`、`HistoryResult`、`StopResult`、`ThresholdResult`、`RunSnapshot`、`StatsSnapshot`、`Manager` |

#### robot/protocol

| 源码 | 类型 |
| --- | --- |
| [registry.go](../../../robot/protocol/registry.go) | `Encoder`、`Decoder`、`Codec`、`CodecFuncs`、`JSONCodec`、`Registry` |

#### robot/runner

| 源码 | 类型 |
| --- | --- |
| [runner.go](../../../robot/runner/runner.go) | `Executor`、`Ramp`、`Stage`、`IdentityProvider`、`Config`、`Stats`、`Runner`、`Option` |

#### robot/scenario

| 源码 | 类型 |
| --- | --- |
| [scenario.go](../../../robot/scenario/scenario.go) | `Scenario`、`Node`、`NodeFunc`、`Registry`、`WeightedNode` |
| [spec.go](../../../robot/scenario/spec.go) | `Spec`、`ScenarioSpec`、`NodeSpec`、`LoopSpec`、`RetrySpec`、`TimeoutSpec`、`WeightedSpec` |

#### robot/session

| 源码 | 类型 |
| --- | --- |
| [session.go](../../../robot/session/session.go) | `Message`、`PushFilter`、`PushHandler`、`Session` |

#### robot/transport

| 源码 | 类型 |
| --- | --- |
| [transport.go](../../../robot/transport/transport.go) | `Packet`、`Conn`、`Dialer`、`Config`、`TCPConn`、`WebSocketConn` |

</details>

## 5. 运行回归测试

改代码前，先在下面的测试目录里找到改动对应的已有用例，改完跑它们。

只跑一个包：

```sh
go test -count=1 ./codegen/internal/dao
```

按名字筛选。常用的方向有 `Test.*Generate`、`Test.*Protocol`、`Test.*Project`、`Test.*Minimum`：

```sh
go test -count=1 -run 'Test.*Generate' ./codegen/...
```

改了生成形状、需要重写 golden 文件时，在 `codegen/internal/dao`、`codegen/internal/entity`、`codegen/internal/protocol`、`codegen/internal/servicerpc`、`codegen/internal/webroute` 这几个包里加 `-update`：

```sh
go test -count=1 ./codegen/internal/dao -run TestGoldenGeneratedOutput -update
```

运行时注意三点：

- 结果只看 `go test` 实际报出的 PASS、FAIL、SKIP。
- 加 `-short` 会跳过要生成整个工程再编译运行的用例，例如 `TestSelfSyncGeneratedProjectOverRealTCP`、`TestGeneratedGameDemoBuildsAndVetsAgainstThisCheckout`。
- `TestGeneratedSagaNativeStepsAndEffectConsumer` 要连真实的 Mongo 和 NATS。先设好 `ROOST_DATAENGINE_IT_MONGO_URI` 和 `ROOST_DATAENGINE_IT_NATS_URL`，否则它会 SKIP。

### 测试目录

每个文件只列主要用例，完整列表看文件本身。

<details>
<summary>展开测试目录</summary>

#### cmd/glsvet

| 文件 | 主要用例 |
| --- | --- |
| [clockhints_test.go](../../../cmd/glsvet/clockhints_test.go) | `TestClockHintsFlagDirectReadsInABusinessPackage`、`TestClockHintsHonourTheSystemClockDirective`、`TestClockHintsLeaveOtherPackagesAlone`、`TestClockHintsLookOnlyBelowTheModuleRoot`、`TestClockHintsAreNotFindings` |
| [componentfields_test.go](../../../cmd/glsvet/componentfields_test.go) | `TestComponentFieldWritesOutsideTheDaoAreHinted`、`TestSkillPackagesGetNoComponentFieldHint`、`TestNestDirectiveMarksAHandlerWithoutTheHandlerPrefix` |
| [inputs_test.go](../../../cmd/glsvet/inputs_test.go) | `TestMain`、`TestMissingDirectoryArgumentFails`、`TestUnparsableFileFailsInsteadOfSkippingTheDirectory`、`TestDirectoryWithoutGoFilesStillPasses` |
| [main_test.go](../../../cmd/glsvet/main_test.go) | `TestHandlerRawGoroutineIsRejected`、`TestHandlerNamedGoroutineWrapperIsRejected`、`TestHandlerErrgroupGoIsRejected`、`TestHandlerCoreWorkerPoolGoIsAllowed`、`TestHandlerCoreWorkerPoolFieldGoIsAllowed` |
| [stophints_test.go](../../../cmd/glsvet/stophints_test.go) | `TestStopHintsFlagABareReceiveInAStopWithContext`、`TestStopHintsFollowOneCallIntoAHelperThatCannotSeeTheContext`、`TestStopHintsAcceptBoundedWaits`、`TestStopHintsDoNotCountAsFindings` |

#### codegen/internal/attribute

| 文件 | 主要用例 |
| --- | --- |
| [retirement_test.go](../../../codegen/internal/attribute/retirement_test.go) | `TestRunRetiresOnlyOwnedProfileAfterLastMarkerIsRemoved` |
| [run_test.go](../../../codegen/internal/attribute/run_test.go) | `TestRunGeneratesProfile` |
| [validation_test.go](../../../codegen/internal/attribute/validation_test.go) | `TestParseDirRejectsEachProfileViolation`、`TestParseDirRejectsAttributesTheWireCannotCarry`、`TestParsePositiveIntRefusesNonPositiveValues` |

#### codegen/internal/cfggen

| 文件 | 主要用例 |
| --- | --- |
| [globals_test.go](../../../codegen/internal/cfggen/globals_test.go) | `TestCfggenGlobalRulesBecomeObjectDefRules`、`TestCfggenGlobalWithoutRulesKeepsItsRegistration`、`TestCfggenGlobalRulesStillRejectWhatAnObjectCannotMean` |
| [groups_test.go](../../../codegen/internal/cfggen/groups_test.go) | `TestCfggenExportsOnlyTheTargetGroups`、`TestCfggenGroupsFlagSelectsAnotherTarget`、`TestCfggenWithoutGroupsExportsEverything`、`TestCfggenRefusesEachInvalidGroupUse`、`TestExportRefusesABeanWithEveryFieldExcluded` |
| [main_test.go](../../../codegen/internal/cfggen/main_test.go) | `TestCfggenGeneratesStructsRegistrationAndAccessors`、`TestCfggenRejectsTheRetiredObjectsAlias`、`TestCfggenRejectsBrokenMetaForTheStatedReason`、`TestCfggenIndexFalseDisablesIndex`、`TestCfggenKeywordFieldNamesGenerateCompilableParams` |

#### codegen/internal/dao

| 文件 | 主要用例 |
| --- | --- |
| [failfast_test.go](../../../codegen/internal/dao/failfast_test.go) | `TestParseRejectsOrphanMarker`、`TestParseRejectsMarkerBindingMultipleStructs`、`TestRunSweepsOrphansWhenAllDefinitionsRemoved`、`TestParseAcceptsMarkerAboveDocComment`、`TestParseRejectsMarkerWithoutParameters` |
| [fields_test.go](../../../codegen/internal/dao/fields_test.go) | `TestAFieldWhoseLowercaseNameIsAKeywordGenerates`、`TestANestedFieldWhoseLowercaseNameIsAKeywordGenerates`、`TestNestedStructsPersistTheirFieldsNotTheDirtyHook`、`TestTheDaoDocumentCarriesNestedWireFormsNotMarshalers`、`TestTransientFieldsHaveMutatorsAndStayOutOfStorageAndSync` |
| [golden_test.go](../../../codegen/internal/dao/golden_test.go) | `TestGoldenGeneratedOutput` |
| [nocollection_test.go](../../../codegen/internal/dao/nocollection_test.go) | `TestANoCollectionDaoKeepsSyncAndDropsEveryStoragePath`、`TestANoCollectionDaoWithPersistentFieldsIsRefusedByName`、`TestTheNoCollectionMarkerRefusesContradictions`、`TestACollectionDaoIsUnchangedByTheNoCollectionFlag`、`TestSwitchingADaoToNoCollectionRetiresItsStoragePaths` |
| [parse_test.go](../../../codegen/internal/dao/parse_test.go) | `TestParseDefDir`、`TestGenerateDao`、`TestGenerateNested`、`TestGenerateNestedPointerGetterDoesNotAddPointerLevel`、`TestFieldVarNamePreservesInitialisms` |
| [schema_version_test.go](../../../codegen/internal/dao/schema_version_test.go) | `TestDaoSchemaVersionComesFromTheMarker`、`TestDaoSchemaVersionDefaultsToOne`、`TestDaoSchemaVersionRefusesNonsense` |

#### codegen/internal/entity

| 文件 | 主要用例 |
| --- | --- |
| [category_contract_test.go](../../../codegen/internal/entity/category_contract_test.go) | `TestGeneratedWiringImportsEveryPackageItQualifies`、`TestEntityMarkerCategoryIsGeneratedDirectly`、`TestEntityMarkerWithoutCategoryKeepsTheRuntimeLookup`、`TestEntityMarkerRefusesAMalformedCategory` |
| [marker_test.go](../../../codegen/internal/entity/marker_test.go) | `TestParseDirRejectsMarkerNotAttachedToStruct`、`TestParseDirRejectsMarkerAboveNonStruct`、`TestParseDirRejectsUnknownMarkerParameters`、`TestParseDirRejectsInvalidMarkerValues`、`TestParseDirAcceptsEveryDocumentedMarkerForm` |
| [mirror_test.go](../../../codegen/internal/entity/mirror_test.go) | `TestRemoteMirrorEntityMarkerIsAMigrationError`、`TestMirrorDTOGeneratesReadOnlyView`、`TestMirrorDTOOnlyPackageIsDiscoveredAndRetired`、`TestMirrorMarkerValidation` |
| [nocollection_test.go](../../../codegen/internal/entity/nocollection_test.go) | `TestANoPersistEntityWiresANoCollectionDaoByItsRegistryKey`、`TestACollectionDaoIsStillWiredByItsCollection`、`TestAStoredEntityCannotUseANoCollectionDao` |
| [parse_test.go](../../../codegen/internal/entity/parse_test.go) | `TestParseDir`、`TestGenerate`、`TestGenerateRemoteManagedV2Participant`、`TestGeneratePreservesManualSyncMethods`、`TestToSnake` |
| [registration_test.go](../../../codegen/internal/entity/registration_test.go) | `TestGenerateGivesEachEntityInAPackageDistinctRegistrationSymbols`、`TestGeneratedBusinessPoolRegistration` |
| [remote_contract_test.go](../../../codegen/internal/entity/remote_contract_test.go) | `TestRemoteCapableMarkerIsRejectedWithTheCategoryReplacement`、`TestRemoteManagedEntityRejectsServerScopedDao`、`TestGenerateEmitsAndReconcilesRemoteGuardTests` |
| [retirement_test.go](../../../codegen/internal/entity/retirement_test.go) | `TestRunRetiresEntityWireAfterLastMarkerRemoved`、`TestRunMovesRegistrationWhenFirstSiblingIsRetired` |
| [run_test.go](../../../codegen/internal/entity/run_test.go) | `TestRunReturnsFlagErrors` |
| [sync_contract_test.go](../../../codegen/internal/entity/sync_contract_test.go) | `TestSyncNamespaceRejectsABareIdentifier`、`TestSyncNamespaceAcceptsLiteralsAndQualifiedConstants`、`TestGeneratedSyncBlockOnlyNamesFieldsCoreHas`、`TestRetiredPackerMarkerIsRefused`、`TestPackerWithoutSyncIsRefused`、`TestSelfSyncDefaultPackerFollowsTheMarker`。最后一个覆盖开关开和关、写和不写 subjectPacker、业务同名文件和拒绝项 |

#### codegen/internal/errcode

| 文件 | 主要用例 |
| --- | --- |
| [export_test.go](../../../codegen/internal/errcode/export_test.go) | `TestExtractDefinitionsAndWriteCSV` |
| [scan_test.go](../../../codegen/internal/errcode/scan_test.go) | `TestExtractDefinitionsIgnoresCommentAndStringLiterals`、`TestExtractDefinitionsRefusesWhatItCannotRead` |

#### codegen/internal/marker

| 文件 | 主要用例 |
| --- | --- |
| [marker_test.go](../../../codegen/internal/marker/marker_test.go) | `TestOnlyTheRoostPrefixIsRead`、`TestRegexpIsAnchoredAndKindIsLiteral`、`TestFindRetiredPrefixReportsProductionSourcesOnly` |
| [typo_guard_test.go](../../../codegen/internal/marker/typo_guard_test.go) | `TestEveryMarkerRefusesAMisspeltKey`、`TestEveryMarkerKindHasASpecAndAGuardCase` |

#### codegen/internal/nest

| 文件 | 主要用例 |
| --- | --- |
| [generated_signatures_test.go](../../../codegen/internal/nest/generated_signatures_test.go) | `TestABlankParameterNameGeneratesUsableCode`、`TestSenderRefusesATypeDeclaredInTheHandlerPackage`、`TestSenderDirectsLocalRemoteRequestToSharedPackage`、`TestHandlerSideGenerationDoesNotImportReturnOnlyPackages` |
| [handler_contract_test.go](../../../codegen/internal/nest/handler_contract_test.go) | `TestParseFileRefusesValueReceiversAndBadTargetDeclarations`、`TestParseFileRejectsDuplicateRemoteAliasesWithinAndAcrossFiles`、`TestModuleDiscoveryRejectsBrokenOrMissingGoMod`、`TestGeneratePipelinedHandlerMeta`、`TestParseFileRejectsRemainingRemoteTagViolations` |
| [owner_test.go](../../../codegen/internal/nest/owner_test.go) | `TestOwnedKindHandlersRegisterOnlyOnTheOwningService`、`TestHandlerAcrossTwoOwningServicesIsRejected` |
| [nest_test.go](../../../codegen/internal/nest/nest_test.go) | `TestParseFile`、`TestValidateTransactionOptionsRejectsLegacyDirty`、`TestParseFileReadsRemoteRequestTagsFromPackageFiles`、`TestGenerate`、`TestGenerateMultipleNonErrorReturns` |
| [retirement_test.go](../../../codegen/internal/nest/retirement_test.go) | `TestRunRetiresNestOutputsAfterLastMarkerRemoved`、`TestRunWithoutSenderRetiresOnlySenderOutputs` |
| [run_test.go](../../../codegen/internal/nest/run_test.go) | `TestRunReturnsFlagErrors` |
| [sender_guard_test.go](../../../codegen/internal/nest/sender_guard_test.go) | `TestGenerateSenderGuardTest` |

#### codegen/internal/project

| 文件 | 主要用例 |
| --- | --- |
| [module_test.go](../../../codegen/internal/project/module_test.go) | `TestDiscoverDerivesImportAndPackage`、`TestDiscoverRejectsDirectoryOutsideModule`、`TestPackageNameFallsBackToGeneratedFiles`、`TestPackageNameRefusesADirectoryWithTwoPackages` |

#### codegen/internal/protocol

| 文件 | 主要用例 |
| --- | --- |
| [controllers_test.go](../../../codegen/internal/protocol/controllers_test.go) | `TestControllerScaffoldsPreserveBusinessAndFollowMethods`、`TestControllerStubsAppendToTheGroupFile` |
| [csharp_test.go](../../../codegen/internal/protocol/csharp_test.go) | `TestCSharpCLIIDsAndRetirement` |
| [golden_test.go](../../../codegen/internal/protocol/golden_test.go) | `TestGoldenProtocolOutput` |
| [protocol_test.go](../../../codegen/internal/protocol/protocol_test.go) | `TestParseAndGenerateProtocol`、`TestRunDiscoversTargetModule`、`TestDuplicateMessageIDRejected` |
| [retirement_test.go](../../../codegen/internal/protocol/retirement_test.go) | `TestRunRetiresOutputsWhenLastDefinitionIsRemoved`、`TestRunRetiresBindingsButKeepsEmptyRegistration`、`TestRunPreservesUnrecognizedFilesWhenDefinitionsAreEmpty`、`TestRunDropsRemovedHandlerDomainFromRegistration` |
| [validation_test.go](../../../codegen/internal/protocol/validation_test.go) | `TestParseRejectsEachStructuralViolation`、`TestParseRejectsEachValueAndReferenceViolation`、`TestParseRejectsEachMarkerViolation`、`TestValidateDefinitionsEnforcesIDAndEnumInvariants`、`TestRegistrationRequiresModulePathWhenControllersExist` |

#### codegen/internal/registry

| 文件 | 主要用例 |
| --- | --- |
| [registry_test.go](../../../codegen/internal/registry/registry_test.go) | `TestScanOrdersByPhaseThenOrderThenPath`、`TestScanIsDeterministicAcrossRuns`、`TestScanRejectsUnusableMarkers`、`TestScanIgnoresTestdataVendorAndTestFiles`、`TestGeneratedAggregateParsesAndImportsWhatItUses` |

#### codegen/internal/roost

| 文件 | 主要用例 |
| --- | --- |
| [add_effect_test.go](../../../codegen/internal/roost/add_effect_test.go) | `TestAddEffectGeneratesPayloadEmitAndConsumer`、`TestAddEffectRejectsBadInputWithoutTouchingTheProject` |
| [add_saga_test.go](../../../codegen/internal/roost/add_saga_test.go) | `TestAddSagaNativeGeneratesStepsHandlersAndSenders`、`TestAddSagaWithoutNativeRegistersMongoSteps`、`TestAddSagaNativeRejectsBadInputWithoutTouchingTheProject`、`TestAddSagaNativeNeedsNestInTheStepService`、`TestDoctorWarnsWhileStepsOrEffectConsumersAreNotStarted`、`TestGeneratedSagaNativeStepsAndEffectConsumer`。最后一个要真实的 Mongo 和 NATS |
| [add_test.go](../../../codegen/internal/roost/add_test.go) | `TestAddEntityScaffoldsTheOtherCategoryInsteadOfMintingOne`、`TestAddModAppendsItsConfigSectionToExistingServiceConfigs`、`TestAddRPCScaffoldsOwnerAndWiresCaller`、`TestAddRefusesEachInvalidKindParameter`、`TestAddHandlerRequiresNestFeature` |
| [attribute_runtime_test.go](../../../codegen/internal/roost/attribute_runtime_test.go) | `TestAttributeRuntimeFileIsMarkedGenerated`、`TestGeneratedAttributeProjectPassesTheTemplateCheck` |
| [config_contract_test.go](../../../codegen/internal/roost/config_contract_test.go) | `TestKitConfigSchemasMatchKitDeclarations`、`TestGeneratedConfigsMatchDeclarations`、`TestGeneratedConfigCheckCatchesDrift`、`TestGeneratorConstantsMatchTheDeclaredExamples`、`TestPlayerTCPDeclarationAgreesWithKit` |
| [demo_test.go](../../../codegen/internal/roost/demo_test.go) | `TestDemoEmbedCoversEveryFile`、`TestDemoTemplateStepsAndShippedFilesAgree`、`TestDemoTemplateKeepsTheGameTemplateAndItsFeatures`、`TestDemoTemplateGeneratesABuildableWritePath`、`TestDemoTemplateFollowsTheGameServiceName` |
| [dependencies_test.go](../../../codegen/internal/roost/dependencies_test.go) | `TestFrameworkDependencyUpdateStagesAndCommitsOnlyModuleFiles`、`TestUpdateFrameworkDependenciesResolvesAllDirectModulesTogether`、`TestUpdateFrameworkDependenciesUsesExplicitPolicies`、`TestUpdateFrameworkDependenciesRollsBackModuleFiles`、`TestTidyProjectDependenciesDoesNotUpgradeFramework` |
| [deploy_compose_test.go](../../../codegen/internal/roost/deploy_compose_test.go) | `TestProductionComposeMountsTheConfigAsAnExplicitBind`、`TestGeneratedComposeInvocationsUseAnAbsoluteConfigRoot`、`TestDeployScriptsCarryNoKnownShellcheckFindings`、`TestFrameworkCompatMinimumSetMatchesTheGeneratorFloor`、`TestUpgradeCompatHistoryStartsAtTheCurrentPackageLayout` |
| [deploy_image_test.go](../../../codegen/internal/roost/deploy_image_test.go) | `TestProductionImageCarriesConfigDataWhereConfigDataDirResolves`、`TestGeneratedDeploymentsGiveStatsLogAWritableDirectory` |
| [dev_run_test.go](../../../codegen/internal/roost/dev_run_test.go) | `TestDevRunRegistersTheGameServerInTheAccountServicesRedisDatabase`、`TestDevRunKeepsAccountctlDefaultsWhenTheRedisKeysAreAbsent`、`TestDevRunRegistersTheGameServerOnTheAccountServicesRedisCluster` |
| [framework_services_test.go](../../../codegen/internal/roost/framework_services_test.go) | `TestGameTemplateWithAllFrameworksHostsEveryServiceAndWiresTheGame`、`TestFrameworkServiceManifestValidation`、`TestGameTemplateRendersHostingAndClientWiring`、`TestAProjectWithoutFrameworkServicesDoesNotDependOnRoostService`、`TestGameTemplateScaffoldsWorldAndPlayer` |
| [generate_test.go](../../../codegen/internal/roost/generate_test.go) | `TestTemplateFailureDoesNotPublishPartialProject`、`TestOrdinaryMentionOfGeneratedTextRemainsBusinessInput`、`TestProductionConfigAllowsLoopbackOpsAddress`、`TestForeignGeneratedFileIsNotOwnedByRoost`、`TestGenerateAndSyncIgnoreTheProjectsRuntimeOutput`、`TestGenerateWritesTheTableTemplateItReports` |
| [generated_contract_test.go](../../../codegen/internal/roost/generated_contract_test.go) | `TestA4GeneratedConfigsPassValidation`、`TestGeneratedConfigsPassStrictAndProductionValidation`、`TestGeneratedGameDemoBuildsAndVetsAgainstThisCheckout` |
| [go_command_tree_test.go](../../../codegen/internal/roost/go_command_tree_test.go) | `TestDoctorGoCommandTimeoutReturnsAndLeavesNoGrandchild`、`TestDoctorGoCommandTimeoutIsItsOwnDeadline`、`TestDependencyCommandCancelWithBufferedOutputReturnsAndLeavesNoGrandchild`、`TestDependencyCommandCancelWithFileOutputLeavesNoGrandchild`、`TestDependencyCommandInterruptKillsTheGoTreeAndStillKillsRoost` |
| [help_test.go](../../../codegen/internal/roost/help_test.go) | `TestHelpCatalogIsCompleteAndUnique`、`TestHelpOverviewListsCapabilities`、`TestEveryCapabilityHelpContainsConfigurationAndExample`、`TestHelpAliasesAndContextCommands`、`TestUnknownHelpCapabilityFailsWithDiscoveryHint` |
| [id_tools_test.go](../../../codegen/internal/roost/id_tools_test.go) | `TestIDToolsSeeErrcodeDefinitionsTheWayTheGeneratorDoes` |
| [k8s_contract_test.go](../../../codegen/internal/roost/k8s_contract_test.go) | `TestGameDemoKubernetesSecretExamplesMirrorTheProductionExamples`、`TestAddedConfigSectionsReachTheKubernetesSecretExample`、`TestCRLFKubernetesSecretExampleGetsTheSameEditsAsLF`、`TestUnrecognizedKubernetesSecretExampleIsAVisibleWarningForEveryCommand` |
| [literal_coupling_test.go](../../../codegen/internal/roost/literal_coupling_test.go) | `TestOrchestratorDoesNotRepeatGeneratorDefaultPaths` |
| [manifest_test.go](../../../codegen/internal/roost/manifest_test.go) | `TestValidateRejectsUnknownAndRetiredModAndFeatureNames`、`TestValidateRejectsManagerModInSharedMods`、`TestDefaultManifestIncludesManagerModAndValidates`、`TestBootstrapWiresManagerModPerService`、`TestServiceManagersHookMatchesServicePackageClause` |
| [next_test.go](../../../codegen/internal/roost/next_test.go) | `TestOptionalHintsNameWhatTheProjectHasNotUsedYet`、`TestGenerateCheckToleratesCRLFCheckouts` |
| [player_client_test.go](../../../codegen/internal/roost/player_client_test.go) | `TestGeneratedPlayerTCPTestsWaitForTheSessionsTheyUse`、`TestGeneratedSceneConnectionTestsWaitForEveryDialedPlayer`、`TestA3GeneratedServerStopContract`、`TestA3GeneratedModStopContract`、`TestGeneratedPlayerTCPStopContract` |
| [project_fixture_test.go](../../../codegen/internal/roost/project_fixture_test.go) | `TestMain`、`TestProjectFixtureCopiesMatchAFreshNewProject` |
| [release_test.go](../../../codegen/internal/roost/release_test.go) | `TestFrameworkReleaseManifestStrictValidation`、`TestPublishedFrameworkGoModRejectsLocalOrPseudoDependencies`、`TestFrameworkGitHubOutputAndBuildVersion`、`TestCorePinScriptPrintsTheGeneratorMinimum`、`TestGeneratorsDoNotMoveTheProcessIntoTheTreeTheyGenerate` |
| [retirement_test.go](../../../codegen/internal/roost/retirement_test.go) | `TestStagedProjectCommitSeesEntityRetirement`、`TestStagedProjectCommitAndCheckSeeTableJSONRetirement`、`TestSyncCommitsProtocolRetirement`、`TestGenerateCheckDetectsMarkerlessProtocolDrift` |
| [roost_test.go](../../../codegen/internal/roost/roost_test.go) | `TestResolveModsAddsRequiredDependencies`、`TestResolveModsDefaultsNestAndSagaToDataEngine`、`TestResolveModsRejectsRemovedPersistenceMods`、`TestDefaultManifestUsesOnlyDataEnginePersistence`、`TestNewProjectSyncPreservesBusinessFiles`、`TestEndpointScaffoldTakesTheHandlerResultAndAnswersBusinessErrors` |
| [shell_contract_test.go](../../../codegen/internal/roost/shell_contract_test.go) | `TestShellInstallPutsConfigDataWhereConfigDataDirResolves`、`TestShellReleaseSwitchStopsTheRunningProcessUnderItsOwnUnit`、`TestShellReleaseSwitchRestoresCurrentAndUnitWhenTheUnitCannotBeInstalled`、`TestShellRollbackRejectsDotVersions`、`TestShellScriptsRefuseAReleaseWithoutARecordedUnit` |
| [self_sync_test.go](../../../codegen/internal/roost/self_sync_test.go) | `TestSyncGroupsManifestValidation`、`TestSyncGroupsRenderVisibleWiring`、`TestSyncGroupsCheckNamesTheFix`、`TestSelfSyncManifestValidation`、`TestSelfSyncOffKeepsTheFormerWiring`、`TestSelfSyncRendersVisibleWiring`、`TestSelfSyncCheckNamesTheFix`、`TestSelfSyncGeneratedProjectOverRealTCP`。前三个覆盖 `access.player.sync_groups`：校验、bootstrap 里的 `Config.Groups` 和只生成一次的 `sync_group.go` 声明、前置检查给出的改法。最后一个按新手流程搭工程，只打开开关、标 sync 字段、不写 packer，在工程里经生成的接线跑真实 TCP：先全量再增量，重连后再全量；然后换成业务 packer 跑一遍，再切回默认 packer |
| [shutdown_test.go](../../../codegen/internal/roost/shutdown_test.go) | `TestGeneratedShutdownTimeoutFollowsEachServicesMods`、`TestGeneratedShutdownTimeoutIsSmallerForAServiceWithFewMods`、`TestSyncMovesAnUneditedShutdownBlockWithTheServicesMods`、`TestSyncNeverLowersTheGracePeriodBelowTheConfiguredTotal`、`TestDoctorChecksEachServicesShutdownWindow` |
| [singleton_test.go](../../../codegen/internal/roost/singleton_test.go) | `TestBootstrapInstallsTheSingletonStoreWhenAConfigCanTurnItOn`、`TestServiceConfigsTurnTheSingletonOnOnlyForDataEngineServices`、`TestAddingTheDataEngineLaterTurnsTheGeneratedSingletonOn`、`TestSingletonReleaseIsPartOfTheGeneratedShutdownBlock`、`TestDoctorCountsTheSingletonReleaseForAConfigThatTurnsItOn`、`TestDoctorChecksEveryLockServiceUsesTheSameEtcdAndPrefix`。最后一个对应 doctor 的 `singleton:etcd-consistent` 检查，实现在 [singleton_doctor.go](../../../codegen/internal/roost/singleton_doctor.go) |
| [staging_unix_test.go](../../../codegen/internal/roost/staging_unix_test.go) | `TestInterruptedCommandRemovesItsStagingTree`、`TestInterruptInEveryStagePhaseRemovesTheStageAndDiesOfTheSignal`、`TestStagedGeneratorErrorsNameTheProjectPath`、`TestDependencyFailureAfterUpgradeOrSyncPointsAtProjectDeps` |

#### codegen/internal/servicerpc

| 文件 | 主要用例 |
| --- | --- |
| [golden_test.go](../../../codegen/internal/servicerpc/golden_test.go) | `TestGoldenTransport`、`TestGenerationIsDeterministic`、`TestGeneratedSourceIsValidGo`、`TestWireTypesAreUnexported`、`TestAnAffinityMarkerReachesTheGeneratedClient` |
| [halves_test.go](../../../codegen/internal/servicerpc/halves_test.go) | `TestEitherHalfCanBeEmittedAloneIntoAnotherDirectory`、`TestDirAcceptsAnImportPathResolvedInTheOutModule`、`TestTransportHalfImportsCoreOnlyAndAssemblyHalfOwnsTheMods` |
| [parse_test.go](../../../codegen/internal/servicerpc/parse_test.go) | `TestParsesAnAnnotatedInterface`、`TestAnUnmarkedInterfaceIsIgnored`、`TestRefusals`、`TestParsingIsDeterministic`、`TestAnUnsafeTypeInsideAPassedStructIsRefused` |
| [retirement_test.go](../../../codegen/internal/servicerpc/retirement_test.go) | `TestRunRetiresTransportWhenInterfaceMarkerIsRemoved`、`TestRunRetiresOnlyItsAssemblyHalf` |

#### codegen/internal/tablegen

| 文件 | 主要用例 |
| --- | --- |
| [main_test.go](../../../codegen/internal/tablegen/main_test.go) | `TestParseMetaRootUsesTargetProjectModulePath`、`TestUnlabelledFieldsRoundTripThroughGeneratedJSON`、`TestUnknownTableKeyIsRejected`、`TestObjectCSVRejectsMultipleDataRows`、`TestGeneratedLoaderAndObjectConverterMatchSchema` |
| [retirement_test.go](../../../codegen/internal/tablegen/retirement_test.go) | `TestConvertCSVToJSONRetiresOwnedDataAndPreservesManualData`、`TestConvertCSVToJSONRefusesEditedOrLegacyUnownedRetirement`、`TestTableManifestOtherThanV2IsRejected` |
| [rules_test.go](../../../codegen/internal/tablegen/rules_test.go) | `TestReadCSVRecordsEnforcesDeclaredRules`、`TestReadCSVRecordsSkipsTitleTypeAndRuleRows`、`TestWriteGeneratedRefusesToOverwriteWithoutForce`、`TestCheckJSONEnforcesTheDeclaredRules`、`TestRefDeclarationsAreResolvedAtGeneration` |
| [run_test.go](../../../codegen/internal/tablegen/run_test.go) | `TestRunReturnsFlagErrors` |

#### codegen/internal/webroute

| 文件 | 主要用例 |
| --- | --- |
| [retirement_test.go](../../../codegen/internal/webroute/retirement_test.go) | `TestGenerateDirRetiresLastRouteWithoutRemovingManualFile` |
| [webroute_test.go](../../../codegen/internal/webroute/webroute_test.go) | `TestParseJSONRoute`、`TestParseRejectsInvalidHandler`、`TestGenerateRoutes`、`TestGenerateRejectsDuplicateRoute`、`TestGenerateRejectsMalformedPatternsWithoutChangingOutput`、`TestParseReadsHeaderBindingsAndCompression`、`TestGoldenRoutes`、`TestGeneratedRoutesRunAgainstTheRuntime` |

#### robot/action

| 文件 | 主要用例 |
| --- | --- |
| [call_test.go](../../../robot/action/call_test.go) | `TestRegisterCallConventions`、`TestRegisterCallMapFieldAndValidation`、`TestParamsChain`、`TestRegisterCallGuards` |
| [registry_test.go](../../../robot/action/registry_test.go) | `TestActionRegistryRefusesNamelessAndDuplicateActions`、`TestActionRegistryNilAndLookupGuards`、`TestWaitPushRequiresMsgParamAndSession` |

#### robot

| 文件 | 主要用例 |
| --- | --- |
| [context_test.go](../../../robot/context_test.go) | `TestContextRefusesMissingRunnerSessionAndCaptureArguments` |
| [lockstep_test.go](../../../robot/lockstep_test.go) | `TestLockstepBotTransientSinkFailureKeepsTheBatchTail`、`TestLockstepBotSimulateFailureIsTerminal`、`TestLockstepBotPendingApplyIsBounded`、`TestLockstepBotRetainedFramesDoNotAliasCallerPayloads`、`TestLockstepBotRequestsCatchupOnAnyUnhealedGap`、`TestLockstepBotRestoresFromASnapshotAndContinues`。快照恢复另有用例覆盖纯线协议续链、失败终止、取代 pending 帧、传输停住后重试 |
| [robot_impl_test.go](../../../robot/robot_impl_test.go) | `TestKCPDialerEndToEnd`、`TestQUICDialerEndToEnd`、`TestQUICDialerRequiresALPN`、`TestLockstepBotsSurviveThirtyPercentLoss`、`TestLockstepBotRequestsCatchupOncePerGap` |
| [robot_test.go](../../../robot/robot_test.go) | `TestPacketCodecRoundTrip`、`TestSessionCallEchoAndPush`、`TestSessionCloseFansOutToPendingAndWaiters`、`TestTypedKeyAndBlackboard`、`TestCoalescerDedupsAndFlushes` |

#### robot/loadtest

| 文件 | 主要用例 |
| --- | --- |
| [loadtest_test.go](../../../robot/loadtest/loadtest_test.go) | `TestManagerLifecycleAndSingleActiveRun`、`TestAdminCommandsAndReport`、`TestAdminStartGate`、`TestManagerEntryPointsRefuseMissingPartsAndUnknownRuns`、`TestARunCutByItsDurationStopsWithReasonDuration` |
| [threshold_test.go](../../../robot/loadtest/threshold_test.go) | `TestThresholdViolationFailsRun`、`TestThresholdsWithoutSamplesFailTheRun`、`TestQuantileThresholdFailsWhenTheHistogramSeriesWasDropped`、`TestQuantileThresholdJudgesTheObservedCostsNotABucketBound`、`TestThresholdFailureNamesTheThresholdAndTheActualValue` |

#### robot/runner

| 文件 | 主要用例 |
| --- | --- |
| [runner_test.go](../../../robot/runner/runner_test.go) | `TestPoolExecutorRunsEveryRobotOnce`、`TestLoopingExecutorStopsAndCountsCanceled`、`TestStagedRampUpAndDown`、`TestArrivalRateExecutorLaunchesFreshRobots`、`TestRunnerUnknownScenarioFails` |

#### robot/scenario

| 文件 | 主要用例 |
| --- | --- |
| [scenario_test.go](../../../robot/scenario/scenario_test.go) | `TestCombinators`、`TestRandomIsSeededPerRobot`、`TestSpecInterpreterRunsEquivalentTree`、`TestScenarioRegistryRefusesNamelessAndDuplicateScenarios`、`TestSpecRefusesEachBrokenDocumentByMessage` |

#### robot/session

| 文件 | 主要用例 |
| --- | --- |
| [session_test.go](../../../robot/session/session_test.go) | `TestCallReturnsWhenTheWriteBlocksPastItsContext`、`TestALateResponseIsNotDeliveredAsAPush` |

#### robot/transport

| 文件 | 主要用例 |
| --- | --- |
| [dial_test.go](../../../robot/transport/dial_test.go) | `TestWebSocketDialHonorsDialTimeoutAndContext`、`TestWebSocketDialStillReachesARealEndpoint` |

</details>

## 6. 提交改动前的检查

| 改了什么 | 要跑什么 |
| --- | --- |
| 单个包内部 | 这个包的测试 |
| 跨包的行为 | 全仓测试 `go test ./...` |
| 并发相关的代码 | 再加 `-race` 跑一遍 |
| 生成器 | 重新生成后没有漂移，并在正式消费工程里验证 |
| 生成模板 | 重新生成 game-demo，跑 build、vet、test；`go generate ./...` 之后工作区没有改动 |

容量承诺只在有新测量时才改。性能结论看[性能报告](../../performance/README.md)。

## 限制

### 生成工程布局与旧工程

- `services/`、`game/managers`、`game/modules/`、单包的 `game/controllers`、`game/event`、`game/view` 和组件包这些目录规则只对新生成的工程生效；老工程不会被自动迁移，要按新布局手工调整。
- manager 登记点不在 `game/managers` 的旧工程，`roost module add` 会拒绝安装带 `managers` 的模块；这类模块的 manager 要手工登记进工程自己的 manager 列表。
- 老工程实体包里按旧写法声明的组件不会迁移到组件包；需要的话手工改成 `game/components/<包>/` 的写法。
- game-demo 自己手写的包（scene、actor、dungeon、activity 等）还留在原位置，没有挪进 `game/modules/`；参考 demo 布局时以生成器的规则为准。
- 定时器组件里的 `I<Component>Entity` 只是兼容别名，之后会删掉；新代码直接用 `view.<Entity>Entity`。
- 从 `roost.yaml` 删掉 `timers`、`heartbeats` 或 `time_domains` 条目后，对应的生成文件不会自动删除，要手工删掉。

### 解析与 DAO 生成

- 生成器只做语法级解析，拿不到跨包类型信息：嵌套 struct 必须放在同一个 def 目录里，固定长度数组、`chan`、`*map[...]...` 这类字段会在生成期被拒绝，需要改成支持的形状。
- DAO 引用形状检查按语法判断，底层是 slice 或 map 的命名类型认不出来；这种字段的取值方法可能和调用方共用内存，定义里直接写出 slice / map 形状。
- 取值方法交出的非指针嵌套 struct 值，以及 `[]T` / `map[K]T` 里的嵌套值，不在“不与 DAO 共用内存”的保证内；不要直接改这些值，改动经 setter 写回。
- map 的基本类型切片值在 `Range` 时也复制，每个值一次分配；遍历量大时注意这部分开销。
- `dbscope=boot` 的 DAO 在生成期做不了 remote / 预加载的范围检查，由运行期装配校验；`Set<Dao>DbScope` 要在本进程第一次读写之前调用，运行中改范围等于把数据留在另一个库里。
- 本地预加载实体没写 `service=`、又有多个服务装了 nest 和 dataengine 时，生成失败；在 `//roost:entity` 上写 `service=<name>` 指定。
- `roost id entity` 的 category 只存低两位，解码只能给出这两位和工程标记里声明的分类。

### webroute

- webroute 的 `headers=` 绑定的字段不是 `string` 时，生成器不报错，生成文件的赋值行会编译失败；把字段改成 `string`。
- webroute 的 `errors=` 只认本包标识符，生成文件不会加 import；别的包的映射要在路由所在的包里写 `var x = pkg.Mapper` 再引用。

### doctor 与运行期

- doctor 没有针对实体事件的检查，事件监听的问题只在生成时报出。
- doctor 的 `saga-steps:*` 和 `effect-consumer:*` 是文本检查，只能说明接线代码写了，不能证明运行时真的走到。
- doctor 的 `entity-owner` 是源码文本检查，只说明代码里写了调用，不说明运行时走到；`game/` 下的共用代码看不出调用方，不检查。
- 归属服务的 Nest handler 不登记 hotcode，因为实例注册表没有补丁名登记；hotcode 补丁覆盖不到这些 handler。
- 服务装了 heartbeat Mod 后，即使没有实体登记，驱动也每 10ms 走一格，停机预算 `shutdown.total_timeout` 多 3s；不用心跳的服务不要装它。

### 测试

- 需要真实 Mongo 或 NATS 的用例在没设 `ROOST_DATAENGINE_IT_MONGO_URI`、`ROOST_DATAENGINE_IT_NATS_URL` 时会 SKIP，包仍报 ok；要确认这类用例，设好变量后加 `-v` 重跑并看它是 PASS。
- `-short` 会跳过生成整个工程再编译运行的用例；改了生成模板或接线时不要加 `-short`。
