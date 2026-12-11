package roost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/marker"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/tjbdwanghaibo/roost-core/codegen/internal/attribute"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/dao"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/entity"
	codeerr "github.com/tjbdwanghaibo/roost-core/codegen/internal/errcode"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/nest"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/protocol"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/registry"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/servicerpc"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/tablegen"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/webroute"
)

// generatorRuns serializes generator execution within the process. The
// generators were written as one-shot commands and have not been audited for
// concurrent runs; cross-process conflicts are handled by the commit guards.
//
// It no longer guards a working directory: runGenerators used to os.Chdir the
// whole process into the tree it generated (often a .roost-sync-* or
// .roost-generate-* staging tree), so every child process another goroutine
// started without exec.Cmd.Dir during that window inherited the staging tree
// as its working directory. On Windows a process's working directory cannot be
// deleted while it runs, so the stage outlived the command that made it.
// Generators now receive paths under the root instead.
var generatorRuns sync.Mutex

type GenerateOptions struct {
	Changed bool
	Check   bool
	DryRun  bool
	// Force makes every generator rewrite its outputs even when the content
	// is unchanged. The default relies on content-hash short-circuiting, so
	// an idempotent regeneration leaves file mtimes alone and incremental
	// builds stay warm.
	Force  bool
	Stdout io.Writer
	// syncProject 只供模块安装使用：新增自带实体、定时器或开启自身同步时，在同一暂存树里刷新 owner / shutdown / 定时器接线。
	// 普通 generate 仍要求调用方显式 project sync，不隐式接受手工改过的工程结构。
	syncProject bool
	// deferDependencies 只用于新工程的内层配方安装；依赖解析由 project new 的外层 CLI 决定。
	deferDependencies bool
}

type generator struct {
	Feature  string
	Name     string
	Prefixes []string
	// DefinesEntities 先更新声明产生的实体骨架，再校验运行时权限和服务归属。
	DefinesEntities bool
	// Always runs this generator regardless of the feature set and regardless
	// of which files changed. The registry aggregate is Always because its
	// inputs are //roost:register markers anywhere in the tree — including in
	// code that another generator in this same run just emitted — so neither
	// the feature gate nor a changed-file prefix can decide for it.
	Always bool
	// Run generates into the project at root, an absolute path. Generators
	// get paths under root, never the process working directory.
	Run func(root string, w io.Writer) error
}

// under names a project-relative path (slash-separated, as the generator
// defaults spell it) inside root.
func under(root, rel string) string {
	return filepath.Join(root, filepath.FromSlash(rel))
}

func forceArg(args []string, force bool) []string {
	if force {
		return append(args, "-force")
	}
	return args
}

