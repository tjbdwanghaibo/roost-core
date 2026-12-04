#!/usr/bin/env python3
"""Verify a complete A+B evidence root, then optionally archive it.
Run inside the existing serial lock. This is separate from the frozen load inputs.
"""
import argparse
import hashlib
import importlib.util
import json
import pathlib
import subprocess
import tarfile

from build_info import compare_build_info

SPEC=importlib.util.spec_from_file_location('owner_open_check',pathlib.Path(__file__).parent/'owner_open/check.py')
check=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(check)
DEFAULT_CHECK = check


def dump(path,value):path.write_text(json.dumps(value,indent=2,sort_keys=True)+'\n')
def sha(path):return hashlib.sha256(path.read_bytes()).hexdigest()


def candidate_selection(metadata):
    cache=metadata.get('control_snapshot_cache',False)
    memory=metadata.get('control_memory_candidates',False)
    check.require(type(cache) is bool and type(memory) is bool,'non-boolean candidate selection')
    check.require(not (cache and memory),'mutually exclusive candidate representations')
    tags='worldtbsownerperf'+(',worldtbssnapshotcache' if cache else '')+(',worldtbsmemorycandidate' if memory else '')
    check.require(metadata.get('build_tags','worldtbsownerperf')==tags,'wrong candidate build selection')
    return cache,memory,tags


def verify_raw_candidate(raw,memory):
    # Missing means the original old-route evidence, never an opt-in candidate.
    value=raw.get('control_memory_candidates',False)
    check.require(type(value) is bool and value is memory,'raw constructor selection differs from metadata/binary')


def load_frozen_evaluator(root, evaluator):
    """Check all frozen input bytes with trusted code BEFORE executing a checker."""
    source = json.loads((root/'sources.sha256.json').read_text())
    generated = json.loads((root/'generated.sha256.json').read_text())
    for manifest in (source, generated):
        if not isinstance(manifest, dict) or any(
            not isinstance(name, str) or not isinstance(value, str) or
            len(value) != 64 or any(c not in '0123456789abcdef' for c in value)
            for name, value in manifest.items()
        ):
            raise ValueError('invalid frozen input manifest')
    key = 'scripts/perf/worldtbs/owner_open/check.py'
    if source.get(key) != sha(evaluator):
        raise ValueError('evaluator digest mismatch before import')
    expected = {'repo/'+name: value for name, value in source.items()}
    expected.update({'consumer/'+name: value for name, value in generated.items()})
    with tarfile.open(root/'source-inputs.tar.gz', 'r:gz') as archive:
        members = archive.getmembers()
        names = [member.name for member in members]
        if len(names) != len(set(names)) or set(names) != set(expected):
            raise ValueError('frozen input inventory mismatch before import')
        for member in members:
            if not member.isfile():
                raise ValueError('non-file frozen input before import')
            if hashlib.sha256(archive.extractfile(member).read()).hexdigest() != expected[member.name]:
                raise ValueError('frozen input digest mismatch before import: '+member.name)
    spec = importlib.util.spec_from_file_location('sealed_owner_open_check', evaluator)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


