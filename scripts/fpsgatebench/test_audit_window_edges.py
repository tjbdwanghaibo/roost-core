import hashlib
import struct
import unittest

from audit_window_edges import HZ, NS, audit_room


def example(lateness=None, wall_shift=lambda mono: 0, skip_owner=None, skip_client=None):
    # The two ideal even deadlines are each 100 us before the window edge.
    origin = 17*NS
    start = origin + 2*NS//HZ + 100_000
    end = start + NS
    all_rows = []
    for t in range(1, 81):
        due = t*NS//HZ
        late = (lateness or {}).get(t, 0)
        mono = due+late
        wall = origin+mono+wall_shift(mono)
        all_rows.append(dict(tick=t, source_ns=wall, sample_ns=wall, source_mono_ns=mono,
                             end_mono_ns=mono+1, work_ns=1, start_late_ns=late))
    pre = [r for r in all_rows if r['source_ns'] < start][-1]
    post = [r for r in all_rows if r['source_ns'] >= end]
    selected = [r for r in all_rows if start <= r['source_ns'] < end]
    rows = [r for r in selected if r['tick'] != skip_owner]
    owner = dict(roomID=7, startNS=start, endNS=end, worldEpoch=5, worldClockStartNS=origin,
                 worldClockStartTick=0, preWindowSampleNS=pre['source_ns'], postWindowSampleNS=post[0]['source_ns'],
                 completeWindow=True, tickOverflow=0, tickCount=len(rows),
                 tickSpool=dict(sealed=True, writtenRows=len(rows), overflowRows=0))
    seats = []
    for seat in (1, 2):
        even = [r for r in selected if not r['tick']%2 and (seat == 1 or r['tick'] != skip_client)]
        h = hashlib.sha256()
        for r in even:
            h.update(struct.pack('>QQ', r['tick'], r['source_ns']))
        seats.append(dict(seat=seat, worldEpoch=5, frames=len(even), firstTick=even[0]['tick'],
                          lastTick=even[-1]['tick'], firstSourceNS=even[0]['source_ns'],
                          lastSourceNS=even[-1]['source_ns'], sourceSHA256=h.hexdigest(),
                          firstStreamOrdinal=1, lastStreamOrdinal=len(even), postWindowFrame=True,
                          lastReadTick=next(r['tick'] for r in post if not r['tick']%2)))
    return audit_room(start, end, owner, dict(roomID=7, startNS=start, endNS=end, requested=2, seats=seats), rows, 2)


class WindowEdgesTest(unittest.TestCase):
    def test_on_time_and_unrecorded_odd_post(self):
        a = example()
        self.assertTrue(a['usableAuthorityEdges'])
        self.assertEqual((a['actualEven'], a['idealEvenTickRangeInclusive']), (30, [4, 62]))
        self.assertEqual(a['start']['lastPreEven']['sourceOffsetNS'], -100_000)
        self.assertEqual(a['end']['lastInStep']['sourceOffsetNS'], -100_000)
        self.assertEqual(a['end']['firstPostStep']['tick'], 63)
        self.assertEqual(a['end']['nextEven']['tick'], 64)
        self.assertIsNone(a['end']['nextEven']['sourceOffsetNS'])
        self.assertEqual(a['clients']['tailTickHistogram'], {64: 2})
        self.assertTrue(a['clients']['allRequestedFullAndAdjacentTail'])

    def test_last_even_just_late_and_half_open(self):
        for extra in (0, 1, 57_000):
            with self.subTest(extra=extra):
                a = example(lateness={62: 100_000+extra})
                self.assertEqual((a['actualEven'], a['edgeCountDecomposition']['endShiftPublications']), (29, -1))
                self.assertEqual(a['edgeCountDecomposition']['interiorDelta'], 0)
                p = a['end']['nextEven']
                self.assertEqual((p['tick'], p['sourceOffsetNS'], p['idealOriginDueOffsetNS']), (62, extra, -100_000))
                self.assertIsNone(p['sourceMonoNS'])  # even though the fixture creator knows it
                self.assertNotIn('sourceMinusDueMonoNS', p)
                self.assertEqual(a['clients']['tailTickHistogram'], {62: 2})
                self.assertTrue(a['clients']['allRequestedFullAndAdjacentTail'])

    def test_slightly_late_first_even_enters_exactly_at_start(self):
        a = example(lateness={2: 100_000})
        self.assertEqual((a['actualEven'], a['actualEvenTickRangeInclusive']), (31, [2, 62]))
        self.assertEqual(a['edgeCountDecomposition']['startShiftPublications'], -1)
        self.assertEqual(a['start']['firstInStep']['sourceOffsetNS'], 0)

    def test_clock_difference_larger_than_a_whole_publication(self):
        a = example(wall_shift=lambda mono: -(mono//12))
        self.assertEqual(a['actualEven'], 32)
        self.assertLess(a['firstToLastWallMinusMonoSpanNS'], -NS//30)
        self.assertEqual(a['nonconformingDeadlineRows'], 0)
        self.assertEqual(a['end']['lastInStep']['sourceMinusDueMonoNS'], 0)
        self.assertEqual(a['edgeCountDecomposition']['endShiftPublications'], 2)
        self.assertEqual(a['edgeCountDecomposition']['interiorDelta'], 0)
        self.assertTrue(a['clients']['allRequestedFullAndAdjacentTail'])

    def test_missing_interior_is_not_a_boundary_crossing(self):
        a = example(skip_owner=30)
        self.assertEqual((a['actualEven'], a['sequenceBreaks'], a['edgeCountDecomposition']['interiorDelta']), (29, 1, -1))
        self.assertFalse(a['usableAuthorityEdges'])
        self.assertIsNone(a['end']['firstPostStep']['tick'])
        self.assertFalse(a['clients']['allRequestedFullAndAdjacentTail'])
        # Dropping the middle only on one socket still leaves both tail ticks intact.
        a = example(skip_client=30)
        self.assertTrue(a['usableAuthorityEdges'])
        self.assertEqual((a['actualEven'], a['clients']['adjacentTailSeats'], a['clients']['fullAndAdjacentTailSeats']), (30, 2, 1))
        self.assertFalse(a['clients']['allRequestedFullAndAdjacentTail'])


if __name__ == '__main__':
    unittest.main()
