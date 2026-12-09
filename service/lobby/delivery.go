package lobby

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"
)

const (
	DeliverySession       = "session"
	DeliveryRecoverable   = "recoverable"
	DefaultRecoveryWindow = 5 * time.Minute
	MaxRecoveryWindow     = 24 * time.Hour
)

var (
	ErrDeliveryMismatch = errors.New("lobby: client and room delivery profiles do not match")
	ErrLeavePending     = errors.New("lobby: previous seat release is awaiting relay confirmation")
	ErrRecoveryOnly     = errors.New("lobby: only an existing authorized seat may resume this room")
	errRouteChanged     = errors.New("lobby: route changed during discovery")
)

// ruleNamePattern 是玩法规则表的键和策略名的写法，只收小写。配置文件的键加载后一律是小写，Relay 登记的策略名
// （relay.delivery_policies 的键）也只有小写；这里放过别的写法，装配不报错，运行期才表现成落回默认规则或 no_relay。
var ruleNamePattern = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)

// ValidateDelivery 也供 wiring 的配置检查使用。旧房不隐式注册规则；新房不得从 mode、attrs 或 HTTP 请求推断权限。
func (r GameRule) ValidateDelivery() error {
	if err := r.validateFrames(); err != nil {
		return err
	}
	for mode, override := range r.Modes {
		if !ruleNamePattern.MatchString(mode) {
			return fmt.Errorf("mode name %q must be 1..64 lowercase letters, digits, _ or - (mode rules match the requested mode ignoring case)", mode)
		}
		if err := override.validate(); err != nil {
			return fmt.Errorf("mode %s: %w", mode, err)
		}
	}
	return (ModeRule{r.Delivery, r.Policy, r.RecoveryWindow}).validate()
}

// modeRule 按玩法名的小写形式找规则：规则表的键只有小写，房间的 mode 标签仍保留客户端的写法。
func (r GameRule) modeRule(mode string) ModeRule {
	if v, ok := r.Modes[strings.ToLower(mode)]; ok {
		return v
	}
	return ModeRule{r.Delivery, r.Policy, r.RecoveryWindow}
}

func (r ModeRule) validate() error {
	switch r.Delivery {
	case "":
		if r.Policy != "" || r.RecoveryWindow != 0 {
			return errors.New("delivery is required with policy or recovery_window")
		}
		return nil
	case DeliverySession, DeliveryRecoverable:
		if !ruleNamePattern.MatchString(r.Policy) {
			return fmt.Errorf("delivery requires a policy of 1..64 lowercase letters, digits, _ or - (the name registered in relay.delivery_policies), got %q", r.Policy)
		}
	default:
		return fmt.Errorf("unknown delivery profile %q", r.Delivery)
	}
	if r.RecoveryWindow != 0 && (r.Delivery != DeliveryRecoverable || r.RecoveryWindow < time.Millisecond || r.RecoveryWindow > MaxRecoveryWindow) {
		return fmt.Errorf("recovery_window must be positive, at most %s, and only used with recoverable delivery", MaxRecoveryWindow)
	}
	return nil
}

// liveRoute 只认当前进程（实例名不够）。同进程地址变化不改变写者；一个客户端缺少某种 transport 也不能驱逐活跃写者。
func (r Room) liveRoute(relays []Relay) (Relay, bool) {
	if r.FramePolicy != "" && r.Delivery != "" && (r.PolicyDigest == "" || r.Generation != 1 || r.Incarnation == "" || !allowedFrameDelivery(r.FramePolicy, r.Delivery)) {
		return Relay{}, false // 缺失冻结摘要不是建房时的通配符；组合 session 不迁移。
	}
	for _, ad := range relays {
		if !r.RouteLost && ad.Instance == r.Relay.Instance && ad.BootID == r.Relay.BootID && ad.supports(r.Delivery, r.Policy, r.PolicyDigest) && ad.supportsFrame(r.FramePolicy, &FramePolicyAd{Hz: r.FrameHz, Digest: r.FrameDigest}, r.Delivery, r.Policy) {
			return ad, true
		}
	}
	return Relay{}, false
}

// relayRestarted 报告发现快照里是否有同名实例在用另一个启动身份广告。boot_id 每个进程固定、续租时不换，
// 所以这等于原进程已经退出；单纯读不到广告不算，租约抖动时进程和它上面的房间都还在。
func (r Room) relayRestarted(relays []Relay) bool {
	for _, ad := range relays {
		if ad.Instance == r.Relay.Instance && ad.BootID != r.Relay.BootID {
			return true
		}
	}
	return false
}

