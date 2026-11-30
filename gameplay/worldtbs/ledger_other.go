//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package worldtbs

import (
	"errors"
	"os"
)

var errNoLocalLedger = errors.New("worldtbs: exclusive durable ledger not supported on this platform; use MemoryStore")

func lockLedger(string) (*os.File, error)    { return nil, errNoLocalLedger }
func syncLedgerDir(string) error             { return errNoLocalLedger }
func replaceLedgerHead(string, string) error { return errNoLocalLedger }
