package roost

import (
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// `roost id entity`：完整 EntityID 与（唯一号、kind、category、remote）之间的双向换算。
// DAO 文档的 _id、日志里的 entity= 都是完整 EntityID，运维手里的是玩家 ID，
// 两边对不上时用它换算。
//
// 位布局是 framework/entity/idgen.go 的副本（生成器不 import 运行时，见根包 TestCoreDependencyBoundary），
// TestRoostIDEntityLayoutMatchesTheFramework 读那份源码的常量比对：
//
//	[sign(1)=0][remote(1)][unique(52)][kind(8)][category(2)]
//
// category 只存低两位（取值 & 3）：框架按 kind 注册的分类为准，ID 里的两位只是本进程不认识该 kind 时的兜底，
// 所以解码只能给出这两位，声明的分类要看工程里该 kind 的 //roost:entity 标记。
const (
	entityIDCategoryBits = 2
	entityIDKindBits     = 8
	entityIDRemoteBits   = 1
	entityIDUniqueBits   = 52

	entityIDKindShift   = entityIDCategoryBits
	entityIDUniqueShift = entityIDCategoryBits + entityIDKindBits
	entityIDRemoteShift = entityIDUniqueShift + entityIDUniqueBits

	entityIDCategoryMask = uint64(1)<<entityIDCategoryBits - 1
	entityIDKindMask     = uint64(1)<<entityIDKindBits - 1
	entityIDUniqueMask   = uint64(1)<<entityIDUniqueBits - 1
)

// frameworkCategories 是 framework/entity/category_order.go 推荐分类常量的取值，用于把 //roost:entity
// 标记里的 category= 换成数字。实体包自己声明的分类常量按常量求值读（见 markerCategory）。
var frameworkCategories = map[string]int64{
	"EntityCategoryRemote":       1,
	"EntityCategoryWorld":        2,
	"EntityCategoryPlayerScoped": 3,
	"EntityCategoryPlayer":       4,
	"EntityCategoryOther":        5,
}

type entityIDParts struct {
	unique   int64
	kind     int64
	category int64 // 编码时是声明的分类；解码时只有低两位
	remote   bool
}

func encodeEntityID(parts entityIDParts) (int64, error) {
	switch {
	case parts.unique <= 0 || uint64(parts.unique) > entityIDUniqueMask:
		return 0, fmt.Errorf("unique id %d outside 1..%d", parts.unique, entityIDUniqueMask)
	case parts.kind <= 0 || uint64(parts.kind) > entityIDKindMask:
		return 0, fmt.Errorf("kind %d outside 1..%d", parts.kind, entityIDKindMask)
	case parts.category <= 0 || parts.category > 255:
		return 0, fmt.Errorf("category %d outside 1..255", parts.category)
	}
	id := uint64(parts.unique)<<entityIDUniqueShift | uint64(parts.kind)<<entityIDKindShift | uint64(parts.category)&entityIDCategoryMask
	if parts.remote {
		id |= 1 << entityIDRemoteShift
	}
	return int64(id), nil
}

func decodeEntityID(id int64) (entityIDParts, error) {
	if id <= 0 {
		return entityIDParts{}, fmt.Errorf("entity id %d is not a positive EntityID", id)
	}
	v := uint64(id)
	parts := entityIDParts{
		unique:   int64(v >> entityIDUniqueShift & entityIDUniqueMask),
		kind:     int64(v >> entityIDKindShift & entityIDKindMask),
		category: int64(v & entityIDCategoryMask),
		remote:   v>>entityIDRemoteShift&1 == 1,
	}
	if parts.unique == 0 || parts.kind == 0 {
		return parts, fmt.Errorf("entity id %d has unique=%d kind=%d; a full EntityID has both non-zero (is this a raw player id? encode it with --unique)", id, parts.unique, parts.kind)
	}
	return parts, nil
}

// projectEntityKind 是工程里一个 //roost:entity 标记：类型名、占的 kind 与 category 表达式。
// kinds 与 roost id check、伴生分号看到的是同一份（entityMarkerKinds）：运行时注册的是 entityKind= 常量的值，
// 它在各构建目标上可以不同，也可能读不出，所以这里是带依据的一组号，不是标记上的 id=。
type projectEntityKind struct {
	name     string
	file     string // 标记所在文件，相对工程根
	kinds    []IDUse
	category string
	// categoryRead 是 category 表达式在各构建目标上的取值；标记上没写 category= 或读不出时没有确定的值。
	categoryRead constReading
	managed      bool // remote=managed：kind 由 Remote 托管，EntityID 带 Remote 位
}

// declaredCategory 给出这个标记声明的分类（锁档的完整取值，写进 EntityID 的是它的低两位）。
// 分类要在每个构建目标上都是同一个数：标记上没写 category=、写的是别的包的常量、
// 或各目标取值不同，都返回说明原因的错误。
func (k projectEntityKind) declaredCategory() (int64, error) {
	if k.category == "" {
		return 0, fmt.Errorf("entity %s (%s) has no category= on its //roost:entity marker, so the category bits of its EntityIDs cannot be recorded (a category registered by hand is not visible here). Write category=<constant> on the marker, e.g. category=entity.EntityCategoryOther",
			k.name, k.file)
	}
	if value, ok := k.categoryRead.exact(); ok && value > 0 && value < 255 {
		return value, nil
	}
	if len(k.categoryRead.Values) > 1 || (len(k.categoryRead.Values) == 1 && len(k.categoryRead.Unread) > 0) {
		var described []string
		for _, value := range k.categoryRead.Values {
			described = append(described, fmt.Sprintf("%d on %s", value.Value, listTargets(value.Targets)))
		}
		if len(k.categoryRead.Unread) > 0 {
			described = append(described, "not readable on "+listTargets(k.categoryRead.Unread))
		}
		return 0, fmt.Errorf("entity %s (%s): category=%s is not the same number on every build target (%s). The category is part of every EntityID and all targets share the stored data; declare one category for all of them",
			k.name, k.file, k.category, strings.Join(described, "; "))
	}
	if value, ok := k.categoryRead.exact(); ok {
		return 0, fmt.Errorf("entity %s (%s): category=%s is %d, which is not a category a kind can be registered in (1..254)", k.name, k.file, k.category, value)
	}
	return 0, fmt.Errorf("entity %s (%s): the value of category=%s cannot be read here, so the category bits of its EntityIDs cannot be recorded. Use a framework category (entity.EntityCategoryWorld, ...) or an exported integer constant declared in the entity's own package; a constant from another package is not loaded",
		k.name, k.file, k.category)
}

// identityBits 给出这个标记决定的 EntityID 位：分类的低两位，以及 Remote 位（remote=managed）。
func (k projectEntityKind) identityBits() (categoryBits int64, remote bool, err error) {
	category, err := k.declaredCategory()
	if err != nil {
		return 0, false, err
	}
	return int64(uint64(category) & entityIDCategoryMask), k.managed, nil
}

// markerCategory 读一个标记上 category= 表达式的取值。表达式是导出的标识符，可带包名（entity 生成器这样校验）：
// 带包名且那个包是 roost-core 的 framework/entity 时查框架的分类常量；不带包名时是实体包自己的常量，
// 按构建目标求值。别的包的常量不加载，读不出。
func markerCategory(expression string, source []byte, consts func() map[string]constReading) constReading {
	qualifier, name, qualified := strings.Cut(expression, ".")
	if !qualified {
		return consts()[expression]
	}
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.ImportsOnly)
	if err != nil {
		return constReading{}
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != coreEntityImport {
			continue
		}
		local := importedPackageName(path)
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if value, ok := frameworkCategories[name]; ok && local == qualifier {
			return constReading{Values: []constValue{{Value: value}}}
		}
	}
	return constReading{}
}

