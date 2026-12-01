# 房间合作 PvE：塔防 / 生存撤离 / 自走棋

三条纵切结构相同：

- 一局一个房间。房间用 room 模块的 `Room` 实体，它已经是 World 锁档；另一个实体是 Player。
- 房间挂一个持久定时器，推进阶段、波次或期限。
- 入场、领奖、兑付是 Player + 房间的多实体事务。

席位、代际与连接、在线、断线接管交给 room 模块；金币走 wallet，建档走 enter，生存撤离带出的药剂按件进 bag。玩法核心（地图 / 物资 / 卡池、阶段推进、战斗）手写。

| 变体 | 手册（下称 TD / SE / AC §N） | 对应脚本 | 房间上的玩法字段 |
| --- | --- | --- | --- |
| 合作塔防 | `docs/framework/TOWER-DEFENSE-INTEGRATION.md` | `scripts/test-tower-defense-generated.sh` | `RoomDao` 末尾追加的 `TowerState` / `TowerWakeTimer` |
| 合作生存撤离 | `docs/framework/SURVIVAL-EXTRACTION-INTEGRATION.md` | `scripts/test-survival-extraction-generated.sh` | `SurvivalState` / `SurvivalWakeTimer` |
| 自走棋（八人） | `docs/framework/AUTO-CHESS-INTEGRATION.md` | `scripts/test-auto-chess-generated.sh` | `ChessState` / `ChessWakeTimer`，容量 8（`Room().Open(chess.Seats)`，`Seats = 8`） |

本文命令对应本文所在版本的脚本。目标版本 `$V` 早于本文所在版本时，改读那个 tag 里的本文件（`$CORE/docs/agent-skills/roost-genre/references/room-coop-pve.md`），不要把这里的命令套上去。

## 1. 适用与不适用

| 适用 | 不适用 / 要另想办法 |
| --- | --- |
| 回合 / 阶段 / 波次由服务器期限推进的房间玩法：共享资源（金币、卡池、资源点）、按序号的命令、断线托管、按排名或团队领奖 | 实时移动 / 射击（纵切里没有）；依赖高于 20 次 / 秒心跳的房间；物理闯关（另见 `docs/framework/PHYSICS-ROOM-SERVICE.md`）；在线推进靠心跳、局内记分板推给全体成员的短局派对玩法看 [party-room.md](party-room.md) |

## 2. 命令

接在 SKILL.md §3.2 公共前置命令之后，三个变体各一段。三段的共同顺序：

1. 先 `modules.sh add` 装模块。Player / Room 的主 DAO 与玩家 TCP 接入由安装代办。
2. `add timer --entity Room`。
3. 往 `RoomDao` 追加玩法字段。
4. 拷夹具。名单准入是 Room 上的 `event.RoomJoining` 监听。
5. 装公共 Robot，`roost generate`，跑场景，`modules.sh verify`。

新命令必须过 `Room().Authorize(玩家, 代际, 连接)`。入场扣费、领奖与兑付是 Player + 房间的多实体 Sender。“扣过没有”记在房间的 `Joined`（生存撤离），“领过没有”记在房间的 `Claimed`。

### 2.1 塔防

```bash
F="$CORE/scripts/testdata/tower-defense"
bash "$CORE/scripts/testdata/genre-common/modules.sh" add "$ROOST" room wallet enter
"$ROOST" add timer --entity Room                                                    # 波次期限
dao_add Room db/def/room.go "TowerState string tower_state" "TowerWakeTimer int64 tower_wake_timer"
mkdir -p game/modules/towerdefense
for n in rules state match rules_test; do cp "$F/$n.go.txt" "game/modules/towerdefense/$n.go"; done
cp "$F/timer_handlers.go.txt" game/entities/room/timer_handlers.go   # 覆盖 add timer 的示例
cp "$F/room_roster.go.txt"    game/entities/room/tower.go            # RoomJoining 名单监听
cp "$F/handlers.go.txt"       game/handler/tower_defense.go
cp "$F/gameplay_test.go.txt"  game/handler/tower_defense_test.go
fix_mod tower-defense-practice game/modules/towerdefense/*.go game/entities/room/{timer_handlers,tower}.go game/handler/tower_defense*.go
gofmt -w db/def/room.go game/modules/towerdefense/*.go game/entities/room/*.go game/handler/tower_defense*.go
python3 "$CORE/scripts/testdata/robot-common/install.py" "$CORE" "$DIR" tower-defense
"$ROOST" generate
go test -mod=mod -race -count=1 -timeout 2m -v -run '^TestTowerDefense' ./game/modules/towerdefense ./game/handler 2>&1 | tee "$WORK/test.log"
bash "$CORE/scripts/testdata/genre-common/modules.sh" verify "$ROOST" "$CORE" "$WORK/module-verify.json" room wallet enter
```

