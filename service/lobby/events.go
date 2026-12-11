package lobby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// relay ↔ lobby 的 NATS 契约。<subject> 是 lobby.subject（relay 侧配置同一个值）。
//
//	relay → lobby   <subject>.events            RoomEvent（JSON），lobby 用队列组 EventQueue 订阅，多个 lobby 实例只有一个处理
//	lobby → relay   <subject>.relay.<instance>  RelayCommand（JSON），relay 实例订阅自己名字的主题
//
// 一个 subject 对应一份房间目录（一个 lobby.key_prefix）：两个 lobby 服务共用 relay 时，它们必须共用 key_prefix 与
// subject（各自只服务自己的游戏，房间按 game 隔开）；subject 相同而 key_prefix 不同时，事件会被另一个目录的实例
// 收走、找不到房间而丢弃。
const (
	EventQueue = "lobby"

	// EventHeartbeat 每个房间定时发一次（间隔要明显短于 lobby.room_ttl，推荐 room_ttl/3）：给房间续命（再活一个 room TTL），带全量快照。
	EventHeartbeat = "room.heartbeat"
	// EventMemberJoined / EventMemberLeft 在成员进出时立即发（Account 是进出的人），同样带全量快照。
	EventMemberJoined = "room.member_joined"
	EventMemberLeft   = "room.member_left"
	// EventHostChanged 在换 host 完成（新房主回了 host_ready）时立即发。
	EventHostChanged = "room.host_changed"
	// EventClosed 在房间关闭时发；lobby 把记录标成已关闭，记录随 TTL 消失。
	EventClosed = "room.closed"

	// CommandLeave 让 relay 把 Account 从 Room 里移出（等同于他自己发 leave / 断开）；是房主时 relay 走换 host。
	CommandLeave = "leave"
	// CommandEndManaged 必须经 request/reply 送达原进程；回执原样返回已执行的命令。
	CommandEndManaged = "end_managed"

	// ReasonKicked 是 member_left 报告里“被房主踢出”的原因（relay 的 wire.RelayReasonKicked 的名字）。
	ReasonKicked = "kicked"
	// ReasonLeft 是 member_left 报告里“主动离开”的原因（wire.RelayReasonLeft：lobby 的 leave 或 RelayOpLeave）。
	// 其余原因（disconnected、idle_timeout 等）都是掉线：已开始的房间里掉线的人席位留着。
	ReasonLeft = "left"
	// ReasonRouteLost：本 Relay 已丧失该房写权，可能仍在服务其他房间；与 shutdown 一样只撤路由，不结束可接管的游戏。
	ReasonRouteLost = "route_lost"

	// VerifyQueue 是验权请求的队列组：多个 lobby 实例只有一个答复。
	VerifyQueue = "lobby"
)

// RoomEvent 是 relay 发给 lobby 的房间报告。除 closed 以外，每一条都带房间的全量快照（Online、Host、Epoch），
// lobby 不依赖消息不丢、不乱序：
//   - Seq：同一房间内由 relay 严格递增，从 1 开始。lobby 只用序号更大的报告改写在线名单，迟到的旧报告不改名单，
//     只续 TTL、并记下其中比各成员已知事实更新的“连上过 / 主动离开”（Room.notePresence）；
//   - Host / Epoch：relay 的当前房主与 host_epoch（建房时的房主是 epoch 0，每次换 host 加 1）。lobby 按 epoch 做 CAS，
//     只接受更大的 epoch，与消息类型无关——心跳也带着，丢了一条 host_changed 下一次心跳补上；
//   - Online：此刻连在 relay 上的账号（含房主）。
//
// Relay 必须等于房间记录里的 relay 实例，不等就整条忽略（不是这个房间的 relay 发的）。
type RoomEvent struct {
	Type        string   `json:"type"`
	Room        string   `json:"room"`
	Relay       string   `json:"relay"`
	Seq         uint64   `json:"seq"`
	Incarnation string   `json:"incarnation,omitempty"`
	Generation  uint64   `json:"generation,string,omitempty"`
	BootID      string   `json:"boot_id,omitempty"`
	LeaveSeq    uint64   `json:"leave_seq,string,omitempty"` // DL1 当前写者已提交的连续离席水位（包括心跳）
	Online      []string `json:"online,omitempty"`
	Host        string   `json:"host,omitempty"`
	Epoch       uint64   `json:"epoch"`
	Account     string   `json:"account,omitempty"`
	// Reason 只在 member_left / closed 上有；lobby 只认 member_left 的两种：ReasonKicked 把 Account 记进被踢名单，
	// ReasonLeft 清掉他的 Connected（主动离开，已开始的房间也不再给他留席位；按成员自己的序号收敛，见 Member.PresenceSeq）。
	Reason string `json:"reason,omitempty"`
}

