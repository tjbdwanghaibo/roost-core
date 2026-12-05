package delivery

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"maps"
	"slices"
)

// PolicyDigest 将消息号和语义掩码按消息号排序，以固定 8 字节的大端序条目计算摘要。
// 名称用于配置，摘要用于分房和接管；同名但含义不一致的策略不能接手同一局。
func PolicyDigest(mask map[uint32]uint32) string {
	h := sha256.New()
	var pair [8]byte
	for _, id := range slices.Sorted(maps.Keys(mask)) {
		binary.BigEndian.PutUint32(pair[:4], id)
		binary.BigEndian.PutUint32(pair[4:], mask[id])
		h.Write(pair[:])
	}
	return hex.EncodeToString(h.Sum(nil))
}
