# roost-core v1.63.0 与 main 复审 · 2026-12-08

**上轮三项中，实体 Kind 冲突已提前到编译期发现，编号分配仍有遗漏；两个传输测试的时序问题均在当前 main 复现。** 新确认两项功能问题，分别影响 Unity 查看器的席位 ID 和离线资产 CLI 的 Blender 路径。另记录一项复用 Unity 验收工程时的限制。

## 审核边界

| 对象 | 提交或文件树 |
| --- | --- |
| 上次已审 main | `6083e44632808fe9d9d3a32fd75ee1ee06fd108e` |
| 重写历史中内容相同的基线 | `076363ac620d018fa679a1d783c50c648d0761ee` |
| 两个基线共同的根文件树 | `b3761f2c3a840461bdae1447662fe306a23de4f2` |
| v1.63.0 | `ac2cba14d454ee1843d402b1adba02a386f70ff2` |
| 远端 main | `b41254aaacd872614beea975157435ea1738a561` |

抓取时 main 已被强制更新。两个基线的完整文件树相同，以新历史中的基线对比得到 133 个提交（含合并），净差异涉及 2,797 个文件，包含文档和归档调整。v1.63.0 是本次 main 的直接父提交，两者只相差 `client/ts/README.md` 一行说明。所有执行记录来自 main；标签的源码、模板、测试和依赖文件已逐树比对，以下结论对两者均适用。[提交清单](evidence/main-review-20261208/commits.log) · [标签到 main 的差异](https://github.com/tjbdwanghaibo/roost-core/compare/ac2cba14d454ee1843d402b1adba02a386f70ff2...b41254aaacd872614beea975157435ea1738a561)

## 上轮三项

| 问题 | 结论 | 本轮实测 |
| --- | --- | --- |
| RV-20261203-01 · P2 · 主体与伴生 Kind 重号 | 部分修复 | 常量按依赖顺序声明时能注册。前向引用、按平台声明两组的 generate 与 id check 均通过，但注册包编译时出现 duplicate case。相较上轮，错误已在编译期暴露。 |
| RV-20261203-02 · P3 · C++ 关闭用例过早断言丢包 | 仍可复现 | Release CTest 11 组通过 10 组，native_transport 在原断言失败。仅增加限时等待的对照共 40 轮，两种关闭方式均通过。7 轮正常关闭通知在首次读取时为 0，再等 1–3 ms 后 64 字节全部到齐。 |
| RV-20261203-03 · P3 · Go 握手返回早于服务端入队 | 仍可复现 | race 下先跑 12 轮均通过，再跑 145 轮，9 轮在同一断言看到 127/128；另外 10 轮在前一步 UDP 拨号关闭或超时，单独统计。 |

**Kind 的跨平台差别。** 在前向引用工程上按新手册给主实体显式标记 `id=1`，重新生成后 Linux 注册成功。按平台声明的工程中，Linux 主体为 1，Windows 主体为 2；同样操作将伴生重新分配到 2，Linux 通过，使用同一份清单交叉编译 Windows 注册包仍报 `duplicate case ... constant 2`。若项目同时支持这两个目标，单次 Linux 编译仍不足以验收分配结果。[生成结果与交叉编译](evidence/main-review-20261208/kind.log) · [常量读取](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/codegen/internal/roost/id.go#L199) · [新编译期检查](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/codegen/internal/registry/gen.go#L159)

**两项传输测试。** C++ 原断言只推进 20 轮。Go 监听器先写握手回复，再把连接送入 accepts，测试从客户端收到拨号结果后立即取队列长度。失败点在已有会话读写断言之前。上述两组结果可以解释验收误报；本轮没有从中确认运行时丢包或 UDP 会话停滞。[C++ 原版](evidence/main-review-20261208/cpp-suite.log) · [等待对照](evidence/main-review-20261208/close-control.log) · [Go 原版](evidence/main-review-20261208/queue145.log) · [服务端入队](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/infra/network/dualconn/listener.go#L248) · [Go 断言](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/infra/network/dualconn/conn_test.go#L390)

## 新发现

### RV-20261208-01 · P2 · Unity 查看器无法表示宿主接受的 64 位席位 ID

新引入的五席副本场景用正的 Go `int64` 表示玩家 ID，加入回执与帧成员也按该类型写出。Unity 查看器把 `Ticket.id` 和 `Member.id` 声明为 C# `int`，校验集合和画面索引同样依赖 32 位整数。使用大于 2,147,483,647 的合法角色 ID 时，查看器无法保持角色身份。内置龙场景只用了 1 至 5，原五席用例覆盖不到这个边界。

将仓内场景的首席和 protectedPlayer 同时改为 2,147,483,647 和 2,147,483,648，正式 LoadScene、join、frame 两组均成功。取原 C# 类声明在 .NET 10 中读取实际下发的字段，前者两处均能还原，后者两处均超出 Int32。此探针验证了类型和数据契约；Unity JsonUtility 遇到越界时的具体表现、本地物理场景完整运行未在这里实测。验收可让两端在上述两个 ID 均保持一致，或在宿主场景加载时明确拒绝不受支持的范围。[Go 场景校验](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/scripts/jolt/dungeon-host/encounter/scene.go#L101) · [宿主回执](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/scripts/jolt/dungeon-host/arena.go#L37) · [Unity 类型](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/client/dungeon-viewer/DungeonWire.cs#L15) · [边界实测](evidence/main-review-20261208/seat-width.log)

### RV-20261208-02 · P3 · 资产 CLI 指定相对 Blender 路径时无法启动

把实际可执行文件放在调用目录可访问的 `./blender/bin`，通过 `--blender ./blender/bin list …/Dragon.glb` 调用。工具先在调用目录用 shutil.which 查到相对路径，随后把子进程的工作目录切换到临时目录，启动同一路径报 ENOENT。改传同一文件的绝对路径即可启动 Blender 并进入版本检查。本机为 4.3.2，未对要求 5.2.x 的资产导入结果作成功判定。list 和 extract 共用这段启动逻辑，`BLENDER_BIN` 同样可进入该路径。可在切换工作目录前固定可执行文件的绝对路径。[CLI 源码](https://github.com/tjbdwanghaibo/roost-core/blob/b41254aaacd872614beea975157435ea1738a561/tools/battleasset/cli.py#L40) · [同一可执行文件的两种调用](evidence/main-review-20261208/tools.log)

## 验证范围与限制

- 核对区间提交和净差异，并重点阅读伴生注册、Dual 交接与关闭测试、DL1 本地准入与队列、配置段迁移、副本时钟与席位，以及离线资产与 Unity 查看器的交界。未对全部 2,797 个文件逐行审核。
- Go 的配置 schema、生成器注册与部分发布门禁、Saga、WorldTBS、CellWorld、心跳、EntitySync、锁步、Gate、lobby、relay、etcd 接线、副本及战斗资产等定向包通过。TS SDK 160 项通过，无跳过，包含同一检出构建的本地 Go relay/lobby 对端。发布脚本和 Python 资产契约单测通过。[套件结果](evidence/main-review-20261208/suite.log)
- Unity 查看器的 stage 对照还发现，复用已经装过默认龙资产的工程时，`DUNGEON_NO_ASSET=1` 仍留下 Dragon.fbx、BattleClip.json 与 SourceHashes.json；同样的设置在全新目录里没有龙资产。做无资产对照应使用全新目录。该记录只涉及准备工程的阶段。[stage 日志](evidence/main-review-20261208/tools.log)
- 本次未跑完整 CI、全玩法生成验收、Unity Editor/Player、真实原生 Jolt、Blender 5.2 提取、Redis Cluster、真实多机断连恢复或容量压测。Windows 只交叉编译了注册包。现有压测资产保留。当前环境未提供代码图谱查询，源码位置按固定检出核对。[复跑步骤与环境](evidence/main-review-20261208/README.md)
