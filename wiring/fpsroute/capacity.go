package fpsroute

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// CapacityProfile 是单个 Node 的静态传输档，不是整机 RSS 或进程内存上限。
// Overlap 是每个数据对端的额外未结信用；0 有意义。Rooms/SeatsPerRoom 是
// 此节点的最坏准入包络，不假设一房均匀分散到各 Gate 或各哈希 lane。
type CapacityProfile struct {
	Rooms, SeatsPerRoom, Overlap int
	BudgetBytes                  int64
	// 零表示除本功能规定分项外，没有再向本账声明其他内存（不是进程用量为零）。
	OtherResidentBytes, PerRoomResidentBytes int64
	// SafetyPercent=0 采用 25%；可选 1..1000。Records=0 采用 max(16,2*Rooms)。
	SafetyPercent, Records int
}

var ErrCapacity = managed.ErrNodeCapacity

// CapacityEstimate 是该节点静态包络的分项净预算，不是 RSS 硬限制。TransportBytes
// 含库队列、调用、回调、连接暂存与账本；GateWriterBytes 含在写的两帧/席。
// 世界/导航/其他业务只有运维显式声明的部分才计入；不代替部署高水位测量。
type CapacityEstimate struct {
	Enabled                                                     bool
	DataPeers, LiveSlots, PeerCredits, NodeCredits, RecordLimit int

	PendingBytes, QueueOverheadBytes, CallBytes int64
	CallbackBytes, ConnectionBytes, LedgerBytes int64

	TransportBytes, GateWriterBytes, OtherResidentBytes, RoomResidentBytes int64
	SafetyPercent                                                          int
	SafetyBytes, RequiredBytes                                             int64
}

// Shape bounds keep every intermediate int64 product below MaxInt64, even on a
// 64-peer node with maxFrame payloads. Check conversion to the NATS int API separately.
const (
	maxCapRooms        = 1 << 16
	maxCapSeats        = 128 // managed.Host's frozen real-seat roster
	maxCapOverlap      = 1 << 16
	queueItemAllowance = 512 // Msg, queue node and subject allowance, not an ABI assertion
	callAllowance      = 2048
	capGateReadSource  = 64 << 10 // 最大借用的 Gate TCP 读池缓冲
	capWriterThreshold = 1 << 20  // 接受的最大连接 WriteBufferSize，旧档不限制
	capBrokerPayload   = 64 << 20 // 固定估算包络；不按解包后的短 ACK 计 parser 暂存
	maxCapRecords      = 1 << 20
)

type subLimit struct{ messages, bytes int }

func incomingLimit(l permission, c Config, limit int, e CapacityEstimate) (subLimit, error) {
	if !e.Enabled {
		return subLimit{32, 2 * limit}, nil
	}
	k, packet := maxCtl+1, limit // cold control and its potentially large Freeze answer
	switch l.ch {
	case "control", "ackc":
	case "acki":
		k, packet = e.PeerCredits+1, header
	default:
		k, packet = e.PeerCredits+1, metaAllowance+sessroute.InputSize
		if c.Local.Role == Gate {
			packet = metaAllowance + c.Catalog.FrameLimit()
		}
	}
	b := int64(k) * int64(packet)
	if b > math.MaxInt {
		return subLimit{}, ErrCapacity
	}
	return subLimit{k, int(b)}, nil
}

