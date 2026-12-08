package roost

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// `roost id next errcode`、`roost add errcode`（NextID）、`roost id check` / doctor（CheckIDs）与 errcode 生成器看到同一组
// 错误码定义：认别名 / 点导入，不认注释和字符串里的文字。否则 add 发出重复编号、id check 报 valid，或误报重复。

func TestIDToolsSeeErrcodeDefinitionsTheWayTheGeneratorDoes(t *testing.T) {
	t.Parallel()
	root := copyOfNewProject(t, "configdata")
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "internal", "errorsprobe")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	first, err := NextID(root, m, "errcode", "")
	if err != nil {
		t.Fatal(err)
	}
	code := strconv.FormatInt(first, 10)
	write("aliased.go", "package errorsprobe\n\nimport ec \"github.com/tjbdwanghaibo/roost-core/infra/base/errcode\"\n\nvar ErrAliased = ec.Define("+code+", \"aliased\", \"aliased import\")\n")
	next, err := NextID(root, m, "errcode", "")
	if err != nil {
		t.Fatal(err)
	}
	if next == first {
		t.Errorf("roost id next errcode handed out %d again although ec.Define(%d, …) (aliased import) already uses it", next, first)
	}

	// A second definition of the same code under the plain import: the
	// generator reports it, and so must the ID check.
	write("plain.go", "package errorsprobe\n\nimport \"github.com/tjbdwanghaibo/roost-core/infra/base/errcode\"\n\nvar ErrPlain = errcode.Define("+code+", \"plain\", \"plain import\")\n")
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "duplicate errcode id "+code) {
		t.Errorf("roost id check with %d defined twice (aliased and plain import) = %v, want a duplicate", first, err)
	}
	if err := os.Remove(filepath.Join(dir, "plain.go")); err != nil {
		t.Fatal(err)
	}

	// Text that only looks like a definition is not one.
	write("lookalike.go", "package errorsprobe\n\n// Retired: errcode.Define("+code+", \"aliased_old\", \"x\")\nconst note = `errcode.Define("+code+", \"in_a_string\", \"x\")`\n")
	if err := CheckIDs(root, m); err != nil {
		t.Errorf("roost id check counted a comment / string as a definition: %v", err)
	}
}

// DAO 文档的 _id 是编码后的 EntityID，运维按玩家 ID 查不到。
// `roost id entity` 双向换算：完整 EntityID → unique / kind / category 低两位 / remote，以及反过来。
// 示例来自登记：Player（kind 1，category Other=5，低两位存 5&3=1）的 9001 存成 9217029。
func TestRoostIDEntityConvertsBothWays(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "planet")
	if _, _, err := NewProject(NewOptions{Name: "planet", Module: "example.com/planet", Out: target, Features: []string{"entity", "dao"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(target, AddOptions{Kind: "entity", Name: "Player"}); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if err := runID(append(args, "--root", target), &stdout, &stderr); err != nil {
			t.Fatalf("roost id %v: %v\n%s", args, err, stderr.String())
		}
		return stdout.String()
	}
	decoded := run("entity", "9217029")
	for _, want := range []string{"entity_id: 9217029", "unique_id: 9001", "kind: 1 (Player)", "category_bits: 1", "remote: false"} {
		if !strings.Contains(decoded, want) {
			t.Errorf("decode 9217029 missing %q:\n%s", want, decoded)
		}
	}
	for _, args := range [][]string{
		{"entity", "--unique", "9001", "--entity", "Player"},
		{"entity", "--unique", "9001", "--kind", "1", "--category", "5"},
	} {
		if got := run(args...); !strings.Contains(got, "entity_id: 9217029") {
			t.Errorf("encode %v:\n%s", args, got)
		}
	}
	// Remote 位在最高有效位之下（bit 62）：remote 托管的 kind 编码后带它，解码报告它。
	remote := run("entity", "--unique", "7", "--kind", "3", "--category", "1", "--remote")
	want := strconv.FormatInt(int64(1)<<62|7<<10|3<<2|1, 10)
	if !strings.Contains(remote, "entity_id: "+want) {
		t.Errorf("remote encode: want %s:\n%s", want, remote)
	}
	if got := run("entity", want); !strings.Contains(got, "unique_id: 7") || !strings.Contains(got, "remote: true") {
		t.Errorf("remote decode:\n%s", got)
	}
}

// 换算命令里的位布局是 framework/entity/idgen.go 的副本（生成器不 import 运行时）：直接读那份源码的常量比对，
// 布局一改这里就红。
func TestRoostIDEntityLayoutMatchesTheFramework(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "..", "framework", "entity", "idgen.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	valuesByName := map[string]int64{}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			for i, name := range spec.(*ast.ValueSpec).Names {
				if exprs := spec.(*ast.ValueSpec).Values; i < len(exprs) {
					if literal, ok := exprs[i].(*ast.BasicLit); ok && literal.Kind == token.INT {
						v, _ := strconv.ParseInt(literal.Value, 0, 64)
						valuesByName[name.Name] = v
					}
				}
			}
		}
	}
	for name, want := range map[string]int64{
		"EntityCategoryBits": entityIDCategoryBits, "EntityKindBits": entityIDKindBits,
		"EntityRemoteBits": entityIDRemoteBits, "UniqueIDBits": entityIDUniqueBits,
	} {
		got, ok := valuesByName[name]
		if !ok {
			t.Fatalf("framework/entity/idgen.go no longer declares %s as an integer literal", name)
		}
		if got != want {
			t.Errorf("%s: framework %d, roost id %d", name, got, want)
		}
	}
}

