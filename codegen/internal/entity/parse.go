package entity

import (
	"errors"
	"fmt"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/marker"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Marker format: //roost:entity id=1 category=entity.EntityCategoryPlayer
var markerRe = marker.Regexp("entity", `\s+(.+)`)

// EntityDef holds parsed entity definition.
type EntityDef struct {
	Name string // struct name, e.g. "Player"
	// Kind 是标记上的 id=：这个实体的 EntityKind 取值，写进它的每个 EntityID。号只在标记上写这一处，
	// 接线文件按它声明常量 EntityKind，名字固定是 EntityKind<Name>，手写代码和别的生成物都引用这个常量。
	Kind       int64
	EntityKind string
	// Category 是写进生成代码的分类表达式：标记上的分类常量，或按标记上的数字写成的 entity.EntityCategory(n)。
	Category          string
	CompanionOf       string // 主实体结构体名；配对由工程总 registry 登记，子实体包不导入主实体包
	DeclaredCompanion bool   // DAO 声明生成的固定关系，不生成手工创建/挂接 helper。
	BusinessPool      string
	RemotePolicy      string // entity.RemotePolicy constant expression
	Lifetime          string // entity.EntityLifetime constant expression
	NoPersist         bool   // EntityBase AutoPersist returns false
	Sync              bool   // enable entity base sync by default
	SyncSet           bool   // the marker wrote sync= (false is then explicit, not a default)
	SyncNamespace     string // optional sync namespace (the wire routing key) for the generated builder
	SubjectPacker     string // optional observer-free SubjectSyncPacker factory expression
	Components        []ComponentField
	Daos              []DaoField
	SourceFile        string
	Imports           []ImportDef
	ExistingMethods   map[string]bool
	// ViewMethods：实体包里手写的、无参且返回 game/view 一个类型的方法（方法名 → view 类型名）。
	// 共用组件的接线文件用它声明 view 访问器（例如 func (e *Alliance) Activity() view.Activity），实体接口据此嵌入对应的 Holder。
	ViewMethods map[string]string
	// ViewAccessors / ViewImport：game/view 的访问器（view.go 的 applyViewAccessors 填写）。
	ViewAccessors []ViewAccessor
	ViewImport    string
	// HostMethods：view 的 <X>Holder 要求实体提供、生成器能直接写出的宿主方法（纯 DAO 交接，view.go 填写）。
	HostMethods []HostMethod
	// ManualHosts：宿主方法里生成器不写、要在实体包手写的那些（写进编译期断言上方的注释）。
	ManualHosts []ManualHost
	// ViewEntity：本次生成了 game/view/entity_<snake>.go，接线里写编译期断言 var _ view.<E>Entity = (*E)(nil)。
	ViewEntity bool
	RemoteBase bool // embeds entity.RemoteEntityBase
	// NoSnapshots: snapshots=none on a remote=managed entity — its commits
	// carry only the DAO writes, no Remote snapshot (no
	// _remote_entity_snapshots document, no L2 entry, no interest broadcast),
	// and nothing can read it as a //roost:mirror or a RemoteViewRef.
	NoSnapshots bool
	// SharedOwnership: ownership=shared on a remote=managed entity — every
	// entity of the kind is shared from its first claim: the claim inserts a
	// shared ownership record in one write (no exclusive claim followed by a
	// switch to shared), and the kind cannot leave shared mode. The generated
	// register<Entity>Entity calls entity.DeclareRemoteSharedKind.
	SharedOwnership bool
	// Preload: preload=startup. On a local entity (no remote=managed) the
	// startup preload loads this server's documents of the kind
	// (wiring/dataengine.LocalPreloadMod); every DAO must then be dbscope=sid.
	Preload bool
	// PreloadOrder is preload_order=<N> (0 when absent), written to
	// EntityBuilderParam.LoadPriority: smaller batches load first.
	PreloadOrder int
}

// ImportDef is an imported package referenced by generated code.
type ImportDef struct {
	Alias    string
	Path     string
	Explicit bool
}

// ComponentField is a component field in the entity struct.
type ComponentField struct {
	FieldName string // Go field name, e.g. "bag"
	TypeName  string // concrete type name, e.g. "*BagComponent" or "*bag.Component"
	// TypePkg 是组件类型所在包的导入路径；组件定义在实体包里（roost add component 的写法）时为空。
	TypePkg string
	// CompType 是组件类型号常量：实体包里的 "CompTypeBag"，或组件包里的 "bag.CompTypeBag"
	// （2026-11-16 起类型号、//roost:component 标记与 RegisterComponentFactory 放在组件包里）。
	CompType string
	// CompPkg 是 CompType 常量所在包的导入路径；常量在实体包里时为空。
	CompPkg    string
	Cold       bool // skip startup wiring; business code initializes on demand
	GetterName string
	// GetterType 是 <X>Comp() 的返回类型：一律是字段的具体类型（只给生成的接线与实体包内部用；
	// 别的包经 game/view 的 <X>Holder 拿组件）。
	GetterType string
}

// DaoField is a DAO field in the entity struct.
type DaoField struct {
	FieldName  string // Go field name, e.g. "dao"
	TypeName   string // concrete type name, e.g. "PlayerDao"
	TypePkg    string // package path if external
	CollName   string // collection name, e.g. "players"
	Cold       bool   // skip startup creation unless explicitly supplied
	GetterName string

	// NoCollection: the DAO is `//roost:dao nocoll` (detected from its
	// generated package by resolveNoCollectionDaos); it is keyed by
	// <Dao>RegistryKey instead of <Dao>Collection.
	NoCollection bool
}

// packageDefs is everything the generator reads from one package: entities
// (//roost:entity) and read-only mirror DTOs (//roost:mirror).
type packageDefs struct {
	Entities []EntityDef
	Mirrors  []MirrorDef
}

// parseDir scans all .go files in dir for entity markers.
func parseDir(dir string) ([]EntityDef, string, error) {
	defs, pkg, err := parsePackage(dir)
	return defs.Entities, pkg, err
}

// parsePackage scans all .go files in dir for entity and mirror markers.
func parsePackage(dir string) (packageDefs, string, error) {
	fset := token.NewFileSet()

	entries, err := os.ReadDir(dir)
	if err != nil {
		return packageDefs{}, "", err
	}

	var entities []EntityDef
	var mirrors []MirrorDef
	var pkg string
	type parsedFile struct {
		path    string
		content []byte
		ast     *ast.File
		imports map[string]ImportDef
	}
	var files []parsedFile
	methods := make(map[string]map[string]bool)
	viewMethods := make(map[string]map[string]string)

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		// Skip generated files
		if isGeneratedWireFile(entry.Name()) {
			continue
		}
		// Skip test files
		if strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}

		filePath := filepath.Join(dir, entry.Name())
		content, err := os.ReadFile(filePath)
		if err != nil {
			return packageDefs{}, "", err
		}

		f, err := parser.ParseFile(fset, filePath, content, parser.ParseComments)
		if err != nil {
			return packageDefs{}, "", fmt.Errorf("parse %s: %w", entry.Name(), err)
		}

		if pkg == "" {
			pkg = f.Name.Name
		}
		// //roost:listen 的选项拼错在这里就报出（不论包在不在生成工程里，事件登记见 event.go）。
		if err := marker.CheckFile(fset, f, marker.Listen); err != nil {
			return packageDefs{}, "", err
		}

		for recv, names := range collectViewMethods(f) {
			if viewMethods[recv] == nil {
				viewMethods[recv] = make(map[string]string)
			}
			for name, typ := range names {
				viewMethods[recv][name] = typ
			}
		}
		for recv, names := range collectMethods(f) {
			if methods[recv] == nil {
				methods[recv] = make(map[string]bool)
			}
			for name := range names {
				methods[recv][name] = true
			}
		}
		files = append(files, parsedFile{
			path:    filePath,
			content: content,
			ast:     f,
			imports: collectImports(f),
		})
	}

	for _, file := range files {
		// Find marker comments and their associated structs
		ents, err := extractEntities(fset, file.ast, file.content, file.path, file.imports, methods)
		if err != nil {
			return packageDefs{}, "", err
		}
		for i := range ents {
			ents[i].ViewMethods = viewMethods[ents[i].Name]
		}
		entities = append(entities, ents...)
		mirs, err := extractMirrors(fset, file.ast, file.path, file.imports)
		if err != nil {
			return packageDefs{}, "", err
		}
		mirrors = append(mirrors, mirs...)
	}

	return packageDefs{Entities: entities, Mirrors: mirrors}, pkg, nil
}

