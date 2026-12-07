package roost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const dependencyUpdateTimeout = 5 * time.Minute
const coreModulePath = "github.com/tjbdwanghaibo/roost-core"

// A nil resolver is files-only (including --skip-deps); it makes no Go query.
type stageDependencyResolver func(context.Context, string, Manifest) error

func projectDependencyResolver(skip bool, stdout, stderr io.Writer) stageDependencyResolver {
	if skip {
		return nil
	}
	return func(ctx context.Context, stage string, m Manifest) error {
		return updateFrameworkDependencies(ctx, stage, m, stdout, stderr, runDependencyCommand)
	}
}

type dependencyCommandRunner func(context.Context, string, io.Writer, io.Writer, ...string) error

type dependencyFileSnapshot struct {
	path   string
	body   []byte
	mode   os.FileMode
	exists bool
}

// UpdateFrameworkDependencies resolves the single Core module in a staged copy
// of the project, then commits only go.mod and go.sum.
// When ctx ends before the commit, nothing is committed and the staging tree is
// removed; a commit that started is finished.
func UpdateFrameworkDependencies(ctx context.Context, root string, manifest Manifest, stdout, stderr io.Writer) error {
	return updateFrameworkDependenciesTransactional(ctx, root, manifest, stdout, stderr, runDependencyCommand)
}

func updateFrameworkDependenciesTransactional(ctx context.Context, root string, manifest Manifest, stdout, stderr io.Writer, run dependencyCommandRunner) error {
	if err := manifest.Validate(); err != nil {
		return err
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	stage, err := os.MkdirTemp(filepath.Dir(absRoot), ".roost-deps-*")
	if err != nil {
		return err
	}
	// Every exit removes the stage, an interrupted one included: the CLI entry
	// turns the signal into ctx and dies of it only after this returns.
	defer os.RemoveAll(stage)
	if err := copyProject(ctx, absRoot, stage); err != nil {
		return fmt.Errorf("stage framework dependencies: %w", err)
	}
	inputs, err := snapshotProjectInputs(stage, manifest)
	if err != nil {
		return fmt.Errorf("snapshot dependency inputs: %w", err)
	}
	if err := updateFrameworkDependencies(ctx, stage, manifest, stdout, stderr, run); err != nil {
		return inProjectPaths(err, stage, absRoot)
	}
	changes, err := planExplicitStagedFiles(absRoot, stage, "go.mod", "go.sum")
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("framework dependencies not committed: %w", err)
	}
	if err := verifyProjectInputs(absRoot, manifest, inputs); err != nil {
		return err
	}
	reachStagePhase(ctx, "commit")
	return commitSyncChanges(changes)
}

// TidyProjectDependencies records module checksums introduced by newly
// generated imports without upgrading framework versions. This keeps the
// beginner workflow buildable immediately after `roost generate`.
func TidyProjectDependencies(ctx context.Context, root string, stdout, stderr io.Writer) error {
	return tidyProjectDependencies(ctx, root, stdout, stderr, runDependencyCommand)
}

func tidyProjectDependencies(ctx context.Context, root string, stdout, stderr io.Writer, run dependencyCommandRunner) error {
	if run == nil {
		return errors.New("dependency command runner is nil")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	goMod := filepath.Join(absRoot, "go.mod")
	if _, err := os.Stat(goMod); err != nil {
		return fmt.Errorf("tidy project dependencies requires go.mod: %w", err)
	}
	snapshots, err := snapshotDependencyFiles(goMod, filepath.Join(absRoot, "go.sum"))
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, dependencyUpdateTimeout)
	defer cancel()
	if err := tidyAndCheckCore(ctx, absRoot, stdout, stderr, run); err != nil {
		return rollbackDependencyUpdate(snapshots, fmt.Errorf("tidy generated dependencies: %w", err))
	}
	return nil
}

func updateFrameworkDependencies(ctx context.Context, root string, manifest Manifest, stdout, stderr io.Writer, run dependencyCommandRunner) error {
	if err := manifest.Validate(); err != nil {
		return err
	}
	if run == nil {
		return errors.New("framework dependency command runner is nil")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	goMod := filepath.Join(absRoot, "go.mod")
	if _, err := os.Stat(goMod); err != nil {
		return fmt.Errorf("framework dependencies require go.mod: %w", err)
	}
	snapshots, err := snapshotDependencyFiles(goMod, filepath.Join(absRoot, "go.sum"))
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, dependencyUpdateTimeout)
	defer cancel()
	// One module. wiring lives at roost-core/wiring/, which is a PACKAGE path,
	// not a module path — asking `go get` for it would be asking for a module
	// that does not exist. The version a project pins for it is the core version.
	queries := []string{
		coreModulePath + "@" + normalizedVersionPolicy(manifest.Versions.Core),
	}
	if err := run(ctx, absRoot, stdout, stderr, append([]string{"get"}, queries...)...); err != nil {
		return rollbackDependencyUpdate(snapshots, fmt.Errorf("resolve framework dependencies: %w", err))
	}
	if err := tidyAndCheckCore(ctx, absRoot, stdout, stderr, run); err != nil {
		return rollbackDependencyUpdate(snapshots, fmt.Errorf("tidy framework dependencies: %w", err))
	}
	return nil
}

