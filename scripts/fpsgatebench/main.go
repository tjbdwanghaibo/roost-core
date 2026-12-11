// fpsgatebench runs private loopback benchmark roles. Never point it at a deployed Gate.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

// Only the private build can set this; the regular runner must not silently
// spend a whole trial producing no stage evidence.
const slowTraceBuild = false

type interval struct{ StartNS, EndNS int64 }
type benchState struct {
	win                       atomic.Pointer[interval]
	capacityNode              atomic.Pointer[fpsroute.Node]
	warmSnapshot, endSnapshot atomic.Pointer[capacitySample]
	rx, tx, rxAll, txAll      atomic.Uint64
	catalog                   *sessroute.Catalog
	wireSeconds               []wireSecond
}
type capacitySample struct {
	UnixNS int64
	Stats  fpsroute.CapacityStats
}

func (s *benchState) sampleCapacity(dst *atomic.Pointer[capacitySample]) {
	if dst.Load() != nil {
		return
	}
	if n := s.capacityNode.Load(); n != nil {
		dst.Store(&capacitySample{time.Now().UnixNano(), n.CapacityStats()})
	}
}

type wireSecond struct{ rx, tx atomic.Uint64 }
type wireBucket struct {
	Second int `json:"second"`
	Rx, Tx uint64
}
type benchConfig struct {
	Dir, Level, Helper, RawURL, FabricURL   string
	Players, NPCs, Warm, Seconds            int
	Rooms, CapacityRooms, GateCapacityRooms int
	CapacityBudgetBytes                     int64
	PhaseWindow                             bool                  // benchmark-only predeclared two-world phase, never affects simulation
	SlowTrace, SlowControl                  bool                  // private stage-tracing build only
	ObserveOwnerRuntime                     bool                  // opt-in benchmark sampling only; never a deployment setting
	ownerRuntime                            *ownerRuntimeObserver // assigned before starting the worlds
	roomIndex                               int                   // zero-based, process-local; never a client-supplied selector.
	Tickets                                 []string
	Secrets                                 map[string]string
	Identities                              map[string]gateway.ProcessIdentity
	s                                       *benchState
}

func (c benchConfig) observeTick(t fpsroom.TickTiming) {
	c.ownerRuntime.ObserveTick(t.End, t.Work, t.StartLate)
}

func runMeasuredOwner(ctx context.Context, c benchConfig) (err error) {
	if !c.ObserveOwnerRuntime {
		return runOwner(ctx, c)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	// The observation worker drains after both real-world producers have joined, not on SIGTERM before their final callback.
	c.ownerRuntime, err = startOwnerRuntime(context.WithoutCancel(ctx), c)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.ownerRuntime.StopAndPublish()) }()
	return runOwner(ctx, c)
}

func (c benchConfig) roomCount() int { return max(1, c.Rooms) }
func (c benchConfig) scoped(i int) benchConfig {
	c.roomIndex = i
	if c.roomCount() > 1 {
		c.Dir = filepath.Join(c.Dir, fmt.Sprintf("room-%d", i+1))
	}
	return c
}
func (c benchConfig) expectRejection(i int) bool {
	return c.CapacityRooms > 0 && (i >= c.CapacityRooms || i >= c.GateCapacityRooms)
}
func (c benchConfig) roomID() int64 { return int64(serverRoomID + c.roomIndex) }
func (c benchConfig) rosterRoom(pid int64) (int, bool) {
	if pid < 1 || pid > int64(c.roomCount()*c.Players) {
		return 0, false
	}
	return int(pid-1) / c.Players, true
}
func (c benchConfig) Window() (int64, int64) {
	if w := c.s.win.Load(); w != nil {
		return w.StartNS, w.EndNS
	}
	return 0, 0
}
func (c benchConfig) Peer(role fpsroute.Role) gateway.ProcessIdentity {
	return c.Identities[string(role)]
}
func (c benchConfig) Catalog() *sessroute.Catalog { return c.s.catalog }
func (c benchConfig) Publish(name string, data any) error {
	if name == "" || name != filepath.Base(name) {
		return fmt.Errorf("invalid observation filename")
	}
	file, err := os.CreateTemp(c.Dir, ".publish-*")
	if err != nil {
		return err
	}
	enc := json.NewEncoder(file)
	err = enc.Encode(data)
	err = errors.Join(err, file.Close())
	if err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(c.Dir, name))
}
func (c benchConfig) nodeConf(role fpsroute.Role) fpsroute.Config {
	conf := fpsroute.Config{LegacyPushACK: c.SlowTrace, Namespace: "bench.fpsroute", Local: fpsroute.Peer{Role: role, Process: c.Peer(role)}, Catalog: c.Catalog()}
	if c.CapacityRooms > 0 {
		rooms := c.CapacityRooms
		if role == fpsroute.Gate {
			rooms = c.GateCapacityRooms
		}
		conf.Capacity = &fpsroute.CapacityProfile{Rooms: rooms, SeatsPerRoom: c.Players, Overlap: 8, BudgetBytes: c.CapacityBudgetBytes}
	}
	for _, r := range []fpsroute.Role{fpsroute.Gate, fpsroute.Game, fpsroute.FPS} {
		if r != role {
			conf.Peers = append(conf.Peers, fpsroute.Peer{Role: r, Process: c.Peer(r)})
		}
	}
	// In a constrained-Gate trial, also make the byte envelope genuinely one-room
	// wide (not just Rooms=1 under a two-room byte budget). Setup records both
	// production estimates; never enlarge a user-specified byte ceiling.
	if role == fpsroute.Gate && c.CapacityRooms > 0 && c.GateCapacityRooms < c.roomCount() {
		if v, err := fpsroute.EstimateCapacity(conf, 2<<20); err == nil {
			conf.Capacity.BudgetBytes = min(conf.Capacity.BudgetBytes, v.RequiredBytes)
		}
	}
	return conf
}