// extractEntities finds //roost:entity markers and extracts struct info.
func extractEntities(fset *token.FileSet, f *ast.File, content []byte, filePath string, importMap map[string]ImportDef, methods map[string]map[string]bool) ([]EntityDef, error) {
	var entities []EntityDef

	// Build line→comment map from marker comments
	type markerInfo struct {
		line     int
		params   map[string]string
		attached bool
	}
	var markers []*markerInfo

	for _, cg := range f.Comments {
		for _, c := range cg.List {
			matches := markerRe.FindStringSubmatch(c.Text)
			if matches == nil {
				continue
			}
			line := fset.Position(c.Pos()).Line
			params, err := parseMarkerParams(matches[1])
			if err != nil {
				return nil, fmt.Errorf("%s:%d: //roost:entity %w", filePath, line, err)
			}
			markers = append(markers, &markerInfo{line: line, params: params})
		}
	}

	if len(markers) == 0 {
		return nil, nil
	}

	// Find struct declarations
	for _, decl := range f.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.TYPE {
			continue
		}
		for _, spec := range genDecl.Specs {
			typeSpec, ok := spec.(*ast.TypeSpec)
			if !ok {
				continue
			}
			structType, ok := typeSpec.Type.(*ast.StructType)
			if !ok {
				continue
			}

			structLine := fset.Position(typeSpec.Pos()).Line

			// Check if there's a marker on the line before this struct
			for _, m := range markers {
				if m.line == structLine-1 || m.line == structLine-2 {
					m.attached = true
					ent := EntityDef{
						Name:              typeSpec.Name.Name,
						EntityKind:        "EntityKind" + typeSpec.Name.Name,
						CompanionOf:       m.params["companionOf"],
						DeclaredCompanion: filepath.Base(filePath) == "entity_declared.go",
						Category:          categoryExpression(m.params["category"], frameworkEntityName(f)),
						SourceFile:        filePath,
						ExistingMethods:   methods[typeSpec.Name.Name],
					}
					if err := validateMarkerValues(m.params); err != nil {
						return nil, fmt.Errorf("%s:%d: //roost:entity %w", filePath, m.line, err)
					}
					kind, err := markerKind(m.params)
					if err != nil {
						return nil, fmt.Errorf("%s:%d: //roost:entity on %s: %w", filePath, m.line, ent.Name, err)
					}
					ent.Kind = kind
					ent.RemotePolicy = parseRemoteParam(m.params["remote"])
					ent.NoSnapshots = m.params["snapshots"] == "none"
					ent.SharedOwnership = m.params["ownership"] == "shared"
					if pool := m.params["businessPool"]; pool != "" {
						if pool != "short" && pool != "long" {
							return nil, fmt.Errorf("invalid businessPool %q: want short or long", pool)
						}
						ent.BusinessPool = "entity.BusinessPoolShort"
						if pool == "long" {
							ent.BusinessPool = "entity.BusinessPoolLong"
						}
					}
					_, ent.Preload = m.params["preload"]
					// lifetime=resident 隐含 preload=startup（常驻实体起服时由本服的预加载载入），同一条 DAO 范围规则。
					if strings.EqualFold(strings.TrimSpace(m.params["lifetime"]), "resident") {
						ent.Preload = true
					}
					if raw, ok := m.params["preload_order"]; ok {
						order, err := strconv.Atoi(strings.TrimSpace(raw))
						if err != nil || order < 0 {
							return nil, fmt.Errorf("%s:%d: //roost:entity preload_order=%q is not a non-negative integer", filePath, m.line, raw)
						}
						ent.PreloadOrder = order
					}
					ent.NoPersist = parseBoolParam(m.params["noPersist"])
					ent.Lifetime = parseLifetimeParam(m.params["lifetime"], ent.NoPersist, ent.RemotePolicy)
					ent.Sync = parseBoolParam(m.params["sync"])
					_, ent.SyncSet = m.params["sync"]
					ent.SyncNamespace = m.params["syncNamespace"]
					ent.SubjectPacker = m.params["subjectPacker"]
					if _, retired := m.params["syncPacker"]; retired {
						return nil, fmt.Errorf("%s:%d: //roost:entity syncPacker is unsupported; use subjectPacker", filePath, m.line)
					}
					// subjectPacker 与 sync 的一致性在 run 里、access.player.self_sync 的缺省之后检查
					// （validateEntitySync）：开关打开时 Player 只写 subjectPacker= 也是完整的声明。

					ent.Components, ent.Daos = extractFields(structType, content, fset)
					ent.RemoteBase = hasRemoteEntityBase(structType)
					deriveAccessors(&ent)
					if err := resolveComponentPackages(&ent, importMap); err != nil {
						return nil, fmt.Errorf("%s: %w", filePath, err)
					}
					ent.Imports = collectEntityImports(ent, importMap)
					entities = append(entities, ent)
					break
				}
			}
		}
	}

	// A marker nothing claimed used to disappear without a trace: no wire
	// file, no error. Usually a doc comment pushed the struct more than two
	// lines away, or the marker sits above an interface or alias.
	for _, m := range markers {
		if !m.attached {
			return nil, fmt.Errorf("%s:%d: //roost:entity marker is not followed by a struct declaration (the `type X struct` line must be within two lines of the marker)", filePath, m.line)
		}
	}

	return entities, nil
}

