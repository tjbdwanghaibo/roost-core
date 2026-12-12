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

// principalKind 把主实体 Player 标记上的 id= 改成 kind。实体的 Kind 在源码里只写这一处。
func principalKind(t *testing.T, root string, kind int64) {
	t.Helper()
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	marker := regexp.MustCompile(`//roost:entity id=[0-9]+ `)
	if !marker.MatchString(source) {
		t.Fatalf("fixture: the Player marker has no id=:\n%s", source)
	}
	if err := os.WriteFile(path, []byte(marker.ReplaceAllString(source, fmt.Sprintf("//roost:entity id=%d ", kind))), 0644); err != nil {
		t.Fatal(err)
	}
}

// markerKind 读 rel 这个文件里 //roost:entity 标记上的 id=。
func markerKind(t *testing.T, root, rel string) int64 {
	t.Helper()
	match := regexp.MustCompile(`//roost:entity id=([0-9]+) `).FindStringSubmatch(readProjectFile(t, root, rel))
	if match == nil {
		t.Fatalf("%s has no //roost:entity marker with id=", rel)
	}
	kind, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return kind
}

// storedCompanionKind 把清单和生成定义里的伴生号改成 kind，模拟早先已经落盘的分配。
// 那时的清单还不登记手写实体：正好登记在这个号上的手写实体一并去掉，清单里一个号只有一个主。
func storedCompanionKind(t *testing.T, root string, kind int64) {
	t.Helper()
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	stored := allocations.Kinds["PlayerInventory"]
	stored.Kind = kind
	allocations.Kinds["PlayerInventory"] = stored
	for name, record := range allocations.Entities {
		if record.Kind == kind {
			delete(allocations.Entities, name)
		}
	}
	raw, err := json.MarshalIndent(allocations, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), raw, 0644); err != nil {
		t.Fatal(err)
	}
	body := readProjectFile(t, root, stored.File)
	body = regexp.MustCompile(`(//roost:entity id=)[0-9]+`).ReplaceAllString(body, "${1}"+strconv.FormatInt(kind, 10))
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

