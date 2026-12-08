package lobby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 表摘要代表由 Relay 按其实际消息表计算并广告的 SHA-256。
const testDigest = "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"

func capable(name, boot, policy, digest string, load int) Relay {
	return Relay{Instance: name, BootID: boot, TCPAddr: name + ":7100", Rooms: load, RoomsKnown: true, DeliveryProfiles: []string{DeliverySession, DeliveryRecoverable}, DeliveryPolicies: map[string]string{policy: digest}}
}

func deliveryHarness(h *harness, window time.Duration) {
	h.svc.cfg.Games["party"] = GameRule{MaxMembers: 3, Modes: map[string]ModeRule{
		"football": {Delivery: DeliverySession, Policy: "football_v1"},
		"cards":    {Delivery: DeliveryRecoverable, Policy: "cards_v2", RecoveryWindow: window},
	}}
	h.svc.cfg.Relays = fakeRelays{
		{Instance: "old", TCPAddr: "legacy:7100"},
		capable("no-boot", "", "cards_v2", testDigest, 0), capable("malformed", "boot-m", "cards_v2", "not-a-digest", 0),
		capable("football", "boot-f", "football_v1", testDigest, 1), capable("relay", "boot-a", "cards_v2", testDigest, 2),
	}
}

func announcement(r Room, seq uint64, names ...string) RoomEvent {
	return RoomEvent{Type: EventHeartbeat, Room: r.ID, Relay: r.Relay.Instance, Incarnation: r.Incarnation, Generation: r.Generation, BootID: r.Relay.BootID, Seq: seq, Host: r.Host, Epoch: r.HostEpoch, Online: names}
}
func verifySeat(r Room, account string, create bool) RelayVerifyRequest {
	return RelayVerifyRequest{Room: r.ID, Account: account, Relay: r.Relay.Instance, Create: create, BootID: r.Relay.BootID, Generation: r.Generation, Incarnation: r.Incarnation, Policy: r.Policy, Delivery: r.Delivery}
}

func TestDeliveryGameModesAndFrozenPolicy(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		ctx := t.Context()
		for _, tc := range []struct{ mode, profile string }{{"cards", ""}, {"cards", DeliverySession}, {"football", DeliveryRecoverable}, {"duel", DeliverySession}} {
			_, err := h.svc.CreateRoom(ctx, "gt-host", CreateRequest{Game: "party", Mode: tc.mode, Delivery: tc.profile})
			if !errors.Is(err, ErrDeliveryMismatch) {
				t.Fatalf("%+v: %v", tc, err)
			}
		}
		legacy := h.create(t, "gt-host", CreateRequest{Mode: "duel"})
		js, _ := json.Marshal(legacy)
		if !strings.HasPrefix(legacy.Token, "rt1.") || strings.Contains(string(js), `"generation"`) || strings.Contains(string(js), `"delivery"`) {
			t.Fatalf("legacy response changed: %s", js)
		}
		for _, tc := range []struct{ mode, profile, policy, relay string }{{"cards", DeliveryRecoverable, "cards_v2", "relay"}, {"football", DeliverySession, "football_v1", "football"}} {
			x := h.create(t, "gt-host", CreateRequest{Mode: tc.mode, Delivery: tc.profile})
			js, _ := json.Marshal(x)
			var got map[string]any
			if err := json.Unmarshal(js, &got); err != nil {
				t.Fatal(err)
			}
			if got["delivery"] != tc.profile || got["generation"] != "1" || got["incarnation"] == "" || got["incarnation"] != x.Incarnation {
				t.Fatalf("ticket %s", js)
			}
			c, err := token.Verify(testKey, x.Token, tc.relay, h.clock.Now())
			if err != nil || c.Delivery != tc.profile || c.Policy != tc.policy || c.Generation != 1 || c.Incarnation != x.Incarnation {
				t.Fatalf("claims: %+v, %v", c, err)
			}
			if _, err := h.join("gt-alice", x.Room.ID, JoinRequest{}); !errors.Is(err, ErrDeliveryMismatch) {
				t.Fatalf("legacy join = %v", err)
			}
			if r := h.room(t, x.Room.ID); r.PolicyDigest != testDigest || len(r.Members) != 1 {
				t.Fatalf("policy/seat: %+v", r)
			}
			// 滚动配置只影响之后创建的新房；已开的房必须继续使用旧的冻结规则。
			rule := h.svc.cfg.Games["party"]
			delete(rule.Modes, tc.mode)
			if _, err := h.join("gt-alice", x.Room.ID, JoinRequest{Delivery: tc.profile}); err != nil {
				t.Fatalf("configured downgrade affected open room: %v", err)
			}
		}
	})
}

