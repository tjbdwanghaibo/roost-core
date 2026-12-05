package relay_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// Pong follows preceding upstream frames on this authenticated socket. Consume any optional
// success receipt for operations other than strict events without treating Pong as a commit.
func dlrBarrier(c *client) {
	c.t.Helper()
	c.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("barrier"))
	for range 20 {
		p := c.read()
		if p.MsgID == wire.RelayOpPong {
			return
		}
		if p.MsgID != wire.RelayOpDeliveryDown {
			c.t.Fatalf("unexpected barrier frame %+v", p)
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err != nil || m.Kind != wire.DeliveryReceipt || m.Meta.Code == "rejected" {
			c.t.Fatalf("unexpected result before barrier: %+v %v", m, err)
		}
	}
	c.t.Fatal("missing Pong")
}

func TestDeliveryRoomCrashBoundariesAndRecoveredAuthority(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fail, persist bool
		cursor        uint64
	}{{"before-save", true, false, 0}, {"after-save-before-answer", true, true, 1}, {"after-confirmation", false, true, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			s := &dlrStoreGate{Store: delivery.NewMemoryStore()}
			h := dlrHarness(t, s)
			host, _ := dlrConnect(h, "boundary", "host", "recoverable", 1)
			peer, _ := dlrConnect(h, "boundary", "peer", "recoverable", 1)
			host.expectMember(wire.RelayOpMemberJoined, peer.slot, wire.RelayReasonNone, "peer")
			dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "game-at-zero")
			dlrBarrier(host)
			entered, release := s.arm(tc.fail, tc.persist)
			dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: "one"}, "turn")
			select {
			case <-entered:
			case <-time.After(time.Second):
				t.Fatal("never reached Save")
			}
			close(release)
			if tc.fail {
				host.expectClosed(wire.RelayReasonLobbyUnavailable)
				peer.expectClosed(wire.RelayReasonLobbyUnavailable)
				report := h.reports.wait(t, func(e relay.Report) bool { return e.Room == "boundary" && e.Type == relay.EventClosed })
				if report.Reason != "shutdown" || report.Incarnation != "id-boundary" || report.Generation != 1 || report.BootID != h.server.Config().DeliveryBootID || report.Host != "" || len(report.Online) != 0 {
					t.Fatalf("not a writer-only loss signal: %+v", report)
				}
			} else {
				dlrReceipt(host, "committed")
				dlrDown(peer, wire.DeliveryEvent)
			}
			n := dlrHarness(t, s)
			candidate, w := dlrConnect(n, "boundary", "peer", "recoverable", 2)
			if w.Host || w.HostSlot != 0 || w.Epoch != 1 || candidate.slot != peer.slot {
				t.Fatalf("recovery granted authority or changed seat: %+v %d", w, candidate.slot)
			}
			if p := candidate.read(); p.MsgID != wire.RelayOpYouAreHost {
				t.Fatalf("expected frozen offer %+v", p)
			}
			cp := dlrDown(candidate, wire.DeliveryCheckpoint)
			if string(cp.Body) != "game-at-zero" || cp.Meta.Epoch != 1 || cp.Meta.Generation != 2 {
				t.Fatalf("wrong recovered checkpoint %+v", cp)
			}
			if tc.cursor == 1 {
				m := dlrDown(candidate, wire.DeliveryEvent)
				if m.Meta.Cursor != 1 || string(m.Body) != "turn" {
					t.Fatalf("wrong committed tail %+v", m)
				}
			}
			if m := dlrReceipt(candidate, "caught_up"); m.Meta.Cursor != tc.cursor {
				t.Fatalf("false recovery boundary %+v", m)
			}
			candidate.send(wire.FlagRelayControl, wire.RelayOpHostReady, 0, wire.EncodeRelayEpoch(1))
			dlrSend(candidate, wire.DeliveryReady, 2, 1, wire.DeliveryMeta{Cursor: tc.cursor + 1}, "")
			dlrReceipt(candidate, "not_ready")
			dlrSend(candidate, wire.DeliveryReady, 2, 1, wire.DeliveryMeta{Cursor: tc.cursor}, "")
			for range 6 {
				p := candidate.read()
				if p.MsgID == wire.RelayOpHostChanged {
					break
				}
				if p.MsgID != wire.RelayOpDeliveryDown {
					t.Fatal(p)
				}
			}
			if tc.cursor == 1 {
				// 它当成员时欠的那条 play 事件已经在权威尾部里应用过，席位流上只留一个边界。
				if m := dlrReceipt(candidate, "reset"); m.Meta.Stream != "play" || m.Meta.Cursor != 1 {
					t.Fatalf("seat debt boundary %+v", m.Meta)
				}
			}
			dlrSend(candidate, wire.DeliveryEvent, 2, 1, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: "two"}, "next")
			dlrReceipt(candidate, "committed")
			if !tc.fail {
				dlrSend(host, wire.DeliveryQuery, 1, 0, wire.DeliveryMeta{Request: "one"}, "")
				host.expectClosed(wire.RelayReasonLobbyUnavailable)
			}
		})
	}
}

