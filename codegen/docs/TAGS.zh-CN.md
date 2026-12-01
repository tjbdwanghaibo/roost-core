# Roost 标记与字段 tag 手册

本文回答“这个标记写在哪里、影响什么、哪些要一起写”。命令参数与部署流程见[命令参考](CODEGEN_REFERENCE.zh-CN.md)，不在这里重复。以当前检出的 core / codegen 为准；`remoteview` 与独立 Remote 请求生成是当前 main 的未发布能力，版本状态见 [CHANGELOG](../../CHANGELOG.md)。

## 1. 先区分三种写法

| 形式 | 写在哪里 | 谁读取 | 示例 |
| --- | --- | --- | --- |
| 注释标记 | 对应类型、函数或接口方法的声明上方 | 生成器；部分由 ID 检查器读取 | `//roost:nest rollback=undo` |
| Go struct tag | 字段类型后的反引号内 | 对应生成器或运行时编码器 | `dao:"nosync" store:"coins"` |
| 项目配置 | `roost.yaml`、服务 YAML | 生成流水线、装配与运行时 | feature、扫描目录、Mod、同步模式 |

注释参数用空格分隔，字段 tag 的内部选项用逗号分隔。标记放在目标声明的文档注释中，最稳妥的是紧贴声明；不要隔一个其他声明，也不要给整个 `type (...)` 共用一个类型标记。只改手写输入，再运行 `roost generate`；不能手改 `*_gen.go`。

特别容易混淆的名字：

- DAO 定义字段上的 `dao:"persist,sync"` 控制字段能力；Entity 成员上的 `dao:"players"` 是 DAO 装配名称。
- DAO 定义字段上的 `entity:"companion"` 声明一个独立 Entity 的数据归属；这个字段不是父 DAO 的存储或同步数据。
- `remoteview:"member"` 决定发布哪些字段；请求中的 `remote:"db.AllianceMemberSnapshot,required"` 决定预取哪种视图。
- `//roost:view group=game` 属于业务 PB 协议分组，与 Remote 视图不是同一功能。
- `//roost:nest sync` 生成同步调用 Sender，不是 EntitySync 开关；`//roost:entity sync=true` 才是实体同步接线。
- `//roost:rpc` 是服务 RPC；`//roost:protocol` / `//roost:msg` 是客户端业务 PB。

## 2. 注释标记速查

下表列推荐拼写；值的限制见后文及对应手册。不是每个标记都需要业务手写，`roost add` 和生成流水线会维护很多声明。