// registeredKind 给出运行时在每个构建目标上都会注册的那个 kind。各目标不同、或有目标读不出时没有这样的数，
// 返回说明各是多少的错误，让调用方用 --kind 指明，不替人挑一个。
func (k projectEntityKind) registeredKind() (int64, error) {
	var described []string
	exact, found := int64(0), 0
	for _, use := range k.kinds {
		switch use.Evidence {
		case EvidenceExact:
			exact = use.ID
			found++
			described = append(described, strconv.FormatInt(use.ID, 10))
		case EvidencePerTarget:
			described = append(described, fmt.Sprintf("%d on %s", use.ID, listTargets(use.Targets)))
		default:
			if len(use.Targets) > 0 {
				described = append(described, fmt.Sprintf("%d on %s (not readable on every build target)", use.ID, listTargets(use.Targets)))
			} else {
				described = append(described, fmt.Sprintf("%d from id= on the marker (its kind constant could not be read as that value)", use.ID))
			}
		}
	}
	if found == 1 {
		return exact, nil
	}
	if len(described) == 0 {
		return 0, fmt.Errorf("the kind of entity %s cannot be read from its marker; pass --kind <n> --category <n>", k.name)
	}
	return 0, fmt.Errorf("entity %s does not have one kind on every build target: %s; pass --kind <n> --category <n> for the build you mean", k.name, strings.Join(described, "; "))
}

