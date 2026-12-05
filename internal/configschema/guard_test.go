package configschema

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 保留段（空结构体加 closed）没有值，不要求被读；别的没读的声明照旧报出，包括不带 closed 的空结构体
// 和带 closed 但有字段的段。
func TestUnreadFieldsIgnoresReservedSections(t *testing.T) {
	source := `package settings

type declaration struct {
	TCP struct {
		Addr     string   ` + "`config:\"addr\"`" + `
		Dual     struct{} ` + "`config:\"dual,closed\"`" + `
		Open     struct{} ` + "`config:\"open\"`" + `
		Limits   struct {
			Max int ` + "`config:\"max\"`" + `
		} ` + "`config:\"limits,closed\"`" + `
	} ` + "`config:\"player_access.tcp\"`" + `
}

func addr(d declaration) string { return d.TCP.Addr }
`
	path := filepath.Join(t.TempDir(), "settings.go")
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	unread, err := UnreadFields(map[string][]string{"settings": {path}})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, field := range unread {
		_, rest, _ := strings.Cut(field, ": ")
		names = append(names, rest)
	}
	want := []string{`Open (config:"open")`, `Limits (config:"limits,closed")`, `Max (config:"max")`}
	if strings.Join(names, "|") != strings.Join(want, "|") {
		t.Fatalf("unread = %q, want %q", names, want)
	}
}
