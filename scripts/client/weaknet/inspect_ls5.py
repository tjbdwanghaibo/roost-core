#!/usr/bin/env python3
"""Inspect one archived LS5 match: frame chain, recorded connection health, and overall verdict."""
import argparse
from collections import defaultdict
import json
from pathlib import Path
import sys

sys.dont_write_bytecode = True
import lockstep_down_history5_metrics as m


def fields(d, expected):
    return isinstance(d, dict) and all(type(d.get(k)) is type(v) and d[k] == v for k, v in expected.items())


def connection_capture(row):
    """benchClient.fail records the first failure time and a bounded []string under one lock."""
    cap, closed = row.get('CaptureEndNS'), row.get('ClosedNS')
    if not m.uint(cap) or not cap or not m.uint(closed):
        return dict(status='unknown', reason='missing or invalid CaptureEndNS/ClosedNS')
    errors = row.get('Errors')
    if 'Errors' not in row or (errors is not None and not (
            isinstance(errors, list) and len(errors) <= 8 and all(isinstance(s, str) and s.strip() for s in errors))):
        return dict(status='unknown', reason='missing or malformed Errors')
    if bool(errors) != bool(closed):
        return dict(status='unknown', reason='Errors and first failure time disagree')
    if 0 < closed <= cap:
        return dict(status='failed', reason='first failure at or before capture end', first_failure_ns=closed, capture_end_ns=cap)
    if cap < m.HI:
        return dict(status='unknown', reason='capture ends before measurement window end')
    if closed:
        return dict(status='passed', reason='first failure after capture end', first_failure_ns=closed, capture_end_ns=cap)
    return dict(status='passed', reason='no recorded failure')


def snapshot_resume(ledger, snapshots, cuts):
    """Only called on a validated, causally consistent trace. A witness, not a new strict prefix."""
    if not snapshots:
        return dict(status='not_installed', new_releases=0)
    high = resumed = si = 0
    expected = None
    for e in ledger['applied']:  # Original consumer order, including batch order.
        while si < len(snapshots) and snapshots[si][0] < e['ns']:
            anchor = snapshots[si][1]
            expected = anchor + 1  # Installation changes the cursor, never the release count.
            high = max(high, anchor)
            si += 1
        f = e['frame']
        if f == expected and f in cuts and (e['ops'], e['sha256']) == cuts[f][1:]:
            resumed += f > high  # Don't count replay on rewind as new progress.
            expected += 1
        else:
            expected = None  # Only another installation can anchor another suffix.
        high = max(high, f)
    return dict(status='observed' if resumed else 'not_observed', new_releases=resumed)


