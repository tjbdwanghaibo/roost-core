package relay

import (
	"cmp"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 固定上界均为 FC1 专用，不放宽旧房、未登记的 Room 或连接的全通道总限额。
const (
	frameHistory          = 120
	frameInputBytes       = 1024
	frameSeatItems        = 8
	frameRoomItems        = 128
	frameCutBytes         = 16 << 10
	frameCutFanout        = 128 << 10 // 含 RS 头，每拍按票据允许的最大席数预留
	frameKeyBytes         = 64 << 10
	frameAuxBPS           = 4 << 20 // key 和 sync 重放各自的全房扇出桶
	frameLatestBPS        = 2 << 20
	frameMaxLifetimeSlots = 4096 // 重连可取回原槽和水位；绝不复用旧槽
)

type frameRules struct {
	name, digest   string
	hz             int
	inputs, latest map[uint32]bool
}

func cloneFramePolicies(p map[string]wire.FrameClockPolicy) map[string]wire.FrameClockPolicy {
	out := maps.Clone(p)
	for k, v := range out {
		v.Inputs = slices.Clone(v.Inputs)
		v.Latest = slices.Clone(v.Latest)
		out[k] = v
	}
	return out
}
func validateFramePolicies(c Config) error {
	for name, p := range c.FramePolicies {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("relay: frame policy %q: %w", name, err)
		}
		if !token.ValidFrameIdentity(name, p.Digest()) || c.MaxPayloadBytes < 64 {
			return fmt.Errorf("relay: FC1 requires a valid signed policy name and max_payload_bytes >= 64 (policy %q)", name)
		}
	}
	return nil
}
func compileFrameRules(p map[string]wire.FrameClockPolicy) map[string]*frameRules {
	out := make(map[string]*frameRules, len(p))
	for name, v := range p {
		r := &frameRules{name: name, digest: v.Digest(), hz: v.Hz, inputs: make(map[uint32]bool), latest: make(map[uint32]bool)}
		for _, id := range v.Inputs {
			r.inputs[id] = true
		}
		for _, id := range v.Latest {
			r.latest[id] = true
		}
		out[name] = r
	}
	return out
}
func (s *Server) supportsFrame(c token.Claims) bool {
	if c.FramePolicy == "" {
		return c.FrameDigest == ""
	}
	p := s.frameRules[c.FramePolicy]
	if p == nil || p.digest != c.FrameDigest {
		return false
	}
	if c.Delivery == "" {
		return true
	}
	// A recoverable lease is verified per committed/read effect. It does not grant a
	// future window to a 60 Hz volatile publisher. Do not open/acquire that combination.
	d := s.config.DeliveryPolicies[c.Policy]
	if c.Delivery != "session" || c.Generation != 1 || len(d) == 0 || len(p.latest) != 0 || c.BootID != s.config.DeliveryBootID || c.PolicyDigest != s.deliveryDigests[c.Policy] {
		return false
	}
	for msg := range p.inputs {
		if _, occupied := d[msg]; occupied {
			return false
		}
	}
	return true
}
func (r *room) matchesFrame(c token.Claims) bool {
	if r.clock == nil {
		return c.FramePolicy == "" && c.FrameDigest == ""
	}
	p := r.clock.rules
	if d := r.delivery; d != nil && (c.PolicyDigest != d.policyDigest || c.BootID != r.server.config.DeliveryBootID) {
		return false
	}
	return c.FramePolicy == p.name && c.FrameDigest == p.digest && c.MaxMembers == r.maxMembers
}

// conn-local limits and subscription; reconnect does not inherit a subscription. Accepted input
// sequence is seat-local, not connection-local. Both are accessed only under room.mu.
type frameConnection struct {
	wanted, live                       bool
	latestFrames, latestBytes, syncOps bucket
	dlPending                          [][]byte         // low-priority FC FIFO in combined sessions; conn.mu
	dlUsed                             deliveryMeter    // includes in-flight FC item; conn.mu
	dlSlow                             bool             // FC overflow: stop FC, drain original DL1 work before explicit disconnect; conn.mu
	charge                             frameQueueCharge // conn.mu, NOT room.mu
}

func newFrameConnection() *frameConnection {
	return &frameConnection{latestFrames: newBucket(90), latestBytes: newBucket(128 << 10), syncOps: newBucket(2)}
}

type frameClock struct {
	rules                         *frameRules // immutable, including across host changes
	timer                         *time.Timer
	pendingHost                   *conn     // Ready 收到且旧任期的末桶还有输入：等到原定封帧时刻再换任
	needsKey                      bool      // recovered DL authority must publish its own FC baseline
	origin                        time.Time // monotonic
	timeline, head, keyAt         uint64
	key                           []byte // complete immutable RS; key != nil also allows a valid frame-0 checkpoint
	keyTime                       time.Time
	lastSeq                       map[uint32]uint32
	pending                       []frameItem // ONLY for head+1; other slots never hold sealing up
	pendingSeats                  map[uint32]int
	pendingSize                   int
	queue                         frameQueueBudget     // aggregate pending + writer in-flight
	history                       [frameHistory][]byte // immutable RS, shared by history and live/replay queues
	latest, replay, keys, syncOps bucket
}

