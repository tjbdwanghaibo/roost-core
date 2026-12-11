// Package navasset 加载 roost.navmesh v1 静态地面导航资产。Mesh 构建后只读，
// 可供并发查询；不依赖 Unity、房间循环或全局注册表。几何/寻路契约见本目录 README。
package navasset

import "errors"

// Vec3 is a world-space point in metres, Y up.
type Vec3 struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

// Portal is a directed native link. Left and Right are preserved as exported.
type Portal struct {
	From  int  `json:"from"`
	To    int  `json:"to"`
	Left  Vec3 `json:"left"`
	Right Vec3 `json:"right"`
}

// RouteResult owns all its slices. Waypoints follow the corridor, not a funnel.
type RouteResult struct {
	Corridor  []int    `json:"corridor"`
	Portals   []Portal `json:"portals"`
	Waypoints []Vec3   `json:"waypoints"`
}

// Info is a value-only snapshot; counts include each direction separately.
type Info struct {
	Format       string  `json:"format"`
	Version      int     `json:"version"`
	Units        string  `json:"units"`
	Up           string  `json:"up"`
	AgentTypeID  int     `json:"agentTypeId"`
	UnityVersion string  `json:"unityVersion"`
	AgentRadius  float64 `json:"agentRadius"`
	AgentHeight  float64 `json:"agentHeight"`
	Areas        int     `json:"areas"`
	Polygons     int     `json:"polygons"`
	Portals      int     `json:"portals"`
}

var (
	ErrInvalidQuery = errors.New("navasset: invalid query")
	ErrOutsideMesh  = errors.New("navasset: point outside mesh or height tolerance")
	ErrAmbiguous    = errors.New("navasset: equidistant surfaces at different heights")
	ErrNoPath       = errors.New("navasset: no directed path")
)

type polygon struct {
	id, area int
	island   int // weak component; its identity is internal, never used to infer edges
	v        []Vec3
	center   Vec3
	box      bounds
	ccw      float64
	planar   bool
	cost     float64
	out      []link
}

type link struct {
	portal      Portal
	to          int  // dense private index, never a file ID
	exit, enter Vec3 // midpoint on the actual source/target edges
	weight      float64
	clipWalk    bool // exported aperture differs from the finite polygon boundaries
}

// Mesh is immutable after Load. Its zero value has no navigable surface.
type Mesh struct {
	info    Info
	polys   []polygon
	minCost float64
	order   []int
	tree    []bvhNode
}

func (m *Mesh) Info() Info { return m.info }
