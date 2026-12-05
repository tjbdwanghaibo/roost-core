"""Offline, one match. analyze(client, server, ready) -> (flat_counts, samples).

Input is already parsed terminal bench JSON. No filesystem, clock, ACK, network,
VM or runner calls. Only the measured Linux clock origins may align events.

lockstep_frame_ledger_v1:
  server.Details.lockstep_ledger (or server.lockstep_ledger): schema, committed[],
    matches_created=1, seats=100, game_broadcast_depth=3.
  clients[].lockstep_ledger: schema, applied[], snapshots[], gaps[]; optional
    after_capture_end contains disjoint post-deadline lists, never matched.
  Both roles must positively attest overflow=false and dropped_records=0.
  committed/applied: {frame, ns, ops, sha256}; snapshots: {ns, frame} (installed);
  gaps: {ns, open, next} (assembler has/hasn't buffered a later frame).
  Each ns is relative to its own process origin. CaptureEndNS is inclusive.

Counts are observations, not inferred from ACKs, the highest frame, or a snapshot.
*_seats counts (authoritative frame, receiving player) obligations, not packets.
*_op_seats weights these by the authoritative number of input operations. Empty
frames still count as frames. 'equal' = unique ID + equal SHA-256 and ops;
'exact' additionally certifies every ID from 1 to this frame, once in order,
including the pre-window prefix. A known missing release has its own disposition;
a missing recorder or a capture ending before the cut is unknown, not a loss.
On partial evidence, *_proven_complete* are lower bounds; *_complete* totals
are None if unresolved frames/players could change the result. Other observed
seat counts must be read alongside unknown_frame_seats/unknown_op_seats.

Raw samples are lists of milliseconds. Pool lists across the intended rounds
and call summarize_samples, never average per-run percentiles. Count coverage
per series: absence of gap episodes does NOT imply a 0 ms gap. One sample in
player_longest_no_progress = one player-window. Other series have different
units of observation; don't pool them together. The snapshot itself is never
new frame progress; an actual later contiguous release after resume can be.
Neither a release's initial lane (a page can unblock a buffered live frame),
nor KCP/TCP packet loss is identified by this schema.
"""
from collections import Counter, defaultdict
import json
import re

from summarize import NS, quantiles

SCHEMA = 'lockstep_frame_ledger_v1'
N, LO, HI = 100, 2*NS, 10*NS
CLOCK_LIMIT_NS = 1_000_000  # maximum combined uncertainty from the registered measurement
ROSTER = range(1, N + 1)
SAMPLE_Q = {
    'assembler_gap': ('p99', 'max'),
    'progress_interval': ('p99', 'max'),
    'player_longest_no_progress': ('p99', 'max'),
    'commit_to_apply': ('p50', 'p95', 'p99', 'max'),
}
SAMPLE_KEYS = tuple(SAMPLE_Q)
AUTH_COUNTS = ('authority_frames', 'authority_empty_frames', 'authority_ops', 'expected_frame_seats',
               'expected_op_seats', 'boundary_near_cuts')
EVIDENCE_COUNTS = ('release_ledger_players', 'release_window_players', 'release_ended_before_window_players',
                   'unknown_frame_seats', 'unknown_op_seats', 'frames_complete_100', 'frames_failed',
                   'frames_unknown', 'frames_proven_complete_100', 'players_complete', 'players_proven_complete',
                   'players_failed', 'players_unknown')
CHECK_COUNTS = ('known_frame_seats', 'equal_frame_seats', 'equal_op_seats', 'exact_frame_seats',
                'exact_op_seats', 'missing_frame_seats', 'missing_op_seats', 'snapshot_skipped_frame_seats',
                'duplicate_frame_seats', 'duplicate_extra_releases', 'wrong_hash_frame_seats',
                'wrong_ops_frame_seats', 'out_of_order_frame_seats', 'prefix_failed_players',
                'prefix_missing_frame_seats', 'prefix_duplicate_frame_seats', 'prefix_wrong_content_frame_seats',
                'prefix_out_of_order_frame_seats', 'releases_without_commit', 'snapshot_installs', 'snapshot_rewinds',
                'noncausal_release_events_fullrun', 'noncausal_snapshot_events_fullrun',
                'commit_to_apply_negative_within_error', 'commit_to_apply_negative_anomalous')
