//go:build worldtbsperf

package main

import (
	"errors"
	"fmt"
	"os"
	"runtime/pprof"
)

type optionalProfile struct {
	cpu, alloc *os.File
	cpuStarted bool
}

// OptionalProfile is intentionally DRIVER-INCLUSIVE diagnostic instrumentation.
// CPU profiling covers bootstrap, warmups, resets, checks and engine shutdown,
// not just hot scopes. Allocs is the runtime's process-lifetime sampled profile,
// not a per-sample counter. Normal and profiled runs must be separate processes.
// Existing paths are never truncated, and partial artifacts are left on error.
func OptionalProfile(c config) (*optionalProfile, error) {
	p := &optionalProfile{}
	// Preflight every requested path before creating any artifact. O_EXCL below
	// remains authoritative in a concurrent create race, including symlinks.
	for _, path := range []string{c.CPUProfile, c.AllocProfile} {
		if path == "" {
			continue
		}
		if _, err := os.Lstat(path); err == nil {
			return nil, fmt.Errorf("effects: profile path already exists: %s", path)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
	}
	open := func(path string) (*os.File, error) {
		if path == "" {
			return nil, nil
		}
		return os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	}
	var err error
	p.cpu, err = open(c.CPUProfile)
	if err != nil {
		return nil, err
	}
	p.alloc, err = open(c.AllocProfile)
	if err != nil {
		if p.cpu != nil {
			_ = p.cpu.Close()
		}
		return nil, err
	}
	if p.cpu != nil {
		if err = pprof.StartCPUProfile(p.cpu); err != nil {
			_ = p.cpu.Close()
			if p.alloc != nil {
				_ = p.alloc.Close()
			}
			return nil, err
		}
		p.cpuStarted = true
	}
	return p, nil
}
func (p *optionalProfile) Close() error {
	if p == nil {
		return nil
	}
	var errs []error
	if p.cpuStarted {
		pprof.StopCPUProfile()
		p.cpuStarted = false
	}
	if p.cpu != nil {
		errs = append(errs, p.cpu.Close())
		p.cpu = nil
	}
	if p.alloc != nil {
		// No forced GC, here or in the hot loop. This is sampled cumulative
		// allocation, NOT retained heap/RSS/peak memory.
		profile := pprof.Lookup("allocs")
		if profile == nil {
			errs = append(errs, fmt.Errorf("effects: allocation profile unavailable"))
		} else {
			errs = append(errs, profile.WriteTo(p.alloc, 0))
		}
		errs = append(errs, p.alloc.Close())
		p.alloc = nil
	}
	return errors.Join(errs...)
}
