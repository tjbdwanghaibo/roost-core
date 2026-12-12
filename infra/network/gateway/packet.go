package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// InternalVersion 是 Gate↔Game 内部协议版本，两端严格相等才处理。
// 2：Bind 携带连接的接受序号（ControlRequest.Admission）。
// 3：Bind 携带客户端的连接代号（ControlRequest.Generation）。
// 版本 3 内的单向下行（ControlRequest/ControlResponse.PublishOutbound）是 Bind 协商的可选字段，不升版本；
// 任一端不认识它时该绑定保持逐包准入回执。
const InternalVersion uint16 = 3

type ProcessIdentity struct {
	ServerID    int32
	Incarnation string
}

func (identity ProcessIdentity) Validate() error {
	if identity.ServerID <= 0 || len(identity.Incarnation) < 16 || len(identity.Incarnation) > 128 || !subjectToken(identity.Incarnation) {
		return fmt.Errorf("%w: process identity", ErrInvalidRequest)
	}
	return nil
}

// Binding 是连接的完整代次。SID 相同不等于同一进程，SessionID 相同不等于同一连接。
// Close、Unbind、发送失败和 Match Detach 都必须匹配整份身份。
type Binding struct {
	PlayerID        int64
	SessionID       string
	Gate            ProcessIdentity
	ConnectionNonce string
	Game            ProcessIdentity
	BindID          string
}

func (binding Binding) Validate() error {
	if len(binding.BindID) != 32 || !subjectToken(binding.BindID) {
		return fmt.Errorf("%w: bind id", ErrInvalidRequest)
	}
	return binding.validateConnection()
}

func (binding Binding) validateConnection() error {
	if binding.PlayerID == 0 || binding.SessionID == "" || len(binding.SessionID) > 128 || len(binding.ConnectionNonce) != 32 {
		return fmt.Errorf("%w: binding", ErrInvalidRequest)
	}
	if !subjectToken(binding.ConnectionNonce) {
		return ErrInvalidRequest
	}
	return errors.Join(binding.Gate.Validate(), binding.Game.Validate())
}

func newBindingToken() string {
	var bytes [16]byte
	_, _ = rand.Read(bytes[:]) // 当前 Go 的 crypto/rand.Read 失败会终止进程，不返回弱随机令牌。
	return hex.EncodeToString(bytes[:])
}

// Budget 在 Gate 准入时建立；出队或跨 NATS 不重新获得完整超时。
// Receiver 立即把跨机墙钟期限与剩余预算取保守最小值，之后只依赖本地 context。
type Budget struct {
	DeadlineUnixNano int64
	RemainingNanos   int64
}

func BudgetFromContext(ctx context.Context) (Budget, error) {
	if ctx == nil {
		return Budget{}, ErrInvalidRequest
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return Budget{}, fmt.Errorf("%w: deadline required", ErrInvalidRequest)
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return Budget{}, context.DeadlineExceeded
	}
	return Budget{DeadlineUnixNano: deadline.UnixNano(), RemainingNanos: int64(remaining)}, nil
}

func (budget Budget) Context(parent context.Context, maxWait, clockSkew time.Duration) (context.Context, context.CancelFunc, error) {
	if parent == nil || maxWait <= 0 || clockSkew < 0 || clockSkew > time.Second || budget.RemainingNanos <= 0 || budget.DeadlineUnixNano <= 0 {
		return nil, nil, ErrInvalidRequest
	}
	remaining := min(time.Duration(budget.RemainingNanos), maxWait, time.Until(time.Unix(0, budget.DeadlineUnixNano))-clockSkew)
	if remaining <= 0 {
		return nil, nil, context.DeadlineExceeded
	}
	ctx, cancel := context.WithTimeout(parent, remaining)
	return ctx, cancel, nil
}

type Outcome uint8

const (
	NotAdmitted Outcome = iota + 1
	Completed
	Unknown
)

// ExecutionResult 只描述服务内部执行/准入结果；不是客户端收到或 Mongo 已投影的回执。
type ExecutionResult struct {
	Version uint16
	Outcome Outcome
	Reason  string
	// OutSeq 是 Completed 时已进入 Game 出站队列的水位，不代表客户端收到。
	OutSeq uint64
}

type CloseRequest struct {
	Version uint16
	Binding Binding
	Budget  Budget
	Reason  string
}

type ControlOperation uint8

const (
	Bind ControlOperation = iota + 1
	Activate
	Renew
	Unbind
)

type ControlRequest struct {
	Version   uint16
	Operation ControlOperation
	Binding   Binding
	Budget    Budget
	// Ticket 只用于 Bind 的双端鉴权，不进入后续 Forward、日志和指标。
	Ticket string
	// Admission 只用于 Bind：Gate 给这条连接的接受序号（ConnectionSession.Admission，Gate 进程内递增、非 0）。
	// Game 的绑定表对同一 Gate 实例（Binding.Gate 含进程代际）的同一 SessionID 据此判新旧；不同 Gate 实例的序号不比较。
	Admission uint64
	// Generation 只用于 Bind：客户端在认证帧里带来的连接代号（ConnectionSession.Generation，wire.EncodeAuth），0 表示
	// 没带。Game 只在同一 SessionID 的已有绑定来自另一个 Gate 实例时用它判新旧，见 bindingTable.finish。
	Generation uint64
	// PublishOutbound：Bind 提议单向下行，Activate 确认协商结果。v3 旧端忽略未知字段；
	// 缺字段即逐包 ACK，不通过收到的第一帧来猜模式。
	PublishOutbound bool `msgpack:",omitempty"`
}

