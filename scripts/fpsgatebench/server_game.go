package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
	gatewiring "github.com/tjbdwanghaibo/roost-core/wiring/gate"
	"github.com/tjbdwanghaibo/roost-core/wiring/roomrun"
	"google.golang.org/protobuf/encoding/protowire"
)

// 夹具只替代已提交的业务 Room/席位状态，不生成 Room Nest 或模拟账号服务。
// 以下 roster 和 plan/receipt 均由服务端冻结，客户端不得指定玩家、席位、owner 或 Binding。
type serverRoom struct {
	cat                                                         *sessroute.Catalog
	game                                                        *gateway.GameIngress
	backend                                                     *roomrun.FPS
	plan, receipt                                               string
	members, offset                                             int
	roomID                                                      int64
	state, openOutcome, openError                               string
	openStartNS, openEndNS, endNS                               int64
	openErr                                                     error
	access, accepted, routed, control, other, activated, closed atomic.Uint64
	failures                                                    serverFailures
}

// 固定 RoomAccess 使用与 SDK 相同的 PB 字段，不把原始 JSON 当作 TCP 业务负载。
func serverAccessBody(p []byte, profile string) (string, error) {
	return serverRoomAccessBody(p, profile, serverRoomID)
}
func serverRoomAccessBody(p []byte, profile string, roomID uint64) (string, error) {
	if len(p) > sessroute.MaxControlPayload {
		return "", gateway.ErrInvalidRequest
	}
	var seen uint8
	var replace string
	for len(p) > 0 {
		n, t, k := protowire.ConsumeTag(p)
		if k < 0 {
			return "", gateway.ErrInvalidRequest
		}
		p = p[k:]
		if n >= 1 && n <= 5 {
			bit := uint8(1) << n
			if seen&bit != 0 {
				return "", gateway.ErrInvalidRequest
			}
			seen |= bit
		}
		switch n {
		case 1, 2, 3:
			v, k := protowire.ConsumeVarint(p)
			if t != protowire.VarintType || k < 0 || (n == 1 && v != roomID) || (n == 2 && v != serverSeatEpoch) || (n == 3 && v != serverRound) {
				return "", gateway.ErrInvalidRequest
			}
			p = p[k:]
		case 4, 5:
			v, k := protowire.ConsumeString(p)
			if t != protowire.BytesType || k < 0 || (n == 4 && v != profile) || (n == 5 && len(v) > 64) {
				return "", gateway.ErrInvalidRequest
			}
			if n == 5 {
				replace = v
			}
			p = p[k:]
		default:
			k := protowire.ConsumeFieldValue(n, t, p)
			if k < 0 {
				return "", gateway.ErrInvalidRequest
			}
			p = p[k:]
		}
	}
	if seen&0x1e != 0x1e {
		return "", gateway.ErrInvalidRequest
	}
	return replace, nil
}

func (r *serverRoom) accessAdmission(ctx context.Context, s gateway.Session, kind wire.PayloadKind, b []byte) (string, error) {
	if kind != wire.PayloadProtobuf {
		return "", gateway.ErrInvalidRequest
	}
	p := s.Principal()
	if !p.Authenticated() || p.PlayerID <= int64(r.offset) || p.PlayerID > int64(r.offset+r.members) {
		return "", gateway.ErrUnauthenticated
	}
	replace, err := serverRoomAccessBody(b, r.cat.Profile(), uint64(r.roomID))
	if err != nil {
		return "", err
	}
	connection, ok := s.(interface{ ConnectionID() string })
	if !ok {
		return "", gateway.ErrBindingStale
	}
	bound, err := roomrun.ResolveAccessBinding(r.game, s, p.PlayerID, connection.ConnectionID())
	if err != nil {
		return "", err
	}
	if r.openErr != nil {
		return "", r.openErr
	} // Real Open refusal, after binding & roster checks and before any grant.
	a := roomrun.BoundAccess{Binding: bound, Round: serverRound, SeatEpoch: serverSeatEpoch, Profile: r.cat.Profile(), ReplaceAdmission: replace}
	data, err := r.backend.AccessBinding(ctx, r.plan, r.receipt, a)
	if err != nil {
		return "", err
	}
	if now, err := roomrun.ResolveAccessBinding(r.game, s, p.PlayerID, connection.ConnectionID()); err != nil || now != bound {
		return "", errors.Join(gateway.ErrBindingStale, r.backend.AbortAccess(ctx, r.plan, r.receipt, a, data))
	}
	return data, nil
}

