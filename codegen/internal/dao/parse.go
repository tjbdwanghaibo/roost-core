package dao

import (
	"fmt"
	"github.com/tjbdwanghaibo/roost-core/codegen/internal/marker"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
)

var daoMarkerRe = marker.Regexp("dao", `\s+(.+)`)
var redisDaoMarkerRe = marker.Regexp("redisdao", `\s+(.+)`)

// Definitions holds all parsed DAO and nested struct definitions.
type Definitions struct {
	Daos      []DaoDef
	RedisDaos []RedisDaoDef
	Nested    []NestedDef

	// structs 是定义目录里全部文件声明的结构体。嵌套类型按它查，所以嵌套类型可以写在任何文件里，
	// 与文件名的字典序无关（resolveNestedDefs）。
	structs map[string]*ast.StructType
}

// maxDaoFields 是一个 DAO 的顶层字段数上限：脏位与同步掩码是 uint64，每个顶层字段占一位。
const maxDaoFields = 64

// DaoDef is a DAO struct definition.
type DaoDef struct {
	Name    string // struct name, e.g. "PlayerDao"
	Coll    string // collection name, e.g. "players"
	Db      string // logical database name, e.g. "game"
	DbScope string // global, sid, or boot (chosen by the process at startup, sid unless set)
	// Schema is the DAO's schema version, from `schema=` (1 when omitted).
	// 加载时必须与持久 schema 相等；框架不转换旧文档。
	Schema uint32
	// NoCollection is `//roost:dao nocoll`: an in-memory DAO with no
	// collection, no database and no storage path. Every field must be
	// nopersist; Coll, Db, DbScope and Schema stay empty.
	NoCollection bool
	Fields       []FieldDef
	Relations    []EntityRelation // 只描述数据归属，不占父 DAO 的存储字段或脏位。
}

// RedisDaoDef is a Redis DAO struct definition.
type RedisDaoDef struct {
	Name      string
	Mode      string
	Key       string
	KeyType   string
	Prefix    string
	Version   string
	TTL       string
	RedisName string
	Fields    []FieldDef
}

// NestedDef is a nested struct definition.
type NestedDef struct {
	Name   string
	Fields []FieldDef
}

// FieldDef describes a single field.
type FieldDef struct {
	Name      string
	TypeStr   string    // raw type string, e.g. "int32", "map[int64]*EquipInfo"
	Kind      FieldKind // classified type kind
	Tag       DaoTag    // parsed dao tag
	MapKey    string    // for map types: key type
	MapVal    string    // for map types: value type
	SliceElem string    // for slice types: element type
	IsPtr     bool      // whether the value type is pointer (map val or slice elem)
	// Key 是字段在文档里的键：持久字段的持久键、同步字段的 WireName、回滚快照里的键，三者是同一个。DAO 定义里
	// 写了 store:"x" 时是 x，DAO / 嵌套生成要求显式声明（DESIGN-TODO D13）。生成的持久文档结构体把它写成显式
	// bson 标签，模板里所有用到键的地方都取这个值，不再另行推导。
	Key string
	// KeyDeclared 表示 Key 来自 store 标签；StoreOptions 是标签逗号后的选项（只允许 omitempty），StoreSkip 是
	// store:"-"。后两者由 validateFieldKeys 检查，生成期报错而不是悄悄忽略。
	KeyDeclared  bool
	LegacyBSON   bool
	StoreOptions []string
	StoreSkip    bool
	RemoteViews  []string // 顶层字段所属的 Remote 只读投影，未声明不发布。
}

// OmitEmpty 报告字段的 store 标签带 omitempty：生成的文档结构体照样带上，整文档写入时零值不写出。
func (f FieldDef) OmitEmpty() bool {
	for _, option := range f.StoreOptions {
		if option == "omitempty" {
			return true
		}
	}
	return false
}

// IsBytes 报告字段是字节切片（[]byte / []uint8）。这类字段通常整段存一份不透明数据（如序列化好的 JSON），
// 生成器在按下标的切片 API 之外再给一个整体读取 GetXAll，返回副本。存储与同步仍按普通切片走（BSON binary），
// 格式不变。
func (f FieldDef) IsBytes() bool {
	return f.Kind == KindSlice && !f.IsPtr && (f.SliceElem == "byte" || f.SliceElem == "uint8")
}