func TestDeliveryRoomFencedLeaveAndRejoin(t *testing.T) {
	h := dlrHarness(t, nil)
	host, _ := dlrConnect(h, "leave", "host", "session", 1)
	guest, _ := dlrConnect(h, "leave", "guest", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, guest.slot, wire.RelayReasonNone, "guest")
	h.server.Leave("leave", "guest")
	h.server.LeaveBoundSeq("leave", "guest", "id-leave", 1, "previous-boot", 1)
	h.server.LeaveBound("leave", "guest", "id-leave", 1, h.server.Config().DeliveryBootID)
	dlrBarrier(guest)
	h.server.LeaveBoundSeq("leave", "guest", "id-leave", 1, h.server.Config().DeliveryBootID, 1)
	guest.expectClosed(wire.RelayReasonLeft)
	host.expectMember(wire.RelayOpMemberLeft, guest.slot, wire.RelayReasonLeft, "guest")
	fresh, _ := dlrConnect(h, "leave", "guest", "session", 1)
	if fresh.slot <= guest.slot {
		t.Fatalf("explicit leave reused subscription generation %d", fresh.slot)
	}
	h.server.LeaveBoundSeq("leave", "guest", "id-leave", 1, h.server.Config().DeliveryBootID, 1)
	dlrBarrier(fresh) // duplicate operation sees a new seat for the same account
}

// dlrTail 让房主在检查点@0 之后提交 n 条小事件；成员边收边确认，使它自己的席位欠账不成为瓶颈，
// 权威尾部（检查点之后的全部事件）仍完整保留。
func dlrTail(t *testing.T, host, member *client, gen uint64, n int) {
	t.Helper()
	dlrTailBy(t, host, member, gen, n, 100)
}

// dlrTailBy 每批连发 step 条再读回执。发送队列压小的用例要让 step 远小于队列帧数：房主连发而不读，
// 回执会堆在它自己的队列里，堆满了被断开的是房主，那不是要测的东西。
func dlrTailBy(t *testing.T, host, member *client, gen uint64, n, step int) {
	t.Helper()
	dlrSend(host, wire.DeliveryCheckpoint, gen, 0, wire.DeliveryMeta{}, "game-at-zero")
	dlrBarrier(host)
	for done := 0; done < n; {
		batch := min(step, n-done)
		for i := 1; i <= batch; i++ {
			dlrSend(host, wire.DeliveryEvent, gen, 0, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: fmt.Sprint("e", done+i)}, "turn")
		}
		for i := 1; i <= batch; i++ {
			if m := dlrReceipt(host, "committed"); m.Meta.Cursor != uint64(done+i) {
				t.Fatalf("commit %d answered %+v", done+i, m.Meta)
			}
			if m := dlrDown(member, wire.DeliveryEvent); m.Meta.Cursor != uint64(done+i) {
				t.Fatalf("live event %d arrived as %+v", done+i, m.Meta)
			}
		}
		done += batch
		dlrSend(member, wire.DeliveryApplied, gen, 0, wire.DeliveryMeta{Stream: "play", Cursor: uint64(done)}, "")
		dlrReceipt(member, "applied")
	}
}

