package lockstep

import (
	"context"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
)

// TCPSender 把 Match 的两条发送通道接到嵌入 TCP 接入（生成 Runtime 的 TCPRuntime）。TCP 有队头阻塞；两条通道
// 走同一条连接的有界出站队列，已入队的帧在连接存活期间不合并、不丢（连接关闭时丢弃队列剩余帧）。
// 纯 TCP/WebSocket 仍是同一有序流；Dual 的 Written 路径进入独立大块通道，
// 快照、续帧和失败通知在该通道内有序，实时广播与普通回复不等待它的缺块。
// 例外是嵌入 TCP 的全进程出站驻留预算耗尽（gateway.ErrResidentBudgetExhausted）：这一帧当场被拒、不入队，连接不关闭；
// 实时帧因此对这个接收者丢失，按数据报丢失处理（下一个广播包的冗余帧或客户端追帧补上），追帧页计一次追帧失败。
//
//   - 实时通道（SendDatagram，Tick 给每个接收者的当前帧）用 push 只做准入，返回 nil 只表示已入队。
//     Tick 逐接收者串行发送，等写出会让一个停读连接拖住同一 Tick 的所有人；停读连接队满即被关闭。
//
//   - 可靠通道（SendReliable，追帧页与追帧失败通知）用 pushWritten 入队并等写出。追帧页由 Match 在后台协程里
//     每会话一页在途地发送，等写出让追帧随链路速度放慢，该连接里属于追帧的积压最多是在途那一页
//     （另加至多一页等待超时、但已被写协程取走仍在写的页）；CatchupSendTimeout 经 ctx 限住一页的等待，
//     超时（还在排队的页撤回、不再写出）与写出失败计入 CatchupMaxFailures。
//     Dual 承载另外等待大块通道本次写入前沿的未确认量回落到有界窗口；等待发生在连接写锁之外，
//     后续普通回复仍可写入。已经写入的页不能撤回，接收端仍按快照/追帧序号去重。
//
//   - 可靠屏障（FlushReliable）用 flushWritten：快照传完、恢复转回实时帧之前等可靠通道已写入的数据被对端收下。
//     纯 TCP/WebSocket 两条通道同一条流，直接返回；Dual 等恢复 lane 的确认，实时帧因此不会越过快照尾块。
//
// 三个函数都不能为 nil，生产接线是 TCPRuntime.PushLockstepSession、TCPRuntime.PushLockstepSessionWritten
// 与 TCPRuntime.FlushLockstepSessionWritten；没有 TCPRuntime 的接入（独立 Gate）两条通道同序，flushWritten 传空操作。
// Resolve 必须并发安全：可靠追帧页由 Match 后台发送；会话 ID 不得跨连接生命周期复用。
// 比赛 Tick 驱动须在业务 worker / Entity 锁之外；业务 worker 上两条通道都在副作用前明确拒绝（fctx.BlockingError）。
type TCPSender struct {
	push        func(context.Context, string, uint32, []byte) error
	pushWritten func(context.Context, string, uint32, []byte) error
	flush       func(context.Context, string) error
	resolve     func(nettransport.SessionID) (string, bool)
	messageID   uint32
	maxPayload  int
}

// NewTCPSender 创建 TCP 发送器；maxPayload 为 0 时取 wire.DefaultMaxPayload。
// push 只准入（实时帧），pushWritten 入队并等写出（追帧页），flushWritten 等可靠通道被对端收下，见 TCPSender。
func NewTCPSender(messageID uint32, maxPayload int,
	resolve func(nettransport.SessionID) (string, bool),
	push, pushWritten func(context.Context, string, uint32, []byte) error,
	flushWritten func(context.Context, string) error) (*TCPSender, error) {
	if messageID == 0 || resolve == nil || push == nil || pushWritten == nil || flushWritten == nil || maxPayload < 0 {
		return nil, fmt.Errorf("%w: TCP sender requires route, resolver, both pushes, the reliable flush and nonnegative limit", ErrMatchConfigInvalid)
	}
	if maxPayload == 0 {
		maxPayload = wire.DefaultMaxPayload
	}
	return &TCPSender{push: push, pushWritten: pushWritten, flush: flushWritten, resolve: resolve, messageID: messageID, maxPayload: maxPayload}, nil
}

// FlushReliable 等此前 SendReliable 写给该会话的数据被对端传输层收下，见 nettransport.ReliableFlusher。
func (s *TCPSender) FlushReliable(ctx context.Context, id nettransport.SessionID) error {
	if err := fctx.BlockingError("lockstep.TCPSender.FlushReliable"); err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	session, ok := s.resolve(id)
	if !ok || session == "" {
		return ErrPlayerDetached
	}
	return s.flush(ctx, session)
}

func (s *TCPSender) MaxDatagramPayload() int { return s.maxPayload }

// MaxReliableBytes 与实时通道同一单包上限（同一条连接、同一路由）。
func (s *TCPSender) MaxReliableBytes() int { return s.maxPayload }

// PacesReliableToLink 返回 true：可靠通道入队并等写出（PushLockstepSessionWritten），快照与追帧页随链路放慢。
func (s *TCPSender) PacesReliableToLink() bool { return true }

// SendDatagram 发实时帧：只入队，不等写出。
func (s *TCPSender) SendDatagram(ctx context.Context, id nettransport.SessionID, payload []byte) error {
	return s.send(ctx, id, payload, s.push)
}

// SendReliable 发追帧页：入队并等写出，等待受 ctx（Match 给的 CatchupSendTimeout）约束。
func (s *TCPSender) SendReliable(ctx context.Context, id nettransport.SessionID, payload []byte) error {
	return s.send(ctx, id, payload, s.pushWritten)
}

func (s *TCPSender) send(ctx context.Context, id nettransport.SessionID, payload []byte, push func(context.Context, string, uint32, []byte) error) error {
	if err := fctx.BlockingError("lockstep.TCPSender.send"); err != nil {
		return err
	}
	if len(payload) > s.maxPayload {
		return wire.ErrPacketTooBig
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	session, ok := s.resolve(id)
	if !ok || session == "" {
		return ErrPlayerDetached
	}
	return push(ctx, session, s.messageID, payload)
}

var _ nettransport.DatagramSender = (*TCPSender)(nil)
var _ nettransport.ReliableSender = (*TCPSender)(nil)
var _ nettransport.DatagramPayloadLimiter = (*TCPSender)(nil)
var _ nettransport.ReliablePacer = (*TCPSender)(nil)
var _ nettransport.ReliablePayloadLimiter = (*TCPSender)(nil)
var _ nettransport.ReliableFlusher = (*TCPSender)(nil)