// CopiesMapValue 报告 map 字段的值是元素为基本类型的切片（[]byte、[]int64 等；saga 原生步骤的回执
// SagaReceipts map[string][]byte 就是这种）。这类值是引用：生成的 GetX(key) / RangeX 交出副本、SetX 存下副本
// （嵌套类型的 SetX(map) 存每个值的副本），调用方手里的切片与 DAO 内部的切片从不共用底层数组——否则调用方改这块
// 内存就绕过 setter 改了 DAO：没有脏标记、不进 WAL 与同步、事务回滚也回不去。与字节切片字段的 GetXAll 同一规则。
//
// 只覆盖“一层切片、元素是基本类型”：浅拷贝就是完整副本。值是基本类型（按值传递）或嵌套类型指针（改动经嵌套类型自己
// 的 setter 标脏）的 map 不需要；其余引用形状（值是 map、指向非嵌套类型的指针、元素仍是引用的切片）浅拷贝不够，
// 由 validateReferenceShapes 在生成期拒绝。
func (f FieldDef) CopiesMapValue() bool {
	if f.Kind != KindMap || f.IsPtr {
		return false
	}
	elem, ok := strings.CutPrefix(f.MapVal, "[]")
	return ok && isBasicType(elem)
}

type FieldKind int

const (
	KindBasic  FieldKind = iota // 0: int, string, bool, float, etc.
	KindSlice                   // 1: []T
	KindMap                     // 2: map[K]V
	KindStruct                  // 3: nested struct value
)

type DaoTag struct {
	Persist bool
	Sync    bool
	Skip    bool // dao:"-"
	Map     string
	// Switches 是 tag 里写出的 persist / nopersist / sync / nosync 选项（按出现顺序），Written 是 dao tag 原文；
	// 只用于拒绝写在嵌套类型字段上的开关：那里没有字段级的持久 / 同步，写了也不生效。
	Switches []string
	Written  string
}

func parseDefDir(dir string) (*Definitions, error) {
	return readDefDir(dir, true)
}

func readDefDir(dir string, validateReferences bool) (*Definitions, error) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}

	defs := &Definitions{}

	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		if strings.HasPrefix(entry.Name(), "gen_") {
			continue
		}

		filePath := filepath.Join(dir, entry.Name())
		content, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}

		f, err := parser.ParseFile(fset, filePath, content, parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", entry.Name(), err)
		}

		// a misspelt key (`dbscop=sid`) used to fall back to
		// the default (the global database) without a word.
		if err := marker.CheckFile(fset, f, marker.Dao, marker.RedisDao); err != nil {
			return nil, err
		}
		if err := extractDefs(fset, f, defs); err != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), err)
		}
	}

	// 逐文件那一遍只认得本文件声明的结构体，结果取决于文件名顺序；全部解析完之后用全部结构体再认一遍。
	if err := resolveNestedDefs(defs, defs.structs); err != nil {
		return nil, err
	}
	for _, dao := range defs.Daos {
		if len(dao.Fields) > maxDaoFields {
			return nil, fmt.Errorf("dao %s has %d fields; a DAO holds at most %d top-level fields (the dirty and sync masks are uint64, one bit per field). Group related fields into a nested struct: it takes one bit and its sub-fields still persist and sync incrementally", dao.Name, len(dao.Fields), maxDaoFields)
		}
	}
	// 全部文件解析完再查：“是不是嵌套类型”以最终的嵌套类型集合为准，与生成时 isNestedType 看到的一致。
	if validateReferences {
		if err := validateReferenceShapes(defs); err != nil {
			return nil, err
		}
	}
	if err := validateNestedFieldSwitches(defs); err != nil {
		return nil, err
	}
	if err := validateEntityRelations(defs); err != nil {
		return nil, err
	}
	return defs, nil
}

// validateNestedFieldSwitches 拒绝写在嵌套类型字段上的 persist / nopersist / sync / nosync。
//
// 持久与同步只按 DAO 顶层字段决定：顶层字段的脏位决定落库与下发，嵌套类型的全部字段随它整体落库、整体编进同步补丁
// （嵌套的同步消息与持久路径都不看字段开关）。这些开关写在嵌套字段上曾被接受却不生效——标了 nosync 的内部账本照样
// 发给客户端——所以在解析期报错，给出改法：把这部分状态拆进另一个嵌套类型，挂到单独的顶层字段上，在顶层字段写开关。
// 不改开关的 map= 与整字段排除的 "-" 照常可用。
func validateNestedFieldSwitches(defs *Definitions) error {
	for _, nested := range defs.Nested {
		for _, field := range nested.Fields {
			if len(field.Tag.Switches) == 0 {
				continue
			}
			return fmt.Errorf("nested struct %s field %s: dao:%q is not supported on a nested struct's field: persistence and sync are decided per top-level DAO field, "+
				"and every field of a nested struct is stored and synced with it; move the field into its own nested struct held by a separate top-level DAO field "+
				"and write dao:%q on that top-level field (dao:\"-\" and map= stay allowed on nested fields)",
				nested.Name, field.Name, field.Tag.Written, strings.Join(field.Tag.Switches, ","))
		}
	}
	return nil
}

