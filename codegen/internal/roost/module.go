package roost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// runModule 是 `roost module <list|plan|add|verify>`。
func runModule(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	const usage = "usage: roost module <list|plan|add|verify> [module ...] [--json] [--service name] [--no-self-sync] [--root dir]"
	if len(args) == 0 {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("module "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", ".", "project directory")
	service := fs.String("service", "", "business service to install into (when several run Nest)")
	asJSON := fs.Bool("json", false, "machine-readable output")
	noSelfSync := fs.Bool("no-self-sync", false, "do not turn on access.player.self_sync for modules that ask for it (the project runs its own entitysync Manager)")
	names, flags := splitModuleArgs(args[1:])
	if err := fs.Parse(flags); err != nil {
		return err
	}
	names = append(names, fs.Args()...)
	switch args[0] {
	case "list":
		return listModules(*rootFlag, *asJSON, stdout)
	case "plan", "add":
		root, err := projectRoot(*rootFlag)
		if err != nil {
			return err
		}
		options := ModuleOptions{Service: *service, Stderr: stderr, SkipSelfSync: *noSelfSync}
		var plan ModulePlan
		if args[0] == "plan" {
			plan, err = PlanModules(root, names, options)
		} else {
			// 生成器的逐文件输出对这条命令是噪声：成功时只报模块层面的结果，失败时错误里带原因。
			plan, err = AddModules(ctx, root, names, options)
		}
		if err != nil {
			return err
		}
		if *asJSON {
			return writeJSON(stdout, plan)
		}
		printModulePlan(stdout, plan)
		return nil
	case "verify":
		root, err := projectRoot(*rootFlag)
		if err != nil {
			return err
		}
		report, err := VerifyModules(ctx, root, names, stderr)
		if *asJSON {
			if writeErr := writeJSON(stdout, report); writeErr != nil {
				return writeErr
			}
		} else {
			printModuleVerify(stdout, report)
		}
		return err
	default:
		return errors.New(usage)
	}
}

// splitModuleArgs 把模块名与旗标分开：flag 包遇到第一个非旗标参数就停，而模块名习惯写在前面。
func splitModuleArgs(args []string) (names, flags []string) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "-") {
			names = append(names, arg)
			continue
		}
		flags = append(flags, arg)
		name := strings.TrimLeft(arg, "-")
		if (name == "root" || name == "service") && i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return names, flags
}

func writeJSON(w io.Writer, value any) error {
	encoder := json.NewEncoder(w)
	encoder.SetIndent("", "  ")
	return encoder.Encode(value)
}

// moduleListing 是 `roost module list --json` 的一项。
type moduleListing struct {
	ModuleSpec
	// Installed 在工程目录里执行时给出：true 表示 roost.yaml 里有这个模块的记录。
	Installed bool `json:"installed"`
}

// listModules 列出内置模块；在工程目录里执行时标出已安装的。不在工程里也能用（agent 先看目录再建工程）。
func listModules(rootFlag string, asJSON bool, stdout io.Writer) error {
	catalog, err := loadModuleCatalog()
	if err != nil {
		return err
	}
	installed := map[string]InstalledModule{}
	if root, err := projectRoot(rootFlag); err == nil {
		if manifest, err := LoadManifest(root); err == nil {
			installed = manifest.Modules
		}
	}
	listings := make([]moduleListing, 0, len(catalog))
	for _, name := range sortedModuleNames(catalog) {
		_, has := installed[name]
		listings = append(listings, moduleListing{ModuleSpec: catalog[name], Installed: has})
	}
	if asJSON {
		return writeJSON(stdout, listings)
	}
	for _, listing := range listings {
		mark := " "
		if listing.Installed {
			mark = "*"
		}
		fmt.Fprintf(stdout, "%s %-14s %s\n", mark, listing.Name, listing.Summary)
		if len(listing.Requires) > 0 {
			fmt.Fprintf(stdout, "    requires: %s\n", strings.Join(listing.Requires, ", "))
		}
		if len(listing.State) > 0 {
			var fields []string
			for _, field := range listing.State {
				fields = append(fields, fmt.Sprintf("%sDao.%s (%s)", listing.Entity, field.Field, field.Dao))
			}
			fmt.Fprintf(stdout, "    state: %s\n", strings.Join(fields, ", "))
		}
		for _, dao := range moduleDAONames(listing.ModuleSpec) {
			fmt.Fprintf(stdout, "    dao: %s\n", dao)
		}
		if names := listing.withNames(); len(names) > 0 {
			fmt.Fprintf(stdout, "    with: %s (extra files when that module is installed too)\n", strings.Join(names, ", "))
		}
	}
	fmt.Fprintln(stdout, "\n* = installed in this project.  Preview: roost module plan <name>   Install: roost module add <name>")
	return nil
}

