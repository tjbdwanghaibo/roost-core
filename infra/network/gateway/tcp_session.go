// TCP 接入共用运行实现；业务协议与部署接线由调用方注入。
package gateway

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
)

type tcpSession struct {
	writeTrace      *TCPWriteTrace
	writeProgress   *tcpWriteProgress // 仅启用 WriteTrace 时分配，不在普通连接上采集进度。
	connection      net.Conn
	principal       Principal
	nonce           string
	admission       uint64 // acceptLoop 给的接受序号（connectionAdmissions，进程内递增），同一 SessionID 的新旧以它为准（registerSession、独立 Gate 的 Bind）
	generation      uint64 // 客户端认证帧带来的连接代号（wire.DecodeAuth，没带为 0），独立 Gate 带进 Bind 供跨 Gate 判新旧
	writeTimeout    time.Duration
	maxPayloadBytes uint32
	writeMu         sync.Mutex
	closeOnce       sync.Once
	closeErr        error
	serverSequence  atomic.Uint32
	routeWriter     atomic.Bool // 开启受控流后，Game、流与控制共用本连接 writeLoop。
	// cancel ends the connection's context. Close calls it so a tcpSession that
	// is closed from outside — replaced by a new login, CloseSessions — stops
	// the request its connection is still running instead of only its socket.
	cancel context.CancelCauseFunc

	// 内嵌接入的出站队列：推送、回包与心跳 ACK 按入队顺序由唯一的 writeLoop 写出。
	// 推送方（场景 Sync Flush、Lockstep Tick、业务 PushPlayer）是逐会话串行的循环，
	// 同步写 socket 时一个停读的客户端会让排在它后面的每个连接每轮都晚到 write_timeout；
	// 入队只做有界准入，收不下（条数或字节超限）就关闭这一条连接，与独立 Gate 的慢连接策略一致。
	// 独立 Gate 自己的 AsyncTransport 已经排队并调用 WritePacket 直写，不经过这里。
	// queueMu 只保护队列本身，从不在持有时写 socket；writeLoop 每次取走整批再逐帧写。
	// queuedFrames / queuedBytes 记“排队 + 在途”：入队时加，writeLoop 写出一帧后才减，
	// 被取走、还卡在慢 socket 上的那一批仍占额度，上限因此就是这条连接最多驻留的帧数与字节数。
	// 读循环直写快路径的那一帧不经过队列，不计入。
	// queuedBytes 同时记在全进程预算 budget 上：两者在 queueMu 下同增同减，writeLoop 退出时把剩下的一次归还并置
	// released，之后不再入队、不再扣减，所以每个字节恰好归还一次。
	queueMu         sync.Mutex
	budgetedStreams map[*routeStream]int64 // queueMu; includes writer batch, across replacement grants
	queue           []outboundFrame
	queuedFrames    int
	queuedBytes     int64
	maxQueuedBytes  int64
	budget          *outboundBudget
	released        bool
	// writing 表示有人正在按队列顺序写 socket：writeLoop 写一批，或读循环走直写快路径。
	writing bool
	wake    chan struct{}
	closed  atomic.Bool
	// activated 只在鉴权 ACK、登记及 AfterACK 全部成功后置真。推送登记早于此边界。
	activated atomic.Bool
	// done 是连接 context 的 Done：会话关闭、连接返回或服务器停止时结束，writeLoop 与等待写出的回包随之返回。
	done       <-chan struct{}
	writerDone chan struct{}
}

// outboundFrame 是一帧已校验、调用方字节已复制的出站帧。服务推送的序号不在入队时分配，
// 由 writeLoop 在写出时分配。Dual 跨通道可能乱序抵达；序号只标识推送，不充当跨通道屏障。
type outboundFrame struct {
	route            bool // 路由包的 payload 是 Gate 独占的编码结果。
	routeEntries     int
	routeBytes       int64
	routeGlobalBytes int64
	routeStream      *routeStream
	routeValid       func() bool     // writer 取得写权后、发包前校验；失效是丢弃而不是 socket 错误。
	writeCtx         context.Context // 非空时沿用独立 Gate 的已分配发送预算。
	bulk             bool            // 恢复/快照使用独立有序通道；纯 TCP/WebSocket 仍按单流写出。
	flags            byte
	messageID        uint32
	sequence         uint32
	payload          []byte
	// written 非 nil 时，writeLoop 写完（或连接失败）后把结果送回等待的入队方。
	written chan error
}