type metered struct {
	net.Conn
	s *benchState
}

func (m metered) add(n int, in bool) {
	if n <= 0 {
		return
	}
	total, part := &m.s.txAll, &m.s.tx
	if in {
		total, part = &m.s.rxAll, &m.s.rx
	}
	total.Add(uint64(n))
	w := m.s.win.Load()
	if w != nil {
		stamp := time.Now().UnixNano()
		if w.StartNS <= stamp && stamp < w.EndNS {
			part.Add(uint64(n))
			i := int((stamp - w.StartNS) / int64(time.Second))
			if i < len(m.s.wireSeconds) {
				if in {
					m.s.wireSeconds[i].rx.Add(uint64(n))
				} else {
					m.s.wireSeconds[i].tx.Add(uint64(n))
				}
			}
		}
	}
}
func (m metered) Read(p []byte) (int, error)  { n, e := m.Conn.Read(p); m.add(n, true); return n, e }
func (m metered) Write(p []byte) (int, error) { n, e := m.Conn.Write(p); m.add(n, false); return n, e }

type meterDial struct{ s *benchState }

func (d meterDial) Dial(network, addr string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		return nil, fmt.Errorf("non-loopback broker")
	}
	nc, err := net.DialTimeout(network, addr, 2*time.Second)
	if err != nil {
		return nil, err
	}
	return metered{nc, d.s}, nil
}
func (c benchConfig) Node(role fpsroute.Role) (*fpsroute.Node, func(), error) {
	u, err := url.Parse(c.FabricURL)
	if err != nil || !net.ParseIP(u.Hostname()).IsLoopback() {
		return nil, nil, errors.New("invalid broker")
	}
	nc, err := nats.Connect(c.FabricURL, nats.UserInfo(string(role), c.Secrets[string(role)]), nats.NoReconnect(), nats.FlusherTimeout(25*time.Millisecond), nats.SetCustomDialer(meterDial{c.s}), nats.MaxReconnects(0))
	if err != nil {
		return nil, nil, err
	}
	node, err := fpsroute.New(nc, c.nodeConf(role))
	if err != nil {
		nc.Close()
		return nil, nil, err
	}
	if c.CapacityRooms > 0 {
		c.s.capacityNode.Store(node)
	}
	return node, nc.Close, nil
}

type job func()

