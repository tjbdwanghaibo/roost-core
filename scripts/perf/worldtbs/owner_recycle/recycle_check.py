"""Independent repeated-close evidence checks; never formal AB acceptance."""
import os, pathlib, json, hashlib, importlib.util
# Frozen bundles must carry their exact evaluator dependency.
path = pathlib.Path(__file__).with_name('owner_open_check.py')
if not path.is_file():
    project_directory = pathlib.Path(__file__).resolve().parent
    if project_directory.name == 'owner_recycle' and project_directory.parent.name == 'worldtbs':
        path = project_directory.parent / 'owner_open/check.py'
    else:
        raise ValueError('missing frozen owner_open_check.py dependency')
    if not path.is_file():
        raise ValueError('missing project owner_open/check.py dependency')
spec = importlib.util.spec_from_file_location('recycle_legacy_checks', path)
legacy = importlib.util.module_from_spec(spec)
spec.loader.exec_module(legacy)
require, load, quantiles = (legacy.require, legacy.load, legacy.quantiles)
PROTOCOL = 'worldtbs.owner.repeated-close.v1'

class RequiredPhases(dict):

    def __missing__(self, key):
        raise ValueError('missing required lifecycle boundary: ' + repr(key))
UNIT = dict(zip('ID Zone Epoch Round HP Shield Power Faction City Actions Counter DamageType Armor MagicResistance Penetration CriticalChanceBP CriticalMultiplierBP MaxHP VampBP ReflectBP EffectsState'.split(), 'id zone epoch round hp shield power faction city actions counter damage_type armor magic_resistance penetration critical_chance_bp critical_multiplier_bp max_hp vamp_bp reflect_bp effects_state'.split()))

def unit_wire(value):
    require(not set(value) - set(UNIT), 'unknown request unit fields')
    return {wire: value.get(key, '' if key == 'EffectsState' else False if key == 'City' else 0) for key, wire in UNIT.items()}

def go_json(value):
    return json.dumps(value, ensure_ascii=False, separators=(',', ':')).replace('&', '\\u0026').replace('<', '\\u003c').replace('>', '\\u003e').replace('\u2028', '\\u2028').replace('\u2029', '\\u2029').encode()

def plan_for(cfg):
    require(set(cfg) == {'profile', 'scope', 'stage', 'cycles'} and cfg['cycles'] == 3 and (cfg['scope'] in ['session', 'fixture']) and (cfg['stage'] in ['smoke', 'target']), 'invalid recycle configuration')
    shape = legacy.shape_for(dict(profile=cfg['profile'], mode='lifecycle', stage='target', repeat=0))
    rounds = 180 * shape['rate_numerator_per_battle'] // shape['rate_denominator_per_battle']
    cool = 30
    if cfg['stage'] == 'smoke':
        rounds = 7
        cool = 2
        shape['seconds'] = 0
    close = 20 + rounds
    while close % 18 != 9:
        close += 1
    return dict(shape=shape, main_rounds=rounds, disposal_tail_rounds=close - 20 - rounds, close_round=close, cooldown_seconds=cool)

