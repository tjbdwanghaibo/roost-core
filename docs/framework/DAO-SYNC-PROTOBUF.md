# DAO 同步使用 Protobuf

客户端收到的 DAO 状态是生成的强类型 Protobuf 消息。持久化、WAL、回滚和 hydration 仍然用 BSON。

业务照常调用生成的 setter。setter 只记录哪里变了，不会每次都发包。Nest 成功提交后才汇总变化并同步，网络发送在 Entity 锁外进行。

写业务代码改 DAO、在客户端应用同步、发布前检查协议兼容时读这篇。

## 最短接入

`roost generate` 会生成三个文件：`db/dao_sync.proto`、`db/gen_dao_sync.go`、`db/dao_sync_apply.cs`。Go 不需要 protoc，C# 和 C++ 用同一份 proto。

C# 客户端生成代码并注册：

```bash
protoc -I db --csharp_out=Client/Generated db/dao_sync.proto
cp db/dao_sync_apply.cs Client/Generated/
```

```csharp
client.Entities.RegisterDao("player", SyncPlayerDao.Parser,
    (patch, previous) => patch.Apply(previous));
```

服务端默认生成的 `self_sync` packer 已经接入下面说的变化记录。

## 在服务端修改 DAO

所有修改都通过生成的 setter。不要绕开访问器直接改容器内部的数据，否则变化不会被记录。

```go
// DAO 顶层 map：现有 API。
dao.SetItems(itemID, count)
dao.DelItems(itemID)

// list 按现有索引更新，越界返回 false；Add 追加，SetAll 表示整体替换。
dao.SetFriendsAt(3, friendID)
dao.AddFriends(friendID)

// 嵌套结构体继续直接调用子 setter。
equip, _ := dao.GetEquips(equipID)
gem, _ := equip.GetGems(gemID)
gem.SetLevel(10)

// 嵌套 map 的 SetX 原本表示整体赋值，所以按 key 操作使用明确的 Key 后缀。
equip.SetGemsKey(gemID, gem)
equip.DelGemsKey(gemID)
equip.SetRunesAt(0, gem)
```

几条写法规则：

- 一个嵌套对象只能挂在一个位置。已经挂上的对象不要再放到别的 key 或 index 下，要么用新对象，要么明确转移所有权。
- 对象被移除或替换后，就不再向原来的父节点报告变化。
- 在中间插入、在中间删除、排序或整体重排，用 `SetAll` 整体替换。嵌套列表用 `SetX`。框架不生成相对位置的 splice 补丁，所以补丁重试也不会让索引二次移动。

## 在客户端应用同步

三端的入口：

| 客户端 | 怎么应用 |
| --- | --- |
| Go | `ApplySyncPlayerDao(patch, previous)` 返回新的累积视图。收到全量时 `previous` 传 nil。也可以对镜像 DAO 调用 `ApplySync(raw)` |
| C# | `client.Entities.RegisterDao(...)`，回调里调用生成的 `patch.Apply(previous)` |
| C++ | `roost::apply_dao_patch` 或 `entity_views.register_dao`。C ABI 共用同一实现 |

三端都先把补丁应用到暂存状态，全部成功后才发布新视图。

Go 返回的视图可能和上一份共享没变的字段，只能读，不要改。

`.Values()` 返回 `(map[string]any,error)`。它只接受字段替换或已经应用好的快照。原始的递归补丁或集合补丁要先 Apply 再读。64 位整数、nil 元素和零值都由 PB 原样保留。

增量里没有实体 ID 时，`Values()` 的结果里也没有 `_id`。

## 补丁的 PB 表示

每个字段外面有一层包装。包装缺失表示不修改。包装存在但值为零、空或 false，表示明确赋成这个值。

所以不要用 PB 的 `MergeFrom` 代替生成的 Apply。

