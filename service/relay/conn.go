package relay

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// conn 是一条客户端连接。
//
// 读 goroutine（Server.serveConn）独占 reader、account 之后的读循环与三个限额桶；slot 由 room 在锁内写入，
// 写入发生在读循环开始之前，之后不再改变（顶号是换一条新的 conn）。
// 写 goroutine（writeLoop）是唯一写 socket 的地方：发送队列由 mu 保护，计数包含已取走、正在写的那一批，
// 所以上限就是这条连接最多驻留的帧数与字节数；放不下时断开这一条连接，放帧的一方（房间、别的连接）从不等待。
type conn struct {
	server  *Server
	netConn net.Conn
	reader  *bufio.Reader
	account string
	claims  token.Claims // 首帧验签并核对协商之后才设置；之后只读
	slot    uint32

	frames, roomFrames, roomBytes bucket
	fc                            *frameConnection // 仅协商 FC1 时分配；发布后由 room.mu 保护

	assembly       wire.DeliveryAssembler // 一条连接一个上行组装器，仅读循环访问，绝不转移给重连席位
	assembling     bool
	assemblyVoid   bool // 组装期间任期或读权变了：这笔基线收齐后不提交，只回执
	assemblyDrop   bool // 这一笔超过期限已作废并回执：不再缓冲，剩下的片照序收下丢掉，直到收完或新的一笔从 offset=0 开始
	assemblyTotal  uint32
	assemblyGot    uint32 // 这一笔声明的总长和已按序收到的字节，作废后靠它们核对剩下的片
	assemblyStart  deliveryAssemblyTerm
	assemblyUntil  time.Time
	rightsRevision atomic.Uint64 // 退权能与读线程交错；一笔基线不能跨退权沿用旧授权

	// 空闲检测不用读期限：WebSocket 接入（coder/websocket 的 NetConn）在读期限到期时直接关掉整条连接，relay 就来不及
	// 告诉客户端原因。改由计时器检查最后一帧的时间，超时走 finish（先发 Closed{idle_timeout} 再关），TCP 与 WebSocket 一样。
	lastFrame atomic.Int64 // 最近一帧（或开始计时）的 UnixNano
	idleLimit atomic.Int64 // 当前的空闲上限：令牌阶段是 AuthTimeout，进房后是 IdleTimeout
	idleTimer *time.Timer

	// changingSeen 是这条连接最近一次收到 host_changing 时房间的 changeGen（由 room.mu 保护）：每次换 host 最多一条。
	changingSeen uint64
	// 只有本连接读线程能写，且只在 room.mu 内、Accept 成功排队后设为 true。
	// 读线程分流上行；房间持同一把锁选择下行头。新连接（即使同一槽位）从 false 开始。
	shortHeader bool

	mu           sync.Mutex
	queue        [][]byte       // 原协议路径
	deliveryQ    *deliveryQueue // 仅已协商的连接；与 queue 同受 mu 保护
	queuedFrames int
	queuedBytes  int
	// restoreDrained 是候选恢复的续页回调（onRestoreDrained）；写线程在恢复帧写完后取走并调用一次。
	restoreDrained func()
	closing        bool
	reason         wire.RelayReason // 第一次 finish 的原因，离房通知与报告用它
	wake           chan struct{}
	writerDone     chan struct{}
}

func newConn(s *Server, netConn net.Conn) *conn {
	cfg := s.config
	return &conn{server: s, netConn: netConn, reader: bufio.NewReader(netConn),
		frames: newBucket(cfg.FramesPerSecond), roomFrames: newBucket(cfg.RoomFramesPerSecond), roomBytes: newBucket(cfg.RoomBytesPerSecond),
		wake: make(chan struct{}, 1), writerDone: make(chan struct{})}
}

const deliveryHello = "DL1\n"