// 玩法规则表不分大小写：配置文件的键加载后一律是小写，客户端建房传 Football 时必须用 modes.football 的规则，
// 不能悄悄落回游戏的默认规则。规则表的键和策略名只收小写（Relay 登记的策略名也只有小写），写成别的在装配时就报错，
// 不留到运行期表现成 no_relay。
func TestModeRulesIgnoreCaseAndRuleNamesMustBeLowercase(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		if _, err := h.svc.CreateRoom(t.Context(), "gt-host", CreateRequest{Game: "party", Mode: "Football"}); !errors.Is(err, ErrDeliveryMismatch) {
			t.Errorf("mode Football without a delivery declaration = %v; want %v, not a room under the game default", err, ErrDeliveryMismatch)
		}
		x, err := h.svc.CreateRoom(t.Context(), "gt-host", CreateRequest{Game: "party", Mode: "Football", Delivery: DeliverySession})
		if err != nil {
			t.Fatalf("mode Football did not use the football rule: %v", err)
		}
		if r := h.room(t, x.Room.ID); r.Mode != "Football" || r.Delivery != DeliverySession || r.Policy != "football_v1" {
			t.Fatalf("room %+v; want the client's mode label with the football rule", r)
		}
	})
	session := ModeRule{Delivery: DeliverySession, Policy: "ball_v1"}
	for name, rule := range map[string]GameRule{
		"uppercase mode key":       {MaxMembers: 2, Modes: map[string]ModeRule{"Ball": session}},
		"uppercase default policy": {MaxMembers: 2, Delivery: DeliverySession, Policy: "Ball_V1"},
		"uppercase mode policy":    {MaxMembers: 2, Modes: map[string]ModeRule{"ball": {Delivery: DeliverySession, Policy: "Ball_V1"}}},
	} {
		if err := rule.ValidateDelivery(); err == nil {
			t.Errorf("%s accepted: %+v", name, rule)
		}
	}
	if err := (GameRule{MaxMembers: 2, Modes: map[string]ModeRule{"ball": session}}).ValidateDelivery(); err != nil {
		t.Fatalf("lowercase names refused: %v", err)
	}
}

