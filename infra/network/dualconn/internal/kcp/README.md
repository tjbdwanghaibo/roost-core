# dualconn 的 KCP 核心边界

固定来源是 [xtaci/kcp-go v5.6.72](https://github.com/xtaci/kcp-go/tree/v5.6.72)。`UPSTREAM.json` 记录六个上游源码文件及 MIT `LICENSE` 的 SHA-256；这些文件保持逐字节一致，包含 `debug` 与非 `debug` 两种日志实现。

唯一扩展是 `flush.go`：导出原 `flush(IKCP_FLUSH_FULL)`，并提供原本定义在 `sess.go` 的 `mtuLimit=1500`（供 buffer pool 初始化和归还校验）。没有移入实验 NoEarly、maxACK、重排 guard，没有修改重传、拥塞算法或默认参数。

此边界让 `dualconn.Conn.run` 继续独占 KCP、加密计数器及 Session 队列，保持每次 KCP Send 的消息边界。上游公开 `UDPSession.WriteBuffers` 虽可直接 flush，但会按 MSS 多次 Send，并引入 reader、updater、post-processing 队列；它不能直接替换这里的有界单 owner 实现。

构造时先空 `Update` 初始化窗口；有新数据的 pump 批次只 `Flush` 一次，没有新数据时沿用 `Update` 的周期节奏。有效 `Input` 保留上游自身按 UNA/fast ACK 触发的立即推进，不额外再 flush。这样不让新数据等待内部刷新期限，也避免同一批次先 `Update` 后无条件 `Flush` 造成重复 early 判断。周期 tick 恰好邻近一次主动发送仍是正常定时推进，不承诺所有重传即时发生。

升级时从固定上游版本重新复制这六个源码文件，审阅行为差异并更新哈希；不能静默只升级外部 go.mod 而把这里当作同步升级。验证 dualconn 的首包、拥塞窗口、消息边界、乱序/重放/预算、`debug` 构建与 Go/native 互通。框架其他上游 KCP 消费者继续使用外部模块，不共享本核心的 SNMP；dualconn 的 Stats 取本连接 output 回调及 WaitSnd，测试也使用同一本地核心的计数。
