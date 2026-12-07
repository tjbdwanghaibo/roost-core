// Package battleasset 读取离线提取的战斗动作。运行时不读取美术网格，也不依赖 Blender 或原生求解器。
package battleasset

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
)

const maxFile = 64 << 20

// Part 的球心已包含骨骼局部偏移。骨名可重复，例如沿同一根长骨取多个碰撞代理。
type Part struct {
	ID     string  `json:"id"`
	Bone   string  `json:"bone"`
	Radius float64 `json:"radius"`
}

// Pose 是右手 Y-up、米、相对于资产原点的姿态。Q 为 xyzw。
type Pose struct {
	P [3]float64
	Q [4]float64
}

type frame struct {
	t     float64
	poses []Pose
}

// Clip 完成验证后只读，可被多个副本共享。两个哈希分别识别源文件和包含映射/玩法窗口的精确数据包。
type Clip struct {
	name, sourceHash, packageHash string
	hz                            int
	active                        [2]float64
	parts                         []Part
	frames                        []frame
}

func (c *Clip) Name() string                 { return c.name }
func (c *Clip) SourceHash() string           { return c.sourceHash }
func (c *Clip) PackageHash() string          { return c.packageHash }
func (c *Clip) Rate() int                    { return c.hz }
func (c *Clip) Duration() float64            { return c.frames[len(c.frames)-1].t }
func (c *Clip) Parts() []Part                { return append([]Part(nil), c.parts...) }
func (c *Clip) Window() (start, end float64) { return c.active[0], c.active[1] }

type wirePose struct{ P, Q []float64 }
type wireFrame struct {
	T     *float64   `json:"t"`
	Poses []wirePose `json:"poses"`
}
type wire struct {
	Version int         `json:"version"`
	Source  string      `json:"sourceSHA256"`
	Name    string      `json:"clip"`
	Hz      int         `json:"hz"`
	Parts   []Part      `json:"parts"`
	Frames  []wireFrame `json:"frames"`
	Active  []float64   `json:"active"`
}

// Load 在建房前使用。拒绝版本/字段错误、坏四元数、时间逆序等，不补齐残缺姿态。
func Load(r io.Reader) (*Clip, error) {
	if r == nil {
		return nil, errors.New("battleasset: nil reader")
	}
	data, err := io.ReadAll(io.LimitReader(r, maxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxFile {
		return nil, errors.New("battleasset: package exceeds 64 MiB")
	}
	var w wire
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err = d.Decode(&w); err != nil {
		return nil, fmt.Errorf("battleasset: %w", err)
	}
	if err = d.Decode(new(json.RawMessage)); err != io.EOF {
		return nil, errors.New("battleasset: trailing data")
	}
	src, err := hex.DecodeString(w.Source)
	if w.Version != 1 || len(src) != sha256.Size || err != nil || strings.TrimSpace(w.Name) == "" || w.Hz < 1 || w.Hz > 240 || len(w.Parts) < 1 || len(w.Parts) > 512 || len(w.Frames) < 2 || len(w.Frames) > 100000 {
		return nil, errors.New("battleasset: invalid header or dimensions")
	}
	h := sha256.Sum256(data)
	c := &Clip{name: w.Name, sourceHash: hex.EncodeToString(src), packageHash: hex.EncodeToString(h[:]), hz: w.Hz, parts: w.Parts, frames: make([]frame, len(w.Frames))}
	ids := make(map[string]bool, len(w.Parts))
	for _, p := range w.Parts {
		if strings.TrimSpace(p.ID) == "" || ids[p.ID] || strings.TrimSpace(p.Bone) == "" || !(p.Radius > 0 && p.Radius <= 10000) {
			return nil, fmt.Errorf("battleasset: invalid or duplicate part %q", p.ID)
		}
		ids[p.ID] = true
	}
	for i, f := range w.Frames {
		if f.T == nil || (i == 0 && *f.T != 0) || (i > 0 && *f.T <= c.frames[i-1].t) || len(f.Poses) != len(w.Parts) {
			return nil, fmt.Errorf("battleasset: invalid frame %d", i)
		}
		cf := frame{*f.T, make([]Pose, len(w.Parts))}
		for j, p := range f.Poses {
			if len(p.P) != 3 || len(p.Q) != 4 {
				return nil, fmt.Errorf("battleasset: bad pose dimensions at %d/%d", i, j)
			}
			var n float64
			for _, v := range p.Q {
				n += v * v
			}
			if math.Abs(n-1) > 1e-4 {
				return nil, fmt.Errorf("battleasset: non-unit rotation at %d/%d", i, j)
			}
			for k, v := range p.P {
				if math.Abs(v) > 1e6 {
					return nil, fmt.Errorf("battleasset: position out of range at %d/%d", i, j)
				}
				cf.poses[j].P[k] = v
			}
			copy(cf.poses[j].Q[:], p.Q)
		}
		c.frames[i] = cf
	}
	if len(w.Active) != 2 || w.Active[0] < 0 || w.Active[1] <= w.Active[0] || w.Active[1] > c.Duration()+1e-7 {
		return nil, errors.New("battleasset: invalid attack window")
	}
	copy(c.active[:], w.Active)
	return c, nil
}

// Sample 按真实秒数在相邻样本间插值；调用方复用 dst。原始动作首尾以外不默认为循环。
func (c *Clip) Sample(t float64, dst []Pose) error {
	if len(dst) != len(c.parts) || math.IsNaN(t) || t < 0 || t > c.Duration() {
		return errors.New("battleasset: time or destination size out of range")
	}
	i := sort.Search(len(c.frames), func(i int) bool { return c.frames[i].t >= t })
	b := c.frames[i]
	if i == 0 || b.t == t {
		copy(dst, b.poses)
		return nil
	}
	a := c.frames[i-1]
	u := (t - a.t) / (b.t - a.t)
	for j, x := range a.poses {
		y := b.poses[j]
		for k := range x.P {
			dst[j].P[k] = x.P[k] + u*(y.P[k]-x.P[k])
		}
		dst[j].Q = slerp(x.Q, y.Q, u)
	}
	return nil
}

func slerp(a, b [4]float64, u float64) (out [4]float64) {
	var dot float64
	for i := range a {
		dot += a[i] * b[i]
	}
	if dot < 0 {
		for i := range b {
			b[i] = -b[i]
		}
		dot = -dot
	}
	x, y := 1-u, u
	if dot < 0.9995 {
		ang := math.Acos(dot)
		den := math.Sin(ang)
		x = math.Sin(x*ang) / den
		y = math.Sin(y*ang) / den
	}
	var n float64
	for k := range out {
		out[k] = a[k]*x + b[k]*y
		n += out[k] * out[k]
	}
	s := 1 / math.Sqrt(n)
	for k := range out {
		out[k] *= s
	}
	return
}