// 主实体标记上的号占着这个 Kind：伴生分号时跳过它。清单里一个号只有一个主，同一个号登记给两个类型的清单
// 哪条命令都不读。只登记了伴生的旧清单里伴生与主实体同号时，roost id check 报重号，generate 停下、清单不动，
// 换号由人用 roost id reassign 明确地做，让出的号照样退役。
func TestDeclaredCompanionKindNeverSharesItsPrincipalsKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principal := markerKind(t, root, "game/entities/player/entity.go")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if got := companionKind(t, root); got == principal {
		t.Fatalf("companion got kind %d, the id= on the Player marker", got)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	clash := allocations.Kinds["PlayerInventory"]
	clash.Kind = principal
	allocations.Kinds["PlayerInventory"] = clash
	writeLedger := func() {
		t.Helper()
		raw, err := json.MarshalIndent(allocations, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, companionManifestPath), raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	// 清单里同一个号登记给了两个类型：一个号只有一个主，这样的清单不读，哪条命令都先报它。
	writeLedger()
	for name, run := range map[string]func() error{
		"roost id check": func() error { return CheckIDs(root, m) },
		"roost generate": func() error { return Generate(root, GenerateOptions{Stdout: io.Discard}) },
		"roost id reassign": func() error {
			return runID([]string{"reassign", "PlayerInventory", "--root", root}, io.Discard, io.Discard)
		},
	} {
		if err := run(); err == nil || !strings.Contains(err.Error(), "one owner") || !strings.Contains(err.Error(), "Player") || !strings.Contains(err.Error(), "PlayerInventory") {
			t.Fatalf("%s on a manifest that records kind %d for Player and for PlayerInventory: %v", name, principal, err)
		}
	}
	// 还不登记手写实体的生成器留下的清单只有伴生，伴生的号与主实体标记上的相同，生成定义也带着这个号。
	allocations.Entities = nil
	writeLedger()
	storedCompanionKind(t, root, principal)
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("duplicate entity id %d", principal)) {
		t.Fatalf("roost id check missed the clash with the Player marker: %v", err)
	}

	// 撞的是自己的主实体：generate 也只停下说明、清单不动。
	// 当前声明冲突说明不了这个号历史上没用过，换号要人用 roost id reassign 明确地做。
	stored := readProjectFile(t, root, companionManifestPath)
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "game/entities/player/entity.go") || !strings.Contains(err.Error(), "roost id reassign PlayerInventory") {
		t.Fatalf("generate on the clashing manifest: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != stored {
		t.Fatalf("generate rewrote the manifest:\n%s", got)
	}
	var out bytes.Buffer
	if err := runID([]string{"reassign", "PlayerInventory", "--root", root}, &out, io.Discard); err != nil {
		t.Fatalf("roost id reassign: %v", err)
	}
	if !strings.Contains(out.String(), "no longer resolve to PlayerInventory") || !strings.Contains(out.String(), "not migrated") {
		t.Fatalf("roost id reassign must say what the move costs:\n%s", out.String())
	}
	if allocations, err = readCompanionManifest(root); err != nil {
		t.Fatal(err)
	}
	// 让出的号照样退役：号登记在伴生名下，主实体的标记写着它不说明主实体用它建过 EntityID，命令不替人把号转过去。
	renumbered := allocations.Kinds["PlayerInventory"].Kind
	if renumbered == principal || len(allocations.Retired) != 1 || allocations.Retired[0] != (retiredKind{Kind: principal, Owner: "PlayerInventory"}) {
		t.Fatalf("after roost id reassign: kind %d, retired %v", renumbered, allocations.Retired)
	}
	if got := markerKind(t, root, clash.File); got != renumbered {
		t.Fatalf("after roost id reassign the generated definition says id=%d, the manifest records %d", got, renumbered)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "retired") || !strings.Contains(err.Error(), "PlayerInventory gave it up") || !strings.Contains(err.Error(), fmt.Sprintf("roost id release %d", principal)) {
		t.Fatalf("generate with Player on the kind PlayerInventory gave up: %v", err)
	}
	// 确认伴生从没用这个号建过实体的人，明确执行 roost id release 把它放出来，主实体才登记得上。
	if err := runID([]string{"release", strconv.FormatInt(principal, 10), "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id release %d: %v", principal, err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != principal {
		t.Fatalf("generate recorded kind %d for Player, want %d", got, principal)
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
	if err == nil || !strings.Contains(err.Error(), "internal/legacy/legacy.go") || !strings.Contains(err.Error(), "roost id reassign PlayerInventory") {
		t.Fatalf("generate with another entity on the companion kind: %v", err)
	}
	if allocations, err = readCompanionManifest(root); err != nil || allocations.Kinds["PlayerInventory"].Kind != renumbered {
		t.Fatalf("generate renumbered the companion although another entity holds its kind: %+v %v", allocations.Kinds["PlayerInventory"], err)
	}
}

// 清单里的号是存储身份：已经用它建过的 EntityID 要一直指向这个伴生。旧版本留下的清单只记了伴生、
// 没记手写实体，主实体改到伴生的号上时没有登记可对照。
// 历史上两者不同号、进程跑过，generate 只能停下，不能替人改号。
func TestGenerateNeverRewritesAStoredCompanionKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if got := companionKind(t, root); got != 1 {
		t.Fatalf("fixture: companion kind = %d, want 1 beside a principal on 2", got)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	allocations.Entities = nil
	if err := writeCompanionManifest(root, allocations); err != nil {
		t.Fatal(err)
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	definition := readProjectFile(t, root, allocations.Kinds["PlayerInventory"].File)
	principalKind(t, root, 1)
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "roost id reassign PlayerInventory") {
		t.Fatalf("generate must stop on a stored kind its principal now takes and point at the explicit command: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("generate rewrote the manifest:\n%s", got)
	}
	if got := readProjectFile(t, root, allocations.Kinds["PlayerInventory"].File); got != definition {
		t.Fatalf("generate rewrote the companion definition:\n%s", got)
	}
}

// savedEntityIDProbe 在生成工程里用真实注册表回答两件事：当前版本给 PlayerInventory/9001 建出的完整 EntityID，
// 以及 saved 这个早先存下的 EntityID 现在落到哪个构造函数上。
func savedEntityIDProbe(t *testing.T, root string, saved int64) (current int64, builder string) {
	t.Helper()
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Base(filepath.Dir(allocations.Kinds["PlayerInventory"].File))
	probe := `package registry_test

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"testing"

	"example.com/declared/game/entities/` + pkg + `"
	"example.com/declared/internal/registry"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
)

func TestSavedEntityID(t *testing.T) {
	if err := registry.RegisterAll(); err != nil {
		t.Fatal(err)
	}
	current, err := entity.BuildEntityID(9001, ` + pkg + `.EntityKindPlayerInventory)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := strconv.ParseInt(os.Getenv("SAVED_ENTITY_ID"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	name := "none"
	if b := entity.GetEntityBuilderParam(entity.GetEntityKindFromID(saved)); b != nil {
		name = runtime.FuncForPC(reflect.ValueOf(b.Builder).Pointer()).Name()
	}
	fmt.Printf("probe current=%d builder=%s\n", current, name)
}
`
	if err := os.WriteFile(filepath.Join(root, "internal/registry/saved_entity_id_test.go"), []byte(probe), 0644); err != nil {
		t.Fatal(err)
	}
	run := exec.Command("go", "test", "-count=1", "-v", "-run", "^TestSavedEntityID$", "./internal/registry")
	run.Dir = root
	run.Env = append(generatedProjectGoEnv(), "SAVED_ENTITY_ID="+strconv.FormatInt(saved, 10))
	output, err := run.CombinedOutput()
	if err != nil {
		t.Fatalf("registry probe: %v\n%s", err, output)
	}
	match := regexp.MustCompile(`probe current=(-?[0-9]+) builder=(\S+)`).FindSubmatch(output)
	if match == nil {
		t.Fatalf("registry probe printed no result:\n%s", output)
	}
	if current, err = strconv.ParseInt(string(match[1]), 10, 64); err != nil {
		t.Fatal(err)
	}
	return current, string(match[2])
}

// 升级验收：存下早先版本为伴生建出的完整 EntityID，之后每次 generate 成功，这个 ID 在真实注册表里
// 都要落到原来的构造函数上，当前版本给同一个伴生建出的 ID 也不变。只看新版本能编译、能启动查不出这件事：
// 号被悄悄换掉时两者都正常，旧 ID 却指到了别的实体类型上。
func TestSavedEntityIDKeepsItsBuilderAcrossGenerate(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	// 主实体 Player 的 Kind 是 2、伴生分到 1 的工程为 PlayerInventory/9001 建出的完整 EntityID。
	const saved int64 = 9217029
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	useLocalRoostCore(t, root)
	current, original := savedEntityIDProbe(t, root, saved)
	if current != saved || !strings.Contains(original, "/game/entities/playerinventory.") {
		t.Fatalf("fixture: PlayerInventory/9001 = %d built by %s, want %d built by the companion", current, original, saved)
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	definition := readProjectFile(t, root, "game/entities/playerinventory/entity_declared.go")
	unchanged := func(step string) {
		t.Helper()
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("%s: generate rewrote %s:\n%s", step, companionManifestPath, got)
		}
		if got := readProjectFile(t, root, "game/entities/playerinventory/entity_declared.go"); got != definition {
			t.Fatalf("%s: generate rewrote the companion definition:\n%s", step, got)
		}
	}
	resolves := func(step string) {
		t.Helper()
		current, builder := savedEntityIDProbe(t, root, saved)
		if current != saved || builder != original {
			t.Fatalf("%s: saved EntityID %d now resolves to %s (was %s); PlayerInventory/9001 is now %d", step, saved, builder, original, current)
		}
		var named bytes.Buffer
		if err := runID([]string{"entity", "--unique", "9001", "--entity", "PlayerInventory", "--root", root}, &named, io.Discard); err != nil || !strings.Contains(named.String(), "entity_id: "+strconv.FormatInt(saved, 10)+"\n") {
			t.Fatalf("%s: roost id entity --entity PlayerInventory disagrees with the registry (%d): %v\n%s", step, saved, err, named.String())
		}
	}

	// 再 generate 一次，什么都没改：清单和定义不动，旧 ID 仍指向伴生。
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate again with nothing changed: %v", err)
	}
	unchanged("generate again")
	resolves("generate again")

	// 主实体改号，改到伴生的号上或改到没人用的号上，generate 都停下，什么都不改。
	for _, moved := range []int64{1, 3} {
		principalKind(t, root, moved)
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("roost id reassign Player --kind %d", moved)) {
			t.Fatalf("generate with the principal moved from 2 to %d: %v", moved, err)
		}
		unchanged(fmt.Sprintf("principal moved to %d", moved))
	}

	// 把主实体改回去，工程恢复，旧 ID 仍指向伴生。
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the principal back on 2: %v", err)
	}
	unchanged("principal restored")
	resolves("principal restored")

	// 对照：明确执行换号后，旧 ID 才不再指向伴生。探针分得出这两种结果，上面的“不变”不是它看不见。
	if err := runID([]string{"reassign", "PlayerInventory", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id reassign: %v", err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	moved, builder := savedEntityIDProbe(t, root, saved)
	if moved == saved || builder == original {
		t.Fatalf("after roost id reassign the saved EntityID %d still resolves to %s and PlayerInventory/9001 is %d", saved, builder, moved)
	}
	var named bytes.Buffer
	if err := runID([]string{"entity", "--unique", "9001", "--entity", "PlayerInventory", "--root", root}, &named, io.Discard); err != nil || !strings.Contains(named.String(), "entity_id: "+strconv.FormatInt(moved, 10)+"\n") {
		t.Fatalf("after roost id reassign, roost id entity --entity PlayerInventory disagrees with the registry (%d): %v\n%s", moved, err, named.String())
	}
}

// roost id reassign 是改已落盘伴生号的唯一入口：清单和生成定义一起改，让出的号记进清单的 retired。
// retired 里的号之后不分给任何类型（新伴生、roost id next 都跳过），也不能再用这条命令挪回去；
// 用旧号建过的 EntityID 还在外面，号一旦交给别的类型，那些 ID 就会指到它上面。
func TestRoostIDReassignRetiresTheOldKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	before := companionKind(t, root)
	principal := markerKind(t, root, "game/entities/player/entity.go")
	reassign := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runID(append(append([]string{"reassign"}, args...), "--root", root), &out, io.Discard)
		return out.String(), err
	}

	manifest := readProjectFile(t, root, companionManifestPath)
	for name, args := range map[string][]string{
		"a DAO the manifest does not list": {"PlayerBag"},
		"the principal's kind":             {"PlayerInventory", "--kind", strconv.FormatInt(principal, 10)},
		"the kind it already has":          {"PlayerInventory", "--kind", strconv.FormatInt(before, 10)},
		"a kind outside ids.entity":        {"PlayerInventory", "--kind", strconv.FormatInt(m.IDs["entity"].Max+1, 10)},
		"no DAO name":                      {},
	} {
		if out, err := reassign(args...); err == nil {
			t.Fatalf("roost id reassign onto %s succeeded:\n%s", name, out)
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("a refused roost id reassign (%s) rewrote the manifest:\n%s", name, got)
		}
	}

	out, err := reassign("PlayerInventory")
	if err != nil {
		t.Fatalf("roost id reassign: %v", err)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	stored := allocations.Kinds["PlayerInventory"]
	moved := stored.Kind
	if moved == before || moved == principal || len(allocations.Retired) != 1 || allocations.Retired[0] != (retiredKind{Kind: before, Owner: "PlayerInventory"}) {
		t.Fatalf("after roost id reassign: kind %d -> %d, retired %v", before, moved, allocations.Retired)
	}
	if !strings.Contains(out, fmt.Sprintf("kind %d -> %d", before, moved)) || !strings.Contains(out, "not migrated") || !strings.Contains(out, "roost generate") {
		t.Fatalf("roost id reassign must report the move, what it costs and the next step:\n%s", out)
	}
	// 生成定义上写着号的只有标记的 id=，常量在接线文件里，由下一次 generate 按标记生成。
	definition := readProjectFile(t, root, stored.File)
	if !strings.Contains(definition, fmt.Sprintf("//roost:entity id=%d ", moved)) || strings.Contains(definition, "entity.EntityKind = ") || strings.Contains(definition, "entityKind=") {
		t.Fatalf("the generated definition should carry kind %d on its marker and nowhere else:\n%s", moved, definition)
	}
	if _, err := reassign("PlayerInventory", "--kind", strconv.FormatInt(before, 10)); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("moving back onto the retired kind must be refused: %v", err)
	}

	// 再加一个伴生：它是新出现的类型，自动分号，但不拿 retired 里的号。
	defs := readProjectFile(t, root, "db/def/player.go")
	defs = strings.Replace(defs, "`entity:\"companion\"` }", "`entity:\"companion\"`; Mail *PlayerMail `entity:\"companion\"` }", 1)
	defs += "//roost:dao coll=mail db=game\ntype PlayerMail struct { Items []int64 `store:\"1\"` }\n"
	if err := os.WriteFile(filepath.Join(root, "db/def/player.go"), []byte(defs), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	if allocations, err = readCompanionManifest(root); err != nil {
		t.Fatal(err)
	}
	mail := allocations.Kinds["PlayerMail"].Kind
	if mail == 0 || mail == before || mail == moved || allocations.Kinds["PlayerInventory"].Kind != moved || len(allocations.Retired) != 1 || allocations.Retired[0].Kind != before {
		t.Fatalf("after generate: PlayerInventory %d, PlayerMail %d, retired %v (retired kind was %d)", allocations.Kinds["PlayerInventory"].Kind, mail, allocations.Retired, before)
	}
	next, err := NextID(root, m, "entity", "")
	if err != nil {
		t.Fatal(err)
	}
	if next == before || next == moved || next == mail {
		t.Fatalf("roost id next entity = %d: retired %d, PlayerInventory %d, PlayerMail %d", next, before, moved, mail)
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check: %v", err)
	}
	if wire := readProjectFile(t, root, "game/entities/playerinventory/player_inventory_gen_wire.go"); !strings.Contains(wire, fmt.Sprintf("const EntityKindPlayerInventory entity.EntityKind = %d\n", moved)) {
		t.Fatalf("the companion wiring does not declare its kind constant as %d:\n%s", moved, wire)
	}
}

// recordedEntityKinds 读清单里登记的手写实体 Kind。
func recordedEntityKinds(t *testing.T, root string) map[string]int64 {
	t.Helper()
	ledger, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int64{}
	for name, record := range ledger.Entities {
		kinds[name] = record.Kind
	}
	return kinds
}

// 手写实体的 Kind 也是存储身份。generate 第一次见到它时登记进清单，之后标记上的号变了就停下。
// 新号有没有人占都一样：没人占的号最危险，生成、编译、启动都正常，原来的 EntityID 却找不到这个类型了。
func TestGenerateRefusesAChangedHandwrittenEntityKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != 2 {
		t.Fatalf("generate recorded kind %d for Player, want 2", got)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	wire := readProjectFile(t, root, "game/entities/player/player_gen_wire.go")
	principalKind(t, root, 7)
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Player is recorded with kind 2") || !strings.Contains(err.Error(), "now says id=7") || !strings.Contains(err.Error(), "roost id reassign Player --kind 7") {
		t.Fatalf("generate with the Player kind moved from 2 to 7: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("generate rewrote the manifest:\n%s", got)
	}
	// 接线里的常量也没有跟着标记变：它只按登记的号生成。
	if got := readProjectFile(t, root, "game/entities/player/player_gen_wire.go"); got != wire {
		t.Fatalf("a refused generate rewrote the Player wiring:\n%s", got)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "Player is recorded with kind 2") {
		t.Fatalf("roost id check with the Player kind moved from 2 to 7: %v", err)
	}
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the Player kind back on 2: %v", err)
	}
}

// 删掉的手写实体，号留在清单里：新类型拿不到它，roost id next 也跳过它。
// 实体改名用 roost id rename 把登记挪到新名字下，是一次明确的操作；不靠“旧名字不见了、新名字用同一个号”去猜。
func TestRecordedKindOfARemovedEntityIsNotReused(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if _, err := Add(root, AddOptions{Kind: "entity", Name: "Guild"}); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	guild := recordedEntityKinds(t, root)["Guild"]
	if guild == 0 {
		t.Fatal("generate did not record the kind of Guild")
	}
	if err := os.RemoveAll(filepath.Join(root, "game/entities/guild")); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after removing Guild: %v", err)
	}
	if got := recordedEntityKinds(t, root)["Guild"]; got != guild {
		t.Fatalf("removing Guild dropped its recorded kind %d (now %d)", guild, got)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if next, err := NextID(root, m, "entity", ""); err != nil || next == guild {
		t.Fatalf("roost id next entity = %d, %v: the kind of the removed Guild was recycled", next, err)
	}
	if _, err := Add(root, AddOptions{Kind: "entity", Name: "Team"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "game/entities/team/entity.go")
	source := readProjectFile(t, root, "game/entities/team/entity.go")
	source = regexp.MustCompile(`//roost:entity id=[0-9]+ `).ReplaceAllString(source, fmt.Sprintf("//roost:entity id=%d ", guild))
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Guild") || !strings.Contains(err.Error(), fmt.Sprintf("kind %d", guild)) || !strings.Contains(err.Error(), "roost id rename Guild Team") {
		t.Fatalf("generate with Team on the kind recorded for the removed Guild: %v", err)
	}

	// Team 就是改了名的 Guild：用命令把登记挪过去。
	if err := runID([]string{"rename", "Guild", "Team", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id rename Guild Team: %v", err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after renaming the entry to Team: %v", err)
	}
	if kinds := recordedEntityKinds(t, root); kinds["Team"] != guild || kinds["Guild"] != 0 {
		t.Fatalf("after roost id rename the ledger records %v, want Team on %d and no Guild", kinds, guild)
	}
}

// Kind 只写在标记的 id= 上，没写就没法登记，generate 停下说明要写什么。早先写常量名的 entityKind= 已经移除，
// 还写着它的标记同样被拒绝，报错说明号现在写在哪。
func TestGenerateNeedsTheKindOnTheEntityMarker(t *testing.T) {
	root := declaredCompanionProject(t, false)
	marker := func(prefix string) {
		t.Helper()
		path := filepath.Join(root, "game/entities/player/entity.go")
		source := readProjectFile(t, root, "game/entities/player/entity.go")
		line := regexp.MustCompile(`//roost:entity [^\n]*category=`)
		if !line.MatchString(source) {
			t.Fatalf("fixture: no //roost:entity marker with category=:\n%s", source)
		}
		if err := os.WriteFile(path, []byte(line.ReplaceAllString(source, "//roost:entity "+prefix+"category=")), 0644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	marker("")
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Player") || !strings.Contains(err.Error(), "has no id=") || !strings.Contains(err.Error(), "write id=<n>") {
		t.Fatalf("generate with no id= on the Player marker: %v", err)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "entity Player") || !strings.Contains(err.Error(), "has no id= on its //roost:entity marker") {
		t.Fatalf("roost id check with no id= on the Player marker: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, companionManifestPath)); !os.IsNotExist(err) {
		t.Fatalf("generate wrote %s although the Player marker has no kind (stat: %v)", companionManifestPath, err)
	}
	marker("id=2 entityKind=EntityKindPlayer ")
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), `marker option "entityKind" was removed`) || !strings.Contains(err.Error(), "id=") {
		t.Fatalf("generate with entityKind= on the Player marker: %v", err)
	}
	marker("id=2 ")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with id=2 on the marker: %v", err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != 2 {
		t.Fatalf("generate recorded kind %d for Player, want the 2 written as id=", got)
	}
}

