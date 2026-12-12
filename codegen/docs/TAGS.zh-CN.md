# Roost 标记与字段 tag 手册

这本手册讲每个 `//roost:` 标记和字段 tag 写在哪里、影响什么、哪些要一起写。写 DAO、Entity、Nest handler、协议或配置表时，拿不准该写哪个标记就查这里。命令参数和部署流程在[命令参考](CODEGEN_REFERENCE.zh-CN.md)里，这里不重复。

## 1. 三种写法

| 形式 | 写在哪里 | 谁读取 | 示例 |
| --- | --- | --- | --- |
| 注释标记 | 对应类型、函数或接口方法的声明上方 | 生成器；部分由 ID 检查器读取 | `//roost:nest rollback=undo` |
| Go struct tag | 字段类型后的反引号内 | 对应生成器或运行时编码器 | `dao:"nosync" store:"coins"` |
| 项目配置 | `roost.yaml`、服务 YAML | 生成流水线、装配与运行时 | feature、扫描目录、Mod、同步模式 |

注释标记的参数用空格分隔。字段 tag 内部的选项用逗号分隔。

标记写在目标声明的文档注释里，最好紧贴声明。中间不要隔着别的声明，也不要让整个 `type (...)` 块共用一个类型标记。

只改手写的输入，然后运行 `roost generate`。不要手改 `*_gen.go`。

下面几组名字容易混：

- DAO 定义字段上的 `dao:"persist,sync"` 控制字段能力。Entity 成员上的 `dao:"players"` 是 DAO 装配名称。
- DAO 定义字段上的 `entity:"companion"` 声明的是另一个独立 Entity 的数据归属。这个字段不是父 DAO 的存储或同步数据。
- `remoteview:"member"` 决定发布哪些字段。请求里的 `remote:"db.AllianceMemberSnapshot,required"` 决定预取哪种视图。
- `//roost:view group=game` 是业务 PB 的协议分组，和 Remote 视图无关。
- `//roost:nest sync` 生成同步调用的 Sender。实体同步接线要写 `//roost:entity sync=true`。
- `//roost:rpc` 是服务 RPC。`//roost:protocol` 和 `//roost:msg` 是客户端业务 PB。

## 2. 注释标记速查

下表是推荐拼写，取值限制见后文和对应手册。很多声明由 `roost add` 和生成流水线维护，业务不必都手写。