### 2.2 生存撤离

药剂按件进 bag，用的是 bag 自带道具表里的 1001 药水。初始 100 金币由 `event.EnterFirst` 监听发放。

```bash
F="$CORE/scripts/testdata/survival-extraction"
bash "$CORE/scripts/testdata/genre-common/modules.sh" add "$ROOST" room wallet bag enter
"$ROOST" add timer --entity Room                                                    # 探险期限
dao_add Room db/def/room.go "SurvivalState string survival_state" "SurvivalWakeTimer int64 survival_wake_timer"
mkdir -p game/modules/survival
for n in rules state match rules_test; do cp "$F/$n.go.txt" "game/modules/survival/$n.go"; done
cp "$F/timer_handlers.go.txt" game/entities/room/timer_handlers.go
cp "$F/room_roster.go.txt"    game/entities/room/survival.go         # RoomJoining 名单监听
cp "$F/first_enter.go.txt"    game/entities/player/survival.go       # EnterFirst 监听：初始 100 金币
cp "$F/handlers.go.txt"       game/handler/survival_extraction.go
cp "$F/gameplay_test.go.txt"  game/handler/survival_extraction_test.go
fix_mod survival-extraction-practice game/modules/survival/*.go game/entities/room/{timer_handlers,survival}.go game/entities/player/survival.go game/handler/survival_extraction*.go
gofmt -w db/def/room.go game/modules/survival/*.go game/entities/room/*.go game/entities/player/survival.go game/handler/survival_extraction*.go
python3 "$CORE/scripts/testdata/robot-common/install.py" "$CORE" "$DIR" survival-extraction
"$ROOST" generate
go test -mod=mod -race -count=1 -timeout 2m -v -run '^TestSurvivalExtraction' ./game/modules/survival ./game/handler 2>&1 | tee "$WORK/test.log"
bash "$CORE/scripts/testdata/genre-common/modules.sh" verify "$ROOST" "$CORE" "$WORK/module-verify.json" room wallet bag enter
```

### 2.3 自走棋

```bash
F="$CORE/scripts/testdata/auto-chess"
bash "$CORE/scripts/testdata/genre-common/modules.sh" add "$ROOST" room wallet enter
"$ROOST" add timer --entity Room                                                    # 阶段期限
dao_add Room db/def/room.go "ChessState string chess_state" "ChessWakeTimer int64 chess_wake_timer"
mkdir -p game/modules/autochess
for n in rules state match rules_test; do cp "$F/$n.go.txt" "game/modules/autochess/$n.go"; done
cp "$F/timer_handlers.go.txt" game/entities/room/timer_handlers.go
cp "$F/room_roster.go.txt"    game/entities/room/chess.go            # RoomJoining 名单监听
cp "$F/handlers.go.txt"       game/handler/auto_chess.go
cp "$F/gameplay_test.go.txt"  game/handler/auto_chess_test.go
fix_mod auto-chess-practice game/modules/autochess/*.go game/entities/room/{timer_handlers,chess}.go game/handler/auto_chess*.go
gofmt -w db/def/room.go game/modules/autochess/*.go game/entities/room/*.go game/handler/auto_chess*.go
python3 "$CORE/scripts/testdata/robot-common/install.py" "$CORE" "$DIR" auto-chess
"$ROOST" generate
go test -mod=mod -race -count=1 -timeout 2m -v -run '^TestAutoChess' ./game/modules/autochess ./game/handler 2>&1 | tee "$WORK/test.log"
bash "$CORE/scripts/testdata/genre-common/modules.sh" verify "$ROOST" "$CORE" "$WORK/module-verify.json" room wallet enter
```

三段都按 SKILL.md §3.4 收尾。

## 3. 期望场景数

