package roost

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func declaredRuntimeProject(t *testing.T, relation string) string {
	t.Helper()
	_, root, err := NewProject(NewOptions{
		Name: "declaredruntime", Module: "example.com/declaredruntime", Out: filepath.Join(t.TempDir(), "project"),
		Services: []string{"game"}, Mods: []string{"dataengine", "nest"}, Features: []string{"dao", "entity", "nest"},
	})
	if err != nil {
		t.Fatal(err)
	}
	write := func(rel, body string) {
		t.Helper()
		file := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
	}
	write("game/entities/player/entity.go", `package player
import (
    "example.com/declaredruntime/db"
    "github.com/tjbdwanghaibo/roost-core/framework/entity"
)
const EntityKindPlayer entity.EntityKind = 1
//roost:entity entityKind=EntityKindPlayer category=entity.EntityCategoryOther
type Player struct {
    *entity.EntityBase
    entity.DaoManager
    dao *db.PlayerDao `+"`dao:\"players\"`"+`
}
`)
	write("db/def/player.go", `package dbdef
//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name string `+"`store:\"1\" remoteview:\"public\"`"+`
`+relation+`
}
`)
	return root
}

func TestDeclaredViewsGenerateTheirRuntimeWithoutManifestEdits(t *testing.T) {
	root := declaredRuntimeProject(t, "")
	manifestBefore := readProjectFile(t, root, ManifestName)
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	mods, err := resolveMods(effectiveServiceMods(m, "game"))
	if err != nil {
		t.Fatal(err)
	}
	if !contains(mods, "remote_mirror") || contains(mods, "remote_entity") {
		t.Fatalf("ordinary view acquired wrong capabilities: %v", mods)
	}
	// 使用正式暂存发布路径，确认配置补缺也随生成结果带回真实工程。
	if err := GenerateTransactional(context.Background(), root, GenerateOptions{Stdout: io.Discard, deferDependencies: true}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := readProjectFile(t, root, ManifestName); got != manifestBefore {
		t.Fatal("derived capabilities must not become another handwritten declaration in roost.yaml")
	}
	bootstrap := readProjectFile(t, root, "internal/bootstrap/generated.go")
	if !strings.Contains(bootstrap, "kitremoteentity.NewRemoteMirrorMod(0)") || strings.Contains(bootstrap, "kitremoteentity.NewRemoteEntityMod(") {
		t.Fatalf("wrong generated runtime:\n%s", bootstrap)
	}
	for _, rel := range []string{"configs/service/config.game.yaml", "configs/service/config.game.prod.example.yaml"} {
		if config := readProjectFile(t, root, rel); !strings.Contains(config, "\nremote_entity:\n") || !strings.Contains(config, "\nredis:\n") {
			t.Fatalf("missing generated runtime configuration in %s", rel)
		}
	}
	if err := Generate(root, GenerateOptions{Check: true, Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if !testing.Short() {
		useLocalRoostCore(t, root)
		cmd := exec.Command("go", "test", "./...")
		cmd.Dir, cmd.Env = root, append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("generated consumer: %v\n%s", err, out)
		}
	}
	// 撤回最后一个声明后自动装配消失；用户填写的配置仍保留供运维自行处理。
	def := filepath.Join(root, "db/def/player.go")
	raw, err := os.ReadFile(def)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(def, []byte(strings.ReplaceAll(string(raw), ` remoteview:"public"`, "")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(readProjectFile(t, root, "internal/bootstrap/generated.go"), "NewRemoteMirrorMod") {
		t.Fatal("removed declaration left its automatically assembled runtime")
	}
}

func TestDeclaredManagedRuntimeTakesPrecedenceOverMirror(t *testing.T) {
	root := declaredRuntimeProject(t, "    Activity *PlayerActivity `entity:\"companion,remote=managed\"`")
	if err := os.WriteFile(filepath.Join(root, "db/def/activity.go"), []byte(`package dbdef
//roost:dao coll=player_activity db=main dbscope=global
type PlayerActivity struct { Amount int64 `+"`store:\"1\" remoteview:\"public\"`"+` }
`), 0644); err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	mods, err := resolveMods(effectiveServiceMods(m, "game"))
	if err != nil {
		t.Fatal(err)
	}
	if !contains(mods, "remote_entity") || contains(mods, "remote_mirror") {
		t.Fatalf("managed companion must use the owner's shared snapshot client: %v", mods)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readProjectFile(t, root, "internal/bootstrap/generated.go"), "kitremoteentity.NewRemoteEntityMod(") {
		t.Fatal("managed companion lacks automatically assembled owner runtime")
	}
}

func TestDeclaredRuntimeRejectsViewsWithoutPersistence(t *testing.T) {
	for _, lifetime := range []string{"noPersist=true", "lifetime=ephemeral", "lifetime=runtime_rebuild"} {
		t.Run(lifetime, func(t *testing.T) {
			root := declaredRuntimeProject(t, "")
			path := filepath.Join(root, "game/entities/player/entity.go")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			body := strings.Replace(string(raw), "//roost:entity ", "//roost:entity "+lifetime+" ", 1)
			if err := os.WriteFile(path, []byte(body), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadManifest(root); err == nil || !strings.Contains(err.Error(), "does not persist") {
				t.Fatalf("unsupported publication lifetime was silently accepted: %v", err)
			}
		})
	}
}

func TestDeclaredRuntimeSeparatesOwnedWritesAndMirrorReads(t *testing.T) {
	root := declaredRuntimeProject(t, "    Activity *PlayerActivity `entity:\"companion,remote=managed\"`")
	if err := os.WriteFile(filepath.Join(root, "db/def/activity.go"), []byte("package dbdef\n//roost:dao coll=activity db=main dbscope=global\ntype PlayerActivity struct { Amount int64 `store:\"1\" remoteview:\"public\"` }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "game/entities/player/entity.go")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "//roost:entity ", "//roost:entity service=game ", 1)), 0644); err != nil {
		t.Fatal(err)
	}
	m, err := decodeManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	m.Services["reader"] = ServiceSpec{Mods: []string{"nest"}}
	raw, err = m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ManifestName), raw, 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	m, err = LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	for service, expected := range map[string]string{"game": "remote_entity", "reader": "remote_mirror"} {
		mods, err := resolveMods(effectiveServiceMods(m, service))
		if err != nil {
			t.Fatal(err)
		}
		if !contains(mods, expected) || (contains(mods, "remote_entity") && contains(mods, "remote_mirror")) {
			t.Fatalf("%s capabilities=%v, want %s", service, mods, expected)
		}
	}
	bootstrap := readProjectFile(t, root, "internal/bootstrap/generated.go")
	if !strings.Contains(bootstrap, `kitremoteentity.WithRouteKinds(registry.RouteKinds("game")...)`) {
		t.Fatal("first generation omitted newly generated managed child's owner routing")
	}
	if err := Generate(root, GenerateOptions{Check: true, Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
}

// 生成会为 DAO 视图补写服务配置；漏带这段配置的工程，--check 必须和普通生成得出同一个结论，报出配置文件过期。
func TestGenerateCheckReportsMissingDeclaredRuntimeConfig(t *testing.T) {
	root := declaredRuntimeProject(t, "")
	const rel = "configs/service/config.game.yaml"
	original := readProjectFile(t, root, rel)
	if err := GenerateTransactional(context.Background(), root, GenerateOptions{Stdout: io.Discard, deferDependencies: true}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if readProjectFile(t, root, rel) == original {
		t.Fatal("fixture: generation did not fill the view runtime configuration")
	}
	if err := Generate(root, GenerateOptions{Check: true, Stdout: io.Discard}); err != nil {
		t.Fatal("complete project reported stale:", err)
	}
	if err := os.WriteFile(filepath.Join(root, rel), []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	err := Generate(root, GenerateOptions{Check: true, Stdout: io.Discard})
	if err == nil || !strings.Contains(err.Error(), rel) {
		t.Fatalf("check missed the configuration generate would fill: %v", err)
	}
}
