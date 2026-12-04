"""Candidate provenance only; all original A+B workload/SLO rules are reused."""
import unittest
import validate_owner_open as verify


class CandidateProvenanceTests(unittest.TestCase):
    def test_original_evidence_without_new_fields(self):
        self.assertEqual(verify.candidate_selection({}), (False, False, 'worldtbsownerperf'))
        verify.verify_raw_candidate({}, False)

    def test_old_cache_evidence(self):
        metadata = dict(control_snapshot_cache=True, build_tags='worldtbsownerperf,worldtbssnapshotcache')
        self.assertEqual(verify.candidate_selection(metadata), (True, False, metadata['build_tags']))
        verify.verify_raw_candidate({}, False)

    def test_explicit_memory_evidence(self):
        metadata = dict(control_snapshot_cache=False, control_memory_candidates=True,
                        build_tags='worldtbsownerperf,worldtbsmemorycandidate')
        self.assertEqual(verify.candidate_selection(metadata), (False, True, metadata['build_tags']))
        verify.verify_raw_candidate(dict(control_memory_candidates=True), True)

    def test_mutually_exclusive_modes(self):
        with self.assertRaises(ValueError):
            verify.candidate_selection(dict(control_snapshot_cache=True, control_memory_candidates=True,
                build_tags='worldtbsownerperf,worldtbssnapshotcache,worldtbsmemorycandidate'))

    def test_non_boolean_selection(self):
        for field in ['control_snapshot_cache', 'control_memory_candidates']:
            for value in [1, 0, 'true', None]:
                with self.subTest(field=field, value=value), self.assertRaises(ValueError):
                    verify.candidate_selection({field: value})

    def test_missing_or_mixed_tags(self):
        for metadata in [dict(control_memory_candidates=True),
                         dict(build_tags='worldtbsownerperf,worldtbsmemorycandidate'),
                         dict(control_memory_candidates=True, build_tags='worldtbsownerperf,worldtbssnapshotcache')]:
            with self.subTest(metadata=metadata), self.assertRaises(ValueError):
                verify.candidate_selection(metadata)

    def test_raw_does_not_silently_fallback(self):
        for raw in [{}, dict(control_memory_candidates=False), dict(control_memory_candidates=1),
                    dict(control_memory_candidates='true')]:
            with self.subTest(raw=raw), self.assertRaises(ValueError):
                verify.verify_raw_candidate(raw, True)
        with self.assertRaises(ValueError):
            verify.verify_raw_candidate(dict(control_memory_candidates=True), False)

    def test_original_limits_unchanged(self):
        self.assertEqual(verify.check.limits_for('memory400'), {
            'A': dict(e2e_p99_ms=800, step_p95_ms=600, commit_p99_ms=75, rss_bytes=400*1048576),
            'B': dict(e2e_p99_ms=1500, step_p95_ms=1000, commit_p99_ms=50, rss_bytes=400*1048576),
        })
        cases = verify.check.matrix()
        self.assertEqual(sum(c['stage']=='target' for _,c in cases), 12)
        self.assertEqual(sum(c['stage']=='overload' for _,c in cases), 4)


if __name__ == '__main__':
    unittest.main()
