# roost-core main · 实体身份复审 · 2026-12-09

**上轮三项 P2 的原场景均已修复。最新 main 另有三项 P2，其中两项会影响已经生成的 EntityID。** 在实际生成的 Go 工程里，一项使旧 ID 选到其他实体的构造函数，另一项使旧 ID 找不到原实体的构造函数。本轮观测到注册表的结果，未读写生产存档。[探针和运行记录](evidence/main-review-20261209/README.md)

从上次已审的 `8226107f52591d00c6f34fbee85232c259353ef2` 到本轮远端 `6720db46db738f789fa1255fde86a1e189d70152` 共四笔提交。分别构建并验证了指定中间提交 `6c7b0a90bec9960fe14fad26238b174fd789344e` 和最新 main。[区间差异](https://github.com/tjbdwanghaibo/roost-core/compare/8226107f52591d00c6f34fbee85232c259353ef2...6720db46db738f789fa1255fde86a1e189d70152)

## 原问题复验

| 编号 | 6c7b0a90 | 最新 main |
| --- | --- | --- |
| RV-20261208-06 · 主体占用已分配的伴生 Kind | 基线 Bag/9001 的 ID 为 9217029，指向 Bag。把 Player 从 2 改为 1 后，生成器拒绝覆盖 Bag 的编号，清单哈希未变。 | 基线注册结果相同。生成器更早发现 Player 偏离登记的 Kind 2，拒绝生成，清单哈希未变。 |
| RV-20261208-07 · 将导入的 uint8 按 int64 求值 | 保留旧清单及首次分配两种场景都得到 Bag=1。生成、检查、Go 注册通过，实际 Player=2。 | 两种场景结果相同。Player/9001 的实际 ID 与按名换算结果均为 9217033。 |
| RV-20261208-08 · 按实体名生成错误 ID | Linux=2、Windows=1、标记写 id=1 时，按名命令明确拒绝换算；没有 id= 但能确定 Kind 的常量可按名换算。 | 平台取值不同时，生成和按名命令都拒绝；有确定值的常量仍与运行时一致。 |

[中间提交实测](evidence/main-review-20261209/6c7b0a90.log) · [最新 main 实测](evidence/main-review-20261209/6720db46.log) · [首次分配实测](evidence/main-review-20261209/fresh.log)

## RV-20261209-01 · P2 · 过时的 id 标记可使旧伴生号重新发给其他类型

`106404330` 引入了换号时判断旧号是否仍有其他持有者的逻辑。实测起点是 Player 的实际 Kind 为 2、Bag 为 1。只在 Player 的标记加上过时的 `id=1`，保持实际常量和清单中的 Player=2，执行 `roost id reassign BagDao --kind 3`。命令成功，却将该标记视为仍有实体使用 1，跳过旧号退役。去掉过时标记后，正常执行 `roost add entity Pet`、生成、编号检查和 Go 注册，全都成功。

| 同一换号操作的结果 | 无过时标记 | 有过时标记，换号后移除 |
| --- | --- | --- |
| 旧号 1 进入 retired | 是 | 否 |
| 下一个空号 / 新增 Pet 获得的 Kind | 4 | 1 |
| 用换号前 Bag/9001 的完整 ID 9217029 查询 | 无构造函数 | **Pet 构造函数** |

`ScanIDs` 已将过时标记标为未核实。换号只比较数值与文件路径，未区分实际注册的编号和仅写在标记上的编号。`6c7b0a90` 在同一输入下保留退役记录。验收应让此输入拒绝换号，或在成功后保留旧号，防止后续分配。[判断持有者](https://github.com/tjbdwanghaibo/roost-core/blob/6720db46db738f789fa1255fde86a1e189d70152/codegen/internal/roost/dao_entities.go#L570-L579) · [标记证据分类](https://github.com/tjbdwanghaibo/roost-core/blob/6720db46db738f789fa1255fde86a1e189d70152/codegen/internal/roost/id.go#L150-L184) · [control 与 stale 两组记录](evidence/main-review-20261209/6720db46.log)

## RV-20261209-02 · P2 · 未导出的 Kind 常量可绕过登记值校验

手写 Pet 的标记写明 `id=4 entityKind=petKind`。包内常量 `petKind` 引用业务包的常量，初值为 4。正常生成和注册后，Pet/9001 的 ID 为 9217041。随后只将业务包常量改为 5，再次运行 generate、id check、Go 编译和 RegisterAll，全部成功。清单仍然登记 4，但运行时按 4 已查不到构造函数，按 5 查到 Pet，同一 unique 得到 9217045。此例没有换号操作。

生成器读不出包外常量时允许用标记上的 id 登记。总注册包只为导出的标识符生成比对，因此恰好漏掉这个实体。正常对照仅将常量改为导出的 `EntityKindPet`，同样的 4→5 会令注册包编译失败。两组按名字的 CLI 都提示无法确定 Kind，问题出在可启动的生成工程。验收应在工程成功注册前发现实际 Kind 与登记值不一致。[登记回退](https://github.com/tjbdwanghaibo/roost-core/blob/6720db46db738f789fa1255fde86a1e189d70152/codegen/internal/roost/entity_kinds.go#L49-L56) · [注册包筛选](https://github.com/tjbdwanghaibo/roost-core/blob/6720db46db738f789fa1255fde86a1e189d70152/codegen/internal/registry/kinds.go#L54-L64) · [导出与未导出常量对照](evidence/main-review-20261209/private.log)

## RV-20261209-03 · P2 · 换号报错后已提交一半，原命令重试无法恢复

在两个被测提交上，将生成的 Bag 定义设为只读，清单保持可写，以普通用户将 Bag 从 1 换到 3。命令报权限错误并返回 1，但清单已改为 3 且已退役 1，源码仍声明 1。恢复文件写权限后，重试相同命令提示 3 已占用，普通 generate 也因清单与定义不一致而退出。相同文件可写时命令、生成和注册均可正常进行。

实现先写清单，再写已有生成定义。第二次写入失败时未撤销第一次写入。验收应验证失败后两份文件仍一致，或恢复写权限后能够通过同一命令安全完成换号。[两次写入](https://github.com/tjbdwanghaibo/roost-core/blob/6720db46db738f789fa1255fde86a1e189d70152/codegen/internal/roost/dao_entities.go#L644-L650) · [readonly 与 control 记录](evidence/main-review-20261209/6720db46.log)

## 其余增量与验证范围

- `b864c7fb6` 调整 NATS 首次连接。驱动包通过，另单跑瞬态故障后成功、永久错误立即返回和重试窗口耗尽三组测试。时间与拨号由测试控制。未连接独立 NATS 集群。
- `106404330` 对手写及伴生实体登记 Kind、分类位和 Remote 位。除前述发现，定向用例覆盖旧清单补登记、分类和 Remote 位变化、删除后留号、注册时比对和显式换号。
- `6720db46d` 调整 game 模板。创建工程的定向用例验证 Player 与 World 的源码标记及其登记分类位，分别为 0 和 2。配套玩法脚本和夹具纳入差异审查，未运行全套玩法、跨平台运行时或生产存储迁移。源码定位使用 Git 差异和精确文件搜索。

两个版本的 CLI、Go 注册测试所用 core 均取自各自检出。完整的常规生成器套件、全仓测试与压测未在本轮运行。[测试结果](evidence/main-review-20261209/tests.log)
