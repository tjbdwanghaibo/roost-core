//go:build !jolt || !cgo

package main

import (
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

func TestNoSDKNoHost(t *testing.T) {
	c, s := fixture(t)
	a, e := newArena(c, s)
	if a != nil || !errors.Is(e, jolt.ErrUnavailable) {
		t.Fatalf("unexpected fallback: arena=%v err=%v", a, e)
	}
}