// EstimateCapacity 与 New 使用同一计算，预算不足时也返回可用于配置的估算。
// brokerMaxPayload 是实配最大消息，不是平均帧。nil 档返回 Enabled=false。
func EstimateCapacity(c Config, brokerMaxPayload int64) (CapacityEstimate, error) {
	if err := c.validate(); err != nil {
		return CapacityEstimate{}, err
	}
	if c.Capacity == nil {
		return CapacityEstimate{}, nil
	}
	p := *c.Capacity
	if c.Catalog == nil || c.Catalog.FrameLimit() <= 0 || c.Catalog.FrameLimit() > maxFrame || brokerMaxPayload < int64(c.Catalog.FrameLimit()+metaAllowance) {
		return CapacityEstimate{}, ErrConfig
	}
	if p.Rooms < 1 || p.Rooms > maxCapRooms || p.SeatsPerRoom < 1 || p.SeatsPerRoom > maxCapSeats || p.Overlap < 0 || p.Overlap > maxCapOverlap || p.BudgetBytes < 0 {
		return CapacityEstimate{}, ErrCapacity
	}
	if p.OtherResidentBytes < 0 || p.PerRoomResidentBytes < 0 || p.SafetyPercent < 0 || p.SafetyPercent > 1000 || p.Records < 0 || p.Records > maxCapRecords || p.Records != 0 && p.Records < p.Rooms || brokerMaxPayload > capBrokerPayload {
		return CapacityEstimate{}, ErrCapacity
	}
	limit := int(min(brokerMaxPayload, int64(max(maxCold, c.Catalog.FrameLimit()+metaAllowance))))
	// A legal grant is bounded by the data metadata envelope (including header).
	// Account for the JSON array, commas and outer packet header in a Freeze reply.
	if header+2+p.SeatsPerRoom*(metaAllowance-header+1) > limit {
		return CapacityEstimate{}, ErrCapacity
	}
	games, owners, gates := 0, 0, 0
	for _, peer := range append([]Peer{c.Local}, c.Peers...) {
		switch peer.Role {
		case Game:
			games++
		case FPS:
			owners++
		case Gate:
			gates++
		}
	}
	if games == 0 || owners == 0 || gates == 0 {
		return CapacityEstimate{}, ErrConfig
	}
	e := CapacityEstimate{Enabled: true, RecordLimit: p.Records, SafetyPercent: p.SafetyPercent, OtherResidentBytes: p.OtherResidentBytes}
	if e.RecordLimit == 0 {
		e.RecordLimit = max(16, 2*p.Rooms)
	}
	if e.SafetyPercent == 0 {
		e.SafetyPercent = 25
	}
	switch c.Local.Role {
	case FPS:
		e.DataPeers = gates
	case Gate:
		e.DataPeers = owners
	}
	if e.DataPeers != 0 {
		e.LiveSlots = p.Rooms * p.SeatsPerRoom
		e.PeerCredits = e.LiveSlots + p.Overlap
		e.NodeCredits = e.LiveSlots + e.DataPeers*p.Overlap
	}
	for _, l := range linksFor(c) {
		if l.dst != c.Local {
			continue
		}
		s, err := incomingLimit(l, c, limit, e)
		if err != nil {
			return CapacityEstimate{}, err
		}
		e.PendingBytes += int64(s.bytes)
		e.QueueOverheadBytes += int64(s.messages) * queueItemAllowance
		// One serial callback per subscription, counted in Qsub while executing.
		// Allow additional decode/encode/handoff scratch, not a second copy of Msg.Data.
		if l.ch == "control" || l.ch == "ackc" {
			e.CallbackBytes += 3*int64(limit) + callAllowance
		} else if !l.reply {
			e.CallbackBytes += 2*int64(s.bytes/s.messages) + callAllowance
		} else {
			e.CallbackBytes += callAllowance
		}
	}
	if c.Local.Role == Game {
		// JSON, outgoing cold packet, matched answer retained by the live caller.
		e.CallBytes = maxCtl * (3*int64(limit) + callAllowance)
		e.LedgerBytes = int64(len(c.Peers)) * maxCtl * 512
	} else {
		body, source := sessroute.InputSize, capGateReadSource // Gate borrowed TCP read pool (not just its 53 B slice)
		if c.Local.Role == FPS {
			body = c.Catalog.FrameLimit()
			source = body + 5
		}
		// Source backing, serialized metadata, contiguous outbound packet, waiter.
		e.CallBytes = int64(e.LiveSlots) * int64(source+metaAllowance+body+metaAllowance+callAllowance)
		e.LedgerBytes = int64(e.NodeCredits)*512 + int64(e.RecordLimit)*(1024+int64(p.SeatsPerRoom)*128)
		if c.Local.Role == FPS && !c.LegacyPushACK {
			// The reserved owner retains one exact, bounded Prepare grant per live seat.
			e.LedgerBytes += int64(e.LiveSlots) * (metaAllowance + 512)
		}
	}
	// 逻辑保留：reader、最大 broker 消息的拆包/转交，writer 阈值 + 一次 PUB
	// (含协议行)，给扩容前后的 backing 留空间。不声称控制共享连接的其他使用者。
	e.ConnectionBytes = 32<<10 + 3*brokerMaxPayload + 4*(capWriterThreshold+int64(limit)+4096)
	e.TransportBytes = e.PendingBytes + e.QueueOverheadBytes + e.CallBytes + e.CallbackBytes + e.ConnectionBytes + e.LedgerBytes
	if c.Local.Role == Gate {
		e.GateWriterBytes = 2 * int64(e.LiveSlots) * int64(16+sessroute.EnvelopeSize(sessroute.MaxTag, c.Catalog.FrameLimit()))
	}
	if !capAddProduct(&e.RoomResidentBytes, int64(p.Rooms), p.PerRoomResidentBytes) {
		return CapacityEstimate{}, ErrCapacity
	}
	subtotal := e.TransportBytes + e.GateWriterBytes
	if !capAddProduct(&subtotal, 1, e.OtherResidentBytes) || !capAddProduct(&subtotal, 1, e.RoomResidentBytes) {
		return CapacityEstimate{}, ErrCapacity
	}
	// ceil(subtotal * percent / 100) without overflowing the intermediate product.
	e.SafetyBytes = (subtotal%100*int64(e.SafetyPercent) + 99) / 100
	if !capAddProduct(&e.SafetyBytes, subtotal/100, int64(e.SafetyPercent)) {
		return CapacityEstimate{}, ErrCapacity
	}
	e.RequiredBytes = subtotal
	if !capAddProduct(&e.RequiredBytes, 1, e.SafetyBytes) {
		return CapacityEstimate{}, ErrCapacity
	}
	return e, nil
}

