package registry

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompanionPairValidation(t *testing.T) {
	for _, tc := range []struct{ name, parent, child, extra, message string }{
		{"missing", "", "companionOf=Missing", "", "found 0"},
		{"ambiguous", "", "companionOf=Archive", "Archive", "found 2"},
		{"self", "", "companionOf=Journal", "", "itself a companion"},
		{"cycle", "companionOf=Journal", "companionOf=Archive", "", "itself a companion"},
		{"chain", "companionOf=Third", "companionOf=Archive", "Third", "itself a companion"},
		{"different services", "service=auth", "service=game companionOf=Archive", "", "incompatible service owners"},
		{"foreign kind expr", "entityKind=ids.Kind", "companionOf=Archive", "", "package-local kind"},
		// 共享 kind 运行期 RegisterCompanionKind 一定拒绝：生成期就要报出是哪一端，不能编译通过后起服才失败。
		{"shared principal", "remote=managed ownership=shared", "companionOf=Archive", "", "Archive is ownership=shared"},
		{"shared companion", "", "remote=managed ownership=shared companionOf=Archive", "", "Journal is ownership=shared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fixture := func(pkg, name, opts string) {
				t.Helper()
				dir := filepath.Join(root, "game", "entities", pkg)
				if err := os.MkdirAll(dir, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "entity.go"), []byte(fmt.Sprintf("package %s\n//roost:entity %s\ntype %s struct{}\n", pkg, opts, name)), 0644); err != nil {
					t.Fatal(err)
				}
			}
			fixture("journal", "Journal", tc.child)
			fixture("archive", "Archive", tc.parent)
			if tc.extra != "" {
				fixture("another", tc.extra, "")
			}
			if _, err := companionPairs(root, "test.local"); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("want %s, got %v", tc.message, err)
			}
		})
	}
}

// 总装配把每个实体的 Kind 常量列成一个 switch case，重复的取值由编译器拒绝（工程级的先红后绿在
// codegen/internal/roost 的 TestDuplicateEntityKindsFailTheBuild）。这里只管清单本身：缺省常量名与显式常量名都列入，
// 总装配包引用不到的（未导出、带包名）不列，没有实体的工程不生成这段。
func TestAggregateListsEveryReferableEntityKind(t *testing.T) {
	root := writeProject(t, map[string]string{
		"game/entities/player/entity.go": "package player\n//roost:entity\ntype Player struct{}\n",
		"game/entities/bag/entity.go":    "package bag\n//roost:entity entityKind=KindOfBag\ntype Bag struct{}\n",
		"game/entities/unit/entity.go":   "package unit\n//roost:entity entityKind=kindUnit\ntype Unit struct{}\n",
		"game/entities/mirror/entity.go": "package mirror\n//roost:entity entityKind=ids.Kind\ntype Mirror struct{}\n",
		"game/components/x/component.go": "package x\n",
	})
	kinds, err := entityKinds(root, "example.com/p")
	if err != nil {
		t.Fatal(err)
	}
	generated, err := renderAggregate("example.com/p", nil, nil, kinds)
	if err != nil {
		t.Fatal(err)
	}
	body := string(generated)
	if !strings.Contains(body, "switch entity.EntityKind(0) {\n\tcase bag.KindOfBag:\n\tcase player.EntityKindPlayer:\n\t}") {
		t.Fatalf("the aggregate does not list exactly the two referable kinds:\n%s", body)
	}
	for _, imported := range []string{`bag "example.com/p/game/entities/bag"`, `player "example.com/p/game/entities/player"`} {
		if !strings.Contains(body, imported) {
			t.Errorf("the aggregate does not import %s:\n%s", imported, body)
		}
	}
	for _, skipped := range []string{"entities/unit", "entities/mirror"} {
		if strings.Contains(body, skipped) {
			t.Errorf("the aggregate imports %s for a kind it cannot name:\n%s", skipped, body)
		}
	}
	empty, err := render("example.com/p", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "switch") {
		t.Fatalf("a project without entities got a kind switch:\n%s", empty)
	}
}
