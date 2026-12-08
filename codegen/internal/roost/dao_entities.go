package roost

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/codegen/internal/dao"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/entity"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/entityowner"
)

const companionManifestPath = "db/companion_manifest.json"
const declaredEntityFile = "entity_declared.go"

type companionAllocation struct {
	Kind      int64  `json:"kind"`
	Principal string `json:"principal"`
	Entity    string `json:"entity"`
	File      string `json:"file"`
	// CategoryBits 与 Remote 是伴生的 EntityID 里随类型定的另外两样：分类的低两位和 Remote 位。
	// 早先的清单没有它们，换号之后也清空，都由下一次 generate 按 DAO 上的声明登记。
	CategoryBits *int64 `json:"category_bits,omitempty"`
	Remote       *bool  `json:"remote,omitempty"`
}

// entityRecord 是清单里登记的一个手写实体：Kind，以及它的 EntityID 里的分类位（分类 & 3）和 Remote 位。
type entityRecord struct {
	Kind         int64 `json:"kind"`
	CategoryBits int64 `json:"category_bits"`
	Remote       bool  `json:"remote"`
}

// companionManifest 是工程里全部实体的身份登记。一个完整 EntityID 里随类型定的有三样：Kind、分类的低两位、
// Remote 位；已经建出、存下的 EntityID 带着它们，类型的这三样变了，新建出的 ID 就和存下的对不上。
// Kinds 是 DAO 声明的伴生，号由 generate 在类型第一次出现时分配；Entities 是手写实体，三样都写在源码里，
// generate 第一次见到时登记。登记之后 generate 只核对、不改写，要改只能走 roost id reassign。
// 声明删掉后登记留着，Retired 是换号让出的号，这些号都不再给别的类型，防止后加类型读到旧类型的实体。
type companionManifest struct {
	Version  int                            `json:"version"`
	Kinds    map[string]companionAllocation `json:"kinds"`
	Entities map[string]entityRecord        `json:"entities,omitempty"`
	Retired  []int64                        `json:"retired,omitempty"`
}

func readCompanionManifest(root string) (companionManifest, error) {
	m := companionManifest{Version: 1, Kinds: map[string]companionAllocation{}}
	raw, err := os.ReadFile(filepath.Join(root, companionManifestPath))
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return m, err
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, fmt.Errorf("%s: %w", companionManifestPath, err)
	}
	if m.Version != 1 || m.Kinds == nil {
		return m, fmt.Errorf("%s: invalid companion allocation manifest", companionManifestPath)
	}
	used := map[int64]string{}
	for name, a := range m.Kinds {
		if a.Kind <= 0 || a.Kind > 255 || a.Entity == "" || a.Principal == "" || a.File != "game/entities/"+componentPackageName(a.Entity)+"/"+declaredEntityFile {
			return m, fmt.Errorf("%s: invalid allocation for %s", companionManifestPath, name)
		}
		if a.CategoryBits != nil && (*a.CategoryBits < 0 || uint64(*a.CategoryBits) > entityIDCategoryMask) {
			return m, fmt.Errorf("%s: invalid category bits %d recorded for %s", companionManifestPath, *a.CategoryBits, name)
		}
		if previous, ok := used[a.Kind]; ok {
			return m, fmt.Errorf("%s: kind %d allocated to both %s and %s", companionManifestPath, a.Kind, previous, name)
		}
		used[a.Kind] = name
	}
	// 手写实体与伴生同号不在这里拒绝：那是 generateDAOEntities 要按依据说明的撞号。
	recorded := map[int64]string{}
	for name, record := range m.Entities {
		kind := record.Kind
		if kind <= 0 || kind > 255 || name == "" {
			return m, fmt.Errorf("%s: invalid kind %d recorded for entity %q", companionManifestPath, kind, name)
		}
		if record.CategoryBits < 0 || uint64(record.CategoryBits) > entityIDCategoryMask {
			return m, fmt.Errorf("%s: invalid category bits %d recorded for entity %q", companionManifestPath, record.CategoryBits, name)
		}
		if previous, ok := recorded[kind]; ok {
			if previous > name {
				previous, name = name, previous
			}
			return m, fmt.Errorf("%s: kind %d recorded for both %s and %s", companionManifestPath, kind, previous, name)
		}
		recorded[kind] = name
	}
	return m, nil
}

