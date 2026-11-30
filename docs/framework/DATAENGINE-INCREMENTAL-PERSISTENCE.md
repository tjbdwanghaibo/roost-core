# DataEngine 递归增量持久化

生成的 Mongo DAO 不会每次把整份文档写回 Mongo。setter 会记下哪些字段、哪个 map key、哪个 list 下标变了，提交时只对这些路径生成 `$set` / `$unset`。定义 DAO 字段、想知道某次修改会落成什么 Mongo 更新，或者要手写 DAO 时，读这篇。

持久格式仍是 BSON，WAL codec 和客户端 PB 同步协议都没变。core 和生成器要配套，换版本后重新生成 DAO。这套机制没有额外的开关配置。

## 最短用法

给 DAO 和它的嵌套类型的每个字段写 `store` 键，推荐数字短键：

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

重新生成后，业务代码照常调生成的 setter。改 `Equipment[7].Strength` 时，Mongo 收到的是对路径 `2.7.1` 的 `$set`，而不是整份文档。

## 声明存储键

**`store` tag** 是 DAO 字段在 BSON 里的存储键，必填。

- 所有生成的 DAO 字段和嵌套字段都要写，包括 nocoll 和 nopersist 字段。只有 `dao:"-"` 排除的字段例外。
- 业务定义里不再接受 `bson` tag。生成物内部仍然用 `bson` 交给 Mongo 驱动。
- 数字键是 BSON 的字符串键，跟 PB wire tag 无关。PB 的字段名和编号不变。
- 仓内已有的定义显式保留了原来的键，生成器不会自动重新编号。
- 业务要改已有字段的键，必须手工提升 `schema=`。旧数据要离线处理，框架不做自动迁移。

键的取值规则、编号建议和稳定编号的注意事项见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)。

## 重新生成时的检查

`store` 声明有问题时，生成器在写出文件之前就失败，上一次的生成物保持不变。会失败的情况有：缺少 `store`、键重复、键不合法，以及还在用旧的 `bson` 输入。

重新生成时，生成器会把这次的键和选项（如 `omitempty`）跟上一次产物比较。比较范围包括同一类型内两个字段交换键、嵌套字段和非持久字段。有变化就打印旧值、新值，并提示你检查 schema 和消费方。同一份定义再生成一次，不会重复告警。

不同工程里的生成和检查入口：

| 场景 | 命令 |
| --- | --- |
| core 根仓 | `go generate ./...` |
| 有 `roost.yaml` 的生成工程 | `roost generate`；只检查生成物是否最新、不写文件时用 `roost generate --check` |

## 一次修改怎么落到 Mongo

整条链路是：

生成 setter → Nest 事务内登记 FullMask / PersistPaths → PrepareMutation 冻结 BSON → WAL → Mongo 投影

setter 只做登记，不立即落库，也不扫描旧文档去算差值。

- 整个顶层字段被替换时，用 `PersistChange.FullMask` 登记一个字段位，不分配路径节点。
- 只有子路径变化时，才在 `PersistPaths` 里记下字段、key 或 index 组成的路径。
- 同一字段的完整登记会覆盖它的子路径，但不会扩大到别的字段。
- 每次调用 setter 都会让事务 revision 加一。

提交时，框架沿登记的路径读取最终值。相同路径合并，父节点整体替换会盖掉它下面的子操作。先删除再重建的，写入最终状态。

`PersistPaths` 和 Sync 共用路径节点类型，但各有各的变化树。持久变化树只属于当前 Nest 事务，跟 Sync 确认无关，客户端确认同步不会清掉待持久的变化。事务被拒绝时，数据、版本和变化记录一起回滚。

冻结后的 Mutation 不引用可变的业务数据，所以 WAL 回放不会再去读在线 Entity。失败回滚、Sync 确认、WAL 和 Mongo 的持久级别都和原来一样。

## 写入粒度

| 业务操作 | Mongo 更新 |
| --- | --- |
| struct 的一个字段变化 | `$set: {"pos.x": value}` |
| map 元素内部嵌套字段变化 | `$set: {"equips.2.gems.3.level": value}` |
| map 删除 key | `$unset: {"items.5": ""}` |
| list 某个元素或元素内部字段变化 | `$set: {"friends.50": value}` 或 `"squad.50.star"` |
| 非空 list 追加 | 用追加后的 index 写入；连续追加只记录新增位置 |
| bytes / binary 字段变化 | 整个 BSON binary，不按 list index 更新 |
| 首次持久化、显式整 DAO 写入 | Put，完整文档 |

