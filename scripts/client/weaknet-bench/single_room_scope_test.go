package main

import (
	"errors"
	"flag"
	"io"
	"strconv"
	"testing"
)

func ordinaryStudyArgs(args ...string) error {
	var o options
	fs := flag.NewFlagSet("weaknet-bench", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o.bindFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return o.prepare(fs)
}

func TestSingleRoomOrdinaryLimitsUnchanged(t *testing.T) {
	for _, role := range []string{"client", "server"} {
		for _, n := range []int{-1, 0, 1, 2, 19, 20, 21, 40, 60, 100, 101} {
			// Only parse and validate: never start a listener or dial this name.
			err := ordinaryStudyArgs("-host", "ordinary.invalid", "-role", role, "-players", strconv.Itoa(n))
			if (err == nil) != (!retiredBenchBuild && n >= 1 && n <= 20) {
				t.Errorf("ordinary CLI %s players=%d: %v", role, n, err)
			}
		}
	}
	var o options
	fs := flag.NewFlagSet("weaknet-bench", flag.ContinueOnError)
	o.bindFlags(fs)
	if fs.Lookup("single-room-study") != nil {
		t.Fatal("retired study flag must not be registered on any build")
	}
	if err := currentWorkload(options{Mode: "hybrid", SingleRoomStudy: true}); !errors.Is(err, errRetiredStudy) {
		t.Fatalf("internal option unexpectedly admitted a historical run: %v", err)
	}
	for _, n := range []string{"1", "20", "100"} {
		for _, opt := range []string{"-single-room-study", "--single-room-study=false"} {
			if ordinaryStudyArgs("-players", n, opt) == nil {
				t.Fatalf("ordinary build accepted %s for %s", opt, n)
			}
		}
	}
}
