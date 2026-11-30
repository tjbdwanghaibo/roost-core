//go:build worldtbsperf

// soak 是 WorldTBS 的进程内负载驱动：同一个引擎和同一组 worker 跨所有窗口存活，每个窗口的
// 全部 Wait 返回并核验回执之后，才换入同样初始条件的有界内存账本。三个场景：mixed 在城战
// Submit 之后立刻发远区；after 等城战 Wait 返回后才发同一条远区战线；far 只有远区。远区延迟
// 只计它自己的 Submit 到 Wait。不含网络、磁盘账本、多城并发或长历史。
//
//	go run -tags worldtbsperf ./scripts/perf/worldtbs/soak -scene after -c 2 -direct
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"runtime/pprof"
	"time"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

var citySize = flag.Int("city-size", 128, "attackers, 1..999 (city ID is 1000)")
var zones = flag.Int("z", 2, "zone workers")
var compute = flag.Int("c", 2, "compute workers")
var scene = flag.String("scene", "mixed", "mixed, after or far")
var rounds = flag.Int("rounds", 96, "rounds per bounded ledger epoch")
var epochs = flag.Int("epochs", 10, "epochs including process warmup")
var direct = flag.Bool("direct", false, "Config.DirectSiegeCommit")
var allocsProfile = flag.String("allocs-profile", "", "write an allocation profile here on exit (run with GODEBUG=memprofilerate=1 to sample every allocation)")
var ballastMB = flag.Int("ballast-mb", 0, "pointer-free live ballast, raises the heap goal without adding mark work")
var gapUS = flag.Int64("gap-us", 0, "sleep before far Submit, after front Submit or after front Wait; outside far clock")

// In a fixture no store call survives Wait on all plans: collect/Results and
// every Commit precede Wait. Swapping is done only between completely closed epochs.
// Running the driver itself under -race also exercises this handoff.
type fixtureStore struct{ *w.MemoryStore }

type sample struct {
	Epoch, CitySize, Rounds, P, Z, C, Closed, Delayed, PendingBefore, PendingAfter int
	Scene                                                                          string
	GapUS, GapActualNS, ActiveWallNS                                               int64
	FarNS, RoundNS                                                                 []int64
	// 诊断字段：墙钟纳秒。只在计时区间之外读取；GC 结束时刻每窗读一次。
	FrontStart, FarStart  []int64
	NumGC                 int64
	Direct                bool
	BallastMB             int
	AllocBytes, AllocObjs uint64 // 本窗全部轮次（含驱动自身）的堆分配
	PauseEnd, PauseNS     []int64
}

func main() {
	flag.Parse()
	if *citySize < 1 || *citySize > 999 || *epochs < 1 || *rounds < 1 || *rounds > 256 || *gapUS < 0 || *gapUS > 1000000 || (*scene != "mixed" && *scene != "after" && *scene != "far") {
		panic("invalid fixture arguments")
	}
	r := getRule("field")
	ballast := make([]byte, *ballastMB<<20)
	defer runtime.KeepAlive(ballast)
	fixture := "mixed"
	if *scene == "far" {
		fixture = "far"
	}
	b := inputs(fixture, *rounds, r)
	// Preserve the historical fixture whenever the initial HP is ample. Larger
	// workloads use a deterministic floor so every declared line settles fully.
	for i := range b.seeds {
		if b.seeds[i].City {
			b.seeds[i].HP = max(b.seeds[i].HP, int64(*rounds**citySize*4+100))
		}
	}
	s := &fixtureStore{must(w.NewMemoryStore(b.seeds))}
	e := must(w.NewEngine(w.Config{ZoneWorkers: *zones, ComputeWorkers: *compute, MaxActive: 2, MaxAttempts: 1, RuleID: r.id, Compute: r.compute, DirectSiegeCommit: *direct}, s))
	defer e.Close()
	if path := *allocsProfile; path != "" {
		defer func() {
			f := must(os.Create(path))
			defer f.Close()
			if err := pprof.Lookup("allocs").WriteTo(f, 0); err != nil {
				panic(err)
			}
		}()
	}
	for i := 0; i < *epochs; i++ {
		if i != 0 {
			s.MemoryStore = must(w.NewMemoryStore(b.seeds))
		}
		m := sample{Epoch: i, CitySize: *citySize, Rounds: *rounds, P: runtime.GOMAXPROCS(0), Z: *zones, C: *compute, Scene: *scene, Direct: *direct, BallastMB: *ballastMB, GapUS: *gapUS, FarNS: make([]int64, 0, *rounds), RoundNS: make([]int64, 0, *rounds), FrontStart: make([]int64, 0, *rounds), FarStart: make([]int64, 0, *rounds)}
		rows := make([]receipt, 0, 2**rounds)
		ms := []metrics.Sample{{Name: "/gc/heap/allocs:bytes"}, {Name: "/gc/heap/allocs:objects"}}
		metrics.Read(ms)
		b0, o0 := ms[0].Value.Uint64(), ms[1].Value.Uint64()
		wall := time.Now()
		for _, p := range b.rounds {
			start := time.Now()
			m.FrontStart = append(m.FrontStart, start.UnixNano())
			var front *w.Run
			if p.front.ID != "" {
				front = must(e.Submit(ctx, p.front))
			}
			if front != nil && *scene == "after" {
				rows = append(rows, receipt{p.front, must(front.Wait(ctx))})
				front = nil
			}
			if *gapUS > 0 && p.front.ID != "" {
				t := time.Now()
				time.Sleep(time.Duration(*gapUS) * time.Microsecond)
				m.GapActualNS += time.Since(t).Nanoseconds()
			}
			if p.front.ID != "" {
				if city, ok := s.Lookup(cityID); ok && city.Round < p.front.Round {
					m.PendingBefore++
				}
			}
			t := time.Now()
			f := must(e.Submit(ctx, p.far))
			out := must(f.Wait(ctx))
			m.FarNS = append(m.FarNS, time.Since(t).Nanoseconds())
			m.FarStart = append(m.FarStart, t.UnixNano())
			if p.front.ID != "" {
				if city, ok := s.Lookup(cityID); ok && city.Round < p.front.Round {
					m.PendingAfter++
				}
			}
			rows = append(rows, receipt{p.far, out})
			if front != nil {
				rows = append(rows, receipt{p.front, must(front.Wait(ctx))})
			}
			m.RoundNS = append(m.RoundNS, time.Since(start).Nanoseconds())
		}
		m.ActiveWallNS = time.Since(wall).Nanoseconds()
		metrics.Read(ms)
		m.AllocBytes, m.AllocObjs = ms[0].Value.Uint64()-b0, ms[1].Value.Uint64()-o0
		var gs debug.GCStats
		debug.ReadGCStats(&gs)
		m.NumGC = gs.NumGC
		for i := range gs.PauseEnd {
			m.PauseEnd = append(m.PauseEnd, gs.PauseEnd[i].UnixNano())
			m.PauseNS = append(m.PauseNS, gs.Pause[i].Nanoseconds())
		}
		m.Closed, m.Delayed = verify(b, rows, s.MemoryStore, r)
		farCheck(b, rows)
		if err := json.NewEncoder(os.Stdout).Encode(m); err != nil {
			panic(fmt.Sprint(err))
		}
	}
}
