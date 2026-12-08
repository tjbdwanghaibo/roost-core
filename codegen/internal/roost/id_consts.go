package roost

import (
	"bytes"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// constValue 是常量的一个取值，以及取这个值的构建目标（如 "linux/amd64"、"linux/amd64 +dev"）。
type constValue struct {
	Value   int64
	Targets []string
}

// constReading 是一个包级常量在各构建目标上读到的结果。
// Unread 列出声明了这个常量、却读不出整数值的构建目标：引用了别的包的常量、调用了函数、
// 同一目标上声明了两次，或这个目录的构建配置枚举不完。只要 Unread 非空，就不能说 Values 是全部取值。
type constReading struct {
	Values []constValue
	Unread []string
}

// exact 在每个声明了它的构建目标上都读出同一个值时返回这个值。
func (r constReading) exact() (int64, bool) {
	if len(r.Values) != 1 || len(r.Unread) > 0 {
		return 0, false
	}
	return r.Values[0].Value, true
}

// maxConstTargets 限制一个目录枚举多少种构建配置；超过时只读本机配置，并把每个常量记成还有读不到的目标。
const maxConstTargets = 256

// 分号只关心文件名后缀和构建约束里出现过的系统与架构，这两张表只用来认出它们，并挑一个“没被提到的”代表其余目标。
var (
	constGOOS   = []string{"linux", "windows", "darwin", "freebsd", "android", "ios", "js", "wasip1", "netbsd", "openbsd", "dragonfly", "solaris", "illumos", "aix", "plan9"}
	constGOARCH = []string{"amd64", "386", "arm64", "arm", "wasm", "riscv64", "loong64", "ppc64", "ppc64le", "mips", "mipsle", "mips64", "mips64le", "s390x"}
)

type constFile struct {
	name string
	src  []byte
	// ast 只留 import、const 和 type 声明：求常量值用不到变量和函数，留着只会让伪造的导入类型参与无关的检查。
	ast *ast.File
}

type constTarget struct {
	goos, goarch string
	tags         []string
}

func (t constTarget) label() string {
	if len(t.tags) == 0 {
		return t.goos + "/" + t.goarch
	}
	return t.goos + "/" + t.goarch + " +" + strings.Join(t.tags, ",")
}

// integerConsts 读出目录里非测试 Go 文件的包级整数常量，按构建目标分别求值。
//
// 同名常量可以在按构建约束分开的文件里各声明一次，被它引用的常量也一样。这里先按文件名后缀和
// //go:build 约束里出现的系统、架构、自定义标签列出构建配置，每种配置只取它会编译的文件，
// 再交给 go/types 求值，所以一个目标上的值只由这个目标上的声明算出，不会把两个目标的操作数拼在一起。
// 表达式的写法以编译器为准（字面量、类型转换、iota、同包常量、算术与移位等）。
//
// 别的包不加载。roost-core 的 entity.EntityKind 与 entity.EntityCategory 是已知的无符号 8 位，按真实类型算，
// 框架的几个分类常量（entity.EntityCategoryWorld 等）按真实取值算。
// 其余 import 进来的类型不知道底层是什么：它可以是转换的目标、常量的类型，值可以整个传给别的常量，
// 但拿这种类型的值做任何运算（取反、除法的结果都取决于符号、宽度、是不是整数），结果一律记进 Unread，
// 不当成确定的数。引用别的包的常量或函数同样读不出。用到 unsafe 的目录整体记成读不全。
// 这类标记请在 //roost:entity 上写 id=。读文件失败只当作没有常量。
func integerConsts(dir string) map[string]constReading {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	fset := token.NewFileSet()
	var files []constFile
	sources := map[string][]byte{}
	goos, goarch, tags := map[string]bool{}, map[string]bool{}, map[string]bool{}
	// unreadable 非空时，这个目录有枚举不到或读不了的构建配置，说明原因。
	unreadable := ""
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		sources[filepath.Join(dir, name)] = src
		if !collectBuildTags(name, src, goos, goarch, tags) {
			unreadable = "builds selected by a Go version constraint"
		}
		parsed, err := parser.ParseFile(fset, filepath.Join(dir, name), src, parser.SkipObjectResolution)
		if err != nil {
			unreadable = "a file that does not parse (" + name + ")"
			continue
		}
		if keepConstDecls(parsed) {
			unreadable = "constants computed with unsafe"
		}
		files = append(files, constFile{name: name, src: src, ast: parsed})
	}
	if len(files) == 0 {
		return nil
	}

	host := constTarget{goos: build.Default.GOOS, goarch: build.Default.GOARCH}
	systems := constAxis(host.goos, goos, constGOOS)
	// 没有任何约束的常量也可能随字长变（^uint(0) >> 63 这类写法），所以 32 位和 64 位各看一次。
	archs := constAxis(host.goarch, goarch, constGOARCH, "amd64", "386")
	custom := make([]string, 0, len(tags))
	for tag := range tags {
		custom = append(custom, tag)
	}
	sort.Strings(custom)
	targets := []constTarget{host}
	if len(custom) > 8 || len(systems)*len(archs)*(1<<len(custom)) > maxConstTargets {
		unreadable = "more build tag combinations than are enumerated"
	} else {
		targets = targets[:0]
		for _, system := range systems {
			for _, arch := range archs {
				for mask := 0; mask < 1<<len(custom); mask++ {
					target := constTarget{goos: system, goarch: arch}
					for i, tag := range custom {
						if mask&(1<<i) != 0 {
							target.tags = append(target.tags, tag)
						}
					}
					targets = append(targets, target)
				}
			}
		}
	}

	importer := newConstImporter(files)
	type outcome struct {
		value int64
		known bool
	}
	// 许多构建配置选中的文件相同、字长也相同，它们的结果一样，只求一次；标签用最先遇到的那个配置。
	evaluated := map[string]map[string]outcome{}
	var order []string
	labels := map[string]string{}
	for _, target := range targets {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH = target.goos, target.goarch
		ctx.BuildTags = nil
		ctx.CgoEnabled = false
		for _, tag := range target.tags {
			if tag == "cgo" {
				ctx.CgoEnabled = true
			} else {
				ctx.BuildTags = append(ctx.BuildTags, tag)
			}
		}
		ctx.OpenFile = func(path string) (io.ReadCloser, error) {
			if src, ok := sources[path]; ok {
				return io.NopCloser(bytes.NewReader(src)), nil
			}
			return os.Open(path)
		}
		var selected []*ast.File
		var key strings.Builder
		for _, file := range files {
			if match, err := ctx.MatchFile(dir, file.name); err != nil || !match {
				continue
			}
			selected = append(selected, file.ast)
			key.WriteString(file.name)
			key.WriteByte(0)
		}
		sizes := types.SizesFor("gc", target.goarch)
		if sizes == nil {
			sizes = types.SizesFor("gc", "amd64")
		}
		key.WriteString(strconv.FormatInt(sizes.Sizeof(types.Typ[types.Uintptr]), 10))
		if _, done := evaluated[key.String()]; done {
			continue
		}
		declared := map[string]int{}
		for _, file := range selected {
			for _, decl := range file.Decls {
				gen := decl.(*ast.GenDecl)
				if gen.Tok != token.CONST {
					continue
				}
				for _, spec := range gen.Specs {
					for _, ident := range spec.(*ast.ValueSpec).Names {
						if ident.Name != "_" {
							declared[ident.Name]++
						}
					}
				}
			}
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
		pkg := checkConstDecls(dir, fset, selected, importer, sizes, info)
		guessed := constsComputedOnOpaqueTypes(selected, info, importer.opaque)
		results := map[string]outcome{}
		for name, count := range declared {
			results[name] = outcome{}
			if count != 1 || pkg == nil || guessed[name] {
				continue
			}
			c, ok := pkg.Scope().Lookup(name).(*types.Const)
			if !ok {
				continue
			}
			// Kind 没有负数，负数当作读不出。
			if v, exact := constant.Int64Val(constant.ToInt(c.Val())); exact && v >= 0 {
				results[name] = outcome{value: v, known: true}
			}
		}
		evaluated[key.String()] = results
		labels[key.String()] = target.label()
		order = append(order, key.String())
	}

	readings := map[string]constReading{}
	for _, key := range order {
		for name, result := range evaluated[key] {
			reading := readings[name]
			if !result.known {
				reading.Unread = append(reading.Unread, labels[key])
				readings[name] = reading
				continue
			}
			found := false
			for i := range reading.Values {
				if reading.Values[i].Value == result.value {
					reading.Values[i].Targets = append(reading.Values[i].Targets, labels[key])
					found = true
				}
			}
			if !found {
				reading.Values = append(reading.Values, constValue{Value: result.value, Targets: []string{labels[key]}})
			}
			readings[name] = reading
		}
	}
	for name, reading := range readings {
		sort.Slice(reading.Values, func(i, j int) bool { return reading.Values[i].Value < reading.Values[j].Value })
		if unreadable != "" {
			reading.Unread = append(reading.Unread, unreadable)
		}
		readings[name] = reading
	}
	return readings
}

// checkConstDecls 对一种构建配置选中的声明做类型检查。别的包是伪造的，报错在意料之中，一律忽略；
// 检查器若在残缺的输入上崩溃，当作这个配置读不出，不让分号把整次生成带崩。
func checkConstDecls(dir string, fset *token.FileSet, files []*ast.File, importer types.Importer, sizes types.Sizes, info *types.Info) (pkg *types.Package) {
	defer func() {
		if recover() != nil {
			pkg = nil
		}
	}()
	conf := types.Config{Importer: importer, Sizes: sizes, FakeImportC: true, Error: func(error) {}}
	pkg, _ = conf.Check(dir, fset, files, info)
	return pkg
}

// constsComputedOnOpaqueTypes 找出取值不能当真的常量：表达式里有运算符作用在不透明类型的值上，
// 或引用了这样的常量。不透明类型是别的包里底层未知的类型，以及本包建立在它们之上的类型（type local other.T）。
func constsComputedOnOpaqueTypes(files []*ast.File, info *types.Info, imported map[*types.TypeName]bool) map[string]bool {
	opaque := map[*types.TypeName]bool{}
	for name := range imported {
		opaque[name] = true
	}
	mentionsOpaque := func(expr ast.Expr) bool {
		found := false
		ast.Inspect(expr, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok {
				if name, ok := info.Uses[ident].(*types.TypeName); ok && opaque[name] {
					found = true
				}
			}
			return !found
		})
		return found
	}
	for grew := true; grew; {
		grew = false
		for _, file := range files {
			for _, decl := range file.Decls {
				gen := decl.(*ast.GenDecl)
				if gen.Tok != token.TYPE {
					continue
				}
				for _, spec := range gen.Specs {
					spec := spec.(*ast.TypeSpec)
					name, ok := info.Defs[spec.Name].(*types.TypeName)
					if ok && !opaque[name] && mentionsOpaque(spec.Type) {
						opaque[name] = true
						grew = true
					}
				}
			}
		}
	}
	isOpaque := func(expr ast.Expr) bool {
		named, ok := types.Unalias(info.TypeOf(expr)).(*types.Named)
		return ok && opaque[named.Obj()]
	}

	guessed := map[string]bool{}
	uses := map[string][]string{}
	for _, file := range files {
		for _, decl := range file.Decls {
			gen := decl.(*ast.GenDecl)
			if gen.Tok != token.CONST {
				continue
			}
			var previous []ast.Expr
			for _, spec := range gen.Specs {
				spec := spec.(*ast.ValueSpec)
				exprs := spec.Values
				if len(exprs) == 0 {
					exprs = previous
				} else {
					previous = exprs
				}
				for i, ident := range spec.Names {
					if i >= len(exprs) {
						break
					}
					ast.Inspect(exprs[i], func(n ast.Node) bool {
						switch n := n.(type) {
						case *ast.UnaryExpr:
							if isOpaque(n.X) {
								guessed[ident.Name] = true
							}
						case *ast.BinaryExpr:
							if isOpaque(n.X) || isOpaque(n.Y) {
								guessed[ident.Name] = true
							}
						case *ast.Ident:
							if used, ok := info.Uses[n].(*types.Const); ok && used.Pkg() != nil && used.Parent() == used.Pkg().Scope() {
								uses[ident.Name] = append(uses[ident.Name], used.Name())
							}
						}
						return true
					})
				}
			}
		}
	}
	for grew := true; grew; {
		grew = false
		for name, used := range uses {
			if guessed[name] {
				continue
			}
			for _, other := range used {
				if guessed[other] {
					guessed[name] = true
					grew = true
					break
				}
			}
		}
	}
	return guessed
}

