"""SIGKILL the seed Room process, restart the private Mongo and cold-load the same world.

The native owner is deliberately NOT restarted. The business process has no
contract for recovering Jolt's transient simulation after an owner restart.
"""
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import sys
import time

from private_mongo import PrivateMongo


def interrupt(sig, frame):
    raise SystemExit(128 + sig)


def ports(count):
    sockets = []
    try:
        for _ in range(count):
            s = socket.socket()
            sockets.append(s)
            s.bind(('127.0.0.1', 0))
        return [s.getsockname()[1] for s in sockets]
    finally:
        for s in sockets:
            s.close()


def run(out):
    processes = []
    package = out / 'project/game/handler'
    state = out / 'recovery'
    state.mkdir(mode=0o700)
    np, ep, pp = ports(3)
    nats = f'nats://127.0.0.1:{np}'
    etcd, peer = f'http://127.0.0.1:{ep}', f'http://127.0.0.1:{pp}'

    def spawn(name, argv, cwd=out, extra=None):
        with (out / (name + '.log')).open('xb') as log:
            p = subprocess.Popen(argv, cwd=cwd, env=dict(os.environ, **(extra or {})),
                                 stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT)
        processes.append((name, p))
        return p

    def alive(name, p):
        if p.poll() is not None:
            raise RuntimeError(f'{name} exited {p.returncode}, see {out}/{name}.log')

    def wait_for(predicate, guard, label, seconds):
        until = time.monotonic() + seconds
        while True:
            for name, p in guard:
                alive(name, p)
            if predicate():
                return
            if time.monotonic() >= until:
                raise RuntimeError(f'timed out waiting for {label}; see logs in {out}')
            time.sleep(.05)

    def listening(port):
        try:
            with socket.create_connection(('127.0.0.1', port), .15):
                return True
        except OSError:
            return False

    with PrivateMongo(out) as mongo:
        try:
            spawn('nats', ['nats-server', '-a', '127.0.0.1', '-p', str(np)])
            spawn('etcd', ['etcd', '--name', 'recovery', '--data-dir', str(out/'etcd-data'),
                           '--listen-client-urls', etcd, '--advertise-client-urls', etcd,
                           '--listen-peer-urls', peer, '--initial-advertise-peer-urls', peer,
                           '--initial-cluster', 'recovery=' + peer, '--log-level', 'warn'])
            wait_for(lambda: listening(np) and listening(ep), processes, 'private NATS/etcd', 15)
            cfg = {'sid': 7803, 'log': {'level': 'info', 'file': False},
                   'singleton': {'enabled': True, 'key_prefix': '/jolt-recovery/singleton'},
                   'nats': {'url': nats, 'prefix': 'jolt-recovery'},
                   'etcd': {'endpoints': [f'127.0.0.1:{ep}']}}
            path = out / 'jolt-owner.json'
            path.write_text(json.dumps(cfg))
            owner = spawn('jolt-owner', [out/'bin/jolt-owner', 'physicsroom', '--config', path])
            services = list(processes)
            cmd = [out/'bin/recovery.test', '-test.v', '-test.count=1', '-test.timeout=90s',
                   '-test.run=^TestJoltRoomMongoRecovery$']
            env = dict(JOLT_RECOVERY_NATS=nats, JOLT_RECOVERY_MONGO=mongo.uri, JOLT_RECOVERY_ROOT=str(state))
            seed = spawn('seed', cmd, package, dict(env, JOLT_RECOVERY_PHASE='seed'))
            wait_for((state/'seed.ready').is_file, processes, 'flushed running room', 75)
            seed.kill()
            if seed.wait(timeout=5) != -signal.SIGKILL:
                raise RuntimeError('seed did not exit by SIGKILL')
            print(f'Seed Room process {seed.pid} killed after flush; native owner {owner.pid} stays live.', flush=True)
            mongo.restart()
            print('Private Mongo restarted on original dbPath and confirmed PRIMARY.', flush=True)
            recover = spawn('recover', cmd, package, dict(env, JOLT_RECOVERY_PHASE='recover'))
            wait_for(lambda: recover.poll() is not None, services, 'cold recovery', 95)
            lines = (out/'recover.log').read_text().splitlines()
            for line in lines:
                if 'PASS' in line:
                    print(line)
            if (recover.returncode != 0 or not any(s.startswith('--- PASS: TestJoltRoomMongoRecovery (') for s in lines)
                    or any('--- SKIP:' in s for s in lines)):
                raise RuntimeError(f'cold recovery did not pass; see {out}/recover.log')
        finally:
            for _, p in reversed(processes):
                if p.poll() is None:
                    p.terminate()
                    try:
                        p.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        p.kill()
                        p.wait()


if __name__ == '__main__':
    for sig in (signal.SIGTERM, signal.SIGINT):
        signal.signal(sig, interrupt)
    run(Path(sys.argv[1]).resolve(strict=True))
