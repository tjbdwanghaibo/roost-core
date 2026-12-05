"""Synthetic terminal ledgers only: no runner, sockets, subprocesses, files or VM."""
from copy import deepcopy
import hashlib
import unittest

import lockstep_down_history5_metrics as m

MS = 1_000_000
NS = 1000 * MS
LO, HI = m.LO, m.HI
OFFSET = -3*NS
CLOCK = dict(schema='linux_frame_clock_v1', origin_ns=20*NS, uncertainty_ns=100,
             time_namespace='4:77', boot_id='a'*64)


def fixture():
    # The two origins differ by 3 seconds. Cut 1 is pre-window, cut 2 starts
    # exactly at LO, and cut 5 at HI is excluded. Cut 2 is an empty frame.
    times = [LO-100*MS, LO, LO+50*MS, HI-MS, HI, HI+50*MS]
    cuts = [dict(frame=f, ns=t-OFFSET, ops=k, sha256=hashlib.sha256(str(f).encode()).hexdigest())
            for f, (t, k) in enumerate(zip(times, [2, 0, 3, 1, 2, 0]), 1)]
    # A single Observe call releases 2 and 3 together; 4 is applied in drain.
    at = [LO-10*MS, LO+100*MS, LO+100*MS, HI+9*MS, HI+9*MS, HI+100*MS]
    applied = [dict(e, ns=t) for e, t in zip(cuts, at)]
    clients = [dict(Player=p, CaptureEndNS=16*NS, ClosedNS=0, Errors=None,
                    lockstep_ledger=dict(schema=m.SCHEMA, overflow=False, dropped_records=0,
                                         applied=deepcopy(applied), gaps=[], snapshots=[]))
               for p in range(1, 101)]
    c = dict(frame_clock=CLOCK.copy(), started_unix_ns=400, clients=clients)
    s = dict(frame_clock=dict(CLOCK, origin_ns=CLOCK['origin_ns']+OFFSET),
             Details={'lockstep_ledger': dict(schema=m.SCHEMA, committed=cuts, matches_created=1, seats=100,
                                              game_broadcast_depth=3, overflow=False, dropped_records=0)})
    ready = dict(started_unix_ns=400, started_monotonic_ns=CLOCK['origin_ns'], monotonic_uncertainty_ns=50,
                 players=100, warmup_ns=LO, duration_ns=HI-LO)
    return c, s, ready


def seat(c, n=1):
    return c['clients'][n-1]['lockstep_ledger']


def gap(ns, flag, nxt):
    return dict(ns=ns, open=flag, next=nxt)


def values(row, *keys):
    return tuple(row[k] for k in keys)