def workload(data, plan, epoch, label, first, rounds):
    shape = plan['shape']
    battles = shape['battles']
    units = shape['units_per_battle']
    states = shape['states_per_owner']
    duration = rounds * shape['rate_denominator_per_battle'] * 10 ** 9 // shape['rate_numerator_per_battle']
    require(data['protocol'] == PROTOCOL and (data['epoch'], data['label'], data['first_round'], data['planned_per_battle'], data['duration_ns']) == (epoch, label, first, rounds, duration), 'workload identity/shape drift')
    require(not data['errors'], 'execution errors')
    samples = data['requests']
    require(len(samples) == rounds * battles, 'truncated request plan')
    e2e = []
    step = []
    commits = []
    phases = {}
    last = [-1] * battles
    settled = duration + data['stop_to_settled_ns']
    flushed = duration + data['stop_to_flushed_ns']
    for index, s in enumerate(samples):
        ordinal, battle = divmod(index, battles)
        planned = ordinal * shape['rate_denominator_per_battle'] * 10 ** 9 // shape['rate_numerator_per_battle']
        require((s['index'], s['ordinal'], s['battle'], s['planned_ns']) == (index, ordinal + 1, battle, planned), 'wrong absolute arrival plan')
        require(s['status'] == 'completed' and (not s.get('error')), 'rejected/missing/failed planned execution')
        e = s['execution']
        require(planned <= s['offered_ns'] < duration and s['offered_ns'] <= s['dequeued_ns'] <= e['step_start_ns'] <= e['step_end_ns'] <= e['verified_ns'] <= settled, 'wrong execution clocks')
        require(last[battle] <= e['step_start_ns'], 'battle executed concurrently')
        last[battle] = e['verified_ns']
        number = first + ordinal
        phase, active, applied, expired = legacy.expected_phase('lifecycle', states, number)
        require((e['round'], e['phase'], e['active_states_per_owner'], e['applied'], e['expired']) == (number, phase, active, applied * units, expired * units), 'lifecycle/round counts changed')
        ct = e['owner_commit_ns']
        service = e['step_end_ns'] - e['step_start_ns']
        elapsed = e['step_end_ns'] - planned
        require(len(ct) == units and all((type(x) == int and x >= 0 for x in ct)) and (sum(ct) <= service), 'invalid commit samples')
        e2e.append(elapsed)
        step.append(service)
        commits.extend(ct)
        part = phases.setdefault(phase, dict(e2e=[], step=[], commits=[], active_states_per_owner=active))
        part['e2e'].append(elapsed)
        part['step'].append(service)
        part['commits'].extend(ct)
    require(duration <= settled <= flushed and 0 <= data['flush_call_ns'] <= flushed - settled, 'wrong drain/flush clocks')
    wal = data['wal_samples']
    stats = legacy.observation_stats(wal, duration, 20000000, 'wal', data['wal_capture_count'], flushed)
    require(data['wal_capture_count'] <= data['wal_capacity'], 'unbounded WAL observations')
    require(all((x[k] == 0 for x in wal for k in ['projection_failures', 'fatal_projection_conflicts', 'admission_rejected'])), 'projection failure')
    require(wal[-1]['wal_unacked'] == 0, 'final WAL backlog')
    return dict(planned=len(samples), completed=len(samples), busy=0, late=0, e2e=quantiles(e2e), step=quantiles(step), owner_commit=quantiles(commits), phases={k: dict(active_states_per_owner=v['active_states_per_owner'], e2e=quantiles(v['e2e']), step=quantiles(v['step']), owner_commit=quantiles(v['commits'])) for k, v in phases.items()}, peak_sampled_wal_unacked=max((x['wal_unacked'] for x in wal)), wal_observation=stats, stop_to_settled_ms=data['stop_to_settled_ns'] / 1000000.0, stop_to_flushed_ms=data['stop_to_flushed_ns'] / 1000000.0)

