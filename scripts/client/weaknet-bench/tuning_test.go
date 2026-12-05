package main

import (
	"encoding/json"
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

func TestBenchReportOptionsHideConnectionSetup(t *testing.T) {
	o := options{Mode: "hybrid", Players: 20, Host: "host", Port: 1234, Ticket: "ticket", Key: "key", Info: "info", Out: "out", Ready: "ready", NativeLibrary: "library"}
	fields := reportFields(t, o)
	for _, key := range []string{"Host", "Port", "Ticket", "Key", "Info", "Out", "Ready", "NativeLibrary", "KCPDisableRepair", "KCPRepairCopies", "KCPACKBatch", "DualACKEvery", "DualACKMaxDelayMS"} {
		if _, exists := fields[key]; exists {
			t.Errorf("report exports %s", key)
		}
	}
	if string(fields["Mode"]) != `"hybrid"` || string(fields["Players"]) != "20" {
		t.Fatal("missing non-sensitive reproduction parameters")
	}
}

func reportFields(t *testing.T, v any) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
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
