package dualconn

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	kcp "github.com/tjbdwanghaibo/roost-core/infra/network/dualconn/internal/kcp"
)

const tcpOutputCapacity = 8

// TCP 输入不排队：reader、run 各至多持有一条记录，writer 至多持有一条，
// 另有固定输出队列。预留保证 ACK 不会被业务 tx/rx 占满共享预算而自锁。
const tcpRecordReserve = (tcpOutputCapacity + 3) * maxRecord

type budget struct {
	limit int64
	used  atomic.Int64
}

func (b *budget) take(n int) bool {
	if b == nil {
		return true
	}
	for {
		old := b.used.Load()
		if int64(n) > b.limit-old {
			return false
		}
		if b.used.CompareAndSwap(old, old+int64(n)) {
			return true
		}
	}
}
func (b *budget) release(n int) {
	if b != nil {
		b.used.Add(-int64(n))
	}
}

type chunk struct {
	seq          uint64
	data         []byte
	queued       time.Time
	tcpPreferred bool // 按整个 WriteMessage 分类；尾块沿用同一选择。
	sentTCP      bool // 最近一次成功提交的链路；seq <= sentSeq 才表示本轮已提交。
	more         bool
}

type receivedChunk struct {
	data []byte
	more bool
}

// orderedLane 拥有独立的交付顺序、累计确认和 KCP。Session 身份、密钥、
// 总驻留预算与接管 epoch 共用；一个通道的缺块不能阻挡另一个通道交付。
type orderedLane struct {
	tx                            []chunk
	txSeq, txAck                  uint64
	lastAck                       time.Time
	rxPending                     map[uint64]receivedChunk
	assembling                    [][]byte
	bulkTCPRescueThrough          uint64
	recvSeq, sentSeq, highestSent uint64
	ackPending                    bool
	kcp                           *kcp.KCP
	kcpNextSegment                uint32
}

// 统计真正交给 socket 的字节（含记录长度与密文），包括部分成功后返回错误的 I/O。
// 这里的进展只证明本机 socket I/O，不冒充对端业务已确认。
type trackedTCP struct {
	net.Conn
	read, written       atomic.Uint64
	lastRead, lastWrite atomic.Int64
}

func (t *trackedTCP) Read(p []byte) (int, error) {
	n, err := t.Conn.Read(p)
	if n > 0 {
		t.read.Add(uint64(n))
		t.lastRead.Store(time.Now().UnixNano())
	}
	return n, err
}
func (t *trackedTCP) Write(p []byte) (int, error) {
	n, err := t.Conn.Write(p)
	if n > 0 {
		t.written.Add(uint64(n))
		t.lastWrite.Store(time.Now().UnixNano())
	}
	return n, err
}

// 绕过观测包装把长度头和密文交给底层 TCP 的 writev，避免每条控制记录拆成小包。
// Buffers 不复制整个记录，实际成功字节（包括出错前的部分）仍计入同一计数。
func (t *trackedTCP) writeRecord(size, payload []byte) error {
	buffers := net.Buffers{size, payload}
	n, err := buffers.WriteTo(t.Conn)
	if n > 0 {
		t.written.Add(uint64(n))
		t.lastWrite.Store(time.Now().UnixNano())
	}
	return err
}

type incoming struct {
	link   byte
	packet []byte
	peer   net.Addr
	err    error
}

// Conn 是 Gate 看见的唯一连接。Link 故障只能进入切换状态机，不能直接调用 Gate 的 Closed。
// KCP 与 protector 由 run 独占；上层 Read/Write/Deadline 使用 mu，网络 I/O 不持 mu。
type Conn struct {
	orderedLane                 // 默认实时通道；Write 保持该通道内的字节顺序。
	bulk                        orderedLane
	mu                          sync.Mutex
	config                      Config
	mode                        Mode
	active                      Mode
	tcp                         net.Conn
	udp                         net.PacketConn
	ownUDP                      bool
	udpPeer                     net.Addr
	local, remote               net.Addr
	protect                     *protector
	budget                      *budget
	transportBytes              int
	startOnce                   sync.Once
	workers                     sync.WaitGroup
	listenerWait                *sync.WaitGroup
	txBytes                     int
	rx                          [][]byte
	rxOffset, rxBytes           int
	rxChunks                    int // 包含已就绪、乱序与等待消息尾块的所有接收块。
	readDeadline, writeDeadline time.Time
	changed                     chan struct{}
	wake                        chan struct{}
	input                       chan incoming
	tcpInput                    chan incoming
	tcpOutput                   chan []byte
	done                        chan struct{}
	stopped                     chan struct{}
	closeErr                    error
	onClose                     func()
	switches                    uint64
	kcpPending, kcpPeakPending  int
	kcpSent, kcpRetransmits     atomic.Uint64
	bulkTCPDisabled             bool // TCP 硬关闭后禁用；run 写入时持 mu，Stats 同锁读取。
	// 以下字段只由 run 访问。
	epoch               uint32
	tcpAlive            bool
	lastUDP, lastTCP    time.Time
	standbyProbePending bool
	udpFailed           bool
}