// outboundQueueFrames 与 outboundQueueBytes 是每连接出站队列（排队 + writeLoop 已取走未写完）的上限。字节上限是内存界，至少容纳两个最大帧；
// 条数上限只防海量小帧，要大于健康连接一次突发的帧数——生产者入队远快于逐帧写 socket，
// 一个循环连推几十帧给同一连接是正常的。积压超过上限的客户端读得太慢，断开后由重连恢复全量 / 追帧。
// 空闲连接不预分配队列；全部连接合计还受全进程驻留预算（outboundBudget）约束。
const (
	outboundQueueFrames   = 1024
	minOutboundQueueBytes = 2 << 20
)

var errOutboundQueueFull = errors.New("player tcp: outbound queue full")

// outboundBudget 是嵌入 TCP 的全进程出站驻留预算（player_access.tcp.outbound.resident_bytes），一个 TCPServer 的
// 全部连接共用；口径与独立 Gate 的 outbound.resident_bytes 相同：排队中 + 写协程已取走还没写完的字节。
// 每连接的帧数 / 字节上限只防一个停读客户端；这里防很多客户端同时停读（恶意连接或网络抖动）时，
// 在 write_timeout 把它们逐个关掉之前内存先被撑满（修前最坏 max_connections × 每连接字节上限）。
// 预留是原子的比较交换，不等待：预算不够当场拒绝，入队方（场景 Sync Flush、Lockstep Tick、业务 worker）
// 从不为等预算阻塞。nil 表示不设预算（只有包内测试直接建会话时如此）。
type outboundBudget struct {
	limit int64
	used  atomic.Int64
}

// reserve 预留 bytes；会超过上限时不改动并返回 false。
func (budget *outboundBudget) reserve(bytes int64) bool {
	if budget == nil {
		return true
	}
	return budget.reserveUnder(bytes, budget.limit)
}
func (budget *outboundBudget) reserveUnder(bytes, limit int64) bool {
	for {
		used := budget.used.Load()
		if bytes > limit-used {
			return false
		}
		if budget.used.CompareAndSwap(used, used+bytes) {
			return true
		}
	}
}

// charge 计入不受预算拒绝的帧（读循环的回包与心跳 ACK）：它们照样占内存，必须算进驻留量，归还走同一条路径。
func (budget *outboundBudget) charge(bytes int64) {
	if budget != nil {
		budget.used.Add(bytes)
	}
}

func (budget *outboundBudget) release(bytes int64) {
	if budget != nil && bytes != 0 {
		budget.used.Add(-bytes)
	}
}

func (budget *outboundBudget) resident() int64 {
	if budget == nil {
		return 0
	}
	return budget.used.Load()
}

// enqueueMode 说明一帧入队后调用方等不等写出、受不受全进程驻留预算的拒绝。
type enqueueMode uint8

const (
	// enqueueAdmit：推送与业务 Session.Reply，只准入不等写出，受预算拒绝。
	enqueueAdmit enqueueMode = iota
	// enqueueAwait：pushWritten（Lockstep 追帧页），入队并等写出，受预算拒绝。
	enqueueAwait
	// enqueueReadLoop：读循环自己的回包与心跳 ACK，入队并等写出，计入驻留但不因预算拒绝。
	// 读循环等它写出才读下一个请求，所以每连接至多一帧；拒绝它只能结束读循环、断开一个正常读的客户端，
	// 而预算耗尽不是这个客户端的错。
	enqueueReadLoop
)

func outboundQueueBytes(maxPayloadBytes uint32) int64 {
	return max(minOutboundQueueBytes, 2*(int64(maxPayloadBytes)+headerSize))
}