PROGRESS_COUNTS = ('progress_players', 'players_with_progress', 'progress_releases_in_window', 'progress_instants')
GAP_COUNTS = ('gap_players', 'gap_partial_window_players', 'gap_episodes', 'gap_closed_in_window', 'gap_left_clipped', 'gap_right_clipped',
              'gap_unclosed_at_capture', 'gap_closed_by_snapshot')
ADDITIVE = AUTH_COUNTS + EVIDENCE_COUNTS + CHECK_COUNTS + PROGRESS_COUNTS + GAP_COUNTS


class Invalid(ValueError):
    pass


def raw_samples():
    return {name: [] for name in SAMPLE_KEYS}


def summarize_samples(samples):
    """Pool by extending lists, then use these empirical nearest ranks. Empty => None ms."""
    out = {}
    for name, ranks in SAMPLE_Q.items():
        q = quantiles(samples[name])
        out[name + '_samples'] = q['count']
        out.update({name + '_' + rank + '_ms': q[rank] for rank in ranks})
    return out


def uint(v, maximum=(1 << 63) - 1):
    return type(v) is int and 0 <= v <= maximum


def valid_hash(value):
    return isinstance(value, str) and re.fullmatch(r'[0-9a-f]{64}', value) is not None


def same(a, b):
    # Keep booleans, integers and floating-point values distinct in evidence.
    return json.dumps(a, sort_keys=True, allow_nan=False) == json.dumps(b, sort_keys=True, allow_nan=False)


def frame_clocks(client, server, ready):
    """Bounded Linux CLOCK_MONOTONIC in the same boot and time namespace only."""
    def positive_u64(x):
        return uint(x, (1 << 64) - 1) and x != 0

    c, s = (d.get('frame_clock') for d in (client, server))
    for a in (c, s):
        if (not isinstance(a, dict) or a.get('schema') != 'linux_frame_clock_v1' or
                not positive_u64(a.get('origin_ns')) or not positive_u64(a.get('uncertainty_ns')) or
                not valid_hash(a.get('boot_id')) or not isinstance(a.get('time_namespace'), str) or
                not re.fullmatch(r'[1-9][0-9]*:[1-9][0-9]*', a['time_namespace'])):
            raise Invalid('missing/invalid frame_clock')
    if any(c[k] != s[k] for k in ('time_namespace', 'boot_id')):
        raise Invalid('frame_clock time_namespace/boot_id mismatch')
    r, e = (ready.get(k) for k in ('started_monotonic_ns', 'monotonic_uncertainty_ns'))
    if (not positive_u64(r) or not positive_u64(e) or c['uncertainty_ns']+e > CLOCK_LIMIT_NS or
            abs(r-c['origin_ns']) > e+c['uncertainty_ns']):
        raise Invalid('ready and client frame_clock do not agree within calibration error')
    error = c['uncertainty_ns'] + s['uncertainty_ns']
    if error > CLOCK_LIMIT_NS:
        raise Invalid('combined frame_clock uncertainty exceeds limit')
    return s['origin_ns']-c['origin_ns'], error


def ledger(d):
    if not isinstance(d, dict) or d.get('schema') != SCHEMA:
        raise Invalid('missing or wrong ledger schema')
    if d.get('overflow') is not False or not uint(d.get('dropped_records')) or d['dropped_records'] != 0:
        raise Invalid('ledger overflow, dropped records or missing coverage proof')
    return d


def rows(d, name):
    # Both Go recorder constructors allocate all relevant lists. Null/omitted is
    # NOT evidence of a recorder with zero events. Neither end rotates the list.
    v = d.get(name)
    if not isinstance(v, list) or len(v) > 8192:
        raise Invalid('missing, oversized or malformed ' + name)
    return v


def events(d, name, cap=None):
    previous = -1
    for event in rows(d, name):
        t = event.get('ns') if isinstance(event, dict) else None
        if not uint(t) or t < previous or (cap is not None and t > cap):
            raise Invalid(name + ' time missing, decreasing or outside capture')
        previous = t
        yield event


def frame_id(e, zero=False):
    f = e.get('frame')
    if not uint(f, 2**32-1) or (not zero and f == 0):
        raise Invalid('invalid frame ID')
    return f


def frame_record(e):
    f = frame_id(e)
    if not uint(e.get('ops'), N) or not valid_hash(e.get('sha256')):
        raise Invalid('invalid ops or sha256')
    return f


