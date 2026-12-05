//go:build integration

package relaydeliveryrecovery

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	sdk "github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// Mirror actual NATS admissions: observing requests does not grant entry. Only production
// Lobby replies; a TCP Welcome is separately required before any operation can pass.
func observedVerify(t *testing.T, s *nats.Subscription, p relayProcess, v sdk.Ticket, account string, create bool) {
	t.Helper()
	m, err := s.NextMsg(4 * time.Second)
	if err != nil {
		t.Fatalf("missing Lobby admission %s gen=%s: %v", account, v.Generation, err)
	}
	var req lobby.RelayVerifyRequest
	if err = json.Unmarshal(m.Data, &req); err != nil {
		t.Fatal(err)
	}
	if req.Create != create || req.Room != v.Room.ID || req.Account != account || req.Relay != p.ad.Instance || req.Incarnation != v.Incarnation || req.BootID != p.ad.BootID || strconv.FormatUint(req.Generation, 10) != v.Generation || req.Policy != policy || req.Delivery != "recoverable" {
		t.Fatalf("unexpected NATS admission: %s", m.Data)
	}
}

func waitMember(t *testing.T, side lobbySide, room string, online bool) {
	t.Helper()
	until(t, fmt.Sprintf("Redis membership of offline-retainable seat: online=%t", online), func() error {
		r, ok, err := side.rooms.Get(t.Context(), room)
		if err != nil {
			return err
		}
		if ok {
			for _, m := range r.Members {
				if m.Account == "member" && m.Connected && m.Online == online {
					return nil
				}
			}
		}
		return fmt.Errorf("members=%+v", r.Members)
	})
}