func TestRecoverableTakeoverRequiresFrozenSeatAndFencesOldWriters(t *testing.T) {
	backends(t, time.Second, func(t *testing.T, h *harness) {
		deliveryHarness(h, 10*time.Second)
		ctx := t.Context()
		x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable, Password: "pw"})
		id := x.Room.ID
		req := JoinRequest{Delivery: DeliveryRecoverable, Password: "pw"}
		if _, err := h.join("gt-alice", id, req); err != nil {
			t.Fatal(err)
		}
		orig := h.room(t, id)
		h.report(t, announcement(orig, 1, "acc-host", "acc-alice"))
		h.report(t, announcement(orig, 2, "acc-host"))
		// 已离线、仍获授权的席位可恢复，即使明文密码已不在客户端；从没消费的预留不成为恢复席。
		if _, err := h.join("gt-bob", id, req); err != nil {
			t.Fatal(err)
		}
		h.clock.Advance(2 * time.Second)
		h.svc.cfg.Relays = fakeRelays{capable("relay", "boot-b", "cards_v2", strings.Repeat("0", 64), 1)}
		if _, err := h.join("gt-alice", id, req); !errors.Is(err, ErrNoRelay) {
			t.Fatalf("digest drift accepted: %v", err)
		}
		if got := h.svc.VerifyRelayConnection(ctx, verifySeat(orig, "acc-host", false)); got.OK {
			t.Fatal("departed boot verified before takeover")
		}
		old := announcement(orig, 20, "acc-host")
		old.Type = EventClosed
		h.report(t, old)
		if h.room(t, id).Closed {
			t.Fatal("no longer advertised boot closed room")
		}
		h.svc.cfg.Relays = fakeRelays{capable("relay", "boot-b", "cards_v2", testDigest, 2)}
		for _, caller := range []string{"gt-carol", "gt-bob"} {
			if _, err := h.join(caller, id, req); !errors.Is(err, ErrRecoveryOnly) {
				t.Fatalf("unproven seat %s: %v", caller, err)
			}
		}
		before := h.room(t, id)
		if before.Generation != 1 {
			t.Fatal("unauthorized traffic changed generation")
		}
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				y, err := h.join("gt-alice", id, JoinRequest{Delivery: DeliveryRecoverable})
				if err == nil && (y.Generation != 2 || y.Incarnation != orig.Incarnation || y.Room.Host != "acc-host") {
					err = fmt.Errorf("wrong takeover ticket generation %d / host %s", y.Generation, y.Room.Host)
				}
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		r := h.room(t, id)
		if r.Generation != 2 || r.Relay.BootID != "boot-b" || r.RecoveryUntilUnixMilli != before.RecoveryUntilUnixMilli {
			t.Fatalf("takeover changed history/retention: %+v", r)
		}
		if got := h.svc.VerifyRelayConnection(ctx, verifySeat(r, "acc-alice", false)); !got.OK {
			t.Fatalf("recovering authorized caller: %+v", got)
		}
		for _, acct := range []string{"acc-carol", "acc-bob"} {
			if h.svc.VerifyRelayConnection(ctx, verifySeat(r, acct, false)).OK {
				t.Fatalf("restored unauthorized seat %s", acct)
			}
		}
		if h.svc.VerifyRelayConnection(ctx, verifySeat(r, "acc-host", true)).OK {
			t.Fatal("fresh initialization allowed instead of loading durable state")
		}
		for _, change := range []func(*RelayVerifyRequest){func(q *RelayVerifyRequest) { q.Generation-- }, func(q *RelayVerifyRequest) { q.Incarnation = "other" }, func(q *RelayVerifyRequest) { q.BootID = "boot-a" }, func(q *RelayVerifyRequest) { q.Policy = "different" }, func(q *RelayVerifyRequest) { q.Delivery = "" }} {
			q := verifySeat(r, "acc-alice", false)
			change(&q)
			if h.svc.VerifyRelayConnection(ctx, q).OK {
				t.Fatalf("verified stale/mismatched context: %+v", q)
			}
		}
		h.report(t, old)
		if h.room(t, id).Closed {
			t.Fatal("old generation closed recovered room")
		}
		h.report(t, announcement(r, 1, "acc-alice"))
		after := h.room(t, id)
		if after.RelaySeq != 1 || after.Host != "acc-host" || !after.Members[after.memberIndex("acc-alice")].Online {
			t.Fatalf("new boot reports not accepted: %+v", after)
		}
		// 下一次实际消失（不复用实例名）继续递增，不换房号/实例身份。
		h.svc.cfg.Relays = fakeRelays{capable("other", "boot-c", "cards_v2", testDigest, 0)}
		y, err := h.join("gt-host", id, req)
		if err != nil || y.Generation != 3 || y.Incarnation != orig.Incarnation {
			t.Fatalf("second takeover: %+v, %v", y, err)
		}
		// 接管不能让 uint64 回绕到 0 或 1。
		_, err = h.rooms.Update(ctx, id, func(v *Room) (bool, error) { v.Generation = math.MaxUint64; return true, nil })
		if err != nil {
			t.Fatal(err)
		}
		h.svc.cfg.Relays = fakeRelays{capable("fourth", "boot-d", "cards_v2", testDigest, 0)}
		if _, err = h.join("gt-host", id, req); err == nil || h.room(t, id).Generation != math.MaxUint64 {
			t.Fatal("generation wrapped")
		}
	})
}

