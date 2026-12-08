//go:build integration

// Package relaydeliveryrecovery runs a process-death drill, never against an existing service.
package relaydeliveryrecovery

import (
	"context"
	"crypto/rand"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	etcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd/driver"
	fredis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis"
	redis "github.com/tjbdwanghaibo/roost-core/infra/storage/redis/driver"
)

// Keep the descriptors until the corresponding child needs to bind them. No default
// URL/port, pre-existing stream or caller-supplied dependency endpoint is accepted.
type reserved struct{ net.Listener }

func reserve(t *testing.T) reserved {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return reserved{l}
}

type child struct {
	cmd  *exec.Cmd
	done chan struct{}
	err  error // written before done closes
	log  string
}

func spawn(t *testing.T, label string, cmd *exec.Cmd) *child {
	t.Helper()
	dir := t.TempDir()
	f, err := os.Create(filepath.Join(dir, "process.log"))
	if err != nil {
		t.Fatal(err)
	}
	p := &child{cmd: cmd, done: make(chan struct{}), log: f.Name()}
	cmd.Stdout, cmd.Stderr, cmd.Dir = f, f, dir
	if err := cmd.Start(); err != nil {
		_ = f.Close()
		t.Fatalf("%s: %v", label, err)
	}
	_ = f.Close()
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = cmd.Process.Kill()
			<-p.done
		}
		if t.Failed() {
			data, _ := os.ReadFile(p.log)
			if len(data) > 3500 {
				data = data[len(data)-3500:]
			}
			t.Logf("%s pid=%d log tail:\n%s", label, cmd.Process.Pid, data)
		}
	})
	return p
}

func (p *child) kill(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatalf("could not crash the original child pid=%d: %v", p.cmd.Process.Pid, err)
	}
	select {
	case <-p.done:
	case <-time.After(4 * time.Second):
		t.Fatal("original child not reaped")
	}
	status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("original child did not die of SIGKILL: %v (%v)", p.cmd.ProcessState, p.err)
	}
}

func until(t *testing.T, stage string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", stage, err)
		}
		time.Sleep(80 * time.Millisecond)
	}
}

type cluster struct {
	urls, name string
	nodes      []string
	nc         *nats.Conn
	js         nats.JetStreamContext
}

