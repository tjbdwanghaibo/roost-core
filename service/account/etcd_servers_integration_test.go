//go:build integration

package account

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	"github.com/tjbdwanghaibo/roost-core/infra/network/etcd/driver"
)

// Isolated node: ephemeral loopback ports, small backend quota, no external cluster or credentials.
// Launch twice with the same endpoint and data directory to test an actual process restart.
func directoryEtcdNode(t *testing.T) func() (*driver.Client, func()) {
	t.Helper()
	binary, err := exec.LookPath("etcd")
	if err != nil {
		t.Skip("install the etcd binary to run the persistent directory integration test")
	}
	urls := make([]string, 2)
	var reserved []net.Listener
	for i := range urls {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		reserved = append(reserved, l)
		urls[i] = "http://" + l.Addr().String()
	}
	for _, l := range reserved {
		_ = l.Close()
	}
	dir := t.TempDir()
	return func() (*driver.Client, func()) {
		t.Helper()
		cmd := exec.Command(binary, "--name", "directory", "--data-dir", dir,
			"--listen-client-urls", urls[0], "--advertise-client-urls", urls[0],
			"--listen-peer-urls", urls[1], "--initial-advertise-peer-urls", urls[1],
			"--initial-cluster", "directory="+urls[1], "--quota-backend-bytes", "16777216", "--log-level", "error")
		cmd.Stderr = os.Stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		// A restart explicitly simulates process loss. Ordinary cleanup gives this
		// test's child time to stop gracefully; both paths wait for its exit.
		var once sync.Once
		stop := func(signal os.Signal) {
			once.Do(func() {
				fallback := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
				defer fallback.Stop()
				_ = cmd.Process.Signal(signal)
				_ = cmd.Wait()
			})
		}
		t.Cleanup(func() { stop(os.Interrupt) })
		client, err := driver.NewClient(fetcd.DefaultConfig(urls[:1]))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
		defer cancel()
		if _, err := client.Get(ctx, "/ready-probe"); !errors.Is(err, fetcd.ErrKeyNotFound) {
			t.Fatalf("isolated etcd did not become readable: %v", err)
		}
		return client, func() { _ = client.Close(); stop(os.Kill) }
	}
}