func TestDirectoryRecoveryWindowOutlivesHeartbeatButNotRepeatedJoins(t *testing.T) {
	const ttl = 160 * time.Millisecond
	const window = 700 * time.Millisecond
	backends(t, ttl, func(t *testing.T, h *harness) {
		deliveryHarness(h, window)
		x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable})
		id := x.Room.ID
		r := h.room(t, id)
		h.report(t, announcement(r, 1, "acc-host"))
		deadline := h.room(t, id).RecoveryUntilUnixMilli
		wait := func(d time.Duration) {
			if h.redisAddr != "" {
				time.Sleep(d)
			}
			h.clock.Advance(d)
		}
		wait(ttl + 40*time.Millisecond)
		if _, found, err := h.rooms.Get(t.Context(), id); err != nil || !found {
			t.Fatalf("key died at heartbeat TTL: %v %v", found, err)
		}
		listed, err := h.svc.ListRooms(t.Context(), "gt-host", "party", "cards", 10)
		if err != nil || len(listed) != 0 {
			t.Fatalf("unreachable room listed: %v %v", listed, err)
		}
		for range 3 {
			_, err := h.join("gt-host", id, JoinRequest{Delivery: DeliveryRecoverable})
			if err != nil {
				t.Fatal(err)
			}
			if h.room(t, id).RecoveryUntilUnixMilli != deadline {
				t.Fatal("join renewed orphan")
			}
			wait(130 * time.Millisecond)
		}
		wait(350 * time.Millisecond)
		if _, err := h.join("gt-host", id, JoinRequest{Delivery: DeliveryRecoverable}); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("orphan still joinable: %v", err)
		}
		if _, found, err := h.rooms.Get(t.Context(), id); err != nil || found {
			t.Fatalf("physical directory key still exists: %v, %v", found, err)
		}
	})
}

func TestSessionDoesNotRecreateAfterProcessLoss(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		x := h.create(t, "gt-host", CreateRequest{Mode: "football", Delivery: DeliverySession})
		r := h.room(t, x.Room.ID)
		h.report(t, announcement(r, 1, "acc-host"))
		before := slices.Clone(h.svc.cfg.Relays.(fakeRelays))
		h.svc.cfg.Relays = fakeRelays{capable("football", "other-boot", "football_v1", testDigest, 0)}
		req := JoinRequest{Delivery: DeliverySession}
		if _, err := h.join("gt-host", r.ID, req); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("resurrected session: %v", err)
		}
		h.svc.cfg.Relays = before
		if _, err := h.join("gt-host", r.ID, req); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("old boot revived ended session: %v", err)
		}
	})
}

