// Package mmofight 是单房间、单权威、固定站位的 TCP 团战验收夹具。没有 Gate、持久化或生产容量假设。
package mmofight

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/gameplay/skill"
	"github.com/tjbdwanghaibo/roost-core/infra/base/spatial"
)

const initialHP = 2000
const observerSeat = 7

type seat struct {
	id   int
	team string
	x    int64
}

// 5 在近战玩家视野内但在两名红方施法者的攻击圈外；6 远离战场；7 只有蓝方观战权，没有战斗实体。
var seats = []seat{{1, "red", 0}, {2, "red", 2}, {3, "blue", 3}, {4, "blue", 5}, {5, "blue", 9}, {6, "red", 40}, {7, "spectator", -6}}

const wave = `{
 "schema":"roost.skill/v2","id":"skill.wave.vs.ENEMY","name":"Wave","description":"Strike nearby enemies.",
 "activation":{"type":"active","policy":{"mode":"tap"}},"input_schema":{"type":"none"},
 "cooldown_ticks":0,"costs":[],"memory":{},"initial_phase":"cast",
 "phases":[{"id":"cast","timeout_ticks":0,"on":{"enter":{"flow":"sequence","steps":[
   {"flow":"select","select":{"from":"$caster","kind":"entity","shape":{"type":"circle","radius":5},
    "filters":[{"type":"alive"},{"type":"has_gameplay_tag","tag":"faction.ENEMY"}],
    "order":{"by":"stable_id","direction":"asc"},"limit":8},
    "consume":{"mode":"each","as":"enemy","do":{"flow":"effect","effect":{
      "type":"damage","target":"$local.enemy","amount":1,"damage_type":"true"}}}},
   {"flow":"finish"}]}}}]}`

type unitHP struct {
	ID int   `json:"id"`
	HP int64 `json:"hp"`
}
type fight struct {
	host    *skill.MemoryHost
	runtime *skill.Runtime
	program map[string]*skill.Program
	aoi     *spatial.BlockIndex
	tick    skill.Tick
}

func newFight() (*fight, error) {
	env := skill.DefaultCompileEnvironment()
	env.Revision = "mmofight-1"
	env.Gameplay.Tags.Revision = "mmofight-factions-1"
	tags := map[string]skill.GameplayTagHandle{"red": 4, "blue": 5}
	for _, team := range []string{"red", "blue"} {
		env.Gameplay.Tags.Entries = append(env.Gameplay.Tags.Entries, skill.GameplayTagCatalogEntry{Handle: tags[team], Key: "faction." + team, Classes: skill.GameplayTagTargetQueryable})
	}
	env.Digest = skill.AuthorityDigest(env)
	host := skill.NewMemoryHost(skill.AuthorityIdentity{Revision: env.Revision, Digest: env.Digest})
	host.ConfigureGameplayCatalog(env.Gameplay)
	aoi, err := spatial.NewBlockIndex(spatial.Rect{Min: spatial.Point{X: -64, Y: -64}, Max: spatial.Point{X: 64, Y: 64}}, 10)
	if err != nil {
		return nil, err
	}
	f := &fight{host: host, runtime: skill.NewRuntime(host, skill.RuntimeOptions{}), aoi: aoi, program: map[string]*skill.Program{}}
	for _, pair := range [][2]string{{"red", "blue"}, {"blue", "red"}} {
		def, err := skill.Parse([]byte(strings.ReplaceAll(wave, "ENEMY", pair[1])))
		if err != nil {
			return nil, err
		}
		p, diag := skill.Compile(def, env)
		if p == nil {
			return nil, fmt.Errorf("compile %s: %v", pair[0], diag)
		}
		f.program[pair[0]] = p
	}
	for _, s := range seats {
		if s.id != observerSeat {
			if !aoi.Add(int64(s.id), spatial.Point{X: s.x}) {
				return nil, fmt.Errorf("bad spatial subject %d", s.id)
			}
			host.UpsertEntity(skill.MemoryEntity{ID: skill.EntityID(s.id), Alive: true, Position: skill.Position{X: s.x}, Health: initialHP, MaxHealth: initialHP, GameplayTags: map[skill.GameplayTagHandle]bool{tags[s.team]: true}})
		}
	}
	return f, nil
}

func (f *fight) health() []unitHP {
	var result []unitHP
	for _, s := range seats {
		if s.id != observerSeat {
			result = append(result, unitHP{s.id, f.host.HealthForTest(skill.EntityID(s.id))})
		}
	}
	return result
}

// 权威先施法并读回实际扣血，不按客户端提供的目标或预期名单广播。本夹具实体少，可全表做差。
func (f *fight) cast(caster int) ([]unitHP, error) {
	before := f.health()
	f.tick++
	if err := f.runtime.Advance(f.tick); err != nil {
		return nil, err
	}
	if _, err := f.runtime.Activate(f.program[seats[caster-1].team], skill.CastInput{Caster: skill.EntityID(caster)}); err != nil {
		return nil, err
	}
	var changed []unitHP
	for i, u := range f.health() {
		if u.HP != before[i].HP {
			changed = append(changed, u)
		}
	}
	return changed, nil
}

// 同一 AOI + 观战阵营白名单同时裁剪增量和重连快照；不能用命中集合当接收者集合。
func (f *fight) project(viewer int, units []unitHP) []unitHP {
	center := spatial.Point{X: seats[viewer-1].x}
	const radius = 10
	// QueryRect 使用半开边界，+1 保留距离恰等于半径的候选。
	nearby := f.aoi.QueryRect(spatial.Rect{Min: spatial.Point{X: center.X - radius, Y: -radius}, Max: spatial.Point{X: center.X + radius + 1, Y: radius + 1}})
	result := []unitHP{}
	for _, u := range units {
		if viewer == observerSeat && seats[u.ID-1].team != "blue" {
			continue
		}
		if slices.Contains(nearby, int64(u.ID)) && spatial.WithinDistance(center, spatial.Point{X: seats[u.ID-1].x}, radius) {
			result = append(result, u)
		}
	}
	return result
}
