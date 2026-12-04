# dualconn 的 KCP 核心边界

固定来源是 [xtaci/kcp-go v5.6.72](https://github.com/xtaci/kcp-go/tree/v5.6.72)。`UPSTREAM.json` 记录六个上游源码文件及 MIT `LICENSE` 的 SHA-256；这些文件保持逐字节一致，包含 `debug` 与非 `debug` 两种日志实现。

本地扩展集中在 `flush.go`。`Flush` 执行上游完整刷新。`HasUnsent` 检查等待进入发送窗口的队列，拥塞时仍能独立发出累计 ACK。`mtuLimit=1500` 取自上游 `sess.go`，用于缓冲池的初始化与归还校验。没有移入实验 NoEarly、maxACK、重排 guard，没有修改重传、拥塞算法或默认参数。

此边界让 `dualconn.Conn.run` 继续独占 KCP、加密计数器及 Session 队列，保持每次 KCP Send 的消息边界。上游公开 `UDPSession.WriteBuffers` 虽可直接 flush，但会按 MSS 多次 Send，并引入 reader、updater、post-processing 队列；它不能直接替换这里的有界单 owner 实现。

构造时先空 `Update` 初始化窗口；有新数据的 pump 批次只 `Flush` 一次，没有新数据时沿用 `Update` 的周期节奏。接收端向 `Input` 传 `ackNoDelay=false`：ACK 只由上游根据 UNA/fast ACK、ACK 列表容量或正常 flush 发出，不在每包或批末催发。这样不让新数据等待内部刷新期限，也避免同一批次先 `Update` 后无条件 `Flush` 造成重复 early 判断。周期 tick 恰好邻近一次主动发送仍是正常定时推进，不承诺所有重传即时发生。

升级时从固定上游版本重新复制这六个源码文件，审阅行为差异并更新哈希；不能静默只升级外部 go.mod 而把这里当作同步升级。验证 dualconn 的首包、拥塞窗口、消息边界、乱序/重放/预算、`debug` 构建与 Go/native 互通。框架其他上游 KCP 消费者继续使用外部模块，不共享本核心的 SNMP；dualconn 的 Stats 取本连接 output 回调及 WaitSnd，测试也使用同一本地核心的计数。
