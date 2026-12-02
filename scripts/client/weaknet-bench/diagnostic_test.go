package main

import (
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

func TestServerDiagnosticCorrelatesWireAndBusinessSequences(t *testing.T) {
	trace, err := gateway.NewTCPWriteTrace(4)
	if err != nil {
		t.Fatal(err)
	}
	r := &serverRecorder{start: time.Now(), trace: trace, diagnostic: &serverDiagnostic{}}
	session := &roomTestSession{player: 12}
	r.requestDiagnostic(session, inputMessage, 38, inputPayload(37))
	r.mu.Lock()
	snapshot := r.diagnosticSnapshot()
	r.mu.Unlock()
	if len(snapshot.Requests) != 1 {
		t.Fatalf("requests: %+v", snapshot.Requests)
	}
	got := snapshot.Requests[0]
	if got.Player != 12 || got.Connection != session.ConnectionID() || got.WireSequence != 38 || got.BusinessSequence != 37 || got.PayloadBytes != len(inputPayload(37)) {
		t.Fatalf("correlation: %+v", got)
	}
	snapshot.Requests[0].Player = 99
	if r.diagnostic.Requests[0].Player != 12 {
		t.Fatal("snapshot aliases recorder")
	}
}
