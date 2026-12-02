"""Framework-free TCP progress probe; raw evidence, not a game benchmark."""
import argparse
import json
import pathlib
import socket
import struct
import sys
import threading
import time

parser = argparse.ArgumentParser()
parser.add_argument('role', choices=['server', 'client'])
parser.add_argument('--host', default='127.0.0.1')
parser.add_argument('--port', type=int, default=0)
parser.add_argument('--out', required=True)
parser.add_argument('--players', type=int, default=20)
parser.add_argument('--push-seconds', type=float, default=25)
args = parser.parse_args()
if not 1 <= args.players <= 20 or not 0 < args.push_seconds <= 30:
    parser.error('players must be 1..20; push-seconds must be in (0,30]')
rows = []

def read_exact(conn, size):
    body = bytearray()
    while len(body) < size:
        chunk = conn.recv(size - len(body))
        if not chunk:
            raise EOFError('connection ended')
        body.extend(chunk)
    return bytes(body)

def serve(conn, peer):
    row = {'peer': peer, 'requests': 0, 'replies_written': 0, 'pushes_written': 0, 'errors': []}
    rows.append(row)
    lock = threading.Lock()
    stop = threading.Event()
    origin = time.monotonic()
    def send(kind, number):
        with lock:
            conn.sendall(struct.pack('!BI', kind, number) + bytes(123))
    def push():
        try:
            for number in range(int(args.push_seconds * 20)):
                if stop.wait(max(0, origin + number * .05 - time.monotonic())):
                    return
                send(2, number)
                row['pushes_written'] += 1
            row['push_finished_seconds'] = time.monotonic() - origin
        except Exception as error:
            row['errors'].append('push: ' + repr(error))
    worker = threading.Thread(target=push)
    worker.start()
    try:
        while True:
            sequence = struct.unpack('!I', read_exact(conn, 25)[:4])[0]
            row['requests'] += 1
            send(1, sequence)
            row['replies_written'] += 1
    except EOFError:
        pass
    except Exception as error:
        row['errors'].append('read/reply: ' + repr(error))
    finally:
        stop.set()
        conn.close()
        worker.join()

def client(player):
    conn = socket.create_connection((args.host, args.port), timeout=10)
    conn.settimeout(None)
    conn.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
    row = {'player': player, 'local': conn.getsockname(), 'written': 0, 'acks': [], 'read_gaps': [], 'errors': []}
    rows.append(row)
    origin = time.monotonic()
    done = threading.Event()
    def read():
        last = time.monotonic()
        try:
            while True:
                kind, number = struct.unpack('!BI', read_exact(conn, 128)[:5])
                now = time.monotonic()
                if now - last > 1:
                    row['read_gaps'].append([last - origin, now - origin])
                last = now
                row['last_read_seconds'] = now - origin
                if kind == 1:
                    row['acks'].append([number, now - origin])
        except Exception as error:
            if not done.is_set():
                row['errors'].append(repr(error))
    reader = threading.Thread(target=read)
    reader.start()
    try:
        for sequence in range(300):
            time.sleep(max(0, origin + sequence * .05 - time.monotonic()))
            conn.sendall(struct.pack('!I', sequence) + bytes(21))
            row['written'] += 1
        time.sleep(max(0, origin + 35 - time.monotonic()))
    except Exception as error:
        row['errors'].append(repr(error))
    finally:
        done.set()
        conn.shutdown(socket.SHUT_RDWR)
        conn.close()
        reader.join()

workers = []
if args.role == 'server':
    listener = socket.socket()
    listener.bind((args.host, args.port))
    listener.listen()
    listener.settimeout(45)
    pathlib.Path(args.out + '.ready').write_text(json.dumps({'port': listener.getsockname()[1]}))
    for _ in range(args.players):
        conn, peer = listener.accept()
        conn.settimeout(45)
        conn.setsockopt(socket.IPPROTO_TCP, socket.TCP_NODELAY, 1)
        worker = threading.Thread(target=serve, args=(conn, peer))
        worker.start()
        workers.append(worker)
else:
    for player in range(args.players):
        worker = threading.Thread(target=client, args=(player,))
        worker.start()
        workers.append(worker)
for worker in workers:
    worker.join()
pathlib.Path(args.out).write_text(json.dumps(rows, indent=2) + '\n')
if len(rows) != args.players or any(row['errors'] for row in rows):
    sys.exit(1)
if args.role == 'client' and any(row['written'] != 300 or len(row['acks']) != 300 for row in rows):
    sys.exit(1)