func generatorsFor(m Manifest, force bool) []generator {
	generators := []generator{
		{Name: "module-service", Always: true, Run: func(root string, w io.Writer) error { return generateModuleServices(root, m) }},
		{Feature: "entity", Name: "entity-kinds", Always: true, DefinesEntities: true, Run: func(root string, w io.Writer) error { return recordEntityKinds(root) }},
		{Feature: "entity", Name: "dao-entities", Always: true, DefinesEntities: true, Run: func(root string, w io.Writer) error { return generateDAOEntities(root, m, w) }},
		{Feature: "dao", Name: "dao", Prefixes: []string{"db/def/"}, Run: func(root string, w io.Writer) error {
			return dao.Run(forceArg([]string{"-def", under(root, dao.DefaultDefDir), "-out", under(root, dao.DefaultOutDir)}, force), w)
		}},
		{Feature: "errcode", Name: "errcode", Prefixes: []string{"game/", "internal/", "service/"}, Run: func(root string, w io.Writer) error {
			return codeerr.Run([]string{"-root", root, "-out", under(root, codeerr.DefaultOutFile)}, w)
		}},
		{Feature: "protocol", Name: "protocol", Prefixes: []string{"protocol/def/"}, Run: func(root string, w io.Writer) error {
			args := []string{
				"-def", under(root, protocol.DefaultDefDir),
				"-proto", under(root, "protocol/proto"),
				"-pb", under(root, "protocol/pb"),
				"-msgid", under(root, "protocol/msgid"),
				"-manifest", under(root, "protocol/protocol_manifest.json"),
				"-robot-protocol", under(root, "loadtest/protocol/registry_gen.go"),
			}
			if _, enabled := m.Access["player"]; enabled {
				args = append(args,
					"-bind", under(root, protocol.DefaultBindDir),
					"-handlers", under(root, protocol.DefaultHandlerFile),
					"-controllers", under(root, "game/controllers"),
				)
			} else {
				args = append(args, "-bind", "", "-handlers", "")
			}
			return protocol.Run(forceArg(args, force), w)
		}},
		{Feature: "entity", Name: "entity", Prefixes: []string{"db/def/", "game/entities/", "game/components/", "game/view/", companionManifestPath}, Run: func(root string, w io.Writer) error {
			// -kinds：前两步已经把每个实体的 Kind 登记进清单，接线按登记的号生成编译期核对。
			args := []string{"-dir", under(root, "game"), "-kinds", under(root, companionManifestPath)}
			if selfSyncEnabled(m) {
				// access.player.self_sync：Player 缺省 sync=true，没写 subjectPacker= 时生成默认 packer。
				args = append(args, "-self-sync", selfSyncEntityName)
			}
			return entity.Run(forceArg(args, force), w)
		}},
		{Feature: "nest", Name: "nest", Prefixes: []string{"db/def/", "game/entities/", "game/components/", "game/handler/"}, Run: func(root string, w io.Writer) error {
			return nest.Run(forceArg([]string{"-dir", under(root, "game")}, force), w)
		}},
		{Feature: "attribute", Name: "attribute", Prefixes: []string{"game/modules/gameplay/attribute/"}, Run: func(root string, w io.Writer) error {
			// 只改了 roost.yaml 的 features、没跑 project sync 时没有 runtime.go：生成的代码会引用未定义的 AttrID 等类型，
			// 编译时才失败。这里先指出缺的那一步。
			if _, err := os.Stat(under(root, attributeDir+"/runtime.go")); os.IsNotExist(err) {
				return errAttributeRuntimeMissing
			}
			return attribute.Run(forceArg([]string{"-dir", under(root, "game/modules/gameplay/attribute")}, force), w)
		}},
		// tablegen keeps its historical unconditional -force: its outputs use
		// exists-refuses-overwrite semantics rather than content hashing, so
		// dropping force would fail every regeneration after a schema change.
		{Feature: "config", Name: "config-template", Prefixes: []string{"configs/schema/"}, Run: func(root string, w io.Writer) error {
			return tablegen.Run([]string{"-meta", under(root, tablegen.DefaultMetaDir), "-csv-template", under(root, "configs/table_template"), "-force"}, w)
		}},
		{Feature: "config", Name: "config-data", Prefixes: []string{"configs/schema/", "configs/table/"}, Run: func(root string, w io.Writer) error {
			// A schema without any CSV yet is the normal state between
			// `roost project new` and the first planner table, and tablegen
			// reads one CSV per meta unconditionally, so config-data is
			// skipped until a CSV exists (v1.17.2 behavior). The manifest
			// alone cannot be the trigger: the scaffold always writes an
			// empty one, which made that skip dead and failed every such
			// project. Only a manifest that still owns
			// JSON files has retirement work to do.
			if empty, err := dirHasNoDataFiles(under(root, "configs/table")); err != nil {
				return err
			} else if empty {
				if owns, err := tablegen.ManifestOwnsJSON(under(root, "configs/data")); err != nil {
					return err
				} else if !owns {
					return nil
				}
			}
			return tablegen.Run([]string{"-meta", under(root, tablegen.DefaultMetaDir), "-csv", under(root, "configs/table"), "-json", under(root, "configs/data"), "-force"}, w)
		}},
		// -csv 只用于把 layout=kv 表的 note 列写进生成代码的注释（没有 kv 表时不读 CSV），所以 configs/table 也算它的输入。
		{Feature: "config", Name: "config-go", Prefixes: []string{"configs/schema/", "configs/table/"}, Run: func(root string, w io.Writer) error {
			return tablegen.Run([]string{"-meta", under(root, tablegen.DefaultMetaDir), "-csv", under(root, "configs/table"), "-out", under(root, "configs/generated"), "-force"}, w)
		}},
		{Feature: "webroute", Name: "webroute", Prefixes: []string{"service/"}, Run: func(root string, w io.Writer) error {
			return webroute.Run(forceArg([]string{"-dir", under(root, "service")}, force), w)
		}},
		// The project's own cross-process services (roost add rpc): each
		// internal/rpc/<name> package is one servicerpc run — transport and
		// assembly halves from its //roost:rpc interface. servicerpc writes
		// only when the content changed, so -force is not needed.
		{Feature: "rpc", Name: "servicerpc", Prefixes: []string{"internal/rpc/"}, Run: func(root string, w io.Writer) error {
			for _, dir := range projectRPCDirs(root, m) {
				// 在 rpc 包目录里以 -dir . 运行：servicerpc 把参数写进生成文件头作为重跑命令，必须与接口文件的
				// //go:generate（-dir .）一致，否则 go generate ./... 与 roost generate 互相改写文件头，
				// generate --check 永远报过期。
				if err := servicerpc.RunIn(filepath.Join(root, filepath.FromSlash(dir)), []string{"-dir", "."}, w); err != nil {
					return fmt.Errorf("%s: %w", dir, err)
				}
			}
			return nil
		}},
		{Name: "endpoint", Always: true, Run: func(root string, w io.Writer) error {
			return generateEndpoints(root, m, w)
		}},
		// Last, and unconditional: the aggregate collects //roost:register
		// markers, including the ones the generators above just wrote.
		{Name: "registry", Always: true, Run: func(root string, w io.Writer) error {
			return registry.Run(root, m.Project.Module, w)
		}},
	}
	// 前后端公共协议目录：只有声明了 client_export 的工程才有这一步（没声明的生成结果逐字节不变）。放在最后，
	// 读本轮刚生成的 protocol.proto、dao_sync.proto 与 dao_sync_apply.cs。
	if m.ClientExport.protocol() {
		generators = append(generators, generator{Name: "client-export", Always: true, Run: func(root string, w io.Writer) error {
			return generateClientExport(root, m, w)
		}})
	}
	// 配置表导出给客户端（client_export.config）：只读 configs/schema 与 configs/table，不要 protoc；没声明的工程没有这一步。
	if m.ClientExport != nil && m.ClientExport.Config != nil {
		generators = append(generators, generator{Name: "client-config-export", Always: true, Run: func(root string, w io.Writer) error {
			return generateClientConfigExport(root, m, w)
		}})
	}
	return generators
}

