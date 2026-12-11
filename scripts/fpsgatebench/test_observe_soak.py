import csv
import tempfile
import unittest
from pathlib import Path

from observe_soak import NS, common_steps, world_clock


class TickAuditTest(unittest.TestCase):
    def test_exact_deadline_not_wall_frequency(self):
        with tempfile.TemporaryDirectory() as tmp:
            room=Path(tmp);origin_tick=17;rows=[];anchor=[]
            for n in range(1,121):
                due=n*NS//60;late=290;begin=due+late;source=begin+650;wall=4*NS+source+n*750
                tick=origin_tick+n
                rows.append(dict(tick=tick,source_ns=wall,sample_ns=wall,end_ns=wall+1250,source_mono_ns=source,end_mono_ns=begin+1900,work_ns=1900,world_step_ns=600,start_late_ns=late))
                if tick%2==0:anchor.append([tick,wall])
            def audit():
                with (room/'owner-ticks.csv').open('w') as out:
                    writer=csv.DictWriter(out,fieldnames=rows[0]);writer.writeheader();writer.writerows(rows)
                return world_clock(room,4*NS,7*NS,origin_tick,anchor)[0]
            result=audit();self.assertEqual(result['rows'],120);self.assertEqual(result['nonconformingTimingRows'],0);self.assertEqual(result['onWireSourceMismatches'],0)
            self.assertEqual(result['wallMinusMonotonicNS'],119*750)
            anchor[11][1]+=1;rows[37]['end_mono_ns']+=1
            result=audit();self.assertEqual(result['onWireSourceMismatches'],1);self.assertEqual(result['nonconformingTimingRows'],1)

    def test_common_step_intersections(self):
        event=lambda t,dt:{'sourceNS':t,'stepNS':dt}
        summary=common_steps([event(1,40),event(100,20)],[event(4,20),event(70,40)])
        self.assertEqual(summary['overlappingPairs'],2);self.assertEqual([v['overlapNS'] for v in summary['largest']],[20,10]);self.assertEqual(common_steps([],[])['overlappingPairs'],0)

if __name__=='__main__': unittest.main()