// 会话房所在 relay 的广告在一次发现读取里缺席（etcd 租约抖动），不等于进程退出，对局还在那个进程上：
//   - 没资格进房的人照常按密码、人数规则被拒，也不能借这次请求改动房间；
//   - 有资格的人这一次拿到可重试的 ErrNoRelay，房间不关；
//   - 广告回来（同一个启动身份）后原席位照常进房，房间实例与代次不变，relay 的报告继续被接受。
//
// 进程确实没了时房间仍会结束：心跳不再续命，过了 room TTL 按不存在处理；同名实例换了启动身份则立即结束
// （TestSessionDoesNotRecreateAfterProcessLoss）。
func TestSessionRoomSurvivesAMissedRelayLookup(t *testing.T) {
	const ttl = time.Minute
	backends(t, ttl, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		x := h.create(t, "gt-host", CreateRequest{Mode: "football", Delivery: DeliverySession, Password: "pw"})
		id := x.Room.ID
		r := h.room(t, id)
		h.report(t, announcement(r, 1, "acc-host"))
		advertised := h.svc.cfg.Relays
		req := JoinRequest{Delivery: DeliverySession}

		h.svc.cfg.Relays = fakeRelays{}
		if _, err := h.join("gt-alice", id, JoinRequest{Delivery: DeliverySession, Password: "wrong"}); !errors.Is(err, ErrWrongPassword) {
			t.Errorf("wrong password while the relay is not advertised = %v; want %v", err, ErrWrongPassword)
		}
		if h.room(t, id).Closed {
			t.Error("a refused join closed the room")
		}
		if _, err := h.join("gt-host", id, req); !errors.Is(err, ErrNoRelay) {
			t.Errorf("host rejoin while the relay is not advertised = %v; want the retryable %v", err, ErrNoRelay)
		}
		if got := h.room(t, id); got.Closed || len(got.Members) != 1 {
			t.Errorf("a lookup that missed the relay changed the room: closed %v, seats %s", got.Closed, seats(got))
		}

		h.svc.cfg.Relays = advertised
		y, err := h.join("gt-host", id, req)
		if err != nil {
			t.Fatalf("host rejoin after the advertisement came back: %v", err)
		}
		if y.Incarnation != x.Incarnation || y.Generation != 1 || y.RelayAddr != x.RelayAddr {
			t.Fatalf("rejoin ticket moved the room: %+v; created as %+v", y, x)
		}
		h.report(t, announcement(r, 2, "acc-host"))
		if got := h.room(t, id); got.RelaySeq != 2 {
			t.Fatalf("relay reports no longer accepted after the advertisement came back: relay_seq %d", got.RelaySeq)
		}

		// 同名实例换了启动身份（原进程确实没了）时，没资格的请求同样先被拒，房间由有资格的请求或 room TTL 结束。
		h.svc.cfg.Relays = fakeRelays{capable("football", "other-boot", "football_v1", testDigest, 0)}
		if _, err := h.join("gt-alice", id, JoinRequest{Delivery: DeliverySession, Password: "wrong"}); !errors.Is(err, ErrWrongPassword) || h.room(t, id).Closed {
			t.Fatalf("wrong password after the relay restarted = %v, closed %v", err, h.room(t, id).Closed)
		}

		// 广告一直不回来：没有被接受的心跳续命，过了 room TTL 房间明确结束。
		h.svc.cfg.Relays = fakeRelays{}
		h.clock.Advance(ttl)
		if _, err := h.join("gt-host", id, req); !errors.Is(err, ErrRoomMissing) {
			t.Fatalf("session room outlived room TTL without its relay: %v", err)
		}
	})
}

// 验权和 join 用同一个判据：发来验权请求的正是房间记录里的那个进程（实例名、启动身份、代次都对），只是它的广告
// 这一次没读到（etcd 租约抖动）——这不是“房间不在你这”。答 unavailable，relay 按 lobby 不可用结束这次连接，
// 客户端按退避重连；广告回来后同一个请求通过。同名实例换了启动身份，或广告还在但策略摘要对不上，才是确定的 wrong_relay。
func TestVerifyIsRetryableWhenTheRelayLookupMissed(t *testing.T) {
	verifyAcrossAMissedRelayLookup(t, "football", DeliverySession, "football_v1")
}

// 可接管房走同一个判据。
func TestVerifyIsRetryableWhenTheRecoverableRelayLookupMissed(t *testing.T) {
	verifyAcrossAMissedRelayLookup(t, "cards", DeliveryRecoverable, "cards_v2")
}

