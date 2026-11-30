# 业务 schema 变更

业务改了 DAO 的持久结构，比如字段改名、改形状、拆分或合并，库里的旧文档就和新程序对不上了。Roost 运行时只认当前 schema，不会在加载时自动转换。这篇讲怎样判断要不要迁移，以及怎样在停写之后把旧文档一次性转成新 schema。改 DAO 字段之前先读一遍。

完整可运行的示例在 game-demo 模板里：[db/migrations](../../demo/db/migrations/player.go.tmpl) 是迁移步骤，[offline.go](../../demo/db/migrations/offline.go.tmpl) 是离线执行器，[cmd/schemamigrate](../../demo/cmd/schemamigrate/main.go.tmpl) 是命令行工具。

## 最短路径

所有写这个集合的进程正常停机、整库备份做完之后，在生成工程里依次运行：

```sh
go run ./cmd/schemamigrate -mongo "$URI" plan      # dry-run
go run ./cmd/schemamigrate -mongo "$URI" apply     # 备份 + 条件改写
go run ./cmd/schemamigrate -mongo "$URI" verify    # 切换前验收
# 新程序写入之前发现问题：
go run ./cmd/schemamigrate -mongo "$URI" rollback
```

`verify` 退出码为 0 之后再启动新程序。每一步要检查什么，见[离线迁移流程](#离线迁移流程)。

## 运行时怎样对待 schema

DAO 标记声明当前 schema：

```go
//roost:dao coll=player db=planet schema=3
```

`db=` 不写时默认是工程名。生成器据此生成常量 `PlayerDaoSchemaVersion`。投影器写文档时带上 `_schema` 字段，见 [mongo_projection.go](../../framework/dataengine/engine/mongo_projection.go)。

冷加载时，框架先检查聚合里**全部** DAO 的 `_schema` 都等于当前版本，然后才水合和发布实体。检查在 [entity_repository.go](../../framework/dataengine/engine/entity_repository.go) 的 `checkAggregateSchemas` 里。生成的 `RestorePersisted` 在解码前再检查一次。

旧版本和未来版本都会被拒绝，返回 `dataengine.ErrSchemaMismatch`。框架不会自动转换，也不会写回。报错长这样：

```text
dataengine: persisted schema does not match runtime schema: resource=player entity=2049028 stored_schema=1 target_schema=2
```

墓碑（`_deleted: true`）在冷加载时读作“删过档”，返回 `ErrEntityAggregateDeleted`。墓碑不水合，也不检查 schema。

通用工具 [`infra/storage/migration`](../../infra/storage/migration/migration.go) 只负责登记步骤和按版本链执行（`Registry.Register`、`RunFrom`）。它不接入加载路径。

## 用 store 标签声明持久键

DAO 定义里的每个字段都必须写 `store:"x"`，`x` 就是这个字段在库里的**持久键**。`roost add dao` 生成的骨架注释就是这样写的。

| 规则 | 说明 |
| --- | --- |
| 必须写 | 缺少 `store` 标签时生成失败 |
| 键的形式 | 无前导零的正十进制数字，或以字母开头、只含字母数字下划线的标识符 |
| 不能以 `_` 开头 | `_` 开头的键留给 `_id`、`_schema`、`_version` 等元数据 |
| 不能重复 | 同一类型内两个字段不能用同一个键 |
| 选项 | 只认 `omitempty` |
| 不允许 | `store:"-"`，以及在 DAO 输入里写 `bson` 标签 |

违反任何一条，`roost generate` 报错。

生成的 `gen_<x>_dao.go` 里有一个持久文档结构体 `<dao>PersistDoc`，嵌套类型对应 `<type>BSONDoc`。每个字段的显式 `bson` 标签就是它的存储键。整文档写入、水合、回滚快照和增量补丁都用这些键。

## 改 Go 字段名而不迁移

要改 Go 字段名又保住数据，保留原来的 `store` 键：

```go
Coins int64 `store:"gold"`
```

键没变，就不需要迁移。生成期和加载期都不会告警。

## 改字段时的告警

改字段不会被拒绝，但会在两个地方告警。

### 生成期

`roost generate` 把工作树里上一次的生成物当作基线，和这次的定义比较。下面每种变化各打印一条 `WARN`，写明后果，并提示 `schema=` 有没有提高：

- 同一字段的 store 标签变了，包括交换两个键和增减 `omitempty`。
- 持久键消失：改名没保留 `store` 键、删字段、`persist` 改成 `nopersist`。
- 新增持久键。
- 字段类型变了。

持久键消失时的告警形如：

```text
WARN: <Dao>: stored key "gold" (Gold int64) is no longer generated ...
```

基线只是工作树里的文件。再生成一次，同样的变化就不再告警。

### 加载期

生成的 `RestorePersisted` 发现库里有、持久文档结构体里没有的键时，会打印：

```text
dataengine: stored document has a key the DAO does not declare; it is no longer read
```

日志带 `dao`、`key`、`first_id` 字段，另有一条 `hint` 说明后果和做法。同一进程里同一 DAO 的同一个键只打一次。嵌套路径里的 map 键和下标写作 `*`。每次出现都计入 `dataengine.dao.unknown_stored_key.total{dao}`。

文档照常加载，但**不读入**这个键的值。库里缺少的键给零值，这是加字段的正常情况，不告警。

## 库里多出来的旧键

库里有、DAO 没声明的键，包括顶层和嵌套子文档里的，不会读入，也不在内存里携带。

- 下一次整文档写回会把它从文档里去掉。Remote 托管实体替换 data 信封也算整文档写回。
- 单字段补丁（`$set`）不碰它。它留在库里，但不再被读取。要清掉它，用一次性离线迁移。

**警告：改名或删字段之前，要么保留原 `store` 键，要么先离线迁移再提高 `schema=`。** 否则旧数据不再加载，下一次整文档写回就丢了。框架只负责通知，也就是生成期和加载期的 WARN 与计数，不会替你保留旧值。

## 判断要不要迁移

schema 变更是一次运维操作：停写之后把库里的旧文档一次性转成当前 schema，再启动只认当前 schema 的新程序。

| 改动 | 要不要迁移 | 说明 |
| --- | --- | --- |
| 加字段 | 不要 | BSON 解码给零值。仍要按需提高 `schema=` |
| 改 Go 字段名并保留 `store` 键 | 不要 | 持久键没变 |
| 改形状，例如扁平字段变成子文档 | 要 | 新程序启动之前迁移 |
| 改名没保留 `store` 键 | 要 | 新程序启动之前迁移 |
| 删字段，而旧值仍有用 | 要 | 新程序启动之前迁移 |
| 改字段类型 | 类型不兼容时要 | 旧值按新类型解码，解码不了的值会让加载失败 |

迁移时把旧键的值搬到新键，并在同一个迁移步骤里 `$unset` 旧键。新程序不读旧键，整文档写回也会删掉它。

## 离线迁移流程

每一步的检查点不满足，就不进入下一步。

| 步骤 | 做什么 | 用到的现有能力 | 检查点 |
| --- | --- | --- | --- |
| 0 准备 | 新程序把 `schema=` 加 1 并 `roost generate`。为每个改形状的 DAO 写一个 `migration.Step` 和一个 `Check`。Step 只读旧版本真的有的字段。Check 用生成 DAO 的 `RestorePersisted` 按新 schema 解码，再检查业务不变量 | `infra/storage/migration`；生成 DAO | 步骤和校验的单元测试通过（示例：`db/migrations/player_test.go`） |
| 1 停写 | 所有写这些集合的进程按正常停机流程退出：Service.Shutdown 之后各 Mod 逆序停止；DataEngine 停机先 `Projector.Flush`（WAL fsync，回放到没有可处理的记录）再关闭；单实例锁最后释放 | `Runtime.Shutdown`（[runtime.go](../../framework/dataengine/engine/runtime.go)）；App 单实例锁（[singleton.go](../../framework/app/singleton.go)） | 进程已退出；每个 sid 的 WAL 已全部确认（`cmd/sidmove wal-drained`）；单实例锁键不存在（`cmd/sidmove singleton`）。两个命令的用法见 [Player 跨机迁移](PLAYER-MIGRATION.md)的“检查工具”一节。异常退出的进程先在原 WAL 目录上重启恢复，再正常停机，不能直接迁移 |
| 2 备份 | 整库备份（`mongodump` 或存储快照）。执行器另外把每份被改写文档的原样副本写进备份集合 | Mongo 运维；执行器的 `Backup` 集合 | 备份可读，能恢复到隔离库 |
| 3 dry-run | `schemamigrate plan`：读全部文档，转换并 `Check`，不写 | 执行器 `Job.Plan` | `pending` 是待迁移数，`converted` 等于它。任何一份失败，整次拒绝 |
| 4 转换 | `schemamigrate apply`：先完整跑一遍 plan，全部通过才逐份“写备份，再条件改写”。条件是 `_id`、原 `_version` 和原 `_schema`。改写后 `_schema` 为新版本，`_version` 加 1，`_last_tx` 记为 `schema-migration:<步骤名>` | 执行器 `Job.Apply` | 条件不成立说明还有人在写，以 `ErrNotStopped` 中止。中断后重跑会从剩下的文档继续 |
| 5 校验 | `schemamigrate verify`：没有旧版本的活文档，每份新版本文档都能被 `Check` 接受 | 执行器 `Job.Verify` | `pending` 为 0，退出码 0 |
| 6 切换版本 | 启动新程序，用新 WAL 目录或已全部确认的原目录。抽样读写验证 | 冷加载的 schema 检查 | 没有 `ErrSchemaMismatch`；首批写入的 `_version` 从迁移后的版本继续 |
| 7 回退 | 新程序写入之前：`schemamigrate rollback` 用备份集合原样恢复，只恢复仍是迁移写的那一版，之后旧程序可以再启动。新程序写入之后：迁移后被写过的文档列为 `refused`，不覆盖。这时只能向前修复，或者停写后恢复整库备份并接受丢失备份之后的写入，由业务决定 | 执行器 `Job.Rollback`；整库备份 | `rolled_back` 等于迁移数；有 `refused` 时退出码非零 |

第 1 步的检查点不能省。只看停机命令返回了，不足以证明真的停写了。比如进程控制脚本把子 shell 的 PID 当成了 game 的 PID，旧进程其实还在跑。这时 `sidmove wal-drained` 会以 “a process still holds this WAL” 拒绝。

### 改写时 `_version` 为什么加 1

投影器的条件写只比较 `_id` 和 `_version`（`mutationFilter`），不看 `_schema`。

如果迁移保持原 `_version`，一个没停干净的旧进程仍然能按旧版本条件把旧 schema 写回去。加 1 之后，它的条件必然失败，投影以冲突 fatal 暴露出来，而不是静默覆盖。

新程序从加 1 后的版本继续写。`_last_tx` 标记让回退和审计能区分“迁移写的版本”和“业务写的版本”。

## 一个聚合有多个持久 DAO

每个改了形状的 DAO 各跑一个 Job。它们都要在停写期间完成，全部 `verify` 通过之后才启动新程序。

## schemamigrate 命令

game-demo 生成的 `cmd/schemamigrate` 迁移 Player 集合。每个子命令打印一份 JSON 报告，失败时以非零码退出。

```text
schemamigrate [-mongo uri] [-config file] [-sid n] [-db name] [-coll name] [-backup name] plan|apply|verify|rollback
```

| 子命令 | 作用 |
| --- | --- |
| `plan` | dry-run：转换并校验全部文档，不写 |
| `apply` | 先 plan，全部通过才逐份“备份，再条件改写” |
| `verify` | 切换版本前的验收：没有旧版本文档，全部能按当前 schema 解码 |
| `rollback` | 新程序写入之前，用备份原样恢复 |

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-mongo` | `mongodb://127.0.0.1:27017/?replicaSet=rs0` | game 进程写 Player 文档的 Mongo，即 `config.game.yaml` 里的 `mongo.uri` |
| `-config` | `configs/service/config.game.yaml` | game 服务配置，用它的 `dataengine.databases` 换算物理库 |
| `-sid` | `0` | Player 文档所在的 game sid。0 表示用配置里的 sid |
| `-db` | 空 | Player 集合所在的物理库名。空时按 `-config` 和 `-sid` 换算 |
| `-coll` | Player DAO 的集合名 | 要迁移的集合 |
| `-backup` | `<Player DAO 的集合名>_schema1_backup`，例如 `player_schema1_backup` | 保存每份被改写文档原样副本的集合，回退从这里恢复 |
| `-timeout` | `30m` | 整次运行的上限 |

报告字段：

| 字段 | 含义 |
| --- | --- |
| `mode` | 子命令名 |
| `collection` | `<库>.<集合>` |
| `from`、`to` | 起止 schema |
| `pending` | 仍处于 `from` 的文档数。apply 成功后为 0 |
| `at_target` | 已经处于 `to` 的活文档数，包括本次转换的 |
| `tombstones` | 墓碑数。墓碑不转换 |
| `converted` | 本次转换并通过 `Check` 的份数。plan 只转换不写 |
| `written` | 本次写回的份数 |
| `resumed` | 上次中断时已经写好（rollback 时是上一次回退已经恢复）、本次按幂等跳过的份数 |
| `rolled_back` | 只用于 rollback：恢复的份数 |
| `refused` | 只用于 rollback：迁移后已被业务写过、不能原样恢复的文档 |

### Player 文档在哪个库

Player DAO 的 `db=main` 是逻辑库名。工具按 `-config` 的 `dataengine.databases` 把它换算成物理库，再加上 `mongo.database_prefix`，和 game 进程用同一条规则（`kitdataengine.DAODatabaseFile`）。Player DAO 是 `dbscope=sid`，按服分库，物理库名后面还要加 `_<sid>`。所以一次迁移一个服的库。配置和 `-sid` 都没有给出 sid 时，工具报错。

`-db` 可以直接给完整的物理库名，跳过换算。

迁移期间不要改库名映射。改映射本身是一次数据搬迁，做法见 [Player 跨机迁移](PLAYER-MIGRATION.md)的“改 DAO 库名映射”一节。

## 示例：demo 的 Player 迁移

教学步骤 `player_weapon_to_equipment` 把 Player 从 schema 1 直接转换到当前版本（`db.PlayerDaoSchemaVersion`）：旧文档里扁平的 `weapon_id` 变成 equipment 模块的 `equipment.1.1`，也就是槽位 1。没有武器的文档只删掉 `weapon_id`。

demo 只提供从 schema 1 到当前版本这一步。处于两者之间的旧 demo 数据，以及旧的 PurchaseClaims、待发订单数据，不在迁移范围内：执行器遇到中间版本会整次拒绝，运行期加载同样拒绝。

`Check` 用生成 DAO 的 `RestorePersisted` 按当前 schema 解码，核对 `_id`，再确认旧武器落在了武器槽里、`weapon_id` 不再存在。

步骤登记写在 `PlayerSteps()` 里显式调用，没有放进 `init()`。

## 运行迁移测试

单元测试在生成工程的 `db/migrations/player_test.go`，覆盖这些情况：

- 步骤对各种数字类型和无武器文档的处理。
- plan 不写；apply 原样备份并推进版本；结果能被生成 DAO 按当前 schema 加载；重复 apply 不再改写；墓碑不动。
- 任一份校验失败，或遇到未知 schema、Remote 信封时，一份都不写。
- 有写入者没停时返回 `ErrNotStopped`，不覆盖对方的写入。
- 回退只恢复迁移写的版本，之后被写过的文档列为 `refused`。

在生成工程里运行：

```sh
go test ./db/migrations/
```

`TestPlayerMigrationRealMongo` 在真实副本集上跑同一流程。没有设置 `ROOST_MIGRATION_IT_MONGO_URI` 时它会跳过。[scripts/test-demo-generated.sh](../../scripts/test-demo-generated.sh) 会设置这个变量并选中它。

## 限制

- 执行器只处理 `From` 和 `To` 两个版本。集合里出现别的 schema，或者文档缺 `_version`、`_schema`，执行器在写任何东西之前整次拒绝，返回 `ErrUnexpectedDocument`。
- 带 `_ver` 的 Remote 版本信封会被整次拒绝。Remote 托管实体的版本、所有权和 fence 由 Remote 链路维护，不能用这个执行器改写。
- 不支持在线迁移，比如双读期或灰度。迁移期间业务必须停写。
- 执行器不能替你停写。它只在条件写失败时发现还有人在写，并以 `ErrNotStopped` 中止。停写要靠第 1 步的检查点确认。
- 新程序写入之后，`rollback` 不会覆盖被写过的文档。只能向前修复，或者恢复整库备份并接受丢失之后的写入。
- 没有生成迁移骨架的命令。步骤、校验和执行器要自己写，可以照 demo 的 `db/migrations` 改。
- 单字段补丁不会清掉库里的旧键。旧键会一直留在文档里，直到下一次整文档写回或一次离线迁移。
