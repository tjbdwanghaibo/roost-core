# DAO 同步使用 Protobuf

客户端收到的 DAO 状态是代码生成器产出的强类型 Protobuf 消息；服务端的持久化、WAL、回滚与冷加载（hydration）仍使用 BSON。业务代码只需调用生成的 setter，setter 只做脏路径登记而不立即发包，待 Nest 事务成功提交后再汇总编码并在 Entity 锁外发送。

## 1. 最短接入

运行 `roost generate` 会自动生成三份产物：`db/dao_sync.proto`、`db/gen_dao_sync.go` 与 `db/dao_sync_apply.cs`。Go 端不需要 `protoc`，C# 与 C++ 共用同一份 `.proto`。

C# 客户端生成并注册解码回调：

```bash
protoc -I db --csharp_out=Client/Generated db/dao_sync.proto
cp db/dao_sync_apply.cs Client/Generated/
```

```csharp
client.Entities.RegisterDao("player", SyncPlayerDao.Parser,
    (patch, previous) => patch.Apply(previous));
```

服务端默认生成的 `self_sync` packer 已自动接入下文的增量变化树。

## 2. 服务端修改与客户端应用

### 服务端修改规范

所有状态变更都必须通过生成的 setter，绕过访问器直接修改内部容器不会被追踪：

```go
// 顶层 map
dao.SetItems(itemID, count)
dao.DelItems(itemID)

// list：按现有索引更新（越界返回 false）、追加、整体替换
dao.SetFriendsAt(3, friendID)
dao.AddFriends(friendID)

// 嵌套结构体与嵌套容器（嵌套 map 的按 key 操作带 Key 后缀以区别于整体赋值）
equip, _ := dao.GetEquips(equipID)
gem, _ := equip.GetGems(gemID)
gem.SetLevel(10)
equip.SetGemsKey(gemID, gem)
equip.DelGemsKey(gemID)
equip.SetRunesAt(0, gem)
```

三条使用约束：

- **单归属**：一个嵌套对象同一时刻只能挂在一个位置，勿把已挂载对象再放入别的 key 或 index，应新建对象或先移除转移所有权；对象被移除/替换后不再向旧父节点报告变化。
- **列表重排走整体替换**：中间插入、中间删除、排序或重排统一调用 `SetAll`（嵌套列表用 `SetX`）；框架不生成相对位移 splice 补丁，保证重试幂等且不发生索引错位。
- **嵌套对象隔离**：通过生成的 `DirtyHook` 把相对路径回传给所属 DAO。

### 三端客户端应用入口

| 客户端 | 应用方式 |
| --- | --- |
| Go | `ApplySyncPlayerDao(patch, previous)` 返回新累积视图（全量时 `previous` 传 `nil`）；也可对镜像 DAO 调 `ApplySync(raw)`。返回视图可能与旧视图共享未变字段，**只读勿改** |
| C# | `client.Entities.RegisterDao(...)` 中调用生成的 `patch.Apply(previous)` |
| C++ | `roost::apply_dao_patch` 或 `entity_views.register_dao`（C ABI 共用实现） |

三端均在暂存状态上完整应用成功后再原子发布新视图，拒绝越界、列表缺洞或缺少嵌套基线的非法补丁。`.Values()` 返回 `(map[string]any, error)`，仅接受已应用快照或字段替换（原始集合补丁须先 Apply 再调用；增量不含 `entity_id` 时结果不含 `_id`），并完整保留 64 位整数、`nil` 与零值。

## 3. 补丁结构与变化树预算

每个同步字段外层都有包装消息：包装缺失代表“未修改”，包装存在但值为零/空/false 代表“显式置零”。因此**不要用 Protobuf 原生 `MergeFrom` 代替生成的 `Apply`**。

