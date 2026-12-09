# 实体身份复验步骤

运行环境为 Linux amd64、非 root 用户、Go 1.27.2、Python 3、`GOWORK=off`。日志中的 dec8d 指 `6c7b0a90bec9960fe14fad26238b174fd789344e`，dec9 指 `6720db46db738f789fa1255fde86a1e189d70152`。每个案例使用独立工程副本。在各检出运行 `go build -o <独立路径>/roost ./codegen/cmd/roost`，在工程副本内执行 `go mod edit -replace github.com/tjbdwanghaibo/roost-core=<同一提交的绝对路径>`。

## 历史工程与旧三项

沿用[上轮生成工程步骤和 DAO 布局](../main-review-20261208-03/README.md)。模块为 `example.com/review`，Player 持有 PlayerDao，PlayerDao 有 BagDao 伴生关系。用上轮 CLI 建好初始工程，Player 的标记为 `//roost:entity entityKind=EntityKindPlayer category=entity.EntityCategoryOther`，Linux、Windows 各有一份同名常量，写成 `anchor + bias`，两套加数分别为 0+2、1+1。保留旧生成文件和只有 kinds 的清单，确认 BagDao=1。将[旧 ID 查询](../main-review-20261208-03/history_lookup_test.go.txt)和[当前 ID 查询](../main-review-20261208-03/player_id_test.go.txt)放入工程 internal/registry 下分别命名为 review_lookup_test.go 和 review_id_test.go。

1. **history**。用被测 CLI 正常 generate、id check，运行 `go test -count=1 -v -run '^TestReviewSavedKind$' ./internal/registry`，记录清单 SHA-256。把两个目标 Player 的常量都改为 1，再 generate，对比清单哈希。
2. **unsigned**。从新副本移除两份按平台的常量文件，改用一份公共常量 `const EntityKindPlayer entity.EntityKind = 2 + (^entity.EntityKind(0) >> 8)`。generate、id check，运行 `roost id entity --unique 9001 --entity Player` 与 `go test -count=1 -v -run '^TestReviewEntityID$' ./internal/registry`。首次分配对照在临时副本中清除 Bag 的整个生成包和历史清单后重跑，仍保留 DAO 关系声明。
3. **variant**。使用上轮有 BagDao=3 的[按平台取值工程](../main-review-20261208-03/entity-id.log)。设 Linux 主体为 2、Windows 为 1、标记 id=1。运行 generate 和上面的按名换算命令。

[中间版日志](6c7b0a90.log) · [最新 main 日志](6720db46.log) · [首次分配](fresh.log)

## 新发现

以下操作从上述 Player=2、Bag=1、generate 成功的副本起步。每一组重置到相同起点。探针用的 unique 一律是 9001。

1. **过时的标记**。在 Player 的实体标记补上 `id=1`，保留实际常量 2。执行 `roost id reassign BagDao --kind 3` 并记录清单。移除刚加的标记，依次执行 `roost generate`、`roost id next entity`、`roost add entity Pet`、`roost generate`、`roost id check`。运行 TestReviewSavedKind 看固定 ID 9217029 的构造函数。control 组跳过标记的添加与移除，其他步骤一致。旧探针在“无构造函数”时用 missing builder 退出，因此 control 组的这一次非零退出就是旧号正确退役的观测结果。
2. **未导出的常量**。使用最新 main 的 control 组终态，此时 Pet 已登记为 4。建立 internal/number/number.go，内容为 `package number` 和 `const Value = 4`。在 Pet 的 entity.go 导入 `example.com/review/internal/number`，将其 Kind 常量改成 `const petKind entity.EntityKind = number.Value`，标记写 `id=4 entityKind=petKind`，分类不变。把[注册探针](pet_lookup_test.go.txt)复制到工程的 internal/registry/review_pet_test.go。分别在 Value 为 4 和 5 时运行 generate、id check、按名换算、`go test -count=1 -v -run '^TestReviewPet$' ./internal/registry`。对照组将定义和标记中的 petKind 都替换为 EntityKindPet。[运行记录](private.log)
3. **写入失败重试**。以普通用户执行 `chmod 0444 game/entities/bag/entity_declared.go`，保证 db/companion_manifest.json 可写。执行 `roost id reassign BagDao --kind 3`。比较清单与生成文件中的常量。恢复文件到 0644，重跑同一换号命令及 `roost generate`。不改权限的 control 组供对照。[中间版](6c7b0a90.log) · [最新 main](6720db46.log)

[仓内测试结果](tests.log)记录两个版本的测试名称与包结果。在对应检出可按测试名使用 `go test -count=1 -v -run '^测试名$' ./codegen/internal/roost` 单跑。NATS 的三个首次连接测试位于 ./infra/network/nats/driver。
