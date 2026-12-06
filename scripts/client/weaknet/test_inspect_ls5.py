"""Offline reader and CLI checks on synthetic terminal documents; no benchmark."""
import json
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest

from inspect_ls5 import report
from test_lockstep_down_history5_metrics import fixture


def documents():
    client, server, ready = fixture()
    client['options'] = dict(Role='client', SDK='go', Mode='hybrid', Scenario='lockstep', Players=100,
                             SingleRoomStudy=True, Warmup=ready['warmup_ns'], Duration=ready['duration_ns'])
    case = dict(fixture='lockstep-runtime100-v1', mode='hybrid', client_sdk='go', scenario='lockstep', players=100,
                room_count=1, single_room_study=True, measurement_started=True, client_start_unix_ns=ready['started_unix_ns'])
    return case, client, server, ready


class ReadCase(unittest.TestCase):
    def test_exact_failed_unknown_are_separate(self):
        case, client, server, ready = documents()
        client['clients'][1]['lockstep_ledger']['applied'][2]['sha256'] = 'f'*64
        del client['clients'][2]
        observed = report(case, client, server, ready, include_frames=True)
        seats = observed['players']
        self.assertEqual([p['player'] for p in seats], list(range(1, 101)))
        self.assertEqual([p['status'] for p in seats[:3]], ['complete', 'failed', 'unknown'])
        self.assertEqual([f['prefix_exact'] for f in seats[1]['frames']], [True, False, False])
        self.assertEqual(seats[1]['wrong_hash'], 1)
        self.assertNotIn('frames', seats[2])
        self.assertEqual(sum(p.get('exact', 0) for p in seats), observed['summary']['exact_frame_seats'])

    def test_unrelated_case_and_invalid_clock(self):
        case, client, server, ready = documents()
        with self.assertRaises(ValueError):
            report(dict(case, client_start_unix_ns=1), client, server, ready)
        with self.assertRaises(ValueError):
            report(dict(case, room_count=True), client, server, ready)
        server['frame_clock']['boot_id'] = 'b'*64
        result = report(case, client, server, ready)
        self.assertIsNone(result['summary']['correctness_pass'])
        self.assertTrue(all(p['status'] == 'unknown' and 'exact' not in p for p in result['players']))
        self.assertEqual(result['verdict'], dict(strict_frame_chain='unknown', connection_capture='passed', overall='unknown'))

    def test_combined_clock_limit_not_an_elapsed_time_tolerance(self):
        docs = documents(); client, server = docs[1:3]
        server['frame_clock']['uncertainty_ns'] = 1_000_000 - client['frame_clock']['uncertainty_ns']
        self.assertEqual(report(*docs)['verdict']['overall'], 'passed')
        server['frame_clock']['uncertainty_ns'] += 1
        result = report(*docs)
        self.assertEqual(result['verdict'], dict(strict_frame_chain='unknown', connection_capture='passed', overall='unknown'))
        self.assertEqual(result['players'][0]['snapshot_resume'], dict(status='unknown', new_releases=None))

    def test_fail_and_capture_end_are_a_pair_of_client_elapsed_times(self):
        docs = documents()
        seat = docs[1]['clients'][0]
        cap = seat['CaptureEndNS']
        for closed, errors, status in [
            (0, None, 'passed'), (0, [], 'passed'), (0, ['untimed'], 'unknown'),
            (1, ['warmup'], 'failed'), (cap-1, ['drain'], 'failed'), (cap, ['at deadline'], 'failed'),
            (cap+1, ['first during shutdown', 'later'], 'passed'),
            (1, None, 'unknown'), (cap, [], 'unknown'), (cap+1, None, 'unknown'),
            (True, [], 'unknown'), (-1, ['bad time'], 'unknown'), ('1', ['bad time'], 'unknown'),
            (0, 'error', 'unknown'), (cap+1, [None], 'unknown'), (cap+1, [''], 'unknown'), (cap, ['x']*9, 'unknown'),
        ]:
            with self.subTest(closed=closed, errors=errors):
                seat.update(ClosedNS=closed, Errors=errors)
                observed = report(*docs)
                self.assertEqual(observed['verdict'], dict(strict_frame_chain='passed', connection_capture=status, overall=status))
                conn = observed['players'][0]['connection_capture']
                self.assertEqual(conn['status'], status)
                if status != 'unknown' and closed:
                    self.assertEqual((conn['first_failure_ns'], conn['capture_end_ns']), (closed, cap))
        for field in ('ClosedNS', 'Errors', 'CaptureEndNS'):
            with self.subTest(missing=field):
                seat.update(ClosedNS=0, Errors=None, CaptureEndNS=cap)
                del seat[field]
                self.assertEqual(report(*docs)['verdict']['connection_capture'], 'unknown')

    def test_roster_deadline_and_bad_ledger(self):
        for change in ('early_end', 'different_deadline', 'extra_row', 'duplicate', 'dropped', 'malformed_gaps'):
            with self.subTest(change=change):
                docs = documents(); rows = docs[1]['clients']
                if change == 'early_end':
                    for r in rows:
                        r.update(CaptureEndNS=1); r['lockstep_ledger']['applied'] = []
                elif change == 'different_deadline':
                    rows[0]['CaptureEndNS'] -= 1
                elif change == 'extra_row':
                    rows.append({'Player': False})
                elif change == 'duplicate':
                    rows[1]['Player'] = rows[0]['Player']
                elif change == 'dropped':
                    rows[0]['lockstep_ledger']['dropped_records'] = 1
                else:
                    rows[0]['lockstep_ledger']['gaps'] = None
                observed = report(*docs)
                self.assertEqual(observed['verdict']['overall'], 'unknown')
                if change in ('dropped', 'malformed_gaps'):
                    self.assertEqual(observed['verdict']['connection_capture'], 'passed')

    def test_snapshot_only_vs_real_successor_and_excluded_tail(self):
        docs = documents(); seat = docs[1]['clients'][0]; cap = seat['CaptureEndNS']
        d = seat['lockstep_ledger']; before, _, frame3, first, following, _ = d['applied']
        d['snapshots'] = [dict(ns=frame3['ns']+1, frame=3)]
        d['applied'] = [before]
        # Legacy counters and a genuine but post-deadline release prove no in-capture resumption.
        seat.update(ACKComplete=True, Frames=[first], RecoveryResumedNS=first['ns'])
        d['after_capture_end'] = dict(applied=[dict(first, ns=cap+1)], gaps=[], snapshots=[])
        observe = lambda: report(*docs, include_frames=True)['players'][0]
        self.assertEqual(observe()['snapshot_resume'], dict(status='not_observed', new_releases=0))
        d['applied'].append(dict(first, ns=cap))
        d['after_capture_end']['applied'] = [dict(following, ns=cap+1)]
        player = observe()
        self.assertEqual(player['snapshot_resume'], dict(status='observed', new_releases=1))
        self.assertEqual([f['prefix_exact'] for f in player['frames']], [False, False, False])
        self.assertEqual((player['status'], player['equal'], player['missing']), ('failed', 1, 2))

    def test_snapshot_suffix_is_anchored_ordered_new_matching_and_causal(self):
        for change, status, count in [('no_install', 'not_installed', 0), ('valid', 'observed', 3),
                                      ('wrong_hash', 'not_observed', 0), ('wrong_ops', 'not_observed', 0),
                                      ('jump', 'not_observed', 0), ('tie', 'unknown', None),
                                      ('noncausal', 'unknown', None), ('rewind_replay', 'not_observed', 0),
                                      ('second_install', 'observed', 1)]:
            with self.subTest(change=change):
                docs = documents(); d = docs[1]['clients'][0]['lockstep_ledger']; seq = d['applied']
                if change != 'no_install':
                    d['snapshots'] = [dict(ns=seq[2]['ns']+1, frame=3)]
                    d['applied'] = [seq[0], *seq[3:]]
                if change == 'wrong_hash': seq[3]['sha256'] = 'e'*64
                if change == 'wrong_ops': seq[3]['ops'] += 1
                if change == 'jump': del d['applied'][1]
                if change == 'tie': d['snapshots'][0]['ns'] = seq[3]['ns']
                if change == 'noncausal': d['snapshots'][0]['ns'] = seq[0]['ns']+1
                if change == 'second_install':
                    seq[3]['ops'] += 1  # Break the first anchored suffix; the second really resumes with 6.
                    d['snapshots'].append(dict(ns=seq[4]['ns']+1, frame=5))
                if change == 'rewind_replay':
                    d['snapshots'] = [dict(ns=seq[5]['ns']+1, frame=5)]
                    d['applied'] = [*seq, dict(seq[5], ns=seq[5]['ns']+2)]
                self.assertEqual(report(*docs)['players'][0]['snapshot_resume'], dict(status=status, new_releases=count))


