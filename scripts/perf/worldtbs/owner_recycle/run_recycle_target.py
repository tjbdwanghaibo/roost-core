"""One frozen three-epoch target diagnostic; invoke offline inside serial.py."""
import os, pathlib, json, hashlib, subprocess, tarfile, importlib.util, argparse, secrets, time, platform, sys
if not __debug__ or sys.flags.optimize:
    raise RuntimeError('optimized Python is unsupported for evidence runners')
p = argparse.ArgumentParser(description=__doc__)
p.add_argument('--repo', type=pathlib.Path, default=pathlib.Path(__file__).resolve().parents[4])
p.add_argument('--expected-branch', default='feat/worldtbs-skill')
p.add_argument('--preflight', type=pathlib.Path, required=True)
p.add_argument('--out', type=pathlib.Path, required=True)
p.add_argument('--profile', choices=['A', 'B'], required=True)
p.add_argument('--scope', choices=['session', 'fixture'], required=True)
args = p.parse_args()
repo = args.repo.resolve()
pre = args.preflight.resolve()
out = args.out.resolve()
project = pre / 'consumer'

def load(p):
    return json.loads(p.read_text())

def sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()

def dump(p, v):
    p.write_text(json.dumps(v, indent=2, sort_keys=True) + '\n')
assert not out.exists() and (not out.is_relative_to(repo)) and (not out.is_relative_to(pre))
assert subprocess.check_output(['git', 'branch', '--show-current'], cwd=repo, text=True).strip() == args.expected_branch
assert os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI', '').startswith('mongodb://127.0.0.1:28179/')
meta = load(pre / 'metadata.json')
assert meta['source_and_binary_verified'] and (not meta['performance_accepted']) and meta['control_memory_candidates']
assert sha(pre / 'recycle-race.test') == meta['binary_sha256']
required = {p + '_' + s for p in ['a', 'b'] for s in ['session', 'fixture']}
rows = load(pre / 'results.json')
assert {r['label'] for r in rows} == required
for row in rows:
    assert row['functional_preflight_passed'] and row['independently_verified'] and (not row['performance_accepted'])
    proof = load(pre / row['label'] / 'independent-check.json')
    assert proof['functional_verified'] and proof['separate_authorization_probes'] and (not proof['critical_path_sampling']) and (proof['forced_gc_delta'] == 0)
verifier = pre / 'verifier'
verifier_hashes = load(pre / 'verifier.sha256.json')
assert verifier_hashes == meta['verifier_sha256'] and all((sha(verifier / n) == h for n, h in verifier_hashes.items()))
spec = importlib.util.spec_from_file_location('frozen_recycle_check', verifier / 'recycle_check.py')
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)
helper_spec = importlib.util.spec_from_file_location('frozen_recycle_evidence', verifier / 'recycle_evidence.py')
evidence = importlib.util.module_from_spec(helper_spec)
helper_spec.loader.exec_module(evidence)
evidence.require_unoptimized()
source, generated = evidence.verify_seal(pre, meta, sorted(required))
seen = {'executors': set(), 'battles': set()}
for row in rows:
    proof = load(pre / row['label'] / 'independent-check.json')
    recomputed = checker.evaluate(pre / row['label'])
    evidence.require(proof == recomputed, 'preflight proof differs from frozen raw evidence')
    evidence.validate_case_identity(row, proof, row['label'])
    checker.legacy.register_identities(seen, proof['identities'])
roots = ['gameplay', 'framework', 'infra', 'internal', 'wiring', 'modules/worldtbs', 'modules/worldtbs_owner', 'modules/skillbook', 'scripts/testdata/worldtbs-owner', 'scripts/perf/worldtbs/owner', 'scripts/perf/worldtbs/owner_open', 'scripts/perf/worldtbs/owner_longrun', 'scripts/perf/worldtbs/owner_recycle']
tags = 'worldtbsownerperf,worldtbsownerlongrun,worldtbsownerrecycle,worldtbsmemorycandidate'
assert meta['build_tags'] == tags
env = os.environ.copy()
env.update(GOPROXY='off', GOSUMDB='off', GOTOOLCHAIN='local', GOWORK='off', GOFLAGS='-p=1', GOMAXPROCS='2', GOGC='100', GOMEMLIMIT='off', ROOST_WORLDTBS_REAL='1', PYTHONDONTWRITEBYTECODE='1')

def verify_inputs():
    current, current_gen = evidence.local_inputs(repo, project, roots, tags, env)
    evidence.require(current == source and current_gen == generated, 'frozen source/consumer changed')
    evidence.require(all((sha(verifier / n) == h for n, h in verifier_hashes.items())), 'frozen verifier changed')
