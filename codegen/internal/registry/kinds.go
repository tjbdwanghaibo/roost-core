package registry

import (
	"go/ast"
	"go/token"
	"path"
	"path/filepath"

	"github.com/tjbdwanghaibo/roost-core/codegen/internal/entityowner"
)

// entityKind 是一个实体的 Kind 常量：所在包的 import 路径与常量名。
type entityKind struct{ path, name string }

// entityKinds 列出 game/entities 下全部实体的 Kind 常量，供总装配生成“Kind 不得重复”的编译期检查。
//
// 分号器（roost id、DAO 伴生分号）靠扫描标记与源码推算已占用的号，推不出的写法（前向引用、按平台声明的常量……）
// 会让两个实体拿到同一个号。Kind 的真实取值只有编译器知道，所以把判重交给编译器：常量名原样列进 switch 的 case。
// 未导出或带包名的常量名在总装配包里引用不到，不列入；它们的重复仍由启动注册报出。
func entityKinds(root, module string) ([]entityKind, error) {
	entities, err := entityowner.Entities(filepath.Join(root, "game"))
	if err != nil {
		return nil, err
	}
	var kinds []entityKind
	for _, e := range entities { // Entities 已按包路径、结构体名排序。
		if !token.IsIdentifier(e.Kind) || !ast.IsExported(e.Kind) {
			continue
		}
		rel, err := filepath.Rel(root, e.Dir)
		if err != nil {
			return nil, err
		}
		kinds = append(kinds, entityKind{path.Join(module, filepath.ToSlash(rel)), e.Kind})
	}
	return kinds, nil
}
