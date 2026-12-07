// Package encounter runs the native, single-world half of the dragon drill live.
// It has no transport, clock, trace reader or playback backend.
package encounter

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
)

type Vec [3]float64

func (v *Vec) UnmarshalJSON(b []byte) error {
	var a []*float64
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	if len(a) != 3 {
		return fmt.Errorf("expected three coordinates")
	}
	for i, x := range a {
		if x == nil || !(math.Abs(*x) <= 1e6) {
			return fmt.Errorf("invalid coordinate %d", i)
		}
		v[i] = *x
	}
	return nil
}

type Probe struct {
	ID     int64   `json:"id"`
	Center *Vec    `json:"center"`
	Radius float64 `json:"radius"`
}
type Box struct {
	Center *Vec `json:"center"`
	Half   *Vec `json:"halfExtents"`
}
type Drive struct {
	Mass  float64 `json:"massKg"`
	KP    float64 `json:"kp"`
	KD    float64 `json:"kd"`
	Limit float64 `json:"maxForceN"`
}
type Scene struct {
	Version   int      `json:"version"`
	Hz        int      `json:"tickHz"`
	Chain     []string `json:"chain"`
	Players   []Probe  `json:"players"`
	Protected int64    `json:"protectedPlayer"`
	Pillar    Box      `json:"pillar"`
	Drive     Drive    `json:"drive"`
}

func LoadScene(r io.Reader) (s Scene, err error) {
	const max = 1 << 20
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return s, err
	}
	if len(b) > max {
		return s, fmt.Errorf("scene exceeds 1 MiB")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&s); err != nil {
		return s, err
	}
	if d.Decode(new(json.RawMessage)) != io.EOF {
		return s, fmt.Errorf("trailing scene data")
	}
	return s, s.validate()
}
func (s Scene) validate() error {
	if s.Version != 1 || s.Hz < 4 || s.Hz > 1000 || len(s.Chain) < 3 || len(s.Chain) > 512 || len(s.Players) != 5 {
		return fmt.Errorf("need v1, 4..1000 Hz, chain of 3..512 parts and five player slots")
	}
	parts := map[string]bool{}
	for _, id := range s.Chain {
		if id == "" || parts[id] {
			return fmt.Errorf("invalid/duplicate chain part %q", id)
		}
		parts[id] = true
	}
	if s.Pillar.Center == nil || s.Pillar.Half == nil {
		return fmt.Errorf("missing pillar geometry")
	}
	for _, x := range *s.Pillar.Half {
		if !(x >= 0.001 && x <= 1000) {
			return fmt.Errorf("invalid pillar half extent")
		}
	}
	d := s.Drive
	if !(d.Mass >= 1e-6 && d.Mass <= 1e9 && d.KP > 0 && d.KP <= 1e9 && d.KD > 0 && d.KD <= 1e9 && d.Limit > 0 && d.Limit <= 1e6) {
		return fmt.Errorf("invalid PD drive")
	}
	ids := map[int64]bool{}
	for _, p := range s.Players {
		if p.ID <= 0 || ids[p.ID] || p.Center == nil || !(p.Radius > 0 && p.Radius <= 10000) {
			return fmt.Errorf("invalid/duplicate player %d", p.ID)
		}
		if s.Pillar.Overlaps(*p.Center, p.Radius) {
			return fmt.Errorf("player %d starts inside pillar", p.ID)
		}
		ids[p.ID] = true
	}
	if !ids[s.Protected] {
		return fmt.Errorf("protectedPlayer not in fixture")
	}
	return nil
}

// Overlaps is ONLY an authored-scene check; native contacts are sampled by Jolt.
func (b Box) Overlaps(p Vec, r float64) bool {
	var d2 float64
	for i, x := range p {
		d := math.Max(0, math.Abs(x-(*b.Center)[i])-(*b.Half)[i])
		d2 += d * d
	}
	return d2 < r*r
}