func verifyAcrossAMissedRelayLookup(t *testing.T, mode, profile, policy string) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		ctx := t.Context()
		x := h.create(t, "gt-host", CreateRequest{Mode: mode, Delivery: profile})
		r := h.room(t, x.Room.ID)
		h.report(t, announcement(r, 1, "acc-host"))
		advertised := h.svc.cfg.Relays
		q := verifySeat(r, "acc-host", false)
		if got := h.svc.VerifyRelayConnection(ctx, q); !got.OK {
			t.Fatalf("seated host with the relay advertised: %+v", got)
		}

		h.svc.cfg.Relays = fakeRelays{}
		if got := h.svc.VerifyRelayConnection(ctx, q); got.OK || got.Reason != VerifyUnavailable {
			t.Errorf("verification while the relay's advertisement was not read = %+v; want the retryable %q", got, VerifyUnavailable)
		}
		h.svc.cfg.Relays = fakeRelays{capable(r.Relay.Instance, "other-boot", policy, testDigest, 0)}
		if got := h.svc.VerifyRelayConnection(ctx, q); got.Reason != VerifyWrongRelay {
			t.Errorf("verification after the instance restarted under another boot = %+v; want %q", got, VerifyWrongRelay)
		}
		h.svc.cfg.Relays = fakeRelays{capable(r.Relay.Instance, r.Relay.BootID, policy, strings.Repeat("0", 64), 0)}
		if got := h.svc.VerifyRelayConnection(ctx, q); got.Reason != VerifyWrongRelay {
			t.Errorf("verification with a drifted policy digest = %+v; want %q", got, VerifyWrongRelay)
		}

		h.svc.cfg.Relays = advertised
		if got := h.svc.VerifyRelayConnection(ctx, q); !got.OK {
			t.Fatalf("verification after the advertisement came back: %+v", got)
		}
		if got := h.room(t, r.ID); got.Closed || got.Generation != r.Generation {
			t.Fatalf("verification changed the room: closed %v generation %d", got.Closed, got.Generation)
		}
	})
}

// 第一位调用者先读到已经过时的发现快照 B，在另一位把 A→C 提交后才返回。
// 不能把 B 分给同一代次，也不能用旧快照把新所有者 C 再驱逐到 B。
type delayedDiscovery struct {
	mu               sync.Mutex
	old, current     []Relay
	started, release chan struct{}
}

func (d *delayedDiscovery) Relays(ctx context.Context) ([]Relay, error) {
	d.mu.Lock()
	old := d.old
	d.old = nil
	d.mu.Unlock()
	if old != nil {
		close(d.started)
		select {
		case <-d.release:
			return old, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return d.current, nil
}
func TestOutOfOrderDiscoveryCannotEvictNewGeneration(t *testing.T) {
	backends(t, time.Minute, func(t *testing.T, h *harness) {
		deliveryHarness(h, time.Hour)
		x := h.create(t, "gt-host", CreateRequest{Mode: "cards", Delivery: DeliveryRecoverable})
		r := h.room(t, x.Room.ID)
		h.report(t, announcement(r, 1, "acc-host"))
		d := &delayedDiscovery{old: []Relay{capable("b", "obsolete", "cards_v2", testDigest, 0)}, current: []Relay{capable("c", "fresh", "cards_v2", testDigest, 0)}, started: make(chan struct{}), release: make(chan struct{})}
		h.svc.cfg.Relays = d
		join := func() error {
			y, err := h.join("gt-host", r.ID, JoinRequest{Delivery: DeliveryRecoverable})
			if err == nil && (y.Generation != 2 || y.RelayAddr != "c:7100") {
				return fmt.Errorf("stale discovery won: generation %v, addr %q", y.Generation, y.RelayAddr)
			}
			return err
		}
		done := make(chan error, 1)
		go func() { done <- join() }()
		<-d.started
		err := join()
		close(d.release)
		delayed := <-done
		if err != nil || delayed != nil {
			t.Fatalf("fresh: %v, delayed: %v", err, delayed)
		}
	})
}
