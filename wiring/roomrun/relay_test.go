package roomrun

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
	"github.com/tjbdwanghaibo/roost-core/service/account"
	"github.com/tjbdwanghaibo/roost-core/service/directory"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 与真实 Game 使用同一份 account 的 Role / Account 存储和 RoleOnServer。角色号与账号号刻意不同。
func identities(t *testing.T) (AccountResolver, []account.Role) {
	t.Helper()
	names, err := directory.New(versionstore.NewMemoryStore[string, directory.Entry](), directory.Config{Normalize: directory.NormalizeLower, DefaultTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	accounts := versionstore.NewMemoryStore[string, account.Account]()
	roles := account.NewMemoryRoles()
	next := int64(3000)
	s, err := account.New(account.Config{Accounts: accounts, Roles: roles, Identities: versionstore.NewMemoryStore[string, account.IdentityRecord](), AccountIDs: account.NewMemoryAccountIDs(), Servers: versionstore.NewMemoryStore[int32, account.GameServer](), Slots: versionstore.NewMemoryStore[string, account.Slot](), Names: names, Games: []account.GameSpec{{Name: "party"}}, Verifier: account.VerifierFunc(func(_ context.Context, id account.Identity) (account.Verified, error) {
		return account.Verified{Channel: id.Channel, OpenID: id.OpenID}, nil
	}), Allocator: account.AllocatorFunc(func(context.Context, int32) (int64, error) { next++; return next, nil }), NameRules: account.NameValidatorFunc(func(string) error { return nil }), SessionSecret: "roomrun-test-session-secret"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err = s.UpsertServer(ctx, account.GameServer{ID: 21, Status: account.ServerOpen}); err != nil {
		t.Fatal(err)
	}
	var roster []account.Role
	for _, name := range []string{"Alice", "Bob"} {
		a, err := s.Login(ctx, account.Identity{Game: "party", Channel: "dev", OpenID: name})
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.CreateRole(ctx, a.ID, 21, name)
		if err != nil {
			t.Fatal(err)
		}
		roster = append(roster, r)
	}
	return RoleAccounts(roles, accounts, s), roster
}

type noPublicAuth struct{}

func (noPublicAuth) ValidateGameToken(context.Context, string, string) (string, error) {
	panic("adapter used player lobby APIs")
}

type relayAds []lobby.Relay

func (ads relayAds) Relays(context.Context) ([]lobby.Relay, error) { return ads, nil }

type ackCommand struct{ lost bool }

func (*ackCommand) Publish(string, []byte) error { panic("unacknowledged close") }
func (a *ackCommand) RequestContext(_ context.Context, _ string, msg []byte) ([]byte, error) {
	if a.lost {
		a.lost = false
		return nil, context.DeadlineExceeded
	}
	return msg, nil
}

func TestRelayRunFromPublishedAccountsThroughManagedLobby(t *testing.T) {
	resolve, roles := identities(t)
	ctx := t.Context()
	if _, err := resolve(ctx, "elsewhere", roles[0].PlayerID); !errors.Is(err, ErrMember) {
		t.Fatalf("wrong game: %v", err)
	}
	if _, err := resolve(ctx, "party", 999); !errors.Is(err, ErrMember) {
		t.Fatalf("missing role: %v", err)
	}
	rooms, err := lobby.NewMemoryRooms(30*time.Second, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := []byte("roomrun-tests-relay-signing-key")
	commands := &ackCommand{}
	svc, err := lobby.New(lobby.Config{Games: map[string]lobby.GameRule{"party": {MaxMembers: 4}}, Rooms: rooms, Tokens: noPublicAuth{}, Relays: relayAds{{Instance: "r", TCPAddr: "example.invalid:7001", ManagedBoot: "boot-id"}}, Commands: commands, Subject: "roomrun", RelayTokenKey: key})
	if err != nil {
		t.Fatal(err)
	}
	cfg := RelayConfig{Mode: "coop", Game: "party", LobbyMode: "duos", Transport: lobby.TransportTCP, MinPlayers: 2, Timeout: time.Second, Lifetime: time.Minute}
	calls := 0
	swap := false
	identity := func(ctx context.Context, game string, player int64) (string, error) {
		calls++
		if swap {
			player = roles[0].PlayerID
		}
		return resolve(ctx, game, player)
	}
	b, err := NewRelay(svc, identity, cfg)
	if err != nil {
		t.Fatal(err)
	}
	req := Request{Key: "shard-4/room-91/run-2", Mode: "coop", HostID: roles[0].PlayerID, Seats: []Seat{{roles[0].PlayerID, 3}, {roles[1].PlayerID, 1}}}
	solo := req
	solo.Seats = solo.Seats[:1]
	if _, err = b.Plan(ctx, solo); err == nil || calls != 0 {
		t.Fatal("undersized roster read accounts")
	}
	swap = true
	if _, err = b.Plan(ctx, req); !errors.Is(err, ErrMember) {
		t.Fatal("duplicate real account not rejected", err)
	}
	swap = false
	p := mustPlan(t, b, req)
	_, spec, err := b.spec(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = svc.ManagedTicket(ctx, spec, roles[0].AccountID); !errors.Is(err, lobby.ErrRoomMissing) {
		t.Fatal("Plan opened directory", err)
	}
	r := mustOpen(t, b, p)
	if again := mustOpen(t, b, p); again != r {
		t.Fatal("receipt changed")
	}
	other := req
	other.Key += "-next"
	p2 := mustPlan(t, b, other)
	if _, err = b.Access(ctx, p2, r, roles[0].PlayerID); err == nil {
		t.Fatal("cross-run ticket")
	}
	if err = b.End(ctx, p2, r); err == nil {
		t.Fatal("cross-run end")
	}
	before := calls
	if _, err = b.Access(ctx, p, r, 999); !errors.Is(err, ErrMember) || calls != before {
		t.Fatal("resolved a nonmember", err)
	}
	for i, role := range roles {
		v, err := b.Access(ctx, p, r, role.PlayerID)
		if err != nil {
			t.Fatal(err)
		}
		var ticket lobby.Ticket
		if err = json.Unmarshal([]byte(v), &ticket); err != nil {
			t.Fatal(err)
		}
		claims, err := token.Verify(key, ticket.Token, "r", time.Now())
		if err != nil || claims.Account != role.AccountID || claims.Role != []token.Role{token.RoleHost, token.RoleMember}[i] || claims.Room != ticket.Room.ID || strings.Contains(p+r, ticket.Token) {
			t.Fatalf("wrong personal ticket or persisted secret: %v", err)
		}
	}
	swap = true
	if _, err = b.Access(ctx, p, r, roles[1].PlayerID); !errors.Is(err, ErrMember) {
		t.Fatal("account binding drift accepted", err)
	}
	swap = false
	commands.lost = true
	if err = b.End(ctx, p, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost relay ack: %v", err)
	}
	if _, err = b.Access(ctx, p, r, roles[0].PlayerID); err == nil {
		t.Fatal("closed run issued ticket")
	}
	if err = b.End(ctx, p, r); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Open(ctx, p); err == nil {
		t.Fatal("reopened closed relay room")
	}
}