func printModulePlan(stdout io.Writer, plan ModulePlan) {
	verb := "will"
	if plan.Applied {
		verb = "did"
	}
	if plan.Service == "" {
		fmt.Fprintln(stdout, "service: none (this project hosts only framework services; the modules live on them)")
	} else {
		fmt.Fprintf(stdout, "service: %s\n", plan.Service)
	}
	for _, command := range plan.Prerequisites {
		fmt.Fprintf(stdout, "prerequisite (%s run): %s\n", verb, command)
	}
	declareVerb := "will declare"
	if plan.Applied {
		declareVerb = "declared"
	}
	for _, name := range plan.FrameworkServices {
		fmt.Fprintf(stdout, "framework service %s: %s (services.%s.framework: %s, added to services.%s.uses; its config, deployment and collaborators come with the install)\n", name, declareVerb, name, name, plan.Service)
	}
	for _, item := range plan.Modules {
		switch item.Status {
		case moduleStatusInstalled:
			fmt.Fprintf(stdout, "module %s: already installed, nothing to do\n", item.Name)
			continue
		case moduleStatusInstalledOther:
			fmt.Fprintf(stdout, "module %s: already installed from another version of the module; the installer leaves installed modules alone\n", item.Name)
			continue
		}
		if plan.Applied {
			fmt.Fprintf(stdout, "module %s: installed\n", item.Name)
		} else {
			fmt.Fprintf(stdout, "module %s: will install\n", item.Name)
		}
		if item.Runtime != nil && item.Runtime.Framework != "" {
			fmt.Fprintf(stdout, "  runtime:   %s.%s in the process of the hosted %s service (after its Mods start, before service Init; stopped in reverse)\n", item.Runtime.Package, item.Runtime.Start, item.Runtime.Framework)
		} else if item.Runtime != nil {
			fmt.Fprintf(stdout, "  runtime:   %s.%s (before service Init; stop after service Shutdown)\n", item.Runtime.Package, item.Runtime.Start)
		}
		if item.Config != nil {
			fmt.Fprintf(stdout, "  config:    %s.%s declares %s (checked by --check-config and roost config check, loaded once at start; keys with an example are written to the service's configs)\n", item.Config.Package, item.Config.Type, strings.Join(item.ConfigKeys, ", "))
		}
		for _, manager := range item.Managers {
			fmt.Fprintf(stdout, "  manager:   %s() in %s (started and stopped by the manager mod)\n", manager, gameManagersPath)
		}
		for _, host := range slices.Sorted(maps.Keys(item.Services)) {
			for _, manager := range item.Services[host].Managers {
				fmt.Fprintf(stdout, "  manager:   gamemanagers.%s() in internal/service/%s/managers.go (service %s; started and stopped by its manager mod)\n", manager, host, host)
			}
		}
		for _, state := range item.State {
			fmt.Fprintf(stdout, "  state:     %s\n", state)
		}
		for _, dao := range item.DAOs {
			fmt.Fprintf(stdout, "  dao:       %s\n", dao)
		}
		if item.Component != "" {
			fmt.Fprintf(stdout, "  component: %s\n", item.Component)
		}
		if item.Timer != nil {
			action := "reuse"
			if item.Timer.Create {
				action = "create"
			}
			fmt.Fprintf(stdout, "  timer:     %s %s.%s (component id %d)\n", action, item.Timer.Entity, item.Timer.Spec.Component, item.Timer.Spec.ID)
		}
		for _, kind := range moduleIDKinds {
			names := make([]string, 0, len(item.IDs[kind]))
			for name := range item.IDs[kind] {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				fmt.Fprintf(stdout, "  id:        %s %s = %d\n", kind, name, item.IDs[kind][name])
			}
		}
		for _, file := range item.Files {
			if contains(item.Replaces, file) {
				fmt.Fprintf(stdout, "  file:      %s (replaces the untouched generated stub)\n", file)
				continue
			}
			fmt.Fprintf(stdout, "  file:      %s\n", file)
		}
		// 安装后提示：安装器不代办、要工程自己做的事（清单的 next）。plan 与 add 都列出，add 之后它们仍然没做。
		for _, hint := range item.Next {
			fmt.Fprintf(stdout, "  todo:      %s\n", hint)
		}
	}
	for _, glue := range plan.Glue {
		if plan.Applied {
			fmt.Fprintf(stdout, "glue %s with %s: written (%s)\n", glue.Module, glue.With, glue.Summary)
		} else {
			fmt.Fprintf(stdout, "glue %s with %s: will write (%s)\n", glue.Module, glue.With, glue.Summary)
		}
		for _, file := range glue.Files {
			fmt.Fprintf(stdout, "  file:      %s\n", file)
		}
	}
	for _, note := range plan.GlueNotes {
		fmt.Fprintf(stdout, "note: %s\n", note)
	}
	if plan.Applied {
		fmt.Fprintln(stdout, "next: roost module verify")
	}
}

