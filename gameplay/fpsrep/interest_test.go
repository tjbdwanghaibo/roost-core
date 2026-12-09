package fpsrep

import (
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

// 四席相隔数百米；只有 owner 明确授予的方向能跨越视距。三种 AOI 的集合在每一拍都应完全相同。
func TestDistantCombatInterestIsAnOwnerDirectedUnion(t *testing.T) {
	a, b := fpsarena.Pair{A: 1, B: 2}, fpsarena.Pair{A: 2, B: 1}
	s := fpsarena.Snapshot{Epoch: 42, Entities: []fpsarena.Entity{entity(1, -800), entity(2, 0), entity(3, 900), entity(4, 1800)}}
	var es [3][4]Encoder
	var ds [3][4]Decoder
	for stage, grants := range [][]fpsarena.Pair{nil, {a, a}, {a}, {a, b}, {b}, nil} {
		s.Tick = uint64(2 * stage)
		s.Hot = grants
		s.Entities[0].Pos.Z = float64(stage) * 0.27543
		s.Entities[1].HP = int16(98 - stage)
		i := index(t, s)
		for k, m := range []Mode{AOIFull, AOIDelta, TieredDelta} {
			for n := range s.Entities {
				seat := s.Entities[n].ID
				d := &ds[k][n]
				apply(t, d, encode(t, &es[k][n], i, seat, m))
				for _, want := range s.Entities {
					visible := seat == want.ID
					for _, p := range grants {
						visible = visible || (p.A == seat && p.B == want.ID)
					}
					got, ok := d.Objects[want.ID]
					if ok != visible {
						t.Fatalf("%s stage %d seat %d: id %d visible %v", m, stage, seat, want.ID, ok)
					}
					if ok && (got.SourceTick != s.Tick || got.Tier != TierHot || !closeToWire(got.Entity, want)) {
						t.Fatalf("distant hot sample not current: %s stage %d from %d to %d", m, stage, seat, want.ID)
					}
				}
			}
		}
	}
}

// 交战订阅不能凭空获取空间滞回；已进入过 100 m 的正常空间视角则不受授权撤销影响。
func TestRevocationPreservesOnlyIndependentSpatialMembership(t *testing.T) {
	for _, m := range []Mode{AOIFull, AOIDelta, TieredDelta} {
		t.Run(string(m), func(t *testing.T) {
			s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, 0), entity(2, 105)}}
			var e Encoder
			var d Decoder
			for j, c := range []struct {
				x              float64
				grant, visible bool
			}{{105, true, true}, {105, false, false}, {120, true, true}, {100, true, true}, {105, false, true}, {110.00001, false, false}} {
				s.Tick = uint64(j * 2)
				s.Entities[1].Pos.X = c.x
				s.Hot = nil
				if c.grant {
					s.Hot = []fpsarena.Pair{{A: 1, B: 2}}
				}
				apply(t, &d, encode(t, &e, index(t, s), 1, m))
				got, ok := d.Objects[2]
				if ok != c.visible {
					t.Fatalf("stage %d: visible=%v", j, ok)
				}
				if ok && m == TieredDelta {
					tier := TierCold
					if c.grant {
						tier = TierHot
					}
					if got.Tier != tier || got.SourceTick != s.Tick {
						t.Fatalf("stage %d tier/clock = %d/%d", j, got.Tier, got.SourceTick)
					}
				}
			}
		})
	}
}

func TestCombatSubscriptionCapsDeduplicateBeforePerSeatLimit(t *testing.T) {
	s := fpsarena.Snapshot{Entities: []fpsarena.Entity{entity(1, 0)}}
	for n := range maxHotPerSeat {
		id := uint64(n + 2)
		s.Entities = append(s.Entities, entity(id, 200))
		s.Hot = append(s.Hot, fpsarena.Pair{A: 1, B: id}, fpsarena.Pair{A: 1, B: id})
	}
	s.Hot = append(s.Hot, fpsarena.Pair{A: 1, B: 0}, fpsarena.Pair{A: 0, B: 1})
	i := index(t, s)
	if len(i.hot) != 1 || len(i.hot[1]) != maxHotPerSeat {
		t.Fatal("subscriptions duplicated or invalid endpoints retained")
	}
	const extra = maxHotPerSeat + 2
	s.Entities = append(s.Entities, entity(extra, 300))
	s.Hot = append(s.Hot, fpsarena.Pair{A: 1, B: extra})
	if _, err := Build(s); err == nil {
		t.Fatal("accepted excessive unique per-seat grants")
	}
}
