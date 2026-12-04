//go:build nativebench && cgo && (linux || darwin)

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
)

// Set by the release/build step after building the SDK from the current source.
// Not supplied by the operator, library path, or measured case. No pin = no KCP.
var nativeKCPArtifactSHA256 string

func verifyNativeKCPArtifact(path, pin string) error {
	if len(pin) != sha256.Size*2 {
		return errors.New("native KCP requires a client linked with the current SDK artifact SHA-256")
	}
	if _, err := hex.DecodeString(pin); err != nil {
		return errors.New("invalid native KCP SDK build pin")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("native KCP SDK is not a regular file")
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != pin {
		return errors.New("native KCP SDK bytes do not match the current client build pin")
	}
	return nil
}
