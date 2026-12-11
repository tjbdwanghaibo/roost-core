// Package sessroute defines the v1 ordered Gate session-route wire contract.
// It contains no routing authority, client state or FPS decoder.
package sessroute

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	RouteClosed        = 19770
	RouteReuseFence    = 19771
	RouteReuseFenceAck = 19772
	FPSStreamReady     = 19773
	FPSInput           = 19774
	FPSFrame           = 19775
	FPSFrameShots      = 19776
	Group              = "fps.play/v1"
	MaxTag             = 16383
	MaxFrameBody       = 1 << 20
	InputSize          = 53
)

type IDs struct{ RouteClosed, RouteReuseFence, RouteReuseFenceAck, FPSStreamReady, FPSInput, FPSFrame, FPSFrameShots uint32 }

func DefaultIDs() IDs {
	return IDs{RouteClosed, RouteReuseFence, RouteReuseFenceAck, FPSStreamReady, FPSInput, FPSFrame, FPSFrameShots}
}

type ControlIDs struct{ RouteClosed, RouteReuseFence, RouteReuseFenceAck uint32 }

func (i IDs) Controls() ControlIDs {
	return ControlIDs{i.RouteClosed, i.RouteReuseFence, i.RouteReuseFenceAck}
}

type Direction uint8

const (
	Uplink Direction = iota + 1
	Downlink
)

// Each routed uplink is a notify (no RPC response); each routed downlink is a
// push. Format names the inner body. Controls are fixed PB, not envelopes.
type Message struct {
	Name             string
	ID               uint32
	Direction        Direction
	Routed           bool
	Format           string
	MinBody, MaxBody int
}

// Profile may be empty when compiling a new manifest, or contain the frozen
// group/version@digest to verify its exact interpretation at startup.
type GroupSpec struct {
	Name, Profile, OwnerRole string
	ReadyID                  uint32
	FrameIDs                 []uint32
	Messages                 []Message
}
type Entry struct {
	Message
	Group, Profile, OwnerRole string
	Ready, Frame              bool
}
type Directory struct {
	controls ControlIDs
	groups   map[string]GroupSpec
	index    map[uint32]Entry
}

func (c ControlIDs) messages() [3]Message {
	return [3]Message{
		{"RouteClosed", c.RouteClosed, Downlink, false, "pb:1=group,2=tag14,3=admission,4=reason", 0, MaxControlPayload},
		{"RouteReuseFence", c.RouteReuseFence, Downlink, false, "pb:1=tag14,2=nonce", 0, MaxControlPayload},
		{"RouteReuseFenceAck", c.RouteReuseFenceAck, Uplink, false, "pb:1=tag14,2=nonce", 0, MaxControlPayload}}
}
func FPSGroup(ids IDs, maxFrameBody int) GroupSpec {
	return GroupSpec{Name: Group, OwnerRole: "fps", ReadyID: ids.FPSStreamReady, FrameIDs: []uint32{ids.FPSFrame, ids.FPSFrameShots}, Messages: []Message{
		{"FPSStreamReady", ids.FPSStreamReady, Uplink, true, "empty", 0, 0},
		{"FPSInput", ids.FPSInput, Uplink, true, "fps-input-0x13", InputSize, InputSize},
		{"FPSFrame", ids.FPSFrame, Downlink, true, "fps-update-0x14", 1, maxFrameBody},
		{"FPSFrameShots", ids.FPSFrameShots, Downlink, true, "fps-update-0x17", 1, maxFrameBody}}}
}
func cloneGroup(g GroupSpec) GroupSpec {
	g.FrameIDs = slices.Clone(g.FrameIDs)
	g.Messages = slices.Clone(g.Messages)
	return g
}
func manifestText(s string) bool {
	return len(s) > 0 && len(s) <= 256 && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return r < 33 || r == 127 }) < 0
}