// parseMarkerParams parses the entity marker's key=value pairs through the
// shared marker.Entity vocabulary and refuses anything else: a typo in a key
// (`remot=managed`) or a bare word (`noPersist`) used to be read as
// "parameter absent", which silently changes what gets generated.
func parseMarkerParams(s string) (map[string]string, error) {
	return marker.Entity.Parse(s)
}

// validateMarkerValues rejects values outside the spellings the parsers
// accept; each of them used to fall back to a default instead.
func validateMarkerValues(params map[string]string) error {
	if name, ok := params["companionOf"]; ok && (!token.IsIdentifier(name) || !ast.IsExported(name)) {
		return fmt.Errorf("companionOf=%q must name an exported entity struct in this project", name)
	}
	// Mirror 第 5 步：旧的 remote=mirror 只是元数据，生成的仍是可写 Entity；迁移到 //roost:mirror DTO。
	if v, ok := params["remote"]; ok && parseRemoteParam(v) == "entity.RemotePolicyMirror" {
		return errors.New(remoteMirrorMigration)
	}
	if v, ok := params["lifetime"]; ok && parseLifetimeParam(v, false, "") == "entity.EntityLifetimeMirrorCache" {
		return fmt.Errorf("lifetime=%s belongs to the retired remote=mirror entity: %s", v, remoteMirrorMigration)
	}
	if v, ok := params["remote"]; ok && parseRemoteParam(v) == "" {
		if parseBoolParam(v) || strings.EqualFold(strings.TrimSpace(v), "capable") {
			return fmt.Errorf(`remote=%q is no longer supported: lock order comes from the entity's category, so register the kind in a category (entity.EntityCategoryWorld / entity.EntityCategoryOther / ...) and use remote=none|managed`, v)
		}
		return fmt.Errorf(`remote=%q is not one of none|managed (a read-only mirror is a //roost:mirror DTO)`, v)
	}
	if v, ok := params["snapshots"]; ok {
		switch v {
		case "published":
		case "none":
			if parseRemoteParam(params["remote"]) != "entity.RemotePolicyManaged" {
				return errors.New(`snapshots=none applies to a remote=managed entity (only those publish Remote snapshots)`)
			}
		default:
			return fmt.Errorf(`snapshots=%q is not one of published|none`, v)
		}
	}
	if v, ok := params["ownership"]; ok {
		switch v {
		case "exclusive":
		case "shared":
			if parseRemoteParam(params["remote"]) != "entity.RemotePolicyManaged" {
				return errors.New(`ownership=shared applies to a remote=managed entity (only those have Remote ownership records)`)
			}
		default:
			return fmt.Errorf(`ownership=%q is not one of exclusive|shared`, v)
		}
	}
	if v, ok := params["category"]; ok && !validCategoryParam(v) {
		return fmt.Errorf(`category=%q is neither a category constant (e.g. entity.EntityCategoryOther) nor the number of a category of your own (1..254)`, v)
	}
	if v, ok := params["syncNamespace"]; ok {
		if err := validateSyncNamespaceParam(v); err != nil {
			return err
		}
	}
	if v, ok := params["lifetime"]; ok && !validLifetimeParam(v) {
		return fmt.Errorf(`lifetime=%q is not one of ephemeral|runtime_rebuild|persisted_hot_cold|resident|remote_managed`, v)
	}
	if strings.EqualFold(strings.TrimSpace(params["lifetime"]), "resident") &&
		(parseRemoteParam(params["remote"]) == "entity.RemotePolicyManaged" || parseBoolParam(params["noPersist"])) {
		return errors.New("lifetime=resident applies to a local stored entity (no remote=managed, no noPersist=true): it is preloaded from this server's database at startup and then stays in memory")
	}
	for _, key := range []string{"noPersist", "sync"} {
		if v, ok := params[key]; ok && !validBoolParam(v) {
			return fmt.Errorf(`%s=%q is not a boolean (true/false, yes/no, on/off, 1/0)`, key, v)
		}
	}
	return nil
}