// 手写实体确实要换号时也走 roost id reassign，和伴生一样：命令先写清单，再把标记上的 id= 改成新号，旧号进 retired。
// 也可以先手改标记上的 id=，再不带 --kind 跑，按标记上的号换。
// 清单是提交点：标记所在的文件写不了时停在动清单之前；清单写完、标记没写完时，标记上是这个类型自己让出的号，
// generate 与 roost id check 认得出来并说明，再跑同一条命令补完。
func TestRoostIDReassignMovesAHandwrittenEntityKind(t *testing.T) {
	const entityFile = "game/entities/player/entity.go"
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	reassign := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runID(append(append([]string{"reassign"}, args...), "--root", root), &out, io.Discard)
		return out.String(), err
	}
	retired := func() []retiredKind {
		t.Helper()
		ledger, err := readCompanionManifest(root)
		if err != nil {
			t.Fatal(err)
		}
		return ledger.Retired
	}
	unchanged := func(when, manifest, source string) {
		t.Helper()
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("%s: the manifest was rewritten:\n%s", when, got)
		}
		if got := readProjectFile(t, root, entityFile); got != source {
			t.Fatalf("%s: %s was rewritten:\n%s", when, entityFile, got)
		}
	}

	// 拒绝的几种：换到别的类型占着的号上、换到自己现在的号上、什么都没改又不给新号。
	manifest, source := readProjectFile(t, root, companionManifestPath), readProjectFile(t, root, entityFile)
	if out, err := reassign("Player", "--kind", strconv.FormatInt(companionKind(t, root), 10)); err == nil {
		t.Fatalf("roost id reassign onto the companion's kind succeeded:\n%s", out)
	}
	if out, err := reassign("Player", "--kind", "2"); err == nil {
		t.Fatalf("roost id reassign onto the kind Player already has succeeded:\n%s", out)
	}
	if out, err := reassign("Player"); err == nil || !strings.Contains(err.Error(), "pass --kind <n>") {
		t.Fatalf("roost id reassign Player with the marker still on its recorded kind: %v\n%s", err, out)
	}
	unchanged("after the refused commands", manifest, source)

	// --kind 7：命令自己改清单和标记。
	out, err := reassign("Player", "--kind", "7")
	if err != nil || !strings.Contains(out, "kind 2 -> 7") || !strings.Contains(out, "not migrated") || !strings.Contains(out, entityFile) || !strings.Contains(out, "roost generate") {
		t.Fatalf("roost id reassign Player --kind 7 must report the move, what it costs, the file it rewrote and the next step: %v\n%s", err, out)
	}
	if got := readProjectFile(t, root, entityFile); !strings.Contains(got, "//roost:entity id=7 ") || got != strings.Replace(source, "//roost:entity id=2 ", "//roost:entity id=7 ", 1) {
		t.Fatalf("roost id reassign Player --kind 7 should change the id= on the marker and nothing else:\n%s", got)
	}
	if got, gaveUp := recordedEntityKinds(t, root)["Player"], retired(); got != 7 || len(gaveUp) != 1 || gaveUp[0] != (retiredKind{Kind: 2, Owner: "Player"}) {
		t.Fatalf("after roost id reassign: Player %d, retired %v", got, gaveUp)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	if wire := readProjectFile(t, root, "game/entities/player/player_gen_wire.go"); !strings.Contains(wire, "const EntityKindPlayer entity.EntityKind = 7\n") {
		t.Fatalf("the Player wiring does not declare its kind constant as 7:\n%s", wire)
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check: %v", err)
	}
	if next, err := NextID(root, m, "entity", ""); err != nil || next == 2 || next == 7 {
		t.Fatalf("roost id next entity = %d, %v", next, err)
	}
	if _, err := reassign("Player", "--kind", "2"); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("moving back onto the retired kind must be refused: %v", err)
	}

	// 先手改标记，再不带 --kind 跑：按标记上的号换，标记不用再改。
	principalKind(t, root, 9)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "roost id reassign Player --kind 9") {
		t.Fatalf("generate with the Player marker moved from 7 to 9: %v", err)
	}
	if out, err = reassign("Player"); err != nil || !strings.Contains(out, "kind 7 -> 9") || !strings.Contains(out, "not migrated") {
		t.Fatalf("roost id reassign Player after editing the marker to id=9: %v\n%s", err, out)
	}
	if got, gaveUp, marked := recordedEntityKinds(t, root)["Player"], retiredKinds(t, root), markerKind(t, root, entityFile); got != 9 || marked != 9 || len(gaveUp) != 2 || gaveUp[2] != "Player" || gaveUp[7] != "Player" {
		t.Fatalf("after roost id reassign: Player recorded %d, marker id=%d, retired %v", got, marked, gaveUp)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the second reassignment: %v", err)
	}
	if wire := readProjectFile(t, root, "game/entities/player/player_gen_wire.go"); !strings.Contains(wire, "const EntityKindPlayer entity.EntityKind = 9\n") {
		t.Fatalf("the Player wiring does not declare its kind constant as 9:\n%s", wire)
	}

	// 标记所在的文件写不了：停在动清单之前。
	manifest, source = readProjectFile(t, root, companionManifestPath), readProjectFile(t, root, entityFile)
	if os.Geteuid() != 0 {
		path := filepath.Join(root, filepath.FromSlash(entityFile))
		if err := os.Chmod(path, 0444); err != nil {
			t.Fatal(err)
		}
		_, err := reassign("Player", "--kind", "11")
		if chmodErr := os.Chmod(path, 0644); chmodErr != nil {
			t.Fatal(chmodErr)
		}
		if err == nil || !strings.Contains(err.Error(), "cannot be rewritten, so nothing was changed") || !strings.Contains(err.Error(), entityFile) {
			t.Fatalf("roost id reassign with a read-only %s: %v", entityFile, err)
		}
		unchanged("after roost id reassign on a read-only file", manifest, source)
	}

	// 清单写完、标记没写完：清单已是 9，标记还停在 Player 自己让出的 7 上。
	interrupt := func() {
		t.Helper()
		principalKind(t, root, 7)
	}
	for _, again := range [][]string{{"Player"}, {"Player", "--kind", "9"}} {
		interrupt()
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "a roost id reassign did not finish") || !strings.Contains(err.Error(), "roost id reassign Player") || strings.Contains(err.Error(), "--kind 7") {
			t.Fatalf("generate with the marker still on the kind Player gave up: %v", err)
		}
		if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "a roost id reassign did not finish") || !strings.Contains(err.Error(), entityFile) {
			t.Fatalf("roost id check with the marker still on the kind Player gave up: %v", err)
		}
		out, err := reassign(again...)
		if err != nil || !strings.Contains(out, "already records kind 9") || !strings.Contains(out, "did not finish") || !strings.Contains(out, entityFile) || strings.Contains(out, "->") {
			t.Fatalf("roost id reassign %v after an interrupted one must only finish the marker: %v\n%s", again, err, out)
		}
		unchanged(fmt.Sprintf("after roost id reassign %v finished the marker", again), manifest, source)
		if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
			t.Fatalf("generate after roost id reassign %v finished the marker: %v", again, err)
		}
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check: %v", err)
	}
}

// entityIdentity 是清单里登记的一个实体的身份：Kind，以及写进 EntityID 的分类位和 Remote 位。
// 手写实体在 entities 下按名字找，DAO 声明的伴生在 kinds 下按实体名找；没有登记这两位时 ok 为 false。
type recordedIdentity struct {
	Kind         int64  `json:"kind"`
	CategoryBits *int64 `json:"category_bits"`
	Remote       *bool  `json:"remote"`
	Entity       string `json:"entity"`
}

func entityIdentity(t *testing.T, root, name string) (kind, categoryBits int64, remote, ok bool) {
	t.Helper()
	var ledger struct {
		Kinds    map[string]json.RawMessage `json:"kinds"`
		Entities map[string]json.RawMessage `json:"entities"`
	}
	if err := json.Unmarshal([]byte(readProjectFile(t, root, companionManifestPath)), &ledger); err != nil {
		t.Fatal(err)
	}
	found := recordedIdentity{}
	if raw, has := ledger.Entities[name]; has {
		if err := json.Unmarshal(raw, &found); err != nil {
			return 0, 0, false, false
		}
	}
	for _, raw := range ledger.Kinds {
		var companion recordedIdentity
		if err := json.Unmarshal(raw, &companion); err == nil && companion.Entity == name {
			found = companion
		}
	}
	if found.CategoryBits == nil || found.Remote == nil {
		return found.Kind, 0, false, false
	}
	return found.Kind, *found.CategoryBits, *found.Remote, true
}

