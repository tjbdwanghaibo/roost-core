package roost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func declaredCompanionProject(t *testing.T, managed bool) string {
	t.Helper()
	_, root, err := NewProject(NewOptions{Name: "declared", Module: "example.com/declared", Out: filepath.Join(t.TempDir(), "declared"), Services: []string{"game"}, Mods: []string{"nest", "remote_entity"}, Features: []string{"entity", "dao", "nest"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Add(root, AddOptions{Kind: "entity", Name: "Player"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	source = strings.Replace(source, `import "github.com/tjbdwanghaibo/roost-core/framework/entity"`, "import (\n\"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\"example.com/declared/db\"\n)", 1)
	source = strings.Replace(source, "entity.DaoManager", "entity.DaoManager\n dao *db.PlayerDao `dao:\"players\"`", 1)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	mode := "companion"
	if managed {
		mode += ",remote=managed"
	}
	defs := "package def\n//roost:dao coll=players db=game\ntype PlayerDao struct { Name string `store:\"1\" remoteview:\"public\"`; Inventory *PlayerInventory `entity:\"" + mode + "\"` }\n" +
		"//roost:dao coll=inventory db=game\ntype PlayerInventory struct { Items []int64 `store:\"1\"`; Equipment []int64 `store:\"2\" remoteview:\"public\"` }\n"
	if err := os.MkdirAll(filepath.Join(root, "db/def"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "db/def/player.go"), []byte(defs), 0644); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestGenerateDAODeclaredCompanions(t *testing.T) {
	for _, managed := range []bool{false, true} {
		name := "local"
		if managed {
			name = "managed"
		}
		t.Run(name, func(t *testing.T) {
			root := declaredCompanionProject(t, managed)
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatal(err)
			}
			allocations, err := readCompanionManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			a := allocations.Kinds["PlayerInventory"]
			if a.Kind == 0 || a.Principal != "Player" {
				t.Fatalf("allocation: %+v", a)
			}
			registry := readProjectFile(t, root, "internal/registry/generated.go")
			if !strings.Contains(registry, "entity.RegisterDeclaredCompanion(player.EntityKindPlayer, playerinventory.EntityKindPlayerInventory)") {
				t.Fatalf("missing automatic lifecycle registration:\n%s", registry)
			}
			parentDAO := readProjectFile(t, root, "db/gen_player_dao.go")
			if strings.Contains(parentDAO, "GetInventory") || strings.Contains(parentDAO, "*PlayerInventory") {
				t.Fatal("parent DAO retained child data")
			}
			wire := readProjectFile(t, root, "game/entities/player/player_gen_wire.go")
			if !strings.Contains(wire, "entity.RegisterRemoteDAOViews(db.NewPlayerDao(), EntityKindPlayer)") {
				t.Fatal("local Mirror decoder not registered")
			}
			before, err := snapshotGenerated(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatal(err)
			}
			after, err := snapshotGenerated(root)
			if err != nil {
				t.Fatal(err)
			}
			if changed := diffSnapshot(before, after); len(changed) > 0 {
				t.Fatalf("unstable generation: %v", changed)
			}
			if !testing.Short() {
				useLocalRoostCore(t, root)
				fixture := declaredRuntimeFixture
				if managed {
					fixture = strings.ReplaceAll(fixture, "const managed = false", "const managed = true")
				}
				if err := os.WriteFile(filepath.Join(root, "internal/registry/declared_test.go"), []byte(fixture), 0644); err != nil {
					t.Fatal(err)
				}
				cmd := exec.Command("go", "test", "-count=1", "./internal/registry", "./game/entities/...")
				cmd.Dir = root
				cmd.Env = append(os.Environ(), "GOWORK=off")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("generated runtime: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestDeclaredCompanionKindsRemainReserved(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	a := allocations.Kinds["PlayerInventory"]
	path := filepath.Join(root, "db/def/player.go")
	source := readProjectFile(t, root, "db/def/player.go")
	source = strings.Replace(source, "; Inventory *PlayerInventory `entity:\"companion\"`", "", 1)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, a.File)); !os.IsNotExist(err) {
		t.Fatalf("orphan entity definition: %v", err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	next, err := NextID(root, m, "entity", "")
	if err != nil {
		t.Fatal(err)
	}
	if next == a.Kind {
		t.Fatal("deleted companion kind was recycled")
	}
}

func TestDeclaredCompanionManifestCannotSilentlyRenumberKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	allocation := m.Kinds["PlayerInventory"]
	original := readProjectFile(t, root, allocation.File)
	allocation.Kind = 250
	m.Kinds["PlayerInventory"] = allocation
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "cannot be renumbered") {
		t.Fatalf("renumbering accepted: %v", err)
	}
	if after := readProjectFile(t, root, allocation.File); after != original {
		t.Fatal("failed generation replaced identity")
	}
}

const declaredRuntimeFixture = `package registry_test
import (
 "testing"
 "example.com/declared/internal/registry"
 "example.com/declared/game/entities/player"
 "example.com/declared/game/entities/playerinventory"
 "github.com/tjbdwanghaibo/roost-core/framework/entity"
)
const managed = false
func TestDeclarationIdentityAndLifecycle(t *testing.T) {
 if err:=registry.RegisterAll();err!=nil{t.Fatal(err)}
 manager:=entity.NewEntityManager()
 access:=entity.NewManagerAccess(manager)
 p,err:=access.Create(&entity.EntityCreateParam{IsCreate:true,Kind:player.EntityKindPlayer,UniqueID:73})
 if err!=nil{t.Fatal(err)}
 childID,err:=entity.CompanionID(p.ID(),playerinventory.EntityKindPlayerInventory)
 if err!=nil{t.Fatal(err)}
 if entity.GetUniqueIDFromEntityID(childID)!=p.UniqueID() || childID==p.ID(){t.Fatal("companion identity diverged")}
 if entity.IsEntityKindRemoteManaged(playerinventory.EntityKindPlayerInventory)!=managed{t.Fatal("wrong ownership mode")}
 if !managed {
  child:=manager.Get(childID)
  if child==nil{t.Fatal("local companion was not created automatically")}
  domain:=entity.SnapshotCompanionDomain(child)
  if domain.Root!=p||len(domain.Members)!=2{t.Fatalf("not attached: %+v",domain)}
 }
}
`

// 主实体标记只写 entityKind=<常量>、不写 id= 时，常量的值也占着这个 Kind：伴生不能再分到它，
// 已经分重的清单要在 roost id check 里报出来，而不是等启动注册 panic。
func TestDeclaredCompanionKindSkipsPrincipalKindDeclaredByConstant(t *testing.T) {
	root := declaredCompanionProject(t, false)
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	marker := regexp.MustCompile(`//roost:entity id=[0-9]+ `)
	if !marker.MatchString(source) {
		t.Fatal("fixture marker has no id= to remove")
	}
	source = marker.ReplaceAllString(source, "//roost:entity ")
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	principal := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = ([0-9]+)`).FindStringSubmatch(source)
	if principal == nil {
		t.Fatal("fixture has no literal player kind constant")
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocations.Kinds["PlayerInventory"].Kind; strconv.FormatInt(got, 10) == principal[1] {
		t.Fatalf("companion got kind %d, already used by EntityKindPlayer", got)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	clash := allocations.Kinds["PlayerInventory"]
	clash.Kind, _ = strconv.ParseInt(principal[1], 10, 64)
	allocations.Kinds["PlayerInventory"] = clash
	raw, err := json.MarshalIndent(allocations, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), raw, 0644); err != nil {
		t.Fatal(err)
	}
	// 旧版生成的工程里，生成定义也带着这个号。
	generated := filepath.Join(root, filepath.FromSlash(clash.File))
	body := readProjectFile(t, root, clash.File)
	body = regexp.MustCompile(`(//roost:entity[^\n]*\bid=)[0-9]+`).ReplaceAllString(body, "${1}"+principal[1])
	if err := os.WriteFile(generated, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "duplicate entity id "+principal[1]) {
		t.Fatalf("roost id check missed the clash with EntityKindPlayer: %v", err)
	}

	// 撞的是自己的主实体：这份分配启动即 panic、不可能有存档，generate 重新分号并说明。
	var out bytes.Buffer
	if err := Generate(root, GenerateOptions{Stdout: &out}); err != nil {
		t.Fatalf("generate on the clashing manifest: %v", err)
	}
	if allocations, err = readCompanionManifest(root); err != nil {
		t.Fatal(err)
	}
	renumbered := allocations.Kinds["PlayerInventory"].Kind
	if strconv.FormatInt(renumbered, 10) == principal[1] || !strings.Contains(out.String(), "Reassigning a free kind") {
		t.Fatalf("generate kept companion kind %d clashing with EntityKindPlayer:\n%s", renumbered, out.String())
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check after the reassignment: %v", err)
	}

	// 撞的是别的实体：分不清哪边有数据，generate 停下并给出两种改法，不改任何一方。
	legacy := filepath.Join(root, "internal", "legacy", "legacy.go")
	if err := os.MkdirAll(filepath.Dir(legacy), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(fmt.Sprintf("package legacy\n\n//roost:entity id=%d\ntype Legacy struct{}\n", renumbered)), 0644); err != nil {
		t.Fatal(err)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "internal/legacy/legacy.go") || !strings.Contains(err.Error(), "delete the PlayerInventory entry") {
		t.Fatalf("generate with another entity on the companion kind: %v", err)
	}
	if allocations, err = readCompanionManifest(root); err != nil || allocations.Kinds["PlayerInventory"].Kind != renumbered {
		t.Fatalf("generate renumbered the companion although another entity holds its kind: %+v %v", allocations.Kinds["PlayerInventory"], err)
	}
}

// 主实体的 Kind 常量引用了声明在它后面的同包常量：值照样求得出，伴生不能分到这个号。
func TestDeclaredCompanionKindSkipsPrincipalKindDeclaredByForwardReference(t *testing.T) {
	root := declaredCompanionProject(t, false)
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	source = regexp.MustCompile(`//roost:entity id=[0-9]+ `).ReplaceAllString(source, "//roost:entity ")
	kind := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = ([0-9]+)`)
	principal := kind.FindStringSubmatch(source)
	if principal == nil {
		t.Fatal("fixture has no literal player kind constant")
	}
	source = kind.ReplaceAllString(source, "const EntityKindPlayer entity.EntityKind = basePlayerKind\n\nconst basePlayerKind = "+principal[1])
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocations.Kinds["PlayerInventory"].Kind; strconv.FormatInt(got, 10) == principal[1] {
		t.Fatalf("companion got kind %d, the value EntityKindPlayer takes through a forward reference", got)
	}
}

// 主实体的 Kind 常量按构建目标分文件声明、各目标取值不同：每个取值都占号，伴生要同时避开；
// 主实体标记写了 id= 也一样，否则伴生会分到另一个目标上的取值，那个目标编译失败。
// 已有清单里的伴生号等于其中一个取值时，别的目标上可能已有存档，generate 停下说明，不替人改号。
func TestDeclaredCompanionKindSkipsEveryPerTargetPrincipalKind(t *testing.T) {
	for _, withID := range []bool{false, true} {
		root := declaredCompanionProject(t, false)
		path := filepath.Join(root, "game/entities/player/entity.go")
		source := readProjectFile(t, root, "game/entities/player/entity.go")
		marker := "//roost:entity "
		if withID {
			marker = "//roost:entity id=1 "
		}
		source = regexp.MustCompile(`//roost:entity id=[0-9]+ `).ReplaceAllString(source, marker)
		kind := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = [0-9]+\n`)
		if !kind.MatchString(source) {
			t.Fatal("fixture has no literal player kind constant")
		}
		source = kind.ReplaceAllString(source, "")
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
		for name, value := range map[string]string{"kind_linux.go": "1", "kind_windows.go": "2", "kind_darwin.go": "1"} {
			body := "package player\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\nconst EntityKindPlayer entity.EntityKind = " + value + "\n"
			if err := os.WriteFile(filepath.Join(filepath.Dir(path), name), []byte(body), 0644); err != nil {
				t.Fatal(err)
			}
		}
		if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
			t.Fatalf("id= on the principal %v: %v", withID, err)
		}
		allocations, err := readCompanionManifest(root)
		if err != nil {
			t.Fatal(err)
		}
		got := allocations.Kinds["PlayerInventory"].Kind
		if got == 1 || got == 2 {
			t.Fatalf("id= on the principal %v: companion got kind %d, a value EntityKindPlayer takes on one build target", withID, got)
		}
		m, err := LoadManifest(root)
		if err != nil {
			t.Fatal(err)
		}
		if err := CheckIDs(root, m); err != nil {
			t.Fatalf("id= on the principal %v: roost id check: %v", withID, err)
		}

		// 旧版生成器留下的清单：伴生号是主实体在另一个目标上的取值。
		clash := allocations.Kinds["PlayerInventory"]
		clash.Kind = 2
		allocations.Kinds["PlayerInventory"] = clash
		raw, err := json.MarshalIndent(allocations, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, companionManifestPath), raw, 0644); err != nil {
			t.Fatal(err)
		}
		generated := filepath.Join(root, filepath.FromSlash(clash.File))
		body := readProjectFile(t, root, clash.File)
		body = regexp.MustCompile(`(//roost:entity[^\n]*\bid=)[0-9]+`).ReplaceAllString(body, "${1}2")
		if err := os.WriteFile(generated, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		err = Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "build target") || !strings.Contains(err.Error(), "delete the PlayerInventory entry") {
			t.Fatalf("id= on the principal %v: generate with the companion on a per-target principal kind: %v", withID, err)
		}
		if allocations, err = readCompanionManifest(root); err != nil || allocations.Kinds["PlayerInventory"].Kind != 2 {
			t.Fatalf("id= on the principal %v: generate renumbered a companion that may hold data on another target: %+v %v", withID, allocations.Kinds["PlayerInventory"], err)
		}
	}
}

// 主实体的 Kind 常量生成器求不出值时（这里引用了别的包的常量；生成器不加载别的包），伴生仍可能分到同一个号。
// 同号不能留到启动注册才 panic duplicate entity builder：生成的 registry 列着全部 Kind 常量，重复时工程编译失败。
// 这时在标记上写 id= 只是一个数，常量读不出就核对不了它，generate 不据此改清单里的号；删掉那条记录才重新分号。
func TestDuplicateEntityKindsFailTheBuild(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := declaredCompanionProject(t, false)
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	source = regexp.MustCompile(`//roost:entity id=[0-9]+ `).ReplaceAllString(source, "//roost:entity ")
	kind := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = ([0-9]+)`)
	principal := kind.FindStringSubmatch(source)
	if principal == nil {
		t.Fatal("fixture has no literal player kind constant")
	}
	value, err := strconv.Atoi(principal[1])
	if err != nil {
		t.Fatal(err)
	}
	source = kind.ReplaceAllString(source, fmt.Sprintf("const EntityKindPlayer entity.EntityKind = entity.EntityKind(utf8.UTFMax - %d)", utf8.UTFMax-value))
	source = strings.Replace(source, "import (", "import (\n\"unicode/utf8\"", 1)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := allocations.Kinds["PlayerInventory"].Kind; strconv.FormatInt(got, 10) != principal[1] {
		t.Fatalf("fixture no longer clashes (companion kind %d, principal %s): the build guard needs another constant the ID scan cannot evaluate", got, principal[1])
	}
	useLocalRoostCore(t, root)
	build := exec.Command("go", "build", "./internal/registry")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	output, err := build.CombinedOutput()
	if err == nil || !strings.Contains(string(output), "duplicate case") || !strings.Contains(string(output), "EntityKindPlayerInventory") {
		t.Fatalf("a companion sharing its principal's kind must fail the build with a duplicate case naming the kind; err=%v\n%s", err, output)
	}
	// 给主实体写上 id=：ID 扫描看得见这个号，但常量读不出、核对不了，generate 指出撞号并保留清单。
	source = strings.Replace(source, "//roost:entity ", "//roost:entity id="+principal[1]+" ", 1)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "not confirmed") || !strings.Contains(err.Error(), "delete the PlayerInventory entry") || !strings.Contains(err.Error(), allocations.Kinds["PlayerInventory"].File) {
		t.Fatalf("generate after writing id= on a principal whose constant cannot be read: %v", err)
	}
	if got := companionKind(t, root); strconv.FormatInt(got, 10) != principal[1] {
		t.Fatalf("generate rewrote the stored companion kind %s to %d on an id= it could not verify", principal[1], got)
	}
	// 按提示删掉清单里的记录和生成定义（只删一边会被两份号不一致拦下）：伴生重新分号并避开 id=，工程恢复可编译。
	if err := os.Remove(filepath.Join(root, companionManifestPath)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(allocations.Kinds["PlayerInventory"].File))); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after deleting the companion entry: %v", err)
	}
	build = exec.Command("go", "build", "./internal/registry")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build after the companion was renumbered: %v\n%s", err, output)
	}
}

// perTargetPrincipalKind 把主实体的 Kind 常量从 entity.go 挪到按构建目标分开的文件里，并改写标记行的开头。
func perTargetPrincipalKind(t *testing.T, root, marker string, files map[string]string) {
	t.Helper()
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	source = regexp.MustCompile(`//roost:entity id=[0-9]+ `).ReplaceAllString(source, marker)
	kind := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = [0-9]+\n`)
	if !kind.MatchString(source) {
		t.Fatal("fixture has no literal player kind constant")
	}
	if err := os.WriteFile(path, []byte(kind.ReplaceAllString(source, "")), 0644); err != nil {
		t.Fatal(err)
	}
	for name, decls := range files {
		body := "package player\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n" + decls + "\n"
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), name), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// storedCompanionKind 把清单和生成定义里的伴生号改成 kind，模拟早先已经落盘的分配。
func storedCompanionKind(t *testing.T, root string, kind int64) {
	t.Helper()
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	stored := allocations.Kinds["PlayerInventory"]
	stored.Kind = kind
	allocations.Kinds["PlayerInventory"] = stored
	raw, err := json.MarshalIndent(allocations, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), raw, 0644); err != nil {
		t.Fatal(err)
	}
	body := readProjectFile(t, root, stored.File)
	body = regexp.MustCompile(`(//roost:entity[^\n]*\bid=)[0-9]+`).ReplaceAllString(body, "${1}"+strconv.FormatInt(kind, 10))
	body = regexp.MustCompile(`(const EntityKind\w+ entity\.EntityKind = )[0-9]+`).ReplaceAllString(body, "${1}"+strconv.FormatInt(kind, 10))
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(stored.File)), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func companionKind(t *testing.T, root string) int64 {
	t.Helper()
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	return allocations.Kinds["PlayerInventory"].Kind
}

// 已经写进清单的伴生号，只有在主实体的号在每个构建目标上都读得出、并且都等于它时才自动改。
// 主实体在一个目标上是 2（移位写法）、另一个目标上是 1：清单里的 1 在前一个目标上启动得起来，号下可能有存档。
// generate 要停下指出撞号的目标，不能改成 2 去撞另一个目标。
func TestStoredCompanionKindSurvivesAPrincipalKindThatDiffersAcrossTargets(t *testing.T) {
	root := declaredCompanionProject(t, false)
	perTargetPrincipalKind(t, root, "//roost:entity ", map[string]string{
		"kind_linux.go":   "const EntityKindPlayer entity.EntityKind = 1 << 1",
		"kind_windows.go": "const EntityKindPlayer entity.EntityKind = windowsPlayerKind\n\nconst windowsPlayerKind = 1",
	})
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if got := companionKind(t, root); got == 1 || got == 2 {
		t.Fatalf("new companion got kind %d, the principal's kind on one build target", got)
	}
	storedCompanionKind(t, root, 1)
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "windows/") || !strings.Contains(err.Error(), "delete the PlayerInventory entry") {
		t.Fatalf("generate must stop and name the target where the stored kind clashes: %v", err)
	}
	if got := companionKind(t, root); got != 1 {
		t.Fatalf("generate rewrote the stored companion kind 1 to %d", got)
	}
}

// 标记上的 id= 只写得下一个数。主实体按目标是 2 和 1、标记写 id=1 时，清单里的伴生 1 在取 2 的目标上能启动，
// id= 不能当作“所有目标都是 1”的证据去改号。
func TestStoredCompanionKindSurvivesAnIDMarkerThatHoldsOnOneTargetOnly(t *testing.T) {
	root := declaredCompanionProject(t, false)
	perTargetPrincipalKind(t, root, "//roost:entity id=1 ", map[string]string{
		"kind_linux.go":   "const EntityKindPlayer entity.EntityKind = 2",
		"kind_windows.go": "const EntityKindPlayer entity.EntityKind = 1",
	})
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	storedCompanionKind(t, root, 1)
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "windows/") || !strings.Contains(err.Error(), "delete the PlayerInventory entry") {
		t.Fatalf("generate must stop and name the target where the stored kind clashes: %v", err)
	}
	if got := companionKind(t, root); got != 1 {
		t.Fatalf("generate rewrote the stored companion kind 1 to %d", got)
	}
}

// 主实体在一个目标上读出 1，另一个目标上引用了别的包的常量、读不出。清单里的伴生 1 只确认撞了前一个目标，
// 后一个目标上是什么不知道：generate 说明读到的依据并保留清单，不当成“哪里都撞”去改号。
func TestStoredCompanionKindSurvivesAPrincipalKindThatCannotBeReadOnEveryTarget(t *testing.T) {
	root := declaredCompanionProject(t, false)
	perTargetPrincipalKind(t, root, "//roost:entity ", map[string]string{
		"kind_linux.go":   "import \"unicode/utf8\"\n\nconst EntityKindPlayer entity.EntityKind = utf8.UTFMax - 2",
		"kind_windows.go": "const EntityKindPlayer entity.EntityKind = 1",
	})
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	storedCompanionKind(t, root, 1)
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "not confirmed") || !strings.Contains(err.Error(), "windows/") {
		t.Fatalf("generate must say where the clash was read and that it is not confirmed everywhere: %v", err)
	}
	if got := companionKind(t, root); got != 1 {
		t.Fatalf("generate rewrote the stored companion kind 1 to %d", got)
	}
}

// 主实体在两个目标上都写 anchor + bias，一个是 0 + 2，另一个是 1 + 1，两处都是 2。
// 一个目标的 anchor 不能和另一个目标的 bias 拼出 1：伴生 1 没有撞任何目标，generate 和 id check 都要通过，号保持不变。
func TestPrincipalKindOperandsAreNotCombinedAcrossTargets(t *testing.T) {
	root := declaredCompanionProject(t, false)
	perTargetPrincipalKind(t, root, "//roost:entity ", map[string]string{
		"kind_linux.go":   "const EntityKindPlayer entity.EntityKind = anchor + bias\n\nconst anchor = 0\n\nconst bias = 2",
		"kind_windows.go": "const EntityKindPlayer entity.EntityKind = anchor + bias\n\nconst anchor = 1\n\nconst bias = 1",
	})
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate on a project whose principal is 2 on every target: %v", err)
	}
	storedCompanionKind(t, root, 1)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the companion on 1 and the principal on 2 everywhere: %v", err)
	}
	if got := companionKind(t, root); got != 1 {
		t.Fatalf("generate rewrote the stored companion kind 1 to %d", got)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check: %v", err)
	}
}
