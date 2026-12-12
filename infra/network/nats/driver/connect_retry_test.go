package driver

import (
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	gonats "github.com/nats-io/nats.go"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

const initialTestURL = "nats://test.invalid:4222"

func TestInitialConnectRetriesTransientErrorsUntilReady(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		failures := []error{
			fmt.Errorf("handshake: %w", &net.OpError{Op: "read", Err: os.ErrDeadlineExceeded}),
			&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED},
			fmt.Errorf("pool: %w", gonats.ErrNoServers),
			io.EOF,              // 对端接受 TCP 后在发 INFO 前关闭（NATS 重启中、前置代理后端未就绪）
			io.ErrUnexpectedEOF, // 读到一半连接被关
		}
		cfg, connected := fnats.DefaultConfig(initialTestURL), new(gonats.Conn)
		calls, start := 0, time.Now()
		c, err := newClient(cfg, ClientOptions{InboxPrefix: "test.reply"}, initialConnectWindow, func(url string, opts ...gonats.Option) (*gonats.Conn, error) {
			if url != cfg.URL || applyOptions(t, opts).InboxPrefix != "test.reply" {
				t.Fatalf("attempt %d lost the endpoint or client options", calls+1)
			}
			if got, want := time.Since(start), time.Duration(calls)*initialConnectWait; got != want {
				t.Fatalf("attempt %d at %v, want %v", calls+1, got, want)
			}
			calls++
			if calls <= len(failures) {
				return nil, failures[calls-1]
			}
			return connected, nil
		})
		if err != nil || c == nil || c.conn != connected || calls != len(failures)+1 {
			t.Fatalf("client=%v err=%v calls=%d", c, err, calls)
		}
	})
}

func TestInitialConnectDoesNotRetryPermanentErrors(t *testing.T) {
	for _, failure := range []error{gonats.ErrAuthorization, gonats.ErrSecureConnWanted} {
		t.Run(failure.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls, start := 0, time.Now()
				c, err := newClient(fnats.DefaultConfig(initialTestURL), ClientOptions{}, initialConnectWindow, func(string, ...gonats.Option) (*gonats.Conn, error) {
					calls++
					return nil, failure
				})
				if c != nil || !errors.Is(err, failure) || calls != 1 || time.Since(start) != 0 {
					t.Fatalf("client=%v err=%v calls=%d elapsed=%v", c, err, calls, time.Since(start))
				}
			})
		})
	}
}

func TestInitialConnectStopsAtWindowAndReturnsLastError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls, start := 0, time.Now()
		var last error
		c, err := newClient(fnats.DefaultConfig(initialTestURL), ClientOptions{}, initialConnectWindow, func(string, ...gonats.Option) (*gonats.Conn, error) {
			if time.Since(start) >= initialConnectWindow {
				t.Fatalf("started a dial outside the retry window")
			}
			calls++
			last = fmt.Errorf("attempt %d: %w", calls, gonats.ErrNoServers)
			return nil, last
		})
		if c != nil || !errors.Is(err, last) || calls < 2 || time.Since(start) < initialConnectWindow-initialConnectWait {
			t.Fatalf("client=%v err=%v calls=%d elapsed=%v", c, err, calls, time.Since(start))
		}
	})
}