// joinDelivery 先取目录代次，再读发现快照。CAS 发现代次变了必须重新发现，绝不拿旧快照接管更新的所有者。
// 原子范围是房间目录、保留席位和票据参数；日志本身的加载、持久写 fence 和缺日志时拒绝恢复由 Relay 独立完成。
func (s *Service) joinDelivery(ctx context.Context, account, id string, req JoinRequest, transport Transport) (Ticket, error) {
	for attempt := 0; attempt < 4; attempt++ {
		base, found, err := s.cfg.Rooms.Get(ctx, id)
		if err != nil {
			return Ticket{}, err
		}
		if !found || base.Game != req.Game || base.gone(s.cfg.Now()) {
			return Ticket{}, ErrRoomMissing
		}
		if req.FramePolicy != base.FramePolicy || !allowedFrameDelivery(base.FramePolicy, base.Delivery) {
			return Ticket{}, ErrFrameMismatch
		}
		if req.Delivery != base.Delivery {
			return Ticket{}, ErrDeliveryMismatch
		}
		snapshot, err := s.relaySnapshot(ctx)
		if err != nil {
			return Ticket{}, err
		}
		ads := snapshot.ads
		_, baseLive := base.liveRoute(ads)
		var replacement Relay
		var hasReplacement bool
		if !baseLive && base.Delivery == DeliveryRecoverable {
			// 仅重选时读负载，不在可重试的房间 CAS 中做 Redis I/O。
			eligible := snapshot.withFrame(base.FramePolicy, &FramePolicyAd{Hz: base.FrameHz, Digest: base.FrameDigest}, base.Delivery, base.Policy)
			replacement, hasReplacement = eligible.pick(ctx, transport, base.Delivery, base.Policy, base.PolicyDigest, &base.Relay)
		}
		now := s.cfg.Now()
		room, err := s.cfg.Rooms.Update(ctx, id, func(r *Room) (bool, error) {
			if r.Game != req.Game || r.gone(now) || r.Incarnation != base.Incarnation {
				return false, ErrRoomMissing
			}
			if r.FramePolicy != base.FramePolicy || r.FrameDigest != base.FrameDigest || r.FrameHz != base.FrameHz || r.Delivery != base.Delivery || r.Policy != base.Policy || r.PolicyDigest != base.PolicyDigest || r.Relay.BootID != base.Relay.BootID {
				return false, errRouteChanged
			}
			if r.Generation != base.Generation {
				return false, errRouteChanged
			}
			if r.kicked(account) {
				return false, ErrKicked
			}
			ad, live := r.liveRoute(ads)
			if !live && r.Delivery != DeliveryRecoverable {
				// 会话房不换 relay。先按进房规则核对调用者：没资格的请求照常被拒，不能借“查不到 relay”改动房间。
				if _, err := s.reserve(r, account, req.Password, now); err != nil {
					return false, err
				}
				if !r.relayRestarted(ads) {
					// 只是这一次没读到广告（租约抖动、发现延迟），对局可能还在原进程上：让调用方重试，什么都不提交。
					// 原进程真的没了时，它的心跳不再续命，房间过了 room TTL 按不存在处理。
					return false, ErrNoRelay
				}
				r.Closed = true // 原进程已退出，房间随它结束；同名 relay 之后怎样广告都不复活。
				return true, nil
			}
			r.pruneReservations(now)
			i := r.memberIndex(account)
			if !live || (r.Generation > 1 && r.RelaySeq == 0) || now.UnixMilli() >= r.AliveUntilUnixMilli {
				// 不能让一个新人的 join / 未消费的成员票据创造原房的恢复权限。
				if i < 0 || r.leaving(account) || (!r.Members[i].Connected && account != r.Host) {
					return false, ErrRecoveryOnly
				}
			}
			if !live {
				if baseLive { // 发现期间同一代次刚报告 RouteLost；重新读取快照再选址。
					return false, errRouteChanged
				}
				ad = replacement
				if !hasReplacement {
					return false, ErrNoRelay
				}
				if r.Generation == math.MaxUint64 {
					return false, errors.New("lobby: takeover generation exhausted")
				}
				r.Generation++
				r.RouteLost, r.RelaySeq = false, 0
				for j := range r.Members {
					r.Members[j].Online, r.Members[j].PresenceSeq = false, 0
				}
			}
			if ad.Addr(transport) == "" {
				return false, ErrTransportUnavailable
			}
			r.Relay = ad.roomRoute()
			return s.reserve(r, account, req.Password, now)
		})
		if errors.Is(err, errRouteChanged) {
			continue
		}
		if err != nil {
			return Ticket{}, err
		}
		if room.Closed {
			return Ticket{}, ErrRoomMissing
		}
		return s.ticket(room, account, transport, now, false)
	}
	return Ticket{}, errRouteChanged
}