// rewriteProjectFile 把工程文件里的 old 换成 replacement（一处），找不到 old 时测试失败。
func rewriteProjectFile(t *testing.T, root, rel, old, replacement string) {
	t.Helper()
	source := readProjectFile(t, root, rel)
	if !strings.Contains(source, old) {
		t.Fatalf("%s does not contain %q:\n%s", rel, old, source)
	}
	if err := os.WriteFile(filepath.Join(root, filepath.FromSlash(rel)), []byte(strings.Replace(source, old, replacement, 1)), 0644); err != nil {
		t.Fatal(err)
	}
}

const guildEntityFile = "game/entities/guild/entity.go"

// guildProject 在伴生夹具上加一个手写实体 Guild（骨架写 category=entity.EntityCategoryOther），还没有跑 generate。
func guildProject(t *testing.T) string {
	t.Helper()
	root := declaredCompanionProject(t, false)
	if _, err := Add(root, AddOptions{Kind: "entity", Name: "Guild"}); err != nil {
		t.Fatal(err)
	}
	return root
}

// EntityID 的低两位是分类（取值 & 3），最高一位是 Remote 位，都由实体类型决定。generate 第一次见到实体时
// 把这两样和 Kind 一起登记，登记的内容与 roost id entity 换算出的 ID 一致。
func TestGenerateRecordsCategoryBitsAndRemoteBit(t *testing.T) {
	root := guildProject(t)
	// Player(4) 的低两位是 0，Other(5) 是 1。
	rewriteProjectFile(t, root, "game/entities/player/entity.go", "category=entity.EntityCategoryOther", "category=entity.EntityCategoryPlayer")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]int64{"Player": 0, "Guild": 1, "PlayerInventory": 1} {
		kind, bits, remote, ok := entityIdentity(t, root, name)
		if !ok || kind == 0 || bits != want || remote {
			t.Errorf("%s recorded as kind=%d category_bits=%d remote=%t (recorded=%t), want category_bits=%d remote=false", name, kind, bits, remote, ok, want)
		}
	}
	managed := declaredCompanionProject(t, true)
	if err := Generate(managed, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	// 托管伴生在 EntityCategoryRemote(1)，带 Remote 位。
	if kind, bits, remote, ok := entityIdentity(t, managed, "PlayerInventory"); !ok || kind == 0 || bits != 1 || !remote {
		t.Fatalf("managed companion recorded as kind=%d category_bits=%d remote=%t (recorded=%t)", kind, bits, remote, ok)
	}
}

// 分类登记之后改了，新建出的 EntityID 低两位就和已经存下的对不上。generate 与 roost id check 都停下，清单不动。
// 锁序变了、低两位没变的改动不影响 EntityID，不拦。
func TestGenerateRefusesAChangedEntityCategory(t *testing.T) {
	root := guildProject(t)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	// Other(5) 的低两位是 1；World(2)、PlayerScoped(3)、Player(4) 分别是 2、3、0。
	for _, category := range []string{"World", "PlayerScoped", "Player"} {
		rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategory"+category)
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "Guild is recorded with category bits 1") || !strings.Contains(err.Error(), "roost id reassign Guild") {
			t.Fatalf("generate with Guild moved from Other to %s: %v", category, err)
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("generate rewrote the manifest after Guild moved to %s:\n%s", category, got)
		}
		if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "Guild is recorded with category bits 1") {
			t.Fatalf("roost id check with Guild moved from Other to %s: %v", category, err)
		}
		rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategory"+category, "category=entity.EntityCategoryOther")
	}
	// Remote(1) 的低两位也是 1，没有 remote=managed 就没有 Remote 位：EntityID 不变。
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategoryRemote")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with Guild moved from Other to Remote, which leaves its EntityIDs as they were: %v", err)
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check with Guild moved from Other to Remote: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("a category change that keeps the bits rewrote the manifest:\n%s", got)
	}
}

// 实体生成器不分大小写地认 remote=managed（Managed、MANAGED 都是托管）。登记清单时也要这么认，
// 否则生成的注册带 Remote 位、清单却记成没有，进程启动时对不上，`roost id reassign` 也改不回来。
func TestGenerateRecordsTheRemoteBitWhateverTheCaseOfManaged(t *testing.T) {
	for _, spelling := range []string{"Managed", "MANAGED", "managed"} {
		t.Run(spelling, func(t *testing.T) {
			root := guildProject(t)
			rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategoryRemote remote="+spelling)
			rewriteProjectFile(t, root, guildEntityFile, "*entity.EntityBase", "*entity.RemoteEntityBase")
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatal(err)
			}
			if kind, bits, remote, ok := entityIdentity(t, root, "Guild"); !ok || kind == 0 || bits != 1 || !remote {
				t.Fatalf("remote=%s recorded as kind=%d category_bits=%d remote=%t (recorded=%t), want the Remote bit", spelling, kind, bits, remote, ok)
			}
		})
	}
}

// Remote 位随 remote=managed：登记之后加上或去掉它，EntityID 的最高一位就变了。
func TestGenerateRefusesAChangedRemoteBit(t *testing.T) {
	root := guildProject(t)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	// 分类位仍是 1（Other 与 Remote 同余），只有 Remote 位变。
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategoryRemote remote=managed")
	rewriteProjectFile(t, root, guildEntityFile, "*entity.EntityBase", "*entity.RemoteEntityBase")
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Guild is recorded without the Remote bit") || !strings.Contains(err.Error(), "roost id reassign Guild") {
		t.Fatalf("generate with Guild turned remote=managed: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("generate rewrote the manifest:\n%s", got)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "Guild is recorded without the Remote bit") {
		t.Fatalf("roost id check with Guild turned remote=managed: %v", err)
	}

	// 反过来：一开始就是托管实体，登记带 Remote 位，去掉 remote=managed 同样停下。
	other := guildProject(t)
	rewriteProjectFile(t, other, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategoryRemote remote=managed")
	rewriteProjectFile(t, other, guildEntityFile, "*entity.EntityBase", "*entity.RemoteEntityBase")
	if err := Generate(other, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with a managed Guild: %v", err)
	}
	if _, bits, remote, ok := entityIdentity(t, other, "Guild"); !ok || bits != 1 || !remote {
		t.Fatalf("managed Guild recorded as category_bits=%d remote=%t (recorded=%t)", bits, remote, ok)
	}
	rewriteProjectFile(t, other, guildEntityFile, "category=entity.EntityCategoryRemote remote=managed", "category=entity.EntityCategoryRemote")
	rewriteProjectFile(t, other, guildEntityFile, "*entity.RemoteEntityBase", "*entity.EntityBase")
	err = Generate(other, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Guild is recorded with the Remote bit") {
		t.Fatalf("generate with Guild no longer remote=managed: %v", err)
	}
}

// 分类的低两位写进 EntityID，登记它要一个确定的数，这个数只在标记上写。category= 认两种写法：带包名的框架分类常量，
// 或 1..254 的数字（自己定的分类）。没写 category=、写成实体包自己的常量、写成别的包的常量都登记不了，
// generate 停下并说明要怎么写，不留下登记了一半的清单。
func TestGenerateTakesACategoryAsAFrameworkConstantOrANumber(t *testing.T) {
	root := guildProject(t)
	category := func(written string) {
		t.Helper()
		source := readProjectFile(t, root, guildEntityFile)
		marker := regexp.MustCompile(`(//roost:entity id=[0-9]+)[^\n]*`)
		if !marker.MatchString(source) {
			t.Fatalf("fixture: no //roost:entity marker in %s:\n%s", guildEntityFile, source)
		}
		if err := os.WriteFile(filepath.Join(root, guildEntityFile), []byte(marker.ReplaceAllString(source, "${1}"+written)), 0644); err != nil {
			t.Fatal(err)
		}
	}
	category("")
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "entity Guild") || !strings.Contains(err.Error(), "has no category=") {
		t.Fatalf("generate with no category on the Guild marker: %v", err)
	}
	// 实体包里自己声明的分类常量：值在标记之外，改它不经过标记。
	if err := os.WriteFile(filepath.Join(root, "game/entities/guild/category.go"), []byte("package guild\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\nconst EntityCategoryGuild entity.EntityCategory = 7\n"), 0644); err != nil {
		t.Fatal(err)
	}
	for _, written := range []string{"EntityCategoryGuild", "ranks.Guild", "player.EntityCategoryWorld"} {
		category(" category=" + written)
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "entity Guild") || !strings.Contains(err.Error(), "category="+written+" is not a category whose number is known here") || !strings.Contains(err.Error(), "category=7") {
			t.Fatalf("generate with category=%s on the Guild marker: %v", written, err)
		}
	}
	// 第一步就停了，什么都没登记：这个工程还没有清单。
	if _, err := os.Stat(filepath.Join(root, companionManifestPath)); !os.IsNotExist(err) {
		t.Fatalf("generate wrote %s although it could not read the category of Guild (stat: %v)", companionManifestPath, err)
	}

	// 自己定的分类直接写数字。7 的低两位是 3，登记的、roost id entity 算出的、生成代码注册的都是它。
	category(" category=7")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with category=7 on the Guild marker: %v", err)
	}
	kind, bits, remote, ok := entityIdentity(t, root, "Guild")
	if !ok || bits != 3 || remote {
		t.Fatalf("Guild in category 7 recorded with category_bits=%d remote=%t (recorded=%t), want 3 false", bits, remote, ok)
	}
	var out bytes.Buffer
	if err := runID([]string{"entity", "--unique", "9001", "--entity", "Guild", "--root", root}, &out, io.Discard); err != nil {
		t.Fatalf("roost id entity --entity Guild: %v", err)
	}
	match := regexp.MustCompile(`entity_id: ([0-9]+)\n`).FindStringSubmatch(out.String())
	if match == nil {
		t.Fatalf("roost id entity printed no entity_id:\n%s", out.String())
	}
	id, err := strconv.ParseInt(match[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(9001)<<10 | kind<<2 | 3; id != want || id&3 != 3 {
		t.Fatalf("roost id entity --unique 9001 --entity Guild = %d, want %d (kind %d, category bits 3):\n%s", id, want, kind, out.String())
	}
	if wire := readProjectFile(t, root, "game/entities/guild/guild_gen_wire.go"); !strings.Contains(wire, "entity.EntityCategory(7)") {
		t.Fatalf("the Guild wiring does not register category 7:\n%s", wire)
	}
	// 登记之后数字换成低两位不同的另一个，同样停下。
	category(" category=6")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "Guild is recorded with category bits 3") {
		t.Fatalf("generate with Guild moved from category 7 to 6: %v", err)
	}
	// 0 和 255 不是自己能定的分类。
	for _, written := range []string{"0", "255"} {
		category(" category=" + written)
		if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), guildEntityFile) || !strings.Contains(err.Error(), "1..254") {
			t.Fatalf("generate with category=%s on the Guild marker: %v", written, err)
		}
	}
}