// newTCPSession 创建会话并启动它的 writeLoop；连接 ctx 结束（Close 会结束它）时 writeLoop 退出，
// 调用方在释放连接前等 writerDone。
// budget 是服务器的全进程出站驻留预算（nil 表示不设）。
func newTCPSession(connectionCtx context.Context, cancel context.CancelCauseFunc, connection net.Conn, principal Principal, config TCPConfig, budget *outboundBudget) *tcpSession {
	session := &tcpSession{
		writeTrace: config.WriteTrace,
		connection: connection, principal: clonePrincipal(principal), nonce: newBindingToken(),
		writeTimeout: config.WriteTimeout, maxPayloadBytes: config.MaxPayloadBytes, cancel: cancel,
		wake: make(chan struct{}, 1), maxQueuedBytes: outboundQueueBytes(config.MaxPayloadBytes), budget: budget,
		done: connectionCtx.Done(), writerDone: make(chan struct{}),
	}
	if config.WriteTrace != nil {
		session.writeProgress = &tcpWriteProgress{}
	}
	go session.writeLoop()
	return session
}

func clonePrincipal(principal Principal) Principal {
	principal.Claims = maps.Clone(principal.Claims)
	return principal
}

func (session *tcpSession) Principal() Principal { return clonePrincipal(session.principal) }

func (session *tcpSession) ConnectionID() string { return session.nonce }

func (session *tcpSession) Admission() uint64 { return session.admission }

func (session *tcpSession) Generation() uint64 { return session.generation }

// WritePacket 是独立 Gate 的出站写：Gate 的 AsyncTransport 已为每连接排队并有自己的发送期限，
// 这里同步写 net.Conn，结果直接回给那条队列；它与 writeLoop 共用 writeMu 与推送序号。
// Dual 的成功表示可靠会话准入；底层继续保留数据直至对端传输 ACK，不代表业务完成。
func (session *tcpSession) WritePacket(ctx context.Context, messageID, sequence uint32, kind wire.PayloadKind, push bool, payload []byte) error {
	if messageID == 0 || kind > wire.PayloadLockstep || (!push && (kind != wire.PayloadProtobuf || sequence == 0)) {
		return ErrInvalidRequest
	}
	var flags byte
	if push {
		flags = flagServerPush | byte(kind)<<1
		sequence = 0
	}
	if session.routeWriter.Load() {
		if ctx == nil {
			ctx = context.Background()
		}
		written, err := session.enqueue(ctx, outboundFrame{flags: flags, messageID: messageID, sequence: sequence, payload: payload, writeCtx: ctx}, enqueueAwait)
		if err != nil {
			return err
		}
		return session.awaitWritten(ctx, written)
	}
	return session.writeFrame(ctx, flags, messageID, sequence, payload)
}

// Reply 是业务可见的回包入口（异步任务也可能调用）：与推送一样只入队，返回 nil 表示本连接已准入，
// 不在调用方 goroutine 上等 socket，业务 worker 调用它也不会阻塞。读循环自己的回包走 replyWritten。
func (session *tcpSession) Reply(ctx context.Context, value any) error {
	response, err := tcpResponse(value)
	if err != nil {
		return err
	}
	_, err = session.enqueue(ctx, outboundFrame{messageID: response.MessageID, sequence: response.Sequence, payload: response.Payload}, enqueueAdmit)
	return err
}

// replyWritten 是读循环写回包：入队后等它写出，再读下一个请求。
func (session *tcpSession) replyWritten(ctx context.Context, value any) error {
	response, err := tcpResponse(value)
	if err != nil {
		return err
	}
	return session.writeQueued(ctx, 0, response.MessageID, response.Sequence, response.Payload)
}

func tcpResponse(value any) (*TCPResponse, error) {
	reply, ok := value.(TCPReply)
	var response *TCPResponse
	if ok {
		response = reply.TCPResponse()
	}
	if !ok || response == nil {
		return nil, fmt.Errorf("player tcp: unsupported response %T", value)
	}
	if response.MessageID == 0 || response.Sequence == 0 {
		return nil, fmt.Errorf("%w: response id and sequence must be non-zero", errInvalidFrame)
	}
	return response, nil
}

// PushSync queues a sync frame on this physical connection, without resolving
// a reusable account SessionID or waiting for a socket write.
func (session *tcpSession) PushSync(ctx context.Context, messageID uint32, payload []byte) error {
	if messageID == 0 {
		return ErrInvalidRequest
	}
	return session.pushKind(ctx, messageID, payload, flagSync)
}

