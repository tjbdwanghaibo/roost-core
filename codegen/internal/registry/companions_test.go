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

// 清单登记了分类位和 Remote 位的实体列进总装配的启动核对：全部注册完成后用运行时建一个 EntityID 对照。
// 对照用的是登记的号本身，不引用实体的常量，所以常量未导出的（这里的 Unit）、带包名的也都列入，
// 总装配不必为此导入实体包；只有 Kind 的旧登记（这里的 Bag）不列，等 roost generate 补上。
// Kind 等不等于登记的号由实体自己的包在编译期核对（codegen/internal/entity 的 TestWireChecksTheRecordedKindAtCompileTime）。
func TestAggregateChecksRecordedIdentityBitsByKindNumber(t *testing.T) {
	root := writeProject(t, map[string]string{
		"game/entities/player/entity.go": "package player\n//roost:entity\ntype Player struct{}\n",
		"game/entities/bag/entity.go":    "package bag\n//roost:entity entityKind=KindOfBag\ntype Bag struct{}\n",
		"game/entities/unit/entity.go":   "package unit\n//roost:entity entityKind=kindUnit\ntype Unit struct{}\n",
		KindLedgerPath:                   `{"version":1,"kinds":{"BagDao":{"kind":4,"principal":"Player","entity":"Bag","file":"game/entities/bag/entity_declared.go"},"MailDao":{"kind":9,"principal":"Player","entity":"Mail","file":"game/entities/mail/entity_declared.go","category_bits":1,"remote":true}},"entities":{"Player":{"kind":2,"category_bits":0,"remote":false},"Unit":{"kind":7,"category_bits":2,"remote":false}}}`,
	})
	identities, err := recordedIdentities(root)
	if err != nil {
		t.Fatal(err)
	}
	generated, err := renderAggregate("example.com/p", nil, nil, identities)
	if err != nil {
		t.Fatal(err)
	}
	body := string(generated)
	if !strings.Contains(body, "\t\t{\"Player\", 2, 0, false},\n\t\t{\"Unit\", 7, 2, false},\n\t\t{\"Mail\", 9, 1, true},\n") || !strings.Contains(body, "entity.BuildEntityID(1, recorded.kind)") {
		t.Errorf("the aggregate does not check the recorded category bits and Remote bit of Player, Unit and Mail at startup, in kind order:\n%s", body)
	}
	if strings.Contains(body, `{"Bag", `) {
		t.Errorf("the aggregate checks identity bits the ledger does not record:\n%s", body)
	}
	if strings.Contains(body, "game/entities/") {
		t.Errorf("the aggregate imports an entity package only to check its identity:\n%s", body)
	}
	empty, err := render("example.com/p", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(empty), "BuildEntityID") {
		t.Fatalf("a project without a ledger got an identity check:\n%s", empty)
	}
}
