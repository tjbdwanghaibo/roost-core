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
// 标记里的 category= 换成数字。自己定的分类在标记上直接写数字（见 markerCategory）。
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
	case parts.category <= 0 || parts.category > 254:
		return 0, fmt.Errorf("category %d outside 1..254", parts.category)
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

// projectEntityKind 是工程里一个 //roost:entity 标记：类型名、标记上的 Kind（id=）、分类和托管方式。
type projectEntityKind struct {
	name string
	file string // 标记所在文件，相对工程根
	// kind 是标记上的 id=，实体的 Kind 只写在这一处；hasKind 为 false 表示标记上没写。
	kind     int64
	hasKind  bool
	category string // 标记上 category= 的写法
	// categoryValue 是 category= 的取值，0 表示没写或这里认不出（见 markerCategory）。
	categoryValue int64
	managed       bool // remote=managed：kind 由 Remote 托管，EntityID 带 Remote 位
}

// declaredCategory 给出这个标记声明的分类（锁档的完整取值，写进 EntityID 的是它的低两位）。
// 标记上没写 category=，或者写的不是框架的分类常量也不是数字，都返回说明原因的错误。
func (k projectEntityKind) declaredCategory() (int64, error) {
	if k.category == "" {
		return 0, fmt.Errorf("entity %s (%s) has no category= on its //roost:entity marker, so the category bits of its EntityIDs cannot be recorded (a category registered by hand is not visible here). Write category=<category> on the marker, e.g. category=entity.EntityCategoryOther",
			k.name, k.file)
	}
	if k.categoryValue > 0 && k.categoryValue < 255 {
		return k.categoryValue, nil
	}
	return 0, fmt.Errorf("entity %s (%s): category=%s is not a category whose number is known here, so the category bits of its EntityIDs cannot be recorded. Write a framework category under the name this file imports roost-core/framework/entity as (entity.EntityCategoryWorld, ...); for a category of your own write its number, 1..254 (category=7)",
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

// markerCategory 读一个标记上 category= 的取值，认不出时返回 0。两种写法认得出：一个数字（自己定的分类），
// 或带包名的框架分类常量，包名要是这个文件给 roost-core 的 framework/entity 起的名字。别的常量不读：
// 分类的低两位写进 EntityID，登记它要的是一个确定的数，这个数只在标记上写。
func markerCategory(expression string, source []byte) int64 {
	if value, err := strconv.ParseInt(expression, 10, 64); err == nil {
		return value
	}
	qualifier, name, qualified := strings.Cut(expression, ".")
	if !qualified {
		return 0
	}
	file, err := parser.ParseFile(token.NewFileSet(), "", source, parser.ImportsOnly)
	if err != nil {
		return 0
	}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != coreEntityImport {
			continue
		}
		local := "entity"
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == qualifier {
			return frameworkCategories[name]
		}
	}
	return 0
}

// declaredKind 给出标记上的 Kind。标记上没写 id=、或写的不是 1..255 时返回说明原因的错误。
func (k projectEntityKind) declaredKind() (int64, error) {
	if !k.hasKind {
		return 0, fmt.Errorf("entity %s (%s) has no id= on its //roost:entity marker. The id is the entity's kind, the number every EntityID built for the type carries; write id=<n> (roost id next entity gives a free one)",
			k.name, k.file)
	}
	if k.kind < 1 || uint64(k.kind) > entityIDKindMask {
		return 0, fmt.Errorf("entity %s (%s): id=%d is not an entity kind (1..%d)", k.name, k.file, k.kind, entityIDKindMask)
	}
	return k.kind, nil
}

var entityMarkerPattern = regexp.MustCompile(`//roost:entity\b([^\n]*)\n(?:\s*//[^\n]*\n)*\s*type\s+([A-Za-z_][A-Za-z0-9_]*)`)
var markerParamPattern = regexp.MustCompile(`\b(id|category|remote)=([^\s]+)`)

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
				switch value := string(param[2]); string(param[1]) {
				case "id":
					// 写了却不是数字的 id= 记成 0，declaredKind 按越界报出来。
					kind.kind, _ = strconv.ParseInt(value, 10, 64)
					kind.hasKind = true
				case "category":
					kind.category = value
					kind.categoryValue = markerCategory(value, raw)
				case "remote":
					// 与实体生成器（codegen/internal/entity 的 parseRemoteParam）同一规则：不分大小写。
					kind.managed = strings.EqualFold(strings.TrimSpace(value), "managed")
				}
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
			if !known.hasKind || known.kind != parts.kind {
				continue
			}
			kindLabel += " (" + known.name + ")"
			if known.category != "" {
				declared = known.category
			}
			break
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
			registered, err := known.declaredKind()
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
