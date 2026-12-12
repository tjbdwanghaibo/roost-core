// Package routetest starts a private loopback-only nats-server with per-process ACLs for integration tests.
// Production wiring/fpsroute never starts a broker or binds any socket.
package routetest

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

type user struct {
	Name        string `json:"user"`
	Pass        string `json:"password"`
	Permissions struct {
		Pub []string `json:"publish"`
		Sub []string `json:"subscribe"`
	} `json:"permissions"`
}
type Broker struct {
	URL   string
	users map[fpsroute.Peer]user
}

// Start needs nats-server on PATH. Without it the calling test is skipped, as the other
// self-launched real-binary suites (etcd, mongod) do; it never substitutes a mock broker.
func Start(t testing.TB, configs ...fpsroute.Config) *Broker {
	t.Helper()
	bin, err := exec.LookPath("nats-server")
	if err != nil {
		t.Skip("nats-server binary not on PATH; the private-ACL broker test is skipped (install nats-server to run it)")
	}
	dir := t.TempDir()
	b := &Broker{users: map[fpsroute.Peer]user{}}
	var users []user
	for i, c := range configs {
		if _, ok := b.users[c.Local]; ok {
			t.Fatal("duplicate test process identity")
		}
		p, s, e := fpsroute.Permissions(c)
		if e != nil {
			t.Fatal(e)
		}
		var secret [24]byte
		if _, e := rand.Read(secret[:]); e != nil {
			t.Fatal(e)
		}
		u := user{Name: fmt.Sprintf("proc%d", i), Pass: hex.EncodeToString(secret[:])}
		u.Permissions.Pub = p
		u.Permissions.Sub = s
		users = append(users, u)
		b.users[c.Local] = u
	}
	cfg := map[string]any{"listen": "127.0.0.1:-1", "max_payload": 2 << 20, "authorization": map[string]any{"users": users}}
	if len(users) == 0 {
		t.Fatal("empty broker ACL")
	}
	raw, e := json.Marshal(cfg)
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(dir, "nats.conf")
	if e = os.WriteFile(file, raw, 0600); e != nil {
		t.Fatal(e)
	}
	cmd := exec.Command(bin, "-c", file, "--ports_file_dir", dir)
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	ports := filepath.Join(dir, fmt.Sprintf("nats-server_%d.ports", cmd.Process.Pid))
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		var info struct {
			NATS []string `json:"nats"`
		}
		raw, err := os.ReadFile(ports)
		if err == nil && json.Unmarshal(raw, &info) == nil && len(info.NATS) == 1 && strings.HasPrefix(info.NATS[0], "nats://127.0.0.1:") {
			b.URL = info.NATS[0]
			return b
		}
		select {
		case <-done:
			t.Fatal("private test broker exited during startup")
		case <-time.After(time.Millisecond * 10):
		}
	}
	t.Fatal("private test broker did not publish a loopback address")
	return nil
}

// Credentials returns one private test identity for launching that peer in another OS process.
// Hand it over through a private pipe; never log it or put it on the command line.
func (b *Broker) Credentials(t testing.TB, peer fpsroute.Peer) (name, pass string) {
	t.Helper()
	u, ok := b.users[peer]
	if !ok {
		t.Fatal("unprovisioned test peer")
	}
	return u.Name, u.Pass
}

func (b *Broker) Connect(t testing.TB, peer fpsroute.Peer, opts ...nats.Option) *nats.Conn {
	t.Helper()
	u, ok := b.users[peer]
	if !ok {
		t.Fatal("unprovisioned test peer")
	}
	opts = append(opts, nats.UserInfo(u.Name, u.Pass), nats.NoReconnect(), nats.FlusherTimeout(25*time.Millisecond), nats.Timeout(time.Second))
	nc, err := nats.Connect(b.URL, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	return nc
}
