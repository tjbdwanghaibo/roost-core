package entity

import (
	"encoding/json"
	"fmt"
	"os"
)

// recordedKinds 读 roost 工程的身份清单，按实体结构体名给出登记的 Kind：手写实体在 entities 下，
// DAO 声明的伴生在 kinds 下（键是 DAO 名，实体名在 entity 里）。path 为空或文件不存在时返回空表。
//
// Kind 写进每个 EntityID，登记之后不能变。实体的号写在它的标记上（id=），接线里的常量按标记生成；
// 给了清单时 run 只在标记上的号等于登记的号时生成，所以生成出的常量不会偏离登记。
func recordedKinds(path string) (map[string]int64, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ledger struct {
		Kinds map[string]struct {
			Kind   int64  `json:"kind"`
			Entity string `json:"entity"`
		} `json:"kinds"`
		Entities map[string]struct {
			Kind int64 `json:"kind"`
		} `json:"entities"`
	}
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	recorded := map[string]int64{}
	for name, record := range ledger.Entities {
		recorded[name] = record.Kind
	}
	for dao, allocation := range ledger.Kinds {
		if _, twice := recorded[allocation.Entity]; twice {
			return nil, fmt.Errorf("%s records the name %s twice, as a hand-written entity and as the companion entity of %s; one name is one type", path, allocation.Entity, dao)
		}
		recorded[allocation.Entity] = allocation.Kind
	}
	return recorded, nil
}
