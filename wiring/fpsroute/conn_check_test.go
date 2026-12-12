package fpsroute

import (
	"bufio"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

// pipeBroker 只够让 nats.Conn 完成握手并显示已连接：发 INFO、回 PONG，其他命令一律丢弃。
// 用它检查 New 对调用方连接选项的前提，不代替真实 broker。
type pipeBroker struct{}

func (pipeBroker) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	go func() {
		defer server.Close()
		if _, err := io.WriteString(server, "INFO {\"server_id\":\"pipe\",\"version\":\"2.10.0\",\"proto\":1,\"max_payload\":2097152}\r\n"); err != nil {
			return
		}
		r := bufio.NewReader(server)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "PING") {
				if _, err := io.WriteString(server, "PONG\r\n"); err != nil {
					return
				}
			}
		}
	}()
	return client, nil
}

func TestNewNamesTheUnmetConnectionRequirement(t *testing.T) {
	cat, err := sessroute.Freeze(sessroute.DefaultIDs(), 32<<10)
	if err != nil {
		t.Fatal(err)
	}
	g := Peer{Game, gateway.ProcessIdentity{ServerID: 1, Incarnation: strings.Repeat("a", 16)}}
	gt := Peer{Gate, gateway.ProcessIdentity{ServerID: 2, Incarnation: strings.Repeat("b", 16)}}
	cfg := Config{Namespace: "rooms.test", Local: gt, Peers: []Peer{g}, Catalog: cat}
	connect := func(opts ...nats.Option) *nats.Conn {
		t.Helper()
		nc, err := nats.Connect("", append([]nats.Option{nats.InProcessServer(pipeBroker{})}, opts...)...)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(nc.Close)
		return nc
	}
	for _, c := range []struct {
		name string
		opts []nats.Option
		want string
	}{
		{"flusher timeout unset", []nats.Option{nats.FlusherTimeout(0), nats.ReconnectBufSize(-1)}, "FlusherTimeout"},
		{"flusher timeout above DataTimeout", []nats.Option{nats.FlusherTimeout(time.Second), nats.ReconnectBufSize(-1)}, "FlusherTimeout"},
		{"reconnect buffer enabled", []nats.Option{nats.FlusherTimeout(25 * time.Millisecond)}, "ReconnectBufSize"},
	} {
		_, err := New(connect(c.opts...), cfg)
		if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: New = %v, want ErrConfig naming %s", c.name, err, c.want)
		}
	}
	if _, err := New(nil, cfg); !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("nil connection: New = %v, want ErrConfig naming the connection", err)
	}
	for _, opts := range [][]nats.Option{
		{nats.FlusherTimeout(25 * time.Millisecond), nats.ReconnectBufSize(-1)},
		{nats.FlusherTimeout(25 * time.Millisecond), nats.NoReconnect()},
	} {
		if _, err := New(connect(opts...), cfg); err != nil {
			t.Fatalf("New rejected a connection that meets the requirements: %v", err)
		}
	}
}
