import pathlib, os, json, hashlib, tarfile, io, uuid, unittest, copy, sys, subprocess, shutil
import recycle_evidence as evidence

class EvidenceBindingTests(unittest.TestCase):

    def setUp(self):
        self.root = pathlib.Path(os.environ['RECYCLE_TEST_WORK']) / uuid.uuid4().hex
        self.root.mkdir(parents=True)
        self.labels = ['a_session', 'a_fixture', 'b_session', 'b_fixture']

        def write(name, value):
            p = self.root / name
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_text(json.dumps(value))
        a, b = (b'source payload', b'generated payload')
        legacy = b'legacy rules'
        verifiers = {'recycle_check.py': b'checker fixture', 'recycle_evidence.py': b'evidence fixture', 'owner_open_check.py': legacy}
        write('sources.sha256.json', {'source.bin': hashlib.sha256(a).hexdigest(), 'scripts/perf/worldtbs/owner_open/check.py': hashlib.sha256(legacy).hexdigest()})
        write('generated.sha256.json', {'generated.bin': hashlib.sha256(b).hexdigest()})
        write('verifier.sha256.json', {n: hashlib.sha256(value).hexdigest() for n, value in verifiers.items()})
        (self.root / 'verifier').mkdir()
        for n, value in verifiers.items():
            (self.root / 'verifier' / n).write_bytes(value)
        for name in ['recycle-race.test', 'build-info.json', 'build.log', 'plan-test.log', 'results.json']:
            write(name, {'fixture': name})
        with tarfile.open(self.root / 'source-inputs.tar.gz', 'w:gz') as tar:
            items = [('repo/source.bin', a), ('repo/scripts/perf/worldtbs/owner_open/check.py', legacy), ('consumer/generated.bin', b), *[(f'verifier/{n}', data) for n, data in verifiers.items()]]
            for name, data in items:
                info = tarfile.TarInfo(name)
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
        for label in self.labels:
            for name in ['process.log', 'recycle-observations.json', 'independent-check.json']:
                write(label + '/' + name, {'fixture': name})
            for epoch in range(1, 4):
                for name in ['checks.json', 'initial.json', 'authority.json', 'last-requests.json', 'main.json']:
                    write(f'{label}/epoch-{epoch}/' + name, {'fixture': name})
        self.meta = {'sealed_files_sha256': evidence.seal_files(self.root, self.labels)}

    def test_complete_binding(self):
        evidence.verify_seal(self.root, self.meta, self.labels)

    def test_missing_completion_seal(self):
        with self.assertRaises(ValueError):
            evidence.verify_seal(self.root, {}, self.labels)

    def test_raw_evidence_mix(self):
        p = self.root / 'a_fixture/epoch-2/authority.json'
        p.write_text(json.dumps({'mixed': True}))
        with self.assertRaises(ValueError):
            evidence.verify_seal(self.root, self.meta, self.labels)

    def test_manifest_mix(self):
        p = self.root / 'sources.sha256.json'
        p.write_text(json.dumps({'source.bin': '0' * 64}))
        with self.assertRaises(ValueError):
            evidence.verify_seal(self.root, self.meta, self.labels)

    def test_manifest_archive_disagreement_even_with_refreshed_file_hash(self):
        p = self.root / 'sources.sha256.json'
        p.write_text(json.dumps({'source.bin': '0' * 64}))
        meta = {'sealed_files_sha256': evidence.seal_files(self.root, self.labels)}
        with self.assertRaises(ValueError):
            evidence.verify_seal(self.root, meta, self.labels)

    def test_verifier_archive_mismatch_even_after_reseal(self):
        archive = self.root / 'source-inputs.tar.gz'
        with tarfile.open(archive, 'r:gz') as tar:
            items = [(m.name, tar.extractfile(m).read()) for m in tar.getmembers() if m.isfile()]
        with tarfile.open(archive, 'w:gz') as tar:
            for name, data in items:
                if name == 'verifier/owner_open_check.py':
                    data = b'different legacy rules'
                info = tarfile.TarInfo(name)
                info.size = len(data)
                tar.addfile(info, io.BytesIO(data))
        meta = {'sealed_files_sha256': evidence.seal_files(self.root, self.labels)}
        with self.assertRaises(ValueError):
            evidence.verify_seal(self.root, meta, self.labels)

    def test_missing_required_verifier(self):
        p = self.root / 'verifier.sha256.json'
        p.write_text('{}')
        meta = {'sealed_files_sha256': evidence.seal_files(self.root, self.labels)}
        with self.assertRaises(ValueError):
            evidence.verify_seal(self.root, meta, self.labels)

    def test_case_identity(self):
        cfg = dict(profile='A', scope='session', stage='smoke', cycles=3)
        row = dict(label='a_session', config=cfg, pid=123, functional_preflight_passed=True, independently_verified=True)
        proof = dict(config=cfg, pid=123, functional_verified=True, separate_authorization_probes=True, critical_path_sampling=False, forced_gc_delta=0)
        evidence.validate_case_identity(row, proof, 'a_session')
        for changed in [dict(proof, pid=124), dict(proof, config=dict(cfg, stage='target')), dict(proof, config=dict(cfg, scope='fixture'))]:
            with self.assertRaises(ValueError):
                evidence.validate_case_identity(row, changed, 'a_session')

    def test_optimized_runner_rejected_before_work(self):
        work = pathlib.Path(__file__).resolve().parent
        for name in ['run_recycle_draft.py', 'run_recycle_target.py']:
            done = subprocess.run([sys.executable, '-O', str(work / name), '--help'], capture_output=True, text=True)
            self.assertNotEqual(done.returncode, 0)
            self.assertIn('optimized Python is unsupported', done.stdout + done.stderr)

    def test_frozen_checker_missing_dependency_fails_even_with_development_opt_in(self):
        source = pathlib.Path(__file__).with_name('recycle_check.py')
        shutil.copy2(source, self.root / 'recycle_check.py')
        env = os.environ.copy()
        env['RECYCLE_DEVELOPMENT_FALLBACK'] = '1'
        code = 'import importlib.util; spec=importlib.util.spec_from_file_location("portable",' + repr(str(self.root / 'recycle_check.py')) + ');module=importlib.util.module_from_spec(spec);spec.loader.exec_module(module)'
        done = subprocess.run([sys.executable, '-c', code], env=env, capture_output=True, text=True)
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('missing frozen owner_open_check.py dependency', done.stderr)

    def test_actual_archived_verifier_recomputes_actual_raw_proof(self):
        pre = pathlib.Path(os.environ['RECYCLE_ARCHIVE_PREFLIGHT'])
        folder = self.root / 'actual'
        folder.mkdir()
        with tarfile.open(pre / 'source-inputs.tar.gz', 'r:gz') as tar:
            for m in tar.getmembers():
                if m.isfile() and m.name.startswith('verifier/'):
                    target = folder / pathlib.PurePosixPath(m.name).name
                    target.write_bytes(tar.extractfile(m).read())
        case = pathlib.Path(os.environ['RECYCLE_CHECK_CASE'])
        data = folder / 'case'
        data.mkdir()
        for name in ['process.log', 'recycle-observations.json', 'independent-check.json']:
            shutil.copy2(case / name, data / name)
        for epoch in range(1, 4):
            shutil.copytree(case / f'epoch-{epoch}', data / f'epoch-{epoch}')
        env = os.environ.copy()
        env.pop('RECYCLE_DEVELOPMENT_FALLBACK', None)
        code = 'import importlib.util,pathlib,json; spec=importlib.util.spec_from_file_location("portable",' + repr(str(folder / 'recycle_check.py')) + ');module=importlib.util.module_from_spec(spec);spec.loader.exec_module(module);case=pathlib.Path(' + repr(str(data)) + ');got=json.loads(json.dumps(module.evaluate(case)));want=json.loads((case/"independent-check.json").read_text());assert got==want;print("portable raw proof verified")'
        done = subprocess.run([sys.executable, '-c', code], env=env, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn('portable raw proof verified', done.stdout)

    def test_frozen_checker_does_not_require_project(self):
        source = pathlib.Path(__file__).with_name('recycle_check.py')
        shutil.copy2(source, self.root / 'recycle_check.py')
        legacy = pathlib.Path(__file__).resolve().parents[1] / 'owner_open/check.py'
        shutil.copy2(legacy, self.root / 'owner_open_check.py')
        env = os.environ.copy()
        code = 'import importlib.util; spec=importlib.util.spec_from_file_location("portable",' + repr(str(self.root / 'recycle_check.py')) + ');module=importlib.util.module_from_spec(spec);spec.loader.exec_module(module);print(module.plan_for(dict(profile="A",scope="session",stage="target",cycles=3))["close_round"])'
        done = subprocess.run([sys.executable, '-c', code], env=env, capture_output=True, text=True)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout.strip(), '297')
if __name__ == '__main__':
    unittest.main()