// readToken 在占用席位、访问 lobby 之前把首帧协商与签名策略绑定。裸 rt2 和带 DL1 的 rt1 都不能降级进房。
func (c *conn) readToken() (token.Claims, wire.RelayReason) {
	cfg := c.server.config
	c.watchIdle(cfg.AuthTimeout)
	first, err := c.reader.Peek(1)
	if err != nil {
		return token.Claims{}, readFailure(err)
	}
	if first[0] != 'R' { // 令牌始终是 RS；不能为一个完整的四字节短帧再等十二字节
		return token.Claims{}, wire.RelayReasonProtocol
	}
	p, err := wire.ReadRelay(c.reader, token.MaxBytes+len(frameHello)+len(deliveryHello))
	if err != nil {
		return token.Claims{}, readFailure(err)
	}
	if p.RelayChannel() != wire.RelayNone || p.MsgID != 0 {
		return token.Claims{}, wire.RelayReasonProtocol
	}
	hello, fc := strings.CutPrefix(string(p.Payload), frameHello)
	signed, negotiated := strings.CutPrefix(hello, deliveryHello)
	if len(signed) > token.MaxBytes {
		return token.Claims{}, wire.RelayReasonFrameTooBig
	}
	claims, err := token.Verify(cfg.TokenKey, signed, cfg.Instance, c.server.now())
	if err != nil || fc != (claims.FramePolicy != "") || negotiated != (claims.Delivery != "") {
		return token.Claims{}, wire.RelayReasonTokenRejected
	}
	c.mu.Lock()
	if c.closing { // 验签期间已超时或停机，不能重新开一条写队列
		reason := c.reason
		c.mu.Unlock()
		return token.Claims{}, reason
	}
	c.account, c.claims = claims.Account, claims
	if fc {
		c.fc = newFrameConnection()
	}
	if negotiated {
		c.deliveryQ = new(deliveryQueue)
	}
	c.mu.Unlock()
	c.idleLimit.Store(int64(cfg.IdleTimeout))
	c.touch()
	c.idleTimer.Reset(cfg.IdleTimeout) // 上限可能比 AuthTimeout 短：按新上限重新计时
	return claims, wire.RelayReasonNone
}

// readLoop 逐帧读、扣限额、按通道交给房间，返回连接结束的原因。
func (c *conn) readLoop(r *room) wire.RelayReason {
	for {
		p, err := c.readFrame()
		if err != nil {
			return readFailure(err)
		}
		if c.claims.Delivery != "" || c.fc != nil { // 慢席的终帧在写线程排队期间也不再处理后续上行
			c.mu.Lock()
			closing, reason := c.closing, c.reason
			c.mu.Unlock()
			if closing {
				return reason
			}
		}
		now := time.Now()
		if r != nil && r.managedUntil != 0 && c.server.now().Unix() >= r.managedUntil {
			r.close(wire.RelayReasonRoomClosed)
			return wire.RelayReasonRoomClosed
		}
		if reason := c.expireAssembly(r, c.server.now()); reason != wire.RelayReasonNone {
			return reason
		}
		c.lastFrame.Store(now.UnixNano())
		if !c.frames.take(now, 1) {
			return wire.RelayReasonRateLimited
		}
		if p == nil { // 超大的快照或转交：载荷已丢掉、已回 Rejected{too_big}，连接保留
			continue
		}
		if r != nil && r.clock != nil {
			ch := p.RelayChannel()
			if r.delivery != nil && (ch == wire.RelayGame || ch == wire.RelayRoom) {
				// Combined sessions have no raw data lane, even for an unregistered ID.
				return wire.RelayReasonProtocol
			}
			if r.frameData(c, p) {
				continue
			}
		}
		switch p.RelayChannel() {
		case wire.RelayGame:
			if c.claims.Delivery != "" {
				return wire.RelayReasonProtocol
			}
			r.forwardGame(c, p)
		case wire.RelayRoom:
			// 房间通道超出自己的限额只丢这一帧，不断开：语音的突发不能把游戏连接拖下线。
			if c.roomFrames.ready(now, 1) && c.roomBytes.ready(now, len(p.Payload)) {
				c.roomFrames.tokens--
				c.roomBytes.tokens -= float64(len(p.Payload))
				r.forwardRoom(c, p)
			}
		case wire.RelayControl:
			if reason := c.control(r, p); reason != wire.RelayReasonNone {
				return reason
			}
		default: // 第二个令牌帧
			return wire.RelayReasonProtocol
		}
	}
}

