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
	// Alternate 表示这个号只是 entityKind= 常量可能的取值之一：常量按构建目标分文件声明、各处取值不同，
	// 或与同一行的 id= 不一致。它照样占号，分新号时要避开；两个这样的号相同不算重复，
	// 因为它们未必出现在同一个构建目标上，那种重复由生成的 registry 在编译期报出。
	Alternate bool
}

func ScanIDs(root string) ([]IDUse, error) {
	var uses []IDUse
	constsByDir := map[string]map[string][]int64{}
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
		// 注册用的是 entityKind= 常量的值，id= 只是把这个值写给扫描看。常量的每个取值都占着 Kind，
		// 否则伴生分号会分到它，那个构建目标上 registry 编译失败（旧工程是启动注册时 panic）。
		// 写了 id= 也要看常量：常量在别的构建目标上可以是另一个值。与 id= 相同的取值由下面按 id= 登记。
		for _, line := range entityMarkerLinePattern.FindAll(raw, -1) {
			ref := entityKindRefPattern.FindSubmatch(line)
			if ref == nil {
				continue
			}
			declared, hasID := int64(0), false
			if match := markerIDPattern.FindSubmatch(line); match != nil {
				declared, _ = strconv.ParseInt(string(match[3]), 10, 64)
				hasID = true
			}
			dir := filepath.Dir(path)
			consts, ok := constsByDir[dir]
			if !ok {
				consts = integerConsts(dir)
				constsByDir[dir] = consts
			}
			values := consts[string(ref[1])]
			rel, _ := filepath.Rel(root, path)
			for _, id := range values {
				if hasID && id == declared {
					continue
				}
				uses = append(uses, IDUse{Kind: "entity", ID: id, File: filepath.ToSlash(rel), Alternate: hasID || len(values) > 1})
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
		if previous, ok := seen[key]; !ok {
			seen[key] = use
		} else if !previous.Alternate || !use.Alternate {
			joined = errors.Join(joined, fmt.Errorf("duplicate %s id %d: %s and %s", use.Kind, use.ID, previous.File, use.File))
			if previous.Alternate {
				seen[key] = use
			}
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

// maxConstValues 限制一个常量登记多少个取值；正常工程每个构建目标一个值，远小于它。
const maxConstValues = 32

type constSpec struct {
	expr ast.Expr
	iota int64
}

// integerConsts 读出目录里非测试 Go 文件的整数常量：字面量、类型转换包着的字面量（entity.EntityKind(3)）、
// 同包别的常量（声明在前在后都可以）、加减乘，以及 const 块里的 iota（含省略表达式的续行）。
// 同名常量可以在按构建约束分开的文件里各声明一次，这里不挑构建目标，每个声明的值都登记，按升序返回。
// 别的写法（引用别的包、函数调用、移位等）求不出值就不登记；这类标记请在 //roost:entity 上显式写 id=。
// 读文件或解析失败也只当作没有常量，语法错误由编译与生成器报告。
func integerConsts(dir string) map[string][]int64 {
	values := map[string][]int64{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return values
	}
	fset := token.NewFileSet()
	specs := map[string][]constSpec{}
	var names []string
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
					if _, seen := specs[ident.Name]; !seen {
						names = append(names, ident.Name)
					}
					specs[ident.Name] = append(specs[ident.Name], constSpec{expr: exprs[i], iota: int64(iota)})
				}
			}
		}
	}
	// 引用的常量可能声明在后面或别的文件里：反复求值到不再多出新值。合法的 Go 常量没有环，
	// 轮数不会超过常量个数；写错成环的声明靠轮数和取值个数的上限停下。
	for round := 0; round <= len(names); round++ {
		grew := false
		for _, name := range names {
			for _, spec := range specs[name] {
				found, ok := evalIntConst(spec.expr, spec.iota, values)
				if !ok {
					continue
				}
				for _, v := range found {
					if len(values[name]) < maxConstValues && !containsInt64(values[name], v) {
						values[name] = append(values[name], v)
						grew = true
					}
				}
			}
		}
		if !grew {
			break
		}
	}
	for name := range values {
		sort.Slice(values[name], func(i, j int) bool { return values[name][i] < values[name][j] })
	}
	return values
}

func containsInt64(values []int64, v int64) bool {
	for _, existing := range values {
		if existing == v {
			return true
		}
	}
	return false
}

// evalIntConst 给出表达式可能的取值：引用的常量有几个取值，结果就按每种组合各算一个。
func evalIntConst(expr ast.Expr, iota int64, known map[string][]int64) ([]int64, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.INT {
			return nil, false
		}
		v, err := strconv.ParseInt(e.Value, 0, 64)
		return []int64{v}, err == nil
	case *ast.ParenExpr:
		return evalIntConst(e.X, iota, known)
	case *ast.Ident:
		if e.Name == "iota" {
			return []int64{iota}, true
		}
		v, ok := known[e.Name]
		return v, ok && len(v) > 0
	case *ast.CallExpr:
		if len(e.Args) != 1 {
			return nil, false
		}
		switch e.Fun.(type) {
		case *ast.Ident, *ast.SelectorExpr:
			return evalIntConst(e.Args[0], iota, known)
		}
		return nil, false
	case *ast.BinaryExpr:
		xs, ok := evalIntConst(e.X, iota, known)
		if !ok {
			return nil, false
		}
		ys, ok := evalIntConst(e.Y, iota, known)
		if !ok {
			return nil, false
		}
		var out []int64
		for _, x := range xs {
			for _, y := range ys {
				var v int64
				switch e.Op {
				case token.ADD:
					v = x + y
				case token.SUB:
					v = x - y
				case token.MUL:
					v = x * y
				default:
					return nil, false
				}
				if len(out) < maxConstValues && !containsInt64(out, v) {
					out = append(out, v)
				}
			}
		}
		return out, true
	}
	return nil, false
}
