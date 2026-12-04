//go:build nativebench && cgo && (linux || darwin)

package main

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeKCPArtifactRequiresPositiveBuildIdentity(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sdk")
	data := []byte("opaque bytes, no version or symbols")
	if err := os.WriteFile(p, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, pin := range []string{"", strings.Repeat("x", 64), strings.Repeat("0", 64)} {
		if verifyNativeKCPArtifact(p, pin) == nil {
			t.Fatal("accepted missing, invalid or unrecognized identity")
		}
	}
	pin := fmt.Sprintf("%x", sha256.Sum256(data))
	if err := verifyNativeKCPArtifact(p, pin); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("older binary, same name"), 0600); err != nil {
		t.Fatal(err)
	}
	if verifyNativeKCPArtifact(p, pin) == nil {
		t.Fatal("accepted replaced bytes")
	}
}
