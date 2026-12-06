package entitysync

import (
	"context"
	"errors"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
)

// SessionID names one receiver of frames. What it identifies — a connection,
// a player, a bot — is the policy's business; the manager only needs it to be
// stable for the session's lifetime and unique among open sessions.
type SessionID = nettransport.SessionID

// Transport is the wire end. One call is one complete, self-describing frame
// for one session; the manager never splits a frame across calls and never
// batches sessions together, so a failure is exactly one session's failure.
//
// Return ErrRetryLater (wrapped or bare) when the transport itself cannot
// take frames now and what was not delivered should be tried again next tick
// (see ErrRetryLater); return anything else to have the session closed and
// its subscriptions dropped.
// Push 返回 nil 即表示这一帧已准入，返回错误表示这一帧未准入。
// 后续 Push 的失败不会撤销此前成功的帧；Manager 保留已交付帧的会话时钟，
// 并在部分成功后重试时用全量内容恢复受影响订阅的基线。
type Transport interface {
	Push(ctx context.Context, session SessionID, frame []byte) error
}

// EpochTransport can fence admission against the specific reset that produced a
// frame, even if the session key is reused between encoding and Push. The epoch
// is the wire epoch, not a lookup of the currently open session. Lost reports
// the same reset even for a failure before its first push, outside manager and
// subject locks. It is additive: ManagerConfig.SessionLost still receives the
// original *SessionLoss, unwrapped and independent of this optional transport.
type EpochTransport interface {
	Transport
	PushEpoch(ctx context.Context, session SessionID, epoch uint32, frame []byte) error
	SessionLostEpoch(session SessionID, epoch uint32, cause error)
}

// TransportFunc adapts a function to Transport.
type TransportFunc func(ctx context.Context, session SessionID, frame []byte) error

func (f TransportFunc) Push(ctx context.Context, session SessionID, frame []byte) error {
	if f == nil {
		return ErrTransportRequired
	}
	return f(ctx, session, frame)
}

// SessionLifecycle is optional on a Transport: a transport that keeps its own
// per-session state (queues, connections) learns here when the manager opens
// and closes a session.
// SessionOpened 返回前会话对 Subscribe/Flush 不可见；返回错误时 Manager 不创建会话。
// 同 ID 旧资源仍在释放时应返回包装了 ErrSessionClosing 的错误，调用方据此重试。
type SessionLifecycle interface {
	SessionOpened(session SessionID) error
	SessionClosed(session SessionID)
}

// AsyncTransport puts frames on nettransport.AsyncTransport's reliable lane.
// Backpressure there means the receiver is not keeping up; that is the
// session's failure and it is closed. The shared resident byte budget being
// used up (nettransport.ErrResidentBudgetExhausted) and a closed async
// transport are nobody's failure and ask for a retry of the tick.
//
// 这就是慢消费者规则：“这个接收者跟不上”关会话；“整个进程待发的字节到了上限”交还 ErrRetryLater 重试
// （只作废没交付到的 subject、保留其脏状态，见 ErrRetryLater；由 MaxFrozenBytes 与发送侧的 MaxReliableAge 兜底）。玩家接入层（wiring/selfsync.PushPlayerFrame）
// 用同一规则，并在关会话时同时关闭玩家的连接。
type AsyncTransport struct {
	async *nettransport.AsyncTransport
}

func NewAsyncTransport(async *nettransport.AsyncTransport) (*AsyncTransport, error) {
	if async == nil {
		return nil, ErrTransportRequired
	}
	return &AsyncTransport{async: async}, nil
}

func (t *AsyncTransport) Push(ctx context.Context, session SessionID, frame []byte) error {
	if t == nil || t.async == nil {
		return fmt.Errorf("%w: no async transport", ErrRetryLater)
	}
	err := t.async.SendReliable(ctx, session, frame)
	if errors.Is(err, nettransport.ErrTransportClosed) || errors.Is(err, nettransport.ErrResidentBudgetExhausted) {
		return fmt.Errorf("%w: %w", ErrRetryLater, err)
	}
	return err
}

func (t *AsyncTransport) SessionOpened(session SessionID) error {
	if t == nil || t.async == nil {
		return ErrTransportRequired
	}
	// 旧发送尚未退出时必须明确拒绝；不能把新 lifetime 绑定到旧队列。
	// Manager 保证同 ID 没有活跃会话时才调用这里，注册冲突只能是旧队列尚未退出。
	// 本适配器独占所包装 nettransport 的会话注册。
	err := t.async.RegisterSession(nettransport.SessionInfo{ID: session})
	if errors.Is(err, nettransport.ErrSessionAlreadyExists) {
		return fmt.Errorf("%w: %w", ErrSessionClosing, err)
	}
	return err
}

func (t *AsyncTransport) SessionClosed(session SessionID) {
	if t == nil || t.async == nil {
		return
	}
	t.async.RemoveSession(session)
}

var _ Transport = (*AsyncTransport)(nil)
var _ SessionLifecycle = (*AsyncTransport)(nil)

// FrameSizeLimiter 声明一次 Push 可接收的完整帧上限；0 表示不另加限制。
// 包装 Transport 时应转发此能力，并扣除包装自身的协议头。
type FrameSizeLimiter interface{ MaxFrameBytes() int }

func (t *AsyncTransport) MaxFrameBytes() int {
	if t == nil || t.async == nil {
		return 0
	}
	return t.async.MaxReliableBytes()
}
