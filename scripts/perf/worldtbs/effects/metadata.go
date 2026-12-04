//go:build worldtbsperf

package main

import (
	"fmt"
	"runtime/metrics"

	"github.com/tjbdwanghaibo/roost-core/gameplay/worldtbs"
)

type byteRange struct {
	Owners      int `json:"owners"`
	Total       int `json:"total"`
	MinPerOwner int `json:"min_per_owner"`
	MaxPerOwner int `json:"max_per_owner"`
}
type stateRecipe struct {
	PerMainOwner        int    `json:"per_main_owner"`
	ShieldPerMainOwner  int    `json:"shield_per_main_owner"`
	DOTPerMainOwner     int    `json:"dot_per_main_owner"`
	SilencePerMainOwner int    `json:"silence_per_main_owner"`
	TotalMainStates     int    `json:"total_main_states"`
	FarStates           int    `json:"far_states"`
	Description         string `json:"description"`
}
type fixtureMetadata struct {
	MainEffectsStateBytes  byteRange   `json:"main_effects_state_bytes"`
	WorldEffectsStateBytes byteRange   `json:"world_effects_state_bytes"`
	InitialStates          stateRecipe `json:"initial_states"`
	MainFrontCount         int         `json:"main_front_count"`
	FarFrontCount          int         `json:"far_front_count"`
	FrontCountMethod       string      `json:"front_count_method"`
	MainRoots              int         `json:"main_roots"`
	MainChains             int         `json:"main_chains"`
	ChainRateBP            int64       `json:"chain_rate_bp"`
}

func effectsBytes(units []worldtbs.Unit) byteRange {
	out := byteRange{Owners: len(units)}
	for i, u := range units {
		n := len(u.EffectsState)
		out.Total += n
		if i == 0 || n < out.MinPerOwner {
			out.MinPerOwner = n
		}
		if n > out.MaxPerOwner {
			out.MaxPerOwner = n
		}
	}
	return out
}

// planFrontCount reconstructs the public plan's dependency connectivity outside
// hot scopes; persisted DOT source metadata does not imply a source write.
// Trace-enabled tests verify this against actual SealEffects calls, not shape
// names. There is no stats traversal or additional clock in normal settlement.
func planFrontCount(p worldtbs.Plan) int {
	parent := make(map[worldtbs.UnitID]worldtbs.UnitID, len(p.Members))
	for _, m := range p.Members {
		parent[m.ID] = m.ID
	}
	var root func(worldtbs.UnitID) worldtbs.UnitID
	root = func(id worldtbs.UnitID) worldtbs.UnitID {
		if parent[id] != id {
			parent[id] = root(parent[id])
		}
		return parent[id]
	}
	join := func(a, b worldtbs.UnitID) {
		a, b = root(a), root(b)
		if a != b {
			parent[b] = a
		}
	}
	orders := make(map[uint64]worldtbs.Order, len(p.Orders))
	for _, o := range p.Orders {
		join(o.Source, o.Target)
		orders[o.Line] = o
	}
	for _, s := range p.Statuses {
		join(s.Source, s.Target)
	}
	for _, chain := range p.Chains {
		for _, id := range chain.Targets {
			join(orders[chain.Line].Source, id)
		}
	}
	count := 0
	for _, m := range p.Members {
		if root(m.ID) == m.ID {
			count++
		}
	}
	return count
}
func metadata(f fixture, c config) fixtureMetadata {
	out := fixtureMetadata{
		MainEffectsStateBytes: effectsBytes(f.Units[:c.Units]), WorldEffectsStateBytes: effectsBytes(f.Units),
		MainFrontCount: planFrontCount(f.Main), MainRoots: len(f.Main.Orders), MainChains: len(f.Main.Chains),
		FrontCountMethod: "connected components of frozen members/orders/statuses/chains, computed outside timing; trace validates total actual SealEffects calls",
		InitialStates:    stateRecipe{PerMainOwner: c.States, ShieldPerMainOwner: (c.States + 2) / 3, DOTPerMainOwner: (c.States + 1) / 3, SilencePerMainOwner: c.States / 3, TotalMainStates: c.Units * c.States, Description: "independent shield8/true-DOT7/silence0 repeating, duration1024; created by public-engine block bootstrap; far pair has zero states; no new close-status intents in measured plans"},
	}
	if f.Far != nil {
		out.FarFrontCount = planFrontCount(*f.Far)
	}
	if c.ChainHops != 0 {
		out.ChainRateBP = 10000
	}
	return out
}
func checkStages(s *stageReport, meta fixtureMetadata, c config) error {
	if s == nil {
		return nil
	}
	fronts, plans, owners := uint64(0), uint64(0), uint64(0)
	if c.Scenario != "far" {
		fronts += uint64(meta.MainFrontCount)
		plans++
		owners += uint64(c.Units)
	}
	if c.Scenario != "solo" {
		fronts += uint64(meta.FarFrontCount)
		plans++
		owners += 2
	}
	if s.Begin.Count != plans || s.SealEffects.Count != fronts || s.Commit.Count != owners {
		return fmt.Errorf("effects: stage counts disagree with fresh-plan fronts/owners: begin=%d/%d seal=%d/%d commit=%d/%d", s.Begin.Count, plans, s.SealEffects.Count, fronts, s.Commit.Count, owners)
	}
	return nil
}

type heapBoundary struct {
	Bytes  uint64 `json:"bytes"`
	Metric string `json:"metric"`
	Scope  string `json:"scope"`
}

func endHeapBoundary() (*heapBoundary, error) {
	samples := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(samples)
	if samples[0].Value.Kind() != metrics.KindUint64 {
		return nil, fmt.Errorf("effects: end heap metric unavailable")
	}
	return &heapBoundary{Bytes: samples[0].Value.Uint64(), Metric: samples[0].Name, Scope: "one end-of-run boundary after engine Close, without forced GC; heap objects including garbage not yet freed; NOT RSS, NOT true peak, NOT exact retained live heap"}, nil
}
