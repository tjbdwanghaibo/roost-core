package sessroute

import (
	"encoding/json"
	"fmt"
)

// ProjectCatalog consumes protocol/protocol_manifest.json, not a hard-coded ID range.
// A request and response of the same Game RPC may share their number.
type ProjectCatalog struct {
	FPS                           *Catalog
	AccessRequest, AccessResponse uint32
}
type declaredMessage struct {
	Name                                  string
	ID                                    uint32
	Direction, Mode, Phase, Outer, Format string
	Min                                   int `json:"min_body"`
	Max                                   int `json:"max_body"`
}
type declaredGroup struct {
	Group, Profile, Owner, Lane string
	First                       string `json:"first_frame"`
	MaxBody                     int    `json:"max_frame_body"`
	Messages                    []declaredMessage
}

func ReadFPSManifest(raw []byte) (ProjectCatalog, error) {
	var f struct {
		Messages []struct {
			Name string
			Req  uint32 `json:"req_id"`
			Resp uint32 `json:"resp_id"`
		}
		Pushes []struct {
			Name string
			ID   uint32 `json:"msg_id"`
		}
		FPS   declaredGroup   `json:"session_route"`
		Other []declaredGroup `json:"other_session_routes"`
	}
	var out ProjectCatalog
	if err := json.Unmarshal(raw, &f); err != nil {
		return out, err
	}
	if f.FPS.Group != Group {
		return out, fmt.Errorf("sessroute: no FPS declaration")
	}
	var controls ControlIDs
	types := map[string]*uint32{"RouteClosed": &controls.RouteClosed, "RouteReuseFence": &controls.RouteReuseFence, "RouteReuseFenceAck": &controls.RouteReuseFenceAck}
	var specs []GroupSpec
	byName := map[string]Message{}
	for _, r := range append([]declaredGroup{f.FPS}, f.Other...) {
		if r.Lane != "reliable-ordered" || r.First != "full" || r.Profile == "" {
			return out, ErrWire
		}
		g := GroupSpec{Name: r.Group, Profile: r.Profile, OwnerRole: r.Owner}
		fixed := map[string]bool{}
		var maxFrame int
		for _, v := range r.Messages {
			m := Message{v.Name, v.ID, Uplink, v.Outer == "route-envelope-pb", v.Format, v.Min, v.Max}
			switch {
			case v.Direction == "downlink" && v.Mode == "push":
				m.Direction = Downlink
			case v.Direction == "uplink" && v.Mode == "notify":
			default:
				return out, ErrWire
			}
			if p := types[v.Name]; p != nil {
				if fixed[v.Name] || v.Outer != "pb" || v.Phase != "control" || (*p != 0 && *p != v.ID) {
					return out, ErrWire
				}
				fixed[v.Name] = true
				*p = v.ID
				byName[m.Name] = m
				continue
			}
			if !m.Routed {
				return out, ErrWire
			}
			switch v.Phase {
			case "ready":
				if g.ReadyID != 0 {
					return out, ErrWire
				}
				g.ReadyID = m.ID
			case "frame":
				g.FrameIDs = append(g.FrameIDs, m.ID)
				maxFrame = max(maxFrame, m.MaxBody)
			case "input":
				if m.Direction != Uplink {
					return out, ErrWire
				}
			default:
				return out, ErrWire
			}
			g.Messages = append(g.Messages, m)
			byName[m.Name] = m
		}
		if len(fixed) != 3 || maxFrame != r.MaxBody {
			return out, ErrWire
		}
		for _, m := range controls.messages() {
			if byName[m.Name] != m {
				return out, ErrWire
			}
		}
		specs = append(specs, g)
	}
	var occupied []uint32
	seenID := map[uint32]bool{}
	seenName := map[string]bool{}
	register := func(name string, id uint32, dir Direction, isRPC bool) error {
		if id == 0 || seenID[id] || seenName[name] {
			return ErrWire
		}
		seenID[id] = true
		seenName[name] = true
		if m, ok := byName[name]; ok {
			if m.ID != id || m.Direction != dir || isRPC {
				return ErrWire
			}
		} else {
			occupied = append(occupied, id)
		}
		return nil
	}
	for _, m := range f.Messages {
		if err := register(m.Name, m.Req, Uplink, m.Resp != 0); err != nil {
			return out, err
		}
		if m.Resp != 0 && m.Resp != m.Req {
			occupied = append(occupied, m.Resp)
		}
		if m.Name == "RoomAccess" {
			out.AccessRequest = m.Req
			out.AccessResponse = m.Resp
		}
	}
	for _, m := range f.Pushes {
		if err := register(m.Name, m.ID, Downlink, false); err != nil {
			return out, err
		}
	}
	for name := range byName {
		if !seenName[name] {
			return out, fmt.Errorf("sessroute: missing message %s in protocol table", name)
		}
	}
	d, err := FreezeDirectory(controls, specs, occupied...)
	if err != nil {
		return out, err
	}
	out.FPS, err = d.FPS()
	return out, err
}