// fps.play/v1 has a canonical, language-neutral seven-line member order,
// including for custom ID allocations. Other groups include explicit Ready
// and Frame sets in their canonical document (already sorted by number).
func contractBytes(controls ControlIDs, g GroupSpec) ([]byte, error) {
	if g.Name != Group {
		return json.Marshal(struct {
			Contract string
			Controls [3]Message
			Group    GroupSpec
		}{"rs2-routed-pb-tag14/v1;ordered;ready-before-full", controls.messages(), g})
	}
	byName := map[string]Message{}
	for _, m := range g.Messages {
		byName[m.Name] = m
	}
	ids := IDs{controls.RouteClosed, controls.RouteReuseFence, controls.RouteReuseFenceAck, byName["FPSStreamReady"].ID, byName["FPSInput"].ID, byName["FPSFrame"].ID, byName["FPSFrameShots"].ID}
	want := FPSGroup(ids, byName["FPSFrame"].MaxBody)
	slices.Sort(want.FrameIDs)
	if g.OwnerRole != want.OwnerRole || g.ReadyID != want.ReadyID || !slices.Equal(g.FrameIDs, want.FrameIDs) || len(g.Messages) != len(want.Messages) {
		return nil, fmt.Errorf("sessroute: invalid FPS roles")
	}
	for _, m := range want.Messages {
		if m != byName[m.Name] {
			return nil, fmt.Errorf("sessroute: invalid FPS member %s", m.Name)
		}
	}
	var schema strings.Builder
	fmt.Fprintf(&schema, "%s|owner=%s|lane=reliable-ordered|rs=2|pb=1:tag14,2:body|first=full\n", g.Name, g.OwnerRole)
	fixed := controls.messages()
	for _, m := range append(fixed[:], want.Messages...) {
		fmt.Fprintf(&schema, "%s|%d|%d|%t|%s|%d|%d\n", m.Name, m.ID, m.Direction, m.Routed, m.Format, m.MinBody, m.MaxBody)
	}
	return []byte(schema.String()), nil
}

// FreezeDirectory validates all groups together. Push IDs are reserved even on
// ingress: a reversed packet must not turn into a Game RPC. A group's digest
// covers its own schema plus shared control IDs; unrelated groups don't drift.
func FreezeDirectory(controls ControlIDs, groups []GroupSpec, occupied ...uint32) (*Directory, error) {
	d := &Directory{controls: controls, groups: make(map[string]GroupSpec), index: make(map[uint32]Entry)}
	taken := map[uint32]bool{0: true}
	for _, id := range occupied {
		taken[id] = true
	}
	names := map[string]bool{}
	add := func(e Entry) error {
		if taken[e.ID] || names[e.Name] {
			return fmt.Errorf("sessroute: duplicate or reserved message %s/%d", e.Name, e.ID)
		}
		taken[e.ID] = true
		names[e.Name] = true
		d.index[e.ID] = e
		return nil
	}
	for _, m := range controls.messages() {
		if err := add(Entry{Message: m}); err != nil {
			return nil, err
		}
	}
	for _, g := range groups {
		if _, dup := d.groups[g.Name]; dup || !manifestText(g.Name) || !manifestText(g.OwnerRole) || g.ReadyID == 0 || len(g.FrameIDs) == 0 {
			return nil, fmt.Errorf("sessroute: invalid group %q", g.Name)
		}
		g = cloneGroup(g)
		slices.Sort(g.FrameIDs)
		slices.SortFunc(g.Messages, func(a, b Message) int { return cmp.Compare(a.ID, b.ID) })
		if len(slices.Compact(slices.Clone(g.FrameIDs))) != len(g.FrameIDs) {
			return nil, fmt.Errorf("sessroute: duplicate frame ID for %s", g.Name)
		}
		pinned := g.Profile
		g.Profile = ""
		schema, err := contractBytes(controls, g)
		if err != nil {
			return nil, err
		}
		g.Profile = fmt.Sprintf("%s@%x", g.Name, sha256.Sum256(schema))
		if pinned != "" && g.Profile != pinned {
			return nil, fmt.Errorf("sessroute: profile mismatch for %s", g.Name)
		}
		var ready bool
		var frames int
		for _, m := range g.Messages {
			isReady := m.ID == g.ReadyID
			isFrame := slices.Contains(g.FrameIDs, m.ID)
			if !manifestText(m.Name) || !manifestText(m.Format) || !m.Routed || (m.Direction != Uplink && m.Direction != Downlink) || m.MinBody < 0 || m.MaxBody < m.MinBody || m.MaxBody > MaxFrameBody || (isReady && (m.Direction != Uplink || m.MaxBody != 0 || m.Format != "empty")) || (m.Direction == Downlink) != isFrame || (isFrame && m.MaxBody == 0) {
				return nil, fmt.Errorf("sessroute: invalid message %s/%s", g.Name, m.Name)
			}
			if isReady {
				ready = true
			}
			if isFrame {
				frames++
			}
			if err := add(Entry{m, g.Name, g.Profile, g.OwnerRole, isReady, isFrame}); err != nil {
				return nil, err
			}
		}
		if !ready || frames != len(g.FrameIDs) {
			return nil, fmt.Errorf("sessroute: missing ready/frame in %s", g.Name)
		}
		d.groups[g.Name] = g
	}
	return d, nil
}
func (d *Directory) Controls() ControlIDs { return d.controls }

