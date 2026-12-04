#!/usr/bin/env python3
"""Offline long-run diagnostic. Invoke once inside serial.py; never nest locks."""
import argparse
import json
import os
import pathlib
import platform
import secrets
import shutil
import subprocess
import tarfile
import time
import check

sha=check.legacy.sha

def dump(path,value):
    path.write_text(json.dumps(value,indent=2,sort_keys=True)+'\n')


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--base-project',type=pathlib.Path,required=True)
    parser.add_argument('--base-manifest',type=pathlib.Path,required=True)
    parser.add_argument('--out',type=pathlib.Path,required=True)
    parser.add_argument('--profile',choices=['A','B'],default='A')
    parser.add_argument('--mode',choices=['steady','lifecycle'],default='steady')
    parser.add_argument('--seconds',type=int,default=600)
    parser.add_argument('--smoke-only',action='store_true')
    parser.add_argument('--control-snapshot-cache',action='store_true')
    parser.add_argument('--memory-candidates',action='store_true',help='select the public typed-candidate constructor in test fixtures')
    args=parser.parse_args()
    if args.control_snapshot_cache:
        parser.error('C1 parse cache is retired; use frozen C1 source/tools, never current source with an inert build tag')
    repo=pathlib.Path(__file__).resolve().parents[4];out=args.out.resolve();base=args.base_project.resolve()
    check.validate_output(repo,base,out)
    check.require(subprocess.check_output(['git','-C',str(repo),'branch','--show-current'],text=True).strip()=='feat/worldtbs-skill','wrong worktree')
    check.require(os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI','').startswith('mongodb://127.0.0.1:28179/'),'explicit isolated local Mongo required')
    target=dict(profile=args.profile,mode=args.mode,stage='target',repeat=0,seconds=args.seconds,cooldown_seconds=30)
    check.shape_for(target)
    for name,value in check.load(args.base_manifest).items():
        check.require(sha(base/name)==value,'frozen base consumer changed: '+name)
    out.mkdir(parents=True)
    project=out/'consumer'
    shutil.copytree(base,project)
    # Only this new diagnostic copy is refreshed. The frozen C1 consumer and
    # every historical archive remain untouched.
    for folder in ['owner','owner_open','owner_longrun']:
        for source in sorted((repo/'scripts/perf/worldtbs'/folder).glob('*_test.go')):
            shutil.copy2(source,project/'game/handler'/source.name)
    tags='worldtbsownerperf,worldtbsownerlongrun'+(',worldtbsmemorycandidate' if args.memory_candidates else '')
    env=os.environ.copy()
    env.update(GOPROXY='off',GOSUMDB='off',GOTOOLCHAIN='local',GOWORK='off',GOFLAGS='-p=1',GOMAXPROCS='2',GOGC='100',GOMEMLIMIT='off',ROOST_WORLDTBS_REAL='1',PYTHONDONTWRITEBYTECODE='1')
    module=json.loads(subprocess.check_output(['go','list','-m','-json','github.com/tjbdwanghaibo/roost-core'],cwd=project,env=env,text=True))
    check.require(pathlib.Path(module['Replace']['Dir']).resolve()==repo,'consumer does not use isolated worktree')
    roots=['modules/worldtbs_owner','modules/worldtbs','modules/skillbook','framework','gameplay','infra','internal','wiring','scripts/perf/worldtbs/owner','scripts/perf/worldtbs/owner_open','scripts/perf/worldtbs/owner_longrun','scripts/testdata/worldtbs-owner']
    def inputs():
        for fixture in (repo/'scripts/testdata/worldtbs-owner').glob('*_test.go'):
            check.require(fixture.read_bytes()==(project/'game/handler'/fixture.name).read_bytes(),'base real fixture differs')
        source={str(p.relative_to(repo)):sha(p) for root in roots for p in (repo/root).rglob('*') if p.is_file() and p.suffix in ['.go','.tmpl','.py','.json','.yaml','.yml']}
        source.update({n:sha(repo/n) for n in ['go.mod','go.sum']})
        generated={str(p.relative_to(project)):sha(p) for p in project.rglob('*') if p.is_file() and (p.suffix in ['.go','.json'] or p.name in ['go.mod','go.sum'])}
        listing=subprocess.check_output(['go','list','-mod=readonly','-deps','-test','-tags='+tags,'-json','./game/handler'],cwd=project,env=env,text=True)
        decoder=json.JSONDecoder();position=0
        while position<len(listing):
            while position<len(listing) and listing[position].isspace():position+=1
            if position==len(listing):break
            package,position=decoder.raw_decode(listing,position)
            for field in ['EmbedFiles','TestEmbedFiles','XTestEmbedFiles']:
                for name in package.get(field,[]):
                    path=(pathlib.Path(package['Dir'])/name).resolve()
                    if path.is_relative_to(project):generated[str(path.relative_to(project))]=sha(path)
                    elif path.is_relative_to(repo):source[str(path.relative_to(repo))]=sha(path)
        return source,generated
    source,generated=inputs()
    dump(out/'sources.sha256.json',source);dump(out/'generated.sha256.json',generated)
    with tarfile.open(out/'source-inputs.tar.gz','w:gz') as archive:
        for name in sorted(source):archive.add(repo/name,arcname='repo/'+name)
        for name in sorted(generated):archive.add(project/name,arcname='consumer/'+name)
    binaries={kind:out/('owner-long-'+kind+'.test') for kind in ['race','perf']}
    with (out/'build.log').open('w') as log:
        for kind,binary in binaries.items():
            subprocess.run(['go','test','-mod=readonly','-tags='+tags,'-c','-p=1',*(['-race'] if kind=='race' else []),'-o',str(binary),'./game/handler'],cwd=project,env=env,stdout=log,stderr=subprocess.STDOUT,check=True)
        subprocess.run(['go','vet','-mod=readonly','-tags='+tags,'-p=1','./game/handler'],cwd=project,env=env,stdout=log,stderr=subprocess.STDOUT,check=True)
    check.require(inputs()==(source,generated),'inputs changed during build')
    build_info={p.name:subprocess.check_output(['go','version','-m',str(p)],cwd=project,env=env,text=True) for p in binaries.values()}
    for kind,binary in binaries.items():
        settings=dict(line.strip().removeprefix('build\t').split('=',1) for line in build_info[binary.name].splitlines() if line.strip().startswith('build\t') and '=' in line)
        check.require(set(settings.get('-tags','').strip('"').split(','))==set(tags.split(',')),'compiled tags differ')
        check.require((settings.get('-race')=='true')==(kind=='race'),'compiled race mode differs')
    dump(out/'build-info.json',build_info)
    run_id=secrets.token_hex(4)
    metadata=dict(protocol=check.PROTOCOL,purpose='diagnostic, not formal AB acceptance',performance_accepted=False,run_id=run_id,started_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'),platform=platform.platform(),processor=subprocess.check_output(['sysctl','-n','machdep.cpu.brand_string'],text=True).strip(),gomaxprocs=2,gogc=100,gomemlimit='off',git_head=subprocess.check_output(['git','-C',str(repo),'rev-parse','HEAD'],text=True).strip(),binaries={p.name:sha(p) for p in binaries.values()},limits=check.legacy.limits_for('memory400'),rss_policy='memory400',control_snapshot_cache=args.control_snapshot_cache,control_memory_candidates=args.memory_candidates,build_tags=tags,source_files=len(source),generated_files=len(generated),source_and_binary_verified=False,requested_target=None if args.smoke_only else target)
    dump(out/'metadata.json',metadata)
    required=['TestOwnerOpenAbsolutePlan','TestOwnerOpenBoundedQueue','TestWorldtbsOwnerOpenRejectIsolation','TestWorldtbsOwnerFullStatusAdmissionBoundary','TestOwnerPerfWorkloadSchedule','TestOwnerLongPlanBoundaries','TestOwnerLongObserverDrain']
    unit_env=env.copy();unit_env.update(ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_unit',ROOST_WORLDTBS_WAL=str(out/'unit'))
    with (out/'unit.log').open('w') as log:
        subprocess.run([str(binaries['race']),'-test.run=^('+'|'.join(required)+')$','-test.v','-test.count=1','-test.parallel=1','-test.timeout=180s'],cwd=project,env=unit_env,stdout=log,stderr=subprocess.STDOUT,timeout=200,check=True)
    unit_text=(out/'unit.log').read_text()
    check.require(all('--- PASS: '+name+' ' in unit_text for name in required) and '--- SKIP:' not in unit_text,'required unit checks did not execute')
    rejection=check.load(out/'unit/openreject/rejection.json')
    check.require(rejection['offered']==3 and rejection['admitted']==2 and rejection['busy']==1 and rejection['rejected_snapshot_and_mongo_unchanged'],'real rejection proof missing')
    def run_case(label,cfg,formal=False):
        folder=out/label;folder.mkdir()
        case_env=env.copy();case_env.update(ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_{label}',ROOST_WORLDTBS_WAL=str(folder))
        variable='ROOST_WORLDTBS_OPEN_CONFIG' if formal else 'ROOST_WORLDTBS_LONG_CONFIG'
        case_env[variable]=json.dumps(cfg)
        test='TestWorldtbsOwnerOpenAcceptance' if formal else 'TestWorldtbsOwnerLongRun'
        binary=binaries['race' if cfg['stage']=='smoke' else 'perf']
        timeout=cfg.get('seconds',12)+cfg.get('cooldown_seconds',0)+240
        print('begin',label,cfg,flush=True);started=time.time()
        with (folder/'process.log').open('w') as log:
            subprocess.run([str(binary),'-test.run=^'+test+'$','-test.v','-test.count=1','-test.parallel=1',f'-test.timeout={timeout}s'],cwd=project,env=case_env,stdout=log,stderr=subprocess.STDOUT,timeout=timeout+30,check=True)
        check.require(check.load(folder/'openperf/acceptance.json').get('control_memory_candidates') is args.memory_candidates,'executed constructor mode differs from requested mode')
        result=check.legacy.evaluate(folder,cfg,'memory400') if formal else check.evaluate(folder,cfg)
        result.update(label=label,process_seconds=time.time()-started)
        dump(folder/'summary.json',result)
        print('end',label,'limits_met',result['accepted'] if formal else result['screen_limits_met'],'e2e_p99_ms',result['e2e']['p99_ms'],'load_flush_rss_mib',result['peak_sampled_rss_bytes']/1048576,'observed_lifecycle_rss_mib',None if formal else result['resources']['peak_sampled_rss_bytes']/1048576,'violations',result['violations'],flush=True)
        return result
    # Prove the extraction did not silently route the old entry through the new
    # diagnostic protocol or shape. This is one race smoke, not another formal matrix.
    original_smoke=run_case('legacy_smoke',dict(profile='A',mode='steady',stage='smoke',repeat=0),formal=True)
    check.require(original_smoke['accepted'],'legacy entry-point smoke failed')
    results=[];identities={'executors':set(),'battles':set()}
    for profile in ['A','B']:
        for mode in ['steady','lifecycle']:
            cfg=dict(profile=profile,mode=mode,stage='smoke',repeat=0,seconds=12,cooldown_seconds=2)
            result=run_case('smoke_'+profile.lower()+'_'+mode,cfg)
            check.require(result['screen_limits_met'],'diagnostic race smoke failed')
            check.legacy.register_identities(identities,result['identities']);results.append(result)
    if not args.smoke_only:
        result=run_case('target_'+args.profile.lower()+'_'+args.mode,target)
        check.legacy.register_identities(identities,result['identities']);results.append(result)
    check.require(inputs()==(source,generated),'source/generated/embedded inputs changed during diagnostic')
    for name,value in metadata['binaries'].items():check.require(sha(out/name)==value,'binary changed during diagnostic')
    metadata.update(source_and_binary_verified=True,finished_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'));dump(out/'metadata.json',metadata)
    summary=dict(protocol=check.PROTOCOL,performance_accepted=False,smoke_only=args.smoke_only,source_and_binary_verified=True,requested_cases_complete=True,runs=results,repeated_close_cycles_verified=False,all_requested_screen_limits_met=all(r['screen_limits_met'] for r in results))
    dump(out/'summary.json',summary)
    print(json.dumps(dict(out=str(out),performance_accepted=False,all_requested_screen_limits_met=summary['all_requested_screen_limits_met'],source_and_binary_verified=True)),flush=True)


if __name__=='__main__':main()
