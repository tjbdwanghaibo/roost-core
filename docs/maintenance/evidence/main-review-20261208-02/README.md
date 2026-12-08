# 第二轮复验步骤 · 2026-12-08

基线为 `b41254aaa`，目标为 `0d37d67c1`。使用 Go 1.27.2、Linux amd64、.NET SDK 10.0.402。在两个检出分别运行 `go build -o <独立路径>/roost ./codegen/cmd/roost`。生成工程的 go.mod 要求 core v1.63.0，replace 指向对应检出，GOWORK=off。两版 CLI 的输出和生成物保存在临时工程，报告分支只保留证据。

## 生成工程

沿用[生成基础工程和注册断言](../main-review-20261203/README.md)与[上一轮步骤](../main-review-20261208/README.md)。主体仍使用 `//roost:entity entityKind=EntityKindPlayer category=entity.EntityCategoryOther`，备选 ID 标记的测试会另行说明。伴生声明为 BagDao。注册测试在生成工程执行 `go test -count=1 -run '^TestReviewStartup$' ./internal/registry`，其中调用 registry.RegisterAll。Windows 检查为 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go test -c ./internal/registry`。

1. 按原顺序、前向引用、按平台直接声明 1/2 三种方式生成，再运行 `roost id check` 和注册测试。平台分支先在 Linux 运行，再交叉编译 Windows。追加 `id=1` 后重复平台用例。[记录](kinds.log)
2. 部分求值。在同一工程的 `kind_linux.go` 声明 `const EntityKindPlayer entity.EntityKind = 1 << 1`。在 `kind_windows.go` 先声明 `const EntityKindPlayer entity.EntityKind = windowsPlayerKind`，下一条声明 `const windowsPlayerKind = 1`。运行旧 CLI 生成、检查并注册，确认 BagDao 为 1。只切换到新 core 再注册一次，然后运行新 CLI 的 generate、id check 和相同注册测试，比较 manifest。另测两个平台都写字面量，但显式标记与旧伴生号同为 1，见 kinds.log 的 explicit-upgrade。[升级前后输出](partial.log)
3. 跨目标表达式。先用主体 2 生成伴生 1，保留清单。将两个平台的主体声明改为 `const EntityKindPlayer entity.EntityKind = anchor + bias`，并在各自文件后面声明两个常量。Linux 的 anchor、bias 为 0、2，Windows 为 1、1。分别注册 Linux、交叉编译 Windows。对同一工程运行旧版和新版 generate、id check，对比新版运行前后的清单哈希。[两版生成日志](correlated.log) · [编译及检查结果](kinds.log)

## 传输与工具

- 原版运行 `go test -race -count=145 -run '^TestFullAcceptQueueDoesNotStallUDPSessions$' ./infra/network/dualconn`。对照用 Go 的 `-overlay` 提供只改变测试预填阶段的副本。可在临时检出应用[同一差异](queue-control.patch)并重跑原命令。[原版](queue145.log) · [对照](queue-control145.log)
- C++ 在 client/cpp 下构建 Release、ROOST_BUILD_TESTS=ON、BUILD_SHARED_LIBS=ON，运行完整 CTest；随后另起 40 个进程只调用当前源码中的 test_peer_close_delivers_received_data。测试函数保持原样，只替换 main 的用例选择。[CTest](ctest.log) · [单测重复](close40.log)
- 席位 ID 复用[原 Go 探针和 C# 读取程序](../main-review-20261208/README.md)，两条 DTO 类声明取自当前 main 的 DungeonWire.cs。[边界](seat.log) · [宿主与旧工程资源清理](unit-host.log)
- 资产 CLI 运行 `python3 -m unittest discover -v -s tools/battleasset/tests -k ContractTests`。另用相对路径指向真实 Blender，执行仓内 Dragon.glb 的 list 命令。[两个参数入口](unit-asset.log) · [实际进程及版本检查](relative.log)
- [生成器已有测试](unit-codegen.log)记录本次实际运行的用例名。[六个提交](commits.log)
