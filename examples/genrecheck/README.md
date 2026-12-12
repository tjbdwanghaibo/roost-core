# 两类玩法基线：战报回放与多人权威战斗

这四个场景回答两个具体问题：断线后能否从**实际播放位置**恢复同一场演算？在多人战斗中，服务器是否只把合法结果发给相应玩家，从下令到客户端实际应用用了多久？以下均可在本地复跑，不是正式服容量或公网延迟验收。

## 一键复验

从仓库根运行；使用仓库要求的 Go 工具链和 Node 22+（网页状态机测试）。无需 Mongo、Redis、Gate、图形引擎或外部服务；需要 Go 依赖已安装、能监听回环端口。

```sh
bash scripts/test-genre-priorities.sh
```

脚本重新从两个真实玩法生成战报，与仓库样例逐字节比较，跑公共战报逻辑、网页状态机、HTTP/JSON 回放，然后依次跑 MMORPG、MOBA。终端打印独立输出目录；`mmofight.log` 与 `mobads.log` 中有可单行提取的 `MMOFIGHT_JSON=` / `MOBA_DS_RESULT=`。用 `-count=1` 避免 Go 测试缓存，不用 `-race` 的耗时作性能指标。

## 在浏览器回放

```sh
(cd examples && GOWORK=off go run ./genrecheck/reportplayer \
  ./genrecheck/reportplayer/testdata/auto-chess.json \
  ./genrecheck/reportplayer/testdata/card-rpg.json)
```

打开打印的 `http://127.0.0.1:8784/`（端口冲突可在文件路径前加 `-port 0`）。点「下一步」，观察**收到 8 个事件而只应用 1 个**；点「模拟断线」「重连」，原棋盘应恢复，再继续到终态。选另一份报告可换场，返回时按该报告自己的书签恢复。页面展示的是实际单位状态和行动，不是游戏引擎动画。此服务只绑定本机、只读启动时显式给出的已公开文件，没有账号体系；**不要把它暴露成线上观战接口**。

- **自走棋**：[对阵演算](../../scripts/testdata/auto-chess/match.go.txt)在同一个逻辑步内结算双方攻击，不为了展示效果拆成先手和后手。样例导出 32 个同时交战事件和 1 个结算事件，按原始结算验证棋手血量与胜方。[业务读取](../../scripts/testdata/auto-chess/handlers.go.txt)需要当前成员连接，拒绝提前读取未结算对阵。只保留最近仍可读的一轮，不是长期档案。
- **卡牌 RPG**：[有界自动推进](../../scripts/testdata/card-rpg/battle.go.txt)沿用原 `CardRun` 的单位、规则、随机状态和动作顺序，输出选定目标及法力、盾、血量等变化。样例包含换波、治疗和中毒，32 个行动步共 37 个事件。主人可以读取已终结的战报，重试不重复战斗或领奖；手动逐步下令仍保留。
- **交付层**：[不可变报告、分页和检查点](../../gameplay/battlereport/report.go)使用报告 ID + 内容摘要辨认版本，`After` 是已经越过的事件数；检查点只设在完整逻辑步边界。调用方传入**服务端允许的可见事件上限**，不可让客户端决定。当前本地服务只演示完整终局报告。网页[播放状态机](reportplayer/player.mjs)分别维护收齐/应用游标，旧请求代际或旧报告的晚包无效，同一步跨页不展示半步。断线后只剩书签时，用检查点加增量复原，不重算伤害。
- **完整生成工程**：另跑 `bash scripts/test-auto-chess-generated.sh` 和 `bash scripts/test-card-rpg-generated.sh` 验证 Nest handler、生产者、Robot TCP 和原有玩法回归；一键轻量命令不取代整个生成器测试。当前未做公网上的直播权限集成、弱网体验、引擎表现或真实持久化故障验收。

## 两组实测不可直接横比

下表取自仓库中保留的样本。两场均在 macOS/arm64 使用本机独立 TCP 连接，以客户端**应用了对应权威状态**为延迟终点，不是服务端入队或 ACK。协议、时钟、负载不同，不能拿两种延迟比引擎快慢。

| 场景 | 负载与实际结果 | 此样本的输入到应用延迟 |
| --- | --- | --- |
| [MMORPG 范围团战](mmofight/loopback_test.go) | 6 名玩家 + 1 名限权旁观者；4 名施法者并发 48 轮，共 192 次施法、1,056 次可见状态应用。施法席约 9,661 B/s，远席没有战斗增量，旁观席约 3,384 B/s。重连 3 次/席，按权限全量为 45 或 121 B。 | 合并所有实际可见应用样本：P95 **2.01 ms**，P99 **2.48 ms**。这里按输入推进，没有固定帧等待。 |
| [MOBA DS 普通对线](mobads/README.md) | 5v5、50 Hz 单房；每席 500 次移动/攻击。稳态每席约 **7,273 B/s**，最大单次发送 **200 B**，重连全量 **234 B**。 | 十席各自的 P95 **20.90–20.92 ms**；P99 **21.13–21.21 ms**。 |
| **同一 DS 十人团战** | 每席同样 500 次操作；稳态每席约 **11,737 B/s**，最大单次发送 **235 B**，重连全量 **174 B**。团战座位与陪练单位的相对位置不同，全量不一定更大。 | 十席各自的 P95 **20.95–20.98 ms**；P99 **21.95–22.13 ms**。 |

原始数据：[MMORPG 逐席 JSON](mmofight/testdata/loopback-darwin-arm64.json)（含接收者/命中名单、逐席样本数与重连）、[MOBA 两场逐席 JSON](mobads/result.json)（含发送字节、采样窗口、单次突发、重连全量和后续增量）。统计的是应用层编码数据，不含 IP/TCP 头；参战而不在接收范围的席位可以是零样本，不能把它记成零毫秒延迟。

单独复跑：

```sh
(cd examples && GOWORK=off go test -count=1 -v ./genrecheck/mmofight)
(cd examples && GOWORK=off go test -count=1 -v ./genrecheck/mobads)
```

MMORPG 用真实技能编译器、Runtime、参考 MemoryHost 及空间索引；MOBA 用真实 `ResolveDamage`、服务器阵营视野裁剪和 `frame.Receiver`。上表两者都是同进程单房测试。MOBA DS 随后还跑过[正式 Gate Dual / NATS / Game 的同机五进程对照](mobads/GATE.md)，命令为 `bash scripts/test-moba-ds-gate.sh`（另需本地 `nats-server`）。该轮仍不是线上部署或容量测试。下一档验收应换真实内容、跨机网络、慢连接、长局和多房并发，复测逐席数据、视野隔离和输入尾延迟。
