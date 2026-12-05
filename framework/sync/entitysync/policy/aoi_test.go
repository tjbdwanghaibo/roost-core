// AOI：进入离开滞回、带区与移动、容量淘汰与同距规则、集群接缝、候选与工作区对照参考实现、配置与非法输入拒绝。

package policy

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/entitysync"
	"github.com/tjbdwanghaibo/roost-core/infra/base/spatial"
)

func interestFixture(t *testing.T, config AOIConfig) *AOI {
	t.Helper()
	if config.Bounds.Empty() {
		config.Bounds = spatial.Rect{Min: spatial.Point{X: 0, Y: 0}, Max: spatial.Point{X: 10000, Y: 10000}}
	}
	if config.BlockSize == 0 {
		config.BlockSize = 500
	}
	if config.EnterRadius == 0 {
		config.EnterRadius = 600
	}
	if config.LeaveRadius == 0 {
		config.LeaveRadius = 800
	}
	manager, err := NewAOI(config)
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

func requireEvents(t *testing.T, got, want []InterestEvent) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %+v\nwant %+v", got, want)
	}
}

func TestInterestEnterLeaveWithHysteresis(t *testing.T) {
	manager := interestFixture(t, AOIConfig{})
	if err := manager.AddObserver(1, 1, spatial.Point{X: 5000, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSubject(2, spatial.Point{X: 5000, Y: 5700}); err != nil { // 700: between enter(600) and leave(800)
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), nil) // outside enter radius: nothing
	if err := manager.MoveSubject(2, spatial.Point{X: 5000, Y: 5550}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestEnter, Band: 0}})
	// Oscillating inside the hysteresis window emits nothing.
	for i := 0; i < 100; i++ {
		target := spatial.Point{X: 5000, Y: 5700}
		if i%2 == 1 {
			target = spatial.Point{X: 5000, Y: 5550}
		}
		if err := manager.MoveSubject(2, target); err != nil {
			t.Fatal(err)
		}
	}
	requireEvents(t, manager.Flush(), nil)
	if err := manager.MoveSubject(2, spatial.Point{X: 5000, Y: 5900}); err != nil { // beyond leave radius
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestLeave, Band: -1}})
	// Removal of a visible subject emits Leave.
	if err := manager.MoveSubject(2, spatial.Point{X: 5000, Y: 5100}); err != nil {
		t.Fatal(err)
	}
	manager.Flush()
	if err := manager.RemoveSubject(2); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestLeave, Band: -1}})
}

func TestInterestBandsAndObserverMovement(t *testing.T) {
	manager := interestFixture(t, AOIConfig{Bands: []int64{200, 400}})
	if err := manager.AddSubject(9, spatial.Point{X: 5000, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddObserver(1, 1, spatial.Point{X: 5000, Y: 5150}, ObserverView{}); err != nil { // band 0 (<=200)
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 9, Kind: InterestEnter, Band: 0}})
	if err := manager.MoveObserver(1, spatial.Point{X: 5000, Y: 5300}); err != nil { // band 1 (<=400)
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 9, Kind: InterestBandChanged, Band: 1}})
	if err := manager.MoveObserver(1, spatial.Point{X: 5000, Y: 5500}); err != nil { // band 2 (beyond last edge)
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 9, Kind: InterestBandChanged, Band: 2}})
	if err := manager.RemoveObserver(1); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 9, Kind: InterestLeave, Band: -1}})
}

