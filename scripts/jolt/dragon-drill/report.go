package main

import (
	"math"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

type identity struct {
	Name        string             `json:"clip"`
	Source      string             `json:"sourceSHA256"`
	Package     string             `json:"packageSHA256"`
	Scene       string             `json:"sceneSHA256"`
	BakedHz     int                `json:"bakedHz"`
	ChainParts  []battleasset.Part `json:"chainPartsRootFirst"`
	Duration    float64            `json:"durationS"`
	Active      [2]float64         `json:"activeS"`
	StepNs      int64              `json:"tickIntervalNs"`
	StepS       float64            `json:"tickIntervalS"`
	NativeStepS float64            `json:"nativeFloat32StepS"`
	Expected    int                `json:"expectedPhysicsSteps"`
	LastPhysics [2]float64         `json:"lastPhysicsIntervalS"`
	LastClip    [2]float64         `json:"lastSampleIntervalS"`
}

type closest struct {
	Part string  `json:"part"`
	Time float64 `json:"timeS"`
	Gap  float64 `json:"surfaceGapM"`
}
type playerResult struct {
	ID      uint64   `json:"id"`
	Count   int      `json:"hitCount"`
	First   *float64 `json:"firstHitS"`
	Closest *closest `json:"closestActiveApproach,omitempty"`
}
type worldResult struct {
	Instance         dungeon.Ref    `json:"instance"`
	Steps            int            `json:"physicsSteps"`
	Frames           int            `json:"framesIncludingInitial"`
	Players          []playerResult `json:"players"`
	ContactTicks     int            `json:"dynamicPillarContactTicks"`
	FirstContact     *int           `json:"firstContactTick"`
	MaxForce         float64        `json:"maxCommandedForceN"`
	RMSDynamicError  float64        `json:"rmsDynamicCenterTrackingErrorM"`
	PeakDynamicError float64        `json:"peakDynamicCenterTrackingErrorM"`
}
type blocking struct {
	Tick            int     `json:"tick"`
	Part            string  `json:"part"`
	Open            v3      `json:"openCenterM"`
	Pillar          v3      `json:"pillarCenterM"`
	Separation      float64 `json:"centerSeparationM"`
	OpenClearance   float64 `json:"openSphereVsImaginaryPillarGapM"`
	PillarClearance float64 `json:"pillarSphereVsRealPillarGapM"`
	Saved           float64 `json:"clearanceGainM"`
}
type checks struct {
	Independent bool `json:"distinctLiveInstances"`
	Frames      bool `json:"completeFramesBoth"`
	Unique      bool `json:"atMostOneHitPerPlayerEachStrike"`
	OpenHit     bool `json:"protectedHitInOpen"`
	PillarMiss  bool `json:"protectedUnhitInPillar"`
	Other       bool `json:"anotherPlayerHitInPillar"`
	Contact     bool `json:"nativeDynamicPillarContact"`
	Blocked     bool `json:"measuredObstructionByProtectedHitTick"`
}
type report struct {
	Pass     bool         `json:"pass"`
	Error    string       `json:"error,omitempty"`
	Identity *identity    `json:"input,omitempty"`
	Fixture  *scene       `json:"fixture,omitempty"`
	Open     *worldResult `json:"open,omitempty"`
	Pillar   *worldResult `json:"pillar,omitempty"`
	Witness  *blocking    `json:"strongestContactByOpenProtectedHitTick"`
	Checks   *checks      `json:"checks,omitempty"`
}

func (d *setup) identity(sceneHash string) identity {
	x, y := d.clip.Window()
	dt := d.config.TickInterval.Seconds()
	end := float64(d.ticks) * dt
	last := float64(d.ticks-1) * dt
	parts := make([]battleasset.Part, len(d.links))
	for i, l := range d.links {
		parts[i] = l.part
	}
	return identity{
		Name: d.clip.Name(), Source: d.clip.SourceHash(), Package: d.clip.PackageHash(), Scene: sceneHash,
		BakedHz: d.clip.Rate(), ChainParts: parts, Duration: d.clip.Duration(), Active: [2]float64{x, y},
		StepNs: d.config.TickInterval.Nanoseconds(), StepS: dt, NativeStepS: float64(float32(dt)), Expected: d.ticks,
		LastPhysics: [2]float64{last, end}, LastClip: [2]float64{last, math.Min(end, d.clip.Duration())},
	}
}

// 只对原生报告接触的动态节取证。同 tick 的无柱场球心若侵入假想柱，而实柱场改善了间距，才是挡住而非任意方向的位置漂移。
func measure(d *setup, tick int, open, pillar worldSample, best *blocking) *blocking {
	for i, l := range d.links[1:] {
		if !pillar.InContact[i] {
			continue
		}
		a, b := open.Centers[i+1], pillar.Centers[i+1]
		ac, bc := clearance(a, l.part.Radius, d.Pillar), clearance(b, l.part.Radius, d.Pillar)
		if ac < 0 && (best == nil || bc-ac > best.Saved) {
			best = &blocking{tick, l.part.ID, a, b, norm(sub(a, b)), ac, bc, bc - ac}
		}
	}
	return best
}

// 1 mm 是宿主要求能分辨的最小挡柱位置证据，不是物理公差或对龙资产的大小假定。
const minBlockedMetres = 0.001

func (r *report) evaluate(d *setup) {
	a, b := r.Open, r.Pillar
	k := &checks{
		Independent: a.Instance.Generation != 0 && b.Instance.Generation != 0 && a.Instance.Generation != b.Instance.Generation,
		Frames:      a.Steps == d.ticks && b.Steps == d.ticks && a.Frames == d.ticks+1 && b.Frames == d.ticks+1,
		Unique:      true, Contact: b.ContactTicks > 0, Blocked: r.Witness != nil && r.Witness.Saved >= minBlockedMetres,
	}
	for i, p := range a.Players {
		q := b.Players[i]
		k.Unique = k.Unique && p.Count <= 1 && q.Count <= 1
		if p.ID == uint64(d.Protected) {
			k.OpenHit = p.Count == 1
			k.PillarMiss = q.Count == 0
		} else if q.Count == 1 {
			k.Other = true
		}
	}
	r.Checks = k
	r.Pass = k.Independent && k.Frames && k.Unique && k.OpenHit && k.PillarMiss && k.Other && k.Contact && k.Blocked
}

// 仅供 diagnostics 给布置探针的人看。真正的命中只可来自 Strike.Step 返回值。
func nearest(t0, t1, lo, hi float64, motion battleasset.SphereMotion, p probe, part string) *closest {
	left, right := math.Max(t0, lo), math.Min(t1, hi)
	if right < left || left >= hi {
		return nil
	}
	d := sub(motion.To, motion.From)
	u := (left - t0) / (t1 - t0)
	v := (right - t0) / (t1 - t0)
	if n := dot(d, d); n > 0 {
		u = math.Max(u, math.Min(v, dot(sub(*p.Center, motion.From), d)/n))
	}
	return &closest{part, t0 + (t1-t0)*u, norm(sub(add(motion.From, scale(d, u)), *p.Center)) - p.Radius - motion.Radius}
}