// collectBuildTags 把文件名后缀和构建约束里出现的系统、架构、自定义标签记下来。
// 约束里出现 Go 版本标签时返回 false：哪个版本的工具链来编译，这里无从知道。
func collectBuildTags(name string, src []byte, goos, goarch, tags map[string]bool) bool {
	classify := func(tag string) bool {
		switch {
		case containsString(constGOOS, tag):
			goos[tag] = true
		case containsString(constGOARCH, tag):
			goarch[tag] = true
		case tag == "unix":
			// unix 覆盖多个系统：各放一个进枚举，约束的两边就都有代表。
			goos["linux"], goos["windows"] = true, true
		case tag == "ignore", tag == "gc", tag == "gccgo":
			// ignore 约定为永不编译；编译器标签不随目标变。
		case strings.HasPrefix(tag, "go1."):
			return false
		default:
			tags[tag] = true
		}
		return true
	}
	parts := strings.Split(strings.TrimSuffix(name, ".go"), "_")
	for _, part := range parts[1:] {
		if containsString(constGOOS, part) || containsString(constGOARCH, part) {
			classify(part)
		}
	}
	complete := true
	for _, line := range strings.Split(string(src), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "package ") {
			break
		}
		if !constraint.IsGoBuild(line) && !constraint.IsPlusBuild(line) {
			continue
		}
		expr, err := constraint.Parse(line)
		if err != nil {
			continue
		}
		var walk func(constraint.Expr)
		walk = func(e constraint.Expr) {
			switch e := e.(type) {
			case *constraint.AndExpr:
				walk(e.X)
				walk(e.Y)
			case *constraint.OrExpr:
				walk(e.X)
				walk(e.Y)
			case *constraint.NotExpr:
				walk(e.X)
			case *constraint.TagExpr:
				if !classify(e.Tag) {
					complete = false
				}
			}
		}
		walk(expr)
	}
	return complete
}