var entityMarkerPattern = regexp.MustCompile(`//roost:entity\b([^\n]*)\n(?:\s*//[^\n]*\n)*\s*type\s+([A-Za-z_][A-Za-z0-9_]*)`)
var markerParamPattern = regexp.MustCompile(`\b(category|remote)=([^\s]+)`)

// projectEntityKinds 扫描 game 下全部非测试 Go 文件的 //roost:entity 标记，范围与 entity 生成器处理的一致：
// 它给哪个标记生成注册，哪个标记的身份就要登记。只看 game/entities/<包> 的话，写在别处的实体照样注册，
// 却不受登记约束，可以拿到别的类型留下的号。
func projectEntityKinds(root string) ([]projectEntityKind, error) {
	var paths []string
	gameDir := filepath.Join(root, "game")
	err := filepath.WalkDir(gameDir, func(path string, entry os.DirEntry, walkErr error) error {
		switch {
		case walkErr != nil:
			if os.IsNotExist(walkErr) && path == gameDir {
				return filepath.SkipAll
			}
			return walkErr
		case entry.IsDir():
			if name := entry.Name(); path != gameDir && (name == "testdata" || name == "vendor") {
				return filepath.SkipDir
			}
		case strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go"):
			paths = append(paths, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var kinds []projectEntityKind
	constsByDir := map[string]map[string]constReading{}
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		for _, match := range entityMarkerPattern.FindAllSubmatch(raw, -1) {
			kind := projectEntityKind{name: string(match[2]), file: filepath.ToSlash(path)}
			if rel, err := filepath.Rel(root, path); err == nil {
				kind.file = filepath.ToSlash(rel)
			}
			for _, param := range markerParamPattern.FindAllSubmatch(match[1], -1) {
				switch string(param[1]) {
				case "category":
					kind.category = string(param[2])
				case "remote":
					kind.managed = string(param[2]) == "managed"
				}
			}
			consts := func() map[string]constReading {
				dir := filepath.Dir(path)
				consts, ok := constsByDir[dir]
				if !ok {
					consts = integerConsts(dir)
					constsByDir[dir] = consts
				}
				return consts
			}
			kind.kinds = entityMarkerKinds(append([]byte("//roost:entity"), match[1]...), consts)
			if kind.category != "" {
				kind.categoryRead = markerCategory(kind.category, raw, consts)
			}
			kinds = append(kinds, kind)
		}
	}
	return kinds, nil
}

// runIDEntity 实现 `roost id entity`：
//
//	roost id entity <entity-id>                                     解码
//	roost id entity --unique <id> --entity <Name>                   按工程里的 //roost:entity 编码
//	roost id entity --unique <id> --kind <n> --category <n> [--remote]  按数字编码
//
// 只有 --entity 与解码时的 kind 注释需要工程（roost.yaml 所在目录）；按数字换算在任何目录都能用。
func runIDEntity(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("id entity", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", ".", "project directory (for --entity and kind names)")
	unique := fs.Int64("unique", 0, "unique id (the player id) to encode")
	entityName := fs.String("entity", "", "Entity type whose //roost:entity kind and category to encode with")
	kind := fs.Int64("kind", 0, "EntityKind number to encode with")
	category := fs.Int64("category", 0, "EntityCategory number to encode with")
	remote := fs.Bool("remote", false, "set the Remote bit (kind registered remote=managed)")
	var positional []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	kinds := func() []projectEntityKind {
		root, err := projectRoot(*rootFlag)
		if err != nil {
			return nil
		}
		found, _ := projectEntityKinds(root)
		return found
	}
	if len(positional) > 0 {
		if len(positional) != 1 || *unique != 0 || *entityName != "" || *kind != 0 || *category != 0 || *remote {
			return errors.New("usage: roost id entity <entity-id>  |  roost id entity --unique <id> (--entity <Name> | --kind <n> --category <n> [--remote])")
		}
		id, err := strconv.ParseInt(positional[0], 10, 64)
		if err != nil {
			return fmt.Errorf("entity id %q is not an integer", positional[0])
		}
		parts, err := decodeEntityID(id)
		if err != nil {
			return err
		}
		kindLabel := strconv.FormatInt(parts.kind, 10)
		declared := ""
		for _, known := range kinds() {
			for _, use := range known.kinds {
				if use.ID != parts.kind {
					continue
				}
				kindLabel += " (" + known.name
				if use.Evidence != EvidenceExact && len(use.Targets) > 0 {
					kindLabel += " on " + listTargets(use.Targets)
				}
				kindLabel += ")"
				if known.category != "" {
					declared = known.category
				}
				break
			}
		}
		fmt.Fprintf(stdout, "entity_id: %d\nunique_id: %d\nkind: %s\ncategory_bits: %d", id, parts.unique, kindLabel, parts.category)
		if declared != "" {
			fmt.Fprintf(stdout, " (declared %s)", declared)
		}
		fmt.Fprintf(stdout, "\nremote: %t\n", parts.remote)
		return nil
	}
	if *unique == 0 {
		return errors.New("usage: roost id entity <entity-id>  |  roost id entity --unique <id> (--entity <Name> | --kind <n> --category <n> [--remote])")
	}
	parts := entityIDParts{unique: *unique, kind: *kind, category: *category, remote: *remote}
	if *entityName != "" {
		if *kind != 0 || *category != 0 {
			return errors.New("--entity takes kind and category from the project; drop --kind / --category")
		}
		root, err := projectRoot(*rootFlag)
		if err != nil {
			return fmt.Errorf("--entity needs the project: %w", err)
		}
		found, err := projectEntityKinds(root)
		if err != nil {
			return err
		}
		matched := false
		for _, known := range found {
			if known.name != toPascal(*entityName) {
				continue
			}
			registered, err := known.registeredKind()
			if err != nil {
				return err
			}
			value, err := known.declaredCategory()
			if err != nil {
				return fmt.Errorf("%w; or pass --kind %d --category <n>", err, registered)
			}
			parts.kind, parts.category, matched = registered, value, true
			// Remote 位随 kind 的 Remote 能力（标记 remote=managed）；只在本进程以外注册 Remote 能力的 kind 用 --remote。
			parts.remote = parts.remote || known.managed
		}
		if !matched {
			return fmt.Errorf("entity %s has no //roost:entity marker under game", toPascal(*entityName))
		}
	}
	id, err := encodeEntityID(parts)
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "entity_id: %d\nunique_id: %d\nkind: %d\ncategory: %d (stored bits %d)\nremote: %t\n",
		id, parts.unique, parts.kind, parts.category, uint64(parts.category)&entityIDCategoryMask, parts.remote)
	return nil
}
