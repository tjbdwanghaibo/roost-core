package lobby

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// ManagedSpec 只能来自可信 Game 持久化的开局计划。Accounts 是含初始 Host 的账号集合；
// ID 在目录内标识一局，重试必须沿用原计划。此接口不是玩家 HTTP / RPC 入参。
type ManagedSpec struct {
	ID, Game, Mode, Host string
	Accounts             []string
	UntilUnix            int64
	Transport            Transport
}

// ErrManagedConflict 表示同一个计划 ID 已被另一份固定规格占用，不应以新规格重试。
var ErrManagedConflict = errors.New("lobby: plan ID already belongs to a different managed specification")

// 需要同一 Relay 进程在已封住入席、停止转发后回复；Publish 成功不等于房间已结束。
type managedRequester interface {
	RequestContext(context.Context, string, []byte) ([]byte, error)
}

func managedRecord(spec ManagedSpec) (Room, Transport, error) {
	transport, err := checkTransport(spec.Transport)
	if err != nil {
		return Room{}, "", err
	}
	if strings.TrimSpace(spec.ID) == "" || !utf8.ValidString(spec.ID) || !labelPattern.MatchString(spec.Game) || !labelPattern.MatchString(spec.Mode) ||
		spec.UntilUnix <= 0 || spec.UntilUnix >= time.Unix(0, 1<<63-1).Unix() || len(spec.Accounts) < 1 || len(spec.Accounts) > token.MaxMembersLimit {
		return Room{}, "", fmt.Errorf("%w: invalid managed room plan", ErrBadRequest)
	}
	spec.Transport = transport
	spec.Accounts = slices.Clone(spec.Accounts)
	slices.Sort(spec.Accounts)
	members := make([]Member, len(spec.Accounts))
	for i, a := range spec.Accounts {
		if strings.TrimSpace(a) == "" || !utf8.ValidString(a) || i > 0 && a == spec.Accounts[i-1] {
			return Room{}, "", fmt.Errorf("%w: invalid or duplicate managed account", ErrBadRequest)
		}
		members[i].Account = a
	}
	if !slices.Contains(spec.Accounts, spec.Host) {
		return Room{}, "", fmt.Errorf("%w: host is not on the roster", ErrBadRequest)
	}
	id := sha256.Sum256([]byte(spec.ID))
	data, err := json.Marshal(spec)
	if err != nil {
		return Room{}, "", err
	}
	digest := sha256.Sum256(data)
	return Room{ID: token.ManagedPrefix + hex.EncodeToString(id[:]), ManagedDigest: hex.EncodeToString(digest[:]), ManagedUntilUnix: spec.UntilUnix,
		Game: spec.Game, Mode: spec.Mode, Host: spec.Host, Members: members, MaxMembers: len(members), State: StateStarted}, transport, nil
}

func (r Room) managedWireID() string { return r.ID + "-" + strconv.FormatInt(r.ManagedUntilUnix, 10) }

func (s *Service) managedActive(r, plan Room) error {
	if r.ManagedDigest != plan.ManagedDigest {
		return ErrManagedConflict
	}
	if r.Closed || s.cfg.Now().Unix() >= r.ManagedUntilUnix {
		return ErrRoomMissing
	}
	return nil
}

