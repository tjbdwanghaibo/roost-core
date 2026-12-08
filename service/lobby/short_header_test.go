package lobby

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func checkShortTicket(t *testing.T, ticket Ticket, want bool) {
	t.Helper()
	data, err := json.Marshal(ticket)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	value, present := fields["short_header"]
	if ticket.ShortHeader != want || present != want || (present && string(value) != "true") {
		t.Fatalf("short_header = %s (present: %t), want present and true only when %t", value, present, want)
	}
}

type unavailableShortDirectory struct{ calls int }

func (d *unavailableShortDirectory) Relays(context.Context) ([]Relay, error) {
	d.calls++
	return nil, errors.New("directory unavailable")
}

func TestShortHeaderOrdinaryTicketFollowsSelectedLiveProcess(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		picked := Relay{Instance: "relay-1", BootID: "boot-1", ShortHeader: true, TCPAddr: "one:7100", WSAddr: "wss://one/relay", Rooms: 2, RoomsKnown: true}
		other := Relay{Instance: "relay-2", BootID: "boot-2", ShortHeader: true, TCPAddr: "two:7100", WSAddr: "wss://two/relay", Rooms: 9, RoomsKnown: true}
		h.svc.cfg.Relays = fakeRelays{other, picked}
		host := h.create(t, "gt-host", CreateRequest{Password: "room-password"})
		checkShortTicket(t, host, true)
		if host.RelayAddr != picked.TCPAddr || verifyToken(t, host, picked.Instance).Delivery != "" {
			t.Fatal("short-header hint changed the selected route or the ordinary token")
		}
		if _, err := h.join("gt-alice", host.Room.ID, JoinRequest{}); !errors.Is(err, ErrWrongPassword) {
			t.Fatalf("short header bypassed the room password: %v", err)
		}
		if reply := h.svc.VerifyRelayConnection(t.Context(), RelayVerifyRequest{Room: host.Room.ID, Relay: other.Instance, Account: host.Room.Host}); reply.OK || reply.Reason != VerifyWrongRelay {
			t.Fatalf("another capable relay passed admission: %+v", reply)
		}
		if reply := h.svc.VerifyRelayConnection(t.Context(), RelayVerifyRequest{Room: host.Room.ID, Relay: picked.Instance, Account: "acc-alice"}); reply.OK || reply.Reason != VerifyNotMember {
			t.Fatalf("advertisement granted a seat: %+v", reply)
		}
		restarted, disabled, moved := picked, picked, picked
		restarted.BootID, disabled.ShortHeader, moved.WSAddr = "boot-3", false, "wss://moved/relay"
		legacy := Relay{Instance: picked.Instance, TCPAddr: picked.TCPAddr, WSAddr: picked.WSAddr}
		for _, tc := range []struct {
			name      string
			directory RelayDirectory
			want      bool
		}{
			{"same process", fakeRelays{picked}, true}, {"other instance", fakeRelays{other}, false},
			{"capability off", fakeRelays{other, disabled}, false}, {"same addr new boot", fakeRelays{restarted}, false},
			{"legacy restart", fakeRelays{legacy}, false}, {"addr changed", fakeRelays{moved}, false},
			{"lease expired", fakeRelays{}, false}, {"discovery error", &unavailableShortDirectory{}, false},
			{"same lease owner readvertised", fakeRelays{picked}, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h.svc.cfg.Relays = tc.directory
				ticket, err := h.join("gt-alice", host.Room.ID, JoinRequest{Transport: TransportWS, Password: "room-password"})
				if err != nil {
					t.Fatal(err)
				}
				checkShortTicket(t, ticket, tc.want)
				if ticket.RelayAddr != picked.WSAddr || verifyToken(t, ticket, picked.Instance).Delivery != "" {
					t.Fatal("ordinary join changed route or token profile")
				}
			})
		}
	})
}

func TestShortHeaderNoRetroactiveUpgrade(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		// 旧广告与旧房记录都没有 short_header；其他实例支持不能推高这一房的能力。
		var legacy Room
		if err := json.Unmarshal([]byte(`{"relay":{"instance":"legacy","tcp_addr":"old:7100","rooms":0}}`), &legacy); err != nil {
			t.Fatal(err)
		}
		capable := Relay{Instance: "new", TCPAddr: "new:7100", ShortHeader: true, BootID: "new-boot"}
		h.svc.cfg.Relays = fakeRelays{capable, legacy.Relay}
		host := h.create(t, "gt-host", CreateRequest{})
		checkShortTicket(t, host, false)
		if host.RelayAddr != legacy.Relay.TCPAddr {
			t.Fatal("opt-in biased relay selection")
		}
		upgraded := legacy.Relay
		upgraded.BootID, upgraded.ShortHeader = "upgraded-boot", true
		h.svc.cfg.Relays = fakeRelays{upgraded}
		join, err := h.join("gt-alice", host.Room.ID, JoinRequest{})
		if err != nil {
			t.Fatal(err)
		}
		checkShortTicket(t, join, false)
		directory := &unavailableShortDirectory{}
		h.svc.cfg.Relays = directory
		join, err = h.join("gt-host", host.Room.ID, JoinRequest{})
		if err != nil || directory.calls != 0 {
			t.Fatalf("old ordinary join depended on discovery: calls=%d err=%v", directory.calls, err)
		}
		checkShortTicket(t, join, false)
	})
}

func TestShortHeaderNeverOfferedOnDL1Tickets(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Minute)
		// 同个 Relay 支持两套扩展，票据仍只认本房的协议。
		ad := capable("relay", "boot", "football_v1", testDigest, 0)
		ad.ShortHeader = true
		ad.DeliveryPolicies["cards_v2"] = testDigest
		h.svc.cfg.Relays = fakeRelays{ad}
		for mode, profile := range map[string]string{"football": DeliverySession, "cards": DeliveryRecoverable} {
			host := h.create(t, "gt-host", CreateRequest{Mode: mode, Delivery: profile})
			checkShortTicket(t, host, false)
			member, err := h.join("gt-alice", host.Room.ID, JoinRequest{Delivery: profile})
			if err != nil {
				t.Fatal(err)
			}
			checkShortTicket(t, member, false)
			if member.Delivery != profile {
				t.Fatalf("changed DL1 profile: got %q want %q", member.Delivery, profile)
			}
		}
	})
}