// 伴生的两位来自 DAO 字段的 entity tag：companion 是普通实体，companion,remote=managed 是托管实体、带 Remote 位。
// 登记之后切换 tag，generate 停下、不改生成的定义；确实要切换时走 roost id reassign，伴生换一个号。
func TestGenerateRefusesACompanionThatChangesItsRemoteBit(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	previous := companionKind(t, root)
	manifest := readProjectFile(t, root, companionManifestPath)
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	definitionFile := allocations.Kinds["PlayerInventory"].File
	definition := readProjectFile(t, root, definitionFile)
	rewriteProjectFile(t, root, "db/def/player.go", `entity:"companion"`, `entity:"companion,remote=managed"`)
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "PlayerInventory is recorded without the Remote bit") || !strings.Contains(err.Error(), "roost id reassign PlayerInventory") {
		t.Fatalf("generate with the companion turned remote=managed: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("generate rewrote the manifest:\n%s", got)
	}
	if got := readProjectFile(t, root, definitionFile); got != definition {
		t.Fatalf("generate rewrote the companion definition:\n%s", got)
	}
	var out bytes.Buffer
	if err := runID([]string{"reassign", "PlayerInventory", "--root", root}, &out, io.Discard); err != nil {
		t.Fatalf("roost id reassign PlayerInventory: %v\n%s", err, out.String())
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	kind, bits, remote, ok := entityIdentity(t, root, "PlayerInventory")
	if !ok || kind == previous || bits != 1 || !remote {
		t.Fatalf("after the reassignment the companion is kind=%d (was %d) category_bits=%d remote=%t (recorded=%t)", kind, previous, bits, remote, ok)
	}
	if !strings.Contains(readProjectFile(t, root, definitionFile), "RemoteEntityBase") {
		t.Fatal("the regenerated companion definition is not a managed entity")
	}
}

// 早先的清单只有 Kind。下一次 generate 按当前声明补上分类位和 Remote 位，Kind 不动。
func TestGenerateFillsInIdentityBitsMissingFromAnOlderLedger(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	previous := companionKind(t, root)
	var ledger map[string]any
	if err := json.Unmarshal([]byte(readProjectFile(t, root, companionManifestPath)), &ledger); err != nil {
		t.Fatal(err)
	}
	delete(ledger, "entities")
	for _, allocation := range ledger["kinds"].(map[string]any) {
		delete(allocation.(map[string]any), "category_bits")
		delete(allocation.(map[string]any), "remote")
	}
	older, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), older, 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate on a ledger that records kinds only: %v", err)
	}
	if kind, bits, remote, ok := entityIdentity(t, root, "PlayerInventory"); !ok || kind != previous || bits != 1 || remote {
		t.Fatalf("companion after the fill-in: kind=%d (was %d) category_bits=%d remote=%t (recorded=%t)", kind, previous, bits, remote, ok)
	}
	if _, bits, remote, ok := entityIdentity(t, root, "Player"); !ok || bits != 1 || remote {
		t.Fatalf("Player after the fill-in: category_bits=%d remote=%t (recorded=%t)", bits, remote, ok)
	}
}

// 确实要改分类或托管方式时走 roost id reassign：先改声明，命令把清单改成当前声明。Kind 没变，不让出号。
func TestRoostIDReassignRecordsAChangedCategory(t *testing.T) {
	root := guildProject(t)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	reassign := func() (string, error) {
		var out bytes.Buffer
		err := runID([]string{"reassign", "Guild", "--root", root}, &out, io.Discard)
		return out.String(), err
	}
	if out, err := reassign(); err == nil {
		t.Fatalf("roost id reassign with nothing changed succeeded:\n%s", out)
	}
	kind, _, _, _ := entityIdentity(t, root, "Guild")
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategoryWorld")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil {
		t.Fatal("generate accepted Guild moved from Other to World")
	}
	out, err := reassign()
	if err != nil || !strings.Contains(out, "category bits 1 -> 2") || !strings.Contains(out, "not migrated") {
		t.Fatalf("roost id reassign Guild: %v\n%s", err, out)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if got, bits, remote, ok := entityIdentity(t, root, "Guild"); !ok || got != kind || bits != 2 || remote || len(allocations.Retired) != 0 {
		t.Fatalf("after roost id reassign: kind=%d (was %d) category_bits=%d remote=%t retired=%v", got, kind, bits, remote, allocations.Retired)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check: %v", err)
	}
}

// 生成器核对的是标记上的声明。运行时真正决定 EntityID 的是注册表：分类可能是手写注册的，接线文件可能在生成之后
// 被换成别的版本。生成的 registry 在全部注册完成后，按清单逐个用运行时构造一个 EntityID 对照，不一致就不启动。
func TestRegistryRefusesToStartWhenAnEntityIDWouldChange(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := guildProject(t)
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=entity.EntityCategoryWorld")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	useLocalRoostCore(t, root)
	probe := `package registry_test

import (
	"fmt"
	"testing"

	"example.com/declared/internal/registry"
)

func TestRegisterAll(t *testing.T) {
	fmt.Printf("probe registered=%v\n", registry.RegisterAll())
}
`
	if err := os.WriteFile(filepath.Join(root, "internal/registry/register_all_test.go"), []byte(probe), 0644); err != nil {
		t.Fatal(err)
	}
	registered := func() string {
		t.Helper()
		run := exec.Command("go", "test", "-count=1", "-v", "-run", "^TestRegisterAll$", "./internal/registry")
		run.Dir = root
		run.Env = generatedProjectGoEnv()
		output, err := run.CombinedOutput()
		match := regexp.MustCompile(`probe registered=([^\n]*)`).FindSubmatch(output)
		if err != nil || match == nil {
			t.Fatalf("registry probe: %v\n%s", err, output)
		}
		return string(match[1])
	}
	if got := registered(); got != "<nil>" {
		t.Fatalf("RegisterAll with the recorded identities: %s", got)
	}
	// 接线文件注册的分类变了，清单和 registry 没有跟着重新生成：运行时建出的 ID 低两位从 2 变成 0。
	rewriteProjectFile(t, root, "game/entities/guild/guild_gen_wire.go", "Category: entity.EntityCategoryWorld,", "Category: entity.EntityCategoryPlayer,")
	if got := registered(); !strings.Contains(got, "Guild") || !strings.Contains(got, "category bits 2") {
		t.Fatalf("RegisterAll with the Guild wiring moved from World to Player must refuse, naming the entity and its recorded bits: %s", got)
	}
}

