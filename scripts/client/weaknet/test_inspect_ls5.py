"""Reader-level seat identity, coverage and input attribution checks."""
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