def authority(server, offset):
    details = server.get('Details')
    sources = [s['lockstep_ledger'] for s in (server, details) if isinstance(s, dict) and 'lockstep_ledger' in s]
    if 'committed' in server:
        sources.append(server)
    if not sources or any(not same(d, sources[0]) for d in sources[1:]):
        raise Invalid('missing or conflicting authoritative ledger')
    cuts = {}  # ID-ordered, contiguous, starts at 1, includes empty frames.
    d = ledger(sources[0])
    config = {'matches_created': 1, 'seats': N, 'game_broadcast_depth': 3}
    if not all(uint(d.get(k)) and d[k] == v for k, v in config.items()):
        raise Invalid('wrong or missing Match count, seats or game broadcast depth')
    for e in events(d, 'committed'):
        f = frame_record(e)
        if f != len(cuts) + 1:
            raise Invalid('authority truncated, duplicated, or out of order')
        cuts[f] = (e['ns'] + offset, e['ops'], e['sha256'])
    # The final ledger may be structurally valid yet have no witness beyond the
    # closing boundary. It supports observations, not a complete-window claim.
    # A late controller stop or a post-broadcast 'commit' event isn't an extra
    # authoritative cut. It cannot certify that a truncated frame list ended.
    return cuts, bool(cuts and cuts[len(cuts)][0] >= HI)


def check_tail(d, cap):
    # A split tail is legal, but an overlap means the partition itself cannot
    # certify that every pre-deadline release is in the main list.
    if 'after_capture_end' not in d:
        return
    tail = d['after_capture_end']
    if not isinstance(tail, dict):
        raise Invalid('invalid after_capture_end partition')
    count = 0
    for key in ('applied', 'snapshots', 'gaps'):
        seq = rows(tail, key)
        if len(seq) + len(rows(d, key)) > 8192:
            raise Invalid('partition exceeds bounded recorder')
        count += len(seq)
        for e in events(tail, key):
            if e['ns'] <= cap:
                raise Invalid('after_capture_end overlaps capture')
            if key == 'applied':
                frame_record(e)
            elif key == 'snapshots':
                frame_id(e, zero=True)
            elif type(e.get('open')) is not bool or not uint(e.get('next'), 2**32-1) or not e['next']:
                raise Invalid('invalid post-capture gap')
    if not count:
        raise Invalid('empty after_capture_end partition')


def snapshot_events(d, cap):
    snapshots = []
    for e in events(d, 'snapshots', cap):
        snapshots.append((e['ns'], frame_id(e, zero=True)))
    return snapshots


def gap_metrics(d, cap, snapshots):
    """One episode per false->true->false transition; no later packet means no gap proof."""
    changes = list(events(d, 'gaps', cap))
    state = False
    for e in changes:
        flag, nxt = e.get('open'), e.get('next')
        if type(flag) is not bool or flag == state or not uint(nxt, 2**32-1) or not nxt:
            raise Invalid('invalid gap transition or next')
        state = flag
    if cap < LO:
        return None  # no window exposure
    snapshot_times = {t for t, _ in snapshots}
    counts = Counter(gap_players=int(cap >= HI), gap_partial_window_players=int(cap < HI))
    values = []
    for i in range(0, len(changes), 2):
        start = changes[i]['ns']
        stop = changes[i+1]['ns'] if i+1 < len(changes) else None
        if start >= HI or (stop is not None and (stop < LO or stop == LO and start < LO)):
            continue
        counts['gap_episodes'] += 1
        counts['gap_left_clipped'] += start < LO
        counts['gap_right_clipped'] += (stop is None and cap >= HI) or (stop is not None and stop >= HI)
        counts['gap_unclosed_at_capture'] += stop is None
        snapshot_close = stop is not None and stop in snapshot_times
        counts['gap_closed_by_snapshot'] += snapshot_close
        if LO <= start and stop is not None and stop < HI and not snapshot_close:
            counts['gap_closed_in_window'] += 1
            values.append((stop-start)/1e6)
    return counts, values