// pushKind 把一帧服务推送放进出站队列，不等待写出：返回 nil 只表示本连接已准入。
// 调用方 ctx 只在入队前检查；入队后由 writeLoop 按 write_timeout 写出。
func (session *tcpSession) pushKind(ctx context.Context, messageID uint32, payload []byte, kind byte) error {
	_, err := session.enqueue(ctx, outboundFrame{flags: flagServerPush | kind, messageID: messageID, payload: payload}, enqueueAdmit)
	return err
}

// pushWritten 把一帧服务推送放进出站队列并等它写出，给能阻塞、需要随链路放慢的调用方
// （Lockstep 追帧页：Match 在自己的后台协程里每会话一页在途地发送）。实时推送不得用它，用 pushKind 只准入：
// 场景 Sync Flush、Lockstep Tick 逐会话串行推送，等写出会让一个停读连接拖住其后所有连接。
// 原 TCP 写进 socket 后返回；Dual 还等待这次写前沿回落到有界窗口，避免大快照
// 借助数 MiB 的重放缓存无限写在普通响应之前。这个等待发生在发送调用方，不占写协程或写锁。
// 返回 nil 不表示整个页面已被客户端应用。
// 写出失败或连接关闭立即返回 errConnectionBroken（写协程同时关闭连接）；
// ctx 结束时这一帧若还在排队就撤回、不再写出，已被写协程取走的照常写完，调用方都得到 ctx 的错误。
// 不走 writeQueued 的直写快路径：调用方的 ctx 截止若早于 write_timeout，直写写出半帧会关闭连接，
// 经写协程写出则只受 write_timeout 约束，超时只是调用方不再等。
func (session *tcpSession) pushWritten(ctx context.Context, messageID uint32, payload []byte, kind byte) error {
	if ctx == nil {
		ctx = context.Background()
	}
	written, err := session.enqueue(ctx, outboundFrame{flags: flagServerPush | kind, messageID: messageID, payload: payload, bulk: true}, enqueueAwait)
	if err != nil {
		return err
	}
	if err = session.awaitWritten(ctx, written); err != nil {
		return err
	}
	if paced, ok := session.connection.(interface{ PaceBulkWrites(context.Context) error }); ok {
		if err = paced.PaceBulkWrites(ctx); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			return fmt.Errorf("%w: reliable send pacing: %w", errConnectionBroken, err)
		}
	}
	return nil
}

// flushWritten 等 pushWritten 写入的恢复数据被对端传输层全部确认。只有 Dual 的两条 lane 会互相越过；
// 单一有序字节流（TCP/WebSocket）里已写出的数据天然排在之后的推送前面，不需要等待。
func (session *tcpSession) flushWritten(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	flusher, ok := session.connection.(interface{ FlushBulkWrites(context.Context) error })
	if !ok {
		return ctx.Err()
	}
	if err := flusher.FlushBulkWrites(ctx); err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("%w: reliable flush: %w", errConnectionBroken, err)
	}
	return nil
}

func (session *tcpSession) awaitWritten(ctx context.Context, written <-chan error) error {
	select {
	case err := <-written:
		return err
	case <-session.done:
		select {
		case err := <-written:
			return err
		default:
		}
		return fmt.Errorf("%w: %w", errConnectionBroken, ErrSessionClosed)
	case <-ctx.Done():
		if !session.withdraw(written) {
			// 已被写协程取走：可能恰好写完，有结果就如实返回。
			select {
			case err := <-written:
				return err
			default:
			}
		}
		return ctx.Err()
	}
}

// withdraw 撤回还在排队、尚未被写协程取走的那一帧（按它的 written 通道认），归还它占的出站额度。
// 帧的推送序号在写出时才分配，撤回不会在客户端看到的序号里留下空洞。
func (session *tcpSession) withdraw(written <-chan error) bool {
	session.queueMu.Lock()
	defer session.queueMu.Unlock()
	for index, next := range session.queue {
		if next.written == written {
			session.queue = slices.Delete(session.queue, index, index+1)
			session.dequeuedLocked(next)
			return true
		}
	}
	return false
}

