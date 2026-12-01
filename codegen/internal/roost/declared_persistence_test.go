package roost

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// 不是手写 DAO 替身：先生成真实工程，再走 Nest、文件 WAL、MongoStore 和冷 Repository。
// Mongo 的传输端用 mongotest；该测试不声称实际 Mongo 服务或跨机验收。
func TestGeneratedDeclaredCompanionPersistence(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a generated consumer")
	}
	root := declaredCompanionProject(t, false)
	def := filepath.Join(root, "db/def/player.go")
	source, err := os.ReadFile(def)
	if err != nil {
		t.Fatal(err)
	}
	// Mirror 的真实发布另有联合测试；本测试专注于两个独立存储实体的原子创建和恢复。
	if err := os.WriteFile(def, []byte(strings.ReplaceAll(string(source), ` remoteview:"public"`, "")), 0644); err != nil {
		t.Fatal(err)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("testdata/declared_persistence/runtime.go.txt")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal/registry/declared_persistence_test.go"), fixture, 0644); err != nil {
		t.Fatal(err)
	}
	useLocalRoostCore(t, root)
	cmd := exec.Command("go", "test", "-race", "-count=1", "-timeout=90s", "./internal/registry")
	cmd.Dir, cmd.Env = root, append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated persistence: %v\n%s", err, out)
	}
}
