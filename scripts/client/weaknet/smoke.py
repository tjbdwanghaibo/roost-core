#!/usr/bin/env python3
"""少量真实 TCP/UDP 回声，用于验证 namespace 可达和 netem 计数，不输出性能结论。"""
import argparse
import json
import pathlib
import socket
import threading


def serve(state):
    tcp = socket.socket()
    tcp.bind(("127.0.0.1", 0))
    tcp.listen()
    port = tcp.getsockname()[1]
    udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    udp.bind(("127.0.0.1", port))

    def connection(conn):
        with conn:
            while body := conn.recv(65536):
                conn.sendall(body)

    def datagrams():
        while True:
            body, peer = udp.recvfrom(2048)
            udp.sendto(body, peer)

    threading.Thread(target=datagrams, daemon=True).start()
    pathlib.Path(state).write_text(json.dumps({"port": port}) + "\n")
    print(json.dumps({"port": port}), flush=True)
    try:
        while True:
            conn, _ = tcp.accept()
            threading.Thread(target=connection, args=(conn,), daemon=True).start()
    finally:
        tcp.close()
        udp.close()


def client(host, port, messages):
    body = b"weaknet-packet-check" * 54
    with socket.create_connection((host, port), timeout=10) as tcp:
        for _ in range(messages):
            tcp.sendall(body)
            got = bytearray()
            while len(got) < len(body):
                part = tcp.recv(len(body) - len(got))
                if not part:
                    raise RuntimeError("TCP ended before complete echo")
                got.extend(part)
            assert got == body
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as udp:
        udp.settimeout(2)
        for attempt in range(3):
            udp.sendto(body, (host, port))
            try:
                got, _ = udp.recvfrom(2048)
                assert got == body
                break
            except socket.timeout:
                if attempt == 2:
                    raise
    print(json.dumps({"tcp_messages": messages, "bytes_per_message": len(body), "udp_echo": True}))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    sub = parser.add_subparsers(dest="command", required=True)
    server = sub.add_parser("serve")
    server.add_argument("--state", required=True)
    check = sub.add_parser("client")
    check.add_argument("--host", required=True)
    check.add_argument("--port", required=True, type=int)
    check.add_argument("--messages", type=int, default=128)
    args = parser.parse_args()
    if args.command == "serve":
        serve(args.state)
    else:
        client(args.host, args.port, args.messages)
