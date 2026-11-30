package worldtbs

import (
	"crypto/sha256"
	"fmt"
	"testing"
)

// graphFingerprint 给冻结图一个规范摘要：从 roots 按 next 顺序广度遍历并编号，逐节点记录
// 所在区、派线目标区、快慢队列、是否收口、是否纯计算、入度和后继编号。摘要相同，即节点、
// 边、根顺序和后继顺序都相同，工作池看到的是同一张图。不启动任何 worker。
func graphFingerprint(t *testing.T, direct bool, p Plan, starts map[UnitID]Unit, published map[UnitID]bool) (string, int, []*dagNode) {
	t.Helper()
	p, err := NormalizePlan(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateRoster(p, starts); err != nil {
		t.Fatal(err)
	}
	e := &Engine{cfg: Config{DirectSiegeCommit: direct}}
	roots := e.buildGraph(&execution{plan: p}, starts, published)
	ids := make(map[*dagNode]int)
	var order []*dagNode
	see := func(n *dagNode) int {
		id, ok := ids[n]
		if !ok {
			id = len(order)
			ids[n] = id
			order = append(order, n)
		}
		return id
	}
	for _, n := range roots {
		see(n)
	}
	h := sha256.New()
	fmt.Fprintf(h, "roots=%d\n", len(roots))
	for i := 0; i < len(order); i++ {
		n := order[i]
		fmt.Fprintf(h, "%d z=%d to=%d fast=%t collect=%t cpu=%t wait=%d next=", i, n.zone, n.dispatchTo, n.fast, n.collect, n.task != nil, n.wait)
		for _, d := range n.next {
			fmt.Fprintf(h, "%d,", see(d))
		}
		fmt.Fprintln(h)
	}
	return fmt.Sprintf("%x", h.Sum(nil)), len(order), order
}

// 默认图钉死在引入 DirectSiegeCommit 之前的形状：开关关闭时调度不变。打开后的图钉死在
// 评审过的「显式前驱」形状：Siege 相出击方的提交直接等前相端点和每个目标城的主击。
func TestFrozenGraphFingerprints(t *testing.T) {
	type fixture struct {
		name           string
		plan           Plan
		starts         map[UnitID]Unit
		published      map[UnitID]bool
		nodes, direct  int
		sum, directSum string
	}
	var all []fixture
	// 单城 128 人：性能对照使用的形状。
	seeds, rounds := benchInputs("city", 1)
	starts := make(map[UnitID]Unit)
	for _, u := range seeds {
		starts[u.ID] = u
	}
	all = append(all, fixture{name: "city-128", plan: rounds[0].main, starts: starts, nodes: 644, direct: 388,
		sum:       "0e0c9c47de30d6d1c3d2ac11cdd3f29efb4c6b5471731a3ec12352a5b377e3b4",
		directSum: "bf89ae13e7a389fda38d7c55588dcf8ed4b20d1a0f6020c422db4c9bffead151"})
	// 前相交锋 + 一支部队攻两座城 + 两条线攻同一座城 + 跨区移交。
	p := Plan{ID: "frozen-graph-shape", Round: 1}
	starts = make(map[UnitID]Unit)
	add := func(id UnitID, z ZoneID, side int32, city bool, move ZoneID) {
		u := Unit{ID: id, Zone: z, Epoch: 1, HP: 500, Shield: 4, Power: 3, Counter: 1, Faction: side, Actions: 3, City: city}
		if city {
			u.Power, u.Counter, u.Actions = 0, 0, 0
		}
		starts[id] = u
		p.Members = append(p.Members, Member{ID: id, Zone: z, Epoch: 1, MoveTo: move})
	}
	add(1, 1, 1, false, 0)
	add(2, 2, 1, false, 7)
	add(3, 3, 2, false, 0)
	add(4, 4, 2, true, 0)
	add(5, 5, 2, true, 0)
	p.Orders = []Order{
		{Phase: Intercept, Line: 1, Slot: 1, Source: 1, Target: 3},
		{Phase: Clash, Line: 2, Slot: 1, Source: 3, Target: 1},
		{Phase: Siege, Line: 3, Slot: 2, Source: 1, Target: 4},
		{Phase: Siege, Line: 4, Slot: 3, Source: 1, Target: 5},
		{Phase: Siege, Line: 5, Slot: 1, Source: 2, Target: 4},
		{Phase: Siege, Line: 6, Slot: 2, Source: 2, Target: 4},
	}
	all = append(all, fixture{name: "prior-two-cities-handoff", plan: p, starts: starts, nodes: 34, direct: 30,
		sum:       "508afda6307a0cf9e4e11f6be2d91c97db7525cd95c3d9fb2e845874b7b67850",
		directSum: "bb5a67e10213ff20a9c7ff636cda6bc43b6150520881904beeef941adcbfe200"})
	// 同一清单的部分回执重放：已发布席位只校验，缺失席位等校验后再发布。
	all = append(all, fixture{name: "partial-replay", plan: p, starts: starts, published: map[UnitID]bool{2: true, 4: true}, nodes: 35, direct: 31,
		sum:       "b60f049a7df3cd462b038220e997b3c1899728961d9623040489505e495ef4a7",
		directSum: "ee67e53caeac28073315675a35a9d0de6eedfffab0d7ca44ea5f6ffbd1668c0d"})
	for _, f := range all {
		if sum, n, _ := graphFingerprint(t, false, f.plan, f.starts, f.published); sum != f.sum || n != f.nodes {
			t.Errorf("%s: default graph changed: %d nodes, %s", f.name, n, sum)
		}
		if sum, n, _ := graphFingerprint(t, true, f.plan, f.starts, f.published); sum != f.directSum || n != f.direct {
			t.Errorf("%s: direct siege graph changed: %d nodes, %s", f.name, n, sum)
		}
	}
}

// 只看冻结图，不靠线程时序：一支部队攻两座城，每座城的主击都必须能沿边抵达该部队的提交。
// 少等任何一座城，源席位就可能在那座城结算前提交。
func TestDirectSiegeCommitWaitsForEveryCity(t *testing.T) {
	for _, direct := range []bool{false, true} {
		p := Plan{ID: "siege-edges", Round: 1}
		starts := make(map[UnitID]Unit)
		for i := 1; i <= 3; i++ {
			u := Unit{ID: UnitID(i), Zone: ZoneID(i), Faction: 2, Epoch: 1, HP: 50, Actions: 2, City: i != 1}
			if i == 1 {
				u.Faction = 1
			}
			starts[u.ID] = u
			p.Members = append(p.Members, Member{ID: u.ID, Zone: u.Zone, Epoch: 1})
		}
		p.Orders = []Order{{Phase: Siege, Line: 1, Slot: 1, Source: 1, Target: 2}, {Phase: Siege, Line: 2, Slot: 2, Source: 1, Target: 3}}
		_, _, nodes := graphFingerprint(t, direct, p, starts, nil)
		reach := func(from *dagNode) map[*dagNode]bool {
			seen := make(map[*dagNode]bool)
			q := []*dagNode{from}
			for len(q) > 0 {
				n := q[0]
				q = q[1:]
				if !seen[n] {
					seen[n] = true
					q = append(q, n.next...)
				}
			}
			return seen
		}
		var commit *dagNode
		cpus := make(map[ZoneID]*dagNode)
		for _, n := range nodes {
			if n.task != nil {
				cpus[n.zone] = n
			}
			if n.zone == 1 && len(n.next) == 1 && n.next[0].collect {
				if commit != nil {
					t.Fatal("ambiguous source commit")
				}
				commit = n
			}
		}
		if commit == nil || len(cpus) != 2 {
			t.Fatalf("direct=%t: missing source commit or city compute", direct)
		}
		for _, zone := range []ZoneID{2, 3} {
			cpu := cpus[zone]
			if cpu == nil || len(cpu.next) != 1 {
				t.Fatalf("direct=%t: city %d has no primary fold", direct, zone)
			}
			if !reach(cpu.next[0])[commit] {
				t.Fatalf("direct=%t: city %d primary does not precede the source commit", direct, zone)
			}
		}
	}
}