// OpenManaged 只占目录，不冒充 Host 登录。第一个真实的 Host socket 才创建 Relay 房间。
func (s *Service) OpenManaged(ctx context.Context, spec ManagedSpec) error {
	plan, transport, err := managedRecord(spec)
	if err != nil {
		return err
	}
	if s.cfg.Now().Unix() >= plan.ManagedUntilUnix {
		return ErrRoomMissing
	}
	if old, found, err := s.cfg.Rooms.Get(ctx, plan.ID); err != nil {
		return err
	} else if found {
		return s.managedActive(old, plan)
	}
	rule, ok := s.cfg.Games[spec.Game]
	if !ok {
		return ErrGameNotServed
	}
	if rule.framePolicy(spec.Mode) != "" {
		return fmt.Errorf("%w: managed rooms do not support frame policies", ErrFrameMismatch)
	}
	if profile := rule.modeRule(spec.Mode).Delivery; profile != "" {
		return fmt.Errorf("%w: managed rooms do not support %s", ErrDeliveryMismatch, profile)
	}
	if plan.MaxMembers > rule.MaxMembers {
		return fmt.Errorf("%w: managed roster exceeds max_members", ErrBadRequest)
	}
	if _, ok := s.cfg.Commands.(managedRequester); !ok {
		return errors.New("lobby: managed rooms require acknowledged relay commands")
	}
	snap, err := s.relaySnapshot(ctx)
	if err != nil {
		return err
	}
	// 旧进程不懂绝对停服期限与关房回执，不把它当候选，即使它支持普通 rt1。
	snap.ads = slices.DeleteFunc(slices.Clone(snap.ads), func(a Relay) bool { return a.ManagedBoot == "" })
	route, ok := snap.pick(ctx, transport, "", "", "", nil)
	if !ok {
		return fmt.Errorf("%w: no managed relay for %s", ErrNoRelay, transport)
	}
	plan.Relay, plan.CreatedAtUnix = route.roomRoute(), s.cfg.Now().Unix()
	if plan.CreatedAtUnix >= plan.ManagedUntilUnix {
		return ErrRoomMissing
	}
	created, err := s.cfg.Rooms.Create(ctx, plan)
	if err != nil {
		return err
	}
	if created {
		return s.managedActive(plan, plan)
	}
	old, found, err := s.cfg.Rooms.Get(ctx, plan.ID)
	if err != nil {
		return err
	}
	if !found {
		return ErrRoomMissing
	}
	return s.managedActive(old, plan)
}

// ManagedTicket 的 account 必须由 Game 从认证会话取得；不要把客户端提交的 account 转传到这里。
func (s *Service) ManagedTicket(ctx context.Context, spec ManagedSpec, account string) (Ticket, error) {
	plan, transport, err := managedRecord(spec)
	if err != nil {
		return Ticket{}, err
	}
	r, found, err := s.cfg.Rooms.Get(ctx, plan.ID)
	if err != nil {
		return Ticket{}, err
	}
	if !found {
		return Ticket{}, ErrRoomMissing
	}
	if err := s.managedActive(r, plan); err != nil {
		return Ticket{}, err
	}
	if r.memberIndex(account) < 0 {
		return Ticket{}, ErrUnauthorized
	}
	if r.kicked(account) {
		return Ticket{}, ErrKicked
	}
	r.ID = r.managedWireID()
	short := s.liveShortHeader(ctx, r, transport)
	now := s.cfg.Now()
	if now.Unix() >= r.ManagedUntilUnix {
		return Ticket{}, ErrRoomMissing
	}
	return s.ticket(r, account, transport, now, short)
}

// EndManaged 先 CAS 写关闭标记，阻止新的签票及验权；收到原进程的停服回执才成功。
// 没有记录也要先占一个已结束记录，否则并发 Open 可在 End 之后落地。回信丢失可原样重试。
func (s *Service) EndManaged(ctx context.Context, spec ManagedSpec) error {
	plan, _, err := managedRecord(spec)
	if err != nil {
		return err
	}
	if s.cfg.Now().Unix() >= plan.ManagedUntilUnix {
		// Relay 独立执行同一绝对期限。但错误/过期的 spec 不能掩盖同 ID 活跃计划的冲突。
		r, found, err := s.cfg.Rooms.Get(ctx, plan.ID)
		if err == nil && found && r.ManagedDigest != plan.ManagedDigest {
			return ErrManagedConflict
		}
		return err
	}
	plan.Closed, plan.ManagedStopped = true, true
	created, err := s.cfg.Rooms.Create(ctx, plan)
	if err != nil || created {
		return err
	}
	r, err := s.cfg.Rooms.Update(ctx, plan.ID, func(r *Room) (bool, error) {
		if r.ManagedDigest != plan.ManagedDigest {
			return false, ErrManagedConflict
		}
		if r.Closed {
			return false, nil
		}
		r.Closed = true
		return true, nil
	})
	if err != nil || r.ManagedStopped {
		return err
	}
	requester, ok := s.cfg.Commands.(managedRequester)
	if !ok {
		return errors.New("lobby: managed end requires acknowledged relay commands")
	}
	cmd := RelayCommand{Type: CommandEndManaged, Room: r.managedWireID(), BootID: r.Relay.ManagedBoot}
	data, err := json.Marshal(cmd)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	reply, err := requester.RequestContext(ctx, RelayCommandSubject(s.cfg.Subject, r.Relay.Instance), data)
	if err != nil {
		return fmt.Errorf("lobby: managed end awaiting relay acknowledgement: %w", err)
	}
	// 回执原样带回操作标识；只认处理了本局、同一进程的答复。
	var ack RelayCommand
	if json.Unmarshal(reply, &ack) != nil || ack != cmd {
		return errors.New("lobby: managed end not acknowledged by the owning relay")
	}
	_, err = s.cfg.Rooms.Update(ctx, plan.ID, func(r *Room) (bool, error) {
		if r.ManagedDigest != plan.ManagedDigest {
			return false, ErrManagedConflict
		}
		if r.ManagedStopped {
			return false, nil
		}
		r.ManagedStopped = true
		return true, nil
	})
	return err
}