func (c *Conn) lane(id byte) *orderedLane {
	if id == laneBulk {
		return &c.bulk
	}
	return &c.orderedLane
}

// Stats 的 TCP 字节与时间为本地 socket I/O 进展；Session ACK/最老未确认年龄
// 单独统计。KCPPendingSegments 是 WaitSnd（排队加在途），不是拥塞窗口 cwnd。
// KCPSentSegments 包含重传，只有 Diagnostics=true 时启用逐 segment 计数。
type Stats struct {
	Mode                                  Mode
	Active                                Mode
	Switches                              uint64
	BulkTCPDisabled                       bool
	BulkTCPRescueThrough                  uint64
	UnacknowledgedBytes                   int
	BufferedReceiveBytes                  int
	OldestUnacknowledgedAge               time.Duration
	KCPPendingSegments                    int
	KCPPeakPendingSegments                int
	KCPSentSegments                       uint64
	KCPRetransmits                        uint64
	Diagnostics                           bool
	TCPBytesRead, TCPBytesWritten         uint64
	TCPLastReadUnixNS, TCPLastWriteUnixNS int64
	TCPLocalAddr, TCPRemoteAddr           string
	CloseCause                            string `json:",omitempty"`
}

func (c *Conn) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Stats{Mode: c.mode, Active: c.active, Switches: c.switches, BulkTCPDisabled: c.bulkTCPDisabled, BulkTCPRescueThrough: max(c.bulkTCPRescueThrough, c.bulk.bulkTCPRescueThrough), UnacknowledgedBytes: c.txBytes, BufferedReceiveBytes: c.rxBytes,
		KCPPendingSegments: c.kcpPending, KCPPeakPendingSegments: c.kcpPeakPending, KCPSentSegments: c.kcpSent.Load(), KCPRetransmits: c.kcpRetransmits.Load(), Diagnostics: c.config.Diagnostics}
	if len(c.tx) != 0 {
		s.OldestUnacknowledgedAge = time.Since(c.tx[0].queued)
	}
	if len(c.bulk.tx) != 0 {
		s.OldestUnacknowledgedAge = max(s.OldestUnacknowledgedAge, time.Since(c.bulk.tx[0].queued))
	}
	if tcp, ok := c.tcp.(*trackedTCP); ok {
		s.TCPBytesRead, s.TCPBytesWritten = tcp.read.Load(), tcp.written.Load()
		s.TCPLastReadUnixNS, s.TCPLastWriteUnixNS = tcp.lastRead.Load(), tcp.lastWrite.Load()
		s.TCPLocalAddr, s.TCPRemoteAddr = tcp.LocalAddr().String(), tcp.RemoteAddr().String()
	}
	if c.closeErr != nil {
		cause := c.closeErr
		// socket 的地址属于单独的诊断字段；关闭原因只保留底层错误，
		// 不混入 OpError 的本地/远端端点，也不记录业务内容或会话密钥。
		var op *net.OpError
		if errors.As(cause, &op) && op.Err != nil {
			cause = op.Err
		}
		s.CloseCause = cause.Error()
	}
	return s
}

func newConn(config Config, mode Mode, master []byte, server bool, tcp net.Conn, udp net.PacketConn, peer net.Addr, b *budget) (*Conn, error) {
	reserve := 0
	if tcp != nil {
		reserve = tcpRecordReserve
		tcp = &trackedTCP{Conn: tcp}
	}
	if !b.take(reserve) {
		return nil, ErrCapacity
	}
	now := time.Now()
	c := &Conn{config: config, mode: mode, active: mode, tcp: tcp, udp: udp, udpPeer: peer, protect: newProtector(master, server), budget: b, transportBytes: reserve, changed: make(chan struct{}), wake: make(chan struct{}, 1), input: make(chan incoming, 64), tcpInput: make(chan incoming), tcpOutput: make(chan []byte, tcpOutputCapacity), done: make(chan struct{}), stopped: make(chan struct{}), epoch: 1, tcpAlive: tcp != nil, lastUDP: now, lastTCP: now, orderedLane: orderedLane{lastAck: now}, bulk: orderedLane{lastAck: now}}
	if mode == Hybrid {
		c.active = UDP
	}
	if tcp != nil {
		c.local, c.remote = tcp.LocalAddr(), tcp.RemoteAddr()
	} else {
		c.local, c.remote = udp.LocalAddr(), peer
	}
	if mode != TCP {
		c.ensureKCP(laneRealtime)
	}
	return c, nil
}

