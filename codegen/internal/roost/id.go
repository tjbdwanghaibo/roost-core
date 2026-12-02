package roost

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	codeerr "github.com/tjbdwanghaibo/roost-core/codegen/internal/errcode"
)

var markerIDPattern = regexp.MustCompile(`//(?:roost|cube):(msg|push|entity|component|errcode)[^\n]*\b(id|kind|type|code)=([0-9]+)`)

// entityMarkerLinePattern 取出每一行实体标记；entityKindRefPattern 取标记里 entityKind= 引用的本包常量名。
var (
	entityMarkerLinePattern = regexp.MustCompile(`//(?:roost|cube):entity\b[^\n]*`)
	entityKindRefPattern    = regexp.MustCompile(`\bentityKind=([A-Za-z_][A-Za-z0-9_]*)(?:\s|$)`)
)

type IDUse struct {
	Kind string
	ID   int64
	File string
}

func ScanIDs(root string) ([]IDUse, error) {
	var uses []IDUse
	constsByDir := map[string]map[string]int64{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", "vendor", "bin", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// 实体标记没写 id= 时，注册用的是 entityKind= 常量的值；这个值同样占着 Kind，
		// 否则伴生分号会分到它，启动注册时才以 duplicate entity builder panic。
		for _, line := range entityMarkerLinePattern.FindAll(raw, -1) {
			if markerIDPattern.Match(line) {
				continue
			}
			ref := entityKindRefPattern.FindSubmatch(line)
			if ref == nil {
				continue
			}
			dir := filepath.Dir(path)
			consts, ok := constsByDir[dir]
			if !ok {
				consts = integerConsts(dir)
				constsByDir[dir] = consts
			}
			if id, ok := consts[string(ref[1])]; ok {
				rel, _ := filepath.Rel(root, path)
				uses = append(uses, IDUse{Kind: "entity", ID: id, File: filepath.ToSlash(rel)})
			}
		}
		for _, match := range markerIDPattern.FindAllSubmatch(raw, -1) {
			id, _ := strconv.ParseInt(string(match[3]), 10, 64)
			kind := string(match[1])
			if kind == "msg" || kind == "push" {
				kind = "protocol"
			}
			rel, _ := filepath.Rel(root, path)
			uses = append(uses, IDUse{Kind: kind, ID: id, File: filepath.ToSlash(rel)})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// error codes are read by the errcode generator's own
	// AST scan. A regex here used to miss `ec.Define(…)` under an aliased
	// import (so roost id next / roost add errcode handed out a code that
	// generation then rejected as a duplicate) and count `errcode.Define(…`
	// inside comments and strings (so roost id check reported duplicates that
	// do not exist).
	defs, err := codeerr.ScanDefinitions(root)
	if err != nil {
		return nil, fmt.Errorf("scan errcode definitions: %w", err)
	}
	for _, def := range defs {
		uses = append(uses, IDUse{Kind: "errcode", ID: int64(def.Code), File: def.File})
	}
	// 删除伴生声明不会回收 kind。仍在使用的生成定义只计一次；别的类型若占了保留号，CheckIDs 报冲突。
	companions, err := readCompanionManifest(root)
	if err != nil {
		return nil, err
	}
	for _, allocation := range companions.Kinds {
		active := false
		for _, use := range uses {
			if use.Kind == "entity" && use.ID == allocation.Kind && use.File == allocation.File {
				active = true
				break
			}
		}
		if !active {
			uses = append(uses, IDUse{Kind: "entity", ID: allocation.Kind, File: companionManifestPath})
		}
	}
	sort.Slice(uses, func(i, j int) bool {
		if uses[i].Kind == uses[j].Kind {
			return uses[i].ID < uses[j].ID
		}
		return uses[i].Kind < uses[j].Kind
	})
	return uses, err
}

func CheckIDs(root string, m Manifest) error {
	uses, err := ScanIDs(root)
	if err != nil {
		return err
	}
	seen := map[string]IDUse{}
	var joined error
	for _, use := range uses {
		key := fmt.Sprintf("%s:%d", use.Kind, use.ID)
		if previous, ok := seen[key]; ok {
			joined = errors.Join(joined, fmt.Errorf("duplicate %s id %d: %s and %s", use.Kind, use.ID, previous.File, use.File))
		} else {
			seen[key] = use
		}
		space, ok := m.IDs[use.Kind]
		if ok && !idInConfiguredSpace(space, use.ID) {
			joined = errors.Join(joined, fmt.Errorf("%s id %d in %s is outside every configured range", use.Kind, use.ID, use.File))
		}
	}
	return joined
}

func idInConfiguredSpace(space IDSpace, id int64) bool {
	if space.Min > 0 && id >= space.Min && id <= space.Max {
		return true
	}
	for _, configured := range space.Groups {
		if id >= configured.Min && id <= configured.Max {
			return true
		}
	}
	return false
}

func NextID(root string, m Manifest, kind, group string) (int64, error) {
	space, ok := m.IDs[kind]
	if !ok {
		return 0, fmt.Errorf("id space %q is not configured", kind)
	}
	rangeSpec := IDRange{Min: space.Min, Max: space.Max}
	if group != "" {
		var exists bool
		rangeSpec, exists = space.Groups[group]
		if !exists {
			return 0, fmt.Errorf("id group %q is not configured for %s", group, kind)
		}
	}
	if rangeSpec.Min <= 0 || rangeSpec.Max < rangeSpec.Min {
		return 0, fmt.Errorf("id space %s has no usable range", kind)
	}
	uses, err := ScanIDs(root)
	if err != nil {
		return 0, err
	}
	used := map[int64]bool{}
	for _, use := range uses {
		if use.Kind == kind {
			used[use.ID] = true
		}
	}
	for id := rangeSpec.Min; id <= rangeSpec.Max; id++ {
		if !used[id] {
			return id, nil
		}
	}
	return 0, fmt.Errorf("id space %s is exhausted", kind)
}

// integerConsts 读出目录里非测试 Go 文件的整数常量：字面量、类型转换包着的字面量（entity.EntityKind(3)）、
// 同包已求出的常量，以及 const 块里的 iota（含省略表达式的续行）。别的写法求不出值就不登记；
// 这类标记请在 //roost:entity 上显式写 id=。读文件或解析失败也只当作没有常量，语法错误由编译与生成器报告。
func integerConsts(dir string) map[string]int64 {
	values := map[string]int64{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return values
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			var previous []ast.Expr
			for iota, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				exprs := value.Values
				if len(exprs) == 0 {
					exprs = previous
				} else {
					previous = exprs
				}
				for i, ident := range value.Names {
					if i >= len(exprs) {
						break
					}
					if v, ok := evalIntConst(exprs[i], int64(iota), values); ok {
						values[ident.Name] = v
					}
				}
			}
		}
	}
	return values
}

func evalIntConst(expr ast.Expr, iota int64, known map[string]int64) (int64, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return 0, false
		}
		v, err := strconv.ParseInt(e.Value, 0, 64)
		return v, err == nil
	case *ast.ParenExpr:
		return evalIntConst(e.X, iota, known)
	case *ast.Ident:
		if e.Name == "iota" {
			return iota, true
		}
		v, ok := known[e.Name]
		return v, ok
	case *ast.CallExpr:
		if len(e.Args) != 1 {
			return 0, false
		}
		switch e.Fun.(type) {
		case *ast.Ident, *ast.SelectorExpr:
			return evalIntConst(e.Args[0], iota, known)
		}
		return 0, false
	case *ast.BinaryExpr:
		x, ok := evalIntConst(e.X, iota, known)
		if !ok {
			return 0, false
		}
		y, ok := evalIntConst(e.Y, iota, known)
		if !ok {
			return 0, false
		}
		switch e.Op {
		case token.ADD:
			return x + y, true
		case token.SUB:
			return x - y, true
		case token.MUL:
			return x * y, true
		}
	}
	return 0, false
}