| 变体 | 期望（0 SKIP） | 场景要点（数值是样例） |
| --- | --- | --- |
| 塔防 | `TestTowerDefense` **11** 条（4 规则 + 6 Nest + 1 Robot）；`room 34/34`、`wallet 17/17`、`enter 29/29` | 并发抢格、阻路回滚、断线与旧代际 / 旧连接被拒、名单外入座被拒、回滚恢复金币 / 路线 / 定时器、团队奖励原子 |
| 生存撤离 | `TestSurvivalExtraction` **13** 条（4 规则 + 8 Nest + 1 Robot）；`bag 20/20`、`enter 29/29`、`room 34/34`、`wallet 17/17` | 入场原子幂等、资源点竞争、并发拾取、物资守恒、断线与旧代际被拒、兑付金币 + 药剂原子、过期不能重进 |
| 自走棋 | `TestAutoChess` **13** 条（4 规则 + 8 Nest + 1 Robot）；`enter 29/29`、`room 34/34`、`wallet 17/17` | 卡池守恒、并发买卡、准备竞争只冻结一场、断线不拖住阶段、排名奖励原子、账本满保留原回执 |

## 4. 限制

| 类别 | 内容 | 出处 |
| --- | --- | --- |
| 框架能做 | 一局一锁的多人命令串行、期限与状态同事务、离线 / 重启后补触发一次、多实体领奖不重复、配置原子发布与按值冻结 | 三本手册的“第二部分：验收” |
| 框架不能做 | 离线追帧：加载后只触发一次，补算由业务决定。寻路 / 阻路、怪物 AI、战斗模拟、卡池随机 | TD §6、AC §5、SE §6 |
| 时序 | 最早期限已到、Tick 还没提交时，新命令一律被拒；等定时器提交后重发原命令。掉线席位不阻塞阶段推进 | TD §8、SE §6、AC §5 |
| 一致性 | 每席命令序号单调，同序号同内容返回原回执。三个变体都是每席账本 128 条，满了拒绝新命令、不淘汰旧回执；正式服要归档 / 分片 | TD §5、SE §5、AC §6 |
| 缺省模式没覆盖 | 无 WAL / Mongo；定时器经 `DeliverDue` 投递，实体一直在内存；多名“玩家”是同进程并发调用；四台 / 八个真实网络客户端、多进程与容量都没测。真实依赖档设 `ROOST_TOWER_DEFENSE_REAL=1` / `ROOST_SURVIVAL_EXTRACTION_REAL=1` / `ROOST_AUTO_CHESS_REAL=1`，并用 `ROOST_DATAENGINE_IT_MONGO_URI` 指向隔离的 Mongo 副本集，覆盖 SIGKILL 后冷加载、补触发一次、续局领奖 | TD §12、SE §12、AC §11；各手册“限制” |
| 业务要自己补 | 阻路 / 寻路、怪物波次、塔数值；采集 / 制作 / 撤离规则；卡池 / 商店 / 战斗模拟、随机种子冻结；房间生命周期、掉线政策、开局匹配接线（match / session） | 各手册 §2 与“限制” |

**常见坑**：

- 每张卡 / 每个塔一个实体：买卡变成跨实体事务。推荐一局一锁（AC §8）。
- 自己另建房间实体，不用 room 的 `Room`：要自己改锁档，自己做席位代际与连接围栏。
- 名单监听必须对普通房放行（玩法状态字段为空的房间）。room 自带的场景用的就是普通房，不放行时 `module verify` 失败。
- 连接标识从客户端 PB 里取，或用玩家号代替：旧连接就能操作新席位。必须用 `room.ConnectionKey(session)`。
- 重启之后直接下新命令：room 的在线状态不落库，新进程里全员断线，新命令答 `room_stale_epoch`。成员要先 `RoomReconnect` 拿新代际。已有回执的重放和查回执不要求在线。
- 兑付药剂进 bag 要道具表：进程没装载 `configs/data`，或规则表另开了一个 `configdata.Store` 把它顶掉时，`Bag().Add` 答 `bag_item_invalid`，整笔兑付回滚。
- 锁目标参数的接口名不含 `Entity`，又没写 `target(s)`：`generate` 报 `//roost:nest found no entity parameter`。
- 先扣款再异步算路线：建塔要在局部副本上算完 BFS，不可达就整体拒绝。
- 把实体持久创建当成业务初始化：初始资源与首次入场仍需自己的事务和幂等事实，见 [DataEngine](../../../framework/guide/03-dataengine.md)。
- 按离线时长逐次补扣环境伤害，或一次打完整局：本例都只推进一次。
