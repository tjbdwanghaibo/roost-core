package gateway

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

type pacedPipe struct {
	net.Conn
	pacing, resume chan struct{}
}

func (p *pacedPipe) PaceBulkWrites(ctx context.Context) error {
	close(p.pacing)
	select {
	case <-p.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReliablePacingDoesNotHoldSessionWriter(t *testing.T) {
	for _, cancelPacing := range []bool{false, true} {
		t.Run(map[bool]string{false: "resume", true: "cancel"}[cancelPacing], func(t *testing.T) {
			serverConn, client := net.Pipe()
			ctx, cancel := context.WithCancelCause(context.Background())
			conn := &pacedPipe{Conn: serverConn, pacing: make(chan struct{}), resume: make(chan struct{})}
			cfg := DefaultTCPConfig()
			session := newTCPSession(ctx, cancel, conn, Principal{PlayerID: 1}, cfg, nil)
			t.Cleanup(func() { session.close(nil); client.Close(); <-session.writerDone })
			_ = client.SetDeadline(time.Now().Add(2 * time.Second))
			pageCtx, stopPage := context.WithCancel(context.Background())
			defer stopPage()
			pageDone := make(chan error, 1)
			go func() { pageDone <- session.pushWritten(pageCtx, 100, []byte("page"), flagLockstep) }()
			page, err := wire.Read(client, wire.DefaultMaxPayload)
			if err != nil || page.MsgID != 100 || page.Seq != 1 {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			select {
			case <-conn.pacing:
			case <-time.After(2 * time.Second):
				t.Fatal("reliable sender did not enter pacing")
			}
			// 可靠页面仍在等待前沿回落时，普通回复可以继续写，不能被锁在一起。
			replyDone := make(chan error, 1)
			go func() { replyDone <- session.writeQueued(context.Background(), 0, 101, 7, []byte("ack")) }()
			reply, err := wire.Read(client, wire.DefaultMaxPayload)
			if err != nil || reply.MsgID != 101 || reply.Seq != 7 {
				t.Fatalf("reply=%+v err=%v", reply, err)
			}
			if err := <-replyDone; err != nil {
				t.Fatal(err)
			}
			if cancelPacing {
				stopPage()
			} else {
				close(conn.resume)
			}
			if err := <-pageDone; (cancelPacing && !errors.Is(err, context.Canceled)) || (!cancelPacing && err != nil) {
				t.Fatalf("page result: %v", err)
			}
			if session.closed.Load() {
				t.Fatal("pacing completion/cancellation closed a healthy connection")
			}
		})
	}
}

type observedPipe struct {
	net.Conn
	entered chan struct{}
	once    sync.Once
}

func (p *observedPipe) Write(data []byte) (int, error) {
	p.once.Do(func() { close(p.entered) })
	return p.Conn.Write(data)
}

func TestConnectionDiagnosticDoesNotWaitForBlockedWrite(t *testing.T) {
	serverConn, client := net.Pipe()
	ctx, cancel := context.WithCancelCause(context.Background())
	conn := &observedPipe{Conn: serverConn, entered: make(chan struct{})}
	cfg := DefaultTCPConfig()
	cfg.WriteTrace, _ = NewTCPWriteTrace(4)
	session := newTCPSession(ctx, cancel, conn, Principal{PlayerID: 12}, cfg, nil)
	t.Cleanup(func() { session.close(nil); client.Close(); <-session.writerDone })
	if err := session.pushKind(context.Background(), 100, []byte("state"), flagLockstep); err != nil {
		t.Fatal(err)
	}
	select {
	case <-conn.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("write did not start")
	}
	states := make(chan TCPConnectionDiagnostic, 1)
	go func() { states <- session.Diagnostic() }()
	select {
	case state := <-states:
		if state.PlayerID != 12 || state.WriteStartedAt == 0 || state.WriteCompletedAt != 0 || !state.Writing {
			t.Fatalf("blocked write state: %+v", state)
		}
	case <-time.After(time.Second):
		t.Fatal("diagnostic waited for the socket write lock")
	}
	reason := errors.New("diagnostic test shutdown")
	session.close(reason)
	state := session.Diagnostic()
	if !state.Closed || state.CloseCause != reason.Error() {
		t.Fatalf("closed state: %+v", state)
	}
}
