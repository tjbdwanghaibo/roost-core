# 登录选服与 Jolt 房间接入说明

本文说明客户端经 Portal 登录选服后，如何沿用已有 Gate / Game / Room 链路进入 Jolt 权威战斗房间。房间运行与后端绑定实现见 [wiring/roomrun](../../wiring/roomrun/README.md)，可选 Jolt 实例与离线验证见 [Jolt 权威副本](jolt-dungeon.md)。

## 登录与选服

沿用标准的 [Portal](../../modules/portal/README.md) 流程：客户端调用 `POST /portal/login` 取得账号票据，凭票调用 `POST /portal/servers` 获取区服清单并选择目标服，再调用 `POST /portal/enter` 换取进服票据（拿到票据不等于已连接 Game）。

已有角色的玩家号取自当前账号在**所选 `server_id`** 对应的 `servers[].role.player_id`；该服尚未建角时 `role` 为 `null`，选服不要求先有玩家号。通用 [`modules/enter` 的 `EnterGameResponse`](../../modules/enter/files/protocol/def/enter_game.go.tmpl) 仅包含 `Code`、`Reason`、`First`；[`game-demo` 回包](../../demo/protocol/def/enter_game.go.tmpl)里的 `PlayerID` 为示例业务扩展字段，不是通用登录契约。

## 选服后进入同一局

整体接入沿用与 [PhysX Room](physics-room.md) 一致的三步链路：

1. **Gate 进场。** 客户端持进服票据完成 Gate 握手并进入 Game，后续业务房请求与局内输入沿用同一条已认证连接，不另做登录。
2. **业务房开局。** 业务 Room 负责组队、席位与准备状态，不运行物理模拟。包含房主在内的全部在座成员在线且已准备、人数达到玩法下限后由房主开局（不要求坐满）。Game 冻结本局名单并选定承载本局的服务进程（owner）；结算确认后端已结束后回到原业务房，保留房主与席位、清空准备，再次开局即为新的一局。
3. **Jolt 权威局内运行。** 复用 `physicsroom.Rooms` 与 Game 的 `PlayerIngress` 路由生命周期：Game 按已认证连接和冻结名单配座，本局的入席、输入、取帧与断链释放均发往同一 owner。客户端仅提交本人操作意图，权威帧由 owner 计算后经 Game 和 Gate 推回。复用的是房间接入与生命周期编排，Jolt 保留独立的玩法帧格式，原有 PhysX 客户端协议保持不变。

仓内基础龙场如何作为 `physicsroom` 玩法运行、Game 协议和验证命令见 [Jolt 接入同一套 Rooms](jolt-rooms.md)。具体玩法资源（模型、动画、试玩包等）属于业务工程资产，不是 `roost-core` 的交付依赖。
