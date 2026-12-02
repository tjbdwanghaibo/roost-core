package dualconn

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
)

type partialRecordSocket struct {
	net.Conn
	buffer    bytes.Buffer
	remaining int
}

func (p *partialRecordSocket) Write(b []byte) (int, error) {
	n := min(len(b), p.remaining)
	p.buffer.Write(b[:n])
	p.remaining -= n
	if n < len(b) {
		return n, io.ErrClosedPipe
	}
	return n, nil
}

func TestTCPRecordCountsPartialWrite(t *testing.T) {
	socket := &partialRecordSocket{remaining: 7}
	conn := &trackedTCP{Conn: socket}
	if err := writeRecord(conn, []byte("payload")); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("partial write error: %v", err)
	}
	if conn.written.Load() != 7 || conn.lastWrite.Load() == 0 || !bytes.Equal(socket.buffer.Bytes(), []byte{0, 0, 0, 7, 'p', 'a', 'y'}) {
		t.Fatalf("partial record or byte accounting changed: %x, %d", socket.buffer.Bytes(), conn.written.Load())
	}
}
