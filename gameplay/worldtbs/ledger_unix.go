//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package worldtbs

import (
	"os"
	"syscall"
)

// Keep the lock inode at the same path across closes. A process exit releases
// its advisory lock. External writers that ignore it are outside the contract.
func lockLedger(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}
func syncLedgerDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
func replaceLedgerHead(from, to string) error { return os.Rename(from, to) }