// readFrame 读一帧。快照与转交帧的载荷上限是 snapshot_max_bytes（快照另加 8 字节 seq）：超过它但不到两倍时，
// 丢掉载荷、回 Rejected{too_big}、返回 nil 帧，连接保留（超限拒收并告诉房主）；再大的按超大帧断开。
// 其余帧的上限是 MaxPayloadBytes。上限在申请载荷内存之前按帧头检查。
func (c *conn) readFrame() (*wire.Packet, error) {
	cfg := c.server.config
	first, err := c.reader.Peek(1)
	if err != nil {
		return nil, err
	}
	if first[0] != 'R' {
		if !c.shortHeader {
			return nil, wire.ErrInvalidPacket
		}
		return wire.ReadRelayShort(c.reader, cfg.MaxPayloadBytes)
	}
	head, err := c.reader.Peek(wire.HeaderSize)
	if err != nil {
		return nil, err
	}
	hard := stateFrameHardLimit(cfg)
	h, err := wire.ParseRelayHeader(head, max(cfg.MaxPayloadBytes, hard))
	if err != nil {
		return nil, err
	}
	limit := cfg.MaxPayloadBytes
	if h.RelayChannel() == wire.RelayControl && (h.MsgID == wire.RelayOpSnapshot || h.MsgID == wire.RelayOpTransfer) {
		limit = stateFrameLimit(cfg)
		if size := int(h.PayloadSize); size > limit && size <= hard {
			return nil, c.discardOversizedState(h)
		}
	}
	if int(h.PayloadSize) > limit {
		return nil, wire.ErrPacketTooBig
	}
	if h.RelayChannel() == wire.RelayControl {
		switch h.MsgID {
		case frameBegin, frameCut, frameKey:
			return nil, wire.ErrInvalidPacket
		case frameInput, frameCheckpoint, frameSync:
			if c.fc == nil || h.Seq != 0 || h.PayloadSize < 16 || (h.MsgID == frameSync && h.PayloadSize != 16) {
				return nil, wire.ErrInvalidPacket
			}
			if (h.MsgID == frameInput && h.PayloadSize > 16+frameInputBytes) || (h.MsgID == frameCheckpoint && int(h.PayloadSize)-16 > min(frameKeyBytes, cfg.SnapshotMaxBytes)) {
				return nil, c.discardOversizedFrame(h)
			}
		}
	}
	return wire.ReadRelay(c.reader, limit)
}

// discardOversizedState 丢掉一帧超大的快照或转交（不进内存），回 Rejected{too_big}。快照的 seq 带回去，
// 房主据此知道是哪一份被拒。
func (c *conn) discardOversizedState(h wire.Header) error {
	if _, err := c.reader.Discard(wire.HeaderSize); err != nil {
		return err
	}
	body, seq := int(h.PayloadSize), uint64(0)
	if h.MsgID == wire.RelayOpSnapshot {
		var raw [8]byte
		if _, err := io.ReadFull(c.reader, raw[:]); err != nil {
			return err
		}
		seq, body = binary.BigEndian.Uint64(raw[:]), body-8
	}
	if _, err := c.reader.Discard(body); err != nil {
		return err
	}
	c.enqueueControl(wire.RelayOpRejected, 0, wire.EncodeRelayRejected(wire.RelayRejected{Op: h.MsgID, Code: wire.RelayRejectTooBig, Seq: seq}))
	return nil
}

// stateFrameLimit 是快照或转交帧的载荷上限：状态字节不超过 SnapshotMaxBytes，再加 8 字节头（快照的 seq、转交的 epoch）；
// stateFrameHardLimit 是两倍于状态上限的硬顶（超过就断开）。
func stateFrameLimit(cfg Config) int { return cfg.SnapshotMaxBytes + 8 }

func stateFrameHardLimit(cfg Config) int { return 2*cfg.SnapshotMaxBytes + 8 }

