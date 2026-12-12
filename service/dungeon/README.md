# dungeon：进程内权威副本

一个 `Manager` 管理多个互相隔离的 Jolt 世界。它没有网络端点、持久层或后台时钟，不改用 PhysX，也不替代现有的 `service/physicsroom` 或持久化副本玩法。宿主负责准入、组织输入、调度 tick，服务负责原生世界和已发布帧。

需要经 Game/Gate 接入时，使用[共用 Rooms 的 Jolt 适配](../../docs/services/jolt-rooms.md)。网络身份与房间寿命归 owner；此包仍然只管进程内的 Jolt 世界。

## 最小接入：五人队与一根可驱动的方柱

以下为函数体片段（导入本包为 `dungeon` 以及 `infra/physics/jolt`，所在函数返回 `error`）：

```go
cfg := dungeon.DefaultConfig()
cfg.MaxMembers = 5 // 此玩法队伍上限，不是服务全局常数
cfg.Workers = 0   // 在步进线程执行原生任务
m, err := dungeon.New(cfg)
if err != nil { return err }
defer m.Shutdown()

r, err := m.CreateDungeon(dungeon.Spec{
    ID: "party-42", Members: []int64{101, 102, 103, 104, 105},
    Bodies: []jolt.Body{{ID: 10, Motion: jolt.Kinematic, Shape: jolt.Box,
        Size: jolt.Vec3{.5, 2, .5}, Pose: jolt.Pose{Position: jolt.Vec3{0, 2, 0}}}},
})
if err != nil { return err }
f, err := m.Tick(r, dungeon.Hooks{
    Before: func(info dungeon.TickInfo, previous dungeon.Frame) ([]dungeon.Drive, error) {
        target := previous.Poses[10]
        target.Position[1] += 0.5 * info.DT // 0.5 m/s
        return []dungeon.Drive{{ID: 10, Target: target}}, nil
    },
})
if err != nil { return err }
_ = f.Poses[10] // Step 后读回的实际姿态，不是传入的 target
return m.Destroy(r)
```

单位为米、秒、千克；四元数顺序 `(x,y,z,w)`，输入全零表示单位姿态。Box 的 `Size` 为三个半尺寸；示例方柱高 4 m。队伍名单在创建时冻结，成员 ID 不是刚体 ID，不隐式创建玩家刚体。信任边界在宿主；`Ref` 不是玩家持有的授权令牌。

## tick、采样和失败

1. 建世界后按声明顺序添加 **全部**刚体，再用 `Spec.Points` 建立原生点约束（锚点为世界坐标，两端至少一个 Dynamic）。建场帧 `Tick=0` 从原生逐体取姿态；尚未 Step，`Contacts` 为空。创建或初始采样失败时整世界关闭，ID 和容量立即归还。
2. 宿主每调一次 `Tick(ref, hooks)`，该实例推进**一个**固定 `TickInterval`。不按空闲时间隐式追帧，无自动 ticker。同实例所有操作串行；不同实例可并行。宿主若在墙钟定时器上运行，应把积压处理、输入排序与补步预算留在宿主层。
3. `Before(info, prev)` 计算运动学目标；`Forces(info, prev)` 计算动态刚体的有限力。两者看到同一个已发布 tick 的独立数据副本。服务先检查完整两批命令，再依次执行 `MoveKinematic`、`AddForce`、`Step(info.DT)`。每刚体每步最多一条对应命令；力作用于质心，每轴在 ±1e6 N 内，下一步需要重新施力。运动学目标不是碰撞可阻挡的控制；要能被柱挡住的部件应使用 Dynamic，并由宿主计算限幅后的跟随力。要主动刹停一个 Kinematic，请指定它当前的姿态。
4. Step 后逐体调用 `World.Pose`，逐个 `Spec.ContactPairs` 调用 `World.InContact`，然后 `After(next)`。`Frame.Contacts[Pair{A:a,B:b}]` 的键按声明方向，`false` 代表该步无接触；未声明的键不存在，可用 `hit, sampled := f.Contacts[pair]` 区分。接触是 SDK 对上一步的离散结果，不是扫掠检测或历史命中。只有完整采样且 After 成功后才发布帧。
5. 钩子在实例锁内同步运行。**不要从钩子回调 Manager（包括 `RemoveBodies`）、阻塞等待另一条执行链、或异步修改交回的命令。** 不提供原生指针，禁止世界引用逃逸。公开帧（含名单、姿态和接触 map）都是独立副本，可以保留或修改。After 若提交到外部系统，提交一致性/幂等由宿主负责。
6. 钩子错误、panic、非法命令、原生驱动/步进/采样错误都只停止当前实例：关闭原生世界，`Tick` 返回可用 `errors.Is(err, ErrStopped)` 识别的错误且不重试，不发布半帧。`Snapshot` 此时返回**最后成功帧和错误**；停止的实例仍占名称与管理名额，显式 `Destroy` 后可重新创建。不承诺回滚物理或外部效果。