// writeQueued 让读循环的回包与心跳 ACK 按出站队列顺序写出并等它写完。等待发生在该连接自己的读循环上，
// 只拖住这一个客户端：handler 里先发的推送仍先于回包写出，回包写完才读下一个请求，与同步写时一致。
// 队列为空且没人在写时直接写（不复制、不交给 writeLoop），省掉每个请求一次协程切换；
// 直写期间到达的推送照常入队，排在回包之后。
func (session *tcpSession) writeQueued(ctx context.Context, flags byte, messageID, sequence uint32, payload []byte) error {
	session.queueMu.Lock()
	direct := !session.routeWriter.Load() && !session.writing && len(session.queue) == 0 && !session.closed.Load()
	if direct {
		session.writing = true
	}
	session.queueMu.Unlock()
	if direct {
		err := session.writeFrame(ctx, flags, messageID, sequence, payload)
		session.finishWriting()
		if errors.Is(err, errConnectionBroken) {
			session.close(fmt.Errorf("%w: reply not written: %w", ErrSessionClosed, err))
		}
		return err
	}
	written, err := session.enqueue(ctx, outboundFrame{flags: flags, messageID: messageID, sequence: sequence, payload: payload}, enqueueReadLoop)
	if err != nil {
		return err
	}
	select {
	case err := <-written:
		return err
	case <-session.done:
		return fmt.Errorf("%w: %w", errConnectionBroken, ErrSessionClosed)
	}
}

// enqueue 对一帧做出站准入：调用方 ctx 已结束或 payload 超限是拒绝，不关闭连接；
// 会话已关闭返回 errConnectionBroken；排队 + 在途的条数或字节超限说明客户端读得太慢，关闭这条连接并返回 errConnectionBroken；
// 全进程驻留预算放不下这一帧返回 ErrResidentBudgetExhausted，不关闭连接（enqueueReadLoop 的帧只计入、不被拒）。
// 准入不取 writeMu、不等预算，writeLoop 正卡在慢 socket 上时入队也立即返回。payload 在这里复制，调用返回后调用方可复用。
func (session *tcpSession) enqueue(ctx context.Context, next outboundFrame, mode enqueueMode) (<-chan error, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	limit := session.maxPayloadBytes
	if limit == 0 {
		limit = hardMaxPayload
	}
	if uint64(len(next.payload)) > uint64(limit) {
		return nil, fmt.Errorf("%w: outbound payload %d exceeds %d", errInvalidFrame, len(next.payload), limit)
	}
	if session.closed.Load() || session.wake == nil {
		return nil, fmt.Errorf("%w: %w", errConnectionBroken, ErrSessionClosed)
	}
	if len(next.payload) > 0 && !next.route {
		next.payload = append([]byte(nil), next.payload...)
	}
	if mode != enqueueAdmit {
		next.written = make(chan error, 1)
	}
	size := int64(len(next.payload)) + headerSize
	session.queueMu.Lock()
	if session.released {
		// writeLoop 已退出并归还了这条连接的驻留：不能再入队，否则这一帧的字节无人归还。
		session.queueMu.Unlock()
		return nil, fmt.Errorf("%w: %w", errConnectionBroken, ErrSessionClosed)
	}
	if next.route {
		// 路由控制仍与数据同序；数据最多占一半队列，控制也不能占满大厅的容量。
		entries, bytes := next.routeEntries, next.routeBytes
		if entries == 0 {
			entries, bytes = 3*outboundQueueFrames/4, 3*session.maxQueuedBytes/4
		}
		stream := next.routeStream
		// 一个组在还有其他组工作时也不能独占整条路由队列；一份最大基线仍可单独准入。
		streamFull := stream != nil && (stream.queuedFrames >= max(1, entries/2) || stream.queuedBytes+size > max(size, bytes/2))
		if streamFull || session.queuedFrames >= entries || session.queuedBytes+size > bytes {
			session.queueMu.Unlock()
			return nil, ErrAdmissionFull
		}
	}
	if session.queuedFrames >= outboundQueueFrames || session.queuedBytes+size > session.maxQueuedBytes {
		session.queueMu.Unlock()
		return nil, session.overflow()
	}
	// 每连接上限先于预算：停读连接到了自己的上限照常被关闭，而不是因预算被拒后继续占着额度。
	if mode == enqueueReadLoop {
		session.budget.charge(size)
	} else if next.route && session.budget != nil {
		limit := min(session.budget.limit, next.routeGlobalBytes) / 2
		if next.routeEntries == 0 {
			limit += limit / 2
		}
		if !session.budget.reserveUnder(size, limit) {
			session.queueMu.Unlock()
			return nil, ErrResidentBudgetExhausted
		}
	} else if !session.budget.reserve(size) {
		session.queueMu.Unlock()
		metrics.IncCounter("player_tcp_outbound_budget_exhausted_total", nil, 1)
		return nil, fmt.Errorf("%w: frame of %d bytes, %d of %d resident", ErrResidentBudgetExhausted, size, session.budget.resident(), session.budget.limit)
	}
	if stream := next.routeStream; stream != nil {
		if b := stream.writerBudget; b != nil {
			if !b.take(stream.writerSeat, size) {
				session.budget.release(size)
				session.queueMu.Unlock()
				return nil, ErrAdmissionFull
			}
			if session.budgetedStreams == nil {
				session.budgetedStreams = make(map[*routeStream]int64)
			}
			session.budgetedStreams[stream] += size
		}
		stream.queuedFrames++
		stream.queuedBytes += size
	}
	session.queue = append(session.queue, next)
	session.queuedFrames++
	session.queuedBytes += size
	session.queueMu.Unlock()
	select {
	case session.wake <- struct{}{}:
	default:
	}
	return next.written, nil
}

