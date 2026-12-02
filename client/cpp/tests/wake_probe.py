#!/usr/bin/env python3
"""Exercise the real C ABI and report idle admission latency on loopback.

Run the same script against separate old/new shared libraries. The peer and
caller use one process's perf_counter_ns clock; server_received measures the
complete RS request, not the native SENT admission event. Correctness assertions
are separate from latency distributions and impose no microsecond threshold.
"""

import argparse
import ctypes as c
import hashlib
import json
import math
import platform
import random
import socket
import struct
import threading
import time
from pathlib import Path


class Options(c.Structure):
    _fields_ = [(name, c.c_uint32) for name in (
        "max_payload", "max_events", "max_requests", "connect_timeout_ms",
        "request_timeout_ms", "heartbeat_ms", "heartbeat_timeout_ms")]


class Event(c.Structure):
    _fields_ = [(name, c.c_uint32) for name in (
        "type", "message_id", "sequence", "kind")] + [
        ("generation", c.c_uint64), ("data", c.c_void_p),
        ("size", c.c_size_t), ("status", c.c_uint32)]


class Native:
    def __init__(self, library, queue_regression=False):
        self.lib = c.CDLL(str(library))
        signatures = {
            "roost_default_options": (Options, []),
            "roost_create": (c.c_void_p, [Options]),
            "roost_connect": (c.c_int, [c.c_void_p, c.c_char_p, c.c_uint16,
                                       c.c_void_p, c.c_size_t]),
            "roost_request": (c.c_uint32, [c.c_void_p, c.c_uint32,
                                           c.c_uint32, c.c_void_p, c.c_size_t]),
            "roost_request_with_timeout": (c.c_uint32, [c.c_void_p, c.c_uint32,
                c.c_uint32, c.c_void_p, c.c_size_t, c.c_uint32]),
            "roost_cancel": (c.c_int, [c.c_void_p, c.c_uint32]),
            "roost_poll": (c.c_int, [c.c_void_p, c.POINTER(Event)]),
            "roost_disconnect": (None, [c.c_void_p]),
            "roost_destroy": (None, [c.c_void_p]),
        }
        for name, (result, args) in signatures.items():
            function = getattr(self.lib, name)
            function.restype, function.argtypes = result, args
        options = self.lib.roost_default_options()
        options.heartbeat_ms = 0
        options.request_timeout_ms = 2000
        if queue_regression:
            options.max_payload = 16 << 20
            options.max_requests = 256
            options.max_events = 512
        self.handle = self.lib.roost_create(options)
        assert self.handle, "roost_create failed"

    def connect(self, port, address=b"127.0.0.1"):
        assert self.lib.roost_connect(self.handle, address, port, b"ticket", 6)

    def request(self, body, route=100, timeout_ms=0):
        if timeout_ms:
            return self.lib.roost_request_with_timeout(
                self.handle, route, route + 1, body, len(body), timeout_ms)
        return self.lib.roost_request(self.handle, route, route + 1,
                                      body, len(body))

    def poll(self):
        event = Event()
        if not self.lib.roost_poll(self.handle, c.byref(event)):
            return None
        return {name: getattr(event, name) for name in (
            "type", "message_id", "sequence", "generation", "status")} | {
            "body": c.string_at(event.data, event.size) if event.size else b""}

    def wait(self, kind, sequence=None):
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            event = self.poll()
            if event:
                if event["type"] == kind and (
                        sequence is None or event["sequence"] == sequence):
                    return event
                assert event["type"] not in (4, 5), event
            else:
                time.sleep(0.0001)
        raise AssertionError("native event deadline")

    def disconnect(self):
        self.lib.roost_disconnect(self.handle)

    def close(self):
        if self.handle:
            self.lib.roost_destroy(self.handle)
            self.handle = None