// UI/transport success, an isolated CAS, or a second newly created room cannot pass this test.
func TestRecoverableRoomProcessDeath(t *testing.T) {
	cl := newCluster(t)
	db := newDirectoryDB(t)
	bucket := "ROOM_" + cl.name
	key := rand.Text()
	hostGT, memberGT := rand.Text(), rand.Text()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	side := newLobby(t, cl, db, key, accounts{hostGT: "host", memberGT: "member"})
	httpClient := &http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 4 * time.Second}
	t.Cleanup(httpClient.CloseIdleConnections)
	hl := sdk.NewLobby(side.url, sdk.StaticGameToken(hostGT), httpClient)
	ml := sdk.NewLobby(side.url, sdk.StaticGameToken(memberGT), httpClient)
	vsub, err := cl.nc.SubscribeSync(lobby.VerifySubject(subject))
	if err != nil {
		t.Fatal(err)
	}
	if err = cl.nc.FlushTimeout(time.Second); err != nil {
		t.Fatal(err)
	}
	a := launchRelay(t, "relay-a", cl, db, key, bucket)
	b := launchRelay(t, "relay-b", cl, db, key, bucket)
	if a.ad.BootID == b.ad.BootID || a.ad.TCPAddr == b.ad.TCPAddr || a.cmd.Process.Pid == b.cmd.Process.Pid {
		t.Fatal("relays not independent")
	}
	decoy(t, db, "aa-no-profile", nil, digest())
	first, err := hl.CreateRoom(ctx, sdk.CreateRoomRequest{Game: game, Mode: "duel", Delivery: sdk.DeliveryRecoverable})
	if err != nil {
		t.Fatalf("Lobby CreateRoom: %v", err)
	}
	ticketCheck(t, first, a, key, "host", "", "", 1)
	id, inc := first.Room.ID, first.Incarnation
	h := openHost(t, first, 1)
	if !h.w.Host || h.w.HostSlot != h.slot {
		t.Fatalf("initial owner not active: %+v", h.w)
	}
	observedVerify(t, vsub, a, first, "host", true)
	joinReq := sdk.JoinRoomRequest{Game: game, Delivery: sdk.DeliveryRecoverable}
	join, err := ml.JoinRoom(ctx, id, joinReq)
	if err != nil {
		t.Fatal(err)
	}
	ticketCheck(t, join, a, key, "member", id, inc, 1)
	seat := openSeat(t, ml, join, counter{}, nil)
	observedVerify(t, vsub, a, join, "member", false)
	waitMember(t, side, id, true)
	if _, err = hl.SetRoomState(ctx, id, sdk.SetRoomStateRequest{Game: game, State: sdk.StateStarted}); err != nil {
		t.Fatal(err)
	}
	h.event(t, 1)
	state := seat.applied(t, 1, 11)
	until(t, "SDK applied cursor follows actual gameplay", func() error {
		if seat.c.DeliveryProgress().Applied[state.stream] == 1 {
			return nil
		}
		return errors.New("no cursor yet")
	})
	prog := seat.c.DeliveryProgress()
	if err = seat.c.Close(); err != nil {
		t.Fatal(err)
	}
	<-seat.c.Done()
	waitMember(t, side, id, false)
	h.send(t, wire.DeliveryCheckpoint, wire.DeliveryMeta{Cursor: 1}, score(11))
	h.event(t, 2)
	h.event(t, 3)
	cl.requireFileR3(t, "KV_"+bucket)
	// This is idempotent inspection of the ALREADY active generation. Never Acquire the new
	// generation from the test: only B, after a real Lobby ticket and admission, may do that.
	store, err := delivery.NewJetStreamStore(ctx, side.asm.Log, bucket)
	if err != nil {
		t.Fatal(err)
	}
	old, err := store.Acquire(ctx, inc, 1, a.ad.BootID, false)
	if err != nil || old.Generation != 1 || old.Revision == 0 || len(old.Data) == 0 {
		t.Fatalf("old writer snapshot missing: rev=%d err=%v", old.Revision, err)
	}
	t.Logf("room=%s incarnation=%s gen=1 committed=1,2,3; SDK member applied=1 then offline; writer revision=%d", id, inc, old.Revision)
	// Same policy name but a different message mask is not eligible to take over.
	decoy(t, db, "ab-wrong-digest", []string{"recoverable"}, delivery.PolicyDigest(map[uint32]uint32{msgID: 1 << wire.DeliveryLatest}))
	a.kill(t)
	_ = h.SetReadDeadline(time.Now().Add(2 * time.Second))
	p, err := wire.ReadRelay(h.Conn, 1<<20)
	if err == nil {
		t.Fatalf("original socket still returned id=%d after process death", p.MsgID)
	}
	if !errors.Is(err, io.EOF) && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("original socket did not produce EOF/reset after SIGKILL: %v", err)
	}
	until(t, "original etcd lease withdrawal without touching its key", func() error {
		_, err := db.etcd.Get(ctx, prefix+a.ad.Instance)
		if errors.Is(err, fetcd.ErrKeyNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.New("A still registered")
	})
	until(t, "original heartbeat TTL expired but recovery window still retains Redis room", func() error {
		r, ok, err := side.rooms.Get(ctx, id)
		if err != nil {
			return err
		}
		if !ok || r.Incarnation != inc || r.Generation != 1 {
			t.Fatalf("original recoverable directory lost before takeover (found=%t generation=%d)", ok, r.Generation)
		}
		now := time.Now().UnixMilli()
		if now < r.AliveUntilUnixMilli || now >= r.RecoveryUntilUnixMilli {
			return fmt.Errorf("now=%d alive=%d recoverable=%d", now, r.AliveUntilUnixMilli, r.RecoveryUntilUnixMilli)
		}
		return nil
	})
	second, err := hl.JoinRoom(ctx, id, joinReq)
	if err != nil {
		t.Fatalf("Lobby JoinRoom after original PID and lease gone: %v", err)
	}
	ticketCheck(t, second, b, key, "host", id, inc, 2)
	t.Logf("SIGKILL/reap pid=%d, lost lease; Lobby re-signed same room/incarnation for %s pid=%d gen=2 (wrong digest and missing profile skipped)", a.cmd.Process.Pid, b.ad.Instance, b.cmd.Process.Pid)
	recovered := openHost(t, second, 2)
	observedVerify(t, vsub, b, second, "host", false)
	if recovered.slot != h.slot || recovered.w.Host || recovered.w.Epoch <= h.w.Epoch {
		t.Fatalf("new process restored as active or wrong slot/epoch: %+v slot=%d", recovered.w, recovered.slot)
	}
	offer := recovered.frame(t)
	if offer.MsgID != wire.RelayOpYouAreHost || offer.Seq != recovered.slot {
		t.Fatalf("missing candidate offer; id=%d", offer.MsgID)
	}
	candidate, err := wire.DecodeRelayYouAreHost(offer.Payload)
	if err != nil || candidate.Epoch != recovered.w.Epoch {
		t.Fatalf("candidate epoch: %+v err=%v", candidate, err)
	}
	// No SDK gate can mask a premature server write here. Send BEFORE loading any checkpoint.
	recovered.write(t, &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpHostReady, Payload: wire.EncodeRelayEpoch(candidate.Epoch)})
	recovered.send(t, wire.DeliveryEvent, wire.DeliveryMeta{Request: "too-early", Stream: "score", Msg: msgID}, score(99))
	cp := recovered.down(t, recovered.frame(t))
	if cp.Kind != wire.DeliveryCheckpoint || cp.Meta.Cursor != 1 || !bytes.Equal(cp.Body, score(11)) {
		t.Fatalf("wrong restored checkpoint: kind=%d meta=%+v body=%x", cp.Kind, cp.Meta, cp.Body)
	}
	authority := counter{last: int(cp.Meta.Cursor), total: binary.BigEndian.Uint32(cp.Body), stream: cp.Meta.Stream}
	for i := 2; i <= 3; i++ {
		m := recovered.down(t, recovered.frame(t))
		if err := authority.apply(m); err != nil {
			t.Fatalf("authority tail entry %d: %v", i, err)
		}
	}
	boundary := recovered.down(t, recovered.frame(t))
	if boundary.Kind != wire.DeliveryReceipt || boundary.Meta.Code != "caught_up" || boundary.Meta.Cursor != uint64(authority.last) || boundary.Meta.Stream != authority.stream || authority.total != 22 {
		t.Fatalf("no authenticated tail boundary: %+v, state=%+v", boundary.Meta, authority)
	}
	// B checks the publisher role first: a candidate is not the host. Its early
	// Event is rejected; the cursor-specific not_ready belongs to an incorrect Ready.
	recovered.receipt(t, "too-early", "rejected")
	recovered.send(t, wire.DeliveryReady, wire.DeliveryMeta{Cursor: uint64(authority.last - 1)}, nil)
	recovered.receipt(t, "", "not_ready")
	recovered.send(t, wire.DeliveryReady, wire.DeliveryMeta{Cursor: uint64(authority.last)}, nil)
	for {
		p := recovered.frame(t)
		if p.MsgID == wire.RelayOpHostChanged {
			change, err := wire.DecodeRelayHostChanged(p.Payload)
			if err != nil || change.Epoch != candidate.Epoch || change.Account != "host" || p.Seq != recovered.slot {
				t.Fatalf("wrong promotion: %+v slot=%d err=%v", change, p.Seq, err)
			}
			break
		}
		m := recovered.down(t, p)
		if m.Kind != wire.DeliveryReceipt || m.Meta.Code == "rejected" {
			t.Fatalf("Ready rejected or unexpected: kind=%d meta=%+v", m.Kind, m.Meta)
		}
	}
	if _, err = store.Save(ctx, inc, old.Generation, old.Revision, a.ad.BootID, old.Data); !errors.Is(err, delivery.ErrStoreFenced) {
		t.Fatalf("old writer Save: got %v, require ErrStoreFenced (not a revision conflict)", err)
	}
	t.Logf("B loaded checkpoint@1 score=11; applied authority tail 2,3 to score=22; early Event=rejected; Ready@2=not_ready; Ready@3 promoted epoch=%d; old writer Save=ErrStoreFenced", candidate.Epoch)
	// Query an already acknowledged request at B. Do not reissue it as a new operation.
	recovered.send(t, wire.DeliveryQuery, wire.DeliveryMeta{Request: eventID(3)}, nil)
	q := recovered.receipt(t, eventID(3), "committed")
	if q.Cursor != 0 && q.Cursor != 3 {
		t.Fatalf("prior request query: %+v", q)
	}
	back, err := ml.JoinRoom(ctx, id, joinReq)
	if err != nil {
		t.Fatal(err)
	}
	ticketCheck(t, back, b, key, "member", id, inc, 2)
	live := openSeat(t, ml, back, state, &prog)
	observedVerify(t, vsub, b, back, "member", false)
	if live.c.Welcome().Slot != prog.Slot {
		t.Fatal("reserved member was assigned a new slot")
	}
	// The restored Go SDK must resume its own retained progress; do not feed it the tail.
	live.applied(t, 2, 14)
	live.applied(t, 3, 22)
	recovered.event(t, 4)
	live.applied(t, 4, 27)
	// A unique Pong fences the reader's prior callbacks; it never substitutes for an Event receipt.
	pong := make(chan struct{}, 1)
	live.c.OnControl(wire.RelayOpPong, func(f sdk.Frame) {
		if string(f.Payload) == "end-drill" {
			pong <- struct{}{}
		}
	})
	if err := live.c.SendControl(wire.RelayOpPing, 0, []byte("end-drill")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pong:
	case <-time.After(4 * time.Second):
		t.Fatal("member drain barrier not returned")
	}
	select {
	case extra := <-live.observed:
		t.Fatalf("extra application after cursor 4: %+v", extra)
	default:
	}
	if p := live.c.DeliveryProgress(); p.Applied[state.stream] != 4 {
		t.Fatalf("final SDK gameplay cursor: %+v", p)
	}
	waitMember(t, side, id, true)
	room, ok, err := side.rooms.Get(ctx, id)
	if err != nil || !ok || room.Incarnation != inc || room.Generation != 2 || room.Relay.BootID != b.ad.BootID || room.PolicyDigest != digest() || len(room.Members) != 2 {
		t.Fatalf("wrong final Redis directory: room=%s generation=%d relay=%s seats=%d err=%v", room.ID, room.Generation, room.Relay.Instance, len(room.Members), err)
	}
	cl.requireFileR3(t, "KV_"+bucket)
	t.Logf("room=%s generation=2 new committed cursor=4, retained SDK seat=%d applied 1|2,3,4 exactly once; final score=27", id, prog.Slot)
}
