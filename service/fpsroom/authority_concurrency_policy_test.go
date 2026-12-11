package fpsroom_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FPS 业务启动点的静态回归，不扫描 core 池内部、Go runtime、外部 Recast 或测试夹具。
// 拒绝绕过 core 生命周期的 go/fn、WaitGroup.Go、errgroup.Go 等新入口；
// TryGo 是 core I/O 选择之一，其并发上限另由饱和、panic、关停测试验证。
func TestAuthorityNoDirectGoroutineLaunch(t *testing.T) {
	root := "../.."
	groups := []string{"service/fpsroom", "gameplay/fpsarena", "gameplay/fpsrep", "gameplay/navasset", "gameplay/navbake", "gameplay/navmanager", "cmd/fpsarena", "cmd/navtool", "internal/fpsarenacheck"}
	// A server-only checkout ships neither Unity consumer. If *any* part of the
	// client project/Go hosts is installed, require and audit BOTH consumers.
	const client = "client/fps-arena-unity/"
	for _, marker := range []string{"ProjectSettings/ProjectVersion.txt", "Host", "Tools/navatlas"} {
		if _, err := os.Stat(filepath.Join(root, client, marker)); err == nil {
			groups = append(groups, client+"Host", client+"Tools/navatlas")
			break
		} else if !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	total := 0
	fset := token.NewFileSet()
	for _, g := range groups {
		n := 0
		err := filepath.WalkDir(filepath.Join(root, g), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && d.Name() == "testdata" {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(d.Name(), ".go") || strings.HasSuffix(d.Name(), "_test.go") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, 0)
			if err != nil {
				return err
			}
			n++
			ast.Inspect(f, func(node ast.Node) bool {
				switch v := node.(type) {
				case *ast.GoStmt:
					t.Errorf("%s: FPS runtime must dispatch through a bounded core lane", fset.Position(v.Pos()))
				case *ast.SelectorExpr:
					if v.Sel.Name == "Go" {
						t.Errorf("%s: direct .Go launch; use a managed core lane", fset.Position(v.Pos()))
					}
				case *ast.ImportSpec:
					if strings.Trim(v.Path.Value, "\"") == "golang.org/x/sync/errgroup" {
						t.Errorf("%s: errgroup is not a core pool", fset.Position(v.Pos()))
					}
				}
				return true
			})
			return nil
		})
		if err != nil || n == 0 {
			t.Fatalf("incomplete concurrency audit %s: files=%d, err=%v", g, n, err)
		}
		total += n
	}
	t.Logf("AST audited %d non-test Go files in %d runtime/tool roots", total, len(groups))
}