def release_trace(d, cap, snapshots, cuts, first, last):
    """Walk in recorded order, never sort an applied stream by ID. Keep three separate
    facts: an ID was seen, its unique release matched content, its prefix was exact.
    A snapshot resets the assembler cursor; it adds NO ID to the seen set.
    """
    applied = list(events(d, 'applied', cap))
    for e in applied:
        frame_record(e)
    if set(t for t, _ in snapshots).intersection(e['ns'] for e in applied):
        # Separate JSON arrays have no tie breaker for different Observe calls.
        raise Invalid('ambiguous snapshot/release timestamp tie')
    if any(f and f not in cuts for _, f in snapshots):
        raise Invalid('snapshot refers to uncommitted frame')
    hits = defaultdict(list)
    wrong_order, skipped = set(), set()
    cursor = high = si = rewinds = foreign = 0
    first_foreign_at = None
    progress = []

    def install(f):
        nonlocal cursor, rewinds
        if f > cursor:
            # Only real committed window IDs; never allocate a range from unchecked input.
            skipped.update(range(max(first, cursor+1), min(last, f)+1))
        rewinds += f < cursor
        cursor = f

    for e in applied:
        f, t = e['frame'], e['ns']
        while si < len(snapshots) and snapshots[si][0] < t:
            install(snapshots[si][1]); si += 1
        if f not in cuts:
            foreign += 1
            if first_foreign_at is None:
                first_foreign_at = t
            continue
        duplicate = bool(hits[f])
        if not duplicate and f != cursor + 1:
            wrong_order.add(f)
        if (not duplicate and f == cursor+1 and f > high and
                (e['ops'], e['sha256']) == cuts[f][1:] and LO <= t < HI):
            progress.append(t)  # a later duplicate cannot retroactively erase real progress
        hits[f].append(e)
        high = max(high, f)
        # A repeated old release does not move progress backward. Only installed
        # snapshots can do that. A jump without a snapshot is an ordering defect.
        cursor = max(cursor, f)
    for _, f in snapshots[si:]:
        install(f)

    local_equal, direct_ok = set(), set()
    for f, records in hits.items():
        e = records[0]
        if len(records) == 1 and (e['ops'], e['sha256']) == cuts[f][1:]:
            local_equal.add(f)
            if f not in wrong_order:
                direct_ok.add(f)
    prefix = 0
    for f in range(1, last + 1):
        if f not in direct_ok or first_foreign_at is not None and first_foreign_at <= hits[f][0]['ns']:
            break
        prefix = f
    return hits, wrong_order, skipped, local_equal, direct_ok, prefix, foreign, rewinds, progress


def check_player(d, cap, snapshots, cuts, selected, uncertainty):
    first, last = (selected[0], selected[-1]) if selected else (1, 0)
    hits, unordered, skipped, equal, direct_ok, prefix, foreign, rewinds, progress = release_trace(d, cap, snapshots, cuts, first, last)
    counts = Counter(release_ledger_players=1, release_window_players=int(cap >= HI),
                     release_ended_before_window_players=int(cap < HI), releases_without_commit=foreign,
                     snapshot_installs=len(snapshots), snapshot_rewinds=rewinds)
    counts['prefix_failed_players'] = int(bool(selected) and prefix < first-1 and cuts[first][0] <= cap)
    for f in range(1, first):
        records = hits.get(f, [])
        counts['prefix_missing_frame_seats'] += not records and cuts[f][0] <= cap
        counts['prefix_duplicate_frame_seats'] += len(records) > 1
        counts['prefix_wrong_content_frame_seats'] += any((e['ops'], e['sha256']) != cuts[f][1:] for e in records)
        counts['prefix_out_of_order_frame_seats'] += f in unordered
    counts['noncausal_release_events_fullrun'] = sum(e['ns'] < cuts[f][0]-uncertainty for f, es in hits.items() for e in es)
    counts['noncausal_snapshot_events_fullrun'] = sum(t < cuts[f][0]-uncertainty for t, f in snapshots if f)
    times = raw_samples()
    states = {}  # True: exact; False: counterexample; None: unobservable by capture deadline.
    for f in selected:
        cut, ops, digest = cuts[f]
        records = hits.get(f, [])
        if not records and cap < cut:
            states[f] = None
            continue
        counts['known_frame_seats'] += 1
        states[f] = f <= prefix
        if not records:
            counts['missing_frame_seats'] += 1
            counts['missing_op_seats'] += ops
            counts['snapshot_skipped_frame_seats'] += f in skipped
            continue
        counts['duplicate_frame_seats'] += len(records) > 1
        counts['duplicate_extra_releases'] += len(records)-1
        counts['wrong_hash_frame_seats'] += any(e['sha256'] != digest for e in records)
        counts['wrong_ops_frame_seats'] += any(e['ops'] != ops for e in records)
        counts['out_of_order_frame_seats'] += f in unordered
        if f in equal:
            counts['equal_frame_seats'] += 1
            counts['equal_op_seats'] += ops
        if states[f]:
            counts['exact_frame_seats'] += 1
            counts['exact_op_seats'] += ops
        if f in direct_ok:
            delta = records[0]['ns'] - cut
            if delta >= 0:
                times['commit_to_apply'].append(delta/1e6)
            else:
                key = 'within_error' if delta >= -uncertainty else 'anomalous'
                counts['commit_to_apply_negative_' + key] += 1
    if cap >= HI:
        # Window on *actual client progress*, not commit time. One delivery can
        # release multiple consecutive frames with exactly the same timestamp.
        instants = list(dict.fromkeys(progress))
        times['progress_interval'] = [(b-a)/1e6 for a, b in zip(instants, instants[1:])]
        times['player_longest_no_progress'] = [max(b-a for a, b in zip([LO, *instants], [*instants, HI]))/1e6]
        counts.update(progress_players=1, players_with_progress=int(bool(progress)),
                      progress_releases_in_window=len(progress), progress_instants=len(instants))
    return counts, times, states