// RelayCommand 是 lobby 发给 relay 的命令。
type RelayCommand struct {
	Type        string `json:"type"`
	Room        string `json:"room"`
	Account     string `json:"account"`
	Incarnation string `json:"incarnation,omitempty"`
	Generation  uint64 `json:"generation,string,omitempty"`
	BootID      string `json:"boot_id,omitempty"`
	LeaveSeq    uint64 `json:"leave_seq,string,omitempty"` // 只用于 DL1，与账号、实例绑定的一笔撤权
}

func (r Room) leaveCommand(account string) RelayCommand {
	cmd := RelayCommand{Type: CommandLeave, Room: r.ID, Account: account}
	if r.FramePolicy != "" {
		cmd.BootID = r.Relay.BootID
	}
	if r.Delivery != "" {
		// 每次只投递队首，后一笔不会因前一条消息丢失而跳号。持久化先于投递。
		if len(r.Leaving) != 0 {
			cmd.Account, cmd.LeaveSeq = r.Leaving[0], r.LeaveSeq-uint64(len(r.Leaving))+1
		}
		cmd.Incarnation, cmd.Generation, cmd.BootID = r.Incarnation, r.Generation, r.Relay.BootID
	}
	return cmd
}

// ackLeaves 只认当前写者的已提交前缀，不把 disconnected、收不到在线名单或没有编号的 left 当作 ACL 已撤。
// 离席报告可能丢失；后来的心跳或接管后由同一份持久日志恢复的水位，是同样的提交证明。
func (r *Room) ackLeaves(watermark, reportSeq uint64) {
	r.numberLeaves()
	base := r.LeaveSeq - uint64(len(r.Leaving))
	if watermark <= base || watermark > r.LeaveSeq {
		return
	}
	n := int(watermark - base)
	for _, account := range r.Leaving[:n] {
		i := r.memberIndex(account)
		if account == r.Host {
			r.HostReleased = true
			if i >= 0 {
				m := &r.Members[i]
				m.Online, m.Connected, m.ReservedUntilUnix = false, false, 0
				m.PresenceSeq = max(m.PresenceSeq, reportSeq)
			}
		} else if i >= 0 {
			r.Members = slices.Delete(r.Members, i, i+1)
		}
	}
	r.Leaving = slices.Delete(r.Leaving, 0, n)
}

// 新旧协议不能互认。扩展房只接受冻结的房间实例、代次、启动身份全部相符的消息。
func (r Room) matchesWriter(incarnation string, generation uint64, bootID string) bool {
	if r.Delivery == "" {
		if r.FramePolicy != "" {
			return !r.RouteLost && incarnation == "" && generation == 0 && bootID != "" && bootID == r.Relay.BootID
		}
		return incarnation == "" && generation == 0 && bootID == ""
	}
	return !r.RouteLost && incarnation != "" && generation != 0 && bootID != "" && r.Incarnation == incarnation && r.Generation == generation && r.Relay.BootID == bootID
}

// EventSubject 是 relay 报告房间事件的主题。
func EventSubject(subject string) string { return subject + ".events" }

// RelayCommandSubject 是发给某个 relay 实例的命令主题。
func RelayCommandSubject(subject, instance string) string { return subject + ".relay." + instance }

// HandleRelayEventData 解码并处理一条 relay 报告（NATS 回调直接调它）。
func (s *Service) HandleRelayEventData(ctx context.Context, data []byte) error {
	var event RoomEvent
	if err := json.Unmarshal(data, &event); err != nil {
		return fmt.Errorf("%w: relay event is not JSON: %v", ErrBadRequest, err)
	}
	return s.HandleRelayEvent(ctx, event)
}