func validBoolParam(v string) bool {
	switch strings.ToLower(v) {
	case "1", "t", "true", "yes", "y", "on", "0", "f", "false", "no", "n", "off":
		return true
	}
	return false
}

func validLifetimeParam(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "ephemeral", "runtime_rebuild", "runtime-rebuild", "rebuild", "persisted_hot_cold", "persisted-hot-cold", "hotcold", "hot_cold", "resident", "remote_managed", "remote-managed", "mirror_cache", "mirror-cache":
		return true
	}
	return false
}

func hasRemoteEntityBase(st *ast.StructType) bool {
	for _, field := range st.Fields.List {
		if len(field.Names) != 0 {
			continue
		}
		name := strings.TrimPrefix(exprToString(field.Type), "*")
		if name == "entity.RemoteEntityBase" || name == "RemoteEntityBase" {
			return true
		}
	}
	return false
}

func collectMethods(f *ast.File) map[string]map[string]bool {
	methods := make(map[string]map[string]bool)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || fn.Name == nil {
			continue
		}
		recv := receiverTypeName(fn.Recv.List[0].Type)
		if recv == "" {
			continue
		}
		if methods[recv] == nil {
			methods[recv] = make(map[string]bool)
		}
		methods[recv][fn.Name.Name] = true
	}
	return methods
}