def report(case, client, server, ready, include_frames=False):
    # Take all four documents from one case directory. Check the recorded roster,
    # scenario and start identity before comparing the terminal documents.
    if not fields(case, dict(fixture='lockstep-runtime100-v1', scenario='lockstep', mode='hybrid', client_sdk='go',
                             players=m.N, room_count=1, single_room_study=True, measurement_started=True)):
        raise ValueError('not a started single-match LS5 case')
    if not fields(client.get('options'), dict(Role='client', SDK='go', Scenario='lockstep', Mode=case.get('mode'),
                                               Players=m.N, SingleRoomStudy=True, Warmup=m.LO, Duration=m.HI-m.LO)):
        raise ValueError('client options do not identify the recorded LS5 workload')
    start = case.get('client_start_unix_ns')
    if not m.uint(start) or not start or not all(fields(x, {'started_unix_ns': start}) for x in (ready, client)):
        raise ValueError('case, ready and client start identities differ')

    summary, _ = m.analyze(client, server, ready)
    cuts = None
    if summary['expected_frame_seats'] is not None:
        cuts, covered = m.authority(server, summary['server_minus_client_origin_ns'])
        selected = [f for f, (cut, _, _) in cuts.items() if m.LO <= cut < m.HI]
    players = [dict(player=p, status='unknown', snapshot_resume=dict(status='unknown', new_releases=None)) for p in m.ROSTER]
    seats = defaultdict(list)
    clients = client.get('clients')
    for row in clients if isinstance(clients, list) else ():
        if isinstance(row, dict) and m.uint(row.get('Player'), m.N) and row['Player']:
            seats[row['Player']].append(row)
    roster_ok = isinstance(clients, list) and len(clients) == m.N and all(len(seats[p]) == 1 for p in m.ROSTER)
    deadlines = set()
    for player in players:
        rows = seats[player['player']]
        if len(rows) != 1:
            player['reason'] = 'missing or duplicate seat'
            player['connection_capture'] = dict(status='unknown', reason=player['reason'])
            continue
        row = rows[0]
        player['connection_capture'] = connection_capture(row)  # All times client-local; independent of frame clocks.
        cap = row.get('CaptureEndNS')
        if m.uint(cap) and cap:
            deadlines.add(cap)
        if cuts is None:
            continue  # No attributable frame comparison; still inspect other connections.
        try:
            if not m.uint(cap) or not cap:
                raise m.Invalid('missing or invalid CaptureEndNS')
            ledger = m.ledger(row.get('lockstep_ledger'))
            m.check_tail(ledger, cap)
            snapshots = m.snapshot_events(ledger, cap)
            counts, _, states = m.check_player(ledger, cap, snapshots, cuts, selected,
                                               summary['frame_clock_combined_uncertainty_ns'])
        except m.Invalid as exc:
            player['reason'] = str(exc)
            continue
        player.update(exact=counts['exact_frame_seats'], equal=counts['equal_frame_seats'],
                      missing=counts['missing_frame_seats'], wrong_hash=counts['wrong_hash_frame_seats'],
                      wrong_ops=counts['wrong_ops_frame_seats'], duplicates=counts['duplicate_frame_seats'],
                      out_of_order=counts['out_of_order_frame_seats'], unknown=sum(v is None for v in states.values()))
        causal = not (counts['noncausal_release_events_fullrun'] or counts['noncausal_snapshot_events_fullrun'])
        if causal:
            player['snapshot_resume'] = snapshot_resume(ledger, snapshots, cuts)
        if counts['releases_without_commit'] or any(v is False for v in states.values()):
            player['status'] = 'failed'
        elif covered and selected and cap >= m.HI and not player['unknown'] and causal:
            player['status'] = 'complete'
        if include_frames:
            # IDs index the real authoritative ledger; null = unobservable by cutoff.
            player['frames'] = [{'id': f, 'prefix_exact': states[f]} for f in selected]
    strict = {True: 'passed', False: 'failed', None: 'unknown'}[summary['correctness_pass']]
    statuses = {p['connection_capture']['status'] for p in players}
    notes = []
    if not roster_ok:
        notes.append('missing, duplicate or invalid roster seat')
    if len(deadlines) > 1:
        # Go publishes one common captureEnd. No basis to choose between conflicting deadlines.
        health = 'unknown'
        notes.append('CaptureEndNS differs across seats')
    elif 'failed' in statuses:
        health = 'failed'
    else:
        health = 'passed' if roster_ok and statuses == {'passed'} else 'unknown'
    if 'failed' in (strict, health):
        overall = 'failed'  # Another unobservable seat cannot erase a known counterexample.
    elif strict == health == 'passed' and summary['experience_evidence_complete']:
        overall = 'passed'
    else:
        overall = 'unknown'
        if strict == health == 'passed':
            notes.append('required gap/progress evidence incomplete')
    return dict(verdict=dict(strict_frame_chain=strict, connection_capture=health, overall=overall),
                notes=notes, summary=summary, players=players)


def unique_object(pairs):
    obj = dict(pairs)
    if len(obj) != len(pairs):
        raise ValueError('duplicate field in JSON object')
    return obj


def nonfinite(value):
    raise ValueError(f'invalid JSON number: {value}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('case', type=Path, help='one existing case directory (read-only)')
    parser.add_argument('--frames', action='store_true', help='also list the exact-prefix verdict for each seat/frame')
    parser.add_argument('--check', action='store_true', help='exit on overall verdict: 0 passed, 1 failed, 2 unknown/invalid')
    args = parser.parse_args()
    try:
        docs = []
        for name in ('case.json', 'client.json', 'server-final.json', 'ready.json'):
            with (args.case/name).open(encoding='utf-8') as f:
                try:
                    doc = json.load(f, object_pairs_hook=unique_object, parse_constant=nonfinite)
                except (ValueError, RecursionError) as exc:
                    raise ValueError(f'{name}: {exc}') from exc
            if not isinstance(doc, dict):
                raise ValueError(f'{name}: expected an object')
            docs.append(doc)
        result = report(*docs, include_frames=args.frames)
    except (OSError, ValueError, RecursionError) as exc:
        parser.exit(2, f'LS5 evidence unavailable: {exc}\n')
    json.dump(result, sys.stdout, allow_nan=False)
    print()
    return {'passed': 0, 'failed': 1, 'unknown': 2}[result['verdict']['overall']] if args.check else 0


if __name__ == '__main__':
    sys.exit(main())