func (job) OnRelease() {}
func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	if len(os.Args) != 3 {
		return fmt.Errorf("usage: fpsgatebench setup|gate|game|owner|players private-directory")
	}
	role, dir := os.Args[1], os.Args[2]
	b, e := os.ReadFile(filepath.Join(dir, "config.json"))
	if e != nil {
		return e
	}
	var cfg benchConfig
	if e = json.Unmarshal(b, &cfg); e != nil {
		return e
	}
	if cfg.SlowTrace && !slowTraceBuild || cfg.SlowControl && !cfg.SlowTrace {
		return errors.New("stage tracing requires the private build_slowtrace binary and an explicit --slow-trace run")
	}
	cfg.Dir = dir
	cat, e := sessroute.Freeze(sessroute.DefaultIDs(), 256<<10, 10400)
	if e != nil {
		return e
	}
	cfg.s = &benchState{catalog: cat}
	if cfg.Players < 1 || cfg.Players > 100 || cfg.NPCs < 1 || cfg.NPCs > 100 || cfg.Rooms < 0 || cfg.roomCount() > 2 || cfg.CapacityRooms < 0 || cfg.CapacityRooms > 2 || cfg.GateCapacityRooms < 0 || cfg.GateCapacityRooms > 2 || len(cfg.Tickets) != cfg.roomCount()*cfg.Players || cfg.Seconds <= 0 || cfg.Seconds > 1800 {
		return errors.New("invalid workload")
	}
	cfg.s.wireSeconds = make([]wireSecond, cfg.Seconds)
	if role == "setup" {
		if err := fpsroute.ValidateCapacityDeployment(cfg.nodeConf(fpsroute.Game), cfg.nodeConf(fpsroute.Gate), cfg.nodeConf(fpsroute.FPS)); err != nil {
			return err
		}
		for i := range cfg.roomCount() {
			if err := os.MkdirAll(cfg.scoped(i).Dir, 0700); err != nil {
				return err
			}
		}
		if cfg.CapacityRooms > 0 {
			profiles := map[string]any{}
			for _, r := range []fpsroute.Role{fpsroute.FPS, fpsroute.Game, fpsroute.Gate} {
				conf := cfg.nodeConf(r)
				estimate, err := fpsroute.EstimateCapacity(conf, 2<<20)
				if err != nil {
					return err
				}
				requested := *conf.Capacity
				requested.Rooms = cfg.roomCount()
				alt := conf
				alt.Capacity = &requested
				required, err := fpsroute.EstimateCapacity(alt, 2<<20)
				if err != nil {
					return err
				}
				profiles[string(r)] = map[string]any{"profile": conf.Capacity, "estimate": estimate, "requiredBytesAtRequestedRoomCount": required.RequiredBytes}
			}
			if e := cfg.Publish("capacity-profiles.json", profiles); e != nil {
				return e
			}
		}
		var users []any
		for _, r := range []fpsroute.Role{fpsroute.Game, fpsroute.Gate, fpsroute.FPS} {
			p, s, err := fpsroute.Permissions(cfg.nodeConf(r))
			if err != nil {
				return err
			}
			users = append(users, map[string]any{"user": string(r), "password": cfg.Secrets[string(r)], "permissions": map[string]any{"publish": p, "subscribe": s}})
		}
		return cfg.Publish("fabric.conf", map[string]any{"listen": "127.0.0.1:-1", "max_payload": 2 << 20, "authorization": map[string]any{"users": users}})
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	pool := worker.NewPool(worker.PoolConfig{Name: "benchmark.window", WorkerNum: 1, QueueCap: 1}, func(j job) { j() })
	pool.Start()
	if e = pool.TryGo(job(func() {
		tk := time.NewTicker(50 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tk.C:
				if w := cfg.s.win.Load(); w != nil {
					if time.Now().UnixNano() >= w.EndNS {
						cfg.s.sampleCapacity(&cfg.s.endSnapshot)
					}
					continue
				}
				data, err := os.ReadFile(filepath.Join(dir, "window.json"))
				if err != nil {
					continue
				}
				var w interval
				if json.Unmarshal(data, &w) == nil && w.EndNS > w.StartNS {
					cfg.s.win.Store(&w)
					cfg.s.sampleCapacity(&cfg.s.warmSnapshot)
				}
			}
		}
	}), func(j job) { j() }); e != nil {
		return e
	}
	defer func() { cancel(); pool.Stop() }()
	switch role {
	case "game":
		e = runGame(ctx, cfg)
	case "gate":
		e = runGate(ctx, cfg)
	case "owner":
		e = runMeasuredOwner(ctx, cfg)
	case "players":
		e = runPlayers(ctx, cfg)
	default:
		return errors.New("unknown role")
	}
	part := map[string]any{"role": role, "rx": cfg.s.rx.Load(), "tx": cfg.s.tx.Load(), "allRx": cfg.s.rxAll.Load(), "allTx": cfg.s.txAll.Load(), "method": "actual fabric NATS connection read/write completion in wall window; includes protocol and ACK; excludes Gate/Game control broker, TCP/IP headers"}
	buckets := make([]wireBucket, len(cfg.s.wireSeconds))
	for i := range buckets {
		buckets[i] = wireBucket{i + 1, cfg.s.wireSeconds[i].rx.Load(), cfg.s.wireSeconds[i].tx.Load()}
	}
	part["perSecond"] = buckets
	if n := cfg.s.capacityNode.Load(); n != nil {
		part["capacityWarmAfterJoins"] = cfg.s.warmSnapshot.Load()
		part["capacityAfterWindow"] = cfg.s.endSnapshot.Load()
		part["capacityAfterRoleStop"] = capacitySample{time.Now().UnixNano(), n.CapacityStats()}
	}
	return errors.Join(e, cfg.Publish(role+"-fabric.json", part))
}