// ModuleVerifyReport 是 `roost module verify` 的结果。
type ModuleVerifyReport struct {
	Modules []ModuleVerifyResult `json:"modules"`
	// Checks 是工程级检查：build、vet、id check、generate --check。
	Checks []ModuleCheck `json:"checks"`
	OK     bool          `json:"ok"`
}

// ModuleVerifyResult 是一个模块自带场景的结果。
type ModuleVerifyResult struct {
	Name    string `json:"name"`
	Want    int    `json:"want"`
	Passed  int    `json:"passed"`
	Skipped int    `json:"skipped"`
	OK      bool   `json:"ok"`
	Detail  string `json:"detail,omitempty"`
}

// ModuleCheck 是一条工程级检查。
type ModuleCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// 模块的 verify.pass 是场景数：一个顶层测试是一个场景，t.Run 的子测试是同一场景的几种情形、不另算；
// 跳过在任何一层都算（零跳过的要求覆盖子测试）。go test -v 的顶层结果行从第一列开始，子测试逐层缩进。
var (
	modulePassLine = regexp.MustCompile(`(?m)^--- PASS: `)
	moduleSkipLine = regexp.MustCompile(`(?m)^\s*--- SKIP: `)
)

// countModuleScenarios 数 go test -v 输出里通过的顶层场景与任意一层的跳过。
func countModuleScenarios(output []byte) (passed, skipped int) {
	return len(modulePassLine.FindAllIndex(output, -1)), len(moduleSkipLine.FindAllIndex(output, -1))
}

