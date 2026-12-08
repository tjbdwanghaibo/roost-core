package account

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	businessclock "github.com/tjbdwanghaibo/roost-core/infra/base/clock"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
)

func openedStamp(t *testing.T, rfc3339 string) int64 {
	t.Helper()
	v, err := time.Parse(time.RFC3339, rfc3339)
	if err != nil {
		t.Fatal(err)
	}
	return v.Unix()
}

func TestServerOpeningUsesTheBusinessZonesCivilMidnight(t *testing.T) {
	for _, tc := range []struct{ zone, actual, want string }{
		{"", "2026-06-03T15:30:00+08:00", "2026-06-03T00:00:00Z"},
		{"Asia/Shanghai", "2026-06-02T17:30:00Z", "2026-06-02T16:00:00Z"}, // 当地次日 01:30，即使玩法凌晨 05:00 重置仍属当地新一天。
		{"Asia/Shanghai", "2026-06-03T15:30:00+08:00", "2026-06-02T16:00:00Z"},
		{"America/New_York", "2024-03-10T13:00:00-04:00", "2024-03-10T05:00:00Z"}, // 春季跳表，同一天的午后与零点 UTC 偏移不同。
		{"America/Havana", "2024-11-03T13:00:00-05:00", "2024-11-03T04:00:00Z"},   // 两个零点取第一个。
		{"America/Sao_Paulo", "2018-11-04T12:00:00-02:00", ""},                    // 跳过零点，不能写个近似值。
	} {
		t.Run(tc.zone+"/"+tc.actual, func(t *testing.T) {
			var loc *time.Location
			var err error
			if tc.zone != "" {
				loc, err = businessclock.LoadTimezone(tc.zone)
				if err != nil {
					t.Fatal(err)
				}
			}
			actual := openedStamp(t, tc.actual)
			got, e := serverOpenMidnight(actual, actual, loc)
			if tc.want == "" {
				if !errors.Is(e, ErrServerInvalid) {
					t.Fatalf("missing midnight: got %d, %v", got, e)
				}
				return
			}
			want := openedStamp(t, tc.want)
			if e != nil || got != want {
				t.Fatalf("got %s, %v; want %s", time.Unix(got, 0).UTC(), e, tc.want)
			}
		})
	}
}

func TestServerOpeningIsExplicitAndStableAcrossDirectoryRPC(t *testing.T) {
	ctx := t.Context()
	sys := time.Unix(openedStamp(t, "2026-06-03T15:30:00+08:00"), 0)
	cal, err := businessclock.ParseCalendar("Asia/Shanghai", "05:00")
	if err != nil {
		t.Fatal(err)
	}
	s, _, cfg := newService(t, func(c *Config) {
		c.ServerOpenLocation = cal.Location()
		c.SystemNow = func() time.Time { return sys }
		c.Now = func() time.Time { return sys.Add(72 * time.Hour) }
	})
	b := &loopbackBus{handlers: map[string]bus.RpcHandlerFunc{}}
	if err := RegisterHandlers(b, s); err != nil {
		t.Fatal(err)
	}
	remote, err := NewBusClient(b, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []int64{-1, sys.Add(time.Second).Unix(), 1} {
		if _, err := s.UpsertServer(ctx, GameServer{ID: 99, FirstOpenedAtUnix: bad}); !errors.Is(err, ErrServerInvalid) {
			t.Fatalf("invalid %d: %v", bad, err)
		}
	}
	if slices.Contains(serverIndex(t, cfg), int32(99)) {
		t.Fatal("invalid opening left an indexed SID")
	}
	old, err := remote.GetServer(ctx, 1)
	if err != nil || old.FirstOpenedAtUnix != 0 {
		t.Fatalf("default open invented a date: %+v %v", old, err)
	}
	card := GameServer{ID: 1, Name: "一服", Status: ServerMaintenance, FirstOpenedAtUnix: sys.Unix()}
	want := openedStamp(t, "2026-06-03T00:00:00+08:00")
	for _, v := range []int64{sys.Unix(), openedStamp(t, "2026-06-02T17:30:00Z"), 0} {
		card.FirstOpenedAtUnix = v
		out, err := s.UpsertServer(ctx, card)
		if err != nil || out.FirstOpenedAtUnix != want || out.Status != ServerMaintenance {
			t.Fatalf("upsert %+v %v", out, err)
		}
	}
	before, _, err := cfg.Servers.Get(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	card.FirstOpenedAtUnix = openedStamp(t, "2026-06-02T09:00:00+08:00")
	card.Name = "bad rename"
	if _, err := s.UpsertServer(ctx, card); !errors.Is(err, ErrServerInvalid) {
		t.Fatalf("cross-day overwrite = %v", err)
	}
	after, _, err := cfg.Servers.Get(ctx, 1)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("rejected update changed card/version: %+v -> %+v, %v", before, after, err)
	}
	list, err := remote.ListServers(ctx)
	if err != nil || len(list) != 1 || list[0].FirstOpenedAtUnix != want {
		t.Fatalf("bus list %+v %v", list, err)
	}
	got, err := remote.GetServer(ctx, 1)
	if err != nil || got.FirstOpenedAtUnix != want {
		t.Fatalf("bus get %+v %v", got, err)
	}
}
