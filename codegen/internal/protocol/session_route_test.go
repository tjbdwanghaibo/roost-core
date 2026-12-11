package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const routeFixtureDir = "../../../scripts/testdata/route-protocol-fixture/protocol"

func TestSessionRouteFixtureManifestIsCurrent(t *testing.T) {
	defs, err := parseDefDir(filepath.Join(routeFixtureDir, "def"))
	if err != nil {
		t.Fatal(err)
	}
	want, err := generateManifest(defs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(routeFixtureDir, "protocol_manifest.json"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("regenerate the route-protocol-fixture manifest from protocol/def: %v", err)
	}
}

func readRouteFixture(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(routeFixtureDir, "def/session_route.go"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const secondRoute = `
//roost:protocol group=game session_route=board.play/v1 owner=board first_frame=full
type BoardPlay interface {
	//roost:msg id=15002 phase=frame format=board-frame min_body=1 max_body=1024
	BoardFrame() RouteEnvelope
	//roost:msg id=15001 phase=ready format=empty min_body=0 max_body=0
	BoardReady(RouteEnvelope)
}
`

func parseRouteTestDef(t *testing.T, source string) *Definitions {
	t.Helper()
	dir := t.TempDir()
	writeProtocolTestFile(t, filepath.Join(dir, "route.go"), source)
	d, err := parseDefDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestSessionRouteRejectsConflictsBeforeWriting(t *testing.T) {
	base := readRouteFixture(t)
	for _, tc := range []struct{ label, from, to, diagnostic string }{
		{"handshake", "id=19774", "id=0", "invalid id"},
		{"same direction", "id=19774", "id=19773", "duplicate msg id"},
		{"push reversed reuse", "id=19774", "id=19775", "duplicate msg id"},
		{"control conflict", "id=19774", "id=19770", "duplicate msg id"},
		{"ordinary business collision", "id=19774", "id=10001", "duplicate msg id"},
		{"ordinary name collision", "id=10001", "id=10001 name=FPSInput", "duplicate session_route message name"},
		{"fixed control wrong direction", "RouteReuseFenceAck(RouteFenceControl)", "RouteReuseFenceAck() RouteFenceControl", "direction"},
		{"gameplay push as request", "FPSFrame() RouteEnvelope", "FPSFrame(RouteEnvelope)", "frame requires downlink"},
		{"input with response", "FPSInput(RouteEnvelope)", "FPSInput(RouteEnvelope) RouteEnvelope", "not req/resp"},
		{"wrong format", "format=fps-input-0x13", "format=other", "v1 format"},
		{"wrong input bound", "max_body=53", "max_body=54", "v1 format"},
		{"wrong frame limit", "max_body=1048576", "max_body=1048577", "max_body"},
		{"game handler on route", "phase=ready", "handler=fps phase=ready", "Game handler"},
		{"game handler on control push", "id=19770", "id=19770 handler=fps", "Game handler"},
		{"game handler inherited", "owner=fps", "handler=fps owner=fps", "Game handler"},
		{"wrong owner", "owner=fps", "owner=wrong", "owner=fps"},
		{"wrong first frame", "first_frame=full", "first_frame=delta", "first_frame=full"},
		{"missing route on group", "session_route=fps.play/v1 ", "", "requires session_route"},
		{"missing member", "//roost:msg id=19776", "// removed id=19776", "requires FPSStreamReady"},
		{"fixed missing", "//roost:msg id=19772", "// removed id=19772", "complete gate-control/v1"},
		{"invalid PB envelope", "RouteTag uint32", "RouteTag int32", "violates PB schema"},
		{"wrong fixed PB field", "Nonce string", "Nonce []byte", "violates PB schema"},
		{"wrong envelope field number", "Body     []byte `pb:\"2\"`", "Body     []byte `pb:\"3\"`", "violates PB schema"},
		{"ordinary carry route option", "id=10001", "id=10001 phase=input", "requires session_route"},
		{"typo", "phase=input", "phse=input", "unknown marker option"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			dir := t.TempDir()
			route := base
			fixed := testProtocolDef
			if strings.Contains(route, tc.from) {
				route = strings.Replace(route, tc.from, tc.to, 1)
			} else if strings.Contains(fixed, tc.from) {
				fixed = strings.Replace(fixed, tc.from, tc.to, 1)
			} else {
				t.Fatal("ineffective fixture mutation")
			}
			writeProtocolTestFile(t, filepath.Join(dir, "route.go"), route)
			writeProtocolTestFile(t, filepath.Join(dir, "fixed.go"), fixed)
			_, err := parseDefDir(dir)
			if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
				t.Fatalf("error=%v, want %q", err, tc.diagnostic)
			}
		})
	}
}

func TestSessionRouteKeepsGameRegistrationByteForByte(t *testing.T) {
	root := t.TempDir()
	def := filepath.Join(root, "def")
	writeProtocolTestFile(t, filepath.Join(def, "fixed.go"), testProtocolDef)
	before, err := parseDefDir(def)
	if err != nil {
		t.Fatal(err)
	}
	oldManifest, err := generateManifest(before)
	if err != nil || bytes.Contains(oldManifest, []byte("session_route")) {
		t.Fatalf("legacy manifest: %s, %v", oldManifest, err)
	}
	oldIDs, _ := generateMsgIDGo(before)
	if bytes.Contains(oldIDs, []byte("sessroute")) {
		t.Fatal("ordinary projects must not link the route runtime")
	}
	writeProtocolTestFile(t, filepath.Join(def, "route.go"), readRouteFixture(t))
	after, err := parseDefDir(def)
	if err != nil {
		t.Fatal(err)
	}
	for name, gen := range map[string]func(*Definitions) ([]byte, error){"bind": generateBindGo, "registry": func(d *Definitions) ([]byte, error) { return generateProtocolRegistration(d, "player") }, "robot": generateRobotProtocolGo} {
		a, err := gen(before)
		if err != nil {
			t.Fatal(err)
		}
		b, err := gen(after)
		if err != nil || !bytes.Equal(a, b) || !bytes.Contains(b, []byte("Ping")) {
			t.Fatalf("%s changed Game registration: %v\n%s", name, err, b)
		}
	}
	routeOnly := parseRouteTestDef(t, readRouteFixture(t))
	dir := filepath.Join(root, "controllers")
	if err := generateControllers(dir, routeOnly, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("route-only controller scaffold should not be generated: %v", err)
	}
	b, err := generateBindGo(routeOnly)
	if err != nil || bytes.Contains(b, []byte("import")) {
		t.Fatalf("route-only bind: %s %v", b, err)
	}
	ids, err := ExportClientIDs(def, "Roost.Generated")
	if err != nil {
		t.Fatal(err)
	}
	profile := after.SessionRoute.Groups[0].Profile
	if !bytes.Contains(ids.CSharp, []byte(profile)) || !bytes.Contains(ids.TS, []byte(profile)) {
		t.Fatal("language exports missing negotiated profile")
	}
	for _, m := range ids.Messages {
		switch m.Name {
		case "Ping":
			if m.SessionRoute != "" || m.SessionRouteProfile != "" {
				t.Fatalf("ordinary message polluted: %+v", m)
			}
		case "RouteClosed", "RouteReuseFence", "RouteReuseFenceAck":
			if m.SessionRoute != controlGroup || m.SessionRouteProfile != "" {
				t.Fatalf("control marker: %+v", m)
			}
		default:
			if m.SessionRoute != fpsGroup || m.SessionRouteProfile != profile {
				t.Fatalf("route marker: %+v", m)
			}
		}
	}
}

// 删除或改名一个旧业务声明时，当前 def 内不再会查到重号；基线仍必须挡住线格式变化。
func TestSessionRouteUpgradeKeepsAllocatedWireKind(t *testing.T) {
	dir := t.TempDir()
	def := filepath.Join(dir, "def")
	manifest := filepath.Join(dir, "protocol_manifest.json")
	pbDir := filepath.Join(dir, "pb")
	args := []string{"-def", def, "-proto", filepath.Join(dir, "proto"), "-pb", pbDir, "-msgid", filepath.Join(dir, "msgid"), "-manifest", manifest, "-bind", "", "-robot-protocol", ""}
	writeProtocolTestFile(t, filepath.Join(dir, "go.mod"), "module example.com/test\n\ngo 1.27.0\n")
	source := filepath.Join(def, "source.go")
	run := func(sourceText, want string) {
		t.Helper()
		writeProtocolTestFile(t, source, sourceText)
		err := Run(args, io.Discard)
		if want == "" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("err=%v want %q", err, want)
		}
	}
	fixed := strings.Replace(testProtocolDef, "id=10001", "id=19774", 1)
	run(fixed, "")
	before, err := os.ReadFile(filepath.Join(pbDir, "protocol.pb.go"))
	if err != nil {
		t.Fatal(err)
	}
	route := readRouteFixture(t)
	run(route, "repurpose allocated msg id 19774")
	after, err := os.ReadFile(filepath.Join(pbDir, "protocol.pb.go"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("rejected upgrade partly rewrote PB output: %v", err)
	}
	route = strings.Replace(route, "id=19774", "id=12000", 1)
	run(route, "")
	run(route, "")
	run(strings.Replace(fixed, "id=19774", "id=12000", 1), "repurpose allocated msg id 12000")
}

func TestSessionRouteDigestScope(t *testing.T) {
	src := readRouteFixture(t)
	only := parseRouteTestDef(t, src).SessionRoute.Groups[0].Profile
	parse := func(src string) (board, fps string) {
		d := parseRouteTestDef(t, src)
		for _, g := range d.SessionRoute.Groups {
			switch g.Group {
			case "board.play/v1":
				board = g.Profile
			case fpsGroup:
				fps = g.Profile
			}
		}
		return
	}
	board, fps := parse(src + secondRoute)
	if fps != only || board == fps {
		t.Fatal("unrelated group changed FPS contract")
	}
	board2, fps2 := parse(src + strings.Replace(secondRoute, "max_body=1024", "max_body=1023", 1))
	if board2 == board || fps2 != fps {
		t.Fatal("body limit should change only its own profile")
	}
	board2, fps2 = parse(strings.Replace(src, "id=19770", "id=13770", 1) + secondRoute)
	if board2 == board || fps2 == fps {
		t.Fatal("fixed control ID must change all profiles")
	}
}

// 在消费工程编译实际生成的 Go 文件；SDK 读实际生成的 JSON，不能靠生成器自己的
// 摘要实现自证兼容。使用非缺省号和更小的帧上限，排除代码偷用了 DefaultIDs。
func TestGeneratedSessionRoutesFreezeInConsumer(t *testing.T) {
	root := t.TempDir()
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	const module = "github.com/tjbdwanghaibo/roost-core"
	writeProtocolTestFile(t, filepath.Join(root, "go.mod"), fmt.Sprintf("module test.local/route\n\ngo 1.27.0\n\nrequire %s v0.0.0\nreplace %s => %s\n", module, module, filepath.ToSlash(repo)))
	def := filepath.Join(root, "protocol", "def")
	src := strings.Replace(readRouteFixture(t), "id=19774", "id=13001", 1)
	src = strings.ReplaceAll(src, "max_body=1048576", "max_body=65536")
	writeProtocolTestFile(t, filepath.Join(def, "routes.go"), src+secondRoute)
	writeProtocolTestFile(t, filepath.Join(def, "fixed.go"), strings.Replace(testProtocolDef, "Ping(PingRequest)", "RoomAccess(PingRequest)", 1))
	protoDir := filepath.Join(root, "protocol")
	ids := filepath.Join(protoDir, "msgid")
	manifest := filepath.Join(protoDir, "protocol_manifest.json")
	if err := Run([]string{"-def", def, "-proto", filepath.Join(protoDir, "proto"), "-pb", filepath.Join(protoDir, "pb"), "-msgid", ids, "-manifest", manifest, "-bind", "", "-robot-protocol", ""}, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		FPS    sessionRoute   `json:"session_route"`
		Others []sessionRoute `json:"other_session_routes"`
	}
	if err = json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.FPS.Messages) != 7 || out.FPS.IDGroup != "game" || out.FPS.MaxFrameBody != 65536 || len(out.Others) != 1 || len(out.Others[0].Messages) != 5 || !IsGeneratedArtifact("protocol/protocol_manifest.json", raw) {
		t.Fatalf("unexpected route manifest:\n%s", raw)
	}
	writeProtocolTestFile(t, filepath.Join(ids, "freeze_test.go"), `package msgid
import("os";"testing";"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute")
func TestFreezeConsumer(t *testing.T){
 d,err:=FreezeSessionRoutes();if err!=nil{t.Fatal(err)};g,ok:=d.Group("fps.play/v1");if !ok{t.Fatal("missing FPS")};board,ok:=d.Group("board.play/v1");if !ok||board.OwnerRole!="board"||board.ReadyID!=MsgBoardReady{t.Fatal(board)}
 if _,ok:=d.Lookup(MsgRoomAccess);ok{t.Fatal("fixed Game message in route table")};input,ok:=d.Lookup(13001);if !ok||input.Direction!=sessroute.Uplink||input.MinBody!=53||input.MaxBody!=53||!input.Routed{t.Fatal(input)};push,ok:=d.Lookup(MsgFPSFrameShots);if !ok||push.Direction!=sessroute.Downlink||!push.Frame||push.MaxBody!=65536{t.Fatal(push)};ctrl,ok:=d.Lookup(MsgRouteClosed);if !ok||ctrl.Routed||ctrl.Direction!=sessroute.Downlink{t.Fatal(ctrl)}
 if _,err:=FreezeSessionRoutes(MsgFPSFrame);err==nil{t.Fatal("reserved deployment ID admitted")};controls,groups:=SessionRouteDeclarations();groups[0].Profile="wrong";if _,err:=sessroute.FreezeDirectory(controls,groups);err==nil{t.Fatal("wrong pin admitted")};if _,err:=FreezeSessionRoutes();err!=nil{t.Fatal("mutable declarations shared",err)}
 raw,err:=os.ReadFile("../protocol_manifest.json");if err!=nil{t.Fatal(err)};p,err:=sessroute.ReadFPSManifest(raw);if err!=nil||p.FPS.Profile()!=g.Profile||p.FPS.IDs().FPSInput!=13001||p.FPS.FrameLimit()!=65536||p.AccessRequest!=MsgRoomAccess||p.AccessResponse!=MsgRoomAccess{t.Fatalf("SDK did not consume the project manifest: %+v %v",p,err)}
}`)
	cmd := exec.Command("go", "test", "-count=1", "./protocol/msgid")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOWORK=off", "GOTOOLCHAIN=local", "GOFLAGS=-mod=mod", "GOPROXY=off", "GOSUMDB=off")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated consumer: %v\n%s", err, output)
	}
}
