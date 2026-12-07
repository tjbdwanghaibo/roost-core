package battleasset

import (
	"errors"
	"math"
	"sort"
)

// SphereMotion 表示同一物理子步首尾两个实测球心（米），不是动画目标。角色代理也可以移动。
// 一次调用内以弦段近似两次物理采样之间的轨迹；高速旋转或反弹需增加物理子步，不宣称重建求解器内部的曲线。
type SphereMotion struct {
	From, To [3]float64
	Radius   float64
}
type Target struct {
	ID     uint64
	Motion SphereMotion
}
type Hit struct {
	ID   uint64
	Time float64
}

// Strike 是一次技能激活的去重账本，不在不同招式/副本之间共享。只从副本执行器使用。
type Strike struct {
	start, end float64
	seen       map[uint64]struct{}
}

func (c *Clip) NewStrike() *Strike {
	return &Strike{start: c.active[0], end: c.active[1], seen: make(map[uint64]struct{})}
}
func validMotion(s SphereMotion) bool {
	if !(s.Radius > 0 && s.Radius <= 10000) {
		return false
	}
	for i := range s.From {
		if !(math.Abs(s.From[i]) <= 1e6 && math.Abs(s.To[i]) <= 1e6) {
			return false
		}
	}
	return true
}

// Step 把本子步裁到技能有效窗 [start,end)，按相对运动求球/球首次交点。
// 同一玩家在一次攻击内最多命中一次。调用者负责按动作时间顺序提供连续子步。
func (s *Strike) Step(t0, t1 float64, parts []SphereMotion, targets []Target) ([]Hit, error) {
	if !(t0 >= 0 && t1 > t0 && !math.IsInf(t1, 0)) {
		return nil, errors.New("battleasset: invalid sweep interval")
	}
	for _, p := range parts {
		if !validMotion(p) {
			return nil, errors.New("battleasset: invalid attacking sphere")
		}
	}
	ids := make(map[uint64]bool, len(targets))
	for _, target := range targets {
		if target.ID == 0 || ids[target.ID] || !validMotion(target.Motion) {
			return nil, errors.New("battleasset: invalid or duplicate target")
		}
		ids[target.ID] = true
	}
	lo := (math.Max(t0, s.start) - t0) / (t1 - t0)
	hi := (math.Min(t1, s.end) - t0) / (t1 - t0)
	if lo > hi || t0 >= s.end || t1 < s.start {
		return nil, nil
	}
	var hits []Hit
	for _, target := range targets {
		if _, ok := s.seen[target.ID]; ok {
			continue
		}
		first := math.Inf(1)
		for _, p := range parts {
			u, ok := firstTouch(p, target.Motion, lo, hi)
			if ok && u < first {
				first = u
			}
		}
		if !math.IsInf(first, 1) {
			at := t0 + (t1-t0)*first
			if at < s.end {
				hits = append(hits, Hit{target.ID, at})
				s.seen[target.ID] = struct{}{}
			}
		}
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Time != hits[j].Time {
			return hits[i].Time < hits[j].Time
		}
		return hits[i].ID < hits[j].ID
	})
	return hits, nil
}
func firstTouch(p, q SphereMotion, lo, hi float64) (float64, bool) {
	var aa, bb, cc float64
	for i := range p.From {
		delta := (p.To[i] - p.From[i]) - (q.To[i] - q.From[i])
		origin := (p.From[i] - q.From[i]) + lo*delta
		aa += delta * delta
		bb += origin * delta
		cc += origin * origin
	}
	r := p.Radius + q.Radius
	cc -= r * r
	if cc <= 0 {
		return lo, true
	}
	if aa == 0 || bb >= 0 {
		return 0, false
	}
	disc := bb*bb - aa*cc
	if disc < 0 {
		return 0, false
	}
	u := lo + cc/(-bb+math.Sqrt(disc))
	return u, u <= hi
}