路径用的是 BSON 存储键，不是 Go 字段名，也不是 PB 字段名。

修改必须经过生成的 setter。嵌套对象要靠生成的拥有者回调连回父对象。

## 什么时候整体替换

下面这些情况不走子路径，而是替换整个字段或容器：

| 情况 | 做法 |
| --- | --- |
| list 整体赋值、重排、截断 | 替换完整字段。不生成会改变后续 index 含义的删除补丁 |
| nil 或空容器第一次新增元素 | 替换完整字段。冷加载后的值可能是 BSON null，不能往 null 下面写子路径 |
| map key 不能安全写成 Mongo 点路径 | 替换整个 map |
| 一个容器里被直接替换或删除的子节点数达到当前元素数 | 替换整个容器 |
| 当前事务的变化树超过 4096 个节点 | 所有脏的顶层字段都完整替换 |

关于密度规则：只改元素内部叶子不计入替换数，所以只有一个大对象的容器仍然能局部更新。这是按结构判断的，不会把两种写法都编码出来比字节大小。

为了凑最小的更新，框架不会额外序列化完整的旧值。集合和嵌套更新收益明显。纯标量更新的载荷不变，路径跟踪和准入校验还会多一点准备开销。同机对照数据见[性能报告](../performance/DATAENGINE-PERSIST-PATHS.md)，其中也有标量准备成本、集合代价和短键字节的对照。

## 持久安全

WAL 准入、fsync 策略、版本 CAS、事务原子性、幂等回放和连续 checkpoint 的契约都不变。

更新进入 WAL 之前会做路径冲突检查。重复路径和父子重叠的路径会被拒绝，跨 `$set` 和 `$unset` 的冲突也算。错误是 `ErrInvalidPatchPath`。这样无法投影到 Mongo 的记录不会进入 WAL。

## 源码位置

| 文件 | 内容 |
| --- | --- |
| `framework/dataengine/persist_paths.go` | 有界的事务路径树 |
| `framework/nest/persist_change.go` | 事务登记、深拷贝与生命周期 |
| `codegen/internal/dao/persist_paths.go` | 生成类型化的递归 BSON 更新代码；setter 接线在模板里 |
| `framework/dataengine/validate.go` | 准入前的路径冲突检查 |
| `codegen/internal/dao/testdata/runtime/persist_paths_test.go` | 生成代码的运行回归 |

## 运行测试

真实 Mongo 回归需要你自己准备一个隔离的 Mongo replica set。每个用例会创建并清理自己的数据库。

```sh
ROOST_DATAENGINE_IT_MONGO_URI='mongodb://127.0.0.1:29373/?replicaSet=roostPersist' \
ROOST_CORE_REPLACE="$PWD" sh codegen/scripts/dao-golden-runtime.sh
go test -race ./framework/dataengine ./framework/nest ./framework/nestwal ./framework/dataengine/engine ./codegen/internal/dao ./codegen/internal/entity -count=1
```

不设置 `ROOST_DATAENGINE_IT_MONGO_URI` 时，真实 Mongo 用例会跳过。这时测试通过不说明落库是对的。

真实 Mongo 回归覆盖嵌套字段、集合删除、list 下标和追加、父子替换、null 冷加载、文件 WAL 关闭后重开、重复投影和冷加载结果。另有事务拒绝、Sync 确认独立性、冻结数据不变、特殊 key 和预算回退的回归。

## 限制

- 修改必须经过生成的 setter。不支持绕过 setter 直接改内部容器。
- 手写 DAO 不要登记有歧义的路径。重复路径和父子重叠路径会在 WAL 准入时以 `ErrInvalidPatchPath` 拒绝。
- 改已有字段的 `store` 键要手工提升 `schema=` 并离线处理旧数据。框架不会自动迁移，也不会读旧键。
- 生成器只能对比输出目录里上一次的产物，所以生成物要纳入版本控制。基线被删掉或者第一次生成时，之前的键变化追溯不到。运行时不会监听源码 tag，不会自动改库，也不会自动编号。
- 纯标量更新的载荷没有变小，还多了路径跟踪和准入校验的准备开销。增量持久化不会让所有业务都变快。
- Remote 权威信封没有改，Remote 仍然按完整 payload 提交。
- 普通 Entity 的 WAL 成本和 Mongo 的事务、journal 成本都还在。BSON 更新变小，Mongo 磁盘写放大不会按比例下降。
- 目前没有 Linux、生产长稳或远端 Mongo 容量方面的测试结论。