| 标记 | 位置与作用 | 参数 |
| --- | --- | --- |
| `//roost:dao` | DAO 定义 struct；生成事务化读写、持久与同步代码 | `coll`、`db`、`dbscope`、`schema`；或独立 flag `nocoll` |
| `//roost:redisdao` | Redis DAO 定义 struct；生成 Redis 访问包装 | 必需 `key`、`prefix`；可选 `mode`、`key_type`、`version`、`ttl`、`name` |
| `//roost:entity` | Entity struct；生成工厂、装配、生命周期 | `id`、`entityKind`、`category`、`businessPool`、`remote`、`noPersist`、`lifetime`、`sync`、`syncNamespace`、`subjectPacker`、`service`、`preload`、`preload_order`、`snapshots`、`ownership`、`companionOf` |
| `//roost:component type=N` | 组件声明，供 ID 空间检查。组件写在组件包 `game/components/<包>/` 里，模块和 `roost add component` 都用这种写法；实体包里只剩生成的定时器、心跳、行为、时间域组件，它们是实体的基础设施 | `type` 是组件类型号，按组件分配：同一个组件挂在几种实体上都用同一个号。它不代替组件实现、工厂和 Entity 的 `comp` 接线 |
| `//roost:listen` | 实体方法或组件方法；标成实体事件的监听，生成 `<实体>_event_gen.go` 里的登记（见[实体事件](#实体事件roostlisten)） | 可选 `priority=<整数>`，范围 -1000～1000，缺省 0，大的先执行 |
| `//roost:mirror` | 手写只读 DTO；生成读取器 | `entityKind`、`coll`，对应拥有者 kind 与 DAO 集合 |
| `//roost:endpoint` | 手写的 `Controller.Handle<Protocol>` 方法；持续生成同包的 dispatch 转交 | 必需 `nest=<Nest handler>`。可选 `target=<实体>`：handler 收的组件挂在多个实体上时，用它指定寻址哪个实体，对应 `roost add endpoint --target`。协议名由方法名推导 |
| `//roost:nest` | 业务 handler 函数；生成分发包装、Sender | `target` 或 `targets`、`rollback`、`durability`、`completion`、`sync`。参数是挂在几种实体上的组件窄接口 `view.I<X>Entity`，而这些实体归属不同服务时，必须写 `target=<实体>` |
| `//roost:proto` | 协议定义文件；指定 PB 包 | `package`、`go_package` |
| `//roost:protocol` | 协议接口 | `group`、`handler`；`controller` / `domain` 是 handler 的替代拼写，推荐只写 `handler`。Gate 会话路由另有 `session_route`、`owner`、`first_frame`（见[会话路由协议](#会话路由协议)） |
| `//roost:msg` | 协议接口方法 | `id`、`name`、`tags`、`handler`（也识别 `controller` / `domain`）。会话路由接口里另有 `phase`、`format`、`min_body`、`max_body` |
| `//roost:view` | 协议 struct；覆盖协议分组 | `group` |
| `//roost:table` | 配置表 schema struct | `name`、`file`、`json`、`key`、`side` |
| `//roost:object` | 单例配置 schema struct | `name`、`file`、`json`、`side`、`layout` |
| `//roost:attribute` | 属性 profile struct | `index`、`max` |
| `//roost:web` | HTTP handler | 必需 `method`、`path`、`body`；可选 `headers`、`compress`、`errors`、`status` |
| `//roost:rpc` | 服务接口 / 接口方法 | 接口：`service_type`、`capability`。方法：`affinity`、`route` / `route=<param>`。`route` 发往实体的 owner，键是 `int64` 完整 Entity ID，缺省参数名 `target`，见[命令参考](CODEGEN_REFERENCE.zh-CN.md)。写 `shard=` 会被拒绝 |
| `//roost:register` | 导出的包级注册函数 | `phase`、`order` |

还有几个长得像 Roost 标记、但不归生成器管的写法：

- `//roost:cache` 是 glsvet 组件字段检查的说明，标出明确允许不参与事务回滚的缓存字段。不要用它让事务状态绕开 DAO。
- `//go:generate` 和 `//go:build protocoldef` 属于 Go 工具链。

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

这个例子里：

- `Name` 默认持久，也同步给客户端，还进入 public 和 member 两个服务端视图。
- `Bonus` 持久但不同步给客户端，进入服务端 member 视图。
- `Treasury` 只持久，不进入任何 Remote 视图。
- `Online` 只同步，不持久。
- `Scratch` 既不持久也不同步。

### DAO 类型参数

| 参数 | 含义与缺省 |
| --- | --- |
| `coll` | 持久集合名，与 Entity 的 DAO 成员 tag 对应 |
| `db` | 逻辑数据库名，例如 `main`；不是 Mongo 物理库名 |
| `dbscope` | `global`（默认）、`sid`（按服分库）或 `boot`（进程起服时选，见下文） |
| `schema` | 正整数，默认 1；持久文档必须匹配当前版本，不自动迁移 |
| `nocoll` | 无集合 DAO；不能同时写上述存储参数，字段必须明确非持久 |

`dbscope=boot` 缺省按服分库。起服装配时调用生成的 `Set<Dao>DbScope(dataengine.DatabaseGlobal)`，可以改成共用库。它用于同一个 DAO 在不同部署里归属不同数据的情况。例如 game-demo 的地形按地图归属：单服的图用 sid，跨服分区的图用 global。要在本进程第一次读写这个 DAO 之前设置，运行中不能改。

`//roost:redisdao` 的 `mode` 默认 `ref-hmap`，也支持 `raw`。`key_type` 可以由字段路径推断。`ttl` 用 Go duration 写。Redis DAO 不能拿来给普通 Mongo DAO 换权威存储，也不支持下文的 `remoteview`。

### DAO 字段 tag

| 写法 | 持久 | 客户端 Sync | 说明 |
| --- | --- | --- | --- |
| 没有 `dao` tag | 是 | 是 | 必填的 `store` 不改变此缺省 |
| `dao:""` / `dao:"persist"` / `dao:"sync"` | 是 | 是 | 两项分别默认开启；正向标记不关闭另一项 |
| `dao:"persist,sync"` | 是 | 是 | 明确两项都开 |
| `dao:"nosync"` | 是 | 否 | 只持久 |
| `dao:"nopersist"` / `dao:"nopersist,sync"` | 否 | 是 | 只同步 |
| `dao:"nopersist,nosync"` | 否 | 否 | 仍生成事务化 mutator、参与回滚 |
| `dao:"-"` | 否 | 否 | 完全排除，也不参与回滚 |
| `dao:"map=fast"` | 是 | 是 | 辅助选项不改变默认值；`small` 默认，另有 `fast`、`sharded` |
| `store:"coins,omitempty"` | — | — | 显式持久 / wire 字段名；选项只支持 `omitempty` |
| `remoteview:"public,member"` | 必须是 | 独立 | 将该字段加入两个服务端只读 Snapshot |
| `entity:"companion"` | 不属于父 DAO | 不属于父 DAO | 引用独立 DAO 定义，由生成器建立普通伴生 Entity |
| `entity:"companion,remote=managed"` | 不属于父 DAO | 不属于父 DAO | 引用独立 DAO 定义，由生成器建立 managed 伴生 Entity |

`persist` 和 `sync` **各自默认开启**。只有 `nopersist` 和 `nosync` 会关掉对应能力，所以不想同步给客户端的私有字段必须明确写 `nosync`。`persist,nopersist`、`sync,nosync` 这类矛盾组合会被拒绝。

旧定义要按这套默认值复核：原来表示只持久的 `dao:"persist"` 改成 `dao:"nosync"`，原来表示只同步的 `dao:"sync"` 改成 `dao:"nopersist"`，原来单写 `nopersist` 而两项都不要的字段改成 `nopersist,nosync`。生成器不会按旧含义解释这些 tag。

字段名的规则：

- 每个生成字段都必须显式写 `store`，没有 snake_case 回退。
- `store` 的名字不能以 `_` 开头，不能重复。
- 要排除 DAO 字段用 `dao:"-"`，不要用 `store:"-"`。
- DAO 定义里不能写 `bson` tag。

`module.yaml` 里 `state[].dao` 用的是同一个解析器和同一套默认值，复核时也要一并检查。

### 嵌套类型的字段

**持久和同步开关只写在 DAO 顶层字段上。** 嵌套类型的字段随所在的顶层字段整体落库，整体编进同步补丁，自己没有单独的持久和同步能力。在嵌套字段上写 `persist`、`nopersist`、`sync` 或 `nosync`，生成时会报错，报错里点名类型和字段。

想让一部分嵌套状态不同步或不落库，把它拆进另一个嵌套类型，挂到单独的顶层字段上，再在那个顶层字段上写开关。

嵌套字段上照常可以写 `map=...` 和 `dao:"-"`。

### Remote Snapshot

上面 `AllianceDao` 的声明会在同包生成 `AlliancePublicSnapshot` / `AllianceMemberSnapshot`，以及 `PublicSnapshot()` / `MemberSnapshot()`、深拷贝和解码器。

`remoteview` 的写法规则：

- 视图名只接受小写 snake_case，不能有空项或重复。
- 只能标在持久 Mongo DAO 的导出顶层字段上。`nocoll` DAO、非持久字段、跳过的字段和 Redis DAO 都不能标。
- 标在一个嵌套结构字段上，会带上这个嵌套结构里的全部持久字段。嵌套字段自己不能再标 `remoteview`。敏感数据要拆成单独的结构。

视图的发布方式：

- 普通本地 Entity、普通伴生和 managed Entity 都用这个声明。生成器登记解码器，并派生需要的运行时装配。
- 本地 Entity 的视图随 DataEngine 的 WAL 和 outbox 发布，managed Entity 的视图随 Remote 提交发布。无关字段改变不会更新这个视图。删除实体会让它的全部视图失效。
- Mirror 沿用权威实体的完整 EntityID 和 Kind，用 scope 区分不同的字段视图，不分配新的 UniqueID 或 Mirror Kind。声明视图不改变原实体的写所有权。
- 视图载荷是完整的 BSON Snapshot。客户端的 EntitySync 仍然走原来的 PB 增量路径。
- 生成器不做跨 DAO 聚合或派生计算。

完整的类型范围、注册、版本水位和升级说明见 [Remote 指南](../../docs/core/remote-mirror.md)。

### store 键与变更告警

`//roost:dao`（Mongo 或内存 DAO）和它的嵌套类型用必填的 `store` tag 声明稳定的存储键。推荐用数字短键，业务代码里照样用可读的 Go 名称：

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

键的格式：

- 存进 Mongo 的键是字符串 `"1"`、`"2"`，和 PB 的 varint 编号无关。嵌套更新路径如 `2.7.1`，意思是 `Equipment[7].Strength`。
- 可以用字母开头的标识符，或没有前导零的正十进制数。`0`、`01`、`1name`、`.`、`$`、框架保留的 `_` 前缀，以及同一类型内的重复键都会被拒绝。
- 嵌套类型可以从 1 开始独立编号。
- 每个生成的 DAO 字段和嵌套字段都必须写 `store`，`nocoll` 和 `nopersist` 字段也一样。只有 `dao:"-"` 排除的字段和 `entity` 关系字段例外。缺失、空值或重复的键会立即报错。
- `entity` 关系字段不能同时写 `store`、`dao`、`bson` 或 `remoteview`。数据字段的规则写在目标 DAO 里。
- 生成物内部仍然输出 Mongo 驱动需要的 `bson` tag。

编号的维护：

- 编号由业务维护，生成器不按字段顺序自动分配，也不会在你换 tag 时重新编号。也可以用显式的字母键。
- 删掉的字段，它的键不要再给另一种含义的字段用。改 Go 字段名可以保留原键。
- 已有的 DAO 改键，要手工提高 `schema=`，并离线迁移需要的数据，或者换新库。生成器不会自动提高 schema，也不兼容读旧键。
- 只把 `bson:"原键"` 改写成 `store:"原键"` 不改变数据格式。

和同步、性能的关系：

- PB 的字段名和编号仍由同步定义生成。`store:"1"` 和 PB field 1 没有关系，也不会让 PB 变小。
- 通用的 `SyncFields().WireName` / `Values()` 的字典键沿用 BSON 名。按字符串选字段的 Profile 或业务消费者要一起更新。
- 数字短键省下的是重复的字段名、更新路径和未压缩 BSON 的字节。数据见[对照报告](../../docs/performance/dataengine-persist-paths.md)。

重新生成时，键或 `omitempty` 变了会打印：

```text
WARN: <类型>.<字段>: store tag changed "旧值" -> "新值"
```

告警里附带 schema 和消费端的检查提示。同一类型内的字段交换键、嵌套字段和非持久字段变化也会告警。改 Go 字段名但保留原键不告警。告警只是提示，不改数据，也不提高 schema。声明校验失败时不会覆盖上一次的生成物。

告警的基线是输出目录里上一次生成的持久 / 回滚结构体和嵌套文档，所以生成物要纳入版本控制。同一个定义第二次生成不再重复告警。这条规则不涉及 `//roost:redisdao` 的包装器和手写的 Mongo 编解码结构体。

## 4. Entity：装配与执行策略

```go
//roost:entity id=1 category=entity.EntityCategoryPlayer businessPool=short
type Player struct {
    *entity.EntityBase
    entity.ComponentManager
    entity.DaoManager
    profile *ProfileComponent `comp:"CompTypeProfile"`
    dao     *db.PlayerDao      `dao:"players"`
}
```

这是结构示例。组件工厂和 import 由工程自己定义。`id=` 是实体的 Kind，`roost generate` 按它在 `<实体>_gen_wire.go` 里声明常量 `EntityKind<类型>`（这里是 `EntityKindPlayer`），代码里引用这个常量，不自己声明。新建实体、组件和 DAO 优先用 `roost add entity/component/dao`，它们会把接线一次做完。

### 实体身份的硬性规则

EntityID 里的 Kind、分类位、Remote 位是存储身份。下面几件事生成器检测不了，也不去检测：做错了，生成、编译、启动都正常，已经存下的 EntityID 却指到别的类型上，或者再也找不到自己的类型。所以它们是规则，不是建议，照着做：

1. **不手改 `db/companion_manifest.json`。** 这个文件只由 `roost generate` 和 `roost id reassign / rename / release` 写。它必须提交；评审时看到这个文件有改动，就要能对上这几条命令里的一条。
2. **不手改已登记实体标记上的 `id=`。** 换号用 `roost id reassign <名字> --kind <n>`，命令会同时改清单和标记。
3. **不手写 `EntityKind<类型>` 常量，也不在别处另写这个号。** 常量在 `_gen_wire.go` 里，由生成器按标记写；别的包引用 `<实体包>.EntityKind<类型>`。因为包依赖方向引用不了、只能另写一个数的地方，在实体包里加一行编译期核对：`const _ = uint8(EntityKindX-other.Kind) + uint8(other.Kind-EntityKindX)`。
4. **实体或伴生 DAO 改名，先执行 `roost id rename <旧名> <新名>` 再生成。** 清单按名字登记，改了名的类型在生成器看来是“旧的删了、来了个新的”：伴生会被另分一个号，旧数据读不到，而且没有任何报错。
5. **放出一个号只用 `roost id release <kind>`，并且只在确认这个号下没有数据时执行。** 号下面还有没有 EntityID，框架不知道。
6. **换号、改名、放号之后都要 `roost generate`，再 `roost id check`。** 没有重新生成就编译，进程用的还是旧号。CI 里跑 `roost generate --check` 和 `roost id check`。
7. **不经生成器注册的实体不在保护之内。** 手写 `RegisterEntityBuilder`、写在 `game` 目录之外的实体，号由自己保证不变、不重。

| 要做的事 | 命令 |
| --- | --- |
| 查一个空闲的号 | `roost id next entity` |
| 换 Kind | `roost id reassign <名字> --kind <n>` |
| 改分类或托管方式 | 改标记上的 `category=` / `remote=managed`，再 `roost id reassign <名字>` |
| 实体或伴生 DAO 改名 | 先在源码里改名，再 `roost id rename <旧名> <新名>` |
| 放出让出的号、已删类型留下的号 | `roost id release <kind>` |
| 核对 | `roost id check`（`roost project doctor` 里也有） |
| 撤销上面任何一步 | 从版本控制恢复清单和被改的源文件 |

### Kind、分类、托管方式登记后不能改

一个完整 EntityID（也就是文档 `_id`）里随实体类型定的有三样：Kind、分类的低两位（`category & 3`）、Remote 位（`remote=managed` 的实体为 1）。它们是存储身份：类型用某一组值建过实体之后，这组值变了，新建出的 EntityID 就和已经存下的对不上。`roost generate` 第一次见到一个实体时，把这三样登记进 `db/companion_manifest.json` 的 `entities`（`kind`、`category_bits`、`remote`）；之后每次 `roost generate` 和 `roost id check` 都拿标记对照登记。这个文件要提交。登记的范围是 `game` 下全部 `//roost:entity`，不只是 `game/entities/<包>`。

号的归属只看这份清单，一个号只有一个主：登记给某个伴生、登记给某个手写实体，或者是某个类型让出的。源码里写着号的只有标记上的 `id=`（伴生的标记在生成定义里），它要与清单一致，不一致时要改的是它。清单按结构体名登记，所以工程里实体的结构体名不能重复：两个包里同名、手写实体与 DAO 声明的伴生实体同名，生成都停下，指出两处声明。两个还没登记的实体写了同一个号也一样。

先说 Kind：

- 号只写在标记的 `id=` 上，必须写，取 1～255。常量 `EntityKind<类型>` 是生成的；实体包里再手写一个同名常量会重复声明，编译不过。旧写法 `entityKind=<常量>` 已经移除，标记上还带着它时生成停下并说明怎么改。
- 标记上的 `id=` 与登记的号不同，生成停下。改到没人用的号上也一样：那样生成、编译、启动都正常，原来的 EntityID 却再也找不到这个类型。
- 实体删掉后登记留着，它的号不再给别的类型；确认这个号下没有数据、要拿回来用时，`roost id release <kind>`。实体改名时，先改结构体名，再运行 `roost id rename <旧名> <新名>`，号不动。
- 别的包要用这个号时引用 `<实体包>.EntityKind<类型>`，不要另写一个数。因为包依赖方向引用不了、只能另写的地方，在实体包里加一行两个常量相减的编译期核对，让两边不一致时编译不过。

分类和托管方式：

- 标记上的 `category=` 换成低两位不同的分类，或者加上、去掉 `remote=managed`，生成停下。框架几个分类的低两位：Remote(1) 和 Other(5) 是 1，World(2) 是 2，PlayerScoped(3) 是 3，Player(4) 是 0。低两位不变的改动不影响 EntityID，不拦，例如把 Other(5) 换成业务自己排的锁档 9。
- 分类写成框架的分类常量（`entity.EntityCategoryWorld` 等）。自己定的分类直接写数字：`category=7`，取 1～254，生成代码里是 `entity.EntityCategory(7)`。实体包或别的包里声明的分类常量不认，登记要的是一个确定的数，这个数只在标记上写。标记上不写 `category=`、分类靠手写 `MustRegisterEntityKindCategory` 注册的，生成也停下并说明要怎么写。
- 所以这两样在建实体的时候就定：`roost add entity <Name> -category world|player_scoped|player|other|remote`，托管实体用 `roost add entity <Name> -remote managed`（骨架直接写成 `category=entity.EntityCategoryRemote remote=managed` 和 `*entity.RemoteEntityBase`）。不带参数的骨架是 Other。`-template game` 建的 Player 在 `EntityCategoryPlayer`，World 在 `EntityCategoryWorld`，不用再改。`roost add mod`、`roost module add` 这些命令内部也会刷新生成物并登记，建完实体再去改标记，多半已经登记过了。
- 生成的 `internal/registry/generated.go` 在全部注册完成后，对清单里登记了的每个实体用运行时建一个 EntityID，对照登记的分类位和 Remote 位，不一致时 `RegisterAll` 返回错误，进程不启动。手写注册改了分类，在这里拦住。本进程没有注册的 kind 不核对。

确实要改时用 `roost id reassign <实体名>`，然后 `roost generate`：

- 换 Kind：`roost id reassign <实体名> --kind <n>`。命令改清单，并把标记上的 `id=` 改成新号，常量由随后的 `roost generate` 重新生成。也可以先手改标记上的 `id=`，再不带 `--kind` 运行。旧号连同让出它的类型记进清单的 `retired`，不再给任何类型，源码里别处写着这个号也一样；用旧号建出的 EntityID 不再指向这个类型。让出的号不会自动交给别的类型；确认从没有用它建过实体时，用 `roost id release <kind>` 放出来。
- 只改分类或托管方式：先改标记上的 `category=` / `remote=managed`，再不带 `--kind` 运行。Kind 不动，不让出号，登记改成标记现在写的。之后建出的 EntityID 与之前的不同。
- 清单是提交点。标记所在的文件写不了（只读、没有权限）时什么都不改；清单写完而标记没写完时，`roost generate` 和 `roost id check` 会指出来，再跑同一条命令就补完。
- 换号之后要重新生成。接线文件里的常量在 `roost generate` 之前还是旧号，这时编译出的进程仍按旧号注册；`roost id check` 和 `roost project doctor` 会指出哪个实体的常量落后于标记。
- 两种情况下，已经存下的数据都不迁移。

DAO 声明的伴生见[DAO 声明的伴生](../../docs/core/dao-entity-relations.md)。

| 参数 / tag | 含义 |
| --- | --- |
| `id` / `category` | 实体的 Kind（1～255，只写在这里）和分类（框架的分类常量，或自己定的分类的数字）。两样连同 `remote=managed` 登记后不能改，见上文 |
| `companionOf=Archive` | 可选，写当前工程 `game/entities/<包>` 中唯一的主实体结构体名。两种实体的类型都要导出，不要求 Remote。它只声明类型对，不自动创建实例；任一端都不能是 `ownership=shared`。见下文“手写实体之间的显式伴生” |
| `businessPool=short` | 默认短业务池；`long` 为长业务池。多目标里有 long 时整条消息走 long；io 不是业务池 |
| `remote=managed` | Remote 托管，配套 `RemoteEntityBase`、Remote category 与运行时 Mod；普通实体用 `none` |
| `noPersist=true` | 声明实体不持久；DAO 字段仍要逐项写清持久意图 |
| `lifetime` | `ephemeral`、`runtime_rebuild`、`persisted_hot_cold`、`resident`、`remote_managed`；要与实际的持久与 Remote 模式一致 |
| `sync=true` | 生成 EntitySync builder 接线 |
| `syncNamespace` | 同步 wire namespace |
| `subjectPacker` | packer 工厂表达式；只有 `sync=true` 时可写 |
| `service` | 归属服务：只有这个服务写这个 kind，见下文“实体归属服务”。不写时任何带 Nest 的服务都能写 |
| `preload=startup` | 起服预加载，不写则按需冷加载。支持两类实体：① `remote=managed` 且声明了 `service=` 的实体：归属服务起服时加载持久所有权属于本 sid 的全部实体并登记路由；② 本地非 `remote=managed` 实体（`lifetime=resident` 隐含 `preload=startup`）：起服时由 `wiring/dataengine.LocalPreloadMod` 加载本服库里该 kind 的全部文档，其持久 DAO 必须全部声明为 `dbscope=sid`（不能使用 `dbscope=global`） |
| `preload_order=N` | 起服预加载的批次优先级，取值非负整数（缺省 0），写入 `EntityBuilderParam.LoadPriority`。数值小的批次先加载，用来约束多个预加载 kind 之间的启动先后顺序 |
| `snapshots=none` | 不写、不发布 Remote 快照（缺省 `published`），见下文 |
| `ownership=shared` | 共享 kind（缺省 `exclusive`），见下文 |
| `comp:"CompTypeProfile"` / `comp:"bag.CompTypeBag"` | 组件类型号表达式。不带包名是实体包里的组件；带包名是组件包写法，字段类型是 `*bag.Component`，类型号与工厂登记在组件包里，见下文“组件包写法”。可加 `,cold` 声明按需初始化 |
| `dao:"players"` | DAO 装配名称；可加 `,cold` 声明按需初始化。它和 DAO 定义字段上的能力选项是两回事 |

`snapshots=none` 只能写在 `remote=managed` 上，只给没有任何读方的 kind 用，例如 game-demo 的联盟守卫 `AllianceMember`。写了之后：

- 提交只写 DAO 文档，没有 `_remote_entity_snapshots` 文档、L2 条目和兴趣广播。
- 指向它的 `//roost:mirror` 在生成时被拒。运行时读它的 Mirror 或 RemoteViewRef 报 `entity.ErrRemoteSnapshotsDisabled`。
- owner 冷加载、接管、迁移、缩容读的是 DAO 集合和所有权记录，不受影响。

`ownership=shared` 只能写在 `remote=managed` 上，给“多个进程都要写、没有天然 owner”的实体用，例如 facebook 模块的 `Facebook`。写了之后：

- 这个 kind 的每个实体生来就是共享模式。第一次认领（写准入的首写认领或 `ClaimRemoteOwnership`）一次插入就写成共享的所有权记录，没有“先独占、再切共享”的中间态。两个进程同时第一次写都会成功。
- 不能退出共享，`LeaveRemoteSharedMode` 会拒绝。
- 生成的登记调用 `entity.DeclareRemoteSharedKind`。
- 每次读写都走共享准入，也就是分布式锁加写许可。

共享 kind 的完整契约见 [Remote Entity 手册](../../docs/core/remote-entity.md)的“共享 kind（ownership=shared）”一节。

不再使用的写法：

- `remote=mirror`、`lifetime=mirror_cache` 不生成实体。要读已有的完整 DAO 镜像，用 `//roost:mirror entityKind=... coll=...` DTO；要按字段发布视图，用上一节的 `remoteview`。
- `syncPacker` 和 `syncTopic` 会被拒绝，分别改写 `subjectPacker` 和 `syncNamespace`。

### DAO 声明的伴生

DAO 已经表达了从属关系时，在父 DAO 上加一个 `entity` 字段，生成器就会建好伴生 Entity 和它的生命周期：

```go
//roost:dao coll=players db=game
type PlayerDao struct {
    Name      string          `store:"1" remoteview:"public"`
    Inventory *PlayerInventory `entity:"companion"`
    Activity  *PlayerActivity  `entity:"companion,remote=managed"`
}

//roost:dao coll=player_inventory db=game
type PlayerInventory struct {
    Items     []int64 `store:"1"`
    Equipment []int64 `store:"2" remoteview:"public"`
}

//roost:dao coll=player_activity db=game
type PlayerActivity struct {
    Score     int64   `store:"1" remoteview:"public"`
    RewardLog []int64 `store:"2" dao:"nosync"`
}
```

运行 `roost generate` 后：

- `game/entities/playerinventory/entity_declared.go` 和 `game/entities/playeractivity/entity_declared.go` 是生成的实体骨架。工厂、生命周期、view 接口和总 registry 由标准生成流水线维护。
- 业务方法写在同包的 `business.go` 里，不要改生成的骨架。
- 类型名是 DAO 名去掉末尾的 `Dao` / `DAO`。例如 `PlayerInventoryDao` 和 `PlayerInventory` 都对应 `PlayerInventory`，两者不能同时声明。

一个被引用的 DAO 定义对应一个伴生 Entity，它的多个字段都留在同一个 DAO 里，不是每个切片元素一个 Entity。关系字段只描述结构，不会给父 DAO 生成数据、副本、getter 或 setter。

生命周期：

- 普通伴生随主 Entity 一起创建、恢复和挂接。
- managed 伴生在进入普通 Nest handler 之前，由 I/O 阶段准备好，拿到独占写许可后挂接。handler 里不做网络等待。
- 业务不用手工注册关系、创建子实体或调用 Attach。声明出来的关系也不能手工 Detach。

ID 和 Kind：

- 两种伴生都沿用主 Entity 的 UniqueID，靠各自的 Kind 得到不同的完整 EntityID。用 `entity.CompanionID(principalID, childKind)` 算地址，Mirror 直接用这个完整地址。
- Kind 从工程的 `ids.entity` 范围里分配，保存在 `db/companion_manifest.json` 的 `kinds`。删掉声明也保留占号，`roost id next/check` 和新增类型共用这份占号。这个文件必须提交，不能删掉重新分号。清单里已有的号 `roost generate` 不改，撞号时停下说明；确实要换号用 `roost id reassign <伴生 DAO 名>`，让出的旧号连同伴生的名字留在清单的 `retired` 里，不再给任何类型。

`remoteview` 写在主 DAO 或目标 DAO 的真实数据字段上，就会生成对应的 Mirror 能力。生成器按所属服务推导 Remote / Mirror 的运行时和接线，但服务依赖仍要自己配好并启动。它不产生新的权威 Entity，也不会把普通本地 Entity 变成 managed。

声明的限制：

- 父 DAO 必须挂在工程里唯一的主 Entity 上。目标必须有独立的持久 DAO 和集合。
- 不能重复归属、形成链或环，也不能和手写的同名实体冲突。
- managed 主 Entity 的伴生也必须是 managed。`ownership=shared` 不参加伴生关系。

权限和生命周期的细节见 [DAO 声明的伴生、managed 与 Mirror](../../docs/core/dao-entity-relations.md)。

### 手写实体之间的显式伴生

不走 DAO 声明、要自己控制创建时机时，用 `companionOf`。假设 `Archive` 和 `Journal` 是两个普通本地实体。只在 `Journal` 上写：

```go
//roost:entity id=12 companionOf=Archive
```

`roost generate` 会在工程 `internal/registry` 的 `post` 阶段登记这对类型，此时两端的 kind 和 builder 已经注册完。生成代码不会让 `journal` 包导入 `archive` 包，所以主实体的业务方法仍然可以使用子包。

生成时会拒绝这些情况：

- 主实体名指向自己、指向另一个伴生实体，或匹配到多个同名实体。
- 两端显式声明了不同的 `service`。
- 任一端写了 `ownership=shared`。报错会指出是哪一端。运行时 `RegisterCompanionKind` 同样拒绝共享 kind。

没声明 `companionOf` 的项目不会生成配对和 helper。

创建伴生实体：

```go
// principal 已在当前 manager 中，传的是完整 ID 而不是 UniqueID。
child, err := journal.CreateJournalForPrincipal(access, principal.ID())
if err != nil { return err }
// 使用新建的 child；不要再为它分配 unique。
```

创建失败要处理 `err`，它不会退回成“已存在就取出”。新对象沿用主实体的 unique，只换 kind，所以两者的完整 ID 不同。子实体仍是独立的实体。

在有权访问该域的 Nest handler 里取已挂接的伴生实体。这一步不加载也不创建：

```go
child, err := entity.GetCompanion[*journal.Journal]()
if err != nil { return err }
```

只想算出地址时用 `entity.CompanionID(principal.ID(), journal.EntityKindJournal)`。算出地址不等于获得访问或挂接的授权。普通的 `NewJournal` 或 lifecycle 入口也不会“创建并挂接”。

两端都是普通本地 kind 时，`CreateJournalForPrincipal` 一步完成新建和挂接。**任一端是 `remote=managed` 时，创建成功只代表子实体已创建、关系已声明，还没有挂接**（`CompanionDetached: true`）。这时要在覆盖两端、并且已经拿到相关 Remote 实例独占写许可的 Nest handler 里显式调用 `entity.AttachCompanion(child.ID())`，事务成功后挂接才生效。直接调 manager、用主实体 ID 或者本地已有的对象，都不能代替写许可。

### 实体归属服务

`service=<name>` 只在实体标记上写一次，不要在 `roost.yaml` 里再写一份。取值必须是 `roost.yaml` 里声明的、带 Nest 的业务服务。`remote=managed` 的实体还要求这个服务装了 `remote_entity`。不满足时 `roost generate` 报出实体名和服务名。

声明之后的效果：

| 作用对象 | 效果 |
| --- | --- |
| 锁住这个 kind 的 `//roost:nest` handler | 只在归属服务的 Nest 引擎上注册。生成 `Register<File>NestHandlersOn(mgr)`，由 `internal/registry/ownership_gen.go` 的 `NewOwnedNestHandlersMod` 在归属服务的 Provide 里注册。别的服务发过去会得到“handler 未注册” |
| `remote=managed` 的归属 kind | 进入 `ForeignKinds(service)`。每个装了 `remote_entity` 的服务，其 RemoteEntityMod 带 `WithForeignKinds(registry.ForeignKinds("<service>")...)`，别的服务的进程在认领和写许可前就被拒（`entity.ErrRemoteKindNotOwned`） |
| 本地 kind | `service=` 只影响 handler 注册 |
| `roost doctor` 的 `entity-owner` 检查 | 检查别的服务是否构造了它的 Sender，或用了它实体包的 lifecycle（`LifecycleFromRegistry` / `NewLifecycle`，由 generate 生成） |

生成时会拒绝这些情况：

- 一个 handler 锁住了归属两个不同服务的 kind。
- 同一源文件里各 handler 的归属不一致。
- 方法 handler 或原生步骤 handler 锁住了有归属的 kind。
- 同一实体包里两个实体声明了不同的服务。

改了 `service=` 之后，先运行 `roost project sync`，再运行 `roost generate`。bootstrap 和生成物不一致时，generate 会拒绝并给出这条命令。

归属服务拥有的 `remote=managed` kind，在实体加载后登记 Redis 路由，列表是 `registry.RouteKinds("<service>")`。其中写了 `preload=startup` 的在起服时预加载，列表是 `registry.PreloadKinds("<service>")`。两份列表都在 `ownership_gen.go` 里，和 `ForeignKinds` 来自同一次扫描。

路由是方法级的策略。标了 `//roost:rpc route` 的方法，要求它所在 rpc 的拥有者托管这类 kind。不标 route 的 rpc 不受影响，见[命令参考](CODEGEN_REFERENCE.zh-CN.md)。

### 组件包写法与 view 窄接口

模块的组件统一写在 `game/components/<包>/` 里。`//roost:component type=N`、`CompType<X>` 常量和 `entity.RegisterComponentFactory` 都放在组件包中。实体结构体直接挂字段：

```go
bag *bag.Component `comp:"bag.CompTypeBag"`
```

实体包里不再声明 `type BagComponent = bag.Component` 这样的别名和 `I<X>Entity`。

模块清单 `module.yaml` 用 `component_package: game/components/<包>` 告诉安装器按这种写法挂字段。同一个组件挂在几种实体上只用一个类型号，例如 activity 挂在 Player、ActivityWorld、Alliance 上。

`game/view` 里组件的 `<X>Holder` 接口有两类方法：

- 方法名等于 `<X>`、返回 view 类型的，是访问器。
- 其余的是**宿主方法**，也就是组件要求实体提供的东西，例如 `BagState() *db.BagState`、`ActivityScope() string`。

`roost generate` 对它们做这些事：

- 给每个 `<X>Holder` 生成窄接口 `view.I<X>Entity{ entity.IThreadSafeEntity; <X>Holder }`，写在 `game/view/holder_entities_gen.go`，给 Nest handler 和 endpoint 当参数类型。实体的总接口仍是 `view.<E>Entity`。窄接口名和手写的 view 类型重名时生成失败。
- 宿主方法只是交出实体 DAO 里的一个字段时，在 `<实体>_gen_wire.go` 里生成实现。匹配顺序是：同类型字段先找同名的；结构体再找“组件名 + 字段名”；最后按类型找唯一的字段。基础类型只认完全同名。有歧义或找不到时留给手写，写在 `game/entities/<实体>/<模块>.go`。
- 接线末尾生成 `var _ view.<E>Entity = (*E)(nil)`，漏掉的实现会在编译时报出来，上方注释列出要手写的方法。

`<X>Comp()` 仍然返回字段的具体类型，只给生成的接线和实体包内部用。handler、组件和联动代码通过 view 访问器 `target.<X>()` 调用。需要取回具体组件时（带组件包类型、进不了 view 的方法），用组件包自己的 `Of(holder)`，例如 `activity.Of`、`combat.Of`、`matchmaking.Of`。

handler 的归属服务这样确定：

- Nest handler 收 `view.<E>Entity` 时，归属就是实体 E 的服务。
- 收 `view.I<X>Entity` 时，看挂载这个组件的全部实体。都在同一个服务就用它；分属不同服务时生成失败，要求写 `//roost:nest target=<实体>`。
- endpoint 同理，写 `//roost:endpoint nest=<H> target=<实体>`，对应 `roost add endpoint --target`。handler 自己的 `target=` 对得上实体时 endpoint 沿用它；两处写成不同实体时报错。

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

能标在哪些方法上：

- 实体类型的方法。
- 实体包里组件的方法。
- 实体挂载的组件包里组件的方法。组件包从 `comp:"<包>.CompTypeX"` 解析出来。

组件挂在几种实体上，每种实体的 `<实体>_event_gen.go` 里各登记一次。

方法签名只有一个参数，类型是 `game/event` 里的结构体，按值传，返回 `error`。监听哪个事件由参数类型决定。方法名约定写 `On<事件名>`。同一个接收者对同一个事件只能有一个监听。

`priority=N` 是 -1000～1000 的整数，缺省 0，大的先执行。同优先级时实体自己的监听先执行，再按组件初始化顺序（类型号升序），同一接收者内按方法名。顺序在生成时排好，生成文件里每条登记旁边注明 `// priority=N`。

生成时报错的情况：

- 签名不对。
- 标在普通函数上。
- 接收者既不是实体，也不是被挂载的组件。
- 同一接收者对同一事件有多个监听。
- `priority` 不是整数或越界。
- 未知选项。
- 组件包里的组件带监听，而有实体按旧写法（实体包别名加 `comp:"CompTypeX"`）挂它。报错会列出这些挂载。

只提示、不报错的情况：

- 组件有监听，但工程里没有实体挂载它。
- `game/event` 里的某个事件没有任何监听。
- `Publish(event.X{...})` 和监听之间构成环，提示 `hint: event cycle …`。

运行时语义：同一实体、同一笔事务、同步、立即、深度优先。错误必须原样外传。拦截类事件的监听只读。有三道运行时上限。在 memory 事务和 `rollback=none` 里错误照样外传，但修改不会撤销。完整契约见 [Nest 与实体指南](../../docs/core/nest-entity.md)的“3A. 实体事件”一节。

新玩法要和别的模块联动时，先在 `game/event/*.go` 里找现成的事件，在自己的组件上写监听。不要改发布方的文件，也不要再写一张 `OnXxx` 登记表。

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
| `target` / `targets` | 自动推断；显式可写单个 / 逗号分隔目标 | 声明调度、锁定的实体参数；推断识别类型名含 Entity 的参数及其切片。参数是 view 类型时，`target=<实体名>` 还决定 handler 归哪个服务（见上一节） |
| `rollback` | 默认 `state`；另有 `undo` | 全状态回滚或 setter 逆操作回滚 |
| `durability` | 默认 `async`；`memory`、`async`、`strict`、`pipelined` | 内存、WAL 准入、严格持久确认、流水线持久确认 |
| `completion` | 默认空；唯一合法值 `async` | 只能与 `durability=pipelined` 搭配，生成 `nest.HandlerMeta.AsyncCompletion`。启用后，WAL 入队即结束业务 worker 上的本次作业，同一实体的下一条消息不必等待本条持久落盘，回复和 `AfterCommit` 在持久后由完成池按提交序执行 |
| `sync` | 默认不启用 | 生成同步 Sender；不决定数据同步频率 |

`pipelined` 只在运行时允许的范围内、通过准入后才生效，不要当成随手加的性能开关。`completion=async` 单独使用或搭配其他 `durability` 会在生成期报错；启用后 `AfterCommit` 不携带请求上下文、不持有实体锁，适合热点单例实体上的同步写。原生 Saga 步骤要求 `strict` 或 `pipelined`。具体的执行顺序见 [Nest 业务执行模型](NEST_RUNTIME.zh-CN.md) 与 [Nest Pipelined 提交](../../docs/core/nest-pipelined-commit.md)。

### 用 PB 类型作 handler 参数

单玩家 handler 可以直接接收 `*pb.AddGoldRequest`，返回 `(*pb.AddGoldResponse, error)`，再用下面的命令创建转交代码：

```sh
roost add endpoint AddGold --handler player
```

这里不需要新的 tag，生成器按类型识别：

- 只有当前协议、当前工程 PB 包里的指针类型才匹配。
- 目标仍取认证会话，业务时间仍由 Nest 注入。
- 手写的入口不会被覆盖。
- 新建的标准 endpoint 上会自动加 `//roost:endpoint nest=AddGold`，用来持续生成独立的 `*_endpoint_gen.go` 转交。

示例、所有权和空响应的处理见[命令参考](CODEGEN_REFERENCE.zh-CN.md)的“PB 请求与响应直接接入 Nest”一节。

### 请求字段：`remote`

请求 struct 放在扫描范围内的共用请求包里，例如 `game/requests`。**请求 struct 不需要额外的 `//roost` 标记。**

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

生成器会生成 `RemoteAccess()` 和 `Alliance()` / `MustAlliance()`。同一个请求可以给多个 handler 和 Sender 用。Nest 在 I/O 池里准备视图，业务池里的访问器读取准备好的快照。这个字段只用来读，不赋予 Remote 写权限。

| tag 内容 | 缺省与用途 |
| --- | --- |
| `db.AllianceMemberSnapshot` | 必填的 Snapshot 类型，使用源文件的包别名 |
| `required` | 缺省可选；启用后缺失视图不能继续执行 handler |
| `consistency=monotonic` | 默认；也支持 `cached`、`strong`，实际保证由运行时 resolver 提供 |
| `alias=alliance` | 预取键别名；默认从字段名去掉 Ref / ViewRef 等后缀推导 |
| `accessor=Alliance` | 生成访问器名；默认从 alias 推导 |
| `min_version=req.Version` | 最低版本表达式；未写则取引用中的 Version |
| `ttl_ms=1000` | 缓存 TTL 毫秒表达式 |
| `tenant=req.Tenant` / `policy=req.Policy` | 租户 / 策略表达式，交给 resolver |
| `allow_stale` | 允许陈旧结果的请求意图，仍受一致性模式和 resolver 约束 |

写表达式时注意：

- 表达式里的请求接收者固定叫 `req`，不能写 handler 的局部参数名。
- 最低版本要取已经观察到的这个视图的水位。不要用当前 Entity 的总版本去要求一个没变化的字段视图。
- 不支持 `remote:"...,write"`。要写入，声明真正的 Remote Entity 目标。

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

字段 tag 的写法：

- `pb:"N"` 是字段号，和消息号无关。
- `pb:"-"` 排除字段。
- `pb:"N,oneof=choice"` 声明 oneof 分组。

字段号和消息 ID 各自查重，不能随意重排。`tags=local` 是协议的分类元数据。

方法的方向由签名决定：只有请求参数的方法是客户端推送，只有返回值的方法是服务端通知。

### 会话路由协议

Gate 会话路由让玩家连接和 Game 之外的受信进程直接交换帧（运行时契约见[独立 Gate 实现契约](../../docs/networking/gateway-implementation.md#11-会话路由)）。它用的消息号也写在 `protocol/def` 里，和普通 PB 一起分配、查重。只有写了 `session_route` 的接口才是路由协议，其他接口不受影响。

```go
//roost:protocol group=game session_route=gate-control/v1 owner=gate
type RouteControls interface {
    //roost:msg id=19770
    RouteClosed() RouteClosedPush
    //roost:msg id=19771
    RouteReuseFence() RouteFenceControl
    //roost:msg id=19772
    RouteReuseFenceAck(RouteFenceControl)
}

//roost:protocol group=game session_route=fps.play/v1 owner=fps first_frame=full
type SessionRouteProtocol interface {
    //roost:msg id=19773 phase=ready format=empty min_body=0 max_body=0
    FPSStreamReady(RouteEnvelope)
    //roost:msg id=19774 phase=input format=fps-input-0x13 min_body=53 max_body=53
    FPSInput(RouteEnvelope)
    //roost:msg id=19775 phase=frame format=fps-update-0x14 min_body=1 max_body=1048576
    FPSFrame() RouteEnvelope
    //roost:msg id=19776 phase=frame format=fps-update-0x17 min_body=1 max_body=1048576
    FPSFrameShots() RouteEnvelope
}

type RouteClosedPush struct {
    Group       string `pb:"1"`
    Tag         uint32 `pb:"2"`
    AdmissionID string `pb:"3"`
    Reason      string `pb:"4"`
}
type RouteFenceControl struct {
    Tag   uint32 `pb:"1"`
    Nonce string `pb:"2"`
}
type RouteEnvelope struct {
    RouteTag uint32 `pb:"1"`
    Body     []byte `pb:"2"`
}
```

例子里的号码属于示例工程，不是框架保留号，按自己工程的分组分配。

| 键 | 写在 | 含义 |
| --- | --- | --- |
| `session_route` | `//roost:protocol` | 组名加版本，例如 `fps.play/v1`。固定控制组 `gate-control/v1` 必须声明，而且只能一次 |
| `owner` | `//roost:protocol` | 处理这组帧的角色。控制组写 `gate`；`fps.play/v1` 必须写 `fps` |
| `first_frame` | `//roost:protocol` | 控制组不写，其他组必须写 `full`：第一帧是完整基线 |
| `phase` | `//roost:msg` | `ready`（上行，`format=empty`，`max_body=0`）、`input`（上行）或 `frame`（下行，`max_body` 大于 0） |
| `format` | `//roost:msg` | 帧体格式名，小写字母、数字和 `_.-` |
| `min_body` / `max_body` | `//roost:msg` | 帧体字节数的范围，不含信封，0～1048576 |

规则：

- 路由接口不写 `handler`，方法只能单向：只有参数是上行，只有返回值是下行，不能是请求-应答。
- 控制组固定是上面三个方法，不写 `phase` 等四个键，PB 形状也固定。
- 其他组的消息 PB 固定是 `RouteTag uint32 pb:"1"` 加 `Body []byte pb:"2"`。每组正好一个 `ready`，至少一个 `frame`。
- `fps.play/v1` 只能是上面四个方法，格式、方向和长度与示例一致，两种帧的 `max_body` 必须相同。
- 路由消息名在全部协议里（包括普通协议）不能重名。
- 没写 `session_route` 却写了另外六个键，生成时报错。

生成物：

- `msgid` 包照常有每条消息的 `Msg<Name>` 常量，另外生成 `SessionRouteDeclarations()` 和 `FreezeSessionRoutes(occupied ...uint32) (*sessroute.Directory, error)`。后者把本工程全部普通协议号当作已占用号交给 `sessroute.FreezeDirectory`，部署另外占的号从参数传入。
- 路由消息不进 Game 的派发表、handler 存根和通用机器人注册。
- `protocol/protocol_manifest.json` 里，`fps.play/v1` 组写在 `session_route`，其他组写在 `other_session_routes`。每组带完整的控制消息、`max_frame_body` 和 `profile` 摘要（`组名@sha256`）。Go 客户端用 `sessroute.ReadFPSManifest` 读它。
- C# 和 TS 只输出摘要常量：C# 是 `SessionRouteProfiles.ForGroup(group)`，TS 是 `SessionRouteProfiles` 对象。不生成路由帧的编解码。客户端导出的消息清单里，路由消息多带 `session_route` 和 `session_route_profile` 两个字段。

升级检查：生成前先读上一次生成的 `protocol/protocol_manifest.json` 当基线。一个号以前是普通协议、现在改成路由消息，或者以前属于某个路由组、现在换了组或换了名字，都直接报错，要求换新号。基线里没有的历史号码查不出来，停用过的号要自己保留。

### HTTP

```go
//roost:web method=POST path=/player/query body=json headers=Authorization:Token status=200
```

| 参数 | 说明 |
| --- | --- |
| `method` | 支持 GET / POST |
| `body` | GET 用 `body=raw`，JSON 模式用 `body=json` |
| `headers` | 逗号分隔的 `头名:字段名`，覆盖 JSON 里对应的 string 字段；缺头时写空串 |
| `compress` | `compress=gzip` 按客户端支持和响应大小压缩 |
| `errors` | 指向本包的错误映射器 |
| `status` | 2xx 或 `response` |

handler 签名和完整示例见[命令参考](CODEGEN_REFERENCE.zh-CN.md)。

### 服务 RPC

接口上写 `//roost:rpc service_type=mail capability=service.mail`。方法上可以写 `//roost:rpc affinity=playerID` 或 `affinity=request.Key()`。

- 裸的 affinity 参数必须是 string。
- 接口方法的第一个参数是 context，参数和返回值都要命名。

## 7. 配置表与属性

| 所在定义 | 标记 / tag | 用途 |
| --- | --- | --- |
| 配置表 struct | `//roost:table name=monster file=monster.csv json=monster.json key=ID` | 多行表，key 是 Go 字段名 |
| 单例配置 struct | `//roost:object name=world file=world.csv json=world.json` | 最多一行 |
| 配置字段 | `csv:"id" json:"id" title:"编号"` | CSV 列名、JSON 键、策划标题 |
| 配置字段 | `required:"true" unique:"true"` | 键必须存在且非 null、值唯一；required 允许数值 0 |
| 配置字段 | `min:"1" enum:"a\|b\|c" ref:"monster"` | 下限、枚举、引用目标表主键 |
| 配置字段 | `parser:"json"` | 只按是否非空选择 JSON 解析，推荐统一写 json（见限制） |
| 配置表 / 单例 struct | `side=c` / `side=s` | 整表只给客户端（服务端不登记）/ 只给服务端（不导出），见[命令参考](CODEGEN_REFERENCE.zh-CN.md)的“9.2 按端分组、竖排键值表、index 与注释行”一节 |
| 单例配置 struct | `layout=kv` | 竖排键值 CSV：`key,value,note`，一行一个字段 |
| 配置字段 | `side:"c"` / `side:"s"` | 只给客户端（服务端结构体里保留、值为零值）/ 只给服务端；主键不能带 |
| 配置字段 | `index:"true"` / `index:"<名字>"` | 非唯一二级索引，生成 `<Type>By<Index>(v)`；只用于 table 的 string / 整数 / bool 字段 |
| 属性 profile | `//roost:attribute index=1 max=64` | 属性编号起点、最大字段数 |
| 属性字段 | `attr:"hp"` / `attr:"-"` | 属性名 / 排除字段；省略名称用 snake_case |

表头和 JSON 键区分大小写。这些规则在 CSV 转换、运行时加载和 reload 时都会检查。

cfggen 用 YAML schema，不读 tablegen 的 Go tag。

属性 profile 要声明 `dirtyMask uint64`。`_Power` 这样以下划线开头的方法表示派生公式，不需要新的字段 tag。

## 8. 注册、生成与排错

### 写注册函数

```go
//roost:register phase=component order=-10
func RegisterComponents() error { return nil }
```

注册函数的要求：

- 导出的包级函数，不能是方法。
- 不带参数。
- 不返回值，或只返回一个 `error`。
- 必须写 `phase`。`order` 是整数，不写时为 0。

阶段按下面的顺序执行：

`pre → kind → config → component → entity → protocol → nest → route → post`

同一阶段内，`order` 小的先执行。`order` 相同时按包导入路径和函数名排序，所以生成结果是稳定的。

生成器生成的注册函数一般已经带了标记，业务代码不要再注册一遍。

### 生成结果不对时怎么查

按下面的顺序检查：

1. 标记写在正确的声明上。定义文件在 `roost.yaml` 配置的扫描目录里，对应的 feature 已启用。
2. 生成顺序是先 DAO，再 Entity，再 Nest。用 `roost generate` 统一生成，它会处理这个依赖顺序。
3. 检查 Snapshot 和 DTO 的 import。写在 tag 里的类型名不算 Go 代码引用。共享请求不要定义在 handler 包里，否则 Sender 会形成导入环。
4. 运行 `roost generate --check` 和 `roost id check`，再编译工程，跑对应的场景。
5. 改字段、schema 或编号之前，先确认对存储和网络协议的影响。

### 查一个标记接受哪些键

每种标记接受的键定义在[注释参数词表](../internal/marker/options.go)里。写了词表之外的键，生成时会直接报错。键通过了词表检查，具体生成器仍可能因为类型或语义不对而拒绝它。

这些类型和语义检查写在各生成器的解析器里：DAO 的 [parse](../internal/dao/parse.go) 和 [remote_views](../internal/dao/remote_views.go)，Entity 的 [parse](../internal/entity/parse.go)，Nest 的 [parse](../internal/nest/parse.go)，Protocol 的 [parse](../internal/protocol/parse.go)，配置表的 [main](../internal/tablegen/main.go)。

## 限制

### DAO 与存储

- `dao` 和 `remoteview` 只决定字段有没有资格同步或发布，接收方、订阅和权限仍要业务自己接线。
- 持久文档必须匹配 DAO 当前的 `schema=`，框架不自动迁移；改键时要手工提高 `schema=` 并离线迁移数据，或换新库。
- 数字短键只省下字段名、更新路径和未压缩 BSON 的字节，Mongo CPU、磁盘和端到端 TPS 不会按同样比例改善。
- `store` 变更告警只比较输出目录里上一次的生成物：首次生成、删了基线或换到没有基线的目录时查不出历史变化；它也不是运行期监控，不记录整个 Git 历史上的编号。

### Remote 视图与请求

- 视图名不是权限系统；改了带 `remoteview` 的字段形状会改变视图 schema，和旧快照不兼容，已有缓存也不会自动重建。
- `remote:"...,required"` 只保证视图存在，不做公会成员之类的权限校验，权限要在 handler 里自己查。

### Nest、协议与 RPC

- `durability=strict` 确认的是本地 WAL 已持久，此时 Mongo 可能还没投影完成。
- `//roost:rpc` 方法不能写 `reliable`：解析器认识这个词，但校验会拒绝；要走 JetStream，在 owner / client 上配 `nats.rpc.transport=jetstream`。
- `tags=local` 只是协议分类，不会自动授权，访问控制要自己做。

### 配置表与属性

- `parser:"json"` 的内容不会被当成自定义 Go 解析函数去查找，只要非空就按 JSON 解析。
- cfggen 和 tablegen 的输出不能混用。
- 属性只支持整数。

### 生成

- `roost generate` 成功只说明代码生成完了，运行时的 Mod、resolver 和授权要你自己接好，并用实际场景验证。
- 改字段、schema 或编号后，不能靠保留旧的生成文件来兼容旧格式，改之前要先评估存储和网络协议的影响。
