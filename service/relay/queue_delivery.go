package relay

import (
	"container/list"
	"math"
	"net"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// DL1 的 FIFO 不按优先级重排。保留的是驻留额度，不是插队权；索引只指向最后一个屏障之后、尚未交给 writer 的 Latest。
const (
	deliveryBatchFrames = 8
	deliveryBatchBytes  = 32 << 10 // 不拆 RS 帧；单帧超过这个软界限时独自写
)

type deliveryClass uint8

const (
	deliveryLossy   deliveryClass = iota // 社交帧和允许缺失的提示
	deliveryState                        // 独立完整值；不能静默丢末值
	deliveryStrict                       // 意图、事件、增量、检查点等
	deliveryControl                      // relay 控制帧及恢复/提交回执
	deliveryClasses
)

// 连接本身区分房间实例和收件人；Key 包括对象代次和属性组。Version 是比较值，不是键的一部分。
// 组撤权在房间锁内同步清掉旧授权期间的条目，不为离开过的无限多个组保留订阅序号。
type deliveryKey struct {
	stream, key, group string
	generation, epoch  uint64
	from, target, msg  uint32
}

type deliveryFrame struct {
	data          []byte   // 已编码、只读 RS 整帧；各连接只保存引用
	chunks        [][]byte // 大基线是一项，所有 RS 帧连续写，绝不拼成单条 WS 消息
	chunkBytes    int
	class         deliveryClass
	scope         deliveryKey
	version       uint64
	after, cursor uint64 // 显式先决水位不同也不可替换
	expires       time.Time
	solo          bool // 私密帧、提示只在即将写这一帧时提交，绝不藏在堵住的公共批次后面
}

func (f *deliveryFrame) cost() (int, int) {
	if f.chunks != nil {
		return len(f.chunks), f.chunkBytes
	}
	return 1, len(f.data)
}

type deliveryMeter struct{ frames, bytes int }
type deliveryUsage [deliveryClasses]deliveryMeter

func (u *deliveryUsage) add(class deliveryClass, frames, bytes int) {
	u[class].frames += frames
	u[class].bytes += bytes
}

func (u *deliveryUsage) subtract(other deliveryUsage) {
	for class, m := range other {
		u.add(deliveryClass(class), -m.frames, -m.bytes)
	}
}

type deliveryQueue struct {
	pending      list.List // *deliveryFrame
	latest       map[deliveryKey]*list.Element
	used         deliveryUsage // 与 conn.queued* 一样，包括在写的数据
	writingBytes int           // 已从 FIFO 摘除、仍计入 used 的一批
	notifyClose  bool          // writer 完成已提交批次后现编 Closed，不突破上限
	rolePending  int           // FIFO 里绑定当前角色的帧数（候选的恢复流、给房主的意图/上行状态）
	nextExpiry   time.Time     // 最早可能到期的提示；没有到期可能性时，提示洪峰不反复扫描整条队列
}

// enqueueDelivery 只由已判权的房间投递路径调用。true 表示该帧已排队或替换了旧版本，不表示对端已写、收到或应用。
// 过时/相同版本、可缺失的提示或已退出的席位返回 false。无法保留新的末值、严格操作或控制时明确退席。
func (c *conn) enqueueDelivery(m wire.DeliveryMessage, data []byte) bool {
	return c.enqueueDeliveryItem(m, deliveryFrame{data: data})
}

// enqueueDeliveryChunks 与 enqueueDelivery 共用版本、屏障、撤权和水位检查；要么全组入队，要么一片不入。
// chunks 及每个已编码帧在所有接收方完成前只读；由 writer 自己持有可供 net.Buffers 修改的切片头。
func (c *conn) enqueueDeliveryChunks(m wire.DeliveryMessage, chunks [][]byte) bool {
	if len(chunks) == 0 || (m.Kind != wire.DeliveryLatest && m.Kind != wire.DeliveryCheckpoint) {
		return false
	}
	f := deliveryFrame{chunks: chunks, solo: true}
	for _, chunk := range chunks {
		if len(chunk) < wire.HeaderSize || len(chunk) > math.MaxInt-f.chunkBytes {
			return false
		}
		f.chunkBytes += len(chunk)
	}
	return c.enqueueDeliveryItem(m, f)
}

func (c *conn) enqueueDeliveryItem(m wire.DeliveryMessage, f deliveryFrame) bool {
	a := m.Meta
	f.class = deliveryStrict
	f.scope = deliveryKey{stream: a.Stream, key: a.Key, group: a.Group, generation: a.Generation, epoch: a.Epoch,
		from: a.From, target: a.Target, msg: a.Msg}
	f.after, f.cursor, f.version = a.After, a.Cursor, a.Version
	f.solo = f.solo || a.Group != "" || a.Target != 0
	now := time.Now()
	switch m.Kind {
	case wire.DeliveryLatest:
		f.class = deliveryState
	case wire.DeliveryTransient:
		if a.TTL == 0 {
			return false
		}
		f.class, f.solo = deliveryLossy, true
		f.expires = now.Add(time.Duration(a.TTL) * time.Millisecond)
	case wire.DeliveryReceipt, wire.DeliveryNeedFull:
		f.class = deliveryControl
	}
	c.mu.Lock()
	if c.closing || c.deliveryQ == nil {
		c.mu.Unlock()
		return false
	}
	ok := c.pushDeliveryLocked(f, now)
	if ok {
		_, size := f.cost()
		c.server.dlMetrics.admitted(size)
		if m.Kind == wire.DeliveryReceipt {
			c.server.dlMetrics.receipt(m.Meta.Code)
		}
	}
	c.mu.Unlock()
	c.signal() // 包括 slow_consumer 的终帧；不在房间锁内写/关 socket
	return ok
}

// 每类的最低额度独立；其余共享。控制与完整值各 1/8，严格类 1/4；至少有四个单位时每类最少一个。
// 用 max(各类实际占用, 该类保留额度) 求和，所以已在使用预留空间的控制帧不会被重复计费。
func deliveryFits(capacity int, used [deliveryClasses]int) bool {
	floor := 0
	if capacity >= 4 {
		floor = 1
	}
	free := capacity
	for lane, n := range used {
		switch deliveryClass(lane) {
		case deliveryControl, deliveryState:
			n = max(n, floor, capacity/8)
		case deliveryStrict:
			n = max(n, floor, capacity/4)
		}
		if n > free {
			return false
		}
		free -= n
	}
	return true
}

func (c *conn) fitsDeliveryLocked(class deliveryClass, frames, bytes int) bool {
	cfg := c.server.config
	var f, b [deliveryClasses]int
	for i, meter := range c.deliveryQ.used {
		f[i], b[i] = meter.frames, meter.bytes
	}
	// 包括 replacement 的字节差，先检查剩余容量，避免大帧加法溢出。
	if frames > cfg.SendQueueFrames-c.queuedFrames || bytes > cfg.SendQueueBytes-c.queuedBytes {
		return false
	}
	f[class] += frames
	b[class] += bytes
	return deliveryFits(cfg.SendQueueFrames, f) && deliveryFits(cfg.SendQueueBytes, b)
}

func (c *conn) chargeDeliveryLocked(class deliveryClass, frames, bytes int) {
	c.queuedFrames += frames
	c.queuedBytes += bytes
	c.deliveryQ.used.add(class, frames, bytes)
}

func (c *conn) pushDeliveryLocked(f deliveryFrame, now time.Time) bool {
	q := c.deliveryQ
	var replace *list.Element
	frames, bytes := f.cost()
	if f.class == deliveryState {
		if e := q.latest[f.scope]; e != nil {
			old := e.Value.(*deliveryFrame)
			if f.after == old.after && f.cursor == old.cursor {
				if f.version <= old.version {
					return false
				}
				n, b := old.cost()
				replace, frames, bytes = e, frames-n, bytes-b
			}
		}
	}
	if !c.fitsDeliveryLocked(f.class, frames, bytes) {
		// 只在逼近上限时扫描；常态覆盖查表为 O(1)。先回收过期提示，再为有保证的投递让出可丢社交/提示空间。
		if !q.nextExpiry.IsZero() && !now.Before(q.nextExpiry) {
			q.nextExpiry = time.Time{}
			c.trimDeliveryLocked(func(d *deliveryFrame) bool {
				if d.expires.IsZero() {
					return false
				}
				if !now.Before(d.expires) {
					return true
				}
				q.trackExpiry(d.expires)
				return false
			})
		}
		if f.class != deliveryLossy && q.used[deliveryLossy].frames != 0 && !c.fitsDeliveryLocked(f.class, frames, bytes) {
			c.trimDeliveryLocked(func(d *deliveryFrame) bool { return d.class == deliveryLossy })
		}
		if f.class != deliveryLossy && c.fc != nil && len(c.fc.dlPending) != 0 && !c.fitsDeliveryLocked(f.class, frames, bytes) {
			// This lane is not in q.pending: evict its backlog, never an already
			// queued strict event or restore page, and drain DL1 before retiring the seat.
			c.retireFrameLaneLocked()
		}
		if !c.fitsDeliveryLocked(f.class, frames, bytes) {
			c.server.dlMetrics.queueRefused.Add(1)
			if f.class != deliveryLossy {
				c.server.dlMetrics.slowConsumers.Add(1)
				c.closing, c.reason = true, wire.RelayReasonSlowConsumer
				c.discardDeliveryLocked()
				q.notifyClose = true
			}
			return false
		}
	}
	c.chargeDeliveryLocked(f.class, frames, bytes)
	deliveryPeak(&c.server.dlMetrics.queuePeak, int64(c.queuedBytes-q.writingBytes))
	if replace != nil {
		c.server.dlMetrics.replaced.Add(1)
		replace.Value = &f
		return true
	}
	e := q.pending.PushBack(&f)
	if f.scope.group == dlRoleQueue {
		q.rolePending++
	}
	q.trackExpiry(f.expires)
	switch f.class {
	case deliveryState:
		if q.latest == nil {
			q.latest = make(map[deliveryKey]*list.Element)
		}
		q.latest[f.scope] = e
	case deliveryStrict, deliveryControl:
		q.latest = nil // 不准把未来的状态替到事件、增量、回执或原协议控制帧之前
	}
	return true
}

func (q *deliveryQueue) trackExpiry(t time.Time) {
	if !t.IsZero() && (q.nextExpiry.IsZero() || t.Before(q.nextExpiry)) {
		q.nextExpiry = t
	}
}

// detachDeliveryLocked 是提交写线程或撤销未写项的共同边界。只从 FIFO 和索引中摘除，计费由调用者决定。
func (c *conn) detachDeliveryLocked(e *list.Element) *deliveryFrame {
	q := c.deliveryQ
	f := q.pending.Remove(e).(*deliveryFrame)
	if f.class == deliveryState && q.latest[f.scope] == e {
		delete(q.latest, f.scope)
	}
	if f.scope.group == dlRoleQueue {
		q.rolePending--
	}
	return f
}

func (c *conn) trimDeliveryLocked(drop func(*deliveryFrame) bool) {
	q := c.deliveryQ
	for e := q.pending.Front(); e != nil; {
		next := e.Next()
		if f := e.Value.(*deliveryFrame); drop(f) {
			c.detachDeliveryLocked(e)
			n, b := f.cost()
			c.chargeDeliveryLocked(f.class, -n, -b)
		}
		e = next
	}
}

func (c *conn) discardDeliveryLocked() {
	c.trimDeliveryLocked(func(*deliveryFrame) bool { return true })
	c.deliveryQ.latest = nil
	c.deliveryQ.nextExpiry = time.Time{}
}

// revokeDelivery 在房间以同一把锁串行修改成员资格、决定受众和发起入队时调用。撤掉所有仍在 FIFO 中的组帧，
// 包括严格事件；重入也不能复活它们。空组专用于整席退权，清掉全部未提交帧。若 writer 已在 conn.mu 下取走
// 某组的一项，它已提交、不能撤回；单帧项或一条不可分的分片基线均独立提交，不夹带下一条私密消息。
func (c *conn) revokeDelivery(group string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deliveryQ == nil {
		return
	}
	c.rightsRevision.Add(1)
	if group == "" {
		c.discardDeliveryLocked()
		c.discardFrameDLLocked()
		return
	}
	c.trimDeliveryLocked(func(f *deliveryFrame) bool { return f.scope.group == group })
}

// onRestoreDrained 登记候选恢复的续页回调：这条连接 FIFO 里的恢复帧都交给 socket 之后，写线程调用它一次。
// 同一时刻只留一个回调；连接结束后不再调用。回调在写线程上、不持 conn.mu 时执行。
func (c *conn) onRestoreDrained(fn func()) {
	c.mu.Lock()
	if c.deliveryQ != nil && !c.closing {
		c.restoreDrained = fn
	}
	c.mu.Unlock()
	c.signal()
}

// restorationQueued 报告 FIFO 里是否还有没交给写线程的角色帧。
func (c *conn) restorationQueued() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deliveryQ != nil && c.deliveryQ.rolePending != 0
}