// collectViewMethods 找出无参、只返回 view.<类型> 的方法（view 包按导入名 view 识别）。
func collectViewMethods(f *ast.File) map[string]map[string]string {
	out := make(map[string]map[string]string)
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 || fn.Name == nil || !fn.Name.IsExported() {
			continue
		}
		if fn.Type.Params != nil && len(fn.Type.Params.List) > 0 || fn.Type.Results == nil || len(fn.Type.Results.List) != 1 || len(fn.Type.Results.List[0].Names) > 1 {
			continue
		}
		sel, ok := fn.Type.Results.List[0].Type.(*ast.SelectorExpr)
		if !ok {
			continue
		}
		if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "view" {
			continue
		}
		recv := receiverTypeName(fn.Recv.List[0].Type)
		if recv == "" {
			continue
		}
		if out[recv] == nil {
			out[recv] = make(map[string]string)
		}
		out[recv][fn.Name.Name] = sel.Sel.Name
	}
	return out
}

func receiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return receiverTypeName(t.X)
	default:
		return ""
	}
}

func collectImports(f *ast.File) map[string]ImportDef {
	imports := make(map[string]ImportDef)
	for _, spec := range f.Imports {
		path := strings.Trim(spec.Path.Value, `"`)
		alias := filepath.Base(path)
		explicit := false
		if spec.Name != nil {
			alias = spec.Name.Name
			explicit = true
		}
		if alias == "_" || alias == "." {
			continue
		}
		imports[alias] = ImportDef{
			Alias:    alias,
			Path:     path,
			Explicit: explicit,
		}
	}
	return imports
}

