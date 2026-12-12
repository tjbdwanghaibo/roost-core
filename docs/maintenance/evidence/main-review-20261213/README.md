# 复验环境与步骤

Linux amd64，Go 1.27.2，Node 24.22.1，GOWORK=off，普通用户。运行日志记录 UTC 时间，报告日期按北京时间。分别在 v1.64.0 的 d8d54b3db 和 main 的 2d708c666 检出运行 `go build -o <独立目录>/roost ./codegen/cmd/roost`。各自的 CLI 和 go.mod replace 使用同一份检出。

## 实体身份

[review.py](review.py) 以[上轮的 unsigned 工程](../main-review-20261209/README.md)为输入。复建输入时，在 6720db46d 上按上轮步骤生成 example.com/review，Player 的 entity.go 标记含 entityKind=EntityKindPlayer，常量单独放 kind.go，表达式为 `2 + (^entity.EntityKind(0) >> 8)`。检查生成结果为 Player 2、BagDao 1，保留原始伴生生成文件与清单。每次指定全新输出目录。

```sh
python3 review.py <旧工程目录> <新输出目录> <被测CLI> <对应core检出>
```

脚本在副本内把 core 版本要求改为 v1.64.0 并指向本地源码。各命令都记录退出码，包含预期拒绝和问题复现。脚本自身完成仅表示采集结束，需按组查看。[标签输出](v164.log) · [main 输出](main.log)

- baseline 依次运行未经迁移的工程、已迁手写 Player 的工程、再移走旧自动生成的 Bag 定义的工程。第三步仍沿用原清单，后续场景从此状态复制。
- stale 模拟错误标记，换号后恢复手写标记再新增 Pet。readonly 将伴生定义设为 0444，首次尝试后恢复 0644 重试。private 尝试引用外部值 5 的私有常量，再恢复只写 id=4 的新格式。
- names 增加同名 BagDao 并换到 5。filename 只改 Pet 文件名，然后尝试释放 4。rename 将 db/def 中的 BagDao 改名为 SatchelDao，执行 id rename 并检查旧编号。每组用独立 Go 进程完成注册并打印 Kind 1～5 的真实构造函数。
- [main 补充对照](controls.log) 从 baseline 分别 add entity Backpack 和 BagDao，生成并检查。换号前后分别运行 `roost id entity --unique 9001 --entity <实体名>`，查询 Bag 和新增实体。另从 stale 终态分别保留 Pet 的文件名或改为 entity_declared.go，先 generate、id check、按名查询，再 release 4、generate、id check。

## 战报精度

把 [board.go.txt](board.go.txt) 复制为临时目录中的 board.go。在 main 仓库根运行以下命令，脚本按当前目录导入播放器。观察两个不同 ID 经 JSON 解析后的单位数量和最后生命值。[输出](board.log)

```sh
go run /临时目录/board.go | node /证据目录/board.mjs
```

## 仓内回归

[测试摘要](tests.log) 列出通过的包、定向用例名和 JS 统计。packages、extra 两段用根模块的 `go test -count=1`，examples 在 examples 子模块执行 `go test -count=1 ./genrecheck/...`。最初从根模块找不到 examples 包，切换到其独立模块后通过。初次生成器测试和部分探针遇到磁盘空间不足，清理过期 Go 编译缓存后完整重跑。摘要取最终复跑结果。

```sh
go test -count=1 -v -run 'Test.*(Kind|EntityID|RoostID|Reassign|Release|Rename|RemoteBit|CategoryBits|Handwritten|Companion)' ./codegen/internal/roost
node --test examples/genrecheck/reportplayer/player.test.mjs
```

TypeScript SDK 在 client/ts 执行 `npm ci --offline --ignore-scripts --no-audit --no-fund` 和 `npm test`。Go 包结果包括依赖外部环境才启用的可选集成用例，实际验证边界见[报告](../../MAIN-REVIEW-20261213.md)。