// 大块 KCP 只在 UDP-only、TCP 失效或补发时按需建立，正常 Hybrid 大块仍走 TCP。
func (c *Conn) ensureKCP(id byte) *kcp.KCP {
	state := c.lane(id)
	if state.kcp != nil {
		return state.kcp
	}
	conv := binary.LittleEndian.Uint32(c.protect.id[:4]) ^ (uint32(id) << 31)
	state.kcp = kcp.NewKCP(conv, func(packet []byte, size int) {
		if c.udpPeer == nil || c.udpFailed {
			return
		}
		if c.config.Diagnostics {
			c.countLaneKCPSegments(state, packet[:size])
		}
		flags := byte(0)
		if id == laneBulk {
			flags = udpBulk
		}
		sealed := c.protect.sealRecord(linkUDP, flags, packet[:size])
		if sealed == nil {
			c.udpFailed = true
			return
		}
		if _, err := c.udp.WriteTo(sealed, c.udpPeer); err != nil {
			c.udpFailed = true
		}
	})
	state.kcp.SetMtu(1152) // 加上 AEAD 和会话头后，UDP payload 不超过 1200。
	state.kcp.WndSize(128, 128)
	state.kcp.NoDelay(1, 10, 2, 0) // 保留拥塞控制；即时发送仍受拥塞窗口和接收窗口限制。
	// 空刷新初始化 cwnd/周期时钟；此时没有数据，尚未把 Conn 交给 run。
	// 首次业务写入也能立即尝试发送，不靠关闭拥塞控制绕过初始窗口。
	state.kcp.Update()
	return state.kcp
}

// 仅诊断时解析公开 KCP output 回调的 segment 头；不读取 KCP 私有字段，
// 不把 WaitSnd 当成 cwnd。新 PUSH 序号单调递增，旧序号再次输出即重传。
func (c *Conn) countKCPSegments(packet []byte) { c.countLaneKCPSegments(&c.orderedLane, packet) }

func (c *Conn) countLaneKCPSegments(state *orderedLane, packet []byte) {
	for len(packet) >= kcp.IKCP_OVERHEAD {
		size := int(binary.LittleEndian.Uint32(packet[20:24]))
		if size > len(packet)-kcp.IKCP_OVERHEAD {
			return
		}
		if packet[4] == kcp.IKCP_CMD_PUSH {
			seq := binary.LittleEndian.Uint32(packet[12:16])
			c.kcpSent.Add(1)
			if int32(seq-state.kcpNextSegment) < 0 {
				c.kcpRetransmits.Add(1)
			} else {
				state.kcpNextSegment = seq + 1
			}
		}
		packet = packet[kcp.IKCP_OVERHEAD+size:]
	}
}
func (c *Conn) start() {
	c.startOnce.Do(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		// Listener.Close 可在握手 Ready 写出后、启动前关闭此连接；不能再
		// 启动新的网络读写，也不能让 Listener.Close 遗漏已登记的运行循环。
		if c.closeErr != nil {
			close(c.stopped)
			return
		}
		if c.listenerWait != nil {
			c.listenerWait.Add(1)
		}
		if c.tcp != nil {
			c.workers.Add(2)
			go func() { defer c.workers.Done(); c.readTCP() }()
			go func() { defer c.workers.Done(); c.writeTCP() }()
		}
		if c.ownUDP {
			c.workers.Add(1)
			go func() { defer c.workers.Done(); c.readOwnUDP() }()
		}
		go c.run()
	})
}
func (c *Conn) signalLocked() {
	close(c.changed)
	c.changed = make(chan struct{})
	select {
	case c.wake <- struct{}{}:
	default:
	}
}
func (c *Conn) feed(in incoming) {
	input := c.input
	if in.link == linkTCP {
		input = c.tcpInput
	}
	select {
	case input <- in:
	case <-c.done:
	}
}
func (c *Conn) feedUDP(packet []byte, peer net.Addr) {
	select {
	case <-c.done:
		return
	default:
	}
	// UDP 不因某个慢 Session 阻塞共享 socket；KCP 负责恢复被丢弃的包。
	select {
	case c.input <- incoming{link: linkUDP, packet: packet, peer: peer}:
	default:
	}
}
func (c *Conn) readTCP() {
	for {
		b, err := readRecord(c.tcp)
		if err != nil {
			c.feed(incoming{link: linkTCP, err: err})
			return
		}
		c.feed(incoming{link: linkTCP, packet: b})
	}
}
func (c *Conn) writeTCP() {
	for {
		select {
		case <-c.done:
			return
		case b := <-c.tcpOutput:
			_ = c.tcp.SetWriteDeadline(time.Now().Add(c.config.SessionTimeout))
			if err := writeRecord(c.tcp, b); err != nil {
				c.feed(incoming{link: linkTCP, err: err})
				return
			}
		}
	}
}