class OfflineCLI(unittest.TestCase):
    def test_process_contract(self):
        script = Path(__file__).with_name('inspect_ls5.py')
        with TemporaryDirectory() as root:
            case_dir = Path(root)

            def run(*flags):
                return subprocess.run([sys.executable, '-B', str(script), *flags, str(case_dir)],
                                      capture_output=True, text=True, timeout=15, check=False)

            names = ('case.json', 'client.json', 'server-final.json', 'ready.json')
            for change, frame, health, overall, code in [
                ('exact', 'passed', 'passed', 'passed', 0), ('hash', 'failed', 'passed', 'failed', 1),
                ('missing', 'unknown', 'unknown', 'unknown', 2), ('both', 'failed', 'unknown', 'failed', 1),
                ('closed', 'passed', 'failed', 'failed', 1), ('untimed', 'passed', 'unknown', 'unknown', 2),
                ('close_and_missing', 'unknown', 'failed', 'failed', 1), ('late', 'passed', 'passed', 'passed', 0),
            ]:
                with self.subTest(change=change):
                    docs = documents(); rows = docs[1]['clients']
                    if change in ('missing', 'both', 'close_and_missing'): rows.pop()
                    if change in ('hash', 'both'): rows[0]['lockstep_ledger']['applied'][2]['sha256'] = 'b'*64
                    if change in ('closed', 'close_and_missing'): rows[0].update(ClosedNS=rows[0]['CaptureEndNS'], Errors=['fail'])
                    if change == 'untimed': rows[0]['Errors'] = ['no time']
                    if change == 'late': rows[0].update(ClosedNS=rows[0]['CaptureEndNS']+1, Errors=['after drain'])
                    for name, doc in zip(names, docs):
                        (case_dir / name).write_text(json.dumps(doc), encoding='utf8')
                    checked = run('--check', '--frames')
                    self.assertEqual(checked.returncode, code, checked.stderr)
                    output = json.loads(checked.stdout)
                    self.assertEqual(output['verdict'], dict(strict_frame_chain=frame, connection_capture=health, overall=overall))
                    self.assertIn('frames', output['players'][0])
                    if change in ('hash', 'missing'):
                        diagnostic = run('--frames')
                        self.assertEqual(diagnostic.returncode, 0, diagnostic.stderr)
                        self.assertEqual(json.loads(diagnostic.stdout), output)
            # Reject duplicate keys and NaN even in otherwise passing input.
            valid = json.dumps(docs[0])[1:]
            for bad in ('{', '[]', '{"players":10,' + valid, '{"extra":NaN,' + valid, None):
                with self.subTest(invalid=bad):
                    path = case_dir / 'case.json'
                    if bad is None:
                        path.unlink()
                    else:
                        path.write_text(bad, encoding='utf8')
                    checked = run('--check')
                    self.assertEqual(checked.returncode, 2)
                    self.assertIn('LS5 evidence unavailable', checked.stderr)
                    self.assertEqual(checked.stdout, '')
