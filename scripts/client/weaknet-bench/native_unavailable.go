//go:build !nativebench || !cgo || (!linux && !darwin)

package main

import (
	"context"
	"errors"

	"github.com/tjbdwanghaibo/roost-core/robot/transport"
)

func dialNativeClient(context.Context, options, int) (transport.Conn, error) {
	return nil, errors.New("native SDK requires a Linux/macOS nativebench+cgo build")
}
