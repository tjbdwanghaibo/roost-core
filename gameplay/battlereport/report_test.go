package battlereport

import "testing"

func testReport() Report {
	r := Report{ID: "r1/p1", Initial: []Unit{{ID: 1, HP: 100, MaxHP: 100}}, Result: "winner:1"}
	for i := 0; i < 80; i++ {
		r.Events = append(r.Events, Event{Step: i/3 + 1, Kind: "hit", Updates: []Unit{{ID: 1, HP: int64(99 - i), MaxHP: 100}}})
	}
	return r
}
func TestPublicCeilingAndImmutableSnapshot(t *testing.T) {
	r := testReport()
	s, e := New(r)
	if e != nil {
		t.Fatal(e)
	}
	r.Events[0].Updates[0].HP = 1
	r.Initial[0].HP = 0
	p, e := s.Page(0, 8, 5)
	if e != nil || len(p.Events) != 3 || !p.StepEnd || p.Result != "" || p.Events[0].Updates[0].HP != 99 {
		t.Fatal(p, e)
	}
	p.Events[0].Updates[0].HP = 0
	p, _ = s.Page(0, 1, 80)
	if p.Events[0].Updates[0].HP != 99 || p.StepEnd {
		t.Fatal(p)
	}
	cp, e := s.Snapshot(3, 3)
	if e != nil || cp.BaseSeq != 0 || cp.Units[0].HP != 100 || cp.Result != "" {
		t.Fatal(cp, e)
	}
	cp.Units[0].HP = 2
	cp, _ = s.Snapshot(0, 0)
	if cp.Units[0].HP != 100 {
		t.Fatal("snapshot mutated")
	}
	if _, e = s.Snapshot(4, 5); e == nil {
		t.Fatal("partial step exposed")
	}
	if _, e = s.Page(4, 8, 5); e == nil {
		t.Fatal("accepted cursor beyond release")
	}
	if _, e = s.Page(0, MaxPage+1, 80); e == nil {
		t.Fatal("unbounded request")
	}
}
func TestCheckpointRecoveryAndRevision(t *testing.T) {
	r := testReport()
	s, _ := New(r)
	og, _ := s.Snapshot(0, 80)
	cp, e := s.Snapshot(58, 80)
	if e != nil || cp.BaseSeq != 33 || cp.Units[0].HP != 67 {
		t.Fatal(cp, e)
	}
	hp := cp.Units[0].HP
	after := cp.BaseSeq
	for after < 80 {
		p, e := s.Page(after, 5, 80)
		if e != nil {
			t.Fatal(e)
		}
		for _, ev := range p.Events {
			hp = ev.Updates[0].HP
		}
		after += len(p.Events)
		if (p.Result != "") != (after == 80) {
			t.Fatal("premature final", after, p.Result)
		}
	}
	end, _ := s.Snapshot(80, 80)
	if hp != end.Units[0].HP || hp != 20 || end.Result != r.Result {
		t.Fatal(hp, end)
	}
	r.Events[0].Actor = 3
	other, _ := New(r)
	cp, _ = other.Snapshot(0, 80)
	if og.Revision == cp.Revision {
		t.Fatal("changed content, same identity")
	}
}
func TestRejectInvalidReport(t *testing.T) {
	r := testReport()
	r.Events[1].Updates[0].ID = 42
	if _, e := New(r); e == nil {
		t.Fatal("unknown unit")
	}
	r = testReport()
	r.Events[2].Step = -1
	if _, e := New(r); e == nil {
		t.Fatal("backward step")
	}
}
