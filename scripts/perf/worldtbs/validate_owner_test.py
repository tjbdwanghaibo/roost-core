import contextlib
import copy
import json
import os
import pathlib
import shutil
import tempfile
import unittest

import validate_owner as validator


class OwnerEvidenceTests(unittest.TestCase):
    def test_phase_boundary(self):
        self.assertEqual(validator.phase_for('steady', 16, 1025), ('steady_filled', 16))
        with self.assertRaises(ValueError):
            validator.phase_for('steady', 16, 1026)
        self.assertEqual(validator.phase_for('steady', 0, 2000), ('steady_filled', 0))
        self.assertEqual(validator.phase_for('lifecycle', 16, 9), ('lifecycle_expire_empty', 0))
        self.assertEqual(validator.phase_for('lifecycle', 16, 10), ('lifecycle_grant', 16))
        self.assertEqual(validator.phase_for('lifecycle', 16, 11), ('lifecycle_live', 16))

    def test_percentile_sample_threshold(self):
        self.assertIsNone(validator.quantiles(list(range(99)))['p99_ms'])
        self.assertEqual(validator.quantiles(list(range(1, 101)))['p99_ms'], 99 / 1e6)

    def test_required_smoke_configurations(self):
        results = []
        for label, mode, states in [('sm_s0','steady',0),('sm_s8','steady',8),('sm_s16','steady',16),('sm_l8','lifecycle',8),('sm_l16','lifecycle',16)]:
            results.append(dict(label=label, config=dict(mode=mode, battles=2, units_per_battle=4, states_per_owner=states, warmup_rounds=2, minimum_measured_rounds=10, minimum_measured_seconds=0, smoke=True)))
        validator.validate_smoke_inventory(results)
        results[0]['config'] = copy.deepcopy(results[1]['config'])
        with self.assertRaises(ValueError):
            validator.validate_smoke_inventory(results)

    def test_matrix_entry_requires_both_binaries(self):
        target = pathlib.Path(tempfile.mkdtemp(prefix='owner-matrix-inventory-', dir=os.environ['WORLDTBS_TEST_WORK']))
        (target/'summary.json').write_text(json.dumps(dict(smoke_only=False, repetitions=3, source_and_binary_verified=True, performance_accepted=False)))
        for binaries in [{}, {'owner-perf.test':'missing-race'}]:
            (target/'metadata.json').write_text(json.dumps(dict(suites=['steady','lifecycle'], performance_accepted=False, binaries=binaries)))
            with self.assertRaisesRegex(ValueError, 'binary fingerprints'):
                validator.validate(target)

    def test_unique_entity_mapping_and_repeated_process(self):
        seen = set();full_id = (100001 << 10) | 14
        validator.validate_row_identity('100001', full_id, seen, 14)
        with self.assertRaises(ValueError):
            validator.validate_row_identity('100002', full_id, seen, 14)
        with self.assertRaises(ValueError):
            validator.validate_row_identity('100001', full_id, seen, 14)
        seen_proofs = {key:set() for key in ['authority_hashes','executors','battles']}
        proof = dict(authority_hashes={'hash'}, executors={'executor'}, battles={'battle'})
        validator.register_case_identity(seen_proofs, proof)
        with self.assertRaises(ValueError):
            validator.register_case_identity(seen_proofs, proof)
        with self.assertRaises(ValueError):
            validator.register_case_identity(seen_proofs, dict(authority_hashes={'different'}, executors={'executor'}, battles={'different'}))

    def test_recovery_provenance_required_and_partitioned(self):
        root = pathlib.Path(tempfile.mkdtemp(prefix='owner-recovery-negative-', dir=os.environ['WORLDTBS_TEST_WORK']))
        top = dict(recovered=True, runs=[dict(label='sc0r0')])
        with self.assertRaisesRegex(ValueError, 'missing recovery evidence'):
            validator.validate_recovery(root, top)
        recovery = dict(previous='prior-root', resumed_run_id='new-id', resumed_at='start', completed_at='end', preflight_source_and_binary_verified=True, final_source_and_binary_verified=True, retained_labels=[], rerun_labels=['sc0r0'], incomplete_labels=['sc0r0'], retained_files={}, runner_sha256='same-runner')
        (root/'sources.sha256.json').write_text(json.dumps({'scripts/perf/worldtbs/owner/run.py':'same-runner'}))
        (root/'recovery.json').write_text(json.dumps(recovery))
        validator.validate_recovery(root, top)
        for key, value in [('final_source_and_binary_verified',False), ('rerun_labels',[]), ('retained_labels',['sc0r0']), ('runner_sha256','changed'), ('retained_files',{'missing-file':'hash'})]:
            bad = copy.deepcopy(recovery);bad[key] = value
            (root/'recovery.json').write_text(json.dumps(bad))
            with self.subTest(field=key), self.assertRaises(ValueError):
                validator.validate_recovery(root, top)

    def test_real_smokes_and_corruption_rejection(self):
        root = pathlib.Path(os.environ['ROOST_OWNER_EVIDENCE_ROOT'])
        for label in ['sm_s0', 'sm_s8', 'sm_s16', 'sm_l8', 'sm_l16']:
            with self.subTest(valid=label):
                summary = validator.load(root / label / 'summary.json')
                validator.validate_case(root, summary, True)
        work = pathlib.Path(os.environ['WORLDTBS_TEST_WORK'])
        # Retain negative-test fixtures; do not automatically delete work evidence.
        with contextlib.nullcontext(tempfile.mkdtemp(prefix='owner-evidence-check-', dir=work)) as temporary:
            target = pathlib.Path(temporary)
            label = 'sm_s16'
            source = root / label
            summary = validator.load(source / 'summary.json')
            folder = target / label
            (folder / 'perf').mkdir(parents=True)
            for name in ['process.log', 'perf/baseline.json', 'perf/authority.json']:
                shutil.copy2(source / name, folder / name)
            raw = validator.load(folder / 'perf/baseline.json')
            tag = validator.owner_id_tag(root)
            cases = [
                ('phase', lambda data: data['samples'][0].update(phase='lifecycle_expire_empty')),
                ('wave', lambda data: data['samples'][0].update(wave=2)),
                ('tail_projection_failure', lambda data: data['final_projection_stats'].update(ProjectionFailures=1)),
                ('grant', lambda data: data.update(applied_effects_measured=1)),
            ]
            for name, corrupt in cases:
                with self.subTest(corruption=name):
                    damaged = copy.deepcopy(raw)
                    corrupt(damaged)
                    (folder / 'perf/baseline.json').write_text(json.dumps(damaged))
                    with self.assertRaises(ValueError):
                        validator.validate_case(target, summary, True, tag)
            (folder / 'perf/baseline.json').write_text(json.dumps(raw))
            for key in ['measured_rounds', 'owner_commits_per_second', 'peak_unacked_at_wave_boundary', 'retained_sample_count', 'retained_latency_payload_bytes', 'expired_effects_measured', 'applied_effects_measured']:
                changed = copy.deepcopy(summary);changed[key] += 1
                with self.subTest(summary_field=key), self.assertRaises(ValueError):
                    validator.validate_case(target, changed, True, tag)
            changed = copy.deepcopy(summary)
            changed['step']['p50_ms'] += 1
            with self.assertRaises(ValueError):
                validator.validate_case(target, changed, True, tag)
            changed = copy.deepcopy(summary)
            changed['memory'][0]['rss_bytes'] += 1
            with self.assertRaises(ValueError):
                validator.validate_case(target, changed, True, tag)
            with (folder / 'perf/authority.json').open('ab') as output:
                output.write(b'\n')
            with self.assertRaises(ValueError):
                validator.validate_case(target, summary, True, tag)


if __name__ == '__main__':
    unittest.main()
