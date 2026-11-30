// Command worldtbs-replay runs the field-battle reference case on the real WorldTBS
// engine. It reads local, trusted fixture inputs, never contacts a running game, and only
// writes JSON after the full run (and optional second run) succeeds.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs/examples/fieldbattle"
)

func fixture(r io.Reader) (fieldbattle.Input, error) {
	const limit = 1 << 20
	var in fieldbattle.Input
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return in, err
	}
	if len(data) > limit {
		return in, errors.New("fixture exceeds 1 MiB")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(&in); err != nil {
		return in, err
	}
	var extra json.RawMessage
	if err = d.Decode(&extra); err != io.EOF {
		return in, errors.New("fixture must contain exactly one JSON value")
	}
	return in, nil
}
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("worldtbs-replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	path := fs.String("input", "", "trusted input JSON path; '-' reads stdin; omitted: bundled reference scenario")
	workers := fs.Int("workers", 1, "zone and compute workers per pool for the reference run (1..32)")
	compare := fs.Int("compare-workers", 0, "run again on fresh state with this worker count and require identical entire JSON trace (0: off)")
	show := fs.Bool("print-input", false, "write the versioned fixture as JSON without running the engine")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *workers < 1 || *workers > 32 || *compare < 0 || *compare > 32 {
		return errors.New("unexpected argument or invalid worker count")
	}
	if *show && *compare != 0 {
		return errors.New("-print-input cannot compare executions")
	}
	in := fieldbattle.DefaultInput()
	if *path != "" {
		r := stdin
		if *path != "-" {
			f, err := os.Open(*path)
			if err != nil {
				return err
			}
			defer f.Close()
			r = f
		}
		var err error
		in, err = fixture(r)
		if err != nil {
			return fmt.Errorf("read fixture: %w", err)
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if *show {
		return enc.Encode(in)
	}
	first, err := fieldbattle.Run(ctx, in, *workers)
	if err != nil {
		return fmt.Errorf("worldtbs replay: %w", err)
	}
	if *compare != 0 {
		other, err := fieldbattle.Run(ctx, in, *compare)
		if err != nil {
			return fmt.Errorf("comparison run: %w", err)
		}
		a, err := json.Marshal(first)
		if err != nil {
			return err
		}
		b, err := json.Marshal(other)
		if err != nil {
			return err
		}
		if !bytes.Equal(a, b) {
			return fmt.Errorf("trace mismatch: %d workers %x; %d workers %x", *workers, sha256.Sum256(a), *compare, sha256.Sum256(b))
		}
		fmt.Fprintf(stderr, "identical traces: workers %d/%d; SHA-256 %x\n", *workers, *compare, sha256.Sum256(a))
	}
	return enc.Encode(first)
}
func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