// dequeuedLocked 扣减一帧占的每连接与全进程额度（写出、撤回时）；调用方持有 queueMu。
// writeLoop 退出后的剩余额度由 releaseOutbound 一次归还，这里不会在 released 之后被调用：
// 写出扣减只发生在 writeLoop 自己退出之前，撤回只找得到还在队列里的帧（releaseOutbound 清空了队列）。
func (session *tcpSession) dequeuedLocked(next outboundFrame) {
	size := int64(len(next.payload)) + headerSize
	if stream := next.routeStream; stream != nil {
		if b := stream.writerBudget; b != nil {
			b.give(stream.writerSeat, size)
			session.budgetedStreams[stream] -= size
			if session.budgetedStreams[stream] == 0 {
				delete(session.budgetedStreams, stream)
			}
		}
		stream.queuedFrames--
		stream.queuedBytes -= size
	}
	session.queuedFrames--
	session.queuedBytes -= size
	session.budget.release(size)
}

// releaseOutbound 在 writeLoop 退出时归还这条连接剩下的全部驻留（队列里的帧，以及写失败时这一批还没写的帧），
// 并置 released 拒绝之后的入队。连接关闭（Close、写失败、服务器停止）都经由 writeLoop 退出走到这里，是唯一的收尾点。
func (session *tcpSession) releaseOutbound() {
	session.queueMu.Lock()
	session.released = true
	for stream, size := range session.budgetedStreams {
		stream.writerBudget.give(stream.writerSeat, size)
	}
	session.budgetedStreams = nil
	session.budget.release(session.queuedBytes)
	session.queuedBytes, session.queuedFrames = 0, 0
	session.queue = nil
	session.queueMu.Unlock()
}

func (session *tcpSession) overflow() error {
	metrics.IncCounter("player_tcp_outbound_overflow_total", nil, 1)
	session.close(fmt.Errorf("%w: %w", ErrSessionClosed, errOutboundQueueFull))
	return fmt.Errorf("%w: %w", errConnectionBroken, errOutboundQueueFull)
}

// writeLoop 是内嵌接入每连接唯一的出站写协程。一帧在 write_timeout 内写不出、写出半帧或 socket 失败，
// 都关闭连接并退出；队列里剩下的帧随连接一起丢弃，客户端重连后恢复。
func (session *tcpSession) writeLoop() {
	defer close(session.writerDone)
	defer session.releaseOutbound()
	var batch []outboundFrame
	for {
		select {
		case <-session.done:
			return
		case <-session.wake:
		}
		session.queueMu.Lock()
		if session.writing || len(session.queue) == 0 {
			// 读循环正在直写：它结束时会再唤醒这里。
			session.queueMu.Unlock()
			continue
		}
		batch, session.queue = session.queue, batch[:0]
		session.writing = true
		session.queueMu.Unlock()
		for index, next := range batch {
			err := session.writeFrameChecked(next.writeCtx, next.flags, next.messageID, next.sequence, next.payload, next.bulk, next.routeValid)
			session.queueMu.Lock()
			session.dequeuedLocked(next)
			session.queueMu.Unlock()
			if next.written != nil {
				next.written <- err
			}
			if err != nil {
				session.close(fmt.Errorf("%w: outbound frame not written: %w", ErrSessionClosed, err))
				return
			}
			batch[index] = outboundFrame{}
		}
		session.finishWriting()
	}
}