race_info = subprocess.check_output(['go', 'version', '-m', str(pre / 'recycle-race.test')], cwd=project, env=env, text=True)
evidence.compare_build_info(race_info, load(pre / 'build-info.json'), pre / 'recycle-race.test')
race_settings = dict((line.strip().removeprefix('build\t').split('=', 1) for line in race_info.splitlines() if line.strip().startswith('build\t') and '=' in line))
evidence.require(set(race_settings['-tags'].strip('"').split(',')) == set(tags.split(',')) and race_settings.get('-race') == 'true', 'preflight binary tags/race mismatch')
verify_inputs()
out.mkdir(parents=True)
binary = out / 'recycle-perf.test'
with (out / 'build.log').open('w') as log:
    for command in [['go', 'test', '-mod=readonly', '-tags=' + tags, '-c', '-o', str(binary), './game/handler'], ['go', 'vet', '-mod=readonly', '-tags=' + tags, './game/handler']]:
        subprocess.run(command, cwd=project, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
info = subprocess.check_output(['go', 'version', '-m', str(binary)], cwd=project, env=env, text=True)
dump(out / 'build-info.json', info)
settings = dict((line.strip().removeprefix('build\t').split('=', 1) for line in info.splitlines() if line.strip().startswith('build\t') and '=' in line))
assert set(settings['-tags'].strip('"').split(',')) == set(tags.split(',')) and settings.get('-race') != 'true'
verify_inputs()
runid = secrets.token_hex(4)
cfg = dict(profile=args.profile, scope=args.scope, stage='target', cycles=3)
plan = checker.plan_for(cfg)
metadata = dict(protocol=checker.PROTOCOL, purpose='repeated-close target diagnostic, not formal AB acceptance', performance_accepted=False, config=cfg, plan=plan, run_id=runid, build_tags=tags, control_memory_candidates=True, gomaxprocs=2, gogc=100, gomemlimit='off', platform=platform.platform(), git_head=subprocess.check_output(['git', 'rev-parse', 'HEAD'], cwd=repo, text=True).strip(), binary_sha256=sha(binary), preflight_metadata_sha256=sha(pre / 'metadata.json'), preflight_source_archive_sha256=sha(pre / 'source-inputs.tar.gz'), preflight_race_binary_sha256=meta['binary_sha256'], preflight_sealed_files_sha256=meta['sealed_files_sha256'], verifier_sha256=verifier_hashes, source_and_binary_verified=False, started_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'))
dump(out / 'metadata.json', metadata)
dump(out / 'sources.sha256.json', source)
dump(out / 'generated.sha256.json', generated)
with tarfile.open(out / 'source-inputs.tar.gz', 'w:gz') as tar:
    for n in source:
        tar.add(repo / n, arcname='repo/' + n)
    for n in generated:
        tar.add(project / n, arcname='consumer/' + n)
    for n in verifier_hashes:
        tar.add(verifier / n, arcname='verifier/' + n)
    tar.add(__file__, arcname='runner/run_recycle_target.py')
    tar.add(pre / 'metadata.json', arcname='preflight/metadata.json')
    tar.add(pre / 'results.json', arcname='preflight/results.json')
    for row in rows:
        tar.add(pre / row['label'] / 'independent-check.json', arcname='preflight/' + row['label'] + '/independent-check.json')
case = out / 'target'
case.mkdir()
case_env = env.copy()
case_env.update(ROOST_WORLDTBS_DB='roost_worldtbs_it_' + runid + '_recycle', ROOST_WORLDTBS_WAL=str(case), ROOST_WORLDTBS_RECYCLE_CONFIG=json.dumps(cfg))
print('begin', cfg, plan, flush=True)
started = time.time()
with (case / 'process.log').open('w') as log:
    subprocess.run([str(binary), '-test.run=^TestWorldtbsOwnerRepeatedClose$', '-test.v', '-test.count=1', '-test.parallel=1', '-test.timeout=1200s'], cwd=project, env=case_env, stdout=log, stderr=subprocess.STDOUT, timeout=1230, check=True)
result = checker.evaluate(case)
assert result['config'] == cfg and result['functional_verified'] and result['separate_authorization_probes'] and (not result['critical_path_sampling'])
result['process_seconds'] = time.time() - started
dump(out / 'summary.json', result)
verify_inputs()
evidence.verify_seal(pre, meta, sorted(required))
assert sha(binary) == metadata['binary_sha256']
metadata['source_and_binary_verified'] = True
metadata['completed_at'] = time.strftime('%Y-%m-%dT%H:%M:%S%z')
dump(out / 'metadata.json', metadata)
print(json.dumps(dict(out=str(out), config=cfg, performance_accepted=False, screen_limits_met=result['screen_limits_met'], peak_sampled_rss_mib=result['peak_sampled_rss_bytes'] / 1048576, violations=result['violations'], recovery=result['recovery'], final_fixture_recovery=result['final_fixture_recovery'], warmup_checkpoints=result['warmup_checkpoints'])), flush=True)
