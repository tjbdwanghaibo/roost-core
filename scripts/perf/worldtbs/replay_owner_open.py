#!/usr/bin/env python3
"""Replay a sealed A+B evidence archive without modifying it or patching globals.

The archive and every member are verified before the frozen evaluator is loaded.
The current verifier compares build provenance explicitly, ignoring only the
executable's display path. No performance load, database or private work path is
required. Invoke offline under the project's common validation lock.
"""
import argparse
import hashlib
import json
from pathlib import Path, PurePosixPath
import subprocess
import sys
import tarfile


def sha(path):
    digest = hashlib.sha256()
    with path.open('rb') as source:
        for chunk in iter(lambda: source.read(1048576), b''):
            digest.update(chunk)
    return digest.hexdigest()


def require(condition, message):
    if not condition:
        raise ValueError(message)


def main():
    if not __debug__ or sys.flags.optimize:
        raise RuntimeError('optimized Python is unsupported for evidence replay')
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--archive', type=Path, required=True, help='directory containing evidence.tar.gz and manifest.json')
    parser.add_argument('--out', type=Path, required=True, help='new directory for the extracted evidence and replay result')
    args = parser.parse_args()
    archive, out = args.archive.resolve(), args.out.resolve()
    require(not out.exists() and not out.is_relative_to(archive), 'new separate replay output required')
    manifest = json.loads((archive / 'manifest.json').read_text())
    require(sha(archive / 'evidence.tar.gz') == manifest['archive_sha256'], 'archive digest mismatch')
    require(sha(archive / 'verification.json') == manifest['members']['derived/verification.json'], 'saved verdict differs from its sealed copy')
    out.mkdir(parents=True)
    sealed = out / 'sealed'
    sealed.mkdir()
    with tarfile.open(archive / 'evidence.tar.gz', 'r:gz') as tar:
        members = tar.getmembers()
        names = [member.name for member in members]
        require(len(names) == len(set(names)) and set(names) == set(manifest['members']), 'archive inventory mismatch')
        for member in members:
            name = PurePosixPath(member.name)
            require(member.isfile() and not name.is_absolute() and '..' not in name.parts, 'unsafe archive member')
            data = tar.extractfile(member).read()
            require(hashlib.sha256(data).hexdigest() == manifest['members'][member.name], 'member digest mismatch: ' + member.name)
            target = sealed / str(name)
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
    source = json.loads((sealed / 'sources.sha256.json').read_text())
    name = 'scripts/perf/worldtbs/owner_open/check.py'
    with tarfile.open(sealed / 'source-inputs.tar.gz', 'r:gz') as tar:
        raw = tar.extractfile('repo/' + name).read()
    require(hashlib.sha256(raw).hexdigest() == source[name], 'frozen evaluator digest mismatch')
    evaluator = out / 'frozen_owner_open_check.py'
    evaluator.write_bytes(raw)
    verifier = Path(__file__).with_name('validate_owner_open.py')
    command = [sys.executable, str(verifier), str(sealed), '--evaluator', str(evaluator)]
    done = subprocess.run(command, text=True, capture_output=True)
    (out / 'replay.log').write_text(done.stdout + done.stderr)
    done.check_returncode()
    actual = json.loads(done.stdout)
    expected = json.loads((archive / 'verification.json').read_text())
    # Older evidence lacks the explicit false memory-mode field. All recorded
    # verdict fields still compare exactly; new fields must not select C3.
    require(all(actual.get(key) == value for key, value in expected.items()), 'historical verdict changed')
    if 'control_memory_candidates' not in expected:
        require(actual.get('control_memory_candidates') is False, 'legacy evidence reclassified as C3')
    result = dict(
        evidence_verified=True,
        archived_verdict_preserved=True,
        performance_accepted=actual['performance_accepted'],
        archive_sha256=manifest['archive_sha256'],
        evaluator_sha256=sha(evaluator),
        verifier_sha256=sha(verifier),
        build_info_helper_sha256=sha(verifier.with_name('build_info.py')),
        archive_members_verified=len(names),
        build_info_display_path_is_transport_only=True,
        verdict=actual,
    )
    (out / 'verification.json').write_text(json.dumps(result, indent=2, sort_keys=True) + '\n')
    print(json.dumps(result, indent=2))


if __name__ == '__main__':
    main()