// finishWriting 交还写权；写的期间有帧入队就唤醒 writeLoop 接着写。
func (session *tcpSession) finishWriting() {
	session.queueMu.Lock()
	session.writing = false
	pending := len(session.queue) > 0
	session.queueMu.Unlock()
	if pending {
		select {
		case session.wake <- struct{}{}:
		default:
		}
	}
}

func (session *tcpSession) writeFrame(ctx context.Context, flags byte, messageID, sequence uint32, payload []byte) (result error) {
	return session.writeFrameLane(ctx, flags, messageID, sequence, payload, false)
}

func (session *tcpSession) writeFrameLane(ctx context.Context, flags byte, messageID, sequence uint32, payload []byte, bulk bool) error {
	return session.writeFrameChecked(ctx, flags, messageID, sequence, payload, bulk, nil)
}
func (session *tcpSession) writeFrameChecked(ctx context.Context, flags byte, messageID, sequence uint32, payload []byte, bulk bool, valid func() bool) (result error) {
	var written int64
	var discarded bool
	if session.writeTrace != nil {
		started := time.Now()
		defer func() {
			if discarded {
				return
			}
			completed := time.Now()
			session.writeTrace.record(TCPWriteEvent{At: completed.UnixNano(), CompletedAt: completed, Connection: session.nonce,
				PlayerID: session.principal.PlayerID, MessageID: messageID, Sequence: sequence,
				Kind: wire.PayloadKind((flags >> 1) & 3), Bytes: written, Duration: completed.Sub(started), Failed: result != nil}, payload)
		}()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	limit := session.maxPayloadBytes
	if limit == 0 {
		limit = hardMaxPayload
	}
	if uint64(len(payload)) > uint64(limit) {
		return fmt.Errorf("%w: outbound payload %d exceeds %d", errInvalidFrame, len(payload), limit)
	}
	session.writeMu.Lock()
	defer session.writeMu.Unlock()
	if valid != nil && !valid() {
		discarded = true
		return nil
	} // 已获唯一物理写权；撤销后即使从队列取走也不写。
	if progress := session.writeProgress; progress != nil {
		progress.started.Store(time.Now().UnixNano())
		progress.completed.Store(0)
		defer func() {
			progress.bytes.Add(written)
			progress.completed.Store(time.Now().UnixNano())
		}()
	}
	if session.closeErr != nil {
		return fmt.Errorf("%w: %w", errConnectionBroken, ErrSessionClosed)
	}
	// Checked again under the lock: a context that ended while another write
	// held it has written nothing, and must not be mistaken for a write the
	// connection failed (which closes it).
	if err := ctx.Err(); err != nil {
		return err
	}
	writeDeadline := time.Now().Add(session.writeTimeout)
	callerDeadline := false
	if contextDeadline, ok := ctx.Deadline(); ok && contextDeadline.Before(writeDeadline) {
		writeDeadline, callerDeadline = contextDeadline, true
	}
	if err := session.connection.SetWriteDeadline(writeDeadline); err != nil {
		return fmt.Errorf("%w: %w", errConnectionBroken, err)
	}
	// 服务推送序号按写入次序分配；Dual 的接收顺序仅在各通道内保持。
	if flags&flagServerPush != 0 {
		sequence = session.serverSequence.Add(1)
		if sequence == 0 {
			sequence = session.serverSequence.Add(1)
		}
	}
	header, err := (wire.Header{Flags: flags, MsgID: messageID, Seq: sequence, PayloadSize: uint32(len(payload))}).Encode(int(limit))
	if err != nil {
		return fmt.Errorf("%w: %w", errInvalidFrame, err)
	}
	if channel, ok := session.connection.(interface {
		WriteBulkMessage(...[]byte) (int64, error)
	}); bulk && ok {
		written, err = channel.WriteBulkMessage(header[:], payload)
	} else {
		written, err = writeFrameBytes(session.connection, header[:], payload)
	}
	if err == nil {
		return nil
	}
	// The caller's own deadline — earlier than write_timeout — ran out before
	// a single byte went out (it can expire between the check above and the
	// write system call): nothing reached the stream, so it is still in step
	// and this is a refusal like a context already done, not a connection
	// failure. Anything else closes the connection: part of
	// the frame went out (the stream is out of step), write_timeout itself ran
	// out (the connection cannot take a byte for that long — slow enough to
	// drop), or the socket failed (reset, closed).
	// Consequence: a caller that keeps writing with deadlines shorter than
	// write_timeout never closes a half-dead connection through those writes;
	// the next write with no or a longer deadline, or the read loop's
	// idle_timeout, is what finds and closes it. Only the direct writers pass
	// such deadlines (the handshake ACK, standalone Gate's WritePacket); the
	// embedded writeLoop writes with write_timeout alone.
	// WebSocket 连接（wsconn.Conn）上期限在写的过程中到期时库已关闭整条连接，错误包裹 net.ErrClosed，不算拒绝。
	if written == 0 && callerDeadline && errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, net.ErrClosed) {
		return fmt.Errorf("%w: nothing written before the caller's deadline: %w", context.DeadlineExceeded, err)
	}
	metrics.IncCounter("player_tcp_write_error_total", nil, 1)
	// 写期限到期而关闭连接时说清是哪一个期限：write_timeout，还是调用方更早的期限（独立 Gate 的 WritePacket 传入的
	// 单帧发送预算，缺省不超过 outbound.send_timeout 250ms）。两者都是 i/o timeout，原来日志与指标分不出来。
	if errors.Is(err, os.ErrDeadlineExceeded) {
		deadline, what := "write_timeout", fmt.Sprintf("write_timeout (%v)", session.writeTimeout)
		if callerDeadline {
			deadline, what = "send_budget", "the frame's send budget (the caller's deadline, earlier than write_timeout)"
		}
		metrics.IncCounter("player_tcp_write_deadline_total", metrics.Labels{"deadline": deadline}, 1)
		return fmt.Errorf("%w: %s ran out after %d of %d bytes: %w", errConnectionBroken, what, written, int64(len(header))+int64(len(payload)), err)
	}
	return fmt.Errorf("%w: %w", errConnectionBroken, err)
}