func (c *Conn) Close() error { c.closeWith(net.ErrClosed); return nil }
func (c *Conn) closeWith(err error) {
	c.mu.Lock()
	if c.closeErr != nil {
		c.mu.Unlock()
		return
	}
	c.closeErr = err
	c.budget.release(c.txBytes + c.rxBytes + c.transportBytes)
	c.tx, c.rx, c.rxPending, c.assembling = nil, nil, nil, nil
	c.bulk.tx, c.bulk.rxPending, c.bulk.assembling = nil, nil, nil
	c.rxChunks = 0
	c.txBytes, c.rxBytes, c.transportBytes = 0, 0, 0
	close(c.done)
	c.signalLocked()
	c.mu.Unlock()
	if c.tcp != nil {
		_ = c.tcp.Close()
	}
	if c.ownUDP {
		_ = c.udp.Close()
	}
	if c.onClose != nil {
		c.onClose()
	}
}
func (c *Conn) LocalAddr() net.Addr  { return c.local }
func (c *Conn) RemoteAddr() net.Addr { return c.remote }
func (c *Conn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline, c.writeDeadline = t, t
	c.signalLocked()
	return nil
}
func (c *Conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline = t
	c.signalLocked()
	return nil
}
func (c *Conn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeDeadline = t
	c.signalLocked()
	return nil
}