// referenceShapeAdvice 是被拒形状统一给出的改法：生成的取值方法对这些写法交出的值要么是值本身、要么是副本、要么是
// 改动经嵌套类型自己 setter 标脏的嵌套类型指针。
const referenceShapeAdvice = "use []byte, a slice of a basic type, a basic type, or a pointer to a nested struct (*T, []*T, map[K]*T); " +
	"the generated accessors hand such a value out without copying it, so a caller changing it would change the DAO behind its setters " +
	"(no dirty mark, no WAL or sync, not undone by a rollback)"

// validateReferenceShapes 在生成期拒绝取值方法会与调用方共用内存的引用形状（维护者 2026-10-30 决定 A）。生成的 Get / Range
// 原样交出内部的值、Set / Add 原样存下调用方的值，只有 []byte 的 GetXAll 与 map 的 []<基本类型> 值收发副本（一层切片、
// 元素是基本类型，浅拷贝就是完整副本）；嵌套类型指针的改动经嵌套类型自己的 setter 标脏。其余引用形状里调用方改手里的值就
// 绕过 setter 改了 DAO，所以一律报错，不生成深拷贝。
//
// 只查 Mongo DAO（含 nocoll）与它们引用的嵌套类型：Redis DAO 按整个值读写，没有字段 setter。判定按语法：命名类型的底层
// 是切片 / map 时认不出（与生成器其余部分一样，只认识写在定义里的形状）。
func validateReferenceShapes(defs *Definitions) error {
	for _, dao := range defs.Daos {
		for _, field := range dao.Fields {
			if problem := referenceShapeProblem(defs, field); problem != "" {
				return fmt.Errorf("dao %s field %s (%s): %s; %s", dao.Name, field.Name, field.TypeStr, problem, referenceShapeAdvice)
			}
		}
	}
	for _, nested := range defs.Nested {
		for _, field := range nested.Fields {
			if problem := referenceShapeProblem(defs, field); problem != "" {
				return fmt.Errorf("nested struct %s field %s (%s): %s; %s", nested.Name, field.Name, field.TypeStr, problem, referenceShapeAdvice)
			}
		}
	}
	return nil
}

// referenceShapeProblem 说明字段为什么是不允许的引用形状，允许时返回空串。允许：基本类型；嵌套类型值与嵌套类型指针；
// 元素是基本类型或嵌套类型（指针）的切片；值是基本类型、嵌套类型（指针）或基本类型切片的 map。
func referenceShapeProblem(defs *Definitions, f FieldDef) string {
	switch f.Kind {
	case KindBasic:
		if f.IsPtr {
			return "a pointer to " + stripPtr(f.TypeStr) + " (Get hands out the DAO's own pointer and Set compares pointers, not values); store the value itself"
		}
	case KindStruct:
		if f.IsPtr && !isNestedType(defs, f.TypeStr) {
			return "a pointer to " + stripPtr(f.TypeStr) + ", which is not a nested struct of these definitions"
		}
	case KindSlice:
		if f.IsPtr && !isNestedType(defs, f.SliceElem) {
			return "the slice's elements are pointers to " + f.SliceElem + ", which is not a nested struct of these definitions"
		}
		if !f.IsPtr && isReferenceTypeExpr(f.SliceElem) {
			return "the slice's elements are " + f.SliceElem + ", themselves references that Get / Range / Add share with the caller"
		}
	case KindMap:
		if f.IsPtr && !isNestedType(defs, f.MapVal) {
			return "the map's values are pointers to " + f.MapVal + ", which is not a nested struct of these definitions"
		}
		if f.IsPtr {
			return ""
		}
		if strings.HasPrefix(f.MapVal, "map[") {
			return "the map's values are maps that Get / Range / Set share with the caller"
		}
		if elem, ok := strings.CutPrefix(f.MapVal, "[]"); ok && !f.CopiesMapValue() {
			return "the map's values are slices whose elements are " + elem + ", so a copy of the slice still shares them"
		}
	}
	return ""
}

// isReferenceTypeExpr 报告 exprString 写出的类型是切片、map 或指针。定长数组按值复制，不算。
func isReferenceTypeExpr(typeStr string) bool {
	return strings.HasPrefix(typeStr, "[]") || strings.HasPrefix(typeStr, "map[") || strings.HasPrefix(typeStr, "*")
}

