# 业务 Schema 变更操作手册

Roost 运行时只接受与当前 DAO `schema=` 声明完全一致的持久文档，冷加载阶段不做自动转换，也不支持在线双读或灰度迁移。当业务需要调整 DAO 持久结构（改形状、拆合字段、不兼容类型变更或变更 `store` 键）时，必须在停写窗口内完成一次性离线迁移，再上线新版本程序。

完整可运行的迁移参考位于 `game-demo` 模板：迁移步骤 [db/migrations](../../demo/db/migrations/player.go.tmpl)、离线执行器 [offline.go](../../demo/db/migrations/offline.go.tmpl) 及命令行工具 [cmd/schemamigrate](../../demo/cmd/schemamigrate/main.go.tmpl)。通用版本链执行工具位于 [`infra/storage/migration`](../../infra/storage/migration/migration.go)（不接入运行时加载路径）。

## 1. 上线前准备：判断是否需要迁移

### 1.1 运行时 Schema 与 `store` 键规则

每个持久化 DAO 通过标记声明当前 schema 版本（`db=` 省略时默认为工程名），生成器产出 `<Dao>SchemaVersion` 常量，投影器写库时写入 `_schema` 字段（见 [mongo_projection.go](../../framework/dataengine/engine/mongo_projection.go)）：

```go
//roost:dao coll=player db=planet schema=3
```

冷加载时框架在 [entity_repository.go](../../framework/dataengine/engine/entity_repository.go) 的 `checkAggregateSchemas` 中校验聚合内**全部** DAO 的 `_schema` 均等于运行时版本（`RestorePersisted` 解码前再次校验）。低于或高于当前版本的文档都会被拒绝并返回 `dataengine.ErrSchemaMismatch`；墓碑文档（`_deleted: true`）直接返回 `ErrEntityAggregateDeleted`，不水合也不校验 schema。

DAO 中每个持久字段必须显式声明 `store:"<key>"`：

- 键必须是无前导零的正十进制数，或以字母开头、仅含字母数字下划线的标识符；同一类型内不可重复。
- 禁止以 `_` 开头（保留给 `_id`、`_schema`、`_version` 等元数据）；仅支持 `omitempty` 选项；禁止 `store:"-"` 与在 DAO 输入中手写 `bson` 标签。
- **仅修改 Go 字段名时，保留原 `store` 键（如 ``Coins int64 `store:"gold"` ``）即可免迁移。**

### 1.2 变更判定表

| DAO 改动 | 是否需要离线迁移 | 处理要点 |
| --- | --- | --- |
| 新增字段 | 否 | BSON 解码自动赋零值；按需同步提高 `schema=` |
| 仅改 Go 字段名并保留原 `store` 键 | 否 | 持久键不变，无生成期与加载期告警 |
| 改名且未保留原 `store` 键 | **是** | 停写后把旧键搬到新键并 `$unset` 旧键，再提高 `schema=` |
| 改变字段形状（如扁平字段改子文档） | **是** | 停写后离线转换，新程序启动前完成 |
| 删除字段且旧值仍需保留或转换 | **是** | 停写后先转换/搬迁，再删除旧键 |
| 更改字段类型 | 类型不兼容时**是** | 旧值无法按新类型解码会导致加载失败 |

> **数据丢失风险提示**：库里存在、DAO 未声明的旧键在冷加载时会被忽略（记一次 WARN 并累加 `dataengine.dao.unknown_stored_key.total{dao}`）。单字段补丁（`$set`）不会清除旧键，但下一次整文档写回（含 Remote 替换 data 信封）会将其永久删除。因此删改持久键前，要么保留原 `store` 键，要么先离线迁移再提 `schema=`。

### 1.3 上线前准备清单

1. **提高 `schema=` 并重新生成**：调整 DAO 的 `schema=` 后运行 `roost generate`。生成器会对比工作树基线并打印 `WARN` 提示键变化（重复生成同一改动不再告警）。
2. **编写迁移步骤与校验**：为每个结构变化的 DAO 编写 `migration.Step` 与 `Check`（目前无脚手架命令，可参照 `demo/db/migrations` 编写）。`Step` 仅读取旧 schema 实际存在的字段；`Check` 调用生成 DAO 的 `RestorePersisted` 解码新结构并验证业务不变量。
3. **验证单元测试与副本集演练**：
   ```sh
   # 在生成工程内跑离线单测
   go test ./db/migrations/
   ```
   设置 `ROOST_MIGRATION_IT_MONGO_URI` 后可执行真实副本集集成测试 `TestPlayerMigrationRealMongo`（[scripts/test-demo-generated.sh](../../scripts/test-demo-generated.sh) 会自动设置并运行）。
