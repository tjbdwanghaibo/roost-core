#!/usr/bin/env python3
"""Offline lifecycle diagnostic runner. Invoke INSIDE the shared serial lock.
No build, no network, no lock nesting. Raw JSONL and stderr remain evidence.
"""
import argparse
from array import array
import datetime as dt
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import subprocess as sp
import time

ROOT = Path(__file__).resolve().parents[3]

def save(path, value):
    with path.open('x') as f:
        json.dump(value, f, indent=2, ensure_ascii=False)
        f.write('\n')

def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()

def collect(path):
    complete, metadata = None, None
    phases, memory, order = {}, [], {}
    with path.open() as f:
        for line in f:
            row = json.loads(line)
            if complete is not None:
                raise ValueError('record after completion')
            kind = row['kind']
            if metadata is None and kind != 'metadata':
                raise ValueError('record before metadata')
            if kind == 'metadata':
                if metadata is not None:
                    raise ValueError('duplicate metadata')
                metadata = row
            elif kind == 'sample':
                battle = row['battle']
                cfg = metadata['config']
                i = row['iteration']
                phase = 'no-effects' if cfg['initial_states_per_owner']==0 else ('active' if i<=1024 else ('expiry' if i==1025 else 'expired'))
                expected_round = i + (1 if cfg['mode']=='engine' else 0)
                if row['round'] != expected_round or row['phase'] != phase or row['owners'] != cfg['units_per_battle']:
                    raise ValueError('sample phase/clock/owners differ')
                if row['iteration'] != order.get(battle, 0) + 1 or row['elapsed_ns'] < 0:
                    raise ValueError('sample continuity')
                order[battle] = row['iteration']
                phases.setdefault(row['phase'], array('q')).append(row['elapsed_ns'])
            elif kind == 'memory':
                memory.append(row)
            elif kind == 'complete':
                complete = row
    if complete is None or metadata is None:
        raise ValueError('missing completion/metadata')
    cfg = complete['config']
    if metadata['config'] != cfg or sorted(order) != list(range(cfg['battles'])) or any(n != complete['rounds_per_battle'] for n in order.values()):
        raise ValueError('completion coverage differs')
    if complete['rounds_per_battle'] < cfg['minimum_rounds'] or complete['measured_loop_ns'] < cfg['minimum_seconds'] * 1e9:
        raise ValueError('minimum rounds/duration not met')
    if not metadata['diagnostic'] or metadata['open_loop'] or metadata['durable_commit']:
        raise ValueError('mislabelled diagnostic')
    if not complete['expiry_checked'] or not complete['independent_no_orders_formula_oracle'] or complete['durable_commit'] or complete['production_performance_accepted']:
        raise ValueError('incorrect verification scope')
    expected_owners = complete['rounds_per_battle'] * cfg['battles'] * cfg['units_per_battle']
    if complete['owner_results_checked'] != expected_owners:
        raise ValueError('owner verification coverage differs')
    summaries = {}
    for phase, values in phases.items():
        v = sorted(values)
        def q(p):
            return v[max(0, math.ceil(len(v)*p)-1)] / 1e6
        summaries[phase] = {'count': len(v), 'p50_ms': q(.5), 'p95_ms': q(.95), 'p99_ms': q(.99) if len(v)>=100 else None, 'max_ms': v[-1]/1e6}
    if cfg['initial_states_per_owner']:
        if phases.get('expiry') is None or len(phases['expiry']) != cfg['battles']:
            raise ValueError('missing unique expiry wave')
    return {'complete': complete, 'phase_latency': summaries, 'memory': memory,
            'observed_max_heap_bytes': max(p['heap_alloc_bytes'] for p in memory),
            'observed_max_rss_bytes': max((p['rss_bytes'] for p in memory if p['rss_bytes'] is not None), default=None),
            'rss_available_in_all_probes': all(p['rss_bytes'] is not None for p in memory)}

