"""Orchestrate one direct reference and two isolated, real Gate workloads.

All simulator/client processes use the same Go test executable. No caller-supplied
NATS URL, live account, credentials or deployed services are used.
"""
from __future__ import annotations
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import signal
import subprocess
import sys
import time
from urllib.parse import urlsplit


def run(out: Path):
    binary = out / 'probe.test'
    def die(msg):
        raise RuntimeError(msg)

    def spawn(args, path, env):
        with path.open('xb') as log:
            return subprocess.Popen(args, stdout=log, stderr=subprocess.STDOUT,
                                    env=env, cwd=path.parent, stdin=subprocess.DEVNULL)

    def stop(p):
        if p.poll() is None:
            p.terminate()
        try:
            p.wait(timeout=5)
        except subprocess.TimeoutExpired:
            p.kill()
            p.wait()

    def ready(path, children, timeout=20):
        end = time.monotonic() + timeout
        while time.monotonic() < end:
            for role, p in children.items():
                if p.poll() is not None: die(f'{role} exited {p.returncode} before readiness; see {path.parent}')
            try:
                return json.loads(path.read_text())
            except (FileNotFoundError, json.JSONDecodeError):
                time.sleep(.03)
        die(f'timeout waiting for {path}')

    def checked_test(proc, path, name, timeout=90):
        rc = proc.wait(timeout=timeout)
        text = path.read_text(errors='replace')
        if rc or not re.search(r'^--- PASS: '+name+r' \(',text,re.M) or '--- SKIP:' in text:
            # Leave private diagnostic files in the 0700 run directory. Do not copy tickets to the archive.
            die(f'{name}: exit={rc}; see {path}')
        return text

    def args(name):
        return [str(binary),'-test.v','-test.count=1','-test.timeout=90s','-test.run=^'+name+'$']

    def scene(fight):
        name = 'ten_hero_fight' if fight else 'three_lane'
        d = out / name
        d.mkdir(mode=0o700)
        (d/'nats.conf').write_text('listen: "127.0.0.1:-1"\nmax_payload: 4194304\n')
        procs={}
        try:
            p = spawn(['nats-server','-c',str(d/'nats.conf'),'--ports_file_dir',str(d)],d/'nats.log',os.environ.copy());procs['nats']=p
            ports = ready(d/f'nats-server_{p.pid}.ports',procs)
            address, = ports['nats']
            u = urlsplit(address)
            if u.scheme!='nats' or u.hostname!='127.0.0.1' or not u.port: die('private broker did not bind loopback')
            env = dict(os.environ, MOBA_GATE_DIR=str(d), MOBA_GATE_NATS=address)
            procs['account']=spawn(args('TestMobaGateAccount'),d/'account.log',dict(env,MOBA_GATE_ROLE='account'))
            issued=ready(d/'account.ready.json',procs)['tickets']
            if len(issued)!=10 or not all(isinstance(v,str) and v.startswith(f'session:{i}:') for i,v in enumerate(issued,1)):
                die('account did not issue ten distinct role sessions')
            with (d/'setup.json').open('x') as f:
                os.fchmod(f.fileno(),0o600)
                json.dump({'fight':fight,'tickets':issued},f)
            for role in ('game','gate'):
                procs[role]=spawn(args('TestMobaGateRole'),d/f'{role}.log',dict(env,MOBA_GATE_ROLE=role))
                data=ready(d/f'{role}.ready.json',procs)
                if role=='gate' and not data['addr'].startswith('127.0.0.1:'): die('unexpected Gate address')
            log=d/'clients.log'
            procs['clients']=spawn(args('TestMobaGateMeasure'),log,dict(env,MOBA_GATE_ROLE='clients'))
            checked_test(procs['clients'],log,'TestMobaGateMeasure')
            for role in ('gate','game','account','nats'):
                if procs[role].poll() is not None: die(f'{role} exited during measurement')
            (d/'stop').touch(exist_ok=False)
            for role in ('gate','game'):
                checked_test(procs[role],d/f'{role}.log','TestMobaGateRole',timeout=20)
            checked_test(procs['account'],d/'account.log','TestMobaGateAccount',timeout=20)
            evidence = {k:json.loads((d/p).read_text()) for k,p in (
                ('measurement','measurement.json'),('gate','gate.stats.json'),('game','game.stats.json'),('account','account.stats.json'))}
            if any(t in json.dumps(evidence) for t in issued): die('refusing to archive an authentication ticket')
            evidence['pids']={k:p.pid for k,p in procs.items()}
            if len(set(evidence['pids'].values()))!=5: die('roles must be separate OS processes')
            evidence['scene']=name
            return evidence
        finally:
            for p in reversed(list(procs.values())): stop(p)

    def git(*args):
        return subprocess.check_output(['git',*args],cwd=Path(__file__).parent,text=True).strip()

    start=time.time()
    print('Direct reference: 10 seats × 500 inputs in both scenes',flush=True)
    refpath=out/'direct.log';p=spawn(args('TestTenSeatsLoopback'),refpath,os.environ.copy())
    try:
        ref=checked_test(p,refpath,'TestTenSeatsLoopback')
    finally:
        stop(p)
    direct=json.loads(re.search(r'MOBA_DS_RESULT=([^\n]+)',ref)[1])
    scenarios=[]
    for fight in (False,True):
        print('Gate Dual Hybrid: '+('ten-hero fight' if fight else 'three lanes'),flush=True)
        scenarios.append(scene(fight))
    evidence={'schema':'moba-ds-gate-comparison/1','started_utc':time.strftime('%Y-%m-%dT%H:%M:%SZ',time.gmtime(start)),
              'elapsed_seconds':round(time.time()-start,3),'host':platform.platform(),'go':direct['conditions']['go_version'],
              'nats':subprocess.check_output(['nats-server','-v'],text=True).strip(), 'head':git('rev-parse','HEAD'),
              'source_sha256':{p.name:hashlib.sha256(p.read_bytes()).hexdigest() for p in sorted(Path(__file__).parent.glob('*.go'))},
              'direct':direct,'via_gate':scenarios}
    from check_gate import summarize
    summarize(evidence)
    (out/'comparison.json').write_text(json.dumps(evidence,ensure_ascii=False,indent=2)+'\n')
    print('PASS: ten-seat direct and independent Gate comparison; raw JSON: '+str(out/'comparison.json'),flush=True)


if __name__ == '__main__':
    def interrupt(sig, _): raise SystemExit(128+sig)
    for sig in (signal.SIGINT,signal.SIGTERM): signal.signal(sig,interrupt)
    run(Path(sys.argv[1]).resolve(strict=True))
