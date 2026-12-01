# 2026-12-01 第二轮复跑说明

Linux amd64，Go 1.27.2，.NET SDK 10.0.402。需要 Python 3、protoc 以及生成项目的 Go 依赖。设置绝对路径 `SRC` 为 main `cdc3420aa59274deddc82a952c4266e661b2b795` 的干净检出，`OLD` 为 v1.60.0 `c82d66554540beedcb20b8b6b7ab965fc6b00412` 的检出，`E` 为本证据目录。每次复跑用新的临时目录。两个项目探针都将生成工程的核心依赖替换到同一份 main 源码。

```bash
export GOWORK=off
OUT=$(mktemp -d)
cd "$SRC"
go build -o "$OUT/roost" ./codegen/cmd/roost
python3 "$E/kind.py" "$SRC" "$OUT/roost" "$OUT/kinds"
python3 "$E/check.py" "$SRC" "$OUT/roost" "$OUT/config"
python3 "$E/upgrade.py" "$OLD" "$SRC" "$OUT/upgrade"
```

- `kind.py` 调用 CLI 生成三个工程，对每个工程运行 `roost generate`、`roost id check` 及生成 registry 的启动注册。当前一个工程 panic，脚本汇总完两组对照后退出 1。[原始日志](kind.log)
- `check.py` 保留已生成的 Go 接线，只将开发配置恢复到声明视图以前的内容，再依次跑新鲜度检查、配置检查和普通生成。最后移走测试工程的一个生成 Go 文件作为阳性对照。当前漏报配置差异，脚本退出 1。[原始日志](check.log)
- `upgrade.py` 在两个版本分别构建 DAO CLI，对相同定义生成 proto 文件，使用 main 的 CLI 比较，再用两个方向的 protoc 编解码核对示例值。脚本完成时退出 0，门禁自身的退出状态逐项输出。[原始日志](upgrade.log)

仓库现有定向测试在 main 源码根目录运行，`protoc` 在 PATH 内。

```bash
go test -count=1 -v -run '^Test(GenerateDAODeclaredCompanions|DeclaredViewsGenerateTheirRuntimeWithoutManifestEdits|DAOSyncReleaseMapOfSliceWrappers|DeclaredCompanionKindsRemainReserved|DeclaredCompanionManifestCannotSilentlyRenumberKind)$' ./codegen/internal/roost
```

本轮还沿用前一轮同一 SHA 的二进制重跑 Agenda 和查看器探针，用相同测试 overlay 再跑一次超限通知用例。[定向套件](suite.log) · [前轮三个问题](previous.log) · [前轮探针来源](../main-review-20261201/README.md)
