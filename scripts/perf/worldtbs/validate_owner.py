#!/usr/bin/env python3
"""Validate a complete split owner baseline without trusting its summary flags.
Run under the existing serial lock, after run.py has exited successfully.
"""
import argparse
import hashlib
import json
import math
import pathlib
import re
import tarfile

STEADY = [(1, 2, 0), (1, 16, 8), (1, 64, 16), (4, 16, 8), (4, 64, 16), (16, 16, 8), (16, 64, 16), (1, 256, 16)]
LIFECYCLE = [(1, 16, 8), (1, 64, 16), (4, 16, 8), (4, 64, 16)]
ZERO_STATS = ['WALUnacked', 'FatalProjectionConflicts', 'ProjectionFailures', 'AdmissionRejected']


def require(condition, message):
    if not condition:
        raise ValueError(message)


def load(path):
    return json.loads(path.read_text())


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def quantiles(ns):
    values = sorted(ns)
    require(values and all(isinstance(v, int) and v >= 0 for v in values), 'invalid latency samples')
    def q(p):
        return values[max(0, math.ceil(len(values) * p) - 1)] / 1e6
    return {'n': len(values), 'p50_ms': q(.5), 'p95_ms': q(.95), 'p99_ms': q(.99) if len(values) >= 100 else None, 'max_ms': q(1)}


def phase_for(mode, states, round_number):
    if mode == 'steady':
        require(states == 0 or round_number < 1026, 'steady crossed expiry')
        return 'steady_filled', states
    if round_number % 9 == 0:
        return 'lifecycle_expire_empty', 0
    if round_number % 9 == 1:
        return 'lifecycle_grant', states
    return 'lifecycle_live', states


def validate_binary_inventory(metadata):
    require(set(metadata['binaries']) == {'owner-race.test', 'owner-perf.test'}, 'missing required binary fingerprints')


def validate_smoke_inventory(results):
    shapes = {'sm_s0': ('steady', 0), 'sm_s8': ('steady', 8), 'sm_s16': ('steady', 16), 'sm_l8': ('lifecycle', 8), 'sm_l16': ('lifecycle', 16)}
    require(len(results) == 5 and {r['label'] for r in results} == set(shapes), 'missing race smoke')
    for result in results:
        mode, states = shapes[result['label']]
        expected = dict(mode=mode, battles=2, units_per_battle=4, states_per_owner=states, warmup_rounds=2, minimum_measured_rounds=10, minimum_measured_seconds=0, smoke=True)
        require(result['config'] == expected, 'mislabeled smoke configuration')


def owner_id_tag(root):
    with tarfile.open(root / 'source-inputs.tar.gz', 'r:gz') as archive:
        entity = archive.extractfile('consumer/game/entities/world_tbs_owner/entity.go').read().decode()
        layout = archive.extractfile('repo/framework/entity/idgen.go').read().decode()
        categories = archive.extractfile('repo/framework/entity/category_order.go').read().decode()
    kind = re.search(r'const EntityKindWorldTbsOwner entity.EntityKind\s*=\s*(\d+)', entity)
    require(kind is not None and 'category=entity.EntityCategoryWorld' in entity, 'unrecognized owner registration')
    require(re.search(r'EntityCategoryBits\s*=\s*2\b', layout) and re.search(r'EntityKindBits\s*=\s*8\b', layout), 'unrecognized entity ID layout')
    require(re.search(r'EntityCategoryRemote EntityCategory\s*=\s*1\b', categories) and re.search(r'EntityCategoryWorld\s+EntityCategory\s*=\s*EntityCategoryRemote\s*\+\s*1\b', categories), 'unrecognized World category')
    value = int(kind.group(1));require(1 <= value <= 255, 'invalid owner kind')
    return value * 4 + 2


def validate_row_identity(unique, full_id, seen, tag):
    require(full_id == (int(unique) << 10) | tag and full_id not in seen, 'authority unique/entity ID mismatch or duplicate')
    seen.add(full_id)


