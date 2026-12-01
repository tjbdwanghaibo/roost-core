package roost

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeclaredRuntimeRetiresManagedCompanion(t *testing.T) {
	for _, keepParentView := range []bool{true, false} {
		name := "remove_all_views"
		if keepParentView {
			name = "retain_parent_view"
		}
		t.Run(name, func(t *testing.T) {
			const relation = "    Activity *PlayerActivity `entity:\"companion,remote=managed\"`"
			root := declaredRuntimeProject(t, relation)
			writeProjectFile(t, root, "db/def/activity.go", "package dbdef\n//roost:dao coll=activity db=main dbscope=global\ntype PlayerActivity struct { Amount int64 `store:\"1\" remoteview:\"public\"` }\n")
			if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
				t.Fatal(err)
			}
			allocation := readProjectFile(t, root, companionManifestPath)
			const childPath = "game/entities/playeractivity/entity_declared.go"
			child := readProjectFile(t, root, childPath)
			bootstrap := readProjectFile(t, root, "internal/bootstrap/generated.go")
			body := strings.ReplaceAll(readProjectFile(t, root, "db/def/player.go"), relation, "")
			if !keepParentView {
				body = strings.ReplaceAll(body, ` remoteview:"public"`, "")
			}
			writeProjectFile(t, root, "db/def/player.go", body)

			// 旧 managed 定义仍在，但预览必须按新声明判断，且不能修改真实工程。
			if err := Generate(root, GenerateOptions{DryRun: true, Stdout: io.Discard}); err != nil {
				t.Fatalf("preview withdrawal: %v", err)
			}
			if readProjectFile(t, root, childPath) != child || readProjectFile(t, root, "internal/bootstrap/generated.go") != bootstrap {
				t.Fatal("dry-run modified generated files")
			}
			if err := GenerateTransactional(context.Background(), root, GenerateOptions{Stdout: io.Discard, deferDependencies: true}, io.Discard); err != nil {
				t.Fatalf("withdraw declaration: %v", err)
			}
			if _, err := os.Stat(filepath.Join(root, childPath)); !os.IsNotExist(err) {
				t.Fatalf("retired child definition remains: %v", err)
			}
			if got := readProjectFile(t, root, companionManifestPath); got != allocation {
				t.Fatal("withdrawal released a persisted Kind allocation")
			}
			bootstrap = readProjectFile(t, root, "internal/bootstrap/generated.go")
			if strings.Contains(bootstrap, "NewRemoteEntityMod(") || strings.Contains(bootstrap, "NewRemoteMirrorMod(") != keepParentView {
				t.Fatalf("retired companion left incorrect runtime capabilities:\n%s", bootstrap)
			}
			// 未挂载的子 DAO 仍保留 remoteview，不得让旧生成文件多保留一轮装配。
			if err := Generate(root, GenerateOptions{Check: true, Stdout: io.Discard}); err != nil {
				t.Fatalf("withdrawal did not converge in one run: %v", err)
			}
		})
	}
}
