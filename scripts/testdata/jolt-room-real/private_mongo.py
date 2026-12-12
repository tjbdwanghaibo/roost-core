"""Fresh, loopback-only, single-member MongoDB replica set for a local test.

    with PrivateMongo(workdir) as m:
        # Connect to m.uri; restart() returns only after the same set is PRIMARY.
        m.restart()

Requires mongod (WiredTiger) and mongosh on PATH. The unique run directory,
including the database and per-process logs, is left in workdir for inspection.
No shared MongoDB configuration, credentials, service or data directory is used.
"""
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import tempfile
import time
import uuid


class PrivateMongo:
    def __init__(self, workdir):
        self._parent = Path(workdir).resolve()
        self._proc = None
        self._active = False
        self.uri = None

    def __enter__(self):
        if self._active:
            raise RuntimeError('PrivateMongo context is already active')
        self._mongod, self._mongosh = (shutil.which(p) for p in ('mongod', 'mongosh'))
        if not self._mongod or not self._mongosh:
            raise RuntimeError('PrivateMongo requires mongod and mongosh on PATH')
        self._parent.mkdir(parents=True, exist_ok=True)
        self.run_dir = Path(tempfile.mkdtemp(prefix='private-mongo-', dir=self._parent))
        self.dbpath = self.run_dir / 'db'
        home, tmp = self.run_dir / 'home', self.run_dir / 'tmp'
        for folder in (self.dbpath, home, tmp):
            folder.mkdir(mode=0o700)
        self._env = dict(PATH=os.environ.get('PATH', os.defpath), HOME=str(home),
                         TMPDIR=str(tmp), XDG_CONFIG_HOME=str(home / '.config'),
                         XDG_CACHE_HOME=str(home / '.cache'), CI='true',
                         MONGOSH_DISABLE_TELEMETRY='1', NODE_DISABLE_COMPILE_CACHE='1')
        self._set = 'room_' + uuid.uuid4().hex
        self._generation = 0
        self._active = True
        try:
            with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as reservation:
                reservation.bind(('127.0.0.1', 0))
                self.port = reservation.getsockname()[1]
                self._host = f'127.0.0.1:{self.port}'
                self.uri = f'mongodb://{self._host}/?replicaSet={self._set}'
                self._direct = (f'mongodb://{self._host}/admin?directConnection=true'
                                '&serverSelectionTimeoutMS=1500&connectTimeoutMS=1500')
            self._start(initiate=True)
            return self
        except BaseException:
            self._stop()
            self._active = False
            raise

    def _alive(self):
        if self._proc is None or self._proc.poll() is not None:
            code = self._proc.returncode if self._proc is not None else None
            raise RuntimeError(f'private mongod is not running (exit={code}); see {self._log}')

    def _admin(self, script):
        self._alive()
        # Pin the direct connection to our own child before issuing any command
        # that changes state, even if an unrelated process races for the port.
        guard = (f'if (Number(db.serverStatus().pid) !== {self._proc.pid}) '
                 'throw Error("private mongod PID mismatch");\n')
        p = subprocess.run([self._mongosh, '--quiet', '--norc', self._direct, '--eval', guard + script],
                           stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                           text=True, cwd=self.run_dir, env=self._env, timeout=15)
        if p.returncode:
            raise RuntimeError(f'mongosh exited {p.returncode}: {p.stdout.strip()}; see {self._log}')
        self._alive()
        return p.stdout.strip()

    def _start(self, *, initiate):
        self._generation += 1
        self._log = self.run_dir / f'mongod-{self._generation}.log'
        args = [self._mongod, '--dbpath', str(self.dbpath), '--bind_ip', '127.0.0.1',
                '--port', str(self.port), '--nounixsocket', '--replSet', self._set,
                '--wiredTigerCacheSizeGB', '0.25', '--wiredTigerEngineConfigString',
                'log=(prealloc=false,file_max=16MB)', '--oplogSize', '32', '--maxConns', '128',
                '--setParameter', 'diagnosticDataCollectionEnabled=false']
        with self._log.open('xb') as log:
            self._proc = subprocess.Popen(args, stdin=subprocess.DEVNULL, stdout=log,
                                          stderr=subprocess.STDOUT, cwd=self.run_dir, env=self._env)
        # Wait for *this child's* structured listener message rather than probing
        # whichever server answers the candidate port. Never attach on bind failure.
        deadline = time.monotonic() + 45
        with self._log.open('rb') as log:
            incomplete = b''
            while time.monotonic() < deadline:
                self._alive()
                line = incomplete + log.readline()
                if not line.endswith(b'\n'):
                    incomplete = line
                    time.sleep(.05)
                    continue
                incomplete = b''
                try:
                    record = json.loads(line)
                except ValueError:
                    continue
                if record.get('id') == 23016 and record.get('attr', {}).get('port') == self.port:
                    break
            else:
                raise RuntimeError(f'private mongod did not open its listener; see {self._log}')
        if initiate:
            config = dict(_id=self._set, members=[dict(_id=0, host=self._host)])
            self._admin('const r=db.adminCommand({replSetInitiate: ' + json.dumps(config)
                        + '}); if (!r.ok) throw Error(JSON.stringify(r));')
        deadline = time.monotonic() + 45
        while time.monotonic() < deadline:
            # hello includes the configured replica-set name and member address.
            if self._admin('const h=db.hello(); print(h.isWritablePrimary === true && '
                           f'h.setName === {json.dumps(self._set)} && h.me === {json.dumps(self._host)})') == 'true':
                return
            time.sleep(.15)
        raise RuntimeError(f'private replica set did not elect PRIMARY; see {self._log}')

    def _stop(self):
        child = self._proc
        if child is None:
            return None
        if child.poll() is None:
            child.terminate()
            try:
                child.wait(timeout=45)
            except subprocess.TimeoutExpired:
                child.kill()
                child.wait()
        self._proc = None
        return child.returncode

    def restart(self):
        """Gracefully stop, reap, reopen the same dbpath/port and wait for PRIMARY."""
        if not self._active:
            raise RuntimeError('restart requires an active PrivateMongo context')
        self._alive()
        code = self._stop()
        if code != 0:
            raise RuntimeError(f'private mongod did not stop cleanly (exit={code}); see {self._log}')
        try:
            self._start(initiate=False)
        except BaseException:
            self._stop()
            raise

    def __exit__(self, exc_type, exc, tb):
        code = self._stop()
        self._active = False
        if exc_type is None and code not in (None, 0):
            raise RuntimeError(f'private mongod exited {code}; see {self._log}')
