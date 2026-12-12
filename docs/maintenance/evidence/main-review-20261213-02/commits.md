# 从 v1.63.0 到 2d708c666 的提交核对表

按 `git rev-list --reverse v1.63.0..2d708c666` 排列，不限第一父提交。文件数按每笔与第一父提交的差异统计，跨行有重复。点击 SHA 可查看该笔完整变更。01～05 均指 [本日汇总](../../MAIN-REVIEW-20261213-02.md) 中的问题编号。

本表逐笔记录审查关注点。测试结果取自最终 main 或注明的前轮复验，未在每个历史版本分别运行。具体执行与跳过项见 [运行记录](README.md)。

## v1.63.0 之后至 v1.64.0

| 序号 | 提交 | 文件数 | 提交标题 | 审查重点与结论 |
|---:|---|---:|---|---|
| 1 | [b41254aaa](https://github.com/tjbdwanghaibo/roost-core/commit/b41254aaacd872614beea975157435ea1738a561) | 1 | docs(client/ts)：README 写明 commitEvent 的 stream 必填 | TS 的提交示例显式传 stream，核对多流调用口径。 |
| 2 | [97c4ed144](https://github.com/tjbdwanghaibo/roost-core/commit/97c4ed144bb0846644bd0c3abddf237415c9cdab) | 5 | fix(codegen)：伴生分号读出前向引用和按构建目标声明的主实体 Kind | 前向引用和平台常量的第一版处理。后续 8226107f5 补平台分支，最终由清单接管。 |
| 3 | [32705c294](https://github.com/tjbdwanghaibo/roost-core/commit/32705c29407a0023e79c7a50e2321fd38ee3dd13) | 4 | fix(client/dungeon-viewer)：席位 ID 用 64 位整数 | 对照 Go 席位值与查看器字段，较大席位不再经 32 位字段。 |
| 4 | [110a94df2](https://github.com/tjbdwanghaibo/roost-core/commit/110a94df24ce296d180f12af1334e1adc9edee5a) | 2 | fix(client/dungeon-viewer)：不带资产准备工程时清掉上次拷进去的资产 | 检查第二次准备工程省略资产时的清理分支，沿用 12 月 8 日对照。 |
| 5 | [7635c7d31](https://github.com/tjbdwanghaibo/roost-core/commit/7635c7d3144b04dd4294794dad98fce9bac3f2cc) | 3 | fix(tools/battleasset)：相对的 Blender 路径按调用目录解析 | 从调用目录解析相对路径。CLI 参数和环境变量的独立用例通过。 |
| 6 | [19772668e](https://github.com/tjbdwanghaibo/roost-core/commit/19772668eb4c8b17e84afcc43cbb1c07744ec239) | 1 | docs(changelog)：记录伴生分号、副本查看器与资产工具的修复 | 比对前四项修复和发布记录，后续 Kind 规则以最终语法为准。 |
| 7 | [0d37d67c1](https://github.com/tjbdwanghaibo/roost-core/commit/0d37d67c14f4962662a2396197523f73623564b8) | 3 | test(dual)：两个传输用例等到可观察的条件再断言 | 核对关闭、队列等待条件。Go 准备阶段还有后续变更，见 1801a5a77。 |
| 8 | [8ddaee1f8](https://github.com/tjbdwanghaibo/roost-core/commit/8ddaee1f8c77aa6e7a959bfe8d6cd08fe92145a4) | 7 | docs(relay): 对比房主中转与成员定向流量，验证可选短帧头 | 对照目标槽和经房主转发两种字节统计，广播仍用常规头。 |
| 9 | [bd2c259b8](https://github.com/tjbdwanghaibo/roost-core/commit/bd2c259b8efb0657db18a3b67c31e5dcaad591dc) | 2 | docs(ops): 按生命周期和业务统计盘点区服 Redis 与 etcd 状态 | 区分 Redis 统计、业务状态、etcd 卡片与临时端点，按后续目录实现复核。 |
| 10 | [5760cf9b2](https://github.com/tjbdwanghaibo/roost-core/commit/5760cf9b2fefc168cf804594217179b34e6dfa82) | 50 | feat(relay): 普通房按连接协商定向短头，验证 Go、C#、TS 与旧席混房 | 核对连接级协商、旧席回退、混房转发与重连后重新协商，含 Go SDK 实测。 |
| 11 | [b84da93a4](https://github.com/tjbdwanghaibo/roost-core/commit/b84da93a4dad781f42929f93a3cb7dcfba9ab237) | 23 | feat(login): 按承载服统计去重在线 PlayerID，Portal 区分零与未知 | 检查同玩家多连接去重和断开后的计数。内嵌 TCP、WS 和独立 Gate 用例通过。 |
| 12 | [44494b015](https://github.com/tjbdwanghaibo/roost-core/commit/44494b0159674a0ee73f66943e5e6ccd4dc95ca0) | 1 | docs(client/ts)：最小接线示例的网关地址取 portal 进服响应的 addr | TS 示例读取本次进服结果的 addr，避免延用固定地址。 |
| 13 | [fa6330798](https://github.com/tjbdwanghaibo/roost-core/commit/fa63307984822c54dea6a1893c770bd65523e83d) | 55 | feat(account): 持久区服目录、实例租约与两种人口选服模式 | 复核绑定服与承载服分离、过期租约、未知与零。真实 Redis、etcd 用例通过。 |
| 14 | [c8635a562](https://github.com/tjbdwanghaibo/roost-core/commit/c8635a562200e81c8768617c7babb4570a0042e9) | 17 | test(account): 联验新部署的目录、真实人数、导量及回退 | 检查新部署脚本的心跳时间戳、选服与回退条件，未跑完整 Mongo 联验。 |
| 15 | [09200b806](https://github.com/tjbdwanghaibo/roost-core/commit/09200b806cb5b5d8cf7d42e63ed8f9b91184ad0b) | 10 | docs(account): 说明区服 01–11 新部署与人口运维契约 | 对照初始化与停写重建的前提，区分即时读数与周期样本。 |
| 16 | [4bff43b62](https://github.com/tjbdwanghaibo/roost-core/commit/4bff43b62a24d355042210c782c6016d4beec996) | 6 | test(wiring): 使用真实 etcd 与 NATS 复验跨服务账号装配 | 检查跨服务账号测试的专用依赖、命名空间和清理边界。 |
| 17 | [e427afa76](https://github.com/tjbdwanghaibo/roost-core/commit/e427afa76343349481423fa4d497124d75bd9fa0) | 21 | feat(relay): 按 etcd 租约隔离 Redis 房间负载，Lobby 仅在选址时排名 | 检查负载样本按租约换代隔离、已定位房间不重排和读失败回退。 |
| 18 | [0bd0b0fb6](https://github.com/tjbdwanghaibo/roost-core/commit/0bd0b0fb6e61b3bb652142ff915d6c5f1e60087b) | 5 | test(wiring): 实证 Relay 负载选址、租约换代与跨库故障降级 | 真实选址联验通过，涵盖样本过期、换代与依赖故障。 |
| 19 | [9c48b3543](https://github.com/tjbdwanghaibo/roost-core/commit/9c48b3543585605c153c79fd7adbb1a57bd12eb7) | 6 | docs(relay): 区分实例租约、房间数样本与房间目录 | 对照 Relay 注册信息、房间数样本和已有房间的归属。 |
| 20 | [f5d6ba97f](https://github.com/tjbdwanghaibo/roost-core/commit/f5d6ba97f3e698c7b02babcdb842781848c3cb1c) | 1 | chore(codegen): 同步已有 account 人口与 Relay SH1 配置声明快照 | 对照人口、短头配置名与声明快照，后续帧时钟开关另有补充。 |
| 21 | [10394ceef](https://github.com/tjbdwanghaibo/roost-core/commit/10394ceefd256b0e28066b0f769ea50c417faa5c) | 7 | feat(codegen): 为 Relay 装配共享 Redis 并检查同池配置 | 验证共享 Redis 配置与种子顺序、部署资源和预算检查。 |
| 22 | [91d659299](https://github.com/tjbdwanghaibo/roost-core/commit/91d6592994088c338a7904a69bab1a3b848ff724) | 2 | test(relay): 对齐 SDK 测试目录的实测负载标记和服务索引 | SDK 测试广告对真实房间计数设置 RoomsKnown，核对已知零。 |
| 23 | [161eb2819](https://github.com/tjbdwanghaibo/roost-core/commit/161eb28199e66fb964396bca254cbae9cc153da1) | 5 | feat(account): 在持久区服卡按运营时区保存首次开服日零点 | 复核首次开服日按运营时区取零点，合服不重置。 |
| 24 | [cbcc8c122](https://github.com/tjbdwanghaibo/roost-core/commit/cbcc8c122e904daf9544c1dcafc5c4b6bdb1de9c) | 2 | test(account): 用真实 etcd 核验开服日持久化和并发认领 | 真实 etcd 下并发认领、合并撤销、租约失效与重启测试通过。 |
| 25 | [c316c943a](https://github.com/tjbdwanghaibo/roost-core/commit/c316c943aabf02bf0b196e7d41b310a61305cd4f) | 2 | docs(account): 说明按正式运营开启日零点登记和补录 | 比对开服日补录和历史记录处理，未操作存量部署。 |
| 26 | [235917bfc](https://github.com/tjbdwanghaibo/roost-core/commit/235917bfc15c4614f10ede0701b18fe67fee3c46) | 3 | feat(accountctl): 运营显式登记首次开服日并沿用部署时区 | 核对 accountctl 登记入口、配置时区和已登记值保护。 |
| 27 | [1fb3a6f9a](https://github.com/tjbdwanghaibo/roost-core/commit/1fb3a6f9ad60eeb3a151a67998ca55d89ea45903) | 1 | docs(relay): 汇总百人房路由、短头与 DL1 短包实测 | 区分短头、路由及 DL1 样本的统计口径，未重跑百人负载。 |
| 28 | [3aadd91bf](https://github.com/tjbdwanghaibo/roost-core/commit/3aadd91bfeff2b3554088d7077ce06f0e30fe6bc) | 13 | docs：整理近期新增的 Relay 路由与短头、区服状态运维及参考索引文档 | 检查路由说明与区服状态索引，区分运维指引和实验数据。 |
| 29 | [1801a5a77](https://github.com/tjbdwanghaibo/roost-core/commit/1801a5a77f9d8aa230ce34adc209e69e1d08205f) | 1 | test(dual)：Accept 队列用例预填时等每次握手入队 | 预填 Accept 队列按每次握手完成等待，回看此前时序失败用例。 |
| 30 | [8226107f5](https://github.com/tjbdwanghaibo/roost-core/commit/8226107f52591d00c6f34fbee85232c259353ef2) | 8 | fix(codegen)：伴生分号按构建目标读主实体 Kind，证据不全时不改已有的号 | 按目标隔离求值且证据不足时保号。后续以显式 id 取代求值。 |
| 31 | [6c7b0a90b](https://github.com/tjbdwanghaibo/roost-core/commit/6c7b0a90bec9960fe14fad26238b174fd789344e) | 13 | fix(codegen)：generate 不再改写已分配的伴生 Kind，换号走 roost id reassign | 检查重复生成保号及显式换号路径，双重命名仍有歧义，见 01。 |
| 32 | [b864c7fb6](https://github.com/tjbdwanghaibo/roost-core/commit/b864c7fb681354d051643154df83c15d656cf052) | 4 | fix(nats): 首次连接遇到网络错误时在有限窗口内重试 | 检查临时首连失败、永久配置错误与重试窗口，EOF 后续单独调整。 |
| 33 | [106404330](https://github.com/tjbdwanghaibo/roost-core/commit/1064043302d8b309e3e7029f9500bb4cbef268bd) | 42 | feat(codegen)：实体的 Kind、分类位、Remote 位登记后不能改 | 对照已登记的 Kind、类别、remote 三项及变更拒绝条件。 |
| 34 | [6720db46d](https://github.com/tjbdwanghaibo/roost-core/commit/6720db46db738f789fa1255fde86a1e189d70152) | 21 | feat(codegen)：game 模板的 Player 放进 Player 档，World 放进 World 档 | 核对模板 Player 与 World 类别位和旧工程迁移后的完整 ID。 |
| 35 | [ba5f98a4e](https://github.com/tjbdwanghaibo/roost-core/commit/ba5f98a4e2e90337712fd8d276ab87020649feb6) | 25 | fix(codegen)：实体 Kind 的归属只看清单，常量由编译器在实体包内核对 | 核对清单归属与包内常量断言，旧常量入口在下一笔移除。 |
| 36 | [19e030b7c](https://github.com/tjbdwanghaibo/roost-core/commit/19e030b7c25965f3765671fd18819b607652b6b3) | 101 | refactor(codegen)：实体 Kind 只写在标记的 id= 上，常量由生成器产出 | 对照生成的常量及旧标记报错。旧伴生定义会挡住升级，见 02。 |
| 37 | [5e1771ab8](https://github.com/tjbdwanghaibo/roost-core/commit/5e1771ab8f4a2169726d76457293e0d9c5c519fd) | 1 | docs(room): 明确已发布登录选服与 Jolt 房间接入方案 | 检查选服和 Jolt 接入文档中已发布能力与拟接入部分。 |
| 38 | [dfb0ad463](https://github.com/tjbdwanghaibo/roost-core/commit/dfb0ad463a24fe056883abcb801cd562c64333b9) | 3 | docs(relay): 记录无增量实测与可选房间时钟的混用边界 | 对照普通帧、输入时钟和无增量样本，分开看带宽和语义。 |
| 39 | [4e5cad6c7](https://github.com/tjbdwanghaibo/roost-core/commit/4e5cad6c70077885fd8775a86c4319948034e03d) | 15 | feat(codegen)：roost id rename / release，实体身份清单不再靠手改维护 | 核对改名、释放和退役。正常改名保号，按文件名误放见 03。 |
| 40 | [3c1ba2bb8](https://github.com/tjbdwanghaibo/roost-core/commit/3c1ba2bb8683476ac4830963b1c91a7cae6160c4) | 60 | feat(relay): 为普通房和 DL1 session 增加可选 30/60 Hz 输入时钟 | 追踪第一条历史线的 FC1 普通房与联合房行为，核对时钟与恢复顺序。 |
| 41 | [7d5bd248e](https://github.com/tjbdwanghaibo/roost-core/commit/7d5bd248ee7acd23e11d22c397be99431d892251) | 5 | docs(fps): 精简大地图权威判定与 60/30 Hz 评估，区分 Trace 和刚体求解 | 区分线路检测与物理求解，未外推大地图容量。 |
| 42 | [f1cfcb5c2](https://github.com/tjbdwanghaibo/roost-core/commit/f1cfcb5c2ffde3fa184b843868379443865d2ba6) | 60 | feat(relay): 为普通房和 DL1 session 增加可选 30/60 Hz 输入时钟 | 比对两条历史线的 service/relay 与 client/relay，无目录差异，保留独立提交记录。 |
| 43 | [ba59ca95e](https://github.com/tjbdwanghaibo/roost-core/commit/ba59ca95e895f53120354c2c4e417c24e7358386) | 30 | feat(fps): 新增单区权威房、按席分档复制与 80 席 TCP 验收 | 核对权威步进、分席复制及回环测试边界，未重做 80 席性能测量。 |
| 44 | [543fe0fd2](https://github.com/tjbdwanghaibo/roost-core/commit/543fe0fd254938438616d0fe20db23d703833025) | 8 | feat(core): extract fixed-step clock and drive FPS owner through tick callbacks | 检查固定步长抽取及回调驱动，fixedstep 和 fpsroom 包通过。 |
| 45 | [e8a2f14a6](https://github.com/tjbdwanghaibo/roost-core/commit/e8a2f14a6bcbba3d1a0e2070cd749bb29215efda) | 141 | Merge latest origin/main and retain Relay clock semantics and benchmark reference | 双亲比对合并结果，检查时钟实现及性能文档引用，避免漏读侧支。 |
| 46 | [7af818553](https://github.com/tjbdwanghaibo/roost-core/commit/7af818553e16abd7cc61df8b03a07a190ab6f914) | 2 | feat(bus): classify ordered push sequences and detect a missing tail | 核对零序号、重复、缺口与尾部超时，更新广告不延长同一缺口期限。 |
| 47 | [857a07694](https://github.com/tjbdwanghaibo/roost-core/commit/857a07694fff6852cf2d4dc638cf4327dca05a46) | 3 | fix(nats): expose bounded subscription overflow without losing driver cause | 核对有界订阅错误归类和底层错误保留，句柄重建见 ce84ece3c。 |
| 48 | [c2536666a](https://github.com/tjbdwanghaibo/roost-core/commit/c2536666a8acc8bbd58d278b04551e377a51e6c5) | 19 | feat(protocol): generate session-route declarations and wire codecs | 检查会话路由声明、标记与编解码，协议生成和 sessroute 测试通过。 |
| 49 | [4a531e697](https://github.com/tjbdwanghaibo/roost-core/commit/4a531e69799d51fbe3b6261d0dc372a33b7b671d) | 25 | feat(gate): deliver ordered game pushes and recover individual session routes | 复核 Gate 路由身份、单路恢复、过期下行与断线处理。 |
| 50 | [865434d3f](https://github.com/tjbdwanghaibo/roost-core/commit/865434d3f9bbf98abeba4d4066e87e26d3a92a85) | 15 | feat(navasset): validate static navigation assets and query walkable routes | 静态导航载入、分层定位、跨边路径和不可达检查，navasset 测试通过。 |
| 51 | [2b5ec172d](https://github.com/tjbdwanghaibo/roost-core/commit/2b5ec172d0741c85fa26c605011d6f08364bd560) | 18 | feat(relay): manage private room lifecycles through lobby and relay | 核对私有房开关、名单、续入和结束，真实托管生命周期通过。 |
| 52 | [bca3cdcec](https://github.com/tjbdwanghaibo/roost-core/commit/bca3cdcecd3ed5706451d5f0e57ca9d7aaf9f188) | 51 | feat(navigation): add bounded runtime routing and reproducible Recast tile rebakes | 检查快照固定、并发发布及重烘焙冲突。原生 Recast 与 Go 集成通过。 |
| 53 | [6b99e5c0e](https://github.com/tjbdwanghaibo/roost-core/commit/6b99e5c0e1c54d81850ca46b423e4c4331a6e915) | 48 | feat(fps): add authoritative movement, combat and navigation-aware NPCs | 核查移动输入结果、动态地图、导航与复制更新，fpsarena、fpsnpc、fpsrep 通过。 |
| 54 | [7fe649cec](https://github.com/tjbdwanghaibo/roost-core/commit/7fe649cec852282664294ea6e7bd808513204694) | 3 | test(fps): share a minimal Crosscourt source and placement fixture | 检查 Crosscourt 的源几何与放置数据引用，区分夹具与生产地图。 |
| 55 | [27d42990c](https://github.com/tjbdwanghaibo/roost-core/commit/27d42990c6f591a7055fa7d0dae5bf8810267f3b) | 51 | feat(fpsroom): host managed authority worlds with bounded seat and I/O lifecycles | 检查托管世界、席位换代和容量归还，managed 与生成房间测试通过。 |
| 56 | [fca7ab5b4](https://github.com/tjbdwanghaibo/roost-core/commit/fca7ab5b453c612cb9041468f06a02cd9e9dc7a5) | 27 | feat(fpsroute): connect session clients to bounded owner and Gate routes | 复核绑定身份、容量信用和拒绝路径。预发送失败的归还见 84c7e936d。 |
| 57 | [9c94d4dcd](https://github.com/tjbdwanghaibo/roost-core/commit/9c94d4dcdef4e413e681d00453c49d41354b64f2) | 13 | feat(physicsroom): expose bounded play sessions and binding-scoped player routes | 检查玩法席位唯一性、超时清扫及未确认帧冻结，physicsroom 包通过。 |
| 58 | [f248372f5](https://github.com/tjbdwanghaibo/roost-core/commit/f248372f5d9798c100a7c9ed8e5e9a74b7246f6b) | 15 | feat(roomrun): bind lobby, physics and FPS backends to room lifecycles | 追踪后端计划、开局回执、访问和结束，roomrun 包通过。 |
| 59 | [db923c153](https://github.com/tjbdwanghaibo/roost-core/commit/db923c153dfe2c99ce60d997009b67e16d595356) | 45 | feat(room): generate version-compatible room seats, inbox and reconnectable rounds | 核对踢人屏障、邀请、准备和冻结名单二次检查，生成工程 room 验收 44/44。 |
| 60 | [d3919ed4c](https://github.com/tjbdwanghaibo/roost-core/commit/d3919ed4cf804d825922f9369ceab39d65ee748c) | 10 | test(room): exercise generated rounds against real Relay, PhysX and Jolt backends | 查看生成房间与三个后端的验收断言，原生物理后端未运行。 |
| 61 | [2e29ba0ef](https://github.com/tjbdwanghaibo/roost-core/commit/2e29ba0efeb1333b24e76bbf89fbd2439fe42e47) | 35 | test(fpsgatebench): ship reproducible shared-node loads with portable fixture inputs | 检查同机压测夹具来源与统计窗口，fpsgatebench 包通过，未跑负载矩阵。 |
| 62 | [5cf6f2d7a](https://github.com/tjbdwanghaibo/roost-core/commit/5cf6f2d7ab21850ca91b10a79fe6d11f854dab92) | 11 | feat(unitynav): export baked navigation and build geometry from Unity scenes | 静态检查 Unity 导出几何范围、三角索引及区域成本，未启动 Editor。 |
| 63 | [51809d373](https://github.com/tjbdwanghaibo/roost-core/commit/51809d373f5b1be940b9b6a14abb9721901cfd00) | 4 | feat(jolt): remove bodies and incident constraints without resetting the world | 静态核对移除关联约束、移出世界与销毁顺序，未链接原生 Jolt。 |
| 64 | [402b4fa7d](https://github.com/tjbdwanghaibo/roost-core/commit/402b4fa7dd21df6f66e03355476b15b287e69ce3) | 1 | feat(dungeon): remove bodies from a live instance and its sampled frame | 核对运行时删除和采样帧同步，dungeon 测试通过。 |
| 65 | [8582a36b6](https://github.com/tjbdwanghaibo/roost-core/commit/8582a36b6ffa652a361a56b738c99f48b577187d) | 2 | docs(moba): archive ten-seat DS Gate comparison data | 核查归档的场景与指标定义，同口径复跑入口见 a21ca687f。 |
| 66 | [6d1d19f53](https://github.com/tjbdwanghaibo/roost-core/commit/6d1d19f5367dc51fb4bca5aff51533d39badf58e) | 8 | docs：整理近期新增的导航烘焙、FPS 房间、Relay 时钟与参考边界文档 | 对照导航、时钟和 FPS 文档引用及验证范围。 |
| 67 | [b847f4b9c](https://github.com/tjbdwanghaibo/roost-core/commit/b847f4b9cdbe530948adecc9cd7bdab69daa7e1a) | 27 | chore(codegen)：配置声明快照补上 FC1 帧策略与托管房开关 | 检查配置声明快照的帧策略和托管开关，结合生成配置测试。 |
| 68 | [75b9b351a](https://github.com/tjbdwanghaibo/roost-core/commit/75b9b351a5923fb1f089d843d0685e2fcf03088c) | 2 | test：scripts 下的压测命令可以链接驱动，fpsroute 进故障矩阵 | 检查压测工具依赖例外与 fpsroute 集成入口，未执行全套故障注入。 |
| 69 | [f5c4231ff](https://github.com/tjbdwanghaibo/roost-core/commit/f5c4231ffe7e094836b4324520b609f6ae4b3351) | 4 | fix(tools/navrecast)：Recast 源码移出 vendor 目录，模块使用者也能构建 | 检查 third_party 路径与编译清单，本地原生构建和协议测试通过。 |
| 70 | [990fc1f1e](https://github.com/tjbdwanghaibo/roost-core/commit/990fc1f1ee3ed9f44b9f84c034ea8784244b16bb) | 4 | docs(relay)：补齐房间时钟、托管房和短头的接入说明 | 核对短头、时钟与托管房的选择及兼容条件。 |
| 71 | [dffd79497](https://github.com/tjbdwanghaibo/roost-core/commit/dffd794971ca9eef32ffbbe9980ebdbeaca37260) | 12 | docs(gateway)：单向有序下行、会话路由、物理玩法房和 room 模块按现状补齐 | 核对有序下行、会话路由和业务房间的职责及恢复顺序。 |
| 72 | [d78eec9f4](https://github.com/tjbdwanghaibo/roost-core/commit/d78eec9f419859f39fde87694335682af6c08979) | 6 | fix(gate)：正式 Gate 能启用 FPS reserved 容量档，fpsroute 拒绝连接时说明原因 | 实跑正式 Gate 的 reserved 轮次和容量错误码，含重复使用。 |
| 73 | [dee5396a0](https://github.com/tjbdwanghaibo/roost-core/commit/dee5396a0d695b4d9585a98b11797055004312a5) | 8 | docs(fps)：fpsroute 使用前提、managed 默认值、fpsnpc 说明，FPS 能力口径对齐 | 对照托管默认值、路由启用前提与 NPC 示例的范围。 |
| 74 | [6bf77c41c](https://github.com/tjbdwanghaibo/roost-core/commit/6bf77c41c25503d24ada6753fc75fe24d36b3ed3) | 7 | fix(accountctl)：population -mode live 在 NATS 不可达时按时结束，在线数报未知 | 核对 live 查询通过上下文停止等待，首连后台重试与进程退出分开处理。 |
| 75 | [72d5989d5](https://github.com/tjbdwanghaibo/roost-core/commit/72d5989d5dcfe75a3597650373d346b943eddc07) | 7 | docs(account)：区服记录在 etcd、开服日的读法、NATS 首连与订阅丢弃按现状写清 | 检查卡片持久化、租约、开服日和订阅溢出文档，重建行为以后续为准。 |
| 76 | [a5493fcb2](https://github.com/tjbdwanghaibo/roost-core/commit/a5493fcb207c41078e7b0f28a3eddd51d2ecfc4f) | 14 | fix(navtool, dungeon)：edit 查不到路线返回 3，运行期删刚体补测试并收紧失败处理 | 核查无路返回码与删除失败的处理，navtool、dungeon 测试通过。 |
| 77 | [cf28c0312](https://github.com/tjbdwanghaibo/roost-core/commit/cf28c03126cd16da34688232c0be584674fbaf6b) | 7 | docs(navigation)：navbake、unitynav 说明，navtool 用法与运行期删刚体 | 对照烘焙工具、编辑器导出和运行时移除说明。 |
| 78 | [0037e285f](https://github.com/tjbdwanghaibo/roost-core/commit/0037e285f25809cdcbff2ed7035523ce4461826d) | 2 | docs(changelog)：记录 v1.63.0 之后的区服、Relay、Gate、房间、FPS 与导航变更，限制页按 v1.64.0 更新 | 检查版本变更与限制，重点对照升级承诺和 02 的实测差异。 |
| 79 | [84c7e936d](https://github.com/tjbdwanghaibo/roost-core/commit/84c7e936d058b982d8cb64d23fa31bdc22560701) | 4 | fix(fpsroute)：Publish 在写进 NATS 缓冲前就失败时归还容量信用 | 核查确定未发出的错误才返还信用，fpsroute 容量拒绝用例通过。 |
| 80 | [9e40eb5d5](https://github.com/tjbdwanghaibo/roost-core/commit/9e40eb5d5feedfb9989994c5cc0cfb8399d5e4fb) | 3 | fix(nats)：首连遇到对端握手前关闭（EOF）时也在窗口内重试 | 比对握手前 EOF 与永久失败，核对有界首连重试条件。 |
| 81 | [dd4464ae3](https://github.com/tjbdwanghaibo/roost-core/commit/dd4464ae359ba7bc02e5d1adfa46615229b88976) | 2 | fix(codegen)：登记实体身份时 remote=Managed 与生成器一样算托管 | 检查 remote=Managed 在登记与生成中的归类一致性。 |
| 82 | [27457a961](https://github.com/tjbdwanghaibo/roost-core/commit/27457a9618551676d512719fe9e98a5ed6bccf2a) | 4 | fix(gateway)：FPS 写预算按安装时的席位记账，不读续期会改写的授权 | 检查写预算持有安装时的席位，避免依赖续期时改写的授权。 |
| 83 | [f43df9774](https://github.com/tjbdwanghaibo/roost-core/commit/f43df97742101ff0a945c96215052c692f658d67) | 2 | fix(client/relay)：FC1 等全量时显式重新同步与 Key 唤醒撞车，不再自断连接 | 核对等全量期间 Key 唤醒与显式重同步交错，Go Relay 客户端测试通过。 |
| 84 | [28a18bc8a](https://github.com/tjbdwanghaibo/roost-core/commit/28a18bc8a1f9b89c3231ab780d86751d638224eb) | 2 | docs(relay)：写明 FC1 全房队列额度占满时健康成员也会被断开 | 发布时已有全房满额可能误断的限制，后续修复的并发缺口见 05。 |
| 85 | [c7f34dfca](https://github.com/tjbdwanghaibo/roost-core/commit/c7f34dfcafded0a6ba277de8965d219d364bbe31) | 1 | docs(changelog)：NATS 首连重试条目补上对端握手前关闭的情况 | 对照发布说明和握手前 EOF 重试条件。 |
| 86 | [d876b7970](https://github.com/tjbdwanghaibo/roost-core/commit/d876b7970f19d511db4b02abe9e0905faeeaf3d5) | 1 | test(codegen)：portal 模块测试里 login 场景数跟着改成 41 | 核对 login 联动验收数量，带账号服务和纯大厅 Portal 的生成测试均通过。 |
| 87 | [d8d54b3db](https://github.com/tjbdwanghaibo/roost-core/commit/d8d54b3db1ef171b7cd26d6288424b6ac5e881df) | 3 | release: v1.64.0 | 核对发布记录、兼容工作流及标签指向。该版本已复现 01～03。 |

## v1.64.0 之后至 main

| 序号 | 提交 | 文件数 | 提交标题 | 审查重点与结论 |
|---:|---|---:|---|---|
| 88 | [547679bdb](https://github.com/tjbdwanghaibo/roost-core/commit/547679bdbd8e1f19a67590b14220e92e64981606) | 3 | chore(codegen)：生成物最低 core 提到 v1.64.0 | 最低 core 与工作流同步为 v1.64.0，最低版本保护用例通过。 |
| 89 | [62a835c5d](https://github.com/tjbdwanghaibo/roost-core/commit/62a835c5d22044d465cc1b24baf640878d5652aa) | 8 | fix(relay)：FC1 全房下行额度占满时断开积压最多的成员 | 静态满额用例通过。写线程在挑选期间归还额度仍会误断，见 05。 |
| 90 | [ce84ece3c](https://github.com/tjbdwanghaibo/roost-core/commit/ce84ece3c2cf6fb0097131c642d6c7b3c27e5440) | 5 | fix(nats)：ForInbox 回信订阅溢出后按前缀重建 | 真实 NATS 验证旧句柄失败、同前缀重建及等待者隔离，重复五轮。 |
| 91 | [a21ca687f](https://github.com/tjbdwanghaibo/roost-core/commit/a21ca687ff9f4f8bd4ddaaeab306bc8cb2b073b8) | 16 | test(moba)：MOBA DS 经独立 Gate 的十席复测可以在本仓复跑 | 独立 Gate 和直连两场景各十席，收发、重入和对照脚本通过。 |
| 92 | [2b70377ae](https://github.com/tjbdwanghaibo/roost-core/commit/2b70377ae09ca6132605567aef0abc84feed6e3e) | 54 | feat(battlereport)：战报分页回放，自走棋与卡牌 RPG 夹具产出终局战报 | 两个生成工程、报告与 JS 播放器正常样本通过，大整数问题见 04。 |
| 93 | [34af58f4c](https://github.com/tjbdwanghaibo/roost-core/commit/34af58f4c05842dbc2b1598f00702ce6248929e1) | 26 | feat(jolt)：龙场作为 physicsroom 玩法联机运行，补业务 Room 冷恢复验收 | 检查龙场席位与玩法适配，dungeon-host 包通过，未实跑 Mongo 冷恢复。 |
| 94 | [2d708c666](https://github.com/tjbdwanghaibo/roost-core/commit/2d708c6664a1684c75255dea7d80a7c83235b20d) | 2 | docs：能力总表补 FPS 房、fpsroute 与玩法房间，Gate Dual 写明 MOBA 推荐入口 | 核对能力表与 Gate Dual 接入说明，区分单机 MOBA 对照与线上性能。 |
