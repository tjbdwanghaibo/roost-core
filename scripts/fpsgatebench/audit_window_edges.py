#!/usr/bin/env python3
"""Offline [StartNS, EndNS) Source-window forensics for completed observed rooms.

Print JSON to stdout. No load, retiming, tolerance, replacement anchor or new
acceptance result. Inputs: window/conditions/room-verification.json and each
room's owner-result.json, owner-ticks.csv and players-result.json. This expects
actual authority Source stamps, not older Before-hook sample estimates.
"""
import argparse
from collections import Counter, deque
import csv
import hashlib
import json
from pathlib import Path
import struct

NS, HZ = 1_000_000_000, 60


def read(path):
    with path.open() as f:
        return json.load(f)


def audit_room(start, end, o, players, records, requested):
    if not (end > start and (o['startNS'], o['endNS']) == (start, end) ==
            (players['startNS'], players['endNS']) and o['roomID'] == players['roomID']):
        raise ValueError('inconsistent room/window')
    origin, origin_tick = o['worldClockStartNS'], o['worldClockStartTick']
    seats = players['seats']
    if requested <= 0 or players['requested'] != requested or sorted(x['seat'] for x in seats) != list(range(1, requested+1)):
        raise ValueError('incomplete seat roster')

    def due(t):
        return (t-origin_tick)*NS//HZ

    # First even tick whose ideal origin-projected due is >= this wall boundary.
    def ceiling_even(edge):
        t = origin_tick + max(1, ((edge-origin)*HZ + NS-1)//NS)
        return t + t%2

    first = last = first_even = last_even = None
    head, tail = [], deque(maxlen=2)
    digest = hashlib.sha256()
    gaps = []
    n = ne = breaks = bad_due = backsteps = 0
    worst_shift = None
    for row in records:
        t, w, mono, finish, work, late = (int(row[k]) for k in
            ('tick', 'source_ns', 'source_mono_ns', 'end_mono_ns', 'work_ns', 'start_late_ns'))
        if w != int(row['sample_ns']) or not start <= w < end or t <= origin_tick:
            raise ValueError(f'not an actual in-window Source row: {t}')
        if not (finish-work-late == due(t) and 0 <= late and finish-work <= mono <= finish):
            bad_due += 1
        point = (t, w, mono)
        if last:
            if t != last[0]+1:
                breaks += 1
                if len(gaps) < 5:
                    gaps.append([last[0], t])
            if mono <= last[2]:
                raise ValueError(f'non-increasing monotonic Source: {t}')
            backsteps += w < last[1]
            shift = (w-last[1])-(mono-last[2])
            if worst_shift is None or shift < worst_shift['ns']:
                worst_shift = {'fromTick': last[0], 'toTick': t, 'ns': shift}
        first = first or point
        last = point
        n += 1
        if t%2 == 0:
            ne += 1
            first_even = first_even or point
            last_even = point
            if len(head) < 2:
                head.append(point)
            tail.append(point)
            digest.update(struct.pack('>QQ', t, w))
    if not first_even:
        raise ValueError('needs an active room with in-window even-tick evidence')

    pre, post = o['preWindowSampleNS'], o['postWindowSampleNS']
    spool = o['tickSpool']
    usable = (origin > 0 and 0 < pre < start < end <= post and o['completeWindow'] and
              not o['tickOverflow'] and not o.get('tickFileError') and spool['sealed'] and
              spool['overflowRows'] == 0 and spool['writtenRows'] == o['tickCount'] == n and
              breaks == bad_due == 0)
    # Only Unix NS is stored outside the window. *If* the adjacent single
    # step is even, associate its Source with that even tick by continuity;
    # if odd, the farther even tick's Source is unknown (not socket-read NS).
    def boundary_point(t, edge, unix, mono, evidence):
        projected = origin+due(t) if t is not None else None
        result = {'tick': t, 'sourceUnixNS': unix, 'sourceOffsetNS': None if unix is None else unix-edge,
                  'sourceMonoNS': mono, 'evidence': evidence,
                  'idealOriginDueUnixNS': projected,
                  'idealOriginDueOffsetNS': None if projected is None else projected-edge,
                  'sourceMinusOriginProjectionNS': None if unix is None or projected is None else unix-projected}
        if mono is not None:
            result.update(sourceMinusDueMonoNS=mono-due(t), wallMinusOriginAndMonoNS=unix-origin-mono)
        return result

    def inside(p, edge):
        return boundary_point(p[0], edge, p[1], p[2], 'owner-ticks.csv')

    def outside(t, neighbor, edge, unix):
        known = usable and t == neighbor
        return boundary_point(t if usable else None, edge, unix if known else None, None,
                              'adjacent step inferred even; owner Unix only' if known else
                              'even Source not recorded or adjacency unverified')

    ie, stop = ceiling_even(start), ceiling_even(end)
    ft, lt = first_even[0], last_even[0]
    nominal = (stop-ie)//2
    next_even = lt+2
    pre_even = outside(ft-2, first[0]-1, start, pre)
    post_even = outside(next_even, last[0]+1, end, post)
    expected_sha = digest.hexdigest()
    complete = tails = both = 0
    tail_ticks = Counter()
    for x in seats:
        match = (x['worldEpoch'] == o['worldEpoch'] and x['frames'] == ne and
                 (x['firstTick'], x['lastTick'], x['firstSourceNS'], x['lastSourceNS']) ==
                 (ft, lt, first_even[1], last_even[1]) and
                 x['lastStreamOrdinal']-x['firstStreamOrdinal']+1 == ne and x['sourceSHA256'] == expected_sha)
        complete += match
        if x['postWindowFrame']:
            tick = x['lastReadTick']  # client exits on the first decoded Source >= EndNS
            tail_ticks[tick] += 1
            adjacent = tick == next_even and x['worldEpoch'] == o['worldEpoch']
            tails += adjacent
            both += match and adjacent
    head_shift, tail_shift = (ft-ie)//2, (next_even-stop)//2
    return {
        'roomID': o['roomID'], 'usableAuthorityEdges': bool(usable),
        'rows': n, 'actualEven': ne, 'idealEvenCount': nominal,
        'actualMinusIdealEvenCount': ne-nominal, 'sequenceBreaks': breaks, 'breakExamples': gaps,
        'nonconformingDeadlineRows': bad_due, 'withinWindowWallBacksteps': backsteps,
        'firstToLastWallMinusMonoSpanNS': (last[1]-first[1])-(last[2]-first[2]),
        'minAdjacentWallMinusMonoSpan': worst_shift,
        'idealEvenTickRangeInclusive': [ie, stop-2], 'actualEvenTickRangeInclusive': [ft, lt],
        'edgeCountDecomposition': {
            'startShiftPublications': head_shift, 'endShiftPublications': tail_shift,
            'interiorDelta': ne-(lt-ft)//2-1,
            'interpretation': 'actual - ideal = endShift - startShift + interiorDelta; not a pass criterion.'},
        'start': {
            'lastPreStep': boundary_point(first[0]-1 if usable else None, start, pre or None, None,
                                          'preWindowSampleNS only; tick inferred from complete contiguous spool'),
            'firstInStep': inside(first, start),
            'lastPreEven': pre_even,
            'straddlingEvenSourceSpanNS': (first_even[1]-pre if pre_even['sourceUnixNS'] is not None else None),
            'firstTwoInEven': [inside(x, start) for x in head]},
        'end': {
            'lastInStep': inside(last, end),
            'firstPostStep': boundary_point(last[0]+1 if usable else None, end, post or None, None,
                                            'postWindowSampleNS only; tick inferred from complete contiguous spool'),
            'lastTwoInEven': [inside(x, end) for x in tail],
            'nextEven': post_even,
            'straddlingEvenSourceSpanNS': (post-last_even[1] if post_even['sourceUnixNS'] is not None else None)},
        'clients': {'requestedSeats': requested, 'authorityEvenSourceSHA256': expected_sha,
                    'fullAuthorityDigestAndRangeSeats': complete,
                    'tailTickHistogram': dict(sorted(tail_ticks.items())), 'adjacentTailSeats': tails,
                    'fullAndAdjacentTailSeats': both,
                    'allRequestedFullAndAdjacentTail': bool(usable and both == requested)}
    }


def audit(path):
    w, c, strict = [read(path/f'{name}.json') for name in ('window', 'conditions', 'room-verification')]
    rooms = []
    for i in range(1, c['rooms']+1):
        d = path/f'room-{i}'
        with (d/'owner-ticks.csv').open(newline='') as f:
            rooms.append(audit_room(w['StartNS'], w['EndNS'], read(d/'owner-result.json'),
                                    read(d/'players-result.json'), csv.DictReader(f), c['players']))
    return {'trial': str(path), 'window': w, 'binarySHA256': c['binarySHA256'],
            'savedStrictPass': strict['pass'], 'rooms': rooms,
            'limits': ['Offsets are signed SourceUnixNS minus the specified boundary, not arrival time.',
                       'idealOriginDueOffsetNS = worldClockStartNS + floor((tick-originTick)*1e9/60) - edge. This is a fixed-origin projection, not a sampled wall deadline.',
                       'Pre/post tick IDs (unlike client tail IDs) are inferred from the adjacent in-window ticks, assuming uninterrupted sampling and no unobserved excursion across the entire window.',
                       'Outside-window monotonic times and work/late were not recorded. Do not separate Unix deviation there into lateness and clock drift or infer an OS clock cause.',
                       'Tail ticks come from postWindowFrame + lastReadTick. If first post step is odd, this archive does not time the next even Source.',
                       'Source continuity, clock displacement and actual per-seat receipt are independent. A full digest does not certify gameplay or change the saved strict verdict.']}


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('trial', type=Path)
    args = parser.parse_args()
    try:
        print(json.dumps(audit(args.trial), indent=2))
    except (KeyError, OSError, ValueError, TypeError, struct.error) as err:
        parser.exit(2, f'missing or inconsistent raw Source evidence: {err}\n')
