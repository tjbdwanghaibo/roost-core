#!/usr/bin/env python3
"""Recompute and archive a completed long-run diagnostic without its WAL/DB."""
import argparse
import hashlib
import json
import pathlib
import subprocess
import tarfile
import check


def sha(p):return hashlib.sha256(p.read_bytes()).hexdigest()
def dump(p,v):p.write_text(json.dumps(v,indent=2,sort_keys=True)+'\n')


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument('--input',type=pathlib.Path,required=True)
    p.add_argument('--out',type=pathlib.Path,required=True)
    args=p.parse_args();source=args.input.resolve();out=args.out.resolve()
    repo=pathlib.Path(__file__).resolve().parents[4]
    require=check.require
    require(not out.exists(),'new archive destination required')
    metadata=check.load(source/'metadata.json');summary=check.load(source/'summary.json')
    require(metadata['protocol']==summary['protocol']==check.PROTOCOL and summary['requested_cases_complete'],'incomplete/wrong diagnostic')
    require(metadata['source_and_binary_verified'] and summary['source_and_binary_verified'],'measurement inputs were not frozen')
    require(metadata['performance_accepted'] is False and summary['performance_accepted'] is False,'diagnostic mislabeled as formal')
    frozen=check.load(source/'sources.sha256.json');generated=check.load(source/'generated.sha256.json')
    for name in ['scripts/perf/worldtbs/owner_open/check.py','scripts/perf/worldtbs/owner_longrun/check.py']:
        require(sha(repo/name)==frozen[name],'use verifier matching frozen diagnostic: '+name)
    expected={'repo/'+n:v for n,v in frozen.items()};expected.update({'consumer/'+n:v for n,v in generated.items()})
    with tarfile.open(source/'source-inputs.tar.gz','r:gz') as archive:
        require(len(archive.getnames())==len(expected) and set(archive.getnames())==set(expected),'source archive inventory mismatch')
        for name,value in expected.items():require(hashlib.sha256(archive.extractfile(name).read()).hexdigest()==value,'source archive mismatch: '+name)
    for name,value in metadata['binaries'].items():
        require(sha(source/name)==value,'binary hash mismatch')
        info=subprocess.check_output(['go','version','-m',str(source/name)],text=True)
        saved=check.load(source/'build-info.json')[name]
        require(info==saved,'binary build info mismatch')
        settings=dict(line.strip().removeprefix('build\t').split('=',1) for line in info.splitlines() if line.strip().startswith('build\t') and '=' in line)
        require(set(settings.get('-tags','').strip('"').split(','))==set(metadata['build_tags'].split(',')),'binary tags mismatch')
        require((settings.get('-race')=='true')==('race' in name),'binary race mode mismatch')
    runs=[];identities={'executors':set(),'battles':set()}
    for saved in summary['runs']:
        label=saved['label'];require(pathlib.Path(label).name==label,'invalid run label')
        require(check.load(source/label/'openperf/acceptance.json').get('control_memory_candidates',False) is metadata.get('control_memory_candidates',False),'executed constructor mode does not match archived metadata')
        current=check.evaluate(source/label,saved['config'])
        require(current=={k:v for k,v in saved.items() if k not in ['label','process_seconds']},'independent recomputation mismatch: '+label)
        require(saved==check.load(source/label/'summary.json'),'per-process/aggregate summary mismatch')
        check.legacy.register_identities(identities,current['identities'])
        runs.append(saved)
    smokes=[r for r in runs if r['config']['stage']=='smoke'];targets=[r for r in runs if r['config']['stage']=='target']
    require(len(smokes)==4 and {(r['config']['profile'],r['config']['mode']) for r in smokes}=={(a,b) for a in ['A','B'] for b in ['steady','lifecycle']},'incomplete smoke coverage')
    require(all(r['screen_limits_met'] for r in smokes),'race smoke did not pass')
    require(len(targets)==(0 if summary['smoke_only'] else 1),'unexpected target count')
    require(summary['all_requested_screen_limits_met']==all(r['screen_limits_met'] for r in runs),'diagnostic verdict mismatch')
    original_cfg=dict(profile='A',mode='steady',stage='smoke',repeat=0)
    require(check.load(source/'legacy_smoke/openperf/acceptance.json').get('control_memory_candidates',False) is metadata.get('control_memory_candidates',False),'legacy-protocol smoke constructor mode mismatch')
    require(check.legacy.evaluate(source/'legacy_smoke',original_cfg,'memory400')['accepted'],'legacy entry failed')
    required=['TestOwnerOpenAbsolutePlan','TestOwnerOpenBoundedQueue','TestWorldtbsOwnerOpenRejectIsolation','TestWorldtbsOwnerFullStatusAdmissionBoundary','TestOwnerPerfWorkloadSchedule','TestOwnerLongPlanBoundaries','TestOwnerLongObserverDrain']
    text=(source/'unit.log').read_text()
    require(all('--- PASS: '+n+' ' in text for n in required) and '--- SKIP:' not in text and '--- FAIL:' not in text,'missing unit/observer checks')
    rejection=check.load(source/'unit/openreject/rejection.json')
    require(rejection['offered']==3 and rejection['admitted']==2 and rejection['busy']==1 and rejection['rejected_snapshot_and_mongo_unchanged'],'missing real rejection proof')
    out.mkdir(parents=True)
    results=dict(metadata=metadata,summary=summary)
    dump(out/'results.json',results)
    verification=dict(protocol=check.PROTOCOL,evidence_verified=True,performance_accepted=False,all_requested_screen_limits_met=summary['all_requested_screen_limits_met'],race_smokes=len(smokes),targets=len(targets),source_files=len(frozen),generated_files=len(generated),failed_targets=[r['label'] for r in targets if not r['screen_limits_met']],repeated_close_cycles_verified=False)
    dump(out/'verification.json',verification)
    lines=['# Long-run diagnostic: independently recomputed','', 'Not formal AB acceptance. RSS/WAL are sampled maxima. Windows retain every planned arrival and attribute tail completions to the planned arrival window.','', '| Case / window | Planned / complete / busy / late | E2E p99 ms | Step p95 ms | Commit p99 ms | RSS MiB |','|---|---:|---:|---:|---:|---:|']
    def ms(v):return '—' if v is None else f'{v:.3f}'
    for r in targets:
        rows=[('whole load/flush',r)]+[(str(w['from_seconds'])+'–'+str(w['to_seconds'])+' s',w) for w in r['windows']]
        for label,w in rows:
            lines.append(f"| {r['label']} / {label} | {w['planned']} / {w['completed']} / {w['busy']} / {w['late']} | {ms(w['e2e']['p99_ms'])} | {ms(w['step']['p95_ms'])} | {ms(w['owner_commit']['p99_ms'])} | {w['peak_sampled_rss_bytes']/1048576:.3f} |")
        lines+=['', 'Violations: '+('; '.join(r['violations']) or 'none'), '','Observed lifecycle RSS MiB: '+f"{r['resources']['peak_sampled_rss_bytes']/1048576:.3f}", '','Recovery: '+r['resources']['recovery_assessment'], '']
    (out/'tables.md').write_text('\n'.join(lines)+'\n')
    members={}
    for name in ['metadata.json','summary.json','sources.sha256.json','generated.sha256.json','build-info.json','source-inputs.tar.gz','build.log','unit.log',*metadata['binaries']]:members['raw/'+name]=source/name
    for root in [source/'legacy_smoke',source/'unit',*(source/r['label'] for r in runs)]:
        for file in root.rglob('*'):
            if file.is_file() and file.suffix in ['.json','.log'] and 'wal' not in file.relative_to(root).parts:
                members['raw/'+str(file.relative_to(source))]=file
    for name in ['results.json','verification.json','tables.md']:members['derived/'+name]=out/name
    members['postprocessing/archive.py']=pathlib.Path(__file__)
    archive_path=out/'evidence.tar.gz'
    with tarfile.open(archive_path,'w:gz') as archive:
        for name,file in sorted(members.items()):archive.add(file,arcname=name)
    digests={name:sha(file) for name,file in members.items()}
    with tarfile.open(archive_path,'r:gz') as archive:
        require(len(archive.getnames())==len(digests) and set(archive.getnames())==set(digests),'evidence inventory changed')
        for name,value in digests.items():require(hashlib.sha256(archive.extractfile(name).read()).hexdigest()==value,'evidence readback failed: '+name)
    dump(out/'manifest.json',dict(archive_sha256=sha(archive_path),archive_bytes=archive_path.stat().st_size,members=digests,postprocessing_source_sha256=sha(pathlib.Path(__file__))))
    print(json.dumps(dict(out=str(out),**verification,archive_bytes=archive_path.stat().st_size)),flush=True)


if __name__=='__main__':main()