def verify(root, evaluator_path=None):
    evaluator = pathlib.Path(evaluator_path).resolve() if evaluator_path else pathlib.Path(__file__).parent/'owner_open/check.py'
    if evaluator_path:
        check = load_frozen_evaluator(root, evaluator)
    else:
        check = DEFAULT_CHECK
    metadata=check.load(root/'metadata.json');top=check.load(root/'summary.json')
    check.require(metadata['protocol']==top['protocol']==check.PROTOCOL,'wrong protocol')
    rss_policy=metadata.get('rss_policy','original')
    check.require(metadata['limits']==check.limits_for(rss_policy) and metadata['gomaxprocs']==2 and metadata['gogc']==100 and metadata['gomemlimit']=='off','wrong confirmed limits/runtime')
    cache,memory,expected_tags=candidate_selection(metadata)
    check.require(metadata['source_and_binary_verified'] and top['source_and_binary_verified'] and top['matrix_complete'],'unfinished input/final verification')
    check.require(set(metadata['binaries'])=={'owner-open-race.test','owner-open-perf.test'},'missing required executable')
    for name,value in metadata['binaries'].items():check.require(sha(root/name)==value,'changed executable: '+name)
    if 'build_tags' in metadata:
        build_info=check.load(root/'build-info.json')
        check.require(set(build_info)==set(metadata['binaries']),'missing compiled build provenance')
        for name,info in build_info.items():
            actual = subprocess.check_output(['go','version','-m',str((root/name).resolve())],text=True)
            compare_build_info(actual, info, root/name)
            settings=dict(line.strip().removeprefix('build\t').split('=',1) for line in info.splitlines() if line.strip().startswith('build\t') and '=' in line)
            check.require(set(settings.get('-tags','').strip('"').split(','))==set(expected_tags.split(',')),'candidate tag not in executable')
            check.require((settings.get('-race')=='true')==('race' in name),'binary race provenance mismatch')
    source=check.load(root/'sources.sha256.json');generated=check.load(root/'generated.sha256.json')
    required={'scripts/perf/worldtbs/owner_open/'+name for name in ['run.py','check.py','check_test.py','owner_open_test.go','owner_open_fixture_test.go','owner_open_schedule_test.go']}
    check.require(required.issubset(source) and {'go.mod','go.sum','game/handler/runtime_test.go','game/handler/owner_open_test.go'}.issubset(generated),'incomplete source/input inventory')
    check.require(sha(evaluator)==source['scripts/perf/worldtbs/owner_open/check.py'],'active evaluator differs from frozen evaluator')
    with tarfile.open(root/'source-inputs.tar.gz','r:gz') as archive:
        expected={'repo/'+name:value for name,value in source.items()};expected.update({'consumer/'+name:value for name,value in generated.items()})
        check.require(set(archive.getnames())==set(expected),'source archive inventory mismatch')
        for name,value in expected.items():check.require(hashlib.sha256(archive.extractfile(name).read()).hexdigest()==value,'archived input mismatch: '+name)
    cases={label:cfg for label,cfg in check.matrix() if not top['smoke_only'] or cfg['stage']=='smoke'}
    check.require(len(top['runs'])==len(cases) and {row['label'] for row in top['runs']}==set(cases),'missing/duplicate matrix processes')
    executors=set();battles=set();hashes=set();results=[]
    for row in top['runs']:
        label=row['label'];check.require(row['config']==cases[label],'wrong matrix configuration')
        verify_raw_candidate(check.load(root/label/'openperf/acceptance.json'),memory)
        recomputed=check.evaluate(root/label,cases[label],rss_policy);saved=check.load(root/label/'summary.json')
        check.require(saved==row,'top/per-process summaries disagree')
        for key,value in recomputed.items():check.require(row[key]==value,'raw/summary drift: '+label+'/'+key)
        proof=recomputed['identities'];new_executors={v[0] for v in proof};new_battles={v[1] for v in proof}
        check.require(not executors.intersection(new_executors) and not battles.intersection(new_battles) and recomputed['authority_sha256'] not in hashes,'reused process identity/evidence')
        executors.update(new_executors);battles.update(new_battles);hashes.add(recomputed['authority_sha256']);results.append(row)
    unit=(root/'unit.log').read_text()
    names=['TestOwnerOpenAbsolutePlan','TestOwnerOpenBoundedQueue','TestWorldtbsOwnerOpenRejectIsolation','TestWorldtbsOwnerFullStatusAdmissionBoundary','TestOwnerPerfWorkloadSchedule']
    check.require(all('--- PASS: '+name in unit for name in names) and '--- SKIP:' not in unit and '--- FAIL:' not in unit,'missing scheduler/admission/rejection proof')
    rejection=check.load(root/'unit/openreject/rejection.json')
    check.require(rejection['offered']==3 and rejection['admitted']==2 and rejection['busy']==1 and rejection['rejected_snapshot_and_mongo_unchanged'],'wrong real rejection proof')
    check.require(set(rejection['before'])==set(rejection['final']) and len(rejection['final'])==2,'rejection proof owner roster')
    for key,final in rejection['final'].items():
        before=rejection['before'][key];b= json.loads(before['state_v1']);f=json.loads(final['state_v1'])
        check.require(final['revision']==before['revision']+2 and f['worldtbs_charge']==b['worldtbs_charge']-1 and f['unit']['round']==2 and b['unit']['round']==0,'rejection proof charged/committed wrong count')
    targets=[r for r in results if r['config']['stage']=='target'];overloads=[r for r in results if r['config']['stage']=='overload'];smokes=[r for r in results if r['config']['stage']=='smoke']
    check.require(len(smokes)==4 and all(r['accepted'] for r in smokes),'missing or failed smoke')
    expected_targets,expected_overloads=(0,0) if top['smoke_only'] else (12,4)
    check.require(len(targets)==top['targets']==expected_targets and len(overloads)==top['overloads']==expected_overloads,'wrong target/overload count')
    accepted=not top['smoke_only'] and all(r['accepted'] for r in targets+overloads)
    check.require(top['performance_accepted']==accepted,'incorrect whole-matrix acceptance verdict')
    return dict(protocol=check.PROTOCOL,rss_policy=rss_policy,limits=metadata['limits'],control_snapshot_cache=cache,control_memory_candidates=memory,build_tags=expected_tags,evidence_verified=True,smoke_only=top['smoke_only'],race_smokes=4,target_processes=len(targets),overload_processes=len(overloads),target_planned=sum(r['planned'] for r in targets),target_completed=sum(r['completed'] for r in targets),target_busy=sum(r['busy'] for r in targets),target_late=sum(r['late'] for r in targets),overload_planned=sum(r['planned'] for r in overloads),overload_completed=sum(r['completed'] for r in overloads),overload_busy=sum(r['busy'] for r in overloads),performance_accepted=accepted,failed_processes=[dict(label=r['label'],violations=r['violations']) for r in targets+overloads if not r['accepted']],source_files=len(source),generated_files=len(generated))


