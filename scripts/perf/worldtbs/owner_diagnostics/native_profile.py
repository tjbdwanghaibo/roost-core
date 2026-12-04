#!/usr/bin/env python3
"""Profile the frozen acceptance binary without altering business/test code.
This is a diagnostic run, never a replacement SLO result. Run in the serial lock.
"""
import argparse
import hashlib
import importlib.util
import json
import os
import pathlib
import secrets
import subprocess
import time

SPEC=importlib.util.spec_from_file_location('open_check',pathlib.Path(__file__).parents[1]/'owner_open/check.py')
check=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(check)


def sha(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def dump(path,value):path.write_text(json.dumps(value,indent=2,sort_keys=True)+'\n')


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--source',type=pathlib.Path,required=True)
    parser.add_argument('--project',type=pathlib.Path,required=True)
    parser.add_argument('--out',type=pathlib.Path,required=True)
    parser.add_argument('--profile',choices=['A','B'],default='A')
    parser.add_argument('--mode',choices=['steady','lifecycle'],default='steady')
    args=parser.parse_args();root=args.source.resolve();project=args.project.resolve();out=args.out.resolve()
    check.require(not out.exists(),'new diagnostic output required')
    meta=check.load(root/'metadata.json');source=check.load(root/'sources.sha256.json');binary=root/'owner-open-perf.test'
    check.require(meta['source_and_binary_verified'] and sha(binary)==meta['binaries'][binary.name],'source binary not verified/changed')
    check.require(sha(pathlib.Path(SPEC.origin))==source['scripts/perf/worldtbs/owner_open/check.py'],'diagnostic checker differs from measured checker')
    check.require(os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI','').startswith('mongodb://127.0.0.1:28179/'),'isolated Mongo URI required')
    out.mkdir(parents=True);profiles=out/'profiles';profiles.mkdir()
    env=os.environ.copy();env.update(GOPROXY='off',GOSUMDB='off',GOTOOLCHAIN='local',GOWORK='off',GOFLAGS='-p=1',GOMAXPROCS='2',GOGC='100',GOMEMLIMIT='off',ROOST_WORLDTBS_REAL='1',PYTHONDONTWRITEBYTECODE='1')
    help_result=subprocess.run([str(binary),'-h'],env=env,cwd=project,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
    (out/'test-flags.txt').write_text(help_result.stdout)
    check.require('-test.cpuprofile' in help_result.stdout and '-test.memprofile' in help_result.stdout and '-test.memprofilerate' in help_result.stdout,'native test profiling flags unavailable')
    pprof_help=subprocess.run(['go','tool','pprof','-help'],env=env,cwd=project,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
    (out/'pprof-help.txt').write_text(pprof_help.stdout)
    check.require('-sample_index' in pprof_help.stdout or 'sample_index' in pprof_help.stdout,'pprof sample-index support unavailable')
    cfg=dict(profile=args.profile,mode=args.mode,stage='target',repeat=0)
    case_env=env.copy();case_env.update(ROOST_WORLDTBS_OPEN_CONFIG=json.dumps(cfg),ROOST_WORLDTBS_DB='roost_worldtbs_it_diag_'+secrets.token_hex(4),ROOST_WORLDTBS_WAL=str(out))
    cpu=profiles/'whole-test.cpu.pprof';memory=profiles/'post-test.heap.pprof'
    command=[str(binary),'-test.run=^TestWorldtbsOwnerOpenAcceptance$','-test.v','-test.count=1','-test.parallel=1','-test.timeout=600s','-test.cpuprofile='+str(cpu),'-test.memprofile='+str(memory),'-test.memprofilerate=524288']
    metadata=dict(purpose='diagnostic only; profilers and host observations perturb the run; never SLO acceptance',performance_accepted=False,source=str(root),source_binary_sha256=sha(binary),config=cfg,mem_profile_rate=524288,command=command,started_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'),notes=['CPU profile covers the whole test including startup, warmup, measured load and cleanup.','The native test memory profile is written at test shutdown; inspect Go testing implementation before interpreting inuse_space as load-time retention.','Total alloc_space is sampled cumulative allocations, not RSS or live retained memory.','ps %cpu is an OS averaged observation, not per-request CPU attribution.'])
    dump(out/'metadata.json',metadata);print('begin diagnostic',cfg,flush=True)
    observations=[];started=time.monotonic()
    with (out/'process.log').open('w') as log:
        process=subprocess.Popen(command,cwd=project,env=case_env,stdout=log,stderr=subprocess.STDOUT)
        while process.poll() is None:
            elapsed=time.monotonic()-started
            if elapsed>630:
                process.terminate();process.wait(timeout=15);raise TimeoutError('diagnostic process exceeded technical timeout')
            ps=subprocess.run(['ps','-o','pid=,%cpu=,rss=','-p',str(process.pid)],text=True,stdout=subprocess.PIPE,stderr=subprocess.PIPE)
            observations.append(dict(elapsed_s=elapsed,loadavg=list(os.getloadavg()),pid=process.pid,ps=ps.stdout.strip(),ps_returncode=ps.returncode))
            time.sleep(1)
        code=process.returncode
    dump(out/'host-observations.json',observations)
    metadata['exit_code']=code;metadata['elapsed_s']=time.monotonic()-started;dump(out/'metadata.json',metadata)
    check.require(code==0,'diagnostic test failed; raw evidence retained')
    observed=check.evaluate(out,cfg)
    for name in ['accepted','violations','is_target_slo']:observed.pop(name,None)
    observed.update(purpose='instrumented diagnostic observations, not an acceptance result',performance_accepted=False)
    dump(out/'observations.json',observed)
    check.require(cpu.is_file() and memory.is_file() and cpu.stat().st_size>0 and memory.stat().st_size>0,'missing native profiles')
    reports=[('cpu-flat',cpu,None,False),('cpu-cumulative',cpu,None,True),('alloc-space',memory,'alloc_space',False),('alloc-space-cumulative',memory,'alloc_space',True),('alloc-objects',memory,'alloc_objects',False),('inuse-space',memory,'inuse_space',False)]
    for name,profile,index,cumulative in reports:
        cmd=['go','tool','pprof','-top','-nodecount=35','-nodefraction=0','-edgefraction=0','-symbolize=local']
        if index:cmd+=['-sample_index='+index]
        if cumulative:cmd+=['-cum']
        cmd += [str(binary),str(profile)]
        with (profiles/(name+'.txt')).open('w') as output:subprocess.run(cmd,cwd=project,env=env,stdout=output,stderr=subprocess.STDOUT,check=True)
    goroot=pathlib.Path(subprocess.check_output(['go','env','GOROOT'],env=env,cwd=project,text=True).strip())
    testing_source=(goroot/'src/testing/testing.go').read_text()
    start=testing_source.find('if *memProfile != ""')
    if start>=0:(out/'testing-memory-profile-implementation.txt').write_text(testing_source[max(0,start-150):start+1600])
    check.require(sha(binary)==metadata['source_binary_sha256'],'frozen binary changed during diagnosis')
    metadata.update(finished_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'),functional_evidence_verified=True,profile_files={p.name:dict(sha256=sha(p),bytes=p.stat().st_size) for p in profiles.iterdir() if p.is_file()})
    dump(out/'metadata.json',metadata);print(json.dumps(dict(out=str(out),functional_evidence_verified=True,performance_accepted=False,elapsed_s=metadata['elapsed_s'])),flush=True)


if __name__=='__main__':main()
