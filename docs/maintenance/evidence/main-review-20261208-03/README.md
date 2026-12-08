# Kind 与完整 EntityID 验证步骤

目标提交为 `8226107f52591d00c6f34fbee85232c259353ef2`，对照为 `0d37d67c14f4962662a2396197523f73623564b8`。Linux amd64，Go 1.27.2，GOWORK=off。在两个检出分别运行 `go build -o <独立路径>/roost ./codegen/cmd/roost`。每个案例使用不同的临时工程，运行 generate 前将工程的 go.mod replace 指向被测 CLI 对应的 core 检出。

**旧场景。** 沿用[上一轮的工程和业务输入](../main-review-20261208-02/README.md)，从 BagDao=1 的历史清单与匹配的生成定义起步。运行 generate、id check、Linux 注册测试，比较清单 SHA-256。两个目标的加数不同、结果同为 2 的工程另执行第二次 generate 和 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c ./internal/registry`。[记录](old-scenarios.log)

**新工程。** 执行 `roost project new review -module example.com/review -out <新目录> -services game -mods nest,remote_entity -features entity,dao,nest`，设置 core replace，执行 `roost add entity Player`。使用[原探针的 DAO 布局](../main-review-20261203/README.md)：Player 持有 PlayerDao，PlayerDao 通过 `entity:"companion"` 声明 BagDao。主体标记为 `//roost:entity entityKind=EntityKindPlayer category=entity.EntityCategoryOther`。除特别说明外，令主体常量为 2，先用 generate 得到 BagDao=1，再做以下修改。

1. 将[注册表探针](history_lookup_test.go.txt)放进工程的 `internal/registry/review_lookup_test.go`，运行 `go test -v -count=1 -run '^TestReviewSavedKind$' ./internal/registry`。只改主体常量，由 2 改为 1，本例在 Linux 和 Windows 文件同步改动。保留原清单，执行 generate、id check，重复相同测试。观察固定 ID 对应的 builder。[输出](history.log)
2. 设置 `const EntityKindPlayer entity.EntityKind = 2 + (^entity.EntityKind(0) >> 8)`，在新旧 CLI 分别运行 generate、id check 与注册测试。新版正常对照使用 `entity.EntityKind(2 + (^uint8(0) >> 8))`。另用新 CLI 建立全新工程，在首次生成伴生前使用第一种表达式。[升级及等价写法](unsigned.log) · [首次分配](fresh.log)
3. Linux 主体为 2，Windows 为 1，标记另写 `id=1`，伴生为 3。运行 `roost id entity --unique 9001 --entity Player` 和 `roost id entity --unique 9001 --kind 2 --category 5`。将[运行时探针](player_id_test.go.txt)放进工程的 `internal/registry/review_id_test.go`，运行 `go test -v -count=1 -run '^TestReviewEntityID$' ./internal/registry`。对照省略标记 id= 的案例见 old-scenarios.log。[输出](entity-id.log)

生成器定向命令为 `go test -count=1 -v -run 'Test(StoredCompanionKind|PrincipalKindOperands|DeclaredCompanion|IntegerConsts|RoostID|DuplicateEntityKinds)' ./codegen/internal/roost`。另测 framework/entity、codegen/internal/registry、service/account、service/lobby、service/relayload、service/relay，并对上轮 dualconn 队列用例运行 `-race -count=145`。[套件结果](tests.log)
