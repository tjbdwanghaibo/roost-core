package mmofight

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"testing"
	"time"
)

type sample struct {
	msg             message
	bytes           int
	readAt, applied time.Time
}
type notice struct {
	sample
	trace []sample
	state map[int]int64
	err   error
}
type client struct {
	c       net.Conn
	control chan notice
}

func connect(t *testing.T, addr, key string) (*client, notice, time.Duration) {
	t.Helper()
	start := time.Now()
	c, err := net.DialTimeout("tcp4", addr, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	cl := &client{c: c, control: make(chan notice, 128)}
	go cl.read()
	_, err = cl.write(request{Op: "join", Key: key})
	if err != nil {
		t.Fatal(err)
	}
	full := cl.wait(t, "full")
	return cl, full, full.applied.Sub(start)
}
func (cl *client) write(in request) (time.Time, error) {
	b, err := json.Marshal(in)
	if err != nil {
		return time.Time{}, err
	}
	b = append(b, '\n')
	if err = cl.c.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return time.Time{}, err
	}
	start := time.Now() // 序列化已完成；紧挨真正的 TCP Write。同进程的所有读端共享 Go 单调时钟。
	_, err = cl.c.Write(b)
	return start, err
}
func (cl *client) read() {
	reader := bufio.NewReaderSize(cl.c, 4096)
	state := map[int]int64{}
	var trace []sample
	for {
		line, err := reader.ReadSlice('\n')
		at := time.Now()
		if err != nil {
			cl.control <- notice{err: err}
			return
		}
		var m message
		if err = json.Unmarshal(line, &m); err != nil {
			cl.control <- notice{err: err}
			return
		}
		switch m.Kind {
		case "full":
			state = map[int]int64{}
			for _, u := range m.Units {
				if _, ok := state[u.ID]; ok {
					cl.control <- notice{err: fmt.Errorf("duplicate snapshot id %d", u.ID)}
					return
				}
				state[u.ID] = u.HP
			}
		case "delta":
			for _, u := range m.Units {
				old, ok := state[u.ID]
				if !ok || old-1 != u.HP {
					cl.control <- notice{err: fmt.Errorf("bad delta for %d: present=%v old=%d new=%d", u.ID, ok, old, u.HP)}
					return
				}
				state[u.ID] = u.HP
			}
		case "ack", "fence":
		default:
			cl.control <- notice{err: fmt.Errorf("unexpected server message: %+v", m)}
			return
		}
		s := sample{m, len(line), at, time.Now()} // 只有整帧解码并写入本席副本后才记 apply；不把 ACK 当应用延迟。
		switch m.Kind {
		case "delta":
			trace = append(trace, s)
		case "ack":
			trace = append(trace, s)
			cl.control <- notice{sample: s}
		case "full":
			cl.control <- notice{sample: s, state: maps.Clone(state)}
		case "fence":
			cl.control <- notice{sample: s, trace: trace, state: maps.Clone(state)}
			trace = nil
		}
	}
}
func (cl *client) wait(t *testing.T, kind string) notice {
	t.Helper()
	select {
	case n := <-cl.control:
		if n.err != nil {
			t.Fatal(n.err)
		}
		if n.msg.Kind != kind {
			t.Fatalf("want %s, got %+v", kind, n.msg)
		}
		return n
	case <-time.After(5 * time.Second):
		t.Fatalf("timeout waiting for %s", kind)
	}
	return notice{}
}
func (cl *client) fence(t *testing.T) notice {
	t.Helper()
	if _, err := cl.write(request{Op: "fence"}); err != nil {
		t.Fatal(err)
	}
	return cl.wait(t, "fence")
}
func (cl *client) ack(t *testing.T, nonce, status string) {
	t.Helper()
	n := cl.wait(t, "ack")
	if n.msg.Status != status || n.msg.Nonce != nonce {
		t.Fatalf("bad ack: %+v", n.msg)
	}
}
