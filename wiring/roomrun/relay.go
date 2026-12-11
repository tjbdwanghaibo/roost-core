package roomrun

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
	"github.com/tjbdwanghaibo/roost-core/service/account"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
)

// ManagedLobby 是服务端能力，不是公开 lobby HTTP。Route、Relay 实例代际及关房回执由目录管理。
type ManagedLobby interface {
	OpenManaged(context.Context, lobby.ManagedSpec) error
	ManagedTicket(context.Context, lobby.ManagedSpec, string) (lobby.Ticket, error)
	EndManaged(context.Context, lobby.ManagedSpec) error
}

// AccountResolver 仅读取已发布的权威身份：传入游戏、PlayerID，返回该游戏的真实账号号。
// 找不到、不同游戏、不唯一或查库失败都必须拒绝；不能格式化 PlayerID 作为 AccountID。
type AccountResolver func(ctx context.Context, game string, playerID int64) (string, error)

// 这些窄接口让业务可以只授予读取能力。RoleOnServer 二次核对角色确已发布，而非未完成的建角或换服占位。
type RoleReader interface {
	Get(context.Context, int64) (versionstore.Versioned[account.Role], bool, error)
}
type AccountReader interface {
	Get(context.Context, string) (versionstore.Versioned[account.Account], bool, error)
}
type PublishedRoles interface {
	RoleOnServer(context.Context, string, int32) (account.Role, error)
}

// RoleAccounts 供可信持有角色/账号读模型及 Accounts 能力的身份侧装配。绝不从 Binding.SessionID 推导账号。
func RoleAccounts(roles RoleReader, accounts AccountReader, published PublishedRoles) AccountResolver {
	return func(ctx context.Context, game string, player int64) (string, error) {
		if nilValue(roles) || nilValue(accounts) || nilValue(published) || player <= 0 {
			return "", ErrInvalid
		}
		r, found, err := roles.Get(ctx, player)
		if err != nil {
			return "", err
		}
		role := r.Value
		if !found || role.PlayerID != player || role.AccountID == "" || role.ServerID <= 0 {
			return "", ErrMember
		}
		a, found, err := accounts.Get(ctx, role.AccountID)
		if err != nil {
			return "", err
		}
		if !found || a.Value.ID != role.AccountID || a.Value.Game != game {
			return "", ErrMember
		}
		current, err := published.RoleOnServer(ctx, role.AccountID, role.ServerID)
		if err != nil {
			return "", err
		}
		if current.PlayerID != player || current.AccountID != role.AccountID || current.ServerID != role.ServerID {
			return "", ErrMember
		}
		return role.AccountID, nil
	}
}

type RelayConfig struct {
	Mode, Game, LobbyMode string
	MinPlayers            int // 0 等价于 1；不要求坐满。
	Transport             lobby.Transport
	Timeout, Lifetime     time.Duration
}

type Relay struct {
	cfg      RelayConfig
	configID string
	lobby    ManagedLobby
	account  AccountResolver
}

var lobbyLabel = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func NewRelay(managed ManagedLobby, resolver AccountResolver, cfg RelayConfig) (*Relay, error) {
	if nilValue(managed) || resolver == nil || !modeKey.MatchString(cfg.Mode) || !lobbyLabel.MatchString(cfg.Game) || !lobbyLabel.MatchString(cfg.LobbyMode) || cfg.Transport != lobby.TransportTCP && cfg.Transport != lobby.TransportWS || cfg.MinPlayers < 0 || cfg.MinPlayers > 1024 || cfg.Lifetime < time.Second || cfg.Lifetime > 24*time.Hour || cfg.Timeout <= 0 {
		return nil, ErrInvalid
	}
	raw, err := encode(cfg)
	if err != nil {
		return nil, err
	}
	return &Relay{cfg: cfg, configID: digest("relay/v1:" + raw), lobby: managed, account: resolver}, nil
}

func validAccount(a string) bool {
	return a != "" && len(a) <= 128 && a == strings.TrimSpace(a) && utf8.ValidString(a)
}

func (b *Relay) Plan(ctx context.Context, req Request) (string, error) {
	req, err := canonical(req, b.cfg.Mode, b.cfg.MinPlayers)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	p := savedPlan{Version: 1, Config: b.configID, Request: req, Accounts: make([]string, len(req.Seats))}
	used := make(map[string]bool, len(p.Accounts))
	for i, s := range req.Seats {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		a, err := b.account(ctx, b.cfg.Game, s.PlayerID)
		if err != nil {
			return "", err
		}
		if !validAccount(a) || used[a] {
			return "", fmt.Errorf("%w: missing or shared account for relay seat", ErrMember)
		}
		p.Accounts[i], used[a] = a, true
	}
	p.Created = time.Now().UnixNano()
	return encode(p)
}

func (b *Relay) spec(plan string) (savedPlan, lobby.ManagedSpec, error) {
	p, err := readPlan(plan, b.configID, b.cfg.Mode, b.cfg.MinPlayers)
	var spec lobby.ManagedSpec
	if err != nil || len(p.Accounts) != len(p.Request.Seats) || p.OwnerSID != 0 || p.Instance != "" {
		return p, spec, ErrInvalid
	}
	spec = lobby.ManagedSpec{ID: runID(p.Request), Game: b.cfg.Game, Mode: b.cfg.LobbyMode, Accounts: p.Accounts, UntilUnix: p.until(b.cfg.Lifetime).Unix(), Transport: b.cfg.Transport}
	seen := make(map[string]bool, len(p.Accounts))
	for i, s := range p.Request.Seats {
		a := p.Accounts[i]
		if !validAccount(a) || seen[a] {
			return p, spec, ErrInvalid
		}
		seen[a] = true
		if s.PlayerID == p.Request.HostID {
			spec.Host = a
		}
	}
	return p, spec, nil
}

func (b *Relay) Open(ctx context.Context, plan string) (string, error) {
	_, spec, err := b.spec(plan)
	if err != nil {
		return "", err
	}
	if time.Now().Unix() >= spec.UntilUnix {
		return "", ErrExpired
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	if err = b.lobby.OpenManaged(ctx, spec); err != nil {
		return "", err
	}
	return digest(plan), nil
}

func (b *Relay) Access(ctx context.Context, plan, receipt string, player int64) (string, error) {
	p, spec, err := b.spec(plan)
	if err != nil {
		return "", err
	}
	if receipt != digest(plan) {
		return "", ErrInvalid
	}
	if time.Now().Unix() >= spec.UntilUnix {
		return "", ErrExpired
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	for i, s := range p.Request.Seats {
		if s.PlayerID != player {
			continue
		}
		current, err := b.account(ctx, b.cfg.Game, player)
		if err != nil {
			return "", err
		}
		if current != p.Accounts[i] {
			return "", ErrMember
		}
		ticket, err := b.lobby.ManagedTicket(ctx, spec, current)
		if err != nil {
			return "", err
		}
		if ticket.Token == "" || ticket.RelayAddr == "" {
			return "", ErrInvalid
		}
		return encode(ticket)
	}
	return "", ErrMember
}

func (b *Relay) End(ctx context.Context, plan, receipt string) error {
	_, spec, err := b.spec(plan)
	if err != nil {
		return err
	}
	if receipt != "" && receipt != digest(plan) {
		return ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	return b.lobby.EndManaged(ctx, spec)
}

var _ Backend = (*Relay)(nil)
var _ ManagedLobby = (*lobby.Service)(nil)
