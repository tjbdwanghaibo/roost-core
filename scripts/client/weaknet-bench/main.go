// weaknet-bench compares existing transports through real Gate and domain codecs.
// It never changes production timeouts or network algorithms to pass a benchmark.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"
)

type options struct {
	// Endpoint/credential and local path flags are needed to run, not to report results.
	Host, Key, Ticket, Info, Out, Ready, NativeLibrary string `json:"-"`
	Port                                               int    `json:"-"`
	Role, Scenario, Mode, SDK                          string
	SingleRoomStudy                                    bool `json:",omitempty"`
	SnapshotDownload, Diagnostic                       bool
	Players, SnapshotBytes                             int
	NativePoll, Duration, Warmup, Drain, SnapshotAfter time.Duration
}

func (o *options) bindFlags(flag *flag.FlagSet) {
	flag.Func("benchmark-schema", "expected current benchmark schema (checked by the runner)", checkTransportContract)
	flag.BoolVar(&o.Diagnostic, "diagnostic", false, "record bounded socket and protocol progress at 100ms; use separate diagnostic runs")
	flag.BoolVar(&o.SnapshotDownload, "snapshot-download", false, "export a background checkpoint on a separate route; does not replace forced recovery")
	flag.StringVar(&o.Role, "role", "client", "server or client")
	flag.StringVar(&o.Scenario, "scenario", "lockstep", "lockstep or room")
	flag.StringVar(&o.Mode, "mode", "tcp", "tcp or hybrid")
	flag.StringVar(&o.SDK, "sdk", "go", "client SDK: go or native (nativebench+cgo build)")
	flag.StringVar(&o.NativeLibrary, "native-library", "", "absolute native C ABI library path")
	flag.DurationVar(&o.NativePoll, "native-poll", time.Millisecond, "native event poll interval; reported as measurement overhead")
	flag.StringVar(&o.Host, "host", "127.0.0.1", "server address; server bind address")
	flag.IntVar(&o.Port, "port", 0, "client Gate port")
	flag.StringVar(&o.Key, "key", "", "pinned Dual public key")
	flag.StringVar(&o.Ticket, "ticket", "", "private benchmark ticket prefix")
	flag.IntVar(&o.Players, "players", 20, "connections/players")
	flag.IntVar(&o.SnapshotBytes, "snapshot-bytes", 1<<20, "Lockstep snapshot bytes; Room uses real bounded level")
	flag.DurationVar(&o.Duration, "duration", 20*time.Second, "measured input duration")
	flag.DurationVar(&o.Warmup, "warmup", 3*time.Second, "unmeasured warmup before measured inputs")
	flag.DurationVar(&o.Drain, "drain", 8*time.Second, "bounded receive drain after input stops")
	flag.DurationVar(&o.SnapshotAfter, "snapshot-after", 0, "request snapshot for player 1 after start; zero disables")
	flag.StringVar(&o.Info, "info", "", "server endpoint JSON output")
	flag.StringVar(&o.Out, "out", "", "report path")
	flag.StringVar(&o.Ready, "ready", "", "client ready/start JSON marker")
}

func (o *options) prepare(fs *flag.FlagSet) error {
	if err := currentWorkload(*o); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	for _, path := range []string{o.Out, o.Info, o.Ready} {
		if err := currentOutputPath(path); err != nil {
			return err
		}
	}
	if o.Players < 1 || o.Players > 20 || o.Duration <= 0 || o.Warmup < 0 || o.Drain < 0 || o.SnapshotAfter < 0 || o.SnapshotBytes < 0 {
		return fmt.Errorf("invalid workload limits")
	}
	return nil
}

func main() {
	// Retired tags must produce a runnable refusal, never a revived historical launcher.
	if retiredBenchBuild {
		fatal(errRetiredStudy)
	}
	var o options
	o.bindFlags(flag.CommandLine)
	flag.Parse()
	if err := o.prepare(flag.CommandLine); err != nil {
		fatal(err)
	}
	if o.Scenario != "lockstep" && o.Scenario != "room" {
		fatal(fmt.Errorf("scenario must be lockstep or room"))
	}
	if o.SDK != "go" && o.SDK != "native" || o.SDK == "native" && (o.NativeLibrary == "" || o.NativePoll <= 0) {
		fatal(fmt.Errorf("native SDK requires a library and positive poll interval"))
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	if o.Role == "server" {
		err = runServer(ctx, o)
	} else if o.Role == "client" {
		err = runClient(ctx, o)
	} else {
		err = fmt.Errorf("unknown role")
	}
	if err != nil {
		fatal(err)
	}
}
func fatal(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }
func writeJSON(path string, value any) error {
	if err := currentOutputPath(path); err != nil {
		return err
	}
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if path == "" {
		_, err = os.Stdout.Write(data)
		return err
	}
	temp := path + ".tmp"
	f, err := os.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	// Publish atomically without replacing an existing file (including a symlink).
	if err := os.Link(temp, path); err != nil {
		return err
	}
	return os.Remove(temp)
}
