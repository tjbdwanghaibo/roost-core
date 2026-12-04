#!/usr/bin/env python3
"""Archive a verified owner matrix and derive non-pooled per-process result tables.
Run under the existing serial lock. Never archive business WAL or Mongo data.
"""
import argparse
import hashlib
import json
import pathlib
import tarfile

import validate_owner as validator


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def dump(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')


def band(values, digits=2):
    if any(value is None for value in values):
        return '—'
    return f'{min(values):.{digits}f}–{max(values):.{digits}f}'


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--root', type=pathlib.Path, required=True)
    parser.add_argument('--out', type=pathlib.Path, required=True)
    parser.add_argument('--log', type=pathlib.Path, action='append', default=[])
    args = parser.parse_args()
    root, out = args.root.resolve(), args.out.resolve()
    validator.require(not out.exists(), 'archive output must be new')
    verification = validator.validate(root)
    top = validator.load(root / 'summary.json')
    metadata = validator.load(root / 'metadata.json')
    recovery = validator.load(root / 'recovery.json') if (root / 'recovery.json').exists() else None
    if recovery:
        validator.require(recovery['preflight_source_and_binary_verified'] and recovery['final_source_and_binary_verified'], 'incomplete recovery final checks')
        retained, rerun = set(recovery['retained_labels']), set(recovery['rerun_labels'])
        validator.require(not retained.intersection(rerun) and retained.union(rerun) == {r['label'] for r in top['runs']}, 'incomplete recovery lineage')
        expected = {f'{label}/{file}' for label in retained for file in ['summary.json', 'process.log', 'perf/baseline.json', 'perf/authority.json']}
        validator.require(set(recovery['retained_files']) == expected, 'missing retained evidence fingerprints')
        previous = pathlib.Path(recovery['previous'])
        actual_complete = {row['label'] for row in top['runs'] if (previous / row['label'] / 'summary.json').is_file()}
        validator.require(actual_complete == retained, 'retained partition differs from original completed-process inventory')
        actual_incomplete = {row['label'] for row in top['runs'] if (previous / row['label']).exists() and row['label'] not in actual_complete}
        validator.require(actual_incomplete == set(recovery['incomplete_labels']), 'interruption boundary differs from original evidence')
        for name in ['metadata.json', 'sources.sha256.json', 'generated.sha256.json', 'source-inputs.tar.gz', 'owner-race.test', 'owner-perf.test']:
            validator.require(sha(root / name) == sha(previous / name), 'recovery origin input mismatch: ' + name)
        for name, value in recovery['retained_files'].items():
            validator.require(sha(root / name) == value == sha(previous / name), 'retained evidence or original changed: ' + name)
        verification['recovery'] = dict(retained_processes=len(retained), rerun_processes=len(rerun), original_files_rechecked=True, incomplete_labels=sorted(actual_incomplete))
    rows = []
    for result in top['runs']:
        row = {key: result[key] for key in ['label', 'config', 'duration_seconds', 'process_seconds', 'step', 'owner_commit', 'step_minus_sequential_commit', 'measured_rounds', 'owner_commits', 'rounds_per_second', 'owner_commits_per_second', 'post_loop_flush_wait_ms', 'peak_unacked_at_wave_boundary', 'sampled_rss_max_bytes', 'phases', 'retained_latency_payload_bytes', 'final_projection_stats']}
        row['epoch'] = 'before_restart' if recovery and result['label'] in recovery['retained_labels'] else ('after_restart' if recovery else 'single_run')
        row['memory_checkpoints'] = [{key: item[key] for key in ['phase', 'wave', 'rss_bytes', 'heap_alloc', 'heap_inuse', 'total_alloc', 'heap_objects', 'gc_cycles', 'goroutines']} for item in result['memory'] if item['phase'] != 'running']
        rows.append(row)
    tables = ['# WorldTBS owner baseline: derived tables', '', 'Each range spans three separate process statistics, not pooled latency samples. Units: milliseconds unless stated otherwise. Lifecycle phases remain separate; fewer than 100 samples in a process means its p99 is not reported.', '']
    for mode, shapes in [('steady', validator.STEADY), ('lifecycle', validator.LIFECYCLE)]:
        tables += ['## ' + mode, '', '| Battles × units / states | Step n per process | Step p50 | Step p95 | Step p99 | Commit p99 | Rounds/s | Flush wait | Max sampled RSS MiB |', '|---|---:|---:|---:|---:|---:|---:|---:|---:|']
        for index, (battles, units, states) in enumerate(shapes):
            group = [row for row in rows if row['label'].startswith(f'{mode[0]}c{index}r')]
            validator.require(len(group) == 3, 'incomplete derived group')
            tables.append(f'| {battles} × {units} / {states} | ' + ' | '.join([band([r['step']['n'] for r in group], 0), band([r['step']['p50_ms'] for r in group]), band([r['step']['p95_ms'] for r in group]), band([r['step']['p99_ms'] for r in group]), band([r['owner_commit']['p99_ms'] for r in group]), band([r['rounds_per_second'] for r in group]), band([r['post_loop_flush_wait_ms'] for r in group]), band([r['sampled_rss_max_bytes'] / 1048576 for r in group])]) + ' |')
        tables.append('')
        if mode == 'lifecycle':
            tables += ['Mixed-cycle rows above describe the lifecycle workload only, never fixed full-state latency. Phase breakdown:', '', '| Battles × units / states | Phase | Active states | n per process | Step p50 | Step p95 | Step p99 |', '|---|---|---:|---:|---:|---:|---:|']
            for index, (battles, units, states) in enumerate(shapes):
                group = [row for row in rows if row['label'].startswith(f'lc{index}r')]
                for phase in ['lifecycle_grant', 'lifecycle_live', 'lifecycle_expire_empty']:
                    parts = [row['phases'][phase] for row in group]
                    tables.append(f'| {battles} × {units} / {states} | {phase} | {parts[0]["active_states_per_owner"]} | ' + ' | '.join([band([r['step']['n'] for r in parts], 0), band([r['step']['p50_ms'] for r in parts]), band([r['step']['p95_ms'] for r in parts]), band([r['step']['p99_ms'] for r in parts])]) + ' |')
            tables.append('')
    members = {}
    for name in ['metadata.json', 'sources.sha256.json', 'generated.sha256.json', 'build-input-check.json', 'build.log', 'source-inputs.tar.gz', 'owner-race.test', 'owner-perf.test', 'summary.json', 'boundary.log']:
        members[name] = root / name
    if recovery:
        members['recovery.json'] = root / 'recovery.json'
        previous = pathlib.Path(recovery['previous'])
        for label in recovery['incomplete_labels']:
            for path in (previous / label).rglob('*'):
                if path.is_file() and (path.name in ['process.log', 'baseline.json', 'authority.json', 'summary.json']):
                    members['interrupted/' + label + '/' + str(path.relative_to(previous / label))] = path
    for result in top['runs'] + top['smokes']:
        for name in ['summary.json', 'process.log', 'perf/baseline.json', 'perf/authority.json']:
            members[result['label'] + '/' + name] = root / result['label'] / name
    for path in (root / 'boundary').rglob('*.json'):
        members[str(path.relative_to(root))] = path
    for path in args.log:
        validator.require(path.is_file(), 'missing selected log')
        key = 'execution-logs/' + path.parent.name + '-' + path.name
        validator.require(key not in members, 'colliding log archive name')
        members[key] = path
    for name in ['validate_owner.py', 'validate_owner_test.py', 'resume_owner.py', 'archive_owner.py']:
        members['verification-tools/' + name] = pathlib.Path(__file__).parent / name
    out.mkdir(parents=True)
    dump(out / 'verification.json', verification)
    dump(out / 'results.json', dict(metadata=metadata, verification=verification, recovery=recovery, runs=rows, performance_accepted=False))
    (out / 'tables.md').write_text('\n'.join(tables) + '\n')
    for name in ['verification.json', 'results.json', 'tables.md']:
        members['derived/' + name] = out / name
    fingerprints = {name: sha(path) for name, path in sorted(members.items())}
    archive_path = out / 'evidence.tar.gz'
    with tarfile.open(archive_path, 'w:gz') as archive:
        for name, path in sorted(members.items()):
            archive.add(path, arcname=name)
    with tarfile.open(archive_path, 'r:gz') as archive:
        validator.require(set(archive.getnames()) == set(fingerprints), 'saved archive inventory mismatch')
        for name, expected in fingerprints.items():
            validator.require(hashlib.sha256(archive.extractfile(name).read()).hexdigest() == expected, 'saved archive content mismatch: ' + name)
    dump(out / 'manifest.json', dict(archive_sha256=sha(archive_path), archive_bytes=archive_path.stat().st_size, members=fingerprints,
                                    excluded=['business WAL', 'Mongo data'], performance_accepted=False))
    print(json.dumps(dict(out=str(out), archive_sha256=sha(archive_path), archive_bytes=archive_path.stat().st_size, verification=verification)), flush=True)


if __name__ == '__main__':
    main()
