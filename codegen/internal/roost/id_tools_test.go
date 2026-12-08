package roost

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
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

// entityKind= 引用的常量怎么声明都要读出取值：声明顺序、iota、跨文件引用不影响结果；
// 同名常量按构建约束分文件声明时，每个文件里的值都算。求不出值的写法不登记，不猜。
func TestIntegerConstsReadEveryValueAConstantCanTake(t *testing.T) {
	dir := t.TempDir()
	files := map[string]string{
		"a.go":         "package p\n\nconst KindA K = baseA + 1\nconst baseA = baseB * 2\n\nconst (\n\tfirst K = iota + 10\n\tsecond\n)\n",
		"b.go":         "package p\n\nconst baseB = 3\nconst KindOther K = K(platformBase) + 1\nconst unknown K = K(len(\"xx\"))\nconst shifted = 1 << 3\n",
		"k_linux.go":   "package p\n\nconst KindPlatform K = 1\nconst platformBase = 20\n",
		"k_windows.go": "package p\n\nconst KindPlatform K = 2\nconst platformBase = 30\n",
		"k_test.go":    "package p\n\nconst KindPlatform K = 99\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	got := integerConsts(dir)
	want := map[string][]int64{
		"KindA": {7}, "baseA": {6}, "baseB": {3}, "first": {10}, "second": {11},
		"KindPlatform": {1, 2}, "platformBase": {20, 30}, "KindOther": {21, 31},
	}
	for name, values := range want {
		if sprintInt64s(got[name]) != sprintInt64s(values) {
			t.Errorf("%s = %v, want %v", name, got[name], values)
		}
	}
	for _, name := range []string{"unknown", "shifted"} {
		if values, ok := got[name]; ok {
			t.Errorf("%s = %v, but its value cannot be read without compiling", name, values)
		}
	}
}

func sprintInt64s(values []int64) string {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = strconv.FormatInt(v, 10)
	}
	return strings.Join(parts, ",")
}

// 按构建目标取值不同的两个 Kind 常量可以在不同目标上取到同一个数，这不算重复（是否真重复由各目标的编译检查）；
// 其中一个取值与写死的号相同才报重复。
func TestRoostIDCheckTreatsPerTargetKindValuesAsAlternates(t *testing.T) {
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
	write("b/b.go", "package b\n\n//roost:entity entityKind=KindB\ntype B struct{}\n")
	write("b/k_linux.go", "package b\n\nconst KindB = 2\n")
	write("b/k_windows.go", "package b\n\nconst KindB = 1\n")
	m := Manifest{IDs: map[string]IDSpace{"entity": {Min: 1, Max: 100}}}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("kinds that only meet across build targets were reported: %v", err)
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
