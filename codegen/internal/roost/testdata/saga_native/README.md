# saga_native 测试夹具

这个目录是新手工程的“填业务”覆盖层。`TestGeneratedSagaNativeStepsAndEffectConsumer`（`codegen/internal/roost/add_saga_test.go`）先用 `roost add` 生成一个带原生 saga 步骤和 effect 的工程，再把这里的文件按原路径盖进去，最后在真实依赖上跑通。改这里的文件，或者改 `roost add saga -native`、`roost add effect` 生成的骨架时读这篇。

## 运行测试

测试需要两个环境变量指向隔离的 Mongo 和 NATS。没设时测试会跳过，`-short` 下也会跳过。

```sh
export ROOST_DATAENGINE_IT_MONGO_URI=...
export ROOST_DATAENGINE_IT_NATS_URL=...
go test -count=1 -timeout 20m -v -run '^TestGeneratedSagaNativeStepsAndEffectConsumer$' ./codegen/internal/roost
```

`scripts/test-demo-generated.sh` 也会用同样的参数跑它。

## 测试的步骤

1. 新生成一个工程，依次运行 `roost add access / entity / component / dao / handler / saga -native / effect`。
2. 把本目录按原路径覆盖进去。`README.md` 不会被复制。
3. 对 `steps.go`、effect 载荷和消费者骨架做几处小改，见下面“生成文件上的小改”。改法写在测试的 `fillSagaNativeBusiness` 里。
4. 运行 `roost generate`，再在生成的工程里跑 `go build ./...` 和 `go vet ./...`。
5. 跑 `roost doctor`：不能有 FAIL，`saga-steps:gift` 和 `effect-consumer:game/startPlayerLevelUpEffectConsumer` 必须是 OK。
6. 在真实的 Mongo / NATS / DataEngine / Nest 上跑生成工程 `internal/bootstrap` 里的 `TestSagaNativeStepsAndEffectRealDependencies`。

第 1 步里 handler、saga 和 effect 用的命令是：

```sh
roost add handler StartGift --entity Player --component Wallet
roost add handler LevelUp --entity Player --component Wallet
roost add saga Gift -steps debit,credit,audit -native debit,credit -component Wallet
roost add effect player.level_up -consumer game
```

## 目录里的文件

| 路径 | 内容 |
| --- | --- |
| `db/def/player.go` | Player DAO 的字段，写逻辑库 `db=main` |
| `game/components/wallet/wallet_logic.go` | 钱包逻辑 |
| `game/view/component_wallet.go` | 钱包组件的视图接口，handler 通过它调用钱包方法 |
| `game/handler/gift_debit.go`、`gift_debit_compensation.go`、`gift_credit.go`、`gift_credit_compensation.go` | 四个原生步骤 handler：debit、credit 和各自的补偿 |
| `game/handler/start_gift.go` | 发起赠礼的 handler |
| `game/handler/level_up.go` | 升级的 handler，在同一事务里发出 `player.level_up` |
| `internal/service/game/service.go` | 服务的 Init / Shutdown |
| `internal/bootstrap/saga_effect_test.go` | 真实依赖用例 `TestSagaNativeStepsAndEffectRealDependencies` |

## 生成文件上的小改

下面三个文件保持生成的样子，测试只在 TODO 处做替换。

| 文件 | 改动 |
| --- | --- |
| `saga/gift/steps.go` | 依赖里加 `Audit` 集合；状态改成 `From`、`To`、`Amount`；debit 和 credit 的步骤体带上金额；`runAudit` 写一条审计记录 |
| `game/modules/effects/player_level_up.go` | effect 载荷加 `PlayerID` 和 `Level` |
| `internal/service/game/player_level_up_consumer.go` | 消费者把升级通知写进 `level_up_notices` 集合 |

## 真实依赖用例

用例跑三件事：

- 正向：A 送 B 30 金币，debit、credit 两个原生步骤和 audit 这个 Mongo 步骤都完成。
- 补偿：A 送 C 20 金币，C 的钱包将满，credit 拒绝，协调器补偿 debit。
- effect：A 升级，消费者写一条升级通知。

最后核对每件事恰好发生一次：两笔 saga 的终态、三个钱包的余额、audit 记录只有正向那一条、升级通知和回执各一条。

Player DAO 写的是逻辑库 `db=main`。用例通过配置 `dataengine.databases` 把它映射到本次运行唯一的物理库，并核对文档只落在映射后的库里。

## 限制

- 用例要求 Mongo 是副本集（`mongo.require_replica_set: true`），saga 流和 effect 流的副本数设为 3。依赖环境达不到时用例会失败。
- 第 3 步按生成骨架里的原文做替换。生成器改了 `steps.go`、effect 载荷或消费者模板里被替换的那几处，测试会以 `the generated skeleton changed shape` 失败，这时要同步改 `fillSagaNativeBusiness`。
