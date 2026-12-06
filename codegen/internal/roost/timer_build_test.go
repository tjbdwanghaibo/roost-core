package roost

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	daogen "github.com/tjbdwanghaibo/roost-core/codegen/internal/dao"
	entitygen "github.com/tjbdwanghaibo/roost-core/codegen/internal/entity"
)

// Exercise the generated constructor, not a hand-written approximation of its error exits.
func TestTimerOnFailedComponentInit(t *testing.T) {
	t.Parallel()
	root := newTimerProject(t)
	if _, err := Add(root, AddOptions{Kind: "timer", Entity: "Player", Warnings: io.Discard}); err != nil {
		t.Fatal(err)
	}
	const pkg = "game/entities/player"
	src := readProjectFile(t, root, pkg+"/entity.go")
	src = strings.Replace(src, "type Player struct {", "type Player struct {\n\tcheck *LoadCheck `comp:\"compTypeLoadCheck\"`", 1)
	writeProjectFile(t, root, pkg+"/entity.go", src+"\nconst compTypeLoadCheck = CompTypeTimer + 1\ntype LoadCheck struct { entity.ComponentBase }\n")
	writeProjectFile(t, root, pkg+"/timer_build_test.go", readProjectFile(t, "testdata", "timer_build_test.go"))
	if err := daogen.Run([]string{"-def", filepath.Join(root, "db/def"), "-out", filepath.Join(root, "db"), "-pkg", "db"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := entitygen.Run([]string{"-dir", filepath.Join(root, pkg)}, io.Discard); err != nil {
		t.Fatal(err)
	}

	// Compile this single package against the local framework and its pinned dependency graph.
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	const core = "github.com/tjbdwanghaibo/roost-core"
	mod := strings.Replace(readProjectFile(t, repo, "go.mod"), "module "+core, "module example.com/planet", 1)
	writeProjectFile(t, root, "go.mod", mod+"\nrequire "+core+" v0.0.0\nreplace "+core+" => "+strconv.Quote(filepath.ToSlash(repo))+"\n")
	writeProjectFile(t, root, "go.sum", readProjectFile(t, repo, "go.sum"))
	cmd := exec.CommandContext(t.Context(), "go", "test", "-count=1", "-v", "-run", "^TestTimerBuild$", "./"+pkg)
	cmd.Dir, cmd.Env = root, append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "--- PASS: TestTimerBuild") {
		t.Fatalf("generated timer build test: %v\n%s", err, out)
	}
	t.Logf("%s", out)
}
