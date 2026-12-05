package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

const benchmarkSchema = "weaknet-ordinary-v2"
const nativeKCPPolicy = "native-kcp-rd05-v1"

func transportContract(mode string) string {
	switch mode {
	case "hybrid":
		return nativeKCPPolicy
	case "tcp":
		return "plain-tcp"
	}
	return ""
}

var errRetiredStudy = errors.New("historical weaknet study retired; its frozen cases are read-only; build the current bench without research tags")

func checkTransportContract(s string) error {
	if s != benchmarkSchema {
		return fmt.Errorf("unsupported benchmark schema; expected %s", benchmarkSchema)
	}
	return nil
}

func currentWorkload(o options) error {
	if retiredBenchBuild || o.SingleRoomStudy {
		return errRetiredStudy
	}
	if transportContract(o.Mode) == "" {
		return fmt.Errorf("unsupported transport mode %q", o.Mode)
	}
	return nil
}

func negotiatedRD05(s *dualconn.Stats) bool {
	// Active may already be TCP: a real Hybrid failover must not be hidden.
	return s != nil && s.Mode == dualconn.Hybrid && s.CompactKCP
}

// Reserve historical registered roots, including paths through symlinks. Ordinary
// batches may still use fresh caller-chosen paths; each output file is create-only.
func currentOutputPath(path string) error {
	if retiredBenchBuild {
		return errRetiredStudy
	}
	if path == "" {
		return nil
	}
	p, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(p))
	if err != nil {
		return err
	}
	for _, name := range []string{p, filepath.Join(dir, filepath.Base(p))} {
		parts := strings.Split(filepath.ToSlash(filepath.Clean(name)), "/")
		for i := 0; i+1 < len(parts); i++ {
			if (parts[i] == "gate-weaknet" && (parts[i+1] == "single-room-runtime100" || parts[i+1] == "single-room-tuning-1-20")) || (i+2 < len(parts) && parts[i] == "docs" && parts[i+1] == "performance" && parts[i+2] == "benchmarks") {
				return errRetiredStudy
			}
		}
	}
	// All outputs use path.tmp + rename; reject pre-existing staging files so
	// stale symlinks/hard links cannot redirect a write into frozen evidence.
	if _, err = os.Lstat(p + ".tmp"); !os.IsNotExist(err) {
		return fmt.Errorf("benchmark staging path already exists or is inaccessible: %s.tmp", p)
	}
	return nil
}
