# 登录选服与 Jolt 房间接入方案

## 已发布：登录与选服

沿用 `v1.63.0` 的 [Portal](../../modules/portal/README.md)。客户端调用 `POST /portal/login` 取得账号票据，再凭票调用 `POST /portal/servers`，从区服清单中选择目标服。需要进服票据时，调用已有的 `POST /portal/enter`；拿到票据不等于已经连接 Game。本方案不新增预发布渠道验签，也不改变既有身份和票据校验。

已有角色的玩家号取自当前账号在**所选 `server_id`** 对应的 `servers[].role.player_id`。该服没有角色时 `role` 为 `null`，选服不要求先有玩家号。通用 [`modules/enter` 的 `EnterGameResponse`](../../modules/enter/files/protocol/def/enter_game.go.tmpl) 只有 `Code`、`Reason`、`First`；[`game-demo` 回包](../../demo/protocol/def/enter_game.go.tmpl)里的 `PlayerID` 是示例自己的字段，不是通用登录契约。

## 设计：选服之后如何进入同一局

以下三步参照已有的 [PhysX Room 接入方式](physics-room.md)。这是接入方案，不表示 `v1.63.0` 已发布狩猎联机，也不要求为本次方案新增运行时代码。

1. **Gate 进场。** 客户端用所选服的进服票据完成 Gate 握手，再按已有流程进入 Game。后续业务房请求和局内输入沿用这条已认证连接，不为狩猎另做一次登录。
2. **业务房开局。** 业务 Room 管组队、席位和准备，不运行物理模拟。包括房主在内的所有在座成员均在线且已准备、人数达到玩法下限后，由房主开局，不要求坐满。Game 冻结本局名单，并选定承载本局的服务进程（owner）。结算时确认后端已结束，再回原业务房，保留房主和席位、清空准备；原房再开是新的一局。
3. **狩猎联机。** Jolt 复用 `physicsroom.Rooms` 和 Game 的 `PlayerIngress`：Game 根据已认证连接和冻结名单配座，本局的入席、输入、取帧和断链释放都找同一个 owner。客户端只提交本人的操作意图，权威帧由 owner 计算，经 Game 和 Gate 推回。共用的是房间接入和生命周期，不是物理步进或帧格式；Jolt 保留自己的玩法帧，原 PhysX 客户端协议不变。

狩猎场景只作验证用例；龙的玩法代码、模型、动画和试玩包不属于 core 的交付依赖。