type ControlResponse struct {
	ExecutionResult
	Binding            Binding
	LeaseUntilUnixNano int64
	PublishOutbound    bool `msgpack:",omitempty"`
	// 仅单向下行的 Renew 报告：此绑定在 Game 本地 PublishOnce 成功的连续水位。
	// 与 Forward 完成时的入队水位 OutSeq 不同；两者都不是 socket 写入回执。
	PublishedOutSeq uint64 `msgpack:",omitempty"`
}

type ForwardRequest struct {
	Version   uint16
	Binding   Binding
	RequestID string
	Budget    Budget
	MessageID uint32
	Sequence  uint32
	Kind      wire.PayloadKind
	Payload   []byte
}

type OutboundPacket struct {
	Version   uint16
	Binding   Binding
	OutSeq    uint64
	Budget    Budget
	MessageID uint32
	Sequence  uint32
	Kind      wire.PayloadKind
	Push      bool
	Payload   []byte
}

type AudienceKind uint8

const (
	AllOnline AudienceKind = iota + 1
	GameOnline
	Players
)

type Audience struct {
	Kind      AudienceKind
	GameID    int32
	PlayerIDs []int64
}

type BroadcastRequest struct {
	Version     uint16
	Source      ProcessIdentity
	Target      ProcessIdentity
	BroadcastID string
	Budget      Budget
	Audience    Audience
	MessageID   uint32
	Payload     []byte
}

type BroadcastResponse struct {
	ExecutionResult
	Matched  int
	Accepted int
	Refused  int
	Stale    int
}

type BroadcastGateResult struct {
	Gate      ProcessIdentity
	Outcome   Outcome
	Admission BroadcastResponse
}

// BroadcastResult 只汇总有回信的 Gate；Unknown 可能已经投递，不能计作零或自动重发。
type BroadcastResult struct{ Gates []BroadcastGateResult }

func (request ControlRequest) Validate() error {
	if request.Version != InternalVersion || request.Operation < Bind || request.Operation > Unbind {
		return ErrInvalidRequest
	}
	binding := request.Binding
	if request.Operation == Bind {
		if request.Ticket == "" || len(request.Ticket) > 8192 || binding.BindID != "" || request.Admission == 0 {
			return ErrInvalidRequest
		}
		return binding.validateConnection()
	} else if request.Ticket != "" || request.Admission != 0 || request.Generation != 0 || (request.PublishOutbound && request.Operation != Activate) {
		return ErrInvalidRequest
	}
	return binding.Validate()
}

func (request ForwardRequest) Validate(maxPayload int) error {
	if request.Version != InternalVersion || request.MessageID == 0 || request.Sequence == 0 || len(request.RequestID) != 32 || !subjectToken(request.RequestID) || maxPayload <= 0 || len(request.Payload) > maxPayload || (request.Kind != wire.PayloadProtobuf && request.Kind != wire.PayloadLockstep) {
		return ErrInvalidRequest
	}
	return request.Binding.Validate()
}

func (packet OutboundPacket) Validate(maxPayload int) error {
	if err := packet.validateBody(maxPayload); err != nil {
		return err
	}
	return packet.Binding.Validate()
}

func (packet OutboundPacket) validateBody(maxPayload int) error {
	if packet.Version != InternalVersion || packet.OutSeq == 0 || packet.MessageID == 0 || maxPayload <= 0 || len(packet.Payload) > maxPayload || packet.Kind > wire.PayloadLockstep {
		return ErrInvalidRequest
	}
	if !packet.Push && (packet.Kind != wire.PayloadProtobuf || packet.Sequence == 0) {
		return ErrInvalidRequest
	}
	if packet.Push && packet.Sequence != 0 {
		return ErrInvalidRequest
	}
	return nil
}

func (audience Audience) Validate(maxPlayers int) error {
	switch audience.Kind {
	case AllOnline:
		if audience.GameID != 0 || len(audience.PlayerIDs) != 0 {
			return ErrInvalidRequest
		}
	case GameOnline:
		if audience.GameID <= 0 || len(audience.PlayerIDs) != 0 {
			return ErrInvalidRequest
		}
	case Players:
		if audience.GameID != 0 || len(audience.PlayerIDs) == 0 || maxPlayers <= 0 || len(audience.PlayerIDs) > maxPlayers {
			return ErrInvalidRequest
		}
		for _, id := range audience.PlayerIDs {
			if id == 0 {
				return ErrInvalidRequest
			}
		}
	default:
		return ErrInvalidRequest
	}
	return nil
}

func subjectToken(token string) bool {
	if token == "" {
		return false
	}
	for _, c := range token {
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func ValidateNamespace(namespace string) error {
	if len(namespace) == 0 || len(namespace) > 128 {
		return ErrInvalidRequest
	}
	for _, part := range strings.Split(namespace, ".") {
		if !subjectToken(part) {
			return ErrInvalidRequest
		}
	}
	return nil
}

// ChannelSubject 把发布来源固定进主题，供 NATS ACL 约束。payload 身份只能校验一致性，
// 不能代替服务账号和 publish 权限。目标具名且不使用 queue group。
func ChannelSubject(namespace, targetRole string, target ProcessIdentity, sourceRole string, source ProcessIdentity, channel string) (string, error) {
	if err := errors.Join(ValidateNamespace(namespace), target.Validate(), source.Validate()); err != nil {
		return "", err
	}
	if (targetRole != "game" && targetRole != "gate") || (sourceRole != "game" && sourceRole != "gate" && sourceRole != "system") || !subjectToken(channel) {
		return "", ErrInvalidRequest
	}
	return strings.Join([]string{namespace, targetRole, strconv.Itoa(int(target.ServerID)), target.Incarnation, "from", sourceRole, strconv.Itoa(int(source.ServerID)), source.Incarnation, channel}, "."), nil
}
