import os, pathlib, unittest, json, copy
import recycle_check as check

class EvidenceTests(unittest.TestCase):

    @classmethod
    def setUpClass(cls):
        cls.folder = pathlib.Path(os.environ['RECYCLE_CHECK_CASE'])
        cls.cache = {p: check.load(p) for p in cls.folder.rglob('*.json') if 'recycle-observations' in p.name or p.parent.name.startswith('epoch-')}

    def evaluate(self, edit=None):
        cache = copy.deepcopy(self.cache)
        if edit:
            edit(cache)
        return check.evaluate(self.folder, loader=lambda p: cache[p])

    def bad(self, edit):
        with self.assertRaises(ValueError):
            self.evaluate(edit)

    def test_actual(self):
        r = self.evaluate()
        self.assertTrue(r['functional_verified'])
        self.assertFalse(r['performance_accepted'])
        self.assertEqual(len(r['cycles']), 3)

    def test_full_json_proof_roundtrip(self):
        self.assertEqual(json.loads(json.dumps(self.evaluate())), self.evaluate())

    def test_final_fixture_cooldown_has_internal_samples(self):

        def edit(cache):
            data = cache[self.folder / 'recycle-observations.json']
            epoch = 0 if data['config']['scope'] == 'session' else 3
            phase = {(p['epoch'], p['name']): p['at_ns'] for p in data['phases']}
            start = phase[epoch, 'fixture_scope_released']
            end = phase[epoch, 'natural_cooldown_finished']
            data['samples'] = [s for s in data['samples'] if not start <= s['at_ns'] <= end]
            for sequence, s in enumerate(data['samples']):
                s['sequence'] = sequence
            data['capture_count'] = len(data['samples'])
        self.bad(edit)

    def test_missing_arrival(self):
        self.bad(lambda c: c[self.folder / 'epoch-2/main.json']['requests'].pop())

    def test_wrong_phase(self):
        self.bad(lambda c: c[self.folder / 'epoch-1/main.json']['requests'][0]['execution'].__setitem__('active_states_per_owner', 0))

    def test_bad_clock(self):
        self.bad(lambda c: c[self.folder / 'epoch-2/main.json']['requests'][0].__setitem__('offered_ns', -1))

    def test_no_old_root_check(self):
        self.bad(lambda c: c[self.folder / 'epoch-2/checks.json'].__setitem__('closed_roots_empty', False))

    def test_different_process(self):
        self.bad(lambda c: c[self.folder / 'epoch-3/checks.json'].__setitem__('pid', -1))

    def test_observer_missing(self):
        self.bad(lambda c: c[self.folder / 'recycle-observations.json']['samples'].pop(2))

    def test_forced_gc(self):
        self.bad(lambda c: c[self.folder / 'recycle-observations.json']['samples'][-1].__setitem__('forced_gc_cycles', 99))

    def test_sample_error(self):
        self.bad(lambda c: c[self.folder / 'recycle-observations.json'].__setitem__('observation_errors', ['failed sample']))

    def test_lost_phase(self):
        self.bad(lambda c: c[self.folder / 'recycle-observations.json']['phases'].pop())

    def test_changed_receipt_request(self):

        def edit(c):
            requests = c[self.folder / 'epoch-3/last-requests.json']
            requests[next(iter(requests))]['Commit']['PlanID'] = 'tampered'
        self.bad(edit)

    def test_reset_charge(self):

        def edit(c):
            row = c[self.folder / 'epoch-2/initial.json']['100001']
            v = json.loads(row['state_v1'])
            v['worldtbs_charge'] = 1000000
            row['state_v1'] = json.dumps(v)
        self.bad(edit)

    def test_new_owner_set(self):
        self.bad(lambda c: c[self.folder / 'epoch-3/authority.json'].pop('100064'))

    def test_wrong_candidate(self):
        self.bad(lambda c: c[self.folder / 'recycle-observations.json'].__setitem__('control_memory_candidates', False))

    def test_short_cooldown(self):

        def edit(c):
            data = c[self.folder / 'recycle-observations.json']
            phases = data['phases']
            name = 'session_scope_released' if data['config']['scope'] == 'session' else 'fixture_scope_released'
            release = next((p for p in phases if p['epoch'] == 1 and p['name'] == name))
            cool = next((p for p in phases if p['epoch'] == 1 and p['name'] == 'natural_cooldown_finished'))
            cool['at_ns'] = release['at_ns']
        self.bad(edit)

    def drop_window(self, cache, start_name, end_name, keep_ends=False):
        data = cache[self.folder / 'recycle-observations.json']
        phases = {(p['epoch'], p['name']): p['at_ns'] for p in data['phases']}
        start = phases[1, start_name]
        end = phases[1, end_name]
        interior = [s for s in data['samples'] if start <= s['at_ns'] < end]
        keep = {interior[0]['sequence'], interior[-1]['sequence']} if keep_ends else set()
        data['samples'] = [s for s in data['samples'] if not start <= s['at_ns'] < end or s['sequence'] in keep]
        for sequence, s in enumerate(data['samples']):
            s['sequence'] = sequence
        data['capture_count'] = len(data['samples'])

    def test_zero_main_sampling_with_complete_sequences(self):
        self.bad(lambda c: self.drop_window(c, 'main_load_start', 'main_load_stop'))

    def test_missing_warmup_checkpoint(self):
        self.bad(lambda c: self.drop_window(c, 'warmup_complete', 'main_load_start'))

    def test_sparse_main_is_reported_without_inventing_new_threshold(self):
        result = self.evaluate(lambda c: self.drop_window(c, 'main_load_start', 'main_load_stop', True))
        self.assertTrue(any((v['window'] == 'epoch-1/main' for v in result['resource_coverage_warnings'])))
        self.assertIn('no unagreed maximum-gap tolerance', result['resource_policy'])

    def test_empty_phases(self):
        self.bad(lambda c: c[self.folder / 'recycle-observations.json'].__setitem__('phases', []))

    def test_missing_separate_executor_check(self):

        def edit(c):
            checks = c[self.folder / 'epoch-2/checks.json']
            checks['separate_authorization_probes'] = True
            checks['stale_executor_rejected'] = 0
        self.bad(edit)

    def test_missing_generation_check(self):
        self.bad(lambda c: c[self.folder / 'epoch-2/checks.json'].__setitem__('stale_generation_rejected', 0))

    def test_tail_all_clock_bindings(self):
        raw = dict(load_origin_ns=100, duration_ns=20, stop_to_settled_ns=5, stop_to_flushed_ns=10)
        times = {'load_start': 100, 'load_stop': 120, 'settled': 125, 'flushed': 130}
        keyed = check.RequiredPhases({(1, 'disposal_tail_' + name): dict(at_ns=value) for name, value in times.items()})
        check.bind_workload_phases(raw, keyed, 1, 'disposal_tail')
        for name in times:
            broken = copy.deepcopy(keyed)
            broken[1, 'disposal_tail_' + name]['at_ns'] += 1
            with self.assertRaises(ValueError):
                check.bind_workload_phases(raw, broken, 1, 'disposal_tail')

    def test_shape_boundary(self):
        for profile, expected in [('A', 297), ('B', 171)]:
            self.assertEqual(check.plan_for(dict(profile=profile, scope='fixture', stage='target', cycles=3))['close_round'], expected)
        with self.assertRaises(ValueError):
            check.plan_for(dict(profile='A', scope='fixture', stage='target', cycles=2))
if __name__ == '__main__':
    unittest.main()
