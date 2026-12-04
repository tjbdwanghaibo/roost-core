# DataEngine 递归增量持久化

生成的 Mongo DAO 不会在每次修改后把整份文档写回 MongoDB。生成的 setter 会自动记录变动的字段、map key 与 list 下标，事务提交时仅针对这些路径生成 BSON `$set` / `$unset`。

持久格式依然是 BSON，WAL codec 与客户端 Protobuf 同步协议均保持不变。此能力默认启用、无需额外开关，只需保持 `roost-core` 与代码生成器版本一致并重新生成 DAO。

## 1. 最短用法与 `store` 键声明

为 DAO 及所有嵌套结构体的字段标注 `store` tag（推荐使用简短数字键以减少 BSON 路径体积）：

```go
//roost:dao coll=players db=game schema=2
type PlayerDao struct {
    Experience int64                `store:"1"`
    Equipment  map[int64]*Equipment `store:"2"`
}

type Equipment struct {
    Strength int32 `store:"1"`
    Quantity int32 `store:"2"`
}
```

重新生成后，业务照常调用 setter。修改 `Equipment[7].Strength` 时，MongoDB 收到的更新是 `$set: {"2.7.1": <value>}`，而非整文档覆盖。

声明规则：

- **必填范围**：所有生成的 DAO 字段和嵌套字段（含 `nocoll`、`nopersist`）都必须写 `store` tag，仅 `dao:"-"` 排除的字段例外。
- **不再接受 `bson` tag**：业务定义里统一用 `store`；生成代码内部会自行输出 `bson` tag 交给 MongoDB 驱动。
- **与 Protobuf 无关**：数字短键只是 BSON 存储键名，不影响 PB 字段名与线协议编号。
- **变更键必须升 schema**：生成器不会自动重排编号；如果要修改已有字段的 `store` 键，必须手动递增 `schema=` 并离线迁移旧数据（框架不会读取旧键或自动迁移）。完整编号建议见 [tag 手册](../../codegen/docs/TAGS.zh-CN.md)。

## 2. 生成期校验与变更提示

声明缺失 `store`、键重复、键非法或残留旧 `bson` tag 时，生成器会在写出文件前直接失败，保留上一次产物不变。

重新生成时，生成器还会将本次键名与选项（如 `omitempty`）与输出目录里的上一次产物比对（含字段互换键、嵌套字段与非持久字段），发现变化会打印旧值/新值并提醒核对 schema 与下游消费方。因此生成物应纳入版本控制；若基线被清空或首次生成，则无法自动追溯历史键变化。

| 工程类型 | 生成与校验命令 |
| --- | --- |
| `roost-core` 根仓 | `go generate ./...` |
| 含 `roost.yaml` 的业务工程 | `roost generate`；仅检查最新状态不写文件用 `roost generate --check` |

## 3. 提交流程与事务隔离

增量持久化沿用 DataEngine 既有链路：

`生成 setter → Nest 事务登记 FullMask / PersistPaths → PrepareMutation 冻结 BSON → WAL → MongoDB 异步落库`

setter 只做轻量登记，不立即落库，也不扫描旧文档做 diff：

- 顶层字段被整体替换时，仅在 `PersistChange.FullMask` 上置一位，不分配路径节点；
- 只有子路径变化时，才在 `PersistPaths` 中记录字段、key 或 index 路径；
- 同一字段的完整替换会覆盖其所有子路径，不影响其他字段；每次 setter 调用递增事务 revision。

提交时，框架沿登记路径读取最终值：重复路径合并，父节点整体替换覆盖子节点操作，先删后建只落盘最终状态。`PersistPaths` 与 Sync 虽然共用路径节点类型，但持有完全独立的变化树——客户端同步确认不会清除待持久化变更，事务被拒时数据、版本与变更记录一并回滚。

冻结后的 Mutation 不持有任何可变业务引用，WAL 回放无需再访问在线 Entity。Remote 托管实体不走递归增量路径，仍按完整 payload 提交。

## 4. 写入粒度与整字段回退条件

所有修改必须经由生成的 setter（绕过 setter 直接改内部容器不会被追踪），嵌套对象依赖生成的拥有者回调回传脏路径：