// HandleRelayEvent 把一条 relay 报告写进房间目录（见 RoomEvent 的规则）。房间已经不在、已关闭、或不是这个 relay
// 的报告时返回 nil：这些都是正常的迟到消息。
func (s *Service) HandleRelayEvent(ctx context.Context, event RoomEvent) error {
	switch event.Type {
	case EventHeartbeat, EventMemberJoined, EventMemberLeft, EventHostChanged, EventClosed:
	default:
		return fmt.Errorf("%w: unknown relay event type %q", ErrBadRequest, event.Type)
	}
	if event.Room == "" || event.Relay == "" {
		return fmt.Errorf("%w: relay event without room or relay", ErrBadRequest)
	}
	if key, until, ok := token.ManagedRoom(event.Room); ok {
		return s.managedEvent(ctx, key, until, event)
	}
	lostWriter := event.Type == EventClosed && (event.Reason == "shutdown" || event.Reason == ReasonRouteLost)
	// 失去发现租约的旧进程即使继续发送递增心跳，也不能替不可达的房间无限续期。
	// 发现快照先于 CAS；之后若已有接管，新代次检查仍拒绝它。
	var ads []Relay
	if (event.Generation != 0 || event.BootID != "") && !lostWriter {
		var err error
		ads, err = s.relayAds(ctx)
		if err != nil {
			return err
		}
	}
	now := s.cfg.Now()
	var stillOnline []string // 经 lobby 离开、更新的报告里仍在线的人：放锁后再发一次 leave 命令
	updated, err := s.cfg.Rooms.Update(ctx, event.Room, func(room *Room) (bool, error) {
		stillOnline = stillOnline[:0]
		if room.gone(now) || room.Relay.Instance != event.Relay || !room.matchesWriter(event.Incarnation, event.Generation, event.BootID) {
			return false, nil
		}
		if (room.Delivery != "" || room.FramePolicy != "") && !lostWriter {
			if _, live := room.liveRoute(ads); !live {
				return false, nil
			}
		}
		fresh := event.Seq > room.RelaySeq
		if (room.Delivery != "" || room.FramePolicy != "") && !fresh && (event.Seq == 0 || event.Type == EventClosed) {
			return false, nil
		}
		if event.Type == EventClosed {
			if room.Delivery == DeliveryRecoverable && lostWriter {
				// 进程停机不等于游戏结束；只撤销这个写者，不延长恢复期。
				room.RouteLost = true
				room.RelaySeq = event.Seq
				for i := range room.Members {
					room.Members[i].Online = false
				}
				return true, nil
			}
			room.Closed = true
			return true, nil
		}
		// 被踢：记进被踢名单、让出席位。踢出是永久的事实，与序号无关，迟到也照记。
		if event.Type == EventMemberLeft && event.Reason == ReasonKicked && event.Account != "" && event.Account != room.Host {
			if !room.kicked(event.Account) {
				room.Kicked = append(room.Kicked, event.Account)
			}
			if i := room.memberIndex(event.Account); i >= 0 {
				room.Members = append(room.Members[:i], room.Members[i+1:]...)
			}
		}
		// 房主：按 epoch 做 CAS，只认更大的。
		if event.Epoch > room.HostEpoch && event.Host != "" {
			if room.HostReleased && room.Host != event.Host {
				if i := room.memberIndex(room.Host); i >= 0 {
					room.Members = slices.Delete(room.Members, i, i+1)
				}
				room.HostReleased = false
			}
			room.Host, room.HostEpoch = event.Host, event.Epoch
		}
		if room.Delivery != "" {
			room.ackLeaves(event.LeaveSeq, event.Seq)
		}
		// 每个成员“连上过 / 主动离开”的事实按他自己的序号收敛，新旧报告都看（notePresence）。
		room.notePresence(event, now)
		// 在线名单：只认序号更大的报告。
		if event.Seq > room.RelaySeq {
			room.RelaySeq = event.Seq
			// relay 确认这个人走了（任何原因）：经 lobby 离开的记录可以清掉。经 lobby 离开在 relay 上没有自己的序号，
			// 这条确认就是它的序号：还占着席位的（房主经 lobby 离开时席位不动）记成这个序号上的主动离开。否则他自己先
			// 掉线（原因 disconnected，不是 left）时，离开前那条连接的旧在线报告晚到，会在记录清掉后把他记回“连上过”，
			// 换完 host 后已开始的房间仍给他留座。这里 event.Seq 大于房间水位，也就大于任何成员已记下的 PresenceSeq。
			if room.Delivery == "" && event.Type == EventMemberLeft && event.Account != "" {
				if i := room.memberIndex(event.Account); i >= 0 && room.leaving(event.Account) {
					room.Members[i].Connected, room.Members[i].PresenceSeq = false, event.Seq
				}
				room.clearLeaving(event.Account)
			}
			if room.Delivery != "" {
				// 扩展房的私密交付义务独立于在线 socket。接管或命令丢失后，对离线席也重发撤权直到确认。
				if len(room.Leaving) != 0 {
					stillOnline = append(stillOnline, room.Leaving[0])
				}
			} else {
				for _, account := range event.Online {
					if room.leaving(account) {
						stillOnline = append(stillOnline, account)
					}
				}
			}
			room.applyOnline(event.Online, event.Seq, now)
		}
		if room.memberIndex(room.Host) < 0 {
			room.Members = append(room.Members, Member{Account: room.Host})
		}
		// 每一条被接受的报告都续命（只有 relay 的报告续命，见 Room.AliveUntilUnixMilli），也写一次记录。
		if room.Delivery == "" || fresh {
			room.keepAlive(now, s.cfg.Rooms.TTL())
		}
		return true, nil
	})
	if errors.Is(err, ErrRoomMissing) {
		return nil
	}
	if err == nil {
		for _, account := range stillOnline {
			s.sendRelayCommand(event.Relay, updated.leaveCommand(account))
		}
	}
	return err
}

