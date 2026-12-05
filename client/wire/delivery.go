package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"errors"
	"fmt"
	"math"
)

// DL1 使用 RS v2 控制帧，两方向的外层 Seq 均为 0。
const (
	RelayOpDeliveryUp   uint32 = 86
	RelayOpDeliveryDown uint32 = 71
)

// DL1 正文中的 kind（与 RS message_id 不同）。
const (
	DeliveryIntent uint8 = iota + 1
	DeliveryEvent
	DeliveryLatest
	DeliveryDelta
	DeliveryTransient
	DeliveryApplied
	DeliveryResume
	DeliveryGroup
	DeliveryCheckpoint
	DeliveryReady
	DeliveryQuery
	DeliveryReceipt
	DeliveryRejectIntent
	DeliveryNeedFull
)

const (
	deliveryVersion    = 1
	deliveryHeaderSize = 4
	deliveryMaxMeta    = 4096
)

// DeliveryMeta 是 DL1 路由元数据。字符串、uint32 数字、uint64 十进制字符串不互相转换；
// 缺席字段取零值。字段顺序仅用于稳定编码，不能用原始 JSON 字节作请求身份。
type DeliveryMeta struct {
	Request    string   `json:"request,omitzero"`
	Stream     string   `json:"stream,omitzero"`
	Key        string   `json:"key,omitzero"`
	Group      string   `json:"group,omitzero"`
	Code       string   `json:"code,omitzero"`
	Ref        string   `json:"ref,omitzero"`
	Msg        uint32   `json:"msg,omitzero"`
	Target     uint32   `json:"target,omitzero"`
	From       uint32   `json:"from,omitzero"`
	Slots      []uint32 `json:"slots,omitempty"`
	Epoch      uint64   `json:"epoch,string,omitzero"`
	Cursor     uint64   `json:"cursor,string,omitzero"`
	Version    uint64   `json:"version,string,omitzero"`
	Base       uint64   `json:"base,string,omitzero"`
	After      uint64   `json:"after,string,omitzero"`
	Generation uint64   `json:"generation,string,omitzero"`
	TTL        uint32   `json:"ttl,omitzero"`
}

// DeliveryMessage 是 DL1 正文，不含 RS 帧头。Body 不透明，可以包含任意字节。
type DeliveryMessage struct {
	Kind uint8
	Meta DeliveryMeta
	Body []byte
}

// json/v2 严格检查 UTF-8、重复键、大小写、整数语法和范围；默认将 null 解为零值，
// 但 DL1 只允许「缺席」取默认值，所以顶层、字段值以及 slots 的元素都不能是 null。
var deliveryNoNull = json.WithUnmarshalers(json.UnmarshalFromFunc(func(d *jsontext.Decoder, _ any) error {
	if d.PeekKind() == 'n' {
		return errors.New("unexpected null")
	}
	return errors.ErrUnsupported // 其余值走标准库的类型解码
}))

func (m *DeliveryMeta) validateTarget() error {
	if m.Target != 0 && m.Group != "" {
		return fmt.Errorf("%w: DL1 target and group are mutually exclusive", ErrInvalidPacket)
	}
	return nil
}

// EncodeDelivery 生成 version | kind | metaLen:u16be | JSON | body，不写 RS 帧头。
// RS 的部署上限由外层 EncodeRelay / WriteRelay 另行执行。
func EncodeDelivery(m DeliveryMessage) ([]byte, error) {
	if m.Kind < DeliveryIntent || m.Kind > DeliveryNeedFull {
		return nil, fmt.Errorf("%w: DL1 kind %d", ErrInvalidPacket, m.Kind)
	}
	if err := m.Meta.validateTarget(); err != nil {
		return nil, err
	}
	// 编码前先挡住必然超长的输入，避免仅为了返回错误就分配无界的 JSON 缓冲。
	if len(m.Meta.Slots) > deliveryMaxMeta/2 || len(m.Meta.Request) > deliveryMaxMeta ||
		len(m.Meta.Stream) > deliveryMaxMeta || len(m.Meta.Key) > deliveryMaxMeta ||
		len(m.Meta.Group) > deliveryMaxMeta || len(m.Meta.Code) > deliveryMaxMeta || len(m.Meta.Ref) > deliveryMaxMeta {
		return nil, fmt.Errorf("%w: DL1 metadata exceeds %d bytes", ErrInvalidPacket, deliveryMaxMeta)
	}
	meta, err := json.Marshal(&m.Meta)
	if err != nil {
		return nil, fmt.Errorf("%w: DL1 metadata: %v", ErrInvalidPacket, err)
	}
	if len(meta) > deliveryMaxMeta {
		return nil, fmt.Errorf("%w: DL1 metadata exceeds %d bytes", ErrInvalidPacket, deliveryMaxMeta)
	}
	n := deliveryHeaderSize + len(meta)
	if len(m.Body) > math.MaxInt-n || uint64(len(m.Body)) > math.MaxUint32-uint64(n) {
		return nil, ErrPacketTooBig
	}
	out := make([]byte, n+len(m.Body))
	out[0], out[1] = deliveryVersion, m.Kind
	binary.BigEndian.PutUint16(out[2:], uint16(len(meta)))
	copy(out[deliveryHeaderSize:], meta)
	copy(out[n:], m.Body)
	return out, nil
}

// DecodeDelivery 严格校验 DL1 正文并返回独立的玩法载荷。授权、任期与按方向/kind
// 的业务前置条件由已经验证连接上下文的上层判断，不能仅从正文推断。
func DecodeDelivery(data []byte) (DeliveryMessage, error) {
	if uint64(len(data)) > math.MaxUint32 {
		return DeliveryMessage{}, ErrPacketTooBig
	}
	if len(data) < deliveryHeaderSize || data[0] != deliveryVersion || data[1] < DeliveryIntent || data[1] > DeliveryNeedFull {
		return DeliveryMessage{}, fmt.Errorf("%w: DL1 header", ErrInvalidPacket)
	}
	n := int(binary.BigEndian.Uint16(data[2:]))
	if n > deliveryMaxMeta || n > len(data)-deliveryHeaderSize {
		return DeliveryMessage{}, fmt.Errorf("%w: DL1 metadata length %d", ErrInvalidPacket, n)
	}
	var meta DeliveryMeta
	if err := json.Unmarshal(data[deliveryHeaderSize:deliveryHeaderSize+n], &meta, json.RejectUnknownMembers(true), deliveryNoNull); err != nil {
		return DeliveryMessage{}, fmt.Errorf("%w: DL1 metadata: %v", ErrInvalidPacket, err)
	}
	if err := meta.validateTarget(); err != nil {
		return DeliveryMessage{}, err
	}
	return DeliveryMessage{Kind: data[1], Meta: meta, Body: bytes.Clone(data[deliveryHeaderSize+n:])}, nil
}
