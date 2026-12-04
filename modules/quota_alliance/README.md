# quota_alliance

给联盟加一份全体成员共享的限次账本，比如“这个联盟每业务周最多做 20 次某件事”。账本放在 [alliance](../alliance/README.md) 服务的权威 `Alliance` 实体上，规则表、组件和方法都复用 [quota](../quota/README.md)。玩法需要按联盟而不是按玩家限次时用它。

```sh
roost module add quota_alliance
```

在 `configs/table/quota.csv` 里写一条 `scope=alliance` 的规则，再运行 `roost generate`。模块自带的规则 2 就是联盟每业务周 20 次：

```csv
id,scope,period,limit
2,alliance,weekly,20
```

## 安装

`roost module add quota_alliance` 会自动带上 `quota` 和 `alliance`，`alliance` 又依赖 `bag`。

也可以先装 `quota` 和 `alliance`，两者顺序不限，最后再加 `quota_alliance`。**只装 `quota` 和 `alliance` 时只有玩家账本，联盟没有额度。** 最后这一步不能省。

安装做的事：

- 给已有的 `alliance` 服务追加 `configdata`，让它读取和 game 同一套 `quota` 表。
- 把 `game/components/quota.Component` 挂到权威 `Alliance` 上。`AllianceDao.QuotaAlliance` 保存账本（`persist,nosync`，落库但不下发客户端），`Alliance.QuotaScope()` 固定返回 `"alliance"`，由生成器交接给 `QuotaBook()`。

模块不新增组件号、协议、RPC 或定时任务。

## 在联盟上扣次数

把玩法操作路由到这个联盟的权威服务。在该联盟的 `rollback=undo` Nest 事务里调用：

```go
a.Quota().Consume(allianceRuleID, amount)
```

同一笔事务里接着完成联盟这边的业务。业务失败就返回错误，扣掉的次数会和其它修改一起退回。

同一联盟的两个成员即使来自不同的 game 进程，也都要路由到同一个联盟的权威服务，扣的才是同一份次数。

方法、错误码、换期、热更 `limit` 和时钟回拨的处理都和 quota 相同，见 [quota](../quota/README.md) 的“配置表”“换期和改表”“错误”几节。

## 玩法入口要自己做的事

本模块不提供通用的扣费 RPC。下面这些由具体玩法的入口负责：

- 检查权限和成员资格。
- Remote 路由和所有权校验。
- 请求防重。`Consume` 不判重，重发的请求要靠玩法在同一笔事务里记的回执挡住。

## 测试

在生成的工程里运行：

```sh
roost module verify quota_alliance
```

用例使用真实生成的 `Alliance` 实体、DAO 和 Nest，Remote 所有权和持久化层使用内存实现，不经过真实数据库，也不做多进程故障演练。

在 roost-core 源码树里，可以用和本树匹配的 `roost` CLI 检查四种安装方式：只装 quota、两种先后顺序、直接装 quota_alliance。需要可用的 Go 模块缓存：

```sh
bash modules/quota_alliance/tests/install-matrix.sh /绝对路径/roost /空的工作目录
```

第二个参数必须是源码树之外的空目录，生成的工程都放在那里。

## 限制

- `scope=alliance` 的规则在 Player 上不可用，`scope=player` 的规则在联盟上也不可用，混用返回 `quota.ErrRule`。
- 只能在权威 `Alliance` 的 `rollback=undo` 事务里扣除，不能在玩家、`AllianceMember` 或只读镜像上代扣，请求须路由到联盟服务。
- 不同联盟各自记账，成员入盟、退盟不会复制或迁移额度。
- 所有 `alliance` 服务实例须保持一致的业务时区、换日配置与规则表，否则各实例的换期和上限会错位。
- 不要在一个服务查剩余量再到另一个服务扣除；跨服务改多个账本需由玩法自行设计持久流程。