func (r *serverRoom) dispatch(ctx context.Context, s gateway.Session, id, seq uint32, kind wire.PayloadKind, b []byte) (any, error) {
	if id != serverAccessID {
		if m, ok := r.cat.Lookup(id); ok {
			if m.Routed {
				r.routed.Add(1)
			} else {
				r.control.Add(1)
			}
		} else {
			r.other.Add(1)
		}
		return nil, gateway.ErrInvalidRequest
	}
	r.access.Add(1)
	data, err := r.accessAdmission(ctx, s, kind, b)
	var reply []byte
	if err != nil {
		r.failures.add("room_access", err)
		reply = protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), 1)
		reply = protowire.AppendString(protowire.AppendTag(reply, 2, protowire.BytesType), serverFailure(err))
	} else {
		r.accepted.Add(1)
		reply = protowire.AppendString(protowire.AppendTag(nil, 3, protowire.BytesType), data)
	}
	return &gateway.TCPResponse{MessageID: id, Sequence: seq, Payload: reply}, nil
}

func runGame(ctx context.Context, cfg benchConfig) (ret error) {
	rooms := make([]*serverRoom, cfg.roomCount())
	for i := range rooms {
		rooms[i] = &serverRoom{cat: cfg.Catalog(), members: cfg.Players, offset: i * cfg.Players, roomID: cfg.scoped(i).roomID(), state: "not_planned"}
	}
	result := map[string]any{"round": serverRound, "seatEpoch": serverSeatEpoch, "mode": "shots", "business": "fixed committed roster, no generated business Nest"}
	defer func() {
		var reports []map[string]any
		for _, r := range rooms {
			v := map[string]any{"roomID": r.roomID, "members": r.members, "firstPlayerID": r.offset + 1, "lastPlayerID": r.offset + r.members, "roomState": r.state, "openOutcome": r.openOutcome, "openError": r.openError, "openStartNS": r.openStartNS, "openEndNS": r.openEndNS, "endNS": r.endNS, "roomAccess": r.access.Load(), "admissions": r.accepted.Load(), "routedAtFixedDispatcher": r.routed.Load(), "controlAtFixedDispatcher": r.control.Load(), "otherAtFixedDispatcher": r.other.Load(), "bindingsActivated": r.activated.Load(), "failures": r.failures.snapshot()}
			reports = append(reports, v)
		}
		if len(rooms) == 1 {
			for k, v := range reports[0] {
				result[k] = v
			}
		} else {
			result["rooms"] = reports
		}
		result["bindingsClosed"] = rooms[0].closed.Load() // process-wide; OnClosed carries no principal.
		result["channelCounters"] = serverChannelCounters("game")
		serverResult(cfg, "game-result.json", result, &ret)
	}()
	ch := gateway.DefaultConfig()
	auth, err := serverAuth(cfg)
	if err != nil {
		return err
	}
	raw, closeRaw, err := serverRaw(cfg, fpsroute.Game, ch)
	if err != nil {
		return err
	}
	defer closeRaw()
	node, closeNATS, err := cfg.Node(fpsroute.Game)
	if err != nil {
		return fmt.Errorf("Game fabric: %w", err)
	}
	defer closeNATS()
	defer serverStop("Game node close", node.Close, &ret)
	if err = node.Start(ctx, fpsroute.Handlers{}); err != nil {
		return fmt.Errorf("Game node start: %w", err)
	}
	ownerID := cfg.Peer(fpsroute.FPS)
	owner, err := node.Owner(ownerID)
	if err != nil {
		return err
	}
	for i, r := range rooms {
		slots := map[int32]uint64{}
		req := roomrun.Request{Key: rand.Text(), Mode: "shots", HostID: int64(1 + r.offset)}
		for i := 1; i <= cfg.Players; i++ {
			slots[int32(i)] = uint64(i)
			req.Seats = append(req.Seats, roomrun.Seat{PlayerID: int64(i + r.offset), Slot: int32(i)})
		}
		r.backend, err = roomrun.NewFPS(owner, node.Gates(), roomrun.FPSConfig{Mode: req.Mode, Profile: r.cat.Profile(), OwnerSID: ownerID.ServerID, MinPlayers: cfg.Players, SlotSeats: slots, Shots: true, Timeout: ch.RequestTimeout, OpenWindow: 8 * time.Second, Lifetime: time.Duration(cfg.Warm+cfg.Seconds)*time.Second + 2*time.Minute})
		if err != nil {
			return fmt.Errorf("fixed room: %w", err)
		}
		r.plan, err = r.backend.Plan(ctx, req)
		if err != nil {
			return fmt.Errorf("FPS Plan (start owner before Game): %w", err)
		}
		// Open 应答未知也要用同一个 plan、空 receipt 尝试 End；绝不重开另一局。
		r.state = "open_unconfirmed"
		defer func() {
			stop, cancel := context.WithTimeout(context.Background(), ch.RequestTimeout)
			defer cancel()
			if err := r.backend.End(stop, r.plan, r.receipt); err != nil {
				r.state = "end_unconfirmed"
				ret = errors.Join(ret, fmt.Errorf("FPS End: %w", err))
			} else {
				r.state = "ended"
				if r.openOutcome == "capacity_rejected" {
					r.state = "refusal_cleaned"
				}
				r.endNS = time.Now().UnixNano()
			}
		}()
		r.openStartNS = time.Now().UnixNano()
		r.receipt, r.openErr = r.backend.Open(ctx, r.plan)
		r.openEndNS = time.Now().UnixNano()
		if r.openErr != nil {
			r.openError = r.openErr.Error()
			if errors.Is(r.openErr, fpsroute.ErrCapacity) {
				r.state, r.openOutcome = "not_started", "capacity_rejected"
				if cfg.expectRejection(i) {
					continue
				}
			}
			return fmt.Errorf("room %d FPS Open: %w", r.roomID, r.openErr)
		}
		r.state, r.openOutcome = "running", "opened"
	}
	pick := func(id int64) (*serverRoom, bool) {
		i, ok := cfg.rosterRoom(id)
		if !ok {
			return nil, false
		}
		return rooms[i], true
	}
	dispatch := func(ctx context.Context, s gateway.Session, id, seq uint32, kind wire.PayloadKind, b []byte) (any, error) {
		r, ok := pick(s.Principal().PlayerID)
		if !ok {
			return nil, gateway.ErrUnauthenticated
		}
		return r.dispatch(ctx, s, id, seq, kind, b)
	}
	game, err := gateway.NewGameIngress(ch, cfg.Peer(fpsroute.Game), gateway.GameDependencies{Client: raw, Authenticator: auth, Dispatch: dispatch, QueueFactory: gatewiring.AsyncQueueFactory, Ready: func() bool { return true }, Matches: serverPeers(cfg), OnActivated: func(_ gateway.Binding, _ uint64, p gateway.Principal) {
		if r, ok := pick(p.PlayerID); ok {
			r.activated.Add(1)
		}
	}, OnClosed: func(gateway.Binding, uint64) { rooms[0].closed.Add(1) }})
	if err != nil {
		return fmt.Errorf("GameIngress: %w", err)
	}
	for _, r := range rooms {
		r.game = game
	}
	defer serverStop("GameIngress stop", game.Stop, &ret)
	if err = game.Start(); err != nil {
		return err
	}
	if err = serverFlush(ctx, raw, ch.RequestTimeout); err != nil {
		return err
	}
	if err = cfg.Publish("game.json", map[string]any{"roomID": serverRoomID, "round": serverRound, "seatEpoch": serverSeatEpoch, "mode": "shots", "members": cfg.Players, "rooms": len(rooms), "roomState": rooms[0].state}); err != nil {
		return err
	}
	<-ctx.Done()
	result["atStop"] = game.Stats()
	return nil
}