| 字段类型 | 补丁编码与语义 |
| --- | --- |
| 标量、`[]byte` | `value` 整体替换 |
| 嵌套结构体 | `value` 整体替换，或 `patch` 递归携带子字段变化 |
| `map`（`delta=false`） | `value` 整体替换（含清空） |
| `map`（`delta=true`） | `removed` 删 key、`value` 增/覆元素、`patches` 递归更新已有嵌套元素 |
| `list`（`delta=false`） | `value` 整体替换（含清空） |
| `list`（`delta=true`） | `updates[index]` 替换或追加、`patches[index]` 递归更新、`length` 表示最终长度 |

例如只修改 `Equips[2].Gems[3].Level` 时，线上只编码 `Equips.patches[2].Gems.patches[3].Level.value`。nil 指针与非 nil 之间的切换发送完整元素替换。外层顺序与断档恢复由 Entity Sync 保障，补丁不得跳过外层校验直接应用。

### 从 setter 到冻结发包

默认的 `self_sync` packer 依赖一棵轻量**变化树**（只存路径与版本，不存旧值历史）：

1. setter 记录字段号及 map key / list index；同路径多次写合并，父节点整体替换覆盖子路径，先删后插落盘最终值。
2. 捕获时按 profile 白名单过滤顶层 mask，仅编码命中路径；初次入场、重连、恢复与 Full dirty 仍发授权视图全量。
3. `PreparedSubjectSync` 记录捕获版本，仅在交付结算成功后确认；失败或 Abort 不确认，后续写入留待下一批。
4. 变化树随 Tracker 快照参与事务回滚（复制成本随未结算变化量增长），而已确认水位不回退，避免旧变化复活。

**整体替换回退条件**：调用 `SetAll`/整体 setter/清空、单集合变化节点数 ≥ 当前元素数，或单个 DAO 的变化树达到节点上限 **`maxSyncChangeNodes = 4096`**（超限后整个 DAO 收敛为整体替换，该上限作用于单个 DAO 而非整进程内存预算）。框架不为了比较体积去预编码整份集合，以节省 CPU，因此不保证所有稀疏补丁一定小于完整字段。

## 4. 自定义 Packer

生成的 DAO 提供三种编码方法：

| 方法 | 是否携带 `entity_id` | 内容 | 推荐用途 |
| --- | --- | --- | --- |
| `MarshalSync(mask)` | 带 | 字段替换 | `PackSubjectSnapshot`（全量） |
| `MarshalSyncDelta(mask)` | 不带 | 字段替换 | `PackSubjectDelta`（增量） |
| `MarshalSyncChanges(mask)` | 不带 | 变化树递归补丁 | `PackSubjectDelta`（增量，推荐） |

