"""One test invocation, one private loopback cluster. No shared service, DB or port.
The launcher only needs the built binaries and generated consumer in the run directory.
"""
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import time

out = Path(sys.argv[1]).resolve(strict=True)
children = []
env = os.environ.copy()


def spawn(name, args, cwd=out, stdout=None):
    log = open(out / (name + '.log'), 'wb') if stdout is None else stdout
    try:
        p = subprocess.Popen(args, cwd=cwd, env=env, stdout=log, stderr=subprocess.STDOUT)
    finally:
        if stdout is None:
            log.close()
    children.append((name, p))
    return p


def stopping(signum, frame):
    raise SystemExit(128 + signum)


def healthy():
    for name, p in children:
        if p.poll() is not None:
            raise RuntimeError(f'{name} exited ({p.returncode}); see {out}/{name}.log')


def wait_tcp(port):
    until = time.monotonic() + 15
    while time.monotonic() < until:
        healthy()
        try:
            with socket.create_connection(('127.0.0.1', port), timeout=.25):
                return
        except OSError:
            time.sleep(.05)
    raise RuntimeError(f'port {port} not ready; see logs in {out}')


def host(port):
    return f'127.0.0.1:{port}'


for sig in (signal.SIGINT, signal.SIGTERM):
    signal.signal(sig, stopping)
try:
    # 同时占住所有候选端口避免重复；释放后若被外进程先占，子进程启动失败就中止，不复用外部服务。
    sockets = [socket.socket() for _ in range(5)]
    try:
        for s in sockets:
            s.bind(('127.0.0.1', 0))
        np, rp, ep, pp, relay = (s.getsockname()[1] for s in sockets)
    finally:
        for s in sockets:
            s.close()
    nats = 'nats://' + host(np)
    etcd = 'http://' + host(ep)
    peer = 'http://' + host(pp)
    env.update(ROOM_ROUNDS_NATS=nats, ROOM_ROUNDS_REDIS=host(rp), ROOM_ROUNDS_ETCD=host(ep),
               ROOM_ROUNDS_RELAY=host(relay))
    spawn('nats', ['nats-server', '-a', '127.0.0.1', '-p', str(np)])
    spawn('redis', ['redis-server', '--bind', '127.0.0.1', '--port', str(rp), '--save', '', '--appendonly', 'no'])
    spawn('etcd', ['etcd', '--name', 'rounds', '--data-dir', str(out/'etcd-data'),
                   '--listen-client-urls', etcd, '--advertise-client-urls', etcd,
                   '--listen-peer-urls', peer, '--initial-advertise-peer-urls', peer,
                   '--initial-cluster', 'rounds='+peer, '--log-level', 'warn'])
    for port in (np, rp, ep):
        wait_tcp(port)
    for name, sid in [('physx', 7801), ('jolt', 7803)]:
        cfg = {'sid': sid, 'log': {'level': 'info', 'file': False},
               'singleton': {'enabled': True, 'key_prefix': '/room-rounds/singleton'},
               'nats': {'url': nats, 'prefix': 'room-rounds'}, 'etcd': {'endpoints': [host(ep)]}}
        if name == 'physx':
            cfg['physicsroom'] = {'entity_kind': 240, 'entity_category': 1}
        path = out/(name+'.json')
        path.write_text(json.dumps(cfg))
        spawn(name, [out/'bin'/(name+'-owner'), 'physicsroom', '--config', path])
    test = spawn('test', [out/'bin/rounds.test', '-test.v', '-test.count=1', '-test.timeout=90s',
                          '-test.run=^TestBusinessRoomRounds$'], cwd=out/'project'/'game'/'handler', stdout=sys.stdout.buffer)
    while test.poll() is None:
        for name, p in children[:-1]:
            if p.poll() is not None:
                raise RuntimeError(f'{name} died; see {out}/{name}.log')
        time.sleep(.1)
    sys.exit(test.returncode)
finally:
    for _, p in reversed(children):
        if p.poll() is None:
            p.terminate()
        try:
            p.wait(timeout=4)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait()
