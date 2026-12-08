//go:build integration

package account

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	baseclock "github.com/tjbdwanghaibo/roost-core/infra/base/clock"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/infra/network/etcd/driver"
)

// Absolute seconds for 00:00 Asia/Shanghai, not UTC midnight or the daily reset.
const (
	shanghaiNov5 int64 = 1699113600 // 2023-11-04T16:00:00Z
	shanghaiNov6 int64 = 1699200000 // 2023-11-05T16:00:00Z
	openTestNow  int64 = 1699376400 // 2023-11-08 01:00:00 Asia/Shanghai
	openPrefix         = "/tenant/directory/"
)

func openTimeEtcdService(t *testing.T, client fetcd.IEtcd) *Service {
	t.Helper()
	_, _, cfg := newService(t)
	loc, err := baseclock.LoadTimezone("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ServerOpenLocation = loc
	cfg.SystemNow = func() time.Time { return time.Unix(openTestNow, 0) }
	cfg.Now = func() time.Time { return cfg.SystemNow().Add(48 * time.Hour) }
	cfg.Servers, err = NewEtcdServers(client, openPrefix)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Inspect the actual versionstore payload under each decimal SID key. The isolated node
// contains nothing else: SID 0 is the sole index and there is no auxiliary timestamp key.
func checkOpenTimeDirectory(t *testing.T, ctx context.Context, s *Service, client fetcd.IEtcd, days ...int64) []GameServer {
	t.Helper()
	kvs, err := client.GetWithPrefix(ctx, "/")
	if err != nil || len(kvs) != len(days)+1 {
		t.Fatalf("raw key set: got %d, want index and %d cards: %v", len(kvs), len(days), err)
	}
	ids := make([]int32, len(days))
	for i := range ids {
		ids[i] = int32(i + 1)
	}
	for _, kv := range kvs {
		_, payload, ok := strings.Cut(kv.Value, "\n")
		if !ok || kv.Lease != 0 {
			t.Fatalf("%s: expected persistent directory envelope, lease=%d, framed=%v", kv.Key, kv.Lease, ok)
		}
		var card struct {
			ID     int32           `json:"id"`
			Opened json.RawMessage `json:"first_opened_at_unix"`
			Listed []int32         `json:"listed"`
		}
		if err := json.Unmarshal([]byte(payload), &card); err != nil {
			t.Fatalf("%s JSON: %v", kv.Key, err)
		}
		if card.ID < 0 || int(card.ID) > len(days) || kv.Key != fmt.Sprintf("%s%d", openPrefix, card.ID) {
			t.Fatalf("unexpected key %q or card id %d", kv.Key, card.ID)
		}
		if card.ID == 0 {
			if !slices.Equal(card.Listed, ids) || card.Opened != nil {
				t.Fatalf("index must list %v with no open-time field: %s", ids, payload)
			}
			continue
		}
		want := "" // Missing, not 0 or null, on an unknown card.
		if stamp := days[card.ID-1]; stamp != 0 {
			want = strconv.FormatInt(stamp, 10)
		}
		if string(card.Opened) != want || len(card.Listed) != 0 {
			t.Fatalf("%s: open-time JSON=%q want %q, listed=%v", kv.Key, card.Opened, want, card.Listed)
		}
	}
	cards, err := s.ListServers(ctx)
	if err != nil || len(cards) != len(days) {
		t.Fatalf("ListServers: %+v %v, want %d cards", cards, err, len(days))
	}
	for i, id := range ids {
		got, err := s.GetServer(ctx, id)
		if err != nil || got.ID != id || got.FirstOpenedAtUnix != days[i] || !reflect.DeepEqual(cards[i], got) {
			t.Fatalf("SID %d: Get=%+v (%v), List=%+v; want open day %d", id, got, err, cards[i], days[i])
		}
	}
	return cards
}

func TestRealEtcdServerFirstOpenDayLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	start := directoryEtcdNode(t)
	client, stop := start()
	s := openTimeEtcdService(t, client)
	upsert := func(card GameServer) GameServer {
		t.Helper()
		got, err := s.UpsertServer(ctx, card)
		if err != nil {
			t.Fatalf("upsert SID %d: %v", card.ID, err)
		}
		return got
	}
	// The future instant is still today locally and behind the business clock. Reject it
	// BEFORE flooring to midnight or touching the index.
	for _, invalid := range []int64{-1, openTestNow + 1} {
		if _, err := s.UpsertServer(ctx, GameServer{ID: 99, FirstOpenedAtUnix: invalid}); !errors.Is(err, ErrServerInvalid) {
			t.Fatalf("input %d: want ErrServerInvalid, got %v", invalid, err)
		}
	}
	if kvs, err := client.GetWithPrefix(ctx, "/"); err != nil || len(kvs) != 0 {
		t.Fatalf("invalid input created directory keys: %v %v", kvs, err)
	}
	// 00:05 in Shanghai still belongs to the PREVIOUS UTC date.
	upsert(GameServer{ID: 1, FirstOpenedAtUnix: shanghaiNov5 + 5*60})
	upsert(GameServer{ID: 2, FirstOpenedAtUnix: shanghaiNov6 + 11*3600})
	// Pre-feature JSON: a past updated_at_unix is not evidence of the opening date.
	const oldCard = "1|legacy-card\n" + `{"id":3,"name":"old","status":"open","updated_at_unix":1680000000}`
	if err := client.Put(ctx, openPrefix+"3", oldCard); err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetServer(ctx, 3); err != nil || got.FirstOpenedAtUnix != 0 {
		t.Fatalf("legacy read: %+v %v", got, err)
	}
	upsert(GameServer{ID: 3, Name: "legacy-renamed", Status: ServerMaintenance})
	if got := upsert(GameServer{ID: 4}); got.Status != ServerOpen || got.FirstOpenedAtUnix != 0 {
		t.Fatalf("implicit open is not a timestamp: %+v", got)
	}
	check := func() []GameServer {
		t.Helper()
		return checkOpenTimeDirectory(t, ctx, s, client, shanghaiNov5, shanghaiNov6, 0, 0)
	}
	check()
	if got := upsert(GameServer{ID: 1, Status: ServerMaintenance}); got.Status != ServerMaintenance || got.FirstOpenedAtUnix != shanghaiNov5 {
		t.Fatalf("maintenance changed the opening day: %+v", got)
	}
	check()
	// Another instant on the same Shanghai date (now the NEXT UTC date relative to the first input).
	if got := upsert(GameServer{ID: 1, FirstOpenedAtUnix: shanghaiNov5 + 23*3600}); got.FirstOpenedAtUnix != shanghaiNov5 {
		t.Fatalf("same-day replay: %+v", got)
	}
	mustMerge(t, s, 1, 2)
	before := check()
	if before[0].MergedInto != 2 || before[0].Status != ServerClosed || !slices.Equal(before[1].MergedFrom, []int32{1}) {
		t.Fatalf("merge did not take effect: %+v", before[:2])
	}
	stop()
	client, _ = start() // Same data directory, new etcd process, client and account service.
	s = openTimeEtcdService(t, client)
	if after := check(); !reflect.DeepEqual(after, before) {
		t.Fatalf("directory changed across process restart: before=%+v after=%+v", before, after)
	}
	if _, err := s.UnmergeServer(ctx, 1, "rollback"); err != nil {
		t.Fatal(err)
	}
	after := check()
	if after[0].MergedInto != 0 || after[0].Status != ServerClosed || len(after[1].MergedFrom) != 0 {
		t.Fatalf("unmerge did not take effect: %+v", after[:2])
	}
	// Explicit backfill on the old card is allowed, including exactly the system instant.
	upsert(GameServer{ID: 3, FirstOpenedAtUnix: openTestNow})
	checkOpenTimeDirectory(t, ctx, s, client, shanghaiNov5, shanghaiNov6, 1699372800, 0)
}

// Hold only the card's first writes at the etcd transaction boundary, after both
// services have read the unclaimed card. Reads, comparisons and commits use real etcd.
type openDayRaceClient struct {
	fetcd.IEtcd
	arrived *atomic.Int32
	release chan struct{}
}

func (c openDayRaceClient) Txn(ctx context.Context, cmp fetcd.Cmp, yes, no []fetcd.Op) (*fetcd.TxnResponse, error) {
	if cmp.Key == openPrefix+"1" {
		if c.arrived.Add(1) == 2 {
			close(c.release)
		}
		select {
		case <-c.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return c.IEtcd.Txn(ctx, cmp, yes, no)
}

func TestRealEtcdServerFirstOpenDayConcurrentClaim(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, _ := directoryEtcdNode(t)()
	reader := openTimeEtcdService(t, client)
	if _, err := reader.UpsertServer(ctx, GameServer{ID: 1}); err != nil {
		t.Fatal(err)
	}
	other, err := driver.NewClient(fetcd.DefaultConfig(client.Raw().Endpoints()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	arrived, release := new(atomic.Int32), make(chan struct{})
	type result struct {
		day int64
		got GameServer
		err error
	}
	results := make(chan result, 2)
	for i, conn := range []fetcd.IEtcd{client, other} {
		s := openTimeEtcdService(t, openDayRaceClient{conn, arrived, release})
		day := []int64{shanghaiNov5, shanghaiNov6}[i]
		go func() {
			got, err := s.UpsertServer(ctx, GameServer{ID: 1, FirstOpenedAtUnix: day + 30*60})
			results <- result{day, got, err}
		}()
	}
	var winner int64
	var refused int
	for range 2 {
		r := <-results
		switch {
		case r.err == nil:
			if winner != 0 || r.got.FirstOpenedAtUnix != r.day {
				t.Fatalf("duplicate success or wrong day: winner=%d result=%+v", winner, r)
			}
			winner = r.day
		case errors.Is(r.err, ErrServerInvalid):
			refused++
		default:
			t.Fatalf("claim for %d: %v", r.day, r.err)
		}
	}
	if winner == 0 || refused != 1 {
		t.Fatalf("want one winner and one ErrServerInvalid: winner=%d refusals=%d", winner, refused)
	}
	checkOpenTimeDirectory(t, ctx, reader, client, winner)
	if kv, err := client.Get(ctx, openPrefix+"1"); err != nil || kv == nil || kv.Version != 2 {
		t.Fatalf("expected just the unknown card and winning CAS (2 writes): %+v %v", kv, err)
	}
}
