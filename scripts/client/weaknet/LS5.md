# LS5：只读复核百席锁步帧

从仓库根运行，`CASE` 指向**同一场、已开始的** `lockstep-runtime100-v1` 历史 Hybrid 对局目录，其中已有 `case.json`、`ready.json`、`server-final.json`、`client.json`。不启动 VM、网络或旧协议，不写输入目录。工具将结果输出到标准输出；只报告帧证据，不比较传输策略。

```sh
python3 -B scripts/client/weaknet/inspect_ls5.py "$CASE"
# 同时输出每席每个权威窗内帧的前缀判定
python3 -B scripts/client/weaknet/inspect_ls5.py --frames "$CASE"
```

权威侧在 `Match.Tick` 追加历史后、编码广播前观察帧；消费侧在 `FrameAssembler` 真正释放帧、安装快照后观察。摘要比较单帧规范编码的 SHA-256 和操作数，不用 ACK、最大帧号或快照填补漏帧。一个 `complete` 席位要求窗内所有权威帧从第 1 帧起唯一、顺序、内容一致；`failed` 是有反例，`unknown` 是证据不足。时间窗固定为客户端单调时钟 `[2s,10s)`，允许已提交帧在排空期释放；跨进程只认同一次启动、同 Linux 时间命名空间且误差有界的校准时钟。输入归属依赖同一原始场次目录，本工具不是归档签名验证器。无原始账本的汇总表不能反推逐席结果。

验证采集实现（**Linux**，无需启旧服务）：

```sh
tags='single_room_study repair_measure rolling_history lockstep_history5'
CGO_ENABLED=0 go test -count=1 -tags "$tags" -run 'TestLS5|TestRollingFrameClock|TestSingleRoomOrdinaryLimits' \
  ./framework/sync/lockstep ./scripts/client/weaknet-bench
(cd scripts/client/weaknet && python3 -B -m unittest test_lockstep_down_history5_metrics test_inspect_ls5)
```

普通 CLI 仍限 1–20 席、不注册 `-single-room-study`；历史标签的 benchmark 一律拒绝启动或写输出。标签测试只检查观测边界，不是一场新的百人网络压测。
