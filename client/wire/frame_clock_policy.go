package wire

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"slices"
)

// FrameClockPolicy 是服务端声明的 FC1 房间策略，不从业务载荷或客户端 attrs 推断。
// Inputs 为需统一封帧的不透明业务消息；Latest 为可在普通 Room 以独立限额投递的完整状态。
// 扩展投递房的可靠事件和状态仍使用自己的交付策略，不借本表取得权限。
type FrameClockPolicy struct {
	Hz     int      `json:"hz" config:"hz"`
	Inputs []uint32 `json:"inputs" config:"inputs"`
	Latest []uint32 `json:"latest,omitempty" config:"latest"`
}

func (p FrameClockPolicy) Validate() error {
	if p.Hz != 30 && p.Hz != 60 {
		return fmt.Errorf("FC1: hz must be 30 or 60")
	}
	if len(p.Inputs) == 0 || len(p.Inputs)+len(p.Latest) > 256 {
		return fmt.Errorf("FC1: expected at least one input and at most 256 registered messages")
	}
	seen := make(map[uint32]bool, len(p.Inputs)+len(p.Latest))
	for _, lane := range [][]uint32{p.Inputs, p.Latest} {
		for _, id := range lane {
			if id == 0 || seen[id] {
				return fmt.Errorf("FC1: zero or duplicate message id %d", id)
			}
			seen[id] = true
		}
	}
	return nil
}

// Digest 将版本、时钟档位、两条有边界的消息号列表绑定起来；顺序不影响摘要，不改传入的配置。
func (p FrameClockPolicy) Digest() string {
	if p.Validate() != nil {
		return ""
	}
	b := []byte{'F', 'C', '1', 0, byte(p.Hz)}
	for _, lane := range [][]uint32{p.Inputs, p.Latest} {
		ids := slices.Clone(lane)
		slices.Sort(ids)
		b = binary.BigEndian.AppendUint16(b, uint16(len(ids)))
		for _, id := range ids {
			b = binary.BigEndian.AppendUint32(b, id)
		}
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
