//go:build !linux && !darwin

package navbake

import "os"

func helperRSS(_ *os.ProcessState) uint64 { return 0 }
