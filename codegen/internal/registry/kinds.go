package registry

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path"
	"path/filepath"

	"github.com/tjbdwanghaibo/roost-core/codegen/internal/entityowner"
)

// KindLedgerPath 是工程里登记实体身份（Kind、分类位、Remote 位）的清单，相对工程根。它由 roost generate 维护。
const KindLedgerPath = "db/companion_manifest.json"

// entityKind 是一个实体的 Kind 常量：所在包的 import 路径与常量名。
// entity 是实体结构体名；recorded 是清单里登记给它的身份，没有登记时 kind 为 0。
type entityKind struct {
	path, name string
	entity     string
	recorded   recordedIdentity
}

// recordedIdentity 是清单里登记给一个实体的身份：Kind，以及它的 EntityID 里的分类位（分类 & 3）和 Remote 位。
// 早先的清单只有 Kind，这时 hasBits 为 false。
type recordedIdentity struct {
	kind         int64
	hasBits      bool
	categoryBits int64
	remote       bool
}

// entityKinds 列出 game/entities 下全部实体的 Kind 常量，供总装配生成“Kind 不得重复”的编译期检查。
//
// 分号器（roost id、DAO 伴生分号）靠扫描标记与源码推算已占用的号，推不出的写法（前向引用、按平台声明的常量……）
// 会让两个实体拿到同一个号。Kind 的真实取值只有编译器知道，所以把判重交给编译器：常量名原样列进 switch 的 case。
// 未导出或带包名的常量名在总装配包里引用不到，不列入；它们的重复仍由启动注册报出。
//
// 清单里登记了的实体另带上登记的身份：Kind、分类位、Remote 位写进每个 EntityID，登记之后不能变。
// 生成器对照清单核对它读得出的声明，读不出的 Kind（引用别的包的常量）只能信标记上的 id=；
// 总装配再让编译器逐个比对 Kind 常量与登记的号，值变了工程编译失败。分类位和 Remote 位由注册表决定
// （分类可能是手写注册的，分类常量可能在生成之后改了值），总装配在全部注册完成后用运行时建一个 EntityID 对照。
func entityKinds(root, module string) ([]entityKind, error) {
	entities, err := entityowner.Entities(filepath.Join(root, "game"))
	if err != nil {
		return nil, err
	}
	recorded, err := recordedKinds(root)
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
		kinds = append(kinds, entityKind{path: path.Join(module, filepath.ToSlash(rel)), name: e.Kind, entity: e.Entity, recorded: recorded[e.Entity]})
	}
	return kinds, nil
}

// recordedKinds 读清单里登记的身份，按实体结构体名给出：手写实体在 entities 下，DAO 声明的伴生在 kinds 下。
// 没有清单的工程返回空表。
func recordedKinds(root string) (map[string]recordedIdentity, error) {
	raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(KindLedgerPath)))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	type record struct {
		Kind         int64  `json:"kind"`
		Entity       string `json:"entity"`
		CategoryBits *int64 `json:"category_bits"`
		Remote       *bool  `json:"remote"`
	}
	var ledger struct {
		Kinds    map[string]record `json:"kinds"`
		Entities map[string]record `json:"entities"`
	}
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return nil, fmt.Errorf("%s: %w", KindLedgerPath, err)
	}
	identity := func(r record) recordedIdentity {
		found := recordedIdentity{kind: r.Kind}
		if r.CategoryBits != nil && r.Remote != nil {
			found.hasBits, found.categoryBits, found.remote = true, *r.CategoryBits, *r.Remote
		}
		return found
	}
	recorded := map[string]recordedIdentity{}
	for name, r := range ledger.Entities {
		recorded[name] = identity(r)
	}
	for _, r := range ledger.Kinds {
		recorded[r.Entity] = identity(r)
	}
	return recorded, nil
}