// Generate runs the generators in place (or, with Check, in a throwaway copy).
func Generate(root string, options GenerateOptions) error {
	return generate(context.Background(), root, options)
}

func generate(ctx context.Context, root string, options GenerateOptions) error {
	if options.Stdout == nil {
		options.Stdout = io.Discard
	}
	manifest, err := LoadManifest(root)
	if err != nil {
		return err
	}
	if options.Check {
		return checkGenerated(ctx, root, manifest, options.Stdout)
	}
	if _, err := checkSelfSync(root, manifest); err != nil {
		return err
	}
	selected := generatorsFor(manifest, options.Force)
	if options.Changed {
		changed, err := gitChanged(root)
		if err != nil {
			return err
		}
		selected = filterChanged(selected, changed)
	}
	return runGenerators(ctx, root, manifest, selected, options)
}

// GenerateTransactional runs every selected generator and go mod tidy in a
// sibling staging tree. Generated artifacts, new Controller scaffolds and dependency
// metadata are committed as one rollback-capable batch after the pipeline succeeds.
// When ctx ends before the commit, nothing is committed and the staging tree is
// removed; a commit that started is finished.
func GenerateTransactional(ctx context.Context, root string, options GenerateOptions, stderr io.Writer) error {
	if options.Stdout == nil {
		options.Stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if options.Check || options.DryRun {
		return generate(ctx, root, options)
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	manifest, err := LoadManifest(absRoot)
	if err != nil {
		return err
	}
	if !options.syncProject {
		if _, err := checkSelfSync(absRoot, manifest); err != nil {
			return err
		}
	}
	stage, err := os.MkdirTemp(filepath.Dir(absRoot), ".roost-generate-*")
	if err != nil {
		return err
	}
	// Every exit removes the stage, an interrupted one included: the CLI entry
	// turns the signal into ctx and dies of it only after this returns.
	defer os.RemoveAll(stage)
	if err := copyProject(ctx, absRoot, stage); err != nil {
		return fmt.Errorf("stage generation: %w", err)
	}
	inputs, err := snapshotProjectInputs(stage, manifest)
	if err != nil {
		return fmt.Errorf("snapshot generation inputs: %w", err)
	}
	var refreshed []string
	if options.syncProject {
		refreshed, err = refreshGeneratedShutdownConfigs(stage, manifest.withEntityOwners(stage))
		if err != nil {
			return inProjectPaths(err, stage, absRoot)
		}
		if _, err := syncManifest(stage, manifest); err != nil {
			return inProjectPaths(err, stage, absRoot)
		}
		// 模块安装可在本次开启 self_sync。先在暂存树补齐正式推送定义，
		// 再校验完整工程；不能要求安装前就存在这份尚未生成的业务文件。
		if _, err := checkSelfSync(stage, manifest); err != nil {
			return inProjectPaths(err, stage, absRoot)
		}
	}
	var stagedStdout, stagedStderr bytes.Buffer
	selected := generatorsFor(manifest, options.Force)
	if options.Changed {
		changed, changedErr := gitChanged(absRoot)
		if changedErr != nil {
			return changedErr
		}
		selected = filterChanged(selected, changed)
	}
	stagedOptions := options
	stagedOptions.Changed = false
	stagedOptions.Stdout = &stagedStdout
	if err := runGenerators(ctx, stage, manifest, selected, stagedOptions); err != nil {
		replayStagedOutput(options.Stdout, stagedStdout.String(), stage, absRoot)
		return inProjectPaths(err, stage, absRoot)
	}
	if !options.deferDependencies {
		if err := TidyProjectDependencies(ctx, stage, &stagedStdout, &stagedStderr); err != nil {
			replayStagedOutput(options.Stdout, stagedStdout.String(), stage, absRoot)
			replayStagedOutput(stderr, stagedStderr.String(), stage, absRoot)
			return inProjectPaths(err, stage, absRoot)
		}
	}
	changes, err := planStagedProjectCommit(absRoot, stage, manifest)
	if err != nil {
		return err
	}
	dependencyChanges, err := planExplicitStagedFiles(absRoot, stage, append(refreshed, "go.mod", "go.sum")...)
	if err != nil {
		return err
	}
	changes, err = mergeSyncChanges(changes, dependencyChanges)
	if err != nil {
		return err
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].rel < changes[j].rel })
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("generated files not committed: %w", err)
	}
	if err := verifyProjectInputs(absRoot, manifest, inputs); err != nil {
		return err
	}
	// The commit is not cut short by ctx: once it starts it finishes (or rolls
	// itself back on its own failure), so an interrupt leaves either nothing
	// or the whole batch committed.
	reachStagePhase(ctx, "commit")
	if err := commitSyncChanges(changes); err != nil {
		return err
	}
	replayStagedOutput(options.Stdout, stagedStdout.String(), stage, absRoot)
	replayStagedOutput(stderr, stagedStderr.String(), stage, absRoot)
	return nil
}

