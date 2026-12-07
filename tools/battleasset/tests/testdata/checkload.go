// 用法：go run ./tools/battleasset/tests/testdata/checkload.go <刚导出的包>
package main

import (
	"fmt"
	"os"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: checkload package.json")
		os.Exit(2)
	}
	f, err := os.Open(os.Args[1])
	if err == nil {
		_, err = battleasset.Load(f)
		f.Close()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
