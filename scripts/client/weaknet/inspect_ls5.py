#!/usr/bin/env python3
"""Read one captured LS5 case; report authoritative commit vs. actual apply by seat.

This is a frame-evidence reader, not an experiment launcher or transport verdict.
"""
import argparse
from collections import defaultdict
import json
from pathlib import Path
import sys

sys.dont_write_bytecode = True
import lockstep_down_history5_metrics as m


def fields(d, expected):
    return isinstance(d, dict) and all(type(d.get(k)) is type(v) and d[k] == v for k, v in expected.items())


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
    players = [{'player': p, 'status': 'unknown'} for p in m.ROSTER]
    result = dict(summary=summary, players=players)
    if summary['expected_frame_seats'] is None:
        return result  # no trustworthy window, clock or authority; never invent a zero
    cuts, covered = m.authority(server, summary['server_minus_client_origin_ns'])
    selected = [f for f, (cut, _, _) in cuts.items() if m.LO <= cut < m.HI]
    seats = defaultdict(list)
    clients = client.get('clients')
    for row in clients if isinstance(clients, list) else ():
        if isinstance(row, dict) and m.uint(row.get('Player'), m.N):
            seats[row['Player']].append(row)
    for player in players:
        rows = seats[player['player']]
        if len(rows) != 1:
            player['reason'] = 'missing or duplicate seat'
            continue
        try:
            cap = rows[0].get('CaptureEndNS')
            if not m.uint(cap) or not cap:
                raise m.Invalid('missing or invalid CaptureEndNS')
            ledger = m.ledger(rows[0].get('lockstep_ledger'))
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
        if counts['releases_without_commit'] or any(v is False for v in states.values()):
            player['status'] = 'failed'
        elif (covered and selected and cap >= m.HI and not player['unknown'] and
              not counts['noncausal_release_events_fullrun'] and not counts['noncausal_snapshot_events_fullrun']):
            player['status'] = 'complete'
        if include_frames:
            # IDs index the real authoritative ledger; null = unobservable by cutoff.
            player['frames'] = [{'id': f, 'prefix_exact': states[f]} for f in selected]
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('case', type=Path, help='one existing case directory (read-only)')
    parser.add_argument('--frames', action='store_true', help='also list the exact-prefix verdict for each seat/frame')
    args = parser.parse_args()
    try:
        docs = []
        for name in ('case.json', 'client.json', 'server-final.json', 'ready.json'):
            with (args.case/name).open(encoding='utf-8') as f:
                doc = json.load(f)
            if not isinstance(doc, dict):
                raise ValueError(f'{name}: expected an object')
            docs.append(doc)
        result = report(*docs, include_frames=args.frames)
    except (OSError, ValueError) as exc:
        parser.exit(2, f'LS5 evidence unavailable: {exc}\n')
    json.dump(result, sys.stdout, allow_nan=False)
    print()


if __name__ == '__main__':
    main()