// dropRestoration 撤掉还没交给写线程的恢复帧；候选要求从更早的游标重放时用，避免同一段尾部在队列里驻留两份。
// 不动权限代次：这不是退权。
func (c *conn) dropRestoration() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.deliveryQ != nil {
		c.trimDeliveryLocked(func(f *deliveryFrame) bool { return f.scope.group == dlRoleQueue })
	}
}

// 大基线向 writer 交接整项以免消息穿插，但 socket 调用仍是小批；一个逻辑项共用一个写期限，
// 任一分片写失败就断开。net.Buffers 在 TCP 上 writev，在 WS 的 net.Conn 上按完整 RS 帧逐条 Write。
func writeDeliveryBatch(w net.Conn, batch [][]byte) (written int64, err error) {
	for len(batch) != 0 {
		n, size := 1, len(batch[0])
		for n < len(batch) && n < deliveryBatchFrames && len(batch[n]) <= deliveryBatchBytes-size {
			size += len(batch[n])
			n++
		}
		b := net.Buffers(batch[:n])
		count, err := b.WriteTo(w)
		written += count // 出错前的短写也是真实扇出，不用已排队大小冒充
		if err != nil {
			return written, err
		}
		batch = batch[n:]
	}
	return written, nil
}

func (c *conn) takeDeliveryLocked(now time.Time) (batch [][]byte, charged deliveryUsage) {
	q := c.deliveryQ
	size := 0
	for len(batch) < deliveryBatchFrames {
		e := q.pending.Front()
		if e == nil {
			break
		}
		f := e.Value.(*deliveryFrame)
		if !f.expires.IsZero() && !now.Before(f.expires) {
			c.detachDeliveryLocked(e)
			c.chargeDeliveryLocked(f.class, -1, -len(f.data))
			continue
		}
		n, b := f.cost()
		if len(batch) != 0 && (f.solo || b > deliveryBatchBytes-size) {
			break
		}
		c.detachDeliveryLocked(e)
		if f.chunks == nil {
			batch = append(batch, f.data)
		} else {
			batch = append(batch, f.chunks...)
		}
		size += b
		charged.add(f.class, n, b)
		if f.solo || size >= deliveryBatchBytes {
			break
		}
	}
	if len(batch) == 0 && q.notifyClose {
		q.notifyClose = false
		data, _ := wire.EncodeRelay([]*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpClosed, Payload: []byte{byte(c.reason)}}}, 1)
		c.chargeDeliveryLocked(deliveryControl, 1, len(data))
		charged.add(deliveryControl, 1, len(data))
		batch = append(batch, data)
		size = len(data)
	}
	q.writingBytes = size
	deliveryPeak(&c.server.dlMetrics.writingPeak, int64(size))
	return batch, charged
}
