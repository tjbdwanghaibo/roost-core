"""The display-path exception must not weaken executable provenance."""
from pathlib import Path
import unittest

from build_info import compare_build_info


class BuildInfoTests(unittest.TestCase):
    def setUp(self):
        self.binary = Path('/relocated/owner-open-perf.test')
        self.payload = 'go1.25.0\n\tpath\texample/test\n\tbuild\t-tags=worldtbsmemorycandidate\n\tbuild\t-race=false\n'
        self.actual = str(self.binary) + ': ' + self.payload
        self.recorded = '/original/owner-open-perf.test: ' + self.payload

    def test_display_path_only(self):
        proof = compare_build_info(self.actual, self.recorded, self.binary)
        self.assertTrue(proof['display_path_changed'])
        self.assertTrue(proof['non_path_payload_equal'])

    def test_same_path(self):
        self.assertFalse(compare_build_info(self.actual, self.actual, self.binary)['display_path_changed'])

    def test_non_path_drift_rejected(self):
        for old, new in [('go1.25.0', 'go1.26.0'), ('worldtbsmemorycandidate', 'worldtbssnapshotcache'),
                         ('-race=false', '-race=true'), ('example/test', 'example/other')]:
            with self.subTest(field=old), self.assertRaises(ValueError):
                compare_build_info(self.actual.replace(old, new), self.recorded, self.binary)

    def test_name_and_current_location_are_checked(self):
        for actual, recorded in [
            (self.actual, self.recorded.replace('owner-open-perf.test', 'another.test')),
            (self.actual.replace('/relocated/', '/different/'), self.recorded),
            (self.actual, 'invalid build info'),
        ]:
            with self.subTest(actual=actual, recorded=recorded), self.assertRaises(ValueError):
                compare_build_info(actual, recorded, self.binary)


if __name__ == '__main__':
    unittest.main()