// companionIdentityBits 给出伴生的 EntityID 里的分类位和 Remote 位：普通伴生生成在 EntityCategoryOther，
// 托管伴生生成在 EntityCategoryRemote 并带 Remote 位。renderDeclaredEntity 按同一条规则写定义。
func companionIdentityBits(managed bool) (categoryBits int64, remote bool) {
	category := frameworkCategories["EntityCategoryOther"]
	if managed {
		category = frameworkCategories["EntityCategoryRemote"]
	}
	return int64(uint64(category) & entityIDCategoryMask), managed
}

// identityBitsMismatch 说明一个实体当前声明的分类位、Remote 位与清单登记的不一致；一致时返回 nil。
// what 是报错里对它的称呼（"entity Guild"），source 是当前声明所在处，category 是声明的分类写法，
// reassign 是 roost id reassign 的参数。
func identityBitsMismatch(what, source, category, reassign string, recordedBits int64, recordedRemote bool, bits int64, remote bool) error {
	remedy := fmt.Sprintf("EntityIDs built from now on would differ from the ones already stored, so the declaration does not change: restore it. To change it on purpose, run `roost id reassign %s` (data stored under the old EntityIDs is not migrated)", reassign)
	var joined error
	if recordedBits != bits {
		joined = errors.Join(joined, fmt.Errorf("%s is recorded with category bits %d in %s, but %s now declares %s (category bits %d). The low two bits of an EntityID are its type's category & 3. %s",
			what, recordedBits, companionManifestPath, source, category, bits, remedy))
	}
	switch {
	case !recordedRemote && remote:
		joined = errors.Join(joined, fmt.Errorf("%s is recorded without the Remote bit in %s, but %s now declares remote=managed, which sets the Remote bit of every EntityID built for it. %s",
			what, companionManifestPath, source, remedy))
	case recordedRemote && !remote:
		joined = errors.Join(joined, fmt.Errorf("%s is recorded with the Remote bit in %s, but %s no longer declares remote=managed, so EntityIDs built for it lose the Remote bit. %s",
			what, companionManifestPath, source, remedy))
	}
	return joined
}

// verifyCompanionIdentities 拿 DAO 上声明的伴生（companion 还是 companion,remote=managed）对照清单登记的
// 分类位和 Remote 位。清单里还没登记这两样的伴生不核对，由 generate 登记。
func verifyCompanionIdentities(defs *dao.Definitions, ledger companionManifest) error {
	var joined error
	for _, d := range defs.Daos {
		for _, relation := range d.Relations {
			allocation, ok := ledger.Kinds[relation.Target]
			if !ok || allocation.CategoryBits == nil || allocation.Remote == nil {
				continue
			}
			bits, remote := companionIdentityBits(relation.Managed)
			category := "an ordinary companion (entity.EntityCategoryOther)"
			if relation.Managed {
				category = "a managed companion (entity.EntityCategoryRemote)"
			}
			joined = errors.Join(joined, identityBitsMismatch("companion "+relation.Target, fmt.Sprintf("DAO %s.%s", d.Name, relation.Field), category, relation.Target,
				*allocation.CategoryBits, *allocation.Remote, bits, remote))
		}
	}
	return joined
}

// verifyRecordedCompanionIdentities 是 roost id check 用的入口：清单里有登记了这两位的伴生时，读 db/def 核对。
func verifyRecordedCompanionIdentities(root string, ledger companionManifest) error {
	recorded := false
	for _, allocation := range ledger.Kinds {
		recorded = recorded || (allocation.CategoryBits != nil && allocation.Remote != nil)
	}
	defDir := filepath.Join(root, "db", "def")
	if _, err := os.Stat(defDir); !recorded || os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	defs, err := dao.ReadDeclarations(defDir)
	if err != nil {
		return err
	}
	return verifyCompanionIdentities(defs, ledger)
}

