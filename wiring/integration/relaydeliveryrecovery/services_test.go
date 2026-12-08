//go:build integration

package relaydeliveryrecovery

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	natsdriver "github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relayload"
	kitetcd "github.com/tjbdwanghaibo/roost-core/wiring/etcd"
	kitlobby "github.com/tjbdwanghaibo/roost-core/wiring/lobby"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	kitredis "github.com/tjbdwanghaibo/roost-core/wiring/redis"
	kitrelay "github.com/tjbdwanghaibo/roost-core/wiring/relay"
)

const (
	policy    = "score_v1"
	game      = "score"
	subject   = "private.drill.lobby"
	prefix    = "/private/drill/relays/"
	msgID     = 42
	childMode = "ROOST_DL1_DRILL_HELPER"
	keyEnv    = "ROOST_DL1_DRILL_TOKEN_KEY"
)

func digest() string { return delivery.PolicyDigest(map[uint32]uint32{msgID: 1 << wire.DeliveryEvent}) }

type launch struct{ Instance, Addr, NATS, Etcd, RedisAddr, RedisPassword, Bucket string }

// Relays are independent OS processes with production modules, not goroutines with two IDs.
// No other program is invoked with this helper's environment; settings arrive on its stdin.
func TestMain(m *testing.M) {
	if os.Getenv(childMode) == "1" {
		if err := runRelay(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runRelay() error {
	var l launch
	if err := json.NewDecoder(os.Stdin).Decode(&l); err != nil {
		return err
	}
	if l.NATS == "" || l.Etcd == "" || l.RedisAddr == "" || l.RedisPassword == "" || l.Addr == "" || l.Bucket == "" {
		return errors.New("empty dependency address or delivery bucket")
	}
	v := viper.New()
	v.Set("sid", 1)
	v.Set("server_type", "relay")
	v.Set("nats.url", l.NATS)
	v.Set("nats.prefix", "dl1drill")
	v.Set("etcd.endpoints", []string{l.Etcd})
	v.Set("redis.addr", l.RedisAddr)
	v.Set("redis.password", l.RedisPassword)
	v.Set("relay.listen", l.Addr)
	v.Set("relay.advertise_addr", l.Addr)
	v.Set("relay.instance", l.Instance)
	v.Set("relay.registry_prefix", prefix)
	v.Set("relay.registry_ttl", "2s")
	v.Set("relay.subject", subject)
	v.Set("relay.token_key_env", keyEnv)
	v.Set("relay.heartbeat_interval", "250ms")
	v.Set("relay.host_idle_timeout", "45s")
	v.Set("relay.host_ready_timeout", "30s")
	v.Set("relay.delivery_bucket", l.Bucket)
	// Read the nested whitelist through the same YAML path a deployed process uses.
	v.SetConfigType("yaml")
	if err := v.ReadConfig(strings.NewReader("relay:\n  delivery_policies:\n    " + policy + ":\n      '42': [event]\n")); err != nil {
		return err
	}
	r := app.NewRegistry(v)
	for _, mod := range []app.Mod{kitredis.NewRedisMod(), kitnats.NewNatsMod(nil), kitetcd.NewEtcdMod(kitetcd.WithoutServiceRegistration()), kitrelay.NewMod()} {
		if err := mod.Init(v); err != nil {
			return fmt.Errorf("%s init: %w", mod.Name(), err)
		}
		if err := mod.Provide(r); err != nil {
			return fmt.Errorf("%s provide: %w", mod.Name(), err)
		}
		if err := mod.Start(); err != nil {
			return fmt.Errorf("%s start: %w", mod.Name(), err)
		}
	}
	s := kitrelay.NewServer()
	if err := s.Init(r); err != nil {
		return err
	}
	return s.Serve(context.Background())
}

type relayProcess struct {
	*child
	ad lobby.Relay
}

func launchRelay(t *testing.T, name string, cl *cluster, db directoryDB, key, bucket string) relayProcess {
	t.Helper()
	addr := reserve(t)
	p := launch{Instance: name, Addr: addr.Addr().String(), NATS: cl.urls, Etcd: db.etcdEndpoint, RedisAddr: db.redisAddr, RedisPassword: db.redisPassword, Bucket: bucket}
	input, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), childMode + "=1", keyEnv + "=" + key}
	cmd.Stdin = bytes.NewReader(input)
	_ = addr.Close()
	c := spawn(t, name, cmd)
	directory := lobby.EtcdRelays{Client: db.etcd, Prefix: prefix, Loads: drillLoadStore(t, db)}
	var advert lobby.Relay
	until(t, "process-owned advertisement for "+name, func() error {
		select {
		case <-c.done:
			t.Fatalf("%s exited before advertising: %v", name, c.err)
		default:
		}
		ads, err := directory.Relays(t.Context())
		if err != nil {
			return err
		}
		for _, ad := range ads {
			if ad.Instance == name {
				if ad.TCPAddr != p.Addr || ad.BootID == "" || !slices.Contains(ad.DeliveryProfiles, "recoverable") || ad.DeliveryPolicies[policy] != digest() {
					t.Fatalf("%s invalid ad: %+v", name, ad)
				}
				// Exercise a real initial zero sample, not a tie with an unknown process.
				if !ad.RoomsKnown || ad.Rooms != 0 {
					return fmt.Errorf("no initial zero sample for %s", name)
				}
				advert = ad
				return nil
			}
		}
		return fmt.Errorf("not registered: %s", name)
	})
	t.Logf("%s pid=%d tcp=%s boot=%s", name, c.cmd.Process.Pid, advert.TCPAddr, advert.BootID)
	return relayProcess{c, advert}
}

// The account provider is the sole external-auth fixture. Lobby still authorizes each real
// HTTP request, signs rt2 itself, and verifies the Relay's NATS question against Redis.
type accounts map[string]string

func (a accounts) ValidateGameToken(_ context.Context, gt, g string) (string, error) {
	if v := a[gt]; v != "" && g == game {
		return v, nil
	}
	return "", lobby.ErrUnauthorized
}

type lobbySide struct {
	url   string
	rooms *lobby.RedisRooms
	asm   *natsdriver.Assembly
}

func newLobby(t *testing.T, cl *cluster, db directoryDB, key string, ids accounts) lobbySide {
	t.Helper()
	asm, err := natsdriver.Assemble(fnats.DefaultConfig(cl.urls), natsdriver.ClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		_ = asm.Close(ctx)
	})
	rooms, err := lobby.NewRedisRooms(db.redis, "private:{dl1drill}:rooms", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := lobby.New(lobby.Config{Games: map[string]lobby.GameRule{game: {MaxMembers: 2, Delivery: "recoverable", Policy: policy}}, Rooms: rooms, Relays: lobby.EtcdRelays{Client: db.etcd, Prefix: prefix, Loads: drillLoadStore(t, db)}, Tokens: ids, Commands: asm.Client, Subject: subject, RelayTokenKey: []byte(key), RelayTokenTTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	r := app.NewRegistry(viper.New())
	if err = r.Register(kitlobby.CapabilityName, &kitlobby.Lobby{Service: svc, Listen: "127.0.0.1:0", Subject: subject}); err != nil {
		t.Fatal(err)
	}
	if err = r.Register(mods.ModNats, asm.Client); err != nil {
		t.Fatal(err)
	}
	s := kitlobby.NewServer()
	if err = s.Init(r); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx) }()
	t.Cleanup(func() {
		cancel()
		stop, end := context.WithTimeout(context.Background(), 4*time.Second)
		defer end()
		_ = s.Shutdown(stop)
		select {
		case <-done:
		case <-stop.Done():
			t.Error("Lobby did not stop")
		}
	})
	until(t, "real Lobby HTTP listener", func() error {
		if s.Addr() != "" {
			return nil
		}
		select {
		case e := <-done:
			done <- e
			t.Fatalf("Lobby Serve: %v", e)
		default:
		}
		return errors.New("not listening")
	})
	return lobbySide{"http://" + s.Addr(), rooms, asm}
}

func drillLoadStore(t *testing.T, db directoryDB) *relayload.Store {
	t.Helper()
	store, err := relayload.New(db.redis, prefix)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

// Decoys have a live lease and a known zero sample so missing/incompatible capabilities,
// not missing load or a missing lease, are the reason they are skipped. Never edit a real ad.
func decoy(t *testing.T, db directoryDB, name string, profiles []string, fingerprint string) {
	t.Helper()
	l := reserve(t)
	ad := lobby.Relay{Instance: name, TCPAddr: l.Addr().String(), BootID: "test-" + name, DeliveryProfiles: profiles, DeliveryPolicies: map[string]string{policy: fingerprint}}
	b, err := json.Marshal(ad)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := db.etcd.Grant(t.Context(), 120)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.etcd.PutWithLease(t.Context(), prefix+name, string(b), lease); err != nil {
		t.Fatal(err)
	}
	if err = drillLoadStore(t, db).Write(t.Context(), relayload.Ref{Instance: name, Lease: lease}, 0, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
}