// messageConn 是按消息成帧的连接（wsconn.Conn）：WriteMessage 的各段恰好成为一条消息。
type messageConn interface {
	WriteMessage(parts ...[]byte) (int64, error)
}

// writeFrameBytes 写出一帧。TCP 用 writev 一次交给 socket；WebSocket 连接把一帧写成一条二进制消息
// （net.Buffers 在非 TCP 连接上逐段 Write，会把帧头与载荷拆成两条消息，浏览器就不能按消息取帧）。
func writeFrameBytes(connection net.Conn, header, payload []byte) (int64, error) {
	if framed, ok := connection.(messageConn); ok {
		return framed.WriteMessage(header, payload)
	}
	buffers := net.Buffers{header, payload}
	return buffers.WriteTo(connection)
}

func (session *tcpSession) Close(reason error) error {
	session.close(reason)
	return session.closeErr
}

// close closes the connection once and reports whether this call did it.
func (session *tcpSession) close(reason error) (first bool) {
	session.closeOnce.Do(func() {
		first = true
		session.closed.Store(true)
		if reason == nil {
			reason = ErrSessionClosed
		}
		if progress := session.writeProgress; progress != nil {
			cause := reason.Error()
			progress.closeCause.Store(&cause)
		}
		// net.Conn 支持与 Write 并发 Close。先关闭 socket 打断阻塞写，
		// 再取得状态锁；否则关闭通知会被慢客户端占住整个写期限。
		closeErr := session.connection.Close()
		session.writeMu.Lock()
		session.closeErr = errors.Join(reason, closeErr)
		session.writeMu.Unlock()
		if session.cancel != nil {
			session.cancel(reason)
		}
	})
	return first
}

var _ Session = (*tcpSession)(nil)