// constAxis 给出一条轴上要看的取值：本机的、被提到的、always 里的，
// 以及一个没被提到的（本机的已被提到时），它代表 !linux 这类约束的另一边。
func constAxis(host string, mentioned map[string]bool, known []string, always ...string) []string {
	axis := []string{host}
	add := func(value string) {
		if !containsString(axis, value) {
			axis = append(axis, value)
		}
	}
	for _, value := range known {
		if mentioned[value] {
			add(value)
		}
	}
	for _, value := range always {
		add(value)
	}
	if mentioned[host] {
		for _, value := range known {
			if !mentioned[value] {
				add(value)
				break
			}
		}
	}
	return axis
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// keepConstDecls 把文件裁到只剩 import、const 和 type 声明（常量可以用本包声明的类型），并报告常量表达式里有没有用到 unsafe。
func keepConstDecls(file *ast.File) (usesUnsafe bool) {
	unsafeNames := map[string]bool{}
	for _, spec := range file.Imports {
		if p, _ := strconv.Unquote(spec.Path.Value); p == "unsafe" {
			name := "unsafe"
			if spec.Name != nil {
				name = spec.Name.Name
			}
			unsafeNames[name] = true
		}
	}
	kept := file.Decls[:0]
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok == token.VAR {
			continue
		}
		kept = append(kept, gen)
		if gen.Tok == token.CONST {
			ast.Inspect(gen, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && unsafeNames[x.Name] {
						usesUnsafe = true
					}
				}
				return true
			})
		}
	}
	file.Decls = kept
	// 注释里的 cgo 前言等与求值无关，裁掉后也不该再挂在文件上。
	file.Comments = nil
	return usesUnsafe
}