func waitChange(ctx context.Context, changed, done <-chan struct{}, deadline time.Time) error {
	var timer *time.Timer
	var timeout <-chan time.Time
	if !deadline.IsZero() {
		left := time.Until(deadline)
		if left <= 0 {
			return os.ErrDeadlineExceeded
		}
		timer = time.NewTimer(left)
		timeout = timer.C
		defer timer.Stop()
	}
	select {
	case <-changed:
		return nil
	case <-done:
		// 与 changed 一样只负责唤醒。调用方重新加锁读取首次 closeErr，
		// 否则同一次关闭会随机返回真实 EOF/timeout 或笼统的 ErrClosed。
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timeout:
		return os.ErrDeadlineExceeded
	}
}
func (c *Conn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for {
		c.mu.Lock()
		if c.closeErr != nil {
			err := c.closeErr
			c.mu.Unlock()
			return 0, err
		}
		if !c.readDeadline.IsZero() && !time.Now().Before(c.readDeadline) {
			c.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		if len(c.rx) > 0 {
			n := copy(p, c.rx[0][c.rxOffset:])
			c.rxOffset += n
			if c.rxOffset == len(c.rx[0]) {
				size := len(c.rx[0]) + messageHeader
				c.budget.release(size)
				c.rxBytes -= size
				c.rxChunks--
				c.rx[0] = nil
				c.rx = c.rx[1:]
				c.rxOffset = 0
				c.signalLocked()
			}
			c.mu.Unlock()
			return n, nil
		}
		changed, deadline := c.changed, c.readDeadline
		c.mu.Unlock()
		if err := waitChange(context.Background(), changed, c.done, deadline); err != nil {
			return 0, err
		}
	}
}
func (c *Conn) Write(p []byte) (int, error) {
	n, err := c.WriteMessage(p)
	return int(n), err
}

// WriteMessage 将 Gate 的帧头/正文作为一次原子写入接纳。分块跨 parts 边界，
// 避免小帧头单独占用 KCP 拥塞窗口；预算不足时不留下已入队的半帧。
// Hybrid 中总长 >=16KiB 的整次写入（含尾块）优先 TCP，仍保留实时通道的原有顺序。
func (c *Conn) WriteMessage(parts ...[]byte) (int64, error) {
	return c.writeMessage(laneRealtime, parts...)
}

// WriteBulkMessage 只接受完整的上层消息。它与 WriteMessage 各自有序，
// 跨通道没有先后保证；恢复的快照、追帧页和终止通知必须使用同一通道。
func (c *Conn) WriteBulkMessage(parts ...[]byte) (int64, error) {
	return c.writeMessage(laneBulk, parts...)
}

func (c *Conn) writeMessage(id byte, parts ...[]byte) (int64, error) {
	state := c.lane(id)
	length := 0
	for _, p := range parts {
		if len(p) > c.config.MaxBufferedBytes-length {
			return 0, ErrCapacity
		}
		length += len(p)
	}
	if length == 0 {
		return 0, nil
	}
	frames := (length + chunkSize - 1) / chunkSize
	cost := length + frames*messageHeader
	limit := c.config.MaxBufferedBytes
	if id == laneBulk {
		limit -= min(chunkSize+messageHeader, limit/4)
	}
	if cost > limit || frames > 4096 {
		return 0, ErrCapacity
	}
	for {
		c.mu.Lock()
		if c.closeErr != nil {
			err := c.closeErr
			c.mu.Unlock()
			return 0, err
		}
		if !c.writeDeadline.IsZero() && !time.Now().Before(c.writeDeadline) {
			c.mu.Unlock()
			return 0, os.ErrDeadlineExceeded
		}
		if c.txBytes+cost <= limit && len(c.tx)+len(c.bulk.tx)+frames <= 4096 {
			if !c.budget.take(cost) {
				c.mu.Unlock()
				return 0, ErrCapacity
			}
			if ^uint64(0)-state.txSeq < uint64(frames) {
				c.budget.release(cost)
				c.mu.Unlock()
				return 0, ErrProtocol
			}
			queued := time.Now()
			if len(state.tx) == 0 {
				// 空闲时间不占用首批新数据的交付确认期限。
				state.lastAck = queued
			}
			part, offset := 0, 0
			for left := length; left > 0; {
				data := make([]byte, min(left, chunkSize))
				for pos := 0; pos < len(data); {
					if offset == len(parts[part]) {
						part++
						offset = 0
						continue
					}
					n := copy(data[pos:], parts[part][offset:])
					pos += n
					offset += n
				}
				state.txSeq++
				state.tx = append(state.tx, chunk{seq: state.txSeq, data: data, queued: queued, tcpPreferred: id == laneBulk || length >= chunkSize, more: left > len(data)})
				left -= len(data)
			}
			c.txBytes += cost
			c.signalLocked()
			c.mu.Unlock()
			return int64(length), nil
		}
		changed, deadline := c.changed, c.writeDeadline
		c.mu.Unlock()
		if err := waitChange(context.Background(), changed, c.done, deadline); err != nil {
			return 0, err
		}
	}
}

// PaceWrites 给默认通道提供链路背压。只约束调用时已入队的前沿，
// 不等待后续并发写、不重排字节，也不表示对端业务已消费。允许最多四块
// payload 未确认（连同记录头最多 65664 字节），避免每块停等一个 RTT；
// 普通 Write 仍保留有界批量写契约。
func (c *Conn) PaceWrites(ctx context.Context) error {
	return c.paceLane(ctx, &c.orderedLane)
}

// PaceBulkWrites 不等待实时通道的确认；只限制本次大块写入前沿。
func (c *Conn) PaceBulkWrites(ctx context.Context) error {
	return c.paceLane(ctx, &c.bulk)
}

func (c *Conn) paceLane(ctx context.Context, state *orderedLane) error {
	c.mu.Lock()
	frontier := state.txSeq
	for {
		if err := ctx.Err(); err != nil {
			c.mu.Unlock()
			return err
		}
		if c.closeErr != nil {
			err := c.closeErr
			c.mu.Unlock()
			return err
		}
		remaining := 0
		for _, item := range state.tx {
			if item.seq > frontier {
				break
			}
			remaining += len(item.data) + messageHeader
		}
		if remaining <= 4*(chunkSize+messageHeader) {
			c.mu.Unlock()
			return nil
		}
		changed := c.changed
		c.mu.Unlock()
		if err := waitChange(ctx, changed, c.done, time.Time{}); err != nil {
			return err
		}
		c.mu.Lock()
	}
}

// 切换只改变承载链路，消息序号与 rx/tx/乱序队列原样保留。UDP 失效后单向降级，
// 一个 Session 一旦切到 TCP 就不自动切回，避免移动网络抖动反复切换。
func (c *Conn) switchTCP(now time.Time) error {
	if c.epoch == 2 {
		return nil
	}
	if c.mode != Hybrid || !c.tcpAlive {
		return errors.New("dualconn: UDP unavailable and no standby TCP")
	}
	c.epoch = 2
	c.sentSeq, c.bulk.sentSeq = 0, 0
	c.udpFailed = true
	c.kcp, c.bulk.kcp = nil, nil
	c.ackPending, c.bulk.ackPending = true, true
	c.lastTCP = now
	c.mu.Lock()
	c.kcpPending = 0
	c.active = TCP
	c.switches++
	// 新链路必须获得完整的续传确认期限，不能继承已耗尽的 UDP 等待。
	c.lastAck, c.bulk.lastAck = now, now
	c.mu.Unlock()
	// 先发送切换控制消息；即使队列暂满，下一条 epoch=2 DATA/PING 也携带相同屏障。
	c.sendTCP(message{kind: msgSwitch, epoch: 2, ack: c.recvSeq})
	return nil
}
func (c *Conn) sendTCP(m message) bool {
	if !c.tcpAlive {
		return false
	}
	// seal 只在队列有空位时调用，避免忙重试生成大量无效包。
	if len(c.tcpOutput) == cap(c.tcpOutput) {
		return false
	}
	b := c.protect.seal(linkTCP, encodeMessage(m))
	if b == nil {
		c.closeWith(ErrProtocol)
		return false
	}
	select {
	case c.tcpOutput <- b:
		return true
	default:
		return false
	}
}
func (c *Conn) send(m message) bool {
	if c.mode == TCP || c.epoch == 2 {
		return c.sendTCP(m)
	}
	// 服务端 Hybrid 先完成 TCP 握手，直到首个认证 UDP 包才知道 UDP 地址。
	// 提前 Send 会消耗 KCP 序号但 output 无处发送，后续消息被丢失首包阻塞到 RTO。
	if c.udpPeer == nil || c.kcp == nil || c.udpFailed {
		return false
	}
	if m.kind == msgAck || m.kind == msgPing || m.kind == msgPong {
		// 累计控制允许丢包与重复，后续控制或 DATA piggyback 会补上最新 ACK。
		// 它不能占 KCP 的可靠窗口，否则下行排队也会阻塞反向交付确认。
		b := c.protect.sealRecord(linkUDP, udpControl, encodeMessage(m))
		if b == nil {
			c.udpFailed = true
			return false
		}
		if _, err := c.udp.WriteTo(b, c.udpPeer); err != nil {
			c.udpFailed = true
			return false
		}
		return true
	}
	stream := c.ensureKCP(m.lane)
	if stream.WaitSnd() >= 128 {
		return false
	}
	return stream.Send(encodeMessage(m)) == 0
}
func (c *Conn) acknowledge(ack uint64, now time.Time) error {
	return c.acknowledgeLane(&c.orderedLane, ack, now)
}

func (c *Conn) acknowledgeLane(state *orderedLane, ack uint64, now time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closeErr != nil {
		return c.closeErr
	}
	if ack > state.highestSent {
		return ErrProtocol
	}
	if ack <= state.txAck {
		return nil
	}
	state.txAck = ack
	state.lastAck = now
	n := 0
	for n < len(state.tx) && state.tx[n].seq <= ack {
		size := len(state.tx[n].data) + messageHeader
		c.txBytes -= size
		c.budget.release(size)
		state.tx[n] = chunk{}
		n++
	}
	state.tx = state.tx[n:]
	c.signalLocked()
	return nil
}
func (c *Conn) receive(m message, link byte, now time.Time) error {
	if m.lane > laneBulk {
		return ErrProtocol
	}
	state := c.lane(m.lane)
	if m.kind == msgSwitch && (m.epoch != 2 || link != linkTCP || c.mode != Hybrid) {
		return ErrProtocol
	}
	if m.epoch == 2 {
		if link != linkTCP || c.mode != Hybrid {
			return ErrProtocol
		}
		if err := c.switchTCP(now); err != nil {
			return err
		}
	} else if c.epoch == 2 {
		return nil
	}
	if m.kind == msgData && m.epoch == 1 && ((c.mode == TCP && link != linkTCP) || (c.mode == UDP && link != linkUDP)) {
		return ErrProtocol
	}
	if err := c.acknowledgeLane(state, m.ack, now); err != nil {
		return err
	}
	switch m.kind {
	case msgData:
		if m.seq <= state.recvSeq {
			state.ackPending = true
			return nil
		}
		// 单链路自身有序；只有 Hybrid 允许不同承载的 DATA 越过缺口到达。
		// 限制序号距离和总块数，不能仅靠 payload 字节限制大量小块的开销。
		if m.seq-state.recvSeq > 4096 || (c.mode != Hybrid && m.seq != state.recvSeq+1) {
			return ErrProtocol
		}
		c.mu.Lock()
		size := len(m.payload) + messageHeader
		if c.closeErr != nil {
			err := c.closeErr
			c.mu.Unlock()
			return err
		}
		if previous, ok := state.rxPending[m.seq]; ok {
			c.mu.Unlock()
			if previous.more != m.more || !bytes.Equal(previous.data, m.payload) {
				return ErrProtocol
			}
			state.ackPending = true
			return nil
		}
		if c.rxBytes+size > c.config.MaxBufferedBytes || c.rxChunks >= 4096 || !c.budget.take(size) {
			c.mu.Unlock()
			return ErrCapacity
		}
		data := bytes.Clone(m.payload)
		c.rxBytes += size
		c.rxChunks++
		if m.seq == state.recvSeq+1 {
			c.appendReceived(state, receivedChunk{data: data, more: m.more})
			state.recvSeq = m.seq
			// 已付费的乱序块转交 Read，不重复申请/释放预算。
			for state.recvSeq != ^uint64(0) {
				next, ok := state.rxPending[state.recvSeq+1]
				if !ok {
					break
				}
				delete(state.rxPending, state.recvSeq+1)
				c.appendReceived(state, next)
				state.recvSeq++
			}
			c.signalLocked()
		} else {
			if state.rxPending == nil {
				state.rxPending = make(map[uint64]receivedChunk)
			}
			state.rxPending[m.seq] = receivedChunk{data: data, more: m.more}
		}
		// ACK 永远只表示连续前缀；收到缺口后的块也可重发此前的累计 ACK。
		state.ackPending = true
		c.mu.Unlock()
	case msgPing:
		// 主备各自探活，不能用 TCP 的活跃掩盖 UDP 黑洞。
		reply := message{kind: msgPong, epoch: c.epoch, ack: state.recvSeq, lane: m.lane}
		if link == linkTCP {
			c.sendTCP(reply)
		} else {
			c.send(reply)
		}
	case msgPong:
		if link == linkTCP {
			c.standbyProbePending = false
		}
	case msgClose:
		return io.EOF
	}
	return nil
}

// 收齐一次写入再交给 Read，防止大消息的一半与另一通道的小消息交错。
// 只移动已计费块的所有权，不复制整份消息；总接收预算包含这里的半消息。
func (c *Conn) appendReceived(state *orderedLane, part receivedChunk) {
	state.assembling = append(state.assembling, part.data)
	if !part.more {
		c.rx = append(c.rx, state.assembling...)
		state.assembling = nil
	}
}

func (c *Conn) handle(in incoming, now time.Time) error {
	if in.err != nil {
		if in.link == linkTCP {
			c.tcpAlive = false
			if c.mode == TCP || c.epoch == 2 {
				return in.err
			}
			// UDP 尚可用时，TCP EOF 不能直接终止逻辑连接。原交付期限仍有效。
			c.disableBulkTCP()
			return nil
		}
		c.udpFailed = true
		return nil
	}
	if in.link == linkUDP && (c.epoch == 2 || c.kcp == nil) {
		return nil
	}
	payload, ok := c.protect.open(in.link, in.packet)
	if !ok {
		if in.link == linkTCP {
			return ErrProtocol
		}
		return nil
	}
	flags := in.packet[5]
	if flags != 0 && ((flags != udpControl && flags != udpBulk) || in.link != linkUDP) {
		return ErrProtocol
	}
	if in.link == linkTCP {
		c.lastTCP = now
		m, err := decodeMessage(payload)
		if err != nil {
			return err
		}
		return c.receive(m, in.link, now)
	}
	if c.udpPeer == nil {
		c.udpPeer = in.peer
	} else if c.udpPeer.String() != in.peer.String() {
		return nil
	}
	if flags == udpControl {
		m, err := decodeMessage(payload)
		if err != nil {
			return err
		}
		if m.epoch != 1 || (m.kind != msgAck && m.kind != msgPing && m.kind != msgPong) {
			return ErrProtocol
		}
		c.lastUDP = now
		return c.receive(m, linkUDP, now)
	}
	id := byte(laneRealtime)
	if flags == udpBulk {
		id = laneBulk
	}
	stream := c.ensureKCP(id)
	if stream.Input(payload, kcp.IKCP_PACKET_REGULAR, true) < 0 {
		return nil
	}
	c.lastUDP = now
	for c.epoch == 1 {
		size := stream.PeekSize()
		if size < 0 {
			break
		}
		if size > messageHeader+chunkSize {
			return ErrProtocol
		}
		b := make([]byte, size)
		if stream.Recv(b) != size {
			return ErrProtocol
		}
		m, err := decodeMessage(b)
		if err != nil {
			return err
		}
		if m.lane != id {
			return ErrProtocol
		}
		if err = c.receive(m, in.link, now); err != nil {
			return err
		}
	}
	return nil
}

// disableBulkTCP 只在 epoch1 的 TCP 硬关闭时使用。本 Session 不再被 ACK-only
// 停滞选中；所有未确认块按原序号重放 KCP，旧 TCP 迟到包由接收去重处理。
// 不延长 lastAck，避免两条链路轮流失效导致交付期限无限续期。
func (c *Conn) disableBulkTCP() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bulkTCPDisabled {
		return
	}
	c.bulkTCPDisabled = true
	c.sentSeq, c.bulk.sentSeq = 0, 0
}