func TestRealEtcdServerDirectorySurvivesLeaseExpiryAndNodeRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	start := directoryEtcdNode(t)
	client, stop := start()
	const prefix = "/tenant//servers:" // 原样拼接，不清理路径，也不加分隔符。
	_, _, base := newService(t)
	open := func(c fetcd.IEtcd) *Service {
		cfg := base
		var err error
		cfg.Servers, err = NewEtcdServers(c, prefix)
		if err != nil {
			t.Fatal(err)
		}
		s, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b := open(client), open(client)
	const count = 8
	gate := make(chan struct{})
	errs := make(chan error, count)
	for id := int32(1); id <= count; id++ {
		go func() {
			<-gate
			s := []*Service{a, b}[id%2]
			_, err := s.UpsertServer(ctx, GameServer{ID: id, Name: fmt.Sprintf("s%d", id), Region: "east"})
			errs <- err
		}()
	}
	close(gate)
	for range count {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	mustMerge(t, a, 1, 2)
	mustMerge(t, b, 2, 3)
	if _, err := a.UpsertServer(ctx, GameServer{ID: 1, Name: "renamed", Region: "west", Status: ServerClosed}); err != nil {
		t.Fatal(err)
	}
	before, err := b.ListServers(ctx)
	if err != nil || len(before) != count {
		t.Fatalf("directory after concurrent registrations: %+v %v", before, err)
	}
	for i, card := range before {
		if card.ID != int32(i+1) {
			t.Fatalf("missing or duplicate card: %+v", before)
		}
	}
	if before[0].MergedInto != 3 || before[1].MergedInto != 3 || before[2].MergedInto != 0 || !slices.Equal(before[2].MergedFrom, []int32{1, 2}) || before[0].MergeNote != mergeNote || before[0].Name != "renamed" {
		t.Fatalf("flattened cards after upsert: %+v", before[:3])
	}
	if got, err := a.servingServer(ctx, 1); err != nil || got != 3 {
		t.Fatalf("one-hop resolution: %d %v", got, err)
	}
	if err := b.serverAcceptsNewRoles(ctx, 1); !errors.Is(err, ErrServerClosed) {
		t.Fatalf("merged sid admitted: %v", err)
	}
	if err := b.serverAcceptsNewRoles(ctx, 3); err != nil {
		t.Fatalf("serving sid rejected: %v", err)
	}
	index, found, err := a.cfg.Servers.Get(ctx, 0)
	if err != nil || !found || !slices.Equal(index.Value.Listed, []int32{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("index: %+v %v %v", index, found, err)
	}
	for i := 0; i <= count; i++ {
		kv, err := client.Get(ctx, fmt.Sprintf("%s%d", prefix, i))
		if err != nil || kv == nil || kv.Lease != 0 {
			t.Fatalf("persistent key %d: %+v %v", i, kv, err)
		}
	}
	lease, err := client.Grant(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	const transient = "/tenant/endpoints/3"
	if err := client.PutWithLease(ctx, transient, "address", lease); err != nil {
		t.Fatal(err)
	}
	if kv, err := client.Get(ctx, transient); err != nil || kv.Lease != lease {
		t.Fatalf("lease fixture: %+v %v", kv, err)
	}
	for {
		_, err := client.Get(ctx, transient)
		if errors.Is(err, fetcd.ErrKeyNotFound) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if after, err := a.ListServers(ctx); err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("cards changed with lease expiry: %+v %v", after, err)
	}
	stop() // Kill and wait for the etcd process; no live client or in-process store is reused.
	client, _ = start()
	a = open(client)
	after, err := a.ListServers(ctx)
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatalf("cards after process restart: %+v %v", after, err)
	}
	if got, ok, err := a.cfg.Servers.Get(ctx, 0); err != nil || !ok || !reflect.DeepEqual(got, index) {
		t.Fatalf("index after restart: %+v %v %v", got, ok, err)
	}
	// GetServer is the unmodified ServingGuard input: the merged sid must still report its host after restart.
	if got, err := a.GetServer(ctx, 1); err != nil || got.MergedInto != 3 {
		t.Fatalf("startup guard input: %+v %v", got, err)
	}
	if _, err := a.UnmergeServer(ctx, 1, "rollback"); err != nil {
		t.Fatal(err)
	}
	if card, err := a.GetServer(ctx, 1); err != nil || card.MergedInto != 0 || card.Status != ServerClosed {
		t.Fatalf("unmerged source: %+v %v", card, err)
	}
	if card, err := a.GetServer(ctx, 3); err != nil || !slices.Equal(card.MergedFrom, []int32{2}) {
		t.Fatalf("unmerged host: %+v %v", card, err)
	}
	// At the last slot, the check and sorted-set insertion must be one CAS: exactly one new sid fits.
	ids := make([]int32, MaxServers-1)
	for i := range ids {
		ids[i] = int32(i + 1)
	}
	if _, _, err := a.cfg.Servers.Update(ctx, 0, func(GameServer, bool) (GameServer, bool, error) { return GameServer{Listed: ids}, true, nil }); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int32{MaxServers, MaxServers + 1} {
		go func() { _, err := a.UpsertServer(ctx, GameServer{ID: id}); errs <- err }()
	}
	wins, full := 0, 0
	for range 2 {
		switch err := <-errs; {
		case err == nil:
			wins++
		case errors.Is(err, ErrRangeInvalid):
			full++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || full != 1 {
		t.Fatalf("last slot: successes=%d refusals=%d", wins, full)
	}
	if got, found, err := a.cfg.Servers.Get(ctx, 0); err != nil || !found || len(got.Value.Listed) != MaxServers {
		t.Fatalf("full index: count=%d found=%v err=%v", len(got.Value.Listed), found, err)
	}
}
