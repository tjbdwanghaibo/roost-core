//go:build windows

package worldtbs

import (
	"os"
	"syscall"
	"unsafe"
)

func lockLedger(path string) (*os.File, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil, syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(h), path), nil
}

// No POSIX directory fsync on Windows: use the native replace/write-through
// rename in addition to flushing both files. This store is for local volumes.
func syncLedgerDir(string) error { return nil }

var ledgerMoveFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("MoveFileExW")

func replaceLedgerHead(from, to string) error {
	a, err := syscall.UTF16PtrFromString(from)
	if err != nil {
		return err
	}
	b, err := syscall.UTF16PtrFromString(to)
	if err != nil {
		return err
	}
	const replaceExisting = 1
	const writeThrough = 8
	ok, _, e := ledgerMoveFileEx.Call(uintptr(unsafe.Pointer(a)), uintptr(unsafe.Pointer(b)), replaceExisting|writeThrough)
	if ok == 0 {
		return e
	}
	return nil
}