// Groups returns detached declarations, sorted by versioned name.
func (d *Directory) Groups() []GroupSpec {
	groups := make([]GroupSpec, 0, len(d.groups))
	for _, g := range d.groups {
		groups = append(groups, cloneGroup(g))
	}
	slices.SortFunc(groups, func(a, b GroupSpec) int { return cmp.Compare(a.Name, b.Name) })
	return groups
}

// FPS returns a typed SDK view of this directory, keeping all other groups'
// reservations. No other group's frame is implicitly a FPS frame.
func (d *Directory) FPS() (*Catalog, error) {
	g, ok := d.groups[Group]
	if !ok {
		return nil, fmt.Errorf("sessroute: no %s group in directory", Group)
	}
	ids := IDs{RouteClosed: d.controls.RouteClosed, RouteReuseFence: d.controls.RouteReuseFence, RouteReuseFenceAck: d.controls.RouteReuseFenceAck}
	var limit int
	for _, m := range g.Messages {
		switch m.Name {
		case "FPSStreamReady":
			ids.FPSStreamReady = m.ID
		case "FPSInput":
			ids.FPSInput = m.ID
		case "FPSFrame":
			ids.FPSFrame = m.ID
			limit = m.MaxBody
		case "FPSFrameShots":
			ids.FPSFrameShots = m.ID
		}
	}
	return &Catalog{ids, d, g.Profile, limit}, nil
}
func (d *Directory) Group(name string) (GroupSpec, bool) {
	g, ok := d.groups[name]
	return cloneGroup(g), ok
}
func (d *Directory) Lookup(id uint32) (Entry, bool) { m, ok := d.index[id]; return m, ok }
func (d *Directory) CheckPayloadBudget(maxPayload int) error {
	for _, e := range d.index {
		n := e.MaxBody
		if e.Routed {
			n = EnvelopeSize(MaxTag, n)
		}
		if n > maxPayload {
			return fmt.Errorf("sessroute: %s needs at least %d RS payload bytes", e.Name, n)
		}
	}
	return nil
}

// Catalog is the convenient single-FPS deployment facade, backed by the same
// directory and digest as a deployment with other groups.
type Catalog struct {
	ids          IDs
	d            *Directory
	profile      string
	maxFrameBody int
}

func Freeze(ids IDs, maxFrameBody int, occupied ...uint32) (*Catalog, error) {
	d, err := FreezeDirectory(ids.Controls(), []GroupSpec{FPSGroup(ids, maxFrameBody)}, occupied...)
	if err != nil {
		return nil, err
	}
	return d.FPS()
}
func (c *Catalog) Directory() *Directory { return c.d }
func (c *Catalog) Profile() string       { return c.profile }
func (c *Catalog) IDs() IDs              { return c.ids }
func (c *Catalog) Messages() [7]Message {
	var a [7]Message
	controls := c.ids.Controls().messages()
	copy(a[:], controls[:])
	copy(a[3:], FPSGroup(c.ids, c.maxFrameBody).Messages)
	return a
}
func (c *Catalog) Lookup(id uint32) (Message, bool)        { e, ok := c.d.Lookup(id); return e.Message, ok }
func (c *Catalog) FrameLimit() int                         { return c.maxFrameBody }
func (c *Catalog) CheckPayloadBudget(maxPayload int) error { return c.d.CheckPayloadBudget(maxPayload) }