// control 处理客户端发来的控制帧。踢人、禁言、转交、候选顺序、快照只认当前房主，host_ready 只认当前候选
// （都在 room 里核对）；前台上报只检查格式、转给房主；不认识的操作码丢弃，留给以后的协议扩展。
func (c *conn) control(r *room, p *wire.Packet) wire.RelayReason {
	switch p.MsgID {
	case frameInput, frameCheckpoint, frameSync:
		if c.fc == nil || r == nil || r.clock == nil || p.Seq != 0 {
			return wire.RelayReasonProtocol
		}
		return r.frameControl(c, p)
	case frameBegin, frameCut, frameKey:
		return wire.RelayReasonProtocol // 下行控制帧不能冒充上行
	case wire.RelayOpShortOffer, wire.RelayOpShortAccept:
		if !c.server.config.ShortHeader || r.delivery != nil {
			return wire.RelayReasonNone // 与旧服务一样忽略扩展；DL1 不参与
		}
		if p.MsgID != wire.RelayOpShortOffer || p.Seq != 0 || len(p.Payload) != 1 || p.Payload[0] != 1 {
			return wire.RelayReasonProtocol
		}
		// readLoop 始于入房成功（Welcome 已排队）之后。Accept 与所有定向下行共享房锁。
		r.mu.Lock()
		if !r.closed && r.members[c.slot] == c && !c.shortHeader {
			c.shortHeader = c.enqueueControl(wire.RelayOpShortAccept, 0, []byte{1})
		}
		r.mu.Unlock()
	case wire.RelayOpDeliveryDown, wire.RelayOpDeliveryChunkDown: // 下行操作码绝不作为上行解释
		return wire.RelayReasonProtocol
	case wire.RelayOpDeliveryChunkUp: // 大基线上行；RS 单片仍由 readFrame 检查正常 MaxPayloadBytes
		if c.claims.Delivery == "" || p.Seq != 0 {
			return wire.RelayReasonProtocol
		}
		return c.deliveryChunk(r, p.Payload)
	case wire.RelayOpDeliveryUp:
		if c.claims.Delivery == "" || p.Seq != 0 {
			return wire.RelayReasonProtocol
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err != nil {
			return wire.RelayReasonProtocol
		}
		return r.handleDelivery(c, m)
	case wire.RelayOpPing:
		if len(p.Payload) > wire.RelayMaxPingBytes {
			return wire.RelayReasonProtocol
		}
		c.enqueueControl(wire.RelayOpPong, 0, p.Payload)
	case wire.RelayOpKick:
		r.kick(c, p.Seq)
	case wire.RelayOpMute:
		if len(p.Payload) != 1 || p.Payload[0] > 1 {
			return wire.RelayReasonProtocol
		}
		r.mute(c, p.Seq, p.Payload[0] == 1)
	case wire.RelayOpTransfer:
		transfer, err := wire.DecodeRelayTransfer(p.Payload)
		if err != nil {
			return wire.RelayReasonProtocol
		}
		r.transfer(c, p.Seq, transfer)
	case wire.RelayOpLeave:
		return wire.RelayReasonLeft
	case wire.RelayOpSuccessors:
		slots, err := wire.DecodeRelaySuccessors(p.Payload)
		if err != nil {
			return wire.RelayReasonProtocol
		}
		r.setSuccessors(c, slots)
	case wire.RelayOpSnapshot:
		snapshot, err := wire.DecodeRelaySnapshot(p.Payload)
		if err != nil {
			return wire.RelayReasonProtocol
		}
		r.storeSnapshot(c, snapshot)
	case wire.RelayOpHostReady:
		epoch, err := wire.DecodeRelayEpoch(p.Payload)
		if err != nil {
			return wire.RelayReasonProtocol
		}
		if c.claims.Delivery == "" { // DL1 候选必须用带恢复水位的 Ready，旧帧不能解冻
			r.hostReady(c, epoch)
		}
	case wire.RelayOpPresence:
		if _, err := wire.DecodeRelayPresence(p.Payload); err != nil {
			return wire.RelayReasonProtocol
		}
		r.presence(c, p.Payload)
	}
	return wire.RelayReasonNone
}

// deliveryAssemblyTerm 防止客户端预写“未来任期”的基线，等切主后才补最后一片；
// 同一连接的普通帧（例如 Ping）可交错，不保留首片时的写权来代替最终的房间鉴权。
type deliveryAssemblyTerm struct {
	epoch, change, generation, rights uint64
	host                              bool
}

// deliveryChunk 收一片上行大基线。一笔基线只在同一个任期、同一份读权下收齐才交给房间；组装期间房间那边
// 变了（换主、房主掉线进宽限期、这条连接被移出某个组）不是这条连接的协议错误：这笔基线作废，剩下的分片
// 照收不用，收齐后回执说明，连接保留。分片序列本身不合法、基线写的不是首片时的任期、成员上传检查点才断开。
// expireAssembly 结束一笔从首片起超过期限还没收齐的上行基线：放掉缓冲，回执 timeout，连接保留——弱网上行慢
// 不是协议错误，客户端对 protocol 不重连。这一笔剩下的片由 deliveryChunk 照序收下丢掉，不再占缓冲。
func (c *conn) expireAssembly(r *room, now time.Time) wire.RelayReason {
	if !c.assembling || now.Before(c.assemblyUntil) {
		return wire.RelayReasonNone
	}
	c.assembly.Reset()
	c.assembling, c.assemblyDrop = false, true
	return r.voidDelivery(c, "", "timeout")
}

// chunkSpan 读一片声明的总长、offset 和片段长度（片头格式见 wire.SplitDelivery）。完整校验仍由组装器做。
func chunkSpan(p []byte) (total, off, n uint32, ok bool) {
	if len(p) <= wire.DeliveryChunkHeaderSize {
		return 0, 0, 0, false
	}
	total, off = binary.BigEndian.Uint32(p[2:6]), binary.BigEndian.Uint32(p[6:10])
	n = uint32(len(p) - wire.DeliveryChunkHeaderSize)
	return total, off, n, off <= total && n <= total-off
}

func (c *conn) deliveryChunk(r *room, payload []byte) wire.RelayReason {
	r.mu.Lock()
	seated := !r.closed && r.members[c.slot] == c && r.matchesDelivery(c.claims)
	stable := r.phase == phaseStable
	term := deliveryAssemblyTerm{epoch: r.epoch, change: r.changeGen, generation: c.claims.Generation, rights: c.rightsRevision.Load(), host: r.host == c}
	r.mu.Unlock()
	if !seated {
		return wire.RelayReasonProtocol
	}
	now := c.server.now()
	if reason := c.expireAssembly(r, now); reason != wire.RelayReasonNone {
		return reason
	}
	total, off, n, sized := chunkSpan(payload)
	if c.assemblyDrop {
		if sized && off != 0 {
			if total != c.assemblyTotal || off != c.assemblyGot {
				return wire.RelayReasonProtocol
			}
			c.assemblyGot += n
			c.assemblyDrop = c.assemblyGot < total
			return wire.RelayReasonNone
		}
		c.assemblyDrop = false // 新的一笔从 offset=0 开始；格式不对的片由下面的组装器按协议错误处理
	}
	if !c.assembling {
		c.assemblyStart, c.assemblyUntil, c.assemblyVoid = term, now.Add(wire.DeliveryAssemblyTimeout), false
		c.assemblyTotal, c.assemblyGot = total, 0
	}
	if !stable || c.assemblyStart != term {
		c.assemblyVoid = true
	}
	cfg := c.server.config
	full, err := c.assembly.Push(payload, min(wire.DeliveryMaxAssembly, cfg.SnapshotMaxBytes+8192), now)
	if err != nil {
		return wire.RelayReasonProtocol
	}
	c.assemblyGot += n
	c.assembling = full == nil
	if c.assembling {
		return wire.RelayReasonNone
	}
	start := c.assemblyStart
	m, err := wire.DecodeDelivery(full)
	if err != nil || (m.Kind != wire.DeliveryLatest && m.Kind != wire.DeliveryCheckpoint) ||
		m.Meta.Generation != start.generation || m.Meta.Epoch != start.epoch || (m.Kind == wire.DeliveryCheckpoint && !start.host) {
		return wire.RelayReasonProtocol
	}
	if c.assemblyVoid {
		return r.voidDelivery(c, m.Meta.Request, "")
	}
	// 房间在实际裁决/提交的锁内再验当下的连接、任期、策略和受众。
	return r.handleDelivery(c, m)
}

// watchIdle 开始空闲检测：limit 内没有新帧就 finish(RelayReasonIdleTimeout)。计时器每个上限周期最多触发一次。
func (c *conn) watchIdle(limit time.Duration) {
	c.idleLimit.Store(int64(limit))
	c.touch()
	c.idleTimer = time.AfterFunc(limit, c.checkIdle)
}

func (c *conn) touch() { c.lastFrame.Store(time.Now().UnixNano()) }

// setIdleLimit 换空闲上限（成为房主时换成 HostIdleTimeout，降为成员时换回 IdleTimeout），按最后一帧的时间重新计时。
// 由房间在锁内调用；计时器在令牌阶段就已建好。
func (c *conn) setIdleLimit(limit time.Duration) {
	c.idleLimit.Store(int64(limit))
	if c.idleTimer != nil {
		c.idleTimer.Reset(max(limit-time.Since(time.Unix(0, c.lastFrame.Load())), 0))
	}
}

func (c *conn) checkIdle() {
	c.mu.Lock()
	closing := c.closing
	c.mu.Unlock()
	if closing {
		return
	}
	limit := time.Duration(c.idleLimit.Load())
	idle := time.Since(time.Unix(0, c.lastFrame.Load()))
	if idle >= limit {
		c.finish(wire.RelayReasonIdleTimeout, true)
		return
	}
	c.idleTimer.Reset(limit - idle)
}

// enqueueControl 往发送队列放一个 relay 生成的控制帧。
func (c *conn) enqueueControl(op, slot uint32, payload []byte) bool {
	data, err := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Seq: slot, Payload: payload}}, max(len(payload), 1))
	return err == nil && c.enqueueFrame(data, deliveryControl)
}