// VerifyModules 跑已装模块（names 为空 = 全部）自带的场景，要求通过数恰好等于清单里的数、零跳过，
// 再跑工程级检查。通过数与跳过数都核对：-run 写错或用例被跳过时 go test 照样报 ok。
// 有任何一项不通过时返回错误，报告里逐项写明。
//
// 只运行、只统计模块装进工程的那些测试文件里的用例：用例名从 roost.yaml 记下的
// 模块文件（联动是 with.<另一个模块> 记下的文件）里读出，再与清单的 run 取交集，拼成精确的 -run '^(A|B|…)$'。
// 工程自己的测试即使与模块场景同前缀（回合 PvP 的 TestTurnPVPRealTimerRecovery 之于 ^TestTurn）也不会被运行或计数。
func VerifyModules(ctx context.Context, root string, names []string, stderr io.Writer) (ModuleVerifyReport, error) {
	catalog, err := loadModuleCatalog()
	if err != nil {
		return ModuleVerifyReport{}, err
	}
	manifest, err := LoadManifest(root)
	if err != nil {
		return ModuleVerifyReport{}, err
	}
	if len(names) == 0 {
		for name := range manifest.Modules {
			names = append(names, name)
		}
		sort.Strings(names)
	}
	if len(names) == 0 {
		return ModuleVerifyReport{}, errors.New("no module is installed in this project; run: roost module add <name>")
	}
	report := ModuleVerifyReport{OK: true, Modules: []ModuleVerifyResult{}, Checks: []ModuleCheck{}}
	for _, name := range names {
		name = toSnake(name)
		spec, known := catalog[name]
		installed, isInstalled := manifest.Modules[name]
		if !isInstalled || !known {
			return ModuleVerifyReport{}, fmt.Errorf("module %q is not installed in this project", name)
		}
		sameVersion := installed.Digest == spec.Digest
		currentVerify := spec.Verify
		scenarios := []moduleScenario{}
		if scenario, ok := installedScenario(name, installed.Verify, sameVersion, &currentVerify, installed.Files); ok {
			scenarios = append(scenarios, scenario)
		}
		// 联动跟在所属模块后面，名字是 <模块>+<另一个模块>。应有哪些联动按模块目录推导，不按 roost.yaml 已登记的：
		// 两个模块和联动另外要求的模块都装着，这一对就该接过。登记连同文件一起丢了（合并时漏带）时，
		// 只看登记会让整组用例从报告里消失、verify 照样通过，玩法却在运行时缺了这段逻辑。
		// 点名这一对再执行一次 roost module add 可以补回（见 planModuleGlue）。
		//
		// 只对当前目录这一版装的模块这样要求。工程可以选择不升级已装模块：别的版本装的模块当初可能
		// 还没有这组联动，缺了只提示、不算失败；它们要这组联动得先升级模块。
		for _, other := range spec.withNames() {
			with := spec.With[other]
			needed := append([]string{name, other}, with.Requires...)
			if !modulesInstalled(manifest, needed) {
				continue // 前置还没装齐：这组联动本来就不该有。
			}
			files, recorded := installed.With[other]
			problem := ""
			if !recorded {
				problem = fmt.Sprintf("glue %s+%s is not installed: %s are installed but roost.yaml has no modules.%s.with.%s record", name, other, strings.Join(needed, ", "), name, other)
			} else if missing := missingProjectFiles(root, files); len(missing) > 0 {
				problem = fmt.Sprintf("glue %s+%s files recorded in roost.yaml are missing: %s", name, other, strings.Join(missing, ", "))
			}
			if problem == "" {
				if scenario, ok := installedScenario(name+"+"+other, recordedWithVerify(installed, other), sameVersion, with.Verify, files); ok {
					scenarios = append(scenarios, scenario)
				}
				continue
			}
			if older := modulesFromOtherVersion(manifest, catalog, needed); len(older) > 0 {
				if stderr != nil {
					fmt.Fprintf(stderr, "note: %s; not a failure because %s was installed from another version of the module catalog\n", problem, strings.Join(older, ", "))
				}
				continue
			}
			report.OK = false
			report.Modules = append(report.Modules, ModuleVerifyResult{Name: name + "+" + other, Want: moduleVerifyWant(with.Verify),
				Detail: fmt.Sprintf("%s; run: roost module add %s %s", problem, name, other)})
		}
		// 当前目录已经没有、但工程里装着的联动（别的版本写进来的）：照它记下的口径验。
		for _, other := range slices.Sorted(maps.Keys(installed.With)) {
			if _, current := spec.With[other]; current {
				continue
			}
			if scenario, ok := installedScenario(name+"+"+other, recordedWithVerify(installed, other), false, nil, installed.With[other]); ok {
				scenarios = append(scenarios, scenario)
			}
		}
		for _, scenario := range scenarios {
			if !scenario.countChecked && stderr != nil {
				fmt.Fprintf(stderr, "note: %s was installed from another version without a recorded verify; running all tests in its installed test files without checking the scenario count\n", scenario.name)
			}
			result := ModuleVerifyResult{Name: scenario.name, Want: scenario.verify.Pass}
			tests, err := moduleScenarioTests(root, scenario.files, scenario.verify.Run)
			if err == nil && len(tests) == 0 {
				err = fmt.Errorf("no test matching %s in the module's installed test files", scenario.verify.Run)
			}
			if err != nil {
				result.Detail = err.Error()
				report.OK = false
				report.Modules = append(report.Modules, result)
				continue
			}
			args := append([]string{"test", "-mod=mod", "-race", "-count=1", "-v", "-run", moduleExactRun(tests)}, scenario.verify.Packages...)
			output, runErr := runModuleTool(ctx, root, "go", args...)
			result.Passed, result.Skipped = countModuleScenarios(output)
			if !scenario.countChecked {
				result.Want = result.Passed
			}
			result.OK = runErr == nil && result.Passed == result.Want && result.Passed > 0 && result.Skipped == 0
			if !result.OK {
				report.OK = false
				result.Detail = tailLines(output, 30)
			}
			report.Modules = append(report.Modules, result)
		}
	}
	checks := []struct {
		name string
		run  func() ([]byte, error)
	}{
		{"go build ./...", func() ([]byte, error) { return runModuleTool(ctx, root, "go", "build", "-mod=mod", "./...") }},
		{"go vet ./...", func() ([]byte, error) { return runModuleTool(ctx, root, "go", "vet", "-mod=mod", "./...") }},
		{"roost id check", func() ([]byte, error) { return nil, checkIDsAndWiring(root, manifest) }},
		{"roost generate --check", func() ([]byte, error) {
			var out bytes.Buffer
			return out.Bytes(), generate(ctx, root, GenerateOptions{Check: true, Stdout: &out})
		}},
	}
	for _, check := range checks {
		output, runErr := check.run()
		item := ModuleCheck{Name: check.name, OK: runErr == nil}
		if runErr != nil {
			report.OK = false
			item.Detail = strings.TrimSpace(tailLines(output, 30) + "\n" + runErr.Error())
		}
		report.Checks = append(report.Checks, item)
	}
	_ = stderr
	if !report.OK {
		return report, errors.New("module verification failed")
	}
	return report, nil
}

