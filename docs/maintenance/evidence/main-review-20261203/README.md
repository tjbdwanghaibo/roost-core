# 复验说明

Linux amd64、Go 1.27.2、.NET 10.0.402。被测源码是 main 的 `6083e44632808fe9d9d3a32fd75ee1ee06fd108e`。`SRC` 表示该源码目录，`E` 表示本证据目录，`OUT` 是新建的临时目录。CLI 从这个 SHA 编译，生成工程通过 go.mod replace 使用同一份 core。

## 原六项

复用 [Agenda 和查看器探针](../main-review-20261201/README.md)、[Kind 和配置探针](../main-review-20261201-02/README.md)、[task+bag 的缺失与完整工程探针](../main-review-20261201-03/README.md)。超限通知用例已经移动，原 40 ms 调度暂停按函数名定位，插在 `TestOverLimitRenotifiesWhileStillWaiting` 首次和第二次 `mustFlush(t, manager)` 之间，用 Go overlay 连跑 30 次。其余时钟推进和断言沿用 main。运行 MMORPG 时设置 `GOWORK=off` 和 `GOFLAGS='-p=3 -buildvcs=false'`。缺联动工程在调用 add 前验收失败，add 后才执行领奖断言。[六项输出](previous.log)

## 新发现的 Kind 冲突

按第二轮的 `kind.py` 在临时目录生成三套工程。每种新输入分别复制其 `before` 工程，从 `game/entities/player/entity.go` 移走原有的 `const EntityKindPlayer entity.EntityKind = 1`。保留原始的实体标记和注册代码，分别做以下替换。

| 输入 | 替换内容 |
| --- | --- |
| 同包前向引用 | 原位置先写 `const EntityKindPlayer entity.EntityKind = basePlayerKind`，下一行写 `const basePlayerKind = 1` |
| 同包正常对照 | 两行互换顺序 |
| 按平台声明 | 同包新建 `kind_linux.go` 和 `kind_windows.go`，各自导入原 entity 包，分别声明 `const EntityKindPlayer entity.EntityKind = 1` 和 `= 2` |

先在 Linux 执行 `go test -count=1 -run TestReviewStartup ./internal/registry`。然后把 `constant/db/def/player.go` 复制到当前工程的同一位置（只给主体加伴生），执行 `roost generate`、`roost id check`、相同的启动测试。查看 `db/companion_manifest.json` 的 BagDao.kind。三个工程在加伴生前均可启动。[结果](kind.log)

## Native 关闭用例

用 CMake 配置 `client/cpp`，启用 `ROOST_BUILD_TESTS` 和 `BUILD_SHARED_LIBS`，Release 构建后运行 `ctest --test-dir "$OUT/native" --output-on-failure`。为单独运行该用例，把测试源码复制到临时构建树，只将 main 换成调用 `test_peer_close_delivers_received_data()` 并按异常返回退出码。该副本与原 CMake 构建的 src、KCP 和 monocypher 对象链接。原版连续运行三次。再对副本应用下方补丁，保持两个关闭分支、内容相等和关闭异常断言原样，再跑三次。补丁只记录第一次取数结果，在传输原对象上继续轮询至收齐或两秒截止。已有原生和托管 SDK 在三个传输模式下的 Gate 用例另行运行。[对照补丁](observe-close.patch) · [CTest 和单例原始结果](close.log)