class Peer:
    def __init__(self):
        self.listener = socket.socket()
        self.listener.bind(("127.0.0.1", 0))
        self.listener.listen()
        self.listener.settimeout(0.1)
        self.port = self.listener.getsockname()[1]
        self.stop = threading.Event()
        self.received = {}
        self.errors = []
        self.blocked_header = threading.Event()
        self.release_body = threading.Event()
        self.thread = threading.Thread(target=self.run)
        self.thread.start()

    def exact(self, conn, size):
        result = bytearray()
        while len(result) < size and not self.stop.is_set():
            try:
                part = conn.recv(size - len(result))
            except socket.timeout:
                continue
            if not part:
                raise EOFError
            result.extend(part)
        if len(result) != size:
            raise EOFError
        return bytes(result)

    def serve(self, conn):
        conn.settimeout(0.1)
        conn.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        authenticated = False
        while not self.stop.is_set():
            magic, version, flags, route, seq, size = struct.unpack(
                "!2sBBIII", self.exact(conn, 16))
            assert (magic, version, flags) == (b"RS", 2, 0) and size <= 16 << 20
            if route == 300:
                self.blocked_header.set()
                while not self.release_body.wait(.1):
                    if self.stop.is_set():
                        raise EOFError
            body = self.exact(conn, size)
            received_at = time.perf_counter_ns()
            if not authenticated:
                assert route == 0 and seq == 1 and body.endswith(b"ticket")
                authenticated = True
                reply, payload = 0, b""
            elif route == 100:
                self.received[body] = received_at
                reply, payload = 101, body
            elif route == 200:
                # Keep cancellation independent from a racing successful reply.
                continue
            elif route == 300:
                reply, payload = 301, b"bulk-complete"
            else:
                raise AssertionError(f"unexpected route {route}")
            conn.sendall(struct.pack("!2sBBIII", b"RS", 2, 0, reply, seq,
                                     len(payload)) + payload)

    def run(self):
        try:
            while not self.stop.is_set():
                try:
                    conn, _ = self.listener.accept()
                except socket.timeout:
                    continue
                with conn:
                    try:
                        self.serve(conn)
                    except (EOFError, ConnectionResetError, BrokenPipeError):
                        pass  # Explicit lifecycle tests may stop at any point.
        except Exception as error:
            self.errors.append(repr(error))

    def close(self):
        self.stop.set()
        self.thread.join(3)
        self.listener.close()
        assert not self.thread.is_alive(), "peer did not stop"
        assert not self.errors, self.errors


def distribution(values):
    values = sorted(values)
    if not values:
        return {}
    return {label: values[min(len(values) - 1, math.ceil(q * len(values)) - 1)]
            for label, q in (("p50", .5), ("p95", .95), ("p99", .99),
                             ("max", 1.0))}


def canceled_queue_regression(library):
    """A valid request behind canceled heads must retain its real deadline."""
    peer = Peer()
    native = None
    try:
        native = Native(library, queue_regression=True)
        native.connect(peer.port)
        native.wait(1)
        # Stop the peer at the bulk header, keeping the native outgoing write
        # occupied while the entire command queue and its cancellations form.
        bulk = native.request(bytes(16 << 20), 300, 5000)
        assert bulk and peer.blocked_header.wait(2), "bulk read barrier failed"
        canceled = set()
        for _ in range(192):
            seq = native.request(b"cancel-before-send", 200, 5000)
            assert seq and native.lib.roost_cancel(native.handle, seq)
            canceled.add(seq)
        assert len(canceled) == 192
        assert native.poll() is None, "bulk barrier did not hold the command queue"
        body = b"valid-after-canceled-heads"
        tail = native.request(body, 100, 1000)
        assert tail, "tail request was rejected"
        peer.release_body.set()
        completed = set()
        deadline = time.monotonic() + 5
        while len(completed) != 194 and time.monotonic() < deadline:
            event = native.poll()
            if not event:
                time.sleep(.0001)
                continue
            seq = event["sequence"]
            assert seq not in completed, "duplicate request completion"
            if seq in canceled:
                assert event["type"] == 4 and event["status"] == 3, event
            elif seq == bulk:
                assert event["type"] == 2 and event["body"] == b"bulk-complete", event
            elif seq == tail:
                assert event["type"] == 2 and event["body"] == body, (
                    "valid tail request failed behind canceled heads", event)
            else:
                raise AssertionError(event)
            completed.add(seq)
        assert len(completed) == 194, "command-queue completion deadline"
    finally:
        if native:
            native.close()
        peer.close()


