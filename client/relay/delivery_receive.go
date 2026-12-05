package relay

import (
	"errors"
	"fmt"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func stateKey(m wire.DeliveryMeta) deliveryKey {
	return deliveryKey{m.Stream, m.Group, m.Key, m.From, m.Target, m.Msg}
}

// receiveDelivery is called only by the current socket's reader; another connection cannot be
// installed until it exits. Send methods and application callbacks never run under Client.mu.
func (c *Client) receiveDelivery(fn func(*Delivery, wire.DeliveryMessage) bool, f Frame) (wire.RelayReason, error) {
	d, err := c.Delivery()
	if err != nil || f.Slot != 0 || len(f.Payload) > c.opts.MaxPayloadBytes {
		return wire.RelayReasonProtocol, fmt.Errorf("%w: DL1 down outside negotiated frame", wire.ErrInvalidPacket)
	}
	data := f.Payload
	if f.MsgID == wire.RelayOpDeliveryChunkDown {
		data, err = d.s.assembly.Push(f.Payload, c.opts.DeliveryBaselineMaxBytes, time.Now())
		if err != nil {
			return wire.RelayReasonProtocol, err
		}
		if data == nil {
			return wire.RelayReasonNone, nil
		}
	}
	v, err := wire.DecodeDelivery(data)
	if err != nil {
		return wire.RelayReasonProtocol, err
	}
	if (v.Kind == wire.DeliveryLatest || v.Kind == wire.DeliveryCheckpoint) && len(data) > c.opts.DeliveryBaselineMaxBytes {
		return wire.RelayReasonProtocol, wire.ErrPacketTooBig
	}
	m := v.Meta
	if m.Generation != d.Generation() || m.Epoch != d.Epoch() {
		return wire.RelayReasonNone, nil
	}
	apply := func() bool { return fn != nil && fn(d, v) }
	// Protocol errors terminate a session. A failed application is NOT a protocol error and
	// does not advance progress; an I/O failure closes the socket and follows normal reconnect.
	switch v.Kind {
	case wire.DeliveryEvent:
		if m.Cursor == 0 {
			return wire.RelayReasonProtocol, fmt.Errorf("%w: event without cursor", wire.ErrInvalidPacket)
		}
		c.mu.Lock()
		recovery := c.host.candidate && m.Stream == c.dl.recoveryStream
		if recovery && !c.dl.checkpoint {
			c.mu.Unlock()
			break
		} // a failed checkpoint cannot be bypassed as an ordinary seat event
		req := c.dl.requests[m.Stream]
		applied, known := c.dl.progress.Applied[m.Stream]
		floor := c.dl.floors[m.Stream]
		cursor := max(applied, floor)
		if recovery {
			cursor = c.dl.recoveryCursor
		} else if !known {
			c.dl.progress.Applied[m.Stream] = 0
		}
		c.mu.Unlock()
		switch {
		case m.Cursor <= cursor:
			if !recovery && m.Cursor > floor {
				err = d.Applied(m.Stream)
			} // repeat ACK; no repeat gameplay effect
		case m.Cursor != cursor+1:
			if recovery {
				c.mu.Lock()
				c.dl.boundary = false
				c.mu.Unlock()
			}
			err = d.resume(m.Stream, resumeGap, cursor)
		case apply():
			c.mu.Lock()
			// 回调返回 true 就是玩法已经应用，回调期间 Close 也要记下这个游标：DeliveryProgress 要和玩法
			// 状态一致。连接与任期只在本读协程上变，这里的判断只防句柄已不属于当前连接。
			if !d.boundLocked() {
				c.mu.Unlock()
				break
			}
			if pending := c.dl.requests[m.Stream]; pending != nil && pending.cursor < m.Cursor {
				delete(c.dl.requests, m.Stream) // previous point; never retire a newer request
			}
			if recovery {
				c.dl.recoveryCursor = m.Cursor
				c.dl.boundary = false
			} else {
				c.dl.progress.Applied[m.Stream] = m.Cursor
			}
			c.mu.Unlock()
			if !recovery {
				err = d.Applied(m.Stream)
			}
		default:
			// A declined event is not progress. Let a later hint retry, but keep the
			// gap latch so replaying this same failed prefix cannot create a loop.
			c.mu.Lock()
			if req != nil && c.dl.requests[m.Stream] == req {
				req.stalled = true
			}
			c.mu.Unlock()
		}
	case wire.DeliveryLatest, wire.DeliveryDelta:
		if m.Version == 0 || m.Key == "" {
			return wire.RelayReasonProtocol, fmt.Errorf("%w: state needs key and version", wire.ErrInvalidPacket)
		}
		key := stateKey(m)
		c.mu.Lock()
		version, base := c.dl.versions[key]
		cursor := c.dl.progress.Applied[m.Stream]
		resume := max(cursor, c.dl.floors[m.Stream])
		c.mu.Unlock()
		switch {
		case base && m.Version <= version: // never roll back
		case m.After > cursor:
			err = d.resume(m.Stream, resumeGap, resume)
			if err == nil {
				err = d.NeedFull(m)
			}
		case v.Kind == wire.DeliveryDelta && (!base || version != m.Base):
			err = d.NeedFull(m)
		case apply():
			c.mu.Lock()
			if d.currentLocked() {
				c.dl.versions[key] = m.Version
			}
			c.mu.Unlock()
		}
	case wire.DeliveryCheckpoint:
		c.mu.Lock()
		candidate := c.host.candidate
		if candidate {
			c.dl.checkpoint = false
			c.dl.boundary = false
			c.dl.readySent = false
			c.dl.recoveryStream = m.Stream
		}
		c.mu.Unlock()
		if candidate && apply() {
			c.mu.Lock()
			if d.currentLocked() {
				clear(c.dl.versions)
				c.dl.checkpoint = true
				c.dl.boundary = false
				c.dl.readySent = false
				c.dl.recoveryCursor = m.Cursor
				c.dl.recoveryStream = m.Stream
			}
			c.mu.Unlock()
		}
	case wire.DeliveryReceipt:
		retry := false
		c.mu.Lock()
		req := c.dl.requests[m.Stream]
		switch m.Code {
		case "reset": // a revoked subscription/baseline is not an implicitly applied event
			for k := range c.dl.versions {
				if (m.Stream == "" || k.stream == m.Stream) && (m.Group == "" || k.group == m.Group) && (m.Key == "" || k.key == m.Key) {
					delete(c.dl.versions, k)
				}
			}
			if m.Stream != "" && m.Key == "" && m.Cursor > c.dl.floors[m.Stream] {
				c.dl.floors[m.Stream] = m.Cursor
				// A reset can also be an unsolicited revocation. Retry only a named
				// Resume that actually needs the new floor; duplicates cannot loop.
				retry = req != nil && req.cursor < m.Cursor
			}
		case "gap":
			// 恢复流上的 gap 是 relay 对游标越界的 Resume 的回答：它没有重放，此前给出的追平边界照旧有效，
			// 也不会再发 caught_up，所以这里不动 boundary。
			delete(c.dl.requests, m.Stream)
		case "applied":
			// relay 的账本跨房主任期保留，这条确认换任期后仍然有效；记录不超过玩法自己已应用的游标。
			if n := min(m.Cursor, c.dl.progress.Applied[m.Stream]); m.Stream != "" && n > c.dl.acked[m.Stream] {
				c.dl.acked[m.Stream] = n
			}
		}
		ready := m.Code == "caught_up" && c.host.candidate && c.dl.checkpoint && c.dl.recoveryCursor == m.Cursor && c.dl.recoveryStream == m.Stream
		isRecovery := c.host.candidate && c.dl.recoveryStream == m.Stream
		if isRecovery && m.Code == "caught_up" {
			c.dl.boundary = ready
			if ready {
				// relay 只认最近一次边界上的 Ready：边界重新给出（候选的 Resume 让它重放过）时，此前发的
				// Ready 可能已被 not_ready 拒绝，在这个边界上要能再发一次。
				c.dl.readySent = false
			}
		}
		local := max(c.dl.progress.Applied[m.Stream], c.dl.floors[m.Stream])
		if req != nil {
			switch {
			case m.Code == "caught_up" && (isRecovery || local >= m.Cursor):
				if req.cursor <= m.Cursor {
					delete(c.dl.requests, m.Stream)
				}
			case (m.Code == "resume_page" || m.Code == "caught_up") && local < m.Cursor:
				req.stalled = true // boundary arrived, but cannot authorize advancing
			}
		}
		c.mu.Unlock()
		if m.Code == "caught_up" && (isRecovery && !ready || !isRecovery && local < m.Cursor) {
			if !isRecovery {
				err = d.resume(m.Stream, resumeGap, local)
			}
			break // relay sent a boundary, game has not reached it
		}
		if m.Code == "resume_required" && m.Stream == "" {
			return wire.RelayReasonProtocol, wire.ErrInvalidPacket
		}
		apply() // receipts report admitted/committed/etc.; they never substitute for gameplay
		// Discovery always uses local progress, regardless of the advertised watermark.
		// Only a named, positive page boundary can authorize fetching the next page.
		pageReached := m.Code == "resume_page" && m.Stream != "" && m.Cursor > 0 && local >= m.Cursor
		if retry {
			err = d.Resume(m.Stream) // retry the named request at the new subscription floor
		} else if m.Code == "resume_required" || pageReached {
			err = d.resume(m.Stream, resumeHint, 0)
		}
		if ready && c.opts.AutoHostReady {
			err = d.Ready(m.Cursor)
		}
	case wire.DeliveryIntent, wire.DeliveryNeedFull, wire.DeliveryTransient:
		apply()
	default:
		return wire.RelayReasonProtocol, fmt.Errorf("%w: invalid DL1 down kind %d", wire.ErrInvalidPacket, v.Kind)
	}
	if err != nil && !errors.Is(err, ErrDeliveryStale) && !errors.Is(err, ErrClosed) {
		return wire.RelayReasonDisconnected, err
	}
	return wire.RelayReasonNone, nil
}