| 标记 | 位置与作用 | 参数 |
| --- | --- | --- |
| `//roost:dao` | DAO 定义 struct；生成事务化读写、持久与同步代码 | `coll`、`db`、`dbscope`、`schema`；或独立 flag `nocoll` |
| `//roost:redisdao` | Redis DAO 定义 struct；生成 Redis 访问包装 | 必需 `key`、`prefix`；可选 `mode`、`key_type`、`version`、`ttl`、`name` |
| `//roost:entity` | Entity struct；生成工厂、装配、生命周期 | `id`、`entityKind`、`category`、`businessPool`、`remote`、`noPersist`、`lifetime`、`sync`、`syncNamespace`、`subjectPacker`、`service`、`preload`、`preload_order`、`snapshots`、`ownership`、`companionOf` |
| `//roost:component type=N` | 组件声明；供 ID 空间检查。组件包写法写在 `game/components/<包>/` 里（2026-11-16 起模块统一用它，2026-11-18 起 `roost add component` 也生成它）；实体包里只剩生成的定时器 / 心跳 / 行为 / 时间域组件（实体的基础设施） | `type` 为组件类型号，按组件分配：同一个组件挂在几种实体上都用同一个号；不代替组件实现、工厂和 Entity 的 `comp` 接线 |
| `//roost:listen` | 实体方法或组件方法；标成实体事件的监听，生成 `<实体>_event_gen.go` 的登记（见[实体事件](#实体事件roostlisten)） | 可选 `priority=<整数>`（-1000～1000，缺省 0，大的先执行） |
| `//roost:mirror` | 手写只读 DTO；生成读取器 | `entityKind`、`coll`，对应拥有者 kind 与 DAO 集合 |
| `//roost:endpoint` | 手写 `Controller.Handle<Protocol>` 方法；持续生成同包 dispatch 转交 | 必需 `nest=<Nest handler>`；可选 `target=<实体>`（handler 收的组件挂在多个实体上时指定寻址哪个实体，`roost add endpoint --target`）；协议名由方法名推导 |
| `//roost:nest` | 业务 handler 函数；生成分发包装、Sender | `target` 或 `targets`（参数是挂在几种实体上的组件窄接口 `view.I<X>Entity` 且这些实体归属不同服务时必须写 `target=<实体>`）、`rollback`、`durability`、`sync` |
| `//roost:proto` | 协议定义文件；指定 PB 包 | `package`、`go_package` |
| `//roost:protocol` | 协议接口 | `group`、`handler`；`controller` / `domain` 是 handler 的替代拼写，推荐只写 `handler` |
| `//roost:msg` | 协议接口方法 | `id`、`name`、`tags`、`handler`（也识别 `controller` / `domain`） |
| `//roost:view` | 协议 struct；覆盖协议分组 | `group` |
| `//roost:table` | 配置表 schema struct | `name`、`file`、`json`、`key`、`side` |
| `//roost:object` | 单例配置 schema struct | `name`、`file`、`json`、`side`、`layout` |
| `//roost:attribute` | 属性 profile struct | `index`、`max` |
| `//roost:web` | HTTP handler | 必需 `method`、`path`、`body`；可选 `headers`、`compress`、`errors`、`status` |
| `//roost:rpc` | 服务接口 / 接口方法 | 接口：`service_type`、`capability`；方法：`affinity`、`route` / `route=<param>`（发往实体的 owner，键是 `int64` 完整 Entity ID，缺省参数名 `target`；见 [CODEGEN_REFERENCE](CODEGEN_REFERENCE.zh-CN.md)）。`shard=` 已移除 |
| `//roost:register` | 导出的包级注册函数 | `phase`、`order` |

`//roost:cache` 是 glsvet 的组件字段检查说明，不是生成器：表示明确允许不参与事务回滚的缓存字段，不能用它把事务状态绕开 DAO。`//go:generate` 与 `//go:build protocoldef` 属于 Go 工具链，也不是 Roost tag。

## 3. DAO：持久、客户端同步与服务端视图

```go
//roost:dao coll=alliances db=main schema=1
type AllianceDao struct {
    Name     string `store:"name" remoteview:"public,member"`
    Bonus    int64  `store:"bonus" dao:"nosync" remoteview:"member"`
    Treasury int64  `store:"treasury" dao:"nosync"`
    Online   int32  `dao:"nopersist,sync" store:"online"`
    Scratch  int64  `dao:"nopersist,nosync" store:"scratch"`
}
```

此处 Name 默认持久并允许客户端同步；Bonus 不进客户端同步，但会进入服务端 member 视图；Treasury 不进入任何声明的 Remote 字段视图。字段资格不等于网络授权：接收方、订阅与权限仍要业务接线。

### DAO 类型参数

| 参数 | 含义与缺省 |
| --- | --- |
| `coll` | 持久集合名，与 Entity 的 DAO 成员 tag 对应 |
| `db` | 逻辑数据库名，例如 `main`；不是 Mongo 物理库名 |
| `dbscope` | `global`（默认）、`sid`（按服分库）或 `boot`（进程起服时选：缺省按服分库，起服装配调用生成的 `Set<Dao>DbScope(dataengine.DatabaseGlobal)` 改成共用；用于同一个 DAO 在不同部署里归属不同的数据，例如 game-demo 的地形按地图归属——单服的图 sid、跨服分区的图 global。要在本进程第一次读写它之前设，运行中不改） |
| `schema` | 正整数，默认 1；持久文档须匹配当前版本，不自动迁移 |
| `nocoll` | 无集合 DAO；不能同时写上述存储参数，字段必须明确非持久 |

`redisdao` 的 `mode` 默认 `ref-hmap`，也支持 `raw`；`key_type` 可由字段路径推断，`ttl` 用 Go duration。它不是给普通 Mongo DAO 换权威存储的开关，也不支持下面的 `remoteview`。

### DAO 字段 tag

| 写法 | 持久 | 客户端 Sync | 说明 |
| --- | --- | --- | --- |
| 没有 `dao` tag | 是 | 是 | 必填的 `store` 不改变此缺省 |
| `dao:""` / `dao:"persist"` / `dao:"sync"` | 是 | 是 | 两项分别默认开启；正向标记不关闭另一项 |
| `dao:"persist,sync"` | 是 | 是 | 明确两项都开 |
| `dao:"nosync"` | 是 | 否 | 只持久 |
| `dao:"nopersist"` / `dao:"nopersist,sync"` | 否 | 是 | 只同步 |
| `dao:"nopersist,nosync"` | 否 | 否 | 仍生成事务化 mutator、参与回滚 |
| `dao:"-"` | 否 | 否 | 完全排除，不是“只参与回滚” |
| `dao:"map=fast"` | 是 | 是 | 辅助选项不改变默认值；`small` 默认，另有 `fast`、`sharded` |
| `store:"coins,omitempty"` | — | — | 显式持久 / wire 字段名；选项只支持 `omitempty` |
| `remoteview:"public,member"` | 必须是 | 独立 | 将该字段加入两个服务端只读 Snapshot |
| `entity:"companion"` | 不属于父 DAO | 不属于父 DAO | 引用独立 DAO 定义，由生成器建立普通伴生 Entity |
| `entity:"companion,remote=managed"` | 不属于父 DAO | 不属于父 DAO | 引用独立 DAO 定义，由生成器建立 managed 伴生 Entity |

`persist` 与 `sync` **各自默认开启**，只有 `nopersist` / `nosync` 才关闭对应能力；`persist,nopersist`、`sync,nosync` 等矛盾组合仍拒绝。`store:"-"` 不用于排除 DAO 字段；名字不能以 `_` 开头、不能重复。每个生成字段必须显式声明 `store`，没有 snake_case 回退；DAO 输入不再接受 `bson`。

**这些开关只写在 DAO 顶层字段上。** 嵌套类型的全部字段随所在顶层字段整体落库、整体编进同步补丁，嵌套字段没有自己的持久 / 同步；在嵌套字段上写 `persist` / `nopersist` / `sync` / `nosync` 生成期报错（报错点名类型与字段）。v1.47 之前这类写法被接受却不生效，标了 `nosync` 的嵌套字段照样下发给客户端。要让一部分嵌套状态不同步或不落库，把它拆进另一个嵌套类型、挂到单独的顶层字段上，在那个顶层字段写开关。嵌套字段上 `map=...` 与 `dao:"-"` 照常可用。

升级生成器时复核手写定义：旧规则下的 `dao:"persist"`（只持久）改成 `dao:"nosync"`，旧 `dao:"sync"`（只同步）改成 `dao:"nopersist"`；原来单写 `nopersist` 而两项都不需要的字段改成 `nopersist,nosync`。新规则不按旧版本解释 tag，私有字段必须明确 `nosync`。`module.yaml` 的 `state[].dao` 复用同一解析器与默认值，也必须这样复核。仓内模块清单、模板、夹具与使用示例已按原来的能力范围调整。

### Remote Snapshot 的生成边界

`AllianceDao` 的上述声明生成同包的 `AlliancePublicSnapshot` / `AllianceMemberSnapshot`，以及 `PublicSnapshot()` / `MemberSnapshot()`、深拷贝和解码器。字段标记只接受小写 snake_case 视图名；不能空项或重复。

- 只能标记持久 Mongo DAO 的导出顶层字段。不能标记 `nocoll`、非持久、跳过字段或 Redis DAO。
- 标记一个嵌套结构字段，会包含该嵌套结构中的持久字段；不是只选同名 tag 的嵌套字段。嵌套字段本身不能再标 `remoteview`，敏感数据应拆分结构。
- 普通 Entity、普通伴生和 managed Entity 都使用这个声明。生成器登记解码器并派生需要的运行时装配；本地视图随 DataEngine WAL / outbox 发布，managed 视图随 Remote 提交发布。无关字段改变不更新该视图；删除实体会失效全部视图。
- Mirror 沿用权威实体的完整 EntityID 和 Kind，用 scope 区分字段视图，不分配新的 UniqueID 或 Mirror Kind。声明视图不改变原实体的写所有权。
- 视图载荷是完整 BSON Snapshot，并非客户端 PB 增量；客户端 EntitySync 仍走既有 PB 路径。
- 视图名称不是权限系统；不生成跨 DAO 聚合或派生计算。改字段形状会改变视图 schema，不兼容旧快照，也不自动重建已有缓存。

完整类型范围、注册、版本水位和升级边界见 [Remote 指南](../../docs/framework/guide/05-remote-mirror.md)。

### 必填的 store 键与变更告警（v1.40.0 起）

`//roost:dao`（Mongo 或内存 DAO）及其嵌套类型使用必填的专用 `store` tag 声明稳定键，推荐数字短键；业务代码仍用可读的 Go 名称：

```go
//roost:dao coll=players db=game schema=2
type PlayerDao struct {
    Experience int64                 `store:"1"`
    Equipment  map[int64]*Equipment   `store:"2"`
}

type Equipment struct {
    Strength int32 `store:"1"`
    Quantity int32 `store:"2"`
}
```

- 存入 Mongo 的键是字符串 `"1"`、`"2"`，不是 PB varint 编号；嵌套更新如 `2.7.1`，含义是 Equipment[7].Strength。
- 显式键允许原有字母开头标识符，或无前导零的正十进制数字；拒绝 `0`、`01`、`1name`、`.`、`$`、框架保留 `_` 前缀和同一类型内重复键。嵌套类型可以独立从 1 编号。
- `store` 对每个生成 DAO / 嵌套字段必填，包括 nocoll、nopersist；`dao:"-"` 排除的字段和 `entity` 关系声明例外。关系字段不能同时写 `store` / `dao` / `bson` / `remoteview`，数据字段的规则写在目标 DAO 中。缺失、空值或重复键立即报错。生成物内部仍输出 Mongo 驱动需要的 `bson`，业务定义不得直接写 `bson`。
- 由业务维护稳定编号，不按字段顺序自动分配；也允许显式字母键。仓内已有定义保留原物理键，不在换 tag 时隐式重编号。删字段后不要把它的键复用于另一种含义；改 Go 名可以保留原键。
- 已有 DAO 改键必须手工提升 `schema=` 并离线迁移所需数据，或使用新库；生成器不自动提升 schema，不兼容读旧键。只把 `bson:"原键"` 改写为 `store:"原键"` 不改变数据格式。
- PB 字段名/编号仍由同步定义生成，`store:"1"` 不等于 PB field 1，也不会进一步缩小 PB。通用 `SyncFields().WireName` / `Values()` 的字典键沿用 BSON 名，按字符串选字段的 Profile 或业务消费者要一同更新。
- 节省的是重复字段名、更新路径和未压缩 BSON 字节；不能据此承诺 Mongo CPU、磁盘或端到端 TPS 等比例改善。详见[对照报告](../../docs/performance/DATAENGINE-PERSIST-PATHS.md)。

重新生成时，键或 `omitempty` 变化会打印 `WARN: <类型>.<字段>: store tag changed "旧值" -> "新值"`，包含 schema/消费端检查提示。同类型字段交换键、嵌套字段及非持久字段也会报警；改 Go 字段名但保留相同键不报警。仅报警，不自动改数据或提升 schema；声明校验失败不会覆盖上一次产物。

告警比较输出目录中上一次生成的持久/回滚结构体和嵌套文档，须把生成物纳入版本控制。首次生成、删除基线或换到无基线目录无法判断历史变化；同一定义第二次生成不再重复报警。它不是运行期监控服务，也不维护跨所有 Git 历史的编号账本。此规则不改 `//roost:redisdao` 包装器或手写 Mongo 编解码结构体。

## 4. Entity：装配与执行策略

```go
//roost:entity id=1 entityKind=EntityKindPlayer category=entity.EntityCategoryOther businessPool=short
type Player struct {
    *entity.EntityBase
    entity.ComponentManager
    entity.DaoManager
    profile *ProfileComponent `comp:"CompTypeProfile"`
    dao     *db.PlayerDao      `dao:"players"`
}
```

这是结构示例，组件工厂、kind 常量和 import 由工程定义；优先通过 `roost add entity/component/dao` 创建完整接线。

| 参数 / tag | 含义 |
| --- | --- |
| `id` / `entityKind` / `category` | 类型编号、kind 表达式、category 表达式；必须与注册的 kind/category 一致 |
| `companionOf=Archive` | 可选，当前工程 `game/entities/<包>` 中唯一的主实体结构体名。两种实体均需可导出的类型与包内 kind 常量；不要求 Remote。只声明类型对，不会自动创建实例；任一端不能是 `ownership=shared` |
| `businessPool=short` | 默认短业务池；`long` 为长业务池。多目标有 long 则整条消息走 long；io 不是业务池 |
| `remote=managed` | Remote 托管，配套 `RemoteEntityBase`、Remote category 与运行时 Mod；普通实体用 `none` |
| `noPersist=true` | 声明实体不持久；不代替 DAO 字段逐项表达意图 |
| `lifetime` | `ephemeral`、`runtime_rebuild`、`persisted_hot_cold`、`resident`、`remote_managed`；应与实际持久与 Remote 模式一致 |
| `sync=true` | 生成 EntitySync builder 接线 |
| `syncNamespace` | 同步 wire namespace |
| `subjectPacker` | packer 工厂表达式；只有 `sync=true` 时可写 |
| `service` | 归属服务：只有这个服务写这个 kind（见下段）。不写时保持原行为，任何带 Nest 的服务都能写 |
| `preload=startup` | 起服预加载：归属服务起服时加载持久 owner 是本 sid 的这个 kind 的全部实体并登记路由。只能写在 `remote=managed` 且声明了 `service=` 的实体上；不写就按需冷加载 |
| `snapshots=none` | 不写、不发布 Remote 快照（缺省 `published`）：提交只写 DAO 文档，没有 `_remote_entity_snapshots` 文档、L2 条目与兴趣广播。只能写在 `remote=managed` 上；指向它的 `//roost:mirror` 在生成期被拒，运行期读它的 Mirror / RemoteViewRef 报 `entity.ErrRemoteSnapshotsDisabled`。owner 冷加载、接管、迁移、缩容都读 DAO 集合与所有权记录，不受影响；只给没有任何读方的 kind 用（game-demo 的联盟守卫 `AllianceMember`） |
| `ownership=shared` | 共享 kind（缺省 `exclusive`）：这个 kind 的每个实体生来就是共享模式——第一次认领（写准入的首写认领、`ClaimRemoteOwnership`）一条插入就写成共享的所有权记录，没有“先独占认领、再切共享”的中间态，两个进程同时第一次写都成功；不能退出共享（`LeaveRemoteSharedMode` 拒绝）。生成的登记调 `entity.DeclareRemoteSharedKind`。只能写在 `remote=managed` 上；每次读写都走共享准入（分布式锁 + 写许可），只给“多个进程都要写、没有天然 owner”的实体用（facebook 模块的 `Facebook`）。契约见 [REMOTE_ENTITY“共享 kind”](../../docs/framework/REMOTE_ENTITY.md#共享-kindownershipshared) |
| `comp:"CompTypeProfile"` / `comp:"bag.CompTypeBag"` | 组件类型号表达式：不带包名是实体包里的组件，带包名是组件包写法（字段类型 `*bag.Component`，类型号与工厂登记在组件包里，见下段）；可加 `,cold` 声明按需初始化 |
| `dao:"players"` | DAO 装配名称；可加 `,cold` 声明按需初始化，不是 DAO 定义字段的能力选项 |

### DAO 声明的伴生：定义后自动装配

```go
//roost:dao coll=players db=game
type PlayerDao struct {
    Name string `store:"1" remoteview:"public"`
    Inventory *PlayerInventory `entity:"companion"`
    Activity *PlayerActivity `entity:"companion,remote=managed"`
}

//roost:dao coll=player_inventory db=game
type PlayerInventory struct {
    Items []int64 `store:"1"`
    Equipment []int64 `store:"2" remoteview:"public"`
}

//roost:dao coll=player_activity db=game
type PlayerActivity struct {
    Score int64 `store:"1" remoteview:"public"`
    RewardLog []int64 `store:"2" dao:"nosync"`
}
```

一个被引用的 DAO 定义对应一个伴生 Entity，多个字段留在同一个 DAO；不是每个切片元素一个 Entity。关系字段只描述结构，不生成父 DAO 的数据、副本、getter 或 setter。父 DAO 必须挂在工程中唯一的主 Entity 上。目标必须有独立的持久 DAO / 集合；不能重复归属、形成链或环、与手写同名实体冲突。

运行 `roost generate` 后，`game/entities/playerinventory/entity_declared.go` 与 `game/entities/playeractivity/entity_declared.go` 是生成的实体骨架，其工厂、生命周期、view 接口和总 registry 继续由正式生成链路维护。业务方法写在同包 `business.go`，不要修改生成骨架。类型名从 DAO 名移除末尾 `Dao` / `DAO` 得到；例如 `PlayerInventoryDao` 与 `PlayerInventory` 都对应 `PlayerInventory`，两者不能同时声明。

普通伴生随主 Entity 创建、恢复并挂接。managed 伴生在进入普通 Nest handler 前由 I/O 阶段准备，拿到独占写许可后挂接；handler 内不做网络等待。业务无须手工注册关系、创建子实体或调用 Attach；声明关系也不能手工 Detach。managed 主 Entity 的伴生必须同为 managed；`ownership=shared` 不参加伴生关系。权限和生命周期细节见 [DAO Entity 关系](../../docs/framework/DAO-ENTITY-RELATIONS.md)。

两种伴生均沿用主 Entity 的 UniqueID，由各自 Kind 得到不同的完整 EntityID；`entity.CompanionID(principalID, childKind)` 计算地址，Mirror 直接使用该完整地址。Kind 由工程 `ids.entity` 范围分配并保存在 `db/companion_manifest.json`，删除声明也保留占号，`roost id next/check` 与新增类型共用这份占号。该文件必须入库，不能删除以重新分号。

`remoteview` 写在主 DAO 或目标 DAO 的真实数据字段上即可生成相应 Mirror 能力。生成器按所属服务推导 Remote / Mirror 运行时与接线；服务依赖仍需正确配置并启动。它不产生新的权威 Entity，也不会让普通本地 Entity 变成 managed。

### 手写实体之间的显式伴生

例如 `Archive` 和 `Journal` 是两个普通本地实体，只在 `Journal` 上写 `//roost:entity entityKind=EntityKindJournal companionOf=Archive`。`roost generate` 在工程 `internal/registry` 的 `post` 阶段登记这对类型（已完成两端 kind 与 builder 注册）；不会让 `journal` 导入 `archive`，所以主实体的业务方法仍能使用子包。主名不能指向自身、另一个伴生实体或多个同名实体；两端显式声明不同 `service` 时拒绝生成。

```go
// principal 已在当前 manager 中，传的是完整 ID 而不是 UniqueID。
child, err := journal.CreateJournalForPrincipal(access, principal.ID())
if err != nil { return err }
// 使用新建的 child；不要再为它分配 unique。
```

在有权访问该域的 Nest handler 中取已挂接的对象，不加载也不创建：

```go
child, err := entity.GetCompanion[*journal.Journal]()
if err != nil { return err }
```

创建失败要处理 `err`；这不是 GetOrCreate。新对象沿用主实体的 unique，只换 kind，完整 ID 不相等。子实体仍是独立的实体。只计算地址用 `entity.CompanionID(principal.ID(), journal.EntityKindJournal)`，地址不是访问或挂接授权；普通 `NewJournal` / lifecycle 入口也不是“创建并挂接”的替代。未声明 `companionOf` 的项目不生成配对或 helper。

两端均为普通本地 kind 时，`CreateJournalForPrincipal` 新建并挂接。**任一端为 `remote=managed` 时，创建成功只表示子实体已创建、关系已声明，尚未挂接**（`CompanionDetached: true`）。随后须在覆盖两端且已获相关 Remote 实例独占写许可的 Nest handler 内显式调用 `entity.AttachCompanion(child.ID())`，待事务成功后才生效；不能用直接的 manager 调用、主 ID 或本地存在的对象代替写许可。`ownership=shared` 不能参与这种配对：主实体或伴生任一端写了 `ownership=shared`，`roost generate` 在生成期拒绝并指出是哪一端（运行期 `RegisterCompanionKind` 同样拒绝共享 kind）。

### 实体归属服务

`service=<name>` 只在实体标记上声明一次（不在 `roost.yaml` 再写一份）。取值必须是 `roost.yaml` 声明的业务服务、带 Nest；`remote=managed` 时还要有 `remote_entity`，否则 `roost generate` 报出实体与服务名。声明之后：锁住这个 kind 的 `//roost:nest` handler 只在归属服务的 Nest 引擎上注册（生成 `Register<File>NestHandlersOn(mgr)`，由 `internal/registry/ownership_gen.go` 的 `NewOwnedNestHandlersMod` 在归属服务的 Provide 里注册），别的服务发过去得到“handler 未注册”；`remote=managed` 的归属 kind 进 `ForeignKinds(service)`，每个装 `remote_entity` 的服务的 RemoteEntityMod 带 `WithForeignKinds(registry.ForeignKinds("<service>")...)`，别的服务的进程认领与写许可前被拒（`entity.ErrRemoteKindNotOwned`）；本地 kind 的 `service=` 只影响 handler 注册；doctor 的 `entity-owner` 检查别的服务构造了它的 Sender 或用了它实体包的 lifecycle（`LifecycleFromRegistry` / `NewLifecycle`，v1.47.0 起由 generate 生成）。一个 handler 锁住两个不同服务的 kind、同一源文件里 handler 归属不一致、方法 handler 或原生步骤 handler 锁住归属 kind、同一实体包里两个实体声明不同服务，都在生成期拒绝。改了 `service=` 先 `roost project sync` 再 `roost generate`（bootstrap 与生成物不一致时 generate 拒绝并给出这条命令）。

归属服务拥有的 `remote=managed` kind 在实体加载后登记 Redis 路由（`registry.RouteKinds("<service>")`），它们之中写了 `preload=startup` 的起服预加载（`registry.PreloadKinds("<service>")`）；两份列表都在 `ownership_gen.go`，与 `ForeignKinds` 同一次扫描（联盟服务方案 §2.7）。路由是方法级策略：标了 `//roost:rpc route` 的方法要求它所在 rpc 的拥有者托管这类 kind，不标 route 的 rpc 不受影响（见 [CODEGEN_REFERENCE](CODEGEN_REFERENCE.zh-CN.md)）。

### 组件包写法与 view 窄接口（2026-11-16 起）

模块的组件统一写在 `game/components/<包>/`：`//roost:component type=N`、`CompType<X>` 常量和 `entity.RegisterComponentFactory` 都在组件包里，实体结构体直接挂 `bag *bag.Component \`comp:"bag.CompTypeBag"\``，不再在实体包里声明 `type BagComponent = bag.Component` 别名与 `I<X>Entity`。模块清单（`module.yaml`）用 `component_package: game/components/<包>` 告诉安装器按这种写法挂字段；同一个组件挂在几种实体上只用一个类型号（activity 挂在 Player、ActivityWorld、Alliance 上）。

`game/view` 里组件的 `<X>Holder` 接口：方法名等于 `<X>`、返回 view 类型的是访问器，其余是**宿主方法**（组件要求实体提供的东西，如 `BagState() *db.BagState`、`ActivityScope() string`）。`roost generate`：

- 给每个 `<X>Holder` 生成窄接口 `view.I<X>Entity{ entity.IThreadSafeEntity; <X>Holder }`（`game/view/holder_entities_gen.go`），给 Nest handler、endpoint 当参数类型；实体总接口仍是 `view.<E>Entity`。窄接口名与手写的 view 类型重名时生成失败。
- 宿主方法只是交出实体 DAO 里的一个字段时，在 `<实体>_gen_wire.go` 里写出实现（同类型字段先认同名，结构体再认“组件名 + 字段名”，再按类型找唯一字段；基础类型只认完全同名）；有歧义或找不到时留给手写，写在 `game/entities/<实体>/<模块>.go`。接线末尾生成 `var _ view.<E>Entity = (*E)(nil)`，漏实现在编译期报出，上方注释列出要手写的方法。
- `<X>Comp()` 仍返回字段的具体类型，只给生成的接线与实体包内部用；handler、组件与联动经 view 访问器 `target.<X>()` 调用。要取回具体组件（带组件包类型、进不了 view 的方法）时用组件包自己的 `Of(holder)`（`activity.Of`、`combat.Of`、`matchmaking.Of`）。

Nest handler 收 `view.<E>Entity` 时归属就是实体 E 的服务；收 `view.I<X>Entity` 时按挂载这个组件的全部实体确定归属：都在同一个服务就用它，不同服务时生成失败，要求写 `//roost:nest target=<实体>`。endpoint 同理：`//roost:endpoint nest=<H> target=<实体>`（`roost add endpoint --target`）；handler 自己的 `target=` 对得上实体时 endpoint 沿用，两处写成不同实体时报错。

### 实体事件：`//roost:listen`

```go
// game/event/profile.go（profile 模块带来）
type ProfileLevelUp struct{ From, To int32 }

// game/components/task/task_profile.go（task 与 profile 都装了时由 task/with/profile 带来）
//roost:listen priority=10
func (c *Component) OnProfileLevelUp(ev event.ProfileLevelUp) error {
    return c.Report("profile.level_up", int64(ev.To-ev.From), fctx.NowMilli())
}
```

- **能标在哪**：实体类型的方法、实体包里组件的方法、实体挂载的组件包（从 `comp:"<包>.CompTypeX"` 解析出的包）里组件的方法。组件挂在几种实体上，每种实体的 `<实体>_event_gen.go` 各登记一次。
- **签名**：只有一个参数，类型是 `game/event` 里的结构体（按值），返回 `error`。监听哪个事件由参数类型决定；方法名约定 `On<事件名>`。同一接收者对同一事件只能有一个监听。
- **`priority=N`**：整数，-1000～1000，缺省 0，大的先执行；同优先级时实体自己的监听先，再按组件初始化顺序（类型号升序），同一接收者按方法名。顺序在生成时排好，生成文件里每条登记旁注 `// priority=N`。
- **生成期报错**：签名不对、标在普通函数上、接收者既不是实体也不是被挂载的组件、同一接收者对同一事件多个监听、`priority` 不是整数或越界、未知选项；组件包里的组件带监听而有实体按旧写法（实体包别名 + `comp:"CompTypeX"`）挂它（13161a23 起报错，列出这些挂载）。
- **只提示**：组件有监听但工程里没有实体挂载它；`game/event` 里的事件没有任何监听；`Publish(event.X{...})` 与监听之间构成环（`hint: event cycle …`）。
- **语义**：同一实体、同一笔事务、同步、立即深度优先；错误必须原样外传；拦截类事件的监听只读；三道运行时上限；memory 与 `rollback=none` 里错误外传但修改不撤销。完整契约见 [Nest 与实体 §3A](../../docs/framework/guide/02-nest-entity.md#3a-实体事件)。
- **新玩法要联动别的模块时先找现成事件**（`game/event/*.go`），在自己的组件上写监听；不要改发布方的文件，也不要再写一张 `OnXxx` 登记表。

`remote=mirror`、`lifetime=mirror_cache` 不再生成实体。读已有完整 DAO 镜像时用 `//roost:mirror entityKind=... coll=...` DTO；按字段发布视图时用上一节的 `remoteview`。旧 `syncPacker` / `syncTopic` 不应使用，当前对应 `subjectPacker` / `syncNamespace`。

## 5. Nest 与 Remote 请求

```go
//roost:nest rollback=undo
func handlerRename(target view.IProfileEntity, name string) error {
    // 经 view 访问器调组件，组件经 DAO setter 改状态；进入时目标已加锁。
    _, err := target.Profile().Rename(name)
    return err
}
```

| 选项 | 缺省 / 合法值 | 意义 |
| --- | --- | --- |
| `target` / `targets` | 自动推断；显式可写单个 / 逗号分隔目标 | 声明调度、锁定的实体参数；推断识别类型名含 Entity 的参数及其切片。参数是 view 类型时 `target=<实体名>` 还决定 handler 归哪个服务（见上一节） |
| `rollback` | 默认 `state`；另有 `undo` | 全状态回滚或 setter 逆操作回滚 |
| `durability` | 默认 `async`；`memory`、`async`、`strict`、`pipelined` | 内存、WAL 准入、严格持久确认、流水线持久确认 |
| `sync` | 默认不启用 | 生成同步 Sender；不决定数据同步频率 |

`strict` 的本地 WAL 持久不等于 Mongo 已投影；`pipelined` 仍受运行时适用范围与准入约束，不是给任意 handler 加上的性能开关。原生 Saga 步骤要求 `strict` 或 `pipelined`。具体执行顺序见 [Nest 业务执行模型](NEST_RUNTIME.zh-CN.md)。

### PB 参数可由类型识别，不新增 tag

单玩家 handler 可直接接收 `*pb.AddGoldRequest` 并返回 `(*pb.AddGoldResponse, error)`，再用 `roost add endpoint AddGold --handler player` 创建转交代码。目标仍取认证会话，业务时间仍由 Nest 注入；只有当前协议、当前工程 PB 包的指针类型才匹配。手写入口不覆盖；新建标准 endpoint 上自动附加 `//roost:endpoint nest=AddGold`，用于持续生成独立的 `*_endpoint_gen.go` 转交。示例、所有权与空响应边界见[命令参考：PB 请求与响应直接接入 Nest](CODEGEN_REFERENCE.zh-CN.md#pb-请求与响应直接接入-nest)。

### 请求字段：`remote`

以下放在扫描范围内的共用请求包，例如 `game/requests`；**请求 struct 不需要额外的 `//roost` 标记**。

```go
import (
    "example.com/game/db"
    "github.com/tjbdwanghaibo/roost-core/framework/entity"
)

var _ db.AllianceMemberSnapshot // tag 不算 Go import 使用

type AllianceRead struct {
    AllianceViewRef entity.RemoteViewRef `remote:"db.AllianceMemberSnapshot,required"`
}
```

生成 `RemoteAccess()`、`Alliance()` / `MustAlliance()`；同一个请求可供多个 handler 和 Sender 使用。Nest 在 I/O 池准备视图，业务池访问器读取已准备快照；不赋予 Remote 写权限。

| tag 内容 | 缺省与用途 |
| --- | --- |
| `db.AllianceMemberSnapshot` | 必填的 Snapshot 类型，使用源文件的包别名 |
| `required` | 缺省可选；启用后缺失视图不能继续执行 handler |
| `consistency=monotonic` | 默认；也支持 `cached`、`strong`，实际保证由正式 resolver 提供 |
| `alias=alliance` | 预取键别名；默认从字段名去掉 Ref / ViewRef 等后缀推导 |
| `accessor=Alliance` | 生成访问器名；默认从 alias 推导 |
| `min_version=req.Version` | 最低版本表达式；未写则取引用中的 Version |
| `ttl_ms=1000` | 缓存 TTL 毫秒表达式 |
| `tenant=req.Tenant` / `policy=req.Policy` | 租户 / 策略表达式，交给 resolver |
| `allow_stale` | 允许陈旧结果的请求意图，仍受一致性模式和 resolver 约束 |

表达式中的请求接收者固定叫 `req`，不能写 handler 的局部参数名。不要用当前 Entity 总版本要求一个没有变化的字段视图；最低版本应来自已观察的该视图水位。`remote:"...,write"` 不支持；写入需声明真正的 Remote Entity 目标。`required` 不是公会成员权限校验。

## 6. 业务 PB、HTTP 与服务 RPC

### PB

```go
//roost:proto package=game.protocol go_package=example.com/game/protocol/pb;pb

//roost:protocol group=game handler=player
type GameProtocol interface {
    //roost:msg id=10001 tags=local
    Ping(PingRequest) PingResponse
}

type PingRequest struct { ClientTime int64 `pb:"1"` }
type PingResponse struct { ServerTime int64 `pb:"1"` }
```

`pb:"N"` 是字段号，不是消息号；`pb:"-"` 排除字段，`pb:"N,oneof=choice"` 声明 oneof 分组。字段号与消息 ID 各自查重，不能随意重排。`tags=local` 是协议分类元数据，不等于自动授权。只有请求参数的方法表示客户端推送，只有返回值的方法表示服务端通知。

### HTTP

```go
//roost:web method=POST path=/player/query body=json headers=Authorization:Token status=200
```

`method` 支持 GET / POST；GET 用 `body=raw`，JSON 模式用 `body=json`。`headers` 为逗号分隔的 `头名:字段名`，覆盖 JSON 中对应 string 字段，缺头时写空串。`compress=gzip` 按客户端支持和响应大小压缩；`errors` 指向本包错误映射器；`status` 为 2xx 或 `response`。handler 签名与完整示例见[命令参考](CODEGEN_REFERENCE.zh-CN.md)。

### 服务 RPC

接口声明用 `//roost:rpc service_type=mail capability=service.mail`，方法可写 `//roost:rpc affinity=playerID` 或 `affinity=request.Key()`。裸 affinity 参数要求 string；接口方法首参为 context，参数和返回值需命名。

**不支持**方法级 `reliable`：它虽出现在解析词表中，但后续校验明确拒绝；JetStream 通过 owner / client 的 `nats.rpc.transport=jetstream` 配置。不要把“解析器认识这个词”当成“业务可以使用”。

## 7. 配置表与属性

| 所在定义 | 标记 / tag | 用途 |
| --- | --- | --- |
| 配置表 struct | `//roost:table name=monster file=monster.csv json=monster.json key=ID` | 多行表，key 是 Go 字段名 |
| 单例配置 struct | `//roost:object name=world file=world.csv json=world.json` | 最多一行 |
| 配置字段 | `csv:"id" json:"id" title:"编号"` | CSV 列名、JSON 键、策划标题 |
| 配置字段 | `required:"true" unique:"true"` | 键须存在且非 null、唯一值；required 不等于禁止数值 0 |
| 配置字段 | `min:"1" enum:"a\|b\|c" ref:"monster"` | 下限、枚举、引用目标表主键 |
| 配置字段 | `parser:"json"` | 当前实现只按是否非空选择 JSON 解析，不按 tag 内容寻找自定义 Go 函数；推荐统一写 json |
| 配置表 / 单例 struct | `side=c` / `side=s` | 整表只给客户端（服务端不登记）/ 只给服务端（不导出），见[参考 §9.2](CODEGEN_REFERENCE.zh-CN.md#92-按端分组竖排键值表index-与注释行) |
| 单例配置 struct | `layout=kv` | 竖排键值 CSV：`key,value,note`，一行一个字段 |
| 配置字段 | `side:"c"` / `side:"s"` | 只给客户端（服务端结构体里保留、值为零值）/ 只给服务端；主键不能带 |
| 配置字段 | `index:"true"` / `index:"<名字>"` | 非唯一二级索引，生成 `<Type>By<Index>(v)`；只用于 table 的 string / 整数 / bool 字段 |
| 属性 profile | `//roost:attribute index=1 max=64` | 属性编号起点、最大字段数 |
| 属性字段 | `attr:"hp"` / `attr:"-"` | 属性名 / 排除字段；省略名称用 snake_case |

表头和 JSON 键大小写敏感；规则在 CSV 转换与运行时加载 / reload 都检查。cfggen 使用 YAML schema，不使用 tablegen 的 Go tag，两套输出不能混用。属性只支持整数，profile 需声明 `dirtyMask uint64`；`_Power` 这样的下划线方法表示派生公式，不需要新的字段 tag。

## 8. 注册、生成与排错

```go
//roost:register phase=component order=-10
func RegisterComponents() error { return nil }
```

注册函数必须导出、包级、无参数，返回空或单个 error。执行阶段顺序为 `pre → kind → config → component → entity → protocol → nest → route → post`；同阶段按 order（默认 0）再按稳定顺序排列。生成器自己的注册函数通常已经带标记，业务不要重复注册。

推荐检查顺序：

1. 确认标记放在正确声明上，定义文件属于 `roost.yaml` 配置的扫描目录，feature 已启用。
2. 先生成 DAO，再 Entity，再 Nest；使用 `roost generate` 管理依赖顺序。
3. 检查 Snapshot / DTO import：tag 不算 Go 代码引用；共享请求不要定义在 handler 包造成 Sender 导入环。
4. 运行 `roost generate --check`、`roost id check`、工程编译与对应场景；生成成功不代表运行时 Mod、resolver 或授权已经接好。
5. 修改字段、schema、编号前检查存储 / 网络影响；不靠保留旧生成文件兼容旧格式。

维护本文时核对[注释参数词表](../internal/marker/options.go)与所属解析器：DAO 的 [parse](../internal/dao/parse.go) / [remote_views](../internal/dao/remote_views.go)、Entity 的 [parse](../internal/entity/parse.go)、Nest 的 [parse](../internal/nest/parse.go)、Protocol 的 [parse](../internal/protocol/parse.go)、配置表的 [main](../internal/tablegen/main.go)。词表只定义语法，具体生成器还会做类型与语义拒绝；不要把未支持的键写成可用能力。
