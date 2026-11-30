# rules

把各功能要给客户端看的规则数据打成一份快照，玩家进入游戏时推送一次，之后可以随时补取。**规则**指客户端显示要用、但不属于某个玩家状态的数，比如体力上限和恢复周期、商店的商品和价格。rules 自己不带任何规则，只提供一个登记点和一条下发通道。

```sh
roost module add rules
```

依赖 enter，安装时会一起装上。还需要 nest Mod 和玩家 TCP 传输。shop、stamina 依赖它，装这两个模块时会把它一起装上，并登记各自的规则。单独装 rules 时没有提供方，快照是空的。

## 用法

### 让自己的功能下发规则

每个功能写一个**提供方**：一个函数，读出这个功能的规则，编码成快照里的一项。下面用 stamina 的写法举例。

1. 在功能自己的协议定义里声明一条只有推送形状的消息，写 `handler=rules`。这是 `protocol/def/stamina_rules.go` 的主体：

   ```go
   type StaminaRulesPush struct {
   	Max              int64 `pb:"1"`
   	HardCap          int64 `pb:"2"`
   	RegenMillis      int64 `pb:"3"`
   	RefillDailyLimit int32 `pb:"4"`
   }

   //roost:protocol group=game handler=rules
   type StaminaRulesProtocol interface {
   	//roost:msg id=<消息号>
   	StaminaRules() StaminaRulesPush
   }
   ```

   `id` 填一个工程里没用过的消息号。运行 `roost generate` 之后，你会得到消息号常量 `msgid.MsgStaminaRules` 和编码器 `pb.MarshalStaminaRulesPush`。

2. 在功能自己的组件包 `game/components/<功能>/` 里加一个文件，在 `init` 里登记提供方。stamina 的这个文件是 `game/components/stamina/stamina_client_rules.go`：

   ```go
   import gamerules "<工程模块路径>/game/components/rules"

   func init() {
   	gamerules.RegisterPlayerRules("stamina", func(owner view.PlayerEntity) (*pb.RulePart, error) {
   		rules := owner.Stamina().(*Component).staminaRules()
   		payload, err := pb.MarshalStaminaRulesPush(&pb.StaminaRulesPush{Max: rules.Max, HardCap: rules.HardCap, RegenMillis: rules.RegenMillis, RefillDailyLimit: rules.RefillDailyLimit})
   		if err != nil {
   			return nil, err
   		}
   		return &pb.RulePart{MessageID: msgid.MsgStaminaRules, Payload: payload}, nil
   	})
   }
   ```

新增功能不用改 `protocol/def/rules.go`、`game/controllers/rules.go` 和 `game/components/rules/rules.go`。

写提供方时注意三点：

- 它在 Player 已经被 Nest 锁住时被调用。只读，不做 I/O。
- 它可以读同一个 Player 上的别的组件。体力上限随等级变化时，就是这样读到等级的。
- 登记只在 `init` 里做，运行期不增删。登记名为空、函数为 nil 或登记名重复，进程启动时会 panic。

### 服务端主动推一次

规则对某个玩家变了，比如升级之后，可以再推一次：

```go
err := controllers.RulesPushNow(ctx, registry, playerID)
```

在 Nest 事务之外调用。它先取玩家传输，再经 Nest 读快照，回到调用方之后才发网络消息。返回的错误记日志就行，客户端可以用 `RulesGet` 补取。

### 客户端处理快照

收到 `RulesNowPush` 后整份替换本地的规则。按每一项的 `MessageID` 找到对应的解码器，不认识的 `MessageID` 忽略。

```go
for _, part := range snapshot.Parts {
    switch part.MessageID {
    case msgid.MsgStaminaRules:
        rule, err := pb.UnmarshalStaminaRulesPush(part.Payload) // Max / RegenMillis 用来推算体力
        if err != nil { return err }
        updateStaminaDisplay(rule)
    case msgid.MsgShopRules:
        rule, err := pb.UnmarshalShopRulesPush(part.Payload) // Goods 已按商品号排序
        if err != nil { return err }
        updateShopDisplay(rule)
    }
}
```

两个 `update` 函数由客户端界面实现。C# 和 C++ 使用同一份生成的 PB 定义。

`Payload` 是给本地解码用的数据，不要把它当成一条业务请求再发给服务器。

下面几种情况，客户端自己发一次 `RulesGet`：进入时没收到推送，从后台恢复，或者等级、配置可能变了。

## 协议

定义在 `protocol/def/rules.go`。

