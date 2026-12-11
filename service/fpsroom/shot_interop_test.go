//go:build shotinterop

package fpsroom

import (
	"net"
	"os"
	"os/exec"
	"testing"
)

// FPSROOM_SHOT_CLIENT points to the built testdata/shotclient executable DLL.
func TestCSharpMixedShotStreams(t *testing.T) {
	dll := os.Getenv("FPSROOM_SHOT_CLIENT")
	if dll == "" {
		t.Fatal("set FPSROOM_SHOT_CLIENT to built ShotClient.dll")
	}
	start := make(chan struct{})
	f := runRoom(t, shotScenario(t, start), false)
	_, port, err := net.SplitHostPort(f.addr)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(f.ctx, "dotnet", dll, port)
	type result struct {
		out []byte
		err error
	}
	ch := make(chan result, 1)
	go func() { out, err := cmd.CombinedOutput(); ch <- result{out, err} }()
	await(t, func() bool {
		select {
		case v := <-ch:
			t.Fatalf("C# exited before both welcomes: %s, %v", v.out, v.err)
		default:
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.active[2] != nil && f.active[3] != nil
	})
	close(start)
	v := <-ch
	if v.err != nil {
		t.Fatalf("C# probe: %s, %v", v.out, v.err)
	}
	t.Log(string(v.out))
}