// snapshotProjectInputs records application-owned source and configuration
// that generators may read. Codegen-owned output and dependency metadata are
// excluded because they are independently guarded by syncChange.before.
func snapshotProjectInputs(root string, manifest Manifest) (map[string][sha256.Size]byte, error) {
	plan, err := renderProject(manifest.withServicePackages(root))
	if err != nil {
		return nil, err
	}
	owned := make(map[string]bool, len(plan))
	for rel, file := range plan {
		if file.Owned {
			owned[filepath.ToSlash(rel)] = true
		}
	}
	out := make(map[string][sha256.Size]byte)
	err = filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root {
				rel, relErr := filepath.Rel(root, path)
				if relErr != nil {
					return relErr
				}
				if skippedProjectDirectory(rel) {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if rel == "go.mod" || rel == "go.sum" || owned[rel] {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if hasGeneratedHeader(path, raw) || isGeneratedData(path) || protocol.IsGeneratedArtifact(rel, raw) || manifest.ClientExport.owns(rel) {
			return nil
		}
		out[rel] = sha256.Sum256(raw)
		return nil
	})
	return out, err
}

func verifyProjectInputs(root string, manifest Manifest, expected map[string][sha256.Size]byte) error {
	current, err := snapshotProjectInputs(root, manifest)
	if err != nil {
		return fmt.Errorf("verify project inputs: %w", err)
	}
	changed := diffSnapshot(expected, current)
	if len(changed) == 0 {
		return nil
	}
	const maxReported = 5
	reported := changed
	if len(reported) > maxReported {
		reported = reported[:maxReported]
	}
	detail := strings.Join(reported, ", ")
	if len(changed) > len(reported) {
		detail += fmt.Sprintf(" (and %d more)", len(changed)-len(reported))
	}
	return fmt.Errorf("project inputs changed while code generation was running: %s; rerun the command", detail)
}

// inProjectPaths reports err with the staging tree's paths replaced by the
// project's: a generator or go command fails on a file it read in the
// stage, and by the time the message is read the stage no longer exists. It
// keeps err for errors.Is / As.
func inProjectPaths(err error, stage, root string) error {
	if err == nil {
		return nil
	}
	return &stagePathError{err: err, stage: stage, root: root}
}

type stagePathError struct {
	err         error
	stage, root string
}

func (e *stagePathError) Error() string {
	message := strings.ReplaceAll(e.err.Error(), e.stage, e.root)
	return strings.ReplaceAll(message, filepath.ToSlash(e.stage), filepath.ToSlash(e.root))
}

func (e *stagePathError) Unwrap() error { return e.err }

func replayStagedOutput(writer io.Writer, value, stage, root string) {
	if value == "" {
		return
	}
	value = strings.ReplaceAll(value, stage, root)
	value = strings.ReplaceAll(value, filepath.ToSlash(stage), filepath.ToSlash(root))
	_, _ = io.WriteString(writer, value)
}

// runGenerators runs the generators in order and stops before the next one
// once ctx ends; a generator that started runs to completion (they are short
// and in-process).
func runGenerators(ctx context.Context, root string, manifest Manifest, generators []generator, options GenerateOptions) error {
	generatorRuns.Lock()
	defer generatorRuns.Unlock()
	root, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	// The //cube: prefix is no longer read; a project that still carries it
	// fails here, naming the files, instead of generating nothing for them.
	if retired, err := marker.FindRetiredPrefix(root); err != nil {
		return fmt.Errorf("scan for retired markers: %w", err)
	} else if len(retired) > 0 {
		return fmt.Errorf("%d file(s) use the retired //cube: marker prefix, which is no longer read; rename it to //roost: in: %s", len(retired), strings.Join(retired, ", "))
	}
	// dry-run 也按当前声明校验，不能让待删除的旧骨架阻塞预览；只在副本中更新定义。
	if options.DryRun {
		stage, err := os.MkdirTemp("", "roost-declarations-preview-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(stage)
		if err := copyProject(ctx, root, stage); err != nil {
			return err
		}
		root = stage
	}
	run := func(gen generator) error {
		if !gen.Always && !hasFeature(manifest, gen.Feature) {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("generator %s not started: %w", gen.Name, err)
		}
		if options.DryRun {
			fmt.Fprintf(options.Stdout, "would run: %s\n", gen.Name)
			if !gen.DefinesEntities {
				return nil
			}
		} else {
			fmt.Fprintf(options.Stdout, "==> %s\n", gen.Name)
			reachStagePhase(ctx, "generator")
		}
		if err := gen.Run(root, options.Stdout); err != nil {
			return fmt.Errorf("generator %s: %w", gen.Name, err)
		}
		return nil
	}
	// 新增、变更和撤销关系统一先收敛定义；校验不能读取上一轮生成的 Remote 权限事实。
	for _, gen := range generators {
		if gen.DefinesEntities {
			if err := run(gen); err != nil {
				return err
			}
		}
	}
	manifest, err = manifest.withDeclaredRuntime(root)
	if err != nil {
		return err
	}
	if !options.DryRun {
		if err := refreshDeclaredRuntime(root, manifest, options.Stdout); err != nil {
			return fmt.Errorf("assemble DAO declarations: %w", err)
		}
	}
	// remote=managed 实体的写权限由 remote_entity Mod 提供：带 Nest 的服务全都没有它时，生成、编译都能过，
	// 运行时每次写都被拒。实体定义收敛后、生成实现前拒绝并给出命令；只有部分服务缺时提示（见 remoteRuntimeHosts）。
	if missing, partial, err := remoteRuntimeHosts(root, manifest); err != nil {
		return fmt.Errorf("scan entity markers: %w", err)
	} else if missing != "" {
		return errors.New(missing)
	} else if partial != "" && !options.DryRun {
		fmt.Fprintln(options.Stdout, "WARN: "+partial)
	}
	// 实体归属服务（//roost:entity service=）：取值必须是声明过的、带 Nest 的业务服务，bootstrap 与归属一致。
	if err := checkEntityOwnersBeforeGenerate(root, manifest); err != nil {
		return err
	}
	// client_export 要 C# / TS 时在生成实现前核对 protoc（TS 还有 protoc-gen-es），避免全跑完才在导出时失败。
	if manifest.ClientExport.needsProtoc() && !options.DryRun {
		if _, err := manifest.ClientExport.resolveProtoc(); err != nil {
			return err
		}
	}
	if manifest.ClientExport.ts() && !options.DryRun {
		if _, err := manifest.ClientExport.resolveProtocGenEs(); err != nil {
			return err
		}
	}
	for _, gen := range generators {
		if gen.DefinesEntities {
			continue
		}
		if err := run(gen); err != nil {
			return err
		}
	}
	if !options.DryRun {
		// 最终按当前定义刷新 route 与注册，不保留上一轮推导出的能力。
		manifest, err = manifest.withDeclaredRuntime(root)
		if err != nil {
			return err
		}
		if err := refreshDeclaredRuntime(root, manifest, options.Stdout); err != nil {
			return fmt.Errorf("assemble generated DAO entities: %w", err)
		}
	}
	return nil
}

func checkGenerated(ctx context.Context, root string, manifest Manifest, stdout io.Writer) error {
	tmp, err := os.MkdirTemp("", "roost-generated-check-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := copyProject(ctx, root, tmp); err != nil {
		return err
	}
	before, err := snapshotCheckedFiles(tmp, manifest)
	if err != nil {
		return err
	}
	// The staleness check compares content snapshots, so hash-short-circuited
	// writes and forced writes produce the same verdict; skip force here.
	if err := runGenerators(ctx, tmp, manifest, generatorsFor(manifest, false), GenerateOptions{Stdout: io.Discard}); err != nil {
		return inProjectPaths(err, tmp, root)
	}
	after, err := snapshotCheckedFiles(tmp, manifest)
	if err != nil {
		return err
	}
	changed := diffSnapshot(before, after)
	if len(changed) > 0 {
		return fmt.Errorf("generated files are stale: %s", strings.Join(changed, ", "))
	}
	fmt.Fprintln(stdout, "generated files are up to date")
	return nil
}

// copyProject copies the project's inputs into dst, stopping when ctx ends.
func copyProject(ctx context.Context, src, dst string) error {
	copied := false
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("copy project: %w", err)
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if entry.IsDir() {
			if skippedProjectDirectory(rel) {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := writeAtomic(filepath.Join(dst, rel), raw, 0o644); err != nil {
			return err
		}
		if !copied {
			copied = true
			reachStagePhase(ctx, "copy")
		}
		return nil
	})
}

// skippedProjectDirectory reports whether the directory at rel (slash
// separated, relative to the project root) is outside what generation reads
// and commits: VCS metadata, build output, roost's own staging trees, and
// what the running project writes into its own tree. copyProject,
// snapshotProjectInputs and planStagedProjectCommit's walk of the real project
// all use it, so the three agree on what the project is.
//
// `make dev-run` logs to .dev/ and DataEngine's default WAL
// directory is data/wal/<service>/<sid> (the generated config.<svc>.yaml
// leaves dataengine.wal.dir unset); while the
// project ran, every generate / sync failed with "project inputs changed".
// data/wal is matched by path: configs/data is generator output and must not
// be skipped by name.
func skippedProjectDirectory(rel string) bool {
	rel = filepath.ToSlash(rel)
	name := path.Base(rel)
	return name == ".git" || name == "bin" || name == "dist" || name == "log" ||
		name == ".testcache" || strings.HasPrefix(name, ".roost-") ||
		rel == ".dev" || rel == "data/wal"
}

// snapshotCheckedFiles 是 --check 比较的范围：生成物，加上服务配置文件。服务配置归应用维护，不算生成物，
// 但 DAO 声明装配会在普通生成里给它补缺失的段；不比较它，--check 会说最新，普通生成却还要改文件。
// 补段只加缺失的部分、不改用户已填的值，所以完整的工程在副本里生成后配置不变，不会误报。
func snapshotCheckedFiles(root string, manifest Manifest) (map[string][sha256.Size]byte, error) {
	out, err := snapshotGeneratedFor(root, manifest)
	if err != nil {
		return nil, err
	}
	configs, err := filepath.Glob(filepath.Join(root, "configs", "service", "*.yaml"))
	if err != nil {
		return nil, err
	}
	for _, path := range configs {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		out[filepath.ToSlash(rel)] = sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))
	}
	return out, nil
}