// moduleScenario 是 verify 的一项：模块自己的场景，或一组联动的场景。files 是它装进工程的文件（roost.yaml 的记录）。
// countChecked 为 false 时不核对场景数，只要求通过且零跳过（见 installedScenario）。
type moduleScenario struct {
	name         string
	verify       ModuleVerify
	files        []string
	countChecked bool
}

// installedScenario 选一项按哪份口径核对：
//   - 装的时候记下的口径（roost.yaml 的 verify / with_verify），工程没升级模块也按它当初那一版验；
//   - 没记口径、但版本与当前目录一致时，用目录的口径（current 为 nil 表示这组联动不带场景）；
//   - 都没有（早于记录口径的版本装的、版本又不同）时，只知道装进工程的测试文件：跑其中全部顶层测试，
//     包取这些测试文件所在目录，要求通过且零跳过，不核对条数——旧版本的条数已经无从得知。
//
// 装进工程的文件里没有测试文件时返回 false。
func installedScenario(name string, recorded *ModuleVerify, sameVersion bool, current *ModuleVerify, files []string) (moduleScenario, bool) {
	switch {
	case recorded != nil:
		return moduleScenario{name: name, verify: *recorded, files: files, countChecked: true}, true
	case sameVersion:
		if current == nil {
			return moduleScenario{}, false
		}
		return moduleScenario{name: name, verify: *current, files: files, countChecked: true}, true
	}
	var packages []string
	seen := map[string]bool{}
	for _, rel := range files {
		if !strings.HasSuffix(rel, "_test.go") {
			continue
		}
		pkg := "./" + path.Dir(rel)
		if !seen[pkg] {
			seen[pkg] = true
			packages = append(packages, pkg)
		}
	}
	if len(packages) == 0 {
		return moduleScenario{}, false
	}
	sort.Strings(packages)
	return moduleScenario{name: name, verify: ModuleVerify{Packages: packages, Run: "^Test"}, files: files}, true
}

// recordedWithVerify 是写联动时记下的联动口径，没记过时为 nil。
func recordedWithVerify(installed InstalledModule, other string) *ModuleVerify {
	verify, ok := installed.WithVerify[other]
	if !ok {
		return nil
	}
	return &verify
}

// modulesInstalled 报告 names 是否都已登记在 roost.yaml 的 modules 下。
func modulesInstalled(manifest Manifest, names []string) bool {
	for _, name := range names {
		if _, ok := manifest.Modules[name]; !ok {
			return false
		}
	}
	return true
}

// modulesFromOtherVersion 返回 names 里不是按当前模块目录这一版装的模块（roost.yaml 记的 digest 不同）。
func modulesFromOtherVersion(manifest Manifest, catalog map[string]ModuleSpec, names []string) []string {
	var older []string
	for _, name := range names {
		if manifest.Modules[name].Digest != catalog[name].Digest {
			older = append(older, name)
		}
	}
	return older
}