// enqueue 把一帧编码好的字节放进发送队列，不阻塞。队列（含正在写的一批）放不下时，按慢连接断开这一条：
// 立即关 socket，不再给它写任何东西。data 可能与别的收件人共用，只读。
func (c *conn) enqueue(data []byte) { c.enqueueFrame(data, deliveryLossy) }

func (c *conn) enqueueFrame(data []byte, class deliveryClass) bool {
	cfg := c.server.config
	c.mu.Lock()
	for {
		if c.closing {
			c.mu.Unlock()
			return false
		}
		if c.deliveryQ != nil {
			// 普通房间社交帧无保证，不允许占控制、玩法操作或末状态的保留额度。
			ok := c.pushDeliveryLocked(deliveryFrame{data: data, class: class}, time.Now())
			c.mu.Unlock()
			c.signal()
			return ok
		}
		ownFull := c.queuedFrames+1 > cfg.SendQueueFrames || c.queuedBytes+len(data) > cfg.SendQueueBytes
		if !ownFull && c.reserveFrameQueueLocked(len(data)) {
			break
		}
		if !ownFull {
			// 自己的队列放得下、只是全房额度满了：先让占得更多的同房连接让位再重试。
			c.mu.Unlock()
			evicted := c.evictLargerFrameQueueHolder()
			c.mu.Lock()
			if evicted {
				continue
			}
			if c.closing {
				c.mu.Unlock()
				return false
			}
		}
		c.closing, c.reason = true, wire.RelayReasonSlowConsumer
		c.mu.Unlock()
		_ = c.netConn.Close()
		c.signal()
		return false
	}
	c.queue = append(c.queue, data)
	c.queuedFrames++
	c.queuedBytes += len(data)
	c.mu.Unlock()
	c.signal()
	return true
}

