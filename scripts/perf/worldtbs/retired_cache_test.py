"""Retired C1 options must fail before compiling or touching a consumer."""
from pathlib import Path
import os
import subprocess
import sys
import unittest

ROOT = Path(__file__).resolve().parent


class RetiredCacheTests(unittest.TestCase):
    def test_retired_component_entrypoints(self):
        for script in ['owner_cache/component_compare.py', 'owner_cache/diff_compare.py', 'owner_longrun/capacity.py']:
            with self.subTest(script=script):
                done = subprocess.run([sys.executable, str(ROOT / script)], capture_output=True, text=True)
                self.assertNotEqual(done.returncode, 0)
                self.assertIn('retired', done.stdout + done.stderr)

    def test_live_runners_reject_cache_before_inputs(self):
        configurations = [
            ('owner_open/run.py', ['--project', '/missing-consumer', '--out', '/unused-output']),
            ('owner_longrun/run.py', ['--base-project', '/missing-consumer', '--base-manifest', '/missing-manifest', '--out', '/unused-output']),
        ]
        for script, args in configurations:
            with self.subTest(script=script):
                done = subprocess.run([sys.executable, str(ROOT / script), '--control-snapshot-cache', *args],
                                      capture_output=True, text=True, env=os.environ.copy())
                self.assertNotEqual(done.returncode, 0)
                self.assertIn('C1 parse cache is retired', done.stderr)
                self.assertNotIn('FileNotFoundError', done.stderr)


if __name__ == '__main__':
    unittest.main()