func newFrameClock(p *frameRules, now time.Time) *frameClock {
	f := &frameClock{rules: p, latest: newBucket(frameLatestBPS), replay: newBucket(frameAuxBPS), keys: newBucket(frameAuxBPS), syncOps: newBucket(64)}
	f.newTerm(now)
	return f
}
func (f *frameClock) newTerm(now time.Time) {
	var raw [8]byte
	for {
		rand.Read(raw[:])
		id := binary.BigEndian.Uint64(raw[:])
		if id != 0 && id != f.timeline {
			f.timeline = id
			break
		}
	}
	f.origin, f.head, f.keyAt, f.keyTime = now, 0, 0, time.Time{}
	f.key, f.pending, f.pendingSize, f.pendingHost = nil, nil, 0, nil
	f.lastSeq, f.pendingSeats = make(map[uint32]uint32), make(map[uint32]int)
	clear(f.history[:])
}
func (r *room) resetFrameTermLocked() {
	f := r.clock
	f.newTerm(time.Now())
	if r.delivery != nil {
		r.beginRecoveredFrameTermLocked()
		return
	}
	for _, c := range r.members {
		if c.fc.wanted {
			c.fc.live = c.enqueueControl(frameBegin, 0, encodeFrameBegin(f.timeline, 0, f.rules.hz, 1))
		}
	}
}
func (f *frameClock) stop() {
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
	f.key, f.pending, f.lastSeq, f.pendingSeats, f.pendingHost = nil, nil, nil, nil, nil
	clear(f.history[:])
}

// 锚在房间起点，使用秒商/余数，不累计定时器调度误差，也不相乘使长期运行的纳秒数溢出。
func (f *frameClock) due(now time.Time) uint64 {
	d := max(now.Sub(f.origin), 0)
	hz := uint64(f.rules.hz)
	return uint64(d/time.Second)*hz + uint64(d%time.Second)*hz/uint64(time.Second)
}
func (f *frameClock) nextBoundary() time.Time {
	n, hz := f.head+1, uint64(f.rules.hz)
	return f.origin.Add(time.Duration(n/hz)*time.Second + time.Duration((n%hz*uint64(time.Second)+hz-1)/hz))
}

// 换任不能丢掉已经准入但还没到封帧时刻的离散输入，也不能提前封拍。
// 必要时将已就绪候选的切主延至本拍边界（最多一拍），仍用原候选计时器的代次防止错授。
func (r *room) deferFrameHandoffLocked(c *conn, epoch uint64) bool {
	if r.closed || r.phase != phaseMigrating || r.candidate != c || r.epoch != epoch {
		return false
	}
	f := r.clock
	if f.pendingHost == c {
		return true
	}
	r.advanceFrameLocked(time.Now())
	if len(f.pending) == 0 {
		return false
	}
	f.pendingHost = c
	r.scheduleLocked(time.Until(f.nextBoundary()), func(gen uint64) {
		r.do(func(e *effects) {
			if r.closed || r.timerGen != gen || r.phase != phaseMigrating || r.candidate != c || r.epoch != epoch {
				return
			}
			f.pendingHost = nil
			if !r.deferFrameHandoffLocked(c, epoch) {
				r.hostReadyLocked(c, epoch, e)
			}
		})
	})
	return true
}

func (r *room) armFrameClockLocked() {
	f := r.clock
	delay := time.Until(f.nextBoundary())
	if f.timer == nil {
		f.timer = time.AfterFunc(delay, func() {
			if r.delivery != nil {
				r.delivery.tx.Lock()
				defer r.delivery.tx.Unlock()
			}
			r.mu.Lock()
			defer r.mu.Unlock()
			if !r.closed && (r.delivery == nil || r.phase == phaseStable) {
				r.advanceFrameLocked(time.Now())
				r.armFrameClockLocked()
			}
		})
	} else {
		f.timer.Reset(delay)
	}
}

// 输入、重放和计时器共用此线性化点：即使 Go 定时回调晚了，也先封完已到期桶再收输入。
func (r *room) advanceFrameLocked(now time.Time) {
	f := r.clock
	due := f.due(now)
	if due <= f.head {
		return
	}
	if due-f.head > frameHistory {
		// 进程停顿超过整个可重放窗口。不把跳号伪装成连续直播，也不补发数小时的空帧。
		for _, c := range r.members {
			if c.fc.live {
				c.fc.live = false
				c.finish(wire.RelayReasonSlowConsumer, false)
			}
		}
		f.head, f.pending, f.pendingSize = due-frameHistory, nil, 0
		clear(f.pendingSeats)
	}
	for f.head < due {
		f.head++
		slices.SortFunc(f.pending, func(a, b frameItem) int {
			if d := cmp.Compare(a.slot, b.slot); d != 0 {
				return d
			}
			return cmp.Compare(a.seq, b.seq)
		})
		data := encodeFrameCut(f.timeline, f.head, f.pending, f.pendingSize)
		f.history[f.head%frameHistory] = data
		for _, c := range r.members {
			if c.fc.live {
				c.fc.live = c.enqueueClock(data)
			}
		}
		clear(f.pending)
		f.pending = f.pending[:0]
		f.pendingSize = 0
		clear(f.pendingSeats)
	}
}