// dlrAuthorityEvents 读恢复流上连续的权威事件 from..to；skip 列出的回执码允许穿插其间（返回是否见到）。
func dlrAuthorityEvents(t *testing.T, candidate *client, from, to int, skip string) (skipped bool) {
	t.Helper()
	for i := from; i <= to; {
		p := candidate.read()
		if p.MsgID != wire.RelayOpDeliveryDown {
			t.Fatalf("authority tail stopped before entry %d of %d: op=%d payload=%x", i, to, p.MsgID, p.Payload)
		}
		m, err := wire.DecodeDelivery(p.Payload)
		if err == nil && skip != "" && m.Kind == wire.DeliveryReceipt && m.Meta.Code == skip {
			skipped = true
			continue
		}
		if err != nil || m.Kind != wire.DeliveryEvent || m.Meta.Stream != "authority" || m.Meta.Code != "play" || m.Meta.Cursor != uint64(i) || m.Meta.Request != fmt.Sprint("e", i) {
			t.Fatalf("authority tail entry %d of %d: kind=%d %+v %v", i, to, m.Kind, m.Meta, err)
		}
		i++
	}
	return skipped
}

// dlrBoundaryReady 读追平边界并在该游标 Ready，得到房主身份。
func dlrBoundaryReady(t *testing.T, candidate *client, gen, epoch uint64, n int) {
	t.Helper()
	if m := dlrReceipt(candidate, "caught_up"); m.Meta.Cursor != uint64(n) || m.Meta.Stream != "authority" {
		t.Fatalf("boundary %+v, want %d", m.Meta, n)
	}
	dlrSend(candidate, wire.DeliveryReady, gen, epoch, wire.DeliveryMeta{Cursor: uint64(n)}, "")
	if p := candidate.read(); p.MsgID != wire.RelayOpHostChanged || p.Seq != candidate.slot {
		t.Fatalf("Ready at the boundary did not grant the host role: %+v", p)
	}
}

// dlrRestoreTail 以候选身份读完整段恢复流：检查点、连续的权威尾部 1..n、追平边界；之后 Ready 才得到房主身份。
func dlrRestoreTail(t *testing.T, candidate *client, gen, epoch uint64, n int) {
	t.Helper()
	if cp := dlrDown(candidate, wire.DeliveryCheckpoint); string(cp.Body) != "game-at-zero" || cp.Meta.Cursor != 0 || cp.Meta.Stream != "authority" {
		t.Fatalf("checkpoint %+v", cp.Meta)
	}
	dlrAuthorityEvents(t, candidate, 1, n, "")
	dlrBoundaryReady(t, candidate, gen, epoch, n)
}

func dlrTailHarness(t *testing.T, s delivery.Store, queueFrames int) *harness {
	return newHarness(t, false, func(c *relay.Config) {
		c.HostIdleTimeout = 30 * time.Second
		c.FramesPerSecond = 1 << 20 // 测的是恢复下发，不是上行限速
		c.SendQueueFrames = queueFrames
		c.DeliveryStore = s
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1<<wire.DeliveryIntent | 1<<wire.DeliveryEvent | 1<<wire.DeliveryLatest}}
	})
}