// notePresence 把一条报告里关于成员连接的事实记到各自的席位上，不论这条报告比房间水位（RelaySeq）新还是旧：
//   - 报告里在线：他在这个序号上连着，Connected 记为 true（经 lobby 离开、relay 还没确认的人除外，见 Room.Leaving）；
//   - member_left 原因 left：他在这个序号上主动离开，Connected 记为 false；这时已不占席位（holdsSeat）就让出。
//
// 两种事实都只认比这个成员已记下的事实（Member.PresenceSeq）更新的：迟到的旧 left 不清掉回座后又连上的人，迟到的旧
// 在线也不把主动离开的人记回去。不按全房水位判断，是因为 relay 的报告可以并发发出、乱序到达（service/relay.Reporter）：
// 只剩房主在线的心跳（seq 3）先到、把水位推过 left（seq 2）时，这条 left 仍是这个成员最新的事实，不能丢。
// 不在名单里（掉线）不是关于 Connected 的事实，不动它。席位的在线标记、预留与补人只看最新的名单（applyOnline）。
func (r *Room) notePresence(event RoomEvent, now time.Time) {
	if event.Type == EventMemberLeft && event.Reason == ReasonLeft {
		if i := r.memberIndex(event.Account); i >= 0 && event.Seq > r.Members[i].PresenceSeq {
			r.Members[i].Connected, r.Members[i].PresenceSeq = false, event.Seq
			if !r.holdsSeat(r.Members[i], now) {
				r.Members = append(r.Members[:i], r.Members[i+1:]...)
			}
		}
	}
	for _, account := range event.Online {
		i := r.memberIndex(account)
		if i < 0 || event.Seq <= r.Members[i].PresenceSeq {
			continue
		}
		r.Members[i].PresenceSeq = event.Seq
		if !r.leaving(account) {
			r.Members[i].Connected = true
		}
	}
}

