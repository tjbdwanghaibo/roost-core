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
			t.Fatalf("%s on a manifest that records kind %s for Player and for PlayerInventory: %v", name, principal[1], err)
		}
	}
	// 还不登记手写实体的生成器留下的清单只有伴生：伴生的号与主实体的常量相同。
	allocations.Entities = nil
	writeLedger()
	// 旧版生成的工程里，生成定义也带着这个号。
	generated := filepath.Join(root, filepath.FromSlash(clash.File))
	body := readProjectFile(t, root, clash.File)
	body = regexp.MustCompile(`(entity\.EntityKind = |\bid=)[0-9]+`).ReplaceAllString(body, "${1}"+principal[1])
	if err := os.WriteFile(generated, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "duplicate entity id "+principal[1]) {
		t.Fatalf("roost id check missed the clash with EntityKindPlayer: %v", err)
	}

	// 撞的是自己的主实体，而且每个目标上都撞：generate 也只停下说明、清单不动。
	// 当前声明冲突说明不了这个号历史上没用过，换号要人用 roost id reassign 明确地做。
	stored := readProjectFile(t, root, companionManifestPath)
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "on every build target") || !strings.Contains(err.Error(), "roost id reassign PlayerInventory") {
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
	// 让出的号照样退役：号登记在伴生名下，主实体的常量等于它不说明主实体用它建过 EntityID，命令不替人把号转过去。
	renumbered := allocations.Kinds["PlayerInventory"].Kind
	if strconv.FormatInt(renumbered, 10) == principal[1] || len(allocations.Retired) != 1 || allocations.Retired[0] != (retiredKind{Kind: clash.Kind, Owner: "PlayerInventory"}) {
		t.Fatalf("after roost id reassign: kind %d, retired %v", renumbered, allocations.Retired)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "retired") || !strings.Contains(err.Error(), "PlayerInventory gave it up") || !strings.Contains(err.Error(), "by hand") {
		t.Fatalf("generate with Player on the kind PlayerInventory gave up: %v", err)
	}
	// 确认伴生从没用这个号建过实体的人，自己把它从 retired 里删掉，主实体才登记得上。
	allocations.Retired = nil
	writeLedger()
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != clash.Kind {
		t.Fatalf("generate recorded kind %d for Player, want %d", got, clash.Kind)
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

// 读不出的 Kind 常量只能照标记上的 id= 登记。id= 写错了（这里常量其实是 1，标记写成 5），伴生会分到常量真正的值上，
// 生成器看不出两个类型同号。清单里一个号只有一个主，每个实体的常量又被自己包里的编译期核对钉在登记的号上，
// 所以同号一定有一个常量离开了登记的号：工程在写错的那个实体包里编译不过，报错的那一行写明登记的是几。
func TestAKindThatIsNotItsRecordedNumberFailsTheBuildEvenIfAnotherTypeHoldsIt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := declaredCompanionProject(t, false)
	principalKindFromAnotherPackage(t, root, "//roost:entity id=5 ", 3)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if got := companionKind(t, root); got != 1 {
		t.Fatalf("fixture no longer clashes (companion kind %d, principal constant 1): the build guard needs another setup", got)
	}
	useLocalRoostCore(t, root)
	build := exec.Command("go", "build", "./internal/registry")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	output, err := build.CombinedOutput()
	at := regexp.MustCompile(`game/entities/player/player_gen_wire\.go:([0-9]+):`).FindSubmatch(output)
	if err == nil || at == nil {
		t.Fatalf("a companion sharing its principal's kind must fail the build where the principal's constant leaves its recorded number; err=%v\n%s", err, output)
	}
	line, _ := strconv.Atoi(string(at[1]))
	if lines := strings.Split(readProjectFile(t, root, "game/entities/player/player_gen_wire.go"), "\n"); line < 1 || line > len(lines) || !strings.Contains(lines[line-1], "Player is recorded with kind 5") {
		t.Fatalf("the build failed on a line that does not name the entity and its recorded kind:\n%s", output)
	}
	// 把常量改成标记写的那个数，两处一致，工程恢复可编译。
	principalKindFromAnotherPackage(t, root, "//roost:entity id=5 ", -1)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the constant on the number its marker gives: %v", err)
	}
	build = exec.Command("go", "build", "./internal/registry")
	build.Dir = root
	build.Env = generatedProjectGoEnv()
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build with the constant on the number its marker gives: %v\n%s", err, output)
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

// 主实体在一个目标上读出 1，另一个目标上引用了别的包的常量、读不出。清单里的伴生 1 只确认撞了前一个目标，
// 后一个目标上是什么不知道：generate 说明读到的依据、写明撞号没有在每个目标上确认，清单不动。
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

// principalKindConst 把主实体 Kind 常量的声明换成 expr，并把标记行的开头换成 marker。
func principalKindConst(t *testing.T, root, marker, expr string) {
	t.Helper()
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	source = regexp.MustCompile(`//roost:entity (id=[0-9]+ )?`).ReplaceAllString(source, marker)
	kind := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = [^\n]+`)
	if !kind.MatchString(source) {
		t.Fatal("fixture has no player kind constant")
	}
	source = kind.ReplaceAllString(source, "const EntityKindPlayer entity.EntityKind = "+expr)
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
}

// 清单里的号是存储身份：已经用它建过的 EntityID 要一直指向这个伴生。旧版本留下的清单只记了伴生、
// 没记手写实体，主实体改到伴生的号上时没有登记可对照，当前声明看上去“哪个目标都撞”。
// 历史上两者不同号、进程跑过，generate 只能停下，不能替人改号。
func TestGenerateNeverRewritesAStoredCompanionKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindConst(t, root, "//roost:entity ", "2")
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
	principalKindConst(t, root, "//roost:entity ", "1")
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "roost id reassign PlayerInventory") {
		t.Fatalf("generate must stop on a stored kind its principal now takes and point at the explicit command: %v", err)
	}
	if got := readProjectFile(t, root, companionManifestPath); got != manifest {
		t.Fatalf("generate rewrote the manifest:\n%s", got)
	}
}

// Kind 的真实类型是无符号 8 位。按位取反这类写法的结果取决于类型的符号和宽度：
// 2 + (^entity.EntityKind(0) >> 8) 是 2，不是按 64 位有符号算出的 1，伴生不能分到 2。
func TestCompanionKindSkipsAPrincipalKindThatDependsOnTheKindType(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindConst(t, root, "//roost:entity ", "2 + (^entity.EntityKind(0) >> 8)")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if got := companionKind(t, root); got == 2 {
		t.Fatal("companion got kind 2, the principal's kind")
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
	principalKindConst(t, root, "//roost:entity ", "2")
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

	// 主实体换一种写法，值仍是 2，但要按 Kind 的真实类型（无符号 8 位）才算得对。
	principalKindConst(t, root, "//roost:entity ", "2 + (^entity.EntityKind(0) >> 8)")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the principal still on 2: %v", err)
	}
	unchanged("principal rewritten as an expression on the kind type")
	resolves("principal rewritten as an expression on the kind type")

	// 主实体改号，改到伴生的号上或改到没人用的号上，generate 都停下，什么都不改。
	for _, moved := range []string{"1", "3"} {
		principalKindConst(t, root, "//roost:entity ", moved)
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "roost id reassign Player --kind "+moved) {
			t.Fatalf("generate with the principal moved from 2 to %s: %v", moved, err)
		}
		unchanged("principal moved to " + moved)
	}

	// 把主实体改回去，工程恢复，旧 ID 仍指向伴生。
	principalKindConst(t, root, "//roost:entity ", "2")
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
	principal := regexp.MustCompile(`const EntityKindPlayer entity\.EntityKind = ([0-9]+)`).FindStringSubmatch(readProjectFile(t, root, "game/entities/player/entity.go"))
	if principal == nil {
		t.Fatal("fixture has no literal player kind constant")
	}
	reassign := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runID(append(append([]string{"reassign"}, args...), "--root", root), &out, io.Discard)
		return out.String(), err
	}

	manifest := readProjectFile(t, root, companionManifestPath)
	for name, args := range map[string][]string{
		"a DAO the manifest does not list": {"PlayerBag"},
		"the principal's kind":             {"PlayerInventory", "--kind", principal[1]},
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
	if moved == before || strconv.FormatInt(moved, 10) == principal[1] || len(allocations.Retired) != 1 || allocations.Retired[0] != (retiredKind{Kind: before, Owner: "PlayerInventory"}) {
		t.Fatalf("after roost id reassign: kind %d -> %d, retired %v", before, moved, allocations.Retired)
	}
	if !strings.Contains(out, fmt.Sprintf("kind %d -> %d", before, moved)) || !strings.Contains(out, "not migrated") || !strings.Contains(out, "roost generate") {
		t.Fatalf("roost id reassign must report the move, what it costs and the next step:\n%s", out)
	}
	definition := readProjectFile(t, root, stored.File)
	if !strings.Contains(definition, fmt.Sprintf("entity.EntityKind = %d\n", moved)) || !strings.Contains(definition, fmt.Sprintf("//roost:entity id=%d ", moved)) {
		t.Fatalf("the generated definition does not carry kind %d:\n%s", moved, definition)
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

// principalKindFromAnotherPackage 把主实体的 Kind 写成引用别的包的常量：值是 utf8.UTFMax(4) - minus，生成器读不出。
func principalKindFromAnotherPackage(t *testing.T, root, marker string, minus int) {
	t.Helper()
	principalKindConst(t, root, marker, fmt.Sprintf("entity.EntityKind(utf8.UTFMax - %d)", minus))
	path := filepath.Join(root, "game/entities/player/entity.go")
	source := readProjectFile(t, root, "game/entities/player/entity.go")
	if !strings.Contains(source, "\"unicode/utf8\"") {
		source = strings.Replace(source, "import (", "import (\n\"unicode/utf8\"", 1)
		if err := os.WriteFile(path, []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// 手写实体的 Kind 也是存储身份。generate 第一次见到它时登记进清单，之后常量的值变了就停下。
// 新值有没有人占都一样：没人占的号最危险，生成、编译、启动都正常，原来的 EntityID 却找不到这个类型了。
func TestGenerateRefusesAChangedHandwrittenEntityKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindConst(t, root, "//roost:entity ", "2")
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
	for _, marker := range []string{"//roost:entity ", "//roost:entity id=7 "} {
		principalKindConst(t, root, marker, "7")
		err := Generate(root, GenerateOptions{Stdout: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "Player is recorded with kind 2") || !strings.Contains(err.Error(), "roost id reassign Player --kind 7") {
			t.Fatalf("marker %q: generate with the Player kind moved from 2 to 7: %v", marker, err)
		}
		if got := readProjectFile(t, root, companionManifestPath); got != manifest {
			t.Fatalf("marker %q: generate rewrote the manifest:\n%s", marker, got)
		}
		if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "Player is recorded with kind 2") {
			t.Fatalf("marker %q: roost id check with the Player kind moved from 2 to 7: %v", marker, err)
		}
	}
	principalKindConst(t, root, "//roost:entity ", "2")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with the Player kind back on 2: %v", err)
	}
}

// 删掉的手写实体，号留在清单里：新类型拿不到它，roost id next 也跳过它。
// 实体改名在清单里把名字改掉，是一处看得见的手工修改；不靠“旧名字不见了、新名字用同一个号”去猜。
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
	source = regexp.MustCompile(`const EntityKindTeam entity\.EntityKind = [0-9]+`).ReplaceAllString(source, fmt.Sprintf("const EntityKindTeam entity.EntityKind = %d", guild))
	if err := os.WriteFile(path, []byte(source), 0644); err != nil {
		t.Fatal(err)
	}
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Guild") || !strings.Contains(err.Error(), fmt.Sprintf("kind %d", guild)) {
		t.Fatalf("generate with Team on the kind recorded for the removed Guild: %v", err)
	}

	// Team 就是改了名的 Guild：把清单里的名字改掉。
	rewriteProjectFile(t, root, companionManifestPath, `"Guild": {`, `"Team": {`)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after renaming the entry to Team: %v", err)
	}
}

// Kind 在每个构建目标上必须是同一个数：它写进 EntityID，各目标的进程读写同一份数据。
func TestGenerateRefusesAKindThatDiffersAcrossBuildTargets(t *testing.T) {
	root := declaredCompanionProject(t, false)
	perTargetPrincipalKind(t, root, "//roost:entity ", map[string]string{
		"kind_linux.go":   "const EntityKindPlayer entity.EntityKind = 2",
		"kind_windows.go": "const EntityKindPlayer entity.EntityKind = 1",
	})
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Player") || !strings.Contains(err.Error(), "every build target") || !strings.Contains(err.Error(), "linux/") || !strings.Contains(err.Error(), "windows/") {
		t.Fatalf("generate with a kind that is 2 on linux and 1 on windows: %v", err)
	}
}

// 读不出值、标记上也没写 id= 的 Kind 没法登记，generate 停下要一个 id=，不放它过去。
func TestGenerateNeedsANumberForAKindItCannotRead(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindFromAnotherPackage(t, root, "//roost:entity ", 2)
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Player") || !strings.Contains(err.Error(), "id=") {
		t.Fatalf("generate with a kind it cannot read and no id=: %v", err)
	}
	principalKindFromAnotherPackage(t, root, "//roost:entity id=2 ", 2)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with id=2 on the marker: %v", err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != 2 {
		t.Fatalf("generate recorded kind %d for Player, want the 2 written as id=", got)
	}
}

// 手写实体确实要换号时也走 roost id reassign：先改常量，命令把清单挪到新号上，旧号进 retired。
func TestRoostIDReassignMovesAHandwrittenEntityKind(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindConst(t, root, "//roost:entity ", "2")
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
	if out, err := reassign("Player", "--kind", strconv.FormatInt(companionKind(t, root), 10)); err == nil {
		t.Fatalf("roost id reassign onto the companion's kind succeeded:\n%s", out)
	}
	principalKindConst(t, root, "//roost:entity ", "7")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil {
		t.Fatal("generate accepted the Player kind moved from 2 to 7")
	}
	out, err := reassign("Player")
	if err != nil || !strings.Contains(out, "kind 2 -> 7") || !strings.Contains(out, "not migrated") {
		t.Fatalf("roost id reassign Player: %v\n%s", err, out)
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := recordedEntityKinds(t, root)["Player"]; got != 7 || len(allocations.Retired) != 1 || allocations.Retired[0] != (retiredKind{Kind: 2, Owner: "Player"}) {
		t.Fatalf("after roost id reassign: Player %d, retired %v", got, allocations.Retired)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate after the reassignment: %v", err)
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

// 分类可以写成实体包里自己的常量。生成器按构建目标读它的值；值变了、低两位跟着变，同样停下。
func TestGenerateReadsACategoryDeclaredInTheEntityPackage(t *testing.T) {
	root := guildProject(t)
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=CategoryGuild")
	declare := func(expr string) {
		t.Helper()
		source := readProjectFile(t, root, guildEntityFile)
		source = regexp.MustCompile(`\nconst CategoryGuild[^\n]*\n`).ReplaceAllString(source, "\n")
		source += "\nconst CategoryGuild " + expr + "\n"
		if err := os.WriteFile(filepath.Join(root, guildEntityFile), []byte(source), 0644); err != nil {
			t.Fatal(err)
		}
	}
	declare("= entity.EntityCategoryWorld")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if _, bits, _, ok := entityIdentity(t, root, "Guild"); !ok || bits != 2 {
		t.Fatalf("Guild in CategoryGuild = EntityCategoryWorld recorded with category_bits=%d (recorded=%t), want 2", bits, ok)
	}
	declare("= entity.EntityCategoryPlayer")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err == nil || !strings.Contains(err.Error(), "Guild is recorded with category bits 2") {
		t.Fatalf("generate with CategoryGuild moved from World to Player: %v", err)
	}
	// 业务自己排的锁档 6：低两位还是 2。
	declare("entity.EntityCategory = 6")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatalf("generate with CategoryGuild = 6, whose low bits are still 2: %v", err)
	}
}

// 读不出的分类不能登记，也就锁不住：标记上没写 category=（分类靠手写注册），或者写的是别的包的常量。
// generate 停下并说明要怎么写。
func TestGenerateNeedsACategoryItCanRead(t *testing.T) {
	root := guildProject(t)
	rewriteProjectFile(t, root, guildEntityFile, " category=entity.EntityCategoryOther", "")
	err := Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "entity Guild") || !strings.Contains(err.Error(), "category=") {
		t.Fatalf("generate with no category on the Guild marker: %v", err)
	}
	rewriteProjectFile(t, root, guildEntityFile, "//roost:entity ", "//roost:entity category=ranks.Guild ")
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "entity Guild") || !strings.Contains(err.Error(), "ranks.Guild") || !strings.Contains(err.Error(), "cannot be read") {
		t.Fatalf("generate with a category from another package: %v", err)
	}
	// 第一步就停了，什么都没登记：这个工程还没有清单。
	if _, err := os.Stat(filepath.Join(root, companionManifestPath)); !os.IsNotExist(err) {
		t.Fatalf("generate wrote %s although it could not read the category of Guild (stat: %v)", companionManifestPath, err)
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

// 生成器核对的是它读到的声明。运行时真正决定 EntityID 的是注册表：分类可能是手写注册的，常量可能在生成之后被改。
// 生成的 registry 在全部注册完成后，按清单逐个用运行时构造一个 EntityID 对照，不一致就不启动。
func TestRegistryRefusesToStartWhenAnEntityIDWouldChange(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	root := guildProject(t)
	rewriteProjectFile(t, root, guildEntityFile, "category=entity.EntityCategoryOther", "category=CategoryGuild")
	rewriteProjectFile(t, root, guildEntityFile, "\nconst EntityKindGuild", "\nconst CategoryGuild = entity.EntityCategoryWorld\n\nconst EntityKindGuild")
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
	// 常量换了值，没有重新 generate：生成的注册代码引用的还是这个常量，运行时建出的 ID 低两位从 2 变成 0。
	rewriteProjectFile(t, root, guildEntityFile, "const CategoryGuild = entity.EntityCategoryWorld", "const CategoryGuild = entity.EntityCategoryPlayer")
	if got := registered(); !strings.Contains(got, "Guild") || !strings.Contains(got, "category bits 2") {
		t.Fatalf("RegisterAll after CategoryGuild moved from World to Player must refuse, naming the entity and its recorded bits: %s", got)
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
// 标记上的 id= 只是把常量的值再写一遍，可能是过时的。拿它当“旧号还有别的类型在用”的依据，旧号就不退役，
// 下一个新类型会拿到它，换号前存下的 EntityID 就指到新类型上。
func TestRoostIDReassignRetiresTheOldKindWhateverOtherMarkersSay(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindConst(t, root, "//roost:entity ", "2")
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
	// Player 的常量和登记都是 2，标记上多出一个等于伴生号的 id=。
	principalKindConst(t, root, fmt.Sprintf("//roost:entity id=%d ", before), "2")
	if err := runID([]string{"reassign", "PlayerInventory", "--kind", "3", "--root", root}, io.Discard, io.Discard); err != nil {
		t.Fatalf("roost id reassign: %v", err)
	}
	if retired := retiredKinds(t, root); len(retired) != 1 || retired[before] != "PlayerInventory" {
		t.Fatalf("after roost id reassign with a stale id=%d on the Player marker: retired %v, want kind %d given up by PlayerInventory", before, retired, before)
	}
	// 对不上的标记本身过不了核对：它写的不是运行时注册的那个号。
	err = Generate(root, GenerateOptions{Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), "Player") || !strings.Contains(err.Error(), "id=") {
		t.Fatalf("generate with id=%d on a marker whose constant is 2: %v", before, err)
	}
	if err := CheckIDs(root, m); err == nil || !strings.Contains(err.Error(), "id=") {
		t.Fatalf("roost id check with id=%d on a marker whose constant is 2: %v", before, err)
	}
	principalKindConst(t, root, "//roost:entity ", "2")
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
	pet = regexp.MustCompile(`(entity\.EntityKind = |\bid=)[0-9]+`).ReplaceAllString(pet, "${1}"+strconv.FormatInt(before, 10))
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
	principalKindConst(t, root, "//roost:entity ", "2")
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
		if !strings.Contains(got, fmt.Sprintf("entity.EntityKind = %d\n", kind)) || !strings.Contains(got, fmt.Sprintf("//roost:entity id=%d ", kind)) || companionKind(t, root) != 3 {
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
	foreign := regexp.MustCompile(`(entity\.EntityKind = |\bid=)[0-9]+`).ReplaceAllString(definition, "${1}9")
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

// 清单登记的 Kind 由编译器在实体自己的包里核对：生成的接线文件里有一行，只在 entityKind= 是常量、
// 而且等于登记的号时才编译得过。放在实体包里，常量怎么写都看得见：导出的、未导出的、引用别的包的。
// 生成器读不出这些常量，只能照标记上的 id= 登记；常量后来变了值，生成器看不见，工程编译不过。
func TestBuildFailsWhenAKindLeavesItsRecordedNumber(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the generated project against the local checkout")
	}
	for name, c := range map[string]struct {
		entity, wire string
		recorded     int64
		// declare 把实体的 Kind 常量写成取 value 的那种写法，标记上的 id= 保持登记的号。
		declare func(t *testing.T, root string, value int64)
	}{
		"an exported constant computed from another module": {
			entity: "Player", wire: "game/entities/player/player_gen_wire.go", recorded: 2,
			declare: func(t *testing.T, root string, value int64) {
				principalKindFromAnotherPackage(t, root, "//roost:entity id=2 ", int(4-value))
			},
		},
		"an unexported constant that takes its value from a package of the project": {
			entity: "Pet", wire: "game/entities/pet/pet_gen_wire.go", recorded: 7,
			declare: func(t *testing.T, root string, value int64) {
				number := filepath.Join(root, "internal/number/number.go")
				if err := os.MkdirAll(filepath.Dir(number), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(number, []byte(fmt.Sprintf("package number\n\nconst Value = %d\n", value)), 0644); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(filepath.Join(root, "game/entities/pet/entity.go")); err == nil {
					return
				}
				if _, err := Add(root, AddOptions{Kind: "entity", Name: "Pet"}); err != nil {
					t.Fatal(err)
				}
				source := readProjectFile(t, root, "game/entities/pet/entity.go")
				source = strings.Replace(source, `import "github.com/tjbdwanghaibo/roost-core/framework/entity"`, "import (\n\"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\"example.com/declared/internal/number\"\n)", 1)
				source = regexp.MustCompile(`const EntityKindPet entity\.EntityKind = [^\n]+`).ReplaceAllString(source, "const petKind entity.EntityKind = number.Value")
				source = regexp.MustCompile(`//roost:entity id=[0-9]+ entityKind=EntityKindPet`).ReplaceAllString(source, "//roost:entity id=7 entityKind=petKind")
				if !strings.Contains(source, "id=7 entityKind=petKind") || !strings.Contains(source, "petKind entity.EntityKind = number.Value") || !strings.Contains(source, "internal/number") {
					t.Fatalf("fixture entity not rewritten:\n%s", source)
				}
				if err := os.WriteFile(filepath.Join(root, "game/entities/pet/entity.go"), []byte(source), 0644); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			root := declaredCompanionProject(t, false)
			c.declare(t, root, c.recorded)
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatal(err)
			}
			if got := recordedEntityKinds(t, root)[c.entity]; got != c.recorded {
				t.Fatalf("generate recorded kind %d for %s, want the %d written as id=", got, c.entity, c.recorded)
			}
			useLocalRoostCore(t, root)
			build := func() ([]byte, error) {
				cmd := exec.Command("go", "build", "./internal/registry")
				cmd.Dir = root
				cmd.Env = generatedProjectGoEnv()
				return cmd.CombinedOutput()
			}
			if output, err := build(); err != nil {
				t.Fatalf("build with the %s kind on its recorded %d: %v\n%s", c.entity, c.recorded, err, output)
			}
			// 常量换成一个没人占的号，标记上的 id= 没跟着改，不会报重号。
			c.declare(t, root, c.recorded+1)
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatalf("generate cannot see the constant, it should pass: %v", err)
			}
			output, err := build()
			at := regexp.MustCompile(regexp.QuoteMeta(c.wire) + `:([0-9]+):`).FindSubmatch(output)
			if err == nil || at == nil {
				t.Fatalf("a kind constant that left its recorded number must fail the build in the entity's own package; err=%v\n%s", err, output)
			}
			// 编译器只报行号和常量溢出，报错的那一行要写明是哪个实体、登记的是几。
			line, _ := strconv.Atoi(string(at[1]))
			lines := strings.Split(readProjectFile(t, root, c.wire), "\n")
			if want := fmt.Sprintf("%s is recorded with kind %d", c.entity, c.recorded); line < 1 || line > len(lines) || !strings.Contains(lines[line-1], want) {
				t.Fatalf("the build failed on a line that does not say %q:\n%s", want, output)
			}
		})
	}
}

