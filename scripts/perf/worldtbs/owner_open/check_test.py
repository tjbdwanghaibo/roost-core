import copy
import json
import os
import pathlib
import shutil
import tempfile
import unittest

import check


class OpenAcceptanceChecks(unittest.TestCase):
    def test_candidate_modes_cannot_be_combined(self):
        from unittest.mock import patch
        import run
        with patch('sys.argv',['run.py','--project','unused','--out','unused','--memory-candidates','--control-snapshot-cache']):
            with self.assertRaisesRegex(ValueError,'select one candidate representation'):
                run.main()

    def test_fixed_matrix_and_arrival_counts(self):
        cases=check.matrix();self.assertEqual(len(cases),20)
        self.assertEqual(sum(c['stage']=='target' for _,c in cases),12)
        self.assertEqual(sum(c['stage']=='overload' for _,c in cases),4)
        for _,cfg in cases:
            shape=check.shape_for(cfg)
            total=shape['seconds']*shape['rate_numerator_per_battle']//shape['rate_denominator_per_battle']*shape['battles']
            if cfg['stage']=='target':self.assertEqual(total,1080 if cfg['profile']=='A' else 135)

    def test_exact_thresholds_and_rejection_are_not_hidden(self):
        for profile,limits in check.LIMITS.items():
            value=dict(config=dict(profile=profile,stage='target'),stop_to_settled_ms=2000,stop_to_flushed_ms=2000,late=0,planned=100,completed=100,e2e=dict(p99_ms=limits['e2e_p99_ms']),step=dict(p95_ms=limits['step_p95_ms']),owner_commit=dict(p99_ms=limits['commit_p99_ms']),peak_sampled_rss_bytes=limits['rss_bytes'],peak_sampled_wal_unacked=256)
            self.assertEqual(check.judge(value),[])
            mutations=[lambda v:v['e2e'].update(p99_ms=limits['e2e_p99_ms']+.001),lambda v:v['step'].update(p95_ms=limits['step_p95_ms']+.001),lambda v:v['owner_commit'].update(p99_ms=limits['commit_p99_ms']+.001),lambda v:v.update(peak_sampled_rss_bytes=limits['rss_bytes']+1),lambda v:v.update(peak_sampled_wal_unacked=257),lambda v:v.update(stop_to_flushed_ms=2000.001),lambda v:v.update(stop_to_settled_ms=30000.001),lambda v:v.update(completed=99),lambda v:v.update(late=1),lambda v:v['e2e'].update(p99_ms=None)]
            for mutate in mutations:
                changed=copy.deepcopy(value);mutate(changed)
                self.assertTrue(check.judge(changed))
            self.assertTrue(check.judge(value,True))
            overload=copy.deepcopy(value);overload['config']['stage']='overload';overload['completed']=80;overload['e2e']['p99_ms']=None
            self.assertEqual(check.judge(overload),[])

    def test_memory400_changes_only_rss(self):
        confirmed=check.limits_for('memory400')
        for profile,limits in confirmed.items():
            self.assertEqual(limits['rss_bytes'],400*1048576)
            self.assertEqual({k:v for k,v in limits.items() if k!='rss_bytes'},{k:v for k,v in check.LIMITS[profile].items() if k!='rss_bytes'})
            value=dict(config=dict(profile=profile,stage='target'),stop_to_settled_ms=2000,stop_to_flushed_ms=2000,late=0,planned=100,completed=100,e2e=dict(p99_ms=limits['e2e_p99_ms']),step=dict(p95_ms=limits['step_p95_ms']),owner_commit=dict(p99_ms=limits['commit_p99_ms']),peak_sampled_rss_bytes=400*1048576,peak_sampled_wal_unacked=256)
            self.assertEqual(check.judge(value,rss_policy='memory400'),[])
            self.assertTrue(check.judge(value))  # original verdict is not relaxed implicitly
            changes=[lambda v:v.update(peak_sampled_rss_bytes=400*1048576+1),lambda v:v['e2e'].update(p99_ms=limits['e2e_p99_ms']+.001),lambda v:v['step'].update(p95_ms=limits['step_p95_ms']+.001),lambda v:v['owner_commit'].update(p99_ms=limits['commit_p99_ms']+.001),lambda v:v.update(completed=99),lambda v:v.update(late=1),lambda v:v.update(stop_to_flushed_ms=2000.001),lambda v:v.update(peak_sampled_wal_unacked=257)]
            for change in changes:
                bad=copy.deepcopy(value);change(bad);self.assertTrue(check.judge(bad,rss_policy='memory400'))
        with self.assertRaises(ValueError):check.limits_for('unconfirmed')
        self.assertEqual(check.limits_for(),check.LIMITS)

    def test_quantiles_and_phase_boundaries(self):
        self.assertIsNone(check.quantiles([1]*99)['p99_ms'])
        self.assertEqual(check.quantiles(list(range(1,101)))['p99_ms'],99/1e6)
        self.assertEqual(check.expected_phase('lifecycle',16,9),('lifecycle_expire_empty',0,0,16))
        self.assertEqual(check.expected_phase('lifecycle',16,10),('lifecycle_grant',16,16,0))
        with self.assertRaises(ValueError):check.expected_phase('steady',16,1026)

    def test_observation_evidence_is_required(self):
        points=[dict(at_ns=t,sequence=i) for i,t in enumerate([-1,0,20,40,60,80,100])]
        self.assertEqual(check.observation_stats(points,100,20,'WAL',7,100)['n'],7)
        for bad in [[],points[1:],points[:-1],[points[0],points[-1]],points[:3]+points[4:]]:
            with self.assertRaises(ValueError):check.observation_stats(bad,100,20,'WAL',7,100)
        with self.assertRaises(ValueError):check.observation_stats([dict(at_ns=99,sequence=0),dict(at_ns=100,sequence=1)],100,20,'WAL',2,100)
        with self.assertRaises(ValueError):check.observation_stats(points,100,20,'WAL',7,101)

    def test_each_identity_component_is_unique(self):
        for repeated in [[('executor','new-battle')],[('new-executor','battle')]]:
            seen={'executors':set(),'battles':set()};check.register_identities(seen,[('executor','battle')])
            with self.assertRaises(ValueError):check.register_identities(seen,repeated)
        with self.assertRaises(ValueError):check.register_identities({'executors':set(),'battles':set()},[('same','one'),('same','two')])

    def test_real_smoke_and_corruption(self):
        if not os.environ.get('ROOST_OWNER_OPEN_EVIDENCE'):
            self.skipTest('real smoke evidence not yet available')
        root=pathlib.Path(os.environ['ROOST_OWNER_OPEN_EVIDENCE'])
        for label,cfg in check.matrix():
            if cfg['stage']=='smoke':
                with self.subTest(label=label):self.assertTrue(check.evaluate(root/label,cfg)['accepted'])
        label,cfg=check.matrix()[0]
        target=pathlib.Path(tempfile.mkdtemp(prefix='owner-open-negative-',dir=os.environ['WORLDTBS_TEST_WORK']))
        (target/'openperf').mkdir()
        for name in ['process.log','openperf/acceptance.json','openperf/authority.json','openperf/measurement-start.json']:
            shutil.copy2(root/label/name,target/name)
        original=check.load(target/'openperf/acceptance.json')
        def late_tail(r):
            sample=next(s for s in reversed(r['samples']) if s['status']=='completed')
            sample['execution']['step_end_ns']=sample['execution']['verified_ns']=r['load_stop_ns']+31_000_000_000
        changes=[('tail_after_settled',late_tail),('drop_middle_peak',lambda r:r['projection_samples'].pop(len(r['projection_samples'])//2)),('only_observation_endpoints',lambda r:r.update(memory_samples=[r['memory_samples'][0],r['memory_samples'][-1]])),('lost_arrival',lambda r:r['samples'].pop()),('bad_plan',lambda r:r['samples'][0].update(planned_ns=1)),('count_drift',lambda r:r.update(planned=r['planned']+1)),('wrong_round',lambda r:r['samples'][0]['execution'].update(round=200)),('missing_wal',lambda r:r.update(projection_samples=[])),('projection_failure',lambda r:r['final_projection_stats'].update(ProjectionFailures=1)),('post_stop_admission',lambda r:r['samples'][0].update(offered_ns=r['load_stop_ns']+1)),('missing_authority',lambda r:r.update(full_mongo_equality=False))]
        for name,mutate in changes:
            changed=copy.deepcopy(original);mutate(changed)
            (target/'openperf/acceptance.json').write_text(json.dumps(changed))
            with self.subTest(corruption=name),self.assertRaises(ValueError):check.evaluate(target,cfg)
        (target/'openperf/acceptance.json').write_text(json.dumps(original))
        with (target/'openperf/authority.json').open('ab') as stream:stream.write(b'\n')
        with self.assertRaises(ValueError):check.evaluate(target,cfg)


if __name__=='__main__':unittest.main()
