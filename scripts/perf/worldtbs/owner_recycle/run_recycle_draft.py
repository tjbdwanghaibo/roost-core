import os, pathlib, hashlib, json, subprocess, shutil, tarfile, time, secrets, argparse, importlib.util, sys
if not __debug__ or sys.flags.optimize:
    raise RuntimeError('optimized Python is unsupported for evidence runners')
parser = argparse.ArgumentParser(description='Repeated-close functional/race preflight; not performance acceptance.')
parser.add_argument('--repo', type=pathlib.Path, default=pathlib.Path(__file__).resolve().parents[4])
parser.add_argument('--expected-branch', default='feat/worldtbs-skill')
parser.add_argument('--base-project', type=pathlib.Path, required=True)
parser.add_argument('--base-manifest', type=pathlib.Path, required=True)
parser.add_argument('--out', type=pathlib.Path, required=True)
args = parser.parse_args()
repo = args.repo.resolve()
base = args.base_project.resolve()
out = args.out.resolve()
assert not out.exists() and not out.is_relative_to(base) and not out.is_relative_to(repo)
assert subprocess.check_output(['git', 'branch', '--show-current'], cwd=repo, text=True).strip() == args.expected_branch
assert os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI', '').startswith('mongodb://127.0.0.1:28179/')

def sha(p):
    return hashlib.sha256(p.read_bytes()).hexdigest()

def dump(p, v):
    p.write_text(json.dumps(v, indent=2, sort_keys=True) + '\n')

def load(p):
    return json.loads(p.read_text())
base_manifest = load(args.base_manifest)
assert all((sha(base / n) == h for n, h in base_manifest.items()))
out.mkdir(parents=True)
project = out / 'consumer'
shutil.copytree(base, project)
for folder in ['owner', 'owner_open', 'owner_longrun']:
    for source in (repo / 'scripts/perf/worldtbs' / folder).glob('*_test.go'):
        shutil.copy2(source, project / 'game/handler' / source.name)
draft = pathlib.Path(__file__).resolve().parent
helper_spec = importlib.util.spec_from_file_location('recycle_evidence', draft / 'recycle_evidence.py')
evidence = importlib.util.module_from_spec(helper_spec)
helper_spec.loader.exec_module(evidence)
evidence.require_unoptimized()
for source in draft.glob('*_test.go'):
    shutil.copy2(source, project / 'game/handler' / source.name)
env = os.environ.copy()
env.update(GOPROXY='off', GOSUMDB='off', GOTOOLCHAIN='local', GOWORK='off', GOFLAGS='-p=1', GOMAXPROCS='2', GOGC='100', GOMEMLIMIT='off', ROOST_WORLDTBS_REAL='1', PYTHONDONTWRITEBYTECODE='1')
module = json.loads(subprocess.check_output(['go', 'list', '-m', '-json', 'github.com/tjbdwanghaibo/roost-core'], cwd=project, env=env, text=True))
assert pathlib.Path(module['Replace']['Dir']).resolve() == repo.resolve()
tags = 'worldtbsownerperf,worldtbsownerlongrun,worldtbsownerrecycle,worldtbsmemorycandidate'
roots = ['gameplay', 'framework', 'infra', 'internal', 'wiring', 'modules/worldtbs', 'modules/worldtbs_owner', 'modules/skillbook', 'scripts/testdata/worldtbs-owner', 'scripts/perf/worldtbs/owner', 'scripts/perf/worldtbs/owner_open', 'scripts/perf/worldtbs/owner_longrun', 'scripts/perf/worldtbs/owner_recycle']

def inputs():
    for p in (repo / 'scripts/testdata/worldtbs-owner').glob('*_test.go'):
        assert sha(p) == sha(project / 'game/handler' / p.name)
    return evidence.local_inputs(repo, project, roots, tags, env)
source, generated = inputs()
dump(out / 'sources.sha256.json', source)
dump(out / 'generated.sha256.json', generated)
verifier = out / 'verifier'
verifier.mkdir()
for source_file in draft.glob('recycle_*.py'):
    shutil.copy2(source_file, verifier / source_file.name)
shutil.copy2(repo / 'scripts/perf/worldtbs/owner_open/check.py', verifier / 'owner_open_check.py')
shutil.copy2(repo / 'scripts/perf/worldtbs/build_info.py', verifier / 'build_info.py')
verifier_hashes = {p.name: sha(p) for p in verifier.glob('*.py')}
dump(out / 'verifier.sha256.json', verifier_hashes)
spec = importlib.util.spec_from_file_location('frozen_recycle_check', verifier / 'recycle_check.py')
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)
with tarfile.open(out / 'source-inputs.tar.gz', 'w:gz') as tar:
    for n in source:
        tar.add(repo / n, arcname='repo/' + n)
    for n in generated:
        tar.add(project / n, arcname='consumer/' + n)
    tar.add(__file__, arcname='runner/run_recycle_draft.py')
    for name in verifier_hashes:
        tar.add(verifier / name, arcname='verifier/' + name)