func collectEntityImports(ent EntityDef, importMap map[string]ImportDef) []ImportDef {
	used := make(map[string]bool)
	add := func(expr string) {
		if alias := qualifier(expr); alias != "" {
			used[alias] = true
		}
	}

	add(ent.EntityKind)
	// The category constant may live in a business package that nothing else
	// in the generated file references. Go's import scope is per file, so the
	// source file importing it does not help; omitting it here generated a
	// file that used the package without importing it.
	add(ent.Category)
	add(ent.SyncNamespace)
	add(ent.SubjectPacker)
	for _, comp := range ent.Components {
		add(comp.CompType)
		add(comp.GetterType)
		if !comp.Cold {
			add(comp.TypeName)
		}
	}
	for _, dao := range ent.Daos {
		add(dao.TypeName)
	}

	out := make([]ImportDef, 0, len(used))
	for alias := range used {
		imp, ok := importMap[alias]
		if !ok {
			continue
		}
		if imp.Path == "github.com/tjbdwanghaibo/roost-core/framework/entity" {
			continue
		}
		out = append(out, imp)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Alias < out[j].Alias
	})
	return out
}

func qualifier(expr string) string {
	expr = strings.TrimLeft(expr, "*")
	if idx := strings.Index(expr, "."); idx > 0 {
		return expr[:idx]
	}
	return ""
}

func isGeneratedWireFile(name string) bool {
	return strings.HasPrefix(name, "gen_") || strings.HasSuffix(name, "_gen_wire.go") || strings.HasSuffix(name, eventGenSuffix)
}

// extractFields categorizes struct fields into components and DAOs.
func extractFields(st *ast.StructType, _ []byte, fset *token.FileSet) ([]ComponentField, []DaoField) {
	var comps []ComponentField
	var daos []DaoField

	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			continue // embedded field, skip
		}

		fieldName := field.Names[0].Name

		// Check struct tags
		tag := ""
		if field.Tag != nil {
			tag = field.Tag.Value
		}

		// Parse tags for component/dao markers
		if strings.Contains(tag, `comp:`) {
			comp := parseCompTag(fieldName, field.Type, tag, fset)
			if comp != nil {
				comps = append(comps, *comp)
			}
		} else if strings.Contains(tag, `dao:`) {
			dao := parseDaoTag(fieldName, field.Type, tag, fset)
			if dao != nil {
				daos = append(daos, *dao)
			}
		}
	}

	return comps, daos
}

// parseCompTag extracts component info from struct tag.
// Format: `comp:"CompTypeBag"`
func parseCompTag(fieldName string, fieldType ast.Expr, tag string, _ *token.FileSet) *ComponentField {
	compType := extractTagValue(tag, "comp")
	if compType == "" {
		return nil
	}
	parts := tagParts(compType)
	compType = parts[0]

	typeName := exprToString(fieldType)

	return &ComponentField{
		FieldName: fieldName,
		TypeName:  typeName,
		CompType:  compType,
		Cold:      tagHasOption(parts, "cold"),
	}
}

// parseDaoTag extracts DAO info from struct tag.
// Format: `dao:"players"`
func parseDaoTag(fieldName string, fieldType ast.Expr, tag string, _ *token.FileSet) *DaoField {
	collName := extractTagValue(tag, "dao")
	if collName == "" {
		return nil
	}
	parts := tagParts(collName)
	collName = parts[0]

	typeName := exprToString(fieldType)

	return &DaoField{
		FieldName: fieldName,
		TypeName:  typeName,
		CollName:  collName,
		Cold:      tagHasOption(parts, "cold"),
	}
}

func deriveAccessors(ent *EntityDef) {
	for i := range ent.Components {
		comp := &ent.Components[i]
		compName := componentNameFromCompType(comp.CompType)
		if compName == "" {
			continue
		}
		comp.GetterName = compName + "Comp"
		comp.GetterType = comp.TypeName
	}
	for i := range ent.Daos {
		dao := &ent.Daos[i]
		dao.GetterName = daoGetterName(ent.Name, dao.TypeName)
	}
}