func extractDefs(fset *token.FileSet, f *ast.File, defs *Definitions) error {
	// Collect all struct definitions in the file
	allStructs := make(map[string]*ast.StructType)

	// Collect DAO markers: line → params
	type daoMarker struct {
		line     int
		params   map[string]string
		flags    map[string]bool
		consumed bool
	}
	var markers []daoMarker
	var redisMarkers []daoMarker

	for _, cg := range f.Comments {
		for _, c := range cg.List {
			// A marker prefix without valid parameters is a mistake the
			// author must hear about: a silently ignored marker means a DAO
			// that silently does not persist.
			if rest, ok := marker.Cut(c.Text, "dao"); ok && strings.TrimSpace(rest) == "" {
				return fmt.Errorf("line %d: //roost:dao marker is missing parameters (want e.g. //roost:dao coll=heroes db=game)", fset.Position(c.Pos()).Line)
			}
			if rest, ok := marker.Cut(c.Text, "redisdao"); ok && strings.TrimSpace(rest) == "" {
				return fmt.Errorf("line %d: //roost:redisdao marker is missing parameters (want e.g. //roost:redisdao mode=ref-hmap key=... prefix=...)", fset.Position(c.Pos()).Line)
			}
			if m := daoMarkerRe.FindStringSubmatch(c.Text); m != nil {
				markers = append(markers, daoMarker{
					line:   fset.Position(c.Pos()).Line,
					params: parseKV(m[1]),
					flags:  parseFlags(m[1]),
				})
			}
			if m := redisDaoMarkerRe.FindStringSubmatch(c.Text); m != nil {
				redisMarkers = append(redisMarkers, daoMarker{
					line:   fset.Position(c.Pos()).Line,
					params: parseKV(m[1]),
				})
			}
		}
	}

	// First pass: collect all struct names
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
			allStructs[typeSpec.Name.Name] = structType
			if defs.structs == nil {
				defs.structs = make(map[string]*ast.StructType)
			}
			defs.structs[typeSpec.Name.Name] = structType
		}
	}

	// Second pass: find DAO structs by marker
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
			// A marker binds when directly adjacent (the historical 1-2 line
			// rule) or anywhere inside the declaration's doc comment group,
			// so ordinary doc comments between marker and struct are legal.
			docStart := structLine
			if typeSpec.Doc != nil {
				docStart = fset.Position(typeSpec.Doc.Pos()).Line
			} else if genDecl.Doc != nil {
				docStart = fset.Position(genDecl.Doc.Pos()).Line
			}
			binds := func(line int) bool {
				return line == structLine-1 || line == structLine-2 || (line >= docStart && line < structLine)
			}

			for i := range markers {
				m := &markers[i]
				if !binds(m.line) {
					continue
				}
				// A marker can never intend two structs: a grouped type
				// declaration with one marker on the group would silently
				// write every struct into the same collection.
				if m.consumed {
					return fmt.Errorf("line %d: //roost:dao marker binds to multiple structs; grouped type declarations need one marker directly above each struct", m.line)
				}
				m.consumed = true

				noCollection, err := noCollectionParam(m.params, m.flags)
				if err != nil {
					return fmt.Errorf("line %d: //roost:dao on %s: %w", m.line, typeSpec.Name.Name, err)
				}
				if !noCollection && (m.params["coll"] == "" || m.params["db"] == "") {
					return fmt.Errorf("line %d: //roost:dao on %s requires coll= and db= (or nocoll for an in-memory DAO whose fields are all nopersist)", m.line, typeSpec.Name.Name)
				}
				fields, err := extractFieldDefs(structType)
				if err != nil {
					return fmt.Errorf("dao %s: %w", typeSpec.Name.Name, err)
				}
				relations, err := extractEntityRelations(structType)
				if err != nil {
					return fmt.Errorf("dao %s: %w", typeSpec.Name.Name, err)
				}
				if noCollection {
					defs.Daos = append(defs.Daos, DaoDef{
						Name:         typeSpec.Name.Name,
						NoCollection: true,
						Fields:       fields,
						Relations:    relations,
					})
					break
				}
				dbScope := m.params["dbscope"]
				if dbScope == "" {
					dbScope = "global"
				}
				if err := validateDatabaseName(m.params["db"]); err != nil {
					return fmt.Errorf("line %d: //roost:dao on %s: db=%s is the logical database name: %w", m.line, typeSpec.Name.Name, m.params["db"], err)
				}
				schema, err := parseSchemaParam(m.params["schema"])
				if err != nil {
					return fmt.Errorf("line %d: //roost:dao on %s: %w", m.line, typeSpec.Name.Name, err)
				}
				defs.Daos = append(defs.Daos, DaoDef{
					Name:      typeSpec.Name.Name,
					Coll:      m.params["coll"],
					Db:        m.params["db"],
					DbScope:   dbScope,
					Schema:    schema,
					Fields:    fields,
					Relations: relations,
				})
				break
			}
			for i := range redisMarkers {
				m := &redisMarkers[i]
				if !binds(m.line) {
					continue
				}
				if m.consumed {
					return fmt.Errorf("line %d: //roost:redisdao marker binds to multiple structs; grouped type declarations need one marker directly above each struct", m.line)
				}
				m.consumed = true

				if m.params["key"] == "" || m.params["prefix"] == "" {
					return fmt.Errorf("line %d: //roost:redisdao on %s requires key= and prefix=", m.line, typeSpec.Name.Name)
				}
				fields, err := extractFieldDefs(structType)
				if err != nil {
					return fmt.Errorf("redis dao %s: %w", typeSpec.Name.Name, err)
				}
				if relations, err := extractEntityRelations(structType); err != nil || len(relations) > 0 {
					return fmt.Errorf("redis dao %s: entity relations belong on a Mongo DAO", typeSpec.Name.Name)
				}
				keyType := m.params["key_type"]
				if keyType == "" {
					keyType = resolveFieldPathType(structType, allStructs, m.params["key"])
				}
				mode := m.params["mode"]
				if mode == "" {
					mode = "ref-hmap"
				}
				defs.RedisDaos = append(defs.RedisDaos, RedisDaoDef{
					Name:      typeSpec.Name.Name,
					Mode:      mode,
					Key:       m.params["key"],
					KeyType:   keyType,
					Prefix:    m.params["prefix"],
					Version:   m.params["version"],
					TTL:       m.params["ttl"],
					RedisName: m.params["name"],
					Fields:    fields,
				})
				break
			}
		}
	}

	// An unbound marker is never intent-free: it marks a struct that will
	// silently not persist. Fail instead of generating a partial result.
	for _, m := range markers {
		if !m.consumed {
			return fmt.Errorf("line %d: //roost:dao marker is not attached to a struct (it must be adjacent to, or inside the doc comment of, a struct type declaration)", m.line)
		}
	}
	for _, m := range redisMarkers {
		if !m.consumed {
			return fmt.Errorf("line %d: //roost:redisdao marker is not attached to a struct (it must be adjacent to, or inside the doc comment of, a struct type declaration)", m.line)
		}
	}

	return resolveNestedDefs(defs, allStructs)
}