// rescueBulkTCP 对 TCP 软停滞只补发当前有界前沿，不把暂时拥塞变成永久降级。
// 每个序号最多进入一次补发范围；前沿后的新 bulk 仍可提交 TCP。
// 不释放未确认所有权、不更新 lastAck，也不改变 PaceWrites 的确认条件。
func (c *Conn) rescueBulkTCP(through uint64) { c.rescueLaneTCP(&c.orderedLane, through) }

func (c *Conn) rescueLaneTCP(state *orderedLane, through uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if through <= state.bulkTCPRescueThrough {
		return
	}
	state.bulkTCPRescueThrough = through
	state.sentSeq = 0
}

func (c *Conn) pump(now time.Time) error {
	if c.mode != TCP && c.epoch == 1 && (c.udpFailed || now.Sub(c.lastUDP) >= c.config.FailoverTimeout) {
		if c.mode == Hybrid {
			if err := c.switchTCP(now); err != nil {
				return err
			}
		} else if c.udpFailed || now.Sub(c.lastUDP) >= c.config.SessionTimeout {
			return errors.New("dualconn: UDP session timeout")
		}
	}
	if (c.mode == TCP || c.epoch == 2) && now.Sub(c.lastTCP) >= c.config.SessionTimeout {
		return errors.New("dualconn: TCP session timeout")
	}
	for id := byte(laneRealtime); id <= laneBulk; id++ {
		state := c.lane(id)
		fresh, err := c.pumpLane(state, id, now)
		if err != nil {
			return err
		}
		if state.kcp != nil {
			if fresh {
				state.kcp.Flush()
			} else {
				state.kcp.Update()
			}
		}
	}
	pending := 0
	for _, state := range []*orderedLane{&c.orderedLane, &c.bulk} {
		if state.kcp != nil {
			pending += state.kcp.WaitSnd()
		}
	}
	c.mu.Lock()
	c.kcpPending = pending
	c.kcpPeakPending = max(c.kcpPeakPending, pending)
	c.mu.Unlock()
	return nil
}