def run(args):
    peer = Peer()
    native = None
    observations = []
    try:
        native = Native(args.library)
        assert native.request(b"not ready") == 0
        native.connect(peer.port, b"invalid-numeric-address")
        native.wait(5)
        assert native.poll() is None, "duplicate connection-failure event"
        native.connect(peer.port)
        generation = native.wait(1)["generation"]
        randomizer = random.Random(20261201)
        for ordinal in range(args.samples):
            # Vary phase relative to the old 10ms poll without changing payload.
            time.sleep(randomizer.uniform(.002, .018))
            body = struct.pack("!Q", ordinal) + bytes(range(120))
            admitted_at = time.perf_counter_ns()
            seq = native.request(body)
            admitted_return = time.perf_counter_ns()
            assert seq, "idle request rejected"
            event = native.wait(2, seq)
            response_at = time.perf_counter_ns()
            assert event["body"] == body and event["generation"] == generation
            observations.append({
                "ordinal": ordinal, "sequence": seq,
                "admit_call_ms": (admitted_return - admitted_at) / 1e6,
                "admit_to_peer_ms": (peer.received[body] - admitted_at) / 1e6,
                "admit_to_response_ms": (response_at - admitted_at) / 1e6,
            })

        seq = native.request(b"cancel", 200)
        assert seq and native.lib.roost_cancel(native.handle, seq)
        assert native.wait(4, seq)["status"] in (3, 4)

        # Lifecycle/poll stay on this thread; only admission races disconnect.
        producing = threading.Event()
        finish = threading.Event()
        producer_errors = []

        def produce():
            try:
                while not finish.is_set():
                    native.request(b"concurrent", 200)
                    producing.set()
                    time.sleep(.0001)
            except Exception as error:
                producer_errors.append(repr(error))

        producer = threading.Thread(target=produce)
        producer.start()
        assert producing.wait(1)
        native.disconnect()
        finish.set()
        producer.join(1)
        assert not producer.is_alive() and not producer_errors, producer_errors
        native.wait(5)
        assert native.poll() is None and native.request(b"stopped") == 0

        for ordinal in range(8):
            native.connect(peer.port)
            current = native.wait(1)["generation"]
            assert current > generation, "reconnect reused old generation"
            generation = current
            body = b"reconnect" + bytes([ordinal])
            seq = native.request(body)
            assert seq and native.wait(2, seq)["body"] == body
            native.disconnect()
            native.wait(5)
            assert native.poll() is None, "duplicate disconnect event"
        for _ in range(4):
            native.connect(peer.port)
            native.disconnect()  # Also wake/stop during connection setup.
            native.wait(5)
            assert native.poll() is None
    finally:
        if native:
            native.close()
        peer.close()

    if args.queue_regression:
        canceled_queue_regression(args.library)

    result = {
        "library": str(args.library),
        "library_sha256": hashlib.sha256(args.library.read_bytes()).hexdigest(),
        "platform": platform.platform(), "samples": args.samples,
        "payload_bytes": 128, "transport": "native C ABI legacy TCP loopback",
        "clock": "same-process perf_counter_ns", "correctness": "passed",
        "canceled_queue_regression": args.queue_regression,
        "notes": "Response includes 0.1ms Python polling; no latency pass/fail threshold.",
        "latency_ms": {name: distribution([row[name] for row in observations])
                       for name in ("admit_call_ms", "admit_to_peer_ms",
                                    "admit_to_response_ms")},
        "observations": observations,
    }
    if args.output:
        args.output.parent.mkdir(parents=True, exist_ok=True)
        args.output.write_text(json.dumps(result, indent=2) + "\n")
    print(json.dumps({key: value for key, value in result.items()
                      if key != "observations"}, indent=2))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--library", type=Path, required=True)
    parser.add_argument("--samples", type=int, default=120)
    parser.add_argument("--output", type=Path)
    parser.add_argument("--queue-regression", action="store_true",
                        help="Also test a valid deadline behind 192 canceled commands")
    arguments = parser.parse_args()
    arguments.library = arguments.library.resolve(strict=True)
    assert 0 <= arguments.samples <= 10000
    run(arguments)
