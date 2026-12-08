package account

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	domain "github.com/tjbdwanghaibo/roost-core/service/account"
)

// 仅限可信内网。account 从权威登记取 sid/owner，绝不接受客户端给的 subject。
// ACL（下列 subject 均以 roost.internal.online.v1. 开头）：account 角色可发布 query.*.*、
// 订阅 reply.*.*（每个副本实际只订阅 reply.<本副本随机标记>.*）；Game 凭据只订阅
// query.<本 sid>.*，用 allow_responses {max:1, expires:1s} 回请求，不授予普通 inbox 发布权。
// 客户端、其他角色均不得读写这两个命名空间。owner 是代际隔离标记，不是鉴权凭证。
const (
	liveQueryPrefix = "roost.internal.online.v1.query."
	liveReplyPrefix = "roost.internal.online.v1.reply."
	liveReadLimit   = time.Second
	ownerWidth      = 32
	// 大端定长 v1：回显请求的 8 字节剩余预算（纳秒）、4 字节 sid、32 字节小写 hex owner、
	// 1 字节 known (0/1)、8 字节人数（须能表示为非负 int；unknown 时只能是 0）。
	flagOffset = 8 + 4 + ownerWidth
	replySize  = flagOffset + 1 + 8
)

// NewPresenceOwner 每个开启上报的 Game 实例只生成一次；不可复用配置里的 sid 或地址。
func NewPresenceOwner() string {
	var token [16]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

func liveSubject(sid int32, owner string) (string, error) {
	if sid <= 0 || len(owner) != ownerWidth || strings.Trim(owner, "0123456789abcdef") != "" {
		return "", errors.New("live online: invalid sid or owner")
	}
	return liveQueryPrefix + strconv.FormatInt(int64(sid), 10) + "." + owner, nil
}

type liveOnlineReader struct {
	raw         fnats.RawClient
	inboxPrefix string
}

// NewLiveOnlineReader 复用进程的 raw 连接。驱动提供 ForInbox 时使用本副本专属的回信前缀，
// 不受普通 RPC 的自定义 inbox_prefix 影响；只有 RawClient 的适配器使用标准 _INBOX。
// 订阅由共享驱动随连接释放，查询方不创建后台轮询、也不保存任何在线样本。
func NewLiveOnlineReader(raw fnats.RawClient) domain.LiveOnlineReader {
	return &liveOnlineReader{raw: raw, inboxPrefix: liveReplyPrefix + NewPresenceOwner()}
}

func (r *liveOnlineReader) ReadOnline(ctx context.Context, sid int32, owner string) (int, bool, error) {
	subject, err := liveSubject(sid, owner)
	if err != nil {
		return 0, false, err
	}
	if r.raw == nil {
		return 0, false, errors.New("live online: no NATS requester")
	}
	ctx, cancel := context.WithTimeout(ctx, liveReadLimit)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	deadline, _ := ctx.Deadline()
	raw := r.raw
	if scoped, ok := raw.(fnats.InboxClientFactory); ok {
		// 连接复用同一 prefix 的有界 waiter；暂时无法建订阅只影响本次查询。
		raw, err = scoped.ForInbox(r.inboxPrefix)
		if err != nil {
			return 0, false, err
		}
	}
	budget := time.Until(deadline)
	if budget <= 0 {
		return 0, false, context.DeadlineExceeded
	}
	request := binary.BigEndian.AppendUint64(nil, uint64(budget))
	data, err := raw.RequestContext(ctx, subject, request)
	if err != nil {
		return 0, false, err
	}
	// 回信和取消可能同时 ready；即便 RawClient 返回了 data，迟到也不能算成功。
	if err := ctx.Err(); err != nil {
		return 0, false, err
	}
	if !time.Now().Before(deadline) {
		return 0, false, context.DeadlineExceeded
	}
	if len(data) != replySize || binary.BigEndian.Uint64(data[:8]) != uint64(budget) ||
		binary.BigEndian.Uint32(data[8:12]) != uint32(sid) || string(data[12:flagOffset]) != owner {
		return 0, false, errors.New("live online: reply does not match the request")
	}
	n := binary.BigEndian.Uint64(data[flagOffset+1:])
	if data[flagOffset] == 0 && n == 0 {
		return 0, false, nil
	}
	if data[flagOffset] != 1 || n > math.MaxInt {
		return 0, false, errors.New("live online: invalid known flag or count")
	}
	return int(n), true, nil
}

// StartLiveOnlineResponder 只拥有本次订阅，成功时由调用者 DrainContext。count 在收到请求
// 后同步读本机 runtime；ctx 取消后不再开始新采样、不再回包。绝不读取心跳/Redis。
func StartLiveOnlineResponder(ctx context.Context, raw fnats.RawClient, sid int32, owner string, count func(int32) (int, bool)) (fnats.DrainSubscription, error) {
	subject, err := liveSubject(sid, owner)
	if err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, errors.New("live online: no NATS responder")
	}
	sub, err := raw.SubscribeBounded(subject, fnats.PendingLimits{Messages: 64, Bytes: 32 << 10}, func(msg *fnats.Msg) {
		if ctx.Err() != nil || msg == nil || msg.Subject != subject || len(msg.Data) != 8 || !liveReplyInbox(msg.Reply) {
			return
		}
		// Game 以本地单调时钟限定采样耗时；网络往返的最终期限在 account 本机判定，
		// 不比较两台机器的墙钟，也不会因传输迟延而放宽 account 的期限。
		budget := binary.BigEndian.Uint64(msg.Data)
		if budget == 0 || budget > uint64(liveReadLimit) {
			return
		}
		deadline := time.Now().Add(time.Duration(budget))
		var reply [replySize]byte
		copy(reply[:8], msg.Data)
		binary.BigEndian.PutUint32(reply[8:12], uint32(sid))
		copy(reply[12:flagOffset], owner)
		if count != nil {
			if n, known := count(sid); known && n >= 0 {
				reply[flagOffset] = 1
				binary.BigEndian.PutUint64(reply[flagOffset+1:], uint64(n))
			}
		}
		if ctx.Err() == nil && time.Now().Before(deadline) {
			_ = raw.PublishOnce(msg.Reply, reply[:]) // 不重试；丢包就是本次未知。
		}
	})
	if err != nil {
		return nil, err
	}
	// 首次发布地址前把 SUB 送到 broker；失败则本轮启动不留下订阅。
	ready, cancel := context.WithTimeout(ctx, liveReadLimit)
	defer cancel()
	if err := raw.FlushContext(ready); err != nil {
		_ = sub.Unsubscribe()
		return nil, fmt.Errorf("live online: flush subscription: %w", err)
	}
	return sub, nil
}

// 仅承认 NATS 回信命名空间下的两个不含分隔符的安全 token；不把请求正文中的任何
// 字符串当目的地，非 inbox（包括另一个查询 subject）不能借 responder 转发。
func liveReplyInbox(reply string) bool {
	var tokens string
	switch {
	case strings.HasPrefix(reply, liveReplyPrefix):
		tokens = reply[len(liveReplyPrefix):]
	case strings.HasPrefix(reply, "_INBOX."):
		tokens = reply[len("_INBOX."):]
	default:
		return false
	}
	if len(tokens) > 128 {
		return false
	}
	a, b, ok := strings.Cut(tokens, ".")
	const alnum = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	return ok && a != "" && b != "" && strings.Trim(a, alnum) == "" && strings.Trim(b, alnum) == ""
}
