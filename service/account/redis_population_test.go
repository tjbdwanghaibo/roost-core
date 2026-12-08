package account

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/storage/redis/redistest"
	"github.com/tjbdwanghaibo/roost-core/infra/storage/versionstore"
)

func populationFixture(t *testing.T) (RedisStores, *redisPopulation) {
	t.Helper()
	addr := isolatedRedisAddr()
	if addr == "" {
		t.Skip("needs isolated Redis")
	}
	client := newAccountTestRedis(t, addr)
	prefix := "{" + redistest.Prefix(t, addr, "population") + "}"
	stores, err := NewRedisStores(client, prefix, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return stores, stores.Population.(*redisPopulation)
}
func checkPopulation(t *testing.T, p *redisPopulation, game, mode string, reg int64, roles map[int32]int64, ids ...int32) PopulationCounts {
	t.Helper()
	c, err := p.ReadPopulation(context.Background(), game, ids, mode)
	if err != nil || c.RegisteredKnown != (reg >= 0) || (reg >= 0 && (c.Registered != reg || c.AsOfUnixMilli <= 0)) || !maps.Equal(c.Roles, roles) {
		t.Fatalf("%s %s: got %+v (%v), want registered %d roles %v", mode, game, c, err, reg, roles)
	}
	return c
}

type firstPopulationAllocations struct {
	AccountIDAllocator
	arrived chan struct{}
	release chan struct{}
}

func (a firstPopulationAllocations) NextAccountID(ctx context.Context) (int64, error) {
	id, err := a.AccountIDAllocator.NextAccountID(ctx)
	select {
	case a.arrived <- struct{}{}:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	select {
	case <-a.release:
		return id, err
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

func TestRedisPopulationFollowsWinningBindingsAndPublishedRoles(t *testing.T) {
	stores, p := populationFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// Simultaneous startup: exactly one certifies a fresh DB. Others consume that same baseline.
	const n = 4
	initResult := make(chan bool, n)
	errs := make(chan error, n)
	for range n {
		go func() { fresh, err := p.EnsurePopulationReady(ctx); initResult <- fresh; errs <- err }()
	}
	certified := 0
	for range n {
		if <-initResult {
			certified++
		}
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if certified != 1 {
		t.Fatalf("certified fresh %d times", certified)
	}
	slots := &faultySlots{Store: stores.Slots}
	ids := firstPopulationAllocations{stores.AccountIDs, make(chan struct{}, n), make(chan struct{})}
	s, _, _ := newService(t, func(c *Config) {
		c.Accounts, c.Identities, c.AccountIDs, c.Roles, c.Slots = stores.Accounts, stores.Identities, ids, stores.Roles, slots
		c.Servers, c.Names = stores.Servers, stores.Names
		c.Games = []GameSpec{{Name: "main"}, {Name: "other"}}
	})
	upsertOpen(t, s, 2)
	zeros := map[int32]int64{1: 0, 2: 0}
	checkPopulation(t, p, "main", "live", 0, zeros, 1, 2)
	checkPopulation(t, p, "main", "periodic", -1, nil, 1, 2)
	// Force all first-login contenders past allocation before any can bind its candidate.
	accounts := make(chan Account, n)
	ident := Identity{Channel: "test", OpenID: "same", Credential: "good", Game: "main"}
	for range n {
		go func() { a, e := s.Login(ctx, ident); accounts <- a; errs <- e }()
	}
	for range n {
		select {
		case <-ids.arrived:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(ids.release)
	var account Account
	for range n {
		a := <-accounts
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
		if account.ID != "" && a.ID != account.ID {
			t.Fatal("loser was published")
		}
		account = a
	}
	s.cfg.AccountIDs = stores.AccountIDs
	checkPopulation(t, p, "main", "live", 1, zeros, 1, 2)
	checkPopulation(t, p, "other", "live", 0, zeros, 1, 2)
	ident.Game = "other"
	if _, e := s.Login(ctx, ident); e != nil {
		t.Fatal(e)
	}
	checkPopulation(t, p, "other", "live", 1, zeros, 1, 2)
	if _, e := s.SetIdentityBanned(ctx, account.ID, true, "test"); e != nil {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "live", 1, zeros, 1, 2)
	if _, e := s.SetIdentityBanned(ctx, account.ID, false, "test"); e != nil {
		t.Fatal(e)
	}
	// Fail between creating a role record and publishing its slot. The pending role is not selectable.
	s.cfg.Names = &failOnceNameCommit{Directory: stores.Names}
	if _, e := s.CreateRole(ctx, account.ID, 1, "First"); e == nil {
		t.Fatal("pending fixture failed")
	}
	checkPopulation(t, p, "main", "live", 1, zeros, 1, 2)
	s.cfg.Names = stores.Names
	roles := make(chan Role, n)
	for range n {
		go func() { r, e := s.CreateRole(ctx, account.ID, 1, "First"); roles <- r; errs <- e }()
	}
	var role Role
	for range n {
		r := <-roles
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
		if role.PlayerID != 0 && role.PlayerID != r.PlayerID {
			t.Fatal("multiple roles published")
		}
		role = r
	}
	home := map[int32]int64{1: 1, 2: 0}
	away := map[int32]int64{1: 0, 2: 1}
	checkPopulation(t, p, "main", "live", 1, home, 1, 2)
	snap, e := p.RefreshPopulation(ctx, "main", []int32{1})
	if e != nil {
		t.Fatal(e)
	}
	before := checkPopulation(t, p, "main", "periodic", 1, map[int32]int64{1: 1}, 1, 2)
	if snap.AsOfUnixMilli != before.AsOfUnixMilli {
		t.Fatal("snapshot retimestamped")
	}
	mustBegin(t, s, role.PlayerID, transferTo("move", 1, 2, 0))
	checkPopulation(t, p, "main", "live", 1, home, 1, 2)
	flights, e := s.ListRoleTransfers(ctx, 1)
	if e != nil || len(flights) != 1 {
		t.Fatalf("transfer index: %+v %v", flights, e)
	}
	slots.failUpdate.Store(true)
	slots.failDelete.Store(true)
	if _, e := s.CommitRoleTransfer(ctx, role.PlayerID, "move"); !errors.Is(e, errInjected) {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "live", 1, away, 1, 2)
	flights, e = s.ListRoleTransfers(ctx, 1)
	if e != nil || len(flights) != 0 {
		t.Fatalf("transfer index after commit: %+v %v", flights, e)
	}
	checkPopulation(t, p, "main", "periodic", 1, map[int32]int64{1: 1}, 1, 2)
	// Damage one derived set. Rebuild while old source + uncleared destination slots BOTH exist.
	if _, e = p.client.Del(ctx, p.roles(2)+":m"); e != nil {
		t.Fatal(e)
	}
	for range 2 {
		if e := p.RebuildPopulation(ctx); e != nil {
			t.Fatal(e)
		}
		checkPopulation(t, p, "main", "live", 1, away, 1, 2)
		checkPopulation(t, p, "main", "periodic", -1, nil, 1, 2)
	}
	slots.failUpdate.Store(false)
	slots.failDelete.Store(false)
	mustCommit(t, s, role.PlayerID, "move")
	mustCommit(t, s, role.PlayerID, "move")
	checkPopulation(t, p, "main", "live", 1, away, 1, 2)
	if _, e = p.RefreshPopulation(ctx, "main", []int32{2}); e != nil {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "periodic", 1, map[int32]int64{2: 1}, 1, 2)
	checkPopulation(t, p, "other", "periodic", -1, nil, 1, 2)
}

// Drop only the reply after Redis has executed a joined authority write. The versionstore
// must settle by its original write token, not retry an already-applied count increment.
type losePopulationReply struct {
	versionstore.RedisClient
	target string
	lost   bool
}

func (c *losePopulationReply) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	out, err := c.RedisClient.Eval(ctx, script, keys, args...)
	if err == nil && !c.lost && len(keys) > 2 && keys[1] == c.target {
		c.lost = true
		return nil, errors.New("injected lost reply after population CAS")
	}
	return out, err
}
func TestRedisPopulationLostReplyAndWrongTypePreflight(t *testing.T) {
	stores, p := populationFixture(t)
	ctx := context.Background()
	if _, e := p.EnsurePopulationReady(ctx); e != nil {
		t.Fatal(e)
	}
	role := Role{PlayerID: 991, AccountID: "11", ServerID: 2, CreationID: "plan"}
	slot := Slot{PlayerID: 991, AccountID: "11", ServerID: 2, Creation: RoleCreation{ID: "plan"}}
	if _, e := p.client.Eval(ctx, "return redis.call('SET',KEYS[1],'broken')", []string{p.roles(2) + ":m"}); e != nil {
		t.Fatal(e)
	}
	if _, _, e := stores.Roles.Create(ctx, 991, role); e == nil {
		t.Fatal("corrupt index should refuse the whole write")
	}
	if _, found, e := stores.Roles.Get(ctx, 991); e != nil || found {
		t.Fatalf("role was partially written: found=%v err=%v", found, e)
	}
	if _, e := p.client.Del(ctx, p.roles(2)+":m"); e != nil {
		t.Fatal(e)
	}
	if _, _, e := stores.Roles.Create(ctx, 991, role); e != nil {
		t.Fatal(e)
	}
	c := &losePopulationReply{RedisClient: p.client, target: p.prefix + ":slot:11@2"}
	other, e := NewRedisStores(c, p.prefix, time.Minute)
	if e != nil {
		t.Fatal(e)
	}
	if _, created, e := other.Slots.Create(ctx, "11@2", slot); e != nil || !created || !c.lost {
		t.Fatalf("lost reply settlement: created=%v lost=%v err=%v", created, c.lost, e)
	}
	if _, created, e := other.Slots.Create(ctx, "11@2", slot); e != nil || created {
		t.Fatalf("duplicate slot: created=%v err=%v", created, e)
	}
	checkPopulation(t, p, "main", "live", 0, map[int32]int64{2: 1}, 2)
}

func TestRedisPopulationLegacyFenceAndPrecision(t *testing.T) {
	stores, p := populationFixture(t)
	ctx := context.Background()
	r := Role{PlayerID: 1<<54 + 1, CreationID: "plan", AccountID: "99", ServerID: 1, BindEpoch: 1<<54 + 1}
	if _, _, e := stores.Roles.Create(ctx, r.PlayerID, r); e != nil {
		t.Fatal(e)
	}
	if _, e := p.EnsurePopulationReady(ctx); !errors.Is(e, ErrPopulationUninitialized) {
		t.Fatalf("accepted existing data: %v", e)
	}
	checkPopulation(t, p, "main", "live", -1, nil, 1)
	if _, e := p.RefreshPopulation(ctx, "main", []int32{1}); !errors.Is(e, ErrPopulationUninitialized) {
		t.Fatal(e)
	}
	// Explicit wrong epoch, differing by one ABOVE Lua's safe integer range; no accidental join.
	key := "99@1"
	slot := Slot{AccountID: "99", ServerID: 1, PlayerID: r.PlayerID, Creation: RoleCreation{ID: "plan"}, BindEpoch: r.BindEpoch - 1}
	if _, _, e := stores.Slots.Create(ctx, key, slot); e != nil {
		t.Fatal(e)
	}
	if e := p.RebuildPopulation(ctx); e != nil {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "live", 0, map[int32]int64{1: 0}, 1)
	control := []string{p.fence(), p.ready()}
	if _, e := p.client.Eval(ctx, rebuildStart, control, "repair-1", rebuildLeaseMS); e != nil {
		t.Fatal(e)
	}
	fix := func(s Slot, _ bool) (Slot, bool, error) { s.BindEpoch = r.BindEpoch; return s, true, nil }
	if _, _, e := stores.Slots.Update(ctx, key, fix); e == nil {
		t.Fatal("projection changed under repair fence")
	}
	if _, _, e := stores.Roles.Update(ctx, r.PlayerID, func(r Role, _ bool) (Role, bool, error) { r.Name = "allowed"; return r, true, nil }); e != nil {
		t.Fatal(e)
	}
	// Simulate lease replacement; the expired worker cannot clear new data or publish partial results.
	if _, e := p.client.Eval(ctx, "return redis.call('SET',KEYS[1],ARGV[1],'PX',60000)", []string{p.fence()}, "repair-2"); e != nil {
		t.Fatal(e)
	}
	if _, e := p.client.Eval(ctx, rebuildDrop, []string{p.fence(), p.roles(1) + ":l"}, "repair-1"); e == nil {
		t.Fatal("obsolete cleanup ran")
	}
	if _, e := p.client.Eval(ctx, rebuildEnd, control, "repair-1", "publish"); e == nil {
		t.Fatal("obsolete repair published")
	}
	checkPopulation(t, p, "main", "live", -1, nil, 1)
	if _, e := p.client.Eval(ctx, rebuildEnd, control, "repair-2", "abort"); e != nil {
		t.Fatal(e)
	}
	if _, _, e := stores.Slots.Update(ctx, key, fix); e != nil {
		t.Fatal(e)
	}
	if e := p.RebuildPopulation(ctx); e != nil {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "live", 0, map[int32]int64{1: 1}, 1)
	// Deletion and recreation with a stale held version do not lose/duplicate the matched tuple.
	now, _, e := stores.Slots.Get(ctx, key)
	if e != nil {
		t.Fatal(e)
	}
	if e = stores.Slots.Delete(ctx, key, versionstore.Versioned[Slot]{Version: now.Version + 1}); !errors.Is(e, versionstore.ErrVersionMismatch) {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "live", 0, map[int32]int64{1: 1}, 1)
	if e = stores.Slots.Delete(ctx, key, now); e != nil {
		t.Fatal(e)
	}
	checkPopulation(t, p, "main", "live", 0, map[int32]int64{1: 0}, 1)
}