// constImporter 不加载真实的包：常量声明里用到的每个导入名字都登记成一个类型。
// roost-core 的 entity.EntityKind、entity.EntityCategory 用真实的底层类型，框架的分类常量用真实取值
// （TestKindTypeMatchesTheFramework、TestCategoryConstantsMatchTheFramework 对着框架源码核对）；
// 其余的底层类型未知，记进 opaque，先用 int64 占位让转换和赋值通得过，对它们做运算得到的值不采用。
type constImporter struct {
	packages map[string]*types.Package
	opaque   map[*types.TypeName]bool
}

func newConstImporter(files []constFile) constImporter {
	names := map[string]map[string]bool{}
	for _, file := range files {
		local := map[string]string{}
		for _, spec := range file.ast.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				continue
			}
			name := importedPackageName(p)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			local[name] = p
			if names[p] == nil {
				names[p] = map[string]bool{}
			}
		}
		ast.Inspect(file.ast, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if x, ok := sel.X.(*ast.Ident); ok {
					if p, ok := local[x.Name]; ok {
						names[p][sel.Sel.Name] = true
					}
				}
			}
			return true
		})
	}
	importer := constImporter{packages: map[string]*types.Package{}, opaque: map[*types.TypeName]bool{}}
	for p, selected := range names {
		pkg := types.NewPackage(p, importedPackageName(p))
		if p == coreEntityImport {
			// 分类写进 EntityID 的低两位，实体包里的分类常量多半就是照着框架的常量定的，
			// 所以分类类型和框架那几个分类常量按真实取值给出（TestCategoryConstantsMatchTheFramework 核对）。
			category := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "EntityCategory", nil), types.Typ[types.Uint8], nil)
			pkg.Scope().Insert(category.Obj())
			for name, value := range frameworkCategories {
				pkg.Scope().Insert(types.NewConst(token.NoPos, pkg, name, category, constant.MakeInt64(value)))
			}
		}
		for name := range selected {
			if pkg.Scope().Lookup(name) != nil {
				continue
			}
			obj := types.NewTypeName(token.NoPos, pkg, name, nil)
			if p == coreEntityImport && name == "EntityKind" {
				types.NewNamed(obj, types.Typ[types.Uint8], nil)
			} else {
				types.NewNamed(obj, types.Typ[types.Int64], nil)
				importer.opaque[obj] = true
			}
			pkg.Scope().Insert(obj)
		}
		pkg.MarkComplete()
		importer.packages[p] = pkg
	}
	return importer
}

func (i constImporter) Import(p string) (*types.Package, error) {
	if pkg, ok := i.packages[p]; ok {
		return pkg, nil
	}
	pkg := types.NewPackage(p, importedPackageName(p))
	pkg.MarkComplete()
	return pkg, nil
}

// importedPackageName 按导入路径猜包名：最后一段，末段是 v2 这类版本号时取前一段。
// 猜错只会让那个包的名字解析不到，引用它的常量记成读不出。
func importedPackageName(importPath string) string {
	name := path.Base(importPath)
	if len(name) > 1 && name[0] == 'v' && strings.Trim(name[1:], "0123456789") == "" {
		name = path.Base(path.Dir(importPath))
	}
	return name
}