// 检查点之后的权威尾部不论多长，候选都能按序收齐并 Ready：尾部超过候选连接发送队列能容纳的帧数时，
// 服务端分页下发，不把候选当慢连接踢掉。1190 条接近这种小事件在一份镜像预算里放得下的上限（再多房主的提交
// 先得到 capacity）；64 帧队列对 1100 条是队列容量的 17 倍，证明能恢复的尾部长度不受队列容量限制。
func TestDeliveryRoomCandidateRestoresLongAuthorityTail(t *testing.T) {
	for _, tc := range []struct{ tail, queue int }{{800, 0}, {1100, 0}, {1190, 0}, {1100, 64}} {
		step := 100
		if tc.queue != 0 {
			step = tc.queue / 8
		}
		t.Run(fmt.Sprintf("transfer/tail=%d/queue=%d", tc.tail, tc.queue), func(t *testing.T) {
			h := dlrTailHarness(t, nil, tc.queue)
			host, _ := dlrConnect(h, "tail", "host", "session", 1)
			member, _ := dlrConnect(h, "tail", "member", "session", 1)
			host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
			dlrTailBy(t, host, member, 1, tc.tail, step)
			host.send(wire.FlagRelayControl, wire.RelayOpTransfer, member.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
			if p := member.read(); p.MsgID != wire.RelayOpYouAreHost {
				t.Fatalf("expected offer, got %+v", p)
			}
			dlrRestoreTail(t, member, 1, 1, tc.tail)
		})
		t.Run(fmt.Sprintf("takeover/tail=%d/queue=%d", tc.tail, tc.queue), func(t *testing.T) {
			store := delivery.NewMemoryStore()
			old := dlrTailHarness(t, store, tc.queue)
			host, _ := dlrConnect(old, "tail", "host", "recoverable", 1)
			member, _ := dlrConnect(old, "tail", "member", "recoverable", 1)
			host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
			dlrTailBy(t, host, member, 1, tc.tail, step)
			next := dlrTailHarness(t, store, tc.queue)
			candidate, w := dlrConnect(next, "tail", "member", "recoverable", 2)
			if w.Host || w.Epoch != 1 || candidate.slot != member.slot {
				t.Fatalf("takeover welcome %+v slot %d", w, candidate.slot)
			}
			if p := candidate.read(); p.MsgID != wire.RelayOpYouAreHost {
				t.Fatalf("expected offer, got %+v", p)
			}
			dlrRestoreTail(t, candidate, 2, 1, tc.tail)
		})
	}
}

// 候选在恢复流上发现缺口后，用保留流 authority 的 Resume 从自己已连续应用到的权威游标续读：服务端从该游标重放
// 权威尾部并重新给出追平边界。游标超出检查点..尾部时回答 gap(检查点游标)，不影响已给出的边界；不是当前候选的
// 连接读不到恢复流。
func TestDeliveryRoomCandidateResumesAuthorityTailFromItsCursor(t *testing.T) {
	const tail = 40
	h := dlrTailHarness(t, nil, 0)
	host, _ := dlrConnect(h, "resume", "host", "session", 1)
	member, _ := dlrConnect(h, "resume", "member", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
	dlrTail(t, host, member, 1, tail)
	host.send(wire.FlagRelayControl, wire.RelayOpTransfer, member.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
	if p := host.read(); p.MsgID != wire.RelayOpYouAreMember {
		t.Fatalf("expected demotion, got %+v", p)
	}
	if p := member.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	dlrDown(member, wire.DeliveryCheckpoint)
	dlrAuthorityEvents(t, member, 1, tail, "")
	if m := dlrReceipt(member, "caught_up"); m.Meta.Cursor != tail {
		t.Fatalf("boundary %+v", m.Meta)
	}

	dlrSend(member, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "authority", Cursor: 25}, "")
	dlrAuthorityEvents(t, member, 26, tail, "")
	if m := dlrReceipt(member, "caught_up"); m.Meta.Cursor != tail || m.Meta.Stream != "authority" {
		t.Fatalf("boundary after resume %+v", m.Meta)
	}
	dlrSend(member, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "authority", Cursor: tail + 1}, "")
	if m := dlrReceipt(member, "gap"); m.Meta.Stream != "authority" || m.Meta.Cursor != 0 {
		t.Fatalf("resume past the tail answered %+v", m.Meta)
	}
	dlrSend(host, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "authority"}, "")
	dlrReceipt(host, "rejected")
	// 游标已经在尾部：没有可重放的，立即重新给出边界。
	dlrSend(member, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "authority", Cursor: tail}, "")
	if m := dlrReceipt(member, "caught_up"); m.Meta.Cursor != tail || m.Meta.Stream != "authority" {
		t.Fatalf("resume at the tail answered %+v", m.Meta)
	}

	dlrSend(member, wire.DeliveryReady, 1, 1, wire.DeliveryMeta{Cursor: tail}, "")
	if p := member.read(); p.MsgID != wire.RelayOpHostChanged || p.Seq != member.slot {
		t.Fatalf("Ready at the boundary did not grant the host role: %+v", p)
	}
}

