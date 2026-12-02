# 60 个提交的审核对照

起点为上轮已审的 `108ff00b8`，终点为 `cdc3420aa`。文件数以各提交对第一父提交的差异计数，合并行会包含已在功能分支列出的文件，不累加。功能验证在终点运行。历史发布节点、过程记录和性能数字按对应提交及档案核对。

| 序号 | 提交 | 改动文件数 | 检查与结果 |
| ---: | --- | ---: | --- |
| 1 | [8f454f7c4](https://github.com/tjbdwanghaibo/roost-core/commit/8f454f7c44199890edd8dc9ca91ec07ecf1e6df8) | 3 | 跨区时沿用观察者的离开半径。第一轮三种索引的单区、跨区共 48 步通过，本轮重跑 policy 包。 |
| 2 | [3ea3e9676](https://github.com/tjbdwanghaibo/roost-core/commit/3ea3e9676ae2b809cfd2c3158ad2882722a7d948) | 4 | 独立 Gate 按进图连接释放视野。第一轮同账号双连接关闭、接替顺序对照通过。 |
| 3 | [cdd671eb3](https://github.com/tjbdwanghaibo/roost-core/commit/cdd671eb34f21def619d69a96df11d1837aede5a) | 2 | 核对审核说明与前两项原场景；与仍在线旧连接收帧的历史记录分别登记。 |
| 4 | [69651f36b](https://github.com/tjbdwanghaibo/roost-core/commit/69651f36b99314824aa544f8391ca31d1ecb258d) | 1 | 从该提交核对 v1.60.0 升级说明；后续版本已将历史说明移出发行树。 |
| 5 | [62a0357f7](https://github.com/tjbdwanghaibo/roost-core/commit/62a0357f76430713436d2dd62c98cfb6cd167b7d) | 3 | 核对当时 CLI 最低 core 和 framework-compat minimum 档同时改为 v1.59.0。 |
| 6 | [c82d66554](https://github.com/tjbdwanghaibo/roost-core/commit/c82d66554540beedcb20b8b6b7ab965fc6b00412) | 3 | 核对 v1.60.0 tag、release manifest、CHANGELOG 和 previous-project 变更。 |
| 7 | [f443da56d](https://github.com/tjbdwanghaibo/roost-core/commit/f443da56d13f61b4fa5cabda58f49f0d1629d4c7) | 3 | 最低 core 和 minimum 档同时提到 v1.60.0；第二轮用该标签生成旧 proto 做过升级对照。 |
| 8 | [50896601a](https://github.com/tjbdwanghaibo/roost-core/commit/50896601af2029f1eada928aa57afeb9e704fa28) | 3 | 读取实网旧连接记录。连接被接替后仍然在线的情况有历史收帧证据，本轮未实网重放。 |
| 9 | [f76d33908](https://github.com/tjbdwanghaibo/roost-core/commit/f76d339085e74efefaabc13c6ed3b130d3625e69) | 3 | 核对历史 M 项的条件和完成数。M-16 在该时点仍未完成；本轮未重跑容量。 |
| 10 | [fa564b918](https://github.com/tjbdwanghaibo/roost-core/commit/fa564b9186e565b25d2efae5de6ba7ec6f447ea3) | 6 | 核对读写超时分别设置和终值检查；在最终 main 执行 nest-game 夹具自检。 |
| 11 | [1b12ce0c6](https://github.com/tjbdwanghaibo/roost-core/commit/1b12ce0c6f52ce8770af1fcb70ee04ec1ce54135) | 4 | 核对夹具中的收敛观察与性能档案，更正后的分析是延后订阅的扫描成本。 |
| 12 | [2389bbb39](https://github.com/tjbdwanghaibo/roost-core/commit/2389bbb394d0b69873d78f70b96659b35e596fbd) | 2 | 核对超限 flush 的方案条目与下一提交的搁置记录，本提交没有产品代码。 |
| 13 | [268cafd4d](https://github.com/tjbdwanghaibo/roost-core/commit/268cafd4dc5e9b746ed9598c3a39e2dcca775cbe) | 4 | 确认 CPU profile 与复跑说明入库，此时没有实施上一提交中的候选改动。 |
| 14 | [0ced5d3ef](https://github.com/tjbdwanghaibo/roost-core/commit/0ced5d3ef41410331b103e7383eb8cd29df0ad47) | 1 | 核对四项明确留空的尺度或时长，未将其计为本轮实测。 |
| 15 | [58f47cbe3](https://github.com/tjbdwanghaibo/roost-core/commit/58f47cbe3e5e486d919e6a843252846e2e14355d) | 42 | 重跑 entitysync、policy 和负载夹具自检。旧超限测试的时间依赖见第一、二轮的 RV-03。 |
| 16 | [02315ca9d](https://github.com/tjbdwanghaibo/roost-core/commit/02315ca9d313778ed80fac5cec699e67cf796641) | 153 | 重跑 entity、nest、remoteentity 及 dataengine 包，检查伴生事务与对等组的集成边界。 |
| 17 | [bbc68ebc3](https://github.com/tjbdwanghaibo/roost-core/commit/bbc68ebc32aec525938b5f29f0d27fa1a713fa2d) | 5 | 第二轮真实生成新旧 map 列表 proto 并双向解码，同版 schema 检查能识别导出包装名变化。 |
| 18 | [caf805f3b](https://github.com/tjbdwanghaibo/roost-core/commit/caf805f3be40b4c9a22e3eda83a729e2585a2706) | 7 | 复跑 regionsummary、policy；检查公共区域明细与计数视图。 |
| 19 | [989fdcbaa](https://github.com/tjbdwanghaibo/roost-core/commit/989fdcbaaad672990d5f26904a9cc6ef5be4530b) | 19 | 核对持有量任务查当前背包、历史活动锚点的来源。完整 task+bag 单独对照通过，漏带联动的结果见本轮发现。 |
| 20 | [ab2dde618](https://github.com/tjbdwanghaibo/roost-core/commit/ab2dde61887aa965235cba4dd5f5bc51aea58ab9) | 59 | 检查 unlock 首次事实、reward 数量上界、itemuse 回执与 quota 周期。用全模块生成工程验证本版模板。 |
| 21 | [ff6bea760](https://github.com/tjbdwanghaibo/roost-core/commit/ff6bea760009b3a2cf02a1d5b7f117e931ffef12) | 24 | 复跑 ai 和 ai/decision，核对一次性监听及决策宿主状态，生成工程还覆盖 ai 模块。 |
| 22 | [1a1dcb46d](https://github.com/tjbdwanghaibo/roost-core/commit/1a1dcb46ddecde3f30b11230ab7aad2a349ed939) | 3 | 把模块目录与生成脚本中的模块清单对照，检查新加模块是否进入全量计划。 |
| 23 | [9be9ba707](https://github.com/tjbdwanghaibo/roost-core/commit/9be9ba70785f275362a5f9a5ec6d92fb2258e8ab) | 19 | 用仓内 small 原始包复算 Prepare 重试档案；c4 仅核已有计算结果，缺独立复算所需原始包。 |
| 24 | [0763f7ec7](https://github.com/tjbdwanghaibo/roost-core/commit/0763f7ec7433c61ad3a21cb14571172c500801e7) | 3 | 重跑 nest 包，核对内存事务发布组关系失败后释放同步门的路径。 |
| 25 | [686ec1309](https://github.com/tjbdwanghaibo/roost-core/commit/686ec13097a8e2bb2f9bc54f0cfe4d51c1d07d4a) | 5 | 重跑 entity 和 dataengine/engine，覆盖仅卸载与删除声明的区别。 |
| 26 | [3950c60e6](https://github.com/tjbdwanghaibo/roost-core/commit/3950c60e67a4d2d41f48ce1571656e8d32474a94) | 4 | 核对 owner / registry 对 shared 配对的检查并运行 registry 测试；entityowner 包无独立测试文件。 |
| 27 | [29e6da119](https://github.com/tjbdwanghaibo/roost-core/commit/29e6da119f115d76bc1f374558210f7c01148b67) | 1 | 核对全工程安装循环和清单中的 unlock+profile 桥，正反顺序的结果见本轮模块记录。 |
| 28 | [c4e524a98](https://github.com/tjbdwanghaibo/roost-core/commit/c4e524a98a06c374b4ad3dcf8ff6ad33591a4c11) | 3 | 复跑 regionsummary，检查区域投影失效后 Nearby 的普通 AOI 路径。 |
| 29 | [1b4e47a45](https://github.com/tjbdwanghaibo/roost-core/commit/1b4e47a45ad3428cbf49070291890eeb5b772728) | 7 | 核对 scenespace 的移动发布和 Forget 次序；生成工程整包测试覆盖模块自带的用例。 |
| 30 | [eb8b90ebd](https://github.com/tjbdwanghaibo/roost-core/commit/eb8b90ebdc9d4dce26ea49955625edce4e121ab2) | 6 | 核对 executor 回执投递中的重入保护，生成工程包含 ai 模块回归。 |
| 31 | [531e309a1](https://github.com/tjbdwanghaibo/roost-core/commit/531e309a1b5cfa33a3d797223e07158e9cee9aa8) | 1 | 对照全量计划、登记的桥与 verify 数量。全新工程的双顺序门，与既有工程遗漏联动的结果见本轮报告。 |
| 32 | [d1a1066f1](https://github.com/tjbdwanghaibo/roost-core/commit/d1a1066f1cfeba758f7a67f07d996398a78d33c2) | 4 | 第二轮用真实生成器复验列表包装按元素类型命名；v1.60.0 升级遇导出类型名门禁。 |
| 33 | [9f58e89c7](https://github.com/tjbdwanghaibo/roost-core/commit/9f58e89c7167e26e8cc5df936d940c8e71cf7c7c) | 1 | 核对 CHANGELOG 的伴生、DAO、区域、模块条目与对应功能提交。 |
| 34 | [ca5612a50](https://github.com/tjbdwanghaibo/roost-core/commit/ca5612a503ed87217274b89414b49ec7e4474394) | 1 | 在该版本树核对 v1.61.0 升级说明，并与后续撤回和替代标签对应。 |
| 35 | [949e94dc4](https://github.com/tjbdwanghaibo/roost-core/commit/949e94dc4ecf0eb9f5fb0e20fb8673500bffbb8f) | 2 | 核对 unlock / quota 的测试按 Player Key 选写入；检查完整生成工程的模块验收。 |
| 36 | [90e782d84](https://github.com/tjbdwanghaibo/roost-core/commit/90e782d842fd549b6434c75fd95f3335a4e40b1c) | 2 | 实际生成 MMORPG 与卡牌 RPG，包含新三列的两条任务均进入工程，分别通过 14、17 个业务场景。 |
| 37 | [71e326468](https://github.com/tjbdwanghaibo/roost-core/commit/71e3264683e87fda2750284bb43a7a35885af671) | 3 | 核对 v1.61.0 发布提交与清单，go.mod 后续撤回该版本。当前远端标签状况见本轮日志。 |
| 38 | [b2a5e3fb7](https://github.com/tjbdwanghaibo/roost-core/commit/b2a5e3fb73f7c4f07167069009982b27176b7a1c) | 40 | 核对 go.mod 的 retract 与历史归档脚本的文字清理。当前升级矩阵选 v1.61.1。 |
| 39 | [8f0b6906c](https://github.com/tjbdwanghaibo/roost-core/commit/8f0b6906c51ec4a5120612f2276563828b9ba509) | 2 | 核对 v1.61.1 tag、发布清单和 CHANGELOG 的替代发布记录。 |
| 40 | [8c8d4d18e](https://github.com/tjbdwanghaibo/roost-core/commit/8c8d4d18e67ae86ae0101af01ce4fb4fdeeaff81) | 3 | 核对最低 core 与 minimum 工作流同时切至 v1.61.1。 |
| 41 | [e315d7c5e](https://github.com/tjbdwanghaibo/roost-core/commit/e315d7c5e80eeafe2bdbb123790eeda14c306786) | 80 | 第一轮运行 WorldTBS、示例和回放。撤回后旧修订仍可修改新名单，见 RV-01。 |
| 42 | [264a1ff68](https://github.com/tjbdwanghaibo/roost-core/commit/264a1ff68d696ea513fac9e8b0640f8c3ac43d60) | 1734 | 核对历史文档删除范围、忽略目录、CI 变更和发布说明预检。隔离库有、无本地说明的 dry-run 结果不同。 |
| 43 | [de06ec013](https://github.com/tjbdwanghaibo/roost-core/commit/de06ec013aaba7b7ea40a4e349e6396063a0f7d0) | 13 | 抽查 README、wallet、配置与 WorldTBS 性能四篇的入口和证据范围，现行文档通过锚点检查。 |
| 44 | [12beef8b6](https://github.com/tjbdwanghaibo/roost-core/commit/12beef8b6da11d712e0cabcdc73fa4df55386861) | 75 | 核对模块 README 安装/联动对外说明与 CLI 入口，运行现行文档门；缺联动的实际表现见本轮发现。 |
| 45 | [50dd9bb56](https://github.com/tjbdwanghaibo/roost-core/commit/50dd9bb56c5856cbff2a4ebe832825fbcc20662f) | 96 | 抽查框架手册中 DAO 与同步说明，核对该提交混入的 go.sum 及后续清理。 |
| 46 | [dcdc9b022](https://github.com/tjbdwanghaibo/roost-core/commit/dcdc9b022e84a98a15f8d3813f1e0012b9b9bed7) | 3 | 核对 CellWorld 文档删除的旧限制与已有档案，运行包测试；本轮未对 Block AOI 做容量复测。 |
| 47 | [327e2eac3](https://github.com/tjbdwanghaibo/roost-core/commit/327e2eac37896bc03652f59ca8ed5a8eac9de4c4) | 45 | 核对玩法手册中的 task.csv 与测试数；用同版 CLI、模块和 core 跑 MMORPG、卡牌两条业务纵切。 |
| 48 | [2816f7b11](https://github.com/tjbdwanghaibo/roost-core/commit/2816f7b115df388d7b21ad9bf1f920e9664f821d) | 70 | 核对改动文件类型，抽查 M-16 小样本原始包并离线复算。其它性能数值沿用历史证据。 |
| 49 | [a44761aff](https://github.com/tjbdwanghaibo/roost-core/commit/a44761aff011b18cb4e342a7abf35d022f90552a) | 14 | 运行根包文档门和锚点扫描，核对旧路径清理后的结果。 |
| 50 | [7f8384c93](https://github.com/tjbdwanghaibo/roost-core/commit/7f8384c93a13b292eb118c02bad25f7f1e75f09a) | 69 | 第二轮在生成工程复验声明伴生 Kind 与配置新鲜度两项，见 RV-04、05。本轮重跑实体/Nest/远程实体包。 |
| 51 | [b4f229de4](https://github.com/tjbdwanghaibo/roost-core/commit/b4f229de420165c45912f8f410d6cb892eab3a75) | 70 | 对双亲做 remerge-diff，合并时另行处理的 8 个文件均为文档。合入后的运行时按最终 main 测试。 |
| 52 | [694bf6fd6](https://github.com/tjbdwanghaibo/roost-core/commit/694bf6fd6e051a1644164f7fd06a3e56ccfaf639) | 5 | 实际运行 roost help companion / remoteview，核对声明及使用示例存在。 |
| 53 | [c181e2189](https://github.com/tjbdwanghaibo/roost-core/commit/c181e2189fdfb235eee5cf29e8c08fd00ef2ade7) | 54 | 第一轮运行 Go 物理包、房间和 .NET 查看器测试，RV-02 为旋转容差差异；原生 PhysX 未执行。 |
| 54 | [32e3e95f9](https://github.com/tjbdwanghaibo/roost-core/commit/32e3e95f9f5500dd7695a351a9bdfd85bbafb14b) | 7 | 核对刚体文档指向带宽报告，未重测网络带宽或真实 Unity 渲染。 |
| 55 | [779f30420](https://github.com/tjbdwanghaibo/roost-core/commit/779f304201814b03c66f08b20388097d4144d25a) | 2 | 核对 roost-genre 入口版本、升级违约处理说明及其权威 reference。 |
| 56 | [f5f712302](https://github.com/tjbdwanghaibo/roost-core/commit/f5f7123023379648b2c9382cca38857cae08dd60) | 1 | 核对 CHANGELOG 的文档与 CLI 帮助条目；两条 help 主题均在同版 CLI 上执行。 |
| 57 | [372a44233](https://github.com/tjbdwanghaibo/roost-core/commit/372a44233c64896cde401e666c1cacd22ce52114) | 1 | 核对 go.sum 清理范围，go mod verify 通过。 |
| 58 | [8344c2d92](https://github.com/tjbdwanghaibo/roost-core/commit/8344c2d925c9d7e3c36e05f5408900cea138975b) | 1 | 实跑 TestSyncCommitsGeneratedOrphanDeletion，通过；检查没有 game 目录时的扫描分支。 |
| 59 | [63e7c2120](https://github.com/tjbdwanghaibo/roost-core/commit/63e7c2120174250f0e442fd809331b4c87ddc901) | 3 | 核对 v1.62.0 发布 SHA、release manifest 与上一版本矩阵。 |
| 60 | [cdc3420aa](https://github.com/tjbdwanghaibo/roost-core/commit/cdc3420aa59274deddc82a952c4266e661b2b795) | 3 | 核对当前最低 core、framework-compat 入口和发布标签差异，在此 SHA 运行本轮功能验证。 |