def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--bin', required=True, type=Path)
    p.add_argument('--out', required=True, type=Path)
    p.add_argument('--seconds', default=30, type=float)
    p.add_argument('--rounds', default=1100, type=int)
    p.add_argument('--timeout', default=600, type=int)
    a = p.parse_args()
    if not a.bin.is_file() or a.out.exists() or not 0<=a.seconds<=600 or not 1026<=a.rounds<=200000 or not a.seconds<a.timeout<=1200:
        p.error('existing binary, new output, finite bounded duration and >=1026 rounds required')
    a.out.mkdir(parents=True)
    env = dict(os.environ, GOMAXPROCS='2', GOGC='100', GOMEMLIMIT='off', GODEBUG='', GOWORK='off', GOPROXY='off', GOSUMDB='off', GOTOOLCHAIN='local', GOFLAGS='')
    sources = {}
    for directory in ('gameplay/worldtbs', 'gameplay/skill', 'scripts/perf/worldtbs'):
        for path in sorted((ROOT/directory).rglob('*')):
            if path.is_file() and path.suffix in ('.go','.py','.md','.sh'):
                sources[str(path.relative_to(ROOT))] = sha(path)
    head = sp.check_output(['git','rev-parse','HEAD'],cwd=ROOT,text=True).strip()
    host = sp.check_output(['sysctl','-n','machdep.cpu.brand_string','hw.ncpu','hw.memsize'],text=True).strip() if platform.system()=='Darwin' else platform.platform()
    save(a.out/'metadata.json', {'schema':'worldtbs.lifecycle.runner.v1','utc':dt.datetime.now(dt.timezone.utc).isoformat(),'git_head':head,'host':host,'platform':platform.platform(),'source_sha256':sources,'binary_sha256':sha(a.bin),'environment':{key:env[key] for key in ('GOMAXPROCS','GOGC','GOMEMLIMIT','GODEBUG','GOWORK','GOPROXY','GOSUMDB','GOTOOLCHAIN','GOFLAGS')},'limits':'no-orders natural-expiry diagnostic; one process per cell; not capacity/SLO acceptance'})
    results = []
    for mode in ('engine','campaign'):
        for battles in (1,4):
            for states in (0,8,16):
                name=f'{mode}-k{battles}-n64-d{states}'
                dest=a.out/name
                dest.mkdir()
                argv=[str(a.bin.resolve()),f'-mode={mode}',f'-battles={battles}','-units=64',f'-states={states}',f'-rounds={a.rounds}',f'-seconds={a.seconds}',f'-timeout={a.timeout}','-workers=2','-p=2','-probe-every=100']
                start=time.monotonic()
                record={'name':name,'argv':argv,'load_before':os.getloadavg()}
                with (dest/'raw.jsonl').open('x') as stdout,(dest/'stderr.log').open('x') as stderr:
                    try:
                        child=sp.run(argv,env=env,stdout=stdout,stderr=stderr,timeout=a.timeout+30)
                        record['exit_code']=child.returncode
                    except sp.TimeoutExpired:
                        record['exit_code']=-1
                        record['error']='process timeout; incomplete diagnostic'
                record.update(wall_seconds=time.monotonic()-start,load_after=os.getloadavg(),raw_sha256=sha(dest/'raw.jsonl'))
                if record['exit_code']==0:
                    try:
                        record['result']=collect(dest/'raw.jsonl')
                    except (ValueError, KeyError, TypeError) as error:
                        record.update(exit_code=-2,error=str(error))
                save(dest/'process.json',record)
                print(f"{name}: rc={record['exit_code']} wall={record['wall_seconds']:.2f}s",flush=True)
                if record['exit_code']:
                    raise RuntimeError(f'failed {name}; retain evidence and investigate')
                results.append(record)
    save(a.out/'complete.json',{'schema':'worldtbs.lifecycle.summary.v1','processes':len(results),'all_exit_zero':True,'results':results,'production_performance_accepted':False,'durable_commit':False,'scope':'bounded no-orders lifecycle diagnostic; 12 independent cells, not 12 repeats of one workload; phase latencies pool correlated per-group calls, not independent-trial confidence bounds'})

if __name__=='__main__':
    main()
