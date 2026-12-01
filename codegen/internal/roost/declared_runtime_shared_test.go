package roost

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeclaredRuntimeIncludesSharedCapabilities(t *testing.T) {
	for _, shared := range []string{"nest", "remote_entity", "remote_mirror"} {
		t.Run(shared, func(t *testing.T) {
			root := declaredRuntimeProject(t, "")
			m, err := decodeManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			if shared == "nest" {
				service := m.Services["game"]
				service.Mods = []string{"dataengine"}
				m.Services["game"] = service
			}
			m.SharedMods = append(m.SharedMods, shared)
			writeRuntimeManifest(t, root, m)
			m, err = LoadManifest(root)
			if err != nil {
				t.Fatal(err)
			}
			mods := serviceConfigMods(m, "game")
			want := "remote_mirror"
			if shared == "remote_entity" {
				want = "remote_entity"
			}
			if !contains(mods, want) || contains(mods, "remote_entity") && contains(mods, "remote_mirror") {
				t.Fatalf("shared %s produced capabilities %v, want only %s", shared, mods, want)
			}
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatal(err)
			}
			bootstrap := readProjectFile(t, root, "internal/bootstrap/generated.go")
			if strings.Contains(bootstrap, "NewRemoteEntityMod(") && strings.Contains(bootstrap, "NewRemoteMirrorMod(") {
				t.Fatal("generated bootstrap assembles mutually exclusive Remote capabilities")
			}
		})
	}
}

func TestDeclaredManagedCompanionCannotUpgradeSharedMirror(t *testing.T) {
	root := declaredRuntimeProject(t, "    Activity *PlayerActivity `entity:\"companion,remote=managed\"`")
	writeDeclaredActivity(t, root)
	m, err := decodeManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	m.SharedMods = append(m.SharedMods, "remote_mirror")
	writeRuntimeManifest(t, root, m)
	if _, err := LoadManifest(root); err == nil || !strings.Contains(err.Error(), "read-only remote_mirror") {
		t.Fatalf("shared read-only capability was silently upgraded: %v", err)
	}
}

func TestDeclaredRuntimeIgnoresRetiredGeneratedChild(t *testing.T) {
	relation := "    Activity *PlayerActivity `entity:\"companion,remote=managed\"`"
	root := declaredRuntimeProject(t, relation)
	writeDeclaredActivity(t, root)
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "db/def/player.go")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	body := strings.ReplaceAll(strings.ReplaceAll(string(raw), relation, ""), ` remoteview:"public"`, "")
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	// 此时旧子实体生成物和目标 DAO 仍在，加载 Manifest 也必须只尊重当前父声明。
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if m.declaredRuntime || len(m.declaredMods) != 0 {
		t.Fatalf("retired generated child retained runtime dependencies: %v", m.declaredMods)
	}
}

func writeRuntimeManifest(t *testing.T, root string, m Manifest) {
	t.Helper()
	raw, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ManifestName), raw, 0644); err != nil {
		t.Fatal(err)
	}
}

func writeDeclaredActivity(t *testing.T, root string) {
	t.Helper()
	body := "package dbdef\n//roost:dao coll=activity db=main dbscope=global\ntype PlayerActivity struct { Amount int64 `store:\"1\" remoteview:\"public\"` }\n"
	if err := os.WriteFile(filepath.Join(root, "db/def/activity.go"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}