// moduleVerifyWant 是联动应有的场景数；没带场景的联动只核对登记与文件，记 0。
func moduleVerifyWant(verify *ModuleVerify) int {
	if verify == nil {
		return 0
	}
	return verify.Pass
}

// missingProjectFiles 返回 files（工程内斜杠路径）里不在磁盘上的那些。
func missingProjectFiles(root string, files []string) []string {
	var missing []string
	for _, rel := range files {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); os.IsNotExist(err) {
			missing = append(missing, rel)
		}
	}
	return missing
}

// moduleScenarioTests 读出 files 里的测试文件（_test.go，按当前 GOOS / GOARCH 与构建约束会编译的那些；
// 带 integration 一类标签的真实依赖用例不在其中）中名字匹配 run 的顶层测试函数，按名字排序。
// 文件不在工程里（被删了）是错误：模块场景少了，条数也就对不上。
func moduleScenarioTests(root string, files []string, run string) ([]string, error) {
	pattern, err := regexp.Compile(run)
	if err != nil {
		return nil, fmt.Errorf("verify.run %q: %w", run, err)
	}
	seen := map[string]bool{}
	for _, rel := range files {
		if !strings.HasSuffix(rel, "_test.go") {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(rel))
		match, err := build.Default.MatchFile(filepath.Dir(path), filepath.Base(path))
		if err != nil {
			return nil, fmt.Errorf("module test file %s: %w", rel, err)
		}
		if !match {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("module test file %s: %w", rel, err)
		}
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && isGoTestFunc(fn) && pattern.MatchString(fn.Name.Name) {
				seen[fn.Name.Name] = true
			}
		}
	}
	return slices.Sorted(maps.Keys(seen)), nil
}

// isGoTestFunc 与 go test 认测试函数的规则相同：顶层函数 TestXxx(t *testing.T)，Test 之后不是小写字母。
func isGoTestFunc(fn *ast.FuncDecl) bool {
	name := fn.Name.Name
	if fn.Recv != nil || !strings.HasPrefix(name, "Test") || fn.Type.Params == nil || len(fn.Type.Params.List) != 1 {
		return false
	}
	if rest := name[len("Test"):]; rest != "" && rest[0] >= 'a' && rest[0] <= 'z' {
		return false
	}
	param := fn.Type.Params.List[0]
	star, ok := param.Type.(*ast.StarExpr)
	if !ok || len(param.Names) > 1 {
		return false
	}
	selector, ok := star.X.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "T"
}

// moduleExactRun 把用例名拼成只匹配这些名字的 -run：^(A|B|…)$。
func moduleExactRun(tests []string) string {
	quoted := make([]string, len(tests))
	for i, test := range tests {
		quoted[i] = regexp.QuoteMeta(test)
	}
	return "^(" + strings.Join(quoted, "|") + ")$"
}

// runModuleTool 在工程根目录里执行一条工具命令；GOWORK=off 让结果不受外层 go.work 影响。
func runModuleTool(ctx context.Context, root, name string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, name, args...)
	command.Dir = root
	command.Env = append(os.Environ(), "GOWORK=off")
	return command.CombinedOutput()
}

func tailLines(output []byte, count int) string {
	lines := strings.Split(strings.TrimRight(string(output), "\n"), "\n")
	if len(lines) > count {
		lines = lines[len(lines)-count:]
	}
	return strings.Join(lines, "\n")
}

func printModuleVerify(stdout io.Writer, report ModuleVerifyReport) {
	for _, result := range report.Modules {
		status := "ok"
		if !result.OK {
			status = "FAIL"
		}
		fmt.Fprintf(stdout, "%-4s module %s: %d passed (want %d), %d skipped\n", status, result.Name, result.Passed, result.Want, result.Skipped)
		if result.Detail != "" {
			fmt.Fprintln(stdout, result.Detail)
		}
	}
	for _, check := range report.Checks {
		status := "ok"
		if !check.OK {
			status = "FAIL"
		}
		fmt.Fprintf(stdout, "%-4s %s\n", status, check.Name)
		if check.Detail != "" {
			fmt.Fprintln(stdout, check.Detail)
		}
	}
}