func (c *Conn) pumpLane(state *orderedLane, id byte, now time.Time) (bool, error) {
	c.mu.Lock()
	pending := append([]chunk(nil), state.tx...)
	lastAck := state.lastAck
	c.mu.Unlock()
	if len(pending) != 0 {
		// 已提交的前沿按实际链路归因；尚未提交的前沿按计划链路归因，
		// TCP 输出队列满同样不能误判为 UDP 停滞。后面的 bulk 不参与归因。
		if c.mode == Hybrid && c.epoch == 1 && now.Sub(lastAck) >= c.config.FailoverTimeout {
			head := pending[0]
			headTCP := head.sentTCP
			if head.seq > state.sentSeq {
				headTCP = head.tcpPreferred && c.tcpAlive
			}
			// 已在补发范围内的缺口不再次补发或因 ACK-only 立即改选 TCP；
			// 它仍受原交付期限限制，真正 UDP 失活则由上面的 epoch2 接管处理。
			if !c.bulkTCPDisabled && head.seq > state.bulkTCPRescueThrough {
				if headTCP {
					c.rescueLaneTCP(state, pending[len(pending)-1].seq)
				} else if c.tcpAlive {
					if err := c.switchTCP(now); err != nil {
						return false, err
					}
					lastAck = now // epoch2 接管延续已有的一次完整续传期限。
				}
			}
		}
		if now.Sub(lastAck) >= c.config.SessionTimeout {
			return false, errors.New("dualconn: delivery acknowledgement timeout")
		}
	}
	if state.ackPending && c.send(message{kind: msgAck, epoch: c.epoch, ack: state.recvSeq, lane: id}) {
		state.ackPending = false
	}
	newKCPData := false
	for index, item := range pending {
		if item.seq <= state.sentSeq {
			continue
		}
		m := message{kind: msgData, epoch: c.epoch, seq: item.seq, ack: state.recvSeq, payload: item.data, lane: id, more: item.more}
		viaTCP := c.mode == TCP || c.epoch == 2 || (c.mode == Hybrid && item.tcpPreferred && item.seq > state.bulkTCPRescueThrough && c.tcpAlive && !c.bulkTCPDisabled)
		var sent bool
		if viaTCP {
			sent = c.sendTCP(m)
		} else {
			sent = c.send(m)
		}
		if !sent {
			break // 不越过尚未提交的序号，最高已发序号仍是合法累计 ACK 上界。
		}
		newKCPData = newKCPData || !viaTCP
		state.sentSeq = item.seq
		state.highestSent = max(state.highestSent, item.seq)
		c.mu.Lock()
		// run 独占 ACK 删除；此处并发 Write 只追加，Close 则清空整个队列。
		if c.closeErr == nil {
			state.tx[index].sentTCP = viaTCP
		}
		c.mu.Unlock()
	}
	return newKCPData, nil
}