// 恢复流分页不放松 Ready 的围栏：候选读完第一页就在页尾游标 Ready，得到 not_ready；只有读到追平边界、
// 在边界游标上 Ready 才成为房主。64 帧队列时一页是 8 条。
func TestDeliveryRoomPagedRestoreRefusesReadyBeforeBoundary(t *testing.T) {
	const tail, page = 100, 8
	h := dlrTailHarness(t, nil, 64)
	host, _ := dlrConnect(h, "fence", "host", "session", 1)
	member, _ := dlrConnect(h, "fence", "member", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
	dlrTailBy(t, host, member, 1, tail, page)
	host.send(wire.FlagRelayControl, wire.RelayOpTransfer, member.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
	if p := member.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	dlrDown(member, wire.DeliveryCheckpoint)
	dlrAuthorityEvents(t, member, 1, page, "")
	dlrSend(member, wire.DeliveryReady, 1, 1, wire.DeliveryMeta{Cursor: page}, "")
	// 拒绝回执排在它被处理那一刻的队尾：可能穿插在后续页之间，也可能紧挨着追平边界。
	refused, boundary := dlrAuthorityEvents(t, member, page+1, tail, "not_ready"), false
	for !refused || !boundary {
		switch m := dlrDown(member, wire.DeliveryReceipt); {
		case m.Meta.Code == "not_ready" && !refused:
			refused = true
		case m.Meta.Code == "caught_up" && m.Meta.Cursor == tail && !boundary:
			boundary = true
		default:
			t.Fatalf("Ready at a page end: unexpected receipt %+v", m.Meta)
		}
	}
	dlrSend(member, wire.DeliveryReady, 1, 1, wire.DeliveryMeta{Cursor: tail}, "")
	if p := member.read(); p.MsgID != wire.RelayOpHostChanged || p.Seq != member.slot {
		t.Fatalf("Ready at the boundary did not grant the host role: %+v", p)
	}
}

// dlrTakeover 在旧 Relay 上留下检查点和 3 条权威尾部，再起一台新 Relay 接管同一个持久房间。
func dlrTakeover(t *testing.T, wait time.Duration) *harness {
	t.Helper()
	store := delivery.NewMemoryStore()
	old := dlrTailHarness(t, store, 0)
	host, _ := dlrConnect(old, "late", "host", "recoverable", 1)
	member, _ := dlrConnect(old, "late", "member", "recoverable", 1)
	host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
	dlrTail(t, host, member, 1, 3)
	return newHarness(t, false, func(c *relay.Config) {
		c.HostIdleTimeout = 30 * time.Second
		c.EmptyRoomTimeout = wait
		c.DeliveryStore = store
		c.DeliveryPolicies = map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1<<wire.DeliveryIntent | 1<<wire.DeliveryEvent | 1<<wire.DeliveryLatest}}
	})
}

// 可接管房在新 Relay 上恢复后，第一个连上的席位成为候选；它在别人到达前掉线，房间不能就此永久结束：
// 没有候选时在时限内等后来的席位，后到的席位照常拿到检查点和尾部并成为房主。
func TestDeliveryRoomRecoveredRoomWaitsForLateCandidate(t *testing.T) {
	next := dlrTakeover(t, time.Minute)
	first, _ := dlrConnect(next, "late", "member", "recoverable", 2)
	if p := first.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	_ = first.conn.Close()
	next.reports.wait(t, func(e relay.Report) bool { return e.Type == relay.EventMemberLeft && e.Account == "member" })

	late := next.raw()
	late.sendToken(dlrToken(next, "late", "host", "recoverable", 2))
	p := late.read()
	if p.MsgID != wire.RelayOpWelcome {
		t.Fatalf("the room ended when its only candidate dropped; a later seat got op=%d payload=%x", p.MsgID, p.Payload)
	}
	late.slot = p.Seq
	if p := late.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("the late seat was not offered the host role: %+v", p)
	}
	dlrRestoreTail(t, late, 2, 1, 3)
}