// resolveNestedDefs 从全部 DAO 的字段出发，广度优先找出它们引用的嵌套结构体（连同嵌套类型再引用的），
// 按发现顺序追加到 defs.Nested；structs 是这一遍认得的结构体。
//
// 调用两种：每解析完一个文件用该文件自己的结构体调一次（这是原有的发现顺序，生成物里嵌套类型的
// 排列由它决定，保持不变）；全部文件解析完再用 defs.structs 调一次，补上逐文件那一遍认不到的——
// 定义在排在 DAO 文件之前的文件里的嵌套类型，以及跨文件互相引用的嵌套类型。
func resolveNestedDefs(defs *Definitions, structs map[string]*ast.StructType) error {
	nestedNames := make(map[string]bool)
	for _, nested := range defs.Nested {
		nestedNames[nested.Name] = true
	}
	var queue []string
	for _, dao := range defs.Daos {
		for _, field := range dao.Fields {
			if name := resolveNestedName(field); name != "" {
				queue = append(queue, name)
			}
		}
	}
	// 已认出的嵌套类型引用的类型也要再看一遍：它们可能定义在当时还没解析到的文件里。
	for _, nested := range defs.Nested {
		for _, field := range nested.Fields {
			if name := resolveNestedName(field); name != "" {
				queue = append(queue, name)
			}
		}
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if nestedNames[name] {
			continue
		}
		st, ok := structs[name]
		if !ok {
			continue
		}
		nestedNames[name] = true
		if relations, err := extractEntityRelations(st); err != nil || len(relations) > 0 {
			return fmt.Errorf("nested struct %s: entity relations belong on a top-level DAO", name)
		}
		nestedFields, err := extractFieldDefs(st)
		if err != nil {
			return fmt.Errorf("nested struct %s: %w", name, err)
		}
		defs.Nested = append(defs.Nested, NestedDef{
			Name:   name,
			Fields: nestedFields,
		})
		for _, field := range nestedFields {
			if next := resolveNestedName(field); next != "" && !nestedNames[next] {
				queue = append(queue, next)
			}
		}
	}
	return nil
}

// resolveNestedName returns the struct type name if the field references a nested struct.
func resolveNestedName(f FieldDef) string {
	switch f.Kind {
	case KindStruct:
		return stripPtr(f.TypeStr)
	case KindMap:
		if f.IsPtr {
			return f.MapVal
		}
		if !isBasicType(f.MapVal) {
			return f.MapVal
		}
	case KindSlice:
		if f.IsPtr {
			return f.SliceElem
		}
		if !isBasicType(f.SliceElem) {
			return f.SliceElem
		}
	}
	return ""
}

func stripPtr(s string) string {
	if len(s) > 0 && s[0] == '*' {
		return s[1:]
	}
	return s
}

