#!/usr/bin/env python3
"""Run A+B acceptance offline inside the existing serial lock (never nest locks).
Build and archive inputs once; a failed SLO does not alter or retry the workload.
"""
import argparse
import hashlib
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


def sha(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def dump(path,value):path.write_text(json.dumps(value,indent=2,sort_keys=True)+'\n')


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--project',type=pathlib.Path,required=True)
    parser.add_argument('--out',type=pathlib.Path,required=True)
    parser.add_argument('--smoke-only',action='store_true')
    parser.add_argument('--rss-policy',choices=sorted(check.RSS_POLICIES),default='original')
    parser.add_argument('--control-snapshot-cache',action='store_true',help='retired: replay C1 with its frozen source and tools' )
    parser.add_argument('--memory-candidates',action='store_true',help='select the public typed-candidate constructor in test fixtures')
    args=parser.parse_args()
    if args.control_snapshot_cache:
        parser.error('C1 parse cache is retired; use frozen C1 source/tools, never current source with an inert build tag')
    build_tags='worldtbsownerperf'+(',worldtbsmemorycandidate' if args.memory_candidates else '')
    repo=pathlib.Path(__file__).resolve().parents[4];project=args.project.resolve();out=args.out.resolve()
    check.require(not out.exists(),'output must be new')
    check.require((project/'game/handler/crash_test.go').is_file(),'validated real consumer required')
    check.require(os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI','').startswith('mongodb://127.0.0.1:28179/'),'explicit isolated local Mongo required')
    check.require(subprocess.check_output(['git','-C',str(repo),'branch','--show-current'],text=True).strip()=='feat/worldtbs-skill','wrong worktree branch')
    env=os.environ.copy();env.update(GOPROXY='off',GOSUMDB='off',GOTOOLCHAIN='local',GOWORK='off',GOFLAGS='-p=1',GOMAXPROCS='2',GOGC='100',GOMEMLIMIT='off',ROOST_WORLDTBS_REAL='1',PYTHONDONTWRITEBYTECODE='1')
    module=json.loads(subprocess.check_output(['go','list','-m','-json','github.com/tjbdwanghaibo/roost-core'],cwd=project,env=env,text=True))
    check.require(pathlib.Path(module['Replace']['Dir']).resolve()==repo,'consumer does not use isolated worktree')
    for root in ['scripts/perf/worldtbs/owner','scripts/perf/worldtbs/owner_open']:
        for source in sorted((repo/root).glob('*_test.go')):
            target=project/'game/handler'/source.name
            if target.exists():check.require(source.read_bytes()==target.read_bytes(),'changed generated fixture: '+source.name)
            else:shutil.copy2(source,target)
    entity=(project/'game/entities/world_tbs_owner/entity.go').read_text()
    check.require('const EntityKindWorldTbsOwner entity.EntityKind = 3' in entity,'unexpected owner ID registration')
    def inputs():
        for fixture in (repo/'scripts/testdata/worldtbs-owner').glob('*_test.go'):
            check.require(fixture.read_bytes()==(project/'game/handler'/fixture.name).read_bytes(),'base real fixture differs')
        source={str(p.relative_to(repo)):sha(p) for root in ['modules/worldtbs_owner','modules/worldtbs','modules/skillbook','framework','gameplay','infra','internal','wiring','scripts/perf/worldtbs/owner','scripts/perf/worldtbs/owner_open','scripts/testdata/worldtbs-owner'] for p in (repo/root).rglob('*') if p.is_file() and p.suffix in ['.go','.tmpl','.py','.json','.yaml','.yml']}
        source.update({n:sha(repo/n) for n in ['go.mod','go.sum']})
        generated={str(p.relative_to(project)):sha(p) for p in project.rglob('*') if p.is_file() and (p.suffix in ['.go','.json'] or p.name in ['go.mod','go.sum'])}
        listing=subprocess.check_output(['go','list','-mod=readonly','-deps','-test','-tags='+build_tags,'-json','./game/handler'],cwd=project,env=env,text=True)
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
    source,generated=inputs();out.mkdir(parents=True)
    dump(out/'sources.sha256.json',source);dump(out/'generated.sha256.json',generated)
    binaries={'race':out/'owner-open-race.test','perf':out/'owner-open-perf.test'}
    with (out/'build.log').open('w') as log:
        for kind,program in binaries.items():
            subprocess.run(['go','test','-mod=readonly','-tags='+build_tags,'-c','-p=1',*(['-race'] if kind=='race' else []),'-o',str(program),'./game/handler'],cwd=project,env=env,stdout=log,stderr=subprocess.STDOUT,check=True)
        subprocess.run(['go','vet','-mod=readonly','-tags='+build_tags,'-p=1','./game/handler'],cwd=project,env=env,stdout=log,stderr=subprocess.STDOUT,check=True)
    check.require(inputs()==(source,generated),'inputs changed during build')
    build_info={program.name:subprocess.check_output(['go','version','-m',str(program)],cwd=project,env=env,text=True) for program in binaries.values()}
    for kind,program in binaries.items():
        info=build_info[program.name]
        settings=dict(line.strip().removeprefix('build\t').split('=',1) for line in info.splitlines() if line.strip().startswith('build\t') and '=' in line)
        check.require(set(settings.get('-tags','').strip('"').split(','))==set(build_tags.split(',')),'compiled binary tags differ from requested candidate')
        check.require((settings.get('-race')=='true')==(kind=='race'),'compiled binary race mode differs')
    dump(out/'build-info.json',build_info)
    run_id=secrets.token_hex(4)
    metadata=dict(protocol=check.PROTOCOL,run_id=run_id,started_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'),platform=platform.platform(),processor=subprocess.check_output(['sysctl','-n','machdep.cpu.brand_string'],text=True).strip(),physical_memory=int(subprocess.check_output(['sysctl','-n','hw.memsize'],text=True)),gomaxprocs=2,gogc=100,gomemlimit='off',git_head=subprocess.check_output(['git','-C',str(repo),'rev-parse','HEAD'],text=True).strip(),binaries={p.name:sha(p) for p in binaries.values()},limits=check.limits_for(args.rss_policy),rss_policy=args.rss_policy,control_snapshot_cache=args.control_snapshot_cache,control_memory_candidates=args.memory_candidates,build_tags=build_tags,source_files=len(source),generated_files=len(generated),open_loop=True,arrival_phase='all battles start at zero; [0,duration)',source_and_binary_verified=False)
    dump(out/'metadata.json',metadata)
    with tarfile.open(out/'source-inputs.tar.gz','w:gz') as archive:
        for name in sorted(source):archive.add(repo/name,arcname='repo/'+name)
        for name in sorted(generated):archive.add(project/name,arcname='consumer/'+name)
    required=['TestOwnerOpenAbsolutePlan','TestOwnerOpenBoundedQueue','TestWorldtbsOwnerOpenRejectIsolation','TestWorldtbsOwnerFullStatusAdmissionBoundary','TestOwnerPerfWorkloadSchedule']
    unit_env=env.copy();unit_env.update(ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_unit',ROOST_WORLDTBS_WAL=str(out/'unit'))
    with (out/'unit.log').open('w') as log:
        subprocess.run([str(binaries['race']),'-test.run=^('+'|'.join(required)+')$','-test.v','-test.count=1','-test.parallel=1','-test.timeout=180s'],cwd=project,env=unit_env,stdout=log,stderr=subprocess.STDOUT,timeout=200,check=True)
    text=(out/'unit.log').read_text();check.require(all('--- PASS: '+name in text for name in required) and '--- SKIP:' not in text,'unit/rejection checks did not execute')
    rejection=check.load(out/'unit/openreject/rejection.json')
    check.require(rejection['offered']==3 and rejection['admitted']==2 and rejection['busy']==1 and rejection['rejected_snapshot_and_mongo_unchanged'],'real rejection proof missing')
    results=[];identities={'executors':set(),'battles':set()};authority_hashes=set()
    for label,cfg in check.matrix():
        if args.smoke_only and cfg['stage']!='smoke':continue
        folder=out/label;folder.mkdir();case_env=env.copy();case_env.update(ROOST_WORLDTBS_OPEN_CONFIG=json.dumps(cfg),ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_{label}',ROOST_WORLDTBS_WAL=str(folder))
        program=binaries['race' if cfg['stage']=='smoke' else 'perf']
        print('begin',label,cfg,flush=True);started=time.time()
        with (folder/'process.log').open('w') as log:
            subprocess.run([str(program),'-test.run=^TestWorldtbsOwnerOpenAcceptance$','-test.v','-test.count=1','-test.parallel=1','-test.timeout=600s'],cwd=project,env=case_env,stdout=log,stderr=subprocess.STDOUT,timeout=630,check=True)
        check.require(check.load(folder/'openperf/acceptance.json').get('control_memory_candidates') is args.memory_candidates,'executed constructor mode differs from requested mode')
        result=check.evaluate(folder,cfg,args.rss_policy);result.update(label=label,process_seconds=time.time()-started)
        check.register_identities(identities,result['identities']);check.require(result['authority_sha256'] not in authority_hashes,'reused process evidence')
        authority_hashes.add(result['authority_sha256'])
        dump(folder/'summary.json',result);results.append(result)
        print('end',label,'accepted',result['accepted'],'e2e_p99_ms',result['e2e']['p99_ms'],'violations',result['violations'],flush=True)
        if cfg['stage']=='smoke':check.require(result['accepted'],'smoke failed functional scheduling/rejection checks')
    check.require(inputs()==(source,generated),'source/generated/embedded set changed during matrix')
    for name,value in metadata['binaries'].items():check.require(sha(out/name)==value,'binary changed during matrix')
    metadata['source_and_binary_verified']=True;metadata['finished_at']=time.strftime('%Y-%m-%dT%H:%M:%S%z');dump(out/'metadata.json',metadata)
    target=[r for r in results if r['config']['stage']=='target'];overload=[r for r in results if r['config']['stage']=='overload']
    summary=dict(protocol=check.PROTOCOL,runs=results,smoke_only=args.smoke_only,source_and_binary_verified=True,matrix_complete=True,targets=len(target),overloads=len(overload),performance_accepted=not args.smoke_only and len(target)==12 and len(overload)==4 and all(r['accepted'] for r in target+overload))
    dump(out/'summary.json',summary)
    print(json.dumps(dict(out=str(out),cases=len(results),targets=len(target),overloads=len(overload),performance_accepted=summary['performance_accepted'],source_and_binary_verified=True)),flush=True)


if __name__=='__main__':main()
