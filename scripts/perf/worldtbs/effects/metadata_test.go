//go:build worldtbsperf

package main

import (
	"testing"
)

func TestActualFrontCountsByShape(t *testing.T) {
	for _, shape := range []string{"ring", "pairs", "star"} {
		t.Run(shape, func(t *testing.T) {
			c := testConfig()
			c.Shape = shape
			c.States = 16
			c.TraceStages = true
			c.Samples = 1
			c.Warmup = 0
			r, err := execute(c)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if shape == "pairs" {
				want = c.Units / 2
			}
			if r.Fixture.MainFrontCount != want || r.Samples[0].Stages.SealEffects.Count != uint64(want) {
				t.Fatalf("front metadata/real seals mismatch: %+v", r.Fixture)
			}
			if r.Fixture.InitialStates.ShieldPerMainOwner != 6 || r.Fixture.InitialStates.DOTPerMainOwner != 5 || r.Fixture.InitialStates.SilencePerMainOwner != 5 || r.Fixture.InitialStates.TotalMainStates != c.Units*16 {
				t.Fatal("wrong state recipe")
			}
			b := r.Fixture.MainEffectsStateBytes
			if b.Owners != c.Units || b.MinPerOwner <= 0 || b.MaxPerOwner < b.MinPerOwner || b.Total < b.MinPerOwner*b.Owners || b.Total > b.MaxPerOwner*b.Owners {
				t.Fatalf("bad state byte range: %+v", b)
			}
			if r.EndHeapObjects == nil || r.EndHeapObjects.Metric != "/memory/classes/heap/objects:bytes" || r.EndHeapObjects.Scope == "" {
				t.Fatal("missing labeled boundary sample")
			}
		})
	}
}

func TestTraceCountsBothPlans(t *testing.T) {
	for _, scenario := range []string{"mixed", "after", "far"} {
		c := testConfig()
		c.Scenario = scenario
		c.TraceStages = true
		c.Samples = 1
		c.Warmup = 0
		r, err := execute(c)
		if err != nil {
			t.Fatal(err)
		}
		want := uint64(3)
		if scenario == "far" {
			want = 1
		}
		if r.Samples[0].Stages.SealEffects.Count != want || r.Fixture.MainFrontCount != 2 || r.Fixture.FarFrontCount != 1 {
			t.Fatal("scenario front count mismatch")
		}
	}
}
