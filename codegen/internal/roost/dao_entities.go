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

// retiredKind 是一个让出的号，和让出它的类型（清单 kinds 或 entities 里的键）。
// 早先的清单只记了号，这时 Owner 为空：号照样不再分配，只是说不出是谁让出的。
type retiredKind struct {
	Kind  int64  `json:"kind"`
	Owner string `json:"owner,omitempty"`
}

func (r *retiredKind) UnmarshalJSON(raw []byte) error {
	if err := json.Unmarshal(raw, &r.Kind); err == nil {
		return nil
	}
	type entry retiredKind
	return json.Unmarshal(raw, (*entry)(r))
}

// companionManifest 是工程里全部实体的身份登记。一个完整 EntityID 里随类型定的有三样：Kind、分类的低两位、
// Remote 位；已经建出、存下的 EntityID 带着它们，类型的这三样变了，新建出的 ID 就和存下的对不上。
// Kinds 是 DAO 声明的伴生，号由 generate 在类型第一次出现时分配；Entities 是手写实体，三样都写在源码里，
// generate 第一次见到时登记。登记之后 generate 只核对、不改写，要改只能走 roost id reassign。
//
// 号的归属只看这份清单，一个号只有一个主：登记给某个伴生、登记给某个手写实体，或者是某个类型让出的（Retired）。
// 声明删掉后登记留着，让出的号留在 Retired 里并记着是谁让出的，都不再给别的类型，后加的类型读不到旧类型的实体。
// 源码里写着号的只有标记上的 id=（伴生的在生成定义里），它要与清单一致，不一致时改的是它，不是清单。
type companionManifest struct {
	// Notice 是写给打开这个文件的人看的一句话：不要手改，用哪几条命令改。读取时不看它。
	Notice   string                         `json:"notice,omitempty"`
	Version  int                            `json:"version"`
	Kinds    map[string]companionAllocation `json:"kinds"`
	Entities map[string]entityRecord        `json:"entities,omitempty"`
	Retired  []retiredKind                  `json:"retired,omitempty"`
}

// retiredBy 给出让出 kind 的类型；这个号没有被让出过时 ok 为 false。
func (m companionManifest) retiredBy(kind int64) (owner string, ok bool) {
	for _, retired := range m.Retired {
		if retired.Kind == kind {
			return retired.Owner, true
		}
	}
	return "", false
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
	// 一个号只有一个主。generate 和 roost id reassign 写出的清单都满足这一条，不满足说明文件被手改过，
	// 或者出自还不登记手写实体的生成器；这里不猜哪一边建过 EntityID。
	edited := "roost never writes this, so the file was edited by hand or comes from an older generator. Restore it from version control; a kind that really has no owner left is freed with `roost id release <kind>`"
	for kind, name := range recorded {
		if companion, clash := used[kind]; clash {
			return m, fmt.Errorf("%s: kind %d is recorded for both entity %s and companion %s; a kind has one owner. %s", companionManifestPath, kind, name, companion, edited)
		}
	}
	gaveUp := map[int64]string{}
	for _, retired := range m.Retired {
		if retired.Kind <= 0 || retired.Kind > 255 {
			return m, fmt.Errorf("%s: invalid retired kind %d", companionManifestPath, retired.Kind)
		}
		holder := used[retired.Kind]
		if holder == "" {
			holder = recorded[retired.Kind]
		}
		if holder != "" {
			return m, fmt.Errorf("%s: kind %d is retired and also recorded for %s; a kind has one owner. %s", companionManifestPath, retired.Kind, holder, edited)
		}
		if previous, twice := gaveUp[retired.Kind]; twice && previous != retired.Owner {
			return m, fmt.Errorf("%s: kind %d is retired twice, given up by %q and by %q", companionManifestPath, retired.Kind, previous, retired.Owner)
		}
		gaveUp[retired.Kind] = retired.Owner
	}
	return m, nil
}

// generatedDefinitionKind 读一份伴生生成定义上写的 Kind（标记上的 id=）。文件不是这种定义时 ok 为 false。
func generatedDefinitionKind(raw []byte) (kind int64, ok bool) {
	if !strings.HasPrefix(string(raw), "// Code generated by roost-codegen.") {
		return 0, false
	}
	matches := markerIDPattern.FindAllSubmatch(raw, -1)
	if len(matches) != 1 || string(matches[0][1]) != "entity" {
		return 0, false
	}
	kind, err := strconv.ParseInt(string(matches[0][3]), 10, 64)
	return kind, err == nil
}

