// Diagnostic component probe, not a business consumer or acceptance benchmark.
// Uses unchanged public Controller APIs and retention limits; no history pruning.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
	c "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/skillcast"
)

type cost struct {
	NS         int64  `json:"ns"`
	AllocBytes uint64 `json:"alloc_bytes"`
	GCs        uint32 `json:"gc_cycles"`
}
type sample struct {
	Round        int  `json:"round"`
	Restore      cost `json:"restore"`
	Advance      cost `json:"advance"`
	Start        cost `json:"start"`
	Checkpoint   cost `json:"checkpoint"`
	PayloadBytes int  `json:"payload_bytes"`
	Pending      int  `json:"pending"`
}
type boundary struct {
	Round          int    `json:"round"`
	PayloadBytes   int    `json:"payload_bytes"`
	Casts          int    `json:"casts"`
	Completed      int    `json:"completed"`
	BaselineCasts  int    `json:"baseline_casts"`
	Pending        int    `json:"pending"`
	CompletedLimit int    `json:"completed_limit"`
	SHA256         string `json:"payload_sha256"`
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func measure(fn func() error) cost {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	err := fn()
	ns := time.Since(start).Nanoseconds()
	runtime.ReadMemStats(&after)
	must(err)
	return cost{NS: ns, AllocBytes: after.TotalAlloc - before.TotalAlloc, GCs: after.NumGC - before.NumGC}
}
func main() {
	units := flag.Int("units", 16, "fixed owner count (16 or 64)")
	rounds := flag.Int("rounds", 290, "control rounds, not wall-time load")
	out := flag.String("out", "", "new JSON output path")
	flag.Parse()
	if (*units != 16 && *units != 64) || *rounds < 20 || *rounds > 300 || *out == "" {
		panic("bounded diagnostic arguments required")
	}
	if _, err := os.Stat(*out); !os.IsNotExist(err) {
		panic("output must be new")
	}
	env := skill.DefaultCompileEnvironment()
	c.ConfigureEnvironment(&env)
	raw := c.Definition("diagnostic.worldtbs.control")
	definition, err := skill.Parse(raw)
	must(err)
	program, diagnostics := skill.Compile(definition, env)
	for _, d := range diagnostics {
		if d.Severity == skill.DiagnosticError {
			panic(fmt.Sprintf("compile %s at %s: %s", d.Code, d.Path, d.Message))
		}
	}
	if program == nil {
		panic("nil compiled program")
	}
	charges := map[w.UnitID]int64{}
	for i := 1; i <= *units; i++ {
		charges[w.UnitID(i)] = 1_000_000
	}
	controller, err := c.New(program, charges)
	must(err)
	snapshot, err := controller.Checkpoint()
	must(err)
	samples := make([]sample, 0, *rounds)
	boundaries := []boundary{}
	for round := 1; round <= *rounds; round++ {
		s := sample{Round: round}
		s.Restore = measure(func() error { var err error; controller, err = c.Restore(program, snapshot); return err })
		s.Advance = measure(func() error {
			released, err := controller.Advance(uint64(round))
			if err != nil {
				return err
			}
			want := 0
			if round%2 == 0 {
				want = *units
			}
			if len(released) != want {
				return fmt.Errorf("released=%d want=%d", len(released), want)
			}
			return nil
		})
		s.Start = measure(func() error {
			if round%2 == 0 {
				return nil
			}
			for i := 0; i < *units; i++ {
				source := w.UnitID(i + 1)
				target := w.UnitID((i ^ 1) + 1)
				if _, err := controller.Start(c.Binding{Line: uint64(i + 1), Slot: 1, Source: source, Target: target}); err != nil {
					return err
				}
			}
			return nil
		})
		s.Checkpoint = measure(func() error { var err error; snapshot, err = controller.Checkpoint(); return err })
		s.PayloadBytes = len(snapshot.Runtime.Payload)
		s.Pending = len(snapshot.Pending)
		if s.Pending != (round%2)**units {
			panic("pending cardinality changed")
		}
		for id := range charges {
			value, ok := controller.Charge(id)
			if !ok || value != 1_000_000-int64((round+1)/2) {
				panic("charge changed by checkpoint/restore")
			}
		}
		samples = append(samples, s)
		if round == 1 || round == 20 || round == 50 || round == 60 || round == 100 || round == 120 || round == 155 || round == 180 || round == 240 || round == *rounds {
			var payload struct {
				Casts     []json.RawMessage `json:"casts"`
				Completed []uint64          `json:"completed_cast_order"`
				Limit     int               `json:"completed_cast_limit"`
				Baseline  struct {
					Casts []json.RawMessage `json:"casts"`
				} `json:"state_mutation_baseline"`
			}
			must(json.Unmarshal(snapshot.Runtime.Payload, &payload))
			if len(payload.Casts) != ((round+1)/2)**units || len(payload.Completed) != (round/2)**units {
				panic("unexpected terminal cast retention")
			}
			digest := sha256.Sum256(snapshot.Runtime.Payload)
			boundaries = append(boundaries, boundary{Round: round, PayloadBytes: len(snapshot.Runtime.Payload), Casts: len(payload.Casts), Completed: len(payload.Completed), BaselineCasts: len(payload.Baseline.Casts), Pending: len(snapshot.Pending), CompletedLimit: payload.Limit, SHA256: hex.EncodeToString(digest[:])})
		}
	}
	digest := sha256.Sum256(raw)
	report := map[string]any{"purpose": "component-only control snapshot growth diagnostic; no business Commit/Mongo; not an acceptance run", "performance_accepted": false, "units": *units, "rounds": *rounds, "gomaxprocs": runtime.GOMAXPROCS(0), "go_version": runtime.Version(), "definition_sha256": hex.EncodeToString(digest[:]), "samples": samples, "boundaries": boundaries, "notes": []string{"Uses canonical control Definition with diagnostic identity; not the full generated skillbook catalog.", "Restore/Advance/Start/Checkpoint called on each logical round; no retention limit or production code changed.", "ReadMemStats surrounds each operation outside its clock; diagnostic timing is not a production SLO.", "Boundary JSON counting and charges/pending validation are outside operation clocks.", "TotalAlloc includes concurrent runtime work; allocations are not retained heap or RSS."}}
	encoded, err := json.MarshalIndent(report, "", "  ")
	must(err)
	must(os.WriteFile(*out, append(encoded, '\n'), 0644))
	fmt.Printf("control probe complete: units=%d rounds=%d final_payload=%d casts=%d pending=%d\n", *units, *rounds, boundaries[len(boundaries)-1].PayloadBytes, boundaries[len(boundaries)-1].Casts, boundaries[len(boundaries)-1].Pending)
}