func extractFieldDefs(st *ast.StructType) ([]FieldDef, error) {
	var fields []FieldDef

	for _, field := range st.Fields.List {
		if relation, err := parseEntityRelation(field); err != nil {
			return nil, err
		} else if relation != nil {
			continue
		}
		views, err := parseRemoteViewTag(field.Tag)
		if err != nil {
			return nil, err
		}
		if len(views) > 0 && (len(field.Names) != 1 || !ast.IsExported(field.Names[0].Name)) {
			return nil, fmt.Errorf("remoteview requires one exported named field")
		}
		if len(field.Names) == 0 {
			continue // embedded (e.g. dataengine.DirtyHook), skip
		}

		name := field.Names[0].Name
		// Skip unexported and internal fields
		if !ast.IsExported(name) {
			continue
		}

		typeStr := exprString(field.Type)
		tag, err := parseDaoTag(field.Tag)
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", name, err)
		}

		if tag.Skip {
			if len(views) > 0 {
				return nil, fmt.Errorf("field %s: remoteview cannot be combined with dao:\"-\"", name)
			}
			continue
		}

		if len(field.Names) != 1 {
			return nil, fmt.Errorf("field %s: use one named field per declaration, with an independent store key", name)
		}

		fd := FieldDef{
			Name:        name,
			TypeStr:     typeStr,
			Tag:         tag,
			RemoteViews: views,
		}
		applyStoreTag(&fd, field.Tag)

		if err := classifyField(&fd, field.Type); err != nil {
			return nil, fmt.Errorf("field %s: %w", name, err)
		}
		if fd.Kind == KindMap && fd.Tag.Map == "" {
			fd.Tag.Map = "small"
		}
		fields = append(fields, fd)
	}

	return fields, nil
}

// classifyField maps the field's syntax to a generation kind. Shapes the
// templates cannot generate correct code for are rejected here: format.Source
// only guarantees syntax, so anything that slips through would surface as a
// compile error in the downstream project instead of at generation time.
func classifyField(fd *FieldDef, expr ast.Expr) error {
	switch t := expr.(type) {
	case *ast.MapType:
		fd.Kind = KindMap
		fd.MapKey = exprString(t.Key)
		val := t.Value
		if star, ok := val.(*ast.StarExpr); ok {
			fd.IsPtr = true
			fd.MapVal = exprString(star.X)
		} else {
			fd.MapVal = exprString(val)
		}
	case *ast.ArrayType:
		if t.Len != nil {
			return fmt.Errorf("unsupported type %s: fixed-size arrays are not supported, use a slice or exclude the field with dao:\"-\"", exprString(expr))
		}
		fd.Kind = KindSlice
		elem := t.Elt
		if star, ok := elem.(*ast.StarExpr); ok {
			fd.IsPtr = true
			fd.SliceElem = exprString(star.X)
		} else {
			fd.SliceElem = exprString(elem)
		}
	case *ast.Ident:
		if isBasicType(t.Name) {
			fd.Kind = KindBasic
		} else {
			fd.Kind = KindStruct
		}
	case *ast.StarExpr:
		fd.IsPtr = true
		ident, ok := t.X.(*ast.Ident)
		if !ok {
			return fmt.Errorf("unsupported type %s: only pointers to named local types are supported, exclude the field with dao:\"-\" if it must stay", exprString(expr))
		}
		if isBasicType(ident.Name) {
			fd.Kind = KindBasic
		} else {
			fd.Kind = KindStruct
		}
	case *ast.SelectorExpr:
		fd.Kind = KindStruct
	default:
		return fmt.Errorf("unsupported type %s: exclude the field with dao:\"-\" if it must stay", exprString(expr))
	}
	return nil
}

var daoTagRe = regexp.MustCompile(`dao:"([^"]*)"`)

// persist 与 sync 分别默认开启；只有 nopersist / nosync 才关闭相应能力。
// 辅助选项（如 map=fast）不改变这两个默认值；显式开关相互矛盾时仍拒绝。
func parseDaoTag(tag *ast.BasicLit) (DaoTag, error) {
	if tag == nil {
		return DaoTag{Persist: true, Sync: true}, nil // default
	}

	raw := strings.Trim(tag.Value, "`")
	m := daoTagRe.FindStringSubmatch(raw)
	if m == nil {
		return DaoTag{Persist: true, Sync: true}, nil // no dao tag = default
	}

	return ParseFieldOptions(m[1])
}

