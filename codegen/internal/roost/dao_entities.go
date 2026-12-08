package roost

import (
	"encoding/json"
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
}

// Kind 是存储身份的一部分：已经建出的完整 EntityID 带着它。清单里的号由 generate 在类型第一次出现时分配，
// 之后 generate 只沿用、不改写；要改只能走 roost id reassign。保留已移除声明的号和 Retired 里让出的号，
// 防止后加类型读取旧类型的实体。
type companionManifest struct {
	Version int                            `json:"version"`
	Kinds   map[string]companionAllocation `json:"kinds"`
	Retired []int64                        `json:"retired,omitempty"`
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
		if previous, ok := used[a.Kind]; ok {
			return m, fmt.Errorf("%s: kind %d allocated to both %s and %s", companionManifestPath, a.Kind, previous, name)
		}
		used[a.Kind] = name
	}
	return m, nil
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
		body, err := json.MarshalIndent(allocations, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, companionManifestPath), append(body, '\n'), 0644); err != nil {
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
// 说明不了历史上没跑过。主实体可能是后来才改到这个号上的，此前伴生用这个号存过数据、发过 EntityID。
// 改回声明，或用 roost id reassign 明确地给伴生换号，由人决定。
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
	var others, targets, readOn []string
	exact, unverified := false, false
	for _, use := range uses {
		if use.Kind != "entity" || use.ID != plan.allocation.Kind || use.File == plan.allocation.File || use.File == companionManifestPath {
			continue
		}
		switch {
		case use.File != principalFile:
			others = append(others, use.File)
		case use.Evidence == EvidencePerTarget:
			targets = append(targets, use.Targets...)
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
	case len(targets) > 0:
		return fmt.Errorf("%s is the value the kind constant of %s takes on %s; that target fails to compile with a duplicate case, while other build targets use a different value. %s", stored, principal, listTargets(targets), remedy)
	case unverified:
		source := "the id= written on its marker"
		if len(readOn) > 0 {
			source = "its kind constant as read on " + listTargets(readOn)
		}
		return fmt.Errorf("%s equals the kind of %s according to %s, but the constant could not be read as that value on every build target, so the clash is not confirmed. If the registry fails to compile with a duplicate case: %s", stored, principal, source, remedy)
	}
	return nil
}

// ReassignCompanionKind 给一个已在清单里的伴生换号，是改已落盘 Kind 的唯一入口（roost id reassign）。
// want 为 0 时取 ids.entity 范围里第一个空闲的号。让出的旧号记进清单的 retired，不再分给别的类型；
// 生成定义里的号一并改写，清单和定义保持一致。已经用旧号建出的 EntityID 不再指向这个伴生，旧号下的数据不迁移。
func ReassignCompanionKind(root string, m Manifest, daoName string, want int64) (previous, assigned int64, err error) {
	allocations, err := readCompanionManifest(root)
	if err != nil {
		return 0, 0, err
	}
	allocation, ok := allocations.Kinds[daoName]
	if !ok {
		var known []string
		for name := range allocations.Kinds {
			known = append(known, name)
		}
		sort.Strings(known)
		return 0, 0, fmt.Errorf("%s has no companion %s (it lists: %s)", companionManifestPath, daoName, strings.Join(known, ", "))
	}
	uses, err := ScanIDs(root)
	if err != nil {
		return 0, 0, err
	}
	used := map[int64]bool{allocation.Kind: true}
	for _, use := range uses {
		if use.Kind == "entity" {
			used[use.ID] = true
		}
	}
	space := m.IDs["entity"]
	assigned = want
	if assigned == 0 {
		for id := space.Min; id <= space.Max && id > 0; id++ {
			if !used[id] {
				assigned = id
				break
			}
		}
		if assigned == 0 {
			return 0, 0, fmt.Errorf("entity id space is exhausted or has no default range")
		}
	} else if used[assigned] {
		return 0, 0, fmt.Errorf("entity kind %d is taken, retired, or the kind %s already has", assigned, daoName)
	}
	if !idInConfiguredSpace(space, assigned) {
		return 0, 0, fmt.Errorf("entity kind %d is outside configured entity ranges", assigned)
	}

	definition := filepath.Join(root, filepath.FromSlash(allocation.File))
	body, readErr := os.ReadFile(definition)
	switch {
	case os.IsNotExist(readErr):
		body = nil
	case readErr != nil:
		return 0, 0, readErr
	case !strings.HasPrefix(string(body), "// Code generated by roost-codegen."):
		return 0, 0, fmt.Errorf("%s is not a generated companion definition", allocation.File)
	default:
		marker := regexp.MustCompile(`(//roost:entity[^\n]*\bid=)[0-9]+`)
		constant := regexp.MustCompile(`(const EntityKind\w+ entity\.EntityKind = )[0-9]+`)
		if len(marker.FindAll(body, -1)) != 1 || len(constant.FindAll(body, -1)) != 1 {
			return 0, 0, fmt.Errorf("%s does not look like a generated companion definition; run roost generate first", allocation.File)
		}
		body = marker.ReplaceAll(body, []byte("${1}"+strconv.FormatInt(assigned, 10)))
		body = constant.ReplaceAll(body, []byte("${1}"+strconv.FormatInt(assigned, 10)))
	}

	previous = allocation.Kind
	allocation.Kind = assigned
	allocations.Kinds[daoName] = allocation
	retired := false
	for _, kind := range allocations.Retired {
		retired = retired || kind == previous
	}
	if !retired {
		allocations.Retired = append(allocations.Retired, previous)
		sort.Slice(allocations.Retired, func(i, j int) bool { return allocations.Retired[i] < allocations.Retired[j] })
	}
	raw, err := json.MarshalIndent(allocations, "", "  ")
	if err != nil {
		return 0, 0, err
	}
	if err := os.WriteFile(filepath.Join(root, companionManifestPath), append(raw, '\n'), 0644); err != nil {
		return 0, 0, err
	}
	if body != nil {
		if err := os.WriteFile(definition, body, 0644); err != nil {
			return 0, 0, err
		}
	}
	return previous, assigned, nil
}

// listTargets 把构建目标列成一句话里放得下的长度。
func listTargets(targets []string) string {
	if len(targets) > 4 {
		targets = append(targets[:4:4], "...")
	}
	return strings.Join(targets, ", ")
}
