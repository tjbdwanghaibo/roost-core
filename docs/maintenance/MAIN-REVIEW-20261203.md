# roost-core main 增量审核 · 2026-12-03

上轮截止 `cdc3420aa59274deddc82a952c4266e661b2b795`，本轮拉取的远端 main 为 `6083e44632808fe9d9d3a32fd75ee1ee06fd108e`。两者是祖先关系，区间内有 23 个提交，含一个合并提交，净差异涉及 258 个文件。上轮六项在原场景均已修复。另确认一个仍可导致生成工程启动失败的 Kind 分配边界，以及两个传输验收用例的时序问题。[提交清单](evidence/main-review-20261203/commits.log) · [上轮报告](MAIN-REVIEW-20261201-03.md)

## RV-20261203-01 · P2 · 合法 Go 常量仍可能让伴生与主体共用 Kind

在 Linux 生成工程里，主体标记仅引用本包的 `EntityKindPlayer`。主体单独存在时，下表三种声明均能编译并通过真实的启动注册。再添加同一份背包伴生定义，三组的 `generate`、`id check` 都返回 0，启动结果却不同。

| 主体 Kind 的声明方式 | Linux 主体 Kind | 背包获分 Kind | 注册结果 |
| --- | ---: | ---: | --- |
| 先写 `basePlayerKind = 1`，主体常量引用它 | 1 | 2 | 成功 |
| 相同两行，先写主体常量，后写被引用的常量 | 1 | 1 | panic |
| Linux 文件声明 1，Windows 文件声明 2，在 Linux 构建 | 1 | 1 | panic |

`integerConsts` 按目录和声明顺序扫描一遍，求值时只能引用已经扫到的名字。遇到平台文件时还把当前目标没有编译的文件纳入同一张常量表；本例中靠后的 Windows 文件把 1 覆盖成 2。两个失败工程都在 `registry.RegisterAll()` 报 `duplicate entity builder for kind 1`。修复验收应验证常量前向引用与构建条件，并保证最终生成的清单在支持的目标上都没有重复 Kind；遇到无法确定的取值时，可以在生成阶段要求显式编号。原来单文件字面量的修复继续有效。[源码](https://github.com/tjbdwanghaibo/roost-core/blob/6083e44632808fe9d9d3a32fd75ee1ee06fd108e/codegen/internal/roost/id.go#L199) · [运行结果](evidence/main-review-20261203/kind.log) · [最小变更](evidence/main-review-20261203/README.md)

## RV-20261203-02 · P3 · Native 关闭测试在数据到达前断言丢包

`test_peer_close_delivers_received_data` 写出 64 字节后走正常关闭通知或 TCP EOF。它固定驱动 20 轮，每轮休眠 1 ms，随后一次性读取并断言。Linux Release 的完整 CTest 首次在这里失败；相同实现单跑原用例三次有两次失败。只给测试加入限时等待后，三次均通过，两种关闭方式的内容和最终关闭异常断言都通过。其中两次正常关闭通知场景在首次读取时是 0 字节，再等 4 ms、1 ms 就从同一连接收齐了 64 字节。建议先等待可观察的交付条件，再断言完整内容及关闭结果，保留总超时。[原断言](https://github.com/tjbdwanghaibo/roost-core/blob/6083e44632808fe9d9d3a32fd75ee1ee06fd108e/client/cpp/tests/transport.cpp#L1116) · [原版和对照日志](evidence/main-review-20261203/close.log)

## RV-20261203-03 · P3 · Go 验收把握手返回当作服务端已入队

`TestFullAcceptQueueDoesNotStallUDPSessions` 在普通 dualconn 包测试中通过，在同一 SHA 的 race 包测试中报 `the TCP handshake did not take the last slot: 127 of 128`。用例从客户端拨号 goroutine 的 `tcpErr` 收到成功就立即断言服务端队列已满。服务端先发握手回复，随后才启动连接并将它放入队列；等待队列的测试钩子也没有向断言方回报完成。这次失败发生在检查既有会话能否继续读写之前。修复验收宜让断言等待服务端入队完成，再执行原有读写断言。本次日志未显示运行时 UDP 读循环实际停滞。[测试时序](https://github.com/tjbdwanghaibo/roost-core/blob/6083e44632808fe9d9d3a32fd75ee1ee06fd108e/infra/network/dualconn/conn_test.go#L379) · [服务端入队顺序](https://github.com/tjbdwanghaibo/roost-core/blob/6083e44632808fe9d9d3a32fd75ee1ee06fd108e/infra/network/dualconn/listener.go#L217) · [两次运行记录](evidence/main-review-20261203/suite.log)

## 上轮 RV-20261201-01～06

| 编号 | 同版原场景复验 |
| --- | --- |
| 01 WorldTBS | 撤回再同 ID 排期后，旧 Replace 与 Withdraw 均收到修订冲突，新成员正常结算。 |
| 02 旋转偏移 | Go 接受的边界值和单位旋转均被真实 C# 校验接受，Go 对超界对照仍拒绝。 |
| 03 EntitySync | 在两次 Flush 间插入 40 ms 实际调度停顿，原用例连跑 30 次通过。虚拟时钟分别检查实际到期前后。 |
| 04 伴生 Kind | 单常量原场景主体 1、伴生 2，注册成功。旧清单已碰撞为 1 的原工程在新 CLI 重新生成后自动改为 2 并可注册。新增的常量处理边界见本轮 01。 |
| 05 生成配置 | 只还原 YAML 时 `generate --check` 返回 1 并指出具体配置；普通生成恢复原内容。缺 Go 文件的对照也返回 1。 |
| 06 task+bag | 遗漏文件及联动登记时 verify 返回 1 并指出模块对；点名两模块的 plan 给出待补文件，add 后玩家持有 3 件即可重新领奖。完整工程正常。 |

[六项探针输出](evidence/main-review-20261203/previous.log) · [复跑说明](evidence/main-review-20261203/README.md)

## 其余增量及验证边界

- 生成器的 latest 不降级、按安装版本口径验收、Dual 配置生成和 socket 测试通过。Nest 包通过，合并涉及的框架依赖边界通过定向检查。更新后的 Go 依赖通过 `go mod verify`。
- 运行 Go 的 dualconn、gateway、robot/transport、lockstep、wiring/gate、弱网基准夹具等包。真实本地 Gate 与原生 C++、托管 C# SDK 各跑 TCP、UDP、Hybrid 三种模式；Unity C# 包装的高层 GameClient 在 .NET 宿主下也通过三种模式。Native CTest 的六组中五组通过，剩余一组见 RV-02。Go dualconn 的 race 门本次有一项失败，见 RV-03。
- 检查了基准脚本与归档整理的变更范围，变更脚本通过语法检查；274 个 Markdown 文件的相对链接及锚点通过。没有重新采集弱网吞吐、尾延迟和生产容量数据。
- 未运行全仓 CI、Unity 编辑器、Windows/移动设备、真实跨机网络、C++ 高层 Protobuf GameClient 和历史数据迁移。C++ 运行使用本地构建的非 Protobuf 测试集；常量平台问题只在 Linux 构建上实测。当前环境无代码图谱工具，源码位置按固定检出核对。

[包与跨语言验收输出](evidence/main-review-20261203/suite.log)