| 字段 | 编码和应用 |
| --- | --- |
| 标量、`[]byte` | `value` 整体替换 |
| 嵌套结构体 | `value` 整体替换，或 `patch` 携带有变化的子字段 |
| map，`delta=false` | `value` 整体替换，包括清空 |
| map，`delta=true` | `removed` 删除 key，`value` 新增/覆盖元素，`patches` 递归修改既有嵌套元素 |
| list，`delta=false` | `value` 整体替换，包括清空 |
| list，`delta=true` | `updates[index]` 替换/追加元素，`patches[index]` 递归修改嵌套元素，`length` 表示最终长度 |

例如修改 `Equips[2].Gems[3].Level`，编码成 `Equips.patches[2].Gems.patches[3].Level.value`，不带装备和宝石的其他字段。补丁仍是从 DAO 生成的强类型消息，不用 JSON 路径，也不用通用值字典。

nil 指针用原来的 optional 包装表示。从 nil 变成对象、从对象变成 nil，都发送完整的元素替换。

列表追加时，所有新增的索引都要补齐。客户端会拒绝越界、中间缺洞、缺少嵌套基线这类非法操作，并且整份视图原子地发布或不发布。

版本顺序和断档恢复由外层的 EntitySync 负责。补丁不能跳过外层的顺序检查直接应用。

### 什么时候发整体替换

下面几种情况发送完整替换，而不是逐项补丁：

- 显式调用 `SetAll`、整体 setter，或者清空。
- 变化节点数达到当前集合的元素数。
- 变化记录超出预算（见下一节）。

稀疏变化不会为了比较 PB 大小而去扫描、编码整个集合。这是为了省 CPU。代价是不能保证每份补丁都比完整字段小，也没有固定的网络压缩比。

## 从 setter 到发包

默认的 `self_sync` packer 用一棵**变化树**记录改动，不比较两份完整快照。过程如下：

1. 生成的 setter 记录字段号，需要时再记录 map key 或 list index。嵌套对象通过 `DirtyHook` 把相对路径逐层传给所属的 DAO。
2. 同一路径写多次会合并，冻结时读最终值。整体替换会覆盖此前记录的子变化。删除一个 key 后又插入同一个 key，发送最终存在的值。
3. packer 先按 profile 白名单过滤顶层 mask，再读出对应的变化路径并编码。只处理变化的元素和子字段。初次入场、重连、恢复和 Full dirty 仍然发送授权视图的全量。
4. `PreparedSubjectSync` 保存捕获时的版本。内容成功结算才确认这个版本，失败或 Abort 都不确认。捕获之后的写入留给后续批次，已经冻结的字节不会被新写入改掉。
5. 变化树跟着 Tracker 快照参与事务回滚。已确认的水位不回退，所以回滚不会把已经结算过的旧变化再带回来。

变化树只存路径和版本，不存业务值的历史。编码时持元数据锁只读遍历，编码出来的字节才是冻结的内容。

每个 DAO 的变化树最多 4096 个节点（按节点数算，不按字节）。超过后收敛成一个整体替换标记，之后的写入照常安全记录。

## 自定义 packer

生成的 DAO 提供三种编码方法：

| 方法 | 带 `entity_id` | 内容 | 用在 |
| --- | --- | --- | --- |
| `MarshalSync(mask)` | 带 | 字段替换 | 全量，即 `PackSubjectSnapshot` |
| `MarshalSyncDelta(mask)` | 不带 | 字段替换 | 增量，即 `PackSubjectDelta` |
| `MarshalSyncChanges(mask)` | 不带 | 变化树 | 增量，即 `PackSubjectDelta` |

增量不带实体 ID，是因为 EntitySync 信封 v3 的增量本来就从同一对象的全量继承 subject ID，补丁里再带一遍是重复的 2～10 字节。线格式见 [EntitySync](ENTITY_SYNC.md) 讲线格式（帧协议 2 / 信封 v3）的那一节。

生成的 `ApplySync*`（Go 和 C#）在增量上把缺省的 0 当作沿用基线的 ID。增量里带了和基线不同的 ID，照样拒绝。自定义 packer 的增量如果还在用 `MarshalSync`，也能被正常应用，只是多带一个 ID。

想在自定义 packer 里用变化树：

