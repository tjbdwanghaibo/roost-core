//go:build !jolt || !cgo

package dungeon

import (
	"errors"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
)

func TestPublicManagerCannotCreateWithoutNativeJolt(t *testing.T) {
	m, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Shutdown()
	for range 2 {
		r, err := m.CreateDungeon(scene("no-backend"))
		if r != (Ref{}) || !errors.Is(err, jolt.ErrUnavailable) {
			t.Fatal(r, err)
		}
	}
}
