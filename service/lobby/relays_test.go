package lobby

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/service/relayload"
)

type fakeEtcd []*fetcd.KV

func (f fakeEtcd) GetWithPrefix(_ context.Context, prefix string) ([]*fetcd.KV, error) { return f, nil }

type readLoadFunc func(context.Context, []relayload.Ref) (map[relayload.Ref]int, error)

func (f readLoadFunc) Read(ctx context.Context, refs []relayload.Ref) (map[relayload.Ref]int, error) {
	return f(ctx, refs)
}

type failingEtcd struct{ err error }

func (e failingEtcd) GetWithPrefix(context.Context, string) ([]*fetcd.KV, error) { return nil, e.err }

func TestEtcdRelaysReadsTheRegistryAndSkipsBadEntries(t *testing.T) {
	one, two := relayload.Ref{Instance: "relay-1", Lease: 11}, relayload.Ref{Instance: "relay-2", Lease: 22}
	list := fakeEtcd{
		{Key: "/party/relays/relay-1", Lease: one.Lease, Value: `{"instance":"relay-1","tcp_addr":"r1:7100","rooms":42}`},
		{Key: "/party/relays/relay-2", Lease: two.Lease, Value: `{"instance":"relay-2","tcp_addr":"r2:7100","rooms":{"ignored":true}}`},
		{Key: "/party/relays/relay-3", Lease: 33, Value: `not json`},
		{Key: "/party/relays/relay-4", Lease: 44, Value: `{"instance":"relay-x"}`},
		{Key: "/party/relays/a.b", Lease: 55, Value: `{"instance":"a.b"}`},
		{Key: "outside", Lease: 66, Value: `{"instance":"outside"}`},
		{Key: "/party/relays/unleased", Value: `{"instance":"unleased"}`}, nil,
	}
	list = append(list, list[0])
	calls := 0
	directory := EtcdRelays{Prefix: "/party/relays/", Client: list, Loads: readLoadFunc(func(_ context.Context, refs []relayload.Ref) (map[relayload.Ref]int, error) {
		calls++
		if !slices.Equal(refs, []relayload.Ref{one, two}) {
			t.Fatalf("load refs = %v", refs)
		}
		return map[relayload.Ref]int{one: -1, two: 0, {Instance: "relay-1", Lease: 10}: 1, {Instance: "only-in-redis", Lease: 100}: 0}, nil
	})}
	ads, err := directory.Relays(t.Context())
	if err != nil || calls != 1 || len(ads) != 2 || ads[0].Instance != one.Instance || ads[0].RoomsKnown || ads[0].Rooms != 0 || ads[1].Instance != two.Instance || !ads[1].RoomsKnown || ads[1].Rooms != 0 {
		t.Fatalf("ads = %+v, calls = %d, err = %v", ads, calls, err)
	}
	data, err := json.Marshal(ads[1])
	if err != nil || strings.Contains(strings.ToLower(string(data)), `"rooms`) {
		t.Fatalf("load fields escaped into JSON: %s, %v", data, err)
	}
	failure := errors.New("etcd unavailable")
	directory.Client = failingEtcd{failure}
	if ads, err = directory.Relays(t.Context()); !errors.Is(err, failure) || len(ads) != 0 || calls != 1 {
		t.Fatalf("after directory failure: ads = %+v, calls = %d, err = %v", ads, calls, err)
	}
	if _, err := (EtcdRelays{}).Relays(t.Context()); err == nil {
		t.Fatal("an unconfigured etcd directory answered")
	}
}

func TestLoadReadFailureKeepsAllEligibleAdsUnknown(t *testing.T) {
	for _, wait := range []bool{false, true} {
		dir := EtcdRelays{Prefix: "/r/", Client: fakeEtcd{
			{Key: "/r/b", Lease: 2, Value: `{"instance":"b","tcp_addr":"b","rooms":0}`},
			{Key: "/r/a", Lease: 1, Value: `{"instance":"a","tcp_addr":"a","rooms":999}`},
		}, Loads: readLoadFunc(func(ctx context.Context, refs []relayload.Ref) (map[relayload.Ref]int, error) {
			if wait {
				select {
				case <-ctx.Done():
				case <-time.After(2 * time.Second):
					t.Fatal("optional load read has no deadline")
				}
			}
			return map[relayload.Ref]int{refs[0]: 0}, errors.New("Redis unavailable")
		})}
		ads, err := dir.Relays(t.Context())
		if err != nil || len(ads) != 2 || ads[0].RoomsKnown || ads[1].RoomsKnown {
			t.Fatalf("wait=%v: ads=%+v err=%v", wait, ads, err)
		}
		got, ok := (relaySnapshot{ads: ads}).pick(t.Context(), TransportTCP, "", "", "", nil)
		if !ok || got.Instance != "a" {
			t.Fatalf("wait=%v: pick=%+v", wait, got)
		}
	}
}

