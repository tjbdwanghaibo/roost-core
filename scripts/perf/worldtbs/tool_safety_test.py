"""Entry-point trust/order and immutable-input tests; no performance run."""
import hashlib
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import unittest
import uuid

import validate_owner_open as verifier


class ToolSafetyTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(os.environ['WORLDTBS_TEST_WORK']) / uuid.uuid4().hex
        self.root.mkdir(parents=True)
        self.marker = self.root / 'evaluator-executed'
        self.evaluator = self.root / 'candidate.py'
        self.payload = ('from pathlib import Path\nPath(' + repr(str(self.marker)) +
                        ').write_text("executed")\n').encode()
        self.evaluator.write_bytes(self.payload)
        self.key = 'scripts/perf/worldtbs/owner_open/check.py'
        self.sources = {self.key: hashlib.sha256(self.payload).hexdigest()}
        self.generated = {}

    def manifests(self):
        (self.root / 'sources.sha256.json').write_text(json.dumps(self.sources))
        (self.root / 'generated.sha256.json').write_text(json.dumps(self.generated))

    def archive(self, members):
        with tarfile.open(self.root / 'source-inputs.tar.gz', 'w:gz') as tar:
            for name, data in members:
                member = tarfile.TarInfo(name)
                member.size = len(data)
                tar.addfile(member, io.BytesIO(data))

    def rejects_before_execution(self):
        with self.assertRaises(ValueError):
            verifier.load_frozen_evaluator(self.root, self.evaluator)
        self.assertFalse(self.marker.exists(), 'unverified evaluator executed')

    def test_digest_is_checked_before_import(self):
        self.sources[self.key] = '0' * 64
        self.manifests()
        self.rejects_before_execution()

    def test_archive_bytes_are_checked_before_import(self):
        self.manifests()
        self.archive([('repo/' + self.key, b'changed')])
        self.rejects_before_execution()

    def test_other_frozen_input_is_checked_before_import(self):
        self.generated['input.json'] = hashlib.sha256(b'expected').hexdigest()
        self.manifests()
        self.archive([('repo/' + self.key, self.payload), ('consumer/input.json', b'tampered')])
        self.rejects_before_execution()

    def test_duplicate_archive_member_is_rejected(self):
        self.manifests()
        self.archive([('repo/' + self.key, self.payload)] * 2)
        self.rejects_before_execution()

    def test_matching_frozen_bytes_can_be_loaded(self):
        self.manifests()
        self.archive([('repo/' + self.key, self.payload)])
        verifier.load_frozen_evaluator(self.root, self.evaluator)
        self.assertTrue(self.marker.exists())

    def test_direct_cli_rejects_before_import(self):
        self.sources[self.key] = '0' * 64
        self.manifests()
        done = subprocess.run([sys.executable, str(Path(verifier.__file__)), str(self.root),
                               '--evaluator', str(self.evaluator)], capture_output=True, text=True)
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('digest mismatch before import', done.stderr)
        self.assertFalse(self.marker.exists())

    def test_archive_work_cannot_mutate_input_or_output(self):
        source = self.root / 'input'
        source.mkdir()
        (source / 'untouched').write_bytes(b'original')
        output = self.root / 'output'
        script = Path(__file__).parent / 'owner_recycle/archive_recycle_target.py'
        for work in [source, source / 'nested', output, output / 'nested']:
            with self.subTest(work=work):
                done = subprocess.run([sys.executable, str(script), '--input', str(source),
                                       '--out', str(output), '--work', str(work)], capture_output=True, text=True)
                self.assertNotEqual(done.returncode, 0)
                self.assertIn('work directory must be outside', done.stderr)
                self.assertEqual(sorted(p.name for p in source.iterdir()), ['untouched'])
                self.assertEqual((source / 'untouched').read_bytes(), b'original')
                self.assertFalse(output.exists())


if __name__ == '__main__':
    unittest.main()