func (c *Conn) run() {
	defer func() {
		c.workers.Wait()
		// 停止后不让被应用保留的 Conn 继续持有 KCP 窗口和 TCP 密文队列。
		c.kcp, c.bulk.kcp = nil, nil
		for len(c.tcpOutput) != 0 {
			<-c.tcpOutput
		}
		close(c.stopped)
		if c.listenerWait != nil {
			c.listenerWait.Done()
		}
	}()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	nextProbe := time.Now()
	// 最小 100ms 切换档位也要保留多个探活机会，不能让探活周期等于判死期限。
	probeInterval := min(100*time.Millisecond, c.config.FailoverTimeout/4)
	for {
		select {
		case <-c.done:
			return
		case in := <-c.tcpInput:
			if err := c.handle(in, time.Now()); err != nil {
				c.closeWith(err)
				return
			}
		case in := <-c.input:
			if err := c.handle(in, time.Now()); err != nil {
				c.closeWith(err)
				return
			}
		case <-c.wake:
		case <-tick.C:
		}
		now := time.Now()
		if err := c.pump(now); err != nil {
			c.closeWith(err)
			return
		}
		if !now.Before(nextProbe) {
			ping := message{kind: msgPing, epoch: c.epoch, ack: c.recvSeq}
			if c.mode == TCP || c.epoch == 2 || now.Sub(c.lastUDP) >= probeInterval || c.udpPeer == nil {
				c.send(ping)
			}
			// 备用 TCP 只保留一条未应答探活。TCP 自己负责可靠重传，
			// 再追加探活只会让接管数据排在更多失效的旧控制记录后面。
			if c.mode == Hybrid && c.epoch == 1 && c.tcpAlive && !c.standbyProbePending {
				c.standbyProbePending = c.sendTCP(ping)
			}
			nextProbe = now.Add(probeInterval)
		}
	}
}