// ParseFieldOptions 解析 dao 字段选项；模块安装清单复用这里的规则，避免与 Go tag 分歧。
func ParseFieldOptions(val string) (DaoTag, error) {
	if val == "-" {
		return DaoTag{Skip: true}, nil
	}
	if strings.TrimSpace(val) == "" {
		return DaoTag{Persist: true, Sync: true}, nil
	}

	parts := strings.Split(val, ",")
	dt := DaoTag{Persist: true, Sync: true, Written: val}
	var persist, noPersist, sync, noSync bool
	for _, p := range parts {
		p = strings.TrimSpace(p)
		switch {
		case p == "persist":
			persist = true
			dt.Switches = append(dt.Switches, p)
		case p == "nopersist":
			noPersist = true
			dt.Switches = append(dt.Switches, p)
		case p == "sync":
			sync = true
			dt.Switches = append(dt.Switches, p)
		case p == "nosync":
			noSync = true
			dt.Switches = append(dt.Switches, p)
		case p == "map=small" || p == "map=fast" || p == "map=sharded":
			dt.Map = strings.TrimPrefix(p, "map=")
		case strings.HasPrefix(p, "map="):
			return DaoTag{}, fmt.Errorf("dao tag has unknown map mode %q (valid: small, fast, sharded)", p)
		default:
			return DaoTag{}, fmt.Errorf("dao tag has unknown option %q (valid: persist, nopersist, sync, nosync, map=small|fast|sharded, -)", p)
		}
	}
	if persist && noPersist {
		return DaoTag{}, fmt.Errorf("dao tag states both persist and nopersist")
	}
	if sync && noSync {
		return DaoTag{}, fmt.Errorf("dao tag states both sync and nosync")
	}
	dt.Persist, dt.Sync = !noPersist, !noSync
	return dt, nil
}

func parseKV(s string) map[string]string {
	params := make(map[string]string)
	for _, p := range strings.Fields(s) {
		kv := strings.SplitN(p, "=", 2)
		if len(kv) == 2 {
			params[kv[0]] = kv[1]
		}
	}
	return params
}

// parseFlags collects the bare words of a marker (tokens without "="). Only
// `nocoll` means anything to //roost:dao; other bare words keep their
// historical "ignored" behavior.
func parseFlags(s string) map[string]bool {
	flags := make(map[string]bool)
	for _, p := range strings.Fields(s) {
		if !strings.Contains(p, "=") {
			flags[p] = true
		}
	}
	return flags
}

// noCollectionStorageKeys are the marker keys that describe storage. A nocoll
// DAO never writes anywhere, so naming a collection, database, scope or schema
// for it is a contradiction, not a default to ignore.
var noCollectionStorageKeys = []string{"coll", "db", "dbscope", "schema"}

// noCollectionParam reads `nocoll`. It is a bare flag: `nocoll=true` is
// refused so that no spelling of it can look like a collection name, and it
// may not appear next to any key that describes storage.
func noCollectionParam(params map[string]string, flags map[string]bool) (bool, error) {
	if value, ok := params["nocoll"]; ok {
		return false, fmt.Errorf("nocoll is a bare flag, write //roost:dao nocoll (got nocoll=%s)", value)
	}
	if !flags["nocoll"] {
		return false, nil
	}
	var conflicts []string
	for _, key := range noCollectionStorageKeys {
		if _, ok := params[key]; ok {
			conflicts = append(conflicts, key+"=")
		}
	}
	if len(conflicts) > 0 {
		return false, fmt.Errorf("nocoll declares a DAO without a collection, but the marker also has %s; remove them (they describe storage this DAO never writes) or drop nocoll", strings.Join(conflicts, ", "))
	}
	return true, nil
}

func resolveFieldPathType(root *ast.StructType, allStructs map[string]*ast.StructType, path string) string {
	if root == nil || path == "" {
		return ""
	}
	parts := strings.Split(path, ".")
	current := root
	for i, part := range parts {
		field := findStructField(current, part)
		if field == nil {
			return ""
		}
		if i == len(parts)-1 {
			return exprString(field.Type)
		}
		nextName := stripPtr(exprString(field.Type))
		if idx := strings.LastIndex(nextName, "."); idx >= 0 {
			return ""
		}
		next, ok := allStructs[nextName]
		if !ok {
			return ""
		}
		current = next
	}
	return ""
}

func findStructField(st *ast.StructType, name string) *ast.Field {
	if st == nil {
		return nil
	}
	for _, field := range st.Fields.List {
		for _, fieldName := range field.Names {
			if fieldName.Name == name {
				return field
			}
		}
	}
	return nil
}

func isBasicType(name string) bool {
	switch name {
	case "bool", "byte", "rune",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64",
		"float32", "float64",
		"string":
		return true
	}
	return false
}

func isIntegerType(name string) bool {
	switch name {
	case "byte", "rune",
		"int", "int8", "int16", "int32", "int64",
		"uint", "uint8", "uint16", "uint32", "uint64", "uintptr":
		return true
	}
	return false
}

