#!/usr/bin/env python3
"""Validate and preserve diagnostic evidence without changing acceptance status.
Run under the project serial lock. Existing source acceptance remains a dependency.
"""
import argparse
import hashlib
import importlib.util
import json
import pathlib
import re
import subprocess
import tarfile

SPEC=importlib.util.spec_from_file_location('open_check',pathlib.Path(__file__).parents[1]/'owner_open/check.py')
check=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(check)


def sha(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def dump(path,value):path.write_text(json.dumps(value,indent=2,sort_keys=True)+'\n')

def profile_table(path):
    text=path.read_text();total=re.search(r'of ([0-9.]+\w+) total',text)
    values={}
    for line in text.splitlines():
        fields=line.split()
        if len(fields)>=6 and fields[1].endswith('%') and fields[4].endswith('%'):
            values[' '.join(fields[5:])]=dict(flat=fields[0],flat_percent=float(fields[1].rstrip('%')),cumulative=fields[3],cumulative_percent=float(fields[4].rstrip('%')))
    return dict(total_display=total.group(1) if total else None,nodes=values)


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('--root',type=pathlib.Path,required=True);parser.add_argument('--acceptance',type=pathlib.Path,required=True);parser.add_argument('--out',type=pathlib.Path,required=True);parser.add_argument('--log',type=pathlib.Path,action='append',default=[]);args=parser.parse_args()
    root=args.root.resolve();accepted=args.acceptance.resolve();out=args.out.resolve();repo=pathlib.Path(__file__).resolve().parents[4]
    check.require(not out.exists(),'archive destination must be new')
    source=check.load(accepted/'sources.sha256.json');meta=check.load(accepted/'metadata.json');original=check.load(accepted/'summary.json')
    check.require(not original['performance_accepted'],'original failed acceptance verdict changed')
    for name,value in source.items():check.require(sha(repo/name)==value,'original measured input changed: '+name)
    binary=accepted/'owner-open-perf.test';check.require(sha(binary)==meta['binaries'][binary.name],'original binary changed')
    timeline=check.load(root/'acceptance-timeline.json');waits=check.load(root/'acceptance-waits.json')
    check.require(len(timeline['cases'])==len(waits['cases'])==12 and not timeline['performance_accepted'],'wrong original analysis coverage')
    old={r['label']:r for r in original['runs'] if r['config']['stage']=='target'}
    for case in timeline['cases']:
        row=old[case['label']];check.require(case['accepted']==row['accepted'] and case['violations']==row['violations'],'timeline changed original verdict')
        check.require(sha(accepted/case['label']/'openperf/acceptance.json')==case['raw_sha256'],'timeline raw input hash')
        check.require(sum(b['planned'] for b in case['buckets'])==row['planned'] and sum(b['completed'] for b in case['buckets'])==row['completed'],'timeline lost requests')
    for case in waits['cases']:
        totals=case['total_ns'];check.require(sum(totals[k] for k in ['wait_until_prior_step_end_ns','overlap_prior_verification_ns','post_prior_verification_wait_ns','preparation_ns'])==totals['queue_and_preparation_ns'],'wait timeline did not close')
    profiles={}
    for profile,label in [('A','native-a-steady'),('B','native-b-steady')]:
        folder=root/label;metadata=check.load(folder/'metadata.json');obs=check.load(folder/'observations.json')
        check.require(metadata['functional_evidence_verified'] and metadata['source_binary_sha256']==sha(binary) and metadata['performance_accepted'] is False and obs['performance_accepted'] is False,'diagnostic mislabelled or invalid')
        cfg=dict(profile=profile,mode='steady',stage='target',repeat=0);recomputed=check.evaluate(folder,cfg)
        for name,value in recomputed.items():
            if name not in ['accepted','violations','is_target_slo']:check.require(obs[name]==value,'diagnostic observation mismatch: '+name)
        check.require(set(metadata['profile_files'])=={p.name for p in (folder/'profiles').iterdir() if p.is_file()},'missing/extra profile artifacts')
        for name,info in metadata['profile_files'].items():check.require(sha(folder/'profiles'/name)==info['sha256'] and (folder/'profiles'/name).stat().st_size==info['bytes']>0,'profile hash or size mismatch')
        check.require('runtime.GC()' in (folder/'testing-memory-profile-implementation.txt').read_text(),'shutdown heap-profile GC contract not recorded')
        profiles[profile]=dict(metadata=metadata,allocation=profile_table(folder/'profiles/alloc-space-cumulative.txt'),cpu=profile_table(folder/'profiles/cpu-cumulative.txt'),post_shutdown_inuse=profile_table(folder/'profiles/inuse-space.txt'))
    probe_summaries=[]
    for name,units,rounds in [('control16-race.json',16,20),('control16.json',16,290),('control64.json',64,155)]:
        probe=check.load(root/name);check.require(not probe['performance_accepted'] and probe['units']==units and probe['rounds']==rounds and probe['gomaxprocs']==2,'wrong component probe')
        samples=probe['samples'];check.require(len(samples)==rounds and [s['round'] for s in samples]==list(range(1,rounds+1)),'missing control rounds')
        for s in samples:
            check.require(s['pending']==s['round']%2*units and s['payload_bytes']>0,'invalid control boundary')
            for key in ['restore','advance','start','checkpoint']:check.require(s[key]['ns']>=0 and s[key]['alloc_bytes']>=0 and s[key]['gc_cycles']>=0,'invalid component cost')
        for b in probe['boundaries']:
            check.require(b['casts']==b['baseline_casts']==(b['round']+1)//2*units and b['completed']==b['round']//2*units and b['pending']==b['round']%2*units and b['completed_limit']==32768,'control retention count/limit drift')
        milestones=[]
        for b in probe['boundaries']:
            s=samples[b['round']-1];milestones.append(dict(boundary=b,costs={k:dict(ms=s[k]['ns']/1e6,alloc_mib=s[k]['alloc_bytes']/1048576,gc_cycles=s[k]['gc_cycles']) for k in ['restore','advance','start','checkpoint']}))
        probe_summaries.append(dict(file=name,units=units,rounds=rounds,milestones=milestones))
    binary_builds={}
    for name in ['control-probe','control-probe-race']:
        info=subprocess.check_output(['go','version','-m',str(root/name)],text=True)
        check.require(('-race=true' in info)==name.endswith('-race'),'component binary race flag mismatch')
        binary_builds[name]=dict(sha256=sha(root/name),build_info=info)
    summary=dict(purpose='diagnostic evidence; not acceptance, no production change',performance_accepted=False,original_acceptance_preserved=True,original_inputs_unchanged=True,profiles=profiles,control_probes=probe_summaries,control_binaries=binary_builds,
                 original_failed_target_processes=[r['label'] for r in old.values() if not r['accepted']],original_case_count=12)
    members={}
    for folder_name in ['native-a-steady','native-b-steady']:
        folder=root/folder_name
        for file in folder.rglob('*'):
            if file.is_file() and 'wal' not in file.relative_to(folder).parts:
                members[folder_name+'/'+str(file.relative_to(folder))]=file
    for name in ['acceptance-timeline.json','acceptance-waits.json','control16-race.json','control16.json','control64.json','control-probe','control-probe-race']:
        members[name]=root/name
    members['source/owner-open-perf.test']=binary
    for name in ['metadata.json','sources.sha256.json','generated.sha256.json','source-inputs.tar.gz','summary.json']:members['source/acceptance-'+name]=accepted/name
    for file in pathlib.Path(__file__).parent.rglob('*'):
        if file.is_file() and file.suffix in ['.py','.go','.md']:members['diagnostic-source/'+str(file.relative_to(pathlib.Path(__file__).parent))]=file
    for file in args.log:
        key='execution-logs/'+file.parent.name+'-'+file.name;check.require(file.is_file() and key not in members,'missing or colliding selected log');members[key]=file
    out.mkdir(parents=True);dump(out/'summary.json',summary)
    members['summary.json']=out/'summary.json'
    hashes={name:sha(file) for name,file in sorted(members.items())}
    archive=out/'evidence.tar.gz'
    with tarfile.open(archive,'w:gz') as tar:
        for name,file in sorted(members.items()):tar.add(file,arcname=name)
    with tarfile.open(archive,'r:gz') as tar:
        check.require(set(tar.getnames())==set(hashes),'saved diagnostic archive inventory mismatch')
        for name,value in hashes.items():check.require(hashlib.sha256(tar.extractfile(name).read()).hexdigest()==value,'saved diagnostic member mismatch')
    dependency=repo/'docs/performance/benchmarks/worldtbs-owner-20261202/ab-acceptance/evidence.tar.gz'
    dump(out/'manifest.json',dict(archive_sha256=sha(archive),archive_bytes=archive.stat().st_size,members=hashes,original_acceptance_archive_sha256=sha(dependency),performance_accepted=False,excluded=['business WAL','Mongo data']))
    print(json.dumps(dict(out=str(out),profile_processes=2,component_probes=3,original_inputs_unchanged=True,performance_accepted=False,archive_bytes=archive.stat().st_size)),flush=True)
    for probe in probe_summaries:
        if probe['file'].endswith('-race.json'):continue
        for milestone in probe['milestones']:
            if milestone['boundary']['round'] in [20,120,probe['rounds']]:print(probe['file'],json.dumps(milestone),flush=True)


if __name__=='__main__':main()