func TestLoadRankingIsDeterministic(t *testing.T) {
	for _, tc := range []struct {
		ak   bool
		a    int
		bk   bool
		b    int
		want string
	}{
		{false, 0, true, 9, "b"}, {true, 0, true, 9, "a"}, {true, 7, true, 3, "b"}, {true, 4, true, 4, "a"},
		{true, -1, true, 4, "b"}, {true, -1, false, 0, "a"}, {false, 99, false, 0, "a"},
	} {
		ads := []Relay{{Instance: "a", TCPAddr: "a", RoomsKnown: tc.ak, Rooms: tc.a}, {Instance: "b", TCPAddr: "b", RoomsKnown: tc.bk, Rooms: tc.b}}
		for range 2 {
			got, ok := (relaySnapshot{ads: ads}).pick(t.Context(), TransportTCP, "", "", "", nil)
			if !ok || got.Instance != tc.want {
				t.Fatalf("%+v => %+v", tc, got)
			}
			slices.Reverse(ads)
		}
	}
}

func TestOnlyNewPlacementsReadEligibleLoads(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		var kvs fakeEtcd
		for i, name := range []string{"a", "b", "c", "d", "e"} {
			ad := capable(name, "boot-"+name, "cards_v2", testDigest, 0)
			ad.ShortHeader = true
			if name != "a" {
				ad.WSAddr = "wss://" + name
			}
			if name == "b" {
				ad.DeliveryPolicies = nil
			}
			v, err := json.Marshal(ad)
			if err != nil {
				t.Fatal(err)
			}
			kvs = append(kvs, &fetcd.KV{Key: "/r/" + name, Lease: int64(i + 1), Value: string(v)})
		}
		var batches []string
		h.svc.cfg.Relays = EtcdRelays{Prefix: "/r/", Client: kvs, Loads: readLoadFunc(func(_ context.Context, refs []relayload.Ref) (map[relayload.Ref]int, error) {
			var names []string
			for _, ref := range refs {
				names = append(names, ref.Instance)
			}
			batches = append(batches, strings.Join(names, ""))
			return map[relayload.Ref]int{{Instance: "d", Lease: 4}: 3, {Instance: "e", Lease: 5}: 7}, nil
		})}
		x := h.create(t, "gt-host", CreateRequest{Transport: TransportWS})
		if x.RelayAddr != "wss://d" || !x.ShortHeader {
			t.Fatalf("ordinary ticket %+v", x)
		}
		if y, err := h.join("gt-host", x.Room.ID, JoinRequest{Transport: TransportWS}); err != nil || !y.ShortHeader {
			t.Fatalf("short check %+v %v", y, err)
		}
		x = h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable, Transport: TransportWS})
		r := h.room(t, x.Room.ID)
		if r.Relay.Instance != "d" || r.Relay.Rooms != 0 || r.Relay.RoomsKnown {
			t.Fatalf("persisted route %+v", r.Relay)
		}
		if _, err := h.join("gt-host", r.ID, JoinRequest{Delivery: DeliveryRecoverable}); err != nil {
			t.Fatal(err)
		}
		if v := h.svc.VerifyRelayConnection(t.Context(), verifySeat(r, "acc-host", true)); !v.OK {
			t.Fatal(v)
		}
		event := announcement(r, 1, "acc-host")
		h.report(t, event)
		event.Type, event.Reason, event.Seq = EventClosed, ReasonRouteLost, 2
		h.report(t, event)
		y, err := h.join("gt-host", r.ID, JoinRequest{Delivery: DeliveryRecoverable, Transport: TransportWS})
		if err != nil || y.RelayAddr != "wss://e" || y.Generation != 2 {
			t.Fatalf("takeover %+v %v", y, err)
		}
		if _, err := h.svc.CreateRoom(t.Context(), "gt-host", CreateRequest{Game: "party", Mode: "football", Delivery: DeliverySession, Transport: TransportWS}); !errors.Is(err, ErrNoRelay) {
			t.Fatalf("a load sample bypassed policy eligibility: %v", err)
		}
		if !slices.Equal(batches, []string{"bcde", "cde", "ce"}) {
			t.Fatalf("load batches=%v; expected only the two creates and one takeover", batches)
		}
	})
}
