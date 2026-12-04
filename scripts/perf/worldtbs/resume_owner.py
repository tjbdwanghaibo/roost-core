#!/usr/bin/env python3
"""Resume an interrupted owner matrix without changing its frozen runner or binary.
Run only under the existing project serial lock. The previous directory is read-only.
A new evidence root records which complete process results precede the interruption.
"""
import argparse
import ast
import hashlib
import json
import os
import pathlib
import secrets
import shutil
import subprocess
import time

import validate_owner as validator


def digest(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def dump(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def frozen_functions(runner, namespace):
    # Reuse only the two named function definitions from our byte-verified runner;
    # never execute main(), recompile the Go executable, or modify workload code.
    tree = ast.parse(runner.read_text(), filename=str(runner))
    main = next(node for node in tree.body if isinstance(node, ast.FunctionDef) and node.name == 'main')
    nodes = [node for node in main.body if isinstance(node, ast.FunctionDef) and node.name in {'input_hashes', 'execute'}]
    validator.require({node.name for node in nodes} == {'input_hashes', 'execute'}, 'unsupported frozen runner')
    module = ast.Module(body=nodes, type_ignores=[])
    exec(compile(module, str(runner), 'exec'), namespace)
    return namespace['input_hashes'], namespace['execute']


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--previous', type=pathlib.Path, required=True)
    parser.add_argument('--project', type=pathlib.Path, required=True)
    parser.add_argument('--out', type=pathlib.Path, required=True)
    args = parser.parse_args()
    previous, project, out = args.previous.resolve(), args.project.resolve(), args.out.resolve()
    repo = pathlib.Path(__file__).resolve().parents[3]
    validator.require(previous.is_dir() and not (previous / 'summary.json').exists(), 'previous matrix is not interrupted')
    validator.require(not out.exists(), 'new output directory required')
    validator.require(os.environ.get('ROOST_DATAENGINE_IT_MONGO_URI', '').startswith('mongodb://127.0.0.1:28179/'), 'explicit isolated Mongo required')
    metadata = validator.load(previous / 'metadata.json')
    source = validator.load(previous / 'sources.sha256.json')
    generated = validator.load(previous / 'generated.sha256.json')
    validator.validate_binary_inventory(metadata)
    runner = repo / 'scripts/perf/worldtbs/owner/run.py'
    validator.require(digest(runner) == source[str(runner.relative_to(repo))], 'frozen runner has changed')
    for name, expected in metadata['binaries'].items():
        validator.require(digest(previous / name) == expected, 'binary changed: ' + name)
    env = os.environ.copy()
    env.update(GOPROXY='off', GOSUMDB='off', GOTOOLCHAIN='local', GOWORK='off', GOMAXPROCS='2', GOFLAGS='-p=1', GOGC='100', GOMEMLIMIT='off', ROOST_WORLDTBS_REAL='1')
    run_id = secrets.token_hex(4)
    namespace = dict(json=json, pathlib=pathlib, subprocess=subprocess, time=time, digest=digest, quantiles=validator.quantiles,
                     repo=repo, project=project, out=out, env=env, run_id=run_id)
    input_hashes, execute = frozen_functions(runner, namespace)
    module = json.loads(subprocess.check_output(['go', 'list', '-m', '-json', 'github.com/tjbdwanghaibo/roost-core'], cwd=project, env=env, text=True))
    validator.require(pathlib.Path(module['Replace']['Dir']).resolve() == repo, 'consumer points at wrong worktree')
    validator.require(input_hashes() == (source, generated), 'source/generated/embedded inputs changed across interruption')
    validator.require(subprocess.check_output(['git', '-C', str(repo), 'rev-parse', 'HEAD'], text=True).strip() == metadata['git_head'], 'HEAD changed across interruption')
    tag = validator.owner_id_tag(previous)
    cases = []
    for mode, shapes in [('steady', validator.STEADY), ('lifecycle', validator.LIFECYCLE)]:
        for case, (battles, units, states) in enumerate(shapes):
            for repeat in range(3):
                config = dict(mode=mode, battles=battles, units_per_battle=units, states_per_owner=states,
                              warmup_rounds=20, minimum_measured_rounds=100, minimum_measured_seconds=10, smoke=False)
                cases.append((f'{mode[0]}c{case}r{repeat}', config))
    retained = {}
    seen = {name: set() for name in ['authority_hashes', 'executors', 'battles']}
    for label, cfg in cases:
        summary_path = previous / label / 'summary.json'
        if summary_path.exists():
            summary = validator.load(summary_path)
            validator.require(summary['label'] == label and summary['config'] == cfg, 'wrong retained case: ' + label)
            _, _, proof = validator.validate_case(previous, summary, False, tag)
            validator.register_case_identity(seen, proof)
            retained[label] = summary
    # A complete summary is necessary but not sufficient: verify the original
    # immutable source archive before retaining any evidence.
    import tarfile
    with tarfile.open(previous / 'source-inputs.tar.gz', 'r:gz') as archive:
        expected = {'repo/' + n: d for n, d in source.items()}
        expected.update({'consumer/' + n: d for n, d in generated.items()})
        validator.require(set(archive.getnames()) == set(expected), 'archive inventory changed')
        for name, expected_hash in expected.items():
            validator.require(hashlib.sha256(archive.extractfile(name).read()).hexdigest() == expected_hash, 'archive input changed: ' + name)
    out.mkdir()
    for name in ['metadata.json', 'sources.sha256.json', 'generated.sha256.json', 'build-input-check.json', 'build.log', 'source-inputs.tar.gz', 'owner-race.test', 'owner-perf.test']:
        shutil.copy2(previous / name, out / name)
    recovery = dict(previous=str(previous), resumed_run_id=run_id, resumed_at=time.strftime('%Y-%m-%dT%H:%M:%S%z'),
                    reason='Desktop restart stopped Mongo and matrix; only fully verified processes retained',
                    retained_labels=list(retained), rerun_labels=[label for label, _ in cases if label not in retained],
                    incomplete_labels=[label for label, _ in cases if (previous / label).exists() and label not in retained],
                    preflight_source_and_binary_verified=True, final_source_and_binary_verified=False,
                    runner_sha256=digest(runner), recovery_runner_sha256=digest(pathlib.Path(__file__)), retained_files={})
    for label in retained:
        # WAL is not needed to verify a finished process. Keep full raw timings,
        # authority snapshots, process log and summary; original WAL is untouched.
        for name in ['summary.json', 'process.log', 'perf/baseline.json', 'perf/authority.json']:
            target = out / label / name
            target.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(previous / label / name, target)
            recovery['retained_files'][f'{label}/{name}'] = digest(target)
    dump(out / 'recovery.json', recovery)
    print(json.dumps({'retained': len(retained), 'remaining': len(cases) - len(retained), 'incomplete': recovery['incomplete_labels'], 'out': str(out)}), flush=True)
    race, binary = out / 'owner-race.test', out / 'owner-perf.test'
    checkenv = env.copy()
    checkenv.update(ROOST_WORLDTBS_DB=f'roost_worldtbs_it_{run_id}_boundary', ROOST_WORLDTBS_WAL=str(out / 'boundary'))
    with (out / 'boundary.log').open('w') as log:
        subprocess.run([str(race), '-test.run=^(TestWorldtbsOwnerFullStatusAdmissionBoundary|TestOwnerPerfWorkloadSchedule)$', '-test.v', '-test.count=1', '-test.parallel=1', '-test.timeout=120s'], cwd=project, env=checkenv, stdout=log, stderr=subprocess.STDOUT, timeout=140, check=True)
    text = (out / 'boundary.log').read_text()
    validator.require('--- PASS: TestOwnerPerfWorkloadSchedule' in text and '--- PASS: TestWorldtbsOwnerFullStatusAdmissionBoundary' in text and '--- SKIP:' not in text, 'post-restart admission check failed')
    smokes = []
    for mode, states_list in [('steady', [0, 8, 16]), ('lifecycle', [8, 16])]:
        for states in states_list:
            smokes.append(execute(f'sm_{mode[0]}{states}', dict(mode=mode, battles=2, units_per_battle=4, states_per_owner=states,
                                  warmup_rounds=2, minimum_measured_rounds=10, minimum_measured_seconds=0, smoke=True), race))
    summaries = []
    for label, cfg in cases:
        summaries.append(retained[label] if label in retained else execute(label, cfg, binary))
    validator.require(input_hashes() == (source, generated), 'inputs changed during resumed measurement')
    for name, expected in metadata['binaries'].items():
        validator.require(digest(out / name) == expected, 'binary changed during resumed measurement')
    recovery['final_source_and_binary_verified'] = True
    recovery['completed_at'] = time.strftime('%Y-%m-%dT%H:%M:%S%z')
    dump(out / 'recovery.json', recovery)
    dump(out / 'summary.json', dict(runs=summaries, smokes=smokes, repetitions=3, smoke_only=False,
                                  source_and_binary_verified=True, performance_accepted=False, recovered=True))
    verification = validator.validate(out)
    dump(out / 'independent-verification.json', verification)
    print(json.dumps(verification), flush=True)


if __name__ == '__main__':
    main()