## 运行期移除刚体

`RemoveBodies(ref, ids)` 在两次 `Tick` 之间永久删除一组刚体。一起删掉的还有：以它们为端点的点约束、含有它们的 `ContactPairs`，以及最近发布帧里它们的姿态和接触键。本服务不提供运行期添加刚体。

| 情况 | 结果 |
|---|---|
| 任一 ID 不存在（含已删除）、列表内重复，或列表比现有刚体还长 | 返回 `ErrInvalid`。整批先校验，世界和已发布帧都不变 |
| 空列表 | 什么也不做，返回 `nil` |
| 成功 | 不推进时钟。`Snapshot` 仍是同一 tick，只少了被删的键；下一次 `Tick` 从下一步继续，存活刚体的姿态和速度不受删除影响 |
| 校验通过后原生世界仍报错 | 世界可能已部分改动，按 tick 失败处理：关闭世界，返回可用 `errors.Is(err, ErrStopped)` 识别的错误；`Snapshot` 返回最后成功帧和该错误 |
| 旧句柄 / `Shutdown` 之后 / 已停止的实例 | `ErrStale` / `ErrClosed` / 停止时的错误 |

删除后再对这些 ID 下 `Drive` 或 `Force` 属于非法命令，会按第 6 条停止实例。

**只能在两次 Step 之间、从钩子外调用。** `RemoveBodies` 和 `Tick` 共用实例执行锁，而 `Tick` 持锁同步运行钩子；在 `Before`、`Forces` 或 `After` 里调用会等待自己持有的锁，永久阻塞。要在某一步之后删，就在 `Tick` 返回后由宿主调用。

## 生命周期与边界

| 操作 | 契约 |
|---|---|
| `New(cfg)` | 仅校验预算；不创建测试世界。没有原生支持时，真正的 `CreateDungeon` 返回 `jolt.ErrUnavailable`，绝不切换算法。 |
| `CreateDungeon(spec)` | 授权前置条件由宿主保证。已存在、创建中或失败待销毁的有效同名请求返回 `ErrExists`，不是取回现有句柄的幂等重试。容量在分配世界前预留。 |
| `Tick / Snapshot / RemoveBodies / Destroy(ref)` | 均校验 ID 与代际。销毁后可复用 ID，但代际不复用（进程级计数，不保留无限 tombstone）。旧句柄或重复销毁得到 `ErrStale`。旧进程的句柄不可恢复或重放。 |
| `Destroy(ref)` | 等待本实例已进入执行锁的工作；先关世界再还名额。不会为了等待本实例而阻塞其他世界的 tick。 |
| `Shutdown()` | 关闭准入，等待在途资源操作并释放所有世界；重复/并发调用安全。与已准入的建场竞速时，建场可能成功，但关闭完成后句柄不可再用。后续有效操作返回 `ErrClosed`。 |

配置范围：`MaxInstances` 1–64、`MaxMembers` 1–1024、`MaxBodies` 1–4096、每世界 `Workers` 0–8，固定 `TickInterval` 1 µs–250 ms（含端点）。重力每轴必须在 ±1e6 m/s² 内。上限是准入预算，不是性能承诺；SDK 另有跨 Manager 的全进程世界/工作线程预算。`ID` 长 1–128 字节；参与者为不同正数。`Points`、`ContactPairs` **各自**最多 `4 × MaxBodies` 个；不接受不存在/相同的接触两端或重复无向接触对。

## 从仓库根目录验证

```sh
CGO_ENABLED=0 go test -count=1 ./service/dungeon        # 含非原生显式拒绝
CGO_ENABLED=1 go test -race -count=1 ./service/dungeon # 并发、生命周期、故障注入；不代表物理正确

# 真实 SDK：先按 scripts/jolt/build-native.sh 的说明准备独立构建目录，再在 Bash 中：
source "$JOLT_BUILD_DIR/env.sh"
go test -race -count=1 -tags=jolt ./service/dungeon
```

`TestNativePartyWorld` 不用替身：两个独立世界中只推进一个，验证运动学柱姿态、真实动态力、点约束跟随、动态球落在静态柱上及 SDK 接触采样。`TestNativeRemoveBodies` 在真实世界里删掉吊点，验证被点约束吊住的球随后下落、时钟连续、被删刚体不再采样。常规单测中的包内 probe 只记录调用、注入故障（`RemoveBodies` 的整批校验、帧裁剪和失败停机都在默认测试里），生产构造器不能使用它。