def register_case_identity(seen, proof):
    for name in ['authority_hashes', 'executors', 'battles']:
        require(not seen[name].intersection(proof[name]), 'reused process evidence: ' + name)
        seen[name].update(proof[name])


def validate_case(root, summary, smoke, owner_tag=None):
    if owner_tag is None:
        owner_tag = owner_id_tag(root)
    label = summary['label']
    folder = root / label
    raw = load(folder / 'perf/baseline.json')
    cfg = raw['config']
    require(cfg == summary['config'] and cfg['smoke'] is smoke and raw['race'] is smoke, label + ': config/build kind')
    require(raw['gomaxprocs'] == 2 and raw['full_mongo_equality'] and not raw['open_loop'] and not raw['performance_accepted'], label + ': claims')
    require(all(raw['final_projection_stats'][key] == 0 for key in ZERO_STATS), label + ': final storage failures')
    require(summary['final_projection_stats'] == raw['final_projection_stats'], label + ': summary storage stats')
    log = (folder / 'process.log').read_text()
    require('--- PASS: TestWorldtbsOwnerCommitBaseline' in log and '--- FAIL:' not in log and '--- SKIP:' not in log, label + ': did not actually pass')
    waves, battles, units, states = raw['measured_waves'], cfg['battles'], cfg['units_per_battle'], cfg['states_per_owner']
    samples = raw['samples']
    require(waves >= cfg['minimum_measured_rounds'] and raw['measured_loop_ns'] >= cfg['minimum_measured_seconds'] * 1e9, label + ': measurement too short')
    require(len(samples) == waves * battles == raw['measured_rounds'], label + ': missing samples')
    require(len(samples) * units == raw['measured_owner_commits'] == summary['owner_commits'], label + ': commit count')
    require(raw['retained_latency_payload_bytes'] == len(samples) * units * 8 and raw['retained_sample_count'] == len(samples), label + ': retained sampling payload')
    grouped = {}
    commits = []
    residual = []
    for index, sample in enumerate(samples):
        wave, battle = divmod(index, battles)
        require((sample['wave'], sample['battle'], sample['round']) == (wave + 1, battle, cfg['warmup_rounds'] + wave + 1), label + ': duplicate/missing wave or battle')
        phase, active = phase_for(cfg['mode'], states, sample['round'])
        require((sample['phase'], sample['active_states_per_owner']) == (phase, active), label + ': mislabeled state load')
        require(len(sample['owner_commit_ns']) == units and sum(sample['owner_commit_ns']) <= sample['step_ns'], label + ': timing decomposition')
        grouped.setdefault(phase, []).append(sample)
        commits.extend(sample['owner_commit_ns'])
        residual.append(sample['step_ns'] - sum(sample['owner_commit_ns']))
    require(summary['step'] == quantiles([s['step_ns'] for s in samples]), label + ': step quantiles')
    require(summary['owner_commit'] == quantiles(commits), label + ': commit quantiles')
    require(summary['step_minus_sequential_commit'] == quantiles(residual), label + ': residual quantiles')
    require(set(summary['phases']) == set(grouped), label + ': phase set')
    for phase, values in grouped.items():
        expected = {'step': quantiles([s['step_ns'] for s in values]), 'owner_commit': quantiles([n for s in values for n in s['owner_commit_ns']]), 'active_states_per_owner': values[0]['active_states_per_owner']}
        require(summary['phases'][phase] == expected, label + ': phase quantiles')
    expired = len(grouped.get('lifecycle_expire_empty', [])) * units * states
    applied = len(grouped.get('lifecycle_grant', [])) * units * states
    require((raw['expired_effects_measured'], raw['applied_effects_measured']) == (expired, applied), label + ': expiry/grant counts')
    require(cfg['mode'] == 'steady' or expired > 0 and applied > 0, label + ': no lifecycle observed')
    authority = folder / 'perf/authority.json'
    require(sha(authority) == raw['authority_file_sha256'] == summary['authority_file_sha256'], label + ': authority file hash')
    rows = load(authority)
    require(set(rows) == {str(100001 + i) for i in range(battles * units)}, label + ': authority roster')
    round_number = cfg['warmup_rounds'] + waves
    _, active = phase_for(cfg['mode'], states, round_number)
    identities = {}
    entity_ids = set()
    for key, row in rows.items():
        value = json.loads(row['state_v1'])
        unit, receipt = value['unit'], value['last_commit']
        validate_row_identity(key, unit['id'], entity_ids, owner_tag)
        require(value['initialized'] and value['v'] == 1 and value['generation'] > 0 and value['executor'], label + ': authority metadata')
        require(unit['round'] == round_number and value['worldtbs_charge'] == 1000000 - (round_number + 1) // 2, label + ': final round/charge')
        require(receipt['revision'] == row['revision'] == receipt['expected_revision'] + 1 and receipt['key']['round'] == round_number and receipt['key']['unit_id'] == unit['id'], label + ': final receipt identity/version')
        require(len(receipt['digest']) == 64 and len(bytes.fromhex(receipt['digest'])) == 32, label + ': receipt digest encoding')
        effects = json.loads(unit['effects_state']) if unit['effects_state'] else {}
        require(len(effects.get('buffs', {}).get('active', [])) == active, label + ': final state load')
        index = (int(key) - 100001) // units
        identity = (value['executor'], receipt['key']['battle_id'])
        require(all(identity) and identities.setdefault(index, identity) == identity, label + ': per-battle identity disagreement')
    require(len(set(identities.values())) == battles, label + ': shared identity across battles')
    require(raw['post_loop_flush_wait_ns'] / 1e6 == summary['post_loop_flush_wait_ms'], label + ': flush timing')
    require(raw['measured_loop_ns'] / 1e9 == summary['duration_seconds'] and summary['rounds_per_second'] == len(samples) / summary['duration_seconds'], label + ': throughput')
    require(max(m['rss_bytes'] for m in raw['memory']) == summary['sampled_rss_max_bytes'], label + ': RSS')
    require(summary['measured_rounds'] == len(samples), label + ': summary round count')
    require(summary['owner_commits_per_second'] == len(commits) / summary['duration_seconds'], label + ': summary commit throughput')
    for key in ['peak_unacked_at_wave_boundary', 'memory', 'retained_sample_count', 'retained_latency_payload_bytes', 'expired_effects_measured', 'applied_effects_measured']:
        require(summary[key] == raw[key], label + ': summary drift: ' + key)
    proof = {'authority_hashes': {raw['authority_file_sha256']}, 'executors': {value[0] for value in identities.values()}, 'battles': {value[1] for value in identities.values()}}
    return len(samples), len(commits), proof


def validate_recovery(root, top):
    path = root / 'recovery.json'
    if not top.get('recovered', False):
        require(not path.exists(), 'unlabelled recovery evidence')
        return
    require(path.is_file(), 'missing recovery evidence')
    recovery = load(path)
    require(recovery['preflight_source_and_binary_verified'] and recovery['final_source_and_binary_verified'], 'incomplete recovery input verification')
    require(recovery['previous'] and recovery['resumed_run_id'] and recovery['resumed_at'] and recovery['completed_at'], 'missing recovery origin or epoch')
    retained, rerun = set(recovery['retained_labels']), set(recovery['rerun_labels'])
    require(len(retained) == len(recovery['retained_labels']) and len(rerun) == len(recovery['rerun_labels']), 'duplicate recovery label')
    require(not retained.intersection(rerun) and retained.union(rerun) == {r['label'] for r in top['runs']}, 'recovery partition differs from matrix')
    require(set(recovery['incomplete_labels']).issubset(rerun), 'incomplete evidence retained as complete')
    expected = {f'{label}/{name}' for label in retained for name in ['summary.json', 'process.log', 'perf/baseline.json', 'perf/authority.json']}
    require(set(recovery['retained_files']) == expected, 'missing recovery file fingerprints')
    for name, digest in recovery['retained_files'].items():
        require(sha(root / name) == digest, 'retained recovery file changed: ' + name)
    source = load(root / 'sources.sha256.json')
    require(recovery['runner_sha256'] == source['scripts/perf/worldtbs/owner/run.py'], 'recovery used different runner')


def validate(root):
    top, metadata = load(root / 'summary.json'), load(root / 'metadata.json')
    require(not top['smoke_only'] and top['repetitions'] == 3 and top['source_and_binary_verified'] and not top['performance_accepted'], 'not a complete three-repetition matrix')
    require(metadata['suites'] == ['steady', 'lifecycle'] and not metadata['performance_accepted'], 'missing selected suite')
    validate_binary_inventory(metadata)
    validate_recovery(root, top)
    for name, digest in metadata['binaries'].items():
        require(sha(root / name) == digest, 'binary changed: ' + name)
    source, generated = load(root / 'sources.sha256.json'), load(root / 'generated.sha256.json')
    with tarfile.open(root / 'source-inputs.tar.gz', 'r:gz') as archive:
        expected = {'repo/' + name: value for name, value in source.items()}
        expected.update({'consumer/' + name: value for name, value in generated.items()})
        require(set(archive.getnames()) == set(expected), 'source archive inventory')
        for name, value in expected.items():
            member = archive.getmember(name)
            require(member.isfile(), 'unexpected non-file source archive member')
            require(hashlib.sha256(archive.extractfile(member).read()).hexdigest() == value, 'source archive mismatch: ' + name)
    build = load(root / 'build-input-check.json')
    require(build['source_set_unchanged'] and build['generated_set_unchanged'] and build['before_dependencies'] == build['after_dependencies'], 'build input drift')
    expected_runs = {f'{mode[0]}c{i}r{repeat}': (mode, *shape) for mode, shapes in [('steady', STEADY), ('lifecycle', LIFECYCLE)] for i, shape in enumerate(shapes) for repeat in range(3)}
    require(len(top['runs']) == 36 and {r['label'] for r in top['runs']} == set(expected_runs), 'missing/extra measured processes')
    tag = owner_id_tag(root)
    seen = {name: set() for name in ['authority_hashes', 'executors', 'battles']}
    totals = {'steady': {'processes': 0, 'rounds': 0, 'owner_commits': 0}, 'lifecycle': {'processes': 0, 'rounds': 0, 'owner_commits': 0}}
    for result in top['runs']:
        cfg = result['config']
        require((cfg['mode'], cfg['battles'], cfg['units_per_battle'], cfg['states_per_owner']) == expected_runs[result['label']], 'wrong matrix cell')
        require(cfg['warmup_rounds'] == 20 and cfg['minimum_measured_rounds'] == 100 and cfg['minimum_measured_seconds'] == 10, 'changed measurement target')
        rounds, commits, proof = validate_case(root, result, False, tag)
        register_case_identity(seen, proof)
        totals[cfg['mode']]['processes'] += 1
        totals[cfg['mode']]['rounds'] += rounds
        totals[cfg['mode']]['owner_commits'] += commits
    validate_smoke_inventory(top['smokes'])
    for result in top['smokes']:
        _, _, proof = validate_case(root, result, True, tag)
        register_case_identity(seen, proof)
    boundary = (root / 'boundary.log').read_text()
    require('--- PASS: TestWorldtbsOwnerFullStatusAdmissionBoundary' in boundary and '--- PASS: TestOwnerPerfWorkloadSchedule' in boundary and '--- SKIP:' not in boundary, 'admission regression not executed')
    return {'verified': True, 'groups': totals, 'race_smokes': 5, 'source_files': len(source), 'generated_inputs': len(generated), 'performance_accepted': False}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('root', type=pathlib.Path)
    args = parser.parse_args()
    print(json.dumps(validate(args.root), indent=2))


if __name__ == '__main__':
    main()