4. **确认适用范围**：离线执行器仅支持在明确的 `From` → `To` 两个版本之间迁移普通持久化文档。若集合中混入其他中间版本、缺少 `_version`/`_schema` 的文档，或包含 `_ver` 字段的 Remote 版本信封，执行器会在写入前整次拒绝（`ErrUnexpectedDocument`）。

## 2. 执行步骤

### 2.1 离线迁移流程

```mermaid
flowchart LR
    P["1. 正常停写<br/>校验 WAL 排空与锁释放"] --> B["2. 整库备份<br/>mongodump / 存储快照"]
    B --> D["3. Dry-Run<br/>schemamigrate plan"]
    D --> A["4. 条件改写<br/>schemamigrate apply"]
    A --> V["5. 验收校验<br/>schemamigrate verify"]
    V --> S["6. 切新版本<br/>抽样验证读写"]
    A -. "新程序写入前异常" .-> R["回滚<br/>schemamigrate rollback"]
    V -. "校验未通过" .-> R
```

任一步骤的检查点未通过，禁止进入下一步。若一个聚合包含多个结构变化的持久 DAO，需为每个 DAO 分别运行迁移 Job，待全部 `verify` 返回 0 后再启动新程序。

### 2.2 分步操作与检查点

1. **停写并确认落库**
   - 向所有写入目标集合的进程发送 SIGTERM 执行正常停机：`Service.Shutdown` 停止接入 → 各 Mod 逆序停止 → DataEngine 先执行 `Projector.Flush`（[runtime.go](../../framework/dataengine/engine/runtime.go)）→ 最后释放 App 单实例锁（[singleton.go](../../framework/app/singleton.go)）。
   - **必须验证检查点**（仅看停机脚本返回不足以证明已停写）：
     - 确认旧进程 PID 已退出；
     - 每个 sid 运行 `go run ./cmd/sidmove wal-drained -dir <WAL目录>` 确认 `drained: true`（若进程仍持有 `writer.lock` 会直接报错拒绝）；
     - 运行 `go run ./cmd/sidmove singleton ...` 确认单实例锁已释放（工具用法见[静态 Player 迁移](player-migration.md#3-检查工具)）。
   - 若旧进程曾异常退出（如 `kill -9`），**必须先在原 WAL 目录重启恢复再正常停机**，不可直接迁移。

2. **执行整库备份**
   - 通过 `mongodump` 或存储快照完成整库备份，并验证备份可恢复到隔离实例。
   - 离线执行器在改写前还会将每份受影响文档的原样副本写入独立备份集合（默认 `<coll>_schema1_backup`）。

3. **Dry-Run 预演（`plan`）**
   ```sh
   go run ./cmd/schemamigrate -mongo "$URI" plan
   ```
   - 检查点：只读转换并执行 `Check`，不写库。确认报告中 `converted == pending` 且退出码为 0。任意一份文档失败即整次拒绝。

4. **执行条件改写（`apply`）**
   ```sh
   go run ./cmd/schemamigrate -mongo "$URI" apply
   ```
   - `apply` 会先完整重跑 `plan`，全部通过后逐份“写备份集合 → 按 `_id` + 原 `_version` + 原 `_schema` 条件改写”。
   - 改写后 `_schema` 升至目标版本，`_version` 加 1，`_last_tx` 记为 `schema-migration:<步骤名>`。
   - **为什么 `_version` 必须加 1**：投影器的条件写（`mutationFilter`）仅比较 `_id` 与 `_version` 而不校验 `_schema`。递增 `_version` 后，若存在漏停的旧进程尝试写回旧格式，条件必败并触发投影冲突 fail-stop，防止静默覆盖。
   - 检查点：退出码为 0，`pending == 0`。若中途报 `ErrNotStopped`，说明仍有写者未停；若因网络中断，修好后重跑 `apply` 会按幂等跳过已完成文档（计入 `resumed`）。

5. **切换前验收（`verify`）**
   ```sh
   go run ./cmd/schemamigrate -mongo "$URI" verify
   ```
   - 检查点：退出码为 0，`pending == 0`，且全部存活文档均能通过新 schema 的 `Check` 解码。

6. **启动新程序并抽样验证**
   - 使用新 WAL 目录或已确认排空的原 WAL 目录启动新版本服务。
   - 检查点：无 `ErrSchemaMismatch` 报错，首批业务写入的 `_version` 从迁移后的版本继续递增。

### 2.3 `schemamigrate` 参数与报告参考

```text
schemamigrate [-mongo uri] [-config file] [-sid n] [-db name] [-coll name] [-backup name] [-timeout duration] plan|apply|verify|rollback
```

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `-mongo` | `mongodb://127.0.0.1:27017/?replicaSet=rs0` | MongoDB 副本集连接串（对应 `config.game.yaml` 的 `mongo.uri`） |
| `-config` | `configs/service/config.game.yaml` | 服务配置文件，用于按 `dataengine.databases` 换算逻辑库名 |
| `-sid` | `0` | 目标服 sid（`0` 表示读取配置中的 sid）；Player 为 `dbscope=sid`，每次迁移一个服 |
| `-db` | 空 | 直接指定完整物理库名，跳过 `-config`/`-sid` 换算 |
| `-coll` | Player DAO 集合名 | 目标集合名 |
| `-backup` | `<coll>_schema1_backup` | 单文档原样备份集合名（`rollback` 从此恢复） |
| `-timeout` | `30m` | 整次命令的超时上限 |

> 迁移期间不要同时修改 `dataengine.databases` 库名映射；修改库名映射属于独立数据搬迁，见[静态 Player 迁移](player-migration.md#5-改-dao-库名映射)。

JSON 报告字段说明：

| 字段 | 含义 |
| --- | --- |
| `mode` / `collection` / `from` / `to` | 执行的子命令、`<物理库>.<集合>`、起止 schema 版本 |
| `pending` / `at_target` / `tombstones` | 仍为 `from` 的文档数、已达 `to` 的存活文档数、跳过的墓碑数 |
| `converted` / `written` / `resumed` | 本次转换校验数、实际写回数、中断重跑时幂等跳过数 |
| `rolled_back` / `refused` | 仅 `rollback`：成功原样恢复数 / 已被新程序改写而拒绝覆盖的文档数 |

> **Demo 示例说明**：`game-demo` 内置教学步骤 `player_weapon_to_equipment`（显式注册在 `PlayerSteps()` 中，未放 `init()`），将 Player 从 schema 1 转换至当前 `db.PlayerDaoSchemaVersion`（把扁平 `weapon_id` 迁入 `equipment.1.1`，无武器时仅 `$unset`）。历史中间版本数据或旧版待发订单不在该示例覆盖范围内。

## 3. 回滚预案

回滚路径取决于**新版本程序是否已经产生业务写入**：

### 场景 A：新程序尚未启动或尚未写入（可无损自动回滚）

1. 确认所有新旧进程均处于停机状态。
2. 执行回滚命令：
   ```sh
   go run ./cmd/schemamigrate -mongo "$URI" rollback
   ```
   执行器会从 `-backup` 集合读取原样备份，仅按条件恢复“仍停留在迁移版本（`_last_tx` 与 `_version` 未变）”的文档。
3. 检查点：`rolled_back` 等于此前迁移数量、`refused == 0` 且退出码为 0。
4. 重新启动旧版本程序并抽样校验。

### 场景 B：新程序已对外服务并产生写入（禁止直接覆盖）

1. 若运行 `rollback`，凡在迁移后被新程序改写过的文档都会被标记为 `refused` 且拒绝覆盖，命令以非零码退出。
2. 根据业务容忍度二选一：
   - **向前修复（推荐）**：发布修复版本，保留已有新写入数据。
   - **整库回档**：停写后用第 2 步做的 `mongodump` / 存储快照恢复整库，业务需显式接受丢失备份时间点之后的新增写入。

## 4. 常见问题与排查

| 现象 / 报错 | 原因 | 处理方式 |
| --- | --- | --- |
| `sidmove wal-drained` 报错 `a process still holds this WAL` | 旧进程尚未真正退出（例如包装脚本只杀了父 shell） | 查找实际持有 `writer.lock` 的进程 PID，发送 SIGTERM 正常退出后重试 |
| `apply` 中途返回 `ErrNotStopped` | 迁移期间仍有写进程在修改目标集合，导致条件写失败 | 立即核查所有可写该集合的服务实例（含漏停节点或后台任务），确认全部停写并排空 WAL 后重跑 `apply` |
| `plan` / `apply` 整次报错 `ErrUnexpectedDocument` | 集合中存在非 `From`/`To` 的中间 schema、缺失 `_version`/`_schema` 的文档，或带 `_ver` 的 Remote 托管文档 | 根据报错定位具体文档 `_id`；Remote 托管实体不得使用本离线执行器直接改写 |
| 报错未指定 sid 且未传 `-db` | Player DAO 为 `dbscope=sid`，而 `-config` 与 `-sid` 均未提供有效 sid | 显式传入 `-sid <服号>` 或使用 `-db <完整物理库名>` |
| 线上出现 `dataengine.dao.unknown_stored_key.total` 增长 | 改名或删字段时未保留原 `store` 键，也未离线清理旧键 | 若需保住旧数据，立即回滚或补回原 `store` 键标签；若旧键确认废弃，安排离线迁移 `$unset` 清理 |