// resolveComponentPackages 把 comp 标签与字段类型里的包名换成导入路径：组件包里的类型号与组件类型
// （comp:"bag.CompTypeBag"、*bag.Component）要从实体源文件的 import 找到包，事件扫描与类型号解析都按路径找目录。
func resolveComponentPackages(ent *EntityDef, importMap map[string]ImportDef) error {
	for i := range ent.Components {
		comp := &ent.Components[i]
		for _, ref := range []struct {
			expr string
			path *string
		}{{comp.CompType, &comp.CompPkg}, {comp.TypeName, &comp.TypePkg}} {
			alias := qualifier(ref.expr)
			if alias == "" {
				continue
			}
			imp, ok := importMap[alias]
			if !ok {
				return fmt.Errorf("entity %s field %s: %q names package %s, which this file does not import", ent.Name, comp.FieldName, ref.expr, alias)
			}
			*ref.path = imp.Path
		}
	}
	return nil
}

func componentNameFromCompType(compType string) string {
	name := lastTypeSegment(compType)
	return strings.TrimPrefix(name, "CompType")
}

func daoGetterName(entityName, typeName string) string {
	name := lastTypeSegment(derefType(typeName))
	if entityName != "" {
		name = strings.TrimPrefix(name, entityName)
	}
	if name == "" {
		return "Dao"
	}
	return name
}

func lastTypeSegment(typeName string) string {
	typeName = strings.TrimLeft(typeName, "*")
	if idx := strings.LastIndex(typeName, "."); idx >= 0 {
		return typeName[idx+1:]
	}
	return typeName
}

func tagParts(value string) []string {
	raw := strings.Split(value, ",")
	parts := make([]string, 0, len(raw))
	for _, part := range raw {
		part = strings.TrimSpace(part)
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) == 0 {
		return []string{""}
	}
	return parts
}

func tagHasOption(parts []string, option string) bool {
	for _, part := range parts[1:] {
		if strings.EqualFold(part, option) {
			return true
		}
	}
	return false
}

// extractTagValue extracts a value from a struct tag string.
func extractTagValue(tag, key string) string {
	// tag is like `comp:"value" dao:"value"`
	tag = strings.Trim(tag, "`")
	re := regexp.MustCompile(key + `:"([^"]*)"`)
	matches := re.FindStringSubmatch(tag)
	if len(matches) < 2 {
		return ""
	}
	return matches[1]
}

func parseBoolParam(v string) bool {
	switch strings.ToLower(v) {
	case "1", "t", "true", "yes", "y", "on":
		return true
	default:
		return false
	}
}

func parseRemoteParam(v string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "0", "f", "false", "no", "n", "off", "none":
		return "entity.RemotePolicyNone"
	case "managed":
		return "entity.RemotePolicyManaged"
	case "mirror":
		return "entity.RemotePolicyMirror"
	default:
		// "capable" and the boolean true spellings used to mean
		// entity.RemotePolicyCapable, which said only "put this kind in the
		// first lock rank". Lock order is the kind's category now, so the
		// value said nothing the category does not and was removed from the
		// framework. Rejected rather than silently mapped to none, because
		// none would change an existing entity's lock rank.
		return ""
	}
}

// markerKind 读标记上的 id=：实体的 Kind。它必须写，而且是 1..255 的十进制数（EntityKind 是 uint8，0 不是合法的 kind）。
func markerKind(params map[string]string) (int64, error) {
	raw, ok := params["id"]
	if !ok {
		return 0, errors.New("the marker has no id=. The id is the entity's kind, the number every EntityID built for the type carries; write id=<n> (roost id next entity gives a free one)")
	}
	kind, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || kind < 1 || kind > 255 {
		return 0, fmt.Errorf("id=%q is not an entity kind (a decimal number in 1..255)", raw)
	}
	return kind, nil
}

// validCategoryParam 接受两种写法：导出的常量名（可带包名），或一个 1..254 的十进制数（自己定的分类）。
// 值会原样写进生成的 Go 代码，带引号的串、带空格的表达式要在这里拦下，不留给使用方的编译器。
func validCategoryParam(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" {
		return false
	}
	if c := v[0]; c >= '0' && c <= '9' {
		n, err := strconv.ParseUint(v, 10, 8)
		return err == nil && n >= 1 && n <= 254 && strconv.FormatUint(n, 10) == v
	}
	name := v
	if idx := strings.Index(v, "."); idx >= 0 {
		qualifier := v[:idx]
		name = v[idx+1:]
		if !isGoIdent(qualifier) {
			return false
		}
	}
	if !isGoIdent(name) {
		return false
	}
	first := name[0]
	return first >= 'A' && first <= 'Z'
}