// definitionOutOfStep 说明一份伴生生成定义上的号与清单登记的不同。两种情况：定义上是这个伴生自己让出的号，
// 那是 roost id reassign 写完清单、没写完定义（unfinished 为 true），按清单重写定义就补完了；
// 别的号是手改出来的，不认。
func definitionOutOfStep(ledger companionManifest, name string, allocation companionAllocation, raw []byte) (unfinished bool, err error) {
	kind, ok := generatedDefinitionKind(raw)
	if ok && kind == allocation.Kind {
		return false, nil
	}
	if owner, retired := ledger.retiredBy(kind); ok && retired && owner == name {
		return true, fmt.Errorf("%s still carries kind %d, which %s gave up for %d in %s: a roost id reassign did not finish. Run roost generate, or the same roost id reassign again, to rewrite it",
			allocation.File, kind, name, allocation.Kind, companionManifestPath)
	}
	return false, fmt.Errorf("%s: generated kind disagrees with %s; stored identity cannot be renumbered", allocation.File, companionManifestPath)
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
			if err := storedCompanionKindClash(uses, *plan); err != nil {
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
			// 号以清单为准，生成定义跟着清单。定义上是别的号时不照着重写：手改任一边都不能在下一次 generate 时
			// 悄悄改掉已经用过的 Kind。只有一种情况重写，定义上是这个伴生自己让出的号，那是没写完的换号。
			if unfinished, err := definitionOutOfStep(allocations, plan.dao.Name, plan.allocation, previous); err != nil && !unfinished {
				return err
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

//roost:entity id=%d category=%s companionOf=%s%s%s
type %s struct {
    *entity.%s
    entity.ComponentManager
    entity.DaoManager
    dao *db.%s `+"`dao:\"%s\"`"+`
}
`, plan.parent.Name, plan.relation.Field, componentPackageName(a.Entity), module, a.Kind, category, plan.parent.Name, remote, service, a.Entity, base, plan.dao.Name, plan.dao.Coll)
	body, err := format.Source([]byte(source))
	if err != nil {
		return nil, fmt.Errorf("format companion %s: %w", a.Entity, err)
	}
	return body, nil
}

// storedCompanionKindClash 检查清单里沿用的伴生 Kind 是否也写在当前别的实体标记上，写着就返回说明。
// 撞了也不改号：当前声明冲突说明不了哪一边建过 EntityID。号登记在伴生名下，要让的是另一处声明；
// 确实是伴生分错了号，用 roost id reassign 给伴生换号后旧号仍然退役，把它从 retired 里拿掉是人明确做的一步。
// 实体的号登记过之后改到伴生的号上，在核对登记那一步就停了；走到这里的是还没登记就同号的工程
// （旧版生成器留下的清单、手改过的清单）。
func storedCompanionKindClash(uses []IDUse, plan declaredCompanion) error {
	var others []string
	for _, use := range uses {
		if use.Kind == "entity" && use.ID == plan.allocation.Kind && use.File != plan.allocation.File && use.File != companionManifestPath {
			others = append(others, use.File)
		}
	}
	if len(others) == 0 {
		return nil
	}
	return fmt.Errorf("companion %s kind %d in %s is also declared by %s. EntityIDs already built for %s carry kind %d, so generate does not change it, and the number is not handed to another type. Give the other declaration a free kind (roost id next entity). If it is the other declaration that built EntityIDs with kind %d and %s never did, move the companion with `roost id reassign %s` and then free the number with `roost id release %d`",
		plan.dao.Name, plan.allocation.Kind, companionManifestPath, strings.Join(others, ", "), plan.dao.Name, plan.allocation.Kind, plan.allocation.Kind, plan.dao.Name, plan.dao.Name, plan.allocation.Kind)
}

// KindReassignment 是一次 roost id reassign 的结果。
type KindReassignment struct {
	Name               string
	Previous, Assigned int64
	// Companion 表示换号的是 DAO 声明的伴生。
	Companion bool
	// File 是写着这个类型的 //roost:entity 标记的文件，相对工程根：伴生的生成定义，或手写实体的源文件。
	// 换号时标记上的 id= 跟着清单改写。
	File string
	// Finished 表示这一次没有换号：清单早已是 Assigned，只是把上一次没写完的标记（还停在 Previous 上）补上了。
	Finished bool
	// 手写实体的分类位与 Remote 位：Previous* 是之前登记的，CategoryBits、Remote 是按当前标记登记的。
	// 伴生的这两样在换号时清空，由下一次 generate 按 DAO 上的声明登记。
	PreviousCategoryBits, CategoryBits int64
	PreviousRemote, Remote             bool
}

// ReassignEntityKind 改清单里登记的一个实体的身份，是改已落盘的 Kind、分类位、Remote 位的唯一入口（roost id reassign）。
// name 是伴生的 DAO 名或手写实体的结构体名。
//
// 换 Kind：want 是新号；伴生的 want 为 0 时取 ids.entity 里第一个空闲的号。清单和标记上的 id= 一起改，
// 实体包里的常量由下一次 generate 按标记重新生成。手写实体也可以先把标记上的 id= 改成新号，再不带 --kind 跑。
// 伴生在普通与托管之间切换也走这里，换一个号，分类位和 Remote 位由下一次 generate 按 DAO 上的声明登记。
// 手写实体只改了标记上的分类或托管方式时不带 --kind 跑，Kind 不动，不让出号，登记改成当前标记写的。
//
// 让出的旧号一律记进清单的 retired，连同让出它的类型，不再给别的类型：号的归属只看清单，源码里别处写着这个号
// 不等于它有了新主。用旧号建出的 EntityID 不再指向这个类型，旧身份下的数据不迁移。
//
// 清单是提交点，写清单是原子替换。标记所在的文件写不了时停在动清单之前；清单写完而标记没写完时，
// 标记上留着的是这个类型自己让出的号，再跑同一条命令就补完（伴生的定义 roost generate 也会补）。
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
	// typeName 是标记下面的结构体名：伴生的实体名，或手写实体自己。
	typeName, bitsChanged := name, false
	if companion {
		result.Previous, result.File, typeName = allocation.Kind, allocation.File, allocation.Entity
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
			return result, fmt.Errorf("entity %s is recorded in %s but no longer declared under game; its kind %d stays reserved as it is", name, companionManifestPath, recorded.Kind)
		}
		result.File = own.file
		bits, remote, err := own.identityBits()
		if err != nil {
			return result, err
		}
		result.PreviousCategoryBits, result.PreviousRemote = recorded.CategoryBits, recorded.Remote
		result.CategoryBits, result.Remote = bits, remote
		bitsChanged = bits != recorded.CategoryBits || remote != recorded.Remote
	}

	// 标记上现在写的号。伴生的定义还没生成过时没有标记可改，下一次 generate 按清单写。
	markerPath := filepath.Join(root, filepath.FromSlash(result.File))
	raw, err := os.ReadFile(markerPath)
	switch {
	case companion && os.IsNotExist(err):
		raw, result.File = nil, ""
	case err != nil:
		return result, err
	case companion && !strings.HasPrefix(string(raw), "// Code generated by roost-codegen."):
		return result, fmt.Errorf("%s is not a generated companion definition", allocation.File)
	}
	marked := result.Previous
	if raw != nil {
		if marked, err = markedKind(result.File, raw, typeName); err != nil {
			return result, err
		}
	}
	if marked != result.Previous {
		owner, retired := ledger.retiredBy(marked)
		unfinished := retired && owner == name
		switch {
		case unfinished && (want == 0 || want == result.Previous):
			// 上一次换号写完了清单、没写完标记：清单不动，把标记补上。
			body, err := renumberMarker(result.File, raw, typeName, result.Previous)
			if err != nil {
				return result, err
			}
			result.Previous, result.Assigned, result.Finished = marked, result.Previous, true
			return result, os.WriteFile(markerPath, body, 0644)
		case companion && !unfinished:
			// 伴生的定义是生成的，上面出现别的号只能是手改。
			_, stepErr := definitionOutOfStep(ledger, name, allocation, raw)
			return result, stepErr
		case want == 0:
			// 手写实体先改了标记：按标记上的号换。
			want = marked
		}
	}
	if !companion {
		if want == 0 && !bitsChanged {
			return result, fmt.Errorf("the marker of entity %s still says what %s records for it (kind %d, category bits %d, remote=%t): pass --kind <n> to move it to another kind, or change category= / remote= on the marker first",
				name, companionManifestPath, recorded.Kind, recorded.CategoryBits, recorded.Remote)
		}
		// 只改了分类或托管方式：Kind 不动，没有号要让出，把登记改成当前标记写的。
		if (want == 0 || want == recorded.Kind) && marked == recorded.Kind && bitsChanged {
			result.Assigned = recorded.Kind
			ledger.Entities[name] = entityRecord{Kind: recorded.Kind, CategoryBits: result.CategoryBits, Remote: result.Remote}
			return result, writeCompanionManifest(root, ledger)
		}
	}

	// 占用的号：清单里别的类型登记着的和让出的（uses 里都有），以及源码里别的实体标记写着的。
	// 自己的标记不算，同一个文件里别的实体的标记照样算；自己登记的旧号算，换到原号上没有意义。
	used := map[int64]bool{result.Previous: true}
	for _, use := range uses {
		if use.Kind == "entity" && use.File != result.File {
			used[use.ID] = true
		}
	}
	if raw != nil {
		for _, match := range entityMarkerPattern.FindAllSubmatch(raw, -1) {
			if string(match[2]) == typeName {
				continue
			}
			if id := markerIDParam.FindSubmatch(match[1]); id != nil {
				if n, err := strconv.ParseInt(string(id[1]), 10, 64); err == nil {
					used[n] = true
				}
			}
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
	for _, retired := range ledger.Retired {
		used[retired.Kind] = true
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

	var body []byte
	if raw != nil && marked != result.Assigned {
		if body, err = renumberMarker(result.File, raw, typeName, result.Assigned); err != nil {
			return result, err
		}
		// 写了清单就算换了号。标记写不了的话停在这之前，不留下改了一半的身份。
		probe, err := os.OpenFile(markerPath, os.O_WRONLY, 0)
		if err != nil {
			return result, fmt.Errorf("%s cannot be rewritten, so nothing was changed: %w", result.File, err)
		}
		if err := probe.Close(); err != nil {
			return result, err
		}
	}
	if companion {
		allocation.Kind = result.Assigned
		allocation.CategoryBits, allocation.Remote = nil, nil
		ledger.Kinds[name] = allocation
	} else {
		ledger.Entities[name] = entityRecord{Kind: result.Assigned, CategoryBits: result.CategoryBits, Remote: result.Remote}
	}
	ledger.Retired = append(ledger.Retired, retiredKind{Kind: result.Previous, Owner: name})
	if err := writeCompanionManifest(root, ledger); err != nil {
		return result, err
	}
	if body != nil {
		if err := os.WriteFile(markerPath, body, 0644); err != nil {
			return result, fmt.Errorf("%s now records kind %d for %s, but the marker in %s was not rewritten: %w. Run the same command again to finish",
				companionManifestPath, result.Assigned, name, result.File, err)
		}
	}
	return result, nil
}

var markerIDParam = regexp.MustCompile(`\bid=([0-9]+)`)

// entityMarkerOf 找出 raw 里标在结构体 typeName 上的 //roost:entity 标记，返回标记参数在 raw 里的起止位置。
func entityMarkerOf(raw []byte, typeName string) (start, end int, ok bool) {
	for _, loc := range entityMarkerPattern.FindAllSubmatchIndex(raw, -1) {
		if string(raw[loc[4]:loc[5]]) == typeName {
			return loc[2], loc[3], true
		}
	}
	return 0, 0, false
}

// markedKind 读 typeName 的标记上写的 Kind（id=）。
func markedKind(file string, raw []byte, typeName string) (int64, error) {
	if start, end, ok := entityMarkerOf(raw, typeName); ok {
		if match := markerIDParam.FindSubmatch(raw[start:end]); match != nil {
			if kind, err := strconv.ParseInt(string(match[1]), 10, 64); err == nil {
				return kind, nil
			}
		}
	}
	return 0, fmt.Errorf("%s has no //roost:entity marker with id=<n> on type %s", file, typeName)
}

// renumberMarker 把 typeName 的标记上的 id= 改成 kind，文件的其余部分原样保留。
func renumberMarker(file string, raw []byte, typeName string, kind int64) ([]byte, error) {
	start, end, ok := entityMarkerOf(raw, typeName)
	if !ok {
		return nil, fmt.Errorf("%s has no //roost:entity marker on type %s", file, typeName)
	}
	loc := markerIDParam.FindSubmatchIndex(raw[start:end])
	if loc == nil {
		return nil, fmt.Errorf("the //roost:entity marker of %s in %s has no id=<n>", typeName, file)
	}
	body := append([]byte{}, raw[:start+loc[2]]...)
	body = strconv.AppendInt(body, kind, 10)
	return append(body, raw[start+loc[3]:]...), nil
}
