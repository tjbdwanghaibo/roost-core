// Command navtool 校验 Unity 编辑器导出的离线导航包，在 Go 进程中查询跨面走廊。
// 不启动网络服务。inspect/route 只读离线包；edit 从原始几何经独立后台 Recast 重烘并演示 CAS。
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
)

const usage = `navtool inspect MAP.nav.json
navtool route MAP.nav.json -from X,Y,Z -to X,Y,Z [-vertical 0.5]
navtool edit MAP.navsource.json -helper /abs/roost-navbake (-remove OBJECT_ID | -put OBJECT.json) -from X,Y,Z -to X,Y,Z [-vertical 0.5]
Coordinates are world-space metres, Y-up. Exit: 0 success; 1 bad file/options/bake; 3 no route/projection (edit: in any reported query).`

func point(s string) (navasset.Vec3, error) {
	fields := strings.Split(s, ",")
	if len(fields) != 3 {
		return navasset.Vec3{}, fmt.Errorf("expected X,Y,Z: %q", s)
	}
	var xyz [3]float64
	for i, v := range fields {
		n, e := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if e != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return navasset.Vec3{}, fmt.Errorf("invalid coordinate: %q", v)
		}
		xyz[i] = n
	}
	return navasset.Vec3{X: xyz[0], Y: xyz[1], Z: xyz[2]}, nil
}
func output(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(v)
}
func run(args []string, out, diagnostic io.Writer) int {
	fail := func(e error) int { fmt.Fprintln(diagnostic, e); return 1 }
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(out, usage)
		return 0
	}
	if len(args) > 0 && args[0] == "edit" {
		complete, e := managedEdit(args[1:], out)
		if e != nil {
			return fail(e)
		}
		if !complete {
			return 3
		}
		return 0
	}
	if len(args) < 2 || args[0] != "inspect" && args[0] != "route" {
		return fail(errors.New(usage))
	}
	cmd, file := args[0], args[1]
	var from, to navasset.Vec3
	var tol float64
	if cmd == "route" {
		f := flag.NewFlagSet("route", flag.ContinueOnError)
		f.SetOutput(io.Discard)
		var a, b string
		f.StringVar(&a, "from", "", "X,Y,Z")
		f.StringVar(&b, "to", "", "X,Y,Z")
		f.Float64Var(&tol, "vertical", .5, "maximum vertical projection distance in metres")
		if e := f.Parse(args[2:]); e != nil {
			return fail(e)
		}
		if f.NArg() != 0 || tol < 0 || math.IsNaN(tol) || math.IsInf(tol, 0) {
			return fail(errors.New(usage))
		}
		var e error
		from, e = point(a)
		if e != nil {
			return fail(e)
		}
		to, e = point(b)
		if e != nil {
			return fail(e)
		}
	} else if len(args) != 2 {
		return fail(errors.New(usage))
	}
	input, e := os.Open(file)
	if e != nil {
		return fail(e)
	}
	defer input.Close()
	m, e := navasset.Load(input)
	if e != nil {
		return fail(e)
	}
	if cmd == "inspect" {
		if e = output(out, m.Info()); e != nil {
			return fail(e)
		}
		return 0
	}
	route, e := m.Route(from, to, tol)
	if e != nil {
		status := ""
		switch {
		case errors.Is(e, navasset.ErrNoPath):
			status = "no_path"
		case errors.Is(e, navasset.ErrOutsideMesh):
			status = "outside_mesh"
		case errors.Is(e, navasset.ErrAmbiguous):
			status = "ambiguous_height"
		default:
			return fail(e)
		}
		if e = output(out, struct {
			Status string `json:"status"`
		}{status}); e != nil {
			return fail(e)
		}
		return 3
	}
	if e = output(out, struct {
		Status string `json:"status"`
		navasset.RouteResult
	}{"complete", route}); e != nil {
		return fail(e)
	}
	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
