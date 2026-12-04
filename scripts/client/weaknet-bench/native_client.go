//go:build nativebench && cgo && (linux || darwin)

package main

/*
#cgo CFLAGS: -I${SRCDIR}/../../../client/cpp/include
#cgo linux LDFLAGS: -ldl
#include "native_bridge.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"time"
	"unsafe"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/robot/transport"
)

// The owner is the C ABI engine thread: connect, poll and destroy stay on it.
// request is explicitly concurrent in the public ABI. The mutex also prevents
// a response being polled before its native->benchmark sequence mapping exists.
type nativeClientConn struct {
	mu         sync.Mutex
	library    *C.bench_native_library
	client     *C.roost_client
	pending    map[uint32]uint32
	packets    chan *wire.Packet
	ready      chan error
	stop, done chan struct{}
	stopOnce   sync.Once
	err        error
	address    string
	active     dualconn.Mode
	switches   uint64
	report     nativeClientReport
}

func dialNativeClient(ctx context.Context, o options, player int) (transport.Conn, error) {
	if err := currentWorkload(o); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(o.NativeLibrary) || net.ParseIP(o.Host) == nil || o.NativePoll <= 0 {
		return nil, errors.New("native benchmark requires an absolute library path, numeric host and positive poll interval")
	}
	c := &nativeClientConn{pending: make(map[uint32]uint32), packets: make(chan *wire.Packet, 128),
		ready: make(chan error, 1), stop: make(chan struct{}), done: make(chan struct{}),
		address: net.JoinHostPort(o.Host, strconv.Itoa(o.Port))}
	go c.owner(ctx, o, player)
	select {
	case err := <-c.ready:
		if err != nil {
			_ = c.Close()
			return nil, err
		}
		return c, nil
	case <-ctx.Done():
		_ = c.Close()
		return nil, ctx.Err()
	}
}

func (c *nativeClientConn) owner(ctx context.Context, o options, player int) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var terminal error
	defer func() {
		c.mu.Lock()
		if terminal == nil {
			terminal = net.ErrClosed
		}
		c.err = terminal
		if c.client != nil {
			// Best effort only: cancellation does not undo an admitted business input.
			for seq, original := range c.pending {
				c.report.PendingAtClose = append(c.report.PendingAtClose, original)
				if C.bench_native_cancel(c.library, c.client, C.uint32_t(seq)) != 0 {
					c.report.CancelRequestedAtClose = append(c.report.CancelRequestedAtClose, original)
				}
			}
			slices.Sort(c.report.PendingAtClose)
			slices.Sort(c.report.CancelRequestedAtClose)
			clear(c.pending)
			C.bench_native_destroy(c.library, c.client)
			c.client = nil
		}
		if c.library != nil {
			C.bench_native_close(c.library)
			c.library = nil
		}
		c.mu.Unlock()
		select {
		case c.ready <- terminal:
		default:
		}
		close(c.packets)
		close(c.done)
	}()
	// ABI version and the absence of optional exports cannot identify a current SDK.
	// Only the KCP arm requires the artifact pinned when building this client.
	if o.Mode == "hybrid" {
		if terminal = verifyNativeKCPArtifact(o.NativeLibrary, nativeKCPArtifactSHA256); terminal != nil {
			return
		}
	}
	path := C.CString(o.NativeLibrary)
	var why *C.char
	lib := C.bench_native_open(path, &why)
	C.free(unsafe.Pointer(path))
	if lib == nil {
		terminal = fmt.Errorf("native library: %s", C.GoString(why))
		return
	}
	c.library = lib
	if C.bench_native_abi(lib) != 2 {
		terminal = errors.New("native benchmark requires C ABI 2")
		return
	}
	opts := C.bench_native_defaults(lib)
	opts.heartbeat_ms = 0 // Match the Go benchmark's lack of application heartbeat.
	c.report = nativeClientReport{Library: o.NativeLibrary, ABI: 2, PollIntervalNS: int64(o.NativePoll),
		MaxRequests: uint32(opts.max_requests), MaxEvents: uint32(opts.max_events),
		RequestTimeoutMS: uint32(opts.request_timeout_ms), HeartbeatMS: uint32(opts.heartbeat_ms),
		WriteSemantics: "C ABI request admission and payload copy; not socket completion or business ACK",
		ReadSemantics:  "C ABI event delivery, copied before next poll; includes configured poll cadence; Go observer decodes domain state"}
	if o.Mode == "hybrid" {
		c.report.KCPArtifactSHA256 = nativeKCPArtifactSHA256
	}
	c.client = C.bench_native_create(lib, opts)
	if c.client == nil {
		terminal = errors.New("native roost_create failed")
		return
	}
	host, key := C.CString(o.Host), C.CString(o.Key)
	ticketText := fmt.Sprintf("%s:%d", o.Ticket, player)
	ticket := C.CBytes([]byte(ticketText))
	hybrid := C.int(0)
	if o.Mode == "hybrid" {
		hybrid = 1
	}
	connected := C.bench_native_connect(lib, c.client, host, C.uint16_t(o.Port), (*C.uint8_t)(ticket), C.size_t(len(ticketText)), hybrid, key)
	C.free(unsafe.Pointer(host))
	C.free(unsafe.Pointer(key))
	C.free(ticket)
	if connected == 0 {
		terminal = errors.New("native connect rejected")
		return
	}
	tick := time.NewTicker(o.NativePoll)
	defer tick.Stop()
	connectDeadline := time.Now().Add(time.Duration(opts.connect_timeout_ms) * time.Millisecond)
	ready := false
	for {
		select {
		case <-ctx.Done():
			terminal = ctx.Err()
			return
		case <-c.stop:
			return
		default:
		}
		c.mu.Lock()
		var event C.roost_event
		found := C.bench_native_poll(lib, c.client, &event) != 0
		active := dualconn.Mode(C.bench_native_active(lib, c.client))
		var packet *wire.Packet
		if found {
			c.report.PollEvents++
			switch event._type {
			case C.ROOST_READY:
				c.report.ReadyCount++
				if ready {
					terminal = errors.New("native emitted repeated READY")
				} else {
					ready = true
				}
			case C.ROOST_RESPONSE, C.ROOST_REQUEST_FAILED:
				seq := uint32(event.sequence)
				original, exists := c.pending[seq]
				delete(c.pending, seq)
				if !exists {
					terminal = fmt.Errorf("native event for unknown request %d", seq)
					break
				}
				if event._type == C.ROOST_REQUEST_FAILED {
					c.report.Failures = append(c.report.Failures, nativeFailure{seq, original, uint32(event.status)})
					terminal = fmt.Errorf("native request %d (benchmark %d) failed, status=%d", seq, original, event.status)
					break
				}
				c.report.Responses++
				packet = &wire.Packet{MsgID: uint32(event.message_id), Seq: original, Flags: byte(event.kind) << 1,
					Payload: C.GoBytes(unsafe.Pointer(event.data), C.int(event.size))}
			case C.ROOST_PUSH:
				c.report.Pushes++
				packet = &wire.Packet{MsgID: uint32(event.message_id), Seq: uint32(event.sequence), Flags: 1 | byte(event.kind)<<1,
					Payload: C.GoBytes(unsafe.Pointer(event.data), C.int(event.size))}
			case C.ROOST_CLOSED:
				terminal = fmt.Errorf("native CLOSED: %s", C.GoStringN((*C.char)(unsafe.Pointer(event.data)), C.int(event.size)))
			default:
				terminal = fmt.Errorf("unexpected native event type %d", event._type)
			}
		}
		if ready {
			if c.active == dualconn.UDP && active == dualconn.TCP {
				c.switches++
			}
			c.active = active
		}
		c.mu.Unlock()
		if terminal != nil {
			return
		}
		if found && event._type == C.ROOST_READY {
			c.ready <- nil
		}
		if packet != nil {
			select {
			case c.packets <- packet:
			case <-ctx.Done():
				terminal = ctx.Err()
				return
			case <-c.stop:
				return
			}
		}
		if found {
			continue
		} // Drain before sleeping; polling does not drive native I/O.
		if !ready && time.Now().After(connectDeadline) {
			terminal = errors.New("native READY timeout")
			return
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			terminal = ctx.Err()
			return
		case <-c.stop:
			return
		}
	}
}

func (c *nativeClientConn) ReadPacket() (*wire.Packet, error) {
	packet, ok := <-c.packets
	if ok {
		return packet, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return nil, c.err
}

func (c *nativeClientConn) WritePackets(packets []*wire.Packet) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.client == nil || c.err != nil {
		if c.err != nil {
			return c.err
		}
		return net.ErrClosed
	}
	select {
	case <-c.stop:
		return net.ErrClosed
	default:
	}
	for _, packet := range packets {
		if packet == nil || packet.Flags != 0 {
			return errors.New("native benchmark expects PB requests")
		}
		var reply uint32
		switch packet.MsgID {
		case inputMessage:
			reply = inputReply
		case snapshotMessage:
			reply = snapshotReply
		default:
			return fmt.Errorf("native benchmark unsupported request %d", packet.MsgID)
		}
		var payload *C.uint8_t
		if len(packet.Payload) != 0 {
			payload = (*C.uint8_t)(unsafe.Pointer(&packet.Payload[0]))
		}
		seq := uint32(C.bench_native_request(c.library, c.client, C.uint32_t(packet.MsgID), C.uint32_t(reply), payload, C.size_t(len(packet.Payload))))
		if seq == 0 {
			c.report.AdmissionRejected++
			return errors.New("native request admission rejected")
		}
		c.pending[seq] = packet.Seq
		c.report.Admitted++
	}
	return nil
}

func (c *nativeClientConn) Close() error {
	c.stopOnce.Do(func() { close(c.stop) })
	<-c.done
	return nil
}
func (c *nativeClientConn) RemoteAddr() string { return c.address }
func (c *nativeClientConn) BenchmarkLink() (dualconn.Mode, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active, c.switches
}
func (c *nativeClientConn) NativeReport() nativeClientReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	report := c.report
	report.Failures = slices.Clone(report.Failures)
	report.PendingAtClose = slices.Clone(report.PendingAtClose)
	report.CancelRequestedAtClose = slices.Clone(report.CancelRequestedAtClose)
	return report
}
