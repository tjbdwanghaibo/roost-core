package relay

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// FC1 只占控制通道；相同的业务消息号仍属于游戏。所有数值大端，外层 Seq 为 0。
const (
	FrameOpBegin      uint32 = 74
	FrameOpCut        uint32 = 75
	FrameOpKey        uint32 = 76
	FrameOpInput      uint32 = 89
	FrameOpCheckpoint uint32 = 90
	FrameOpSync       uint32 = 91
	frameMaxInput            = 1024
	frameMaxItems            = 128
	frameMaxCut              = 16 << 10
	frameMaxKey              = 64 << 10
)

var (
	ErrFrameTicket   = errors.New("relay: frame policy, cadence, digest or token version mismatch")
	ErrFrameMode     = errors.New("relay: operation not available under negotiated frame policy")
	ErrFrameNotReady = errors.New("relay: frame stream not ready, sequence exhausted or sync pending")
	ErrFrameStale    = errors.New("relay: stale frame timeline, sequence or cursor")
	frameName        = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	frameDigest      = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type frameIdentity struct {
	name, digest string
	hz           int
}

func checkFrameRequest(name string, delivery DeliveryPolicy) error {
	if name != "" && delivery == DeliveryRecoverable {
		return fmt.Errorf("%w: recoverable delivery cannot be combined with FC1", ErrFrameTicket)
	}
	if name != "" && (!frameName.MatchString(name) || (delivery != DeliveryLegacy && delivery != DeliverySession)) {
		return ErrFrameTicket
	}
	return nil
}

func (t Ticket) contexts(delivery DeliveryPolicy, name string) (deliveryContext, frameIdentity, error) {
	var zero frameIdentity
	if err := checkFrameRequest(name, delivery); err != nil {
		return deliveryContext{}, zero, err
	}
	if name == "" {
		if t.FramePolicy != "" || t.FrameDigest != "" || t.FrameHz != 0 || t.Room.FramePolicy != "" || t.Room.FrameDigest != "" || t.Room.FrameHz != 0 || strings.HasPrefix(t.Token, "rt3.") {
			return deliveryContext{}, zero, ErrFrameTicket
		}
		d, err := t.deliveryContext(delivery)
		return d, zero, err
	}
	if t.FramePolicy != name || !frameDigest.MatchString(t.FrameDigest) || (t.FrameHz != 30 && t.FrameHz != 60) || t.Room.ID == "" ||
		(t.Room.FramePolicy != "" && t.Room.FramePolicy != name) || (t.Room.FrameHz != 0 && t.Room.FrameHz != t.FrameHz) || (t.Room.FrameDigest != "" && t.Room.FrameDigest != t.FrameDigest) ||
		!strings.HasPrefix(t.Token, "rt3.") || len(t.Token) <= 4 || len(t.Token) > 1024 || strings.IndexFunc(t.Token, func(r rune) bool { return r < 0x21 || r > 0x7e }) != -1 {
		return deliveryContext{}, zero, ErrFrameTicket
	}
	d, err := t.deliveryClaims(delivery, "rt3.")
	return d, frameIdentity{name, t.FrameDigest, t.FrameHz}, err
}

func frameOperation(op uint32) bool {
	return op >= FrameOpBegin && op <= FrameOpKey || op >= FrameOpInput && op <= FrameOpSync
}

// FrameCursor 是游戏状态已应用的帧，不是 SDK 最近读到的帧。0/0 表示没有本地基线。
type FrameCursor struct{ Timeline, Cursor uint64 }

// FrameBegin 给出新的接收边界，不表示游戏已经有 BaseFrame 的状态；LastRequest 不是关联 ID。
type FrameBegin struct {
	Timeline, BaseFrame uint64
	Hz                  uint8
	NextOwnSeq          uint32
	LastRequest         FrameCursor
}
type FrameInput struct {
	Slot, Seq, MsgID uint32
	Body             []byte
}
type FrameCut struct {
	Timeline, Frame uint64
	Inputs          []FrameInput
}

// FrameCheckpoint 是帧 Frame（K）末尾的权威全量。若 ReceivedThrough>K，游戏应从 K 恢复，再重放已保存的 K+1..ReceivedThrough。
type FrameCheckpoint struct {
	Timeline, Frame, ReceivedThrough uint64
	Body                             []byte
}

// FrameProgress 是收包进度，不是应用进度。NextOwnSeq 为 0 表示不可提交，重新同步可取得 relay 的席位水位。
type FrameProgress struct {
	Timeline, BaseFrame, ReceivedThrough uint64
	NextOwnSeq                           uint32
	WaitingForBaseline                   bool
}
type frameSession struct {
	prelude                     []*wire.Packet // 冷启动证明之前收到的帧，连接安装后按原序交给读循环
	id                          frameIdentity
	lastRequest                 FrameCursor
	requested, syncing, waiting bool
	timeline, base, through     uint64
	next                        uint32
	seen                        map[uint32]uint32 // 本段连续 Cut 中各席最近一次输入；Begin 后可能重放，重新起算
	lastKey                     uint64
	haveKey                     bool
	// racingBegin：上一条 Begin 是在 Sync 未回时收到的，且来自换期或 Key 唤醒的推送，
	// 那条 Sync 的回复可能紧跟着再来一条同时间线 Begin。线上没有请求号，只能放行这一条。
	racingBegin bool
}

// 下列回调与其他读回调同线程、按线上顺序调用，可立即调用 Send/Sync，不要等 Done。
// Begin 开启一段新序列，随后可能是 K 的全量、K+1 起的 Cut 和直播；直播中也会收到对此前 K 的校准。
func (c *Client) OnFrameBegin(fn func(FrameBegin)) { c.mu.Lock(); c.h.frameBegin = fn; c.mu.Unlock() }
func (c *Client) OnFrameCut(fn func(FrameCut))     { c.mu.Lock(); c.h.frameCut = fn; c.mu.Unlock() }
func (c *Client) OnFrameCheckpoint(fn func(FrameCheckpoint)) {
	c.mu.Lock()
	c.h.frameCheckpoint = fn
	c.mu.Unlock()
}
func (c *Client) FrameProgress() (FrameProgress, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.current == nil || c.current.fc == nil || c.current.fc.timeline == 0 {
		return FrameProgress{}, false
	}
	f := c.current.fc
	n := f.next
	if f.syncing || f.waiting {
		n = 0
	}
	return FrameProgress{f.timeline, f.base, f.through, n, f.waiting}, true
}

// SyncFrames 显式请求新边界。初次连接和重连都会自动请求 0/0；只有同时持有该时间线的状态和游标才传非冷启动请求。
func (c *Client) SyncFrames(timeline, cursor uint64) error {
	_, err := c.sendFrame(FrameOpSync, timeline, cursor, 0, 0, nil, false)
	return err
}

// SubmitFrameInput 自动在本连接的写顺序中分配输入序号。成功只表示写出，不表示 relay 已接纳；监听 OnRejected。
func (c *Client) SubmitFrameInput(msgID uint32, body []byte) (uint32, error) {
	return c.sendFrame(FrameOpInput, 0, 0, 0, msgID, body, true)
}

// SendFrameInput 显式绑定时间线与序号。并发提交建议用 SubmitFrameInput，避免因调用先后变化发错次序。
func (c *Client) SendFrameInput(timeline uint64, seq, msgID uint32, body []byte) error {
	_, err := c.sendFrame(FrameOpInput, timeline, 0, seq, msgID, body, false)
	return err
}

// SendFrameCheckpoint 仅当前房主可以发布；K 不能晚于已经收到的帧。relay 的拒绝通过 OnRejected 交给应用。
func (c *Client) SendFrameCheckpoint(timeline, frame uint64, body []byte) error {
	_, err := c.sendFrame(FrameOpCheckpoint, timeline, frame, 0, 0, body, false)
	return err
}

func (c *Client) sendFrame(op uint32, timeline, n uint64, seq, msg uint32, body []byte, auto bool) (uint32, error) {
	c.mu.Lock()
	s := c.current
	c.mu.Unlock()
	if s == nil {
		return 0, ErrNotConnected
	}
	if s.fc == nil {
		return 0, ErrFrameMode
	}
	// 和分配序号用同一个 socket 写序；不持 Client.mu 做阻塞 I/O。旧连接上的写绝不重定向到新连接。
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	c.mu.Lock()
	if s != c.current || c.closed {
		c.mu.Unlock()
		return 0, ErrNotConnected
	}
	payload, used, err := c.frameUpLocked(s.fc, op, timeline, n, seq, msg, body, auto)
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	b, err := encodeFrame(Frame{Channel: wire.RelayControl, MsgID: op, Payload: payload}, c.opts.MaxPayloadBytes)
	if err == nil {
		err = c.writeLocked(s, b)
	}
	if err != nil {
		return 0, err
	}
	return used, nil
}
func (c *Client) frameUpLocked(f *frameSession, op uint32, timeline, n uint64, seq, msg uint32, body []byte, auto bool) ([]byte, uint32, error) {
	if len(body) > c.opts.MaxPayloadBytes-16 {
		return nil, 0, wire.ErrPacketTooBig
	}
	switch op {
	case FrameOpSync:
		if timeline == 0 && n != 0 {
			return nil, 0, ErrFrameStale
		}
		if f.syncing {
			return nil, 0, ErrFrameNotReady
		}
		f.requested, f.syncing = true, true
		f.lastRequest = FrameCursor{timeline, n}
	case FrameOpInput:
		if msg == 0 {
			return nil, 0, fmt.Errorf("%w: zero input message id", wire.ErrInvalidPacket)
		}
		if len(body) > frameMaxInput {
			return nil, 0, wire.ErrPacketTooBig
		}
		if f.timeline == 0 || f.syncing || f.waiting || f.next == 0 {
			return nil, 0, ErrFrameNotReady
		}
		if auto {
			timeline, seq = f.timeline, f.next
		}
		if timeline != f.timeline || seq < f.next || seq == math.MaxUint32 {
			return nil, 0, ErrFrameStale
		}
		f.next = usableSeq(seq + 1)
		n = uint64(seq)<<32 | uint64(msg)
	case FrameOpCheckpoint:
		if len(body) > min(frameMaxKey, c.opts.SnapshotMaxBytes) {
			return nil, 0, wire.ErrPacketTooBig
		}
		if !c.role.Host {
			return nil, 0, ErrNotRoomHost
		}
		if f.timeline == 0 || f.syncing {
			return nil, 0, ErrFrameNotReady
		}
		if timeline != f.timeline || n > f.through {
			return nil, 0, ErrFrameStale
		}
	}
	b := make([]byte, 16, 16+len(body))
	binary.BigEndian.PutUint64(b, timeline)
	binary.BigEndian.PutUint64(b[8:], n)
	return append(b, body...), seq, nil
}
func usableSeq(seq uint32) uint32 {
	if seq == math.MaxUint32 {
		return 0
	}
	return seq
}

// 普通 Welcome 本身不是 FC1 确认。先发冷启动，遇到 Begin 或明确的 Sync 拒绝才让连接可见。
// 成员/身份等可能先到：在有限的握手队列中原样保留，不提前调应用代码。调用方的 ConnectTimeout 也覆盖这一步。
func (c *Client) handshakeFrameClock(s *session) error {
	payload, _, err := c.frameUpLocked(s.fc, FrameOpSync, 0, 0, 0, 0, nil, false)
	if err != nil {
		return err
	}
	if err := wire.WriteRelay(s.netConn, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: FrameOpSync, Payload: payload}}, c.opts.MaxPayloadBytes); err != nil {
		return err
	}
	total := 0
	for {
		p, err := s.readPacket(c.opts.MaxPayloadBytes, c.frameLimit)
		if err != nil {
			return err
		}
		if s.blocksRawData(p.RelayChannel()) {
			return ErrDeliveryMode
		}
		total += wire.HeaderSize + len(p.Payload)
		if len(s.fc.prelude) >= 512 || total > 4<<20 {
			return fmt.Errorf("%w: FC1 handshake backlog exceeded", wire.ErrPacketTooBig)
		}
		s.fc.prelude = append(s.fc.prelude, p)
		if p.RelayChannel() != wire.RelayControl {
			continue
		}
		switch p.MsgID {
		case FrameOpBegin:
			if p.Flags != wire.FlagRelayControl || p.Seq != 0 {
				return fmt.Errorf("%w: malformed FC1 handshake header", wire.ErrInvalidPacket)
			}
			probe := *s.fc
			_, err = probe.begin(p.Payload)
			return err // actual Begin is dispatched once after install
		case wire.RelayOpRejected:
			r, err := wire.DecodeRelayRejected(p.Payload)
			if err != nil {
				return err
			}
			if r.Op == FrameOpSync {
				if p.Flags != wire.FlagRelayControl || p.Seq != 0 || r.Code < wire.RelayRejectTooBig || r.Code > wire.RelayRejectStaleEpoch {
					return fmt.Errorf("%w: malformed FC1 Sync rejection", wire.ErrInvalidPacket)
				}
				return nil
			}
			if frameOperation(r.Op) {
				return fmt.Errorf("%w: FC1 rejection before first Sync reply", wire.ErrInvalidPacket)
			}
		case wire.RelayOpClosed:
			if len(p.Payload) != 1 || p.Payload[0] == 0 {
				return wire.ErrInvalidPacket
			}
			return &ClosedError{Reason: wire.RelayReason(p.Payload[0])}
		default:
			if frameOperation(p.MsgID) || p.MsgID == wire.RelayOpWelcome {
				return fmt.Errorf("%w: expected FC1 Begin or Sync rejection", wire.ErrInvalidPacket)
			}
		}
	}
}
func (s *session) nextPacket(dataLimit, controlLimit int) (*wire.Packet, error) {
	if s.fc != nil && len(s.fc.prelude) > 0 {
		p := s.fc.prelude[0]
		s.fc.prelude[0] = nil
		s.fc.prelude = s.fc.prelude[1:]
		return p, nil
	}
	return s.readPacket(dataLimit, controlLimit)
}

