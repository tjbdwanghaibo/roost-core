#!/usr/bin/env python3
"""Prepare a frozen old-package overlay; never run Go, update fixtures or take a lock.

The caller runs the emitted producer command inside the project's existing
single test lock. Ordinary regression tests read committed JSON only.
"""
import argparse
import hashlib
import json
import os
from pathlib import Path
import shlex
import subprocess

ROOT = Path(__file__).resolve().parents[3]
PREFIX = 'gameplay/worldtbs/'
BASE = '7f46b197'


def git(*args):
    return subprocess.check_output(['git', *args], cwd=ROOT)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--workdir', type=Path, required=True, help='new scratch directory')
    args = parser.parse_args()
    work = args.workdir.resolve()
    if args.workdir.exists() or args.workdir.is_symlink():
        parser.error('--workdir must not exist; retain old evidence and use a new directory')
    producer = Path(__file__).with_name('producer_test.go.txt')
    if not producer.is_file():
        parser.error('missing frozen producer_test.go.txt')
    commit = git('rev-parse', BASE + '^{commit}').decode().strip()
    host = git('rev-parse', 'HEAD').decode().strip()
    # A partial overlay is not an old-version oracle if shared production
    # dependencies or the module graph drift. Refuse instead of changing goldens.
    changed = git('diff', '--name-only', commit, '--', '*.go', 'go.mod', 'go.sum').decode().splitlines()
    unsupported = [p for p in changed if p in ('go.mod', 'go.sum') or (not p.startswith(PREFIX) and not p.endswith('_test.go'))]
    if unsupported:
        parser.error('shared production dependencies differ from the producer commit: ' + ', '.join(unsupported))
    untracked = git('ls-files', '--others', '--exclude-standard', '-z', '--', '*.go').split(b'\0')
    unsupported_new = [os.fsdecode(p) for p in untracked if p and not os.fsdecode(p).startswith(PREFIX)
                       and not os.fsdecode(p).endswith('_test.go')]
    if unsupported_new:
        parser.error('untracked production Go source outside the overlay: ' + ', '.join(unsupported_new))
    names = [os.fsdecode(p) for p in git('ls-tree', '-rz', '--name-only', commit, '--', PREFIX).split(b'\0')
             if p and os.fsdecode(p).endswith('.go')]
    if not names:
        parser.error('producer commit has no WorldTBS Go source')
    current = {p.relative_to(ROOT).as_posix() for p in (ROOT / PREFIX).rglob('*.go') if p.is_file()}
    current.update(os.fsdecode(p) for p in git('ls-files', '-z', '--', PREFIX).split(b'\0')
                   if p and os.fsdecode(p).endswith('.go'))
    snapshot = {name: git('show', commit + ':' + name) for name in sorted(names)}
    producer_bytes = producer.read_bytes()
    work.mkdir(parents=True, exist_ok=False)
    replace, hashes = {}, {}
    for name, data in snapshot.items():
        dest = work / 'baseline' / name
        dest.parent.mkdir(parents=True, exist_ok=True)
        with dest.open('xb') as f:
            f.write(data)
        replace[str(ROOT / name)] = str(dest)
        hashes[name] = digest(data)
    removed = sorted(current - set(names))
    for name in removed:
        replace[str(ROOT / name)] = ''
    source = work / 'producer_test.go'
    with source.open('xb') as f:
        f.write(producer_bytes)
    virtual = ROOT / PREFIX / 'zz_effects_boundary_producer_test.go'
    if virtual.exists() or str(virtual) in replace:
        raise RuntimeError('producer virtual filename collision')
    replace[str(virtual)] = str(source)
    overlay = work / 'overlay.json'
    with overlay.open('x') as f:
        json.dump({'Replace': replace}, f, indent=2, sort_keys=True)
        f.write('\n')
    provenance = {
        'schema': 'worldtbs.effects.boundary.producer.v1',
        'producer_commit': commit, 'overlay_host_commit': host,
        'baseline_go_sha256': hashes, 'removed_candidate_go': removed,
        'shared_production_dependencies_unchanged': True,
        'go_mod_sha256': digest((ROOT / 'go.mod').read_bytes()),
        'go_sum_sha256': digest((ROOT / 'go.sum').read_bytes()),
        'producer_source_sha256': digest(producer_bytes),
        'prepare_source_sha256': digest(Path(__file__).read_bytes()),
        'overlay_sha256': digest(overlay.read_bytes()),
        'scope': 'Entire WorldTBS Go subtree from the producer commit, including its original tests. Shared production dependencies are unchanged. Only the producer test is added.',
    }
    with (work / 'provenance.json').open('x') as f:
        json.dump(provenance, f, indent=2, sort_keys=True)
        f.write('\n')
    argv = ['env', 'GOWORK=off', 'GOPROXY=off', 'GOSUMDB=off', 'GOTOOLCHAIN=local',
            'EFFECTS_BOUNDARY_GOLDEN_OUT=' + str(work / 'golden.json'),
            'EFFECTS_BOUNDARY_PRODUCER_COMMIT=' + commit,
            'go', 'test', '-p=1', '-parallel=1', '-count=1', '-json', '-overlay', str(overlay),
            './gameplay/worldtbs', '-run', '^TestProduceEffectsBoundaryGolden$']
    print(json.dumps({'prepared': True, 'producer_commit': commit, 'old_go_files': len(snapshot),
                      'removed_candidate_files': len(removed), 'workdir': str(work),
                      'command_requires_caller_serial_lock': shlex.join(argv)}, ensure_ascii=False))


if __name__ == '__main__':
    main()