// No @query here. Read the module Go actually selected after tidy, not the
// policy, proxy's newest tag, or a version guessed from a require line.
func tidyAndCheckCore(ctx context.Context, root string, stdout, stderr io.Writer, run dependencyCommandRunner) error {
	if err := run(ctx, root, stdout, stderr, "mod", "tidy"); err != nil {
		return err
	}
	var raw bytes.Buffer
	if err := run(ctx, root, &raw, stderr, "list", "-mod=readonly", "-m", "-json", coreModulePath); err != nil {
		return fmt.Errorf("read selected core: %w", err)
	}
	var selected struct {
		Path, Version string
		Replace       *struct{ Path, Version string }
	}
	if err := json.Unmarshal(raw.Bytes(), &selected); err != nil {
		return fmt.Errorf("read selected core: %w", err)
	}
	if selected.Path != coreModulePath || selected.Version == "" {
		return fmt.Errorf("expected the selected %s module, got %q at %q", coreModulePath, selected.Path, selected.Version)
	}
	check := func(path, version string) error {
		if err := validateVersionPolicy("core", version, minimumVersions.Core); err != nil {
			return fmt.Errorf("Go selected %s@%s: %w; use a proxy that provides a supported core or stay on the matching older CLI", path, version, err)
		}
		return nil
	}
	if err := check(selected.Path, selected.Version); err != nil {
		return err // a replace must not hide an insufficient version in the lock
	}
	if r := selected.Replace; r != nil {
		if r.Version != "" {
			return check(r.Path, r.Version)
		}
		fmt.Fprintf(stdout, "core replaced by local source %s; published core compatibility not verified\n", r.Path)
	}
	return nil
}

// normalizedVersionPolicy 把 roost.yaml 的版本策略换成 go get 的版本查询。latest 用 @upgrade：
// 有更新的版本就升到最新，没有就保持当前要求，绝不往下拉。@latest 取的是代理此刻报的最新号，
// 代理还没收录刚打的 tag、或工程用 replace 指向本地检出时，会把已要求的版本降下去（replace 时成零伪版本），
// 低于生成物要求的最低 core。写明的版本照原样查询，那是使用者明确要的版本。
func normalizedVersionPolicy(version string) string {
	version = strings.TrimSpace(version)
	if strings.EqualFold(version, "latest") {
		return "upgrade"
	}
	return version
}

func runDependencyCommand(ctx context.Context, root string, stdout, stderr io.Writer, args ...string) error {
	return runDependencyBinary(ctx, "go", root, stdout, stderr, args...)
}

// runDependencyBinary is runDependencyCommand with the binary as a parameter,
// so tests can stand in for the go tool.
func runDependencyBinary(ctx context.Context, binary, root string, stdout, stderr io.Writer, args ...string) error {
	// a tree, so cancellation also kills the compile / git
	// processes go started inside root (a .roost-deps-* / .roost-generate-*
	// staging tree) instead of leaving them running there.
	if err := runCommandTree(ctx, root, appendWithoutGoWork(os.Environ(), "GOWORK=off"), stdout, stderr, binary, args...); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("go %s timed out after %s: %w", strings.Join(args, " "), dependencyUpdateTimeout, ctx.Err())
		}
		if ctx.Err() != nil {
			return fmt.Errorf("go %s interrupted: %w", strings.Join(args, " "), ctx.Err())
		}
		return fmt.Errorf("go %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

func appendWithoutGoWork(environment []string, value string) []string {
	filtered := make([]string, 0, len(environment)+1)
	for _, item := range environment {
		if strings.HasPrefix(strings.ToUpper(item), "GOWORK=") {
			continue
		}
		filtered = append(filtered, item)
	}
	return append(filtered, value)
}

func snapshotDependencyFiles(paths ...string) ([]dependencyFileSnapshot, error) {
	snapshots := make([]dependencyFileSnapshot, 0, len(paths))
	for _, path := range paths {
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			snapshots = append(snapshots, dependencyFileSnapshot{path: path})
			continue
		}
		if err != nil {
			return nil, err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		snapshots = append(snapshots, dependencyFileSnapshot{path: path, body: body, mode: info.Mode().Perm(), exists: true})
	}
	return snapshots, nil
}

func rollbackDependencyUpdate(snapshots []dependencyFileSnapshot, cause error) error {
	var rollbackErr error
	for _, snapshot := range snapshots {
		if snapshot.exists {
			if err := writeAtomic(snapshot.path, snapshot.body, snapshot.mode); err != nil {
				rollbackErr = errors.Join(rollbackErr, fmt.Errorf("restore %s: %w", snapshot.path, err))
			}
			continue
		}
		if err := os.Remove(snapshot.path); err != nil && !os.IsNotExist(err) {
			rollbackErr = errors.Join(rollbackErr, fmt.Errorf("remove generated %s: %w", snapshot.path, err))
		}
	}
	return errors.Join(cause, rollbackErr)
}