1. 在 `PackSubjectDelta` 里调用 `MarshalSyncChanges(mask)`，在 Snapshot 里调用完整编码。
2. 实现 `entity.SubjectSyncChangePacker`，把 `SubjectSyncChangeVersion` 和 `AcknowledgeSubjectSyncChanges` 委托给同一个 DAO。

`MarshalSyncChanges(mask)` 只读当前的变化记录，不消费它，必须在 Entity 锁保护下调用。

一个 packer 管多个 DAO 时，要自己分别管理每个 DAO 的捕获版本，不能共用一个没做映射的序号。

没接入变化树的 packer 继续发送字段替换。

## 协议格式和升级

DAO 同步消息的 `sync_format=3`，占字段号 2047。EntitySync 外层的编码号仍是 2，外层的帧和内容版本机制不变。

Go、C#、C++ 都拒绝旧格式。升级时服务端、proto、生成的 Apply 和客户端 SDK 要一起重新生成，停掉旧连接，让客户端重连拿全量。BSON 和 WAL 格式不变，不需要清库。

字段号按 DAO 定义里的顺序分配。生成器不会给旧字段锁号，也不会自动协商旧 schema。所以调整字段顺序会改变字段号，发布前要用下一节的命令检查。

### 值为切片的 map

Protobuf map 的值不能是 repeated。值为切片的 map（如 `map[string][]int32`）用一个列表包装消息承载：

```proto
message SyncListInt32 { repeated int32 values = 1; }
```

包装名只由元素的 PB 类型决定：

- 基础类型首字母大写，如 `SyncListInt32`、`SyncListString`、`SyncListBytes`。
- 嵌套类型保留它的同步消息名，如 `SyncListSyncPair`。

同一元素类型在一个 `dao_sync.proto` 里只有一条包装，和字段、嵌套类型、DAO 的生成顺序无关。

生成的消息名是用业务类型名拼出来的。如果业务类型名让它和框架消息重名（例如嵌套类型叫 `ListInt32`），生成会直接报错，改业务类型名即可。

## 发布前检查 schema 兼容

每次发布客户端前，拿上一个正式发布归档里的 `dao_sync.proto` 和这次的比一下。在 `roost generate` 之后、发布客户端导出之前运行：

```bash
roost framework verify-dao-sync \
  --previous previous-release/dao_sync.proto \
  --current shared/protocol/proto/dao_sync.proto
```

| 参数 | 含义 |
| --- | --- |
| `--previous` | 上一正式发布归档里的 `dao_sync.proto` |
| `--current` | `client_export` 实际导出目录里的 `proto/dao_sync.proto`。没有客户端导出时，传这次生成的 `db/dao_sync.proto` |

两个参数都是文件，不是目录。在仓库源码里也可以用 `go run ./codegen/cmd/roost framework verify-dao-sync` 加同样的参数。

命令通过 `ROOST_PROTOC` 或 PATH 上的 `protoc` 分别解析两份独立的 proto3 文件，只用临时描述符，不改输入，不访问网络。通过时返回 0，并报告原有消息尾部新增了几个字段、有几个全新消息。不兼容、输入有误或缺少 protoc 时返回非零。

这个检查要由持有历史产物的发布流程显式调用。`roost framework verify` 的版本锁和 `roost generate -check` 的生成物新鲜度检查都替代不了它。

第一次发布时把当前文件保存成基线，不要拿当前文件和自己比。

检查规则：

