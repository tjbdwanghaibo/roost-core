package wire

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"time"
)

// 分片仅用于已协商 DL1 的连接，两方向都是单独的 RS 控制帧，Seq=0。
const (
	RelayOpDeliveryChunkUp   uint32 = 87
	RelayOpDeliveryChunkDown uint32 = 72

	deliveryChunkVersion = 1
	// DeliveryChunkHeaderSize 是 version:u8 | kind:u8 | total:u32be | offset:u32be | sha256:32 的长度。
	DeliveryChunkHeaderSize = 10 + sha256.Size
	// DeliveryMaxAssembly 是完整 DL1 信封（含元数据）的硬上限，不是 RS 单帧上限。
	DeliveryMaxAssembly = 384 << 10
	// DeliveryAssemblyTimeout 从首片算起；收到续片不延长时限。
	DeliveryAssemblyTimeout = 5 * time.Second
)

func assemblyLimit(maxTotal int) int {
	if maxTotal <= 0 {
		return DeliveryMaxAssembly
	}
	return min(maxTotal, DeliveryMaxAssembly)
}

func chunkable(kind uint8) bool { return kind == DeliveryCheckpoint || kind == DeliveryLatest }

// Body 是不透明字节。只给现有严格解码器送入头和元数据，避免为了校验而复制大 Body。
func validateChunkEnvelope(data []byte) error {
	if len(data) < deliveryHeaderSize || !chunkable(data[1]) {
		return fmt.Errorf("%w: not a DL1 baseline", ErrInvalidPacket)
	}
	end := deliveryHeaderSize + int(binary.BigEndian.Uint16(data[2:4]))
	if end > len(data) {
		return fmt.Errorf("%w: truncated DL1 chunked metadata", ErrInvalidPacket)
	}
	_, err := DecodeDelivery(data[:end])
	return err
}

// SplitDelivery 将完整的 Checkpoint/Latest 信封拆成独立拥有的 RS 载荷，不含 RS 帧头。
// maxFramePayload 包含 42 字节片头，每片必须至少容得下一个数据字节；maxTotal<=0 使用
// DeliveryMaxAssembly。普通小信封由调用方继续走 RelayOpDeliveryUp/Down，无需拆片。
func SplitDelivery(data []byte, maxFramePayload, maxTotal int) ([][]byte, error) {
	if len(data) > assemblyLimit(maxTotal) || uint64(len(data)) > math.MaxUint32 || maxFramePayload <= DeliveryChunkHeaderSize {
		return nil, ErrPacketTooBig
	}
	if err := validateChunkEnvelope(data); err != nil {
		return nil, err
	}
	// 即使配置比 u32 更大，单个 RS payload_size 也得装得下（包括片头）。
	span := int(min(uint64(maxFramePayload), uint64(math.MaxUint32))) - DeliveryChunkHeaderSize
	sum := sha256.Sum256(data)
	chunks := make([][]byte, 0, 1+(len(data)-1)/span)
	for off := 0; off < len(data); {
		n := min(span, len(data)-off)
		chunk := make([]byte, DeliveryChunkHeaderSize+n)
		chunk[0], chunk[1] = deliveryChunkVersion, data[1]
		binary.BigEndian.PutUint32(chunk[2:6], uint32(len(data)))
		binary.BigEndian.PutUint32(chunk[6:10], uint32(off))
		copy(chunk[10:DeliveryChunkHeaderSize], sum[:])
		copy(chunk[DeliveryChunkHeaderSize:], data[off:off+n])
		chunks = append(chunks, chunk)
		off += n
	}
	return chunks, nil
}

// DeliveryAssembler 顺序接收一条连接一个方向的分片。零值可用，不能并发使用；
// 跨连接、任期作废或放弃未完成的传输时 Reset。分片不能跨这些边界拼接。
type DeliveryAssembler struct {
	buf      []byte
	sum      [sha256.Size]byte
	total    uint32
	kind     uint8
	deadline time.Time
}

// Reset 放弃未完成的信封，释放对缓冲的引用，不影响已交付的信封。
func (a *DeliveryAssembler) Reset() { *a = DeliveryAssembler{} }

// Push 接收一片已通过外层 RS 长度、控制码、Seq 和协商检查的载荷。
// 未完成时只返回 (nil,nil)；错误会清除整笔。maxTotal<=0 使用 DeliveryMaxAssembly。
// 到期后在下次 Push 丢弃旧状态：迟到续片报错，从零开始的新首片可独立开局。
// 完成时返回拥有所有权的、通过 SHA-256 和 DL1 语法校验的原信封；调用方仍需
// DecodeDelivery 并用当前连接核验内部 epoch、generation 和业务权限，才可应用。
func (a *DeliveryAssembler) Push(chunk []byte, maxTotal int, now time.Time) (complete []byte, err error) {
	defer func() {
		if err != nil || complete != nil {
			a.Reset()
		}
	}()
	if len(chunk) <= DeliveryChunkHeaderSize || chunk[0] != deliveryChunkVersion || !chunkable(chunk[1]) {
		return nil, fmt.Errorf("%w: DL1 chunk header or empty fragment", ErrInvalidPacket)
	}
	total := binary.BigEndian.Uint32(chunk[2:6])
	off := binary.BigEndian.Uint32(chunk[6:10])
	part := chunk[DeliveryChunkHeaderSize:]
	if uint64(total) > uint64(assemblyLimit(maxTotal)) {
		return nil, ErrPacketTooBig
	}
	if total < deliveryHeaderSize || off > total || uint64(len(part)) > uint64(total-off) {
		return nil, fmt.Errorf("%w: DL1 chunk bounds", ErrInvalidPacket)
	}
	if a.buf != nil && !now.Before(a.deadline) {
		a.Reset()
		if off != 0 {
			return nil, fmt.Errorf("%w: DL1 chunk assembly expired", ErrInvalidPacket)
		}
	}
	if int(off) != len(a.buf) {
		return nil, fmt.Errorf("%w: non-contiguous DL1 chunk", ErrInvalidPacket)
	}
	sum := [sha256.Size]byte(chunk[10:DeliveryChunkHeaderSize])
	if a.buf == nil {
		a.kind, a.total, a.sum = chunk[1], total, sum
		a.deadline = now.Add(DeliveryAssemblyTimeout)
	} else if chunk[1] != a.kind || total != a.total || sum != a.sum {
		return nil, fmt.Errorf("%w: inconsistent DL1 chunks", ErrInvalidPacket)
	}

	// 首片只分配实际收到的字节，而非对方声明的 total。续片按需倍增，容量不超过 total。
	end := int(off) + len(part)
	if end > cap(a.buf) {
		c := cap(a.buf)
		buf := make([]byte, end, max(end, c+min(c, int(total)-c)))
		copy(buf, a.buf)
		a.buf = buf
	} else {
		a.buf = a.buf[:end]
	}
	copy(a.buf[off:end], part)
	if end != int(total) {
		return nil, nil
	}
	if sha256.Sum256(a.buf) != a.sum || a.buf[1] != a.kind {
		return nil, fmt.Errorf("%w: DL1 chunk checksum or inner kind mismatch", ErrInvalidPacket)
	}
	if err := validateChunkEnvelope(a.buf); err != nil {
		return nil, err
	}
	return a.buf, nil
}
