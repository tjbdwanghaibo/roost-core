# 单房五席 Go/Jolt 权威宿主

供同机 Unity Editor / 原生播放器验证。输入是 `dragon-drill` 同格式的**动作烘焙包**和**初始场景**，不是离线演算的结果。宿主不会读取 trace、渲染网格或贴图。启动时先建好真实 Jolt 世界，再开始监听；无 SDK、坏部位映射或物理步失败时返回错误，没有回放或 Go 物理替代。

## 从仓库根目录启动

需要 Go、cgo 和 `scripts/jolt/build-native.sh` 构建的库。已有库只需 `source` 其 `env.sh`，无须重新下载或编译 SDK。

```bash
source /absolute/path/to/jolt-build/env.sh
S=scripts/jolt/testdata/dragon
go run -tags=jolt ./scripts/jolt/dungeon-host \
  -clip "$S/TailSweep.battle.json" -scene "$S/encounter.json" -listen 127.0.0.1:7777
```

FBX 中的动画栈名是 `Dragon`；`sourceSHA256` 对应 `Dragon@TailSweep.fbx`，不是基模或 `.battle.json` 的哈希。GLB 提取的同一招式名为 `TailSweep`。客户端按 `/v1/info` 的 `packageSHA256` 与本地 `.battle.json` **原始字节**的 SHA-256 核对所选包，不要先解析或重排 JSON。即使源文件相同，修改映射、窗口或采样率后也不能混用。任意输入包的来源是离线提取环节的责任，运行时不会重读源 FBX 来证明来源。源文件、映射、提取及离线双场对照见[资产说明](../testdata/dragon/README.md)。

`-listen` 只接收字面回环 IP 和数字端口；可以用 `[::1]:7777` 或 `127.0.0.1:0`（实际端口在标准输出）。客户端也请使用数字回环地址；不开放浏览器跨域访问。Ctrl+C / SIGTERM 停止监听并释放原生后端。

## 固定接口

POST 使用 `Content-Type: application/json`。成功状态均为 HTTP 200。坐标是右手 Y-up 米，四元数是 xyzw，**不是 Unity 的左手坐标**；转换在客户端完成。`hz` 是物理频率而非动画烘焙频率。

| 请求 | 请求体 | 成功返回 |
| --- | --- | --- |
| `GET /v1/info` | — | `{clip,sourceSHA256,packageSHA256,hz,duration,parts:[{id,bone,radius}],pillar:{center,halfExtents}}` |
| `POST /v1/join` | `{}` | `{id,token}` |
| `POST /v1/input` | `{token,sequence,x,z,attack}` | `{"ok":true}` |
| `GET /v1/frame?token=…` | — | `{tick,clipTime,bossHP,players:[{id,hp,p}],parts:[{id,p,q}],contact}` |
| `POST /v1/leave` | `{token}` | `{"ok":true}` |

`p`、`center`、`halfExtents` 为三元素数组，`q` 为四元素数组。席位 `id` 是场景里写的角色 ID，正的 64 位整数，按 JSON 整数原样收发；客户端要用 64 位整数类型接。过期令牌 401；满席、结算后加入或重复/落后序号 409；坏输入 400；不支持的内容类型 415。服务端不记录 URL 或令牌。轮询较快时可多次读到同一帧；同一房间运行中 `tick` 不回退。

## 操作和结算

- 五个 `scene.players` 是创建 Dungeon 时冻结的**席位**，并非预先在线的五个人。首次加入占用空席并开始计时，未占席者不显示、不受伤、不攻击。令牌只绑定一个席位，`sequence` 是该次加入的非负严格递增整数。中途离席后可补位，沿用该席 HP、位置、冷却；退出不能回血。两分钟无身份请求回收席位。
- 移动输入为单位圆内的 `(x,z)`，保留摇杆力度；服务器以 4 m/s 上限在固定高度移动球形代理并阻挡穿柱。没有新输入约 350 ms 即停止。角色代理**不是** Jolt 动态角色，玩家之间不互相推挤。
- `attack:true` 是请求一次近身范围攻击；同 tick 合并，挥空也消耗 450 ms 冷却。需要连击时持续发新序号的意图，不发送命中部位或伤害值。服务器检验玩家球面到任一 Boss 部位球面的距离是否不超过 2 m，并检查球心间是否被柱遮挡。每次最多扣 Boss 10 HP。试玩时 5 号可从出生点向胸口靠近，2、3 号可以在尾部配合攻击；1 号躲在柱后，也不能隔柱出手。
- 每个固定步只推进一个 Dungeon 和一次真实 Jolt Step。零重力；一根 kinematic 尾根跟随采样目标，动态尾球之间用中点约束，质心受带力上限的位置/速度反馈。`parts` 包含完整部位列表：全尾链的 `p/q` 是 Jolt 实测姿态，非尾部是同一 `clipTime` 的烘焙姿态。`contact` 是本步任一动态尾节与柱的原生接触，不是永久标志或距离猜测。
- 正播一次启动一次 `battleasset.Strike`。在有效窗内用动态尾球和已入场角色球的步首/步末实际位置进行相对运动扫掠，多尾节重合或连续多步接触也只扣同席 12 HP。尾伤先于本步玩家攻击。播完倒播回位，回位段不发伤害；下一次正播重开去重账本。`clipTime` 因此可下降，不应用它取代 `tick` 排序。
- Boss 与各席初始均为 100 HP。`bossHP==0` 胜；仍在场的所有人 `hp==0` 且 Boss 存活则败。保留最后一帧直到离开。最后一席离开/超时即关闭世界；下一次加入创建新代际、从头开始。该阶段无结算存档、战利品或跨场景转移。

## 验证

```bash
# 从仓库根，已 source 同一 SDK env.sh
# 使用仓内真实 FBX、对应动作包及五席标定场景。
go test -race -count=1 -tags=jolt ./scripts/jolt/dungeon-host/...
# 另测无后端分支：不能创建宿主。
CGO_ENABLED=0 go test -count=1 ./scripts/jolt/dungeon-host/...
```

`TestDragonFixtureLiveHTTP` 启动真 TCP 回环服务，五个独立 HTTP transport 和令牌读同房递增 tick，第六个加入被拒。检查 `/info` 中的两项哈希分别匹配源 FBX 和实际动作包文件、柱接触、尾尖与动画目标的实测偏移，以及第一扫的席位 HP `[100,88,88,100,100]`；再用普通输入移动并合击，检查五端均能读到胜利和离开后世界已释放。可用三个绝对路径环境变量 `DRAGON_SOURCE`、`DRAGON_CLIP`、`DRAGON_SCENE` 将该测试切到同一真龙的 GLB 对照。机械夹具另测非尾部受击、团灭、重新入场、后端失败、冷却和去重。

这是**本地权威回路验证**，不是五个 Unity 进程、外网联机、弱网回滚或容量测试。HTTP 直接读取最新完整帧，不保证慢客户端采到每一个接触瞬间；客户端需自行处理展示插值。固定 dt 的时钟遇到宿主负载会变慢，不保证每秒墙钟帧数。尾部球链不是整只龙的布料、全身 ragdoll 或精确网格碰撞；角色的球代理也不是完整控制器。
