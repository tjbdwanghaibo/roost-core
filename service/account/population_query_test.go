package account

import (
	"context"
	"errors"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"slices"
	"testing"
	"time"
)

type queryTestCounts struct {
	periodic, live PopulationCounts
	err            error
}

func (c *queryTestCounts) ReadPopulation(_ context.Context, _ string, _ []int32, mode string) (PopulationCounts, error) {
	if mode == "live" {
		return c.live, c.err
	}
	return c.periodic, c.err
}
func (c *queryTestCounts) RefreshPopulation(_ context.Context, _ string, _ []int32) (PopulationCounts, error) {
	c.periodic = c.live
	return c.live, c.err
}

type queryOnlineFunc func(context.Context, int32, string) (int, bool, error)

func (f queryOnlineFunc) ReadOnline(ctx context.Context, sid int32, owner string) (int, bool, error) {
	return f(ctx, sid, owner)
}

func TestPopulationQuerySeparatesModesAndDimensions(t *testing.T) {
	ctx := context.Background()
	backend := new(queryTestCounts)
	const owner = "aabbccddeeff00112233445566778899"
	reads := 0
	s, clock, _ := newService(t, func(cfg *Config) {
		cfg.Population = backend
		cfg.LiveOnline = queryOnlineFunc(func(_ context.Context, sid int32, id string) (int, bool, error) {
			reads++
			if sid != 4 || id != owner {
				return 0, false, errors.New("unexpected owner")
			}
			return 0, true, nil
		})
	})
	now := clock.Now().UnixMilli()
	backend.live = PopulationCounts{Registered: 29, RegisteredKnown: true, Roles: map[int32]int64{2: 3, 4: 0}, AsOfUnixMilli: now}
	backend.periodic = PopulationCounts{Registered: 17, RegisteredKnown: true, Roles: map[int32]int64{2: 2, 4: 0}, AsOfUnixMilli: now - 1000}
	if err := s.ReportServerPresence(ctx, ServerPresence{ServerID: 4, Owner: owner, Addr: "h:42", Load: 8, LoadKnown: true, SampledAtUnixMilli: now - 500}, 600); err != nil {
		t.Fatal(err)
	}
	b := &loopbackBus{handlers: map[string]bus.RpcHandlerFunc{}}
	if err := RegisterHandlers(b, s); err != nil {
		t.Fatal(err)
	}
	client, err := NewBusClient(b, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	query := func(mode string) PopulationView {
		t.Helper()
		v, e := client.QueryPopulation(ctx, "main", []int32{4, 2, 4, 8}, []int32{4, 4, 7}, mode)
		if e != nil {
			t.Fatal(e)
		}
		return v
	}
	v := query("periodic")
	if reads != 0 || !v.RegisteredKnown || v.Registered != 17 || v.Mode != "periodic" || len(v.BoundRoles) != 3 || v.BoundRoles[0].Count != 2 || !v.BoundRoles[1].Known || v.BoundRoles[2].Known || len(v.Online) != 2 || v.Online[0] != (SIDCount{4, 8, true, now - 500}) || v.Online[1].Known {
		t.Fatalf("periodic = %+v", v)
	}
	v = query("live")
	if reads != 1 || v.Registered != 29 || v.BoundRoles[0].Count != 3 || !v.Online[0].Known || v.Online[0].Count != 0 || v.Online[0].AsOfUnixMilli != now || v.Online[1].Known {
		t.Fatalf("live = %+v", v)
	}
	clock.advance(2 * time.Minute)
	v = query("periodic")
	if v.RegisteredKnown || v.BoundRoles[0].Known {
		t.Fatalf("stale snapshot advertised as fresh: %+v", v)
	}
	backend.err = errors.New("stats offline")
	v = query("live")
	if v.RegisteredKnown || v.BoundRoles[1].Known || !v.Online[0].Known {
		t.Fatalf("failed registration source masked healthy runtime: %+v", v)
	}
	for _, m := range []string{"", "cached", "instant"} {
		if _, e := s.QueryPopulation(ctx, "main", nil, nil, m); e == nil {
			t.Fatalf("accepted mode %q", m)
		}
	}
	for _, ids := range [][]int32{{-2}, make([]int32, MaxServers+1)} {
		if _, e := s.QueryPopulation(ctx, "main", ids, nil, "live"); e == nil {
			t.Fatal("bad batch accepted")
		}
	}
	if _, e := s.QueryPopulation(ctx, "another-game", nil, nil, "live"); !errors.Is(e, ErrGameInvalid) {
		t.Fatalf("unknown game: %v", e)
	}
}

func TestLivePopulationFencesReplacedResponder(t *testing.T) {
	ctx := context.Background()
	const old = "11111111111111111111111111111111"
	const next = "22222222222222222222222222222222"
	s, _, _ := newService(t)
	p := ServerPresence{ServerID: 3, Owner: old, Addr: "old:1234", LoadKnown: true, Load: 99}
	if e := s.ReportServerPresence(ctx, p, 30); e != nil {
		t.Fatal(e)
	}
	s.cfg.LiveOnline = queryOnlineFunc(func(c context.Context, id int32, owner string) (int, bool, error) {
		if owner != old {
			return 0, false, errors.New("wrong incarnation")
		}
		if e := s.WithdrawOwnedServerPresence(c, id, old); e != nil {
			return 0, false, e
		}
		p.Owner = next
		p.Addr = "new:1234"
		return 7, true, s.ReportServerPresence(c, p, 30)
	})
	v, e := s.QueryPopulation(ctx, "main", nil, []int32{3}, "live")
	if e != nil || len(v.Online) != 1 || v.Online[0].Known {
		t.Fatalf("returned old owner's sample: %+v %v", v, e)
	}
}

func TestPersistentOperatorTagsAreExplicitAndOwned(t *testing.T) {
	s, _, _ := newService(t)
	ctx := context.Background()
	set := func(tags []string) (GameServer, error) {
		return s.UpsertServer(ctx, GameServer{ID: 1, Name: "one", OperatorTags: tags})
	}
	tags := []string{"north", "featured"}
	view, e := set(tags)
	if e != nil {
		t.Fatal(e)
	}
	tags[0] = "mutated"
	view.OperatorTags[1] = "changed"
	view, e = set(nil)
	if e != nil || !slices.Equal(view.OperatorTags, []string{"north", "featured"}) {
		t.Fatalf("implicit update lost durable labels: %+v %v", view, e)
	}
	if _, e := set([]string{"x", "x"}); !errors.Is(e, ErrServerInvalid) {
		t.Fatalf("duplicate: %v", e)
	}
	view, e = set([]string{})
	if e != nil || len(view.OperatorTags) != 0 {
		t.Fatalf("explicit clear: %+v %v", view, e)
	}
}