// finish 只有第一次生效。旧房 notify=true 仍排空队列；DL1 丢掉尚未提交 writer 的积压，防止退权后继续发给旧席位。
// writer 在途批次结束后独自写 Closed{reason} 并关闭；notify=false 立即关 socket。
func (c *conn) finish(reason wire.RelayReason, notify bool) {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		return
	}
	c.closing, c.reason = true, reason
	if c.deliveryQ != nil {
		if reason == wire.RelayReasonSlowConsumer {
			c.server.dlMetrics.slowConsumers.Add(1)
		}
		// 不给已顶号、离开或被踢的连接排空私密积压。已提交给 writer 的部分无法收回。
		c.discardDeliveryLocked()
		c.discardFrameDLLocked()
		c.deliveryQ.notifyClose = notify
	} else if notify {
		data, err := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpClosed, Payload: []byte{byte(reason)}}}, 1)
		if err == nil {
			c.queue = append(c.queue, data)
			c.queuedFrames++
			c.queuedBytes += len(data)
		}
	}
	c.mu.Unlock()
	if !notify {
		_ = c.netConn.Close()
	}
	c.signal()
}

// closeReason 是连接结束的原因；连接还没 finish 过时按断开算。
func (c *conn) closeReason() wire.RelayReason {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reason == wire.RelayReasonNone {
		return wire.RelayReasonDisconnected
	}
	return c.reason
}