| 协议 | 形状 | 说明 |
| --- | --- | --- |
| `RulesNow` | 推送 `RulesNowPush{Parts}` | 一份完整的规则快照 |
| `RulesGet` | 请求 `RulesGetRequest{}`，应答 `RulesGetResponse{Code, Reason, Rules}` | 补取同一份快照。`Rules` 和推送是同一个结构 |

`Parts` 里每一项是 `RulePart{MessageID, Payload}`，对应一个功能的规则。`Payload` 用 `MessageID` 对应的生成 PB 解码器解开。

读取失败时，`RulesGet` 的应答只带 `Code` 和 `Reason`，不返回半份规则。

## 服务端入口

| 入口 | 位置 | 作用 |
| --- | --- | --- |
| `RegisterPlayerRules(name string, read RuleProvider)` | `game/components/rules/rules.go` | 登记一个提供方 |
| `RuleProvider` | 同上 | 提供方的类型，`func(view.PlayerEntity) (*pb.RulePart, error)` |
| `Player.RulesSnapshot() (*pb.RulesNowPush, error)` | `game/entities/player/rules.go` | 在 Player 锁内调用，按登记名排序依次读各提供方 |
| `handlerRulesRead` | `game/handler/rules_read.go` | Nest handler，只读，没有写入和落库 |
| `sender.NewRulesReadSender(client).Sync_RulesRead(ctx, playerEntityID)` | 生成的 Sender | 经 Nest 调用上面的 handler |
| `Controller.HandleRulesGet` | `game/controllers/rules.go` | `RulesGet` 的端点 |
| `RulesPushNow(ctx, registry, playerID) error` | `game/controllers/rules.go` | 给一名玩家推一次 `RulesNow` |

模块在 `init` 里登记了进入钩子 `gamelogin.OnEntered("rules", …)`。玩家每次成功进入游戏都会调一次 `RulesPushNow`，重连也算。

rules 没有持久字段，没有配置项，没有自己的错误码，也不启动独立服务。

## 快照的一致性

所有提供方在同一条 Nest 消息、同一把 Player 锁、同一份配置快照里读取，所以一份快照内部是一致的。快照里的字节是复制出来的，不随提供方之后的调用变化。

读取要么全部成功，要么整份失败。任何一个提供方返回错误、返回空、`MessageID` 为 0，或者 `MessageID` 和别的提供方重复，都不会下发。

## 和其他模块配合

- 装了 [shop](../shop/README.md)：登记名 `shop`，下发没有下架的商品（`ShopRulesPush`），按商品号升序。
- 装了 [stamina](../stamina/README.md)：登记名 `stamina`，下发上限、硬顶、恢复周期和每日可购次数（`StaminaRulesPush`）。
- [enter](../enter/README.md) 是依赖。rules 用它的进入钩子在进入时推送。
- 业务日和每日重置时刻由 [servertime](../servertime/README.md) 下发，快照里没有。

## 测试

```sh
roost module verify rules
```

用例使用真实的 Nest 引擎和生成的 DAO、PB，提交器和玩家传输是内存替身，不经过真实的 TCP、独立 Gate 和 WAL。

## 限制

- 服务端规则变了不会主动再推，也没有面向所有在线玩家的广播。配置热更后，由客户端发 `RulesGet`，或者由你在知道变化的地方调 `RulesPushNow`。
- 每次下发的都是完整快照，没有按版本的增量。
- 快照没有分页，也不检查条数和字节数，不会被截断。很大的目录请拆成单独的查询协议。
- 进入时的推送失败只记一条日志，不会撤销进入。客户端没收到时要自己发 `RulesGet`。
- 一个提供方出错，整份快照都读不出来。服务端的错误里带 `rules <登记名>:`，按它找到出错的提供方。客户端只收到 `Code` 和 `Reason`。
- 快照只用来显示。购买和消耗按服务端当时的规则结算。客户端拿到快照和随后发起购买是两次请求，中间配置可能已经热更。商店协议没有“期望价格”校验，会按服务端价格成交。
- 快照里没有玩家状态。体力当前值、已购次数这些继续走 Player 的自身同步。
- 只对本进程持有的 Player 有效。推送要求玩家 TCP 传输已经装配，按能力名 `access.player.tcp` 取，取不到时 `RulesPushNow` 返回错误。
- 对没加载的 Player 读规则时，真实运行时 Nest 的实体获取器会不会去存储加载它，测试没有覆盖。测试里用的获取器只认已有实体，这时 `RulesGet` 返回错误码，不创建玩家，也不产生提交。`RulesPushNow` 只对已在本进程上线的玩家调用。