type declaredCompanion struct {
	parent     entity.EntityDef
	owner      entityowner.Owned
	dao        dao.DaoDef
	relation   dao.EntityRelation
	allocation companionAllocation
}

// generateDAOEntities 先将 DAO 关系投影为标准实体定义，后续复用 entity / nest / registry 的正式生成链路。
// 生成物只有骨架与接线；业务方法可写在同包 business.go，不会被本步骤覆盖。
func generateDAOEntities(root string, m Manifest, w io.Writer) error {
	defDir := filepath.Join(root, "db", "def")
	if _, err := os.Stat(defDir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	defs, err := dao.ReadDeclarations(defDir)
	if err != nil {
		return err
	}
	allocations, err := readCompanionManifest(root)
	if err != nil {
		return err
	}
	// 伴生在普通与托管之间切换会改掉它的 EntityID 位，先核对，停在动任何文件之前。
	if err := verifyCompanionIdentities(defs, allocations); err != nil {
		return err
	}
	// 没有 game 目录的工程没有任何实体，按空集处理，不因目录缺失而失败；
	// 这时若有关系声明，由后面的主 Entity 校验报错。
	var entities []entity.EntityDef
	var owners []entityowner.Owned
	gameDir := filepath.Join(root, "game")
	if _, err := os.Stat(gameDir); err == nil {
		if entities, err = entity.Declarations(gameDir); err != nil {
			return err
		}
		if owners, err = entityowner.Entities(gameDir); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	ownerByName := map[string]entityowner.Owned{}
	for _, owner := range owners {
		ownerByName[owner.Entity] = owner
	}
	daoByName := map[string]dao.DaoDef{}
	for _, d := range defs.Daos {
		daoByName[d.Name] = d
	}
	var plans []declaredCompanion
	plannedPackages := map[string]string{}
	for _, d := range defs.Daos {
		if len(d.Relations) == 0 {
			continue
		}
		if !hasFeature(m, "dao") || !hasFeature(m, "entity") || !hasFeature(m, "nest") {
			return fmt.Errorf("DAO %s: declared companions require dao, entity and nest features", d.Name)
		}
		var matches []entity.EntityDef
		for _, e := range entities {
			if filepath.Base(e.SourceFile) == declaredEntityFile {
				continue
			}
			for _, field := range e.Daos {
				name := strings.TrimPrefix(field.TypeName, "*")
				alias, typ, ok := strings.Cut(name, ".")
				if !ok || typ != d.Name {
					continue
				}
				for _, imp := range e.Imports {
					if imp.Alias == alias && imp.Path == m.Project.Module+"/db" {
						matches = append(matches, e)
					}
				}
			}
		}
		if len(matches) != 1 {
			return fmt.Errorf("DAO %s: entity relations require exactly one principal entity mounting this DAO (found %d)", d.Name, len(matches))
		}
		parent := matches[0]
		if parent.CompanionOf != "" || parent.SharedOwnership || parent.NoPersist {
			return fmt.Errorf("DAO %s: principal %s must be a stored, non-shared entity and cannot itself be a companion", d.Name, parent.Name)
		}
		for _, relation := range d.Relations {
			if parent.RemotePolicy == "entity.RemotePolicyManaged" && !relation.Managed {
				return fmt.Errorf("DAO %s.%s: a managed principal requires remote=managed on its companion so both follow Remote ownership", d.Name, relation.Field)
			}
			child := daoByName[relation.Target]
			name := strings.TrimSuffix(strings.TrimSuffix(child.Name, "Dao"), "DAO")
			pkg := componentPackageName(name)
			if previous, ok := plannedPackages[pkg]; ok {
				return fmt.Errorf("companion DAOs %s and %s map to the same entity package %s", previous, child.Name, pkg)
			}
			plannedPackages[pkg] = child.Name
			for _, existing := range entities {
				if existing.Name == name && filepath.Base(existing.SourceFile) != declaredEntityFile {
					return fmt.Errorf("DAO %s: generated companion %s conflicts with %s", d.Name, name, existing.SourceFile)
				}
			}
			allocation := allocations.Kinds[child.Name]
			if allocation.Kind != 0 && (allocation.Principal != parent.Name || allocation.Entity != name) {
				return fmt.Errorf("DAO %s: companion identity changed from %s/%s; do not reuse a stored kind for a different relationship", child.Name, allocation.Principal, allocation.Entity)
			}
			plans = append(plans, declaredCompanion{parent: parent, owner: ownerByName[parent.Name], dao: child, relation: relation, allocation: allocation})
		}
	}
	// 文件顺序不参与分号，新增类型按名称稳定分配；已有类型永远沿用 manifest。
	sort.Slice(plans, func(i, j int) bool { return plans[i].dao.Name < plans[j].dao.Name })
	uses, err := ScanIDs(root)
	if err != nil {
		return err
	}
	used := map[int64]bool{}
	for _, use := range uses {
		if use.Kind == "entity" {
			used[use.ID] = true
		}
	}
	space := m.IDs["entity"]
	expected := map[string]bool{}
	for i := range plans {
		plan := &plans[i]
		// 清单里已有的号只沿用。它与当前别的声明撞了就停下说明，不改：改了，已经建出的 EntityID 会指到别的类型上。
		if plan.allocation.Kind != 0 {
			if err := storedCompanionKindClash(root, uses, *plan); err != nil {
				return err
			}
		}
		if plan.allocation.Kind == 0 {
			kind := int64(0)
			for id := space.Min; id <= space.Max && id > 0; id++ {
				if !used[id] {
					kind = id
					break
				}
			}
			if kind == 0 {
				return fmt.Errorf("entity id space is exhausted or has no default range")
			}
			name := strings.TrimSuffix(strings.TrimSuffix(plan.dao.Name, "Dao"), "DAO")
			plan.allocation = companionAllocation{Kind: kind, Principal: plan.parent.Name, Entity: name, File: "game/entities/" + componentPackageName(name) + "/" + declaredEntityFile}
			allocations.Kinds[plan.dao.Name] = plan.allocation
			used[kind] = true
		}
		// 新分配的、早先清单里只有 Kind 的、换号后清空的，都在这里按当前声明登记分类位和 Remote 位。
		if plan.allocation.CategoryBits == nil || plan.allocation.Remote == nil {
			bits, remote := companionIdentityBits(plan.relation.Managed)
			plan.allocation.CategoryBits, plan.allocation.Remote = &bits, &remote
			allocations.Kinds[plan.dao.Name] = plan.allocation
		}
		if !idInConfiguredSpace(space, plan.allocation.Kind) {
			return fmt.Errorf("companion %s kind %d is outside configured entity ranges", plan.dao.Name, plan.allocation.Kind)
		}
		expected[plan.allocation.File] = true
		body, err := renderDeclaredEntity(m.Project.Module, *plan)
		if err != nil {
			return err
		}
		path := filepath.Join(root, plan.allocation.File)
		if previous, err := os.ReadFile(path); err == nil && !strings.HasPrefix(string(previous), "// Code generated by roost-codegen.") {
			return fmt.Errorf("%s is not a generated companion definition", plan.allocation.File)
		} else if err == nil {
			// 两份身份事实应一致：manifest 负责稳定分号，生成定义承载当前类型。
			// 手改任一边不能在下一次 generate 时悄悄改掉已使用的持久 Kind。
			matches := markerIDPattern.FindAllSubmatch(previous, -1)
			if len(matches) != 1 || string(matches[0][1]) != "entity" || string(matches[0][3]) != fmt.Sprint(plan.allocation.Kind) {
				return fmt.Errorf("%s: generated kind disagrees with %s; stored identity cannot be renumbered", plan.allocation.File, companionManifestPath)
			}
		} else if err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			return err
		}
		if err := os.WriteFile(path, body, 0644); err != nil {
			return err
		}
	}
	for _, allocation := range allocations.Kinds {
		if expected[allocation.File] {
			continue
		}
		path := filepath.Join(root, allocation.File)
		previous, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !strings.HasPrefix(string(previous), "// Code generated by roost-codegen.") {
			return fmt.Errorf("refuse to remove handwritten %s", allocation.File)
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if len(allocations.Kinds) > 0 {
		if err := writeCompanionManifest(root, allocations); err != nil {
			return err
		}
	}
	return CheckIDs(root, m)
}

func renderDeclaredEntity(module string, plan declaredCompanion) ([]byte, error) {
	a := plan.allocation
	category, base, remote := "entity.EntityCategoryOther", "EntityBase", ""
	if plan.relation.Managed {
		category, base, remote = "entity.EntityCategoryRemote", "RemoteEntityBase", " remote=managed"
	}
	service := ""
	if plan.owner.Service != "" {
		service = " service=" + plan.owner.Service
	}
	source := fmt.Sprintf(`// Code generated by roost-codegen. DO NOT EDIT.
// Source: DAO %s.%s. Put business methods in business.go in this package.
package %s

import (
    "github.com/tjbdwanghaibo/roost-core/framework/entity"
    "%s/db"
)

const EntityKind%s entity.EntityKind = %d

//roost:entity id=%d entityKind=EntityKind%s category=%s companionOf=%s%s%s
type %s struct {
    *entity.%s
    entity.ComponentManager
    entity.DaoManager
    dao *db.%s `+"`dao:\"%s\"`"+`
}
`, plan.parent.Name, plan.relation.Field, componentPackageName(a.Entity), module, a.Entity, a.Kind, a.Kind, a.Entity, category, plan.parent.Name, remote, service, a.Entity, base, plan.dao.Name, plan.dao.Coll)
	body, err := format.Source([]byte(source))
	if err != nil {
		return nil, fmt.Errorf("format companion %s: %w", a.Entity, err)
	}
	return body, nil
}

// storedCompanionKindClash 检查清单里沿用的伴生 Kind 是否也被当前别的实体标记占着，占着就返回说明。
// 无论撞得多确定都不改号：就算主实体的号在每个构建目标上都读得出、都等于它，也只说明当前声明冲突，
// 说明不了历史上没跑过。改回声明，或用 roost id reassign 明确地给伴生换号，由人决定。
// 主实体的号登记过之后改到伴生的号上，在核对登记那一步就停了；走到这里的是还没登记就同号的工程
// （旧版生成器留下的清单、手改过的清单），以及常量读不全、只凭 id= 或部分目标认出同号的情形。
func storedCompanionKindClash(root string, uses []IDUse, plan declaredCompanion) error {
	principalFile := ""
	if plan.parent.SourceFile != "" {
		absRoot, err := filepath.Abs(root)
		if err != nil {
			return err
		}
		absFile, err := filepath.Abs(plan.parent.SourceFile)
		if err != nil {
			return err
		}
		if rel, err := filepath.Rel(absRoot, absFile); err == nil {
			principalFile = filepath.ToSlash(rel)
		}
	}
	var others, readOn []string
	exact, unverified := false, false
	for _, use := range uses {
		if use.Kind != "entity" || use.ID != plan.allocation.Kind || use.File == plan.allocation.File || use.File == companionManifestPath {
			continue
		}
		switch {
		case use.File != principalFile:
			others = append(others, use.File)
		case use.Evidence == EvidenceUnverified:
			unverified = true
			readOn = append(readOn, use.Targets...)
		default:
			exact = true
		}
	}
	stored := fmt.Sprintf("companion %s kind %d in %s", plan.dao.Name, plan.allocation.Kind, companionManifestPath)
	remedy := fmt.Sprintf("EntityIDs already built for %s carry kind %d, so generate does not change it. Give the other declaration a different kind, or move the companion explicitly with `roost id reassign %s` (IDs built with the old kind then stop resolving to it and stored data is not migrated)",
		plan.dao.Name, plan.allocation.Kind, plan.dao.Name)
	principal := fmt.Sprintf("its principal %s (%s)", plan.parent.Name, principalFile)
	switch {
	case len(others) > 0:
		return fmt.Errorf("%s is also declared by %s. %s", stored, strings.Join(others, ", "), remedy)
	case exact:
		return fmt.Errorf("%s is also the kind of %s on every build target, so the two cannot be registered together. %s", stored, principal, remedy)
	case unverified:
		source := "the id= written on its marker"
		if len(readOn) > 0 {
			source = "its kind constant as read on " + listTargets(readOn)
		}
		return fmt.Errorf("%s equals the kind of %s according to %s, but the constant could not be read as that value on every build target, so the clash is not confirmed. If the registry fails to compile with a duplicate case: %s", stored, principal, source, remedy)
	}
	return nil
}

// KindReassignment 是一次 roost id reassign 的结果。
type KindReassignment struct {
	Name               string
	Previous, Assigned int64
	// Companion 表示换号的是 DAO 声明的伴生，生成定义里的号已经一并改写。
	Companion bool
	// Retired 表示让出的旧号记进了清单的 retired。旧号正被另一个实体声明着时不记：那个号有主。
	Retired bool
	// ConstantReads 是手写实体的 Kind 常量现在读到的值，读不出时为 0；与 Assigned 不同时还要去改源码。
	ConstantReads int64
	// 手写实体的分类位与 Remote 位：Previous* 是之前登记的，CategoryBits、Remote 是按当前声明登记的。
	// 伴生的这两样在换号时清空，由下一次 generate 按 DAO 上的声明登记。
	PreviousCategoryBits, CategoryBits int64
	PreviousRemote, Remote             bool
}

// ReassignEntityKind 改清单里登记的一个实体的身份，是改已落盘的 Kind、分类位、Remote 位的唯一入口（roost id reassign）。
// name 是伴生的 DAO 名或手写实体的结构体名。伴生的 want 为 0 时取 ids.entity 里第一个空闲的号，清单与生成定义一起改；
// 伴生在普通与托管之间切换也走这里，换一个号，分类位和 Remote 位由下一次 generate 按 DAO 上的声明登记。
// 手写实体的三样都写在源码里：先改声明，want 为 0 时取常量现在的值，这里把清单改成当前声明；只改了分类或
// 托管方式时 Kind 不动，不让出号。
// 让出的旧号记进清单的 retired，不再给别的类型。用旧号建出的 EntityID 不再指向这个类型，旧身份下的数据不迁移。
func ReassignEntityKind(root string, m Manifest, name string, want int64) (KindReassignment, error) {
	result := KindReassignment{Name: name}
	ledger, err := readCompanionManifest(root)
	if err != nil {
		return result, err
	}
	allocation, companion := ledger.Kinds[name]
	recorded, handwritten := ledger.Entities[name]
	if !companion && !handwritten {
		var known []string
		for other := range ledger.Kinds {
			known = append(known, other)
		}
		for other := range ledger.Entities {
			known = append(known, other)
		}
		sort.Strings(known)
		return result, fmt.Errorf("%s records no companion DAO or entity named %s (it lists: %s)", companionManifestPath, name, strings.Join(known, ", "))
	}
	uses, err := ScanIDs(root)
	if err != nil {
		return result, err
	}
	space := m.IDs["entity"]
	result.Companion = companion
	ownFile := allocation.File
	if companion {
		result.Previous = allocation.Kind
	} else {
		result.Previous = recorded.Kind
		declared, err := projectEntityKinds(root)
		if err != nil {
			return result, err
		}
		var own *projectEntityKind
		for i := range declared {
			if declared[i].name == name && filepath.Base(declared[i].file) != declaredEntityFile {
				own = &declared[i]
			}
		}
		if own == nil {
			return result, fmt.Errorf("entity %s is recorded in %s but no longer declared under game/entities; its kind %d stays reserved as it is", name, companionManifestPath, recorded.Kind)
		}
		ownFile = own.file
		reads, readErr := own.recordableKind()
		if readErr == nil {
			result.ConstantReads = reads
		}
		bits, remote, err := own.identityBits()
		if err != nil {
			return result, err
		}
		result.PreviousCategoryBits, result.PreviousRemote = recorded.CategoryBits, recorded.Remote
		result.CategoryBits, result.Remote = bits, remote
		bitsChanged := bits != recorded.CategoryBits || remote != recorded.Remote
		if want == 0 {
			if readErr != nil {
				return result, fmt.Errorf("%w; or pass --kind <n>", readErr)
			}
			if reads == recorded.Kind && !bitsChanged {
				return result, fmt.Errorf("entity %s still declares what %s records for it (kind %d, category bits %d, remote=%t): change its declaration first, or pass --kind <n>",
					name, companionManifestPath, recorded.Kind, recorded.CategoryBits, recorded.Remote)
			}
			want = reads
		}
		// 只改了分类或托管方式：Kind 不动，没有号要让出，把登记改成当前声明。
		if want == recorded.Kind && bitsChanged {
			result.Assigned = recorded.Kind
			ledger.Entities[name] = entityRecord{Kind: recorded.Kind, CategoryBits: bits, Remote: remote}
			return result, writeCompanionManifest(root, ledger)
		}
	}
	// 自己的标记（伴生的生成定义、手写实体的源文件）不算占用；自己登记的旧号算，换到原号上没有意义。
	used := map[int64]bool{result.Previous: true}
	previousHasAnotherOwner := false
	for _, use := range uses {
		if use.Kind != "entity" || use.File == ownFile {
			continue
		}
		used[use.ID] = true
		if use.ID == result.Previous && use.File != companionManifestPath {
			previousHasAnotherOwner = true
		}
	}
	for other, record := range ledger.Entities {
		if other != name {
			used[record.Kind] = true
		}
	}
	for other, a := range ledger.Kinds {
		if other != name {
			used[a.Kind] = true
		}
	}
	result.Assigned = want
	if result.Assigned == 0 {
		for id := space.Min; id <= space.Max && id > 0; id++ {
			if !used[id] {
				result.Assigned = id
				break
			}
		}
		if result.Assigned == 0 {
			return result, fmt.Errorf("entity id space is exhausted or has no default range")
		}
	} else if used[result.Assigned] {
		return result, fmt.Errorf("entity kind %d is taken, retired, or the kind %s already has", result.Assigned, name)
	}
	if !idInConfiguredSpace(space, result.Assigned) {
		return result, fmt.Errorf("entity kind %d is outside configured entity ranges", result.Assigned)
	}

	var definition string
	var body []byte
	if companion {
		definition = filepath.Join(root, filepath.FromSlash(allocation.File))
		raw, readErr := os.ReadFile(definition)
		switch {
		case os.IsNotExist(readErr):
		case readErr != nil:
			return result, readErr
		case !strings.HasPrefix(string(raw), "// Code generated by roost-codegen."):
			return result, fmt.Errorf("%s is not a generated companion definition", allocation.File)
		default:
			marker := regexp.MustCompile(`(//roost:entity[^\n]*\bid=)[0-9]+`)
			constant := regexp.MustCompile(`(const EntityKind\w+ entity\.EntityKind = )[0-9]+`)
			if len(marker.FindAll(raw, -1)) != 1 || len(constant.FindAll(raw, -1)) != 1 {
				return result, fmt.Errorf("%s does not look like a generated companion definition; run roost generate first", allocation.File)
			}
			body = marker.ReplaceAll(raw, []byte("${1}"+strconv.FormatInt(result.Assigned, 10)))
			body = constant.ReplaceAll(body, []byte("${1}"+strconv.FormatInt(result.Assigned, 10)))
		}
		allocation.Kind = result.Assigned
		allocation.CategoryBits, allocation.Remote = nil, nil
		ledger.Kinds[name] = allocation
	} else {
		ledger.Entities[name] = entityRecord{Kind: result.Assigned, CategoryBits: result.CategoryBits, Remote: result.Remote}
	}
	if !previousHasAnotherOwner {
		result.Retired = true
		already := false
		for _, kind := range ledger.Retired {
			already = already || kind == result.Previous
		}
		if !already {
			ledger.Retired = append(ledger.Retired, result.Previous)
		}
	}
	if err := writeCompanionManifest(root, ledger); err != nil {
		return result, err
	}
	if body != nil {
		if err := os.WriteFile(definition, body, 0644); err != nil {
			return result, err
		}
	}
	return result, nil
}

// listTargets 把构建目标列成一句话里放得下的长度。
func listTargets(targets []string) string {
	if len(targets) > 4 {
		targets = append(targets[:4:4], "...")
	}
	return strings.Join(targets, ", ")
}