// applyOnline 按 relay 最新的在线名单（序号 seq）重算席位：在线的记下 Online、清掉预留；不在线的按 holdsSeat 决定
// 留不留。relay 报告在线、目录里却没有的人补上（relay 是“谁连着”的权威）。已在目录里的人的 Connected 由 notePresence 记。
func (r *Room) applyOnline(online []string, seq uint64, now time.Time) {
	connected := make(map[string]bool, len(online))
	for _, account := range online {
		if account != "" {
			connected[account] = true
		}
	}
	kept := r.Members[:0]
	for _, member := range r.Members {
		member.Online = connected[member.Account]
		if member.Online {
			member.ReservedUntilUnix = 0
			delete(connected, member.Account)
		}
		if r.holdsSeat(member, now) {
			kept = append(kept, member)
		}
	}
	r.Members = kept
	for _, account := range online {
		if connected[account] && !r.kicked(account) && !r.leaving(account) {
			r.Members = append(r.Members, Member{Account: account, Online: true, Connected: true, PresenceSeq: seq})
			delete(connected, account)
		}
	}
}

// relay 每条连接进房前的验权：relay 本地验签通过后经 NATS request 发到 VerifySubject，lobby 按房间
// 目录答复能不能进。只核对能不能进房，不核对角色——换 host 之后目录里的房主可能比 relay 晚一步，角色以 relay 为准。

// VerifySubject 是验权请求的主题（lobby 用队列组 VerifyQueue 订阅）。
func VerifySubject(subject string) string { return subject + ".verify" }

// RelayVerifyRequest 是 relay 发来的验权请求。Create 为 true 表示 relay 上还没有这个房间、要用这条连接建房。
type RelayVerifyRequest struct {
	PolicyDigest string `json:"policy_digest,omitempty"` // 只用于 FC1+DL1；传统 rt2 的请求保持原样。
	FramePolicy  string `json:"frame_policy,omitempty"`
	FrameDigest  string `json:"frame_digest,omitempty"`
	Room         string `json:"room"`
	Account      string `json:"account"`
	Relay        string `json:"relay"`
	Create       bool   `json:"create,omitempty"`
	Delivery     string `json:"delivery,omitempty"`
	Policy       string `json:"policy,omitempty"`
	Incarnation  string `json:"incarnation,omitempty"`
	Generation   uint64 `json:"generation,string,omitempty"`
	BootID       string `json:"boot_id,omitempty"`
}

// RelayVerifyReply 是验权的答复。OK 为 false 时 Reason 是下面的 Verify* 之一；VerifyUnavailable 表示 lobby 这一次
// 答不了（Redis 或发现不可达，或这个 relay 的广告这一次没读到），relay 按 lobby 不可用处理，客户端会重试。
type RelayVerifyReply struct {
	// 组合票必须收到已核对的 DL1 摘要回执，不能把旧 Lobby 忽略 FC 字段的普通 OK 当作放行。
	PolicyDigest string `json:"policy_digest,omitempty"`
	OK           bool   `json:"ok"`
	Reason       string `json:"reason,omitempty"`
}

// 验权拒绝的原因（RelayVerifyReply.Reason）。
const (
	VerifyRoomNotFound = "room_not_found" // 房间不存在、已过期或已关闭
	VerifyWrongRelay   = "wrong_relay"    // 房间不分在发请求的 relay 实例上
	VerifyKicked       = "kicked"         // 账号在被踢名单里
	VerifyNotMember    = "not_member"     // 账号不占席位（没 join，或已离开、席位已让出）
	VerifyNotHost      = "not_host"       // 建房的连接不是目录里的房主
	VerifyUnavailable  = "unavailable"    // lobby 读目录或发现出错，或发请求的 relay 的广告这一次没读到
	VerifyBadRequest   = "bad_request"    // 请求解不开或缺字段
)

