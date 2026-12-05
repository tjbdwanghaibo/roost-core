package lobby

import (
	"context"
	"errors"
	"fmt"
	"math"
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

// ValidateDelivery 也供 wiring 的配置检查使用。旧房不隐式注册规则；新房不得从 mode、attrs 或 HTTP 请求推断权限。
func (r GameRule) ValidateDelivery() error {
	for mode, override := range r.Modes {
		if !labelPattern.MatchString(mode) {
			return fmt.Errorf("invalid mode name %q", mode)
		}
		if err := override.validate(); err != nil {
			return fmt.Errorf("mode %s: %w", mode, err)
		}
	}
	return (ModeRule{r.Delivery, r.Policy, r.RecoveryWindow}).validate()
}

func (r GameRule) modeRule(mode string) ModeRule {
	if v, ok := r.Modes[mode]; ok {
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
		if !labelPattern.MatchString(r.Policy) {
			return fmt.Errorf("delivery requires a policy name matching %s", labelPattern)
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
	for _, ad := range relays {
		if !r.RouteLost && ad.Instance == r.Relay.Instance && ad.BootID == r.Relay.BootID && ad.supports(r.Delivery, r.Policy, r.PolicyDigest) {
			return ad, true
		}
	}
	return Relay{}, false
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
		if req.Delivery != base.Delivery {
			return Ticket{}, ErrDeliveryMismatch
		}
		ads, err := s.cfg.Relays.Relays(ctx)
		if err != nil {
			return Ticket{}, err
		}
		now := s.cfg.Now()
		room, err := s.cfg.Rooms.Update(ctx, id, func(r *Room) (bool, error) {
			if r.Game != req.Game || r.gone(now) || r.Incarnation != base.Incarnation {
				return false, ErrRoomMissing
			}
			if r.Generation != base.Generation {
				return false, errRouteChanged
			}
			if r.kicked(account) {
				return false, ErrKicked
			}
			ad, live := r.liveRoute(ads)
			if !live && r.Delivery == DeliverySession {
				r.Closed = true // 会话房已终止，即使同名 relay 稍后再出现也不复活。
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
				candidates := make([]Relay, 0, len(ads))
				for _, v := range ads {
					if v.Instance != r.Relay.Instance || v.BootID != r.Relay.BootID {
						candidates = append(candidates, v)
					}
				}
				var ok bool
				ad, ok = pickDeliveryRelay(candidates, transport, r.Delivery, r.Policy, r.PolicyDigest)
				if !ok {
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
			r.Relay = ad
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
		return s.ticket(room, account, transport, now)
	}
	return Ticket{}, errRouteChanged
}