func snapshotGenerated(root string) (map[string][sha256.Size]byte, error) {
	return snapshotGeneratedFor(root, Manifest{})
}

// snapshotGeneratedFor 另外认领 manifest 声明的导出目录（client_export）里归生成器所有的文件：protoc 的 C# 与
// manifest.json 没有统一的生成头，靠路径认领。
func snapshotGeneratedFor(root string, manifest Manifest) (map[string][sha256.Size]byte, error) {
	out := map[string][sha256.Size]byte{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if !hasGeneratedHeader(path, raw) && !isGeneratedData(path) && !protocol.IsGeneratedArtifact(rel, raw) && !protocol.IsControllerScaffold(rel, bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))) && !manifest.ClientExport.owns(rel) {
			return nil
		}
		// Newlines are not content: a CRLF checkout of an LF-generated file is
		// current, not stale (the generator always writes LF).
		out[filepath.ToSlash(rel)] = sha256.Sum256(bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n")))
		return nil
	})
	return out, err
}

// isGeneratedData 认领不带生成头、按目录归生成器所有的输出。configs/table_template 的 CSV 表头由
// tablegen 按 schema 每次 -force 整份重写，策划的数据行写在 configs/table，所以模板目录归生成器；
// 不认领它，暂存提交就会丢掉模板，generate 却已打印了路径。
func isGeneratedData(path string) bool {
	p := filepath.ToSlash(path)
	return strings.Contains(p, "/configs/data/") && strings.HasSuffix(p, ".json") ||
		strings.HasSuffix(p, "/"+companionManifestPath) ||
		strings.Contains(p, "/configs/table_template/") && strings.HasSuffix(p, ".csv") ||
		strings.Contains(p, "/docs/generated/")
}