// 分类和托管方式登记之后不能改，所以在建实体的时候就能定：roost add entity 的 -category 与 -remote 直接写出
// 对应的骨架，之后中间的刷新和 generate 登记的就是最终的值，不需要再改标记。
func TestAddEntityTakesItsCategoryAndRemotePolicy(t *testing.T) {
	root := declaredCompanionProject(t, false)
	var out bytes.Buffer
	for name, flags := range map[string][]string{
		"Tile":     {"-category", "world"},
		"Ledger":   {"-category", "player_scoped"},
		"Hero":     {"-category", "entity.EntityCategoryPlayer"},
		"Alliance": {"-remote", "managed"},
	} {
		if err := runAdd(append([]string{"entity", name, "-root", root}, flags...), &out, io.Discard); err != nil {
			t.Fatalf("roost add entity %s %v: %v", name, flags, err)
		}
	}
	for rel, want := range map[string][]string{
		"game/entities/tile/entity.go":     {"category=entity.EntityCategoryWorld\n", "*entity.EntityBase"},
		"game/entities/ledger/entity.go":   {"category=entity.EntityCategoryPlayerScoped\n", "*entity.EntityBase"},
		"game/entities/hero/entity.go":     {"category=entity.EntityCategoryPlayer\n", "*entity.EntityBase"},
		"game/entities/alliance/entity.go": {"category=entity.EntityCategoryRemote remote=managed\n", "*entity.RemoteEntityBase"},
	} {
		source := readProjectFile(t, root, rel)
		for _, part := range want {
			if !strings.Contains(source, part) {
				t.Errorf("%s does not contain %q:\n%s", rel, part, source)
			}
		}
		// 骨架里写着号的只有标记上的 id=，常量由 generate 生成。
		if !regexp.MustCompile(`\n//roost:entity id=[0-9]+ category=`).MatchString(source) || strings.Contains(source, "entity.EntityKind") || strings.Contains(source, "entityKind=") {
			t.Errorf("%s should carry its kind as id= on the marker and declare no kind constant:\n%s", rel, source)
		}
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]struct {
		bits   int64
		remote bool
	}{"Tile": {2, false}, "Ledger": {3, false}, "Hero": {0, false}, "Alliance": {1, true}} {
		if _, bits, remote, ok := entityIdentity(t, root, name); !ok || bits != want.bits || remote != want.remote {
			t.Errorf("%s recorded as category_bits=%d remote=%t (recorded=%t), want %d %t", name, bits, remote, ok, want.bits, want.remote)
		}
	}
	for _, bad := range [][]string{
		{"entity", "Oops", "-root", root, "-category", "ranks.Guild"},
		{"entity", "Oops", "-root", root, "-remote", "mirror"},
		{"entity", "Oops", "-root", root, "-remote", "managed", "-category", "world"},
	} {
		if err := runAdd(bad, &out, io.Discard); err == nil {
			t.Errorf("roost add %v succeeded", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "game/entities/oops")); !os.IsNotExist(err) {
		t.Fatalf("a refused roost add entity left game/entities/oops behind (stat: %v)", err)
	}
}

// retiredKinds 读清单里让出的号，以及让出它的类型（早先只记了号的清单里类型为空）。
func retiredKinds(t *testing.T, root string) map[int64]string {
	t.Helper()
	var ledger struct {
		Retired []json.RawMessage `json:"retired"`
	}
	if err := json.Unmarshal([]byte(readProjectFile(t, root, companionManifestPath)), &ledger); err != nil {
		t.Fatal(err)
	}
	retired := map[int64]string{}
	for _, raw := range ledger.Retired {
		var entry struct {
			Kind  int64  `json:"kind"`
			Owner string `json:"owner"`
		}
		if err := json.Unmarshal(raw, &entry.Kind); err != nil {
			if err := json.Unmarshal(raw, &entry); err != nil {
				t.Fatalf("retired entry %s: %v", raw, err)
			}
		}
		retired[entry.Kind] = entry.Owner
	}
	return retired
}

// 让出的号一律记进 retired，并记下是谁让出的；别处的标记写着什么不影响这一点。
// 号的归属只看清单。别的实体的标记上写着这个号，不等于它有了新主：拿它当“旧号还有别的类型在用”的依据，旧号就不退役，
// 下一个新类型会拿到它，换号前存下的 EntityID 就指到新类型上。
func TestRoostIDReassignRetiresTheOldKindWhateverOtherMarkersSay(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	before := companionKind(t, root)
	if before == 2 || recordedEntityKinds(t, root)["Player"] != 2 {
		t.Fatalf("fixture: companion kind %d, Player recorded %d", before, recordedEntityKinds(t, root)["Player"])
	}
	// Player 登记的是 2，标记被改成了伴生的号。
	principalKind(t, root, before)
	if err := runID([]string{"reassign", "PlayerInventory", "--kind", "3", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id reassign: %v", err)
	}
	if retired := retiredKinds(t, root); len(retired) != 1 || retired[before] != "PlayerInventory" {
		t.Fatalf("after roost id reassign with id=%d on the Player marker: retired %v, want kind %d given up by PlayerInventory", before, retired, before)
	}
	// 标记上的号与登记的不同，本身过不了核对；伴生让出的号也没有因此落到 Player 名下。
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Player is recorded with kind 2") || !strings.Contains(err.Error(), fmt.Sprintf("id=%d", before)) {
		t.Fatalf("generate with id=%d on the marker of Player, recorded with kind 2: %v", before, err)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "Player is recorded with kind 2") {
		t.Fatalf("roost id check with id=%d on the marker of Player, recorded with kind 2: %v", before, err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != 2 {
		t.Fatalf("Player is now recorded with kind %d", got)
	}
	// 不带 --kind 的换号按标记上的号走，走到让出的号上同样被拒绝。
	if err := runID([]string{"reassign", "Player", "--root", root}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("roost id reassign Player onto the kind PlayerInventory gave up: %v", err)
	}
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the marker back in step: %v", err)
	}
	if next, err := NextID(root, m, "entity", ""); err != nil || next == before {
		t.Fatalf("roost id next entity = %d (%v): kind %d was given up by PlayerInventory", next, err, before)
	}
	// 新加的实体自己写上那个号也不行，报错说明号是谁让出的。
	if _, err := Add(root, AddOptions{Kind: "entity", Name: "Pet"}); err != nil {
		t.Fatal(err)
	}
	pet := readProjectFile(t, root, "game/entities/pet/entity.go")
	pet = regexp.MustCompile(`(//roost:entity id=)[0-9]+`).ReplaceAllString(pet, "${1}"+strconv.FormatInt(before, 10))
	if err := os.WriteFile(filepath.Join(root, "game/entities/pet/entity.go"), []byte(pet), 0644); err != nil {
		t.Fatal(err)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "retired") || !strings.Contains(err.Error(), "PlayerInventory") {
		t.Fatalf("generate with a new entity on the retired kind %d: %v", before, err)
	}
}

// 伴生换号要改清单和生成定义两处。清单是提交点：定义写不了时先停在动清单之前；清单写完、定义没写完
// （进程被杀、磁盘满）时，定义上是这个伴生自己让出的号，同一条命令或 roost generate 认得出来并补完。
// 定义上的号既不是登记的、也不是它让出的，那是手改，照旧拒绝。
func TestRoostIDReassignKeepsTheLedgerAndTheDefinitionInStep(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	before := companionKind(t, root)
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	file := allocations.Kinds["PlayerInventory"].File
	path := filepath.Join(root, filepath.FromSlash(file))
	manifest, definition := readProjectFile(t, root, companionManifestPath), readProjectFile(t, root, file)
	reassign := func() error {
		return runID([]string{"reassign", "PlayerInventory", "--kind", "3", "--root", root}, io.Discard, io.Discard)
	}
	carries := func(when string, kind int64) {
		t.Helper()
		got := readProjectFile(t, root, file)
		if !strings.Contains(got, fmt.Sprintf("//roost:entity id=%d ", kind)) || companionKind(t, root) != 3 {
			t.Fatalf("%s: the manifest records kind %d and the generated definition should carry %d:\n%s", when, companionKind(t, root), kind, got)
		}
	}

	if os.Geteuid() != 0 {
		if err := os.Chmod(path, 0444); err != nil {
			t.Fatal(err)
		}
		if err := reassign(); err == nil {
			t.Fatal("roost id reassign with a read-only generated definition succeeded")
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("roost id reassign failed on the definition but had already rewritten the manifest:\n%s", got)
		}
		if got := readProjectFile(t, root, file); got != definition {
			t.Fatalf("roost id reassign failed but changed the definition:\n%s", got)
		}
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if err := reassign(); err != nil {
		t.Fatalf("roost id reassign once the definition is writable: %v", err)
	}
	carries("after roost id reassign", 3)
	moved := readProjectFile(t, root, companionManifestPath)

	// 清单写完、定义没写完：同一条命令补完，清单不再动。
	interrupt := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte(definition), 0644); err != nil {
			t.Fatal(err)
		}
	}
	interrupt()
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "roost generate") || !strings.Contains(err.Error(), file) {
		t.Fatalf("roost id check with the definition still on kind %d: %v", before, err)
	}
	if err := reassign(); err != nil {
		t.Fatalf("the same roost id reassign after an interrupted one: %v", err)
	}
	carries("after rerunning roost id reassign", 3)
	if got := readProjectFile(t, root, companionManifestPath); got != moved {
		t.Fatalf("rerunning roost id reassign rewrote the manifest:\n%s", got)
	}
	if err := reassign(); err == nil {
		t.Fatal("roost id reassign onto the kind the companion already has, with nothing left to finish, succeeded")
	}

	// roost generate 也补得完。
	interrupt()
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after an interrupted roost id reassign: %v", err)
	}
	carries("after generate", 3)
	if retired := retiredKinds(t, root); len(retired) != 1 || retired[before] != "PlayerInventory" {
		t.Fatalf("generate changed what is retired while finishing the definition: %v", retired)
	}
	moved = readProjectFile(t, root, companionManifestPath) // generate 补登记了换号时清空的分类位和 Remote 位。
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("roost id check: %v", err)
	}

	// 定义上是一个与这个伴生无关的号。
	foreign := regexp.MustCompile(`(//roost:entity id=)[0-9]+`).ReplaceAllString(definition, "${1}9")
	if err := os.WriteFile(path, []byte(foreign), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("generate with a hand-edited kind in the generated definition: %v", err)
	}
	if err := reassign(); err == nil {
		t.Fatal("roost id reassign with a hand-edited kind in the generated definition succeeded")
	}
	if got := readProjectFile(t, root, companionManifestPath); got != moved {
		t.Fatalf("a refused command rewrote the manifest:\n%s", got)
	}
}

// 实体的 Kind 常量 EntityKind<类型> 由生成器按标记上的 id= 声明在接线文件里，手写代码引用它、不声明它。
// 号在源码里只有标记这一处，常量与标记不会各说各的；手写了同名常量的工程编译不过，不会留下两个取值。
func TestGeneratedWiringDeclaresTheEntityKindConstant(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 4)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	companion := companionKind(t, root)
	for _, c := range []struct {
		source, wire, name string
		kind               int64
	}{
		{"game/entities/player/entity.go", "game/entities/player/player_gen_wire.go", "EntityKindPlayer", 4},
		{"game/entities/playerinventory/entity_declared.go", "game/entities/playerinventory/player_inventory_gen_wire.go", "EntityKindPlayerInventory", companion},
	} {
		source := readProjectFile(t, root, c.source)
		if strings.Contains(source, "entity.EntityKind") || strings.Contains(source, "entityKind=") || !strings.Contains(source, fmt.Sprintf("//roost:entity id=%d ", c.kind)) {
			t.Fatalf("%s should carry kind %d as id= on its marker and declare no kind constant:\n%s", c.source, c.kind, source)
		}
		wire := readProjectFile(t, root, c.wire)
		if strings.Count(wire, "entity.EntityKind = ") != 1 || !strings.Contains(wire, fmt.Sprintf("\nconst %s entity.EntityKind = %d\n", c.name, c.kind)) {
			t.Fatalf("%s should declare %s = %d exactly once:\n%s", c.wire, c.name, c.kind, wire)
		}
	}
	useLocalRoostCore(t, root)
	build := func() ([]byte, error) {
		cmd := exec.Command("go", "build", "./internal/registry", "./game/entities/...")
		cmd.Dir = root
		cmd.Env = generatedProjectGoEnv()
		return cmd.CombinedOutput()
	}
	if output, err := build(); err != nil {
		t.Fatalf("build of the generated project: %v\n%s", err, output)
	}
	// 手写一个同名常量，哪怕取值相同：同一个包里声明了两次。
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	if err := os.WriteFile(filepath.Join(root, "game/entities/player/entity.go"), []byte(source+"\nconst EntityKindPlayer entity.EntityKind = 4\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if output, err := build(); err == nil || !strings.Contains(string(output), "EntityKindPlayer redeclared") {
		t.Fatalf("a hand-written EntityKindPlayer beside the generated one must fail the build as a redeclaration; err=%v\n%s", err, output)
	}
}

