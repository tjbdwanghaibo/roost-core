package entity

import (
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
	if err := os.WriteFile(filepath.Join(dir, "entity.go"), []byte("package journal\n//roost:entity id=1 companionOf=Archive\ntype Journal struct{}\n"), 0644); err != nil {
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

// 实体的 Kind 只写在标记的 id= 上：接线文件按它声明常量 EntityKind<类型>，其余生成代码都引用这个常量。
// 标记上没写 id=、写的不是 1..255、还带着旧的 entityKind=，都不生成。
// -kinds 指向工程的身份清单时，只给清单登记了的实体生成，而且标记上的号要等于登记的号，
// 所以生成出的常量不会偏离登记。手写实体的号在清单的 entities 下，伴生的在 kinds 下（键是 DAO 名）。
func TestWireDeclaresTheKindConstantFromTheMarker(t *testing.T) {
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
		return "package " + pkg + "\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n//roost:entity " + kind +
			" category=entity.EntityCategoryOther\ntype " + name + " struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n"
	}
	write("game/entities/pet/entity.go", entityFile("pet", "Pet", "id=4"))
	write("game/entities/bag/entity.go", entityFile("bag", "Bag", "id=9"))
	ledger := filepath.Join(root, "db", "companion_manifest.json")
	write("db/companion_manifest.json", `{"version":1,"kinds":{"BagDao":{"kind":9,"principal":"Player","entity":"Bag","file":"game/entities/bag/entity_declared.go"}},"entities":{"Pet":{"kind":4,"category_bits":1,"remote":false}}}`)
	wire := func(pkg string) string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(root, "game/entities", pkg, pkg+"_gen_wire.go"))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	game := filepath.Join(root, "game")

	// 有没有清单，常量都按标记声明；注册用的是这个常量。
	for _, args := range [][]string{{"-dir", game}, {"-dir", game, "-kinds", ledger}} {
		if err := Run(args, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		for pkg, want := range map[string]string{"pet": "const EntityKindPet entity.EntityKind = 4\n", "bag": "const EntityKindBag entity.EntityKind = 9\n"} {
			if got := wire(pkg); !strings.Contains(got, want) || strings.Count(got, "entity.EntityKind = ") != 1 {
				t.Fatalf("%v: the %s wiring does not declare %q once:\n%s", args, pkg, want, got)
			}
		}
		if got := wire("pet"); !strings.Contains(got, "Kind:     EntityKindPet,") || !strings.Contains(got, "param.NormalizeID(EntityKindPet)") {
			t.Fatalf("the Pet wiring does not register with the generated constant:\n%s", got)
		}
	}

	// 清单没登记的实体不生成：没有登记的号，它的 Kind 没有东西钉住。
	write("game/entities/npc/entity.go", entityFile("npc", "Npc", "id=5"))
	err := Run([]string{"-dir", game, "-kinds", ledger}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "entity Npc") || !strings.Contains(err.Error(), "not recorded") {
		t.Fatalf("generating the wiring of an entity the ledger does not record: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "game/entities/npc/npc_gen_wire.go")); statErr == nil {
		t.Fatal("the refused entity still got its wiring")
	}
	if err := os.RemoveAll(filepath.Join(root, "game/entities/npc")); err != nil {
		t.Fatal(err)
	}

	// 标记上的号离开了登记的号：不生成，原来的接线原样留着。
	before := wire("pet")
	write("game/entities/pet/entity.go", entityFile("pet", "Pet", "id=5"))
	err = Run([]string{"-dir", game, "-kinds", ledger}, io.Discard)
	for _, want := range []string{"entity Pet", "recorded with kind 4", "id=5", "roost id reassign Pet --kind 5"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("a marker moved off the recorded kind must be refused, naming %q: %v", want, err)
		}
	}
	if wire("pet") != before {
		t.Fatal("the refused run rewrote the Pet wiring")
	}
	write("game/entities/pet/entity.go", entityFile("pet", "Pet", "id=4"))
	write("game/entities/bag/entity.go", entityFile("bag", "Bag", "id=10"))
	if err = Run([]string{"-dir", game, "-kinds", ledger}, io.Discard); err == nil || !strings.Contains(err.Error(), "entity Bag") || !strings.Contains(err.Error(), "recorded with kind 9") {
		t.Fatalf("a companion marker moved off the kind recorded for its DAO must be refused: %v", err)
	}
	write("game/entities/bag/entity.go", entityFile("bag", "Bag", "id=9"))

	// 号只能写成标记上的 id=。
	for marker, want := range map[string]string{
		"entityKind=EntityKindPet": `marker option "entityKind" was removed`,
		"id=4 entityKind=petKind":  `marker option "entityKind" was removed`,
		"":                         "the marker has no id=",
		"id=0":                     "is not an entity kind",
		"id=256":                   "is not an entity kind",
		"id=four":                  "is not an entity kind",
	} {
		write("game/entities/pet/entity.go", entityFile("pet", "Pet", marker))
		if err := Run([]string{"-dir", game}, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("//roost:entity %s: want an error naming %q, got %v", marker, want, err)
		}
	}
}