def analyzed_row(row, samples, known, issues):
    q = summarize_samples(samples)
    for k in SAMPLE_KEYS:
        if not known.get(k):
            q[k + '_samples'] = None
    row.update(q)
    row['metrics_reason'] = '; '.join(sorted(issues))
    return row, samples


def analyze(client, server, ready):
    """Analyze an independently attributed match, not an all-round acceptance gate.

    correctness_pass is three-valued: False = demonstrated failure; None = no
    decision (e.g. absent terminal evidence); True = all selected frames exact
    on 100/100 receivers. An observed failure still contributes its observed
    distributions. The caller owns attribution, match identity and policy checks.
    """
    samples = raw_samples()
    row = dict.fromkeys(ADDITIVE)
    row.update(metrics_status='unknown', correctness_pass=None, frame_evidence_complete=False,
               experience_evidence_complete=False, authority_window_covered=None,
               worst_no_progress_player=None, server_minus_client_origin_ns=None, frame_clock_combined_uncertainty_ns=None)
    issues, known = set(), {}
    if (isinstance(client, dict) and isinstance(client.get('connect_errors'), list) and client['connect_errors'] and
            not client.get('started_unix_ns') and not client.get('clients') and (ready is None or ready == {})):
        row['metrics_status'] = 'not_started'
        return analyzed_row(row, samples, known, {'cold connect failure before ready'})
    if not all(isinstance(x, dict) for x in (client, server, ready)):
        return analyzed_row(row, samples, known, {'missing terminal documents or ready'})
    try:
        start = ready.get('started_unix_ns')
        if not uint(start) or not start or not uint(client.get('started_unix_ns')) or client['started_unix_ns'] != start:
            raise Invalid('ready/client start identity mismatch')
        for key, expected in (('players', N), ('warmup_ns', LO), ('duration_ns', HI-LO)):
            if not uint(ready.get(key)) or ready[key] != expected:
                raise Invalid('missing or unexpected ready roster or window')
        offset, error = frame_clocks(client, server, ready)
        row.update(server_minus_client_origin_ns=offset, frame_clock_combined_uncertainty_ns=error)
        cuts, covered = authority(server, offset)
    except ValueError as exc:
        return analyzed_row(row, samples, known, {str(exc)})
    if not covered and (not cuts or cuts[len(cuts)][0] < LO):
        row['authority_window_covered'] = False
        return analyzed_row(row, samples, known, {'no authority evidence reaching the measured window'})
    selected = [f for f, (t, _, _) in cuts.items() if LO <= t < HI]
    ops = sum(cuts[f][1] for f in selected)
    row.update(authority_frames=len(selected), authority_empty_frames=sum(not cuts[f][1] for f in selected),
               authority_ops=ops, expected_frame_seats=N*len(selected), expected_op_seats=N*ops,
               boundary_near_cuts=sum(min(cuts[f][0]-LO, HI-cuts[f][0]) <= error for f in selected),
               authority_window_covered=covered)
    if not covered:
        issues.add('authority not witnessed through window end')
    if not selected:
        issues.add('no authoritative commits in window')
    seats = defaultdict(list)
    cs = client.get('clients')
    roster_ok = isinstance(cs, list)
    for c in cs if roster_ok else ():
        p = c.get('Player') if isinstance(c, dict) else None
        if uint(p, N) and p:
            seats[p].append(c)
        else:
            roster_ok = False
    roster_ok = roster_ok and all(len(seats[p]) == 1 for p in ROSTER)
    if not roster_ok:
        issues.add('missing, duplicate or invalid roster seat')
    total = Counter()
    oks, fails = Counter(), Counter()
    longest = -1
    for p in ROSTER:
        if len(seats[p]) != 1:
            continue
        c = seats[p][0]
        try:
            d = ledger(c.get('lockstep_ledger'))
            cap = c.get('CaptureEndNS')
            if not uint(cap) or not cap:
                raise Invalid('missing or invalid CaptureEndNS')
            check_tail(d, cap)
            snaps = snapshot_events(d, cap)
        except Invalid as exc:
            issues.add(str(exc)); continue
        try:
            g = gap_metrics(d, cap, snaps)
            if g is not None:
                counts, durations = g
                total.update(counts)
                samples['assembler_gap'].extend(durations)
        except Invalid as exc:
            issues.add(str(exc))  # gap evidence is independent of the applied stream
        try:
            counts, times, states = check_player(d, cap, snaps, cuts, selected, error)
        except Invalid as exc:
            issues.add(str(exc)); continue
        total.update(counts)
        if times['player_longest_no_progress'] and times['player_longest_no_progress'][0] > longest:
            longest = times['player_longest_no_progress'][0]
            row['worst_no_progress_player'] = p  # lowest ID if equal longest intervals
        for name, values in times.items():
            samples[name].extend(values)
        for f, state in states.items():
            if state is True:
                oks[f] += 1
            elif state is False:
                fails[f] += 1
        if any(v is False for v in states.values()) or counts['releases_without_commit']:
            total['players_failed'] += 1
        elif selected and all(v is True for v in states.values()):
            total['players_complete'] += 1
    nr, ng, np = (total[k] for k in ('release_ledger_players', 'gap_players', 'progress_players'))
    row.update({k:total[k] for k in EVIDENCE_COUNTS})
    if nr:
        row.update({k:total[k] for k in CHECK_COUNTS})
        known['commit_to_apply'] = True
    if ng or total['gap_partial_window_players']:
        row.update({k:total[k] for k in GAP_COUNTS})
        known['assembler_gap'] = True
    if np:
        row.update({k:total[k] for k in PROGRESS_COUNTS})
        known.update(progress_interval=True, player_longest_no_progress=True)
    known_frames = sum(oks.values()) + sum(fails.values())
    row.update(unknown_frame_seats=row['expected_frame_seats'] - known_frames,
               unknown_op_seats=sum(cuts[f][1] * (N-oks[f]-fails[f]) for f in selected),
               frames_proven_complete_100=sum(oks[f] == N for f in selected), frames_failed=len(fails),
               players_proven_complete=total['players_complete'],
               players_unknown=N-total['players_complete']-total['players_failed'])
    row['frames_unknown'] = len(selected) - row['frames_proven_complete_100'] - row['frames_failed']
    row['frames_complete_100'] = row['frames_proven_complete_100'] if covered and not row['frames_unknown'] else None
    row['players_complete'] = row['players_proven_complete'] if covered and not row['players_unknown'] else None
    row['frame_evidence_complete'] = bool(covered and selected and roster_ok and nr == N and
                                          not row['unknown_frame_seats'] and total['release_window_players'] == N and
                                          not total['noncausal_release_events_fullrun'] and
                                          not total['noncausal_snapshot_events_fullrun'])
    row['experience_evidence_complete'] = roster_ok and (ng == np == N)
    if total['players_failed']:
        row['correctness_pass'] = False
        issues.add('observed frame/prefix failure')
    elif row['frame_evidence_complete']:
        row['correctness_pass'] = True
    if total['noncausal_release_events_fullrun'] or total['noncausal_snapshot_events_fullrun']:
        issues.add('release or snapshot predates commit beyond calibration uncertainty')
    row['metrics_status'] = 'observed' if row['frame_evidence_complete'] and row['experience_evidence_complete'] else 'partial'
    return analyzed_row(row, samples, known, issues)
