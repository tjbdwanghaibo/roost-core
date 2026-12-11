package protocol

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/codegen/internal/marker"
)

// 编号归属仍由 protocol.group 决定。session_route 只给显式选择此契约的接口生效。
var (
	routeProtocolSpec = withKeys(marker.Protocol, "session_route", "owner", "first_frame")
	routeMessageSpec  = withKeys(marker.Msg, "format", "phase", "min_body", "max_body")
	groupVersionRE    = regexp.MustCompile(`^[a-z][a-z0-9_.-]*/v[1-9][0-9]*$`)
	formatRE          = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
)

func withKeys(spec marker.Spec, keys ...string) marker.Spec {
	spec.Keys = append(slices.Clone(spec.Keys), keys...)
	return spec
}

const (
	controlGroup = "gate-control/v1" // 固定控制接口，不是可给玩家安装的组。
	fpsGroup     = "fps.play/v1"
	routeWire    = "rs2-routed-pb-tag14/v1;ordered;ready-before-full"
)

// 跨语言清单：不包含部署 SID、连接身份、授权或动态选出的号。
type routeDirectory struct {
	Controls *sessionRoute
	Groups   []*sessionRoute
	byID     map[uint32]*sessionRoute
}

type sessionRoute struct {
	Group        string         `json:"group"`
	IDGroup      string         `json:"id_group"`
	Owner        string         `json:"owner"`
	Lane         string         `json:"lane,omitempty"`
	FirstFrame   string         `json:"first_frame,omitempty"`
	MaxFrameBody int            `json:"max_frame_body,omitempty"`
	Profile      string         `json:"profile,omitempty"`
	Messages     []routeMessage `json:"messages"`
}

type routeMessage struct {
	Name      string `json:"name"`
	ID        uint32 `json:"id"`
	Direction string `json:"direction"`
	Mode      string `json:"mode"`
	Phase     string `json:"phase"`
	Outer     string `json:"outer"`
	PBType    string `json:"pb_type"`
	Format    string `json:"format"`
	MinBody   int    `json:"min_body"`
	MaxBody   int    `json:"max_body"`
}

func (d *Definitions) declareRoute(params map[string]string, idGroup, handler string) (*sessionRoute, error) {
	group, has := params["session_route"]
	if !has {
		for _, key := range []string{"owner", "first_frame"} {
			if _, ok := params[key]; ok {
				return nil, fmt.Errorf("%s requires session_route", key)
			}
		}
		return nil, nil
	}
	if !groupVersionRE.MatchString(group) || len(group) > 256 || handler != "" {
		return nil, fmt.Errorf("session_route requires a versioned group (e.g. fps.play/v1) and no Game handler")
	}
	if d.SessionRoute == nil {
		d.SessionRoute = &routeDirectory{byID: make(map[uint32]*sessionRoute)}
	}
	dir := d.SessionRoute
	r := &sessionRoute{Group: group, IDGroup: idGroup, Owner: params["owner"], FirstFrame: params["first_frame"]}
	if group == controlGroup {
		if dir.Controls != nil || r.Owner != "gate" || r.FirstFrame != "" {
			return nil, fmt.Errorf("declare %s exactly once, owner=gate, without first_frame", group)
		}
		dir.Controls = r
	} else {
		if !formatRE.MatchString(r.Owner) || len(r.Owner) > 256 || r.FirstFrame != "full" || (group == fpsGroup && r.Owner != "fps") {
			return nil, fmt.Errorf("session_route %s requires owner role and first_frame=full (fps.play/v1 owner=fps)", group)
		}
		for _, other := range dir.Groups {
			if other.Group == group {
				return nil, fmt.Errorf("duplicate session_route %s", group)
			}
		}
		dir.Groups = append(dir.Groups, r)
	}
	return r, nil
}

var controlNames = [...]string{"RouteClosed", "RouteReuseFence", "RouteReuseFenceAck"} // 摘要中的固定控制顺序