// categoryExpression 把标记上的 category= 换成生成代码里的表达式：数字写成 entity.EntityCategory(n)，
// 框架的分类常量写成 entity.<名字>。framework 是实体源文件给 framework/entity 起的名字，接线文件里固定叫 entity，
// 源文件用别名导入时要换过来；别的写法原样用。
func categoryExpression(v, framework string) string {
	v = strings.TrimSpace(v)
	if v != "" && v[0] >= '0' && v[0] <= '9' {
		return "entity.EntityCategory(" + v + ")"
	}
	if q := qualifier(v); q != "" && q == framework {
		return "entity" + v[len(q):]
	}
	return v
}

// frameworkEntityName 给出一个源文件里 roost-core 的 framework/entity 包叫什么；没有导入它时返回空。
func frameworkEntityName(f *ast.File) string {
	for _, spec := range f.Imports {
		if path, err := strconv.Unquote(spec.Path.Value); err != nil || path != "github.com/tjbdwanghaibo/roost-core/framework/entity" {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return "entity"
	}
	return ""
}

func isGoIdent(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9':
			if i == 0 {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func parseLifetimeParam(v string, noPersist bool, remotePolicy string) string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "ephemeral":
		return "entity.EntityLifetimeEphemeral"
	case "runtime_rebuild", "runtime-rebuild", "rebuild":
		return "entity.EntityLifetimeRuntimeRebuild"
	case "persisted_hot_cold", "persisted-hot-cold", "hotcold", "hot_cold":
		return "entity.EntityLifetimePersistedHotCold"
	case "resident":
		return "entity.EntityLifetimeResident"
	case "remote_managed", "remote-managed":
		return "entity.EntityLifetimeRemoteManaged"
	case "mirror_cache", "mirror-cache":
		return "entity.EntityLifetimeMirrorCache"
	}
	switch remotePolicy {
	case "entity.RemotePolicyManaged":
		return "entity.EntityLifetimeRemoteManaged"
	case "entity.RemotePolicyMirror":
		return "entity.EntityLifetimeMirrorCache"
	}
	if noPersist {
		return "entity.EntityLifetimeEphemeral"
	}
	return "entity.EntityLifetimePersistedHotCold"
}

// exprToString converts an AST expression to its string representation.
func exprToString(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprToString(t.X)
	case *ast.SelectorExpr:
		return exprToString(t.X) + "." + t.Sel.Name
	default:
		return fmt.Sprintf("%T", expr)
	}
}

// validateSyncNamespaceParam refuses the one spelling that used to be
// accepted and silently mean something else.
//
// syncNamespace takes a NAME or a package-qualified constant. A bare
// identifier is neither: it looks like a Go constant and was written out as
// the string of its own name, so `syncNamespace=SyncNamespacePlayer` would
// produce Namespace: "SyncNamespacePlayer" and every update of the entity
// would carry a routing key nobody chose. Nothing failed — not the generator,
// not the compiler — which is why this is a refusal and not a documentation
// note (the marker was then called syncTopic).
//
// What still passes: anything that cannot be mistaken for a constant (a
// lower-case or quoted literal) and anything that unambiguously is one (a
// qualified name).
func validateSyncNamespaceParam(v string) error {
	value := strings.TrimSpace(v)
	if value == "" || strings.ContainsAny(value, "\"'`") || strings.Contains(value, ".") {
		return nil
	}
	first := rune(value[0])
	if first < 'A' || first > 'Z' {
		return nil
	}
	for _, r := range value {
		if (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return nil
		}
	}
	return fmt.Errorf(`syncNamespace=%s is ambiguous: a bare identifier is written out as the literal %q, not as the constant's value. Write the namespace in quotes (syncNamespace="%s"), write it in lower case, or name a package-qualified constant (syncNamespace=pkg.%s)`, value, value, value, value)
}