func exprString(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return "*" + exprString(t.X)
	case *ast.SelectorExpr:
		return exprString(t.X) + "." + t.Sel.Name
	case *ast.MapType:
		return "map[" + exprString(t.Key) + "]" + exprString(t.Value)
	case *ast.ArrayType:
		if t.Len == nil {
			return "[]" + exprString(t.Elt)
		}
		return fmt.Sprintf("[%s]%s", exprString(t.Len), exprString(t.Elt))
	case *ast.BasicLit:
		return t.Value
	default:
		return "any"
	}
}

// parseSchemaParam reads `schema=`. Absent means 1 — the version every
// definition has always had, so omitting it changes nothing.
//
// Zero and malformed values are rejected; schema versions must be explicit positive numbers.
func parseSchemaParam(value string) (uint32, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 1, nil
	}
	parsed, err := strconv.ParseUint(value, 10, 32)
	if err != nil || parsed == 0 {
		return 0, fmt.Errorf("schema=%q is not a positive version number", value)
	}
	return uint32(parsed), nil
}

// applyStoreTag 读取 store:"name,opts"，由 validateFieldKeys 拒绝缺失、非法选项和旧 bson 声明。
// 默认 Key 仅供 Redis 包装器沿用；Mongo / 内存 DAO 和嵌套类型必须有 KeyDeclared。
func applyStoreTag(fd *FieldDef, tag *ast.BasicLit) {
	fd.Key = toSnake(fd.Name)
	if tag == nil {
		return
	}
	raw, err := strconv.Unquote(tag.Value)
	if err != nil {
		return
	}
	_, fd.LegacyBSON = reflect.StructTag(raw).Lookup("bson")
	value, ok := reflect.StructTag(raw).Lookup("store")
	if !ok {
		return
	}
	if value == "-" {
		fd.StoreSkip = true
		return
	}
	name, options, hasOptions := strings.Cut(value, ",")
	if name != "" {
		fd.Key, fd.KeyDeclared = name, true
	}
	if hasOptions {
		fd.StoreOptions = strings.Split(options, ",")
	}
}

// storedKeyPattern 是显式持久名允许的形状：能直接当 Mongo 字段路径的一段（不含 . 和 $），字母开头或无前导零的正十进制数字。以 _ 开头的键
// 留给框架元数据（_id、_schema、_version、_last_tx、_deleted、_deleted_at 等），加载期的未知键检查也据此跳过它们。
var storedKeyPattern = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9_]*|[1-9][0-9]*)$`)

// validateFieldKeys 在生成期强制显式持久名的规则，违反即报错：store:"-" 与 omitempty 以外的选项没有含义（不能悄悄
// 忽略）；显式名必须合法、不能占用框架元数据的 _ 前缀；同一类型里所有字段的键不能重复——持久字段、只同步字段和只
// 在事务里的字段共用一个回滚快照与同步文档，所以一起检查。
func validateFieldKeys(owner string, fields []FieldDef) error {
	owners := make(map[string]string, len(fields))
	for _, field := range fields {
		if field.LegacyBSON {
			return fmt.Errorf("%s.%s: use store:\"...\" on DAO definitions; bson tags belong to generated storage structs", owner, field.Name)
		}
		if !field.KeyDeclared && !field.StoreSkip {
			return fmt.Errorf("%s.%s: missing required store tag; declare a stable key such as store:\"1\"", owner, field.Name)
		}
		if field.StoreSkip {
			return fmt.Errorf("%s.%s: store:\"-\" has no meaning on a DAO field; keep it out of storage with dao:\"nopersist,sync\" (or nopersist,nosync), or drop it from generation with dao:\"-\"", owner, field.Name)
		}
		for _, option := range field.StoreOptions {
			if option != "omitempty" {
				return fmt.Errorf("%s.%s: store tag option %q is not supported on a DAO field (the tag only names the stored key; omitempty is the one option kept)", owner, field.Name, option)
			}
		}
		if strings.HasPrefix(field.Key, "_") {
			return fmt.Errorf("%s.%s: stored key %q is reserved: keys starting with _ belong to framework metadata (_id, _schema, _version, _last_tx, _deleted, ...)", owner, field.Name, field.Key)
		}
		if field.KeyDeclared && !storedKeyPattern.MatchString(field.Key) {
			return fmt.Errorf("%s.%s: store:%q is not a valid stored key (use a letter-led identifier or a positive decimal number without leading zeros; no . or $)", owner, field.Name, field.Key)
		}
		if other, exists := owners[field.Key]; exists {
			return fmt.Errorf("%s: fields %s and %s both store as %q; give one of them another store:\"...\" name", owner, other, field.Name, field.Key)
		}
		owners[field.Key] = field.Name
	}
	return nil
}
