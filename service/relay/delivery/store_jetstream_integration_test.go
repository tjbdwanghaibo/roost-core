//go:build integration

package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gonats "github.com/nats-io/nats.go"
	gojs "github.com/nats-io/nats.go/jetstream"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
)

// Explicit opt-in: starts three private nats-server processes on localhost,
// each with its own File directory. Never consumes a shared cluster URL/PID.
// ROOST_DELIVERY_STORE_R3_TEST=1 go test -tags integration -run '^TestDeliveryStoreRealR3$' ./service/relay/delivery
// This simulates losing a storage process/disk, not a datacenter power cut.
func TestDeliveryStoreRealR3(t *testing.T) {
	if os.Getenv("ROOST_DELIVERY_STORE_R3_TEST") != "1" {
		t.Skip("set ROOST_DELIVERY_STORE_R3_TEST=1 to start an isolated three-node File/R3 cluster")
	}
	if _, err := exec.LookPath("nats-server"); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	base := storeTestPorts(t)
	script, err := filepath.Abs("../../../scripts/nats-cluster.sh")
	if err != nil {
		t.Fatal(err)
	}
	cluster := func(args ...string) error {
		cmd := exec.Command(script, args...)
		cmd.Env = append(os.Environ(), "ROOST_NATS_CLUSTER_ROOT="+root, "ROOST_NATS_CLUSTER_PORT_BASE="+strconv.Itoa(base))
		out, e := cmd.CombinedOutput()
		if e != nil {
			return fmt.Errorf("private cluster %v: %w: %s", args, e, out)
		}
		return nil
	}
	t.Cleanup(func() {
		if err := cluster("stop"); err != nil {
			t.Error(err)
		}
	})
	if err = cluster("start"); err != nil {
		t.Fatal(err)
	}
	var urls []string
	for i := range 3 {
		urls = append(urls, fmt.Sprintf("nats://127.0.0.1:%d", base+i))
	}
	all := strings.Join(urls, ",")
	ctx := t.Context()
	log, closeFirst := storeTestClient(t, all)
	nc, err := gonats.Connect(all)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := gojs.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	const bucket = "DL1_R3"
	var store Store
	storeEventually(t, "initial R3 placement", func() error { var e error; store, e = NewJetStreamStore(ctx, log, bucket); return e })
	runStoreContract(t, store)
	t.Run("incompatibleBucketUnmodified", func(t *testing.T) {
		k, e := js.CreateKeyValue(ctx, gojs.KeyValueConfig{Bucket: "WRONG", Storage: gojs.MemoryStorage, Replicas: 1, History: 3})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = k.Put(ctx, "sentinel", []byte("protected")); e != nil {
			t.Fatal(e)
		}
		if got, e := NewJetStreamStore(ctx, log, "WRONG"); got != nil || e == nil {
			t.Fatalf("silently adopted incompatible bucket: %v, %v", got, e)
		}
		h, e := js.Stream(ctx, "KV_WRONG")
		if e != nil {
			t.Fatal(e)
		}
		actual := h.CachedInfo().Config
		v, e := k.Get(ctx, "sentinel")
		if e != nil || string(v.Value()) != "protected" || actual.Storage != gojs.MemoryStorage || actual.Replicas != 1 || actual.MaxMsgsPerSubject != 3 {
			t.Fatalf("bucket changed: %+v, %v", actual, e)
		}
	})
	t.Run("serverEnforcesQuotaNoEviction", func(t *testing.T) {
		s, e := openJetStreamStore(ctx, log, fnats.LogKVConfig{Bucket: "TINY", Replicas: 3, History: 1, MaxBytes: 3500, MaxValueSize: 1024})
		if e != nil {
			t.Fatal(e)
		}
		if _, e = s.Acquire(ctx, "ended", 1, "a", true); e != nil {
			t.Fatal(e)
		}
		if e = s.End(ctx, "ended", 1, 0, "a"); e != nil {
			t.Fatal(e)
		}
		v := bytes.Repeat([]byte("v"), 700)
		var confirmed []string
		var full error
		for n := range 20 {
			k := fmt.Sprint(n)
			if _, full = s.Acquire(ctx, k, 1, "a", true); full != nil {
				break
			}
			if _, full = s.Save(ctx, k, 1, 0, "a", v); full != nil {
				break
			}
			confirmed = append(confirmed, k)
		}
		if !errors.Is(full, ErrStoreCapacity) || len(confirmed) == 0 {
			t.Fatalf("expected explicit refusal after retaining keys %v, got %v", confirmed, full)
		}
		for _, k := range confirmed {
			r, e := s.Acquire(ctx, k, 1, "a", false)
			if e != nil || r.Revision != 1 || !bytes.Equal(r.Data, v) {
				t.Fatalf("evicted %s: %+v, %v", k, r, e)
			}
		}
		_, e = s.Acquire(ctx, "ended", 1, "a", true)
		expectStoreErr(t, e, ErrStoreEnded)
		t.Logf("DiscardNew refused growth after %d confirmed 700-byte snapshots; all and the tombstone retained", len(confirmed))
	})
	const room, owner = "cold-recovery", "old-writer"
	if _, err = store.Acquire(ctx, room, 1, owner, true); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Save(ctx, room, 1, 0, owner, []byte("acked-before-loss")); err != nil {
		t.Fatal(err)
	}
	// Hide only the successful R3 reply at the caller boundary. The next
	// process has no access to this shim or the original writer's memory.
	const ambiguous = "committed-reply-lost"
	if _, err = store.Acquire(ctx, ambiguous, 1, owner, true); err != nil {
		t.Fatal(err)
	}
	baseDB := store.(roomStore).db.(*jsStoreCAS)
	lost := *baseDB
	lost.kv = storeDropPubAck{baseDB.kv}
	if rev, e := (roomStore{&lost}).Save(ctx, ambiguous, 1, 0, owner, []byte("R3-before-ack")); rev != 0 || !errors.Is(e, ErrStoreOutcomeUnknown) {
		t.Fatalf("lost real R3 reply was not classified as unknown: %d, %v", rev, e)
	}
	var leader string
	storeEventually(t, "three distinct in-sync File replicas", func() error {
		h, e := js.Stream(ctx, "KV_"+bucket)
		if e != nil {
			return e
		}
		i := h.CachedInfo()
		c := i.Config
		if c.Storage != gojs.FileStorage || c.Replicas != 3 || c.MaxBytes != 1<<30 || c.MaxMsgSize != 768<<10 || c.Discard != gojs.DiscardNew || c.DiscardNewPerSubject || c.MaxAge != 0 || c.MaxMsgsPerSubject != 1 || i.Cluster == nil || len(i.Cluster.Replicas) != 2 {
			return fmt.Errorf("incorrect R3 bucket: %+v, cluster=%+v", c, i.Cluster)
		}
		names := map[string]bool{i.Cluster.Leader: true}
		for _, p := range i.Cluster.Replicas {
			if !p.Current || p.Offline || names[p.Name] {
				return fmt.Errorf("not synchronized: %+v", p)
			}
			names[p.Name] = true
		}
		leader = i.Cluster.Leader
		return nil
	})
	leaderNum, e := strconv.Atoi(strings.TrimPrefix(leader, "roostjs-n"))
	if e != nil || leaderNum < 1 || leaderNum > 3 {
		t.Fatalf("unknown private cluster node %q", leader)
	}
	closeFirst()
	if e = cluster("kill", strconv.Itoa(leaderNum)); e != nil {
		t.Fatal(e)
	}
	t.Logf("original client closed; killed File/R3 stream leader %s and will not restart it or reuse its disk", leader)
	var remaining []int
	var reachable []string
	for i, u := range urls {
		if i+1 != leaderNum {
			remaining = append(remaining, i+1)
			reachable = append(reachable, u)
		}
	}
	log2, closeSecond := storeTestClient(t, strings.Join(reachable, ","))
	var s2 Store
	storeEventually(t, "elect leader and reopen without original disk", func() error {
		var e error
		s2, e = NewJetStreamStore(ctx, log2, bucket)
		if e != nil {
			return e
		}
		r, e := s2.Acquire(ctx, room, 2, "new-writer", false)
		if e != nil {
			return e
		}
		if r.Generation != 2 || r.Revision != 1 || string(r.Data) != "acked-before-loss" {
			t.Fatalf("recovery rolled back acknowledged write: %+v", r)
		}
		return nil
	})
	reconfirmed, err := s2.Acquire(ctx, ambiguous, 2, "new-writer", false)
	if err != nil || reconfirmed.Revision != 1 || string(reconfirmed.Data) != "R3-before-ack" {
		t.Fatalf("real R3 commit with lost reply did not survive leader loss: %+v, %v", reconfirmed, err)
	}
	_, err = s2.Save(ctx, room, 1, 1, owner, []byte("stale"))
	expectStoreErr(t, err, ErrStoreFenced)
	expectStoreErr(t, s2.End(ctx, room, 1, 1, owner), ErrStoreFenced)
	if _, err = s2.Save(ctx, room, 2, 1, "new-writer", []byte("acked-by-survivors")); err != nil {
		t.Fatal(err)
	}
	// Now lose quorum: no success is permitted. Then cold-restart the other
	// two processes on their own disks; the original leader remains absent.
	if e = cluster("kill", strconv.Itoa(remaining[0])); e != nil {
		t.Fatal(e)
	}
	short, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	_, e = s2.Save(short, room, 2, 2, "new-writer", []byte("unavailable"))
	cancel()
	if e == nil {
		t.Fatal("claimed success without a quorum")
	}
	t.Logf("loss of quorum returned no success: %v", e)
	closeSecond()
	if e = cluster("kill", strconv.Itoa(remaining[1])); e != nil {
		t.Fatal(e)
	}
	for _, n := range remaining {
		if e = cluster("restart", strconv.Itoa(n)); e != nil {
			t.Fatal(e)
		}
	}
	// A newly started server may not yet accept sockets. Use a new connection
	// after startup, not cached records from before the outage.
	storeEventually(t, "survivor listener", func() error {
		c, e := net.DialTimeout("tcp", strings.TrimPrefix(reachable[0], "nats://"), time.Second)
		if e == nil {
			c.Close()
		}
		return e
	})
	log3, _ := storeTestClient(t, strings.Join(reachable, ","))
	storeEventually(t, "cold restart with original disk absent", func() error {
		s, e := NewJetStreamStore(ctx, log3, bucket)
		if e != nil {
			return e
		}
		r, e := s.Acquire(ctx, room, 3, "cold-writer", false)
		if e != nil {
			return e
		}
		// A timeout is not a negative ack: an in-flight old CAS could have
		// committed on quorum restoration. Either answer must include revision
		// 2; do not silently roll a confirmed result back to revision 1.
		if !(r.Revision == 2 && string(r.Data) == "acked-by-survivors" || r.Revision == 3 && string(r.Data) == "unavailable") {
			t.Fatalf("cold restart unrecognised state: %+v", r)
		}
		_, e = s.Acquire(ctx, "room.*/现场#one", 1, "relay-a", true)
		if !errors.Is(e, ErrStoreEnded) {
			t.Fatalf("lost end marker after cold restart: %v", e)
		}
		t.Logf("cold recovered generation %d, revision %d; ended room remained ended", r.Generation, r.Revision)
		return nil
	})
}