func newCluster(t *testing.T) *cluster {
	t.Helper()
	const count = 3
	c := &cluster{name: "DL" + strings.ToUpper(rand.Text()[:10])}
	var clients, routes [count]reserved
	var routeURLs, urls []string
	for i := range count {
		clients[i], routes[i] = reserve(t), reserve(t)
		routeURLs = append(routeURLs, "nats-route://"+routes[i].Addr().String())
		urls = append(urls, "nats://"+clients[i].Addr().String())
	}
	for i := range count {
		name := fmt.Sprintf("%s-%d", c.name, i+1)
		c.nodes = append(c.nodes, name)
		peers := append([]string{}, routeURLs[:i]...)
		peers = append(peers, routeURLs[i+1:]...)
		dir := t.TempDir()
		conf := fmt.Sprintf(`server_name: %q
listen: %q
max_payload: 8MB
jetstream { store_dir: %q, max_file_store: 2GB, max_memory_store: 64MB, sync_interval: always }
cluster { name: %q, listen: %q, routes: [%s] }
`, name, clients[i].Addr().String(), filepath.Join(dir, "data"), c.name, routes[i].Addr().String(), fmt.Sprintf("%q,%q", peers[0], peers[1]))
		path := filepath.Join(dir, "server.conf")
		if err := os.WriteFile(path, []byte(conf), 0600); err != nil {
			t.Fatal(err)
		}
		_ = clients[i].Close()
		_ = routes[i].Close()
		spawn(t, name, exec.Command("nats-server", "-c", path))
	}
	for i, url := range urls {
		until(t, "start isolated "+c.nodes[i], func() error {
			nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(time.Second))
			if err != nil {
				return err
			}
			defer nc.Close()
			if nc.ConnectedServerName() != c.nodes[i] || nc.ConnectedClusterName() != c.name {
				return fmt.Errorf("unexpected server/cluster %q/%q", nc.ConnectedServerName(), nc.ConnectedClusterName())
			}
			return nil
		})
	}
	var err error
	c.urls = strings.Join(urls, ",")
	c.nc, err = nats.Connect(c.urls, nats.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.nc.Close)
	c.js, err = c.nc.JetStream(nats.MaxWait(2 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	until(t, "elect fresh JetStream meta leader", func() error {
		info, err := c.js.AccountInfo()
		if err != nil {
			return err
		}
		if info.Streams != 0 {
			return fmt.Errorf("expected an empty private account, found %d streams", info.Streams)
		}
		return nil
	})
	t.Logf("private NATS cluster=%s clients=%s, empty account", c.name, c.urls)
	return c
}

// Inspect the actual delivery stream, not just requested replica settings or a probe stream.
func (c *cluster) requireFileR3(t *testing.T, stream string) {
	t.Helper()
	until(t, "verify actual three-node File stream "+stream, func() error {
		i, err := c.js.StreamInfo(stream)
		if err != nil {
			return err
		}
		if i.Config.Storage != nats.FileStorage || i.Config.Replicas != 3 || i.Cluster == nil || i.Cluster.Name != c.name || i.State.Msgs == 0 {
			return fmt.Errorf("storage=%v replicas=%d cluster=%+v messages=%d", i.Config.Storage, i.Config.Replicas, i.Cluster, i.State.Msgs)
		}
		names := []string{i.Cluster.Leader}
		for _, r := range i.Cluster.Replicas {
			if !r.Current || r.Offline {
				return fmt.Errorf("replica not current: %+v", r)
			}
			names = append(names, r.Name)
		}
		sort.Strings(names)
		if strings.Join(names, ",") != strings.Join(c.nodes, ",") {
			return fmt.Errorf("wrong replica set %v", names)
		}
		t.Logf("%s: File replicas=3 leader=%s current=%v messages=%d", stream, i.Cluster.Leader, names, i.State.Msgs)
		return nil
	})
}

type directoryDB struct {
	etcdEndpoint, redisAddr, redisPassword string
	etcd                                   *etcd.Client
	redis                                  fredis.IRedis
}

func newDirectoryDB(t *testing.T) directoryDB {
	t.Helper()
	client, peer := reserve(t), reserve(t)
	addr := client.Addr().String()
	clientURL, peerURL := "http://"+addr, "http://"+peer.Addr().String()
	name := "directory-" + rand.Text()[:8]
	cmd := exec.Command("etcd", "--name", name, "--data-dir", t.TempDir(), "--listen-client-urls", clientURL, "--advertise-client-urls", clientURL, "--listen-peer-urls", peerURL, "--initial-advertise-peer-urls", peerURL, "--initial-cluster", name+"="+peerURL, "--initial-cluster-token", rand.Text(), "--log-level", "error")
	// Never inherit deployment ETCD_* flags (including extra listeners and discovery).
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	_ = client.Close()
	_ = peer.Close()
	spawn(t, "private etcd", cmd)
	e, err := etcd.NewClient(fetcd.DefaultConfig([]string{addr}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.Close() })
	until(t, "private etcd singleton identity", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		info, err := e.Raw().MemberList(ctx)
		if err != nil {
			return err
		}
		if len(info.Members) != 1 || info.Members[0].Name != name {
			return fmt.Errorf("unexpected etcd cluster")
		}
		return nil
	})
	rp := reserve(t)
	raddr := rp.Addr().String()
	pw := rand.Text()
	cmd = exec.Command("redis-server", "--bind", "127.0.0.1", "--port", fmt.Sprint(rp.Addr().(*net.TCPAddr).Port), "--protected-mode", "yes", "--requirepass", pw, "--dir", t.TempDir(), "--save", "", "--appendonly", "no", "--daemonize", "no")
	_ = rp.Close()
	spawn(t, "private redis", cmd)
	cfg := fredis.DefaultConfig(raddr)
	cfg.Password = pw
	r, err := redis.NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	until(t, "private Redis auth", func() error {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		return r.Ping(ctx)
	})
	return directoryDB{etcdEndpoint: addr, redisAddr: raddr, redisPassword: pw, etcd: e, redis: r}
}