// 等候选有时限：超时没有席位到来，房间显式结束，之后同一房间不能再打开。
func TestDeliveryRoomRecoveredRoomEndsAfterCandidateWait(t *testing.T) {
	next := dlrTakeover(t, 50*time.Millisecond)
	first, _ := dlrConnect(next, "late", "member", "recoverable", 2)
	if p := first.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	_ = first.conn.Close()
	next.reports.wait(t, func(e relay.Report) bool { return e.Type == relay.EventClosed && e.Room == "late" })
	next.rejected(dlrToken(next, "late", "host", "recoverable", 2), wire.RelayReasonRoomNotFound)
}

// 检查点被接受时没有正向回执。承诺是：结果排在同一连接后续帧的应答之前——被拒的检查点先回 rejected 再回 Pong；
// 被接受的检查点直接回 Pong，此时可接管房的存储里已经是这份检查点（另一个实例接管时拿到它）。
func TestDeliveryRoomCheckpointOutcomePrecedesLaterReplies(t *testing.T) {
	s := delivery.NewMemoryStore()
	h := dlrHarness(t, s)
	host, _ := dlrConnect(h, "silent", "host", "recoverable", 1)
	peer, _ := dlrConnect(h, "silent", "peer", "recoverable", 1)
	host.expectMember(wire.RelayOpMemberJoined, peer.slot, wire.RelayReasonNone, "peer")
	ping := func() { host.send(wire.FlagRelayControl, wire.RelayOpPing, 0, []byte("after")) }

	dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{Cursor: 5}, "ahead-of-tail")
	ping()
	if m := dlrReceipt(host, "rejected"); m.Meta.Request != "" {
		t.Fatalf("refused checkpoint receipt %+v", m.Meta)
	}
	if p := host.read(); p.MsgID != wire.RelayOpPong {
		t.Fatalf("expected Pong after the refusal, got op=%d payload=%x", p.MsgID, p.Payload)
	}

	dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "game-at-zero")
	ping()
	if p := host.read(); p.MsgID != wire.RelayOpPong {
		t.Fatalf("an accepted checkpoint answered something before the later Pong: op=%d payload=%x", p.MsgID, p.Payload)
	}
	n := dlrHarness(t, s)
	candidate, _ := dlrConnect(n, "silent", "peer", "recoverable", 2)
	if p := candidate.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	if cp := dlrDown(candidate, wire.DeliveryCheckpoint); string(cp.Body) != "game-at-zero" {
		t.Fatalf("the store did not hold the accepted checkpoint: %+v %q", cp.Meta, cp.Body)
	}
}

