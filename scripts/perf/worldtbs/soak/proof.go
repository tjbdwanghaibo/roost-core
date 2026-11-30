//go:build worldtbsperf

package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"slices"

	w "github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

// farCheck 在计时和逐条核验之后运行：把本窗的全部输入和每个 Wait 调用方拿到的完整有序
// 回执各求一个摘要，写到 stderr。只规范独立清单之间的先后，不改每份回执内部的顺序。
// 不同构图、不同 worker 数下摘要必须相同。
func farCheck(b batch, receipts []receipt) {
	plans := make([]w.Plan, 0, len(receipts))
	farPlans := []w.Plan{}
	farSeeds := []w.Unit{}
	for _, p := range b.rounds {
		if p.front.ID != "" {
			plans = append(plans, p.front)
		}
		plans = append(plans, p.far)
		farPlans = append(farPlans, p.far)
	}
	ids := map[w.UnitID]bool{}
	for _, m := range b.rounds[0].far.Members {
		ids[m.ID] = true
	}
	for _, u := range b.seeds {
		if ids[u.ID] {
			farSeeds = append(farSeeds, u)
		}
	}
	type input struct {
		Seeds []w.Unit
		Plans []w.Plan
	}
	payload := input{b.seeds, plans}
	farInput := input{farSeeds, farPlans}
	slices.SortFunc(receipts, func(a, b receipt) int { return cmp.Compare(a.Plan.ID, b.Plan.ID) })
	farRows := make([]receipt, 0, len(farPlans))
	for _, r := range receipts {
		if len(r.Plan.ID) >= 4 && r.Plan.ID[:4] == "far-" {
			farRows = append(farRows, r)
		}
	}
	if len(receipts) != len(plans) || len(farRows) != len(farPlans) {
		panic("receipt count")
	}
	hash := func(v any) string { return fmt.Sprintf("%x", sha256.Sum256(must(json.Marshal(v)))) }
	proof := map[string]any{"input": hash(payload), "far_input": hash(farInput), "receipts": hash(receipts), "far_receipts": hash(farRows), "plans": len(plans)}
	fmt.Fprintln(os.Stderr, string(must(json.Marshal(proof))))
}
