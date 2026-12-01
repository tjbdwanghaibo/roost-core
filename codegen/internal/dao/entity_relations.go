package dao

import (
	"fmt"
	"go/ast"
	"reflect"
	"strconv"
	"strings"
)

// EntityRelation 是 DAO 上的归属声明。Target 的全部字段由一个独立 Entity 持有；
// 它不是父 DAO 的嵌套值，也不会给父 DAO 生成 getter、setter 或持久字段。
type EntityRelation struct {
	Field   string
	Target  string
	Managed bool
}

// ReadDefinitions 与 DAO 生成使用同一套校验，供工程生成器建立跨 DAO 的实体关系。
func ReadDefinitions(dir string) (*Definitions, error) { return parseDefDir(dir) }

// ReadDeclarations 用于工作流生成之前的能力推导。timer / workflow 等步骤此时可能尚未写出
// 引用的嵌套类型，只跳过最终引用形状检查；实际 DAO 生成仍由 ReadDefinitions 严格验证。
func ReadDeclarations(dir string) (*Definitions, error) { return readDefDir(dir, false) }

func parseEntityRelation(field *ast.Field) (*EntityRelation, error) {
	if field.Tag == nil {
		return nil, nil
	}
	raw, err := strconv.Unquote(field.Tag.Value)
	if err != nil {
		return nil, err
	}
	tags := reflect.StructTag(raw)
	value, declared := tags.Lookup("entity")
	if !declared {
		return nil, nil
	}
	if len(field.Names) != 1 || !ast.IsExported(field.Names[0].Name) {
		return nil, fmt.Errorf("entity relation requires one exported named field")
	}
	name := field.Names[0].Name
	for _, tag := range []string{"dao", "store", "bson", "remoteview"} {
		if _, ok := tags.Lookup(tag); ok {
			return nil, fmt.Errorf("field %s: entity relation cannot carry %s; declare data and storage on the referenced DAO", name, tag)
		}
	}
	r := &EntityRelation{Field: name}
	switch value {
	case "companion":
	case "companion,remote=managed":
		r.Managed = true
	default:
		return nil, fmt.Errorf("field %s: invalid entity relation %q; use companion or companion,remote=managed", name, value)
	}
	pointer, ok := field.Type.(*ast.StarExpr)
	if !ok {
		return nil, fmt.Errorf("field %s: entity relation must reference *DAOType, not a stored value or collection", name)
	}
	target, ok := pointer.X.(*ast.Ident)
	if !ok || !ast.IsExported(target.Name) {
		return nil, fmt.Errorf("field %s: entity relation must reference an exported DAO type in the definition package", name)
	}
	r.Target = target.Name
	return r, nil
}

func extractEntityRelations(st *ast.StructType) ([]EntityRelation, error) {
	var relations []EntityRelation
	for _, field := range st.Fields.List {
		relation, err := parseEntityRelation(field)
		if err != nil {
			return nil, err
		}
		if relation != nil {
			relations = append(relations, *relation)
		}
	}
	return relations, nil
}

func validateEntityRelations(defs *Definitions) error {
	byName := make(map[string]DaoDef, len(defs.Daos))
	for _, d := range defs.Daos {
		byName[d.Name] = d
	}
	owners := map[string]string{}
	for _, parent := range defs.Daos {
		for _, relation := range parent.Relations {
			where := parent.Name + "." + relation.Field
			child, ok := byName[relation.Target]
			if !ok {
				return fmt.Errorf("%s: companion target %s needs its own //roost:dao definition", where, relation.Target)
			}
			if child.Name == parent.Name || len(child.Relations) > 0 {
				return fmt.Errorf("%s: companion chains, cycles and self references are not supported", where)
			}
			if previous, ok := owners[child.Name]; ok {
				return fmt.Errorf("%s: companion DAO %s already belongs to %s", where, child.Name, previous)
			}
			if child.NoCollection || parent.NoCollection {
				return fmt.Errorf("%s: declared companions require stored parent and child DAOs", where)
			}
			if child.Coll == parent.Coll && child.Db == parent.Db {
				return fmt.Errorf("%s: companion needs its own collection so its DAO schema and loading range remain independent", where)
			}
			if strings.TrimSuffix(strings.TrimSuffix(child.Name, "Dao"), "DAO") == "" {
				return fmt.Errorf("%s: companion DAO name needs a nonempty entity name before Dao/DAO", where)
			}
			owners[child.Name] = where
		}
	}
	return nil
}