func (r *sessionRoute) addMessage(p parsedProtocol, params map[string]string) error {
	if r == nil {
		for _, key := range []string{"format", "phase", "min_body", "max_body"} {
			if _, has := params[key]; has {
				return fmt.Errorf("%s requires session_route", key)
			}
		}
		return nil
	}
	if h, _ := parseProtocolHandler(params, ""); h != "" {
		return fmt.Errorf("session_route cannot register a Game handler")
	}
	m := routeMessage{Format: params["format"], Phase: params["phase"], Outer: "route-envelope-pb"}
	switch p.mode {
	case protocolModePush: // One request argument, no reply.
		m.Name, m.ID, m.PBType, m.Direction, m.Mode = msgName(p.msg), p.msg.ReqID, p.msg.Req, "uplink", "notify"
	case protocolModeNotify: // No request argument, one server push.
		m.Name, m.ID, m.PBType, m.Direction, m.Mode = pushName(p.push), p.push.MsgID, p.push.Msg, "downlink", "push"
	default:
		return fmt.Errorf("session_route requires a one-way notification or push, not req/resp")
	}
	if !token.IsIdentifier(m.Name) || !token.IsExported(m.Name) || len(m.Name) > 256 {
		return fmt.Errorf("invalid session_route message name %q", m.Name)
	}
	if r.Group == controlGroup {
		direction := "downlink"
		if m.Name == "RouteReuseFenceAck" {
			direction = "uplink"
		}
		if !slices.Contains(controlNames[:], m.Name) || m.Direction != direction || hasRouteMessageOptions(params) {
			return fmt.Errorf("invalid %s control declaration or direction", m.Name)
		}
		m.Outer, m.Phase, m.Format, m.MaxBody = "pb", "control", "pb:1=tag14,2=nonce", 4096
		if m.Name == "RouteClosed" {
			m.Format = "pb:1=group,2=tag14,3=admission,4=reason"
		}
	} else {
		min, err1 := strconv.Atoi(params["min_body"])
		max, err2 := strconv.Atoi(params["max_body"])
		if err1 != nil || err2 != nil || min < 0 || max < min || max > 1<<20 || !formatRE.MatchString(m.Format) || len(m.Format) > 256 {
			return fmt.Errorf("invalid format or min_body/max_body (inner bytes, 0..1048576)")
		}
		m.MinBody, m.MaxBody = min, max
		switch m.Phase {
		case "ready":
			if m.Direction != "uplink" || m.Format != "empty" || max != 0 {
				return fmt.Errorf("ready requires empty uplink")
			}
		case "input":
			if m.Direction != "uplink" {
				return fmt.Errorf("input requires uplink notification")
			}
		case "frame":
			if m.Direction != "downlink" || max == 0 {
				return fmt.Errorf("frame requires downlink push")
			}
		default:
			return fmt.Errorf("expected phase=ready, input or frame")
		}
	}
	r.Messages = append(r.Messages, m)
	return nil
}

func hasRouteMessageOptions(params map[string]string) bool {
	for _, k := range []string{"format", "phase", "min_body", "max_body"} {
		if _, ok := params[k]; ok {
			return true
		}
	}
	return false
}

func validateSessionRoute(defs *Definitions) error {
	dir := defs.SessionRoute
	if dir == nil {
		return nil
	}
	if dir.Controls == nil || len(dir.Groups) == 0 || len(dir.Controls.Messages) != len(controlNames) {
		return fmt.Errorf("session_route requires a complete %s and at least one group", controlGroup)
	}
	// 不仅在每个方向内查号；推送反向使用时也不能命中固定业务。号在 parseDefDir
	// 内共用全局 registerMsgID 检查，此处再排除生成常量撞名和 PB 形状漂移。
	counts := map[string]int{}
	for _, m := range defs.Messages {
		counts[msgName(m)]++
	}
	for _, m := range defs.Pushes {
		counts[pushName(m)]++
	}
	structs := make(map[string]StructDef, len(defs.Structs))
	for _, st := range defs.Structs {
		structs[st.Name] = st
	}
	slices.SortFunc(dir.Controls.Messages, func(a, b routeMessage) int {
		return cmp.Compare(slices.Index(controlNames[:], a.Name), slices.Index(controlNames[:], b.Name))
	})
	slices.SortFunc(dir.Groups, func(a, b *sessionRoute) int { return cmp.Compare(a.Group, b.Group) })
	for _, r := range append([]*sessionRoute{dir.Controls}, dir.Groups...) {
		var ready, frames int
		for _, m := range r.Messages {
			if counts[m.Name] != 1 {
				return fmt.Errorf("duplicate session_route message name %s (including fixed protocols)", m.Name)
			}
			if err := validateRoutePB(structs[m.PBType], m); err != nil {
				return err
			}
			dir.byID[m.ID] = r
			switch m.Phase {
			case "ready":
				ready++
			case "frame":
				frames++
			}
		}
		if r == dir.Controls {
			continue
		}
		if ready != 1 || frames == 0 {
			return fmt.Errorf("session_route %s requires one ready and at least one frame", r.Group)
		}
		if r.Group == fpsGroup {
			if err := validateFPS(r); err != nil {
				return err
			}
		}
		slices.SortFunc(r.Messages, func(a, b routeMessage) int { return cmp.Compare(a.ID, b.ID) })
		profile, err := routeProfile(dir.Controls, r)
		if err != nil {
			return err
		}
		r.Profile = profile
	}
	return nil
}

