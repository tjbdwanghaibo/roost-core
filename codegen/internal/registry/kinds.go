package registry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// KindLedgerPath 是工程里登记实体身份（Kind、分类位、Remote 位）的清单，相对工程根。它由 roost generate 维护。
const KindLedgerPath = "db/companion_manifest.json"

// recordedIdentity 是清单里登记给一个实体的身份：Kind，以及它的 EntityID 里的分类位（分类 & 3）和 Remote 位。
type recordedIdentity struct {
	Entity       string
	Kind         int64
	CategoryBits int64
	Remote       bool
}

// recordedIdentities 读清单里登记了分类位和 Remote 位的实体，按 Kind 排序：手写实体在 entities 下，
// DAO 声明的伴生在 kinds 下。只有 Kind 的旧登记不列，等 roost generate 补上。没有清单的工程返回空表。
//
// 这两位由注册表决定（分类可能是手写注册的，分类常量可能在生成之后改了值），总装配在全部注册完成后
// 用运行时建一个 EntityID 对照。对照时用的是登记的号本身，不引用实体的常量：常量已经被实体包里的
// 编译期核对钉在这个号上（codegen/internal/entity 的接线），这样未导出的、带包名的常量也都核对得到。
//
// Kind 本身不在总装配里核对。清单里一个号只有一个主，每个实体的常量又钉在自己登记的号上，
// 两个实体同号、常量离开登记的号，都在实体包里编译不过。
func recordedIdentities(root string) ([]recordedIdentity, error) {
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
	var identities []recordedIdentity
	add := func(entity string, r record) {
		if r.CategoryBits != nil && r.Remote != nil {
			identities = append(identities, recordedIdentity{Entity: entity, Kind: r.Kind, CategoryBits: *r.CategoryBits, Remote: *r.Remote})
		}
	}
	for name, r := range ledger.Entities {
		add(name, r)
	}
	for _, r := range ledger.Kinds {
		add(r.Entity, r)
	}
	sort.Slice(identities, func(i, j int) bool {
		if identities[i].Kind != identities[j].Kind {
			return identities[i].Kind < identities[j].Kind
		}
		return identities[i].Entity < identities[j].Entity
	})
	return identities, nil
}
