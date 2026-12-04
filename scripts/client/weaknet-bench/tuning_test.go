package main

import (
	"flag"
	"io"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

func ordinaryArgs(args ...string) error {
	var o options
	fs := flag.NewFlagSet("weaknet-bench", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	o.bindFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	return o.prepare(fs)
}

func TestBenchKCPFlags(t *testing.T) {
	for _, role := range []string{"server", "client"} {
		for _, flag := range []string{"--kcp-disable-repair", "--kcp-disable-repair=false", "--kcp-repair-copies=0", "--kcp-repair-copies=1", "--kcp-ack-batch=1", "--dual-ack-every=1", "--dual-ack-max-delay-ms=20", "--single-room-study=false", "--players=100", "--mode=invalid", "--benchmark-schema=default-kcp"} {
			if ordinaryArgs("-role", role, flag) == nil {
				t.Errorf("%s accepted %s", role, flag)
			}
		}
		for _, scene := range []string{"room", "lockstep"} {
			for _, mode := range []string{"tcp", "hybrid"} {
				err := ordinaryArgs("-role", role, "-scenario", scene, "-mode", mode, "-benchmark-schema", benchmarkSchema)
				if (err == nil) == retiredBenchBuild {
					t.Fatalf("%s/%s/%s: %v", role, scene, mode, err)
				}
			}
		}
	}
}

func TestBenchRequiresNegotiatedRD05(t *testing.T) {
	for _, stats := range []*dualconn.Stats{nil, {Mode: dualconn.Hybrid}, {Mode: dualconn.TCP, CompactKCP: true}} {
		if negotiatedRD05(stats) {
			t.Fatalf("accepted missing or wrong transport observation: %+v", stats)
		}
	}
	if !negotiatedRD05(&dualconn.Stats{Mode: dualconn.Hybrid, Active: dualconn.TCP, CompactKCP: true}) {
		t.Fatal("TCP takeover is not a new transport negotiation")
	}
}