func validateRoutePB(st StructDef, m routeMessage) error {
	fields := []string{"RouteTag:uint32", "Body:[]byte"}
	if m.Phase == "control" {
		fields = []string{"Tag:uint32", "Nonce:string"}
		if m.Name == "RouteClosed" {
			fields = []string{"Group:string", "Tag:uint32", "AdmissionID:string", "Reason:string"}
		}
	}
	if len(st.Fields) != len(fields) {
		return fmt.Errorf("%s: %s must have PB fields %v, in field-number order", m.Name, m.PBType, fields)
	}
	for _, f := range st.Fields {
		if f.Number < 1 || f.Number > len(fields) || f.Name+":"+f.TypeStr != fields[f.Number-1] || f.Oneof != "" {
			return fmt.Errorf("%s: %s.%s violates PB schema %v", m.Name, m.PBType, f.Name, fields)
		}
	}
	return nil
}

func validateFPS(r *sessionRoute) error {
	var ready, input, frame, shots bool
	frameMax := -1
	for _, m := range r.Messages {
		switch m.Name {
		case "FPSStreamReady":
			ready = m.Phase == "ready"
		case "FPSInput":
			input = m.Phase == "input" && m.Format == "fps-input-0x13" && m.MinBody == 53 && m.MaxBody == 53
		case "FPSFrame", "FPSFrameShots":
			if frameMax != -1 && m.MaxBody != frameMax {
				return fmt.Errorf("fps.play/v1: both frame formats require the same max_body")
			}
			frameMax = m.MaxBody
			if m.Name == "FPSFrame" {
				frame = m.Phase == "frame" && m.Format == "fps-update-0x14" && m.MinBody == 1
			} else {
				shots = m.Phase == "frame" && m.Format == "fps-update-0x17" && m.MinBody == 1
			}
		}
	}
	if len(r.Messages) != 4 || !ready || !input || !frame || !shots {
		return fmt.Errorf("fps.play/v1 requires FPSStreamReady/FPSInput/FPSFrame/FPSFrameShots with v1 format, direction and bounds")
	}
	return nil
}

// 冻结摘要的跨语言 ABI：与 sessroute.FreezeDirectory 的 JSON 字段、字段顺序和排序相同。
// codegen 不引入运行时包；生成物编译回归用真实 Directory 验证两端的契约而非自对比。
type digestMessage struct {
	Name             string
	ID               uint32
	Direction        uint8
	Routed           bool
	Format           string
	MinBody, MaxBody int
}
type digestGroup struct {
	Name, Profile, OwnerRole string
	ReadyID                  uint32
	FrameIDs                 []uint32
	Messages                 []digestMessage
}

func asDigestMessage(m routeMessage) digestMessage {
	dir := uint8(1)
	if m.Direction == "downlink" {
		dir = 2
	}
	return digestMessage{m.Name, m.ID, dir, m.Outer != "pb", m.Format, m.MinBody, m.MaxBody}
}
func routeProfile(controls, r *sessionRoute) (string, error) {
	if r.Group == fpsGroup {
		// 首版 FPS 的摘要早于通用 GroupSpec：保持按消息角色（不是按分配号）的规范顺序。
		var schema strings.Builder
		fmt.Fprintf(&schema, "%s|owner=%s|lane=reliable-ordered|rs=2|pb=1:tag14,2:body|first=full\n", r.Group, r.Owner)
		byName := map[string]digestMessage{}
		for _, m := range append(slices.Clone(controls.Messages), r.Messages...) {
			byName[m.Name] = asDigestMessage(m)
		}
		for _, name := range []string{"RouteClosed", "RouteReuseFence", "RouteReuseFenceAck", "FPSStreamReady", "FPSInput", "FPSFrame", "FPSFrameShots"} {
			m := byName[name]
			fmt.Fprintf(&schema, "%s|%d|%d|%t|%s|%d|%d\n", m.Name, m.ID, m.Direction, m.Routed, m.Format, m.MinBody, m.MaxBody)
		}
		return fmt.Sprintf("%s@%x", r.Group, sha256.Sum256([]byte(schema.String()))), nil
	}
	var fixed [3]digestMessage
	for i, m := range controls.Messages {
		fixed[i] = asDigestMessage(m)
	}
	g := digestGroup{Name: r.Group, OwnerRole: r.Owner}
	for _, m := range r.Messages {
		g.Messages = append(g.Messages, asDigestMessage(m))
		switch m.Phase {
		case "ready":
			g.ReadyID = m.ID
		case "frame":
			g.FrameIDs = append(g.FrameIDs, m.ID)
		}
	}
	raw, err := json.Marshal(struct {
		Contract string
		Controls [3]digestMessage
		Group    digestGroup
	}{routeWire, fixed, g})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s@%x", g.Name, sha256.Sum256(raw)), nil
}