class ExactFrameMetrics(unittest.TestCase):
    def test_complete_100_empty_batch_window_origin_and_drain_not_ack(self):
        c, s, rd = fixture()
        # A missing business ACK is not a missing applied frame; neither highest
        # frame nor business counters are admissible substitutes for the ledger.
        c['clients'][8].update(ACKComplete=False, Frames=[], Samples=[{'ack_ns': 0}])
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'metrics_status', 'correctness_pass', 'frame_evidence_complete'), ('observed', True, True))
        self.assertEqual(values(row, 'authority_frames', 'authority_empty_frames', 'authority_ops', 'expected_frame_seats',
                                'expected_op_seats', 'exact_frame_seats', 'equal_op_seats'), (3, 1, 4, 300, 400, 300, 400))
        self.assertEqual(values(row, 'frames_complete_100', 'players_complete', 'unknown_frame_seats', 'missing_frame_seats'), (3, 100, 0, 0))
        self.assertEqual(raw['commit_to_apply'], [100., 50., 10.]*100)
        self.assertEqual(values(row, 'progress_releases_in_window', 'progress_instants', 'progress_interval_samples',
                                'progress_interval_p99_ms', 'player_longest_no_progress_p99_ms'), (200, 100, 0, None, 7900.))
        self.assertEqual(values(row, 'gap_episodes', 'assembler_gap_samples', 'assembler_gap_p99_ms'), (0, 0, None))
        self.assertEqual(row['server_minus_client_origin_ns'], OFFSET)
        self.assertEqual(row['boundary_near_cuts'], 1)

    def test_hash_and_ops_are_independent_even_when_one_matches(self):
        c, s, rd = fixture()
        seat(c)['applied'][2]['sha256'] = 'b'*64
        seat(c, 2)['applied'][3]['ops'] = 2
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'correctness_pass', 'frame_evidence_complete', 'players_failed', 'players_complete'), (False, True, 2, 98))
        self.assertEqual(values(row, 'wrong_hash_frame_seats', 'wrong_ops_frame_seats', 'missing_frame_seats'), (1, 1, 0))
        self.assertEqual(values(row, 'equal_frame_seats', 'equal_op_seats', 'exact_frame_seats', 'exact_op_seats'), (298, 396, 297, 395))
        self.assertEqual(values(row, 'frames_complete_100', 'frames_failed', 'frames_unknown'), (1, 2, 0))
        self.assertEqual(len(raw['commit_to_apply']), 298)

    def test_prefix_duplicate_and_wrong_content_break_exact_not_window_equality(self):
        c, s, rd = fixture(); ledger = seat(c); prefix = ledger['applied'][0]
        ledger['applied'].insert(1, dict(prefix, ns=prefix['ns']+1))
        seat(c, 2)['applied'][0].update(ops=3, sha256='d'*64)
        row, _ = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'prefix_failed_players', 'players_failed', 'frames_failed', 'exact_frame_seats',
                                'equal_frame_seats', 'duplicate_extra_releases'), (2, 2, 3, 294, 300, 0))

    def test_duplicate_wrong_order_and_unknown_extra_id(self):
        c, s, rd = fixture()
        seq = seat(c)['applied']
        seq[1], seq[2] = seq[2], seq[1]  # same completion instant, but different release order
        seq.append(dict(seq[3], ns=15*NS))  # duplicated after window and drain processing
        seat(c, 2)['applied'].insert(0, dict(seq[0], frame=999, ns=1))
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'out_of_order_frame_seats', 'duplicate_frame_seats', 'duplicate_extra_releases',
                                'releases_without_commit', 'players_failed', 'frames_complete_100'), (2, 1, 1, 1, 2, 0))
        self.assertEqual(len(raw['commit_to_apply']), 297)

    def test_snapshot_jump_not_duplicate_not_progress_missing_at_terminal(self):
        c, s, rd = fixture()
        d = seat(c); d['snapshots'] = [{'frame': 3, 'ns': LO+90*MS}]
        d['applied'] = [d['applied'][0], *d['applied'][3:]]
        c['clients'][0].update(Frames=[{'frame': 4, 'ns': LO+92*MS}], Samples=[{'applied_ns': LO+94*MS}])
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'snapshot_skipped_frame_seats', 'missing_frame_seats', 'duplicate_frame_seats',
                                'out_of_order_frame_seats', 'snapshot_installs', 'players_with_progress'), (2, 2, 0, 0, 1, 99))
        self.assertEqual(values(row, 'missing_op_seats', 'equal_frame_seats', 'exact_frame_seats', 'commit_to_apply_samples'), (3, 298, 297, 298))
        self.assertEqual((raw['player_longest_no_progress'][0], row['player_longest_no_progress_p99_ms'],
                          row['player_longest_no_progress_max_ms']), (8000., 7900., 8000.))

    def test_entire_window_never_advances_known_vs_absent_observation(self):
        c, s, rd = fixture(); seat(c)['applied'] = []
        del seat(c, 2)['applied']
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'release_ledger_players', 'gap_players', 'missing_frame_seats', 'unknown_frame_seats',
                                'players_failed', 'players_unknown', 'players_proven_complete', 'players_complete'),
                         (99, 100, 3, 3, 1, 1, 98, None))
        self.assertEqual(values(row, 'commit_to_apply_samples', 'player_longest_no_progress_samples',
                                'player_longest_no_progress_max_ms', 'correctness_pass'), (294, 99, 8000., False))
        self.assertNotIn(8000., raw['commit_to_apply'])
        for c0 in c['clients']: del c0['lockstep_ledger']
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'missing_frame_seats', 'unknown_frame_seats', 'correctness_pass',
                                'commit_to_apply_samples', 'frames_unknown'), (None, 300, None, None, 3))
        self.assertFalse(any(raw.values()))

    def test_window_scope_and_incomplete_capture(self):
        c, s, rd = fixture(); c['clients'][0]['CaptureEndNS'] = LO+200*MS
        seat(c)['applied'] = seat(c)['applied'][:3]
        row, _ = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'known_frame_seats', 'missing_frame_seats', 'unknown_frame_seats', 'correctness_pass',
                                'frames_complete_100', 'frames_proven_complete_100', 'frames_unknown', 'progress_players'),
                         (299, 0, 1, None, None, 2, 1, 99))

    def test_gap_episodes_censoring_open_forever_snapshot_ends_episode(self):
        c, s, rd = fixture()
        seat(c)['gaps'] = [gap(LO-50*MS, True, 1), gap(LO+10*MS, False, 2),
                           gap(LO+20*MS, True, 2), gap(LO+100*MS, False, 4),
                           gap(HI-40*MS, True, 4), gap(HI, False, 5)]
        seat(c, 2)['gaps'] = [gap(LO-100*MS, True, 1)]  # no later close even in drain
        seat(c, 3)['gaps'] = [gap(LO+20*MS, True, 2), gap(LO+120*MS, False, 4)]
        seat(c, 3)['snapshots'] = [{'frame': 3, 'ns': LO+120*MS}]
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'gap_episodes', 'gap_closed_in_window', 'gap_left_clipped', 'gap_right_clipped',
                                'gap_unclosed_at_capture', 'gap_closed_by_snapshot'), (5, 1, 2, 2, 1, 1))
        self.assertEqual(raw['assembler_gap'], [80.]); self.assertEqual(row['assembler_gap_max_ms'], 80.)
        seat(c)['gaps'] = []
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'gap_episodes', 'assembler_gap_samples', 'assembler_gap_p99_ms'), (2, 0, None))
        seat(c, 2)['gaps'].append(gap(LO+1, True, 2))
        row, _ = m.analyze(c, s, rd)
        self.assertIn('invalid gap transition', row['metrics_reason'])
        self.assertEqual((row['gap_players'], row['release_ledger_players']), (99, 100))

    def test_calibration_causal_anomalies_and_time_order_fail_closed(self):
        c, s, rd = fixture(); d = seat(c)
        d['applied'][1]['ns'] = LO-100  # within calibration error but still negative
        d['applied'][2]['ns'] = LO+50*MS-201
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'commit_to_apply_negative_within_error', 'commit_to_apply_negative_anomalous',
                                'commit_to_apply_samples'), (1, 1, 298))
        self.assertNotIn(0., raw['commit_to_apply'])
        # Decreasing event clocks, unlike decreasing *IDs*, are broken timing evidence.
        seat(c, 2)['applied'][1]['ns'] = 1
        seat(c, 3)['gaps'] = [gap(LO+10, True, 2), gap(LO+9, False, 3)]
        row, _ = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'release_ledger_players', 'gap_players', 'unknown_frame_seats'), (99, 99, 3))
        for change in ({'boot_id': 'b'*64}, {'time_namespace': '4:78'}, {'uncertainty_ns': 1_000_000}):
            bad = dict(s, frame_clock=dict(s['frame_clock'], **change))
            row, raw = m.analyze(c, bad, rd)
            self.assertIsNone(row['missing_frame_seats']); self.assertIsNone(row['commit_to_apply_samples']); self.assertFalse(any(raw.values()))

    def test_no_start_clockless_or_wrong_ready_do_not_create_data(self):
        c, s, rd = fixture()
        for a, b, ready, status in [({'connect_errors': ['dial']}, s, {}, 'not_started'),
                                    (c, s, {}, 'unknown'), (c, s, dict(rd, started_unix_ns=401), 'unknown'),
                                    (c, s, dict(rd, players=True), 'unknown'), (None, None, None, 'unknown')]:
            row, raw = m.analyze(a, b, ready)
            self.assertEqual(row['metrics_status'], status); self.assertIsNone(row['authority_frames']); self.assertIsNone(row['assembler_gap_samples'])
            self.assertFalse(any(raw.values()))

    def test_authority_rejects_holes_bad_fields_wrong_roster_keeps_other_players(self):
        c, s, rd = fixture(); auth = s['Details']['lockstep_ledger']
        for edit in (lambda a: a['committed'].pop(0), lambda a: a['committed'][1].update(ns=1),
                     lambda a: a['committed'][2].update(ops=True), lambda a: a['committed'][3].update(sha256='xyz'),
                     lambda a: a.pop('committed'), lambda a: a.update(schema='legacy')):
            broken = deepcopy(auth); edit(broken)
            row, _ = m.analyze(c, dict(s, Details={'lockstep_ledger': broken}), rd)
            self.assertIsNone(row['authority_frames']); self.assertIsNone(row['commit_to_apply_p99_ms'])
        c['clients'][1]['Player'] = 1  # duplicate seat 1 cannot cover seat 2
        row, _ = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'players_complete', 'players_proven_complete', 'players_unknown', 'unknown_frame_seats',
                                'frames_complete_100', 'frames_unknown'), (None, 98, 2, 6, None, 3))
        row, _ = m.analyze(c, dict(frame_clock=s['frame_clock'], lockstep_ledger=auth), rd)
        self.assertEqual(row['authority_frames'], 3)

    def test_match_configuration_overflow_and_missing_coverage_never_attest_100(self):
        c, s, rd = fixture(); auth = s['Details']['lockstep_ledger']
        for k, value in [('matches_created', 0), ('matches_created', True), ('seats', 20), ('game_broadcast_depth', 2),
                         ('overflow', True), ('overflow', 0), ('dropped_records', 1), ('dropped_records', False)]:
            for remove in (False, True):
                bad = auth.copy(); bad[k] = value
                if remove: del bad[k]
                row, raw = m.analyze(c, dict(s, Details={'lockstep_ledger': bad}), rd)
                self.assertFalse(row['frame_evidence_complete']); self.assertIsNone(row['exact_frame_seats']); self.assertFalse(any(raw.values()))
        seat(c)['overflow'] = True; seat(c, 2)['dropped_records'] = 1; del seat(c, 3)['overflow']
        seat(c, 4)['snapshots'] = None
        row, _ = m.analyze(c, s, rd)
        self.assertFalse(row['frame_evidence_complete']); self.assertFalse(row['experience_evidence_complete']); self.assertIsNone(row['correctness_pass'])
        self.assertEqual(values(row, 'release_ledger_players', 'unknown_frame_seats', 'missing_frame_seats', 'frames_unknown',
                                'commit_to_apply_samples'), (96, 12, 0, 3, 288))

    def test_capture_end_race_tail_is_not_application_and_must_be_disjoint(self):
        c, s, rd = fixture(); d = seat(c)
        late = dict(d['applied'][3], ns=16*NS+1); d['applied'] = d['applied'][:3]
        d['after_capture_end'] = dict(applied=[late], snapshots=[], gaps=[])
        row, _ = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'missing_frame_seats', 'unknown_frame_seats', 'commit_to_apply_samples',
                                'correctness_pass'), (1, 0, 299, False))
        late['ns'] = 16*NS
        row, _ = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'missing_frame_seats', 'unknown_frame_seats', 'release_ledger_players', 'correctness_pass'), (0, 3, 99, None))

    def test_repeated_release_in_drain_cannot_erase_measured_progress(self):
        c, s, rd = fixture(); d = seat(c)
        d['applied'][1]['ns'] = LO+90*MS
        d['applied'].append(dict(d['applied'][2], ns=15*NS))
        row, raw = m.analyze(c, s, rd)
        self.assertEqual(values(row, 'duplicate_frame_seats', 'progress_instants', 'progress_releases_in_window'), (1, 101, 200))
        self.assertEqual(raw['progress_interval'], [10.])
        self.assertEqual(values(row, 'commit_to_apply_samples', 'player_longest_no_progress_max_ms',
                                'worst_no_progress_player'), (299, 7900., 1))

    def test_truncated_server_not_completed_by_late_controller_event(self):
        c, s, rd = fixture(); auth = s['Details']['lockstep_ledger']; auth['committed'] = auth['committed'][:1]
        s['Events'] = [dict(kind='measurement_finished', ns=20*NS)]
        row, raw = m.analyze(c, s, rd)
        self.assertIs(row['authority_window_covered'], False); self.assertIsNone(row['authority_frames'])
        self.assertIsNone(row['correctness_pass']); self.assertFalse(any(raw.values()))

    def test_contiguous_releases_with_long_silence_and_no_observed_gap(self):
        c, s, rd = fixture(); d = seat(c); d['applied'][2]['ns'] = HI-200*MS
        row, raw = m.analyze(c, s, rd)
        self.assertTrue(row['correctness_pass']); self.assertEqual(row['gap_episodes'], 0)
        self.assertIsNone(row['assembler_gap_p99_ms']); self.assertEqual(raw['progress_interval'], [7700.])
        self.assertEqual(raw['player_longest_no_progress'][0], 7700.)
        self.assertIn(7750., raw['commit_to_apply'])

    def test_cross_round_pool_weights_observations_not_means_and_no_empty_p99(self):
        a, b = m.raw_samples(), m.raw_samples()
        a['commit_to_apply'] = [10.]*100; b['commit_to_apply'] = [900.]
        pooled = m.summarize_samples({k: a[k]+b[k] for k in m.SAMPLE_KEYS})
        self.assertEqual(values(pooled, 'commit_to_apply_p99_ms', 'commit_to_apply_max_ms',
                                'commit_to_apply_samples', 'assembler_gap_p99_ms'), (10., 900., 101, None))


if __name__ == '__main__':
    unittest.main()
