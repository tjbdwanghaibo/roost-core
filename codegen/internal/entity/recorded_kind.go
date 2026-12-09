package entity

import (
	"encoding/json"
	"fmt"
	"os"
)

// recordedKinds 读 roost 工程的身份清单，按实体结构体名给出登记的 Kind：手写实体在 entities 下，
// DAO 声明的伴生在 kinds 下（键是 DAO 名，实体名在 entity 里）。path 为空或文件不存在时返回空表。
//
// Kind 写进每个 EntityID，登记之后不能变。号以清单为准，实体的常量要等于它；常量的真实取值只有编译器知道
// （它可以是未导出的、引用别的包的、按构建目标声明的），所以核对交给编译器，而且放在实体自己的包里：
// 接线文件按这里读到的号生成一行只在常量等于它时才编译得过的声明，见 wireTemplate。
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