func TestInterestMaxVisibleEvictsFarthest(t *testing.T) {
	manager := interestFixture(t, AOIConfig{MaxVisible: 2})
	if err := manager.AddObserver(1, 1, spatial.Point{X: 5000, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	manager.AddSubject(10, spatial.Point{X: 5000, Y: 5400}) // distance 400
	manager.AddSubject(11, spatial.Point{X: 5000, Y: 5500}) // distance 500
	manager.Flush()
	// A farther subject is ignored at capacity.
	manager.AddSubject(12, spatial.Point{X: 5000, Y: 5550})
	requireEvents(t, manager.Flush(), nil)
	// A closer subject evicts the farthest member.
	manager.AddSubject(13, spatial.Point{X: 5000, Y: 5100})
	requireEvents(t, manager.Flush(), []InterestEvent{
		{Observer: 1, Subject: 11, Kind: InterestLeave, Band: -1},
		{Observer: 1, Subject: 13, Kind: InterestEnter, Band: 0},
	})
	if got := manager.Visible(1); !reflect.DeepEqual(got, []int64{10, 13}) {
		t.Fatalf("visible = %v", got)
	}
}

func TestInterestObserverIsAlsoSubjectSymmetry(t *testing.T) {
	manager := interestFixture(t, AOIConfig{})
	for _, id := range []int64{1, 2} {
		at := spatial.Point{X: 5000, Y: 5000 + 100*(id-1)}
		if err := manager.AddObserver(id, id, at, ObserverView{}); err != nil {
			t.Fatal(err)
		}
		if err := manager.AddSubject(id, at); err != nil {
			t.Fatal(err)
		}
	}
	requireEvents(t, manager.Flush(), []InterestEvent{
		{Observer: 1, Subject: 2, Kind: InterestEnter, Band: 0},
		{Observer: 2, Subject: 1, Kind: InterestEnter, Band: 0},
	})
}

func TestInterestDeterministicEventStream(t *testing.T) {
	run := func() []InterestEvent {
		manager := interestFixture(t, AOIConfig{Bands: []int64{300}, MaxVisible: 8})
		var all []InterestEvent
		for id := int64(1); id <= 20; id++ {
			manager.AddObserver(id, id, spatial.Point{X: 5000 + id*37%900, Y: 5000 + id*53%900}, ObserverView{})
			manager.AddSubject(id, spatial.Point{X: 5000 + id*37%900, Y: 5000 + id*53%900})
		}
		all = append(all, manager.Flush()...)
		for step := int64(0); step < 50; step++ {
			for id := int64(1); id <= 20; id++ {
				to := spatial.Point{X: 5000 + (id*37+step*91)%1200, Y: 5000 + (id*53+step*71)%1200}
				manager.MoveSubject(id, to)
				manager.MoveObserver(id, to)
			}
			all = append(all, manager.Flush()...)
		}
		return all
	}
	if !reflect.DeepEqual(run(), run()) {
		t.Fatal("event stream differs across identical runs")
	}
}

func clusterFixture(t *testing.T) *AOICluster {
	t.Helper()
	cluster, err := NewAOICluster(AOIConfig{
		BlockSize: 500, EnterRadius: 600, LeaveRadius: 800, Bands: []int64{300},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Two areas sharing the x=10000 seam on one world plane.
	if err := cluster.AddArea(1, spatial.Rect{Min: spatial.Point{X: 0, Y: 0}, Max: spatial.Point{X: 10000, Y: 10000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddArea(2, spatial.Rect{Min: spatial.Point{X: 10000, Y: 0}, Max: spatial.Point{X: 20000, Y: 10000}}); err != nil {
		t.Fatal(err)
	}
	return cluster
}

func TestClusterBoundaryVisibilityIsSeamless(t *testing.T) {
	cluster := clusterFixture(t)
	// Observer in area 1 near the seam sees a subject in area 2's border strip.
	if err := cluster.AddObserver(1, 1, spatial.Point{X: 9800, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddSubject(2, spatial.Point{X: 10200, Y: 5000}); err != nil { // area 2, distance 400
		t.Fatal(err)
	}
	requireEvents(t, cluster.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestEnter, Band: 1}})
	// And symmetrically: an observer in area 2 sees into area 1.
	if err := cluster.AddObserver(3, 3, spatial.Point{X: 10100, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddSubject(4, spatial.Point{X: 9900, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	events := cluster.Flush()
	seen := map[string]bool{}
	for _, event := range events {
		seen[fmt.Sprintf("%d->%d:%d", event.Observer, event.Subject, event.Kind)] = true
	}
	if !seen["3->4:0"] {
		t.Fatalf("reverse boundary visibility missing: %+v", events)
	}
}

func TestClusterMigrationDoesNotBlink(t *testing.T) {
	cluster := clusterFixture(t)
	if err := cluster.AddObserver(1, 1, spatial.Point{X: 9900, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddSubject(2, spatial.Point{X: 9700, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, cluster.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestEnter, Band: 0}})
	// The subject shuttles across the seam 100 times while staying inside the
	// observer's radii: not a single event may surface.
	for i := 0; i < 100; i++ {
		target := spatial.Point{X: 10200, Y: 5000} // area 2
		if i%2 == 1 {
			target = spatial.Point{X: 9700, Y: 5000} // area 1
		}
		if err := cluster.MoveSubject(2, target); err != nil {
			t.Fatal(err)
		}
	}
	requireEvents(t, cluster.Flush(), nil)
	// The observer itself migrates across the seam: still no blink.
	if err := cluster.MoveObserver(1, spatial.Point{X: 10100, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	events := cluster.Flush()
	for _, event := range events {
		if event.Subject == 2 && (event.Kind == InterestLeave || event.Kind == InterestEnter) {
			t.Fatalf("observer migration blinked: %+v", events)
		}
	}
	// Walking far away in area 2 finally leaves.
	if err := cluster.MoveObserver(1, spatial.Point{X: 15000, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, cluster.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestLeave, Band: -1}})
}

func TestClusterRejectsOverlapAndOrphanPoints(t *testing.T) {
	cluster := clusterFixture(t)
	if err := cluster.AddArea(3, spatial.Rect{Min: spatial.Point{X: 9000, Y: 0}, Max: spatial.Point{X: 11000, Y: 10000}}); err == nil {
		t.Fatal("overlapping area accepted")
	}
	if err := cluster.AddSubject(5, spatial.Point{X: 30000, Y: 5000}); err == nil {
		t.Fatal("orphan point accepted")
	}
	if err := cluster.AddArea(1, spatial.Rect{Min: spatial.Point{X: 20000, Y: 0}, Max: spatial.Point{X: 21000, Y: 1000}}); err == nil {
		t.Fatal("duplicate area id accepted")
	}
}

func TestClusterDeterministicAcrossRuns(t *testing.T) {
	run := func() []InterestEvent {
		cluster := clusterFixture(t)
		var all []InterestEvent
		for id := int64(1); id <= 16; id++ {
			at := spatial.Point{X: 9000 + id*151%2000, Y: 4000 + id*97%2000}
			cluster.AddObserver(id, id, at, ObserverView{})
			cluster.AddSubject(id, at)
		}
		all = append(all, cluster.Flush()...)
		for step := int64(0); step < 40; step++ {
			for id := int64(1); id <= 16; id++ {
				to := spatial.Point{X: 9000 + (id*151+step*113)%2000, Y: 4000 + (id*97+step*77)%2000}
				cluster.MoveSubject(id, to)
				cluster.MoveObserver(id, to)
			}
			all = append(all, cluster.Flush()...)
		}
		return all
	}
	if !reflect.DeepEqual(run(), run()) {
		t.Fatal("cluster event stream differs across identical runs")
	}
}

func BenchmarkClusterFlushRandomWalk(b *testing.B) {
	cluster, err := NewAOICluster(AOIConfig{BlockSize: 500, EnterRadius: 600, LeaveRadius: 800, Bands: []int64{300}})
	if err != nil {
		b.Fatal(err)
	}
	for area := int64(0); area < 4; area++ {
		if err := cluster.AddArea(AreaID(area+1), spatial.Rect{Min: spatial.Point{X: area * 10000, Y: 0}, Max: spatial.Point{X: (area + 1) * 10000, Y: 10000}}); err != nil {
			b.Fatal(err)
		}
	}
	for id := int64(1); id <= 1000; id++ {
		cluster.AddSubject(id, spatial.Point{X: (id * 397) % 40000, Y: (id * 269) % 10000})
	}
	for id := int64(2001); id <= 2100; id++ {
		cluster.AddObserver(id, id, spatial.Point{X: (id * 397) % 40000, Y: (id * 269) % 10000}, ObserverView{})
	}
	cluster.Flush()
	b.ReportAllocs()
	b.ResetTimer()
	for step := 0; step < b.N; step++ {
		offset := int64(step%97) * 41
		for id := int64(1); id <= 1000; id++ {
			_ = cluster.MoveSubject(id, spatial.Point{X: (id*397 + offset) % 40000, Y: (id*269 + offset) % 10000})
		}
		cluster.Flush()
	}
}

// 容量生效的密集随机行走：每个观察者约 40 个候选、上限 16，衡量移动重选的成本。
func BenchmarkClusterFlushRandomWalkCapped(b *testing.B) {
	cluster, err := NewAOICluster(AOIConfig{BlockSize: 500, EnterRadius: 600, LeaveRadius: 800, Bands: []int64{300}, MaxVisible: 16})
	if err != nil {
		b.Fatal(err)
	}
	for area := int64(0); area < 4; area++ {
		if err := cluster.AddArea(AreaID(area+1), spatial.Rect{Min: spatial.Point{X: area * 2500, Y: 0}, Max: spatial.Point{X: (area + 1) * 2500, Y: 2500}}); err != nil {
			b.Fatal(err)
		}
	}
	for id := int64(1); id <= 1000; id++ {
		cluster.AddSubject(id, spatial.Point{X: (id * 397) % 10000, Y: (id * 269) % 2500})
	}
	for id := int64(2001); id <= 2100; id++ {
		cluster.AddObserver(id, id, spatial.Point{X: (id * 397) % 10000, Y: (id * 269) % 2500}, ObserverView{})
	}
	cluster.Flush()
	b.ReportAllocs()
	b.ResetTimer()
	for step := 0; step < b.N; step++ {
		offset := int64(step%97) * 41
		for id := int64(1); id <= 1000; id++ {
			_ = cluster.MoveSubject(id, spatial.Point{X: (id*397 + offset) % 10000, Y: (id*269 + offset) % 2500})
		}
		cluster.Flush()
	}
}

// Regression (review): per-area MaxVisible multiplied a border observer's
// budget by the number of touched areas; the cap is now enforced globally at
// the cluster level.
func TestClusterMaxVisibleHoldsAcrossSeams(t *testing.T) {
	cluster, err := NewAOICluster(AOIConfig{BlockSize: 500, EnterRadius: 600, LeaveRadius: 800, MaxVisible: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddArea(1, spatial.Rect{Min: spatial.Point{X: 0, Y: 0}, Max: spatial.Point{X: 10000, Y: 10000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddArea(2, spatial.Rect{Min: spatial.Point{X: 10000, Y: 0}, Max: spatial.Point{X: 20000, Y: 10000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddObserver(1, 1, spatial.Point{X: 9900, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	cluster.AddSubject(2, spatial.Point{X: 9800, Y: 5000})  // area 1, distance 100
	cluster.AddSubject(3, spatial.Point{X: 10100, Y: 5000}) // area 2, distance 200
	cluster.Flush()
	if got := cluster.Visible(1); !reflect.DeepEqual(got, []int64{2}) {
		t.Fatalf("cap leaked across the seam: visible = %v, want [2]", got)
	}
	// The nearer newcomer displaces the incumbent, downstream sees the swap.
	cluster.AddSubject(4, spatial.Point{X: 9950, Y: 5000}) // distance 50
	events := cluster.Flush()
	want := []InterestEvent{
		{Observer: 1, Subject: 2, Kind: InterestLeave, Band: -1},
		{Observer: 1, Subject: 4, Kind: InterestEnter, Band: 0},
	}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("displacement events = %+v, want %+v", events, want)
	}
	if got := cluster.Visible(1); !reflect.DeepEqual(got, []int64{4}) {
		t.Fatalf("visible = %v, want [4]", got)
	}
}

// Regression (review): a area added after observers existed left stationary
// border observers with a permanent visibility hole into it (mirrors were
// only rebuilt on observer movement). AddArea now retrofits mirrors.
func TestClusterAddAreaBackfillsStationaryObservers(t *testing.T) {
	cluster, err := NewAOICluster(AOIConfig{BlockSize: 500, EnterRadius: 600, LeaveRadius: 800})
	if err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddArea(1, spatial.Rect{Min: spatial.Point{X: 0, Y: 0}, Max: spatial.Point{X: 10000, Y: 10000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddObserver(1, 1, spatial.Point{X: 9900, Y: 5000}, ObserverView{}); err != nil { // stationary turret at the future seam
		t.Fatal(err)
	}
	if err := cluster.AddArea(2, spatial.Rect{Min: spatial.Point{X: 10000, Y: 0}, Max: spatial.Point{X: 20000, Y: 10000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddSubject(2, spatial.Point{X: 10200, Y: 5000}); err != nil { // area 2, distance 300
		t.Fatal(err)
	}
	events := cluster.Flush()
	if len(events) != 1 || events[0].Kind != InterestEnter || events[0].Subject != 2 {
		t.Fatalf("stationary observer blind to the new area: %+v", events)
	}
}

// Regression (review): id 0 was half-tracked (spatial.BlockIndex silently refuses
// it) — visibility split between observers. Now rejected outright, and a
// giant LeaveRadius that would wrap the subscription box is rejected too.
func TestInterestRejectsZeroIDAndWrappingRadius(t *testing.T) {
	manager := interestFixture(t, AOIConfig{})
	if err := manager.AddSubject(0, spatial.Point{X: 5000, Y: 5000}); err == nil {
		t.Fatal("subject id 0 accepted")
	}
	if err := manager.AddObserver(0, 0, spatial.Point{X: 5000, Y: 5000}, ObserverView{}); err == nil {
		t.Fatal("observer id 0 accepted")
	}
	if _, err := NewAOI(AOIConfig{
		Bounds: spatial.Rect{Min: spatial.Point{X: 0, Y: 0}, Max: spatial.Point{X: 1000, Y: 1000}}, BlockSize: 100,
		EnterRadius: 1, LeaveRadius: int64(1) << 62,
	}); err == nil {
		t.Fatal("wrapping LeaveRadius accepted")
	}
}

// Regression (review): block-order admission could emit a transient
// Enter+Leave pair for a farther subject during one observer evaluation.
func TestInterestObserverEvaluationAdmitsNearestFirst(t *testing.T) {
	manager := interestFixture(t, AOIConfig{MaxVisible: 1})
	// Farther subject sits in a lower block index than the nearer one.
	manager.AddSubject(5, spatial.Point{X: 4600, Y: 4600}) // farther
	manager.AddSubject(9, spatial.Point{X: 5050, Y: 5050}) // nearer
	if err := manager.AddObserver(1, 1, spatial.Point{X: 5000, Y: 5000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	events := manager.Flush()
	want := []InterestEvent{{Observer: 1, Subject: 9, Kind: InterestEnter, Band: 0}}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("admission emitted transients: %+v, want %+v", events, want)
	}
}

func TestObserverBlockBudgetRefusesARatioThatSubscribesTheWholeMap(t *testing.T) {
	config := AOIConfig{
		Bounds:      spatial.Rect{Max: spatial.Point{X: 10000, Y: 10000}},
		BlockSize:   10,
		EnterRadius: 900,
		LeaveRadius: 1000,
	}
	if _, err := NewAOI(config); !errors.Is(err, ErrInterestBudget) {
		t.Fatalf("a configuration where one observer covers 40401 blocks was accepted: err=%v", err)
	}
}

// The budget is a configuration, not a constant: a deployment that really
// wants a wide view says so.
func TestObserverBlockBudgetIsConfigurable(t *testing.T) {
	config := AOIConfig{
		Bounds:            spatial.Rect{Max: spatial.Point{X: 10000, Y: 10000}},
		BlockSize:         10,
		EnterRadius:       900,
		LeaveRadius:       1000,
		MaxObserverBlocks: 100000,
	}
	if _, err := NewAOI(config); err != nil {
		t.Fatalf("an explicit budget did not admit the configuration: %v", err)
	}
}

// The ordinary shape — a block about the size of the view — is nowhere near
// the default budget, and the worst case is computed rather than sampled: a
// manager that only refused after an observer arrived would refuse in
// production and pass every start-up check.
func TestTheNineBlockShapeFitsTheDefaultBudget(t *testing.T) {
	manager, err := NewAOI(AOIConfig{
		Bounds:      spatial.Rect{Max: spatial.Point{X: 10000, Y: 10000}},
		BlockSize:   150,
		EnterRadius: 120,
		LeaveRadius: 150,
	})
	if err != nil {
		t.Fatalf("the classic nine-block configuration was refused: %v", err)
	}
	if err := manager.AddObserver(1, 1, spatial.Point{X: 5000, Y: 5000}, ObserverView{}); err != nil {
		t.Fatalf("add observer: %v", err)
	}
	if blocks := len(manager.observers[1].blocks); blocks > 16 {
		t.Fatalf("a block-sized view subscribed to %d blocks", blocks)
	}
}

// A radius so large that the box arithmetic would overflow must be refused by
// the budget rather than wrap into a small number.
func TestObserverBlockBudgetSaturatesInsteadOfWrapping(t *testing.T) {
	config := AOIConfig{
		Bounds:      spatial.Rect{Max: spatial.Point{X: 1 << 40, Y: 1 << 40}},
		BlockSize:   1,
		EnterRadius: 1 << 40,
		LeaveRadius: 1 << 41,
	}
	if _, err := NewAOI(config); err == nil {
		t.Fatal("a configuration whose observer box covers the whole map was accepted")
	}
}

func TestInterestRefusesUnknownObserversAndZeroBlocks(t *testing.T) {
	manager := interestFixture(t, AOIConfig{})
	if err := manager.MoveObserver(999, spatial.Point{}); !errors.Is(err, ErrInterestUnknown) {
		t.Fatalf("MoveObserver of an unknown observer = %v", err)
	}
	if _, err := NewAOICluster(AOIConfig{EnterRadius: 10, LeaveRadius: 20}); !errors.Is(err, spatial.ErrInvalidBounds) {
		t.Fatalf("NewAOICluster without a block size = %v", err)
	}
}

func interestConfig() AOIConfig {
	return AOIConfig{Bounds: spatial.Rect{Min: spatial.Point{X: 0, Y: 0}, Max: spatial.Point{X: 1000, Y: 1000}}, BlockSize: 100, EnterRadius: 60, LeaveRadius: 80, Bands: []int64{20, 40}}
}

// The interest manager's configuration is what keeps its box arithmetic from
// wrapping and its hysteresis from oscillating; every invalid shape is
// refused at construction.
func TestNewInterestManagerRefusesEachInvalidConfig(t *testing.T) {
	if _, err := NewAOI(interestConfig()); err != nil {
		t.Fatalf("baseline rejected: %v", err)
	}
	cases := []struct {
		name   string
		mutate func(*AOIConfig)
		want   error
	}{
		{"empty bounds", func(c *AOIConfig) {
			c.Bounds = spatial.Rect{Min: spatial.Point{X: 5, Y: 5}, Max: spatial.Point{X: 5, Y: 5}}
		}, spatial.ErrInvalidBounds},
		{"block size zero", func(c *AOIConfig) { c.BlockSize = 0 }, spatial.ErrInvalidBounds},
		{"enter radius zero", func(c *AOIConfig) { c.EnterRadius = 0 }, ErrInterestConfig},
		{"leave radius below enter", func(c *AOIConfig) { c.LeaveRadius = c.EnterRadius - 1 }, ErrInterestConfig},
		{"leave radius would wrap", func(c *AOIConfig) { c.LeaveRadius = maxInterestRadius }, ErrInterestConfig},
		{"band edge zero", func(c *AOIConfig) { c.Bands = []int64{0, 40} }, ErrInterestConfig},
		{"bands not ascending", func(c *AOIConfig) { c.Bands = []int64{40, 40} }, ErrInterestConfig},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := interestConfig()
			tc.mutate(&cfg)
			if _, err := NewAOI(cfg); !errors.Is(err, tc.want) {
				t.Fatalf("NewAOI = %v, want %v", err, tc.want)
			}
		})
	}
}

// Subjects and observers live inside the bounds and are addressed by id;
// a point outside the world or an id nobody registered is refused rather
// than indexed into a block that does not exist.
func TestInterestManagerRefusesOutOfBoundsAndUnknownIDs(t *testing.T) {
	m, err := NewAOI(interestConfig())
	if err != nil {
		t.Fatal(err)
	}
	outside := spatial.Point{X: 5000, Y: 5}
	if err := m.AddSubject(1, outside); !errors.Is(err, spatial.ErrInvalidBounds) {
		t.Fatalf("AddSubject outside = %v", err)
	}
	if err := m.AddObserver(9, 9, outside, ObserverView{}); !errors.Is(err, spatial.ErrInvalidBounds) {
		t.Fatalf("AddObserver outside = %v", err)
	}
	if err := m.MoveSubject(1, spatial.Point{X: 1, Y: 1}); !errors.Is(err, ErrInterestUnknown) {
		t.Fatalf("MoveSubject unknown = %v", err)
	}
	if err := m.RemoveSubject(1); !errors.Is(err, ErrInterestUnknown) {
		t.Fatalf("RemoveSubject unknown = %v", err)
	}
	if err := m.MoveObserver(9, spatial.Point{X: 1, Y: 1}); !errors.Is(err, ErrInterestUnknown) {
		t.Fatalf("MoveObserver unknown = %v", err)
	}
	if err := m.RemoveObserver(9); !errors.Is(err, ErrInterestUnknown) {
		t.Fatalf("RemoveObserver unknown = %v", err)
	}
	if err := m.AddSubject(1, spatial.Point{X: 10, Y: 10}); err != nil {
		t.Fatal(err)
	}
	if err := m.AddObserver(9, 9, spatial.Point{X: 12, Y: 12}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := m.MoveSubject(1, outside); !errors.Is(err, spatial.ErrInvalidBounds) {
		t.Fatalf("MoveSubject outside = %v", err)
	}
	if err := m.MoveObserver(9, outside); !errors.Is(err, spatial.ErrInvalidBounds) {
		t.Fatalf("MoveObserver outside = %v", err)
	}
	if got := m.Visible(9); len(got) != 1 || got[0] != 1 {
		t.Fatalf("refused moves must leave positions intact; visible=%v", got)
	}
}

// 以优化前完整候选遍历作对照，覆盖容量、同批多原因、退出和 ID 重建。
func TestAOICandidatesMatchReference(t *testing.T) {
	for _, mode := range []AOIIndexMode{IndexBlock, IndexCrossList, IndexKDTree} {
		for _, limit := range []int{0, 1, 12, 64} {
			for _, workers := range []int{1, 4} {
				t.Run(fmt.Sprintf("%s/limit=%d/workers=%d", mode, limit, workers), func(t *testing.T) {
					config := AOIConfig{IndexMode: mode, Bounds: spatial.Rect{Max: spatial.Point{X: 2000, Y: 2000}}, BlockSize: 100, EnterRadius: 160, LeaveRadius: 200, MaxVisible: limit, Bands: []int64{50, 100}}
					actual, err := NewAOI(config)
					if err != nil {
						t.Fatal(err)
					}
					config.IndexMode = IndexBlock // 对照固定用块索引的完整遍历，三种索引都要与它逐事件一致
					reference, err := NewAOI(config)
					if err != nil {
						t.Fatal(err)
					}
					check := func(err error) {
						t.Helper()
						if err != nil {
							t.Fatal(err)
						}
					}
					rng := rand.New(rand.NewPCG(13, 29))
					point := func() spatial.Point { return spatial.Point{X: 400 + rng.Int64N(600), Y: 400 + rng.Int64N(600)} }
					for id := int64(1); id <= 80; id++ {
						at := point()
						for _, a := range []*AOI{actual, reference} {
							check(a.AddSubject(id, at))
						}
					}
					for id := int64(1); id <= 24; id++ {
						at := point()
						for _, a := range []*AOI{actual, reference} {
							check(a.AddObserver(id, id, at, ObserverView{}))
						}
					}
					compare := func() {
						t.Helper()
						if a, r := actual.Flush(), reference.Flush(); !reflect.DeepEqual(a, r) {
							t.Fatalf("spatial events differ:\n%v\n%v", a, r)
						}
						if a, r := actual.FlushBlocks(), reference.FlushBlocks(); !reflect.DeepEqual(a, r) {
							t.Fatalf("coverage events differ:\n%v\n%v", a, r)
						}
						for id := int64(1); id <= 24; id++ {
							if !reflect.DeepEqual(actual.Visible(id), reference.Visible(id)) || !reflect.DeepEqual(actual.observers[id].blockVisible, reference.observers[id].blockVisible) {
								t.Fatalf("observer %d differs", id)
							}
						}
					}
					compare()
					for batch := range 80 {
						actual.beginBatch()
						reference.beginBatch()
						for operation := range 12 {
							sid, oid := 1+rng.Int64N(80), 1+rng.Int64N(24)
							at := point()
							blocks := []int64{actual.BlockAt(at), actual.BlockAt(point())}
							for _, a := range []*AOI{actual, reference} {
								switch (batch + operation) % 5 {
								case 0:
									check(a.MoveSubject(sid, at))
								case 1:
									check(a.MoveObserver(oid, at))
								case 2:
									check(a.SetObservedBlocks(sid, blocks))
								case 3:
									check(a.RemoveObserver(oid))
									check(a.AddObserver(oid, oid, at, ObserverView{}))
								case 4:
									check(a.RemoveSubject(sid))
									check(a.AddSubject(sid, at))
								}
							}
						}
						for _, o := range reference.dirty {
							o.dirty = dirtySpatial | dirtyCoverage
						}
						reference.serialWork = aoiWorkspace{}
						reference.workerWork = nil
						actual.endBatch(workers)
						reference.batching = false
						for _, o := range reference.dirty {
							reference.evaluateObserverReference(o, &aoiWorkspace{}, o.dirty)
							o.dirty = 0
						}
						clear(reference.dirty)
						compare()
					}
				})
			}
		}
	}
}

// 保留优化前的完整候选遍历算法，作为事件与可见集的对照；共用已修正的单对状态机。
func (m *AOI) evaluateObserverReference(observer *interestObserver, work *aoiWorkspace, reason observerDirty) {
	if reason&dirtyCoverage != 0 {
		m.evaluateObserved(observer)
	}
	if reason&dirtySpatial == 0 {
		return
	}
	work.visible = work.visible[:0]
	for id := range observer.visible {
		work.visible = append(work.visible, id)
	}
	slices.Sort(work.visible)
	for _, subject := range work.visible {
		at, exists := m.subjects[subject]
		m.evaluatePair(observer, subject, at, !exists)
	}
	blocks := make([]int64, 0, len(observer.blocks))
	for block := range observer.blocks {
		blocks = append(blocks, block)
	}
	slices.Sort(blocks)
	// Admit new candidates nearest-first: block-order admission could let a
	// farther subject enter and be evicted by a nearer one within the same
	// evaluation, emitting a transient Enter+Leave pair downstream.
	candidates := work.candidates[:0]
	seen := make(map[int64]struct{})
	query := work.query[:0]
	for _, block := range blocks {
		query = m.index.AppendBlockIDs(query[:0], block)
		for _, subject := range query {
			if _, alreadyVisible := observer.visible[subject]; alreadyVisible {
				continue
			}
			if _, duplicate := seen[subject]; duplicate {
				continue
			}
			seen[subject] = struct{}{}
			if at, exists := m.subjects[subject]; exists {
				candidates = append(candidates, entryCandidate{subject: subject, at: at, distance: spatial.DistanceSquared(observer.at, at)})
			}
		}
	}
	work.query, work.candidates = query, candidates
	slices.SortFunc(candidates, func(a, b entryCandidate) int {
		if order := cmp.Compare(a.distance, b.distance); order != 0 {
			return order
		}
		return cmp.Compare(a.subject, b.subject)
	})
	for _, candidate := range candidates {
		m.evaluatePair(observer, candidate.subject, candidate.at, false)
	}
}

func TestAOIMaxVisibleEvictsNegativeID(t *testing.T) {
	m, err := NewAOI(AOIConfig{Bounds: spatial.Rect{Max: spatial.Point{X: 2000, Y: 2000}}, BlockSize: 100, EnterRadius: 100, LeaveRadius: 120, MaxVisible: 1})
	if err != nil {
		t.Fatal(err)
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(m.AddObserver(1001, 1001, spatial.Point{X: 1000, Y: 1000}, ObserverView{}))
	check(m.AddSubject(-2, spatial.Point{X: 1090, Y: 1000}))
	m.Flush()
	check(m.AddSubject(3, spatial.Point{X: 1010, Y: 1000}))
	if got := m.Visible(1001); !slices.Equal(got, []int64{3}) {
		t.Fatalf("closer subject must replace negative ID: got %v", got)
	}
	want := []InterestEvent{{Observer: 1001, Subject: -2, Kind: InterestLeave, Band: -1}, {Observer: 1001, Subject: 3, Kind: InterestEnter, Band: 0}}
	if got := m.Flush(); !slices.Equal(got, want) {
		t.Fatalf("events: got %v want %v", got, want)
	}
}

// 同距离保留旧成员；多个最远成员同距时，按较小 ID 淘汰。
func TestAOICandidatesPreserveDistanceTies(t *testing.T) {
	for _, workers := range []int{1, 4} {
		m, err := NewAOI(AOIConfig{Bounds: spatial.Rect{Max: spatial.Point{X: 2000, Y: 2000}}, BlockSize: 100, EnterRadius: 100, LeaveRadius: 120, MaxVisible: 2})
		if err != nil {
			t.Fatal(err)
		}
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		check(m.AddObserver(1001, 1001, spatial.Point{X: 1000, Y: 1000}, ObserverView{}))
		check(m.AddSubject(-2, spatial.Point{X: 1090, Y: 1000}))
		check(m.AddSubject(2, spatial.Point{X: 910, Y: 1000}))
		m.beginBatch()
		check(m.AddSubject(3, spatial.Point{X: 1000, Y: 1090}))
		m.endBatch(workers)
		if got := m.Visible(1001); !slices.Equal(got, []int64{-2, 2}) {
			t.Fatalf("ties replaced incumbents: %v", got)
		}
		m.beginBatch()
		check(m.AddSubject(4, spatial.Point{X: 1010, Y: 1000}))
		m.endBatch(workers)
		if got := m.Visible(1001); !slices.Equal(got, []int64{2, 4}) {
			t.Fatalf("wrong farthest tie eviction: %v", got)
		}
	}
}

func TestAOIEventCollectionSerialAndParallelLifecycle(t *testing.T) {
	run := func(workers int) [][]InterestEvent {
		a := interestFixture(t, AOIConfig{EnterRadius: 100, LeaveRadius: 130, BlockSize: 50})
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		at := spatial.Point{X: 100, Y: 100}
		check(a.AddSubject(100, at))
		for id := int64(1); id <= 8; id++ {
			check(a.AddObserver(id, id, at, ObserverView{}))
		}
		a.Flush()
		a.FlushBlocks()
		a.beginBatch()
		check(a.MoveSubject(100, spatial.Point{X: 900, Y: 900}))
		check(a.SetObservedBlocks(100, []int64{a.BlockAt(at)}))
		a.endBatch(workers)
		spatialEvents, blockEvents := a.Flush(), a.FlushBlocks()
		if len(spatialEvents) != 8 || len(blockEvents) != 8 {
			t.Fatalf("lost batch events: %v %v", spatialEvents, blockEvents)
		}
		for i := range spatialEvents {
			if spatialEvents[i].Kind != InterestLeave || blockEvents[i].Kind != InterestEnter {
				t.Fatal("wrong transition")
			}
		}
		check(a.RemoveObserver(1))
		check(a.AddObserver(1, 1, at, ObserverView{}))
		lifecycle := a.FlushBlocks()
		if len(lifecycle) != 2 || lifecycle[0].Kind != InterestLeave || lifecycle[1].Kind != InterestEnter {
			t.Fatalf("reordered lifecycle: %v", lifecycle)
		}
		if len(a.Flush()) != 0 || len(a.FlushBlocks()) != 0 {
			t.Fatal("events delivered twice")
		}
		return [][]InterestEvent{spatialEvents, blockEvents, lifecycle}
	}
	if one, many := run(1), run(4); !reflect.DeepEqual(one, many) {
		t.Fatalf("serial=%v parallel=%v", one, many)
	}
}

// 强制全量重算作为分类重算的对照，覆盖同批多原因、退出和 ID 重建。
func TestAOISelectiveRecomputeMatchesFullRecompute(t *testing.T) {
	for _, tc := range []struct {
		mode    AOIIndexMode
		workers int
	}{
		{IndexBlock, 1}, {IndexBlock, 4}, {IndexCrossList, 1}, {IndexCrossList, 4}, {IndexKDTree, 1}, {IndexKDTree, 4},
	} {
		// origin 400 是全正坐标；-300 让活动区横跨原点，负坐标的分块和排序也要一致。
		for _, origin := range []int64{400, -300} {
			for _, seed := range []uint64{29, 101, 2027} {
				testAOISelectiveRecompute(t, tc.mode, tc.workers, origin, seed)
			}
		}
	}
}

func testAOISelectiveRecompute(t *testing.T, mode AOIIndexMode, workers int, origin int64, seed uint64) {
	t.Run(fmt.Sprintf("%s/%d/origin=%d/seed=%d", mode, workers, origin, seed), func(t *testing.T) {
		bounds := spatial.Rect{Min: spatial.Point{X: origin - 400, Y: origin - 400}, Max: spatial.Point{X: origin + 1600, Y: origin + 1600}}
		config := AOIConfig{IndexMode: mode, Bounds: bounds, BlockSize: 100, EnterRadius: 160, LeaveRadius: 200, MaxVisible: 12, Bands: []int64{50, 100}}
		actual, err := NewAOI(config)
		if err != nil {
			t.Fatal(err)
		}
		config.IndexMode = IndexBlock // independent reference: force full recompute over Block candidates
		reference, err := NewAOI(config)
		if err != nil {
			t.Fatal(err)
		}
		check := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		rng := rand.New(rand.NewPCG(13, seed))
		point := func() spatial.Point { return spatial.Point{X: origin + rng.Int64N(600), Y: origin + rng.Int64N(600)} }
		for id := int64(1); id <= 80; id++ {
			at := point()
			for _, a := range []*AOI{actual, reference} {
				check(a.AddSubject(id, at))
			}
		}
		for id := int64(1); id <= 24; id++ {
			at := point()
			for _, a := range []*AOI{actual, reference} {
				check(a.AddObserver(id, id, at, ObserverView{}))
			}
		}
		compare := func() {
			t.Helper()
			if a, r := actual.Flush(), reference.Flush(); !reflect.DeepEqual(a, r) {
				t.Fatalf("spatial events differ:\n%v\n%v", a, r)
			}
			if a, r := actual.FlushBlocks(), reference.FlushBlocks(); !reflect.DeepEqual(a, r) {
				t.Fatalf("coverage events differ:\n%v\n%v", a, r)
			}
			for id := int64(1); id <= 24; id++ {
				if !reflect.DeepEqual(actual.Visible(id), reference.Visible(id)) || !reflect.DeepEqual(actual.observers[id].blockVisible, reference.observers[id].blockVisible) {
					t.Fatalf("observer %d differs", id)
				}
			}
		}
		compare()
		for batch := range 80 {
			actual.beginBatch()
			reference.beginBatch()
			for operation := range 12 {
				sid, oid := 1+rng.Int64N(80), 1+rng.Int64N(24)
				at := point()
				blocks := []int64{actual.BlockAt(at), actual.BlockAt(point())}
				for _, a := range []*AOI{actual, reference} {
					switch (batch + operation) % 5 {
					case 0:
						check(a.MoveSubject(sid, at))
					case 1:
						check(a.MoveObserver(oid, at))
					case 2:
						check(a.SetObservedBlocks(sid, blocks))
					case 3:
						check(a.RemoveObserver(oid))
						check(a.AddObserver(oid, oid, at, ObserverView{}))
					case 4:
						check(a.RemoveSubject(sid))
						check(a.AddSubject(sid, at))
					}
				}
			}
			for _, o := range reference.dirty {
				o.dirty = dirtySpatial | dirtyCoverage
			}
			reference.serialWork = aoiWorkspace{}
			reference.workerWork = nil
			actual.endBatch(workers)
			reference.endBatch(1)
			compare()
		}
	})
}

// denseSaturatedAOI 是与 sync-aoi 多视野同形的小场景：目标按 30 的间距排成网格，观察者多于目标、站在网格点上，
// 进入半径内约 78 个目标，MaxVisible 20，每个观察者都处在容量饱和状态。
func denseSaturatedAOI(t testing.TB, side, observers int) (*AOI, []spatial.Point) {
	t.Helper()
	a, err := NewAOI(AOIConfig{Bounds: spatial.Rect{Max: spatial.Point{X: int64(side)*30 + 600, Y: int64(side)*30 + 600}}, BlockSize: 150, EnterRadius: 150, LeaveRadius: 180, MaxVisible: 20})
	if err != nil {
		t.Fatal(err)
	}
	positions := make([]spatial.Point, side*side+1)
	for id := 1; id <= side*side; id++ {
		positions[id] = spatial.Point{X: 300 + int64((id-1)%side)*30, Y: 300 + int64((id-1)/side)*30}
		if err := a.AddSubject(int64(id), positions[id]); err != nil {
			t.Fatal(err)
		}
	}
	for i := range observers {
		at := positions[1+(i*7919)%(side*side)]
		if err := a.AddObserver(int64(100_000+i), 0, at, ObserverView{}); err != nil {
			t.Fatal(err)
		}
	}
	a.Flush()
	a.FlushBlocks()
	return a, positions
}

// 一批里只有目标移动、观察者没动时，只需要评估移动了的那些 (观察者, 目标)；不能因为目标落在观察者订阅的块里，
// 就对每个这样的观察者重新遍历全部候选（多视野时几乎所有观察者每批都被波及，AOI 成本随视野数放大）。
// 这里移动的目标要么在观察者进入半径之外，要么远于已满的可见集里最远的成员，结果不变，所以一次完整遍历都不应发生。
func TestAOIBatchSubjectMovesDoNotRescanSettledObservers(t *testing.T) {
	for _, workers := range []int{1, 4} {
		t.Run(fmt.Sprint(workers), func(t *testing.T) {
			a, positions := denseSaturatedAOI(t, 20, 0)
			// 观察者集中在网格左下角，目标从右上角移动：同在订阅块内，却远在进入半径之外。
			for i := range 30 {
				at := spatial.Point{X: 300 + int64(i%6)*30, Y: 300 + int64(i/6)*30}
				if err := a.AddObserver(int64(100_000+i), 0, at, ObserverView{}); err != nil {
					t.Fatal(err)
				}
			}
			a.Flush()
			a.FlushBlocks()
			before := a.fullScans
			a.beginBatch()
			moved := 0
			for id := 1; id < len(positions); id++ {
				at := positions[id]
				if at.X < 300+8*30 || at.Y < 300+8*30 || at.X > 300+11*30 || at.Y > 300+11*30 {
					continue
				}
				at.X++
				if err := a.MoveSubject(int64(id), at); err != nil {
					t.Fatal(err)
				}
				moved++
			}
			dirtied := len(a.dirty)
			a.endBatch(workers)
			if moved == 0 || dirtied == 0 {
				t.Fatalf("scene must dirty observers: moved=%d dirtied=%d", moved, dirtied)
			}
			if events := a.Flush(); len(events) != 0 {
				t.Fatalf("far moves changed visibility: %v", events)
			}
			if scans := a.fullScans - before; scans != 0 {
				t.Fatalf("%d subject moves made %d of %d dirtied observers rescan all candidates; want 0", moved, scans, dirtied)
			}
		})
	}
}

// 只评估移动目标（evaluateMoved）必须与完整重评逐项相同：容量饱和、同距并列、成员离开后补位、成员移远、
// 目标退出与重建、观察者移动、额外覆盖，以及批次之间穿插的串行逐对评估（它不补位，之后必须回到完整重评）。
// 对照组把每个被波及的观察者强制完整重评；同时确认快速路径确实被走到，测试不是空转。
func TestAOIMovedOnlyEvaluationMatchesFullRecompute(t *testing.T) {
	for _, limit := range []int{0, 3, 12} {
		for _, workers := range []int{1, 4} {
			t.Run(fmt.Sprintf("limit=%d/workers=%d", limit, workers), func(t *testing.T) {
				config := AOIConfig{Bounds: spatial.Rect{Max: spatial.Point{X: 2000, Y: 2000}}, BlockSize: 100, EnterRadius: 150, LeaveRadius: 190, MaxVisible: limit, Bands: []int64{60, 110}}
				actual, err := NewAOI(config)
				if err != nil {
					t.Fatal(err)
				}
				reference, err := NewAOI(config)
				if err != nil {
					t.Fatal(err)
				}
				check := func(err error) {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
				}
				rng := rand.New(rand.NewPCG(41, uint64(limit*10+workers)))
				// 坐标取 10 的倍数，制造大量同距并列。
				point := func() spatial.Point { return spatial.Point{X: 500 + 10*rng.Int64N(60), Y: 500 + 10*rng.Int64N(60)} }
				positions := make(map[int64]spatial.Point)
				for id := int64(1); id <= 120; id++ {
					positions[id] = point()
					for _, a := range []*AOI{actual, reference} {
						check(a.AddSubject(id, positions[id]))
					}
				}
				for id := int64(1); id <= 30; id++ {
					at := point()
					for _, a := range []*AOI{actual, reference} {
						check(a.AddObserver(1000+id, id, at, ObserverView{}))
					}
				}
				compare := func(round int) {
					t.Helper()
					if a, r := actual.Flush(), reference.Flush(); !reflect.DeepEqual(a, r) {
						t.Fatalf("round %d spatial events differ:\n%v\n%v", round, a, r)
					}
					if a, r := actual.FlushBlocks(), reference.FlushBlocks(); !reflect.DeepEqual(a, r) {
						t.Fatalf("round %d coverage events differ:\n%v\n%v", round, a, r)
					}
					for id := int64(1001); id <= 1030; id++ {
						if !reflect.DeepEqual(actual.Visible(id), reference.Visible(id)) {
							t.Fatalf("round %d observer %d differs: %v vs %v", round, id, actual.Visible(id), reference.Visible(id))
						}
					}
				}
				compare(-1)
				dirtied, scansBefore := 0, actual.fullScans
				for round := range 300 {
					actual.beginBatch()
					reference.beginBatch()
					for range 10 {
						sid, oid := 1+rng.Int64N(120), 1001+rng.Int64N(30)
						// 小步移动为主（快速路径的常见情形），偶尔远跳、观察者移动、覆盖、退出重建。
						at := positions[sid]
						at.X = min(max(at.X+10*(rng.Int64N(7)-3), 0), 1999)
						at.Y = min(max(at.Y+10*(rng.Int64N(7)-3), 0), 1999)
						kind, far := rng.IntN(20), point()
						for _, a := range []*AOI{actual, reference} {
							switch {
							case kind < 14:
								check(a.MoveSubject(sid, at))
							case kind < 16:
								check(a.MoveSubject(sid, far))
							case kind < 17:
								check(a.MoveObserver(oid, far))
							case kind < 18:
								check(a.SetObservedBlocks(sid, []int64{a.BlockAt(at)}))
							case kind < 19:
								check(a.RemoveSubject(sid))
								check(a.AddSubject(sid, at))
							default:
								check(a.RemoveSubject(sid))
							}
						}
						switch {
						case kind < 14:
							positions[sid] = at
						case kind < 16:
							positions[sid] = far
						case kind == 19:
							for _, a := range []*AOI{actual, reference} {
								check(a.AddSubject(sid, positions[sid]))
							}
						}
					}
					dirtied += len(actual.dirty)
					for _, o := range reference.dirty {
						o.dirty = dirtySpatial | dirtyCoverage
					}
					actual.endBatch(workers)
					reference.endBatch(1)
					compare(round)
					// 批次之间偶尔走串行逐对评估：它不补位，被它碰过的观察者下一批必须完整重评。
					if round%7 == 0 {
						sid := 1 + rng.Int64N(120)
						at := point()
						positions[sid] = at
						for _, a := range []*AOI{actual, reference} {
							check(a.MoveSubject(sid, at))
						}
						compare(round)
					}
				}
				if scans := int(actual.fullScans - scansBefore); scans >= dirtied {
					t.Fatalf("moved-only path never taken: %d full scans for %d dirtied observers", scans, dirtied)
				}
			})
		}
	}
}

func TestAOIWorkspaceDropsOversizedScratch(t *testing.T) {
	w := aoiWorkspace{visible: make([]int64, 0, aoiWorkspaceLimit+1), query: make([]int64, 0, aoiWorkspaceLimit+1), candidates: make([]entryCandidate, 0, aoiWorkspaceLimit+1)}
	w.release()
	if w.visible != nil || w.query != nil || w.candidates != nil {
		t.Fatal("oversized scratch retained")
	}
}

func TestFarthestTieKeepsDeterministicEviction(t *testing.T) {
	for range 100 {
		a := interestFixture(t, AOIConfig{MaxVisible: 2})
		a.subjects[10] = spatial.Point{X: 400, Y: 500}
		a.subjects[20] = spatial.Point{X: 600, Y: 500}
		observer := &interestObserver{id: 1, at: spatial.Point{X: 500, Y: 500}, visible: map[int64]int{20: 0, 10: 0}}
		if a.evictFarther(observer, spatial.Point{X: 500, Y: 600}) {
			t.Fatal("equal distance replaced held object")
		}
		if !a.evictFarther(observer, spatial.Point{X: 500, Y: 550}) {
			t.Fatal("nearer object not admitted")
		}
		if _, exists := observer.visible[10]; exists {
			t.Fatal("tie no longer evicts lower ID")
		}
	}
}

// 同一目标被两个视野以不同层级看见、不知道字段（没有 ViewSets）时取并集，不再按优先级只留一个；关系视野解除后回到空间视野的层级。
func TestInterestUnionsTheLayersOfDifferentViews(t *testing.T) {
	near, team := entity.SyncProfile{Key: "near"}, entity.SyncProfile{Key: "team", LOD: 8}
	m, err := entitysync.NewManager(entitysync.ManagerConfig{Transport: &sink{}, ProfilePriorities: map[entity.SyncProfile]int{team: -5}})
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close(context.Background())
	player(t, m, 1)
	var captured entity.SyncProfile
	s := entity.NewSubjectSyncState(entity.SubjectSyncCreateParam{Enabled: true, SubjectID: 2, Packer: entity.SubjectSyncPackFunc{Snapshot: func(p entity.SyncProfile) (entity.FrozenSyncPayload, error) {
		captured = p
		return entity.TakeFrozenSyncPayload(1, []byte("view")), nil
	}}})
	if err := m.Register(s); err != nil {
		t.Fatal(err)
	}
	in, err := NewInterest(InterestConfig{Manager: m, AOI: AOIConfig{Bounds: spatial.Rect{Max: spatial.Point{X: 1000, Y: 1000}}, BlockSize: 150, EnterRadius: 120, LeaveRadius: 150},
		BandLayer: func(int, int) entity.SyncProfile { return near }})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if err := in.DefineRelationView(100, team); err != nil {
		t.Fatal(err)
	}
	if err := in.AttachView(1, 100); err != nil {
		t.Fatal(err)
	}
	if err := in.Enter(1, 1, spatial.Point{X: 500, Y: 500}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := in.Show(2, spatial.Point{X: 510, Y: 500}); err != nil {
		t.Fatal(err)
	}
	if err := in.AddViewMembers(100, 2); err != nil {
		t.Fatal(err)
	}
	if refusals := in.Apply(); len(refusals) != 0 {
		t.Fatal(refusals)
	}
	if err := m.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if want := entity.UnionSyncProfiles(near, team); captured != want {
		t.Fatalf("layers not unioned: %+v, want %+v", captured, want)
	}
	if err := in.DetachView(1, 100); err != nil {
		t.Fatal(err)
	}
	in.Apply()
	if err := m.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if captured != near.Normalize() {
		t.Fatalf("spatial layer lost: %+v", captured)
	}
}

// 观察者不看见自己的实体：距离入场、整体重评与额外覆盖块三条路径都排除自身。
func TestAOIObserverNeverSeesItsOwnSubject(t *testing.T) {
	manager := interestFixture(t, AOIConfig{})
	at := spatial.Point{X: 5000, Y: 5000}
	if err := manager.AddSubject(1, at); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddObserver(1, 1, at, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddSubject(2, spatial.Point{X: 5100, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	if err := manager.SetObservedBlocks(1, []int64{manager.BlockAt(spatial.Point{X: 5300, Y: 5000})}); err != nil {
		t.Fatal(err)
	}
	if err := manager.MoveObserver(1, spatial.Point{X: 5010, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	if err := manager.MoveSubject(1, spatial.Point{X: 5010, Y: 5000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 2, Kind: InterestEnter, Band: 0}})
	if events := manager.FlushBlocks(); len(events) != 0 {
		t.Fatalf("the observer saw its own coverage block: %+v", events)
	}
}

// ---- 按观察者配置的视野 ----

// viewConfig：缺省视野 100/130（滞回 30），视野大小可在 [50, 300] 内按 50 取整，两层 LOD。
func viewConfig() AOIConfig {
	return AOIConfig{
		Bounds: spatial.Rect{Max: spatial.Point{X: 2000, Y: 2000}}, BlockSize: 100,
		EnterRadius: 100, LeaveRadius: 130,
		MinViewRadius: 50, MaxLeaveRadius: 330, ViewRadiusStep: 50,
		LODs: [][]int64{{50}, {100, 200}},
	}
}

func viewFixture(t *testing.T) *AOI {
	t.Helper()
	manager, err := NewAOI(viewConfig())
	if err != nil {
		t.Fatal(err)
	}
	return manager
}

// 两个观察者站在同一点，半径不同：各自按自己的进入 / 离开半径进出，订阅的块数也按各自的离开半径。
func TestAOIObserverRadiusIsPerObserver(t *testing.T) {
	manager := viewFixture(t)
	center := spatial.Point{X: 1000, Y: 1000}
	if err := manager.AddObserver(1, 0, center, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if err := manager.AddObserver(2, 0, center, ObserverView{Radius: 300}); err != nil {
		t.Fatal(err)
	}
	if got := len(manager.observers[2].blocks); got <= len(manager.observers[1].blocks) {
		t.Fatalf("the wide observer subscribes %d blocks, the default one %d", got, len(manager.observers[1].blocks))
	}
	if err := manager.AddSubject(10, spatial.Point{X: 1200, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 2, Subject: 10, Kind: InterestEnter, Band: 1}})
	// 离开半径 300+30：320 处仍保持，340 处离开；缺省观察者始终看不见。
	if err := manager.MoveSubject(10, spatial.Point{X: 1320, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), nil)
	if err := manager.MoveSubject(10, spatial.Point{X: 1340, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 2, Subject: 10, Kind: InterestLeave, Band: -1}})
	// 缺省观察者按 100 进入、130 离开。
	if err := manager.MoveSubject(10, spatial.Point{X: 1090, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{
		{Observer: 1, Subject: 10, Kind: InterestEnter, Band: 1},
		{Observer: 2, Subject: 10, Kind: InterestEnter, Band: 1},
	})
	if err := manager.MoveSubject(10, spatial.Point{X: 1140, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 10, Kind: InterestLeave, Band: -1}})
}

// 运行期换视野：变大时新进入的目标 Enter，只换层级时按新分档 BandChanged 且订阅块不变，变小时超出的 Leave。
func TestAOISetObserverViewGrowsChangesLODAndShrinks(t *testing.T) {
	manager := viewFixture(t)
	center := spatial.Point{X: 1000, Y: 1000}
	for id, x := range map[int64]int64{11: 40, 12: 150, 13: 250} {
		if err := manager.AddSubject(id, spatial.Point{X: 1000 + x, Y: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.AddObserver(1, 0, center, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 11, Kind: InterestEnter, Band: 0}})

	if view, err := manager.SetObserverView(1, ObserverView{Radius: 300}); err != nil || view != (ObserverView{Radius: 300}) {
		t.Fatalf("grow: view=%+v err=%v", view, err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{
		{Observer: 1, Subject: 12, Kind: InterestEnter, Band: 1},
		{Observer: 1, Subject: 13, Kind: InterestEnter, Band: 1},
	})

	blocks := maps.Clone(manager.observers[1].blocks)
	if _, err := manager.SetObserverView(1, ObserverView{LOD: 1, Radius: 300}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 13, Kind: InterestBandChanged, Band: 2}})
	if !maps.Equal(blocks, manager.observers[1].blocks) {
		t.Fatal("changing only the LOD level changed the subscribed blocks")
	}

	if _, err := manager.SetObserverView(1, ObserverView{LOD: 1, Radius: 100}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{
		{Observer: 1, Subject: 12, Kind: InterestLeave, Band: -1},
		{Observer: 1, Subject: 13, Kind: InterestLeave, Band: -1},
	})
	if got := manager.Visible(1); !slices.Equal(got, []int64{11}) {
		t.Fatalf("visible after shrinking = %v", got)
	}
	if _, err := manager.SetObserverView(1, ObserverView{LOD: 2}); !errors.Is(err, ErrObserverView) {
		t.Fatalf("unconfigured LOD accepted: %v", err)
	}
	if _, err := manager.SetObserverView(99, ObserverView{}); !errors.Is(err, ErrInterestUnknown) {
		t.Fatalf("unknown observer: %v", err)
	}
}

// 视野大小夹到 [MinViewRadius, MaxLeaveRadius − 滞回量]，再从 MinViewRadius 起按步长向下取整；零值取缺省；层级必须已配置。
func TestAOIViewIsClampedAndQuantized(t *testing.T) {
	config := AOIConfig{Bounds: spatial.Rect{Max: spatial.Point{X: 2000, Y: 2000}}, BlockSize: 100, EnterRadius: 120, LeaveRadius: 150,
		MinViewRadius: 60, MaxLeaveRadius: 300, ViewRadiusStep: 30}
	manager, err := NewAOI(config)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ asked, want int64 }{
		{0, 120}, {-5, 60}, {10, 60}, {60, 60}, {89, 60}, {90, 90}, {119, 90}, {125, 120}, {269, 240}, {270, 270}, {1 << 40, 270},
	} {
		got, err := manager.config.normalizeView(ObserverView{Radius: c.asked})
		if err != nil || got.Radius != c.want {
			t.Errorf("radius %d → %+v, %v; want %d", c.asked, got, err, c.want)
		}
	}
	for _, level := range []int{-1, 1} {
		if _, err := manager.config.normalizeView(ObserverView{LOD: level}); !errors.Is(err, ErrObserverView) {
			t.Errorf("LOD %d accepted: %v", level, err)
		}
	}
	// 零值的范围只允许缺省视野。
	plain := interestFixture(t, AOIConfig{})
	if got, _ := plain.config.normalizeView(ObserverView{Radius: 5000}); got.Radius != 600 {
		t.Fatalf("an unconfigured range let the view grow to %d", got.Radius)
	}
}

// 启动期校验：块预算按 MaxLeaveRadius 算；视野范围必须包含缺省视野、EnterRadius 落在量化网格上；
// 每层分档递增、为正、不超过 MaxLeaveRadius；Bands 与 LODs 不能同时配置。
func TestAOIViewConfigIsCheckedAtStartup(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*AOIConfig)
		want   error
	}{
		{"widest leave radius over budget", func(c *AOIConfig) { c.MaxObserverBlocks = 49; c.MaxLeaveRadius = 400 }, ErrInterestBudget},
		{"default leave radius within the same budget", func(c *AOIConfig) { c.MaxObserverBlocks = 49; c.MaxLeaveRadius = 0; c.LODs = nil }, nil},
		{"min view radius above enter", func(c *AOIConfig) { c.MinViewRadius = 110 }, ErrInterestConfig},
		{"max leave radius below leave", func(c *AOIConfig) { c.MaxLeaveRadius = 120 }, ErrInterestConfig},
		{"enter radius off the grid", func(c *AOIConfig) { c.ViewRadiusStep = 30 }, ErrInterestConfig},
		{"negative step", func(c *AOIConfig) { c.ViewRadiusStep = -1 }, ErrInterestConfig},
		{"band beyond max leave radius", func(c *AOIConfig) { c.LODs = [][]int64{{50}, {100, 400}} }, ErrInterestConfig},
		{"band not ascending", func(c *AOIConfig) { c.LODs = [][]int64{{50}, {200, 100}} }, ErrInterestConfig},
		{"Bands beyond max leave radius", func(c *AOIConfig) { c.LODs = nil; c.Bands = []int64{400} }, ErrInterestConfig},
		{"Bands and LODs together", func(c *AOIConfig) { c.Bands = []int64{50} }, ErrInterestConfig},
		{"an empty LOD level is one band", func(c *AOIConfig) { c.LODs = [][]int64{{}, {100}} }, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			config := viewConfig()
			c.mutate(&config)
			_, err := NewAOI(config)
			if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
				t.Fatalf("NewAOI = %v, want %v", err, c.want)
			}
			if _, clusterErr := NewAOICluster(config); (clusterErr == nil) != (err == nil) {
				t.Fatalf("cluster and AOI disagree: %v vs %v", clusterErr, err)
			}
		})
	}
}

// 观察者自身实体换了（同一玩家改控另一个实体）：旧的自身重新可见、新的自身退出可见集。
func TestAOIObserverSelfChangeReevaluates(t *testing.T) {
	manager := viewFixture(t)
	for _, id := range []int64{21, 22} {
		if err := manager.AddSubject(id, spatial.Point{X: 1000 + id, Y: 1000}); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.AddObserver(1, 21, spatial.Point{X: 1000, Y: 1000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{{Observer: 1, Subject: 22, Kind: InterestEnter, Band: 0}})
	if err := manager.AddObserver(1, 22, spatial.Point{X: 1000, Y: 1000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, manager.Flush(), []InterestEvent{
		{Observer: 1, Subject: 21, Kind: InterestEnter, Band: 0},
		{Observer: 1, Subject: 22, Kind: InterestLeave, Band: -1},
	})
}

// 区域边界镜像按观察者自己的离开半径：视野变大后镜像进邻区、看见缝对面的目标，变小后镜像撤回。
func TestClusterMirrorFollowsObserverView(t *testing.T) {
	config := viewConfig()
	config.Bounds = spatial.Rect{}
	cluster, err := NewAOICluster(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddArea(1, spatial.Rect{Max: spatial.Point{X: 1000, Y: 2000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddArea(2, spatial.Rect{Min: spatial.Point{X: 1000}, Max: spatial.Point{X: 2000, Y: 2000}}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddSubject(50, spatial.Point{X: 1040, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	if err := cluster.AddObserver(1, 0, spatial.Point{X: 800, Y: 1000}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if _, mirrored := cluster.areas[2].manager.observers[1]; mirrored || len(cluster.Flush()) != 0 {
		t.Fatal("a default view 200 away from the seam is mirrored or sees across it")
	}
	if view, err := cluster.SetObserverView(1, ObserverView{Radius: 290}); err != nil || view.Radius != 250 {
		t.Fatalf("view=%+v err=%v (290 rounds down to 250)", view, err)
	}
	if _, mirrored := cluster.areas[2].manager.observers[1]; !mirrored {
		t.Fatal("the widened view was not mirrored into the neighbor")
	}
	requireEvents(t, cluster.Flush(), []InterestEvent{{Observer: 1, Subject: 50, Kind: InterestEnter, Band: 1}})
	if _, err := cluster.SetObserverView(1, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	if _, mirrored := cluster.areas[2].manager.observers[1]; mirrored {
		t.Fatal("the narrowed view kept its mirror")
	}
	requireEvents(t, cluster.Flush(), []InterestEvent{{Observer: 1, Subject: 50, Kind: InterestLeave, Band: -1}})
	if err := cluster.MoveObserver(1, spatial.Point{X: 960, Y: 1000}); err != nil {
		t.Fatal(err)
	}
	requireEvents(t, cluster.Flush(), []InterestEvent{{Observer: 1, Subject: 50, Kind: InterestEnter, Band: 1}})
}

// 额外覆盖块同样按 self 排除：玩家 7 的自身实体是 70；实体 7 只是数值等于玩家 ID 的另一个单位，经覆盖块照常可见。
func TestAOICoverageExcludesSelfNotObserverID(t *testing.T) {
	manager := viewFixture(t)
	far := spatial.Point{X: 1900, Y: 1900}
	for _, id := range []int64{7, 70} {
		if err := manager.AddSubject(id, far); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.AddObserver(7, 70, spatial.Point{X: 500, Y: 500}, ObserverView{}); err != nil {
		t.Fatal(err)
	}
	near := []int64{manager.BlockAt(spatial.Point{X: 520, Y: 500})}
	for _, id := range []int64{7, 70} {
		if err := manager.SetObservedBlocks(id, near); err != nil {
			t.Fatal(err)
		}
	}
	requireEvents(t, manager.FlushBlocks(), []InterestEvent{{Observer: 7, Subject: 7, Kind: InterestEnter}})
}
