#!/usr/bin/env python3
"""Run inside the existing project serial lock; never acquire another lock."""
import argparse, hashlib, json, math, os, pathlib, platform, secrets, shutil, subprocess, tarfile, time

MODES={'steady':[(1,2,0),(1,16,8),(1,64,16),(4,16,8),(4,64,16),(16,16,8),(16,64,16),(1,256,16)],'lifecycle':[(1,16,8),(1,64,16),(4,16,8),(4,64,16)]}

def digest(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def quantiles(values):
 values=sorted(values)
 def q(p):return values[max(0,math.ceil(len(values)*p)-1)]/1e6
 return {'n':len(values),'p50_ms':q(.5),'p95_ms':q(.95),'p99_ms':q(.99) if len(values)>=100 else None,'max_ms':q(1)}
def main():
 parser=argparse.ArgumentParser(description=__doc__)
 parser.add_argument('--project',type=pathlib.Path,required=True)
 parser.add_argument('--out',type=pathlib.Path,required=True)
 parser.add_argument('--smoke-only',action='store_true')
 parser.add_argument('--suite',choices=['both','steady','lifecycle'],default='both')
 parser.add_argument('--repetitions',type=int,default=3,choices=[1,3])
 args=parser.parse_args()
 repo=pathlib.Path(__file__).resolve().parents[4]
 out=args.out.resolve();assert not out.exists(),'output must be new';out.mkdir(parents=True)
 run_id=secrets.token_hex(4)
 suites=list(MODES) if args.suite=='both' else [args.suite]
 project=args.project.resolve();assert (project/'game/handler/crash_test.go').is_file(),'use a previously generated/validated real consumer'
 assert os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI'),'explicit isolated Mongo required'
 env=os.environ.copy();env.update(GOPROXY='off',GOSUMDB='off',GOTOOLCHAIN='local',GOWORK='off',GOMAXPROCS='2',GOFLAGS='-p=1',GOGC='100',GOMEMLIMIT='off',ROOST_WORLDTBS_REAL='1')
 module=json.loads(subprocess.check_output(['go','list','-m','-json','github.com/tjbdwanghaibo/roost-core'],cwd=project,env=env,text=True))
 assert pathlib.Path(module['Replace']['Dir']).resolve()==repo.resolve(),'consumer must compile against this isolated worktree'
 sources=[]
 for source in sorted(pathlib.Path(__file__).parent.glob('*_test.go')):
  target=project/'game/handler'/source.name
  if target.exists():assert source.read_bytes()==target.read_bytes(),'refuse to overwrite changed consumer test source'
  else:shutil.copy2(source,target)
  sources.append(source)
 def input_hashes():
  for fixture in (repo/'scripts/testdata/worldtbs-owner').glob('*_test.go'):
   assert fixture.read_bytes()==(project/'game/handler'/fixture.name).read_bytes(),f'consumer fixture differs: {fixture}'
  source_hashes={str(p.relative_to(repo)):digest(p) for root in ['modules/worldtbs_owner','modules/worldtbs','modules/skillbook','framework','gameplay','infra','internal','wiring','scripts/perf/worldtbs/owner','scripts/testdata/worldtbs-owner'] for p in (repo/root).rglob('*') if p.is_file() and p.suffix in ['.go','.tmpl','.py','.json','.yaml','.yml']}
  source_hashes.update({name:digest(repo/name) for name in ['go.mod','go.sum']})
  generated={str(p.relative_to(project)):digest(p) for p in project.rglob('*') if p.is_file() and (p.suffix in ['.go','.json'] or p.name in ['go.mod','go.sum'])}
  # Enumerate actual project/core embedded inputs regardless of extension.
  listing=subprocess.check_output(['go','list','-mod=readonly','-deps','-test','-tags=worldtbsownerperf','-json','./game/handler'],cwd=project,env=env,text=True)
  decoder=json.JSONDecoder();position=0
  while position<len(listing):
   while position<len(listing) and listing[position].isspace():position+=1
   if position==len(listing):break
   package,position=decoder.raw_decode(listing,position)
   for field in ['EmbedFiles','TestEmbedFiles','XTestEmbedFiles']:
    for name in package.get(field,[]):
     path=(pathlib.Path(package['Dir'])/name).resolve()
     if path.is_relative_to(project):generated[str(path.relative_to(project))]=digest(path)
     elif path.is_relative_to(repo):source_hashes[str(path.relative_to(repo))]=digest(path)
  return source_hashes,generated
 source_hashes,generated=input_hashes()
 (out/'sources.sha256.json').write_text(json.dumps(source_hashes,indent=2,sort_keys=True)+'\n')
 (out/'generated.sha256.json').write_text(json.dumps(generated,indent=2,sort_keys=True)+'\n')
 buildlog=open(out/'build.log','w')
 race=out/'owner-race.test';binary=out/'owner-perf.test'
 for extra,target in [(['-race'],race),([],binary)]:
  subprocess.run(['go','test','-mod=readonly','-tags=worldtbsownerperf','-c','-p=1',*extra,'-o',str(target),'./game/handler'],cwd=project,env=env,stdout=buildlog,stderr=subprocess.STDOUT,check=True)
 subprocess.run(['go','vet','-mod=readonly','-tags=worldtbsownerperf','-p=1','./game/handler'],cwd=project,env=env,stdout=buildlog,stderr=subprocess.STDOUT,check=True)
 buildlog.close()
 built_source,built_generated=input_hashes()
 (out/'build-input-check.json').write_text(json.dumps({'before_dependencies':{name:generated[name] for name in ['go.mod','go.sum']},'after_dependencies':{name:built_generated[name] for name in ['go.mod','go.sum']},'source_set_unchanged':built_source==source_hashes,'generated_set_unchanged':built_generated==generated},indent=2)+'\n')
 assert (built_source,built_generated)==(source_hashes,generated),'input files or dependency graph changed during build'
 with tarfile.open(out/'source-inputs.tar.gz','w:gz') as archive:
  for name in sorted(source_hashes):archive.add(repo/name,arcname='repo/'+name)
  for name in sorted(generated):archive.add(project/name,arcname='consumer/'+name)
 metadata={'run_id':run_id,'suites':suites,'process_timeout_seconds':900,'platform':platform.platform(),'processor':subprocess.check_output(['sysctl','-n','machdep.cpu.brand_string'],text=True).strip(),'physical_memory':int(subprocess.check_output(['sysctl','-n','hw.memsize'],text=True)),'gomaxprocs':2,'gogc':100,'gomemlimit':'off','git_head':subprocess.check_output(['git','-C',str(repo),'rev-parse','HEAD'],text=True).strip(),'binaries':{p.name:digest(p) for p in [race,binary]},'source_files':len(source_hashes),'open_loop':False,'performance_accepted':False}
 (out/'metadata.json').write_text(json.dumps(metadata,indent=2)+'\n')
 summaries=[]
 def execute(label,config,program):
  folder=out/label;folder.mkdir();caseenv=env.copy();caseenv.update(ROOST_WORLDTBS_PERF_CONFIG=json.dumps(config,separators=(',',':')),ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_{label}',ROOST_WORLDTBS_WAL=str(folder))
  print('begin',label,config,flush=True);started=time.time()
  with open(folder/'process.log','w') as log:
   subprocess.run([str(program),'-test.run=^TestWorldtbsOwnerCommitBaseline$','-test.v','-test.count=1','-test.parallel=1','-test.timeout=900s'],cwd=project,env=caseenv,stdout=log,stderr=subprocess.STDOUT,timeout=930,check=True)
  text=(folder/'process.log').read_text();assert '--- PASS: TestWorldtbsOwnerCommitBaseline' in text and '--- SKIP:' not in text
  data=json.loads((folder/'perf/baseline.json').read_text());assert data['full_mongo_equality'] and data['config']==config and data['race']==config['smoke'] and data['gomaxprocs']==2
  assert all(data['final_projection_stats'][key]==0 for key in ['WALUnacked','FatalProjectionConflicts','ProjectionFailures','AdmissionRejected'])
  samples=data['samples'];assert len(samples)==data['measured_rounds'] and data['measured_owner_commits']==len(samples)*config['units_per_battle']
  assert all(len(s['owner_commit_ns'])==config['units_per_battle'] and sum(s['owner_commit_ns'])<=s['step_ns'] for s in samples)
  for s in samples:
   if config['mode']=='steady':want_phase,want_states='steady_filled',config['states_per_owner'];assert s['round']<1026 or config['states_per_owner']==0
   elif s['round']%9==0:want_phase,want_states='lifecycle_expire_empty',0
   elif s['round']%9==1:want_phase,want_states='lifecycle_grant',config['states_per_owner']
   else:want_phase,want_states='lifecycle_live',config['states_per_owner']
   assert (s['phase'],s['active_states_per_owner'])==(want_phase,want_states)
  if config['mode']=='steady':assert data['expired_effects_measured']==data['applied_effects_measured']==0
  else:
   assert data['expired_effects_measured']==sum(s['phase']=='lifecycle_expire_empty' for s in samples)*config['units_per_battle']*config['states_per_owner']>0
   assert data['applied_effects_measured']==sum(s['phase']=='lifecycle_grant' for s in samples)*config['units_per_battle']*config['states_per_owner']>0
  authority=folder/'perf/authority.json';assert digest(authority)==data['authority_file_sha256'];loaded=json.loads(authority.read_text());assert len(loaded)==config['battles']*config['units_per_battle']
  for row in loaded.values():
   state=json.loads(row['state_v1']);assert state['initialized'] and state['unit']['round']==data['measured_waves']+config['warmup_rounds'] and state['worldtbs_charge']==1_000_000-(state['unit']['round']+1)//2
  commit=[n for s in samples for n in s['owner_commit_ns']]
  rounds=[s['step_ns'] for s in samples];residual=[s['step_ns']-sum(s['owner_commit_ns']) for s in samples]
  summary={'label':label,'config':config,'duration_seconds':data['measured_loop_ns']/1e9,'process_seconds':time.time()-started,'step':quantiles(rounds),'owner_commit':quantiles(commit),'step_minus_sequential_commit':quantiles(residual),'measured_rounds':len(samples),'owner_commits':len(commit),'rounds_per_second':len(samples)/(data['measured_loop_ns']/1e9),'owner_commits_per_second':len(commit)/(data['measured_loop_ns']/1e9),'post_loop_flush_wait_ms':data['post_loop_flush_wait_ns']/1e6,'peak_unacked_at_wave_boundary':data['peak_unacked_at_wave_boundary'],'sampled_rss_max_bytes':max(m['rss_bytes'] for m in data['memory']),'memory':data['memory'],'final_projection_stats':data['final_projection_stats'],'authority_file_sha256':data['authority_file_sha256'],'retained_latency_payload_bytes':data['retained_latency_payload_bytes'],'retained_sample_count':data['retained_sample_count'],'expired_effects_measured':data['expired_effects_measured'],'applied_effects_measured':data['applied_effects_measured']}
  summary['phases']={phase:{'step':quantiles([s['step_ns'] for s in samples if s['phase']==phase]),'owner_commit':quantiles([n for s in samples if s['phase']==phase for n in s['owner_commit_ns']]),'active_states_per_owner':next(s['active_states_per_owner'] for s in samples if s['phase']==phase)} for phase in sorted({s['phase'] for s in samples})}
  (folder/'summary.json').write_text(json.dumps(summary,indent=2)+'\n');print('end',label,'step p99(ms)',summary['step']['p99_ms'],'post-loop Flush(ms)',summary['post_loop_flush_wait_ms'],flush=True)
  return summary
 checkenv=env.copy();checkenv.update(ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_boundary',ROOST_WORLDTBS_WAL=str(out/'boundary'))
 with open(out/'boundary.log','w') as log:
  subprocess.run([str(race),'-test.run=^(TestWorldtbsOwnerFullStatusAdmissionBoundary|TestOwnerPerfWorkloadSchedule)$','-test.v','-test.count=1','-test.parallel=1','-test.timeout=120s'],cwd=project,env=checkenv,stdout=log,stderr=subprocess.STDOUT,timeout=140,check=True)
 checktext=(out/'boundary.log').read_text();assert '--- PASS: TestOwnerPerfWorkloadSchedule' in checktext and '--- PASS: TestWorldtbsOwnerFullStatusAdmissionBoundary' in checktext and '--- SKIP:' not in checktext
 smoke_results=[]
 for mode in suites:
  for states in ([0,8,16] if mode=='steady' else [8,16]):
   smoke_results.append(execute(f'sm_{mode[0]}{states}',{'mode':mode,'battles':2,'units_per_battle':4,'states_per_owner':states,'warmup_rounds':2,'minimum_measured_rounds':10,'minimum_measured_seconds':0,'smoke':True},race))
 if not args.smoke_only:
  for mode in suites:
   for case,(battles,units,states) in enumerate(MODES[mode]):
    for repeat in range(args.repetitions):
     config={'mode':mode,'battles':battles,'units_per_battle':units,'states_per_owner':states,'warmup_rounds':20,'minimum_measured_rounds':100,'minimum_measured_seconds':10,'smoke':False}
     summaries.append(execute(f'{mode[0]}c{case}r{repeat}',config,binary))
 assert input_hashes()==(source_hashes,generated),'project/core source or embedded input set changed during run'
 for name,expected in metadata['binaries'].items():assert digest(out/name)==expected,'binary changed'
 (out/'summary.json').write_text(json.dumps({'runs':summaries,'smokes':smoke_results,'repetitions':args.repetitions,'smoke_only':args.smoke_only,'source_and_binary_verified':True,'performance_accepted':False},indent=2)+'\n')
 print(json.dumps({'completed':len(summaries),'smoke':True,'out':str(out),'source_and_binary_verified':True}),flush=True)
if __name__=='__main__':main()