type storeDropPubAck struct{ fnats.LogKV }

func (s storeDropPubAck) Update(ctx context.Context, key string, value []byte, seq uint64) (uint64, error) {
	if _, err := s.LogKV.Update(ctx, key, value, seq); err != nil {
		return 0, err
	}
	return 0, context.DeadlineExceeded
}

func storeTestClient(t *testing.T, urls string) (fnats.JetStreamLog, func()) {
	t.Helper()
	cfg := fnats.DefaultConfig(urls)
	cfg.ReconnectWait = 50 * time.Millisecond
	c, e := driver.NewClient(cfg, driver.ClientOptions{})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(c.Close)
	j, e := driver.NewJetStreamClient(c)
	if e != nil {
		t.Fatal(e)
	}
	log, e := driver.NewJetStreamLog(j)
	if e != nil {
		t.Fatal(e)
	}
	return log, c.Close
}
func storeEventually(t *testing.T, why string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(40 * time.Second)
	for {
		e := check()
		if e == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", why, e)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// scripts/nats-cluster.sh needs three consecutive ports in each of its
// client, route and monitoring ranges. Don't start a process on occupied ports.
func storeTestPorts(t *testing.T) int {
	t.Helper()
	for range 50 {
		base := 31000 + rand.IntN(20000)
		var held []net.Listener
		for _, off := range []int{0, 1, 2, 1000, 1001, 1002, 3000, 3001, 3002} {
			l, e := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", base+off))
			if e != nil {
				break
			}
			held = append(held, l)
		}
		for _, l := range held {
			l.Close()
		}
		if len(held) == 9 {
			return base
		}
	}
	t.Fatal("no free port ranges for private R3 cluster")
	return 0
}
