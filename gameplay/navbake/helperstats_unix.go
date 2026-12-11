//go:build linux || darwin

package navbake

import (
	"os"
	"runtime"
	"syscall"
)

// This is the child's own per-process lifetime high-water mark, not the parent's and not the sum of both processes.
func helperRSS(p *os.ProcessState) uint64 {
	u, ok := p.SysUsage().(*syscall.Rusage)
	if !ok || u.Maxrss < 0 {
		return 0
	}
	v := uint64(u.Maxrss)
	if runtime.GOOS == "linux" {
		v *= 1024
	}
	return v
}
