package roost

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tjbdwanghaibo/roost-core/codegen/internal/dao"
	entitygen "github.com/tjbdwanghaibo/roost-core/codegen/internal/entity"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/entityowner"
)

const declaredRuntimeMarker = "// DAO declarations supply runtime dependencies; roost generate refreshes this assembly."

// withDeclaredRuntime 只计算依赖，不创建实体、不改工程文件。普通视图只需要
// Mirror 能力；只有声明 managed 伴生的宿主才增加 Remote 写权限。
func (m Manifest) withDeclaredRuntime(root string) (Manifest, error) {
	m.declaredMods = nil
	m.declaredRuntime = false
	if !hasFeature(m, "dao") || !hasFeature(m, "entity") {
		return m, nil
	}
	defs, err := dao.ReadDeclarations(filepath.Join(root, dao.DefaultDefDir))
	if os.IsNotExist(err) {
		return m, nil
	}
	if err != nil {
		return m, fmt.Errorf("DAO runtime declarations: %w", err)
	}
	byName := make(map[string]dao.DaoDef, len(defs.Daos))
	needed := false
	for _, def := range defs.Daos {
		byName[def.Name] = def
		needed = needed || len(def.Relations) != 0 || daoDeclaresViews(def)
	}
	if !needed {
		return m, nil
	}
	entities, err := entitygen.Declarations(filepath.Join(root, "game"))
	if err != nil {
		return m, fmt.Errorf("DAO runtime entities: %w", err)
	}
	owners, err := entityowner.Entities(filepath.Join(root, "game"))
	if err != nil {
		return m, err
	}
	ownersByEntity := make(map[string]entityowner.Owned, len(owners))
	for _, owner := range owners {
		ownersByEntity[filepath.Join(owner.Dir, owner.Entity)] = owner
	}
	// 先固定未推导的服务能力，避免遍历顺序改变其他实体的候选宿主。
	baseMods := map[string][]string{}
	for _, name := range sortedServiceNames(m) {
		if m.Services[name].Framework != "" {
			continue
		}
		// 与正式 bootstrap 一致，shared_mods 也是当前服务已经具备的能力。
		mods, err := resolveMods(slices.Concat(m.SharedMods, effectiveServiceMods(m, name)))
		if err != nil {
			return m, err
		}
		if contains(mods, "nest") {
			baseMods[name] = mods
		}
	}
	m.declaredMods = map[string][]string{}
	anyViews := false
	for _, ent := range entities {
		owner := ownersByEntity[filepath.Join(filepath.Dir(ent.SourceFile), ent.Name)]
		// 生成子定义可能仍是上一次的结果；能力只从当前父 DAO 的关系声明推导。
		if owner.DeclaredCompanion {
			continue
		}
		views, managed, relations := false, false, false
		for _, field := range ent.Daos {
			// 只识别本工程正式 db 包中的定义，同名的外部 DAO 不能误触发装配。
			name, ok := projectDAOType(m.Project.Module, ent, field)
			if !ok {
				continue
			}
			def := byName[name]
			relations = relations || len(def.Relations) != 0
			views = views || daoDeclaresViews(def)
			for _, relation := range def.Relations {
				managed = managed || relation.Managed
				views = views || daoDeclaresViews(byName[relation.Target])
			}
		}
		if !views && !relations {
			continue
		}
		m.declaredRuntime = true
		anyViews = anyViews || views
		if views && (ent.NoPersist || ent.Lifetime == "entity.EntityLifetimeEphemeral" || ent.Lifetime == "entity.EntityLifetimeRuntimeRebuild") {
			return m, fmt.Errorf("entity %s declares remoteview but its lifetime does not persist; a Mirror is published from accepted persistent transactions", ent.Name)
		}
		hosts := 0
		for _, service := range sortedServiceNames(m) {
			mods, eligible := baseMods[service]
			if !eligible || (owner.Service != "" && owner.Service != service) {
				continue
			}
			hosts++
			if managed && !contains(mods, "remote_entity") {
				if contains(mods, "remote_mirror") {
					return m, fmt.Errorf("entity %s declares a managed companion in service %s, but that service explicitly selects read-only remote_mirror; remove that mod so the declaration can supply remote_entity", ent.Name, service)
				}
				m.declaredMods[service] = []string{"remote_entity"}
			} else if views && !contains(mods, "remote_entity") && !contains(mods, "remote_mirror") && !contains(m.declaredMods[service], "remote_entity") {
				m.declaredMods[service] = []string{"remote_mirror"}
			}
		}
		if hosts == 0 && (views || managed) {
			return m, fmt.Errorf("entity %s declares companion/view runtime capabilities but has no business service with Nest (service=%q)", ent.Name, owner.Service)
		}
	}
	// Nest 的视图请求可能运行在拥有者之外的业务服务。读取仍没有写能力，
	// 给这些服务装同一个只读客户端，业务无需为 RemoteViewRef 再接一遍 resolver。
	if anyViews {
		for service, mods := range baseMods {
			if !contains(mods, "remote_entity") && !contains(mods, "remote_mirror") && !contains(m.declaredMods[service], "remote_entity") {
				m.declaredMods[service] = []string{"remote_mirror"}
			}
		}
	}
	return m, nil
}

func daoDeclaresViews(def dao.DaoDef) bool {
	for _, field := range def.Fields {
		if len(field.RemoteViews) != 0 {
			return true
		}
	}
	return false
}

func projectDAOType(module string, ent entitygen.EntityDef, field entitygen.DaoField) (string, bool) {
	typeName := strings.TrimPrefix(field.TypeName, "*")
	alias, name, selected := strings.Cut(typeName, ".")
	if !selected {
		return typeName, field.TypePkg == module+"/db"
	}
	for _, imp := range ent.Imports {
		if imp.Alias == alias && imp.Path == module+"/db" {
			return name, true
		}
	}
	return name, field.TypePkg == module+"/db"
}

// refreshDeclaredRuntime 由正式 generate 调用：沿用项目同步的文件归属检查和
// 配置补缺规则，不覆盖业务已经填写的连接地址。取消声明后同步撤掉自动装配。
func refreshDeclaredRuntime(root string, m Manifest, out io.Writer) error {
	previous, err := os.ReadFile(filepath.Join(root, "internal/bootstrap/generated.go"))
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if !m.declaredRuntime && !strings.Contains(string(previous), declaredRuntimeMarker) {
		return nil
	}
	before := m
	before.declaredMods = nil
	for _, service := range sortedServiceNames(m) {
		if _, err := appendModConfigSections(root, before, m, service, out); err != nil {
			return err
		}
	}
	if _, err := refreshGeneratedShutdownConfigs(root, m.withEntityOwners(root)); err != nil {
		return err
	}
	_, err = syncManifest(root, m)
	return err
}