// 身份登记的范围跟着 entity 生成器：它给 game 下哪个标记生成注册，哪个标记的 Kind 就登记、就不能变，
// 也拿不到别的类型让出的号。实体不写在 game/entities/<包> 下也一样。
// 清单按结构体名登记实体，一个号、一个名字都只对应一个类型。两个新实体写了同一个号，或者两个包里的实体同名，
// generate 要指着这两处声明说清楚，而不是登记其中一个、让另一个到编译时才撞上。
func TestGenerateNamesBothDeclarationsThatShareAKindOrAName(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	declare := func(dir, name string, kind int64) {
		t.Helper()
		path := filepath.Join(root, dir, "entity.go")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		source := fmt.Sprintf("package %s\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n"+
			"//roost:entity id=%d category=entity.EntityCategoryOther\ntype %s struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n",
			filepath.Base(dir), kind, name)
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	before := readProjectFile(t, root, companionManifestPath)
	refused := func(what string, want ...string) {
		t.Helper()
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil {
			t.Fatalf("generate with %s passed", what)
		}
		for _, text := range want {
			if !strings.Contains(err.Error(), text) {
				t.Fatalf("generate with %s does not mention %q: %v", what, text, err)
			}
		}
		if after := readProjectFile(t, root, companionManifestPath); after != before {
			t.Fatalf("generate with %s changed the ledger:\n%s", what, after)
		}
	}

	declare("game/world/boss", "Boss", 9)
	declare("game/world/npc", "Npc", 9)
	refused("two new entities on kind 9", "game/world/boss/entity.go", "game/world/npc/entity.go", "both declare kind 9")

	if err := os.RemoveAll(filepath.Join(root, "game/world/npc")); err != nil {
		t.Fatal(err)
	}
	declare("game/zoo/boss", "Boss", 11)
	refused("two entities named Boss", "game/world/boss/entity.go", "game/zoo/boss/entity.go", "both named Boss")

	if err := os.RemoveAll(filepath.Join(root, "game/zoo")); err != nil {
		t.Fatal(err)
	}
	declare("game/world/boss", "PlayerInventory", 9)
	refused("a hand-written entity named like the companion of PlayerInventory", "game/world/boss/entity.go", "game/entities/playerinventory/entity_declared.go", "named PlayerInventory")
}

func TestEntitiesAnywhereUnderGameAreRecorded(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	before := companionKind(t, root)
	boss := func(kind int64) {
		t.Helper()
		path := filepath.Join(root, "game/world/boss/entity.go")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		source := fmt.Sprintf("package boss\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n"+
			"//roost:entity id=%d category=entity.EntityCategoryOther\ntype Boss struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n", kind)
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	boss(6)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with an entity under game/world: %v", err)
	}
	if got := recordedEntityKinds(t, root)["Boss"]; got != 6 {
		t.Fatalf("generate recorded kind %d for Boss, want 6", got)
	}
	if wire := readProjectFile(t, root, "game/world/boss/boss_gen_wire.go"); !strings.Contains(wire, "const EntityKindBoss entity.EntityKind = 6\n") {
		t.Fatalf("the Boss wiring does not declare its kind constant as the recorded 6:\n%s", wire)
	}
	boss(7)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "Boss is recorded with kind 6") {
		t.Fatalf("generate with the Boss kind moved from 6 to 7: %v", err)
	}
	boss(6)
	if err := runID([]string{"reassign", "PlayerInventory", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runID([]string{"reassign", "Boss", "--kind", strconv.FormatInt(before, 10), "--root", root}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "retired") {
		t.Fatalf("roost id reassign Boss onto the kind PlayerInventory gave up: %v", err)
	}
}

// 接线文件里的 Kind 常量是 roost generate 按标记写的。换了号还没重新生成时，常量还是让出的旧号，
// 这时编译出的进程按旧号注册：roost id check 要指出来，手写实体和伴生都一样；重新生成后恢复。
// generate 自己用的那一步核对（CheckIDs）不看接线文件，否则换号之后永远生成不了。
func TestRoostIDCheckReportsWiringGeneratedBeforeAReassign(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 4)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	check := func() error { return runID([]string{"check", "--root", root}, io.Discard, io.Discard) }
	if err := check(); err != nil {
		t.Fatalf("roost id check on a freshly generated project: %v", err)
	}
	companion := companionKind(t, root)
	for _, args := range [][]string{{"Player", "--kind", "9"}, {"PlayerInventory", "--kind", "10"}} {
		if err := runID(append(append([]string{"reassign"}, args...), "--root", root), io.Discard, io.Discard); err != nil {
			t.Fatalf("roost id reassign %v: %v", args, err)
		}
	}
	err = check()
	for _, want := range []string{
		"entity Player: its marker in game/entities/player/entity.go says id=9, but the generated player_gen_wire.go still declares EntityKindPlayer = 4",
		fmt.Sprintf("entity PlayerInventory: its marker in game/entities/playerinventory/entity_declared.go says id=10, but the generated player_inventory_gen_wire.go still declares EntityKindPlayerInventory = %d", companion),
		"roost generate",
	} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("roost id check after a reassign and before roost generate must say %q: %v", want, err)
		}
	}
	if err := CheckIDs(root, m); err != nil {
		t.Fatalf("the check roost generate runs before it rewrites the wiring: %v", err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignments: %v", err)
	}
	if err := check(); err != nil {
		t.Fatalf("roost id check after roost generate: %v", err)
	}
}