func diffSnapshot(before, after map[string][sha256.Size]byte) []string {
	seen := map[string]bool{}
	for p := range before {
		seen[p] = true
	}
	for p := range after {
		seen[p] = true
	}
	var out []string
	for p := range seen {
		if before[p] != after[p] {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

func gitChanged(root string) ([]string, error) {
	// porcelain paths are relative to the REPOSITORY root and
	// quoted when they hold a space, while generator prefixes are relative to
	// the PROJECT root. A project in a subdirectory therefore matched nothing
	// and `generate --changed` ran only the registry while reporting success.
	// -z gives raw, unquoted paths; --show-prefix is the project's place in
	// the repository; "-- ." keeps changes outside the project out.
	prefixCmd := exec.Command("git", "rev-parse", "--show-prefix")
	prefixCmd.Dir = root
	rawPrefix, err := prefixCmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git rev-parse --show-prefix: %w", err)
	}
	prefix := strings.TrimSpace(string(rawPrefix))

	cmd := exec.Command("git", "status", "--porcelain=v1", "-z", "--untracked-files=all", "--", ".")
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git status: %w", err)
	}
	var out []string
	add := func(repoPath string) {
		if path, inProject := strings.CutPrefix(repoPath, prefix); inProject {
			out = append(out, path)
		}
	}
	// Each entry is "XY <path>"; a rename or copy is followed by one more
	// field, its source path. Both sides count: moving a definition out of a
	// generator's input is a change that generator must see.
	fields := strings.Split(string(raw), "\x00")
	for i := 0; i < len(fields); i++ {
		entry := fields[i]
		if len(entry) < 4 {
			continue
		}
		add(entry[3:])
		if entry[0] == 'R' || entry[0] == 'C' {
			i++
			if i < len(fields) {
				add(fields[i])
			}
		}
	}
	return out, nil
}

func filterChanged(gens []generator, changed []string) []generator {
	var out []generator
	for _, gen := range gens {
		if gen.Always {
			out = append(out, gen)
			continue
		}
		matched := false
		for _, file := range changed {
			for _, prefix := range gen.Prefixes {
				if strings.HasPrefix(file, prefix) {
					matched = true
				}
			}
		}
		if matched {
			out = append(out, gen)
		}
	}
	return out
}

func dirHasNoDataFiles(path string) (bool, error) {
	entries, err := os.ReadDir(path)
	if os.IsNotExist(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			return false, nil
		}
	}
	return true, nil
}

