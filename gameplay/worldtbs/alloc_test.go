//go:build !race

package worldtbs

import (
	"runtime"
	"testing"
)

// cityRoundAlloc 返回单城 128 人一轮 Submit + Wait 的平均堆分配（字节、对象数）。
// 引擎和账本跨轮存活；前 8 轮不计。TotalAlloc 是累计值，不受 GC 何时运行影响。
func cityRoundAlloc(t *testing.T, cfg Config) (bytes, objects uint64) {
	t.Helper()
	const warm, rounds = 8, 48
	seeds, plans := benchInputs("city", warm+rounds)
	s, err := NewMemoryStore(seeds)
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewEngine(cfg, s)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var before, after runtime.MemStats
	for i, p := range plans {
		if i == warm {
			runtime.ReadMemStats(&before)
		}
		benchWait(t, benchSubmit(t, e, p.main))
	}
	runtime.ReadMemStats(&after)
	return (after.TotalAlloc - before.TotalAlloc) / rounds, (after.Mallocs - before.Mallocs) / rounds
}

// 每轮垃圾决定 GC 多久触发一次，进而决定紧随其后的请求有多大机会撞上标记阶段
// （见 docs/performance/world-tbs.md）。预算留约一成余量；超出说明提交路径上又多了
// 重复校验、重复复制或每单位的额外分配，应先确认必要再放宽。
func TestCityRoundAllocationBudget(t *testing.T) {
	for _, tc := range []struct {
		name           string
		direct         bool
		bytes, objects uint64
	}{
		{"default", false, 590_000, 3700},     // 实测约 543 KB、3430 个；去重校验和回执复制之前约 620 KB
		{"direct-siege", true, 480_000, 2400}, // 实测约 440 KB、2190 个
	} {
		cfg := Config{RuleID: DefaultRuleID, ZoneWorkers: 2, ComputeWorkers: 2, MaxActive: 2, MaxAttempts: 1, DirectSiegeCommit: tc.direct}
		b, n := cityRoundAlloc(t, cfg)
		t.Logf("%s: %d bytes and %d objects per round", tc.name, b, n)
		if b > tc.bytes || n > tc.objects {
			t.Errorf("%s: %d bytes / %d objects per round, budget %d / %d", tc.name, b, n, tc.bytes, tc.objects)
		}
	}
}
