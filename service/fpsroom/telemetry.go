package fpsroom

import (
	"io"
	"slices"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// Telemetry is optional, trusted, synchronous owner instrumentation. As with
// OnSnapshot, views are read-only and callbacks must not block on IO. World
// rules, wire frames and per-peer replication rights are unchanged.
type Telemetry struct {
	// OnStart gets the initial state after the start gate, before the first deadline.
	OnStart func(fpsarena.Snapshot, time.Time)
	// Observe requests collection of executed shots (including real misses).
	// Runs after Step, inside the owner work interval, before publication.
	Observe func(fpsarena.Snapshot, []fpsarena.ExecutedShot)
	// EndStep runs after enqueue, outside the timed interval.
	EndStep func(TickTiming)
	// Optional partition of successful update-writer bytes, by authenticated connection ID.
	FirstGroupLastSeat uint64
	// PerLink 记录每个已配置连接身份的应用层实读、实写与独立编码开销。
	PerLink bool
}

type TickTiming struct {
	Tick                       uint64
	End                        time.Time
	Work, WorldStep, StartLate time.Duration
	// Source is the pre-Step instant whose UnixNano is carried on the update.
	// Subtract the OnStart time locally to measure with the monotonic clock;
	// no monotonic value is transmitted or compared between processes.
	Source time.Time
}

type transportCounters struct {
	admitted, refused, ended, overflow              atomic.Uint64
	firstBytes, otherBytes, encodeNS, framesEncoded atomic.Uint64
}

type linkCounters struct {
	readBytes, writeBytes, encodeNS, framesEncoded atomic.Uint64
}

// LinkTotals 按认证 ID 跨回连单调累计；View 是用于复制的世界席位。
// Queue 是采样时待发的发布数（不含正在写的帧），不是累计量。
type LinkTotals struct {
	ID, View, ReadBytes, WriteBytes, EncodeNS, FramesEncoded uint64
	Queue                                                    int
}

// LinkTotals 按 ID 顺序各采一次，复用 dst 的容量；未开启 PerLink 时返回空切片。
// 未接入或已断开的 ID 也保留，待发数为零。各 socket 的读写持续推进，不暂停 writer。
func (s *Server) LinkTotals(dst []LinkTotals) []LinkTotals {
	dst = dst[:0]
	if s.links == nil {
		return dst
	}
	dst = slices.Grow(dst, len(s.links))
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.links {
		id := s.ids[i]
		view := s.cfg.ReadOnlyViews[id]
		if view == 0 {
			view = id
		}
		c := &s.links[i]
		v := LinkTotals{ID: id, View: view, ReadBytes: c.readBytes.Load(), WriteBytes: c.writeBytes.Load(), EncodeNS: c.encodeNS.Load(), FramesEncoded: c.framesEncoded.Load()}
		if p := s.active[id]; p != nil && p.ctx.Err() == nil {
			v.Queue = len(p.out)
		}
		dst = append(dst, v)
	}
	return dst
}

// TransportTotals are process-local monotonic counters, not simulation events.
// Writer bytes count positive application update Write results, including
// framing and partial writes, excluding hello/welcome and kernel/TCP overhead.
type TransportTotals struct {
	Connected                                       int
	Admitted, Refused, Ended, InputOverflow         uint64
	FirstBytes, OtherBytes, EncodeNS, FramesEncoded uint64
	QueueDisconnects, RejectedInputs                uint64
}

// Connected counts admitted, non-cancelled sockets; listening sockets and
// incomplete handshakes cannot open a host's start gate.
func (s *Server) Connected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.active {
		if p.ctx.Err() == nil {
			n++
		}
	}
	return n
}

func (s *Server) TransportTotals() TransportTotals {
	v := TransportTotals{Connected: s.Connected(), QueueDisconnects: s.QueueDisconnects(), RejectedInputs: s.RejectedInputs()}
	if c := s.transport; c != nil {
		v.Admitted, v.Refused, v.Ended, v.InputOverflow = c.admitted.Load(), c.refused.Load(), c.ended.Load(), c.overflow.Load()
		if s.links == nil {
			v.FirstBytes, v.OtherBytes = c.firstBytes.Load(), c.otherBytes.Load()
			v.EncodeNS, v.FramesEncoded = c.encodeNS.Load(), c.framesEncoded.Load()
		} else {
			// 与逐条观测同源，不在每条 socket 的热路径重复更新分组计数器。
			for i := range s.links {
				link := &s.links[i]
				if s.ids[i] <= s.cfg.Telemetry.FirstGroupLastSeat {
					v.FirstBytes += link.writeBytes.Load()
				} else {
					v.OtherBytes += link.writeBytes.Load()
				}
				v.EncodeNS += link.encodeNS.Load()
				v.FramesEncoded += link.framesEncoded.Load()
			}
		}
	}
	return v
}

// Count only what the socket transferred; net.Conn can return both a positive
// n and an error on the same call. Wrappers are installed after welcome.
type measuredReader struct {
	r     io.Reader
	bytes *atomic.Uint64
}

func (m measuredReader) Read(b []byte) (int, error) {
	n, err := m.r.Read(b)
	if n > 0 {
		m.bytes.Add(uint64(n))
	}
	return n, err
}

type measuredWriter struct {
	w     io.Writer
	bytes *atomic.Uint64
}

func (m measuredWriter) Write(b []byte) (int, error) {
	n, err := m.w.Write(b)
	if n > 0 {
		m.bytes.Add(uint64(n))
	}
	return n, err
}