var _ = errors.Join

// remoteRuntimeHosts 检查 remote=managed 实体有没有能写它的服务。Remote 托管实体经 Nest 写，写权限、fence 与远端提交
// 由 remote_entity Mod 提供；没有它的进程把这类写一律拒绝（entity.ErrNoRemoteRuntime）。实体由哪个服务写在静态上看不出
// （EntityAccess 对所有服务共享），所以：带 Nest 的服务全都没有 remote_entity 时返回 missing（确定写不了，generate 与
// doctor 拒绝）；只有部分缺时返回 partial（那些服务若也写这些实体会被拒，提示不拒绝）。工程里没有 remote=managed 实体或
// 没有带 Nest 的服务时都为空。
func remoteRuntimeHosts(root string, m Manifest) (missing, partial string, err error) {
	kinds, err := projectEntityKinds(root)
	if err != nil {
		return "", "", err
	}
	// 声明了归属服务（service=）的 kind 只由归属服务写，归属服务带 remote_entity 由 validateEntityOwners 检查；
	// 别的服务（例如只装 remote_mirror 的只读进程）没有 remote_entity 是预期形状，不再提示。
	owned, err := projectEntityOwners(root)
	if err != nil {
		return "", "", err
	}
	ownedNames := map[string]bool{}
	for _, item := range owned {
		ownedNames[item.Entity] = true
	}
	var managed []string
	for _, kind := range kinds {
		if kind.managed && !ownedNames[kind.name] {
			managed = append(managed, kind.name)
		}
	}
	if len(managed) == 0 {
		return "", "", nil
	}
	sort.Strings(managed)
	var withNest, without []string
	for _, service := range sortedServiceNames(m) {
		mods := serviceConfigMods(m, service)
		if !contains(mods, "nest") {
			continue
		}
		withNest = append(withNest, service)
		if !contains(mods, "remote_entity") {
			without = append(without, service)
		}
	}
	if len(without) == 0 {
		return "", "", nil
	}
	commands := make([]string, 0, len(without))
	for _, service := range without {
		commands = append(commands, "roost add mod remote_entity -service "+service)
	}
	entities := strings.Join(managed, ", ")
	if len(without) == len(withNest) {
		return fmt.Sprintf("entity %s is remote=managed, but no service running Nest has the remote_entity Mod (%s), so every write to it is refused at runtime "+
			"(remote entity: write capability disabled); run: %s", entities, strings.Join(without, ", "), strings.Join(commands, "; ")), "", nil
	}
	return "", fmt.Sprintf("entity %s is remote=managed; service(s) %s run Nest without the remote_entity Mod and refuse writes to it; "+
		"if they write these entities, run: %s", entities, strings.Join(without, ", "), strings.Join(commands, "; ")), nil
}