func (c *Client) receiveFrame(s *session, p *wire.Packet) error {
	if s.fc == nil || p.Flags != wire.FlagRelayControl || p.Seq != 0 {
		return fmt.Errorf("%w: unexpected FC1 control header", wire.ErrInvalidPacket)
	}
	c.mu.Lock()
	f := s.fc
	h := c.h
	raw := c.h.control[p.MsgID]
	var emit func()
	var err error
	switch p.MsgID {
	case FrameOpBegin:
		var b FrameBegin
		b, err = f.begin(p.Payload)
		if err == nil && h.frameBegin != nil {
			emit = func() { h.frameBegin(b) }
		}
	case FrameOpCut:
		var b FrameCut
		b, err = f.cut(p.Payload, c.opts.MaxPayloadBytes)
		if err == nil && h.frameCut != nil {
			emit = func() { h.frameCut(b) }
		}
	case FrameOpKey:
		var b FrameCheckpoint
		b, err = f.key(p.Payload, c.opts.MaxPayloadBytes)
		if err == nil && h.frameCheckpoint != nil {
			emit = func() { h.frameCheckpoint(b) }
		}
	default:
		err = fmt.Errorf("%w: upstream FC1 op received", wire.ErrInvalidPacket)
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if emit != nil {
		emit()
	}
	if raw != nil {
		raw(Frame{Channel: wire.RelayControl, MsgID: p.MsgID, Payload: p.Payload})
	}
	return nil
}
func (f *frameSession) begin(p []byte) (FrameBegin, error) {
	if len(p) != 21 || !f.requested {
		return FrameBegin{}, fmt.Errorf("%w: unexpected FC1 Begin", wire.ErrInvalidPacket)
	}
	b := FrameBegin{binary.BigEndian.Uint64(p), binary.BigEndian.Uint64(p[8:]), p[16], binary.BigEndian.Uint32(p[17:]), f.lastRequest}
	if b.Timeline == 0 || int(b.Hz) != f.id.hz || b.NextOwnSeq == 0 || (b.Timeline == f.timeline && !f.syncing && !f.waiting && !f.racingBegin) {
		return FrameBegin{}, fmt.Errorf("%w: mismatched or unsolicited FC1 Begin", wire.ErrInvalidPacket)
	}
	f.racingBegin = f.syncing && (f.waiting || (f.timeline != 0 && f.timeline != b.Timeline))
	f.timeline, f.base, f.through, f.next = b.Timeline, b.BaseFrame, b.BaseFrame, usableSeq(b.NextOwnSeq)
	f.syncing, f.waiting, f.haveKey = false, false, false
	f.seen = nil
	return b, nil
}
func (f *frameSession) cut(p []byte, limit int) (FrameCut, error) {
	bad := func() (FrameCut, error) {
		return FrameCut{}, fmt.Errorf("%w: malformed or out-of-order FC1 Cut", wire.ErrInvalidPacket)
	}
	if len(p) < 18 || len(p) > min(frameMaxCut, limit) || f.timeline == 0 || f.waiting {
		return bad()
	}
	b := FrameCut{Timeline: binary.BigEndian.Uint64(p), Frame: binary.BigEndian.Uint64(p[8:])}
	n := int(binary.BigEndian.Uint16(p[16:]))
	p = p[18:]
	if b.Timeline != f.timeline || b.Frame == 0 || b.Frame != f.through+1 || n > frameMaxItems || n > len(p)/14 {
		return bad()
	}
	b.Inputs = make([]FrameInput, 0, n)
	var prev FrameInput
	for range n {
		if len(p) < 14 {
			return bad()
		}
		e := FrameInput{Slot: binary.BigEndian.Uint32(p), Seq: binary.BigEndian.Uint32(p[4:]), MsgID: binary.BigEndian.Uint32(p[8:])}
		size := int(binary.BigEndian.Uint16(p[12:]))
		p = p[14:]
		if e.Slot == 0 || e.Seq <= f.seen[e.Slot] || e.Seq == math.MaxUint32 || e.MsgID == 0 || e.Slot < prev.Slot || e.Slot == prev.Slot && e.Seq <= prev.Seq || size > frameMaxInput || size > len(p) {
			return bad()
		}
		e.Body = p[:size:size]
		p = p[size:]
		b.Inputs = append(b.Inputs, e)
		prev = e
	}
	if len(p) != 0 {
		return bad()
	}
	if len(b.Inputs) > 0 && f.seen == nil {
		f.seen = make(map[uint32]uint32)
	}
	for _, e := range b.Inputs {
		f.seen[e.Slot] = e.Seq
	}
	if len(f.seen) > 4096 {
		return bad()
	} // relay caps lifetime slots; bound state even on malformed peers
	f.through = b.Frame
	return b, nil
}
func (f *frameSession) key(p []byte, limit int) (FrameCheckpoint, error) {
	if len(p) < 16 || len(p)-16 > frameMaxKey || len(p) > limit || f.waiting || f.timeline == 0 {
		return FrameCheckpoint{}, fmt.Errorf("%w: malformed FC1 Checkpoint", wire.ErrInvalidPacket)
	}
	t, k := binary.BigEndian.Uint64(p), binary.BigEndian.Uint64(p[8:])
	if t != f.timeline || k > f.through || f.haveKey && k <= f.lastKey {
		return FrameCheckpoint{}, fmt.Errorf("%w: stale FC1 Checkpoint", wire.ErrInvalidPacket)
	}
	f.lastKey, f.haveKey = k, true
	return FrameCheckpoint{t, k, f.through, p[16:]}, nil
}
func (f *frameSession) rejected(r wire.RelayRejected) {
	switch r.Op {
	case FrameOpInput:
		if r.Code == wire.RelayRejectStaleEpoch || r.Code == wire.RelayRejectStaleSeq {
			f.next = 0
		}
	case FrameOpSync:
		if !f.syncing && r.Code == wire.RelayRejectStaleSeq {
			f.waiting = true
		}
		f.racingBegin = false
		f.syncing = false
	}
}