// 身份登记的范围跟着 entity 生成器：它给 game 下哪个标记生成注册，哪个标记的 Kind 就登记、就不能变，
// 也拿不到别的类型让出的号。实体不写在 game/entities/<包> 下也一样。
// 清单按结构体名登记实体，一个号、一个名字都只对应一个类型。两个新实体写了同一个号，或者两个包里的实体同名，
// generate 要指着这两处声明说清楚，而不是登记其中一个、让另一个到编译时才撞上。
func TestGenerateNamesBothDeclarationsThatShareAKindOrAName(t *testing.T) {
	root := declaredCompanionProject(t, false)
	principalKindConst(t, root, "//roost:entity ", "2")
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	declare := func(dir, name string, kind int64) {
		t.Helper()
		path := filepath.Join(root, dir, "entity.go")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		source := fmt.Sprintf("package %s\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\nconst EntityKind%s entity.EntityKind = %d\n\n"+
			"//roost:entity entityKind=EntityKind%s category=entity.EntityCategoryOther\ntype %s struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n",
			filepath.Base(dir), name, kind, name, name)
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
	principalKindConst(t, root, "//roost:entity ", "2")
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
		source := fmt.Sprintf("package boss\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\nconst EntityKindBoss entity.EntityKind = %d\n\n"+
			"//roost:entity entityKind=EntityKindBoss category=entity.EntityCategoryOther\ntype Boss struct {\n\t*entity.EntityBase\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n", kind)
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
	if wire := readProjectFile(t, root, "game/world/boss/boss_gen_wire.go"); !strings.Contains(wire, "// Boss is recorded with kind 6") {
		t.Fatalf("the Boss wiring does not check its recorded kind:\n%s", wire)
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