// 账本跨房主任期保留，成员在换主之后把本地游标再确认一次（旧任期里发的那条可能没被收下）：已确认过的位置
// 回 applied，不是拒绝；仍带旧任期的确认回 stale；确认没下发过的位置才回 rejected。
func TestDeliveryRoomRepeatedAppliedAfterHostChange(t *testing.T) {
	h := dlrTailHarness(t, nil, 0)
	host, _ := dlrConnect(h, "reack", "host", "session", 1)
	next, _ := dlrConnect(h, "reack", "next", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, next.slot, wire.RelayReasonNone, "next")
	watcher, _ := dlrConnect(h, "reack", "watcher", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, watcher.slot, wire.RelayReasonNone, "watcher")
	dlrSend(host, wire.DeliveryCheckpoint, 1, 0, wire.DeliveryMeta{}, "game-at-zero")
	dlrBarrier(host)
	for i := 1; i <= 3; i++ {
		dlrSend(host, wire.DeliveryEvent, 1, 0, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: fmt.Sprint("e", i)}, "turn")
		dlrReceipt(host, "committed")
		for _, c := range []*client{next, watcher} {
			if m := dlrDown(c, wire.DeliveryEvent); m.Meta.Cursor != uint64(i) {
				t.Fatalf("live event %d arrived as %+v", i, m.Meta)
			}
		}
	}
	applied := func(epoch, cursor uint64, code string) wire.DeliveryMeta {
		t.Helper()
		dlrSend(watcher, wire.DeliveryApplied, 1, epoch, wire.DeliveryMeta{Stream: "play", Cursor: cursor}, "")
		m := dlrReceipt(watcher, code)
		if m.Meta.Request != "" {
			t.Fatalf("Applied(%d) in term %d answered %+v", cursor, epoch, m.Meta)
		}
		return m.Meta
	}
	if m := applied(0, 3, "applied"); m.Cursor != 3 {
		t.Fatalf("first confirmation %+v", m)
	}

	host.send(wire.FlagRelayControl, wire.RelayOpTransfer, next.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
	if p := next.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	dlrRestoreTail(t, next, 1, 1, 3)
	for {
		if p := watcher.read(); p.MsgID == wire.RelayOpHostChanged {
			break
		} else if p.MsgID == wire.RelayOpDeliveryDown {
			t.Fatalf("unexpected DL1 frame before the host change: %x", p.Payload)
		}
	}
	if m := applied(1, 3, "applied"); m.Cursor != 3 || m.Stream != "play" {
		t.Fatalf("the repeated confirmation in the new term answered %+v; want applied(play, 3)", m)
	}
	if m := applied(1, 2, "applied"); m.Cursor != 3 {
		t.Fatalf("an older confirmation answered %+v; want applied(play, 3)", m)
	}
	applied(0, 3, "stale")
	applied(1, 4, "rejected")
}

// 候选的 Resume 重放和第一次恢复一样按这条连接的发送队列分页：队列只有 16 帧（一页 2 条）时，从检查点游标
// 重读 100 条也收得齐，不会被当成慢连接踢掉。范围外的 Resume 在分页进行中得到 gap(检查点游标)：
// 不打断正在进行的分页，随后照常给出边界，在边界上 Ready 成功。
func TestDeliveryRoomCandidateResumeIsPagedAndGapLeavesRestoreAlone(t *testing.T) {
	const tail = 100
	h := dlrTailHarness(t, nil, 16)
	host, _ := dlrConnect(h, "repage", "host", "session", 1)
	member, _ := dlrConnect(h, "repage", "member", "session", 1)
	host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
	dlrTailBy(t, host, member, 1, tail, 2)
	host.send(wire.FlagRelayControl, wire.RelayOpTransfer, member.slot, wire.EncodeRelayTransfer(wire.RelayTransfer{}))
	if p := member.read(); p.MsgID != wire.RelayOpYouAreHost {
		t.Fatalf("expected offer, got %+v", p)
	}
	dlrDown(member, wire.DeliveryCheckpoint)
	dlrSend(member, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "authority", Cursor: tail + 1}, "")
	// gap 排在它被处理那一刻的队尾：可能穿插在页之间，也可能紧挨着边界。
	refused, boundary := dlrAuthorityEvents(t, member, 1, tail, "gap"), false
	for !refused || !boundary {
		switch m := dlrDown(member, wire.DeliveryReceipt); {
		case m.Meta.Code == "gap" && m.Meta.Stream == "authority" && m.Meta.Cursor == 0 && !refused:
			refused = true
		case m.Meta.Code == "caught_up" && m.Meta.Cursor == tail && !boundary:
			boundary = true
		default:
			t.Fatalf("out-of-range Resume during paging: unexpected receipt %+v", m.Meta)
		}
	}

	dlrSend(member, wire.DeliveryResume, 1, 1, wire.DeliveryMeta{Stream: "authority"}, "")
	dlrAuthorityEvents(t, member, 1, tail, "")
	dlrBoundaryReady(t, member, 1, 1, tail)
}