func (c *conn) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// writeLoop 是唯一写 socket 的 goroutine：原路径取走整个队列；DL1 只交付一个小批，写完才扣计数；
// 写出错或超过 WriteTimeout 就关连接。连接 finish 之后把剩下的队列写完再关 socket。
//
// 队列里每一项是一个完整的帧。net.Buffers 在 TCP 上合成一次 writev；在别的 net.Conn 上逐项 Write——WebSocket
// 接入层（infra/network/wsconn）一次 Write 是一条消息，所以浏览器收到的每条消息恰好是一帧。不要把多帧拼成一项再写。
func (c *conn) writeLoop() {
	defer close(c.writerDone)
	defer c.netConn.Close()
	defer c.releaseUnwrittenFrameQueue()
	cfg := c.server.config
	for {
		c.mu.Lock()
		// 上一批已经写完：恢复帧都交给 socket 了，就让房间排下一页。回调自己取房间锁，这里先放掉 conn.mu。
		if drained := c.restoreDrained; drained != nil && !c.closing && c.deliveryQ.rolePending == 0 {
			c.restoreDrained = nil
			c.mu.Unlock()
			drained()
			continue
		}
		var batch [][]byte
		var charged deliveryUsage
		var frameCharge frameQueueCharge
		var clockBatch bool
		dl := c.deliveryQ != nil
		if dl {
			batch, charged = c.takeDeliveryLocked(time.Now())
			if len(batch) == 0 && !c.closing && c.fc != nil {
				if c.fc.dlSlow {
					// All previously admitted strict, role/recovery and control work has drained.
					c.closing, c.reason, c.deliveryQ.notifyClose = true, wire.RelayReasonSlowConsumer, true
					batch, charged = c.takeDeliveryLocked(time.Now())
				} else {
					batch, charged, frameCharge = c.takeFrameDLLocked()
					clockBatch = len(batch) != 0
				}
			}
		} else {
			batch, c.queue = c.queue, nil
			frameCharge = c.detachFrameChargeLocked()
		}
		closing := c.closing
		c.mu.Unlock()
		if len(batch) == 0 {
			if closing {
				return
			}
			<-c.wake
			continue
		}
		size := 0
		for _, data := range batch {
			size += len(data)
		}
		// 写完不清：换期限即生效，上一批的期限不作用于这一批。WebSocket 连接上这一点由 wsconn 保证（期限只在一次写
		// 进行期间交给库），否则 Pong 恰好落在上一批期限的到期点时连接会被库关掉（2026-11-17）。
		_ = c.netConn.SetWriteDeadline(time.Now().Add(cfg.WriteTimeout))
		var err error
		if dl {
			var written int64
			written, err = writeDeliveryBatch(c.netConn, batch)
			if !clockBatch {
				c.server.dlMetrics.fanoutBytes.Add(written)
			}
		} else {
			buffers := net.Buffers(batch)
			_, err = buffers.WriteTo(c.netConn)
		}
		c.mu.Lock()
		frameCharge.release()
		if clockBatch {
			c.fc.dlUsed.frames--
			c.fc.dlUsed.bytes -= size
		}
		c.queuedFrames -= len(batch)
		c.queuedBytes -= size
		if dl {
			c.deliveryQ.used.subtract(charged)
			c.deliveryQ.writingBytes = 0
		}
		c.mu.Unlock()
		if err != nil {
			reason := wire.RelayReasonDisconnected
			var timeout net.Error
			if dl && errors.As(err, &timeout) && timeout.Timeout() {
				reason = wire.RelayReasonSlowConsumer
			}
			c.finish(reason, false)
			return
		}
	}
}

// readFailure 把读错误换成原因码：帧太大、帧头非法、空闲超时，其余算断开。
func readFailure(err error) wire.RelayReason {
	var timeout net.Error
	switch {
	case errors.Is(err, wire.ErrPacketTooBig):
		return wire.RelayReasonFrameTooBig
	case errors.Is(err, wire.ErrInvalidPacket):
		return wire.RelayReasonProtocol
	case errors.As(err, &timeout) && timeout.Timeout():
		return wire.RelayReasonIdleTimeout
	}
	return wire.RelayReasonDisconnected
}

// bucket 是令牌桶：每秒补 rate 个，最多存 rate 个（突发量等于一秒的额度）。只由连接的读 goroutine 使用。
type bucket struct {
	rate, tokens float64
	last         time.Time
}

func newBucket(rate int) bucket { return bucket{rate: float64(rate), tokens: float64(rate)} }

// ready 补足到 now 之后，看够不够 n 个（不扣）。
func (b *bucket) ready(now time.Time, n int) bool {
	if !b.last.IsZero() {
		b.tokens = min(b.rate, b.tokens+now.Sub(b.last).Seconds()*b.rate)
	}
	b.last = now
	return b.tokens >= float64(n)
}

// take 够 n 个就扣掉并返回 true。
func (b *bucket) take(now time.Time, n int) bool {
	if !b.ready(now, n) {
		return false
	}
	b.tokens -= float64(n)
	return true
}
