//go:build integration

package relay_test

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	gonats "github.com/nats-io/nats.go"
	gojs "github.com/nats-io/nats.go/jetstream"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	"github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
)

// 显式开启：ROOST_RELAY_DL1_NATS_URL 指向一个至少三节点、开了 JetStream 的 NATS 集群（逗号分隔多个地址）。
// 测试只用自己新建的桶（名字带进程号和时间），结束时删掉，不碰集群上别的流。
//
//	ROOST_RELAY_DL1_NATS_URL=nats://... go test -tags integration -run '^TestDeliveryRoomTakeoverOnJetStream$' ./service/relay
//
// 换一台 Relay 接管可接管房时，检查点、权威尾部和席位都来自 JetStream 里的房间镜像，不来自进程内存。
func TestDeliveryRoomTakeoverOnJetStream(t *testing.T) {
	urls := os.Getenv("ROOST_RELAY_DL1_NATS_URL")
	if urls == "" {
		t.Skip("set ROOST_RELAY_DL1_NATS_URL to a three-node JetStream cluster")
	}
	cfg := fnats.DefaultConfig(urls)
	c, err := driver.NewClient(cfg, driver.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	j, err := driver.NewJetStreamClient(c)
	if err != nil {
		t.Fatal(err)
	}
	log, err := driver.NewJetStreamLog(j)
	if err != nil {
		t.Fatal(err)
	}
	bucket := fmt.Sprintf("DL1_ROOM_IT_%d_%d", os.Getpid(), time.Now().UnixNano())
	store, err := delivery.NewJetStreamStore(t.Context(), log, bucket)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// t.Context() 在清理阶段已经取消，删桶用自己的期限。
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		nc, e := gonats.Connect(urls)
		if e != nil {
			t.Errorf("bucket %s left behind: %v", bucket, e)
			return
		}
		defer nc.Close()
		js, e := gojs.New(nc)
		if e == nil {
			var h gojs.Stream
			if h, e = js.Stream(ctx, "KV_"+bucket); e == nil {
				info := h.CachedInfo()
				t.Logf("room images went to a %d-replica %v stream: %d writes, %d bytes kept", info.Config.Replicas, info.Config.Storage, info.State.LastSeq, info.State.Bytes)
				e = js.DeleteKeyValue(ctx, bucket)
			}
		}
		if e != nil {
			t.Errorf("bucket %s left behind: %v", bucket, e)
		}
	})

	// 尾部 300 条、队列 64 帧：尾部是队列容量的四倍多，恢复流必须分页；镜像每次提交整份写入 JetStream。
	t.Run("pagedTail", func(t *testing.T) {
		const tail, queue = 300, 64
		old := dlrTailHarness(t, store, queue)
		host, _ := dlrConnect(old, "js-tail", "host", "recoverable", 1)
		member, _ := dlrConnect(old, "js-tail", "member", "recoverable", 1)
		host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
		dlrTailBy(t, host, member, 1, tail, queue/8)
		next := dlrTailHarness(t, store, queue)
		candidate, w := dlrConnect(next, "js-tail", "member", "recoverable", 2)
		if w.Host || w.Epoch != 1 || candidate.slot != member.slot {
			t.Fatalf("takeover welcome %+v slot %d", w, candidate.slot)
		}
		if p := candidate.read(); p.MsgID != wire.RelayOpYouAreHost {
			t.Fatalf("expected offer, got %+v", p)
		}
		dlrDown(candidate, wire.DeliveryCheckpoint)
		dlrAuthorityEvents(t, candidate, 1, tail, "")
		if m := dlrReceipt(candidate, "caught_up"); m.Meta.Cursor != tail {
			t.Fatalf("boundary %+v", m.Meta)
		}
		// 候选从自己的游标续读，再在边界上 Ready；新房主的提交继续写进同一个桶。
		dlrSend(candidate, wire.DeliveryResume, 2, 1, wire.DeliveryMeta{Stream: "authority", Cursor: tail - 20}, "")
		dlrAuthorityEvents(t, candidate, tail-19, tail, "")
		dlrBoundaryReady(t, candidate, 2, 1, tail)
		if m := dlrReceipt(candidate, "reset"); m.Meta.Stream != "play" || m.Meta.Cursor != tail {
			t.Fatalf("seat debt boundary %+v", m.Meta)
		}
		dlrSend(candidate, wire.DeliveryEvent, 2, 1, wire.DeliveryMeta{Msg: dlrMsg, Stream: "play", Request: "after"}, "next")
		if m := dlrReceipt(candidate, "committed"); m.Meta.Cursor != tail+1 {
			t.Fatalf("new host commit %+v", m.Meta)
		}
	})

	// 第一个候选在别人到达前掉线，后到的席位照常从 JetStream 里的镜像恢复并成为房主。
	t.Run("lateCandidate", func(t *testing.T) {
		policies := map[string]map[uint32]uint32{"game-v1": {dlrMsg: 1<<wire.DeliveryIntent | 1<<wire.DeliveryEvent | 1<<wire.DeliveryLatest}}
		old := dlrTailHarness(t, store, 0)
		host, _ := dlrConnect(old, "js-late", "host", "recoverable", 1)
		member, _ := dlrConnect(old, "js-late", "member", "recoverable", 1)
		host.expectMember(wire.RelayOpMemberJoined, member.slot, wire.RelayReasonNone, "member")
		dlrTail(t, host, member, 1, 3)
		next := newHarness(t, false, func(c *relay.Config) {
			c.HostIdleTimeout = 30 * time.Second
			c.EmptyRoomTimeout = time.Minute
			c.DeliveryStore = store
			c.DeliveryPolicies = policies
		})
		first, _ := dlrConnect(next, "js-late", "member", "recoverable", 2)
		if p := first.read(); p.MsgID != wire.RelayOpYouAreHost {
			t.Fatalf("expected offer, got %+v", p)
		}
		_ = first.conn.Close()
		next.reports.wait(t, func(e relay.Report) bool { return e.Type == relay.EventMemberLeft && e.Account == "member" })
		late, _ := dlrConnect(next, "js-late", "host", "recoverable", 2)
		if p := late.read(); p.MsgID != wire.RelayOpYouAreHost {
			t.Fatalf("the late seat was not offered the host role: %+v", p)
		}
		dlrRestoreTail(t, late, 2, 1, 3)
	})
}
