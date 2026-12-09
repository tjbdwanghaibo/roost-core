package entity

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 工程总表只查 game/entities/<包>。索引之外不能悄悄接受关系，只生成一个运行期总是失败的 helper。
func TestCompanionOutsideProjectIndexRejected(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "game", "entities", "nested", "journal")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/test\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "entity.go"), []byte("package journal\n//roost:entity companionOf=Archive\ntype Journal struct{}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Run([]string{"-dir", dir}, io.Discard); err == nil || !strings.Contains(err.Error(), "game/entities/<package>") {
		t.Fatalf("missing path diagnostic: %v", err)
	}
}

func TestRunReturnsFlagErrors(t *testing.T) {
	if err := Run([]string{"-unknown"}, io.Discard); err == nil {
		t.Fatal("unknown flag unexpectedly accepted")
	}
	if err := Run([]string{"unexpected"}, io.Discard); err == nil {
		t.Fatal("unexpected positional argument accepted")
	}
}

// -kinds 指向工程的身份清单时，清单登记了号的实体，接线里多一行只在 Kind 常量等于登记的号时才编译得过的声明。
// 手写实体的号在清单的 entities 下，伴生的在 kinds 下（键是 DAO 名）；没给清单时不生成这一行。
// 给了清单而实体没登记，不生成它的接线：没有登记的号，它的 Kind 没有东西钉住。
// 这一行在实体自己的包里，常量怎么写都引用得到；它对值的两个方向都卡，也不接受不是常量的写法。
func TestWireChecksTheRecordedKindAtCompileTime(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		t.Helper()
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entityFile := func(pkg, name, kind string) string {
		return "package " + pkg + "\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n//roost:entity entityKind=" + kind +
			" category=entity.EntityCategoryOther\ntype " + name + " struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n"
	}
	write("game/entities/pet/entity.go", entityFile("pet", "Pet", "petKind"))
	write("game/entities/bag/entity.go", entityFile("bag", "Bag", "ids.Bag"))
	ledger := filepath.Join(root, "db", "companion_manifest.json")
	write("db/companion_manifest.json", `{"version":1,"kinds":{"BagDao":{"kind":9,"principal":"Player","entity":"Bag","file":"game/entities/bag/entity_declared.go"}},"entities":{"Pet":{"kind":4,"category_bits":1,"remote":false}}}`)
	check := func(pkg string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, "game/entities", pkg, pkg+"_gen_wire.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(line, "const _ = ") {
				return line
			}
		}
		return ""
	}

	if err := Run([]string{"-dir", filepath.Join(root, "game")}, io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"pet", "bag"} {
		if line := check(pkg); line != "" {
			t.Fatalf("without -kinds the %s wiring checks a recorded kind: %s", pkg, line)
		}
	}
	if err := Run([]string{"-dir", filepath.Join(root, "game"), "-kinds", ledger}, io.Discard); err != nil {
		t.Fatal(err)
	}
	pet, bag := check("pet"), check("bag")
	if !strings.Contains(pet, "petKind") || !strings.HasSuffix(pet, "// Pet is recorded with kind 4") {
		t.Fatalf("the Pet wiring does not check petKind against the recorded 4: %q", pet)
	}
	if !strings.Contains(bag, "ids.Bag") || !strings.HasSuffix(bag, "// Bag is recorded with kind 9") {
		t.Fatalf("the Bag wiring does not check ids.Bag against the 9 recorded for its DAO: %q", bag)
	}
	write("game/entities/npc/entity.go", entityFile("npc", "Npc", "EntityKindNpc"))
	err := Run([]string{"-dir", filepath.Join(root, "game"), "-kinds", ledger}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "entity Npc") || !strings.Contains(err.Error(), "not recorded") {
		t.Fatalf("generating the wiring of an entity the ledger does not record: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "game/entities/npc/npc_gen_wire.go")); statErr == nil {
		t.Fatal("the refused entity still got its wiring")
	}

	// 把生成的这一行放到各种写法的常量后面做类型检查：只有等于 4 的常量通过。
	for declaration, compiles := range map[string]bool{
		"const petKind EntityKind = 4":     true,
		"const petKind = 4":                true,
		"const petKind EntityKind = 2 + 2": true,
		"const petKind EntityKind = 3":     false,
		"const petKind EntityKind = 5":     false,
		"const petKind = 5":                false,
		"const petKind EntityKind = 255":   false,
		"var petKind EntityKind = 4":       false,
	} {
		source := "package pet\n\ntype EntityKind uint8\n\n" + declaration + "\n\n" + pet + "\n"
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, "pet.go", source, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, err = (&types.Config{}).Check("pet", fset, []*ast.File{file}, nil)
		if compiles != (err == nil) {
			t.Errorf("%s: the generated check compiles=%t, want %t (%v)", declaration, err == nil, compiles, err)
		}
	}
}
