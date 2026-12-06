//go:build cgo

// The optional native plugin links this package as a Go c-archive. QUIC and its
// TCP standby use the same implementation as the Go Robot.
package main

/*
#include <stdint.h>
#include <stddef.h>
typedef void (*roost_quic_waker)(uintptr_t);
static inline void notify_native(roost_quic_waker f, uintptr_t token) { f(token); }
*/
import "C"

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"os"
	"runtime/cgo"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
)

type bridge struct {
	ctx       context.Context
	cancel    context.CancelFunc
	threads   sync.WaitGroup
	mu        sync.Mutex
	conn      *dualconn.Conn
	err       error
	unread    []byte
	drained   chan struct{}
	migrating bool
	waker     C.roost_quic_waker
	token     C.uintptr_t
}

func state(h C.uintptr_t) *bridge { return cgo.Handle(h).Value().(*bridge) }
func (s *bridge) notify()         { C.notify_native(s.waker, s.token) }
func (s *bridge) fail(err error) {
	s.mu.Lock()
	if s.err == nil {
		s.err = err
	}
	s.mu.Unlock()
	s.notify()
}

func (s *bridge) run(opts dualconn.DialOptions, host, ca string) {
	defer s.threads.Done()
	conf := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: host}
	if ca != "" {
		conf.RootCAs = x509.NewCertPool()
		if !conf.RootCAs.AppendCertsFromPEM([]byte(ca)) {
			s.fail(errors.New("invalid QUIC trust root PEM"))
			return
		}
	}
	conn, err := dualconn.DialQUIC(s.ctx, opts, conf)
	if err != nil {
		s.fail(err)
		return
	}
	s.mu.Lock()
	if s.ctx.Err() != nil {
		s.mu.Unlock()
		conn.Close()
		return
	}
	s.conn = conn
	s.mu.Unlock()
	s.notify()
	// A single reusable chunk bounds the lookahead. The next Read only runs
	// after the engine drains this chunk, preserving Session backpressure.
	buf := make([]byte, 16<<10)
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			s.mu.Lock()
			s.unread = buf[:n]
			s.mu.Unlock()
			s.notify()
			select {
			case <-s.drained:
			case <-s.ctx.Done():
				return
			}
		}
		if err != nil {
			s.fail(err)
			return
		}
	}
}

//export rq_open
func rq_open(address *C.char, port C.uint16_t, mode C.uint32_t, host *C.char, ca *C.char, limit C.uint32_t, timeout C.uint32_t, wake C.roost_quic_waker, token C.uintptr_t) C.uintptr_t {
	if address == nil || host == nil || wake == nil || port == 0 || timeout == 0 || (mode < 1 || mode > 3) || limit < 16416 || limit > 64<<20 {
		return 0
	}
	ip, name := C.GoString(address), C.GoString(host)
	if _, err := netip.ParseAddr(ip); err != nil || name == "" {
		return 0
	}
	opts := dualconn.DialOptions{Address: net.JoinHostPort(ip, strconv.Itoa(int(port))), Mode: dualconn.Mode(mode), MaxBufferedBytes: int(limit), HandshakeTimeout: time.Duration(timeout) * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	s := &bridge{ctx: ctx, cancel: cancel, drained: make(chan struct{}, 1), waker: wake, token: token}
	h := cgo.NewHandle(s)
	s.threads.Add(1)
	go s.run(opts, name, C.GoString(ca))
	return C.uintptr_t(h)
}

//export rq_status
func rq_status(h C.uintptr_t, msg *C.char, capacity C.size_t) C.int {
	s := state(h)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		if capacity > 0 {
			data := unsafe.Slice((*byte)(unsafe.Pointer(msg)), int(capacity))
			n := copy(data[:len(data)-1], s.err.Error())
			data[n] = 0
		}
		return -1
	}
	if s.conn == nil {
		return 0
	}
	if len(s.unread) > 0 {
		return 2
	}
	return 1
}

//export rq_read
func rq_read(h C.uintptr_t, ptr *C.uint8_t, size C.size_t) C.int {
	s := state(h)
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.unread) == 0 || size == 0 {
		return 0
	}
	count := min(uint64(size), uint64(len(s.unread)))
	n := copy(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), int(count)), s.unread)
	s.unread = s.unread[n:]
	if len(s.unread) == 0 {
		s.drained <- struct{}{}
	}
	return C.int(n)
}

//export rq_write
func rq_write(h C.uintptr_t, ptr *C.uint8_t, size C.size_t) C.int {
	s := state(h)
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn == nil || size == 0 {
		return 0
	}
	if size > 64<<20 {
		s.fail(dualconn.ErrCapacity)
		return -1
	}
	// A blocked admission returns control to the caller so it can service
	// incoming events and cancel. Conn.Write admits a complete message or none.
	conn.SetWriteDeadline(time.Now().Add(time.Millisecond))
	n, err := conn.Write(unsafe.Slice((*byte)(unsafe.Pointer(ptr)), int(size)))
	if errors.Is(err, os.ErrDeadlineExceeded) {
		return 0
	}
	if err != nil {
		s.fail(err)
		return -1
	}
	return C.int(n)
}

//export rq_active
func rq_active(h C.uintptr_t) C.uint32_t {
	s := state(h)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conn == nil {
		return 0
	}
	return C.uint32_t(s.conn.Stats().Active)
}

//export rq_migrate
func rq_migrate(h C.uintptr_t) C.int {
	s := state(h)
	s.mu.Lock()
	if s.conn == nil || s.err != nil || s.migrating || s.conn.Stats().Active != dualconn.UDP {
		s.mu.Unlock()
		return 0
	}
	conn := s.conn
	s.migrating = true
	s.threads.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.threads.Done()
		ctx, cancel := context.WithTimeout(s.ctx, 3*time.Second)
		defer cancel()
		// A failed probe leaves the existing path or the TCP standby in service.
		_ = conn.MigrateQUIC(ctx, nil)
		s.mu.Lock()
		s.migrating = false
		s.mu.Unlock()
	}()
	return 1
}

//export rq_destroy
func rq_destroy(h C.uintptr_t) {
	s := state(h)
	s.cancel()
	s.mu.Lock()
	conn := s.conn
	s.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
	// The callback holds a native wakeup address, so join before its owner
	// releases it, even when cancellation races the TLS handshake.
	s.threads.Wait()
	cgo.Handle(h).Delete()
}
func main() {}
