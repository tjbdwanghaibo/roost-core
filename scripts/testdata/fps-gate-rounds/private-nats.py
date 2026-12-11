"""Run one generated test binary against one dedicated, OS-port-assigned NATS child."""
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import time
from urllib.parse import urlparse


def interrupt(sig, _):
    raise SystemExit(128 + sig)


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
    try:
        proc.wait(timeout=3)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait()


for sig in (signal.SIGINT, signal.SIGTERM):
    signal.signal(sig, interrupt)
out = Path(sys.argv[1]).resolve(strict=True)
# Ordinary Gate/Game broker (not used for FPS route traffic). The role-ACL
# fabric creates its own independent loopback broker in the Go test.
conf = out / 'fixed.conf'
conf.write_text('listen: "127.0.0.1:-1"\nmax_payload: 4194304\n')
with (out / 'nats.log').open('wb') as log:
    nats = subprocess.Popen(['nats-server', '-c', str(conf), '--ports_file_dir', str(out)], cwd=out, stdout=log, stderr=log)
try:
    ports = out / f'nats-server_{nats.pid}.ports'
    deadline = time.monotonic() + 10
    while True:
        if nats.poll() is not None:
            raise RuntimeError(f'private NATS exited: {out}/nats.log')
        try:
            address, = json.loads(ports.read_text())['nats']
            break
        except (FileNotFoundError, json.JSONDecodeError):
            if time.monotonic() >= deadline:
                raise RuntimeError(f'private NATS never wrote ports: {out}/nats.log')
            time.sleep(.02)
    url = urlparse(address)
    if url.scheme != 'nats' or url.hostname != '127.0.0.1' or not url.port:
        raise RuntimeError(f'unexpected listener: {address}')
    env = dict(os.environ, FPS_ROUNDS_PRIVATE_NATS=address)
    proc = subprocess.Popen([out/'bin/check.test', '-test.v', '-test.count=1', '-test.timeout=90s', '-test.run=^TestGeneratedGate'], cwd=out/'project/game/handler', env=env)
    try:
        while proc.poll() is None:
            if nats.poll() is not None:
                raise RuntimeError('private NATS died during test')
            time.sleep(.05)
        sys.exit(proc.returncode)
    finally:
        stop(proc)
finally:
    stop(nats)
