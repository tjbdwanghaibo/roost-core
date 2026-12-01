package dao

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEntityRelationsAreNotParentData(t *testing.T) {
	dir := t.TempDir()
	source := "package def\n//roost:dao coll=players db=game\ntype PlayerDao struct {\nName string `store:\"1\"`\nInventory *PlayerInventory `entity:\"companion\"`\nActivity *PlayerActivity `entity:\"companion,remote=managed\"`\n}\n" +
		"//roost:dao coll=inventory db=game\ntype PlayerInventory struct { Items []int64 `store:\"1\"`; Equipment []int64 `store:\"2\"` }\n" +
		"//roost:dao coll=activity db=game\ntype PlayerActivity struct { Score int64 `store:\"1\" remoteview:\"public\"` }\n"
	if err := os.WriteFile(filepath.Join(dir, "player.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	defs, err := ReadDefinitions(dir)
	if err != nil {
		t.Fatal(err)
	}
	parent := defs.Daos[0]
	if len(parent.Fields) != 1 || parent.Fields[0].Name != "Name" || len(parent.Relations) != 2 || !parent.Relations[1].Managed {
		t.Fatalf("parent: %+v", parent)
	}
	if len(defs.Nested) != 0 || len(defs.Daos[1].Fields) != 2 {
		t.Fatalf("child data was copied into parent: %+v", defs)
	}
	if err := validateFieldKeys(parent.Name, parent.Fields); err != nil {
		t.Fatalf("relation requires no store: %v", err)
	}
}

func TestDeclarationScanCanPrecedeWorkflowTypesButGenerationStillValidates(t *testing.T) {
	dir := t.TempDir()
	source := "package def\n//roost:dao coll=players db=game\ntype PlayerDao struct { Timers map[int64]*PlayerTimerNode `store:\"1\"`; Name string `store:\"2\" remoteview:\"public\"` }\n"
	if err := os.WriteFile(filepath.Join(dir, "player.go"), []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	defs, err := ReadDeclarations(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(defs.Daos) != 1 || len(defs.Daos[0].Fields) != 2 || len(defs.Daos[0].Fields[1].RemoteViews) != 1 {
		t.Fatalf("lost declaration: %+v", defs)
	}
	if _, err := ReadDefinitions(dir); err == nil || !strings.Contains(err.Error(), "not a nested struct") {
		t.Fatalf("generation lost strict shape validation: %v", err)
	}
}

func TestEntityRelationsRejectAmbiguousStorageAndOwnership(t *testing.T) {
	for _, tc := range []struct{ name, field, child, message string }{
		{"stored relation", "Bag *BagDao `entity:\"companion\" store:\"2\"`", "", "cannot carry store"},
		{"slice", "Bag []*BagDao `entity:\"companion\"`", "", "must reference *DAOType"},
		{"mirror ownership", "Bag *BagDao `entity:\"mirror\"`", "", "invalid entity relation"},
		{"missing DAO", "Bag *Missing `entity:\"companion\"`", "", "needs its own"},
		{"duplicate ownership", "Bag *BagDao `entity:\"companion\"`; Other *BagDao `entity:\"companion\"`", "", "already belongs"},
		{"same collection", "Bag *BagDao `entity:\"companion\"`", "//roost:dao coll=players db=game\ntype BagDao struct { Value int64 `store:\"1\"` }", "own collection"},
		{"cycle", "Bag *BagDao `entity:\"companion\"`", "//roost:dao coll=bags db=game\ntype BagDao struct { Parent *PlayerDao `entity:\"companion\"` }", "chains, cycles"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			child := tc.child
			if child == "" {
				child = "//roost:dao coll=bags db=game\ntype BagDao struct { Value int64 `store:\"1\"` }"
			}
			source := "package def\n//roost:dao coll=players db=game\ntype PlayerDao struct {" + tc.field + "}\n" + child + "\n"
			if err := os.WriteFile(filepath.Join(dir, "player.go"), []byte(source), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := ReadDefinitions(dir); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("got %v, want %q", err, tc.message)
			}
		})
	}
}
