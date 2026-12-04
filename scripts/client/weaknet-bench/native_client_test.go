//go:build nativebench && cgo && (linux || darwin)

package main

import (
	"bytes"
	"context"
	"net"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

func nativeTestConn(t *testing.T, mode string, reply bool) (*nativeClientConn, context.Context) {
	t.Helper()
	library := os.Getenv("ROOST_NATIVE_LIBRARY")
	if library == "" {
		t.Skip("set ROOST_NATIVE_LIBRARY to the built SDK; for go test, link its SHA-256 with -X <bench import path>.nativeKCPArtifactSHA256=<sha>")
	}
	private, public, err := dualconn.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	cfg := gateway.DefaultTCPConfig()
	cfg.Enabled, cfg.Addr = true, "127.0.0.1:0"
	cfg.Dual = gateway.DualConfig{Addr: "127.0.0.1:0", PrivateKey: private}
	server, err := gateway.NewTCPServer(cfg, func(_ context.Context, _ gateway.Session, _ uint32, seq uint32, _ wire.PayloadKind, payload []byte) (any, error) {
		if !reply {
			return nil, nil
		}
		return &gateway.TCPResponse{MessageID: inputReply, Sequence: seq, Payload: payload}, nil
	}, gateway.AuthenticatorFunc(func(_ context.Context, ticket string, _ net.Addr) (gateway.Principal, error) {
		if ticket != "native-bench-test:1" {
			t.Errorf("wrong native auth ticket %q", ticket)
		}
		return gateway.Principal{PlayerID: 1, SessionID: "native-bench-test", ServerID: 1}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err = server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := server.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	addr := server.Addr()
	if mode == "hybrid" {
		addr = server.DualAddr()
	}
	_, portText, _ := net.SplitHostPort(addr.String())
	port, _ := strconv.Atoi(portText)
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	t.Cleanup(cancel)
	conn, err := dialNativeClient(ctx, options{Mode: mode, Host: "127.0.0.1", Port: port,
		Key: public, Ticket: "native-bench-test", NativeLibrary: library, NativePoll: time.Millisecond}, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn.(*nativeClientConn), ctx
}

func TestNativeCABIAuthenticatesCopiesAndMapsResponses(t *testing.T) {
	for _, mode := range []string{"tcp", "hybrid"} {
		t.Run(mode, func(t *testing.T) {
			conn, _ := nativeTestConn(t, mode, true)
			first, second := bytes.Repeat([]byte{0x51}, 31), bytes.Repeat([]byte{0x62}, 73)
			if err := conn.WritePackets([]*wire.Packet{{MsgID: inputMessage, Seq: 42, Payload: first}, {MsgID: inputMessage, Seq: 97, Payload: second}}); err != nil {
				t.Fatal(err)
			}
			// Admission has already copied caller bytes; mutate them before response.
			clear(first)
			clear(second)
			one, err := conn.ReadPacket()
			if err != nil {
				t.Fatal(err)
			}
			two, err := conn.ReadPacket()
			if err != nil {
				t.Fatal(err)
			}
			// Both native polls have occurred; the first payload must remain owned.
			if one.Seq != 42 || two.Seq != 97 || one.MsgID != inputReply || two.MsgID != inputReply ||
				!bytes.Equal(one.Payload, bytes.Repeat([]byte{0x51}, 31)) || !bytes.Equal(two.Payload, bytes.Repeat([]byte{0x62}, 73)) {
				t.Fatalf("native payload/sequence ownership: %+v %+v", one, two)
			}
			_ = conn.Close()
			report := conn.NativeReport()
			if (mode == "hybrid" && (report.KCPArtifactSHA256 == "" || report.KCPArtifactSHA256 != nativeKCPArtifactSHA256)) || (mode != "hybrid" && report.KCPArtifactSHA256 != "") {
				t.Fatal("wrong native KCP build proof")
			}
			if report.ReadyCount != 1 || report.Responses != 2 || len(report.PendingAtClose) != 0 || len(conn.pending) != 0 {
				t.Fatalf("completed requests leaked mapping: %+v", report)
			}
			_, switches := conn.BenchmarkLink()
			if switches != 0 {
				t.Fatal("initial READY counted as transport takeover")
			}
		})
	}
}

func TestNativeCABIAdmissionBoundAndCloseCancellation(t *testing.T) {
	conn, _ := nativeTestConn(t, "tcp", false)
	for seq := uint32(1); seq <= 128; seq++ {
		if err := conn.WritePackets([]*wire.Packet{{MsgID: inputMessage, Seq: seq, Payload: []byte{1}}}); err != nil {
			t.Fatalf("admit %d: %v", seq, err)
		}
	}
	if err := conn.WritePackets([]*wire.Packet{{MsgID: inputMessage, Seq: 129}}); err == nil {
		t.Fatal("native capacity rejection hidden")
	}
	_ = conn.Close()
	report := conn.NativeReport()
	if report.Admitted != 128 || report.AdmissionRejected != 1 || len(report.PendingAtClose) != 128 ||
		len(report.CancelRequestedAtClose) != 128 || !slices.Equal(report.PendingAtClose, report.CancelRequestedAtClose) || len(conn.pending) != 0 {
		t.Fatalf("pending/cancellation accounting: %+v", report)
	}
}

func TestNativeCABIRequestFailureIsReported(t *testing.T) {
	conn, _ := nativeTestConn(t, "tcp", false)
	if err := conn.WritePackets([]*wire.Packet{{MsgID: inputMessage, Seq: 45, Payload: []byte{1}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ReadPacket(); err == nil {
		t.Fatal("native request timeout silently discarded")
	}
	_ = conn.Close()
	report := conn.NativeReport()
	if len(report.Failures) != 1 || report.Failures[0].OriginalSequence != 45 || report.Failures[0].Status != 2 ||
		len(report.PendingAtClose) != 0 || len(conn.pending) != 0 {
		t.Fatalf("request failure did not unmap original sequence: %+v", report)
	}
}