func (s *Service) verifyManaged(ctx context.Context, key string, until int64, req RelayVerifyRequest) RelayVerifyReply {
	r, found, err := s.cfg.Rooms.Get(ctx, key)
	switch {
	case err != nil:
		return RelayVerifyReply{Reason: VerifyUnavailable}
	case !found || r.ManagedUntilUnix != until || r.Closed || s.cfg.Now().Unix() >= until:
		return RelayVerifyReply{Reason: VerifyRoomNotFound}
	case req.BootID == "" || req.BootID != r.Relay.ManagedBoot || req.Relay != r.Relay.Instance || req.FramePolicy != "" || req.FrameDigest != "" || req.PolicyDigest != "" || req.Delivery != "" || req.Policy != "" || req.Generation != 0 || req.Incarnation != "":
		return RelayVerifyReply{Reason: VerifyWrongRelay}
	case r.memberIndex(req.Account) < 0:
		return RelayVerifyReply{Reason: VerifyNotMember}
	case r.kicked(req.Account):
		return RelayVerifyReply{Reason: VerifyKicked}
	case req.Create && req.Account != r.Host:
		return RelayVerifyReply{Reason: VerifyNotHost}
	case req.Create && r.RelaySeq != 0:
		return RelayVerifyReply{Reason: VerifyRoomNotFound}
	}
	return RelayVerifyReply{OK: true}
}

// 报告只更新现任房主、被踢名单、关闭事实；不能扩展名单、延长租期或重新打开已结束记录。
func (s *Service) managedEvent(ctx context.Context, key string, until int64, e RoomEvent) error {
	_, err := s.cfg.Rooms.Update(ctx, key, func(r *Room) (bool, error) {
		if r.ManagedUntilUnix != until || r.Closed || s.cfg.Now().Unix() >= until || r.Relay.Instance != e.Relay || e.BootID == "" || r.Relay.ManagedBoot != e.BootID {
			return false, nil
		}
		if e.Type == EventClosed {
			r.Closed = true
			return true, nil
		}
		changed := false
		if e.Type == EventMemberLeft && e.Reason == ReasonKicked && r.memberIndex(e.Account) >= 0 && !r.kicked(e.Account) {
			r.Kicked = append(r.Kicked, e.Account)
			changed = true
		}
		if e.Epoch > r.HostEpoch && r.memberIndex(e.Host) >= 0 {
			r.Host, r.HostEpoch = e.Host, e.Epoch
			changed = true
		}
		// 只需记录 Relay 已经建过房，不必为每条心跳写回不可变席位。
		if r.RelaySeq == 0 && e.Seq != 0 {
			r.RelaySeq = e.Seq
			changed = true
		}
		return changed, nil
	})
	if errors.Is(err, ErrRoomMissing) {
		return nil
	}
	return err
}