runid = secrets.token_hex(4)
metadata = dict(purpose='repeated-close functional/race preflight, not performance acceptance', performance_accepted=False, control_memory_candidates=True, build_tags=tags, run_id=runid, source_and_binary_verified=False)
dump(out / 'metadata.json', metadata)
binary = out / 'recycle-race.test'
with (out / 'build.log').open('w') as log:
    for command in [['go', 'test', '-mod=readonly', '-tags=' + tags, '-race', '-c', '-o', str(binary), './game/handler'], ['go', 'vet', '-mod=readonly', '-tags=' + tags, './game/handler']]:
        subprocess.run(command, cwd=project, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
info = subprocess.check_output(['go', 'version', '-m', str(binary)], cwd=project, env=env, text=True)
dump(out / 'build-info.json', info)
settings = dict((line.strip().removeprefix('build\t').split('=', 1) for line in info.splitlines() if line.strip().startswith('build\t') and '=' in line))
assert set(settings['-tags'].strip('"').split(',')) == set(tags.split(',')) and settings['-race'] == 'true'
metadata['binary_sha256'] = sha(binary)
dump(out / 'metadata.json', metadata)
assert inputs() == (source, generated)
with (out / 'plan-test.log').open('w') as log:
    subprocess.run([str(binary), '-test.run=^TestOwnerRecyclePlan$', '-test.v', '-test.count=1', '-test.timeout=30s'], cwd=project, env=env, stdout=log, stderr=subprocess.STDOUT, check=True)
assert '--- PASS: TestOwnerRecyclePlan ' in (out / 'plan-test.log').read_text()
results = []
for profile in ['A', 'B']:
    for scope in ['session', 'fixture']:
        label = profile.lower() + '_' + scope
        folder = out / label
        folder.mkdir()
        cfg = dict(profile=profile, scope=scope, stage='smoke', cycles=3)
        case_env = env.copy()
        case_env.update(ROOST_WORLDTBS_DB='roost_worldtbs_it_' + runid + '_' + label, ROOST_WORLDTBS_WAL=str(folder), ROOST_WORLDTBS_RECYCLE_CONFIG=json.dumps(cfg))
        print('begin', label, cfg, flush=True)
        started = time.time()
        with (folder / 'process.log').open('w') as log:
            subprocess.run([str(binary), '-test.run=^TestWorldtbsOwnerRepeatedClose$', '-test.v', '-test.count=1', '-test.parallel=1', '-test.timeout=420s'], cwd=project, env=case_env, stdout=log, stderr=subprocess.STDOUT, timeout=450, check=True)
        log = (folder / 'process.log').read_text()
        assert '--- PASS: TestWorldtbsOwnerRepeatedClose ' in log and '--- SKIP:' not in log
        obs = load(folder / 'recycle-observations.json')
        assert obs['execution_ok'] and obs['config'] == cfg and obs['control_memory_candidates'] and obs['race'] and (not obs['performance_accepted']) and (not obs['observation_errors'])
        assert len(obs['samples']) == obs['capture_count'] and [x['sequence'] for x in obs['samples']] == list(range(obs['capture_count']))
        assert obs['samples'][-1]['forced_gc_cycles'] == obs['samples'][0]['forced_gc_cycles']
        for epoch in range(1, 4):
            directory = folder / f'epoch-{epoch}'
            checks = load(directory / 'checks.json')
            assert checks['pid'] == obs['pid'] and checks['paid_pending_discarded'] == 64 and (checks['close_round'] == 27) and (checks['stale_generation_rejected'] == (0 if epoch == 1 else 64)) and checks['closed_roots_empty'] and checks['close_no_refund_or_commit']
            main = load(directory / 'main.json')
            assert not main['errors'] and len(main['requests']) == 7 * obs['plan']['shape']['battles'] and all((x['status'] == 'completed' for x in main['requests']))
            rows = load(directory / 'authority.json')
            assert len(rows) == 64
        independent = checker.evaluate(folder)
        assert independent['functional_verified'] and independent['separate_authorization_probes'] and (not independent['critical_path_sampling'])
        dump(folder / 'independent-check.json', independent)
        result = dict(label=label, config=cfg, pid=obs['pid'], functional_preflight_passed=True, independently_verified=True, performance_accepted=False, seconds=time.time() - started, peak_sampled_rss_bytes=max((x['rss_bytes'] for x in obs['samples'])))
        results.append(result)
        dump(out / 'results.json', results)
        print('end', label, result, flush=True)
assert inputs() == (source, generated) and sha(binary) == metadata['binary_sha256']
assert all((sha(verifier / name) == h for name, h in verifier_hashes.items()))
metadata['verifier_sha256'] = verifier_hashes
metadata['sealed_files_sha256'] = evidence.seal_files(out, [r['label'] for r in results])
evidence.verify_seal(out, metadata, [r['label'] for r in results])
metadata['input_scope'] = 'local dependency compile and embed files for race and non-race, plus production snapshot; external toolchain/module-cache bytes not archived'
metadata['source_and_binary_verified'] = True
metadata['completed_at'] = time.strftime('%Y-%m-%dT%H:%M:%S%z')
dump(out / 'metadata.json', metadata)
print(json.dumps(dict(out=str(out), functional_preflight_passed=True, performance_accepted=False, source_and_binary_verified=True)), flush=True)
