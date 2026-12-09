// Command fpsarena runs the standalone FPS room on loopback or compares its four replication modes.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"runtime"
	"time"

	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	rep "github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	check "github.com/tjbdwanghaibo/roost-core/internal/fpsarenacheck"
	room "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:]); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New("usage: fpsarena bench|serve|watch [flags]")
	}
	fs := flag.NewFlagSet(args[0], flag.ContinueOnError)
	switch args[0] {
	case "bench":
		players := fs.Int("players", 20, "number of actual TCP clients")
		seconds := fs.Int("seconds", 10, "measured seconds per arm, after a one-second warmup")
		layout := fs.String("layout", "all", "spread, hotspot, or all")
		seat1 := fs.Int("seat1-kib", 0, "cap one observer's downstream application stream in KiB/s (0: direct)")
		mode := fs.String("mode", "all", "global-full, aoi-full, aoi-delta, tiered-delta, or all")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		layouts := []string{*layout}
		if *layout == "all" {
			layouts = []string{"spread", "hotspot"}
		}
		modes := []rep.Mode{rep.Mode(*mode)}
		if *mode == "all" {
			modes = []rep.Mode{rep.GlobalFull, rep.AOIFull, rep.AOIDelta, rep.TieredDelta}
		}
		var runs []check.Report
		for _, l := range layouts {
			var hash string
			for _, m := range modes {
				fmt.Fprintf(os.Stderr, "measuring %s / %s / %d seats\n", l, m, *players)
				r, e := check.Run(ctx, *players, *seconds, l, m, *seat1)
				if e != nil {
					return e
				}
				if hash != "" && hash != r.WorldSHA256 {
					return fmt.Errorf("authority replay differs in %s/%s", l, m)
				}
				hash = r.WorldSHA256
				runs = append(runs, r)
			}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Platform, GoVersion string
			GOMAXPROCS          int
			Runs                []check.Report
		}{runtime.GOOS + "/" + runtime.GOARCH, runtime.Version(), runtime.GOMAXPROCS(0), runs})
	case "serve":
		addr := fs.String("listen", "127.0.0.1:0", "loopback TCP address")
		players := fs.Int("players", 2, "demo seats")
		layout := fs.String("layout", "spread", "spread or hotspot")
		trace := fs.String("trace", "proxy", "proxy or mesh")
		if e := fs.Parse(args[1:]); e != nil {
			return e
		}
		if *players < 1 || *players > 80 {
			return errors.New("demo players must be 1..80")
		}
		host, _, e := net.SplitHostPort(*addr)
		if e != nil || !net.ParseIP(host).IsLoopback() {
			return errors.New("demo server must bind to a literal loopback IP")
		}
		tokens := map[string]uint64{}
		for n := 1; n <= *players; n++ {
			var b [16]byte
			if _, e = rand.Read(b[:]); e != nil {
				return e
			}
			tokens[hex.EncodeToString(b[:])] = uint64(n)
		}
		s, e := room.New(room.Config{Scenario: arena.Scenario{Players: *players, Layout: *layout, Epoch: uint64(time.Now().UnixNano()), TraceMode: *trace}, Mode: rep.TieredDelta, Tokens: tokens})
		if e != nil {
			return e
		}
		ln, e := net.Listen("tcp", *addr)
		if e != nil {
			return e
		}
		defer ln.Close()
		fmt.Fprintln(os.Stderr, "Private demo: each line below is a seat credential. Do not publish it.")
		for token, id := range tokens {
			fmt.Fprintf(os.Stderr, "seat %d: FPSARENA_TOKEN=%s go run ./cmd/fpsarena watch -addr %s\n", id, token, ln.Addr())
		}
		return s.Serve(ctx, ln)
	case "watch":
		addr := fs.String("addr", "", "demo TCP endpoint")
		count := fs.Int("samples", 60, "distinct decoded snapshots before exit")
		move := fs.Bool("move", false, "submit bounded movement inputs on the authenticated seat")
		if e := fs.Parse(args[1:]); e != nil {
			return e
		}
		if *count < 1 || *count > 3600 {
			return errors.New("samples must be 1..3600")
		}
		c, e := room.Dial(ctx, *addr, os.Getenv("FPSARENA_TOKEN"))
		if e != nil {
			return e
		}
		defer c.Close()
		stop := context.AfterFunc(ctx, func() { c.Close() })
		defer stop()
		seq, known := c.Welcome().NextInputSeq()
		if *move && (!known || uint64(seq)+uint64(*count)-1 > 1<<32-1) {
			return errors.New("seat has no remaining trusted input sequence")
		}
		var bytes int
		var tick uint64
		for i := 0; i < *count; i++ {
			u, e := c.Read()
			if e != nil {
				return e
			}
			if i != 0 && u.Tick <= tick {
				return errors.New("world tick did not advance")
			}
			tick = u.Tick
			bytes += u.WireBytes
			if *move {
				if e = c.Send(arena.Input{Seq: seq + uint32(i), MoveX: .25, Aim: arena.Vec3{X: 1}}); e != nil {
					return e
				}
			}
			if i == 0 || i+1 == *count {
				fmt.Printf("sample %d: epoch=%d tick=%d visible=%d totalAppBytes=%d\n", i+1, u.Epoch, u.Tick, len(u.Objects), bytes)
			}
		}
		return nil
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
