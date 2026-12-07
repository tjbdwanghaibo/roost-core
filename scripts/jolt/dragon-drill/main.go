// Command dragon-drill 校验同一烘焙动作在空地和带柱原生 Jolt 场景中的阻挡与命中差异。
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
)

func execute(args []string, r *report, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet("dragon-drill", flag.ContinueOnError)
	flags.SetOutput(stderr)
	clipPath := flags.String("clip", "", "exported battleasset v1.json (required)")
	scenePath := flags.String("scene", "", "authored world-space fixture.json (required)")
	tracePath := flags.String("trace", "", "optional NEW JSON Lines file for measured frames")
	diag := flags.Bool("diagnostics", false, "include per-player nearest active approach; does not bypass checks")
	if err = flags.Parse(args); err != nil {
		return err
	}
	if *clipPath == "" || *scenePath == "" || flags.NArg() != 0 {
		return fmt.Errorf("usage: dragon-drill -clip <v1.json> -scene <fixture.json> [-trace <new.jsonl>] [-diagnostics]")
	}
	f, err := os.Open(*clipPath)
	if err != nil {
		return err
	}
	c, err := battleasset.Load(f)
	closeErr := f.Close()
	if err != nil {
		return fmt.Errorf("load clip: %w", err)
	}
	if closeErr != nil {
		return closeErr
	}
	g, err := os.Open(*scenePath)
	if err != nil {
		return err
	}
	s, hash, err := loadScene(g)
	closeErr = g.Close()
	if err != nil {
		return fmt.Errorf("load scene: %w", err)
	}
	if closeErr != nil {
		return closeErr
	}
	d, err := prepare(c, s)
	if err != nil {
		return err
	}
	id := d.identity(hash)
	r.Identity = &id
	r.Fixture = &s
	var trace *json.Encoder
	if *tracePath != "" {
		file, e := os.OpenFile(*tracePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
		if e != nil {
			return fmt.Errorf("create new trace: %w", e)
		}
		w := bufio.NewWriterSize(file, 64*1024)
		defer func() { err = errors.Join(err, w.Flush(), file.Close()) }()
		trace = json.NewEncoder(w)
	}
	return run(d, r, trace, *diag)
}

func command(args []string, stdout, stderr io.Writer) int {
	var r report
	if err := execute(args, &r, stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		r.Error = err.Error()
		r.Pass = false
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(r); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !r.Pass {
		return 1
	}
	return 0
}

func main() { os.Exit(command(os.Args[1:], os.Stdout, os.Stderr)) }
