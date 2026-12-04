"""Recompute a completed repeated-close target from its archived verifier."""
import argparse, pathlib, os, sys, json, hashlib, tarfile, uuid, subprocess, importlib.util
import recycle_evidence
from recycle_evidence import compare_build_info
if not __debug__ or sys.flags.optimize:
    raise RuntimeError('optimized Python is unsupported for evidence archiving')
p = argparse.ArgumentParser()
p.add_argument('--input', type=pathlib.Path, required=True)
p.add_argument('--out', type=pathlib.Path, required=True)
p.add_argument('--work', type=pathlib.Path, required=True, help='private directory for extracted verifier checks')
args = p.parse_args()
root = args.input.resolve()
out = args.out.resolve()
work = args.work.resolve()
if work.is_relative_to(root) or work.is_relative_to(out):
    raise ValueError('work directory must be outside input and output directories')

def load(p):
    return json.loads(p.read_text())

def sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()

def dump(p, v):
    p.write_text(json.dumps(v, indent=2, sort_keys=True) + '\n')
assert not out.exists() and (not out.is_relative_to(root))
meta = load(root / 'metadata.json')
assert meta['source_and_binary_verified'] and (not meta['performance_accepted']) and meta['control_memory_candidates']
assert sha(root / 'recycle-perf.test') == meta['binary_sha256']
lab = work / ('recycle-archive-' + uuid.uuid4().hex)
lab.mkdir(parents=True)
source = load(root / 'sources.sha256.json')
generated = load(root / 'generated.sha256.json')
verifiers = meta['verifier_sha256']
assert {'recycle_check.py', 'recycle_evidence.py', 'owner_open_check.py'} <= set(verifiers)
assert verifiers['owner_open_check.py'] == source['scripts/perf/worldtbs/owner_open/check.py']
wanted = {**{'repo/' + n: h for n, h in source.items()}, **{'consumer/' + n: h for n, h in generated.items()}, **{'verifier/' + n: h for n, h in verifiers.items()}}
with tarfile.open(root / 'source-inputs.tar.gz', 'r:gz') as archive:
    names = [m.name for m in archive.getmembers() if m.isfile() and m.name.startswith(('repo/', 'consumer/', 'verifier/'))]
    assert len(names) == len(set(names)) and set(names) == set(wanted)
    for name, h in wanted.items():
        data = archive.extractfile(name).read()
        assert hashlib.sha256(data).hexdigest() == h, name
        if name.startswith('verifier/'):
            leaf = name.removeprefix('verifier/')
            assert pathlib.PurePosixPath(leaf).name == leaf
            (lab / leaf).write_bytes(data)
    premeta = archive.extractfile('preflight/metadata.json').read()
    assert hashlib.sha256(premeta).hexdigest() == meta['preflight_metadata_sha256']
    frozen_pre = json.loads(premeta)
    assert frozen_pre['sealed_files_sha256'] == meta['preflight_sealed_files_sha256']
    for name in ['results.json', *[label + '/independent-check.json' for label in ['a_session', 'a_fixture', 'b_session', 'b_fixture']]]:
        assert hashlib.sha256(archive.extractfile('preflight/' + name).read()).hexdigest() == frozen_pre['sealed_files_sha256'][name]
env = os.environ.copy()
env.pop('RECYCLE_DEVELOPMENT_FALLBACK', None)
env['PYTHONDONTWRITEBYTECODE'] = '1'
code = 'import pathlib,json,importlib.util; p=pathlib.Path(' + repr(str(lab / 'recycle_check.py')) + '); spec=importlib.util.spec_from_file_location("frozen",p); m=importlib.util.module_from_spec(spec);spec.loader.exec_module(m); r=m.evaluate(pathlib.Path(' + repr(str(root / 'target')) + ')); pathlib.Path(' + repr(str(lab / 'recomputed.json')) + ').write_text(json.dumps(r,indent=2)+"\\n")'
subprocess.run([sys.executable, '-c', code], env=env, check=True)
result = load(lab / 'recomputed.json')
stored = load(root / 'summary.json')
assert stored == dict(result, process_seconds=stored['process_seconds'])
assert result['config'] == meta['config'] and result['plan'] == meta['plan'] and result['functional_verified']
info = subprocess.check_output(['go', 'version', '-m', str(root / 'recycle-perf.test')], text=True)
compare_build_info(info, load(root / 'build-info.json'), root / 'recycle-perf.test')
settings = dict((line.strip().removeprefix('build\t').split('=', 1) for line in info.splitlines() if line.strip().startswith('build\t') and '=' in line))
assert set(settings['-tags'].strip('"').split(',')) == set(meta['build_tags'].split(',')) and settings.get('-race') != 'true'
out.mkdir(parents=True)
dump(out / 'summary.json', stored)
lines = ['# Repeated-close target: independently recomputed', '', str(result['config']), '', 'Diagnostic only, not formal AB acceptance. Three epochs are not pooled. RSS is the sampled whole-process peak, not a continuous peak guarantee.', '', f"Whole-process sampled RSS: {result['peak_sampled_rss_bytes'] / 1048576:.3f} MiB; screen limits met: {result['screen_limits_met']}", '', '| Epoch | Requests | E2E p99 ms | Step p95 ms | Commit p99 ms | Stop→flush ms |', '|---|---:|---:|---:|---:|---:|']
for cycle in result['cycles']:
    lines.append(f"| {cycle['epoch']} | {cycle['completed']}/{cycle['planned']} | {cycle['e2e']['p99_ms']:.3f} | {cycle['step']['p95_ms']:.3f} | {cycle['owner_commit']['p99_ms']:.3f} | {cycle['stop_to_flushed_ms']:.3f} |")
