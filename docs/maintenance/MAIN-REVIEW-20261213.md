# roost-core 增量复审 · 2026-12-13

**上次三项 P2 在 v1.64.0 和最新 main 的原场景中均已解决。本轮另确认两项 P2 和两项 P3。** 最需要优先处理的是换号目标有歧义。按名查询和换号可以指向两个不同的实体，随后生成、检查和启动都成功，原有 ID 却失去了构造函数。

从已审的 `6720db46db738f789fa1255fde86a1e189d70152` 到 v1.64.0（`d8d54b3db1ef171b7cd26d6288424b6ac5e881df`）有 53 笔提交。到本轮远端 main（`2d708c6664a1684c75255dea7d80a7c83235b20d`）另有 7 笔，共涉及 711 个文件。按变更清单定位，重点复核实体身份、生成工程升级和发布后的增量。[发布前差异](https://github.com/tjbdwanghaibo/roost-core/compare/6720db46d...d8d54b3db) · [发布后差异](https://github.com/tjbdwanghaibo/roost-core/compare/d8d54b3db...2d708c666) · [复跑方法](evidence/main-review-20261213/README.md)

## 上轮三项复验

两版分别从各自检出构建 CLI，生成工程的 Go 依赖指向对应检出。旧工程迁移成功后，Bag/9001 仍为 9217029，Player/9001 仍为 9217033。以下两版结果一致。[v1.64.0 日志](evidence/main-review-20261213/v164.log) · [main 日志](evidence/main-review-20261213/main.log)

| 旧项 | 结果和验收依据 |
| --- | --- |
| RV-20261209-01 · 过时标记妨碍退役 | 通过。Player 登记为 2，暂时出现错误标记 1 时给 Bag 换到 3，旧号 1 仍记入 retired，owner 为 BagDao。恢复标记后 Pet 得到 4，真实注册表里 1 没有构造函数。 |
| RV-20261209-02 · 未导出常量绕过校验 | 旧入口已移除。保留 id=4 和引用外包值 5 的 petKind，写 entityKind=petKind 时生成明确失败。迁到只写 id=4 后，常量由生成器产出，注册表按 4 查到 Pet，5 为空。 |
| RV-20261209-03 · 只读导致换号写一半 | 通过。只读时命令提前失败，清单与定义均保留 1。恢复写权限后原命令成功，生成和检查通过，Bag 按 3 注册。 |

## RV-20261213-01 · P2 · 同名手写实体和伴生 DAO 让换号改错对象

**v1.64.0 和 main 均复现。** 已有伴生 DAO 名为 BagDao，生成的实体名为 Bag。正常执行 `roost add entity BagDao`，新手写实体获得 3。两者可以共同通过生成、id check、Go 编译和注册。此时清单中的 `kinds.BagDao` 和 `entities.BagDao` 是两个不同的持有者。

| 对 9001 的查询 | 换号前 | 执行 roost id reassign BagDao --kind 5 并生成后 |
| --- | --- | --- |
| roost id entity --entity BagDao | Kind 3，9217037 | Kind 3，9217037 |
| roost id entity --entity Bag | Kind 1，9217029 | Kind 5，9217045 |
| 实际注册表查询 Kind 1 | Bag | 无构造函数 |

换号时同时命中两张表，程序优先进入伴生分支，导致手写实体无法用这个名字换号。把手写实体改为无歧义的 Backpack 做对照，3 正常变成 5，Bag 仍是 1。验收应确保歧义输入在写入前被拒绝，或能显式指定持有者，并核对另一方的旧 ID。[分支选择](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/codegen/internal/roost/dao_entities.go#L553-L576) · [按名查询与对照](evidence/main-review-20261213/controls.log) · [注册表 names 组](evidence/main-review-20261213/main.log)

## RV-20261213-02 · P2 · 旧工程的伴生生成文件会阻断首次升级

**v1.64.0 和 main 均复现。** 在旧工程中，已将手写 Player 迁为 id=2 并移除手写常量，保留旧版工具产出的 Bag 定义和清单。首次 generate 与 id check 都在读取 DAO 运行依赖时退出，指出 `game/entities/bag/entity_declared.go` 仍有已移除的 entityKind 参数。该文件带有自动生成和禁止手改的文件头，错误却要求移除手写常量。v1.63.0 的生成模板也会产出这一旧格式。

发布说明已写明标记语法不兼容，并说明首次生成会重写伴生定义。实际在重写之前就会解析并拒绝该文件。在副本里仅移走这份旧生成定义、保留清单和业务源码，两版都能重新生成，原 Bag 编号和完整 ID 保持一致。验收应从包含原始伴生生成物的旧工程运行升级，并确认旧编号和注册映射稳定。[旧模板](https://github.com/tjbdwanghaibo/roost-core/blob/v1.63.0/codegen/internal/roost/dao_entities.go#L289-L291) · [升级说明](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/CHANGELOG.md#L33-L38) · [前置解析](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/codegen/internal/roost/declared_runtime.go#L42-L45) · [baseline 组](evidence/main-review-20261213/main.log)

## RV-20261213-03 · P3 · 文件名可使 release 误判仍在使用的 Kind 已空闲

**v1.64.0 和 main 均复现。** 在 Pet 已登记为 4 的工程中，仅把手写文件从 entity.go 改名为 entity_declared.go。main 对照确认两种文件名在释放前都能生成、通过检查并按名得到 9217041。原文件名下 `roost id release 4` 正确拒绝；改名后却称 Pet 已删除，直接移除登记。接着 generate 因 Pet 缺少登记而失败，id check 仍返回成功。保留的旧接线仍能注册 Pet，id next 也仍避开 4，本例未观察到重号。

手写实体扫描和清单核对都仅用文件基名排除伴生定义。验收应按实际生成来源判断，或明确拒绝手写文件使用该名称，并在释放前检查当前声明。[排除条件](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/codegen/internal/roost/id_ledger.go#L57-L68) · [清单核对](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/codegen/internal/roost/entity_kinds.go#L48-L51) · [同一实体两种文件名](evidence/main-review-20261213/controls.log)

## RV-20261213-04 · P3 · 网页战报回放会合并两个大整数单位 ID

**发布后新增，main 复现。** 在 Linux amd64 上，battlereport.New 接受 ID 为 9007199254740992 和 9007199254740993 的两个单位。Go 产出的检查点中两者分别有 9、7 点生命，事件只把第二个单位改到 3。用仓内播放器读取相同 JSON 后，安装检查点即只剩一个单位，结束时第一个 ID 显示 3 点生命，结果仍为 done。换成 10 和 11，回放后两个单位分别为 9 和 3。

Go 侧用 int 区分单位，JavaScript 解析 JSON 时已将两个值舍入为同一个 Number，随后 Map 覆盖前项。影响范围为超出 JavaScript 安全整数范围的战报输入。验收应让交付双方无损保留标识符，或在接收不支持的值时明确失败。[Go 校验](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/gameplay/battlereport/report.go#L45-L70) · [播放器](https://github.com/tjbdwanghaibo/roost-core/blob/2d708c6664a1684c75255dea7d80a7c83235b20d/examples/genrecheck/reportplayer/player.mjs#L15-L23) · [两组回放](evidence/main-review-20261213/board.log)

## 其他增量及边界

- main 的 30 个 Go 包常规测试及 roost 包 54 个顶层定向测试通过。覆盖 Relay FC1 队列与重同步、托管大厅、NATS 驱动、会话路由、物理房间与 FPS 接线、导航、战报及示例等。另测正常伴生改名，BagDao 改为 SatchelDao 后，9217029 仍对应改名后的实体。
- main 的 TypeScript SDK 测试 181 项通过，含本地 Lobby / Relay 交互。播放器 Node 测试 3 项通过。大整数对照使用真实 Go 输出和仓内 JS 播放状态机，未运行浏览器界面。[测试记录](evidence/main-review-20261213/tests.log)
- 代码图谱工具不可用，本轮通过 Git 差异和源码定位。覆盖范围限于上述路径，未逐行审完全部文件。未运行私有 NATS 溢出恢复、Mongo / etcd 冷恢复、原生 Jolt / PhysX、Unity、跨机压测或全套玩法验收。实体观测止于实际 Go 注册表，未迁移生产存档。