def authority(initial, final, requests, previous, plan, epoch, identities):
    keys = {str(x) for x in range(100001, 100065)}
    require(set(initial) == set(final) == keys, 'owner set changed')
    close = plan['close_round']
    units = plan['shape']['units_per_battle']
    groups = {}
    fullids = set()
    for key, row in final.items():
        value = json.loads(row['state_v1'])
        before = json.loads(initial[key]['state_v1'])
        u = value['unit']
        uid = u['id']
        fullids.add(str(uid))
        require(set(u) == set(UNIT.values()), 'authority codec fields incomplete')
        require(uid == int(key) * 1024 + 14 and before['unit']['id'] == uid, 'wrong complete owner identity')
        require(value['v'] == 1 and value['initialized'] and (value['bootstrap_key'] == 'perf.unit.' + key), 'wrong owner initialization')
        require(value['unit']['round'] == close and value['unit']['hp'] > 0 and (not json.loads(u['effects_state']).get('buffs', {}).get('active', [])), 'invalid close boundary/active effects retained')
        require(value['worldtbs_charge'] == 1000000 - epoch * ((close + 1) // 2) and before['worldtbs_charge'] == value['worldtbs_charge'] + (close + 1) // 2, 'wrong cumulative fee/reopen refund')
        require(value['generation'] == before['generation'] == epoch and value['executor'] == before['executor'], 'generation/executor drift within encounter')
        require(row['revision'] == initial[key]['revision'] + close, 'wrong commit/revision count')
        require(before['last_commit'] == dict(key=dict(battle_id='', round=0, unit_id=0), digest='', expected_revision=0, revision=0), 'Claim did not clear last receipt')
        if previous is not None:
            prior = json.loads(previous[key]['state_v1'])
            expected = dict(prior, generation=epoch, executor=before['executor'], last_commit=before['last_commit'])
            require(before == expected and prior['executor'] != before['executor'] and (initial[key]['revision'] == previous[key]['revision'] + 1), 'reopen did not use exact prior authority plus Claim')
        else:
            require(initial[key]['revision'] == 3, 'unexpected first Bootstrap/Claim DAO revision')
        req = requests[str(uid)]
        commit = req['Commit']
        receipt = value['last_commit']
        rkey = receipt['key']
        require(req['Generation'] == epoch and req['Executor'] == value['executor'] and (req['ExpectedRevision'] == row['revision'] - 1), 'last real request fencing/revision drift')
        require(unit_wire(commit['Outcome']['Unit']) == u, 'request Outcome differs from persisted full Unit')
        require(commit['Before']['ID'] == uid and commit['Before']['Round'] == close - 1 and (commit['ChargeBefore'] == value['worldtbs_charge'] + 1) and (commit['ChargeAfter'] == value['worldtbs_charge']), 'last real charge/Before differs')
        require(receipt == dict(key=dict(battle_id=commit['BattleID'], round=close, unit_id=uid), digest=hashlib.sha256(go_json(req)).hexdigest(), expected_revision=req['ExpectedRevision'], revision=row['revision']), 'last receipt/digest not bound to exact request')
        require(len(commit['BattleID']) > 0, 'missing battle identity')
        group = (int(key) - 100001) // units
        pair = (value['executor'], rkey['battle_id'])
        require(group not in groups or groups[group] == pair, 'split battle identity')
        groups[group] = pair
    require(set(requests) == fullids and len(groups) == plan['shape']['battles'], 'incomplete request identities')
    legacy.register_identities(identities, list(groups.values()))
    return [list(pair) for pair in groups.values()]

def resource_window(samples, start, end, label, required=False):
    require(end >= start, 'reversed resource window ' + label)
    inner = [s for s in samples if start <= s['at_ns'] < end]
    before = [s for s in samples if s['at_ns'] <= start]
    after = [s for s in samples if s['at_ns'] >= end]
    require(before and after, 'resource window not bracketed: ' + label)
    if required:
        require(inner, 'no resource observation during ' + label)
    points = [before[-1], *inner, after[0]]
    slots = (end - start + 10 ** 9 - 1) // 10 ** 9
    seen = {(s['at_ns'] - start) // 10 ** 9 for s in inner}
    return dict(label=label, sample_count=len(inner), duration_ns=end - start, first_ns=None if not inner else inner[0]['at_ns'], last_ns=None if not inner else inner[-1]['at_ns'], bracket_before_ns=before[-1]['at_ns'], bracket_after_ns=after[0]['at_ns'], max_bracketed_gap_ms=max((b['at_ns'] - a['at_ns'] for a, b in zip(points, points[1:])), default=0) / 1000000.0, nominal_slots_without_observation=slots - len(seen), coverage='interior samples with boundary brackets' if inner else 'brackets only; no interior sample')

def bind_workload_phases(raw, keyed, epoch, label):
    origin = raw['load_origin_ns']
    end = origin + raw['duration_ns']
    require(origin == keyed[epoch, label + '_load_start']['at_ns'] and end == keyed[epoch, label + '_load_stop']['at_ns'], 'workload/resource start/stop binding drift')
    require(keyed[epoch, label + '_settled']['at_ns'] == end + raw['stop_to_settled_ns'] and keyed[epoch, label + '_flushed']['at_ns'] == end + raw['stop_to_flushed_ns'], 'workload/resource settle/flush binding drift')

def evaluate(folder, loader=load):
    data = loader(folder / 'recycle-observations.json')
    cfg = data['config']
    plan = plan_for(cfg)
    require(data['protocol'] == PROTOCOL and data['plan'] == plan and data['execution_ok'] and (not data['performance_accepted']), 'protocol/plan/execution drift')
    require(data['control_memory_candidates'] and data['race'] == (cfg['stage'] == 'smoke') and (not data['observation_errors']), 'wrong constructor/instrumentation')
    critical_sampling = data.get('critical_path_sampling', True)
    if not critical_sampling:
        require(data['gomaxprocs'] == 2 and data['sampling_period_ns'] == 10 ** 9 and (data['forced_collection_requested'] is False), 'wrong resource runtime/settings')
    if cfg['stage'] == 'target':
        require(not critical_sampling, 'synchronous observer overhead remains in target critical path')
    log = (folder / 'process.log').read_text()
    require('--- PASS: TestWorldtbsOwnerRepeatedClose ' in log and '--- FAIL:' not in log and ('--- SKIP:' not in log), 'test did not actually pass')
    samples = data['samples']
    require(3 <= len(samples) == data['capture_count'] <= data['capacity'], 'resource capture truncated')
    require([s['sequence'] for s in samples] == list(range(len(samples))), 'lost resource observation')
    require(all((s['rss_bytes'] > 0 for s in samples)), 'missing RSS')
    for field in ['at_ns', 'gc_cycles', 'forced_gc_cycles', 'total_alloc', 'mallocs', 'frees', 'gc_pause_total_ns']:
        require(all((a[field] <= b[field] for a, b in zip(samples, samples[1:]))), 'nonmonotonic resource ' + field)
    require(samples[-1]['forced_gc_cycles'] == samples[0]['forced_gc_cycles'], 'forced GC used')
    phase = data['phases']
    require(phase, 'no lifecycle phases')
    require(all((a['at_ns'] <= b['at_ns'] for a, b in zip(phase, phase[1:]))), 'phase clock order')
    keyed = RequiredPhases({(p['epoch'], p['name']): p for p in phase})
    require(len(keyed) == len(phase), 'duplicate lifecycle phase')
    require(phase[0]['name'] == 'process_baseline' and samples[0]['at_ns'] <= phase[0]['at_ns'] and (samples[-1]['at_ns'] >= phase[-1]['at_ns']), 'whole process not observed')
    want = [(0, 'process_baseline')]
    if cfg['scope'] == 'session':
        want.append((0, 'fixture_ready'))
    identities = {'executors': set(), 'battles': set()}
    previous = None
    results = []
    allpairs = []
    recovery = []
    separate_auth = True
    coverage = []
    coverage_warnings = []
    peak = max((s['rss_bytes'] for s in samples))
    violations = []
    if peak > 400 * 1048576:
        violations.append(f'whole-process sampled RSS {peak} exceeds 400MiB')
    for epoch in range(1, 4):
        if cfg['scope'] == 'fixture':
            want.append((epoch, 'fixture_ready'))
        want.extend(((epoch, name) for name in ['owners_claimed', 'warmup_complete', 'main_load_start', 'main_load_stop', 'main_settled', 'main_flushed']))
        if plan['disposal_tail_rounds']:
            want.extend(((epoch, 'disposal_tail_' + name) for name in ['load_start', 'load_stop', 'settled', 'flushed']))
        want.extend(((epoch, name) for name in ['disposal_tail_done', 'authority_verified', 'sessions_closed']))
        if cfg['scope'] == 'fixture':
            want.append((epoch, 'fixture_closed'))
        released = 'session_scope_released' if cfg['scope'] == 'session' else 'fixture_scope_released'
        want.extend([(epoch, released), (epoch, 'natural_cooldown_finished')])
        cycle = folder / f'epoch-{epoch}'
        checks = loader(cycle / 'checks.json')
        require(checks['protocol'] == PROTOCOL and checks['epoch'] == epoch and (checks['pid'] == data['pid']) and checks['control_memory_candidates'], 'epoch not in same typed process')
        require(checks['close_round'] == plan['close_round'] and checks['owners'] == checks['paid_pending_discarded'] == 64 and (checks['stale_generation_rejected'] == (0 if epoch == 1 else 64)), 'missing disposal/generation checks')
        require(checks['claim_and_authority_verified'] and checks['closed_roots_empty'] and checks['close_no_refund_or_commit'], 'missing business/close checks')
        separate_auth = separate_auth and checks.get('separate_authorization_probes', False)
        if checks.get('separate_authorization_probes', False):
            require(checks.get('stale_executor_rejected') == (0 if epoch == 1 else 64), 'missing separate executor fence check')
        if cfg['stage'] == 'target':
            require(separate_auth, 'old combined authorization probe does not isolate generation fencing')
        initial = loader(cycle / 'initial.json')
        final = loader(cycle / 'authority.json')
        requests = loader(cycle / 'last-requests.json')
        allpairs.extend(authority(initial, final, requests, previous, plan, epoch, identities))
        previous = final
        main = loader(cycle / 'main.json')
        result = workload(main, plan, epoch, 'main', 21, plan['main_rounds'])
        result['epoch'] = epoch
        bind_workload_phases(main, keyed, epoch, 'main')
        windows = [('main', keyed[epoch, 'main_load_start']['at_ns'], keyed[epoch, 'main_load_stop']['at_ns'], True), ('main_settle_flush', keyed[epoch, 'main_load_stop']['at_ns'], keyed[epoch, 'main_flushed']['at_ns'], False)]
        if plan['disposal_tail_rounds']:
            tail = loader(cycle / 'disposal_tail.json')
            result['disposal_tail'] = workload(tail, plan, epoch, 'disposal_tail', 21 + plan['main_rounds'], plan['disposal_tail_rounds'])
            bind_workload_phases(tail, keyed, epoch, 'disposal_tail')
            windows.extend([('disposal_tail', keyed[epoch, 'disposal_tail_load_start']['at_ns'], keyed[epoch, 'disposal_tail_load_stop']['at_ns'], True), ('tail_settle_flush', keyed[epoch, 'disposal_tail_load_stop']['at_ns'], keyed[epoch, 'disposal_tail_flushed']['at_ns'], False)])
        if cfg['stage'] == 'target':
            require(set(result['phases']) == {'lifecycle_grant', 'lifecycle_live', 'lifecycle_expire_empty'}, 'target omitted a lifecycle phase')
            result['config'] = dict(profile=cfg['profile'], mode='lifecycle', stage='target', repeat=epoch - 1)
            result['peak_sampled_rss_bytes'] = peak
            result['violations'] = legacy.judge(result, rss_policy='memory400')
            violations.extend(('epoch ' + str(epoch) + ': ' + x for x in result['violations']))
        release = keyed[epoch, released]['at_ns']
        end = keyed[epoch, 'natural_cooldown_finished']['at_ns']
        require(end - release >= plan['cooldown_seconds'] * 10 ** 9, 'truncated natural cooldown')
        windows.extend([('closing', keyed[epoch, 'authority_verified']['at_ns'], release, False), ('released_cooldown', release, end, True)])
        for label, start, finish, required in windows:
            window = resource_window(samples, start, finish, f'epoch-{epoch}/' + label, required)
            coverage.append(window)
            if required and window['nominal_slots_without_observation']:
                coverage_warnings.append(dict(window=window['label'], nominal_slots_without_observation=window['nominal_slots_without_observation'], max_bracketed_gap_ms=window['max_bracketed_gap_ms']))
        cool = [s for s in samples if release <= s['at_ns'] <= end]
        require(len(cool) >= 2, 'missing released-scope samples')
        gc = cool[-1]['gc_cycles'] - cool[0]['gc_cycles']
        recovery.append(dict(epoch=epoch, natural_gc_delta=gc, heap_alloc_first=cool[0]['heap_alloc'], heap_alloc_last=cool[-1]['heap_alloc'], heap_objects_last=cool[-1]['heap_objects'], rss_first=cool[0]['rss_bytes'], rss_last=cool[-1]['rss_bytes'], goroutines_last=cool[-1]['goroutines'], assessment='natural collection observed; finite recurrence only, not proof of no leak' if gc else 'insufficient natural GC for retained-heap comparison'))
        results.append(result)
    if cfg['scope'] == 'session':
        want.extend([(0, 'fixture_closed'), (0, 'fixture_scope_released'), (0, 'natural_cooldown_finished')])
        require(keyed[0, 'natural_cooldown_finished']['at_ns'] - keyed[0, 'fixture_scope_released']['at_ns'] >= plan['cooldown_seconds'] * 10 ** 9, 'final fixture cooldown truncated')
    require([(p['epoch'], p['name']) for p in phase] == want, 'missing/extra/reordered lifecycle boundary')
    for p in phase:
        expected = 0 if p['name'] == 'fixture_ready' else -1 if p['name'] in ['process_baseline', 'fixture_scope_released', 'natural_cooldown_finished'] else 64
        require(p['entities'] == expected, 'wrong entity population at ' + p['name'])
    final_release = keyed[0 if cfg['scope'] == 'session' else 3, 'fixture_scope_released']['at_ns']
    final_end = keyed[0 if cfg['scope'] == 'session' else 3, 'natural_cooldown_finished']['at_ns']
    coverage.append(resource_window(samples, final_release, final_end, 'final_fixture_cooldown', True))
    final_cool = [s for s in samples if final_release <= s['at_ns'] <= final_end]
    require(len(final_cool) >= 2, 'missing internal final fixture-cooldown observations')
    final_recovery = dict(natural_gc_delta=final_cool[-1]['gc_cycles'] - final_cool[0]['gc_cycles'], heap_alloc_first=final_cool[0]['heap_alloc'], heap_alloc_last=final_cool[-1]['heap_alloc'], rss_first=final_cool[0]['rss_bytes'], rss_last=final_cool[-1]['rss_bytes'], goroutines_last=final_cool[-1]['goroutines'])
    checkpoints = []
    for epoch in range(1, 4):
        marker = keyed[epoch, 'warmup_complete']['at_ns']
        main_start = keyed[epoch, 'main_load_start']['at_ns']
        points = [s for s in samples if marker <= s['at_ns'] < main_start]
        require(points, 'missing resource checkpoint between warmup and main')
        point = points[0]
        previous_release = keyed[epoch - 1, 'session_scope_released' if cfg['scope'] == 'session' else 'fixture_scope_released']['at_ns'] if epoch > 1 else None
        prior = next((s for s in samples if previous_release is not None and s['at_ns'] >= previous_release), None)
        checkpoints.append(dict(epoch=epoch, heap_alloc=point['heap_alloc'], heap_objects=point['heap_objects'], rss_bytes=point['rss_bytes'], goroutines=point['goroutines'], natural_gc_since_previous_release=None if prior is None else point['gc_cycles'] - prior['gc_cycles']))
    return dict(protocol=PROTOCOL, config=cfg, plan=plan, pid=data['pid'], functional_verified=True, performance_accepted=False, separate_authorization_probes=separate_auth, critical_path_sampling=critical_sampling, final_fixture_recovery=final_recovery, warmup_checkpoints=checkpoints, screen_limits_met=not violations if cfg['stage'] == 'target' else None, violations=violations, peak_sampled_rss_bytes=peak, natural_gc_delta=samples[-1]['gc_cycles'] - samples[0]['gc_cycles'], forced_gc_delta=0, cycles=results, recovery=recovery, identities=allpairs, resource_coverage=coverage, resource_coverage_warnings=coverage_warnings, resource_policy='sampled maxima under the existing 1s schedule; missing slots and gaps reported, no unagreed maximum-gap tolerance; not a continuous peak guarantee', resource_capture_count=len(samples), resource_max_gap_ms=max((b['at_ns'] - a['at_ns'] for a, b in zip(samples, samples[1:]))) / 1000000.0)