| 两次发布之间的变化 | 检查结果及理由 |
| --- | --- |
| `.proto` 只重排声明，老字段的号、名字、类型等不变 | 通过；按消息名与字段号比较，不按行号。 |
| 在 Go DAO 定义中互换两个 `int32` 的位置 | 拒绝；老号易主，旧客户端可能解码成功但读错值。检查包括 DAO 顶层、嵌套全量、嵌套 patch 和集合包装消息。 |
| 在末尾追加字段，或加入不替换旧消息的新消息 | 通过；旧读者可忽略未知号。顶层固定的 `sync_format=2047` 不算业务字段上界，已有空号也不视为可填。 |
| 值为切片的 map 之后追加字段，或在其前面新增嵌套类型/字段 | 通过；列表包装按元素类型命名，不随生成顺序改名。改 map 的元素类型（如 `[]int32` → `[]int64`）仍拒绝：值类型从 `SyncListInt32` 变为 `SyncListInt64`。 |
| 保号改名、删除、换号、改标量/引用类型、列表/映射形状发生变化 | 拒绝。普通 Protobuf 里同号同型改名在线上字节层面合法，但两份导出无法证明它不是删旧建新，所以没有改名白名单。只在 Go 侧改名、导出的所有消息和字段身份完全不变时，不会触发。 |
| 删除字段并写 `reserved`，或释放旧的 `reserved` 数字/名字再用 | 拒绝。`reserved` 不能证明删除对现存客户端安全，也不能豁免易主。历史输入里已有的 `reserved` 必须完整保留号码和名字。DAO 生成器没有用于改名、退役或显式锁号的 tag，不要手改导出来绕过检查。 |

确实要做不兼容的改动时，按不兼容升级处理：客户端配套重新生成，切断旧连接，重建全量。不要把它当成这个检查通过。

## 运行测试

发布检查的回归测试需要先装 `protoc`：

```bash
go test -p=2 ./codegen/internal/roost -run '^TestDAOSyncRelease' -count=1 -v
```

它用两版 DAO 定义实际生成导出，用新 schema 编码、旧 schema 解码，再断言旧字段读到的值。没有 `protoc` 时这些用例会跳过，跳过不能算发布检查通过。

其他相关测试：

| 命令 | 内容 |
| --- | --- |
| `codegen/scripts/dao-golden-runtime.sh` | 把 DAO 生成器的金样和 roost-core、Mongo 驱动一起编译，走真实编解码。设置 `ROOST_CORE_REPLACE` 指向本地检出 |
| `scripts/test-client-dotnet.sh` | C# 客户端 |
| `scripts/test-client-cpp.sh` | C++ 客户端，需启用 Protobuf |
| `go test ./codegen/internal/roost -run TestSelfSyncGeneratedProjectOverRealTCP -count=1` | 生成工程走真实 TCP → Nest → DAO → Sync，覆盖 handler 失败和重连，存储用替身 |

Go 生成的金样在 `client/spec/dao-sync.json` 和 `client/spec/dao-collections.json`，C# 和 C++ 测试会实际解码并应用它们。性能数据见[DAO 集合同步微基准](../performance/DAO-COLLECTION-SYNC.md)。

## 限制

- 每个 DAO 的变化树最多 4096 个节点，超出后收敛为整个 DAO 的整体替换。未同步的 DAO 也受这个上限约束，但它不是整台服务器的内存预算。
- 事务快照会复制变化树，成本随未结算的变化量增长。
- 补丁不保证比完整字段小，也没有固定的网络压缩比。
- 在列表中间插入、删除或排序时，只能整体替换，不会生成 splice 补丁。
- 一个嵌套对象只能挂在一个位置。不要把已挂上的对象再放到别的 key 或 index 下，要用新对象或明确转移所有权。
- Go 端 Apply 返回的视图可能共享未变字段，改它会影响别的视图，只能当只读用。
- `.Values()` 不能直接读原始集合补丁，要先 Apply。
- Go、C#、C++ 拒绝旧的 DAO 同步格式。升级格式时服务端和客户端要一起重新生成，旧连接要断开重连。
- 字段号按定义顺序分配，生成器不锁号、不协商旧 schema。调整字段顺序后，发布前先跑 `roost framework verify-dao-sync`。
- `verify-dao-sync` 只检查导出的 `roost.dao.sync` 字段契约。同名、同号、同类型字段的业务含义是否变了，需要人工审查。
- BSON 的 `store` 键和 PB 字段号是两回事，这个检查不看 `store` 键。
- `verify-dao-sync` 不比较 Apply 代码、业务语义和 `sync_format` 的运行时值，也看不到比所给基线更早、又没有用 `reserved` 留下的历史。
- 本机跑通这些测试，不等于在 Linux、Unity Editor、IL2CPP 或移动设备上实跑过。上线前要在目标平台上自己验证。