// Values are nonnegative; caller checks the deployment inputs before arithmetic.
func capAddProduct(dst *int64, a, b int64) bool {
	if a != 0 && b > (math.MaxInt64-*dst)/a {
		return false
	}
	*dst += a * b
	return true
}

func (n *Node) configureCapacity(brokerMaxPayload int64, writerThreshold int) error {
	if n.cfg.Capacity == nil {
		return nil
	}
	if writerThreshold > capWriterThreshold {
		return ErrCapacity
	}
	frozen := *n.cfg.Capacity
	n.cfg.Capacity = &frozen
	e, err := EstimateCapacity(n.cfg, brokerMaxPayload)
	if err != nil {
		return err
	}
	if e.RequiredBytes > frozen.BudgetBytes {
		return ErrCapacity
	}
	n.capacity = newCapacityLedger(e)
	return nil
}

// CapacityStats 不暴露 run/玩家/代次。Outstanding 是尚未结清的数据请求，Debt
// 是其中调用方已退出的数；Control 字段按同一口径。Close/超时不证明连接已排空。
type CapacityStats struct {
	CapacityEstimate
	BudgetBytes                                                         int64
	ReservedRooms, ReservedSeats, Records, LiveCalls, Outstanding, Debt int
	ControlLive, ControlOutstanding, ControlDebt                        int
	LateACKs, InvalidACKs                                               uint64
}

func (n *Node) CapacityStats() CapacityStats {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := n.capacity
	if c == nil {
		return CapacityStats{}
	}
	c.collect(nowMillis())
	return CapacityStats{CapacityEstimate: c.estimate, BudgetBytes: n.cfg.Capacity.BudgetBytes, ReservedRooms: c.rooms, ReservedSeats: c.seats, Records: len(c.records), LiveCalls: n.io, Outstanding: len(c.credits), Debt: c.debt, ControlLive: n.ctl, ControlOutstanding: len(c.control), ControlDebt: c.controlDebt, LateACKs: c.late, InvalidACKs: c.invalidACK}
}
