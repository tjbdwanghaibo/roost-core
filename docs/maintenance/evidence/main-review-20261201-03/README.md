# 复跑说明

固定源树为 `cdc3420aa59274deddc82a952c4266e661b2b795`。本次使用 Linux amd64、Go 1.27.2、仓库要求的 protoc 和 Python 3。确认当前目录是被测仓库，输出目录须在源树之外且有编译空间。CLI、业务模块、模板和 core 均来自该源树。

## 复验遗漏的 task+bag 联动

先生成同版 MMORPG 消费工程。下例中的 `EVIDENCE` 指向报告检出里的本证据目录。工程验收和探针都使用替身提交器。

```bash
export GOWORK=off
CORE="$(pwd)"
WORK="$(mktemp -d)"
export ROOST_GENRE_OUTPUT="$WORK/mmorpg"
bash scripts/test-mmorpg-generated.sh
python3 -B "$EVIDENCE/check_missing_glue.py" "$CORE" "$ROOST_GENRE_OUTPUT"
```

探针保留原工程，在临时副本内移除登记和三个文件，调用真实的玩法验收脚本、CLI 及生成工程的领奖入口。测试 overlay 只带入两个同版测试辅助文件和本目录的领奖断言。查看输出中两条 `business scenario exit` 和两条 `verify exit`。记录的 main 上，完整工程均为 0，缺失工程的 verify 是 0，业务用例是 1。重跑后应根据输出判定当前版本的行为。[本轮输出](bridge.log)

本机未建 Git 仓库的临时工程在 Go 构建时遇到外层工作区空 `.git` 的版本戳错误。两条玩法脚本在新输出目录设置 `GOFLAGS='-p=4 -buildvcs=false'` 后重跑，上述探针沿用该设置。该参数仅关闭二进制的 VCS 信息写入。模块全量验收自己初始化生成工程的 Git 仓库。

## 其余检查入口

```bash
ROOST_MODULES_OUTPUT="$WORK/modules" bash scripts/test-modules-generated.sh
ROOST_GENRE_OUTPUT="$WORK/card-rpg" bash scripts/test-card-rpg-generated.sh
go test -count=1 ./framework/nest ./framework/entity ./framework/sync/entitysync/... ./framework/remoteentity ./framework/dataengine/... ./infra/base/spatial
go test -count=1 ./codegen/internal/entityowner ./codegen/internal/registry ./gameplay/regionsummary ./gameplay/ai/... ./gameplay/cellworld
go test -count=1 -run '^TestSyncCommitsGeneratedOrphanDeletion$' ./codegen/internal/roost
go test -count=1 -run '^(TestCIWorkflowPackagePathsExist|TestPretagScopeSelfTest|TestReleaseScriptSelfTest|TestDocumentedCommitsAreReachableFromHEAD)$' .
python3 -B scripts/check-doc-anchors.py
python3 -B scripts/pretag_scope_test.py
go mod verify
bash scripts/perf/nest-game.sh --check-fixture
```

首次全模块脚本在正序工程通过 104 组验收后，整包测试因工作区空间不足中止。12 月 2 日恢复同一检出和工程，将 Go 编译缓存放在临时内存盘，续跑该工程的整包测试及干净工作树检查，然后对新建的反序工程执行原脚本的 `verify_full_project`。续跑时设置 `GORACE=atexit_sleep_ms=0` 以缩短 race 进程退出等待。各模块的测试选择、场景数及断言均沿用原脚本。

M-16 小样本与固定输入复算按主仓 [Prepare 重试档案](https://github.com/tjbdwanghaibo/roost-core/tree/cdc3420aa59274deddc82a952c4266e661b2b795/docs/performance/benchmarks/m-series-rest-20261122/review/m16-warmup/tail100/prepare-retry) 的命令运行。发布预检的 `origin` 指向本机临时裸仓，只执行 `--dry-run`。本次没有执行真正发布。[分类运行记录](checks.log) · [逐提交对照](commits.md)
