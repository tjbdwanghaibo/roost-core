package gateway

import (
	"encoding/binary"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

// TCPConnectionDiagnostic 是按需采样的连接进度，不包含票据或业务数据。
// WrittenBytes 对原 TCP 是 socket 写入，对 Dual 是会话缓存准入；物理进度看 Dual。
// 时间是本机 Unix 纳秒，不能和另一台机器的时钟直接相减。采样不等待写锁，
// 各进度字段可能处在同一写操作的相邻阶段，不能据此重建事务顺序。
type TCPConnectionDiagnostic struct {
	Connection, LocalAddr, RemoteAddr string
	PlayerID                          int64
	QueuedFrames                      int
	QueuedBytes                       int64
	Writing, Closed                   bool
	WriteStartedAt, WriteCompletedAt  int64
	WrittenBytes                      int64
	CloseCause                        string
	Dual                              *dualconn.Stats
}

type tcpWriteProgress struct {
	started, completed, bytes atomic.Int64
	closeCause                atomic.Pointer[string]
}

// Diagnostic 在慢写期间也能返回；关闭回调可保存这一刻的最终状态。
func (session *tcpSession) Diagnostic() TCPConnectionDiagnostic {
	state := TCPConnectionDiagnostic{Connection: session.nonce, PlayerID: session.principal.PlayerID, Closed: session.closed.Load()}
	if session.connection != nil {
		state.LocalAddr = session.connection.LocalAddr().String()
		state.RemoteAddr = session.connection.RemoteAddr().String()
		if conn, ok := session.connection.(*dualconn.Conn); ok {
			stats := conn.Stats()
			state.Dual = &stats
		}
	}
	session.queueMu.Lock()
	state.QueuedFrames, state.QueuedBytes, state.Writing = session.queuedFrames, session.queuedBytes, session.writing
	session.queueMu.Unlock()
	if progress := session.writeProgress; progress != nil {
		state.WriteStartedAt, state.WriteCompletedAt, state.WrittenBytes = progress.started.Load(), progress.completed.Load(), progress.bytes.Load()
		if cause := progress.closeCause.Load(); cause != nil {
			state.CloseCause = *cause
		}
	}
	return state
}

// ConnectionDiagnostics 只枚举当前已鉴权连接，不阻塞慢 socket，也不保留已关闭连接。
// 关闭原因需要由 TCPHandshake.Closed 在关闭时调用该会话的 Diagnostic 保存。
func (server *TCPServer) ConnectionDiagnostics() []TCPConnectionDiagnostic {
	server.mu.RLock()
	sessions := make([]*tcpSession, 0, len(server.sessions))
	for _, session := range server.sessions {
		sessions = append(sessions, session)
	}
	server.mu.RUnlock()
	states := make([]TCPConnectionDiagnostic, 0, len(sessions))
	for _, session := range sessions {
		states = append(states, session.Diagnostic())
	}
	return states
}

// TCPWriteEvent 记录逻辑连接写尝试，不把写成功当成客户端已收到或已展示。
// 原 TCP 是 socket 写出；Dual 是可靠会话缓存准入，Bytes 不含加密、KCP、探活和重传。
// Duration 从进入写临界区前计时，包含 writeMu 等待；不含上游队列时间。
// Epoch/Tick 只从 Sync 的固定帧头提取用于诊断，不代替协议校验。
type TCPWriteEvent struct {
	At int64
	// CompletedAt 在内存中保留单调时钟，供同进程基准用 Sub 计算耗时；不序列化。
	// At 仍用于日志墙钟关联，不能用 At-进程启动Unix时间冒充单调耗时。
	CompletedAt         time.Time `json:"-"`
	Connection          string
	PlayerID            int64
	MessageID, Sequence uint32
	Kind                wire.PayloadKind
	Epoch, Tick         uint32
	Bytes               int64
	Duration            time.Duration
	Failed              bool
}

// TCPWriteTrace 是可选有界写出记录；不保存票据、PB 或实体 payload。
type TCPWriteTrace struct {
	mu          sync.Mutex
	events      []TCPWriteEvent
	next, count int
	overwritten uint64
}

func NewTCPWriteTrace(capacity int) (*TCPWriteTrace, error) {
	if capacity < 1 || capacity > 1<<20 {
		return nil, fmt.Errorf("gateway: trace capacity must be 1..1048576")
	}
	return &TCPWriteTrace{events: make([]TCPWriteEvent, capacity)}, nil
}

func (t *TCPWriteTrace) record(event TCPWriteEvent, payload []byte) {
	if event.Kind == wire.PayloadSync && len(payload) >= 32 && binary.BigEndian.Uint32(payload[:4]) == 0x43525031 {
		event.Epoch, event.Tick = binary.BigEndian.Uint32(payload[16:20]), binary.BigEndian.Uint32(payload[20:24])
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.events) == 0 {
		return
	}
	if t.count == len(t.events) {
		t.overwritten++
	} else {
		t.count++
	}
	t.events[t.next] = event
	t.next = (t.next + 1) % len(t.events)
}

func (t *TCPWriteTrace) Drain() ([]TCPWriteEvent, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	result := make([]TCPWriteEvent, t.count)
	for i := range result {
		result[i] = t.events[(t.next-t.count+i+len(t.events))%len(t.events)]
	}
	clear(t.events)
	t.count = 0
	return result, t.overwritten
}