lines += ['', 'Violations: ' + json.dumps(result['violations'], ensure_ascii=False), '', '## Released-scope natural observation', '', '| Epoch | Natural GC delta | Heap first/last MiB | Goroutines last | Assessment |', '|---|---:|---:|---:|---|']
for r in result['recovery']:
    lines.append(f"| {r['epoch']} | {r['natural_gc_delta']} | {r['heap_alloc_first'] / 1048576:.3f}/{r['heap_alloc_last'] / 1048576:.3f} | {r['goroutines_last']} | {r['assessment']} |")
lines += ['', 'Final fixture cooldown: ' + json.dumps(result['final_fixture_recovery']), '', 'Warmup checkpoints after reopening: ' + json.dumps(result['warmup_checkpoints']), '', 'Coverage warnings: ' + json.dumps(result['resource_coverage_warnings']), '', result['resource_policy'], '', 'A finite recurrence with natural collection is not proof of no leak; no collection in cooldown remains insufficient retained-heap evidence.', '']
(out / 'tables.md').write_text('\n'.join(lines))
members = {}
for name in ['metadata.json', 'summary.json', 'build-info.json', 'build.log', 'sources.sha256.json', 'generated.sha256.json', 'source-inputs.tar.gz', 'recycle-perf.test']:
    members['run/' + name] = root / name
for p in (root / 'target').iterdir():
    if p.is_file() and p.suffix in ['.json', '.log']:
        members['run/target/' + p.name] = p
for epoch in range(1, 4):
    for p in (root / 'target' / f'epoch-{epoch}').glob('*.json'):
        members[f'run/target/epoch-{epoch}/' + p.name] = p
for n in verifiers:
    members['portable-verifier/' + n] = lab / n
members['postprocessing/archive_recycle_target.py'] = pathlib.Path(__file__)
members['postprocessing/recycle_evidence.py'] = pathlib.Path(recycle_evidence.__file__)
members['postprocessing/build_info.py'] = recycle_evidence.build_info_dependency()
members['reports/summary.json'] = out / 'summary.json'
members['reports/tables.md'] = out / 'tables.md'
hashes = {n: sha(p) for n, p in members.items()}
archive = out / 'evidence.tar.gz'
with tarfile.open(archive, 'w:gz') as tar:
    for name, p in sorted(members.items()):
        tar.add(p, arcname=name, recursive=False)
with tarfile.open(archive, 'r:gz') as tar:
    assert set(tar.getnames()) == set(hashes)
    for name, h in hashes.items():
        assert hashlib.sha256(tar.extractfile(name).read()).hexdigest() == h
verification = dict(performance_accepted=False, functional_verified=True, screen_limits_met=result['screen_limits_met'], all_members_reread=True, nested_inputs_and_verifier_verified=True, portable_raw_recalculation_verified=True, preflight_archive_dependency_sha256=meta['preflight_source_archive_sha256'], archive_sha256=sha(archive), archive_bytes=archive.stat().st_size, members_sha256=hashes)
dump(out / 'verification.json', verification)
print(json.dumps(dict(out=str(out), config=result['config'], performance_accepted=False, screen_limits_met=result['screen_limits_met'], peak_sampled_rss_mib=result['peak_sampled_rss_bytes'] / 1048576, portable_raw_recalculation_verified=True, archive_sha256=sha(archive)), indent=2))
