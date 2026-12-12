package roostcore_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// 使用者经 go get 拿到的是模块 zip，不是 Git 检出。打 zip 时 Go 会剔除任何 vendor/ 子目录下的文件
// （golang.org/x/mod/zip），放在那里的第三方源码和许可证不会到使用者手里，按文档构建会因缺文件失败。
// 随仓库附带的第三方源码放 third_party/ 一类目录。
func TestNoDirectoryIsDroppedFromTheModuleZip(t *testing.T) {
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if hiddenDir(path, entry) {
			return filepath.SkipDir
		}
		if !entry.IsDir() || path == "." {
			return nil
		}
		if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
			// 嵌套模块不进本模块的 zip。
			return filepath.SkipDir
		}
		if entry.Name() == "vendor" {
			t.Errorf("%s: Go drops vendor/ directories from the module zip, so module users never get these files; rename it (for example third_party)", filepath.ToSlash(path))
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
