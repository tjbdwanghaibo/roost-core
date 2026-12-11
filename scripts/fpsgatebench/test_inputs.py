"""Portable input selection, without launching a role, broker or native helper."""
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from run import DEFAULT_LEVEL, ROOT, resolve_inputs


class InputTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.tmp = Path(tmp.name).resolve()
        self.binary = self.tmp/'bench'
        self.helper = self.tmp/'roost-navbake'
        for p in (self.binary, self.helper):
            p.touch(mode=0o700)

    def test_shared_fixture_and_environment_fallback(self):
        with patch.dict(os.environ, {'ROOST_NAVBAKE': str(self.helper)}):
            self.assertEqual(resolve_inputs(self.binary, DEFAULT_LEVEL, None),
                             (self.binary, ROOT/'testdata/fps/crosscourt', self.helper))

    def test_explicit_helper_wins_and_does_not_fall_back_if_invalid(self):
        with patch.dict(os.environ, {'ROOST_NAVBAKE': str(self.binary)}):
            self.assertEqual(resolve_inputs(self.binary, DEFAULT_LEVEL, self.helper)[2], self.helper)
            self.helper.chmod(0o600)
            with self.assertRaisesRegex(ValueError, '--helper: not an executable'):
                resolve_inputs(self.binary, DEFAULT_LEVEL, self.helper)

    def test_missing_helper_or_fixture_fails_before_launch(self):
        with patch.dict(os.environ, {'ROOST_NAVBAKE': ''}):
            with self.assertRaisesRegex(ValueError, 'pass --helper or set ROOST_NAVBAKE'):
                resolve_inputs(self.binary, DEFAULT_LEVEL, None)
        for name in ('crosscourt.navsource.json', 'placements.json'):
            with self.subTest(name=name), self.assertRaisesRegex(ValueError, name):
                resolve_inputs(self.binary, self.tmp, self.helper)
            (self.tmp/name).touch()


if __name__ == '__main__':
    unittest.main()