| 业务操作 | 生成的 MongoDB 更新（使用 BSON `store` 键） |
| --- | --- |
| 修改嵌套 struct 字段 | `$set: {"pos.x": value}` |
| 修改 map 元素的嵌套字段 | `$set: {"equips.2.gems.3.level": value}` |
| 删除 map key | `$unset: {"items.5": ""}` |
| 修改 list 元素或其子字段 | `$set: {"friends.50": value}` 或 `"squad.50.star"` |
| 非空 list 追加 | 按追加后的 index 写入；连续追加只记新增位置 |
| 修改 `bytes` / binary 字段 | 整体写入 BSON binary，不按字节下标拆分 |
| 首次持久化、显式整 DAO 写入 | Put（整文档） |

出现以下任一情况时，框架自动退回整字段或整容器替换，而非拼装细碎子路径：

| 触发条件 | 回退策略与原因 |
| --- | --- |
| list 整体赋值、重排或截断 | 替换整个 list 字段，避免生成改变后续 index 含义的删改补丁。 |
| `nil` 或空容器首次插入元素 | 替换整个字段；冷加载结果可能是 BSON `null`，不能直接向 `null` 下写子路径。 |
| map key 无法安全表达为 Mongo 点路径 | 替换整个 map。 |
| 容器内被直接替换或删除的子节点数 ≥ 当前元素数 | 替换整个容器（只改元素内部叶子字段不计入替换数，保证大对象单元素容器仍可局部更新）。 |
| 当前事务的变化树超过 **4096** 个节点 | 所有脏顶层字段整字段替换。 |

框架按上述结构规则直接判定，不额外编码完整旧值来做字节大小对比。对于集合和深层嵌套对象，BSON 载荷缩小收益明显；对于纯标量字段更新，载荷本身不会变小，还会多出少量路径跟踪与准入校验开销，同时 WAL 成本与 MongoDB 事务/journal 写放大不会按载荷比例等比下降。同机实测对照见[增量持久化性能报告](../performance/dataengine-persist-paths.md)。

## 5. 持久安全与冲突拦截

WAL 准入、fsync 策略、版本 CAS、事务原子性、幂等回放和连续 checkpoint 契约全部保持不变。

记录进入 WAL 之前，框架会执行路径冲突检查（`framework/dataengine/validate.go`）：同一条 Patch 内出现重复路径或父子重叠路径（含跨 `$set` 与 `$unset` 的冲突）会在准入前被拒绝并返回 `ErrInvalidPatchPath`，避免无法在 MongoDB 执行的更新进入 WAL。手写 DAO 时切勿登记歧义路径。

## 6. 源码与验证

| 文件 | 职责 |
| --- | --- |
| `framework/dataengine/persist_paths.go` | 有界事务路径树 |
| `framework/nest/persist_change.go` | 事务登记、深拷贝与生命周期 |
| `codegen/internal/dao/persist_paths.go` | 生成类型化递归 BSON 更新代码 |
| `framework/dataengine/validate.go` | WAL 准入前路径冲突检查 |
| `codegen/internal/dao/testdata/runtime/persist_paths_test.go` | 生成代码运行时回归 |

运行完整测试（真实 Mongo 回归需要隔离的副本集；未设置 `ROOST_DATAENGINE_IT_MONGO_URI` 时真实库用例会被跳过）：

```sh
ROOST_DATAENGINE_IT_MONGO_URI='mongodb://127.0.0.1:29373/?replicaSet=roostPersist' \
ROOST_CORE_REPLACE="$PWD" sh codegen/scripts/dao-golden-runtime.sh

go test -race ./framework/dataengine ./framework/nest ./framework/nestwal ./framework/dataengine/engine ./codegen/internal/dao ./codegen/internal/entity -count=1
```

真实 Mongo 回归覆盖嵌套字段、集合删除、list 下标与追加、父子覆盖、`null` 冷加载、WAL 重启恢复、重复投影、事务拒绝、Sync 确认独立性、冻结不可变、特殊 key 与 4096 节点预算回退。