增量省去 `entity_id` 是因为 Entity Sync 信封 v3 的增量直接继承同对象全量的 `SubjectID`（见 [Entity Sync 生产契约](entity-sync.md#6-线格式帧协议-v2--信封-v3)），节省 2–10 字节；Go/C# 的 `ApplySync*` 在增量上把缺省 0 视为沿用基线，若传入不同 ID 仍会拒绝。

在自定义 packer 中接入变化树只需两步：

1. 在 `PackSubjectDelta` 调用 `MarshalSyncChanges(mask)`（必须在 Entity 锁保护下调用，该方法只读不消费变化），在 `PackSubjectSnapshot` 调用 `MarshalSync(mask)`；
2. 实现 **`entity.SubjectSyncChangePacker`**，将 `SubjectSyncChangeVersion` 和 `AcknowledgeSubjectSyncChanges` 委托给对应 DAO（单个 packer 管理多个 DAO 时需分别维护各 DAO 的捕获版本）。

## 5. 协议格式与发布前兼容检查

DAO 同步消息携带 `sync_format=3`（固定字段号 `2047`），Entity Sync 外层编码号仍为 `2`。Go、C#、C++ 均拒绝旧同步格式；跨格式升级需服务端、`.proto`、生成代码与客户端 SDK 同步重新生成，断开旧连接让客户端重连获取全量（BSON 与 WAL 格式不变，无需清库）。

**值为切片的 map**（如 `map[string][]int32`）：因 Protobuf map 值不能直接为 `repeated`，生成器按元素 PB 类型生成唯一包装消息（如 `SyncListInt32`、`SyncListString`、`SyncListBytes`、`SyncListSyncPair`），命名与字段生成顺序无关；若业务嵌套类型名碰巧与包装名冲突，生成期直接报错提示改名。

### 运行 `roost framework verify-dao-sync`

Protobuf 字段号按 DAO 字段定义顺序分配，生成器不锁号也不协商旧 schema。每次发布客户端前，应在 `roost generate` 之后、导出发布包之前，将本次产物与上一正式发布归档的 `dao_sync.proto` 对比（不可用 `roost framework verify` 或 `roost generate --check` 替代）：

```bash
roost framework verify-dao-sync \
  --previous previous-release/dao_sync.proto \
  --current shared/protocol/proto/dao_sync.proto
```

- 参数均为单个 `.proto` 文件路径（无客户端导出目录时 `--current` 传 `db/dao_sync.proto`；首次发布请先归档基线，勿与自身比较）。在源码仓库内也可用 `go run ./codegen/cmd/roost framework verify-dao-sync`。
- 命令依赖 `ROOST_PROTOC` 或 PATH 中的 `protoc` 做离线只读描述符解析：通过返回 `0` 并报告末尾新增字段与新消息数；不兼容、参数错误或缺少 `protoc` 返回非零。

| 版本间变更 | 校验结果 | 说明 |
| --- | --- | --- |
| 仅调整 `.proto` 内声明顺序，字段号/名/类型不变 | 通过 | 按消息名与字段号匹配，不看行号 |
| 在消息末尾追加字段或新增独立消息 | 通过 | 旧读者忽略未知号（`sync_format=2047` 不算业务上界，旧空号不可回填） |
| 值为切片的 map 后追加字段或前置新增类型 | 通过 | `SyncList*` 按元素类型命名不漂移；但改切片元素类型（如 `[]int32 → []int64`）会拒绝 |
| 互换两字段顺序、删字段、换号、改类型或形状、保号改名 | **拒绝** | 防止旧客户端解码成功却读错值；覆盖顶层、嵌套全量、嵌套 patch 与集合包装 |
| 删字段并写 `reserved`，或复用旧 `reserved` | **拒绝** | 现有历史 `reserved` 须原样保留，不要手改导出绕过检查 |

> **检查边界**：`verify-dao-sync` 只校验导出的 `roost.dao.sync` 字段契约，不校验同名同号同类型字段的业务语义变化、BSON `store` 键、Apply 实现代码、运行时 `sync_format` 值，也看不到基线之前未留 `reserved` 的历史变更。确需做不兼容变更时，应按强制客户端升级处理。

## 6. 回归测试与基准

```bash
# 发布兼容检查回归（需安装 protoc，无 protoc 会跳过）
go test -p=2 ./codegen/internal/roost -run '^TestDAOSyncRelease' -count=1 -v

# 生成工程真实 TCP → Nest → DAO → Sync 回归
go test ./codegen/internal/roost -run TestSelfSyncGeneratedProjectOverRealTCP -count=1
```

其他验证脚本：`codegen/scripts/dao-golden-runtime.sh`（设置 `ROOST_CORE_REPLACE` 指向本地仓，验证生成金样编译与编解码）、`scripts/test-client-dotnet.sh`（C# 客户端）、`scripts/test-client-cpp.sh`（C++ 客户端，需开启 Protobuf）。金样文件位于 `client/spec/dao-sync.json` 与 `client/spec/dao-collections.json`，微基准数据见[DAO 集合同步微基准](../performance/dao-collection-sync.md)。本机测试通过不代表目标移动端或 Unity IL2CPP 实机验收，上线前需在目标运行环境实测。