def archive(root,out,logs):
    verification=verify(root);check.require(not verification['smoke_only'],'cannot archive smoke as target acceptance')
    check.require(not out.exists(),'archive output must be new')
    top=check.load(root/'summary.json');metadata=check.load(root/'metadata.json')
    members={name:root/name for name in ['metadata.json','summary.json','sources.sha256.json','generated.sha256.json','source-inputs.tar.gz','owner-open-race.test','owner-open-perf.test','unit.log','build.log']}
    if 'build_tags' in metadata:members['build-info.json']=root/'build-info.json'
    for row in top['runs']:
        for name in ['summary.json','process.log','openperf/acceptance.json','openperf/authority.json','openperf/measurement-start.json']:
            members[row['label']+'/'+name]=root/row['label']/name
    for path in (root/'unit').rglob('*.json'):
        if path.name in ['boundary.json','rejection.json'] and 'wal' not in path.relative_to(root/'unit').parts:
            members[str(path.relative_to(root))]=path
    for path in logs:
        name='execution-logs/'+path.parent.name+'-'+path.name;check.require(name not in members and path.is_file(),'missing/duplicate execution log');members[name]=path
    members['verification-tools/validate_owner_open.py']=pathlib.Path(__file__)
    members['verification-tools/build_info.py']=pathlib.Path(__file__).with_name('build_info.py')
    repo=pathlib.Path(__file__).resolve().parents[3]
    members['contract/README.md']=repo/'scripts/perf/worldtbs/owner_open/README.md'
    members['contract/confirmed-ab-report.md']=repo/'docs/performance/WORLD-TBS-OWNER-BASELINE-20261202.md'
    lines=['# A+B open-arrival acceptance: independently recomputed results','',f"RSS policy: {metadata.get('rss_policy','original')}; candidate cache: {metadata.get('control_snapshot_cache',False)}; typed memory candidate: {metadata.get('control_memory_candidates',False)}; limits: {json.dumps(metadata['limits'],sort_keys=True)}",'','No pooling across processes. Target requests include all offered-load plans and tail completions. RSS and WAL maxima are sampled, not continuous peaks.','', '| Process | Planned / completed / busy / late | E2E p99 ms | Step p95 ms | Commit p99 ms | RSS MiB | WAL peak | Stop→flushed ms | Verdict |', '|---|---:|---:|---:|---:|---:|---:|---:|---|']
    def fmt(value):return '—' if value is None else f'{value:.3f}'
    for r in top['runs']:
        if r['config']['stage']=='smoke':continue
        lines.append('| '+r['label']+' | '+f"{r['planned']} / {r['completed']} / {r['busy']} / {r['late']}"+' | '+' | '.join([fmt(r['e2e']['p99_ms']),fmt(r['step']['p95_ms']),fmt(r['owner_commit']['p99_ms']),fmt(r['peak_sampled_rss_bytes']/1048576),str(r['peak_sampled_wal_unacked']),fmt(r['stop_to_flushed_ms']),'PASS' if r['accepted'] else 'FAIL'])+' |')
    lines+=['','## Violations','']
    lines += [r['label']+': '+'; '.join(r['violations']) for r in top['runs'] if r['violations']] or ['None.']
    lines+=['','## Observation coverage','', '| Process | WAL samples / max gap ms / unobserved nominal slots | RSS samples / max gap ms / unobserved nominal slots |', '|---|---:|---:|']
    for r in top['runs']:
        lines.append(f"| {r['label']} | {r['wal_observation']['n']} / {r['wal_observation']['max_gap_ms']:.3f} / {r['wal_observation']['nominal_slots_without_observation']} | {r['rss_observation']['n']} / {r['rss_observation']['max_gap_ms']:.3f} / {r['rss_observation']['nominal_slots_without_observation']} |")
    out.mkdir(parents=True);dump(out/'verification.json',verification);dump(out/'results.json',dict(metadata=metadata,summary=top,verification=verification));(out/'tables.md').write_text('\n'.join(lines)+'\n')
    for name in ['verification.json','results.json','tables.md']:members['derived/'+name]=out/name
    hashes={name:sha(path) for name,path in sorted(members.items())}
    path=out/'evidence.tar.gz'
    with tarfile.open(path,'w:gz') as tar:
        for name,source in sorted(members.items()):tar.add(source,arcname=name)
    with tarfile.open(path,'r:gz') as tar:
        check.require(set(tar.getnames())==set(hashes),'saved evidence archive inventory')
        for name,value in hashes.items():check.require(hashlib.sha256(tar.extractfile(name).read()).hexdigest()==value,'saved evidence member mismatch')
    dump(out/'manifest.json',dict(archive_sha256=sha(path),archive_bytes=path.stat().st_size,members=hashes,excluded=['business WAL','Mongo data'],performance_accepted=verification['performance_accepted']))
    return verification


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root', type=pathlib.Path)
    parser.add_argument('--archive', type=pathlib.Path)
    parser.add_argument('--log', type=pathlib.Path, action='append', default=[])
    parser.add_argument('--evaluator', type=pathlib.Path, help='sealed evaluator, verified against sources.sha256.json')
    args = parser.parse_args()
    if args.archive and args.evaluator:
        parser.error('archive creation uses current inputs; --evaluator is for replay only')
    result = archive(args.root, args.archive, args.log) if args.archive else verify(args.root, args.evaluator)
    print(json.dumps(result, indent=2))


if __name__=='__main__':main()
