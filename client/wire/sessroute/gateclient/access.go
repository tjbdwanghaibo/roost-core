package gateclient

import (
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"google.golang.org/protobuf/encoding/protowire"
)

// AccessRequest identifies a Game operation, not a target FPS owner. Both IDs
// come from the consuming game's generated RoomAccess protocol.
type AccessRequest struct {
	RequestID, ResponseID       uint32
	RoomID                      int64
	Epoch, Round                uint64
	FrameMode, ReplaceAdmission string
}

func requestBody(a AccessRequest, profile string) ([]byte, error) {
	if a.RoomID <= 0 || a.Epoch == 0 || a.Round == 0 || (a.FrameMode != sessroute.FrameNormal && a.FrameMode != sessroute.FrameShots) || len(a.ReplaceAdmission) > 256 {
		return nil, sessroute.ErrWire
	}
	var p []byte
	for i, v := range [...]uint64{uint64(a.RoomID), a.Epoch, a.Round} {
		p = protowire.AppendVarint(protowire.AppendTag(p, protowire.Number(i+1), protowire.VarintType), v)
	}
	p = protowire.AppendString(protowire.AppendTag(p, 4, protowire.BytesType), profile)
	if a.ReplaceAdmission != "" {
		p = protowire.AppendString(protowire.AppendTag(p, 5, protowire.BytesType), a.ReplaceAdmission)
	}
	return p, nil
}

// AccessError preserves the consuming game's generated error code (including its
// room_route_fence_pending). The read loop remains alive to process Fence/Ack.
type AccessError struct {
	Code   int32
	Reason string
}

func (e *AccessError) Error() string { return fmt.Sprintf("RoomAccess code %d: %s", e.Code, e.Reason) }

// Access code zero is proto3's default; an explicit success code is optional.
func accessResult(p []byte) ([]byte, error) {
	var code uint64
	var reason string
	var admission []byte
	var seen byte
	for len(p) > 0 {
		n, t, k := protowire.ConsumeTag(p)
		if k < 0 {
			return nil, sessroute.ErrWire
		}
		p = p[k:]
		if n >= 1 && n <= 3 {
			bit := byte(1) << n
			if seen&bit != 0 {
				return nil, sessroute.ErrWire
			}
			seen |= bit
		}
		switch n {
		case 1:
			if t != protowire.VarintType {
				return nil, sessroute.ErrWire
			}
			v, k := protowire.ConsumeVarint(p)
			if k < 0 {
				return nil, sessroute.ErrWire
			}
			code = v
			p = p[k:]
		case 2, 3:
			if t != protowire.BytesType {
				return nil, sessroute.ErrWire
			}
			v, k := protowire.ConsumeBytes(p)
			if k < 0 || len(v) > sessroute.MaxControlPayload {
				return nil, sessroute.ErrWire
			}
			if n == 2 {
				reason = string(v)
			} else {
				admission = v
			}
			p = p[k:]
		default:
			k := protowire.ConsumeFieldValue(n, t, p)
			if k < 0 {
				return nil, sessroute.ErrWire
			}
			p = p[k:]
		}
	}
	if code != 0 {
		return nil, &AccessError{int32(code), reason}
	}
	if len(admission) == 0 {
		return nil, sessroute.ErrWire
	}
	return admission, nil
}