// 每组一份自含的 JSON 合同。单组 FPS 客户端只读 session_route；其他声明仍具备
// 相同的校验/冻结语义。所有组使用同一份控制接口，不能各自分配不同控制号。
func (d *routeDirectory) manifestGroups() (fps *sessionRoute, others []sessionRoute) {
	if d == nil {
		return
	}
	for _, g := range d.Groups {
		out := *g
		out.Lane = "reliable-ordered"
		out.Messages = append(slices.Clone(d.Controls.Messages), g.Messages...)
		for _, m := range g.Messages {
			if m.Phase == "frame" && m.MaxBody > out.MaxFrameBody {
				out.MaxFrameBody = m.MaxBody
			}
		}
		if g.Group == fpsGroup {
			fps = &out
		} else {
			others = append(others, out)
		}
	}
	return
}

func (d *routeDirectory) lookup(id uint32) *sessionRoute {
	if d == nil {
		return nil
	}
	return d.byID[id]
}

// 只供 Game 派发、存根和通用机器人注册用；协议号表和客户端 PB 保留全部声明。
func (d *Definitions) gameOnly() *Definitions {
	if d.SessionRoute == nil {
		return d
	}
	fixed := *d
	fixed.Messages, fixed.Pushes, fixed.SessionRoute = nil, nil, nil
	for _, m := range d.Messages {
		if d.SessionRoute.lookup(m.ReqID) == nil {
			fixed.Messages = append(fixed.Messages, m)
		}
	}
	for _, p := range d.Pushes {
		if d.SessionRoute.lookup(p.MsgID) == nil {
			fixed.Pushes = append(fixed.Pushes, p)
		}
	}
	return &fixed
}

// 生成物可以引用运行时；未选用 session_route 的旧工程不增 import。
func emitSessionRouteFreeze(b *bytes.Buffer, defs *Definitions) {
	d := defs.SessionRoute
	if d == nil {
		return
	}
	fmt.Fprintln(b, "\n// SessionRouteDeclarations returns fresh declarations on each call; no mutable slice is shared.")
	fmt.Fprintln(b, "func SessionRouteDeclarations() (sessroute.ControlIDs, []sessroute.GroupSpec) {")
	fmt.Fprintln(b, "\tcontrols := sessroute.ControlIDs{")
	for _, m := range d.Controls.Messages {
		fmt.Fprintf(b, "\t\t%s: Msg%s,\n", m.Name, m.Name)
	}
	fmt.Fprintln(b, "\t}\n\treturn controls, []sessroute.GroupSpec{")
	for _, g := range d.Groups {
		fmt.Fprintf(b, "\t\t{Name:%q, Profile:%q, OwnerRole:%q,\n", g.Group, g.Profile, g.Owner)
		for _, m := range g.Messages {
			if m.Phase == "ready" {
				fmt.Fprintf(b, "\t\tReadyID:Msg%s,\n", m.Name)
			}
		}
		fmt.Fprint(b, "\t\tFrameIDs: []uint32{")
		for _, m := range g.Messages {
			if m.Phase == "frame" {
				fmt.Fprintf(b, "Msg%s,", m.Name)
			}
		}
		fmt.Fprintln(b, "},")
		fmt.Fprintln(b, "\t\tMessages: []sessroute.Message{")
		for _, m := range g.Messages {
			direction := "sessroute.Uplink"
			if m.Direction == "downlink" {
				direction = "sessroute.Downlink"
			}
			fmt.Fprintf(b, "\t\t\t{Name:%q, ID:Msg%s, Direction:%s, Routed:true, Format:%q, MinBody:%d, MaxBody:%d},\n", m.Name, m.Name, direction, m.Format, m.MinBody, m.MaxBody)
		}
		fmt.Fprintln(b, "\t\t}},")
	}
	fmt.Fprintln(b, "\t}\n}")
	fmt.Fprintln(b, "\n// FreezeSessionRoutes reserves all declared Game IDs plus any additional deployment IDs.")
	fmt.Fprintln(b, "func FreezeSessionRoutes(occupied ...uint32) (*sessroute.Directory, error) {")
	fixed := defs.gameOnly()
	fmt.Fprint(b, "\tfixed := []uint32{")
	for _, m := range fixed.Messages {
		fmt.Fprintf(b, "Msg%s,", msgName(m))
	}
	for _, p := range fixed.Pushes {
		fmt.Fprintf(b, "Msg%s,", pushName(p))
	}
	fmt.Fprintln(b, "}")
	fmt.Fprintln(b, "\tcontrols, groups := SessionRouteDeclarations()\n\treturn sessroute.FreezeDirectory(controls, groups, append(fixed, occupied...)...)\n}")
}