// VerifyRelayConnection 按房间目录核对四件事：房间还在、分在这个 relay 上、账号没被踢、账号占着席位；建房时
// 账号还必须是目录里的房主，且房间还没被 relay 报告过（报告过说明 relay 重启过，不重建）。只读，不写目录。
func (s *Service) VerifyRelayConnection(ctx context.Context, req RelayVerifyRequest) RelayVerifyReply {
	if req.Room == "" || req.Account == "" || req.Relay == "" {
		return RelayVerifyReply{Reason: VerifyBadRequest}
	}
	if key, until, ok := token.ManagedRoom(req.Room); ok {
		return s.verifyManaged(ctx, key, until, req)
	}
	var ads []Relay
	if req.Generation != 0 || req.FramePolicy != "" {
		var err error
		ads, err = s.relayAds(ctx)
		if err != nil {
			return RelayVerifyReply{Reason: VerifyUnavailable}
		}
	}
	room, found, err := s.cfg.Rooms.Get(ctx, req.Room)
	joint := room.FramePolicy != "" && room.Delivery != ""
	now := s.cfg.Now()
	switch {
	case err != nil:
		slog.Warn("lobby: relay verification could not read the room", "room", req.Room, "err", err)
		return RelayVerifyReply{Reason: VerifyUnavailable}
	case !found || room.gone(now):
		return RelayVerifyReply{Reason: VerifyRoomNotFound}
	case room.FramePolicy != req.FramePolicy || room.FrameDigest != req.FrameDigest || !allowedFrameDelivery(room.FramePolicy, room.Delivery):
		return RelayVerifyReply{Reason: VerifyWrongRelay}
	case (joint && (req.PolicyDigest == "" || req.PolicyDigest != room.PolicyDigest)) || (!joint && req.PolicyDigest != ""):
		return RelayVerifyReply{Reason: VerifyWrongRelay}
	case room.Relay.Instance != req.Relay || !room.matchesWriter(req.Incarnation, req.Generation, req.BootID) || room.Delivery != req.Delivery || room.Policy != req.Policy:
		return RelayVerifyReply{Reason: VerifyWrongRelay}
	case room.kicked(req.Account):
		return RelayVerifyReply{Reason: VerifyKicked}
	case room.Delivery != "" && room.leaving(req.Account):
		return RelayVerifyReply{Reason: VerifyNotMember}
	case req.Create && room.Generation > 1:
		// 迁移后的 caller 只能加载同实例的持久日志，不准走新的建房初始化流程。
		return RelayVerifyReply{Reason: VerifyRoomNotFound}
	case req.Create && req.Account != room.Host:
		return RelayVerifyReply{Reason: VerifyNotHost}
	case req.Create && room.RelaySeq > 0:
		// relay 已经报告过这个房间，却又要建房：relay 在 room_ttl 内重启过，房间随旧进程丢了。有意不许在新进程上重建
		// 同一个房间号，房间按“relay 崩溃时房间丢失”处理，目录在 room_ttl 内消失。
		return RelayVerifyReply{Reason: VerifyRoomNotFound}
	}
	room.pruneReservations(now)
	i := room.memberIndex(req.Account)
	if i < 0 || (room.Generation > 1 && room.RelaySeq == 0 && !room.Members[i].Connected && req.Account != room.Host) {
		return RelayVerifyReply{Reason: VerifyNotMember}
	}
	if room.Delivery != "" || room.FramePolicy != "" {
		if _, live := room.liveRoute(ads); !live {
			// 走到这里，发请求的就是房间记录里的那个进程（实例名、启动身份、代次都核对过）。发现快照里完全没有这个
			// 实例名，只说明这一次没读到它的广告（租约抖动、发现延迟），和 join 一样不当成进程换了：答 unavailable，
			// relay 按 lobby 不可用结束这次连接，客户端按退避重连。同名实例在用别的启动身份或策略摘要广告才是确定的拒绝。
			if !slices.ContainsFunc(ads, func(ad Relay) bool { return ad.Instance == room.Relay.Instance }) {
				return RelayVerifyReply{Reason: VerifyUnavailable}
			}
			return RelayVerifyReply{Reason: VerifyWrongRelay}
		}
	}
	return RelayVerifyReply{OK: true, PolicyDigest: req.PolicyDigest}
}

// HandleRelayVerifyData 解码一条验权请求并返回编码好的答复（NATS 回调直接调它）。
func (s *Service) HandleRelayVerifyData(ctx context.Context, data []byte) []byte {
	var req RelayVerifyRequest
	reply := RelayVerifyReply{Reason: VerifyBadRequest}
	if err := json.Unmarshal(data, &req); err == nil {
		reply = s.VerifyRelayConnection(ctx, req)
	}
	out, _ := json.Marshal(reply)
	return out
}