// 换号时“被占用”按实体算，不按文件算：同一个文件里另一个实体的标记写着的号不能拿，哪怕它还没登记。
// 拿了的话清单把这个号记给换号的类型，下一次 generate 反过来说另一个实体占了别人的号。
func TestRoostIDReassignRefusesAKindHeldByAnotherEntityInTheSameFile(t *testing.T) {
	root := declaredCompanionProject(t, false)
	pair := func(extra string) {
		t.Helper()
		path := filepath.Join(root, "game/world/pair/entity.go")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		source := "package pair\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n"
		for _, e := range strings.Fields("Boss:9 Npc:10 " + extra) {
			name, id, _ := strings.Cut(e, ":")
			source += fmt.Sprintf("//roost:entity id=%s category=entity.EntityCategoryOther\ntype %s struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n\n", id, name)
		}
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	pair("")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	pair("Elite:13") // 还没登记
	manifest := readProjectFile(t, root, companionManifestPath)
	for _, taken := range []string{"13", "10"} {
		err := runID([]string{"reassign", "Boss", "--kind", taken, "--root", root}, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "entity kind "+taken+" is taken") {
			t.Fatalf("roost id reassign Boss --kind %s, a kind another entity in the same file holds: %v", taken, err)
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("the refused reassign rewrote %s:\n%s", companionManifestPath, got)
		}
	}
	if err := runID([]string{"reassign", "Boss", "--kind", "14", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id reassign Boss --kind 14: %v", err)
	}
	source := readProjectFile(t, root, "game/world/pair/entity.go")
	for _, marker := range []string{"//roost:entity id=14 category=entity.EntityCategoryOther\ntype Boss ", "//roost:entity id=10 category=entity.EntityCategoryOther\ntype Npc ", "//roost:entity id=13 category=entity.EntityCategoryOther\ntype Elite "} {
		if !strings.Contains(source, marker) {
			t.Fatalf("after moving Boss to 14 the file should contain %q:\n%s", marker, source)
		}
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
}

// 伴生的定义还没生成（或被删了）时换号只改清单：没有标记可改，输出不能说改了哪个文件的标记。
// 下一次 generate 按清单把定义写出来。
func TestRoostIDReassignOfACompanionWithoutADefinitionChangesOnlyTheLedger(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	before := companionKind(t, root)
	const definition = "game/entities/playerinventory/entity_declared.go"
	if err := os.Remove(filepath.Join(root, definition)); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runID([]string{"reassign", "PlayerInventory", "--kind", "12", "--root", root}, &out, io.Discard); err != nil {
		t.Fatalf("roost id reassign: %v", err)
	}
	if !strings.Contains(out.String(), fmt.Sprintf("kind %d -> 12 (%s)\n", before, companionManifestPath)) || strings.Contains(out.String(), "marker") {
		t.Fatalf("with no definition on disk the command changed only the ledger and must say so:\n%s", out.String())
	}
	if got := companionKind(t, root); got != 12 {
		t.Fatalf("the ledger records kind %d for PlayerInventory, want 12", got)
	}
	if _, err := os.Stat(filepath.Join(root, definition)); !os.IsNotExist(err) {
		t.Fatalf("roost id reassign created %s (stat: %v)", definition, err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	if got := markerKind(t, root, definition); got != 12 {
		t.Fatalf("generate wrote the definition with id=%d, want the recorded 12", got)
	}
}

// 实体源文件用别名导入 framework/entity 时，框架分类常量跟着别名写（category=ent.EntityCategoryWorld）。
// 接线文件里这个包固定叫 entity，生成的注册代码要换成 entity.<常量>，否则引用一个没导入的名字、编译不过。
// 同一个文件里写 entity.<常量> 认不出：entity 在这个文件里不是框架包的名字。
func TestFrameworkCategoryUnderAnImportAliasBuilds(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := guildProject(t)
	source := readProjectFile(t, root, guildEntityFile)
	if !strings.Contains(source, "category=entity.EntityCategoryOther") || !strings.Contains(source, "\"github.com/tjbdwanghaibo/roost-core/framework/entity\"") {
		t.Fatalf("fixture: the Guild scaffold no longer imports framework/entity unaliased:\n%s", source)
	}
	aliased := strings.ReplaceAll(source, "entity.", "ent.")
	aliased = strings.Replace(aliased, "\"github.com/tjbdwanghaibo/roost-core/framework/entity\"", "ent \"github.com/tjbdwanghaibo/roost-core/framework/entity\"", 1)
	aliased = strings.Replace(aliased, "category=ent.EntityCategoryOther", "category=entity.EntityCategoryWorld", 1)
	if err := os.WriteFile(filepath.Join(root, guildEntityFile), []byte(aliased), 0644); err != nil {
		t.Fatal(err)
	}
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "category=entity.EntityCategoryWorld is not a category whose number is known here") || !strings.Contains(err.Error(), "under the name this file imports") {
		t.Fatalf("generate with category=entity.EntityCategoryWorld in a file that imports the package as ent: %v", err)
	}
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryWorld", "category=ent.EntityCategoryWorld")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with category=ent.EntityCategoryWorld: %v", err)
	}
	if _, bits, _, ok := entityIdentity(t, root, "Guild"); !ok || bits != 2 {
		t.Fatalf("Guild in the World category recorded with category_bits=%d (recorded=%t), want 2", bits, ok)
	}
	wire := readProjectFile(t, root, "game/entities/guild/guild_gen_wire.go")
	if !regexp.MustCompile(`Category:\s+entity\.EntityCategoryWorld,`).MatchString(wire) || strings.Contains(wire, "ent.EntityCategoryWorld") {
		t.Fatalf("the Guild wiring must register entity.EntityCategoryWorld under the name it imports the package as:\n%s", wire)
	}
	useLocalRoostCore(t, root)
	build := exec.Command("go", "build", "./internal/registry", "./game/entities/...")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build of the generated project: %v\n%s", err, output)
	}
}

// 清单不靠手改维护：roost 每次写它都在开头留一句话，说明不要手改、用哪几条命令改。
func TestTheLedgerSaysNotToEditItByHand(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	ledger := readProjectFile(t, root, companionManifestPath)
	for _, want := range []string{`"notice": "Written by roost; do not edit by hand.`, "roost id reassign / rename / release"} {
		if !strings.Contains(ledger, want) {
			t.Fatalf("%s should carry %q:\n%s", companionManifestPath, want, ledger)
		}
	}
	// 没有这句话的清单（早先写出的）照常读，下一次写的时候补上。
	stripped := regexp.MustCompile(`(?m)^\s*"notice": "[^"]*",\n`).ReplaceAllString(ledger, "")
	if stripped == ledger {
		t.Fatal("fixture: no notice line to strip")
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), []byte(stripped), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with a ledger that has no notice: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != ledger {
		t.Fatalf("generate should put the notice back and change nothing else:\n%s", got)
	}
}

// 手写实体改名：源码里先把结构体改名，再用 roost id rename 把登记挪到新名字下。号不动，
// 它名下伴生记着的主实体名、它让出过的号记着的名字都跟着改。源码不是这次改名之后的样子时命令拒绝，清单不动。
func TestRoostIDRenameMovesAHandwrittenEntityRecord(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := declaredCompanionProject(t, false)
	principalKind(t, root, 4)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if err := runID([]string{"reassign", "Player", "--kind", "9", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	companion := companionKind(t, root)
	rename := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runID(append(append([]string{"rename"}, args...), "--root", root), &out, io.Discard)
		return out.String(), err
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"the struct is not renamed yet":    {[]string{"Player", "Hero"}, "still declared"},
		"a name nothing is recorded under": {[]string{"Ghost", "Hero"}, "records no companion DAO or entity named Ghost"},
		"a name already recorded":          {[]string{"Player", "PlayerInventory"}, "already records"},
		"one name only":                    {[]string{"Player"}, "usage"},
	} {
		out, err := rename(c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("roost id rename with %s = %v, want an error naming %q\n%s", name, err, c.want, out)
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("a refused roost id rename (%s) rewrote the ledger:\n%s", name, got)
		}
	}

	// 把包里的类型名改掉（包名、目录不动）。
	entries, err := os.ReadDir(filepath.Join(root, "game/entities/player"))
	if err != nil {
		t.Fatal(err)
	}
	word := regexp.MustCompile(`\bPlayer\b`)
	for _, entry := range entries {
		rel := "game/entities/player/" + entry.Name()
		if strings.Contains(entry.Name(), "_gen") {
			if err := os.Remove(filepath.Join(root, rel)); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.WriteFile(filepath.Join(root, rel), []byte(word.ReplaceAllString(readProjectFile(t, root, rel), "Hero")), 0644); err != nil {
			t.Fatal(err)
		}
	}
	// 没执行改名命令：新名字占着登记给旧名字的号，generate 停下并给出命令。
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "roost id rename Player Hero") {
		t.Fatalf("generate after renaming the struct without the command: %v", err)
	}
	// 改名的同时又改了号：改名保持号不变，拒绝。
	rewriteProjectFile(t, root, "game/entities/player/entity.go", "//roost:entity id=9 ", "//roost:entity id=30 ")
	if _, err := rename("Player", "Hero"); err == nil || !strings.Contains(err.Error(), "a rename keeps the kind") {
		t.Fatalf("roost id rename with the marker moved to another kind: %v", err)
	}
	rewriteProjectFile(t, root, "game/entities/player/entity.go", "//roost:entity id=30 ", "//roost:entity id=9 ")

	out, err := rename("Player", "Hero")
	if err != nil || !strings.Contains(out, "Player -> Hero: kind 9 stays with the type") || !strings.Contains(out, "roost generate") {
		t.Fatalf("roost id rename Player Hero: %v\n%s", err, out)
	}
	ledger, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, old := ledger.Entities["Player"]; old || ledger.Entities["Hero"].Kind != 9 || ledger.Kinds["PlayerInventory"].Principal != "Hero" || ledger.Kinds["PlayerInventory"].Kind != companion ||
		len(ledger.Retired) != 1 || ledger.Retired[0] != (retiredKind{Kind: 4, Owner: "Hero"}) {
		t.Fatalf("after roost id rename: entities %v, PlayerInventory %+v, retired %v", ledger.Entities, ledger.Kinds["PlayerInventory"], ledger.Retired)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the rename: %v", err)
	}
	if err := runID([]string{"check", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id check after the rename: %v", err)
	}
	useLocalRoostCore(t, root)
	build := exec.Command("go", "build", "./internal/registry", "./game/entities/...")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build after the rename: %v\n%s", err, output)
	}
}

// 伴生 DAO 改名：不执行命令的话，新名字在生成器看来是一个新伴生，会另分一个号，旧号下的数据就读不到了，
// 而且生成、编译、启动都正常。所以 DAO 改名之后先执行 roost id rename，再生成：号不动，旧的生成定义删掉。
func TestRoostIDRenameKeepsTheKindOfARenamedCompanionDAO(t *testing.T) {
	root := declaredCompanionProject(t, false)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	before := companionKind(t, root)
	const oldDefinition = "game/entities/playerinventory/entity_declared.go"
	if _, err := os.Stat(filepath.Join(root, oldDefinition)); err != nil {
		t.Fatal(err)
	}
	rename := func() (string, error) {
		var out bytes.Buffer
		err := runID([]string{"rename", "PlayerInventory", "PlayerBag", "--root", root}, &out, io.Discard)
		return out.String(), err
	}
	manifest := readProjectFile(t, root, companionManifestPath)
	if _, err := rename(); err == nil || !strings.Contains(err.Error(), "db/def still declares PlayerInventory") {
		t.Fatalf("roost id rename before the DAO is renamed in db/def: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("the refused rename rewrote the ledger:\n%s", got)
	}
	defs := readProjectFile(t, root, "db/def/player.go")
	if err := os.WriteFile(filepath.Join(root, "db/def/player.go"), []byte(strings.ReplaceAll(defs, "PlayerInventory", "PlayerBag")), 0644); err != nil {
		t.Fatal(err)
	}
	out, err := rename()
	if err != nil || !strings.Contains(out, fmt.Sprintf("PlayerInventory -> PlayerBag: kind %d stays with the type", before)) ||
		!strings.Contains(out, "Removed the generated definition "+oldDefinition) || !strings.Contains(out, "game/entities/playerbag") {
		t.Fatalf("roost id rename PlayerInventory PlayerBag: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(root, oldDefinition)); !os.IsNotExist(err) {
		t.Fatalf("the old generated definition is still there (stat: %v)", err)
	}
	ledger, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	moved, has := ledger.Kinds["PlayerBag"]
	if _, old := ledger.Kinds["PlayerInventory"]; old || !has || moved.Kind != before || moved.Entity != "PlayerBag" || moved.File != "game/entities/playerbag/entity_declared.go" || moved.Principal != "Player" {
		t.Fatalf("after roost id rename the ledger records %+v", ledger.Kinds)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the rename: %v", err)
	}
	if got := markerKind(t, root, "game/entities/playerbag/entity_declared.go"); got != before {
		t.Fatalf("the renamed companion is generated with id=%d, want the kind %d it always had", got, before)
	}
	if after, err := readCompanionManifest(root); err != nil || len(after.Kinds) != 1 || after.Kinds["PlayerBag"].Kind != before || len(after.Retired) != 0 {
		t.Fatalf("generate after the rename changed the ledger: %+v %v", after, err)
	}
	if testing.Short() {
		return
	}
	// 旧包里没有手写文件时，生成的接线随旧定义一起清掉，工程直接编译得过。
	if left, _ := filepath.Glob(filepath.Join(root, "game/entities/playerinventory/*.go")); len(left) != 0 {
		t.Fatalf("generated files of the old companion package are left behind: %v", left)
	}
	useLocalRoostCore(t, root)
	build := exec.Command("go", "build", "./internal/registry", "./game/entities/...")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build after the rename: %v\n%s", err, output)
	}
}

// roost id release 把一个没有类型在用的号放出来：换号让出的，或者登记给已经删掉的实体 / 伴生的。
// 还有类型声明着的号不放。放出来的号之后可以分给别的类型，命令把后果写明。
func TestRoostIDReleaseFreesAKindNothingUses(t *testing.T) {
	root := guildProject(t)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	release := func(kind int64) (string, error) {
		var out bytes.Buffer
		err := runID([]string{"release", strconv.FormatInt(kind, 10), "--root", root}, &out, io.Discard)
		return out.String(), err
	}
	kinds := recordedEntityKinds(t, root)
	player, guild, companion := kinds["Player"], kinds["Guild"], companionKind(t, root)
	manifest := readProjectFile(t, root, companionManifestPath)
	for name, c := range map[string]struct {
		kind int64
		want string
	}{
		"an entity still declared":        {player, "still declared"},
		"a companion still declared":      {companion, "db/def still declares"},
		"a kind the ledger does not hold": {200, "holds no kind 200"},
	} {
		if out, err := release(c.kind); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("roost id release of %s = %v, want an error naming %q\n%s", name, err, c.want, out)
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("a refused roost id release (%s) rewrote the ledger:\n%s", name, got)
		}
	}
	if err := runID([]string{"release", "zero", "--root", root}, io.Discard, io.Discard); err == nil {
		t.Fatal("roost id release accepted a kind that is not a number")
	}

	// 换号让出的号。
	if err := runID([]string{"reassign", "Guild", "--kind", "40", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if next, err := NextID(root, m, "entity", ""); err != nil || next == guild {
		t.Fatalf("roost id next entity = %d, %v: the retired kind %d was handed out", next, err, guild)
	}
	out, err := release(guild)
	if err != nil || !strings.Contains(out, fmt.Sprintf("kind %d is free again (it was retired by Guild)", guild)) || !strings.Contains(out, "read as whichever type takes the number next") {
		t.Fatalf("roost id release of the retired kind %d: %v\n%s", guild, err, out)
	}
	if retired := retiredKinds(t, root); len(retired) != 0 {
		t.Fatalf("after roost id release the ledger still retires %v", retired)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}

	// 删掉的手写实体留下的登记。
	if err := os.RemoveAll(filepath.Join(root, "game/entities/guild")); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after removing Guild: %v", err)
	}
	out, err = release(40)
	if err != nil || !strings.Contains(out, "it was recorded for the removed entity Guild") {
		t.Fatalf("roost id release of the kind of the removed Guild: %v\n%s", err, out)
	}
	if got := recordedEntityKinds(t, root); got["Guild"] != 0 {
		t.Fatalf("after roost id release the ledger still records Guild: %v", got)
	}

	// 撤掉的伴生声明留下的登记。
	defs := readProjectFile(t, root, "db/def/player.go")
	defs = strings.Replace(defs, "; Inventory *PlayerInventory `entity:\"companion\"`", "", 1)
	if err := os.WriteFile(filepath.Join(root, "db/def/player.go"), []byte(defs), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after removing the companion declaration: %v", err)
	}
	if got := companionKind(t, root); got != companion {
		t.Fatalf("removing the declaration dropped the companion kind %d (now %d)", companion, got)
	}
	out, err = release(companion)
	if err != nil || !strings.Contains(out, "it was recorded for the removed companion PlayerInventory") {
		t.Fatalf("roost id release of the kind of the removed companion: %v\n%s", err, out)
	}
	if got := companionKind(t, root); got != 0 {
		t.Fatalf("after roost id release the ledger still records PlayerInventory on %d", got)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the releases: %v", err)
	}
	if err := runID([]string{"check", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id check after the releases: %v", err)
	}
}