// DAO 骨架写固定的逻辑库名 db=main，物理库名在生成配置的 dataengine.databases 里按工程名派生：
// 同一 Mongo 上的两个工程开箱不写同一个库，代码里也不出现部署相关的名字。
func TestDAOSkeletonDatabaseFollowsTheProjectName(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "planet")
	if _, _, err := NewProject(NewOptions{Name: "planet", Module: "example.com/planet", Out: target, Features: []string{"entity", "dao"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(target, AddOptions{Kind: "entity", Name: "Player"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(target, AddOptions{Kind: "dao", Name: "Player", Entity: "Player"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(target, "db", "def", "player.go"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "//roost:dao coll=player db=main dbscope=sid\n") {
		t.Fatalf("DAO skeleton does not use the logical database main:\n%s", raw)
	}
	config, err := os.ReadFile(filepath.Join(target, "configs", "service", "config.game.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// main 映射到不带前缀的 game；工程名只在 mongo.database_prefix 一处（Mongo 里是 planet_game）。
	if !strings.Contains(string(config), "  databases: {main: game}\n") || !strings.Contains(string(config), "  database_prefix: planet\n") {
		t.Fatalf("generated config does not map main to game with the project as the Mongo database prefix:\n%s", config)
	}
	for project, want := range map[string]string{
		"planet":                "planet",
		"star_wars":             "star_wars",
		"admin":                 "admin-data", // Mongo 系统库
		"local":                 "local-data",
		"config":                "config-data",
		strings.Repeat("x", 40): strings.Repeat("x", 40), // 到上限仍直接用原名。
	} {
		if got := daoDatabaseName(project); got != want {
			t.Errorf("daoDatabaseName(%q) = %q, want %q", project, got, want)
		}
	}
}

// 2026-11-16 起组件类型号、//roost:component 标记与工厂放在组件包（game/components/<x>）里：发号（NextID、模块安装的
// moduleIDAllocator 都走 ScanIDs）与 roost id check（CheckIDs）把那里的号与实体包里的号算在同一个空间。
func TestComponentIDsInComponentPackagesShareTheIDSpace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("game/components/bag/bag.go", "package bag\n\n//roost:component type=2000\nconst CompTypeBag = 2000\n")
	write("game/components/gameplay/skill/skill.go", "package skill\n\n//roost:component type=2001\nconst CompTypeSkill = 2001\n")
	m := Manifest{IDs: map[string]IDSpace{"component": {Min: 2000, Max: 2999}}}
	if id, err := NextID(root, m, "component", ""); err != nil || id != 2002 {
		t.Fatalf("NextID(component) = %d, %v; want 2002 past the component packages' 2000 and 2001", id, err)
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("CheckIDs on distinct ids: %v", err)
	}
	write("game/entities/player/quest_component.go", "package player\n\n//roost:component type=2001\nconst CompTypeQuest = 2001\n")
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "duplicate component id 2001") || !strings.Contains(err.Error(), "game/components/gameplay/skill/skill.go") {
		t.Fatalf("CheckIDs with an entity-package id equal to a component-package id = %v", err)
	}
}

// 常量按构建目标分别求值：一个目标上的值只由这个目标会编译的文件算出。
// 两个目标各有自己的 platformBase 时，引用它的常量得到两个值而不是四种组合；
// anchor + bias 在两个目标上凑出同一个数时，它就是唯一的值。
func TestIntegerConstsAreReadPerBuildTarget(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.go":         "package p\n\ntype K uint8\n\nconst KindA K = baseA + 1\nconst baseA = baseB * 2\n\nconst (\n\tfirst K = iota + 10\n\tsecond\n)\n",
		"b.go":         "package p\n\nimport \"example.com/other\"\n\nconst baseB = 3\nconst KindOther K = K(platformBase) + 1\nconst imported K = K(other.Limit)\nconst shifted = 1 << 3\nconst sum = anchor + bias\nconst converted = other.Kind(5)\n",
		"k_linux.go":   "package p\n\nconst KindPlatform K = 1\nconst platformBase = 20\nconst anchor = 0\nconst bias = 2\n",
		"k_windows.go": "package p\n\nconst KindPlatform K = 2\nconst platformBase = 30\nconst anchor = 1\nconst bias = 1\n",
		"k_other.go":   "//go:build !linux && !windows\n\npackage p\n\nconst KindPlatform K = 1\nconst platformBase = 20\nconst anchor = 2\nconst bias = 0\n",
		"k_test.go":    "package p\n\nconst KindPlatform K = 99\n",
		"scratch.go":   "//go:build ignore\n\npackage p\n\nconst KindA K = 77\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got := integerConsts(dir)
	want := map[string][]int64{
		"KindA": {7}, "baseA": {6}, "baseB": {3}, "first": {10}, "second": {11}, "shifted": {8}, "converted": {5},
		"KindPlatform": {1, 2}, "platformBase": {20, 30}, "KindOther": {21, 31}, "sum": {2},
	}
	for name, values := range want {
		var read []int64
		for _, value := range got[name].Values {
			read = append(read, value.Value)
		}
		if sprintInt64s(read) != sprintInt64s(values) || len(got[name].Unread) > 0 {
			t.Errorf("%s = %v (unread on %v), want %v", name, read, got[name].Unread, values)
		}
	}
	if value, exact := got["sum"].exact(); !exact || value != 2 {
		t.Errorf("sum is 2 on every target, got %+v", got["sum"])
	}
	if _, exact := got["KindPlatform"].exact(); exact {
		t.Errorf("KindPlatform differs across targets, got %+v", got["KindPlatform"])
	}
	for _, value := range got["KindPlatform"].Values {
		on := strings.Join(value.Targets, " ")
		if (value.Value == 2) != strings.Contains(on, "windows/") || (value.Value == 1) != strings.Contains(on, "linux/") {
			t.Errorf("KindPlatform = %d is attributed to %v", value.Value, value.Targets)
		}
	}
	// 引用别的包的常量读不出：没有值，并且记下读不出的目标，不能当成“没有这个常量”。
	if reading := got["imported"]; len(reading.Values) > 0 || len(reading.Unread) == 0 {
		t.Errorf("imported = %+v, but its value cannot be read without loading the other package", reading)
	}
}

// 一个目标上读不出时，别的目标上读到的值不算“每个目标都是它”。
func TestIntegerConstsReportTargetsTheyCannotRead(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"k_linux.go":   "package p\n\nimport \"example.com/other\"\n\nconst Kind = other.Base + 1\n",
		"k_windows.go": "package p\n\nconst Kind = 1\n",
		"sized.go":     "package p\n\nconst wide = 4 << (^uint(0) >> 63)\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got := integerConsts(dir)
	kind := got["Kind"]
	if _, exact := kind.exact(); exact || len(kind.Values) != 1 || kind.Values[0].Value != 1 || !strings.Contains(strings.Join(kind.Unread, " "), "linux/") {
		t.Errorf("Kind = %+v, want 1 on windows and unread on linux", kind)
	}
	// 不带任何构建约束的常量也可能随字长变。
	var wide []int64
	for _, value := range got["wide"].Values {
		wide = append(wide, value.Value)
	}
	if sprintInt64s(wide) != "4,8" {
		t.Errorf("wide = %v, want 4 on 32-bit targets and 8 on 64-bit targets", wide)
	}
}

func sprintInt64s(values []int64) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatInt(v, 10)
	}
	return strings.Join(parts, ",")
}

// Kind 常量在各构建目标上取值不同时，每个取值都占号：分号避开它们，与别的 Kind 相同就报重复。
// （game/entities 下的实体这样声明会被直接拒绝，见 TestGenerateRefusesAKindThatDiffersAcrossBuildTargets。）
func TestRoostIDCheckCountsEveryPerTargetKindValue(t *testing.T) {
	root := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("a/a.go", "package a\n\n//roost:entity entityKind=KindA\ntype A struct{}\n")
	write("a/k_linux.go", "package a\n\nconst KindA = 1\n")
	write("a/k_windows.go", "package a\n\nconst KindA = 2\n")
	m := Manifest{IDs: map[string]IDSpace{"entity": {Min: 1, Max: 100}}}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("one entity whose kind is 1 or 2 depending on the target: %v", err)
	}
	next, err := NextID(root, m, "entity", "")
	if err != nil || next != 3 {
		t.Fatalf("next entity id = %d, %v; 1 and 2 are both taken on some target", next, err)
	}
	write("c/c.go", "package c\n\n//roost:entity id=2\ntype C struct{}\n")
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "duplicate entity id 2") {
		t.Fatalf("a fixed kind equal to a per-target value must be reported: %v", err)
	}
}

// 生成器不加载别的包。roost-core 的 entity.EntityKind 是已知的无符号 8 位，按真实类型算；
// 其余导入的类型不知道底层是什么，只能当转换的目标或常量的类型，拿它的值做运算的结果一律读不出。
func TestIntegerConstsDoNotGuessImportedTypes(t *testing.T) {
	dir := t.TempDir()
	body := "package p\n\nimport (\n\t\"example.com/other\"\n\t\"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n)\n\n" +
		"const complement entity.EntityKind = 2 + (^entity.EntityKind(0) >> 8)\n" +
		"const next = complement + 1\n" +
		"const held other.T = 5\n" +
		"const copied = held\n" +
		"const divided = other.T(4) / 8 * 8\n" +
		"const added = held + 1\n" +
		"const viaLocal = ^local(0)\n\ntype local other.T\n"
	if err := os.WriteFile(filepath.Join(dir, "k.go"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	got := integerConsts(dir)
	for name, want := range map[string]int64{"complement": 2, "next": 3, "held": 5, "copied": 5} {
		if value, exact := got[name].exact(); !exact || value != want {
			t.Errorf("%s = %+v, want %d on every target", name, got[name], want)
		}
	}
	for _, name := range []string{"divided", "added", "viaLocal"} {
		if reading := got[name]; len(reading.Values) > 0 || len(reading.Unread) == 0 {
			t.Errorf("%s = %+v, but an operation on a type from another package cannot be evaluated without loading it", name, reading)
		}
	}
}

// 生成器把 entity.EntityKind 当无符号 8 位求值，框架改了底层类型这里就红。
func TestKindTypeMatchesTheFramework(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "..", "framework", "entity", "entity_kind.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typ := spec.(*ast.TypeSpec)
			if typ.Name.Name != "EntityKind" {
				continue
			}
			if ident, ok := typ.Type.(*ast.Ident); !ok || ident.Name != "uint8" {
				t.Fatalf("framework declares EntityKind as %v; the ID scan evaluates it as uint8", typ.Type)
			}
			return
		}
	}
	t.Fatal("framework/entity/entity_kind.go no longer declares EntityKind")
}

// 按实体名换算完整 EntityID 用的 Kind 要和运行时注册的一致：读的是 entityKind= 常量，不是标记上的 id=。
// 常量在每个构建目标上都是同一个值时用它（没写 id= 也一样）；各目标不同就说明各是多少并要求 --kind，不能挑一个算出来。
func TestRoostIDEntityByNameUsesTheKindTheRuntimeRegisters(t *testing.T) {
	target := filepath.Join(t.TempDir(), "planet")
	if _, _, err := NewProject(NewOptions{Name: "planet", Module: "example.com/planet", Out: target, Features: []string{"entity", "dao"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Add(target, AddOptions{Kind: "entity", Name: "Player"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(target, "game/entities/player/entity.go")
	rewrite := func(marker, decl string) {
		t.Helper()
		source := readProjectFile(t, target, "game/entities/player/entity.go")
		source = regexp.MustCompile(`//roost:entity (id=[0-9]+ )?`).ReplaceAllString(source, marker)
		source = regexp.MustCompile(`(?m)^const EntityKindPlayer entity\.EntityKind = [^\n]+\n`).ReplaceAllString(source, decl)
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	encode := func() (string, error) {
		var stdout, stderr bytes.Buffer
		err := runID([]string{"entity", "--unique", "9001", "--entity", "Player", "--root", target}, &stdout, &stderr)
		return stdout.String(), err
	}

	rewrite("//roost:entity ", "const EntityKindPlayer entity.EntityKind = 2\n")
	if got, err := encode(); err != nil || !strings.Contains(got, "kind: 2\n") || !strings.Contains(got, "entity_id: 9217033") {
		t.Fatalf("kind read from the constant alone: %v\n%s", err, got)
	}
	// 标记上的 id= 过时了：运行时注册的是常量的 2。
	rewrite("//roost:entity id=1 ", "const EntityKindPlayer entity.EntityKind = 2\n")
	if got, err := encode(); err != nil || !strings.Contains(got, "entity_id: 9217033") {
		t.Fatalf("a stale id= must not win over the constant: %v\n%s", err, got)
	}
	rewrite("//roost:entity id=1 ", "")
	for name, value := range map[string]string{"kind_linux.go": "2", "kind_windows.go": "1", "kind_other.go": "2"} {
		body := "package player\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\nconst EntityKindPlayer entity.EntityKind = " + value + "\n"
		if name == "kind_other.go" {
			body = "//go:build !linux && !windows\n\n" + body
		}
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := encode()
	if err == nil || !strings.Contains(err.Error(), "--kind") || !strings.Contains(err.Error(), "windows/") || !strings.Contains(err.Error(), "linux/") {
		t.Fatalf("a kind that differs across build targets must be reported, not picked: %v\n%s", err, got)
	}
}

// 生成器把框架的分类常量按固定取值、entity.EntityCategory 按无符号 8 位求值，用来算 EntityID 的分类位。
// 框架改了这些常量或底层类型，这里就红。
func TestCategoryConstantsMatchTheFramework(t *testing.T) {
	dir := filepath.Join("..", "..", "..", "framework", "entity")
	values := map[string]int64{}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "category_order.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}
		for _, spec := range gen.Specs {
			value := spec.(*ast.ValueSpec)
			if len(value.Names) != 1 || len(value.Values) != 1 {
				continue
			}
			// 框架的写法是字面量，或 EntityCategoryRemote + n。
			switch expr := value.Values[0].(type) {
			case *ast.BasicLit:
				if v, err := strconv.ParseInt(expr.Value, 0, 64); err == nil {
					values[value.Names[0].Name] = v
				}
			case *ast.BinaryExpr:
				base, isIdent := expr.X.(*ast.Ident)
				offset, isLit := expr.Y.(*ast.BasicLit)
				if isIdent && isLit && expr.Op == token.ADD {
					if v, err := strconv.ParseInt(offset.Value, 0, 64); err == nil {
						if from, known := values[base.Name]; known {
							values[value.Names[0].Name] = from + v
						}
					}
				}
			}
		}
	}
	for name, want := range frameworkCategories {
		if got, ok := values[name]; !ok || got != want {
			t.Errorf("%s: framework declares %d (found=%t), the generator evaluates it as %d", name, got, ok, want)
		}
	}
	kinds, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, "entity_kind.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range kinds.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.TYPE {
			continue
		}
		for _, spec := range gen.Specs {
			typ := spec.(*ast.TypeSpec)
			if typ.Name.Name != "EntityCategory" {
				continue
			}
			if ident, ok := typ.Type.(*ast.Ident); !ok || ident.Name != "uint8" {
				t.Fatalf("framework declares EntityCategory as %v; the generator evaluates it as uint8", typ.Type)
			}
			return
		}
	}
	t.Fatal("framework/entity/entity_kind.go no longer declares EntityCategory")
}
