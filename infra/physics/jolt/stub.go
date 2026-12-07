//go:build !jolt || !cgo

package jolt

const nativeAvailable = false

func openNative(Config) (nativeWorld, error) { return nil, ErrUnavailable }
