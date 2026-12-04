"""Evidence-parser unit tests; synthetic JSON is not a combat/persistence test."""
import copy
import importlib.util
import io
import json
from pathlib import Path
import unittest

HERE = Path(__file__).resolve().parent
RUNNER = HERE/'run_lifecycle.py'
if not RUNNER.is_file():
    RUNNER = HERE.parent/'run_lifecycle.py'
spec = importlib.util.spec_from_file_location('lifecycle_runner', RUNNER)
runner = importlib.util.module_from_spec(spec)
spec.loader.exec_module(runner)

class Input:
    def __init__(self, rows):
        self.data = ''.join(json.dumps(row)+'\n' for row in rows)
    def open(self):
        return io.StringIO(self.data)

def rows():
    cfg = {'mode':'engine','battles':1,'units_per_battle':2,'initial_states_per_owner':8,'minimum_rounds':1026,'minimum_seconds':1}
    result = [{'kind':'metadata','config':cfg,'diagnostic':True,'open_loop':False,'durable_commit':False}]
    result.append({'kind':'memory','heap_alloc_bytes':1000,'rss_bytes':None})
    for i in range(1,1027):
        phase = 'active' if i<=1024 else ('expiry' if i==1025 else 'expired')
        result.append({'kind':'sample','battle':0,'iteration':i,'round':i+1,'phase':phase,'owners':2,'elapsed_ns':1000000})
    result.append({'kind':'complete','config':cfg,'rounds_per_battle':1026,'measured_loop_ns':1000000000,'expiry_checked':True,'independent_no_orders_formula_oracle':True,'durable_commit':False,'production_performance_accepted':False,'owner_results_checked':2052})
    return result

class EvidenceTest(unittest.TestCase):
    def test_complete(self):
        got = runner.collect(Input(rows()))
        self.assertEqual(got['phase_latency']['active']['count'],1024)
        self.assertIsNone(got['phase_latency']['expiry']['p99_ms'])
        self.assertIsNone(got['observed_max_rss_bytes'])
        self.assertFalse(got['rss_available_in_all_probes'])

    def test_rejects_missing_or_extra_completion(self):
        for source in (rows()[:-1], rows()+[rows()[-1]], rows()[1:]):
            with self.assertRaises(ValueError):
                runner.collect(Input(source))

    def test_rejects_bad_coverage_or_scope(self):
        mutations = [
            lambda r:r[-1].update(owner_results_checked=2051),
            lambda r:r[-1].update(rounds_per_battle=1025),
            lambda r:r[-1].update(measured_loop_ns=999999999),
            lambda r:r[-1].update(durable_commit=True),
            lambda r:r[-1].update(production_performance_accepted=True),
            lambda r:r[0].update(diagnostic=False),
            lambda r:r[2].update(iteration=2),
            lambda r:r[2].update(round=1),
            lambda r:r[2].update(phase='expired'),
            lambda r:r[2].update(owners=1),
            lambda r:r[2].update(elapsed_ns=-1),
        ]
        for mutate in mutations:
            source=copy.deepcopy(rows())
            mutate(source)
            with self.assertRaises(ValueError):
                runner.collect(Input(source))

if __name__=='__main__':
    unittest.main()
