"""Deterministic preflight tests; no clocks, processes, network or trial files."""
from copy import deepcopy
from fractions import Fraction
import json
import unittest

from window_phase import choose_start


NS = 1_000_000_000
WALL = 1_800_000_000_000_000_019
PERIOD = Fraction(NS, 60)


def sample(room, origin, n=59, late=0, origin_tick=0, adjustment=0):
    mono = n * NS // 60 + late
    return dict(room=room, tick=origin_tick+n, sourceNS=origin+mono,
                sourceMonoNS=mono, originTick=origin_tick, originUnixNS=origin-adjustment)


class PhaseTest(unittest.TestCase):
    def plan(self, origins, lower=WALL+NS):
        return choose_start(lower, NS, [sample(i+1, o, n=30) for i, o in enumerate(origins)])

    def test_midpoint_across_seam_and_at_seam(self):
        for separation, shift, clearance in [(200_000, 8_333_333, 8_133_333),
                                              (5_000_001, 0, 5_000_001)]:
            with self.subTest(separation=separation):
                r = self.plan([WALL-separation, WALL+separation])
                self.assertEqual((r['shiftNS'], r['minimumScheduledDistanceNS']), (shift, clearance))

    def test_coincident_and_antipodal_and_integer_midpoint_tie(self):
        r = self.plan([WALL, WALL+50_000_000])  # Three periods, one distinct phase.
        self.assertEqual((r['shiftNS'], r['minimumScheduledDistanceNS']), (8_333_333, 8_333_333))
        r = self.plan([WALL, WALL+25_000_000])  # 1.5 periods: two equal gaps.
        self.assertEqual((r['shiftNS'], r['minimumScheduledDistanceNS']), (12_500_000, 4_166_666))
        r = self.plan([WALL, WALL+10_000_001])  # Exact midpoint 5,000,000.5 ns.
        self.assertEqual(r['shiftNS'], 5_000_000)

    def test_large_epoch_and_long_running_origin(self):
        # A tick-by-tick truncated period would lose over 6 s here. Re-anchor
        # the very same rational phases 60 * k ticks later. Vary only the old
        # OnStart wall stamp and actual warmup lateness, not the current offset.
        n, lower = 10_000_000_000, WALL+NS
        cycles = n // 60 * NS
        rows = [sample('B', WALL+2_001-cycles, n, late=81_000, origin_tick=2**62, adjustment=960_001),
                sample('A', WALL-cycles, n, late=57_000, origin_tick=991, adjustment=-35_000)]
        before = deepcopy(rows)
        r = choose_start(lower, 123_457, rows)
        ref = self.plan([WALL+2_001, WALL])
        self.assertEqual(r['shiftNS'], ref['shiftNS'])
        self.assertEqual(r['notBeforeNS'], lower)
        self.assertEqual(r['startNS'], lower+r['shiftNS'])
        self.assertEqual(r['endNS']-r['startNS'], 123_457)  # Never round wall duration.
        self.assertEqual(r['rooms'][0]['sourceLatenessNS'], 57_000)
        self.assertEqual(r['rooms'][0]['projectedOriginNS'], WALL-cycles)
        self.assertEqual(r, choose_start(lower, 123_457, rows[::-1]))
        self.assertEqual(json.loads(json.dumps(r)), r)
        self.assertEqual(rows, before)

    def test_phase_sweep_against_independent_deadline_oracle(self):
        # Compare against absolute Fraction deadlines near the window, not the
        # implementation's modular offsets. A maximum over integer starts can
        # occur only beside a midpoint of adjacent deadlines or at a bound.
        lower = WALL+NS+987
        for second_offset in (0, 1, 2, 499, 999_999, 8_333_333, 8_333_334,
                              12_500_000, 16_666_666, 16_666_667, 25_000_000):
            for first_offset in (0, 13, 4_000_000, 12_499_999):
                origins = [WALL+first_offset, WALL+second_offset]
                r = self.plan(origins, lower)
                deadlines = sorted({o+k*PERIOD for o in origins for k in range(55, 65)})
                candidates = {lower, lower+16_666_666}
                for a, b in zip(deadlines, deadlines[1:]):
                    mid = (a+b)//2
                    candidates.update(t for t in (mid, mid+1) if lower <= t < lower+PERIOD)
                clearance = lambda t: min(abs(t-d) for d in deadlines)
                with self.subTest(origins=origins):
                    self.assertLessEqual(lower, r['startNS'])
                    self.assertLess(r['startNS'], lower+PERIOD)
                    actual = clearance(r['startNS'])
                    self.assertEqual(actual, max(map(clearance, candidates)))
                    self.assertEqual(r['minimumScheduledDistanceNS'], int(actual))

    def test_same_source_stream_boundary_loss_but_real_missing_tick_still_fails(self):
        origins = [WALL, WALL+2_000]
        rows = [sample(i+1, o, late=4_000) for i, o in enumerate(origins)]
        lower, duration = WALL+NS+12_000, 30*NS
        r = choose_start(lower, duration, rows)  # Frozen before constructing any trial events.
        count = 30*60

        def in_window(stream, start):
            return [tick for tick, ts in stream if start <= ts < start+duration]

        def verdict(ticks):
            # Same nominal 60/30 Hz and continuity predicates as check_rooms.
            return (len(ticks) == count and sum(t % 2 == 0 for t in ticks) == count//2
                    and all(b == a+1 for a, b in zip(ticks, ticks[1:])))

        for origin, late in zip(origins, (57_000, 81_000)):
            with self.subTest(late=late):
                stream = [(t, origin+t*NS//60+(late if t == 60+count else 4_000))
                          for t in range(58, 60+count+3)]
                legacy = in_window(stream, lower)
                self.assertEqual((len(legacy), sum(t%2 == 0 for t in legacy)), (1799, 899))
                self.assertFalse(verdict(legacy))
                complete = in_window(stream, r['startNS'])  # Identical actual tick timestamps.
                self.assertTrue(verdict(complete))
                self.assertEqual(complete, list(range(61, 60+count+1)))
                missing = in_window([pair for pair in stream if pair[0] != 800], r['startNS'])
                self.assertEqual((len(missing), sum(t%2 == 0 for t in missing)), (1799, 899))
                self.assertFalse(verdict(missing))

    def test_actual_lateness_is_evidence_not_a_rejection_threshold(self):
        slow = sample(1, WALL, n=1, late=20*NS)
        lower = slow['sourceNS']+1
        r = choose_start(lower, NS, [slow, sample(2, WALL, n=1200)])
        self.assertEqual(r['rooms'][0]['sourceLatenessNS'], 20*NS)
        self.assertEqual(r['rooms'][0]['projectedOriginNS'], WALL)

    def test_reject_bad_or_stale_evidence_and_overflow(self):
        a, b = sample(1, WALL), sample(2, WALL)
        lower = WALL+NS
        bad_fields = {'room': [1, True, '', '  ', -1, None], 'tick': [0, '59', 2**64],
                      'sourceNS': [lower, lower+1, lower-65*NS-1, 0],
                      'originUnixNS': [0, 1.5, WALL-1000*NS], 'sourceMonoNS': [False, 0, b['sourceMonoNS']-1],
                      'originTick': [b['tick'], -1, '0']}
        cases = [(lower, NS, [a, {**b, k: v}]) for k, bad in bad_fields.items() for v in bad]
        cases.extend((lower, NS, [a, {k: v for k, v in b.items() if k != missing}]) for missing in b)
        cases.extend([(lower, NS, []), (lower, NS, [a]), (lower, NS, [a,b,b]),
                      (lower, NS, [a,None]), (lower, NS, (a,b)), (lower, 0, [a,b]),
                      (0, NS, [a,b]), (lower, True, [a,b]), (lower, 2**63-1-lower, [a,b])])
        for args in cases:
            with self.subTest(args=args), self.assertRaises(ValueError):
                choose_start(*args)


if __name__ == '__main__':
    unittest.main()