func (r *room) frameControl(c *conn, p *wire.Packet) wire.RelayReason {
	if len(p.Payload) < 16 || (p.MsgID == frameSync && len(p.Payload) != 16) {
		return wire.RelayReasonProtocol
	}
	if r.delivery != nil {
		r.delivery.tx.Lock()
		defer r.delivery.tx.Unlock()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.members[c.slot] != c {
		return wire.RelayReasonNone
	}
	if r.delivery != nil && r.phase != phaseStable {
		n := binary.BigEndian.Uint64(p.Payload[8:])
		if p.MsgID == frameInput {
			n = uint64(binary.BigEndian.Uint32(p.Payload[8:]))
		}
		if p.MsgID == frameSync {
			c.fc.wanted = true
		}
		rejectFrame(c, p.MsgID, wire.RelayRejectTooSoon, n)
		return wire.RelayReasonNone
	}
	now := time.Now()
	r.advanceFrameLocked(now)
	timeline := binary.BigEndian.Uint64(p.Payload)
	if p.MsgID == frameInput {
		r.frameInputLocked(c, timeline, p.Payload[8:])
		return wire.RelayReasonNone
	}
	n := binary.BigEndian.Uint64(p.Payload[8:])
	if p.MsgID == frameSync {
		r.frameSyncLocked(c, timeline, n, now)
	} else {
		r.frameCheckpointLocked(c, timeline, n, p.Payload, now)
	}
	return wire.RelayReasonNone
}
func (r *room) frameInputLocked(c *conn, timeline uint64, payload []byte) {
	f := r.clock
	seq, msg := binary.BigEndian.Uint32(payload), binary.BigEndian.Uint32(payload[4:])
	body := payload[8:]
	size := f.pendingSize + frameItemHeader + len(body)
	limit := min(frameCutBytes, r.server.config.MaxPayloadBytes, frameCutFanout/r.maxMembers-wire.HeaderSize)
	var code wire.RelayRejectCode
	switch {
	case timeline != f.timeline || (f.pendingHost != nil && r.candidate == f.pendingHost):
		code = wire.RelayRejectStaleEpoch
	case !f.rules.inputs[msg] || !c.fc.live:
		code = wire.RelayRejectBadTarget
	case seq <= f.lastSeq[c.slot] || seq == math.MaxUint32:
		code = wire.RelayRejectStaleSeq
	case len(body) > frameInputBytes || frameCutHeader+frameItemHeader+len(body) > limit:
		code = wire.RelayRejectTooBig
	case len(f.pending) >= frameRoomItems || f.pendingSeats[c.slot] >= frameSeatItems || frameCutHeader+size > limit:
		code = wire.RelayRejectTooSoon
	}
	if code != 0 {
		rejectFrame(c, frameInput, code, uint64(seq))
		return
	}
	f.pending = append(f.pending, frameItem{c.slot, seq, msg, body})
	f.pendingSize = size
	f.pendingSeats[c.slot]++
	f.lastSeq[c.slot] = seq
}

// Return true only for registered FC business IDs on data channels. An input cannot escape the
// sequencer; latest is a normal, muted/targeted Room route, never redirected through Game.
func (r *room) frameData(c *conn, p *wire.Packet) bool {
	ch := p.RelayChannel()
	if ch != wire.RelayGame && ch != wire.RelayRoom {
		return false
	}
	f := r.clock
	if f.rules.inputs[p.MsgID] {
		return true
	}
	if !f.rules.latest[p.MsgID] {
		return false
	}
	if ch != wire.RelayRoom {
		return true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.members[c.slot] != c || r.muted[c.account] {
		return true
	}
	n := len(r.members) - 1
	if p.Seq != wire.RelayAll {
		if p.Seq == c.slot || r.members[p.Seq] == nil {
			return true
		}
		n = 1
	}
	if n == 0 {
		return true
	}
	now := time.Now()
	size := len(p.Payload) + wire.HeaderSize
	if !c.fc.latestFrames.ready(now, 1) || !c.fc.latestBytes.ready(now, size) || size > frameLatestBPS/n || !f.latest.take(now, size*n) {
		return true
	}
	c.fc.latestFrames.tokens--
	c.fc.latestBytes.tokens -= float64(size)
	down := r.prepareDown(p, c.slot)
	r.sendLocked(c, p.Seq, &down)
	return true
}
